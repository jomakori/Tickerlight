package decider

// Tick orchestration: guards, Jev call, gate, sizing, order, journal.
// Nothing in this file can arm trading, raise a cap, or clear the kill
// switch — arm_state and kill_status are read as guards only.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"time"

	"github.com/jomakori/tickerlight/internal/marketdata"
	"github.com/jomakori/tickerlight/internal/universe"
)

// Config is the decider's whole runtime configuration.
type Config struct {
	Interval         time.Duration
	Symbols          []string
	PerOrderCapCents int64
	MaxQtyPerSymbol  float64
	MinProbability   float64
	MinSetupScore    float64
	MaxRisk          float64
	JournalPath      string
	// ScanBatch is how many symbols one tick scans before the cursor
	// moves on. Zero means defaultScanBatch.
	ScanBatch int
	// CursorPath is the persisted scan cursor. Empty means
	// DefaultCursorPath.
	CursorPath string
	// LLMTopN is how many screen winners one tick sends on for a
	// decision. Zero means defaultTopN.
	LLMTopN int
	// LLMDailyCap is the most Jev calls one UTC day may make, counted
	// from the decisions journal. Zero means defaultDailyCap.
	LLMDailyCap int
}

// Defaults returns the production thresholds.
func Defaults() Config {
	return Config{
		Interval:         15 * time.Minute,
		Symbols:          universe.SP500(),
		PerOrderCapCents: 5000,
		MaxQtyPerSymbol:  25,
		MinProbability:   0.65,
		MinSetupScore:    0.5,
		MaxRisk:          0.35,
		JournalPath:      "/data/decisions.jsonl",
		ScanBatch:        defaultScanBatch,
		CursorPath:       DefaultCursorPath,
		LLMTopN:          defaultTopN,
		LLMDailyCap:      defaultDailyCap,
	}
}

// Engine is the read/write engine surface the tick needs.
type Engine interface {
	ArmState(ctx context.Context) (ArmState, error)
	KillState(ctx context.Context) (KillState, error)
	Account(ctx context.Context) (Account, error)
	Positions(ctx context.Context) ([]Position, error)
	CapsStatus(ctx context.Context) (CapsStatus, error)
	Quote(ctx context.Context, symbol string) (Quote, error)
	PlaceOrder(ctx context.Context, req PlaceOrderRequest) (PlaceOrderResult, error)
}

// Gate is the verdict on one Jev answer.
type Gate struct {
	Passed bool   `json:"passed"`
	Reason string `json:"reason,omitempty"`
}

// Evaluate applies the four confidence conditions in order.
func Evaluate(a Answer, cfg Config) Gate {
	switch {
	case a.Choice != "buy" && a.Choice != "sell":
		return Gate{Reason: ReasonHold}
	case a.Probabilities[a.Choice] < cfg.MinProbability:
		return Gate{Reason: ReasonLowConfidence}
	case a.Score < cfg.MinSetupScore:
		return Gate{Reason: ReasonLowSetupScore}
	case a.Noul >= cfg.MaxRisk:
		return Gate{Reason: ReasonHighRisk}
	}
	return Gate{Passed: true}
}

// Size returns the fixed-notional quantity for price. Eight decimals so
// the engine's own recomputation stays inside its 1e-6 agreement window.
func Size(price float64, cfg Config) (float64, bool) {
	if price <= 0 {
		return 0, false
	}
	qty := math.Round((float64(cfg.PerOrderCapCents)/100/price)*1e8) / 1e8
	if qty <= 0 || qty > cfg.MaxQtyPerSymbol {
		return 0, false
	}
	return qty, true
}

// Entry is one journal line.
type Entry struct {
	Time   string       `json:"ts"`
	Symbol string       `json:"symbol,omitempty"`
	Quote  *QuoteRecord `json:"quote,omitempty"`
	Jev    *JevRecord   `json:"jev,omitempty"`
	// JevCalled records that a Jev call was attempted, whether or not it
	// returned a usable answer. The daily call cap counts every attempt,
	// so a call that failed still spends its budget.
	JevCalled bool         `json:"jev_called,omitempty"`
	Gate      Gate         `json:"gate"`
	Order     *OrderRecord `json:"order,omitempty"`
	LatencyMS int64        `json:"latency_ms"`
	Error     string       `json:"error,omitempty"`
	// ScanTotal and ScanFailed describe the batch this decision came from:
	// how many symbols the tick scanned, and how many produced no
	// evaluation (no bars, or a failed fetch). They are on every line so
	// the journal alone shows how much of the universe a tick covered.
	ScanTotal  int `json:"scan_total"`
	ScanFailed int `json:"scan_failed"`
}

// QuoteRecord is the quote portion of a journal line.
type QuoteRecord struct {
	Last      float64 `json:"last"`
	PrevClose float64 `json:"prev_close"`
	ChangePct float64 `json:"change_pct"`
}

