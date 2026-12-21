package routery

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"sync/atomic"
	"time"
)

// Fallback executes primary first and uses secondary when primary returns an error.
func Fallback[Req any, Kind comparable, Reason comparable, Payload any](
	primary RouteHandler[Req, Kind, Reason, Payload],
	secondary RouteHandler[Req, Kind, Reason, Payload],
) RouteHandler[Req, Kind, Reason, Payload] {
	if primary == nil || secondary == nil {
		return invalidRouteHandler[Req, Kind, Reason, Payload](
			configError("fallback requires non-nil primary and secondary route handlers"),
		)
	}

	return func(call RouteCall[Req]) (RouteResult[Kind, Reason, Payload], error) {
		if err := call.Context.Err(); err != nil {
			return AbortResult[Kind, Reason, Payload](), err
		}
		result, err := primary(call)
		if err == nil {
			return result, nil
		}

		if cancelErr := call.Context.Err(); cancelErr != nil {
			result.Action = ActionAbort
			return result, errors.Join(err, cancelErr)
		}
		closed, diagnostic, closeErr := discardResult(call.Request, result, err)
		if closeErr != nil {
			return closed, closeErr
		}
		if cancelErr := call.Context.Err(); cancelErr != nil {
			return AbortResult[Kind, Reason, Payload](), errors.Join(diagnostic, cancelErr)
		}
		return secondary(call)
	}
}

// RetryIf retries execution when predicate returns true for a system error.
// attempts counts total handler calls; zero defaults to one. Negative attempts/backoff
// return an ErrInvalidConfig handler. The predicate is not called after the last attempt.
// Cancellation after successful discard returns an empty abort with both errors.
// Predicates must not mutate resource lifetime. Cleanup failure stops repetition.
func RetryIf[Req any, Kind comparable, Reason comparable, Payload any](
	attempts int,
	backoff time.Duration,
	predicate RetryPredicate[Req],
) RouteMiddleware[Req, Kind, Reason, Payload] {
	if attempts < 0 || backoff < 0 {
		return func(RouteHandler[Req, Kind, Reason, Payload]) RouteHandler[Req, Kind, Reason, Payload] {
			return invalidRouteHandler[Req, Kind, Reason, Payload](
				configError("retry attempts and backoff must be non-negative"),
			)
		}
	}
	normalizedAttempts := max(attempts, 1)
	normalizedBackoff := backoff
	if predicate == nil {
		return func(RouteHandler[Req, Kind, Reason, Payload]) RouteHandler[Req, Kind, Reason, Payload] {
			return invalidRouteHandler[Req, Kind, Reason, Payload](configError("retry predicate is nil"))
		}
	}

	return func(next RouteHandler[Req, Kind, Reason, Payload]) RouteHandler[Req, Kind, Reason, Payload] {
		if next == nil {
			return invalidRouteHandler[Req, Kind, Reason, Payload](
				configError("retry middleware requires non-nil next route handler"),
			)
		}

		return func(call RouteCall[Req]) (RouteResult[Kind, Reason, Payload], error) {
			return executeWithRetry(call, next, normalizedAttempts, normalizedBackoff, predicate)
		}
	}
}

// RoundRobin distributes requests among route handlers sequentially.
func RoundRobin[Req any, Kind comparable, Reason comparable, Payload any](
	handlers ...RouteHandler[Req, Kind, Reason, Payload],
) RouteHandler[Req, Kind, Reason, Payload] {
	validated, err := validateRouteHandlers(handlers, "round robin")
	if err != nil {
		return invalidRouteHandler[Req, Kind, Reason, Payload](err)
	}

	handler := &roundRobinHandler[Req, Kind, Reason, Payload]{
		handlers: validated,
		next:     atomic.Uint64{},
	}

	return handler.route
}

func (handler *roundRobinHandler[Req, Kind, Reason, Payload]) route(
	call RouteCall[Req],
) (RouteResult[Kind, Reason, Payload], error) {
	handlerCount := uint64(len(handler.handlers))
	index := (handler.next.Add(1) - 1) % handlerCount
	return handler.handlers[index](call)
}

