package marketdata

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// fakeTransport replays a fixed response or error for every request, so
// error-path tests never open a socket.
type fakeTransport struct {
	status int
	body   string
	err    error
}

func (f *fakeTransport) RoundTrip(*http.Request) (*http.Response, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &http.Response{
		StatusCode: f.status,
		Body:       io.NopCloser(strings.NewReader(f.body)),
		Header:     make(http.Header),
	}, nil
}

// chartJSON renders a chart response whose bars close at closes[i], with
// timestamps 1..n so tests can assert both ordering and truncation.
func chartJSON(closes []float64) string {
	ts := make([]int64, len(closes))
	open := make([]float64, len(closes))
	vol := make([]float64, len(closes))
	for i, c := range closes {
		ts[i] = int64(i + 1)
		open[i] = c
		vol[i] = 100
	}
	body, err := json.Marshal(map[string]any{
		"chart": map[string]any{
			"result": []any{map[string]any{
				"timestamp": ts,
				"indicators": map[string]any{
					"quote": []any{map[string]any{
						"open":   open,
						"high":   closes,
						"low":    closes,
						"close":  closes,
						"volume": vol,
					}},
				},
			}},
		},
	})
	if err != nil {
		panic("marketdata: marshal fixture: " + err.Error())
	}
	return string(body)
}

// request is the part of an incoming chart request tests assert on.
type request struct {
	path  string
	query url.Values
}

// startChartServer serves body for every request and points chartBaseURL at
// itself for the duration of t, so no test in this package touches the
// network.
func startChartServer(t *testing.T, body string) (*httptest.Server, *request) {
	t.Helper()
	got := &request{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.path = r.URL.Path
		got.query = r.URL.Query()
		if _, err := io.WriteString(w, body); err != nil {
			t.Errorf("write fixture: %v", err)
		}
	}))
	old := chartBaseURL
	chartBaseURL = srv.URL
	t.Cleanup(func() {
		chartBaseURL = old
		srv.Close()
	})
	return srv, got
}

func TestRangeAndIntervalPerRequest(t *testing.T) {
	cases := []struct {
		name         string
		call         func(*http.Client) ([]Bar, error)
		wantRange    string
		wantInterval string
	}{
		{
			name:         "daily asks three months of daily bars",
			call:         func(c *http.Client) ([]Bar, error) { return Daily(context.Background(), c, "SPY", 21) },
			wantRange:    "3mo",
			wantInterval: "1d",
		},
		{
			name: "gate asks 60 days of 15m bars",
			call: func(c *http.Client) ([]Bar, error) {
				return Intraday(context.Background(), c, "SPY", "15m", 30*26)
			},
			wantRange:    "60d",
			wantInterval: "15m",
		},
		{
			name:         "hourly asks two years of 1h bars",
			call:         func(c *http.Client) ([]Bar, error) { return Intraday(context.Background(), c, "SPY", "1h", 780) },
			wantRange:    "730d",
			wantInterval: "1h",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, got := startChartServer(t, chartJSON([]float64{1, 2, 3}))
			if _, err := tc.call(srv.Client()); err != nil {
				t.Fatalf("fetch unexpected error: %v", err)
			}
			if want := "/v8/finance/chart/SPY"; got.path != want {
				t.Errorf("path = %q, want %q", got.path, want)
			}
			if r := got.query.Get("range"); r != tc.wantRange {
				t.Errorf("range = %q, want %q", r, tc.wantRange)
			}
			if i := got.query.Get("interval"); i != tc.wantInterval {
				t.Errorf("interval = %q, want %q", i, tc.wantInterval)
			}
		})
	}
}

func TestIntradayTruncatesToNewestN(t *testing.T) {
	closes := make([]float64, 800)
	for i := range closes {
		closes[i] = float64(i + 1)
	}
	srv, _ := startChartServer(t, chartJSON(closes))

	bars, err := Intraday(context.Background(), srv.Client(), "SPY", "15m", 780)
	if err != nil {
		t.Fatalf("Intraday() unexpected error: %v", err)
	}
	if len(bars) != 780 {
		t.Fatalf("len(bars) = %d, want 780", len(bars))
	}
	if bars[0].Close != 21 || bars[len(bars)-1].Close != 800 {
		t.Fatalf("bars span %v..%v, want 21..800", bars[0].Close, bars[len(bars)-1].Close)
	}
}

func TestDailyReturnsNewestBarsOldestFirst(t *testing.T) {
	srv, _ := startChartServer(t, chartJSON([]float64{1.5, 2.5, 3.5}))
	bars, err := Daily(context.Background(), srv.Client(), "SPY", 2)
	if err != nil {
		t.Fatalf("Daily() unexpected error: %v", err)
	}
	if len(bars) != 2 {
		t.Fatalf("len(bars) = %d, want 2", len(bars))
	}
	if bars[0].Close != 2.5 || bars[1].Close != 3.5 {
		t.Fatalf("bars = %+v, want oldest-first newest 2", bars)
	}
}

func TestRangeForFallsBackOnUnknownInterval(t *testing.T) {
	if got := rangeFor("7m"); got != defaultRange {
		t.Fatalf("rangeFor(7m) = %q, want %q", got, defaultRange)
	}
}

func TestFetchErrors(t *testing.T) {
	cases := []struct {
		name      string
		transport *fakeTransport
	}{
		{"non-200 status", &fakeTransport{status: 500, body: "server error"}},
		{"malformed json", &fakeTransport{status: 200, body: "{not json"}},
		{"empty result array", &fakeTransport{status: 200, body: `{"chart":{"result":[]}}`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: tc.transport}
			_, err := Daily(context.Background(), client, "SPY", 5)
			if err == nil {
				t.Fatal("Daily() = nil error, want ErrNoBars")
			}
			if !strings.Contains(err.Error(), "no bars") {
				t.Fatalf("err = %v, want it to wrap ErrNoBars", err)
			}
		})
	}
}
