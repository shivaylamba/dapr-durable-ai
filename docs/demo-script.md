# Demo script (about 15 minutes)

For an audience that knows Dapr. The point is not that a workflow runs; it is what holds when things go wrong, and what Dapr did so the application code did not have to.

**Before**: `make up`, then open http://localhost:8080 in one window and a terminal beside it.

## 1. The product (2 min)

Sign in as `alice`. Upload a markdown file. Ask a question about it with "Require plan approval" ticked. Point at the timeline: queued, planning, waiting. Approve. The answer arrives with a numbered citation.

> Two languages, four services, one workflow engine. The browser saw every step over one HTTP stream.

## 2. Follow one request through Dapr (3 min)

Open `services/ingest/internal/app/workflows.go`. Show `embedRange`: the workflow lives in the Go ingest app, the activity it calls lives in the knowledge app.

```go
workflow.WithActivityAppID(model.AppKnowledge)
```

> Only the knowledge app holds the embedding key. The workflow still coordinates the whole ingestion. Then show `deploy/dapr/base/configurations.yaml`: a global concurrency limit on that one activity is the fleet-wide rate limit for the provider.

Open `services/agent/src/agent/workflow.py`: the approval gate is an external event raced against a durable timer, and the agent is a child workflow.

## 3. Break it (4 min)

```bash
make chaos
```

While it runs, narrate the first drill: a 12 MB document, both workflow hosts killed with most chunks embedded. The result line is the point:

> 13,680 chunks stored, none missing, none duplicated.

Then the timer drill: every agent pod killed while a workflow sleeps; the timer still fires.

> Nothing in the application code handles these cases. What the code does is keep activities idempotent and IDs deterministic; show `pkg/ids/ids.go`.

## 4. Who may do what (3 min)

```bash
make policy
```

Show `deploy/dapr/base/access.yaml`. The gateway may start, signal and cancel research runs and nothing else; nobody may start ingestion workflows except the ingest app itself.

Then the tenant boundary in the agent: `services/agent/src/agent/tools.py`. The model chooses the tool's arguments, so the tenant is not an argument.

## 5. Operations without a deploy (2 min)

```bash
tools/ops/workflow.sh start ingest BackfillWorkflow backfill_demo '{"target":"knowledge_demo","model":"local-hash-v2","dim":512}'
tools/ops/workflow.sh wait ingest backfill_demo
```

> A new embedding model: copy, wait for the index, cut over, catch up. Search keeps working throughout. This is a long-running workflow with continue-as-new, not a script someone has to babysit.

## 6. What bit (1 min)

Open `docs/temporal-to-dapr.md` at "What only showed up when it ran". Pick two: the Dapr operator not creating the invocation Service for Argo Rollouts, and the MongoDB state store needing a replica-set connection.

## If asked

- **Why not Temporal?** Same durability model. Dapr adds the rest of what this system needed from one runtime: identity and mTLS, pub/sub, service invocation with access control, secrets, jobs. And it is a sidecar, not a separate cluster to run.
- **What is not proven?** `docs/results.md`, last section.
- **What would you do next?** Run it on Civo with real providers, add a replay test against recorded histories, schedule Scheduler backups, turn on workflow history signing.
