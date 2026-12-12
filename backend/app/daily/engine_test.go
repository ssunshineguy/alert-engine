package daily

import (
	"testing"

	"github.com/shopspring/decimal"

	"alert-engine/backend/app/stream/condition"
)

func TestDailyWindow(t *testing.T) {
	c, err := condition.CompileDaily([]byte(`{"left":{"price":{}},"op":"gt","right":{"value":100}}`))
	if err != nil || c.NeedsPrevious() {
		t.Fatal("unexpected lookback")
	}
	var days []Day
	for i, v := range []int64{99, 101, 102, 100, 101} {
		d := Day{Date: []string{"2026-12-07", "2026-12-08", "2026-12-09", "2026-12-10", "2026-12-11"}[i]}
		d.Obs.Price = decimal.NewFromInt(v)
		days = append(days, d)
	}
	first, active := Evaluate(c, days[:2], 0, false)
	if len(first) != 1 || first[0].Date != "2026-12-08" || !active {
		t.Fatal("first firing missing")
	}
	rest, active := Evaluate(c, days, 2, active)
	if len(rest) != 1 || rest[0].Date != "2026-12-11" || !active {
		t.Fatal("did not preserve or rearm the latch")
	}
	replay, _ := Evaluate(c, days, 2, false)
	if len(replay) != 2 || replay[0].Date != "2026-12-09" {
		t.Fatal("historical state must start inactive")
	}
}

func TestCrossingTwoMovingAverages(t *testing.T) {
	c, err := condition.CompileDaily([]byte(`{"any":[{"all":[{"left":{"indicator":{"name":"sma","interval":"1day","time_period":2}},
 "op":"crosses_above","right":{"indicator":{"name":"sma","interval":"1day","time_period":3}}}]}]}`))
	if err != nil || !c.NeedsPrevious() {
		t.Fatal("missing lookback")
	}
	day := func(date, short, long string) Day {
		return Day{date, condition.Observation{Price: decimal.NewFromInt(42), Indicators: map[string]decimal.Decimal{
			"sma?time_period=2": decimal.RequireFromString(short),
			"sma?time_period=3": decimal.RequireFromString(long),
		}}}
	}
	history := []Day{day("2026-12-10", "9", "9"), day("2026-12-11", "10", "9")}
	out, matched := Evaluate(c, history, 1, false)
	if len(out) != 1 || !matched || out[0].Values["sma?time_period=2"].String() != "10" || out[0].Values["sma?time_period=3"].String() != "9" || out[0].Values["price"].String() != "42" {
		t.Fatalf("wrong crossing values %v", out)
	}
}

func TestCurrencyBoundary(t *testing.T) {
	if !IsCurrency("XYZ", "Crypto") || !IsCurrency("ABC/USD", "") || IsCurrency("ABC", "stock") {
		t.Fatal("wrong daily boundary")
	}
}
