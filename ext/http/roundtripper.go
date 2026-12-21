package routeryhttp

import (
	"bytes"
	"context"
	"errors"
	"io"
	stdhttp "net/http"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/skosovsky/routery"
	"github.com/skosovsky/routery/internal/ownership"
)

// NewRoundTripper adapts a handler to net/http with one invocation per RoundTrip.
// It neither buffers bodies nor prepares requests, retries, or classifies failures.
// When composing with NewRouteHandler, call PrepareRequest explicitly if needed.
// A sole StatusError (possibly wrapped with Unwrap() error) becomes an HTTP response;
// joined errors remain failures. A status for an already discarded response
// remains a diagnostic and cannot transfer its closed body again. The caller must close every returned response body.
// The returned response is a shallow copy with the same stream. Only its Body
// field is wrapped. Header and existing Trailer maps are shared. Clone headers
// before editing and read declared trailers after EOF. Close only the returned body.
// Handlers must give each result one canonical Lifetime owning its response.
// When sharing a body across responses, store the same pointer in both fields.
// If the response shares the upload pointer, the response owner closes it once.
// Non-comparable struct values must be shared by pointer.
// Additional conflicting responses are closed separately. If the Lifetime
// also closes them, share an idempotent Close with each additional body.
func NewRoundTripper(
	handler routery.BasicRouteHandler[*stdhttp.Request, *stdhttp.Response],
) stdhttp.RoundTripper {
	return &handlerTransport{handler: handler}
}

type handlerTransport struct {
	handler routery.BasicRouteHandler[*stdhttp.Request, *stdhttp.Response]
}

func (transport *handlerTransport) RoundTrip(request *stdhttp.Request) (*stdhttp.Response, error) {
	if request == nil {
		return nil, configError("request is nil")
	}
	parent, _ := request.Context().Value(historyKey{}).(*discardHistory)
	history := parent.fork()
	inherited := len(history.matches)
	ctx := context.WithValue(request.Context(), historyKey{}, history)
	cloned := request.Clone(ctx)
	original, requestLife := wrapUpload(cloned, history)
	result, err := routery.InvokeRouteHandler(ctx, cloned, transport.handler)
	prior := history.take()
	if parent != nil {
		parent.merge(prior.history[inherited:])
	}
	if original != nil && !original.closed.Load() &&
		(original.discarded.Load() || prior.released(&stdhttp.Response{Body: request.Body})) {
		requestLife = nil
	}
	handlerErr := err
	response := result.Payload
	status := soleStatusError(err)
	if status != nil && status.Response != nil && (response == nil || response == status.Response) &&
		!prior.unavailable(status.Response) {
		response, err = status.Response, nil
	} else if err == nil &&
		(!result.HasPayload || response == nil) {
		err = configError("handler returned no response")
	}
	if err == nil && prior.unavailable(response) {
		err = configError("handler returned a discarded response")
	}
	if err == nil && response.Body == nil && response.ContentLength > 0 && request.Method != stdhttp.MethodHead {
		err = configError("response has positive content length but no body")
	}
	if err != nil {
		var early error
		if original != nil && original.closed.Load() {
			early = requestLife.Close()
			requestLife = nil
		}
		failure := closeAbandonedHTTPResult(result, handlerErr, err, early, requestLife, request.Body, prior)
		parent.completed(failure)
		return nil, failure
	}
	return deliverResponse(response, request.Body, result.Lifetime, requestLife, prior.history, parent), nil
}

func deliverResponse(response *stdhttp.Response, upload io.ReadCloser,
	owner, requestLife *routery.Lifetime, history []func(*stdhttp.Response) bool, parent *discardHistory,
) *stdhttp.Response {
	reader := response.Body
	if reader == nil {
		reader = stdhttp.NoBody
	}
	// Wrap only the copy. The original owner may still look up response.Body.
	out := *response
	var wrapped deliveredBody
	wrapped.ReadCloser = reader
	wrapped.upload = upload
	leaf, fromClient := reader.(*ownedBody)
	wrapped.explicit = owner != nil && (!fromClient || leaf.life != owner)
	wrapped.life = routery.NewLifetime(func() error {
		return closeDelivered(owner, requestLife, &wrapped, response, &out, history, parent)
	})
	out.Body = &wrapped
	return &out
}

// soleStatusError deliberately excludes multi-error Unwrap, including [errors.Join].
//
//nolint:errorlint // Exact error-tree traversal must reject joined causes rather than search with errors.As.
func soleStatusError(err error) *StatusError {
	for err != nil {
		if status, ok := err.(*StatusError); ok {
			return status
		}
		wrapper, ok := err.(interface{ Unwrap() error })
		if !ok {
			return nil
		}
		err = wrapper.Unwrap()
	}
	return nil
}

// uploadBody belongs to one RoundTrip. A successful fallthrough may erase
// both the intermediate response and its diagnostic before RoundTrip returns.
type uploadBody struct {
	ownedBody

	discarded atomic.Bool
	closed    atomic.Bool
	cause     error
}

func wrapUpload(request *stdhttp.Request, history *discardHistory) (*uploadBody, *routery.Lifetime) {
	if request.Body == nil {
		return nil, nil
	}
	// Preserve the empty-body marker required by cloneForAttempt and net/http.
	if request.Body == stdhttp.NoBody {
		return nil, routery.NewLifetime(request.Body.Close)
	}
	body := new(uploadBody)
	body.ReadCloser = request.Body
	body.life = routery.NewLifetime(func() error {
		body.cause = body.ReadCloser.Close()
		captured := snapshotUploadError(body.cause)
		// Both an explicit Body.Close and automatic request cleanup run
		// this lifetime. Publish completion once, after capturing statuses.
		body.closed.Store(true)
		var done completedError
		done.bodies = []io.ReadCloser{body}
		history.completed(&done)
		return captured
	})
	request.Body = body
	return body, body.life
}

