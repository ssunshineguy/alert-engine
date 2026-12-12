package worker

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/stream_worker/internal/stream"
	"alert-engine/backend/stream_worker/internal/stream/candle"
)

type testStore struct {
	mu      sync.Mutex
	state   map[string]State
	alerts  []stream.Alert
	rows    []candle.Bar
	commits int
	save    func(context.Context, []Update) error
}

func (s *testStore) Restore(_ context.Context, symbol string) (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state[symbol], nil
}
func (s *testStore) Candles(context.Context, string, time.Time) ([]candle.Bar, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rows, nil
}
func (s *testStore) Save(ctx context.Context, updates []Update) error {
	if s.save != nil {
		if err := s.save(ctx, updates); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == nil {
		s.state = make(map[string]State)
	}
	s.commits++
	for _, u := range updates {
		s.state[u.Symbol] = u.State
		s.alerts = append(s.alerts, u.Alerts...)
		s.rows = append(s.rows, u.Bars...)
	}
	return nil
}

func testWorker(t *testing.T, at time.Time) (*Worker, *testStore) {
	t.Helper()
	store := &testStore{}
	w := New(t.Context(), store, nil, func() time.Time { return at })
	w.Reload(nil, []Rule{{ID: "rule", Symbols: []string{"BTC/USD", "EVAL:A", "EUR/USD"}, Condition: indexRule(t, `{"left":{"price":{}},"op":"gt","right":{"value":100}}`)}})
	return w, store
}

func TestWebSocketEventTimeAndMarketMinute(t *testing.T) {
	minute := time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC)
	received := minute.Add(time.Minute - 5*time.Millisecond)
	detected := received.Add(20 * time.Millisecond)
	w, s := testWorker(t, detected)
	quote := func(stamp, arrival time.Time, p int64) {
		t.Helper()
		if err := w.Live(t.Context(), []stream.Tick{{Symbol: "BTC/USD", Price: decimal.NewFromInt(p), Timestamp: stamp, ReceivedAt: arrival}}); err != nil {
			t.Fatal(err)
		}
	}
	quote(minute.Add(-time.Minute), received, 500)
	quote(minute, received, 101)
	quote(minute, minute.Add(time.Minute), 99)
	quote(minute.Add(time.Minute), detected, 102)
	w.Close()
	if len(s.alerts) != 1 || s.alerts[0].TriggeredAt != minute || s.alerts[0].DetectedAt != detected || s.state["BTC/USD"].Timestamp != minute.Add(time.Minute) {
		t.Fatalf("quote lost, replayed or timestamp changed: %+v", s.alerts)
	}
	if len(s.rows) != 1 || !s.rows[0].Open.Equal(decimal.NewFromInt(101)) || !s.rows[0].Close.Equal(decimal.NewFromInt(99)) {
		t.Fatal("correction must update only the candle, without rearming a price rule")
	}
}

func TestWebSocketRearmKeepsProviderTime(t *testing.T) {
	event := time.Date(2026, 12, 12, 13, 0, 17, 0, time.UTC)
	detected := event.Add(5 * time.Second)
	w, s := testWorker(t, detected)
	for i, price := range []int64{101, 99, 102} {
		quote := stream.Tick{
			Symbol: "BTC/USD", Price: decimal.NewFromInt(price),
			Timestamp: event, ReceivedAt: event.Add(time.Duration(i+1) * time.Second),
		}
		if err := w.Live(t.Context(), []stream.Tick{quote}); err != nil {
			t.Fatal(err)
		}
	}
	w.Close()
	if len(s.alerts) != 2 {
		t.Fatalf("expected two firings within one provider second, got %d", len(s.alerts))
	}
	for _, alert := range s.alerts {
		if !alert.TriggeredAt.Equal(event) || !alert.DetectedAt.Equal(detected) {
			t.Fatalf("unexpected event or detection time: %+v", alert)
		}
	}
}

func TestEvalUsesSuppliedTimestamp(t *testing.T) {
	stamp := time.Date(2023, 10, 5, 6, 31, 7, 123456789, time.UTC)
	detected := stamp.AddDate(3, 0, 0)
	w, s := testWorker(t, detected)
	defer w.Close()
	quote := stream.Tick{Symbol: "EVAL:A", Price: decimal.NewFromInt(101), Timestamp: stamp}
	if err := w.Process(t.Context(), []stream.Tick{quote}); err != nil {
		t.Fatal(err)
	}
	if len(s.alerts) != 1 || s.alerts[0].TriggeredAt != stamp || s.alerts[0].DetectedAt != detected || s.state[quote.Symbol].Timestamp != stamp {
		t.Fatalf("incorrect timestamps: %+v", s.alerts)
	}
	quote.Timestamp = stamp.Add(-time.Nanosecond)
	if err := w.Process(t.Context(), []stream.Tick{quote}); !errors.Is(err, stream.ErrOrder) {
		t.Fatal(err)
	}
}

