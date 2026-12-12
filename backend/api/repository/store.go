// Package repository persists rule management data in PostgreSQL.
package repository

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"alert-engine/backend/api/webapi"
	"alert-engine/backend/library/daily"
	"alert-engine/backend/library/marketdata"
)

// Store reuses the bounded connection pool owned by the API command.
type Store struct {
	pool      *pgxpool.Pool
	marketKey string
}

// New connects the repository to an existing application pool.
func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// NewWithMarketKey allows backtests to fetch missing daily observations.
func NewWithMarketKey(pool *pgxpool.Pool, key string) *Store {
	return &Store{pool: pool, marketKey: key}
}

func (s *Store) run(ctx context.Context, name string, n int, execute func(context.Context) (int64, error)) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	log := webapi.Logger(ctx).With("query_name", name)
	level := slog.LevelInfo
	if name == "check_connection" {
		level = slog.LevelDebug
	}
	start := time.Now()
	log.Log(ctx, level, "Start SQL "+name, "argument_count", n)
	count, err := execute(ctx)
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
		case "22003", "22021", "22P05", "23514", "54000":
			return errors.Join(webapi.ErrInvalid, err)
		}
	} else {
		log.Info(msg, "duration_ms", ms, "outcome", "error", "error_type", fmt.Sprintf("%T", err))
	}
	return errors.Join(webapi.ErrUnavailable, err)
}

func (s *Store) single(ctx context.Context, name, stmt string, dest any, args ...any) error {
	return s.run(ctx, name, len(args), func(ctx context.Context) (int64, error) {
		err := s.pool.QueryRow(ctx, stmt, args...).Scan(dest)
		return 1, err
	})
}

func list[T any](ctx context.Context, s *Store, name, stmt string, args ...any) ([]T, error) {
	var result []T
	err := s.run(ctx, name, len(args), func(ctx context.Context) (int64, error) {
		rows, err := s.pool.Query(ctx, stmt, args...)
		if err != nil {
			return 0, err
		}
		result, err = pgx.CollectRows(rows, pgx.RowToStructByPos[T])
		return int64(len(result)), err
	})
	return result, err
}

// Ready checks connectivity without involving business tables.
func (s *Store) Ready(ctx context.Context) error {
	var one int
	return s.single(ctx, "check_connection", "SELECT 1", &one)
}

// Login leaves an existing user's ID and creation time intact.
func (s *Store) Login(ctx context.Context, login string) error {
	return s.run(ctx, "create_user", 1, func(ctx context.Context) (int64, error) {
		tag, err := s.pool.Exec(ctx, `INSERT INTO alert_engine.t_user (login) VALUES ($1)
   ON CONFLICT (login) DO NOTHING`, login)
		return tag.RowsAffected(), err
	})
}

// CreateRule resolves a concurrent first login and creates the rule in one statement.
func (s *Store) CreateRule(ctx context.Context, login string, r webapi.Rule) (string, error) {
	var id string
	err := s.single(ctx, "create_rule", `
 WITH owner AS (
   INSERT INTO alert_engine.t_user (login) VALUES ($1)
   ON CONFLICT (login) DO UPDATE SET login=EXCLUDED.login
   RETURNING id
 ), created AS (
 INSERT INTO alert_engine.t_rule (user_id,name,symbols,condition,mode)
 SELECT id,$2,$3,$4,$5 FROM owner RETURNING id, CASE WHEN mode='daily' THEN pg_notify('daily_rule_created','') END
 )
 SELECT id::text FROM created`, &id, login, r.Name, r.Symbols, r.Condition, r.Mode)
	return id, err
}

// ListRules returns active rules for one login, newest first.
func (s *Store) ListRules(ctx context.Context, login string) ([]webapi.Rule, error) {
	return list[webapi.Rule](ctx, s, "list_rules", `
 SELECT r.id::text, r.name, r.symbols, r.condition, r.mode
 FROM alert_engine.t_rule r JOIN alert_engine.t_user u ON u.id=r.user_id
 WHERE u.login=$1 AND r.deleted_dt IS NULL
 ORDER BY r.create_dt DESC,r.id DESC`, login)
}

// DeleteRule hides missing, previously deleted and foreign rules behind one result.
func (s *Store) DeleteRule(ctx context.Context, login, id string) (bool, error) {
	key, err := uuid.Parse(id)
	if err != nil {
		return false, nil
	}
	var deleted bool
	err = s.run(ctx, "delete_rule", 2, func(ctx context.Context) (int64, error) {
		tag, err := s.pool.Exec(ctx, `
  UPDATE alert_engine.t_rule r SET deleted_dt=clock_timestamp()
  FROM alert_engine.t_user u WHERE r.user_id=u.id AND u.login=$1
  AND r.id=$2 AND r.deleted_dt IS NULL`, login, key.String())
		deleted = tag.RowsAffected() == 1
		return tag.RowsAffected(), err
	})
	return deleted, err
}

