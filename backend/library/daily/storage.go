package daily

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"alert-engine/backend/library/condition"
	"alert-engine/backend/library/marketdata"
)

func instrumentKind(ctx context.Context, db marketdata.Database, symbol string) (string, error) {
	var kind string
	err := marketdata.Query(ctx, "get_instrument_kind", 1, func(ctx context.Context) (int64, error) {
		err := db.QueryRow(ctx, `SELECT type FROM alert_engine.t_instrument WHERE symbol=$1`, symbol).Scan(&kind)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 1, err
	})
	return kind, err
}

func storedCandles(ctx context.Context, conn marketdata.Database, symbol, cutoff string, size int) ([]Day, error) {
	var result []Day
	err := marketdata.Query(ctx, "list_closed_candles", 3, func(ctx context.Context) (int64, error) {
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
func saveIndicator(ctx context.Context, conn marketdata.Database, symbol, key string, values observations) error {
	return marketdata.Query(ctx, "save_daily_indicator", 3, func(ctx context.Context) (int64, error) {
		tag, err := conn.Exec(ctx, `UPDATE alert_engine.t_daily_candle AS c
 SET indicators=c.indicators || jsonb_build_object($2::text, v.value)
 FROM jsonb_each($3::jsonb) AS v
 WHERE c.symbol=$1 AND c.date=v.key::date AND NOT (c.indicators ? $2::text)`, symbol, key, values)
		return tag.RowsAffected(), err
	})
}
