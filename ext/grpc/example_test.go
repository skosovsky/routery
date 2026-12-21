package routerygrpc_test

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/skosovsky/routery"
	routerygrpc "github.com/skosovsky/routery/ext/grpc"
)

func ExampleNewUnaryRouteHandler_withRetryIf() {
	base := routerygrpc.NewUnaryRouteHandler(func(_ context.Context, x int) (int, error) {
		if x < 0 {
			return 0, errors.New("negative")
		}
		return x * 2, nil
	})

	retry := routery.RetryIf[
		int,
		routery.BasicKind,
		routery.BasicReason,
		int,
	](2, 0, func(context.Context, int, error) bool { return false })
	handler := routery.ApplyRoute(base, retry)

	outcome, err := routery.InvokeRouteHandler(context.Background(), 21, handler)
	if err != nil {
		fmt.Println("err", err)
		return
	}
	if !outcome.HasPayload {
		fmt.Println("no payload")
		return
	}
	fmt.Println(outcome.Payload)
	// Output: 42
}

// WithDisableRetry leaves transparent retries enabled. The interceptor
// controls stream creation only. Receive failures belong to the caller.
func ExampleRetryStreamInterceptor() {
	options := []grpc.DialOption{
		grpc.WithDisableRetry(),
		grpc.WithStreamInterceptor(routerygrpc.RetryStreamInterceptor(routerygrpc.InterceptorOptions{Attempts: 1})),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	}
	// This local example does not dial until an RPC starts.
	conn, err := grpc.NewClient("passthrough:///127.0.0.1:0", options...)
	if err != nil {
		panic(err)
	}
	fmt.Println(conn.Close())
	// Output: <nil>
}
