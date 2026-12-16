# Durable AI workflows on Dapr Workflow and MongoDB

A multi-tenant document ingestion and research-agent platform, built to run in production on Kubernetes (target: Civo). It is a rebuild of MongoDB's reference architecture [Building Durable AI Workflows with Temporal and MongoDB Atlas](https://www.mongodb.com/docs/atlas/architecture/current/deployment-paradigms/reference-architectures/durable-ai-workflows/) with **Dapr Workflow in place of Temporal**, and with everything the reference sample leaves out: authentication, tenancy, access policy, autoscaling, observability, GitOps, CI, and tests that break things on purpose.

Users upload documents. A durable workflow chunks, embeds and indexes each one. Users then ask questions; a research agent plans, optionally waits for a human to approve the plan, searches the tenant's documents, and answers with citations. Every step survives the loss of any pod, including a wait that lasts hours.

## What is here

```mermaid
flowchart LR
  browser([Browser]) --> edge[Envoy Gateway<br/>TLS, token check,<br/>per-tenant rate limit]
  edge --> web[web<br/>React SPA]
  edge --> gw[gateway<br/>Go API]
  edge --> kc[Keycloak]
  browser -. presigned upload .-> s3[(Object store)]

  gw -- publish document event --> kafka[(Kafka)]
  gw -- start / approve / cancel<br/>cross-app workflow API --> agent
  kafka -- subscribe --> ingest

  subgraph dapr [Dapr: mTLS identity, access policies, workflow engine]
    ingest[ingest<br/>Go workflows]
    knowledge[knowledge<br/>Go, embeddings + search]
    agent[agent<br/>Python, Dapr Agents]
    ingest -- EmbedBatch activity<br/>cross-app --> knowledge
    agent -- service invocation<br/>/search --> knowledge
  end

  ingest --> mongo[(MongoDB<br/>documents, chunks,<br/>vector index,<br/>workflow state)]
  knowledge --> mongo
  agent --> mongo
  gw -- change stream --> mongo
  knowledge --> voyage[[Voyage AI]]
  agent --> claude[[Claude]]
  ingest --> s3
```

| Service | Language | Role |
|---|---|---|
| `gateway` | Go | Public API. Verifies tokens, issues presigned upload URLs, publishes document events, starts and controls research workflows in the agent app, streams run progress (SSE) from one MongoDB change stream per replica. |
| `ingest` | Go | Hosts `IngestWorkflow`, `DeleteDocumentWorkflow`, `BackfillWorkflow`, `ReconcileWorkflow`. Subscribes to document events. |
| `knowledge` | Go | The only service that reaches the embedding provider. Hosts the `EmbedBatch` activity that ingestion calls across apps, and the tenant-filtered vector search. |
| `agent` | Python | `ResearchWorkflow` and a Dapr Agents `DurableAgent`. |
| `web` | React | Sign-in, uploads, live research runs, plan approval. |

Platform: Dapr 1.19, Kafka (Strimzi), Keycloak on CloudNativePG, Envoy Gateway, KEDA, Argo Rollouts, Argo CD, Prometheus/Grafana/Tempo, Kyverno, Sealed Secrets, cert-manager. Infrastructure: Terraform for Civo. Delivery: GitHub Actions and Argo CD.

## What has been proven, and how

All of this ran on a three-node local cluster (k3d). Commands and numbers are in [docs/results.md](docs/results.md).

