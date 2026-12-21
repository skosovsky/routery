package execution

import (
	"errors"
	"math"
	"testing"
)

func TestHostIterationSettlement(t *testing.T) {
	for _, tc := range []struct {
		name       string
		second     int
		unit       string
		want, over uint64
	}{
		{"both", 4, "units", 7, 0}, {"missing", -1, "units", 10, 0}, {"excess", 9, "units", 12, 2}, {"wide", math.MaxInt, "units", math.MaxInt + 3, math.MaxInt - 7}, {"foreign", 4, "bytes", 10, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := new(modelLedger)
			report := modelReport{
				total:      3 + uint64(max(tc.second, 0)),
				iterations: [2]modelFact{{"A", "units", 3, true}, {"B", tc.unit, max(tc.second, 0), tc.second >= 0}},
			}
			// Act.
			err := h.invoke(false, 10, func(request modelRequest) modelReport {
				if h.held != 10 || request.fallbacks != "default" {
					t.Fatal("dispatch without bound")
				}
				return report
			})
			// Assert.
			if err != nil || h.calls != 1 || h.held != tc.want || h.excess != tc.over ||
				h.pending != (tc.name != "both") {
				t.Fatalf("ledger=%+v err=%v", h, err)
			}
			before := *h
			if err = h.confirm("operation/attempt", report); err != nil || before != *h {
				t.Fatal("duplicate changed ledger")
			}
			report.iterations[0].amount++
			if !errors.Is(h.confirm("operation/attempt", report), errConflict) || before != *h {
				t.Fatal("conflict changed ledger")
			}
		})
	}
}

func TestStrictBudgetRejectsServerFallback(t *testing.T) {
	for _, strict := range []bool{true, false} {
		// Arrange.
		h := new(modelLedger)
		bound := 10
		if !strict {
			bound = 0
		}
		// Act.
		err := h.invoke(
			strict,
			bound,
			func(modelRequest) modelReport { t.Fatal("opaque dispatch"); return modelReport{} },
		)
		// Assert.
		if err == nil || h.calls != 0 || h.held != 0 {
			t.Fatal("unbounded fallback admitted")
		}
	}
}

// Synthetic host-only projection of two usage.iterations in a final report.
type modelRequest struct{ fallbacks string }
type modelFact struct {
	executor, unit string
	amount         int
	known          bool
}
type modelReport struct {
	total      uint64
	iterations [2]modelFact
}
type modelLedger struct {
	calls        int
	held, excess uint64
	pending      bool
	id           string
	facts        modelReport
}

var errConflict = errors.New("conflicting settlement")

func (h *modelLedger) invoke(strict bool, bound int, send func(modelRequest) modelReport) error {
	if strict || bound <= 0 || h.calls != 0 {
		return errors.New("server fallback not authorized")
	}
	h.held, h.pending = uint64(bound), true
	h.calls++
	return h.confirm("operation/attempt", send(modelRequest{fallbacks: "default"}))
}

func (h *modelLedger) confirm(id string, report modelReport) error {
	if h.id != "" {
		if h.id != id || h.facts != report {
			return errConflict
		}
		return nil
	}
	h.id, h.facts = id, report
	// Two nonnegative int values always fit in uint64 together.
	var sum uint64
	complete := true
	for _, fact := range report.iterations {
		if !fact.known || fact.unit != "units" || fact.executor == "" || fact.amount < 0 {
			complete = false
			continue
		}
		sum += uint64(fact.amount)
	}
	if sum > h.held {
		h.excess = sum - h.held
	}
	if complete || sum > h.held {
		h.held = sum
	}
	h.pending = !complete || h.excess > 0
	return nil
}

func TestPartialOverrun(t *testing.T) {
	for _, i := range []int{0, 1} {
		// Arrange.
		h := new(modelLedger)
		report := modelReport{}
		report.iterations[i] = modelFact{"A", "units", 12, true}
		// Act.
		err := h.invoke(false, 10, func(modelRequest) modelReport { return report })
		// Assert.
		if err != nil || !h.pending || h.held != 12 || h.excess != 2 {
			t.Fatalf("iteration=%d ledger=%+v err=%v", i, h, err)
		}
	}
}
