package routeryhttp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	stdhttp "net/http"
	"sync/atomic"
	"time"

	"github.com/skosovsky/routery"
)

const defaultMaxReplayBodyBytes int64 = 10 << 20

// ErrReplayBodyTooLarge indicates that a request body cannot be buffered safely.
var ErrReplayBodyTooLarge = errors.New("routery/ext/http: replay body exceeds limit")

// Option configures request preparation.
type Option func(*options)

type options struct {
	maxReplayBodyBytes int64
	err                error
}

// WithMaxReplayBodyBytes limits in-memory buffering for replayable request bodies.
func WithMaxReplayBodyBytes(maxBytes int64) Option {
	return func(opts *options) {
		if maxBytes < 0 {
			opts.err = configError("max replay body bytes must be non-negative")
			return
		}

		opts.maxReplayBodyBytes = maxBytes
	}
}

// StatusError represents a non-2xx HTTP response.
type StatusError struct {
	Request  *stdhttp.Request
	Response *stdhttp.Response
	Code     int
}

// Error implements error.
func (err *StatusError) Error() string {
	if err == nil {
		return "routery/ext/http: status error"
	}

	return fmt.Sprintf("routery/ext/http: unexpected status %d", err.Code)
}

// NewRouteHandler adapts a standard HTTP client to a routery route handler.
//
//nolint:bodyclose // Response bodies are returned through RouteResult or StatusError for caller ownership.
func NewRouteHandler(
	client *stdhttp.Client,
) routery.BasicRouteHandler[*stdhttp.Request, *stdhttp.Response] {
	if client == nil {
		return invalidRouteHandler(configError("http client is nil"))
	}

	return func(call routery.RouteCall[*stdhttp.Request]) (routery.BasicRouteResult[*stdhttp.Response], error) {
		request := call.Request
		if request == nil {
			return routery.AbortResult[routery.BasicKind, routery.BasicReason, *stdhttp.Response](),
				configError("request is nil")
		}

		attemptRequest, err := cloneForAttempt(call.Context, request)
		if err != nil {
			return routery.AbortResult[routery.BasicKind, routery.BasicReason, *stdhttp.Response](), err
		}

		body := new(ownedBody)
		response, executeErr := doAttempt(client, attemptRequest, body)
		if executeErr != nil {
			return routery.AbortResult[routery.BasicKind, routery.BasicReason, *stdhttp.Response](), executeErr
		}

		body.ReadCloser = response.Body
		if body.timed != nil {
			body.ReadCloser = body.timed.ReadCloser
		}
		history, _ := call.Context.Value(historyKey{}).(*discardHistory)
		life := routery.NewLifetime(func() error { return body.closeClient(history) })
		body.life = life
		if history != nil {
			life.OnClose(func() {
				var done completedError
				done.bodies = []io.ReadCloser{body, identifiedReader(response, body.ReadCloser)}
				done.visited = []*stdhttp.Response{response}
				history.completed(&done)
			})
		}
		response.Body = body
		if response.StatusCode < stdhttp.StatusOK || response.StatusCode >= stdhttp.StatusMultipleChoices {
			result := routery.AbortResult[routery.BasicKind, routery.BasicReason, *stdhttp.Response]()
			result.Lifetime = life
			return result, &StatusError{
				Request:  request,
				Response: response,
				Code:     response.StatusCode,
			}
		}

		result := routery.BasicHandled(response)
		result.Lifetime = life
		return result, nil
	}
}

// A single Client.Do can make several synchronous calls to RoundTrip.
// Capture each stream before net/http can close it, including failures
// parsing Location or recreating the body before CheckRedirect.
type attemptTransport struct {
	stdhttp.RoundTripper

	history  *discardHistory
	last     *stdhttp.Response
	raw      io.ReadCloser
	timeout  bool
	observer *timedBody
}

// Client.Timeout wraps the body after RoundTrip. Capture that wrapper
// before the underlying Close can clear the response field, even if the
// client never reaches CheckRedirect. This adds no second close path.
type timedBody struct {
	io.ReadCloser

	response *stdhttp.Response
	outer    io.ReadCloser
	released *atomic.Bool
}

