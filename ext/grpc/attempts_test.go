package routerygrpc

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/status"
)

func TestStreamOpeningRetry(t *testing.T) {
	t.Parallel()
	// Arrange.
	var opens, checks int
	want := &failedEstablishedStream{}
	open := func(context.Context, *grpc.StreamDesc, *grpc.ClientConn, string, ...grpc.CallOption) (grpc.ClientStream, error) {
		opens++
		if opens == 1 {
			return nil, status.Error(codes.Unavailable, "opening")
		}
		return want, nil
	}
	intercept := RetryStreamInterceptor(
		InterceptorOptions{Attempts: 2, Predicate: func(_ context.Context, _ any, err error) bool {
			checks++
			return status.Code(err) == codes.Unavailable
		}},
	)
	// Act.
	got, err := intercept(t.Context(), nil, nil, "/test/open", open)
	// Assert.
	if err != nil || got != want || opens != 2 || checks != 1 {
		t.Fatalf("opens=%d predicates=%d error=%v", opens, checks, err)
	}
}

func TestUnaryVetoAndCancellation(t *testing.T) {
	t.Parallel()
	for _, cancelled := range []bool{false, true} {
		t.Run(map[bool]string{false: "nil", true: "cancelled"}[cancelled], func(t *testing.T) {
			t.Parallel()
			// Arrange.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			opts := InterceptorOptions{Attempts: 3}
			if cancelled {
				opts.Predicate = func(context.Context, any, error) bool { return true }
			}
			calls := 0
			failure := status.Error(codes.Unavailable, "failed")
			invoke := func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
				calls++
				if cancelled {
					cancel()
				}
				return failure
			}
			// Act.
			err := RetryUnaryInterceptor(opts)(ctx, "/test/unary", nil, nil, nil, invoke)
			// Assert.
			if calls != 1 || !errors.Is(err, failure) || errors.Is(err, context.Canceled) != cancelled {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestTruncatedServerMessage(t *testing.T) {
	t.Parallel()
	// Arrange. A valid end-of-stream trailer follows two of five promised bytes.
	var peers, connections, opens, checks atomic.Int32
	peer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peers.Add(1)
		if r.ProtoMajor != 2 {
			t.Errorf("got %s", r.Proto)
		}
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status")
		w.WriteHeader(http.StatusOK)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		if _, err := w.Write([]byte{0, 0, 0, 0, 5, 8, 1}); err != nil {
			t.Error(err)
		}
		w.Header().Set("Grpc-Status", "0")
	}))
	peer.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	peer.EnableHTTP2 = true
	peer.StartTLS()
	defer peer.Close()
	roots := x509.NewCertPool()
	roots.AddCert(peer.Certificate())
	creds := credentials.NewTLS(&tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12})
	observe := func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, next grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		opens.Add(1)
		return next(ctx, desc, cc, method, opts...)
	}
	retry := RetryStreamInterceptor(
		InterceptorOptions{
			Attempts:  3,
			Predicate: func(context.Context, any, error) bool { checks.Add(1); return true },
		},
	)
	conn, err := grpc.NewClient(
		"passthrough:///"+peer.Listener.Addr().String(),
		grpc.WithTransportCredentials(creds),
		grpc.WithDisableRetry(),
		grpc.WithChainStreamInterceptor(retry, observe),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// Act.
	stream, err := conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, "/test/partial")
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SendMsg(&grpc_testing.Empty{}); err != nil {
		t.Fatal(err)
	}
	if err = stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	if _, err = stream.Header(); err != nil {
		t.Fatal(err)
	}
	err = stream.RecvMsg(&grpc_testing.Empty{})
	// Assert.
	t.Logf(
		"opens=%d connections=%d requests=%d predicates=%d RecvMsg=%v unexpectedEOF=%t",
		opens.Load(),
		connections.Load(),
		peers.Load(),
		checks.Load(),
		err,
		errors.Is(err, io.ErrUnexpectedEOF),
	)
	if status.Code(err) != codes.Internal || status.Convert(err).Message() != io.ErrUnexpectedEOF.Error() ||
		opens.Load() != 1 ||
		checks.Load() != 0 ||
		peers.Load() != 1 ||
		connections.Load() != 1 {
		t.Fatal("unexpected receive result or retry")
	}
}
