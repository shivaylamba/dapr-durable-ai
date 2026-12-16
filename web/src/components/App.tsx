import { useCallback, useEffect, useState, useSyncExternalStore } from 'react';
import type { Me } from '../api/types';
import { useApp } from '../context';
import { useConversation } from '../hooks/useConversation';
import { useDocuments } from '../hooks/useDocuments';
import { errorMessage } from '../lib/format';
import { Link, usePath } from '../lib/router';
import { DocumentsView } from './DocumentsView';
import { ResearchView } from './ResearchView';
import { Shell } from './Shell';
import { SignedOut } from './SignedOut';

export function App() {
  const { session } = useApp();
  const auth = useSyncExternalStore(session.subscribe, session.snapshot);
  if (auth.user === null) return <SignedOut notice={auth.notice} />;
  // Keyed by subject so nothing loaded for one user is ever shown to the next.
  return <SignedIn key={auth.user.profile.sub} username={auth.user.profile.preferred_username ?? null} />;
}

type Profile = { state: 'loading' } | { state: 'error'; message: string } | { state: 'ready'; me: Me };

function SignedIn({ username }: { username: string | null }) {
  const { api, session } = useApp();
  const [profile, setProfile] = useState<Profile>({ state: 'loading' });
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    api
      .me(controller.signal)
      .then((me) => setProfile({ state: 'ready', me }))
      .catch((error: unknown) => {
        if (!controller.signal.aborted) setProfile({ state: 'error', message: errorMessage(error) });
      });
    return () => controller.abort();
  }, [api, attempt]);

  const retry = useCallback(() => {
    setProfile({ state: 'loading' });
    setAttempt((n) => n + 1);
  }, []);

  if (profile.state === 'loading') {
    return (
      <main className="center-screen">
        <p className="muted" role="status">
          Loading your account…
        </p>
      </main>
    );
  }
  if (profile.state === 'error') {
    return (
      <main className="center-screen">
        <div className="panel narrow" role="alert">
          <h1>Your account could not be loaded</h1>
          <p>{profile.message}</p>
          <div className="row">
            <button type="button" className="button" onClick={retry}>
              Try again
            </button>
            <button type="button" className="button secondary" onClick={() => void session.signOut()}>
              Sign out
            </button>
          </div>
        </div>
      </main>
    );
  }
  return <Workspace me={profile.me} username={username} />;
}

function Workspace({ me, username }: { me: Me; username: string | null }) {
  // Both live above the views so an upload or a running stream survives a
  // switch between the two tabs.
  const documents = useDocuments();
  const conversation = useConversation(me.subject);
  const path = usePath();

  let view;
  if (path === '/') view = <ResearchView me={me} conversation={conversation} documents={documents} />;
  else if (path === '/library') view = <DocumentsView documents={documents} tenant={me.tenant} />;
  else {
    view = (
      <section className="panel">
        <h1>Page not found</h1>
        <p>
          There is nothing at <code>{path}</code>. Go to <Link to="/">Research</Link> or{' '}
          <Link to="/library">Documents</Link>.
        </p>
      </section>
    );
  }

  return (
    <Shell me={me} username={username} path={path}>
      {view}
    </Shell>
  );
}
