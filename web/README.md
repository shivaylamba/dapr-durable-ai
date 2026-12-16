# Durable AI web app

The browser UI for the platform: sign in with Keycloak, manage a tenant's
documents, and run research questions with live progress, plan approval and
cited answers.

React 18, TypeScript (strict), Vite. One runtime dependency besides React:
`oidc-client-ts`. No UI kit, no state library, no third-party requests at
runtime (system fonts, no analytics).

## Run it locally

The local cluster's edge gateway must be up on `http://localhost:8080`.

```sh
cd web
npm ci
npm run dev        # http://localhost:5173
```

Dev users: `alice` / `alice-dev-password` (tenant acme, roles user and
approver) and `bob` / `bob-dev-password` (tenant globex, role user).

| Command         | What it does                                              |
| --------------- | --------------------------------------------------------- |
| `npm run dev`   | Vite dev server on port 5173, proxying to the edge        |
| `npm run build` | Type-check (`tsc -b`) and build to `dist/`                |
| `npm run lint`  | ESLint (flat config, typescript-eslint strict, type-aware) |
| `npm test`      | Vitest unit tests                                         |
| `npm run e2e`   | Playwright smoke test against a running environment       |

The dev server proxies `/v1`, `/realms`, `/resources` and `/documents` to the
edge (`EDGE_URL`, default `http://localhost:8080`), so API calls and uploads
are same-origin for the browser. The edge answers CORS preflights to `/v1`
with 401, so the API cannot be called cross-origin.

## Runtime configuration

The app fetches `/config.json` before it starts. Nothing environment-specific
is compiled in, so one image runs everywhere.

| Key                  | Required | Meaning                                                                                   |
| -------------------- | -------- | ----------------------------------------------------------------------------------------- |
| `oidcIssuer`         | yes      | OIDC issuer URL, exactly as in the tokens' `iss` claim                                    |
| `oidcClientId`       | yes      | Public client ID (`durable-ai-web`)                                                       |
| `apiBase`            | no       | API origin. Empty or absent: the page's own origin                                        |
| `uploadProxyOrigins` | no       | Object-store origins reachable through the page's own origin. Default `[]`. See below     |
| `oidcMetadata`       | no       | Corrections laid over the issuer's discovery document, keyed by its field names. See below |

`public/config.json` holds the local values and is what the image serves by
default. **In the container the file is `/usr/share/nginx/html/config.json`.**
Replace it with a ConfigMap mount:

```yaml
volumeMounts:
  - name: web-config
    mountPath: /usr/share/nginx/html/config.json
    subPath: config.json
    readOnly: true
```

A `subPath` mount is not updated in place when the ConfigMap changes; roll the
pods. The file is served with `Cache-Control: no-cache`, so browsers pick up a
new one on their next load.

### Upload URLs (`uploadProxyOrigins`)

`POST /v1/documents` returns a presigned URL on the object store, signed for
that store's `Host`. The rule, in `src/lib/uploadUrl.ts`:

- If the URL's origin is listed in `uploadProxyOrigins` and is not the page's
  origin, the bytes are sent to the same path and query on the page's origin.
  This is the Vite dev server case: its `/documents` proxy forwards to the edge
  with `changeOrigin`, which restores the `Host` the signature covers.
- Otherwise the URL is used exactly as returned. In production the object
  store is its own origin with CORS configured, and the list is empty.

The API access token is never sent to the object store.

### Discovery corrections (`oidcMetadata`)

Normally absent. The local Keycloak advertises its token endpoint as
`http://localhost/...` (no port): it runs with `hostname-backchannel-dynamic`
and derives back-channel URLs from proxy headers, and the edge does not
forward the public port. A browser cannot reach that URL, so the local
`config.json` pins `token_endpoint` to the real one. When the key is present
the app fetches the discovery document itself and lays the corrections over
it. Remove the key once the identity provider advertises reachable URLs.

## Authentication and token storage

Authorization code flow with PKCE (S256) through `oidc-client-ts`. Access
tokens live five minutes. They are renewed with the refresh token shortly
before expiry, and any API call that still gets a 401 renews once and retries
(`src/api/client.ts`). If the refresh token is refused, the user is returned to
the sign-in screen with an explanation.

**Tokens are kept in `sessionStorage`, not `localStorage`.** Both the user
store and the in-flight sign-in state (PKCE verifier) use
`WebStorageStateStore` on `sessionStorage`. The reasons:

- It is scoped to one tab and cleared when the tab closes, so tokens do not
  outlive the browsing session or leak to other tabs. `localStorage` persists
  indefinitely and is shared by every tab on the origin.
