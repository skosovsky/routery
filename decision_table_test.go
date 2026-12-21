package routery

import (
	"errors"
	"slices"
	"testing"
)

type testAction string

const (
	testActionRecover  testAction = "recover"
	testActionSuppress testAction = "suppress"
	testActionRetry    testAction = "retry"
)

func TestDecisionTableUsesOrderedCases(t *testing.T) {
	// Arrange.
	table, err := NewDecisionTable[routeRequest, testAction, testReason]().
		Case(func(routeRequest) (bool, error) { return true, nil }, testActionSuppress, testReasonHandled).
		Case(func(routeRequest) (bool, error) { return true, nil }, testActionRecover, testReasonDelegate).
		Build()
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}

	// Act.
	result, err := table.Decide(routeRequest{})

	// Assert.
	if err != nil {
		t.Fatalf("Decide() error = %v", err)
	}
	if !result.Matched || result.Action != testActionSuppress || result.Reason != testReasonHandled {
		t.Fatalf("result = %#v, want first matching suppress case", result)
	}
}

func TestDecisionTableReturnsExplicitNoMatch(t *testing.T) {
	// Arrange.
	table, err := NewDecisionTable[routeRequest, testAction, testReason]().
		Case(func(routeRequest) (bool, error) { return false, nil }, testActionRecover, testReasonHandled).
		Build()
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}

	// Act.
	result, err := table.Decide(routeRequest{})

	// Assert.
	if err != nil {
		t.Fatalf("Decide() error = %v", err)
	}
	if result.Matched || result.Terminal {
		t.Fatalf("result = %#v, want explicit no-match", result)
	}
}

func TestDecisionTablePropagatesMatcherError(t *testing.T) {
	// Arrange.
	wantErr := errors.New("match")
	table, err := NewDecisionTable[routeRequest, testAction, testReason]().
		Case(func(routeRequest) (bool, error) { return false, wantErr }, testActionRecover, testReasonHandled).
		Build()
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}

	// Act.
	result, err := table.Decide(routeRequest{})

	// Assert.
	if !errors.Is(err, wantErr) {
		t.Fatalf("Decide() error = %v, want %v", err, wantErr)
	}
	if result.Matched {
		t.Fatalf("result = %#v, want no matched result on error", result)
	}
}

func TestDecisionTableHandlerMapsActionsToRouteResults(t *testing.T) {
	// Arrange.
	table, err := NewDecisionTable[routeRequest, testAction, testReason]().
		Case(func(req routeRequest) (bool, error) { return req.Number > 0, nil }, testActionRecover, testReasonHandled).
		Build()
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	handler := DecisionTableHandler(
		table,
		func(
			_ RouteCall[routeRequest],
			decision DecisionResult[testAction, testReason],
		) (RouteResult[testKind, testReason, string], error) {
			if !decision.Matched {
				return Next[testKind, testReason, string](testReasonNoMatch), nil
			}

			return Handled(testKindHandled, decision.Reason, string(decision.Action)), nil
		},
	)

	// Act.
	result, err := InvokeRouteHandler(t.Context(), routeRequest{Number: 1}, handler)

	// Assert.
	if err != nil {
		t.Fatalf("InvokeRouteHandler() error = %v", err)
	}
	if result.Payload != "recover" || result.Reason != testReasonHandled {
		t.Fatalf("result = %#v, want mapped recover action", result)
	}
}

