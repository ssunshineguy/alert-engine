package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"alert-engine/backend/library/daily"
	"alert-engine/backend/library/marketdata"
)

// A 30-day backtest needs the preceding close to detect a crossing on day one.
const candleWindow = 31

// Concurrent symbols, independent of the shared per-minute market budget.
const maxParallelSymbols = 600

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
	ctx = marketdata.WithLogger(ctx, j.log)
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
	// Keep the session lock on a dedicated connection until all workers finish.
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
	return j.process(ctx, store{j.source.pool, j.log}, items, rules, now, equityDate)
}

type symbolResult struct {
	retry   retry
	updated bool
	failed  int
	limited bool
}

// Each worker owns a distinct instrument and result slot. Only the scheduler
// mutates pending, after all workers have returned.
func (j *refresh) process(ctx context.Context, db store, items []instrument, rules map[string][]dailyRule, now time.Time, equityDate string) error {
	ctx = marketdata.WithMarketBatch(ctx)
	results := make([]symbolResult, len(items))
	jobs := make(chan int)
	dispatch, stop := context.WithCancel(ctx)
	defer stop()
	var wg sync.WaitGroup
	for range min(maxParallelSymbols, len(items)) {
		wg.Go(func() {
			for n := range jobs {
				if ctx.Err() != nil || dispatch.Err() != nil {
					return
				}
				i := items[n]
				date := equityDate
				if i.currency() {
					date = currencyDate(now)
				}
				results[n] = j.processSymbol(ctx, db, i, rules[i.symbol], now, date)
				if results[n].limited {
					// Stop assigning work but let already paid requests save their results.
					stop()
					return
				}
			}
		})
	}
send:
	for n := range items {
		select {
		case jobs <- n:
		case <-dispatch.Done():
			break send
		}
	}
	close(jobs)
	wg.Wait()
	updated, failed := 0, 0
	var result error
	for n, r := range results {
		if r.updated {
			updated++
		}
		failed += r.failed
		if r.retry.date != "" {
			j.pending[items[n].symbol] = r.retry
		}
		if r.limited {
			result = errLimit
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if result != nil {
		return result
	}
	j.log.Info("daily refresh complete", "symbols", len(items), "refreshed", updated, "failed", failed)
	return nil
}

func (j *refresh) processSymbol(ctx context.Context, db store, i instrument, rules []dailyRule, now time.Time, date string) symbolResult {
	var r symbolResult
	fresh, err := j.update(ctx, db, &i, now, date)
	if err != nil {
		if ctx.Err() != nil {
			return r
		}
		if errors.Is(err, errLimit) {
			r.limited = true
			return r
		}
		j.log.Warn("series unavailable", "error_type", classify(err))
		r.failed++
		r.retry = retry{date, now.Add(5 * time.Minute)}
	}
	r.updated = fresh
	if fresh && i.dates[len(i.dates)-1] == date {
		r.retry = retry{date, now.Add(30 * time.Minute)}
	}
	for _, rule := range rules {
		if ctx.Err() != nil {
			break
		}
		// A failed refresh cannot establish the latest available close.
		if rule.last == "" && !fresh && (len(i.dates) == 0 || i.dates[len(i.dates)-1] < date) {
			continue
		}
		if err := j.evaluate(ctx, db, i, rule, date); err != nil {
			if errors.Is(err, errLimit) {
				r.limited = true
				break
			}
			j.log.Warn("daily rule postponed", "error_type", classify(err))
			r.failed++
		}
	}
	return r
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
	}
	slices.Sort(i.dates)
	i.dates = slices.Compact(i.dates)
	if len(i.dates) > candleWindow {
		i.dates = i.dates[len(i.dates)-candleWindow:]
	}
	return true, nil
}
