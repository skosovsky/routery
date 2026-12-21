# Documentation

Start with the runnable [core quickstart](../README.md) and [root examples](../example_test.go).

| Guide | Public contract |
| --- | --- |
| [Verification](verification.md) | Make gates, profiles and prerequisites |
| [Release](release/runbook.md) | Source/candidate publication and recovery |
| [Routing and health](routing-contracts.md) | Deterministic tables, fingerprints, validation, breaker health |
| [Execution and ownership](execution-contracts.md) | Canonical partial facts, lifetimes, retry, physical attempts, Sequence/Race |
| [Adapter replay](adapter-replay-contracts.md) | SDK retries and transport-specific ownership/replay evidence |
| [API choices](api-choices.md) | Current entry points and selection criteria |
| [Migration](migration.md) | Versioned changes and caller actions |
| [Conformance](conformance-contracts.md) | Host/backend requirements and test doubles |
| [Installed consumers](evidence/task15/README.md) | Published v0.7.3 and local v0.8.0 candidate |

Historical implementation diaries and reviews live under [history](history/).
Task8–12 history is retained as evidence from its original implementation, not the current API reference.

Commands recorded in [historical task13 acceptance](task13-acceptance.md), audits and closeout describe their original runs.
Use [verification](verification.md) and the [release runbook](release/runbook.md) for current tooling.
