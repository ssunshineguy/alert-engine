// Package worker evaluates live and synthetic ticks against the same locked symbol state.
package worker

import (
	"context"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/app/stream"
	"alert-engine/backend/app/stream/condition"
)

// State records the previous result even when false, distinguishing a new rule from a rearmed one.
type State struct {
	Timestamp time.Time
	Price     decimal.Decimal
	Matches   map[string]bool
}

// Rule is compiled once per batch and shared across its symbols.
type Rule struct {
	ID        string
	Condition *condition.Condition
}

// Batch holds transaction-local snapshots for just the requested symbols.
type Batch struct {
	States map[string]*State
	Rules  map[string][]Rule
}

// Store commits mutated states and emitted alerts together, discarding both on error.
type Store interface {
	Apply(ctx context.Context, first map[string]stream.Tick, run func(Batch, func([]stream.Alert) error) error) error
}

// Worker uses the same transaction boundary for one live tick and an entire eval request.
type Worker struct {
	Store
	Now func() time.Time
}

// Process validates event order before the first firing, including committed timestamps.
func (w Worker) Process(ctx context.Context, ticks []stream.Tick) error {
	if len(ticks) == 0 {
		return nil
	}
	first := make(map[string]stream.Tick)
	for _, t := range ticks {
		if strings.TrimSpace(t.Symbol) == "" || strings.ContainsRune(t.Symbol, 0) || len(t.Symbol) > 1024 || t.Price.Exponent() < -16383 || t.Price.Exponent() > 131071 {
			return stream.ErrInvalid
		}
		if !t.ReceivedAt.IsZero() && t.Timestamp.Before(t.ReceivedAt.Truncate(time.Minute)) {
			return stream.ErrCorrection
		}
		if _, ok := first[t.Symbol]; !ok {
			first[t.Symbol] = t
		}
	}
	return w.Apply(ctx, first, func(b Batch, save func([]stream.Alert) error) error {
		for i, t := range ticks {
			state := b.States[t.Symbol]
			if t.Timestamp.Before(state.Timestamp) {
				// A live quote can follow a more precise eval timestamp in the same minute.
				if !t.ReceivedAt.IsZero() && t.Timestamp.Truncate(time.Minute).Equal(state.Timestamp.Truncate(time.Minute)) {
					continue
				}
				return stream.OrderError{Index: i}
			}
			state.Timestamp = t.Timestamp
		}
		return w.evaluate(ctx, b, ticks, save)
	})
}

func (w Worker) evaluate(ctx context.Context, b Batch, ticks []stream.Tick, save func([]stream.Alert) error) error {
	const limit = 512
	var alerts []stream.Alert
	for _, t := range ticks {
		if err := ctx.Err(); err != nil {
			return err
		}
		state := b.States[t.Symbol]
		triggeredAt := t.ReceivedAt
		if triggeredAt.IsZero() {
			triggeredAt = t.Timestamp
		}
		rules := b.Rules[t.Symbol]
		next := make(map[string]bool, len(rules))
		for _, rule := range rules {
			wasTrue, seen := state.Matches[rule.ID]
			var previous *decimal.Decimal
			if seen {
				previous = &state.Price
			}
			match := rule.Condition.Match(t.Price, previous)
			next[rule.ID] = match
			if match && !wasTrue {
				alerts = append(alerts, stream.Alert{RuleID: rule.ID, Symbol: t.Symbol, Price: t.Price, TriggeredAt: triggeredAt, DetectedAt: w.Now().UTC()})
				if len(alerts) == limit {
					if err := save(alerts); err != nil {
						return err
					}
					alerts = alerts[:0]
				}
			}
		}
		state.Price = t.Price
		state.Matches = next
	}
	if len(alerts) > 0 {
		return save(alerts)
	}
	return nil
}