func (b *timedBody) Close() error {
	if b.response != nil {
		b.outer = b.response.Body
	} else if b.released.Load() {
		return nil
	}
	return b.ReadCloser.Close()
}

func (t *attemptTransport) RoundTrip(req *stdhttp.Request) (*stdhttp.Response, error) {
	t.recordClosed()
	resp, err := t.RoundTripper.RoundTrip(req)
	if err == nil && resp != nil {
		// Match net/http's empty-body fallback, with a distinct pointer per
		// response so CheckRedirect copies remain identifiable after Close.
		// Leave invalid positive lengths to the client's own validation.
		if resp.Body == nil && (resp.ContentLength <= 0 || req.Method == stdhttp.MethodHead) {
			resp.Body = &struct {
				io.ReadCloser
				io.WriterTo
			}{stdhttp.NoBody, stdhttp.NoBody}
		}
		t.last, t.raw = resp, resp.Body
		if t.timeout && resp.Body != nil {
			t.observer = &timedBody{ReadCloser: resp.Body, response: resp, outer: nil, released: nil}
			resp.Body = t.observer
		}
	}
	return resp, err
}

// Preserve the legacy cancellation path used by Client.Timeout for
// custom transports. The underlying transport is immutable during Do.
func (t *attemptTransport) CancelRequest(req *stdhttp.Request) {
	if c, ok := t.RoundTripper.(interface{ CancelRequest(*stdhttp.Request) }); ok {
		c.CancelRequest(req)
	}
}

func (t *attemptTransport) recordClosed() {
	if t.last == nil {
		return
	}
	var done completedError
	done.visited = []*stdhttp.Response{t.last}
	done.bodies = []io.ReadCloser{identifiedReader(t.last, t.raw)}
	if t.observer != nil {
		done.bodies = append(done.bodies, t.observer.outer)
	}
	t.history.completed(&done)
	t.last, t.raw, t.observer = nil, nil, nil
}

func doAttempt(client *stdhttp.Client, req *stdhttp.Request, body *ownedBody) (*stdhttp.Response, error) {
	history, _ := req.Context().Value(historyKey{}).(*discardHistory)
	if history == nil && client.Timeout <= 0 {
		return client.Do(req)
	}
	local := *client
	base := local.Transport
	if base == nil {
		base = stdhttp.DefaultTransport
	}
	track := &attemptTransport{
		RoundTripper: base,
		history:      history,
		last:         nil,
		raw:          nil,
		timeout:      local.Timeout > 0,
		observer:     nil,
	}
	local.Transport = track
	resp, err := local.Do(req)
	if err != nil {
		track.recordClosed()
	} else if track.observer != nil {
		// Ownership passed to the caller. Stop observing before publication.
		track.observer.response = nil
		track.observer.outer = resp.Body
		track.observer.released = &body.released
		body.timed = track.observer
	}
	return resp, err
}

func applyOptions(handlerOptions []Option) options {
	opts := options{
		maxReplayBodyBytes: defaultMaxReplayBodyBytes,
		err:                nil,
	}
	for _, option := range handlerOptions {
		if option != nil {
			option(&opts)
		}
	}

	return opts
}

func cloneForAttempt(
	ctx context.Context,
	request *stdhttp.Request,
) (*stdhttp.Request, error) {
	if request.Body != nil && request.Body != stdhttp.NoBody && request.GetBody == nil {
		return nil, configError("body requires PrepareRequest before dispatch")
	}
	cloned := request.Clone(ctx)

	if request.GetBody == nil {
		if request.Body == nil || request.Body == stdhttp.NoBody {
			return cloned, nil
		}

		return cloned, nil
	}

	body, err := request.GetBody()
	if err != nil {
		if errors.Is(err, ErrReplayBodyTooLarge) {
			return nil, err
		}

		return nil, fmt.Errorf("routery/ext/http: get body: %w", err)
	}
	cloned.Body = body
	cloned.GetBody = request.GetBody
	cloned.ContentLength = request.ContentLength

	return cloned, nil
}

