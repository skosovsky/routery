# Repository verification

## Install Script

Copy [the startup instructions](routery-start.md) into the Cloud **Start skill** field.

Use this Install script in Cloud with a checkout named `routery` and Docker enabled.
Background repository refreshes do not rerun installation. After bootstrap changes,
rerun the installer in Cloud setup and save the prepared environment for future chats.
On macOS run `bash scripts/install.sh` from the repository root after installing
Xcode Command Line Tools, Python 3.9+ and starting Docker Desktop.

```bash
#!/usr/bin/env bash
set -euo pipefail
if [[ -f routery/scripts/install.sh ]]; then
  cd routery
elif [[ ! -f scripts/install.sh ]]; then
  cd /workspace/routery
fi
bash scripts/install.sh
```

The installer runs `scripts/setup.sh` for host tools and module downloads, then
verifies and installs act 0.2.97 under `.tools/bin`. It supports Linux and macOS
on AMD64 and ARM64. Debian and Ubuntu need root access if build packages are
missing. Go and act archives use pinned SHA-256 checksums. Keep `.tools` and
the Go caches between sessions. Use `make setup` for host-only work and inside CI.

With Docker available, the installer runs the committed CI steps through
`make setup` on a disposable main checkout. The first run needs HTTPS and
space for the image, the Go toolchain and dependencies. If Docker is unavailable
during Cloud setup, the installer warns and finishes host preparation. Rerun
`bash scripts/install.sh` when Docker starts. If the environment discards Docker
volumes, the first `make act` repopulates them. End-to-end and compatibility
checks may still need network access.

Run `make check` after setup. It disables module downloads and automatic toolchain
switching. Keep the module cache available. Loopback listeners, CGO and Git are
required for the local tests. The published baseline in the separate E2E profile
uses a fresh cache and requires access to proxy.golang.org and sum.golang.org.

Make uses scripts/check.py for Go discovery, JSON results and scanner checks. Modules are discovered
from go.mod files, excluding hidden directories, vendor and testdata. All commands use
GOWORK=off. Use make release-check for the complete sequential matrix.

| Command | Scope |
|---|---|
| `make setup` | Bootstrap pinned tools and dependencies. |
| `make build` / `make vet` | Compile or vet each release module with read-only manifests. |
| `make fmt` | Apply Go and golangci formatting in release modules. |
| `make check` | Build, vet, lint, ordinary race suites and isolated consumer tests. |
| `make modules` | List all discovered development modules. |
| `make test` | Fresh ordinary race tests across all modules. |
| `make test-integration` | Run the integration profile. |
| `make test-e2e` | Run the isolated Prompty consumer tests and the e2e profile. |
| `make test-prompty-consumer` | Run the isolated guardy, evaly and flowy consumers under the race detector. |
| `make test-live` | Run tests selected by the live tag or the TestLive prefix. |
| `make lint` | Formatting diff and lint without rewriting files. |
| `make fix` | Go fix, formatting and lint fixes; modifies files. |
| `make fuzz` | Every discovered fuzz function separately, 30 seconds per function. |
| `make bench` / `make cover` | Benchmarks / per-module coverage. |
| `make vuln` | Check govulncheck v1.11.0 and database timestamp, then scan each module. |

Tagged profiles compare the generated Go test registries with the ordinary
registry. They select newly registered tests even outside TestIntegration,
TestE2E and TestLive, plus names with the relevant prefix. Logs list ordinary
exclusions, executions, skips and missing results. A missing or skipped
result fails the profile. Empty groups still compile. Coverage uses a
temporary profile. Benchmarks use the integration tag. The fuzz profile compiles every package, runs tests and examples unique to
the fuzz tag, then checks seeds before each timed campaign.

Local CI runs make setup, make check, make test-integration, make test-e2e and make compat. The full local release matrix
also includes live, vulnerability checks, coverage, fuzzing and benchmarks.

## Module resolution

Use Go 1.27.5 or later. New modules and active test manifests use the same
minimum. Install the same tools as CI in a directory on PATH.

```sh
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0
go install golang.org/x/vuln/cmd/govulncheck@v1.11.0
```

Run the first pass in a clean source copy. Keep the development replacements for
the local core. Set `EVIDENCE` to an absolute output directory outside the copy.
Save the lists before checking archives separately in a consumer with no replacements.

