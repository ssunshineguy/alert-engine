package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/net/netutil"

	"alert-engine/backend/app/stream"
	"alert-engine/backend/app/stream/controller"
	"alert-engine/backend/app/stream/feed"
	"alert-engine/backend/app/stream/repository"
	"alert-engine/backend/app/stream/worker"
)

const probeAddr = "127.0.0.1:8081"

func secret(name string) string {
	data, err := os.ReadFile(os.Getenv(name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func run(ctx context.Context, args []string) int {
	if len(args) == 1 && args[0] == "-healthcheck" {
		return healthcheck(ctx)
	}
	var level slog.LevelVar
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: &level}))
	if v := os.Getenv("LOG_LEVEL"); v != "" && level.UnmarshalText([]byte(v)) != nil {
		log.Error("invalid LOG_LEVEL")
		return 1
	}
	slog.SetDefault(log)
	cfg, err := pgxpool.ParseConfig("")
	key, token, password := secret("TWELVE_DATA_KEY_FILE"), secret("EVAL_TOKEN_FILE"), secret("PGPASSWORD_FILE")
	if err != nil || len(args) != 0 || key == "" || token == "" || password == "" {
		log.Error("check arguments, PostgreSQL settings and secret files")
		return 1
	}
	cfg.ConnConfig.Password = password
	cfg.ConnConfig.ConnectTimeout = 3 * time.Second
	cfg.MaxConns = 10
	cfg.MaxConnIdleTime = 5 * time.Minute
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		log.Error("cannot open database pool")
		return 1
	}
	defer pool.Close()
	addr := os.Getenv("WORKER_ADDR")
	if addr == "" {
		addr = "127.0.0.1:18085"
	}
	store := repository.Store{Pool: pool}
	engine := worker.Worker{Store: store, Now: time.Now}
	routes, err := controller.New(engine, token, log)
	if err != nil {
		log.Error("cannot build worker routes")
		return 1
	}
	client := feed.Client{Key: key, Logger: log}
	err = serve(ctx, func(ctx context.Context) error { return client.Run(ctx, store.Symbols, engine.Process) },
		server(addr, routes), server(probeAddr, probes(store.Ready, log)))
	if err != nil {
		log.Error("rules worker stopped", "error_type", fmt.Sprintf("%T", err))
		return 1
	}
	return 0
}

func server(addr string, h http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 18 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
}

func serve(parent context.Context, runFeed func(context.Context) error, servers ...*http.Server) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	done := make(chan error, len(servers)+1)
	go func() {
		err := runFeed(ctx)
		if errors.Is(err, context.Canceled) {
			err = nil
		}
		done <- err
	}()
	for _, srv := range servers {
		srv.BaseContext = func(net.Listener) context.Context { return ctx }
		go func() {
			ln, err := net.Listen("tcp", srv.Addr)
			if err == nil {
				err = srv.Serve(netutil.LimitListener(ln, 128))
			}
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			done <- err
		}()
	}
	var result error
	pending := len(servers) + 1
	select {
	case <-ctx.Done():
	case result = <-done:
		pending--
	}
	cancel()
	deadline, stop := context.WithTimeout(context.Background(), 15*time.Second)
	defer stop()
	for _, srv := range servers {
		if err := srv.Shutdown(deadline); err != nil {
			result = errors.Join(result, err, srv.Close())
		}
	}
	for range pending {
		result = errors.Join(result, <-done)
	}
	return result
}

func probes(ready func(context.Context) error, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	for _, name := range []string{"live", "ready"} {
		mux.HandleFunc("GET /health/"+name, func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			logger := log.With("probe", name)
			logger.Debug("Start HTTP probe")
			ctx, cancel := context.WithTimeout(stream.WithLogger(r.Context(), logger), time.Second)
			defer cancel()
			status, level := http.StatusOK, slog.LevelDebug
			if name == "ready" && ready(ctx) != nil {
				status, level = http.StatusServiceUnavailable, slog.LevelInfo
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
	if resp.Body.Close() != nil || resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
