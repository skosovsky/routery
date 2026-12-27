# Migration

## v0.7.3 → v0.8.0

Start with the [release notice](releases/v0.8.0/NOTICE.md) and the
[installation instructions](../README.md). Pin the root and each selected
extension together. The published baseline already includes NewRoundTripper.
The new stream adapter requires the v0.8.0 release. Check the
[consumer handoff](evidence/task15/README.md) before replacing host cleanup.

## Historical changes since v0.5.0

These earlier migrations are retained for callers upgrading from older APIs.

| Previous API/behavior | Caller migration |
| --- | --- |
| Async(kind, reason, payload), BasicAsync(payload, reason) | Handled(kind, reason, payload); use caller async Kind or BasicKindAsync |
| FirstCompleted | FirstSuccessfulPayload; an open stream is a payload, not completed computation |
| ErrTooManyRequests | ErrBulkheadFull |
| Redis CommandExtractor and NewRouteHandler(client, extractor, scan) | CommandInvoker and NewRouteHandler(invoker, scan); similarly remove client from NewStringRouteHandler |
| policy.Dispatch zero,nil for absent selection | Handle Status before dispatch or errors.Is(err, policy.ErrNoSelection) |
| Negative RetryIf/Timeout/gRPC options silently normalized | Fix invalid configuration; zero remains documented default |
| Decision confidence outside finite [0,1] accepted | Normalize valid scores explicitly; handle ErrInvalidConfig / InvalidConfidenceError |
| Slash-joined binding fingerprint | Regenerate stored snapshots/fingerprints; path encoding now preserves boundaries |
| Retry predicates close HTTP response bodies | Return canonical response Lifetime from handlers; executor closes only discarded intermediate bodies |
| Ignored cleanup errors permit another attempt | Handle joined cleanup error and retained partial owner; no next attempt runs |
| OnClose registrations during cleanup execute immediately | Hooks now follow cleanup completion; avoid same-owner recursive Close |
| Empty admission error loses Finish | Supply idempotent Finish even on partial admission error; retain unknown reserve ack pending |
| Quota idempotent repeat can ignore cancelled context | Cancelled waiters return context errors; State remains readable during backend I/O |
| Affinity ineligibility looks like caller eligibility rejection | Read DomainEligible/Rejection separately from caller Reason |
| Evaluation later than context deadline | Callbacks now receive earliest nonzero deadline, including ValidatePinned |
| Mongo write result disappears on error | Inspect nonnil partial payload and original error; IDs/counts do not prove durability/replay permission |

See [API choices](api-choices.md) for every keep/change rationale and the entry-point table.

## v0.5.0: explicit execution policy

This is a clear break. Do not retain compatibility wrappers that restore unsafe
retry, lazy request mutation or automatic stream cancellation. Simple typed
routing remains independent of the optional policy packages.

## RTR-001: selection

Before: mix hard capability/privacy constraints with a weight or threshold and
invoke the highest-scoring endpoint directly.

Now: provide caller-owned `policy.Evaluation`, immutable `policy.Candidate`
descriptors and a `policy.Selector`. Implement `Freeze`, `Eligible` and `Rank`;
only eligible candidates are ranked. Handle `NoEligible` and
`AffinityUnavailable` without invoking a provider. A simple threshold router is
still appropriate when no richer constraints are needed.

Provide separate input, candidate, policy and estimate references. References
are not TTL validation. Before dispatch, pass a mandatory validation callback to
`policy.Dispatch`; use `Selector.ValidatePinned` with the current evaluation clock,
current pinned descriptor and original affinity. A stale rejection requires an
explicit new selection, never replacement inside the freshness callback.

The optional `policy/model` adapter interprets caller capabilities and measured
estimates. Supply task-scoped quality, provenance and validity windows. Required
quality never inherits an optional default. Choose optional estimate policy
explicitly; estimates are neither guaranteed prices nor deadline guarantees.

## RTR-002: execution and repeat ownership

Before: infer replay safety or remote completion from a local error, successful
headers, returned stream handle or absence of visible output.

Now: create one `attempt.Coordinator` for each logical operation and a unique
physical `attempt.Identity` for every actual dispatch. Report explicit phase,
remote outcome and consumer commit facts using `execution.Receipt.Record`.
Buffered output is not committed output. A nil local error does not prove remote
completion. Cancelled or failed attempts may remain unknown and billable.

