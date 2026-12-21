package model

import (
	"context"
	"fmt"
	"testing"

	"github.com/skosovsky/routery/policy"
)

func ExampleMinimumCost() {
	// Arrange. Whole-report forecasts from one trusted source, minimum quality 0.8.
	evaluation, candidates := prices()
	selector := MinimumCost[capability, string, string](
		CostPolicy{Policy: "least", Unit: "report", Currency: "USD", Source: "ledger"},
	)
	// Act.
	result, err := selector.Select(context.Background(), evaluation, candidates, priceAffinity{})
	// Assert.
	if err != nil || result.Status != policy.Selected {
		return
	}
	fmt.Println(result.Binding.Branch)
	// Output: two
}

// All charges in this fixture are confirmed, in one unit and currency.
type reportOutcome struct {
	attempts []int
	accepted bool
}

func summarizeReports(reports []reportOutcome) (int, float64, bool) {
	accepted := 0
	total := 0
	for _, report := range reports {
		for _, charge := range report.attempts {
			total += charge
		}
		if report.accepted {
			accepted++
		}
	}
	if accepted == 0 {
		return 0, 0, false
	}
	return accepted, float64(total) / float64(accepted), true
}

func ExampleMinimumCost_observedCharges() {
	// Arrange. The rejected report still incurred a charge.
	observed := []reportOutcome{{[]int{1, 2}, true}, {[]int{3}, false}}
	// Act.
	accepted, average, defined := summarizeReports(observed)
	// Assert.
	if defined {
		fmt.Printf("%d/%d %.0f\n", accepted, len(observed), average)
	}
	// No measured alternative is available, so savings remain unknown.

	// Output: 1/2 6
}

func TestObservedChargesByVariant(t *testing.T) {
	for _, tc := range []struct {
		variant  string
		reports  []reportOutcome
		accepted int
		average  float64
		defined  bool
	}{
		{"measured", []reportOutcome{{[]int{1, 2}, true}, {[]int{3}, false}}, 1, 6, true},
		{"all rejected", []reportOutcome{{[]int{1, 2}, false}, {[]int{3}, false}}, 0, 0, false},
		{"no observations", nil, 0, 0, false},
	} {
		// Act.
		accepted, average, defined := summarizeReports(tc.reports)
		// Assert.
		if accepted != tc.accepted || average != tc.average || defined != tc.defined {
			t.Fatal(tc.variant)
		}
	}
}
