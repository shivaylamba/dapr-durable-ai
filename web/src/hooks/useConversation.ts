import { useCallback, useEffect, useRef, useState } from 'react';
import { isFinal, type Run } from '../api/types';
import { useApp } from '../context';
import { errorMessage } from '../lib/format';
import { mergeRun } from '../lib/runs';

export interface ConversationState {
  /** Oldest first. */
  runs: Run[];
  sessionId: string | null;
  /** True while a stored conversation is being loaded after a page reload. */
  restoring: boolean;
  restoreError: string | null;
  /** Runs whose event stream dropped and is being re-established. */
  reconnecting: ReadonlySet<string>;
  /** Runs whose event stream stopped for good, with the reason. */
  streamErrors: ReadonlyMap<string, string>;
  active: boolean;
  ask: (question: string, requireApproval: boolean) => Promise<void>;
  decide: (runId: string, approved: boolean, comment: string) => Promise<void>;
  cancel: (runId: string) => Promise<void>;
  loadSteps: (runId: string) => Promise<void>;
  retryStream: (runId: string) => void;
  retryRestore: () => void;
  startNew: () => void;
}

/**
 * The research conversation: the runs that share one session_id.
 *
 * The session ID is kept in sessionStorage under the user's subject, so a
 * reload restores the conversation from the API and a different user signing
 * in on the same tab starts clean. The runs themselves are never stored in the
 * browser.
 */
export function useConversation(subject: string): ConversationState {
  const { api } = useApp();
  const storageKey = `durable-ai.session.${subject}`;
  const [sessionId, setSessionId] = useState<string | null>(() => window.sessionStorage.getItem(storageKey));
  const [runs, setRuns] = useState<Run[]>([]);
  const [restoring, setRestoring] = useState(sessionId !== null);
  const [restoreError, setRestoreError] = useState<string | null>(null);
  const [restoreAttempt, setRestoreAttempt] = useState(0);
  const [reconnecting, setReconnecting] = useState<ReadonlySet<string>>(new Set());
  const [streamErrors, setStreamErrors] = useState<ReadonlyMap<string, string>>(new Map());
  const followers = useRef(new Map<string, AbortController>());
  // Runs created in this page session are already on screen: restoring is only
  // needed for a session ID that came from storage.
  const restoreNeeded = useRef(sessionId !== null);

  const upsert = useCallback((run: Run) => {
    setRuns((current) => {
      const index = current.findIndex((r) => r.id === run.id);
      if (index === -1) return [...current, run];
      const next = current.slice();
      next[index] = mergeRun(current[index] as Run, run);
      return next;
    });
  }, []);

  useEffect(() => {
    if (!restoreNeeded.current || sessionId === null) return;
    const controller = new AbortController();
    api
      .listRuns(sessionId, controller.signal)
      .then((listed) => {
        restoreNeeded.current = false;
        setRuns((current) => {
          const known = new Map(current.map((r) => [r.id, r]));
          return listed
            .map((run) => {
              const existing = known.get(run.id);
              return existing ? mergeRun(existing, run) : run;
            })
            .sort((a, b) => a.created_at.localeCompare(b.created_at));
        });
        setRestoreError(null);
        setRestoring(false);
      })
      .catch((error: unknown) => {
        if (controller.signal.aborted) return;
        setRestoreError(errorMessage(error));
        setRestoring(false);
      });
    return () => controller.abort();
  }, [api, sessionId, restoreAttempt]);

  // One event stream per unfinished run. A stream ends itself when its run
  // reaches a final status.
  useEffect(() => {
    for (const run of runs) {
      if (isFinal(run.status) || followers.current.has(run.id) || streamErrors.has(run.id)) continue;
      const controller = new AbortController();
      followers.current.set(run.id, controller);
      const setReconnect = (on: boolean) =>
        setReconnecting((current) => {
          if (current.has(run.id) === on) return current;
          const next = new Set(current);
          if (on) next.add(run.id);
          else next.delete(run.id);
          return next;
        });
      api
        .followRun(run.id, upsert, controller.signal, (state) => setReconnect(state === 'reconnecting'))
        .catch((error: unknown) => {
          if (controller.signal.aborted) return;
          setStreamErrors((current) => new Map(current).set(run.id, errorMessage(error)));
        })
        .finally(() => {
          setReconnect(false);
          if (followers.current.get(run.id) === controller) followers.current.delete(run.id);
        });
    }
  }, [api, runs, streamErrors, upsert]);

  const stopFollowing = useCallback(() => {
    for (const controller of followers.current.values()) controller.abort();
    followers.current.clear();
  }, []);
  useEffect(() => stopFollowing, [stopFollowing]);

  const ask = useCallback(
    async (question: string, requireApproval: boolean) => {
      const run = await api.startResearch({ question, sessionId, requireApproval });
      upsert(run);
      if (run.session_id !== sessionId) {
        window.sessionStorage.setItem(storageKey, run.session_id);
        setSessionId(run.session_id);
      }
    },
    [api, sessionId, storageKey, upsert],
  );

  const decide = useCallback(
    (runId: string, approved: boolean, comment: string) => api.decide(runId, approved, comment),
    [api],
  );

  const cancel = useCallback(
    async (runId: string) => {
      await api.cancelRun(runId);
      // The stream normally reports the cancellation. Fetching once covers a
      // stream that is reconnecting at this moment.
      upsert(await api.getRun(runId));
    },
    [api, upsert],
  );

  const loadSteps = useCallback(async (runId: string) => upsert(await api.getRun(runId)), [api, upsert]);

  const retryStream = useCallback((runId: string) => {
    setStreamErrors((current) => {
      const next = new Map(current);
      next.delete(runId);
      return next;
    });
  }, []);

  const retryRestore = useCallback(() => {
    setRestoring(true);
    setRestoreError(null);
    setRestoreAttempt((n) => n + 1);
  }, []);

  const startNew = useCallback(() => {
    stopFollowing();
    restoreNeeded.current = false;
    window.sessionStorage.removeItem(storageKey);
    setSessionId(null);
    setRuns([]);
    setRestoring(false);
    setRestoreError(null);
    setReconnecting(new Set());
    setStreamErrors(new Map());
  }, [stopFollowing, storageKey]);

  const active = runs.some((run) => !isFinal(run.status));

  return {
    runs,
    sessionId,
    restoring,
    restoreError,
    reconnecting,
    streamErrors,
    active,
    ask,
    decide,
    cancel,
    loadSteps,
    retryStream,
    retryRestore,
    startNew,
  };
}
