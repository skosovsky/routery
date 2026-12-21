package routeryhttp

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	r "github.com/skosovsky/routery"
)

func TestHistoryVisits(t *testing.T) {
	for _, depth := range []int{1, 2, 5} {
		checkHistoryVisits(t, depth)
	}
}

func checkHistoryVisits(t *testing.T, depth int) {
	t.Helper()
	for _, n := range []int{0, 1, 2, 5, 10, 16} {
		// Arrange. Observe one inherited predicate without touching production code.
		visits := 0
		cause := errors.New("child failed")
		child := rejectingTransport(t, depth, cause)
		outer := NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			hist := c.Context.Value(historyKey{}).(*discardHistory)
			hist.record(func(*http.Response) bool { visits++; return false }, false, statusResponses{}, nil)
			for range n {
				res, err := child.RoundTrip(c.Request)
				if res != nil {
					_ = res.Body.Close()
					t.Fatal("unexpected delivery")
				}
				if !errors.Is(err, cause) {
					t.Fatal("setup")
				}
			}
			visits = 0
			return r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent}), nil
		})
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://unused.invalid", nil)
		if err != nil {
			t.Fatal(err)
		}
		// Act. Only check visits on delivery of the final live response.
		got, err := outer.RoundTrip(req)
		// Assert.
		if err != nil || got == nil {
			t.Fatal(err)
		}
		_ = got.Body.Close()
		t.Logf("depth=%d n=%d visits=%d", depth, n, visits)
		if visits != 1 {
			t.Errorf("repeated traversal of inherited predicate: depth=%d n=%d visits=%d", depth, n, visits)
		}
	}
}

func rejectingTransport(t *testing.T, depth int, cause error) http.RoundTripper {
	t.Helper()
	child := NewRoundTripper(func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
		return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), cause
	})
	for level := 1; level < depth; level++ {
		next := child
		child = NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			res, err := next.RoundTrip(c.Request)
			if res != nil {
				_ = res.Body.Close()
				t.Fatal("unexpected nested delivery")
			}
			return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), err
		})
	}

	return child
}

func TestFallbackHistory(t *testing.T) {
	for _, depth := range []int{1, 2, 3, 4, 5, 8, 10, 15, 18} {
		// Arrange.
		visits := 0
		cause := errors.New("child failed")
		child := NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			hist := c.Context.Value(historyKey{}).(*discardHistory)
			prev := func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				response := &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Body:       io.NopCloser(strings.NewReader("old")),
				}
				res := r.BasicHandled(response)
				res.Lifetime = r.NewLifetime(response.Body.Close)
				return res, &StatusError{Response: response, Code: http.StatusServiceUnavailable}
			}
			next := func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), cause
			}
			res, err := r.InvokeRouteHandler(c.Context, c.Request, r.Fallback(prev, next))
			if len(hist.matches) != 1 {
				t.Fatalf("invalid fixture matches=%d", len(hist.matches))
			}
			actual := hist.matches[0]
			hist.matches[0] = func(resp *http.Response) bool { visits++; return actual(resp) }
			return res, err
		})
		for level := 1; level < depth; level++ {
			next := child
			child = NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
				nested, err := next.RoundTrip(c.Request)
				if nested != nil {
					_ = nested.Body.Close()
					t.Fatal("unexpected delivery")
				}
				return r.AbortResult[r.BasicKind, r.BasicReason, *http.Response](), err
			})
		}
		outer := NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			nested, err := child.RoundTrip(c.Request)
			if nested != nil {
				_ = nested.Body.Close()
				t.Fatal("unexpected delivery")
			}
			if !errors.Is(err, cause) {
				t.Fatal(err)
			}
			visits = 0
			return r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent}), nil
		})
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://unused.invalid", nil)
		// Act.
		got, err := outer.RoundTrip(req)
		// Assert.
		if err != nil {
			t.Fatal(err)
		}
		_ = got.Body.Close()
		t.Logf("depth=%d visits=%d", depth, visits)
		if visits != 1 {
			t.Errorf("local predicate visited %d times", visits)
		}
	}
}

func TestHistoryViaClose(t *testing.T) {
	for _, n := range []int{1, 2, 5, 10, 16} {
		// Arrange.
		visits := 0
		cause := errors.New("close failed")
		leaf := NewRoundTripper(func(r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			result := r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent})
			result.Lifetime = r.NewLifetime(func() error { return cause })
			return result, nil
		})
		abort := r.AbortResult[r.BasicKind, r.BasicReason, *http.Response]()
		child := NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			resp, err := leaf.RoundTrip(c.Request)
			if err != nil {
				t.Fatal(err)
			}
			return abort, resp.Body.Close()
		})
		outer := NewRoundTripper(func(c r.RouteCall[*http.Request]) (r.BasicRouteResult[*http.Response], error) {
			hist := c.Context.Value(historyKey{}).(*discardHistory)
			hist.record(func(*http.Response) bool { visits++; return false }, false, statusResponses{}, nil)
			for range n {
				nested, err := child.RoundTrip(c.Request)
				if nested != nil {
					_ = nested.Body.Close()
					t.Fatal("unexpected delivery")
				}
				if !errors.Is(err, cause) {
					t.Fatal(err)
				}
			}
			visits = 0
			return r.BasicHandled(&http.Response{StatusCode: http.StatusNoContent}), nil
		})
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://unused.invalid", nil)
		// Act.
		got, err := outer.RoundTrip(req)
		// Assert.
		if err != nil {
			t.Fatal(err)
		}
		_ = got.Body.Close()
		if visits != 1 {
			t.Errorf("n=%d visits=%d", n, visits)
		}
	}
}
