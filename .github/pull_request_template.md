## What and why

<!-- What changes, and what problem it solves. Link the issue if there is one. -->

## How it was verified

<!-- Commands you ran and what you saw: make test, make lint, make up && make e2e && make policy, a rendered diff. -->

## Checklist

- [ ] `make test` and `make lint` pass
- [ ] Behaviour that crosses services was checked on a local cluster (`make up`, `make e2e`, `make policy`)
- [ ] Workflow or activity changes are safe for instances that are already running (replay compatibility, idempotent activities)
- [ ] Changes under `deploy/` or `infra/` say how they roll out and how to roll back
- [ ] No secrets, tokens or real customer data in code, values files, logs or test fixtures
