package decider

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jomakori/tickerlight/internal/marketdata"
)

// screenBase is a fixed start time so bar order is explicit and the
// fixtures never depend on the wall clock.
var screenBase = time.Unix(1_700_000_000, 0).UTC()

// flatSeries builds n bars that all close at close, each with a one-point
// span on either side and the same volume. ATR, return and volume ratio
// are then all knowable by hand, which is the point.
func flatSeries(_ string, n int, close, volume float64) []marketdata.Bar {
	bars := make([]marketdata.Bar, n)
	for i := range bars {
		bars[i] = marketdata.Bar{
			TS:     screenBase.Add(time.Duration(i) * 24 * time.Hour),
			Open:   close,
			High:   close + 1,
			Low:    close - 1,
			Close:  close,
			Volume: volume,
		}
	}
	return bars
}

// lastMoveSeries is flatSeries whose final bar closes at lastClose with
// lastVolume. Everything before the last bar stays flat, so the return
// window and the volume baseline read exactly.
func lastMoveSeries(symbol string, n int, close, lastClose, volume, lastVolume float64) []marketdata.Bar {
	bars := flatSeries(symbol, n, close, volume)
	last := &bars[n-1]
	last.Close = lastClose
	last.High = lastClose + 1
	last.Low = lastClose - 1
	last.Volume = lastVolume
	return bars
}

// priced wraps bars into the scan result a tick hands the screen.
func priced(symbol string, bars []marketdata.Bar) scanResult {
	return scanResult{symbol: symbol, bars: bars}
}

func rowSymbols(rows []screenRow) string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Symbol)
	}
	return strings.Join(out, ",")
}

// TestScreenRanksBatch pins the whole ranking: complete readings by
// score, ties by symbol, short readings last, unpriced symbols absent.
func TestScreenRanksBatch(t *testing.T) {
	// Scores, by hand: STRONG 0.5+0.3+ATR, POSVOL 0.3+ATR, MILD 0.2+ATR,
	// FLAT/TIEA/TIEB 0.08 each (zero return, average volume, 2% ATR),
	// NEG at the return floor. The order below is what those numbers and
	// the tie-break produce, not the order the batch was scanned in.
	batch := []scanResult{
		priced("NEG", lastMoveSeries("NEG", 21, 100, 95, 1000, 1200)),
		priced("SHORT", flatSeries("SHORT", 10, 100, 1200)),
		priced("TIEA", flatSeries("TIEA", 21, 100, 1200)),
		priced("MILD", lastMoveSeries("MILD", 21, 100, 102, 1200, 1200)),
		priced("EMPTY", nil),
		priced("STRONG", lastMoveSeries("STRONG", 21, 100, 110, 1000, 2000)),
		priced("TIEB", flatSeries("TIEB", 21, 100, 1200)),
		priced("FLAT", flatSeries("FLAT", 21, 100, 1200)),
		priced("POSVOL", lastMoveSeries("POSVOL", 21, 100, 100, 1000, 1500)),
	}

	cases := []struct {
		name         string
		topN         int
		wantRank     string
		wantSelected string
	}{
		{
			name:         "default top three",
			topN:         0, // zero config means defaultTopN
			wantRank:     "STRONG,POSVOL,MILD,FLAT,TIEA,TIEB,NEG,SHORT,EMPTY",
			wantSelected: "STRONG,POSVOL,MILD",
		},
		{
			name:         "wider selection still stops at complete rows",
			topN:         6,
			wantRank:     "STRONG,POSVOL,MILD,FLAT,TIEA,TIEB,NEG,SHORT,EMPTY",
			wantSelected: "STRONG,POSVOL,MILD,FLAT,TIEA,TIEB",
		},
		{
			name:         "selection larger than the batch is not padded",
			topN:         50,
			wantRank:     "STRONG,POSVOL,MILD,FLAT,TIEA,TIEB,NEG,SHORT,EMPTY",
			wantSelected: "STRONG,POSVOL,MILD,FLAT,TIEA,TIEB,NEG",
		},
		{
			name:         "one name",
			topN:         1,
			wantRank:     "STRONG,POSVOL,MILD,FLAT,TIEA,TIEB,NEG,SHORT,EMPTY",
			wantSelected: "STRONG",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := &Decider{Cfg: Config{LLMTopN: tc.topN}}
			if got := rowSymbols(rankBatch(batch)); got != tc.wantRank {
				t.Fatalf("ranked = %s, want %s", got, tc.wantRank)
			}
			if got := rowSymbols(d.selectTop(batch)); got != tc.wantSelected {
				t.Fatalf("selected = %s, want %s", got, tc.wantSelected)
			}
		})
	}
}

