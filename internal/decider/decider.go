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
	"net/http"
	"os"
	"time"

	"github.com/jomakori/tickerlight/internal/calibration"
	"github.com/jomakori/tickerlight/internal/exits"
	"github.com/jomakori/tickerlight/internal/marketdata"
	"github.com/jomakori/tickerlight/internal/montecarlo"
	"github.com/jomakori/tickerlight/internal/universe"
)

// minCalibrationSamples is the fewest usable journal samples EvaluateWith
// trusts before it switches from the absolute floor to the calibrated bar.
const minCalibrationSamples = 50

// Config is the decider's whole runtime configuration.
type Config struct {
	Interval         time.Duration
	Symbols          []string
	PerOrderCapCents int64
	MaxQtyPerSymbol  float64
	// MinProbability is the absolute floor on P(choice): a hard backstop,
	// not a target. EvaluateWith prefers the calibrated percentile bar
	// over this once the journal has enough history.
	MinProbability float64
	// MinProbabilityPercentile is the percentile of recent P(choice)
	// samples EvaluateWith calibrates the confidence arm to.
	MinProbabilityPercentile float64
	MinSetupScore            float64
	MaxRisk                  float64
	JournalPath              string
	// MCMinPWin and MCMinEV gate the pre-trade Monte Carlo check: a buy
	// whose simulated win rate or expected value falls short is refused.
	MCMinPWin float64
	MCMinEV   float64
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
	// Quote guards.
	MaxQuoteSpreadBPS float64 // reject quote when spread > this many bps (default 100)
	MaxQuoteAgeSec    float64 // reject quote when LastUpdate older than this seconds (default 60)
}

