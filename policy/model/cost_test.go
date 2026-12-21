package model

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/skosovsky/routery"
	"github.com/skosovsky/routery/policy"
)

type priced = policy.Candidate[string, string, Descriptor[capability]]
type priceEvaluation = policy.Evaluation[Request[capability]]
type priceAffinity = policy.Affinity[string, string, Descriptor[capability]]

func prices() (priceEvaluation, []priced) {
	e, _ := measuredModelFixture()
	e.Input.Policy, e.References.Policy, e.References.Estimates = "least", "least", "prices-v1"
	var pool []priced
	for i, key := range []string{"one", "two", "three"} {
		_, c := measuredModelFixture()
		c.Key, c.Route, c.Fingerprint = key, routery.RouteID(key), key+"-v1"
		c.Descriptor.Estimates.Quality.Score = []float64{0.79, 0.81, 0.90}[i]
		c.Descriptor.Estimates.Cost = &Cost{
			Amount:   float64(i + 1),
			Unit:     "report",
			Currency: "USD",
			Measurement: Measurement{
				Identity:   key,
				Source:     "ledger",
				ObservedAt: e.Now.Add(-time.Second),
				ValidUntil: e.Now.Add(time.Minute),
			},
		}
		pool = append(pool, c)
	}
	return e, pool
}
func declaredPrices() CostPolicy {
	return CostPolicy{Policy: "least", Unit: "report", Currency: "USD", Source: "ledger"}
}

func TestMinimumCost(t *testing.T) {
	// Arrange.
	e, c := prices()
	selector := MinimumCost[capability, string, string](declaredPrices())
	// Act.
	first, trace, err := selector.SelectWithTrace(t.Context(), e, c, priceAffinity{})
	// Assert.
	if err != nil || first.Binding.Branch != "two" || first.Explanation[0].Reason != QualityTooLow ||
		trace.Rows[0].HasScore ||
		trace.Rows[1].Score != -2 ||
		trace.Rows[2].Score != -3 {
		t.Fatal("wrong minimum")
	}
	// Change the estimate revision before dispatch.
	c[2].Descriptor.Estimates.Cost = nil
	e.References.Estimates = "prices-v2"
	if !errors.Is(selector.ValidatePinned(t.Context(), e, first, c[1], priceAffinity{}), routery.ErrStaleSnapshot) {
		t.Fatal("stale version")
	}
	next, path, err := selector.SelectWithTrace(t.Context(), e, c, priceAffinity{})
	if err != nil || next.Binding.Branch != "two" || next.Explanation[2].Reason != CostMissing ||
		path.Rows[2].HasScore {
		t.Fatal("missing price was ranked")
	}
	e.Input.Policy, e.References.Policy = "declared", "declared"
	_, err = strictReports().Select(t.Context(), e, c, priceAffinity{})
	if !errors.Is(err, ErrEstimateUnavailable) {
		t.Fatal("strict selection accepted missing cost")
	}
}

func strictReports() policy.Selector[Request[capability], string, string, Descriptor[capability], Reason] {
	return Selector(
		Config{Policy: "declared", RequireCost: true, Optional: RejectOptional},
		func(_ priceEvaluation, c priced) (float64, error) {
			cost := c.Descriptor.Estimates.Cost
			if cost.Unit != "report" || cost.Currency != "USD" || cost.Measurement.Source != "ledger" {
				return 0, ErrEstimateUnavailable
			}
			return -cost.Amount, nil
		},
	)
}

