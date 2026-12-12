package news

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"alert-engine/backend/library/marketdata"
)

func TestWindow(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	last := now.Add(-3 * 24 * time.Hour)
	recent := now.Add(-23 * time.Hour)
	s := subscription{Created: now.Add(-30 * 24 * time.Hour), Checked: &last, Reconciled: &recent}
	if start, rec := s.window(now); !start.Equal(last.Add(-24*time.Hour)) || !rec.Equal(recent) {
		t.Fatal("missing downtime or daily overlap")
	}
	s.Reconciled = &last
	if start, rec := s.window(now); !start.Equal(last.Add(-7*24*time.Hour)) || !rec.Equal(now) {
		t.Fatal("missing weekly lookback")
	}
	s.Created = now.Add(-time.Hour)
	if start, _ := s.window(now); !start.Equal(s.Created) {
		t.Fatal("read before first subscription")
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestProvider(t *testing.T) {
	for _, tc := range []struct {
		body string
		want error
	}{
		{`{"status":"ok","pagination":{"current_page":1,"per_page":10},"press_releases":[]}`, nil},
		{`{"status":"ok","pagination":{"current_page":1,"per_page":10}}`, errResponse},
		{`{"status":"ok","pagination":{"current_page":1,"per_page":10},"press_releases":[{}]}`, errResponse},
		{`{"status":"ok","pagination":{"current_page":2,"per_page":10},"press_releases":[]}`, errResponse},
		{`{"status":"error","code":429}`, marketdata.ErrLimit},
		{"{", errResponse},
	} {
		client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Authorization") != "apikey fixture" || r.URL.Query().Get("symbol") != "A&B" {
				t.Fatal("wrong request")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		now := time.Now()
		_, err := (provider{client, "fixture"}).fetch(context.Background(), "A&B", now.Add(-time.Hour), now, 1)
		if !errors.Is(err, tc.want) {
			t.Fatalf("got %v want %v", err, tc.want)
		}
	}
}
