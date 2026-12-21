package routeryhttp_test

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	r "github.com/skosovsky/routery"
	h "github.com/skosovsky/routery/ext/http"
)

func TestDiscardedStatusCleanup(t *testing.T) {
	for _, payload := range []bool{false, true} {
		for _, failure := range []error{nil, errors.New("failed discard")} {
			for _, mode := range []string{"retry", "fallback", "predicate"} {
				t.Run(mode, func(t *testing.T) {
					checkDiscardedStatus(t, mode, failure, payload)
				})
			}
		}
	}
}

func checkDiscardedStatus(t *testing.T, mode string, failure error, payload bool) {
	t.Helper()
	// Arrange
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := requestFor(t, http.MethodGet, nil).WithContext(ctx)
	body := stream("retry", nil)
	cleanupErr := errors.New("sibling cleanup")
	sibling := stream("other", cleanupErr)
	calls := 0
	var status *h.StatusError
	var cause error
	base := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		calls++
		out := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
		out.Lifetime = r.NewLifetime(func() error {
			err := body.Close()
			status.Response.Body = nil
			return errors.Join(err, failure)
		})
		out.Lifetime.OnClose(cancel)
		resp := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: body}
		status = &h.StatusError{Request: c.Request, Response: resp, Code: http.StatusServiceUnavailable}
		cause = status
		if payload {
			out.Payload, out.HasPayload = resp, true
			cause = errors.New("failed validation")
		}
		return out, cause
	}
	handler := r.RetryIf[*http.Request, r.BasicKind, r.BasicReason, *http.Response](
		2,
		0,
		func(ctx context.Context, req *http.Request, err error) bool {
			return payload || h.DefaultRetryPolicy(ctx, req, err)
		},
	)(
		base,
	)
	if mode == "fallback" {
		handler = r.Fallback(base, base)
	}
	if mode == "predicate" {
		handler = r.PredicateFallback(base, base, func(error) bool { return true })
	}
	outer := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		result, err := handler(c)
		other := &h.StatusError{
			Response: &http.Response{Body: sibling, StatusCode: http.StatusBadGateway},
			Code:     http.StatusBadGateway,
		}
		alias := &h.StatusError{Response: &http.Response{Body: body}, Code: status.Code}
		return result, errors.Join(status, err, other, status, alias)
	}
	// Act
	response, err := h.NewRoundTripper(outer).RoundTrip(req)
	// Assert
	if response != nil {
		_ = response.Body.Close()
		t.Fatal("joined response")
	}
	if !errors.Is(err, cleanupErr) || sibling.closes.Load() != 1 || !errors.Is(err, cause) ||
		(failure == nil && !errors.Is(err, context.Canceled)) || (failure != nil && !errors.Is(err, failure)) ||
		calls != 1 ||
		body.closes.Load() != 1 {
		t.Errorf("%s calls=%d closes=%d err=%v", mode, calls, body.closes.Load(), err)
	}
}

type extraBody struct {
	io.Reader

	closeOnce func() error
}

func (b *extraBody) Close() error { return b.closeOnce() }

func TestJoinedOwners(t *testing.T) {
	// Arrange.
	primary, sibling := stream("a", nil), stream("b", nil)
	extra := &extraBody{Reader: sibling, closeOnce: sync.OnceValue(sibling.Close)}
	handler := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		out := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
		out.Lifetime = r.NewLifetime(func() error { return errors.Join(primary.Close(), extra.Close()) })
		status := &h.StatusError{
			Request:  c.Request,
			Response: &http.Response{StatusCode: http.StatusServiceUnavailable, Body: primary},
			Code:     http.StatusServiceUnavailable,
		}
		other := &h.StatusError{
			Request:  c.Request,
			Response: &http.Response{StatusCode: http.StatusBadGateway, Body: extra},
			Code:     http.StatusBadGateway,
		}
		return out, errors.Join(status, other)
	}
	retry := r.RetryIf[*http.Request, r.BasicKind, r.BasicReason, *http.Response](
		2,
		0,
		func(context.Context, *http.Request, error) bool { return false },
	)
	// Act.
	resp, err := h.NewRoundTripper(retry(handler)).RoundTrip(requestFor(t, http.MethodGet, nil))
	// Assert.
	if resp != nil {
		_ = resp.Body.Close()
		t.Fatal("joined response")
	}
	if err == nil || primary.closes.Load() != 1 || sibling.closes.Load() != 1 {
		t.Fatalf("resp=%v err=%v closes=%d,%d", resp, err, primary.closes.Load(), sibling.closes.Load())
	}
}

func TestNextClearsOriginal(t *testing.T) {
	for _, mode := range []string{"chain", "table", "nested", "direct", "success", "body"} {
		t.Run(mode, func(t *testing.T) { checkNextCleanup(t, mode) })
	}
}

func checkNextCleanup(t *testing.T, mode string) {
	t.Helper()
	// Arrange.
	failure := errors.New("failed cleanup")
	thirdErr := errors.New("third cleanup")
	third := stream("third", thirdErr)
	body, sibling := stream(
		"partial",
		failure,
	), stream(
		"independent",
		&h.StatusError{Response: &http.Response{Body: third}, Code: http.StatusConflict},
	)
	resp := &http.Response{Body: body}
	alias := &h.StatusError{Response: &http.Response{Body: body}, Code: http.StatusServiceUnavailable}
	other := &h.StatusError{Response: &http.Response{Body: sibling}, Code: http.StatusBadGateway}
	next := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		out := r.BasicNext[*http.Response]("continue")
		out.Payload, out.HasPayload = resp, true
		out.Lifetime = r.NewLifetime(func() error {
			err := resp.Body.Close()
			resp.Body = nil
			return errors.Join(err, alias, other)
		})
		switch mode {
		case "direct":
			return out, errors.New("terminal primary")
		case "success", "body":
			out.Action = r.ActionStop
			if mode == "body" {
				out.Lifetime = nil
				body.err = errors.Join(failure, alias, other)
			}
		}
		return out, c.Context.Err()
	}
	handler := r.Chain(next)
	if mode == "nested" {
		handler = r.Fallback(handler, next)
	}
	if mode == "table" {
		table, err := r.NewBasicRouteTable[*http.Request, *http.Response]().Route("leaf", 1, nil, next).Build()
		if err != nil {
			t.Fatal(err)
		}
		handler = func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			return table.Dispatch(c.Context, c.Request)
		}
	}
	// Act.
	got, err := h.NewRoundTripper(handler).RoundTrip(requestFor(t, http.MethodGet, nil))
	// Assert.
	if got != nil {
		err = got.Body.Close()
	}
	if (got != nil) != (mode == "success" || mode == "body") {
		t.Fatal("unexpected response", mode, err)
	}
	if third.closes.Load() != 1 || !errors.Is(err, thirdErr) {
		t.Fatal("nested cleanup", third.closes.Load(), err)
	}
	if !errors.Is(err, failure) || !errors.Is(err, alias) || !errors.Is(err, other) ||
		body.closes.Load() != 1 ||
		sibling.closes.Load() != 1 {
		t.Fatalf("shared=%d independent=%d err=%v", body.closes.Load(), sibling.closes.Load(), err)
	}
}

func TestNestedAdapterClose(t *testing.T) {
	for _, mode := range []string{"success", "failure", "same", "retry", "joined"} {
		t.Run(mode, func(t *testing.T) { checkNestedAdapter(t, mode, 0); checkNestedAdapter(t, mode, time.Second) })
	}
}
func checkNestedAdapter(t *testing.T, mode string, timeout time.Duration) {
	t.Helper()
	// Arrange.
	primary, extra := stream("a", nil), stream("b", errors.New("close b"))
	if mode == "same" || mode == "retry" || mode == "joined" {
		extra = primary
	}
	status := &h.StatusError{
		Response: &http.Response{Body: extra, StatusCode: http.StatusServiceUnavailable},
		Code:     http.StatusServiceUnavailable,
	}
	primary.err = status
	var early error
	if mode == "failure" {
		early = errors.New("initial error")
	}
	inner := h.NewRoundTripper(
		constantHandler(
			handled(&http.Response{Body: primary, StatusCode: http.StatusOK}, r.NewLifetime(primary.Close)),
			early,
		),
	)
	if mode == "same" || mode == "retry" || mode == "joined" {
		inner = transportFunc(func(*http.Request) (*http.Response, error) {
			code := http.StatusOK
			if mode != "same" {
				code = http.StatusServiceUnavailable
			}
			return &http.Response{Body: primary, StatusCode: code}, nil
		})
	}
	leaf := h.NewRouteHandler(&http.Client{Timeout: timeout, Transport: inner})
	handler := leaf
	if mode == "retry" {
		handler = r.RetryIf[*http.Request, r.BasicKind, r.BasicReason, *http.Response](2, 0, h.DefaultRetryPolicy)(leaf)
	}
	if mode == "joined" {
		handler = func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			out, err := leaf(c)
			return out, errors.Join(err, io.ErrUnexpectedEOF)
		}
	}
	outer := h.NewRoundTripper(handler)
	// Act.
	resp, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
	if resp != nil {
		err = resp.Body.Close()
	}
	// Assert.
	if primary.closes.Load() != 1 || extra.closes.Load() != 1 || !errors.Is(err, status) {
		t.Fatalf("primary=%d extra=%d err=%v", primary.closes.Load(), extra.closes.Load(), err)
	}
}

func TestIndependentEmpty(t *testing.T) {
	for _, empty := range []bool{true, false} {
		for _, withUpload := range []bool{false, true} {
			checkEmpty(t, empty, withUpload)
		}
	}
}
func checkEmpty(t *testing.T, empty, withUpload bool) {
	t.Helper()
	// Arrange
	closed := [2]int{}
	var inner [2]http.RoundTripper
	var causes []error
	req := requestFor(t, http.MethodHead, nil)
	failure := [2]error{errors.New("first"), errors.New("second")}
	for i := range 2 {
		leaf := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			out := r.BasicHandled(&http.Response{StatusCode: http.StatusServiceUnavailable})
			if !empty {
				out.Payload.Body = io.NopCloser(http.NoBody)
			}
			out.Lifetime = r.NewLifetime(func() error { closed[i]++; return failure[i] })
			return out, c.Context.Err()
		}
		inner[i] = h.NewRoundTripper(r.Bulkhead[*http.Request, r.BasicKind, r.BasicReason, *http.Response](1)(leaf))
		resp, err := inner[i].RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		causes = append(causes, &h.StatusError{Response: resp, Code: http.StatusServiceUnavailable})
	}
	if withUpload {
		req.Body = http.NoBody
	}
	outer := h.NewRoundTripper(func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), errors.Join(causes...)
	})
	// Act
	got, err := outer.RoundTrip(req)
	if got != nil {
		_ = got.Body.Close()
		t.Fatal("unexpected response")
	}
	first := closed
	next, retryErr := inner[1].RoundTrip(req)
	if next != nil {
		_ = next.Body.Close()
	}
	// Assert
	if !errors.Is(err, failure[0]) || !errors.Is(err, failure[1]) || !errors.Is(err, causes[0]) ||
		first != [2]int{1, 1} ||
		retryErr != nil {
		t.Errorf("uploadNoBody=%t closed=%v next=%v", withUpload, first, retryErr)
	}
}

func TestPendingDiscard(t *testing.T) {
	// Arrange
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	body := stream("discarded", nil)
	stale := &h.StatusError{Response: &http.Response{Body: body}, Code: http.StatusServiceUnavailable}
	leaf := func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		out := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
		out.Lifetime = r.NewLifetime(body.Close)
		out.Lifetime.OnClose(cancel)
		return out, stale
	}
	req := requestFor(t, http.MethodGet, nil)
	_, diagnostic := r.InvokeRouteHandler(ctx, req, r.Fallback(leaf, leaf))
	if body.closes.Load() != 1 || !errors.Is(diagnostic, context.Canceled) {
		t.Fatal(diagnostic)
	}
	primary := stream("primary", diagnostic)
	transport := h.NewRoundTripper(constantHandler(
		handled(&http.Response{Body: primary}, r.NewLifetime(primary.Close)),
		errors.Join(stale, errors.New("reject")),
	))
	// Act
	got, err := transport.RoundTrip(req)
	if got != nil {
		_ = got.Body.Close()
		t.Fatal("unexpected response")
	}
	// Assert
	if body.closes.Load() != 1 || primary.closes.Load() != 1 || !errors.Is(err, context.Canceled) {
		t.Errorf("discarded=%d primary=%d err=%v", body.closes.Load(), primary.closes.Load(), err)
	}
}

func TestNestedOwner(t *testing.T) {
	for _, mode := range []string{"upload", "raw-first", "wrapped-first"} {
		t.Run(mode, func(t *testing.T) { checkNestedOwner(t, mode) })
	}
}
func checkNestedOwner(t *testing.T, mode string) {
	t.Helper()
	// Arrange
	raw := stream("x", nil)
	failure := errors.New("inner owner close")
	closed := 0
	leaf := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		resp := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: raw}
		if mode == "upload" {
			resp.Body = c.Request.Body
		}
		return handled(resp, r.NewLifetime(func() error {
			closed++
			return errors.Join(failure, resp.Body.Close())
		})), nil
	}
	inner := h.NewRoundTripper(r.Bulkhead[*http.Request, r.BasicKind, r.BasicReason, *http.Response](1)(leaf))
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		resp, err := inner.RoundTrip(c.Request)
		if err != nil {
			t.Fatal(err)
		}
		var cause error = &h.StatusError{Code: http.StatusServiceUnavailable, Response: resp}
		alias := &h.StatusError{
			Code:     http.StatusServiceUnavailable,
			Response: &http.Response{StatusCode: http.StatusServiceUnavailable, Body: raw},
		}
		switch mode {
		case "raw-first":
			cause = errors.Join(alias, cause)
		case "wrapped-first":
			cause = errors.Join(cause, alias)
		default:
			cause = errors.Join(cause, errors.New("reject"))
		}
		primary := stream("independent", nil)
		return handled(&http.Response{Body: primary}, r.NewLifetime(primary.Close)), cause
	})
	upload := stream("post", nil)
	if mode == "upload" {
		upload = raw
	}
	req := requestFor(t, http.MethodPost, upload)

	// Act
	got, err := outer.RoundTrip(req)
	if got != nil {
		_ = got.Body.Close()
		t.Fatal("unexpected response")
	}
	next, retryErr := inner.RoundTrip(requestFor(t, http.MethodPost, stream("new", nil)))

	// Assert
	if retryErr != nil || closed != 1 || raw.closes.Load() != 1 || upload.closes.Load() != 1 ||
		!errors.Is(err, failure) {
		t.Errorf(
			"inner=%d raw=%d upload=%d err=%v retry=%v",
			closed,
			raw.closes.Load(),
			upload.closes.Load(),
			err,
			retryErr,
		)
	}
	if next != nil {
		_ = next.Body.Close()
	}
}

type repeatedBody struct {
	io.Reader

	n        *int
	sentinel float64
	status   *h.StatusError
}

func (b repeatedBody) Close() error {
	*b.n++
	if b.status != nil && *b.n < 4 {
		return b.status
	}
	return nil
}
func TestRepeatedResponse(t *testing.T) {
	for _, withLife := range []bool{false, true} {
		for _, mode := range []string{"duplicate", "cascade", "delivered"} {
			checkRepeatedResponse(t, withLife, mode)
		}
	}
}
func checkRepeatedResponse(t *testing.T, withLife bool, mode string) {
	t.Helper()
	// Arrange.
	n := 0
	resp := &http.Response{StatusCode: http.StatusServiceUnavailable}
	status := &h.StatusError{Response: resp, Code: http.StatusServiceUnavailable}
	body := repeatedBody{Reader: strings.NewReader("a"), n: &n, sentinel: math.NaN(), status: nil}
	if mode != "duplicate" {
		body.status = status
	}
	resp.Body = body
	out := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
	cause := errors.Join(status, status)
	if mode == "cascade" {
		cause = errors.Join(status, io.ErrUnexpectedEOF)
	}
	if mode == "delivered" {
		cause = status
	}
	if withLife {
		out.Lifetime = r.NewLifetime(resp.Body.Close)
	}
	// Act.
	got, err := h.NewRoundTripper(constantHandler(out, cause)).RoundTrip(requestFor(t, http.MethodGet, nil))
	if got != nil {
		err = got.Body.Close()
	}
	// Assert.
	if !errors.Is(err, status) || n != 1 {
		t.Errorf("withLife=%v mode=%s closes=%d", withLife, mode, n)
	}
}

func TestNestedWrappedOwner(t *testing.T) {
	// Arrange.
	primary := stream("primary", nil)
	inner := h.NewRoundTripper(
		constantHandler(
			handled(
				&http.Response{Body: primary, StatusCode: http.StatusServiceUnavailable},
				r.NewLifetime(primary.Close),
			),
			nil,
		),
	)
	leaf := h.NewRouteHandler(&http.Client{Transport: inner})
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		out, err := leaf(c)
		primary.err = err
		return out, err
	})
	upload := stream("post", io.ErrUnexpectedEOF)
	req := requestFor(t, http.MethodPost, upload)
	req.GetBody = func() (io.ReadCloser, error) { return stream("post", nil), nil }
	// Act.
	got, err := outer.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- got.Body.Close() }()
	}
	// Assert.
	for range 2 {
		select {
		case closeErr := <-done:
			if !errors.Is(closeErr, primary.err) || !errors.Is(closeErr, io.ErrUnexpectedEOF) {
				t.Fatal(closeErr)
			}
		case <-time.After(time.Second):
			t.Fatal("recursive close")
		}
	}
	if primary.closes.Load() != 1 || upload.closes.Load() != 1 {
		t.Fatal(primary.closes.Load(), upload.closes.Load())
	}
}

func TestNestedSharedCleanup(t *testing.T) {
	for _, first := range []bool{true, false} {
		// Arrange.
		failure := errors.New("extra close")
		extra := stream("extra", failure)
		shared := &h.StatusError{Response: &http.Response{Body: extra}, Code: http.StatusServiceUnavailable}
		primary := stream("primary", shared)
		inner := h.NewRoundTripper(
			constantHandler(
				handled(
					&http.Response{Body: primary, StatusCode: http.StatusServiceUnavailable},
					r.NewLifetime(primary.Close),
				),
				nil,
			),
		)
		outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			resp, err := inner.RoundTrip(c.Request)
			if err != nil {
				t.Fatal(err)
			}
			nested := &h.StatusError{Response: resp, Code: http.StatusServiceUnavailable}
			cause := errors.Join(shared, nested)
			if !first {
				cause = errors.Join(nested, shared)
			}
			return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), cause
		})
		// Act.
		got, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
		// Assert.
		if got != nil {
			_ = got.Body.Close()
			t.Fatal("unexpected response")
		}
		if !errors.Is(err, failure) || primary.closes.Load() != 1 || extra.closes.Load() != 1 {
			t.Fatal(first, err, primary.closes.Load(), extra.closes.Load())
		}
	}
}

func TestInheritedDiscard(t *testing.T) {
	for _, mode := range []string{"direct", "nested", "empty-owner"} {
		// Arrange.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		req := requestFor(t, http.MethodGet, nil)
		n := 0
		raw := stream("discarded", nil)
		stale := &h.StatusError{Response: &http.Response{Body: raw}, Code: http.StatusServiceUnavailable}
		if mode == "direct" {
			stale.Response.Body = repeatedBody{
				Reader:   strings.NewReader("discarded"),
				n:        &n,
				sentinel: math.NaN(),
				status:   nil,
			}
		}
		leaf := func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			out := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
			out.Lifetime = r.NewLifetime(stale.Response.Body.Close)
			out.Lifetime.OnClose(cancel)
			return out, stale
		}
		_, diagnostic := r.InvokeRouteHandler(ctx, req, r.Fallback(leaf, leaf))
		if !errors.Is(diagnostic, context.Canceled) || n+int(raw.closes.Load()) != 1 {
			t.Fatal("bad setup")
		}
		primary := stream("primary", diagnostic)
		out := handled(&http.Response{Body: primary}, r.NewLifetime(primary.Close))
		cause := errors.Join(stale, errors.New("reject"))
		if mode != "direct" {
			primary.err = stale
			inner := h.NewRoundTripper(constantHandler(out, nil))
			resp, err := inner.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			cause = errors.Join(diagnostic, &h.StatusError{Response: resp, Code: http.StatusServiceUnavailable})
			out = r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
			if mode == "empty-owner" {
				cause = errors.Join(
					errors.New("reject"),
					&h.StatusError{Response: resp, Code: http.StatusServiceUnavailable},
				)
				out = handled(
					&http.Response{StatusCode: http.StatusNoContent},
					r.NewLifetime(func() error { return diagnostic }),
				)
			}
		}
		// Act.
		got, err := h.NewRoundTripper(constantHandler(out, cause)).RoundTrip(req)
		// Assert.
		if got != nil {
			_ = got.Body.Close()
			t.Fatal("got response")
		}
		if n+int(raw.closes.Load()) != 1 || primary.closes.Load() != 1 || !errors.Is(err, context.Canceled) {
			t.Errorf(
				"mode=%s discarded=%d primary=%d err=%v",
				mode,
				n+int(raw.closes.Load()),
				primary.closes.Load(),
				err,
			)
		}
	}
}
func TestSiblingCleanup(t *testing.T) {
	// Arrange.
	req := requestFor(t, http.MethodGet, nil)
	extra := stream("extra", errors.New("extra close"))
	shared := &h.StatusError{Response: &http.Response{Body: extra}, Code: http.StatusServiceUnavailable}
	var causes []error
	for range 2 {
		primary := stream("primary", shared)
		out := handled(&http.Response{Body: primary}, r.NewLifetime(primary.Close))
		inner := h.NewRoundTripper(constantHandler(out, nil))
		resp, err := inner.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		causes = append(causes, &h.StatusError{Response: resp, Code: http.StatusServiceUnavailable})
	}
	out := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
	// Act.
	got, err := h.NewRoundTripper(constantHandler(out, errors.Join(causes...))).RoundTrip(req)
	// Assert.
	if got != nil {
		_ = got.Body.Close()
		t.Fatal("got response")
	}
	if extra.closes.Load() != 1 || !errors.Is(err, extra.err) {
		t.Errorf("shared=%d err=%v", extra.closes.Load(), err)
	}
}
func TestResponseAsUpload(t *testing.T) {
	// Arrange.
	primary, upload := stream("primary", nil), stream("upload", nil)
	rt := func(body *countedStream) http.RoundTripper {
		return h.NewRoundTripper(constantHandler(handled(&http.Response{Body: body}, r.NewLifetime(body.Close)), nil))
	}
	first, err := rt(upload).RoundTrip(requestFor(t, http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}
	got, err := rt(primary).RoundTrip(requestFor(t, http.MethodPost, first.Body))
	if err != nil {
		t.Fatal(err)
	}
	upload.err = &h.StatusError{Response: got, Code: http.StatusServiceUnavailable}
	// Act.
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- got.Body.Close() }()
	}
	// Assert.
	for range 2 {
		select {
		case closeErr := <-done:
			if !errors.Is(closeErr, upload.err) {
				t.Fatal(closeErr)
			}
		case <-time.After(time.Second):
			t.Fatal("recursive close")
		}
	}
	if primary.closes.Load() != 1 || upload.closes.Load() != 1 {
		t.Fatal(primary.closes.Load(), upload.closes.Load())
	}
}

