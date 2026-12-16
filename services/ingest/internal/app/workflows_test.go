package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dapr/durabletask-go/workflow"

	"dapr-durable-ai/pkg/model"
	"dapr-durable-ai/pkg/wftest"
)

// fakes records activity calls and lets a test script their behaviour.
type fakes struct {
	mu       sync.Mutex
	stage    model.StageResult
	batches  []model.EmbedBatchInput
	embedErr func(in model.EmbedBatchInput, attempt int) error
	attempts map[string]int
	indexed  []model.IndexInput
	failed   []model.FailInput
}

func (f *fakes) registry(t *testing.T) *workflow.Registry {
	t.Helper()
	r := workflow.NewRegistry()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(Register(r))
	must(r.AddActivityN(model.ActivityStageChunks, func(ctx workflow.ActivityContext) (any, error) { return f.stage, nil }))
	must(r.AddActivityN(model.ActivityEmbedBatch, func(ctx workflow.ActivityContext) (any, error) {
		var in model.EmbedBatchInput
		if err := ctx.GetInput(&in); err != nil {
			return nil, err
		}
		key := fmt.Sprintf("%d-%d", in.From, in.To)
		f.mu.Lock()
		if f.attempts == nil {
			f.attempts = map[string]int{}
		}
		f.attempts[key]++
		attempt := f.attempts[key]
		f.mu.Unlock()
		if f.embedErr != nil {
			if err := f.embedErr(in, attempt); err != nil {
				return nil, err
			}
		}
		f.mu.Lock()
		f.batches = append(f.batches, in)
		f.mu.Unlock()
		return model.EmbedResult{Embedded: in.To - in.From, Tokens: 10 * (in.To - in.From)}, nil
	}))
	must(r.AddActivityN(model.ActivityIndexDocument, func(ctx workflow.ActivityContext) (any, error) {
		var in model.IndexInput
		_ = ctx.GetInput(&in)
		f.mu.Lock()
		f.indexed = append(f.indexed, in)
		f.mu.Unlock()
		return model.IndexResult{Status: model.DocIndexed, Collection: "knowledge_v1", Indexed: in.ChunkCount}, nil
	}))
	must(r.AddActivityN(model.ActivityMarkFailed, func(ctx workflow.ActivityContext) (any, error) {
		var in model.FailInput
		_ = ctx.GetInput(&in)
		f.mu.Lock()
		f.failed = append(f.failed, in)
		f.mu.Unlock()
		return nil, nil
	}))
	return r
}

// covered checks that the recorded batches tile [0, n) exactly once.
func (f *fakes) covered(t *testing.T, n, batchSize int) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	sort.Slice(f.batches, func(i, j int) bool { return f.batches[i].From < f.batches[j].From })
	next := 0
	for _, b := range f.batches {
		if b.From != next {
			t.Fatalf("gap or overlap at %d: batch starts at %d", next, b.From)
		}
		if b.To-b.From > batchSize {
			t.Fatalf("batch [%d,%d) larger than %d", b.From, b.To, batchSize)
		}
		next = b.To
	}
	if next != n {
		t.Fatalf("batches cover [0,%d), want [0,%d)", next, n)
	}
}

func fastRetries(t *testing.T) {
	t.Helper()
	oldIO, oldEmbed, oldComp := *retryIO, *retryEmbed, *retryCompensate
	retryIO.InitialRetryInterval, retryEmbed.InitialRetryInterval, retryCompensate.InitialRetryInterval =
		5*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond
	retryEmbed.MaxAttempts = 4
	t.Cleanup(func() { *retryIO, *retryEmbed, *retryCompensate = oldIO, oldEmbed, oldComp })
}

var input = model.IngestInput{TenantID: "acme", DocID: "doc1", ObjectKey: "acme/doc1/a.md", ETag: "e1", Filename: "a.md"}

func output(t *testing.T, md *workflow.WorkflowMetadata, v any) {
	t.Helper()
	if md.RuntimeStatus != workflow.StatusCompleted {
		t.Fatalf("status = %s, failure = %v", md.String(), md.FailureDetails.GetErrorMessage())
	}
	if err := json.Unmarshal([]byte(md.Output.GetValue()), v); err != nil {
		t.Fatalf("decode output %q: %v", md.Output.GetValue(), err)
	}
}

