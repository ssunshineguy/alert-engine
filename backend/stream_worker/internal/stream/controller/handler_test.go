package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"alert-engine/backend/stream_worker/internal/stream"
)

type stub struct {
	process func(context.Context, []stream.Tick) error
}

func (s stub) Process(ctx context.Context, ticks []stream.Tick) error {
	return s.process(ctx, ticks)
}

const (
	evalPath = "/eval/ticks"
	tick     = `{"symbol":"EVAL:A","price":0.10000000000000001,"timestamp":"2026-12-12T15:00:00.480Z"}`
	batch    = `{"ticks":[` + tick + `]}`
)

func testHandler(t *testing.T, store Store, logs io.Writer) http.Handler {
	t.Helper()
	h, err := New(store, slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func post(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, evalPath, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func serve(t *testing.T, handler http.Handler, req *http.Request, want int) string {
	t.Helper()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != want || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("got status %d and type %s, want %d with JSON", w.Code, w.Header().Get("Content-Type"), want)
	}
	if ids := w.Header().Values(idHeader); len(ids) != 1 || ids[0] == "" {
		t.Fatal("expected a single request ID")
	}
	if want >= 400 {
		var body struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Error == "" {
			t.Fatal("missing error message")
		}
	}
	return strings.TrimSpace(w.Body.String())
}

func TestEvaluation(t *testing.T) {
	var logs bytes.Buffer
	got := 0
	h := testHandler(t, stub{process: func(ctx context.Context, ticks []stream.Tick) error {
		got++
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("missing processing deadline")
		}
		stream.Logger(ctx).Info("commit")
		if len(ticks) != 2 || ticks[0].Symbol != "EVAL:A" || ticks[1].Symbol != "AE_TEST_PAIR" {
			t.Fatal("missing or reordered symbols")
		}
		for _, item := range ticks {
			if item.Price.String() != "0.10000000000000001" || item.Timestamp.Format(time.RFC3339Nano) != "2026-12-12T15:00:00.48Z" {
				t.Fatal("tick lost precision")
			}
		}
		return nil
	}}, &logs)
	ordinary := strings.Replace(tick, "EVAL:A", "AE_TEST_PAIR", 1)
	req := post(`{"ticks":[` + tick + `,` + ordinary + `]}`)
	req.Header.Set(idHeader, "eval-1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if got != 1 || w.Code != 200 || w.Body.String() != `{"accepted":2}` || w.Header().Get(idHeader) != "eval-1" {
		t.Fatal("missing commit or invalid acceptance response")
	}
	if strings.Count(logs.String(), `"request_id":"eval-1"`) != 2 || !strings.Contains(logs.String(), `"duration_ms":`) ||
		strings.Contains(logs.String(), "EVAL:A") {
		t.Fatal("missing correlation or unsafe logs")
	}
}

func TestInvalidSymbolRejectsEntireBatch(t *testing.T) {
	var logs bytes.Buffer
	h := testHandler(t, stub{process: func(context.Context, []stream.Tick) error {
		t.Fatal("invalid batch reached storage")
		return nil
	}}, &logs)
	for _, symbol := range []string{"", " "} {
		badTick := strings.Replace(tick, "EVAL:A", symbol, 1)
		r := post(`{"ticks":[` + tick + `,` + badTick + `]}`)
		r.Header.Set("X-Private", "private-test-header")
		if got := serve(t, h, r, 400); !strings.Contains(got, "nonblank symbol") {
			t.Errorf("missing symbol restrictions for %q", symbol)
		}
	}
	if strings.Contains(logs.String(), "private-test-header") || strings.Contains(logs.String(), "EVAL:A") {
		t.Fatal("request data exposed in logs")
	}
}

func TestEvaluationRejectedBeforeStorage(t *testing.T) {
	h := testHandler(t, stub{}, io.Discard)
	r := post(batch)
	r.Body = io.NopCloser(iotest.ErrReader(os.ErrDeadlineExceeded))
	serve(t, h, r, 503)
	r = post(batch)
	r.Header.Set("Content-Type", "text/plain")
	serve(t, h, r, 415)
	r = post(batch)
	r.Header.Del("Content-Type")
	serve(t, h, r, 415)
	r = post(batch)
	r.Header.Set(idHeader, "bad id")
	serve(t, h, r, 400)
	r = post(batch)
	r.Header.Add(idHeader, "first")
	r.Header.Add(idHeader, "second")
	serve(t, h, r, 400)
	serve(t, h, post(strings.Repeat(" ", bodyLimit+1)), 413)
	for _, invalid := range []string{"", `{}`, `{"parse media type":1,"ticks":[]}`, batch + "{}", `{"ticks":[` + tick + `,{}]}`, strings.Replace(batch, "EVAL:A", " ", 1),
		strings.Replace(batch, "0.10000000000000001", `"42"`, 1), strings.Replace(batch, "0.10000000000000001", "1e999999", 1),
		strings.Replace(batch, "2026-12-12", "bad", 1), strings.Replace(batch, `"price"`, `"extra":1,"price"`, 1)} {
		serve(t, h, post(invalid), 400)
	}
}

func TestEvaluationProcessingErrors(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		reason string
	}{
		{errors.Join(stream.OrderError{Index: 1}, errors.New("private")), 400, "ticks[1]"},
		{fmt.Errorf("private: %w", stream.ErrInvalid), 400, "symbol"},
		{errors.New("private"), 503, "unavailable"},
	} {
		h := testHandler(t, stub{process: func(context.Context, []stream.Tick) error { return tc.err }}, io.Discard)
		got := serve(t, h, post(batch), tc.status)
		if !strings.Contains(got, tc.reason) || strings.Contains(got, "private") {
			t.Fatal("missing reason or internal error disclosed")
		}
	}
}

func TestWorkerDoesNotServeAlertHistory(t *testing.T) {
	h := testHandler(t, stub{}, io.Discard)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/users/trader/alerts?since=2026-12-12T15:00:00Z", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET alert history on worker: got %d, want 404", w.Code)
	}
}

func TestAdmissionRejectsWhileBusy(t *testing.T) {
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	h := requests(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(200)
	}), slog.New(slog.DiscardHandler), 1)
	go func() {
		defer close(done)
		h.ServeHTTP(httptest.NewRecorder(), post(batch))
	}()
	<-entered
	defer func() { close(release); <-done }()
	serve(t, h, post(batch), 429)
}
