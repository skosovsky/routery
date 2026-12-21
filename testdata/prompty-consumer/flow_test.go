package compat_test

import (
	"context"
	"errors"
	"iter"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/skosovsky/flowy"
	"github.com/skosovsky/prompty"
	"github.com/skosovsky/routery"
	adapter "github.com/skosovsky/routery/integration/prompty"
	"github.com/skosovsky/toolsy"
)

type contextKey struct{}
type fakeModel struct {
	calls       atomic.Int64
	streamCalls atomic.Int64
}

func (m *fakeModel) Execute(ctx context.Context, exec *prompty.PromptExecution) (*prompty.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ctx.Value(contextKey{}) != "tenant-a" {
		return nil, errors.New("lost scope")
	}
	m.calls.Add(1)
	return &prompty.Response{Outcome: prompty.OutcomeCompleted}, nil
}
func (m *fakeModel) ExecuteStream(ctx context.Context, exec *prompty.PromptExecution, mode prompty.StreamMode) *prompty.Stream {
	return prompty.NewStream(ctx, mode, func(ctx context.Context) iter.Seq2[*prompty.ResponseChunk, error] {
		return func(yield func(*prompty.ResponseChunk, error) bool) {
			m.streamCalls.Add(1)
			if err := ctx.Err(); err != nil {
				yield(nil, err)
				return
			}
			yield(&prompty.ResponseChunk{Kind: prompty.StreamFinish, Outcome: prompty.OutcomeCompleted}, nil)
		}
	})
}

var _ prompty.Invoker = (*fakeModel)(nil)

func TestFlowRouterPromptyToolsyConcurrentRuns(t *testing.T) {
	// Arrange: user-owned state and glue; libs retain their independent types.
	type args struct {
		X int `json:"x"`
	}
	type result struct {
		Y int `json:"y"`
	}
	type state struct{ Done bool }
	var toolCalls atomic.Int64
	m := &fakeModel{}
	tool, err := toolsy.NewTool("double", "double", func(ctx context.Context, _ *toolsy.RunEnv, a args) (result, error) {
		if ctx.Value(contextKey{}) != "tenant-a" {
			return result{}, errors.New("lost tool scope")
		}
		toolCalls.Add(1)
		return result{a.X * 2}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := toolsy.NewRegistry(tool)
	if err != nil {
		t.Fatal(err)
	}
	leaf := adapter.Execute(m)

	builder := flowy.NewGraph[state, flowy.NoEffect](func(_ state, next state) state { return next })
	builder.AddNode("invoke", func(ctx context.Context, s state) (state, flowy.Directive, error) {
		_, e := routery.InvokeRouteHandler(ctx, &prompty.PromptExecution{}, leaf)
		if e != nil {
			return s, flowy.Fail("model"), e
		}
		e = registry.Execute(ctx, toolsy.ToolCall{ToolName: "double", Input: toolsy.ToolInput{CallID: "call", ArgsJSON: []byte(`{"x":3}`)}}, func(c toolsy.Chunk) error {
			if string(c.Data) != `{"y":6}` {
				return errors.New("bad result")
			}
			return nil
		})
		if e != nil {
			return s, flowy.Fail("tool"), e
		}
		return state{true}, flowy.End(), nil
	})
	builder.SetEntryPoint("invoke")
	builder.AllowNoOutgoingRoute("invoke")
	graph, err := builder.Compile()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), contextKey{}, "tenant-a")
	// Act.
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Go(func() {
			r, e := graph.NewRunner(nil).Start(ctx, "run", state{})
			if e != nil || !r.State.Done {
				t.Errorf("result=%+v err=%v", r, e)
			}
		})
	}
	wg.Wait()
	// Assert.
	if m.calls.Load() != 12 || toolCalls.Load() != 12 {
		t.Fatalf("models=%d tools=%d", m.calls.Load(), toolCalls.Load())
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, _ = graph.NewRunner(nil).Start(canceled, "canceled", state{})
	if m.calls.Load() != 12 || toolCalls.Load() != 12 {
		t.Fatal("pre-canceled graph dispatched")
	}
}