// Capture status bodies before an intermediate route can clear the
// response. The handler still receives the exact error from its reader.
type uploadCloseError struct {
	cause     error
	responses statusResponses
}

func (f *uploadCloseError) Error() string { return f.cause.Error() }
func (f *uploadCloseError) Unwrap() error { return f.cause }

func snapshotUploadError(err error) error {
	if err == nil {
		return nil
	}
	var responses statusResponses
	responses.collect(err)
	if len(responses.live) == 0 {
		return err
	}
	for i := range responses.live {
		ref := &responses.live[i]
		if ref.snapshot == nil {
			body := ref.response.Body
			ref.snapshot = &body
		}
	}
	return &uploadCloseError{cause: err, responses: responses}
}

func (b *uploadBody) Close() error {
	_ = b.life.Close()
	return b.cause
}

// Upload wrappers only forward Close. Unlike a response wrapper they have
// no independent slot to release.
func uploadStream(body io.ReadCloser) io.ReadCloser {
	for {
		b, ok := body.(*uploadBody)
		if !ok {
			return body
		}
		body = b.ReadCloser
	}
}

type deliveredBody struct {
	ownedBody

	upload    io.ReadCloser
	parent    atomic.Pointer[closureSet]
	recursive atomic.Pointer[closeCaller]
	explicit  bool
}

// Sibling callbacks can independently discover the same additional body.
// Reserve its identity before calling user code and never hold the lock
// during Close. This set is local to one cleanup tree.
type lateClaims struct {
	mu       sync.Mutex
	items    []pendingBody
	streams  []io.ReadCloser
	reports  []error
	deferred []pendingUpload
}

type pendingUpload struct {
	body io.ReadCloser
	life *routery.Lifetime
}

// A later response can own this stream even when it is discovered through
// a deeper Close error. Drain uploads only after all known responses.
func (c *lateClaims) deferUpload(body io.ReadCloser, life *routery.Lifetime) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deferred = append(c.deferred, pendingUpload{body: body, life: life})
}

func (c *lateClaims) nextUpload() pendingUpload {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.deferred) > 0 {
		item := c.deferred[0]
		c.deferred = c.deferred[1:]
		if clientLeaf(item.body) != nil || c.reserveUpload(item.body) {
			return item
		}
	}
	return pendingUpload{body: nil, life: nil}
}

// Keep sibling callbacks independent. Only the enclosing queue inspects
// their status fields, after the callbacks have returned.
func (c *lateClaims) report(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reports = append(c.reports, err)
}

func (c *lateClaims) takeReports() []error {
	c.mu.Lock()
	defer c.mu.Unlock()
	reports := c.reports
	c.reports = nil
	return reports
}

func (c *lateClaims) hasStream(body io.ReadCloser) bool {
	return slices.ContainsFunc(c.streams, func(prev io.ReadCloser) bool {
		if delivery(prev) != nil {
			return uploadStream(prev) == uploadStream(body)
		}
		return coversBody(prev, body)
	})
}

// A response with no explicit Lifetime delegates directly to its reader.
// Several delivered wrappers can share that reader. Keep their independent
// uploads and callbacks, but reserve the physical stream only once.
func (c *lateClaims) claimReader(body io.ReadCloser) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hasStream(body) {
		return false
	}
	c.streams = append(c.streams, body)
	return true
}

func (c *lateClaims) claimUpload(body io.ReadCloser) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reserveUpload(body)
}

func (c *lateClaims) reserveUpload(body io.ReadCloser) bool {
	if c.hasStream(body) || slices.ContainsFunc(c.items, func(item pendingBody) bool {
		return wrapsBody(item.body, body)
	}) {
		return false
	}
	c.streams = append(c.streams, body)
	return true
}

func (c *lateClaims) claim(item pendingBody) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hasStream(item.body) {
		return false
	}
	for _, prev := range c.items {
		if prev.response == item.response || coversBody(prev.body, item.body) {
			return false
		}
	}
	c.items = append(c.items, item)
	return true
}

// The address protects a mutable field only while Close runs. Keep the
// stream claim after Close so a report may transfer a different reader.
func (c *lateClaims) finishClaim(response *stdhttp.Response) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.items {
		if c.items[i].response == response {
			c.items[i].response = nil
			return
		}
	}
}

// Enclosing adapters share immutable snapshots and only synchronize newly
// discovered claims. No callback can modify another adapter's queue.
type closureSet struct {
	late      *lateClaims
	upload    io.ReadCloser
	pending   []pendingBody
	claimed   []io.ReadCloser
	bodies    []io.ReadCloser
	responses []*stdhttp.Response
	parent    *closureSet
	prior     statusResponses
	active    *deliveredBody
}

// A status returned by Close can lead through an opaque user lifetime
// back to the same Close method. Only the synchronous back edge can
// bypass Once. Unrelated callers must wait for the complete error.
type closeCaller struct{ id string }

