package routerymongo_test

import (
	"context"
	"errors"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/skosovsky/routery"
	routerymongo "github.com/skosovsky/routery/ext/mongo"
)

type noopFind struct{}

func (noopFind) Find(
	ctx context.Context,
	filter any,
	opts ...options.Lister[options.FindOptions],
) (*mongo.Cursor, error) {
	_ = ctx
	_ = filter
	_ = opts
	return nil, errors.New("noop")
}

func ExampleNewFindRouteHandler_withRetryIf() {
	base := routerymongo.NewFindRouteHandler(noopFind{})
	handler := routery.ApplyRoute(
		base,
		routery.RetryIf[routerymongo.FindRequest, routery.BasicKind, routery.BasicReason, *mongo.Cursor](
			2,
			0,
			routerymongo.RetryPolicy[routerymongo.FindRequest](nil),
		),
	)
	outcome, err := routery.InvokeRouteHandler(
		context.Background(),
		routerymongo.FindRequest{Filter: map[string]any{}},
		handler,
	)
	fmt.Println(err != nil, outcome.HasPayload)
	// Output: true false
}

// Disable the driver's retries when the host owns the retry budget.
func ExampleRetryPolicy_singleAttempt() {
	opts := options.Client().SetRetryReads(false).SetRetryWrites(false)
	retry := routerymongo.RetryPolicy[routerymongo.FindRequest](nil)
	fmt.Println(
		*opts.RetryReads,
		*opts.RetryWrites,
		retry(context.Background(), routerymongo.FindRequest{}, mongo.ErrClientDisconnected),
	)
	// Output: false false false
}