func TestNestedUploadAlias(t *testing.T) {
	// Arrange.
	upload := stream("upload", io.ErrUnexpectedEOF)
	status := &h.StatusError{Response: &http.Response{Body: upload}, Code: http.StatusServiceUnavailable}
	primary := stream("primary", status)
	inner := h.NewRoundTripper(
		constantHandler(
			handled(&http.Response{Body: primary, StatusCode: http.StatusOK}, r.NewLifetime(primary.Close)),
			nil,
		),
	)
	outer := h.NewRoundTripper(h.NewRouteHandler(&http.Client{Transport: inner}))
	req := requestFor(t, http.MethodPost, upload)
	req.GetBody = func() (io.ReadCloser, error) { return stream("attempt", nil), nil }
	// Act.
	got, err := outer.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	closeErr := got.Body.Close()
	// Assert.
	if primary.closes.Load() != 1 || upload.closes.Load() != 1 || !errors.Is(closeErr, status) ||
		!errors.Is(closeErr, io.ErrUnexpectedEOF) {
		t.Fatal(primary.closes.Load(), upload.closes.Load(), closeErr)
	}
}

func TestSharedUpload(t *testing.T) {
	for _, mode := range []string{"success", "status", "reject"} {
		for _, explicit := range []bool{false, true} {
			checkSharedUpload(t, mode, explicit)
		}
	}
}

func checkSharedUpload(t *testing.T, mode string, explicit bool) {
	t.Helper()
	// Arrange.
	failure := errors.New("shared close")
	body := stream("shared", failure)
	resp := &http.Response{StatusCode: http.StatusOK, Body: body}
	var life *r.Lifetime
	released := false
	if explicit {
		life = r.NewLifetime(body.Close)
		life.OnClose(func() { released = true })
	}
	var cause error
	switch mode {
	case "status":
		resp.StatusCode = http.StatusServiceUnavailable
		cause = &h.StatusError{Code: resp.StatusCode, Response: resp}
	case "reject":
		cause = errors.New("early reject")
	}
	rt := h.NewRoundTripper(constantHandler(handled(resp, life), cause))
	req := requestFor(t, http.MethodPost, body)

	// Act.
	got, err := rt.RoundTrip(req)
	if got != nil {
		if err != nil || body.closes.Load() != 0 {
			t.Error("closed before delivery", err)
		}
		err = got.Body.Close()
	}

	// Assert.
	if (got == nil) != (mode == "reject") || (got == nil && !errors.Is(err, cause)) ||
		!errors.Is(err, failure) || released != explicit || body.closes.Load() != 1 {
		t.Errorf(
			"mode=%s explicit=%v released=%v closes=%d err=%v",
			mode,
			explicit,
			released,
			body.closes.Load(),
			err,
		)
	}
}
func TestDiscardUpload(t *testing.T) {
	for _, mode := range []string{"next", "fallback", "predicate", "retry"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange
			shared := stream("body", nil)
			req := requestFor(t, http.MethodPut, shared)
			req.GetBody = func() (io.ReadCloser, error) { return stream("copy", nil), nil }
			calls := 0
			leaf := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				calls++
				if calls > 1 {
					return r.BasicHandled(&http.Response{StatusCode: http.StatusOK, Body: http.NoBody}), nil
				}
				resp := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: shared}
				out := r.BasicNext[*http.Response]("next")
				out.Payload = resp
				out.HasPayload = true
				out.Lifetime = r.NewLifetime(shared.Close)
				if mode == "next" {
					return out, nil
				}
				out.Action = r.ActionAbort
				return out, &h.StatusError{Code: http.StatusServiceUnavailable, Response: resp, Request: c.Request}
			}
			route := discardUploadRoute(mode, leaf)

			// Act
			got, err := h.NewRoundTripper(route).RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			before := shared.closes.Load()
			err = got.Body.Close()
			// Assert
			if err != nil || before != 1 || shared.closes.Load() != 1 || calls != 2 {
				t.Fatalf("calls=%d before=%d after=%d err=%v", calls, before, shared.closes.Load(), err)
			}
		})
	}
}

func discardUploadRoute(
	mode string,
	leaf r.BasicRouteHandler[*http.Request, *http.Response],
) r.BasicRouteHandler[*http.Request, *http.Response] {
	switch mode {
	case "fallback":
		return r.Fallback(leaf, leaf)
	case "predicate":
		return r.PredicateFallback(leaf, leaf, func(error) bool { return true })
	case "retry":
		return r.RetryIf[*http.Request, r.BasicKind, r.BasicReason, *http.Response](2, 0, h.DefaultRetryPolicy)(leaf)
	default:
		return r.Chain(leaf, leaf)
	}
}

func TestNestedExtraUpload(t *testing.T) {
	for _, rawFirst := range []bool{true, false} {
		// Arrange
		shared := stream("shared", io.ErrUnexpectedEOF)
		primary := stream("other", nil)
		inner := h.NewRoundTripper(
			constantHandler(
				handled(
					&http.Response{Body: primary, StatusCode: http.StatusServiceUnavailable},
					r.NewLifetime(primary.Close),
				),
				nil,
			),
		)
		resp, err := inner.RoundTrip(requestFor(t, http.MethodPost, shared))
		if err != nil {
			t.Fatal(err)
		}
		a := &h.StatusError{Response: resp, Code: http.StatusServiceUnavailable}
		b := &h.StatusError{
			Response: &http.Response{Body: shared, StatusCode: http.StatusServiceUnavailable},
			Code:     http.StatusServiceUnavailable,
		}
		if rawFirst {
			a, b = b, a
		}
		outer := h.NewRoundTripper(
			constantHandler(r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), errors.Join(a, b)),
		)
		// Act
		got, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
		// Assert
		if got != nil {
			_ = got.Body.Close()
			t.Fatal("unexpected response")
		}
		if !errors.Is(err, io.ErrUnexpectedEOF) || shared.closes.Load() != 1 || primary.closes.Load() != 1 {
			t.Errorf(
				"rawFirst=%t primary=%d shared=%d err=%v",
				rawFirst,
				primary.closes.Load(),
				shared.closes.Load(),
				err,
			)
		}
	}
}
func TestNestedRawUpload(t *testing.T) {
	// Arrange
	shared := stream("shared", io.ErrUnexpectedEOF)
	inner := h.NewRoundTripper(
		constantHandler(
			handled(&http.Response{Body: shared, StatusCode: http.StatusOK}, r.NewLifetime(shared.Close)),
			nil,
		),
	)
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		resp, err := inner.RoundTrip(c.Request)
		if err != nil {
			t.Fatal(err)
		}
		return handled(resp, r.NewLifetime(resp.Body.Close)), nil
	})
	// Act
	got, err := outer.RoundTrip(requestFor(t, http.MethodPost, shared))
	if err != nil {
		t.Fatal(err)
	}
	err = got.Body.Close()
	// Assert
	if !errors.Is(err, io.ErrUnexpectedEOF) || shared.closes.Load() != 1 {
		t.Errorf("shared=%d err=%v", shared.closes.Load(), err)
	}
}

func TestNestedUploadOwners(t *testing.T) {
	for _, mode := range []string{"conflict", "cleanup", "siblings"} {
		t.Run(mode, func(t *testing.T) { checkUploadOwners(t, mode) })
	}
}

func checkUploadOwners(t *testing.T, mode string) {
	t.Helper()
	// Arrange.
	shared := stream("shared", nil)
	first, second := stream("first", nil), stream("second", nil)
	nested := func(body *countedStream) *h.StatusError {
		inner := h.NewRoundTripper(
			constantHandler(
				handled(
					&http.Response{StatusCode: http.StatusServiceUnavailable, Body: body},
					r.NewLifetime(body.Close),
				),
				nil,
			),
		)
		resp, err := inner.RoundTrip(requestFor(t, http.MethodPost, shared))
		if err != nil {
			t.Fatal(err)
		}
		return &h.StatusError{Code: http.StatusServiceUnavailable, Response: resp}
	}
	status := nested(first)
	out := handled(&http.Response{StatusCode: http.StatusOK, Body: shared}, r.NewLifetime(shared.Close))
	var cause error = status
	var wantSecond int32
	switch mode {
	case "cleanup":
		shared.err = errors.Join(status, io.ErrUnexpectedEOF)
		cause = nil
	case "siblings":
		cause = errors.Join(status, nested(second))
		out = r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
		wantSecond = 1
	}
	// Act.
	got, err := h.NewRoundTripper(constantHandler(out, cause)).RoundTrip(requestFor(t, http.MethodGet, nil))
	if got != nil {
		err = got.Body.Close()
	}
	// Assert.
	if (got != nil) != (mode == "cleanup") || !errors.Is(err, status) || shared.closes.Load() != 1 ||
		first.closes.Load() != 1 ||
		second.closes.Load() != wantSecond {
		t.Errorf(
			"shared=%d first=%d second=%d err=%v",
			shared.closes.Load(),
			first.closes.Load(),
			second.closes.Load(),
			err,
		)
	}
}

func TestUploadBackReference(t *testing.T) {
	// Arrange.
	primary, other := stream("first", nil), stream("other", nil)
	outer := h.NewRoundTripper(
		constantHandler(handled(&http.Response{Body: primary}, r.NewLifetime(primary.Close)), nil),
	)
	got, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}
	leaf := func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		return handled(&http.Response{Body: other}, r.NewLifetime(other.Close)), nil
	}
	inner := h.NewRoundTripper(r.Bulkhead[*http.Request, r.BasicKind, r.BasicReason, *http.Response](1)(leaf))
	nested, err := inner.RoundTrip(requestFor(t, http.MethodPost, got.Body))
	if err != nil {
		t.Fatal(err)
	}
	status := &h.StatusError{Response: nested, Code: http.StatusServiceUnavailable}
	primary.err = status
	// Act.
	closed := make(chan error, 1)
	go func() { closed <- got.Body.Close() }()
	select {
	case err = <-closed:
	case <-time.After(time.Second):
		t.Fatal("recursive upload close")
	}
	retry, retryErr := inner.RoundTrip(requestFor(t, http.MethodGet, nil))
	// Assert.
	if !errors.Is(err, status) || retryErr != nil || primary.closes.Load() != 1 || other.closes.Load() != 1 {
		t.Errorf("primary=%d other=%d err=%v retry=%v", primary.closes.Load(), other.closes.Load(), err, retryErr)
	}
	if retry != nil {
		_ = retry.Body.Close()
	}
}

func TestNestedUploadFallback(t *testing.T) {
	// Arrange.
	shared := stream("shared", nil)
	inner := h.NewRoundTripper(
		constantHandler(handled(&http.Response{Body: shared}, r.NewLifetime(shared.Close)), errors.New("reject")),
	)
	leaf := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		resp, err := inner.RoundTrip(c.Request)
		if resp != nil {
			_ = resp.Body.Close()
			t.Fatal("expected rejection")
		}
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), err
	}
	next := constantHandler(r.BasicHandled(&http.Response{StatusCode: http.StatusOK, Body: http.NoBody}), nil)
	// Act.
	got, err := h.NewRoundTripper(r.Fallback(leaf, next)).RoundTrip(requestFor(t, http.MethodPost, shared))
	if err != nil {
		t.Fatal(err)
	}
	before := shared.closes.Load()
	err = got.Body.Close()
	// Assert.
	if err != nil || before != 1 || shared.closes.Load() != 1 {
		t.Fatalf("before=%d after=%d err=%v", before, shared.closes.Load(), err)
	}
}

func nestedUploadResponse(t *testing.T, raw *countedStream, upload io.Reader) *http.Response {
	t.Helper()
	inner := h.NewRoundTripper(
		constantHandler(
			handled(&http.Response{Body: raw, StatusCode: http.StatusServiceUnavailable}, r.NewLifetime(raw.Close)),
			nil,
		),
	)
	resp, err := inner.RoundTrip(requestFor(t, http.MethodPost, upload))
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestUploadCloseError(t *testing.T) {
	// Arrange.
	upload, primary, other := stream("upload", nil), stream("primary", nil), stream("other", io.ErrUnexpectedEOF)
	nested := nestedUploadResponse(t, other, upload)
	status := &h.StatusError{Response: nested, Code: http.StatusServiceUnavailable}
	upload.err = status
	outer := nestedUploadResponse(t, primary, upload)
	// Act.
	err := outer.Body.Close()
	// Assert.
	if !errors.Is(err, io.ErrUnexpectedEOF) || !errors.Is(err, status) || upload.closes.Load() != 1 ||
		other.closes.Load() != 1 ||
		primary.closes.Load() != 1 {
		t.Fatalf(
			"upload=%d other=%d primary=%d err=%v",
			upload.closes.Load(),
			other.closes.Load(),
			primary.closes.Load(),
			err,
		)
	}
}

func TestMixedSiblingUpload(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		// Arrange.
		shared, other := stream("shared", nil), stream("other", nil)
		a := &h.StatusError{Response: nestedUploadResponse(t, other, shared), Code: http.StatusServiceUnavailable}
		b := &h.StatusError{Response: nestedUploadResponse(t, shared, nil), Code: http.StatusServiceUnavailable}
		if reverse {
			a, b = b, a
		}
		outer := h.NewRoundTripper(
			constantHandler(r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), errors.Join(a, b)),
		)
		// Act.
		got, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
		// Assert.
		if got != nil {
			_ = got.Body.Close()
			t.Fatal("unexpected response")
		}
		if !errors.Is(err, a) || !errors.Is(err, b) || shared.closes.Load() != 1 || other.closes.Load() != 1 {
			t.Errorf("reverse=%v shared=%d other=%d err=%v", reverse, shared.closes.Load(), other.closes.Load(), err)
		}
	}
}

func TestDiscardedSiblingUpload(t *testing.T) {
	for _, mode := range []string{"deliver", "join"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange.
			shared, first, second := stream("upload", nil), stream("first", nil), stream("second", io.ErrUnexpectedEOF)
			a, b := nestedUploadResponse(t, first, shared), nestedUploadResponse(t, second, shared)
			prior := constantHandler(handled(a, r.NewLifetime(a.Body.Close)), errors.New("reject"))
			next := constantHandler(handled(b, r.NewLifetime(b.Body.Close)), nil)
			if mode == "join" {
				next = constantHandler(
					r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](),
					errors.Join(&h.StatusError{Code: http.StatusServiceUnavailable, Response: b}, errors.New("other")),
				)
			}
			req := requestFor(t, http.MethodPost, shared)
			req.GetBody = func() (io.ReadCloser, error) { return stream("attempt", nil), nil }
			// Act.
			got, err := h.NewRoundTripper(r.Fallback(prior, next)).RoundTrip(req)
			before := shared.closes.Load()
			if got != nil {
				err = got.Body.Close()
			}
			// Assert.
			if shared.closes.Load() != 1 || first.closes.Load() != 1 || second.closes.Load() != 1 ||
				!errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf(
					"before=%d shared=%d first=%d second=%d err=%v",
					before,
					shared.closes.Load(),
					first.closes.Load(),
					second.closes.Load(),
					err,
				)
			}
		})
	}
}

func TestForwardedUpload(t *testing.T) {
	// Arrange.
	upload, body := stream("upload", io.ErrUnexpectedEOF), stream("body", nil)
	inner := h.NewRoundTripper(constantHandler(handled(&http.Response{Body: body}, r.NewLifetime(body.Close)), nil))
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		resp, err := inner.RoundTrip(c.Request)
		if err != nil {
			t.Fatal(err)
		}
		return handled(resp, r.NewLifetime(resp.Body.Close)), nil
	})
	// Act.
	got, err := outer.RoundTrip(requestFor(t, http.MethodPost, upload))
	if err != nil {
		t.Fatal(err)
	}
	err = got.Body.Close()
	// Assert.
	if !errors.Is(err, io.ErrUnexpectedEOF) || upload.closes.Load() != 1 || body.closes.Load() != 1 {
		t.Fatalf("upload=%d body=%d err=%v", upload.closes.Load(), body.closes.Load(), err)
	}
}

func TestNestedResponseAsUpload(t *testing.T) {
	for _, mode := range []string{"delivery", "error", "extra", "siblings"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange. User callbacks close disjoint streams. A's upload and B's body share a pointer.
			shared, other := stream("shared", nil), stream("other", nil)
			a := nestedUploadResponse(t, other, shared)
			b := nestedUploadResponse(t, shared, nil)
			req := requestFor(t, http.MethodPost, b.Body)
			out := handled(a, r.NewLifetime(a.Body.Close))
			var cause error
			if mode == "error" {
				cause = errors.New("error")
			}
			if mode == "extra" || mode == "siblings" {
				out = r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
				cause = errors.Join(
					&h.StatusError{Response: a, Code: http.StatusServiceUnavailable},
					errors.New("error"),
				)
				if mode == "siblings" {
					third := stream("third", nil)
					c := nestedUploadResponse(t, third, b.Body)
					cause = errors.Join(cause, &h.StatusError{Response: c, Code: http.StatusServiceUnavailable})
					req = requestFor(t, http.MethodGet, nil)
				}
			}
			// Act. Pass B as upload, A as response.
			got, err := h.NewRoundTripper(constantHandler(out, cause)).RoundTrip(req)
			if got != nil {
				err = got.Body.Close()
			}
			// Assert.
			if (got != nil) != (mode == "delivery") || shared.closes.Load() != 1 || other.closes.Load() != 1 {
				t.Fatalf("shared=%d other=%d err=%v", shared.closes.Load(), other.closes.Load(), err)
			}
		})
	}
}

func TestFallbackDifferentUpload(t *testing.T) {
	for _, mode := range []string{"GET", "POST", "shared"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange.
			shared, first, second := stream("shared", nil), stream("first", nil), stream("second", io.ErrUnexpectedEOF)
			a, b := nestedUploadResponse(t, first, shared), nestedUploadResponse(t, second, shared)
			prior := constantHandler(handled(a, r.NewLifetime(a.Body.Close)), errors.New("reject"))
			next := constantHandler(handled(b, r.NewLifetime(b.Body.Close)), nil)
			req := requestFor(t, http.MethodGet, nil)
			outer := stream("outer", nil)
			if mode == "POST" {
				req = requestFor(t, http.MethodPost, outer)
			}
			if mode == "shared" {
				req = requestFor(t, http.MethodPost, shared)
			}
			// Act.
			got, err := h.NewRoundTripper(r.Fallback(prior, next)).RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			before := shared.closes.Load()
			err = got.Body.Close()
			// Assert.
			if before != 1 || (mode == "POST" && outer.closes.Load() != 1) || shared.closes.Load() != 1 ||
				first.closes.Load() != 1 ||
				second.closes.Load() != 1 ||
				!errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf(
					"before=%d shared=%d first=%d second=%d err=%v",
					before,
					shared.closes.Load(),
					first.closes.Load(),
					second.closes.Load(),
					err,
				)
			}
		})
	}
}
func TestDeepSiblingUpload(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		// Arrange.
		shared, first, second := stream("shared", nil), stream("first", nil), stream("second", io.ErrUnexpectedEOF)
		bridge := nestedUploadResponse(t, shared, nil)
		a := &h.StatusError{Response: nestedUploadResponse(t, first, shared), Code: http.StatusServiceUnavailable}
		b := &h.StatusError{Response: nestedUploadResponse(t, second, bridge.Body), Code: http.StatusServiceUnavailable}
		if reverse {
			a, b = b, a
		}
		rt := h.NewRoundTripper(
			constantHandler(r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), errors.Join(a, b)),
		)
		// Act.
		got, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
		if got != nil {
			_ = got.Body.Close()
			t.Fatal("unexpected response")
		}
		// Assert.
		if shared.closes.Load() != 1 || first.closes.Load() != 1 || second.closes.Load() != 1 ||
			!errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf(
				"reverse=%v shared=%d first=%d second=%d err=%v",
				reverse,
				shared.closes.Load(),
				first.closes.Load(),
				second.closes.Load(),
				err,
			)
		}
	}
}

func TestOldStatusFirst(t *testing.T) {
	for _, mode := range []string{"first", "last", "cleared", "alias"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange. Old response is diagnostic. Only new one remains live.
			old, current := stream("old", nil), stream("current", io.ErrUnexpectedEOF)
			stale := &h.StatusError{Response: &http.Response{Body: old}, Code: http.StatusServiceUnavailable}
			fresh := &h.StatusError{Response: &http.Response{Body: current}, Code: http.StatusBadGateway}
			initial := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
			initial.Lifetime = r.NewLifetime(func() error {
				if mode == "cleared" {
					stale.Response.Body = nil
				}
				return old.Close()
			})
			next := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
			next.Lifetime = r.NewLifetime(current.Close)
			diagnostic := stale
			if mode == "alias" {
				diagnostic = &h.StatusError{Response: &http.Response{Body: old}, Code: http.StatusServiceUnavailable}
			}
			combined := errors.Join(diagnostic, fresh)
			if mode == "last" {
				combined = errors.Join(fresh, diagnostic)
			}
			adapter := h.NewRoundTripper(r.Fallback(constantHandler(initial, stale), constantHandler(next, combined)))
			// Act.
			got, err := adapter.RoundTrip(requestFor(t, http.MethodGet, nil))
			// Assert.
			if got != nil {
				_ = got.Body.Close()
				t.Fatal("unexpected delivery")
			}
			if !errors.Is(err, io.ErrUnexpectedEOF) || !errors.Is(err, fresh) || !errors.Is(err, diagnostic) ||
				old.closes.Load() != 1 ||
				current.closes.Load() != 1 {
				t.Errorf("old=%d current=%d err=%v", old.closes.Load(), current.closes.Load(), err)
			}
		})
	}
}

func TestSameResponseAfterDiscard(t *testing.T) {
	for _, mode := range []string{"join", "delivery"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange. The exact response from TestRepeatedResponse is rejoined after fallback.
			n := 0
			resp := &http.Response{
				Body: repeatedBody{Reader: strings.NewReader("old"), n: &n, sentinel: math.NaN(), status: nil},
			}
			stale := &h.StatusError{Response: resp, Code: http.StatusServiceUnavailable}
			initial := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
			initial.Lifetime = r.NewLifetime(resp.Body.Close)
			next := constantHandler(
				r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](),
				errors.Join(stale, io.ErrUnexpectedEOF),
			)
			if mode == "delivery" {
				current := stream("current", stale)
				next = constantHandler(handled(&http.Response{Body: current}, r.NewLifetime(current.Close)), nil)
			}
			adapter := h.NewRoundTripper(r.Fallback(constantHandler(initial, stale), next))
			// Act.
			got, err := adapter.RoundTrip(requestFor(t, http.MethodGet, nil))
			if got != nil {
				err = got.Body.Close()
			}
			// Assert.
			if !errors.Is(err, stale) || n != 1 {
				t.Errorf("closes=%d err=%v", n, err)
			}
		})
	}
}

func TestSoleDiagnostic(t *testing.T) {
	// Arrange. Fallback has no new response and returns the original diagnostic.
	old := stream("stale", nil)
	stale := &h.StatusError{
		Response: &http.Response{Body: old, StatusCode: http.StatusServiceUnavailable},
		Code:     http.StatusServiceUnavailable,
	}
	initial := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
	initial.Lifetime = r.NewLifetime(old.Close)
	next := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
	adapter := h.NewRoundTripper(r.Fallback(constantHandler(initial, stale), constantHandler(next, stale)))
	// Act.
	got, err := adapter.RoundTrip(requestFor(t, http.MethodGet, nil))
	before := old.closes.Load()
	if got != nil {
		_ = got.Body.Close()
	}
	// Assert.
	if got != nil || !errors.Is(err, stale) || before != 1 || old.closes.Load() != 1 {
		t.Errorf("delivered=%t before=%d after=%d err=%v", got != nil, before, old.closes.Load(), err)
	}
}

