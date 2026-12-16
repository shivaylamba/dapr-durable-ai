// End-to-end smoke test: drives the real app in Chromium against a running
// environment. See the "End-to-end smoke test" section of ../README.md.
//
//   node e2e/smoke.mjs
//
// Environment:
//   BASE_URL     where the app is served          (default http://localhost:5173)
//   E2E_SHOTS    directory for screenshots        (default: none taken)
//   E2E_HEADED   set to 1 to watch the browser
//   E2E_TIMEOUT  seconds to wait for a run or a document to change state (default 120)
import { mkdirSync } from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';

// Playwright is resolved with require so a global install (NODE_PATH) works as
// well as a local one. It is not a dependency of the app.
const { chromium } = createRequire(import.meta.url)('playwright');

const BASE_URL = (process.env.BASE_URL ?? 'http://localhost:5173').replace(/\/+$/, '');
const SHOTS = process.env.E2E_SHOTS ?? '';
// Generous on purpose: workflows are durable, so under load or during a
// rollout a step is late rather than lost.
const TIMEOUT = Number(process.env.E2E_TIMEOUT ?? 120) * 1000;
const USERS = {
  alice: { password: 'alice-dev-password', email: 'alice@acme.test', tenant: 'acme', roles: 'approver, user' },
  bob: { password: 'bob-dev-password', email: 'bob@globex.test', tenant: 'globex', roles: 'user' },
};

const marker = `zq${Date.now().toString(36)}${Math.floor(Math.random() * 1e6).toString(36)}`;
const engine = `quux${marker}`;
const filename = `ledger-${marker}.md`;
const question = `Where does the ${marker} protocol store its ledger?`;
const content =
  `# Ledger design\n\nThe ${marker} protocol stores its ledger in the ${engine} engine. ` +
  `It was chosen for durability.\n\n## Unrelated\n\nBananas are rich in potassium.\n`;

function step(message) {
  console.log(`[${new Date().toISOString().slice(11, 19)}] ${message}`);
}

function assert(condition, message) {
  if (!condition) throw new Error(`Assertion failed: ${message}`);
}

async function shot(page, name, { width, scheme }) {
  if (!SHOTS) return;
  mkdirSync(SHOTS, { recursive: true });
  await page.setViewportSize({ width, height: width < 600 ? 844 : 900 });
  await page.emulateMedia({ colorScheme: scheme });
  // Start from the top so the sticky header is captured where it belongs, and
  // park the pointer so no hover style is captured.
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.mouse.move(0, 0);
  await page.waitForTimeout(150);
  await page.screenshot({ path: path.join(SHOTS, `${name}-${width}-${scheme}.png`), fullPage: true });
}

async function shots(page, name) {
  for (const width of [1440, 390]) {
    for (const scheme of ['light', 'dark']) await shot(page, name, { width, scheme });
  }
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.emulateMedia({ colorScheme: 'light' });
}

function watchForErrors(page, errors) {
  page.on('pageerror', (error) => errors.push(`page error: ${error.message}`));
  page.on('console', (message) => {
    if (message.type() !== 'error') return;
    const text = message.text();
    // The browser logs every non-2xx response. The ones this test provokes on
    // purpose are asserted through the UI instead.
    if (/Failed to load resource/.test(text)) return;
    errors.push(`console error: ${text}`);
  });
}

async function signIn(page, username) {
  const user = USERS[username];
  await page.goto(BASE_URL);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await page.locator('#username').fill(username);
  await page.locator('#password').fill(user.password);
  await page.locator('#kc-login').click();
  await page.waitForURL((url) => url.origin === new URL(BASE_URL).origin && !url.searchParams.has('code'));
  await page.getByTestId('me-name').waitFor();
  assert((await page.getByTestId('me-name').textContent()) === user.email, `${username}: email shown`);
  assert((await page.getByTestId('me-tenant').textContent()) === user.tenant, `${username}: tenant shown`);
  assert((await page.getByTestId('me-roles').textContent()) === user.roles, `${username}: roles shown`);
  const stored = await page.evaluate(() => ({
    local: Object.keys(window.localStorage),
    session: Object.keys(window.sessionStorage),
  }));
  assert(stored.local.length === 0, `nothing is written to localStorage (found ${stored.local.join(', ')})`);
  assert(stored.session.some((key) => key.startsWith('oidc.user:')), 'the session is kept in sessionStorage');
  step(`signed in as ${username} (tenant ${user.tenant}, roles ${user.roles})`);
}

async function signOut(page) {
  await page.getByRole('button', { name: 'Sign out' }).click();
  await page.getByRole('button', { name: 'Sign in' }).waitFor();
  step('signed out');
}

function run(page, index) {
  return page.getByTestId('run').nth(index);
}

