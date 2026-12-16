import { ErrorResponse, UserManager, WebStorageStateStore, type OidcMetadata, type User } from 'oidc-client-ts';
import type { TokenSource } from '../api/client';
import type { AppConfig } from '../config';

export interface AuthState {
  user: User | null;
  /** Shown on the sign-in screen: why the user is there, if not by choice. */
  notice: string | null;
}

interface SigninState {
  returnTo?: string;
}

/**
 * Owns the OIDC session: authorization code flow with PKCE against the
 * configured issuer, token renewal with the refresh token, and sign-out.
 *
 * Tokens and the in-flight PKCE state are kept in sessionStorage, never in
 * localStorage. See the README for the reasoning.
 */
export class AuthSession {
  private readonly manager: UserManager;
  private readonly appUrl: string;
  private state: AuthState = { user: null, notice: null };
  private readonly listeners = new Set<() => void>();
  private renewing: Promise<string | null> | null = null;

  /**
   * Builds the session. Discovery is normally left to the OIDC library. Only
   * when config.json carries metadata corrections is the discovery document
   * fetched here, so the corrections can be laid over it.
   */
  static async create(config: AppConfig): Promise<AuthSession> {
    if (Object.keys(config.oidcMetadata).length === 0) return new AuthSession(config);
    const url = `${config.oidcIssuer}/.well-known/openid-configuration`;
    let response: Response;
    try {
      response = await fetch(url);
    } catch {
      throw new Error(`The identity provider could not be reached at ${url}`);
    }
    if (!response.ok) throw new Error(`The identity provider returned HTTP ${response.status} for ${url}`);
    const discovered = (await response.json()) as Partial<OidcMetadata>;
    return new AuthSession(config, { ...discovered, ...config.oidcMetadata });
  }

  private constructor(config: AppConfig, metadata?: Partial<OidcMetadata>) {
    this.appUrl = window.location.origin + import.meta.env.BASE_URL;
    this.manager = new UserManager({
      authority: config.oidcIssuer,
      metadata,
      client_id: config.oidcClientId,
      redirect_uri: this.appUrl,
      post_logout_redirect_uri: this.appUrl,
      response_type: 'code',
      scope: 'openid profile email',
      userStore: new WebStorageStateStore({ store: window.sessionStorage }),
      stateStore: new WebStorageStateStore({ store: window.sessionStorage }),
      // Renews shortly before the access token expires, using the refresh
      // token. No hidden iframe is involved, so the page needs no frame-src.
      automaticSilentRenew: true,
      monitorSession: false,
      loadUserInfo: false,
    });
    this.manager.events.addUserLoaded((user) => this.set({ user, notice: null }));
    this.manager.events.addUserUnloaded(() => this.set({ ...this.state, user: null }));
  }

  /** Completes a sign-in redirect if this page load is one, else restores the stored session. */
  async init(): Promise<void> {
    const params = new URLSearchParams(window.location.search);
    if (params.has('state') && (params.has('code') || params.has('error'))) {
      let returnTo = import.meta.env.BASE_URL;
      try {
        const user = await this.manager.signinCallback();
        if (user) {
          const wanted = (user.state as SigninState | undefined)?.returnTo;
          // Only a path on this site: never navigate to a URL taken from state.
          if (wanted?.startsWith('/') && !wanted.startsWith('//')) returnTo = wanted;
          this.set({ user, notice: null });
        }
      } catch (error) {
        this.set({ user: null, notice: `Sign-in did not complete: ${describe(error)}` });
      } finally {
        // Drop the one-time code from the address bar and the history entry.
        window.history.replaceState(null, '', returnTo);
      }
      return;
    }

    const user = await this.manager.getUser();
    if (user === null) return;
    if (!user.expired) {
      this.set({ user, notice: null });
      return;
    }
    await this.renew();
  }

  readonly subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  readonly snapshot = (): AuthState => this.state;

  readonly tokens: TokenSource = {
    current: async () => {
      const user = this.state.user;
      if (user === null) return null;
      return user.expired ? this.renew() : user.access_token;
    },
    renew: () => this.renew(),
  };

  async signIn(): Promise<void> {
    const state: SigninState = { returnTo: window.location.pathname };
    await this.manager.signinRedirect({ state });
  }

  async signOut(): Promise<void> {
    await this.manager.signoutRedirect();
  }

  /** Concurrent callers share one renewal, so a refresh token is never used twice at once. */
  private renew(): Promise<string | null> {
    this.renewing ??= this.renewOnce().finally(() => {
      this.renewing = null;
    });
    return this.renewing;
  }

  private async renewOnce(): Promise<string | null> {
    const stored = await this.manager.getUser();
    if (!stored?.refresh_token) return this.end();
    try {
      const user = await this.manager.signinSilent();
      return user?.access_token ?? (await this.end());
    } catch (error) {
      // The identity provider refused the refresh token: the session is over.
      // Any other failure (network, timeout) may pass, so the session is kept
      // and the caller sees an ordinary request error.
      if (error instanceof ErrorResponse) return await this.end();
      throw error;
    }
  }

  private async end(): Promise<null> {
    await this.manager.removeUser();
    this.set({ user: null, notice: 'Your session has ended. Sign in again to continue.' });
    return null;
  }

  private set(next: AuthState): void {
    this.state = next;
    for (const listener of this.listeners) listener();
  }
}

function describe(error: unknown): string {
  if (error instanceof ErrorResponse) return error.error_description ?? error.error ?? 'the identity provider returned an error';
  return error instanceof Error ? error.message : 'unknown error';
}
