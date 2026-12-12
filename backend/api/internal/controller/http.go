package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"uuid"

	api "alert-engine/backend/api/codegen"
	"alert-engine/backend/api/webapi"
)

const (
	maxBodyBytes   = 1 << 20
	requestTimeout = 12 * time.Second
	requestHeader  = "X-Request-ID"
)

type response struct {
	http.ResponseWriter
	status int
	id     string
}

// WriteHeader sends one validated ID for generated and middleware responses.
func (w *response) WriteHeader(code int) {
	if w.status != 0 {
		return
	}
	w.status = code
	w.Header().Set(requestHeader, w.id)
	w.ResponseWriter.WriteHeader(code)
}

// Write records implicit HTTP success before the first body byte.
func (w *response) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

func requests(next http.Handler, logger *slog.Logger, concurrency int) http.Handler {
	slots := make(chan struct{}, concurrency)
	fullCatalog := make(chan struct{}, 1)
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		start := time.Now()
		values := r.Header.Values(requestHeader)
		id := r.Header.Get(requestHeader)
		invalid := len(values) > 1 || len(values) == 1 && api.RequestId(id).Validate() != nil
		if invalid || len(values) == 0 {
			id = uuid.New().String()
		}
		ctx := webapi.WithRequest(r.Context(), id, logger)
		log := webapi.Logger(ctx)
		w := &response{ResponseWriter: out, id: id}
		defer func() {
			ms := time.Since(start).Milliseconds()
			level := slog.LevelInfo
			if r.Method == http.MethodGet && w.status >= 200 && w.status < 300 {
				level = slog.LevelDebug
			}
			if log.Enabled(ctx, level) {
				log.Log(ctx, level, fmt.Sprintf("End HTTP request duration %d ms", ms), "status", w.status, "duration_ms", ms)
			}
		}()
		if invalid {
			fail(w, 400, "Send one X-Request-ID with 1 to 128 letters, digits, dots, underscores or hyphens.")
			return
		}
		ctx, cancel := context.WithDeadline(ctx, start.Add(requestTimeout))
		defer cancel()
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			fail(w, 429, "Too many requests. Try again later.")
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/instruments" {
			params := r.URL.Query()
			if strings.TrimSpace(params.Get("q")) == "" && params.Get("limit") == "" {
				select {
				case fullCatalog <- struct{}{}:
					defer func() { <-fullCatalog }()
				default:
					fail(w, 429, "A full catalog request is in progress. Retry or use limit.")
					return
				}
			}
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func fail(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]string{"error": message}); err != nil {
		return
	}
}
