// Package routeryredis adapts [github.com/redis/go-redis/v9] clients to [github.com/skosovsky/routery.RouteHandler].
//
// Use [NewRouteHandler] with a [CommandInvoker] that executes a command on a caller-owned Client, ClusterClient or Ring
// and returns a [redis.Cmder] (for example the result of [redis.Client.Get]). The handler evaluates the
// command via [redis.Cmder.Err] and then maps the result with [ScanResult].
//
// Command errors are returned intact, including wrapped or joined [redis.Nil].
// Check all causes before treating a miss as a reason to load from another store.
// [IsTransientError] denies retries for errors containing [redis.Nil].
//
// Use [RetryPolicy] with explicit host evidence to authorize replay.
//
// For ordinary commands, set MaxRetries to -1 on a standalone client.
// A ClusterClient has its own retry loop. Set MaxRedirects to -1 as well
// when the caller must handle redirects and cluster retries.
// Client/SDK retries are unobservable here. Configure one retry owner; see
// docs/adapter-replay-contracts.md in the routery repository for client controls.
// One handler invocation does not promise one physical network attempt.
package routeryredis
