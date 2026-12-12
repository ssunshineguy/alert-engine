package feed

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/library/daily"
	"alert-engine/backend/library/marketdata"
	"alert-engine/backend/stream_worker/internal/stream"
	"alert-engine/backend/stream_worker/internal/stream/candle"
)

// History shares the daily request budget while seeding live candles.
type History struct {
	DB  marketdata.Database
	Key string
	URL string
}

var errOffsetHour = errors.New("provider hourly candles start inside a UTC hour")

var historyClient = &http.Client{
	Timeout:       4 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Load returns closed intraday candles in ascending UTC order, excluding the bucket containing before.
func (h History) Load(ctx context.Context, symbol, interval string, before time.Time, size int) ([]candle.Bar, error) {
	width := candle.Duration(interval)
	if width == 0 || size < 1 || size > 5000 || before.IsZero() || strings.HasPrefix(symbol, "EVAL:") ||
		strings.TrimSpace(symbol) == "" || len(symbol) > 1024 || strings.ContainsAny(symbol, ",\r\n") {
		return nil, daily.ErrUnsupported
	}
	if h.Key == "" || h.DB == nil {
		return nil, daily.ErrUnavailable
	}
	if h.URL == "" {
		h.URL = "https://api.twelvedata.com"
	}
	boundary := before.UTC().Truncate(width)
	q := url.Values{
		"symbol": {symbol}, "interval": {interval}, "timezone": {"UTC"},
		"outputsize": {strconv.Itoa(size)}, "end_date": {boundary.Add(-time.Second).Format("2006-01-02T15:04:05")},
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.URL+"/time_series?"+q.Encode(), nil)
	if err != nil {
		return nil, daily.ErrUnavailable
	}
	req.Header.Set("Authorization", "apikey "+h.Key)
	ctx = marketdata.WithLogger(ctx, stream.Logger(ctx))
	if err := marketdata.Reserve(ctx, h.DB); err != nil {
		return nil, err
	}
	bars, err := loadBars(req, symbol, interval, boundary, size)
	if errors.Is(err, marketdata.ErrLimit) {
		return nil, errors.Join(err, marketdata.Block(context.WithoutCancel(ctx), h.DB))
	}
	if errors.Is(err, errOffsetHour) {
		// Some exchanges start hourly candles at :30. Rebuild them on the worker's UTC boundaries.
		limit := min(5000, 12*(size+1))
		five, err := h.Load(ctx, symbol, "5min", boundary, limit)
		if err != nil {
			return nil, err
		}
		return hourlyBars(five, limit, size)
	}
	return bars, err
}

func hourlyBars(five []candle.Bar, limit, size int) ([]candle.Bar, error) {
	// Only the oldest hour may have been truncated by the provider's row limit.
	if len(five) == limit && !five[0].Start.Equal(five[0].Start.Truncate(time.Hour)) {
		boundary := five[0].Start.Truncate(time.Hour).Add(time.Hour)
		for len(five) > 0 && five[0].Start.Before(boundary) {
			five = five[1:]
		}
	}
	var hours []candle.Bar
	for _, bar := range five {
		start := bar.Start.Truncate(time.Hour)
		if len(hours) == 0 || !hours[len(hours)-1].Start.Equal(start) {
			bar.Interval = "1h"
			bar.Start = start
			hours = append(hours, bar)
			continue
		}
		hour := &hours[len(hours)-1]
		hour.High = decimal.Max(hour.High, bar.High)
		hour.Low = decimal.Min(hour.Low, bar.Low)
		hour.Close = bar.Close
	}
	if len(hours) == 0 {
		return nil, daily.ErrUnavailable
	}
	return hours[max(0, len(hours)-size):], nil
}

func loadBars(req *http.Request, symbol, interval string, boundary time.Time, size int) (bars []candle.Bar, err error) {
	resp, err := historyClient.Do(req)
	if err != nil {
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		return nil, daily.ErrUnavailable
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			bars, err = nil, daily.ErrUnavailable
		}
	}()
	var result struct {
		Status string
		Code   int
		Meta   struct{ Symbol, Interval string }
		Values []struct {
			Datetime               string
			Open, High, Low, Close json.Number
		}
	}
	code := resp.StatusCode
	if code == http.StatusOK {
		const maxBody = 8 << 20
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		if err != nil || len(raw) > maxBody || json.Unmarshal(raw, &result) != nil {
			return nil, daily.ErrUnavailable
		}
		code = result.Code
	}
	switch code {
	case http.StatusTooManyRequests:
		return nil, marketdata.ErrLimit
	case http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity:
		return nil, daily.ErrUnsupported
	}
	if result.Status != "ok" || !strings.EqualFold(result.Meta.Symbol, symbol) || result.Meta.Interval != interval || len(result.Values) > 5000 {
		return nil, daily.ErrUnavailable
	}
	bars = make([]candle.Bar, 0, len(result.Values))
	for _, row := range result.Values {
		start, err := time.Parse(time.DateTime, row.Datetime)
		if err != nil {
			return nil, daily.ErrUnavailable
		}
		if !start.Equal(start.Truncate(candle.Duration(interval))) {
			if interval == "1h" && start.Equal(start.Truncate(5*time.Minute)) {
				return nil, errOffsetHour
			}
			return nil, daily.ErrUnavailable
		}
		if !start.Before(boundary) {
			continue
		}
		bar := candle.Bar{Start: start, Interval: interval}
		fields := [...]json.Number{row.Open, row.High, row.Low, row.Close}
		for k, price := range []*decimal.Decimal{&bar.Open, &bar.High, &bar.Low, &bar.Close} {
			if len(fields[k]) == 0 || len(fields[k]) > 256 {
				return nil, daily.ErrUnavailable
			}
			n, err := decimal.NewFromString(fields[k].String())
			if err != nil || n.Exponent() < -1000 || n.Exponent() > 1000 {
				return nil, daily.ErrUnavailable
			}
			*price = n
		}
		if bar.Low.GreaterThan(decimal.Min(bar.Open, bar.Close)) || bar.High.LessThan(decimal.Max(bar.Open, bar.Close)) {
			return nil, daily.ErrUnavailable
		}
		bars = append(bars, bar)
	}
	if len(bars) == 0 {
		return nil, daily.ErrUnavailable
	}
	slices.SortFunc(bars, func(a, b candle.Bar) int { return a.Start.Compare(b.Start) })
	for j := 1; j < len(bars); j++ {
		if bars[j].Start.Equal(bars[j-1].Start) {
			return nil, daily.ErrUnavailable
		}
	}
	return bars[max(0, len(bars)-size):], nil
}
