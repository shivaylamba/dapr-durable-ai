// Package model holds the types shared by every service: documents, chunks,
// events on the wire, and workflow inputs and outputs.
//
// Workflow inputs and outputs deliberately carry references (IDs, ranges,
// hashes) and never document text or vectors. Dapr stalls a workflow whose
// history plus pending events approaches the sidecar body limit (4 MiB by
// default), so payloads stay in MongoDB and only pointers travel.
package model

import "time"

// Dapr app IDs. Cross-app workflow calls and service invocation address these.
const (
	AppGateway   = "gateway"
	AppIngest    = "ingest"
	AppKnowledge = "knowledge"
	AppAgent     = "agent"
)

// Workflow and activity names. They are part of the durable contract: renaming
// one breaks every in-flight instance, so they are constants, not reflection.
const (
	WorkflowIngest      = "IngestWorkflow"
	WorkflowEmbedRange  = "EmbedRangeWorkflow"
	WorkflowDeleteDoc   = "DeleteDocumentWorkflow"
	WorkflowBackfill    = "BackfillWorkflow"
	WorkflowReconcile   = "ReconcileWorkflow"
	WorkflowTenantSweep = "TenantSweepWorkflow"
	WorkflowResearch    = "ResearchWorkflow"

	ActivityStageChunks   = "StageChunks"
	ActivityEmbedBatch    = "EmbedBatch" // hosted by the knowledge app
	ActivityIndexDocument = "IndexDocument"
	ActivityMarkFailed    = "MarkDocumentFailed"
	ActivityDeleteChunks  = "DeleteChunks"
	ActivityDeleteObject  = "DeleteObject"
	ActivityDeleteRecord  = "DeleteDocumentRecord"
	ActivityListTenants   = "ListTenants"
	ActivitySweepTenant   = "SweepTenant"
	ActivityEnsureIndex   = "EnsureTargetIndex" // hosted by the knowledge app
	ActivityReembedPage   = "ReembedPage"       // hosted by the knowledge app
	ActivityIndexReady    = "CheckIndexReady"   // hosted by the knowledge app
	ActivityCutover       = "CutoverActiveCollection"
)

// Pub/sub.
const (
	PubSubName          = "pubsub"
	TopicDocumentEvents = "documents.events"
	TopicDocumentDLQ    = "documents.events.dlq"
	TopicDocumentStatus = "documents.status"
)

// Document statuses.
const (
	DocPending   = "pending"   // upload URL issued, object not confirmed
	DocUploaded  = "uploaded"  // object confirmed, ingestion requested
	DocIngesting = "ingesting" // workflow running
	DocIndexed   = "indexed"
	DocFailed    = "failed"
	DocDeleting  = "deleting"
)

// Document is the system of record for an uploaded file.
type Document struct {
	ID             string    `bson:"_id" json:"id"`
	TenantID       string    `bson:"tenant_id" json:"tenant_id"`
	OwnerID        string    `bson:"owner_id" json:"owner_id"`
	Filename       string    `bson:"filename" json:"filename"`
	ContentType    string    `bson:"content_type" json:"content_type"`
	ObjectKey      string    `bson:"object_key" json:"-"`
	Size           int64     `bson:"size" json:"size"`
	ETag           string    `bson:"etag,omitempty" json:"etag,omitempty"`
	ContentHash    string    `bson:"content_hash,omitempty" json:"content_hash,omitempty"`
	Status         string    `bson:"status" json:"status"`
	ChunkCount     int       `bson:"chunk_count" json:"chunk_count"`
	IngestInstance string    `bson:"ingest_instance,omitempty" json:"ingest_instance,omitempty"`
	Error          string    `bson:"error,omitempty" json:"error,omitempty"`
	CreatedAt      time.Time `bson:"created_at" json:"created_at"`
	UpdatedAt      time.Time `bson:"updated_at" json:"updated_at"`
}

// StagedChunk is a chunk waiting for its embedding. Staging is keyed by the
// document content hash so two versions of a document never share rows.
type StagedChunk struct {
	ID          string            `bson:"_id"`
	TenantID    string            `bson:"tenant_id"`
	DocID       string            `bson:"doc_id"`
	ContentHash string            `bson:"content_hash"`
	Ordinal     int               `bson:"ordinal"`
	Text        string            `bson:"text"`
	Metadata    map[string]string `bson:"metadata,omitempty"`
	Embedding   []float32         `bson:"embedding,omitempty"`
	Model       string            `bson:"model,omitempty"`
	CreatedAt   time.Time         `bson:"created_at"`
}

