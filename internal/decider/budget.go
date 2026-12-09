package decider

// Daily Jev call cap. Every Jev call costs money and the tick runs
// unattended, so the decider spends at most Cfg.LLMDailyCap calls per UTC
// calendar day.
//
// The tally is read back out of the decisions journal rather than kept in
// memory: a restart mid-day must resume the day's count instead of
// resetting it, and the journal is the only durable record of what was
// already spent. A journal that cannot be read or parsed holds the tick —
// an uncountable budget is treated as a spent budget, because a cap that
// silently resets is not a cap.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// defaultDailyCap is the per-UTC-day Jev call ceiling when Cfg.LLMDailyCap
// is left unset: at a 15-minute tick over a 6.5-hour session that is a
// wide margin over one call per tick, and it still bounds a runaway loop.
const defaultDailyCap = 500

// dailyCap is the effective per-day ceiling. A zero (or negative) config
// falls back to defaultDailyCap so a hand-built Config still has a cap.
func (d *Decider) dailyCap() int {
	if d.Cfg.LLMDailyCap > 0 {
		return d.Cfg.LLMDailyCap
	}
	return defaultDailyCap
}

// jevBudget is one day's allowance as the tick spends it. It is read once
// at tick start (so a batch of candidates cannot each re-read the journal)
// and every call attempt spends one unit before the call goes out, so a
// failed call still counts.
type jevBudget struct {
	cap   int
	spent int
}

// available reports whether one more call may be made.
func (b *jevBudget) available() bool { return b.spent < b.cap }

// spend records one call attempt.
func (b *jevBudget) spend() { b.spent++ }

// journalRecord is the slice of a journal line the cap needs. Jev is kept
// raw so an older line that carries a decision but no jev_called flag
// still counts, and a line with neither does not.
type journalRecord struct {
	Time      string          `json:"ts"`
	JevCalled bool            `json:"jev_called"`
	Jev       json.RawMessage `json:"jev"`
}

// called reports whether the line records a Jev call attempt. Lines
// written before this cap existed only carry a successful answer in jev;
// lines written since also carry jev_called for attempts that failed.
func (r journalRecord) called() bool {
	if r.JevCalled {
		return true
	}
	return len(r.Jev) > 0 && string(r.Jev) != "null"
}

// countJevCalls returns how many Jev call attempts the journal at path
// records for day's UTC calendar date. A missing journal is zero calls,
// not an error: the first tick of a fresh deployment has no history. A
// line that cannot be parsed is an error, because a truncated line could
// hide a call and undercounting is the one direction this cap must never
// take.
func countJevCalls(path string, day time.Time) (int, error) {
	if path == "" {
		return 0, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()

	year, month, dayOfMonth := day.UTC().Date()
	r := bufio.NewReader(f)
	count := 0
	for line := 1; ; line++ {
		raw, readErr := r.ReadBytes('\n')
		if len(raw) > 0 {
			var rec journalRecord
			if err := json.Unmarshal(raw, &rec); err != nil {
				return 0, fmt.Errorf("line %d: %w", line, err)
			}
			if rec.called() {
				ts, err := time.Parse(time.RFC3339, rec.Time)
				if err != nil {
					return 0, fmt.Errorf("line %d: ts %q: %w", line, rec.Time, err)
				}
				y, m, d := ts.UTC().Date()
				if y == year && m == month && d == dayOfMonth {
					count++
				}
			}
		}
		if readErr == io.EOF {
			return count, nil
		}
		if readErr != nil {
			return 0, readErr
		}
	}
}
