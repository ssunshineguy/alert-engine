package daily

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/library/condition"
	"alert-engine/backend/library/marketdata"
)

type market struct {
	client        *http.Client
	endpoint, key string
}

var providerClient = &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Load returns closed observations in ascending order, including any requested lookback.
func Load(ctx context.Context, conn marketdata.Database, symbol, cutoff string, size int, rule *condition.Condition, key string) ([]Day, error) {
	source := market{providerClient, "https://api.twelvedata.com", key}
	return source.load(ctx, conn, symbol, cutoff, size, rule)
}

func (m market) load(ctx context.Context, conn marketdata.Database, symbol, cutoff string, size int, rule *condition.Condition) ([]Day, error) {
	if !validSymbol(symbol) || size < 1 || size > 5000 {
		return nil, ErrUnsupported
	}
	series, err := storedCandles(ctx, conn, symbol, cutoff, size)
	if err != nil {
		return nil, ErrUnavailable
	}
	if len(series) < size || series[0].Date != cutoff {
		prices, err := m.series(ctx, conn, symbol, cutoff, size, condition.Indicator{})
		if err != nil {
			return nil, err
		}
		daysByDate := make(map[string]Day, len(series))
		for _, d := range series {
			daysByDate[d.Date] = d
		}
		series = nil
		for date, price := range prices {
			day := daysByDate[date]
			day.Date, day.Obs.Price = date, price
			if day.Obs.Indicators == nil {
				day.Obs.Indicators = map[string]decimal.Decimal{}
			}
			series = append(series, day)
		}
		slices.SortFunc(series, func(a, b Day) int { return strings.Compare(b.Date, a.Date) })
		series = series[:min(len(series), size)]
	}
	if len(series) == 0 {
		return nil, ErrUnavailable
	}
	slices.Reverse(series)
	for _, indicator := range rule.Indicators() {
		k := indicator.Key()
		var values observations
		for i := range series {
			d := &series[i]
			if _, ok := d.Obs.Indicators[k]; ok {
				continue
			}
			if values == nil {
				values, err = m.series(ctx, conn, symbol, cutoff, size, indicator)
				if err != nil {
					return nil, err
				}
			}
			v, ok := values[d.Date]
			if !ok {
				return nil, ErrUnavailable
			}
			d.Obs.Indicators[k] = v
		}
		if values != nil {
			if err := saveIndicator(ctx, conn, symbol, k, values); err != nil {
				return nil, err
			}
		}
	}
	if paths := rule.Fields(); len(paths) > 0 {
		values, err := m.fields(ctx, conn, symbol, paths)
		if err != nil {
			return nil, err
		}
		for i := range series {
			series[i].Obs.Fields = values
		}
	}
	return series, nil
}

func (m market) series(ctx context.Context, conn marketdata.Database, symbol, cutoff string, size int, ind condition.Indicator) (observations, error) {
	if len(ind.Key()) > 1500 {
		return nil, ErrUnsupported
	}
	if m.key == "" {
		return nil, ErrUnavailable
	}
	if err := marketdata.Reserve(ctx, conn); err != nil {
		return nil, err
	}
	data, err := m.fetch(ctx, symbol, cutoff, size, ind)
	if errors.Is(err, marketdata.ErrLimit) {
		return nil, errors.Join(err, marketdata.Block(ctx, conn))
	}
	return data, err
}

func (m market) fetch(ctx context.Context, symbol, cutoff string, size int, ind condition.Indicator) (result observations, resultErr error) {
	path, field := ind.Name, ind.Name
	output, selected := ind.Output()
	q := url.Values{"symbol": {symbol}, "interval": {"1day"}, "outputsize": {strconv.Itoa(size)}, "end_date": {cutoff + "T23:59:59"}}
	if path == "" {
		path, field = "time_series", "close"
	} else {
		for k, v := range ind.Params {
			if k == "output" {
				continue
			}
			q.Set(k, v)
		}
		if selected {
			field = output
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.endpoint+"/"+path+"?"+q.Encode(), nil)
	if err != nil {
		return nil, ErrUnavailable
	}
	req.Header.Set("Authorization", "apikey "+m.key)
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer func() {
		if err := resp.Body.Close(); err != nil && resultErr == nil {
			result, resultErr = nil, ErrUnavailable
		}
	}()
	if err := providerError(resp.StatusCode); err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, ErrUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, ErrUnavailable
	}
	return decodeSeries(raw, symbol, field, cutoff, size, selected)
}

var marketNumber = regexp.MustCompile(`^[+-]?[0-9]+(\.[0-9]+)?$`)

func providerError(code int) error {
	switch code {
	case http.StatusTooManyRequests:
		return marketdata.ErrLimit
	case http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity:
		return errors.Join(ErrUnsupported, errors.New("check the symbol, indicator name and parameters"))
	}
	return nil
}

func decodeSeries(raw []byte, symbol, field, cutoff string, size int, selected bool) (observations, error) {
	var response struct {
		Code   int
		Status string
		Meta   struct{ Symbol, Interval string }
		Values []map[string]json.RawMessage
	}
	if json.Unmarshal(raw, &response) != nil {
		return nil, ErrUnavailable
	}
	if err := providerError(response.Code); err != nil {
		return nil, err
	}
	if response.Status != "ok" || !strings.EqualFold(response.Meta.Symbol, symbol) || response.Meta.Interval != "1day" || len(response.Values) > size {
		return nil, ErrUnavailable
	}
	values := make(observations, len(response.Values))
	for _, row := range response.Values {
		var date string
		if json.Unmarshal(row["datetime"], &date) != nil {
			return nil, ErrUnavailable
		}
		if _, err := time.Parse(time.DateOnly, date); err != nil {
			return nil, ErrUnavailable
		}
		if date > cutoff {
			continue
		}
		if _, seen := values[date]; seen {
			return nil, ErrUnavailable
		}
		rawValue := row[field]
		if rawValue == nil && selected {
			return nil, errors.Join(ErrUnsupported, errors.New("check the indicator output field"))
		}
		if rawValue == nil && len(row) == 2 && field != "close" {
			for k, v := range row {
				if k != "datetime" {
					rawValue = v
				}
			}
		}
		text := strings.Trim(string(rawValue), "\"")
		if len(text) > 256 || !marketNumber.MatchString(text) {
			return nil, ErrUnavailable
		}
		number, err := decimal.NewFromString(text)
		if err != nil {
			return nil, ErrUnavailable
		}
		values[date] = number
	}
	if len(values) == 0 {
		return nil, ErrUnavailable
	}
	return values, nil
}