// JevRecord is the decision portion of a journal line.
type JevRecord struct {
	Model         string             `json:"model"`
	Choice        string             `json:"choice"`
	Confidence    float64            `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities"`
	Score         float64            `json:"score"`
	Noul          float64            `json:"noul"`
}

// OrderRecord is the engine outcome portion of a journal line.
type OrderRecord struct {
	Placed        bool    `json:"placed"`
	Qty           float64 `json:"qty,omitempty"`
	ID            string  `json:"id,omitempty"`
	Outcome       string  `json:"outcome"`
	Status        string  `json:"status"`
	BrokerReached bool    `json:"broker_reached"`
}

// Decider scans the universe in batches from a persisted cursor and
// evaluates every symbol the batch could price.
type Decider struct {
	Cfg    Config
	Engine Engine
	Jev    Caller
	// Bars is the bar source the scan gates on. Nil means every symbol
	// in the batch is evaluated without a bar check.
	Bars marketdata.Source
	Now  func() time.Time
}

func (d *Decider) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// scanCounts is the batch shape every journal line carries.
type scanCounts struct {
	total  int
	failed int
}

// Tick scans the next batch of the universe and returns every journal
// entry it wrote, oldest first.
//
// Guards run first and stay fail-closed: a disarmed engine, a tripped kill
// switch, an unreadable cursor, or a failed account/positions/caps read
// yields a single hold entry and no order. A symbol the venue has no bars
// for, or whose bars/quote fetch failed, is never evaluated — it is
// counted in scan_failed and skipped.
//
// The daily Jev cap is a guard too: once the UTC day's calls are spent
// (or the journal that proves it cannot be read) the tick holds on
// llm_budget without fetching, calling Jev, or ordering.
func (d *Decider) Tick(ctx context.Context) []Entry {
	start := d.now()
	stamp := start.UTC().Format(time.RFC3339)

	hold := func(reason, errText string) []Entry {
		e := Entry{Time: stamp, Gate: Gate{Reason: reason}, Error: errText}
		return []Entry{d.finish(e, start)}
	}

	arm, err := d.Engine.ArmState(ctx)
	if err != nil {
		return hold(ReasonJevError, "arm_state: "+err.Error())
	}
	if !arm.Armed {
		return hold(ReasonNotArmed, "")
	}
	kill, err := d.Engine.KillState(ctx)
	if err != nil {
		return hold(ReasonJevError, "kill_status: "+err.Error())
	}
	if kill.Killed {
		return hold(ReasonKilled, "")
	}

	// Read the day's Jev tally before anything is fetched. A journal that
	// cannot be read holds the tick: without the tally there is no way to
	// know whether this call would be one too many.
	spent, err := countJevCalls(d.Cfg.JournalPath, start)
	if err != nil {
		return hold(ReasonLLMBudget, "journal: "+err.Error())
	}
	budget := &jevBudget{cap: d.dailyCap(), spent: spent}
	if !budget.available() {
		return hold(ReasonLLMBudget, "")
	}

	if len(d.Cfg.Symbols) == 0 {
		return hold(ReasonNoSymbols, "")
	}
	startIndex, err := readCursor(d.cursorPath())
	if err != nil {
		return hold(ReasonCursorError, "cursor: "+err.Error())
	}
	symbols := d.batchSymbols(startIndex)
	if len(symbols) == 0 {
		return hold(ReasonNoSymbols, "")
	}

	results := d.fetch(ctx, symbols)
	failed := 0
	for _, r := range results {
		if r.skip || r.err != nil {
			failed++
		}
	}
	counts := scanCounts{total: len(symbols), failed: failed}

	// Persist the cursor before any order leaves the process. If the write
	// fails the tick holds: trading a batch whose position cannot be
	// recorded would let a restart re-scan it while its orders are already
	// out.
	if err := writeCursor(d.cursorPath(), nextCursor(startIndex, len(symbols), len(d.Cfg.Symbols))); err != nil {
		return hold(ReasonCursorError, "cursor: "+err.Error())
	}

	acct, err := d.Engine.Account(ctx)
	if err != nil {
		return hold("", "account: "+err.Error())
	}
	positions, err := d.Engine.Positions(ctx)
	if err != nil {
		return hold("", "positions: "+err.Error())
	}
	caps, err := d.Engine.CapsStatus(ctx)
	if err != nil {
		return hold("", "caps_status: "+err.Error())
	}

	entries := make([]Entry, 0, len(results))
	for _, r := range results {
		switch {
		case r.skip:
			continue
		case r.err != nil:
			e := Entry{Time: stamp, Symbol: r.symbol, Gate: Gate{Reason: ReasonFetchError}, Error: r.err.Error()}
			e.ScanTotal, e.ScanFailed = counts.total, counts.failed
			entries = append(entries, d.finish(e, start))
		default:
			entries = append(entries, d.decide(ctx, start, stamp, r, acct, positions, caps, counts, budget))
		}
	}
	if len(entries) == 0 {
		e := Entry{Time: stamp, Gate: Gate{Reason: ReasonNoSymbols}}
		e.ScanTotal, e.ScanFailed = counts.total, counts.failed
		entries = append(entries, d.finish(e, start))
	}
	return entries
}

