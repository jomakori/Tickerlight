package decider

// Supervise checks held positions against their journaled exit plans and
// sells at market when a stop or target is hit. Read-only w.r.t. arm
// state: it never arms, never raises a cap, never touches /data/arm.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"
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
	Time    string  `json:"ts"`
	Symbol  string  `json:"symbol"`
	Kind    string  `json:"kind"` // "stop" or "target"
	Qty     float64 `json:"qty"`
	Last    float64 `json:"last"`
	OrderID string  `json:"order_id,omitempty"`
}

// Supervise runs before the arm/kill reads in Tick. A disarmed or killed
// engine returns no events and touches nothing.
func (d *Decider) Supervise(ctx context.Context) []ExitEvent {
	arm, err := d.Engine.ArmState(ctx)
	if err != nil || !arm.Armed {
		return nil
	}
	kill, err := d.Engine.KillState(ctx)
	if err != nil || kill.Killed {
		return nil
	}

	plans, err := LoadHeldPlans(d.Cfg.JournalPath)
	if err != nil || len(plans) == 0 {
		return nil
	}
	positions, err := d.Engine.Positions(ctx)
	if err != nil {
		return nil
	}

	var events []ExitEvent
	for _, pos := range positions {
		plan, ok := plans[pos.Symbol]
		if !ok {
			continue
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

		result, err := d.Engine.PlaceOrder(ctx, PlaceOrderRequest{
			Symbol:    pos.Symbol,
			Side:      "sell",
			Qty:       pos.Qty,
			OrderType: "market",
			Price:     quote.Last,
		})
		if err != nil {
			continue
		}

		ev := ExitEvent{
			Time:    d.now().UTC().Format(time.RFC3339),
			Symbol:  pos.Symbol,
			Kind:    kind,
			Qty:     pos.Qty,
			Last:    quote.Last,
			OrderID: result.BrokerOrderID,
		}
		d.journalExitEvent(ev)
		events = append(events, ev)
	}
	return events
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

// LoadHeldPlans scans the decisions journal at path and returns, per
// symbol, the latest entry's exit plan and qty where jev.choice == "buy"
// and order.placed == true. Malformed lines are skipped, not fatal.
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
		if e.Symbol == "" || e.Jev == nil || e.Jev.Choice != "buy" {
			continue
		}
		if e.Order == nil || !e.Order.Placed {
			continue
		}
		if e.ExitPlan == nil {
			continue
		}
		out[e.Symbol] = HeldPlan{
			Symbol: e.Symbol,
			Qty:    e.Order.Qty,
			Stop:   e.ExitPlan.Stop,
			Target: e.ExitPlan.Target,
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
