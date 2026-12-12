package condition

import (
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Indicator identifies a daily series independently of symbol and date range.
type Indicator struct {
	Name   string
	Params map[string]string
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

// Indicators returns distinct daily series in first-use order.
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
	if p.target == "stream" {
		return operand{}, ErrUnsupported
	}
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
	for key, raw := range node {
		if key == "name" || key == "interval" {
			continue
		}
		v, err := parameter(key, raw)
		if err != nil {
			return operand{}, err
		}
		i.Params[key] = v
	}
	key := i.Key()
	if p.seen == nil {
		p.seen = make(map[string]bool)
	}
	if !p.seen[key] {
		p.indicators = append(p.indicators, i)
		p.seen[key] = true
	}
	return operand{key: key}, nil
}

func parameter(key string, raw any) (string, error) {
	if !identifier.MatchString(key) {
		return "", errors.New("indicator parameter names must contain only letters, digits and underscores and start with a letter")
	}
	switch strings.ToLower(key) {
	case "name", "interval", "symbol", "symbols", "apikey", "api_key", "outputsize",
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
