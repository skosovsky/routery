package routeryhttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/skosovsky/routery"
)

type operationCase struct {
	name          string
	nested, local bool
	posts, gets   int
}

func TestPostEvidence(t *testing.T) {
	for _, tc := range []operationCase{
		{"direct", false, false, 1, 0}, {"outer", true, false, 1, 1}, {"lookup", true, true, 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(t)
		})
	}
}

type untouchedBody struct{}

func (untouchedBody) Read([]byte) (int, error) { panic("predicate read body") }
func (untouchedBody) Close() error             { panic("predicate closed body") }

func TestOperationEvidence(t *testing.T) {
	// Arrange.
	post := replayableRequest(t, http.MethodPost, true)
	post.Header.Set("Idempotency-Key", "alone")
	get := replayableRequest(t, http.MethodGet, true)
	post.Body = untouchedBody{}
	get.Body = untouchedBody{}
	status := func(r *http.Request) *StatusError {
		return &StatusError{
			Request:  r,
			Code:     503,
			Response: &http.Response{StatusCode: http.StatusServiceUnavailable, Body: untouchedBody{}},
		}
	}
	for _, pair := range [][2]*http.Request{{post, get}, {get, post}, {get, get.Clone(t.Context())}, {post, post}} {
		original, other := pair[0], pair[1]
		failure := fmt.Errorf("lookup: %w", status(other))
		if DefaultRetryPolicy(t.Context(), original, failure) {
			t.Fatal("automatic replay")
		}
		for _, proof := range []ReplaySafety{UnsafeReplay, ProvenNotExecuted, VerifiedDeduplication, 99} {
			calls := 0
			policy := RetryPolicy(func(_ context.Context, r *http.Request, err error) ReplaySafety {
				calls++
				if r != original || !errors.Is(err, failure) {
					t.Fatal("wrong operation")
				}
				return proof
			})
			// Act.
			allowed := policy(t.Context(), original, failure)
			// Assert.
			if calls != 1 || allowed != (proof == ProvenNotExecuted || proof == VerifiedDeduplication) {
				t.Fatalf("calls=%d proof=%d allowed=%v", calls, proof, allowed)
			}
		}
	}
}

func TestReplayVetoes(t *testing.T) {
	// Arrange.
	get := replayableRequest(t, http.MethodGet, true)
	good := &StatusError{Request: get, Code: 503}
	bad := &StatusError{Request: get, Code: 400}
	var missing *StatusError
	policy := RetryPolicy(func(context.Context, *http.Request, error) ReplaySafety {
		t.Fatal("unexpected evidence request")
		return VerifiedDeduplication
	})
	for _, err := range []error{
		missing, errors.Join(good, bad), errors.Join(bad, good), errors.Join(good, context.Canceled),
		errors.Join(io.EOF, good), bad,
		&StatusError{Code: 503},
		&StatusError{Code: 503, Request: replayableRequest(t, http.MethodGet, false)},
		&StatusError{Code: 503, Request: get, Response: &http.Response{StatusCode: http.StatusBadRequest}},
	} {
		// Act and assert.
		if DefaultRetryPolicy(t.Context(), get, err) || policy(t.Context(), get, err) {
			t.Fatalf("accepted %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, p := range []routery.RetryPredicate[*http.Request]{DefaultRetryPolicy, policy} {
		if p(ctx, get, good) || p(t.Context(), nil, good) ||
			p(t.Context(), replayableRequest(t, http.MethodPost, false), good) {
			t.Fatal("ignored veto")
		}
	}
}

type redirectCase struct {
	name          string
	inner, outer  bool
	rounds, sends int
}

func TestRedirectAudit(t *testing.T) {
	for _, code := range []int{307, 308} {
		for _, tc := range []redirectCase{
			{"standard", false, false, 1, 2}, {"inner", true, false, 2, 2}, {"outer", false, true, 1, 2}, {"both", true, true, 1, 1},
		} {
			t.Run(fmt.Sprintf("%d/%s", code, tc.name), func(t *testing.T) {
				tc.check(t, code)
			})
		}
	}
}

func TestReplayLimitBeforeTransport(t *testing.T) {
	// Arrange.
	sends := 0
	leaf := NewRouteHandler(&http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		sends++
		return nil, io.EOF
	})})
	req := replayableRequest(t, http.MethodPost, false)
	// Act.
	prepared, err := PrepareRequest(req, WithMaxReplayBodyBytes(2))
	if err == nil {
		_, err = leaf(routery.NewRouteCall(t.Context(), prepared))
	}
	// Assert.
	if !errors.Is(err, ErrReplayBodyTooLarge) || sends != 0 {
		t.Fatal(err, sends)
	}
}

