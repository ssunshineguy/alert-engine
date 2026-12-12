package feed

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shopspring/decimal"
	"golang.org/x/net/websocket"

	"alert-engine/backend/stream_worker/internal/stream"
)

func expectCommand(t *testing.T, ws *websocket.Conn, action, names string) bool {
	t.Helper()
	var msg struct {
		Action string
		Params struct{ Symbols string }
	}
	if err := websocket.JSON.Receive(ws, &msg); err != nil || msg.Action != action || msg.Params.Symbols != names {
		t.Errorf("expected %s %s, received %+v (%v)", action, names, msg, err)
		return false
	}
	return true
}

func TestUpdateSubscriptionsInPlace(t *testing.T) {
	t.Parallel()
	// The full sequence must finish before the first periodic refresh.
	ctx, cancel := context.WithTimeout(t.Context(), refresh)
	defer cancel()
	var connections atomic.Int32
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		if err := ws.SetDeadline(time.Now().Add(refresh)); err != nil {
			t.Error(err)
			return
		}
		sendFrame := func(raw string) bool {
			if err := websocket.Message.Send(ws, raw); err != nil {
				t.Error(err)
				return false
			}
			return true
		}
		const price = `{"event":"price","symbol":"A","price":1,"timestamp":1}`
		if connections.Add(1) != 1 {
			t.Error("adding a symbol interrupted the existing subscription")
			return
		}
		if !expectCommand(t, ws, "subscribe", "A,B,RETRY") ||
			!sendFrame(`{"event":"subscribe-status","status":"warning","fails":[{"symbol":"RETRY"}]}`) ||
			!sendFrame(price) || !expectCommand(t, ws, "subscribe", "RETRY") ||
			!sendFrame(price) || !expectCommand(t, ws, "unsubscribe", "B") ||
			!sendFrame(price) || !expectCommand(t, ws, "subscribe", "C") ||
			!sendFrame(price) || !sendFrame(`{"event":"price","symbol":"C","price":2,"timestamp":2}`) {
			return
		}
		<-ctx.Done()
	}))
	defer server.Close()

	changes := make(chan struct{}, 2)
	changes <- struct{}{}
	client := Client{Changes: changes, URL: "ws" + strings.TrimPrefix(server.URL, "http"), Key: "test-only"}
	snapshots := [][]string{
		{"B", "A", "RETRY"},
		{"A", "B", "RETRY", "A", "EVAL:NEW"},
		{"A", "RETRY"},
		{"A", "RETRY", "C"},
	}
	step := 0
	err := client.Run(ctx, func(context.Context) ([]string, error) {
		if len(changes) != 0 {
			t.Fatal("pending changes should be coalesced before reading the snapshot")
		}
		return snapshots[min(step, len(snapshots)-1)], nil
	}, func(_ context.Context, ticks []stream.Tick) error {
		if step == len(snapshots) {
			if len(ticks) != 1 || ticks[0].Symbol != "C" {
				t.Fatal("missing new symbol")
			}
			cancel()
			return nil
		}
		if len(ticks) != 1 || ticks[0].Symbol != "A" {
			t.Fatal("lost original symbol")
		}
		step++
		if step == len(snapshots) {
			return nil
		}
		changes <- struct{}{}
		changes <- struct{}{}
		return nil
	})
	if !errors.Is(err, context.Canceled) || step != len(snapshots) || connections.Load() != 1 {
		t.Fatalf("step %d, connections %d, error %v", step, connections.Load(), err)
	}
}

