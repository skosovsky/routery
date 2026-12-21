package routeryhttp_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"time"

	"github.com/skosovsky/routery"
	routeryhttp "github.com/skosovsky/routery/ext/http"
)

func ExampleNewRouteHandler_withRetryIf() {
	attempts := 0
	server := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, _ *stdhttp.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(stdhttp.StatusServiceUnavailable)
			_, _ = w.Write([]byte("retry"))
			return
		}

		w.WriteHeader(stdhttp.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	request, _ := stdhttp.NewRequestWithContext(context.Background(), stdhttp.MethodGet, server.URL, nil)

	retry := routery.RetryIf[
		*stdhttp.Request,
		routery.BasicKind,
		routery.BasicReason,
		*stdhttp.Response,
	](2, 0, routeryhttp.DefaultRetryPolicy)
	handler := routery.ApplyRoute(routeryhttp.NewRouteHandler(server.Client()), retry)

	outcome, err := routery.InvokeRouteHandler(context.Background(), request, handler)
	if err != nil {
		_ = outcome.Lifetime.Close()
		fmt.Println("unexpected", err)
		return
	}
	if !outcome.HasPayload {
		fmt.Println("unexpected", "no payload")
		return
	}
	response := outcome.Payload
	defer response.Body.Close()

	fmt.Println(response.StatusCode, attempts)
	// Output: 200 2
}

func ExampleNewRouteHandler_retryExhausted() {
	server := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, _ *stdhttp.Request) {
		w.WriteHeader(stdhttp.StatusServiceUnavailable)
		_, _ = w.Write([]byte("still failing"))
	}))
	defer server.Close()

	request, _ := stdhttp.NewRequestWithContext(context.Background(), stdhttp.MethodGet, server.URL, nil)

	retry := routery.RetryIf[
		*stdhttp.Request,
		routery.BasicKind,
		routery.BasicReason,
		*stdhttp.Response,
	](2, 0, routeryhttp.DefaultRetryPolicy)
	handler := routery.ApplyRoute(routeryhttp.NewRouteHandler(server.Client()), retry)

	outcome, err := routery.InvokeRouteHandler(context.Background(), request, handler)
	if outcome.HasPayload {
		fmt.Println("unexpected outcome payload")
		return
	}

	var statusErr *routeryhttp.StatusError
	if outcome.Lifetime == nil || !errors.As(err, &statusErr) || statusErr.Response == nil {
		fmt.Println("unexpected error shape")
		return
	}
	defer outcome.Lifetime.Close()

	fmt.Println(errors.As(err, &statusErr), statusErr.Response.StatusCode)
	// Output: true 503
}

func ExampleTimeout_withRetryIf() {
	attempts := 0
	server := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, _ *stdhttp.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(stdhttp.StatusServiceUnavailable)
			_, _ = w.Write([]byte("retry"))
			return
		}

		w.WriteHeader(stdhttp.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	request, _ := stdhttp.NewRequestWithContext(context.Background(), stdhttp.MethodGet, server.URL, nil)

	retry := routery.RetryIf[
		*stdhttp.Request,
		routery.BasicKind,
		routery.BasicReason,
		*stdhttp.Response,
	](2, 0, routeryhttp.DefaultRetryPolicy)
	handler := routery.ApplyRoute(
		routeryhttp.NewRouteHandler(server.Client()),
		retry,
		routeryhttp.Timeout(500*time.Millisecond),
	)

	outcome, err := routery.InvokeRouteHandler(context.Background(), request, handler)
	if err != nil {
		_ = outcome.Lifetime.Close()
		fmt.Println("unexpected", err)
		return
	}
	if !outcome.HasPayload {
		fmt.Println("unexpected", "no payload")
		return
	}
	response := outcome.Payload
	defer response.Body.Close()

	fmt.Println(response.StatusCode, attempts)
	// Output: 200 2
}

func ExampleNewRoundTripper() {
	var reads atomic.Int32
	server := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if r.Method == stdhttp.MethodGet && reads.Add(1) == 1 {
			w.WriteHeader(stdhttp.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(stdhttp.StatusOK)
	}))
	defer server.Close()
	stop := func(*stdhttp.Request, []*stdhttp.Request) error { return stdhttp.ErrUseLastResponse }
	leaf := server.Client()
	leaf.CheckRedirect = stop
	handler := routeryhttp.NewRouteHandler(leaf)
	outer := &stdhttp.Client{Transport: routeryhttp.NewRoundTripper(handler), CheckRedirect: stop}
	ctx := context.Background()
	raw, _ := stdhttp.NewRequestWithContext(
		ctx,
		stdhttp.MethodPost,
		server.URL,
		io.NopCloser(strings.NewReader("order")),
	)
	post, err := routeryhttp.PrepareRequest(raw)
	if err != nil {
		fmt.Println(err)
		return
	}
	response, err := outer.Do(post)
	if err != nil {
		fmt.Println(err)
		return
	}
	// The response shares the original stream. Close only this body.
	if err = response.Body.Close(); err != nil || response.StatusCode != stdhttp.StatusOK {
		return
	}

	// Retry just the lookup. A failure here cannot repeat the POST.
	get, _ := stdhttp.NewRequestWithContext(ctx, stdhttp.MethodGet, server.URL+"/lookup", nil)
	retry := routery.RetryIf[*stdhttp.Request, routery.BasicKind, routery.BasicReason, *stdhttp.Response](
		2,
		0,
		routeryhttp.DefaultRetryPolicy,
	)
	result, err := routery.InvokeRouteHandler(ctx, get, retry(handler))
	if err != nil {
		_ = result.Lifetime.Close()
		fmt.Println(err)
		return
	}
	defer result.Payload.Body.Close()
	fmt.Println(result.Payload.StatusCode, reads.Load())
	// Output: 200 2
}
