package controller

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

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
		if p.Mode.Value == api.RuleModeNews || (p.Mode.Value == api.RuleModeStream && r.Code != "price") {
			continue
		}
		if p.Mode.Value == api.RuleModeDaily && condition.IsCandleField(r.Code) {
			continue
		}
		params, err := metricParameters(r.Code, r.Parameters)
		if err != nil {
			return nil, err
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
