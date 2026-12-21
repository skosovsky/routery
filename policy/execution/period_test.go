package execution

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/skosovsky/routery"
	"github.com/skosovsky/routery/policy"
	"github.com/skosovsky/routery/policy/attempt"
	"github.com/skosovsky/routery/policy/model"
	"github.com/skosovsky/routery/policy/quota"
)

func TestPeriodResume(t *testing.T) {
	for _, change := range []string{"branch changed", "binding expired", "withdrawn", "allowed", "estimate", "access", "affinity", "revision", "residency", "expired", "scope", "no rebuild", "wrong input", "wrong branch", "revoked", "stale quality"} {
		t.Run(change, func(t *testing.T) {
			// Arrange.
			h := newPeriodHost()
			checkpoint := h.saved
			if change == "wrong input" {
				checkpoint.input = "other"
			}
			if change == "wrong branch" {
				checkpoint.branch = "payroll"
			}
			h.access = change != "revoked"
			h.rebuild = change != "no rebuild"
			h.onReserve = func() {
				h.changeAfterAdmission(change)
			}
			// Act.
			result, err := h.resume(t.Context(), checkpoint)
			// Assert.
			h.assertResume(t, change, result, err)
		})
	}
}

func (h *periodHost) changeAfterAdmission(change string) {
	switch change {
	case "branch changed":
		h.saved.branch = "payroll"
	case "binding expired":
		h.now = h.now.Add(30 * time.Second)
	case "withdrawn":
		if h.reserves == 2 {
			h.rebuild = false
		}
	case "estimate":
		h.period = "year"
	case "access":
		h.access = false
	case "affinity":
		h.target = "other"
	case "revision":
		h.saved.revision++
	case "residency":
		h.region = "other"
	case "stale quality":
		h.observed = h.now.Add(-2 * time.Hour)
	case "expired":
		h.now = h.now.Add(2 * time.Hour)
	case "scope":
		h.scope = "other"
	}
}
func (h *periodHost) assertResume(t *testing.T, change string, result periodResult, err error) {
	t.Helper()
	switch change {
	case "expired":
		if !errors.Is(err, context.DeadlineExceeded) || h.fresh != 1 || h.calls != 0 || h.released != 1 ||
			result.Last.Started {
			t.Fatal("expired dispatch")
		}
	case "wrong input", "wrong branch", "revoked":
		if err == nil || h.reserves != 0 || h.calls != 0 {
			t.Fatal("invalid checkpoint accepted")
		}
	case "no rebuild":
		if err == nil || h.calls != 1 || h.reserves != 1 || h.released != 1 {
			t.Fatal("unauthorized rebuild")
		}
	case "withdrawn":
		if err == nil || h.calls != 1 || h.released != 2 || h.completed != 0 {
			t.Fatalf("revoked rebuild: %+v", h)
		}
	case "allowed":
		h.assertCompleted(t, result, err)
	default:
		if err == nil || h.calls != 0 || h.reserves != 1 || h.released != 1 || h.fresh != 2 ||
			result.Last.Started {
			t.Fatalf("%s host=%+v err=%v", change, h, err)
		}
	}
}

// The checkpoint has no cached rights, token counts, model or quota grants.
type periodCheckpoint struct {
	branch, input string
	revision      int
}
type periodHost struct {
	saved                                                   periodCheckpoint
	now, observed                                           time.Time
	period, scope, region, target                           string
	access, rebuild                                         bool
	calls, reserves, released, completed, fresh, selections int
	onReserve                                               func()
}
type periodResult = SequenceResult[failureClass, routery.BasicKind, routery.BasicReason, string]
type periodEvaluation = policy.Evaluation[model.Request[string]]

func newPeriodHost() *periodHost {
	now := time.Unix(100, 0)
	return &periodHost{
		saved:    periodCheckpoint{"pnl", "input-17", 3},
		now:      now,
		observed: now,
		period:   "month",
		scope:    "trusted",
		region:   "allowed",
		target:   "A",
		access:   true,
		rebuild:  true,
	}
}

