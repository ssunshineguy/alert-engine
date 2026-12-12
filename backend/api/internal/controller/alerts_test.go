package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/api/webapi"
)

type alertStore struct {
	Store
	alerts func(context.Context, string, time.Time) ([]webapi.Alert, error)
}

func (s alertStore) ListAlerts(ctx context.Context, user string, since time.Time) ([]webapi.Alert, error) {
	return s.alerts(ctx, user, since)
}

func TestAlerts(t *testing.T) {
	const since = "2026-12-12T15:00:00.480123Z"
	const history = "/users/trader/alerts?since=" + since
	var logs bytes.Buffer
	h, err := New(alertStore{alerts: func(_ context.Context, user string, lower time.Time) ([]webapi.Alert, error) {
		if lower.Format(time.RFC3339Nano) != since {
			t.Fatal("wrong cursor")
		}
		switch user {
		case "new", "first/user":
			return nil, nil
		case "daily":
			return []webapi.Alert{{ID: "d", RuleID: "r", Symbol: "AAPL", TriggeredAt: lower, DetectedAt: lower,
				Price: decimal.NewFromInt(42), Indicators: map[string]decimal.Decimal{"sma": decimal.RequireFromString("41.10000000000000001")}}}, nil
		case "trader":
			return []webapi.Alert{{ID: "a", RuleID: "r", Symbol: "EVAL:A", TriggeredAt: lower.Add(-123 * time.Microsecond), DetectedAt: lower,
				Price: decimal.RequireFromString("0.10000000000000001")}}, nil
		default:
			return nil, errors.Join(webapi.ErrUnavailable, errors.New("private"))
		}
	}}, slog.New(slog.NewJSONHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string, status int) string {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set(requestHeader, "history")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != status || w.Header().Get(requestHeader) != "history" || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("want %d with JSON and request ID, got %d %s", status, w.Code, w.Body.String())
		}
		if status >= 400 {
			var problem struct{ Error string }
			if json.Unmarshal(w.Body.Bytes(), &problem) != nil || problem.Error == "" {
				t.Fatal("missing error reason")
			}
		}
		return strings.TrimSpace(w.Body.String())
	}
	if got := get(history, 200); got != `{"alerts":[{"alert_id":"a","rule_id":"r","symbol":"EVAL:A","triggered_at":"2026-12-12T15:00:00.48Z","detected_at":"2026-12-12T15:00:00.480123Z","values":{"price":0.10000000000000001}}]}` {
		t.Fatalf("alert lost precision: %s", got)
	}
	if got := get("/users/new/alerts?since="+since, 200); got != `{"alerts":[]}` || logs.Len() != 0 {
		t.Fatal("wrong empty list or GET logged at INFO")
	}
	if got := get("/users/daily/alerts?since="+since, 200); !strings.Contains(got, `"values":{"price":42,"sma":41.10000000000000001}`) {
		t.Fatalf("daily alert lost values: %s", got)
	}
	get("/users/first%2Fuser/alerts?since="+since, 200)
	get("/users/new/alerts", 400)
	get("/users/new/alerts?since=invalid", 400)
	get(history+"&since="+since, 400)
	get("/users/%20/alerts?since="+since, 400)
	if strings.Contains(get("/users/failed/alerts?since="+since, 503), "private") {
		t.Fatal("exposed store error")
	}
}