func TestFallbackCompletedUpload(t *testing.T) {
	for _, life := range []bool{false, true} {
		// Arrange: same outer GET as TestFallbackDifferentUpload. The inner transport rejects A and cleans up before returning the error.
		shared, first, second := stream("shared", nil), stream("first", nil), stream("second", nil)
		inner := h.NewRoundTripper(
			constantHandler(handled(&http.Response{Body: first}, r.NewLifetime(first.Close)), errors.New("denied")),
		)
		prior := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			req := requestFor(t, http.MethodPost, shared).WithContext(c.Context)
			resp, err := inner.RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()
				t.Fatal("unexpected delivery")
			}
			if err == nil {
				t.Fatal("expected inner failure")
			}
			out := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
			if life {
				out.Lifetime = r.NewLifetime(func() error { return nil })
			}
			return out, err
		}
		b := nestedUploadResponse(t, second, shared)
		next := constantHandler(handled(b, r.NewLifetime(b.Body.Close)), nil)
		// Act.
		got, err := h.NewRoundTripper(r.Fallback(prior, next)).RoundTrip(requestFor(t, http.MethodGet, nil))
		if err != nil {
			t.Fatal(err)
		}
		before := shared.closes.Load()
		err = got.Body.Close()
		// Assert.
		if err != nil || before != 1 || first.closes.Load() != 1 || second.closes.Load() != 1 ||
			shared.closes.Load() != 1 {
			t.Errorf(
				"life=%t shared=%d -> %d first=%d second=%d err=%v",
				life,
				before,
				shared.closes.Load(),
				first.closes.Load(),
				second.closes.Load(),
				err,
			)
		}
	}
}

func TestUnownedStatusRemainsLive(t *testing.T) {
	// Arrange.
	body := stream("live", io.ErrUnexpectedEOF)
	status := &h.StatusError{
		Code:     http.StatusBadGateway,
		Response: &http.Response{Body: body, StatusCode: http.StatusBadGateway},
	}
	leaf := constantHandler(r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), status)
	rt := h.NewRoundTripper(r.Fallback(leaf, leaf))
	// Act.
	got, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}
	before := body.closes.Load()
	closeErr := got.Body.Close()
	// Assert.
	if before != 0 || body.closes.Load() != 1 || !errors.Is(closeErr, io.ErrUnexpectedEOF) {
		t.Fatalf("before=%d after=%d err=%v", before, body.closes.Load(), closeErr)
	}
}

func TestFreshEmpty(t *testing.T) {
	for _, mode := range []string{"NoBody", "nil", "NopCloser", "nested"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange.
			var closed [2]int
			newResp := func(i int, code int) r.BasicRouteResult[*http.Response] {
				var body io.ReadCloser
				switch mode {
				case "NoBody":
					body = http.NoBody
				case "nested":
					body = io.NopCloser(io.NopCloser(http.NoBody))
				case "NopCloser":
					body = io.NopCloser(http.NoBody)
				}
				return handled(
					&http.Response{StatusCode: code, Body: body},
					r.NewLifetime(func() error { closed[i]++; return nil }),
				)
			}
			a, b := newResp(0, http.StatusServiceUnavailable), newResp(1, http.StatusNoContent)
			first := constantHandler(a, &h.StatusError{Code: http.StatusServiceUnavailable, Response: a.Payload})
			second := constantHandler(b, nil)
			rt := h.NewRoundTripper(r.Fallback(first, second))
			// Act.
			got, err := rt.RoundTrip(requestFor(t, http.MethodHead, nil))
			before := closed
			if got != nil {
				_ = got.Body.Close()
			}
			// Assert.
			if err != nil || got == nil || before != [2]int{1, 0} || closed != [2]int{1, 1} {
				t.Errorf("got response=%t err=%v closed=%v -> %v", got != nil, err, before, closed)
			}
		})
	}
}

func TestCompletedOuterUpload(t *testing.T) {
	for _, mode := range []string{"raw", "forwarded", "outer-err"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange.
			shared, first, second := stream("shared", nil), stream("first", nil), stream("second", nil)
			inner := h.NewRoundTripper(
				constantHandler(handled(&http.Response{Body: first}, r.NewLifetime(first.Close)), errors.New("deny")),
			)
			prior := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				req := requestFor(t, http.MethodPost, shared).WithContext(c.Context)
				if mode == "forwarded" {
					req = c.Request
				}
				got, err := inner.RoundTrip(req)
				if got != nil {
					_ = got.Body.Close()
					t.Fatal("unexpected response")
				}
				return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), err
			}
			var terminal error
			if mode == "outer-err" {
				terminal = errors.New("deny too")
			}
			last := constantHandler(handled(&http.Response{Body: second}, r.NewLifetime(second.Close)), terminal)
			rt := h.NewRoundTripper(r.Fallback(prior, last))
			// Act.
			got, err := rt.RoundTrip(requestFor(t, http.MethodPost, shared))
			before := shared.closes.Load()
			if got != nil {
				err = got.Body.Close()
			}
			// Assert.
			if !errors.Is(err, terminal) || before != 1 || shared.closes.Load() != 1 || first.closes.Load() != 1 ||
				second.closes.Load() != 1 {
				t.Errorf(
					"err=%v shared=%d -> %d first=%d second=%d",
					err,
					before,
					shared.closes.Load(),
					first.closes.Load(),
					second.closes.Load(),
				)
			}
		})
	}
}

func TestInnerFallbackUpload(t *testing.T) {
	for _, mode := range []string{"forward", "GET", "other"} {
		// Arrange.
		shared, final := stream("shared", nil), stream("final", nil)
		initial := handled(
			&http.Response{StatusCode: http.StatusServiceUnavailable, Body: shared},
			r.NewLifetime(shared.Close),
		)
		first := constantHandler(
			initial,
			&h.StatusError{Response: initial.Payload, Code: http.StatusServiceUnavailable},
		)
		second := constantHandler(
			handled(&http.Response{StatusCode: http.StatusOK, Body: final}, r.NewLifetime(final.Close)),
			nil,
		)
		inner := h.NewRoundTripper(r.Fallback(first, second))
		outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			req := c.Request
			if mode == "GET" {
				req = requestFor(t, http.MethodGet, nil).WithContext(c.Context)
			}
			if mode == "other" {
				req = requestFor(t, http.MethodPost, stream("other", nil)).WithContext(c.Context)
			}
			got, err := inner.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			return handled(got, r.NewLifetime(got.Body.Close)), nil
		})
		// Act.
		got, err := outer.RoundTrip(requestFor(t, http.MethodPost, shared))
		if err != nil {
			t.Fatal(err)
		}
		before := shared.closes.Load()
		err = got.Body.Close()
		// Assert.
		if err != nil || before != 1 || shared.closes.Load() != 1 || final.closes.Load() != 1 {
			t.Errorf(
				"mode=%s shared=%d->%d final=%d err=%v",
				mode,
				before,
				shared.closes.Load(),
				final.closes.Load(),
				err,
			)
		}
	}
}

func TestCompletedAtDiscard(t *testing.T) {
	for _, mode := range []string{"terminal", "fallback", "status"} {
		t.Run(mode, func(t *testing.T) {
			checkCompletedAtDiscard(t, mode)
		})
	}
}

func checkCompletedAtDiscard(t *testing.T, mode string) {
	t.Helper()
	// Arrange. A and B are participants of the same cleanup, sharing their upload. A's rejection accompanies B's live response.
	shared, a, b := stream("shared", nil), stream("A", nil), stream("B", nil)
	inner := h.NewRoundTripper(
		constantHandler(handled(&http.Response{Body: a}, r.NewLifetime(a.Close)), errors.New("deny")),
	)
	prior := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		live := nestedUploadResponse(t, b, shared)
		res, err := inner.RoundTrip(requestFor(t, http.MethodPost, shared).WithContext(c.Context))
		if res != nil {
			_ = res.Body.Close()
			t.Fatal("unexpected delivery")
		}
		if err == nil || shared.closes.Load() != 1 {
			t.Fatal("bad fixture")
		}
		result := handled(live, r.NewLifetime(live.Body.Close))
		if mode == "status" {
			result.Payload, result.HasPayload = nil, false
			err = errors.Join(err, &h.StatusError{Response: live, Code: http.StatusServiceUnavailable})
		}
		return result, err
	}
	next := constantHandler(
		r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}),
		nil,
	)
	rt := h.NewRoundTripper(r.Fallback(prior, next))
	if mode == "terminal" {
		rt = h.NewRoundTripper(prior)
	}
	// Act.
	got, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
	if got != nil {
		_ = got.Body.Close()
	}
	// Assert.
	if shared.closes.Load() != 1 || a.closes.Load() != 1 || b.closes.Load() != 1 ||
		(got == nil) != (mode == "terminal") {
		t.Fatalf("A=%d B=%d shared=%d err=%v", a.closes.Load(), b.closes.Load(), shared.closes.Load(), err)
	}
}

func TestSiblingOwners(t *testing.T) {
	for _, mode := range []string{"terminal", "fallback", "control"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange. Lifetime and the independently closed extra use exactly the same idempotent Body.Close of B.
			shared, a, b := stream("shared", nil), stream("a", nil), stream("b", nil)
			first, other := nestedUploadResponse(t, a, shared), nestedUploadResponse(t, b, shared)
			prior := func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				life := r.NewLifetime(func() error {
					if mode == "control" {
						return first.Body.Close()
					}
					return errors.Join(first.Body.Close(), other.Body.Close())
				})
				return handled(
						first,
						life,
					), errors.Join(
						&h.StatusError{Response: first, Code: http.StatusServiceUnavailable},
						&h.StatusError{Response: other, Code: http.StatusServiceUnavailable},
					)
			}
			next := constantHandler(
				r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}),
				nil,
			)
			rt := h.NewRoundTripper(prior)
			if mode == "fallback" {
				rt = h.NewRoundTripper(r.Fallback(prior, next))
			}
			// Act.
			got, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
			if got != nil {
				_ = got.Body.Close()
			}
			// Assert.
			if shared.closes.Load() != 1 || a.closes.Load() != 1 || b.closes.Load() != 1 ||
				(got != nil) != (mode == "fallback") {
				t.Fatalf("a=%d b=%d shared=%d err=%v", a.closes.Load(), b.closes.Load(), shared.closes.Load(), err)
			}
		})
	}
}

func TestNestedSoleDiagnostic(t *testing.T) {
	for _, mode := range []string{"direct", "nested", "nestedJoin"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange. The first branch owns the stream and the second only reuses its diagnostic.
			old := stream("old", nil)
			stale := &h.StatusError{
				Response: &http.Response{Body: old, StatusCode: http.StatusServiceUnavailable},
				Code:     http.StatusServiceUnavailable,
			}
			initial := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
			initial.Lifetime = r.NewLifetime(old.Close)
			prior := constantHandler(initial, stale)
			abort := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
			var diagnostic error = stale
			if mode == "nestedJoin" {
				diagnostic = errors.Join(stale, errors.New("second failure"))
			}
			next := constantHandler(abort, diagnostic)
			inner := h.NewRoundTripper(next)
			if mode != "direct" {
				next = func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
					got, err := inner.RoundTrip(c.Request)
					if got == nil {
						return abort, err
					}
					return handled(got, r.NewLifetime(got.Body.Close)), err
				}
			}
			// Act.
			got, err := h.NewRoundTripper(r.Fallback(prior, next)).RoundTrip(requestFor(t, http.MethodGet, nil))
			before := old.closes.Load()
			if got != nil {
				_ = got.Body.Close()
			}
			// Assert.
			if got != nil || !errors.Is(err, stale) || old.closes.Load() != 1 {
				t.Errorf("delivered=%t old=%d->%d err=%v", got != nil, before, old.closes.Load(), err)
			}
		})
	}
}

func TestDiscardSiblingStatus(t *testing.T) {
	for _, mode := range []string{"terminal", "fallback"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange. First close reports a status alias of the raw body of the sibling.
			shared := stream("shared", nil)
			alias := &h.StatusError{
				Response: &http.Response{Body: shared, StatusCode: http.StatusServiceUnavailable},
				Code:     http.StatusServiceUnavailable,
			}
			a := stream("a", alias)
			first, other := nestedUploadResponse(t, a, nil), nestedUploadResponse(t, shared, nil)
			life := r.NewLifetime(func() error { return errors.Join(first.Body.Close(), other.Body.Close()) })
			prior := constantHandler(
				handled(first, life),
				errors.Join(
					&h.StatusError{Response: first, Code: http.StatusServiceUnavailable},
					&h.StatusError{Response: other, Code: http.StatusServiceUnavailable},
				),
			)
			next := constantHandler(
				r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}),
				nil,
			)
			rt := h.NewRoundTripper(prior)
			if mode == "fallback" {
				rt = h.NewRoundTripper(r.Fallback(prior, next))
			}
			// Act.
			got, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
			if got != nil {
				_ = got.Body.Close()
			}
			// Assert.
			if shared.closes.Load() != 1 || a.closes.Load() != 1 || !errors.Is(err, alias) {
				t.Errorf("a=%d shared=%d err=%v", a.closes.Load(), shared.closes.Load(), err)
			}
		})
	}
}

func TestMixedSharedOwner(t *testing.T) {
	for _, mode := range []string{"terminal", "fallback", "fallback-reversed"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange. A's upload is B's response. Shared owner closes the two idempotent bodies.
			shared, a := stream("shared", nil), stream("a", nil)
			first, other := nestedUploadResponse(t, a, shared), nestedUploadResponse(t, shared, nil)
			if mode == "fallback-reversed" {
				first, other = other, first
			}
			life := r.NewLifetime(func() error { return errors.Join(first.Body.Close(), other.Body.Close()) })
			prior := constantHandler(
				handled(first, life),
				errors.Join(
					&h.StatusError{Response: first, Code: http.StatusServiceUnavailable},
					&h.StatusError{Response: other, Code: http.StatusServiceUnavailable},
				),
			)
			next := constantHandler(
				r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}),
				nil,
			)
			rt := h.NewRoundTripper(prior)
			if mode != "terminal" {
				rt = h.NewRoundTripper(r.Fallback(prior, next))
			}
			// Act.
			got, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
			if got != nil {
				_ = got.Body.Close()
			}
			// Assert.
			if a.closes.Load() != 1 || shared.closes.Load() != 1 || (got == nil) != (mode == "terminal") {
				t.Errorf("a=%d shared=%d err=%v", a.closes.Load(), shared.closes.Load(), err)
			}
		})
	}
}
func TestSiblingLoop(t *testing.T) {
	for _, mode := range []string{"terminal", "fallback"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange. Close errors return the sibling status. Neither error itself has a cycle.
			a, b := stream("a", nil), stream("b", nil)
			first, other := nestedUploadResponse(t, a, nil), nestedUploadResponse(t, b, nil)
			a.err = &h.StatusError{Response: other, Code: http.StatusServiceUnavailable}
			b.err = &h.StatusError{Response: first, Code: http.StatusServiceUnavailable}
			life := r.NewLifetime(func() error { return errors.Join(first.Body.Close(), other.Body.Close()) })
			prior := constantHandler(handled(first, life), errors.Join(a.err, b.err))
			next := constantHandler(
				r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}),
				nil,
			)
			rt := h.NewRoundTripper(prior)
			if mode == "fallback" {
				rt = h.NewRoundTripper(r.Fallback(prior, next))
			}
			req := requestFor(t, http.MethodGet, nil)
			done := make(chan error, 1)
			// Act.
			go func() {
				got, err := rt.RoundTrip(req)
				if got != nil {
					_ = got.Body.Close()
				}
				done <- err
			}()
			// Assert.
			select {
			case err := <-done:
				if !errors.Is(err, a.err) || !errors.Is(err, b.err) || a.closes.Load() != 1 || b.closes.Load() != 1 {
					t.Error(err)
				}
			case <-time.After(500 * time.Millisecond):
				t.Errorf("hung a=%d b=%d", a.closes.Load(), b.closes.Load())
			}
		})
	}
}

func TestNestedTerminalHistory(t *testing.T) {
	// Arrange. A nested rejection cleans a status. Next nested call in the same parent only references the diagnostic.
	body := stream("old", nil)
	status := &h.StatusError{
		Code:     http.StatusServiceUnavailable,
		Response: &http.Response{Body: body, StatusCode: http.StatusServiceUnavailable},
	}
	abort := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
	initial := abort
	initial.Lifetime = r.NewLifetime(body.Close)
	innerA := h.NewRoundTripper(constantHandler(initial, errors.Join(status, errors.New("deny"))))
	innerB := h.NewRoundTripper(constantHandler(abort, status))
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		rejected, aErr := innerA.RoundTrip(c.Request)
		if rejected != nil {
			_ = rejected.Body.Close()
			t.Fatal("unexpected response")
		}
		if body.closes.Load() != 1 || !errors.Is(aErr, status) {
			t.Fatal("setup")
		}
		stale, bErr := innerB.RoundTrip(c.Request)
		if stale != nil {
			t.Error("stale status delivered")
			_ = stale.Body.Close()
		}
		return abort, errors.Join(aErr, bErr)
	})
	// Act.
	got, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
	if got != nil {
		_ = got.Body.Close()
	}
	// Assert.
	if got != nil || body.closes.Load() != 1 || !errors.Is(err, status) {
		t.Errorf("got=%t body=%d status=%t", got != nil, body.closes.Load(), errors.Is(err, status))
	}
}

func TestLateCommon(t *testing.T) {
	for _, mode := range []string{"terminal", "fallback", "concurrent", "control"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange. Both sibling closures report the same additional response in their cleanup errors.
			extra := stream("extra", nil)
			status := &h.StatusError{
				Code:     http.StatusServiceUnavailable,
				Response: &http.Response{StatusCode: http.StatusServiceUnavailable, Body: extra},
			}
			a, b := stream("A", status), stream("B", status)
			first, other := nestedUploadResponse(t, a, nil), nestedUploadResponse(t, b, nil)
			life := r.NewLifetime(func() error {
				if mode == "control" {
					return first.Body.Close()
				}
				if mode == "concurrent" {
					done := make(chan error, 1)
					go func() { done <- first.Body.Close() }()
					return errors.Join(other.Body.Close(), <-done)
				}
				return errors.Join(first.Body.Close(), other.Body.Close())
			})
			leaf := constantHandler(
				handled(first, life),
				errors.Join(
					&h.StatusError{Response: first, Code: http.StatusServiceUnavailable},
					&h.StatusError{Response: other, Code: http.StatusServiceUnavailable},
				),
			)
			if mode == "fallback" {
				leaf = r.Fallback(
					leaf,
					constantHandler(r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent}), nil),
				)
			}
			// Act
			got, err := h.NewRoundTripper(leaf).RoundTrip(requestFor(t, http.MethodGet, nil))
			if got != nil {
				_ = got.Body.Close()
			}
			// Assert
			if got != nil || !errors.Is(err, status) || a.closes.Load() != 1 || b.closes.Load() != 1 ||
				extra.closes.Load() != 1 {
				t.Fatalf(
					"A=%d B=%d extra=%d status=%v",
					a.closes.Load(),
					b.closes.Load(),
					extra.closes.Load(),
					errors.Is(err, status),
				)
			}
		})
	}
}
func TestChildTerminal(t *testing.T) {
	for _, mode := range []string{"sole", "recover", "control"} {
		t.Run(mode, func(t *testing.T) {
			checkChildTerminal(t, mode)
		})
	}
}

func checkChildTerminal(t *testing.T, mode string) {
	t.Helper()
	// Arrange. The handler extracts the nested transport's status or recovers from rejection.
	shared := stream("shared", nil)
	status := &h.StatusError{
		Response: &http.Response{StatusCode: http.StatusServiceUnavailable, Body: shared},
		Code:     http.StatusServiceUnavailable,
	}
	child := h.NewRoundTripper(
		constantHandler(
			handled(status.Response, r.NewLifetime(shared.Close)),
			errors.Join(status, errors.New("reject")),
		),
	)
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		got, err := child.RoundTrip(requestFor(t, http.MethodGet, nil).WithContext(c.Context))
		if got != nil {
			_ = got.Body.Close()
			t.Fatal("unexpected delivery")
		}
		if err == nil || shared.closes.Load() != 1 {
			t.Fatal("bad fixture")
		}
		abort := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
		var se *h.StatusError
		if !errors.As(err, &se) {
			t.Fatal(err)
		}
		if mode == "sole" {
			return abort, se
		}
		if mode == "recover" {
			return r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent}), nil
		}
		return abort, err
	})
	// Act
	req := requestFor(t, http.MethodGet, nil)
	if mode != "sole" {
		req = requestFor(t, http.MethodPost, shared)
	}
	got, err := outer.RoundTrip(req)
	if got != nil {
		_ = got.Body.Close()
	}
	// Assert
	if shared.closes.Load() != 1 || (got != nil) != (mode == "recover") || (err == nil) != (mode == "recover") {
		t.Fatalf("delivered=%t closed=%d err=%v", got != nil, shared.closes.Load(), err)
	}
}

func TestLateSiblingUploads(t *testing.T) {
	for _, mode := range []string{"terminal", "fallback", "concurrent", "control"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange. Two callbacks return distinct extra responses sharing the same upload.
			upload, x, y := stream("shared", nil), stream("x", nil), stream("y", nil)
			sx := &h.StatusError{Code: http.StatusServiceUnavailable, Response: nestedUploadResponse(t, x, upload)}
			sy := &h.StatusError{Code: http.StatusServiceUnavailable, Response: nestedUploadResponse(t, y, upload)}
			a, b := stream("a", sx), stream("b", sy)
			first, other := nestedUploadResponse(t, a, nil), nestedUploadResponse(t, b, nil)
			life := r.NewLifetime(func() error {
				if mode == "control" {
					return first.Body.Close()
				}
				if mode == "concurrent" {
					ch := make(chan error, 1)
					go func() { ch <- first.Body.Close() }()
					return errors.Join(other.Body.Close(), <-ch)
				}
				return errors.Join(first.Body.Close(), other.Body.Close())
			})
			leaf := constantHandler(
				handled(first, life),
				errors.Join(
					&h.StatusError{Code: http.StatusServiceUnavailable, Response: first},
					&h.StatusError{Code: http.StatusServiceUnavailable, Response: other},
				),
			)
			if mode == "fallback" {
				leaf = r.Fallback(
					leaf,
					constantHandler(r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent}), nil),
				)
			}
			// Act.
			got, err := h.NewRoundTripper(leaf).RoundTrip(requestFor(t, http.MethodGet, nil))
			if got != nil {
				_ = got.Body.Close()
			}
			// Assert.
			if got != nil || !errors.Is(err, sx) || !errors.Is(err, sy) || a.closes.Load() != 1 ||
				b.closes.Load() != 1 ||
				x.closes.Load() != 1 ||
				y.closes.Load() != 1 ||
				upload.closes.Load() != 1 {
				t.Errorf(
					"a=%d b=%d x=%d y=%d shared upload=%d err=%v",
					a.closes.Load(),
					b.closes.Load(),
					x.closes.Load(),
					y.closes.Load(),
					upload.closes.Load(),
					err,
				)
			}
		})
	}
}

