package exits

import (
	"testing"
	"time"

	"github.com/jomakori/tickerlight/internal/marketdata"
)

func bar(h, l, c float64) marketdata.Bar {
	return marketdata.Bar{TS: time.Now(), High: h, Low: l, Close: c}
}

func TestATRKnownBars(t *testing.T) {
	cases := []struct {
		name    string
		bars    []marketdata.Bar
		period  int
		want    float64
		wantErr bool
	}{
		{
			name:   "two true ranges, no smoothing needed",
			bars:   []marketdata.Bar{bar(10, 8, 9), bar(11, 9, 10), bar(12, 10, 11)},
			period: 2,
			want:   2,
		},
		{
			name:   "wilder smoothing beyond seed window",
			bars:   []marketdata.Bar{bar(10, 8, 9), bar(11, 9, 10), bar(12, 10, 11), bar(20, 10, 19)},
			period: 2,
			// trueRanges = [2, 2, 10]; seed = (2+2)/2 = 2; smoothed = (2*1+10)/2 = 6
			want: 6,
		},
		{
			name:    "zero period is an error",
			bars:    []marketdata.Bar{bar(10, 8, 9), bar(11, 9, 10)},
			period:  0,
			wantErr: true,
		},
		{
			name:    "fewer than period+1 bars is an error",
			bars:    []marketdata.Bar{bar(10, 8, 9), bar(11, 9, 10)},
			period:  2,
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ATR(tc.bars, tc.period)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ATR() = %v, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ATR() unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("ATR() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPlanForLevels(t *testing.T) {
	bars := []marketdata.Bar{bar(10, 8, 9), bar(11, 9, 10), bar(12, 10, 11)}
	params := Params{ATRPeriod: 2, StopATR: 2, TargetATR: 4}

	cases := []struct {
		name    string
		bars    []marketdata.Bar
		entry   float64
		params  Params
		want    Plan
		wantErr bool
	}{
		{
			name:   "entry above range derives stop and target from ATR",
			bars:   bars,
			entry:  20,
			params: params,
			want:   Plan{Stop: 16, Target: 28, ATR: 2},
		},
		{
			name:    "non-positive entry is an error",
			bars:    bars,
			entry:   0,
			params:  params,
			wantErr: true,
		},
		{
			name:    "flat bars yield zero ATR which is an error",
			bars:    []marketdata.Bar{bar(10, 10, 10), bar(10, 10, 10), bar(10, 10, 10)},
			entry:   20,
			params:  params,
			wantErr: true,
		},
		{
			name:    "insufficient bars propagates the ATR error",
			bars:    []marketdata.Bar{bar(10, 8, 9)},
			entry:   20,
			params:  params,
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := PlanFor(tc.bars, tc.entry, tc.params)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("PlanFor() = %+v, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("PlanFor() unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("PlanFor() = %+v, want %+v", got, tc.want)
			}
		})
	}
}
