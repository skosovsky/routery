package main

import (
	"context"
	"errors"
	"fmt"
	r "github.com/skosovsky/routery"
	h "github.com/skosovsky/routery/ext/http"
	ot "github.com/skosovsky/routery/ext/otel"
	sdk "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type orderID int64
type pay struct{ ID orderID }
type receipt struct{ ID orderID }
type lane string
type reason uint8

func TestClosedResult(t *testing.T) {
	// Arrange
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls, closed := 0, 0
	trace := ""
	boom := errors.New("unavailable")
	base := func(c r.RouteCall[pay]) (r.RouteResult[lane, reason, receipt], error) {
		calls++
		out := r.Handled(lane("first"), reason(1), receipt{c.Request.ID})
		out.Lifetime = r.NewLifetime(func() error { closed++; cancel(); return nil })
		return out, boom
	}
	observe := func(k string) r.RouteMiddleware[pay, lane, reason, receipt] {
		return func(next r.RouteHandler[pay, lane, reason, receipt]) r.RouteHandler[pay, lane, reason, receipt] {
			return func(c r.RouteCall[pay]) (r.RouteResult[lane, reason, receipt], error) {
				trace += k
				defer func() { trace += "/" + k }()
				return next(c)
			}
		}
	}
	retry := r.RetryIf[pay, lane, reason, receipt](2, 0, func(context.Context, pay, error) bool { return true })
	// Act
	out, err := r.InvokeRouteHandler(ctx, pay{101}, r.ApplyRoute(base, observe("A"), retry, observe("B")))
	// Assert
	if calls != 1 || closed != 1 || trace != "AB/B/A" || !errors.Is(err, context.Canceled) || !errors.Is(err, boom) || out.Action != r.ActionAbort {
		t.Fatal(calls, closed, trace, err, out)
	}
	t.Log("retained", out.HasPayload, out.Lifetime != nil)
	var want receipt
	if published {
		want.ID = 101
	}
	if out.HasPayload != published || out.Payload != want || (out.Lifetime != nil) != published {
		t.Errorf("closed result remains: payload=%v life=%v", out.Payload, out.Lifetime != nil)
	}
}

type roundtrip func(*http.Request) (*http.Response, error)

func (f roundtrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
func TestPostEvidence(t *testing.T) {
	for _, inner := range []bool{false, true} {
		// Arrange: auxiliary GET status through standard adapter or direct POST status.
		calls, gets := 0, 0
		post, err := http.NewRequestWithContext(t.Context(), "POST", "https://example.invalid/order", nil)
		if err != nil {
			t.Fatal(err)
		}
		get, err := http.NewRequestWithContext(t.Context(), "GET", "https://example.invalid/lookup", nil)
		if err != nil {
			t.Fatal(err)
		}
		leaf := h.NewRouteHandler(&http.Client{Transport: roundtrip(func(req *http.Request) (*http.Response, error) {
			if req.Method == "POST" {
				calls++
			} else {
				gets++
			}
			code := 503
			if inner && req.Method == "POST" {
				code = 200
			}
			return &http.Response{StatusCode: code, Body: http.NoBody, Request: req}, nil
		})})
		op := func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			out, err := leaf(c)
			if err != nil || !inner {
				return out, err
			}
			if err = out.Lifetime.Close(); err != nil {
				return out, err
			}
			return leaf(r.NewRouteCall(c.Context, get))
		}
		retry := r.RetryIf[*http.Request, r.BasicKind, r.BasicReason, *http.Response](2, 0, h.DefaultRetryPolicy)
		// Act
		final, err := r.InvokeRouteHandler(t.Context(), post, r.ApplyRoute(op, retry))
		if final.Lifetime != nil {
			if e := final.Lifetime.Close(); e != nil {
				t.Fatal(e)
			}
		}
		// Assert
		t.Logf("nested GET=%v POST calls=%d err=%v", inner, calls, err)
		want := 1
		if inner && published {
			want = 2
		}
		if err == nil || calls != want || (inner && gets != want) || (!inner && gets != 0) {
			t.Error("POST repeated without evidence")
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

func (tc redirectCase) check(t *testing.T, code int) {
	t.Helper()
	// Arrange.
	rounds, handlers, sends, deliveries := 0, 0, 0, 0

	stop := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	inner := &http.Client{Transport: roundtrip(func(r *http.Request) (*http.Response, error) {
		sends++
		data, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err == nil && r.Method == http.MethodPost && string(data) == "payload" {
			deliveries++
		}
		body := http.NoBody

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
	leaf := h.NewRouteHandler(inner)
	adapter := h.NewRoundTripper(
		func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			handlers++
			return leaf(c)
		},
	)
	outer := &http.Client{
		Transport: roundtrip(
			func(r *http.Request) (*http.Response, error) { rounds++; return adapter.RoundTrip(r) },
		),
	}
	if tc.outer {
		outer.CheckRedirect = stop
	}
	request, err := http.NewRequestWithContext(t.Context(), "POST", "https://example.invalid/start", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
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
}

type interrupted struct{ closed int }

func (*interrupted) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (b *interrupted) Close() error           { b.closed++; return nil }

func TestDelayedRead(t *testing.T) {
	// Arrange.
	body := &interrupted{}
	entered := make(chan struct{})
	var calls int
	adapter := h.NewRoundTripper(func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		calls++
		resp := &http.Response{StatusCode: 200, Body: body}
		result := r.BasicHandled(resp)
		result.Lifetime = r.NewLifetime(func() error { close(entered); return resp.Body.Close() })
		return result, nil
	})
	req, err := http.NewRequestWithContext(t.Context(), "GET", "https://example.invalid", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Act.
	resp, err := adapter.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(resp.Body)
	done := make(chan error, 1)
	go func() { done <- resp.Body.Close() }()
	// Assert.
	if !errors.Is(err, io.ErrUnexpectedEOF) || calls != 1 {
		t.Fatal(err, calls)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("cleanup never entered")
	}
	select {
	case err := <-done:
		if published || err != nil || body.closed != 1 {
			t.Fatal("close", err, body.closed)
		}
	case <-time.After(time.Second):
		if !published {
			t.Fatal("recursive Close")
		}
		t.Log("published recursive Close blocked")
	}
}

func TestTracing(t *testing.T) {
	// Arrange.
	spans := tracetest.NewSpanRecorder()
	tp := sdk.NewTracerProvider(sdk.WithSpanProcessor(spans))
	defer tp.Shutdown(context.Background())
	base := r.FromFunc(func(context.Context, int) (int, error) { return 42, nil })
	handler := ot.Tracing[int, r.BasicKind, r.BasicReason, int](tp.Tracer("consumer"), "route", nil)(base)
	// Act.
	out, err := r.InvokeRouteHandler(t.Context(), 1, handler)
	// Assert.
	if err != nil || out.Payload != 42 || len(spans.Ended()) != 1 {
		t.Fatal(err, out, len(spans.Ended()))
	}
}

func TestBasicDispatch(t *testing.T) {
	// Arrange.
	table := r.NewBasicRouteTable[int, string]()
	table.Route("leaf", 0, nil, func(r.RouteCall[int]) (r.BasicRouteResult[string], error) { return r.BasicHandled("ok"), nil })
	compiled, err := table.Build()
	if err != nil {
		t.Fatal(err)
	}
	// Act.
	result, err := compiled.Dispatch(t.Context(), 0)
	// Assert.
	if err != nil || !result.HasPayload || result.Payload != "ok" {
		t.Fatal(err, result)
	}
}
