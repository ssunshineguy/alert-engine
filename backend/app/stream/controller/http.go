package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"
	"uuid"

	api "alert-engine/backend/api/codegen"
	"alert-engine/backend/app/stream"
)

const (
	idHeader       = "X-Request-ID"
	bodyLimit      = 1 << 20
	requestTimeout = 12 * time.Second
)

type idKey struct{}

func requestID(ctx context.Context) api.RequestId {
	return ctx.Value(idKey{}).(api.RequestId)
}

type response struct {
	http.ResponseWriter
	id     api.RequestId
	status int
}

// WriteHeader keeps the same correlation ID on generated and handwritten responses.
func (w *response) WriteHeader(code int) {
	w.status = code
	w.Header().Set(idHeader, string(w.id))
	w.ResponseWriter.WriteHeader(code)
}

func requests(next http.Handler, logger *slog.Logger, limit int) http.Handler {
	slots := make(chan struct{}, limit)
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ids := r.Header.Values(idHeader)
		id := api.RequestId(r.Header.Get(idHeader))
		invalid := len(ids) > 1 || len(ids) == 1 && id.Validate() != nil
		if invalid || len(ids) == 0 {
			id = api.RequestId(uuid.New().String())
		}
		log := logger.With("request_id", string(id))
		ctx := stream.WithLogger(context.WithValue(r.Context(), idKey{}, id), log)
		w := &response{ResponseWriter: out, id: id}
		defer func() {
			level := slog.LevelInfo
			if r.Method == http.MethodGet && w.status == 200 {
				level = slog.LevelDebug
			}
			if log.Enabled(ctx, level) {
				ms := time.Since(start).Milliseconds()
				log.Log(ctx, level, fmt.Sprintf("End HTTP request duration %d ms", ms), "status", w.status, "duration_ms", ms)
			}
		}()
		if invalid {
			fail(ctx, w, 400, "Send one X-Request-ID with 1 to 128 letters, digits, dots, underscores or hyphens.")
			return
		}
		if r.Method == http.MethodPost && len(r.Header.Values("Authorization")) > 1 {
			fail(ctx, w, 401, unauthorized)
			return
		}
		ctx, cancel := context.WithDeadline(ctx, start.Add(requestTimeout))
		defer cancel()
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			fail(ctx, w, 429, "Too many requests. Retry later.")
			return
		}
		r.Body = http.MaxBytesReader(out, r.Body, bodyLimit)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func fail(ctx context.Context, w http.ResponseWriter, code int, message string) {
	writeJSON(ctx, w, code, api.ErrorResponse{Error: message})
}

func writeJSON(ctx context.Context, w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		stream.Logger(ctx).Warn("Could not write HTTP response")
	}
}
