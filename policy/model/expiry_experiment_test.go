package model

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/skosovsky/routery/policy"
)

// Rebuild all facts with a new revision at each boundary. In the isolated
// scenario only the named fact retains its original observation and expiry.
func expirySnapshot(seconds int, refresh bool) (priceEvaluation, []priced) {
	e, all := prices()
	c := all[1:]
	start := e.Now
	e.Now = start.Add(time.Duration(seconds) * time.Second)
	revision := fmt.Sprintf("facts-%d-%t", seconds, refresh)
	e.References.Estimates, e.References.Candidates = revision, revision
	for i := range c {
		item := &c[i]
		item.Fingerprint = item.Key + revision
		item.Descriptor.FreshUntil = e.Now.Add(time.Hour)
		facts := &item.Descriptor.Estimates
		measurement := Measurement{
			Identity:   item.Fingerprint,
			Source:     "ledger",
			ObservedAt: e.Now,
			ValidUntil: e.Now.Add(time.Minute),
			Samples:    100,
			Window:     time.Minute,
		}
		facts.Cost.Measurement = measurement
		facts.Quality.Measurement = measurement
		facts.Performance = make(map[Metric]Performance)
		facts.Performance[FirstFragment] = Performance{
			Value:       100,
			Unit:        "ms",
			Percentile:  95,
			CacheRegime: "cold",
			Measurement: measurement,
		}
	}
	if !refresh {
		old := Measurement{
			Identity:   "initial",
			Source:     "ledger",
			ObservedAt: start,
			ValidUntil: e.Now,
			Samples:    100,
			Window:     time.Minute,
		}
		switch seconds {
		case 5:
			c[0].Descriptor.Estimates.Cost.Measurement = old
		case 10:
			metrics := c[0].Descriptor.Estimates.Performance
			v := metrics[FirstFragment]
			v.Measurement = old
			metrics[FirstFragment] = v
		case 15:
			c[1].Descriptor.FreshUntil = e.Now
		}
	}
	return e, c
}

type observationCounts struct{ invalid, aborted, excluded int }

func experimentSelector(
	t *testing.T,
	mode string,
	counts *observationCounts,
) policy.Selector[Request[capability], string, string, Descriptor[capability], Reason] {
	t.Helper()
	if mode == "least" {
		return MinimumCost[capability, string, string](declaredPrices())
	}
	optional := IgnoreOptional
	if mode == "strict" {
		optional = RejectOptional
	}
	return Selector(
		Config{Policy: mode, Optional: optional, RequireCost: true, RequirePerformance: []Metric{FirstFragment}},
		func(e priceEvaluation, c priced) (float64, error) {
			facts := c.Descriptor.Estimates
			if facts.Cost != nil && !validCost(facts.Cost, e.Now) {
				counts.invalid++
			}
			if v, ok := facts.Performance[FirstFragment]; ok && !validPerformance(v, e.Now) {
				counts.invalid++
			}
			// This baseline ranks by declaration order, consuming neither preference.
			return 1, nil
		},
	)
}

func expiryRun(t *testing.T, seconds int, mode string, refresh bool) observationCounts {
	t.Helper()
	// Arrange.
	e, c := expirySnapshot(seconds, refresh)
	e.Input.Policy, e.References.Policy = mode, mode
	var counts observationCounts
	selector := experimentSelector(t, mode, &counts)
	// Act.
	selection, err := selector.Select(t.Context(), e, c, priceAffinity{})
	// Assert.
	var want error
	if !refresh && seconds == 15 {
		want = ErrStaleDescriptor
	} else if !refresh && mode == "strict" {
		want = ErrEstimateUnavailable
	}
	if !errors.Is(err, want) {
		t.Fatalf("boundary=%d policy=%s err=%v", seconds, mode, err)
	}
	if err != nil {
		counts.aborted++
		if selection.Status == policy.Selected {
			counts.invalid++
		}
		return counts
	}
	for _, item := range selection.Explanation {
		if !item.Eligible {
			counts.excluded++
		}
	}
	winner := "two"
	if mode == "least" && !refresh && seconds == 5 {
		winner = "three"
		if selection.Explanation[0].Reason != CostExpired {
			t.Fatal("wrong cost rejection")
		}
	}
	if selection.Status != policy.Selected || selection.Binding.Branch != winner {
		counts.invalid++
	}
	return counts
}

func TestIndependentExpiry(t *testing.T) {
	for _, mode := range []string{"ignore", "strict", "least"} {
		for _, refresh := range []bool{false, true} {
			// Arrange.
			var totals observationCounts
			// Act.
			for _, seconds := range []int{5, 10, 15} {
				observed := expiryRun(t, seconds, mode, refresh)
				t.Logf("mode=%s refresh=%t seconds=%d counts=%+v", mode, refresh, seconds, observed)
				totals.invalid += observed.invalid
				totals.aborted += observed.aborted
				totals.excluded += observed.excluded
			}
			// Assert.
			want := observationCounts{}
			if !refresh {
				want = map[string]observationCounts{"ignore": {aborted: 1}, "strict": {aborted: 3}, "least": {aborted: 1, excluded: 1}}[mode]
			}
			if totals != want {
				t.Fatalf("mode=%s refresh=%t totals=%+v", mode, refresh, totals)
			}
		}
	}
}
