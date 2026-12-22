package compat_test

import (
	"context"
	"errors"
	"strconv"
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
	textModel
	calls atomic.Int64
}

func (m *fakeModel) Execute(ctx context.Context, exec *prompty.PromptExecution) (*prompty.Response, error) {
	m.calls.Add(1)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ctx.Value(contextKey{}) != exec.Metadata.ID {
		return nil, errors.New("lost scope")
	}
	return &prompty.Response{Outcome: prompty.OutcomeCompleted}, nil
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
	type state struct {
		Run  int
		Done bool
	}
	var toolCalls atomic.Int64
	m := &fakeModel{}
	tool, err := toolsy.NewTool("double", "double", func(ctx context.Context, _ *toolsy.RunEnv, a args) (result, error) {
		toolCalls.Add(1)
		if ctx.Value(contextKey{}) != strconv.Itoa(a.X) {
			return result{}, errors.New("lost tool scope")
		}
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
		id := strconv.Itoa(s.Run)
		exec := &prompty.PromptExecution{Metadata: prompty.PromptMetadata{ID: id}}
		_, e := routery.InvokeRouteHandler(ctx, exec, leaf)
		if e != nil {
			return s, flowy.Fail("model"), e
		}
		e = registry.Execute(ctx, toolsy.ToolCall{ToolName: "double", Input: toolsy.ToolInput{CallID: id, ArgsJSON: []byte(`{"x":` + id + `}`)}}, func(c toolsy.Chunk) error {
			if string(c.Data) != `{"y":`+strconv.Itoa(s.Run*2)+`}` {
				return errors.New("bad result")
			}
			return nil
		})
		if e != nil {
			return s, flowy.Fail("tool"), e
		}
		s.Done = true
		return s, flowy.End(), nil
	})
	builder.SetEntryPoint("invoke")
	builder.AllowNoOutgoingRoute("invoke")
	graph, err := builder.Compile()
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	// Act.
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Go(func() {
			id := strconv.Itoa(i)
			run := context.WithValue(ctx, contextKey{}, id)
			r, e := graph.NewRunner(nil).Start(run, id, state{Run: i})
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
