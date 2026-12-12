package news

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"alert-engine/backend/library/marketdata"
)

// Run polls subscriptions until cancellation and closes each cycle's connection.
func Run(ctx context.Context, cfg *pgx.ConnConfig, client *http.Client, key string, log *slog.Logger) {
	cfg.ConnectTimeout = 5 * time.Second
	for ctx.Err() == nil {
		now := time.Now().UTC().Truncate(time.Second)
		conn, err := pgx.ConnectConfig(ctx, cfg)
		if err == nil {
			err = Poll(ctx, conn, client, key, now, log)
			closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			if conn.Close(closeCtx) != nil {
				log.Warn("news database close failed")
			}
			cancel()
		}
		// Recheck local due times after restarts without polling each symbol early.
		next := now.Add(time.Minute)
		if err != nil && ctx.Err() == nil {
			log.Warn("news poll incomplete", "rate_limited", errors.Is(err, marketdata.ErrLimit))
			next = time.Now().UTC().Truncate(time.Minute).Add(time.Minute)
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Until(next)):
		}
	}
}
