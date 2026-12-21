package routerysql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"testing"

	"github.com/skosovsky/routery"
)

func TestDriverRetryInsideExec(t *testing.T) {
	t.Parallel()
	// Arrange.
	db, state := openTestDB(t, testDriverConfig{execErrors: []error{driver.ErrBadConn, nil}})
	entries := 0
	handler := NewDBExecRouteHandler(db, func(ctx context.Context, req statementRequest) (string, []any, error) {
		entries++
		return statementExtractor(ctx, req)
	})
	// Act.
	result, err := routery.InvokeRouteHandler(
		t.Context(),
		statementRequest{Query: "UPDATE widgets SET active = 1"},
		handler,
	)
	// Assert.
	if err != nil || !result.HasPayload || entries != 1 || state.execCallCount() != 2 || state.openCalls.Load() != 2 {
		t.Fatal(err, entries, state.execCallCount(), state.openCalls.Load())
	}
	rows, err := result.Payload.RowsAffected()
	if err != nil || rows != 1 {
		t.Fatal(rows, err)
	}
}

func TestIterationFailureKeepsSlot(t *testing.T) {
	t.Parallel()
	// Arrange.
	db, state := openTestDB(t, testDriverConfig{iterationErr: io.ErrUnexpectedEOF})
	limit := routery.Bulkhead[statementRequest, routery.BasicKind, routery.BasicReason, *sql.Rows](1)
	handler := limit(NewDBQueryRouteHandler(db, statementExtractor))
	query := func() (routery.BasicRouteResult[*sql.Rows], error) {
		return routery.InvokeRouteHandler(t.Context(), statementRequest{Query: "SELECT value FROM widgets"}, handler)
	}
	// Act.
	result, err := query()
	if err != nil || result.Lifetime == nil {
		t.Fatal(result, err)
	}
	rows := result.Payload
	if !rows.Next() || rows.Next() || !errors.Is(rows.Err(), io.ErrUnexpectedEOF) {
		t.Fatal(rows.Err())
	}
	_, busy := query()
	closeErr := errors.Join(result.Lifetime.Close(), result.Lifetime.Close())
	// Assert.
	if !errors.Is(busy, routery.ErrBulkheadFull) || closeErr != nil || state.queryCallCount() != 1 ||
		state.rowsClosedCount() != 1 {
		t.Fatal(busy, closeErr, state.queryCallCount(), state.rowsClosedCount())
	}
	next, err := query()
	if err != nil || next.Lifetime == nil {
		t.Fatal(err)
	}
	defer next.Lifetime.Close()
	_, busy = query()
	if !errors.Is(busy, routery.ErrBulkheadFull) || state.queryCallCount() != 2 {
		t.Fatal(busy, state.queryCallCount())
	}
}
