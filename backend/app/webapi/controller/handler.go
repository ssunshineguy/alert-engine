// Package controller adapts the generated OpenAPI operations to rule management.
package controller

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/ogen-go/ogen/ogenerrors"
	"github.com/shopspring/decimal"

	api "alert-engine/backend/api/codegen"
	"alert-engine/backend/app/daily"
	"alert-engine/backend/app/stream/condition"
	"alert-engine/backend/app/webapi"
)

// Store scopes each user operation to the supplied login.
type Store interface {
	Login(context.Context, string) error
	CreateRule(context.Context, string, webapi.Rule) (string, error)
	ListRules(context.Context, string) ([]webapi.Rule, error)
	Backtest(context.Context, string, string, int) ([]daily.Result, bool, error)
	ListAlerts(context.Context, string, time.Time) ([]webapi.Alert, error)
	DeleteRule(context.Context, string, string) (bool, error)
	Instruments(context.Context, string, int, string) ([]webapi.Instrument, error)
	Metrics(context.Context) ([]webapi.Metric, error)
}

type handler struct {
	api.UnimplementedHandler
	store Store
}

// New mounts the contract router behind admission and request ID handling.
func New(store Store, logger *slog.Logger) (http.Handler, error) {
	h := handler{store: store}
	router, err := api.NewServer(h, h,
		api.WithErrorHandler(writeHandlerError),
		api.WithNotFound(func(w http.ResponseWriter, _ *http.Request) { fail(w, 404, "Route not found.") }),
		api.WithMethodNotAllowed(func(w http.ResponseWriter, _ *http.Request, allowed string) {
			w.Header().Set("Allow", allowed)
			fail(w, 405, "Method not allowed.")
		}),
	)
	if err != nil {
		return nil, err
	}
	routes := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if route, ok := router.FindPath(r.Method, r.URL); ok && route.Name() == api.ListAlertsOperation {
			h.alerts(w, r, route.Args()[0])
			return
		}
		router.ServeHTTP(w, r)
	})
	return requests(routes, logger, 32), nil
}

// HandleEvalBearer denies tick submission until the evaluation worker is connected.
func (handler) HandleEvalBearer(ctx context.Context, _ api.OperationName, _ api.EvalBearer) (context.Context, error) {
	return ctx, ogenerrors.ErrSkipServerSecurity
}

func requestID(ctx context.Context) api.RequestId { return api.RequestId(webapi.RequestID(ctx)) }

// LoginUser returns the public login without exposing the internal database key.
func (h handler) LoginUser(ctx context.Context, req *api.LoginRequest, _ api.LoginUserParams) (api.LoginUserRes, error) {
	if strings.TrimSpace(string(req.Login)) == "" {
		return &api.InvalidLoginHeaders{XRequestID: requestID(ctx), Response: api.ErrorResponse{Error: "login must not be blank."}}, nil
	}
	if err := h.store.Login(ctx, string(req.Login)); err != nil {
		return nil, err
	}
	return &api.LoginResultHeaders{XRequestID: requestID(ctx), Response: api.LoginResult{UserID: req.Login}}, nil
}

