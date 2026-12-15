// Command trading-decider asks Jev (TypeSafe System One) what to do each
// tick and submits the answer to the trading engine, which still enforces
// its own caps, judge and arm window.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jomakori/tickerlight/internal/decider"
	"github.com/jomakori/tickerlight/internal/universe"
)

func main() {
	cfg := decider.Defaults()
	interval := flag.Duration("interval", envDuration("DECIDER_INTERVAL", cfg.Interval), "tick interval")
	journal := flag.String("journal", envString("DECIDER_JOURNAL", cfg.JournalPath), "append-only decision journal")
	cursor := flag.String("cursor", envString("DECIDER_CURSOR", cfg.CursorPath), "persisted scan cursor")
	scanBatch := flag.Int("scan-batch", envIntDefault("DECIDER_SCAN_BATCH", cfg.ScanBatch), "symbols per scan")
	llmDailyCap := flag.Int("llm-daily-cap", envIntDefault("DECIDER_LLM_DAILY_CAP", cfg.LLMDailyCap), "max Jev calls per UTC day")
	llmTopN := flag.Int("llm-top-n", envIntDefault("DECIDER_LLM_TOP_N", cfg.LLMTopN), "screen winners sent to Jev per tick")
	once := flag.Bool("once", false, "run a single tick and exit")
	minProbability := flag.Float64("min-probability", envFloatOr("TICKERLIGHT_MIN_PROBABILITY", cfg.MinProbability), "absolute floor on P(choice)")
	minProbabilityPercentile := flag.Float64("min-probability-percentile", envFloatOr("TICKERLIGHT_MIN_PROBABILITY_PERCENTILE", cfg.MinProbabilityPercentile), "percentile of recent P(choice) the confidence gate calibrates to")
	flag.Parse()

	cfg.Interval = *interval
	cfg.JournalPath = *journal
	cfg.CursorPath = *cursor
	cfg.ScanBatch = *scanBatch
	cfg.LLMDailyCap = *llmDailyCap
	cfg.LLMTopN = *llmTopN
	cfg.MinProbability = *minProbability
	cfg.MinProbabilityPercentile = *minProbabilityPercentile
	if s := envString("DECIDER_SYMBOLS", ""); s != "" {
		symbols, err := universe.Parse(s)
		if err != nil {
			log.Fatalf("decider: DECIDER_SYMBOLS: %v", err)
		}
		cfg.Symbols = symbols
	}
	if v, ok := envInt("TRADING_MCP_PER_ORDER_CAP_CENTS"); ok {
		cfg.PerOrderCapCents = v
	}
	if v, ok := envFloat("TICKERLIGHT_MAX_QUOTE_SPREAD_BPS"); ok {
		cfg.MaxQuoteSpreadBPS = v
	}
	if v := envDuration("TICKERLIGHT_MAX_QUOTE_AGE", 0); v > 0 {
		cfg.MaxQuoteAgeSec = v.Seconds()
	}
	if v, ok := envFloat("TRADING_MCP_MAX_QTY_PER_SYMBOL"); ok {
		cfg.MaxQtyPerSymbol = v
	}
	if v, ok := envFloat("TRADING_MCP_MC_MIN_PWIN"); ok {
		cfg.MCMinPWin = v
	}
	if v, ok := envFloat("TRADING_MCP_MC_MIN_EV"); ok {
		cfg.MCMinEV = v
	}

	key := os.Getenv("TYPESAFE_AI_API_KEY")
	if key == "" {
		log.Fatal("decider: TYPESAFE_AI_API_KEY is required")
	}

	engine := &decider.EngineClient{
		URL:   envString("TRADING_MCP_URL", "http://127.0.0.1:8090/mcp"),
		Token: os.Getenv("TRADING_MCP_HTTP_TOKEN"),
		HTTP:  &http.Client{Timeout: 20 * time.Second},
	}
	// Bars is left nil until a bar feed is wired: the scan then prices every
	// symbol in the batch and no symbol is skipped for lack of bars. Wire a
	// marketdata.Source here to make ErrNoBars skips real.
	d := &decider.Decider{
		Cfg:    cfg,
		Engine: engine,
		Jev:    &decider.Client{APIKey: key, HTTP: &http.Client{Timeout: 20 * time.Second}},
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	run := func() {
		if !decider.MarketSession(time.Now()) {
			log.Printf("decider: market closed, skipping tick")
			return
		}
		entries := d.Tick(ctx)
		for _, e := range entries {
			log.Printf("decider: symbol=%s choice=%s passed=%v reason=%q order=%v scan=%d/%d latency=%dms",
				e.Symbol, choiceOf(e), e.Gate.Passed, e.Gate.Reason, e.Order, e.ScanTotal, e.ScanFailed, e.LatencyMS)
		}
	}

	run()
	if *once {
		return
	}

	ticker := time.NewTicker(cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Print("decider: shutting down")
			return
		case <-ticker.C:
			run()
		}
	}
}

func choiceOf(e decider.Entry) string {
	if e.Jev == nil {
		return ""
	}
	return e.Jev.Choice
}

func envString(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envDuration(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
		log.Printf("decider: %s=%q is not a duration, using %s", key, v, def)
	}
	return def
}

func envInt(key string) (int64, bool) {
	v := os.Getenv(key)
	if v == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func envIntDefault(key string, def int) int {
	if v, ok := envInt(key); ok {
		return int(v)
	}
	return def
}

func envFloat(key string) (float64, bool) {
	v := os.Getenv(key)
	if v == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

func envFloatOr(key string, def float64) float64 {
	if v, ok := envFloat(key); ok {
		return v
	}
	return def
}
