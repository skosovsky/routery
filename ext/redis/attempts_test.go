package routeryredis

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/redis/go-redis/v9"

	"github.com/skosovsky/routery"
)

func TestCommandFailureOwnership(t *testing.T) {
	t.Parallel()
	for _, cause := range []error{
		context.Canceled, io.ErrUnexpectedEOF, io.EOF,
		errors.Join(redis.Nil, context.Canceled),
		errors.Join(redis.Nil, io.ErrUnexpectedEOF),
	} {
		t.Run(cause.Error(), func(t *testing.T) {
			t.Parallel()
			// Arrange. A command handle reports its own failure after invocation.
			calls := 0
			base := NewStringRouteHandler(func(ctx context.Context, key string) (redis.Cmder, error) {
				calls++
				cmd := redis.NewStringCmd(ctx, "GET", key)
				cmd.SetErr(cause)
				return cmd, nil
			})
			retry := routery.RetryIf[string, routery.BasicKind, routery.BasicReason, string](
				3,
				0,
				RetryPolicy[string](nil),
			)
			// Act.
			result, err := routery.InvokeRouteHandler(t.Context(), "key", retry(base))
			// Assert.
			if !errors.Is(err, cause) || calls != 1 || result.HasPayload {
				t.Fatalf("calls=%d payload=%t err=%v", calls, result.HasPayload, err)
			}
		})
	}
}
