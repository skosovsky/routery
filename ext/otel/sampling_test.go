package routeryotel_test

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/skosovsky/routery"
	routeryotel "github.com/skosovsky/routery/ext/otel"
	"github.com/skosovsky/routery/policy/attempt"
)

func TestLifecycleSampling(t *testing.T) {
	t.Parallel()
	for _, sample := range []bool{true, false} {
		// Arrange.
		sampler := sdktrace.NeverSample()
		want := 0
		if sample {
			sampler = sdktrace.AlwaysSample()
			want = 2
		}
		ids := correlation{
			operation: "safe-op",
			attempt:   "safe-attempt",
			selection: "unapproved",
			allowed:   map[string]bool{"safe-op": true, "safe-attempt": true},
		}
		// Act.
		got, err := observeSampledLifecycle(ids, nil, sampler)
		// Assert.
		identity := attempt.Identity{Operation: ids.operation, Attempt: ids.attempt}
		if err != nil || len(got.spans) != want || len(got.journal) != 1 || got.journal[0] != identity {
			t.Fatalf("sample=%t spans=%d attempts=%d error=%v", sample, len(got.spans), len(got.journal), err)
		}
		if got.closes != 1 || !got.permitHeld || !got.ownerOpen {
			t.Fatal("lost resource ownership")
		}
		if got.settlements != 2 || got.firstOutcome != attempt.Unknown || !got.completed || got.charges != 1 {
			t.Fatal("incorrect settlement")
		}
		for _, span := range got.spans {
			attrs := attribute.NewSet(span.Attributes()...)
			if !attrs.HasValue("host.operation") || !attrs.HasValue("host.attempt") ||
				attrs.HasValue("host.selection") {
				t.Fatal(attrs)
			}
		}
	}
}

func TestCanceledInvocationStatus(t *testing.T) {
	t.Parallel()
	// Arrange.
	exporter := &lifecycleExporter{}
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	handler := routeryotel.Tracing[string, routery.BasicKind, routery.BasicReason, string](
		provider.Tracer("host"),
		"invocation",
		nil,
	)(
		func(call routery.RouteCall[string]) (routery.BasicRouteResult[string], error) {
			cancel()
			return routery.BasicHandled(
					"synthetic-private-result",
				), errors.Join(
					call.Context.Err(),
					errors.New("synthetic-private-error"),
				)
		},
	)
	// Act.
	_, err := routery.InvokeRouteHandler(ctx, "synthetic-private-request", handler)
	spans := exporter.snapshot()
	// Assert.
	if !errors.Is(err, context.Canceled) || len(spans) != 1 || spans[0].Status().Code != codes.Error ||
		spans[0].Status().Description != "route failed" {
		t.Fatal(err, spans)
	}
	assertNoPrivateTelemetry(t, spans)
}
