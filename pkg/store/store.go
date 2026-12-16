// Package store is the MongoDB data access layer shared by the services.
//
// Every query that touches tenant data takes a tenant ID and filters on it.
// There is deliberately no method that reads documents or chunks without one.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"

	"dapr-durable-ai/pkg/model"
)

// Collection names.
const (
	CollDocuments = "documents"
	CollStaging   = "chunks_staging"
	CollConfig    = "config"
	CollRuns      = "research_runs"
	CollSessions  = "agent_sessions"

	activeConfigID   = "active"
	DefaultKnowledge = "knowledge_v1"
	DefaultIndex     = "knowledge_vector"
)

// ErrNotFound is returned when a tenant-scoped lookup matches nothing.
var ErrNotFound = errors.New("not found")

// Store wraps a database handle.
type Store struct {
	client *mongo.Client
	db     *mongo.Database
}

// Connect opens a client and verifies the primary is reachable.
func Connect(ctx context.Context, uri, database, appName string) (*Store, error) {
	opts := options.Client().ApplyURI(uri).SetAppName(appName).
		SetServerSelectionTimeout(10 * time.Second).SetRetryWrites(true)
	client, err := mongo.Connect(opts)
	if err != nil {
		return nil, fmt.Errorf("mongo connect: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := client.Ping(pingCtx, readpref.Primary()); err != nil {
		_ = client.Disconnect(context.Background())
		return nil, fmt.Errorf("mongo ping: %w", err)
	}
	return &Store{client: client, db: client.Database(database)}, nil
}

// Close disconnects the client.
func (s *Store) Close(ctx context.Context) error { return s.client.Disconnect(ctx) }

// Ping checks the primary; used by readiness probes.
func (s *Store) Ping(ctx context.Context) error { return s.client.Ping(ctx, readpref.Primary()) }

// DB exposes the database for packages that own their own collections.
func (s *Store) DB() *mongo.Database { return s.db }

func (s *Store) coll(name string) *mongo.Collection { return s.db.Collection(name) }

// EnsureSchema creates collections and regular indexes. It is idempotent and
// safe to run from every replica at start-up.
func (s *Store) EnsureSchema(ctx context.Context) error {
	idx := map[string][]mongo.IndexModel{
		CollDocuments: {
			{Keys: bson.D{{Key: "tenant_id", Value: 1}, {Key: "created_at", Value: -1}}},
			{Keys: bson.D{{Key: "tenant_id", Value: 1}, {Key: "status", Value: 1}, {Key: "updated_at", Value: 1}}},
		},
		CollStaging: {
			{Keys: bson.D{{Key: "doc_id", Value: 1}, {Key: "content_hash", Value: 1}, {Key: "ordinal", Value: 1}}},
			// Staging rows for abandoned runs expire on their own.
			{Keys: bson.D{{Key: "created_at", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(7 * 24 * 3600)},
		},
		CollRuns: {
			{Keys: bson.D{{Key: "tenant_id", Value: 1}, {Key: "created_at", Value: -1}}},
			{Keys: bson.D{{Key: "tenant_id", Value: 1}, {Key: "session_id", Value: 1}, {Key: "created_at", Value: 1}}},
		},
	}
	for name, models := range idx {
		if _, err := s.coll(name).Indexes().CreateMany(ctx, models); err != nil {
			return fmt.Errorf("indexes for %s: %w", name, err)
		}
	}
	return nil
}

// EnsureKnowledge creates a knowledge collection, its regular indexes and its
// vector search index, and makes it the active collection if none is set.
func (s *Store) EnsureKnowledge(ctx context.Context, collection, index, embedModel string, dim int) error {
	if err := s.db.CreateCollection(ctx, collection); err != nil {
		var ce mongo.CommandError
		if !errors.As(err, &ce) || ce.Code != 48 { // 48 = NamespaceExists
			return fmt.Errorf("create %s: %w", collection, err)
		}
	}
	c := s.coll(collection)
	if _, err := c.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "tenant_id", Value: 1}, {Key: "doc_id", Value: 1}, {Key: "ordinal", Value: 1}}},
	}); err != nil {
		return fmt.Errorf("indexes for %s: %w", collection, err)
	}
	exists, _, err := s.SearchIndexStatus(ctx, collection, index)
	if err != nil {
		return err
	}
	if !exists {
		def := bson.D{{Key: "fields", Value: bson.A{
			bson.D{{Key: "type", Value: "vector"}, {Key: "path", Value: "embedding"},
				{Key: "numDimensions", Value: dim}, {Key: "similarity", Value: "cosine"}},
			// Filter fields make tenant isolation part of the index scan itself,
			// not a post-filter that could silently return too few results.
			bson.D{{Key: "type", Value: "filter"}, {Key: "path", Value: "tenant_id"}},
			bson.D{{Key: "type", Value: "filter"}, {Key: "path", Value: "doc_id"}},
		}}}
		_, err := c.SearchIndexes().CreateOne(ctx, mongo.SearchIndexModel{
			Definition: def, Options: options.SearchIndexes().SetName(index).SetType("vectorSearch"),
		})
		if err != nil && !mongo.IsDuplicateKeyError(err) {
			var ce mongo.CommandError
			if !errors.As(err, &ce) || ce.Code != 68 { // 68 = IndexAlreadyExists (lost a start-up race)
				return fmt.Errorf("create search index %s on %s: %w", index, collection, err)
			}
		}
	}
	_, err = s.coll(CollConfig).UpdateOne(ctx, bson.M{"_id": activeConfigID},
		bson.M{"$setOnInsert": model.ActiveConfig{ID: activeConfigID, Collection: collection, Index: index,
			Model: embedModel, Dim: dim, UpdatedAt: time.Now().UTC()}},
		options.UpdateOne().SetUpsert(true))
	return err
}

