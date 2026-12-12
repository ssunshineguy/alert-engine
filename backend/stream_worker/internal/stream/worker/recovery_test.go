package worker

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/stream_worker/internal/stream"
	"alert-engine/backend/stream_worker/internal/stream/candle"
)

type recoveryHistory struct {
	bars      []candle.Bar
	failFirst bool
	calls     int
}

func (h *recoveryHistory) Load(_ context.Context, symbol, interval string, before time.Time, size int) ([]candle.Bar, error) {
	h.calls++
	if h.failFirst && h.calls == 1 {
		return nil, errors.New("history unavailable")
	}
	var bars []candle.Bar
	for _, bar := range h.bars {
		if symbol == "BTC/USD" && bar.Interval == interval && bar.Start.Before(before) {
			bars = append(bars, bar)
		}
	}
	return bars[max(0, len(bars)-size):], nil
}

func recoveryBar(at time.Time, closePrice int64) candle.Bar {
	p := decimal.NewFromInt(closePrice)
	return candle.Bar{Start: at, Interval: "1min", Open: p, High: p, Low: p, Close: p}
}

func recoveryQuote(at time.Time, price int64) stream.Tick {
	return stream.Tick{Symbol: "BTC/USD", Price: decimal.NewFromInt(price), Timestamp: at, ReceivedAt: at.Add(time.Second)}
}

func TestRestartClosesPendingMinuteOnFirstTick(t *testing.T) {
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	s := &testStore{}
	h := &recoveryHistory{bars: []candle.Bar{recoveryBar(at.Add(-time.Minute), 99), recoveryBar(at, 101)}}
	rule := Rule{ID: "cross", Symbols: []string{"BTC/USD"}, Condition: indexRule(t, `{"left":{"indicator":{"name":"sma","interval":"1min","time_period":1}},"op":"crosses_above","right":{"value":100}}`)}
	run := func(quote stream.Tick) {
		t.Helper()
		w := New(t.Context(), s, h, func() time.Time { return quote.ReceivedAt })
		defer w.Close()
		w.Reload(nil, []Rule{rule})
		if err := w.Live(t.Context(), []stream.Tick{quote}); err != nil {
			t.Fatal(err)
		}
	}
	run(recoveryQuote(at, 101))
	first := recoveryQuote(at.Add(time.Minute), 97)
	run(first)
	if len(s.alerts) != 1 || s.alerts[0].RuleID != rule.ID || s.alerts[0].TriggeredAt != first.Timestamp || s.alerts[0].Indicators["sma"] != "101" {
		t.Fatalf("expected a single 99 to 101 crossing on the first tick after restart, got %+v", s.alerts)
	}
}

