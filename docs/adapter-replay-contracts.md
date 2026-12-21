# Adapter replay and completion contracts

This is a breaking replacement of the error-only DefaultRetryPolicy APIs in grpc,
mongo, redis, kafka and s3. IsTransientError classifies an error; it never authorizes
repetition. RetryPolicy requires an Evidence callback returning the current attempt
Event and caller-owned attempt.Replay. A nil callback denies repetition. Host evidence
must distinguish read-only/safe duplicate effects, verified server deduplication and
proven NotExecuted outcomes. A request ID or reproducible bytes alone proves none of
these. Mongo checks the request and context before asking for evidence. A true
TransactionalRequest.MongoInTransaction vetoes replay. With a session, only a known
inactive state (None, Committed or Aborted in v1) passes this check. Starting, active,
unrecognized and missing session internals all deny replay. The adapter also denies
replay if a wrapper panics while exposing ClientSession or the request is a typed
nil implementing TransactionalRequest (pointer, map, slice, channel or function). These checks precede evidence. With no session, the same
evidence requirement still applies. Disable retryReads and retryWrites for one SDK
attempt. Close the returned Lifetime even on cancellation or partial Find errors. Use execution.Sequence when evidence
can change asynchronously, reconciliation is needed, or physical attempts need accounting.
RetryIf is a local synchronous composition and cannot fence external event changes.

S3 PutRequest has a body-free Input template and an optional BodyFactory. Each factory
call must create an independent full reader, safe for concurrent calls, and transfer
ownership even when returning an error. The adapter closes it on every path. The caller
keeps all other template fields immutable while borrowed. PreparePutRequest consumes and
closes the source body, buffers at most maxBytes+1, and rejects excess bytes; factories
can instead reopen files/streams. Context cancellation is checked between reads; an
uncooperative blocked reader must be interrupted by its owner. Byte replay does not make
PutObject safe with versioning, notifications or unknown effects.

Kafka MessageWriter must complete synchronously with broker acknowledgements and borrow
message headers, keys and values only until return. The adapter snapshots mutable
byte slices for SDK cancellation, which may leave writes active after return. WriterData
remains host-owned until the SDK Completion callback; keep it immutable/alive. The host guarantees this for arbitrary
implementations. The adapter rejects concrete kafka.Writer configurations with Async=true
or RequiredAcks=RequireNone; it cannot detect hidden enqueue-only custom writers. nil is
Acknowledged only under this precondition, never a universally detectable delivery proof.
WriteErrors are aligned by original message index; nil entries are acknowledged, temporary
and permanent errors remain failures with uncertain remote effects, and other errors are
Unknown. Malformed batch lengths remain Unknown. PublishResult preserves original errors;
it does not construct a retry batch. The host selects messages and proves replay safety.

SDK retries are outside this adapter's observation. gRPC service-config/transparent retries,
Mongo retryReads/retryWrites, Redis MaxRetries, Kafka Writer.MaxAttempts and AWS Retryer may
perform multiple wire attempts per method. Disable configurable retries when the host owns
the budget (gRPC WithDisableRetry still permits transparent retries; Mongo retryReads=false
and retryWrites=false; standalone Redis MaxRetries=-1 for ordinary command retries;
Kafka MaxAttempts=1; AWS retryer max attempts=1).
For Redis ClusterClient also set MaxRedirects=-1 to disable cluster-level
retries, including redirections. Zero selects the default retry count.
These options do not bound connection management or command-specific recovery.
Any remaining transparent/client activity is explicitly unobservable, not Coordinator-accounted.
HTTP transports may retry replayable requests on reused connections; SQL drivers may retry
ErrBadConn inside database/sql. Host-wide strict physical budgets need a client/transport
that exposes each actual dispatch; adapter invocation counts cannot guarantee them.

Streaming HTTP/gRPC, SQL/Mongo cursors and S3 downloads retain their existing lifetime
contracts. Headers and CloseSend are not terminal remote completion. RetryUnary/Stream
interceptors deny repeats by default; stream interceptors retry creation only.

## Counting attempts

Count each entry into the handler under retry middleware separately from
each SDK method call. A command can make several connection attempts before
sending any application bytes. A connection can carry multiple requests.
Count sends at an instrumented transport or count requests received by a peer
and label that observation point. Leave unobserved wire attempts unknown.
A peer receipt does not establish that a business operation committed.

For gRPC count stream openings separately from messages. For Redis distinguish
one CommandInvoker call, command attempts within the SDK and calls to the
network dialer. For S3 distinguish a new BodyFactory reader from an SDK
request and each invocation of its HTTP transport.

