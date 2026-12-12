package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"alert-engine/backend/app/daily"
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
