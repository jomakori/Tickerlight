package decider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeEngine records how it was called and replays scripted state.
type fakeEngine struct {
	armed, killed bool

	armCalls, killCalls, accountCalls, positionCalls, capsCalls, quoteCalls, orderCalls int
	lastOrder                                                                           PlaceOrderRequest
	orderResult                                                                         PlaceOrderResult
	orderErr                                                                            error
	quote                                                                               Quote
}

func (f *fakeEngine) ArmState(context.Context) (ArmState, error) {
	f.armCalls++
	return ArmState{Armed: f.armed}, nil
}

func (f *fakeEngine) KillState(context.Context) (KillState, error) {
	f.killCalls++
	return KillState{Killed: f.killed}, nil
}

func (f *fakeEngine) Account(context.Context) (Account, error) {
	f.accountCalls++
	return Account{Equity: 500, Cash: 500, BuyingPower: 500}, nil
}

func (f *fakeEngine) Positions(context.Context) ([]Position, error) {
	f.positionCalls++
	return nil, nil
}

func (f *fakeEngine) CapsStatus(context.Context) (CapsStatus, error) {
	f.capsCalls++
	return CapsStatus{PerOrderCapCents: 5000, DailyCapCents: 15000, DailyRemainingCents: 15000, Mode: "live"}, nil
}

func (f *fakeEngine) Quote(context.Context, string) (Quote, error) {
	f.quoteCalls++
	return f.quote, nil
}

func (f *fakeEngine) PlaceOrder(_ context.Context, req PlaceOrderRequest) (PlaceOrderResult, error) {
	f.orderCalls++
	f.lastOrder = req
	return f.orderResult, f.orderErr
}

type fakeJev struct {
	answer Answer
	err    error
	calls  int
}

func (f *fakeJev) Decide(context.Context, any) (Answer, error) {
	f.calls++
	return f.answer, f.err
}

// testNow is a regular-session instant: Friday 2026-11-13 10:00 America/New_York.
var testNow = time.Date(2026, time.November, 13, 15, 0, 0, 0, time.UTC)

func testStamp(age time.Duration) string {
	return testNow.Add(-age).Format(time.RFC3339)
}

func defaultQuote() Quote {
	return Quote{Symbol: "SPY", Bid: 612.30, Ask: 612.50, Last: 612.40, PrevClose: 610.10, LastUpdate: testStamp(10 * time.Second)}
}

func newDecider(t *testing.T, eng *fakeEngine, jev *fakeJev) *Decider {
	t.Helper()
	cfg := Defaults()
	cfg.JournalPath = filepath.Join(t.TempDir(), "decisions.jsonl")
	cfg.Symbols = []string{"SPY"}
	if eng.quote.Last == 0 {
		eng.quote = defaultQuote()
	}
	return &Decider{Cfg: cfg, Engine: eng, Jev: jev, Now: func() time.Time { return testNow }}
}

func journalLines(t *testing.T, d *Decider) []Entry {
	t.Helper()
	raw, err := os.ReadFile(d.Cfg.JournalPath)
	if err != nil {
		t.Fatalf("read journal: %v", err)
	}
	var out []Entry
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var e Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("journal line is not JSON: %v (%s)", err, line)
		}
		out = append(out, e)
	}
	return out
}

func strongAnswer(choice string) Answer {
	return Answer{
		Model:         "jev-1.14.0",
		Choice:        choice,
		Confidence:    0.8,
		Probabilities: map[string]float64{"buy": 0.8, "sell": 0.1, "hold": 0.1},
		Score:         0.75,
		Noul:          0.1,
	}
}

func TestDisarmedMakesNoOutboundCalls(t *testing.T) {
	eng := &fakeEngine{armed: false}
	jev := &fakeJev{answer: strongAnswer("buy")}
	d := newDecider(t, eng, jev)

	e := d.Tick(context.Background())

	if e.Gate.Reason != ReasonNotArmed {
		t.Fatalf("reason = %q, want %q", e.Gate.Reason, ReasonNotArmed)
	}
	if jev.calls != 0 {
		t.Errorf("jev calls = %d, want 0", jev.calls)
	}
	for name, n := range map[string]int{"account": eng.accountCalls, "positions": eng.positionCalls, "caps": eng.capsCalls, "quote": eng.quoteCalls, "order": eng.orderCalls} {
		if n != 0 {
			t.Errorf("%s calls = %d, want 0", name, n)
		}
	}
	if got := journalLines(t, d); len(got) != 1 || got[0].Gate.Reason != ReasonNotArmed {
		t.Fatalf("journal = %+v, want one not_armed line", got)
	}
}

