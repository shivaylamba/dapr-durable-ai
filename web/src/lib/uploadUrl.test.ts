import { describe, expect, it } from 'vitest';
import { resolveUploadUrl } from './uploadUrl';

const presigned =
  'http://localhost:8080/documents/acme/doc123/ledger%20notes.md' +
  '?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=key%2F20261216%2Fus-east-1%2Fs3%2Faws4_request' +
  '&X-Amz-SignedHeaders=content-type%3Bhost&X-Amz-Signature=abc123';

describe('resolveUploadUrl', () => {
  it('routes through the page origin when the store origin is proxied (Vite dev server)', () => {
    const url = resolveUploadUrl(presigned, 'http://localhost:5173', ['http://localhost:8080']);
    expect(url).toBe(presigned.replace('http://localhost:8080', 'http://localhost:5173'));
  });

  it('keeps the path and query byte for byte, so the signature still matches', () => {
    const url = resolveUploadUrl(presigned, 'http://localhost:5173', ['http://localhost:8080']);
    expect(url.slice('http://localhost:5173'.length)).toBe(presigned.slice('http://localhost:8080'.length));
  });

  it('returns the URL unchanged when the page is already on the store origin', () => {
    expect(resolveUploadUrl(presigned, 'http://localhost:8080', ['http://localhost:8080'])).toBe(presigned);
  });

  it('returns the URL unchanged when no proxy origins are configured (production)', () => {
    const prod = 'https://objects.example.com/documents/acme/doc123/a.md?X-Amz-Signature=abc';
    expect(resolveUploadUrl(prod, 'https://app.example.com', [])).toBe(prod);
  });

  it('returns the URL unchanged when the store origin is not in the list', () => {
    const other = 'https://objects.example.com/documents/a.md?sig=1';
    expect(resolveUploadUrl(other, 'http://localhost:5173', ['http://localhost:8080'])).toBe(other);
  });

  it('compares origins, not prefixes: a different port or scheme is not proxied', () => {
    const otherPort = 'http://localhost:80801/documents/a.md?sig=1';
    expect(resolveUploadUrl(otherPort, 'http://localhost:5173', ['http://localhost:8080'])).toBe(otherPort);
    const https = 'https://localhost:8080/documents/a.md?sig=1';
    expect(resolveUploadUrl(https, 'http://localhost:5173', ['http://localhost:8080'])).toBe(https);
  });

  it('tolerates a trailing slash or path in a configured proxy origin', () => {
    const url = resolveUploadUrl(presigned, 'http://localhost:5173', ['http://localhost:8080/']);
    expect(url.startsWith('http://localhost:5173/documents/')).toBe(true);
  });

  it('ignores malformed entries in the list and malformed URLs', () => {
    expect(resolveUploadUrl(presigned, 'http://localhost:5173', ['not a url'])).toBe(presigned);
    expect(resolveUploadUrl('/relative/path', 'http://localhost:5173', ['http://localhost:8080'])).toBe('/relative/path');
  });
});
