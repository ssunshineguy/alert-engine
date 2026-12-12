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

type streamCatalog struct{ fakeStore }

func (streamCatalog) Metrics(context.Context) ([]webapi.Metric, error) {
	var records []webapi.Metric
	for _, code := range []string{"sma", "ema", "rsi", "roc", "macd", "bbands", "volume", "stoch"} {
		records = append(records, webapi.Metric{Code: code, Name: code, Parameters: json.RawMessage(`{"series_type":{"type":"string","range":["close","high"]},"extra":{"type":"int"}}`)})
	}
	return records, nil
}

func TestCreateStreamRulesFromCatalog(t *testing.T) {
	h := newRouter(t, streamCatalog{fakeStore{create: func(_ context.Context, login string, rule webapi.Rule) (string, error) {
		if login != "alice" || rule.Mode != "stream" || !strings.Contains(string(rule.Condition), `"interval":"1min"`) {
			t.Fatalf("unexpected stream rule: %+v", rule)
		}
		return "saved", nil
	}}}, io.Discard)
	r := httptest.NewRecorder()
	h.ServeHTTP(r, httptest.NewRequest("GET", "/metrics?mode=stream", nil))
	var catalog struct {
		Metrics []struct {
			Code       string
			Parameters map[string]struct {
				Default json.RawMessage
				Options []string
			}
		}
	}
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &catalog) != nil {
		t.Fatal(r.Code, r.Body.String())
	}
	want := map[string]string{
		"sma": `"time_period":14`, "ema": `"time_period":14`, "rsi": `"time_period":14`, "roc": `"time_period":9`,
		"macd": `"output":"macd"`, "bbands": `"output":"upper_band"`,
	}
	for _, metric := range catalog.Metrics {
		params := metric.Parameters
		if !slices.Equal(params["interval"].Options, []string{"1min", "5min", "1h"}) {
			t.Fatalf("%s: wrong interval choices", metric.Code)
		}
		args := make(map[string]json.RawMessage)
		for key, spec := range params {
			args[key] = spec.Default
		}
		args["name"] = json.RawMessage(`"` + metric.Code + `"`)
		raw, err := json.Marshal(args)
		expected, ok := want[metric.Code]
		if err != nil || !ok || !strings.Contains(string(raw), expected) {
			t.Fatalf("%s: unexpected stream controls: %s (%v)", metric.Code, raw, err)
		}
		delete(want, metric.Code)
		for _, mode := range []string{"", `"mode":"stream",`} {
			body := "{" + mode + `"name":"test","symbols":["EVAL:QUOTE"],"condition":{"all":[{"left":{"indicator":` + string(raw) + `},"op":"gt","right":{"value":0}}]}}`
			req := httptest.NewRequest("POST", "/users/alice/rules", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			h.ServeHTTP(res, req)
			if res.Code != 201 || res.Body.String() != `{"rule_id":"saved"}` || res.Header().Get(requestHeader) == "" {
				t.Fatalf("%s: %d %s", metric.Code, res.Code, res.Body.String())
			}
		}
	}
	if len(want) > 0 {
		t.Fatalf("missing stream indicators %v", want)
	}
}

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
