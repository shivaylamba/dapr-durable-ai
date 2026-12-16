import { afterEach, describe, expect, it, vi } from 'vitest';
import { ApiClient, ApiError, type TokenSource } from './client';
import type { Run } from './types';

interface Call {
  url: string;
  authorization: string | null;
}

function harness(responses: (() => Response)[], tokens: Partial<TokenSource> = {}) {
  const calls: Call[] = [];
  let renewals = 0;
  const source: TokenSource = {
    current: () => Promise.resolve('token-1'),
    renew: () => {
      renewals++;
      return Promise.resolve('token-2');
    },
    ...tokens,
  };
  const fetchImpl: typeof fetch = (input, init) => {
    const next = responses.shift();
    if (!next) throw new Error('unexpected request');
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
    calls.push({ url, authorization: new Headers(init?.headers).get('Authorization') });
    return Promise.resolve(next());
  };
  return { api: new ApiClient('https://api.test', source, fetchImpl), calls, renewals: () => renewals };
}

const json = (status: number, body: unknown) => () =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

function sse(...parts: string[]): () => Response {
  return () =>
    new Response(
      new ReadableStream<Uint8Array>({
        start(controller) {
          for (const part of parts) controller.enqueue(new TextEncoder().encode(part));
          controller.close();
        },
      }),
      { status: 200, headers: { 'Content-Type': 'text/event-stream' } },
    );
}

const runEvent = (status: string) => `event: run\ndata: ${JSON.stringify({ id: 'r1', status })}\n\n`;

describe('ApiClient.request', () => {
  it('sends the bearer token and prefixes the API base', async () => {
    const { api, calls } = harness([json(200, { documents: [] })]);
    await expect(api.listDocuments()).resolves.toEqual([]);
    expect(calls).toEqual([{ url: 'https://api.test/v1/documents', authorization: 'Bearer token-1' }]);
  });

  it('renews the token and retries once after a 401', async () => {
    const { api, calls, renewals } = harness([() => new Response('Jwt is expired', { status: 401 }), json(200, { documents: [] })]);
    await api.listDocuments();
    expect(renewals()).toBe(1);
    expect(calls.map((c) => c.authorization)).toEqual(['Bearer token-1', 'Bearer token-2']);
  });

  it('does not retry a second 401', async () => {
    const unauthorized = () => new Response('Jwt verification fails', { status: 401 });
    const { api, calls, renewals } = harness([unauthorized, unauthorized]);
    await expect(api.listDocuments()).rejects.toMatchObject({ status: 401, message: 'Jwt verification fails' });
    expect(renewals()).toBe(1);
    expect(calls).toHaveLength(2);
  });

  it('fails without a second request when the session cannot be renewed', async () => {
    const { api, calls } = harness([() => new Response('', { status: 401 })], { renew: () => Promise.resolve(null) });
    await expect(api.listDocuments()).rejects.toBeInstanceOf(ApiError);
    expect(calls).toHaveLength(1);
  });

  it('reports the detail field of an API error', async () => {
    const { api } = harness([json(409, { error: 'Conflict', detail: 'the run is not waiting for approval (status: completed)' })]);
    await expect(api.decide('r1', true, '')).rejects.toMatchObject({
      status: 409,
      message: 'the run is not waiting for approval (status: completed)',
    });
  });
});

describe('ApiClient.followRun', () => {
  it('delivers each run event and stops at a final status', async () => {
    const { api, calls } = harness([sse(runEvent('planning'), ': keep-alive\n\n', runEvent('researching') + runEvent('completed'))]);
    const seen: string[] = [];
    await api.followRun('r1', (run: Run) => seen.push(run.status), new AbortController().signal);
    expect(seen).toEqual(['planning', 'researching', 'completed']);
    expect(calls).toHaveLength(1);
  });

  it('rejects when the run does not exist instead of reconnecting forever', async () => {
    const { api } = harness([json(404, { error: 'Not Found', detail: 'run not found' })]);
    await expect(api.followRun('r1', () => undefined, new AbortController().signal)).rejects.toMatchObject({ status: 404 });
  });

  it('reconnects when the stream ends before a final status', async () => {
    const { api, calls } = harness([sse(runEvent('planning')), sse(runEvent('completed'))]);
    const seen: string[] = [];
    const states: string[] = [];
    await api.followRun('r1', (run) => seen.push(run.status), new AbortController().signal, (s) => states.push(s));
    expect(seen).toEqual(['planning', 'completed']);
    expect(states).toEqual(['live', 'reconnecting', 'live']);
    expect(calls).toHaveLength(2);
  });

  it('reconnects for a fresh snapshot when an open stream goes quiet', async () => {
    vi.useFakeTimers();
    // The first connection sends one event and then only keep-alives, like a
    // gateway replica that lost its change stream. It never closes by itself.
    const quiet = (init?: RequestInit) =>
      new Response(
        new ReadableStream<Uint8Array>({
          start(controller) {
            controller.enqueue(new TextEncoder().encode(runEvent('planning') + ': keep-alive\n\n'));
            init?.signal?.addEventListener('abort', () => controller.error(new DOMException('aborted', 'AbortError')));
          },
        }),
        { status: 200, headers: { 'Content-Type': 'text/event-stream' } },
      );
    const responses = [quiet, sse(runEvent('completed'))];
    let requests = 0;
    const fetchImpl: typeof fetch = (_input, init) => {
      requests++;
      const next = responses.shift();
      if (!next) throw new Error('unexpected request');
      return Promise.resolve(next(init));
    };
    const api = new ApiClient('', { current: () => Promise.resolve('t'), renew: () => Promise.resolve('t') }, fetchImpl);
    const seen: string[] = [];
    const states: string[] = [];
    const following = api.followRun('r1', (run) => seen.push(run.status), new AbortController().signal, (s) => states.push(s));

    await vi.advanceTimersByTimeAsync(44_000);
    expect(requests).toBe(1);
    await vi.advanceTimersByTimeAsync(2_000);
    await following;
    expect(requests).toBe(2);
    expect(seen).toEqual(['planning', 'completed']);
    expect(states).not.toContain('reconnecting');
  });
});

afterEach(() => {
  vi.useRealTimers();
});
