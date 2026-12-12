// Package candle builds UTC bars and advances indicators only on completed intervals.
package candle

import (
	"maps"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/app/stream/condition"
)

var intervals = [...]string{"1min", "5min", "1h"}

// Duration returns the UTC bucket width or zero for an unsupported interval.
func Duration(interval string) time.Duration {
	switch interval {
	case "1min":
		return time.Minute
	case "5min":
		return 5 * time.Minute
	case "1h":
		return time.Hour
	}
	return 0
}

// Bar identifies an interval by its inclusive UTC start and carries only its own indicator values.
type Bar struct {
	Start      time.Time                  `json:"start"`
	Interval   string                     `json:"interval"`
	Open       decimal.Decimal            `json:"open"`
	High       decimal.Decimal            `json:"high"`
	Low        decimal.Decimal            `json:"low"`
	Close      decimal.Decimal            `json:"close"`
	Indicators map[string]decimal.Decimal `json:"indicators,omitempty"`
}

func (bar *Bar) update(price decimal.Decimal) {
	bar.High = decimal.Max(bar.High, price)
	bar.Low = decimal.Min(bar.Low, price)
	bar.Close = price
}

// Book is a JSON checkpoint for one symbol, independent of its archived closed bars.
type Book struct {
	shared  bool
	Open    map[string]Bar             `json:"open,omitempty"`
	Last    map[string]time.Time       `json:"last,omitempty"`
	Studies map[string]*study          `json:"studies,omitempty"`
	Current map[string]decimal.Decimal `json:"current,omitempty"`
}

// Snapshot forks a working copy while the committed book stays read-only.
func (b Book) Snapshot() Book {
	b.Open = maps.Clone(b.Open)
	b.shared = true
	return b
}

func (b *Book) detach() {
	if !b.shared {
		return
	}
	b.shared = false
	b.Last = maps.Clone(b.Last)
	b.Studies = maps.Clone(b.Studies)
	for key, s := range b.Studies {
		copy := *s
		copy.accumulator = s.clone()
		b.Studies[key] = &copy
	}
}

// Clone makes both books independently writable, including their rolling windows.
func (b Book) Clone() Book {
	b = b.Snapshot()
	b.detach()
	b.Current = maps.Clone(b.Current)
	return b
}

// Configure retains unchanged accumulators and reports whether new ones need historical bars.
func (b *Book) Configure(indicators []condition.Indicator) bool {
	studies := make(map[string]*study, len(indicators))
	current := make(map[string]decimal.Decimal, len(indicators))
	added := false
	for _, ind := range indicators {
		key := ind.Key()
		s := b.Studies[key]
		if s == nil {
			s = &study{Spec: ind}
			added = true
		}
		studies[key] = s
		if v, ok := b.Current[key]; ok {
			current[key] = v
		}
	}
	b.Current, b.Studies = current, studies
	return added
}

// Values returns a read-only snapshot that remains valid across subsequent ticks.
func (b Book) Values() map[string]decimal.Decimal { return b.Current }

func (b *Book) beginClose() {
	b.detach()
	if b.Last == nil {
		b.Last = make(map[string]time.Time)
	}
	b.Current = maps.Clone(b.Current)
	if b.Current == nil && len(b.Studies) > 0 {
		b.Current = make(map[string]decimal.Decimal)
	}
}

// Tick closes nonempty bars in increasing interval order and opens the next bars with this price.
func (b *Book) Tick(at time.Time, price decimal.Decimal) []Bar {
	at = at.UTC()
	minute := at.Truncate(time.Minute)
	if minute.Before(b.Open["1min"].Start) || !minute.After(b.Last["1min"]) {
		return nil
	}
	if b.Open == nil {
		b.Open = make(map[string]Bar)
	}
	var closed []Bar
	for _, interval := range intervals {
		start := at.Truncate(Duration(interval))
		bar, ok := b.Open[interval]
		if !start.After(b.Last[interval]) || start.Before(bar.Start) {
			continue
		}
		if ok && start.Equal(bar.Start) {
			bar.update(price)
		} else {
			if ok {
				if len(closed) == 0 {
					b.beginClose()
				}
				b.advance(&bar)
				closed = append(closed, bar)
			}
			bar = Bar{Start: start, Interval: interval, Open: price, High: price, Low: price, Close: price}
		}
		b.Open[interval] = bar
	}
	return closed
}

func (b *Book) advance(bar *Bar) bool {
	changed := bar.Start.After(b.Last[bar.Interval])
	if changed {
		b.Last[bar.Interval] = bar.Start
	}
	for key, s := range b.Studies {
		if s.Spec.Params["interval"] != bar.Interval || !bar.Start.After(s.Last) {
			continue
		}
		changed = true
		value, ready := s.observe(*bar)
		if !ready {
			delete(b.Current, key)
			delete(bar.Indicators, key)
			continue
		}
		if bar.Indicators == nil {
			bar.Indicators = make(map[string]decimal.Decimal)
		}
		bar.Indicators[key] = value
		b.Current[key] = value
	}
	return changed
}
