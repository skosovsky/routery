# Routery release contract

Use Bash, Python 3.9+, Git, Go, golangci-lint and govulncheck v1.11.0.
Keep test credentials outside the checkout. Never use production credentials.
Run from clean main with a clean index. Untracked files stay local.
Record the exact source SHA before running the matrix. Keep logs outside the tree.

```sh
set -e
export GIT_ALLOW_PROTOCOL=https:file
source_sha=$(git -c commit.gpgSign=false -c tag.gpgSign=false -c push.gpgSign=false rev-parse --verify HEAD)
make release-check
test "$source_sha" = "$(git -c commit.gpgSign=false -c tag.gpgSign=false -c push.gpgSign=false rev-parse --verify HEAD)"
make release RELEASE_SOURCE="$source_sha"
```

The operator verifies the source matrix before invoking release. The order is
modules, lint, test, test-integration, test-e2e, test-live, vuln, cover, fuzz, bench.
Review registered names, tags, Go JSON events and exit codes per module.
A skip, missing test, failed command or unavailable vulnerability database
blocks acceptance. Budget for a second live run on the candidate. Check
the tagged inventory for suites with no tests before accepting empty groups.

Break increments the highest stable remote root minor before v1 and requires
a tracked docs/releases/VERSION/NOTICE.md for that version in source.
Use make release-patch for a patch. Both accept a full SHA on main.
The only network destination is https://github.com/skosovsky/routery.git.
Canonical SSH spelling maps to HTTPS in memory. Local absolute bare paths
are for fixtures. Multiple destinations, rewrites, non-fast-forward main,
tag collisions and invalid module paths stop preparation.

The isolated checkout pins internal requirements and removes development
replacements. Only module manifests and sums may change. A private file
proxy serves future modules to an external consumer with GOWORK=off.
Public dependencies retain checksum verification. The candidate runs the
whole matrix. Compare source, candidate, NOTICE, destination and every ref
before typing y. Declining retains the candidate. One unsigned atomic push
updates main to source and lightweight tags VERSION and DIR/VERSION to
candidate. Caller refs remain unchanged.

## Recovery

Inspect .git/library-releases/active in the common directory. The record
stores source, candidate, kind, version, receiver, modules, module-paths,
refs, phase, status and the passed proof with target logs. Never edit it.
Use make release-inspect after interruption. Resolve unknown, partial or
conflicting delivery before proceeding. Verify the remote refs independently.
If main advanced to source after an attempt but no tags are visible, inspect
reports partial and resume stops. If main already equalled source immediately
before the attempt, absent tags mean none.
Use make release-resume for the same transaction only. Missing proof requires
a new run before delivery. Changed proof or stale version blocks delivery.
The live-passed receipt binds a successful live run to the same candidate,
modules and refs even when a later check fails. A missing live receipt
requires a new live run if the complete proof is also missing. Use make release-finish only for
verified complete delivery. History stays under library-releases/history.
Before any push attempt, make release-abandon archives a failed preparation
only if initial main is unchanged and all proposed tags are absent. Correct
the source and start again. Preserve existing locks until ownership is known.

The E2E step includes the isolated Prompty consumer whenever
`integration/prompty` is selected. This applies to both source and candidate.
The fixture under `testdata/prompty-consumer` has its own manifest for host
dependencies and gets no release tag. A skip or failure there blocks the gate.
Use `make test-prompty-consumer` for a focused rerun.

Archive ownership follows the nearest tracked go.mod, including modules
outside the release list. Ordinary testdata files remain in their parent
module. A nested consumer module and its files stay outside that archive.

The consumer gate copies its manifest and sums outside the checkout,
matches the root requirement to the adapter's selected release requirement
and runs discovery and race tests with the temporary manifest in read-only
mode. An empty consumer suite fails. Both checked-in manifests stay intact.

Before publication verify that workflow 254796745 in skosovsky/routery
(.github/workflows/ci.yml) remains disabled_manually and branch rules do
not require it. Run [make act](../verification.md#local-workflow) on the
source SHA and retain all three check results. The release-check matrix
remains mandatory. Recheck workflow state after publication. Only the
owner should restore its original active state as a deliberate rollback.