func TestIngestSmallDocumentFansOutBatches(t *testing.T) {
	f := &fakes{stage: model.StageResult{Status: model.StageStaged, ContentHash: "h", ChunkCount: 150, BatchSize: 64, RangeSize: 512}}
	md := wftest.Run(t, wftest.Start(t, f.registry(t)), model.WorkflowIngest, "ingest_small", input)
	var res model.IngestResult
	output(t, md, &res)
	if res.Status != model.DocIndexed || res.Chunks != 150 || res.Embedded != 150 || res.Tokens != 1500 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(f.batches) != 3 {
		t.Fatalf("want 3 batches for 150 chunks at 64 per batch, got %d", len(f.batches))
	}
	f.covered(t, 150, 64)
	if len(f.indexed) != 1 || f.indexed[0].InstanceID != "ingest_small" || f.indexed[0].ChunkCount != 150 {
		t.Fatalf("index calls: %+v", f.indexed)
	}
	if len(f.failed) != 0 {
		t.Fatal("compensation ran on the happy path")
	}
}

func TestIngestLargeDocumentUsesChildWorkflows(t *testing.T) {
	f := &fakes{stage: model.StageResult{Status: model.StageStaged, ContentHash: "h", ChunkCount: 1300, BatchSize: 64, RangeSize: 512}}
	c := wftest.Start(t, f.registry(t))
	md := wftest.Run(t, c, model.WorkflowIngest, "ingest_large", input)
	var res model.IngestResult
	output(t, md, &res)
	if res.Embedded != 1300 {
		t.Fatalf("embedded = %d", res.Embedded)
	}
	f.covered(t, 1300, 64)
	if len(f.batches) != 21 { // 8 + 8 + 5
		t.Fatalf("want 21 batches, got %d", len(f.batches))
	}
	// Each range ran as its own child workflow with a deterministic ID.
	for _, from := range []int{0, 512, 1024} {
		id := fmt.Sprintf("ingest_large_r%06d", from)
		child, err := c.FetchWorkflowMetadata(t.Context(), id)
		if err != nil || child.RuntimeStatus != workflow.StatusCompleted {
			t.Fatalf("child %s: %v %v", id, child, err)
		}
	}
}

func TestIngestUnchangedDocumentDoesNoWork(t *testing.T) {
	f := &fakes{stage: model.StageResult{Status: model.StageUnchanged, ContentHash: "h", ChunkCount: 40}}
	md := wftest.Run(t, wftest.Start(t, f.registry(t)), model.WorkflowIngest, "ingest_same", input)
	var res model.IngestResult
	output(t, md, &res)
	if res.Status != model.StageUnchanged || len(f.batches) != 0 || len(f.indexed) != 0 {
		t.Fatalf("an unchanged document must not be embedded or indexed: %+v batches=%d index=%d", res, len(f.batches), len(f.indexed))
	}
}

func TestIngestEmptyDocumentIsIndexedWithNoChunks(t *testing.T) {
	// Indexing with zero chunks is what removes the chunks of a previous, non-empty version.
	f := &fakes{stage: model.StageResult{Status: model.StageEmpty, ContentHash: "h", ChunkCount: 0, BatchSize: 64, RangeSize: 512}}
	md := wftest.Run(t, wftest.Start(t, f.registry(t)), model.WorkflowIngest, "ingest_empty", input)
	var res model.IngestResult
	output(t, md, &res)
	if len(f.batches) != 0 || len(f.indexed) != 1 || f.indexed[0].ChunkCount != 0 {
		t.Fatalf("batches=%d index=%+v", len(f.batches), f.indexed)
	}
}

func TestIngestRejectedDocumentFailsAndCompensates(t *testing.T) {
	f := &fakes{stage: model.StageResult{Status: model.StageRejected, Reason: "document is 99 bytes, over the limit"}}
	md := wftest.Run(t, wftest.Start(t, f.registry(t)), model.WorkflowIngest, "ingest_rejected", input)
	if md.RuntimeStatus != workflow.StatusFailed {
		t.Fatalf("status = %s, want FAILED", md.String())
	}
	if len(f.failed) != 1 || !strings.Contains(f.failed[0].Reason, "over the limit") || f.failed[0].InstanceID != "ingest_rejected" {
		t.Fatalf("compensation calls: %+v", f.failed)
	}
	if len(f.batches) != 0 || len(f.indexed) != 0 {
		t.Fatal("a rejected document must not be embedded or indexed")
	}
}

