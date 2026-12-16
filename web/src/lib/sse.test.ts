import { describe, expect, it } from 'vitest';
import { readSse, SseParser, type SseEvent } from './sse';

function collect(chunks: string[]): SseEvent[] {
  const events: SseEvent[] = [];
  const parser = new SseParser((e) => events.push(e));
  for (const chunk of chunks) parser.push(chunk);
  return events;
}

describe('SseParser', () => {
  it('parses one complete event', () => {
    expect(collect(['event: run\ndata: {"id":"r1"}\n\n'])).toEqual([{ event: 'run', data: '{"id":"r1"}' }]);
  });

  it('parses several events delivered in one chunk', () => {
    const events = collect(['event: run\ndata: 1\n\nevent: run\ndata: 2\n\nevent: other\ndata: 3\n\n']);
    expect(events).toEqual([
      { event: 'run', data: '1' },
      { event: 'run', data: '2' },
      { event: 'other', data: '3' },
    ]);
  });

  it('reassembles an event split at every possible position', () => {
    const wire = 'event: run\ndata: {"status":"planning","plan":["a","b"]}\n\n';
    for (let cut = 1; cut < wire.length; cut++) {
      expect(collect([wire.slice(0, cut), wire.slice(cut)]), `cut at ${cut}`).toEqual([
        { event: 'run', data: '{"status":"planning","plan":["a","b"]}' },
      ]);
    }
  });

  it('handles a stream delivered one character at a time', () => {
    const wire = ': keep-alive\n\nevent: run\ndata: x\n\nevent: run\ndata: y\n\n';
    expect(collect(wire.split(''))).toEqual([
      { event: 'run', data: 'x' },
      { event: 'run', data: 'y' },
    ]);
  });

  it('does not emit an event until its blank line arrives', () => {
    const events: SseEvent[] = [];
    const parser = new SseParser((e) => events.push(e));
    parser.push('event: run\ndata: 1\n');
    expect(events).toEqual([]);
    parser.push('\n');
    expect(events).toEqual([{ event: 'run', data: '1' }]);
  });

  it('ignores keep-alive comments, alone and between events', () => {
    const events = collect([': keep-alive\n\n', 'event: run\ndata: 1\n\n: keep-alive\n\n: keep-alive\n\nevent: run\ndata: 2\n\n']);
    expect(events).toEqual([
      { event: 'run', data: '1' },
      { event: 'run', data: '2' },
    ]);
  });

  it('does not let a comment inside an event break it', () => {
    expect(collect(['event: run\n: note\ndata: 1\n\n'])).toEqual([{ event: 'run', data: '1' }]);
  });

  it('joins multiple data lines with a newline', () => {
    expect(collect(['data: first\ndata: second\n\n'])).toEqual([{ event: 'message', data: 'first\nsecond' }]);
  });

  it('strips only one leading space and keeps colons in the value', () => {
    expect(collect(['data:  a: b\n\n', 'data:no-space\n\n'])).toEqual([
      { event: 'message', data: ' a: b' },
      { event: 'message', data: 'no-space' },
    ]);
  });

  it('accepts CRLF and bare CR line endings, including CRLF split across chunks', () => {
    expect(collect(['event: run\r\ndata: 1\r\n\r\n'])).toEqual([{ event: 'run', data: '1' }]);
    expect(collect(['event: run\rdata: 1\r\r', 'data: 2\n\n'])).toEqual([
      { event: 'run', data: '1' },
      { event: 'message', data: '2' },
    ]);
    expect(collect(['event: run\r', '\ndata: 1\r', '\n\r', '\n'])).toEqual([{ event: 'run', data: '1' }]);
  });

  it('resets the event name after each event', () => {
    expect(collect(['event: run\ndata: 1\n\ndata: 2\n\n'])).toEqual([
      { event: 'run', data: '1' },
      { event: 'message', data: '2' },
    ]);
  });

  it('drops an event that has no data', () => {
    expect(collect(['event: run\n\ndata: 1\n\n'])).toEqual([{ event: 'message', data: '1' }]);
  });
});

describe('readSse', () => {
  function streamOf(chunks: Uint8Array[]): ReadableStream<Uint8Array> {
    return new ReadableStream({
      start(controller) {
        for (const chunk of chunks) controller.enqueue(chunk);
        controller.close();
      },
    });
  }

  it('decodes a multi-byte character split across network chunks', async () => {
    const bytes = new TextEncoder().encode('event: run\ndata: {"answer":"café – ok"}\n\n');
    const cut = bytes.indexOf(0xc3) + 1; // inside the two-byte "é"
    const events: SseEvent[] = [];
    await readSse(streamOf([bytes.slice(0, cut), bytes.slice(cut)]), (e) => events.push(e));
    expect(events).toEqual([{ event: 'run', data: '{"answer":"café – ok"}' }]);
  });

  it('discards an unterminated event when the stream ends', async () => {
    const bytes = new TextEncoder().encode('event: run\ndata: 1\n\nevent: run\ndata: 2');
    const events: SseEvent[] = [];
    await readSse(streamOf([bytes]), (e) => events.push(e));
    expect(events).toEqual([{ event: 'run', data: '1' }]);
  });
});
