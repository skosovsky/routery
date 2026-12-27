package routerys3

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"

	"github.com/skosovsky/routery"
)

type versionsPeer struct{ calls int }

func (p *versionsPeer) Do(req *http.Request) (*http.Response, error) {
	p.calls++
	if req.Method != http.MethodGet || !req.URL.Query().Has("versions") || req.Header.Get("Authorization") == "" {
		return nil, errors.New("expected signed list request")
	}
	const body = `<ListVersionsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
 <Version><Key>A</Key><VersionId>v1</VersionId></Version>
 <DeleteMarker><Key>B</Key><VersionId>d2</VersionId></DeleteMarker>
 <Version><Key>C</Key><VersionId>v3</VersionId></Version>
 <DeleteMarker><Key>D</Key><VersionId>d4</VersionId></DeleteMarker>
 </ListVersionsResult>`
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/xml"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func TestInterleavedVersions(t *testing.T) {
	t.Parallel()
	// Arrange.
	peer := &versionsPeer{}
	client := s3.New(s3.Options{
		Region: "us-east-1", HTTPClient: peer, Retryer: aws.NopRetryer{},
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "fixture", SecretAccessKey: "fixture"}, nil
		}),
	})
	// Act.
	result, err := client.ListObjectVersions(t.Context(), &s3.ListObjectVersionsInput{Bucket: aws.String("fixture")})
	// Assert.
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("HTTP calls=%d versions=%d markers=%d", peer.calls, len(result.Versions), len(result.DeleteMarkers))
	if peer.calls != 1 || len(result.Versions) != 2 || len(result.DeleteMarkers) != 2 {
		t.Fatal("incomplete list or extra send")
	}
	for i, v := range result.Versions {
		if aws.ToString(v.Key) != []string{"A", "C"}[i] || aws.ToString(v.VersionId) != []string{"v1", "v3"}[i] {
			t.Errorf("version %d: %v", i, v)
		}
	}
	for i, m := range result.DeleteMarkers {
		if aws.ToString(m.Key) != []string{"B", "D"}[i] || aws.ToString(m.VersionId) != []string{"d2", "d4"}[i] {
			t.Errorf("marker %d: %v", i, m)
		}
	}
}

type brokenDownload struct{ calls, closes int }

func (d *brokenDownload) GetObject(
	context.Context,
	*s3.GetObjectInput,
	...func(*s3.Options),
) (*s3.GetObjectOutput, error) {
	d.calls++
	return &s3.GetObjectOutput{Body: d}, nil
}
func (*brokenDownload) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (d *brokenDownload) Close() error           { d.closes++; return nil }

func TestInterruptedDownload(t *testing.T) {
	t.Parallel()
	// Arrange.
	api := &brokenDownload{}
	predicates := 0
	retry := routery.RetryIf[*s3.GetObjectInput, routery.BasicKind, routery.BasicReason, *s3.GetObjectOutput](
		3,
		0,
		func(context.Context, *s3.GetObjectInput, error) bool { predicates++; return true },
	)
	limit := routery.Bulkhead[*s3.GetObjectInput, routery.BasicKind, routery.BasicReason, *s3.GetObjectOutput](1)
	handler := limit(retry(NewGetObjectRouteHandler(api)))
	get := func() (routery.BasicRouteResult[*s3.GetObjectOutput], error) {
		return routery.InvokeRouteHandler(t.Context(), &s3.GetObjectInput{}, handler)
	}
	// Act.
	first, err := get()
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := io.ReadAll(first.Payload.Body)
	_, busy := get()
	closeErr := errors.Join(first.Payload.Body.Close(), first.Lifetime.Close())
	// Assert.
	if !errors.Is(readErr, io.ErrUnexpectedEOF) || !errors.Is(busy, routery.ErrBulkheadFull) || closeErr != nil ||
		api.calls != 1 ||
		api.closes != 1 ||
		predicates != 0 {
		t.Fatalf(
			"read=%v busy=%v close=%v calls=%d closes=%d predicates=%d",
			readErr,
			busy,
			closeErr,
			api.calls,
			api.closes,
			predicates,
		)
	}
	next, err := get()
	if err != nil {
		t.Fatal(err)
	}
	if err = next.Lifetime.Close(); err != nil || api.calls != 2 || api.closes != 2 {
		t.Fatal("slot not reusable")
	}
}

func TestPreparedPutNeedsEvidence(t *testing.T) {
	t.Parallel()
	// Arrange.
	req, err := PreparePutRequest(t.Context(), &s3.PutObjectInput{Body: strings.NewReader("payload")}, 10)
	if err != nil {
		t.Fatal(err)
	}
	api := &uploadFixture{fail: &smithy.GenericAPIError{Code: "SlowDown"}}
	retry := routery.RetryIf[PutRequest, routery.BasicKind, routery.BasicReason, *s3.PutObjectOutput](
		3,
		0,
		RetryPolicy[PutRequest](nil),
	)
	// Act.
	_, err = routery.InvokeRouteHandler(t.Context(), req, retry(NewPutObjectRouteHandler(api)))
	// Assert.
	if !IsTransientError(err) || !errors.Is(err, api.fail) || len(api.uploads) != 1 || api.uploads[0] != "payload" {
		t.Fatalf("uploads=%v err=%v", api.uploads, err)
	}
}

type lostPutPeer struct {
	bodies []string
}

func (p *lostPutPeer) Do(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	p.bodies = append(p.bodies, string(body))
	return nil, io.ErrUnexpectedEOF
}

func TestSDKLostPut(t *testing.T) {
	t.Parallel()
	// Arrange.
	peer := &lostPutPeer{}
	client := s3.New(s3.Options{
		Region: "us-east-1", HTTPClient: peer, Retryer: aws.NopRetryer{}, Credentials: aws.AnonymousCredentials{},
	})
	req, err := PreparePutRequest(t.Context(), &s3.PutObjectInput{
		Bucket: aws.String("fixture"), Key: aws.String("key"), Body: strings.NewReader("payload"),
	}, 10)
	if err != nil {
		t.Fatal(err)
	}
	retry := routery.RetryIf[PutRequest, routery.BasicKind, routery.BasicReason, *s3.PutObjectOutput](
		3,
		0,
		RetryPolicy[PutRequest](nil),
	)
	handler := retry(NewPutObjectRouteHandler(client))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// Act.
	_, stopped := routery.InvokeRouteHandler(ctx, req, handler)
	canceledCalls := len(peer.bodies)
	_, lost := routery.InvokeRouteHandler(t.Context(), req, handler)
	// Assert.
	if !errors.Is(stopped, context.Canceled) || canceledCalls != 0 || !errors.Is(lost, io.ErrUnexpectedEOF) ||
		len(peer.bodies) != 1 ||
		peer.bodies[0] != "payload" {
		t.Fatalf("cancel=%v sends=%d lost=%v bodies=%q", stopped, canceledCalls, lost, peer.bodies)
	}
}