## Ownership at a retry or fallback boundary

A successful call remains successful even if the context was cancelled.
A failed call retains its partial result on the final attempt or a predicate
veto. RetryIf joins observed cancellation with the provider error even in
these cases. Before discard, the caller owns any returned Lifetime.
Fallback and PredicateFallback also retain the primary result on cancellation
before discard. A rejected fallback returns the original failure.

Once another call is approved, the executor closes the intermediate Lifetime.
If Close fails, execution stops with the canonical partial result, its owner
and the joined provider and cleanup errors. Closing this owner again only
reports the cached outcome. After successful discard, cancellation during
cleanup, backoff or at the next attempt boundary returns an empty AbortResult
with both provider and context errors. No secondary or retry starts once
cancellation is observed. An HTTP StatusError in that error tree is diagnostic
only when the adapter's Lifetime has been discarded. Custom handlers under
RetryIf or fallback must attach a Lifetime covering all intermediate resources.
After that owner closes successfully, the adapter skips its diagnostic error
branch during cleanup. Independently joined errors still transfer their own
resources. Without an owner, joined status responses still require cleanup.
Chain and table fallthrough preserve the final ActionNext reason and routing
metadata, clearing the discarded payload and Lifetime on successful cleanup.

## HTTP handler to RoundTripper

`routeryhttp.NewRoundTripper(handler)` invokes a handler once per `RoundTrip`.
It clones request fields and headers, forwards context and streaming bodies without
buffering, and adds no retries, breaker, or application classification. A nil
request or handler fails with `routery.ErrInvalidConfig`. Rejection and cancellation
close the request body even when the leaf never runs.

