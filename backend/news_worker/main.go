// Command news-worker checks company press releases for active rules.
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

	"github.com/jackc/pgx/v5"

	"alert-engine/backend/news_worker/news"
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
	cfg, err := pgx.ParseConfig("")
	password, pErr := os.ReadFile(os.Getenv("PGPASSWORD_FILE"))
	key, kErr := os.ReadFile(os.Getenv("TWELVE_DATA_KEY_FILE"))
	if err != nil || pErr != nil || kErr != nil || strings.TrimSpace(string(password)) == "" || strings.TrimSpace(string(key)) == "" {
		log.Error("check database settings and secret files")
		return 1
	}
	cfg.Password = strings.TrimSpace(string(password))
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	news.Run(ctx, cfg, client, strings.TrimSpace(string(key)), log)
	return 0
}