func currentCaller() string {
	var buf [64]byte
	line := buf[:runtime.Stack(buf[:], false)]
	_, tail, ok := bytes.Cut(line, []byte("goroutine "))
	if !ok {
		return ""
	}
	id, _, ok := bytes.Cut(tail, []byte(" "))
	if !ok {
		return ""
	}
	return string(id)
}

func (b *deliveredBody) Close() error {
	if caller := b.recursive.Load(); caller != nil && caller.id != "" && caller.id == currentCaller() {
		return nil
	}
	return b.life.Close()
}

func (s *closureSet) activeReader(reader io.ReadCloser) bool {
	b, _ := uploadStream(reader).(*deliveredBody)
	if b == nil {
		return false
	}
	for ; s != nil; s = s.parent {
		if s.active == b {
			return true
		}
	}
	return false
}

func (s *closureSet) contains(response *stdhttp.Response) bool {
	for ; s != nil; s = s.parent {
		if (needsAddress(response.Body) && slices.Contains(s.responses, response)) || s.prior.released(response) ||
			slices.ContainsFunc(s.bodies, func(body io.ReadCloser) bool { return coversBody(body, response.Body) }) {
			return true
		}
	}
	return false
}

// The queue captures a raw body before invoking its Close. A wrapper
// discovered by that callback may own more work but cannot close the same
// reader again. A surrounding delivered body delegates to us, so only its
// direct raw claims count here.
func (s *closureSet) ownsReader(reader io.ReadCloser) bool {
	direct := func(body io.ReadCloser) bool {
		return delivery(body) == nil && wrapsBody(body, reader)
	}
	for ; s != nil; s = s.parent {
		if (s.active != nil && direct(s.active.ReadCloser)) ||
			slices.ContainsFunc(s.claimed, direct) || s.prior.released(&stdhttp.Response{Body: reader}) {
			return true
		}
	}
	return false
}

// A response owner takes priority over an upload even if scheduled later.
// Between uploads only the first owner closes the stream.
func (s *closureSet) ownsUpload(body io.ReadCloser) bool {
	for ; s != nil; s = s.parent {
		if (s.active != nil && wrapsBody(s.active, body)) ||
			nestedResponseOwns(s.upload, body) ||
			slices.ContainsFunc(
				s.pending,
				func(p pendingBody) bool { return wrapsBody(p.body, body) || nestedResponseOwns(p.body, body) },
			) ||
			s.prior.released(&stdhttp.Response{Body: body}) ||
			slices.ContainsFunc(s.claimed, func(b io.ReadCloser) bool { return coversBody(b, body) }) {
			return true
		}
	}
	return false
}

// A delivered response can itself be another transport's upload. Only
// response edges confer priority here, never the leaf upload alone.
func nestedResponseOwns(root, target io.ReadCloser) bool {
	b := delivery(root)
	if b == nil {
		return false
	}
	return wrapsBody(b.ReadCloser, target) || nestedResponseOwns(b.ReadCloser, target) ||
		nestedResponseOwns(b.upload, target)
}

func (q *cleanupQueue) scheduleUpload(wrapped *deliveredBody, life *routery.Lifetime) *routery.Lifetime {
	body := wrapped.upload
	if body == nil || life == nil {
		return life
	}
	if coversBody(wrapped.ReadCloser, body) || q.parent.ownsUpload(body) {
		markUpload(body)
		return nil
	}
	if q.parent == nil {
		return life
	}
	if delivery(body) == nil {
		q.parent.late.deferUpload(body, life)
		return nil
	}
	if !q.parent.late.claimUpload(body) {
		markUpload(body)
		return nil
	}
	return life
}

func (h *discardHistory) closed(body *deliveredBody, original, returned *stdhttp.Response) {
	if h == nil {
		return
	}
	h.completed(
		&completedError{
			cause:   nil,
			bodies:  []io.ReadCloser{body, identifiedReader(original, body.ReadCloser)},
			visited: []*stdhttp.Response{original, returned},
			prior:   statusResponses{history: nil, live: nil, discarded: nil, completed: nil},
		},
	)
}

// Reserve the innermost physical reader. All intervening client
// lifetimes still need their Close calls for timers and completion hooks.
func clientLeaf(reader io.ReadCloser) *ownedBody {
	var leaf *ownedBody
	for {
		next, ok := uploadStream(reader).(*ownedBody)
		if !ok {
			return leaf
		}
		leaf, reader = next, next.ReadCloser
	}
}

// A composite owner can close any of the client lifetimes before returning.
// Reserve their readers together while keeping each lifetime's own hooks.
func (q *cleanupQueue) prepareOwner(primary io.ReadCloser) {
	q.prepareLeaf(primary)
	q.inherit(primary)
	for _, item := range q.pending {
		leaf := clientLeaf(item.body)
		if leaf == nil {
			prepareClientUpload(item.body, q.upload)
			continue
		}
		if slices.Contains(q.prepared, leaf) {
			continue
		}
		if leaf != clientLeaf(primary) {
			q.prepareLeaf(item.body)
		}
		q.prepared = append(q.prepared, leaf)
	}
}

// A composite owner may close the upload before the queue gets to it.
// Follow response and upload wrappers, but leave the response's own
// client intact when the handler returned the upload itself.
func prepareClientUpload(reader, upload io.ReadCloser) {
	if upload == nil || wrapsBody(reader, upload) {
		return
	}
	if b := delivery(upload); b != nil {
		prepareClientUpload(reader, b.upload)
		prepareClientUpload(reader, b.ReadCloser)
		return
	}
	leaf := clientLeaf(upload)
	if leaf != nil && !wrapsBody(reader, leaf) && wrapsBody(reader, leaf.ReadCloser) {
		leaf.released.Store(true)
	}
}

