# Task 08 · Prompty stream ownership

The adapter targets prompty v0.17.3. The v0.17.3 and v0.18.0
`Stream.Close` contracts request cancellation without joining the iterator.
The adapter therefore uses the return of `Events` or the synchronous
`Consume` callback as its completion signal. Prompty's written task 14
contract assigns lifetime ownership to Routery in compatible builds.
The published dependency used by `examples/host_dispatch` is still Routery
v0.7.3. The migration was exercised in an isolated copy only.

## Consumer contracts

Run `make test-prompty-consumer` to exercise the pinned Guardy and Evaly
packages in a separate module. The module also checks Flowy and Toolsy
context propagation in twelve parallel runs and a pre-canceled run. Each run
checks its context ID against both prompt metadata and tool arguments.
Counters include calls rejected on entry.
CI runs the same consumer tests under the race detector.

The two consumers each receive a fresh stream. Strict Guardy release emits
one `part` and Evaly calls `Project` once after a completed outcome.
Refusal and incomplete outcomes result in zero delivery and zero projection.
The fixture checks the result, final known usage, finish reason and identity
through the adapter's status. It also checks early configuration failure,
a failing sink, a failing `Observe` callback, and cancellation while source
cleanup and consumer return are gated separately. Both gates hold the
bulkhead permit.

[Atomic coverage counts](consumer-counts.tsv) for unmodified prompty v0.17.3
show one `Stream.Close` per case. Both configuration failures skipped
`Events`. All other cases entered the iterator once. Run each subtest in
a separate process from `testdata/prompty-consumer`. For example,

```sh
GOWORK=off go test -race -count=1 -coverpkg=github.com/skosovsky/prompty \
  -run '^TestRelease$/^guardy$/^completed$' -coverprofile=counts.out .
grep -E '/prompty/stream.go:(236|251|252)\.' counts.out
```

The last field gives the execution count for the first statement of
`Close`, `Events` and its returned iterator respectively. These line
numbers apply only to v0.17.3.

The same consumer contracts passed with prompty v0.18.0 in a temporary
module. In a separate diagnostic, the legacy `GenerateText` path returned
text for non-success outcomes with v0.17.3. With v0.18.0 it rejected refusal
with `ErrResponseOutcome`. The committed negative control uses
`Response.StrictText` directly to isolate the missing outcome check.

## Go 1.27.5 matrix

- Standalone adapter: tidy diff, module verification, dependency
  resolution, vet, ordinary race tests and coverage. The integration,
  end-to-end, live, fuzz and benchmark profiles compile. They have no
  adapter-specific entries. The [resolved module graph](modules.tsv) also
  records graph-only dependencies.
- Workspace: the adapter race suite passed with v0.17.3 selected.
  The nine other standalone release modules did not resolve prompty.
  The tidy and workspace checks left the manifests and sums unchanged.
- Archives: `TestE2EConsumerUsesAllReleaseModules` built and ran an
  external consumer of all ten candidate modules from a local module proxy
  without replacements. The compatibility fixture is excluded from release
  module discovery. The compatibility fixture also passed with Routery and
  the adapter resolved from local module archives at `v0.0.1-task08`,
  without replacements.
- Security scan: govulncheck v1.11.0 reported no findings in the standalone
  adapter, with and without tests, or the external consumer test packages
  and test binary. The database timestamp was 2026-12-16 21:59:06 UTC.
  Both the development and archive builds of the consumer test binary passed
  the binary scan.

These are local checks on Darwin arm64. Hosted CI and a production release
are outside this run.
