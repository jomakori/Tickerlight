package decider

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomakori/tickerlight/internal/marketdata"
)

// fakeBarSource is the scan's bar source. It records how many calls were in
// flight at once so the concurrency ceiling is measured, not assumed.
type fakeBarSource struct {
	mu    sync.Mutex
	calls int

	noBars map[string]bool
	errs   map[string]error

	inFlight int
	maxSeen  int
	holdFor  time.Duration
}

func (f *fakeBarSource) Bars(_ context.Context, symbol string) ([]marketdata.Bar, error) {
	f.mu.Lock()
	f.calls++
	f.inFlight++
	if f.inFlight > f.maxSeen {
		f.maxSeen = f.inFlight
	}
	hold := f.holdFor
	f.mu.Unlock()

	if hold > 0 {
		time.Sleep(hold)
	}

	f.mu.Lock()
	f.inFlight--
	f.mu.Unlock()

	if err, ok := f.errs[symbol]; ok {
		return nil, err
	}
	if f.noBars[symbol] {
		// Wrapped on purpose: the decider must read ErrNoBars through
		// the chain, as a real feed would add its own context.
		return nil, fmt.Errorf("feed %s: %w", symbol, marketdata.ErrNoBars)
	}
	// A short but complete series: the exit plan needs an ATR window and
	// the screen needs two bars to compute a return.
	bars := make([]marketdata.Bar, 30)
	for i := range bars {
		close := 100 + float64(i%3)
		bars[i] = marketdata.Bar{
			TS:     time.Unix(1_700_000_000, 0).UTC().Add(time.Duration(i) * 24 * time.Hour),
			Open:   close,
			High:   close + 1,
			Low:    close - 1,
			Close:  close,
			Volume: 1_000_000,
		}
	}
	return bars, nil
}

func (f *fakeBarSource) called() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeBarSource) maxConcurrent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.maxSeen
}

// fixtureUniverse is ten names so a batch of ten is the whole list and a
// batch of four wraps three times before repeating.
func fixtureUniverse() []string {
	out := make([]string, 10)
	for i := range out {
		out[i] = fmt.Sprintf("S%02d", i)
	}
	return out
}

// newScanDecider builds a decider over the fixture universe with all
// state in a temp dir: journal, cursor, no network.
func newScanDecider(t *testing.T, eng *fakeEngine, jev *fakeJev, bars *fakeBarSource, batch int) *Decider {
	t.Helper()
	dir := t.TempDir()
	cfg := Defaults()
	cfg.Symbols = fixtureUniverse()
	cfg.ScanBatch = batch
	cfg.JournalPath = filepath.Join(dir, "decisions.jsonl")
	cfg.CursorPath = filepath.Join(dir, "cursor.json")
	if bars == nil {
		bars = &fakeBarSource{}
	}
	return &Decider{
		Cfg:          cfg,
		Engine:       eng,
		Jev:          jev,
		Bars:         bars.Bars,
		IntradayBars: func(context.Context, string) ([]marketdata.Bar, error) { return fakeIntradayBarsUp(), nil },
		Now:          func() time.Time { return time.Unix(1_700_000_000, 0) },
	}
}

func entrySymbols(entries []Entry) string {
	symbols := make([]string, 0, len(entries))
	for _, e := range entries {
		symbols = append(symbols, e.Symbol)
	}
	return strings.Join(symbols, ",")
}

func cursorIndex(t *testing.T, d *Decider) int {
	t.Helper()
	index, err := readCursor(d.Cfg.CursorPath)
	if err != nil {
		t.Fatalf("read cursor: %v", err)
	}
	return index
}

