export interface Me {
  subject: string;
  tenant: string;
  email: string;
  roles: string[];
}

export type DocumentStatus = 'pending' | 'uploaded' | 'ingesting' | 'indexed' | 'failed' | 'deleting';

export interface DocumentRecord {
  id: string;
  filename: string;
  content_type: string;
  size: number;
  status: DocumentStatus;
  chunk_count: number;
  error?: string;
  created_at: string;
  updated_at: string;
}

export interface UploadTarget {
  method: string;
  url: string;
  headers: Record<string, string>;
  expires_in: number;
}

export interface CreatedDocument {
  document: DocumentRecord;
  upload: UploadTarget;
}

export type RunStatus =
  | 'queued'
  | 'planning'
  | 'awaiting_approval'
  | 'researching'
  | 'completed'
  | 'failed'
  | 'rejected'
  | 'expired'
  | 'cancelled';

export interface RunStep {
  at: string;
  kind: string;
  message: string;
}

export interface Citation {
  n: number;
  chunk_id: string;
  doc_id: string;
  source: string;
  snippet?: string;
}

export interface Run {
  id: string;
  user_id: string;
  session_id: string;
  question: string;
  status: RunStatus;
  require_approval: boolean;
  plan?: string[];
  /** Absent in list responses; present on a single run and on stream events. */
  steps?: RunStep[];
  answer?: string;
  citations?: Citation[];
  error?: string;
  model?: string;
  created_at: string;
  updated_at: string;
}

const FINAL: ReadonlySet<string> = new Set(['completed', 'failed', 'rejected', 'expired', 'cancelled']);

/** Mirrors model.RunTerminal on the server: no further updates follow. */
export function isFinal(status: string): boolean {
  return FINAL.has(status);
}
