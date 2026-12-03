// Package ui renders the Tickerlight ops console as templ components.
//
// All values are server-rendered from the local sample ledger; the only
// client-side work left is progressive enhancement (chart crosshair, cooldown
// ticker, keyboard shortcuts) in web/static/app.js.
package ui

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jomakori/tickerlight/internal/decisionsread"
	"github.com/jomakori/tickerlight/internal/engine"
	"github.com/jomakori/tickerlight/internal/status"
	"github.com/jomakori/tickerlight/internal/tickerdata"
)

// Tab names, in nav order.
const (
	TabOverview    = "overview"
	TabJournal     = "journal"
	TabCalibration = "calibration"
	TabRisk        = "risk"
	TabPolicy      = "policy"
	TabDecisions   = "decisions"
)

// Tabs is the nav order, shared by the sidebar and the bottom tab bar.
var Tabs = []struct{ Key, Label string }{
	{TabOverview, "Overview"},
	{TabJournal, "Journal"},
	{TabCalibration, "Calibration"},
	{TabRisk, "Risk state"},
	{TabPolicy, "Policy"},
	{TabDecisions, "Decisions"},
}

// View is everything a page or HTMX fragment needs to render.
type View struct {
	Tab      string
	Range    tickerdata.Range
	Filter   tickerdata.Filter
	Rows     []tickerdata.Attempt
	Now      time.Time
	Limits   tickerdata.Limits
	Selected *tickerdata.Attempt
	// Status is the engine's own account of itself, read from the snapshot
	// file beside its journal. Its zero value means no snapshot was read, and
	// the console then keeps the wording and caps it shipped with: it does not
	// guess a mode.
	Status status.Snapshot
	// Source names where the rows came from: empty means the built-in
	// sample ledger. The header repeats it so a page showing real journal
	// rows never claims to be sample data.
	Source string
	// Policy is the engine policy reading for the Policy tab. Its zero value
	// renders the unavailable panel: no caps, and nothing inferred from their
	// absence.
	Policy PolicyData
	// Control is the Overview kill-and-disarm panel: whether this process
	// carries an engine admin client, the identity-backed form token, and the
	// engine's answer from the last control. Its zero value renders the panel's
	// "no admin client" sentence and no form.
	Control ControlData
	// Decisions are the decider's journal rows, oldest first, as read on
	// this request. Empty with DecisionsNote set means the journal has no
	// decisions yet; DecisionsUnavailable means it could not be read.
	Decisions []decisionsread.Entry
	// DecisionsNote says where those rows came from, or why there are none.
	DecisionsNote string
	// DecisionsUnavailable reports an unreadable decisions journal, so the
	// panel says so rather than showing an empty day.
	DecisionsUnavailable bool
}

// PolicyData is what the Policy tab renders: the engine's caps_status reading,
// when the engine answered. Every field it shows — money, mode, judge threshold
// and alert-sink state — comes from that one response, so the panel has one
// source of truth. The zero value renders the unavailable panel: no caps, and
// nothing inferred from their absence.
type PolicyData struct {
	// Arm is the arming card's state. It rides on the policy reading because
	// both answer the same question: what the engine will let this session do.
	Arm ArmData
	// Available reports whether Caps holds a reading from the engine. When it
	// is false the panel shows the failure and no numbers at all.
	Available bool
	Caps      engine.Caps
	// Reason is the engine's failure, shown verbatim under the unavailable
	// panel.
	Reason string
}

// UsedPct is the share of the daily cap already dispatched, for the meter. A
// cap of zero or less has no utilisation to draw, so it reports none.
func (d PolicyData) UsedPct() float64 {
	if d.Caps.DailyCents <= 0 {
		return 0
	}
	return float64(d.Caps.SpentCents) / float64(d.Caps.DailyCents)
}

// SourceLabel is the origin phrase used in the title and session panel.
func (v View) SourceLabel() string {
	if v.Source == "" {
		return "sample data"
	}
	return v.Source
}

// SourceBadge is the corner badge: where the rows came from plus the funding
// claim the engine's snapshot supports. With no snapshot — or a paper one — it
// keeps the standing paper-only reminder; only a snapshot that says live is
// allowed to say real funds. Sample mode never says either: it has no engine.
func (v View) SourceBadge() string {
	if v.Source == "" {
		return "Sample data · paper only"
	}
	return "Attempt journal · " + v.Funding()
}

