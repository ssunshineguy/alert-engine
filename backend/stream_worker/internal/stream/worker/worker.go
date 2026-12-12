// Package worker owns the ordered stream of ticks and rule changes for each symbol.
package worker

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/library/condition"
	"alert-engine/backend/stream_worker/internal/stream"
	"alert-engine/backend/stream_worker/internal/stream/candle"
)

type State struct {
	Timestamp time.Time
	Price     decimal.Decimal
	Matches   map[string]bool
	Book      candle.Book
}

type Rule struct {
	ID        string
	Symbols   []string
	Condition *condition.Condition
}

type Update struct {
	Symbol string
	State  State
	Bars   []candle.Bar
	Alerts []stream.Alert
	Prune  bool
}

type Store interface {
	Restore(context.Context, string) (State, error)
	Candles(context.Context, string) ([]candle.Bar, error)
	Save(context.Context, []Update) error
}

type History interface {
	Load(context.Context, string, string, time.Time, int) ([]candle.Bar, error)
}

type ruleset struct {
	rules      map[string]*condition.Condition
	index      condition.Index
	indicators []condition.Indicator
}

func compile(rules map[string]*condition.Condition) *ruleset {
	set := &ruleset{rules: rules}
	seen := make(map[string]bool)
	for id, rule := range rules {
		set.index.Add(id, rule)
		for _, ind := range rule.Indicators() {
			key := ind.Key()
			if !seen[key] {
				seen[key] = true
				set.indicators = append(set.indicators, ind)
			}
		}
	}
	return set
}

type instrument struct {
	State
	plan       *ruleset
	reset      map[string]bool
	reevaluate bool
	retryAt    time.Time
}

type tick struct {
	stream.Tick
	pos int
}

// apply forks a tentative state. Only the owner of the symbol may publish it.
func (s *instrument) apply(ctx context.Context, w *Worker, plan *ruleset, ticks []tick) (instrument, Update, error) {
	first := ticks[0]
	next := *s
	u := Update{Symbol: first.Symbol}
	if s.plan == nil {
		state, err := w.store.Restore(ctx, u.Symbol)
		if err != nil {
			return next, u, err
		}
		next.State = state
	}
	stamp := next.Timestamp
	for _, t := range ticks {
		if t.Timestamp.Before(stamp) {
			if !t.ReceivedAt.IsZero() && t.Timestamp.Truncate(time.Minute).Equal(stamp.Truncate(time.Minute)) {
				continue
			}
			return next, u, stream.OrderError{Index: t.pos}
		}
		stamp = t.Timestamp
	}
	next.Book = next.Book.Snapshot()
	changed := next.plan != plan
	if changed {
		next.plan = plan
		next.reevaluate = true
		next.Matches = maps.Clone(next.Matches)
		if next.Matches == nil {
			next.Matches = make(map[string]bool)
		}
		for id := range next.Matches {
			if plan.rules[id] == nil {
				delete(next.Matches, id)
			}
		}
	}
	if err := w.prepare(ctx, &next, &u, first.Tick, changed); err != nil {
		return next, u, err
	}
	u.Prune = next.Timestamp.IsZero() || !next.Timestamp.UTC().Truncate(24*time.Hour).Equal(stamp.UTC().Truncate(24*time.Hour))
	writable := changed
	for _, t := range ticks {
		if err := ctx.Err(); err != nil {
			return next, u, err
		}
		before := condition.Observation{Price: next.Price, Indicators: next.Book.Values()}
		closed := next.Book.Tick(t.Timestamp, t.Price)
		u.Bars = append(u.Bars, closed...)
		now := condition.Observation{Price: t.Price, Indicators: next.Book.Values()}
		candidates := make(map[string]bool)
		if next.reevaluate {
			for id := range plan.rules {
				candidates[id] = true
			}
			next.reevaluate = false
		} else {
			maps.Copy(candidates, next.reset)
			visit := func(id string) { candidates[id] = true }
			if len(closed) == 0 {
				plan.index.PriceCandidates(before.Price, now.Price, visit)
			} else {
				plan.index.Candidates(before, now, visit)
			}
		}
		next.reset = nil
		didClose := func(interval string) bool {
			for _, bar := range closed {
				if bar.Interval == interval {
					return true
				}
			}
			return false
		}
		for id := range candidates {
			rule := plan.rules[id]
			wasTrue, seen := next.Matches[id]
			var previous *condition.Observation
			if seen {
				previous = &before
			}
			match := rule.MatchStream(now, previous, didClose)
			if match && rule.NeedsPrevious() {
				if next.reset == nil {
					next.reset = make(map[string]bool)
				}
				next.reset[id] = true
			}
			if seen && match == wasTrue {
				continue
			}
			// A temporary gap in data is not evidence that a true indicator rule rearmed.
			if wasTrue && !match && !next.retryAt.IsZero() && !rule.NeedsPrevious() && len(rule.Indicators()) > 0 {
				continue
			}
			if !writable {
				next.Matches = maps.Clone(next.Matches)
				writable = true
			}
			next.Matches[id] = match
			if !match {
				continue
			}
			at := t.ReceivedAt
			if at.IsZero() {
				at = t.Timestamp
			}
			u.Alerts = append(u.Alerts, stream.Alert{RuleID: id, Symbol: t.Symbol, Price: t.Price, TriggeredAt: at, DetectedAt: w.now().UTC(), Indicators: values(rule, now)})
		}
		next.Price = t.Price
	}
	next.Timestamp = stamp
	u.State = next.State
	return next, u, nil
}