| Claim | Evidence |
|---|---|
| The whole product works through the public edge | 6 end-to-end tests through Envoy with real Keycloak tokens; a Playwright browser test against the deployed UI |
| Tenants are isolated | End-to-end tests: another tenant gets 404 on documents, runs and event streams, and gets no answer from another tenant's documents |
| A user cannot move themselves to another tenant | Test updates the profile through Keycloak's account API; the next token still names the original tenant |
| Access policies deny what they should | 14 negative checks against live sidecars: service invocation, cross-app workflow operations, sidecar tokens, network policy, admission policy, each with a positive control |
| Work survives failures, exactly once | 4 failure drills: all workflow hosts killed mid-ingestion (13,680 chunks, none missing or duplicated), all activity hosts killed, a Scheduler replica killed during an approval wait, all agent hosts killed while a durable timer was pending |
| A model can be changed without downtime or a deploy | `BackfillWorkflow` re-embedded 1,046 chunks into a new collection and cut over; the suite passed afterwards |
| Lost events are repaired | A document made to look stuck was re-ingested by the scheduled reconcile sweep in under a minute |
| It scales on the right signals | Under a mixed load test KEDA scaled the agent from 2 to 5 replicas on runs in flight and the gateway from 2 to 3 on request rate; 13,818 requests, none failed |
| GitOps works with this chart | Argo CD synced a service from a git commit to Healthy and restored a resource deleted by hand |

**Not proven here**, stated plainly:

- **Scale beyond one small machine.** The load test ran on 4 shared CPUs. It shows the scaling behaviour, not a capacity number. [docs/architecture.md](docs/architecture.md#what-to-size-for-real-scale) says what to size.
- **Real model providers.** Everything above used the keyless local embedder and local model stand-in, which exist so the full system runs in CI. The Voyage and Claude paths are written and configured (`deploy/dapr/providers`) but were not exercised.
- **Civo.** The Terraform is formatted and reviewed against the provider's documentation, but `terraform validate`, `plan` and `apply` were not run. No GitHub Actions workflow has run. `make up` (fresh cluster bring-up) was dry-run only.
- **Image signature verification.** The Kyverno policy is accepted by the API server; verifying a real signature needs the release workflow to have run.

## Run it locally

Needs Docker, k3d, kubectl, helm, Go 1.26, Node 22 and about 12 GB of memory.

```bash
make up        # cluster, platform, build and deploy; about 15 minutes the first time
make e2e       # end-to-end tests through http://localhost:8080
make policy    # negative access-control tests
make chaos     # failure drills
make load      # k6 load test
```

Then open http://localhost:8080 and sign in as `alice` / `alice-dev-password` (tenant acme, may approve plans) or `bob` / `bob-dev-password` (tenant globex).

`make help` lists every target. The dev environment needs no API keys.

## Deploy to Civo

[docs/runbook.md](docs/runbook.md) has the full procedure. In short: `terraform apply` in `infra/terraform/civo` creates the cluster, object stores and DNS and installs Argo CD with one root Application; Argo CD installs everything else from `deploy/platform/argocd/prod`. Releases are pull requests that bump image tags.

## Where to read next

- [docs/architecture.md](docs/architecture.md): how it works and why each decision was made
- [docs/temporal-to-dapr.md](docs/temporal-to-dapr.md): the mapping from the Temporal sample, and what bit along the way
- [docs/runbook.md](docs/runbook.md): deploying, operating, changing the embedding model, responding to alerts
- [docs/results.md](docs/results.md): test evidence
- [docs/demo-script.md](docs/demo-script.md): a 15-minute walkthrough

## Repository layout

```
services/{gateway,ingest,knowledge}/   Go services
services/agent/                        Python agent service
web/                                   React UI
pkg/                                   shared Go packages (store, auth, embed, chunker, workflow test harness)
build/                                 Dockerfiles
deploy/charts/app/                     one Helm chart; every service is a release of it
deploy/apps/                           per-service values
deploy/envs/{dev,prod}/                per-environment values and Dapr resource overlays
deploy/dapr/                           Dapr components, configurations, access policies, resiliency
deploy/{kafka,auth,edge}/              platform pieces, each with a production base and a dev overlay
deploy/platform/                       operator values, observability, policies, Argo CD applications
infra/terraform/civo/                  cluster, storage, DNS, Argo CD bootstrap
test/{e2e,policy,chaos,load}/          tests that run against a deployed system
tools/ops/                             operator scripts
```
