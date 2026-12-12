package condition

import (
	"errors"
	"fmt"
	"testing"

	"github.com/shopspring/decimal"
)

func mustCompile(t *testing.T, raw string) *Condition {
	t.Helper()
	c, err := Compile([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestComparisons(t *testing.T) {
	prices := []string{"10", "9", "10", "11", "12", "8", "7", "11"}
	for _, tc := range []struct {
		op   string
		want []bool
	}{
		{"gt", []bool{false, false, false, true, true, false, false, true}},
		{"gte", []bool{true, false, true, true, true, false, false, true}},
		{"lt", []bool{false, true, false, false, false, true, true, false}},
		{"lte", []bool{true, true, true, false, false, true, true, false}},
		{"crosses_above", []bool{false, false, false, true, false, false, false, true}},
		{"crosses_below", []bool{false, true, false, false, false, true, false, false}},
	} {
		t.Run(tc.op, func(t *testing.T) {
			c := mustCompile(t, fmt.Sprintf(`{"left":{"price":{}},"op":"%s","right":{"value":10}}`, tc.op))
			var prev *decimal.Decimal
			for i, price := range prices {
				current := decimal.RequireFromString(price)
				if got := c.Match(current, prev); got != tc.want[i] {
					t.Errorf("tick %d, price %s: got %t, want %t", i, price, got, tc.want[i])
				}
				prev = &current
			}
		})
	}
}

func TestCrossingUsesBothOperands(t *testing.T) {
	c := mustCompile(t, `{"left":{"value":1e-1},"op":"crosses_below","right":{"price":{}}}`)
	previous := decimal.RequireFromString("0.1")
	current := decimal.RequireFromString("0.10000000000000001")
	if c.Match(current, nil) || !c.Match(current, &previous) || c.Match(previous, &current) {
		t.Fatal("only the move above 0.1 with a prior observation should cross")
	}
}

func TestNestedConditions(t *testing.T) {
	c := mustCompile(t, `{"all":[
		{"left":{"price":{}},"op":"gte","right":{"value":0}},
		{"any":[
			{"left":{"price":{}},"op":"lt","right":{"value":1}},
			{"left":{"value":9},"op":"crosses_below","right":{"price":{}}}
		]},
		{"left":{"value":0.10000000000000001},"op":"gt","right":{"value":0.1}},
		{"left":{"price":{}},"op":"lte","right":{"price":{}}}
	]}`)
	prev := decimal.NewFromInt(9)
	for price, want := range map[int64]bool{-1: false, 0: true, 1: false, 9: false, 10: true} {
		if got := c.Match(decimal.NewFromInt(price), &prev); got != want {
			t.Errorf("price %d: got %t, want %t", price, got, want)
		}
	}
}

func TestUnsupportedSkipsWholeRule(t *testing.T) {
	for _, raw := range []string{
		`{"news":{}}`,
		`{"all":[{"left":{"field":"earnings.earnings.0.value"},"op":"gt","right":{"value":0}}]}`,
		`{"any":[{"left":{"value":1},"op":"gt","right":{"value":0}},
			{"left":{"price":{}},"op":"lt","right":{"indicator":{"name":"sma","interval":"1day"}}}]}`,
	} {
		if c, err := Compile([]byte(raw)); c != nil || !errors.Is(err, ErrUnsupported) {
			t.Errorf("Compile(%s) = %v, %v", raw, c, err)
		}
	}
}

func TestInvalidCondition(t *testing.T) {
	for _, raw := range []string{
		`{`, `{}`, `null`, `[]`, `{"all":[]}`, `{"any":null}`, `{"any":[null]}`, `{"all":[],"any":[]}`,
		`{"left":{"price":{}},"op":"lt","right":{"value":0}} {}`,
		`{"left":{"price":{}},"op":"lt","right":{"value":0},"extra":1}`,
		`{"left":{"price":{}},"op":"eq","right":{"value":1}}`,
		`{"left":{"price":{}},"op":"gt"}`,
		`{"left":{"price":null},"op":"gt","right":{"value":1}}`,
		`{"left":{"price":{"x":1}},"op":"gt","right":{"value":1}}`,
		`{"left":{"price":{},"value":1},"op":"gt","right":{"value":1}}`,
		`{"left":{"price":{}},"op":"gt","right":{"value":"1"}}`,
		`{"left":{"price":{}},"op":"gt","right":{"value":null}}`,
		`{"left":{"price":{}},"op":"gt","right":{"value":1e2147483647}}`,
	} {
		if c, err := Compile([]byte(raw)); c != nil || !errors.Is(err, errInvalid) {
			t.Errorf("Compile(%s) = %v, %v", raw, c, err)
		}
	}
}
