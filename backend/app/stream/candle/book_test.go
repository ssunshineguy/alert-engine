package candle

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/app/stream/condition"
)

func TestCloseOnNextInterval(t *testing.T) {
	var b Book
	var specs []condition.Indicator
	for _, interval := range intervals {
		specs = append(specs, indicator("sma", interval, "time_period", "1"))
	}
	b.Configure(specs)
	at := minute(59).In(time.FixedZone("local", 3*3600))
	for n, price := range []int64{9, 10, 7, 8} {
		if got := b.Tick(at.Add(time.Duration(n)*time.Second), decimal.NewFromInt(price)); len(got) > 0 || len(b.Values()) != 0 {
			t.Fatal("an open bar produced values")
		}
	}
	closed := b.Tick(minute(60), decimal.NewFromInt(42))
	if len(closed) != 3 || len(b.Values()) != 3 {
		t.Fatalf("expected all three UTC intervals, got %+v", closed)
	}
	for i, bar := range closed {
		if bar.Interval != intervals[i] || bar.Start != minute([]int{59, 55, 0}[i]) ||
			bar.Open.String() != "9" || bar.High.String() != "10" || bar.Low.String() != "7" || bar.Close.String() != "8" ||
			len(bar.Indicators) != 1 || bar.Indicators[specs[i].Key()].String() != "8" {
			t.Fatalf("unexpected closed bar %+v", bar)
		}
	}
	previous := b.Values()
	if bars := b.Tick(minute(62), decimal.NewFromInt(100)); len(bars) != 1 || bars[0].Start != minute(60) {
		t.Fatalf("gap created synthetic bars: %v", bars)
	}
	if previous[specs[0].Key()].String() != "8" || b.Values()[specs[0].Key()].String() != "42" || b.Values()[specs[1].Key()].String() != "8" {
		t.Fatal("previous indicator values changed, or non-closed interval advanced")
	}
	state := encode(t, b)
	if got := b.Tick(minute(61), decimal.NewFromInt(999)); len(got) > 0 || encode(t, b) != state {
		t.Fatal("a late tick reopened a bar")
	}
	if got := b.Tick(minute(202), decimal.NewFromInt(13)); len(got) != 3 || got[2].Close.String() != "100" {
		t.Fatalf("unexpected hourly gap handling: %+v", got)
	}
}

func TestSeedAndReconfigure(t *testing.T) {
	ema := indicator("ema", "1min", "time_period", "2")
	sma := indicator("sma", "1min", "time_period", "2")
	var b Book
	if !b.Configure([]condition.Indicator{ema}) {
		t.Fatal("new EMA did not request history")
	}
	b.Tick(minute(3), decimal.NewFromInt(200))
	var history []Bar
	for n, p := range []int64{1, 2, 4, 8} {
		x := decimal.NewFromInt(p)
		history = append(history, Bar{Start: minute(n), Interval: "1min", Open: x, High: x, Low: x, Close: x})
	}
	slices.Reverse(history)
	warmed := b.Seed(history)
	if _, ok := b.Open["1min"]; ok || len(warmed) != 4 || warmed[3].Start != minute(3) || warmed[3].Close.String() != "8" {
		t.Fatalf("closed REST history did not replace the partial minute: %+v", warmed)
	}
	if len(b.Seed(history)) > 0 || len(b.Tick(minute(3), decimal.NewFromInt(21))) > 0 {
		t.Fatal("historical bars applied twice")
	}
	before := b.Values()[ema.Key()]
	if !b.Configure([]condition.Indicator{ema, sma, sma}) {
		t.Fatal("new SMA needs a seed")
	}
	updated := b.Seed(warmed[2:])
	if len(updated) != 2 || !b.Values()[ema.Key()].Equal(before) || b.Values()[sma.Key()].String() != "6" {
		t.Fatalf("short seed reset EMA or missed SMA: %v", b.Values())
	}
	if _, ok := warmed[3].Indicators[sma.Key()]; ok {
		t.Fatal("seed mutated input history")
	}
	if b.Configure([]condition.Indicator{ema}) || len(b.Values()) != 1 {
		t.Fatal("removing SMA should preserve EMA without a replay")
	}
	if result := b.Replay(history); len(result) != 4 || !b.Values()[ema.Key()].Equal(before) {
		t.Fatal("replay did not produce the same EMA")
	}
}