// CreateRule accepts a rule without requiring a previous login request.
func (h handler) CreateRule(ctx context.Context, req *api.RuleCreate, p api.CreateRuleParams) (api.CreateRuleRes, error) {
	reject := func(reason string) (api.CreateRuleRes, error) {
		webapi.Logger(ctx).Info("Invalid rule")
		return &api.InvalidRuleHeaders{XRequestID: requestID(ctx), Response: api.ErrorResponse{Error: reason}}, nil
	}
	if strings.TrimSpace(string(req.Name)) == "" {
		return reject("name must not be blank.")
	}
	symbols := make([]string, len(req.Symbols))
	for i, s := range req.Symbols {
		if strings.TrimSpace(string(s)) == "" {
			return reject("symbols must contain nonblank strings.")
		}
		if len(s) > 1024 || strings.ContainsAny(string(s), ",\r\n") {
			return reject("Each symbol must be at most 1024 bytes without commas or line breaks.")
		}
		symbols[i] = string(s)
	}
	if decimalExpansion(&req.Condition) > maxBodyBytes {
		return reject("The numeric values in condition are too large.")
	}
	raw, err := req.Condition.MarshalJSON()
	if err != nil {
		return nil, err
	}
	mode, err := condition.ResolveMode(raw, string(req.Mode.Value))
	if err != nil {
		return reject(err.Error())
	}
	if mode == "daily" {
		for _, symbol := range symbols {
			if strings.HasPrefix(symbol, "EVAL:") {
				return reject("EVAL: symbols require stream mode. Choose market symbols for daily rules.")
			}
		}
	}
	if req.Mode.Set {
		if mode == "stream" {
			if _, err := condition.Compile(raw); err != nil {
				return reject("Realtime (stream) rules currently support only prices and numbers.")
			}
		} else if _, err := condition.CompileDaily(raw); err != nil {
			return reject("Daily rules currently support only prices, numbers and 1day indicators.")
		}
	}
	id, err := h.store.CreateRule(ctx, string(p.UserID), webapi.Rule{
		Name: string(req.Name), Symbols: symbols, Condition: raw, Mode: mode,
	})
	if err != nil {
		return nil, err
	}
	return &api.RuleCreatedHeaders{XRequestID: requestID(ctx), Response: api.RuleCreated{RuleID: api.RuleId(id)}}, nil
}

// Bound the combined expansion of exponent notation before serializing a nested rule.
func decimalExpansion(c *api.Condition) int64 {
	var total int64
	switch c.OneOf.Type {
	case api.ComparisonConditionSum:
		cmp := &c.OneOf.Comparison
		for _, o := range []*api.Operand{&cmp.Left, &cmp.Right} {
			if o.IsValueOperand() {
				exp := int64(decimal.Decimal(o.ValueOperand.Value).Exponent())
				if exp < 0 {
					exp = -exp
				}
				total += exp
			}
		}
	case api.AllConditionConditionSum, api.AnyConditionConditionSum:
		children := c.OneOf.AllCondition.All
		if c.OneOf.IsAnyCondition() {
			children = c.OneOf.AnyCondition.Any
		}
		for i := range children {
			total += decimalExpansion(&children[i])
		}
	}
	return total
}

// ListRules always returns an array, even for an unknown login.
func (h handler) ListRules(ctx context.Context, p api.ListRulesParams) (api.ListRulesRes, error) {
	records, err := h.store.ListRules(ctx, string(p.UserID))
	if err != nil {
		return nil, err
	}
	rules := make([]api.Rule, len(records))
	for i, r := range records {
		entry := &rules[i]
		entry.RuleID = api.RuleId(r.ID)
		entry.Name = api.RuleName(r.Name)
		if r.Mode == "" {
			mode, err := condition.ResolveMode(r.Condition, "")
			if err != nil {
				mode = string(api.RuleModeStream)
			}
			r.Mode = mode
		}
		entry.Mode = api.NewOptRuleMode(api.RuleMode(r.Mode))
		entry.Symbols = make(api.Symbols, len(r.Symbols))
		for j, s := range r.Symbols {
			entry.Symbols[j] = api.Symbol(s)
		}
		if err := entry.Condition.UnmarshalJSON(r.Condition); err != nil {
			return nil, err
		}
	}
	return &api.RuleListHeaders{XRequestID: requestID(ctx), Response: api.RuleList{Rules: rules}}, nil
}

// DeleteRule returns the same 404 for another user’s rule and a missing rule.
func (h handler) DeleteRule(ctx context.Context, p api.DeleteRuleParams) (api.DeleteRuleRes, error) {
	deleted, err := h.store.DeleteRule(ctx, string(p.UserID), string(p.RuleID))
	if err != nil {
		return nil, err
	}
	if !deleted {
		return &api.RuleNotFoundHeaders{XRequestID: requestID(ctx), Response: api.ErrorResponse{Error: "Rule not found."}}, nil
	}
	return &api.DeleteRuleNoContent{XRequestID: requestID(ctx)}, nil
}
