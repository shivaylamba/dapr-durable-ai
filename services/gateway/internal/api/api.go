// Package api is the public HTTP API of the platform.
//
// The gateway holds no workflow logic. It authenticates the caller, validates
// input, records intent in MongoDB, and hands the work to a durable workflow in
// another app. Every handler scopes its reads and writes to the tenant in the
// caller's verified token.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dapr-durable-ai/pkg/auth"
	"dapr-durable-ai/pkg/blob"
	"dapr-durable-ai/pkg/chunker"
	"dapr-durable-ai/pkg/httpx"
	"dapr-durable-ai/pkg/ids"
	"dapr-durable-ai/pkg/model"
	"dapr-durable-ai/pkg/store"
)

// Store is the persistence the API needs.
type Store interface {
	CreateDocument(ctx context.Context, d model.Document) error
	GetDocument(ctx context.Context, tenantID, docID string) (model.Document, error)
	ListDocuments(ctx context.Context, tenantID string, limit int) ([]model.Document, error)
	UpdateDocument(ctx context.Context, tenantID, docID string, set bson.M) error
	MarkUploaded(ctx context.Context, tenantID, docID, etag string, size int64) (bool, error)
	CreateRun(ctx context.Context, r model.Run) error
	GetRun(ctx context.Context, tenantID, runID string) (model.Run, error)
	ListRuns(ctx context.Context, tenantID, sessionID string, limit int) ([]model.Run, error)
	SetRunStatus(ctx context.Context, tenantID, runID, status, message string) error
}

// Blobs is the object storage the API needs.
type Blobs interface {
	PresignPut(ctx context.Context, key, contentType string, ttl time.Duration) (string, error)
	Head(ctx context.Context, key string) (blob.Info, error)
	Delete(ctx context.Context, key string) error
}

// Publisher publishes events to the message broker. Events with the same key
// are delivered in order.
type Publisher interface {
	Publish(ctx context.Context, topic, key string, event any) error
}

// Workflows controls research workflows hosted by the agent app.
type Workflows interface {
	StartResearch(ctx context.Context, in model.ResearchInput) error
	Approve(ctx context.Context, runID string, ev model.ApprovalEvent) error
	Cancel(ctx context.Context, runID string) error
}

// Config holds API limits.
type Config struct {
	MaxDocumentBytes int64
	UploadURLTTL     time.Duration
	ApprovalTimeout  time.Duration
	AllowedOrigins   []string
}

// API implements the HTTP handlers.
type API struct {
	Store     Store
	Blobs     Blobs
	Publisher Publisher
	Workflows Workflows
	Hub       *Hub
	Cfg       Config
	Log       *slog.Logger
}

// Handler returns the routed, authenticated API.
func (a *API) Handler(v auth.Verifier) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/me", a.me)
	mux.HandleFunc("POST /v1/documents", a.createDocument)
	mux.HandleFunc("GET /v1/documents", a.listDocuments)
	mux.HandleFunc("GET /v1/documents/{id}", a.getDocument)
	mux.HandleFunc("POST /v1/documents/{id}/complete", a.completeDocument)
	mux.HandleFunc("DELETE /v1/documents/{id}", a.deleteDocument)
	mux.HandleFunc("POST /v1/research", a.startResearch)
	mux.HandleFunc("GET /v1/research", a.listResearch)
	mux.HandleFunc("GET /v1/research/{id}", a.getResearch)
	mux.HandleFunc("GET /v1/research/{id}/events", a.researchEvents)
	mux.HandleFunc("POST /v1/research/{id}/approval", a.approveResearch)
	mux.HandleFunc("DELETE /v1/research/{id}", a.cancelResearch)
	return httpx.Instrument(a.cors(auth.Middleware(v, httpx.Routed(mux))))
}

func (a *API) me(w http.ResponseWriter, r *http.Request) {
	id := auth.From(r.Context())
	httpx.JSON(w, http.StatusOK, map[string]any{"subject": id.Subject, "tenant": id.TenantID, "email": id.Email, "roles": id.Roles})
}

// ---- documents ----

type createDocumentRequest struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

type uploadTarget struct {
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	ExpiresIn int               `json:"expires_in"`
}

