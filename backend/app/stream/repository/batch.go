package repository

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"alert-engine/backend/app/stream"
	"alert-engine/backend/app/stream/worker"
)

type stateRow struct {
	Symbol  string          `json:"symbol"`
	Tick    time.Time       `json:"tick_dt"`
	Extra   int             `json:"tick_extra_ns"`
	Price   string          `json:"price"`
	Matches map[string]bool `json:"matches,omitempty"`
}

func state(symbol string, s *worker.State) stateRow {
	return stateRow{symbol, s.Timestamp.UTC().Truncate(time.Microsecond), s.Timestamp.Nanosecond() % 1000, s.Price.String(), s.Matches}
}

// Apply locks symbols in database order, including symbols first seen by concurrent requests.
func (s Store) Apply(ctx context.Context, first map[string]stream.Tick, run func(worker.Batch, func([]stream.Alert) error) error) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	committing := false
	defer func() {
		if err != nil && !committing && !errors.Is(err, stream.ErrOrder) && !errors.Is(err, stream.ErrInvalid) && !errors.Is(err, context.Canceled) {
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
	b, err := load(ctx, tx, first)
	if err != nil {
		return err
	}
	if err := run(b, func(alerts []stream.Alert) error { return insertAlerts(ctx, tx, alerts) }); err != nil {
		return err
	}
	rows := make([]stateRow, 0, len(first))
	for symbol, v := range b.States {
		rows = append(rows, state(symbol, v))
	}
	err = write(ctx, tx, "update_stream_state", `
 UPDATE alert_engine.t_stream_state s
 SET tick_dt=b.tick_dt,tick_extra_ns=b.tick_extra_ns,price=b.price,matches=coalesce(b.matches,'{}'::jsonb)
 FROM jsonb_to_recordset($1::jsonb) AS b(symbol text,tick_dt timestamptz,tick_extra_ns smallint,price numeric,matches jsonb)
 WHERE s.symbol=b.symbol`, rows)
	if err != nil {
		return err
	}
	committing = true
	return tx.Commit(ctx)
}

func load(ctx context.Context, tx pgx.Tx, first map[string]stream.Tick) (worker.Batch, error) {
	var b worker.Batch
	rows := make([]stateRow, 0, len(first))
	names := make([]string, 0, len(first))
	for symbol, t := range first {
		rows = append(rows, state(symbol, &worker.State{Timestamp: t.Timestamp, Price: t.Price}))
		names = append(names, symbol)
	}
	err := write(ctx, tx, "ensure_stream_state", `
 INSERT INTO alert_engine.t_stream_state(symbol,tick_dt,tick_extra_ns,price)
 SELECT symbol,tick_dt,tick_extra_ns,price
 FROM jsonb_to_recordset($1::jsonb) AS b(symbol text,tick_dt timestamptz,tick_extra_ns smallint,price numeric)
 ORDER BY symbol ON CONFLICT (symbol) DO NOTHING`, rows)
	if err != nil {
		return b, err
	}
	b.States = make(map[string]*worker.State, len(first))
	err = scan(ctx, tx, "lock_stream_state", `
 SELECT symbol,tick_dt,tick_extra_ns,price::text,matches FROM alert_engine.t_stream_state
 WHERE symbol=ANY($1) ORDER BY symbol FOR UPDATE`, []any{names}, func(rows pgx.Rows) error {
		var symbol string
		var ns int
		var s worker.State
		if err := rows.Scan(&symbol, &s.Timestamp, &ns, &s.Price, &s.Matches); err != nil {
			return err
		}
		s.Timestamp = s.Timestamp.Add(time.Duration(ns))
		b.States[symbol] = &s
		return nil
	})
	if err != nil {
		return b, err
	}
	if len(b.States) != len(names) {
		return b, errors.New("incomplete stream state")
	}
	b.Rules = make(map[string][]worker.Rule)
	err = rules(ctx, tx, names, func(symbol string, r worker.Rule) {
		if b.States[symbol] != nil {
			b.Rules[symbol] = append(b.Rules[symbol], r)
		}
	})
	return b, err
}

func insertAlerts(ctx context.Context, tx pgx.Tx, alerts []stream.Alert) error {
	type row struct {
		RuleID    string    `json:"rule_id"`
		Symbol    string    `json:"symbol"`
		Triggered time.Time `json:"triggered_dt"`
		Extra     int       `json:"triggered_extra_ns"`
		Detected  time.Time `json:"detected_dt"`
		Price     string    `json:"price"`
	}
	rows := make([]row, len(alerts))
	for i, a := range alerts {
		rows[i] = row{a.RuleID, a.Symbol, a.TriggeredAt.UTC().Truncate(time.Microsecond), a.TriggeredAt.Nanosecond() % 1000, a.DetectedAt.Truncate(time.Microsecond), a.Price.String()}
	}
	return write(ctx, tx, "insert_alerts", `
 INSERT INTO alert_engine.t_alert(rule_id,symbol,triggered_dt,triggered_extra_ns,detected_dt,price)
 SELECT * FROM jsonb_to_recordset($1::jsonb) AS a(rule_id uuid,symbol text,triggered_dt timestamptz,
 triggered_extra_ns smallint,detected_dt timestamptz,price numeric)`, rows)
}
