package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"alert-engine/backend/library/marketdata"
)

func classify(err error) string {
	var pg *pgconn.PgError
	switch {
	case errors.As(err, &pg):
		return pg.Code
	case errors.Is(err, errForbidden):
		return "forbidden"
	case errors.Is(err, errLimit):
		return "rate_limit"
	case errors.Is(err, errPayload):
		return "invalid_series"
	case errors.Is(err, errProvider):
		return "provider"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "io"
	}
}

type store struct {
	conn marketdata.Database
	log  *slog.Logger
}

func (s store) query(ctx context.Context, name string, n int, fn func(context.Context) (int64, error)) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	log := s.log.With("query_name", name)
	start := time.Now()
	log.Info("Start SQL "+name, "argument_count", n)
	count, err := fn(ctx)
	ms := time.Since(start).Milliseconds()
	msg := fmt.Sprintf("End SQL %s duration %d ms", name, ms)
	if err != nil {
		var pg *pgconn.PgError
		field := "error_type"
		if errors.As(err, &pg) {
			field = "sqlstate"
		}
		log.Error(msg, "duration_ms", ms, "outcome", "error", field, classify(err))
	} else {
		log.Info(msg, "duration_ms", ms, "outcome", "ok", "row_count", count)
	}
	return err
}

func (s store) lock(ctx context.Context) (bool, error) {
	var ok bool
	err := s.query(ctx, "lock_daily_refresh", 0, func(ctx context.Context) (int64, error) {
		return 1, s.conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(771401724509)`).Scan(&ok)
	})
	return ok, err
}

func (s store) list(ctx context.Context, symbols []string) ([]instrument, error) {
	var items []instrument
	err := s.query(ctx, "list_daily_symbols", 1, func(ctx context.Context) (int64, error) {
		rows, err := s.conn.Query(ctx, `
 WITH wanted AS (SELECT unnest($1::text[]) AS symbol)
 SELECT w.symbol, coalesce(i.type,''), array_remove(array_agg(to_char(c.date,'YYYY-MM-DD') ORDER BY c.date),NULL)
 FROM wanted w LEFT JOIN alert_engine.t_instrument i USING(symbol)
 LEFT JOIN alert_engine.t_daily_candle c USING(symbol)
 WHERE w.symbol NOT LIKE 'EVAL:%' AND coalesce(i.is_active,true)
 GROUP BY w.symbol,i.type ORDER BY max(c.date) NULLS FIRST,w.symbol`, symbols)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		for rows.Next() {
			var i instrument
			if err := rows.Scan(&i.symbol, &i.kind, &i.dates); err != nil {
				return 0, err
			}
			items = append(items, i)
		}
		return int64(len(items)), rows.Err()
	})
	return items, err
}

func (s store) save(ctx context.Context, symbol string, series []candle) error {
	data, err := json.Marshal(series)
	if err != nil {
		return err
	}
	return s.query(ctx, "save_daily_candles", 3, func(ctx context.Context) (int64, error) {
		tag, err := s.conn.Exec(ctx, `
 WITH incoming AS (
 SELECT * FROM jsonb_to_recordset($2::jsonb) AS b(datetime date,open numeric,high numeric,low numeric,close numeric,volume numeric)
 WHERE EXISTS (SELECT FROM alert_engine.t_rule WHERE deleted_dt IS NULL AND mode='daily' AND $1=ANY(symbols))
 AND NOT EXISTS (SELECT FROM alert_engine.t_instrument WHERE symbol=$1 AND NOT is_active)
 ), corrected AS (
 SELECT min(i.datetime) AS first_day FROM incoming i
 JOIN alert_engine.t_daily_candle c ON c.symbol=$1 AND c.date=i.datetime
 WHERE (c.open,c.high,c.low,c.close,c.volume) IS DISTINCT FROM (i.open,i.high,i.low,i.close,i.volume)
 ), keep AS (
 SELECT datetime AS date FROM incoming
 UNION SELECT date FROM alert_engine.t_daily_candle WHERE symbol=$1
 ORDER BY date DESC LIMIT $3
 ), expired AS (
 DELETE FROM alert_engine.t_daily_candle WHERE symbol=$1 AND date NOT IN (SELECT date FROM keep)
 )
 INSERT INTO alert_engine.t_daily_candle AS old (symbol,date,open,high,low,close,volume)
 SELECT $1,datetime,open,high,low,close,volume FROM incoming WHERE datetime IN (SELECT date FROM keep)
 ON CONFLICT(symbol,date) DO UPDATE SET open=excluded.open, high=excluded.high, low=excluded.low,
 close=excluded.close, volume=excluded.volume, indicators='{}'
 WHERE (old.open,old.high,old.low,old.close,old.volume) IS DISTINCT FROM
 (excluded.open,excluded.high,excluded.low,excluded.close,excluded.volume)
 OR (old.date >= (SELECT first_day FROM corrected) AND old.indicators <> '{}')`, symbol, data, candleWindow)
		return tag.RowsAffected(), err
	})
}

func (s store) cleanup(ctx context.Context) error {
	return s.query(ctx, "delete_unused_candles", 0, func(ctx context.Context) (int64, error) {
		tag, err := s.conn.Exec(ctx, `
 WITH wanted AS (SELECT DISTINCT unnest(symbols) AS symbol FROM alert_engine.t_rule WHERE deleted_dt IS NULL)
 DELETE FROM alert_engine.t_daily_candle c WHERE NOT EXISTS (SELECT FROM wanted WHERE symbol=c.symbol)`)
		return tag.RowsAffected(), err
	})
}
