#!/usr/bin/env bash
# Prints the build matrix of the container images as one line of JSON:
#   {"include":[{"name":"gateway","dockerfile":"build/go.Dockerfile","build-args":"SERVICE=gateway"}, ...]}
# The web image joins the matrix once build/web.Dockerfile exists.
# Used by ci.yml and release.yml so both build the same set. Needs jq.
set -euo pipefail

images='[]'
add() { # add <name> <dockerfile> <build args>
  images=$(jq -c --arg name "$1" --arg dockerfile "$2" --arg args "$3" \
    '. + [{name: $name, dockerfile: $dockerfile, "build-args": $args}]' <<<"$images")
}

for service in gateway ingest knowledge; do
  add "$service" build/go.Dockerfile "SERVICE=$service"
done
add agent build/agent.Dockerfile ""
if [[ -f build/web.Dockerfile ]]; then
  add web build/web.Dockerfile ""
fi

jq -c '{include: .}' <<<"$images"
