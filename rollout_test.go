package routery_test

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"testing"

	"github.com/skosovsky/routery"
	"github.com/skosovsky/routery/decisiontest"
)

func TestRolloutGroups(t *testing.T) {
	for _, pct := range []int{0, 25, 100} {
		// Arrange.
		var calls rolloutCounts
		route := calls.route(pct)
		// Act.
		for group := range 100 {
			before := calls.total()
			result, err := routery.InvokeRouteHandler(t.Context(), group, route)
			// Assert.
			if err != nil || calls.total() != before+1 || (result.Payload == "pilot-v2") != (group < pct) {
				t.Fatalf("group=%d pct=%d", group, pct)
			}
		}
		if calls.pilot != pct || calls.base != 100-pct {
			t.Fatal(calls)
		}
		_, err := routery.InvokeRouteHandler(t.Context(), -1, route)
		if err == nil || calls.total() != 100 {
			t.Fatal("invalid extractor invoked handler")
		}
	}
}

func TestRolloutResume(t *testing.T) {
	// Arrange.
	host := newRollout(25)
	version, err := host.run(t.Context(), "first")
	if err != nil || version != "pilot-v2" || host.calls.total() != 1 {
		t.Fatal("initial assignment")
	}
	saved := host.operations["first"]
	if saved.group != 9 || saved.version != version || saved.id != "first" {
		t.Fatal("unstable snapshot")
	}
	restarted := newRollout(0)
	restarted.operations = maps.Clone(host.operations)
	// Act.
	previous, oldErr := restarted.run(t.Context(), "first")
	current, newErr := restarted.run(t.Context(), "second")
	// Assert.
	if oldErr != nil || newErr != nil || previous != version || current != "base-v1" ||
		restarted.calls != (rolloutCounts{base: 1, pilot: 1}) ||
		restarted.operations["first"] != saved {
		t.Fatal("silent reassignment")
	}
}

func TestRolloutBlocksStaleOperation(t *testing.T) {
	for _, change := range []string{"access", "scope", "experiment", "revision", "expiry", "cancel"} {
		// Arrange.
		h := newRollout(25)
		if _, err := h.run(t.Context(), "first"); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		switch change {
		case "access":
			h.allowed = false
		case "scope":
			h.org = "other"
		case "experiment":
			h.experiment = "other"
		case "revision":
			h.revision++
		case "expiry":
			h.now = h.operations["first"].expires
		case "cancel":
			cancel()
		}
		// Act.
		_, err := h.run(ctx, "first")
		cancel()
		// Assert.
		if err == nil || h.calls.total() != 1 {
			t.Fatal(change)
		}
	}
}

func TestThresholdComparison(t *testing.T) {
	// Arrange.
	data := labelledCases()
	// Act.
	low, high, diff, err := compareThresholds(data, 80, 90)
	// Assert.
	if err != nil || low.automatic != 2 || high.automatic != 1 || low.total != 4 || high.total != 4 ||
		low.errors != 1 ||
		high.errors != 0 ||
		low.accept() ||
		!high.accept() {
		t.Fatal(low, high, err)
	}
	if !reflect.DeepEqual(diff, decisiontest.Report{Branch: []int{1}}) {
		t.Fatal(diff)
	}
}

func TestThresholdUnknown(t *testing.T) {
	// Arrange.
	data := labelledCases()
	data[0].correct = nil
	data = append(data, labelledCase{confidence: 99})
	// Act.
	missing, empty, _, err := compareThresholds(data, 90, 100)
	// Assert.
	if err != nil || missing.accept() || empty.accept() || missing.unmatched != 1 || empty.automatic != 0 ||
		missing.automatic != 1 {
		t.Fatal("unknown treated as safe")
	}
	if _, known := empty.errorRate(); known {
		t.Fatal("undefined ratio")
	}
	if _, known := missing.errorRate(); known {
		t.Fatal("unlabelled quality")
	}
}

type labelledCase struct {
	confidence int
	supported  bool
	correct    *bool
}

func labelledCases() []labelledCase {
	return []labelledCase{{95, true, new(true)}, {85, true, new(false)}, {75, true, new(true)}, {40, true, new(false)}}
}

type thresholdStats struct{ total, automatic, errors, unknown, unmatched int }

func (s *thresholdStats) errorRate() (float64, bool) {
	if s.automatic == 0 || s.unknown != 0 {
		return 0, false
	}
	return float64(s.errors) / float64(s.automatic), true
}
func (s *thresholdStats) accept() bool {
	rate, ok := s.errorRate()
	return ok && rate == 0
}

type thresholdTable = routery.DecisionTable[labelledCase, string, string]

func confidenceRules(threshold int) (thresholdTable, error) {
	return routery.NewDecisionTable[labelledCase, string, string]().
		Case(func(c labelledCase) (bool, error) { return c.supported && c.confidence >= threshold, nil }, "auto", "confidence").
		Case(func(c labelledCase) (bool, error) { return c.supported, nil }, "manual", "confidence").Build()
}

func (s *thresholdStats) observe(
	c labelledCase,
	table thresholdTable,
) (decisiontest.Observation[string, string, string], error) {
	// The label is held out from both decisions.
	decision, err := table.Decide(labelledCase{confidence: c.confidence, supported: c.supported})
	if err != nil {
		return decisiontest.Observation[string, string, string]{}, err
	}
	s.total++
	if !decision.Matched {
		s.unmatched++
	}
	if decision.Matched && decision.Action == "auto" {
		s.automatic++
		if c.correct == nil {
			s.unknown++
		} else if !*c.correct {
			s.errors++
		}
	}
	return decisiontest.Observation[string, string, string]{
		Matched:  decision.Matched,
		Branch:   decision.Action,
		Reason:   decision.Reason,
		Terminal: decision.Terminal,
	}, nil
}

func compareThresholds(data []labelledCase, a, b int) (thresholdStats, thresholdStats, decisiontest.Report, error) {
	var left, right thresholdStats
	var report decisiontest.Report
	old, err := confidenceRules(a)
	if err != nil {
		return left, right, report, err
	}
	next, err := confidenceRules(b)
	if err != nil {
		return left, right, report, err
	}
	for i, item := range data {
		x, first := left.observe(item, old)
		y, second := right.observe(item, next)
		if err = errors.Join(first, second); err != nil {
			return left, right, report, err
		}
		decisiontest.Compare(&report, i, x, y)
	}
	return left, right, report, nil
}

func TestThresholdAtBoundary(t *testing.T) {
	// Arrange.
	data := []labelledCase{{80, true, new(true)}, {90, true, new(true)}}
	// Act.
	low, high, _, err := compareThresholds(data, 80, 90)
	// Assert.
	if err != nil || low.automatic != 2 || high.automatic != 1 {
		t.Fatal("inclusive threshold")
	}
}

func TestThresholdRates(t *testing.T) {
	// Arrange.
	data := labelledCases()
	// Act.
	low, high, _, err := compareThresholds(data, 80, 90)
	rate80, ok80 := low.errorRate()
	rate90, ok90 := high.errorRate()
	// Assert.
	if err != nil || !ok80 || !ok90 || rate80 != 0.5 || rate90 != 0 {
		t.Fatal("incorrect denominator")
	}
}