type clearingCloser struct{ clear func() }

func (b *clearingCloser) Read([]byte) (int, error) { return 0, errors.New("unexpected read") }
func (b *clearingCloser) Close() error             { b.clear(); return nil }
func TestLateConcurrentClear(t *testing.T) {
	// Arrange. Same extra response in both concurrent Close errors. Close releases its original Body field.
	extra := &http.Response{StatusCode: http.StatusServiceUnavailable}
	extra.Body = &clearingCloser{clear: func() { extra.Body = nil }}
	status := &h.StatusError{Code: http.StatusServiceUnavailable, Response: extra}
	first, other := nestedUploadResponse(t, stream("a", status), nil), nestedUploadResponse(t, stream("b", status), nil)
	life := r.NewLifetime(func() error {
		ch := make(chan error, 1)
		go func() { ch <- first.Body.Close() }()
		return errors.Join(other.Body.Close(), <-ch)
	})
	leaf := constantHandler(
		handled(first, life),
		errors.Join(
			&h.StatusError{Code: http.StatusServiceUnavailable, Response: first},
			&h.StatusError{Code: http.StatusServiceUnavailable, Response: other},
		),
	)
	// Act.
	got, err := h.NewRoundTripper(leaf).RoundTrip(requestFor(t, http.MethodGet, nil))
	// Assert.
	if got != nil {
		_ = got.Body.Close()
	}
	if got != nil || !errors.Is(err, status) || extra.Body != nil {
		t.Fatal(err)
	}
}

func TestPlainLateMixed(t *testing.T) {
	for _, order := range []string{"upload-first", "response-first"} {
		t.Run(order, func(t *testing.T) {
			// Arrange.
			shared, x := stream("shared", nil), stream("x", nil)
			sx := &h.StatusError{Code: http.StatusServiceUnavailable, Response: nestedUploadResponse(t, x, shared)}
			rawTransport := h.NewRoundTripper(
				constantHandler(
					r.BasicHandled(&http.Response{StatusCode: http.StatusServiceUnavailable, Body: shared}),
					nil,
				),
			)
			raw, rawErr := rawTransport.RoundTrip(requestFor(t, http.MethodGet, nil))
			if rawErr != nil {
				t.Fatal(rawErr)
			}
			sy := &h.StatusError{Code: http.StatusServiceUnavailable, Response: raw}
			a, b := stream("a", sx), stream("b", sy)
			first, other := nestedUploadResponse(t, a, nil), nestedUploadResponse(t, b, nil)
			if order == "response-first" {
				first, other = other, first
			}
			abort := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
			leaf := constantHandler(
				abort,
				errors.Join(
					&h.StatusError{Code: http.StatusServiceUnavailable, Response: first},
					&h.StatusError{Code: http.StatusServiceUnavailable, Response: other},
				),
			)
			// Act.
			got, err := h.NewRoundTripper(leaf).RoundTrip(requestFor(t, http.MethodGet, nil))
			if got != nil {
				_ = got.Body.Close()
			}
			// Assert.
			if got != nil || !errors.Is(err, sx) || !errors.Is(err, sy) || shared.closes.Load() != 1 ||
				x.closes.Load() != 1 ||
				a.closes.Load() != 1 ||
				b.closes.Load() != 1 {
				t.Errorf(
					"shared=%d x=%d a=%d b=%d err=%v",
					shared.closes.Load(),
					x.closes.Load(),
					a.closes.Load(),
					b.closes.Load(),
					err,
				)
			}
		})
	}
}

func TestLateMixed(t *testing.T) {
	for _, order := range []string{"upload-first", "response-first"} {
		t.Run(order, func(t *testing.T) {
			// Arrange.
			shared, x := stream("shared", nil), stream("x", nil)
			sx := &h.StatusError{Code: http.StatusServiceUnavailable, Response: nestedUploadResponse(t, x, shared)}
			sy := &h.StatusError{Code: http.StatusServiceUnavailable, Response: nestedUploadResponse(t, shared, nil)}
			a, b := stream("a", sx), stream("b", sy)
			first, other := nestedUploadResponse(t, a, nil), nestedUploadResponse(t, b, nil)
			if order == "response-first" {
				first, other = other, first
			}
			life := r.NewLifetime(func() error { return errors.Join(first.Body.Close(), other.Body.Close()) })
			leaf := constantHandler(
				handled(first, life),
				errors.Join(
					&h.StatusError{Code: http.StatusServiceUnavailable, Response: first},
					&h.StatusError{Code: http.StatusServiceUnavailable, Response: other},
				),
			)
			// Act.
			got, err := h.NewRoundTripper(leaf).RoundTrip(requestFor(t, http.MethodGet, nil))
			if got != nil {
				_ = got.Body.Close()
			}
			// Assert.
			if got != nil || !errors.Is(err, sx) || !errors.Is(err, sy) || shared.closes.Load() != 1 ||
				x.closes.Load() != 1 ||
				a.closes.Load() != 1 ||
				b.closes.Load() != 1 {
				t.Errorf(
					"shared=%d x=%d a=%d b=%d err=%v",
					shared.closes.Load(),
					x.closes.Load(),
					a.closes.Load(),
					b.closes.Load(),
					err,
				)
			}
		})
	}
}

func TestConcurrentClearStatus(t *testing.T) {
	// Arrange. As TestLateConcurrentClear, callback clears the status.Response field.
	extra := &http.Response{StatusCode: http.StatusServiceUnavailable}
	status := &h.StatusError{Code: http.StatusServiceUnavailable, Response: extra}
	extra.Body = &clearingCloser{clear: func() { status.Response = nil }}
	first, other := nestedUploadResponse(t, stream("a", status), nil), nestedUploadResponse(t, stream("b", status), nil)
	life := r.NewLifetime(func() error {
		ch := make(chan error, 1)
		go func() { ch <- first.Body.Close() }()
		return errors.Join(other.Body.Close(), <-ch)
	})
	leaf := constantHandler(
		handled(first, life),
		errors.Join(
			&h.StatusError{Code: http.StatusServiceUnavailable, Response: first},
			&h.StatusError{Code: http.StatusServiceUnavailable, Response: other},
		),
	)
	// Act.
	got, err := h.NewRoundTripper(leaf).RoundTrip(requestFor(t, http.MethodGet, nil))
	// Assert.
	if got != nil {
		_ = got.Body.Close()
	}
	if got != nil || !errors.Is(err, status) || status.Response != nil {
		t.Fatal(err)
	}
}

func TestCloseExtractedStatus(t *testing.T) {
	// Arrange. A delivered body's Close rejects an additional status and closes it.
	extra := stream("closed", nil)
	status := &h.StatusError{
		Code:     http.StatusServiceUnavailable,
		Response: &http.Response{StatusCode: http.StatusServiceUnavailable, Body: extra},
	}
	body := stream("main", status)
	child := h.NewRoundTripper(
		constantHandler(handled(&http.Response{StatusCode: http.StatusOK, Body: body}, r.NewLifetime(body.Close)), nil),
	)
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		got, err := child.RoundTrip(c.Request)
		if err != nil {
			t.Fatal(err)
		}
		err = got.Body.Close()
		var extracted *h.StatusError
		if !errors.As(err, &extracted) || extra.closes.Load() != 1 {
			t.Fatal("setup", err)
		}
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), extracted
	})
	// Act.
	got, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
	if got != nil {
		_ = got.Body.Close()
	}
	// Assert.
	if got != nil || !errors.Is(err, status) || extra.closes.Load() != 1 {
		t.Fatalf("delivered=%t error=%v closed=%d", got != nil, err, extra.closes.Load())
	}
}

func TestCloseSuccessful(t *testing.T) {
	for _, mode := range []string{"stale", "alias", "upload", "failed-control"} {
		t.Run(mode, func(t *testing.T) {
			checkSuccessfulClose(t, mode)
		})
	}
}

func checkSuccessfulClose(t *testing.T, mode string) {
	t.Helper()
	// Arrange. Child consumes a sole status, outer handler then reuses it or its stream.
	body := stream("body", nil)
	if mode == "failed-control" {
		body.err = errors.New("failed close")
	}
	status := &h.StatusError{
		Code:     http.StatusServiceUnavailable,
		Response: &http.Response{StatusCode: http.StatusServiceUnavailable, Body: body},
	}
	child := h.NewRoundTripper(constantHandler(handled(status.Response, r.NewLifetime(body.Close)), status))
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		got, err := child.RoundTrip(requestFor(t, http.MethodGet, nil).WithContext(c.Context))
		if err != nil {
			t.Fatal(err)
		}
		if err = got.Body.Close(); !errors.Is(err, body.err) || body.closes.Load() != 1 {
			t.Fatal("bad fixture", err)
		}
		if mode == "upload" {
			return r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent}), nil
		}
		if mode == "alias" {
			status = &h.StatusError{
				Code:     http.StatusServiceUnavailable,
				Response: &http.Response{StatusCode: http.StatusServiceUnavailable, Body: body},
			}
		}
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), status
	})
	req := requestFor(t, http.MethodGet, nil)
	if mode == "upload" {
		req = requestFor(t, http.MethodPost, body)
	}
	// Act.
	got, err := outer.RoundTrip(req)
	if got != nil {
		_ = got.Body.Close()
	}
	// Assert.
	if (got != nil) != (mode == "upload") || body.closes.Load() != 1 {
		t.Errorf("delivered=%v closes=%d err=%v", got != nil, body.closes.Load(), err)
	}
}

func TestDeliveredMixed(t *testing.T) {
	for _, mode := range []string{"terminal", "owner", "owner-upload", "empty-reject", "empty-reject-control"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange. Two extra status callbacks produce conflicting upload and response aliases.
			shared, x := stream("shared", nil), stream("x", nil)
			sx := &h.StatusError{Code: http.StatusServiceUnavailable, Response: nestedUploadResponse(t, x, shared)}
			sy := &h.StatusError{Code: http.StatusServiceUnavailable, Response: nestedUploadResponse(t, shared, nil)}
			a, b := stream("a", sx), stream("b", sy)
			first, other := nestedUploadResponse(t, a, nil), nestedUploadResponse(t, b, nil)
			if mode == "empty-reject-control" {
				first, other = other, first
			}
			s1, s2 := &h.StatusError{
				Code:     http.StatusServiceUnavailable,
				Response: first,
			}, &h.StatusError{
				Code:     http.StatusServiceUnavailable,
				Response: other,
			}
			root := stream("root", errors.Join(s1, s2))
			req := requestFor(t, http.MethodGet, nil)
			leaf := constantHandler(
				handled(&http.Response{StatusCode: http.StatusOK, Body: root}, r.NewLifetime(root.Close)),
				nil,
			)
			switch mode {
			case "terminal":
				leaf = constantHandler(r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), root.err)
			case "owner-upload":
				root.err = s1
				req = requestFor(t, http.MethodPost, stream("upload", s2))
			case "empty-reject", "empty-reject-control":
				leaf = constantHandler(
					handled(
						&http.Response{StatusCode: http.StatusNoContent},
						r.NewLifetime(func() error { return root.err }),
					),
					errors.New("reject"),
				)
			}
			// Act.
			got, err := h.NewRoundTripper(leaf).RoundTrip(req)
			if got != nil {
				err = got.Body.Close()
			}
			// Assert.
			if !errors.Is(err, sx) || !errors.Is(err, sy) || a.closes.Load() != 1 || b.closes.Load() != 1 ||
				x.closes.Load() != 1 ||
				shared.closes.Load() != 1 {
				t.Errorf(
					"delivered=%v shared=%d x=%d a=%d b=%d err=%v",
					got != nil,
					shared.closes.Load(),
					x.closes.Load(),
					a.closes.Load(),
					b.closes.Load(),
					err,
				)
			}
		})
	}
}

func TestOwnerAndUpload(t *testing.T) {
	for _, mode := range []string{"delivered", "rejected", "reversed"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange. The response and upload each fail with an additional status.
			shared, x := stream("shared", nil), stream("x", nil)
			sx := &h.StatusError{Code: http.StatusServiceUnavailable, Response: nestedUploadResponse(t, x, shared)}
			sy := &h.StatusError{Code: http.StatusServiceUnavailable, Response: nestedUploadResponse(t, shared, nil)}
			if mode == "reversed" {
				sx, sy = sy, sx
			}
			response, upload := stream("response", sx), stream("upload", sy)
			var cause error
			if mode == "rejected" {
				cause = errors.New("reject")
			}
			leaf := constantHandler(
				handled(&http.Response{StatusCode: http.StatusOK, Body: response}, r.NewLifetime(response.Close)),
				cause,
			)
			// Act.
			got, err := h.NewRoundTripper(leaf).RoundTrip(requestFor(t, http.MethodPost, upload))
			if got != nil {
				err = got.Body.Close()
			}
			// Assert.
			if !errors.Is(err, sx) || !errors.Is(err, sy) || shared.closes.Load() != 1 || x.closes.Load() != 1 ||
				response.closes.Load() != 1 ||
				upload.closes.Load() != 1 {
				t.Errorf(
					"shared=%d x=%d response=%d upload=%d err=%v",
					shared.closes.Load(),
					x.closes.Load(),
					response.closes.Load(),
					upload.closes.Load(),
					err,
				)
			}
		})
	}
}

func TestLateDepth(t *testing.T) {
	for _, depth := range []int{0, 1, 2} {
		// Arrange
		shared, x := stream("shared", nil), stream("x", nil)
		wrap := func(b *countedStream) *h.StatusError {
			return &h.StatusError{Code: http.StatusServiceUnavailable, Response: nestedUploadResponse(t, b, nil)}
		}
		sx := &h.StatusError{Code: http.StatusServiceUnavailable, Response: nestedUploadResponse(t, x, shared)}
		sy := wrap(shared)
		for range depth {
			sy = wrap(stream("middle", sy))
		}
		a, b := stream("a", sx), stream("b", sy)
		abort := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
		leaf := constantHandler(abort, errors.Join(wrap(a), wrap(b)))
		// Act
		got, err := h.NewRoundTripper(leaf).RoundTrip(requestFor(t, http.MethodGet, nil))
		if got != nil {
			_ = got.Body.Close()
		}
		// Assert
		if got != nil || !errors.Is(err, sx) || !errors.Is(err, sy) || shared.closes.Load() != 1 {
			t.Errorf("depth=%d shared=%d err=%v", depth, shared.closes.Load(), err)
		}
	}
}

func TestLatePlain(t *testing.T) {
	for _, depth := range []int{0, 1, 2} {
		// Arrange. No user Lifetime. All closes on the shared pointer are initiated solely by NewRoundTripper.
		shared, x := stream("shared", nil), stream("x", nil)
		wrap := func(b *countedStream, req *http.Request) *h.StatusError {
			child := h.NewRoundTripper(
				constantHandler(
					r.BasicHandled(&http.Response{StatusCode: http.StatusServiceUnavailable, Body: b}),
					nil,
				),
			)
			resp, err := child.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			return &h.StatusError{Code: http.StatusServiceUnavailable, Response: resp}
		}
		noUpload := func(b *countedStream) *h.StatusError { return wrap(b, requestFor(t, http.MethodGet, nil)) }
		sx := wrap(x, requestFor(t, http.MethodPost, shared))
		sy := noUpload(shared)
		for range depth {
			sy = noUpload(stream("middle", sy))
		}
		a, b := stream("a", sx), stream("b", sy)
		abort := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
		leaf := constantHandler(abort, errors.Join(noUpload(a), noUpload(b)))
		// Act
		got, err := h.NewRoundTripper(leaf).RoundTrip(requestFor(t, http.MethodGet, nil))
		if got != nil {
			_ = got.Body.Close()
		}
		// Assert
		if got != nil || !errors.Is(err, sx) || !errors.Is(err, sy) || shared.closes.Load() != 1 {
			t.Errorf("depth=%d shared=%d err=%v", depth, shared.closes.Load(), err)
		}
	}
}

func TestUnownedSuccess(t *testing.T) {
	for _, mode := range []string{"original", "copy", "raw", "nested"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange. No user close functions.
			shared := stream("shared", nil)
			original := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: shared}
			child := h.NewRoundTripper(constantHandler(r.BasicHandled(original), nil))
			if mode == "nested" {
				inner := child
				child = h.NewRoundTripper(
					func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
						resp, err := inner.RoundTrip(c.Request)
						return r.BasicHandled(resp), err
					},
				)
			}
			outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				got, err := child.RoundTrip(c.Request)
				if err != nil || got.Body.Close() != nil || shared.closes.Load() != 1 {
					t.Fatal("bad setup", err)
				}
				status := &h.StatusError{Code: http.StatusServiceUnavailable, Response: original}
				switch mode {
				case "copy":
					status.Response = got
				case "raw", "nested":
					status.Response = &http.Response{StatusCode: http.StatusServiceUnavailable, Body: shared}
				}
				return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), status
			})
			// Act
			got, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
			if got != nil {
				_ = got.Body.Close()
			}
			// Assert
			if got != nil || err == nil || shared.closes.Load() != 1 {
				t.Fatalf("response=%t err=%v closes=%d", got != nil, err, shared.closes.Load())
			}
		})
	}
}

func TestNestedOriginal(t *testing.T) {
	for _, mode := range []string{"normal", "clear", "no-body", "marker", "no-body-direct", "clear-fail"} {
		t.Run(mode, func(t *testing.T) {
			checkNestedOriginal(t, mode)
		})
	}
}

func checkNestedOriginal(t *testing.T, mode string) {
	t.Helper()
	// Arrange. Propagate the request context. The intermediate transport only forwards the response.
	body := stream("hello", nil)
	original := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: body}
	if mode == "no-body" || mode == "no-body-direct" {
		original.Body = nil
	}
	if mode == "marker" {
		original.Body = http.NoBody
	}
	status := &h.StatusError{Response: original, Code: http.StatusServiceUnavailable}
	calls := 0
	owner := r.NewLifetime(func() error {
		calls++
		if original.Body != nil {
			_ = original.Body.Close()
		}
		if mode == "clear" || mode == "clear-fail" {
			original.Body = nil
		}
		if mode == "clear-fail" {
			return errors.New("owner")
		}
		return nil
	})
	inner := h.NewRoundTripper(constantHandler(handled(original, owner), status))
	mid := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		got, err := inner.RoundTrip(c.Request)
		return r.BasicHandled(got), err
	})
	if mode == "no-body-direct" {
		mid = inner
	}
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		got, err := mid.RoundTrip(c.Request)
		if err != nil {
			t.Fatal(err)
		}
		closeErr := got.Body.Close()
		if (closeErr != nil) != (mode == "clear-fail") || calls != 1 {
			t.Fatal("invalid fixture", calls, closeErr)
		}
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), status
	})
	// Act.
	got, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
	if got != nil {
		_ = got.Body.Close()
	}
	// Assert.
	if got != nil || !errors.Is(err, status) {
		t.Errorf("delivered=%t err=%v owner=%d", got != nil, err, calls)
	}
}

func TestLateUpload(t *testing.T) {
	for _, mode := range []string{"upload-first", "sender-first", "upload-first-raw", "sender-first-raw"} {
		t.Run(mode, func(t *testing.T) {
			checkLateUpload(t, mode)
		})
	}
}

func checkLateUpload(t *testing.T, mode string) {
	t.Helper()
	// Arrange. Two extra responses each with a different upload. No user Lifetime.
	shared, sender := stream("shared", nil), stream("sender", nil)
	one, two := stream("one", nil), stream("two", nil)
	var later *h.StatusError
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		spawn := func(body *countedStream, upload *countedStream) *h.StatusError {
			req := requestFor(t, http.MethodGet, nil)
			if upload != nil {
				req = requestFor(t, http.MethodPost, upload)
			}
			child := h.NewRoundTripper(
				constantHandler(
					r.BasicHandled(&http.Response{StatusCode: http.StatusServiceUnavailable, Body: body}),
					nil,
				),
			)
			got, err := child.RoundTrip(req.WithContext(c.Context))
			if err != nil {
				t.Fatal(err)
			}
			return &h.StatusError{Code: http.StatusServiceUnavailable, Response: got}
		}
		if mode == "upload-first-raw" || mode == "sender-first-raw" {
			later = &h.StatusError{
				Code:     http.StatusServiceUnavailable,
				Response: &http.Response{StatusCode: http.StatusServiceUnavailable, Body: shared},
			}
		} else {
			later = spawn(shared, nil)
		}
		sender.err = later
		a, b := spawn(one, shared), spawn(two, sender)
		if mode == "sender-first" || mode == "sender-first-raw" {
			a, b = b, a
		}
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), errors.Join(a, b)
	})
	// Act.
	got, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
	if got != nil {
		_ = got.Body.Close()
	}
	// Assert.
	if got != nil || !errors.Is(err, later) || shared.closes.Load() != 1 || sender.closes.Load() != 1 ||
		one.closes.Load() != 1 ||
		two.closes.Load() != 1 {
		t.Errorf(
			"delivered=%t err=%v shared=%d sender=%d one=%d two=%d",
			got != nil,
			err,
			shared.closes.Load(),
			sender.closes.Load(),
			one.closes.Load(),
			two.closes.Load(),
		)
	}
}

func TestTwinResponses(t *testing.T) {
	for mode, depths := range map[string][2]int{"both-wrapped": {1, 1}, "one-wrapped": {1, 0}, "none-wrapped": {0, 0}, "nested": {2, 3}} {
		t.Run(mode, func(t *testing.T) {
			// Arrange. Both references point at the same physical resource, with no user Lifetime.
			shared := stream("shared", nil)
			outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				spawn := func(depth int) *h.StatusError {
					resp := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: shared}
					for range depth {
						child := h.NewRoundTripper(constantHandler(r.BasicHandled(resp), nil))
						got, err := child.RoundTrip(c.Request)
						if err != nil {
							t.Fatal(err)
						}
						resp = got
					}
					return &h.StatusError{Code: http.StatusServiceUnavailable, Response: resp}
				}
				return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), errors.Join(
					spawn(depths[0]),
					spawn(depths[1]),
				)
			})
			// Act.
			got, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
			if got != nil {
				_ = got.Body.Close()
			}
			// Assert.
			if got != nil || err == nil || shared.closes.Load() != 1 {
				t.Errorf("delivered=%t err=%v shared=%d", got != nil, err, shared.closes.Load())
			}
		})
	}
}

func TestNestedUploadControl(t *testing.T) {
	for _, mode := range []string{"normal", "owner", "late", "lateupload"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange.
			shared := stream("shared", nil)
			x := stream("x", nil)
			sx := &h.StatusError{Response: nestedUploadResponse(t, x, shared), Code: http.StatusServiceUnavailable}
			fail := errors.New("fail")
			status := sx
			if mode == "late" {
				status = &h.StatusError{
					Response: nestedUploadResponse(t, stream("a", sx), nil),
					Code:     http.StatusServiceUnavailable,
				}
			}
			if mode == "lateupload" {
				status = &h.StatusError{
					Response: nestedUploadResponse(t, stream("a", nil), stream("u", sx)),
					Code:     http.StatusServiceUnavailable,
				}
			}
			leaf := constantHandler(
				r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](),
				errors.Join(fail, status),
			)
			if mode == "owner" {
				leaf = constantHandler(r.BasicHandled(sx.Response), nil)
			}
			// Act.
			got, err := h.NewRoundTripper(leaf).RoundTrip(requestFor(t, http.MethodPost, shared))
			if got != nil {
				err = got.Body.Close()
			}
			// Assert.
			if shared.closes.Load() != 1 || x.closes.Load() != 1 {
				t.Errorf("shared=%d x=%d err=%v", shared.closes.Load(), x.closes.Load(), err)
			}
		})
	}
}

