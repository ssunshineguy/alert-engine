// Package condition evaluates rules independently of per-symbol state and data sources.
package condition

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/shopspring/decimal"
)

// ErrUnsupported marks an entire rule that requires data unavailable to the evaluator.
var ErrUnsupported = errors.New("condition requires data unavailable in this evaluation mode")

var errInvalid = errors.New("expected a comparison or a nonempty all/any group")
var fieldPath = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}(\.[^.\s]+)+$`)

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
	fields      []string
}

type operand struct {
	field    string
	constant *decimal.Decimal
	key      string
	interval string
}

type compiler struct {
	target, required string
	indicators       []Indicator
	fields           []string
	seen             map[string]bool
}

// ResolveMode infers the time frame, allowing price-only rules in stream or daily mode.
func ResolveMode(raw []byte, requested string) (string, error) {
	if requested != "" && requested != "stream" && requested != "daily" && requested != "news" {
		return "", errors.New("mode must be stream, daily or news")
	}
	var p compiler
	root, err := p.parse(raw)
	if err != nil {
		return "", err
	}
	if root.op == "news" {
		if requested != "" && requested != "news" {
			return "", errors.New("use news mode for press releases")
		}
		return "news", nil
	}
	if requested == "news" {
		return "", errors.New("news mode requires a standalone news condition")
	}
	if p.required != "" {
		if requested != "" && requested != p.required {
			return "", errors.New("use daily mode for 1day indicators and fundamental fields. Intraday indicators require stream mode")
		}
		return p.required, nil
	}
	if requested == "" {
		return "stream", nil
	}
	return requested, nil
}

// Compile prepares a stream rule for ticks and closed intraday candles.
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
	c.fields = p.fields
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
		if p.target == "stream" {
			return operand{}, ErrUnsupported
		}
		endpoint, _, _ := strings.Cut(field, ".")
		if len(field) > 1024 {
			return operand{}, errors.New("field must be at most 1024 bytes")
		}
		if endpoint == "api_usage" {
			return operand{}, errors.New("field requires a market data endpoint, api_usage is not supported")
		}
		if !fieldPath.MatchString(field) || strings.ContainsRune(field, 0) {
			return operand{}, errors.New("field must contain an endpoint and a dotted path")
		}
		if p.seen == nil {
			p.seen = make(map[string]bool)
		}
		if !p.seen[field] {
			p.fields = append(p.fields, field)
			p.seen[field] = true
		}
		return operand{field: field}, p.require("daily")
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

// Fields returns unique fundamental paths in the order used by the rule.
func (c *Condition) Fields() []string { return slices.Clone(c.fields) }

// Observation pairs one price with indicator values and fundamental fields for a symbol.
type Observation struct {
	Price      decimal.Decimal
	Indicators map[string]decimal.Decimal
	Fields     map[string]decimal.Decimal
}

func (o operand) resolve(obs Observation) (decimal.Decimal, bool) {
	if o.constant != nil {
		return *o.constant, true
	}
	if o.field != "" {
		v, ok := obs.Fields[o.field]
		return v, ok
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
	return c.match(Observation{Price: current}, prev, nil)
}

// MatchDaily treats comparisons with missing observations as false.
func (c *Condition) MatchDaily(now Observation, previous *Observation) bool {
	return c.match(now, previous, nil)
}

func (o operand) advances(closed func(string) bool) bool {
	return o.constant == nil && (o.interval == "" || closed != nil && closed(o.interval))
}

// MatchStream checks crossings when either operand advances on a tick or candle close.
func (c *Condition) MatchStream(now Observation, previous *Observation, closed func(interval string) bool) bool {
	return c.match(now, previous, closed)
}

func (c *Condition) match(current Observation, previous *Observation, closed func(string) bool) bool {
	switch c.op {
	case "all":
		for _, child := range c.children {
			if !child.match(current, previous, closed) {
				return false
			}
		}
		return true
	case "any":
		for _, child := range c.children {
			if child.match(current, previous, closed) {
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
		if previous == nil || !c.left.advances(closed) && !c.right.advances(closed) {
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
