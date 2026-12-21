# Task 04 · Go 1.27.5 verification

The code and manifests were verified from the source snapshot with diff SHA-256
`985d53c6aadbdca7d6cf02c3890625956ebd15962e216ece50ecf95403770948`
against the local `origin/main`, including untracked source files. This evidence
and the verification instructions were recorded after taking that snapshot.
The build and source scans used Go 1.27.5 on Darwin arm64.

## Module resolution

The root and all eight adapters resolved separately with `GOWORK=off`.
Each passed `go mod tidy -diff`, `go mod verify` and `go vet ./...`.
The [dependency ledger](dependencies.tsv) was regenerated from the clean copy
and matched the reviewed ledger. It records 148 module/dependency pairs,
including the 60 original requirements, graph-only edges, test scopes,
51 rows without a candidate in the audit and three deprecated entries.
The inputs were `dependencies.md`, `requires.tsv`, `updates.tsv` and
`resolution.log` from `ai-libs/audit-2026-12-18/routery`. Candidate
compatibility is reviewed with the corresponding adapter group in tasks 05–07.

| Standalone module | Applied minimum → final selection | Evidence from `go mod why -m` and `go mod graph` |
|---|---|---|
| gRPC | `x/net v0.64.0 → v0.65.0` | Adapter → gRPC → `x/net/trace`. |
| Kafka | `x/net v0.64.0 → v0.65.0`, `compress v1.20.2 → v1.21.0` | Kafka's upstream test package imports `x/net/nettest`. The adapter imports Kafka, whose gzip implementation imports `compress/gzip`. |
| MongoDB | `x/net v0.64.0 → v0.65.0`, `compress v1.20.2 → v1.21.0` | `x/crypto v0.61.0 → v0.62.0` supplies the `x/net` edge. `go mod why -m` confirms no package path to it. The MongoDB driver imports `compress/zstd`. |

The minimum and final groups both passed tidy, verify and race tests with
unchanged manifests and checksums after each run. The negative control
restored only gRPC's original dependency graph with the updated Go directive.
It selected `x/net v0.59.0` and exited 21 in standalone mode. Workspace
resolution selected `v0.65.0` for the same copy.

The full matrix on this source snapshot passed 557 unit tests and examples, 12 local
integration tests, five end-to-end tests and eight 30-second fuzz campaigns
in the nine modules. The local-only profiles used no paid traffic. The
workspace pass resolved the same nine modules and ran the race tests
independently. All 17 manifest and checksum files matched the source snapshot.

