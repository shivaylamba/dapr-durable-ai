# From Temporal to Dapr Workflow

How each part of MongoDB's Temporal sample ([mdb-temporal-pra](https://github.com/mongodb-partners/mdb-temporal-pra)) maps to this repository, followed by the things that only showed up when the system was run.

## Mapping

| In the Temporal sample | Here, with Dapr |
|---|---|
| One worker process, one task queue for everything | Four apps. Each registers only its own workflows and activities. What Temporal does with task queues, Dapr does with app IDs. |
| `IngestWorkflow`, ID `ingest-{sha1(uri)}`, started with `TERMINATE_EXISTING` | Instance ID from document ID and ETag, scheduled with "enforce unique instance ID". A duplicate event is dropped; a new version is a new instance; a failed one is purged and rerun. |
| `asyncio.gather` over waves of 10, one embedding call per chunk | Fan-out of `EmbedBatch` activities, 64 chunks per provider call, in another app via `WithActivityAppID`. Child workflows above 512 chunks. |
| Activity `RetryPolicy`, heartbeats | Workflow retry policies, which wait on durable timers. No heartbeats in Dapr: long activities are kept short instead (one batch, one page). |
| `BackfillWorkflow` with `continue_as_new`; cutover is a manual script | `BackfillWorkflow` with continue-as-new; cutover is a step that first waits for the index, followed by a catch-up pass. |
| `progress` query, polled by the browser | Activities write progress to the run record; the gateway streams it. Custom status is set too, for operators. |
| OpenAI Agents SDK plugin; each model call is an activity | Dapr Agents `DurableAgent`; each model call and tool call is an activity inside a child workflow. |
| No conversation memory | Per-session memory through the Dapr state API, with ETags. |
| No human in the loop | `wait_for_external_event` raced against `create_timer` with `when_any`. |
| No reconciliation (designed, not built) | `ReconcileWorkflow` on a Dapr Scheduler job, fanning out detached per-tenant sweeps. |
| Namespace and task-queue isolation | `WorkflowAccessPolicy`, service invocation access control, mTLS identities. |
| Worker versioning | Named workflow versions and `IsPatched`. |
| Temporal Web UI | `dapr workflow` CLI, the workflow HTTP API (`tools/ops/workflow.sh`), traces in Tempo, the Grafana dashboard. |

Concept differences worth knowing:

- **Signals and queries.** A Temporal signal is a Dapr external event. There is no query: expose state through custom status or, better, your own store.
- **Where state lives.** Temporal has its own persistence service. Dapr Workflow stores history in the actor state store you configure (MongoDB here) and timers in the Scheduler's etcd. You operate both.
- **Selecting among futures.** Go has `ctx.Select` and sequential `Await`; there is no `WhenAll` helper. Python has `when_all` and `when_any`.
- **Activities know less.** A Go activity context has no workflow instance ID. Pass what an activity needs in its input.

## What only showed up when it ran

Each of these cost time and is fixed in the repository. They are the useful part of this document.

1. **Instance IDs accept only letters, digits and underscores.** `ingest.<doc>.<hash>` was rejected by the workflow API. Tenant IDs with dashes cannot go into instance IDs either; a hash of the tenant does.
2. **The MongoDB state store must see a replica set.** A `directConnection=true` URI works for the application and fails for workflows: "using transactions with MongoDB requires connecting to a replica set". Drivers then follow the member names the replica set advertises, so those names must resolve from every namespace that connects, including KEDA's.
3. **The Dapr operator does not create the `<app>-dapr` Service for Argo Rollouts.** It does for Deployments and StatefulSets. Convert an app to a Rollout and service invocation to it fails with "no such host" while its pods are healthy. Workflows and activities keep working, because they route through actor placement, which makes this easy to miss. The chart creates the Service for Rollout-managed apps.
4. **Global concurrency limits turn off the workflow fast path.** Capping `EmbedBatch` across the fleet is the right control for a rate-limited provider; it also means those apps do not get the 1.19 fast path. A deliberate trade.
5. **Confirming an upload twice left an indexed document stuck in "uploaded".** The second event was correctly dropped as a duplicate, but the status had already been reset. Found by the end-to-end test. The status change is now conditional on the object version.
6. **A realm import that declares client scopes loses Keycloak's built-in ones.** Tokens came back without `sub`. Protocol mappers now live on the client.
7. **Keycloak behind a port-mapped edge advertised endpoints without the port** when back-channel URLs were dynamic. Browsers failed at the code exchange. The hostname is now fixed and services are given the in-cluster key URL explicitly.
8. **Kyverno 1.20 rejects the legacy `ClusterPolicy` type outright.** Policies are written as `ValidatingPolicy`, `ImageValidatingPolicy` and `GeneratingPolicy`.
9. **A change stream is silent for as long as it was down.** Connected browsers would have missed updates made during a reconnect. The gateway now re-reads every run it is streaming whenever the stream opens.
10. **The development MongoDB could not restart.** Only its data directory was on a volume; its replica-set key file was not.
11. **A service with no sidecar was still handed the sidecar tokens**, and failed to start in a namespace without them. Found when Argo CD deployed it somewhere new.

## What Dapr 1.19 gave this design

- **Cross-app activities and child workflows**, so the service that owns the provider key is the only one that runs the provider call, while one workflow still coordinates the whole ingestion.
- **Cross-app workflow management**, so the gateway controls workflows it does not host, under an explicit allow-list.
- **Detached workflows**, for the per-tenant reconcile fan-out.
- **Global per-activity concurrency limits**, enforced by the Scheduler, as the fleet-wide rate limit for the embedding provider.
- **Workflow access policies**, giving workflows the same least-privilege treatment as service invocation.
- **The Jobs API**, replacing a CronJob for the reconcile trigger.