func TestSharedReaderAlias(t *testing.T) {
	for _, mode := range []string{"nested-upload", "nested-upload-error", "late-response", "late-response-error", "late-upload", "late-upload-error", "control"} {
		t.Run(mode, func(t *testing.T) {
			checkSharedReaderAlias(t, mode)
		})
	}
}

func checkSharedReaderAlias(t *testing.T, mode string) {
	t.Helper()
	// Arrange. Two references to one shared pointer. No user Lifetime.
	shared := stream("raw", nil)
	req := requestFor(t, http.MethodGet, nil)
	var cause error
	var later error
	if mode == "nested-upload-error" || mode == "late-response-error" || mode == "late-upload-error" {
		cause = errors.New("reject")
	}
	leaf := h.NewRoundTripper(
		constantHandler(r.BasicHandled(&http.Response{StatusCode: http.StatusServiceUnavailable, Body: shared}), nil),
	)
	got, err := leaf.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	later = &h.StatusError{Response: got, Code: http.StatusServiceUnavailable}
	switch mode {
	case "nested-upload", "nested-upload-error":
		req = requestFor(t, http.MethodPost, got.Body)
	case "late-response", "late-response-error":
		shared.err = later
	case "late-upload", "late-upload-error":
		req = requestFor(t, http.MethodPost, stream("upload", later))
	case "control":
		cause = errors.Join(later, errors.New("reject"))
	}
	outer := h.NewRoundTripper(
		constantHandler(r.BasicHandled(&http.Response{StatusCode: http.StatusOK, Body: shared}), cause),
	)
	// Act.
	resp, err := outer.RoundTrip(req)
	if resp != nil {
		err = resp.Body.Close()
	}
	// Assert.
	if shared.closes.Load() != 1 {
		t.Errorf("shared=%d err=%v", shared.closes.Load(), err)
	}
}

func TestLateWrapper(t *testing.T) {
	for _, mode := range []string{"response", "upload", "rejected", "rejected-upload", "rejected-alias", "rejected-wrap-first"} {
		t.Run(mode, func(t *testing.T) {
			checkLateWrapper(t, mode)
		})
	}
}

func checkLateWrapper(t *testing.T, mode string) {
	t.Helper()
	// Arrange. All cleanup is handled by Routery, no user lifetime.
	shared := stream("shared", nil)
	req := requestFor(t, http.MethodGet, nil)
	if mode == "upload" || mode == "rejected-upload" {
		req = requestFor(t, http.MethodPost, shared)
	}
	source := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: shared}
	var later *h.StatusError
	rt := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		inner := h.NewRoundTripper(
			constantHandler(
				r.BasicHandled(&http.Response{StatusCode: http.StatusServiceUnavailable, Body: shared}),
				nil,
			),
		)
		resp, err := inner.RoundTrip(requestFor(t, http.MethodGet, nil).WithContext(c.Context))
		if err != nil {
			t.Fatal(err)
		}
		later = &h.StatusError{Response: resp, Code: http.StatusServiceUnavailable}
		shared.err = later
		cause := errors.New("rejected")
		abort := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
		switch mode {
		case "upload":
			return r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent}), nil
		case "rejected-upload":
			return abort, cause
		case "rejected":
			return r.BasicHandled(source), cause
		case "rejected-alias", "rejected-wrap-first":
			source2 := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: stream("second", later)}
			if mode == "rejected-wrap-first" {
				source2, source = source, source2
			}
			shared.err = nil
			return abort, errors.Join(
				&h.StatusError{Code: http.StatusServiceUnavailable, Response: source},
				&h.StatusError{Code: http.StatusServiceUnavailable, Response: source2},
			)
		default:
			return r.BasicHandled(source), nil
		}
	})
	// Act
	got, err := rt.RoundTrip(req)
	if got != nil {
		err = got.Body.Close()
	}
	// Assert
	if shared.closes.Load() != 1 || !errors.Is(err, later) {
		t.Fatalf("shared closes=%d err=%v", shared.closes.Load(), err)
	}
}

func TestActiveWrapped(t *testing.T) {
	for _, mode := range []string{"active-response", "active-upload", "raw-control"} {
		t.Run(mode, func(t *testing.T) {
			checkActiveWrapped(t, mode)
		})
	}
}

func checkActiveWrapped(t *testing.T, mode string) {
	t.Helper()
	// Arrange
	body := stream("one", nil)
	closeErr := errors.New("independent upload cleanup")
	independent := stream("independent", closeErr)
	var later *h.StatusError
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		first := h.NewRoundTripper(
			constantHandler(r.BasicHandled(&http.Response{Body: body, StatusCode: http.StatusOK}), nil),
		)
		a, err := first.RoundTrip(c.Request)
		if err != nil {
			t.Fatal(err)
		}
		req := requestFor(t, http.MethodPost, independent).WithContext(c.Context)
		source := &http.Response{Body: a.Body, StatusCode: http.StatusServiceUnavailable}
		if mode == "active-upload" {
			source.Body, req.Body = independent, a.Body
		}
		if mode == "raw-control" {
			source.Body = body
		}
		second := h.NewRoundTripper(constantHandler(r.BasicHandled(source), nil))
		b, err := second.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		later = &h.StatusError{Response: b, Code: http.StatusServiceUnavailable}
		body.err = later
		return r.BasicHandled(a), nil
	})
	// Act
	got, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}
	err = got.Body.Close()
	// Assert
	if !errors.Is(err, later) || !errors.Is(err, closeErr) || body.closes.Load() != 1 ||
		independent.closes.Load() != 1 {
		t.Errorf("body=%d independent=%d err=%v", body.closes.Load(), independent.closes.Load(), err)
	}
}

type closedPipeReader struct{ *countedStream }

func (r *closedPipeReader) Read(p []byte) (int, error) {
	if r.closes.Load() != 0 {
		return 0, io.ErrClosedPipe
	}
	return r.Reader.Read(p)
}

func TestStaleReader(t *testing.T) {
	for _, mode := range []string{"wrapped", "success", "raw-control"} {
		t.Run(mode, func(t *testing.T) {
			checkStaleReader(t, mode)
		})
	}
}

func checkStaleReader(t *testing.T, mode string) {
	t.Helper()
	// Arrange
	raw := &closedPipeReader{stream("reply", nil)}
	independent := stream("independent", nil)
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		child := h.NewRoundTripper(
			constantHandler(r.BasicHandled(&http.Response{Body: raw, StatusCode: http.StatusServiceUnavailable}), nil),
		)
		a, err := child.RoundTrip(c.Request)
		if err != nil {
			t.Fatal(err)
		}
		reply := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: raw}
		if mode != "raw-control" {
			b := h.NewRoundTripper(constantHandler(r.BasicHandled(reply), nil))
			reply, err = b.RoundTrip(requestFor(t, http.MethodPost, independent).WithContext(c.Context))
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := a.Body.Close(); err != nil || raw.closes.Load() != 1 {
			t.Fatal("invalid setup", err)
		}
		if mode == "success" {
			reply.StatusCode = http.StatusOK
			return r.BasicHandled(reply), nil
		}
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), &h.StatusError{
			Response: reply,
			Code:     http.StatusServiceUnavailable,
		}
	})
	// Act
	got, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
	if got != nil {
		_, e := got.Body.Read(make([]byte, 1))
		t.Logf("read=%v", e)
		_ = got.Body.Close()
	}
	// Assert
	if got != nil || err == nil || raw.closes.Load() != 1 || (mode != "raw-control" && independent.closes.Load() != 1) {
		t.Errorf(
			"delivered=%v err=%v raw=%d independent=%d",
			got != nil,
			err,
			raw.closes.Load(),
			independent.closes.Load(),
		)
	}
}

func siblingStatus(resp *http.Response) *h.StatusError {
	return &h.StatusError{Response: resp, Code: http.StatusServiceUnavailable}
}

func siblingResponse(t *testing.T, req *http.Request, raw *countedStream) *http.Response {
	got, err := h.NewRoundTripper(constantHandler(r.BasicHandled(&http.Response{StatusCode: http.StatusServiceUnavailable, Body: raw}), nil)).
		RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestStaleSibling(t *testing.T) {
	for _, mode := range []string{"sole", "joined", "late", "success", "first", "last"} {
		t.Run(mode, func(t *testing.T) {
			checkStaleSibling(t, mode)
		})
	}
}

func checkStaleSibling(t *testing.T, mode string) {
	t.Helper()
	// Arrange
	shared, upload := stream("shared", nil), stream("upload", nil)
	current := stream("current", nil)
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		a := siblingResponse(t, c.Request, shared)
		b := siblingResponse(t, requestFor(t, http.MethodPost, upload).WithContext(c.Context), shared)
		if err := a.Body.Close(); err != nil || shared.closes.Load() != 1 {
			t.Fatal("setup", err)
		}
		abort := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
		switch mode {
		case "first", "last":
			abort.Lifetime = r.NewLifetime(current.Close)
			live := siblingStatus(&http.Response{Body: current})
			if mode == "first" {
				return abort, errors.Join(siblingStatus(b), live)
			}
			return abort, errors.Join(live, siblingStatus(b))
		case "joined":
			return abort, errors.Join(siblingStatus(b), errors.New("abort"))
		case "late":
			return r.BasicHandled(
				&http.Response{StatusCode: http.StatusOK, Body: stream("root", siblingStatus(b))},
			), nil
		case "success":
			return r.BasicHandled(b), nil
		default:
			return abort, siblingStatus(b)
		}
	})
	// Act
	got, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
	if got != nil {
		err = got.Body.Close()
	}
	// Assert
	if (mode == "first" || mode == "last") && current.closes.Load() != 1 {
		t.Errorf("current closed %d times", current.closes.Load())
	}
	if (got != nil) != (mode == "late") || shared.closes.Load() != 1 || upload.closes.Load() != 1 {
		t.Errorf("delivered=%t shared=%d upload=%d err=%v", got != nil, shared.closes.Load(), upload.closes.Load(), err)
	}
}

func TestBackRef(t *testing.T) {
	for _, mode := range []string{"automatic", "custom", "via-upload", "via-custom"} {
		t.Run(mode, func(t *testing.T) {
			checkBackRef(t, mode)
		})
	}
}

func checkBackRef(t *testing.T, mode string) {
	t.Helper()
	// Arrange.
	body := stream("one", nil)
	other := stream("other", nil)
	fail := errors.New("independent upload")
	u := stream("two", fail)
	var later *h.StatusError
	rt := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		a := siblingResponse(t, c.Request, body)
		var owner *r.Lifetime
		if mode == "custom" || mode == "via-custom" {
			owner = r.NewLifetime(a.Body.Close)
		}
		bb := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: a.Body}
		b, err := h.NewRoundTripper(constantHandler(handled(bb, owner), nil)).
			RoundTrip(requestFor(t, http.MethodPost, u).WithContext(c.Context))
		if err != nil {
			t.Fatal(err)
		}
		if mode == "via-upload" || mode == "via-custom" {
			b = siblingResponse(t, requestFor(t, http.MethodPost, b.Body).WithContext(c.Context), other)
		}
		later = siblingStatus(b)
		body.err = later
		return r.BasicHandled(a), nil
	})
	// Act.
	got, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan error, 1)
	go func() { ch <- got.Body.Close() }()
	select {
	case err = <-ch:
	case <-time.After(time.Second):
		t.Fatal("recursive close")
	}
	// Assert.
	if body.closes.Load() != 1 || u.closes.Load() != 1 || !errors.Is(err, fail) || !errors.Is(err, later) {
		t.Errorf("body=%d upload=%d err=%v", body.closes.Load(), u.closes.Load(), err)
	}
}

func TestStandardBackRef(t *testing.T) {
	for _, direct := range []bool{false, true} {
		for _, via := range []bool{false, true} {
			name := "direct"
			if via {
				name = "via-upload"
			}
			if direct {
				name += "-leaf"
			}
			t.Run(name, func(t *testing.T) {
				checkStandardBackRef(t, direct, via)
			})
		}
	}
}

func checkStandardBackRef(t *testing.T, direct, via bool) {
	t.Helper()
	// Arrange. No explicit Lifetime anywhere. The duplicate reference is a Routery delivery.
	body := stream("one", nil)
	other := stream("other", nil)
	fail := errors.New("independent upload")
	u := stream("two", fail)
	var later *h.StatusError
	rt := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		a := siblingResponse(t, c.Request, body)
		leaf := backRefClient(a, direct)
		req := requestFor(t, http.MethodPost, u).WithContext(c.Context)
		req.GetBody = func() (io.ReadCloser, error) { return stream("two", nil), nil }
		b, err := h.NewRoundTripper(h.NewRouteHandler(leaf)).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		if via {
			b = siblingResponse(t, requestFor(t, http.MethodPost, b.Body).WithContext(c.Context), other)
		}
		later = siblingStatus(b)
		body.err = later
		return r.BasicHandled(a), nil
	})
	// Act.
	got, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan error, 1)
	go func() { ch <- got.Body.Close() }()
	select {
	case err = <-ch:
	case <-time.After(time.Second):
		t.Fatal("recursive close")
	}
	// Assert.
	if body.closes.Load() != 1 || u.closes.Load() != 1 || !errors.Is(err, fail) || !errors.Is(err, later) {
		t.Errorf("body=%d upload=%d err=%v", body.closes.Load(), u.closes.Load(), err)
	}
}

func backRefClient(a *http.Response, direct bool) *http.Client {
	if !direct {
		return &http.Client{
			Transport: h.NewRoundTripper(
				constantHandler(
					r.BasicHandled(&http.Response{StatusCode: http.StatusServiceUnavailable, Body: a.Body}),
					nil,
				),
			),
		}
	}
	return &http.Client{Transport: transportFunc(func(attempt *http.Request) (*http.Response, error) {
		_ = attempt.Body.Close()
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: a.Body, Request: attempt}, nil
	})}
}

func TestStaleLeaf(t *testing.T) {
	for _, timeout := range []time.Duration{0, time.Second} {
		runStaleLeaf(t, timeout)
	}
}

func runStaleLeaf(t *testing.T, timeout time.Duration) {
	t.Helper()
	// Arrange. Both routes keep the same stream pointer. The leaf adapter wraps it once.
	raw := &closedPipeReader{stream("reply", nil)}
	u := stream("two", nil)
	rt := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		a, err := h.NewRoundTripper(constantHandler(r.BasicHandled(&http.Response{StatusCode: http.StatusOK, Body: raw}), nil)).
			RoundTrip(c.Request)
		if err != nil {
			t.Fatal(err)
		}
		leaf := &http.Client{
			Timeout: timeout,
			Transport: transportFunc(func(attempt *http.Request) (*http.Response, error) {
				_ = attempt.Body.Close()
				return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: raw, Request: attempt}, nil
			}),
		}
		req := requestFor(t, http.MethodPost, u).WithContext(c.Context)
		req.GetBody = func() (io.ReadCloser, error) { return stream("two", nil), nil }
		b, err := h.NewRoundTripper(h.NewRouteHandler(leaf)).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		if err = a.Body.Close(); err != nil || raw.closes.Load() != 1 {
			t.Fatal("setup", err)
		}
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), siblingStatus(b)
	})
	// Act.
	got, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
	if got != nil {
		_, e := got.Body.Read(make([]byte, 1))
		t.Logf("read=%v", e)
		_ = got.Body.Close()
	}
	// Assert.
	if got != nil || err == nil || raw.closes.Load() != 1 || u.closes.Load() != 1 {
		t.Errorf("delivered=%v err=%v raw=%d upload=%d", got != nil, err, raw.closes.Load(), u.closes.Load())
	}
}

func TestStaleClientOwner(t *testing.T) {
	for _, timeout := range []time.Duration{0, time.Second} {
		runStaleClientOwner(t, timeout)
	}
}

func runStaleClientOwner(t *testing.T, timeout time.Duration) {
	t.Helper()
	// Arrange. The client returns an ownedBody with an independent completion hook.
	raw := stream("reply", nil)
	hooks := 0
	client := &http.Client{Timeout: timeout, Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: raw, Request: req}, nil
	})}
	rt := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		first := siblingResponse(t, c.Request, raw)
		result, err := h.NewRouteHandler(client)(c)
		result.Lifetime.OnClose(func() { hooks++ })
		if closeErr := first.Body.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		return result, err
	})
	// Act.
	got, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
	if got != nil {
		_ = got.Body.Close()
	}
	// Assert.
	if got != nil || err == nil || raw.closes.Load() != 1 || hooks != 1 {
		t.Fatalf("delivered=%t err=%v closed=%d hooks=%d", got != nil, err, raw.closes.Load(), hooks)
	}
}

func TestDirectBackReference(t *testing.T) {
	// Arrange.
	raw := stream("body", nil)
	fail := errors.New("upload")
	upload := stream("upload", fail)
	a := siblingResponse(t, requestFor(t, http.MethodGet, nil), raw)
	life := r.NewLifetime(a.Body.Close)
	calls := 0
	life.OnClose(func() { calls++ })
	b, err := h.NewRoundTripper(constantHandler(handled(&http.Response{StatusCode: http.StatusServiceUnavailable, Body: a.Body}, life), nil)).
		RoundTrip(requestFor(t, http.MethodPost, upload))
	if err != nil {
		t.Fatal(err)
	}
	st := siblingStatus(b)
	raw.err = st
	// Act.
	result := make(chan error, 1)
	go func() { result <- a.Body.Close() }()
	select {
	case err = <-result:
	case <-time.After(time.Second):
		t.Fatal("recursive")
	}
	// Assert.
	if calls != 1 || upload.closes.Load() != 1 || raw.closes.Load() != 1 || !errors.Is(err, fail) ||
		!errors.Is(err, st) {
		t.Errorf("calls=%d upload=%d raw=%d err=%v", calls, upload.closes.Load(), raw.closes.Load(), err)
	}
}

func TestRedirectDenied(t *testing.T) {
	// Arrange.
	raw := stream("redirect", nil)
	fail := errors.New("denied")
	c := &http.Client{Transport: transportFunc(func(q *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusFound,
			Body:       raw,
			Header:     http.Header{"Location": {"https://example.invalid/next"}},
			Request:    q,
		}, nil
	}), CheckRedirect: func(*http.Request, []*http.Request) error { return fail }}
	// Act.
	response, err := h.NewRoundTripper(h.NewRouteHandler(c)).RoundTrip(requestFor(t, http.MethodGet, nil))
	// Assert.
	if response != nil {
		_ = response.Body.Close()
	}
	if response != nil || !errors.Is(err, fail) || raw.closes.Load() != 1 {
		t.Fatalf("closed=%d err=%v", raw.closes.Load(), err)
	}
}
func TestCallbackBackReference(t *testing.T) {
	for _, via := range []bool{false, true} {
		checkCallbackBackReference(t, via)
	}
}

func checkCallbackBackReference(t *testing.T, via bool) {
	t.Helper()
	// Arrange.
	raw := stream("body", nil)
	fail := errors.New("upload")
	upload := stream("upload", fail)
	hooks := 0
	var st *h.StatusError
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		a := siblingResponse(t, c.Request, raw)
		life := r.NewLifetime(a.Body.Close)
		life.OnClose(func() { hooks++ })
		b, err := h.NewRoundTripper(constantHandler(handled(&http.Response{StatusCode: http.StatusServiceUnavailable, Body: a.Body}, life), nil)).
			RoundTrip(requestFor(t, http.MethodPost, upload).WithContext(c.Context))
		if err != nil {
			t.Fatal(err)
		}
		if via {
			b = siblingResponse(t, requestFor(t, http.MethodPost, b.Body).WithContext(c.Context), stream("other", nil))
		}
		st = siblingStatus(b)
		raw.err = st
		result := make(chan error, 1)
		go func() { result <- a.Body.Close() }()
		select {
		case err = <-result:
		case <-time.After(time.Second):
			t.Fatal("recursive")
		}
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), err
	})
	// Act.
	got, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
	// Assert.
	if got != nil || hooks != 1 || upload.closes.Load() != 1 || raw.closes.Load() != 1 || !errors.Is(err, fail) ||
		!errors.Is(err, st) {
		t.Errorf("hooks=%d upload=%d raw=%d err=%v", hooks, upload.closes.Load(), raw.closes.Load(), err)
	}
}

func TestLateClientStatus(t *testing.T) {
	for _, timeout := range []time.Duration{0, time.Second} {
		runLateClientStatus(t, timeout)
	}
}

func runLateClientStatus(t *testing.T, timeout time.Duration) {
	t.Helper()
	for _, mode := range []string{"success", "abort", "upload"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange.
			raw := stream("raw", nil)
			hooks := 0
			client := &http.Client{
				Timeout: timeout,
				Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: raw, Request: req}, nil
				}),
			}
			rt := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				req := requestFor(t, http.MethodGet, nil).WithContext(c.Context)
				result, err := r.InvokeRouteHandler(c.Context, req, h.NewRouteHandler(client))
				result.Lifetime.OnClose(func() { hooks++ })
				raw.err = err
				if mode == "upload" {
					return r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent}), nil
				}
				res := r.BasicHandled(&http.Response{StatusCode: http.StatusOK, Body: raw})
				if mode == "abort" {
					return res, errors.New("abort")
				}
				return res, nil
			})
			req := requestFor(t, http.MethodGet, nil)
			if mode == "upload" {
				req = requestFor(t, http.MethodPost, raw)
			}
			// Act.
			got, err := rt.RoundTrip(req)
			if got != nil {
				err = got.Body.Close()
			}
			// Assert.
			if raw.closes.Load() != 1 || hooks != 1 || !errors.Is(err, raw.err) {
				t.Errorf("closes=%d hooks=%d err=%v", raw.closes.Load(), hooks, err)
			}
		})
	}
}

func TestConcurrentBackReference(t *testing.T) {
	// Arrange.
	raw := stream("raw", nil)
	a := siblingResponse(t, requestFor(t, http.MethodGet, nil), raw)
	started, resume := make(chan struct{}), make(chan struct{})
	fail := errors.New("owner")
	life := r.NewLifetime(func() error {
		close(started)
		<-resume
		return errors.Join(fail, a.Body.Close())
	})
	response := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: a.Body}
	b, err := h.NewRoundTripper(constantHandler(handled(response, life), nil)).
		RoundTrip(requestFor(t, http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}
	raw.err = siblingStatus(b)
	// Act.
	results := make(chan error, 2)
	go func() { results <- a.Body.Close() }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("owner skipped")
	}
	go func() { results <- a.Body.Close() }()
	select {
	case early := <-results:
		close(resume)
		t.Fatalf("premature close: %v", early)
	case <-time.After(10 * time.Millisecond):
		close(resume)
	}
	// Assert.
	for range 2 {
		select {
		case result := <-results:
			requireCauses(t, result, raw.err, fail)
		case <-time.After(time.Second):
			t.Fatal("recursive Close")
		}
	}
}