```sh
set -e
export GOWORK=off
for module in $(make modules); do
  (
    cd "$module"
    out="$EVIDENCE/standalone/$module"
    mkdir -p "$out"
    go mod tidy -diff
    go mod verify
    go list -m all > "$out/modules.txt"
    go mod graph > "$out/graph.txt"
    go list -deps -f '{{.ImportPath}}{{with .Module}}{{"\t"}}{{.Path}}{{"\t"}}{{.Version}}{{end}}' ./... > "$out/packages.txt"
    go list -deps -test -f '{{.ImportPath}}{{with .Module}}{{"\t"}}{{.Path}}{{"\t"}}{{.Version}}{{end}}' ./... > "$out/packages-with-tests.txt"
    go vet ./...
  )
done
make lint
make test
make test-integration
make test-e2e
make fuzz
```

Check workspace resolution independently in a second copy. Run
`export GOWORK="$PWD/go.work"`, then `go list -m all` at the root and
`go list -deps -test ./...` and `go test -race -count=1 ./...` inside each module.
Compare manifests and checksums before and after each pass. Workspace version
selection can mask an older requirement in a single adapter.

For gRPC, Kafka and MongoDB, check the selected `golang.org/x/net` version
(v0.65.0 or later). Kafka and MongoDB also require github.com/klauspost/compress
v1.21.0 or later. Use `go mod why -m` to distinguish a package import from a
graph-only dependency. For the latter, record the parent edge in `go mod graph`.
See the [dependency ledger](evidence/task04/dependencies.tsv) and
[Go 1.27.5 scan comparison](evidence/task04/README.md).

## Consumer vulnerability check

Scan packages from each standalone module and record the database timestamp and
traces. Run the test-package pass separately.

```sh
govulncheck -show=version,traces ./...
govulncheck -test -show=version,traces ./...
```

The service owner rebuilds the executable with the service's release build
tags, target platform and resolved dependencies, then records its build
metadata and scan output. The archive fixture covers its own executable.

```sh
go version -m "$binary"
govulncheck -mode=binary -show=version "$binary"
```

Binary mode checks linked symbols. Use source mode on the service's own entry
points for call paths.

## Project content

The root module, eight `ext/*` adapters and `integration/prompty` share one automatic inventory.
Run `make test-e2e` without a MODULES filter so the consumer can resolve every adapter.
`internal/infratest` is a test-only package in the root module; it adds no production
dependencies or separate publication module. It checks Make discovery, failure
propagation, exact fuzz selectors, profile selection and the Bash release protocol
against disposable bare repositories.

HTTP local-server checks and Redis miniredis checks use `integration`.
HTTP ownership, fanout and verified replay composition use `e2e`.
The consumer e2e test builds unpublished module ZIP/mod/info artifacts in a temporary
file proxy, resolves all discovered routery modules without replacements or workspace,
and builds and runs a consumer. It needs network access for third-party dependencies.
Modules without matching profile tests legitimately report no tests; HTTP/Redis
integration and HTTP/consumer e2e must execute their selected functions.

Install Python 3.9+, govulncheck v1.11.0 and golangci-lint.
Git, Bash, Make, Go and a C toolchain for the race
detector are required. Failed prerequisites fail the selected tests, never skip them.
The live profile also selects `ext/http.TestLiveBody` by name. This ordinary
unit test uses an in-memory transport to check that an open response holds
a bulkhead slot. It makes no provider call. Passing it gives no evidence of
live provider compatibility. Check the inventory for external calls before
running this profile with credentials.

CI pins Go 1.27.5 and golangci-lint 2.16.0, caches every module's go.sum and runs
`go mod download` in every discovered module. Unlike `download all`, this does not
fetch the test dependency graph of third-party modules or require adding its sums. It runs the gates sequentially on Linux.
The regular .golangci.yml groups routery imports and retains common lint rules;
ragy-specific type and path exclusions are removed.

Performance measurements, fuzz campaigns and paid provider calls remain separate.
Historical reports retain the commands used when their results were recorded.

The release tooling and fixture tests adapt the shared Flowy implementation
under [its MIT license](../scripts/LICENSE.flowy).

The October 2026 reports below refer to the earlier ragy reference at
`91e3ff2cdc87c49b5ad9d1cf0afa23d35832521e`.

## Initial verification record — Go 1.27.1, 2026-10-09

| Check | macOS arm64 | Linux amd64 |
|---|---|---|
| actionlint 1.7.12 | PASS | PASS |
| golangci-lint 2.14.0 config verify | PASS | PASS |
| make lint | PASS, nine modules | PASS, nine modules |
| make test | PASS, nine modules | PASS, nine modules |
| make test-integration | PASS, 12 selected tests | PASS, 12 selected tests |
| make test-e2e | PASS, five selected tests | PASS, five selected tests |

