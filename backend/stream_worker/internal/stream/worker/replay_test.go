package worker

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"alert-engine/backend/stream_worker/internal/stream"
	"alert-engine/backend/stream_worker/internal/stream/candle"
)

func TestDeferredTransitionsWithoutAnotherQuote(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now().UTC().Truncate(time.Minute)
		at := start.Add(-2 * time.Minute)
		s := &testStore{rows: []candle.Bar{recoveryBar(at.Add(-time.Minute), 101)}}
		h := &recoveryHistory{failFirst: true, bars: []candle.Bar{recoveryBar(at.Add(time.Minute), 102)}}
		w := New(t.Context(), s, h, time.Now)
		defer w.Close()
		rules := []Rule{
			{ID: "price", Symbols: []string{"BTC/USD"}, Condition: indexRule(t, `{"left":{"price":{}},"op":"gt","right":{"value":100}}`)},
			{ID: "mixed", Symbols: []string{"BTC/USD"}, Condition: indexRule(t, `{"all":[{"left":{"price":{}},"op":"gt","right":{"value":100}},{"left":{"indicator":{"name":"sma","interval":"1min","time_period":1}},"op":"gt","right":{"value":100}}]}`)},
		}
		w.Reload(nil, rules)
		first, second := start.Add(time.Second), start.Add(3*time.Second)
		if err := w.Live(t.Context(), []stream.Tick{recoveryQuote(at, 104), recoveryQuote(start, 99), recoveryQuote(first, 109), recoveryQuote(start.Add(2*time.Second), 98), recoveryQuote(second, 111)}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := w.flush(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		pending := s.state["BTC/USD"].Pending
		alerts := len(s.alerts)
		s.mu.Unlock()
		if alerts != 4 || pending == nil || len(pending.Ticks) != 4 {
			t.Fatalf("before recovery: %d alerts, pending: %+v", alerts, pending)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if err := w.flush(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if h.calls != 2 || len(s.alerts) != 6 || s.state["BTC/USD"].Pending != nil {
			t.Fatalf("after recovery: %d calls, %+v", h.calls, s.alerts)
		}
		for i, stamp := range []time.Time{first, second} {
			a := s.alerts[4+i]
			if a.RuleID != "mixed" || !a.TriggeredAt.Equal(stamp) || a.DetectedAt.Before(nextMinute(start)) {
				t.Fatalf("wrong replay: %+v", a)
			}
		}
	})
}

func TestBacklogBoundAndRuleActivation(t *testing.T) {
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	s := &testStore{}
	h := &recoveryHistory{failFirst: true, bars: []candle.Bar{recoveryBar(at.Add(-time.Minute), 101)}}
	w := New(t.Context(), s, h, time.Now)
	defer w.Close()
	old := Rule{ID: "old", Symbols: []string{"BTC/USD"}, Condition: indexRule(t, `{"left":{"indicator":{"name":"sma","interval":"1min","time_period":1}},"op":"gt","right":{"value":100}}`)}
	w.Reload(nil, []Rule{old})
	if err := w.Process(t.Context(), []stream.Tick{recoveryQuote(at, 99)}); err != nil {
		t.Fatal(err)
	}
	h.calls = 0
	added := old
	added.ID = "new"
	w.Reload(nil, []Rule{old, added})
	next := recoveryQuote(at.Add(time.Second), 101)
	if err := w.Process(t.Context(), []stream.Tick{next}); err != nil {
		t.Fatal(err)
	}
	if len(s.alerts) != 0 {
		t.Fatal("both rules should still be waiting for history")
	}
	if err := w.Process(t.Context(), []stream.Tick{recoveryQuote(at.Add(time.Minute), 102)}); err != nil {
		t.Fatal(err)
	}
	if len(s.alerts) != 2 || s.alerts[0].RuleID != "old" || s.alerts[0].TriggeredAt != at || s.alerts[1].RuleID != "new" || s.alerts[1].TriggeredAt != next.Timestamp {
		t.Fatalf("wrong activation: %+v", s.alerts)
	}
	state := instrument{State: State{Pending: &Backlog{Ticks: make([]Observation, maxDeferred)}}}
	if !errors.Is(state.buffer([]tick{{Tick: next}}), errHistory) || len(state.Pending.Ticks) != maxDeferred {
		t.Fatal("overflow should not evict earlier ticks")
	}
}
