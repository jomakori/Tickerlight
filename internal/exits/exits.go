// Package exits computes a stop and target plan for a position from its
// recent price history. It has no knowledge of orders or journaling.
package exits

import (
	"fmt"

	"github.com/jomakori/tickerlight/internal/marketdata"
)

// Params configures how a plan is derived from ATR.
type Params struct {
	ATRPeriod int
	StopATR   float64
	TargetATR float64
}

// Plan is the stop and target levels for one entry, and the ATR they
// were derived from.
type Plan struct {
	Stop   float64
	Target float64
	ATR    float64
}

// PlanFor derives a stop and target for entry from bars. There is no
// default stop: any error here means no trade.
func PlanFor(bars []marketdata.Bar, entry float64, p Params) (Plan, error) {
	if entry <= 0 {
		return Plan{}, fmt.Errorf("exits: entry must be positive, got %v", entry)
	}
	atr, err := ATR(bars, p.ATRPeriod)
	if err != nil {
		return Plan{}, err
	}
	if atr <= 0 {
		return Plan{}, fmt.Errorf("exits: ATR must be positive, got %v", atr)
	}
	return Plan{
		Stop:   entry - atr*p.StopATR,
		Target: entry + atr*p.TargetATR,
		ATR:    atr,
	}, nil
}

// ATR computes the Average True Range over period using Wilder smoothing.
// It requires at least period+1 bars.
func ATR(bars []marketdata.Bar, period int) (float64, error) {
	if period <= 0 {
		return 0, fmt.Errorf("exits: period must be positive, got %d", period)
	}
	if len(bars) < period+1 {
		return 0, fmt.Errorf("exits: need at least %d bars, got %d", period+1, len(bars))
	}

	trueRanges := make([]float64, 0, len(bars)-1)
	for i := 1; i < len(bars); i++ {
		prevClose := bars[i-1].Close
		high, low := bars[i].High, bars[i].Low
		tr := high - low
		if v := absf(high - prevClose); v > tr {
			tr = v
		}
		if v := absf(low - prevClose); v > tr {
			tr = v
		}
		trueRanges = append(trueRanges, tr)
	}

	// Seed with a simple average of the first period true ranges, then
	// apply Wilder smoothing to the rest.
	var atr float64
	for i := 0; i < period; i++ {
		atr += trueRanges[i]
	}
	atr /= float64(period)
	for i := period; i < len(trueRanges); i++ {
		atr = (atr*float64(period-1) + trueRanges[i]) / float64(period)
	}
	return atr, nil
}

func absf(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}