// createDocument registers a document and returns a presigned URL. The bytes
// go from the client straight to object storage and never pass through the
// gateway, so upload size and concurrency do not load the API.
func (a *API) createDocument(w http.ResponseWriter, r *http.Request) {
	id := auth.From(r.Context())
	var req createDocumentRequest
	if err := httpx.Decode(w, r, &req, 8<<10); err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Filename = strings.TrimSpace(req.Filename)
	if req.Filename == "" || len(req.Filename) > 255 {
		httpx.Error(w, http.StatusBadRequest, "filename is required and must be at most 255 characters")
		return
	}
	if !chunker.Supported(req.Filename, req.ContentType) {
		httpx.Error(w, http.StatusUnsupportedMediaType, "supported types: markdown, text, csv, json, html, pdf")
		return
	}
	if req.Size <= 0 || req.Size > a.Cfg.MaxDocumentBytes {
		httpx.Error(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("size must be between 1 and %d bytes", a.Cfg.MaxDocumentBytes))
		return
	}
	if req.ContentType == "" {
		req.ContentType = "application/octet-stream"
	}

	now := time.Now().UTC()
	docID := ids.NewDocID()
	doc := model.Document{ID: docID, TenantID: id.TenantID, OwnerID: id.Subject, Filename: req.Filename,
		ContentType: req.ContentType, ObjectKey: ids.ObjectKey(id.TenantID, docID, req.Filename),
		Size: req.Size, Status: model.DocPending, CreatedAt: now, UpdatedAt: now}
	url, err := a.Blobs.PresignPut(r.Context(), doc.ObjectKey, doc.ContentType, a.Cfg.UploadURLTTL)
	if err != nil {
		a.fail(w, r, "presign upload", err)
		return
	}
	if err := a.Store.CreateDocument(r.Context(), doc); err != nil {
		a.fail(w, r, "create document", err)
		return
	}
	httpx.JSON(w, http.StatusCreated, map[string]any{"document": doc, "upload": uploadTarget{
		Method: http.MethodPut, URL: url, Headers: map[string]string{"Content-Type": doc.ContentType},
		ExpiresIn: int(a.Cfg.UploadURLTTL.Seconds())}})
}

// completeDocument confirms the upload and requests ingestion by publishing an
// event. It is safe to call more than once: the ingest app derives the
// workflow instance ID from the document and its ETag, so repeats collapse.
func (a *API) completeDocument(w http.ResponseWriter, r *http.Request) {
	id := auth.From(r.Context())
	doc, ok := a.document(w, r, id)
	if !ok {
		return
	}
	if doc.Status == model.DocDeleting {
		httpx.Error(w, http.StatusConflict, "the document is being deleted")
		return
	}
	info, err := a.Blobs.Head(r.Context(), doc.ObjectKey)
	if errors.Is(err, blob.ErrNotFound) {
		httpx.Error(w, http.StatusConflict, "no upload found for this document yet")
		return
	}
	if err != nil {
		a.fail(w, r, "head object", err)
		return
	}
	// A presigned PUT cannot cap the body size, so the limit is enforced here.
	if info.Size > a.Cfg.MaxDocumentBytes {
		_ = a.Blobs.Delete(r.Context(), doc.ObjectKey)
		_ = a.Store.UpdateDocument(r.Context(), id.TenantID, doc.ID, bson.M{"status": model.DocFailed, "error": "uploaded object exceeds the size limit"})
		httpx.Error(w, http.StatusRequestEntityTooLarge, "uploaded object exceeds the size limit")
		return
	}
	changed, err := a.Store.MarkUploaded(r.Context(), id.TenantID, doc.ID, info.ETag, info.Size)
	if err != nil {
		a.fail(w, r, "mark uploaded", err)
		return
	}
	// The event is published even when nothing changed: an earlier call may
	// have updated the record and then failed to publish. Ingestion ignores
	// an event for a version it has already handled.
	ev := model.DocumentEvent{Type: model.EventUploaded, TenantID: id.TenantID, DocID: doc.ID, ObjectKey: doc.ObjectKey,
		ETag: info.ETag, ContentType: doc.ContentType, Filename: doc.Filename}
	if err := a.Publisher.Publish(r.Context(), model.TopicDocumentEvents, doc.ID, ev); err != nil {
		// The record says "uploaded", so the reconcile sweep will re-request
		// ingestion even if the client never retries.
		a.Log.Error("publish document event", "doc", doc.ID, "error", err)
		httpx.Error(w, http.StatusServiceUnavailable, "ingestion could not be queued; retry shortly")
		return
	}
	if changed {
		doc.Status, doc.Size, doc.ETag, doc.Error = model.DocUploaded, info.Size, info.ETag, ""
	}
	httpx.JSON(w, http.StatusAccepted, doc)
}