func TestKilledMakesNoJevCall(t *testing.T) {
	eng := &fakeEngine{armed: true, killed: true}
	jev := &fakeJev{answer: strongAnswer("buy")}
	d := newDecider(t, eng, jev)

	if e := d.Tick(context.Background()); e.Gate.Reason != ReasonKilled {
		t.Fatalf("reason = %q, want %q", e.Gate.Reason, ReasonKilled)
	}
	if jev.calls != 0 || eng.orderCalls != 0 {
		t.Fatalf("jev=%d order=%d calls, want 0/0", jev.calls, eng.orderCalls)
	}
}

func TestGateBoundaries(t *testing.T) {
	base := func() Answer {
		return Answer{
			Choice:        "buy",
			Probabilities: map[string]float64{"buy": 0.70, "sell": 0.05, "hold": 0.25},
			Score:         0.60,
			Noul:          0.10,
		}
	}
	cfg := Defaults()
	cases := []struct {
		name   string
		mutate func(*Answer)
		passed bool
		reason string
	}{
		{"passes", func(*Answer) {}, true, ""},
		{"hold choice", func(a *Answer) { a.Choice = "hold" }, false, ReasonHold},
		{"unknown choice", func(a *Answer) { a.Choice = "short" }, false, ReasonHold},
		{"prob below", func(a *Answer) { a.Probabilities["buy"] = 0.64 }, false, ReasonLowConfidence},
		{"prob at", func(a *Answer) { a.Probabilities["buy"] = 0.65 }, true, ""},
		{"score below", func(a *Answer) { a.Score = 0.49 }, false, ReasonLowSetupScore},
		{"score at", func(a *Answer) { a.Score = 0.50 }, true, ""},
		{"risk below", func(a *Answer) { a.Noul = 0.34 }, true, ""},
		{"risk at", func(a *Answer) { a.Noul = 0.35 }, false, ReasonHighRisk},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := base()
			tc.mutate(&a)
			g := Evaluate(a, cfg)
			if g.Passed != tc.passed || g.Reason != tc.reason {
				t.Fatalf("gate = %+v, want passed=%v reason=%q", g, tc.passed, tc.reason)
			}
		})
	}
}

func TestSizing(t *testing.T) {
	cfg := Defaults()
	cases := []struct {
		name    string
		price   float64
		maxQty  float64
		wantQty float64
		ok      bool
	}{
		{"spy", 612.40, 25, 0.08164598, true},
		{"zero price", 0, 25, 0, false},
		{"above max qty", 1.50, 25, 0, false},
		{"cheap symbol sizes exactly", 25, 25, 2, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := cfg
			c.MaxQtyPerSymbol = tc.maxQty
			qty, ok := Size(tc.price, c)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if ok && (qty != tc.wantQty || qty != 0 && qty != tc.wantQty) {
				t.Fatalf("qty = %v, want %v", qty, tc.wantQty)
			}
		})
	}
}

func TestJevFailuresHold(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		reason string
	}{
		{"transport", &jevHoldReason{reason: ReasonJevError, err: errors.New("dial tcp: timeout")}, ReasonJevError},
		{"bad body", &jevHoldReason{reason: ReasonBadResponse, err: errors.New("missing action")}, ReasonBadResponse},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng := &fakeEngine{armed: true}
			jev := &fakeJev{err: tc.err}
			d := newDecider(t, eng, jev)

			e := d.Tick(context.Background())
			if e.Gate.Reason != tc.reason {
				t.Fatalf("reason = %q, want %q", e.Gate.Reason, tc.reason)
			}
			if eng.orderCalls != 0 {
				t.Fatalf("order calls = %d, want 0", eng.orderCalls)
			}
			if jev.calls != 1 {
				t.Fatalf("jev calls = %d, want exactly 1 (no retry)", jev.calls)
			}
		})
	}
}

