package repository

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"alert-engine/backend/stream_worker/internal/stream"
	"alert-engine/backend/stream_worker/internal/stream/candle"
	"alert-engine/backend/stream_worker/internal/stream/worker"
)

// Embed the candle book so checkpoints written before replay remain readable.
type checkpoint struct {
	candle.Book
	Pending *worker.Backlog `json:"pending,omitempty"`
}

type stateRow struct {
	Symbol  string          `json:"symbol"`
	Tick    time.Time       `json:"tick_dt"`
	Extra   int             `json:"tick_extra_ns"`
	Price   string          `json:"price"`
	Matches map[string]bool `json:"matches"`
	Book    checkpoint      `json:"book"`
}

// Restore loads the most recent committed state, or an empty state for a new symbol.
func (s Store) Restore(ctx context.Context, symbol string) (worker.State, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var state worker.State
	err := scan(ctx, s.Pool, "restore_stream_state", `
 SELECT tick_dt,tick_extra_ns,price::text,matches,book FROM alert_engine.t_stream_state
 WHERE symbol=$1`, []any{symbol}, func(rows pgx.Rows) error {
		var extra int
		var raw []byte
		if err := rows.Scan(&state.Timestamp, &extra, &state.Price, &state.Matches, &raw); err != nil {
			return err
		}
		state.Timestamp = state.Timestamp.Add(time.Duration(extra)).UTC()
		if raw != nil {
			var saved checkpoint
			if err := json.Unmarshal(raw, &saved); err != nil {
				return err
			}
			state.Book, state.Pending = saved.Book, saved.Pending
		}
		return nil
	})
	return state, err
}

// Candles returns retained bars from since, or all intervals when since is zero.
func (s Store) Candles(ctx context.Context, symbol string, since time.Time) ([]candle.Bar, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var bars []candle.Bar
	err := scan(ctx, s.Pool, "restore_stream_candles", `
 SELECT '1min',candle_dt,open::text,high::text,low::text,close::text,indicators FROM alert_engine.t_candle_stream_1m WHERE symbol=$1 AND candle_dt >= $2
 UNION ALL SELECT '5min',candle_dt,open::text,high::text,low::text,close::text,indicators FROM alert_engine.t_candle_stream_5m WHERE symbol=$1 AND candle_dt >= $2
 UNION ALL SELECT '1h',candle_dt,open::text,high::text,low::text,close::text,indicators FROM alert_engine.t_candle_stream_1h WHERE symbol=$1 AND candle_dt >= $2
 ORDER BY 2`, []any{symbol, since}, func(rows pgx.Rows) error {
		var b candle.Bar
		if err := rows.Scan(&b.Interval, &b.Start, &b.Open, &b.High, &b.Low, &b.Close, &b.Indicators); err != nil {
			return err
		}
		b.Start = b.Start.UTC()
		bars = append(bars, b)
		return nil
	})
	return bars, err
}

const rowsPerStatement = 1000

var candleTables = [...]struct{ interval, table string }{
	{"1min", "alert_engine.t_candle_stream_1m"},
	{"5min", "alert_engine.t_candle_stream_5m"},
	{"1h", "alert_engine.t_candle_stream_1h"},
}

// Save commits all chunks of a checkpoint together with its candles and alerts.
func (s Store) Save(ctx context.Context, updates []worker.Update) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	committing := false
	defer func() {
		if err != nil && !committing && !errors.Is(err, stream.ErrInvalid) {
			err = errors.Join(stream.ErrRetry, err)
		}
	}()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer stop()
		if e := tx.Rollback(cleanup); e != nil && !errors.Is(e, pgx.ErrTxClosed) {
			err = errors.Join(err, e)
		}
	}()
	for chunk := range slices.Chunk(updates, rowsPerStatement) {
		if err := saveStates(ctx, tx, chunk); err != nil {
			return err
		}
	}
	for _, target := range candleTables {
		if err := saveBars(ctx, tx, updates, target.interval, target.table); err != nil {
			return err
		}
	}
	if err := insertAlerts(ctx, tx, updates); err != nil {
		return err
	}
	committing = true
	return tx.Commit(ctx)
}

