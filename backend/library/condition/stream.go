package condition

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/shopspring/decimal"
)

// MaxStreamPeriod bounds the lookback of each moving window.
const MaxStreamPeriod = 1000

// MaxStreamSD limits the standard deviation multiplier for Bollinger Bands.
const MaxStreamSD = 100

// MinStreamPeriod accounts for RSI needing at least two periods.
func MinStreamPeriod(name string) int {
	if strings.EqualFold(name, "rsi") {
		return 2
	}
	return 1
}

// StreamDefaults returns a fresh parameter set without interval or output.
func StreamDefaults(name string) map[string]string {
	switch strings.ToLower(name) {
	case "sma", "ema", "rsi":
		return map[string]string{"time_period": "14", "series_type": "close"}
	case "roc":
		return map[string]string{"time_period": "9", "series_type": "close"}
	case "macd":
		return map[string]string{"fast_period": "12", "slow_period": "26", "signal_period": "9", "series_type": "close"}
	case "bbands":
		return map[string]string{"time_period": "20", "sd": "2", "ma_type": "SMA", "series_type": "close"}
	}
	return nil
}

// IsStreamIndicator reports whether the engine calculates this series locally.
func IsStreamIndicator(name string) bool {
	return StreamDefaults(name) != nil
}

func (i *Indicator) configureStream(interval string, node map[string]any) error {
	params := StreamDefaults(i.Name)
	if params == nil {
		return errors.New("stream mode supports only sma, ema, rsi, roc, macd and bbands indicators")
	}
	for key, value := range i.Params {
		if key == "output" {
			if len(IndicatorOutputs(i.Name)) > 1 {
				params[key] = value
			}
			continue
		}
		def, ok := params[key]
		if !ok {
			return fmt.Errorf("unsupported stream parameter %s for %s", key, i.Name)
		}
		_, numeric := node[key].(json.Number)
		switch key {
		case "series_type", "ma_type":
			if !strings.EqualFold(value, def) {
				return fmt.Errorf("stream %s must be %s", key, def)
			}
		case "sd":
			sd, err := decimal.NewFromString(value)
			if !numeric || err != nil || sd.Exponent() < -maxFractionDigits || sd.Exponent() >= maxIntegerDigits ||
				!sd.IsPositive() || sd.GreaterThan(decimal.NewFromInt(MaxStreamSD)) {
				return fmt.Errorf("bbands sd must be a number above zero and at most %d", MaxStreamSD)
			}
			params[key] = sd.String()
		default:
			minimum := MinStreamPeriod(i.Name)
			n, err := strconv.Atoi(value)
			if !numeric || err != nil || n < minimum || n > MaxStreamPeriod {
				return fmt.Errorf("%s must be an integer between %d and %d", key, minimum, MaxStreamPeriod)
			}
			params[key] = value
		}
	}
	if i.Name == "macd" {
		fast, _ := strconv.Atoi(params["fast_period"])
		slow, _ := strconv.Atoi(params["slow_period"])
		if fast >= slow {
			return errors.New("macd fast_period must be less than slow_period")
		}
	}
	params["interval"] = interval
	i.Params = params
	return nil
}
