export interface SseEvent {
  /** The `event:` field, or "message" when the server sent none. */
  event: string;
  /** All `data:` lines of the event joined with "\n". */
  data: string;
}

/**
 * Incremental parser for the text/event-stream format.
 *
 * EventSource cannot send an Authorization header, so the app reads the stream
 * with fetch and parses it here. Text may arrive split at any position,
 * including inside a line or between the "\r" and "\n" of a line ending, so
 * the parser keeps the unfinished tail until the next push.
 */
export class SseParser {
  private buffer = '';
  private eventName = '';
  private dataLines: string[] = [];
  private atStart = true;

  constructor(private readonly onEvent: (event: SseEvent) => void) {}

  push(text: string): void {
    if (this.atStart && text.length > 0) {
      this.atStart = false;
      if (text.startsWith('﻿')) text = text.slice(1);
    }
    this.buffer += text;

    let start = 0;
    for (;;) {
      const end = this.nextLineEnd(start);
      if (end === null) break;
      this.line(this.buffer.slice(start, end.index));
      start = end.index + end.length;
    }
    this.buffer = this.buffer.slice(start);
  }

  private nextLineEnd(from: number): { index: number; length: number } | null {
    for (let i = from; i < this.buffer.length; i++) {
      const c = this.buffer[i];
      if (c === '\n') return { index: i, length: 1 };
      if (c === '\r') {
        // A "\r" at the very end may be the first half of "\r\n". Wait for
        // more text so the "\n" is not read as a second, empty line.
        if (i + 1 === this.buffer.length) return null;
        return { index: i, length: this.buffer[i + 1] === '\n' ? 2 : 1 };
      }
    }
    return null;
  }

  private line(line: string): void {
    if (line === '') {
      this.dispatch();
      return;
    }
    if (line.startsWith(':')) return; // comment, used by servers as a keep-alive

    const colon = line.indexOf(':');
    const field = colon === -1 ? line : line.slice(0, colon);
    let value = colon === -1 ? '' : line.slice(colon + 1);
    if (value.startsWith(' ')) value = value.slice(1);

    if (field === 'event') this.eventName = value;
    else if (field === 'data') this.dataLines.push(value);
    // "id" and "retry" are not used by this API.
  }

  private dispatch(): void {
    const { eventName, dataLines } = this;
    this.eventName = '';
    this.dataLines = [];
    if (dataLines.length === 0) return;
    this.onEvent({ event: eventName || 'message', data: dataLines.join('\n') });
  }
}

/** Reads a response body to its end, calling onEvent for each complete event. */
export async function readSse(body: ReadableStream<Uint8Array>, onEvent: (event: SseEvent) => void): Promise<void> {
  const parser = new SseParser(onEvent);
  // The streaming decoder holds back a multi-byte character that is split
  // across two network chunks.
  const decoder = new TextDecoder('utf-8');
  const reader = body.getReader();
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      parser.push(decoder.decode(value, { stream: true }));
    }
    parser.push(decoder.decode());
  } finally {
    reader.releaseLock();
  }
}
