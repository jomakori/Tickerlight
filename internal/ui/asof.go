package ui

import (
	"fmt"
	"time"
)

// DataAsOf is the write time of the engine snapshot behind this view and
// whether there is one. A sample-ledger view has no engine, so it has no
// timestamp to claim.
func (v View) DataAsOf() (time.Time, bool) {
	s := v.snapshot()
	if !s.Available || s.UpdatedAt.IsZero() {
		return time.Time{}, false
	}
	return s.UpdatedAt.UTC(), true
}

// AsOfText is the freshness phrase a panel prints under its title. An
// unreadable snapshot says so rather than borrowing the page render time.
func (v View) AsOfText() string {
	at, ok := v.DataAsOf()
	if !ok {
		return "unknown"
	}
	return at.Format("2006-01-02 15:04 UTC")
}

// AsOfStale reports whether the snapshot is old enough that the panel is
// showing a picture, not the current state.
func (v View) AsOfStale() bool {
	at, ok := v.DataAsOf()
	if !ok {
		return true
	}
	return v.Now.Sub(at) > 24*time.Hour
}

// AsOfLabel is the full phrase including the stale warning, so the templ and
// the tests read the same string.
func (v View) AsOfLabel() string {
	if _, ok := v.DataAsOf(); !ok {
		return "data as of unknown"
	}
	if v.AsOfStale() {
		return fmt.Sprintf("data as of %s · stale", v.AsOfText())
	}
	return "data as of " + v.AsOfText()
}