// SearchIndexStatus reports whether a search index exists and is queryable.
func (s *Store) SearchIndexStatus(ctx context.Context, collection, index string) (exists, queryable bool, err error) {
	cur, err := s.coll(collection).SearchIndexes().List(ctx, options.SearchIndexes().SetName(index))
	if err != nil {
		return false, false, fmt.Errorf("list search indexes on %s: %w", collection, err)
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		var d struct {
			Name      string `bson:"name"`
			Queryable bool   `bson:"queryable"`
		}
		if err := cur.Decode(&d); err != nil {
			return false, false, err
		}
		if d.Name == index {
			return true, d.Queryable, nil
		}
	}
	return false, false, cur.Err()
}

// Active returns the live knowledge collection pointer.
func (s *Store) Active(ctx context.Context) (model.ActiveConfig, error) {
	var c model.ActiveConfig
	err := s.coll(CollConfig).FindOne(ctx, bson.M{"_id": activeConfigID}).Decode(&c)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return c, fmt.Errorf("active knowledge collection is not configured: %w", ErrNotFound)
	}
	return c, err
}

// SetActive flips the live knowledge collection pointer.
func (s *Store) SetActive(ctx context.Context, c model.ActiveConfig) error {
	c.ID, c.UpdatedAt = activeConfigID, time.Now().UTC()
	_, err := s.coll(CollConfig).ReplaceOne(ctx, bson.M{"_id": activeConfigID}, c, options.Replace().SetUpsert(true))
	return err
}

// ---- documents ----

// CreateDocument inserts a new document record.
func (s *Store) CreateDocument(ctx context.Context, d model.Document) error {
	_, err := s.coll(CollDocuments).InsertOne(ctx, d)
	return err
}

// GetDocument returns one document owned by the tenant.
func (s *Store) GetDocument(ctx context.Context, tenantID, docID string) (model.Document, error) {
	var d model.Document
	err := s.coll(CollDocuments).FindOne(ctx, bson.M{"_id": docID, "tenant_id": tenantID}).Decode(&d)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return d, ErrNotFound
	}
	return d, err
}

// ListDocuments returns the tenant's documents, newest first.
func (s *Store) ListDocuments(ctx context.Context, tenantID string, limit int) ([]model.Document, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	cur, err := s.coll(CollDocuments).Find(ctx, bson.M{"tenant_id": tenantID, "status": bson.M{"$ne": model.DocDeleting}},
		options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}}).SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	out := []model.Document{}
	return out, cur.All(ctx, &out)
}

