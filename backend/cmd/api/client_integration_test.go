//go:build integration

package main

import (
	"context"
	"log/slog"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	api "alert-engine/backend/api/codegen"
	"alert-engine/backend/app/webapi/controller"
	"alert-engine/backend/app/webapi/repository"
)

func testGeneratedClient(t *testing.T, parent context.Context, address, passwordFile string) {
	t.Helper()
	host, port, err := net.SplitHostPort(address)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("expected a private PostgreSQL address")
	}
	for key, value := range map[string]string{
		"PGSERVICE": "", "PGOPTIONS": "", "PGHOST": host, "PGHOSTADDR": "", "PGPORT": port, "PGDATABASE": "alert_engine", "PGUSER": "api",
		"PGSSLMODE": "disable", "PGPASSWORD_FILE": passwordFile,
	} {
		t.Setenv(key, value)
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	pool, err := openPool(ctx)
	if err != nil {
		t.Fatal("pool setup failed")
	}
	defer pool.Close()
	store := repository.New(pool)
	if err := store.Ready(ctx); err != nil {
		t.Fatal("storage not ready")
	}
	h, err := controller.New(store, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h)
	defer server.Close()
	client, err := api.NewClient(server.URL, api.WithClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	const user = "generated-test"
	login, err := client.LoginUser(ctx, &api.LoginRequest{Login: user}, api.LoginUserParams{})
	if result, ok := login.(*api.LoginResultHeaders); err != nil || !ok || result.Response.UserID != user {
		t.Fatal("login failed")
	}
	instruments, err := client.ListInstruments(ctx, api.ListInstrumentsParams{Q: api.NewOptString("apple"), Limit: api.NewOptInt(2)})
	if result, ok := instruments.(*api.InstrumentListHeaders); err != nil || !ok || len(result.Response.Instruments) != 2 {
		t.Fatal("instrument lookup failed")
	}
	metrics, err := client.ListMetrics(ctx, api.ListMetricsParams{})
	if result, ok := metrics.(*api.MetricListHeaders); err != nil || !ok || len(result.Response.Metrics) != 3 {
		t.Fatal("metric lookup failed")
	}
	var rule api.RuleCreate
	const raw = `{"name":"generated","mode":"daily","symbols":["EVAL:X"],"condition":{"any":[{"all":[{"left":{"value":0.10000000000000001},"op":"gt","right":{"value":0.1}}]},{"news":{}},{"left":{"indicator":{"name":"macd","interval":"1day","output":"macd_hist"}},"op":"gt","right":{"value":1}}]}}`
	if err := rule.UnmarshalJSON([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	created, err := client.CreateRule(ctx, &rule, api.CreateRuleParams{UserID: user})
	result, ok := created.(*api.RuleCreatedHeaders)
	if err != nil || !ok || result.Response.RuleID == "" {
		t.Fatal("rule creation failed")
	}
	entries, err := client.ListRules(ctx, api.ListRulesParams{UserID: user})
	list, ok := entries.(*api.RuleListHeaders)
	if err != nil || !ok || len(list.Response.Rules) != 1 {
		t.Fatal("rule listing failed")
	}
	if mode, set := list.Response.Rules[0].Mode.Get(); !set || mode != api.RuleModeDaily {
		t.Fatal("client and storage lost the selected mode")
	}
	doc, err := list.Response.Rules[0].Condition.MarshalJSON()
	if err != nil || !strings.Contains(string(doc), `"value":0.10000000000000001`) || !strings.Contains(string(doc), `"news":{}`) || !strings.Contains(string(doc), `"output":"macd_hist"`) {
		t.Fatal("client and storage lost condition data")
	}
	params := api.DeleteRuleParams{UserID: user, RuleID: result.Response.RuleID}
	deleted, err := client.DeleteRule(ctx, params)
	if _, ok := deleted.(*api.DeleteRuleNoContent); err != nil || !ok {
		t.Fatal("deletion failed")
	}
	again, err := client.DeleteRule(ctx, params)
	if _, ok := again.(*api.RuleNotFoundHeaders); err != nil || !ok {
		t.Fatal("repeated deletion must return a typed 404")
	}
}
