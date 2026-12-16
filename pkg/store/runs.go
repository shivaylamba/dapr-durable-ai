package store

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dapr-durable-ai/pkg/model"
)

// CreateRun inserts a research run.
func (s *Store) CreateRun(ctx context.Context, r model.Run) error {
	_, err := s.coll(CollRuns).InsertOne(ctx, r)
	return err
}

// GetRun returns one run owned by the tenant.
func (s *Store) GetRun(ctx context.Context, tenantID, runID string) (model.Run, error) {
	var r model.Run
	err := s.coll(CollRuns).FindOne(ctx, bson.M{"_id": runID, "tenant_id": tenantID}).Decode(&r)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return r, ErrNotFound
	}
	return r, err
}

// ListRuns returns a tenant's runs, newest first, optionally for one session.
func (s *Store) ListRuns(ctx context.Context, tenantID, sessionID string, limit int) ([]model.Run, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	filter := bson.M{"tenant_id": tenantID}
	if sessionID != "" {
		filter["session_id"] = sessionID
	}
	cur, err := s.coll(CollRuns).Find(ctx, filter,
		options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}}).SetLimit(int64(limit)).
			SetProjection(bson.M{"steps": 0}))
	if err != nil {
		return nil, err
	}
	out := []model.Run{}
	return out, cur.All(ctx, &out)
}

// SetRunStatus moves a run to a status and appends a progress step, unless
// the run has already reached a final status.
func (s *Store) SetRunStatus(ctx context.Context, tenantID, runID, status, message string) error {
	now := time.Now().UTC()
	_, err := s.coll(CollRuns).UpdateOne(ctx,
		bson.M{"_id": runID, "tenant_id": tenantID, "status": bson.M{"$nin": bson.A{
			model.RunCompleted, model.RunFailed, model.RunRejected, model.RunExpired, model.RunCancelled}}},
		bson.M{"$set": bson.M{"status": status, "updated_at": now},
			"$push": bson.M{"steps": model.RunStep{At: now, Kind: status, Message: message}}})
	return err
}

// WatchRuns streams every change to research runs, with the full document.
// One call serves a whole gateway replica: the caller fans events out to its
// own subscribers, so the number of open change streams does not grow with
// the number of connected users.
//
// ready is called once the stream is open. Changes made before that moment are
// not delivered, so the caller uses it to re-read anything it is following.
func (s *Store) WatchRuns(ctx context.Context, ready func(), fn func(model.Run)) error {
	pipeline := mongo.Pipeline{{{Key: "$match", Value: bson.M{
		"operationType": bson.M{"$in": bson.A{"insert", "update", "replace"}}}}}}
	cs, err := s.coll(CollRuns).Watch(ctx, pipeline, options.ChangeStream().SetFullDocument(options.UpdateLookup))
	if err != nil {
		return err
	}
	defer cs.Close(context.Background())
	if ready != nil {
		ready()
	}
	for cs.Next(ctx) {
		var ev struct {
			FullDocument *model.Run `bson:"fullDocument"`
		}
		if err := cs.Decode(&ev); err != nil {
			return err
		}
		if ev.FullDocument != nil {
			fn(*ev.FullDocument)
		}
	}
	return cs.Err()
}
