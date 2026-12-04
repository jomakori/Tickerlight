package decider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// mcpTextServer answers any tools/call with one text result, the way the
// engine's streamable-HTTP transport does.
func mcpTextServer(t *testing.T, text string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"result": map[string]any{
				"content": []map[string]any{{"type": "text", "text": text}},
				"isError": false,
			},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestEngineQuoteParsesPrevClose pins the field that made every judge
// verdict blind: the engine report carries prev_close, so the decider must
// keep it instead of assuming the engine never sends one.
func TestEngineQuoteParsesPrevClose(t *testing.T) {
	srv := mcpTextServer(t, "symbol=SPY bid=717.5000 ask=717.5400 prev_close=712.1000 spread_bps=0.6 source=snapshot feed=iex ts=2026-12-04T15:30:00Z")
	c := &EngineClient{URL: srv.URL}

	q, err := c.Quote(t.Context(), "SPY")
	if err != nil {
		t.Fatalf("Quote: %v", err)
	}
	if q.PrevClose != 712.10 {
		t.Fatalf("PrevClose = %v, want 712.10", q.PrevClose)
	}
	if q.Last != (717.50+717.54)/2 {
		t.Fatalf("Last = %v, want the bid/ask midpoint", q.Last)
	}
}

// TestEngineQuoteWithoutPrevCloseStaysZero keeps an older engine's report
// readable: no prev_close field means zero, never a made-up price.
func TestEngineQuoteWithoutPrevCloseStaysZero(t *testing.T) {
	srv := mcpTextServer(t, "symbol=SPY bid=717.5000 ask=717.5400 ts=2026-12-04T15:30:00Z")
	c := &EngineClient{URL: srv.URL}

	q, err := c.Quote(t.Context(), "SPY")
	if err != nil {
		t.Fatalf("Quote: %v", err)
	}
	if q.PrevClose != 0 {
		t.Fatalf("PrevClose = %v, want 0 when the engine reports none", q.PrevClose)
	}
}
