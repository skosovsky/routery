// Package routeryotel provides optional OpenTelemetry tracing middleware.
//
// [Tracing] ends one invocation span when its handler returns. A result may
// still own an open stream and a bulkhead permit. Close the result Lifetime
// and record settlement separately in the host. A late provider receipt may
// refine the same attempt. Sampling must never decide whether to account for it.
//
// Inject a tracer from the application's shared provider. The application owns
// SDK shutdown. Use fixed span names and explicitly allowlisted attributes.
// The middleware reserves routery.action and uses a bounded error status.
// Client and transport retries are outside the invocation span count.
package routeryotel
