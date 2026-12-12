package condition

import (
	"strings"
	"testing"

	"github.com/shopspring/decimal"
)

func streamRule(params string) string {
	return `{"left":{"indicator":{"interval":"5min",` + params + `}},"op":"gt","right":{"price":{}}}`
}

func TestStreamKeys(t *testing.T) {
	for _, tc := range []struct{ params, want string }{
		{`"name":"SMA"`, "sma?interval=5min&series_type=close&time_period=14"},
		{`"name":"sma","output":"sma","time_period":14,"series_type":"close"`, "sma?interval=5min&series_type=close&time_period=14"},
		{`"name":"ema","time_period":1`, "ema?interval=5min&series_type=close&time_period=1"},
		{`"name":"rsi","time_period":1000`, "rsi?interval=5min&series_type=close&time_period=1000"},
		{`"name":"roc"`, "roc?interval=5min&series_type=close&time_period=9"},
		{`"name":"macd"`, "macd?fast_period=12&interval=5min&output=macd&series_type=close&signal_period=9&slow_period=26"},
		{`"name":"macd","fast_period":2,"slow_period":4,"signal_period":1,"output":"macd_hist"`, "macd?fast_period=2&interval=5min&output=macd_hist&series_type=close&signal_period=1&slow_period=4"},
		{`"name":"bbands"`, "bbands?interval=5min&ma_type=SMA&output=upper_band&sd=2&series_type=close&time_period=20"},
		{`"name":"bbands","ma_type":"sma","sd":2.500,"output":"middle_band"`, "bbands?interval=5min&ma_type=SMA&output=middle_band&sd=2.5&series_type=close&time_period=20"},
	} {
		c := mustCompile(t, streamRule(tc.params))
		if got := c.Indicators(); len(got) != 1 || got[0].Key() != tc.want {
			t.Errorf("compiled %s as %+v, want %s", tc.params, got, tc.want)
		}
	}
}

func TestRejectInvalidStreamParameters(t *testing.T) {
	for _, tc := range []struct{ params, message string }{
		{`"name":"trix"`, "stream"},
		{`"name":"sma","time_period":1001`, "time_period"},
		{`"name":"ema","time_period":0`, "time_period"},
		{`"name":"rsi","time_period":1`, "time_period"},
		{`"name":"roc","series_type":"open"`, "series_type"},
		{`"name":"macd","slow_period":12`, "fast_period"},
		{`"name":"macd","fast_period":27`, "fast_period"},
		{`"name":"macd","signal_period":1.5`, "signal_period"},
		{`"name":"macd","signal_period":"5"`, "signal_period"},
		{`"name":"macd","time_period":14`, "time_period"},
		{`"name":"macd","output":"middle_band"`, "output"},
		{`"name":"bbands","ma_type":"EMA"`, "ma_type"},
		{`"name":"bbands","sd":0`, "sd"},
		{`"name":"bbands","sd":100.00000000000001`, "sd"},
		{`"name":"bbands","sd":1e999999999`, "sd"},
		{`"name":"bbands","sd":"2"`, "sd"},
		{`"name":"bbands","custom":1`, "custom"},
	} {
		raw := []byte(streamRule(tc.params))
		if _, err := ResolveMode(raw, ""); err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("mode validation for %s: %v", tc.params, err)
		}
		if _, err := Compile(raw); err == nil {
			t.Errorf("compiled invalid stream indicator %s", tc.params)
		}
	}
}

func TestStreamCrossingClock(t *testing.T) {
	const indicator = `{"indicator":{"name":"sma","interval":"5min","time_period":2}}`
	left := mustCompile(t, `{"all":[{"left":`+indicator+`,"op":"crosses_above","right":{"price":{}}}]}`)
	right := mustCompile(t, `{"any":[{"left":{"price":{}},"op":"crosses_below","right":`+indicator+`}]}`)
	key := left.Indicators()[0].Key()
	previous := Observation{Price: decimal.NewFromInt(10), Indicators: map[string]decimal.Decimal{key: decimal.NewFromInt(10)}}
	now := Observation{Price: decimal.NewFromInt(9), Indicators: previous.Indicators}
	closed := func(interval string) bool { return interval == "5min" }
	if left.MatchStream(now, &previous, nil) || left.MatchStream(now, &previous, func(s string) bool { return s == "1min" }) || !right.MatchStream(now, &previous, nil) {
		t.Fatal("only price-led crossings can fire inside the interval")
	}
	if !left.MatchStream(now, &previous, closed) || left.MatchStream(now, &now, closed) {
		t.Fatal("expected one crossing from equality at the five-minute boundary")
	}
	raised := Observation{Price: previous.Price, Indicators: map[string]decimal.Decimal{key: decimal.NewFromInt(11)}}
	if !left.MatchStream(raised, &previous, closed) || !right.MatchStream(raised, &previous, closed) {
		t.Fatal("a closed indicator can cross a stationary price")
	}
	for _, rule := range []*Condition{left, right} {
		if rule.MatchStream(now, nil, closed) || rule.MatchStream(now, &Observation{Price: previous.Price}, closed) || rule.MatchStream(Observation{Price: now.Price}, &previous, closed) {
			t.Fatal("crossing without two complete observations")
		}
	}
}