// TestScreenNeverSelectsShortBars is the ticket's hard rule: a name with
// no bars or too few bars is ranked below every complete name and can
// never be selected, even when the selection has room to spare.
func TestScreenNeverSelectsShortBars(t *testing.T) {
	cases := []struct {
		name         string
		batch        []scanResult
		topN         int
		wantRank     string
		wantSelected string
	}{
		{
			name: "only short readings score and select nothing",
			batch: []scanResult{
				priced("TEN", flatSeries("TEN", 10, 100, 1200)),
				priced("ZERO", nil),
				priced("TWENTY", flatSeries("TWENTY", 20, 100, 1200)),
			},
			topN:         3,
			wantRank:     "TWENTY,TEN,ZERO",
			wantSelected: "",
		},
		{
			name: "a complete name outranks a longer but still short one",
			batch: []scanResult{
				priced("ALMOST", lastMoveSeries("ALMOST", 20, 100, 120, 1000, 9000)),
				priced("FULL", flatSeries("FULL", 21, 100, 1200)),
			},
			topN:         1,
			wantRank:     "FULL,ALMOST",
			wantSelected: "FULL",
		},
		{
			name: "short rows still report their bar count",
			batch: []scanResult{
				priced("SHORT", flatSeries("SHORT", 5, 100, 1200)),
			},
			topN:         3,
			wantRank:     "SHORT",
			wantSelected: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := &Decider{Cfg: Config{LLMTopN: tc.topN}}
			ranked := rankBatch(tc.batch)
			if got := rowSymbols(ranked); got != tc.wantRank {
				t.Fatalf("ranked = %s, want %s", got, tc.wantRank)
			}
			selected := d.selectTop(tc.batch)
			if got := rowSymbols(selected); got != tc.wantSelected {
				t.Fatalf("selected = %s, want %s", got, tc.wantSelected)
			}
			for _, row := range selected {
				if !row.Complete || row.Bars < screenBars {
					t.Fatalf("selected %s with %d bars, want complete rows only", row.Symbol, row.Bars)
				}
			}
			for _, row := range ranked {
				if row.Symbol == "SHORT" && row.Bars != 5 {
					t.Fatalf("SHORT bars = %d, want 5", row.Bars)
				}
			}
		})
	}
}

// TestScreenSkipsUnpricedSymbols: a skipped or failed fetch never became
// a candidate, so it cannot occupy a top-N slot.
func TestScreenSkipsUnpricedSymbols(t *testing.T) {
	batch := []scanResult{
		{symbol: "NOBARS", skip: true},
		{symbol: "BROKEN", err: errors.New("quote: timeout")},
		priced("GOOD", flatSeries("GOOD", 21, 100, 1200)),
	}
	d := &Decider{Cfg: Config{LLMTopN: 3}}

	if got := rowSymbols(rankBatch(batch)); got != "GOOD" {
		t.Fatalf("ranked = %s, want only GOOD", got)
	}
	if got := rowSymbols(d.selectTop(batch)); got != "GOOD" {
		t.Fatalf("selected = %s, want only GOOD", got)
	}
}

