// Package controller accepts authenticated evaluation ticks for the rules worker.
package controller

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/ogen-go/ogen/ogenerrors"
	"github.com/ogen-go/ogen/validate"
	"github.com/shopspring/decimal"

	api "alert-engine/backend/api/codegen"
	"alert-engine/backend/app/stream"
)

// Store commits a batch before Process returns.
type Store interface {
	Process(context.Context, []stream.Tick) error
}

type handler struct {
	api.UnimplementedHandler
	store Store
	token string
}

// New exposes only the tick submission operation from the shared contract.
func New(store Store, token string, logger *slog.Logger) (http.Handler, error) {
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("evaluation token required")
	}
	h := handler{store: store, token: token}
	router, err := api.NewServer(h, h, api.WithErrorHandler(func(ctx context.Context, _ http.ResponseWriter, _ *http.Request, _ error) {
		stream.Logger(ctx).Warn("Could not write evaluation response")
	}))
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("POST /eval/ticks", router)
	return requests(mux, logger, 32), nil
}

// HandleEvalBearer rejects mismatches before the generated server reads the batch.
func (h handler) HandleEvalBearer(ctx context.Context, _ api.OperationName, bearer api.EvalBearer) (context.Context, error) {
	if subtle.ConstantTimeCompare([]byte(h.token), []byte(bearer.Token)) != 1 {
		return ctx, ogenerrors.ErrSkipServerSecurity
	}
	return ctx, nil
}

// SubmitTicks acknowledges all ticks only after the worker commits.
func (h handler) SubmitTicks(ctx context.Context, batch *api.TickBatch, _ api.SubmitTicksParams) (api.SubmitTicksRes, error) {
	ticks := make([]stream.Tick, len(batch.Ticks))
	for i, t := range batch.Ticks {
		ticks[i] = stream.Tick{Symbol: string(t.Symbol), Timestamp: t.Timestamp.UTC(), Price: decimal.Decimal(t.Price)}
	}
	if err := h.store.Process(ctx, ticks); err != nil {
		return nil, err
	}
	return &api.TicksAcceptedHeaders{
		XRequestID: requestID(ctx), Response: api.TicksAccepted{Accepted: len(ticks)},
	}, nil
}

const (
	unauthorized = "A valid evaluation bearer token is required."
	unavailable  = "The service is temporarily unavailable."
)

// NewError supplies safe JSON errors for both middleware and handler failures.
func (handler) NewError(ctx context.Context, err error) *api.UnexpectedErrorStatusCodeWithHeaders {
	status, message := classify(err)
	return &api.UnexpectedErrorStatusCodeWithHeaders{
		StatusCode: status, XRequestID: requestID(ctx), Response: api.ErrorResponse{Error: message},
	}
}

func classify(err error) (int, string) {
	var order stream.OrderError
	var security *ogenerrors.SecurityError
	var tooLarge *http.MaxBytesError
	var request *ogenerrors.DecodeRequestError
	var media *validate.InvalidContentTypeError
	switch {
	case errors.As(err, &security):
		return 401, unauthorized
	case errors.As(err, &tooLarge):
		return 413, "Reduce the request body to 1 MiB or less."
	case errors.As(err, &order):
		return 400, order.Error()
	case errors.Is(err, stream.ErrOrder):
		return 400, stream.ErrOrder.Error()
	case errors.Is(err, stream.ErrInvalid):
		return 400, "Check the symbol, price range and timestamp for each tick."
	case errors.Is(err, os.ErrDeadlineExceeded), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return 503, unavailable
	case errors.As(err, &request):
		if errors.As(err, &media) || strings.HasPrefix(request.Err.Error(), "parse media type:") {
			return 415, "Use Content-Type application/json."
		}
		return 400, "Send a ticks array. Each tick requires only a nonblank symbol, numeric price and RFC 3339 timestamp."
	default:
		return 503, unavailable
	}
}
