package daily

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"alert-engine/backend/app/stream/condition"
)

func TestMarketFetch(t *testing.T) {
	const cutoff = "2026-12-11"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || q.Get("interval") != "1day" || q.Get("symbol") != "X/USD" ||
			q.Get("outputsize") != "3" || q.Get("end_date") != cutoff+"T23:59:59" || q.Get("time_period") != "20" ||
			q.Has("output") || q.Has("apikey") || r.Header.Get("Authorization") != "apikey fixture" {
			t.Error("unexpected provider request")
		}
		var values string
		switch r.URL.Path {
		case "/bbands":
			values = `
   {"datetime":"2026-12-12","upper_band":999,"middle_band":998},
   {"datetime":"2026-12-11","upper_band":"0.10000000000000001","middle_band":0.1,"lower_band":0.08},
   {"datetime":"2026-12-10","upper_band":"0.1","middle_band":0.09,"lower_band":0.07}`
		case "/macd":
			values = `
   {"datetime":"2026-12-11","macd":"0.2","macd_signal":0.3,"macd_hist":-0.1},
   {"datetime":"2026-12-10","macd":"0.1","macd_signal":0.2,"macd_hist":-0.1}`
		default:
			t.Error("unexpected provider path")
		}
		if _, err := io.WriteString(w, `{"status":"ok","meta":{"symbol":"X/USD","interval":"1day"},"values":[`+values+`]}`); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	m := market{srv.Client(), srv.URL, "fixture"}
	for _, tc := range []struct{ name, output, want string }{
		{"bbands", "", "0.10000000000000001"},
		{"bbands", "upper_band", "0.10000000000000001"},
		{"bbands", "middle_band", "0.1"},
		{"bbands", "lower_band", "0.08"},
		{"macd", "", "0.2"},
		{"macd", "macd", "0.2"},
		{"macd", "macd_signal", "0.3"},
		{"macd", "macd_hist", "-0.1"},
	} {
		params := `"name":"` + tc.name + `","interval":"1day","time_period":20`
		if tc.output != "" {
			params += `,"output":"` + tc.output + `"`
		}
		rule, err := condition.CompileDaily([]byte(`{"left":{"indicator":{` + params + `}},"op":"gt","right":{"value":0}}`))
		if err != nil {
			t.Fatal(err)
		}
		rows, err := m.fetch(t.Context(), "X/USD", cutoff, 3, rule.Indicators()[0])
		if err != nil || len(rows) != 2 || rows[cutoff].String() != tc.want || rows["2026-12-10"].IsZero() {
			t.Fatalf("%s output %q, want %s, got %v: %v", tc.name, tc.output, tc.want, rows, err)
		}
	}
}

func TestMarketResponses(t *testing.T) {
	const single = `{"status":"ok","meta":{"symbol":"ABC","interval":"1day"},"values":[{"datetime":"2026-12-11","value":12}]}`
	for _, tc := range []struct {
		code         int
		body, output string
		want         error
	}{
		{400, "private", "", ErrUnsupported},
		{404, "private", "", ErrUnsupported},
		{422, "private", "", ErrUnsupported},
		{429, "private", "", ErrLimit},
		{500, "private", "", ErrUnavailable},
		{200, `{"code":429}`, "", ErrLimit},
		{200, `{"code":400,"message":"private"}`, "", ErrUnsupported},
		{200, single, "missing", ErrUnsupported},
		{200, single, "", nil},
		{200, strings.Replace(single, "ABC", "XYZ", 1), "", ErrUnavailable},
		{200, strings.Replace(single, "1day", "1h", 1), "", ErrUnavailable},
		{200, strings.Replace(single, "2026-12-11", "2026-12-12", 1), "", ErrUnavailable},
		{200, strings.Replace(single, "12}", "null}", 1), "", ErrUnavailable},
		{200, "invalid", "", ErrUnavailable},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.code)
			if _, err := io.WriteString(w, tc.body); err != nil {
				t.Error(err)
			}
		}))
		m := market{srv.Client(), srv.URL, "fixture"}
		ind := condition.Indicator{Name: "rsi"}
		if tc.output != "" {
			ind.Params = map[string]string{"output": tc.output}
		}
		rows, err := m.fetch(t.Context(), "ABC", "2026-12-11", 2, ind)
		srv.Close()
		if !errors.Is(err, tc.want) || (err != nil && strings.Contains(err.Error(), "private")) || (err == nil && rows["2026-12-11"].String() != "12") {
			t.Fatalf("HTTP %d, output %q, body %s: got %v / %v", tc.code, tc.output, tc.body, rows, err)
		}
	}
}

func TestMissingDefaultOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := io.WriteString(w, `{"status":"ok","meta":{"symbol":"ABC","interval":"1day"},"values":[{"datetime":"2026-12-11","middle_band":"10"}]}`); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	m := market{srv.Client(), srv.URL, "fixture"}
	for _, ind := range []condition.Indicator{
		{Name: "bbands"},
		{Name: "bbands", Params: map[string]string{"output": "upper_band"}},
	} {
		if rows, err := m.fetch(t.Context(), "ABC", "2026-12-11", 1, ind); !errors.Is(err, ErrUnsupported) || rows != nil {
			t.Fatalf("used the only available field in place of upper_band: %v, %v", rows, err)
		}
	}
}

func TestQueryLogging(t *testing.T) {
	var buf bytes.Buffer
	ctx := WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&buf, nil)).With("request_id", "job-test"))
	err := Query(ctx, "lookup", 2, func(context.Context) (int64, error) {
		return 0, &pgconn.PgError{Code: "57014", Message: "private"}
	})
	if err == nil || strings.Count(buf.String(), `"request_id":"job-test"`) != 2 || !strings.Contains(buf.String(), `"sqlstate":"57014"`) || strings.Contains(buf.String(), "private") {
		t.Fatal("missing correlation or unsafe error logging")
	}
}

func TestBlockWhileReserving(t *testing.T) {
	ctx, cancel := context.WithTimeout(WithMarketBatch(t.Context()), 5*time.Second)
	defer cancel()
	db := &pausedBudget{started: make(chan struct{}, 2), release: make(chan struct{})}
	reserved, blocked := make(chan error, 1), make(chan error, 1)
	go func() { reserved <- Reserve(ctx, db) }()
	select {
	case <-db.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	go func() { blocked <- Block(ctx, db) }()
	select {
	case <-db.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(db.release)
	if err := <-reserved; !errors.Is(err, ErrLimit) {
		t.Fatalf("queued request admitted after 429: %v", err)
	}
	if err := <-blocked; err != nil {
		t.Fatal(err)
	}
	if err := Reserve(ctx, db); !errors.Is(err, ErrLimit) {
		t.Fatalf("new request admitted after 429: %v", err)
	}
}

type pausedBudget struct {
	Database
	started, release chan struct{}
}

func (b *pausedBudget) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	b.started <- struct{}{}
	select {
	case <-ctx.Done():
		return pgconn.CommandTag{}, ctx.Err()
	case <-b.release:
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
}
