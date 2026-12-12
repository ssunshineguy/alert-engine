package controller

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/ogen-go/ogen/ogenerrors"
	"github.com/ogen-go/ogen/validate"

	api "alert-engine/backend/api/codegen"
	"alert-engine/backend/app/webapi"
)

// NewError maps router and storage failures to public messages without including request data.
func (handler) NewError(ctx context.Context, err error) *api.UnexpectedErrorStatusCodeWithHeaders {
	status, message := classify(err)
	if status == 400 {
		webapi.Logger(ctx).Info("Request validation failed", "reason", message)
	}
	return &api.UnexpectedErrorStatusCodeWithHeaders{
		StatusCode: status, XRequestID: requestID(ctx), Response: api.ErrorResponse{Error: message},
	}
}

func writeHandlerError(ctx context.Context, w http.ResponseWriter, _ *http.Request, err error) {
	status, message := classify(err)
	if status == 500 {
		webapi.Logger(ctx).Error("Response encoding failed")
		return
	}
	fail(w, status, message)
}

func classify(err error) (int, string) {
	var large *http.MaxBytesError
	var param *ogenerrors.DecodeParamError
	var request *ogenerrors.DecodeRequestError
	var media *validate.InvalidContentTypeError
	switch {
	case errors.As(err, &large):
		return 413, "Reduce the request body to 1 MiB or less."
	case errors.As(err, &media):
		return 415, "Use Content-Type application/json."
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled), errors.Is(err, webapi.ErrUnavailable):
		return 503, "The service is temporarily unavailable."
	case errors.Is(err, webapi.ErrInvalid):
		return 400, "Check the length, characters and numeric range of the supplied values."
	case errors.As(err, &param):
		switch param.Name {
		case "mode":
			return 400, "mode must be stream, daily or news."
		case "days":
			return 400, "days must be an integer from 1 to 4999."
		case "limit":
			return 400, "limit must be an integer from 1 to 100."
		case "q":
			return 400, "q must contain at most 128 characters."
		case "user_id":
			return 400, "user_id must be a nonblank login."
		default:
			return 400, "Invalid parameter: " + param.Name + "."
		}
	case errors.As(err, &request):
		return invalidRequest(request)
	case ogenerrors.ErrorCode(err) == 501:
		return 501, "This operation is not implemented."
	case ogenerrors.ErrorCode(err) == 400:
		return 400, "Check the request parameters."
	default:
		return 500, "Internal server error."
	}
}

func invalidRequest(err *ogenerrors.DecodeRequestError) (int, string) {
	var body *ogenerrors.DecodeBodyError
	switch {
	case errors.Is(err, validate.ErrBodyRequired):
		return 400, "A JSON request body is required."
	case errors.As(err, &body) && !json.Valid(body.Body):
		return 400, "Malformed JSON. Send a single JSON object."
	case strings.Contains(err.Err.Error(), "parse media type"):
		return 415, "Use Content-Type application/json."
	case err.Name == api.LoginUserOperation:
		return 400, "Send only login as a nonblank string."
	case err.Name == api.CreateRuleOperation:
		return 400, ruleError(err.Err)
	default:
		return 400, "Invalid request body."
	}
}

func ruleError(err error) string {
	var fields *validate.Error
	var field string
	for errors.As(err, &fields) && len(fields.Fields) > 0 {
		field = fields.Fields[0].Name
		err = fields.Fields[0].Error
	}
	if field == "" {
		// ogen wraps type mismatches with field names before schema validation runs.
		detail := err.Error()
		if strings.Contains(detail, "MaxDecodeExponent") {
			return "The numeric exponent in condition is too large."
		}
		for _, key := range []string{"mode", "field", "value", "output", "interval", "time_period", "name", "symbols", "op", "left", "right"} {
			if strings.Contains(detail, `field "`+key+`"`) {
				field = key
				break
			}
		}
	}
	switch field {
	case "mode":
		return "mode must be stream, daily or news. Omit mode for automatic selection."
	case "output":
		return "indicator.output must be a nonempty string naming a line of the indicator."
	case "interval":
		return "Use indicator.interval 1day for daily rules. Realtime rules do not support indicators."
	case "time_period":
		return "indicator.time_period must be a positive integer."
	case "op":
		return "op must be gt, gte, lt, lte, crosses_above or crosses_below."
	case "symbols":
		return "symbols must be a non-empty array of nonblank strings."
	case "name":
		return "Provide a nonblank rule name and a name for each indicator."
	case "value":
		return "An operand value must be a JSON number."
	case "field":
		return "field must include an endpoint and a dotted path."
	case "left", "right":
		return field + " must contain exactly one operand: price, value, field or a 1day indicator."
	case "all", "any":
		return field + " must be a non-empty array of conditions."
	default:
		return "Use name, symbols and a condition with left, op and right, or a non-empty all or any array."
	}
}
