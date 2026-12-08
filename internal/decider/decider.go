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
}

// Defaults returns the production thresholds.
func Defaults() Config {
	return Config{
		Interval:                 15 * time.Minute,
		Symbols:                  []string{"AAPL", "MSFT", "SPY", "QQQ"},
		PerOrderCapCents:         5000,
		MaxQtyPerSymbol:          25,
		MinProbability:           0.52,
		MinProbabilityPercentile: 0.90,
		MinSetupScore:            0.5,
		MaxRisk:                  0.35,
		JournalPath:              "/data/decisions.jsonl",
		MCMinPWin:                0.55,
		MCMinEV:                  0.0,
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
}

// ExitPlanRecord is the exit-plan portion of a buy's journal line.
type ExitPlanRecord struct {
	Stop   float64 `json:"stop"`
	Target float64 `json:"target"`
	ATR    float64 `json:"atr"`
}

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

// Decider runs one symbol per tick, rotating through the symbol list.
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
	next         int
}

// BarsFunc fetches bars (daily or intraday) for a symbol.
type BarsFunc func(ctx context.Context, symbol string) ([]marketdata.Bar, error)

// defaultExitParams are the ATR period and stop/target multiples every
// buy's exit plan is derived from.
var defaultExitParams = exits.Params{ATRPeriod: 14, StopATR: 2.0, TargetATR: 4.0}

// marketDataClient is the HTTP client marketdata fetches use, per its own
// 5s timeout contract.
var marketDataClient = &http.Client{Timeout: 5 * time.Second}

func (d *Decider) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// bars fetches the daily bars for symbol, via d.Bars when set.
func (d *Decider) bars(ctx context.Context, symbol string) ([]marketdata.Bar, error) {
	if d.Bars != nil {
		return d.Bars(ctx, symbol)
	}
	return marketdata.Daily(ctx, marketDataClient, symbol, defaultExitParams.ATRPeriod+1)
}

// intradayBars fetches the 15-minute bars the Monte Carlo gate samples
// returns from, via d.IntradayBars when set.
func (d *Decider) intradayBars(ctx context.Context, symbol string) ([]marketdata.Bar, error) {
	if d.IntradayBars != nil {
		return d.IntradayBars(ctx, symbol)
	}
	return marketdata.Intraday(ctx, marketDataClient, symbol, "15m", 30*26)
}

// NextSymbol returns the symbol for this tick and advances the rotation.
func (d *Decider) NextSymbol() string {
	if len(d.Cfg.Symbols) == 0 {
		return ""
	}
	s := d.Cfg.Symbols[d.next%len(d.Cfg.Symbols)]
	d.next++
	return s
}

// Tick performs one decision cycle and returns the journal entry it wrote.
func (d *Decider) Tick(ctx context.Context) Entry {
	start := d.now()
	e := Entry{Time: start.UTC().Format(time.RFC3339)}

	d.Supervise(ctx)

	arm, err := d.Engine.ArmState(ctx)
	if err != nil {
		e.Gate.Reason = ReasonJevError
		e.Error = "arm_state: " + err.Error()
		return d.finish(e, start)
	}
	if !arm.Armed {
		e.Gate.Reason = ReasonNotArmed
		return d.finish(e, start)
	}
	kill, err := d.Engine.KillState(ctx)
	if err != nil {
		e.Gate.Reason = ReasonJevError
		e.Error = "kill_status: " + err.Error()
		return d.finish(e, start)
	}
	if kill.Killed {
		e.Gate.Reason = ReasonKilled
		return d.finish(e, start)
	}

	symbol := d.NextSymbol()
	e.Symbol = symbol
	acct, err := d.Engine.Account(ctx)
	if err != nil {
		e.Error = "account: " + err.Error()
		return d.finish(e, start)
	}
	positions, err := d.Engine.Positions(ctx)
	if err != nil {
		e.Error = "positions: " + err.Error()
		return d.finish(e, start)
	}
	caps, err := d.Engine.CapsStatus(ctx)
	if err != nil {
		e.Error = "caps_status: " + err.Error()
		return d.finish(e, start)
	}
	quote, err := d.Engine.Quote(ctx, symbol)
	if err != nil {
		e.Error = "quote: " + err.Error()
		return d.finish(e, start)
	}
	change := 0.0
	if quote.PrevClose > 0 {
		change = (quote.Last - quote.PrevClose) / quote.PrevClose * 100
	}
	e.Quote = &QuoteRecord{Last: quote.Last, PrevClose: quote.PrevClose, ChangePct: change}

	state := map[string]any{
		"now":       e.Time,
		"symbol":    symbol,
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

	if answer.Choice == "buy" {
		bars, err := d.bars(ctx, symbol)
		if err != nil {
			e.Gate = Gate{Reason: ReasonNoExitPlan}
			e.Error = "bars: " + err.Error()
			return d.finish(e, start)
		}
		plan, err := exits.PlanFor(bars, quote.Last, defaultExitParams)
		if err != nil {
			e.Gate = Gate{Reason: ReasonNoExitPlan}
			e.Error = "exit_plan: " + err.Error()
			return d.finish(e, start)
		}
		e.ExitPlan = &ExitPlanRecord{Stop: plan.Stop, Target: plan.Target, ATR: plan.ATR}

		// Monte Carlo pre-trade gate: fail closed on any data or sim error.
		mcBars, err := d.intradayBars(ctx, symbol)
		if err != nil {
			e.Gate = Gate{Reason: ReasonMonteCarlo}
			e.Error = "montecarlo bars: " + err.Error()
			return d.finish(e, start)
		}
		mcCfg := montecarlo.DefaultConfig()
		mcCfg.MinPWin = d.Cfg.MCMinPWin
		mcCfg.MinEV = d.Cfg.MCMinEV
		mcCfg.Seed = montecarlo.SeedFor(symbol, start)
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
		Symbol:    symbol,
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
