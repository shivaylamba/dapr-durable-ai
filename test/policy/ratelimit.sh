#!/usr/bin/env bash
# Checks the edge rate limit: one tenant that exceeds its budget is throttled
# (HTTP 429) while another tenant is unaffected.
#
#   BASE_URL (default http://localhost:8080), LIMIT (default 600 per minute)
# Uses the dev users. The throttled tenant recovers after one minute.
set -uo pipefail
BASE=${BASE_URL:-http://localhost:8080}
LIMIT=${LIMIT:-600}

token() {
  curl -sS -m 20 -X POST "$BASE/realms/durable-ai/protocol/openid-connect/token" \
    -d grant_type=password -d client_id=durable-ai-web -d "username=$1" -d "password=$2" -d scope=openid |
    python3 -c "import sys,json; print(json.load(sys.stdin)['access_token'])"
}
noisy=$(token bob bob-dev-password)
quiet=$(token alice alice-dev-password)

total=$((LIMIT + 150))
codes=$(seq "$total" | xargs -P 32 -I{} curl -sS -m 20 -o /dev/null -w '%{http_code}\n' "$BASE/v1/me" -H "Authorization: Bearer $noisy" | sort | uniq -c | tr '\n' ' ')
echo "noisy tenant, $total requests: $codes"
throttled=$(echo "$codes" | grep -oE '[0-9]+ 429' | awk '{print $1}')
other=$(curl -sS -m 20 -o /dev/null -w '%{http_code}' "$BASE/v1/me" -H "Authorization: Bearer $quiet")
echo "quiet tenant, 1 request: $other"

if [[ "${throttled:-0}" -ge 100 && "$other" == "200" ]]; then
  echo "PASS  the noisy tenant was throttled and the quiet tenant was not"
else
  echo "FAIL  expected at least 100 throttled requests and a 200 for the other tenant"
  exit 1
fi
