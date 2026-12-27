package prompty_test

import (
	"context"
	"errors"
	"iter"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/skosovsky/prompty"

	"github.com/skosovsky/routery"
	adapter "github.com/skosovsky/routery/integration/prompty"
)

type request = *prompty.PromptExecution
type model struct {
	prompty.Invoker

	source func(context.Context) iter.Seq2[*prompty.ResponseChunk, error]
	opens  atomic.Int32
	starts atomic.Int32
}

func (m *model) ExecuteStream(ctx context.Context, _ request, mode prompty.StreamMode) *prompty.Stream {
	m.opens.Add(1)
	return prompty.NewStream(ctx, mode, func(ctx context.Context) iter.Seq2[*prompty.ResponseChunk, error] {
		m.starts.Add(1)
		if m.source != nil {
			return m.source(ctx)
		}
		return func(yield func(*prompty.ResponseChunk, error) bool) {
			yield(&prompty.ResponseChunk{Kind: prompty.StreamFinish, Outcome: prompty.OutcomeCompleted}, nil)
		}
	})
}

func open(t *testing.T, m *model) *adapter.Stream {
	t.Helper()
	h := routery.Timeout[request, routery.BasicKind, routery.BasicReason, *adapter.Stream](
		time.Minute,
	)(
		adapter.ExecuteStream(m, prompty.StreamNative),
	)
	r, err := routery.InvokeRouteHandler(t.Context(), new(prompty.PromptExecution), h)
	if err != nil || r.Lifetime == nil {
		t.Fatalf("open: %v", err)
	}
	return r.Payload
}

func drain(s *adapter.Stream) error {
	for _, err := range s.Events() {
		if err != nil {
			return err
		}
	}
	return nil
}

func TestLazyTimeout(t *testing.T) {
	// Arrange.
	m := new(model)
	s := open(t, m)
	if m.starts.Load() != 0 {
		t.Fatal("eager start")
	}
	// Act.
	err := drain(s)
	// Assert.
	if err != nil || m.starts.Load() != 1 || s.Status().State != prompty.StreamCompleted {
		t.Fatalf("%v %+v", err, s.Status())
	}
	if !errors.Is(drain(s), prompty.ErrStreamConsumed) {
		t.Fatal("second read")
	}
}

func TestConcurrentClose(t *testing.T) {
	for range 100 {
		// Arrange.
		m := new(model)
		s := open(t, m)
		var wg sync.WaitGroup
		// Act.
		wg.Go(func() { _ = drain(s) })
		for range 2 {
			wg.Go(func() {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		// Assert.
		if m.starts.Load() > 1 || !errors.Is(drain(s), prompty.ErrStreamConsumed) {
			t.Fatal("duplicate")
		}
	}
}

func TestCloseBeforeStart(t *testing.T) {
	// Arrange.
	m := new(model)
	s := open(t, m)
	seq := s.Events()
	// Act.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	var got error
	for _, err := range seq {
		got = err
	}
	// Assert.
	if !errors.Is(got, prompty.ErrStreamConsumed) || s.Status().State != prompty.StreamCanceled ||
		m.starts.Load() != 0 {
		t.Fatalf("status=%+v err=%v", s.Status(), got)
	}
}

func TestBulkheadHoldsThroughCleanup(t *testing.T) {
	for _, handoff := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			// Arrange.
			release := make(chan struct{})
			m := new(model)
			m.source = func(ctx context.Context) iter.Seq2[*prompty.ResponseChunk, error] {
				return func(yield func(*prompty.ResponseChunk, error) bool) {
					<-ctx.Done()
					<-release
					yield(nil, ctx.Err())
				}
			}
			h := routery.Bulkhead[request, routery.BasicKind, routery.BasicReason, *adapter.Stream](
				1,
			)(
				adapter.ExecuteStream(m, prompty.StreamNative),
			)
			first, err := routery.InvokeRouteHandler(t.Context(), new(prompty.PromptExecution), h)
			if err != nil {
				t.Fatal(err)
			}
			var released atomic.Int32
			first.Lifetime.OnClose(func() { released.Add(1) })
			go readStream(first.Payload, handoff)
			synctest.Wait()
			// Act.
			go func() { _ = first.Lifetime.Close() }()
			synctest.Wait()
			_, busy := routery.InvokeRouteHandler(t.Context(), new(prompty.PromptExecution), h)
			// Assert.
			if !errors.Is(busy, routery.ErrBulkheadFull) || m.opens.Load() != 1 || m.starts.Load() != 1 ||
				released.Load() != 0 {
				t.Errorf("early release: %v", busy)
			}
			close(release)
			synctest.Wait()
			second, err := routery.InvokeRouteHandler(t.Context(), new(prompty.PromptExecution), h)
			if err != nil || m.opens.Load() != 2 || released.Load() != 1 {
				t.Fatalf("second: %v", err)
			}
			_ = second.Lifetime.Close()
		})
	}
}

