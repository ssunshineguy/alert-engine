package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"alert-engine/backend/app/daily"
)

var (
	errForbidden = errors.New("access denied")
	errLimit     = daily.ErrLimit
	errPayload   = errors.New("invalid series")
	errProvider  = errors.New("provider failure")
	decimal      = regexp.MustCompile(`^[+-]?[0-9]+(\.[0-9]+)?$`)
)

type candle struct {
	Date   string  `json:"datetime"`
	Open   string  `json:"open"`
	High   string  `json:"high"`
	Low    string  `json:"low"`
	Close  string  `json:"close"`
	Volume *string `json:"volume"`
}

type provider struct {
	client        *http.Client
	key, endpoint string
	next          time.Time
	conn          *pgx.Conn
}

func (p *provider) block(ctx context.Context) error {
	if p.conn == nil {
		return errLimit
	}
	return errors.Join(errLimit, daily.Block(ctx, p.conn))
}

// A single serial caller spaces all requests at least 100ms apart (600/minute).
func (p *provider) get(ctx context.Context, path string, q url.Values) (result []byte, resultErr error) {
	if delay := time.Until(p.next); delay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.endpoint+path+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "apikey "+p.key)
	if p.conn != nil {
		if err := daily.Reserve(ctx, p.conn); err != nil {
			return nil, err
		}
	}
	p.next = time.Now().Add(100 * time.Millisecond)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			resultErr = errors.Join(resultErr, closeErr)
		}
	}()
	if resp.StatusCode == 429 {
		return nil, p.block(ctx)
	}
	if resp.StatusCode == http.StatusForbidden {
		return nil, errForbidden
	}
	if resp.StatusCode != 200 {
		return nil, errProvider
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

func (p *provider) fetch(ctx context.Context, symbol string, now time.Time, cutoff string) ([]candle, error) {
	if strings.ContainsAny(symbol, ",\r\n") {
		return nil, errPayload
	}
	q := url.Values{"symbol": {symbol}, "interval": {"1day"}, "outputsize": {strconv.Itoa(candleWindow)}, "end_date": {cutoff + "T23:59:59"}}
	data, err := p.get(ctx, "/time_series", q)
	if err != nil {
		return nil, err
	}
	var series struct {
		Status string
		Code   int
		Meta   struct {
			Symbol   string
			Interval string
			Zone     string `json:"exchange_timezone"`
		}
		Values []candle
	}
	if json.Unmarshal(data, &series) != nil {
		return nil, errPayload
	}
	if series.Code == 429 {
		return nil, p.block(ctx)
	}
	if series.Status != "ok" || series.Meta.Interval != "1day" || !strings.EqualFold(series.Meta.Symbol, symbol) || len(series.Values) == 0 || len(series.Values) > candleWindow {
		return nil, errPayload
	}
	// For other exchanges only use completed local calendar days.
	if zone := series.Meta.Zone; zone != "" && zone != "America/New_York" {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			return nil, errPayload
		}
		cutoff = min(cutoff, now.In(loc).AddDate(0, 0, -1).Format(time.DateOnly))
	}
	seen := make(map[string]bool)
	out := series.Values[:0]
	for _, c := range series.Values {
		if _, err := time.Parse(time.DateOnly, c.Date); err != nil {
			return nil, errPayload
		}
		if c.Date > cutoff {
			continue
		}
		if !decimal.MatchString(c.Open) || !decimal.MatchString(c.High) || !decimal.MatchString(c.Low) || !decimal.MatchString(c.Close) || (c.Volume != nil && !decimal.MatchString(*c.Volume)) {
			return nil, errPayload
		}
		if seen[c.Date] {
			return nil, errPayload
		}
		seen[c.Date] = true
		out = append(out, c)
	}
	return out, nil
}
