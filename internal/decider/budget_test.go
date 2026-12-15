package decider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// seedJournal writes raw journal lines so a test can stand in for a day's
// history written by an earlier process.
func seedJournalLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o640); err != nil {
		t.Fatalf("seed journal: %v", err)
	}
}

// TestCountJevCallsPerUTCDay pins what the cap counts: every call attempt
// on the target UTC date, whatever its outcome, and nothing else —
// previous days, other zones, or gate holds that never reached Jev.
func TestCountJevCallsPerUTCDay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "decisions.jsonl")
	seedJournalLines(t, path,
		`{"ts":"2023-11-14T01:00:00Z","jev":{"choice":"buy"},"gate":{"passed":true}}`,
		`{"ts":"2023-11-14T23:59:59Z","jev_called":true,"gate":{"reason":"jev_error"}}`,
		`{"ts":"2023-11-15T00:00:00Z","jev":{"choice":"buy"},"gate":{"passed":true}}`,
		`{"ts":"2023-11-14T23:30:00-05:00","jev":{"choice":"sell"},"gate":{"passed":true}}`, // 11-15T04:30Z
		`{"ts":"2023-11-14T12:00:00Z","gate":{"reason":"not_armed"}}`,
		`{"ts":"2023-11-14T12:00:00Z","jev":null,"gate":{"reason":"hold"}}`,
	)
	day := time.Date(2023, time.November, 14, 18, 0, 0, 0, time.UTC)
	got, err := countJevCalls(path, day)
	if err != nil {
		t.Fatalf("countJevCalls: %v", err)
	}
	if got != 2 {
		t.Fatalf("count = %d, want 2 (two UTC 11-14 attempts)", got)
	}
}

// TestCountJevCallsMissingJournalIsZero pins that a fresh deployment has
// nothing to count and is not treated as a failure.
func TestCountJevCallsMissingJournalIsZero(t *testing.T) {
	got, err := countJevCalls(filepath.Join(t.TempDir(), "absent.jsonl"), time.Now())
	if err != nil || got != 0 {
		t.Fatalf("count=%d err=%v, want 0/nil", got, err)
	}
}

// TestCountJevCallsCorruptJournalFails pins the fail-closed read: a line
// that cannot be parsed could be hiding a call, so it is an error.
func TestCountJevCallsCorruptJournalFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "decisions.jsonl")
	seedJournalLines(t, path, `{"ts":"2023-11-14T01:00:00Z","jev":{"choice":"bu`)
	if _, err := countJevCalls(path, time.Date(2023, time.November, 14, 0, 0, 0, 0, time.UTC)); err == nil {
		t.Fatal("countJevCalls on a truncated line = nil error, want error")
	}
}

// TestDailyCapStopsExactlyAtCap pins that the cap-th call happens, the
// next tick journals llm_budget, and no Jev call or order follows.
func TestDailyCapStopsExactlyAtCap(t *testing.T) {
	eng := &fakeEngine{armed: true, orderResult: PlaceOrderResult{Executed: true, BrokerOrderID: "abc-1", Outcome: "executed"}}
	jev := &fakeJev{answer: strongAnswer("buy")}
	d := newDecider(t, eng, jev)
	d.Cfg.LLMDailyCap = 2

	for i := 0; i < 2; i++ {
		e := only(t, d.Tick(context.Background()))
		if !e.Gate.Passed || e.Jev == nil || e.Order == nil || !e.Order.Placed {
			t.Fatalf("tick %d = %+v, want an executed order inside the cap", i+1, e)
		}
	}

	capped := only(t, d.Tick(context.Background()))
	if capped.Gate.Reason != ReasonLLMBudget {
		t.Fatalf("reason = %q, want %q", capped.Gate.Reason, ReasonLLMBudget)
	}
	if capped.Jev != nil || capped.Order != nil || capped.JevCalled {
		t.Fatalf("capped entry = %+v, want no jev call and no order", capped)
	}
	if jev.calls != 2 || eng.orderCalls != 2 {
		t.Fatalf("jev=%d order=%d, want exactly 2/2", jev.calls, eng.orderCalls)
	}
	lines := journalLines(t, d)
	if len(lines) != 3 || lines[2].Gate.Reason != ReasonLLMBudget {
		t.Fatalf("journal = %+v, want two calls then one llm_budget line", lines)
	}
}

// TestDailyCapResetsAtUTCMidnight pins that the tally is per UTC calendar
// day: a new day's first tick may spend again with no other reset. Both
// ticks sit inside regular trading hours since Tick now holds outside the
// session; the UTC calendar date still rolls from Wednesday to Thursday.
func TestDailyCapResetsAtUTCMidnight(t *testing.T) {
	now := time.Date(2026, time.December, 9, 20, 0, 0, 0, time.UTC) // 15:00 ET Wed, regular session
	eng := &fakeEngine{armed: true, orderResult: PlaceOrderResult{Executed: true, Outcome: "executed"}}
	jev := &fakeJev{answer: strongAnswer("buy")}
	d := newDecider(t, eng, jev)
	d.Cfg.LLMDailyCap = 1
	d.Now = func() time.Time { return now }
	eng.quote.LastUpdate = now.Add(-10 * time.Second).Format(time.RFC3339)

	if e := only(t, d.Tick(context.Background())); !e.Gate.Passed {
		t.Fatalf("day 1 first tick = %+v, want a call", e)
	}
	if e := only(t, d.Tick(context.Background())); e.Gate.Reason != ReasonLLMBudget {
		t.Fatalf("day 1 second tick = %q, want %q", e.Gate.Reason, ReasonLLMBudget)
	}

	now = time.Date(2026, time.December, 10, 15, 0, 0, 0, time.UTC) // 10:00 ET Thu, next UTC day
	eng.quote.LastUpdate = now.Add(-10 * time.Second).Format(time.RFC3339)
	e := only(t, d.Tick(context.Background()))
	if !e.Gate.Passed || e.Jev == nil {
		t.Fatalf("day 2 tick = %+v, want the cap to reset at UTC midnight", e)
	}
	if jev.calls != 2 {
		t.Fatalf("jev calls = %d, want 2 (one per day)", jev.calls)
	}
}

