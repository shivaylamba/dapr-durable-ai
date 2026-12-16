// k6 load test. Three kinds of traffic at once, the way real use mixes them:
//   reads     cheap API reads at a constant arrival rate
//   research  full research runs: start, then follow until the answer arrives
//   ingest    register, upload, confirm, then wait until the document is indexed
//
//   k6 run -e BASE_URL=http://localhost:8080 -e USERS=40 test/load/load.js
// Users come from test/load/setup-users.sh (one tenant each).
import http from 'k6/http';
import { check, sleep } from 'k6';
import { Counter, Trend } from 'k6/metrics';

const BASE = __ENV.BASE_URL || 'http://localhost:8080';
const USERS = parseInt(__ENV.USERS || '40');
const DURATION = __ENV.DURATION || '2m';

const researchSeconds = new Trend('research_run_seconds');
const ingestSeconds = new Trend('ingest_seconds');
const researchDone = new Counter('research_runs_completed');
const researchBad = new Counter('research_runs_not_completed');
const ingestDone = new Counter('documents_indexed');
const ingestBad = new Counter('documents_not_indexed');
const throttled = new Counter('throttled_429');

export const options = {
  scenarios: {
    reads: { executor: 'constant-arrival-rate', exec: 'reads', rate: parseInt(__ENV.READ_RPS || '60'), timeUnit: '1s',
             duration: DURATION, preAllocatedVUs: 40, maxVUs: 200 },
    research: { executor: 'ramping-vus', exec: 'research', startVUs: 0,
                stages: [{ duration: '30s', target: parseInt(__ENV.RESEARCH_VUS || '16') }, { duration: DURATION, target: parseInt(__ENV.RESEARCH_VUS || '16') }] },
    ingest: { executor: 'constant-arrival-rate', exec: 'ingest', rate: parseInt(__ENV.INGEST_PER_SEC || '2'), timeUnit: '1s',
              duration: DURATION, preAllocatedVUs: 20, maxVUs: 100 },
  },
  thresholds: {
    'http_req_failed{scenario:reads}': ['rate<0.01'],
    'http_req_duration{scenario:reads}': ['p(95)<500'],
    research_runs_not_completed: ['count==0'],
    documents_not_indexed: ['count==0'],
  },
  summaryTrendStats: ['avg', 'med', 'p(95)', 'p(99)', 'max'],
};

export function setup() {
  const tokens = [];
  for (let i = 0; i < USERS; i++) {
    const res = http.post(`${BASE}/realms/durable-ai/protocol/openid-connect/token`, {
      grant_type: 'password', client_id: 'durable-ai-web', scope: 'openid',
      username: `load-${String(i).padStart(3, '0')}`, password: 'load-test-password',
    });
    if (res.status !== 200) throw new Error(`token for user ${i}: ${res.status} ${res.body}`);
    tokens.push(res.json('access_token'));
  }
  return { tokens };
}

function auth(data) {
  const token = data.tokens[Math.floor(Math.random() * data.tokens.length)];
  return { headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' } };
}

function note(res) { if (res.status === 429) throttled.add(1); return res; }

export function reads(data) {
  const res = note(http.get(`${BASE}${Math.random() < 0.5 ? '/v1/documents' : '/v1/research'}`, auth(data)));
  check(res, { 'read is 200': (r) => r.status === 200 });
}

export function research(data) {
  const params = auth(data);
  const started = Date.now();
  const res = note(http.post(`${BASE}/v1/research`, JSON.stringify({ question: 'How are workflow timers kept durable?' }), params));
  if (!check(res, { 'run accepted': (r) => r.status === 202 })) { researchBad.add(1); sleep(1); return; }
  const id = res.json('id');
  for (let i = 0; i < 120; i++) {
    sleep(0.5);
    const status = note(http.get(`${BASE}/v1/research/${id}`, params)).json('status');
    if (status === 'completed') { researchSeconds.add((Date.now() - started) / 1000); researchDone.add(1); return; }
    if (['failed', 'rejected', 'expired', 'cancelled'].includes(status)) break;
  }
  researchBad.add(1);
}

const body = '# Timers\n\nWorkflow timers are durable because the Scheduler stores them in etcd.\n\n' +
  '## Retries\n\nActivity retries wait on durable timers, so a backoff survives a restart.\n'.repeat(8);

export function ingest(data) {
  const params = auth(data);
  const started = Date.now();
  const created = note(http.post(`${BASE}/v1/documents`, JSON.stringify({
    filename: `load-${__VU}-${__ITER}.md`, content_type: 'text/markdown', size: body.length }), params));
  if (!check(created, { 'document registered': (r) => r.status === 201 })) { ingestBad.add(1); return; }
  const id = created.json('document.id');
  const put = http.put(created.json('upload.url'), body, { headers: { 'Content-Type': 'text/markdown' } });
  const done = note(http.post(`${BASE}/v1/documents/${id}/complete`, null, params));
  if (!check(put, { 'upload ok': (r) => r.status === 200 }) || !check(done, { 'confirm accepted': (r) => r.status === 202 })) { ingestBad.add(1); return; }
  for (let i = 0; i < 120; i++) {
    sleep(0.5);
    const status = note(http.get(`${BASE}/v1/documents/${id}`, params)).json('status');
    if (status === 'indexed') { ingestSeconds.add((Date.now() - started) / 1000); ingestDone.add(1); return; }
    if (status === 'failed') break;
  }
  ingestBad.add(1);
}
