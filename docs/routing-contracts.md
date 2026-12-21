# Deterministic routing and health contracts

Route tables have one stable lexicographic order. Default: descending priority,
then prefix group before other kinds at equal priority, then descending prefix
length inside that group, then declaration order. LongestPrefixWins: all prefix
routes precede the other group, then descending prefix length, descending priority,
declaration order. The other group (exact/decision/predicate/mount) remains ordered
by descending priority then declaration order. Fallback runs after all eligible
routes fall through. These groups remove the cyclic pairwise comparator; no legacy
ordering mode remains. Extreme int priorities use comparison without subtraction.

Built topology fingerprints include framed typed static keys, priorities, IDs,
matcher kind, decision confidence, relative classifier memoization groups, built decision-table actions/reasons/terminal flags, sorted route order, recursive mount topology,
fallback presence and routing options. Opaque host DecisionTable implementations, matcher/handler function identity and mutable
caller descriptors are excluded. Hash is not proof of arbitrary code behavior.
Pointer/channel keys include process identity; use stable value keys for portable
fingerprints. Build freezes options and recursively compiles children; compiled
tables retain no mutable builder. Registry atomically publishes new snapshots and
never rewrites an old snapshot. Host binding revision/freshness must use the current
topology fingerprint explicitly; no automatic rebind is added.

Circuit breaker admissions carry a generation plus probe ownership. State transitions
invalidate previous admissions; old completion cannot change a new probe. Exactly one
half-open probe runs. Success closes it; classified failure opens it; cancellation or
excluded errors release the probe and leave half-open for another trial. Classifiers
run once per failed invocation outside the mutex. Handler return measures local health,
not terminal remote health of an open stream. Cancellation never counts as a failure.

Optional model quality and defaults reach ranking only for the nonempty current Task,
with valid measurement provenance/freshness. Defaults never satisfy mandatory quality.
A stale mandatory descriptor still fails the whole selection; ranking weights and
external evaluation/datasets remain host-owned.

## Task13 validation and identity

Decision thresholds and classifier confidence use the finite domain [0,1], inclusive.
Build rejects malformed thresholds with ErrInvalidConfig; dispatch rejects malformed
classifier confidence with InvalidConfidenceError before executing a route, even if
Matched is false or the key differs. Mount uses builder-identity ancestry detection:
cycles return ErrInvalidConfig with the route path; shared acyclic subtrees remain legal.

Binding fingerprints frame the path segment count and each segment independently.
Slash-containing RouteIDs are valid. Stored fingerprints from the earlier encoding
must be regenerated; a fingerprint is not a business identifier or code-behavior proof.

A panic in a half-open handler or failure classifier releases its probe admission and
propagates. Later calls can probe again; no artificial success/failure is recorded.

## Compare rules without dispatch

Run the [executable example](../decision_compare_test.go) with
`go test -run ExampleDecisionTable_compare .`. Call Decide once per version
on independent deep copies of the same sample. Dispatch runs handlers and
may repeat an effect. The host must keep predicates pure, clone all mutable
references and project identifiers into stable comparable values. Compare
Matched, Action, Reason, Terminal and a bounded application error class.
Repeat the comparison after application-specific reason refinement using the
same recorded outcomes. A changed index alone says nothing about behavior.

Build remains the ordinary path, including for host tables implementing only
Decide. For one-pass diagnostics use BuildInspectable and DecideWithTrace
instead of Decide. The path lists zero-based indices local to this version
and miss, match or error for each visited case. The first error takes
precedence over a simultaneous match. Both error and match end evaluation,
even with Terminal false. Treat later cases as unvisited. Keep raw errors,
messages and host identifiers out of reports.

Use [decisiontest](../decisiontest/compare.go) in CI with one Report per
ordered sample. Compare two Observation values at each sample index. Use
the zero error class for success. A change of error class is counted
separately and suppresses comparison of unreliable fields. On success,
compare status and reasons even for no eligible candidate. A transition
between match and miss goes into NoMatch. Compare branch and terminal
only between matches. A report contains only index lists with fixed field
names. Count each list separately, since one sample may contribute to many.

For coverage, allocate a separate Coverage slice of the declared case
count for each version. Record the path length and Matched on every call,
including matcher errors. See the [four flag pairs](../decisiontest/compare_test.go).
For [selector comparisons](../decisiontest/selector_test.go) hold input,
candidate order, fact revisions, clock, deadline, seed and affinity fixed.
Give each policy a distinct revision. Project the selected key, status and
reasons keyed by stable candidate identity. Do not compare the policy
revision itself as behavior. Run `go test . ./decisiontest` locally.