// TestScanSkipsNoBarsSymbols is the ticket's fixture: ten symbols, two
// without bars. The batch counts the two skips, screens the rest, and
// sends only the screen winners on — inside the top three here, so the
// skipped symbols never reach a quote, a Jev call or an order.
func TestScanSkipsNoBarsSymbols(t *testing.T) {
	bars := &fakeBarSource{noBars: map[string]bool{"S03": true, "S07": true}}
	eng := &fakeEngine{armed: true, quote: defaultQuote()}
	jev := &fakeJev{answer: strongAnswer("hold")}
	d := newScanDecider(t, eng, jev, bars, 10)

	entries := d.Tick(context.Background())

	if len(entries) != d.topN() {
		t.Fatalf("candidates = %d, want %d (%s)", len(entries), d.topN(), entrySymbols(entries))
	}
	for _, e := range entries {
		if e.ScanTotal != 10 || e.ScanFailed != 2 {
			t.Fatalf("%s scan = %d/%d, want 10/2", e.Symbol, e.ScanTotal, e.ScanFailed)
		}
		if e.Symbol == "S03" || e.Symbol == "S07" {
			t.Fatalf("evaluated %s, want no symbol that failed to price", e.Symbol)
		}
	}
	if jev.calls != d.topN() {
		t.Errorf("jev calls = %d, want %d (only screen winners are sent on)", jev.calls, d.topN())
	}
	if quoted := eng.symbolsQuoted(); len(quoted) != d.topN() {
		t.Errorf("quoted = %v, want the %d screen winners", quoted, d.topN())
	}
	if eng.orderCalls != 0 {
		t.Errorf("orders = %d, want 0 on hold answers", eng.orderCalls)
	}
	if got := cursorIndex(t, d); got != 0 {
		t.Errorf("cursor = %d, want 0 after a full-universe batch", got)
	}
}

// TestScanCursorAdvancesByBatchAndWraps pins the cursor arithmetic: it
// moves by the batch size, not by the survivor count, and wraps.
func TestScanCursorAdvancesByBatchAndWraps(t *testing.T) {
	eng := &fakeEngine{armed: true, quote: defaultQuote()}
	jev := &fakeJev{answer: strongAnswer("hold")}
	d := newScanDecider(t, eng, jev, nil, 4)

	cases := []int{4, 8, 2, 6}
	for i, want := range cases {
		entries := d.Tick(context.Background())
		if len(entries) != d.topN() {
			t.Fatalf("tick %d candidates = %d, want %d", i+1, len(entries), d.topN())
		}
		if got := cursorIndex(t, d); got != want {
			t.Fatalf("tick %d cursor = %d, want %d", i+1, got, want)
		}
	}
}

// TestScanResumesFromPersistedCursor proves the cursor survives a process
// restart: a second Decider built from the same config picks up mid-list
// instead of restarting at the head.
func TestScanResumesFromPersistedCursor(t *testing.T) {
	eng := &fakeEngine{armed: true, quote: defaultQuote()}
	jev := &fakeJev{answer: strongAnswer("hold")}
	first := newScanDecider(t, eng, jev, nil, 4)
	if err := writeCursor(first.Cfg.CursorPath, 6); err != nil {
		t.Fatal(err)
	}

	restarted := &Decider{Cfg: first.Cfg, Engine: eng, Jev: jev, Bars: first.Bars, IntradayBars: first.IntradayBars, Now: first.Now}
	entries := restarted.Tick(context.Background())
	if len(entries) != restarted.topN() {
		t.Fatalf("resumed candidates = %d (%s), want %d", len(entries), entrySymbols(entries), restarted.topN())
	}
	if got := cursorIndex(t, restarted); got != 0 {
		t.Fatalf("cursor = %d, want 0 after wrapping", got)
	}
}

