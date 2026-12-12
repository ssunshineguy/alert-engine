//go:build integration

package daily

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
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

	"alert-engine/backend/library/condition"
	"alert-engine/backend/library/marketdata"
)

func dailyDatabase(t *testing.T, ctx context.Context) (*pgx.Conn, *pgx.Conn) {
	t.Helper()
	t.Chdir("../../..")
	dir := filepath.Join(t.TempDir(), "secrets")
	t.Setenv("COMPOSE_PROJECT_NAME", "daily-storage-"+strings.ToLower(rand.Text()))
	t.Setenv("DB_SECRET_DIR", dir)
	t.Setenv("PG_HOST_PORT", "0")
	t.Setenv("MAKEFLAGS", "")
	t.Setenv("MAKEOVERRIDES", "")
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if err := exec.CommandContext(cleanup, "docker", "compose", "-f", "compose.yaml", "down", "--volumes", "--rmi", "local").Run(); err != nil {
			t.Errorf("isolated database cleanup: %v", err)
		}
	})
	if err := exec.CommandContext(ctx, "make", "db-migrate").Run(); err != nil {
		t.Fatalf("database setup: %v", err)
	}
	addr, err := exec.CommandContext(ctx, "docker", "compose", "-f", "compose.yaml", "port", "postgres", "5432").Output()
	if err != nil {
		t.Fatal(err)
	}
	host, port, err := net.SplitHostPort(strings.TrimSpace(string(addr)))
	if err != nil || host != "127.0.0.1" {
		t.Fatal("expected a private PostgreSQL address")
	}
	connect := func(role string) *pgx.Conn {
		t.Helper()
		password, err := os.ReadFile(filepath.Join(dir, role))
		if err != nil {
			t.Fatal("missing test database configuration")
		}
		cfg, err := pgx.ParseConfig("host=127.0.0.1 port=" + port + " dbname=alert_engine sslmode=disable connect_timeout=3 user=" + role)
		if err != nil {
			t.Fatal("invalid test database configuration")
		}
		cfg.Password = strings.TrimSpace(string(password))
		db, err := pgx.ConnectConfig(ctx, cfg)
		if err != nil {
			t.Fatal("cannot connect to test database")
		}
		t.Cleanup(func() {
			cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			if err := db.Close(cleanup); err != nil {
				t.Error(err)
			}
		})
		if err := db.Ping(ctx); err != nil {
			t.Fatal(err)
		}
		return db
	}
	return connect("api"), connect("rules_worker")
}

