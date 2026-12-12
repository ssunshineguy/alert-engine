package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestProbes(t *testing.T) {
	calls := 0
	h := probes(func(ctx context.Context) error {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("no readiness deadline")
		}
		calls++
		if calls == 1 {
			return errors.New("unavailable")
		}
		return nil
	}, slog.New(slog.DiscardHandler))
	for _, tc := range []struct {
		name string
		code int
	}{{"live", 200}, {"ready", 503}, {"live", 200}, {"ready", 200}} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health/"+tc.name, nil))
		if w.Code != tc.code {
			t.Fatalf("%s: got %d", tc.name, w.Code)
		}
	}
	if calls != 2 {
		t.Fatal("liveness queried storage")
	}
}

func TestListenErrorCancelsFeed(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	stopped := false
	err := serve(ctx, func(ctx context.Context) error { <-ctx.Done(); stopped = true; return ctx.Err() }, server("invalid", http.NotFoundHandler()))
	if err == nil || !stopped || ctx.Err() != nil {
		t.Fatal("expected immediate feed shutdown on listen failure")
	}
}
