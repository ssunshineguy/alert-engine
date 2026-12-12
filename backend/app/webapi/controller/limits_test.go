package controller

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"alert-engine/backend/app/webapi"
)

type catalogStub struct{ Store }

func (catalogStub) Instruments(_ context.Context, query string, limit int, mode string) ([]webapi.Instrument, error) {
	return []webapi.Instrument{{Symbol: "AAPL", Name: "Apple", Type: "stock"}}, nil
}

type slowWriter struct {
	*httptest.ResponseRecorder
	writing chan struct{}
	release chan struct{}
}

func (w *slowWriter) Write(data []byte) (int, error) {
	select {
	case <-w.writing:
	default:
		close(w.writing)
	}
	<-w.release
	return w.ResponseRecorder.Write(data)
}

func TestFullCatalogLimitCoversWrite(t *testing.T) {
	h := newRouter(t, catalogStub{}, io.Discard)
	slow := &slowWriter{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(slow, httptest.NewRequest("GET", "/instruments", nil))
	}()
	select {
	case <-slow.writing:
	case <-done:
		t.Fatal("full request did not write a response")
	}
	check := func(path string, want int) {
		t.Helper()
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest("GET", path, nil))
		if r.Code != want || !json.Valid(r.Body.Bytes()) || r.Header().Get(requestHeader) == "" {
			t.Errorf("%s: expected %d and JSON, got %d", path, want, r.Code)
		}
	}
	check("/instruments", 429)
	check("/instruments?q=%20", 429)
	check("/instruments?limit=1", 200)
	check("/instruments?q=AAPL", 200)
	close(slow.release)
	<-done
	check("/instruments", 200)
}

func TestDeadlineAndEvaluationAccess(t *testing.T) {
	h := newRouter(t, fakeStore{login: func(context.Context, string) error { return context.DeadlineExceeded }}, io.Discard)
	for _, tc := range []struct {
		path, body string
		status     int
	}{
		{"/login", `{"login":"test"}`, 503},
		{"/eval/ticks", `{"ticks":[]}`, 401},
	} {
		r := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer invalid-test-value")
		h.ServeHTTP(r, req)
		var problem struct{ Error string }
		if r.Code != tc.status || json.Unmarshal(r.Body.Bytes(), &problem) != nil || problem.Error == "" ||
			strings.Contains(problem.Error, "invalid-test-value") || r.Header().Get(requestHeader) == "" {
			t.Fatalf("%s: status %d, expected safe error and status %d", tc.path, r.Code, tc.status)
		}
	}
}

func TestCombinedExponentLimit(t *testing.T) {
	h := newRouter(t, fakeStore{}, io.Discard)
	const cmp = `{"left":{"price":{}},"op":"lt","right":{"value":1e10000}}`
	raw := `{"name":"exp","symbols":["AAPL"],"condition":{"all":[` + strings.Repeat(cmp+",", 105) + cmp + `]}}`
	r := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/users/user/rules", strings.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(r, req)
	if r.Code != 400 || !strings.Contains(r.Body.String(), "numeric values") {
		t.Fatalf("expansion check: %d %s", r.Code, r.Body.String())
	}
}