func (tc operationCase) check(t *testing.T) {
	t.Helper()
	// Arrange.
	post := mustNewRequest(t, http.MethodPost, strings.NewReader("payload"))
	get := mustNewRequest(t, http.MethodGet, nil)
	posts, gets := 0, 0
	leaf := NewRouteHandler(
		&http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			code := 503
			if r.Method == http.MethodPost {
				posts++
				_ = r.Body.Close()
				if tc.nested {
					code = 200
				}
			} else {
				gets++
				if gets == 2 {
					code = 200
				}
			}
			return &http.Response{Request: r, StatusCode: code, Body: http.NoBody}, nil
		})},
	)
	retry := routery.RetryIf[*http.Request, routery.BasicKind, routery.BasicReason, *http.Response](
		2,
		0,
		DefaultRetryPolicy,
	)
	lookup := leaf
	if tc.local {
		lookup = retry(leaf)
	}
	var op routery.BasicRouteHandler[*http.Request, *http.Response] = func(c routery.RouteCall[*http.Request]) (routery.BasicRouteResult[*http.Response], error) {
		out, err := leaf(c)
		if err != nil {
			return out, err
		}
		if err = out.Lifetime.Close(); err != nil {
			return out, err
		}
		return lookup(routery.NewRouteCall(c.Context, get))
	}
	if !tc.local {
		op = retry(op)
	}
	// Act.
	result, err := op(routery.NewRouteCall(t.Context(), post))
	// Assert.
	if closeErr := result.Lifetime.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if posts != tc.posts || gets != tc.gets || (err == nil) != tc.local {
		t.Fatalf("POST=%d GET=%d err=%v", posts, gets, err)
	}
}

func (tc redirectCase) check(t *testing.T, code int) {
	t.Helper()
	// Arrange.
	rounds, handlers, sends, deliveries := 0, 0, 0, 0
	var bodies []*trackingReadCloser
	stop := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	inner := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		sends++
		data, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err == nil && r.Method == http.MethodPost && string(data) == "payload" {
			deliveries++
		}
		body := &trackingReadCloser{}
		bodies = append(bodies, body)
		response := &http.Response{Request: r, StatusCode: http.StatusOK, Body: body, Header: make(http.Header)}
		if r.URL.Path != "/next" {
			response.StatusCode = code
			response.Header.Set("Location", "/next")
		}
		return response, nil
	})}
	if tc.inner {
		inner.CheckRedirect = stop
	}
	leaf := NewRouteHandler(inner)
	adapter := NewRoundTripper(
		func(c routery.RouteCall[*http.Request]) (routery.BasicRouteResult[*http.Response], error) {
			handlers++
			return leaf(c)
		},
	)
	outer := &http.Client{
		Transport: roundTripperFunc(
			func(r *http.Request) (*http.Response, error) { rounds++; return adapter.RoundTrip(r) },
		),
	}
	if tc.outer {
		outer.CheckRedirect = stop
	}
	request := mustNewRequest(t, http.MethodPost, strings.NewReader("payload"))
	// Act.
	response, err := outer.Do(request)
	// Assert.
	if err != nil {
		t.Fatal(err)
	}
	if err = response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	want := 200
	if tc.sends == 1 {
		want = code
	}
	if rounds != tc.rounds || handlers != tc.rounds || sends != tc.sends || deliveries != tc.sends ||
		response.StatusCode != want {
		t.Fatalf(
			"outer=%d handler=%d inner=%d deliveries=%d status=%d",
			rounds,
			handlers,
			sends,
			deliveries,
			response.StatusCode,
		)
	}
	for _, body := range bodies {
		if body.closes.Load() != 1 {
			t.Fatal("response ownership")
		}
	}
}

func TestOriginalTemplateMatrix(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodDelete, http.MethodPost, "get"} {
		// Arrange.
		req := replayableRequest(t, method, true)
		want := method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions ||
			method == http.MethodPut
		for _, code := range []int{429, 502, 503, 504} {
			failure := &StatusError{Code: code, Request: req}
			// Act.
			automatic := DefaultRetryPolicy(t.Context(), req, failure)
			withoutEvidence := RetryPolicy(nil)(t.Context(), req, failure)
			// Assert.
			if automatic != want || withoutEvidence != want {
				t.Fatalf("%s %d: %t %t", method, code, automatic, withoutEvidence)
			}
		}
	}
}