func TestWarmFailureKeepsPriceAlertsAndRetriesNextMinute(t *testing.T) {
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	now := at.Add(30 * time.Second)
	s := &testStore{}
	h := &recoveryHistory{failFirst: true, bars: []candle.Bar{recoveryBar(at.Add(-time.Minute), 99), recoveryBar(at, 103)}}
	w := New(t.Context(), s, h, func() time.Time { return now })
	defer w.Close()
	w.Reload(nil, []Rule{
		{ID: "price", Symbols: []string{"BTC/USD"}, Condition: indexRule(t, `{"left":{"price":{}},"op":"gt","right":{"value":100}}`)},
		{ID: "sma", Symbols: []string{"BTC/USD"}, Condition: indexRule(t, `{"left":{"indicator":{"name":"sma","interval":"1min","time_period":2}},"op":"gt","right":{"value":100}}`)},
	})
	first := recoveryQuote(at, 101)
	if err := w.Live(t.Context(), []stream.Tick{first, recoveryQuote(at.Add(10*time.Second), 103)}); err != nil {
		t.Fatal(err)
	}
	if err := w.Process(t.Context(), []stream.Tick{{Symbol: "EVAL:OTHER", Timestamp: at, Price: first.Price}, {Symbol: first.Symbol, Timestamp: at.Add(20 * time.Second), Price: decimal.NewFromInt(103)}}); !errors.Is(err, errHistory) {
		t.Fatalf("cannot acknowledge a partially evaluated HTTP batch: %v", err)
	}
	if err := w.flush(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.state["EVAL:OTHER"]; ok || len(s.state[first.Symbol].Pending.Ticks) != 2 {
		t.Fatal("failed batch changed state")
	}
	if h.calls != 1 || len(s.alerts) != 1 || s.alerts[0].RuleID != "price" || s.alerts[0].TriggeredAt != first.Timestamp {
		t.Fatalf("expected one warm-up attempt and the first price alert, got %d attempts and %+v", h.calls, s.alerts)
	}
	now = now.Add(time.Minute)
	next := recoveryQuote(at.Add(time.Minute), 98)
	if err := w.Live(t.Context(), []stream.Tick{next}); err != nil {
		t.Fatal(err)
	}
	if err := w.Process(t.Context(), []stream.Tick{{Symbol: first.Symbol, Timestamp: now, Price: next.Price}}); err != nil {
		t.Fatal(err)
	}
	if h.calls != 2 || len(s.alerts) != 2 || s.alerts[1].RuleID != "sma" || s.alerts[1].TriggeredAt != next.Timestamp || s.alerts[1].Indicators["sma"] != "101" {
		t.Fatalf("expected one retry and recovered SMA(2) of 101, got %d attempts and %+v", h.calls, s.alerts)
	}
}

func TestCorrectionDoesNotFireOnNextTick(t *testing.T) {
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	w, s := testWorker(t, at.Add(4*time.Minute))
	rule := Rule{ID: "sma", Symbols: []string{"BTC/USD"}, Condition: indexRule(t, `{"left":{"indicator":{"name":"sma","interval":"1min","time_period":1}},"op":"gt","right":{"value":100}}`)}
	w.Reload(nil, []Rule{rule})
	correction := recoveryQuote(at.Add(58*time.Second), 101)
	correction.ReceivedAt = at.Add(65 * time.Second)
	err := w.Live(t.Context(), []stream.Tick{
		recoveryQuote(at, 99), recoveryQuote(at.Add(time.Minute), 99), correction, recoveryQuote(at.Add(68*time.Second), 99),
	})
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.alerts) != 0 || !s.state[correction.Symbol].Matches[rule.ID] {
		t.Fatalf("correction must silently persist a true match, got %+v and %+v", s.alerts, s.state[correction.Symbol].Matches)
	}
	w = New(t.Context(), s, nil, func() time.Time { return at.Add(4 * time.Minute) })
	w.Reload(nil, []Rule{rule})
	rising := recoveryQuote(at.Add(3*time.Minute), 99)
	err = w.Live(t.Context(), []stream.Tick{
		recoveryQuote(at.Add(70*time.Second), 99), recoveryQuote(at.Add(2*time.Minute), 101), rising,
	})
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.alerts) != 1 || s.alerts[0].TriggeredAt != rising.Timestamp {
		t.Fatalf("expected only the new rising edge after restart, got %+v", s.alerts)
	}
}

