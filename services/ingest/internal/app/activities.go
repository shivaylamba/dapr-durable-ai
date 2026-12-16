package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/dapr/durabletask-go/workflow"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dapr-durable-ai/pkg/blob"
	"dapr-durable-ai/pkg/chunker"
	"dapr-durable-ai/pkg/ids"
	"dapr-durable-ai/pkg/model"
	"dapr-durable-ai/pkg/store"
)

// Config holds the ingest service's tunables.
type Config struct {
	BatchSize    int   // chunks per EmbedBatch activity
	RangeSize    int   // chunks per EmbedRangeWorkflow child
	MaxDocBytes  int64 // larger documents are rejected
	ChunkSize    int
	ChunkOverlap int
}

// Activities are the side-effecting steps of the ingest workflows. Each one is
// idempotent: Dapr guarantees at-least-once execution, so every activity must
// be safe to run twice with the same input.
type Activities struct {
	Store *store.Store
	Blob  *blob.Client
	Cfg   Config
	Log   *slog.Logger
}

// Register adds the activities to a registry.
func (a *Activities) Register(r *workflow.Registry) error {
	return errors.Join(
		r.AddActivityN(model.ActivityStageChunks, a.StageChunks),
		r.AddActivityN(model.ActivityIndexDocument, a.IndexDocument),
		r.AddActivityN(model.ActivityMarkFailed, a.MarkDocumentFailed),
		r.AddActivityN(model.ActivityDeleteChunks, a.DeleteChunks),
		r.AddActivityN(model.ActivityDeleteObject, a.DeleteObject),
		r.AddActivityN(model.ActivityDeleteRecord, a.DeleteDocumentRecord),
		r.AddActivityN(model.ActivityCutover, a.CutoverActiveCollection),
	)
}

// StageChunks downloads the object, splits it into chunks and stores them in
// the staging collection. It also returns the batch plan the workflow follows.
func (a *Activities) StageChunks(actx workflow.ActivityContext) (any, error) {
	var in model.StageInput
	if err := actx.GetInput(&in); err != nil {
		return nil, err
	}
	ctx := actx.Context()
	log := a.Log.With("activity", model.ActivityStageChunks, "tenant", in.TenantID, "doc", in.DocID, "instance", in.InstanceID)

	doc, err := a.Store.GetDocument(ctx, in.TenantID, in.DocID)
	if errors.Is(err, store.ErrNotFound) {
		return model.StageResult{Status: model.StageRejected, Reason: "document record no longer exists"}, nil
	}
	if err != nil {
		return nil, err
	}

	body, info, err := a.Blob.Get(ctx, in.ObjectKey)
	if errors.Is(err, blob.ErrNotFound) {
		return model.StageResult{Status: model.StageRejected, Reason: "object not found in bucket"}, nil
	}
	if err != nil {
		return nil, err
	}
	defer body.Close()
	if info.Size > a.Cfg.MaxDocBytes {
		return model.StageResult{Status: model.StageRejected,
			Reason: fmt.Sprintf("document is %d bytes, over the %d byte limit", info.Size, a.Cfg.MaxDocBytes)}, nil
	}
	raw, err := io.ReadAll(io.LimitReader(body, a.Cfg.MaxDocBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read object: %w", err)
	}
	if int64(len(raw)) > a.Cfg.MaxDocBytes {
		return model.StageResult{Status: model.StageRejected, Reason: "document exceeds the size limit"}, nil
	}

	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])
	// Same bytes as the version already indexed: nothing to do. This makes a
	// re-upload of an unchanged file cost one download and no embedding calls.
	if doc.ContentHash == hash && doc.ChunkCount > 0 {
		if err := a.Store.UpdateDocument(ctx, in.TenantID, in.DocID, bson.M{"status": model.DocIndexed, "error": ""}); err != nil {
			return nil, err
		}
		log.Info("content unchanged, skipping")
		return model.StageResult{Status: model.StageUnchanged, ContentHash: hash, ChunkCount: doc.ChunkCount}, nil
	}

	pieces, extractor, err := chunker.Chunk(in.Filename, in.ContentType, chunker.ValidUTF8(raw),
		chunker.Options{Size: a.Cfg.ChunkSize, Overlap: a.Cfg.ChunkOverlap})
	if errors.Is(err, chunker.ErrUnsupported) {
		return model.StageResult{Status: model.StageRejected, Reason: err.Error()}, nil
	}
	if err != nil {
		return model.StageResult{Status: model.StageRejected, Reason: "could not extract text: " + err.Error()}, nil
	}

	if err := a.Store.ClaimIngest(ctx, in.TenantID, in.DocID, in.InstanceID); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	staged := make([]model.StagedChunk, len(pieces))
	for i, p := range pieces {
		staged[i] = model.StagedChunk{ID: ids.StagedChunkID(in.DocID, hash, i), TenantID: in.TenantID, DocID: in.DocID,
			ContentHash: hash, Ordinal: i, Text: p.Text, Metadata: p.Metadata, CreatedAt: now}
	}
	if err := a.Store.ReplaceStaged(ctx, in.TenantID, in.DocID, hash, staged); err != nil {
		return nil, err
	}

	status := model.StageStaged
	if len(pieces) == 0 {
		status = model.StageEmpty
	}
	log.Info("staged chunks", "chunks", len(pieces), "extractor", extractor, "bytes", len(raw))
	return model.StageResult{Status: status, ContentHash: hash, ChunkCount: len(pieces),
		BatchSize: a.Cfg.BatchSize, RangeSize: a.Cfg.RangeSize, Extractor: extractor}, nil
}

