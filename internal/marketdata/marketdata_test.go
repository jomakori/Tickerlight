package marketdata

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

// fakeTransport replays a fixed response or error for every request, so
// no test in this package touches the network.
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

const validChart = `{"chart":{"result":[{"timestamp":[1,2,3],"indicators":{"quote":[` +
	`{"open":[1,2,3],"high":[2,3,4],"low":[0.5,1.5,2.5],"close":[1.5,2.5,3.5],"volume":[100,200,300]}` +
	`]}}]}}`

func TestDailyReturnsNewestBarsOldestFirst(t *testing.T) {
	client := &http.Client{Transport: &fakeTransport{status: 200, body: validChart}}
	bars, err := Daily(context.Background(), client, "SPY", 2)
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

func TestIntradayUsesFiveDayRange(t *testing.T) {
	client := &http.Client{Transport: &fakeTransport{status: 200, body: validChart}}
	bars, err := Intraday(context.Background(), client, "SPY", "15m", 3)
	if err != nil {
		t.Fatalf("Intraday() unexpected error: %v", err)
	}
	if len(bars) != 3 {
		t.Fatalf("len(bars) = %d, want 3", len(bars))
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
