package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"alert-engine/backend/api/webapi"
)

type fakeStore struct {
	Store
	login  func(context.Context, string) error
	create func(context.Context, string, webapi.Rule) (string, error)
}

func (s fakeStore) Login(ctx context.Context, user string) error { return s.login(ctx, user) }
func (s fakeStore) CreateRule(ctx context.Context, user string, r webapi.Rule) (string, error) {
	return s.create(ctx, user, r)
}

func newRouter(t *testing.T, store Store, logs io.Writer) http.Handler {
	t.Helper()
	router, err := New(store, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	return router
}

func TestRejectInvalidInput(t *testing.T) {
	handler := newRouter(t, fakeStore{}, io.Discard)
	const rules = "/users/alice/rules"
	const valid = `{"name":"a","symbols":["AAPL"],"condition":{"left":{"price":{}},"op":"gt","right":{"value":1}}}`
	cases := []struct {
		path, body string
		status     int
		reason     string
	}{
		{"/login", `{"login":" "}`, 400, "login"},
		{"/login", `{"login":"ok","extra":0}`, 400, "login"},
		{"/login", `{"login":3}`, 400, "login"},
		{"/login", `{}`, 400, "login"},
		{"/login", `{"login":"foo"}{}`, 400, "Malformed"},
		{"/login", strings.Repeat("x", maxBodyBytes+1), 413, "MiB"},
		{rules, strings.Replace(valid, "gt", "outside", 1), 400, "op must"},
		{rules, strings.Replace(valid, `"price"`, `"other"`, 1), 400, "left"},
		{rules, strings.Replace(valid, `,"right":{"value":1}`, "", 1), 400, "right"},
		{rules, strings.Replace(valid, `"value":1`, `"value":"1"`, 1), 400, "value"},
		{rules, strings.Replace(valid, `"value":1`, `"value":1e999999999`, 1), 400, "too large"},
		{rules, strings.Replace(valid, `"price":{}`, `"indicator":{"name":"rsi","interval":"13min"}`, 1), 400, "interval"},
		{rules, strings.Replace(valid, `["AAPL"]`, "[]", 1), 400, "symbols"},
		{rules, `{"name":"a","symbols":["X"],"condition":{"any":[]}}`, 400, "any"},
		{rules, strings.Replace(valid, "AAPL", "AAPL,MSFT", 1), 400, "commas"},
		{rules, strings.Replace(valid, "AAPL", `AA\nPL`, 1), 400, "line breaks"},
		{rules, strings.Replace(valid, "AAPL", strings.Repeat("x", 1025), 1), 400, "1024"},
		{"/instruments?mode=bad", "", 400, "mode"},
		{rules, `{"mode":"daily","name":"wrong","symbols":["AAPL"],"condition":{"left":{"indicator":{"name":"volume","interval":"1day"}},"op":"gt","right":{"value":1}}}`, 400, "candle fields"},
		{"/metrics?mode=bad", "", 400, "mode"},
		{rules, `{"mode":"daily","name":"wrong","symbols":["AAPL","EVAL:A"],"condition":{"left":{"price":{}},"op":"gt","right":{"value":1}}}`, 400, "EVAL:"},
		{rules, `{"name":"wrong","symbols":["EVAL:A"],"condition":{"left":{"indicator":{"name":"sma","interval":"1day"}},"op":"gt","right":{"value":1}}}`, 400, "EVAL:"},
		{rules, `{"mode":"daily","name":"wrong","symbols":["AAPL"],"condition":{"any":[{"news":{}}]}}`, 400, "Daily"},
		{rules, strings.Replace(valid, `"value":1`, `"field":"api_usage.current"`, 1), 400, "api_usage"},
		{rules, strings.Replace(valid, `"value":1`, `"field":"statistics.`+strings.Repeat("x", 1024)+`"`, 1), 400, "1024"},
		{rules, strings.Replace(valid, `"value":1`, `"field":"earnings..0.value"`, 1), 400, "field"},
		{rules, `{"mode":"daily","name":"wrong","symbols":["AAPL"],"condition":{"left":{"indicator":{"name":"sma","interval":"1min"}},"op":"gt","right":{"value":1}}}`, 400, "stream"},
		{rules, strings.Replace(valid, `"price":{}`, `"indicator":{"name":"stoch","interval":"1min"}`, 1), 400, "indicator"},
		{rules, strings.Replace(valid, `"price":{}`, `"indicator":{"name":"ema","interval":"5min","series_type":"high"}`, 1), 400, "series_type"},
		{rules, strings.Replace(valid, `"price":{}`, `"indicator":{"name":"macd","interval":"1h","fast_period":26}`, 1), 400, "fast_period"},
		{rules, strings.Replace(valid, `"price":{}`, `"indicator":{"name":"bbands","interval":"1h","sd":0}`, 1), 400, "sd"},
		{rules, strings.Replace(valid, `"price":{}`, `"indicator":{"name":"rsi","interval":"1min","time_period":1}`, 1), 400, "time_period"},
		{rules, `{"mode":"stream","name":"wrong","symbols":["AAPL"],"condition":{"left":{"field":"earnings.earnings.0.value"},"op":"gt","right":{"value":1}}}`, 400, "fields"},
		{rules, `{"name":"wrong","symbols":["AAPL"],"condition":{"any":[{"news":{}}]}}`, 400, "news"},
		{"/instruments?limit=0", "", 400, "limit"},
		{"/instruments?limit=101", "", 400, "limit"},
		{"/instruments?q=" + strings.Repeat("a", 129), "", 400, "q"},
		{"/instruments?limit=abc", "", 400, "limit"},
		{"/health/ready", "", 404, "Route"},
		{"/users/alice/rules/id/backtest", "", 400, "days"},
		{"/users/alice/rules/id/backtest?days=0", "", 400, "days"},
		{"/users/alice/rules/id/backtest?days=5000", "", 400, "days"},
		{"/users/alice/rules/id/backtest?days=one", "", 400, "days"},
		{rules, strings.Replace(valid, `"name":`, `"mode":"auto","name":`, 1), 400, "mode"},
		{rules, strings.Replace(valid, `"name":`, `"mode":null,"name":`, 1), 400, "mode"},
		{rules, `{"mode":"stream","name":"wrong","symbols":["AAPL"],"condition":{"left":{"indicator":{"name":"rsi","interval":"1day"}},"op":"gt","right":{"value":50}}}`, 400, "mode"},
		{"/eval/ticks", `{"ticks":[]}`, 404, "Route"},
	}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			method := "GET"
			if tc.body != "" {
				method = "POST"
			}
			req := httptest.NewRequest(method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(requestHeader, "test-123")
			r := httptest.NewRecorder()
			handler.ServeHTTP(r, req)
			var e struct{ Error string }
			if r.Code != tc.status || !strings.HasPrefix(r.Header().Get("Content-Type"), "application/json") ||
				r.Header().Get(requestHeader) != "test-123" || json.Unmarshal(r.Body.Bytes(), &e) != nil || !strings.Contains(e.Error, tc.reason) {
				t.Fatalf("want %d with %q, got %d %s", tc.status, tc.reason, r.Code, r.Body.String())
			}
		})
	}
}