type conflictingStatusError struct {
	cause      error
	projection *StatusError
}

func (e conflictingStatusError) Error() string { return "conflicting status" }
func (e conflictingStatusError) Unwrap() error { return e.cause }
func (e conflictingStatusError) As(target any) bool {
	p, ok := target.(**StatusError)
	if ok {
		*p = e.projection
	}
	return ok
}

func TestUnreliableErrorChain(t *testing.T) {
	// Arrange.
	req := mustNewRequest(t, http.MethodGet, nil)
	masked := conflictingStatusError{
		cause:      &StatusError{Request: req, Code: 400},
		projection: &StatusError{Request: req, Code: 503},
	}
	var empty *url.Error
	for name, failure := range map[string]error{"conflict": masked, "typed nil": empty, "wrapped nil": fmt.Errorf("wrapped: %w", empty)} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			policy := RetryPolicy(
				func(context.Context, *http.Request, error) ReplaySafety { calls++; return VerifiedDeduplication },
			)
			// Act.
			automatic := DefaultRetryPolicy(t.Context(), req, failure)
			explicit := policy(t.Context(), req, failure)
			// Assert.
			if automatic || explicit || calls != 0 {
				t.Fatal(automatic, explicit, calls)
			}
		})
	}
}

func TestSingleTransportCause(t *testing.T) {
	// Arrange.
	req := mustNewRequest(t, http.MethodGet, nil)
	client := &http.Client{
		Transport: NewRoundTripper(
			func(routery.RouteCall[*http.Request]) (routery.BasicRouteResult[*http.Response], error) {
				return routery.BasicRouteResult[*http.Response]{}, io.EOF
			},
		),
	}
	// Act.
	response, err := client.Do(req)
	// Assert.
	if response != nil {
		_ = response.Body.Close()
		t.Fatal("unexpected response")
	}
	if !errors.Is(err, io.EOF) || !DefaultRetryPolicy(t.Context(), req, err) ||
		!RetryPolicy(nil)(t.Context(), req, err) {
		t.Fatal(err)
	}
}

type nilProjectionError struct{}

func (nilProjectionError) Error() string { return "missing URL error" }
func (nilProjectionError) Unwrap() error { return io.EOF }
func (nilProjectionError) As(target any) bool {
	p, ok := target.(**url.Error)
	if ok {
		*p = nil
	}
	return ok
}

func TestTerminalNetworkError(t *testing.T) {
	// Arrange.
	get := mustNewRequest(t, http.MethodGet, nil)
	post := mustNewRequest(t, http.MethodPost, nil)
	dns := &net.DNSError{Err: "temporary", IsTemporary: true}
	for _, err := range []error{dns, &url.Error{Err: &net.OpError{Err: dns}}} {
		calls := 0
		policy := RetryPolicy(
			func(context.Context, *http.Request, error) ReplaySafety { calls++; return VerifiedDeduplication },
		)
		// Act.
		read := DefaultRetryPolicy(t.Context(), get, err)
		write := policy(t.Context(), post, err)
		// Assert.
		if !read || !write || calls != 1 {
			t.Errorf("GET=%t POST=%t evidence=%d", read, write, calls)
		}
	}
}

func TestMissingTransportProjection(t *testing.T) {
	// Arrange.
	get := mustNewRequest(t, http.MethodGet, nil)
	// Act.
	decision := DefaultRetryPolicy(t.Context(), get, nilProjectionError{})
	// Assert.
	if decision {
		t.Fatal("missing URL error permitted replay")
	}
}

type nilNetworkProjectionError struct{}

func (nilNetworkProjectionError) Error() string { return "missing network error" }
func (nilNetworkProjectionError) As(target any) bool {
	p, ok := target.(*net.Error)
	if ok {
		*p = (*net.OpError)(nil)
	}
	return ok
}

func TestMissingNetworkProjection(t *testing.T) {
	// Arrange.
	req := mustNewRequest(t, http.MethodGet, nil)
	policy := RetryPolicy(func(context.Context, *http.Request, error) ReplaySafety {
		t.Fatal("unexpected callback")
		return ProvenNotExecuted
	})
	// Act and assert.
	for _, failure := range []error{nilNetworkProjectionError{}, nilProjectionError{}} {
		if DefaultRetryPolicy(t.Context(), req, failure) || policy(t.Context(), req, failure) {
			t.Fatal("invalid projection")
		}
	}
}
