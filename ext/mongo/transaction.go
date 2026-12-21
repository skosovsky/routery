package routerymongo

import (
	"context"
	"reflect"

	"go.mongodb.org/mongo-driver/mongo"
	driversession "go.mongodb.org/mongo-driver/x/mongo/driver/session"
)

// TransactionalRequest allows request types to opt out of retries when they represent work
// inside a transaction, even if the context does not expose session state.
type TransactionalRequest interface {
	MongoInTransaction() bool
}

type clientSessionProvider interface {
	ClientSession() *driversession.Client
}

func sessionAllowsRetry(ctx context.Context) bool {
	sess := mongo.SessionFromContext(ctx)
	if sess == nil {
		return true
	}
	xs, ok := sess.(clientSessionProvider)
	if !ok {
		return false
	}
	if typedNil(xs) {
		return false
	}
	client := inspectClient(xs)
	if client == nil {
		return false
	}
	state := client.TransactionState
	return state == driversession.None || state == driversession.Committed || state == driversession.Aborted
}

// A wrapper can promote ClientSession from an uninitialized embedded interface.
// Limit recovery to the accessor. A failed inspection cannot authorize replay.
func inspectClient(provider clientSessionProvider) *driversession.Client {
	defer func() { _ = recover() }()
	return provider.ClientSession()
}

func transactionFromRequest[Req any](req Req) bool {
	r, ok := any(req).(TransactionalRequest)
	if !ok {
		return false
	}
	return typedNil(r) || r.MongoInTransaction()
}

func typedNil(v any) bool {
	value := reflect.ValueOf(v)
	kind := value.Kind()
	return (kind == reflect.Pointer || kind == reflect.Map || kind == reflect.Func ||
		kind == reflect.Chan || kind == reflect.Slice) && value.IsNil()
}
