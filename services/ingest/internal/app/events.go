package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/dapr/durabletask-go/api"
	"github.com/dapr/durabletask-go/workflow"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"dapr-durable-ai/pkg/daprx"
	"dapr-durable-ai/pkg/ids"
	"dapr-durable-ai/pkg/model"
)

// Events turns document events from pub/sub into workflow instances.
type Events struct {
	WF  *workflow.Client
	Log *slog.Logger
}

// errInvalid marks an event that can never be processed.
var errInvalid = errors.New("invalid event")

// Handle is the pub/sub handler for document events. Pub/sub delivery is
// at-least-once, so the same event can arrive more than once and the handler
// maps every delivery of it to the same workflow instance ID.
func (e *Events) Handle(ctx context.Context, ev model.DocumentEvent, meta daprx.CloudEvent) (string, error) {
	var (
		id  string
		err error
	)
	switch ev.Type {
	case model.EventUploaded:
		id, _, err = e.StartIngest(ctx, ev)
	case model.EventDeleted:
		id, err = e.StartDelete(ctx, ev)
	default:
		err = fmt.Errorf("%w: unknown type %q", errInvalid, ev.Type)
	}
	switch {
	case err == nil:
		e.Log.Info("document event handled", "type", ev.Type, "tenant", ev.TenantID, "doc", ev.DocID, "instance", id, "event_id", meta.ID)
		return daprx.StatusSuccess, nil
	case errors.Is(err, errInvalid):
		return daprx.StatusDrop, err // goes to the dead letter topic
	default:
		return daprx.StatusRetry, err
	}
}

// StartIngest schedules IngestWorkflow for one version of a document. It
// reports started=false when that version is already running or done.
func (e *Events) StartIngest(ctx context.Context, ev model.DocumentEvent) (id string, started bool, err error) {
	if !ids.ValidTenant(ev.TenantID) || ev.DocID == "" || ev.ObjectKey == "" || ev.ETag == "" {
		return "", false, fmt.Errorf("%w: tenant, doc, object key and etag are required", errInvalid)
	}
	id = ids.IngestInstance(ev.DocID, ev.ETag)
	in := model.IngestInput{TenantID: ev.TenantID, DocID: ev.DocID, ObjectKey: ev.ObjectKey, ETag: ev.ETag,
		ContentType: ev.ContentType, Filename: ev.Filename}

	schedule := func() error {
		_, err := e.WF.ScheduleWorkflow(ctx, model.WorkflowIngest,
			workflow.WithInstanceID(id), workflow.WithInput(in),
			workflow.NewWorkflowOptions(api.WithEnforceUniqueInstanceID()))
		return err
	}
	err = schedule()
	if err == nil {
		return id, true, nil
	}
	if status.Code(err) != codes.AlreadyExists {
		return id, false, fmt.Errorf("schedule %s: %w", id, err)
	}

	// The instance exists. A running or completed one means this is a duplicate
	// delivery. A failed one means the user is retrying the same bytes, so
	// clear the old run and start again.
	md, err := e.WF.FetchWorkflowMetadata(ctx, id)
	if err != nil {
		return id, false, fmt.Errorf("fetch %s: %w", id, err)
	}
	if md.RuntimeStatus != workflow.StatusFailed && md.RuntimeStatus != workflow.StatusTerminated {
		return id, false, nil
	}
	if err := e.WF.PurgeWorkflowState(ctx, id, workflow.WithRecursivePurge(true)); err != nil {
		return id, false, fmt.Errorf("purge %s: %w", id, err)
	}
	if err := schedule(); err != nil && status.Code(err) != codes.AlreadyExists {
		return id, false, fmt.Errorf("reschedule %s: %w", id, err)
	}
	return id, true, nil
}

// StartDelete schedules DeleteDocumentWorkflow. Deleting twice is harmless.
func (e *Events) StartDelete(ctx context.Context, ev model.DocumentEvent) (string, error) {
	if !ids.ValidTenant(ev.TenantID) || ev.DocID == "" {
		return "", fmt.Errorf("%w: tenant and doc are required", errInvalid)
	}
	id := ids.DeleteInstance(ev.DocID)
	_, err := e.WF.ScheduleWorkflow(ctx, model.WorkflowDeleteDoc, workflow.WithInstanceID(id),
		workflow.WithInput(model.DeleteInput{TenantID: ev.TenantID, DocID: ev.DocID, ObjectKey: ev.ObjectKey}),
		workflow.NewWorkflowOptions(api.WithEnforceUniqueInstanceID()))
	if err != nil && status.Code(err) != codes.AlreadyExists {
		return id, fmt.Errorf("schedule %s: %w", id, err)
	}
	return id, nil
}
