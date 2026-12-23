package decider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jomakori/tickerlight/internal/marketdata"
)

// seedJournal writes buy entries with exit plans for the given symbols so
// LoadHeldPlans/Supervise have something to recover.
func seedJournal(t *testing.T, path string, entries ...Entry) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(append(line, '\n')); err != nil {
			t.Fatal(err)
		}
	}
}

func buyEntry(symbol string, qty, stop, target, atr float64) Entry {
	return Entry{
		Symbol:   symbol,
		Jev:      &JevRecord{Choice: "buy"},
		Order:    &OrderRecord{Placed: true, Qty: qty},
		ExitPlan: &ExitPlanRecord{Stop: stop, Target: target, ATR: atr},
	}
}

func TestSuperviseStopHit(t *testing.T) {
	eng := &fakeEngine{
		armed:       true,
		positions:   []Position{{Symbol: "SPY", Qty: 10}},
		quote:       Quote{Last: 95},
		orderResult: PlaceOrderResult{Executed: true, BrokerOrderID: "exit-1", Outcome: "executed"},
	}
	d := newDecider(t, eng, &fakeJev{answer: strongAnswer("hold")})
	seedJournal(t, d.Cfg.JournalPath, buyEntry("SPY", 10, 100, 120, 4))

	events := d.Supervise(context.Background())

	if len(events) != 1 || events[0].Kind != "stop" {
		t.Fatalf("events = %+v, want one stop event", events)
	}
	if events[0].Symbol != "SPY" || events[0].Qty != 10 || events[0].Last != 95 || events[0].OrderID != "exit-1" {
		t.Fatalf("event = %+v, want full stop fields", events[0])
	}
	if eng.lastOrder.Side != "sell" || eng.lastOrder.Qty != 10 {
		t.Fatalf("order = %+v, want full-qty sell", eng.lastOrder)
	}
}

func TestSuperviseTargetHit(t *testing.T) {
	eng := &fakeEngine{
		armed:       true,
		positions:   []Position{{Symbol: "SPY", Qty: 5}},
		quote:       Quote{Last: 125},
		orderResult: PlaceOrderResult{Executed: true, BrokerOrderID: "exit-2", Outcome: "executed"},
	}
	d := newDecider(t, eng, &fakeJev{answer: strongAnswer("hold")})
	seedJournal(t, d.Cfg.JournalPath, buyEntry("SPY", 5, 100, 120, 4))

	events := d.Supervise(context.Background())

	if len(events) != 1 || events[0].Kind != "target" {
		t.Fatalf("events = %+v, want one target event", events)
	}
	if eng.lastOrder.Side != "sell" || eng.lastOrder.Qty != 5 {
		t.Fatalf("order = %+v, want full-qty sell", eng.lastOrder)
	}
}

func TestSuperviseNoPosition(t *testing.T) {
	eng := &fakeEngine{armed: true, positions: nil}
	d := newDecider(t, eng, &fakeJev{answer: strongAnswer("hold")})
	seedJournal(t, d.Cfg.JournalPath, buyEntry("SPY", 5, 100, 120, 4))

	events := d.Supervise(context.Background())

	if len(events) != 0 {
		t.Fatalf("events = %+v, want none", events)
	}
	if eng.orderCalls != 0 {
		t.Fatalf("order calls = %d, want 0", eng.orderCalls)
	}
}

func TestSupervisePositionWithoutPlanLeftAlone(t *testing.T) {
	eng := &fakeEngine{
		armed:     true,
		positions: []Position{{Symbol: "AAPL", Qty: 3}}, // no entry price, so no ATR adoption possible
		quote:     Quote{Last: 1},                       // far below any plausible stop; must still be ignored
	}
	d := newDecider(t, eng, &fakeJev{answer: strongAnswer("hold")})
	// Journal has no entry for AAPL at all, and the engine reports no avg entry.

	events := d.Supervise(context.Background())

	if len(events) != 0 {
		t.Fatalf("events = %+v, want none", events)
	}
	if eng.orderCalls != 0 {
		t.Fatalf("order calls = %d, want 0 (no adoptable plan means left alone)", eng.orderCalls)
	}
}

