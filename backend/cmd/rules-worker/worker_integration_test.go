//go:build integration

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type testTick struct {
	Symbol    string      `json:"symbol"`
	Price     json.Number `json:"price"`
	Timestamp time.Time   `json:"timestamp"`
}

type testAlert struct {
	ID        string    `json:"alert_id"`
	RuleID    string    `json:"rule_id"`
	Symbol    string    `json:"symbol"`
	Triggered time.Time `json:"triggered_at"`
	Detected  time.Time `json:"detected_at"`
	Values    struct {
		Price json.RawMessage `json:"price"`
	} `json:"values"`
}

type workerAPI struct {
	ctx       context.Context
	client    *http.Client
	workerURL string
	webURL    string
	token     string
}

func (a workerAPI) request(method, url, token string, body []byte, status int, dest any) error {
	req, err := http.NewRequestWithContext(a.ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("X-Request-ID", "worker-test")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err := errors.Join(readErr, resp.Body.Close()); err != nil {
		return err
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != status || err != nil || media != "application/json" || resp.Header.Get("X-Request-ID") != "worker-test" {
		return fmt.Errorf("%s %s: got HTTP %d (%s), want %d JSON with request ID", method, req.URL.Path, resp.StatusCode, media, status)
	}
	if bytes.Contains(data, []byte(a.token)) {
		return errors.New("bearer exposed in response")
	}
	if status >= 400 {
		var failure struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(data, &failure); err != nil || failure.Error == "" {
			return errors.New("missing error reason")
		}
		return nil
	}
	return json.Unmarshal(data, dest)
}

func (a workerAPI) submit(token string, status int, ticks ...testTick) error {
	data, err := json.Marshal(map[string][]testTick{"ticks": ticks})
	if err != nil {
		return err
	}
	var reply struct {
		Accepted int `json:"accepted"`
	}
	if err := a.request(http.MethodPost, a.workerURL+"/eval/ticks", token, data, status, &reply); err != nil {
		return err
	}
	if status == http.StatusOK && reply.Accepted != len(ticks) {
		return fmt.Errorf("accepted %d of %d ticks", reply.Accepted, len(ticks))
	}
	return nil
}

func (a workerAPI) checkAlerts(t *testing.T, login string, since time.Time, want ...testTick) []testAlert {
	t.Helper()
	var reply struct {
		Alerts []testAlert `json:"alerts"`
	}
	path := "/users/" + login + "/alerts?since=" + since.UTC().Format(time.RFC3339Nano)
	if err := a.request(http.MethodGet, a.webURL+path, "", nil, http.StatusOK, &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Alerts == nil || len(reply.Alerts) != len(want) {
		t.Fatalf("%s: expected an array of %d alerts, got %d", login, len(want), len(reply.Alerts))
	}
	seen := map[string]bool{}
	for i, got := range reply.Alerts {
		if got.ID == "" || seen[got.ID] || got.RuleID == "" || got.Detected.IsZero() || got.Detected.Before(since) {
			t.Fatalf("%s: invalid identity or detection order at alert %d", login, i)
		}
		if got.Symbol != want[i].Symbol || !got.Triggered.Equal(want[i].Timestamp) || string(got.Values.Price) != want[i].Price.String() {
			t.Fatalf("%s: alert %d does not match expected symbol, event time or exact numeric price", login, i)
		}
		seen[got.ID] = true
		since = got.Detected
	}
	return reply.Alerts
}

func TestWorkerStack(t *testing.T) {
	t.Chdir("../../..")
	dir := t.TempDir()
	token := rand.Text()
	t.Setenv("COMPOSE_PROJECT_NAME", "worker-test-"+strings.ToLower(rand.Text()))
	t.Setenv("DB_SECRET_DIR", filepath.Join(dir, "db"))
	t.Setenv("PG_HOST_PORT", "0")
	t.Setenv("WORKER_HOST_PORT", "0")
	t.Setenv("API_HOST_PORT", "0")
	t.Setenv("FRONTEND_HOST_PORT", "0")
	t.Setenv("MAKEFLAGS", "")
	t.Setenv("MAKEOVERRIDES", "")
	for name, value := range map[string]string{"EVAL_TOKEN_FILE": token, "TWELVE_DATA_KEY_FILE": rand.Text()} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(value+"\n"), 0444); err != nil {
			t.Fatal(err)
		}
		t.Setenv(name, path)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	const file = "compose.yaml"
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if err := exec.CommandContext(cleanup, "docker", "compose", "-f", file, "down", "-v", "--rmi", "local").Run(); err != nil {
			t.Error(err)
		}
	})
	run := func(limit time.Duration, input string, program string, args ...string) string {
		t.Helper()
		call, stop := context.WithTimeout(ctx, limit)
		defer stop()
		cmd := exec.CommandContext(call, program, args...)
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.Output()
		if err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				t.Logf("%s", bytes.ReplaceAll(exit.Stderr, []byte(token), []byte("[redacted]")))
			}
			t.Fatalf("%s %v failed: %v", program, args, err)
		}
		return strings.TrimSpace(string(out))
	}
	compose := func(args ...string) string {
		t.Helper()
		return run(30*time.Second, "", "docker", append([]string{"compose", "-f", file}, args...)...)
	}
	sql := func(stmt string) {
		t.Helper()
		run(5*time.Second, "SET statement_timeout='2s';\n"+stmt, "docker", "compose", "-f", file, "exec", "-T", "postgres",
			"psql", "-X", "-w", "-v", "ON_ERROR_STOP=1", "-U", "api", "-d", "alert_engine")
	}
	address := func(service string) string {
		t.Helper()
		addr := compose("port", service, "8080")
		if host, _, err := net.SplitHostPort(addr); err != nil || host != "127.0.0.1" {
			t.Fatalf("expected a loopback port for %s", service)
		}
		return "http://" + addr
	}
	run(2*time.Minute, "", "make", "rules-worker")
	run(2*time.Minute, "", "make", "frontend-up")
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: time.Second}).DialContext}}
	defer client.CloseIdleConnections()
	api := workerAPI{ctx: ctx, client: client, token: token, workerURL: address("rules-worker"), webURL: address("api")}
	frontend := api
	frontend.webURL = address("frontend")
	const threshold = `{"name":"threshold","mode":"stream","symbols":["EVAL:A","EVAL:B"],"condition":{"left":{"price":{}},"op":"gt","right":{"value":100}}}`
	const dailyThreshold = `{"name":"daily threshold","mode":"daily","symbols":["AAPL"],"condition":{"left":{"price":{}},"op":"gt","right":{"value":100}}}`
	var created, daily struct {
		RuleID string `json:"rule_id"`
	}
	if err := frontend.request(http.MethodPost, frontend.webURL+"/users/alice/rules", "", []byte(threshold), http.StatusCreated, &created); err != nil {
		t.Fatal(err)
	}
	if err := frontend.request(http.MethodPost, frontend.webURL+"/users/daily/rules", "", []byte(dailyThreshold), http.StatusCreated, &daily); err != nil {
		t.Fatal(err)
	}
	if created.RuleID == "" || daily.RuleID == "" || created.RuleID == daily.RuleID {
		t.Fatal("expected distinct stream and daily rule IDs")
	}
	sql(`INSERT INTO alert_engine.t_user(login) VALUES ('bob'),('carol');
 INSERT INTO alert_engine.t_rule(user_id,mode,name,symbols,condition)
 SELECT id,'stream','precision',ARRAY['EVAL:C'],'{"left":{"price":{}},"op":"gt","right":{"value":0.1}}'
 FROM alert_engine.t_user WHERE login='bob';
 INSERT INTO alert_engine.t_rule(user_id,mode,name,symbols,condition)
 SELECT id,'stream','crossing',ARRAY['EVAL:B'],'{"left":{"price":{}},"op":"crosses_above","right":{"value":100}}'
 FROM alert_engine.t_user WHERE login='carol';`)

	start := time.Date(2026, 1, 1, 0, 0, 0, 123456700, time.UTC)
	tick := func(symbol, price string, n int) testTick {
		return testTick{"EVAL:" + symbol, json.Number(price), start.Add(time.Duration(n) * time.Nanosecond)}
	}
	send := func(bearer string, status int, ticks ...testTick) {
		t.Helper()
		if err := api.submit(bearer, status, ticks...); err != nil {
			t.Fatal(err)
		}
	}
	since := time.Unix(0, 0)
	send("", 401, tick("A", "105", 9))
	send(rand.Text(), 401, tick("A", "105", 9))
	api.checkAlerts(t, "alice", since)
	a1, a4 := tick("A", "101", 1), tick("A", "103", 4)
	send(token, 200, testTick{"AAPL", json.Number("101"), start}, tick("A", "99", 0), a1, tick("A", "102", 2), tick("A", "98", 3), a4)
	original := api.checkAlerts(t, "alice", since, a1, a4)
	api.checkAlerts(t, "daily", since)
	proxied := frontend.checkAlerts(t, "alice", since, a1, a4)
	for i, alert := range original {
		if proxied[i].ID != alert.ID {
			t.Fatal("frontend and Web API histories disagree")
		}
		if alert.RuleID != created.RuleID {
			t.Fatal("alert does not belong to the rule created through the API")
		}
	}
	api.checkAlerts(t, "alice", original[0].Detected, a1, a4)
	api.checkAlerts(t, "alice", original[1].Detected.Add(time.Nanosecond))
	api.checkAlerts(t, "bob", since)

	send(token, 400, tick("B", "110", 8), tick("A", "99", 6), tick("A", "102", 5))
	api.checkAlerts(t, "alice", since, a1, a4)
	b1, b2 := tick("B", "104", 1), tick("B", "101", 2)
	precise := tick("C", "0.10000000000000001", 1)
	send(token, 200, tick("A", "104", 4), b1, tick("B", "100", 2), tick("C", "0.1", 1), precise)
	api.checkAlerts(t, "bob", since, precise)
	frontend.checkAlerts(t, "bob", since, precise)
	api.checkAlerts(t, "alice", since, a1, a4, b1)
	api.checkAlerts(t, "carol", since)

	compose("kill", "-s", "SIGKILL", "rules-worker")
	compose("start", "--wait", "--wait-timeout", "20", "rules-worker")
	api.workerURL = address("rules-worker")
	send(token, 400, tick("A", "0", 3))
	send(token, 200, tick("A", "104", 4), b2)
	after := api.checkAlerts(t, "alice", since, a1, a4, b1, b2)
	if after[0].ID != original[0].ID || after[1].ID != original[1].ID {
		t.Fatal("committed alerts changed on restart")
	}
	api.checkAlerts(t, "carol", since, b2)

	send(token, 200, tick("A", "100", 5))
	a6 := tick("A", "101", 6)
	results := make(chan error, 4)
	for range cap(results) {
		go func() { results <- api.submit(token, 200, a6) }()
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	api.checkAlerts(t, "alice", since, a1, a4, b1, b2, a6)
	api.checkAlerts(t, "daily", since)
	sql(`UPDATE alert_engine.t_rule SET deleted_dt=now() WHERE name='threshold';
 INSERT INTO alert_engine.t_rule(user_id,mode,name,symbols,condition)
 SELECT id,'stream','replacement',ARRAY['EVAL:A'],'{"all":[{"left":{"price":{}},"op":"gte","right":{"value":110}},
 {"any":[{"left":{"value":120},"op":"gt","right":{"price":{}}}]}]}'
 FROM alert_engine.t_user WHERE login='bob';
 INSERT INTO alert_engine.t_rule(user_id,mode,name,symbols,condition)
 SELECT id,'stream','new crossing',ARRAY['EVAL:A'],'{"left":{"price":{}},"op":"crosses_below","right":{"value":100}}'
 FROM alert_engine.t_user WHERE login='carol';`)
	a8 := tick("A", "110", 8)
	send(token, 200, tick("A", "90", 7), a8)
	api.checkAlerts(t, "alice", since, a1, a4, b1, b2, a6)
	api.checkAlerts(t, "bob", since, precise, a8)
	api.checkAlerts(t, "carol", since, b2)

	checkHealth := func(want string) {
		t.Helper()
		deadline := time.Now().Add(25 * time.Second)
		for compose("ps", "--format", "{{.Health}}", "rules-worker") != want {
			if time.Now().After(deadline) {
				t.Fatalf("worker did not become %s", want)
			}
			time.Sleep(time.Second)
		}
	}
	probe := []string{"exec", "-T", "rules-worker", "/rules-worker", "-healthcheck"}
	compose(probe...)
	compose("stop", "postgres")
	check, stop := context.WithTimeout(ctx, 5*time.Second)
	err := exec.CommandContext(check, "docker", append([]string{"compose", "-f", file}, probe...)...).Run()
	stop()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("expected failed readiness without PostgreSQL: %v", err)
	}
	checkHealth("unhealthy")
	compose("start", "--wait", "--wait-timeout", "20", "postgres")
	checkHealth("healthy")
	compose(probe...)
	api.checkAlerts(t, "bob", since, precise, a8)

	compose("stop", "rules-worker")
	api.checkAlerts(t, "alice", since, a1, a4, b1, b2, a6)
	testLiveStream(t, api, compose("port", "postgres", "5432"), filepath.Join(dir, "db", "rules_worker"), sql)
}
