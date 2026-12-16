# Test results

Everything here ran on one machine: a three-node k3d cluster (Kubernetes 1.32) with 4 CPUs and 15 GB of memory shared between the cluster, its dependencies and the load generator. The model and the embedder were the local stand-ins. Dates are from the session that produced this repository.

## Unit and in-process tests

`make test`

| Suite | What it covers |
|---|---|
| `services/ingest` (10 tests) | The real workflow code on an in-process engine with fake activities: batch fan-out, child workflows for large documents, unchanged and empty documents, rejection with compensation, retry of transient embedding failures, compensation only after sibling batches finish, backfill ordering (cutover only after the index is ready, never when it is not), continue-as-new across 60 pages, one detached sweep per tenant. |
| `services/gateway` (9 tests) | Handlers with in-memory fakes: tenant and user taken from the token, cross-tenant access is 404, oversized uploads are deleted, broker and workflow failures are reported, approval needs the role and the right state, the event stream never delivers another tenant's update, resync after a change stream reconnect, a slow subscriber never blocks. |
| `pkg` | Chunking is deterministic and bounded, embedding provider behaviour and error classification, instance ID character rules. |
| `services/agent` (6 tests) | Plan parsing, the local model stand-in, citation extraction. |
| `web` (48 tests) | Event stream parser, citation rendering, upload URL rule, run ordering. |

One workflow test was checked by mutation: forcing the backfill to skip the index wait made two tests fail.

## End to end, through the edge

`make e2e` (6 tests, about 5 seconds), with tokens from Keycloak, through Envoy Gateway:

- requests without a token, with a malformed token, with a forged signature and with `alg: none` are refused
- upload, confirm, ingest via Kafka, confirm again (no double ingestion), ask with approval required, approve, answer cites the uploaded document
- another tenant gets 404 on the document, the run and its event stream, cannot approve, cancel, delete or confirm, and gets no answer from the first tenant's documents
- a follow-up question continues the session; a rejected plan ends the run with no search; cancelling stops a waiting run and it cannot be approved afterwards; a deleted document leaves the search index
- a user without the approver role cannot approve their own run
- a user who edits their own profile cannot change their tenant: Keycloak accepts the update (204) and ignores the attribute
- input validation, including a `tenant_id` in the request body

`make web-smoke`: a Playwright run against the UI as deployed behind the edge. Sign-in through Keycloak, upload, failed upload shown with its reason, token refresh after a 401, approval, answer with citation, follow-up, reload, cancel, delete, sign-out, and a second user who cannot approve.

## Access control

`make policy`: 14 checks, all passing, made against live sidecars with a real app's identity.

- the sidecar API refuses calls without the app's token
- ingest and gateway may not invoke knowledge search (403)
- ingest may not start `ResearchWorkflow`; gateway may not start `IngestWorkflow`; gateway may not purge research workflows
- the knowledge app port refuses requests that did not come through its sidecar
- a pod elsewhere in the cluster cannot reach the knowledge, ingest or gateway app ports; a control probe does reach an unprotected pod
- a foreign image and a `:latest` image are refused admission to the application namespace; a pinned image from an allowed registry is admitted

`make ratelimit`: 750 requests from one tenant in a burst, 160 answered 429; a request from another tenant at the same moment answered 200.

## Failure drills

`make chaos`: four drills, all passing.

| Drill | Result |
|---|---|
| Kill every ingest pod (the workflow hosts) with 10,877 of 13,680 chunks embedded | Document indexed. 13,680 chunks stored, ordinals 0 to 13,679, none missing, none duplicated. |
| Kill every knowledge pod (the activity hosts) with 11,466 of 13,680 chunks embedded | Same: exactly 13,680. |
| Delete a Dapr Scheduler replica while a run waits for approval, then approve | Run completed. |
| Kill every agent pod while a workflow waits on a 40-second approval timer | The timer fired; the workflow took the expiry branch at 41 seconds. |

## Operational workflows on the cluster

- **Backfill**: 1,046 chunks re-embedded from a 1,024-dimension model into a 512-dimension collection, index waited for, active pointer switched. The end-to-end suite passed against the new collection with no restart.
- **Reconcile**: one indexed document was set back to `uploaded` with an old timestamp and one abandoned upload record was inserted. The next scheduled sweep re-ingested the first and removed the second, 48 seconds after the change.

## Load

`make load`: two minutes, 40 users in 40 tenants, three kinds of traffic at once.

| Measure | Result |
|---|---|
| HTTP requests | 13,818, none failed |
| API reads at 60 per second | p95 43 ms |
| Research runs (16 concurrent users) | 656 completed, none failed; median 3.0 s, p95 6.5 s from request to answer |
| Documents ingested (2 per second) | 235 indexed, none failed; median 1.6 s, p95 20 s from registration to indexed |
| Autoscaling | agent 2 to 5 replicas (runs in flight), gateway 2 to 3 (request rate) |

Read this as behaviour, not capacity. The machine was saturated: the load generator, MongoDB, Kafka and every service shared four CPUs, which is where the ingestion tail comes from. The model stand-in answers in milliseconds; with a real model, run time is dominated by the model and the agent tier scales on runs in flight, as it did here.

## GitOps

A local Argo CD synced one service from a git commit using the chart and value files exactly as the production Applications reference them, reached Synced and Healthy, picked up a new commit, and recreated a NetworkPolicy deleted by hand. All 22 production Applications and the project are accepted by the API server in a server-side dry run.

## Not run

- Terraform `validate`, `plan`, `apply`; anything on Civo.
- Any GitHub Actions workflow.
- `make up` on a fresh machine (dry-run only). The cluster used for these results was assembled step by step during development.
- Voyage AI and Claude. The embedder and the model were the local stand-ins throughout.
- Image signature verification against a real signature.
- The full production Argo CD tree. One Application was synced for real; the rest were validated, not deployed.
