package routerys3_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/skosovsky/routery"
	routerys3 "github.com/skosovsky/routery/ext/s3"
)

type localUpload struct{ sends int }

func (p *localUpload) Do(req *http.Request) (*http.Response, error) {
	p.sends++
	defer req.Body.Close()
	if _, err := io.Copy(io.Discard, req.Body); err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header), Request: req}, nil
}

func ExampleNewPutObjectRouteHandler_withRetryIf() {
	peer := &localUpload{}
	client := s3.New(s3.Options{
		Region: "us-east-1", HTTPClient: peer, Retryer: aws.NopRetryer{},
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "fixture", SecretAccessKey: "fixture"}, nil
		}),
	})
	ctx := context.Background()
	request, err := routerys3.PreparePutRequest(ctx, &s3.PutObjectInput{
		Bucket: aws.String("example-bucket"), Key: aws.String("report"), Body: strings.NewReader("content"),
	}, 1024)
	if err != nil {
		panic(err)
	}
	// Reproducible bytes alone do not authorize a second write.
	handler := routery.ApplyRoute(routerys3.NewPutObjectRouteHandler(client),
		routery.RetryIf[routerys3.PutRequest, routery.BasicKind, routery.BasicReason, *s3.PutObjectOutput](
			2, 0, routerys3.RetryPolicy[routerys3.PutRequest](nil)))
	outcome, err := routery.InvokeRouteHandler(ctx, request, handler)
	if err != nil {
		panic(err)
	}
	fmt.Println(outcome.HasPayload, peer.sends)
	// Output: true 1
}