- Memory-only storage would be stricter, but a reload would lose the session.
  Restoring it silently needs a hidden iframe and the identity provider's
  cookie, which browsers block when the provider is on another site, and it
  would force `frame-src` into the CSP. A reload that keeps the session without
  an iframe is worth the small difference.
- Neither store protects tokens from script running in the page. That risk is
  handled by not having such script: a strict CSP (`script-src 'self'`), no
  third-party code at runtime, and all API text rendered as text nodes.

The research conversation's `session_id` is also kept in `sessionStorage`,
under the user's subject, so a reload restores the conversation from the API.
Runs and documents are never stored in the browser.

## How the research view stays current

`EventSource` cannot send an `Authorization` header, so the event stream is
read with `fetch` and parsed by `src/lib/sse.ts`. Each `run` event carries the
whole run. The client (`ApiClient.followRun`):

- reconnects with backoff when a connection drops, and shows that it is doing so;
- reconnects for a fresh snapshot when an open stream delivers no run event for
  45 seconds, which bounds staleness if the server misses an update;
- stops on a final status, and gives up (with a visible reason and a Reconnect
  button) on 401, 403 or 404.

Snapshots are ordered by `updated_at` parsed as a time, never compared as
strings: the API trims trailing zeros from fractional seconds
(`src/lib/runs.ts`).

Answers, snippets and filenames are untrusted. They are rendered as text;
`[n]` markers become links only when the run has a citation with that number
(`src/lib/citations.ts`).

## Routes

| Path       | View      |
| ---------- | --------- |
| `/`        | Research  |
| `/library` | Documents |

The documents view is not at `/documents` because the edge routes that prefix
to the object store.

## Container

```sh
# from the repository root
docker build -f build/web.Dockerfile -t durable-ai-web .
# behind a TLS-inspecting proxy
docker build --secret id=extra_ca,src=/path/to/ca.pem -f build/web.Dockerfile -t durable-ai-web .
```

- nginx (`nginxinc/nginx-unprivileged:stable-alpine`) serving `dist/` on
  **port 8080** as uid/gid 101.
- Works with `readOnlyRootFilesystem: true` when `/tmp` is writable (an
  `emptyDir`): the pid file, nginx temp paths and the rendered site
  configuration are all under `/tmp`.
- `GET /healthz` returns 204.
- Unknown paths fall back to `index.html`. Missing files under `/assets/` and
  anything under `/v1/` return 404 instead.
- `/assets/*` (hashed names): `Cache-Control: public, max-age=31536000,
  immutable`. Everything else, including `index.html` and `config.json`:
  `no-cache`.
- Security headers on every response: Content-Security-Policy,
  `X-Content-Type-Options`, `X-Frame-Options`, `Referrer-Policy`,
  `Cross-Origin-Opener-Policy`, `Permissions-Policy`. HSTS is left to whatever
  terminates TLS.

**`CSP_CONNECT_SRC`** (environment variable, default `'self'`) is the CSP
`connect-src` list. The default is right when the API, the issuer and the
object store are all reached through the page's own origin. When `config.json`
points at other origins, list them, or the browser blocks sign-in and uploads:

```yaml
env:
  - name: CSP_CONNECT_SRC
    value: "'self' https://auth.example.com https://objects.example.com"
```

## End-to-end smoke test

`e2e/smoke.mjs` drives the real app in Chromium: sign-in through the Keycloak
page, upload and indexing, a failed ingestion, token renewal after a 401, a
research run with plan approval and a cited answer, a follow-up in the same
session, restore after reload, cancel, new conversation, clean-up, and the
approver check as `bob`.

Run it with the app serving (`npm run dev`) and Playwright resolvable by Node
(a global install on `NODE_PATH`, or `npm i --no-save playwright`):

```sh
npm run e2e                                   # BASE_URL defaults to http://localhost:5173
E2E_SHOTS=/tmp/ui-shots npm run e2e           # also saves screenshots (1440 and 390 px, light and dark)
```

It creates runs in both dev tenants and deletes the documents it uploads.

## Layout

```
public/config.json        local runtime configuration
nginx/                    nginx.conf and the site template used by the image
src/config.ts             loads and validates config.json
src/auth/session.ts       OIDC session: sign-in, renewal, sign-out
src/api/                  API client (auth, retry, event stream) and types
src/lib/                  pure logic with unit tests: sse, citations, uploadUrl, runs; router, formatting
src/hooks/                useDocuments (list, upload, poll), useConversation (runs, streams)
src/components/           views
e2e/smoke.mjs             Playwright smoke test
```