func TestLoginMetadata(t *testing.T) {
	var logs bytes.Buffer
	h := newRouter(t, fakeStore{login: func(ctx context.Context, name string) error {
		if name != "private-login" || webapi.RequestID(ctx) != "request-42" {
			t.Fatal("missing request context")
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("missing request deadline")
		}
		return errors.Join(webapi.ErrUnavailable, errors.New("private-internal-detail"))
	}}, &logs)
	for _, tc := range []struct {
		ids         []string
		contentType string
		status      int
	}{
		{[]string{"request-42"}, "application/json", 503},
		{[]string{"bad id"}, "application/json", 400},
		{[]string{"first", "second"}, "application/json", 400},
		{nil, "text/plain", 415},
		{nil, "", 415},
	} {
		req := httptest.NewRequest("POST", "/login", strings.NewReader(`{"login":"private-login"}`))
		req.Header.Set("Content-Type", tc.contentType)
		for _, id := range tc.ids {
			req.Header.Add(requestHeader, id)
		}
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		if r.Code != tc.status || r.Header().Get(requestHeader) == "" || len(r.Header().Values(requestHeader)) != 1 || strings.Contains(r.Body.String(), "private-") {
			t.Fatalf("unexpected error response %d %s", r.Code, r.Body.String())
		}
	}
	if strings.Contains(logs.String(), "private-") || strings.Contains(logs.String(), "bad id") || !strings.Contains(logs.String(), "request-42") {
		t.Fatal("metadata missing or unsafe")
	}
}