Both environments used Go 1.27.1. Linux ran in `golang:1.27.1-bookworm` against
a read-only source copy, with a local proxy of previously downloaded third-party
archives and a separate Linux module cache. Dependency download completed without
changing manifests. GitHub Actions itself was not run.

The 20 release contract tests use disposable bare repositories. They verify exact
source delivery to main, exact candidate identities for root/nested tags, prepared
manifests, manifest-only candidate changes, each failed gate preventing publication,
atomic-push rejection, confirmation refusal, collision checks, module-path validation,
inspect/resume/finish and preservation of candidate/version during recovery.
Eight Make contract tests cover discovery, profile dispatch, formatting rejection,
command failure propagation and individual fuzz selectors. The same contract suite
also passed on macOS with the system Bash 3.2.57.

Additional macOS checks linted integration/e2e code with their build tags and used
Go JSON test events to confirm six HTTP integration tests, six Redis integration
tests and four HTTP e2e tests actually passed. The consumer e2e test resolved and
executed all nine library modules from prepared artifacts.

Makefile and scripts/release.sh are byte-identical to the pinned reference. CI uses
Go 1.27.2 after the subsequent toolchain update;
`go mod download` replaces `download all` to prefill declared dependencies without
fetching third-party test graphs. Routery has no PDF/Python/RAGY runtime requirement.
The linter retains common rules without new project exclusions; small equivalent
Go branches and a redundant test helper were adjusted to satisfy the reference's
exhaustiveness rules. Legacy fuzz/consumer entrypoints were removed after their
checks were moved into Go tests.

No production release, production push, local commit or module-version change was
performed. Paid/live calls and full fuzz/benchmark campaigns were not run.

## Go 1.27.2 verification record — 2026-10-09

All nine module manifests, go.work, CI, README and generated test manifests now
use Go 1.27.2. Historical evidence above retains its original toolchain version.

| Check | macOS arm64 | Linux amd64 |
|---|---|---|
| actionlint 1.7.12 | PASS | PASS |
| golangci-lint 2.14.0 config verify | PASS | PASS |
| make lint | PASS, nine modules | PASS, nine modules |
| make test | PASS, nine modules | PASS, nine modules |
| make test-integration | PASS | PASS |
| make test-e2e | PASS | PASS |

Both environments used Go 1.27.2. Linux ran in `golang:1.27.2-bookworm` against
a read-only source snapshot with GOWORK=off; dependency download completed for
all nine modules. The Make/release contract suite passed on both platforms.
The source/candidate atomic-push contract also passed separately on macOS with
system Bash 3.2.57. Local workspace module discovery passed with the updated
go.work. No production release, commit or push was performed.

## Installed consumers

Use independent GOWORK=off consumers without replacements. The released
baseline is v0.7.3 for the root and eight ext modules. The candidate
uses the same sources as the checkout plus integration/prompty, packaged
under a local test version for all ten modules. Resolve candidate Routery
paths only from the prepared proxy into a new module cache. Preload
third-party modules separately and keep their download area free of
Routery artifacts. A missing nested archive must fail with no public
fallback. Check exact versions and origins, both the module graph and
compiled test dependencies, then execute the consumer. A successful build
alone does not establish live application behavior.

## Local workflow

Run `make act` from a committed checkout with act 0.2.97 and a Linux Docker
server (tested with Engine 29.9.2). The script selects `linux/amd64` or
`linux/arm64` from the Docker server platform, including Docker Desktop on
Apple Silicon. Both platforms use the same multi-platform image digest pinned in
[scripts/act.sh](../scripts/act.sh). Each run clones HEAD, ignores uncommitted
files and uses empty input, environment, secret and variable files. No host
cloud credentials are required. Allow HTTPS for actions, Go and dependencies.
The single check job has no matrix. Fixtures cover PR to main, push to main
and a root v* tag. Nested module tags do not match. Record every exit code.
A failed action fetch or missing job blocks acceptance. Rerun missing Make
targets locally for diagnosis. Run `make compat` for just the isolated
[dependency profiles](cloud-readiness.md).

The runner keeps Linux module and build caches in Docker volumes named
`routery-<arch>-mod` and `routery-<arch>-build`. Go itself uses `act-toolcache`.
Only run trusted commits against these shared caches. In Cloud with
`CODEX_PROXY_CERT` and `HTTPS_PROXY`, the runner passes a credential-free
proxy URL and mounts the system CA bundle read-only. TLS verification stays on.

The runner caches actions/setup-go v7.1.0 under `.tools` and checks
its commit d8cbb8045d7f43706b9177cceb36c1f91a6644d5. To reuse a local
clone at this revision, set ACT_SETUP_GO to its absolute directory.
Only the Git archive of that commit is used.
