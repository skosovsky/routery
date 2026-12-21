package routeryredis

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/redis/go-redis/v9"

	"github.com/skosovsky/routery"
	"github.com/skosovsky/routery/policy/attempt"
)

func TestInvokerAndCommandFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		invocation, command error
	}{
		{"read", redis.Nil, io.ErrUnexpectedEOF},
		{"cancelled", io.EOF, context.Canceled},
		{"miss", io.EOF, redis.Nil},
		{"combined", io.EOF, errors.Join(redis.Nil, context.Canceled)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Arrange.
			calls := 0
			base := NewRouteHandler(func(ctx context.Context, key string) (redis.Cmder, error) {
				calls++
				cmd := redis.NewStringCmd(ctx, "GET", key)
				cmd.SetErr(tc.command)
				return cmd, tc.invocation
			}, func(context.Context, redis.Cmder) (string, error) { t.Fatal("unexpected scan"); return "", nil })
			predicate := RetryPolicy(replayEvidence[string](true, attempt.Unknown))
			retry := routery.RetryIf[string, routery.BasicKind, routery.BasicReason, string](3, 0, predicate)
			// Act.
			result, err := routery.InvokeRouteHandler(t.Context(), "key", retry(base))
			// Assert.
			if calls != 1 || result.HasPayload || !errors.Is(err, tc.invocation) || !errors.Is(err, tc.command) {
				t.Fatalf("calls=%d payload=%t err=%v", calls, result.HasPayload, err)
			}
		})
	}
}

func TestTypedNilCommand(t *testing.T) {
	t.Parallel()
	// Arrange.
	base := NewStringRouteHandler(func(_ context.Context, failed bool) (redis.Cmder, error) {
		var cmd *redis.StringCmd
		if failed {
			return cmd, context.Canceled
		}
		return cmd, nil
	})
	// Act.
	_, failure := routery.InvokeRouteHandler(t.Context(), true, base)
	_, missing := routery.InvokeRouteHandler(t.Context(), false, base)
	// Assert.
	if !errors.Is(failure, context.Canceled) || !errors.Is(missing, routery.ErrInvalidConfig) {
		t.Fatalf("failure=%v missing=%v", failure, missing)
	}
}
