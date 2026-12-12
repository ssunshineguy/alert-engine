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

	"github.com/jackc/pgx/v5/pgconn"

	"alert-engine/backend/app/stream/condition"
)

func TestMarketFetch(t *testing.T) {
	const cutoff = "2026-12-11"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/bbands" || q.Get("interval") != "1day" || q.Get("symbol") != "X/USD" ||
			q.Get("outputsize") != "3" || q.Get("end_date") != cutoff+"T23:59:59" || q.Get("time_period") != "20" ||
			q.Has("output") || q.Has("apikey") || r.Header.Get("Authorization") != "apikey fixture" {
			t.Error("unexpected provider request")
		}
		if _, err := io.WriteString(w, `{"status":"ok","meta":{"symbol":"X/USD","interval":"1day"},"values":[
   {"datetime":"2026-12-12","upper_band":999,"middle_band":998},
   {"datetime":"2026-12-11","upper_band":"0.10000000000000001","middle_band":0.1},
   {"datetime":"2026-12-10","upper_band":"0.1","middle_band":0.09}]}`); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	m := market{srv.Client(), srv.URL, "fixture"}
	for _, tc := range []struct{ output, want string }{{"upper_band", "0.10000000000000001"}, {"", "0.1"}} {
		params := map[string]string{"time_period": "20"}
		if tc.output != "" {
			params["output"] = tc.output
		}
		rows, err := m.fetch(t.Context(), "X/USD", cutoff, 3, condition.Indicator{Name: "bbands", Params: params})
		if err != nil || len(rows) != 2 || rows[cutoff].String() != tc.want || rows["2026-12-10"].IsZero() {
			t.Fatalf("unexpected series %v: %v", rows, err)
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

func TestQueryLogging(t *testing.T) {
	var buf bytes.Buffer
	ctx := WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&buf, nil)).With("request_id", "job-test"))
	err := query(ctx, "lookup", 2, func(context.Context) (int64, error) {
		return 0, &pgconn.PgError{Code: "57014", Message: "private"}
	})
	if err == nil || strings.Count(buf.String(), `"request_id":"job-test"`) != 2 || !strings.Contains(buf.String(), `"sqlstate":"57014"`) || strings.Contains(buf.String(), "private") {
		t.Fatal("missing correlation or unsafe error logging")
	}
}