func TestRedirectStatus(t *testing.T) {
	for _, joined := range []bool{false, true} {
		// Arrange.
		raw := stream("redirect", nil)
		var st *h.StatusError
		c := &http.Client{
			Transport: transportFunc(func(q *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusFound,
					Body:       raw,
					Header:     http.Header{"Location": {"https://example.invalid/next"}},
					Request:    q,
				}, nil
			}),
			CheckRedirect: func(q *http.Request, _ []*http.Request) error {
				st = &h.StatusError{Response: q.Response, Code: q.Response.StatusCode}
				if joined {
					return errors.Join(errors.New("rejected"), st)
				}
				return st
			},
		}
		// Act.
		out, err := h.NewRoundTripper(h.NewRouteHandler(c)).RoundTrip(requestFor(t, http.MethodGet, nil))
		// Assert.
		if out != nil {
			_ = out.Body.Close()
		}
		if out != nil || !errors.Is(err, st) || raw.closes.Load() != 1 {
			t.Errorf("joined=%t delivered=%t err=%v closes=%d", joined, out != nil, err, raw.closes.Load())
		}
	}
}

func TestRedirectExtracted(t *testing.T) {
	// Arrange.
	raw := stream("redir", nil)
	var resp *http.Response
	c := &http.Client{Transport: transportFunc(func(q *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusFound,
			Body:       raw,
			Header:     http.Header{"Location": {"https://example.invalid/next"}},
			Request:    q,
		}, nil
	}), CheckRedirect: func(q *http.Request, _ []*http.Request) error { resp = q.Response; return errors.New("denied") }}
	outer := h.NewRoundTripper(func(ca r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		res, err := h.NewRouteHandler(c)(ca)
		if err == nil {
			t.Fatal("redirect not denied")
		}
		return res, &h.StatusError{Response: resp, Code: resp.StatusCode}
	})
	// Act.
	out, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
	// Assert.
	if out != nil {
		_ = out.Body.Close()
	}
	if out != nil || err == nil || raw.closes.Load() != 1 {
		t.Errorf("extracted delivered=%t err=%v closes=%d", out != nil, err, raw.closes.Load())
	}
}

func TestLateActiveLeaf(t *testing.T) {
	for _, timeout := range []time.Duration{0, time.Second} {
		runLateActiveLeaf(t, timeout)
	}
}

func runLateActiveLeaf(t *testing.T, timeout time.Duration) {
	t.Helper()
	for _, wrapped := range []bool{false, true} {
		checkLateActiveLeaf(t, wrapped, timeout)
	}
}

func checkLateActiveLeaf(t *testing.T, wrapped bool, timeout time.Duration) {
	t.Helper()
	// Arrange.
	raw := stream("data", nil)
	req := requestFor(t, http.MethodGet, nil)
	a := siblingResponse(t, req, raw)
	c := &http.Client{Timeout: timeout, Transport: transportFunc(func(q *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: a.Body, Request: q}, nil
	})}
	leaf := r.Bulkhead[*http.Request, r.BasicKind, r.BasicReason, *http.Response](1)(h.NewRouteHandler(c))
	result, st := r.InvokeRouteHandler(t.Context(), req, leaf)
	hooks := 0
	result.Lifetime.OnClose(func() { hooks++ })
	if wrapped {
		abort := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
		x, err := h.NewRoundTripper(constantHandler(abort, st)).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		st = siblingStatus(x)
	}
	raw.err = st
	// Act.
	err := a.Body.Close()
	second, next := r.InvokeRouteHandler(t.Context(), req, leaf)
	_ = second.Lifetime.Close()
	// Assert.
	if !errors.Is(err, st) || raw.closes.Load() != 1 || hooks != 1 || errors.Is(next, r.ErrBulkheadFull) {
		t.Errorf("close=%v closes=%d hooks=%d next=%v", err, raw.closes.Load(), hooks, next)
	}
}

func TestRedirectCleared(t *testing.T) {
	for _, timeout := range []time.Duration{0, time.Second} {
		checkRedirectCleared(t, timeout)
	}
}

func checkRedirectCleared(t *testing.T, timeout time.Duration) {
	t.Helper()
	for _, joined := range []bool{false, true} {
		// Arrange.
		raw := stream("redirect", nil)
		response := &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": {"https://example.invalid/next"}},
		}
		body := &extraBody{Reader: raw, closeOnce: func() error { response.Body = nil; return raw.Close() }}
		response.Body = body
		var st *h.StatusError
		c := &http.Client{Timeout: timeout,
			Transport: transportFunc(
				func(q *http.Request) (*http.Response, error) { response.Request = q; return response, nil },
			),
			CheckRedirect: func(q *http.Request, _ []*http.Request) error {
				alias := *q.Response
				st = &h.StatusError{Response: &alias, Code: http.StatusFound}
				if joined {
					return errors.Join(st, errors.New("denied"))
				}
				return st
			},
		}
		// Act.
		out, err := h.NewRoundTripper(h.NewRouteHandler(c)).RoundTrip(requestFor(t, http.MethodGet, nil))
		// Assert.
		if out != nil {
			_ = out.Body.Close()
		}
		if out != nil || !errors.Is(err, st) || raw.closes.Load() != 1 {
			t.Errorf("joined=%t delivered=%t err=%v closes=%d", joined, out != nil, err, raw.closes.Load())
		}
	}
}

func TestLastResponseStaysOpen(t *testing.T) {
	// Arrange.
	raw := stream("redirect", nil)
	client := &http.Client{
		Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound, Body: raw, Request: req,
				Header: http.Header{"Location": {"/next"}},
			}, nil
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	// Act.
	resp, err := h.NewRoundTripper(h.NewRouteHandler(client)).RoundTrip(requestFor(t, http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}
	before := raw.closes.Load()
	data, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	// Assert.
	if before != 0 || string(data) != "redirect" || readErr != nil || closeErr != nil || raw.closes.Load() != 1 {
		t.Fatalf("before=%d data=%q read=%v close=%v after=%d", before, data, readErr, closeErr, raw.closes.Load())
	}
}

func TestDefaultRedirectStatus(t *testing.T) {
	for _, joined := range []bool{false, true} {
		// Arrange.
		raw := stream("redirect", nil)
		var st *h.StatusError
		c := &http.Client{Transport: transportFunc(func(q *http.Request) (*http.Response, error) {
			if q.Response == nil {
				return &http.Response{StatusCode: http.StatusFound, Request: q, Body: raw,
					Header: http.Header{"Location": {"/next"}}}, nil
			}
			st = &h.StatusError{Response: q.Response, Code: http.StatusFound}
			if joined {
				return nil, errors.Join(st, errors.New("denied"))
			}
			return nil, st
		})}
		// Act.
		out, err := h.NewRoundTripper(h.NewRouteHandler(c)).RoundTrip(requestFor(t, http.MethodGet, nil))
		before := raw.closes.Load()
		if out != nil {
			_ = out.Body.Close()
		}
		// Assert.
		if out != nil || !errors.Is(err, st) || raw.closes.Load() != 1 {
			t.Errorf(
				"joined=%v delivered=%v err=%v before=%d after=%d",
				joined,
				out != nil,
				err,
				before,
				raw.closes.Load(),
			)
		}
	}
}

func TestDefaultRedirectLimit(t *testing.T) {
	// Arrange.
	var bodies []*countedStream
	client := &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
		raw := stream("redirect", nil)
		bodies = append(bodies, raw)
		if len(bodies) > 10 {
			return nil, errors.New("too many calls")
		}
		return &http.Response{
			StatusCode: http.StatusFound,
			Body:       raw,
			Request:    req,
			Header:     http.Header{"Location": {"/next"}},
		}, nil
	})}
	// Act.
	resp, err := h.NewRoundTripper(h.NewRouteHandler(client)).RoundTrip(requestFor(t, http.MethodGet, nil))
	// Assert.
	if resp != nil {
		_ = resp.Body.Close()
	}
	if resp != nil || err == nil || !strings.Contains(err.Error(), "stopped after 10 redirects") || len(bodies) != 10 {
		t.Fatalf("response=%t err=%v requests=%d", resp != nil, err, len(bodies))
	}
	for i, body := range bodies {
		if body.closes.Load() != 1 {
			t.Errorf("request %d closed %d times", i, body.closes.Load())
		}
	}
}

func TestRedirectGetBodyFailure(t *testing.T) {
	for _, joined := range []bool{false, true} {
		// Arrange
		raw := stream("redirect", nil)
		response := &http.Response{
			StatusCode: http.StatusTemporaryRedirect,
			Body:       raw,
			Header:     http.Header{"Location": {"/next"}},
		}
		st := &h.StatusError{Response: response, Code: http.StatusTemporaryRedirect}
		requests := 0
		c := &http.Client{Transport: transportFunc(func(q *http.Request) (*http.Response, error) {
			requests++
			_ = q.Body.Close()
			response.Request = q
			return response, nil
		})}
		req := requestFor(t, http.MethodGet, stream("x", nil))
		calls := 0
		req.GetBody = func() (io.ReadCloser, error) {
			calls++
			if calls == 1 {
				return stream("x", nil), nil
			}
			if joined {
				return nil, errors.Join(st, errors.New("get body"))
			}
			return nil, st
		}
		// Act
		resp, err := h.NewRoundTripper(h.NewRouteHandler(c)).RoundTrip(req)
		before := raw.closes.Load()
		if resp != nil {
			_ = resp.Body.Close()
		}
		// Assert
		if resp != nil || !errors.Is(err, st) || raw.closes.Load() != 1 {
			t.Errorf(
				"joined=%t attempts=%d factory=%d delivered=%t err=%v closed before=%d after=%d",
				joined,
				requests,
				calls,
				resp != nil,
				err,
				before,
				raw.closes.Load(),
			)
		}
	}
}

func TestInvalidRedirectLocation(t *testing.T) {
	// Arrange
	raw := stream("redirect", nil)
	response := &http.Response{StatusCode: http.StatusFound, Body: raw, Header: http.Header{"Location": {"http://%"}}}
	c := &http.Client{Transport: transportFunc(func(q *http.Request) (*http.Response, error) {
		response.Request = q
		return response, nil
	})}
	outer := h.NewRoundTripper(func(ca r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		result, err := h.NewRouteHandler(c)(ca)
		if err == nil {
			t.Fatal("parse succeeded")
		}
		return result, errors.Join(err, &h.StatusError{Response: response, Code: http.StatusFound})
	})
	// Act
	resp, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
	if resp != nil {
		_ = resp.Body.Close()
	}
	// Assert
	if resp != nil || err == nil || raw.closes.Load() != 1 {
		t.Errorf("delivered=%t err=%v closes=%d", resp != nil, err, raw.closes.Load())
	}
}

type waitingTransport struct {
	cancelled chan *http.Request
}

func (w *waitingTransport) CancelRequest(req *http.Request) {
	w.cancelled <- req
}

func (w *waitingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	select {
	case cancelled := <-w.cancelled:
		if cancelled != req {
			return nil, errors.New("cancelled a different request")
		}
		return nil, context.DeadlineExceeded
	case <-time.After(2 * time.Second):
		return nil, errors.New("missing cancellation")
	}
}

func TestClientTimeoutForwardsCancelRequest(t *testing.T) {
	// Arrange.
	transport := &waitingTransport{cancelled: make(chan *http.Request, 1)}
	client := &http.Client{Timeout: 20 * time.Millisecond, Transport: transport}
	rt := h.NewRoundTripper(h.NewRouteHandler(client))
	// Act.
	resp, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
	// Assert.
	if resp != nil {
		_ = resp.Body.Close()
	}
	if resp != nil || !errors.Is(err, context.DeadlineExceeded) ||
		strings.Contains(err.Error(), "missing cancellation") {
		t.Fatalf("response=%t err=%v", resp != nil, err)
	}
}

func TestTimedGetBodyAlias(t *testing.T) {
	for _, joined := range []bool{false, true} {
		// Arrange
		raw := stream("redirect", nil)
		resp := &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: http.Header{"Location": {"/next"}}}
		resp.Body = &extraBody{Reader: raw, closeOnce: func() error { resp.Body = nil; return raw.Close() }}
		var status *h.StatusError
		calls := 0
		client := &http.Client{
			Timeout: time.Second,
			Transport: transportFunc(
				func(q *http.Request) (*http.Response, error) { _ = q.Body.Close(); resp.Request = q; return resp, nil },
			),
		}
		req := requestFor(t, http.MethodPost, stream("x", nil))
		req.GetBody = func() (io.ReadCloser, error) {
			calls++
			if calls == 1 {
				return stream("x", nil), nil
			}
			alias := *resp
			status = &h.StatusError{Response: &alias, Code: http.StatusTemporaryRedirect}
			if joined {
				return nil, errors.Join(status, errors.New("factory"))
			}
			return nil, status
		}
		// Act
		out, err := h.NewRoundTripper(h.NewRouteHandler(client)).RoundTrip(req)
		before := raw.closes.Load()
		if out != nil {
			_ = out.Body.Close()
		}
		// Assert
		if out != nil || !errors.Is(err, status) || raw.closes.Load() != 1 {
			t.Errorf(
				"joined=%t calls=%d delivered=%t err=%v before=%d after=%d",
				joined,
				calls,
				out != nil,
				err,
				before,
				raw.closes.Load(),
			)
		}
	}
}

func TestTimedCloseAlias(t *testing.T) {
	for _, loc := range []string{"http://%", "/next"} {
		// Arrange
		raw := stream("redirect", nil)
		resp := &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {loc}}}
		var status *h.StatusError
		resp.Body = &extraBody{Reader: raw, closeOnce: func() error {
			if status == nil {
				alias := *resp
				status = &h.StatusError{Response: &alias, Code: http.StatusFound}
			}
			resp.Body = nil
			return raw.Close()
		}}
		client := &http.Client{
			Timeout: time.Second,
			Transport: transportFunc(func(q *http.Request) (*http.Response, error) {
				if q.Response != nil {
					return nil, status
				}
				resp.Request = q
				return resp, nil
			}),
		}
		outer := h.NewRoundTripper(func(ca r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			res, err := h.NewRouteHandler(client)(ca)
			if err == nil || status == nil {
				t.Fatalf("expected an error and close")
			}
			return res, errors.Join(status, err)
		})
		// Act
		out, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
		if out != nil {
			_ = out.Body.Close()
		}
		// Assert
		if out != nil || !errors.Is(err, status) || raw.closes.Load() != 1 {
			t.Errorf("loc=%s delivered=%t err=%v closes=%d", loc, out != nil, err, raw.closes.Load())
		}
	}
}

func TestNilRedirect(t *testing.T) {
	for _, timeout := range []time.Duration{0, time.Second} {
		checkNilRedirect(t, timeout, false)
		checkNilRedirect(t, timeout, true)
	}
}

func checkNilRedirect(t *testing.T, timeout time.Duration, keep bool) {
	t.Helper()
	// Arrange.
	var saved *h.StatusError
	c := &http.Client{Timeout: timeout,
		Transport: transportFunc(func(q *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Request:    q,
				Header:     http.Header{"Location": {"/next"}},
			}, nil
		}),
		CheckRedirect: func(q *http.Request, _ []*http.Request) error {
			cp := *q.Response
			saved = &h.StatusError{Response: &cp, Code: http.StatusFound}
			if keep {
				return http.ErrUseLastResponse
			}
			return saved
		}}
	child := h.NewRoundTripper(h.NewRouteHandler(c))
	rt := h.NewRoundTripper(func(call r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		got, err := child.RoundTrip(call.Request.WithContext(call.Context))
		if (got != nil) != keep || (err != nil) == keep || (!keep && !errors.Is(err, saved)) {
			t.Fatalf("keep=%t got=%t err=%v", keep, got != nil, err)
		}
		if got != nil {
			if closeErr := got.Body.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
		}
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), saved
	})
	// Act.
	out, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
	// Assert.
	if out != nil {
		_ = out.Body.Close()
	}
	if out != nil || !errors.Is(err, saved) {
		t.Errorf("delivered=%v err=%v", out != nil, err)
	}
}

func TestLastResponseAlias(t *testing.T) {
	for _, timeout := range []time.Duration{0, time.Second} {
		for _, mode := range []string{"join", "late", "read", "stale"} {
			checkLastResponseAlias(t, timeout, mode)
		}
	}
}

func checkLastResponseAlias(t *testing.T, timeout time.Duration, mode string) {
	t.Helper()
	// Arrange.
	raw := stream("body", nil)
	var alias *h.StatusError
	cli := &http.Client{
		Timeout: timeout,
		Transport: transportFunc(func(q *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Body:       raw,
				Header:     http.Header{"Location": {"/next"}},
				Request:    q,
			}, nil
		}),
		CheckRedirect: func(q *http.Request, _ []*http.Request) error {
			a := *q.Response
			alias = &h.StatusError{Response: &a, Code: http.StatusFound}
			return http.ErrUseLastResponse
		},
	}
	hooks := 0
	rt := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		if mode == "stale" {
			child := h.NewRoundTripper(h.NewRouteHandler(cli))
			nested, err := child.RoundTrip(c.Request.WithContext(c.Context))
			if err != nil {
				t.Fatal(err)
			}
			if err = nested.Body.Close(); err != nil {
				t.Fatal(err)
			}
			return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), alias
		}
		res, err := h.NewRouteHandler(cli)(c)
		res.Lifetime.OnClose(func() { hooks++ })
		if mode == "join" {
			return res, errors.Join(err, alias)
		}
		if mode == "late" {
			raw.err = alias
		}
		return res, err
	})
	// Act.
	out, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
	if out != nil {
		err = readLastResponse(t, out)
	}
	// Assert.
	if (out != nil) != (mode == "read" || mode == "late") || raw.closes.Load() != 1 ||
		(mode != "stale" && hooks != 1) ||
		(mode != "read" && !errors.Is(err, alias)) ||
		(mode == "read" && err != nil) {
		t.Errorf("timeout=%v mode=%s closes=%d hooks=%d err=%v", timeout, mode, raw.closes.Load(), hooks, err)
	}
}

func readLastResponse(t *testing.T, response *http.Response) error {
	t.Helper()
	data, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if string(data) != "body" || readErr != nil {
		t.Fatal(readErr, string(data))
	}
	return closeErr
}

func TestDirectChildClose(t *testing.T) {
	for _, tm := range []time.Duration{0, time.Second} {
		for _, mode := range []string{"response", "raw", "upload", "wrapped"} {
			checkDirectChildClose(t, tm, mode)
		}
	}
}

func checkDirectChildClose(t *testing.T, tm time.Duration, mode string) {
	t.Helper()
	// Arrange.
	raw := stream("closed", nil)
	client := &http.Client{Timeout: tm, Transport: transportFunc(func(q *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: raw, Request: q}, nil
	})}
	var st *h.StatusError
	outer := h.NewRoundTripper(
		func(call r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			req := requestFor(t, http.MethodGet, nil).WithContext(call.Context)
			res, err := r.InvokeRouteHandler(call.Context, req, h.NewRouteHandler(client))
			if !errors.As(err, &st) {
				t.Fatal(err)
			}
			if e := res.Lifetime.Close(); e != nil || raw.closes.Load() != 1 {
				t.Fatal("setup", e)
			}
			if mode == "raw" {
				st = &h.StatusError{
					Code:     http.StatusServiceUnavailable,
					Response: &http.Response{StatusCode: http.StatusServiceUnavailable, Body: raw},
				}
			}
			if mode == "upload" {
				return r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent}), nil
			}
			if mode == "wrapped" {
				st = &h.StatusError{
					Code:     http.StatusServiceUnavailable,
					Response: &http.Response{StatusCode: http.StatusServiceUnavailable, Body: st.Response.Body},
				}
			}
			return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), st
		},
	)
	q := requestFor(t, http.MethodGet, nil)
	if mode == "upload" {
		q = requestFor(t, http.MethodPost, raw)
	}
	// Act.
	got, err := outer.RoundTrip(q)
	if got != nil {
		_ = got.Body.Close()
	}
	// Assert.
	if mode != "upload" && (got != nil || !errors.Is(err, st)) || raw.closes.Load() != 1 {
		t.Errorf(
			"mode=%s timeout=%v delivered=%v error=%v raw closes=%d",
			mode,
			tm,
			got != nil,
			err,
			raw.closes.Load(),
		)
	}
}

func TestTwinOwners(t *testing.T) {
	for _, left := range []string{"explicit", "plain", "client", "timed", "bare", "raw"} {
		for _, right := range []string{"explicit", "plain", "client", "timed", "bare", "raw"} {
			if left == "explicit" && right == "explicit" {
				continue
			}
			checkTwinOwners(t, left, right)
		}
	}
}

func checkTwinOwners(t *testing.T, left, right string) {
	t.Helper()
	// Arrange.
	shared := stream("x", nil)
	hooks := 0
	expected := 0
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		spawn := func(mode string) *h.StatusError {
			return twinStatus(t, c, shared, mode, &hooks, &expected)
		}
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), errors.Join(spawn(left), spawn(right))
	})
	// Act.
	got, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
	// Assert.
	if got != nil {
		_ = got.Body.Close()
	}
	if got != nil || err == nil || hooks != expected || shared.closes.Load() != 1 {
		t.Errorf("%s/%s hooks=%d/%d closes=%d", left, right, hooks, expected, shared.closes.Load())
	}
}

func twinStatus(
	t *testing.T,
	c r.RouteCall[*http.Request],
	shared *countedStream,
	mode string,
	hooks, expected *int,
) *h.StatusError {
	t.Helper()
	resp := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: shared}
	if mode == "raw" {
		return siblingStatus(resp)
	}
	rv := r.BasicHandled(resp)
	if mode == "explicit" {
		rv.Lifetime = r.NewLifetime(shared.Close)
	}
	handler := constantHandler(rv, nil)
	if mode == "client" || mode == "timed" || mode == "bare" {
		cli := &http.Client{
			Transport: transportFunc(
				func(q *http.Request) (*http.Response, error) { resp.Request = q; return resp, nil },
			),
		}
		if mode == "timed" {
			cli.Timeout = time.Second
		}
		handler = h.NewRouteHandler(cli)
	}
	result, e := handler(c)
	if result.Lifetime != nil {
		(*expected)++
		result.Lifetime.OnClose(func() { (*hooks)++ })
	}
	if mode == "bare" {
		var status *h.StatusError
		if !errors.As(e, &status) {
			t.Fatal(e)
		}
		return status
	}
	got, err := h.NewRoundTripper(constantHandler(result, e)).RoundTrip(c.Request)
	if err != nil {
		t.Fatal(err)
	}
	return siblingStatus(got)
}

func TestNestedClientOwners(t *testing.T) {
	for _, mode := range []string{"explicit", "plain", "client", "bare", "raw"} {
		for _, tm := range []time.Duration{0, time.Second} {
			for _, rev := range []bool{false, true} {
				checkNestedClientOwners(t, mode, tm, rev)
			}
		}
	}
}

