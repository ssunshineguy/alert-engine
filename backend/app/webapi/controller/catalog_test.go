package controller

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"alert-engine/backend/app/webapi"
)

func TestMetricOutputOptions(t *testing.T) {
	for _, tc := range []struct {
		code string
		want []string
	}{
		{"macd", []string{"macd", "macd_signal", "macd_hist"}},
		{"bbands", []string{"upper_band", "middle_band", "lower_band"}},
		{"stoch", []string{"slow_k", "slow_d"}},
		{"stochrsi", []string{"k", "d"}},
	} {
		params, err := metricParameters(tc.code, []byte(`{"time_period":{"type":"int"},"output":{"type":"string","default":"unknown"}}`))
		if err != nil {
			t.Fatal(err)
		}
		output := params["output"]
		if output.Type != "select" || !slices.Equal(output.Options, tc.want) || output.Default.Value.String != tc.want[0] ||
			params["time_period"].Type != "integer" || params["interval"].Type != "select" {
			t.Errorf("%s unexpected editor controls: %+v", tc.code, params)
		}
	}
	for _, code := range []string{"price", "rsi", "maxindex"} {
		params, err := metricParameters(code, []byte(`{}`))
		if _, ok := params["output"]; err != nil || ok {
			t.Errorf("%s must not receive a synthetic output selector: %v, %v", code, params, err)
		}
	}
}

func TestCreateRuleRejectsUnknownOutputBeforeStorage(t *testing.T) {
	h := newRouter(t, fakeStore{create: func(context.Context, string, webapi.Rule) (string, error) {
		t.Fatal("invalid output reached storage")
		return "", nil
	}}, io.Discard)
	for _, tc := range []struct{ name, interval, output, reason string }{
		{"macd", "1day", `"middle_band"`, "macd_signal"},
		{"bbands", "1min", `"macd_hist"`, "upper_band"},
		{"sma", "1day", `"rsi"`, "sma"},
		{"stoch", "1day", `"not_a_line"`, "slow_k"},
		{"stochrsi", "1day", `"fast_k"`, "k, d"},
		{"maxindex", "1day", `"maxindex"`, "maxidx"},
		{"macd", "1h", `true`, "string"},
		{"bbands", "1day", `""`, "string"},
		{"bbands", "1day", `1`, "string"},
		{"macd", "1day", `null`, "string"},
	} {
		body := `{"name":"test","symbols":["AAPL"],"condition":{"any":[{"left":{"price":{}},"op":"gt","right":{"indicator":{"name":"` +
			tc.name + `","interval":"` + tc.interval + `","output":` + tc.output + `}}}]}}`
		req := httptest.NewRequest("POST", "/users/alice/rules", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		var response struct{ Error string }
		if r.Code != 400 || !strings.HasPrefix(r.Header().Get("Content-Type"), "application/json") || r.Header().Get(requestHeader) == "" ||
			json.Unmarshal(r.Body.Bytes(), &response) != nil || !strings.Contains(response.Error, "indicator.output") || !strings.Contains(response.Error, tc.reason) {
			t.Errorf("%s output %s: got %d %s", tc.name, tc.output, r.Code, r.Body.String())
		}
	}
}
