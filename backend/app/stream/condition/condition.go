// Package condition evaluates price rules independently of per-symbol stream state.
package condition

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/shopspring/decimal"
)

// ErrUnsupported marks an entire rule that needs data beyond tick prices.
var ErrUnsupported = errors.New("condition requires non-price data")

var errInvalid = errors.New("invalid price condition")

const (
	maxIntegerDigits  = 131072
	maxFractionDigits = 16383
)

// Condition is immutable and can be shared across symbols.
type Condition struct {
	op          string
	children    []*Condition
	left, right operand
}

type operand struct {
	constant *decimal.Decimal
}

func (o operand) resolve(price decimal.Decimal) decimal.Decimal {
	if o.constant != nil {
		return *o.constant
	}
	return price
}

// Compile parses a stored condition and resolves its numeric constants once.
func Compile(raw []byte) (*Condition, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var root map[string]any
	if err := decoder.Decode(&root); err != nil {
		return nil, errInvalid
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errInvalid
	}
	return compile(root)
}

func compile(node map[string]any) (*Condition, error) {
	switch len(node) {
	case 1:
		if _, ok := node["news"]; ok {
			return nil, ErrUnsupported
		}
		for _, op := range []string{"all", "any"} {
			items, ok := node[op].([]any)
			if !ok || len(items) == 0 {
				continue
			}
			group := &Condition{op: op, children: make([]*Condition, len(items))}
			for i, item := range items {
				child, _ := item.(map[string]any)
				nested, err := compile(child)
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
			left, err := parseOperand(node["left"])
			if err != nil {
				return nil, err
			}
			right, err := parseOperand(node["right"])
			if err != nil {
				return nil, err
			}
			return &Condition{op: op, left: left, right: right}, nil
		}
	}
	return nil, errInvalid
}

func parseOperand(value any) (operand, error) {
	node, _ := value.(map[string]any)
	if len(node) != 1 {
		return operand{}, errInvalid
	}
	if _, ok := node["indicator"]; ok {
		return operand{}, ErrUnsupported
	}
	if _, ok := node["field"]; ok {
		return operand{}, ErrUnsupported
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

func (c *Condition) compare(price decimal.Decimal) int {
	return c.left.resolve(price).Cmp(c.right.resolve(price))
}

// Match evaluates one tick and treats crossings as false without a previous price.
func (c *Condition) Match(current decimal.Decimal, previous *decimal.Decimal) bool {
	switch c.op {
	case "all":
		for _, child := range c.children {
			if !child.Match(current, previous) {
				return false
			}
		}
		return true
	case "any":
		for _, child := range c.children {
			if child.Match(current, previous) {
				return true
			}
		}
	case "gt":
		return c.compare(current) > 0
	case "gte":
		return c.compare(current) >= 0
	case "lt":
		return c.compare(current) < 0
	case "lte":
		return c.compare(current) <= 0
	case "crosses_above":
		return previous != nil && c.compare(current) > 0 && c.compare(*previous) <= 0
	case "crosses_below":
		return previous != nil && c.compare(current) < 0 && c.compare(*previous) >= 0
	}
	return false
}
