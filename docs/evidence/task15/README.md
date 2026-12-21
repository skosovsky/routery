# Installed consumers

Go 1.27.5, GOWORK=off, no consumer replacements. The baseline uses published
v0.7.3 modules. The local candidate version v0.8.0-rc.15 identifies synthetic
archives only. It is not a tag. These local tests make no claim about live
services, model calls or production migrations.

## Release modules

Run `make test-e2e`. The [installed consumer](../../../internal/infratest/consumer_e2e_test.go)
uses separate fresh caches, a public proxy for the baseline and a file proxy
for the candidate. An independent preload fetches third-party pins and graph
metadata. Removing the local integration/prompty zip must break resolution.
Each candidate .info, .mod and .zip is compared with the prepared file.
The root and ext/{grpc,http,kafka,mongo,otel,redis,s3,sql} must occur both
in the graph and as compiled packages in each profile. integration/prompty
has that requirement only on the candidate. The root and policy runtime
closure is checked separately for external imports.

The README program prints `answer local hello`. The caller-types example
round-trips WorkID 101 and accepts size 2. The [installed tests](../../../internal/infratest/testdata/installed)
exercise dispatch and ownership under the race detector with bounded waits.

| Probe | Published | Candidate |
| --- | --- | --- |
| Direct POST receiving 503 | 1 POST | 1 POST |
| POST followed by failed GET | 2 POST, 2 GET | 1 POST, 1 GET |
| 307 and 308, inner and outer client | Two sends unless both stop redirects | Same |
| GET read after return | Unexpected EOF, recursive cleanup still blocked after one second | Unexpected EOF, cleanup returns, one Close |
| Cancellation during discard | Closed payload and Lifetime retained | Neither retained |
| OTel Tracing | One ended span | One ended span |
| Lazy stream under Bulkhead(1) | Adapter unavailable | Early Close starts no source, second call emits finish and terminal from one source |

These are selected boundary checks. The dedicated HTTP, cancellation,
tracing, stream and retry-budget suites exercise the broader contracts.

## Example owner handoff

The following are tests of copies of the current example sources with
historical Routery pins restored where needed. They do not reconstruct
historical example source trees. Only test manifests changed. After removing
development replacements, the host copy uses published Prompty, adapter/openai
and integration/toolsy v0.18.0 to resolve the local v0.0.0 bridge. The
resiliency copy uses Toolsy and toolkits/httptool v0.21.0.

* **Prompty owner** — `examples/host_dispatch` passed 17 top-level tests each
  with Routery v0.7.0 (audit), v0.7.3 (current pin) and the candidate.
  The existing `lifecycle.go` uses `routery.NewLifetime` and waits for a
  host completion channel. No call change is required for this build.
  After release, add `rp "github.com/skosovsky/routery/integration/prompty"`
  alongside `"github.com/skosovsky/routery"` at v0.8.0. Move ownership to
  `result, err := routery.InvokeRouteHandler(ctx, req, rp.ExecuteStream(invoker, prompty.StreamNative))`.
  Check the error, defer `result.Lifetime.Close()`, replace `OwnStream` and
  `owner.Consume(onEvent)` with `for event, err := range result.Payload.Events() { onEvent(event, err) }`.
  Use `result.Payload.Cancel()` inside callbacks. Remove the extra join channel.
  Retest early Close and active unwind. This follow-up is agreed for after release.
* **Toolsy owner** — `examples/resiliency` passed TestWrappedRouteResultContract
  with v0.4.0 and the candidate. Upgrade `github.com/skosovsky/routery` to
  v0.8.0 after release. Keep the same import, `FromFunc`, `ApplyRoute`,
  `Timeout`, `RetryIf`, `Bulkhead`, `NewRouteCall` and the ActionStop and
  HasPayload checks. No import or call rewrite is required. Keep a single
  retry owner for the wrapped GET. No live HTTP request is covered.

## December 18 compatibility audit

For each scratch copy run `go mod tidy`, `go mod tidy -diff`, `go mod verify`,
`go list -mod=readonly -m all`, `go list -mod=readonly -deps -test ./...`,
`go build -mod=readonly ./...` and `go test -mod=readonly -race -count=1 -timeout=120s -v ./...`.
Change only the Routery pins and Go directive before candidate tidy.
Compare sorted passing names against the original test.log or contracts/tags.log.

| Profile | Selected modules | Compiled modules | Routery paths in both | Passed |
| --- | ---: | ---: | --- | ---: |
| base-nine | 50 | 33 | root | 12 |
| candidate-nine | 50 | 33 | root | 12 |
| base-kosmify | 52 | 34 | root | 12 |
| candidate-kosmify | 52 | 34 | root | 12 |
| base-latest | 52 | 34 | root | 12 |
| candidate-latest | 52 | 34 | root | 12 |
| base-runtime | 126 | 62 | root, /ext/http, /ext/otel | 12 |
| candidate-runtime | 127 | 62 | root, /ext/http, /ext/otel | 12 |
| base-contracts | 64 | 44 | root, /ext/otel | 44 |
| candidate-contracts | 65 | 44 | root, /ext/otel | 44 |

