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
)

func TestTracingPanicOwnership(t *testing.T) {
	t.Parallel()
	for _, project := range []bool{false, true} {
		// Arrange.
		var marker any = errors.New("synthetic-private-panic")
		exporter := &lifecycleExporter{}
		provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
		t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
		var projection routeryotel.AttributeProjection[routery.BasicKind, routery.BasicReason]
		if project {
			projection = func(routeryotel.TraceResult[routery.BasicKind, routery.BasicReason]) []attribute.KeyValue {
				panic(marker)
			}
		}
		handler := routeryotel.Tracing[int, routery.BasicKind, routery.BasicReason, int](
			provider.Tracer("host"),
			"",
			projection,
		)(
			func(routery.RouteCall[int]) (routery.BasicRouteResult[int], error) {
				if !project {
					panic(marker)
				}
				return routery.BasicHandled(1), nil
			},
		)
		// Act.
		var caught any
		func() {
			defer func() { caught = recover() }()
			_, _ = handler(routery.NewRouteCall(t.Context(), 0))
		}()
		spans := exporter.snapshot()
		// Assert.
		if caught != marker || len(spans) != 1 {
			t.Fatal("panic or span lost")
		}
		assertNoPrivateTelemetry(t, spans)
		if len(spans[0].Events()) != 0 || spans[0].Status().Code != codes.Error ||
			spans[0].Status().Description != "route failed" {
			t.Fatal("unexpected panic telemetry")
		}
	}
}

func TestReservedActionWithOneAttribute(t *testing.T) {
	t.Parallel()
	// Arrange.
	exporter := &lifecycleExporter{}
	limits := sdktrace.NewSpanLimits()
	limits.AttributeCountLimit = 1
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter), sdktrace.WithRawSpanLimits(limits))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	projection := func(routeryotel.TraceResult[routery.BasicKind, routery.BasicReason]) []attribute.KeyValue {
		return []attribute.KeyValue{
			attribute.String("host.operation", "op"),
			attribute.String("routery.action", "invalid"),
		}
	}
	handler := routeryotel.Tracing[int, routery.BasicKind, routery.BasicReason, int](
		provider.Tracer("host"),
		"",
		projection,
	)(
		routery.FromFunc(func(context.Context, int) (int, error) { return 1, nil }),
	)
	// Act.
	result, err := routery.InvokeRouteHandler(t.Context(), 0, handler)
	spans := exporter.snapshot()
	// Assert.
	if err != nil || len(spans) != 1 {
		t.Fatal(err)
	}
	attrs := spans[0].Attributes()
	if len(attrs) != 1 || attrs[0].Key != "routery.action" || attrs[0].Value.AsString() != string(result.Action) {
		t.Fatal(attrs)
	}
}

func TestProjectionPanicDiscardsUndeliveredOwner(t *testing.T) {
	t.Parallel()
	for _, traceOutside := range []bool{true, false} {
		for _, cleanupPanics := range []bool{true, false} {
			checkInterruptedOwner(t, traceOutside, cleanupPanics)
		}
	}
}

func checkInterruptedOwner(t *testing.T, traceOutside, cleanupPanics bool) {
	t.Helper()
	// Arrange.
	var marker any = errors.New("synthetic-private-first")
	exporter := &lifecycleExporter{}
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	calls, closes, hooks := 0, 0, 0
	leaf := routery.BasicRouteHandler[int, int](func(routery.RouteCall[int]) (routery.BasicRouteResult[int], error) {
		calls++
		first := calls == 1
		r := routery.BasicHandled(1)
		r.Lifetime = routery.NewLifetime(func() error {
			closes++
			if first && cleanupPanics {
				panic("synthetic-private-cleanup")
			}
			return nil
		})
		if first {
			r.Lifetime.OnClose(func() { panic("synthetic-private-hook") })
		}
		r.Lifetime.OnClose(func() { hooks++ })
		return r, nil
	})
	project := func(routeryotel.TraceResult[routery.BasicKind, routery.BasicReason]) []attribute.KeyValue {
		if calls == 1 {
			panic(marker)
		}
		return nil
	}
	tracing := routeryotel.Tracing[int, routery.BasicKind, routery.BasicReason, int](
		provider.Tracer("host"),
		"",
		project,
	)
	limit := routery.Bulkhead[int, routery.BasicKind, routery.BasicReason, int](1)
	handler := tracing(limit(leaf))
	if !traceOutside {
		handler = limit(tracing(leaf))
	}
	// Act.
	var caught any
	func() {
		defer func() { caught = recover() }()
		_, _ = routery.InvokeRouteHandler(t.Context(), 0, handler)
	}()
	if caught != marker || closes != 1 || hooks != 1 {
		t.Fatal("lost original panic or owner", closes)
	}
	next, err := routery.InvokeRouteHandler(t.Context(), 0, handler)
	// Assert.
	if err != nil || next.Lifetime == nil || calls != 2 || closes != 1 {
		t.Fatal(err, calls, closes)
	}
	if err = next.Lifetime.Close(); err != nil || closes != 2 || hooks != 2 {
		t.Fatal(err, closes)
	}
	assertNoPrivateTelemetry(t, exporter.snapshot())
}