// Chunk is a searchable unit in a knowledge collection.
type Chunk struct {
	ID          string            `bson:"_id" json:"chunk_id"`
	TenantID    string            `bson:"tenant_id" json:"-"`
	DocID       string            `bson:"doc_id" json:"doc_id"`
	ContentHash string            `bson:"content_hash" json:"-"`
	Ordinal     int               `bson:"ordinal" json:"ordinal"`
	Text        string            `bson:"text" json:"text"`
	Source      string            `bson:"source" json:"source"`
	Metadata    map[string]string `bson:"metadata,omitempty" json:"metadata,omitempty"`
	Embedding   []float32         `bson:"embedding" json:"-"`
	Model       string            `bson:"model" json:"-"`
	UpdatedAt   time.Time         `bson:"updated_at" json:"-"`
}

// ActiveConfig points readers and writers at the live knowledge collection.
// BackfillWorkflow fills a new collection and flips this pointer.
type ActiveConfig struct {
	ID         string    `bson:"_id" json:"-"`
	Collection string    `bson:"collection" json:"collection"`
	Index      string    `bson:"index" json:"index"`
	Model      string    `bson:"model" json:"model"`
	Dim        int       `bson:"dim" json:"dim"`
	UpdatedAt  time.Time `bson:"updated_at" json:"updated_at"`
}

