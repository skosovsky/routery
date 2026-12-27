package routerymongo

import (
	"context"
	"net"
	"testing"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/skosovsky/routery/policy/attempt"
)

type offlineDialer struct{}

func (offlineDialer) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, mongo.ErrClientDisconnected
}

func TestSessionAdmission(t *testing.T) {
	t.Parallel()
	// Arrange.
	client, err := mongo.Connect(options.Client().SetDialer(offlineDialer{}).SetRetryReads(false).SetRetryWrites(false))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Disconnect(context.Background())
	session, err := client.StartSession()
	if err != nil {
		t.Fatal(err)
	}
	defer session.EndSession(context.Background())
	ctx := mongo.NewSessionContext(t.Context(), session)
	calls := 0
	evidence := func(ctx context.Context, req txFlag, err error) (attempt.Event, attempt.Replay, error) {
		calls++
		return replayEvidence[txFlag](true, attempt.Unknown)(ctx, req, err)
	}
	retry := RetryPolicy(evidence)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	// Act.
	outside := retry(t.Context(), false, mongo.ErrClientDisconnected)
	veto := retry(t.Context(), true, mongo.ErrClientDisconnected)
	stopped := retry(canceled, false, mongo.ErrClientDisconnected)
	missing := RetryPolicy[txFlag](nil)(t.Context(), false, mongo.ErrClientDisconnected)
	inactive := retry(ctx, false, mongo.ErrClientDisconnected)
	for _, finish := range []func(context.Context) error{session.CommitTransaction, session.AbortTransaction} {
		if err = session.StartTransaction(); err != nil {
			t.Fatal(err)
		}
		if retry(ctx, false, mongo.ErrClientDisconnected) {
			t.Fatal("active transaction replayed")
		}
		if err = finish(ctx); err != nil {
			t.Fatal(err)
		}
		if retry(ctx, false, mongo.ErrClientDisconnected) {
			t.Fatal("completed session replayed")
		}
	}
	// Assert.
	if !outside || veto || stopped || missing || inactive || calls != 1 {
		t.Fatalf(
			"outside=%v veto=%v stopped=%v missing=%v inactive=%v calls=%d",
			outside,
			veto,
			stopped,
			missing,
			inactive,
			calls,
		)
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

func TestUnavailableTransactionState(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		session *mongo.Session
		request any
	}{
		{"zero-session", new(mongo.Session), txFlag(false)},
		{"nil-request-zero-session", new(mongo.Session), (*txFlag)(nil)},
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
