package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jomakori/tickerlight/internal/status"
	"github.com/jomakori/tickerlight/internal/tickerdata"
)

func mustTS(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return ts
}

func TestUSDRendersMoney(t *testing.T) {
	for _, c := range []struct {
		in   float64
		want string
	}{
		{0, "$0.00"},
		{12.4, "$12.40"},
		{-8.15, "−$8.15"},
		{1234.5, "$1,234.50"},
		{1234567.89, "$1,234,567.89"},
		{1.999, "$2.00"}, // cents must carry, never print "1.100"
	} {
		if got := USD(c.in); got != c.want {
			t.Errorf("USD(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestUSDSignedAlwaysSigns(t *testing.T) {
	for _, c := range []struct {
		in   float64
		want string
	}{
		{12.4, "+$12.40"},
		{-8.15, "−$8.15"},
		{0, "$0.00"},
	} {
		if got := USDSigned(c.in); got != c.want {
			t.Errorf("USDSigned(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestPct(t *testing.T) {
	for _, c := range []struct {
		in   float64
		d    int
		want string
	}{
		{0, 0, "0%"},
		{0.69, 0, "69%"},
		{0.1234, 1, "12.3%"},
		{1.0, 0, "100%"},
		{0.05, 0, "5%"},
	} {
		if got := Pct(c.in, c.d); got != c.want {
			t.Errorf("Pct(%v, %d) = %q, want %q", c.in, c.d, got, c.want)
		}
	}
}

func TestQtyPxPad4(t *testing.T) {
	for in, want := range map[float64]string{1: "1", 10: "10", 0.25: "0.25", 2.5: "2.5", 0.5: "0.50"} {
		if got := Qty(in); got != want {
			t.Errorf("Qty(%v) = %q, want %q", in, got, want)
		}
	}
	if got := Px(187.4); got != "$187.40" {
		t.Errorf("Px(187.4) = %q", got)
	}
	if got := Pad4(4); got != "0004" {
		t.Errorf("Pad4(4) = %q", got)
	}
	if got := Pad4(12345); got != "12345" {
		t.Errorf("Pad4(12345) = %q", got)
	}
}

func TestClocks(t *testing.T) {
	ts := mustTS(t, "2026-10-30T09:12:04Z")
	if got := HMS(ts); got != "09:12:04Z" {
		t.Errorf("HMS = %q", got)
	}
	if got := MD(ts); got != "10-30" {
		t.Errorf("MD = %q", got)
	}
}

func TestCooldownText(t *testing.T) {
	for in, want := range map[int]string{0: "READY", -5: "READY", 65: "01:05", 720: "12:00"} {
		if got := CooldownText(in); got != want {
			t.Errorf("CooldownText(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestReasonTextNamesTheActualGate(t *testing.T) {
	// The sentence names the gate that refused, and carries no money figure or
	// threshold the console cannot read from the engine: an invented cap is how
	// the old panel blamed a $500 limit for a $0 blocked order.
	capReason := ReasonText(tickerdata.Attempt{Outcome: tickerdata.Cap})
	if !strings.Contains(capReason, "cap") || strings.Contains(capReason, "$") {
		t.Errorf("cap reason = %q, want the cap gate named and no dollar figure", capReason)
	}
	judge := ReasonText(tickerdata.Attempt{Outcome: tickerdata.Judge, P: 0.42})
	if !strings.Contains(judge, "0.42") || strings.Contains(judge, "0.60") {
		t.Errorf("judge reason = %q, want the recorded p and no invented threshold", judge)
	}
	arm := ReasonText(tickerdata.Attempt{Outcome: tickerdata.Arm, Detail: "not_armed_missing_file"})
	if !strings.Contains(arm, "arm gate") {
		t.Errorf("arm reason = %q, want the arm gate named", arm)
	}
	venue := ReasonText(tickerdata.Attempt{Outcome: tickerdata.Venue, Venue: "binance-testnet", Detail: "insufficient margin"})
	if !strings.Contains(venue, "BINANCE") || !strings.Contains(venue, "insufficient margin") {
		t.Errorf("venue reason = %q, want venue and detail", venue)
	}
	kill := ReasonText(tickerdata.Attempt{Outcome: tickerdata.Kill, Detail: "operator halt"})
	if !strings.Contains(kill, "kill switch") || !strings.Contains(kill, "operator halt") {
		t.Errorf("kill reason = %q", kill)
	}
	if got := ReasonText(tickerdata.Attempt{Outcome: tickerdata.Filled}); got != "Filled" {
		t.Errorf("filled reason = %q", got)
	}
}

// A row read from the real journal carries the server's own reason code and
// no probability. The console must repeat that code rather than compute a
// cap sentence from the sample policy, which would name a limit that was
// never in force.
func TestReasonTextPrefersTheJournalledReason(t *testing.T) {
	capRow := ReasonText(tickerdata.Attempt{
		Outcome:  tickerdata.Cap,
		Notional: 1200,
		Detail:   "position_size_cap_exceeded",
	})
	if !strings.Contains(capRow, "position_size_cap_exceeded") {
		t.Fatalf("cap reason = %q, want the journalled reason code", capRow)
	}
	if strings.Contains(capRow, "$500") {
		t.Fatalf("cap reason = %q, want no invented sample limit", capRow)
	}

	judgeRow := ReasonText(tickerdata.Attempt{
		Outcome: tickerdata.Judge,
		Detail:  "judge_below_threshold",
	})
	if !strings.Contains(judgeRow, "judge_below_threshold") {
		t.Fatalf("judge reason = %q, want the journalled reason code", judgeRow)
	}
	if strings.Contains(judgeRow, "p=") {
		t.Fatalf("judge reason = %q, want no fabricated probability", judgeRow)
	}
}

func TestStageStatesWalkTheChain(t *testing.T) {
	for _, c := range []struct {
		o    tickerdata.Outcome
		want []string
	}{
		{tickerdata.Filled, []string{"passed", "passed", "passed", "passed"}},
		{tickerdata.Judge, []string{"passed", "blocked", "not reached", "not reached"}},
		{tickerdata.Cap, []string{"passed", "passed", "blocked", "not reached"}},
		{tickerdata.Kill, []string{"passed", "passed", "blocked", "not reached"}},
		{tickerdata.Venue, []string{"passed", "passed", "passed", "failed"}},
	} {
		got := StageStates(c.o)
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("%s: StageStates = %v, want %v", c.o, got, c.want)
		}
	}
}

func TestJournalURLCarriesOnlyRealFilterState(t *testing.T) {
	for _, c := range []struct {
		name string
		f    tickerdata.Filter
		sel  int
		want string
	}{
		{"empty", tickerdata.Filter{}, 0, "/journal"},
		{"all is the default", tickerdata.Filter{Outcome: "all", Venue: "all", Symbol: "all"}, 0, "/journal"},
		{"one filter", tickerdata.Filter{Outcome: "filled"}, 0, "/journal?outcome=filled"},
		{"selection", tickerdata.Filter{}, 4, "/journal?sel=4"},
		{"filters and selection", tickerdata.Filter{Outcome: "cap", Venue: "alpaca-paper"}, 7, "/journal?outcome=cap&sel=7&venue=alpaca-paper"},
		{"dates", tickerdata.Filter{From: "2026-10-01", To: "2026-10-31"}, 0, "/journal?from=2026-10-01&to=2026-10-31"},
	} {
		if got := JournalURL(c.f, c.sel); got != c.want {
			t.Errorf("%s: JournalURL = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDetailURLCarriesTheFilter(t *testing.T) {
	f := tickerdata.Filter{Outcome: "venue", Symbol: "BTCUSDT"}
	got, want := DetailURL(f, 9), "/journal?outcome=venue&sel=9&symbol=BTCUSDT"
	if got != want {
		t.Errorf("DetailURL = %q, want %q", got, want)
	}
}

func TestRangeURL(t *testing.T) {
	for in, want := range map[tickerdata.Range]string{
		tickerdata.RangeAll:   "/",
		tickerdata.Range24h:   "/?range=24h",
		tickerdata.RangeToday: "/?range=today",
	} {
		if got := RangeURL(in); got != want {
			t.Errorf("RangeURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFilterCopyDoesNotMutate(t *testing.T) {
	orig := tickerdata.Filter{Outcome: "filled", Venue: "alpaca-paper", Symbol: "AAPL"}
	got := FilterCopy(orig, "blocked")
	if got.Outcome != "blocked" {
		t.Errorf("Outcome = %q, want blocked", got.Outcome)
	}
	if got.Venue != orig.Venue || got.Symbol != orig.Symbol {
		t.Errorf("FilterCopy dropped state: %+v", got)
	}
	if orig.Outcome != "filled" {
		t.Errorf("FilterCopy mutated its argument: %+v", orig)
	}
}

func TestNewViewDefaults(t *testing.T) {
	now := mustTS(t, "2026-10-30T14:00:00Z")
	v := NewView(tickerdata.Sample(), now)
	if v.Tab != TabOverview || v.Range != tickerdata.RangeAll {
		t.Errorf("defaults = tab %q range %q", v.Tab, v.Range)
	}
	// With no status snapshot the console has no engine to read, so it must
	// report disarmed and released rather than implying a live, armed session.
	if v.Armed() || v.Kill() {
		t.Errorf("session flags = armed %v kill %v, want both false when no snapshot was read", v.Armed(), v.Kill())
	}
	if v.Limits.Daily <= 0 || v.Limits.PerOrder <= 0 || v.Limits.MinN <= 0 {
		t.Errorf("limits not populated: %+v", v.Limits)
	}
	if len(v.Rows) != len(tickerdata.Sample()) {
		t.Errorf("rows = %d, want the fixture ledger", len(v.Rows))
	}
}

func TestOverviewAggregates(t *testing.T) {
	now := tickerdata.SampleNow
	v := NewView(tickerdata.Sample(), now)
	d := v.Overview()

	if d.AllLen != len(v.Rows) {
		t.Errorf("AllLen = %d, want %d", d.AllLen, len(v.Rows))
	}
	if len(d.Rows) != len(v.InRange()) {
		t.Errorf("range rows = %d, want %d", len(d.Rows), len(v.InRange()))
	}
	if d.Used != v.RollingUsed() {
		t.Errorf("Used = %v, want %v", d.Used, v.RollingUsed())
	}
	if d.Stats.Eq != tickerdata.StatsFor(d.Rows).Eq {
		t.Errorf("Stats.Eq = %v, want the range stats", d.Stats.Eq)
	}

	var day float64
	var blocked int
	for _, r := range v.Rows {
		if r.Outcome == tickerdata.Filled && !r.TS.After(now) && now.Sub(r.TS) <= 24*time.Hour {
			day += r.PnL
		}
		if r.Outcome.Meta().Kind == tickerdata.KindBlk {
			blocked++
		}
	}
	if d.DayPnL != day {
		t.Errorf("DayPnL = %v, want %v", d.DayPnL, day)
	}
	// Blocked counts follow the range, so recompute over d.Rows.
	blocked = 0
	for _, r := range d.Rows {
		if r.Outcome.Meta().Kind == tickerdata.KindBlk {
			blocked++
		}
	}
	if d.Blocked != blocked {
		t.Errorf("Blocked = %d, want %d", d.Blocked, blocked)
	}
	if d.WinRate() != float64(d.Stats.Wins)/float64(d.Stats.Filled) {
		t.Errorf("WinRate = %v", d.WinRate())
	}
}

func TestWinRateOfEmptyLedgerIsZeroNotNaN(t *testing.T) {
	v := NewView(nil, tickerdata.SampleNow)
	if got := v.Overview().WinRate(); got != 0 {
		t.Errorf("WinRate = %v, want 0 (must not be NaN)", got)
	}
}

func TestRecentIsNewestFirstAndCapped(t *testing.T) {
	v := NewView(tickerdata.Sample(), tickerdata.SampleNow)
	d := v.Overview()
	got := d.Recent(6)
	if len(got) != 6 {
		t.Fatalf("len(Recent(6)) = %d, want 6", len(got))
	}
	for i := 1; i < len(got); i++ {
		if got[i].TS.After(got[i-1].TS) {
			t.Fatalf("Recent not newest-first at %d", i)
		}
	}
	if all := d.Recent(999); len(all) != len(d.Rows) {
		t.Errorf("Recent(999) = %d rows, want %d", len(all), len(d.Rows))
	}
	if empty := d.Recent(0); len(empty) != 0 {
		t.Errorf("Recent(0) = %d rows, want 0", len(empty))
	}
}

func TestOverviewWithinRangeWarning(t *testing.T) {
	v := NewView(tickerdata.Sample(), tickerdata.SampleNow)
	v.Range = tickerdata.Range24h
	if got, all := len(v.Overview().Rows), len(v.Rows); got >= all {
		t.Errorf("24h range kept %d of %d rows; the fixture should exercise the filter", got, all)
	}
}

func TestCalibrationDataDerivesRows(t *testing.T) {
	v := NewView(tickerdata.Sample(), tickerdata.SampleNow)
	d := v.Calibration()

	if d.Lim.Floor != v.Limits.MinN {
		t.Errorf("MinN = %d, want %d", d.Lim.Floor, v.Limits.MinN)
	}
	if len(d.Rows) != len(d.Buckets) || len(d.Rows) == 0 {
		t.Fatalf("rows = %d, buckets = %d", len(d.Rows), len(d.Buckets))
	}
	var n, wins, meets int
	for i, row := range d.Rows {
		n += row.N
		wins += row.Wins
		if row.N >= d.Lim.Floor {
			meets++
		}
		if row.Label != d.Buckets[i].Label {
			t.Errorf("row %d label = %q, want %q", i, row.Label, d.Buckets[i].Label)
		}
		wantRate := 0.0
		if row.N > 0 {
			wantRate = float64(row.Wins) / float64(row.N)
		}
		if row.Rate != wantRate {
			t.Errorf("row %d rate = %v, want %v", i, row.Rate, wantRate)
		}
		if wantStated := d.Buckets[i].Midpoint(i); row.Stated != wantStated {
			t.Errorf("row %d stated = %v, want %v", i, row.Stated, wantStated)
		}
		if diff := row.Delta - (row.Rate - row.Stated); diff > 1e-9 || diff < -1e-9 {
			t.Errorf("row %d delta = %v, want rate-stated", i, row.Delta)
		}
		if row.Low != (row.N < d.Lim.Floor) {
			t.Errorf("row %d Low = %v with n=%d, floor=%d", i, row.Low, row.N, d.Lim.Floor)
		}
	}
	if d.Sample != n || d.Wins != wins || d.MeetsN != meets {
		t.Errorf("totals = sample %d wins %d meets %d, want %d/%d/%d",
			d.Sample, d.Wins, d.MeetsN, n, wins, meets)
	}
}

func TestRiskStateCountsEveryGate(t *testing.T) {
	v := NewView(tickerdata.Sample(), tickerdata.SampleNow)
	d := v.RiskState()

	var kills, blocks, venueFail int
	for _, r := range v.Rows {
		switch r.Outcome {
		case tickerdata.Kill:
			kills++
		case tickerdata.Cap, tickerdata.Judge:
			blocks++
		case tickerdata.Venue:
			venueFail++
		}
	}
	if d.Kills != kills || d.Blocks != blocks || d.VenueFail != venueFail {
		t.Errorf("counts = kills %d blocks %d venue %d, want %d/%d/%d",
			d.Kills, d.Blocks, d.VenueFail, kills, blocks, venueFail)
	}
	if d.Drawdown <= 0 {
		t.Errorf("Drawdown = %v, want the ledger's max drawdown", d.Drawdown)
	}
	if d.Used != v.RollingUsed() {
		t.Errorf("Used = %v, want %v", d.Used, v.RollingUsed())
	}
	if want := v.RollingUsed() / v.Limits.Daily; d.DailyPct != want {
		t.Errorf("DailyPct = %v, want %v", d.DailyPct, want)
	}
	// The calibration sample is the attempts that actually carry a score, so it
	// must describe this ledger rather than the retired fixture's total.
	wantCal := 0
	for _, r := range v.Rows {
		if _, ok := r.Score(); ok && r.Dispatched() {
			wantCal++
		}
	}
	if d.CalN != wantCal {
		t.Errorf("CalN = %d, want %d", d.CalN, wantCal)
	}
	var lastFilled time.Time
	var pSum float64
	for _, r := range v.Rows {
		pSum += r.P
		if r.Outcome == tickerdata.Filled {
			lastFilled = r.TS
		}
	}
	if d.LastFill != HMS(lastFilled) {
		t.Errorf("LastFill = %q, want %q", d.LastFill, HMS(lastFilled))
	}
	if want := pSum / float64(len(v.Rows)); (d.MeanP-want) > 1e-9 || (d.MeanP-want) < -1e-9 {
		t.Errorf("MeanP = %v, want %v", d.MeanP, want)
	}
}

func TestRiskStateWithoutLimitsDoesNotDivideByZero(t *testing.T) {
	v := NewView(tickerdata.Sample(), tickerdata.SampleNow)
	v.Limits.Daily = 0
	if got := v.RiskState().DailyPct; got != 0 {
		t.Errorf("DailyPct with no cap = %v, want 0", got)
	}
}

func TestRiskChecksReflectState(t *testing.T) {
	v := NewView(tickerdata.Sample(), tickerdata.SampleNow)
	checks := riskChecks(v.RiskState())
	if len(checks) != 5 {
		t.Fatalf("len(checks) = %d, want the five checks the engine actually runs", len(checks))
	}
	wantLabels := []string{
		"rolling 24h within daily cap",
		"judge score above threshold",
		"calibration sample above floor",
		"symbol allowlisted",
		"arming flag set",
	}
	for i, want := range wantLabels {
		if checks[i].Label != want {
			t.Errorf("check %d label = %q, want %q", i, checks[i].Label, want)
		}
		if checks[i].Value == "" {
			t.Errorf("check %d (%s) has no observed value", i, checks[i].Label)
		}
	}
	// The ledger side of the checks passes on the sample fixture, except the
	// calibration floor: the scored attempts that reached a venue sit below the
	// twenty-sample minimum, and the panel must say so instead of borrowing the
	// old fixture total. The arming flag does not pass either, because the
	// default view is disarmed.
	if !checks[0].OK || !checks[1].OK || checks[2].OK || !checks[3].OK {
		t.Errorf("sample ledger should pass cap/drawdown/judge/symbols and fail only the calibration floor: %+v", checks)
	}
	wantSample := 0
	for _, r := range v.Rows {
		if _, ok := r.Score(); ok && r.Dispatched() {
			wantSample++
		}
	}
	if !strings.Contains(checks[2].Value, fmt.Sprintf("%d", wantSample)) || !strings.Contains(checks[2].Value, "20") {
		t.Errorf("calibration check = %+v, want the observed score count against the floor", checks[2])
	}

	// Reaching the floor flips the calibration check.
	enriched := v.RiskState()
	enriched.CalN = enriched.Limits.MinN
	if c := riskChecks(enriched)[2]; !c.OK {
		t.Errorf("calibration check = %+v, want passing at the floor", c)
	}
	if checks[4].OK || !strings.Contains(checks[4].Value, "DISARMED") {
		t.Errorf("arming check = %+v, want a failing DISARMED line on the default view", checks[4])
	}

	// Arming is engine state; the check must follow it, not hard-code FAIL.
	armed := NewView(tickerdata.Sample(), tickerdata.SampleNow)
	armed.Source = "attempt journal"
	armed.Status = status.Snapshot{Available: true, Mode: status.ModePaper, Armed: true, JudgeThreshold: 0.5, CalibrationMinSamples: 100}
	if c := riskChecks(armed.RiskState())[4]; !c.OK || !strings.Contains(c.Value, "ARMED") {
		t.Errorf("arming check with the engine armed = %+v, want a passing ARMED line", c)
	}

	// The engine runs no drawdown pre-trade check, so the panel shows none.
	d := NewView(tickerdata.Sample(), tickerdata.SampleNow).RiskState()
	d.Drawdown = d.Limits.Drawdown + 1
	for _, c := range riskChecks(d) {
		if strings.Contains(c.Label, "drawdown") {
			t.Errorf("risk checks contain %q, want no drawdown check the engine does not run", c.Label)
		}
	}

	// A cap breach must flip the daily check.
	over := d
	over.Used = d.Limits.Daily + 1
	if c := riskChecks(over)[0]; c.OK {
		t.Errorf("daily check = %+v, want failing when utilisation exceeds the cap", c)
	}

	// A judge mean under threshold must flip the judge check.
	lowP := d
	lowP.MeanP = d.Limits.JudgeMin - 0.01
	if c := riskChecks(lowP)[1]; c.OK {
		t.Errorf("judge check = %+v, want failing below threshold", c)
	}
}

func TestStagesOfCoversEveryStage(t *testing.T) {
	rows := tickerdata.Sample()
	for _, r := range rows {
		stages := StagesOf(r, EngineLimits{})
		if len(stages) != len(tickerdata.Stages) {
			t.Fatalf("attempt %d: %d stages, want %d", r.ID, len(stages), len(tickerdata.Stages))
		}
		for i, st := range stages {
			if st.Name == "" || st.Class == "" {
				t.Errorf("attempt %d stage %d: %+v", r.ID, i, st)
			}
			if len(st.KV) == 0 {
				t.Errorf("attempt %d stage %d (%s) has no values", r.ID, i, st.Name)
			}
		}
		// The stopping stage must carry the plain-language reason.
		stop := r.Outcome.Meta().Stop
		if stop >= 0 {
			if stages[stop].Reason == "" {
				t.Errorf("attempt %d (%s) stage %d has no reason", r.ID, r.Outcome, stop)
			}
			if stages[stop].Class != "stop-blk" && stages[stop].Class != "stop-bad" {
				t.Errorf("attempt %d stopping stage class = %q", r.ID, stages[stop].Class)
			}
		}
	}
}

func TestStagesOfUnreachedStagesSayWhy(t *testing.T) {
	blocked := tickerdata.Attempt{Outcome: tickerdata.Judge, P: 0.4, Qty: 1, Px: 10}
	stages := StagesOf(blocked, EngineLimits{})
	for i := 2; i < len(stages); i++ {
		if stages[i].Class != "nr" {
			t.Fatalf("stage %d class = %q, want nr", i, stages[i].Class)
		}
	}
	// The explanation is written once, on the first stage the chain never
	// reached, so the rest of the tail does not repeat the same sentence.
	if !strings.Contains(stages[2].Reason, "Not reached") {
		t.Errorf("first unreached stage reason = %q, want an explanation", stages[2].Reason)
	}
	if !strings.Contains(stages[2].Reason, "judge") {
		t.Errorf("first unreached stage reason = %q, want it to name the judge stage", stages[2].Reason)
	}
	for i := 3; i < len(stages); i++ {
		if stages[i].Reason != "" {
			t.Errorf("stage %d reason = %q, want it left blank after the first explanation", i, stages[i].Reason)
		}
	}
}

func TestChipAndOptionHelpers(t *testing.T) {
	if !chipOn("", "all") || !chipOn("all", "all") || chipOn("cap", "all") || !chipOn("cap", "cap") {
		t.Error("chipOn does not treat empty as all")
	}
	if !sel("", "all") || !sel("cap", "cap") || sel("filled", "cap") {
		t.Error("sel mismatch")
	}
	if got := FilterOutcomeLabel("nonsense"); got != "All outcomes" {
		t.Errorf("FilterOutcomeLabel(unknown) = %q", got)
	}
	if got := FilterOutcomeLabel("venue"); got != "Venue rejected" {
		t.Errorf("FilterOutcomeLabel(venue) = %q", got)
	}
	if len(outcomeOptions()) != 8 || len(chipOptions()) != 9 {
		t.Errorf("options = %d outcomes, %d chips", len(outcomeOptions()), len(chipOptions()))
	}
	if got := currentPage(true); got != "page" {
		t.Errorf("currentPage(true) = %q", got)
	}
	if got := currentPage(false); got != "false" {
		t.Errorf("currentPage(false) = %q", got)
	}
	if got := tabURL(TabOverview); got != "/" {
		t.Errorf("tabURL(overview) = %q", got)
	}
	if got := tabURL(TabRisk); got != "/risk" {
		t.Errorf("tabURL(risk) = %q", got)
	}
	if boolStr(true) != "true" || boolStr(false) != "false" {
		t.Error("boolStr")
	}
	if boolWord(false) != "DISARMED" || dashIfEmpty("") != "—" || dashIfEmpty("x") != "x" {
		t.Error("small render helpers")
	}
}

// scored is a recorded judge score on an attempt.
func scored(p float64) *float64 { return &p }

func TestCalibrationDerivesBucketsFromRows(t *testing.T) {
	rows := []tickerdata.Attempt{
		{ID: 1, Outcome: tickerdata.Filled, Confidence: scored(0.42)},
		{ID: 2, Outcome: tickerdata.Filled, Confidence: scored(0.42)},
		{ID: 3, Outcome: tickerdata.Venue, Confidence: scored(0.42)},
		{ID: 4, Outcome: tickerdata.Filled, Confidence: scored(0.81)},
		{ID: 5, Outcome: tickerdata.Filled}, // unscored: excluded and counted
	}
	d := NewView(rows, tickerdata.SampleNow).Calibration()

	if d.Empty {
		t.Fatal("Empty = true, want an observation set")
	}
	if d.Sample != 4 || d.Wins != 3 {
		t.Errorf("sample/wins = %d/%d, want 4/3", d.Sample, d.Wins)
	}
	if d.Excluded != 1 {
		t.Errorf("Excluded = %d, want the unscored attempt", d.Excluded)
	}
	if len(d.Rows) != 2 {
		t.Fatalf("rows = %d, want the two observed bands", len(d.Rows))
	}
	first := d.Rows[0]
	if first.Label != "0.40–0.50" || first.N != 3 || first.Wins != 2 {
		t.Errorf("first band = %+v, want 0.40–0.50 with 3 attempts and 2 wins", first)
	}
	if want := 2.0 / 3.0; first.Rate < want-1e-9 || first.Rate > want+1e-9 {
		t.Errorf("Rate = %v, want %v", first.Rate, want)
	}
	if d.Rows[1].Label != "0.80–0.90" || d.Rows[1].N != 1 {
		t.Errorf("second band = %+v, want the 0.80–0.90 singleton", d.Rows[1])
	}
	if d.MeetsN != 0 || d.Lim.Floor != 20 {
		t.Errorf("MeetsN/MinN = %d/%d, want 0/20 for three-attempt bands", d.MeetsN, d.Lim.Floor)
	}
	if !first.Low {
		t.Error("three attempts should be marked below the minimum sample")
	}
}

func TestCalibrationWithoutScoresShowsTheEmptyShape(t *testing.T) {
	rows := []tickerdata.Attempt{
		{ID: 1, Outcome: tickerdata.Filled},
		{ID: 2, Outcome: tickerdata.Cap},
	}
	d := NewView(rows, tickerdata.SampleNow).Calibration()

	if !d.Empty {
		t.Fatal("Empty = false, want the zero-observation shape")
	}
	if d.Sample != 0 || d.Wins != 0 {
		t.Errorf("sample/wins = %d/%d, want 0/0", d.Sample, d.Wins)
	}
	if d.Excluded != 1 {
		t.Errorf("Excluded = %d, want the one unscored attempt that reached a venue counted, and the gated one left out", d.Excluded)
	}
	if len(d.Rows) != 10 {
		t.Fatalf("rows = %d, want every tenth of the range", len(d.Rows))
	}
	for _, r := range d.Rows {
		if r.N != 0 || r.Wins != 0 {
			t.Fatalf("row %+v carries observations, want none", r)
		}
	}
}

func TestCalibrationNeverUsesTheSampleFixture(t *testing.T) {
	d := NewView(nil, tickerdata.SampleNow).Calibration()
	labels := make(map[string]bool, len(d.Rows))
	for _, r := range d.Rows {
		labels[r.Label] = true
	}
	for _, sample := range tickerdata.CalSample() {
		if labels[sample.Label] && d.Rows[0].N != 0 {
			t.Fatalf("empty ledger rendered sample bucket %q", sample.Label)
		}
	}
	if !labels["0.00–0.10"] || !labels["0.90–1.00"] {
		t.Errorf("empty ledger labels = %v, want the derived tenths", labels)
	}
}

func TestCalibrationChartFollowsTheDerivedBuckets(t *testing.T) {
	// Low-confidence bands must still be plotted, so the axis cannot stay on the
	// sample's 0.4–1.0 window.
	low := tickerdata.Calibrate([]tickerdata.Attempt{
		{ID: 1, Outcome: tickerdata.Filled, Confidence: scored(0.05)},
		{ID: 2, Outcome: tickerdata.Cap, Confidence: scored(0.15)},
	})
	svg := CalibrationChart(low.Buckets, EngineLimits{Known: true, Floor: 20})
	if !strings.Contains(svg, ">0.0</text>") {
		t.Errorf("derived chart axis does not reach 0.0:\n%s", svg)
	}
	if strings.Contains(svg, ">0.4</text>") && !strings.Contains(svg, ">0.2</text>") {
		t.Errorf("derived chart kept the sample's 0.4 floor:\n%s", svg)
	}

	// The sample still plots on its original window.
	sampleSVG := CalibrationChart(tickerdata.CalSample(), CalibrationData{Lim: EngineLimits{Floor: 20}}.Lim)
	if !strings.Contains(sampleSVG, ">0.4</text>") || !strings.Contains(sampleSVG, ">1.0</text>") {
		t.Errorf("sample chart axis changed:\n%s", sampleSVG)
	}
}

func TestJudgeStageShowsTheRecordedScore(t *testing.T) {
	// The judge stage reports the score the journal recorded, and a dash when it
	// recorded none — it must not fall back to the attempt's zero-valued field.
	scoredAttempt := tickerdata.Attempt{Outcome: tickerdata.Filled, Confidence: scored(0.73)}
	st := StagesOf(scoredAttempt, EngineLimits{Known: true, PerOrder: 50, Daily: 150, JudgeMin: 0.5, Floor: 20})[1]
	if st.KV[0].Key != "score" || st.KV[0].Value != "0.73" {
		t.Errorf("judge stage KV = %+v, want the recorded 0.73", st.KV)
	}
	if !st.Checks[0].OK {
		t.Errorf("judge check = %+v, want 0.73 above the threshold", st.Checks[0])
	}

	unscored := StagesOf(tickerdata.Attempt{Outcome: tickerdata.Cap}, EngineLimits{Known: true, PerOrder: 50, Daily: 150, JudgeMin: 0.5, Floor: 20})[1]
	if unscored.KV[0].Value != "—" {
		t.Errorf("unscored judge stage shows %q, want a dash", unscored.KV[0].Value)
	}
	if unscored.Checks[0].OK {
		t.Errorf("unscored judge check = %+v, want it not to pass", unscored.Checks[0])
	}
}
