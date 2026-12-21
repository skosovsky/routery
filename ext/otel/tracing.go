package routeryotel

import (
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/skosovsky/routery"
)

const (
	defaultSpanName = "routery.handle"
	actionAttribute = "routery.action"
)

// TraceResult borrows canonical metadata for an explicit host-owned projection.
// It deliberately excludes the request, payload and resource ownership.
type TraceResult[Kind comparable, Reason comparable] struct {
	Action routery.RouteAction
	Kind   Kind
	Reason Reason
	Match  routery.RouteMatch
	Err    error
}

// AttributeProjection returns host-allowlisted, bounded attributes. It must not
// publish secrets or arbitrary caller values. routery.action is reserved.
type AttributeProjection[Kind comparable, Reason comparable] func(TraceResult[Kind, Reason]) []attribute.KeyValue

// Tracing records one span around each call, not the returned resource lifetime.
// A nil projection publishes only canonical action and bounded error status.
// A panic after the handler returns discards any undelivered Lifetime.
// An empty spanName uses a fixed name; explicit names must be safe host labels.
func Tracing[Req any, Kind comparable, Reason comparable, Payload any](
	tracer trace.Tracer,
	spanName string,
	projection AttributeProjection[Kind, Reason],
) routery.RouteMiddleware[Req, Kind, Reason, Payload] {
	if spanName == "" {
		spanName = defaultSpanName
	}
	if tracer == nil {
		return func(routery.RouteHandler[Req, Kind, Reason, Payload]) routery.RouteHandler[Req, Kind, Reason, Payload] {
			return func(routery.RouteCall[Req]) (routery.RouteResult[Kind, Reason, Payload], error) {
				return routery.AbortResult[Kind, Reason, Payload](),
					fmt.Errorf("%w: nil tracer", routery.ErrInvalidConfig)
			}
		}
	}

	return func(next routery.RouteHandler[Req, Kind, Reason, Payload]) routery.RouteHandler[Req, Kind, Reason, Payload] {
		if next == nil {
			return func(routery.RouteCall[Req]) (routery.RouteResult[Kind, Reason, Payload], error) {
				return routery.AbortResult[Kind, Reason, Payload](),
					fmt.Errorf("%w: tracing middleware requires non-nil next route handler", routery.ErrInvalidConfig)
			}
		}

		return func(call routery.RouteCall[Req]) (routery.RouteResult[Kind, Reason, Payload], error) {
			ctx, span := tracer.Start(call.Context, spanName)
			// Ownership transfers to the caller only after the span has ended.
			var pending *routery.Lifetime
			defer func() {
				if pending != nil {
					discardInterrupted(pending)
				}
			}()
			// A directly deferred SDK End can record the panic value as an exception.
			returned := false
			defer func() {
				if !returned {
					endInterrupted(span)
					return
				}
				span.End()
				pending = nil
			}()

			result, err := next(call.WithContext(ctx))
			pending = result.Lifetime
			result, err = routery.ValidateRouteResult(result, err)
			if result.Match.RouteID == "" && len(result.Match.Path) == 0 {
				result = result.WithMatch(call.Match)
			}
			if err != nil {
				span.SetStatus(codes.Error, "route failed")
			}

			span.SetAttributes(attribute.String(actionAttribute, string(result.Action)))
			setProjectedAttributes(span, projection, TraceResult[Kind, Reason]{
				Action: result.Action, Kind: result.Kind, Reason: result.Reason,
				Match: result.Match, Err: err,
			})
			returned = true
			return result, err
		}
	}
}

func setProjectedAttributes[Kind comparable, Reason comparable](
	span trace.Span,
	projection AttributeProjection[Kind, Reason],
	result TraceResult[Kind, Reason],
) {
	if projection == nil {
		return
	}
	for _, attr := range projection(result) {
		if attr.Key != actionAttribute {
			span.SetAttributes(attr)
		}
	}
}

// These helpers run only during unwinding. A second panic must not replace the first.
func discardInterrupted(life *routery.Lifetime) {
	defer func() { _ = recover() }()
	_ = life.Close()
}

func endInterrupted(span trace.Span) {
	defer func() { _ = recover() }()
	defer func() { span.End() }()
	span.SetStatus(codes.Error, "route failed")
}
