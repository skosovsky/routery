package compat_test

import (
	"bytes"
	"context"
	"errors"
	"iter"
	"slices"
	"testing"

	"github.com/skosovsky/evaly"
	"github.com/skosovsky/evaly/integrations/recipes"
	g "github.com/skosovsky/guardy"
	d "github.com/skosovsky/guardy/integration/downstream"
	p "github.com/skosovsky/prompty"
	r "github.com/skosovsky/routery"
	a "github.com/skosovsky/routery/integration/prompty"
)

type source struct {
	textModel
	starts, cleanups int
}

func (m *source) ExecuteStream(ctx context.Context, _ *p.PromptExecution, mode p.StreamMode) *p.Stream {
	return p.NewStream(ctx, mode, func(context.Context) iter.Seq2[*p.ResponseChunk, error] {
		return func(yield func(*p.ResponseChunk, error) bool) {
			m.starts++
			defer func() { m.cleanups++ }()
			for _, frame := range []*p.ResponseChunk{
				{Kind: p.StreamUsage, Usage: p.Usage{TotalTokens: 3, Known: []p.UsageCounter{p.UsageTotal}, Mode: p.UsageCumulative}},
				{Kind: p.StreamDelta, Identity: p.StreamIdentity{PartIDs: []string{"a"}}, Content: []p.ContentPart{p.TextPart{Text: "part"}}},
				{Kind: p.StreamFinish, Outcome: m.status, FinishReason: "stop"},
			} {
				if !yield(frame, nil) {
					return
				}
			}
		}
	})
}

type evidence struct{}

func (evidence) Record(context.Context, evaly.Event) error { return nil }
func (evidence) MarkIncomplete()                           {}

type sinkWriter struct {
	buffer bytes.Buffer
	calls  int
	err    error
}

func (w *sinkWriter) Write(b []byte) (int, error) {
	w.calls++
	if w.err != nil {
		return 0, w.err
	}
	return w.buffer.Write(b)
}

type trial = evaly.TrialContext[int]

func TestRelease(t *testing.T) {
	for _, name := range []string{"guardy", "evaly"} {
		for _, scenario := range []string{"completed", "incomplete", "refusal", "invalid", "failure"} {
			t.Run(name+"/"+scenario, func(t *testing.T) {
				// Arrange.
				outcome := p.Outcome(scenario)
				if scenario == "invalid" || scenario == "failure" {
					outcome = p.OutcomeCompleted
				}
				m := &source{textModel: textModel{outcome}}
				ctx := t.Context()
				result, err := r.InvokeRouteHandler(ctx, p.SimplePrompt("q"), a.ExecuteStream(m, p.StreamNative))
				if err != nil {
					t.Fatal(err)
				}
				var releases, projects, opens int
				result.Lifetime.OnClose(func() { releases++ })
				s := result.Payload
				var sink sinkWriter
				failure := errors.New("consumer failure")
				var cause error
				// Act.
				err = s.Consume(func(take a.Open) error {
					if name == "guardy" {
						raw, e := take()
						if e != nil {
							return e
						}
						opens++
						cfg := config()
						if scenario == "invalid" {
							cfg = g.StreamConfig{}
						}
						if scenario == "failure" {
							sink.err = failure
						}
						_, cause = d.ConsumeTextStream(ctx, raw, &sink, cfg)
						return cause
					}
					target := recipes.StreamingTarget[int, string, int]{
						Identity: "stream", Conversion: recipes.Conversion{Identity: "total", SourceUnit: "token", Unit: "credit", Mode: "total", TotalRate: 1, Bound: 10},
						Open: func(context.Context, int, trial) (*p.Stream, error) { opens++; return take() },
						Observe: func(_ context.Context, frame *p.ResponseChunk, _ trial) error {
							if scenario == "failure" && frame.Kind == p.StreamDelta {
								return failure
							}
							return nil
						},
						Project: func(_ context.Context, resp *p.Response, _ trial) (string, error) {
							projects++
							return resp.StrictText()
						},
						Complete: func(status p.StreamStatus) bool { return status.State == p.StreamCompleted },
					}
					if scenario == "invalid" {
						target.Identity = ""
					}
					out, e := target.Run(ctx, 1, trial{Evidence: evidence{}})
					cause = e
					if e == nil {
						sink.buffer.WriteString(out.Output)
					}
					return e
				})
				// Assert.
				status := s.Status()
				t.Logf("source=%d cleanup=%d releases=%d opens=%d projects=%d text=%q state=%v err=%v", m.starts, m.cleanups, releases, opens, projects, sink.buffer.String(), status.State, err)
				if releases != 1 || m.starts != m.cleanups || m.starts > 1 || !errors.Is(s.Consume(nil), p.ErrStreamConsumed) {
					t.Fatal("ownership")
				}
				if cause != nil && !errors.Is(err, cause) {
					t.Fatal("lost cause")
				}
				if scenario == "invalid" {
					if err == nil || m.starts != 0 || status.State != p.StreamCanceled || ((name == "evaly") != (opens == 0)) {
						t.Fatal("early rejection")
					}
					if name == "evaly" {
						if !errors.Is(err, evaly.ErrInvalid) {
							t.Fatalf("invalid evaly target: %v", err)
						}
					} else {
						var releaseErr *g.ReleaseError
						if !errors.As(err, &releaseErr) || releaseErr.Outcome.Category != g.StreamUnsupported {
							t.Fatalf("invalid guardy configuration: %v", err)
						}
					}
					return
				}
				if m.starts != 1 || opens != 1 {
					t.Fatal("dispatch")
				}
				if status.Result == nil || status.Result.Usage.TotalTokens != 3 ||
					!slices.Contains(status.Result.Usage.Known, p.UsageTotal) ||
					status.Identity.MessageID == "" || !slices.Equal(status.Identity.PartIDs, []string{"a"}) {
					t.Fatalf("lost provider metadata: %+v", status)
				}
				if status.State == p.StreamCompleted {
					if status.Result.Outcome != outcome || status.Result.FinishReason != "stop" {
						t.Fatalf("lost completed provider result: %+v", status.Result)
					}
				} else if name != "evaly" || scenario != "failure" || status.State != p.StreamCanceled ||
					status.StopReason != p.StreamStopConsumer {
					t.Fatalf("unexpected stop: %+v", status)
				}
				wantWrites := 0
				if name == "guardy" && (scenario == "completed" || scenario == "failure") {
					wantWrites = 1
				}
				if sink.calls != wantWrites {
					t.Fatalf("writes=%d want=%d", sink.calls, wantWrites)
				}
				if scenario == "completed" {
					if sink.buffer.String() != "part" || err != nil || (name == "evaly" && projects != 1) {
						t.Fatal("missing text")
					}
				} else {
					if sink.buffer.Len() != 0 || projects != 0 {
						t.Fatal("unexpected release")
					}
					want := p.ErrResponseOutcome
					if scenario == "failure" {
						want = failure
					}
					if !errors.Is(err, want) {
						t.Fatalf("lost failure %v", err)
					}
				}
			})
		}
	}
}
