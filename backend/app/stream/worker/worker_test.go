package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/app/stream"
	"alert-engine/backend/app/stream/condition"
)

type testStore struct {
	state  State
	rule   Rule
	alerts []stream.Alert
	calls  int
}

func (s *testStore) Apply(_ context.Context, first map[string]stream.Tick, run func(Batch, func([]stream.Alert) error) error) error {
	s.calls++
	b := Batch{States: map[string]*State{}, Rules: map[string][]Rule{}}
	for symbol := range first {
		b.States[symbol] = &s.state
		b.Rules[symbol] = []Rule{s.rule}
	}
	return run(b, func(alerts []stream.Alert) error {
		s.alerts = append(s.alerts, alerts...)
		return nil
	})
}

func testWorker(t *testing.T, detected time.Time) (Worker, *testStore) {
	t.Helper()
	c, err := condition.Compile([]byte(`{"left":{"price":{}},"op":"gt","right":{"value":100}}`))
	if err != nil {
		t.Fatal(err)
	}
	store := &testStore{rule: Rule{ID: "rule", Condition: c}}
	return Worker{Store: store, Now: func() time.Time { return detected }}, store
}

func TestWebSocketReceiptAndMarketMinute(t *testing.T) {
	minute := time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC)
	received := minute.Add(time.Minute - 5*time.Millisecond)
	detected := received.Add(20 * time.Millisecond)
	w, store := testWorker(t, detected)
	quote := func(stamp, arrival time.Time, price int64) error {
		return w.Process(t.Context(), []stream.Tick{{
			Symbol: "BTC/USD", Price: decimal.NewFromInt(price), Timestamp: stamp, ReceivedAt: arrival,
		}})
	}
	if err := quote(minute.Add(-time.Second), received, 101); !errors.Is(err, stream.ErrCorrection) || store.calls != 0 {
		t.Fatalf("a closed minute at startup reached storage: calls=%d, error=%v", store.calls, err)
	}
	if err := quote(minute, received, 101); err != nil {
		t.Fatal(err)
	}
	if len(store.alerts) != 1 || store.alerts[0].TriggeredAt != received || store.alerts[0].DetectedAt != detected || store.state.Timestamp != minute {
		t.Fatalf("unexpected clocks: alerts=%+v, state=%+v", store.alerts, store.state)
	}
	if err := quote(minute, minute.Add(time.Minute), 99); !errors.Is(err, stream.ErrCorrection) || store.calls != 1 {
		t.Fatalf("a correction at the minute boundary reached storage: calls=%d, error=%v", store.calls, err)
	}
	if err := quote(minute.Add(time.Minute), detected, 102); err != nil || len(store.alerts) != 1 {
		t.Fatalf("a correction rearmed the rule: alerts=%+v, error=%v", store.alerts, err)
	}
}

func TestEvalUsesSuppliedTimestamp(t *testing.T) {
	stamp := time.Date(2023, 10, 5, 6, 31, 7, 123456789, time.UTC)
	detected := stamp.AddDate(3, 0, 0)
	w, store := testWorker(t, detected)
	tick := stream.Tick{Symbol: "EVAL:A", Price: decimal.NewFromInt(101), Timestamp: stamp}
	if err := w.Process(t.Context(), []stream.Tick{tick}); err != nil {
		t.Fatal(err)
	}
	if len(store.alerts) != 1 || store.alerts[0].TriggeredAt != stamp || store.alerts[0].DetectedAt != detected || store.state.Timestamp != stamp {
		t.Fatalf("unexpected clocks: alerts=%+v, state=%+v", store.alerts, store.state)
	}
	tick.Timestamp = stamp.Add(-time.Nanosecond)
	if err := w.Process(t.Context(), []stream.Tick{tick}); !errors.Is(err, stream.ErrOrder) {
		t.Fatalf("expected rejection of an earlier eval tick in the same minute, got %v", err)
	}
}

func TestLiveQuoteAfterEvalInSameMinute(t *testing.T) {
	minute := time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC)
	w, store := testWorker(t, minute.Add(40*time.Second))
	eval := stream.Tick{Symbol: "EUR/USD", Price: decimal.NewFromInt(99), Timestamp: minute.Add(20 * time.Second)}
	if err := w.Process(t.Context(), []stream.Tick{eval}); err != nil {
		t.Fatal(err)
	}
	quote := stream.Tick{Symbol: eval.Symbol, Price: decimal.NewFromInt(101), Timestamp: minute, ReceivedAt: minute.Add(30 * time.Second)}
	if err := w.Process(t.Context(), []stream.Tick{quote}); err != nil {
		t.Fatal(err)
	}
	if len(store.alerts) != 1 || store.alerts[0].TriggeredAt != quote.ReceivedAt || store.state.Timestamp != eval.Timestamp {
		t.Fatalf("same-minute quote lost or timestamp moved backwards: alerts=%+v, state=%+v", store.alerts, store.state)
	}
	eval.Timestamp = eval.Timestamp.Add(-time.Nanosecond)
	if err := w.Process(t.Context(), []stream.Tick{eval}); !errors.Is(err, stream.ErrOrder) {
		t.Fatalf("live quote changed eval ordering: %v", err)
	}
	quote.Timestamp = minute.Add(-time.Minute)
	quote.ReceivedAt = minute.Add(-time.Second)
	if err := w.Process(t.Context(), []stream.Tick{quote}); !errors.Is(err, stream.ErrOrder) {
		t.Fatalf("a queued quote from an earlier market minute bypassed order validation: %v", err)
	}
}