async function ask(page, text, { approval }) {
  const before = await page.getByTestId('run').count();
  await page.getByTestId('question').fill(text);
  await page.getByTestId('require-approval').setChecked(approval);
  await page.getByTestId('question').press('Enter');
  await run(page, before).waitFor();
  return run(page, before);
}

async function waitForStatus(card, status, timeout = TIMEOUT) {
  await card.and(card.page().locator(`[data-status="${status}"]`)).waitFor({ timeout });
}

async function aliceFlow(browser) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2 });
  const page = await context.newPage();
  const errors = [];
  watchForErrors(page, errors);

  const researchPosts = [];
  page.on('request', (request) => {
    if (request.method() === 'POST' && new URL(request.url()).pathname === '/v1/research') {
      researchPosts.push(request.postDataJSON());
    }
  });

  if (SHOTS) {
    await page.goto(BASE_URL);
    await page.getByRole('button', { name: 'Sign in' }).waitFor();
    await shots(page, 'signed-out');
  }
  await signIn(page, 'alice');

  // Documents: register, PUT to the presigned URL, complete, wait for indexing.
  await page.getByRole('link', { name: 'Documents' }).click();
  await page.getByRole('heading', { name: 'Documents' }).waitFor();
  const puts = [];
  page.on('request', (request) => {
    if (request.method() === 'PUT') puts.push(request);
  });
  await page.getByTestId('file-input').setInputFiles([
    { name: filename, mimeType: 'text/markdown', buffer: Buffer.from(content) },
    { name: `broken-${marker}.pdf`, mimeType: 'application/pdf', buffer: Buffer.from('this is not a PDF file\n') },
  ]);
  const row = page.getByTestId('document').filter({ hasText: filename });
  await row.and(page.locator('[data-status="indexed"]')).waitFor({ timeout: TIMEOUT });
  assert(/\d+ chunks?/.test(await row.textContent()), 'the indexed document shows its chunk count');
  assert(puts.length === 2, `two uploads were PUT to object storage (saw ${puts.length})`);
  for (const put of puts) {
    assert(new URL(put.url()).pathname.startsWith('/documents/'), 'the upload goes to the object store path');
    assert(put.headers().authorization === undefined, 'the API token is not sent to object storage');
  }
  step(`uploaded ${filename}; it is indexed`);

  const broken = page.getByTestId('document').filter({ hasText: `broken-${marker}.pdf` });
  await broken.and(page.locator('[data-status="failed"]')).waitFor({ timeout: TIMEOUT });
  assert(/Ingestion failed: \S+/.test(await broken.textContent()), 'a failed document shows why it failed');
  step('an unreadable PDF shows as failed, with the reason');
  await shots(page, 'documents');

  // Token renewal: the next API call is answered 401 once, as an expired token
  // would be. The app must renew with the refresh token and repeat the call.
  let refreshGrants = 0;
  page.on('request', (request) => {
    if (request.url().endsWith('/protocol/openid-connect/token') && (request.postData() ?? '').includes('grant_type=refresh_token')) {
      refreshGrants++;
    }
  });
  let rejected = 0;
  await page.route('**/v1/documents', async (route) => {
    if (rejected++ === 0) await route.fulfill({ status: 401, contentType: 'text/plain', body: 'Jwt is expired' });
    else await route.continue();
  });
  const retried = page.waitForResponse((response) => response.url().endsWith('/v1/documents') && response.status() === 200);
  await page.getByRole('button', { name: 'Refresh', exact: true }).click();
  await retried;
  await page.getByRole('button', { name: 'Refresh', exact: true }).waitFor();
  await page.unroute('**/v1/documents');
  assert(rejected >= 2 && refreshGrants === 1, `a 401 triggers one token refresh and a retry (refreshes: ${refreshGrants})`);
  assert((await page.getByText('could not be loaded').count()) === 0, 'the retried request succeeds without an error on screen');
  await row.waitFor();
  step('a 401 was recovered by refreshing the token and retrying');

  // Research with an approval gate. The vector index trails ingestion by a few
  // seconds, so an empty answer is retried.
  await page.getByRole('link', { name: 'Research' }).click();
  let card;
  for (let attempt = 1; ; attempt++) {
    card = await ask(page, question, { approval: true });
    await waitForStatus(card, 'awaiting_approval');
    assert((await card.getByTestId('approval').getByTestId('plan').locator('li').count()) > 0, 'the plan is shown for approval');
    if (attempt === 1) await shots(page, 'approval-alice');
    await card.getByRole('button', { name: 'Approve plan' }).click();
    await waitForStatus(card, 'completed');
    if ((await card.getByTestId('citation').count()) > 0) break;
    assert(attempt < 20, `the uploaded document became searchable (last answer: ${await card.getByTestId('answer').textContent()})`);
    step(`attempt ${attempt}: nothing found yet, asking again`);
    await page.waitForTimeout(5000);
  }
  const answer = await card.getByTestId('answer').textContent();
  assert(answer.includes(engine), `the answer names the engine (${answer})`);
  assert((await card.getByTestId('citation-marker').count()) > 0, 'the answer has citation markers');
  const source = card.getByTestId('citation').filter({ hasText: filename });
  assert((await source.count()) > 0, 'a citation names the uploaded file');
  assert((await card.getByTestId('steps').locator('li').count()) >= 3, 'the progress timeline lists the steps');
  step(`approved the plan; the answer cites ${filename}`);

  await card.getByTestId('citation-marker').first().click();
  const targetId = await page.evaluate(() => document.querySelector(':target')?.getAttribute('data-testid'));
  assert(targetId === 'citation', 'a citation marker links to its source');

  // Follow-up in the same conversation.
  const followUp = await ask(page, `And why was the ${engine} engine chosen?`, { approval: false });
  await waitForStatus(followUp, 'completed');
  const sessionIds = researchPosts.map((body) => body.session_id);
  assert(sessionIds[0] === undefined, 'the first question starts a new session');
  assert(sessionIds.slice(1).every((id) => typeof id === 'string' && id === sessionIds[1]), 'follow-ups reuse the session ID');
  const runCount = await page.getByTestId('run').count();
  step(`asked a follow-up in the same session (${runCount} runs in the conversation)`);
  await shots(page, 'research');

  // A reload restores the conversation from the API.
  await page.reload();
  await page.getByTestId('run').first().waitFor();
  assert((await page.getByTestId('run').count()) === runCount, 'the conversation is restored after a reload');
  await run(page, runCount - 1).locator('summary').click();
  await run(page, runCount - 1).getByTestId('steps').waitFor();
  step('reloaded: the conversation and its steps came back');

  // Cancel a run that is waiting for approval, then start over.
  const waiting = await ask(page, question, { approval: true });
  await waitForStatus(waiting, 'awaiting_approval');
  await waiting.getByRole('button', { name: 'Cancel run' }).click();
  await waitForStatus(waiting, 'cancelled');
  step('cancelled a waiting run');
  await page.getByRole('button', { name: 'New conversation' }).click();
  await page.getByText('No questions in this conversation yet.').waitFor();
  const fresh = await ask(page, 'What are bananas rich in?', { approval: false });
  await waitForStatus(fresh, 'completed');
  assert(researchPosts.at(-1).session_id === undefined, 'a new conversation starts a new session');
  step('started a new conversation');

  // Clean up the documents this run created.
  await page.getByRole('link', { name: 'Documents' }).click();
  for (const name of [filename, `broken-${marker}.pdf`]) {
    const item = page.getByTestId('document').filter({ hasText: name });
    await item.getByRole('button', { name: `Delete ${name}` }).click();
    await item.getByRole('button', { name: 'Confirm delete' }).click();
    await item.waitFor({ state: 'detached' });
  }
  step('deleted the uploaded documents');

  await signOut(page);
  await context.close();
  return errors;
}

