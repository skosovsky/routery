package model

import (
	"errors"
	"testing"
	"time"

	"github.com/skosovsky/routery/policy"
)

func TestAuditModelSelection(t *testing.T) {
	type candidate = policy.Candidate[string, string, Descriptor[capability]]
	for _, tc := range []struct {
		name        string
		optional    OptionalEstimatePolicy
		staleBackup bool
		want        error
	}{
		{"zero policy permits absent price", IgnoreOptional, false, nil},
		{"strict policy requires price", RejectOptional, false, ErrEstimateUnavailable},
		{"expired backup aborts fresh primary", IgnoreOptional, true, ErrStaleDescriptor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			evaluation, primary := measuredModelFixture()
			candidates := []candidate{primary}
			if tc.staleBackup {
				backup := primary
				backup.Key, backup.Route, backup.Fingerprint = "backup", "second", "second-facts"
				backup.Descriptor.FreshUntil = evaluation.Now
				candidates = append(candidates, backup)
			}
			selector := Selector(Config{Policy: "declared", RequireCost: true, Optional: tc.optional},
				func(_ policy.Evaluation[Request[capability]], c candidate) (float64, error) {
					if c.Descriptor.Estimates.Cost != nil {
						t.Fatal("unexpected price")
					}
					return 1, nil
				})
			// Act.
			got, err := selector.Select(
				t.Context(),
				evaluation,
				candidates,
				policy.Affinity[string, string, Descriptor[capability]]{},
			)
			// Assert.
			if !errors.Is(err, tc.want) || (tc.want == nil && got.Status != policy.Selected) {
				t.Fatalf("got %v err %v, want err %v", got.Status, err, tc.want)
			}
		})
	}
}

func TestRefreshMandatoryBackup(t *testing.T) {
	// Arrange.
	e, c := prices()
	s := MinimumCost[capability, string, string](declaredPrices())
	c[2].Descriptor.FreshUntil = e.Now
	// Act.
	_, stale := s.Select(t.Context(), e, c, priceAffinity{})
	c[2].Descriptor.FreshUntil = e.Now.Add(time.Minute)
	c[2].Fingerprint = "three-v2"
	e.References.Candidates = "pool-v2"
	updated, err := s.Select(t.Context(), e, c, priceAffinity{})
	// Assert.
	if !errors.Is(stale, ErrStaleDescriptor) || err != nil || updated.Binding.Branch != "two" {
		t.Fatal("refresh failed")
	}
}