func periodSelector() policy.Selector[model.Request[string], string, string, model.Descriptor[string], model.Reason] {
	return model.Selector(
		model.Config{Policy: "report", Optional: model.IgnoreOptional},
		func(periodEvaluation, fallbackModelCandidate) (float64, error) { return 1, nil },
	)
}

func (h *periodHost) facts() (periodEvaluation, fallbackModelCandidate, fallbackModelAffinity) {
	tokens := uint64(20)
	if h.period == "year" {
		tokens = 200
	}
	fingerprint := fmt.Sprintf("%s/%s/%d/%d", h.saved.input, h.period, h.saved.revision, tokens)
	evaluation := periodEvaluation{
		Now:        h.now,
		References: policy.References{Input: fingerprint, Candidates: "pool-" + h.target, Policy: "report"},
		Input: model.Request[string]{
			Task:           "pnl",
			Policy:         "report",
			Tokens:         tokens,
			Required:       []string{"schema"},
			Residencies:    []string{"allowed"},
			AllowRetention: false,
			MinimumQuality: new(0.8),
		},
	}
	candidate := fallbackCandidate(h.target, h.observed)
	candidate.Descriptor.Residency = h.region
	candidate.Descriptor.Estimates.Quality = &model.Quality{
		Task:  "pnl",
		Score: 0.9,
		Measurement: model.Measurement{
			Identity:   "eval-1",
			Source:     "host",
			ObservedAt: h.observed,
			ValidUntil: h.observed.Add(time.Hour),
			Samples:    3,
		},
	}
	target := h.target
	affinity := fallbackModelAffinity{
		Strength:         policy.Required,
		Expires:          h.observed.Add(30 * time.Second),
		Key:              target,
		Scope:            h.scope,
		TrustedScope:     "trusted",
		ScopePresent:     true,
		Fingerprint:      "binding-" + target,
		StateFingerprint: fingerprint,
		Compatible:       func(c fallbackModelCandidate) bool { return c.Key == target },
	}
	return evaluation, candidate, affinity
}

func (h *periodHost) selectStep(ctx context.Context, id attempt.Identity) (Step[selectedModelCall], error) {
	var step Step[selectedModelCall]
	if !h.access {
		return step, policy.ErrInvalidSelection
	}
	evaluation, candidate, affinity := h.facts()
	h.selections++
	selection, err := periodSelector().Select(ctx, evaluation, []fallbackModelCandidate{candidate}, affinity)
	if err != nil || selection.Status != policy.Selected {
		return step, errors.Join(policy.ErrInvalidSelection, err)
	}
	step.Identity = id
	step.Request = selectedModelCall{
		Evaluation: evaluation,
		Selection:  selection,
		Candidate:  candidate,
		Affinity:   affinity,
	}
	return step, nil
}

func (h *periodHost) validate(ctx context.Context, saved periodCheckpoint, call selectedModelCall) error {
	h.fresh++
	evaluation, current, affinity := h.facts()
	err := periodSelector().ValidatePinned(ctx, evaluation, call.Selection, current, affinity)
	if !h.access || h.saved != saved || (call.Candidate.Key == "B" && !h.rebuild) {
		return errors.Join(err, policy.ErrInvalidSelection)
	}
	return err
}

func (h *periodHost) reserve(_ context.Context, _ selectedModelCall, _ attempt.Identity) (Admission, error) {
	h.reserves++
	if h.onReserve != nil {
		h.onReserve()
	}
	return Admission{Status: quota.Admitted, Finish: func(_ context.Context, event attempt.Event) error {
		switch event.Outcome {
		case attempt.NotExecuted:
			h.released++
		case attempt.Completed:
			h.completed++
		case attempt.Unknown:
			return errors.New("pending settlement")
		}
		return nil
	}}, nil
}

func (h *periodHost) dispatch(
	call routery.RouteCall[selectedModelCall],
	receipt *Receipt,
) (routery.BasicRouteResult[string], error) {
	event, _, err := receipt.Snapshot()
	if err != nil {
		return routery.BasicRouteResult[string]{}, err
	}
	h.calls++
	event.Phase = attempt.Terminal
	if call.Request.Candidate.Key == "A" {
		event.Outcome = attempt.NotExecuted
		return routery.BasicRouteResult[string]{}, errors.Join(errors.New("confirmed rejection"), receipt.Record(event))
	}
	event.Outcome = attempt.Completed
	return routery.BasicHandled(call.Request.Candidate.Key), receipt.Record(event)
}

