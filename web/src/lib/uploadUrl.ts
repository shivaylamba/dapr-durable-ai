/**
 * Decides where the browser sends the bytes of a presigned upload.
 *
 * The API returns an absolute URL on the object store, signed for that store's
 * Host header. Two cases:
 *
 * 1. The store's origin is listed in `proxyOrigins` and differs from the page's
 *    origin. This is local development: the page runs on the Vite dev server,
 *    which forwards /documents to the edge and rewrites the Host header to the
 *    one the signature expects. The request goes to the same path and query on
 *    the page's own origin, so no cross-origin request is needed.
 *
 * 2. Anything else. The URL is used exactly as returned. In production the
 *    store is a separate origin with CORS configured, and `proxyOrigins` is
 *    empty.
 *
 * The path and query are carried over as the URL parser reports them, which
 * leaves existing percent-escapes untouched. Decoding and re-encoding them
 * would change the bytes the signature was computed over.
 */
export function resolveUploadUrl(presignedUrl: string, pageOrigin: string, proxyOrigins: readonly string[]): string {
  let target: URL;
  try {
    target = new URL(presignedUrl);
  } catch {
    return presignedUrl;
  }
  if (target.origin === pageOrigin) return presignedUrl;

  const proxied = proxyOrigins.some((candidate) => originOf(candidate) === target.origin);
  if (!proxied) return presignedUrl;

  return pageOrigin + target.pathname + target.search;
}

function originOf(value: string): string | null {
  try {
    return new URL(value).origin;
  } catch {
    return null;
  }
}
