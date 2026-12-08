#!/bin/sh
# Publish charts/huddle-platform and charts/huddle to the in-cluster OCI
# registry (IMM-3121). See "Chart publishing" in docs/deploy-config.md.
#
# Usage:  sh scripts/publish-charts.sh        (from the repository root)
#
# VERSION. <Chart.yaml major>.<Chart.yaml minor>.<CI_PIPELINE_NUMBER>, for
# each chart from its own Chart.yaml. The pipeline number is monotonic, so the
# version needs no state, and a platform.minVersion comparison (IMM-3120)
# keeps working because major.minor still come from the chart.
#
# DIGESTS. The images the build-* steps pushed in this same pipeline are
# written into the PACKAGED copy of charts/huddle/values.yaml as the default
# values, so a chart version installed with no overrides runs exactly the
# images built with it. The checkout is never edited. The catalog images are
# resolved from the registry's floating :main tags, as the removed deploy-dev step did. The
# step fails if a digest is not sha256: plus 64 hex, or any set-by-pipeline
# placeholder survives in the packaged values.
#
# Environment:
#   CI_PIPELINE_NUMBER   required
#   REGISTRY             the image registry host:port (secret huddle_go_registry),
#                        used only to resolve the catalog image tags
#   CI_COMMIT_SHA        optional; written into the packaged Chart.yaml as the
#                        annotation huddle-go/commit (read by bump-prod-pins.sh)
#   CHART_REGISTRY       default registry.registry.svc.cluster.local:5000
#   PUBLISH_DRY_RUN=1    package only: no registry reads, no push. The catalog
#                        digests come from TYPE_DIGEST_<name> variables and the
#                        packages are copied to $PUBLISH_OUT.
#
# Digest files, written by the build steps: .api-image-digest,
# .ui-image-digest, .harness-image-digest, .harness-cli-image-digest,
# .files-image-digest.

set -eu

version_of() {
  # $1 = Chart.yaml; prints major.minor.<pipeline>
  v=$(sed -n 's/^version:[[:space:]]*"\{0,1\}\([0-9]*\.[0-9]*\)\.[0-9]*"\{0,1\}[[:space:]]*$/\1/p' "$1")
  if [ -z "$v" ]; then
    echo "publish-charts: no major.minor.patch version in $1" >&2
    exit 1
  fi
  printf '%s.%s' "$v" "${CI_PIPELINE_NUMBER:?CI_PIPELINE_NUMBER is not set}"
}

check_digest() {
  # grep matches per line, so the length closes an extra line.
  if ! printf '%s' "$2" | grep -Eq '^sha256:[0-9a-f]{64}$' || [ "${#2}" -ne 71 ]; then
    echo "publish-charts: $1 is not a sha256 digest (${2:-empty})" >&2
    exit 1
  fi
}

read_digest() {
  d=$(cat "$1" 2>/dev/null || true)
  check_digest "$1" "$d"
  printf '%s' "$d"
}

DRY="${PUBLISH_DRY_RUN:-}"
CHART_REGISTRY="${CHART_REGISTRY:-registry.registry.svc.cluster.local:5000}"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
export HELM_CONFIG_HOME="$WORK/helm/config" HELM_CACHE_HOME="$WORK/helm/cache" HELM_DATA_HOME="$WORK/helm/data"

API=$(read_digest .api-image-digest)
UI=$(read_digest .ui-image-digest)
HARNESS=$(read_digest .harness-image-digest)
CLI=$(read_digest .harness-cli-image-digest)
FILES=$(read_digest .files-image-digest)

# The catalog types are the names in values.yaml's catalogImages, so a new
# type is added in one place.
TYPES=$(awk '/^catalogImages:/{f=1;next} f&&/^[^ #]/{f=0} f&&/name:/{s=$0; sub(/.*name:[[:space:]]*/,"",s); sub(/[,[:space:]}].*/,"",s); print s}' charts/huddle/values.yaml)
if [ -z "$TYPES" ]; then
  echo "publish-charts: no catalogImages in charts/huddle/values.yaml" >&2
  exit 1
fi

MAP="$WORK/digests.txt"
{
  echo "api $API"
  echo "ui $UI"
  echo "harnessClaude $HARNESS"
  echo "harnessCli $CLI"
  echo "filesBroker $FILES"
} > "$MAP"

MACCEPT='Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json'
for T in $TYPES; do
  if [ -n "$DRY" ]; then
    TD=$(eval "printf '%s' \"\${TYPE_DIGEST_$T:-}\"")
  else
    : "${REGISTRY:?REGISTRY is not set}"
    HDRS="$WORK/hdrs"
    TD=""
    for M in -I -G; do
      : > "$HDRS"
      CODE=$(curl -sS $M -o /dev/null -D "$HDRS" -w '%{http_code}' --max-time 10 --retry 3 --retry-delay 2 -H "$MACCEPT" "http://$REGISTRY/v2/huddle-go-harness-$T/manifests/main" || true)
      TD=$(tr -d '\r' < "$HDRS" | sed -n 's/^[Dd][Oo][Cc][Kk][Ee][Rr]-[Cc][Oo][Nn][Tt][Ee][Nn][Tt]-[Dd][Ii][Gg][Ee][Ss][Tt]:[[:space:]]*//p' | tail -n 1)
      if [ "$CODE" = 200 ] && [ -n "$TD" ]; then break; fi
    done
  fi
  check_digest "catalog image $T (huddle-go-harness-$T:main)" "$TD"
  echo "catalog:$T $TD" >> "$MAP"
