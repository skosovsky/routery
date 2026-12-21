package main

import (
	"context"
	p "github.com/skosovsky/prompty"
	r "github.com/skosovsky/routery"
	a "github.com/skosovsky/routery/integration/prompty"
	"iter"
	"testing"
)

type model struct {
	p.Invoker
	starts int
}

func (m *model) ExecuteStream(ctx context.Context, _ *p.PromptExecution, mode p.StreamMode) *p.Stream {
	return p.NewStream(ctx, mode, func(context.Context) iter.Seq2[*p.ResponseChunk, error] {
		return func(yield func(*p.ResponseChunk, error) bool) {
			m.starts++
			yield(&p.ResponseChunk{Kind: p.StreamFinish, Outcome: p.OutcomeCompleted, FinishReason: "stop"}, nil)
		}
	})
}
func TestStream(t *testing.T) {
	// Arrange.
	m := &model{}
	handler := r.Bulkhead[*p.PromptExecution, r.BasicKind, r.BasicReason, *a.Stream](1)(a.ExecuteStream(m, p.StreamNative))
	// Act.
	first, err := r.InvokeRouteHandler(t.Context(), p.SimplePrompt("q"), handler)
	if err != nil || first.Lifetime.Close() != nil || m.starts != 0 {
		t.Fatal(err, m.starts)
	}
	next, err := r.InvokeRouteHandler(t.Context(), p.SimplePrompt("q"), handler)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Lifetime.Close()
	count := 0
	for frame, e := range next.Payload.Events() {
		if e != nil || count > 1 || (count == 0 && frame.Kind != p.StreamFinish) || (count == 1 && frame.Kind != p.StreamTerminal) || frame.Outcome != p.OutcomeCompleted {
			t.Fatal(e, frame)
		}
		count++
	}
	// Assert.
	if count != 2 || m.starts != 1 {
		t.Fatal(count, m.starts)
	}
}
