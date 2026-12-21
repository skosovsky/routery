package routery

import (
	"errors"

	"github.com/skosovsky/routery/internal/ownership"
)

// discardResult closes a result only after the final decision to discard it.
// On cleanup failure the caller receives the canonical partial result and owner.
func discardResult[Req any, Kind comparable, Reason comparable, Payload any](
	request Req, result RouteResult[Kind, Reason, Payload], cause error,
) (RouteResult[Kind, Reason, Payload], error, error) {
	var diagnostic *ownership.DiscardedError[Payload]
	if result.Lifetime != nil {
		var retained bool
		diagnostic, retained = ownership.Capture(request, result.Payload, cause, result.Lifetime)
		if retained {
			result.Action = ActionAbort
			return result, nil, cause
		}
	} else if cause != nil {
		// A nested adapter can finish cleanup before returning its error.
		// Observe only completed resources. No live payload transfers here.
		_, _ = ownership.Capture(request, result.Payload, cause, nil)
	}
	if err := diagnostic.Finish(result.Lifetime.Close()); err != nil {
		result.Action = ActionAbort
		if diagnostic != nil {
			return result, nil, diagnostic.Failed(result.Lifetime, err)
		}
		return result, nil, errors.Join(cause, err)
	}
	if diagnostic != nil && cause != nil {
		cause = diagnostic
	}
	// Preserve routing facts on fallthrough, never the discarded resource.
	var zero Payload
	result.Payload, result.HasPayload, result.Lifetime = zero, false, nil
	return result, cause, nil
}
