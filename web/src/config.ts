/**
 * Runtime configuration, fetched from /config.json before the app starts.
 *
 * It is a file next to index.html rather than build-time environment variables
 * so one built image runs in every environment: the deployment replaces the
 * file (in Kubernetes, with a ConfigMap mount) and nothing is rebuilt.
 */
export interface AppConfig {
  /** OIDC issuer URL, exactly as it appears in the tokens' `iss` claim. */
  oidcIssuer: string;
  oidcClientId: string;
  /** Origin (and optional path prefix) of the API. Empty means this page's origin. */
  apiBase: string;
  /**
   * Object-store origins that are reachable through this page's own origin.
   * See lib/uploadUrl.ts. Empty in production.
   */
  uploadProxyOrigins: string[];
  /**
   * Optional corrections to the issuer's discovery document, keyed by its
   * field names (for example "token_endpoint"). Normally absent. It exists for
   * an identity provider that advertises a URL browsers cannot reach, which
   * Keycloak does for its token endpoint when it derives back-channel URLs
   * from proxy headers that lack the public port.
   */
  oidcMetadata: Record<string, string>;
}

export function parseConfig(raw: unknown): AppConfig {
  if (typeof raw !== 'object' || raw === null) throw new Error('config.json must be a JSON object');
  const value = raw as Record<string, unknown>;

  const required = (key: string): string => {
    const field = value[key];
    if (typeof field !== 'string' || field.trim() === '') throw new Error(`config.json: "${key}" must be a non-empty string`);
    return field.trim();
  };

  const apiBase = value.apiBase ?? '';
  if (typeof apiBase !== 'string') throw new Error('config.json: "apiBase" must be a string');

  const proxyOrigins = value.uploadProxyOrigins ?? [];
  if (!Array.isArray(proxyOrigins) || !proxyOrigins.every((o): o is string => typeof o === 'string')) {
    throw new Error('config.json: "uploadProxyOrigins" must be an array of strings');
  }

  const metadata = value.oidcMetadata ?? {};
  if (typeof metadata !== 'object' || Array.isArray(metadata)) {
    throw new Error('config.json: "oidcMetadata" must be an object');
  }
  const oidcMetadata: Record<string, string> = {};
  for (const [key, field] of Object.entries(metadata)) {
    if (typeof field !== 'string') throw new Error(`config.json: "oidcMetadata.${key}" must be a string`);
    oidcMetadata[key] = field;
  }

  return {
    oidcIssuer: required('oidcIssuer').replace(/\/+$/, ''),
    oidcClientId: required('oidcClientId'),
    apiBase: apiBase.trim().replace(/\/+$/, ''),
    uploadProxyOrigins: proxyOrigins,
    oidcMetadata,
  };
}

export async function loadConfig(): Promise<AppConfig> {
  const response = await fetch(`${import.meta.env.BASE_URL}config.json`, { cache: 'no-store' });
  if (!response.ok) throw new Error(`Could not load config.json (HTTP ${response.status})`);
  let body: unknown;
  try {
    body = await response.json();
  } catch {
    throw new Error('config.json is not valid JSON');
  }
  return parseConfig(body);
}
