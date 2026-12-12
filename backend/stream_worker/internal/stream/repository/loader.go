package repository

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"alert-engine/backend/library/condition"
	"alert-engine/backend/stream_worker/internal/stream"
	"alert-engine/backend/stream_worker/internal/stream/worker"
)

type Loader struct {
	Store
	waiters chan chan error
}

func NewLoader(store Store) *Loader { return &Loader{Store: store, waiters: make(chan chan error, 32)} }

// Sync puts a PostgreSQL round trip after any rule creation acknowledged before this batch.
func (l *Loader) Sync(ctx context.Context) error {
	done := make(chan error, 1)
	select {
	case l.waiters <- done:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *Loader) Run(ctx context.Context, reload func([]string, []worker.Rule)) {
	for ctx.Err() == nil {
		if err := l.listen(ctx, reload); err != nil && ctx.Err() == nil {
			stream.Logger(ctx).Warn("Reconnecting stream rule listener")
			select {
			case <-ctx.Done():
				return
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
}

func (l *Loader) listen(ctx context.Context, reload func([]string, []worker.Rule)) error {
	cfg := l.Pool.Config().ConnConfig.Copy()
	pending := make(map[string]bool)
	cfg.OnNotification = func(_ *pgconn.PgConn, n *pgconn.Notification) { pending[n.Payload] = true }
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if err := conn.Close(cleanup); err != nil {
			stream.Logger(ctx).Warn("Rule listener close failed")
		}
	}()
	listen, cancel := context.WithTimeout(ctx, 4*time.Second)
	_, err = conn.Exec(listen, "LISTEN stream_rule_changed")
	cancel()
	if err != nil {
		return err
	}
	// Listen before the snapshot so no concurrent commit falls between them.
	if err = l.refresh(ctx, nil, reload); err != nil {
		return err
	}
	for ctx.Err() == nil {
		window, stop := context.WithTimeout(ctx, 10*time.Millisecond)
		for window.Err() == nil {
			if err := conn.PgConn().WaitForNotification(window); err != nil && !errors.Is(err, context.DeadlineExceeded) {
				stop()
				return err
			}
		}
		stop()
		n := len(l.waiters)
		if n == 0 && len(pending) == 0 {
			continue
		}
		if n > 0 {
			ping, finish := context.WithTimeout(ctx, 2*time.Second)
			err = conn.Ping(ping)
			finish()
		}
		if err == nil && len(pending) > 0 {
			ids := slices.Collect(maps.Keys(pending))
			clear(pending)
			err = l.refresh(ctx, ids, reload)
		}
		for range n {
			done := <-l.waiters
			done <- err
		}
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (l *Loader) refresh(ctx context.Context, ids []string, reload func([]string, []worker.Rule)) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var active []worker.Rule
	sql := `SELECT id::text,symbols,condition FROM alert_engine.t_rule
 WHERE deleted_dt IS NULL AND mode='stream'`
	var args []any
	if ids != nil {
		sql += " AND id=ANY($1::uuid[])"
		args = []any{ids}
	}
	err := scan(ctx, l.Pool, "select_stream_rules", sql, args, func(rows pgx.Rows) error {
		var r worker.Rule
		var raw []byte
		if err := rows.Scan(&r.ID, &r.Symbols, &raw); err != nil {
			return err
		}
		compiled, err := condition.Compile(raw)
		if err != nil {
			stream.Logger(ctx).Warn("Skipped invalid stored stream rule")
			return nil
		}
		r.Condition = compiled
		active = append(active, r)
		return nil
	})
	if err == nil {
		reload(ids, active)
	}
	return err
}
