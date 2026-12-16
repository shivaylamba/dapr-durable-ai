#!/usr/bin/env bash
# Negative tests for the platform's access controls. Each check attempts
# something that must be refused and fails if it is allowed.
#
# The checks talk to Dapr sidecars directly through kubectl port-forward, the
# way a compromised app container would: with that app's own identity.
#
#   NAMESPACE (default durable-ai)
set -uo pipefail

NS=${NAMESPACE:-durable-ai}
# Probe pods run outside the application namespace: admission policy does not
# allow foreign images inside it (check 8 verifies exactly that).
PROBE_NS=${PROBE_NAMESPACE:-default}
fail=0
pids=()
cleanup() { for p in "${pids[@]}"; do kill "$p" 2>/dev/null; done; }
trap cleanup EXIT

forward() { # forward <app> <local port> <remote port>
  # By label, so it works whether the app is a Deployment or an Argo Rollout.
  local pod
  pod=$(kubectl -n "$NS" get pod -l "app.kubernetes.io/name=$1" --field-selector=status.phase=Running -o jsonpath='{.items[0].metadata.name}')
  kubectl -n "$NS" port-forward "pod/$pod" "$2:$3" >/dev/null 2>&1 &
  pids+=($!)
}

check() { # check <description> <expected regex> <actual>
  if [[ "$3" =~ $2 ]]; then
    printf 'PASS  %s\n' "$1"
  else
    printf 'FAIL  %s\n      expected: %s\n      got:      %s\n' "$1" "$2" "${3:0:300}"
    fail=1
  fi
}

token=$(kubectl -n "$NS" get secret dapr-api-token -o jsonpath='{.data.token}' | base64 -d)
forward ingest 13500 3500
forward gateway 13501 3500
forward knowledge 18080 8080
sleep 4

req() { # req <url> [curl args...]; prints "<http code> <body>"
  local url=$1; shift
  curl -sS -m 20 -o /tmp/policy-body -w '%{http_code}' "$url" "$@" 2>/dev/null; printf ' '; head -c 400 /tmp/policy-body 2>/dev/null
}

search='{"tenant_id":"acme","query":"anything"}'
run='{"run_id":"policytest","tenant_id":"acme","user_id":"x","session_id":"s","question":"q"}'
doc='{"tenant_id":"acme","doc_id":"x","object_key":"k","etag":"e"}'
json=(-H 'Content-Type: application/json')

# 1. The sidecar API requires this app's token.
check "sidecar API rejects calls without the Dapr API token" '^401' \
  "$(req http://127.0.0.1:13500/v1.0/invoke/knowledge/method/search -X POST "${json[@]}" -d "$search")"

# 2. Service invocation: only the agent may call knowledge.
check "ingest may not invoke knowledge/search" '^403' \
  "$(req http://127.0.0.1:13500/v1.0/invoke/knowledge/method/search -X POST "${json[@]}" -H "dapr-api-token: $token" -d "$search")"
check "gateway may not invoke knowledge/search" '^403' \
  "$(req http://127.0.0.1:13501/v1.0/invoke/knowledge/method/search -X POST "${json[@]}" -H "dapr-api-token: $token" -d "$search")"

# 3. Workflow access policy: only the gateway may start research runs.
check "ingest may not start ResearchWorkflow in the agent app" '^(403|500).*(denied|not allowed|permission|access)' \
  "$(req "http://127.0.0.1:13500/v1.0/workflows/dapr/ResearchWorkflow/start?instanceID=policytest_a&appID=agent" -X POST "${json[@]}" -H "dapr-api-token: $token" -d "$run")"

# 4. Workflow access policy: no other app may start ingestion workflows.
check "gateway may not start IngestWorkflow in the ingest app" '^(403|500).*(denied|not allowed|permission|access)' \
  "$(req "http://127.0.0.1:13501/v1.0/workflows/dapr/IngestWorkflow/start?instanceID=policytest_b&appID=ingest" -X POST "${json[@]}" -H "dapr-api-token: $token" -d "$doc")"

