//go:build integration

package routeryredis_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/redis/go-redis/v9"

	"github.com/skosovsky/routery"
	routeryredis "github.com/skosovsky/routery/ext/redis"
)

func TestIntegrationClusterCommandAttempts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		redirects int
		want      int32
	}{
		{"default", 0, 4}, {"one-owner", -1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Arrange. Reject before executing INCR and count command receipts only.
			peer := miniredis.RunT(t)
			var requests atomic.Int32
			peer.Server().SetPreHook(func(p *server.Peer, cmd string, _ ...string) bool {
				if !strings.EqualFold(cmd, "INCR") {
					return false
				}
				requests.Add(1)
				p.WriteError("TRYAGAIN synthetic")
				return true
			})
			client := redis.NewClusterClient(&redis.ClusterOptions{
				Addrs: []string{peer.Addr()}, MaxRetries: -1, MaxRedirects: tc.redirects,
				ClusterSlots: func(context.Context) ([]redis.ClusterSlot, error) {
					return []redis.ClusterSlot{
						{Start: 0, End: 16383, Nodes: []redis.ClusterNode{{Addr: peer.Addr()}}},
					}, nil
				},
			})
			t.Cleanup(func() {
				if err := client.Close(); err != nil {
					t.Error(err)
				}
			})
			calls := 0
			base := routeryredis.NewRouteHandler(func(ctx context.Context, key string) (redis.Cmder, error) {
				calls++
				return client.Incr(ctx, key), nil
			}, func(context.Context, redis.Cmder) (int, error) { t.Fatal("unexpected success"); return 0, nil })
			retry := routery.RetryIf[string, routery.BasicKind, routery.BasicReason, int](
				3,
				0,
				routeryredis.RetryPolicy[string](nil),
			)
			// Act.
			_, err := routery.InvokeRouteHandler(t.Context(), "key", retry(base))
			// Assert.
			if peer.Exists("key") || calls != 1 || requests.Load() != tc.want || err == nil ||
				!strings.HasPrefix(err.Error(), "TRYAGAIN") {
				t.Fatalf("invocations=%d receipts=%d err=%v", calls, requests.Load(), err)
			}
		})
	}
}