func saveStates(ctx context.Context, tx pgx.Tx, updates []worker.Update) error {
	states := make([]stateRow, 0, len(updates))
	positions := make(map[string]int, len(updates))
	var prune []boundary
	for _, u := range updates {
		v := u.State
		state := stateRow{u.Symbol, v.Timestamp.UTC().Truncate(time.Microsecond), v.Timestamp.Nanosecond() % 1000, v.Price.String(), v.Matches, checkpoint{v.Book, v.Pending}}
		if pos, exists := positions[u.Symbol]; exists {
			states[pos] = state
		} else {
			positions[u.Symbol] = len(states)
			states = append(states, state)
		}
		if u.Prune {
			prune = append(prune, boundary{u.Symbol, worker.Cutoff(v.Timestamp)})
		}
	}
	if err := write(ctx, tx, "save_stream_state", `
 INSERT INTO alert_engine.t_stream_state (symbol,tick_dt,tick_extra_ns,price,matches,book)
 SELECT symbol,tick_dt,tick_extra_ns,price,coalesce(matches,'{}'::jsonb),book
 FROM jsonb_to_recordset($1::jsonb) AS b(symbol text,tick_dt timestamptz,tick_extra_ns smallint,price numeric,matches jsonb,book jsonb)
 ORDER BY symbol ON CONFLICT(symbol) DO UPDATE SET
 tick_dt=excluded.tick_dt,tick_extra_ns=excluded.tick_extra_ns,price=excluded.price,matches=excluded.matches,book=excluded.book`, states); err != nil {
		return err
	}
	if len(prune) == 0 {
		return nil
	}
	for _, target := range candleTables {
		if err := write(ctx, tx, "prune_stream_candles", `DELETE FROM `+target.table+` c USING
    jsonb_to_recordset($1::jsonb) AS b(symbol text,cutoff timestamptz)
    WHERE c.symbol=b.symbol AND c.candle_dt<b.cutoff`, prune); err != nil {
			return err
		}
	}
	return nil
}

func saveBars(ctx context.Context, tx pgx.Tx, updates []worker.Update, interval, table string) error {
	type key struct {
		symbol string
		start  time.Time
	}
	var rows []barRow
	positions := make(map[key]int)
	stmt := `INSERT INTO ` + table + ` (symbol,candle_dt,open,high,low,close,indicators)
    SELECT symbol,candle_dt,open,high,low,close,indicators FROM jsonb_to_recordset($1::jsonb)
    AS b(symbol text,candle_dt timestamptz,open numeric,high numeric,low numeric,close numeric,indicators jsonb)
    ON CONFLICT(symbol,candle_dt) DO UPDATE SET open=excluded.open,high=excluded.high,low=excluded.low,close=excluded.close,indicators=excluded.indicators`
	for _, u := range updates {
		if len(u.Bars) == 0 {
			continue
		}
		first := worker.Cutoff(u.State.Timestamp)
		for _, b := range u.Bars {
			if b.Interval != interval || b.Start.Before(first) {
				continue
			}
			row := barRow{u.Symbol, b.Start.UTC(), b.Open, b.High, b.Low, b.Close, numbers(b.Indicators)}
			k := key{row.Symbol, row.Start}
			// PostgreSQL cannot update a conflicting key twice within a single INSERT.
			if pos, exists := positions[k]; exists {
				rows[pos] = row
				continue
			}
			positions[k] = len(rows)
			rows = append(rows, row)
			if len(rows) == rowsPerStatement {
				if err := write(ctx, tx, "save_stream_candles", stmt, rows); err != nil {
					return err
				}
				rows = rows[:0]
				clear(positions)
			}
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return write(ctx, tx, "save_stream_candles", stmt, rows)
}

type boundary struct {
	Symbol string    `json:"symbol"`
	Cutoff time.Time `json:"cutoff"`
}

type barRow struct {
	Symbol     string                 `json:"symbol"`
	Start      time.Time              `json:"candle_dt"`
	Open       decimal.Decimal        `json:"open"`
	High       decimal.Decimal        `json:"high"`
	Low        decimal.Decimal        `json:"low"`
	Close      decimal.Decimal        `json:"close"`
	Indicators map[string]json.Number `json:"indicators"`
}

func numbers(values map[string]decimal.Decimal) map[string]json.Number {
	out := make(map[string]json.Number, len(values))
	for k, v := range values {
		out[k] = json.Number(v.String())
	}
	return out
}

func insertAlerts(ctx context.Context, tx pgx.Tx, updates []worker.Update) error {
	type row struct {
		RuleID     string                 `json:"rule_id"`
		Symbol     string                 `json:"symbol"`
		Triggered  time.Time              `json:"triggered_dt"`
		Extra      int                    `json:"triggered_extra_ns"`
		Detected   time.Time              `json:"detected_dt"`
		Price      string                 `json:"price"`
		Indicators map[string]json.Number `json:"indicators"`
	}
	const stmt = `
 INSERT INTO alert_engine.t_alert(rule_id,symbol,triggered_dt,triggered_extra_ns,detected_dt,price,indicators)
 SELECT * FROM jsonb_to_recordset($1::jsonb) AS a(rule_id uuid,symbol text,triggered_dt timestamptz,
 triggered_extra_ns smallint,detected_dt timestamptz,price numeric,indicators jsonb)`
	var rows []row
	for _, u := range updates {
		for _, a := range u.Alerts {
			rows = append(rows, row{a.RuleID, a.Symbol, a.TriggeredAt.UTC().Truncate(time.Microsecond), a.TriggeredAt.Nanosecond() % 1000, a.DetectedAt.UTC().Truncate(time.Microsecond), a.Price.String(), a.Indicators})
			if len(rows) == rowsPerStatement {
				if err := write(ctx, tx, "insert_alerts", stmt, rows); err != nil {
					return err
				}
				rows = rows[:0]
			}
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return write(ctx, tx, "insert_alerts", stmt, rows)
}