func TestPriceExclusions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Descriptor[capability])
		want   Reason
	}{
		{"currency", func(d *Descriptor[capability]) { d.Estimates.Cost.Currency = "EUR" }, CostIncomparable},
		{"unit", func(d *Descriptor[capability]) { d.Estimates.Cost.Unit = "million input tokens" }, CostIncomparable},
		{"source", func(d *Descriptor[capability]) { d.Estimates.Cost.Measurement.Source = "unknown" }, CostIncomparable},
		{"expired", func(d *Descriptor[capability]) { d.Estimates.Cost.Measurement.ValidUntil = time.Unix(100, 0) }, CostExpired},
		{"future", func(d *Descriptor[capability]) { d.Estimates.Cost.Measurement.ObservedAt = time.Unix(101, 0) }, CostInvalid},
		{"negative", func(d *Descriptor[capability]) { d.Estimates.Cost.Amount = -1 }, CostInvalid},
		{"nan", func(d *Descriptor[capability]) { d.Estimates.Cost.Amount = math.NaN() }, CostInvalid},
		{"identity", func(d *Descriptor[capability]) { d.Estimates.Cost.Measurement.Identity = "" }, CostInvalid},
		{"foreign task", func(d *Descriptor[capability]) { d.Estimates.Quality.Task = "other" }, QualityMissing},
		{"old quality", func(d *Descriptor[capability]) { d.Estimates.Quality.Measurement.ValidUntil = time.Unix(100, 0) }, QualityMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			e, c := prices()
			for i := range c {
				tc.change(&c[i].Descriptor)
			}
			selector := MinimumCost[capability, string, string](declaredPrices())
			selector.Rank = func(priceEvaluation, priced) (float64, error) { t.Fatal("ineligible rank"); return 0, nil }
			// Act.
			result, err := selector.Select(t.Context(), e, c, priceAffinity{})
			// Assert.
			if err != nil || result.Status != policy.NoEligible || result.Explanation[1].Reason != tc.want {
				t.Fatal("wrong exclusion")
			}
		})
	}
}

func TestPriceBinding(t *testing.T) {
	// Arrange.
	e, c := prices()
	selector := MinimumCost[capability, string, string](declaredPrices())
	pin := priceAffinity{
		Key:              "three",
		Scope:            "trusted",
		TrustedScope:     "trusted",
		ScopePresent:     true,
		Strength:         policy.Preferred,
		Fingerprint:      "binding",
		StateFingerprint: "history",
		Compatible:       func(priced) bool { return true },
	}
	c[1].Descriptor.Estimates.Cost.Amount = 0
	// Act.
	zero, err := selector.Select(t.Context(), e, c, priceAffinity{})
	preferred, preferredErr := selector.Select(t.Context(), e, c, pin)
	pin.Strength = policy.Required
	c[2].Descriptor.Estimates.Cost = nil
	e.References.Estimates = "prices-v2"
	unavailable, requiredErr := selector.Select(t.Context(), e, c, pin)
	// Assert.
	if err != nil || zero.Binding.Branch != "two" || preferredErr != nil || preferred.Binding.Branch != "three" ||
		requiredErr != nil ||
		unavailable.Status != policy.AffinityUnavailable {
		t.Fatal("binding priority")
	}
	e.References.Estimates = "prices-v1"
	e.Now = e.Now.Add(time.Minute)
	var stale *policy.PinnedError[Reason]
	if !errors.As(selector.ValidatePinned(t.Context(), e, zero, c[1], priceAffinity{}), &stale) ||
		stale.Reason != CostExpired {
		t.Fatal("expired cost dispatched")
	}
}

func TestMinimumCostConfiguration(t *testing.T) {
	for _, missing := range []string{"policy", "unit", "currency", "source", "floor", "revision", "policy reference"} {
		// Arrange.
		e, c := prices()
		terms := declaredPrices()
		switch missing {
		case "policy":
			terms.Policy = ""
		case "unit":
			terms.Unit = ""
		case "currency":
			terms.Currency = " "
		case "source":
			terms.Source = ""
		case "floor":
			e.Input.MinimumQuality = nil
		case "revision":
			e.References.Estimates = ""
		case "policy reference":
			e.References.Policy = "other"
		}
		// Act.
		_, err := MinimumCost[capability, string, string](terms).Select(t.Context(), e, c, priceAffinity{})
		// Assert.
		if !errors.Is(err, ErrInvalidConstraints) {
			t.Fatal(missing)
		}
	}
}
