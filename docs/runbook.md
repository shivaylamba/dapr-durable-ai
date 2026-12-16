# Runbook

## First deployment to Civo

1. **Fork and name things.** Replace the placeholders across `deploy/` with your repository and registry owner (the command is at the top of `deploy/platform/argocd/prod/kustomization.yaml`), and the hostnames `app.example.com` / `auth.example.com` in `deploy/edge/base/gateway.yaml`, `deploy/edge/base/routes.yaml`, `deploy/auth/base/keycloak.yaml`, `deploy/auth/base/realm.yaml`, `deploy/apps/web.yaml` and `deploy/envs/prod/values-gateway.yaml`.
2. **Create a MongoDB Atlas cluster** (M10 or larger: vector search and change streams are required) and a database user. Allow the cluster's egress address.
3. **Provision infrastructure.** Follow `infra/terraform/civo/README.md`. `terraform apply` creates the network, firewall, cluster with two node pools, two object stores, DNS records, and installs Argo CD with one root Application.
4. **Put the load balancer values in git.** Copy `terraform output edge_service_annotations` into `deploy/edge/prod/envoy-proxy.yaml`.
5. **Seal the secrets.** `deploy/envs/prod/secrets.example.yaml` lists every Secret and key. Create each with real values, seal it with `kubeseal`, commit the SealedSecret files and add them to `deploy/envs/prod/kustomization.yaml`. The backups bucket credentials go in a Secret named `backups-objectstore` in the `auth` namespace.
6. **Allow browser uploads to the bucket.** Set a CORS rule on the documents bucket that allows `PUT` from `https://app.<domain>` (with the AWS CLI or `s3cmd` against the Civo endpoint). Presigned uploads go from the browser straight to the bucket.
7. **Push.** Argo CD syncs in waves: operators, then Kafka, identity, edge and Dapr resources, then services. Watch with `kubectl get applications -n argocd`.
8. **Create users.** Sign in to the Keycloak admin console through a port-forward (`kubectl -n auth port-forward svc/keycloak-service 8080`; it is not routed publicly). Create users with a `tenant` attribute and the `user` role, plus `approver` where wanted.
9. **Release.** The first run of the release workflow builds, scans, signs and pushes images and opens a pull request that sets the tags in `deploy/envs/prod/images.yaml`. Merging it deploys.

None of steps 3 to 9 has been executed from this repository yet. Expect to adjust details on the first run, starting with the items listed in the Terraform README.

## Releasing

A release is a merged pull request that changes `deploy/envs/prod/images.yaml`. The gateway, knowledge and web apps roll out as canaries (10%, then 50%, pausing two minutes at each); `kubectl argo rollouts abort <name> -n durable-ai` stops one. Workflow hosts (ingest, agent) do a rolling update and keep running for 40 seconds after being told to stop.

**Before changing workflow code**, decide which kind of change it is:

- Adding an activity call, changing the order of steps, or changing a timer inside an existing workflow changes what replay produces. Guard it with `ctx.IsPatched("name")` (Go) / `ctx.is_patched("name")` (Python), or register a new named version and keep the old one registered until its runs have drained.
- Changing an activity's implementation is always safe.
- Renaming a workflow or activity is never safe for runs in flight. The names are constants in `pkg/model/model.go`.

## Operating workflows

`tools/ops/workflow.sh` talks to the workflow API of one app through a port-forward to its sidecar:

```bash
tools/ops/workflow.sh status ingest ingest_<doc id>_<hash>
tools/ops/workflow.sh wait   ingest backfill_knowledge_v2 3600
tools/ops/workflow.sh terminate ingest <instance>
```

Finished instances are purged automatically (completed after 3 days, failed after 14). Business results live in MongoDB, not in workflow history.

### Change the embedding model

```bash
tools/ops/workflow.sh start ingest BackfillWorkflow backfill_knowledge_v3 \
  '{"target":"knowledge_v3","model":"voyage-4","dim":1024}'
tools/ops/workflow.sh wait ingest backfill_knowledge_v3 86400
```