// UpdateDocument applies $set fields to a tenant's document and bumps updated_at.
func (s *Store) UpdateDocument(ctx context.Context, tenantID, docID string, set bson.M) error {
	set["updated_at"] = time.Now().UTC()
	res, err := s.coll(CollDocuments).UpdateOne(ctx, bson.M{"_id": docID, "tenant_id": tenantID}, bson.M{"$set": set})
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkUploaded records a confirmed upload and moves the document to "uploaded".
// It changes nothing, and reports false, when this exact object version (same
// ETag) is already uploaded, ingesting or indexed. That makes confirming an
// upload idempotent: a repeated or concurrent confirmation cannot pull a
// finished document back to "uploaded". A failed document is always retried.
func (s *Store) MarkUploaded(ctx context.Context, tenantID, docID, etag string, size int64) (bool, error) {
	res, err := s.coll(CollDocuments).UpdateOne(ctx,
		bson.M{"_id": docID, "tenant_id": tenantID, "$or": bson.A{
			bson.M{"etag": bson.M{"$ne": etag}},
			bson.M{"status": bson.M{"$in": bson.A{model.DocPending, model.DocFailed}}},
		}},
		bson.M{"$set": bson.M{"status": model.DocUploaded, "etag": etag, "size": size, "error": "",
			"updated_at": time.Now().UTC()}})
	if err != nil {
		return false, err
	}
	return res.MatchedCount == 1, nil
}

// ClaimIngest records which workflow instance owns ingestion of a document.
// The newest claim wins; an older instance finds out when it tries to finish.
func (s *Store) ClaimIngest(ctx context.Context, tenantID, docID, instanceID string) error {
	return s.UpdateDocument(ctx, tenantID, docID, bson.M{"status": model.DocIngesting, "ingest_instance": instanceID, "error": ""})
}

// FinishIngest marks a document indexed, but only if instanceID still owns it.
// It reports false when a newer run has taken over.
func (s *Store) FinishIngest(ctx context.Context, tenantID, docID, instanceID, contentHash string, chunks int) (bool, error) {
	res, err := s.coll(CollDocuments).UpdateOne(ctx,
		bson.M{"_id": docID, "tenant_id": tenantID, "ingest_instance": instanceID},
		bson.M{"$set": bson.M{"status": model.DocIndexed, "content_hash": contentHash, "chunk_count": chunks,
			"error": "", "updated_at": time.Now().UTC()}})
	if err != nil {
		return false, err
	}
	return res.MatchedCount == 1, nil
}

// FailIngest marks a document failed, but only if instanceID still owns it.
func (s *Store) FailIngest(ctx context.Context, tenantID, docID, instanceID, reason string) error {
	if len(reason) > 500 {
		reason = reason[:500]
	}
	_, err := s.coll(CollDocuments).UpdateOne(ctx,
		bson.M{"_id": docID, "tenant_id": tenantID, "ingest_instance": instanceID},
		bson.M{"$set": bson.M{"status": model.DocFailed, "error": reason, "updated_at": time.Now().UTC()}})
	return err
}

// DeleteDocumentRecord removes the document record itself.
func (s *Store) DeleteDocumentRecord(ctx context.Context, tenantID, docID string) error {
	_, err := s.coll(CollDocuments).DeleteOne(ctx, bson.M{"_id": docID, "tenant_id": tenantID})
	return err
}

// TenantsPage returns up to limit distinct tenant IDs greater than after, in
// order. Reconciliation pages through tenants with it.
func (s *Store) TenantsPage(ctx context.Context, after string, limit int) ([]string, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"tenant_id": bson.M{"$gt": after}}}},
		{{Key: "$group", Value: bson.M{"_id": "$tenant_id"}}},
		{{Key: "$sort", Value: bson.M{"_id": 1}}},
		{{Key: "$limit", Value: limit}},
	}
	cur, err := s.coll(CollDocuments).Aggregate(ctx, pipeline)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID string `bson:"_id"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out, nil
}

// ---- staging ----

// ReplaceStaged swaps in the staged chunks for one version of a document.
// Retrying it produces the same rows, because chunk IDs are deterministic.
func (s *Store) ReplaceStaged(ctx context.Context, tenantID, docID, contentHash string, chunks []model.StagedChunk) error {
	c := s.coll(CollStaging)
	if _, err := c.DeleteMany(ctx, bson.M{"doc_id": docID, "tenant_id": tenantID}); err != nil {
		return fmt.Errorf("clear staging: %w", err)
	}
	const batch = 500
	for i := 0; i < len(chunks); i += batch {
		j := min(i+batch, len(chunks))
		docs := make([]any, 0, j-i)
		for _, ch := range chunks[i:j] {
			docs = append(docs, ch)
		}
		if _, err := c.InsertMany(ctx, docs, options.InsertMany().SetOrdered(false)); err != nil {
			return fmt.Errorf("insert staging: %w", err)
		}
	}
	return nil
}

// StagedRange returns staged chunks with ordinal in [from, to), in order.
func (s *Store) StagedRange(ctx context.Context, tenantID, docID, contentHash string, from, to int) ([]model.StagedChunk, error) {
	cur, err := s.coll(CollStaging).Find(ctx, bson.M{"doc_id": docID, "content_hash": contentHash, "tenant_id": tenantID,
		"ordinal": bson.M{"$gte": from, "$lt": to}}, options.Find().SetSort(bson.D{{Key: "ordinal", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var out []model.StagedChunk
	return out, cur.All(ctx, &out)
}

// SetEmbeddings stores vectors on staged chunks.
func (s *Store) SetEmbeddings(ctx context.Context, ids []string, vectors [][]float32, embedModel string) error {
	if len(ids) == 0 {
		return nil
	}
	models := make([]mongo.WriteModel, len(ids))
	for i := range ids {
		models[i] = mongo.NewUpdateOneModel().SetFilter(bson.M{"_id": ids[i]}).
			SetUpdate(bson.M{"$set": bson.M{"embedding": vectors[i], "model": embedModel}})
	}
	_, err := s.coll(CollStaging).BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false))
	return err
}

// DeleteStaged removes all staged chunks of a document.
func (s *Store) DeleteStaged(ctx context.Context, tenantID, docID string) error {
	_, err := s.coll(CollStaging).DeleteMany(ctx, bson.M{"doc_id": docID, "tenant_id": tenantID})
	return err
}

// ---- knowledge ----

// UpsertChunks writes chunks into a knowledge collection, keyed by chunk ID.
func (s *Store) UpsertChunks(ctx context.Context, collection string, chunks []model.Chunk) error {
	if len(chunks) == 0 {
		return nil
	}
	models := make([]mongo.WriteModel, len(chunks))
	for i, ch := range chunks {
		models[i] = mongo.NewReplaceOneModel().SetFilter(bson.M{"_id": ch.ID}).SetReplacement(ch).SetUpsert(true)
	}
	_, err := s.coll(collection).BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false))
	return err
}

// PruneChunks deletes a document's chunks at or beyond fromOrdinal, which
// removes the tail left behind when a new version is shorter than the old one.
func (s *Store) PruneChunks(ctx context.Context, collection, tenantID, docID string, fromOrdinal int) (int, error) {
	res, err := s.coll(collection).DeleteMany(ctx, bson.M{"tenant_id": tenantID, "doc_id": docID,
		"ordinal": bson.M{"$gte": fromOrdinal}})
	if err != nil {
		return 0, err
	}
	return int(res.DeletedCount), nil
}

// CountChunks counts a document's chunks in a knowledge collection.
func (s *Store) CountChunks(ctx context.Context, collection, tenantID, docID string) (int, error) {
	n, err := s.coll(collection).CountDocuments(ctx, bson.M{"tenant_id": tenantID, "doc_id": docID})
	return int(n), err
}

// VectorSearch runs $vectorSearch restricted to one tenant.
func (s *Store) VectorSearch(ctx context.Context, cfg model.ActiveConfig, tenantID string, vector []float32, k int, docIDs []string) ([]model.SearchHit, error) {
	if tenantID == "" {
		return nil, errors.New("vector search requires a tenant")
	}
	filter := bson.D{{Key: "tenant_id", Value: tenantID}}
	if len(docIDs) > 0 {
		filter = append(filter, bson.E{Key: "doc_id", Value: bson.M{"$in": docIDs}})
	}
	pipeline := mongo.Pipeline{
		{{Key: "$vectorSearch", Value: bson.D{
			{Key: "index", Value: cfg.Index}, {Key: "path", Value: "embedding"}, {Key: "queryVector", Value: vector},
			{Key: "numCandidates", Value: max(100, k*20)}, {Key: "limit", Value: k}, {Key: "filter", Value: filter},
		}}},
		{{Key: "$set", Value: bson.D{{Key: "score", Value: bson.D{{Key: "$meta", Value: "vectorSearchScore"}}}}}},
		{{Key: "$unset", Value: "embedding"}},
	}
	cur, err := s.coll(cfg.Collection).Aggregate(ctx, pipeline)
	if err != nil {
		return nil, fmt.Errorf("vector search: %w", err)
	}
	var rows []struct {
		model.Chunk `bson:",inline"`
		Score       float64 `bson:"score"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	hits := make([]model.SearchHit, len(rows))
	for i, r := range rows {
		hits[i] = model.SearchHit{ChunkID: r.ID, DocID: r.DocID, Ordinal: r.Ordinal, Text: r.Text,
			Source: r.Source, Score: r.Score, Metadata: r.Metadata}
	}
	return hits, nil
}

