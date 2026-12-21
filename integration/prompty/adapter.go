// Package prompty binds a prompty.Invoker to Routery without interpreting provider outcomes.
package prompty

import (
	"context"
	"errors"
	"iter"
	"sync/atomic"

	"github.com/skosovsky/prompty"

	"github.com/skosovsky/routery"
)

// ErrMissingResult means an invoker returned no response or no stream.
var ErrMissingResult = errors.New("routery/prompty: missing result")

// ExecuteError retains a partial provider response alongside the invocation failure.
type ExecuteError struct {
	Response *prompty.Response
	Err      error
}

func (e *ExecuteError) Error() string { return e.Err.Error() }
func (e *ExecuteError) Unwrap() error { return e.Err }

// Execute forwards the execution unchanged. Check Outcome before releasing any content.
func Execute(invoker prompty.Invoker) routery.BasicRouteHandler[*prompty.PromptExecution, *prompty.Response] {
	return func(call routery.RouteCall[*prompty.PromptExecution]) (routery.BasicRouteResult[*prompty.Response], error) {
		reply, err := invoker.Execute(call.Context, call.Request)
		if err == nil && reply == nil {
			err = ErrMissingResult
		}
		if err != nil {
			return routery.AbortResult[routery.BasicKind, routery.BasicReason, *prompty.Response](), &ExecuteError{
				Response: reply,
				Err:      err,
			}
		}
		return routery.BasicHandled(reply), nil
	}
}

// ExecuteStream prepares a lazy, single-use stream. Always defer result.Lifetime.Close
// even when the caller may decide against reading. Read failures live in Status.
func ExecuteStream(
	invoker prompty.Invoker,
	mode prompty.StreamMode,
) routery.BasicRouteHandler[*prompty.PromptExecution, *Stream] {
	return func(call routery.RouteCall[*prompty.PromptExecution]) (routery.BasicRouteResult[*Stream], error) {
		ctx, cancel := context.WithCancel(call.Context)
		var transferred bool
		defer func() {
			if !transferred {
				cancel()
			}
		}()
		raw := invoker.ExecuteStream(ctx, call.Request, mode)
		if raw == nil {
			return routery.AbortResult[routery.BasicKind, routery.BasicReason, *Stream](), ErrMissingResult
		}
		owner := &owner{
			raw:      raw,
			cancel:   cancel,
			done:     make(chan struct{}),
			claimed:  atomic.Bool{},
			stopping: atomic.Bool{},
			life:     nil,
			err:      nil,
		}
		owner.life = routery.NewLifetime(owner.shutdown)
		result := routery.BasicHandled(&Stream{owner: owner})
		result.Lifetime = owner.life
		transferred = true
		return result, nil
	}
}

// Stream shares one owner across copies. Use Events or Consume exactly once.
type Stream struct{ owner *owner }

type owner struct {
	raw      *prompty.Stream
	cancel   context.CancelFunc
	done     chan struct{}
	claimed  atomic.Bool
	stopping atomic.Bool
	life     *routery.Lifetime
	err      error
}

// Status returns the provider snapshot, including identity, usage, outcome and stop reason.
func (s *Stream) Status() prompty.StreamStatus { return s.owner.raw.Status() }

// Cancel requests cancellation without waiting. Safe inside callbacks.
func (s *Stream) Cancel() {
	s.owner.stopping.Store(true)
	s.owner.cancel()
}

// Close waits for active consumption, including source cleanup. Call only outside
// callbacks. A source ignoring cancellation can delay Close indefinitely.
func (s *Stream) Close() error { return s.owner.life.Close() }

func (o *owner) shutdown() error {
	o.stopping.Store(true)
	o.cancel()
	if o.claimed.CompareAndSwap(false, true) {
		return o.raw.Close()
	}
	<-o.done
	return o.err
}

// Signal before joining Close: another goroutine may own Lifetime.Close and wait on done.
func (o *owner) finish(handedOff bool) {
	defer func() { close(o.done); _ = o.life.Close() }()
	if !handedOff {
		o.err = o.raw.Close()
	}
}

// Events claims the stream on iteration and releases its lifetime on return or break.
func (s *Stream) Events() iter.Seq2[*prompty.ResponseChunk, error] {
	return func(yield func(*prompty.ResponseChunk, error) bool) {
		o := s.owner
		if !o.claimed.CompareAndSwap(false, true) {
			yield(nil, prompty.ErrStreamConsumed)
			return
		}
		defer o.finish(false)
		o.raw.Events()(yield)
	}
}

// Open transfers the prepared stream once. Call it synchronously during Consume.
// It expires on callback return.
type Open func() (*prompty.Stream, error)

// Consume runs fn synchronously. After successful open the consumer owns Events
// and Close, even on failure. Never retain the stream or launch background reads.
// If fn returns without opening, the adapter closes the unstarted stream. Both
// paths release the lifetime only after fn returns, including its deferred work.
func (s *Stream) Consume(fn func(Open) error) (err error) {
	o := s.owner
	if !o.claimed.CompareAndSwap(false, true) {
		return prompty.ErrStreamConsumed
	}
	var unavailable atomic.Bool
	defer func() {
		o.finish(unavailable.Swap(true))
		if o.err != nil {
			err = errors.Join(err, o.err)
		}
	}()
	return fn(func() (*prompty.Stream, error) {
		if o.stopping.Load() || unavailable.Swap(true) {
			return nil, prompty.ErrStreamConsumed
		}
		return o.raw, nil
	})
}
