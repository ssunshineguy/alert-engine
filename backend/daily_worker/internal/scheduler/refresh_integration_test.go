//go:build integration

package scheduler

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
	"github.com/jackc/pgx/v5/pgxpool"

	"alert-engine/backend/api/repository"
	"alert-engine/backend/api/webapi"
	"alert-engine/backend/library/condition"
	"alert-engine/backend/library/daily"
)

func TestDailyRefresh(t *testing.T) {
	t.Chdir("../../../..")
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
 INSERT INTO alert_engine.t_rule(user_id,name,symbols,condition,mode,create_dt,deleted_dt)
 SELECT id,name,symbols,'{"left":{"price":{}},"op":"gt","right":{"value":0.1}}',mode,'2026-12-10 12:00Z',deleted
 FROM alert_engine.t_user CROSS JOIN (VALUES
 ('daily',ARRAY['BTC/USD','OFF'],'daily',NULL::timestamptz),
 ('tick only',ARRAY['BTC/USD','STREAM/USD','EVAL:A'],'stream',NULL),
 ('deleted',ARRAY['DEL'],'daily','2026-12-11 00:00Z')
 ) rules(name,symbols,mode,deleted);
 INSERT INTO alert_engine.t_daily_candle(symbol,date,open,high,low,close,indicators)
 VALUES('BTC/USD','2026-09-01',1,1,1,1,'{}'),('BTC/USD','2026-12-10',1,1,1,1,'{"rsi:14":42}');`)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if q.Get("symbol") != "BTC/USD" || q.Get("interval") != "1day" || q.Get("outputsize") != "31" || q.Get("end_date") != "2026-12-11T23:59:59" || r.Header.Get("Authorization") != "apikey fixture" {
			t.Error("wrong request")
		}
		_, _ = fmt.Fprint(w, `{"status":"ok","meta":{"symbol":"BTC/USD","interval":"1day"},"values":[`)
		for i := range 31 {
			if i > 0 {
				_, _ = fmt.Fprint(w, ",")
			}
			price := "0.10000000000000001"
			if i == 30 {
				price = "0.1"
			}
			_, _ = fmt.Fprintf(w, `{"datetime":"%s","open":"1","high":"2","low":"0","close":"%s"}`, time.Date(2026, 12, 11-i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly), price)
		}
		_, _ = fmt.Fprint(w, "]}")
	}))
	defer srv.Close()
	pc, err := pgxpool.ParseConfig("")
	if err != nil {
		t.Fatal(err)
	}
	pc.ConnConfig = cfg.Copy()
	pc.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	job := refresh{source: &provider{pool: pool, endpoint: srv.URL, client: srv.Client(), key: "fixture"}, log: slog.New(slog.NewJSONHandler(io.Discard, nil)), ny: newYork(t)}
	rules, err := (store{conn, job.log}).dailyRules(ctx, false)
	if err != nil || len(rules["BTC/USD"]) != 1 || len(rules["OFF"]) != 1 || rules["BTC/USD"][0].rule == nil || rules["BTC/USD"][0].rule != rules["OFF"][0].rule {
		t.Fatalf("expected one compiled condition across both symbols: %v", err)
	}
	now := time.Date(2026, 12, 12, 0, 5, 0, 0, time.UTC)
	cycle := func() {
		if err := job.refreshRules(ctx, cfg, now, false); err != nil {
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
	err = conn.QueryRow(ctx, `SELECT count(*)=31 AND min(date)='2026-11-11' AND max(date)='2026-12-11'
 AND bool_and(close=CASE WHEN date='2026-11-11' THEN 0.1 ELSE 0.10000000000000001 END AND volume IS NULL)
 AND bool_or(date='2026-12-10' AND indicators='{}'::jsonb) FROM alert_engine.t_daily_candle`).Scan(&ok)
	if err != nil || !ok || calls.Load() != 1 {
		t.Fatalf("invalid refresh: %v calls=%d", err, calls.Load())
	}
	cross, err := condition.CompileDaily([]byte(`{"left":{"price":{}},"op":"crosses_above","right":{"value":0.1}}`))
	if err != nil {
		t.Fatal(err)
	}
	history, err := daily.Load(ctx, conn, "BTC/USD", "2026-12-11", 31, cross, "")
	if err != nil || len(history) != 31 {
		t.Fatalf("expected a full crossing window without a market key, got %d candles: %v", len(history), err)
	}
	firings, _ := daily.Evaluate(cross, history, 1, false)
	if len(firings) != 1 || firings[0].Date != "2026-11-12" {
		t.Fatalf("expected a crossing on the first day of the backtest, got %v", firings)
	}
	testDailyFiring(t, ctx, conn, job.log, cycle)
	if calls.Load() != 1 {
		t.Fatal("fetched fresh candles again")
	}
	testParallelSymbols(t, ctx, job, cfg, conn)
	sql(`UPDATE alert_engine.t_rule SET symbols=ARRAY['AAA','BBB','BTC/USD']`)
	firstFailed := make(chan struct{})
	var attempts atomic.Int32
	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/exchange_schedule" {
			w.WriteHeader(403)
			return
		}
		attempts.Add(1)
		switch r.URL.Query().Get("symbol") {
		case "AAA":
			if attempts.Load() > 2 {
				t.Error("early retry")
				w.WriteHeader(503)
				return
			}
			w.WriteHeader(503)
			close(firstFailed)
			return
		case "BBB":
			select {
			case <-firstFailed:
			case <-r.Context().Done():
				return
			}
		default:
			t.Error("unexpected symbol")
		}
		w.WriteHeader(429)
	}))
	defer limited.Close()
	job.source.endpoint = limited.URL
	for _, want := range []int32{2, 3} {
		if err := job.refreshRules(ctx, cfg, now, false); !errors.Is(err, errLimit) || attempts.Load() != want {
			t.Fatalf("rate limit: %v, attempts %d", err, attempts.Load())
		}
		if err := conn.QueryRow(ctx, "SELECT used=610 FROM alert_engine.t_market_budget WHERE id=1").Scan(&ok); err != nil || !ok {
			t.Fatalf("provider 429 did not exhaust shared budget: %v", err)
		}
		// Freeze the exhausted budget across a real minute boundary during the retry.
		sql("UPDATE alert_engine.t_market_budget SET minute_dt=date_trunc('minute',clock_timestamp())+make_interval(mins=>1)")
		if err := job.refreshRules(ctx, cfg, now, false); !errors.Is(err, errLimit) || attempts.Load() != want {
			t.Fatalf("provider retried before credit reset: %v, attempts %d", err, attempts.Load())
		}
		sql("DELETE FROM alert_engine.t_market_budget")
		now = nextMinute(now)
	}
	sql("UPDATE alert_engine.t_rule SET deleted_dt=greatest(now(),create_dt)")
	now = now.Add(24 * time.Hour)
	cycle()
	if err := conn.QueryRow(ctx, "SELECT NOT EXISTS(SELECT FROM alert_engine.t_daily_candle)").Scan(&ok); err != nil || !ok {
		t.Fatalf("unused history remains: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatal("fetched deleted rules")
	}
	testWake(t, ctx, job, cfg, conn)

}

func testDailyFiring(t *testing.T, ctx context.Context, conn *pgx.Conn, log *slog.Logger, cycle func()) {
	t.Helper()
	assert := func(query string) {
		t.Helper()
		var ok bool
		if err := conn.QueryRow(ctx, query).Scan(&ok); err != nil || !ok {
			t.Fatalf("daily invariant failed: %s (%v)", query, err)
		}
	}
	assert(`SELECT count(*)=1 AND bool_and(symbol='BTC/USD' AND price=0.10000000000000001
 AND triggered_dt='2026-12-10 00:00Z') FROM alert_engine.t_alert`)
	assert(`SELECT count(*)=1 AND bool_and(date='2026-12-11' AND matched) FROM alert_engine.t_daily_state`)
	_, err := conn.Exec(ctx, `
 INSERT INTO alert_engine.t_fundamental(symbol,endpoint,payload,fetched_dt)
 VALUES('BTC/USD','earnings','{"earnings":[{"eps_actual":1.25}]}',now());
 UPDATE alert_engine.t_daily_candle SET
 close=CASE WHEN date IN ('2026-12-08','2026-12-10') THEN 0.1 ELSE close END,
 indicators=jsonb_build_object('rsi?time_period=14',CASE WHEN date='2026-12-10' THEN 55 ELSE 32 END);
 INSERT INTO alert_engine.t_rule(user_id,name,symbols,condition,mode,create_dt)
 SELECT id,name,ARRAY['BTC/USD','BTC/USD'],rule::jsonb,mode,'2026-12-09 00:00Z'
 FROM alert_engine.t_user CROSS JOIN (VALUES
 ('cross','daily','{"left":{"price":{}},"op":"crosses_above","right":{"value":0.1}}'),
 ('rsi','daily','{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":14}},"op":"lt","right":{"value":40}}'),
 ('disabled','stream','{"left":{"price":{}},"op":"gt","right":{"value":0}}'),
 ('resumed','daily','{"left":{"price":{}},"op":"gt","right":{"value":0.1}}'),
 ('after-close','daily','{"left":{"price":{}},"op":"gt","right":{"value":0}}'),
 ('news','daily','{"news":{}}'),
 ('fundamental','daily','{"left":{"field":"earnings.earnings.0.eps_actual"},"op":"gt","right":{"value":0}}'),
 ('never','daily','{"left":{"price":{}},"op":"lt","right":{"value":0}}')
 ) v(name,mode,rule);
 UPDATE alert_engine.t_rule SET create_dt='2026-12-12 00:00Z' WHERE name='after-close';
 INSERT INTO alert_engine.t_daily_state(rule_id,symbol,date,matched)
 SELECT id,'BTC/USD','2026-12-09',true FROM alert_engine.t_rule WHERE name='resumed';`)
	if err != nil {
		t.Fatal(err)
	}
	cycle()
	cycle()
	assert(`SELECT count(*)=7 AND bool_and(s.date='2026-12-11' AND s.matched=(r.name<>'never'))
 FROM alert_engine.t_daily_state s JOIN alert_engine.t_rule r ON r.id=s.rule_id`)
	assert(`SELECT count(*)=8 AND count(*) FILTER(WHERE r.name='fundamental' AND a.indicators='{"earnings.earnings.0.eps_actual":1.25}'::jsonb)=1
 AND count(*) FILTER(WHERE r.name='rsi' AND a.indicators='{"rsi":32}'::jsonb)=2
 AND count(*) FILTER(WHERE r.name='cross' AND a.price=0.10000000000000001 AND a.indicators='{}')=2
 AND count(*) FILTER(WHERE triggered_dt='2026-12-10 00:00Z')=2
 AND count(*) FILTER(WHERE r.name='resumed' AND triggered_dt='2026-12-12 00:00Z')=1
 AND count(*) FILTER(WHERE triggered_dt='2026-12-12 00:00Z')=4
 FROM alert_engine.t_alert a JOIN alert_engine.t_rule r ON r.id=a.rule_id`)
	db := store{conn, log}
	r := dailyRule{last: "2026-12-11"}
	if err := conn.QueryRow(ctx, `SELECT id::text FROM alert_engine.t_rule WHERE name='never'`).Scan(&r.id); err != nil {
		t.Fatal(err)
	}
	alerts := []dailyAlert{{Triggered: time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC), Price: "invalid"}}
	if err := db.commitDaily(ctx, "BTC/USD", r, "2026-12-12", true, alerts); err == nil {
		t.Fatal("invalid price committed")
	}
	assert(`SELECT bool_and(date='2026-12-11') FROM alert_engine.t_daily_state`)
	if _, err := conn.Exec(ctx, `UPDATE alert_engine.t_rule SET deleted_dt='2026-12-12 00:00Z' WHERE name='never'`); err != nil {
		t.Fatal(err)
	}
	alerts[0].Price = "1"
	if err := db.commitDaily(ctx, "BTC/USD", r, "2026-12-12", true, alerts); err != nil {
		t.Fatal(err)
	}
	assert(`SELECT bool_and(date='2026-12-11') FROM alert_engine.t_daily_state`)
	assert(`SELECT count(*)=8 FROM alert_engine.t_alert`)
}

func testWake(t *testing.T, parent context.Context, job refresh, cfg *pgx.ConnConfig, conn *pgx.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	pc, err := pgxpool.ParseConfig("")
	if err != nil {
		t.Fatal(err)
	}
	pc.ConnConfig = cfg.Copy()
	pc.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	wake := make(chan struct{}, 1)
	stopped := make(chan error, 1)
	go func() { stopped <- job.listen(ctx, cfg, wake) }()
	wait := func() {
		t.Helper()
		select {
		case <-wake:
		case err := <-stopped:
			t.Fatalf("listener stopped: %v", err)
		case <-ctx.Done():
			t.Fatal("missing rule notification")
		}
	}
	wait()
	if _, err := conn.Exec(ctx, `INSERT INTO alert_engine.t_daily_candle(symbol,date,open,high,low,close)
 SELECT 'NEW/USD',(now() AT TIME ZONE 'UTC')::date-n,1,2,1,CASE WHEN n=1 THEN 2 ELSE 1 END
 FROM generate_series(1,31) AS n`); err != nil {
		t.Fatal(err)
	}
	api := repository.New(pool)
	id, err := api.CreateRule(ctx, "daily", webapi.Rule{Name: "instant", Mode: "daily", Symbols: []string{"NEW/USD"},
		Condition: []byte(`{"left":{"price":{}},"op":"crosses_above","right":{"value":1}}`)})
	if err != nil {
		t.Fatal(err)
	}
	wait()
	for _, initial := range []bool{true, true, false} {
		if err := job.refreshRules(ctx, cfg, time.Now(), initial); err != nil {
			t.Fatal(err)
		}
		var ok bool
		if err := conn.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(a.triggered_dt=(s.date+1)::timestamp AT TIME ZONE 'UTC'
 AND a.triggered_dt<=r.create_dt AND a.detected_dt>=r.create_dt AND a.price=2 AND s.matched)
 FROM alert_engine.t_rule r JOIN alert_engine.t_alert a ON a.rule_id=r.id
 JOIN alert_engine.t_daily_state s ON s.rule_id=r.id AND s.symbol=a.symbol
 WHERE r.id=$1::text::uuid`, id).Scan(&ok); err != nil || !ok {
			t.Fatalf("expected one initial firing: %v", err)
		}
	}
	cancel()
	if err := <-stopped; !errors.Is(err, context.Canceled) {
		t.Fatalf("listener cancellation: %v", err)
	}
}

