import { useId, useState } from 'react';
import { isFinal, type Run } from '../api/types';
import { errorMessage, formatClock, formatDateTime, plural } from '../lib/format';
import { Answer, Sources } from './Answer';
import { RunStatusBadge } from './StatusBadge';

export interface RunCardProps {
  run: Run;
  canApprove: boolean;
  reconnecting: boolean;
  streamError: string | undefined;
  onDecide: (runId: string, approved: boolean, comment: string) => Promise<void>;
  onCancel: (runId: string) => Promise<void>;
  onLoadSteps: (runId: string) => Promise<void>;
  onRetryStream: (runId: string) => void;
}

export function RunCard(props: RunCardProps) {
  const { run, reconnecting, streamError } = props;
  const final = isFinal(run.status);
  const [cancelling, setCancelling] = useState(false);
  const [cancelError, setCancelError] = useState<string | null>(null);

  const cancel = () => {
    setCancelling(true);
    setCancelError(null);
    props
      .onCancel(run.id)
      .catch((cause: unknown) => setCancelError(errorMessage(cause)))
      .finally(() => setCancelling(false));
  };

  return (
    <li className="turn" data-testid="run" data-run-id={run.id} data-status={run.status}>
      <div className="question">
        <p className="turn-label">
          You asked <time dateTime={run.created_at}>{formatDateTime(run.created_at)}</time>
        </p>
        <p className="question-text">{run.question}</p>
      </div>

      <article className="panel run" aria-label={`Research run for: ${run.question}`}>
        <header className="run-head">
          <div className="run-status" aria-live="polite">
            <RunStatusBadge status={run.status} />
            {run.require_approval && <span className="muted small">Plan approval required</span>}
          </div>
          {!final && (
            <button type="button" className="button secondary compact" onClick={cancel} disabled={cancelling}>
              {cancelling ? 'Cancelling…' : 'Cancel run'}
            </button>
          )}
        </header>

        {cancelError !== null && (
          <p className="notice danger" role="alert">
            The run could not be cancelled: {cancelError}
          </p>
        )}
        {reconnecting && !final && (
          <p className="notice warn" role="status">
            The live connection dropped. Reconnecting; the run itself keeps going on the server.
          </p>
        )}
        {streamError !== undefined && !final && (
          <div className="notice danger" role="alert">
            <span>Live updates stopped: {streamError}</span>
            <button type="button" className="button secondary compact" onClick={() => props.onRetryStream(run.id)}>
              Reconnect
            </button>
          </div>
        )}

        {run.status === 'awaiting_approval' ? (
          <Approval run={run} canApprove={props.canApprove} onDecide={props.onDecide} />
        ) : (
          run.plan !== undefined &&
          run.plan.length > 0 && (
            <section className="run-section">
              <h3>Plan</h3>
              <PlanList plan={run.plan} />
            </section>
          )
        )}

        <Progress run={run} onLoadSteps={props.onLoadSteps} />
        <Outcome run={run} />
      </article>
    </li>
  );
}

function PlanList({ plan }: { plan: string[] }) {
  return (
    <ol className="plan" data-testid="plan">
      {plan.map((item, index) => (
        <li key={index}>{item}</li>
      ))}
    </ol>
  );
}

interface ApprovalProps {
  run: Run;
  canApprove: boolean;
  onDecide: (runId: string, approved: boolean, comment: string) => Promise<void>;
}

