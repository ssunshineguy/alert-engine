package condition

import (
	"github.com/shopspring/decimal"
	"github.com/tidwall/btree"
)

// Index selects rules for one symbol. Build it before sharing it with readers.
type Index struct {
	series map[string]*seriesIndex
}

type seriesIndex struct {
	levels  *btree.BTreeG[level]
	dynamic []string
}

type level struct {
	value decimal.Decimal
	*dependents
}

type dependents struct {
	above, below []string
	rise, fall   []string
}

func (x *Index) seriesFor(key string) *seriesIndex {
	if x.series == nil {
		x.series = make(map[string]*seriesIndex)
	}
	s := x.series[key]
	if s == nil {
		s = &seriesIndex{levels: btree.NewBTreeG(func(a, b level) bool {
			return a.value.LessThan(b.value)
		})}
		x.series[key] = s
	}
	return s
}

// Add registers every comparison in a rule, including nested groups.
func (x *Index) Add(id string, c *Condition) {
	if len(c.children) > 0 {
		for _, child := range c.children {
			x.Add(id, child)
		}
		return
	}
	if c.left.constant == nil && c.right.constant == nil {
		s := x.seriesFor(c.left.key)
		s.dynamic = append(s.dynamic, id)
		if c.right.key != c.left.key {
			s = x.seriesFor(c.right.key)
			s.dynamic = append(s.dynamic, id)
		}
		return
	}
	left, right, op := c.left, c.right, c.op
	if left.constant != nil {
		if right.constant != nil {
			return
		}
		left, right = right, left
		op = reversed(op)
	}
	tree := x.seriesFor(left.key).levels
	pivot := level{value: *right.constant}
	at, found := tree.Get(pivot)
	if !found {
		at = pivot
		at.dependents = new(dependents)
		tree.Set(at)
	}
	switch op {
	case "gt", "lte":
		at.above = append(at.above, id)
	case "lt", "gte":
		at.below = append(at.below, id)
	case "crosses_above":
		at.rise = append(at.rise, id)
	case "crosses_below":
		at.fall = append(at.fall, id)
	}
}

func reversed(op string) string {
	switch op {
	case "gt":
		return "lt"
	case "gte":
		return "lte"
	case "lt":
		return "gt"
	case "lte":
		return "gte"
	case "crosses_above":
		return "crosses_below"
	default:
		return "crosses_above"
	}
}

// PriceCandidates skips all indicator series between candle closes.
func (x *Index) PriceCandidates(before, now decimal.Decimal, visit func(string)) {
	if price := x.series[""]; price != nil && !before.Equal(now) {
		each(price.dynamic, visit)
		price.moved(before, now, visit)
	}
}

// Candidates may visit an ID more than once. Callers also evaluate new rules
// and previously matched crossings to reset them on the next tick.
func (x *Index) Candidates(before, now Observation, visit func(string)) {
	for key, series := range x.series {
		source := operand{key: key}
		prev, had := source.resolve(before)
		curr, has := source.resolve(now)
		if had == has && (!had || prev.Equal(curr)) {
			continue
		}
		each(series.dynamic, visit)
		if !had || !has {
			series.levels.Scan(func(at level) bool {
				each(at.above, visit)
				each(at.below, visit)
				each(at.rise, visit)
				each(at.fall, visit)
				return true
			})
			continue
		}
		series.moved(prev, curr, visit)
	}
}

func (s *seriesIndex) moved(before, now decimal.Decimal, visit func(string)) {
	lo, hi := before, now
	rising := lo.LessThan(hi)
	if !rising {
		lo, hi = hi, lo
	}
	s.levels.Ascend(level{value: lo}, func(at level) bool {
		upper := at.value.Cmp(hi)
		if upper > 0 {
			return false
		}
		// x > k changes on [lo, hi), whereas x < k changes on (lo, hi].
		if upper < 0 {
			each(at.above, visit)
			if rising {
				each(at.rise, visit)
			}
		}
		if at.value.GreaterThan(lo) {
			each(at.below, visit)
			if !rising {
				each(at.fall, visit)
			}
		}
		return upper < 0
	})
}

func each(ids []string, visit func(string)) {
	for _, id := range ids {
		visit(id)
	}
}
