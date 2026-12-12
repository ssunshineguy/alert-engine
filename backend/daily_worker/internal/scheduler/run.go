// Package scheduler refreshes daily market data and evaluates active rules.
package scheduler

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Run listens for rule changes and refreshes instruments until cancellation.
func Run(ctx context.Context, cfg *pgx.ConnConfig, pool *pgxpool.Pool, client *http.Client, key string, ny *time.Location, log *slog.Logger) {
	job := &refresh{source: &provider{pool: pool, client: client, key: key, endpoint: "https://api.twelvedata.com"}, ny: ny, log: log}
	job.serve(ctx, cfg)
}
