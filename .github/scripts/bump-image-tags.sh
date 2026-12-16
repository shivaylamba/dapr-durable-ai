#!/usr/bin/env bash
# Sets the image tag of the given services in a per-environment images file.
#
#   bump-image-tags.sh <file> <tag> <service>...
#   bump-image-tags.sh deploy/envs/prod/images.yaml 3f2c1e9... gateway ingest
#
# The file maps each service to its tag:
#
#   gateway:
#     tag: "3f2c1e9..."
#
# If the file already exists with one of these other layouts, that layout is
# kept: `tag: {gateway: ...}`, `tags: {gateway: ...}` or
# `images: {gateway: {tag: ...}}`. Comments and all other keys are preserved.
# Tags are always written as quoted strings, so a tag that looks like a number
# (an all-digit short SHA, 1e10) stays a string for Helm.
#
# Needs mikefarah yq v4 (preinstalled on GitHub-hosted Ubuntu runners).
set -euo pipefail

if [[ $# -lt 3 ]]; then
  echo "usage: $0 <file> <tag> <service>..." >&2
  exit 2
fi
file=$1
tag=$2
shift 2

yq_version=$(yq --version 2>&1 || true)
if [[ "$yq_version" != *mikefarah* ]]; then
  echo "error: this script needs mikefarah yq v4 (https://github.com/mikefarah/yq)" >&2
  exit 1
fi
if [[ ! "$tag" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$ ]]; then
  echo "error: '$tag' is not a valid image tag" >&2
  exit 1
fi

if [[ ! -f "$file" ]]; then
  mkdir -p "$(dirname "$file")"
  {
    echo "# Image tag of every service in this environment."
    echo "# Written by .github/scripts/bump-image-tags.sh from the release workflow;"
    echo "# Argo CD deploys what is on the main branch."
  } >"$file"
fi

# Where a service's tag lives, as a yq path with the service in $svc (a yq
# variable, not a shell one).
# shellcheck disable=SC2016
if [[ "$(yq '.tag | tag' "$file")" == "!!map" ]]; then
  path='.tag[$svc]'
elif [[ "$(yq '.tags | tag' "$file")" == "!!map" ]]; then
  path='.tags[$svc]'
elif [[ "$(yq '.images | tag' "$file")" == "!!map" ]]; then
  path='.images[$svc].tag'
else
  path='.[$svc].tag'
fi

for service in "$@"; do
  SERVICE=$service TAG=$tag yq -i \
    "strenv(SERVICE) as \$svc | $path = strenv(TAG) | $path style=\"double\"" "$file"
done

echo "set tag $tag for: $* in $file"
