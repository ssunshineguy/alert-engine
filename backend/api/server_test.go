package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"testing"
)

func TestDependencyProbes(t *testing.T) {
	var failure error
	var checks int
	h := probes(func(ctx context.Context) error {
		checks++
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("readiness has no deadline")
		}
		return failure
	}, slog.New(slog.DiscardHandler))
	for _, tc := range []struct {
		name   string
		err    error
		status int
	}{
		{"ready", nil, 200}, {"ready", errors.New("unavailable"), 503}, {"live", errors.New("unavailable"), 200}, {"ready", nil, 200},
	} {
		failure = tc.err
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest("GET", "/health/"+tc.name, nil))
		if r.Code != tc.status {
			t.Fatalf("%s: %d", tc.name, r.Code)
		}
	}
	if checks != 3 {
		t.Fatal("liveness must not use the database")
	}
}
