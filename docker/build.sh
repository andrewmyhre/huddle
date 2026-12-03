#!/usr/bin/env bash
# Builds one agent image type from docker/<type>/Dockerfile on top of a
# stock harness image and pushes it to the local registry, then prints the
# digest-pinned reference to put in the image catalog (IMM-2481).
#
#   HUDDLE_REGISTRY=<host:port> docker/build.sh <type> [stock harness image]
#
# The stock image defaults to the one prod runs (HUDDLE_LAB_CLAUDE_IMAGE on
# the prod API, read with the admin kubeconfig). Rebuild after a prod deploy
# changes it. Needs docker with buildx. Builds run in a dedicated buildx
# builder (huddle-agent-images, created on first use from buildkitd.toml, whose
# registry placeholder scripts/render-deploy.sh fills from HUDDLE_REGISTRY)
# with its own DNS and the plain-http registry, independent of docker's
# daemon.json.
set -euo pipefail
cd "$(dirname "$0")"
TYPE=${1:?usage: docker/build.sh <type> [stock harness image]}
[ -f "$TYPE/Dockerfile" ] || { echo "no docker/$TYPE/Dockerfile"; exit 2; }
REG=${HUDDLE_REGISTRY:?set HUDDLE_REGISTRY to the registry host:port}
BASE=${2:-}
if [ -z "$BASE" ]; then
  BASE=$(kubectl --kubeconfig "${KUBECONFIG:?set KUBECONFIG to the cluster kubeconfig}" -n huddle-go-prod get deploy huddle-go-api \
    -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="HUDDLE_LAB_CLAUDE_IMAGE")].value}')
  echo "stock harness image from prod: $BASE"
fi
case "$BASE" in "$REG"/huddle-go-harness-claude[:@]*) ;; *) echo "not a stock harness image: $BASE"; exit 2 ;; esac
REPO=$REG/huddle-go-harness-$TYPE
TAG=$(date -u +%Y%m%d-%H%M%S)
BUILDER=huddle-agent-images
META=$(mktemp); CONF=$(mktemp); trap 'rm -f "$META" "$CONF"' EXIT
docker buildx inspect "$BUILDER" >/dev/null 2>&1 \
  || { sh ../scripts/render-deploy.sh buildkitd.toml "$CONF" \
       && docker buildx create --name "$BUILDER" --driver docker-container --buildkitd-config "$CONF" >/dev/null; }
docker buildx build --builder "$BUILDER" --pull --push --provenance=false \
  --build-arg HARNESS_IMAGE="$BASE" -t "$REPO:$TAG" --metadata-file "$META" "$TYPE"
DIGEST=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["containerimage.digest"])' "$META")
REF=$REPO@$DIGEST
echo
echo "pushed $REPO:$TAG"
echo "catalog reference: $REF"
