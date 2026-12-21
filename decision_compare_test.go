package routery_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/skosovsky/routery"
)

type hostDecision struct{}

func (hostDecision) Decide(n int) (routery.DecisionResult[string, string], error) {
	return routery.DecisionResult[string, string]{Matched: n > 0, Action: "allow"}, nil
}

func TestIndependentDecisionImplementation(t *testing.T) {
	// Arrange.
	var table routery.DecisionTable[int, string, string] = hostDecision{}
	// Act.
	result, err := table.Decide(1)
	// Assert.
	if err != nil || !result.Matched {
		t.Fatal("host decision unavailable")
	}
}

type reviewInput struct {
	pending, failed bool
	message         *string
}

func (in reviewInput) clone() reviewInput {
	if in.message != nil {
		in.message = new(*in.message)
	}
	return in
}

type reviewTable = routery.DecisionTable[reviewInput, string, string]

func orderedReview(failedFirst bool) (reviewTable, error) {
	builder := routery.NewDecisionTable[reviewInput, string, string]()
	pending := func(in reviewInput) (bool, error) { return in.pending, nil }
	failed := func(in reviewInput) (bool, error) { return in.failed, nil }
	if failedFirst {
		return builder.Case(failed, "error", "check").Case(pending, "suppress", "handoff").Build()
	}
	return builder.Case(pending, "suppress", "handoff").Case(failed, "error", "check").Build()
}

type reviewOutcome struct {
	decision routery.DecisionResult[string, string]
	class    string
}

func review(table reviewTable, in reviewInput) reviewOutcome {
	d, err := table.Decide(in.clone())
	class := "ok"
	if errors.Is(err, routery.ErrInvalidConfig) {
		class = "configuration"
	} else if err != nil {
		class = "evaluation"
	}
	return reviewOutcome{d, class}
}

func ExampleDecisionTable_compare() {
	// Arrange. Use stable host identifiers and pure matchers.
	old, err := orderedReview(false)
	if err != nil {
		return
	}
	next, err := orderedReview(true)
	if err != nil {
		return
	}
	sample := []reviewInput{{}, {pending: true}, {failed: true}, {pending: true, failed: true}}
	// Act. Compare all four decision fields and the error class.
	var a, b reviewOutcome
	for index, in := range sample {
		left, right := review(old, in), review(next, in)
		if index == 1 {
			a, b = left, right
		}
		if left != right {
			fmt.Println("decision changed", index)
		}
	}
	// The host refines a reason independently of the table.

	fmt.Println("raw", a == b)
	b.decision.Reason = "transfer"
	// Assert.
	fmt.Println("refined reason changed", a.decision.Reason != b.decision.Reason)
	// Output:
	// decision changed 3
	// raw true
	// refined reason changed true
}

func TestExternalInspection(t *testing.T) {
	// Arrange.
	builder := routery.NewDecisionTable[int, string, string]().Case(func(int) (bool, error) { return true, nil }, "allow", "trusted")
	table, err := builder.BuildInspectable()
	if err != nil {
		t.Fatal(err)
	}
	// Act.
	var ordinary routery.DecisionTable[int, string, string] = table
	a, errA := ordinary.Decide(1)
	b, path, errB := table.DecideWithTrace(1)
	// Assert.
	if errA != nil || errB != nil || a != b || !b.Matched || len(path) != 1 ||
		path[0].Outcome != routery.DecisionMatch {
		t.Fatal("inspection changed decision")
	}
}