func TestSharedMarketData(t *testing.T) {
	ctx, cancel := context.WithTimeout(marketdata.WithLogger(t.Context(), slog.New(slog.DiscardHandler)), 3*time.Minute)
	defer cancel()
	api, worker := dailyDatabase(t, ctx)
	const cutoff = "2026-12-11"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Query().Get("symbol") != "XYZ" || r.URL.Query().Get("outputsize") != "2" {
			t.Error("wrong symbol or size")
		}
		field, value := "close", "0.10000000000000001"
		switch r.URL.Path {
		case "/sma":
			if r.URL.Query().Get("time_period") != "2" {
				t.Error("wrong SMA parameters")
			}
			field, value = "sma", "0.1"
		case "/time_series":
		default:
			t.Error("wrong market endpoint")
		}
		if _, err := fmt.Fprintf(w, `{"status":"ok","meta":{"symbol":"XYZ","interval":"1day"},"values":[
   {"datetime":"2026-12-11","%s":"%s"},{"datetime":"2026-12-10","%s":"0.1"}]}`, field, value, field); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	rule, err := condition.CompileDaily([]byte(`{"left":{"price":{}},"op":"crosses_above","right":{"indicator":{"name":"sma","interval":"1day","time_period":2}}}`))
	if err != nil {
		t.Fatal(err)
	}
	source := market{server.Client(), server.URL, "fixture"}
	check := func(conn marketdata.Database, key string, want int32) {
		t.Helper()
		source.key = key
		rows, err := source.load(ctx, conn, "XYZ", cutoff, 2, rule)
		if err != nil || len(rows) != 2 || calls.Load() != want {
			t.Fatalf("expected 2 rows and %d provider calls, got %d and %d: %v", want, len(rows), calls.Load(), err)
		}
		fired, _ := Evaluate(rule, rows, 1, false)
		if len(fired) != 1 || fired[0].Date != cutoff || fired[0].Values["price"].String() != "0.10000000000000001" || fired[0].Values["sma"].String() != "0.1" {
			t.Fatalf("inexact market data: %v", fired)
		}
	}
	// Before the worker has stored candles the backtest uses provider data only.
	check(api, "fixture", 2)
	if _, err := worker.Exec(ctx, `INSERT INTO alert_engine.t_daily_candle(symbol,date,open,high,low,close,indicators)
 VALUES ('XYZ','2026-12-11',1,1,0,0.10000000000000001,'{"other":42}'),
 ('XYZ','2026-12-10',1,1,0,0.1,'{}')`); err != nil {
		t.Fatal(err)
	}
	check(api, "fixture", 3)
	used := func() int {
		t.Helper()
		var n int
		if err := api.QueryRow(ctx, "SELECT used FROM alert_engine.t_market_budget WHERE id=1").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := used()
	check(worker, "", 3)
	if before != used() {
		t.Fatal("stored indicator spent a market credit")
	}
	var ok bool
	if err := api.QueryRow(ctx, `SELECT count(*)=2 AND bool_and(indicators->>'sma?time_period=2'='0.1')
 AND bool_or(date='2026-12-11' AND indicators->>'other'='42')
 FROM alert_engine.t_daily_candle WHERE symbol='XYZ'`).Scan(&ok); err != nil || !ok {
		t.Fatalf("indicator merge failed: %v", err)
	}
	if _, err := worker.Exec(ctx, `UPDATE alert_engine.t_daily_candle SET indicators='{}' WHERE symbol='XYZ' AND date='2026-12-10'`); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(ctx, api, "XYZ", cutoff, 2, rule, ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("used incomplete data: %v", err)
	}
	check(worker, "fixture", 4)
	check(api, "", 4)
	// Retry the assertion only if the database clock actually rolled over during the race.
	for range 2 {
		var minute time.Time
		if err := api.QueryRow(ctx, `UPDATE alert_engine.t_market_budget SET minute_dt=date_trunc('minute',clock_timestamp()),used=609 WHERE id=1 RETURNING minute_dt`).Scan(&minute); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		results := make(chan error, 2)
		for _, db := range []*pgx.Conn{api, worker} {
			go func() { <-start; results <- marketdata.Reserve(ctx, db) }()
		}
		close(start)
		a, b := <-results, <-results
		var same bool
		if err := api.QueryRow(ctx, `SELECT date_trunc('minute',clock_timestamp())=$1::timestamptz`, minute).Scan(&same); err != nil {
			t.Fatal(err)
		}
		if !same {
			continue
		}
		if used() != 610 || !(a == nil && errors.Is(b, marketdata.ErrLimit) || b == nil && errors.Is(a, marketdata.ErrLimit)) {
			t.Fatalf("the last credit must have exactly one winner: %v / %v", a, b)
		}
		if _, err := api.Exec(ctx, `UPDATE alert_engine.t_market_budget SET minute_dt=minute_dt-make_interval(mins=>1)`); err != nil {
			t.Fatal(err)
		}
		if err := marketdata.Reserve(ctx, worker); err != nil || used() != 1 {
			t.Fatalf("minute did not reset the shared budget: %v", err)
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if err := marketdata.Block(canceled, api); err != nil || used() != 610 {
			t.Fatalf("canceled caller failed to persist the market limit: %v", err)
		}
		return
	}
	t.Fatal("could not observe a single minute")
}

type cancelAfterHeaders struct {
	http.RoundTripper
	cancel context.CancelFunc
}

func (c cancelAfterHeaders) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := c.RoundTripper.RoundTrip(req)
	c.cancel()
	return res, err
}

func TestFundamentalCache(t *testing.T) {
	ctx, cancel := context.WithTimeout(marketdata.WithLogger(t.Context(), slog.New(slog.DiscardHandler)), time.Minute)
	defer cancel()
	api, worker := dailyDatabase(t, ctx)
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/earnings" || r.URL.Query().Get("symbol") != "XYZ" || r.Header.Get("Authorization") != "apikey fixture" {
			t.Error("wrong request")
		}
		switch calls.Add(1) {
		case 1:
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		case 2:
			w.WriteHeader(503)
			return
		case 4:
			w.WriteHeader(429)
			return
		}
		if _, err := fmt.Fprint(w, `{"status":"ok","earnings":[{"eps_actual":0.10000000000000001,"surprise_prc":"0"}]}`); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	source := market{server.Client(), server.URL, "fixture"}
	load := func(db marketdata.Database) error {
		values, err := source.fields(ctx, db, "XYZ", []string{"earnings.earnings.0.eps_actual", "earnings.earnings.0.surprise_prc", "earnings.earnings.1.eps_actual"})
		if err == nil && (len(values) != 2 || values["earnings.earnings.0.eps_actual"].String() != "0.10000000000000001" || !values["earnings.earnings.0.surprise_prc"].IsZero()) {
			return errors.New("wrong field values")
		}
		return err
	}
	results := make(chan error, 2)
	go func() { results <- load(api) }()
	select {
	case <-started:
	case err := <-results:
		t.Fatalf("snapshot fetch never started: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	raw, token, claimErr := claimSnapshot(ctx, worker, "XYZ", "earnings")
	go func() { results <- load(worker) }()
	close(release)
	first, second := <-results, <-results
	if claimErr != nil || raw != nil || token != "" {
		t.Fatalf("second client bypassed active lease: %v", claimErr)
	}
	if first != nil || second != nil || calls.Load() != 1 {
		t.Fatalf("concurrent consumers: %v %v, %d calls", first, second, calls.Load())
	}
	expire := func() {
		if _, err := api.Exec(ctx, `UPDATE alert_engine.t_fundamental SET fetched_dt=now()-interval '25 hours',lease_id=uuidv7(),lease_until_dt=now()-interval '1 minute'`); err != nil {
			t.Fatal(err)
		}
	}
	expire()
	if err := load(worker); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("stale fallback: %v", err)
	}
	if err := load(api); err != nil || calls.Load() != 3 {
		t.Fatalf("retry failed: %v", err)
	}
	expire()
	closing, stop := context.WithCancel(ctx)
	defer stop()
	source.client = &http.Client{Transport: cancelAfterHeaders{server.Client().Transport, stop}}
	if _, err := source.snapshot(closing, worker, "XYZ", "earnings"); !errors.Is(err, marketdata.ErrLimit) {
		t.Fatalf("missing quota error: %v", err)
	}
	var used int
	if err := api.QueryRow(ctx, "SELECT used FROM alert_engine.t_market_budget").Scan(&used); err != nil || used != 610 {
		t.Fatalf("unshared limit: %d %v", used, err)
	}
}
