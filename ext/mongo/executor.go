package routerymongo

import (
	"context"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/skosovsky/routery"
)

// FindRunner matches [*mongo.Collection.Find].
type FindRunner interface {
	Find(ctx context.Context, filter any, opts ...options.Lister[options.FindOptions]) (*mongo.Cursor, error)
}

// InsertOneRunner matches [*mongo.Collection.InsertOne].
type InsertOneRunner interface {
	InsertOne(
		ctx context.Context,
		document any,
		opts ...options.Lister[options.InsertOneOptions],
	) (*mongo.InsertOneResult, error)
}

// UpdateOneRunner matches [*mongo.Collection.UpdateOne].
type UpdateOneRunner interface {
	UpdateOne(
		ctx context.Context,
		filter any,
		update any,
		opts ...options.Lister[options.UpdateOneOptions],
	) (*mongo.UpdateResult, error)
}

// DeleteOneRunner matches [*mongo.Collection.DeleteOne].
type DeleteOneRunner interface {
	DeleteOne(
		ctx context.Context,
		filter any,
		opts ...options.Lister[options.DeleteOneOptions],
	) (*mongo.DeleteResult, error)
}

// NewFindRouteHandler wraps coll.Find.
func NewFindRouteHandler(coll FindRunner) routery.BasicRouteHandler[FindRequest, *mongo.Cursor] {
	if coll == nil || typedNil(coll) {
		return invalidFindRouteHandler(nilCollectionError())
	}

	return func(call routery.RouteCall[FindRequest]) (routery.BasicRouteResult[*mongo.Cursor], error) {
		opts := driverOptions(call.Request.Options)
		cursor, err := coll.Find(call.Context, call.Request.Filter, opts...)
		if err != nil && cursor == nil {
			return routery.AbortResult[routery.BasicKind, routery.BasicReason, *mongo.Cursor](), err
		}

		result := routery.BasicHandled(cursor)
		if cursor != nil {
			result.Lifetime = routery.NewLifetime(func() error {
				return cursor.Close(context.WithoutCancel(call.Context))
			})
		}
		return result, err
	}
}

// NewInsertOneRouteHandler wraps coll.InsertOne.
func NewInsertOneRouteHandler(
	coll InsertOneRunner,
) routery.BasicRouteHandler[InsertOneRequest, *mongo.InsertOneResult] {
	if coll == nil || typedNil(coll) {
		return invalidInsertRouteHandler(nilCollectionError())
	}

	return func(call routery.RouteCall[InsertOneRequest]) (routery.BasicRouteResult[*mongo.InsertOneResult], error) {
		opts := driverOptions(call.Request.Options)
		result, err := coll.InsertOne(call.Context, call.Request.Document, opts...)
		if err != nil && result == nil {
			return routery.AbortResult[routery.BasicKind, routery.BasicReason, *mongo.InsertOneResult](), err
		}

		return routery.BasicHandled(result), err
	}
}

// NewUpdateOneRouteHandler wraps coll.UpdateOne.
func NewUpdateOneRouteHandler(coll UpdateOneRunner) routery.BasicRouteHandler[UpdateOneRequest, *mongo.UpdateResult] {
	if coll == nil || typedNil(coll) {
		return invalidUpdateRouteHandler(nilCollectionError())
	}

	return func(call routery.RouteCall[UpdateOneRequest]) (routery.BasicRouteResult[*mongo.UpdateResult], error) {
		opts := driverOptions(call.Request.Options)
		result, err := coll.UpdateOne(call.Context, call.Request.Filter, call.Request.Update, opts...)
		if err != nil && result == nil {
			return routery.AbortResult[routery.BasicKind, routery.BasicReason, *mongo.UpdateResult](), err
		}

		return routery.BasicHandled(result), err
	}
}

// NewDeleteOneRouteHandler wraps coll.DeleteOne.
func NewDeleteOneRouteHandler(coll DeleteOneRunner) routery.BasicRouteHandler[DeleteOneRequest, *mongo.DeleteResult] {
	if coll == nil || typedNil(coll) {
		return invalidDeleteRouteHandler(nilCollectionError())
	}

	return func(call routery.RouteCall[DeleteOneRequest]) (routery.BasicRouteResult[*mongo.DeleteResult], error) {
		opts := driverOptions(call.Request.Options)
		result, err := coll.DeleteOne(call.Context, call.Request.Filter, opts...)
		if err != nil && result == nil {
			return routery.AbortResult[routery.BasicKind, routery.BasicReason, *mongo.DeleteResult](), err
		}

		return routery.BasicHandled(result), err
	}
}

func nilCollectionError() error {
	return fmt.Errorf("%w: collection is nil", routery.ErrInvalidConfig)
}

func invalidFindRouteHandler(err error) routery.BasicRouteHandler[FindRequest, *mongo.Cursor] {
	return func(routery.RouteCall[FindRequest]) (routery.BasicRouteResult[*mongo.Cursor], error) {
		return routery.AbortResult[routery.BasicKind, routery.BasicReason, *mongo.Cursor](), err
	}
}

func invalidInsertRouteHandler(err error) routery.BasicRouteHandler[InsertOneRequest, *mongo.InsertOneResult] {
	return func(routery.RouteCall[InsertOneRequest]) (routery.BasicRouteResult[*mongo.InsertOneResult], error) {
		return routery.AbortResult[routery.BasicKind, routery.BasicReason, *mongo.InsertOneResult](), err
	}
}

func invalidUpdateRouteHandler(err error) routery.BasicRouteHandler[UpdateOneRequest, *mongo.UpdateResult] {
	return func(routery.RouteCall[UpdateOneRequest]) (routery.BasicRouteResult[*mongo.UpdateResult], error) {
		return routery.AbortResult[routery.BasicKind, routery.BasicReason, *mongo.UpdateResult](), err
	}
}

func invalidDeleteRouteHandler(err error) routery.BasicRouteHandler[DeleteOneRequest, *mongo.DeleteResult] {
	return func(routery.RouteCall[DeleteOneRequest]) (routery.BasicRouteResult[*mongo.DeleteResult], error) {
		return routery.AbortResult[routery.BasicKind, routery.BasicReason, *mongo.DeleteResult](), err
	}
}

// An optional nil builder becomes a non-nil interface when assigned to Lister.
func driverOptions[T any](opt options.Lister[T]) []options.Lister[T] {
	if opt == nil || typedNil(opt) {
		return nil
	}
	return []options.Lister[T]{opt}
}
