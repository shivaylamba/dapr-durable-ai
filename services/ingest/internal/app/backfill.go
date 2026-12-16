package app

import (
	"errors"
	"fmt"
	"time"

	"github.com/dapr/durabletask-go/workflow"

	"dapr-durable-ai/pkg/model"
	"dapr-durable-ai/pkg/store"
)

// pagesPerGeneration bounds the history of one BackfillWorkflow execution.
// After this many pages the workflow continues as new with a fresh history.
const (
	pagesPerGeneration = 25
	indexPollAttempts  = 180 // 30 minutes at the default interval
)

// Waits are variables so tests can shorten them. Changing them in production
// code is a workflow behaviour change: do it behind ctx.IsPatched.
var (
	indexPollInterval = 10 * time.Second
	cutoverGrace      = 30 * time.Second
)

// BackfillWorkflow moves the knowledge base to a new embedding model with no
// downtime and no deploy:
//
//  1. create the target collection and its vector index
//  2. copy every chunk, re-embedded with the new model, page by page
//  3. wait until the target index can serve queries
//  4. flip the active pointer: searches and new ingestion use the target
//  5. catch up on chunks written to the old collection while the copy ran
//
// A backfill of millions of chunks runs for hours. Continue-as-new keeps each
// execution's history small, and a crash at any point resumes from the last
// completed page. The old collection is left in place as the rollback path.
func BackfillWorkflow(ctx *workflow.WorkflowContext) (any, error) {
	var in model.BackfillInput
	if err := ctx.GetInput(&in); err != nil {
		return nil, err
	}

	if in.Source == "" { // first generation
		if in.Target == "" || in.Model == "" || in.Dim <= 0 {
			return nil, errors.New("backfill needs target, model and dim")
		}
		if in.PageSize <= 0 || in.PageSize > 128 {
			in.PageSize = 64
		}
		if in.Index == "" {
			in.Index = store.DefaultIndex
		}
		in.StartedAt = ctx.CurrentTimeUTC()
		var ensured model.EnsureIndexResult
		err := ctx.CallActivity(model.ActivityEnsureIndex,
			workflow.WithActivityInput(model.EnsureIndexInput{Target: in.Target, Index: in.Index, Model: in.Model, Dim: in.Dim}),
			workflow.WithActivityAppID(model.AppKnowledge), workflow.WithActivityRetryPolicy(retryIO)).Await(&ensured)
		if err != nil {
			return nil, fmt.Errorf("prepare target: %w", err)
		}
		in.Source = ensured.Source
	}

	for page := 0; page < pagesPerGeneration; page++ {
		got, err := reembed(ctx, in, in.AfterID, time.Time{})
		if err != nil {
			return nil, fmt.Errorf("copy after %q: %w", in.AfterID, err)
		}
		if got.Count == 0 {
			return finishBackfill(ctx, in)
		}
		in.AfterID, in.Processed = got.LastID, in.Processed+got.Count
		progress(ctx, "copying", in.Processed, 0)
	}
	ctx.ContinueAsNew(in)
	return nil, nil
}

func finishBackfill(ctx *workflow.WorkflowContext, in model.BackfillInput) (any, error) {
	progress(ctx, "waiting for index", in.Processed, in.Processed)
	ready := false
	for attempt := 0; attempt < indexPollAttempts && !ready; attempt++ {
		err := ctx.CallActivity(model.ActivityIndexReady,
			workflow.WithActivityInput(model.IndexReadyInput{Collection: in.Target, Index: in.Index}),
			workflow.WithActivityAppID(model.AppKnowledge), workflow.WithActivityRetryPolicy(retryIO)).Await(&ready)
		if err != nil {
			return nil, fmt.Errorf("check index: %w", err)
		}
		if !ready {
			// A durable timer: the wait costs nothing and survives restarts.
			if err := ctx.CreateTimer(indexPollInterval).Await(nil); err != nil {
				return nil, err
			}
		}
	}
	if !ready {
		return nil, fmt.Errorf("index %s on %s was not queryable after %s; the active collection is unchanged",
			in.Index, in.Target, time.Duration(indexPollAttempts)*indexPollInterval)
	}

	progress(ctx, "cutover", in.Processed, in.Processed)
	err := ctx.CallActivity(model.ActivityCutover,
		workflow.WithActivityInput(model.ActiveConfig{Collection: in.Target, Index: in.Index, Model: in.Model, Dim: in.Dim}),
		workflow.WithActivityRetryPolicy(retryIO)).Await(nil)
	if err != nil {
		return nil, fmt.Errorf("cutover: %w", err)
	}

	// Ingestion kept writing to the old collection while the copy ran, and an
	// IndexDocument activity that started just before the cutover may still
	// finish there. Copy what changed since the start, wait out in-flight
	// activities, then copy once more.
	caughtUp := 0
	for pass := 0; pass < 2; pass++ {
		if pass == 1 {
			if err := ctx.CreateTimer(cutoverGrace).Await(nil); err != nil {
				return nil, err
			}
		}
		after := ""
		for {
			got, err := reembed(ctx, in, after, in.StartedAt)
			if err != nil {
				return nil, fmt.Errorf("catch up: %w", err)
			}
			if got.Count == 0 {
				break
			}
			after, caughtUp = got.LastID, caughtUp+got.Count
		}
	}
	progress(ctx, "done", in.Processed, in.Processed)
	return model.BackfillResult{Status: "complete", Target: in.Target, Previous: in.Source,
		Processed: in.Processed, CaughtUp: caughtUp}, nil
}

func reembed(ctx *workflow.WorkflowContext, in model.BackfillInput, after string, since time.Time) (model.ReembedResult, error) {
	var got model.ReembedResult
	err := ctx.CallActivity(model.ActivityReembedPage,
		workflow.WithActivityInput(model.ReembedInput{Source: in.Source, Target: in.Target, Model: in.Model, Dim: in.Dim,
			AfterID: after, PageSize: in.PageSize, Since: since}),
		workflow.WithActivityAppID(model.AppKnowledge), workflow.WithActivityRetryPolicy(retryEmbed)).Await(&got)
	return got, err
}

// CutoverActiveCollection makes a knowledge collection the live one.
func (a *Activities) CutoverActiveCollection(actx workflow.ActivityContext) (any, error) {
	var in model.ActiveConfig
	if err := actx.GetInput(&in); err != nil {
		return nil, err
	}
	if err := a.Store.SetActive(actx.Context(), in); err != nil {
		return nil, err
	}
	a.Log.Warn("knowledge collection cutover", "collection", in.Collection, "model", in.Model, "dim", in.Dim)
	return nil, nil
}
