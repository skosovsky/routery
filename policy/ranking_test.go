package policy

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skosovsky/routery"
)

type rankCandidate = Candidate[string, string, float64]
type rankEvaluation = Evaluation[string]
type rankAffinity = Affinity[string, string, float64]
type rankSelector = Selector[string, string, string, float64, string]

func rankFixture() (rankSelector, rankEvaluation, []rankCandidate) {
	selector := rankSelector{
		Freeze: func(value float64) float64 { return value },
		Eligible: func(_ rankEvaluation, c rankCandidate) (Eligibility[string], error) {
			return Eligibility[string]{Allowed: c.Key != "blocked", Reason: "secret"}, nil
		},
		Rank: func(_ rankEvaluation, c rankCandidate) (float64, error) { return c.Descriptor, nil },
	}
	e := rankEvaluation{
		Now:        time.Unix(100, 0),
		Input:      "secret",
		References: References{Input: "secret", Candidates: "secret", Policy: "secret"},
	}
	candidates := []rankCandidate{
		{Key: "secret", Scope: "secret", Route: "secret", Fingerprint: "secret", Descriptor: 1},
		{Key: "other", Scope: "secret", Route: "second", Fingerprint: "other", Descriptor: 9},
	}
	return selector, e, candidates
}

func BenchmarkOrdinaryRank(b *testing.B) {
	selector, e, c := rankFixture()
	ctx := b.Context()
	b.ReportAllocs()
	for b.Loop() {
		result, err := selector.Select(ctx, e, c, rankAffinity{})
		if err != nil || result.Status != Selected {
			b.Fatal("no winner")
		}
	}
}

func TestLastRankCancellation(t *testing.T) {
	// Arrange.
	selector, e, c := rankFixture()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	selector.Rank = func(_ rankEvaluation, item rankCandidate) (float64, error) {
		if item.Key == "other" {
			cancel()
		}
		return item.Descriptor, nil
	}
	// Act.
	result, err := selector.Select(ctx, e, c, rankAffinity{})
	// Assert.
	if err == nil || result.Status == Selected {
		t.Fatal("last callback canceled but selection succeeded")
	}
}

func BenchmarkTracedRank(b *testing.B) {
	selector, e, c := rankFixture()
	ctx := b.Context()
	b.ReportAllocs()
	for b.Loop() {
		result, trace, err := selector.SelectWithTrace(ctx, e, c, rankAffinity{})
		if err != nil || result.Status != Selected || trace.Winner != 1 {
			b.Fatal("no winner")
		}
	}
}

func TestWinnerExplanation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		scores []float64
		prefer bool
		winner int
		reason WinReason
	}{
		{"ordinary", []float64{1, 9}, false, 1, HigherScore},
		{"preferred", []float64{1, 9}, true, 0, PreferredWinner},
		{"equal", []float64{0, 0}, false, 0, EarlierDeclaration},
		{"late tie", []float64{1, 9, 9}, false, 1, EarlierDeclaration},
		{"new leader", []float64{1, 1, 9}, false, 2, HigherScore},
		{"only", []float64{0}, false, 0, SoleEligible},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			selector, e, c := rankFixture()
			c = append(c, rankCandidate{Key: "third", Route: "third", Scope: "secret", Fingerprint: "secret"})[:len(tc.scores)]
			for i, score := range tc.scores {
				c[i].Descriptor = score
			}
			affinity := rankAffinity{}
			if tc.prefer {
				affinity = rankAffinity{
					Strength:     Preferred,
					Key:          c[0].Key,
					Scope:        "secret",
					TrustedScope: "secret",
					ScopePresent: true,
					Expires:      e.Now.Add(time.Minute),
				}
			}
			calls := map[string]int{}
			selector.Rank = func(_ rankEvaluation, item rankCandidate) (float64, error) {
				calls[item.Key]++
				return item.Descriptor, nil
			}
			// Act.
			ordinary, err := selector.Select(t.Context(), e, c, affinity)
			traced, trace, traceErr := selector.SelectWithTrace(t.Context(), e, c, affinity)
			_, again, againErr := selector.SelectWithTrace(t.Context(), e, c, affinity)
			// Assert.
			if err != nil || traceErr != nil || againErr != nil || !reflect.DeepEqual(ordinary, traced) ||
				!reflect.DeepEqual(trace, again) {
				t.Fatal("selection drift")
			}
			if trace.Winner != tc.winner || trace.Reason != tc.reason || traced.Binding.Branch != c[tc.winner].Key ||
				strings.Contains(fmt.Sprintf("%+v", trace), "secret") {
				t.Fatal("wrong or unsafe explanation")
			}
			assertRankRows(t, trace, c, calls, tc.prefer)
		})
	}
}

