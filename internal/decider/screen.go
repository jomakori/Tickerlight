package decider

// Local screen: rank the symbols a scan already fetched, using only the
// bars in memory. No LLM, no network, no clock — the screen is a cheap
// pre-filter so a tick sends its top N candidates to Jev instead of the
// whole batch.
//
// Every metric uses one fixed window and one fixed weight. The numbers
// are relative preferences inside a batch, not a claim about returns:
// changing a weight is a strategy change, so it must be a deliberate
// edit here with the tests updated, never a runtime knob.

import (
	"math"
	"sort"

	"github.com/jomakori/tickerlight/internal/marketdata"
)

// screenBars is the shortest bar set the screen will score. Twenty
// intervals is the longest window any metric uses (the 20-day return,
// the 20-day volume mean), and the current bar is needed on top of it.
// Anything shorter has no complete reading and is ranked last.
const screenBars = 21

// defaultTopN is how many names one tick sends on when Cfg.LLMTopN is
// unset.
const defaultTopN = 3

// Screen metric windows.
const (
	screenReturnBars = 20 // closes compared: last vs. this many bars back
	screenVolumeBars = 20 // bars averaged for the volume baseline
	screenATRBars    = 14 // true ranges averaged for ATR
)

// Screen score weights. They sum to 1 so a score stays inside [-1, 1],
// which keeps a threshold meaningful across batch sizes.
const (
	screenWeightReturn = 0.5
	screenWeightVolume = 0.3
	screenWeightATR    = 0.2
)

// Saturation points: at these values a component is fully scored, so a
// single outlier move cannot dominate the batch.
const (
	// screenReturnCapPct is the 20-day move that scores full marks.
	screenReturnCapPct = 5.0
	// screenVolumeCapRatio is volume/average that scores full marks on
	// the upside; half the average scores full marks on the downside.
	screenVolumeCapRatio = 1.5
	// screenATRCapPct is the ATR/price that scores full marks.
	screenATRCapPct = 5.0
)

// screenRow is one candidate's reading and score.
type screenRow struct {
	Symbol string
	// Score is the weighted blend, in [-1, 1].
	Score float64
	// Return20 is the 20-bar fractional return (0.05 = +5%).
	Return20 float64
	// ATRPct is the 14-bar average true range as a percent of the last
	// close.
	ATRPct float64
	// VolumeRatio is the last bar's volume over the 20-bar mean.
	VolumeRatio float64
	// Bars is how many bars the reading had.
	Bars int
	// Complete is false when the bar set was empty or shorter than
	// screenBars; such a row is ranked last and never selected.
	Complete bool
}

// topN is how many names the tick sends on. A zero config falls back to
// defaultTopN so a hand-built Config still screens.
func (d *Decider) topN() int {
	if d.Cfg.LLMTopN > 0 {
		return d.Cfg.LLMTopN
	}
	return defaultTopN
}

// selectTop ranks the scanned batch and returns at most d.topN() rows.
// Incomplete readings never appear in the result, so a short bar set
// cannot reach the LLM even when it is the only thing the batch had.
func (d *Decider) selectTop(results []scanResult) []screenRow {
	ranked := rankBatch(results)
	n := d.topN()
	out := make([]screenRow, 0, n)
	for _, row := range ranked {
		if !row.Complete {
			break // complete rows sort first; once one is short, all are
		}
		if len(out) == n {
			break
		}
		out = append(out, row)
	}
	return out
}

// rankBatch scores every priced symbol in the batch and orders the rows:
// complete readings by score descending, ties broken by symbol ascending;
// short readings after all complete ones, by bar count descending then
// symbol. Symbols the scan skipped or could not price are not candidates
// and do not appear at all.
func rankBatch(results []scanResult) []screenRow {
	rows := make([]screenRow, 0, len(results))
	for _, r := range results {
		if r.skip || r.err != nil {
			continue
		}
		rows = append(rows, scoreBars(r.symbol, r.bars))
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Complete != b.Complete {
			return a.Complete
		}
		if a.Complete {
			if a.Score != b.Score {
				return a.Score > b.Score
			}
			return a.Symbol < b.Symbol
		}
		if a.Bars != b.Bars {
			return a.Bars > b.Bars
		}
		return a.Symbol < b.Symbol
	})
	return rows
}

// scoreBars turns one symbol's bars into a row. Bars are copied and
// ordered oldest-first before the windows are read, so a source that
// returns newest-first, or unordered, still scores deterministically.
func scoreBars(symbol string, bars []marketdata.Bar) screenRow {
	row := screenRow{Symbol: symbol, Bars: len(bars)}
	if len(bars) < screenBars {
		return row // Complete stays false: too short to read
	}
	ordered := make([]marketdata.Bar, len(bars))
	copy(ordered, bars)
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].Start.Before(ordered[j].Start)
	})

	last := ordered[len(ordered)-1]
	if last.Close <= 0 {
		return row
	}

	base := ordered[len(ordered)-1-screenReturnBars]
	if base.Close <= 0 {
		return row
	}
	row.Return20 = last.Close/base.Close - 1

	var volumeSum float64
	for _, b := range ordered[len(ordered)-1-screenVolumeBars : len(ordered)-1] {
		volumeSum += b.Volume
	}
	if mean := volumeSum / screenVolumeBars; mean > 0 {
		row.VolumeRatio = last.Volume / mean
	}

	var trueRangeSum float64
	for i := len(ordered) - screenATRBars; i < len(ordered); i++ {
		trueRangeSum += trueRange(ordered[i], ordered[i-1].Close)
	}
	row.ATRPct = trueRangeSum / screenATRBars / last.Close * 100

	row.Complete = true
	row.Score = screenScore(row)
	return row
}

// trueRange is the ATR input for one bar: the widest of the high-low
// span and the two gaps from the previous close.
func trueRange(b marketdata.Bar, prevClose float64) float64 {
	span := b.High - b.Low
	gap := math.Max(math.Abs(b.High-prevClose), math.Abs(b.Low-prevClose))
	return math.Max(span, gap)
}

// screenScore blends the three readings with the fixed weights. Each
// component is clamped to its saturation point first, so the score is
// bounded and comparable across batches.
func screenScore(row screenRow) float64 {
	ret := clamp(row.Return20*100/screenReturnCapPct, -1, 1)
	vol := clamp((row.VolumeRatio-1)/(screenVolumeCapRatio-1), -1, 1)
	atr := clamp(row.ATRPct/screenATRCapPct, 0, 1)
	return screenWeightReturn*ret + screenWeightVolume*vol + screenWeightATR*atr
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
