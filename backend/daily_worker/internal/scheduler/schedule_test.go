package scheduler

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalCalendar(t *testing.T) {
	for at, want := range map[string]string{
		"2026-11-27 12:59:59": "2026-11-25",
		"2026-11-27 13:00:00": "2026-11-27",
		"2026-12-27 16:00:00": "2026-12-24",
		"2027-01-01 16:00:00": "2026-12-31",
		"2028-07-04 16:00:00": "2028-07-03",
	} {
		now, err := time.ParseInLocation(time.DateTime, at, newYork(t))
		if err != nil {
			t.Fatal(err)
		}
		if got := closedDate(now, localClose(now)); got != want {
			t.Errorf("%s: %s", at, got)
		}
	}
}

const scheduleFixture = `{"data":[{"code":"XNYS","time_zone":"America/New_York","sessions":[
 {"session_type":"pre","close_time":"09:30:00"},
 {"session_type":"regular","close_time":"12:30:00"},
 {"session_type":"post","close_time":"20:00:00"}]},
 {"code":"XNGS","time_zone":"America/New_York","sessions":[{"session_type":"regular","close_time":"13:00"}]}]}`

func TestEquitySchedule(t *testing.T) {
	for _, tc := range []struct {
		name   string
		code   int
		body   string
		useAPI bool
	}{
		{"early", 200, scheduleFixture, true},
		{"forbidden", 403, "", false},
		{"unavailable", 503, "", false},
		{"empty", 200, `{"data":[]}`, false},
		{"malformed", 200, `{"data":`, false},
		{"limit", 429, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/exchange_schedule" || r.URL.Query().Get("country") != "US" || r.Header.Get("Authorization") != "apikey fixture" {
					t.Error("wrong schedule request")
				}
				if calls.Add(1) == 1 {
					if r.URL.Query().Get("date") != "2026-12-11" {
						t.Error("wrong date")
					}
					w.WriteHeader(tc.code)
					if _, err := io.WriteString(w, tc.body); err != nil {
						t.Error(err)
					}
					return
				}
				if _, err := fmt.Fprint(w, scheduleFixture); err != nil {
					t.Error(err)
				}
			}))
			defer srv.Close()
			job := refresh{source: &provider{endpoint: srv.URL, client: srv.Client(), key: "fixture"}, log: slog.New(slog.NewJSONHandler(io.Discard, nil))}
			at := time.Date(2026, 12, 11, 12, 59, 59, 0, newYork(t))
			got, err := job.equityDate(t.Context(), at)
			if tc.code == 429 {
				if !errors.Is(err, errLimit) {
					t.Fatal("missing limit")
				}
			} else if err != nil || got != "2026-12-10" {
				t.Fatalf("before close: %v %s", err, got)
			}
			at = at.Add(time.Second)
			got, err = job.equityDate(t.Context(), at)
			want := "2026-12-10"
			if tc.useAPI {
				want = "2026-12-11"
			}
			if err != nil || got != want || calls.Load() != 1 {
				t.Fatalf("at close: %v %s calls %d", err, got, calls.Load())
			}
			got, err = job.equityDate(t.Context(), at.Add(3*time.Hour))
			if err != nil || got != "2026-12-11" {
				t.Errorf("after close: %s %v", got, err)
			}
			if tc.code == 403 || tc.useAPI {
				if calls.Load() != 1 {
					t.Error("repeated schedule request")
				}
			} else if calls.Load() != 2 {
				t.Error("no retry")
			}
			before := calls.Load()
			if _, err := job.equityDate(t.Context(), at.AddDate(0, 0, 1)); err != nil || calls.Load() != before+1 {
				t.Error("stale schedule")
			}
		})
	}
}

func TestNoSessions(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if _, err := io.WriteString(w, `{"data":[{"code":"XNYS","time_zone":"America/New_York","sessions":[]}]}`); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	job := refresh{source: &provider{endpoint: srv.URL, client: srv.Client()}, log: slog.New(slog.NewJSONHandler(io.Discard, nil))}
	at := time.Date(2026, 12, 11, 16, 0, 0, 0, newYork(t))
	for _, now := range []time.Time{at, at.Add(time.Hour), at.AddDate(0, 0, 1)} {
		if got, err := job.equityDate(t.Context(), now); err != nil || got != "2026-12-10" {
			t.Fatalf("market should be closed: %s %v", got, err)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("expected one request per date")
	}
}
