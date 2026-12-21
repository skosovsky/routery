package routerymongo

import (
	"context"
	"testing"

	"go.mongodb.org/mongo-driver/mongo"
	session "go.mongodb.org/mongo-driver/x/mongo/driver/session"

	"github.com/skosovsky/routery/policy/attempt"
)

type opaqueSession struct{ mongo.Session }
type inspectedSession struct {
	mongo.Session

	client *session.Client
}

func (s *inspectedSession) ClientSession() *session.Client { return s.client }

func TestSessionAdmission(t *testing.T) {
	t.Parallel()
	known := func(state session.TransactionState) mongo.Session {
		return &inspectedSession{client: &session.Client{TransactionState: state}}
	}
	for _, tc := range []struct {
		name                    string
		sess                    mongo.Session
		tx                      txFlag
		canceled, missing, want bool
	}{
		{"absent", nil, false, false, false, true},
		{"outside", known(session.None), false, false, false, true},
		{"committed", known(session.Committed), false, false, false, true},
		{"aborted", known(session.Aborted), false, false, false, true},
		{"starting", known(session.Starting), false, false, false, false},
		{"active", known(session.InProgress), false, false, false, false},
		{"unknown", known(255), false, false, false, false},
		{"opaque", opaqueSession{}, false, false, false, false},
		{"request", known(session.None), true, false, false, false},
		{"missing", nil, false, false, true, false},
		{"canceled", known(session.None), false, true, false, false},
		{"nil-client", &inspectedSession{}, false, false, false, false},
		{"nil-provider", (*inspectedSession)(nil), false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Arrange.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			callCtx := ctx
			if tc.sess != nil {
				callCtx = mongo.NewSessionContext(ctx, tc.sess)
			}
			if tc.canceled {
				cancel()
			}
			calls := 0
			var ev attempt.Evidence[txFlag] = func(ctx context.Context, r txFlag, err error) (attempt.Event, attempt.Replay, error) {
				calls++
				return replayEvidence[txFlag](true, attempt.Unknown)(ctx, r, err)
			}
			if tc.missing {
				ev = nil
			}
			// Act.
			got := RetryPolicy(ev)(callCtx, tc.tx, mongo.ErrClientDisconnected)
			// Assert.
			wantCalls := 0
			if tc.want {
				wantCalls = 1
			}
			if got != tc.want || calls != wantCalls {
				t.Fatalf("allowed=%t evidence=%d", got, calls)
			}
		})
	}
}

type transactionMap map[string]bool

func (m transactionMap) MongoInTransaction() bool { return m["active"] }

type transactionFunc func() bool

func (f transactionFunc) MongoInTransaction() bool { return f() }

type transactionSlice []bool

func (s transactionSlice) MongoInTransaction() bool { return s[0] }

type transactionChannel chan bool

func (c transactionChannel) MongoInTransaction() bool { return c != nil }

type optionalInternals struct {
	mongo.Session
	mongo.XSession
}

func TestUnavailableTransactionState(t *testing.T) {
	t.Parallel()
	active := &inspectedSession{client: &session.Client{TransactionState: session.InProgress}}
	for _, tc := range []struct {
		name    string
		session mongo.Session
		request any
	}{
		{"missing-embedded", optionalInternals{Session: active}, txFlag(false)},
		{"nil-request-active", active, (*txFlag)(nil)},
		{"nil-request-absent", nil, (*txFlag)(nil)},
		{"nil-map", nil, transactionMap(nil)},
		{"nil-func", nil, transactionFunc(nil)},
		{"nil-slice", nil, transactionSlice(nil)},
		{"nil-channel", nil, transactionChannel(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Arrange.
			ctx := t.Context()
			if tc.session != nil {
				ctx = mongo.NewSessionContext(ctx, tc.session)
			}
			calls := 0
			evidence := func(ctx context.Context, req any, err error) (attempt.Event, attempt.Replay, error) {
				calls++
				return replayEvidence[any](true, attempt.Unknown)(ctx, req, err)
			}
			// Act.
			allowed := RetryPolicy(evidence)(ctx, tc.request, mongo.ErrClientDisconnected)
			// Assert.
			if allowed || calls != 0 {
				t.Fatal(allowed, calls)
			}
		})
	}
}
