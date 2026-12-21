package decisiontest_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/skosovsky/routery"
	"github.com/skosovsky/routery/decisiontest"
)

type input struct {
	pending, failed bool
	message         *string
}
type observation = decisiontest.Observation[string, string, string]
type table = routery.InspectableDecisionTable[input, string, string]

func rules(t *testing.T, variant string) table {
	t.Helper()
	pending := func(in input) (bool, error) {
		if variant == "failure" {
			return false, errors.New("private failure")
		}
		return in.pending && variant != "miss", nil
	}
	failed := func(in input) (bool, error) { return in.failed && variant != "miss", nil }
	b := routery.NewDecisionTable[input, string, string]()
	reason := "handoff"
	if variant == "reason" {
		reason = "blocked"
	}
	if variant == "reverse" {
		b.Case(failed, "error", "check")
	}
	b.CaseWithTerminal(pending, "suppress", reason, variant != "terminal")
	if variant != "reverse" {
		b.Case(failed, "error", "check")
	}
	built, err := b.BuildInspectable()
	if err != nil {
		t.Fatal(err)
	}
	return built
}

func observe(t *testing.T, ruleset table, in input, coverage decisiontest.Coverage) observation {
	t.Helper()
	if in.message != nil {
		in.message = new(*in.message)
	}
	d, path, err := ruleset.DecideWithTrace(in)
	if !coverage.Record(len(path), d.Matched) {
		t.Fatal("invalid coverage")
	}
	outcome := observation{Matched: d.Matched, Branch: d.Action, Reason: d.Reason, Terminal: d.Terminal}
	if err != nil {
		outcome.ErrorClass = "invalid"
	}
	return outcome
}

func TestOrder(t *testing.T) {
	// Arrange.
	old, next := rules(t, "base"), rules(t, "reverse")
	a, b := make(decisiontest.Coverage, 2), make(decisiontest.Coverage, 2)
	counts := new(effectCounts)
	first, second := counts.instrument(old), counts.instrument(next)
	inputs := []input{{}, {pending: true}, {failed: true}, {pending: true, failed: true}}
	var report decisiontest.Report
	// Act.
	for i, in := range inputs {
		left, right := observe(t, first, in, a), observe(t, second, in, b)
		if i == 0 && (left.Matched || right.Matched || left.ErrorClass != "" || right.ErrorClass != "") {
			t.Fatal("expected two misses")
		}
		if i == 3 && (left.Branch != "suppress" || right.Branch != "error") {
			t.Fatal("wrong priority")
		}
		decisiontest.Compare(&report, i, left, right)
	}
	// Assert.
	if *counts != (effectCounts{inspections: 8}) {
		t.Fatal("unexpected effects")
	}
	if len(report.Branch) != 1 || report.Branch[0] != 3 || len(report.Reason) != 1 || report.Reason[0] != 3 ||
		len(report.NoMatch)+len(report.Error)+len(report.Terminal) != 0 {
		t.Fatal(report)
	}
	for _, c := range []decisiontest.Coverage{a, b} {
		if c[0].Checked != 4 || c[0].Won != 2 || c[0].Unvisited != 0 || c[1].Checked != 2 || c[1].Won != 1 ||
			c[1].Unvisited != 2 {
			t.Fatal(c)
		}
	}
}

func TestIndependentChanges(t *testing.T) {
	for _, tc := range []struct {
		variant string
		want    decisiontest.Report
	}{
		{"reason", decisiontest.Report{Reason: []int{0}}},
		{"terminal", decisiontest.Report{Terminal: []int{0}}},
		{"failure", decisiontest.Report{Error: []int{0}}},
		{"miss", decisiontest.Report{NoMatch: []int{0}, Reason: []int{0}}},
	} {
		t.Run(tc.variant, func(t *testing.T) {
			// Arrange.
			in := input{pending: true, failed: true}
			left := observe(t, rules(t, "base"), in, make(decisiontest.Coverage, 2))
			c := make(decisiontest.Coverage, 2)
			right := observe(t, rules(t, tc.variant), in, c)
			var report decisiontest.Report
			// Act.
			decisiontest.Compare(&report, 0, left, right)
			// Assert.
			if !reflect.DeepEqual(report, tc.want) || strings.Contains(fmt.Sprint(report), "private failure") {
				t.Fatal("unexpected change")
			}
			if tc.variant != "miss" && c[1].Unvisited != 1 {
				t.Fatal("visited after match or error")
			}
		})
	}
}

