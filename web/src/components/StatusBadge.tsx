import type { DocumentStatus, RunStatus } from '../api/types';

type Tone = 'neutral' | 'progress' | 'success' | 'warn' | 'danger';

const RUN: Record<RunStatus, { label: string; tone: Tone }> = {
  queued: { label: 'Queued', tone: 'progress' },
  planning: { label: 'Planning', tone: 'progress' },
  awaiting_approval: { label: 'Awaiting approval', tone: 'warn' },
  researching: { label: 'Researching', tone: 'progress' },
  completed: { label: 'Completed', tone: 'success' },
  failed: { label: 'Failed', tone: 'danger' },
  rejected: { label: 'Plan rejected', tone: 'danger' },
  expired: { label: 'Approval expired', tone: 'neutral' },
  cancelled: { label: 'Cancelled', tone: 'neutral' },
};

const DOCUMENT: Record<DocumentStatus, { label: string; tone: Tone }> = {
  pending: { label: 'Pending upload', tone: 'neutral' },
  uploaded: { label: 'Queued for ingestion', tone: 'progress' },
  ingesting: { label: 'Ingesting', tone: 'progress' },
  indexed: { label: 'Indexed', tone: 'success' },
  failed: { label: 'Failed', tone: 'danger' },
  deleting: { label: 'Deleting', tone: 'neutral' },
};

function Badge({ label, tone, status }: { label: string; tone: Tone; status: string }) {
  return (
    <span className={`badge ${tone}`} data-status={status}>
      {tone === 'progress' && <span className="spinner" aria-hidden="true" />}
      {label}
    </span>
  );
}

// The API may introduce a status this build does not know. It is shown as
// received rather than hidden.
export function RunStatusBadge({ status }: { status: RunStatus }) {
  const known = (RUN as Partial<Record<string, { label: string; tone: Tone }>>)[status];
  return <Badge label={known?.label ?? status} tone={known?.tone ?? 'neutral'} status={status} />;
}

export function DocumentStatusBadge({ status }: { status: DocumentStatus }) {
  const known = (DOCUMENT as Partial<Record<string, { label: string; tone: Tone }>>)[status];
  return <Badge label={known?.label ?? status} tone={known?.tone ?? 'neutral'} status={status} />;
}