func TestWarmOpenIntervalAndBackfillGap(t *testing.T) {
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	store := &testStore{}
	previous := recoveryBar(at.Add(-5*time.Minute), 90)
	previous.Interval = "5min"
	history := &recoveryHistory{bars: []candle.Bar{previous, recoveryBar(at, 65), recoveryBar(at.Add(time.Minute), 119),
		recoveryBar(at.Add(2*time.Minute), 105), recoveryBar(at.Add(4*time.Minute), 96)}}
	w := New(t.Context(), store, history, func() time.Time { return at.Add(time.Hour) })
	w.Reload(nil, []Rule{{ID: "five", Symbols: []string{"BTC/USD"}, Condition: indexRule(t, `{"left":{"indicator":{"name":"sma","interval":"5min","time_period":2}},"op":"gt","right":{"value":92}}`)}})
	first := recoveryQuote(at.Add(2*time.Minute), 105)
	next := recoveryQuote(at.Add(5*time.Minute), 112)
	if err := w.Live(t.Context(), []stream.Tick{first, next}); err != nil {
		t.Fatal(err)
	}
	w.Close()
	if len(store.alerts) != 1 || store.alerts[0].TriggeredAt != next.Timestamp || store.alerts[0].Indicators["sma"] != "93" {
		t.Fatalf("warm and gap: %+v", store.alerts)
	}
	minutes, five := 0, 0
	for _, bar := range store.rows {
		if bar.Interval == "1min" {
			minutes++
		}
		if bar.Interval == "5min" && bar.Start.Equal(at) {
			five++
			if bar.Open.String() != "65" || bar.High.String() != "119" || bar.Low.String() != "65" || bar.Close.String() != "96" {
				t.Fatal("lost partial five-minute history")
			}
		}
	}
	if minutes != 4 || five != 1 {
		t.Fatalf("expected 4 nonempty minutes and one new five-minute bar: %d %d", minutes, five)
	}
}

func TestHistoryOutageDoesNotRearmTrueIndicator(t *testing.T) {
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	store := &testStore{}
	h := &recoveryHistory{bars: []candle.Bar{recoveryBar(at.Add(-time.Minute), 101)}}
	w := New(t.Context(), store, h, func() time.Time { return at.Add(time.Hour) })
	defer w.Close()
	w.Reload(nil, []Rule{{ID: "sma", Symbols: []string{"BTC/USD"}, Condition: indexRule(t, `{"left":{"indicator":{"name":"sma","interval":"1min","time_period":1}},"op":"gt","right":{"value":100}}`)}})
	quote := func(offset time.Duration) {
		t.Helper()
		if err := w.Process(t.Context(), []stream.Tick{recoveryQuote(at.Add(offset), 101)}); err != nil {
			t.Fatal(err)
		}
		if len(store.alerts) != 1 || !store.state["BTC/USD"].Matches["sma"] {
			t.Fatalf("%v: lost match or duplicate alert", offset)
		}
	}
	quote(0)
	h.calls, h.failFirst = 0, true
	quote(3 * time.Minute)
	correction := recoveryQuote(at.Add(50*time.Second), 102)
	correction.ReceivedAt = at.Add(3*time.Minute + 5*time.Second)
	if err := w.Live(t.Context(), []stream.Tick{correction}); err != nil {
		t.Fatal(err)
	}
	quote(4 * time.Minute)
	if !slices.ContainsFunc(store.rows, func(bar candle.Bar) bool {
		return bar.Interval == "1min" && bar.Start.Equal(at) && bar.Close.Equal(correction.Price)
	}) {
		t.Fatal("lost the corrected minute during history outage")
	}
	if h.calls != 2 {
		t.Fatalf("want gap failure and next minute retry, got %d calls", h.calls)
	}
}

type flakyRestore struct {
	testStore
	failures int
	calls    int
}

func (s *flakyRestore) Restore(ctx context.Context, symbol string) (State, error) {
	if symbol != "BTC/USD" {
		return s.testStore.Restore(ctx, symbol)
	}
	s.calls++
	if s.calls <= s.failures {
		return State{}, errors.New("temporary read failure")
	}
	return s.testStore.Restore(ctx, symbol)
}

func TestLiveRestoreRetry(t *testing.T) {
	for _, failures := range []int{1, 2} {
		synctest.Test(t, func(t *testing.T) {
			at := time.Now().UTC().Truncate(time.Minute)
			s := &flakyRestore{failures: failures}
			w := New(t.Context(), s, nil, time.Now)
			w.Reload(nil, []Rule{{ID: "price", Symbols: []string{"BTC/USD"}, Condition: indexRule(t, `{"left":{"price":{}},"op":"gt","right":{"value":100}}`)}})
			first := recoveryQuote(at, 101)
			if err := w.Live(t.Context(), []stream.Tick{first, recoveryQuote(at.Add(time.Second), 99)}); err != nil {
				t.Fatal(err)
			}
			w.Close()
			if s.calls != failures+1 || len(s.alerts) != 1 || s.alerts[0].TriggeredAt != first.Timestamp || s.state[first.Symbol].Price.String() != "99" {
				t.Fatalf("restore calls=%d alerts=%v final price=%s", s.calls, s.alerts, s.state[first.Symbol].Price)
			}
		})
	}
}