// SourceLine is the session-panel sentence: the origin plus what the engine says
// it is spending. Without a snapshot this is the same "no real funds" line the
// console has always shown.
func (v View) SourceLine() string {
	if v.Source == "" {
		return "Sample data · no real funds"
	}
	return "Attempt journal · " + v.FundingNote()
}

// snapshot is the engine reading this view is allowed to trust: none at all
// when the rows are the built-in sample ledger. Sample mode has no engine, so
// it renders sample-data copy and sample caps no matter what a caller put in
// Status.
func (v View) snapshot() status.Snapshot {
	if v.Source == "" {
		return status.Snapshot{}
	}
	return v.Status
}

// Live reports whether the engine's snapshot says it is trading real funds.
// Only a snapshot that named the live mode counts; silence is not liveness.
func (v View) Live() bool { return v.snapshot().Live() }

// Funding is the money phrase the corner badge and the document title carry.
func (v View) Funding() string {
	if v.Live() {
		return "live · real funds"
	}
	return "paper only"
}

// FundingNote is the session-panel phrasing of the same claim.
func (v View) FundingNote() string {
	if v.Live() {
		return "real funds"
	}
	return "no real funds"
}

// AccountLabel names the account the session panel is looking at.
func (v View) AccountLabel() string {
	if v.Live() {
		return "Live account"
	}
	return "Paper account"
}

// Armed is the engine's arming flag. With no snapshot the console has no engine
// to read, so it reports disarmed rather than implying a live session.
func (v View) Armed() bool { return v.snapshot().Armed }

// Kill is the engine's kill-switch flag. With no snapshot it reports released.
func (v View) Kill() bool { return v.snapshot().Kill }

// CapsView is the set of cap numbers the shell chip and the Overview caps card
// draw. Engine is true when they came from the engine's snapshot; false means
// they are the sample limits this console has always shown, so an install with
// no snapshot renders byte-for-byte what it rendered before.
type CapsView struct {
	Engine    bool
	PerOrder  float64
	Daily     float64
	Remaining float64
	Used      float64
}

// Util is the share of the daily cap consumed. A cap of zero or less has no
// utilisation to draw.
func (c CapsView) Util() float64 {
	if c.Daily <= 0 {
		return 0
	}
	return c.Used / c.Daily
}

// ChipDen is the chip's second line: the daily cap, plus the headroom the
// engine reported when there is one.
func (c CapsView) ChipDen() string {
	if c.Engine {
		return "of " + USD(c.Daily) + " · " + USD(c.Remaining) + " left"
	}
	return "of " + USD(c.Daily)
}

// dollars converts engine cents to the float the money formatters take.
func dollars(n int64) float64 { return float64(n) / 100 }

// Caps resolves the cap numbers once, so the chip and the caps card can never
// disagree about which caps are in force.
func (v View) Caps() CapsView {
	if snap := v.snapshot(); snap.Available {
		daily := dollars(snap.DailyCapCents)
		remaining := dollars(snap.DailyRemainingCents)
		return CapsView{
			Engine:    true,
			PerOrder:  dollars(snap.PerOrderCapCents),
			Daily:     daily,
			Remaining: remaining,
			Used:      daily - remaining,
		}
	}
	used := v.RollingUsed()
	return CapsView{
		PerOrder:  v.Limits.PerOrder,
		Daily:     v.Limits.Daily,
		Remaining: v.Limits.Daily - used,
		Used:      used,
	}
}

// EngineLimits is the policy the engine reports enforcing, resolved once for
// the panels that print it. A figure the snapshot did not carry is reported
// as unknown: the console never substitutes a fixture number for a real one.
type EngineLimits struct {
	// Known reports that the caps came from an engine snapshot. The built-in
	// sample ledger also sets it, from the fixture that ledger is written
	// against.
	Known    bool
	PerOrder float64
	Daily    float64
	// JudgeMin is zero when the status file carried no threshold.
	JudgeMin float64
	// Floor is zero when no calibration floor is in force or known.
	Floor int
}

