package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/dapr/durabletask-go/api"
	"github.com/dapr/durabletask-go/workflow"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"dapr-durable-ai/pkg/blob"
	"dapr-durable-ai/pkg/ids"
	"dapr-durable-ai/pkg/model"
	"dapr-durable-ai/pkg/store"
)

const tenantsPerGeneration = 200

// ReconcileInput carries the paging cursor between generations.
type ReconcileInput struct {
	After   string `json:"after"`
	Started int    `json:"started"`
	Stamp   string `json:"stamp"`
}

// ReconcileWorkflow is the safety net under the event-driven path. A scheduled
// job starts it; it starts one sweep per tenant.
//
// Each sweep is a detached workflow: it has no parent, so a slow or failing
// tenant cannot hold up or fail the others, and this workflow finishes as soon
// as the sweeps are scheduled.
func ReconcileWorkflow(ctx *workflow.WorkflowContext) (any, error) {
	var in ReconcileInput
	if err := ctx.GetInput(&in); err != nil {
		return nil, err
	}
	if in.Stamp == "" {
		in.Stamp = ctx.CurrentTimeUTC().Format("20060102T1504")
	}
	var tenants []string
	err := ctx.CallActivity(model.ActivityListTenants, workflow.WithActivityInput(in.After),
		workflow.WithActivityRetryPolicy(retryIO)).Await(&tenants)
	if err != nil {
		return nil, err
	}
	for _, t := range tenants {
		// Tenant IDs may contain characters instance IDs cannot, so the ID uses a hash.
		id := fmt.Sprintf("sweep_%s_%s", ids.Short(t, 16), in.Stamp)
		if _, err := ctx.ScheduleNewDetachedWorkflow(model.WorkflowTenantSweep,
			workflow.WithDetachedWorkflowInstanceID(id),
			workflow.WithDetachedWorkflowInput(model.SweepInput{TenantID: t})); err != nil {
			return nil, fmt.Errorf("schedule sweep for tenant %s: %w", t, err)
		}
		in.Started++
	}
	if len(tenants) == tenantsPerGeneration {
		in.After = tenants[len(tenants)-1]
		ctx.ContinueAsNew(in)
		return nil, nil
	}
	return map[string]any{"sweeps_started": in.Started, "stamp": in.Stamp}, nil
}

// TenantSweepWorkflow repairs one tenant's stuck documents.
func TenantSweepWorkflow(ctx *workflow.WorkflowContext) (any, error) {
	var in model.SweepInput
	if err := ctx.GetInput(&in); err != nil {
		return nil, err
	}
	var res model.SweepResult
	err := ctx.CallActivity(model.ActivitySweepTenant, workflow.WithActivityInput(in),
		workflow.WithActivityRetryPolicy(retryIO)).Await(&res)
	return res, err
}

// Reconciler holds the reconcile activities and the job trigger.
type Reconciler struct {
	Store  *store.Store
	Blob   *blob.Client
	Events *Events
	WF     *workflow.Client
	Log    *slog.Logger

	StuckAfter     time.Duration // how long a document may sit mid-pipeline before repair
	AbandonedAfter time.Duration // how long an unused upload URL's record is kept
}

// Register adds the reconcile workflows and activities to a registry.
func (r *Reconciler) Register(reg *workflow.Registry) error {
	return errors.Join(
		reg.AddWorkflowN(model.WorkflowReconcile, ReconcileWorkflow),
		reg.AddWorkflowN(model.WorkflowTenantSweep, TenantSweepWorkflow),
		reg.AddActivityN(model.ActivityListTenants, r.ListTenants),
		reg.AddActivityN(model.ActivitySweepTenant, r.SweepTenant),
	)
}

// ListTenants returns one page of tenant IDs.
func (r *Reconciler) ListTenants(actx workflow.ActivityContext) (any, error) {
	var after string
	if err := actx.GetInput(&after); err != nil {
		return nil, err
	}
	return r.Store.TenantsPage(actx.Context(), after, tenantsPerGeneration)
}