func TestRouterRetryDoesNotReplayLazyStreamFailure(t *testing.T) {
	// Arrange.
	failure := errors.New("source failed")
	m := new(model)
	m.source = func(context.Context) iter.Seq2[*prompty.ResponseChunk, error] {
		return func(yield func(*prompty.ResponseChunk, error) bool) { yield(nil, failure) }
	}
	var predicates atomic.Int32
	h := routery.RetryIf[request, routery.BasicKind, routery.BasicReason, *adapter.Stream](
		3,
		0,
		func(context.Context, request, error) bool { predicates.Add(1); return true },
	)(
		adapter.ExecuteStream(m, prompty.StreamNative),
	)
	// Act.
	r, err := routery.InvokeRouteHandler(t.Context(), new(prompty.PromptExecution), h)
	if err != nil {
		t.Fatal(err)
	}
	readErr := drain(r.Payload)
	// Assert.
	if !errors.Is(readErr, failure) || !errors.Is(r.Payload.Status().Err, failure) || predicates.Load() != 0 ||
		m.opens.Load() != 1 {
		t.Fatalf("status=%+v err=%v", r.Payload.Status(), readErr)
	}
}

func TestStopDuringRead(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		// Arrange.
		m := new(model)
		m.source = func(context.Context) iter.Seq2[*prompty.ResponseChunk, error] {
			return func(yield func(*prompty.ResponseChunk, error) bool) {
				if yield(
					&prompty.ResponseChunk{
						Kind:     prompty.StreamDelta,
						Identity: prompty.StreamIdentity{PartIDs: []string{"a"}},
						Content:  []prompty.ContentPart{prompty.TextPart{Text: "part"}},
					},
					nil,
				) {
					yield(&prompty.ResponseChunk{Kind: prompty.StreamFinish, Outcome: prompty.OutcomeCompleted}, nil)
				}
			}
		}
		s := open(t, m)
		// Act.
		for _, err := range s.Events() {
			if err != nil || !cancel {
				break
			}
			s.Cancel()
		}
		// Assert.
		if s.Status().State != prompty.StreamCanceled || m.starts.Load() != 1 {
			t.Fatalf("cancel=%t %+v", cancel, s.Status())
		}
	}
}

func TestStreamDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange.
		m := new(model)
		m.source = func(ctx context.Context) iter.Seq2[*prompty.ResponseChunk, error] {
			return func(yield func(*prompty.ResponseChunk, error) bool) { <-ctx.Done(); yield(nil, ctx.Err()) }
		}
		s := open(t, m)
		// Act.
		err := drain(s)
		// Assert.
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(s.Status().Err, context.DeadlineExceeded) {
			t.Fatalf("%v %+v", err, s.Status())
		}
	})
}

