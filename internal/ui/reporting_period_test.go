package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/jomakori/tickerlight/internal/decisionsread"
	"github.com/jomakori/tickerlight/internal/status"
	"github.com/jomakori/tickerlight/internal/tickerdata"
)

// liveView is a view backed by real rows and a readable engine snapshot.
func liveView(now time.Time, snap status.Snapshot) View {
	v := NewView(tickerdata.Sample(), now)
	v.Source = "attempt journal"
	v.Status = snap
	return v
}

// Defect 5: a disarmed day is not a day of holds. Only hold reasons count as
// Held; the arm refusals get their own tile.
func TestWindows_HeldCountsHoldsNotArmRefusals(t *testing.T) {
	v := liveView(tickerdata.SampleNow, status.Snapshot{})
	v.Decisions = []decisionsread.Entry{
		{Time: tickerdata.SampleNow, Symbol: "SPY", Gate: decisionsread.Gate{Reason: "not_armed"}},
		{Time: tickerdata.SampleNow, Symbol: "SPY", Gate: decisionsread.Gate{Reason: "not_armed_missing_file"}},
		{Time: tickerdata.SampleNow, Symbol: "QQQ", Gate: decisionsread.Gate{Reason: "hold"}},
		{Time: tickerdata.SampleNow, Symbol: "QQQ", Gate: decisionsread.Gate{Reason: "low_confidence"}},
		{Time: tickerdata.SampleNow, Symbol: "IWM", Error: "jev_timeout"},
	}

	d := v.DecisionsPage()
	if d.HeldCount != 2 {
		t.Errorf("HeldCount = %d, want 2 (hold + low_confidence)", d.HeldCount)
	}
	if d.RefusedAtGate != 2 {
		t.Errorf("RefusedAtGate = %d, want 2 (the two arm refusals)", d.RefusedAtGate)
	}
	html := render(t, Decisions(d))
	if !strings.Contains(html, "Refused at gate") {
		t.Errorf("decisions page has no 'Refused at gate' tile")
	}
	if !strings.Contains(html, "Held · all time") {
		t.Errorf("Held tile does not name its window")
	}
}

// Defect 6: latency is the median over rows that carry a Jev answer, and the
// sample size is printed. Arm refusals never called Jev, so their latency is
// not a fast round trip.
func TestWindows_LatencyUsesJevRowsOnly(t *testing.T) {
	v := liveView(tickerdata.SampleNow, status.Snapshot{})
	v.Decisions = []decisionsread.Entry{
		{Time: tickerdata.SampleNow, Symbol: "SPY", Jev: &decisionsread.Jev{Choice: "buy"}, LatencyMS: 100},
		{Time: tickerdata.SampleNow, Symbol: "QQQ", Jev: &decisionsread.Jev{Choice: "hold"}, LatencyMS: 300},
		{Time: tickerdata.SampleNow, Symbol: "IWM", Gate: decisionsread.Gate{Reason: "not_armed"}, LatencyMS: 5000},
	}

	d := v.DecisionsPage()
	if d.LatencyN != 2 {
		t.Errorf("LatencyN = %d, want 2 Jev rows", d.LatencyN)
	}
	if d.P50LatencyMS != 200 {
		t.Errorf("P50LatencyMS = %d, want 200 over the Jev rows only", d.P50LatencyMS)
	}
	if d.LatencyMaxMS != 300 {
		t.Errorf("LatencyMaxMS = %d, want 300", d.LatencyMaxMS)
	}
	html := render(t, Decisions(d))
	if !strings.Contains(html, "2 scored") {
		t.Errorf("decisions page does not print the latency sample size")
	}
}

// Defect 7: a day with no real fills says so, and a zero-size fill does not put
// $0.00 on the card as if the day were flat.
func TestWindows_PnLNeedsRealFills(t *testing.T) {
	now := tickerdata.SampleNow
	v := liveView(now, status.Snapshot{})
	v.Rows = []tickerdata.Attempt{
		{ID: 1, TS: now.Add(-time.Hour), Symbol: "SPY", Outcome: tickerdata.Filled, Qty: 0, Px: 0, Notional: 0, PnL: 0},
	}
	o := v.Overview()
	if o.DayFills != 0 || o.DayPnL != 0 {
		t.Fatalf("day = %d fills / %.2f, want no fills counted", o.DayFills, o.DayPnL)
	}
	html := render(t, Overview(o))
	if !strings.Contains(html, "no filled attempts in 24h") {
		t.Errorf("overview with no filled attempts does not say so")
	}

	v.Rows = append(v.Rows, tickerdata.Attempt{ID: 2, TS: now.Add(-time.Hour), Symbol: "QQQ", Outcome: tickerdata.Filled, Notional: 49.5, PnL: 1.25})
	o = v.Overview()
	if o.DayFills != 1 || o.DayPnL != 1.25 {
		t.Errorf("day = %d fills / %.2f, want the one real fill", o.DayFills, o.DayPnL)
	}
	if strings.Contains(render(t, Overview(o)), "no filled attempts in 24h") {
		t.Errorf("overview hides a real fill behind the empty state")
	}
}

// Defect 8: panels carry the age of the snapshot behind them and call it stale
// past a day.
func TestWindows_PanelsCarryFreshness(t *testing.T) {
	now := tickerdata.SampleNow
	fresh := liveView(now, status.Snapshot{Available: true, UpdatedAt: now.Add(-2 * time.Hour)})
	if got := fresh.AsOfLabel(); !strings.Contains(got, "data as of") || strings.Contains(got, "stale") {
		t.Errorf("fresh AsOfLabel = %q, want a plain 'data as of' line", got)
	}
	old := liveView(now, status.Snapshot{Available: true, UpdatedAt: now.Add(-30 * time.Hour)})
	if got := old.AsOfLabel(); !strings.Contains(got, "stale") {
		t.Errorf("old AsOfLabel = %q, want a stale flag past 24h", got)
	}
	none := liveView(now, status.Snapshot{})
	if got := none.AsOfLabel(); got != "data as of unknown" {
		t.Errorf("unreadable snapshot AsOfLabel = %q, want 'data as of unknown'", got)
	}
	if html := render(t, Journal(none.Journal())); !strings.Contains(html, "data as of unknown") {
		t.Errorf("journal panel carries no freshness line")
	}
}
