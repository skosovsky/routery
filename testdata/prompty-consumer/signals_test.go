package compat_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	g "github.com/skosovsky/guardy"
	p "github.com/skosovsky/prompty"
	r "github.com/skosovsky/routery"
	adapter "github.com/skosovsky/routery/integration/prompty"
)

type textModel struct{ status p.Outcome }

func (m textModel) Execute(context.Context, *p.PromptExecution) (*p.Response, error) {
	return &p.Response{Outcome: m.status, Content: []p.ContentPart{p.TextPart{Text: "part"}}}, nil
}
func (m textModel) ExecuteStream(ctx context.Context, _ *p.PromptExecution, mode p.StreamMode) *p.Stream {
	return p.ErrorStream(ctx, mode, errors.New("unused"))
}

func TestRoutedTextReleaseRequiresOutcome(t *testing.T) {
	for _, status := range []p.Outcome{p.OutcomeCompleted, p.OutcomeRefusal, p.OutcomeIncomplete} {
		// Arrange.
		var sink bytes.Buffer
		guard, err := g.CompileStream(&sink, config())
		if err != nil {
			t.Fatal(err)
		}
		defer guard.Close()
		// Act.
		result, err := r.InvokeRouteHandler(t.Context(), p.SimplePrompt("q"), adapter.Execute(textModel{status}))
		if err == nil {
			resp := result.Payload
			if resp.Outcome != p.OutcomeCompleted {
				err = &p.OutcomeError{Outcome: resp.Outcome}
			} else {
				var text string
				text, err = resp.StrictText()
				if err == nil {
					_, err = guard.Write([]byte(text))
				}
				if err == nil {
					_, err = guard.Complete(t.Context())
				}
			}
		}
		// Assert.
		if status == p.OutcomeCompleted {
			if err != nil || sink.String() != "part" {
				t.Fatalf("completed %v %q", err, sink.String())
			}
		} else if !errors.Is(err, p.ErrResponseOutcome) || sink.Len() != 0 {
			t.Fatalf("%v %v %q", status, err, sink.String())
		}
	}
}

func TestTextExtractionAloneAllowsUnsuccessfulOutcomes(t *testing.T) {
	for _, status := range []p.Outcome{p.OutcomeRefusal, p.OutcomeIncomplete} {
		// Arrange.
		response, err := (textModel{status}).Execute(t.Context(), p.SimplePrompt("q"))
		if err != nil {
			t.Fatal(err)
		}

		// Act: historical text-only route with no outcome check.
		text, err := response.StrictText()

		// Assert: the text-only route loses the signal needed for safe release.
		if err != nil || text != "part" {
			t.Fatalf("text-only control for %s: %q %v", status, text, err)
		}
	}
}

func config() g.StreamConfig {
	return g.StreamConfig{
		Identity: "text", Profile: g.ReleaseWholeResponse,
		Pipeline: g.MustNewPipeline(g.WithSequential(g.ValidatorFunc[string](func(_ context.Context, s string) (string, *g.Report, error) {
			return s, &g.Report{Action: g.ActionPass}, nil
		}))),
		Delivery: g.NewUserTextPolicy("user"), MaxInputBytes: 4096, MaxPendingBytes: 4096, MaxUnitBytes: 4096, MaxOutputBytes: 4096, ValidationTimeout: time.Second,
	}
}