A sole `*StatusError`, optionally wrapped by single `Unwrap() error` wrappers,
becomes its HTTP response with nil error, including 429/500, provided that
the response is still live. A previously discarded status remains an error.
Both the original address and the captured body identify a discarded response.
NoBody and values returned by io.NopCloser do not own an underlying stream.
Their equality does not identify a shared close operation.
Distinct empty responses keep their own lifetimes.
When choosing a canonical response, skip those diagnostics before considering
the first live status. Completed cleanup from a nested transport survives
fallback even if the enclosing result has no Lifetime. An ordinary error
without an owner does not establish that a response was closed. Joined causes remain
failures; missing status responses and contradictory payload/status responses are
rejected. Abandoned results are closed without draining; cleanup errors remain
available through `errors.Is`. A result's lifetime is its canonical response owner;
without a lifetime, the response body owns cleanup. Distinct conflicting responses
are released separately. All body references are captured before cleanup.
Share the same pointer across responses for one physical close, including
when the pointed-to implementation contains slices. The adapter recognizes
equal comparable bodies, the same map and identical slice views (same type,
data pointer, length and capacity). Non-comparable structs and functions
have no reliable value identity. Wrap them in one shared pointer. Independent
values are separate owners even when their contents look alike. Handlers must
supply one canonical owner for the payload or, without a payload, the first
live status response. The adapter separately closes additional bodies.
It cannot inspect the callback to find other streams captured by it.
When a retryable handler also closes extra responses in its Lifetime, give
each extra body a shared, idempotent Close before returning it. For example,
use the same `closeExtra := sync.OnceValue(extra.Body.Close)` in the owner's
callback and in the extra body's Close method (see TestJoinedOwners).
Never register a raw, non-idempotent extra Close on both paths.
Rejoining the same discarded status or body does not transfer it again.
Before executor cleanup, the HTTP adapter captures the original payload and
status response identities and their bodies, even if Close clears the fields.
This adapter hook grants no ownership. It also applies when cleanup reports
an error, including during ActionNext fallthrough. The canonical partial
result then retains its cached owner. Independent status responses introduced
by the cleanup error still require their own cleanup. RoundTrip and the
returned Body.Close follow status responses introduced by Close errors, including
nested ones, and combine the causes. Repeating discard on a failed owner
preserves the original cleanup boundary. Nested Routery HTTP adapters
recognize their own wrappers and already completed cleanup in the error tree.
Two distinct Routery wrappers retain independent lifetimes even when the
underlying values compare equal. When the wrappers share a reader,
automatic cleanup defers to a single explicit owner in the same batch,
including one reached through an upload. Nested clients each run their
completion hooks while sharing the close of the innermost reader.
This also applies to a client response used directly as a request body,
including when intermediate adapters forward the request or defer cleanup.
Once the handler closes the request body, the adapter rejects delivery of
that same wrapper, even when the underlying reader cannot be compared.
The same rule applies after a nested request closes its upload automatically
on rejection or when the caller closes its response.
Returning the open request body as a response does not disable the client's
physical Close. Its error remains observable through the response owner.
With only automatic owners the adapter closes the reader once as well.
Directly closing a NewRouteHandler result within the current handler context
also records its response and reader for the enclosing transport.
This includes a wrapper reported by Close after the adapter has already
closed the raw stream as an upload or response.
Forwarding through another adapter preserves the original response identity
even if its owner clears Body. When one wraps the other, cleanup prefers
the outermost owner over a pending raw alias, regardless of error order.
Cleanup checks pending bodies against newly reported discards before closing.
A repeated response address with an indistinguishable body is processed once.
Independent responses can each carry an opaque reader of the same type.
Cleanup tracks that type with the original response address, even if a
handler later assigns a closed upload to the response field.
An early upload Close captures its status streams before middleware can clear
or replace Body. A distinct replacement passed to the adapter and the captured
stream both require cleanup. Use pointer readers to distinguish replacements.
This includes a status returned by Close after replacing Body on the same
response, even during intermediate discard or cleanup of an extra status.
Reassigning an extra response to a previously closed stream does not release
the original reader captured before the primary owner ran.
Nested adapters, including response streams used as uploads, inherit the
enclosing cleanup's pending and completed responses and streams
so a status reported by Close cannot re-enter the active owner.
Before delivery the adapter checks the reader through all Routery response
wrappers. A closed reader prevents delivery even if a different wrapper still
has its own upload to close. When an automatic wrapper refers back to the
active response, cleanup closes its independent upload and keeps its error.
The enclosing queue handles a nested Close error after that callback has
returned. When NewRouteHandler owns an already closed reader, its lifetime
still runs completion hooks without closing the same stream again.
Client.Do closes a response on redirect rejection. NewRouteHandler records that
response and stream in the current transport context so even a status from
CheckRedirect cannot return or close them again. The adapter captures the stream
before the client closes it, even when Close clears Body. For an opaque
transport reader, a status referencing that original response is also
diagnostic after rejection, regardless of Client.Timeout. Returning the exact
http.ErrUseLastResponse sentinel keeps the response available to the caller.
With a nil CheckRedirect the adapter records intermediate responses and
leaves the standard client's limit of ten consecutive requests in place.
Per-attempt transport tracking includes redirects rejected before CheckRedirect
by an invalid Location or a failing GetBody. It forwards cancellation to the
underlying transport, including CancelRequest for older clients. With
Client.Timeout the adapter also records the client wrapper before the
intermediate stream closes, so copies of the response remain diagnostic.
For a final response the adapter tracks the transport reader separately
from the timeout wrapper. Reads still go through the client and Close stops
the timer even if another owner has already closed the shared reader.
The client wrapper in a CheckRedirect response copy identifies the same
stream as the final owner after ErrUseLastResponse. The copy does not
grant another Close. When a transport omits a valid empty body the adapter
supplies an independent empty reader per response, so copies of one empty
response cannot be mistaken for an unrelated response.
A wrapper around a closed reader may still own an upload. Cleanup releases
that upload separately and assigns the canonical lifetime to the first live
response, regardless of the order of joined status errors.
When a status from Close refers to a wrapper of the closing response, the
wrapper still releases its independent upload and runs completion hooks.
A synchronous callback that closes that same delivered response on this path
gets nil for the recursive edge. Other callers wait for the combined error.
This rare cycle check uses the goroutine header emitted by the Go 1.27
runtime. Do not delegate a recursive Close to a goroutine and wait for it.
Third-party wrappers must coordinate ownership of their underlying streams.

The returned response is a shallow copy, including for a sole status error.
Only its Body field gets a wrapper. The original field stays intact for owner
cleanup. The stream has one reader and one close path. Do not compare
response addresses or close the original separately. Header, existing Trailer
maps and other reference fields remain shared. Treat headers as read-only,
clone before editing, and read declared trailers only after EOF. A new map
assigned to the original after copying cannot appear in the copy.

