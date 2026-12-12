package daily

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/library/marketdata"
)

func (m market) fields(ctx context.Context, db marketdata.Database, symbol string, paths []string) (map[string]decimal.Decimal, error) {
	grouped := make(map[string][]string)
	for _, path := range paths {
		endpoint, _, _ := strings.Cut(path, ".")
		grouped[endpoint] = append(grouped[endpoint], path)
	}
	values := make(map[string]decimal.Decimal)
	for endpoint, keys := range grouped {
		raw, err := m.snapshot(ctx, db, symbol, endpoint)
		if err != nil {
			return nil, err
		}
		var doc any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if decoder.Decode(&doc) != nil {
			return nil, ErrUnavailable
		}
		for _, path := range keys {
			if value, ok := lookup(doc, path); ok {
				values[path] = value
			}
		}
	}
	return values, nil
}

// The short statistics example omits the response's outer statistics key.
// Prefer a literal path when present, including an explicit null.
func lookup(doc any, path string) (decimal.Decimal, bool) {
	endpoint, rest, _ := strings.Cut(path, ".")
	keys := strings.Split(rest, ".")
	if obj, ok := doc.(map[string]any); ok {
		if _, found := obj[keys[0]]; !found {
			doc = obj[endpoint]
		}
	}
	for _, part := range keys {
		switch node := doc.(type) {
		case map[string]any:
			doc = node[part]
		case []any:
			i, err := strconv.ParseUint(part, 10, 31)
			if err != nil || int(i) >= len(node) {
				return decimal.Zero, false
			}
			doc = node[i]
		default:
			return decimal.Zero, false
		}
	}
	var text string
	switch v := doc.(type) {
	case json.Number:
		text = v.String()
	case string:
		text = v
	default:
		return decimal.Zero, false
	}
	if len(text) > 256 {
		return decimal.Zero, false
	}
	n, err := decimal.NewFromString(text)
	if err != nil || n.Exponent() < -16383 || n.Exponent() > 130000 {
		return decimal.Zero, false
	}
	return n, true
}

func (m market) snapshot(ctx context.Context, db marketdata.Database, symbol, endpoint string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 14*time.Second)
	defer cancel()
	for {
		raw, lease, err := claimSnapshot(ctx, db, symbol, endpoint)
		if err != nil {
			return nil, err
		}
		if raw != nil {
			return raw, nil
		}
		if lease != "" {
			data, fetchErr := m.fetchSnapshot(ctx, db, symbol, endpoint)
			// Release a failed claim even if its original request was cancelled.
			finish := ctx
			if fetchErr != nil {
				finish = context.WithoutCancel(ctx)
				data = nil
			}
			if err := finishSnapshot(finish, db, symbol, endpoint, lease, data); err != nil {
				return nil, errors.Join(fetchErr, err)
			}
			return data, fetchErr
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (m market) fetchSnapshot(ctx context.Context, db marketdata.Database, symbol, endpoint string) ([]byte, error) {
	if m.key == "" {
		return nil, ErrUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.endpoint+"/"+endpoint+"?symbol="+url.QueryEscape(symbol), nil)
	if err != nil {
		return nil, ErrUnavailable
	}
	req.Header.Set("Authorization", "apikey "+m.key)
	if err := marketdata.Reserve(ctx, db); err != nil {
		return nil, err
	}
	res, err := m.client.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	if res.StatusCode == http.StatusTooManyRequests {
		// Share the limit even when the requesting client has disconnected.
		blocked := marketdata.Block(context.WithoutCancel(ctx), db)
		return nil, errors.Join(marketdata.ErrLimit, blocked, res.Body.Close())
	}
	const maxBody = 8 << 20
	raw, readErr := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	closeErr := res.Body.Close()
	if readErr != nil || closeErr != nil || len(raw) > maxBody {
		return nil, ErrUnavailable
	}
	data, err := decodeSnapshot(raw, res.StatusCode, symbol)
	if errors.Is(err, marketdata.ErrLimit) {
		return nil, errors.Join(err, marketdata.Block(context.WithoutCancel(ctx), db))
	}
	return data, err
}

func decodeSnapshot(raw []byte, status int, symbol string) ([]byte, error) {
	var header struct {
		Status string
		Code   int
		Meta   struct{ Symbol string }
	}
	if status != http.StatusOK && status != http.StatusNotFound {
		return nil, ErrUnavailable
	}
	if json.Unmarshal(raw, &header) != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, ErrUnavailable
	}
	if header.Code == 429 {
		return nil, marketdata.ErrLimit
	}
	if header.Code == 404 && header.Status == "error" {
		return []byte("{}"), nil
	}
	if status != http.StatusOK || (header.Code != 0 && header.Code != 200) || (header.Status != "" && header.Status != "ok") ||
		(header.Meta.Symbol != "" && !strings.EqualFold(header.Meta.Symbol, symbol)) {
		return nil, ErrUnavailable
	}
	return raw, nil
}