func TestSuperviseAdoptsUnmanagedPositionWithATRPlan(t *testing.T) {
	eng := &fakeEngine{
		armed:       true,
		positions:   []Position{{Symbol: "AAPL", Qty: 5, AvgEntryPrice: 100}},
		quote:       Quote{Last: 101}, // between adopted stop 96 and target 106
		orderResult: PlaceOrderResult{Executed: true, BrokerOrderID: "unused", Outcome: "executed"},
	}
	d := newDecider(t, eng, &fakeJev{answer: strongAnswer("hold")})

	events := d.Supervise(context.Background())
	if len(events) != 0 || eng.orderCalls != 0 {
		t.Fatalf("events=%+v orders=%d, want 0/0 before a level is hit", events, eng.orderCalls)
	}

	lines := journalLines(t, d)
	if len(lines) != 1 {
		t.Fatalf("journal lines = %+v, want one adoption line", lines)
	}
	e := lines[0]
	if e.Symbol != "AAPL" || e.ExitPlan == nil {
		t.Fatalf("adoption line = %+v, want AAPL with exit_plan", e)
	}
	if e.ExitPlan.Stop != 96 || e.ExitPlan.Target != 106 || e.ExitPlan.ATR != 2 {
		t.Fatalf("exit plan = %+v, want ATR(14)=2 stop=100-2*2=96 target=100+3*2=106", e.ExitPlan)
	}
	if e.ExitPlan.PlanSource != PlanSourceATRAdoption {
		t.Fatalf("plan_source = %q, want %q", e.ExitPlan.PlanSource, PlanSourceATRAdoption)
	}
	if e.Order == nil || e.Order.Qty != 5 {
		t.Fatalf("adoption order qty = %+v, want 5", e.Order)
	}
	raw, err := os.ReadFile(d.Cfg.JournalPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"plan_source":"atr_adoption"`) {
		t.Fatalf("journal = %s, want plan_source atr_adoption", raw)
	}

	plans, err := LoadHeldPlans(d.Cfg.JournalPath)
	if err != nil {
		t.Fatal(err)
	}
	plan, ok := plans["AAPL"]
	if !ok || plan.Qty != 5 || plan.Stop != 96 || plan.Target != 106 {
		t.Fatalf("plans[AAPL] = %+v ok=%v, want adopted plan", plan, ok)
	}

	// A re-scan must see the persisted plan and not append another one.
	if events := d.Supervise(context.Background()); len(events) != 0 {
		t.Fatalf("rescan events = %+v, want none", events)
	}
	if lines := journalLines(t, d); len(lines) != 1 {
		t.Fatalf("journal lines after rescan = %d, want 1 (no duplicate adoption)", len(lines))
	}
}

func TestSuperviseKeepsExistingJudgePlan(t *testing.T) {
	barsCalls := 0
	eng := &fakeEngine{
		armed:     true,
		positions: []Position{{Symbol: "SPY", Qty: 10, AvgEntryPrice: 100}},
		quote:     Quote{Last: 110}, // inside judge stop 100 / target 120
	}
	d := newDecider(t, eng, &fakeJev{answer: strongAnswer("hold")})
	d.Bars = func(context.Context, string) ([]marketdata.Bar, error) {
		barsCalls++
		return fakeBars(), nil
	}
	seedJournal(t, d.Cfg.JournalPath, buyEntry("SPY", 10, 100, 120, 4))

	events := d.Supervise(context.Background())
	if len(events) != 0 || eng.orderCalls != 0 {
		t.Fatalf("events=%+v orders=%d, want 0/0 inside judge plan", events, eng.orderCalls)
	}
	if barsCalls != 0 {
		t.Fatalf("bar calls = %d, want 0 when a judge plan already exists", barsCalls)
	}
	lines := journalLines(t, d)
	if len(lines) != 1 {
		t.Fatalf("journal lines = %+v, want only the original judge entry", lines)
	}
	raw, err := os.ReadFile(d.Cfg.JournalPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), PlanSourceATRAdoption) {
		t.Fatalf("journal = %s, must not adopt over an existing judge plan", raw)
	}
	plans, err := LoadHeldPlans(d.Cfg.JournalPath)
	if err != nil {
		t.Fatal(err)
	}
	sp := plans["SPY"]
	if sp.Stop != 100 || sp.Target != 120 {
		t.Fatalf("judge plan changed: %+v, want stop=100 target=120", sp)
	}
}

func TestSuperviseAdoptedPositionExitsAtATRStop(t *testing.T) {
	eng := &fakeEngine{
		armed:       true,
		positions:   []Position{{Symbol: "AAPL", Qty: 5, AvgEntryPrice: 100}},
		quote:       Quote{Last: 95}, // below adopted stop 96
		orderResult: PlaceOrderResult{Executed: true, BrokerOrderID: "exit-adopt", Outcome: "executed"},
	}
	d := newDecider(t, eng, &fakeJev{answer: strongAnswer("hold")})

	events := d.Supervise(context.Background())
	if len(events) != 1 || events[0].Kind != "stop" || events[0].Symbol != "AAPL" || events[0].Qty != 5 || events[0].OrderID != "exit-adopt" {
		t.Fatalf("events = %+v, want one adopted stop exit", events)
	}
	if eng.lastOrder.Side != "sell" || eng.lastOrder.Qty != 5 || eng.lastOrder.ClientOrderID == "" {
		t.Fatalf("order = %+v, want full-qty sell with deterministic client id", eng.lastOrder)
	}
	lines := journalLines(t, d)
	if len(lines) != 2 {
		t.Fatalf("journal lines = %+v, want adoption line plus exit event", lines)
	}
	if lines[0].ExitPlan == nil || lines[0].ExitPlan.PlanSource != PlanSourceATRAdoption || lines[0].ExitPlan.Stop != 96 {
		t.Fatalf("first line = %+v, want persisted adoption plan", lines[0])
	}
}

func TestSuperviseExitsEvenWhenDisarmedOrKilled(t *testing.T) {
	cases := []struct {
		name   string
		armed  bool
		killed bool
	}{
		{"disarmed", false, false},
		{"killed", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng := &fakeEngine{
				armed:       tc.armed,
				killed:      tc.killed,
				positions:   []Position{{Symbol: "SPY", Qty: 10}},
				quote:       Quote{Last: 95},
				orderResult: PlaceOrderResult{Executed: true, BrokerOrderID: "exit-kill", Outcome: "executed"},
			}
			d := newDecider(t, eng, &fakeJev{answer: strongAnswer("hold")})
			seedJournal(t, d.Cfg.JournalPath, buyEntry("SPY", 10, 100, 120, 4))

			events := d.Supervise(context.Background())

			if len(events) != 1 || events[0].Kind != "stop" {
				t.Fatalf("events = %+v, want one stop exit regardless of arm/kill state", events)
			}
			if eng.orderCalls != 1 || eng.lastOrder.Side != "sell" || eng.lastOrder.Qty != 10 {
				t.Fatalf("orders=%d last=%+v, want one full-qty sell", eng.orderCalls, eng.lastOrder)
			}
			if eng.armCalls != 0 || eng.killCalls != 0 {
				t.Fatalf("arm=%d kill=%d reads, want 0/0 (sells never consult arm/kill)", eng.armCalls, eng.killCalls)
			}
		})
	}
}

func TestSuperviseExitClientOrderIDDeterministic(t *testing.T) {
	run := func() (string, string) {
		eng := &fakeEngine{
			armed:       true,
			positions:   []Position{{Symbol: "SPY", Qty: 10}},
			quote:       Quote{Last: 95},
			orderResult: PlaceOrderResult{Executed: true, BrokerOrderID: "exit-id", Outcome: "executed"},
		}
		d := newDecider(t, eng, &fakeJev{answer: strongAnswer("hold")})
		seedJournal(t, d.Cfg.JournalPath, buyEntry("SPY", 10, 100, 120, 4))
		events := d.Supervise(context.Background())
		if len(events) != 1 {
			t.Fatalf("events = %+v, want one stop event", events)
		}
		return events[0].ClientOrderID, eng.lastOrder.ClientOrderID
	}

	id1, sent1 := run()
	id2, sent2 := run()
	if id1 == "" {
		t.Fatal("client order id is empty")
	}
	if sent1 != id1 || sent2 != id2 {
		t.Fatalf("engine received client ids %q/%q, want event ids %q/%q", sent1, sent2, id1, id2)
	}
	if id1 != id2 {
		t.Fatalf("client order ids differ across identical runs: %q vs %q", id1, id2)
	}
}

func TestSuperviseExitDeduplicatedAcrossRestart(t *testing.T) {
	eng := &fakeEngine{
		armed:       true,
		positions:   []Position{{Symbol: "SPY", Qty: 10}},
		quote:       Quote{Last: 95},
		orderResult: PlaceOrderResult{Executed: true, BrokerOrderID: "exit-once", Outcome: "executed"},
	}
	d := newDecider(t, eng, &fakeJev{answer: strongAnswer("hold")})
	seedJournal(t, d.Cfg.JournalPath, buyEntry("SPY", 10, 100, 120, 4))

	first := d.Supervise(context.Background())
	if len(first) != 1 {
		t.Fatalf("first events = %+v, want one exit", first)
	}
	if eng.orderCalls != 1 {
		t.Fatalf("order calls = %d, want 1", eng.orderCalls)
	}
	id := first[0].ClientOrderID

	// Simulate a process restart on the same persistent journal.
	restarted := *d
	second := restarted.Supervise(context.Background())
	if len(second) != 0 {
		t.Fatalf("restart events = %+v, want none (exit already emitted)", second)
	}
	if eng.orderCalls != 1 {
		t.Fatalf("order calls after restart = %d, want still 1", eng.orderCalls)
	}
	raw, err := os.ReadFile(d.Cfg.JournalPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), id); got != 1 {
		t.Fatalf("client order id appears %d times in journal, want 1", got)
	}
}

func TestLoadHeldPlansLatestPerSymbolSkipsMalformed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "decisions.jsonl")

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	lines := []string{
		mustJSON(t, buyEntry("SPY", 5, 90, 110, 3)),
		"not json at all",
		mustJSON(t, buyEntry("SPY", 8, 95, 115, 3.5)),                                                                  // latest SPY wins
		mustJSON(t, Entry{Symbol: "AAPL", Jev: &JevRecord{Choice: "hold"}}),                                            // not a buy
		mustJSON(t, Entry{Symbol: "MSFT", Jev: &JevRecord{Choice: "buy"}, Order: &OrderRecord{Placed: false, Qty: 1}}), // not placed
		mustJSON(t, Entry{Symbol: "QQQ", Jev: &JevRecord{Choice: "buy"}, Order: &OrderRecord{Placed: true, Qty: 1}}),   // no exit plan
	}
	for _, l := range lines {
		if _, err := f.WriteString(l + "\n"); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()

	plans, err := LoadHeldPlans(path)
	if err != nil {
		t.Fatalf("LoadHeldPlans() error: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("plans = %+v, want exactly SPY", plans)
	}
	spy, ok := plans["SPY"]
	if !ok || spy.Qty != 8 || spy.Stop != 95 || spy.Target != 115 {
		t.Fatalf("plans[SPY] = %+v, want latest entry", spy)
	}
}

func TestLoadHeldPlansMissingFileIsEmptyNotError(t *testing.T) {
	plans, err := LoadHeldPlans(filepath.Join(t.TempDir(), "missing.jsonl"))
	if err != nil {
		t.Fatalf("LoadHeldPlans() error: %v", err)
	}
	if len(plans) != 0 {
		t.Fatalf("plans = %+v, want empty", plans)
	}
}

func mustJSON(t *testing.T, e Entry) string {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
