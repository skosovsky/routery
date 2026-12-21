package routeryhttp

import (
	"context"
	"errors"
	"io"
	"net"
	stdhttp "net/http"
	"net/url"
	"reflect"

	"github.com/skosovsky/routery"
)

// ReplaySafety is caller-owned evidence, independent of request body replayability.
type ReplaySafety uint8

const (
	UnsafeReplay ReplaySafety = iota
	ProvenNotExecuted
	VerifiedDeduplication
)

// RetryPolicy allows the host to prove replay safety for the entire original
// operation, including when a nested request produced the status error.
// Neither a replayable body nor an idempotency header proves safety.
func RetryPolicy(
	evidence func(context.Context, *stdhttp.Request, error) ReplaySafety,
) routery.RetryPredicate[*stdhttp.Request] {
	return func(ctx context.Context, request *stdhttp.Request, err error) bool {
		eligible, automatic := replayPermission(ctx, request, err)
		if !eligible || automatic || evidence == nil {
			return automatic
		}
		proof := evidence(ctx, request, err)
		return ctx.Err() == nil && (proof == ProvenNotExecuted || proof == VerifiedDeduplication)
	}
}

// IsRetryableStatus reports whether code is retryable by the default policy.
func IsRetryableStatus(code int) bool {
	switch code {
	case stdhttp.StatusTooManyRequests,
		stdhttp.StatusBadGateway,
		stdhttp.StatusServiceUnavailable,
		stdhttp.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// DefaultRetryPolicy only permits idempotent methods on a replayable original
// template. A status must refer to that exact template. RetryIf owns discard.
func DefaultRetryPolicy(ctx context.Context, req *stdhttp.Request, err error) bool {
	_, automatic := replayPermission(ctx, req, err)
	return automatic
}

// replayPermission separates hard vetoes from operations requiring host proof.
func replayPermission(ctx context.Context, req *stdhttp.Request, err error) (bool, bool) {
	cause := singleCause(err)
	if ctx.Err() != nil || cause == nil || !isReplayableRequest(req) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false, false
	}
	//nolint:errorlint // Only the terminal error identifies the status template.
	if status, ok := cause.(*StatusError); ok {
		if !IsRetryableStatus(status.Code) ||
			!isReplayableRequest(status.Request) ||
			(status.Response != nil && status.Response.StatusCode != status.Code) {
			return false, false
		}
		return true, status.Request == req && isIdempotentMethod(req.Method)
	}
	if !isRetryableTransportError(err) {
		return false, false
	}
	return true, isIdempotentMethod(req.Method)
}

// singleCause validates the shape before [errors.Is] or [errors.As] can call a
// method on a typed nil. Cleanup can leave a join with just one non-nil cause.
func singleCause(err error) error {
	for err != nil {
		value := reflect.ValueOf(err)
		if (value.Kind() == reflect.Pointer && value.IsNil()) || projectsRetryCause(err) {
			return nil
		}
		//nolint:errorlint // Inspect one level at a time to reject ambiguous branches.
		switch wrapper := err.(type) {
		case interface{ Unwrap() []error }:
			children := wrapper.Unwrap()
			if len(children) != 1 {
				return nil
			}
			err = children[0]
		case interface{ Unwrap() error }:
			next := wrapper.Unwrap()
			if next == nil {
				return err
			}
			err = next
		default:
			return err
		}
	}
	return nil
}

// A custom As can invent a status, replace a network failure or project nil.
// Only concrete causes may supply these classifications.
func projectsRetryCause(err error) bool {
	projector, ok := err.(interface{ As(any) bool })
	if !ok {
		return false
	}
	var status *StatusError
	var requestError *url.Error
	var network net.Error
	return projector.As(&status) || projector.As(&requestError) || projector.As(&network)
}

func isRetryableTransportError(err error) bool {
	if err == nil {
		return false
	}
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return urlErr != nil && isRetryableTransportError(urlErr.Err)
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

func isIdempotentMethod(method string) bool {
	switch method {
	case "", stdhttp.MethodGet, stdhttp.MethodHead, stdhttp.MethodOptions, stdhttp.MethodPut:
		return true
	default:
		return false
	}
}

func isReplayableRequest(request *stdhttp.Request) bool {
	if request == nil {
		return false
	}
	if request.Body == nil || request.Body == stdhttp.NoBody {
		return true
	}

	return request.GetBody != nil
}