Use `execution.Boundary` for freshness, admission, dispatch and settlement.
Use `execution.Sequence` as the sole retry owner when classification, replay,
scheduling and explicit next binding are required. Inspect typed decisions;
expected stop/reconcile/defer can have a nil returned error while the provider
error remains in `Failure.Err` and `Trace`. Reconcile unknown outcomes at the host.

Normalize provider hints at the adapter boundary. HTTP callers can use
`RetryAfterHint` with an explicit receipt clock/provenance. Core scheduling
accepts normalized timestamps, not HTTP headers. Honor not-before and scope
cooldown; a hint never supplies replay permission. Defer returns control to the
host and does not create a background job.

Disable hidden SDK retries, account each nested physical dispatch in the shared
coordinator, or explicitly report `NestedAttemptsKnown=false`. Do not claim exact
attempt/usage accounting when nested attempts are invisible.

For parallel requests use `execution.Race` only with replay and duplication
permission, a concurrency bound, a shared attempt budget and an explicit
accepted-result predicate. Keep branch output private until acceptance. The
complete-result profile does not accept an open stream as completion. Early-owned
acceptance is explicit and transfers responsibility for stream validation and
delivery to the host. Preserve loser receipts and late usage; cancellation is
not a refund. A journal snapshot is not a remote-completion barrier.

## RTR-003: quota

Before: treat a local semaphore or observer counter as shared quota admission.

Now: implement the caller-owned atomic `quota.Backend` contract if shared quota
is required. Define trusted scopes, units and estimates yourself. Call
`quota.Admit` for each physical attempt and retain its `Session`. Map the result
to `execution.Admission`; denied/deferred attempts must not dispatch.

Settlement identity remains stable across acknowledgement loss. Send actual
usage with explicit completeness, including overage. Use pending reconciliation
for incomplete or unknown usage; release only with explicit proof of no usage.
Do not release merely because cancellation occurred. Keep streaming concurrency
reservations until completion/close and perform bounded cleanup independently
of the cancelled attempt context. Backoff must not retain a live concurrency
permit from the previous attempt.

Declare fail-closed/fail-open before dispatch. Fail-open explicitly loses the
quota guarantee and is not applicable to unknown reservation acknowledgement.
Handle conflict, incompatible units and expired/unknown handles rather than
silently retrying under a new identity. Durable atomicity, TTL and idempotency
remain the backend owner's responsibility; routery does not provide a ledger.

Executable public-API example: `policy/execution/quota_example_test.go`,
`ExampleBoundary_quotaReconciliation`. It connects host admission/settlement to
Boundary, holds an open stream reservation, preserves unknown usage as Pending,
then reconciles a late complete report with the same settlement identity and
uncapped actual usage. Its backend is deliberately a configured single-reservation
in-memory fixture, not a production/durable quota store.

## RTR-004: affinity and rebuild

Before: fallback by matching an endpoint/model name and reuse opaque continuation
state, or silently drop state when its original endpoint is unavailable.

Now: pass `policy.Affinity` with required/preferred/none strength, trusted scope,
state and compatibility fingerprints, expiry and an explicit compatibility
callback. Required affinity is a hard constraint; unavailable required state
returns `AffinityUnavailable`. Preferred cache locality can be bypassed only by
an eligible candidate and does not guarantee a cache hit or extend TTL.

Never weaken required affinity during pinned validation. Host-authorized rebuild
is a separate transformation: validate trusted scope, reconstruct caller state,
record lineage, create new input/state references, reselect under fresh hard
constraints and dispatch a new physical identity with separate accounting.
Do not put state or credentials into automatic diagnostics. History and state
storage remain host-owned.

Executable public-API example: `policy/execution/affinity_example_test.go`,
`ExampleBoundary_authorizedAffinityRebuild`. It preserves the initial attempt's
usage, returns required-unavailable without another dispatch, rejects missing host
authorization, then rebuilds caller state, updates input references and explicitly
reselects/validates before a new physical attempt. Lineage and each usage charge are
host-owned; this is not a history service or an automatic portability guarantee.

## Correctness breaks

### Sequence authorization and deadlines

Replay is evaluated again after Next, Fresh and admission, and whenever late facts
change before the atomic dispatch authorization. Make it repeatable and idempotent;
perform a consumer reset handshake once in host code and return its evidence,
rather than resetting each time Replay is called. Evidence must remain valid through
the transition. Classify and Schedule run once per failed physical attempt. Changing
between Retry and Fallback after Next is a boundary error, requiring an explicit new
host composition rather than executing an already prepared binding under new policy.

