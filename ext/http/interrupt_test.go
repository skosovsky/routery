package routeryhttp_test

import (
	"context"
	"errors"
	"io"
	"net/http"

	"strings"
	"sync/atomic"
	"testing"
	"time"

	r "github.com/skosovsky/routery"
	h "github.com/skosovsky/routery/ext/http"
)

type auditBody struct {
	io.Reader

	closed atomic.Int32
}

func (b *auditBody) Close() error { b.closed.Add(1); return nil }

type auditReadError struct{}

func (auditReadError) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestAuditStopReading(t *testing.T) {
	for _, mode := range []string{"method", "closure"} {
		t.Run(mode, func(t *testing.T) { checkInterruptedBody(t, mode) })
	}
}
func checkInterruptedBody(t *testing.T, mode string) {
	t.Helper()
	// Arrange. Same owner, either bound method or cleanup via its original response.
	var calls, predicates atomic.Int32
	entered := make(chan struct{}, 3)
	var body *auditBody
	handler := func(_ r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		calls.Add(1)
		body = &auditBody{Reader: io.MultiReader(strings.NewReader("prefix"), auditReadError{})}
		resp := &http.Response{StatusCode: http.StatusOK, Body: body}
		result := r.BasicHandled(resp)
		cleanup := resp.Body.Close
		if mode == "closure" {
			cleanup = func() error { return resp.Body.Close() }
		}
		result.Lifetime = r.NewLifetime(func() error { entered <- struct{}{}; return cleanup() })
		return result, nil
	}
	retry := r.RetryIf[*http.Request, r.BasicKind, r.BasicReason, *http.Response](
		3,
		0,
		func(context.Context, *http.Request, error) bool { predicates.Add(1); return true },
	)
	limit := r.Bulkhead[*http.Request, r.BasicKind, r.BasicReason, *http.Response](1)
	transport := h.NewRoundTripper(limit(retry(handler)))
	get := func(ctx context.Context) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.invalid", nil)
		if err != nil {
			t.Fatal(err)
		}
		return transport.RoundTrip(req)
	}

	// Act. Receive headers, try another request, read a partial response, cancel and close.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	resp, err := get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	busyResponse, busy := get(t.Context())
	if busyResponse != nil {
		_ = busyResponse.Body.Close()
		t.Fatal("unexpected response")
	}
	data, readErr := io.ReadAll(resp.Body)
	cancel()
	done := make(chan error, 1)
	go func() { done <- resp.Body.Close() }()

	// Assert. No retry on partial output. Close must release the permit before another call.
	if !errors.Is(busy, r.ErrBulkheadFull) || string(data) != "prefix" || !errors.Is(readErr, io.ErrUnexpectedEOF) ||
		calls.Load() != 1 ||
		predicates.Load() != 0 {
		t.Fatalf("busy=%v data=%q err=%v calls=%d predicates=%d", busy, data, readErr, calls.Load(), predicates.Load())
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("cleanup never entered")
	}
	select {
	case closeErr := <-done:
		if closeErr != nil || body.closed.Load() != 1 {
			t.Fatalf("close=%v closes=%d", closeErr, body.closed.Load())
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("Close did not release the response")
	}
	next, err := get(t.Context())
	if err != nil || calls.Load() != 2 {
		t.Fatalf("next=%v calls=%d", err, calls.Load())
	}
	if err := next.Body.Close(); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkAuditClose(b *testing.B) {
	b.Run("1KiB", func(b *testing.B) { benchmarkClose(b, 1024) })
	b.Run("1MiB", func(b *testing.B) { benchmarkClose(b, 1<<20) })
}

func benchmarkClose(b *testing.B, size int) {
	// Arrange. Share immutable input, always consume and close a fresh response.
	payload := strings.Repeat("x", size)
	req, err := http.NewRequestWithContext(b.Context(), http.MethodGet, "https://example.invalid", nil)
	if err != nil {
		b.Fatal(err)
	}
	rt := h.NewRoundTripper(func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(payload))}
		result := r.BasicHandled(resp)
		result.Lifetime = r.NewLifetime(resp.Body.Close)
		return result, nil
	})
	dst := make([]byte, 32768)
	b.ReportAllocs()
	for b.Loop() {
		// Act.
		resp, err := rt.RoundTrip(req)
		if err != nil {
			b.Fatal(err)
		}
		var n int
		for {
			nr, readErr := resp.Body.Read(dst)
			n += nr
			if errors.Is(readErr, io.EOF) {
				break
			}
			if readErr != nil {
				b.Fatal(readErr)
			}
		}
		closeErr := resp.Body.Close()
		// Assert.
		if n != size || closeErr != nil {
			b.Fatal(n, closeErr)
		}
	}
}

func TestLiveBody(t *testing.T) {
	// Arrange
	calls := 0
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.invalid/r", nil)
	if err != nil {
		t.Fatal(err)
	}
	leaf := h.NewRouteHandler(&http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("part")),
			Request:    req,
		}, nil
	})})
	handler := r.ApplyRoute(
		leaf,
		r.Bulkhead[*http.Request, r.BasicKind, r.BasicReason, *http.Response](1),
		r.RetryIf[*http.Request, r.BasicKind, r.BasicReason, *http.Response](2, 0, h.DefaultRetryPolicy),
	)
	// Act
	a, err := r.InvokeRouteHandler(t.Context(), req, handler)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Payload.Body.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	_, blocked := r.InvokeRouteHandler(t.Context(), req, handler)
	if err = a.Payload.Body.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := r.InvokeRouteHandler(t.Context(), req, handler)
	if err != nil {
		t.Fatal(err)
	}
	// Assert
	if e := b.Lifetime.Close(); e != nil {
		t.Fatal(e)
	}
	if !errors.Is(blocked, r.ErrBulkheadFull) || calls != 2 {
		t.Fatal(blocked, calls)
	}
}
