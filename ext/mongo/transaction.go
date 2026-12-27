package routerymongo

import "reflect"

// TransactionalRequest allows request types to opt out of retries when they represent work
// inside a transaction, even if the context does not expose session state.
type TransactionalRequest interface {
	MongoInTransaction() bool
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
