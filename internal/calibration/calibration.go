// Package calibration derives a confidence-gate bar from the decisions
// journal's own recent history, instead of a fixed guess at what the
// model's probabilities should look like.
package calibration

import (
	"bufio"
	"encoding/json"
	"os"
	"sort"
)

// minSamples is the fewest usable P(choice) samples FromJournal needs
// before it trusts a calibrated percentile over the absolute floor.
const minSamples = 50

// Thresholds is the confidence-gate bar derived from recent journal
// history. Floor and Effective are populated by the caller once the
// absolute floor is known; FromJournal only fills Percentile and Samples.
type Thresholds struct {
	Floor      float64
	Percentile float64
	Effective  float64
	Samples    int
}

// jevProbs is the slice of a journal line's jev object FromJournal needs.
type jevProbs struct {
	Choice        string             `json:"choice"`
	Probabilities map[string]float64 `json:"probabilities"`
}

type journalLine struct {
	Jev *jevProbs `json:"jev,omitempty"`
}

// FromJournal reads path, keeps the last window lines that carry
// jev.probabilities, and computes P(choice) = jev.probabilities[jev.choice]
// for buy/sell lines only. It returns PercentileOf(sample, percentile) as
// Percentile and Effective (Floor left at its zero value for the caller to
// combine with the absolute floor).
//
// Fewer than 50 usable samples, a missing journal, or an unreadable path
// degrade to Samples == 0, Percentile == 0, Effective == 0, no error — the
// gate then falls back to the absolute floor alone. Malformed lines are
// skipped.
func FromJournal(path string, percentile float64, window int) (Thresholds, error) {
	f, err := os.Open(path)
	if err != nil {
		return Thresholds{}, nil
	}
	defer f.Close()

	var withProbs []jevProbs
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var jl journalLine
		if err := json.Unmarshal(line, &jl); err != nil || jl.Jev == nil || jl.Jev.Probabilities == nil {
			continue
		}
		withProbs = append(withProbs, *jl.Jev)
	}
	if sc.Err() != nil {
		return Thresholds{}, nil
	}
	if window > 0 && len(withProbs) > window {
		withProbs = withProbs[len(withProbs)-window:]
	}

	sample := make([]float64, 0, len(withProbs))
	for _, jp := range withProbs {
		if jp.Choice != "buy" && jp.Choice != "sell" {
			continue
		}
		if p, ok := jp.Probabilities[jp.Choice]; ok {
			sample = append(sample, p)
		}
	}
	if len(sample) < minSamples {
		return Thresholds{}, nil
	}
	pct, ok := PercentileOf(sample, percentile)
	if !ok {
		return Thresholds{}, nil
	}
	return Thresholds{Percentile: pct, Effective: pct, Samples: len(sample)}, nil
}

// PercentileOf returns the p'th percentile of values by linear
// interpolation between order statistics (p in [0,1]). It reports false
// for an empty input or p outside [0,1].
func PercentileOf(values []float64, p float64) (float64, bool) {
	if len(values) == 0 || p < 0 || p > 1 {
		return 0, false
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	if len(sorted) == 1 {
		return sorted[0], true
	}
	idx := p * float64(len(sorted)-1)
	lo := int(idx)
	hi := lo + 1
	if hi >= len(sorted) {
		return sorted[lo], true
	}
	frac := idx - float64(lo)
	return sorted[lo] + frac*(sorted[hi]-sorted[lo]), true
}