// TestScanFetchFailureFailsClosed: a screen winner whose quote fails is
// journalled with fetch_error and places no order, and the failure closes
// that symbol only — never the other winners in the batch.
func TestScanFetchFailureFailsClosed(t *testing.T) {
	eng := &fakeEngine{armed: true, quote: defaultQuote(), quoteErrs: map[string]error{"S01": fmt.Errorf("dial tcp: timeout")}}
	jev := &fakeJev{answer: strongAnswer("buy")}
	d := newScanDecider(t, eng, jev, &fakeBarSource{noBars: map[string]bool{"S09": true}}, 10)

	entries := d.Tick(context.Background())

	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3 (%s)", len(entries), entrySymbols(entries))
	}
	var failed *Entry
	for i := range entries {
		if entries[i].Symbol == "S01" {
			failed = &entries[i]
		}
	}
	if failed == nil {
		t.Fatal("no entry for the symbol whose quote failed")
	}
	if failed.Gate.Reason != ReasonFetchError || failed.Gate.Passed || failed.Order != nil {
		t.Fatalf("S01 entry = %+v, want reason %q and no order", failed, ReasonFetchError)
	}
	if failed.ScanTotal != 10 || failed.ScanFailed != 1 {
		t.Errorf("S01 scan = %d/%d, want 10/1", failed.ScanTotal, failed.ScanFailed)
	}
	for _, symbol := range eng.orderedSymbols() {
		if symbol == "S01" || symbol == "S09" {
			t.Fatalf("order placed for %s, want none for a symbol that failed to price", symbol)
		}
	}
	if eng.orderCalls != 2 {
		t.Errorf("orders = %d, want 2 (one per other screen winner)", eng.orderCalls)
	}
	if got, _ := eng.callCounts(); got != 3 {
		t.Errorf("quote calls = %d, want 3 (screen winners only, no retry)", got)
	}
}

// TestScanAllSkippedStillJournals: a batch with nothing to evaluate still
// records the scan shape, so a silent universe outage is visible.
func TestScanAllSkippedStillJournals(t *testing.T) {
	all := map[string]bool{}
	for _, s := range fixtureUniverse() {
		all[s] = true
	}
	d := newScanDecider(t,
		&fakeEngine{armed: true},
		&fakeJev{answer: strongAnswer("buy")},
		&fakeBarSource{noBars: all}, 10)

	entries := d.Tick(context.Background())

	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1 summary entry", len(entries))
	}
	e := entries[0]
	if e.Gate.Reason != ReasonNoSymbols || e.ScanTotal != 10 || e.ScanFailed != 10 {
		t.Fatalf("summary = %+v, want reason %q with 10/10", e, ReasonNoSymbols)
	}
	if e.Jev != nil || e.Order != nil {
		t.Error("summary entry carries a decision, want none")
	}
}

// TestScanBoundsConcurrency measures the in-flight ceiling rather than
// trusting the semaphore: with a slow source every slot fills.
func TestScanBoundsConcurrency(t *testing.T) {
	bars := &fakeBarSource{holdFor: 2 * time.Millisecond}
	eng := &fakeEngine{armed: true, quote: defaultQuote()}
	jev := &fakeJev{answer: strongAnswer("hold")}
	d := newScanDecider(t, eng, jev, bars, 10)

	d.Tick(context.Background())

	if got := bars.maxConcurrent(); got > scanConcurrency {
		t.Fatalf("max in flight = %d, want <= %d", got, scanConcurrency)
	}
	if got := bars.maxConcurrent(); got < 2 {
		t.Fatalf("max in flight = %d, want the batch to run in parallel", got)
	}
	if got := bars.called(); got != 10 {
		t.Fatalf("bar calls = %d, want 10", got)
	}
}

