package ui

import (
	"strings"
	"testing"

	"github.com/jomakori/tickerlight/internal/status"
	"github.com/jomakori/tickerlight/internal/tickerdata"
)

// reportingView is the live path: a real journal source and an engine status
// snapshot, so the panels have to read their figures from the engine rather
// than from fixtures.
func reportingView(snap status.Snapshot) View {
	v := NewView(tickerdata.Sample(), tickerdata.SampleNow)
	v.Source = "attempt journal"
	v.Status = snap
	return v
}

// Defect 2: with no engine snapshot the detail panel prints 'unknown' for the
// caps and the threshold, and never the retired fixture numbers.
func TestReporting_UnknownPolicyIsLabelledNotInvented(t *testing.T) {
	att := tickerdata.Attempt{
		ID:       1,
		TS:       tickerdata.SampleNow,
		Symbol:   "SPY",
		Outcome:  tickerdata.Arm,
		Stages:   []string{"intent", "gate"},
		Detail:   "not_armed_insecure_permissions",
		Notional: 0,
	}
	v := reportingView(status.Snapshot{})
	v.Selected = &att
	html := render(t, AttemptDetail(v.Journal()))

	for _, invented := range []string{"$500", "$3,500", "0.60", "n 20", "≥ 0.6"} {
		if strings.Contains(html, invented) {
			t.Errorf("attempt detail contains %q, want no figure the engine did not report", invented)
		}
	}
	if !strings.Contains(html, "unknown") {
		t.Errorf("attempt detail without a snapshot = %q, want the policy figures labelled unknown", html)
	}
	if !strings.Contains(html, "not_armed_insecure_permissions") {
		t.Errorf("attempt detail hides the raw reason code")
	}
}

// Defect 2 again, from the other side: a readable snapshot supplies the
// figures, so the page shows the caps the engine enforces.
func TestReporting_PolicyComesFromTheSnapshot(t *testing.T) {
	v := reportingView(status.Snapshot{Available: true, PerOrderCapCents: 5000, DailyCapCents: 15000, JudgeThreshold: 0.55, CalibrationMinSamples: 100})
	lim := v.PolicyLimits()
	if !lim.Known || lim.PerOrder != 50 || lim.Daily != 150 || lim.JudgeMin != 0.55 || lim.Floor != 100 {
		t.Fatalf("PolicyLimits() = %+v, want the snapshot values 50/150/0.55/100", lim)
	}
	cal := v.Calibration()
	if cal.Lim.Floor != 100 || cal.MeetsN != 0 {
		t.Errorf("calibration = floor %d meets %d, want floor 100 and every bucket under it", cal.Lim.Floor, cal.MeetsN)
	}
	page := render(t, Calibration(cal))
	if !strings.Contains(page, "0.55") {
		t.Errorf("calibration page does not print the snapshot threshold 0.55")
	}
	if strings.Contains(page, "judge ≥ 0.60") {
		t.Errorf("calibration page still prints the retired 0.60 threshold")
	}
}

// Defect 3: the chain walk draws only the stages the journal recorded, so a
// one-stage refusal is not drawn as a four-stage walk.
func TestReporting_ChainWalkShowsOnlyRecordedStages(t *testing.T) {
	att := tickerdata.Attempt{
		ID:      2,
		TS:      tickerdata.SampleNow,
		Symbol:  "SPY",
		Outcome: tickerdata.Arm,
		Stages:  []string{"intent"},
		Detail:  "not_armed_missing_file",
	}
	stages := StagesOf(att, EngineLimits{})
	if len(stages) != 1 || stages[0].Name != "Intent" {
		t.Fatalf("StagesOf(one-stage attempt) = %+v, want the intent stage alone", stages)
	}

	v := reportingView(status.Snapshot{})
	v.Selected = &att
	html := render(t, AttemptDetail(v.Journal()))
	if strings.Contains(html, "Venue") || strings.Contains(html, "per-order cap") {
		t.Errorf("one-stage attempt rendered the stages it never reached")
	}
}

// Defect 4: the risk panel shows no drawdown check, because the engine runs
// none before dispatch; the row was a fixture invention.
func TestReporting_RiskPanelDropsTheDrawdownRow(t *testing.T) {
	d := reportingView(status.Snapshot{Available: true, PerOrderCapCents: 5000, DailyCapCents: 15000, JudgeThreshold: 0.5, CalibrationMinSamples: 100}).RiskState()
	for _, c := range riskChecks(d) {
		if strings.Contains(c.Label, "drawdown") {
			t.Errorf("risk check %q survives", c.Label)
		}
	}
}
