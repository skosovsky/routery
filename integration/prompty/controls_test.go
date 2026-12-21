package prompty_test

import (
	"context"
	"errors"
	"iter"
	"testing"
	"testing/synctest"
	"time"

	"github.com/skosovsky/prompty"

	"github.com/skosovsky/routery"
)

// These controls preserve the failure modes from the routing-flow audit.
func TestTimeoutWithoutLifetimeCancelsBeforeDispatch(t *testing.T) {
	// Arrange.
	m := new(model)
	leaf := func(call routery.RouteCall[request]) (routery.BasicRouteResult[*prompty.Stream], error) {
		return routery.BasicHandled(m.ExecuteStream(call.Context, call.Request, prompty.StreamNative)), nil
	}
	h := routery.Timeout[request, routery.BasicKind, routery.BasicReason, *prompty.Stream](time.Minute)(leaf)
	result, err := routery.InvokeRouteHandler(t.Context(), new(prompty.PromptExecution), h)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Payload.Close()

	// Act.
	for range result.Payload.Events() {
	}

	// Assert.
	status := result.Payload.Status()
	if m.starts.Load() != 0 || status.State != prompty.StreamCanceled ||
		!errors.Is(status.Err, context.Canceled) {
		t.Fatalf("starts=%d status=%+v", m.starts.Load(), status)
	}
}

func TestPromptyCloseAloneDoesNotHoldRouterBulkheadThroughUnwind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange.
		cleanup := make(chan struct{})
		m := new(model)
		m.source = func(ctx context.Context) iter.Seq2[*prompty.ResponseChunk, error] {
			return func(yield func(*prompty.ResponseChunk, error) bool) {
				<-ctx.Done()
				<-cleanup
				yield(nil, ctx.Err())
			}
		}
		leaf := func(call routery.RouteCall[request]) (routery.BasicRouteResult[*prompty.Stream], error) {
			raw := m.ExecuteStream(call.Context, call.Request, prompty.StreamNative)
			result := routery.BasicHandled(raw)
			result.Lifetime = routery.NewLifetime(raw.Close)
			return result, nil
		}
		h := routery.Bulkhead[request, routery.BasicKind, routery.BasicReason, *prompty.Stream](1)(leaf)
		first, err := routery.InvokeRouteHandler(t.Context(), new(prompty.PromptExecution), h)
		if err != nil {
			t.Fatal(err)
		}
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			for range first.Payload.Events() {
			}
		}()
		synctest.Wait()
		defer close(cleanup)

		// Act.
		if closeErr := first.Lifetime.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		second, err := routery.InvokeRouteHandler(t.Context(), new(prompty.PromptExecution), h)

		// Assert.
		if err != nil || m.opens.Load() != 2 || m.starts.Load() != 1 {
			t.Fatalf("expected premature admission: %v", err)
		}
		defer second.Lifetime.Close()
		select {
		case <-returned:
			t.Fatal("iterator unexpectedly returned before cleanup")
		default:
		}
	})
}
