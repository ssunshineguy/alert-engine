// Package news polls press releases for active news subscriptions.
package news

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"alert-engine/backend/library/marketdata"
)

const pageSize = 10

var errResponse = errors.New("invalid press release response")

type release struct {
	ID        string    `json:"id"`
	Published time.Time `json:"datetime"`
	Title     string    `json:"title"`
	Source    string    `json:"source"`
}

type provider struct {
	client *http.Client
	key    string
}

func (p provider) fetch(ctx context.Context, symbol string, start, end time.Time, page int) ([]release, error) {
	const layout = "2006-01-02T15:04:05"
	q := url.Values{
		"symbol": {symbol}, "timezone": {"UTC"},
		"start_date": {start.UTC().Format(layout)}, "end_date": {end.UTC().Format(layout)},
		"page": {strconv.Itoa(page)}, "outputsize": {strconv.Itoa(pageSize)},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.twelvedata.com/press_releases?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "apikey "+p.key)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	closeErr := resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, marketdata.ErrLimit
	}
	if err != nil || closeErr != nil || resp.StatusCode != http.StatusOK {
		return nil, errResponse
	}
	var result struct {
		Status     string    `json:"status"`
		Code       int       `json:"code"`
		Items      []release `json:"press_releases"`
		Pagination struct {
			Page int `json:"current_page"`
			Size int `json:"per_page"`
		} `json:"pagination"`
	}
	if json.Unmarshal(raw, &result) != nil {
		return nil, errResponse
	}
	if result.Code == 429 {
		return nil, marketdata.ErrLimit
	}
	if result.Status != "ok" || result.Items == nil || result.Pagination.Page != page || result.Pagination.Size != pageSize || len(result.Items) > pageSize {
		return nil, errResponse
	}
	for _, item := range result.Items {
		if strings.TrimSpace(item.ID) == "" || item.Published.IsZero() || strings.TrimSpace(item.Title) == "" {
			return nil, errResponse
		}
	}
	return result.Items, nil
}
