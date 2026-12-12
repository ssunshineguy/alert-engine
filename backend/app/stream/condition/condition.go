// Package condition evaluates rules independently of per-symbol state and data sources.
package condition

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"

	"github.com/shopspring/decimal"
)

// ErrUnsupported marks an entire rule that requires data unavailable to the evaluator.
var ErrUnsupported = errors.New("condition requires data unavailable in this evaluation mode")

var errInvalid = errors.New("expected a comparison or a nonempty all/any group")
var fieldPath = regexp.MustCompile(`^[^.\s]+(\.[^.\s]+)+$`)

const (
	maxIntegerDigits  = 131072
	maxFractionDigits = 16383
)

// Condition is immutable and can be shared across symbols.
type Condition struct {
	op          string
	children    []*Condition
	left, right operand
	indicators  []Indicator
}

type operand struct {
	constant *decimal.Decimal
	key      string
}

type compiler struct {
	target, required string
	indicators       []Indicator
	seen             map[string]bool
}

// ResolveMode infers the time frame, allowing price-only rules in either mode.
func ResolveMode(raw []byte, requested string) (string, error) {
	if requested != "" && requested != "stream" && requested != "daily" {
		return "", errors.New("mode must be stream or daily")
	}
	var p compiler
	if _, err := p.parse(raw); err != nil {
		return "", err
	}
	if p.required != "" {
		if requested != "" && requested != p.required {
			if p.required == "daily" {
				return "", errors.New("mode must be daily for 1day indicators, fields and news")
			}
			return "", errors.New("mode must be stream for intraday indicators")
		}
		return p.required, nil
	}
	if requested == "" {
		return "stream", nil
	}
	return requested, nil
}

// Compile accepts only rules that can be evaluated on tick prices alone.
func Compile(raw []byte) (*Condition, error) {
	p := compiler{target: "stream"}
	return p.parse(raw)
}

// CompileDaily prepares a price and indicator rule for evaluation on closed candles.
func CompileDaily(raw []byte) (*Condition, error) {
	p := compiler{target: "daily"}
	return p.parse(raw)
}

func (p *compiler) parse(raw []byte) (*Condition, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var root map[string]any
	if err := decoder.Decode(&root); err != nil {
		return nil, errInvalid
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errInvalid
	}
	c, err := p.compile(root)
	if err != nil {
		return nil, err
	}
	c.indicators = p.indicators
	return c, nil
}

func (p *compiler) require(mode string) error {
	if p.required != "" && p.required != mode {
		return errors.New("cannot mix intraday indicators with daily indicators, fields or news")
	}
	p.required = mode
	return nil
}

func (p *compiler) compile(node map[string]any) (*Condition, error) {
	switch len(node) {
	case 1:
		if news, ok := node["news"].(map[string]any); ok && len(news) == 0 {
			if p.target != "" {
				return nil, ErrUnsupported
			}
			return &Condition{op: "news"}, p.require("daily")
		}
		for _, op := range []string{"all", "any"} {
			items, ok := node[op].([]any)
			if !ok || len(items) == 0 {
				continue
			}
			group := &Condition{op: op, children: make([]*Condition, len(items))}
			for i, item := range items {
				child, _ := item.(map[string]any)
				nested, err := p.compile(child)
				if err != nil {
					return nil, err
				}
				group.children[i] = nested
			}
			return group, nil
		}
	case 3:
		op, _ := node["op"].(string)
		switch op {
		case "gt", "gte", "lt", "lte", "crosses_above", "crosses_below":
			left, err := p.parseOperand(node["left"])
			if err != nil {
				return nil, err
			}
			right, err := p.parseOperand(node["right"])
			if err != nil {
				return nil, err
			}
			return &Condition{op: op, left: left, right: right}, nil
		}
	}
	return nil, errInvalid
}

func (p *compiler) parseOperand(value any) (operand, error) {
	node, _ := value.(map[string]any)
	if len(node) != 1 {
		return operand{}, errInvalid
	}
	if indicator, ok := node["indicator"]; ok {
		return p.parseIndicator(indicator)
	}
	if field, ok := node["field"].(string); ok {
		if p.target != "" {
			return operand{}, ErrUnsupported
		}
		if !fieldPath.MatchString(field) {
			return operand{}, errors.New("field must contain an endpoint and a dotted path")
		}
		return operand{}, p.require("daily")
	}
	if price, ok := node["price"].(map[string]any); ok && len(price) == 0 {
		return operand{}, nil
	}
	number, ok := node["value"].(json.Number)
	if !ok {
		return operand{}, errInvalid
	}
	n, err := decimal.NewFromString(number.String())
	if err != nil || n.Exponent() < -maxFractionDigits || n.Exponent() >= maxIntegerDigits {
		return operand{}, errInvalid
	}
	return operand{constant: &n}, nil
}

// Observation aligns the price and indicator values by symbol and candle date.
type Observation struct {
	Price      decimal.Decimal
	Indicators map[string]decimal.Decimal
}

func (o operand) resolve(obs Observation) (decimal.Decimal, bool) {
	if o.constant != nil {
		return *o.constant, true
	}
	if o.key != "" {
		v, ok := obs.Indicators[o.key]
		return v, ok
	}
	return obs.Price, true
}

func (c *Condition) compare(obs Observation) (int, bool) {
	left, leftOK := c.left.resolve(obs)
	right, rightOK := c.right.resolve(obs)
	if !leftOK || !rightOK {
		return 0, false
	}
	return left.Cmp(right), true
}

// NeedsPrevious reports whether any comparison depends on the preceding observation.
func (c *Condition) NeedsPrevious() bool {
	if c.op == "crosses_above" || c.op == "crosses_below" {
		return true
	}
	for _, child := range c.children {
		if child.NeedsPrevious() {
			return true
		}
	}
	return false
}

// Match evaluates one tick and treats crossings as false without a previous price.
func (c *Condition) Match(current decimal.Decimal, previous *decimal.Decimal) bool {
	var prev *Observation
	if previous != nil {
		prev = &Observation{Price: *previous}
	}
	return c.match(Observation{Price: current}, prev)
}

// MatchDaily treats comparisons with missing indicator values as false.
func (c *Condition) MatchDaily(now Observation, previous *Observation) bool {
	return c.match(now, previous)
}

func (c *Condition) match(current Observation, previous *Observation) bool {
	switch c.op {
	case "all":
		for _, child := range c.children {
			if !child.match(current, previous) {
				return false
			}
		}
		return true
	case "any":
		for _, child := range c.children {
			if child.match(current, previous) {
				return true
			}
		}
		return false
	}
	cmp, ok := c.compare(current)
	if !ok {
		return false
	}
	switch c.op {
	case "gt":
		return cmp > 0
	case "gte":
		return cmp >= 0
	case "lt":
		return cmp < 0
	case "lte":
		return cmp <= 0
	case "crosses_above", "crosses_below":
		if previous == nil {
			return false
		}
		before, ok := c.compare(*previous)
		if c.op == "crosses_above" {
			return ok && cmp > 0 && before <= 0
		}
		return ok && cmp < 0 && before >= 0
	}
	return false
}
