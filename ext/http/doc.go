// Package routeryhttp adapts net/http clients and routery [RouteHandler] values.
// NewRoundTripper provides the reverse adapter with caller-owned response lifetime;
// it invokes once, does not prepare bodies, and maps sole StatusError to a response.
//
// The adapter returns *[http.Response] payloads for successful (2xx) calls. For non-2xx responses it returns *StatusError; inspect the
// final response via StatusError.Response when the result retains its Lifetime.
//
// PrepareRequest consumes unprepared bodies before retries or fan-out. It closes
// the source once and returns a new immutable template with independent GetBody
// readers. NewRouteHandler rejects unprepared bodies and never mutates requests.
// Prepared headers and caller-supplied GetBody factories must be concurrency-safe.
//
// Replay buffering is limited to 10 MiB by default. Use
// WithMaxReplayBodyBytes to change the limit; pass 0 to disable it. If the body
// is too large, execution fails before sending the request with
// ErrReplayBodyTooLarge.
//
// The retry predicates never read or close bodies. After approval RetryIf closes
// the intermediate result before waiting. Cancellation after successful cleanup
// leaves no Lifetime. Treat any joined StatusError as diagnostic only in that case.
// On exhausted retries, the final response body
// remains open for the caller. Transport failures are returned as plain errors;
// the original request passed to the handler must be forwarded as req.
//
// HTTP results have an explicit routery.Lifetime tied to Response.Body.Close.
// Timeouts and parallel selection preserve winner ownership until completion or
// close. Always close final response bodies, including StatusError.Response.
//
// StatusError.Request must identify the unchanged original template for
// automatic replay. Keep retries around a nested GET local to that lookup.
// Disable redirects on both the inner and outer clients for writes using
// CheckRedirect returning [http.ErrUseLastResponse].
// DefaultRetryPolicy never retries POST/PATCH based solely on status 503.
// Technical body replayability does not prove idempotency or no remote effect.
// Use an explicit caller-owned replay/deduplication policy for those operations.
//
// RetryAfterHint normalizes Retry-After using explicit receipt time and clock
// provenance. Pass its Hint to the attempt scheduler; it does not grant retry
// permission, choose a scope, or guess vendor reset-header semantics.
// SDK/transport retries, where present, are unobservable at this boundary.
// See docs/adapter-replay-contracts.md for the host retry-owner contract.
package routeryhttp