// TestScreenMetrics pins the metric definitions, not just the order: a
// flat series has a zero return, average volume, and ATR equal to its
// two-point span as a percent of price.
func TestScreenMetrics(t *testing.T) {
	cases := []struct {
		name       string
		bars       []marketdata.Bar
		wantReturn float64
		wantATRPct float64
		wantVolume float64
		wantScore  float64
		wantBars   int
		complete   bool
	}{
		{
			name:       "flat series",
			bars:       flatSeries("FLAT", 21, 100, 1200),
			wantReturn: 0,
			wantATRPct: 2,
			wantVolume: 1,
			wantScore:  screenWeightATR * 2.0 / screenATRCapPct,
			wantBars:   21,
			complete:   true,
		},
		{
			name:       "five percent move with average volume",
			bars:       lastMoveSeries("UP", 21, 100, 105, 1000, 1000),
			wantReturn: 0.05,
			wantATRPct: 32.0 / 14 / 105 * 100,
			wantVolume: 1,
			wantScore:  screenWeightReturn + screenWeightATR*(32.0/14/105*100)/screenATRCapPct,
			wantBars:   21,
			complete:   true,
		},
		{
			name:       "half volume",
			bars:       lastMoveSeries("QUIET", 21, 100, 100, 1200, 600),
			wantReturn: 0,
			wantATRPct: 2,
			wantVolume: 0.5,
			wantScore:  -screenWeightVolume + screenWeightATR*2.0/screenATRCapPct,
			wantBars:   21,
			complete:   true,
		},
		{
			name:     "empty",
			bars:     nil,
			wantBars: 0,
			complete: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := scoreBars("X", tc.bars)
			if row.Bars != tc.wantBars {
				t.Fatalf("bars = %d, want %d", row.Bars, tc.wantBars)
			}
			if row.Complete != tc.complete {
				t.Fatalf("complete = %v, want %v", row.Complete, tc.complete)
			}
			if !tc.complete {
				return
			}
			if !closeEnough(row.Return20, tc.wantReturn) {
				t.Errorf("return = %v, want %v", row.Return20, tc.wantReturn)
			}
			if !closeEnough(row.ATRPct, tc.wantATRPct) {
				t.Errorf("atr%% = %v, want %v", row.ATRPct, tc.wantATRPct)
			}
			if !closeEnough(row.VolumeRatio, tc.wantVolume) {
				t.Errorf("volume ratio = %v, want %v", row.VolumeRatio, tc.wantVolume)
			}
			if !closeEnough(row.Score, tc.wantScore) {
				t.Errorf("score = %v, want %v", row.Score, tc.wantScore)
			}
		})
	}
}

// TestScreenIgnoresBarOrder: a source that hands bars back newest-first
// must score identically to one that hands them back oldest-first.
func TestScreenIgnoresBarOrder(t *testing.T) {
	oldest := lastMoveSeries("UP", 21, 100, 110, 1000, 2000)
	newest := make([]marketdata.Bar, len(oldest))
	for i, b := range oldest {
		newest[len(oldest)-1-i] = b
	}

	want := scoreBars("UP", oldest)
	got := scoreBars("UP", newest)
	if !closeEnough(got.Score, want.Score) ||
		!closeEnough(got.Return20, want.Return20) ||
		!closeEnough(got.ATRPct, want.ATRPct) ||
		!closeEnough(got.VolumeRatio, want.VolumeRatio) {
		t.Fatalf("reversed bars scored %+v, want %+v", got, want)
	}
}

// TestScreenTopNDefault: a Config with no LLMTopN screens the default
// number, so a hand-built config never sends the whole batch on.
func TestScreenTopNDefault(t *testing.T) {
	if got := Defaults().LLMTopN; got != 3 {
		t.Fatalf("Defaults().LLMTopN = %d, want 3", got)
	}
	if got := (&Decider{}).topN(); got != defaultTopN {
		t.Fatalf("empty config topN = %d, want %d", got, defaultTopN)
	}
	if got := (&Decider{Cfg: Config{LLMTopN: 2}}).topN(); got != 2 {
		t.Fatalf("configured topN = %d, want 2", got)
	}
}

// TestScanBarCountCoversReaders: the batch fetch must ask for at least as
// many bars as both readers need, or every symbol is fetched short and the
// screen selects nothing while the scan still reports no failures.
func TestScanBarCountCoversReaders(t *testing.T) {
	cases := []struct {
		name string
		want int
	}{
		{name: "screen", want: screenBars},
		{name: "exit atr", want: defaultExitParams.ATRPeriod + 1},
	}
	got := scanBarCount()
	for _, c := range cases {
		if got < c.want {
			t.Fatalf("scanBarCount() = %d, want >= %s window %d", got, c.name, c.want)
		}
	}
}

func closeEnough(got, want float64) bool {
	return math.Abs(got-want) <= 1e-9
}
