// Package webapi describes the data shared by rule management and its storage adapter.
package webapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/shopspring/decimal"
)

// ErrUnavailable marks a database failure that callers can retry later.
var ErrUnavailable = errors.New("storage unavailable")

// ErrInvalid identifies input that cannot be represented in PostgreSQL.
var ErrInvalid = errors.New("invalid data")

// Rule preserves the validated condition as JSON, including provider-specific parameters.
type Rule struct {
	ID        string
	Name      string
	Symbols   []string
	Condition json.RawMessage
	Mode      string
}

// Alert retains both the original event time and the detection cursor.
type Alert struct {
	ID, RuleID, Symbol      string
	TriggeredAt, DetectedAt time.Time
	NewsID, Title, Source   string
	Price                   decimal.Decimal
	Indicators              map[string]decimal.Decimal
}

// Instrument contains the values the rule editor needs to identify a symbol.
type Instrument struct {
	Symbol string
	Name   string
	Type   string
}

// Metric keeps the original parameter metadata until the editor requests it.
type Metric struct {
	Code       string
	Name       string
	Parameters json.RawMessage
}

type requestKey struct{}
type request struct {
	id     string
	logger *slog.Logger
}

// WithRequest associates the transport's validated correlation ID with downstream logs.
func WithRequest(ctx context.Context, id string, logger *slog.Logger) context.Context {
	return context.WithValue(ctx, requestKey{}, request{id, logger.With("request_id", id)})
}

// RequestID returns the accepted or generated request ID.
func RequestID(ctx context.Context) string {
	info, _ := ctx.Value(requestKey{}).(request)
	return info.id
}

// Logger carries request metadata through the storage calls.
func Logger(ctx context.Context) *slog.Logger {
	if info, ok := ctx.Value(requestKey{}).(request); ok {
		return info.logger
	}
	return slog.Default()
}
