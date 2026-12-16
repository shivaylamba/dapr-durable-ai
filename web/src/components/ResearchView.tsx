import { useEffect, useId, useRef, useState, type FormEvent, type KeyboardEvent } from 'react';
import type { Me } from '../api/types';
import type { ConversationState } from '../hooks/useConversation';
import type { DocumentsState } from '../hooks/useDocuments';
import { errorMessage } from '../lib/format';
import { Link } from '../lib/router';
import { RunCard } from './RunCard';

const MAX_QUESTION = 4000;

interface ResearchViewProps {
  me: Me;
  conversation: ConversationState;
  documents: DocumentsState;
}

export function ResearchView({ me, conversation, documents }: ResearchViewProps) {
  const { runs, restoring, restoreError, active } = conversation;
  const canApprove = me.roles.includes('approver');
  const indexed = documents.documents?.filter((doc) => doc.status === 'indexed').length ?? null;
  const last = useRef<HTMLOListElement>(null);
  const seen = useRef(runs.length);

  // Bring a newly asked question into view. Stream updates to existing runs
  // must not move the page while someone is reading.
  useEffect(() => {
    if (runs.length > seen.current) last.current?.lastElementChild?.scrollIntoView({ block: 'start' });
    seen.current = runs.length;
  }, [runs.length]);

  return (
    <section aria-labelledby="research-title">
      <div className="page-head">
        <div>
          <h1 id="research-title">Research</h1>
          <p className="muted">
            Ask a question about your tenant&apos;s documents. The agent plans its searches, reads the matching
            passages, and answers with numbered citations.
          </p>
        </div>
        <button
          type="button"
          className="button secondary"
          onClick={conversation.startNew}
          disabled={runs.length === 0 || active}
          title={active ? 'Wait for the current run to finish, or cancel it' : undefined}
        >
          New conversation
        </button>
      </div>

      {indexed === 0 && (
        <p className="notice warn">
          Your tenant has no indexed documents, so the agent has nothing to cite.{' '}
          <Link to="/library">Add documents</Link> first.
        </p>
      )}

      {restoring ? (
        <p className="muted" role="status">
          Loading this conversation…
        </p>
      ) : restoreError !== null ? (
        <div className="notice danger" role="alert">
          <span>The conversation could not be loaded: {restoreError}</span>
          <button type="button" className="button secondary compact" onClick={conversation.retryRestore}>
            Try again
          </button>
          <button type="button" className="button secondary compact" onClick={conversation.startNew}>
            Start a new conversation
          </button>
        </div>
      ) : runs.length === 0 ? (
        <div className="empty">
          <p>No questions in this conversation yet.</p>
          <p className="muted small">
            Follow-up questions stay in the same conversation, so the agent can use what was asked before.
          </p>
        </div>
      ) : (
        <ol className="conversation" ref={last}>
          {runs.map((run) => (
            <RunCard
              key={run.id}
              run={run}
              canApprove={canApprove}
              reconnecting={conversation.reconnecting.has(run.id)}
              streamError={conversation.streamErrors.get(run.id)}
              onDecide={conversation.decide}
              onCancel={conversation.cancel}
              onLoadSteps={conversation.loadSteps}
              onRetryStream={conversation.retryStream}
            />
          ))}
        </ol>
      )}

      {!restoring && restoreError === null && <Composer conversation={conversation} followUp={runs.length > 0} />}
    </section>
  );
}

function Composer({ conversation, followUp }: { conversation: ConversationState; followUp: boolean }) {
  const id = useId();
  const [question, setQuestion] = useState('');
  const [requireApproval, setRequireApproval] = useState(false);
  const [sending, setSending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const blocked = conversation.active;
  const ready = question.trim() !== '' && !sending && !blocked;

  const send = () => {
    if (!ready) return;
    setSending(true);
    setError(null);
    conversation
      .ask(question.trim(), requireApproval)
      .then(() => setQuestion(''))
      .catch((cause: unknown) => setError(errorMessage(cause)))
      .finally(() => setSending(false));
  };

  const submit = (event: FormEvent) => {
    event.preventDefault();
    send();
  };

  const keyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (event.key === 'Enter' && !event.shiftKey && !event.nativeEvent.isComposing) {
      event.preventDefault();
      send();
    }
  };

  return (
    <form className="panel composer" onSubmit={submit}>
      <label htmlFor={`${id}-question`}>{followUp ? 'Follow-up question' : 'Your question'}</label>
      <textarea
        id={`${id}-question`}
        rows={3}
        value={question}
        maxLength={MAX_QUESTION}
        onChange={(event) => setQuestion(event.target.value)}
        onKeyDown={keyDown}
        placeholder="For example: What does the incident runbook say about failover?"
        aria-describedby={`${id}-hint`}
        data-testid="question"
      />
      <div className="composer-foot">
        <label className="check">
          <input
            type="checkbox"
            checked={requireApproval}
            onChange={(event) => setRequireApproval(event.target.checked)}
            data-testid="require-approval"
          />
          <span>
            Require plan approval
            <span className="muted small check-hint">The run pauses after planning until an approver accepts the plan.</span>
          </span>
        </label>
        <button type="submit" className="button" disabled={!ready}>
          {sending ? 'Sending…' : 'Ask'}
        </button>
      </div>
      <p className="muted small" id={`${id}-hint`}>
        {blocked
          ? 'The current run must finish or be cancelled before the next question can be sent.'
          : 'Enter sends. Shift+Enter adds a line.'}
      </p>
      {error !== null && (
        <p className="notice danger" role="alert">
          The question was not sent: {error}
        </p>
      )}
    </form>
  );
}