// NewRouteHandler owns a lifetime with hooks even when its physical
// reader has been closed by another route. Suppress only the redundant
// reader call, leaving Lifetime.Close responsible for completion.
func (q *cleanupQueue) prepareLeaf(reader io.ReadCloser) {
	leaf := clientLeaf(reader)
	prepareClientUpload(reader, q.upload)
	if leaf == nil {
		return
	}
	raw := leaf.ReadCloser
	if (q.active != nil && uploadStream(raw) == q.active) ||
		slices.ContainsFunc(
			q.claimed,
			func(b io.ReadCloser) bool { return !equalBody(b, reader) && delivery(b) == nil && wrapsBody(b, raw) },
		) ||
		q.parent.activeReader(raw) ||
		q.responses.released(&stdhttp.Response{Body: raw}) ||
		(delivery(raw) == nil && (q.parent.ownsReader(raw) || !q.claims().claimReader(raw))) {
		leaf.released.Store(true)
	}
}

func (q *cleanupQueue) closeReader(owner *routery.Lifetime, reader io.ReadCloser) error {
	q.prepareLeaf(reader)
	if owner != nil {
		return owner.Close()
	}
	if q.parent.activeReader(reader) {
		return nil
	}
	if (q.parent != nil || q.late != nil) && delivery(reader) == nil &&
		(q.parent.ownsReader(reader) || !q.claims().claimReader(reader)) {
		return nil
	}
	return reader.Close()
}

func closeDelivered(
	owner, requestLife *routery.Lifetime,
	wrapped *deliveredBody,
	original, returned *stdhttp.Response,
	history []func(*stdhttp.Response) bool, parent *discardHistory,
) error {
	var queue cleanupQueue
	queue.responses.history = history
	var err error
	upload := wrapped.upload
	// Process a cached upload error even when the response also fails.
	var early error
	if requestLife != nil && queue.responses.released(&stdhttp.Response{Body: upload}) {
		early = requestLife.Close()
		requestLife = nil
	}
	queue.parent = wrapped.parent.Load()
	queue.rememberUpload(upload, requestLife)
	requestLife = queue.scheduleUpload(wrapped, requestLife)
	nested := early != nil || delivery(wrapped.ReadCloser) != nil || delivery(upload) != nil ||
		clientLeaf(upload) != nil
	if !nested {
		err = queue.closeReader(owner, wrapped.ReadCloser)
		if err == nil {
			err = requestLife.Close()
			if err != nil {
				queue.claimed = append(queue.claimed, upload)
			}
			requestLife = nil
		}
		if err == nil {
			parent.closed(wrapped, original, returned)
			return nil
		}
	}
	if delivery(wrapped.ReadCloser) == nil {
		queue.claimed = append(queue.claimed, wrapped.ReadCloser)
	}
	queue.active = wrapped
	queue.seen = []io.ReadCloser{wrapped, identifiedReader(original, wrapped.ReadCloser), upload}
	queue.visited = []*stdhttp.Response{original, returned}
	queue.upload = upload
	if nested {
		if queue.parent == nil {
			queue.claims().reserveExplicit(wrapped)
		}
		queue.enqueueEarly(early)
		err = queue.closePrimary(owner, wrapped.ReadCloser)
	}
	if failure := queue.finish(err, requestLife, early); failure != nil {
		parent.completed(failure)
		return failure
	}
	parent.closed(wrapped, original, returned)
	return nil
}

// closeAbandonedHTTPResult never drains a body. Snapshot every response before
// invoking callbacks, which may clear the original fields.
func closeAbandonedHTTPResult(result routery.BasicRouteResult[*stdhttp.Response], err, terminal, early error,
	requestLife *routery.Lifetime, upload io.ReadCloser, prior statusResponses) *completedError {
	var queue cleanupQueue
	queue.responses = prior
	queue.rememberUpload(upload, requestLife)
	queue.upload = upload
	queue.seen = []io.ReadCloser{upload}
	queue.responses.live = []responseRef{{response: result.Payload, snapshot: nil}}
	queue.responses.collect(err)
	owner := result.Lifetime
	if queue.responses.retained(owner) {
		owner = nil
		queue.responses.live[0] = responseRef{response: nil, snapshot: nil}
	}
	primary := queue.enqueue(owner != nil)
	queue.enqueueEarly(early)
	if early != nil {
		terminal = errors.Join(terminal, early)
	}
	if owner != nil {
		queue.prepareOwner(primary)
	}
	if upload != nil && coversBody(primary, upload) {
		markUpload(upload)
		requestLife = nil
	}
	return queue.finish(queue.closeOwner(owner), requestLife, terminal)
}

// Upload errors cannot supply the handler's primary response. Capture
// their bodies separately before a callback can clear the original fields.
func (q *cleanupQueue) enqueueEarly(early error) {
	if early != nil {
		q.responses.collect(early)
		q.enqueue(false)
	}
}

func (q *cleanupQueue) closePrimary(owner *routery.Lifetime, reader io.ReadCloser) error {
	if owner != nil {
		q.prepareOwner(reader)
		return q.closeOwner(owner)
	}
	q.inherit(reader)
	return q.closeReader(nil, reader)
}