Coordinator.AuthorizeRepeat compares the previous event and changes an allocated
next identity to Dispatched atomically with Update. It returns ErrEventChanged if
host evidence must be refreshed. Already allocated budget is not refunded on denial.
Sequence preserves the prior partial result and failure, and records the new
NotExecuted preflight/settlement in Trace. Facts recorded after authorization remain
visible; they do not promise rollback of an authorized remote action.

Sequence now bounds the attempt context with the effective deadline and transfers
its cancellation to the returned Lifetime. With a real clock, nil DeadlineContext
uses context.WithDeadline. A synthetic clock must provide DeadlineContext in the
same time domain, propagating parent cancellation and deadline expiry. Value
results release their child context on return; resources release it on Close, while
the deadline still applies during consumption. Never pass a historical fixture
timestamp to the wall-clock context constructor.

Settlement callbacks execute outside Receipt's mutex but remain serialized. They
must not reenter the same Receipt. Settlement errors still block new authorization.

### Owned results (BUG-001)

Before: returning a streaming winner cancelled the context needed to read it.

Now: `RouteResult.Lifetime` owns cleanup; `FirstSuccessfulPayload` transfers winner
ownership and cancels/cleans losers. Close the lifetime when finished, including
partial results returned with errors. Generic value results need no lifetime.
For HTTP/object responses the adapter links body close to lifetime close. For
query rows/cursors close the result lifetime, not just the raw handle: the
lifetime also releases wrapper cancellation hooks and held bulkhead permits.
Parent cancellation continues to apply. An opening-only stream interceptor is
not a complete stream-retry protocol; host-owned RPC cancellation and terminal
facts must remain explicit.

### HTTP preparation (BUG-002)

Before:

```go
handler := routerhttp.NewRouteHandler(client, options...)
// Pass a shared request with an unprepared body into parallel branches.
```

Now:

```go
prepared, err := routerhttp.PrepareRequest(request, options...)
if err != nil {
    return err // No transport calls.
}
handler := routerhttp.NewRouteHandler(client)
// Pass prepared to branches; each attempt obtains its own body.
```

`PrepareRequest` performs bounded one-time preparation before fan-out. An
unprepared body without `GetBody` is rejected by the handler, not materialized
lazily. The prepared template is immutable by caller contract. Preparation
consumes/closes the original stream; do not reuse it afterward. A caller-provided
`GetBody` must produce independent readers and be safe for concurrent invocation.

### Unsafe writes (BUG-003)

Before: replayable POST/PATCH bodies could be repeated automatically after 503.

Now: the default retry policy does not allow that repeat. Preserve the failure
and unknown outcome. Opt-in replay needs explicit proven-not-executed or verified
deduplication evidence plus technical body replayability. A header's presence
alone is not evidence. `UnsafeReplay` means insufficient evidence and does not
authorize a repeat. Account every physical attempt separately.

### Cancellation (BUG-004)

Before: zero backoff and permissive predicates could bypass cancellation.

Now: retry/fallback check cancellation before dispatch independently of delay
and predicate. Handle context errors; do not use permissive callbacks to attempt
to revive a cancelled operation. Already-started remote work can still finish.

### Projection ownership

Before: `DispatchAndProject` could return an error or mapped value without a way
to close the canonical partial result. Now: every path returns its shared owner
in `ProjectionMeta.Lifetime`, even if the projector supplied custom metadata.
After consuming or discarding the projected result, call `meta.Lifetime.Close()`
and handle its cleanup error. This also applies when dispatch, projection or error
mapping failed; nil lifetime is safe for plain values. Projectors/error policies
borrow the result and must not create independent ownership of the same resource.

### Canonical result validation

`ValidateRouteResult(result, err)` validates caller-produced results without
invoking a handler or resetting RouteCall metadata. Boundary uses this same core
contract. Abort without error and unknown actions now return `ErrInvalidConfig`
with the original partial payload, match and lifetime. Close that owner even when
validation fails; do not classify this error as a retryable provider failure.
Sequence and Race stop on core config, lifecycle and execution-boundary errors.

### Observation preserves ownership

Logging, Metrics and Tracing no longer replace error results with empty Abort
values. They return the canonical partial payload, existing match and shared
Lifetime, and report canonical validation errors to observer callbacks/spans.
Callers must close the result owner even when the observed handler failed.
Default payload metadata remains shape-only; observation does not prove completion
or release quota/concurrency reservations. Host payload metadata callbacks remain
responsible for what they explicitly publish.

