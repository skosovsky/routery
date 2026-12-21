package model

import (
	"strings"
	"time"

	"github.com/skosovsky/routery/policy"
)

// CostPolicy identifies comparable forecasts for a whole operation. Source
// is the trusted measurement source. Unit and Currency match exactly.
type CostPolicy struct {
	Policy   string
	Unit     string
	Currency string
	Source   string
}

// MinimumCost selects the least expensive eligible candidate after applying
// affinity. It requires a task quality floor and a versioned estimate snapshot.
// Incomparable forecasts exclude candidates. Stale descriptors abort selection.
func MinimumCost[Capability, Key, Scope comparable](
	terms CostPolicy,
) policy.Selector[Request[Capability], Key, Scope, Descriptor[Capability], Reason] {
	var config Config
	config.Policy, config.Optional = terms.Policy, IgnoreOptional
	selector := Selector(
		config,
		func(e policy.Evaluation[Request[Capability]], c policy.Candidate[Key, Scope, Descriptor[Capability]]) (float64, error) {
			cost := c.Descriptor.Estimates.Cost
			if terms.check(cost, e.Now) != Eligible {
				return 0, ErrEstimateUnavailable
			}
			return -cost.Amount, nil
		},
	)
	validate := selector.Validate
	selector.Validate = func(e policy.Evaluation[Request[Capability]]) error {
		if !terms.valid() || e.Input.MinimumQuality == nil || strings.TrimSpace(e.Input.Task) == "" ||
			strings.TrimSpace(e.References.Estimates) == "" ||
			e.References.Policy != terms.Policy {
			return ErrInvalidConstraints
		}
		return validate(e)
	}
	selector.Eligible = func(e policy.Evaluation[Request[Capability]], c policy.Candidate[Key, Scope, Descriptor[Capability]]) (policy.Eligibility[Reason], error) {
		hard, err := eligibility(e, c.Descriptor)
		if err != nil || !hard.Allowed {
			return hard, err
		}
		reason := terms.check(c.Descriptor.Estimates.Cost, e.Now)
		return policy.Eligibility[Reason]{Allowed: reason == Eligible, Reason: reason}, nil
	}
	return selector
}

func (terms CostPolicy) valid() bool {
	for _, field := range []string{terms.Policy, terms.Unit, terms.Currency, terms.Source} {
		if strings.TrimSpace(field) == "" {
			return false
		}
	}
	return true
}

func (terms CostPolicy) check(cost *Cost, now time.Time) Reason {
	if cost == nil {
		return CostMissing
	}
	m := cost.Measurement
	switch {
	case !validNumber(cost.Amount) || strings.TrimSpace(cost.Unit) == "" || strings.TrimSpace(cost.Currency) == "" ||
		strings.TrimSpace(m.Identity) == "" || strings.TrimSpace(m.Source) == "" || m.ObservedAt.IsZero() || m.ObservedAt.After(now) || m.ValidUntil.IsZero() || !m.ObservedAt.Before(m.ValidUntil):
		return CostInvalid
	case !now.Before(m.ValidUntil):
		return CostExpired
	case cost.Currency != terms.Currency || cost.Unit != terms.Unit || m.Source != terms.Source:
		return CostIncomparable
	default:
		return Eligible
	}
}