Always close the returned response body, including HEAD/204 and zero-length
responses. Close releases the canonical response owner, then the original request
body, once each, retaining joined cleanup errors on repeated/concurrent Close.
If the original upload and response share a stream pointer, the canonical
response owner closes it once, including on rejection. An empty response
still owns its lifetime. Additional responses inherit cleanup information
after that lifetime finishes. A successful retry or fallthrough can consume
a shared upload before the final result. Supply a fresh reader via GetBody
for subsequent attempts. Nested Routery transports treat the original upload
as part of the delivered response's cleanup even when referenced separately
in a joined error. When siblings share an upload, the first upload owner closes it.
If a sibling has the same stream as its response body, the response owner
takes priority in either order. Forwarding a request leaves one upload
close outstanding until the nested response closes. This priority also
applies to responses passed as another request's upload. The request clone
carries the discard history for one RoundTrip only. A successful fallback
retains cleanup information even for a GET with no request body. Nested operations
start with a snapshot of earlier discards from the cloned request context
and return only new cleanup information while the parent handler runs.
Before a shared lifetime closes multiple delivered responses, the adapter
records their identities together. A status from one close callback cannot
re-enter its sibling through the same cleanup path. When two callbacks
report the same additional stream, only one closes it. This includes shared
uploads discovered during concurrent cleanup. The enclosing adapter collects
statuses from sibling callbacks before it closes additional responses, even
when middleware falls through. A nested Close reports completed cleanup to
the active parent on success and failure. Nested uploads wait for pending
responses so a deeper status can identify their response owner. The adapter checks the response
address before reading a Body field that another callback may clear.
An inner transport
that rejects a result reports its cleanup to the enclosing handler even
if that handler extracts the status or recovers without returning the error. Independent calls that share a stream must
coordinate Close themselves. A reference back to an active response through the upload
does not suppress the nested response's own lifetime or slot release.
This covers successful middleware short-circuits and a `GetBody` factory whose
attempt body differs from the original. Receiving headers does not close either
owner: upload and response reading may still be active. Reader concurrency is
subject to the underlying reader's contract.

For composition with `NewRouteHandler`, use a separate leaf `http.Client` and an
outer client with `NewRoundTripper` as its transport; never wire the outer client
back into its own handler. `NewRouteHandler` requires replayable request bodies:
call `PrepareRequest` explicitly before that composition when `GetBody` is absent.
A handler wrapping a leaf `RoundTripper` directly can accept streaming POST without
`GetBody`. HTTP status conversion happens after middleware, so a breaker/retry
middleware around `NewRouteHandler` still sees `StatusError`. Applications retain
responsibility for transport failure classification and retry/idempotency policy.

`TestRoundTripperConsumerFixture` exercises a second standard `http.Client`
consumer with GET 500 and delayed body. The external-package regressions use only
public APIs and preserve the Kosmify host adapter's request, partial-result,
lifetime and cleanup-error contracts without changing product wiring.

## HTTP operation identity

Treat the original request as an immutable template. NewRouteHandler stores
that pointer in StatusError.Request. The clone sent by Client.Do and the
response's Request cannot establish operation identity.

| Failure | Automatic permission | Explicit RetryPolicy |
|---|---|---|
| Sole 429, 502, 503 or 504 on the original template | GET (including an empty method), HEAD, OPTIONS or PUT | Other methods require host evidence |
| Same codes on another template, even another GET | Never | Evidence for the entire original operation |
| Plain EOF, unexpected EOF or network failure without nested status | Same method list on the original template | Other methods require host evidence |
| Missing template, ambiguous causes, conflicting response code, cancellation, deadline, other status, or either body without replay support | Never | Never |

A replayable body is absent, http.NoBody or backed by GetBody. Predicates
neither read nor close bodies. RetryIf closes the discarded intermediate
result. Close the final body even on a status error. Only ProvenNotExecuted
or VerifiedDeduplication for the original operation permits an exception.
An idempotency header alone proves neither. PUT is idempotent but can change
state (RFC 9110 §9.2.2). DELETE has no automatic permission.
For a composite write and lookup, put RetryIf around the lookup alone.
A single cause inside errors.Join retains its classification. Multiple causes
or a custom As projection of a status, URL error or network error veto replay.
Wrap the concrete cause with Unwrap instead. A network error such as
net.DNSError can be the final cause even if its Unwrap returns nil.
An unmarked transport error cannot tell the predicate which step failed.

For effectful requests return http.ErrUseLastResponse from CheckRedirect
on both clients. Either client can otherwise send a second POST on 307/308.
The inner redirect can occur in one handler invocation. The outer one starts
another RoundTrip. A standard http.Transport can itself retry on a reused
connection. Without wire observations the count of actual sends is unknown.
Verify both client settings in the consuming application.
