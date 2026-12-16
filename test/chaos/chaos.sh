#!/usr/bin/env bash
# Failure drills. Each one breaks something while work is in flight and then
# checks that the work still finishes, exactly once.
#
#   BASE_URL   public URL of the platform (default http://localhost:8080)
#   NAMESPACE  application namespace (default durable-ai)
#   DRILLS     space-separated subset to run (default: all)
#
# Needs the dev users (deploy/auth/dev) and kubectl access. Run against a
# development cluster only: the drills delete pods.
set -uo pipefail

BASE=${BASE_URL:-http://localhost:8080}
NS=${NAMESPACE:-durable-ai}
DRILLS=${DRILLS:-"ingest-hosts knowledge-hosts scheduler timer"}
fail=0

say()  { printf '\n== %s\n' "$*"; }
pass() { printf 'PASS  %s\n' "$*"; }
flunk() { printf 'FAIL  %s\n' "$*"; fail=1; }

token() {
  curl -sS -m 20 -X POST "$BASE/realms/durable-ai/protocol/openid-connect/token" \
    -d grant_type=password -d client_id=durable-ai-web -d username=alice -d password=alice-dev-password -d scope=openid |
    python3 -c "import sys,json; print(json.load(sys.stdin)['access_token'])"
}
api() { curl -sS -m 30 -H "Authorization: Bearer $(token)" -H 'Content-Type: application/json' "$@"; }
field() { python3 -c "import sys,json; d=json.load(sys.stdin); print(d$1)"; }
mongo() {
  kubectl -n data exec mongodb-0 -- mongosh --quiet -u durable -p dev-only-password --authenticationDatabase admin --eval "$1" 2>/dev/null | tail -1
}
kill_pods() { kubectl -n "$1" delete pod -l "$2" --wait=false --grace-period=0 --force >/dev/null 2>&1; }

# big_document <megabytes>: prints the path of a generated markdown file.
big_document() {
  python3 - "$1" <<'EOF'
import random, sys, tempfile
random.seed(11)
words = "workflow activity durable timer reminder scheduler placement actor state history retry saga event tenant vector embedding chunk index replica quorum sidecar gateway partition consumer lag rollout canary trace metric latency checkpoint resume failure recovery".split()
target = int(float(sys.argv[1]) * 1024 * 1024)
f = tempfile.NamedTemporaryFile("w", suffix=".md", delete=False)
size = sec = 0
while size < target:
    block = f"\n## Section {sec}\n\n" + "\n\n".join(" ".join(random.choice(words) for _ in range(120)) + "." for _ in range(4))
    f.write(block); size += len(block); sec += 1
print(f.name)
EOF
}

# upload <file>: registers, uploads and confirms; prints the document ID.
upload() {
  local file=$1 size created id url
  size=$(stat -c %s "$file")
  created=$(api -X POST "$BASE/v1/documents" -d "{\"filename\":\"chaos-$RANDOM.md\",\"content_type\":\"text/markdown\",\"size\":$size}")
  id=$(printf '%s' "$created" | field "['document']['id']")
  url=$(printf '%s' "$created" | field "['upload']['url']")
  curl -sS -m 120 -o /dev/null -X PUT "$url" -H 'Content-Type: text/markdown' --data-binary "@$file"
  api -o /dev/null -X POST "$BASE/v1/documents/$id/complete"
  printf '%s' "$id"
}

wait_doc() { # wait_doc <id> <status> <timeout seconds>
  local deadline=$((SECONDS + $3)) status=""
  while [ $SECONDS -lt $deadline ]; do
    status=$(api "$BASE/v1/documents/$1" | field "['status']" 2>/dev/null)
    [ "$status" = "$2" ] && return 0
    [ "$status" = "failed" ] && return 1
    sleep 1
  done
  echo "  last status: $status"; return 1
}

# check_chunks <doc id>: the document's chunk count must equal the number of
# stored chunks, and ordinals must be exactly 0..n-1 (nothing lost, nothing twice).
check_chunks() {
  local want got
  want=$(api "$BASE/v1/documents/$1" | field "['chunk_count']")
  got=$(mongo "const d=db.getSiblingDB('durable_ai'); const c=d.getCollection(d.config.findOne({_id:'active'}).collection); const n=c.countDocuments({doc_id:'$1'}); const m=c.aggregate([{\$match:{doc_id:'$1'}},{\$group:{_id:null,max:{\$max:'\$ordinal'},distinct:{\$addToSet:'\$ordinal'}}}]).toArray()[0]; print(n+' '+(m.max+1)+' '+m.distinct.length)")
  if [ "$got" = "$want $want $want" ]; then
    pass "$2: $want chunks stored, ordinals 0..$((want - 1)), none missing or duplicated"
  else
    flunk "$2: document says $want chunks; store has (count, max ordinal + 1, distinct ordinals) = ($got)"
  fi
}

drill_hosts() { # drill_hosts <app whose pods to kill> <description>
  say "Kill every $1 pod while a large document is being ingested"
  local file id
  file=$(big_document 12)
  id=$(upload "$file"); rm -f "$file"
  echo "  document $id uploaded ($(api "$BASE/v1/documents/$id" | field "['size']") bytes)"
  # Wait until the workflow is past staging and into embedding, then kill.
  for _ in $(seq 1 60); do
    [ "$(mongo "print(db.getSiblingDB('durable_ai').chunks_staging.countDocuments({doc_id:'$id', embedding:{\$exists:true}}))")" -gt 0 ] 2>/dev/null && break
    sleep 0.5
  done
  local staged embedded
  staged=$(mongo "print(db.getSiblingDB('durable_ai').chunks_staging.countDocuments({doc_id:'$id'}))")
  embedded=$(mongo "print(db.getSiblingDB('durable_ai').chunks_staging.countDocuments({doc_id:'$id', embedding:{\$exists:true}}))")
  echo "  killing $1 pods with $embedded of $staged chunks embedded"
  kill_pods "$NS" "app.kubernetes.io/name=$1"
  if wait_doc "$id" indexed 600; then
    check_chunks "$id" "$2"
  else
    flunk "$2: document did not reach 'indexed' after the pods were killed"
  fi
}

drill_scheduler() {
  say "Kill a Dapr Scheduler replica while a run waits for approval"
  local run
  run=$(api -X POST "$BASE/v1/research" -d '{"question":"What does the scheduler keep in etcd?","require_approval":true}' | field "['id']")
  for _ in $(seq 1 30); do [ "$(api "$BASE/v1/research/$run" | field "['status']")" = awaiting_approval ] && break; sleep 1; done
  kubectl -n dapr-system delete pod dapr-scheduler-server-0 --wait=false >/dev/null
  echo "  run $run is awaiting approval; scheduler-0 deleted; approving now"
  sleep 3
  api -o /dev/null -X POST "$BASE/v1/research/$run/approval" -d '{"approved":true}'
  local status=""
  for _ in $(seq 1 90); do
    status=$(api "$BASE/v1/research/$run" | field "['status']")
    [ "$status" = completed ] && break
    sleep 1
  done
  if [ "$status" = completed ]; then pass "the run completed after approval with one of three Scheduler replicas down"
  else flunk "the run ended as '$status'"; fi
  kubectl -n dapr-system rollout status statefulset/dapr-scheduler-server --timeout=180s >/dev/null 2>&1
}

drill_timer() {
  say "Kill every agent pod while a workflow waits on a durable timer"
  # Started through the gateway's own sidecar, which the access policy allows
  # to schedule ResearchWorkflow, with a 40 second approval deadline. No run
  # record exists for this ID, so the workflow's status is read from Dapr.
  local id="chaos_timer_$RANDOM$RANDOM" port=$((21000 + RANDOM % 5000)) pod tok pf
  pod=$(kubectl -n "$NS" get pod -l app.kubernetes.io/name=gateway --field-selector=status.phase=Running -o jsonpath='{.items[0].metadata.name}')
  tok=$(kubectl -n "$NS" get secret dapr-api-token -o jsonpath='{.data.token}' | base64 -d)
  kubectl -n "$NS" port-forward "pod/$pod" "$port:3500" >/dev/null 2>&1 & pf=$!
  sleep 3
  local dapr=(curl -sS -m 20 -H "dapr-api-token: $tok" -H 'Content-Type: application/json')
  "${dapr[@]}" -o /dev/null -X POST "http://127.0.0.1:$port/v1.0/workflows/dapr/ResearchWorkflow/start?instanceID=$id&appID=agent" \
    -d "{\"run_id\":\"$id\",\"tenant_id\":\"acme\",\"user_id\":\"chaos\",\"session_id\":\"chaos\",\"question\":\"timer drill\",\"require_approval\":true,\"approval_timeout_seconds\":40}"
  local started=$SECONDS custom=""
  for _ in $(seq 1 30); do
    custom=$("${dapr[@]}" "http://127.0.0.1:$port/v1.0/workflows/dapr/$id?appID=agent" | field "['properties'].get('dapr.workflow.custom_status','')" 2>/dev/null)
    [[ "$custom" == *awaiting_approval* ]] && break
    sleep 1
  done
  echo "  workflow $id is waiting (custom status: $custom); killing all agent pods"
  kill_pods "$NS" "app.kubernetes.io/name=agent"
  local status="" output=""
  for _ in $(seq 1 180); do
    status=$("${dapr[@]}" "http://127.0.0.1:$port/v1.0/workflows/dapr/$id?appID=agent" | field "['runtimeStatus']" 2>/dev/null)
    [ "$status" = COMPLETED ] && break
    sleep 1
  done
  output=$("${dapr[@]}" "http://127.0.0.1:$port/v1.0/workflows/dapr/$id?appID=agent" | field "['properties'].get('dapr.workflow.output','')" 2>/dev/null)
  kill $pf 2>/dev/null
  if [ "$status" = COMPLETED ] && [[ "$output" == *expired* ]]; then
    pass "the 40s timer fired after every host was killed; the workflow took the expiry branch after $((SECONDS - started))s"
  else
    flunk "expected COMPLETED with status expired; got $status $output"
  fi
  kubectl -n "$NS" rollout status deploy/agent --timeout=300s >/dev/null 2>&1
}

for d in $DRILLS; do
  case $d in
    ingest-hosts)    drill_hosts ingest "workflow hosts killed mid-run" ;;
    knowledge-hosts) drill_hosts knowledge "activity hosts killed mid-run" ;;
    scheduler)       drill_scheduler ;;
    timer)           drill_timer ;;
    *) echo "unknown drill $d" >&2; exit 64 ;;
  esac
done

echo
if [ $fail -eq 0 ]; then echo "all drills passed"; else echo "drills FAILED"; fi
exit $fail
