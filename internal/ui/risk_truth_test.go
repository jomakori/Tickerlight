package ui

import (
	"strings"
	"testing"

	"github.com/jomakori/tickerlight/internal/status"
	"github.com/jomakori/tickerlight/internal/tickerdata"
)

// TestRiskPanelUsesTheEngineSnapshot pins the figures the risk panel prints to
// the engine's own policy. The panel used to draw its judge threshold and a
// drawdown limit from the sample fixture, so it printed 60% next to a check
// reading "≥ 0.50" and a drawdown limit no engine enforces.
func TestRiskPanelUsesTheEngineSnapshot(t *testing.T) {
	v := View{Now: tickerdata.SampleNow, Source: "attempt journal"}
	v.Status = status.Snapshot{Available: true, PerOrderCapCents: 5000, DailyCapCents: 15000, JudgeThreshold: 0.5, CalibrationMinSamples: 100}
	html := render(t, Risk(v.RiskState()))

	if strings.Contains(html, "Drawdown limit") {
		t.Errorf("risk panel still prints a drawdown limit no engine enforces")
	}
	if !strings.Contains(html, "0.50") {
		t.Errorf("risk panel does not print the engine judge threshold")
	}
	if strings.Contains(html, "60%") {
		t.Errorf("risk panel still prints the fixture judge threshold of 60%%")
	}
}
