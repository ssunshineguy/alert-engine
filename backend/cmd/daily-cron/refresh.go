package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type instrument struct {
	symbol, kind, last string
	count              int
}

func (i instrument) currency() bool {
	switch strings.ToLower(i.kind) {
	case "forex", "crypto", "physical currency", "digital currency", "cryptocurrency":
		return true
	}
	return strings.Contains(i.symbol, "/")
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

func (j *refresh) cycle(ctx context.Context, cfg *pgx.ConnConfig, now time.Time) (result error) {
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
	db := store{conn, j.log}
	locked, err := db.lock(start)
	if err != nil || !locked {
		return err
	}
	if err := db.cleanup(ctx); err != nil {
		return err
	}
	items, err := db.list(ctx)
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
	next := make(map[string]retry)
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
		if i.last >= date && i.count == 30 {
			continue
		}
		if r := j.pending[i.symbol]; r.date == date && now.Before(r.after) {
			continue
		}
		candles, err := j.source.fetch(ctx, i.symbol, now, date)
		if errors.Is(err, errLimit) {
			return err
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			j.log.Warn("series unavailable", "error_type", classify(err))
			failed++
			next[i.symbol] = retry{date, now.Add(5 * time.Minute)}
			continue
		}
		if len(candles) > 0 {
			if err := db.save(ctx, i.symbol, candles); err != nil {
				if conn.IsClosed() || ctx.Err() != nil {
					return err
				}
				failed++
				next[i.symbol] = retry{date, now.Add(5 * time.Minute)}
				continue
			}
			updated++
		}
		// Do not defer a missing close when the provider is still publishing it.
		for _, c := range candles {
			if c.Date == date {
				next[i.symbol] = retry{date, now.Add(30 * time.Minute)}
				break
			}
		}
	}
	j.log.Info("daily refresh complete", "symbols", len(items), "refreshed", updated, "failed", failed)
	return nil
}
