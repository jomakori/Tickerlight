package decider

// Batch scan: one tick walks Cfg.ScanBatch symbols starting at the
// persisted cursor, fetches bars and quotes for them with bounded
// concurrency, drops the symbols the venue has no bars for, and only then
// evaluates the survivors. The cursor moves by the batch size, not by the
// number of survivors, so a symbol that is skipped this pass is not
// skipped from every later pass.

import (
	"context"
	"fmt"
	"sync"

	"github.com/jomakori/tickerlight/internal/marketdata"
)

// scanConcurrency is the ceiling on in-flight bar/quote fetches per tick.
// The venue tolerates a handful of parallel reads; more than this just
// trips its rate limiter, and fewer makes a 500-symbol universe scan too
// slow for a 15-minute tick.
const scanConcurrency = 6

// defaultScanBatch is the batch the decider walks when Cfg.ScanBatch is
// left unset.
const defaultScanBatch = 20

// scanResult is one symbol's fetch outcome. A result with skip set was
// dropped because the venue has no bars for it; a result with err set
// failed for another reason and is journalled without an order.
type scanResult struct {
	symbol string
	quote  Quote
	// bars is the symbol's full bar set as fetched. The screen ranks
	// from this, so the tick never re-reads a symbol it already has.
	bars []marketdata.Bar
	skip bool
	err  error
}

// cursorPath is the configured cursor file, defaulted when unset so a
// zero Config still persists somewhere predictable in production.
func (d *Decider) cursorPath() string {
	if d.Cfg.CursorPath != "" {
		return d.Cfg.CursorPath
	}
	return DefaultCursorPath
}

// scanBatchSize is how many symbols one tick scans. It is capped at the
// universe size: a batch larger than the list would wrap onto the same
// symbols twice in one pass.
func (d *Decider) scanBatchSize() int {
	n := d.Cfg.ScanBatch
	if n <= 0 {
		n = defaultScanBatch
	}
	if len(d.Cfg.Symbols) < n {
		n = len(d.Cfg.Symbols)
	}
	return n
}

// batchSymbols returns the batch that starts at index and wraps at the
// end of the universe.
func (d *Decider) batchSymbols(index int) []string {
	n := d.scanBatchSize()
	if n == 0 {
		return nil
	}
	symbols := d.Cfg.Symbols
	index %= len(symbols)
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, symbols[(index+i)%len(symbols)])
	}
	return out
}

// nextCursor is the index one full batch later, wrapped.
func nextCursor(index, batch, universe int) int {
	if universe == 0 {
		return 0
	}
	return (index + batch) % universe
}

// fetch reads bars and quotes for every symbol in the batch with at most
// scanConcurrency calls in flight. Results come back in batch order so the
// journal reads left to right.
func (d *Decider) fetch(ctx context.Context, symbols []string) []scanResult {
	results := make([]scanResult, len(symbols))
	sem := make(chan struct{}, scanConcurrency)
	var wg sync.WaitGroup
	for i, symbol := range symbols {
		wg.Add(1)
		go func(i int, symbol string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = d.fetchOne(ctx, symbol)
		}(i, symbol)
	}
	wg.Wait()
	return results
}

// fetchOne reads one symbol's bars (when a source is wired) and quote.
// A symbol with no bars never reaches the quote call: there is nothing to
// size against, and the venue would bill the read anyway.
func (d *Decider) fetchOne(ctx context.Context, symbol string) scanResult {
	r := scanResult{symbol: symbol}
	if d.Bars != nil {
		bars, err := d.Bars.Bars(ctx, symbol)
		if err != nil {
			if marketdata.IsNoBars(err) {
				r.skip = true
				return r
			}
			r.err = fmt.Errorf("bars: %w", err)
			return r
		}
		// An empty slice with no error is the same skip condition: the
		// source had nothing to say about this symbol.
		if len(bars) == 0 {
			r.skip = true
			return r
		}
		r.bars = bars
	}
	quote, err := d.Engine.Quote(ctx, symbol)
	if err != nil {
		r.err = fmt.Errorf("quote: %w", err)
		return r
	}
	r.quote = quote
	return r
}
