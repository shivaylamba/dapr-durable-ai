// Package app implements the ingest service: the workflows that turn an
// uploaded object into searchable chunks, and the activities they call.
package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dapr/durabletask-go/workflow"

	"dapr-durable-ai/pkg/model"
)

// Retry policies. Retries are durable: each wait is a workflow timer, so a
// backoff survives a restart of this process or of the sidecar.
var (
	retryIO = &workflow.RetryPolicy{
		MaxAttempts: 5, InitialRetryInterval: 2 * time.Second, BackoffCoefficient: 2, MaxRetryInterval: 30 * time.Second,
	}
	// Embedding depends on a rate-limited external API, so it gets more
	// attempts, a longer ceiling, and an overall deadline.
	retryEmbed = &workflow.RetryPolicy{
		MaxAttempts: 8, InitialRetryInterval: 2 * time.Second, BackoffCoefficient: 2,
		MaxRetryInterval: time.Minute, RetryTimeout: 30 * time.Minute,
	}
	// A failed compensation must not mask the original error for long.
	retryCompensate = &workflow.RetryPolicy{
		MaxAttempts: 3, InitialRetryInterval: time.Second, BackoffCoefficient: 2,
	}
)

// maxParallelRanges bounds how many EmbedRangeWorkflow children run at once.
// It is part of the workflow's recorded behaviour: change it only behind
// ctx.IsPatched or in a new named workflow version.
const maxParallelRanges = 8

// Register adds the service's workflows to a registry.
func Register(r *workflow.Registry) error {
	return errors.Join(
		r.AddWorkflowN(model.WorkflowIngest, IngestWorkflow),
		r.AddWorkflowN(model.WorkflowEmbedRange, EmbedRangeWorkflow),
		r.AddWorkflowN(model.WorkflowDeleteDoc, DeleteDocumentWorkflow),
		r.AddWorkflowN(model.WorkflowBackfill, BackfillWorkflow),
	)
}

// IngestWorkflow ingests one version of one document:
//
//	StageChunks -> EmbedBatch (fan-out, hosted by the knowledge app) -> IndexDocument
//
// Only references flow through it. Chunk text and vectors stay in MongoDB.
func IngestWorkflow(ctx *workflow.WorkflowContext) (any, error) {
	var in model.IngestInput
	if err := ctx.GetInput(&in); err != nil {
		return nil, err
	}
	progress(ctx, "staging", 0, 0)

	var staged model.StageResult
	err := ctx.CallActivity(model.ActivityStageChunks,
		workflow.WithActivityInput(model.StageInput{IngestInput: in, InstanceID: ctx.ID()}),
		workflow.WithActivityRetryPolicy(retryIO)).Await(&staged)
	if err != nil {
		return nil, compensate(ctx, in, fmt.Errorf("stage chunks: %w", err))
	}

	res := model.IngestResult{DocID: in.DocID, Status: staged.Status, Chunks: staged.ChunkCount}
	switch staged.Status {
	case model.StageUnchanged:
		progress(ctx, "unchanged", staged.ChunkCount, staged.ChunkCount)
		return res, nil
	case model.StageRejected:
		// Permanent: retrying cannot help, so fail the document straight away.
		return nil, compensate(ctx, in, fmt.Errorf("document rejected: %s", staged.Reason))
	}

	if staged.ChunkCount > 0 {
		embedded, err := embedDocument(ctx, in, staged)
		if err != nil {
			return nil, compensate(ctx, in, fmt.Errorf("embed: %w", err))
		}
		res.Embedded, res.Skipped, res.Tokens = embedded.Embedded, embedded.Skipped, embedded.Tokens
	}

	progress(ctx, "indexing", staged.ChunkCount, staged.ChunkCount)
	var idx model.IndexResult
	err = ctx.CallActivity(model.ActivityIndexDocument,
		workflow.WithActivityInput(model.IndexInput{TenantID: in.TenantID, DocID: in.DocID, ContentHash: staged.ContentHash,
			ChunkCount: staged.ChunkCount, InstanceID: ctx.ID(), Filename: in.Filename}),
		workflow.WithActivityRetryPolicy(retryIO)).Await(&idx)
	if err != nil {
		return nil, compensate(ctx, in, fmt.Errorf("index: %w", err))
	}

	res.Status, res.Collection = idx.Status, idx.Collection
	progress(ctx, idx.Status, staged.ChunkCount, staged.ChunkCount)
	return res, nil
}