func TestHostProjection(t *testing.T) {
	// Arrange.
	marker := "secret message"
	in := input{pending: true, message: &marker}
	counts := new(effectCounts)
	mutate := func(v input) (bool, error) { *v.message = "changed"; return true, nil }
	old, err := routery.NewDecisionTable[input, string, string]().Case(mutate, "suppress", "handoff").BuildInspectable()
	if err != nil {
		t.Fatal(err)
	}
	next, err := routery.NewDecisionTable[input, string, string]().Case(func(v input) (bool, error) { return *v.message == "secret message", nil }, "suppress", "handoff").
		BuildInspectable()
	if err != nil {
		t.Fatal(err)
	}
	first, second := counts.instrument(old), counts.instrument(next)
	// Act.
	a, b := observe(
		t,
		first,
		in,
		make(decisiontest.Coverage, 1),
	), observe(
		t,
		second,
		in,
		make(decisiontest.Coverage, 1),
	)
	var raw, refined decisiontest.Report
	decisiontest.Compare(&raw, 0, a, b)
	b.Reason = marker
	decisiontest.Compare(&refined, 0, a, b)
	// Assert.
	if !reflect.DeepEqual(raw, decisiontest.Report{}) ||
		!reflect.DeepEqual(refined, decisiontest.Report{Reason: []int{0}}) ||
		marker != "secret message" ||
		strings.Contains(fmt.Sprint(refined), marker) ||
		*counts != (effectCounts{inspections: 2}) {
		t.Fatal("unsafe comparison")
	}
}

func TestInvalidCoverage(t *testing.T) {
	// Arrange.
	coverage := make(decisiontest.Coverage, 2)
	// Act.
	empty, oversize := coverage.Record(0, true), coverage.Record(3, false)
	// Assert.
	if empty || oversize || !reflect.DeepEqual(coverage, make(decisiontest.Coverage, 2)) {
		t.Fatal("invalid trace changed coverage")
	}
}

func TestClassifiedFailure(t *testing.T) {
	// Arrange.
	first := observation{ErrorClass: "denied"}
	second := observation{ErrorClass: "invalid"}
	var changes decisiontest.Report
	// Act.
	decisiontest.Compare(&changes, 0, first, first)
	decisiontest.Compare(&changes, 1, first, second)
	decisiontest.Compare(&changes, 2, first, observation{})
	// Assert.
	if !reflect.DeepEqual(changes, decisiontest.Report{Error: []int{1, 2}}) {
		t.Fatal(changes)
	}
}

type effectCounts struct{ inspections, decisions, handlers, network int }
type monitoredTable struct {
	table   table
	counts  *effectCounts
	handler routery.BasicRouteHandler[input, string]
}

func (c *effectCounts) instrument(ruleset table) *monitoredTable {
	m := &monitoredTable{table: ruleset, counts: c}
	m.handler = routery.DecisionTableHandler(
		m,
		func(routery.RouteCall[input], routery.DecisionResult[string, string]) (routery.BasicRouteResult[string], error) {
			c.handlers++
			return c.send(), nil
		},
	)
	return m
}
func (c *effectCounts) send() routery.BasicRouteResult[string] {
	c.network++
	return routery.BasicHandled("synthetic")
}
func (m *monitoredTable) Decide(in input) (routery.DecisionResult[string, string], error) {
	m.counts.decisions++
	return m.table.Decide(in)
}

func (m *monitoredTable) DecideWithTrace(
	in input,
) (routery.DecisionResult[string, string], []routery.DecisionVisit, error) {
	m.counts.inspections++
	return m.table.DecideWithTrace(in)
}

func TestEffectsControl(t *testing.T) {
	// Arrange. Exercise the same fixture through both entry points.
	counts := new(effectCounts)
	first, second := counts.instrument(rules(t, "base")), counts.instrument(rules(t, "reverse"))
	in := input{pending: true, failed: true}
	// Act.
	for _, m := range []*monitoredTable{first, second} {
		observe(t, m, in, make(decisiontest.Coverage, 2))
		result, err := routery.InvokeRouteHandler(t.Context(), in, m.handler)
		if err != nil || result.Payload != "synthetic" {
			t.Fatal("effect control failed")
		}
	}
	// Assert.
	if *counts != (effectCounts{inspections: 2, decisions: 2, handlers: 2, network: 2}) {
		t.Fatal("missed effect")
	}
}
