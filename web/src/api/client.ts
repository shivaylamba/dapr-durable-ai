import { readSse } from '../lib/sse';
import { isFinal, type CreatedDocument, type DocumentRecord, type Me, type Run } from './types';

export class ApiError extends Error {
  /** HTTP status, or 0 when no response was received. */
  readonly status: number;

  constructor(status: number, message: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

export interface TokenSource {
  /** The access token to send now, or null when nobody is signed in. */
  current(): Promise<string | null>;
  /** Obtains a new access token. Null means the session is over. */
  renew(): Promise<string | null>;
}

export type StreamState = 'live' | 'reconnecting';

const SIGNED_OUT = 'Your session has ended. Sign in again to continue.';
const UNREACHABLE = 'The server could not be reached. Check your connection and try again.';

export class ApiClient {
  private readonly base: string;
  private readonly tokens: TokenSource;
  private readonly fetchImpl: typeof fetch;

  constructor(base: string, tokens: TokenSource, fetchImpl: typeof fetch = (input, init) => fetch(input, init)) {
    this.base = base;
    this.tokens = tokens;
    this.fetchImpl = fetchImpl;
  }

  /**
   * Sends an authenticated request. Access tokens live for a few minutes, so a
   * 401 usually means the token expired between renewals: the client renews
   * once and repeats the request. A second 401 is returned to the caller.
   */
  async request(path: string, init: RequestInit = {}): Promise<Response> {
    let token = await this.tokens.current();
    if (token === null) throw new ApiError(401, SIGNED_OUT);

    let response = await this.send(path, init, token);
    if (response.status !== 401) return response;

    await response.arrayBuffer().catch(() => undefined);
    token = await this.tokens.renew();
    if (token === null) throw new ApiError(401, SIGNED_OUT);
    response = await this.send(path, init, token);
    return response;
  }

  private async send(path: string, init: RequestInit, token: string): Promise<Response> {
    const headers = new Headers(init.headers);
    headers.set('Authorization', `Bearer ${token}`);
    try {
      return await this.fetchImpl(this.base + path, { ...init, headers });
    } catch (error) {
      if (init.signal?.aborted) throw error;
      throw new ApiError(0, UNREACHABLE);
    }
  }

  private async json<T>(path: string, init: RequestInit = {}): Promise<T> {
    const response = await this.request(path, init);
    if (!response.ok) throw await toError(response);
    return (await response.json()) as T;
  }

  private async empty(path: string, init: RequestInit): Promise<void> {
    const response = await this.request(path, init);
    if (!response.ok) throw await toError(response);
    await response.arrayBuffer();
  }

  me(signal?: AbortSignal): Promise<Me> {
    return this.json<Me>('/v1/me', { signal });
  }

  async listDocuments(signal?: AbortSignal): Promise<DocumentRecord[]> {
    return (await this.json<{ documents: DocumentRecord[] }>('/v1/documents', { signal })).documents;
  }

  createDocument(file: { filename: string; contentType: string; size: number }): Promise<CreatedDocument> {
    return this.json<CreatedDocument>(
      '/v1/documents',
      post({ filename: file.filename, content_type: file.contentType, size: file.size }),
    );
  }

  completeDocument(id: string): Promise<DocumentRecord> {
    return this.json<DocumentRecord>(`/v1/documents/${encodeURIComponent(id)}/complete`, { method: 'POST' });
  }

  deleteDocument(id: string): Promise<void> {
    return this.empty(`/v1/documents/${encodeURIComponent(id)}`, { method: 'DELETE' });
  }

  startResearch(input: { question: string; sessionId: string | null; requireApproval: boolean }): Promise<Run> {
    return this.json<Run>(
      '/v1/research',
      post({
        question: input.question,
        ...(input.sessionId === null ? {} : { session_id: input.sessionId }),
        require_approval: input.requireApproval,
      }),
    );
  }

  /** Runs of one conversation, newest first, without their steps. */
  async listRuns(sessionId: string, signal?: AbortSignal): Promise<Run[]> {
    const query = new URLSearchParams({ session_id: sessionId });
    return (await this.json<{ runs: Run[] }>(`/v1/research?${query.toString()}`, { signal })).runs;
  }

  getRun(id: string, signal?: AbortSignal): Promise<Run> {
    return this.json<Run>(`/v1/research/${encodeURIComponent(id)}`, { signal });
  }

  decide(id: string, approved: boolean, comment: string): Promise<void> {
    return this.empty(`/v1/research/${encodeURIComponent(id)}/approval`, post({ approved, comment }));
  }

  cancelRun(id: string): Promise<void> {
    return this.empty(`/v1/research/${encodeURIComponent(id)}`, { method: 'DELETE' });
  }

  /**
   * Follows a run over its event stream until it reaches a final status or the
   * signal aborts. Every event carries the whole run, so nothing is lost when
   * the connection drops: the next connection starts with a fresh snapshot.
   * Dropped connections are retried with backoff. Responses that a retry
   * cannot fix (the run is gone, the session is over) reject the promise.
   */
  async followRun(
    id: string,
    onRun: (run: Run) => void,
    signal: AbortSignal,
    onState: (state: StreamState) => void = () => undefined,
  ): Promise<void> {
    // Read through a function: the flag flips while this loop is suspended in
    // an await, which the type checker's narrowing does not account for.
    const aborted = () => signal.aborted;
    let delay = RETRY_MIN_MS;
    while (!aborted()) {
      try {
        const outcome = await this.streamRun(id, signal, (run) => {
          delay = RETRY_MIN_MS;
          onState('live');
          onRun(run);
        });
        if (outcome === 'final') return;
        if (outcome === 'idle') continue;
      } catch (error) {
        if (aborted()) return;
        if (error instanceof ApiError && PERMANENT.has(error.status)) throw error;
      }
      if (aborted()) return;
      onState('reconnecting');
      await sleep(delay, signal);
      delay = Math.min(delay * 2, RETRY_MAX_MS);
    }
  }

  /**
   * Reads one connection of the event stream.
   *
   * "final": the run finished. "ended": the connection closed early. "idle":
   * the connection was dropped here because no run event arrived for
   * IDLE_RESYNC_MS. Keep-alive comments prove the connection is up, not that
   * the server is still feeding it: if a gateway replica loses its change
   * stream for a moment, updates in that gap never reach connections that
   * stayed open. Reconnecting fetches a fresh snapshot, which bounds how long
   * the page can show a stale run.
   */
  private async streamRun(id: string, signal: AbortSignal, onRun: (run: Run) => void): Promise<'final' | 'ended' | 'idle'> {
    const connection = new AbortController();
    const abort = () => connection.abort();
    signal.addEventListener('abort', abort, { once: true });
    let watchdog = setTimeout(abort, IDLE_RESYNC_MS);
    try {
      const response = await this.request(`/v1/research/${encodeURIComponent(id)}/events`, {
        headers: { Accept: 'text/event-stream' },
        signal: connection.signal,
      });
      if (!response.ok) throw await toError(response);
      if (response.body === null) throw new ApiError(response.status, 'The event stream has no body.');
      let lastStatus = '';
      await readSse(response.body, (event) => {
        if (event.event !== 'run') return;
        const run = JSON.parse(event.data) as Run;
        clearTimeout(watchdog);
        watchdog = setTimeout(abort, IDLE_RESYNC_MS);
        onRun(run);
        lastStatus = run.status;
      });
      return isFinal(lastStatus) ? 'final' : 'ended';
    } catch (error) {
      if (connection.signal.aborted && !signal.aborted) return 'idle';
      throw error;
    } finally {
      clearTimeout(watchdog);
      signal.removeEventListener('abort', abort);
    }
  }
}

const RETRY_MIN_MS = 1000;
const RETRY_MAX_MS = 15000;
// Three of the server's 15-second keep-alive intervals.
const IDLE_RESYNC_MS = 45000;
const PERMANENT: ReadonlySet<number> = new Set([400, 401, 403, 404]);

function post(body: unknown): RequestInit {
  return { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) };
}

/** The API reports errors as {"error": "<status text>", "detail": "<what went wrong>"}. */
async function toError(response: Response): Promise<ApiError> {
  let message = '';
  try {
    const text = await response.text();
    if ((response.headers.get('Content-Type') ?? '').includes('json')) {
      const problem = JSON.parse(text) as { error?: unknown; detail?: unknown };
      if (typeof problem.detail === 'string' && problem.detail !== '') message = problem.detail;
      else if (typeof problem.error === 'string') message = problem.error;
    } else {
      message = text.trim().slice(0, 200);
    }
  } catch {
    // Fall through to the generic message.
  }
  if (response.status === 429) message = 'Too many requests for your tenant. Wait a moment and try again.';
  if (message === '') message = `The request failed (HTTP ${response.status}).`;
  return new ApiError(response.status, message);
}

function sleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const timer = setTimeout(done, ms);
    function done() {
      clearTimeout(timer);
      signal.removeEventListener('abort', done);
      resolve();
    }
    signal.addEventListener('abort', done, { once: true });
  });
}
