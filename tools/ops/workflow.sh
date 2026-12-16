#!/usr/bin/env bash
# Operator access to the Dapr workflow API of one app, through a port-forward
# to that app's sidecar. This is how an operator starts a backfill or inspects
# an instance; no service exposes these operations.
#
#   tools/ops/workflow.sh start  <app> <workflow> <instance-id> '<json input>'
#   tools/ops/workflow.sh status <app> <instance-id>
#   tools/ops/workflow.sh wait   <app> <instance-id> [timeout seconds]
#   tools/ops/workflow.sh terminate <app> <instance-id>
set -euo pipefail
NS=${NAMESPACE:-durable-ai}
cmd=${1:?usage: workflow.sh start|status|wait|terminate ...}; app=${2:?app id}
port=$((20000 + RANDOM % 10000))
pod=$(kubectl -n "$NS" get pod -l "app.kubernetes.io/name=$app" --field-selector=status.phase=Running -o jsonpath='{.items[0].metadata.name}')
kubectl -n "$NS" port-forward "pod/$pod" "$port:3500" >/dev/null 2>&1 &
pf=$!; trap 'kill $pf 2>/dev/null' EXIT
token=$(kubectl -n "$NS" get secret dapr-api-token -o jsonpath='{.data.token}' 2>/dev/null | base64 -d || true)
for _ in $(seq 1 20); do curl -sf -m 2 "http://127.0.0.1:$port/v1.0/healthz" >/dev/null 2>&1 && break; sleep 0.5; done
api() { curl -sS -m 30 -H "dapr-api-token: $token" -H 'Content-Type: application/json' "$@"; }
base="http://127.0.0.1:$port/v1.0/workflows/dapr"
summary() { python3 -c '
import sys, json
d = json.load(sys.stdin); p = d.get("properties", {})
print("status:", d.get("runtimeStatus"), "| custom:", p.get("dapr.workflow.custom_status", ""))
for k in ("dapr.workflow.output", "dapr.workflow.failure.error_message"):
    if p.get(k): print(k.split(".")[-1] + ":", p[k])'; }

case "$cmd" in
  start)     api -X POST "$base/${3:?workflow}/start?instanceID=${4:?instance id}" -d "${5:-null}"; echo ;;
  status)    api "$base/${3:?instance id}" | summary ;;
  terminate) api -X POST "$base/${3:?instance id}/terminate"; echo terminated ;;
  wait)
    deadline=$((SECONDS + ${4:-600}))
    while :; do
      out=$(api "$base/${3:?instance id}")
      case "$(printf '%s' "$out" | python3 -c 'import sys,json; print(json.load(sys.stdin).get("runtimeStatus",""))')" in
        COMPLETED) printf '%s' "$out" | summary; exit 0 ;;
        FAILED|TERMINATED) printf '%s' "$out" | summary; exit 1 ;;
      esac
      [ $SECONDS -ge $deadline ] && { echo "timed out"; printf '%s' "$out" | summary; exit 2; }
      sleep 2
    done ;;
  *) echo "unknown command $cmd" >&2; exit 64 ;;
esac
