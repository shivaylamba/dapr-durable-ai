# Architecture

## The two flows

### Ingestion

1. The browser asks the gateway for an upload slot. The gateway records a document (`pending`) and returns a presigned URL. The bytes go from the browser straight to object storage.
2. The browser confirms the upload. The gateway checks the object exists and is within the size limit, marks the document `uploaded`, and publishes a `documents.events` message keyed by document ID.
3. The ingest app receives the event and schedules `IngestWorkflow` with an instance ID derived from the document ID and the object's ETag. The same event delivered twice maps to the same instance, so at-least-once delivery becomes exactly-once ingestion.
4. `IngestWorkflow` runs three steps:
   - `StageChunks` downloads the object, hashes it, extracts text, splits it into chunks, and stores them in a staging collection. Identical bytes to the version already indexed end the workflow here.
   - `EmbedBatch`, fanned out in batches of 64, is hosted by the **knowledge** app and called across apps. Documents over 512 chunks are split into child workflows so no single history grows large.
   - `IndexDocument` moves embedded chunks into the live knowledge collection, removes any tail left by a longer previous version, and marks the document `indexed`.
5. If any step exhausts its retries, a compensation activity marks the document `failed` with the reason, and the workflow ends as failed.

### Research

1. The gateway records a run and starts `ResearchWorkflow` in the **agent** app through Dapr's cross-app workflow API. It returns immediately with the run ID.
2. The workflow loads recent turns of the session, asks the model for a research plan, and, if approval is required, waits for an external event raced against a durable timer.
3. On approval it calls the `DurableAgent` as a child workflow. Each model call and each tool call inside the agent is a recorded activity.
4. The agent's only tool searches the tenant's documents by invoking the knowledge app. The tenant comes from the run record, never from the model.
5. A final activity stores the answer, keeps only the citations the answer actually uses, and appends the turn to session memory.
6. Throughout, activities update the run record. Each gateway replica holds one MongoDB change stream and fans updates out to its connected browsers as server-sent events.

## Workflow design rules

These are the rules the code follows. Each comes from how Dapr Workflow behaves.

- **References, not data.** Workflow inputs and outputs carry IDs, ranges and hashes. Chunk text and vectors stay in MongoDB. Dapr stalls a workflow, silently, when its history plus pending events reaches 95% of the sidecar body limit (4 MiB by default). There is an alert on the payload ratio.
- **Every activity is idempotent.** Dapr runs activities at least once. Chunk IDs are deterministic, writes are upserts, `EmbedBatch` skips chunks already embedded with the current model, and session memory records the run ID so a repeated append is a no-op. The failure drills check this by counting.
- **Deterministic IDs everywhere.** Workflow instance IDs, child workflow IDs and chunk IDs are derived, not random. That is what makes retries, duplicates and replays collapse.
- **The batch plan is recorded.** `StageChunks` returns the batch and range sizes it used. They land in workflow history, so a redeploy with different settings cannot change the plan of a run in flight.
- **Wait for siblings before compensating.** When one batch fails, the workflow still awaits the others before marking the document failed, so compensation never races running work.
- **Bounded histories.** Large fan-outs go to child workflows; long loops (`BackfillWorkflow`, `ReconcileWorkflow`) continue-as-new.
- **Durable waits.** Approval deadlines, retry backoffs and index polling are workflow timers. They cost nothing while pending and survive the loss of every host.
- **Changing workflow code.** `ResearchWorkflow` is registered as a named version. A changed workflow is registered as a new version while the old one stays registered, so runs finish on the code they started with. Small changes use `IsPatched`. Timing constants are documented as part of recorded behaviour.

## The operational workflows

**`BackfillWorkflow`** changes the embedding model with no downtime and no deploy. It creates a new collection and vector index, copies every chunk re-embedded with the new model (page by page, continue-as-new every 25 pages), waits on a timer until the index can serve queries, flips the "active collection" pointer, and then catches up on chunks written while it ran. The knowledge service reads that pointer on every call, so every replica switches model at the cutover. The old collection is left as the rollback path.

**`ReconcileWorkflow`** is the safety net under the event-driven path. A job in the Dapr Scheduler starts it every ten minutes. It pages through tenants and starts one **detached** workflow per tenant, so a slow tenant cannot hold up the rest. Each sweep restarts ingestions and deletions that stopped moving and removes records of uploads that never happened.

## Tenancy and security, layer by layer