// DocumentEvent is published on TopicDocumentEvents.
type DocumentEvent struct {
	Type        string `json:"type"` // "uploaded" | "deleted"
	TenantID    string `json:"tenant_id"`
	DocID       string `json:"doc_id"`
	ObjectKey   string `json:"object_key"`
	ETag        string `json:"etag,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Filename    string `json:"filename,omitempty"`
}

const (
	EventUploaded = "uploaded"
	EventDeleted  = "deleted"
)

// IngestInput starts IngestWorkflow.
type IngestInput struct {
	TenantID    string `json:"tenant_id"`
	DocID       string `json:"doc_id"`
	ObjectKey   string `json:"object_key"`
	ETag        string `json:"etag"`
	ContentType string `json:"content_type"`
	Filename    string `json:"filename"`
}

// StageInput is the StageChunks activity input.
type StageInput struct {
	IngestInput
	InstanceID string `json:"instance_id"`
}

// StageResult is recorded in workflow history, so the batch plan it carries is
// replay-stable even if the service is redeployed with different settings.
type StageResult struct {
	Status      string `json:"status"` // "staged" | "unchanged" | "empty" | "rejected"
	Reason      string `json:"reason,omitempty"`
	ContentHash string `json:"content_hash"`
	ChunkCount  int    `json:"chunk_count"`
	BatchSize   int    `json:"batch_size"`
	RangeSize   int    `json:"range_size"`
	Extractor   string `json:"extractor"`
}

const (
	StageStaged    = "staged"
	StageUnchanged = "unchanged"
	StageEmpty     = "empty"
	// StageRejected means the document can never be ingested (too large,
	// unsupported type). The workflow fails it without retrying.
	StageRejected = "rejected"
)

// EmbedRangeInput starts EmbedRangeWorkflow for chunks [From, To).
type EmbedRangeInput struct {
	TenantID    string `json:"tenant_id"`
	DocID       string `json:"doc_id"`
	ContentHash string `json:"content_hash"`
	From        int    `json:"from"`
	To          int    `json:"to"`
	BatchSize   int    `json:"batch_size"`
}

// EmbedBatchInput is the cross-app EmbedBatch activity input.
type EmbedBatchInput struct {
	TenantID    string `json:"tenant_id"`
	DocID       string `json:"doc_id"`
	ContentHash string `json:"content_hash"`
	From        int    `json:"from"`
	To          int    `json:"to"`
}

// EmbedResult reports work done by one batch or one range.
type EmbedResult struct {
	Embedded int `json:"embedded"`
	Skipped  int `json:"skipped"`
	Tokens   int `json:"tokens"`
}

// IndexInput is the IndexDocument activity input.
type IndexInput struct {
	TenantID    string `json:"tenant_id"`
	DocID       string `json:"doc_id"`
	ContentHash string `json:"content_hash"`
	ChunkCount  int    `json:"chunk_count"`
	InstanceID  string `json:"instance_id"`
	Filename    string `json:"filename"`
}

// IndexResult is the IndexDocument activity output.
type IndexResult struct {
	Status     string `json:"status"` // "indexed" | "superseded"
	Collection string `json:"collection"`
	Indexed    int    `json:"indexed"`
	Pruned     int    `json:"pruned"`
}

// DeleteInput starts DeleteDocumentWorkflow and is the input of its activities.
type DeleteInput struct {
	TenantID  string `json:"tenant_id"`
	DocID     string `json:"doc_id"`
	ObjectKey string `json:"object_key"`
}

// FailInput is the MarkDocumentFailed compensation input.
type FailInput struct {
	TenantID   string `json:"tenant_id"`
	DocID      string `json:"doc_id"`
	InstanceID string `json:"instance_id"`
	Reason     string `json:"reason"`
}

// IngestResult is the IngestWorkflow output.
type IngestResult struct {
	DocID      string `json:"doc_id"`
	Status     string `json:"status"`
	Chunks     int    `json:"chunks"`
	Embedded   int    `json:"embedded"`
	Skipped    int    `json:"skipped"`
	Tokens     int    `json:"tokens"`
	Collection string `json:"collection,omitempty"`
}

// Progress is written to the workflow custom status so operators and the API
// can see where a run is without reading history.
type Progress struct {
	Stage string `json:"stage"`
	Done  int    `json:"done"`
	Total int    `json:"total"`
}

// SearchRequest is the knowledge app's /search input. TenantID is set by the
// caller from a verified token and is never taken from model output.
type SearchRequest struct {
	TenantID string   `json:"tenant_id"`
	Query    string   `json:"query"`
	K        int      `json:"k,omitempty"`
	TopN     int      `json:"top_n,omitempty"`
	DocIDs   []string `json:"doc_ids,omitempty"`
}

// SearchHit is one retrieved chunk.
type SearchHit struct {
	ChunkID  string            `json:"chunk_id"`
	DocID    string            `json:"doc_id"`
	Ordinal  int               `json:"ordinal"`
	Text     string            `json:"text"`
	Source   string            `json:"source"`
	Score    float64           `json:"score"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// SearchResponse is the knowledge app's /search output.
type SearchResponse struct {
	Hits     []SearchHit `json:"hits"`
	Model    string      `json:"model"`
	Reranked bool        `json:"reranked"`
}

// ---- research runs ----

// Run statuses.
const (
	RunQueued           = "queued"
	RunPlanning         = "planning"
	RunAwaitingApproval = "awaiting_approval"
	RunResearching      = "researching"
	RunCompleted        = "completed"
	RunFailed           = "failed"
	RunRejected         = "rejected"  // a human declined the plan
	RunExpired          = "expired"   // nobody approved the plan in time
	RunCancelled        = "cancelled" // the user stopped the run
)

// RunTerminal reports whether a run status is final.
func RunTerminal(status string) bool {
	switch status {
	case RunCompleted, RunFailed, RunRejected, RunExpired, RunCancelled:
		return true
	}
	return false
}

// Run is one research request and everything the UI needs to show for it.
// The gateway creates it; the agent app's workflow activities update it.
type Run struct {
	ID              string     `bson:"_id" json:"id"`
	TenantID        string     `bson:"tenant_id" json:"-"`
	UserID          string     `bson:"user_id" json:"user_id"`
	SessionID       string     `bson:"session_id" json:"session_id"`
	Question        string     `bson:"question" json:"question"`
	Status          string     `bson:"status" json:"status"`
	RequireApproval bool       `bson:"require_approval" json:"require_approval"`
	Plan            []string   `bson:"plan,omitempty" json:"plan,omitempty"`
	Steps           []RunStep  `bson:"steps,omitempty" json:"steps,omitempty"`
	Answer          string     `bson:"answer,omitempty" json:"answer,omitempty"`
	Citations       []Citation `bson:"citations,omitempty" json:"citations,omitempty"`
	Error           string     `bson:"error,omitempty" json:"error,omitempty"`
	Model           string     `bson:"model,omitempty" json:"model,omitempty"`
	CreatedAt       time.Time  `bson:"created_at" json:"created_at"`
	UpdatedAt       time.Time  `bson:"updated_at" json:"updated_at"`
}

// RunStep is one progress entry.
type RunStep struct {
	At      time.Time `bson:"at" json:"at"`
	Kind    string    `bson:"kind" json:"kind"`
	Message string    `bson:"message" json:"message"`
}

// Citation ties a numbered reference in the answer to a stored chunk.
type Citation struct {
	N       int    `bson:"n" json:"n"`
	ChunkID string `bson:"chunk_id" json:"chunk_id"`
	DocID   string `bson:"doc_id" json:"doc_id"`
	Source  string `bson:"source" json:"source"`
	Snippet string `bson:"snippet,omitempty" json:"snippet,omitempty"`
}

// ResearchInput starts ResearchWorkflow in the agent app. The tenant and user
// come from the caller's verified token.
type ResearchInput struct {
	RunID                  string `json:"run_id"`
	TenantID               string `json:"tenant_id"`
	UserID                 string `json:"user_id"`
	SessionID              string `json:"session_id"`
	Question               string `json:"question"`
	RequireApproval        bool   `json:"require_approval"`
	ApprovalTimeoutSeconds int    `json:"approval_timeout_seconds"`
}

// ApprovalEvent is the payload of the external event that resumes a run
// waiting for plan approval.
type ApprovalEvent struct {
	Approved bool   `json:"approved"`
	By       string `json:"by"`
	Comment  string `json:"comment,omitempty"`
}

// EventApproval is the external event name ResearchWorkflow waits on.
const EventApproval = "plan_approval"

// ---- backfill ----

// BackfillInput starts BackfillWorkflow, which re-embeds the whole knowledge
// base into a new collection with a new model and then makes it the active one.
// Only Target, Model and Dim are set by the operator; the rest is carried
// between continue-as-new generations.
type BackfillInput struct {
	Target   string `json:"target"` // new knowledge collection, e.g. "knowledge_v2"
	Model    string `json:"model"`
	Dim      int    `json:"dim"`
	PageSize int    `json:"page_size,omitempty"`

	Source    string    `json:"source,omitempty"`
	Index     string    `json:"index,omitempty"`
	AfterID   string    `json:"after_id,omitempty"`
	Processed int       `json:"processed,omitempty"`
	StartedAt time.Time `json:"started_at,omitempty"`
}

// EnsureIndexInput is the EnsureTargetIndex activity input.
type EnsureIndexInput struct {
	Target string `json:"target"`
	Index  string `json:"index"`
	Model  string `json:"model"`
	Dim    int    `json:"dim"`
}

// EnsureIndexResult reports the collection that was active when the backfill began.
type EnsureIndexResult struct {
	Source string `json:"source"`
}

// ReembedInput is the ReembedPage activity input. Since, when set, restricts
// the page to chunks written at or after that time (the catch-up pass).
type ReembedInput struct {
	Source   string    `json:"source"`
	Target   string    `json:"target"`
	Model    string    `json:"model"`
	Dim      int       `json:"dim"`
	AfterID  string    `json:"after_id"`
	PageSize int       `json:"page_size"`
	Since    time.Time `json:"since,omitempty"`
}

// ReembedResult is the ReembedPage activity output.
type ReembedResult struct {
	Count  int    `json:"count"`
	LastID string `json:"last_id"`
	Tokens int    `json:"tokens"`
}

// IndexReadyInput is the CheckIndexReady activity input.
type IndexReadyInput struct {
	Collection string `json:"collection"`
	Index      string `json:"index"`
}

// BackfillResult is the BackfillWorkflow output.
type BackfillResult struct {
	Status    string `json:"status"`
	Target    string `json:"target"`
	Previous  string `json:"previous"`
	Processed int    `json:"processed"`
	CaughtUp  int    `json:"caught_up"`
}

// ---- reconcile ----

// SweepInput starts TenantSweepWorkflow.
type SweepInput struct {
	TenantID string `json:"tenant_id"`
}

// SweepResult reports the repairs one tenant sweep made.
type SweepResult struct {
	TenantID        string `json:"tenant_id"`
	Restarted       int    `json:"restarted"`        // stuck ingestions started again
	DeletesResumed  int    `json:"deletes_resumed"`  // stuck deletions started again
	AbandonedPurged int    `json:"abandoned_purged"` // upload URLs issued but never used
}

// JobReconcile is the name of the scheduled job that triggers ReconcileWorkflow.
const JobReconcile = "reconcile"
