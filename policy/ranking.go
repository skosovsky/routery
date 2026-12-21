package policy

import "context"

// WinReason explains the decisive comparison among eligible candidates.
type WinReason uint8

const (
	SelectionFailed WinReason = iota
	NoWinner
	SoleEligible
	PreferredWinner
	HigherScore
	EarlierDeclaration
)

// RankRow is a positional observation with no caller-owned identifiers.
// Score is meaningful only when HasScore is true.
type RankRow struct {
	Index     int
	Rejection RejectionStage
	HasScore  bool
	Score     float64
	Preferred bool
}

// SelectionTrace belongs to one frozen list. Winner is -1 without a winner.
// Publish scores only when the application permits their disclosure.
type SelectionTrace struct {
	Rows   []RankRow
	Winner int
	Reason WinReason
}

// SelectWithTrace explains the same pass as Select. On error the trace
// contains no rows and the error remains separate from the diagnostic.
func (selector Selector[Input, Key, Scope, Descriptor, Reason]) SelectWithTrace(
	ctx context.Context,
	evaluation Evaluation[Input],
	candidates []Candidate[Key, Scope, Descriptor],
	affinity Affinity[Key, Scope, Descriptor],
) (Selection[Key, Scope, Descriptor, Reason], SelectionTrace, error) {
	trace := SelectionTrace{Winner: -1, Reason: NoWinner, Rows: nil}
	result, err := selector.selectCandidate(ctx, evaluation, candidates, affinity, &trace)
	if err != nil {
		trace = SelectionTrace{Winner: -1, Reason: SelectionFailed, Rows: nil}
	}
	return result, trace, err
}

// record compares only the current leader and the new score. A new leader
// discards earlier ties. Exactly one key can match an active preference.
func (trace *SelectionTrace) record(index int, score float64, preferred, won bool) {
	trace.Rows[index] = RankRow{
		Index:     index,
		HasScore:  true,
		Score:     score,
		Preferred: preferred,
		Rejection: NotRejected,
	}
	previous := trace.Winner
	if won {
		trace.Winner = index
	}
	switch {
	case previous < 0:
		trace.Reason = SoleEligible
	case trace.Rows[trace.Winner].Preferred:
		trace.Reason = PreferredWinner
	case won:
		trace.Reason = HigherScore
	case score == trace.Rows[previous].Score:
		trace.Reason = EarlierDeclaration
	case trace.Reason == SoleEligible:
		trace.Reason = HigherScore
	}
}