// Defaults returns the production thresholds.
func Defaults() Config {
	return Config{
		Interval:                 15 * time.Minute,
		Symbols:                  universe.SP500(),
		PerOrderCapCents:         5000,
		MaxQtyPerSymbol:          25,
		MinProbability:           0.52,
		MinProbabilityPercentile: 0.90,
		MinSetupScore:            0.5,
		MaxRisk:                  0.35,
		JournalPath:              "/data/decisions.jsonl",
		MCMinPWin:                0.55,
		MCMinEV:                  0.0,
		ScanBatch:                defaultScanBatch,
		CursorPath:               DefaultCursorPath,
		LLMTopN:                  defaultTopN,
		LLMDailyCap:              defaultDailyCap,
		MaxQuoteSpreadBPS:        defaultMaxQuoteSpreadBPS,
		MaxQuoteAgeSec:           defaultMaxQuoteAgeSec,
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
	Passed              bool    `json:"passed"`
	Reason              string  `json:"reason,omitempty"`
	PercentileThreshold float64 `json:"percentile_threshold,omitempty"`
}

// Evaluate applies the four confidence conditions in order, using the
// absolute floor alone. It keeps its signature and behaviour so existing
// tests stay meaningful; Tick uses EvaluateWith instead.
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

// EvaluateWith applies the same four conditions in the same order as
// Evaluate, except the probability arm uses th.Effective (the calibrated
// bar) once the journal has enough history, and cfg.MinProbability (the
// absolute floor) otherwise.
func EvaluateWith(a Answer, cfg Config, th calibration.Thresholds) Gate {
	bar := cfg.MinProbability
	if th.Samples >= minCalibrationSamples {
		bar = th.Effective
	}
	switch {
	case a.Choice != "buy" && a.Choice != "sell":
		return Gate{Reason: ReasonHold, PercentileThreshold: bar}
	case a.Probabilities[a.Choice] < bar:
		return Gate{Reason: ReasonLowConfidence, PercentileThreshold: bar}
	case a.Score < cfg.MinSetupScore:
		return Gate{Reason: ReasonLowSetupScore, PercentileThreshold: bar}
	case a.Noul >= cfg.MaxRisk:
		return Gate{Reason: ReasonHighRisk, PercentileThreshold: bar}
	}
	return Gate{Passed: true, PercentileThreshold: bar}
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
	Time      string          `json:"ts"`
	Symbol    string          `json:"symbol,omitempty"`
	Quote     *QuoteRecord    `json:"quote,omitempty"`
	Jev       *JevRecord      `json:"jev,omitempty"`
	Gate      Gate            `json:"gate"`
	Order     *OrderRecord    `json:"order,omitempty"`
	ExitPlan  *ExitPlanRecord `json:"exit_plan,omitempty"`
	MC        *MCRecord       `json:"mc,omitempty"`
	LatencyMS int64           `json:"latency_ms"`
	Error     string          `json:"error,omitempty"`
	// JevCalled records that a Jev call was attempted, whether or not it
	// returned a usable answer. The daily call cap counts every attempt,
	// so a call that failed still spends its budget.
	JevCalled bool `json:"jev_called,omitempty"`
	// ScanTotal and ScanFailed describe the batch this decision came from:
	// how many symbols the tick scanned, and how many produced no
	// evaluation (no bars, or a failed fetch). They are on every line so
	// the journal alone shows how much of the universe a tick covered.
	ScanTotal  int `json:"scan_total"`
	ScanFailed int `json:"scan_failed"`
}

// ExitPlanRecord is the exit-plan portion of a buy or adoption line.
type ExitPlanRecord struct {
	Stop   float64 `json:"stop"`
	Target float64 `json:"target"`
	ATR    float64 `json:"atr"`
	// PlanSource marks a plan that was not derived by the judge buy path.
	// Empty means the normal judge exit plan.
	PlanSource string `json:"plan_source,omitempty"`
}

// PlanSourceATRAdoption marks a plan adopted for a position the journal
// never saw the decider buy.
const PlanSourceATRAdoption = "atr_adoption"

// MCRecord is the Monte Carlo pre-trade gate's portion of a buy's
// journal line.
type MCRecord struct {
	PWin  float64 `json:"p_win"`
	EV    float64 `json:"ev"`
	P95DD float64 `json:"p95_dd"`
	Paths int     `json:"paths"`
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
	// Bars fetches daily bars for a symbol. Production wiring leaves this
	// nil and gets marketdata.Daily over marketDataClient; tests inject a
	// fake so no test in this package touches the network.
	Bars BarsFunc
	// IntradayBars fetches the 15-minute bars the Monte Carlo gate samples
	// returns from. Production wiring leaves this nil and gets
	// marketdata.Intraday over marketDataClient; tests inject a fake.
	IntradayBars BarsFunc
	Now          func() time.Time
}

// BarsFunc fetches bars (daily or intraday) for a symbol.
type BarsFunc func(ctx context.Context, symbol string) ([]marketdata.Bar, error)

// defaultExitParams are the ATR period and stop/target multiples every
// buy's exit plan is derived from.
var defaultExitParams = exits.Params{ATRPeriod: 14, StopATR: 2.0, TargetATR: 4.0}

// adoptionExitParams are the ATR period and stop/target multiples for a
// plan adopted for an unmanaged position: ATR(14), stop entry - 2*ATR,
// target entry + 3*ATR.
var adoptionExitParams = exits.Params{ATRPeriod: 14, StopATR: 2.0, TargetATR: 3.0}

// marketDataClient is the HTTP client marketdata fetches use, per its own
// 5s timeout contract.
var marketDataClient = &http.Client{Timeout: 5 * time.Second}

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

// scanBarCount is the bar window every batch fetch requests: enough for
// the screen to rank a symbol (screenBars) and for the exit plan's ATR
// (ATRPeriod+1). The wider of the two wins, so the fetch never hands the
// screen a set it must call incomplete for every symbol.
func scanBarCount() int {
	if n := defaultExitParams.ATRPeriod + 1; n > screenBars {
		return n
	}
	return screenBars
}

// bars fetches the daily bars for symbol, via d.Bars when set.
func (d *Decider) bars(ctx context.Context, symbol string) ([]marketdata.Bar, error) {
	if d.Bars != nil {
		return d.Bars(ctx, symbol)
	}
	return marketdata.Daily(ctx, marketDataClient, symbol, scanBarCount())
}

// intradayBars fetches the 15-minute bars the Monte Carlo gate samples
// returns from, via d.IntradayBars when set.
func (d *Decider) intradayBars(ctx context.Context, symbol string) ([]marketdata.Bar, error) {
	if d.IntradayBars != nil {
		return d.IntradayBars(ctx, symbol)
	}
	return marketdata.Intraday(ctx, marketDataClient, symbol, "15m", 30*26)
}

// Tick scans the next batch of the universe and returns every journal
// entry it wrote, oldest first.
//
// The daily Jev cap is checked before anything is fetched: once the UTC
// day's calls are spent (or the journal that proves it cannot be read)
// the tick holds on llm_budget without scanning, calling Jev, or ordering.
//
// The batch scan, its cursor advance, and its scan_total/scan_failed
// counts run next and unconditionally, so a disarmed pod still proves the
// pipeline. Exit supervision runs even earlier and ignores arm/kill state:
// sells are always allowed so an adopted plan can always exit. The arm and
// kill guards gate only new entries and stay fail-closed: they yield a held
// entry that carries the scan counts and no order. A failed account,
// positions or caps read after the guards also holds. A symbol the venue has
// no bars for, or whose bars/quote fetch failed, is never evaluated — it is
// counted in scan_failed and skipped.
func (d *Decider) Tick(ctx context.Context) []Entry {
	start := d.now()
	stamp := start.UTC().Format(time.RFC3339)

	hold := func(reason, errText string) []Entry {
		e := Entry{Time: stamp, Gate: Gate{Reason: reason}, Error: errText}
		return []Entry{d.finish(e, start)}
	}

	if !MarketSession(start) {
		return hold(ReasonMarketClosed, "")
	}

	d.Supervise(ctx)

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

	// The scan ran above so a disarmed or killed pod still proves the
	// pipeline; these guards still block every order and Jev call.
	holdScanned := func(reason, errText string) []Entry {
		e := Entry{Time: stamp, Gate: Gate{Reason: reason}, Error: errText}
		e.ScanTotal, e.ScanFailed = counts.total, counts.failed
		return []Entry{d.finish(e, start)}
	}
	arm, err := d.Engine.ArmState(ctx)
	if err != nil {
		return holdScanned(ReasonJevError, "arm_state: "+err.Error())
	}
	if !arm.Armed {
		return holdScanned(ReasonNotArmed, "")
	}
	kill, err := d.Engine.KillState(ctx)
	if err != nil {
		return holdScanned(ReasonJevError, "kill_status: "+err.Error())
	}
	if kill.Killed {
		return holdScanned(ReasonKilled, "")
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
	bySymbol := make(map[string]scanResult, len(results))
	for _, r := range results {
		bySymbol[r.symbol] = r
		if r.err != nil {
			e := Entry{Time: stamp, Symbol: r.symbol, Gate: Gate{Reason: ReasonFetchError}, Error: r.err.Error()}
			e.ScanTotal, e.ScanFailed = counts.total, counts.failed
			entries = append(entries, d.finish(e, start))
		}
	}
	// Only the screen winners reach a quote, a Jev call and an order: the
	// batch is priced from bars, the ranking decides, the venue is asked
	// for the few names actually being traded.
	candidates := d.selectTop(results)
	fmt.Fprintf(os.Stderr, "decider: scan=%d/%d candidates=%d\n", counts.total, counts.failed, len(candidates))
	for _, row := range candidates {
		entries = append(entries, d.decide(ctx, start, stamp, bySymbol[row.Symbol], acct, positions, caps, counts, budget))
	}
	if len(entries) == 0 {
		e := Entry{Time: stamp, Gate: Gate{Reason: ReasonNoSymbols}}
		e.ScanTotal, e.ScanFailed = counts.total, counts.failed
		entries = append(entries, d.finish(e, start))
	}
	return entries
}

// decide takes one priced symbol through a quote fetch, Jev, the gate,
// sizing, the engine's order call, and the journal. The quote is fetched
// here, not during the scan: screening only needs bars, so only the
// symbols that reach a decision ever cost the venue a quote read. Any
// failure returns a held entry: no path here places an order after an
// error. A symbol that arrives after the day's Jev cap is spent is
// journalled on llm_budget and never called.
func (d *Decider) decide(ctx context.Context, start time.Time, stamp string, r scanResult, acct Account, positions []Position, caps CapsStatus, counts scanCounts, budget *jevBudget) Entry {
	e := Entry{Time: stamp, Symbol: r.symbol}
	e.ScanTotal, e.ScanFailed = counts.total, counts.failed

	quote, err := d.Engine.Quote(ctx, r.symbol)
	if err != nil {
		e.Gate.Reason = ReasonFetchError
		e.Error = "quote: " + err.Error()
		return d.finish(e, start)
	}
	if reason := QuoteGuard(quote, d.now(), d.Cfg); reason != "" {
		// Skipped before the judge: no Jev record, no order, no verdict row.
		e.Quote = &QuoteRecord{Last: quote.Last, PrevClose: quote.PrevClose}
		e.Gate.Reason = reason
		return d.finish(e, start)
	}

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

	th, err := calibration.FromJournal(d.Cfg.JournalPath, d.Cfg.MinProbabilityPercentile, 200)
	if err != nil {
		fmt.Fprintf(os.Stderr, "decider: calibration %s: %v\n", d.Cfg.JournalPath, err)
		th = calibration.Thresholds{}
	}
	// Effective is max(floor, percentile): the floor stays a hard backstop.
	th.Floor = d.Cfg.MinProbability
	th.Effective = th.Floor
	if th.Samples >= minCalibrationSamples && th.Percentile > th.Floor {
		th.Effective = th.Percentile
	}
	if gate := EvaluateWith(answer, d.Cfg, th); !gate.Passed {
		e.Gate = gate
		return d.finish(e, start)
	}

	qty, ok := Size(quote.Last, d.Cfg)
	if !ok {
		e.Gate = Gate{Reason: ReasonSizeInvalid}
		return d.finish(e, start)
	}

	bars := r.bars
	if answer.Choice == "buy" {
		if len(bars) == 0 {
			if fetched, err := d.bars(ctx, r.symbol); err != nil {
				e.Gate = Gate{Reason: ReasonNoExitPlan}
				e.Error = "bars: " + err.Error()
				return d.finish(e, start)
			} else {
				bars = fetched
			}
		}
		plan, err := exits.PlanFor(bars, quote.Last, defaultExitParams)
		if err != nil {
			e.Gate = Gate{Reason: ReasonNoExitPlan}
			e.Error = "exit_plan: " + err.Error()
			return d.finish(e, start)
		}
		e.ExitPlan = &ExitPlanRecord{Stop: plan.Stop, Target: plan.Target, ATR: plan.ATR}

		// Monte Carlo pre-trade gate: fail closed on any data or sim error.
		mcBars, err := d.intradayBars(ctx, r.symbol)
		if err != nil {
			e.Gate = Gate{Reason: ReasonMonteCarlo}
			e.Error = "montecarlo bars: " + err.Error()
			return d.finish(e, start)
		}
		mcCfg := montecarlo.DefaultConfig()
		mcCfg.MinPWin = d.Cfg.MCMinPWin
		mcCfg.MinEV = d.Cfg.MCMinEV
		mcCfg.Seed = montecarlo.SeedFor(r.symbol, start)
		mc, err := montecarlo.Simulate(mcBars, plan, quote.Last, mcCfg)
		if err != nil {
			e.Gate = Gate{Reason: ReasonMonteCarlo}
			e.Error = "montecarlo: " + err.Error()
			return d.finish(e, start)
		}
		e.MC = &MCRecord{PWin: mc.PWin, EV: mc.EV, P95DD: mc.P95DD, Paths: mc.Paths}
		if mc.PWin < mcCfg.MinPWin || mc.EV <= mcCfg.MinEV {
			e.Gate = Gate{Reason: ReasonMonteCarlo}
			return d.finish(e, start)
		}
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