func TestPriceOnlyGapThenAddIndicator(t *testing.T) {
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	s := &testStore{}
	h := &recoveryHistory{bars: []candle.Bar{recoveryBar(at.Add(time.Minute), 115)}}
	w := New(t.Context(), s, h, func() time.Time { return at.Add(time.Hour) })
	defer w.Close()
	price := Rule{ID: "price", Symbols: []string{"BTC/USD"}, Condition: indexRule(t, `{"left":{"price":{}},"op":"gt","right":{"value":100}}`)}
	w.Reload(nil, []Rule{price})
	send := func(offset time.Duration, p int64) {
		t.Helper()
		if err := w.Process(t.Context(), []stream.Tick{recoveryQuote(at.Add(offset), p)}); err != nil {
			t.Fatal(err)
		}
	}
	send(0, 99)
	send(2*time.Minute, 101)
	if h.calls != 0 || len(s.alerts) != 1 || s.alerts[0].RuleID != "price" {
		t.Fatalf("price-only: history calls=%d, alerts=%v", h.calls, s.alerts)
	}
	sma := Rule{ID: "sma", Symbols: price.Symbols, Condition: indexRule(t, `{"left":{"indicator":{"name":"sma","interval":"1min","time_period":2}},"op":"gt","right":{"value":105}}`)}
	w.Reload(nil, []Rule{price, sma})
	send(3*time.Minute, 102)
	if h.calls != 1 || len(s.alerts) != 2 || s.alerts[1].RuleID != "sma" || s.alerts[1].Indicators["sma"] != "108" {
		t.Fatalf("warm-up after price gap: calls=%d alerts=%v", h.calls, s.alerts)
	}
}

func TestLiveRetriesAreIsolated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		at := time.Now().UTC().Truncate(time.Minute)
		s := &flakyRestore{failures: 3}
		w := New(t.Context(), s, nil, time.Now)
		defer w.Close()
		w.Reload(nil, []Rule{{ID: "price", Symbols: []string{"BTC/USD", "EUR/USD"}, Condition: indexRule(t, `{"left":{"price":{}},"op":"gt","right":{"value":100}}`)}})
		first := recoveryQuote(at, 101)
		if err := w.Live(t.Context(), []stream.Tick{first, recoveryQuote(at.Add(time.Second), 99)}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(290 * time.Millisecond)
		healthy := first
		healthy.Symbol = "EUR/USD"
		if err := w.Live(t.Context(), []stream.Tick{healthy}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		s.mu.Lock()
		saved := slices.Clone(s.alerts)
		s.mu.Unlock()
		if w.Err() != nil || len(saved) != 1 || saved[0].Symbol != healthy.Symbol {
			t.Fatalf("healthy route interrupted: %v, %v", w.Err(), saved)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if s.calls != 4 || len(s.alerts) != 2 || s.alerts[1].TriggeredAt != first.Timestamp || s.state[first.Symbol].Price.String() != "99" {
			t.Fatalf("lost delayed tick: %+v", s.alerts)
		}
	})
}

func TestRemoveRouteDuringRestoreFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		at := time.Now().UTC().Truncate(time.Minute)
		s := &flakyRestore{failures: 100}
		w := New(t.Context(), s, nil, time.Now)
		defer w.Close()
		w.Reload(nil, []Rule{{ID: "price", Symbols: []string{"BTC/USD"}, Condition: indexRule(t, `{"left":{"price":{}},"op":"gt","right":{"value":100}}`)}})
		if err := w.Live(t.Context(), []stream.Tick{recoveryQuote(at, 101), recoveryQuote(at.Add(time.Second), 99)}); err != nil {
			t.Fatal(err)
		}
		w.Reload([]string{"price"}, nil)
		if s.calls != 3 || s.commits != 0 || w.Err() != nil {
			t.Fatalf("unexpected drain: %d attempts, %d commits, %v", s.calls, s.commits, w.Err())
		}
	})
}