func (h *periodHost) resume(ctx context.Context, saved periodCheckpoint) (periodResult, error) {
	if h.selections != 0 || saved != h.saved || saved.branch != "pnl" || !h.access {
		return periodResult{}, policy.ErrInvalidSelection
	}
	coordinator, err := attempt.NewCoordinator("period", 2)
	if err != nil {
		return periodResult{}, err
	}
	step, err := h.selectStep(ctx, attempt.Identity{Operation: "period", Attempt: "first"})
	if err != nil {
		return periodResult{}, err
	}
	sequence := Sequence[selectedModelCall, failureClass, routery.BasicKind, routery.BasicReason, string]{
		Boundary: Boundary[selectedModelCall, routery.BasicKind, routery.BasicReason, string]{
			Fresh:          func(ctx context.Context, call selectedModelCall) error { return h.validate(ctx, saved, call) },
			Admit:          h.reserve,
			Dispatch:       h.dispatch,
			CleanupContext: cleanupContext,
		},
		Classify: func(Result[routery.BasicKind, routery.BasicReason, string], error) (failureClass, error) {
			return transientFailure, nil
		},
		Replay: func(f Failure[failureClass]) (attempt.Replay, error) {
			return attempt.Replay{
				Retryable:   f.Event.Outcome == attempt.NotExecuted,
				Replayable:  true,
				UseFallback: true,
			}, nil
		},
		Schedule: func(Failure[failureClass], attempt.Decision) (attempt.ScheduleInput, error) {
			return attempt.ScheduleInput{Now: h.now, Backoff: time.Second}, nil
		},
		Wait: func(ctx context.Context, at time.Time) error { h.now = at; return ctx.Err() },
		Next: func(ctx context.Context, previous Step[selectedModelCall], decision attempt.Decision) (Step[selectedModelCall], error) {
			if !h.rebuild || !h.access || h.saved != saved || decision.Action != attempt.Fallback {
				return Step[selectedModelCall]{}, policy.ErrInvalidSelection
			}
			h.target = "B"
			return h.selectStep(ctx, attempt.Identity{Operation: previous.Identity.Operation, Attempt: "rebuilt"})
		},
		Now:                 func() time.Time { return h.now },
		Deadline:            h.now.Add(time.Minute),
		DeadlineContext:     syntheticDeadlineContext,
		NestedAttemptsKnown: true,
	}
	return sequence.Run(ctx, coordinator, step)
}

func ExampleSequence_periodClarification() {
	// Arrange.
	host := newPeriodHost()
	checkpoint := host.saved
	// Act.
	result, err := host.resume(context.Background(), checkpoint)
	// Assert.
	if err != nil || result.Failure != nil || result.Decision.Action != attempt.Stop ||
		result.Decision.Reason != attempt.ExecutionReturned ||
		result.Decision.Event.Outcome != attempt.Completed ||
		!result.Last.Started {
		return
	}
	fmt.Println(result.Last.Route.Payload, host.calls, host.released, host.completed)
	// Output: B 2 1 1
}

func (h *periodHost) assertCompleted(t *testing.T, result periodResult, err error) {
	t.Helper()
	if err != nil || result.Failure != nil || result.Decision.Action != attempt.Stop ||
		result.Decision.Reason != attempt.ExecutionReturned ||
		h.calls != 2 ||
		h.reserves != 2 ||
		h.released != 1 ||
		h.completed != 1 ||
		h.fresh != 4 ||
		h.selections != 2 ||
		len(result.Trace) != 2 {
		t.Fatalf("host=%+v result=%+v err=%v", h, result, err)
	}
	a, b := result.Trace[0].Identity, result.Trace[1].Identity
	if a.Operation != b.Operation || a.Attempt == b.Attempt || result.Last.Route.Payload != "B" {
		t.Fatal("reused identity or stale route")
	}
}
