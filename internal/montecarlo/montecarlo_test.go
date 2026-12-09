package montecarlo

import (
	"testing"
	"time"

	"github.com/jomakori/tickerlight/internal/exits"
	"github.com/jomakori/tickerlight/internal/marketdata"
)

// bars builds n intraday bars whose closes follow the given per-step
// deltas, cycling through deltas as needed, starting from start.
func bars(n int, start float64, deltas []float64) []marketdata.Bar {
	out := make([]marketdata.Bar, n)
	close := start
	for i := 0; i < n; i++ {
		out[i] = marketdata.Bar{TS: time.Now(), Close: close}
		close += deltas[i%len(deltas)]
	}
	return out
}

// upBars is strictly increasing: every return is positive.
func upBars(n int) []marketdata.Bar { return bars(n, 100, []float64{0.3, 0.2}) }

// downBars is strictly decreasing: every return is negative.
func downBars(n int) []marketdata.Bar { return bars(n, 100, []float64{-0.3, -0.2}) }

// flatBars is non-increasing with some zero steps: every return is <= 0,
// so no trial can end above entry, but it is not degenerate (variance > 0).
func flatBars(n int) []marketdata.Bar { return bars(n, 100, []float64{0, -0.1}) }

// mixedBars has variance but no guaranteed sign, used for the fixed-seed
// reproducibility check.
func mixedBars(n int) []marketdata.Bar {
	return bars(n, 100, []float64{0.4, -0.3, 0.1, -0.2, 0.5, -0.1})
}

func testPlan() exits.Plan { return exits.Plan{Stop: 95, Target: 110, ATR: 2.5} }

func TestSimulateFixedSeedReproduces(t *testing.T) {
	c := Config{Paths: 200, SessionBars: 26, Seed: 42, MinPWin: 0.55, MinEV: 0}
	b := mixedBars(90)
	got1, err := Simulate(b, testPlan(), 100, c)
	if err != nil {
		t.Fatalf("Simulate() unexpected error: %v", err)
	}
	got2, err := Simulate(b, testPlan(), 100, c)
	if err != nil {
		t.Fatalf("Simulate() unexpected error: %v", err)
	}
	if got1 != got2 {
		t.Fatalf("Simulate() not reproducible: %+v vs %+v", got1, got2)
	}
}

func TestSimulateAllUpWins(t *testing.T) {
	c := Config{Paths: 300, SessionBars: 26, Seed: 1, MinPWin: 0.55, MinEV: 0}
	got, err := Simulate(upBars(90), testPlan(), 100, c)
	if err != nil {
		t.Fatalf("Simulate() unexpected error: %v", err)
	}
	if got.PWin != 1 {
		t.Fatalf("PWin = %v, want 1", got.PWin)
	}
	if got.EV <= 0 {
		t.Fatalf("EV = %v, want > 0", got.EV)
	}
}

func TestSimulateAllDownLoses(t *testing.T) {
	c := Config{Paths: 300, SessionBars: 26, Seed: 1, MinPWin: 0.55, MinEV: 0}
	got, err := Simulate(downBars(90), testPlan(), 100, c)
	if err != nil {
		t.Fatalf("Simulate() unexpected error: %v", err)
	}
	if got.PWin != 0 {
		t.Fatalf("PWin = %v, want 0", got.PWin)
	}
	if got.EV > 0 {
		t.Fatalf("EV = %v, want <= 0", got.EV)
	}
}

func TestSimulateFlatLosesOrFlat(t *testing.T) {
	c := Config{Paths: 300, SessionBars: 26, Seed: 1, MinPWin: 0.55, MinEV: 0}
	got, err := Simulate(flatBars(90), testPlan(), 100, c)
	if err != nil {
		t.Fatalf("Simulate() unexpected error: %v", err)
	}
	if got.PWin != 0 {
		t.Fatalf("PWin = %v, want 0", got.PWin)
	}
	if got.EV > 0 {
		t.Fatalf("EV = %v, want <= 0", got.EV)
	}
}

func TestSimulateErrors(t *testing.T) {
	validCfg := DefaultConfig()
	cases := []struct {
		name  string
		bars  []marketdata.Bar
		plan  exits.Plan
		entry float64
		cfg   Config
	}{
		{"too few bars", upBars(10), testPlan(), 100, validCfg},
		{"non-positive stop distance", upBars(90), exits.Plan{Stop: 100, Target: 110}, 100, validCfg},
		{"degenerate return sample", bars(90, 100, []float64{0}), testPlan(), 100, validCfg},
		{"zero paths", upBars(90), testPlan(), 100, Config{Paths: 0, SessionBars: 26}},
		{"zero session bars", upBars(90), testPlan(), 100, Config{Paths: 10, SessionBars: 0}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Simulate(tc.bars, tc.plan, tc.entry, tc.cfg); err == nil {
				t.Fatal("Simulate() = nil error, want error")
			}
		})
	}
}

func TestSimulatePerformance(t *testing.T) {
	c := Config{Paths: 10000, SessionBars: 26, Seed: 7, MinPWin: 0.55, MinEV: 0}
	b := mixedBars(30 * 26) // 30 sessions of 15-minute bars
	start := time.Now()
	if _, err := Simulate(b, testPlan(), 100, c); err != nil {
		t.Fatalf("Simulate() unexpected error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Simulate() took %s, want well under 2s", elapsed)
	}
}

func TestSeedForDeterministic(t *testing.T) {
	day := time.Date(2026, time.December, 8, 15, 0, 0, 0, time.UTC)
	if SeedFor("SPY", day) != SeedFor("SPY", day) {
		t.Fatal("SeedFor() not deterministic for same inputs")
	}
	if SeedFor("SPY", day) == SeedFor("AAPL", day) {
		t.Fatal("SeedFor() collided across symbols")
	}
}