func checkNestedClientOwners(t *testing.T, mode string, tm time.Duration, rev bool) {
	t.Helper()
	// Arrange.
	shared := stream("reader", nil)
	hooks, expected := 0, 0
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		other := twinStatus(t, c, shared, mode, &hooks, &expected)
		first := twinStatus(t, c, shared, "bare", &hooks, &expected)
		cli := &http.Client{Timeout: tm, Transport: transportFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: first.Response.Body}, nil
		})}
		got, e := h.NewRouteHandler(cli)(c)
		expected++
		got.Lifetime.OnClose(func() { hooks++ })
		if rev {
			e = errors.Join(e, other)
		} else {
			e = errors.Join(other, e)
		}
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), e
	})
	// Act.
	res, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
	// Assert.
	if res != nil {
		_ = res.Body.Close()
	}
	if res != nil || err == nil || hooks != expected || shared.closes.Load() != 1 {
		t.Errorf("mode=%s tm=%v reverse=%v hooks=%d/%d closes=%d", mode, tm, rev, hooks, expected, shared.closes.Load())
	}
}

func TestExplicitUploadOwner(t *testing.T) {
	for _, mode := range []string{"first", "last", "direct", "rejected", "raw"} {
		checkExplicitUploadOwner(t, mode)
	}
}

func checkExplicitUploadOwner(t *testing.T, mode string) {
	t.Helper()
	// Arrange
	shared, other := stream("shared", nil), stream("other", nil)
	req := requestFor(t, http.MethodGet, nil)
	if mode != "first" && mode != "last" {
		req = requestFor(t, http.MethodPost, nestedUploadResponse(t, shared, nil).Body)
	}
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		if mode == "raw" {
			return r.BasicHandled(&http.Response{StatusCode: http.StatusOK, Body: shared}), nil
		}
		get := requestFor(t, http.MethodGet, nil).WithContext(c.Context)
		a := siblingStatus(siblingResponse(t, get, shared))
		if mode == "direct" {
			return r.BasicHandled(a.Response), nil
		}
		if mode == "rejected" {
			return r.BasicHandled(a.Response), errors.New("stop")
		}
		ex, err := h.NewRoundTripper(constantHandler(handled(&http.Response{Body: shared, StatusCode: http.StatusServiceUnavailable}, r.NewLifetime(shared.Close)), nil)).
			RoundTrip(c.Request)
		if err != nil {
			t.Fatal(err)
		}
		upload := requestFor(t, http.MethodPost, ex.Body).WithContext(c.Context)
		b := siblingStatus(siblingResponse(t, upload, other))
		if mode == "last" {
			a, b = b, a
		}
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), errors.Join(a, b)
	})
	// Act
	got, err := outer.RoundTrip(req)
	if got != nil {
		err = got.Body.Close()
	}
	// Assert
	if shared.closes.Load() != 1 {
		t.Errorf("mode=%s shared=%d other=%d err=%v", mode, shared.closes.Load(), other.closes.Load(), err)
	}
}

func TestClientUpload(t *testing.T) {
	for _, tm := range []time.Duration{0, time.Second} {
		for _, mode := range []string{"direct", "raw", "rejected", "first", "last", "control", "nested", "nested-rejected", "client"} {
			for _, depth := range []int{0, 1, 3} {
				checkClientUpload(t, tm, mode, depth)
			}
		}
	}
}

func forwardUpload(child http.RoundTripper) http.RoundTripper {
	return h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		resp, err := child.RoundTrip(c.Request)
		if err != nil {
			return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), err
		}
		return r.BasicHandled(resp), nil
	})
}

func checkClientUpload(t *testing.T, tm time.Duration, mode string, depth int) {
	t.Helper()
	// Arrange.
	shared, other := stream("x", nil), stream("y", nil)
	hooks := 0
	cli := &http.Client{Timeout: tm, Transport: transportFunc(func(q *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: shared, Request: q}, nil
	})}
	req := requestFor(t, http.MethodGet, nil)
	bare, err := r.InvokeRouteHandler(t.Context(), req, h.NewRouteHandler(cli))
	if err != nil {
		t.Fatal(err)
	}
	bare.Lifetime.OnClose(func() { hooks++ })
	post := requestFor(t, http.MethodPost, bare.Payload.Body)
	q := post
	if mode == "first" || mode == "last" {
		q = req
	}
	rt := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		return clientUploadResult(t, c, mode, shared, other, cli, req, post)
	})
	for range depth {
		rt = forwardUpload(rt)
	}
	// Act.
	got, err := rt.RoundTrip(q)
	if got != nil {
		err = got.Body.Close()
	}
	// Assert.
	if shared.closes.Load() != 1 || hooks != 1 || (mode == "control" && other.closes.Load() != 1) {
		t.Errorf(
			"depth=%d mode=%s tm=%s shared=%d other=%d hooks=%d err=%v", depth,
			mode,
			tm,
			shared.closes.Load(),
			other.closes.Load(),
			hooks,
			err,
		)
	}
}

func clientUploadResult(t *testing.T, c r.RouteCall[*http.Request], mode string, shared, other *countedStream,
	cli *http.Client, req, post *http.Request) (r.BasicRouteResult[*http.Response], error) {
	t.Helper()
	result := handled(&http.Response{StatusCode: http.StatusOK, Body: shared}, r.NewLifetime(shared.Close))
	switch mode {
	case "nested", "nested-rejected":
		nested := nestedUploadResponse(t, shared, nil)
		if mode == "nested-rejected" {
			return r.BasicHandled(nested), errors.New("stop")
		}
		return r.BasicHandled(nested), nil
	case "client":
		return r.InvokeRouteHandler(c.Context, req, h.NewRouteHandler(cli))
	case "raw":
		return r.BasicHandled(&http.Response{StatusCode: http.StatusOK, Body: shared}), nil
	case "direct":
		return result, nil
	case "rejected":
		return result, errors.New("stop")
	case "control":
		return r.BasicHandled(&http.Response{StatusCode: http.StatusOK, Body: other}), nil
	}
	a := siblingStatus(nestedUploadResponse(t, shared, nil))
	b := siblingStatus(siblingResponse(t, post.WithContext(c.Context), other))
	if mode == "last" {
		a, b = b, a
	}
	return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), errors.Join(a, b)
}

func TestClientUploadEcho(t *testing.T) {
	for _, tm := range []time.Duration{0, time.Second} {
		for _, life := range []bool{false, true} {
			for _, mode := range []string{"success", "status", "reject"} {
				for _, depth := range []int{0, 1, 3} {
					checkClientUploadEcho(t, tm, life, mode, depth)
				}
			}
		}
	}
}

func checkClientUploadEcho(t *testing.T, tm time.Duration, life bool, mode string, depth int) {
	t.Helper()
	// Arrange.
	rawErr := errors.New("raw close")
	shared := stream("x", rawErr)
	hooks := 0
	cli := &http.Client{Timeout: tm, Transport: transportFunc(func(q *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: shared, Request: q}, nil
	})}
	req := requestFor(t, http.MethodGet, nil)
	bare, err := r.InvokeRouteHandler(t.Context(), req, h.NewRouteHandler(cli))
	if err != nil {
		t.Fatal(err)
	}
	bare.Lifetime.OnClose(func() { hooks++ })
	post := requestFor(t, http.MethodPost, bare.Payload.Body)
	rt := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		resp := &http.Response{StatusCode: http.StatusOK, Body: c.Request.Body}
		rv := r.BasicHandled(resp)
		if life {
			rv.Lifetime = r.NewLifetime(resp.Body.Close)
		}
		switch mode {
		case "reject":
			return rv, errors.New("stop")
		case "status":
			resp.StatusCode = http.StatusServiceUnavailable
			return rv, siblingStatus(resp)
		}
		return rv, nil
	})
	for range depth {
		rt = forwardUpload(rt)
	}
	// Act.
	got, err := rt.RoundTrip(post)
	if got != nil {
		err = got.Body.Close()
	}
	// Assert.
	if shared.closes.Load() != 1 || hooks != 1 || !errors.Is(err, rawErr) {
		t.Errorf(
			"depth=%d tm=%s life=%v mode=%s shared=%d hooks=%d err=%v",
			depth,
			tm,
			life,
			mode,
			shared.closes.Load(),
			hooks,
			err,
		)
	}
}

func TestJoinedClientLifetime(t *testing.T) {
	for _, tm := range []time.Duration{0, time.Second} {
		for _, mode := range []string{"control", "terminal", "reverse", "fallback", "upload", "delivered", "discard", "wrapped", "wrapped-discard", "wrapped-rejected"} {
			for _, shared := range []bool{false, true} {
				checkJoinedClientLifetime(t, tm, mode, shared)
			}
		}
	}
}

func checkJoinedClientLifetime(t *testing.T, tm time.Duration, mode string, shared bool) {
	t.Helper()
	// Arrange.
	first, second := stream("first", nil), stream("second", nil)
	if shared {
		second = first
	}
	hooks, calls := 0, 0
	client := &http.Client{Timeout: tm, Transport: transportFunc(func(q *http.Request) (*http.Response, error) {
		calls++
		raw := first
		if calls == 2 {
			raw = second
		}
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: raw, Request: q}, nil
	})}
	get := h.NewRouteHandler(client)
	handler := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		a, ae := get(c)
		b, be := get(c)
		a.Lifetime.OnClose(func() { hooks++ })
		b.Lifetime.OnClose(func() { hooks++ })
		if strings.HasPrefix(mode, "wrapped") {
			wrapped, err := h.NewRoundTripper(constantHandler(b, be)).RoundTrip(c.Request)
			if err != nil {
				t.Fatal(err)
			}
			b.Lifetime = r.NewLifetime(wrapped.Body.Close)
			be = siblingStatus(wrapped)
		}
		life := a.Lifetime
		a.Lifetime = r.NewLifetime(func() error {
			switch mode {
			case "control":
				return life.Close()
			case "reverse":
				return errors.Join(b.Lifetime.Close(), life.Close())
			default:
				return errors.Join(life.Close(), b.Lifetime.Close())
			}
		})
		if mode == "upload" || mode == "delivered" || mode == "discard" || strings.HasPrefix(mode, "wrapped") {
			return joinedUpload(t, c, a, ae, be, mode)
		}
		return a, errors.Join(ae, be)
	}
	if mode == "fallback" {
		next := constantHandler(r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent}), nil)
		handler = r.Fallback(handler, next)
	}
	// Act.
	got, err := h.NewRoundTripper(handler).RoundTrip(requestFor(t, http.MethodGet, nil))
	if got != nil {
		_ = got.Body.Close()
	}
	// Assert.
	wantSuccess := mode != "control" && mode != "terminal" && mode != "reverse" && mode != "upload" &&
		mode != "wrapped-rejected"
	if (got != nil) != wantSuccess || (err == nil) != wantSuccess || calls != 2 || hooks != 2 ||
		first.closes.Load() != 1 || second.closes.Load() != 1 {
		t.Errorf("mode=%s timeout=%v shared=%t calls=%d hooks=%d closes=%d,%d err=%v",
			mode, tm, shared, calls, hooks, first.closes.Load(), second.closes.Load(), err)
	}
}

func joinedUpload(t *testing.T, c r.RouteCall[*http.Request], a r.BasicRouteResult[*http.Response],
	ae, be error, mode string,
) (r.BasicRouteResult[*http.Response], error) {
	t.Helper()
	var status *h.StatusError
	if !errors.As(be, &status) {
		t.Fatal(be)
	}
	post := requestFor(t, http.MethodPost, status.Response.Body).WithContext(c.Context)
	inner := constantHandler(a, ae)
	switch mode {
	case "upload", "wrapped-rejected":
		inner = constantHandler(a, errors.Join(ae, be))
	case "discard", "wrapped-discard":
		next := constantHandler(r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent}), nil)
		inner = r.Fallback(inner, next)
	}
	resp, err := h.NewRoundTripper(inner).RoundTrip(post)
	if err != nil {
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), err
	}
	return r.BasicHandled(resp), nil
}

func TestClosedUploadIsNotAResponse(t *testing.T) {
	for _, mode := range []string{"status", "joined", "copy", "echo", "payload"} {
		// Arrange.
		upload := stream("request", nil)
		upload.err = siblingStatus(&http.Response{StatusCode: http.StatusServiceUnavailable, Body: upload})
		rt := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			err := c.Request.Body.Close()
			switch mode {
			case "joined":
				err = errors.Join(err, errors.New("failed"))
			case "copy":
				err = siblingStatus(&http.Response{StatusCode: http.StatusServiceUnavailable, Body: upload})
			case "echo":
				err = siblingStatus(&http.Response{StatusCode: http.StatusServiceUnavailable, Body: c.Request.Body})
			case "payload":
				return r.BasicHandled(&http.Response{StatusCode: http.StatusOK, Body: upload}), nil
			}
			return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), err
		})
		// Act.
		resp, err := rt.RoundTrip(requestFor(t, http.MethodPost, upload))
		if resp != nil {
			_ = resp.Body.Close()
		}
		// Assert.
		if resp != nil || !errors.Is(err, upload.err) || upload.closes.Load() != 1 {
			t.Errorf("mode=%s resp=%v err=%v closes=%d", mode, resp != nil, err, upload.closes.Load())
		}
	}
}

func TestNestedClientUploads(t *testing.T) {
	for _, timeout := range []time.Duration{0, time.Second} {
		for _, shared := range []bool{false, true} {
			for _, discard := range []bool{false, true} {
				checkNestedClientUploads(t, timeout, shared, discard)
			}
		}
	}
}

func checkNestedClientUploads(t *testing.T, timeout time.Duration, shared, discard bool) {
	t.Helper()
	// Arrange.
	bodies := []*countedStream{stream("a", nil), stream("b", nil), stream("c", nil)}
	if shared {
		bodies[2] = bodies[1]
	}
	calls, hooks := 0, 0
	get := h.NewRouteHandler(
		&http.Client{Timeout: timeout, Transport: transportFunc(func(q *http.Request) (*http.Response, error) {
			body := bodies[calls]
			calls++
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: body, Request: q}, nil
		})},
	)
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		client := h.NewRoundTripper(func(call r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			out, err := get(call)
			out.Lifetime.OnClose(func() { hooks++ })
			return out, err
		})
		var responses []*http.Response
		for range bodies {
			resp, err := client.RoundTrip(c.Request.WithContext(c.Context))
			if err != nil {
				t.Fatal(err)
			}
			responses = append(responses, resp)
		}
		post := requestFor(t, http.MethodPost, responses[2].Body).WithContext(c.Context)
		a := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
		a.Lifetime = r.NewLifetime(func() error {
			return errors.Join(responses[2].Body.Close(), responses[0].Body.Close(), responses[1].Body.Close())
		})
		inner := constantHandler(a, errors.Join(siblingStatus(responses[0]), siblingStatus(responses[1])))
		if discard {
			next := constantHandler(r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent}), nil)
			inner = r.Fallback(inner, next)
		}
		resp, err := h.NewRoundTripper(inner).RoundTrip(post)
		if err != nil {
			return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), err
		}
		return r.BasicHandled(resp), nil
	})
	// Act.
	resp, err := outer.RoundTrip(requestFor(t, http.MethodGet, nil))
	if resp != nil {
		_ = resp.Body.Close()
	}
	// Assert.
	if calls != 3 || hooks != 3 || (err == nil) != discard {
		t.Fatalf("calls=%d hooks=%d err=%v", calls, hooks, err)
	}
	for i, body := range bodies {
		if body.closes.Load() != 1 {
			t.Errorf(
				"timeout=%v shared=%t discard=%t body=%d closes=%d",
				timeout,
				shared,
				discard,
				i,
				body.closes.Load(),
			)
		}
	}
}

func TestClosedUploadThroughAdapter(t *testing.T) {
	for _, client := range []bool{false, true} {
		for _, before := range []bool{false, true} {
			for _, mode := range []string{"payload", "status", "joined"} {
				checkClosedUploadThroughAdapter(t, client, before, mode)
			}
		}
	}
}

func checkClosedUploadThroughAdapter(t *testing.T, client, before bool, mode string) {
	t.Helper()
	// Arrange.
	raw := stream("upload", errors.New("upload close"))
	other := stream("child", nil)
	hooks := 0
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		if before {
			_ = c.Request.Body.Close()
		}
		resp := &http.Response{StatusCode: http.StatusOK, Body: raw}
		out := r.BasicHandled(resp)
		if client {
			leaf := h.NewRouteHandler(
				&http.Client{
					Timeout: time.Second,
					Transport: transportFunc(func(*http.Request) (*http.Response, error) {
						return resp, nil
					}),
				},
			)
			out, _ = r.InvokeRouteHandler(c.Context, requestFor(t, http.MethodGet, nil), leaf)
			out.Lifetime.OnClose(func() { hooks++ })
		} else {
			post := requestFor(t, http.MethodPost, other).WithContext(c.Context)
			nested, err := h.NewRoundTripper(constantHandler(out, nil)).RoundTrip(post)
			if err != nil {
				return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), err
			}
			out = r.BasicHandled(nested)
		}
		if !before {
			_ = c.Request.Body.Close()
		}
		return wrappedResult(out, mode)
	})
	// Act.
	resp, err := outer.RoundTrip(requestFor(t, http.MethodPost, raw))
	if resp != nil {
		_ = resp.Body.Close()
	}
	// Assert.
	if resp != nil || !errors.Is(err, raw.err) || raw.closes.Load() != 1 ||
		(client && hooks != 1) || (!client && other.closes.Load() != 1) {
		t.Errorf("client=%t before=%t mode=%s hooks=%d raw=%d other=%d err=%v",
			client, before, mode, hooks, raw.closes.Load(), other.closes.Load(), err)
	}
}

func wrappedResult(out r.BasicRouteResult[*http.Response], mode string) (r.BasicRouteResult[*http.Response], error) {
	if mode == "payload" {
		return out, nil
	}
	result := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
	result.Lifetime = out.Lifetime
	var err error = siblingStatus(out.Payload)
	if mode == "joined" {
		err = errors.Join(err, errors.New("rejected"))
	}
	return result, err
}

func TestUploadEarlyNested(t *testing.T) {
	for _, mode := range []string{"reject", "discarded", "ok", "badclose", "status"} {
		t.Run(mode, func(t *testing.T) { checkUploadEarlyNested(t, mode) })
	}
}

func checkUploadEarlyNested(t *testing.T, mode string) {
	t.Helper()
	// Arrange
	extra := stream("independent", errors.New("extra close failed"))
	upload := stream(
		"request",
		siblingStatus(&http.Response{StatusCode: http.StatusServiceUnavailable, Body: extra}),
	)
	body := stream("reply", nil)
	rejected := errors.New("reject")
	rt := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		_ = c.Request.Body.Close()
		switch mode {
		case "reject":
			return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), rejected
		case "discarded":
			return r.BasicHandled(&http.Response{StatusCode: http.StatusOK, Body: upload}), nil
		case "badclose":
			body.err = errors.New("response close failed")
		case "status":
			return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), upload.err
		}
		return r.BasicHandled(&http.Response{StatusCode: http.StatusOK, Body: body}), nil
	})
	// Act
	resp, err := rt.RoundTrip(requestFor(t, http.MethodPost, upload))
	if resp != nil {
		err = resp.Body.Close()
	}
	// Assert
	if mode == "status" {
		if resp == nil || extra.closes.Load() != 1 || !errors.Is(err, extra.err) {
			t.Errorf("err=%v delivered=%t extra=%d", err, resp != nil, extra.closes.Load())
		}
		return
	}
	if upload.closes.Load() != 1 || extra.closes.Load() != 1 || !errors.Is(err, extra.err) ||
		!errors.Is(err, upload.err) ||
		(body.err != nil && !errors.Is(err, body.err)) {
		t.Errorf(
			"err=%v delivered=%t upload=%d response=%d extra=%d statusCause=%t extraCause=%t",
			err,
			resp != nil,
			upload.closes.Load(),
			body.closes.Load(),
			extra.closes.Load(),
			errors.Is(err, upload.err),
			errors.Is(err, extra.err),
		)
	}
}

func TestEarlyCloseBothCauses(t *testing.T) {
	for _, mode := range []string{"plain", "nested", "nestedok"} {
		t.Run(mode, func(t *testing.T) { checkEarlyCloseBothCauses(t, mode) })
	}
}

func checkEarlyCloseBothCauses(t *testing.T, mode string) {
	t.Helper()
	// Arrange
	upload := stream("request", errors.New("upload failure"))
	body := stream("reply", errors.New("reply failure"))
	if mode == "nestedok" {
		body.err = nil
	}
	rt := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		_ = c.Request.Body.Close()
		resp := &http.Response{StatusCode: http.StatusOK, Body: body}
		if mode != "plain" {
			req := requestFor(t, http.MethodGet, nil).WithContext(c.Context)
			resp = siblingResponse(t, req, body)
		}
		return handled(resp, r.NewLifetime(resp.Body.Close)), nil
	})
	// Act
	resp, err := rt.RoundTrip(requestFor(t, http.MethodPost, upload))
	if err != nil || resp == nil {
		t.Fatal(err)
	}
	done := make(chan error, 8)
	for range cap(done) {
		go func() { done <- resp.Body.Close() }()
	}
	bad := 0
	for range cap(done) {
		err = <-done
		if !errors.Is(err, upload.err) || (body.err != nil && !errors.Is(err, body.err)) {
			bad++
		}
	}
	// Assert
	if bad != 0 || upload.closes.Load() != 1 || body.closes.Load() != 1 {
		t.Errorf("bad=%d/8 err=%v upload=%d response=%d", bad, err, upload.closes.Load(), body.closes.Load())
	}
}

func TestEarlyClosePermit(t *testing.T) {
	for _, owned := range []bool{false, true} {
		checkEarlyClosePermit(t, owned)
	}
}

func checkEarlyClosePermit(t *testing.T, owned bool) {
	t.Helper()
	// Arrange
	raw := stream("extra", errors.New("extra close"))
	local := stream("local", errors.New("local close"))
	rt := h.NewRoundTripper(
		r.Bulkhead[*http.Request, r.BasicKind, r.BasicReason, *http.Response](
			1,
		)(
			func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				return handled(
					&http.Response{StatusCode: http.StatusServiceUnavailable, Body: raw},
					r.NewLifetime(raw.Close),
				), nil
			},
		),
	)
	extra, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = extra.Body.Close() })
	upload := stream("request", siblingStatus(extra))
	reject := errors.New("reject")
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		_ = c.Request.Body.Close()
		out := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
		if owned {
			out.Lifetime = r.NewLifetime(local.Close)
		}
		return out, reject
	})
	// Act
	resp, err := outer.RoundTrip(requestFor(t, http.MethodPost, upload))
	if resp != nil {
		_ = resp.Body.Close()
	}
	closes := raw.closes.Load()
	next, nextErr := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
	if next != nil {
		_ = next.Body.Close()
	}
	// Assert
	if owned && (local.closes.Load() != 1 || !errors.Is(err, local.err)) {
		t.Errorf("owner closes=%d err=%v", local.closes.Load(), err)
	}
	if !errors.Is(err, raw.err) || !errors.Is(err, reject) || !errors.Is(err, upload.err) || nextErr != nil ||
		closes != 1 {
		t.Errorf("err=%v extra.closes=%d next=%v busy=%t", err, closes, nextErr, errors.Is(nextErr, r.ErrBulkheadFull))
	}
}

func TestEarlyCloseSnapshotsBody(t *testing.T) {
	for _, reject := range []bool{false, true} {
		for _, clearBody := range []bool{false, true} {
			checkEarlyCloseSnapshotsBody(t, reject, clearBody, false)
			if clearBody {
				checkEarlyCloseSnapshotsBody(t, reject, clearBody, true)
			}
		}
	}
}