done

mkdir -p "$WORK/src" "$WORK/out"
cp -R charts/huddle-platform charts/huddle "$WORK/src/"

# Record the commit on the PACKAGED chart (not the checkout) so the manual
# prod-pin pipeline (scripts/bump-prod-pins.sh) can prove a version was
# published from the commit it runs on.
if [ -n "${CI_COMMIT_SHA:-}" ]; then
  for C in huddle-platform huddle; do
    if grep -q '^annotations:' "$WORK/src/$C/Chart.yaml"; then
      echo "publish-charts: charts/$C/Chart.yaml already has annotations; add the commit annotation by hand" >&2
      exit 1
    fi
    printf 'annotations:\n  huddle-go/commit: "%s"\n' "$CI_COMMIT_SHA" >> "$WORK/src/$C/Chart.yaml"
  done
fi

# Fill the digests: a top-level key's image: block, and the catalogImages rows.
awk -v map="$MAP" '
BEGIN { while ((getline l < map) > 0) { split(l, a, " "); d[a[1]] = a[2]; want[a[1]] = 1 } }
/^[A-Za-z]/ { top = $1; sub(/:.*/, "", top); inimg = 0 }
/^  image:/ { inimg = 1 }
/^  [A-Za-z]/ && !/^  image:/ { inimg = 0 }
inimg && /^    digest:/ && (top in d) { sub(/sha256:set-by-pipeline/, d[top]); done[top] = 1 }
top == "catalogImages" && /name:/ {
  n = $0; sub(/.*name:[[:space:]]*/, "", n); sub(/[,[:space:]}].*/, "", n)
  k = "catalog:" n
  if (k in d) { sub(/sha256:set-by-pipeline/, d[k]); done[k] = 1 }
}
{ print }
END { for (k in want) if (!(k in done)) { print "publish-charts: no digest line filled for " k > "/dev/stderr"; bad = 1 }
      if (bad) exit 1 }
' charts/huddle/values.yaml > "$WORK/src/huddle/values.yaml"

if grep -n 'set-by-pipeline' "$WORK/src/huddle/values.yaml" >&2; then
  echo "publish-charts: a set-by-pipeline placeholder survived in the filled values.yaml" >&2
  exit 1
fi

for C in huddle-platform huddle; do
  V=$(version_of "charts/$C/Chart.yaml")
  helm package "$WORK/src/$C" --version "$V" --app-version "$V" --destination "$WORK/out" >/dev/null
  TGZ="$WORK/out/$C-$V.tgz"
  [ -f "$TGZ" ] || { echo "publish-charts: helm package left no $TGZ" >&2; exit 1; }
  if [ "$C" = huddle ]; then
    tar -xzOf "$TGZ" huddle/values.yaml > "$WORK/packaged-values.yaml"
    if grep -q 'set-by-pipeline' "$WORK/packaged-values.yaml"; then
      echo "publish-charts: a set-by-pipeline placeholder survived in $TGZ" >&2
      exit 1
    fi
    N=$(grep -c 'digest: sha256:[0-9a-f]\{64\}' "$WORK/packaged-values.yaml" || true)
    echo "publish-charts: $N digests in the packaged huddle values.yaml"
  fi
  if [ -n "$DRY" ]; then
    mkdir -p "${PUBLISH_OUT:-$WORK/keep}"
    cp "$TGZ" "${PUBLISH_OUT:-$WORK/keep}/"
    echo "publish-charts: dry run, packaged $C $V (not pushed)"
    continue
  fi
  # Published versions are immutable: a re-run of the same pipeline number
  # finds its version already there and leaves it alone.
  CODE=$(curl -s -o /dev/null -w '%{http_code}' --max-time 30 -H 'Accept: application/vnd.oci.image.manifest.v1+json' "http://$CHART_REGISTRY/v2/charts/$C/manifests/$V" || true)
  case "$CODE" in
    200)
      echo "publish-charts: $C $V is already published; not overwriting it"
      continue ;;
    404) ;;
    *)
      echo "publish-charts: checking for an existing $C $V answered HTTP ${CODE:-nothing}" >&2
      exit 1 ;;
  esac
  helm push "$TGZ" "oci://$CHART_REGISTRY/charts" --plain-http
  if ! curl -sf --max-time 30 "http://$CHART_REGISTRY/v2/charts/$C/tags/list" | grep -q "\"$V\""; then
    echo "publish-charts: $C $V is not in the registry tag list after the push" >&2
    exit 1
  fi
  echo "publish-charts: published $C $V to oci://$CHART_REGISTRY/charts"
done
