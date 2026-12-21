# Scope of the v0.8.0 candidate

The baseline is v0.7.3 at `fc6a7cbcc9191d73ac11a6e3993d38e493c2b4b0` for the root and eight extensions.
The [notice](NOTICE.md) describes the behavioral changes and caller actions.
No hosted CI result, production deployment or publication is asserted here.

## Public surface

A Go syntax comparison of non-test, non-internal declarations found 452 on the
baseline and 494 in the candidate. No earlier declaration disappeared from
this comparison. It covers exported signatures and visible struct fields.
It cannot establish behavioral compatibility.

| Package | Added declarations | Caller action |
| --- | ---: | --- |
| root | 7 | Opt into BuildInspectable, DecideWithTrace and DecisionVisit for one pass over the rules. |
| decisiontest | 6 | Compare caller projections and record case coverage on independent copies. |
| policy | 10 | Inspect SelectionTrace, RankRow and WinReason without re-running Rank. Handle cancellation even after the last score. |
| policy/model | 6 | Use MinimumCost and CostPolicy with an explicit task, quality floor, price source, currency and unit. Handle the four Cost rejection reasons. |
| integration/prompty | 13 | Use Execute or ExecuteStream. Transfer one owner and check provider outcome separately. |

No new delivery guarantee follows from an adapter upgrade. The [adapter contracts](../../adapter-replay-contracts.md)
cover physical attempts and caller ownership. See [experiment results](../../dispatch-experiments.md)
for the three modes excluded from this release. The existing model Config
remains available. In the 18-case expiry experiment, partial refresh stopped
selection 1, 3 and 1 times for IgnoreOptional, RejectOptional and MinimumCost
respectively. Only MinimumCost excluded an individual candidate once. A full
refresh restored selection. Reconsider separate expiry handling when measured
snapshot failures justify a new contract.

## Modules

The [ledger](dependencies.tsv) joins 148 historical module/path pairs to
163 current pairs. It includes 15 paths removed from individual graphs.
The source column is the independently selected version with GOWORK off.
Development references to the root resolve locally. The installed profiles
replace those requirements with one archive version and omit all replacements.
Package counts include tests. Zero means graph-only. Update is the version
reported for that module path, without a major import-path migration.

No selected version was marked retracted by Go in this snapshot. Deprecated
GCP detection and protobuf paths remain in the gRPC graph, and log/global
in the OTel graph. No packages from those paths compiled in these module
tests. Track removal with the parent SDKs. The [MongoDB v2 comparison](../../evidence/task06/README.md)
found an unresolved transaction-state ambiguity. Retain v1.17.10 and deny
unproven replay. [Prompty](../../evidence/task08/README.md) uses the tested
v0.17.3 minimum with v0.18.0 checked separately.

## Vulnerability checks

On Go 1.27.5 for darwin/arm64, `make vuln` scanned the library source
of all ten modules with govulncheck v1.11.0 and the Go vulnerability
database dated 2026-12-16 21:59:06 UTC. The scanner reported no
vulnerabilities. A separate `govulncheck -test ./...` pass included
the Go examples and ordinary test packages of each module. It also
reported no vulnerabilities in the standalone Prompty consumer fixture.
These results cover the selected toolchain, module graphs and default
build tags. For a deployed application, follow the
[consumer vulnerability check](../../verification.md#consumer-vulnerability-check)
with its release configuration and dependencies.

## Consumer and rollback checks

| Profile | Inputs and observed result |
| --- | --- |
| Published | v0.7.3 root and HTTP. One typed dispatch returned ID 101. A 503 attached to a different request pointer and a joined error both allowed a retry. A matching GET also allowed retry. |
| Local | v0.8.0-rc.15 root and HTTP. One typed dispatch returned ID 101. Both ambiguous cases denied retry. The matching GET allowed it. The rollback copy restored the v0.7.3 graph, package list, manifests and two synthetic records without dispatch. |
| Joint candidates | No coordinated sibling archive set was supplied for this run. This combination is unverified. The Prompty owner will migrate host_dispatch after the adapter release. The Toolsy owner checks resiliency. |

The [installed matrix](../../evidence/task15/README.md) lists each exercised
Routery path, 48 report checks and 44 contracts per snapshot. The HTTP
migration control used a new module cache per phase, `go mod tidy`,
`go mod verify`, `go list -m all`, `go list -deps -test ./...` and one
`go test -race -count=1` per active phase. All runs used GOWORK off.
The rollback phase only checked restored files and resolution.

When sibling candidates are available, the Routery maintainer should prepare
the same independent consumer copies with coordinated archive pins, a fresh
cache and file proxies containing the candidates and third-party downloads.
Repeat the commands in the installed matrix, verify the selected versions
and imports, then repeat the [stream checks](../../evidence/task08/README.md).
The last host adapter belongs to Prompty. No unpublished sibling requirement
is included in the shipping manifests.
