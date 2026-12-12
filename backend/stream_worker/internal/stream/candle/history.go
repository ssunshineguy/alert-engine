package candle

import (
	"maps"
	"slices"
	"time"

	"github.com/shopspring/decimal"
)

// Seed consumes closed OHLC bars for each supplied interval, skipping observations already in each accumulator.
func (b *Book) Seed(history []Bar) []Bar {
	if len(history) == 0 {
		return nil
	}
	b.beginClose()
	bars := slices.Clone(history)
	slices.SortStableFunc(bars, func(a, c Bar) int { return a.Start.Compare(c.Start) })
	out := bars[:0]
	for _, bar := range bars {
		width := Duration(bar.Interval)
		if width == 0 || bar.Start.IsZero() {
			continue
		}
		bar.Start = bar.Start.UTC().Truncate(width)
		if open, ok := b.Open[bar.Interval]; ok && !open.Start.After(bar.Start) {
			delete(b.Open, bar.Interval)
		}
		bar.Indicators = maps.Clone(bar.Indicators)
		if b.advance(&bar) {
			out = append(out, bar)
		}
	}
	return out
}

// Replay rebuilds all accumulators from closed history, preserving newer open intervals.
func (b *Book) Replay(history []Bar) []Bar {
	if b.shared {
		b.Studies = maps.Clone(b.Studies)
		b.shared = false
	}
	b.Last = nil
	b.Current = nil
	for key, s := range b.Studies {
		b.Studies[key] = &study{Spec: s.Spec}
	}
	return b.Seed(history)
}

// Correct replaces a retained minute close without opening new bars or emitting tick events.
// Supply the closed history of all intervals to recompute subsequent values.
func (b *Book) Correct(at time.Time, price decimal.Decimal, history []Bar) []Bar {
	minute := at.UTC().Truncate(time.Minute)
	changed := false
	var next time.Time
	check := func(bar Bar) {
		if bar.Interval != "1min" {
			return
		}
		if bar.Start.Equal(minute) {
			changed = !bar.Close.Equal(price)
		}
		if bar.Start.After(minute) && (next.IsZero() || bar.Start.Before(next)) {
			next = bar.Start
		}
	}
	check(b.Open["1min"])
	for _, bar := range history {
		check(bar)
	}
	if !changed {
		return nil
	}
	update := func(bar *Bar) bool {
		width := Duration(bar.Interval)
		if width == 0 || !bar.Start.Equal(minute.Truncate(width)) {
			return false
		}
		last := bar.Close
		bar.update(price)
		if !next.IsZero() && next.Before(bar.Start.Add(width)) {
			bar.Close = last
		}
		return true
	}
	for interval, bar := range b.Open {
		update(&bar)
		b.Open[interval] = bar
	}
	// Replaying a truncated archive for an unaffected interval would change its EMA.
	reset := map[string]bool{}
	var out []Bar
	bars := slices.Clone(history)
	for i := range bars {
		last := bars[i].Close
		if update(&bars[i]) {
			if last.Equal(bars[i].Close) {
				out = append(out, bars[i])
			} else {
				reset[bars[i].Interval] = true
			}
		}
	}
	if len(reset) == 0 {
		return out
	}
	bars = slices.DeleteFunc(bars, func(bar Bar) bool { return !reset[bar.Interval] })
	first := make(map[string]time.Time)
	for _, bar := range bars {
		if before, ok := first[bar.Interval]; !ok || bar.Start.Before(before) {
			first[bar.Interval] = bar.Start
		}
	}
	b.detach()
	b.Current = maps.Clone(b.Current)
	for interval := range reset {
		delete(b.Last, interval)
	}
	for key, s := range b.Studies {
		if start, ok := first[s.Spec.Params["interval"]]; ok {
			s.rewind(start)
			delete(b.Current, key)
		}
	}
	for _, bar := range b.Seed(bars) {
		if !bar.Start.Before(minute.Truncate(Duration(bar.Interval))) {
			out = append(out, bar)
		}
	}
	return out
}
