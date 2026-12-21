# Dispatch experiments for v0.8.0

These are local test fixtures with a discrete millisecond clock. No external
traffic, new public mode or migration. The following criteria precede measurement.

## Delayed read

Train on 100 completed primary reads. Use nearest rank (ceil of p times
sample size), separately for first fragment and completion. Freeze p90
before running 100 distinct held-out requests. Disable the learned timer
with fewer than 100 observations. Compare no timer, fixed 20 ms and
frozen p90 on the same inputs. Compare two triggers, missing first fragment
and incomplete response. A published fragment blocks both. Completion
wins ties with the timer. Budget at most two simultaneous attempts and
one duplicate per operation. The deadline is 120 ms. Charge errors and
timeouts the full deadline in both percentile distributions. Count them
and all later physical returns separately. No dropped observations.

Promote only if both completion p95 and p99 strictly decrease versus the
single read, duplicates stay at or below 10%, failures do not increase,
and authorization, quota and cleanup checks pass. This criterion concerns
the synthetic workload only. Real adoption requires representative data.

## Shadow read

Promote only with a confirmed consumer of real paired responses and
isolation of permission, deadline, quota, result ownership and cleanup.
Only the primary can be published. A faster, failed or timed-out copy
must leave the primary payload and completion time unchanged.

## Multiple targets

Promote only for a confirmed consumer needing several simultaneous
results with independent admission for every key. Preserve input order,
recheck eligibility before launch and never execute a graph in the probe.

## Measurements and decisions

The [delayed read fixture](../policy/execution/dispatch_experiment_test.go)
opens each synthetic stream with Boundary.Run and a shared Coordinator.
It advances directly between scheduled events, then drains and settles
each opened stream. The training set has 90 reads at 12/15 ms and 10 at
40/70 ms (first fragment/completion). Frozen p90 is 12/15 ms. The held-out
set has 90 fast reads, three buffered streams, four slow starts, one
published stream, one error and one timeout. A duplicate normally takes
10 ms. In the timeout case both transports return after the deadline.

| Trigger | Timer ms | Duplicates / 100 | p95 ms | p99 ms | Errors | Timeouts | Late physical returns |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Single | — | 0 | 100 | 120 | 1 | 1 | 1 |
| No fragment | 20 | 5 | 70 | 120 | 1 | 1 | 6 |
| Incomplete | 20 | 8 | 30 | 120 | 1 | 1 | 9 |
| No fragment | 12 | 5 | 70 | 120 | 1 | 1 | 6 |
| Incomplete | 15 | 8 | 25 | 120 | 1 | 1 | 9 |

For the first-fragment distribution use the ultimately selected stream,
including buffered fragments. A successful duplicate produces its first
fragment 5 ms after starting. Once the primary publishes, a pending copy
cannot replace it. A late error after a timeout counts only as a late
physical return. The client has already recorded the timeout. Count late returns relative
to actual client completion, before applying the percentile penalty.
An unpublished primary failure waits for an active copy until the deadline.
A published failure ends the request immediately.

| Trigger | Timer ms | First fragment p95 ms | First fragment p99 ms |
| --- | ---: | ---: | ---: |
| Single | — | 60 | 120 |
| No fragment | 20 | 25 | 120 |
| Incomplete | 20 | 25 | 120 |
| No fragment | 12 | 17 | 120 |
| Incomplete | 15 | 20 | 120 |

**Delayed read — no.** No policy improved p99. Every copy consumed
additional capacity. An observed first fragment can remain buffered,
but publication always blocks another attempt. The timer precedes
registration and reservation. Denied admission consumes an identity
without sending. A stale binding after reservation releases it without
sending. The [race lifecycle tests](../policy/execution/race_lifecycle_test.go)
also exercise late settlement and loser cleanup under concurrency.

**Shadow — no.** In the [isolation tests](../policy/execution/isolation_experiment_test.go)
the primary returned its own payload at 30 ms in all six cases.
A forbidden transfer, a write and denied quota each triggered zero
shadow sends. Fast success and failure returned separately at 5 ms.
A stalled copy reached its own 50 ms deadline. Each started branch
closed and settled once under its own budget. No confirmed consumer of
paired live answers was identified. Use [offline comparison](routing-contracts.md#compare-rules-without-dispatch).

**Multiple targets — no.** From B, C, A the initial plan retained B, A.
Revoking B left only A at recheck. No handlers ran. The available
use cases require a single winner. No consumer requiring multiple
simultaneous results was confirmed. Keep Selector.Select unchanged.
