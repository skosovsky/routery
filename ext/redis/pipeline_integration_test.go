//go:build integration

package routeryredis

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/redis/go-redis/v9"

	"github.com/skosovsky/routery"
	"github.com/skosovsky/routery/policy/attempt"
)

func TestIntegrationPipelineFailure(t *testing.T) {
	t.Parallel()
	// Arrange.
	mr := miniredis.RunT(t)
	mr.Server().SetPreHook(func(p *server.Peer, cmd string, args ...string) bool {
		if strings.EqualFold(cmd, "get") && len(args) == 1 && args[0] == "broken" {
			p.Flush()
			p.Close()
			return true
		}
		return false
	})
	cli := testClient(t, mr.Addr())
	calls := 0
	var pipeErr, cmdErr error
	inv := NewStringRouteHandler(func(ctx context.Context, key string) (redis.Cmder, error) {
		calls++
		p := cli.Pipeline()
		cmd := p.Get(ctx, key)
		p.Get(ctx, "broken")
		_, pipeErr = p.Exec(ctx)
		cmdErr = cmd.Err()
		return cmd, pipeErr
	})
	r := routery.RetryIf[string, routery.BasicKind, routery.BasicReason, string](
		3,
		0,
		RetryPolicy(replayEvidence[string](true, attempt.Unknown)),
	)
	// Act.
	_, err := routery.InvokeRouteHandler(t.Context(), "missing", r(inv))
	// Assert.
	if !errors.Is(pipeErr, io.EOF) || !errors.Is(cmdErr, redis.Nil) || !errors.Is(err, redis.Nil) ||
		!errors.Is(err, io.EOF) ||
		calls != 1 {
		t.Errorf("exec=%v cmd=%v result=%v calls=%d", pipeErr, cmdErr, err, calls)
	}
}
