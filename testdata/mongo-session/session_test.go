package session_test

import (
	"github.com/skosovsky/routery"
	"github.com/skosovsky/routery/policy/attempt"

	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	oldevent "go.mongodb.org/mongo-driver/event"
	old "go.mongodb.org/mongo-driver/mongo"
	oldopts "go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type offline struct{}

func (offline) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("offline")
}

// A negative TransactionRunning alone is insufficient for a zero session.
func admit(ctx context.Context, safe bool) bool {
	s := mongo.SessionFromContext(ctx)
	return safe && (s == nil || (s.Client() != nil && !s.TransactionRunning()))
}

func TestPublicSessions(t *testing.T) {
	// Arrange
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var commands atomic.Int32
	a, err := old.Connect(ctx, oldopts.Client().SetDialer(offline{}).SetRetryWrites(false).SetMonitor(&oldevent.CommandMonitor{
		Started: func(context.Context, *oldevent.CommandStartedEvent) { commands.Add(1) },
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Disconnect(ctx)
	b, err := mongo.Connect(options.Client().SetDialer(offline{}).SetRetryWrites(false).SetMonitor(&event.CommandMonitor{
		Started: func(context.Context, *event.CommandStartedEvent) { commands.Add(1) },
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Disconnect(ctx)
	x, err := a.StartSession()
	if err != nil {
		t.Fatal(err)
	}
	defer x.EndSession(ctx)
	y, err := b.StartSession()
	if err != nil {
		t.Fatal(err)
	}
	defer y.EndSession(ctx)
	sx, sy := old.NewSessionContext(ctx, x), mongo.NewSessionContext(ctx, y)
	// Act
	zero := mongo.NewSessionContext(ctx, new(mongo.Session))
	states := []bool{admit(ctx, true), admit(sy, true), admit(zero, true), admit(sy, false)}
	for _, finish := range []func(context.Context) error{y.CommitTransaction, y.AbortTransaction} {
		if err = y.StartTransaction(); err != nil {
			t.Fatal(err)
		}
		states = append(states, admit(sy, true))
		if err = finish(ctx); err != nil {
			t.Fatal(err)
		}
		states = append(states, admit(sy, true))
	}
	var first, second int
	_, err1 := x.WithTransaction(ctx, func(c old.SessionContext) (any, error) {
		first++
		if old.SessionFromContext(c) != x {
			t.Fatal("v1 session lost")
		}
		if first == 1 {
			return nil, old.CommandError{Labels: []string{"TransientTransactionError"}}
		}
		return nil, nil
	})
	_, err2 := y.WithTransaction(ctx, func(c context.Context) (any, error) {
		second++
		if admit(c, true) {
			t.Fatal("active transaction")
		}
		if second == 1 {
			return nil, mongo.CommandError{Labels: []string{"TransientTransactionError"}}
		}
		return nil, nil
	})
	// Assert
	if old.SessionFromContext(ctx) != nil || old.SessionFromContext(sx) != x || mongo.SessionFromContext(sy) != y || mongo.SessionFromContext(zero).TransactionRunning() {
		t.Fatal("unexpected session context")
	}
	for i, want := range []bool{true, true, false, false, false, true, false, true} {
		if states[i] != want {
			t.Fatalf("states %v", states)
		}
	}
	if first != 2 || second != 2 || err1 != nil || err2 != nil || commands.Load() != 0 {
		t.Fatalf("callbacks %d/%d errors %v/%v commands %d", first, second, err1, err2, commands.Load())
	}
}

type collection interface {
	Find(context.Context, any, ...options.Lister[options.FindOptions]) (*mongo.Cursor, error)
	UpdateOne(context.Context, any, any, ...options.Lister[options.UpdateOneOptions]) (*mongo.UpdateResult, error)
}

var _ collection = (*mongo.Collection)(nil)

func TestMechanicalPort(t *testing.T) {
	// Arrange. Only the import path has changed in this Find signature.
	type legacy interface {
		Find(context.Context, any, ...*options.FindOptions) (*mongo.Cursor, error)
	}
	// Act.
	_, matches := any((*mongo.Collection)(nil)).(legacy)
	// Assert.
	if matches {
		t.Fatal("review the v2 migration boundary")
	}
}

// Model a lost write reply, independently of driver-managed transaction retries.
func TestLostReplyV2(t *testing.T) {
	for _, dedup := range []bool{false, true} {
		// Arrange
		calls, effects := 0, 0
		var evidence attempt.Evidence[string]
		if dedup {
			evidence = func(context.Context, string, error) (attempt.Event, attempt.Replay, error) {
				return attempt.Event{
					Identity: attempt.Identity{Operation: "effect", Attempt: "lost-response"},
					Phase:    attempt.Terminal, Outcome: attempt.Unknown,
				}, attempt.Replay{Retryable: true, Replayable: true, SafeDuplicate: true}, nil
			}
		}
		predicate := attempt.RetryPredicate(mongo.IsNetworkError, evidence)
		retry := routery.RetryIf[string, routery.BasicKind, routery.BasicReason, *mongo.UpdateResult](3, 0,
			func(ctx context.Context, key string, err error) bool { return admit(ctx, predicate(ctx, key, err)) })
		write := func(routery.RouteCall[string]) (routery.BasicRouteResult[*mongo.UpdateResult], error) {
			calls++
			if !dedup || effects == 0 {
				effects++
			}
			return routery.AbortResult[routery.BasicKind, routery.BasicReason, *mongo.UpdateResult](), mongo.CommandError{Labels: []string{"NetworkError"}}
		}
		// Act
		_, err := routery.InvokeRouteHandler(t.Context(), "effect", retry(write))
		// Assert
		want := 1
		if dedup {
			want = 3
		}
		if !mongo.IsNetworkError(err) || calls != want || effects != 1 {
			t.Fatalf("dedup=%t calls=%d effects=%d err=%v", dedup, calls, effects, err)
		}
	}
}