func TestProviderCloseAfterPriceOnlyGap(t *testing.T) {
	for _, interval := range []string{"5min", "1h"} {
		t.Run(interval, func(t *testing.T) {
			at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
			bar := recoveryBar(at, 115)
			bar.Interval = interval
			s := &testStore{}
			h := &recoveryHistory{bars: []candle.Bar{bar}}
			w := New(t.Context(), s, h, time.Now)
			defer w.Close()
			price := Rule{ID: "price", Symbols: []string{"BTC/USD"}, Condition: indexRule(t, `{"left":{"price":{}},"op":"gt","right":{"value":100}}`)}
			w.Reload(nil, []Rule{price})
			boundary := at.Add(candle.Duration(interval))
			for _, quote := range []stream.Tick{recoveryQuote(at, 99), recoveryQuote(boundary, 101)} {
				if err := w.Process(t.Context(), []stream.Tick{quote}); err != nil {
					t.Fatal(err)
				}
			}
			if h.calls != 0 {
				t.Fatal("unnecessary price-only backfill")
			}
			sma := Rule{ID: "sma", Symbols: price.Symbols, Condition: indexRule(t, `{"left":{"indicator":{"name":"sma","interval":"`+interval+`","time_period":1}},"op":"gt","right":{"value":105}}`)}
			w.Reload(nil, []Rule{price, sma})
			if err := w.Process(t.Context(), []stream.Tick{recoveryQuote(boundary.Add(time.Minute), 102)}); err != nil {
				t.Fatal(err)
			}
			if len(s.alerts) != 2 || s.alerts[1].Indicators["sma"] != "115" {
				t.Fatalf("used partial local close: %+v", s.alerts)
			}
		})
	}
}

func TestWarmHistoryRetainsRecordedIndicators(t *testing.T) {
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	stored := recoveryBar(at, 99)
	stored.Indicators = map[string]decimal.Decimal{"existing": decimal.NewFromInt(42)}
	partial := recoveryBar(at, 90)
	partial.Interval = "5min"
	fresh := recoveryBar(at, 115)
	fresh.Interval = "5min"
	merged := warmHistory([]candle.Bar{stored, partial}, []candle.Bar{recoveryBar(at, 100), fresh})
	if len(merged) != 2 {
		t.Fatalf("expected one bar per interval: %+v", merged)
	}
	for _, bar := range merged {
		if bar.Interval == "1min" && (bar.Indicators["existing"].String() != "42" || bar.Close.String() != "99") {
			t.Fatal("overwrote a previously evaluated local candle")
		}
		if bar.Interval == "5min" && bar.Close.String() != "115" {
			t.Fatal("kept an incomplete local candle")
		}
	}
}

func TestFullRetryQueueReleasesAdmissionLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &flakyRestore{failures: 1000}
		w := New(t.Context(), s, nil, time.Now)
		defer w.Close()
		w.Reload(nil, []Rule{{ID: "price", Symbols: []string{"BTC/USD"}, Condition: indexRule(t, `{"left":{"price":{}},"op":"gt","right":{"value":100}}`)}})
		quote := recoveryQuote(time.Now().UTC().Truncate(time.Minute), 101)
		ticks := make([]stream.Tick, cap(w.routes[quote.Symbol].inbox)+2)
		for i := range ticks {
			ticks[i] = quote
		}
		if err := w.Live(context.Background(), ticks); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("unbounded live admission: %v", err)
		}
		if err := w.Process(context.Background(), ticks[:1]); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("unbounded batch admission: %v", err)
		}
		w.Reload([]string{"price"}, nil)
		if s.commits != 0 || w.Err() != nil {
			t.Fatalf("unexpected drain: %d commits, %v", s.commits, w.Err())
		}
	})
}