// Timeout limits execution time for the wrapped route handler.
// Zero disables the timeout; negative values return an ErrInvalidConfig handler.
func Timeout[Req any, Kind comparable, Reason comparable, Payload any](
	timeout time.Duration,
) RouteMiddleware[Req, Kind, Reason, Payload] {
	if timeout < 0 {
		return func(RouteHandler[Req, Kind, Reason, Payload]) RouteHandler[Req, Kind, Reason, Payload] {
			return invalidRouteHandler[Req, Kind, Reason, Payload](configError("timeout must be non-negative"))
		}
	}
	if timeout == 0 {
		return func(next RouteHandler[Req, Kind, Reason, Payload]) RouteHandler[Req, Kind, Reason, Payload] {
			if next == nil {
				return invalidRouteHandler[Req, Kind, Reason, Payload](
					configError("timeout middleware requires non-nil next route handler"),
				)
			}
			return next
		}
	}

	return func(next RouteHandler[Req, Kind, Reason, Payload]) RouteHandler[Req, Kind, Reason, Payload] {
		if next == nil {
			return invalidRouteHandler[Req, Kind, Reason, Payload](
				configError("timeout middleware requires non-nil next route handler"),
			)
		}

		return func(call RouteCall[Req]) (RouteResult[Kind, Reason, Payload], error) {
			timedCtx, cancel := context.WithTimeout(call.Context, timeout)
			defer func() {
				if recovered := recover(); recovered != nil {
					cancel()
					panic(recovered)
				}
			}()
			result, err := next(call.withContext(timedCtx))
			if result.Lifetime == nil {
				cancel()
			} else {
				result.Lifetime.OnClose(cancel)
			}
			return result, err
		}
	}
}

type roundRobinHandler[Req any, Kind comparable, Reason comparable, Payload any] struct {
	handlers []RouteHandler[Req, Kind, Reason, Payload]
	next     atomic.Uint64
}

func executeWithRetry[Req any, Kind comparable, Reason comparable, Payload any](
	call RouteCall[Req],
	next RouteHandler[Req, Kind, Reason, Payload],
	attempts int,
	backoff time.Duration,
	predicate RetryPredicate[Req],
) (RouteResult[Kind, Reason, Payload], error) {
	wait := backoff
	var lastErr error

	for attemptIndex := range attempts {
		if err := call.Context.Err(); err != nil {
			if lastErr != nil {
				err = errors.Join(lastErr, err)
			}
			return AbortResult[Kind, Reason, Payload](), err
		}
		result, err := next(call)
		if err == nil {
			return result, nil
		}

		lastErr = err
		if cancelErr := call.Context.Err(); cancelErr != nil {
			return result, errors.Join(cancelErr, lastErr)
		}
		isFinalAttempt := attemptIndex == attempts-1
		permitted := !isFinalAttempt && predicate(call.Context, call.Request, lastErr)
		if cancelErr := call.Context.Err(); cancelErr != nil {
			return result, errors.Join(cancelErr, lastErr)
		}
		if !permitted {
			return result, lastErr
		}

		closed, diagnostic, closeErr := discardResult(call.Request, result, lastErr)
		if closeErr != nil {
			return closed, closeErr
		}
		lastErr = diagnostic
		if err := sleepWithContext(call.Context, wait); err != nil {
			return AbortResult[Kind, Reason, Payload](), errors.Join(lastErr, err)
		}
		wait = growBackoff(wait)
	}

	return AbortResult[Kind, Reason, Payload](), lastErr
}

func growBackoff(current time.Duration) time.Duration {
	doubled := safeDoubleBackoff(current)
	if doubled <= 0 {
		return doubled
	}

	capHalf := doubled / 2
	if capHalf <= 0 {
		return doubled
	}

	jitter := rand.Int64N(int64(capHalf)) //nolint:gosec // G404: backoff jitter; crypto/rand is unnecessary.
	return capHalf + time.Duration(jitter)
}

func safeDoubleBackoff(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	maxHalf := time.Duration(math.MaxInt64 / 2)
	if d > maxHalf {
		return time.Duration(math.MaxInt64)
	}
	doubled := d * 2
	if doubled < d {
		return time.Duration(math.MaxInt64)
	}
	return doubled
}

func sleepWithContext(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil || delay <= 0 {
		return err
	}

	timer := time.NewTimer(delay)
	defer func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
