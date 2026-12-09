// Package montecarlo estimates a trade's pre-trade odds by bootstrapping
// forward price paths from recent 15-minute returns and walking each one
// against a stop/target exit plan. It has no knowledge of orders, the
// gate threshold, or journaling.
package montecarlo

import (
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"sort"
	"time"

	"github.com/jomakori/tickerlight/internal/exits"
	"github.com/jomakori/tickerlight/internal/marketdata"
)

// blockSize is the contiguous-return block length the bootstrap samples,
// chosen to preserve short-horizon autocorrelation.
const blockSize = 8

// minBars is the fewest intraday bars Simulate will run on.
const minBars = 60

// Config configures one Monte Carlo run. Paths, SessionBars and Seed
// make a run reproducible: the same bars, plan and config produce a
// byte-identical Result.
type Config struct {
	Paths       int
	SessionBars int
	Seed        int64
	MinPWin     float64
	MinEV       float64
}

// DefaultConfig is the production baseline: 10000 paths of 26 bars
// (one session) each, seed 0, gated at a 55% win rate and non-negative EV.
func DefaultConfig() Config {
	return Config{Paths: 10000, SessionBars: 26, Seed: 0, MinPWin: 0.55, MinEV: 0.0}
}

// Result is one run's outcome distribution.
type Result struct {
	PWin  float64
	EV    float64
	P95DD float64
	Paths int
}

// Simulate bootstraps c.Paths trial price paths from bars' 15-minute log
// returns and walks each one from entry against plan's stop and target.
func Simulate(bars []marketdata.Bar, plan exits.Plan, entry float64, c Config) (Result, error) {
	if len(bars) < minBars {
		return Result{}, fmt.Errorf("montecarlo: need at least %d bars, got %d", minBars, len(bars))
	}
	stopDist := entry - plan.Stop
	if stopDist <= 0 {
		return Result{}, fmt.Errorf("montecarlo: stop distance must be positive, got %v", stopDist)
	}
	if c.Paths <= 0 {
		return Result{}, fmt.Errorf("montecarlo: paths must be positive, got %d", c.Paths)
	}
	if c.SessionBars <= 0 {
		return Result{}, fmt.Errorf("montecarlo: session bars must be positive, got %d", c.SessionBars)
	}

	returns := logReturns(bars)
	if len(returns) < blockSize {
		return Result{}, fmt.Errorf("montecarlo: need at least %d returns, got %d", blockSize, len(returns))
	}
	if variance(returns) <= 0 {
		return Result{}, errors.New("montecarlo: degenerate return sample, zero variance")
	}

	rnd := rand.New(rand.NewPCG(uint64(c.Seed), uint64(c.Seed)^0x9E3779B97F4A7C15))

	wins := 0
	var sumR float64
	drawdowns := make([]float64, c.Paths)
	for trial := 0; trial < c.Paths; trial++ {
		path := bootstrapPath(rnd, returns, c.SessionBars)
		r, dd := walk(path, entry, plan.Target, stopDist)
		if r > 0 {
			wins++
		}
		sumR += r
		drawdowns[trial] = dd
	}

	return Result{
		PWin:  float64(wins) / float64(c.Paths),
		EV:    sumR / float64(c.Paths),
		P95DD: percentile95(drawdowns),
		Paths: c.Paths,
	}, nil
}

// SeedFor derives a deterministic PRNG seed from symbol and date, so a
// production run for the same symbol on the same UTC day reproduces.
func SeedFor(symbol string, t time.Time) int64 {
	h := fnv.New64a()
	h.Write([]byte(symbol))
	h.Write([]byte(t.UTC().Format("2006-01-02")))
	return int64(h.Sum64())
}

// logReturns is the bar-to-bar log returns of bars' close prices.
func logReturns(bars []marketdata.Bar) []float64 {
	out := make([]float64, 0, len(bars)-1)
	for i := 1; i < len(bars); i++ {
		prev := bars[i-1].Close
		if prev <= 0 || bars[i].Close <= 0 {
			continue
		}
		out = append(out, math.Log(bars[i].Close/prev))
	}
	return out
}

// variance is the population variance of xs.
func variance(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	var mean float64
	for _, x := range xs {
		mean += x
	}
	mean /= float64(len(xs))
	var v float64
	for _, x := range xs {
		d := x - mean
		v += d * d
	}
	return v / float64(len(xs))
}

// bootstrapPath builds one trial's return path by concatenating
// contiguous blocks of blockSize returns, sampled with replacement,
// trimmed to exactly n steps.
func bootstrapPath(rnd *rand.Rand, returns []float64, n int) []float64 {
	maxStart := len(returns) - blockSize
	path := make([]float64, 0, n+blockSize)
	for len(path) < n {
		start := rnd.IntN(maxStart + 1)
		path = append(path, returns[start:start+blockSize]...)
	}
	return path[:n]
}

// walk applies path to entry bar by bar. It returns the trial's outcome
// in R units (-1 on a stop touch, +2 on a target touch, otherwise the
// final mark-to-market in R) and the worst adverse excursion seen along
// the path as a fraction of entry.
func walk(path []float64, entry, target, stopDist float64) (r, dd float64) {
	stop := entry - stopDist
	price := entry
	minPrice := entry
	for _, ret := range path {
		price *= math.Exp(ret)
		if price < minPrice {
			minPrice = price
		}
		if price <= stop {
			return -1, (entry - minPrice) / entry
		}
		if price >= target {
			return 2, (entry - minPrice) / entry
		}
	}
	return (price - entry) / stopDist, (entry - minPrice) / entry
}

// percentile95 returns the 95th percentile of xs by nearest-rank, or 0
// for an empty input.
func percentile95(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	sorted := append([]float64(nil), xs...)
	sort.Float64s(sorted)
	idx := int(0.95 * float64(len(sorted)-1))
	return sorted[idx]
}