func values(rule *condition.Condition, obs condition.Observation) map[string]json.Number {
	indicators := rule.Indicators()
	if len(indicators) == 0 {
		return nil
	}
	counts := make(map[string]int)
	for _, i := range indicators {
		counts[i.Name]++
	}
	out := make(map[string]json.Number)
	for _, i := range indicators {
		key := i.Key()
		if v, ok := obs.Indicators[key]; ok {
			label := i.Name
			if counts[label] > 1 {
				label = key
			}
			out[label] = json.Number(v.String())
		}
	}
	return out
}

// prepare seeds new indicators before the first comparison. A restored open
// bar stays open until the next real tick so its crossing is still observable.
func (w *Worker) prepare(ctx context.Context, s *instrument, u *Update, first stream.Tick, changed bool) error {
	minute := first.Timestamp.UTC().Truncate(time.Minute)
	gap := len(s.plan.indicators) != 0 && !first.ReceivedAt.IsZero() && !s.Timestamp.IsZero() && minute.Sub(s.Timestamp.Truncate(time.Minute)) > time.Minute
	retry := !s.retryAt.IsZero() && !minute.Before(s.retryAt)
	if !changed && !gap && !retry {
		return nil
	}
	original := s.Book
	added := s.Book.Configure(s.plan.indicators)
	if !added && !gap {
		s.retryAt = time.Time{}
		return nil
	}
	var bars []candle.Bar
	if added && !s.Timestamp.IsZero() {
		if err := w.flush(ctx, nil); err != nil {
			return err
		}
		rows, err := w.store.Candles(ctx, u.Symbol)
		if err != nil {
			return err
		}
		bars = rows
	}
	var missing []candle.Bar
	if w.history != nil && !strings.HasPrefix(u.Symbol, "EVAL:") {
		history, gapBars, err := w.load(ctx, s, u.Symbol, minute, added, gap)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// Keep independent price rules active. A gap invalidates the rolling windows.
			s.Book = original
			if gap {
				s.Book.Configure(nil)
				s.reevaluate = true
			}
			if len(s.plan.indicators) > 0 {
				s.retryAt = minute.Add(time.Minute)
			}
			stream.Logger(ctx).Warn("Stream history unavailable")
			return nil
		}
		bars = warmHistory(bars, history)
		missing = gapBars
	}
	s.retryAt = time.Time{}
	u.Bars = append(u.Bars, s.Book.Seed(bars)...)
	for _, bar := range missing {
		// Rebuild all three intervals from the same real minute, without replaying price alerts.
		if bar.Start.Before(s.Timestamp.Truncate(time.Minute)) {
			continue
		}
		u.Bars = append(u.Bars, s.Book.Tick(bar.Start, bar.Open)...)
		s.Book.Tick(bar.Start, bar.High)
		s.Book.Tick(bar.Start, bar.Low)
		s.Book.Tick(bar.Start, bar.Close)
	}
	s.reevaluate = true
	return nil
}

// A price-only gap can leave partial local bars. Prefer provider closes for
// these, but preserve bars that already contributed recorded indicator values.
func warmHistory(local, remote []candle.Bar) []candle.Bar {
	if len(local) == 0 {
		return remote
	}
	if len(remote) == 0 {
		return local
	}
	type key struct {
		interval string
		start    time.Time
	}
	positions := make(map[key]int, len(local))
	for n, bar := range local {
		positions[key{bar.Interval, bar.Start.UTC()}] = n
	}
	merged := slices.Clone(local)
	for _, bar := range remote {
		n, found := positions[key{bar.Interval, bar.Start.UTC()}]
		if !found {
			merged = append(merged, bar)
		} else if len(merged[n].Indicators) == 0 {
			merged[n] = bar
		}
	}
	return merged
}

func (w *Worker) load(ctx context.Context, s *instrument, symbol string, minute time.Time, added, gap bool) ([]candle.Bar, []candle.Bar, error) {
	select {
	case w.warmers <- struct{}{}:
		defer func() { <-w.warmers }()
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	var bars, missing []candle.Bar
	if added {
		sizes := make(map[string]int)
		for _, ind := range s.plan.indicators {
			interval := ind.Params["interval"]
			// Recursive averages need more history than their minimum period.
			period, _ := strconv.Atoi(ind.Params["time_period"])
			if ind.Name == "macd" {
				slow, _ := strconv.Atoi(ind.Params["slow_period"])
				signal, _ := strconv.Atoi(ind.Params["signal_period"])
				period = slow + signal
			}
			sizes[interval] = min(5000, max(sizes[interval], 100, period*16))
		}
		// Include elapsed minutes of an in-progress five-minute or hourly
		// bucket. Its open and extremes may predate the first live tick.
		var partial int
		if s.Timestamp.IsZero() {
			for interval := range sizes {
				partial = max(partial, int(minute.Sub(minute.Truncate(candle.Duration(interval)))/time.Minute))
			}
			if partial > 0 {
				sizes["1min"] = max(sizes["1min"], partial)
			}
		}
		for interval, size := range sizes {
			until := minute.Truncate(candle.Duration(interval))
			if open, ok := s.Book.Open[interval]; ok && open.Start.Before(until) {
				until = open.Start
			}
			rows, err := w.history.Load(ctx, symbol, interval, until, size)
			if err != nil {
				return nil, nil, err
			}
			if interval == "1min" && partial > 0 {
				from := minute.Add(-time.Duration(partial) * time.Minute)
				split := len(rows)
				for split > 0 && !rows[split-1].Start.Before(from) {
					split--
				}
				missing, rows = rows[split:], rows[:split]
			}
			bars = append(bars, rows...)
		}
	}
	if gap {
		size := min(5000, int(minute.Sub(s.Timestamp.Truncate(time.Minute))/time.Minute))
		rows, err := w.history.Load(ctx, symbol, "1min", minute, size)
		if err != nil {
			return nil, nil, err
		}
		missing = rows
	}
	return bars, missing, nil
}