func TestRankExclusions(t *testing.T) {
	// Arrange.
	selector, e, c := rankFixture()
	c[0].Key = "blocked"
	calls, sends := 0, 0
	selector.Rank = func(rankEvaluation, rankCandidate) (float64, error) { calls++; return 0, nil }
	affinity := rankAffinity{
		Strength:         Required,
		Scope:            "secret",
		TrustedScope:     "secret",
		ScopePresent:     true,
		Key:              "absent",
		Fingerprint:      "secret",
		StateFingerprint: "secret",
		Compatible:       func(rankCandidate) bool { return true },
	}
	// Act.
	selection, trace, err := selector.SelectWithTrace(t.Context(), e, c, affinity)
	_, dispatchErr := Dispatch(
		t.Context(),
		e.Input,
		selection,
		e.References,
		nil,
		func(context.Context, string, routery.RouteBinding[string, rankCandidate]) (int, error) {
			sends++
			return 0, nil
		},
	)
	affinity.TrustedScope = "other"
	_, invalid, scopeErr := selector.SelectWithTrace(t.Context(), e, c, affinity)
	// Assert.
	want := []RankRow{{Index: 0, Rejection: DomainRejected}, {Index: 1, Rejection: AffinityRejected}}
	if err != nil || selection.Status != AffinityUnavailable || trace.Reason != NoWinner || trace.Winner != -1 ||
		!slices.Equal(trace.Rows, want) {
		t.Fatal("wrong exclusions")
	}
	if sends != 0 || calls != 0 || !errors.Is(dispatchErr, ErrNoSelection) || !errors.Is(scopeErr, ErrAffinityScope) ||
		invalid.Reason != SelectionFailed {
		t.Fatal("invalid dispatch")
	}
}

func TestFailedRanking(t *testing.T) {
	failure := errors.New("secret callback")
	for _, tc := range []struct {
		name           string
		score          float64
		callback, want error
	}{
		{"nan", math.NaN(), nil, ErrInvalidSelection}, {"positive infinity", math.Inf(1), nil, ErrInvalidSelection}, {"negative infinity", math.Inf(-1), nil, ErrInvalidSelection}, {"error", 0, failure, failure}, {"cancel", 0, nil, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			selector, e, c := rankFixture()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			selector.Rank = func(_ rankEvaluation, item rankCandidate) (float64, error) {
				if item.Key == "secret" {
					return 1, nil
				}
				if tc.name == "cancel" {
					cancel()
				}
				return tc.score, tc.callback
			}
			// Act.
			result, trace, err := selector.SelectWithTrace(ctx, e, c, rankAffinity{})
			// Assert.
			if !errors.Is(err, tc.want) || result.Status == Selected || trace.Winner != -1 ||
				trace.Reason != SelectionFailed ||
				trace.Rows != nil {
				t.Fatal("invalid failure projection")
			}
		})
	}
}

func assertRankRows(t *testing.T, trace SelectionTrace, c []rankCandidate, calls map[string]int, prefer bool) {
	t.Helper()
	if len(trace.Rows) != len(c) {
		t.Fatal("incomplete trace")
	}
	for i, item := range c {
		want := RankRow{Index: i, Score: item.Descriptor, HasScore: true, Preferred: prefer && i == 0}
		if trace.Rows[i] != want || calls[item.Key] != 3 {
			t.Fatal("rank repeated or lost")
		}
	}
}