func TestExecutesOnStrongAnswer(t *testing.T) {
	eng := &fakeEngine{armed: true, orderResult: PlaceOrderResult{Executed: true, BrokerOrderID: "abc-1", Outcome: "executed"}}
	jev := &fakeJev{answer: strongAnswer("buy")}
	d := newDecider(t, eng, jev)

	e := d.Tick(context.Background())

	if !e.Gate.Passed || e.Order == nil || !e.Order.Placed {
		t.Fatalf("entry = %+v, want executed order", e)
	}
	if eng.lastOrder.Symbol != "SPY" || eng.lastOrder.Side != "buy" {
		t.Fatalf("order = %+v, want SPY buy", eng.lastOrder)
	}
	if want := 0.08164598; eng.lastOrder.Qty != want {
		t.Fatalf("qty = %v, want %v", eng.lastOrder.Qty, want)
	}
	if eng.lastOrder.OrderType != "market" || eng.lastOrder.Price != 612.40 {
		t.Fatalf("order = %+v, want market at midpoint", eng.lastOrder)
	}
}

func TestEngineBlockIsJournaled(t *testing.T) {
	eng := &fakeEngine{armed: true, orderResult: PlaceOrderResult{Executed: false, Outcome: "blocked:qty_disagrees_with_sizing"}}
	a := strongAnswer("sell")
	a.Probabilities = map[string]float64{"buy": 0.1, "sell": 0.8, "hold": 0.1}
	jev := &fakeJev{answer: a}
	d := newDecider(t, eng, jev)

	e := d.Tick(context.Background())

	if e.Gate.Passed {
		t.Fatal("gate passed on a blocked order")
	}
	if e.Gate.Reason != "blocked:qty_disagrees_with_sizing" {
		t.Fatalf("reason = %q", e.Gate.Reason)
	}
	if got := journalLines(t, d); len(got) != 1 || got[0].Order == nil || got[0].Order.BrokerReached {
		t.Fatalf("journal = %+v, want blocked order with broker_reached=false", got)
	}
}

func TestJournalIsAppendOnly(t *testing.T) {
	eng := &fakeEngine{armed: false}
	d := newDecider(t, eng, &fakeJev{answer: strongAnswer("buy")})

	d.Tick(context.Background())
	eng.armed = true
	eng.quote = defaultQuote()
	d.Tick(context.Background())

	if got := journalLines(t, d); len(got) != 2 {
		t.Fatalf("journal lines = %d, want 2", len(got))
	}
	info, err := os.Stat(d.Cfg.JournalPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o640 {
		t.Fatalf("journal mode = %o, want 640", perm)
	}
}

func TestMarketOpen(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	at := func(h, m int) time.Time {
		return time.Date(2026, time.November, 13, h, m, 0, 0, loc) // a Friday
	}
	cases := []struct {
		name string
		t    time.Time
		want bool
	}{
		{"before open", at(9, 29), false},
		{"at open", at(9, 30), true},
		{"midday", at(12, 0), true},
		{"last minute", at(15, 59), true},
		{"at close", at(16, 0), false},
		{"saturday", time.Date(2026, time.November, 14, 12, 0, 0, 0, loc), false},
		{"utc converted", time.Date(2026, time.November, 13, 15, 0, 0, 0, time.UTC), true}, // 10:00 ET
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MarketOpen(tc.t); got != tc.want {
				t.Fatalf("MarketOpen(%s) = %v, want %v", tc.t, got, tc.want)
			}
		})
	}
}

func TestRotationOneSymbolPerTick(t *testing.T) {
	cfg := Defaults()
	cfg.Symbols = []string{"AAPL", "MSFT", "SPY", "QQQ"}
	d := &Decider{Cfg: cfg}
	var got []string
	for i := 0; i < 5; i++ {
		got = append(got, d.NextSymbol())
	}
	want := []string{"AAPL", "MSFT", "SPY", "QQQ", "AAPL"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("rotation = %v, want %v", got, want)
		}
	}
}