// TestScanCorruptCursorHolds: an unreadable cursor must not silently
// restart at zero and must not trade.
func TestScanCorruptCursorHolds(t *testing.T) {
	eng := &fakeEngine{armed: true, quote: defaultQuote()}
	jev := &fakeJev{answer: strongAnswer("buy")}
	d := newScanDecider(t, eng, jev, nil, 4)
	if err := os.WriteFile(d.Cfg.CursorPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	entries := d.Tick(context.Background())

	if len(entries) != 1 || entries[0].Gate.Reason != ReasonCursorError {
		t.Fatalf("entries = %+v, want one %q entry", entries, ReasonCursorError)
	}
	if jev.calls != 0 || eng.orderCalls != 0 {
		t.Errorf("jev calls = %d, orders = %d, want 0/0", jev.calls, eng.orderCalls)
	}
}

// TestScanCursorWriteFailureHolds: if the cursor directory is gone the
// tick holds before evaluating, so a restart cannot replay traded symbols.
func TestScanCursorWriteFailureHolds(t *testing.T) {
	eng := &fakeEngine{armed: true, quote: defaultQuote()}
	jev := &fakeJev{answer: strongAnswer("buy")}
	d := newScanDecider(t, eng, jev, nil, 4)
	d.Cfg.CursorPath = filepath.Join(t.TempDir(), "missing-dir", "cursor.json")

	entries := d.Tick(context.Background())

	if len(entries) != 1 || entries[0].Gate.Reason != ReasonCursorError {
		t.Fatalf("entries = %+v, want one %q entry", entries, ReasonCursorError)
	}
	if jev.calls != 0 || eng.orderCalls != 0 {
		t.Errorf("jev calls = %d, orders = %d, want 0/0", jev.calls, eng.orderCalls)
	}
}

// TestDisarmedStillScansButPlacesNoOrders: the disarm guard now runs
// after the batch scan, so a disarmed engine still fetches bars, advances
// the cursor, and journals scan counts, but still places no order and
// makes no Jev call.
func TestDisarmedStillScansButPlacesNoOrders(t *testing.T) {
	bars := &fakeBarSource{}
	jev := &fakeJev{answer: strongAnswer("buy")}
	eng := &fakeEngine{armed: false}
	d := newScanDecider(t, eng, jev, bars, 4)

	entries := d.Tick(context.Background())

	if len(entries) != 1 || entries[0].Gate.Reason != ReasonNotArmed {
		t.Fatalf("entries = %+v, want one %q entry", entries, ReasonNotArmed)
	}
	if entries[0].ScanTotal == 0 {
		t.Errorf("ScanTotal = %d, want > 0 (the scan ran before the arm gate)", entries[0].ScanTotal)
	}
	if bars.called() == 0 {
		t.Errorf("bar calls = %d, want > 0 while disarmed", bars.called())
	}
	if got := cursorIndex(t, d); got != 4 {
		t.Errorf("cursor = %d, want 4 (advanced by the batch despite the disarm)", got)
	}
	if jev.calls != 0 || eng.orderCalls != 0 {
		t.Errorf("jev=%d order=%d calls, want 0/0", jev.calls, eng.orderCalls)
	}
	// The scan prices from bars alone: a disarmed tick never asks the
	// venue for a quote, so the spread guard cannot inflate scan_failed.
	if got, _ := eng.callCounts(); got != 0 {
		t.Errorf("quote calls = %d, want 0 while disarmed", got)
	}
}

// TestKilledStillScansButPlacesNoOrders: the kill guard, like the disarm
// guard, runs after the batch scan — the kill switch blocks every order
// and Jev call but never the scan itself.
func TestKilledStillScansButPlacesNoOrders(t *testing.T) {
	bars := &fakeBarSource{}
	jev := &fakeJev{answer: strongAnswer("buy")}
	eng := &fakeEngine{armed: true, killed: true}
	d := newScanDecider(t, eng, jev, bars, 4)

	entries := d.Tick(context.Background())

	if len(entries) != 1 || entries[0].Gate.Reason != ReasonKilled {
		t.Fatalf("entries = %+v, want one %q entry", entries, ReasonKilled)
	}
	if entries[0].ScanTotal == 0 {
		t.Errorf("ScanTotal = %d, want > 0 (the scan ran before the kill gate)", entries[0].ScanTotal)
	}
	if bars.called() == 0 {
		t.Errorf("bar calls = %d, want > 0 while killed", bars.called())
	}
	if jev.calls != 0 || eng.orderCalls != 0 {
		t.Errorf("jev=%d order=%d calls, want 0/0", jev.calls, eng.orderCalls)
	}
}
