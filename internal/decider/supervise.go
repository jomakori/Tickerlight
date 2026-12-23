package decider

// Supervise checks held positions against their journaled exit plans and
// sells at market when a stop or target is hit. It adopts an unmanaged
// position (one the journal never saw the decider buy) with an ATR exit
// plan. Sells are always allowed: supervision reads no arm or kill state
// and never arms, raises a cap, or touches /data/arm.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jomakori/tickerlight/internal/exits"
)

// HeldPlan is one currently-held position's exit plan, as recovered from
// the decisions journal.
type HeldPlan struct {
	Symbol string
	Qty    float64
	Stop   float64
	Target float64
}

// ExitEvent is one stop/target exit the supervisor fired.
type ExitEvent struct {
	Time          string  `json:"ts"`
	Symbol        string  `json:"symbol"`
	Kind          string  `json:"kind"` // "stop" or "target"
	Qty           float64 `json:"qty"`
	Last          float64 `json:"last"`
	OrderID       string  `json:"order_id,omitempty"`
	ClientOrderID string  `json:"client_order_id,omitempty"`
}

// Supervise runs before the arm/kill guards in Tick. It never consults arm
// or kill state: sells are always allowed, so a disarmed or killed engine
// still gets its stop/target exits. A position the journal has no plan for
// is adopted with ATR(14), stop entry - 2*ATR, target entry + 3*ATR.
func (d *Decider) Supervise(ctx context.Context) []ExitEvent {
	plans, err := LoadHeldPlans(d.Cfg.JournalPath)
	if err != nil {
		return nil
	}
	positions, err := d.Engine.Positions(ctx)
	if err != nil {
		return nil
	}
	exited, err := loadExitClientOrderIDs(d.Cfg.JournalPath)
	if err != nil {
		// Without the dedupe index a restart could sell the same exit
		// twice; fail closed instead.
		return nil
	}

	var events []ExitEvent
	for _, pos := range positions {
		if pos.Symbol == "" || pos.Qty <= 0 {
			continue
		}
		plan, ok := plans[pos.Symbol]
		if !ok {
			adopted, ok := d.adoptPosition(ctx, pos)
			if !ok {
				continue
			}
			plan = adopted
			plans[pos.Symbol] = plan
		}
		quote, err := d.Engine.Quote(ctx, pos.Symbol)
		if err != nil {
			continue
		}

		var kind string
		switch {
		case quote.Last <= plan.Stop:
			kind = "stop"
		case quote.Last >= plan.Target:
			kind = "target"
		default:
			continue
		}

		clientOrderID := exitClientOrderID(pos.Symbol, kind, plan, pos.Qty)
		if _, seen := exited[clientOrderID]; seen {
			continue
		}
		result, err := d.Engine.PlaceOrder(ctx, PlaceOrderRequest{
			Symbol:        pos.Symbol,
			Side:          "sell",
			Qty:           pos.Qty,
			OrderType:     "market",
			Price:         quote.Last,
			ClientOrderID: clientOrderID,
		})
		if err != nil {
			continue
		}
		if !result.Executed && result.Outcome != "" {
			// The engine explicitly refused the sell. Do not journal an
			// exit that never happened; the same deterministic id retries
			// on the next scan.
			continue
		}

		ev := ExitEvent{
			Time:          d.now().UTC().Format(time.RFC3339),
			Symbol:        pos.Symbol,
			Kind:          kind,
			Qty:           pos.Qty,
			Last:          quote.Last,
			OrderID:       result.BrokerOrderID,
			ClientOrderID: clientOrderID,
		}
		d.journalExitEvent(ev)
		exited[clientOrderID] = struct{}{}
		events = append(events, ev)
	}
	return events
}

// adoptPosition derives an ATR exit plan for an unmanaged position and
// appends it to the decisions journal as an adoption entry. An existing
// plan is never touched because callers only invoke this when the journal
// has no plan for the symbol.
func (d *Decider) adoptPosition(ctx context.Context, pos Position) (HeldPlan, bool) {
	if pos.Symbol == "" || pos.Qty <= 0 || pos.AvgEntryPrice <= 0 {
		return HeldPlan{}, false
	}
	bars, err := d.bars(ctx, pos.Symbol)
	if err != nil {
		return HeldPlan{}, false
	}
	plan, err := exits.PlanFor(bars, pos.AvgEntryPrice, adoptionExitParams)
	if err != nil {
		return HeldPlan{}, false
	}
	entry := Entry{
		Time:   d.now().UTC().Format(time.RFC3339),
		Symbol: pos.Symbol,
		Order:  &OrderRecord{Qty: pos.Qty, Status: "adopted"},
		ExitPlan: &ExitPlanRecord{
			Stop:       plan.Stop,
			Target:     plan.Target,
			ATR:        plan.ATR,
			PlanSource: PlanSourceATRAdoption,
		},
	}
	if err := AppendEntry(d.Cfg.JournalPath, entry); err != nil {
		fmt.Fprintf(os.Stderr, "decider: adopt plan %s: %v\n", pos.Symbol, err)
	}
	return HeldPlan{Symbol: pos.Symbol, Qty: pos.Qty, Stop: plan.Stop, Target: plan.Target}, true
}

// exitClientOrderID builds the stable per-exit idempotency key. The same
// symbol, plan levels, kind, and quantity always produce the same id, so
// a process restart or a re-scan cannot duplicate the sell.
func exitClientOrderID(symbol, kind string, plan HeldPlan, qty float64) string {
	at := func(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
	key := strings.Join([]string{symbol, kind, at(plan.Stop), at(plan.Target), at(qty)}, "|")
	sum := sha256.Sum256([]byte(key))
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		default:
			return '-'
		}
	}, symbol)
	return fmt.Sprintf("tl-exit-%s-%s-%s", safe, kind, hex.EncodeToString(sum[:8]))
}

// journalExitEvent appends one exit event line to the decisions journal.
func (d *Decider) journalExitEvent(ev ExitEvent) {
	path := d.Cfg.JournalPath
	if path == "" {
		return
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		fmt.Fprintf(os.Stderr, "decider: journal exit event %s: %v\n", path, err)
		return
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		fmt.Fprintf(os.Stderr, "decider: journal exit event %s: %v\n", path, err)
	}
}

// loadExitClientOrderIDs scans the journal for already-emitted exit client
// order ids so a repeat scan or restart does not place the same sell again.
// Malformed lines and non-exit entries are skipped.
func loadExitClientOrderIDs(path string) (map[string]struct{}, error) {
	out := make(map[string]struct{})
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev ExitEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		if ev.ClientOrderID != "" {
			out[ev.ClientOrderID] = struct{}{}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// LoadHeldPlans scans the decisions journal at path and returns, per
// symbol, the latest exit plan where either a judge buy was placed or an
// unmanaged position was adopted. Malformed lines are skipped, not fatal.
func LoadHeldPlans(path string) (map[string]HeldPlan, error) {
	out := make(map[string]HeldPlan)
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			continue
		}
		if e.Symbol == "" || e.ExitPlan == nil {
			continue
		}
		adopted := e.ExitPlan.PlanSource == PlanSourceATRAdoption
		if !adopted {
			if e.Jev == nil || e.Jev.Choice != "buy" {
				continue
			}
			if e.Order == nil || !e.Order.Placed {
				continue
			}
		}
		qty := 0.0
		if e.Order != nil {
			qty = e.Order.Qty
		}
		out[e.Symbol] = HeldPlan{
			Symbol: e.Symbol,
			Qty:    qty,
			Stop:   e.ExitPlan.Stop,
			Target: e.ExitPlan.Target,
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