func checkEarlyCloseSnapshotsBody(t *testing.T, reject, clearBody, replaceBody bool) {
	t.Helper()
	// Arrange.
	raw := stream("extra", errors.New("extra close"))
	rt := h.NewRoundTripper(
		r.Bulkhead[*http.Request, r.BasicKind, r.BasicReason, *http.Response](
			1,
		)(
			func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				return handled(
					&http.Response{StatusCode: http.StatusServiceUnavailable, Body: raw},
					r.NewLifetime(raw.Close),
				), nil
			},
		),
	)
	extra, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}
	original := extra.Body
	fresh := stream("replacement", errors.New("replacement close"))
	upload := stream("request", siblingStatus(extra))
	main := stream("main", errors.New("main close"))
	outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		_ = c.Request.Body.Close()
		owner := r.NewLifetime(func() error {
			if replaceBody {
				extra.Body = fresh
				return errors.Join(main.Close(), siblingStatus(extra))
			}
			if clearBody {
				extra.Body = nil
			}
			return main.Close()
		})
		var rejectErr error
		if reject {
			rejectErr = errors.New("reject")
		}
		return handled(&http.Response{StatusCode: http.StatusOK, Body: main}, owner), rejectErr
	})
	// Act.
	resp, err := outer.RoundTrip(requestFor(t, http.MethodPost, upload))
	if resp != nil {
		err = resp.Body.Close()
	}
	closes := raw.closes.Load()
	next, nextErr := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
	// Assert.
	if replaceBody && (fresh.closes.Load() != 1 || !errors.Is(err, fresh.err)) {
		t.Errorf("replacement closes=%d err=%v", fresh.closes.Load(), err)
	}
	if !errors.Is(err, raw.err) || !errors.Is(err, main.err) || !errors.Is(err, upload.err) || nextErr != nil ||
		closes != 1 {
		t.Errorf("reject=%t clear=%t err=%v extra.closes=%d next=%v", reject, clearBody, err, closes, nextErr)
	}
	if next != nil {
		_ = next.Body.Close()
	}
	_ = original.Close()
}

func TestEarlyCloseAcrossDiscard(t *testing.T) {
	for _, mode := range []string{"fallback", "predicate", "next", "retry"} {
		t.Run(mode+"/discard", func(t *testing.T) { checkEarlyCloseAcrossDiscard(t, mode, "other", "discard") })
		for _, final := range []string{"other", "payload", "status", "join"} {
			for _, replacement := range []string{"nil", "empty", "nop", "new", "same", "tmp"} {
				t.Run(
					mode+"/"+final+"/"+replacement,
					func(t *testing.T) { checkEarlyCloseAcrossDiscard(t, mode, final, replacement) },
				)
			}
		}
	}
}
func checkEarlyCloseAcrossDiscard(t *testing.T, mode, final, replacement string) {
	t.Helper()
	// Arrange
	extra := stream("extra", errors.New("extra"))
	rt := h.NewRoundTripper(
		r.Bulkhead[*http.Request, r.BasicKind, r.BasicReason, *http.Response](
			1,
		)(
			func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				return handled(
					&http.Response{StatusCode: http.StatusServiceUnavailable, Body: extra},
					r.NewLifetime(extra.Close),
				), nil
			},
		),
	)
	res, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}
	orig := res.Body
	t.Cleanup(func() { _ = orig.Close() })
	upload := stream("request", siblingStatus(res))
	tmp := stream("partial", nil)
	fresh := stream("fresh", nil)
	markers := map[string]io.ReadCloser{
		"empty": http.NoBody,
		"nop":   io.NopCloser(strings.NewReader("")),
		"new":   fresh,
		"same":  orig,
	}
	markers["tmp"] = tmp
	n := 0
	route := discardUploadRoute(mode, func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		n++
		if n > 1 {
			switch final {
			case "payload":
				return r.BasicHandled(res), nil
			case "status":
				return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), upload.err
			case "join":
				return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), errors.Join(
					errors.New("reject"),
					upload.err,
				)
			}
			return r.BasicHandled(&http.Response{StatusCode: http.StatusOK, Body: http.NoBody}), nil
		}
		_ = c.Request.Body.Close()
		out := r.BasicNext[*http.Response]("next")
		out.HasPayload = true
		out.Payload = &http.Response{Body: tmp, StatusCode: http.StatusServiceUnavailable}
		if replacement == "discard" {
			res.Body = tmp
			out.Payload = res
		}
		out.Lifetime = r.NewLifetime(func() error { res.Body = markers[replacement]; return tmp.Close() })
		if mode == "next" {
			return out, nil
		}
		out.Action = r.ActionAbort
		return out, &h.StatusError{Code: http.StatusServiceUnavailable, Response: out.Payload, Request: c.Request}
	})
	req := requestFor(t, http.MethodPut, upload)
	req.GetBody = func() (io.ReadCloser, error) { return stream("copy", nil), nil }
	// Act
	got, err := h.NewRoundTripper(route).RoundTrip(req)
	if got != nil {
		err = got.Body.Close()
	}
	closed := extra.closes.Load()
	next, nextErr := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
	if next != nil {
		_ = next.Body.Close()
	}
	// Assert
	if replacement == "new" && final != "other" && fresh.closes.Load() != 1 {
		t.Errorf("replacement closes=%d", fresh.closes.Load())
	}
	if n != 2 || closed != 1 || nextErr != nil || !errors.Is(err, upload.err) || !errors.Is(err, extra.err) {
		t.Errorf("n=%d closed=%d next=%v err=%v", n, closed, nextErr, err)
	}
}

func TestRepeatedUploadResponse(t *testing.T) {
	for _, mode := range []string{"deliver", "join", "duplicate", "cascade"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange.
			n := 0
			resp := &http.Response{StatusCode: http.StatusServiceUnavailable}
			status := &h.StatusError{Response: resp, Code: http.StatusServiceUnavailable}
			body := repeatedBody{Reader: strings.NewReader("a"), n: &n, sentinel: math.NaN()}
			if mode == "cascade" {
				body.status = status
			}
			resp.Body = body
			upload := stream("request", status)
			if mode == "duplicate" {
				upload.err = errors.Join(status, status)
			}
			reject := errors.New("reject")
			handler := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				err := c.Request.Body.Close()
				result := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
				switch mode {
				case "deliver":
					return result, err
				case "join":
					return result, errors.Join(reject, err)
				default:
					return result, reject
				}
			}
			// Act.
			got, err := h.NewRoundTripper(handler).RoundTrip(requestFor(t, http.MethodPut, upload))
			if got != nil {
				err = got.Body.Close()
			}
			// Assert.
			if n != 1 || !errors.Is(err, status) {
				t.Errorf("closes=%d err=%v", n, err)
			}
		})
	}
}
func TestReportedUploadReplacement(t *testing.T) {
	for _, mode := range []string{"success", "status", "reject", "extra"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange
			a, b := stream("a", errors.New("a close")), stream("b", errors.New("b close"))
			res := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: a}
			st := &h.StatusError{Response: res, Code: http.StatusServiceUnavailable}
			upload := stream("u", st)
			main := stream("m", errors.New("main close"))
			rt := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				_ = c.Request.Body.Close()
				owner := r.NewLifetime(func() error {
					first := res.Body.Close()
					res.Body = b
					return errors.Join(first, st)
				})
				switch mode {
				case "success":
					return handled(res, owner), nil
				case "status":
					return handled(res, owner), st
				case "reject":
					return handled(res, owner), errors.New("reject")
				default:
					return handled(&http.Response{StatusCode: http.StatusOK, Body: main}, r.NewLifetime(func() error {
						res.Body = b
						return errors.Join(main.Close(), st)
					})), errors.Join(errors.New("reject"), st)
				}
			})
			// Act
			got, err := rt.RoundTrip(requestFor(t, http.MethodPut, upload))
			if got != nil {
				err = got.Body.Close()
			}
			// Assert
			if a.closes.Load() != 1 || b.closes.Load() != 1 || !errors.Is(err, b.err) || !errors.Is(err, a.err) {
				t.Errorf("a=%d b=%d b.err=%v err=%v", a.closes.Load(), b.closes.Load(), errors.Is(err, b.err), err)
			}
		})
	}
}

func TestReportedReplacementControl(t *testing.T) {
	for _, repeat := range []bool{false, true} {
		mode := "control"
		if repeat {
			mode = "repeat"
		}
		t.Run(mode, func(t *testing.T) {
			// Arrange
			b := stream("replacement", errors.New("replacement close"))
			rt := h.NewRoundTripper(r.Bulkhead[*http.Request, r.BasicKind, r.BasicReason, *http.Response](1)(
				func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
					return handled(
						&http.Response{StatusCode: http.StatusServiceUnavailable, Body: b},
						r.NewLifetime(b.Close),
					), nil
				}))
			replacement, err := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = replacement.Body.Close() })
			a := stream("a", errors.New("a close"))
			res := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: a}
			st := &h.StatusError{Response: res, Code: http.StatusServiceUnavailable}
			upload := stream("request", st)
			main := stream("main", errors.New("main close"))
			outer := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				_ = c.Request.Body.Close()
				owner := r.NewLifetime(func() error {
					res.Body = replacement.Body
					return errors.Join(main.Close(), st)
				})
				reject := errors.New("reject")
				if repeat {
					reject = errors.Join(reject, st)
				}
				return handled(&http.Response{StatusCode: http.StatusOK, Body: main}, owner), reject
			})
			// Act
			got, err := outer.RoundTrip(requestFor(t, http.MethodPost, upload))
			if got != nil {
				_ = got.Body.Close()
			}
			count := b.closes.Load()
			next, busy := rt.RoundTrip(requestFor(t, http.MethodGet, nil))
			if next != nil {
				_ = next.Body.Close()
			}
			// Assert
			if count != 1 || !errors.Is(err, b.err) || busy != nil || a.closes.Load() != 1 {
				t.Errorf(
					"a=%d b=%d b.err=%v full=%v",
					a.closes.Load(),
					count,
					errors.Is(err, b.err),
					errors.Is(busy, r.ErrBulkheadFull),
				)
			}
		})
	}
}
func TestReportedReplacementSlot(t *testing.T) {
	for _, mode := range []string{"early-join", "plain-join", "direct", "sole", "rejection", "pending", "extra", "discard", "abort"} {
		t.Run(mode, func(t *testing.T) {
			checkReportedReplacementSlot(t, mode)
		})
	}
}
func openReplacement(t *testing.T) (http.RoundTripper, *http.Response, *countedStream) {
	t.Helper()
	fresh := stream("replacement", errors.New("replacement close"))
	inner := h.NewRoundTripper(
		r.Bulkhead[*http.Request, r.BasicKind, r.BasicReason, *http.Response](
			1,
		)(
			func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				return handled(
					&http.Response{StatusCode: http.StatusServiceUnavailable, Body: fresh},
					r.NewLifetime(fresh.Close),
				), nil
			},
		),
	)
	replacement, err := inner.RoundTrip(requestFor(t, http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}
	return inner, replacement, fresh
}

func checkReportedReplacementSlot(t *testing.T, mode string) {
	t.Helper()
	// Arrange.
	inner, replacement, fresh := openReplacement(t)
	defer func() { _ = replacement.Body.Close() }()
	raw := stream("extra", errors.New("extra close"))
	main := stream("main", errors.New("main close"))
	extra := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: raw}
	status := siblingStatus(extra)
	upload := stream("upload", nil)
	if mode == "early-join" {
		upload.err = status
	}
	base := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		if mode == "early-join" {
			_ = c.Request.Body.Close()
		}
		switch mode {
		case "pending", "extra", "discard", "abort":
			extra.Body = &extraBody{Reader: raw, closeOnce: sync.OnceValue(func() error {
				extra.Body = replacement.Body
				return errors.Join(raw.Close(), status)
			})}
			switch mode {
			case "pending":
				return r.BasicHandled(extra), errors.New("reject")
			case "extra":
				return handled(
						&http.Response{StatusCode: http.StatusOK, Body: main},
						r.NewLifetime(main.Close),
					), errors.Join(
						errors.New("reject"),
						status,
					)
			case "abort":
				return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), errors.Join(
					errors.New("reject"),
					status,
				)
			default:
				return handled(extra, r.NewLifetime(extra.Body.Close)), status
			}
		}
		life := r.NewLifetime(func() error {
			extra.Body = replacement.Body
			if mode == "plain-join" || mode == "early-join" {
				return errors.Join(main.Close(), siblingStatus(extra))
			}
			return errors.Join(raw.Close(), siblingStatus(extra))
		})
		switch mode {
		case "direct":
			return handled(extra, life), nil
		case "sole":
			return handled(extra, life), status
		case "rejection":
			return handled(extra, life), errors.New("reject")
		}
		return handled(
				&http.Response{StatusCode: http.StatusOK, Body: main},
				life,
			), errors.Join(
				errors.New("reject"),
				status,
			)
	}
	if mode == "discard" {
		base = r.Fallback(base, base)
	}
	outer := h.NewRoundTripper(base)
	// Act.
	got, err := outer.RoundTrip(requestFor(t, http.MethodPost, upload))
	if got != nil {
		err = got.Body.Close()
	}
	closed := fresh.closes.Load()
	again, nextErr := inner.RoundTrip(requestFor(t, http.MethodGet, nil))
	if again != nil {
		_ = again.Body.Close()
	}
	// Assert.
	if !errors.Is(err, raw.err) || closed != 1 || nextErr != nil || !errors.Is(err, fresh.err) ||
		raw.closes.Load() != 1 {
		t.Errorf(
			"replacement closes=%d original closes=%d lostCause=%t next=%v",
			closed,
			raw.closes.Load(),
			!errors.Is(err, fresh.err),
			nextErr,
		)
	}
}

func TestPendingStreamSurvivesReassignment(t *testing.T) {
	for _, mode := range []string{"other", "same", "upload", "empty"} {
		t.Run(mode, func(t *testing.T) {
			checkPendingStream(t, mode)
		})
	}
}

func checkPendingStream(t *testing.T, mode string) {
	t.Helper()
	// Arrange
	inner, extra, fresh := openReplacement(t)
	captured := extra.Body
	defer func() { _ = captured.Close() }()
	old := stream("old", nil)
	main := stream("main", errors.New("main close"))
	prior := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: old}
	if mode == "same" {
		prior = extra
		prior.Body = old
	}
	upload := stream("upload", nil)
	first := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		if mode == "upload" {
			_ = c.Request.Body.Close()
		}
		return handled(prior, r.NewLifetime(old.Close)), siblingStatus(prior)
	}
	second := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		extra.Body = captured
		status := siblingStatus(extra)
		owner := r.NewLifetime(func() error {
			switch mode {
			case "other", "same":
				extra.Body = old
			case "upload":
				extra.Body = c.Request.Body
			case "empty":
				extra.Body = http.NoBody
			}
			return errors.Join(main.Close(), status)
		})
		response := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: main}
		return handled(response, owner), errors.Join(errors.New("reject"), status)
	}
	// Act
	got, err := h.NewRoundTripper(r.Fallback(first, second)).RoundTrip(requestFor(t, http.MethodPost, upload))
	if got != nil {
		_ = got.Body.Close()
		t.Fatal("unexpected response")
	}
	closed := fresh.closes.Load()
	again, busy := inner.RoundTrip(requestFor(t, http.MethodGet, nil))
	if again != nil {
		_ = again.Body.Close()
	}
	// Assert
	if closed != 1 || busy != nil || !errors.Is(err, fresh.err) || !errors.Is(err, main.err) ||
		main.closes.Load() != 1 ||
		old.closes.Load() != 1 ||
		upload.closes.Load() != 1 {
		t.Errorf(
			"closed=%d busy=%v freshErr=%t mainErr=%t old=%d upload=%d",
			closed,
			busy,
			errors.Is(err, fresh.err),
			errors.Is(err, main.err),
			old.closes.Load(),
			upload.closes.Load(),
		)
	}
}
func TestIndependentOpaqueResponses(t *testing.T) {
	for _, empty := range []bool{false, true} {
		// Arrange.
		var first, second int
		a := &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Body:       repeatedBody{Reader: strings.NewReader("a"), n: &first, sentinel: math.NaN()},
		}
		b := &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Body:       repeatedBody{Reader: strings.NewReader("b"), n: &second, sentinel: math.NaN()},
		}
		status := siblingStatus(a)
		upload := stream("upload", errors.Join(status, status))
		replacement := stream("replacement", errors.New("replacement close"))
		handler := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			_ = c.Request.Body.Close()
			a.Body = replacement
			if empty {
				a.Body = http.NoBody
			}
			return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), errors.Join(
				errors.New("reject"),
				status,
				siblingStatus(b),
			)
		}
		// Act.
		got, err := h.NewRoundTripper(handler).RoundTrip(requestFor(t, http.MethodPut, upload))
		if got != nil {
			_ = got.Body.Close()
			t.Fatal("unexpected response")
		}
		// Assert.
		if first != 1 || second != 1 ||
			(!empty && (replacement.closes.Load() != 1 || !errors.Is(err, replacement.err))) {
			t.Errorf(
				"empty=%v first=%d second=%d replacement=%d err=%v",
				empty,
				first,
				second,
				replacement.closes.Load(),
				err,
			)
		}
	}
}
func TestOpaqueSnapshotAfterUploadClose(t *testing.T) {
	for _, mode := range []string{"plain", "joined", "discard-original", "discard-replacement"} {
		t.Run(mode, func(t *testing.T) {
			checkOpaqueSnapshot(t, mode)
		})
	}
}

func checkOpaqueSnapshot(t *testing.T, mode string) {
	t.Helper()
	// Arrange.
	var count int
	body := repeatedBody{Reader: strings.NewReader("original"), n: &count, sentinel: math.NaN()}
	resp := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: body}
	status := siblingStatus(resp)
	upload := stream("upload", status)
	replacement := stream("replacement", nil)
	reject := errors.New("reject")
	first := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		_ = c.Request.Body.Close()
		if mode == "discard-replacement" {
			resp.Body = replacement
		}
		return handled(resp, r.NewLifetime(resp.Body.Close)), status
	}
	last := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		_ = c.Request.Body.Close()
		resp.Body = c.Request.Body
		err := reject
		if mode == "joined" {
			err = errors.Join(reject, status)
		}
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), err
	}
	if mode == "discard-original" || mode == "discard-replacement" {
		last = r.Fallback(first, last)
	}
	// Act.
	got, err := h.NewRoundTripper(last).RoundTrip(requestFor(t, http.MethodPut, upload))
	if got != nil {
		_ = got.Body.Close()
		t.Fatal("unexpected response")
	}
	// Assert.
	if count != 1 || upload.closes.Load() != 1 || !errors.Is(err, reject) || !errors.Is(err, status) {
		t.Errorf("original=%d upload=%d err=%v", count, upload.closes.Load(), err)
	}
	if mode == "discard-replacement" && replacement.closes.Load() != 1 {
		t.Errorf("replacement=%d", replacement.closes.Load())
	}
}

func TestOpaqueRedirectCleanup(t *testing.T) {
	for _, timeout := range []time.Duration{0, time.Minute} {
		for _, mode := range []string{"sole", "joined", "extracted"} {
			t.Run(mode+"/"+timeout.String(), func(t *testing.T) {
				checkOpaqueRedirect(t, timeout, mode)
			})
		}
	}
}

func checkOpaqueRedirect(t *testing.T, timeout time.Duration, mode string) {
	t.Helper()
	// Arrange.
	var closes int
	var status *h.StatusError
	client := &http.Client{
		Timeout: timeout,
		Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": {"https://example.invalid/next"}},
				Request:    req,
				Body:       repeatedBody{Reader: strings.NewReader("redirect"), n: &closes, sentinel: math.NaN()},
			}, nil
		}),
		CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			status = &h.StatusError{Response: req.Response, Code: req.Response.StatusCode}
			if mode == "joined" {
				return errors.Join(errors.New("reject"), status)
			}
			return status
		},
	}
	leaf := h.NewRouteHandler(client)
	handler := func(call r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		result, err := leaf(call)
		if mode == "extracted" && err != nil && status != nil {
			return result, status
		}
		return result, err
	}
	// Act.
	got, err := h.NewRoundTripper(handler).RoundTrip(requestFor(t, http.MethodGet, nil))
	if got != nil {
		_ = got.Body.Close()
	}
	// Assert.
	if got != nil || status == nil || !errors.Is(err, status) || closes != 1 {
		t.Errorf("delivered=%t err=%v closes=%d", got != nil, err, closes)
	}
}

func TestClosedOpaqueUpload(t *testing.T) {
	for _, mode := range []string{"payload", "sole", "joined"} {
		t.Run(mode, func(t *testing.T) {
			checkClosedOpaqueUpload(t, mode)
		})
	}
}

func checkClosedOpaqueUpload(t *testing.T, mode string) {
	t.Helper()
	// Arrange.
	n := 0
	raw := repeatedBody{Reader: strings.NewReader("upload"), n: &n, sentinel: math.NaN()}
	var status *h.StatusError
	rt := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		if err := c.Request.Body.Close(); err != nil {
			t.Fatal(err)
		}
		resp := &http.Response{StatusCode: http.StatusOK, Body: c.Request.Body}
		if mode == "payload" {
			return r.BasicHandled(resp), nil
		}
		resp.StatusCode = http.StatusServiceUnavailable
		status = siblingStatus(resp)
		var err error = status
		if mode == "joined" {
			err = errors.Join(err, errors.New("reject"))
		}
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), err
	})
	// Act.
	got, err := rt.RoundTrip(requestFor(t, http.MethodPost, raw))
	if got != nil {
		_ = got.Body.Close()
	}
	// Assert.
	if got != nil || err == nil || n != 1 || (status != nil && !errors.Is(err, status)) {
		t.Errorf("delivered=%v err=%v closes=%d", got != nil, err, n)
	}
}
func TestChildUploadCompletion(t *testing.T) {
	for _, abort := range []bool{false, true} {
		for _, status := range []bool{false, true} {
			checkChildUploadCompletion(t, abort, status)
		}
	}
}

func checkChildUploadCompletion(t *testing.T, abort, status bool) {
	t.Helper()
	// Arrange.
	var closed int
	raw := repeatedBody{Reader: strings.NewReader("upload"), n: &closed, sentinel: math.NaN()}
	saved := &http.Response{StatusCode: http.StatusOK}
	reject := errors.New("child rejected")
	child := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		saved.Body = c.Request.Body
		if abort {
			return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), reject
		}
		return r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent}), nil
	})
	parent := h.NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		resp, err := child.RoundTrip(requestFor(t, http.MethodPost, raw).WithContext(c.Context))
		if resp != nil {
			_ = resp.Body.Close()
		}
		if errors.Is(err, reject) != abort || closed != 1 {
			t.Fatalf("child abort=%t closes=%d err=%v", abort, closed, err)
		}
		if status {
			saved.StatusCode = http.StatusServiceUnavailable
			return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), siblingStatus(saved)
		}
		return r.BasicHandled(saved), nil
	})
	// Act.
	got, err := parent.RoundTrip(requestFor(t, http.MethodGet, nil))
	if got != nil {
		_ = got.Body.Close()
	}
	// Assert.
	if got != nil || err == nil || closed != 1 {
		t.Errorf("abort=%t status=%t delivered=%t closes=%d err=%v", abort, status, got != nil, closed, err)
	}
}