// A user lifetime may close additional delivered responses before returning.
// Share a preview for those callbacks, then allow the normal queue to pass
// the updated diagnostics to anything the callback left open.
func (q *cleanupQueue) closeOwner(owner *routery.Lifetime) error {
	if owner == nil {
		return nil
	}
	q.claims()
	preview := *q
	preview.claimed = slices.Clone(q.claimed)
	for _, item := range q.pending {
		if b := delivery(item.body); b != nil && b.parent.Load() == nil {
			link := preview.inherit(item.body)
			if link != nil {
				defer b.parent.CompareAndSwap(link, nil)
			}
		}
	}
	return owner.Close()
}

type cleanupQueue struct {
	prepared  []*ownedBody
	late      *lateClaims
	claimed   []io.ReadCloser
	responses statusResponses
	seen      []io.ReadCloser
	pending   []pendingBody
	upload    io.ReadCloser
	visited   []*stdhttp.Response

	active *deliveredBody
	parent *closureSet
}

type pendingBody struct {
	response *stdhttp.Response
	body     io.ReadCloser
}

// A nil request lifetime with a non-nil upload means the stream was
// transferred or already closed before the queue was built.
func (q *cleanupQueue) rememberUpload(upload io.ReadCloser, life *routery.Lifetime) {
	if upload != nil && life == nil {
		q.claimed = append(q.claimed, upload)
	}
}

func delivery(body io.ReadCloser) *deliveredBody {
	for {
		switch b := body.(type) {
		case *deliveredBody:
			return b
		case *uploadBody:
			body = b.ReadCloser
		case *ownedBody:
			body = b.ReadCloser
		default:
			return nil
		}
	}
}

func (q *cleanupQueue) claims() *lateClaims {
	if q.parent != nil {
		return q.parent.late
	}
	if q.late == nil {
		q.late = new(lateClaims)
	}
	return q.late
}

//nolint:bodyclose // Copies identities only. The enclosing queue owns all these responses.
func (q *cleanupQueue) inherit(body io.ReadCloser) *closureSet {
	var link *closureSet
	if b := delivery(body); b != nil {
		link = &closureSet{
			late:      q.claims(),
			upload:    q.upload,
			pending:   slices.Clone(q.pending),
			claimed:   slices.Clone(q.claimed),
			bodies:    slices.Clone(q.seen),
			responses: slices.Clone(q.visited),
			parent:    q.parent,
			active:    q.active,
			prior: statusResponses{
				history:   q.responses.history,
				live:      nil,
				discarded: slices.Clone(q.responses.discarded),
				completed: slices.Clone(q.responses.completed),
			},
		}
		if !b.parent.CompareAndSwap(nil, link) {
			link = nil
		}
	}
	if body != nil {
		q.claimed = append(q.claimed, body)
	}
	return link
}

func (q *cleanupQueue) skip(response *stdhttp.Response) bool {
	return response == nil || slices.Contains(q.visited, response) || q.parent.contains(response) ||
		q.responses.released(response)
}

// A stale wrapper can still have independent cleanup. Its reader
// cannot consume the next live response's owner.
func (q *cleanupQueue) liveOwner(response *stdhttp.Response) bool {
	if !q.responses.unavailable(response) {
		return true
	}
	if leaf := clientLeaf(
		response.Body,
	); leaf != nil &&
		q.responses.released(&stdhttp.Response{Body: leaf.ReadCloser}) {
		leaf.released.Store(true)
	}
	return false
}

// Reserve readers with an explicit user owner before automatic wrappers
// run. An owner may perform other cleanup and cannot be skipped. The
// caller holds c.mu and the whole batch is queued before the first Close.
func (c *lateClaims) reserveExplicit(reader io.ReadCloser) {
	for b := delivery(reader); b != nil; b = delivery(b.ReadCloser) {
		c.reserveExplicit(b.upload)
		if b.explicit && delivery(b.ReadCloser) == nil {
			if clientLeaf(b.ReadCloser) == nil && !c.hasStream(b.ReadCloser) {
				c.streams = append(c.streams, b.ReadCloser)
			}
			return
		}
	}
}

// An opaque reader has no stable identity of its own. Bind its type to
// the response at capture time. A later assignment to Body cannot change
// this identity. The wrapper stays inside cleanup and never reaches callers.
type opaqueReader struct {
	io.ReadCloser

	response *stdhttp.Response
}

func identifiedReader(response *stdhttp.Response, body io.ReadCloser) io.ReadCloser {
	if equalBody(body, body) {
		return body
	}
	return &opaqueReader{ReadCloser: body, response: response}
}

// History checks must use the captured stream, even when it is opaque.
func (q *cleanupQueue) responseKey(ref responseRef) *stdhttp.Response {
	if ref.response == nil {
		return nil
	}
	visited := slices.Contains(q.visited, ref.response)
	body := ref.reader()
	if !visited && ref.snapshot == nil && equalBody(body, body) {
		return ref.response
	}
	if body == nil || body == stdhttp.NoBody || isNoopCloser(body) {
		return nil
	}
	if !visited {
		q.visited = append(q.visited, ref.response)
	}
	return &stdhttp.Response{Body: identifiedReader(ref.response, body)}
}