// Instruments matches literal text, including percent signs and underscores.
func (s *Store) Instruments(ctx context.Context, query string, limit int, mode string) ([]webapi.Instrument, error) {
	const active = `
 SELECT symbol,name,type FROM alert_engine.t_instrument WHERE is_active
 AND ($1::text = '' OR (octet_length(symbol) <= 1024 AND symbol !~ '[,\r\n]'))
 AND ($1 NOT IN ('daily','news') OR NOT starts_with(symbol, 'EVAL:'))`
	if query == "" {
		return list[webapi.Instrument](ctx, s, "list_instruments", active+`
 ORDER BY symbol LIMIT nullif($2::integer,0)`, mode, limit)
	}
	return list[webapi.Instrument](ctx, s, "search_instruments", active+`
 AND (strpos(lower(symbol),lower($3))>0 OR strpos(lower(name),lower($3))>0)
 ORDER BY (lower(symbol)=lower($3)) DESC, starts_with(lower(symbol),lower($3)) DESC, symbol
 LIMIT $2`, mode, limit, query)
}

// Metrics returns active parameter definitions from the catalog.
func (s *Store) Metrics(ctx context.Context) ([]webapi.Metric, error) {
	return list[webapi.Metric](ctx, s, "list_metrics", `
 SELECT code,name,parameters FROM alert_engine.t_metric WHERE is_active ORDER BY code`)
}

// ListAlerts includes historical firings even after a rule has been removed.
func (s *Store) ListAlerts(ctx context.Context, login string, since time.Time) ([]webapi.Alert, error) {
	if since.Nanosecond()%1000 != 0 {
		since = since.Truncate(time.Microsecond).Add(time.Microsecond)
	}
	var result []webapi.Alert
	err := s.run(ctx, "list_alerts", 2, func(ctx context.Context) (int64, error) {
		rows, err := s.pool.Query(ctx, `
 WITH owned AS (
   SELECT r.id FROM alert_engine.t_rule r JOIN alert_engine.t_user u ON u.id=r.user_id WHERE u.login=$1
 )
 SELECT a.id::text AS alert_id, a.rule_id::text, a.symbol, a.triggered_dt, a.triggered_extra_ns,
        a.detected_dt, a.price::text, a.indicators, '', '', ''
 FROM alert_engine.t_alert a JOIN owned r ON r.id=a.rule_id WHERE a.detected_dt >= $2
 UNION ALL
 SELECT a.id::text, a.rule_id::text, a.symbol, n.published_dt, 0::smallint,
        a.detected_dt, '0', NULL, n.external_id, n.title, n.source
 FROM alert_engine.t_news_alert a JOIN owned r ON r.id=a.rule_id
 JOIN alert_engine.t_news n ON n.id=a.news_id WHERE a.detected_dt >= $2
 ORDER BY detected_dt,alert_id`, login, since)
		if err != nil {
			return 0, err
		}
		var a webapi.Alert
		var ns int
		_, err = pgx.ForEachRow(rows, []any{&a.ID, &a.RuleID, &a.Symbol, &a.TriggeredAt, &ns, &a.DetectedAt, &a.Price, &a.Indicators, &a.NewsID, &a.Title, &a.Source}, func() error {
			a.TriggeredAt = a.TriggeredAt.UTC().Add(time.Duration(ns))
			a.DetectedAt = a.DetectedAt.UTC()
			result = append(result, a)
			return nil
		})
		return int64(len(result)), err
	})
	return result, err
}

// Backtest reports no match for foreign or deleted rules before accessing market data.
func (s *Store) Backtest(ctx context.Context, login, id string, days int) ([]daily.Result, bool, error) {
	key, err := uuid.Parse(id)
	if err != nil {
		return nil, false, nil
	}
	type inputs struct {
		Symbols   []string
		Condition []byte
	}
	rules, err := list[inputs](ctx, s, "backtest_rule", `
 SELECT r.symbols, r.condition
 FROM alert_engine.t_rule r JOIN alert_engine.t_user u ON u.id=r.user_id
 WHERE u.login=$1 AND r.id=$2 AND r.deleted_dt IS NULL`, login, key.String())
	if err != nil || len(rules) == 0 {
		return nil, false, err
	}
	rule := rules[0]
	results, err := daily.Backtest(marketdata.WithLogger(ctx, webapi.Logger(ctx)), s.pool, rule.Symbols, rule.Condition, days, s.marketKey)
	return results, true, err
}
