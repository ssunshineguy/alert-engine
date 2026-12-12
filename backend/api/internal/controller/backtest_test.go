package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"alert-engine/backend/library/daily"
)

type backtestStore struct {
	Store
}

func (backtestStore) Backtest(_ context.Context, login, id string, days int) ([]daily.Result, bool, error) {
	if login != "first/user" || days != 30 {
		return nil, false, nil
	}
	switch id {
	case "ok":
		return []daily.Result{{
			Symbol: "AAPL", Date: "2026-12-11",
			Values: map[string]decimal.Decimal{"price": decimal.RequireFromString("0.10000000000000001"), "rsi": decimal.Zero},
		}}, true, nil
	case "empty":
		return nil, true, nil
	case "bad":
		return nil, true, fmt.Errorf("%w: choose a 1day indicator", daily.ErrUnsupported)
	case "unavailable":
		return nil, true, errors.Join(daily.ErrUnavailable, errors.New("private"))
	case "error":
		return nil, false, errors.New("private")
	default:
		return nil, false, nil
	}
}

func TestBacktestRule(t *testing.T) {
	h := newRouter(t, backtestStore{}, io.Discard)
	for _, tc := range []struct {
		login, id string
		status    int
		reason    string
	}{
		{"first%2Fuser", "ok", 200, ""},
		{"first%2Fuser", "empty", 200, ""},
		{"first%2Fuser", "bad", 400, "1day"},
		{"first%2Fuser", "unavailable", 503, "unavailable"},
		{"first%2Fuser", "error", 503, "unavailable"},
		{"other", "ok", 404, "not found"},
		{"first%2Fuser", "missing", 404, "not found"},
	} {
		path := "/users/" + tc.login + "/rules/" + tc.id + "/backtest?days=30"
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set(requestHeader, "backtest")
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		if r.Code != tc.status || !strings.HasPrefix(r.Header().Get("Content-Type"), "application/json") ||
			r.Header().Get(requestHeader) != "backtest" {
			t.Fatalf("%s: expected %d and JSON with request ID, got %d %s", path, tc.status, r.Code, r.Body.String())
		}
		if tc.status != http.StatusOK {
			var problem struct{ Error string }
			if json.Unmarshal(r.Body.Bytes(), &problem) != nil || !strings.Contains(problem.Error, tc.reason) || strings.Contains(problem.Error, "private") {
				t.Fatalf("%s: bad error %s", path, r.Body.String())
			}
			continue
		}
		var result struct {
			Alerts []struct {
				Symbol string
				Date   string `json:"triggered_at"`
				Values map[string]json.RawMessage
			}
		}
		if err := json.Unmarshal(r.Body.Bytes(), &result); err != nil || result.Alerts == nil {
			t.Fatalf("%s: expected alerts array, got %s", path, r.Body.String())
		}
		if tc.id == "empty" {
			if len(result.Alerts) != 0 {
				t.Fatal("unexpected firing")
			}
			continue
		}
		if len(result.Alerts) != 1 || result.Alerts[0].Symbol != "AAPL" || result.Alerts[0].Date != "2026-12-11" ||
			string(result.Alerts[0].Values["price"]) != "0.10000000000000001" || string(result.Alerts[0].Values["rsi"]) != "0" {
			t.Fatalf("invalid firing: %s", r.Body.String())
		}
	}
}