// The lifetime owns the first live response even when its body is nil.
//
//nolint:bodyclose // The canonical owner and finish close the recorded bodies.
func (q *cleanupQueue) enqueue(canonical bool) io.ReadCloser {
	// A sibling may clear Body as soon as it claims the response.
	claims := q.claims()
	claims.mu.Lock()
	defer claims.mu.Unlock()
	claims.reserveExplicit(q.upload)
	var primary io.ReadCloser
	for _, ref := range q.responses.live {
		if ref.snapshot == nil &&
			slices.ContainsFunc(claims.items, func(item pendingBody) bool { return item.response == ref.response }) {
			continue
		}
		response := q.responseKey(ref)
		if q.skip(response) {
			continue
		}
		body := response.Body
		q.visited = append(q.visited, response)
		owned := canonical && q.liveOwner(response)
		if owned {
			primary = body
			canonical = false
		}
		if body == nil ||
			slices.ContainsFunc(q.seen, func(previous io.ReadCloser) bool { return coversBody(previous, body) }) {
			continue
		}
		claims.reserveExplicit(body)
		// A newly discovered wrapper supersedes a pending raw alias.
		q.pending = slices.DeleteFunc(q.pending, func(inner pendingBody) bool { return coversBody(body, inner.body) })
		q.seen = append(q.seen, body)
		if !owned {
			q.pending = append(q.pending, pendingBody{response: response, body: body})
		}
	}
	q.responses.live = nil
	return primary
}

func (q *cleanupQueue) closePending(item pendingBody) error {
	// A previous Close may have reported a discard and reassigned Body.
	// Check the captured reader independently of that mutable field.
	if !q.claims().claim(item) {
		return nil
	}
	defer q.claims().finishClaim(item.response)
	if q.responses.released(&stdhttp.Response{Body: item.body}) {
		return nil
	}
	if q.upload != nil && coversBody(item.body, q.upload) {
		markUpload(q.upload)
		q.upload = nil
	}
	if !slices.Contains(q.prepared, clientLeaf(item.body)) {
		q.prepareLeaf(item.body)
	}
	q.inherit(item.body)
	if q.active != nil && coversBody(item.body, q.active) {
		q.active.recursive.Store(&closeCaller{id: currentCaller()})
		defer q.active.recursive.Store(nil)
	}
	return item.body.Close()
}

func (q *cleanupQueue) collectReports() {
	reports := q.late.takeReports()
	if len(reports) == 0 {
		return
	}
	for _, cause := range reports {
		q.responses.collect(cause)
	}
	q.enqueue(false)
}

func (q *cleanupQueue) observe(err, joined error) error {
	if err != nil {
		joined = errors.Join(joined, err)
		if q.parent != nil {
			q.parent.late.report(err)
		} else {
			q.responses.collect(err)
			q.enqueue(false)
		}
	}
	if q.parent == nil && q.late != nil {
		q.collectReports()
	}
	return joined
}

// Close may itself return statuses. Process them iteratively and remember all
// scheduled bodies, including the original stream and the independent upload.
func (q *cleanupQueue) finish(err error, requestLife *routery.Lifetime, joined error) *completedError {
	for {
		joined = q.observe(err, joined)
		switch {
		case len(q.pending) > 0:
			item := q.pending[0]
			q.pending = q.pending[1:]
			err = q.closePending(item)
		case requestLife != nil && q.upload != nil && !q.responses.released(&stdhttp.Response{Body: q.upload}):
			q.prepareLeaf(q.upload)
			q.inherit(q.upload)
			err = requestLife.Close()
			requestLife = nil
		default:
			if q.parent == nil && q.late != nil {
				if item := q.late.nextUpload(); item.life != nil {
					q.prepareLeaf(item.body)
					err = item.life.Close()
					continue
				}
			}
			if joined == nil {
				return nil
			}
			return &completedError{cause: errors.Join(joined), bodies: q.seen, visited: q.visited, prior: q.responses}
		}
	}
}

// completedError carries cleanup identity through nested HTTP adapters.
type completedError struct {
	cause   error
	bodies  []io.ReadCloser
	visited []*stdhttp.Response
	prior   statusResponses
}

func (e *completedError) Error() string { return e.cause.Error() }
func (e *completedError) Unwrap() error { return e.cause }

// coversBody is directional. An outer owner closes its inner stream, but
// closing the raw stream cannot release a wrapping lifetime or its bulkhead.
func coversBody(owner, target io.ReadCloser) bool {
	return reachesBody(owner, target, true)
}

// Only the direct response chain can re-enter an active response owner.
// An upload edge can be skipped separately without losing the response slot.
func wrapsBody(owner, target io.ReadCloser) bool {
	return reachesBody(owner, target, false)
}

func reachesBody(owner, target io.ReadCloser, includeUpload bool) bool {
	target = uploadStream(target)
	// Empty markers have no resource identity. A response address or its
	// delivered wrapper can still identify the lifetime of a HEAD/204.
	if target == stdhttp.NoBody || isNoopCloser(target) {
		return false
	}
	for {
		owner = uploadStream(owner)
		if delivered, yes := owner.(*deliveredBody); yes {
			if delivered == target ||
				(includeUpload && delivered.upload != nil && coversBody(delivered.upload, target)) {
				return true
			}
			owner = &delivered.ownedBody
		}
		wrapped, ok := owner.(*ownedBody)
		if !ok || wrapped == nil {
			return equalBody(owner, target)
		}
		if wrapped == target || (wrapped.timed != nil && equalBody(wrapped.timed.outer, target)) {
			return true
		}
		if wrapped.ReadCloser == stdhttp.NoBody {
			return false
		}
		owner = wrapped.ReadCloser
	}
}

// NopCloser forwards reads, but never owns its underlying reader. The
// standard library uses separate forms with and without WriterTo.
func isNoopCloser(body io.ReadCloser) bool {
	t := reflect.TypeOf(body)
	return t == reflect.TypeOf(io.NopCloser(stdhttp.NoBody)) || t == reflect.TypeOf(io.NopCloser(nil))
}