async function bobFlow(browser) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2 });
  const page = await context.newPage();
  const errors = [];
  watchForErrors(page, errors);
  await signIn(page, 'bob');

  const card = await ask(page, 'What does the onboarding guide say about laptops?', { approval: true });
  await waitForStatus(card, 'awaiting_approval');
  const approve = card.getByRole('button', { name: 'Approve plan' });
  const reject = card.getByRole('button', { name: 'Reject plan' });
  assert(await approve.isDisabled(), 'Approve is disabled without the approver role');
  assert(await reject.isDisabled(), 'Reject is disabled without the approver role');
  const why = await card.getByTestId('approval-denied').textContent();
  assert(/does not have the approver role/.test(why), 'the page explains why approval is unavailable');
  step('bob cannot approve: buttons are disabled and the reason is shown');
  await shots(page, 'approval-bob');

  await card.getByRole('button', { name: 'Cancel run' }).click();
  await waitForStatus(card, 'cancelled');
  await signOut(page);
  await context.close();
  return errors;
}

const browser = await chromium.launch(process.env.E2E_HEADED ? { headless: false } : undefined);
let failed = false;
try {
  step(`app under test: ${BASE_URL}; marker ${marker}`);
  const errors = [...(await aliceFlow(browser)), ...(await bobFlow(browser))];
  assert(errors.length === 0, `no unexpected browser errors:\n  ${errors.join('\n  ')}`);
  step('PASS');
} catch (error) {
  failed = true;
  console.error(`FAIL: ${error instanceof Error ? (error.stack ?? error.message) : String(error)}`);
} finally {
  await browser.close();
}
process.exit(failed ? 1 : 0);
