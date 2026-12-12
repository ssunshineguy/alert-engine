package daily

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/shopspring/decimal"

	"alert-engine/backend/app/stream/condition"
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

// WithLogger passes the request or job logger to daily storage operations.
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
	return Query(ctx, "block_market_requests", 0, func(ctx context.Context) (int64, error) {
		tag, err := conn.Exec(ctx, `INSERT INTO alert_engine.t_market_budget(id,minute_dt,used)
 VALUES(1,date_trunc('minute',clock_timestamp()),610)
 ON CONFLICT(id) DO UPDATE SET minute_dt=excluded.minute_dt,used=610`)
		return tag.RowsAffected(), err
	})
}

func instrumentKind(ctx context.Context, db Database, symbol string) (string, error) {
	var kind string
	err := Query(ctx, "get_instrument_kind", 1, func(ctx context.Context) (int64, error) {
		err := db.QueryRow(ctx, `SELECT type FROM alert_engine.t_instrument WHERE symbol=$1`, symbol).Scan(&kind)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 1, err
	})
	return kind, err
}

func storedCandles(ctx context.Context, conn Database, symbol, cutoff string, size int) ([]Day, error) {
	var result []Day
	err := Query(ctx, "list_closed_candles", 3, func(ctx context.Context) (int64, error) {
		rows, err := conn.Query(ctx, `SELECT to_char(date,'YYYY-MM-DD'),close::text,indicators
 FROM alert_engine.t_daily_candle WHERE symbol=$1 AND date<=$2::text::date ORDER BY date DESC LIMIT $3`, symbol, cutoff, size)
		if err != nil {
			return 0, err
		}
		var date string
		var price decimal.Decimal
		var values []byte
		_, err = pgx.ForEachRow(rows, []any{&date, &price, &values}, func() error {
			indicators := map[string]decimal.Decimal{}
			if err := json.Unmarshal(values, &indicators); err != nil {
				return err
			}
			result = append(result, Day{date, condition.Observation{Price: price, Indicators: indicators}})
			return nil
		})
		return int64(len(result)), err
	})
	return result, err
}

type observations map[string]decimal.Decimal

// Keep only observations belonging to retained candles. Merge in SQL so
// concurrent backtests cannot replace other indicator keys.
func saveIndicator(ctx context.Context, conn Database, symbol, key string, values observations) error {
	return Query(ctx, "save_daily_indicator", 3, func(ctx context.Context) (int64, error) {
		tag, err := conn.Exec(ctx, `UPDATE alert_engine.t_daily_candle AS c
 SET indicators=c.indicators || jsonb_build_object($2::text, v.value)
 FROM jsonb_each($3::jsonb) AS v
 WHERE c.symbol=$1 AND c.date=v.key::date AND NOT (c.indicators ? $2::text)`, symbol, key, values)
		return tag.RowsAffected(), err
	})
}
