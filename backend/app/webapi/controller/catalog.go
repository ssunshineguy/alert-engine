package controller

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/shopspring/decimal"

	api "alert-engine/backend/api/codegen"
	"alert-engine/backend/app/stream/condition"
)

// ListInstruments defaults interactive searches to a bounded result set.
func (h handler) ListInstruments(ctx context.Context, p api.ListInstrumentsParams) (api.ListInstrumentsRes, error) {
	query := strings.TrimSpace(p.Q.Value)
	limit := p.Limit.Value
	if query != "" && !p.Limit.Set {
		limit = 50
	}
	records, err := h.store.Instruments(ctx, query, limit, string(p.Mode.Value))
	if err != nil {
		return nil, err
	}
	items := make([]api.Instrument, len(records))
	for i, r := range records {
		items[i] = api.Instrument{Symbol: api.Symbol(r.Symbol), Name: r.Name, Type: r.Type}
	}
	return &api.InstrumentListHeaders{XRequestID: requestID(ctx), Response: api.InstrumentList{Instruments: items}}, nil
}

// ListMetrics converts provider parameter definitions into editor controls.
func (h handler) ListMetrics(ctx context.Context, p api.ListMetricsParams) (api.ListMetricsRes, error) {
	records, err := h.store.Metrics(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]api.Metric, 0, len(records))
	for _, r := range records {
		if p.Mode.Value == api.RuleModeNews || (p.Mode.Value == api.RuleModeStream && r.Code != "price" && !condition.IsStreamIndicator(r.Code)) {
			continue
		}
		if p.Mode.Value == api.RuleModeDaily && condition.IsCandleField(r.Code) {
			continue
		}
		params, err := metricParameters(r.Code, r.Parameters)
		if err != nil {
			return nil, err
		}
		if p.Mode.Value == api.RuleModeStream && r.Code != "price" {
			params = streamParameters(r.Code, params)
		}
		if p.Mode.Value == api.RuleModeDaily && r.Code != "price" {
			interval := params["interval"]
			if len(interval.Options) > 0 && !slices.Contains(interval.Options, "1day") {
				continue
			}
			interval.Type = api.MetricParameterTypeSelect
			interval.Options = []string{"1day"}
			interval.Default = api.NewOptMetricParameterDefault(api.NewStringMetricParameterDefault("1day"))
			interval.Required = api.NewOptBool(true)
			params["interval"] = interval
		}
		items = append(items, api.Metric{Code: r.Code, Name: r.Name, Parameters: params})
	}
	return &api.MetricListHeaders{XRequestID: requestID(ctx), Response: api.MetricList{Metrics: items}}, nil
}

func streamParameters(code string, catalog api.MetricParameters) api.MetricParameters {
	params := api.MetricParameters{
		"interval": {
			Type: api.MetricParameterTypeSelect, Label: api.NewOptString("Interval"),
			Required: api.NewOptBool(true), Options: []string{"1min", "5min", "1h"},
			Default: api.NewOptMetricParameterDefault(api.NewStringMetricParameterDefault("1min")),
		},
	}
	if output, ok := catalog["output"]; ok {
		params["output"] = output
	}
	for key, initial := range condition.StreamDefaults(code) {
		if key == "series_type" || key == "ma_type" {
			continue
		}
		param := api.MetricParameter{
			Required: api.NewOptBool(true),
			Default:  api.NewOptMetricParameterDefault(api.NewDecimalMetricParameterDefault(api.Decimal(decimal.RequireFromString(initial)))),
		}
		if key == "sd" {
			param.Type = api.MetricParameterTypeNumber
			param.Label = api.NewOptString("Standard deviations (> 0)")
			param.Max = api.NewOptDecimal(api.Decimal(decimal.NewFromInt(condition.MaxStreamSD)))
		} else {
			param.Type = api.MetricParameterTypeInteger
			param.Label = api.NewOptString(strings.ToUpper(key[:1]) + strings.ReplaceAll(key[1:], "_", " "))
			param.Min = api.NewOptDecimal(api.Decimal(decimal.NewFromInt(int64(condition.MinStreamPeriod(code)))))
			param.Max = api.NewOptDecimal(api.Decimal(decimal.NewFromInt(condition.MaxStreamPeriod)))
		}
		params[key] = param
	}
	return params
}

func metricParameters(code string, raw []byte) (api.MetricParameters, error) {
	var fields map[string]map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	result := make(api.MetricParameters, len(fields)+1)
	outputs := condition.IndicatorOutputs(code)
	delete(fields, "output")
	if len(outputs) > 1 {
		result["output"] = api.MetricParameter{
			Type: api.MetricParameterTypeSelect, Label: api.NewOptString("Output"),
			Options: outputs, Default: api.NewOptMetricParameterDefault(api.NewStringMetricParameterDefault(outputs[0])),
		}
	}
	for key, field := range fields {
		for old, newName := range map[string]string{"range": "options", "min_range": "min", "max_range": "max"} {
			if val, ok := field[old]; ok && field[newName] == nil {
				field[newName] = val
			}
		}
		switch string(field["type"]) {
		case `"int"`:
			field["type"] = json.RawMessage(`"integer"`)
		case `"float"`:
			field["type"] = json.RawMessage(`"number"`)
		case `"bool"`:
			field["type"] = json.RawMessage(`"boolean"`)
		case `"string"`:
			if len(field["options"]) > 0 {
				field["type"] = json.RawMessage(`"select"`)
			}
		}
		encoded, err := json.Marshal(field)
		if err != nil {
			return nil, err
		}
		var param api.MetricParameter
		if err := param.UnmarshalJSON(encoded); err != nil {
			return nil, err
		}
		if err := param.Validate(); err != nil {
			return nil, err
		}
		result[key] = param
	}
	if _, ok := result["interval"]; !ok && code != "price" {
		result["interval"] = api.MetricParameter{
			Type: api.MetricParameterTypeSelect, Label: api.NewOptString("Interval"),
			Required: api.NewOptBool(true), Options: []string{"1day", "1min", "5min", "1h"},
			Default: api.NewOptMetricParameterDefault(api.NewStringMetricParameterDefault("1day")),
		}
	}
	return result, nil
}
