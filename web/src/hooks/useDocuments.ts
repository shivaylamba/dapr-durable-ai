import { useCallback, useEffect, useRef, useState } from 'react';
import type { DocumentRecord } from '../api/types';
import { useApp } from '../context';
import { errorMessage } from '../lib/format';
import { resolveUploadUrl } from '../lib/uploadUrl';

export type UploadPhase = 'registering' | 'uploading' | 'confirming' | 'failed';

export interface UploadItem {
  key: string;
  filename: string;
  phase: UploadPhase;
  error?: string;
}

export interface DocumentsState {
  /** Null until the first load succeeds. */
  documents: DocumentRecord[] | null;
  loadError: string | null;
  loading: boolean;
  uploads: UploadItem[];
  refresh: () => Promise<void>;
  upload: (files: File[]) => Promise<void>;
  remove: (id: string) => Promise<void>;
  dismissUpload: (key: string) => void;
}

const POLL_MS = 2000;

/** Ingestion is asynchronous: these statuses change without any action by the user. */
function inProgress(doc: DocumentRecord): boolean {
  return doc.status === 'uploaded' || doc.status === 'ingesting';
}

export function useDocuments(): DocumentsState {
  const { api, config } = useApp();
  const [documents, setDocuments] = useState<DocumentRecord[] | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [uploads, setUploads] = useState<UploadItem[]>([]);
  const latestRequest = useRef(0);
  const uploadSeq = useRef(0);

  const load = useCallback((): Promise<void> => {
    const request = ++latestRequest.current;
    // A slower, older response must not overwrite a newer one.
    const current = () => request === latestRequest.current;
    return api.listDocuments().then(
      (next) => {
        if (!current()) return;
        setDocuments(next);
        setLoadError(null);
        setLoading(false);
      },
      (error: unknown) => {
        if (!current()) return;
        setLoadError(errorMessage(error));
        setLoading(false);
      },
    );
  }, [api]);

  /** A load the user asked for: the Refresh button shows it. Background polls call load directly. */
  const refresh = useCallback(() => {
    setLoading(true);
    return load();
  }, [load]);

  useEffect(() => {
    void load();
  }, [load]);

  const busy = uploads.some((u) => u.phase !== 'failed') || (documents?.some(inProgress) ?? false);
  useEffect(() => {
    if (!busy) return;
    const timer = window.setInterval(() => {
      if (document.visibilityState === 'visible') void load();
    }, POLL_MS);
    return () => window.clearInterval(timer);
  }, [busy, load]);

  const patchUpload = useCallback((key: string, patch: Partial<UploadItem>) => {
    setUploads((items) => items.map((item) => (item.key === key ? { ...item, ...patch } : item)));
  }, []);

  const uploadOne = useCallback(
    async (key: string, file: File) => {
      let documentId: string | null = null;
      try {
        const created = await api.createDocument({ filename: file.name, contentType: file.type, size: file.size });
        documentId = created.document.id;
        patchUpload(key, { phase: 'uploading' });
        void load();

        // The bytes go straight to object storage. The presigned URL is the
        // credential, so the API access token is deliberately not sent.
        const url = resolveUploadUrl(created.upload.url, window.location.origin, config.uploadProxyOrigins);
        const stored = await fetch(url, {
          method: created.upload.method,
          headers: created.upload.headers,
          body: file,
          credentials: 'omit',
        });
        if (!stored.ok) throw new Error(`Object storage rejected the upload (HTTP ${stored.status}).`);

        patchUpload(key, { phase: 'confirming' });
        await api.completeDocument(documentId);
        setUploads((items) => items.filter((item) => item.key !== key));
      } catch (error) {
        patchUpload(key, { phase: 'failed', error: errorMessage(error) });
        // Without this the list would keep a record that never leaves "pending".
        if (documentId !== null) await api.deleteDocument(documentId).catch(() => undefined);
      } finally {
        void load();
      }
    },
    [api, config.uploadProxyOrigins, load, patchUpload],
  );

  const upload = useCallback(
    async (files: File[]) => {
      const batch = files.map((file) => ({ key: `upload-${++uploadSeq.current}`, file }));
      setUploads((items) => [
        ...items,
        ...batch.map(({ key, file }): UploadItem => ({ key, filename: file.name, phase: 'registering' })),
      ]);
      for (const { key, file } of batch) await uploadOne(key, file);
    },
    [uploadOne],
  );

  const remove = useCallback(
    async (id: string) => {
      await api.deleteDocument(id);
      // Deletion finishes in the background, and the API stops listing the
      // document as soon as it is requested.
      setDocuments((docs) => docs?.filter((doc) => doc.id !== id) ?? null);
      void load();
    },
    [api, load],
  );

  const dismissUpload = useCallback((key: string) => {
    setUploads((items) => items.filter((item) => item.key !== key));
  }, []);

  return { documents, loadError, loading, uploads, refresh, upload, remove, dismissUpload };
}