func TestIngestRetriesTransientEmbeddingFailures(t *testing.T) {
	fastRetries(t)
	f := &fakes{stage: model.StageResult{Status: model.StageStaged, ContentHash: "h", ChunkCount: 128, BatchSize: 64, RangeSize: 512}}
	f.embedErr = func(in model.EmbedBatchInput, attempt int) error {
		if in.From == 64 && attempt <= 2 {
			return errors.New("voyage: HTTP 429: slow down")
		}
		return nil
	}
	md := wftest.Run(t, wftest.Start(t, f.registry(t)), model.WorkflowIngest, "ingest_retry", input)
	var res model.IngestResult
	output(t, md, &res)
	if res.Embedded != 128 || f.attempts["64-128"] != 3 || f.attempts["0-64"] != 1 {
		t.Fatalf("embedded=%d attempts=%v", res.Embedded, f.attempts)
	}
	f.covered(t, 128, 64)
}

func TestIngestPermanentEmbeddingFailureCompensatesAfterSiblingsFinish(t *testing.T) {
	fastRetries(t)
	f := &fakes{stage: model.StageResult{Status: model.StageStaged, ContentHash: "h", ChunkCount: 256, BatchSize: 64, RangeSize: 512}}
	f.embedErr = func(in model.EmbedBatchInput, attempt int) error {
		if in.From == 0 {
			return errors.New("voyage: HTTP 400: bad input")
		}
		time.Sleep(50 * time.Millisecond) // siblings are still running when the first batch gives up
		return nil
	}
	md := wftest.Run(t, wftest.Start(t, f.registry(t)), model.WorkflowIngest, "ingest_fail", input)
	if md.RuntimeStatus != workflow.StatusFailed {
		t.Fatalf("status = %s, want FAILED", md.String())
	}
	if f.attempts["0-64"] != retryEmbed.MaxAttempts {
		t.Fatalf("failing batch attempted %d times, want %d", f.attempts["0-64"], retryEmbed.MaxAttempts)
	}
	if len(f.batches) != 3 {
		t.Fatalf("the 3 healthy sibling batches should have completed before compensation, got %d", len(f.batches))
	}
	if len(f.failed) != 1 || len(f.indexed) != 0 {
		t.Fatalf("failed=%d indexed=%d", len(f.failed), len(f.indexed))
	}
}

func TestBackfillCopiesWaitsCutsOverAndCatchesUp(t *testing.T) {
	fastRetries(t)
	oldPoll, oldGrace := indexPollInterval, cutoverGrace
	indexPollInterval, cutoverGrace = 10*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { indexPollInterval, cutoverGrace = oldPoll, oldGrace })

	const total, pageSize = 60 * 8, 8 // 60 pages: more than two continue-as-new generations
	var (
		mu         sync.Mutex
		copied     int
		catchUps   int
		readyCalls int
		cutover    []model.ActiveConfig
		order      []string
	)
	r := workflow.NewRegistry()
	_ = Register(r)
	_ = r.AddActivityN(model.ActivityEnsureIndex, func(ctx workflow.ActivityContext) (any, error) {
		return model.EnsureIndexResult{Source: "knowledge_v1"}, nil
	})
	_ = r.AddActivityN(model.ActivityReembedPage, func(ctx workflow.ActivityContext) (any, error) {
		var in model.ReembedInput
		_ = ctx.GetInput(&in)
		mu.Lock()
		defer mu.Unlock()
		if in.Source != "knowledge_v1" || in.Target != "knowledge_v2" || in.Model != "new-model" {
			return nil, fmt.Errorf("unexpected input %+v", in)
		}
		if !in.Since.IsZero() { // catch-up pass: one page of changed chunks, once
			catchUps++
			if in.AfterID == "" && catchUps == 1 {
				return model.ReembedResult{Count: 3, LastID: "zz"}, nil
			}
			return model.ReembedResult{}, nil
		}
		var start int
		if in.AfterID != "" {
			_, _ = fmt.Sscanf(in.AfterID, "c%06d", &start)
			start++
		}
		if start >= total {
			return model.ReembedResult{}, nil
		}
		n := min(pageSize, total-start)
		copied += n
		return model.ReembedResult{Count: n, LastID: fmt.Sprintf("c%06d", start+n-1)}, nil
	})
	_ = r.AddActivityN(model.ActivityIndexReady, func(ctx workflow.ActivityContext) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		readyCalls++
		order = append(order, "ready-check")
		return readyCalls >= 3, nil
	})
	_ = r.AddActivityN(model.ActivityCutover, func(ctx workflow.ActivityContext) (any, error) {
		var in model.ActiveConfig
		_ = ctx.GetInput(&in)
		mu.Lock()
		defer mu.Unlock()
		cutover = append(cutover, in)
		order = append(order, "cutover")
		return nil, nil
	})

	md := wftest.Run(t, wftest.Start(t, r), model.WorkflowBackfill, "backfill_test",
		model.BackfillInput{Target: "knowledge_v2", Model: "new-model", Dim: 512, PageSize: pageSize})
	var res model.BackfillResult
	output(t, md, &res)
	if res.Processed != total || copied != total {
		t.Fatalf("processed=%d copied=%d want %d", res.Processed, copied, total)
	}
	if res.Previous != "knowledge_v1" || res.Target != "knowledge_v2" || res.CaughtUp != 3 {
		t.Fatalf("result: %+v", res)
	}
	if len(cutover) != 1 || cutover[0].Collection != "knowledge_v2" || cutover[0].Model != "new-model" || cutover[0].Dim != 512 {
		t.Fatalf("cutover calls: %+v", cutover)
	}
	if got := strings.Join(order, ","); got != "ready-check,ready-check,ready-check,cutover" {
		t.Fatalf("the cutover must come only after the index is ready, got %s", got)
	}
}