func equalBody(a, b io.ReadCloser) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if first, ok := a.(*opaqueReader); ok {
		second, same := b.(*opaqueReader)
		return same && first.response == second.response &&
			reflect.TypeOf(first.ReadCloser) == reflect.TypeOf(second.ReadCloser)
	}
	left, right := reflect.ValueOf(a), reflect.ValueOf(b)
	if left.Type() != right.Type() {
		return false
	}
	if left.Comparable() && right.Comparable() {
		return a == b
	}
	switch {
	case left.Kind() == reflect.Map:
		return left.Pointer() == right.Pointer()
	case left.Kind() == reflect.Slice:
		return left.Len() == right.Len() && left.Cap() == right.Cap() && left.Pointer() == right.Pointer()
	default:
		// Value equality cannot establish ownership of two independent resources.
		return false
	}
}

// Register before handlers can discard a result, even when middleware runs
// before construction of the reverse adapter.
//
//nolint:gochecknoinits // Only the stateless HTTP snapshot function is registered.
func init() { ownership.Register(snapshotResponses) }

func snapshotResponses(
	request any,
	payload *stdhttp.Response,
	cause error,
	owner any,
) (func(*stdhttp.Response) bool, func() error) {
	responses := statusResponses{
		history:   nil,
		live:      []responseRef{{response: payload, snapshot: nil}},
		discarded: nil,
		completed: nil,
	}
	responses.collect(cause)
	if responses.retained(owner) {
		return nil, nil
	}
	var bodies []io.ReadCloser
	for _, ref := range responses.live {
		if ref.response != nil && ref.reader() != nil {
			bodies = append(bodies, identifiedReader(ref.response, ref.reader()))
		}
	}
	match := func(response *stdhttp.Response) bool {
		if response == nil {
			return false
		}
		return responses.released(response) ||
			(owner != nil && (matchesDiscardedAddress(responses.live, response) ||
				slices.ContainsFunc(bodies, func(body io.ReadCloser) bool { return coversBody(body, response.Body) })))
	}
	if req, ok := request.(*stdhttp.Request); ok && req != nil {
		if owner != nil {
			markDiscardedUpload(req.Body, bodies)
		}
		if history, ok := req.Context().Value(historyKey{}).(*discardHistory); ok {
			return match, history.record(match, owner != nil, responses, req.Body)
		}
	}
	return match, nil
}

// Cleared fields and empty markers still need the original address.
// For identifiable readers the captured stream determines ownership.
func needsAddress(body io.ReadCloser) bool {
	return body == nil || body == stdhttp.NoBody || isNoopCloser(body)
}

func matchesDiscardedAddress(refs []responseRef, response *stdhttp.Response) bool {
	return needsAddress(response.Body) &&
		slices.ContainsFunc(refs, func(ref responseRef) bool { return ref.response == response })
}

// Snapshot only when a status crosses an intermediate cleanup. Ordinary
// responses are read under the queue lock. Both use the original address.
type responseRef struct {
	response *stdhttp.Response
	snapshot *io.ReadCloser
}

func (ref responseRef) reader() io.ReadCloser {
	if ref.snapshot != nil {
		return *ref.snapshot
	}
	return ref.response.Body
}

// A middleware may join the same diagnostic before or after the discarded branch.
type statusResponses struct {
	history   []func(*stdhttp.Response) bool
	live      []responseRef
	discarded []*ownership.DiscardedError[*stdhttp.Response]
	completed []*completedError
}

func (s *statusResponses) retained(owner any) bool {
	return slices.ContainsFunc(
		s.discarded,
		func(d *ownership.DiscardedError[*stdhttp.Response]) bool { return d.Retained(owner) },
	)
}

func (s *statusResponses) alreadyClosed(body io.ReadCloser) bool {
	if body == nil {
		return false
	}
	for _, done := range s.completed {
		if slices.ContainsFunc(done.bodies, func(previous io.ReadCloser) bool { return coversBody(previous, body) }) ||
			done.prior.alreadyClosed(body) {
			return true
		}
	}
	return false
}

// The reader must still be usable for delivery. A wrapper with a closed
// reader can nevertheless have an independent upload to clean up.
func (s *statusResponses) unavailable(response *stdhttp.Response) bool {
	if s.released(response) {
		return true
	}
	if response == nil {
		return false
	}
	for reader := response.Body; ; {
		switch body := reader.(type) {
		case *deliveredBody:
			reader = body.ReadCloser
		case *ownedBody:
			reader = body.ReadCloser
		case *uploadBody:
			// The wrapper records its own Close even when its underlying
			// reader cannot be compared to the upload in the history.
			if body.closed.Load() {
				return true
			}
			reader = body.ReadCloser
		default:
			return false
		}
		if s.released(&stdhttp.Response{Body: reader}) {
			return true
		}
	}
}

func (s *statusResponses) released(response *stdhttp.Response) bool {
	if response == nil || (len(s.history) == 0 && len(s.completed) == 0 && len(s.discarded) == 0) {
		return false
	}
	if !equalBody(response.Body, response.Body) {
		response = &stdhttp.Response{Body: identifiedReader(response, response.Body)}
	}
	if s.alreadyClosed(response.Body) ||
		slices.ContainsFunc(s.history, func(released func(*stdhttp.Response) bool) bool { return released(response) }) {
		return true
	}
	for _, done := range s.completed {
		if (needsAddress(response.Body) && slices.Contains(done.visited, response)) || done.prior.released(response) {
			return true
		}
	}
	return slices.ContainsFunc(
		s.discarded,
		func(d *ownership.DiscardedError[*stdhttp.Response]) bool { return d.Matches(response) },
	)
}

