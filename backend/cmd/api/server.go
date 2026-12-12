package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"

	"alert-engine/backend/app/webapi"
	"alert-engine/backend/app/webapi/controller"
	"alert-engine/backend/app/webapi/repository"
)

const probeAddr = "127.0.0.1:8081"

func run(ctx context.Context, args []string, out io.Writer) int {
	if len(args) == 1 && args[0] == "-healthcheck" {
		return healthcheck(ctx)
	}
	var level slog.LevelVar
	log := slog.New(slog.NewJSONHandler(out, &slog.HandlerOptions{Level: &level}))
	if value := os.Getenv("LOG_LEVEL"); value != "" {
		if err := level.UnmarshalText([]byte(value)); err != nil {
			log.Error("Invalid LOG_LEVEL")
			return 1
		}
	}
	if len(args) > 0 {
		log.Error("Unexpected arguments")
		return 1
	}
	pool, err := openPool(ctx)
	if err != nil {
		log.Error("Check PostgreSQL settings and PGPASSWORD_FILE")
		return 1
	}
	defer pool.Close()
	var key string
	if path := os.Getenv("TWELVE_DATA_KEY_FILE"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			log.Error("Cannot read market data configuration")
			return 1
		}
		key = strings.TrimSpace(string(data))
	}
	store := repository.NewWithMarketKey(pool, key)
	routes, err := controller.New(store, log)
	if err != nil {
		log.Error("Cannot build API routes")
		return 1
	}
	addr := os.Getenv("API_ADDR")
	if addr == "" {
		addr = "127.0.0.1:18083"
	}
	if err := serve(ctx, log, server(addr, routes), server(probeAddr, probes(store.Ready, log))); err != nil {
		log.Error("HTTP service failed", "error_type", fmt.Sprintf("%T", err))
		return 1
	}
	return 0
}

func openPool(ctx context.Context) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig("")
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(os.Getenv("PGPASSWORD_FILE"))
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Password = strings.TrimRight(string(data), "\r\n")
	if cfg.ConnConfig.Password == "" {
		return nil, errors.New("empty database password")
	}
	cfg.ConnConfig.ConnectTimeout = 3 * time.Second
	cfg.MaxConns = 10
	cfg.MaxConnIdleTime = 5 * time.Minute
	return pgxpool.NewWithConfig(ctx, cfg)
}

func server(addr string, h http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: h,
		ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 18 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10,
	}
}

func serve(ctx context.Context, log *slog.Logger, servers ...*http.Server) error {
	failures := make(chan error, len(servers))
	for _, srv := range servers {
		srv.BaseContext = func(net.Listener) context.Context { return ctx }
		go func() {
			err := srv.ListenAndServe()
			if !errors.Is(err, http.ErrServerClosed) {
				failures <- err
				return
			}
			failures <- nil
		}()
	}
	log.Info("Starting HTTP service")
	var result error
	pending := len(servers)
	select {
	case <-ctx.Done():
	case result = <-failures:
		pending--
	}
	deadline, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, srv := range servers {
		if err := srv.Shutdown(deadline); err != nil {
			result = errors.Join(result, err, srv.Close())
		}
	}
	for range pending {
		result = errors.Join(result, <-failures)
	}
	return result
}

func probes(ready func(context.Context) error, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	for _, name := range []string{"live", "ready"} {
		mux.HandleFunc("GET /health/"+name, func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			ctx, cancel := context.WithTimeout(r.Context(), time.Second)
			defer cancel()
			ctx = webapi.WithRequest(ctx, uuid.New().String(), log)
			logger := webapi.Logger(ctx).With("probe", name)
			logger.Debug("Start HTTP probe")
			status := http.StatusOK
			level := slog.LevelDebug
			if name == "ready" && ready(ctx) != nil {
				status = http.StatusServiceUnavailable
				level = slog.LevelInfo
			}
			w.WriteHeader(status)
			ms := time.Since(start).Milliseconds()
			logger.Log(ctx, level, fmt.Sprintf("End HTTP probe duration %d ms", ms), "status", status, "duration_ms", ms)
		})
	}
	return mux
}

func healthcheck(ctx context.Context) int {
	client := http.Client{Timeout: 2 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+probeAddr+"/health/ready", nil)
	if err != nil {
		return 1
	}
	resp, err := client.Do(req)
	if err != nil {
		return 1
	}
	if err := resp.Body.Close(); err != nil || resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