### HTTP timeout ownership

Custom HTTP handlers must attach `RouteResult.Lifetime` for resources and make
`Body.Close` delegate to that same owner. HTTP Timeout now specializes the generic
middleware: it no longer detects bodies or installs a second cancel-on-body-close
wrapper. A result without Lifetime is a value; its timed context is cancelled on
return. Owned partial/error results retain their lifetime until the caller closes
it. `NewRouteHandler` supplies the body/lifetime binding automatically.

## Release and issue closeout

### Explicit tracing projection

Before: `Tracing(tracer, name)` automatically exported error text, Kind/Reason
and route/match fields, and derived an empty name from the route.
Now: `Tracing(tracer, name, nil)` exports only canonical action and bounded failure
status; an empty name is always `routery.handle`. Raw error events are removed.
For additional labels pass an `AttributeProjection[Kind, Reason]` that explicitly
maps `TraceResult` to safe bounded attributes. Do not stringify arbitrary metadata,
copy request-derived Match fields or export raw errors. `routery.action` is reserved
and cannot be overridden by the projection. Explicit names and configured SDK
exporters remain host responsibilities. No two-argument compatibility path exists.

### Release authorization

These API and behavioral changes are substantial: after acceptance and separate
authorization follow the [runbook](release/runbook.md) and use
`make release RELEASE_SOURCE=<verified-sha>`. `make release-patch` is only for a
separately delivered minor fix without substantial contract/behavior changes.
This document does not authorize either command.

