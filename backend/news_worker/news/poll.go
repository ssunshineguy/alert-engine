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

// Interval is the minimum time between successful checks of a symbol.
const Interval = 10 * time.Minute

// Poll processes each active symbol once. A failed page leaves the previous
// checkpoint in place so the next run can safely replay completed pages.
func Poll(ctx context.Context, conn *pgx.Conn, client *http.Client, key string, end time.Time, log *slog.Logger) error {
	ctx = marketdata.WithLogger(ctx, log)
	subs, err := subscriptions(ctx, conn)
	if err != nil {
		return err
	}
	p := provider{client, key}
	var failed error
	for _, s := range subs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.Checked != nil && end.Before(s.Checked.Add(Interval)) {
			continue
		}
		if err := p.sync(ctx, conn, s, end); err != nil {
			if errors.Is(err, marketdata.ErrLimit) || conn.IsClosed() {
				return err
			}
			failed = err
			log.WarnContext(ctx, "press release refresh failed")
		}
	}
	return failed
}

func (s subscription) window(end time.Time) (time.Time, time.Time) {
	start := s.Created
	reconciled := end
	if s.Checked != nil {
		// Review a week of late publications once per day, in addition to
		// replaying the entire downtime and a day of overlap on ordinary polls.
		lower := s.Checked.Add(-24 * time.Hour)
		if s.Reconciled == nil || end.Sub(*s.Reconciled) >= 24*time.Hour {
			lower = lower.Add(-6 * 24 * time.Hour)
		} else {
			reconciled = *s.Reconciled
		}
		if lower.After(start) {
			start = lower
		}
	}
	return start, reconciled
}

func (p provider) sync(ctx context.Context, conn *pgx.Conn, s subscription, end time.Time) error {
	start, reconciled := s.window(end)
	for page := 1; ; page++ {
		if err := marketdata.Reserve(ctx, conn); err != nil {
			return err
		}
		items, err := p.fetch(ctx, s.Symbol, start, end, page)
		if errors.Is(err, marketdata.ErrLimit) {
			return errors.Join(err, marketdata.Block(ctx, conn))
		}
		if err != nil {
			return err
		}
		if err := save(ctx, conn, s.Symbol, items); err != nil {
			return err
		}
		if len(items) < pageSize {
			return checkpoint(ctx, conn, s.Symbol, end, reconciled)
		}
	}
}