func TestBackfillDoesNotCutOverWhenTheIndexNeverBecomesReady(t *testing.T) {
	fastRetries(t)
	oldPoll := indexPollInterval
	indexPollInterval = time.Millisecond
	t.Cleanup(func() { indexPollInterval = oldPoll })
	cut := false
	r := workflow.NewRegistry()
	_ = Register(r)
	_ = r.AddActivityN(model.ActivityEnsureIndex, func(workflow.ActivityContext) (any, error) { return model.EnsureIndexResult{Source: "a"}, nil })
	_ = r.AddActivityN(model.ActivityReembedPage, func(workflow.ActivityContext) (any, error) { return model.ReembedResult{}, nil })
	_ = r.AddActivityN(model.ActivityIndexReady, func(workflow.ActivityContext) (any, error) { return false, nil })
	_ = r.AddActivityN(model.ActivityCutover, func(workflow.ActivityContext) (any, error) { cut = true; return nil, nil })
	md := wftest.Run(t, wftest.Start(t, r), model.WorkflowBackfill, "backfill_stuck",
		model.BackfillInput{Target: "b", Model: "m", Dim: 8})
	if md.RuntimeStatus != workflow.StatusFailed || cut {
		t.Fatalf("status=%s cutover=%v: an unready index must fail the backfill and leave the active collection alone", md.String(), cut)
	}
}

func TestReconcileStartsOneDetachedSweepPerTenant(t *testing.T) {
	var (
		mu    sync.Mutex
		swept []string
	)
	rec := &Reconciler{}
	r := workflow.NewRegistry()
	_ = r.AddWorkflowN(model.WorkflowReconcile, ReconcileWorkflow)
	_ = r.AddWorkflowN(model.WorkflowTenantSweep, TenantSweepWorkflow)
	_ = r.AddActivityN(model.ActivityListTenants, func(ctx workflow.ActivityContext) (any, error) {
		var after string
		_ = ctx.GetInput(&after)
		if after != "" {
			return []string{}, nil
		}
		return []string{"acme", "globex", "initech-eu"}, nil
	})
	_ = r.AddActivityN(model.ActivitySweepTenant, func(ctx workflow.ActivityContext) (any, error) {
		var in model.SweepInput
		_ = ctx.GetInput(&in)
		mu.Lock()
		swept = append(swept, in.TenantID)
		mu.Unlock()
		return model.SweepResult{TenantID: in.TenantID}, nil
	})
	_ = rec
	md := wftest.Run(t, wftest.Start(t, r), model.WorkflowReconcile, "reconcile_test", ReconcileInput{})
	var res map[string]any
	output(t, md, &res)
	if res["sweeps_started"] != float64(3) {
		t.Fatalf("result: %v", res)
	}
	// The sweeps are detached: the parent finished without waiting for them.
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		n := len(swept)
		mu.Unlock()
		if n == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d of 3 tenant sweeps ran: %v", n, swept)
		}
		time.Sleep(20 * time.Millisecond)
	}
	sort.Strings(swept)
	if strings.Join(swept, ",") != "acme,globex,initech-eu" {
		t.Fatalf("swept %v", swept)
	}
}
