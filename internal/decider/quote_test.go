package decider

// Ported from PR #26 (ffd0cf2): quote guard coverage, adapted to the
// current scan/decide flow where Tick returns []Entry.

import (
	"context"
	"strconv"
	"testing"
	"time"
)

// testStamp is a RFC3339 quote stamp age old relative to testNow.
func testStamp(age time.Duration) string {
	return testNow.Add(-age).Format(time.RFC3339)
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

// TestTickSkipsUnusableQuotes pins that an unusable quote skips the tick
// before the judge: no Jev call, no order, and the journal line carries
// the guard reason with no Jev record.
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
		{"frozen four hours", Quote{Symbol: "SPY", Bid: 230.355, Ask: 230.375, Last: 230.365, LastUpdate: testStamp(4 * time.Hour)}, ReasonQuoteStale},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng := &fakeEngine{armed: true, quote: tc.quote, orderResult: PlaceOrderResult{Executed: true, Outcome: "executed"}}
			jev := &fakeJev{answer: strongAnswer("buy")}
			d := newDecider(t, eng, jev)

			e := only(t, d.Tick(context.Background()))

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

// TestFrozenQuoteRejectedOnConsecutiveTicks pins that a quote fetched
// once and never refreshed is rejected on the second tick once it ages
// past the guard's ceiling, even though the first tick traded on it.
func TestFrozenQuoteRejectedOnConsecutiveTicks(t *testing.T) {
	eng := &fakeEngine{
		armed:       true,
		quote:       Quote{Symbol: "SPY", Bid: 353.575, Ask: 353.595, Last: 353.585, LastUpdate: testStamp(10 * time.Second)},
		orderResult: PlaceOrderResult{Executed: true, BrokerOrderID: "abc-1", Outcome: "executed"},
	}
	jev := &fakeJev{answer: strongAnswer("buy")}
	d := newDecider(t, eng, jev)
	clock := testNow
	d.Now = func() time.Time { return clock }

	if e := only(t, d.Tick(context.Background())); !e.Gate.Passed {
		t.Fatalf("first tick = %+v, want it to pass on a fresh quote", e.Gate)
	}
	clock = testNow.Add(15 * time.Minute)
	e := only(t, d.Tick(context.Background()))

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

// TestTickSkipsOutsideSession pins that a tick outside the regular
// session or on a full-day NYSE holiday holds on market_closed before
// any outbound call — the scan, the quote, and the Jev call all never run.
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

			e := only(t, d.Tick(context.Background()))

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
