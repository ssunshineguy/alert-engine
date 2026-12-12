package candle

import (
	"slices"
	"strconv"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/app/stream/condition"
)

// Bound the scale of recursive averages independently of the number of candles.
const places = 34

var hundred = decimal.NewFromInt(100)

type average struct {
	Count int
	Value decimal.Decimal
}

func (a *average) add(x decimal.Decimal, period int, wilder bool) (decimal.Decimal, bool) {
	if a.Count < period {
		a.Value = a.Value.Add(x)
		a.Count++
		if a.Count < period {
			return decimal.Zero, false
		}
		a.Value = a.Value.DivRound(decimal.NewFromInt(int64(period)), places)
	} else {
		weight, divisor := 2, period+1
		if wilder {
			weight, divisor = 1, period
		}
		delta := x.Sub(a.Value).Mul(decimal.NewFromInt(int64(weight)))
		a.Value = a.Value.Add(delta.DivRound(decimal.NewFromInt(int64(divisor)), places))
	}
	return a.Value, true
}

type study struct {
	Spec condition.Indicator
	accumulator
	Anchors [2]*accumulator `json:",omitzero"`
}

type accumulator struct {
	Last     time.Time
	Window   []decimal.Decimal `json:",omitempty"`
	Cursor   int               `json:",omitempty"`
	Sum      decimal.Decimal   `json:",omitzero"`
	Squares  decimal.Decimal   `json:",omitzero"`
	Previous *decimal.Decimal  `json:",omitempty"`
	Fast     average           `json:",omitzero"`
	Slow     average           `json:",omitzero"`
	Signal   average           `json:",omitzero"`
}

func (a accumulator) clone() accumulator {
	a.Window = slices.Clone(a.Window)
	return a
}

func (s *study) observe(bar Bar) (decimal.Decimal, bool) {
	// Only today and yesterday survive in the archive. Keep the state before each UTC day.
	if !s.Last.IsZero() && !s.Last.Truncate(24*time.Hour).Equal(bar.Start.Truncate(24*time.Hour)) {
		previous := s.clone()
		s.Anchors = [2]*accumulator{s.Anchors[1], &previous}
	}
	s.Last = bar.Start
	return s.add(bar.Close)
}

func (s *study) rewind(first time.Time) {
	s.accumulator = accumulator{}
	for _, prior := range s.Anchors {
		if prior != nil && prior.Last.Before(first) {
			s.accumulator = prior.clone()
		}
	}
	s.Anchors = [2]*accumulator{}
}

func (s *study) push(x decimal.Decimal, period int) (decimal.Decimal, bool) {
	if len(s.Window) < period {
		s.Window = append(s.Window, x)
		return decimal.Zero, false
	}
	old := s.Window[s.Cursor]
	s.Window[s.Cursor] = x
	s.Cursor = (s.Cursor + 1) % period
	return old, true
}

func (s *study) add(x decimal.Decimal) (decimal.Decimal, bool) {
	params := s.Spec.Params
	if s.Spec.Name == "macd" {
		return s.macd(x)
	}
	period, err := strconv.Atoi(params["time_period"])
	if err != nil || period < 1 {
		return decimal.Zero, false
	}
	switch s.Spec.Name {
	case "sma", "bbands":
		old, _ := s.push(x, period)
		s.Sum = s.Sum.Add(x).Sub(old)
		if s.Spec.Name == "bbands" {
			s.Squares = s.Squares.Add(x.Mul(x)).Sub(old.Mul(old))
		}
		if len(s.Window) < period {
			return decimal.Zero, false
		}
		n := decimal.NewFromInt(int64(period))
		mean := s.Sum.DivRound(n, places)
		if s.Spec.Name == "sma" || params["output"] == "middle_band" {
			return mean, true
		}
		// Population variance times n² avoids subtracting two rounded averages.
		root, err := s.Squares.Mul(n).Sub(s.Sum.Mul(s.Sum)).SqrtRound(places)
		if err != nil {
			return decimal.Zero, false
		}
		sd, err := decimal.NewFromString(params["sd"])
		if err != nil {
			return decimal.Zero, false
		}
		width := root.Mul(sd).DivRound(n, places)
		if params["output"] == "lower_band" {
			return mean.Sub(width), true
		}
		return mean.Add(width), true
	case "ema":
		return s.Fast.add(x, period, false)
	case "rsi":
		previous := s.Previous
		s.Previous = &x
		if previous == nil {
			return decimal.Zero, false
		}
		change := x.Sub(*previous)
		gain, ready := s.Fast.add(decimal.Max(change, decimal.Zero), period, true)
		loss, _ := s.Slow.add(decimal.Max(change.Neg(), decimal.Zero), period, true)
		total := gain.Add(loss)
		if !ready || total.IsZero() {
			return decimal.Zero, ready
		}
		return hundred.Mul(gain).DivRound(total, places), true
	case "roc":
		base, ready := s.push(x, period)
		if !ready || base.IsZero() {
			return decimal.Zero, false
		}
		return x.Sub(base).Mul(hundred).DivRound(base, places), true
	}
	return decimal.Zero, false
}

func (s *study) macd(x decimal.Decimal) (decimal.Decimal, bool) {
	params := s.Spec.Params
	fast, errFast := strconv.Atoi(params["fast_period"])
	slow, errSlow := strconv.Atoi(params["slow_period"])
	signal, errSignal := strconv.Atoi(params["signal_period"])
	if errFast != nil || errSlow != nil || errSignal != nil || fast < 1 || slow <= fast || signal < 1 {
		return decimal.Zero, false
	}
	// Seed both averages at the same close using their respective trailing windows.
	if s.Slow.Count >= slow-fast {
		s.Fast.add(x, fast, false)
	}
	slowValue, ready := s.Slow.add(x, slow, false)
	if !ready {
		return decimal.Zero, false
	}
	line := s.Fast.Value.Sub(slowValue)
	signalValue, signalReady := s.Signal.add(line, signal, false)
	switch params["output"] {
	case "macd_signal":
		return signalValue, signalReady
	case "macd_hist":
		return line.Sub(signalValue), signalReady
	default:
		return line, true
	}
}
