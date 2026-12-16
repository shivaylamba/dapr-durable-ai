import { useRef, useState, type ChangeEvent, type DragEvent } from 'react';
import type { DocumentRecord } from '../api/types';
import type { DocumentsState, UploadItem } from '../hooks/useDocuments';
import { errorMessage, formatBytes, formatDateTime, plural } from '../lib/format';
import { DocumentStatusBadge } from './StatusBadge';

// A hint for the file picker only. The API decides what it accepts and its
// refusal is shown as is.
const ACCEPT = '.md,.markdown,.mdx,.txt,.log,.rst,.yaml,.yml,.csv,.tsv,.json,.html,.htm,.pdf';

const UPLOAD_PHASE: Record<UploadItem['phase'], string> = {
  registering: 'Registering…',
  uploading: 'Uploading to object storage…',
  confirming: 'Confirming upload…',
  failed: 'Upload failed',
};

export function DocumentsView({ documents, tenant }: { documents: DocumentsState; tenant: string }) {
  const input = useRef<HTMLInputElement>(null);
  const [dragging, setDragging] = useState(false);
  const { documents: list, loadError, loading, uploads } = documents;

  const choose = (event: ChangeEvent<HTMLInputElement>) => {
    const files = Array.from(event.target.files ?? []);
    // Reset so choosing the same file again fires a change event.
    event.target.value = '';
    if (files.length > 0) void documents.upload(files);
  };

  const drop = (event: DragEvent<HTMLDivElement>) => {
    event.preventDefault();
    setDragging(false);
    const files = Array.from(event.dataTransfer.files);
    if (files.length > 0) void documents.upload(files);
  };

  return (
    <section aria-labelledby="documents-title">
      <div className="page-head">
        <div>
          <h1 id="documents-title">Documents</h1>
          <p className="muted">
            Files uploaded to tenant <strong>{tenant}</strong>. The research agent reads only documents that are indexed.
          </p>
        </div>
        <button type="button" className="button secondary" onClick={() => void documents.refresh()} disabled={loading}>
          {loading ? 'Refreshing…' : 'Refresh'}
        </button>
      </div>

      <div
        className={dragging ? 'dropzone dragging' : 'dropzone'}
        onDragOver={(event) => {
          event.preventDefault();
          setDragging(true);
        }}
        onDragLeave={() => setDragging(false)}
        onDrop={drop}
      >
        <div>
          <p className="dropzone-title">Add documents</p>
          <p className="muted small">
            Markdown, plain text, CSV, JSON, HTML or PDF. Drop files here or choose them. Each file is split into chunks
            and indexed, which usually takes a few seconds.
          </p>
        </div>
        <button type="button" className="button" onClick={() => input.current?.click()}>
          Choose files
        </button>
        <input ref={input} type="file" multiple hidden accept={ACCEPT} onChange={choose} data-testid="file-input" />
      </div>

      {uploads.length > 0 && (
        <ul className="uploads" aria-label="Uploads in progress">
          {uploads.map((item) => (
            <li key={item.key} className={item.phase === 'failed' ? 'upload failed' : 'upload'}>
              <span className="upload-name break">{item.filename}</span>
              {item.phase === 'failed' ? (
                <>
                  <span className="upload-status" role="alert">
                    Upload failed: {item.error}
                  </span>
                  <button type="button" className="button secondary compact" onClick={() => documents.dismissUpload(item.key)}>
                    Dismiss
                  </button>
                </>
              ) : (
                <span className="upload-status muted" role="status">
                  <span className="spinner" aria-hidden="true" /> {UPLOAD_PHASE[item.phase]}
                </span>
              )}
            </li>
          ))}
        </ul>
      )}

      {loadError !== null && (
        <div className="notice danger" role="alert">
          <span>The document list could not be loaded: {loadError}</span>
          <button type="button" className="button secondary compact" onClick={() => void documents.refresh()}>
            Try again
          </button>
        </div>
      )}

      {list === null ? (
        loadError === null && (
          <p className="muted" role="status">
            Loading documents…
          </p>
        )
      ) : list.length === 0 ? (
        <div className="empty">
          <p>No documents in this tenant yet.</p>
          <p className="muted small">Add one above. Once it shows as indexed, the research agent can cite it.</p>
        </div>
      ) : (
        <>
          <p className="muted small list-summary" aria-live="polite">
            {plural(list.length, 'document')}, {list.filter((d) => d.status === 'indexed').length} indexed
          </p>
          <ul className="documents" data-testid="documents">
            {list.map((doc) => (
              <DocumentRow key={doc.id} doc={doc} onDelete={documents.remove} />
            ))}
          </ul>
        </>
      )}
    </section>
  );
}

function chunkSummary(doc: DocumentRecord): string {
  if (doc.status === 'indexed') return plural(doc.chunk_count, 'chunk');
  return doc.status === 'failed' ? 'Not indexed' : 'No chunks yet';
}

function DocumentRow({ doc, onDelete }: { doc: DocumentRecord; onDelete: (id: string) => Promise<void> }) {
  const [confirming, setConfirming] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const remove = () => {
    setDeleting(true);
    setError(null);
    onDelete(doc.id).catch((cause: unknown) => {
      setDeleting(false);
      setConfirming(false);
      setError(errorMessage(cause));
    });
  };

  return (
    <li className="document" data-testid="document" data-status={doc.status}>
      <div className="document-main">
        <span className="document-name break">{doc.filename}</span>
        <DocumentStatusBadge status={doc.status} />
      </div>
      <div className="document-meta muted small">
        <span>{chunkSummary(doc)}</span>
        <span>{formatBytes(doc.size)}</span>
        <span>Added {formatDateTime(doc.created_at)}</span>
      </div>
      <div className="document-actions">
        {confirming ? (
          <>
            <button type="button" className="button danger compact" onClick={remove} disabled={deleting} autoFocus>
              {deleting ? 'Deleting…' : 'Confirm delete'}
            </button>
            <button type="button" className="button secondary compact" onClick={() => setConfirming(false)} disabled={deleting}>
              Keep
            </button>
          </>
        ) : (
          <button
            type="button"
            className="button secondary compact"
            onClick={() => setConfirming(true)}
            aria-label={`Delete ${doc.filename}`}
          >
            Delete
          </button>
        )}
      </div>
      {doc.status === 'failed' && (
        <p className="document-note danger-text" role="alert">
          Ingestion failed: {doc.error ?? 'no reason was recorded.'}
        </p>
      )}
      {doc.status === 'pending' && (
        <p className="document-note muted small">
          Registered, but the file has not been confirmed in object storage. If its upload is not running above, delete
          it and upload again.
        </p>
      )}
      {error !== null && (
        <p className="document-note danger-text" role="alert">
          Could not delete: {error}
        </p>
      )}
    </li>
  );
}
