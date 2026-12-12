package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"alert-engine/backend/app/daily"
)

// A 30-day backtest needs the preceding close to detect a crossing on day one.
const candleWindow = 31

type instrument struct {
	symbol, kind string
	dates        []string
}

func (i instrument) currency() bool {
	return daily.IsCurrency(i.symbol, i.kind)
}

type retry struct {
	date  string
	after time.Time
}

func nextMinute(t time.Time) time.Time { return t.Truncate(time.Minute).Add(time.Minute) }

type refresh struct {
	schedule marketDay
	source   *provider
	ny       *time.Location
	log      *slog.Logger
	pending  map[string]retry
}

func (j *refresh) refreshRules(ctx context.Context, cfg *pgx.ConnConfig, now time.Time, initialOnly bool) (result error) {
	ctx = daily.WithLogger(ctx, j.log)
	start, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(start, cfg)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		result = errors.Join(result, conn.Close(closeCtx))
	}()
	j.source.conn = conn
	defer func() { j.source.conn = nil }()
	db := store{conn, j.log}
	locked, err := db.lock(start)
	if err != nil || !locked {
		return err
	}
	if !initialOnly {
		if err := db.cleanup(ctx); err != nil {
			return err
		}
	}
	rules, err := db.dailyRules(ctx, initialOnly)
	if err != nil {
		return err
	}
	items, err := db.list(ctx, slices.Collect(maps.Keys(rules)))
	if err != nil {
		return err
	}
	var equityDate string
	for _, i := range items {
		if !i.currency() {
			equityDate, err = j.equityDate(ctx, now.In(j.ny))
			if err != nil {
				return err
			}
			break
		}
	}
	next := j.pending
	if !initialOnly || next == nil {
		next = make(map[string]retry)
	}
	for _, i := range items {
		if r, ok := j.pending[i.symbol]; ok && now.Before(r.after) {
			next[i.symbol] = r
		}
	}
	j.pending = next
	updated, failed := 0, 0
	for _, i := range items {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		date := equityDate
		if i.currency() {
			date = currencyDate(now)
		}
		fresh, err := j.update(ctx, db, &i, now, date)
		if err != nil {
			if errors.Is(err, errLimit) || conn.IsClosed() || ctx.Err() != nil {
				return err
			}
			j.log.Warn("series unavailable", "error_type", classify(err))
			failed++
			next[i.symbol] = retry{date, now.Add(5 * time.Minute)}
		} else if fresh {
			updated++
		}
		for _, r := range rules[i.symbol] {
			// A failed refresh cannot establish the latest available close.
			if r.last == "" && !fresh && (len(i.dates) == 0 || i.dates[len(i.dates)-1] < date) {
				continue
			}
			if err := j.evaluate(ctx, db, i, r, date); err != nil {
				if errors.Is(err, errLimit) || conn.IsClosed() || ctx.Err() != nil {
					return err
				}
				j.log.Warn("daily rule postponed", "error_type", classify(err))
				failed++
			}
		}
	}
	j.log.Info("daily refresh complete", "symbols", len(items), "refreshed", updated, "failed", failed)
	return nil
}

func (j *refresh) update(ctx context.Context, db store, i *instrument, now time.Time, date string) (bool, error) {
	if len(i.dates) == candleWindow && i.dates[len(i.dates)-1] >= date {
		return false, nil
	}
	if r := j.pending[i.symbol]; r.date == date && now.Before(r.after) {
		return false, nil
	}
	candles, err := j.source.fetch(ctx, i.symbol, now, date)
	if err != nil || len(candles) == 0 {
		return false, err
	}
	if err := db.save(ctx, i.symbol, candles); err != nil {
		return false, err
	}
	for _, c := range candles {
		i.dates = append(i.dates, c.Date)
		if c.Date == date {
			j.pending[i.symbol] = retry{date, now.Add(30 * time.Minute)}
		}
	}
	slices.Sort(i.dates)
	i.dates = slices.Compact(i.dates)
	if len(i.dates) > candleWindow {
		i.dates = i.dates[len(i.dates)-candleWindow:]
	}
	return true, nil
}
