package decider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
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
		positions: []Position{{Symbol: "AAPL", Qty: 3}},
		quote:     Quote{Last: 1}, // far below any plausible stop; must still be ignored
	}
	d := newDecider(t, eng, &fakeJev{answer: strongAnswer("hold")})
	// Journal has no entry for AAPL at all.

	events := d.Supervise(context.Background())

	if len(events) != 0 {
		t.Fatalf("events = %+v, want none", events)
	}
	if eng.orderCalls != 0 {
		t.Fatalf("order calls = %d, want 0 (no plan means left alone)", eng.orderCalls)
	}
}

func TestSuperviseDisarmedOrKilledTouchesNothing(t *testing.T) {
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
			eng := &fakeEngine{armed: tc.armed, killed: tc.killed, positions: []Position{{Symbol: "SPY", Qty: 10}}}
			d := newDecider(t, eng, &fakeJev{answer: strongAnswer("hold")})
			seedJournal(t, d.Cfg.JournalPath, buyEntry("SPY", 10, 100, 120, 4))

			events := d.Supervise(context.Background())

			if len(events) != 0 {
				t.Fatalf("events = %+v, want none", events)
			}
			if eng.positionCalls != 0 || eng.quoteCalls != 0 || eng.orderCalls != 0 {
				t.Fatalf("positions=%d quote=%d order=%d calls, want 0/0/0", eng.positionCalls, eng.quoteCalls, eng.orderCalls)
			}
		})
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