func TestAdmissionRejectsWhileBusy(t *testing.T) {
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	h := requests(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(204)
	}), slog.New(slog.DiscardHandler), 1)
	go func() {
		defer close(done)
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/metrics", nil))
	}()
	<-entered
	r := httptest.NewRecorder()
	h.ServeHTTP(r, httptest.NewRequest("GET", "/metrics", nil))
	close(release)
	<-done
	if r.Code != 429 || !json.Valid(r.Body.Bytes()) || r.Header().Get(requestHeader) == "" {
		t.Fatal("missing admission response")
	}
}

func TestCreateNestedRule(t *testing.T) {
	const raw = `{"name":"precision","symbols":["AAPL","EUR/USD"],"condition":{"all":[{"any":[{"left":{"value":0.10000000000000001},"op":"gt","right":{"value":0.1}},{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":14,"series_type":"close"}},"op":"lte","right":{"value":40}}]}]}}`
	called := false
	h := newRouter(t, fakeStore{create: func(_ context.Context, login string, r webapi.Rule) (string, error) {
		called = true
		if login != "first/user" || r.Mode != "daily" || len(r.Symbols) != 2 || r.Symbols[1] != "EUR/USD" || r.Name != "precision" ||
			!bytes.Contains(r.Condition, []byte(`"value":0.10000000000000001`)) || !bytes.Contains(r.Condition, []byte(`"series_type":"close"`)) {
			t.Fatalf("rule mapping: %s", r.Condition)
		}
		return "created-id", nil
	}}, io.Discard)
	req := httptest.NewRequest("POST", "/users/first%2Fuser/rules", strings.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	r := httptest.NewRecorder()
	h.ServeHTTP(r, req)
	if !called || r.Code != 201 || r.Body.String() != `{"rule_id":"created-id"}` {
		t.Fatalf("create: %d %s", r.Code, r.Body.String())
	}
}

func TestRuleMode(t *testing.T) {
	const price = `{"left":{"price":{}},"op":"gt","right":{"value":100}}`
	const intraday = `{"left":{"indicator":{"name":"sma","interval":"1min"}},"op":"gt","right":{"value":1}}`
	for _, tc := range []struct{ field, condition, want string }{
		{"", price, "stream"}, {`"mode":"stream",`, price, "stream"}, {`"mode":"daily",`, price, "daily"},
		{"", intraday, "stream"}, {`"mode":"stream",`, intraday, "stream"},
		{"", `{"left":{"field":"earnings.earnings.0.value"},"op":"gt","right":{"value":1}}`, "daily"},
		{"", `{"news":{}}`, "news"}, {`"mode":"news",`, `{"news":{}}`, "news"},
	} {
		h := newRouter(t, fakeStore{create: func(_ context.Context, _ string, r webapi.Rule) (string, error) {
			if r.Mode != tc.want {
				t.Fatalf("got %q, want %q", r.Mode, tc.want)
			}
			return "test", nil
		}}, io.Discard)
		raw := "{" + tc.field + `"name":"test","symbols":["AAPL"],"condition":` + tc.condition + "}"
		req := httptest.NewRequest("POST", "/users/alice/rules", strings.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		if r.Code != 201 || r.Body.String() != `{"rule_id":"test"}` {
			t.Fatalf("create: %d %s", r.Code, r.Body.String())
		}
	}
}
