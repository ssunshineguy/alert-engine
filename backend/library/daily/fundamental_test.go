package daily

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"alert-engine/backend/library/marketdata"
)

func TestFundamentalPaths(t *testing.T) {
	var doc any
	dec := json.NewDecoder(strings.NewReader(`{"statistics":{"valuations_metrics":{"trailing_pe":19.99}},"earnings":[{"eps_actual":0.10000000000000001},{"eps_actual":"2.45e-2"}],"null_value":null,"flag":false}`))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"statistics.valuations_metrics.trailing_pe":            "19.99",
		"statistics.statistics.valuations_metrics.trailing_pe": "19.99",
		"earnings.earnings.0.eps_actual":                       "0.10000000000000001",
		"earnings.earnings.1.eps_actual":                       "0.0245",
		"earnings.earnings.2.eps_actual":                       "",
		"earnings.earnings.-1.eps_actual":                      "",
		"earnings.earnings.0.eps_actual.x":                     "",
		"earnings.earnings":                                    "",
		"statistics.flag":                                      "",
		"statistics.null_value":                                "",
	} {
		got, ok := lookup(doc, path)
		if ok != (want != "") || ok && got.String() != want {
			t.Errorf("%s = %v, %v", path, got, ok)
		}
	}
}

func TestFundamentalResponses(t *testing.T) {
	for _, tc := range []struct {
		status int
		raw    string
		want   error
	}{
		{200, `{"meta":{"symbol":"AAPL"},"statistics":{}}`, nil},
		{200, `{"meta":{"symbol":"OTHER"}}`, ErrUnavailable},
		{200, `{"status":"error","code":429}`, marketdata.ErrLimit},
		{200, `{"status":"error","code":403}`, ErrUnavailable},
		{404, `{"status":"error","code":404}`, nil},
		{500, `{}`, ErrUnavailable},
		{200, `null`, ErrUnavailable},
		{200, `{`, ErrUnavailable},
	} {
		raw, err := decodeSnapshot([]byte(tc.raw), tc.status, "AAPL")
		if !errors.Is(err, tc.want) || tc.status == 404 && string(raw) != "{}" {
			t.Errorf("%v: %s %v", tc, raw, err)
		}
	}
}
