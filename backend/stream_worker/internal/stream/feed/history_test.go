package feed

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"alert-engine/backend/library/daily"
	"alert-engine/backend/library/marketdata"
	"alert-engine/backend/stream_worker/internal/stream/candle"
)

type historyBudget struct {
	marketdata.Database
	requests      int
	blocked       bool
	cancelOnBlock context.CancelFunc
}

func (b *historyBudget) Exec(ctx context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	if b.cancelOnBlock != nil && strings.Contains(sql, "used=610") {
		b.cancelOnBlock()
	}
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	if strings.Contains(sql, "used=610") {
		b.blocked = true
	} else if b.blocked {
		return pgconn.NewCommandTag("INSERT 0 0"), nil
	} else {
		b.requests++
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func TestClosedHistory(t *testing.T) {
	budget := new(historyBudget)
	start := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		interval string
		width    time.Duration
	}{
		{"1min", time.Minute}, {"5min", 5 * time.Minute}, {"1h", time.Hour},
	} {
		t.Run(tc.interval, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.Method != "GET" || r.URL.Path != "/time_series" || q.Get("symbol") != "EUR/USD" || q.Get("interval") != tc.interval ||
					q.Get("outputsize") != "3" || q.Get("end_date") != "2026-12-11T10:59:59" || q.Get("timezone") != "UTC" ||
					q.Has("apikey") || r.Header.Get("Authorization") != "apikey fixture" {
					t.Error("wrong history request")
				}
				bar := func(n int, close string) string {
					at := start.Add(-time.Duration(n) * tc.width).Format(time.DateTime)
					return `{"datetime":"` + at + `","open":"0.1","high":"0.3","low":0.09,"close":` + close + `}`
				}
				if _, err := io.WriteString(w, `{"status":"ok","meta":{"symbol":"EUR/USD","interval":"`+tc.interval+`"},"values":[`+
					bar(0, "0.3")+","+bar(1, "0.10000000000000001")+","+bar(2, `"0.10000000000000002"`)+`]}`); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			h := History{DB: budget, Key: "fixture", URL: server.URL}
			before := start.Add(tc.width - time.Nanosecond).In(time.FixedZone("MSK", 3*3600))
			bars, err := h.Load(t.Context(), "EUR/USD", tc.interval, before, 3)
			if err != nil || len(bars) != 2 {
				t.Fatalf("expected two complete bars, got %+v and %v", bars, err)
			}
			for n, bar := range bars {
				if bar.Start != start.Add(-time.Duration(2-n)*tc.width) || bar.Interval != tc.interval || bar.Open.String() != "0.1" || bar.High.String() != "0.3" || bar.Low.String() != "0.09" {
					t.Fatalf("wrong bar %d: %+v", n, bar)
				}
			}
			if bars[0].Close.String() != "0.10000000000000002" || bars[1].Close.String() != "0.10000000000000001" {
				t.Fatal("lost decimal precision or order")
			}
		})
	}
	if budget.requests != 3 || budget.blocked {
		t.Fatal("expected exactly one credit per interval")
	}
}

func TestHistoryBudget(t *testing.T) {
	before := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)
	for _, status := range []int{200, 429} {
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.WriteHeader(status)
			if _, err := io.WriteString(w, `{"status":"error","code":429}`); err != nil {
				t.Error(err)
			}
		}))
		budget := new(historyBudget)
		h := History{DB: budget, Key: "fixture", URL: server.URL}
		for _, symbol := range []string{"EVAL:A", "", "AAPL,MSFT"} {
			if _, err := h.Load(t.Context(), symbol, "1min", before, 30); !errors.Is(err, daily.ErrUnsupported) {
				t.Errorf("history accepted %q: %v", symbol, err)
			}
		}
		if requests.Load() != 0 || budget.requests != 0 {
			t.Fatal("invalid symbol cost a credit")
		}
		// The provider's rate limit must outlive the requesting client.
		first, cancel := context.WithCancel(t.Context())
		if status == http.StatusTooManyRequests {
			budget.cancelOnBlock = cancel
		}
		for _, ctx := range []context.Context{first, t.Context()} {
			if _, err := h.Load(ctx, "AAPL", "1min", before, 30); !errors.Is(err, marketdata.ErrLimit) {
				t.Errorf("HTTP %d: expected budget exhausted, got %v", status, err)
			}
		}
		cancel()
		server.Close()
		if requests.Load() != 1 || budget.requests != 1 || !budget.blocked {
			t.Fatalf("HTTP %d: the second request bypassed the shared budget", status)
		}
	}
}