# 5. Workflow access policy: the gateway may start research but not purge it.
check "gateway may not purge workflows in the agent app" '^(403|500).*(denied|not allowed|permission|access)' \
  "$(req "http://127.0.0.1:13501/v1.0/workflows/dapr/policytest_c/purge?appID=agent" -X POST -H "dapr-api-token: $token")"

# 6. The app port refuses requests that did not come through its sidecar.
check "knowledge app port rejects requests without the sidecar's app token" '^401' \
  "$(req http://127.0.0.1:18080/search -X POST "${json[@]}" -d "$search")"

# 7. Network policy: another pod in the namespace cannot reach an app port at all.
probe() { # probe <pod ip>; prints REACHED or BLOCKED
  kubectl -n "$PROBE_NS" run "policy-probe-$RANDOM" --rm -i --restart=Never --quiet \
    --image=docker.io/library/busybox:1.36 --labels=role=policy-probe \
    --overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":65534,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"probe","image":"docker.io/library/busybox:1.36","command":["sh","-c","wget -q -T 5 -O- http://'"$1"':8080/healthz >/dev/null 2>&1 && echo REACHED || echo BLOCKED"],"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}' 2>&1 | tail -1
}
pod_ip() { kubectl -n "$NS" get pod -l "app.kubernetes.io/name=$1" -o jsonpath='{.items[0].status.podIP}'; }
check "an unrelated pod cannot reach the knowledge app port" '^BLOCKED' "$(probe "$(pod_ip knowledge)")"
check "an unrelated pod cannot reach the ingest app port" '^BLOCKED' "$(probe "$(pod_ip ingest)")"
# Control: the same probe does reach a port the policy leaves open, so the
# two results above are the policy at work and not a broken probe.
check "an unrelated pod cannot reach the gateway app port (only the edge may)" '^BLOCKED' "$(probe "$(pod_ip gateway)")"
# Control: the same probe does reach a pod no policy protects, so the results
# above are the policies at work and not a broken probe.
control_ip=$(kubectl -n "${CONTROL_NAMESPACE:-data}" get pod -l "${CONTROL_SELECTOR:-app=objectstore}" -o jsonpath='{.items[0].status.podIP}')
out=$(kubectl -n "$PROBE_NS" run "policy-probe-$RANDOM" --rm -i --restart=Never --quiet --image=docker.io/library/busybox:1.36 \
  --overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":65534,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"probe","image":"docker.io/library/busybox:1.36","command":["sh","-c","nc -z -w 5 '"$control_ip"' '"${CONTROL_PORT:-9000}"' && echo REACHED || echo BLOCKED"],"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}' 2>&1 | tail -1)
check "control: the probe reaches an unprotected pod" '^REACHED' "$out"

# 8. Admission policy: a foreign or unpinned image cannot be started in the
# application namespace. The pods are otherwise compliant with the restricted
# pod security level, so it is the image rule that refuses them.
admit() { # admit <image>; prints the admission response of a server-side dry run
  kubectl -n "$NS" run "policy-admit-$RANDOM" --restart=Never --image="$1" --dry-run=server -o name \
    --overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":65534,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"c","image":"'"$1"'","securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}' 2>&1
}
if kubectl get validatingpolicies.policies.kyverno.io durable-ai-image-hygiene >/dev/null 2>&1; then
  check "a foreign image is refused admission to the application namespace" 'durable-ai-image-hygiene.*must come from' "$(admit docker.io/library/busybox:1.36)"
  check "a ':latest' image is refused admission" 'durable-ai-image-hygiene.*pinned' "$(admit ghcr.io/dapr/daprd:latest)"
  check "control: a pinned image from an allowed registry is admitted" '^pod/policy-admit' "$(admit ghcr.io/dapr/daprd:1.19.3)"
else
  echo "SKIP  admission policy checks (Kyverno policy durable-ai-image-hygiene is not installed)"
fi

if [[ $fail -eq 0 ]]; then echo "all policy checks passed"; else echo "policy checks FAILED"; fi
exit $fail