// SweepTenant finds documents that stopped moving and gets them moving again.
//
// The event-driven path loses work only in narrow windows: the broker was down
// when an upload was confirmed, a workflow failed before recording the failure,
// state was restored from a backup. This sweep closes those windows, which
// turns "at-least-once with rare losses" into "eventually always".
func (r *Reconciler) SweepTenant(actx workflow.ActivityContext) (any, error) {
	var in model.SweepInput
	if err := actx.GetInput(&in); err != nil {
		return nil, err
	}
	ctx := actx.Context()
	res := model.SweepResult{TenantID: in.TenantID}
	now := time.Now().UTC()

	stuck, err := r.Store.DocumentsInStatus(ctx, in.TenantID,
		[]string{model.DocUploaded, model.DocIngesting}, now.Add(-r.StuckAfter), 200)
	if err != nil {
		return nil, err
	}
	for _, d := range stuck {
		restarted, err := r.repairIngest(ctx, d)
		if err != nil {
			return nil, fmt.Errorf("repair document %s: %w", d.ID, err)
		}
		if restarted {
			res.Restarted++
		}
	}

	deleting, err := r.Store.DocumentsInStatus(ctx, in.TenantID, []string{model.DocDeleting}, now.Add(-r.StuckAfter), 200)
	if err != nil {
		return nil, err
	}
	for _, d := range deleting {
		if err := r.repairDelete(ctx, d); err != nil {
			return nil, fmt.Errorf("resume delete of %s: %w", d.ID, err)
		}
		res.DeletesResumed++
	}

	abandoned, err := r.Store.DocumentsInStatus(ctx, in.TenantID, []string{model.DocPending}, now.Add(-r.AbandonedAfter), 200)
	if err != nil {
		return nil, err
	}
	for _, d := range abandoned {
		_ = r.Blob.Delete(ctx, d.ObjectKey)
		if err := r.Store.DeleteDocumentRecord(ctx, d.TenantID, d.ID); err != nil {
			return nil, err
		}
		res.AbandonedPurged++
	}

	if res.Restarted+res.DeletesResumed+res.AbandonedPurged > 0 {
		r.Log.Warn("reconcile repaired documents", "tenant", in.TenantID, "restarted", res.Restarted,
			"deletes_resumed", res.DeletesResumed, "abandoned_purged", res.AbandonedPurged)
	}
	return res, nil
}

// repairIngest restarts ingestion of a stuck document unless a workflow is
// already working on it.
func (r *Reconciler) repairIngest(ctx context.Context, d model.Document) (bool, error) {
	if d.ETag == "" {
		return false, nil
	}
	id := ids.IngestInstance(d.ID, d.ETag)
	md, err := r.WF.FetchWorkflowMetadata(ctx, id)
	switch {
	case err != nil && !isNotFound(err):
		return false, err
	case err == nil && (md.RuntimeStatus == workflow.StatusRunning || md.RuntimeStatus == workflow.StatusPending ||
		md.RuntimeStatus == workflow.StatusSuspended):
		return false, nil // in progress: leave it alone
	case err == nil && md.RuntimeStatus == workflow.StatusCompleted:
		// The workflow says done but the document does not: clear the stale
		// instance so the same version can run again.
		if err := r.WF.PurgeWorkflowState(ctx, id, workflow.WithRecursivePurge(true)); err != nil && !isNotFound(err) {
			return false, err
		}
	}
	_, started, err := r.Events.StartIngest(ctx, model.DocumentEvent{Type: model.EventUploaded, TenantID: d.TenantID,
		DocID: d.ID, ObjectKey: d.ObjectKey, ETag: d.ETag, ContentType: d.ContentType, Filename: d.Filename})
	return started, err
}

func (r *Reconciler) repairDelete(ctx context.Context, d model.Document) error {
	id := ids.DeleteInstance(d.ID)
	if md, err := r.WF.FetchWorkflowMetadata(ctx, id); err == nil {
		if md.RuntimeStatus == workflow.StatusRunning || md.RuntimeStatus == workflow.StatusPending {
			return nil
		}
		if err := r.WF.PurgeWorkflowState(ctx, id); err != nil && !isNotFound(err) {
			return err
		}
	} else if !isNotFound(err) {
		return err
	}
	_, err := r.Events.StartDelete(ctx, model.DocumentEvent{Type: model.EventDeleted, TenantID: d.TenantID, DocID: d.ID, ObjectKey: d.ObjectKey})
	return err
}

func isNotFound(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, api.ErrInstanceNotFound) || status.Code(err) == codes.NotFound {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") || strings.Contains(msg, "no such instance")
}

// HandleJob is the HTTP handler Dapr calls when the reconcile job fires. The
// Scheduler delivers each trigger to one replica. The instance ID is derived
// from the minute, so a duplicate trigger starts nothing new.
func (r *Reconciler) HandleJob(w http.ResponseWriter, req *http.Request) {
	id := "reconcile_" + time.Now().UTC().Format("20060102T1504")
	_, err := r.WF.ScheduleWorkflow(req.Context(), model.WorkflowReconcile, workflow.WithInstanceID(id),
		workflow.WithInput(ReconcileInput{}), workflow.NewWorkflowOptions(api.WithEnforceUniqueInstanceID()))
	if err != nil && status.Code(err) != codes.AlreadyExists {
		r.Log.Error("start reconcile", "error", err)
		http.Error(w, "could not start reconcile", http.StatusInternalServerError)
		return
	}
	r.Log.Info("reconcile started", "instance", id)
	w.WriteHeader(http.StatusOK)
}
