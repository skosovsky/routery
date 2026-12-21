// Package decisiontest compares host projections offline. Reports retain only
// sample indices. Use stable comparable identifiers and one report per dataset.
package decisiontest

// Observation is a host projection. Reserve the zero ErrorClass for success.
// Status can distinguish multiple no-match states of a selector.
type Observation[Branch, Reason, Class comparable] struct {
	Matched    bool
	Branch     Branch
	Reason     Reason
	Terminal   bool
	ErrorClass Class
	Status     uint64
}

// Report groups sample indices by the fields that changed. A sample may
// contribute to multiple categories. No raw values are retained.
type Report struct {
	Branch, Reason, Terminal, NoMatch, Error, Status []int
}

// Compare appends changes for one pair. Error changes are distinct from misses.
// Only compare branch and terminal metadata between two matches. Reasons
// may also explain a selector returning no eligible candidates.
func Compare[B, R, C comparable](report *Report, index int, left, right Observation[B, R, C]) {
	var success C
	if left.ErrorClass != right.ErrorClass {
		report.Error = append(report.Error, index)
	}
	if left.ErrorClass != success || right.ErrorClass != success {
		return
	}
	if left.Status != right.Status {
		report.Status = append(report.Status, index)
	}
	if left.Reason != right.Reason {
		report.Reason = append(report.Reason, index)
	}
	if left.Matched != right.Matched {
		report.NoMatch = append(report.NoMatch, index)
		return
	}
	if !left.Matched {
		return
	}
	if left.Branch != right.Branch {
		report.Branch = append(report.Branch, index)
	}
	if left.Terminal != right.Terminal {
		report.Terminal = append(report.Terminal, index)
	}
}

// CaseCounts tracks one condition in a fixed table version.
type CaseCounts struct{ Checked, Won, Unvisited int }

// Coverage has one entry per declared condition, in declaration order.
type Coverage []CaseCounts

// Record counts a nonempty visited prefix ending in a match, error or
// exhaustion. Pass the length of the trace and the decision's Matched field.
// An invalid prefix length returns false without changing the counters.
func (c Coverage) Record(visited int, matched bool) bool {
	if visited < 1 || visited > len(c) {
		return false
	}
	for i := range c {
		if i >= visited {
			c[i].Unvisited++
			continue
		}
		c[i].Checked++
	}
	if matched {
		c[visited-1].Won++
	}
	return true
}
