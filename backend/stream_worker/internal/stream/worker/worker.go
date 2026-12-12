// Package worker owns the ordered stream of ticks and rule changes for each symbol.
package worker

import (
	"context"
	"encoding/json"
	"errors"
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
	Pending   *Backlog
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
	Candles(context.Context, string, time.Time) ([]candle.Bar, error)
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
}

type tick struct {
	stream.Tick
	pos int
}

func (s *instrument) usePlan(plan *ruleset) bool {
	changed := s.plan != plan
	if changed {
		s.plan = plan
		if s.Pending != nil {
			s.syncStarts()
		}
		s.reevaluate = true
		s.Matches = maps.Clone(s.Matches)
		if s.Matches == nil {
			s.Matches = make(map[string]bool)
		}
		for id := range s.Matches {
			if plan.rules[id] == nil {
				delete(s.Matches, id)
			}
		}
	}
	return changed
}

// apply forks a tentative state. Only the owner of the symbol may publish it.
func (s *instrument) apply(ctx context.Context, w *Worker, plan *ruleset, ticks []tick) (instrument, Update, error) {
	first := ticks[0]
	next := *s
	u := Update{Symbol: first.Symbol}
	if s.plan == nil && s.Timestamp.IsZero() {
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
	changed := next.usePlan(plan)
	u.Prune = next.Timestamp.IsZero() || !next.Timestamp.UTC().Truncate(24*time.Hour).Equal(stamp.UTC().Truncate(24*time.Hour))
	if next.Pending != nil && (changed || !first.Timestamp.Before(next.Pending.RetryAt) || len(next.Pending.Ticks)+len(ticks) > maxDeferred) {
		if err := w.resume(ctx, &next, &u); err != nil {
			return next, u, err
		}
		if next.Pending != nil {
			retry := *next.Pending
			retry.RetryAt = nextMinute(first.Timestamp)
			next.Pending = &retry
		}
	}
	if next.Pending == nil {
		if err := w.prepare(ctx, &next, &u, first.Tick, changed); err != nil {
			if !errors.Is(err, errHistory) {
				return next, u, err
			}
			next.Pending = &Backlog{From: next.Timestamp, Price: next.Price, RetryAt: nextMinute(first.Timestamp)}
			next.syncStarts()
			stream.Logger(ctx).Warn("Deferring indicator checks until history recovers")
		}
	}
	if next.Pending != nil {
		if first.ReceivedAt.IsZero() {
			return next, u, errHistory
		}
		if err := next.buffer(ticks); err != nil {
			return next, u, err
		}
	}
	if err := next.evaluate(ctx, w, &u, ticks, changed, nil); err != nil {
		return next, u, err
	}
	next.Timestamp = stamp
	u.State = next.State
	return next, u, nil
}

func (next *instrument) evaluate(ctx context.Context, w *Worker, u *Update, ticks []tick, writable bool, replay *Backlog) error {
	for _, t := range ticks {
		if err := ctx.Err(); err != nil {
			return err
		}
		before := condition.Observation{Price: next.Price, Indicators: next.Book.Values()}
		var closed []candle.Bar
		if next.Pending == nil {
			closed = next.Book.Tick(t.Timestamp, t.Price)
		}
		u.Bars = append(u.Bars, closed...)
		now := condition.Observation{Price: t.Price, Indicators: next.Book.Values()}
		candidates := make(map[string]bool)
		if next.reevaluate {
			for id := range next.plan.rules {
				candidates[id] = true
			}
			next.reevaluate = false
		} else {
			maps.Copy(candidates, next.reset)
			visit := func(id string) { candidates[id] = true }
			if len(closed) == 0 {
				next.plan.index.PriceCandidates(before.Price, now.Price, visit)
			} else {
				next.plan.index.Candidates(before, now, visit)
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
			rule := next.plan.rules[id]
			if rule == nil || (next.Pending != nil && len(rule.Indicators()) > 0) {
				continue
			}
			if replay != nil {
				start, ok := replay.Starts[id]
				if !ok || t.pos < start {
					continue
				}
			}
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
			if !writable {
				next.Matches = maps.Clone(next.Matches)
				writable = true
			}
			next.Matches[id] = match
			if !match {
				continue
			}
			u.Alerts = append(u.Alerts, stream.Alert{RuleID: id, Symbol: t.Symbol, Price: t.Price, TriggeredAt: t.Timestamp, DetectedAt: w.now().UTC(), Indicators: values(rule, now)})
		}
		next.Price = t.Price
	}
	return nil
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
	if !changed && !gap {
		return nil
	}
	original := s.Book
	added := s.Book.Configure(s.plan.indicators)
	if !added && !gap {
		return nil
	}
	var local []candle.Bar
	live := w.history != nil && !strings.HasPrefix(u.Symbol, "EVAL:")
	if live || !s.Timestamp.IsZero() {
		if err := w.flush(ctx, nil); err != nil {
			return err
		}
		var since time.Time
		if !added {
			since = s.Timestamp.UTC().Truncate(time.Minute)
		}
		rows, err := w.store.Candles(ctx, u.Symbol, since)
		if err != nil {
			return err
		}
		local = rows
	}
	var bars []candle.Bar
	if added {
		for _, b := range local {
			if b.Start.Before(historyEnd(s, b.Interval, minute)) {
				bars = append(bars, b)
			}
		}
	}
	var missing []candle.Bar
	if live {
		history, gapBars, err := w.load(ctx, s, u.Symbol, minute, added, gap, local)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.Book = original
			return errors.Join(errHistory, err)
		}
		if len(gapBars) > 0 && s.Timestamp.IsZero() {
			bars = slices.DeleteFunc(bars, func(b candle.Bar) bool { return b.Interval == "1min" && !b.Start.Before(gapBars[0].Start) })
		}
		bars = warmHistory(bars, history)
		missing = gapBars
	}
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

func (w *Worker) load(ctx context.Context, s *instrument, symbol string, minute time.Time, added, gap bool, local []candle.Bar) ([]candle.Bar, []candle.Bar, error) {
	select {
	case w.warmers <- struct{}{}:
		defer func() { <-w.warmers }()
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	var bars, missing []candle.Bar
	if added {
		sizes := make(map[string]int)
		needed := make(map[string]int)
		for _, ind := range s.plan.indicators {
			interval := ind.Params["interval"]
			// Recursive averages need more history than their minimum period.
			period, _ := strconv.Atoi(ind.Params["time_period"])
			if ind.Name == "macd" {
				slow, _ := strconv.Atoi(ind.Params["slow_period"])
				signal, _ := strconv.Atoi(ind.Params["signal_period"])
				period = slow + signal
			}
			window := min(5000, max(100, period*16))
			sizes[interval] = max(sizes[interval], window)
			switch ind.Name {
			case "sma", "bbands":
				window = period
			case "roc":
				window = period + 1
			}
			needed[interval] = max(needed[interval], window)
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
				needed["1min"] += partial
			}
		}
		for interval, size := range sizes {
			until := historyEnd(s, interval, minute)
			rows, ok := contiguous(local, interval, until, needed[interval])
			if !ok {
				var err error
				rows, err = w.history.Load(ctx, symbol, interval, until, size)
				if err != nil {
					return nil, nil, err
				}
			} else if interval != "1min" || partial == 0 {
				continue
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
		if rows, ok := contiguous(local, "1min", minute, size-1); ok {
			return bars, rows, nil
		}
		rows, err := w.history.Load(ctx, symbol, "1min", minute, size)
		if err != nil {
			return nil, nil, err
		}
		missing = rows
	}
	return bars, missing, nil
}