// TestDailyCapCountsExistingJournal pins that the tally survives a
// restart: calls already recorded today by a previous process count, so
// the first tick after a restart makes none once the day is spent.
func TestDailyCapCountsExistingJournal(t *testing.T) {
	eng := &fakeEngine{armed: true}
	jev := &fakeJev{answer: strongAnswer("buy")}
	d := newDecider(t, eng, jev)
	d.Cfg.LLMDailyCap = 2
	d.Cfg.ScanBatch = 1

	ts := d.Now().UTC().Format(time.RFC3339)
	seedJournalLines(t, d.Cfg.JournalPath,
		`{"ts":"`+ts+`","jev":{"choice":"buy"},"gate":{"passed":true}}`,
		`{"ts":"`+ts+`","jev_called":true,"gate":{"reason":"bad_response"}}`,
	)

	e := only(t, d.Tick(context.Background()))
	if e.Gate.Reason != ReasonLLMBudget {
		t.Fatalf("reason = %q, want %q", e.Gate.Reason, ReasonLLMBudget)
	}
	if jev.calls != 0 || eng.orderCalls != 0 || eng.quoteCalls != 0 {
		t.Fatalf("jev=%d order=%d quote=%d, want 0/0/0", jev.calls, eng.orderCalls, eng.quoteCalls)
	}
}

// TestDailyCapFailsClosedOnUnreadableJournal pins that a journal the cap
// cannot count is treated as a spent budget, not as a free pass.
func TestDailyCapFailsClosedOnUnreadableJournal(t *testing.T) {
	eng := &fakeEngine{armed: true, orderResult: PlaceOrderResult{Executed: true, Outcome: "executed"}}
	jev := &fakeJev{answer: strongAnswer("buy")}
	d := newDecider(t, eng, jev)
	// A directory at the journal path opens but cannot be read as lines.
	d.Cfg.JournalPath = t.TempDir()

	e := only(t, d.Tick(context.Background()))
	if e.Gate.Reason != ReasonLLMBudget {
		t.Fatalf("reason = %q, want %q", e.Gate.Reason, ReasonLLMBudget)
	}
	if e.Error == "" {
		t.Fatal("error text is empty, want the journal read failure")
	}
	if jev.calls != 0 || eng.orderCalls != 0 {
		t.Fatalf("jev=%d order=%d, want 0/0", jev.calls, eng.orderCalls)
	}
}

// TestFailedJevCallSpendsBudget pins that a call that failed still counts:
// the cap is on calls made, not on answers received.
func TestFailedJevCallSpendsBudget(t *testing.T) {
	eng := &fakeEngine{armed: true}
	jev := &fakeJev{err: &jevHoldReason{reason: ReasonJevError, err: errors.New("dial tcp: timeout")}}
	d := newDecider(t, eng, jev)
	d.Cfg.LLMDailyCap = 1

	if e := only(t, d.Tick(context.Background())); e.Gate.Reason != ReasonJevError {
		t.Fatalf("first tick = %q, want %q", e.Gate.Reason, ReasonJevError)
	}
	if e := only(t, d.Tick(context.Background())); e.Gate.Reason != ReasonLLMBudget {
		t.Fatalf("second tick = %q, want %q", e.Gate.Reason, ReasonLLMBudget)
	}
	if jev.calls != 1 {
		t.Fatalf("jev calls = %d, want 1 (the failed attempt spent the day)", jev.calls)
	}
}

// TestDailyCapStopsMidBatch pins the per-candidate check: a batch with
// more candidates than calls left spends what is left and journals the
// rest on llm_budget, ordering nothing for them.
func TestDailyCapStopsMidBatch(t *testing.T) {
	eng := &fakeEngine{armed: true, orderResult: PlaceOrderResult{Executed: true, Outcome: "executed"}}
	jev := &fakeJev{answer: strongAnswer("buy")}
	d := newDecider(t, eng, jev)
	d.Cfg.Symbols = []string{"AAA", "BBB", "CCC"}
	d.Cfg.ScanBatch = 3
	d.Cfg.LLMDailyCap = 1

	entries := d.Tick(context.Background())
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(entries))
	}
	if !entries[0].Gate.Passed || entries[0].Symbol != "AAA" {
		t.Fatalf("first entry = %+v, want the first candidate executed", entries[0])
	}
	for _, e := range entries[1:] {
		if e.Gate.Reason != ReasonLLMBudget || e.Jev != nil || e.Order != nil {
			t.Fatalf("entry %s = %+v, want llm_budget with no call", e.Symbol, e)
		}
	}
	if jev.calls != 1 || eng.orderCalls != 1 {
		t.Fatalf("jev=%d order=%d, want 1/1", jev.calls, eng.orderCalls)
	}
}