// PolicyLimits resolves the caps, judge threshold and calibration floor the
// panels print. A journal-backed console whose snapshot could not be read
// reports every value as unknown rather than borrowing the sample policy.
func (v View) PolicyLimits() EngineLimits {
	if snap := v.snapshot(); snap.Available {
		return EngineLimits{
			Known:    true,
			PerOrder: dollars(snap.PerOrderCapCents),
			Daily:    dollars(snap.DailyCapCents),
			JudgeMin: snap.JudgeThreshold,
			Floor:    snap.CalibrationMinSamples,
		}
	}
	if v.Source == "" {
		l := tickerdata.DefaultLimits()
		return EngineLimits{Known: true, PerOrder: l.PerOrder, Daily: l.Daily, JudgeMin: l.JudgeMin, Floor: l.MinN}
	}
	return EngineLimits{}
}

// PerOrderText renders the per-order cap, or unknown when the snapshot has
// not been read.
func (l EngineLimits) PerOrderText() string {
	if !l.Known {
		return "unknown"
	}
	return USD(l.PerOrder)
}

// DailyText renders the rolling-24h cap, or unknown.
func (l EngineLimits) DailyText() string {
	if !l.Known {
		return "unknown"
	}
	return USD(l.Daily)
}

// JudgeText renders the judge threshold, or unknown.
func (l EngineLimits) JudgeText() string {
	if l.JudgeMin <= 0 {
		return "unknown"
	}
	return fmt.Sprintf("%.2f", l.JudgeMin)
}

// FloorText renders the calibration floor, or unknown.
func (l EngineLimits) FloorText() string {
	if l.Floor <= 0 {
		return "unknown"
	}
	return strconv.Itoa(l.Floor)
}

// NewView builds the default view over a ledger.
func NewView(rows []tickerdata.Attempt, now time.Time) View {
	return View{
		Tab:    TabOverview,
		Range:  tickerdata.RangeAll,
		Filter: tickerdata.Filter{},
		Rows:   rows,
		Now:    now,
		Limits: tickerdata.DefaultLimits(),
	}
}

// Filtered returns the journal rows matching the current filter, newest first.
func (v View) Filtered() []tickerdata.Attempt {
	return tickerdata.FilterRows(v.Rows, v.Filter)
}

// InRange returns the overview rows for the current range.
func (v View) InRange() []tickerdata.Attempt {
	return tickerdata.InRange(v.Rows, v.Range, v.Now)
}

// RollingUsed is the trailing-24h dispatched notional.
func (v View) RollingUsed() float64 {
	return tickerdata.RollingUsed(v.Rows, v.Now)
}

// ---------- formatting helpers ----------

// USD renders an unsigned-ish money value: "−$12.40" for negatives, "$12.40"
// otherwise (U+2212 minus, matching the dashboard's typography).
func USD(n float64) string {
	if n < 0 {
		return "−$" + money(-n)
	}
	return "$" + money(n)
}

// USDSigned always shows a sign, used for realized P&L: "+$12.40" / "−$8.15".
func USDSigned(n float64) string {
	switch {
	case n > 0:
		return "+$" + money(n)
	case n < 0:
		return "−$" + money(-n)
	default:
		return "$0.00"
	}
}

func money(n float64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	whole := int64(n)
	cents := int64((n-float64(whole))*100 + 0.5)
	if cents >= 100 {
		whole++
		cents -= 100
	}
	s := group(whole) + "." + fmt.Sprintf("%02d", cents)
	if neg {
		return "−" + s
	}
	return s
}

func group(n int64) string {
	s := strconv.FormatInt(n, 10)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
	}
	for i := rem; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// Pct formats a ratio as a percentage. d is the number of decimals.
func Pct(n float64, d int) string {
	return strconv.FormatFloat(n*100, 'f', d, 64) + "%"
}