| Layer | Control |
|---|---|
| Identity | Keycloak issues OIDC tokens. The tenant is a user attribute only administrators can set, mapped into a signed claim. |
| Edge | Envoy Gateway verifies the token and applies a per-tenant request budget before a request reaches a service. The Keycloak admin console is not routed. |
| API | The gateway verifies the token again itself and takes tenant and user only from it. Unknown JSON fields are rejected, so a `tenant_id` in a body is an error, not an override. A resource in another tenant is indistinguishable from one that does not exist. |
| Data | Every store method takes a tenant and filters on it. The vector index has the tenant as a filter field, so isolation is part of the index scan. Session memory keys include the tenant. |
| Model | Tool arguments come from the model, so nothing that selects whose data is searched is an argument. The agent derives the tenant from the run record through a per-call context the model never sees. |
| Service to service | Dapr gives every app a short-lived mTLS identity. Service invocation access control allows only the agent to call knowledge search. `WorkflowAccessPolicy` allows only the gateway to start, signal and cancel research runs, only ingest to call the embedding activities, and nobody to touch ingestion workflows. |
| Sidecar | An API token ties each app to its own sidecar, and an app token lets the app refuse requests that did not come through it. |
| Network | A default-deny NetworkPolicy per service. In production, Cilium rules name the external hosts allowed. |
| Admission | The namespace enforces the restricted pod security level, sidecars included. Kyverno allows only this project's signed images. |
| Secrets | Sealed Secrets in git. Kafka credentials are never in git: Strimzi creates them and a policy mirrors them. The embedding key is injected by the sidecar and never enters the app process. |

## Scaling

Each service scales on the signal that actually reflects its load:

| Service | Signal | Why |
|---|---|---|
| gateway | request rate, open event streams, CPU | Streams hold a connection for minutes; request rate alone misses them. |
| ingest | Kafka consumer lag, CPU | Lag shows intake backlog; chunking and writes show up as CPU. |
| knowledge | activity completions per second, CPU | Embedding is I/O wait on the provider. CPU alone would under-scale it. |
| agent | research runs in flight, read from MongoDB | Model calls are I/O wait. The system of record is the honest measure. |

Workflow hosts never scale to zero, and scale in one replica a minute: each removal makes Dapr move that replica's workflow actors.

The embedding provider's rate limit is enforced by a **global activity concurrency limit** on `EmbedBatch`, applied by the Dapr Scheduler across all replicas. Scaling knowledge out cannot exceed it.

### What to size for real scale

- **MongoDB**: the workflow state store and the application data share a cluster here. At volume, give workflow state its own cluster; its write pattern (many small transactional appends) is different from vector search.
- **Kafka**: partitions on `documents.events` cap ingest consumer parallelism (12 in the production manifest).
- **Dapr Scheduler**: sized by workflows in flight. It holds every pending timer and reminder in etcd on its volume.
- **Vector index**: one index with a tenant filter works to a point. Very large tenants are candidates for their own collection, which the active-collection pointer design can be extended to.
- **Event streams**: one gateway replica holds thousands of idle connections comfortably; the autoscaler threshold is 2,000 per replica.

## Decisions, and what was rejected

**Go and Python, joined by Dapr.** Ingestion is Go: it has every Dapr 1.19 workflow feature (detached workflows are not in the Python SDK yet) and small images. The agent is Python because Dapr Agents is. The two never call each other directly; cross-app workflows and service invocation are the seams.

**No service mesh.** Dapr already gives workloads identity, mTLS and policy. Adding Istio or Linkerd would mean two sidecars per pod doing overlapping work.

**No Argo Workflows.** Dapr Workflow is the durable engine and GitHub Actions is the CI. A second workflow engine would have had nothing to do.

**Kafka between the API and ingestion, not a direct workflow call.** It decouples intake from processing, gives KEDA a backlog to scale on, and matches the reference architecture's first pattern. The gateway could start `IngestWorkflow` directly; the access policy deliberately forbids it so there is one path.

**Object bytes do not pass through Dapr.** The S3 binding buffers whole objects through the sidecar. Uploads are presigned and ingestion streams from the bucket with the S3 SDK.

**Progress over a change stream, not workflow status polling.** The reference sample polls a workflow query every 600 ms per browser. Here activities write progress to the run record and one change stream per gateway replica serves every connected browser. When the stream reconnects, the gateway re-reads the runs it is serving so no update is lost.

**Argo Rollouts for stateless services only.** The gateway, knowledge and web apps are released as canaries. Workflow hosts roll normally and rely on workflow versioning; canarying code that must replay history is the wrong tool.

**The Conversation API for the model, with a direct fallback.** It makes the model a component. It is alpha in Dapr 1.19, so the agent can also call Anthropic directly with one setting.

**A deterministic stand-in for the model and the embedder.** The whole system, including vector search and the agent's tool loop, runs in CI with no keys and gives the same result every time. The stand-ins are clearly labelled; they are not a substitute for evaluating real models.

## Known limits

- Logs are structured JSON on stdout; log shipping (for example Loki) is not included.
- Tempo runs as a single process on a volume. For sustained traffic, move it to object storage.
- Backing up the Dapr Scheduler is a documented manual command, not a scheduled job.
- There is no test that replays workflow histories recorded by older code. The in-process harness catches non-deterministic code, not incompatible changes between versions.
- Activities retry every error up to their limit. Only unprocessable documents short-circuit.
- An ingestion that is mid-flight at the instant of a model cutover fails and must be retried by the user. Chunks deleted while a backfill runs can survive in the new collection.
- Session memory keeps the last 20 turns per session indefinitely.
- The agent image is about 950 MB because of Dapr Agents' dependencies.
- The rate limiter's counter store is a single instance; losing it resets the limits.
- Workflow history signing and the workflow fast path (both preview in 1.19) are not enabled. The global concurrency limit used for the embedding provider disables the fast path for those apps by design.