func TestRun(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var connections atomic.Int32
	const key = "test-only"
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		req := ws.Request()
		if req.Header.Get("X-TD-APIKEY") != key || req.URL.RawQuery != "" {
			t.Error("expected provider authentication via header only")
			return
		}
		if err := ws.SetDeadline(time.Now().Add(8 * time.Second)); err != nil {
			t.Error(err)
			return
		}
		if !expectCommand(t, ws, "subscribe", "BTC/USD,EUR/USD,RETRY") || connections.Add(1) == 1 {
			return
		}
		for _, raw := range []string{
			`{"event":"price","symbol":"EUR/USD","price":0.10000000000000001,"timestamp":1592249566}`,
			`{"event":"price","symbol":"EUR/USD","price":5,"timestamp":1}`,
			`{"event":"subscribe-status","status":"warning","fails":[{"symbol":"RETRY"}]}`,
			`{"event":"price","symbol":"EVAL:A","price":3,"timestamp":1}`,
			`{"event":"price","symbol":"EUR/USD","price":1e99999999,"timestamp":1}`,
			`{"event":"price","symbol":"EUR/USD","timestamp":1}`,
			`{"event":"price","symbol":"EUR/USD","price":19e-1,"timestamp":1592249566}`,
		} {
			if err := websocket.Message.Send(ws, raw); err != nil {
				t.Error(err)
				return
			}
		}
		if !expectCommand(t, ws, "unsubscribe", "EUR/USD") || !expectCommand(t, ws, "subscribe", "GBP/USD,RETRY") {
			return
		}
		if err := websocket.Message.Send(ws, `{"event":"price","symbol":"GBP/USD","price":0,"timestamp":2}`); err != nil {
			t.Error(err)
			return
		}
		<-ctx.Done()
	}))
	defer server.Close()

	var ticks []stream.Tick
	var pending *stream.Tick
	var logs bytes.Buffer
	firstRead := time.Unix(1592249570, 123456789).In(time.FixedZone("test", 3600))
	secondRead := make(chan struct{})
	var frames atomic.Int32
	c := Client{
		URL: "ws" + strings.TrimPrefix(server.URL, "http"), Key: key, Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
		Now: func() time.Time {
			n := frames.Add(1)
			if n == 2 {
				close(secondRead)
			}
			return firstRead.Add(time.Duration(n-1) * time.Second)
		},
	}
	err := c.Run(ctx, func(context.Context) ([]string, error) {
		if len(ticks) >= 3 {
			return []string{"BTC/USD", "GBP/USD", "RETRY"}, nil
		}
		return []string{"EVAL:A", "EUR/USD", "BTC/USD", "BTC/USD", "A,B", "RETRY"}, nil
	}, func(ctx context.Context, batch []stream.Tick) error {
		if _, ok := ctx.Deadline(); !ok || len(batch) != 1 {
			t.Fatal("expected one tick with a processing deadline")
		}
		if pending == nil {
			pending = &batch[0]
			select {
			case <-secondRead:
			case <-ctx.Done():
				t.Fatal("the reader did not timestamp the next frame while delivery was blocked")
			}
			return errors.Join(stream.ErrRetry, errors.New("transient storage failure"))
		}
		if len(ticks) == 0 && (pending.Symbol != batch[0].Symbol || !pending.Price.Equal(batch[0].Price) || pending.Timestamp != batch[0].Timestamp || pending.ReceivedAt != batch[0].ReceivedAt) {
			t.Fatal("received a different quote before retrying the pending quote")
		}
		ticks = append(ticks, batch[0])
		switch len(ticks) {
		case 2:
			return stream.ErrOrder
		case 4:
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || connections.Load() != 2 || pending == nil || len(ticks) != 4 {
		t.Fatalf("run error %v, connections %d, ticks %v", err, connections.Load(), ticks)
	}
	first := ticks[0]
	if first.ReceivedAt != firstRead.UTC() || ticks[1].ReceivedAt != firstRead.UTC().Add(time.Second) {
		t.Fatalf("receipt times changed across queueing or retry: %v, %v", first.ReceivedAt, ticks[1].ReceivedAt)
	}
	if first.Symbol != "EUR/USD" || first.Price.String() != "0.10000000000000001" || !first.Price.GreaterThan(decimal.RequireFromString("0.1")) || first.Timestamp != time.Unix(1592249566, 0).UTC() {
		t.Fatalf("first tick: %+v", first)
	}
	if ticks[1].Timestamp.Unix() != 1 || ticks[2].Timestamp != first.Timestamp || ticks[2].Price.String() != "1.9" || ticks[3].Symbol != "GBP/USD" || !ticks[3].Price.IsZero() {
		t.Fatalf("unexpected sequence: %v", ticks)
	}
	for _, value := range []string{key, "EUR/USD", "ws://", "0.10000000000000001"} {
		if strings.Contains(logs.String(), value) {
			t.Fatal("logs contain authentication, provider, or quote data")
		}
	}
}

func TestNoEvalSubscriptions(t *testing.T) {
	active, err := Client{}.current(t.Context(), func(context.Context) ([]string, error) {
		return []string{"EVAL:A", "EVAL:B"}, nil
	})
	if err != nil || len(active) != 0 {
		t.Fatalf("expected no provider subscriptions, got %v (%v)", active, err)
	}
}

func TestHeartbeatAndCommandLimit(t *testing.T) {
	t.Parallel()
	names := make([]string, 200)
	for i := range names {
		names[i] = strings.Repeat("<", 1024)
	}
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		if err := send(ws, "heartbeat", nil); err != nil {
			t.Error(err)
			return
		}
		if err := sendSymbols(ws, "subscribe", names); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cfg, err := websocket.NewConfig("ws"+strings.TrimPrefix(server.URL, "http"), "http://localhost")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := cfg.DialContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := ws.Close(); err != nil {
			t.Log("server closed after delivering commands")
		}
	}()
	if err := ws.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	ws.MaxPayloadBytes = 1_000_000
	var ping map[string]string
	if err := websocket.JSON.Receive(ws, &ping); err != nil || len(ping) != 1 || ping["action"] != "heartbeat" {
		t.Fatalf("heartbeat: %v (%v)", ping, err)
	}
	var commands []string
	for range 2 {
		var msg struct {
			Action string
			Params struct{ Symbols string }
		}
		if err := websocket.JSON.Receive(ws, &msg); err != nil || msg.Action != "subscribe" {
			t.Fatalf("subscribe: %q (%v)", msg.Action, err)
		}
		commands = append(commands, msg.Params.Symbols)
	}
	if strings.Join(commands, ",") != strings.Join(names, ",") {
		t.Fatal("subscription split lost or duplicated symbols")
	}
}

func TestDeliveryFailures(t *testing.T) {
	stamp := int64(1592249566)
	quote := message{Symbol: "BTC/USD", Timestamp: &stamp, Price: "1.25"}
	t.Run("ambiguous commit", func(t *testing.T) {
		ambiguous := errors.New("commit result unknown")
		calls := 0
		err := quote.deliver(t.Context(), func(context.Context, []stream.Tick) error {
			calls++
			return ambiguous
		})
		if !errors.Is(err, ambiguous) || calls != 1 {
			t.Fatalf("ambiguous failure: %v after %d attempts", err, calls)
		}
	})
	t.Run("cancel during backoff", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			done := make(chan error, 1)
			go func() {
				done <- quote.deliver(ctx, func(context.Context, []stream.Tick) error {
					calls++
					return stream.ErrRetry
				})
			}()
			synctest.Wait()
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) || calls != 1 {
				t.Fatalf("cancellation: %v after %d attempts", err, calls)
			}
		})
	})
	t.Run("bounded retries", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			calls := 0
			err := quote.deliver(t.Context(), func(context.Context, []stream.Tick) error {
				calls++
				if calls > 10 {
					t.Fatal("too many attempts")
				}
				return stream.ErrRetry
			})
			if !errors.Is(err, context.DeadlineExceeded) || calls < 2 || time.Since(start) != 5*time.Second {
				t.Fatalf("retry budget: %v after %d attempts in %v", err, calls, time.Since(start))
			}
		})
	})
}
