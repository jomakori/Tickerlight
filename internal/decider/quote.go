package decider

// Quote guards: a quote the judge cannot trust must never become a verdict,
// so it skips the tick before the Jev call instead.

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	defaultMaxQuoteSpreadBPS = 100.0
	defaultMaxQuoteAgeSec    = 60.0
)

// maxQuoteSpreadBPS is the configured spread ceiling, or the default when unset.
func (c Config) maxQuoteSpreadBPS() float64 {
	if c.MaxQuoteSpreadBPS <= 0 {
		return defaultMaxQuoteSpreadBPS
	}
	return c.MaxQuoteSpreadBPS
}

// maxQuoteAge is the configured quote age ceiling, or the default when unset.
func (c Config) maxQuoteAge() time.Duration {
	sec := c.MaxQuoteAgeSec
	if sec <= 0 {
		sec = defaultMaxQuoteAgeSec
	}
	return time.Duration(sec * float64(time.Second))
}

// QuoteGuard returns the skip reason for an unusable quote, or "" to proceed.
func QuoteGuard(q Quote, now time.Time, cfg Config) string {
	if q.Bid <= 0 || q.Ask <= 0 || q.Ask <= q.Bid {
		return ReasonQuoteInvalid
	}
	ts, err := parseQuoteTime(q.LastUpdate)
	if err != nil {
		// Freshness cannot be shown, so the quote is treated as stale.
		return ReasonQuoteStale
	}
	if now.Sub(ts) > cfg.maxQuoteAge() {
		return ReasonQuoteStale
	}
	mid := (q.Bid + q.Ask) / 2
	if (q.Ask-q.Bid)/mid*1e4 > cfg.maxQuoteSpreadBPS() {
		return ReasonQuoteWide
	}
	return ""
}

// parseQuoteTime reads an RFC3339 or epoch-seconds quote stamp.
func parseQuoteTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, errors.New("quote: missing timestamp")
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return time.Unix(n, 0), nil
	}
	return time.Time{}, fmt.Errorf("quote: unparsable timestamp %q", s)
}
