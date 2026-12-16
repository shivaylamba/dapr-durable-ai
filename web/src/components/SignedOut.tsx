import { useState } from 'react';
import { useApp } from '../context';
import { errorMessage } from '../lib/format';

export function SignedOut({ notice }: { notice: string | null }) {
  const { session, config } = useApp();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const signIn = () => {
    setPending(true);
    setError(null);
    session.signIn().catch((cause: unknown) => {
      setPending(false);
      setError(`The identity provider could not be reached: ${errorMessage(cause)}`);
    });
  };

  return (
    <main className="center-screen">
      <div className="panel narrow">
        <h1>Durable AI</h1>
        <p>
          Upload documents for your tenant, then ask research questions. Answers are built only from your tenant&apos;s
          documents and cite the passages they use.
        </p>
        {notice !== null && (
          <p className="notice warn" role="status">
            {notice}
          </p>
        )}
        {error !== null && (
          <p className="notice danger" role="alert">
            {error}
          </p>
        )}
        <button type="button" className="button" onClick={signIn} disabled={pending}>
          {pending ? 'Redirecting…' : 'Sign in'}
        </button>
        <p className="muted small">
          Sign-in is handled by <span className="break">{config.oidcIssuer}</span>.
        </p>
      </div>
    </main>
  );
}
