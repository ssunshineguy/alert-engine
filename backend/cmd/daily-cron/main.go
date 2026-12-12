// Command daily-cron refreshes closed daily candles for active rules.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx)
	stop()
	os.Exit(code)
}

func run(ctx context.Context) int {
	var level slog.LevelVar
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: &level}))
	if v := os.Getenv("LOG_LEVEL"); v != "" && level.UnmarshalText([]byte(v)) != nil {
		log.Error("invalid LOG_LEVEL")
		return 1
	}
	cfg, err := pgxpool.ParseConfig("")
	password, pErr := os.ReadFile(os.Getenv("PGPASSWORD_FILE"))
	key, kErr := os.ReadFile(os.Getenv("TWELVE_DATA_KEY_FILE"))
	if err != nil || pErr != nil || kErr != nil || strings.TrimSpace(string(password)) == "" || strings.TrimSpace(string(key)) == "" {
		log.Error("check database settings and secret files")
		return 1
	}
	cfg.ConnConfig.Password = strings.TrimSpace(string(password))
	cfg.MaxConns = 10
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		log.Error("cannot initialize daily database pool")
		return 1
	}
	defer pool.Close()
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		log.Error("missing time zone data")
		return 1
	}
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	job := &refresh{source: &provider{pool: pool, client: client, key: strings.TrimSpace(string(key)), endpoint: "https://api.twelvedata.com"}, ny: ny, log: log}
	job.serve(ctx, cfg.ConnConfig)
	return 0
}