// decide takes one priced symbol through Jev, the gate, sizing, the
// engine's order call, and the journal. Any failure returns a held entry:
// no path here places an order after an error. A symbol that arrives after
// the day's Jev cap is spent is journalled on llm_budget and never called.
func (d *Decider) decide(ctx context.Context, start time.Time, stamp string, r scanResult, acct Account, positions []Position, caps CapsStatus, counts scanCounts, budget *jevBudget) Entry {
	quote := r.quote
	e := Entry{Time: stamp, Symbol: r.symbol}
	e.ScanTotal, e.ScanFailed = counts.total, counts.failed

	change := 0.0
	if quote.PrevClose > 0 {
		change = (quote.Last - quote.PrevClose) / quote.PrevClose * 100
	}
	e.Quote = &QuoteRecord{Last: quote.Last, PrevClose: quote.PrevClose, ChangePct: change}

	state := map[string]any{
		"now":       e.Time,
		"symbol":    r.symbol,
		"quote":     map[string]any{"bid": quote.Bid, "ask": quote.Ask, "last": quote.Last, "prev_close": quote.PrevClose, "change_pct": change},
		"account":   map[string]any{"equity_usd": acct.Equity, "cash_usd": acct.Cash, "buying_power_usd": acct.BuyingPower},
		"positions": positionState(positions),
		"caps": map[string]any{
			"per_order_cents":       caps.PerOrderCapCents,
			"daily_cap_cents":       caps.DailyCapCents,
			"daily_remaining_cents": caps.DailyRemainingCents,
			"mode":                  caps.Mode,
		},
	}
	// Spend the call before making it. A batch can carry more candidates
	// than the day has calls left, so the cap is checked again here, not
	// only once per tick.
	if !budget.available() {
		e.Gate.Reason = ReasonLLMBudget
		return d.finish(e, start)
	}
	budget.spend()
	e.JevCalled = true
	answer, err := d.Jev.Decide(ctx, state)
	if err != nil {
		e.Gate.Reason = ReasonJevError
		var hr *jevHoldReason
		if errors.As(err, &hr) && hr.reason != "" {
			e.Gate.Reason = hr.reason
		}
		e.Error = err.Error()
		return d.finish(e, start)
	}
	e.Jev = &JevRecord{
		Model:         answer.Model,
		Choice:        answer.Choice,
		Confidence:    answer.Confidence,
		Probabilities: answer.Probabilities,
		Score:         answer.Score,
		Noul:          answer.Noul,
	}

	if gate := Evaluate(answer, d.Cfg); !gate.Passed {
		e.Gate = gate
		return d.finish(e, start)
	}

	qty, ok := Size(quote.Last, d.Cfg)
	if !ok {
		e.Gate = Gate{Reason: ReasonSizeInvalid}
		return d.finish(e, start)
	}

	e.Order = &OrderRecord{Qty: qty, Status: "submitted"}
	result, err := d.Engine.PlaceOrder(ctx, PlaceOrderRequest{
		Symbol:    r.symbol,
		Side:      answer.Choice,
		Qty:       qty,
		OrderType: "market",
		Price:     quote.Last,
	})
	if err != nil {
		e.Gate.Reason = "engine_error"
		e.Error = "place_order: " + err.Error()
		return d.finish(e, start)
	}
	e.Order.Placed = result.Executed
	e.Order.ID = result.BrokerOrderID
	e.Order.Outcome = result.Outcome
	if result.Executed {
		e.Gate.Passed = true
		e.Order.Status = "executed"
		e.Order.BrokerReached = true
	} else {
		e.Gate.Reason = result.Outcome
		e.Order.Status = "blocked"
	}
	return d.finish(e, start)
}

func positionState(ps []Position) []map[string]any {
	out := make([]map[string]any, 0, len(ps))
	for _, p := range ps {
		out = append(out, map[string]any{"symbol": p.Symbol, "qty": p.Qty})
	}
	return out
}

func (d *Decider) finish(e Entry, start time.Time) Entry {
	e.LatencyMS = d.now().Sub(start).Milliseconds()
	if err := AppendEntry(d.Cfg.JournalPath, e); err != nil {
		fmt.Fprintf(os.Stderr, "decider: journal %s: %v\n", d.Cfg.JournalPath, err)
	}
	return e
}

// AppendEntry appends one JSON line, creating the file 0640.
func AppendEntry(path string, e Entry) error {
	if path == "" {
		return nil
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return err
	}
	return nil
}
