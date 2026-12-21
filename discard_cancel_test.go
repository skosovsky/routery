package routery

import (
	"context"
	"errors"
	"testing"
	"time"
)

type orderID int64
type pay struct{ ID orderID }
type receipt struct{ ID orderID }
type lane string
type reason uint8

func TestClosedResult(t *testing.T) {
	// Arrange
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls, closed := 0, 0
	trace := ""
	boom := errors.New("unavailable")
	base := func(c RouteCall[pay]) (RouteResult[lane, reason, receipt], error) {
		calls++
		out := Handled(lane("first"), reason(1), receipt{c.Request.ID})
		out.Lifetime = NewLifetime(func() error { closed++; cancel(); return nil })
		return out, boom
	}
	observe := func(k string) RouteMiddleware[pay, lane, reason, receipt] {
		return func(next RouteHandler[pay, lane, reason, receipt]) RouteHandler[pay, lane, reason, receipt] {
			return func(c RouteCall[pay]) (RouteResult[lane, reason, receipt], error) {
				trace += k
				defer func() { trace += "/" + k }()
				return next(c)
			}
		}
	}
	retry := RetryIf[pay, lane, reason, receipt](2, 0, func(context.Context, pay, error) bool { return true })
	// Act
	out, err := InvokeRouteHandler(ctx, pay{101}, ApplyRoute(base, observe("A"), retry, observe("B")))
	// Assert
	if calls != 1 || closed != 1 || trace != "AB/B/A" || !errors.Is(err, context.Canceled) || !errors.Is(err, boom) ||
		out.Action != ActionAbort {
		t.Fatal(calls, closed, trace, err, out)
	}
	if out.HasPayload || out.Payload != (receipt{}) || out.Lifetime != nil {
		t.Errorf("closed result remains: payload=%v life=%v", out.Payload, out.Lifetime != nil)
	}
}

// Only the retry goroutine uses this context. Done marks entry into select.
// In the timer case cancel at the first Err observation after select.
type retryBarrier struct {
	context.Context

	cancel    context.CancelFunc
	waiting   bool
	interrupt bool
}

func (b *retryBarrier) Done() <-chan struct{} {
	b.waiting = true
	if b.interrupt {
		b.cancel()
	}
	return b.Context.Done()
}

func (b *retryBarrier) Err() error {
	if b.waiting && !b.interrupt {
		b.cancel()
	}
	return b.Context.Err()
}

func TestRetryWaitCancellation(t *testing.T) {
	for _, interrupt := range []bool{true, false} {
		// Arrange.
		parent, cancel := context.WithCancel(t.Context())
		defer cancel()
		ctx := &retryBarrier{Context: parent, cancel: cancel, interrupt: interrupt}
		calls, closes := 0, 0
		provider := errors.New("provider")
		base := func(RouteCall[int]) (BasicRouteResult[string], error) {
			calls++
			result := BasicHandled("partial")
			result.Lifetime = NewLifetime(func() error { closes++; return nil })
			return result, provider
		}
		wait := time.Nanosecond
		if interrupt {
			wait = time.Hour
		}
		handler := RetryIf[int, BasicKind, BasicReason, string](
			2,
			wait,
			func(context.Context, int, error) bool { return true },
		)(
			base,
		)
		// Act.
		result, err := InvokeRouteHandler(ctx, 0, handler)
		// Assert.
		if !ctx.waiting || calls != 1 || closes != 1 || result.Action != ActionAbort || result.HasPayload ||
			result.Payload != "" ||
			result.Lifetime != nil ||
			!errors.Is(err, provider) ||
			!errors.Is(err, context.Canceled) {
			t.Errorf("interrupt=%v calls=%d closes=%d result=%+v err=%v", interrupt, calls, closes, result, err)
		}
	}
}

func TestDiscardedNextKeepsReason(t *testing.T) {
	for _, useTable := range []bool{true, false} {
		// Arrange.
		closes := 0
		var next BasicRouteHandler[int, string] = func(c RouteCall[int]) (BasicRouteResult[string], error) {
			result := BasicNext[string]("continue")
			result.Payload, result.HasPayload = "discard", true
			result.Lifetime = NewLifetime(func() error { closes++; return nil })
			return result, c.Context.Err()
		}
		table, buildErr := NewBasicRouteTable[int, string]().Route("leaf", 1, nil, next).Build()
		if buildErr != nil {
			t.Fatal(buildErr)
		}
		run := table.Dispatch
		if !useTable {
			run = func(ctx context.Context, req int) (BasicRouteResult[string], error) {
				return InvokeRouteHandler(ctx, req, Chain(next))
			}
		}
		// Act.
		result, err := run(t.Context(), 0)
		// Assert.
		if err != nil || closes != 1 || result.Action != ActionNext || result.Reason != "continue" ||
			result.HasPayload ||
			result.Payload != "" ||
			result.Lifetime != nil {
			t.Errorf("table=%v closes=%d result=%+v err=%v", useTable, closes, result, err)
		}
	}
}

func TestRetryConfigurationBeforeCall(t *testing.T) {
	allow := func(context.Context, int, error) bool { return true }
	for _, tc := range []struct {
		attempts  int
		wait      time.Duration
		predicate RetryPredicate[int]
		want      int
	}{
		{0, 0, allow, 1}, {-1, 0, allow, 0}, {1, -1, allow, 0}, {1, 0, nil, 0},
	} {
		// Arrange.
		calls := 0
		provider := errors.New("provider")
		base := func(RouteCall[int]) (BasicRouteResult[int], error) { calls++; return BasicHandled(7), provider }
		handler := RetryIf[int, BasicKind, BasicReason, int](tc.attempts, tc.wait, tc.predicate)(base)
		// Act.
		result, err := InvokeRouteHandler(t.Context(), 0, handler)
		// Assert.
		if calls != tc.want || tc.want == 0 && !errors.Is(err, ErrInvalidConfig) ||
			tc.want == 1 && (!errors.Is(err, provider) || result.Payload != 7) {
			t.Fatal(calls, result, err)
		}
	}
}
