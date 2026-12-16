#!/usr/bin/env bash
# Creates load-test users in Keycloak, one tenant each, so a load test is not
# just a test of one tenant's rate limit. Dev clusters only.
#
#   USERS (default 40), NAMESPACE of Keycloak (default auth)
# Users are load-000 .. load-NNN with password "load-test-password".
set -euo pipefail
USERS=${USERS:-40}
NS=${NAMESPACE:-auth}
port=$((22000 + RANDOM % 5000))
kubectl -n "$NS" port-forward svc/keycloak-service "$port:8080" >/dev/null 2>&1 &
pf=$!; trap 'kill $pf 2>/dev/null' EXIT
sleep 3
kc="http://127.0.0.1:$port"
admin_user=$(kubectl -n "$NS" get secret keycloak-initial-admin -o jsonpath='{.data.username}' | base64 -d)
admin_pass=$(kubectl -n "$NS" get secret keycloak-initial-admin -o jsonpath='{.data.password}' | base64 -d)
admin_token() {
  curl -sS -m 20 -X POST "$kc/realms/master/protocol/openid-connect/token" -d grant_type=password -d client_id=admin-cli \
    --data-urlencode "username=$admin_user" --data-urlencode "password=$admin_pass" |
    python3 -c "import sys,json; print(json.load(sys.stdin)['access_token'])"
}
tok=$(admin_token)
roles=$(curl -sS -m 20 -H "Authorization: Bearer $tok" "$kc/admin/realms/durable-ai/roles" |
  python3 -c "import sys,json; print(json.dumps([r for r in json.load(sys.stdin) if r['name'] in ('user','approver','default-roles-durable-ai')]))")
created=0
for i in $(seq 0 $((USERS - 1))); do
  name=$(printf 'load-%03d' "$i")
  code=$(curl -sS -m 20 -o /dev/null -w '%{http_code}' -X POST "$kc/admin/realms/durable-ai/users" -H "Authorization: Bearer $tok" -H 'Content-Type: application/json' \
    -d "{\"username\":\"$name\",\"email\":\"$name@load.test\",\"firstName\":\"Load\",\"lastName\":\"$i\",\"enabled\":true,\"emailVerified\":true,\"attributes\":{\"tenant\":[\"$name\"]},\"credentials\":[{\"type\":\"password\",\"value\":\"load-test-password\",\"temporary\":false}]}")
  [ "$code" = 201 ] && created=$((created + 1))
  id=$(curl -sS -m 20 -H "Authorization: Bearer $tok" "$kc/admin/realms/durable-ai/users?username=$name&exact=true" | python3 -c "import sys,json; print(json.load(sys.stdin)[0]['id'])")
  curl -sS -m 20 -o /dev/null -X POST "$kc/admin/realms/durable-ai/users/$id/role-mappings/realm" -H "Authorization: Bearer $tok" -H 'Content-Type: application/json' -d "$roles"
done
echo "$USERS load users ready ($created newly created)"
