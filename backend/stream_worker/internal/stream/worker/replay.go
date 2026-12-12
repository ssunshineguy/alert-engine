package worker

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/stream_worker/internal/stream"
	"alert-engine/backend/stream_worker/internal/stream/candle"
)

const maxDeferred = 4096

var errHistory = errors.New("stream history unavailable")

// Backlog keeps the pre-gap price and the first eligible tick of each indicator rule.
// The checkpoint's book stays frozen while independent price rules advance.
type Backlog struct {
	From    time.Time
	Price   decimal.Decimal
	RetryAt time.Time
	Starts  map[string]int
	Ticks   []Observation
}

// Observation stores a received price without duplicating the checkpoint's symbol.
type Observation struct {
	At    time.Time
	Price decimal.Decimal
}

func historyEnd(s *instrument, interval string, minute time.Time) time.Time {
	until := minute.Truncate(candle.Duration(interval))
	if open, ok := s.Book.Open[interval]; ok && open.Start.Before(until) {
		return open.Start
	}
	return until
}

func nextMinute(at time.Time) time.Time { return at.UTC().Truncate(time.Minute).Add(time.Minute) }

func (s *instrument) syncStarts() {
	b := *s.Pending

	starts := make(map[string]int)
	for id, r := range s.plan.rules {
		if len(r.Indicators()) == 0 {
			continue
		}
		start, ok := b.Starts[id]
		if !ok {
			start = len(b.Ticks)
		}
		starts[id] = start
	}
	b.Starts = starts

	s.Pending = &b
}

func (s *instrument) buffer(ticks []tick) error {
	b := *s.Pending
	if len(b.Ticks)+len(ticks) > maxDeferred {
		return errHistory
	}
	for _, t := range ticks {
		b.Ticks = append(b.Ticks, Observation{t.Timestamp, t.Price})
	}
	s.Pending = &b
	return nil
}

// resume publishes the replayed alerts and clears the backlog in one checkpoint.
// Price rules already ran at admission and must never run a second time.
func (w *Worker) resume(ctx context.Context, s *instrument, u *Update) error {
	b := s.Pending
	replay := *s
	replay.Pending = nil
	replay.Book = s.Book.Snapshot()
	replay.Matches = maps.Clone(s.Matches)
	replay.Timestamp, replay.Price = b.From, b.Price
	result := Update{Symbol: u.Symbol}
	activations := make(map[int]bool)
	for _, start := range b.Starts {
		activations[start] = true
	}
	for i, sample := range b.Ticks {
		t := tick{Tick: stream.Tick{Symbol: u.Symbol, Timestamp: sample.At, ReceivedAt: sample.At, Price: sample.Price}, pos: i}
		if err := w.prepare(ctx, &replay, &result, t.Tick, i == 0); err != nil {
			if !errors.Is(err, errHistory) {
				return err
			}
			return nil
		}
		if activations[i] {
			replay.reevaluate = true
		}
		if err := replay.evaluate(ctx, w, &result, []tick{t}, true, b); err != nil {
			return err
		}
		replay.Timestamp = t.Timestamp
	}
	replay.Timestamp, replay.Price = s.Timestamp, s.Price
	replay.reevaluate = true
	*s = replay
	u.Bars = result.Bars
	u.Alerts = result.Alerts
	return nil
}

// Only a full aligned window can replace the provider request.
func contiguous(local []candle.Bar, interval string, until time.Time, count int) ([]candle.Bar, bool) {
	if count <= 0 || len(local) < count {
		return nil, false
	}
	width := candle.Duration(interval)
	start := until.Add(-time.Duration(count) * width)
	var bars []candle.Bar
	for _, bar := range local {
		if bar.Interval != interval || bar.Start.Before(start) || !bar.Start.Before(until) {
			continue
		}
		if !bar.Start.Equal(start.Add(time.Duration(len(bars)) * width)) {
			return nil, false
		}
		// Price-only periods can leave a partial five-minute or hourly bar.
		if width > time.Minute && len(bar.Indicators) == 0 {
			if _, ok := contiguous(local, "1min", bar.Start.Add(width), int(width/time.Minute)); !ok {
				return nil, false
			}
		}
		bars = append(bars, bar)
	}
	return bars, len(bars) == count
}