func TestQuoteGuard(t *testing.T) {
	base := func() Quote {
		return Quote{Symbol: "SPY", Bid: 600.00, Ask: 600.60, Last: 600.30, LastUpdate: testStamp(10 * time.Second)}
	}
	cases := []struct {
		name   string
		mutate func(*Quote, *Config)
		reason string
	}{
		{"regular hours quote passes", func(*Quote, *Config) {}, ""},
		{"zero bid", func(q *Quote, _ *Config) { q.Bid = 0 }, ReasonQuoteInvalid},
		{"negative ask", func(q *Quote, _ *Config) { q.Ask = -1 }, ReasonQuoteInvalid},
		{"inverted book", func(q *Quote, _ *Config) { q.Bid, q.Ask = 601, 600 }, ReasonQuoteInvalid},
		{"crossed at zero spread", func(q *Quote, _ *Config) { q.Ask = q.Bid }, ReasonQuoteInvalid},
		{"wide spread", func(q *Quote, _ *Config) { q.Ask = 620 }, ReasonQuoteWide},
		{"spread at threshold passes", func(_ *Quote, c *Config) { c.MaxQuoteSpreadBPS = 10 }, ""},
		{"spread beyond threshold", func(_ *Quote, c *Config) { c.MaxQuoteSpreadBPS = 9 }, ReasonQuoteWide},
		{"missing timestamp", func(q *Quote, _ *Config) { q.LastUpdate = "" }, ReasonQuoteStale},
		{"garbage timestamp", func(q *Quote, _ *Config) { q.LastUpdate = "2026-11-13 10:00:00" }, ReasonQuoteStale},
		{"epoch timestamp passes", func(q *Quote, _ *Config) {
			q.LastUpdate = strconv.FormatInt(testNow.Add(-5*time.Second).Unix(), 10)
		}, ""},
		{"age at max passes", func(q *Quote, _ *Config) { q.LastUpdate = testStamp(60 * time.Second) }, ""},
		{"age beyond max", func(q *Quote, _ *Config) { q.LastUpdate = testStamp(61 * time.Second) }, ReasonQuoteStale},
		{"frozen four hours", func(q *Quote, _ *Config) { q.LastUpdate = testStamp(4 * time.Hour) }, ReasonQuoteStale},
		{"zero config uses defaults", func(q *Quote, c *Config) { *c = Config{} }, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := base()
			cfg := Defaults()
			tc.mutate(&q, &cfg)
			if got := QuoteGuard(q, testNow, cfg); got != tc.reason {
				t.Fatalf("QuoteGuard = %q, want %q", got, tc.reason)
			}
		})
	}
}

func TestTickSkipsUnusableQuotes(t *testing.T) {
	cases := []struct {
		name   string
		quote  Quote
		reason string
	}{
		{"wide spread", Quote{Symbol: "SPY", Bid: 100, Ask: 110, Last: 105, LastUpdate: testStamp(10 * time.Second)}, ReasonQuoteWide},
		{"inverted book", Quote{Symbol: "SPY", Bid: 613.10, Ask: 612.90, Last: 613, LastUpdate: testStamp(10 * time.Second)}, ReasonQuoteInvalid},
		{"zero bid", Quote{Symbol: "SPY", Bid: 0, Ask: 612.90, Last: 612.90, LastUpdate: testStamp(10 * time.Second)}, ReasonQuoteInvalid},
		{"missing timestamp", Quote{Symbol: "SPY", Bid: 612.30, Ask: 612.50, Last: 612.40}, ReasonQuoteStale},
		{"garbage timestamp", Quote{Symbol: "SPY", Bid: 612.30, Ask: 612.50, Last: 612.40, LastUpdate: "whenever"}, ReasonQuoteStale},
		{"frozen four hours", Quote{Symbol: "MSFT", Bid: 230.355, Ask: 230.375, Last: 230.365, LastUpdate: testStamp(4 * time.Hour)}, ReasonQuoteStale},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng := &fakeEngine{armed: true, quote: tc.quote, orderResult: PlaceOrderResult{Executed: true, Outcome: "executed"}}
			jev := &fakeJev{answer: strongAnswer("buy")}
			d := newDecider(t, eng, jev)

			e := d.Tick(context.Background())

			if e.Gate.Reason != tc.reason || e.Gate.Passed {
				t.Fatalf("gate = %+v, want skipped with %q", e.Gate, tc.reason)
			}
			if jev.calls != 0 {
				t.Errorf("jev calls = %d, want 0", jev.calls)
			}
			if eng.orderCalls != 0 {
				t.Errorf("order calls = %d, want 0", eng.orderCalls)
			}
			if e.Jev != nil || e.Order != nil {
				t.Errorf("entry = %+v, want no judge verdict and no order", e)
			}
			got := journalLines(t, d)
			if len(got) != 1 || got[0].Gate.Reason != tc.reason || got[0].Jev != nil {
				t.Fatalf("journal = %+v, want one %q skip with no jev", got, tc.reason)
			}
		})
	}
}

