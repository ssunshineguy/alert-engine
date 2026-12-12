package controller

import (
	"context"
	"errors"
	"time"

	api "alert-engine/backend/api/codegen"
	"alert-engine/backend/library/daily"
)

// BacktestRule returns trading dates and preserves exact numeric observations.
func (h handler) BacktestRule(ctx context.Context, p api.BacktestRuleParams) (api.BacktestRuleRes, error) {
	rows, found, err := h.store.Backtest(ctx, string(p.UserID), string(p.RuleID), p.Days)
	switch {
	case errors.Is(err, daily.ErrUnsupported):
		return &api.BadRequestHeaders{XRequestID: requestID(ctx), Response: api.ErrorResponse{Error: err.Error()}}, nil
	case err != nil:
		return &api.UnavailableHeaders{XRequestID: requestID(ctx), Response: api.ErrorResponse{Error: "Daily data is temporarily unavailable. Try again later."}}, nil
	case !found:
		return &api.RuleNotFoundHeaders{XRequestID: requestID(ctx), Response: api.ErrorResponse{Error: "Rule not found."}}, nil
	}
	alerts := make([]api.BacktestAlert, len(rows))
	for i, row := range rows {
		date, err := time.Parse(time.DateOnly, row.Date)
		if err != nil {
			return nil, err
		}
		values := make(api.AlertValues, len(row.Values))
		for name, value := range row.Values {
			values[name] = []byte(value.String())
		}
		alerts[i] = api.BacktestAlert{Symbol: api.Symbol(row.Symbol), TriggeredAt: date, Values: values}
	}
	return &api.BacktestResultHeaders{XRequestID: requestID(ctx), Response: api.BacktestResult{Alerts: alerts}}, nil
}
