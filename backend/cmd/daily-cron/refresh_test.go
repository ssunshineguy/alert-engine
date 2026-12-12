package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func newYork(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestCutoff(t *testing.T) {
	for _, tc := range []struct{ symbol, at, want string }{
		{"AAPL", "2026-12-11T20:59:59Z", "2026-12-10"},
		{"AAPL", "2026-12-11T21:00:00Z", "2026-12-11"},
		{"SPY", "2026-07-07T19:59:59Z", "2026-07-06"},
		{"SPY", "2026-07-07T20:00:00Z", "2026-07-07"},
		{"AAPL", "2026-12-13T23:00:00Z", "2026-12-11"},
		{"BTC/USD", "2026-12-12T23:59:59Z", "2026-12-11"},
		{"EUR/USD", "2026-12-13T00:00:00Z", "2026-12-12"},
	} {
		at, err := time.Parse(time.RFC3339, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		ny := at.In(newYork(t))
		got := closedDate(ny, localClose(ny))
		if (instrument{symbol: tc.symbol}).currency() {
			got = currencyDate(at)
		}
		if got != tc.want {
			t.Errorf("%s %s: %s", tc.symbol, tc.at, got)
		}
	}
}

func TestProviderErrors(t *testing.T) {
	for _, tc := range []struct {
		code int
		body string
		want error
	}{
		{429, "", errLimit}, {200, `{"code":429}`, errLimit}, {503, "", errProvider},
		{200, `{"status":"ok","meta":{"symbol":"AAPL","interval":"1day"},"values":[{"datetime":"2026-12-11","close":"NaN"}]}`, errPayload},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.code)
			if _, err := fmt.Fprint(w, tc.body); err != nil {
				t.Error(err)
			}
		}))
		p := provider{endpoint: srv.URL, client: srv.Client()}
		_, err := p.fetch(t.Context(), "AAPL", time.Now(), "2026-12-11")
		srv.Close()
		if !errors.Is(err, tc.want) {
			t.Fatalf("got %v, want %v", err, tc.want)
		}
	}
}

func TestCreditSpacing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) }))
	defer srv.Close()
	p := provider{endpoint: srv.URL, client: srv.Client()}
	before := time.Now()
	_, err := p.fetch(t.Context(), "AAPL", before, "2026-12-11")
	if !errors.Is(err, errLimit) || p.next.Before(before.Add(time.Minute/600)) {
		t.Fatal("missing request limit")
	}
	p.next = time.Now().Add(time.Hour)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.fetch(ctx, "AAPL", before, "2026-12-11"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestClosedDates(t *testing.T) {
	const row = `{"datetime":"%s","open":"1","high":"1","low":"1","close":"1"}`
	for _, date := range []string{"2026-12-11", "2026-12-12"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, err := fmt.Fprintf(w, `{"status":"ok","meta":{"symbol":"AAPL","interval":"1day"},"values":[%s,%s]}`, fmt.Sprintf(row, "2026-12-11"), fmt.Sprintf(row, date)); err != nil {
				t.Error(err)
			}
		}))
		p := provider{endpoint: srv.URL, client: srv.Client()}
		rows, err := p.fetch(t.Context(), "AAPL", time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), "2026-12-11")
		srv.Close()
		if date == "2026-12-11" {
			if !errors.Is(err, errPayload) {
				t.Fatal("accepted duplicate dates")
			}
		} else if err != nil || len(rows) != 1 || rows[0].Date != "2026-12-11" {
			t.Fatal("unexpected open candle")
		}
	}
}

func TestNextMinute(t *testing.T) {
	for _, second := range []int{0, 37, 59} {
		at := time.Date(2026, 12, 11, 23, 59, second, 0, time.UTC)
		if !nextMinute(at).Equal(time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)) {
			t.Fatal("incorrect retry boundary")
		}
	}
}