func TestLiveQuoteAfterEvalInSameMinute(t *testing.T) {
	minute := time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC)
	w, s := testWorker(t, minute.Add(40*time.Second))
	defer w.Close()
	eval := stream.Tick{Symbol: "EUR/USD", Price: decimal.NewFromInt(99), Timestamp: minute.Add(20 * time.Second)}
	if err := w.Process(t.Context(), []stream.Tick{eval}); err != nil {
		t.Fatal(err)
	}
	quote := stream.Tick{Symbol: eval.Symbol, Price: decimal.NewFromInt(101), Timestamp: minute, ReceivedAt: minute.Add(30 * time.Second)}
	if err := w.Process(t.Context(), []stream.Tick{quote}); err != nil {
		t.Fatal(err)
	}
	if len(s.alerts) != 1 || s.alerts[0].TriggeredAt != quote.Timestamp || s.state[eval.Symbol].Timestamp != eval.Timestamp {
		t.Fatalf("same minute clock regression: %+v", s.alerts)
	}
	eval.Timestamp = eval.Timestamp.Add(-time.Nanosecond)
	if err := w.Process(t.Context(), []stream.Tick{eval}); !errors.Is(err, stream.ErrOrder) {
		t.Fatal(err)
	}
	quote.Timestamp = minute.Add(-time.Minute)
	quote.ReceivedAt = minute.Add(-time.Second)
	if err := w.Process(t.Context(), []stream.Tick{quote}); !errors.Is(err, stream.ErrOrder) {
		t.Fatal(err)
	}
}

func TestCommitBarrierAndRollback(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	w, s := testWorker(t, now)
	defer w.Close()
	entered, release := make(chan struct{}), make(chan struct{})
	s.save = func(ctx context.Context, updates []Update) error {
		close(entered)
		<-release
		return stream.ErrRetry
	}
	ticks := []stream.Tick{{Symbol: "EVAL:A", Timestamp: now, Price: decimal.NewFromInt(101)}}
	result := make(chan error, 1)
	go func() { result <- w.Process(t.Context(), ticks) }()
	<-entered
	select {
	case e := <-result:
		t.Fatalf("acknowledged before commit: %v", e)
	default:
	}
	close(release)
	if err := <-result; !errors.Is(err, stream.ErrRetry) {
		t.Fatal(err)
	}
	s.save = nil
	if err := w.Process(t.Context(), ticks); err != nil || len(s.alerts) != 1 {
		t.Fatalf("lost firing after rollback: %v, %v", err, s.alerts)
	}
}

func TestWriterBatching(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, s := testWorker(t, time.Now().UTC())
		defer w.Close()
		quote := stream.Tick{Symbol: "BTC/USD", Timestamp: time.Now().UTC().Truncate(time.Minute), ReceivedAt: time.Now().UTC(), Price: decimal.NewFromInt(10)}
		for range maxBatch - 1 {
			if err := w.Live(t.Context(), []stream.Tick{quote}); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		if s.commits != 0 {
			t.Fatal("premature flush")
		}
		if err := w.Live(t.Context(), []stream.Tick{quote}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if s.commits != 1 || len(s.state) != 1 {
			t.Fatal("size threshold did not flush one state")
		}
		for _, p := range []int64{101, 99, 102} {
			quote.Price = decimal.NewFromInt(p)
			if err := w.Live(t.Context(), []stream.Tick{quote}); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		if s.commits != 2 || len(s.alerts) != 2 || !s.state[quote.Symbol].Price.Equal(quote.Price) {
			t.Fatal("timer failed to coalesce state or dropped alerts")
		}
	})
}

func TestRemovingLastRuleFlushesPendingLiveState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		at := time.Now().UTC()
		w, s := testWorker(t, at)
		defer w.Close()
		quote := recoveryQuote(at, 101)
		if err := w.Live(t.Context(), []stream.Tick{quote}); err != nil {
			t.Fatal(err)
		}
		w.Reload([]string{"rule"}, nil)
		if s.commits != 1 || len(s.alerts) != 1 {
			t.Fatal("last route did not save its pending quote")
		}
		late := stream.Tick{Symbol: quote.Symbol, Price: quote.Price, Timestamp: at.Add(-time.Second)}
		if err := w.Process(t.Context(), []stream.Tick{late}); !errors.Is(err, stream.ErrOrder) {
			t.Fatalf("missing timestamp after closing route: %v", err)
		}
	})
}
