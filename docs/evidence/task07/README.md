# OpenTelemetry invocation and lifetime checks

Go 1.27.5, darwin/arm64. The [selection table](dependencies.tsv) compares the
24 original ext/otel graph entries from task 04 and new paths. A dash means
the module was absent. Standalone gRPC v1.84.0 selected OTel 1.44.0. Upgrading
gRPC to v1.86.0 selected 1.47.0. Combining that adapter with ext/otel in an
isolated consumer selected 1.48.0 for the API, SDK, trace, metric, log and
sdk/metric, auto/sdk 1.2.2 and x/sys 0.51.0. The standalone adapter selects
go.yaml.in/yaml/v3 3.0.6. go-internal and gopkg.in/yaml.v3 left its graph.
The consumer still selects them at 1.16.0 and 3.0.1 respectively.

## Host composition

The six observation-evals checks ran first against published modules with
Routery v0.7.3 and then against local archives of the core, ext/otel and
ext/grpc. The local version label v0.8.0-rc.7.6 identifies only this experiment.
Both used flowy 0.14.3, prompty 0.17.3, metry 0.10.2 and evaly 0.4.3 without
module replacements. The consumer imported ext/grpc for the joint selection.
None of these sibling libraries is required by the shipped OTel adapter.

- TestSharedSDKTraceComposition used one synchronous in-memory exporter.
  The root flowy.node.unknown contained route, which contained generate_content.
  Shutting down the metry wrapper still allowed the fourth host span to export.
  The host then shut down the SDK once.
- An additional local variant exercised success and a provider error. It tried
  to replace routery.action and checked the names, attributes, events and
  statuses of the three spans. Exactly one canonical action remained, with
  Abort on error. Neither the synthetic payload marker nor error text appeared.
- TestPresenceMappingAndOutcomePolicy kept known zero input and omitted unknown
  output. The recorder rejected a direct provider status cast and accepted the
  mapped operation status. Example_evalyPromptyRun saved and reloaded the
  experiment using evaly and matched its revision. No real inference ran.

## Resource ownership

TestLifecycleSampling compared AlwaysSample and NeverSample. The exporter
observed two spans and zero spans respectively. Each run journaled one attempt
and held the bulkhead slot until the owner closed the stream. Settlement ran
twice on the same identity, first with unknown outcome and later with Completed.
One physical close and one synthetic charge occurred. The separate
TestLifecycleRetainsFirstSettlementFailure kept the first failure available
after a successful late report. TestCanceledInvocationStatus preserved the
cancellation for the caller while exporting only the bounded route failure.

TestTracingPanicOwnership checked both handler and projection panics. The
application recovered the original value, and the invocation span exported a
bounded error status without an exception event. TestReservedActionWithOneAttribute
confirmed that the canonical action used the only available attribute slot.

TestProjectionPanicDiscardsUndeliveredOwner used both middleware orders with
Bulkhead(1). When a projection panicked, the first Lifetime closed once even
if cleanup or an OnClose callback also panicked. The caller recovered the original panic and the next
request acquired the slot. A normal return still transferred ownership.