// IndexDocument moves a document's embedded chunks from staging into the live
// knowledge collection and removes any tail left by a longer previous version.
func (a *Activities) IndexDocument(actx workflow.ActivityContext) (any, error) {
	var in model.IndexInput
	if err := actx.GetInput(&in); err != nil {
		return nil, err
	}
	ctx := actx.Context()

	doc, err := a.Store.GetDocument(ctx, in.TenantID, in.DocID)
	if errors.Is(err, store.ErrNotFound) {
		return model.IndexResult{Status: "superseded"}, nil
	}
	if err != nil {
		return nil, err
	}
	// A newer upload of the same document has taken over. Stand down.
	// So has a delete request: do not write chunks for a document on its way out.
	if doc.IngestInstance != in.InstanceID || doc.Status == model.DocDeleting {
		return model.IndexResult{Status: "superseded"}, nil
	}

	active, err := a.Store.Active(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	indexed := 0
	const page = 500
	for from := 0; from < in.ChunkCount; from += page {
		to := min(from+page, in.ChunkCount)
		staged, err := a.Store.StagedRange(ctx, in.TenantID, in.DocID, in.ContentHash, from, to)
		if err != nil {
			return nil, err
		}
		if len(staged) != to-from {
			return nil, fmt.Errorf("expected %d staged chunks in [%d,%d), found %d", to-from, from, to, len(staged))
		}
		chunks := make([]model.Chunk, len(staged))
		for i, sc := range staged {
			if len(sc.Embedding) != active.Dim || sc.Model != active.Model {
				return nil, fmt.Errorf("chunk %s is not embedded with the active model %s", sc.ID, active.Model)
			}
			chunks[i] = model.Chunk{ID: ids.ChunkID(in.DocID, sc.Ordinal), TenantID: in.TenantID, DocID: in.DocID,
				ContentHash: in.ContentHash, Ordinal: sc.Ordinal, Text: sc.Text, Source: in.Filename,
				Metadata: sc.Metadata, Embedding: sc.Embedding, Model: sc.Model, UpdatedAt: now}
		}
		if err := a.Store.UpsertChunks(ctx, active.Collection, chunks); err != nil {
			return nil, err
		}
		indexed += len(chunks)
	}
	pruned, err := a.Store.PruneChunks(ctx, active.Collection, in.TenantID, in.DocID, in.ChunkCount)
	if err != nil {
		return nil, err
	}
	owned, err := a.Store.FinishIngest(ctx, in.TenantID, in.DocID, in.InstanceID, in.ContentHash, in.ChunkCount)
	if err != nil {
		return nil, err
	}
	if !owned {
		return model.IndexResult{Status: "superseded", Collection: active.Collection}, nil
	}
	if err := a.Store.DeleteStaged(ctx, in.TenantID, in.DocID); err != nil {
		return nil, err
	}
	a.Log.Info("indexed document", "tenant", in.TenantID, "doc", in.DocID, "chunks", indexed, "pruned", pruned, "collection", active.Collection)
	return model.IndexResult{Status: model.DocIndexed, Collection: active.Collection, Indexed: indexed, Pruned: pruned}, nil
}

// MarkDocumentFailed is the compensation step of IngestWorkflow.
func (a *Activities) MarkDocumentFailed(actx workflow.ActivityContext) (any, error) {
	var in model.FailInput
	if err := actx.GetInput(&in); err != nil {
		return nil, err
	}
	ctx := actx.Context()
	if err := a.Store.FailIngest(ctx, in.TenantID, in.DocID, in.InstanceID, in.Reason); err != nil {
		return nil, err
	}
	// A rejected document never claimed ingestion; record the reason anyway.
	doc, err := a.Store.GetDocument(ctx, in.TenantID, in.DocID)
	if err == nil && doc.IngestInstance != in.InstanceID && doc.Status == model.DocUploaded {
		reason := in.Reason
		if len(reason) > 500 {
			reason = reason[:500]
		}
		_ = a.Store.UpdateDocument(ctx, in.TenantID, in.DocID, bson.M{"status": model.DocFailed, "error": reason})
	}
	_ = a.Store.DeleteStaged(ctx, in.TenantID, in.DocID)
	a.Log.Warn("document failed", "tenant", in.TenantID, "doc", in.DocID, "reason", in.Reason)
	return nil, nil
}

// DeleteChunks removes a document's chunks from the live collection and staging.
func (a *Activities) DeleteChunks(actx workflow.ActivityContext) (any, error) {
	var in model.DeleteInput
	if err := actx.GetInput(&in); err != nil {
		return nil, err
	}
	ctx := actx.Context()
	active, err := a.Store.Active(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := a.Store.PruneChunks(ctx, active.Collection, in.TenantID, in.DocID, 0); err != nil {
		return nil, err
	}
	return nil, a.Store.DeleteStaged(ctx, in.TenantID, in.DocID)
}

// DeleteObject removes the document's bytes from the bucket.
func (a *Activities) DeleteObject(actx workflow.ActivityContext) (any, error) {
	var in model.DeleteInput
	if err := actx.GetInput(&in); err != nil {
		return nil, err
	}
	if in.ObjectKey == "" {
		return nil, nil
	}
	return nil, a.Blob.Delete(actx.Context(), in.ObjectKey)
}

// DeleteDocumentRecord removes the document record, completing the delete.
func (a *Activities) DeleteDocumentRecord(actx workflow.ActivityContext) (any, error) {
	var in model.DeleteInput
	if err := actx.GetInput(&in); err != nil {
		return nil, err
	}
	return nil, a.Store.DeleteDocumentRecord(context.WithoutCancel(actx.Context()), in.TenantID, in.DocID)
}
