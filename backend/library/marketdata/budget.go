// Package marketdata shares the provider budget and database instrumentation across services.
package marketdata

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrLimit blocks further provider calls until the next UTC minute.
var ErrLimit = errors.New("market data request budget exhausted")

// Database is satisfied by the scheduler connection and the API pool.
type Database interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

type loggerKey struct{}

// WithLogger passes the request or job logger to market data storage operations.
func WithLogger(ctx context.Context, logger *slog.Logger) context.Context {
	return context.WithValue(ctx, loggerKey{}, logger)
}

// Query runs a market storage operation with a deadline and structured logging.
func Query(ctx context.Context, name string, n int, run func(context.Context) (int64, error)) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	start := time.Now()
	log, _ := ctx.Value(loggerKey{}).(*slog.Logger)
	if log == nil {
		log = slog.Default()
	}
	log = log.With("query_name", name)
	log.InfoContext(ctx, "Start SQL "+name, "argument_count", n)
	count, err := run(ctx)
	ms := time.Since(start).Milliseconds()
	msg := fmt.Sprintf("End SQL %s duration %d ms", name, ms)
	if err != nil {
		field, class := "error_type", fmt.Sprintf("%T", err)
		var pg *pgconn.PgError
		if errors.As(err, &pg) {
			field, class = "sqlstate", pg.Code
		}
		log.ErrorContext(ctx, msg, "duration_ms", ms, "outcome", "error", field, class)
		return err
	}
	outcome := "ok"
	if count == 0 {
		outcome = "no_rows"
	}
	log.InfoContext(ctx, msg, "duration_ms", ms, "outcome", outcome, "row_count", count)
	return nil
}

type batchKey struct{}

// WithMarketBatch stops new HTTP requests in this batch as soon as one
// caller sees a 429, even while Block waits for a database connection.
func WithMarketBatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, batchKey{}, new(atomic.Bool))
}

// Reserve charges an API request against the same minute as the scheduler.
func Reserve(ctx context.Context, conn Database) error {
	blocked, _ := ctx.Value(batchKey{}).(*atomic.Bool)
	if blocked != nil && blocked.Load() {
		return ErrLimit
	}
	err := Query(ctx, "reserve_market_credit", 0, func(ctx context.Context) (int64, error) {
		tag, err := conn.Exec(ctx, `
 INSERT INTO alert_engine.t_market_budget AS budget(id,minute_dt,used)
 VALUES(1,date_trunc('minute',clock_timestamp()),1)
 ON CONFLICT(id) DO UPDATE SET minute_dt=excluded.minute_dt,
 used=CASE WHEN budget.minute_dt < excluded.minute_dt THEN 1 ELSE budget.used+1 END
 WHERE budget.minute_dt < excluded.minute_dt
 OR (budget.minute_dt=excluded.minute_dt AND budget.used<610)`)
		if err == nil && tag.RowsAffected() == 0 {
			return 0, ErrLimit
		}
		return tag.RowsAffected(), err
	})
	if blocked != nil {
		if errors.Is(err, ErrLimit) {
			blocked.Store(true)
		}
		if err == nil && blocked.Load() {
			return ErrLimit
		}
	}
	return err
}

// Block shares a provider 429 across the scheduler and all API instances.
func Block(ctx context.Context, conn Database) error {
	if blocked, ok := ctx.Value(batchKey{}).(*atomic.Bool); ok {
		blocked.Store(true)
	}
	// The provider limit survives client cancellation. Query sets a fresh five-second deadline.
	return Query(context.WithoutCancel(ctx), "block_market_requests", 0, func(ctx context.Context) (int64, error) {
		tag, err := conn.Exec(ctx, `INSERT INTO alert_engine.t_market_budget(id,minute_dt,used)
 VALUES(1,date_trunc('minute',clock_timestamp()),610)
 ON CONFLICT(id) DO UPDATE SET minute_dt=excluded.minute_dt,used=610`)
		return tag.RowsAffected(), err
	})
}
