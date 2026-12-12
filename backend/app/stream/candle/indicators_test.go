package candle

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/app/stream/condition"
)

var start = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

func indicator(name, interval string, params ...string) condition.Indicator {
	i := condition.Indicator{Name: name, Params: condition.StreamDefaults(name)}
	i.Params["interval"] = interval
	for n := 0; n < len(params); n += 2 {
		i.Params[params[n]] = params[n+1]
	}
	return i
}

func minute(n int) time.Time { return start.Add(time.Duration(n) * time.Minute) }

func encode(t *testing.T, b Book) string {
	t.Helper()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func restore(t *testing.T, b Book) Book {
	t.Helper()
	var fresh Book
	if err := json.Unmarshal([]byte(encode(t, b)), &fresh); err != nil {
		t.Fatal(err)
	}
	return fresh
}

func TestIndicatorsAcrossRestart(t *testing.T) {
	macd := func(line string) condition.Indicator {
		return indicator("macd", "1min", "fast_period", "2", "slow_period", "3", "signal_period", "2", "output", line)
	}
	band := func(line string) condition.Indicator {
		return indicator("bbands", "1min", "time_period", "3", "output", line)
	}
	cases := []struct {
		spec  condition.Indicator
		ready int
		want  string
	}{
		{indicator("sma", "1min", "time_period", "3"), 3, "4.666666666666666667"},
		{indicator("ema", "1min", "time_period", "3"), 3, "4.833333333333333333"},
		{indicator("rsi", "1min", "time_period", "3"), 4, "90"},
		{indicator("roc", "1min", "time_period", "3"), 4, "250"},
		{macd("macd"), 3, "0.833333333333333333"},
		{macd("macd_signal"), 4, "0.722222222222222222"},
		{macd("macd_hist"), 4, "0.111111111111111111"},
		{band("middle_band"), 3, "4.666666666666666667"},
		{band("upper_band"), 3, "8.066013009061856553"},
		{band("lower_band"), 3, "1.26732032427147678"},
	}
	var specs []condition.Indicator
	for _, tc := range cases {
		specs = append(specs, tc.spec)
	}
	var live, recovered Book
	live.Configure(specs)
	recovered.Configure(specs)
	for n, price := range []int64{1, 2, 4, 3, 7, 1000} {
		live.Tick(minute(n), decimal.NewFromInt(price))
		recovered = restore(t, recovered)
		if recovered.Configure(specs) {
			t.Fatal("restart lost configured accumulators")
		}
		recovered.Tick(minute(n), decimal.NewFromInt(price))
		if !maps.EqualFunc(live.Values(), recovered.Values(), decimal.Decimal.Equal) {
			t.Fatalf("after %d closes, live and recovered values differ", n)
		}
		for _, tc := range cases {
			key := tc.spec.Key()
			got, ok := recovered.Values()[key]
			if ok != (n >= tc.ready) {
				t.Fatalf("after %d closes, %s ready=%v", n, key, ok)
			}
			if n == 5 && got.Round(18).String() != tc.want {
				t.Errorf("%s got %s, want %s", key, got, tc.want)
			}
		}
	}
}

func TestPrecisionAndFlatSeries(t *testing.T) {
	sma := indicator("sma", "1min", "time_period", "2")
	high := indicator("bbands", "1min", "time_period", "2", "output", "upper_band")
	rsi := indicator("rsi", "1min", "time_period", "2")
	roc := indicator("roc", "1min", "time_period", "2")
	var b Book
	b.Configure([]condition.Indicator{sma, high, rsi, roc})
	b.Tick(minute(0), decimal.RequireFromString("0.1"))
	b.Tick(minute(1), decimal.RequireFromString("0.10000000000000001"))
	b = restore(t, b)
	closed := b.Tick(minute(2), decimal.Zero)
	if got := closed[0].Close.String(); got != "0.10000000000000001" {
		t.Fatalf("lost last digit of close %s", got)
	}
	if got := b.Values()[sma.Key()]; got.String() != "0.100000000000000005" || !got.GreaterThan(decimal.RequireFromString("0.1")) {
		t.Fatalf("imprecise SMA: %s", got)
	}
	if got := b.Values()[high.Key()]; got.String() != "0.100000000000000015" {
		t.Fatalf("imprecise band: %s", got)
	}
	for i := 3; i <= 5; i++ {
		b.Tick(minute(i), decimal.Zero)
	}
	if _, ok := b.Values()[roc.Key()]; ok {
		t.Fatal("ROC retained a stale value after a zero denominator")
	}
	for _, i := range []condition.Indicator{high, sma} {
		if got, ok := b.Values()[i.Key()]; !ok || !got.IsZero() {
			t.Fatalf("constant series %s: %v", i.Name, got)
		}
	}
	for _, test := range []struct {
		prices []int64
		want   string
	}{
		{[]int64{3, 3, 3}, "0"},
		{[]int64{1, 2, 3}, "100"},
		{[]int64{3, 2, 1}, "0"},
	} {
		var flat Book
		flat.Configure([]condition.Indicator{rsi})
		for n, p := range test.prices {
			flat.Tick(minute(n), decimal.NewFromInt(p))
		}
		flat.Tick(minute(3), decimal.NewFromInt(42))
		if got, ok := flat.Values()[rsi.Key()]; !ok || got.String() != test.want {
			t.Fatalf("RSI on %v: got %s want %s", test.prices, got, test.want)
		}
	}
}
