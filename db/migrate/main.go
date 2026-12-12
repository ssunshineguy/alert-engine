// Command migrate prepares the database for the Alert Engine services.
package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"alert-engine/db"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, output io.Writer) int {
	var level slog.LevelVar
	logger := slog.New(slog.NewJSONHandler(output, &slog.HandlerOptions{Level: &level}))
	if value := os.Getenv("LOG_LEVEL"); value != "" {
		if err := level.UnmarshalText([]byte(value)); err != nil {
			logger.Error("invalid LOG_LEVEL")
			return 1
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	applied, err := migrate(ctx)
	if err != nil {
		var pgErr *pgconn.PgError
		switch {
		case errors.As(err, &pgErr):
			logger.Error("database setup failed", "sqlstate", pgErr.Code)
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			logger.Error("database setup interrupted")
		case errors.Is(err, errConfig):
			logger.Error("check PostgreSQL settings and PGPASSWORD_FILE")
		default:
			logger.Error("database setup failed")
		}
		return 1
	}
	logger.Info("database ready", "applied", applied)
	return 0
}

var errConfig = errors.New("invalid database configuration")

func migrate(ctx context.Context) (int, error) {
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		return 0, errors.Join(errConfig, err)
	}
	data, err := os.ReadFile(os.Getenv("PGPASSWORD_FILE"))
	if err != nil {
		return 0, errors.Join(errConfig, err)
	}
	cfg.Password = strings.TrimRight(string(data), "\r\n")
	if cfg.Password == "" {
		return 0, errConfig
	}
	pool := stdlib.OpenDB(*cfg)
	pool.SetMaxOpenConns(2)
	applied, err := db.Migrate(ctx, pool)
	return applied, errors.Join(err, pool.Close())
}