// embedDocument embeds every staged chunk. Small documents fan out batches
// directly. Large ones are split into child workflows so no single history
// has to hold thousands of task events.
func embedDocument(ctx *workflow.WorkflowContext, in model.IngestInput, staged model.StageResult) (model.EmbedResult, error) {
	var total model.EmbedResult
	if staged.ChunkCount <= staged.RangeSize {
		return embedRange(ctx, model.EmbedRangeInput{TenantID: in.TenantID, DocID: in.DocID,
			ContentHash: staged.ContentHash, From: 0, To: staged.ChunkCount, BatchSize: staged.BatchSize})
	}

	var ranges []model.EmbedRangeInput
	for from := 0; from < staged.ChunkCount; from += staged.RangeSize {
		ranges = append(ranges, model.EmbedRangeInput{TenantID: in.TenantID, DocID: in.DocID, ContentHash: staged.ContentHash,
			From: from, To: min(from+staged.RangeSize, staged.ChunkCount), BatchSize: staged.BatchSize})
	}
	for start := 0; start < len(ranges); start += maxParallelRanges {
		wave := ranges[start:min(start+maxParallelRanges, len(ranges))]
		tasks := make([]workflow.Task, len(wave))
		for i, r := range wave {
			tasks[i] = ctx.CallChildWorkflow(model.WorkflowEmbedRange,
				workflow.WithChildWorkflowInput(r),
				// A deterministic child ID makes the fan-out idempotent on replay.
				workflow.WithChildWorkflowInstanceID(fmt.Sprintf("%s_r%06d", ctx.ID(), r.From)))
		}
		got, err := awaitAll(tasks)
		total = add(total, got)
		if err != nil {
			return total, err
		}
		progress(ctx, "embedding", wave[len(wave)-1].To, staged.ChunkCount)
	}
	return total, nil
}

// EmbedRangeWorkflow embeds chunks [From, To) of one document.
func EmbedRangeWorkflow(ctx *workflow.WorkflowContext) (any, error) {
	var in model.EmbedRangeInput
	if err := ctx.GetInput(&in); err != nil {
		return nil, err
	}
	return embedRange(ctx, in)
}

// embedRange fans out one EmbedBatch activity per batch and waits for all of
// them. The activity is hosted by the knowledge app: that app alone holds the
// embedding API key, and the global concurrency limit on this activity name
// is what keeps the whole fleet inside the provider's rate limit.
func embedRange(ctx *workflow.WorkflowContext, in model.EmbedRangeInput) (model.EmbedResult, error) {
	if in.BatchSize <= 0 {
		return model.EmbedResult{}, fmt.Errorf("invalid batch size %d", in.BatchSize)
	}
	var tasks []workflow.Task
	for from := in.From; from < in.To; from += in.BatchSize {
		tasks = append(tasks, ctx.CallActivity(model.ActivityEmbedBatch,
			workflow.WithActivityInput(model.EmbedBatchInput{TenantID: in.TenantID, DocID: in.DocID,
				ContentHash: in.ContentHash, From: from, To: min(from+in.BatchSize, in.To)}),
			workflow.WithActivityAppID(model.AppKnowledge),
			workflow.WithActivityRetryPolicy(retryEmbed)))
	}
	return awaitAll(tasks)
}

// awaitAll waits for every task, even after one fails, so the workflow never
// moves on to compensation while sibling tasks are still running.
func awaitAll(tasks []workflow.Task) (model.EmbedResult, error) {
	var (
		total model.EmbedResult
		first error
	)
	for _, t := range tasks {
		var r model.EmbedResult
		if err := t.Await(&r); err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		total = add(total, r)
	}
	return total, first
}

func add(a, b model.EmbedResult) model.EmbedResult {
	return model.EmbedResult{Embedded: a.Embedded + b.Embedded, Skipped: a.Skipped + b.Skipped, Tokens: a.Tokens + b.Tokens}
}

// compensate records the failure on the document so users see it, then
// returns the original error so the workflow itself ends as FAILED.
func compensate(ctx *workflow.WorkflowContext, in model.IngestInput, cause error) error {
	progress(ctx, "failed", 0, 0)
	err := ctx.CallActivity(model.ActivityMarkFailed,
		workflow.WithActivityInput(model.FailInput{TenantID: in.TenantID, DocID: in.DocID, InstanceID: ctx.ID(), Reason: cause.Error()}),
		workflow.WithActivityRetryPolicy(retryCompensate)).Await(nil)
	if err != nil {
		return errors.Join(cause, fmt.Errorf("mark failed: %w", err))
	}
	return cause
}

// DeleteDocumentWorkflow removes a document everywhere. Order matters: chunks
// go first so the document stops appearing in search results immediately, and
// the record goes last so a retry can still find what to delete.
func DeleteDocumentWorkflow(ctx *workflow.WorkflowContext) (any, error) {
	var in model.DeleteInput
	if err := ctx.GetInput(&in); err != nil {
		return nil, err
	}
	for _, step := range []string{model.ActivityDeleteChunks, model.ActivityDeleteObject, model.ActivityDeleteRecord} {
		if err := ctx.CallActivity(step, workflow.WithActivityInput(in),
			workflow.WithActivityRetryPolicy(retryIO)).Await(nil); err != nil {
			return nil, fmt.Errorf("%s: %w", step, err)
		}
	}
	return map[string]string{"doc_id": in.DocID, "status": "deleted"}, nil
}

func progress(ctx *workflow.WorkflowContext, stage string, done, total int) {
	b, _ := json.Marshal(model.Progress{Stage: stage, Done: done, Total: total})
	ctx.SetCustomStatus(string(b))
}
