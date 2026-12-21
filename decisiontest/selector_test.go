package decisiontest_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/skosovsky/routery/decisiontest"
	"github.com/skosovsky/routery/policy"
)

type candidate = policy.Candidate[string, string, int]
type evaluation = policy.Evaluation[string]
type selectionView = decisiontest.Observation[string, [2]string, string]

func selectView(
	t *testing.T,
	e evaluation,
	affinity policy.Affinity[string, string, int],
	version string,
) selectionView {
	t.Helper()
	e.References.Policy = version
	candidates := []candidate{
		{Key: "A", Route: "a", Fingerprint: "a-v1", Scope: "tenant", Descriptor: 1},
		{Key: "B", Route: "b", Scope: "tenant", Fingerprint: "b-v1", Descriptor: 2},
	}
	selector := policy.Selector[string, string, string, int, string]{
		Freeze: func(n int) int { return n },
		Eligible: func(f evaluation, c candidate) (policy.Eligibility[string], error) {
			if f != e {
				t.Fatal("changed facts")
			}
			if version == "deny" {
				return policy.Eligibility[string]{Reason: "blocked"}, nil
			}
			reason := "allowed"
			if version == "explain" && c.Key == "B" {
				reason = "approved"
			}
			return policy.Eligibility[string]{Allowed: true, Reason: reason}, nil
		},
		Rank: func(_ evaluation, c candidate) (float64, error) {
			if version == "reverse" {
				return -float64(c.Descriptor), nil
			}
			return float64(c.Descriptor), nil
		},
	}
	selection, err := selector.Select(t.Context(), e, candidates, affinity)
	if err != nil || selection.References != e.References || selection.Seed != e.Seed ||
		len(selection.Explanation) != 2 {
		t.Fatal("invalid selection fixture")
	}
	var reasons [2]string
	for i, item := range selection.Explanation {
		if item.Key != candidates[i].Key {
			t.Fatal("unexpected explanation order")
		}
		reasons[i] = item.Reason
	}
	return selectionView{
		Matched: selection.Status == policy.Selected,
		Branch:  selection.Binding.Branch,
		Status:  uint64(selection.Status),
		Reason:  reasons,
	}
}

func TestFrozenSelection(t *testing.T) {
	// Arrange.
	now := time.Unix(100, 0)
	facts := evaluation{
		Input:       "report",
		Now:         now,
		Deadline:    now.Add(time.Minute),
		Seed:        42,
		SelectionID: "sample",
		References:  policy.References{Input: "input-v1", Candidates: "pool-v1", Estimates: "prices-v1"},
	}
	affinity := policy.Affinity[string, string, int]{
		Strength:     policy.Preferred,
		Key:          "absent",
		Scope:        "tenant",
		TrustedScope: "tenant",
		ScopePresent: true,
		Expires:      now.Add(time.Hour),
	}
	before := selectView(t, facts, affinity, "original")
	var report decisiontest.Report
	// Act.
	for i, version := range []string{"identical", "reverse", "explain", "deny"} {
		after := selectView(t, facts, affinity, version)
		decisiontest.Compare(&report, i, before, after)
	}
	// Assert.
	want := decisiontest.Report{Branch: []int{1}, Reason: []int{2, 3}, NoMatch: []int{3}, Status: []int{3}}
	if before.Branch != "B" || !reflect.DeepEqual(report, want) {
		t.Fatal(report)
	}
}