The workflow copies every chunk into the target collection re-embedded with the new model, waits for the new vector index, then switches the active collection. Searches and new ingestion follow immediately; no deploy is needed. Custom status shows progress. If it fails before the cutover, the active collection is untouched: fix the cause and start it again under a new instance ID and target.

To roll back after a cutover, point the `config` collection's `active` document back at the previous collection. Drop the old collection only when you are sure.

## Alerts

| Alert | First look |
|---|---|
| `WorkflowFailures` | The document's `error` field, then the ingest and knowledge logs for the activity that ran out of retries. |
| `WorkflowPayloadNearLimit` | Something is passing data instead of references. Find the workflow in the dashboard's payload panel. Past 95% of the body limit Dapr stalls the workflow without an error. |
| `WorkflowSchedulingSlow` | Replica count against the autoscaler ceiling, the Scheduler pods, state store latency. |
| `WorkflowAccessDenied` | A deploy added a cross-app call without a policy rule, or an app is misbehaving. The labels name caller, target and operation. |
| `DocumentEventsDropped` | Inspect `documents.events.dlq`. The reconcile sweep still picks up any document left in `uploaded`. |
| `DocumentEventsRetrying` | The ingest app cannot schedule workflows: its sidecar, the Scheduler, or the state store. |
| `GatewayErrorRate` | 503 means the broker or workflow engine refused work; 500 is the database or a bug. |
| `GatewaySlow` | MongoDB latency. The API only records intent and starts workflows. |
| `EmbeddingProviderCircuitOpen` | The provider is failing. Ingestion retries on its own for up to 30 minutes per batch; searches fail fast until it recovers. |

## Failure modes

| What fails | What happens |
|---|---|
| A service pod | In-flight activities are retried elsewhere; workflows resume from their last recorded step. Verified by the failure drills. |
| One Dapr Scheduler replica | Nothing visible with three replicas. Verified. |
| All Scheduler replicas, volumes intact | Timers and retries pause, then fire late when it returns. |
| Scheduler volumes lost | **Pending timers and reminders are gone.** Workflows waiting on them do not wake. Restore from a backup, or terminate and restart the affected instances; the reconcile sweep restarts stuck ingestions. |
| Kafka | Confirming an upload returns 503; the document stays `uploaded`; the reconcile sweep re-requests ingestion once Kafka is back even if the client never retries. |
| MongoDB primary failover | Writes use majority concern, so acknowledged workflow steps are not lost. Calls in the failover window fail and are retried. |
| Embedding provider | The circuit breaker opens; `EmbedBatch` retries with backoff for up to 30 minutes; then the document is marked failed. |
| Keycloak | Existing tokens work until they expire (5 minutes); sign-in and refresh fail. Signing keys are cached by the gateway and the edge. |

## Backups

- **Keycloak database**: continuous WAL archiving and a nightly base backup to the backups bucket (`deploy/auth/prod`). Restore by bootstrapping a new CloudNativePG cluster from the object store.
- **MongoDB**: Atlas backups. Workflow state is in the `dapr_workflow` database.
- **Dapr Scheduler**: `dapr scheduler export -k -o scheduler.bin` takes a snapshot; `dapr scheduler import` restores it. This is not scheduled by this repository. Run it before control plane upgrades and on a schedule of your choosing.
- **Kafka**: not backed up. It holds events for seven days; the system of record is MongoDB.

## Local development

`make up` builds everything on a k3d cluster with in-cluster MongoDB, object store, Kafka and Keycloak, and no API keys. To try real providers locally, create the `anthropic` and `voyage` Secrets, apply `deploy/dapr/providers`, and set `LLM_PROVIDER=dapr` (agent) and `EMBED_PROVIDER=voyage` (knowledge). Changing the embedding provider on an existing database means running a backfill, since the stored vectors come from the old one.