// PrepareRequest consumes an unprepared body once before retries or parallel dispatch.
// The returned template must remain immutable; GetBody must be concurrency-safe.
// Original request fields are never modified. A body consumed here is always closed.
func PrepareRequest(request *stdhttp.Request, preparationOptions ...Option) (*stdhttp.Request, error) {
	if request == nil {
		return nil, configError("request is nil")
	}
	opts := applyOptions(preparationOptions)
	if opts.err != nil {
		return nil, opts.err
	}
	prepared := request.Clone(request.Context())
	if request.GetBody != nil || request.Body == nil || request.Body == stdhttp.NoBody {
		return prepared, nil
	}
	bodyBytes, err := readAllLimited(request.Body, opts.maxReplayBodyBytes)
	closeErr := request.Body.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, fmt.Errorf("routery/ext/http: close original body: %w", closeErr)
	}

	prepared.Body = stdhttp.NoBody
	prepared.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(bodyBytes)), nil
	}
	prepared.ContentLength = int64(len(bodyBytes))

	return prepared, nil
}

func readAllLimited(body io.Reader, maxReplayBodyBytes int64) ([]byte, error) {
	reader := body
	if maxReplayBodyBytes > 0 {
		// Avoid overflow for the largest supported limit.
		reader = io.LimitReader(body, maxReplayBodyBytes)
	}

	bodyBytes, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("routery/ext/http: read body: %w", err)
	}
	if maxReplayBodyBytes > 0 && int64(len(bodyBytes)) == maxReplayBodyBytes {
		var extra [1]byte
		count, readErr := io.ReadFull(body, extra[:])
		if count > 0 {
			return nil, fmt.Errorf("%w: %w", routery.ErrInvalidConfig, ErrReplayBodyTooLarge)
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, fmt.Errorf("routery/ext/http: read body: %w", readErr)
		}
	}

	return bodyBytes, nil
}

type ownedBody struct {
	io.ReadCloser

	life     *routery.Lifetime
	released atomic.Bool
	timed    *timedBody
}

// Keep raw identity for joint cleanup, but read through the client's
// timeout wrapper so net/http still classifies deadline errors.
func (body *ownedBody) Read(p []byte) (int, error) {
	if body.timed != nil {
		return body.timed.outer.Read(p)
	}
	return body.ReadCloser.Read(p)
}

func (body *ownedBody) closeClient(history *discardHistory) error {
	if !body.released.Load() && !history.claimClient(body.ReadCloser) {
		body.released.Store(true)
	}
	if body.timed != nil {
		// Always stop the client timer, even for a shared reader.
		return body.timed.outer.Close()
	}
	if body.released.Load() {
		return nil
	}
	return body.ReadCloser.Close()
}

func (body *ownedBody) Close() error {
	return body.life.Close()
}

func configError(detail string) error {
	return fmt.Errorf("%w: %s", routery.ErrInvalidConfig, detail)
}

//nolint:bodyclose // Config-error handlers never create an HTTP response body.
func invalidRouteHandler(
	err error,
) routery.BasicRouteHandler[*stdhttp.Request, *stdhttp.Response] {
	return func(routery.RouteCall[*stdhttp.Request]) (routery.BasicRouteResult[*stdhttp.Response], error) {
		return routery.AbortResult[routery.BasicKind, routery.BasicReason, *stdhttp.Response](), err
	}
}

// Timeout limits HTTP execution through the generic explicit Lifetime contract.
// Resource handlers must attach a Lifetime; it retains the timed context until Close.
//
//nolint:bodyclose // Generic specialization transfers owned responses to the caller, not this middleware.
func Timeout(timeout time.Duration) routery.BasicRouteMiddleware[*stdhttp.Request, *stdhttp.Response] {
	return routery.Timeout[*stdhttp.Request, routery.BasicKind, routery.BasicReason, *stdhttp.Response](timeout)
}