// More concurrent HTTP requests than pool slots, with one response held back
// until both other symbols have committed their alerts for the same rule.
func testParallelSymbols(t *testing.T, parent context.Context, job refresh, cfg *pgx.ConnConfig, conn *pgx.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	var id string
	if err := conn.QueryRow(ctx, `INSERT INTO alert_engine.t_rule(user_id,name,symbols,condition,mode,create_dt)
 SELECT id,'parallel',ARRAY['X/USD','Y/USD','Z/USD','X/USD'],
 '{"left":{"price":{}},"op":"gt","right":{"value":1}}','daily','2026-12-12 00:01Z'
 FROM alert_engine.t_user WHERE login='daily' RETURNING id::text`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var arrivals atomic.Int32
	ready := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		symbol := r.URL.Query().Get("symbol")
		if arrivals.Add(1) == 3 {
			close(ready)
		}
		gate := ready
		if symbol == "Z/USD" {
			gate = release
		}
		select {
		case <-ctx.Done():
			return
		case <-gate:
		}
		if _, err := fmt.Fprintf(w, `{"status":"ok","meta":{"symbol":%q,"interval":"1day"},"values":[{"datetime":"2026-12-11","open":"1","high":"2","low":"1","close":"2"}]}`, symbol); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	job.source = &provider{client: srv.Client(), endpoint: srv.URL, key: "fixture", pool: job.source.pool}
	job.pending = nil
	now := time.Date(2026, 12, 12, 0, 5, 0, 0, time.UTC)
	done := make(chan error, 1)
	go func() { defer close(done); done <- job.refreshRules(ctx, cfg, now, true) }()
	defer func() { cancel(); <-done }()
	count := func(want int) {
		t.Helper()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			var total, unique int
			if err := conn.QueryRow(ctx, `SELECT count(*),count(DISTINCT a.symbol)
 FROM alert_engine.t_alert a JOIN alert_engine.t_daily_state s USING(rule_id,symbol)
 JOIN alert_engine.t_daily_candle c ON c.symbol=s.symbol AND c.date=s.date
 WHERE a.rule_id=$1::text::uuid AND s.matched AND a.price=c.close`, id).Scan(&total, &unique); err != nil {
				t.Fatal(err)
			}
			if total != unique || total > want {
				t.Fatalf("expected %d different alerts, got %d for %d symbols", want, total, unique)
			}
			if total == want {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("expected %d committed alerts, got %d", want, total)
			case <-tick.C:
			}
		}
	}
	count(2)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	count(3)
	if arrivals.Load() != 3 {
		t.Fatalf("got %d requests", arrivals.Load())
	}
	db := store{job.source.pool, job.log}
	stale := dailyRule{id: id}
	results := make(chan error, 2)
	for range 2 {
		go func() {
			results <- db.commitDaily(ctx, "X/USD", stale, "2026-12-11", true, []dailyAlert{{Triggered: now, Price: "2"}})
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	count(3)
	if _, err := conn.Exec(ctx, `UPDATE alert_engine.t_rule SET deleted_dt=greatest(now(),create_dt) WHERE id=$1::text::uuid`, id); err != nil {
		t.Fatal(err)
	}
}
