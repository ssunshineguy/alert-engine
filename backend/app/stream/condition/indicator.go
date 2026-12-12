package condition

import (
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Indicator identifies a series independently of symbol and date range.
type Indicator struct {
	Name   string
	Params map[string]string
}

// IndicatorOutputs lists Twelve Data values keys, default first.
// Use response names, which can differ from /technical_indicators (e.g. stochrsi).
func IndicatorOutputs(name string) []string {
	name = strings.ToLower(name)
	switch name {
	case "aroon":
		return []string{"aroon_down", "aroon_up"}
	case "bbands":
		return []string{"upper_band", "middle_band", "lower_band"}
	case "heikinashicandles":
		return []string{"heikinhighs", "heikinopens", "heikincloses", "heikinlows"}
	case "ht_phasor":
		return []string{"in_phase", "quadrature"}
	case "ht_sine":
		return []string{"ht_sine", "ht_leadsine"}
	case "ichimoku":
		return []string{"tenkan_sen", "kijun_sen", "senkou_span_a", "senkou_span_b", "chikou_span"}
	case "keltner":
		return []string{"upper_line", "middle_line", "lower_line"}
	case "kst":
		return []string{"kst", "kst_signal"}
	case "macd", "macdext":
		return []string{"macd", "macd_signal", "macd_hist"}
	case "macd_slope":
		return []string{"macd_slope", "macd_signal_slope", "macd_hist_slope"}
	case "mama":
		return []string{"mama", "fama"}
	case "maxindex":
		return []string{"maxidx"}
	case "minindex":
		return []string{"minidx"}
	case "minmax":
		return []string{"min", "max"}
	case "minmaxindex":
		return []string{"minidx", "maxidx"}
	case "pivot_points_hl":
		return []string{"pivot_point_h", "pivot_point_l"}
	case "stoch":
		return []string{"slow_k", "slow_d"}
	case "stochf":
		return []string{"fast_k", "fast_d"}
	case "stochrsi":
		return []string{"k", "d"}
	case "supertrend_heikinashicandles":
		return []string{"supertrend", "heikinhighs", "heikinopens", "heikincloses", "heikinlows"}
	default:
		return []string{name}
	}
}

// Output identifies a selected line that must never fall back to another response field.
func (i Indicator) Output() (string, bool) {
	if output, ok := i.Params["output"]; ok {
		return output, true
	}
	if outputs := IndicatorOutputs(i.Name); len(outputs) > 1 || outputs[0] != i.Name {
		return outputs[0], true
	}
	return "", false
}

// Key includes all parameters in stable order with unambiguous escaping.
func (i Indicator) Key() string {
	if len(i.Params) == 0 {
		return i.Name
	}
	values := make(url.Values, len(i.Params))
	for key, value := range i.Params {
		values.Set(key, value)
	}
	return i.Name + "?" + values.Encode()
}

// Indicators returns distinct series in first-use order.
func (c *Condition) Indicators() []Indicator {
	out := make([]Indicator, len(c.indicators))
	for n, i := range c.indicators {
		out[n] = Indicator{Name: i.Name, Params: maps.Clone(i.Params)}
	}
	return out
}

var identifier = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*$`)

// IsCandleField identifies raw time_series fields without a standalone indicator endpoint.
func IsCandleField(name string) bool {
	switch name {
	case "open", "high", "low", "close", "volume":
		return true
	}
	return false
}

func (p *compiler) parseIndicator(value any) (operand, error) {
	node, _ := value.(map[string]any)
	name, _ := node["name"].(string)
	if !identifier.MatchString(name) {
		return operand{}, errors.New("indicator name must be an API identifier starting with a letter")
	}
	name = strings.ToLower(name)
	if IsCandleField(name) {
		return operand{}, errors.New("raw candle fields are not indicators. Use price for the closing price")
	}
	if name == "price" || name == "time_series" {
		return operand{}, errors.New("use the price operand for prices instead of an indicator")
	}
	interval, _ := node["interval"].(string)
	mode := "stream"
	switch interval {
	case "1day":
		if p.target == "stream" {
			return operand{}, ErrUnsupported
		}
		mode = "daily"
	case "1min", "5min", "1h":
		if p.target == "daily" {
			return operand{}, ErrUnsupported
		}
	default:
		return operand{}, errors.New("indicator interval must be 1day, 1min, 5min or 1h")
	}
	if err := p.require(mode); err != nil {
		return operand{}, err
	}
	i := Indicator{Name: name, Params: make(map[string]string)}
	if raw, supplied := node["output"]; supplied {
		output, _ := raw.(string)
		outputs := IndicatorOutputs(name)
		if !slices.Contains(outputs, output) {
			return operand{}, errors.New("invalid indicator.output for " + name + " (expected " + strings.Join(outputs, ", ") + ")")
		}
		if strings.TrimSpace(output) == "" || output == "datetime" {
			return operand{}, errors.New("indicator.output must name a numeric response field")
		}
		i.Params["output"] = output
	} else if output, ok := i.Output(); ok {
		i.Params["output"] = output
	}
	for key, raw := range node {
		if key == "name" || key == "interval" || key == "output" {
			continue
		}
		v, err := parameter(key, raw)
		if err != nil {
			return operand{}, err
		}
		i.Params[key] = v
	}
	if mode == "stream" {
		if err := i.configureStream(interval, node); err != nil {
			return operand{}, err
		}
	}
	key := i.Key()
	if p.seen == nil {
		p.seen = make(map[string]bool)
	}
	if !p.seen[key] {
		p.indicators = append(p.indicators, i)
		p.seen[key] = true
	}
	return operand{key: key, interval: i.Params["interval"]}, nil
}

func parameter(key string, raw any) (string, error) {
	if !identifier.MatchString(key) {
		return "", errors.New("indicator parameter names must contain only letters, digits and underscores and start with a letter")
	}
	switch strings.ToLower(key) {
	case "name", "interval", "symbol", "symbols", "apikey", "api_key", "output", "outputsize",
		"start_date", "end_date", "date", "order", "format", "timezone", "exchange",
		"country", "mic_code", "type", "isin", "figi", "cusip", "dp", "delimiter",
		"prepost", "previous_close", "adjust":
		return "", errors.New("reserved indicator parameter: " + key)
	}
	if key == "time_period" {
		n, ok := raw.(json.Number)
		v, err := n.Int64()
		if !ok || err != nil || v <= 0 {
			return "", errors.New("indicator time_period must be a positive integer")
		}
	}
	switch v := raw.(type) {
	case json.Number:
		return v.String(), nil
	case string:
		return v, nil
	case bool:
		return strconv.FormatBool(v), nil
	default:
		return "", errors.New("indicator parameters must be strings, numbers or booleans")
	}
}
