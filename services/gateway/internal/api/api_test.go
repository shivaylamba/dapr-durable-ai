package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dapr-durable-ai/pkg/auth"
	"dapr-durable-ai/pkg/blob"
	"dapr-durable-ai/pkg/model"
	"dapr-durable-ai/pkg/store"
)

// fake is an in-memory stand-in for every dependency of the API.
type fake struct {
	mu         sync.Mutex
	docs       map[string]model.Document
	runs       map[string]model.Run
	objects    map[string]blob.Info
	published  []model.DocumentEvent
	keys       []string
	started    []model.ResearchInput
	approvals  []model.ApprovalEvent
	cancelled  []string
	publishErr error
	startErr   error
}

func newFake() *fake {
	return &fake{docs: map[string]model.Document{}, runs: map[string]model.Run{}, objects: map[string]blob.Info{}}
}

func (f *fake) CreateDocument(_ context.Context, d model.Document) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.docs[d.ID] = d
	return nil
}
func (f *fake) GetDocument(_ context.Context, tenant, id string) (model.Document, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.docs[id]
	if !ok || d.TenantID != tenant {
		return model.Document{}, store.ErrNotFound
	}
	return d, nil
}
func (f *fake) ListDocuments(_ context.Context, tenant string, _ int) ([]model.Document, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []model.Document{}
	for _, d := range f.docs {
		if d.TenantID == tenant {
			out = append(out, d)
		}
	}
	return out, nil
}
func (f *fake) UpdateDocument(_ context.Context, tenant, id string, set bson.M) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.docs[id]
	if !ok || d.TenantID != tenant {
		return store.ErrNotFound
	}
	if s, ok := set["status"].(string); ok {
		d.Status = s
	}
	f.docs[id] = d
	return nil
}
func (f *fake) MarkUploaded(_ context.Context, tenant, id, etag string, size int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.docs[id]
	if !ok || d.TenantID != tenant {
		return false, nil
	}
	if d.ETag == etag && d.Status != model.DocPending && d.Status != model.DocFailed {
		return false, nil
	}
	d.Status, d.ETag, d.Size = model.DocUploaded, etag, size
	f.docs[id] = d
	return true, nil
}
func (f *fake) CreateRun(_ context.Context, r model.Run) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[r.ID] = r
	return nil
}
func (f *fake) GetRun(_ context.Context, tenant, id string) (model.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.runs[id]
	if !ok || r.TenantID != tenant {
		return model.Run{}, store.ErrNotFound
	}
	return r, nil
}
func (f *fake) ListRuns(_ context.Context, tenant, _ string, _ int) ([]model.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []model.Run{}
	for _, r := range f.runs {
		if r.TenantID == tenant {
			out = append(out, r)
		}
	}
	return out, nil
}
func (f *fake) SetRunStatus(_ context.Context, tenant, id, status, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.runs[id]; ok && r.TenantID == tenant {
		r.Status = status
		f.runs[id] = r
	}
	return nil
}
func (f *fake) PresignPut(_ context.Context, key, _ string, _ time.Duration) (string, error) {
	return "https://objects.test/" + key + "?sig=1", nil
}
func (f *fake) Head(_ context.Context, key string) (blob.Info, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	info, ok := f.objects[key]
	if !ok {
		return blob.Info{}, blob.ErrNotFound
	}
	return info, nil
}
func (f *fake) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, key)
	return nil
}
func (f *fake) Publish(_ context.Context, _ string, key string, ev any) error {
	if f.publishErr != nil {
		return f.publishErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.published = append(f.published, ev.(model.DocumentEvent))
	f.keys = append(f.keys, key)
	return nil
}
func (f *fake) StartResearch(_ context.Context, in model.ResearchInput) error {
	if f.startErr != nil {
		return f.startErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, in)
	return nil
}
func (f *fake) Approve(_ context.Context, _ string, ev model.ApprovalEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.approvals = append(f.approvals, ev)
	return nil
}
func (f *fake) Cancel(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled = append(f.cancelled, id)
	return nil
}

// viewer verifies tokens like the dev verifier but grants only the "user" role.
type viewer struct{}

func (viewer) Verify(_ context.Context, raw string) (auth.Identity, error) {
	parts := strings.Split(raw, ":")
	if len(parts) != 2 {
		return auth.Identity{}, auth.ErrUnauthenticated
	}
	return auth.Identity{Subject: parts[1], TenantID: parts[0], Roles: []string{"user"}}, nil
}

func setup(t *testing.T) (*fake, *API, http.Handler) {
	t.Helper()
	f := newFake()
	a := &API{Store: f, Blobs: f, Publisher: f, Workflows: f, Hub: NewHub(),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Cfg: Config{MaxDocumentBytes: 1000, UploadURLTTL: time.Minute, ApprovalTimeout: time.Hour}}
	return f, a, a.Handler(auth.NewDev())
}

func call(h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

const alice, bob = "dev:acme:alice", "dev:globex:bob"

func TestDocumentLifecycleBelongsToTheCallersTenant(t *testing.T) {
	f, _, h := setup(t)
	rec := call(h, "POST", "/v1/documents", alice, map[string]any{"filename": "../../notes.md", "content_type": "text/markdown", "size": 10})
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var created struct {
		Document model.Document `json:"document"`
		Upload   uploadTarget   `json:"upload"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	doc := f.docs[created.Document.ID]
	if doc.TenantID != "acme" || doc.OwnerID != "alice" || doc.Status != model.DocPending {
		t.Fatalf("stored document: %+v", doc)
	}
	if !strings.HasPrefix(doc.ObjectKey, "acme/"+doc.ID+"/") || strings.Contains(doc.ObjectKey, "..") {
		t.Fatalf("object key must be confined to the tenant's prefix: %q", doc.ObjectKey)
	}
	if !strings.Contains(created.Upload.URL, doc.ObjectKey) || created.Upload.Method != "PUT" {
		t.Fatalf("upload target: %+v", created.Upload)
	}

	if rec := call(h, "POST", "/v1/documents/"+doc.ID+"/complete", alice, nil); rec.Code != 409 {
		t.Fatalf("complete before upload: %d, want 409", rec.Code)
	}
	f.objects[doc.ObjectKey] = blob.Info{Size: 10, ETag: "e1"}

	for _, path := range []string{"/v1/documents/" + doc.ID, "/v1/documents/" + doc.ID + "/complete"} {
		method := map[bool]string{true: "POST", false: "GET"}[strings.HasSuffix(path, "/complete")]
		if rec := call(h, method, path, bob, nil); rec.Code != 404 {
			t.Fatalf("other tenant %s %s: %d, want 404", method, path, rec.Code)
		}
	}
	if rec := call(h, "DELETE", "/v1/documents/"+doc.ID, bob, nil); rec.Code != 404 || len(f.published) != 0 {
		t.Fatalf("other tenant delete: %d published=%d", rec.Code, len(f.published))
	}

	if rec := call(h, "POST", "/v1/documents/"+doc.ID+"/complete", alice, nil); rec.Code != 202 {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body)
	}
	if len(f.published) != 1 || f.published[0].TenantID != "acme" || f.published[0].ETag != "e1" || f.keys[0] != doc.ID {
		t.Fatalf("event: %+v key=%v", f.published, f.keys)
	}
	if f.docs[doc.ID].Status != model.DocUploaded {
		t.Fatalf("status = %s", f.docs[doc.ID].Status)
	}

	// Once indexed, confirming the same upload again must not move it back.
	d := f.docs[doc.ID]
	d.Status = model.DocIndexed
	f.docs[doc.ID] = d
	if rec := call(h, "POST", "/v1/documents/"+doc.ID+"/complete", alice, nil); rec.Code != 202 || f.docs[doc.ID].Status != model.DocIndexed {
		t.Fatalf("repeat complete: %d status=%s", rec.Code, f.docs[doc.ID].Status)
	}

	var list struct {
		Documents []model.Document `json:"documents"`
	}
	_ = json.Unmarshal(call(h, "GET", "/v1/documents", bob, nil).Body.Bytes(), &list)
	if len(list.Documents) != 0 {
		t.Fatalf("other tenant sees %d documents", len(list.Documents))
	}
}

func TestOversizedUploadIsRejectedAfterTheFact(t *testing.T) {
	f, _, h := setup(t)
	rec := call(h, "POST", "/v1/documents", alice, map[string]any{"filename": "a.md", "size": 10})
	var created struct {
		Document model.Document `json:"document"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	key := f.docs[created.Document.ID].ObjectKey
	f.objects[key] = blob.Info{Size: 5000, ETag: "big"} // the client lied about the size
	if rec := call(h, "POST", "/v1/documents/"+created.Document.ID+"/complete", alice, nil); rec.Code != 413 {
		t.Fatalf("got %d, want 413", rec.Code)
	}
	if _, still := f.objects[key]; still || len(f.published) != 0 || f.docs[created.Document.ID].Status != model.DocFailed {
		t.Fatalf("an oversized object must be deleted, not ingested, and the document marked failed")
	}
}

func TestBrokerOutageIsReportedNotSwallowed(t *testing.T) {
	f, _, h := setup(t)
	rec := call(h, "POST", "/v1/documents", alice, map[string]any{"filename": "a.md", "size": 10})
	var created struct {
		Document model.Document `json:"document"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	f.objects[f.docs[created.Document.ID].ObjectKey] = blob.Info{Size: 10, ETag: "e"}
	f.publishErr = errors.New("kafka unavailable")
	if rec := call(h, "POST", "/v1/documents/"+created.Document.ID+"/complete", alice, nil); rec.Code != 503 {
		t.Fatalf("got %d, want 503", rec.Code)
	}
	// The record still says "uploaded", which is what the reconcile sweep looks for.
	if f.docs[created.Document.ID].Status != model.DocUploaded {
		t.Fatalf("status = %s", f.docs[created.Document.ID].Status)
	}
}

func TestResearchTakesTenantAndUserFromTheToken(t *testing.T) {
	f, _, h := setup(t)
	rec := call(h, "POST", "/v1/research", alice, map[string]any{"question": "  How do timers work?  ", "require_approval": true})
	if rec.Code != 202 {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	if len(f.started) != 1 {
		t.Fatal("workflow not started")
	}
	in := f.started[0]
	if in.TenantID != "acme" || in.UserID != "alice" || in.Question != "How do timers work?" || !in.RequireApproval || in.ApprovalTimeoutSeconds != 3600 {
		t.Fatalf("workflow input: %+v", in)
	}
	if rec := call(h, "POST", "/v1/research", alice, map[string]any{"question": "q", "tenant_id": "globex"}); rec.Code != 400 {
		t.Fatalf("a tenant in the body must be refused, got %d", rec.Code)
	}
	for _, tc := range []struct{ method, path string }{{"GET", ""}, {"GET", "/events"}, {"DELETE", ""}} {
		if rec := call(h, tc.method, "/v1/research/"+in.RunID+tc.path, bob, nil); rec.Code != 404 {
			t.Fatalf("other tenant %s %s: %d, want 404", tc.method, tc.path, rec.Code)
		}
	}
	if len(f.cancelled) != 0 {
		t.Fatal("another tenant cancelled the run")
	}
}

func TestWorkflowStartFailureMarksTheRunFailed(t *testing.T) {
	f, _, h := setup(t)
	f.startErr = errors.New("sidecar unavailable")
	if rec := call(h, "POST", "/v1/research", alice, map[string]any{"question": "q"}); rec.Code != 503 {
		t.Fatalf("got %d, want 503", rec.Code)
	}
	for _, r := range f.runs {
		if r.Status != model.RunFailed {
			t.Fatalf("a run that never started must not stay queued: %s", r.Status)
		}
	}
}

func TestApprovalNeedsTheRoleAndTheRightState(t *testing.T) {
	f, a, h := setup(t)
	now := time.Now()
	f.runs["run1"] = model.Run{ID: "run1", TenantID: "acme", Status: model.RunAwaitingApproval, CreatedAt: now}
	f.runs["run2"] = model.Run{ID: "run2", TenantID: "acme", Status: model.RunResearching, CreatedAt: now}

	noRole := a.Handler(viewer{})
	if rec := call(noRole, "POST", "/v1/research/run1/approval", "acme:carol", map[string]any{"approved": true}); rec.Code != 403 || len(f.approvals) != 0 {
		t.Fatalf("without the approver role: %d approvals=%d", rec.Code, len(f.approvals))
	}
	if rec := call(h, "POST", "/v1/research/run2/approval", alice, map[string]any{"approved": true}); rec.Code != 409 {
		t.Fatalf("not awaiting approval: %d, want 409", rec.Code)
	}
	if rec := call(h, "POST", "/v1/research/run1/approval", bob, map[string]any{"approved": true}); rec.Code != 404 {
		t.Fatalf("approver from another tenant: %d, want 404", rec.Code)
	}
	if rec := call(h, "POST", "/v1/research/run1/approval", alice, map[string]any{"approved": false, "comment": "no"}); rec.Code != 202 {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	if len(f.approvals) != 1 || f.approvals[0].Approved || f.approvals[0].By != "alice" {
		t.Fatalf("approvals: %+v", f.approvals)
	}
}

func TestEventStreamSendsOnlyTheCallersRuns(t *testing.T) {
	f, a, h := setup(t)
	f.runs["run1"] = model.Run{ID: "run1", TenantID: "acme", Status: model.RunResearching}
	srv := httptest.NewServer(h)
	defer srv.Close()

	req, _ := http.NewRequest("GET", srv.URL+"/v1/research/run1/events", nil)
	req.Header.Set("Authorization", "Bearer "+alice)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	events := make(chan model.Run, 8)
	go func() {
		defer close(events)
		sc := bufio.NewScanner(res.Body)
		for sc.Scan() {
			if line := sc.Text(); strings.HasPrefix(line, "data: ") {
				var r model.Run
				_ = json.Unmarshal([]byte(line[6:]), &r)
				events <- r
			}
		}
	}()
	next := func() model.Run {
		select {
		case r, ok := <-events:
			if !ok {
				t.Fatal("stream closed early")
			}
			return r
		case <-time.After(5 * time.Second):
			t.Fatal("no event")
		}
		return model.Run{}
	}
	if first := next(); first.Status != model.RunResearching {
		t.Fatalf("snapshot: %+v", first)
	}
	for a.Hub.Subscribers() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	// The change stream is shared across tenants. An update that carries this
	// run's ID but another tenant must never reach this connection.
	a.Hub.Publish(model.Run{ID: "run1", TenantID: "globex", Status: model.RunResearching, Answer: "another tenant's data"})
	a.Hub.Publish(model.Run{ID: "run1", TenantID: "acme", Status: model.RunCompleted, Answer: "done"})
	last := next()
	if last.Answer != "done" || last.Status != model.RunCompleted {
		t.Fatalf("received %+v", last)
	}
	if _, open := <-events; open {
		t.Fatal("the stream must end when the run is final")
	}
}

func TestHubNeverBlocksOnASlowSubscriber(t *testing.T) {
	h := NewHub()
	ch, cancel := h.Subscribe("acme", "r")
	defer cancel()
	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			h.Publish(model.Run{ID: "r", Answer: strings.Repeat("x", i%7)})
		}
		h.Publish(model.Run{ID: "r", Status: model.RunCompleted})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Publish blocked on a subscriber that was not reading")
	}
	var last model.Run
	for len(ch) > 0 {
		last = <-ch
	}
	if last.Status != model.RunCompleted {
		t.Fatalf("the newest state must survive: %+v", last)
	}
}

// source is a change stream the test controls.
type source struct {
	*fake
	opened chan func(model.Run)
	fail   chan error
}

func (s *source) WatchRuns(ctx context.Context, ready func(), fn func(model.Run)) error {
	ready()
	s.opened <- fn
	select {
	case err := <-s.fail:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestHubResyncsSubscribersWhenTheChangeStreamReconnects(t *testing.T) {
	f := newFake()
	f.runs["run1"] = model.Run{ID: "run1", TenantID: "acme", Status: model.RunResearching}
	src := &source{fake: f, opened: make(chan func(model.Run), 4), fail: make(chan error)}
	h := NewHub()
	ch, cancel := h.Subscribe("acme", "run1")
	defer cancel()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go h.Run(ctx, src, slog.New(slog.NewTextHandler(io.Discard, nil)))

	read := func() model.Run {
		select {
		case r := <-ch:
			return r
		case <-time.After(5 * time.Second):
			t.Fatal("no update delivered")
		}
		return model.Run{}
	}
	<-src.opened
	if got := read(); got.Status != model.RunResearching {
		t.Fatalf("first resync: %+v", got)
	}
	// The stream drops, and the run finishes while it is down: no change event
	// for that update will ever arrive.
	f.mu.Lock()
	f.runs["run1"] = model.Run{ID: "run1", TenantID: "acme", Status: model.RunCompleted, Answer: "done"}
	f.mu.Unlock()
	src.fail <- errors.New("stream lost")
	<-src.opened
	if got := read(); got.Status != model.RunCompleted || got.Answer != "done" {
		t.Fatalf("a subscriber must receive the state it missed: %+v", got)
	}
}
