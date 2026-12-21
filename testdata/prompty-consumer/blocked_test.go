package compat_test

import (
	"context"
	"errors"
	"io"
	"iter"
	"testing"
	"testing/synctest"

	"github.com/skosovsky/evaly/integrations/recipes"
	d "github.com/skosovsky/guardy/integration/downstream"
	p "github.com/skosovsky/prompty"
	r "github.com/skosovsky/routery"
	a "github.com/skosovsky/routery/integration/prompty"
)

type blocked struct {
	textModel
	release chan struct{}
	calls   int
}

func (m *blocked) ExecuteStream(ctx context.Context, _ *p.PromptExecution, mode p.StreamMode) *p.Stream {
	m.calls++
	return p.NewStream(ctx, mode, func(ctx context.Context) iter.Seq2[*p.ResponseChunk, error] {
		return func(yield func(*p.ResponseChunk, error) bool) {
			<-ctx.Done()
			<-m.release
			yield(nil, ctx.Err())
		}
	})
}

func TestBlockedConsumer(t *testing.T) {
	for _, kind := range []string{"guardy", "evaly"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Arrange.
				ctx := t.Context()
				m := &blocked{release: make(chan struct{})}
				h := r.Bulkhead[*p.PromptExecution, r.BasicKind, r.BasicReason, *a.Stream](1)(a.ExecuteStream(m, p.StreamNative))
				first, err := r.InvokeRouteHandler(ctx, p.SimplePrompt("q"), h)
				if err != nil {
					t.Fatal(err)
				}
				leave := make(chan struct{})
				done := make(chan error, 1)
				go func() {
					done <- first.Payload.Consume(func(take a.Open) error {
						if kind == "guardy" {
							raw, e := take()
							if e != nil {
								return e
							}
							_, e = d.ConsumeTextStream(ctx, raw, io.Discard, config())
							<-leave
							return e
						}
						target := recipes.StreamingTarget[int, string, int]{
							Identity: "stream", Conversion: recipes.Conversion{Identity: "total", SourceUnit: "token", Unit: "credit", Mode: "total", TotalRate: 1, Bound: 10},
							Open:    func(context.Context, int, trial) (*p.Stream, error) { return take() },
							Observe: func(context.Context, *p.ResponseChunk, trial) error { return nil },
							Project: func(context.Context, *p.Response, trial) (string, error) {
								return "", errors.New("unexpected projection")
							},
							Complete:       func(p.StreamStatus) bool { return false },
							CloseTransport: func(*p.Stream) error { <-leave; return nil },
						}
						_, e := target.Run(ctx, 1, trial{Evidence: evidence{}})
						return e
					})
				}()
				synctest.Wait()
				// Act.
				go func() { _ = first.Lifetime.Close() }()
				synctest.Wait()
				// Assert.
				for _, gate := range []chan struct{}{m.release, leave} {
					if _, e := r.InvokeRouteHandler(ctx, p.SimplePrompt("q"), h); !errors.Is(e, r.ErrBulkheadFull) || m.calls != 1 {
						t.Errorf("early release %v", e)
					}
					close(gate)
					synctest.Wait()
				}
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatalf("cancellation %v", err)
				}
				second, e := r.InvokeRouteHandler(ctx, p.SimplePrompt("q"), h)
				if e != nil || m.calls != 2 {
					t.Fatalf("not released %v", e)
				}
				_ = second.Lifetime.Close()
			})
		})
	}
}