Before closing [issue #3](https://github.com/skosovsky/routery/issues/3), attach
verified evidence for every RTR card, the four regressions, full-module gates,
both independent audit reports and the final completeness fraction. No card is
currently deferred. Do not claim acceptance while those artifacts are missing.
Closing and posting require a separate user command.

The author-facing closeout must explicitly link this migration guide and explain
the changes required in caller code: eligibility/ranking and current descriptors;
phase/outcome/commit facts and one retry owner; normalized hints, typed defer and
owned results; an atomic quota port with pending/overage/idempotent settlement;
and required/preferred affinity with trusted scope and authorized rebuild. State
which contracts are host-owned and which checks actually passed. Never describe
unknown remote effects as exactly-once execution or guaranteed zero cost.

## Adapter replay break

The grpc/mongo/redis/kafka/s3 error-only DefaultRetryPolicy APIs and the gRPC
IdempotentMarker/WithIdempotent wrappers are removed. Use IsTransientError for
classification and RetryPolicy with host attempt.Evidence for synchronous repetition,
or execution.Sequence for coordinated retries/reconciliation. Nil evidence denies replay.
gRPC interceptor defaults deny repeats. No request wrapper is required.

S3 PutObject handlers now accept PutRequest with a body-free Input and independent
BodyFactory, or PreparePutRequest with an explicit buffer limit. Kafka producers now
return PublishResult with original indexed message outcomes on partial failures;
synchronous broker acknowledgment is a host precondition. See adapter-replay-contracts.md.

For RetryIf, Fallback and PredicateFallback check HasPayload and Lifetime
independently on failure. A veto, exhausted attempts or cancellation before
discard can leave a partial result for you to close. A failed cleanup retains
that result and reports both errors. After successful discard the executor
owns cleanup. Cancellation then yields an empty abort, including during backoff.
Use errors.Is for both causes. Do not read or close a discarded response
through an embedded StatusError. Success remains success. Chain and table
fallthrough retain the last Next reason without its discarded owner or payload.

## Routing correctness break

The cyclic pairwise prefix comparator is removed. Default order is priority, prefix
group/length on ties, then declaration; LongestPrefixWins places all prefix routes
first by length then priority, with other kinds following by priority/declaration.
Topology fingerprints change format and include nested tables, options, fallback
and decision thresholds. Refresh stored bindings against new topology fingerprints;
there is no automatic rebind or compatibility ordering mode. Optional model quality
with another/missing task is removed before rank, including mismatched defaults.

## Host conformance and observation

Opt-in policy/quota/quotatest accepts unrelated host types and independent-client
fixtures; reports unsupported fault injection separately from passing evidence.
It adds no runtime store or SDK dependency. Logging/metrics Event metadata is raw,
not a redacted serialization format: synchronous callbacks must be bounded, concurrent-safe
and non-panicking, exporting explicit projections. OTel defaults remain private; only
host allowlisted IDs belong in traces, never arbitrary metric labels. Invocation spans
end on return; applications may explicitly create separate lifecycle spans/events.

README now documents retained partial payload/owner on errors. Close canonical owners
even when dispatch failed, then inspect Receipt settlement errors separately and retry
Receipt.Reconcile with stable identity when the host policy permits. Public contracts
for execution authorization, adapter replay and routing topology are the final breaking
APIs from tasks09–11; no legacy wrapper, order mode or implicit rebind is provided.

## Reverse HTTP adapter in v0.8.0

Use response fields instead of pointer identity. NewRoundTripper returns a
shallow copy, even for a sole StatusError. Close the returned Body once on
every path. The handler's cleanup can still refer to its original Body.
Headers and existing trailer maps are shared. Clone before mutating headers
and inspect declared trailers after reading to EOF. After an interrupted
read, close promptly to release Bulkhead capacity.

## Client retry settings

- gRPC 1.86.0. Use `grpc.WithDisableRetry()` when Routery owns configured
  retries. Transparent retries remain possible. Set an opening predicate
  only when the entire operation permits another opening. After success,
  handle `RecvMsg` failures in the consuming protocol. `CloseSend` only
  closes the send side.
- go-redis 9.24.1. Set `MaxRetries: -1` on a standalone Client to disable
  ordinary command retries. For a ClusterClient, set both `MaxRetries: -1`
  and `MaxRedirects: -1` to disable the node and cluster retry loops. Zero
  selects the cluster default. The caller must then handle redirects and
  transient cluster errors. Check Ring and failover settings separately.
  Set `DialerRetries: 1` on the standalone client for one dial per series. A custom
  dialer can still have its own retry loop. Check refused connections and
  the deadline again when upgrading from 9.22. The handler now preserves
  command errors that wrap or join `redis.Nil`. Return a completed command
  or nil from CommandInvoker. If the invocation and the command both fail,
  the handler preserves both causes and skips the scan. Use `errors.Is` for a miss
  and check for cancellation or read failure before falling back.
- S3 1.119.2. Set `Retryer: aws.NopRetryer{}` on the client, prepare a
  fresh reader for each allowed PutObject attempt and supply evidence
  before repeating a write. Close GetObject bodies even after read errors.

See the [local attempt measurements](evidence/task05/README.md).

### Storage retries and partial results

- [MongoDB Driver v2 migration](releases/v0.9.0/NOTICE.md). Use v2.11.0 types and option builders. Set `options.Client().SetRetryReads(false).SetRetryWrites(false)` when the host owns attempts. Any explicit v2 session or active TransactionalRequest vetoes routery retries. Close the Find lifetime before ending the session, even on cancellation or partial failure.
- Kafka writers need `MaxAttempts: 1`, `Async: false` and an acknowledgement mode such as `kafka.RequireAll` for one synchronous writer attempt. Inspect each MessageResult by index before rebuilding a batch. Keep WriterData alive and immutable through Completion even if WriteMessages returned on cancellation.
- Count database/sql driver calls separately. A DB operation can replace a bad connection on driver.ErrBadConn inside one handler invocation. DefaultRetryPolicy refuses transactional failures. Check Rows.Err after iteration and close the result lifetime to return the routing slot.

See the [local adapter checks](evidence/task06/README.md) for the historical v0.8.x decision and observed counts.

### One OpenTelemetry SDK per application

Inject a tracer from the same application-owned provider into flowy and Routery.
Supply that provider to prompty. If metry is present, pass the existing SDK to
`metry.FromSDK`. Closing the borrowing wrapper leaves the SDK usable. The host
flushes and shuts down its provider once after all users and lifetimes finish.

Pass nil to Tracing for the default projection. A custom projection can add
bounded, approved values. It cannot replace `routery.action`. Do not project raw
errors, matches or payloads. Report stream closure and quota reconciliation
in the host after the invocation ends. Keep an independent journal of attempts,
including when the sampler drops every span. Map provider outcomes explicitly
to metry statuses and carry presence separately from token counts.

See [the lifecycle example](../ext/otel/lifecycle_example_test.go) and
[the shared SDK checks](evidence/task07/README.md).

## Prompty stream ownership

Import `github.com/skosovsky/routery/integration/prompty` as `adapter`.
The module targets prompty v0.17.3. The same ownership contract applies to
v0.18.3, where `Stream.Close` also requests cancellation without waiting.
The core and other adapters have no dependency on prompty.

Pass a configured `prompty.Invoker` to `adapter.Execute`. It receives the
original request and route context. On success, the payload is the provider
response. Check `OutcomeCompleted` **before** extracting text. Refusal and
incomplete responses can contain text. On failure, use `errors.As` to
recover the partial response from `*adapter.ExecuteError`. A missing response
without an error or a missing stream produces `adapter.ErrMissingResult`.

Replace a bare stream payload or `NewLifetime(stream.Close)` with
[`adapter.ExecuteStream(invoker, prompty.StreamNative)`](../integration/prompty/example_test.go).
Forward the requested mode explicitly. After success defer
`result.Lifetime.Close()` outside the consumer, even if you might skip reading.
The stream inherits the route deadline and values through a child context.
Choose one consumption path per invocation.

* Range over `result.Payload.Events()`. Iteration starts the source.
  A break or return ends ownership after the iterator unwinds. Check the final
  `Status()` for state, error, stop reason, identity, response outcome and usage.
  The stream begins in `StreamCreated` and enters `StreamRunning` on iteration.
  Terminal states are `StreamCompleted`, `StreamFailed` and `StreamCanceled`.
  A completed stream can carry a refusal or incomplete provider outcome.
  A lazy failure after dispatch cannot trigger Routery's invocation retry.
* Call `result.Payload.Consume(func(open adapter.Open) error { ... })` for a
  synchronous consumer requiring a raw stream. Call `open()` once immediately
  before guardy's ConsumeTextStream, or inside evaly's StreamingTarget.Open.
  Call Open synchronously within the callback. Each consumer needs a fresh
  route invocation. After successful transfer the
  consumer must close the raw stream on every path, including early rejection,
  and may iterate at most once. Never retain the handle, start background
  consumption, or return before cleanup. If Open is never called the adapter
  closes the prepared stream. Consume returns the consumer error. Read Status
  separately even if delivery fails. Application policy controls text release.

Repeated consumption returns `prompty.ErrStreamConsumed`. Use `Cancel()` from
callbacks to signal cancellation. Only call the waiting `Close()` from outside
the iterator, consumer, CloseTransport and lifetime callbacks. Before reading,
Close prevents dispatch. During consumption the bulkhead permit remains held
until the iterator or synchronous callback returns, including deferred cleanup.
A non-cooperative source can hold the permit indefinitely after cancellation.

Prompty's consumer contract assigns stream ownership to Routery in compatible
builds. When updating `examples/host_dispatch` from Routery v0.7.3 to a release
with this adapter, replace the example's local `OwnStream` bridge with the
routed payload and its lifetime. Use `Cancel` inside event handlers.

Run `make test-prompty-consumer` for the isolated consumer checks.
See the [verification results](evidence/task08/README.md).

## Decision diagnostics

Existing tables and external implementations keep `Build` and `Decide`.
When diagnostics are needed, call `builder.BuildInspectable()` and check
its error. Call `decision, path, err := table.DecideWithTrace(input)` once.
Record the path even when the matcher returns an error. Never repeat a
Dispatch to compare rules. See [the offline comparison](routing-contracts.md#compare-rules-without-dispatch)
for deep copies, reason refinement, coverage and selector comparisons.

## Selection diagnostics

Keep `selector.Select(ctx, evaluation, candidates, affinity)` for ordinary
selection. Remove any second call to Rank used to explain the winner.
For diagnostics, use the [single-pass trace](execution-contracts.md#explain-one-selection).

```go
selection, trace, err := selector.SelectWithTrace(ctx, evaluation, candidates, affinity)
if err != nil {
    return err
}
if selection.Status != policy.Selected {
    return policy.ErrNoSelection
}
recordApprovedReason(trace.Winner, trace.Reason)
```

The application owns recordApprovedReason and the mapping of approved
labels. Keep ValidatePinned at the dispatch boundary. Cancellation during
the last ranking callback now stops selection before returning a winner.

## Comparable estimates

Keep RejectOptional for strict snapshot checks. For a policy allowing
unpriced alternatives to be excluded, replace manual negative-price
ranking with [MinimumCost](execution-contracts.md#choose-by-comparable-operation-cost).
Set both policy references to CostPolicy.Policy, update the estimates
revision, and supply a task-specific quality floor. Handle CostMissing,
CostInvalid, CostExpired and CostIncomparable in model.Reason switches.
NoEligible and AffinityUnavailable both prohibit dispatch.