// Qty formats a quantity: whole numbers as integers, fractions to 2dp.
func Qty(n float64) string {
	if n >= 1 {
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	return strconv.FormatFloat(n, 'f', 2, 64)
}

// Px formats a price with thousands separators and 2 decimals.
func Px(n float64) string {
	return "$" + money(n)
}

// HMS is the UTC clock portion of a timestamp ("09:12:04Z").
func HMS(t time.Time) string { return t.UTC().Format("15:04:05") + "Z" }

// MD is the UTC month-day portion ("10-29").
func MD(t time.Time) string { return t.UTC().Format("01-02") }

// Pad4 is the zero-padded attempt number.
func Pad4(n int) string { return fmt.Sprintf("%04d", n) }

// ReasonText is the human explanation shown for an attempt, shared by the
// event list, the chart tooltip and the detail chain.
//
// A row that carries its own reason code (one read from the attempt
// journal) reports that code instead of a sentence computed from the
// sample policy: the console does not know the live caps, and inventing a
// figure would tell an operator that a real refusal happened against a
// limit that was never in force. Sentences therefore name the gate and
// never a figure; the figures live in EngineLimits, which the panels print
// from the engine's own status file.
func ReasonText(r tickerdata.Attempt) string {
	switch r.Outcome {
	case tickerdata.Arm:
		if r.Detail == "" {
			return "Blocked at the arm gate"
		}
		return "Blocked at the arm gate — " + r.Detail
	case tickerdata.Engine:
		if r.Detail == "" {
			return "Engine failure"
		}
		return "Engine failure — " + r.Detail
	case tickerdata.Cap:
		if r.Detail != "" {
			return "Blocked by cap — " + r.Detail
		}
		return "Blocked by cap"
	case tickerdata.Kill:
		if r.Detail == "" {
			return "Blocked by kill switch"
		}
		return "Blocked by kill switch — " + r.Detail
	case tickerdata.Judge:
		p := r.P
		if score, ok := r.Score(); ok {
			p = score
		}
		if p == 0 && r.Detail != "" {
			return "Blocked by judge — " + r.Detail
		}
		return fmt.Sprintf("Blocked by judge — p=%.2f is below the threshold", p)
	case tickerdata.Venue:
		return fmt.Sprintf("Venue rejected — %s: %s", tickerdata.VenueName(r.Venue), r.Detail)
	default:
		return "Filled"
	}
}

// StageStates returns the per-stage status word for the spine aria label.
func StageStates(o tickerdata.Outcome) []string {
	meta := o.Meta()
	out := make([]string, len(tickerdata.Stages))
	for i := range tickerdata.Stages {
		switch {
		case meta.Stop < 0 || i < meta.Stop:
			out[i] = "passed"
		case i == meta.Stop && meta.Kind == tickerdata.KindBad:
			out[i] = "failed"
		case i == meta.Stop:
			out[i] = "blocked"
		default:
			out[i] = "not reached"
		}
	}
	return out
}

// ---------- URL helpers ----------

// JournalURL builds a journal URL carrying the filter state and optional
// selected attempt.
func JournalURL(f tickerdata.Filter, sel int) string {
	q := url.Values{}
	if f.Outcome != "" && f.Outcome != "all" {
		q.Set("outcome", f.Outcome)
	}
	if f.Venue != "" && f.Venue != "all" {
		q.Set("venue", f.Venue)
	}
	if f.Symbol != "" && f.Symbol != "all" {
		q.Set("symbol", f.Symbol)
	}
	if f.From != "" {
		q.Set("from", f.From)
	}
	if f.To != "" {
		q.Set("to", f.To)
	}
	if sel > 0 {
		q.Set("sel", strconv.Itoa(sel))
	}
	if len(q) == 0 {
		return "/journal"
	}
	return "/journal?" + q.Encode()
}

// DetailURL is the fragment route for one attempt detail panel, carrying the
// current filter so Close can restore the table state.
func DetailURL(f tickerdata.Filter, id int) string {
	return JournalURL(f, id)
}

// RangeURL switches the overview range, dropping nothing else.
func RangeURL(r tickerdata.Range) string {
	if r == tickerdata.RangeAll {
		return "/"
	}
	return "/?range=" + string(r)
}

// FilterCopy returns a copy of f with one field set — used by the outcome
// chips and tile links so each carries the rest of the filter state.
func FilterCopy(f tickerdata.Filter, outcome string) tickerdata.Filter {
	f.Outcome = outcome
	return f
}

// CooldownText renders the sample cooldown as mm:ss.
func CooldownText(seconds int) string {
	if seconds <= 0 {
		return "READY"
	}
	return fmt.Sprintf("%02d:%02d", seconds/60, seconds%60)
}
