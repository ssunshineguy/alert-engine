package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"alert-engine/backend/library/daily"
)

type marketDay struct {
	previous string
	date     string
	close    time.Time
	retryAt  time.Time
}

func currencyDate(now time.Time) string { return now.UTC().AddDate(0, 0, -1).Format(time.DateOnly) }

func localClose(day time.Time) time.Time { return daily.LocalClose(day) }

func closedDate(now, close time.Time) string { return daily.ClosedDate(now, close) }

func (j *refresh) equityDate(ctx context.Context, now time.Time) (string, error) {
	day := now.Format(time.DateOnly)
	if j.schedule.date != day || (!j.schedule.retryAt.IsZero() && !now.Before(j.schedule.retryAt)) {
		close, err := j.source.usClose(ctx, now)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		entry := marketDay{date: day, close: close, previous: closedDate(now, time.Time{})}
		switch j.schedule.date {
		case day:
			entry.previous = j.schedule.previous
		case now.AddDate(0, 0, -1).Format(time.DateOnly):
			entry.previous = j.schedule.date
			if j.schedule.close.IsZero() {
				entry.previous = j.schedule.previous
			}
		}
		if err != nil {
			entry.close = localClose(now)
			if !errors.Is(err, errForbidden) && !entry.close.IsZero() {
				entry.retryAt = now.Add(15 * time.Minute)
			}
			j.log.Warn("using local US market calendar", "error_type", classify(err))
		}
		j.schedule = entry
		if errors.Is(err, errLimit) {
			return "", err
		}
	}
	if j.schedule.close.IsZero() || now.Before(j.schedule.close) {
		return j.schedule.previous, nil
	}
	return day, nil
}

func (p *provider) usClose(ctx context.Context, day time.Time) (time.Time, error) {
	date := day.Format(time.DateOnly)
	data, err := p.get(ctx, "/exchange_schedule", url.Values{"country": {"US"}, "date": {date}})
	if err != nil {
		return time.Time{}, err
	}
	var response struct {
		Code   int
		Status string
		Data   []struct {
			Code     string
			Zone     string `json:"time_zone"`
			Sessions []struct {
				Type  string `json:"session_type"`
				Close string `json:"close_time"`
			}
		}
	}
	if json.Unmarshal(data, &response) != nil {
		return time.Time{}, errPayload
	}
	if response.Code == 429 {
		return time.Time{}, p.block(ctx)
	}
	if response.Code == 403 {
		return time.Time{}, errForbidden
	}
	if response.Status == "error" || response.Code >= 400 {
		return time.Time{}, errProvider
	}
	var latest time.Time
	empty, nonempty := false, false
	// Rules carry symbols without a MIC. Wait for the last regular US equity close.
	for _, exchange := range response.Data {
		switch exchange.Code {
		case "XNYS", "XNAS", "XNGS", "XNMS", "XNCM", "ARCX", "XASE":
		default:
			continue
		}
		if exchange.Zone != "America/New_York" {
			continue
		}
		if exchange.Sessions != nil && len(exchange.Sessions) == 0 {
			empty = true
			continue
		}
		nonempty = true
		for _, session := range exchange.Sessions {
			switch strings.ToLower(session.Type) {
			case "regular", "normal", "main", "core", "regular_market":
			default:
				continue
			}
			layout := time.TimeOnly
			if len(session.Close) == 5 {
				layout = "15:04"
			}
			close, err := time.ParseInLocation(time.DateOnly+" "+layout, date+" "+session.Close, day.Location())
			if err == nil && close.Hour() > 0 && close.After(latest) {
				latest = close
			}
		}
	}
	if latest.IsZero() && (!empty || nonempty) {
		return time.Time{}, errPayload
	}
	return latest, nil
}

// A notification is only a wake-up. The database holds all pending work.
func (j *refresh) serve(ctx context.Context, cfg *pgx.ConnConfig) {
	wake := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			err := j.listen(ctx, cfg, wake)
			if ctx.Err() != nil {
				return
			}
			j.log.Warn("daily listener disconnected", "error_type", classify(err))
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
	}()
	next := time.Now()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			continue
		case <-wake:
		case <-time.After(time.Until(next)):
		}
		now := time.Now()
		initialOnly := now.Before(next)
		if err := j.refreshRules(ctx, cfg, now, initialOnly); err != nil && ctx.Err() == nil {
			j.log.Error("daily refresh failed", "error_type", classify(err))
		}
		if !initialOnly {
			next = nextMinute(time.Now())
		}
	}
	<-done
}

func (j *refresh) listen(ctx context.Context, cfg *pgx.ConnConfig, wake chan<- struct{}) (result error) {
	start, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(start, cfg)
	if err != nil {
		return err
	}
	defer func() {
		closing, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		result = errors.Join(result, conn.Close(closing))
	}()
	db := store{conn, j.log}
	if err := db.query(start, "listen_daily_rules", 0, func(ctx context.Context) (int64, error) {
		_, err := conn.Exec(ctx, "LISTEN daily_rule_created")
		return 0, err
	}); err != nil {
		return err
	}
	// Also recover rules committed while the listener was disconnected.
	for {
		select {
		case wake <- struct{}{}:
		default:
		}
		if _, err := conn.WaitForNotification(ctx); err != nil {
			return err
		}
	}
}