func TestDecisionTableRoutesUseTypedActionAndReason(t *testing.T) {
	// Arrange.
	calls := 0
	decisions, err := NewDecisionTable[routeRequest, testAction, testReason]().
		Case(func(req routeRequest) (bool, error) {
			calls++
			return req.Key == "recover", nil
		}, testActionRecover, testReasonClassified).
		Build()
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	table := NewRouteTable[routeRequest, testKind, testReason, string]()
	OnDecisionTable(table, decisions).
		Case("suppress", 2, testActionSuppress, func(RouteCall[routeRequest]) (
			RouteResult[testKind, testReason, string],
			error,
		) {
			return Handled(testKindHandled, testReasonHandled, "suppress"), nil
		}).
		Case("recover", 1, testActionRecover, func(RouteCall[routeRequest]) (
			RouteResult[testKind, testReason, string],
			error,
		) {
			return Handled(testKindHandled, testReasonClassified, "recover"), nil
		})
	router, err := table.Build()
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}

	// Act.
	result, err := router.Dispatch(t.Context(), routeRequest{Key: "recover"})

	// Assert.
	if err != nil {
		t.Fatalf("Dispatch() error = %v", err)
	}
	if result.Payload != "recover" {
		t.Fatalf("Payload = %q, want recover", result.Payload)
	}
	if result.Match.Kind != MatchKindTable || result.Match.Key != "recover" {
		t.Fatalf("match = %#v, want decision-table recover match", result.Match)
	}
	gotReason, ok := MatchDecisionReason[testReason](result.Match)
	if !ok || gotReason != testReasonClassified {
		t.Fatalf("decision reason = (%q, %v), want (%q, true)", gotReason, ok, testReasonClassified)
	}
	if calls != 1 {
		t.Fatalf("decision table calls = %d, want 1", calls)
	}
}

func TestDecisionTableRouteNoMatchFallsThroughToFallback(t *testing.T) {
	// Arrange.
	decisions, err := NewDecisionTable[routeRequest, testAction, testReason]().
		Case(func(routeRequest) (bool, error) { return false, nil }, testActionRecover, testReasonClassified).
		Build()
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	table := NewRouteTable[routeRequest, testKind, testReason, string]()
	OnDecisionTable(table, decisions).
		Case("recover", 1, testActionRecover, func(RouteCall[routeRequest]) (
			RouteResult[testKind, testReason, string],
			error,
		) {
			return Handled(testKindHandled, testReasonClassified, "recover"), nil
		})
	router, err := table.
		Fallback(func(RouteCall[routeRequest]) (RouteResult[testKind, testReason, string], error) {
			return Handled(testKindHandled, testReasonNoMatch, "fallback"), nil
		}).
		Build()
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}

	// Act.
	result, err := router.Dispatch(t.Context(), routeRequest{})

	// Assert.
	if err != nil {
		t.Fatalf("Dispatch() error = %v", err)
	}
	if result.Payload != "fallback" || result.Match.Kind != MatchKindFallback {
		t.Fatalf("result = %#v, want fallback after decision-table no-match", result)
	}
}

func TestDecisionTableRoutePropagatesMatcherError(t *testing.T) {
	// Arrange.
	wantErr := errors.New("decision table")
	decisions, err := NewDecisionTable[routeRequest, testAction, testReason]().
		Case(func(routeRequest) (bool, error) { return false, wantErr }, testActionRecover, testReasonClassified).
		Build()
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	table := NewRouteTable[routeRequest, testKind, testReason, string]()
	OnDecisionTable(table, decisions).
		Case("recover", 1, testActionRecover, func(RouteCall[routeRequest]) (
			RouteResult[testKind, testReason, string],
			error,
		) {
			return Handled(testKindHandled, testReasonClassified, "recover"), nil
		})
	router, err := table.Build()
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}

	// Act.
	result, err := router.Dispatch(t.Context(), routeRequest{})

	// Assert.
	if !errors.Is(err, wantErr) {
		t.Fatalf("Dispatch() error = %v, want %v", err, wantErr)
	}
	if result.Action != ActionAbort || result.Match.Kind != MatchKindTable {
		t.Fatalf("result = %#v, want decision-table abort", result)
	}
}

func TestDecisionGroupSnapshot(t *testing.T) {
	// Arrange.
	calls := 0
	builder := NewDecisionTable[int, string, string]().
		Case(func(n int) (bool, error) { calls++; return n == 0, nil }, "first", "ready").
		Case(func(int) (bool, error) { return true, nil }, "second", "other")
	decisions, err := builder.Build()
	if err != nil {
		t.Fatal(err)
	}
	// Act.
	fingerprint := dispatchEmptyGroup(t, decisions)
	// Assert.
	if calls != 2 {
		t.Fatal("ordinary Decide count")
	}
	const original = "4c883b52e7b2f267af2ffe79e9e45b0e7687ae71bd83c0c37d15ce33e8f4cc49"
	if fingerprint != original {
		t.Fatal("ordinary topology changed")
	}
	inspected, inspectErr := builder.BuildInspectable()
	if inspectErr != nil {
		t.Fatal(inspectErr)
	}
	calls = 0
	if dispatchEmptyGroup(t, inspected) != original {
		t.Fatal("inspectable topology changed")
	}
	if calls != 2 {
		t.Fatal("expected one Decide per dispatch")
	}
}