func TestOpenExpires(t *testing.T) {
	// Arrange.
	m := new(model)
	s := open(t, m)
	var saved adapter.Open
	failure := errors.New("rejected")
	// Act.
	err := s.Consume(func(take adapter.Open) error {
		saved = take
		s.Cancel()
		if _, e := take(); !errors.Is(e, prompty.ErrStreamConsumed) {
			t.Error("transfer after cancellation")
		}
		return failure
	})
	_, late := saved()
	// Assert.
	if !errors.Is(err, failure) || !errors.Is(late, prompty.ErrStreamConsumed) || m.starts.Load() != 0 ||
		s.Status().State != prompty.StreamCanceled {
		t.Fatalf("%v %v %+v", err, late, s.Status())
	}
}

func TestCloseWhileConsumerIsPreparing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange.
		m := new(model)
		s := open(t, m)
		proceed := make(chan struct{})
		consumed := make(chan error, 1)
		closed := make(chan error, 1)
		go func() {
			consumed <- s.Consume(func(take adapter.Open) error {
				<-proceed
				raw, err := take()
				if raw != nil {
					_ = raw.Close()
					t.Error("stream transferred after Close")
				}
				return err
			})
		}()
		synctest.Wait()

		// Act.
		go func() { closed <- s.Close() }()
		synctest.Wait()
		early := len(closed) != 0
		close(proceed)
		err, closeErr := <-consumed, <-closed

		// Assert.
		if early || closeErr != nil || !errors.Is(err, prompty.ErrStreamConsumed) ||
			m.starts.Load() != 0 || s.Status().State != prompty.StreamCanceled {
			t.Fatalf("early=%t close=%v consume=%v status=%+v", early, closeErr, err, s.Status())
		}
	})
}

func TestRawStreamTransfersOnce(t *testing.T) {
	// Arrange.
	m := new(model)
	s := open(t, m)
	var saved adapter.Open

	// Act.
	err := s.Consume(func(take adapter.Open) error {
		saved = take
		raw, err := take()
		if err != nil {
			return err
		}
		defer raw.Close()
		if _, secondErr := take(); !errors.Is(secondErr, prompty.ErrStreamConsumed) {
			t.Errorf("second transfer: %v", secondErr)
		}
		for _, readErr := range raw.Events() {
			if readErr != nil {
				return readErr
			}
		}
		return nil
	})
	_, late := saved()

	// Assert.
	if err != nil || !errors.Is(late, prompty.ErrStreamConsumed) ||
		!errors.Is(drain(s), prompty.ErrStreamConsumed) || m.starts.Load() != 1 {
		t.Fatalf("consume=%v late=%v starts=%d", err, late, m.starts.Load())
	}
}

type syncModel struct {
	*model

	response *prompty.Response
	err      error
}

func (m syncModel) Execute(context.Context, request) (*prompty.Response, error) {
	return m.response, m.err
}

func TestPartialResponse(t *testing.T) {
	// Arrange.
	failure := errors.New("incomplete exchange")
	response := &prompty.Response{Outcome: prompty.OutcomeIncomplete}
	m := syncModel{model: new(model), response: response, err: failure}
	// Act.
	result, err := routery.InvokeRouteHandler(t.Context(), new(prompty.PromptExecution), adapter.Execute(m))
	// Assert.
	var detail *adapter.ExecuteError
	if result.Action != routery.ActionAbort || !errors.Is(err, failure) || !errors.As(err, &detail) ||
		detail.Response != response {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func readStream(s *adapter.Stream, handoff bool) {
	if !handoff {
		_ = drain(s)
		return
	}
	_ = s.Consume(func(take adapter.Open) error {
		raw, err := take()
		if err != nil {
			return err
		}
		defer raw.Close()
		for range raw.Events() {
		}
		return nil
	})
}

func TestRefusalPreservesOutcome(t *testing.T) {
	// Arrange.
	response := &prompty.Response{Outcome: prompty.OutcomeRefusal}
	invoker := syncModel{model: new(model), response: response}
	// Act.
	result, err := routery.InvokeRouteHandler(t.Context(), new(prompty.PromptExecution), adapter.Execute(invoker))
	// Assert.
	if err != nil || result.Payload != response || result.Payload.Outcome != prompty.OutcomeRefusal {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}
