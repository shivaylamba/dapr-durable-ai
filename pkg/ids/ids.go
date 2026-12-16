// Package ids builds the identifiers the system relies on for idempotency.
package ids

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var tenantRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

// ValidTenant reports whether s is usable as a tenant identifier. Tenant IDs
// end up in object keys, workflow instance IDs and query filters, so the
// alphabet is restricted here once rather than escaped everywhere.
func ValidTenant(s string) bool { return tenantRe.MatchString(s) }

// NewDocID returns a time-ordered, URL-safe document ID.
func NewDocID() string {
	var b [10]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%011x%s", time.Now().UnixMilli(), hex.EncodeToString(b[:]))[:26]
}

// NewRunID returns an ID for a research run.
func NewRunID() string { return "run" + NewDocID() }

// Short hashes s to n hex characters.
func Short(s string, n int) string {
	sum := sha256.Sum256([]byte(s))
	h := hex.EncodeToString(sum[:])
	if n > len(h) {
		n = len(h)
	}
	return h[:n]
}

// ObjectKey is where a document's bytes live in the bucket.
func ObjectKey(tenantID, docID, filename string) string {
	return tenantID + "/" + docID + "/" + SafeName(filename)
}

var unsafeRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// SafeName reduces a client-supplied filename to a safe object key segment.
func SafeName(name string) string {
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	name = strings.Trim(unsafeRe.ReplaceAllString(name, "_"), "._")
	if name == "" {
		return "file"
	}
	if len(name) > 120 {
		name = name[len(name)-120:]
	}
	return name
}

// Dapr accepts only letters, digits and underscores in instance IDs.

// IngestInstance is the IngestWorkflow instance ID for one version of one
// document. The same upload event delivered twice maps to the same instance,
// which is how at-least-once pub/sub delivery becomes exactly-once ingestion.
func IngestInstance(docID, etag string) string {
	return "ingest_" + docID + "_" + Short(strings.Trim(etag, `"`), 12)
}

// DeleteInstance is the DeleteDocumentWorkflow instance ID for a document.
func DeleteInstance(docID string) string { return "delete_" + docID }

// StagedChunkID keys a staged chunk by document version and position.
func StagedChunkID(docID, contentHash string, ordinal int) string {
	h := contentHash
	if len(h) > 12 {
		h = h[:12]
	}
	return fmt.Sprintf("%s:%s:%06d", docID, h, ordinal)
}

// ChunkID keys a searchable chunk by document and position, so re-ingesting a
// document overwrites its chunks in place.
func ChunkID(docID string, ordinal int) string { return fmt.Sprintf("%s:%06d", docID, ordinal) }
