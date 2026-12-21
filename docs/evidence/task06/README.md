# Local storage adapter checks

Go 1.27.5 on darwin/arm64 with GOWORK=off. All inputs were synthetic. No live databases, broker or provider delivery guarantees were tested. The [dependency table](dependencies.tsv) matches all 41 original module selections against task 04. Counts include test variants. A dash denotes removal.

## MongoDB

The shipping adapter uses mongo-driver v1.17.10. The comparison used an isolated v2.11.0 copy with compile-time assertions against *mongo.Collection and a dialer that rejects every connection. The runner fixtures return errors locally before a write. The lost-response fixture separately models a write that took effect.

| Call or check | v1 | v2 | Observed result |
|---|---|---|---|
| Find | yes | yes | One call, zero writes. Replace *options.FindOptions with options.Lister[options.FindOptions]. |
| InsertOne | yes | yes | One call, zero writes. Replace *options.InsertOneOptions with options.Lister[options.InsertOneOptions]. |
| UpdateOne | yes | yes | One call, zero writes. Change Update() to UpdateOne() and use options.Lister[options.UpdateOneOptions]. |
| DeleteOne | yes | yes | One call, zero writes. Change Delete() to DeleteOne() and use options.Lister[options.DeleteOneOptions]. |
| IsTransientError | yes | yes | All 12 classification cases passed. |
| Lost update response | yes | yes | No evidence gave one call and one effect. Verified deduplication gave three calls and one effect. |
| Partial Find error or cancellation | yes | yes | Each case returned one cursor. Two Lifetime.Close calls led to one Cursor.Close with a non-canceled context in instrumented driver copies. |
| No session, inactive, aborted or committed | yes | yes | With a transient error and positive evidence, one evidence call and permission to retry. |
| Starting or in progress | yes | yes | Denied before evidence. The in-progress state was injected locally. |
| Transactional request, canceled context or nil evidence | yes | yes | No retry and zero evidence calls. |
| Session wrapper without internals | yes | no | v1 denied replay. The v2 context constructor requires a concrete *mongo.Session and rejected the wrapper at compile time. |
| Missing client | yes | yes with guard | v1 rejected nil ClientSession(). A zero v2 Session returned false from TransactionRunning(). Checking Client() for nil rejected this public counterexample. |
| Unknown state or missing internal session behind a nonnil client | yes | no | v1 denied replay. In a test copy, v2 reported a client and TransactionRunning() == false in both cases. The guarded policy asked for evidence and allowed replay. |

The last two injected failures model incomplete information. They do not establish that normal v2 clients produce these states. The copy added only a fixture constructor for this check, without changing the public methods. The public boolean alone does not distinguish all required cases. Integrations accepting session wrappers also need migration. Keep v1 and reject unknown states until both conditions are addressed.

The Mongo graph now selects stats v0.16.1 (first tested at v0.15.0), scram v1.4.1 and stringprep v1.0.5. The existing x/crypto v0.62.0, x/sync v0.25.0, x/text v0.45.0, x/net v0.65.0 and compress v1.21.0 remained selected.

## Kafka

With kafka-go v0.4.51, TestBatchAdmission returned Acknowledged, TransientFailure and PermanentFailure by index for nil, RequestTimedOut and MessageSizeTooLarge. A length mismatch in either direction yielded only Unknown. Even a fully transient batch made a single writer call without evidence. Async and RequireNone failed configuration checks. TestCanceledWriteCompletion modeled delayed completion and verified independent key, value and header buffers with the original host-owned WriterData.

The graph selects lz4/v4 v4.2.0 (first tested at v4.1.35), scram v1.4.1 and stringprep v1.0.5. The last two, objx and both YAML paths are graph-only for this adapter. x/net v0.65.0 and compress v1.21.0 remain selected.

## SQL

TestDriverRetryInsideExec recorded one handler invocation, two connections, two driver calls and one affected row without retry middleware. The first driver call returned driver.ErrBadConn before any effect. DefaultRetryPolicy rejected a transactional execution error wrapping that cause. TestIterationFailureKeepsSlot saw one query and one driver close after a row followed by unexpected EOF. The slot remained occupied until Lifetime.Close. Closing twice allowed just one new query under Bulkhead(1).