// PageChunks returns up to limit chunks with _id greater than afterID, in _id
// order, including their vectors' text but not the vectors themselves. With a
// non-zero since it returns only chunks written at or after that time.
func (s *Store) PageChunks(ctx context.Context, collection, afterID string, limit int, since time.Time) ([]model.Chunk, error) {
	filter := bson.M{}
	if afterID != "" {
		filter["_id"] = bson.M{"$gt": afterID}
	}
	if !since.IsZero() {
		filter["updated_at"] = bson.M{"$gte": since}
	}
	cur, err := s.coll(collection).Find(ctx, filter,
		options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(int64(limit)).SetProjection(bson.M{"embedding": 0}))
	if err != nil {
		return nil, err
	}
	var out []model.Chunk
	return out, cur.All(ctx, &out)
}

// DocumentsInStatus returns a tenant's documents in one of the given statuses
// that were last updated before the cutoff.
func (s *Store) DocumentsInStatus(ctx context.Context, tenantID string, statuses []string, before time.Time, limit int) ([]model.Document, error) {
	cur, err := s.coll(CollDocuments).Find(ctx, bson.M{"tenant_id": tenantID,
		"status": bson.M{"$in": statuses}, "updated_at": bson.M{"$lt": before}}, options.Find().SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	var out []model.Document
	return out, cur.All(ctx, &out)
}