func TestCorrectRecomputesClosedBars(t *testing.T) {
	one := indicator("sma", "1min", "time_period", "2")
	five := indicator("sma", "5min", "time_period", "1")
	specs := []condition.Indicator{one, five, indicator("ema", "1min", "time_period", "2")}
	run := func(replacement int64) (Book, []Bar) {
		var b Book
		b.Configure(specs)
		var history []Bar
		for i, n := range []int{0, 1, 3, 5, 6} {
			p := []int64{1, 2, replacement, 6, 8}[i]
			history = append(history, b.Tick(minute(n), decimal.NewFromInt(p))...)
		}
		return b, history
	}
	b, history := run(3)
	want, _ := run(12)
	before := b.Values()
	updated := b.Correct(minute(3).Add(42*time.Second), decimal.NewFromInt(12), history)
	if len(updated) != 3 || !maps.EqualFunc(b.Values(), want.Values(), decimal.Decimal.Equal) {
		t.Fatalf("recalculation differs from a fresh run: %v, want %v", b.Values(), want.Values())
	}
	if b.Open["1h"].High.String() != "12" || b.Open["1h"].Close.String() != "8" || before[five.Key()].String() != "3" {
		t.Fatal("incorrect open hourly bar or changed value snapshot")
	}
	if history[2].Indicators[one.Key()].String() != "2.5" || history[2].Close.String() != "3" {
		t.Fatal("correction mutated archived input")
	}
	checks := map[string]string{"1min-03": "7", "1min-05": "9", "5min-00": "12"}
	for _, bar := range updated {
		id := bar.Interval + "-" + bar.Start.Format("04")
		key := one.Key()
		if bar.Interval == "5min" {
			key = five.Key()
		}
		if expected, ok := checks[id]; !ok || bar.Indicators[key].String() != expected {
			t.Fatalf("incorrect corrected value in returned bar %s: %v", id, bar.Indicators)
		}
		delete(checks, id)
	}
	state := encode(t, b)
	if bars := b.Correct(minute(-10), decimal.NewFromInt(20), history); len(bars) != 0 || state != encode(t, b) {
		t.Fatal("a correction outside retained history changed state")
	}
}

func TestSnapshotIsolation(t *testing.T) {
	sma := indicator("sma", "1min", "time_period", "2")
	var b Book
	b.Configure([]condition.Indicator{sma})
	var history []Bar
	for n := range 5 {
		history = append(history, b.Tick(minute(n), decimal.NewFromInt(int64(n)))...)
	}
	committed := encode(t, b)
	touched := b.Snapshot()
	touched.Tick(minute(4).Add(time.Second), decimal.NewFromInt(10))
	if touched.Studies[sma.Key()] != b.Studies[sma.Key()] {
		t.Fatal("a tick in the same interval copied a rolling window")
	}
	touched.Tick(minute(5), decimal.NewFromInt(11))
	replayed := b.Snapshot()
	replayed.Replay(history[:3])
	corrected := b.Snapshot()
	corrected.Correct(minute(2), decimal.NewFromInt(99), history)
	reconfigured := b.Snapshot()
	reconfigured.Configure([]condition.Indicator{sma, indicator("rsi", "1min")})
	reconfigured.Seed(history)
	cloned := b.Clone()
	cloned.Tick(minute(5), decimal.NewFromInt(12))
	if encode(t, b) != committed || b.Values()[sma.Key()].String() != "2.5" || touched.Values()[sma.Key()].String() != "6.5" {
		t.Fatal("an uncommitted update changed the original book")
	}
}

func TestCorrectionAfterArchiveExpiry(t *testing.T) {
	first := start.Truncate(24 * time.Hour)
	specs := []condition.Indicator{
		indicator("ema", "1h"), indicator("rsi", "1h"),
		indicator("sma", "1h", "time_period", "60"),
		indicator("roc", "1h", "time_period", "60"),
		indicator("macd", "1h", "output", "macd_signal"),
		indicator("bbands", "1h", "time_period", "60", "output", "lower_band"),
	}
	run := func(replacement int64) (Book, []Bar) {
		var b Book
		b.Configure(specs)
		var history []Bar
		for i := range 103 {
			x := int64(50 + i%7)
			if i == 87 {
				x = replacement
			}
			bars := b.Tick(first.Add(time.Duration(i)*time.Hour), decimal.NewFromInt(x))
			for _, bar := range bars {
				if !bar.Start.Before(first.Add(72 * time.Hour)) {
					history = append(history, bar)
				}
			}
		}
		return b, history
	}
	b, history := run(53)
	want, _ := run(88)
	b = restore(t, b)
	at := first.Add(87 * time.Hour)
	updated := b.Correct(at, decimal.NewFromInt(88), history)
	if len(b.Values()) != len(specs) || !maps.EqualFunc(b.Values(), want.Values(), decimal.Decimal.Equal) {
		t.Fatalf("short archive lost previous state: %v, want %v", b.Values(), want.Values())
	}
	for _, bar := range updated {
		if bar.Interval == "1h" && len(bar.Indicators) != len(specs) {
			t.Fatalf("lost prior indicators on %s", bar.Start)
		}
	}
}