func (a *API) listDocuments(w http.ResponseWriter, r *http.Request) {
	docs, err := a.Store.ListDocuments(r.Context(), auth.From(r.Context()).TenantID, 100)
	if err != nil {
		a.fail(w, r, "list documents", err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"documents": docs})
}

func (a *API) getDocument(w http.ResponseWriter, r *http.Request) {
	if doc, ok := a.document(w, r, auth.From(r.Context())); ok {
		httpx.JSON(w, http.StatusOK, doc)
	}
}

func (a *API) deleteDocument(w http.ResponseWriter, r *http.Request) {
	id := auth.From(r.Context())
	doc, ok := a.document(w, r, id)
	if !ok {
		return
	}
	if err := a.Store.UpdateDocument(r.Context(), id.TenantID, doc.ID, bson.M{"status": model.DocDeleting}); err != nil {
		a.fail(w, r, "mark deleting", err)
		return
	}
	ev := model.DocumentEvent{Type: model.EventDeleted, TenantID: id.TenantID, DocID: doc.ID, ObjectKey: doc.ObjectKey}
	if err := a.Publisher.Publish(r.Context(), model.TopicDocumentEvents, doc.ID, ev); err != nil {
		a.Log.Error("publish delete event", "doc", doc.ID, "error", err)
		httpx.Error(w, http.StatusServiceUnavailable, "deletion could not be queued; retry shortly")
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// document loads the path's document for the caller's tenant. A document that
// belongs to another tenant is indistinguishable from one that does not exist.
func (a *API) document(w http.ResponseWriter, r *http.Request, id auth.Identity) (model.Document, bool) {
	doc, err := a.Store.GetDocument(r.Context(), id.TenantID, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		httpx.Error(w, http.StatusNotFound, "document not found")
		return doc, false
	}
	if err != nil {
		a.fail(w, r, "get document", err)
		return doc, false
	}
	return doc, true
}

// ---- research ----

type startResearchRequest struct {
	Question        string `json:"question"`
	SessionID       string `json:"session_id"`
	RequireApproval bool   `json:"require_approval"`
}

// startResearch records the run and starts ResearchWorkflow in the agent app.
// It returns as soon as the workflow is scheduled: the answer arrives over the
// events stream, and the run survives a restart of any component.
func (a *API) startResearch(w http.ResponseWriter, r *http.Request) {
	id := auth.From(r.Context())
	var req startResearchRequest
	if err := httpx.Decode(w, r, &req, 32<<10); err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Question = strings.TrimSpace(req.Question)
	if req.Question == "" || len(req.Question) > 4000 {
		httpx.Error(w, http.StatusBadRequest, "question must be between 1 and 4000 characters")
		return
	}
	if req.SessionID == "" {
		req.SessionID = "ses" + ids.NewDocID()
	} else if !sessionOK(req.SessionID) {
		httpx.Error(w, http.StatusBadRequest, "session_id must be 1-64 letters, digits or underscores")
		return
	}

	now := time.Now().UTC()
	run := model.Run{ID: ids.NewRunID(), TenantID: id.TenantID, UserID: id.Subject, SessionID: req.SessionID,
		Question: req.Question, Status: model.RunQueued, RequireApproval: req.RequireApproval,
		Steps:     []model.RunStep{{At: now, Kind: model.RunQueued, Message: "Queued"}},
		CreatedAt: now, UpdatedAt: now}
	if err := a.Store.CreateRun(r.Context(), run); err != nil {
		a.fail(w, r, "create run", err)
		return
	}
	in := model.ResearchInput{RunID: run.ID, TenantID: id.TenantID, UserID: id.Subject, SessionID: run.SessionID,
		Question: run.Question, RequireApproval: run.RequireApproval,
		ApprovalTimeoutSeconds: int(a.Cfg.ApprovalTimeout.Seconds())}
	if err := a.Workflows.StartResearch(r.Context(), in); err != nil {
		a.Log.Error("start research workflow", "run", run.ID, "error", err)
		_ = a.Store.SetRunStatus(context.WithoutCancel(r.Context()), id.TenantID, run.ID, model.RunFailed, "The run could not be started")
		httpx.Error(w, http.StatusServiceUnavailable, "the run could not be started; retry shortly")
		return
	}
	w.Header().Set("Location", "/v1/research/"+run.ID)
	httpx.JSON(w, http.StatusAccepted, run)
}

func (a *API) listResearch(w http.ResponseWriter, r *http.Request) {
	runs, err := a.Store.ListRuns(r.Context(), auth.From(r.Context()).TenantID, r.URL.Query().Get("session_id"), 50)
	if err != nil {
		a.fail(w, r, "list runs", err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (a *API) getResearch(w http.ResponseWriter, r *http.Request) {
	if run, ok := a.run(w, r, auth.From(r.Context())); ok {
		httpx.JSON(w, http.StatusOK, run)
	}
}

type approvalRequest struct {
	Approved bool   `json:"approved"`
	Comment  string `json:"comment"`
}

// approveResearch resumes a run that is waiting for a human decision by
// raising an external event on its workflow.
func (a *API) approveResearch(w http.ResponseWriter, r *http.Request) {
	id := auth.From(r.Context())
	if !id.HasRole("approver") {
		httpx.Error(w, http.StatusForbidden, "the approver role is required")
		return
	}
	var req approvalRequest
	if err := httpx.Decode(w, r, &req, 8<<10); err != nil || len(req.Comment) > 1000 {
		httpx.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	run, ok := a.run(w, r, id)
	if !ok {
		return
	}
	if run.Status != model.RunAwaitingApproval {
		httpx.Error(w, http.StatusConflict, "the run is not waiting for approval (status: "+run.Status+")")
		return
	}
	if err := a.Workflows.Approve(r.Context(), run.ID, model.ApprovalEvent{Approved: req.Approved, By: id.Subject, Comment: req.Comment}); err != nil {
		a.fail(w, r, "raise approval event", err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (a *API) cancelResearch(w http.ResponseWriter, r *http.Request) {
	id := auth.From(r.Context())
	run, ok := a.run(w, r, id)
	if !ok {
		return
	}
	if model.RunTerminal(run.Status) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := a.Workflows.Cancel(r.Context(), run.ID); err != nil {
		a.fail(w, r, "terminate workflow", err)
		return
	}
	if err := a.Store.SetRunStatus(r.Context(), id.TenantID, run.ID, model.RunCancelled, "Cancelled by "+id.Subject); err != nil {
		a.fail(w, r, "mark cancelled", err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// researchEvents streams a run's state as server-sent events until the run
// reaches a final status or the client disconnects.
func (a *API) researchEvents(w http.ResponseWriter, r *http.Request) {
	id := auth.From(r.Context())
	flusher, ok := w.(http.Flusher)
	if !ok {
		httpx.Error(w, http.StatusInternalServerError, "streaming is not supported")
		return
	}
	// Subscribe before reading the snapshot so no update can fall between them.
	updates, cancel := a.Hub.Subscribe(id.TenantID, r.PathValue("id"))
	defer cancel()
	run, found := a.run(w, r, id)
	if !found {
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	send := func(run model.Run) bool {
		b, _ := json.Marshal(run)
		if _, err := fmt.Fprintf(w, "event: run\ndata: %s\n\n", b); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	if !send(run) || model.RunTerminal(run.Status) {
		return
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case u := <-updates:
			// The change stream is shared by all tenants on this replica.
			// Re-check ownership on every event before it leaves the process.
			if u.TenantID != id.TenantID {
				continue
			}
			if !send(u) || model.RunTerminal(u.Status) {
				return
			}
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (a *API) run(w http.ResponseWriter, r *http.Request, id auth.Identity) (model.Run, bool) {
	run, err := a.Store.GetRun(r.Context(), id.TenantID, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		httpx.Error(w, http.StatusNotFound, "run not found")
		return run, false
	}
	if err != nil {
		a.fail(w, r, "get run", err)
		return run, false
	}
	return run, true
}

func sessionOK(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// fail logs an unexpected error with context and returns an opaque 500. The
// cause is never sent to the client.
func (a *API) fail(w http.ResponseWriter, r *http.Request, what string, err error) {
	a.Log.Error(what, "error", err, "path", r.URL.Path, "tenant", auth.From(r.Context()).TenantID)
	httpx.Error(w, http.StatusInternalServerError, "internal error")
}

// cors allows the configured browser origins to call the API. In production
// the UI is served from the same host and this list is empty.
func (a *API) cors(next http.Handler) http.Handler {
	allowed := map[string]bool{}
	for _, o := range a.Cfg.AllowedOrigins {
		if o = strings.TrimSpace(o); o != "" {
			allowed[o] = true
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" && allowed[origin] {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Max-Age", "600")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
