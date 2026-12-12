//go:build integration

package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestDailyRefresh(t *testing.T) {
	t.Chdir("../../..")
	dir := filepath.Join(t.TempDir(), "secrets")
	t.Setenv("COMPOSE_PROJECT_NAME", "daily-test-"+strings.ToLower(rand.Text()))
	t.Setenv("DB_SECRET_DIR", dir)
	t.Setenv("PG_HOST_PORT", "0")
	t.Setenv("MAKEFLAGS", "")
	t.Setenv("MAKEOVERRIDES", "")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	command := func(program string, args ...string) string {
		out, err := exec.CommandContext(ctx, program, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", program, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if err := exec.CommandContext(cleanup, "docker", "compose", "-f", "compose.yaml", "down", "-v", "--rmi", "local").Run(); err != nil {
			t.Error(err)
		}
	})
	command("make", "db-migrate")
	host, port, err := net.SplitHostPort(command("docker", "compose", "-f", "compose.yaml", "port", "postgres", "5432"))
	if err != nil || host != "127.0.0.1" {
		t.Fatal("unexpected postgres binding")
	}
	key, err := os.ReadFile(filepath.Join(dir, "rules_worker"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig("host=127.0.0.1 port=" + port + " dbname=alert_engine user=rules_worker sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Password = strings.TrimSpace(string(key))
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal("database unavailable")
	}
	defer func() {
		if err := conn.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	sql := func(q string) {
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	sql(`INSERT INTO alert_engine.t_user(login) VALUES('daily');
 INSERT INTO alert_engine.t_instrument(symbol,name,type,is_active) VALUES('OFF','disabled','stock',false);
 INSERT INTO alert_engine.t_rule(user_id,name,symbols,condition,deleted_dt)
 SELECT id,'daily',symbols,'{"left":{"price":{}},"op":"gt","right":{"value":1}}',deleted FROM alert_engine.t_user
 CROSS JOIN (VALUES(ARRAY['BTC/USD','EVAL:A','OFF'],NULL::timestamptz),(ARRAY['BTC/USD'],NULL),(ARRAY['DEL'],now())) AS rules(symbols,deleted);
 INSERT INTO alert_engine.t_daily_candle(symbol,date,open,high,low,close,indicators)
 VALUES('BTC/USD','2026-09-01',1,1,1,1,'{}'),('BTC/USD','2026-12-10',1,1,1,1,'{"rsi:14":42}');`)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if q.Get("symbol") != "BTC/USD" || q.Get("interval") != "1day" || q.Get("outputsize") != "30" || q.Get("end_date") != "2026-12-11T23:59:59" || r.Header.Get("Authorization") != "apikey fixture" {
			t.Error("wrong request")
		}
		_, _ = fmt.Fprint(w, `{"status":"ok","meta":{"symbol":"BTC/USD","interval":"1day"},"values":[`)
		for i := range 30 {
			if i > 0 {
				_, _ = fmt.Fprint(w, ",")
			}
			_, _ = fmt.Fprintf(w, `{"datetime":"%s","open":"1","high":"2","low":"0","close":"0.10000000000000001"}`, time.Date(2026, 12, 11-i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly))
		}
		_, _ = fmt.Fprint(w, "]}")
	}))
	defer srv.Close()
	job := refresh{source: &provider{endpoint: srv.URL, client: srv.Client(), key: "fixture"}, log: slog.New(slog.NewJSONHandler(io.Discard, nil)), ny: newYork(t)}
	now := time.Date(2026, 12, 12, 0, 5, 0, 0, time.UTC)
	cycle := func() {
		if err := job.cycle(ctx, cfg, now); err != nil {
			t.Fatal(err)
		}
	}
	sql("SELECT pg_advisory_lock(771401724509)")
	cycle()
	if calls.Load() != 0 {
		t.Fatal("parallel fetch")
	}
	sql("SELECT pg_advisory_unlock_all()")
	cycle()
	job.pending = nil
	cycle()
	var ok bool
	err = conn.QueryRow(ctx, `SELECT count(*)=30 AND min(date)='2026-11-12' AND max(date)='2026-12-11'
 AND bool_and(close=0.10000000000000001 AND volume IS NULL)
 AND bool_or(date='2026-12-10' AND indicators='{"rsi:14":42}'::jsonb) FROM alert_engine.t_daily_candle`).Scan(&ok)
	if err != nil || !ok || calls.Load() != 1 {
		t.Fatalf("invalid refresh: %v calls=%d", err, calls.Load())
	}
	sql(`UPDATE alert_engine.t_rule SET symbols=ARRAY['AAA','BBB','CCC','BTC/USD']`)
	var attempts atomic.Int32
	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/exchange_schedule" {
			w.WriteHeader(403)
			return
		}
		n := attempts.Add(1)
		if n == 1 {
			if r.URL.Query().Get("symbol") != "AAA" {
				t.Error("wrong symbol")
			}
			w.WriteHeader(503)
			return
		}
		if r.URL.Query().Get("symbol") != "BBB" {
			t.Error("unexpected retry or request after 429")
		}
		w.WriteHeader(429)
	}))
	defer limited.Close()
	job.source.endpoint = limited.URL
	for _, want := range []int32{2, 3} {
		if err := job.cycle(ctx, cfg, now); !errors.Is(err, errLimit) || attempts.Load() != want {
			t.Fatalf("rate limit: %v, attempts %d", err, attempts.Load())
		}
		now = nextMinute(now)
	}
	sql("UPDATE alert_engine.t_rule SET deleted_dt=now()")
	now = now.Add(24 * time.Hour)
	cycle()
	if err := conn.QueryRow(ctx, "SELECT NOT EXISTS(SELECT FROM alert_engine.t_daily_candle)").Scan(&ok); err != nil || !ok {
		t.Fatalf("unused history remains: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatal("fetched deleted rules")
	}
}