func TestFrozenQuoteRejectedOnConsecutiveTicks(t *testing.T) {
	eng := &fakeEngine{
		armed:       true,
		quote:       Quote{Symbol: "AAPL", Bid: 353.575, Ask: 353.595, Last: 353.585, LastUpdate: testStamp(10 * time.Second)},
		orderResult: PlaceOrderResult{Executed: true, BrokerOrderID: "abc-1", Outcome: "executed"},
	}
	jev := &fakeJev{answer: strongAnswer("buy")}
	d := newDecider(t, eng, jev)
	clock := testNow
	d.Now = func() time.Time { return clock }

	if e := d.Tick(context.Background()); !e.Gate.Passed {
		t.Fatalf("first tick = %+v, want it to pass on a fresh quote", e.Gate)
	}
	clock = testNow.Add(15 * time.Minute)
	e := d.Tick(context.Background())

	if e.Gate.Reason != ReasonQuoteStale || e.Gate.Passed {
		t.Fatalf("second tick gate = %+v, want %q", e.Gate, ReasonQuoteStale)
	}
	if jev.calls != 1 {
		t.Errorf("jev calls = %d, want 1 (stale quote never reaches the judge)", jev.calls)
	}
	if eng.orderCalls != 1 {
		t.Errorf("order calls = %d, want 1", eng.orderCalls)
	}
	got := journalLines(t, d)
	if len(got) != 2 || got[1].Jev != nil || got[1].Gate.Reason != ReasonQuoteStale {
		t.Fatalf("journal = %+v, want a quote_stale row with no judge verdict", got)
	}
}

func TestTickSkipsOutsideSession(t *testing.T) {
	// 2026-11-26 is Thanksgiving; 18:29Z is 13:29 in New York.
	holiday := time.Date(2026, time.November, 26, 18, 29, 0, 0, time.UTC)
	afterHours := time.Date(2026, time.November, 13, 21, 30, 0, 0, time.UTC) // 16:30 ET
	for _, tc := range []struct {
		name string
		at   time.Time
	}{
		{"thanksgiving", holiday},
		{"after close", afterHours},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := &fakeEngine{armed: true}
			jev := &fakeJev{answer: strongAnswer("buy")}
			d := newDecider(t, eng, jev)
			d.Now = func() time.Time { return tc.at }

			e := d.Tick(context.Background())

			if e.Gate.Reason != ReasonMarketClosed {
				t.Fatalf("reason = %q, want %q", e.Gate.Reason, ReasonMarketClosed)
			}
			if jev.calls != 0 || eng.armCalls != 0 || eng.quoteCalls != 0 || eng.orderCalls != 0 {
				t.Fatalf("jev=%d arm=%d quote=%d order=%d calls, want 0/0/0/0", jev.calls, eng.armCalls, eng.quoteCalls, eng.orderCalls)
			}
			if got := journalLines(t, d); len(got) != 1 || got[0].Gate.Reason != ReasonMarketClosed {
				t.Fatalf("journal = %+v, want one market_closed line", got)
			}
		})
	}
}

func TestMarketSession(t *testing.T) {
	at := func(y int, m time.Month, d, h, min int) time.Time {
		return time.Date(y, m, d, h, min, 0, 0, nyLocation)
	}
	cases := []struct {
		name string
		t    time.Time
		want bool
	}{
		{"regular hours", at(2026, time.November, 13, 10, 30), true},
		{"thanksgiving 2026", at(2026, time.November, 26, 13, 0), false},
		{"thanksgiving 2026 in utc", time.Date(2026, time.November, 26, 18, 29, 0, 0, time.UTC), false},
		{"christmas 2026", at(2026, time.December, 25, 11, 0), false},
		{"independence day observed 2026", at(2026, time.July, 3, 11, 0), false},
		{"good friday 2027", at(2027, time.March, 26, 11, 0), false},
		{"christmas observed 2027", at(2027, time.December, 24, 11, 0), false},
		{"juneteenth observed 2027", at(2027, time.June, 18, 11, 0), false},
		{"december 31 2027 trades", at(2027, time.December, 31, 11, 0), true},
		{"before open", at(2026, time.November, 13, 9, 29), false},
		{"at open", at(2026, time.November, 13, 9, 30), true},
		{"at close", at(2026, time.November, 13, 16, 0), false},
		{"saturday", at(2026, time.November, 14, 12, 0), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MarketSession(tc.t); got != tc.want {
				t.Fatalf("MarketSession(%s) = %v, want %v", tc.t, got, tc.want)
			}
		})
	}
}
