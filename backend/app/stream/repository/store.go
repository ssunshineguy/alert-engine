// Package repository serializes concurrent writers on PostgreSQL symbol rows.
package repository

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"alert-engine/backend/app/stream"
	"alert-engine/backend/app/stream/condition"
	"alert-engine/backend/app/stream/worker"
)

// Store borrows the pool owned by the worker command.
type Store struct{ Pool *pgxpool.Pool }

func query(ctx context.Context, name string, n int, fn func() (int64, error)) error {
	log := stream.Logger(ctx).With("query_name", name)
	level := slog.LevelInfo
	if name == "check_connection" {
		level = slog.LevelDebug
	}
	start := time.Now()
	log.Log(ctx, level, "Start SQL "+name, "argument_count", n)
	count, err := fn()
	ms := time.Since(start).Milliseconds()
	msg := fmt.Sprintf("End SQL %s duration %d ms", name, ms)
	if err == nil {
		outcome := "ok"
		if count == 0 {
			outcome = "no_rows"
		}
		log.Log(ctx, level, msg, "duration_ms", ms, "outcome", outcome, "row_count", count)
		return nil
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		log.Info(msg, "duration_ms", ms, "outcome", "error", "sqlstate", pg.Code)
		switch pg.Code {
		case "22003", "22021", "22P05", "54000":
			return errors.Join(stream.ErrInvalid, err)
		}
	} else {
		log.Info(msg, "duration_ms", ms, "outcome", "error", "error_type", fmt.Sprintf("%T", err))
	}
	return err
}

type querier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func scan(ctx context.Context, q querier, name, sql string, args []any, visit func(pgx.Rows) error) error {
	return query(ctx, name, len(args), func() (int64, error) {
		rows, err := q.Query(ctx, sql, args...)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		var count int64
		for rows.Next() {
			if err := visit(rows); err != nil {
				return count, err
			}
			count++
		}
		return count, rows.Err()
	})
}

func write(ctx context.Context, tx pgx.Tx, name, sql string, arg any) error {
	return query(ctx, name, 1, func() (int64, error) {
		tag, err := tx.Exec(ctx, sql, arg)
		return tag.RowsAffected(), err
	})
}

// Ready checks the same pool used by tick processing.
func (s Store) Ready(ctx context.Context) error {
	return query(ctx, "check_connection", 0, func() (int64, error) {
		var one int
		return 1, s.Pool.QueryRow(ctx, "SELECT 1").Scan(&one)
	})
}

func rules(ctx context.Context, q querier, symbols []string, add func(string, worker.Rule)) error {
	return scan(ctx, q, "select_stream_rules", `
 SELECT id::text,symbols,condition FROM alert_engine.t_rule
 WHERE deleted_dt IS NULL AND COALESCE(mode,'stream')='stream'
 AND ($1::text[] IS NULL OR symbols && $1)
 ORDER BY id`, []any{symbols}, func(rows pgx.Rows) error {
		var id string
		var names []string
		var raw []byte
		if err := rows.Scan(&id, &names, &raw); err != nil {
			return err
		}
		compiled, err := condition.Compile(raw)
		if errors.Is(err, condition.ErrUnsupported) {
			return nil
		}
		if err != nil {
			stream.Logger(ctx).Warn("skipped invalid stored price rule")
			return nil
		}
		slices.Sort(names)
		for _, symbol := range slices.Compact(names) {
			add(symbol, worker.Rule{ID: id, Condition: compiled})
		}
		return nil
	})
}

// Symbols excludes synthetic instruments and rules that require non-price data.
func (s Store) Symbols(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var result []string
	seen := map[string]bool{}
	err := rules(ctx, s.Pool, nil, func(symbol string, _ worker.Rule) {
		if !seen[symbol] && !strings.HasPrefix(symbol, "EVAL:") {
			seen[symbol] = true
			result = append(result, symbol)
		}
	})
	slices.Sort(result)
	return result, err
}
