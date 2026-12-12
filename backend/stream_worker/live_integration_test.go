//go:build integration

package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/net/websocket"

	"alert-engine/backend/stream_worker/internal/stream"
	"alert-engine/backend/stream_worker/internal/stream/controller"
	"alert-engine/backend/stream_worker/internal/stream/feed"
	"alert-engine/backend/stream_worker/internal/stream/repository"
	"alert-engine/backend/stream_worker/internal/stream/worker"
)

func testLiveStream(t *testing.T, api workerAPI, address, passwordFile string, sql func(string)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(api.ctx, 15*time.Second)
	defer cancel()
	host, port, err := net.SplitHostPort(address)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("expected isolated PostgreSQL")
	}
	password, err := os.ReadFile(passwordFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig("host=127.0.0.1 dbname=alert_engine user=rules_worker sslmode=disable port=" + port)
	if err != nil {
		t.Fatal("invalid test configuration")
	}
	cfg.MaxConns = 3
	cfg.ConnConfig.Password = strings.TrimSpace(string(password))
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("cannot create test pool")
	}
	defer pool.Close()
	store := repository.Store{Pool: pool}
	if err := store.Ready(ctx); err != nil {
		t.Fatal("worker role unavailable")
	}

	testBacklogRestart(t, ctx, api, store, sql)

	// Public cases S01–S05 use three instruments with positive prices.
	sql(`INSERT INTO alert_engine.t_user(login) VALUES ('s01'),('s02'),('s03'),('s04'),('s05');
 INSERT INTO alert_engine.t_rule(user_id,mode,name,symbols,condition)
 SELECT id,'stream',login,instruments,expr::jsonb FROM alert_engine.t_user JOIN (VALUES
 ('s01',ARRAY['BTC/USD'],'{"left":{"price":{}},"op":"gt","right":{"value":0}}'),
 ('s02',ARRAY['BTC/USD','EVAL:PAIR'],'{"left":{"price":{}},"op":"lt","right":{"value":0}}'),
 ('s03',ARRAY['BTC/USD'],'{"left":{"price":{}},"op":"crosses_above","right":{"value":0}}'),
 ('s04',ARRAY['ETH/USD'],'{"any":[{"left":{"price":{}},"op":"gt","right":{"value":0}},{"left":{"price":{}},"op":"lt","right":{"value":0}}]}'),
 ('s05',ARRAY['EUR/USD'],'{"left":{"price":{}},"op":"gt","right":{"value":0}}')
 ) v(login,instruments,expr) USING (login);
 INSERT INTO alert_engine.t_rule(user_id,mode,name,symbols,condition)
 SELECT id,'daily','daily price',ARRAY['AAPL'],'{"left":{"price":{}},"op":"gt","right":{"value":0}}'
 FROM alert_engine.t_user WHERE login='s01';`)
	symbols := []string{"BTC/USD", "ETH/USD", "EUR/USD"}
	minute := time.Date(2026, 1, 1, 12, 34, 0, 0, time.UTC)
	receivedAt := minute.Add(59*time.Second + 987654321*time.Nanosecond)
	detectedAt := minute.Add(time.Minute + 3*time.Millisecond)
	provider := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		if err := ws.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Error(err)
			return
		}
		var sub struct {
			Action string
			Params struct{ Symbols string }
		}
		if websocket.JSON.Receive(ws, &sub) != nil || sub.Action != "subscribe" || sub.Params.Symbols != strings.Join(symbols, ",") {
			t.Error("wrong live symbols")
			return
		}
		stale := fmt.Sprintf(`{"event":"price","symbol":"BTC/USD","timestamp":%d,"price":999}`, minute.Add(-time.Minute).Unix())
		if err := websocket.Message.Send(ws, stale); err != nil {
			t.Error(err)
			return
		}
		for _, symbol := range symbols {
			for _, price := range []string{"0.10000000000000001", "10"} {
				frame := fmt.Sprintf(`{"event":"price","symbol":%q,"timestamp":%d,"price":%s}`, symbol, minute.Unix(), price)
				if err := websocket.Message.Send(ws, frame); err != nil {
					t.Error(err)
					return
				}
			}
		}
		<-ctx.Done()
	}))
	defer provider.Close()
	loader := repository.NewLoader(store)
	engine := worker.New(ctx, store, nil, func() time.Time { return detectedAt })
	defer engine.Close()
	engine.Sync = loader.Sync
	listener, finish := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); loader.Run(listener, engine.Reload) }()
	defer func() { finish(); <-done }()
	handler, err := controller.New(engine, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	api.workerURL = srv.URL
	seed := testTick{symbols[2], "0", minute.Add(20 * time.Second)}
	if err := api.submit(200, seed); err != nil {
		t.Fatal(err)
	}
	client := feed.Client{
		URL: "ws" + strings.TrimPrefix(provider.URL, "http"), Key: rand.Text(),
		Now: func() time.Time { return receivedAt },
	}
	feedCtx, stop := context.WithCancel(ctx)
	defer stop()
	var received int
	err = client.Run(feedCtx, engine.Symbols, func(ctx context.Context, ticks []stream.Tick) error {
		if err := engine.Live(ctx, ticks); err != nil {
			return err
		}
		received += len(ticks)
		if received == 7 {
			stop()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || received != 7 {
		t.Fatalf("expected six quotes and one correction, got %d: %v", received, err)
	}
	wait, finishWait := context.WithTimeout(ctx, 3*time.Second)
	defer finishWait()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for {
		var committed int
		err := pool.QueryRow(wait, `SELECT count(DISTINCT a.symbol)
 FROM alert_engine.t_alert a JOIN alert_engine.t_rule r ON r.id=a.rule_id
 JOIN alert_engine.t_stream_state s ON s.symbol=a.symbol
 WHERE r.name IN ('s01','s04','s05') AND s.price=10`).Scan(&committed)
		if err != nil {
			t.Fatal(err)
		}
		if committed == len(symbols) {
			break
		}
		select {
		case <-poll.C:
		case <-wait.Done():
			t.Fatalf("committed WebSocket alerts for %d of %d symbols: %v", committed, len(symbols), wait.Err())
		}
	}
	since := time.Unix(0, 0)
	first := func(symbol string) testTick { return testTick{symbol, "0.10000000000000001", minute} }
	live := api.checkAlerts(t, "s01", since, first(symbols[0]))
	if !live[0].Detected.Equal(detectedAt) {
		t.Fatalf("detection time: got %v, want %v", live[0].Detected, detectedAt)
	}
	api.checkAlerts(t, "s02", since)
	api.checkAlerts(t, "s03", since)
	api.checkAlerts(t, "s04", since, first(symbols[1]))
	api.checkAlerts(t, "s05", since, first(symbols[2]))
	seed.Timestamp = seed.Timestamp.Add(-time.Nanosecond)
	if err := api.submit(400, seed); err != nil {
		t.Fatal(err)
	}
	second := testTick{symbols[0], "-0.10000000000000001", receivedAt.Add(time.Millisecond)}
	synthetic := testTick{"EVAL:PAIR", second.Price, second.Timestamp}
	if err := api.submit(200, second, synthetic, second, synthetic); err != nil {
		t.Fatal(err)
	}
	api.checkAlerts(t, "s01", since, first(symbols[0]))
	mixed := api.checkAlerts(t, "s02", since, second, synthetic)
	if mixed[0].RuleID != mixed[1].RuleID {
		t.Fatal("expected one rule to fire for both symbols")
	}
}
