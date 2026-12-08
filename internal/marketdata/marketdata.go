// Package marketdata fetches historical price bars from Yahoo Finance's
// public chart endpoint. It has no knowledge of positions, orders, or
// exits — those live in internal/exits and internal/decider.
package marketdata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Bar is one OHLCV price bar.
type Bar struct {
	TS     time.Time
	Open   float64
	High   float64
	Low    float64
	Close  float64
	Volume float64
}

// ErrNoBars is returned when the chart endpoint answers with a non-200
// status, a body that does not parse, or a result set with no bars.
var ErrNoBars = errors.New("marketdata: no bars")

// userAgent is sent on every request this package makes.
const userAgent = "Tickerlight/1.0"

// chartResponse mirrors the fields this package reads from Yahoo
// Finance's chart API; any other field in the response is ignored.
type chartResponse struct {
	Chart struct {
		Result []struct {
			Timestamp  []int64 `json:"timestamp"`
			Indicators struct {
				Quote []struct {
					Open   []float64 `json:"open"`
					High   []float64 `json:"high"`
					Low    []float64 `json:"low"`
					Close  []float64 `json:"close"`
					Volume []float64 `json:"volume"`
				} `json:"quote"`
			} `json:"indicators"`
		} `json:"result"`
	} `json:"chart"`
}

// Daily returns the newest n daily bars for symbol, oldest first.
func Daily(ctx context.Context, c *http.Client, symbol string, n int) ([]Bar, error) {
	return fetch(ctx, c, symbol, "1mo", "1d", n)
}

// Intraday returns the newest n bars for symbol at interval, oldest first.
func Intraday(ctx context.Context, c *http.Client, symbol, interval string, n int) ([]Bar, error) {
	return fetch(ctx, c, symbol, "5d", interval, n)
}

// fetch calls the chart endpoint for symbol over rng/interval and returns
// the newest n bars, oldest first.
func fetch(ctx context.Context, c *http.Client, symbol, rng, interval string, n int) ([]Bar, error) {
	u := url.URL{
		Scheme: "https",
		Host:   "query1.finance.yahoo.com",
		Path:   "/v8/finance/chart/" + symbol,
	}
	q := url.Values{}
	q.Set("range", rng)
	q.Set("interval", interval)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("marketdata: %s: build request: %w", symbol, err)
	}
	req.Header.Set("User-Agent", userAgent)

	if c == nil {
		c = &http.Client{Timeout: 5 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("marketdata: %s: request: %w", symbol, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %s: HTTP %d", ErrNoBars, symbol, resp.StatusCode)
	}

	var out chartResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("%w: %s: decode: %v", ErrNoBars, symbol, err)
	}
	if len(out.Chart.Result) == 0 {
		return nil, fmt.Errorf("%w: %s: empty result", ErrNoBars, symbol)
	}
	result := out.Chart.Result[0]
	if len(result.Indicators.Quote) == 0 {
		return nil, fmt.Errorf("%w: %s: no quote data", ErrNoBars, symbol)
	}
	quote := result.Indicators.Quote[0]

	bars := make([]Bar, 0, len(result.Timestamp))
	for i, ts := range result.Timestamp {
		if i >= len(quote.Close) {
			break
		}
		bars = append(bars, Bar{
			TS:     time.Unix(ts, 0).UTC(),
			Open:   valueAt(quote.Open, i),
			High:   valueAt(quote.High, i),
			Low:    valueAt(quote.Low, i),
			Close:  valueAt(quote.Close, i),
			Volume: valueAt(quote.Volume, i),
		})
	}
	if len(bars) == 0 {
		return nil, fmt.Errorf("%w: %s: no bars", ErrNoBars, symbol)
	}
	if n > 0 && len(bars) > n {
		bars = bars[len(bars)-n:]
	}
	return bars, nil
}

// valueAt returns xs[i], or 0 when the series is shorter than i.
func valueAt(xs []float64, i int) float64 {
	if i < len(xs) {
		return xs[i]
	}
	return 0
}
