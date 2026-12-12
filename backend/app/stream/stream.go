// Package stream shares exact market observations between the feed, eval API and worker.
package stream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/shopspring/decimal"
)

// ErrOrder rejects a whole batch if one symbol moves backwards in event time.
var ErrOrder = errors.New("timestamp is before the previous tick for this symbol")

// ErrRetry marks a failed transaction known not to have attempted commit.
var ErrRetry = errors.New("batch was not committed")

// OrderError exposes only the input position, even when cleanup also fails.
type OrderError struct{ Index int }

// Error identifies the first rejected tick without including its payload.
func (e OrderError) Error() string { return fmt.Sprintf("ticks[%d]: %s", e.Index, ErrOrder) }

// Unwrap lets the live feed discard late quotes without parsing HTTP diagnostics.
func (e OrderError) Unwrap() error { return ErrOrder }

// ErrInvalid identifies input that cannot be represented in storage.
var ErrInvalid = errors.New("invalid tick")

// ErrCorrection marks a closed candle update that cannot trigger a live price rule.
var ErrCorrection = errors.New("quote belongs to a closed market minute")

// Tick preserves the provider timestamp for ordering and sets ReceivedAt only for WebSocket quotes.
type Tick struct {
	Symbol     string
	Price      decimal.Decimal
	Timestamp  time.Time
	ReceivedAt time.Time
}

// Alert separates event time from the detection time used by the alerts cursor.
type Alert struct {
	RuleID, Symbol          string
	TriggeredAt, DetectedAt time.Time
	Price                   decimal.Decimal
}

type loggerKey struct{}

// WithLogger carries request correlation to storage.
func WithLogger(ctx context.Context, logger *slog.Logger) context.Context {
	return context.WithValue(ctx, loggerKey{}, logger)
}

// Logger falls back to the process logger outside HTTP requests.
func Logger(ctx context.Context) *slog.Logger {
	if log, ok := ctx.Value(loggerKey{}).(*slog.Logger); ok {
		return log
	}
	return slog.Default()
}
