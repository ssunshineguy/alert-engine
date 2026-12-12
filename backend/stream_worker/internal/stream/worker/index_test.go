package worker

import (
	"maps"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/library/condition"
	"alert-engine/backend/stream_worker/internal/stream"
	"alert-engine/backend/stream_worker/internal/stream/candle"
)

func indexRule(t *testing.T, raw string) *condition.Condition {
	t.Helper()
	c, err := condition.Compile([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestInstrumentIndexRefreshAndReset(t *testing.T) {
	at := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)
	w := &Worker{now: func() time.Time { return at }}
	s := instrument{plan: compile(nil)}
	cross := indexRule(t, `{"left":{"price":{}},"op":"crosses_above","right":{"value":10}}`)
	above := indexRule(t, `{"left":{"price":{}},"op":"gt","right":{"value":10}}`)
	plan := compile(map[string]*condition.Condition{"cross": cross, "above": above})
	check := func(price int64, want ...string) {
		t.Helper()
		at = at.Add(time.Second)
		prev := maps.Clone(s.Matches)
		next, u, err := s.apply(t.Context(), w, plan, []tick{{Tick: stream.Tick{Symbol: "EVAL:A", Timestamp: at, Price: decimal.NewFromInt(price)}}})
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(prev, s.Matches) {
			t.Fatal("tentative result mutated committed matches")
		}
		var got []string
		for _, a := range u.Alerts {
			got = append(got, a.RuleID)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) || !maps.Equal(next.Matches, u.State.Matches) {
			t.Fatalf("price %d: alerts %v, want %v, matches %v", price, got, want, next.Matches)
		}
		s = next
	}
	check(10)
	check(11, "above", "cross")
	check(11)
	if s.Matches["cross"] || !s.Matches["above"] {
		t.Fatal("flat tick must reset only the crossing")
	}
	plan = compile(map[string]*condition.Condition{"cross": cross, "above": above, "new": above})
	check(11, "new")
	check(10)
	plan = compile(map[string]*condition.Condition{"cross": cross, "new": above, "new-cross": cross})
	check(11, "cross", "new")
	if _, ok := s.Matches["above"]; ok || s.Matches["new-cross"] {
		t.Fatal("stale rule or a new crossing with no prior observation")
	}
	check(10)
	check(11, "cross", "new", "new-cross")
}

func TestInstrumentIndexMatchesFullScan(t *testing.T) {
	const price = `{"price":{}}`
	const minute = `{"indicator":{"name":"sma","interval":"1min","time_period":2}}`
	const five = `{"indicator":{"name":"sma","interval":"5min","time_period":2}}`
	compare := func(left, op, right string) string {
		return `{"left":` + left + `,"op":"` + op + `","right":` + right + `}`
	}
	rules := map[string]*condition.Condition{
		"price-led":  indexRule(t, compare(price, "crosses_above", minute)),
		"bar-led":    indexRule(t, compare(minute, "crosses_below", price)),
		"two-series": indexRule(t, compare(minute, "gt", five)),
		"group":      indexRule(t, `{"any":[`+compare(minute, "gt", `{"value":10}`)+`,{"all":[`+compare(price, "lte", minute)+","+compare(price, "gt", `{"value":9}`)+`]}]}`),
	}
	for i := range 160 {
		key := strconv.Itoa(i)
		rules[key] = indexRule(t, compare(price, "gte", `{"value":`+key+`}`))
	}
	plan := compile(rules)
	at := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)
	w := &Worker{now: func() time.Time { return at }}
	s := instrument{plan: compile(nil)}
	var book candle.Book
	book.Configure(plan.indicators)
	matches := make(map[string]bool)
	fired := make(map[string]bool)
	var previous *condition.Observation
	for batch := range 40 {
		var ticks []tick
		var expected []string
		for j := range 5 {
			at = at.Add(20 * time.Second)
			price := decimal.NewFromInt(int64((batch*5+j)*17%23 + 1))
			ticks = append(ticks, tick{Tick: stream.Tick{Symbol: "EVAL:A", Timestamp: at, Price: price}})
			closed := book.Tick(at, price)
			now := condition.Observation{Price: price, Indicators: book.Values()}
			for id, rule := range rules {
				match := rule.MatchStream(now, previous, func(interval string) bool {
					return slices.ContainsFunc(closed, func(bar candle.Bar) bool { return bar.Interval == interval })
				})
				if match && !matches[id] {
					expected = append(expected, id+"@"+at.Format(time.TimeOnly))
					fired[id] = true
				}
				matches[id] = match
			}
			previous = &now
		}
		next, u, err := s.apply(t.Context(), w, plan, ticks)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, a := range u.Alerts {
			got = append(got, a.RuleID+"@"+a.TriggeredAt.Format(time.TimeOnly))
		}
		slices.Sort(got)
		slices.Sort(expected)
		if !slices.Equal(got, expected) || !maps.Equal(next.Matches, matches) {
			t.Fatalf("batch %d differs from a full scan: alerts %v, want %v, matching state equal %t", batch, got, expected, maps.Equal(next.Matches, matches))
		}
		s = next
	}
	for _, id := range []string{"price-led", "bar-led", "two-series", "group"} {
		if !fired[id] {
			t.Errorf("sequence never exercised %s", id)
		}
	}
}
