// Package daily evaluates closed candles for historical queries and scheduled firings.
package daily

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/library/condition"
	"alert-engine/backend/library/marketdata"
)

// ErrUnsupported identifies rules that cannot be replayed over daily candles.
var ErrUnsupported = errors.New("use prices, fundamental fields or 1day indicators on market symbols for backtests")

// ErrUnavailable signals incomplete history or a market data outage.
var ErrUnavailable = errors.New("daily observations unavailable")

// Day groups a symbol's inputs by trading date.
type Day struct {
	Date string
	Obs  condition.Observation
}

// Firing records the observed operands when a rule becomes true.
type Firing struct {
	Date   string
	Values map[string]decimal.Decimal
}

// Result is an in-window firing on a specific instrument.
type Result struct {
	Symbol string
	Date   string
	Values map[string]decimal.Decimal
}

// Evaluate uses the candle before start for crossings and returns the final latch.
func Evaluate(rule *condition.Condition, series []Day, start int, matched bool) ([]Firing, bool) {
	indicators := rule.Indicators()
	labels := make(map[string]string, len(indicators))
	counts := make(map[string]int)
	for _, v := range indicators {
		counts[v.Name]++
	}
	for _, v := range indicators {
		key := v.Key()
		labels[key] = v.Name
		if counts[v.Name] > 1 || v.Name == "price" {
			labels[key] = key
		}
	}
	var out []Firing
	for i := start; i < len(series); i++ {
		var prev *condition.Observation
		if i > 0 {
			prev = &series[i-1].Obs
		}
		day := series[i]
		hit := rule.MatchDaily(day.Obs, prev)
		if hit && !matched {
			values := map[string]decimal.Decimal{"price": day.Obs.Price}
			for path, value := range day.Obs.Fields {
				values[path] = value
			}
			for key, label := range labels {
				if v, ok := day.Obs.Indicators[key]; ok {
					values[label] = v
				}
			}
			out = append(out, Firing{day.Date, values})
		}
		matched = hit
	}
	return out, matched
}

// Backtest replays each instrument independently without updating live alerts or cursors.
func Backtest(ctx context.Context, pool marketdata.Database, symbols []string, raw []byte, days int, key string) ([]Result, error) {
	rule, err := condition.CompileDaily(raw)
	if err != nil || days < 1 || days > 4999 {
		return nil, ErrUnsupported
	}
	for _, symbol := range symbols {
		if !validSymbol(symbol) {
			return nil, ErrUnsupported
		}
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		return nil, ErrUnavailable
	}
	now := time.Now()
	local := now.In(ny)
	session := ClosedDate(local, LocalClose(local))
	calendar := now.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	size := days
	if rule.NeedsPrevious() {
		size++
	}
	seen := map[string]bool{}
	var out []Result
	for _, symbol := range symbols {
		if seen[symbol] {
			continue
		}
		seen[symbol] = true
		kind, err := instrumentKind(ctx, pool, symbol)
		if err != nil {
			return nil, ErrUnavailable
		}
		cutoff := session
		if IsCurrency(symbol, kind) {
			cutoff = calendar
		}
		series, err := Load(ctx, pool, symbol, cutoff, size, rule, key)
		if err != nil {
			return nil, err
		}
		if size > days && len(series) < size {
			return nil, ErrUnavailable
		}
		firings, _ := Evaluate(rule, series, max(0, len(series)-days), false)
		for _, f := range firings {
			out = append(out, Result{symbol, f.Date, f.Values})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out, nil
}

func validSymbol(symbol string) bool {
	return strings.TrimSpace(symbol) != "" && !strings.HasPrefix(symbol, "EVAL:") && !strings.ContainsAny(symbol, ",\r\n") && len(symbol) <= 1024
}