func TestHistoryFailures(t *testing.T) {
	const row = `{"datetime":"2026-12-11 10:59:00","open":"9","high":11,"low":8,"close":10}`
	const body = `{"status":"ok","meta":{"symbol":"AAPL","interval":"1min"},"values":[` + row + `]}`
	before := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		status int
		raw    string
		want   error
	}{
		{404, "", daily.ErrUnsupported},
		{200, `{"code":400,"status":"error"}`, daily.ErrUnsupported},
		{500, "", daily.ErrUnavailable},
		{200, "{", daily.ErrUnavailable},
		{200, strings.Replace(body, "AAPL", "MSFT", 1), daily.ErrUnavailable},
		{200, strings.Replace(body, "1min", "5min", 1), daily.ErrUnavailable},
		{200, strings.Replace(body, "10:59:00", "11:00:00", 1), daily.ErrUnavailable},
		{200, strings.Replace(body, "10:59:00", "10:59:30", 1), daily.ErrUnavailable},
		{200, strings.Replace(body, row, row+","+row, 1), daily.ErrUnavailable},
		{200, strings.Replace(body, `"low":8`, `"low":12`, 1), daily.ErrUnavailable},
		{200, strings.Replace(body, `"open":"9"`, `"open":null`, 1), daily.ErrUnavailable},
		{200, strings.Replace(body, `"close":10`, `"close":1e999999999`, 1), daily.ErrUnavailable},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			if _, err := io.WriteString(w, tc.raw); err != nil {
				t.Error(err)
			}
		}))
		h := History{DB: new(historyBudget), Key: "fixture", URL: server.URL}
		bars, err := h.Load(t.Context(), "AAPL", "1min", before, 10)
		server.Close()
		if bars != nil || !errors.Is(err, tc.want) {
			t.Errorf("response %d %q: got %v, %v", tc.status, tc.raw, bars, err)
		}
	}
}

func TestHistoryShiftedSession(t *testing.T) {
	budget := new(historyBudget)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("symbol") != "AAPL" || q.Get("end_date") != "2026-12-11T15:59:59" || q.Get("timezone") != "UTC" {
			t.Error("expected a UTC-aligned cutoff on both requests")
		}
		var payload string
		switch q.Get("interval") {
		case "1h":
			payload = `{"status":"ok","meta":{"symbol":"AAPL","interval":"1h"},"values":[{"datetime":"2026-12-11 15:30:00","open":999,"high":999,"low":999,"close":999}]}`
		case "5min":
			if q.Get("outputsize") != "5000" {
				t.Error("expected a bounded intraday request")
			}
			payload = `{"status":"ok","meta":{"symbol":"AAPL","interval":"5min"},"values":[
				{"datetime":"2026-12-11 16:00:00","open":28,"high":30,"low":27,"close":29},
				{"datetime":"2026-12-11 15:55:00","open":20,"high":26,"low":19,"close":"25.10000000000000001"},
				{"datetime":"2026-12-11 15:35:00","open":20,"high":27,"low":12,"close":20},
				{"datetime":"2026-12-11 15:00:00","open":15,"high":21,"low":14,"close":20},
				{"datetime":"2026-12-11 14:55:00","open":12,"high":15,"low":12,"close":15},
				{"datetime":"2026-12-11 14:30:00","open":9,"high":17,"low":8,"close":12}]}`
		default:
			t.Error("unexpected fallback interval")
		}
		if _, err := io.WriteString(w, payload); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	h := History{DB: budget, Key: "fixture", URL: server.URL}
	before := time.Date(2026, 12, 11, 16, 32, 0, 0, time.UTC)
	bars, err := h.Load(t.Context(), "AAPL", "1h", before, 5000)
	if err != nil || len(bars) != 2 || budget.requests != 2 {
		t.Fatalf("expected two UTC bars for two credits, got %v, %v, %d", bars, err, budget.requests)
	}
	for i, expected := range [][4]string{{"9", "17", "8", "15"}, {"15", "27", "12", "25.10000000000000001"}} {
		b := bars[i]
		ohlc := [4]string{b.Open.String(), b.High.String(), b.Low.String(), b.Close.String()}
		if b.Interval != "1h" || !b.Start.Equal(time.Date(2026, 12, 11, 14+i, 0, 0, 0, time.UTC)) || ohlc != expected {
			t.Errorf("hour %d: %+v, want %v", i, b, expected)
		}
	}
}

func TestHourTruncatedByRowLimit(t *testing.T) {
	start := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)
	five := []candle.Bar{{Start: start.Add(-10 * time.Minute)}, {Start: start.Add(-5 * time.Minute)}, {Start: start}, {Start: start.Add(90 * time.Minute)}}
	bars, err := hourlyBars(five, len(five), 3)
	if err != nil || len(bars) != 2 || !bars[0].Start.Equal(start) || !bars[1].Start.Equal(start.Add(time.Hour)) {
		t.Fatalf("only the oldest truncated bucket should be dropped, got %+v and %v", bars, err)
	}
}