Counts exclude the consumer itself. Each path listed appeared at the expected
version in both the selected graph and compiled test dependencies. The
runtime and contracts graphs select OpenTelemetry v1.48.0 instead of v1.47.0
through ext/otel. No test names, calls or expectations changed.

### Report subtests

Every name below passed in each of nine, kosmify, latest and runtime on
both snapshots. All four use blank imports only. The successful row
`wages:oct:r3` contributes −2000 kopecks to a total change of +3000.
Incorrect signs, false sources, refusal, incomplete output and cancellation
prevent delivery. In a separate copy of latest, removing the host's
`errors.Join(err, ctx.Err())` normalization caused both cancel cases to fail
with `checkpointer is required` under both default and skip-on-save-error
policies on both snapshots. This control concerns Flowy.

- `TestReport/cancel_before_dispatch`
- `TestReport/cancel_before_release`
- `TestReport/false_source`
- `TestReport/incomplete`
- `TestReport/missing_row`
- `TestReport/ok`
- `TestReport/outside_period`
- `TestReport/outside_view`
- `TestReport/refusal`
- `TestReport/second_call`
- `TestReport/truncated`
- `TestReport/wrong_sign`

### Contract tests

The original 44 top-level names matched on both snapshots, including one
executable example. The final column identifies direct Routery usage.
The raw Prompty Close case intentionally demonstrates premature release
without the host join. The new adapter is exercised separately.

| Name | Published | Candidate | Routery calls |
| --- | --- | --- | --- |
| `Example_evalyPromptyRun` | pass | pass | — |
| `TestAdmissionRejectsUnusableResponseBeforeTools` | pass | pass | — |
| `TestBYOTRequiresExplicitHistoryBridge` | pass | pass | — |
| `TestBatchValidationAndCancellation` | pass | pass | — |
| `TestBusinessFailureExplicitMapping` | pass | pass | — |
| `TestCanonicalGuardToToolsy` | pass | pass | — |
| `TestCanonicalRecallProjectedRagyContextyForget` | pass | pass | — |
| `TestCompileBridgeToolRoundOwnershipCancel` | pass | pass | — |
| `TestContextyCompileHostMaterialization` | pass | pass | — |
| `TestContextyRemoveHostMappedMemoryArtifact` | pass | pass | — |
| `TestDeveloperRoleCompile` | pass | pass | — |
| `TestDeveloperRoleOutputPolicyBoundary` | pass | pass | — |
| `TestEvalBudgetUnknownRetention` | pass | pass | — |
| `TestFinalSchemaAfterMutation` | pass | pass | — |
| `TestFinalTokenBudgetPresence` | pass | pass | — |
| `TestFlowRouterPromptyToolsyConcurrentRuns` | pass | pass | InvokeRouteHandler, Handled |
| `TestFlowyReconcilesCommittedToolsyOutcomeAfterLostDelivery` | pass | pass | — |
| `TestHostAwaitedStreamCleanupRetainsRouterPermit` | pass | pass | Bulkhead, NewLifetime with host join |
| `TestHostOwnedDispatchPreservesIdentityAndStopsControl` | pass | pass | — |
| `TestJudgePortSeparatesTrustedInstructions` | pass | pass | — |
| `TestMappedFaultRetainsCauseAndBlocks` | pass | pass | — |
| `TestMemyProjectionEnvelopeToContexty` | pass | pass | — |
| `TestNaiveBinderLosesGuardFailure` | pass | pass | — |
| `TestOneShotHelperRetainsPauseErrorButDoesNotStopBatch` | pass | pass | — |
| `TestOpaqueProviderWireCheckpoint` | pass | pass | — |
| `TestPauseDoesNotStopNextTool` | pass | pass | — |
| `TestPortLosesCallID` | pass | pass | — |
| `TestPresenceMappingAndOutcomePolicy` | pass | pass | — |
| `TestPromptyCloseAloneDoesNotHoldRouterBulkheadThroughUnwind` | pass | pass | Bulkhead, NewLifetime with raw Close |
| `TestPromptyWholeResponseRelease` | pass | pass | — |
| `TestRagyArtifactToContexty` | pass | pass | — |
| `TestRagyToMemyScopedBoundedCancellation` | pass | pass | — |
| `TestRankOnlyVersusObservedZero` | pass | pass | — |
| `TestReasoningHasNoDirectSemanticPart` | pass | pass | — |
| `TestRoutedTextReleaseRequiresOutcome` | pass | pass | InvokeRouteHandler, BasicHandled |
| `TestRouterRetryDoesNotReplayLazyStreamFailure` | pass | pass | RetryIf, NewLifetime |
| `TestRouterTimeoutPromptyStreamOwnership` | pass | pass | Timeout with and without Lifetime |
| `TestSchemaNumberRoundtrip` | pass | pass | — |
| `TestScopeDerivedFromNilSubsetCanAdmitWrite` | pass | pass | — |
| `TestSecondTurnExecutionPersistence` | pass | pass | — |
| `TestSharedSDKTraceComposition` | pass | pass | Tracing, InvokeRouteHandler |
| `TestStreamFinalToHistory` | pass | pass | — |
| `TestToolkitsCompileSameGraph` | pass | pass | — |
| `TestUnknownToolScopeFailsBeforeEffects` | pass | pass | — |