func dispatchEmptyGroup(t *testing.T, decisions DecisionTable[int, string, string]) string {
	t.Helper()
	routes := NewRouteTable[int, BasicKind, BasicReason, string]()
	empty := func(RouteCall[int]) (BasicRouteResult[string], error) { return BasicHandled(""), nil }
	OnDecisionTable(routes, decisions).Case("a", 2, "first", empty).Case("b", 1, "second", empty)
	router, err := routes.Build()
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		result, dispatchErr := router.Dispatch(t.Context(), 1)
		if dispatchErr != nil || result.Match.Key != "second" {
			t.Fatal("expected b")
		}
	}
	return router.Snapshot().Fingerprint
}

func TestDecideAllocations(t *testing.T) {
	// Arrange.
	table, err := NewDecisionTable[int, string, string]().Case(func(n int) (bool, error) { return n > 0, nil }, "A", "ready").
		Build()
	if err != nil {
		t.Fatal(err)
	}
	// Act.
	allocations := testing.AllocsPerRun(1000, func() {
		r, e := table.Decide(1)
		if e != nil || !r.Matched {
			t.Fatal("expected match")
		}
	})
	// Assert.
	t.Logf("allocations=%g", allocations)
	if allocations != 0 {
		t.Fatal("Decide allocated")
	}
}

func TestDecisionTraceParity(t *testing.T) {
	// Arrange.
	failure := errors.New("matcher failed")
	for _, n := range []int{-1, 0, 1} {
		calls := [3]int{}
		builder := NewDecisionTable[int, string, string]().
			Case(func(int) (bool, error) { calls[0]++; return false, nil }, "x", "x").
			CaseWithTerminal(func(v int) (bool, error) {
				calls[1]++
				if v < 0 {
					return true, failure
				}
				return v == 1, nil
			}, "a", "reason", false).
			Case(func(int) (bool, error) { calls[2]++; return false, nil }, "z", "z")
		plain, err := builder.Build()
		if err != nil {
			t.Fatal(err)
		}
		inspected, err := builder.BuildInspectable()
		if err != nil {
			t.Fatal(err)
		}
		// Act.
		want, wantErr := plain.Decide(n)
		ordinary := calls
		calls = [3]int{}
		got, path, gotErr := inspected.DecideWithTrace(n)
		// Assert.
		if got != want || !errors.Is(gotErr, wantErr) || ordinary != calls || calls[0] != 1 || calls[1] != 1 ||
			got.Terminal {
			t.Fatal("decision or invocation drift")
		}
		assertTrace(t, n, path, calls[2], gotErr, failure)
	}
}

func assertTrace(t *testing.T, n int, path []DecisionVisit, last int, err, failure error) {
	t.Helper()
	want := []DecisionVisit{{0, DecisionMiss}}
	switch n {
	case -1:
		want = append(want, DecisionVisit{1, DecisionError})
		if !errors.Is(err, failure) {
			t.Fatal("missing matcher failure")
		}
	case 0:
		want = append(want, DecisionVisit{1, DecisionMiss}, DecisionVisit{2, DecisionMiss})
	case 1:
		want = append(want, DecisionVisit{1, DecisionMatch})
	}
	if !slices.Equal(path, want) || last != len(want)-2 {
		t.Fatalf("path=%v calls=%d", path, last)
	}
}

func TestInspectableInvalidBuilder(t *testing.T) {
	for _, b := range []*DecisionTableBuilder[int, string, string]{nil, NewDecisionTable[int, string, string](), NewDecisionTable[int, string, string]().Case(nil, "", "")} {
		// Act.
		plain, first := b.Build()
		inspect, second := b.BuildInspectable()
		// Assert.
		if first == nil || second == nil || plain != nil || inspect != nil || first.Error() != second.Error() {
			t.Fatal("builder validation differs")
		}
	}
}
