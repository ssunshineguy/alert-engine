package condition

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
)

func TestIndexThresholds(t *testing.T) {
	var index Index
	for id, op := range map[string]string{"a": "gt", "b": "gt", "c": "gte", "d": "lt", "e": "lte", "f": "crosses_above", "g": "crosses_below"} {
		index.Add(id, mustCompile(t, `{"left":{"price":{}},"op":"`+op+`","right":{"value":10}}`))
	}
	index.Add("h", mustCompile(t, `{"left":{"value":10},"op":"crosses_below","right":{"price":{}}}`))
	index.Add("i", mustCompile(t, `{"left":{"value":0.1},"op":"lt","right":{"price":{}}}`))
	index.Add("j", mustCompile(t, `{"left":{"price":{}},"op":"gt","right":{"value":9}}`))
	for _, tc := range []struct{ from, to, want string }{
		{"9", "10", "cdj"}, {"10", "11", "abefh"}, {"11", "10", "abe"}, {"10", "9", "cdgj"},
		{"10", "10.00", ""}, {"12", "13", ""}, {"0.1", "0.10000000000000001", "i"},
	} {
		var got []string
		index.Candidates(Observation{Price: decimal.RequireFromString(tc.from)}, Observation{Price: decimal.RequireFromString(tc.to)}, func(id string) { got = append(got, id) })
		slices.Sort(got)
		if strings.Join(got, "") != tc.want {
			t.Errorf("%s to %s: got %v, want %s", tc.from, tc.to, got, tc.want)
		}
	}
}

func TestIndexSeries(t *testing.T) {
	var index Index
	series := make(map[string]string)
	for _, id := range []string{"1min", "5min", "1h"} {
		rule := mustCompile(t, strings.Replace(streamRule(`"name":"sma"`), "5min", id, 1))
		index.Add(id, rule)
		series[id] = rule.Indicators()[0].Key()
	}
	diff := mustCompile(t, streamRule(`"name":"sma","time_period":2`))
	index.Add("other", diff)
	key := diff.Indicators()[0].Key()
	static := mustCompile(t, `{"left":{"indicator":{"name":"sma","interval":"5min","time_period":2}},"op":"gt","right":{"value":9}}`)
	index.Add("static", static)
	missing := Observation{Indicators: map[string]decimal.Decimal{series["5min"]: decimal.NewFromInt(6)}}
	present := Observation{Indicators: map[string]decimal.Decimal{series["5min"]: decimal.NewFromInt(6), key: decimal.NewFromInt(8)}}
	changed := Observation{Indicators: map[string]decimal.Decimal{series["5min"]: decimal.NewFromInt(6), key: decimal.NewFromInt(10)}}
	for _, pair := range [][2]Observation{{missing, present}, {present, changed}, {changed, missing}} {
		var got []string
		index.Candidates(pair[0], pair[1], func(id string) { got = append(got, id) })
		slices.Sort(got)
		if !slices.Equal(got, []string{"other", "static"}) {
			t.Fatalf("unexpected series candidates: %v", got)
		}
	}
}

func TestIndexMatchesFullScan(t *testing.T) {
	rng := rand.New(rand.NewPCG(12, 4))
	operands := []string{`{"price":{}}`, `{"value":10}`, `{"value":9}`, `{"indicator":{"name":"sma","interval":"1min"}}`, `{"indicator":{"name":"sma","interval":"5min"}}`, `{"indicator":{"name":"sma","interval":"1min","time_period":2}}`}
	ops := []string{"gt", "gte", "lt", "lte", "crosses_above", "crosses_below"}
	leaf := func() string {
		return fmt.Sprintf(`{"left":%s,"op":"%s","right":%s}`, operands[rng.IntN(len(operands))], ops[rng.IntN(len(ops))], operands[rng.IntN(len(operands))])
	}
	var index Index
	rules := map[string]*Condition{}
	matches := map[string]bool{}
	keys := []string{}
	for n := range 400 {
		raw := leaf()
		if n%2 == 0 {
			raw = `{"any":[` + raw + `,{"all":[` + leaf() + `,` + leaf() + `]}]}`
		}
		id := strconv.Itoa(n)
		rule := mustCompile(t, raw)
		index.Add(id, rule)
		rules[id] = rule
		for _, i := range rule.Indicators() {
			if key := i.Key(); !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	var before Observation
	for tick := range 300 {
		next := Observation{Price: decimal.NewFromInt(8 + rng.Int64N(5)), Indicators: make(map[string]decimal.Decimal)}
		for _, key := range keys {
			if rng.IntN(5) != 0 {
				next.Indicators[key] = decimal.NewFromInt(8 + rng.Int64N(5))
			}
		}
		closed := func(interval string) bool { return interval == "1min" || tick%5 == 0 }
		candidates := make(map[string]bool)
		index.Candidates(before, next, func(id string) { candidates[id] = true })
		var previous *Observation
		if tick > 0 {
			previous = &before
		}
		for id, c := range rules {
			want := c.MatchStream(next, previous, closed)
			if tick == 0 || candidates[id] || (matches[id] && c.NeedsPrevious()) {
				matches[id] = c.MatchStream(next, previous, closed)
			}
			if matches[id] != want {
				t.Fatalf("missed rule %s at tick %d: %v -> %v, want %t", id, tick, before, next, want)
			}
		}
		before = next
	}
}

func BenchmarkIndex(b *testing.B) {
	for _, size := range []int{1_000, 100_000} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			var x Index
			for i := range size {
				v := decimal.NewFromInt(int64(i))
				x.Add(strconv.Itoa(i), &Condition{op: "gt", right: operand{constant: &v}})
			}
			before := Observation{Price: decimal.NewFromInt(int64(size / 2))}
			now := Observation{Price: before.Price.Add(decimal.NewFromInt(1))}
			b.ReportAllocs()
			count := 0
			for b.Loop() {
				x.Candidates(before, now, func(string) { count++ })
			}
			if count != b.N {
				b.Fatalf("visited %d rule IDs in %d ticks", count, b.N)
			}
		})
	}
}
