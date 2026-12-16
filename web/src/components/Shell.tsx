import { useState, type ReactNode } from 'react';
import type { Me } from '../api/types';
import { useApp } from '../context';
import { Link } from '../lib/router';

// Keycloak adds these to every account. They grant nothing in this app, so
// showing them would only obscure the roles that matter here.
const HOUSEKEEPING_ROLES = /^(offline_access|uma_authorization|default-roles-.*)$/;

interface ShellProps {
  me: Me;
  username: string | null;
  path: string;
  children: ReactNode;
}

export function Shell({ me, username, path, children }: ShellProps) {
  const { session } = useApp();
  const [signingOut, setSigningOut] = useState(false);
  const roles = me.roles.filter((role) => !HOUSEKEEPING_ROLES.test(role)).sort();
  const name = me.email || username || me.subject;

  const signOut = () => {
    setSigningOut(true);
    session.signOut().catch(() => setSigningOut(false));
  };

  return (
    <>
      <header className="topbar">
        <div className="topbar-inner">
          <span className="brand">Durable AI</span>
          <nav aria-label="Sections" className="tabs">
            <Link to="/" aria-current={path === '/' ? 'page' : undefined}>
              Research
            </Link>
            <Link to="/library" aria-current={path === '/library' ? 'page' : undefined}>
              Documents
            </Link>
          </nav>
          <div className="account">
            <dl className="identity">
              <div>
                <dt className="visually-hidden">Signed in as</dt>
                <dd className="identity-name" data-testid="me-name">
                  {name}
                </dd>
              </div>
              <div>
                <dt>Tenant</dt>
                <dd data-testid="me-tenant">{me.tenant}</dd>
              </div>
              <div>
                <dt>{roles.length === 1 ? 'Role' : 'Roles'}</dt>
                <dd data-testid="me-roles">{roles.length > 0 ? roles.join(', ') : 'none'}</dd>
              </div>
            </dl>
            <button type="button" className="button secondary compact" onClick={signOut} disabled={signingOut}>
              Sign out
            </button>
          </div>
        </div>
      </header>
      <main className="page">{children}</main>
    </>
  );
}