//nolint:bodyclose,errorlint // Traverse exact branches, with cleanup in closeAbandonedHTTPResult.
func (s *statusResponses) collect(err error) {
	switch wrapper := err.(type) {
	case *uploadCloseError:
		s.live = append(s.live, wrapper.responses.live...)
		s.completed = append(s.completed, wrapper.responses.completed...)
		s.discarded = append(s.discarded, wrapper.responses.discarded...)
	case *StatusError:
		if wrapper != nil && wrapper.Response != nil {
			s.live = append(s.live, responseRef{response: wrapper.Response, snapshot: nil})
		}
	case *completedError:
		s.completed = append(s.completed, wrapper)
	case *ownership.DiscardedError[*stdhttp.Response]:
		s.discarded = append(s.discarded, wrapper)
		s.collect(wrapper.Cleanup())
	case interface{ Unwrap() []error }:
		for _, cause := range wrapper.Unwrap() {
			s.collect(cause)
		}
	case interface{ Unwrap() error }:
		s.collect(wrapper.Unwrap())
	}
}

// Mark all enclosing uploads before cleanup can clear response fields.
func markDiscardedUpload(body io.ReadCloser, bodies []io.ReadCloser) {
	if _, ok := body.(*uploadBody); !ok || !slices.ContainsFunc(bodies, func(b io.ReadCloser) bool {
		return coversBody(b, body)
	}) {
		return
	}
	markUpload(body)
}

func markUpload(body io.ReadCloser) {
	for {
		upload, ok := body.(*uploadBody)
		if !ok {
			return
		}
		upload.discarded.Store(true)
		body = upload.ReadCloser
	}
}

// The request clone carries cleanup history across successful fallthrough,
// even when it has no upload. Detach the history when dispatch returns.
type historyKey struct{}
type discardHistory struct {
	readers []io.ReadCloser
	parent  *discardHistory
	mu      sync.Mutex
	matches []func(*stdhttp.Response) bool
	done    bool
}

// Composite lifetimes can close several clients before their individual
// response queues run. Coordinate the physical close at the call root.
func (h *discardHistory) claimClient(reader io.ReadCloser) bool {
	if h == nil || reader == stdhttp.NoBody || isNoopCloser(reader) {
		return true
	}
	for h.parent != nil {
		h = h.parent
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if slices.ContainsFunc(h.readers, func(previous io.ReadCloser) bool { return equalBody(previous, reader) }) {
		return false
	}
	h.readers = append(h.readers, reader)
	return true
}

// A nested dispatch starts with the parent's completed cleanup. Siblings
// share no mutable slices, and only new predicates are merged on return.
//
//nolint:bodyclose // The slice holds predicates, not responses.
func (h *discardHistory) fork() *discardHistory {
	child := new(discardHistory)
	child.parent = h
	if h != nil {
		h.mu.Lock()
		child.matches = slices.Clone(h.matches)
		h.mu.Unlock()
	}
	return child
}

//nolint:bodyclose // Only predicates are copied. The executor closes the discarded result.
func (h *discardHistory) record(
	match func(*stdhttp.Response) bool,
	owned bool,
	responses statusResponses,
	upload io.ReadCloser,
) func() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done {
		return nil
	}
	var finish func() error
	if owned {
		var queue cleanupQueue
		queue.responses = responses
		queue.upload = upload
		queue.responses.history = slices.Clone(h.matches)
		primary := queue.enqueue(true)
		queue.prepareOwner(primary)
		for len(queue.pending) > 0 {
			item := queue.pending[0]
			queue.pending = queue.pending[1:]
			queue.inherit(item.body)
		}
		if len(queue.visited) > 1 || delivery(primary) != nil {
			finish = func() error {
				if failure := queue.finish(nil, nil, nil); failure != nil {
					h.completed(failure)
					return failure
				}
				h.completed(
					&completedError{cause: nil, bodies: queue.seen, visited: queue.visited, prior: queue.responses},
				)
				return nil
			}
		}
	}
	h.matches = append(h.matches, match)
	return finish
}

//nolint:bodyclose // A nested operation transfers only identity predicates.
func (h *discardHistory) merge(matches []func(*stdhttp.Response) bool) {
	if len(matches) == 0 {
		return
	}
	// A forwarding transport may have returned its response already. Carry
	// the final close to the nearest handler still processing this operation.
	for ; h != nil; h = h.parent {
		h.mu.Lock()
		if !h.done {
			h.matches = append(h.matches, matches...)
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()
	}
}

// A rejected child has no response to transfer. Preserve the completed
// cleanup even if its caller extracts a single status or handles the error.
func (h *discardHistory) completed(done *completedError) {
	if h == nil {
		return
	}
	// Both inherited and local predicates have already reached the parent
	// via merge. Never carry them back through an error or a Close callback.
	done.prior.history = nil
	var responses statusResponses
	responses.completed = []*completedError{done}
	h.merge([]func(*stdhttp.Response) bool{responses.released})
}

func (h *discardHistory) take() statusResponses {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.done = true
	var prior statusResponses
	prior.history = h.matches
	h.matches = nil
	return prior
}
