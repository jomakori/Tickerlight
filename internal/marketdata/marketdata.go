// Package marketdata is the decider's bar source contract.
//
// It deliberately holds no transport: which venue serves bars is a wiring
// decision (see cmd/trading-decider), and the decider only needs the
// error vocabulary and the bar shape to scan a batch of symbols. A symbol
// the venue has no bars for — halted, delisted, or listed today — must
// come back as ErrNoBars so the scan skips it instead of treating it as
// an engine failure.
package marketdata

import (
	"context"
	"errors"
	"time"
)

// ErrNoBars reports that the venue has no bars for a symbol. It is a
// skip condition, not an engine failure: the decider counts the symbol
// in scan_failed and moves on without evaluating it.
var ErrNoBars = errors.New("marketdata: no bars for symbol")

// Bar is one OHLCV interval.
type Bar struct {
	Symbol string
	Start  time.Time
	Open   float64
	High   float64
	Low    float64
	Close  float64
	Volume float64
}

// Source is the bar provider the decider scans through. Callers implement
// it against whatever feed they run; Bars must return ErrNoBars (possibly
// wrapped) when the symbol has no data, and any other error when the feed
// itself failed.
type Source interface {
	Bars(ctx context.Context, symbol string) ([]Bar, error)
}

// IsNoBars reports whether err means "this symbol has no bars", unwrapping
// the chain so a source may add its own context.
func IsNoBars(err error) bool {
	return errors.Is(err, ErrNoBars)
}