CI pins Go 1.27.5, golangci-lint 2.16.0, govulncheck 1.11.0,
checkout 7.0.1 and setup-go 7.1.0. Lint 2.16.0 uses `mapliteral` as
the key for the existing map exhaustiveness check. Hosted CI was not run.
[Go release](https://go.dev/doc/devel/release#go1.27.minor) ·
[golangci-lint release](https://github.com/golangci/golangci-lint/releases/tag/v2.16.0) ·
[checkout release](https://github.com/actions/checkout/releases/tag/v7.0.1) ·
[setup-go release](https://github.com/actions/setup-go/releases/tag/v7.1.0)

## Scan comparison

The December 18 audit ran `vuln.log` on Go 1.27.2 and
`go1.27.5.log` on Go 1.27.5 with the original dependency graph.
`patchscan.log` used Go 1.27.5 and temporary workspace requirements of
`x/net v0.64.0` and `compress v1.20.2`. The audit and the December 21
rerun used govulncheck 1.11.0 and reported the same database timestamp,
`2026-12-16 21:59:06 UTC`, from `https://vuln.go.dev`.

The [scan logs](scan.log) record per-module source scans with and without
`-test`, all with `GOWORK=off` and `-mod=readonly`, and a binary scan of
the archive fixture. Each exited 0. The table shows representative historical
traces and why a finding no longer appears. The historical traces are
static analysis results.

| GO-ID | Representative trace in the Go 1.27.2 audit | Go 1.27.5, original graph | Temporary workspace minimums | Standalone source, source + tests, archive fixture |
|---|---|---|---|---|
| [GO-2026-7052](https://pkg.go.dev/vuln/GO-2026-7052) | `FingerprintReader → io.Copy → http2.chunkWriter.Write`; `Lifetime.Close → sync.Once.Do → httputil.DumpResponse` | Absent | Absent | Absent. Go 1.27.5 and selected `x/net v0.65.0` cover the stdlib and module fixes. |
| GO-2026-7051 | `Lifetime.Close → sync.Once.Do → http.Request.Write` | Absent | Absent | Absent. Go 1.27.5 and selected `x/net v0.65.0` cover the stdlib and module fixes. |
| GO-2026-7038 | `grpc.init → grpc.init → json.Marshal` | Absent | Absent | Absent. Go 1.27.5 includes the fix. |
| GO-2026-6865 | `http.StatusError.Error → fmt.Sprintf → fse.Decompress` | Present in `compress v1.20.1` | Absent | Absent. Kafka and MongoDB select `compress v1.21.0`. |
| GO-2026-6859 | `grpc.init → grpc.init → http.CanonicalHeaderKey` | Absent | Absent | Absent. Go 1.27.5 includes the Go 1.27.4 fix. |
| GO-2026-6809 | `FingerprintReader → io.Copy → x509.Certificate.Verify` | Absent | Absent | Absent. Go 1.27.5 includes the Go 1.27.3 fix. |
| GO-2026-6617 | `grpc.IsTransientError → status.FromError → http2.ConnectionError.Error` | Present in `x/net v0.59.0` | Absent | Absent. The fixed standalone selection is `x/net v0.65.0`. |
| GO-2026-6612 | `grpc.IsTransientError → status.FromError → http2.ConnectionError.Error` | Present in `x/net v0.59.0` | Absent | Absent. The fixed standalone selection is `x/net v0.65.0`. |
| GO-2026-6611 | `grpc.IsTransientError → status.FromError → http2.ConnectionError.Error` | Present in `x/net v0.59.0` | Absent | Absent. The fixed standalone selection is `x/net v0.65.0`. |
| GO-2026-6603 | `grpc.IsTransientError → status.FromError → http2.ConnectionError.Error` | Present in `x/net v0.59.0` | Absent | Absent. The fixed standalone selection is `x/net v0.65.0`. |

For GO-2026-7052, the Go 1.27 advisory covers both `ReverseProxy.ServeHTTP`
and other stdlib symbols including `DumpResponse`. The selected Routery
source and tests have no reference to `ReverseProxy` or its constructor.
The packages that directly import `net/http/httputil` in the default
`-deps -test` closure are gRPC's internal transport and Smithy's HTTP
transport. Their selected files call `DumpResponse` and do not reference
`ReverseProxy`. The archive fixture's symbol table contains
`net/http/httputil.DumpResponse` and contains no `ReverseProxy` symbols.
The affirmative evidence for the fix is the Go 1.27.5 build and patched
`x/net` selection. [GO-2026-7052](https://pkg.go.dev/vuln/GO-2026-7052)

## Archive fixture and service

`TestE2EConsumerUsesAllReleaseModules` built and ran the consumer against a
local module proxy without replacements. Its retained executable was matched
by SHA-256 `a84bac856644a711c435e15f391c0af5dd4bde2bfefb21542243024bc7df4c07`
before scanning. [Build metadata](consumer-buildinfo.txt) reports Go 1.27.5,
all nine Routery modules at the fixture version `v0.0.1-infrastructure`,
`x/net v0.65.0` and `compress v1.21.0`. Source mode supplies the historical
call paths above. Binary mode checks the symbols linked in that executable.

The service owner's confirmation is separate and pending. It requires a
fresh build of the service's executable, its `go version -m` metadata and
its own scan output. See [Consumer vulnerability check](../../verification.md#consumer-vulnerability-check).
