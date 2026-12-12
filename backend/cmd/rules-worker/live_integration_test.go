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

	"alert-engine/backend/app/stream"
	"alert-engine/backend/app/stream/controller"
	"alert-engine/backend/app/stream/feed"
	"alert-engine/backend/app/stream/repository"
	"alert-engine/backend/app/stream/worker"
)

func testLiveStream(t *testing.T, parent context.Context, address, passwordFile string, sql func(string)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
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

	// Public cases S01–S05 use three instruments with positive prices.
	sql(`INSERT INTO alert_engine.t_user(login) VALUES ('s01'),('s02'),('s03'),('s04'),('s05');
 INSERT INTO alert_engine.t_rule(user_id,name,symbols,condition)
 SELECT id,login,ARRAY[symbol],expr::jsonb FROM alert_engine.t_user JOIN (VALUES
 ('s01','BTC/USD','{"left":{"price":{}},"op":"gt","right":{"value":0}}'),
 ('s02','BTC/USD','{"left":{"price":{}},"op":"lt","right":{"value":0}}'),
 ('s03','BTC/USD','{"left":{"price":{}},"op":"crosses_above","right":{"value":0}}'),
 ('s04','ETH/USD','{"any":[{"left":{"price":{}},"op":"gt","right":{"value":0}},{"left":{"price":{}},"op":"lt","right":{"value":0}}]}'),
 ('s05','EUR/USD','{"left":{"price":{}},"op":"gt","right":{"value":0}}')
 ) v(login,symbol,expr) USING (login);
 INSERT INTO alert_engine.t_rule(user_id,name,symbols,condition)
 SELECT id,'daily',ARRAY['AAPL'],'{"left":{"indicator":{"name":"sma","interval":"1day","time_period":10}},"op":"gt","right":{"value":0}}'
 FROM alert_engine.t_user WHERE login='s01';`)
	symbols := []string{"BTC/USD", "ETH/USD", "EUR/USD"}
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
		for _, symbol := range symbols {
			for i, price := range []string{"0.10000000000000001", "10"} {
				frame := fmt.Sprintf(`{"event":"price","symbol":%q,"timestamp":%d,"price":%s}`, symbol, 1700000000+i, price)
				if err := websocket.Message.Send(ws, frame); err != nil {
					t.Error(err)
					return
				}
			}
		}
		<-ctx.Done()
	}))
	defer provider.Close()
	engine := worker.Worker{Store: store, Now: time.Now}
	token := rand.Text()
	handler, err := controller.New(engine, token, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	api := workerAPI{ctx: parent, baseURL: srv.URL, client: srv.Client(), token: token}
	api.client.Timeout = 5 * time.Second
	client := feed.Client{URL: "ws" + strings.TrimPrefix(provider.URL, "http"), Key: rand.Text()}
	received := 0
	err = client.Run(ctx, store.Symbols, func(ctx context.Context, ticks []stream.Tick) error {
		if err := engine.Process(ctx, ticks); err != nil {
			return err
		}
		received += len(ticks)
		if received == 6 {
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || received != 6 {
		t.Fatalf("expected six committed quotes, got %d: %v", received, err)
	}
	since := time.Unix(0, 0)
	first := func(symbol string) testTick { return testTick{symbol, "0.10000000000000001", time.Unix(1700000000, 0)} }
	api.checkAlerts(t, "s01", since, first(symbols[0]))
	api.checkAlerts(t, "s02", since)
	api.checkAlerts(t, "s03", since)
	api.checkAlerts(t, "s04", since, first(symbols[1]))
	api.checkAlerts(t, "s05", since, first(symbols[2]))
	second := testTick{symbols[0], "10", time.Unix(1700000002, 0)}
	if err := api.submit(token, 200, second); err != nil {
		t.Fatal(err)
	}
	api.checkAlerts(t, "s01", since, first(symbols[0]))
}
