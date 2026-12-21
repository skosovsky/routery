# Local SDK attempt measurements

Go 1.27.5, Darwin arm64, standalone modules. The [dependency table](dependencies.tsv)
compares the 78 entries for these adapters from task 04 with the new graphs,
including one new entry. Package counts include test variants. The parent
column records module graph edges, including lower requirements that do not
win version selection. No live provider, server limit or retirement date
was verified. These observations cover the client cases in R03, R05 and R09
of the December 18 upstream review.

## gRPC

| grpc-go | Streamer calls | Accepted TCP connections | HTTP/2 requests received | Retry predicates | Transport read | RecvMsg |
|---|---:|---:|---:|---:|---|---|
| 1.84.0 | 1 | 1 | 1 | 0 | unexpected EOF | Internal, unexpected EOF |
| 1.85.0 | 1 | 1 | 1 | 0 | unexpected EOF | Internal, unexpected EOF |
| 1.86.0 | 1 | 1 | 1 | 0 | unexpected EOF | Internal, unexpected EOF |

One application stream call in TestTruncatedServerMessage sent one request
message, half-closed the send side and received headers. The TLS peer sent
a length of five, two payload bytes and an OK trailer. Actual connect calls
and individual network writes were not measured. In separate copies of
each SDK, the transport's TestReadPartialMessageEOF with two buffered bytes
and a five-byte read returned io.ErrUnexpectedEOF. The status returned by
RecvMsg did not match that sentinel via errors.Is. This fixture showed the
same behavior on both sides of 1.85.0. A synthetic opening failure in
TestStreamOpeningRetry instead produced Unavailable, one predicate call
and a second opening that succeeded. It made no network calls.

grpc-go 1.86.0 still requires github.com/golang/protobuf and the deprecated
GoogleCloudPlatform GCP detector. google.golang.org/protobuf also requires
the former. Neither deprecated package is imported by these adapter builds.
Track removal with the parent SDKs. The standalone graph dropped the
cloud.google.com/go/auth edge and gained the OTel log module.

## Redis

| go-redis / miniredis | Dialer | MaxRetries | Command attempts | Dialer calls | Unmodified ms | Counted ms | Error |
|---|---|---:|---:|---:|---:|---:|---|
| 9.22.0 / 2.39.0 | default | 2 | 3 | 9 | 71.01 | 74.34 | ECONNREFUSED |
| 9.24.1 / 2.41.0 | default | 2 | 1 | 3 | 23.27 | 24.75 | ECONNREFUSED |
| 9.22.0 / 2.39.0 | default | -1 | 1 | 3 | 23.07 | 25.54 | ECONNREFUSED |
| 9.24.1 / 2.41.0 | default | -1 | 1 | 3 | 22.64 | 24.90 | ECONNREFUSED |
| 9.22.0 / 2.39.0 | custom | 2 | 3 | 9 | 67.27 | 96.23 | EOF |
| 9.24.1 / 2.41.0 | custom | 2 | 3 | 9 | 65.03 | 69.39 | EOF |
| 9.22.0 / 2.39.0 | custom | -1 | 1 | 3 | 22.31 | 25.77 | EOF |
| 9.24.1 / 2.41.0 | custom | -1 | 1 | 3 | 21.96 | 22.43 | EOF |

Each row used one standalone Client, one handler invocation and one GET. The default dialer
attempted to connect to a closed IPv4 loopback port. All attempts failed. The custom dialer returned EOF
without opening a socket. No Redis command reached a server. In SDK copies,
atomic counters recorded baseClient._process entries and calls immediately
before net.Dialer.DialContext. The custom control counted its own calls.
Internal counts in the unmodified SDK remain unknown. The observed causes,
GET counts and custom counts agreed. Each time is the median of three runs
under the race detector. DialerRetries was 3, DialTimeout 100 ms, dial
backoff 10 ms, command backoff disabled and context deadline 3 s.
These are local failure durations, not network latency predictions.

go-redis brings cpuid and xxh3 into the graph. The chzyer edges come
from gopher-lua and the YAML edge from go.uber.org/atomic. None supplied
a compiled package in this test closure.

### Cluster retry control

On go-redis 9.24.1, TestIntegrationClusterCommandAttempts uses a local
single-node slot map and a miniredis hook that returns TRYAGAIN before
executing INCR. With MaxRetries set to -1 and one handler invocation,
the peer received four commands at the default MaxRedirects (0) and one
with MaxRedirects set to -1. Neither case incremented the key. This test
counts command receipts independently of TCP connections and host retries.

## S3

| S3 / Smithy | ListObjectVersions calls | HTTP client calls | Response | Versions | Delete markers |
|---|---:|---:|---|---|---|
| 1.114.0 / 1.28.2 | 1 | 1 | 200 | A/v1, C/v3 | B/d2, D/d4 |
| 1.119.2 / 1.31.2 | 1 | 1 | 200 | A/v1, C/v3 | B/d2, D/d4 |

TestInterleavedVersions invoked the SDK directly with synthetic credentials
and alternating XML elements A, B, C, D. Both versions kept all four entries
in this fixture. The HTTP stub made zero connections and zero wire sends.
The Put example sent one request to a local stub. TestPreparedPutNeedsEvidence
observed one handler call and one upload on SlowDown without permission to
repeat. TestInterruptedDownload observed one GetObject call, unexpected EOF,
zero predicate calls and a busy slot until Close. Those two adapter tests use
fakes and do not measure an SDK's internal attempts.
