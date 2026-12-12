//go:build integration

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"uuid"
)

type testAPI struct {
	url    string
	client *http.Client
	ctx    context.Context
}

func (a testAPI) request(t *testing.T, method, path, body string, want int) string {
	t.Helper()
	req, err := http.NewRequestWithContext(a.ctx, method, a.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Request-ID", "api-e2e")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := a.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if closeErr := res.Body.Close(); err != nil || closeErr != nil {
		t.Fatalf("response read: %v, close: %v", err, closeErr)
	}
	if res.StatusCode != want || res.Header.Get("X-Request-ID") != "api-e2e" || len(res.Header.Values("X-Request-ID")) != 1 {
		t.Fatalf("%s %s: got %d, want %d with one request ID", method, path, res.StatusCode, want)
	}
	if want == 204 {
		if len(raw) != 0 {
			t.Fatal("unexpected response body")
		}
	} else if !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") || !json.Valid(raw) {
		t.Fatal("expected JSON response")
	}
	if want >= 400 {
		var problem struct{ Error string }
		if json.Unmarshal(raw, &problem) != nil || problem.Error == "" {
			t.Fatal("missing error reason")
		}
	}
	return string(raw)
}

func TestWebAPI(t *testing.T) {
	t.Chdir("../../..")
	project := "alert-api-test-" + strings.ToLower(rand.Text())
	t.Setenv("COMPOSE_PROJECT_NAME", project)
	secretDir := filepath.Join(t.TempDir(), "secrets")
	t.Setenv("DB_SECRET_DIR", secretDir)
	t.Setenv("API_HOST_PORT", "0")
	t.Setenv("TWELVE_DATA_KEY_FILE", filepath.Join(secretDir, "absent"))
	t.Setenv("API_MARKET_KEY_FILE", "./backend/build/offline")
	t.Setenv("PG_HOST_PORT", "0")
	t.Setenv("MAKEFLAGS", "")
	t.Setenv("MAKEOVERRIDES", "")
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	command := func(input, program string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", program, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		cmd := exec.CommandContext(cleanup, "docker", "compose", "-f", "compose.yaml", "-p", project, "down", "--volumes", "--rmi", "local")
		if err := cmd.Run(); err != nil {
			t.Errorf("isolated stack cleanup: %v", err)
		}
	})
	command("", "make", "api-up")
	sql := func(q string) string {
		t.Helper()
		return command("SET statement_timeout='5s'; "+q, "docker", "compose", "-f", "compose.yaml", "exec", "-T", "postgres",
			"psql", "-X", "-qAt", "-w", "-v", "ON_ERROR_STOP=1", "-U", "api", "-d", "alert_engine")
	}
	if sql("SELECT 1;") != "1" {
		t.Fatal("database not ready")
	}
	address := command("", "docker", "compose", "-f", "compose.yaml", "port", "api", "8080")
	if host, _, err := net.SplitHostPort(address); err != nil || host != "127.0.0.1" {
		t.Fatal("expected isolated API address")
	}
	a := testAPI{ctx: ctx, url: "http://" + address, client: &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{
		DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext, ResponseHeaderTimeout: 13 * time.Second,
	}}}
	defer a.client.CloseIdleConnections()

	t.Run("catalogs", func(t *testing.T) {
		if a.request(t, "GET", "/instruments", "", 200) != `{"instruments":[]}` || a.request(t, "GET", "/metrics", "", 200) != `{"metrics":[]}` {
			t.Fatal("new catalogs must be empty")
		}
		sql(`INSERT INTO alert_engine.t_instrument(symbol,name,type,is_active) VALUES
  ('AAPL','Apple','stock',true),('AAPL.X','Apple X','stock',true),('X','AApl Holdings','stock',true),('PRIVATE','Hidden','stock',false);
  INSERT INTO alert_engine.t_metric(code,name,parameters,is_active) VALUES
  ('price','Price','{}',true), ('avgprice','Average Price','{}',true), ('private','Hidden','{}',false),
  ('sma','Moving average','{"time_period":{"type":"int","default":9,"min_range":1},"series_type":{"type":"string","range":["close","high"],"default":"close"}}',true);`)
		all := a.request(t, "GET", "/instruments", "", 200)
		if strings.Contains(all, "PRIVATE") || strings.Count(all, `"symbol"`) != 3 {
			t.Fatal("wrong active instruments")
		}
		if got := a.request(t, "GET", "/instruments?q=aApL&limit=1", "", 200); got != `{"instruments":[{"symbol":"AAPL","name":"Apple","type":"stock"}]}` {
			t.Fatal("exact match must rank first")
		}
		if got := a.request(t, "GET", "/instruments?q=%25", "", 200); got != `{"instruments":[]}` {
			t.Fatal("percent is a literal")
		}
		if got := a.request(t, "GET", "/instruments?q=hold", "", 200); !strings.Contains(got, `"symbol":"X"`) {
			t.Fatal("name search")
		}
		sql(`INSERT INTO alert_engine.t_instrument(symbol,name,type) VALUES
 ('EVAL:A','Test','synthetic'), ('X,B','Test','stock'), ('ZZ','Test','stock');
 INSERT INTO alert_engine.t_metric(code,name,parameters,is_active) VALUES
 ('volume','Volume','{}',true), ('intraday','Minutes','{"interval":{"type":"string","range":["1min"]}}',true);`)
		for _, mode := range []string{"daily", "stream", "news"} {
			got := a.request(t, "GET", "/instruments?q=test&limit=1&mode="+mode, "", 200)
			want := "ZZ"
			if mode == "stream" {
				want = "EVAL:A"
			}
			if !strings.Contains(got, `"symbol":"`+want+`"`) {
				t.Fatalf("%s instruments: %s", mode, got)
			}
		}
		if got := a.request(t, "GET", "/metrics?mode=stream", "", 200); strings.Count(got, `"code":`) != 2 ||
			!strings.Contains(got, `"code":"price"`) || !strings.Contains(got, `"code":"sma"`) ||
			!strings.Contains(got, `"options":["1min","5min","1h"]`) || !strings.Contains(got, `"default":14`) || strings.Contains(got, "high") {
			t.Fatal(got)
		}
		if got := a.request(t, "GET", "/metrics?mode=daily", "", 200); !strings.Contains(got, `"options":["1day"]`) || strings.Contains(got, "1min") || strings.Contains(got, "volume") {
			t.Fatal(got)
		}
		sql("DELETE FROM alert_engine.t_metric WHERE code IN ('intraday','volume');")
		metrics := a.request(t, "GET", "/metrics", "", 200)
		for _, part := range []string{`"parameters":{}`, `"type":"integer"`, `"default":9`, `"min":1`, `"options":["close","high"]`, `"interval"`} {
			if !strings.Contains(metrics, part) {
				t.Fatalf("missing metric metadata %s", part)
			}
		}
		if !strings.Contains(metrics, `"code":"avgprice","name":"Average Price","parameters":{"interval":`) {
			t.Fatal("indicator without extra options must include interval")
		}
		if strings.Contains(metrics, "private") {
			t.Fatal("inactive metric returned")
		}
	})

	t.Run("login and rule lifecycle", func(t *testing.T) {
		const login = `{"login":"alice"}`
		var identity string
		for i := range 2 {
			if a.request(t, "POST", "/login", login, 200) != `{"user_id":"alice"}` {
				t.Fatal("unexpected user")
			}
			row := sql("SELECT id,create_dt FROM alert_engine.t_user WHERE login='alice';")
			if row == "" || strings.Contains(row, "\n") || (i > 0 && row != identity) {
				t.Fatal("login must persist the same user")
			}
			identity = row
		}
		a.request(t, "POST", "/login", `{"login":"  "}`, 400)
		const history = "/users/alice/alerts?since=2026-01-01T00:00:00Z"
		if strings.TrimSpace(a.request(t, "GET", history, "", 200)) != `{"alerts":[]}` {
			t.Fatal("expected empty alert history")
		}
		a.request(t, "GET", "/users/alice/alerts", "", 400)
		const rules = "/users/alice/rules"
		const other = "/users/bob/rules"
		if a.request(t, "GET", other, "", 200) != `{"rules":[]}` {
			t.Fatal("fresh user must see an empty list")
		}
		const raw = `{"symbols":["AAPL","EUR/USD"],"name":"test","condition":{"all":[{"any":[{"left":{"price":{}},"op":"gte","right":{"value":0.10000000000000001}},{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":14,"series_type":"close"}},"op":"lt","right":{"value":0}}]}]}}`
		a.request(t, "POST", rules, strings.Replace(raw, "1day", "2min", 1), 400)
		for _, unsupported := range []string{
			strings.Replace(strings.Replace(raw, "1day", "5min", 1), "close", "high", 1),
			strings.Replace(raw, `"value":0}`, `"field":"earnings..0.eps_actual"}`, 1),
			strings.Replace(strings.Replace(raw, "1day", "5min", 1), `"value":0}`, `"field":"earnings.earnings.0.eps_actual"}`, 1),
			strings.Replace(raw, `"any":[`, `"any":[{"news":{}},`, 1),
		} {
			a.request(t, "POST", rules, unsupported, 400)
		}
		mixed := strings.Replace(raw, `"price":{}`, `"indicator":{"name":"sma","interval":"5min"}`, 1)
		for _, prefix := range []string{"", `"mode":"daily",`, `"mode":"stream",`} {
			if got := a.request(t, "POST", rules, "{"+prefix+mixed[1:], 400); !strings.Contains(got, "mix") {
				t.Fatal(got)
			}
		}
		if got := a.request(t, "GET", rules, "", 200); got != `{"rules":[]}` {
			t.Fatal("unsupported rule was persisted")
		}
		res := a.request(t, "POST", rules, raw, 201)
		var created struct {
			ID string `json:"rule_id"`
		}
		if err := json.Unmarshal([]byte(res), &created); err != nil {
			t.Fatal(err)
		}
		if _, err := uuid.Parse(created.ID); err != nil {
			t.Fatal("missing rule ID")
		}
		a.request(t, "POST", "/login", login, 200)
		if a.request(t, "GET", other, "", 200) != `{"rules":[]}` {
			t.Fatal("rule visible to another user")
		}
		a.request(t, "GET", other+"/"+created.ID+"/backtest?days=30", "", 404)
		a.request(t, "GET", rules+"/invalid-id/backtest?days=30", "", 404)
		a.request(t, "GET", rules+"/"+created.ID+"/backtest?days=0", "", 400)
		a.request(t, "DELETE", other+"/"+created.ID, "", 404)
		a.request(t, "DELETE", rules+"/invalid-id", "", 404)
		list := a.request(t, "GET", rules, "", 200)
		for _, expected := range []string{created.ID, `"mode":"daily"`, `"value":0.10000000000000001`, `"value":0`, `"series_type":"close"`, `"all":[{"any":[`, `"symbols":["AAPL","EUR/USD"]`} {
			if !strings.Contains(list, expected) {
				t.Fatalf("rule lost %s", expected)
			}
		}
		a.request(t, "DELETE", rules+"/"+created.ID, "", 204)
		a.request(t, "GET", rules+"/"+created.ID+"/backtest?days=30", "", 404)
		a.request(t, "DELETE", rules+"/"+created.ID, "", 404)
		if a.request(t, "GET", rules, "", 200) != `{"rules":[]}` {
			t.Fatal("soft-deleted rule is visible")
		}
		if sql("SELECT count(*) FROM alert_engine.t_rule WHERE deleted_dt IS NOT NULL;") != "1" {
			t.Fatal("missing soft deletion")
		}
	})

	t.Run("persist inferred modes and isolate indicator maps", func(t *testing.T) {
		const path = "/users/inferred/rules"
		a.request(t, "POST", path, `{"name":"price","symbols":["AAPL"],"condition":{"left":{"price":{}},"op":"gte","right":{"value":100}}}`, 201)
		a.request(t, "POST", path, `{"name":"rsi","symbols":["AAPL"],"condition":{"left":{"indicator":{"name":"rsi","interval":"1day"}},"op":"gt","right":{"value":50}}}`, 201)
		a.request(t, "POST", path, `{"name":"macd","symbols":["EVAL:ABC"],"condition":{"left":{"indicator":{"name":"macd","interval":"1h","output":"macd_hist","fast_period":8}},"op":"gt","right":{"value":0}}}`, 201)
		if got := sql(`SELECT r.name,r.mode FROM alert_engine.t_rule r JOIN alert_engine.t_user u ON u.id=r.user_id
  WHERE u.login='inferred' ORDER BY r.name`); got != "macd|stream\nprice|stream\nrsi|daily" {
			t.Fatalf("unexpected stored modes: %q", got)
		}
		sql(`INSERT INTO alert_engine.t_alert(rule_id,symbol,triggered_dt,triggered_extra_ns,detected_dt,price,indicators)
  SELECT r.id,'AAPL',x.dt,0,x.dt,100,x.values_json::jsonb
  FROM alert_engine.t_rule r JOIN alert_engine.t_user u ON u.id=r.user_id CROSS JOIN (VALUES
    ('2026-12-01 20:00:00Z'::timestamptz, '{"sma":0.10000000000000001}'),
    ('2026-12-02 20:00:00Z'::timestamptz, '{"rsi":55}'),
    ('2026-12-03 20:00:00Z'::timestamptz, NULL)
  ) AS x(dt,values_json) WHERE u.login='inferred' AND r.name='rsi';`)
		var rules struct{ Rules []struct{ Name, Mode string } }
		got := a.request(t, "GET", path, "", 200)
		if json.Unmarshal([]byte(got), &rules) != nil || len(rules.Rules) != 3 || !strings.Contains(got, `"interval":"1h"`) ||
			!strings.Contains(got, `"output":"macd_hist"`) || !strings.Contains(got, `"fast_period":8`) {
			t.Fatal("missing saved rules or intraday parameters")
		}
		want := map[string]string{"rsi": "daily", "price": "stream", "macd": "stream"}
		for _, rule := range rules.Rules {
			if mode, ok := want[rule.Name]; !ok || rule.Mode != mode {
				t.Fatalf("unexpected mode %q for %s", rule.Mode, rule.Name)
			}
			delete(want, rule.Name)
		}
		var history struct {
			Alerts []struct{ Values map[string]json.RawMessage }
		}
		got = a.request(t, "GET", "/users/inferred/alerts?since=2026-12-01T00:00:00Z", "", 200)
		if json.Unmarshal([]byte(got), &history) != nil || len(history.Alerts) != 3 {
			t.Fatal("expected three alerts")
		}
		first, second, last := history.Alerts[0].Values, history.Alerts[1].Values, history.Alerts[2].Values
		if len(first) != 2 || string(first["sma"]) != "0.10000000000000001" ||
			len(second) != 2 || string(second["rsi"]) != "55" || len(last) != 1 || string(last["price"]) != "100" {
			t.Fatal("indicators must not leak between firings")
		}
	})

	t.Run("closed daily candle backtests", func(t *testing.T) {
		testBacktest(t, a, sql)
	})

	t.Run("generated client and application pool", func(t *testing.T) {
		pgAddr := command("", "docker", "compose", "-f", "compose.yaml", "port", "postgres", "5432")
		testGeneratedClient(t, ctx, pgAddr, filepath.Join(secretDir, "api"))
	})

	t.Run("parallel first use", func(t *testing.T) {
		const body = `{"name":"first","symbols":["EVAL:NEW"],"condition":{"left":{"price":{}},"op":"gt","right":{"value":0.1}}}`
		for i := range 10 {
			t.Run(fmt.Sprintf("create-%d", i), func(t *testing.T) {
				t.Parallel()
				a.request(t, "POST", "/users/shared/rules", body, 201)
			})
		}
		t.Cleanup(func() {
			if sql(`SELECT count(DISTINCT user_id),count(*) FROM alert_engine.t_rule r JOIN alert_engine.t_user u ON r.user_id=u.id WHERE u.login='shared';`) != "1|10" {
				t.Error("expected ten rules and one owner")
			}
		})
	})
	a.request(t, "GET", "/health/ready", "", 404)
	a.request(t, "POST", "/eval/ticks", `{"ticks":[]}`, 404)
	t.Run("news", func(t *testing.T) {
		testNews(t, a, sql, secretDir, command("", "docker", "compose", "-f", "compose.yaml", "port", "postgres", "5432"))
	})
	t.Run("indicator outputs", func(t *testing.T) { testOutputs(t, a, sql) })
	command("", "docker", "compose", "-f", "compose.yaml", "stop", "-t", "5", "postgres")
	a.request(t, "GET", "/metrics", "", 503)
	a.request(t, "GET", "/users/alice/alerts?since=2026-01-01T00:00:00Z", "", 503)
	command("", "docker", "compose", "-f", "compose.yaml", "up", "--wait", "--wait-timeout", "40", "postgres")
	if got := a.request(t, "GET", "/users/shared/rules", "", 200); strings.Count(got, `"rule_id"`) != 10 {
		t.Fatal("rules lost on database restart")
	}
}
