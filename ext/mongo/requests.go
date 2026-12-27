package routerymongo

import "go.mongodb.org/mongo-driver/v2/mongo/options"

// FindRequest parameterizes [FindRunner.Find].
type FindRequest struct {
	Filter  any
	Options options.Lister[options.FindOptions]
}

// InsertOneRequest parameterizes [InsertOneRunner.InsertOne].
type InsertOneRequest struct {
	Document any
	Options  options.Lister[options.InsertOneOptions]
}

// UpdateOneRequest parameterizes [UpdateOneRunner.UpdateOne].
type UpdateOneRequest struct {
	Filter  any
	Update  any
	Options options.Lister[options.UpdateOneOptions]
}

// DeleteOneRequest parameterizes [DeleteOneRunner.DeleteOne].
type DeleteOneRequest struct {
	Filter  any
	Options options.Lister[options.DeleteOneOptions]
}