function Approval({ run, canApprove, onDecide }: ApprovalProps) {
  const id = useId();
  const [comment, setComment] = useState('');
  const [submitting, setSubmitting] = useState<'approve' | 'reject' | null>(null);
  const [error, setError] = useState<string | null>(null);

  const decide = (approved: boolean) => {
    setSubmitting(approved ? 'approve' : 'reject');
    setError(null);
    // On success the buttons stay disabled: the stream replaces this panel as
    // soon as the workflow picks the decision up.
    onDecide(run.id, approved, comment.trim()).catch((cause: unknown) => {
      setSubmitting(null);
      setError(errorMessage(cause));
    });
  };

  return (
    <section className="approval" aria-labelledby={`${id}-title`} data-testid="approval">
      <h3 id={`${id}-title`}>This plan needs approval</h3>
      <p className="small">
        The agent proposes the searches below. It will not search your documents until an approver accepts the plan.
      </p>
      <PlanList plan={run.plan ?? []} />

      {canApprove ? (
        <div className="field">
          <label htmlFor={`${id}-comment`}>Comment (optional)</label>
          <input
            id={`${id}-comment`}
            type="text"
            value={comment}
            maxLength={1000}
            onChange={(event) => setComment(event.target.value)}
            disabled={submitting !== null}
            autoComplete="off"
          />
        </div>
      ) : (
        <p className="notice warn" id={`${id}-why`} data-testid="approval-denied">
          Your account does not have the <strong>approver</strong> role, so you cannot approve or reject this plan. The
          run waits until an approver in your tenant decides, the approval window runs out, or you cancel the run.
        </p>
      )}

      <div className="row">
        <button
          type="button"
          className="button"
          onClick={() => decide(true)}
          disabled={!canApprove || submitting !== null}
          aria-describedby={canApprove ? undefined : `${id}-why`}
        >
          {submitting === 'approve' ? 'Approving…' : 'Approve plan'}
        </button>
        <button
          type="button"
          className="button danger"
          onClick={() => decide(false)}
          disabled={!canApprove || submitting !== null}
          aria-describedby={canApprove ? undefined : `${id}-why`}
        >
          {submitting === 'reject' ? 'Rejecting…' : 'Reject plan'}
        </button>
      </div>
      {error !== null && (
        <p className="notice danger" role="alert">
          The decision was not recorded: {error}
        </p>
      )}
    </section>
  );
}

function Progress({ run, onLoadSteps }: { run: Run; onLoadSteps: (runId: string) => Promise<void> }) {
  // Runs watched live arrive with their steps and start expanded. Runs
  // restored from the list have none yet: they start collapsed and load their
  // steps when opened.
  const [choice, setChoice] = useState<boolean | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const open = choice ?? run.steps !== undefined;

  const load = () => {
    setLoadError(null);
    onLoadSteps(run.id).catch((cause: unknown) => setLoadError(errorMessage(cause)));
  };

  return (
    <details
      className="run-section progress"
      open={open}
      onToggle={(event) => {
        const next = event.currentTarget.open;
        if (next === open) return;
        setChoice(next);
        if (next && run.steps === undefined) load();
      }}
    >
      <summary>
        <h3>Progress</h3>
        {run.steps !== undefined && <span className="muted small">{plural(run.steps.length, 'step')}</span>}
      </summary>
      {run.steps !== undefined ? (
        <ol className="timeline" data-testid="steps">
          {run.steps.map((step, index) => (
            <li key={index} data-kind={step.kind}>
              <time dateTime={step.at}>{formatClock(step.at)}</time>
              <span>{step.message}</span>
            </li>
          ))}
        </ol>
      ) : loadError !== null ? (
        <div className="notice danger" role="alert">
          <span>The steps could not be loaded: {loadError}</span>
          <button type="button" className="button secondary compact" onClick={load}>
            Try again
          </button>
        </div>
      ) : (
        <p className="muted small" role="status">
          Loading steps…
        </p>
      )}
    </details>
  );
}

function Outcome({ run }: { run: Run }) {
  switch (run.status) {
    case 'completed': {
      const citations = run.citations ?? [];
      return (
        <>
          <section className="run-section">
            <h3>Answer</h3>
            {run.answer ? (
              <Answer runId={run.id} answer={run.answer} citations={citations} />
            ) : (
              <p className="muted">The run completed without an answer.</p>
            )}
          </section>
          <section className="run-section">
            <h3>Sources</h3>
            {citations.length > 0 ? (
              <Sources runId={run.id} citations={citations} />
            ) : (
              <p className="muted small">This answer cites no passages from your documents.</p>
            )}
            {run.model && <p className="muted small model">Answered by model {run.model}.</p>}
          </section>
        </>
      );
    }
    case 'failed':
      return (
        <p className="notice danger" role="alert">
          The run failed: {run.error ?? 'no reason was recorded.'}
        </p>
      );
    case 'rejected':
      return <p className="notice">The plan was rejected, so no research was done.</p>;
    case 'expired':
      return <p className="notice">Nobody approved the plan before the approval window closed. Ask again to retry.</p>;
    case 'cancelled':
      return <p className="notice">The run was cancelled before it produced an answer.</p>;
    default:
      return null;
  }
}
