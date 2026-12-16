import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { ApiClient } from './api/client';
import { AuthSession } from './auth/session';
import { App } from './components/App';
import { loadConfig } from './config';
import { AppContext } from './context';
import { errorMessage } from './lib/format';
import './styles.css';

const container = document.getElementById('root');
if (container === null) throw new Error('index.html has no #root element');
const root = createRoot(container);

async function start(): Promise<void> {
  const config = await loadConfig();
  const session = await AuthSession.create(config);
  // Completing a sign-in redirect consumes a one-time code, so it happens
  // exactly once here, before React renders anything.
  await session.init();
  const api = new ApiClient(config.apiBase, session.tokens);
  root.render(
    <StrictMode>
      <AppContext.Provider value={{ config, session, api }}>
        <App />
      </AppContext.Provider>
    </StrictMode>,
  );
}

start().catch((error: unknown) => {
  root.render(
    <main className="center-screen">
      <div className="panel narrow" role="alert">
        <h1>The app could not start</h1>
        <p>{errorMessage(error)}</p>
        <p className="muted">
          The app reads its settings from <code>/config.json</code> and its sign-in metadata from the identity provider
          named there. Check that both are reachable, then reload.
        </p>
        <button type="button" className="button" onClick={() => window.location.reload()}>
          Reload
        </button>
      </div>
    </main>,
  );
});
