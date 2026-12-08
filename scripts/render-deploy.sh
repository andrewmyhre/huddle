#!/bin/sh
# render-deploy.sh SRC [DST] (IMM-2829)
# Prod only since IMM-3126: dev deploys through ArgoCD from the Helm charts and
# has no raw manifests. This script and deploy/prod go in the prod follow-up
# (docs/prod-cutover.md).
#
# Fills the deploy-time placeholders of a manifest or config file. The
# repository names no registry, host address, node address, provider address,
# admin subject or attachment origin: the files carry
# ${HUDDLE_...} placeholders and the deploy step (or the admin applying a
# one-time manifest by hand) supplies the values in the environment.
#
#   scripts/render-deploy.sh deploy/prod/api.yaml out/api.yaml
#   scripts/render-deploy.sh deploy/prod/agents-policy.yaml | kubectl apply -f -
#
# It fails, writing nothing, when a placeholder the file uses has no value,
# an empty value, the placeholder value `unset`, or a character outside
# [A-Za-z0-9._:/,@=-] or an empty list element (,a,,b,), and when a ${HUDDLE_...} placeholder it does not know
# is in the file. A value the file does not use is not required. Plain sed,
# no envsubst: the variable list below is the whole list.
#
# Variables:
#   HUDDLE_REGISTRY            image registry host:port
#   HUDDLE_HOST_IP             the control host's address: Kubernetes API
#                              server endpoint, NFS server for the files volume
#   HUDDLE_NODE_CIDRS          comma list of every node address as a /32
#   HUDDLE_PROVIDER_IP         the private model provider's address
#   HUDDLE_ADMIN_SUB           the first Admin's Google account ID
#   HUDDLE_ATTACHMENT_ORIGINS  comma list of attachment store origins
# Derived, not set: HUDDLE_NODE_CIDRS_CEL, the same list as quoted CEL list
# items ('a', 'b'). HUDDLE_PROJECT_NAMESPACES is gone (IMM-3114): the
# admission policy no longer lists the project namespaces.
set -eu

SRC=${1:?usage: render-deploy.sh SRC [DST]}
DST=${2:--}
[ -f "$SRC" ] || { echo "render-deploy: no such file: $SRC" >&2; exit 2; }

KNOWN="HUDDLE_REGISTRY HUDDLE_HOST_IP HUDDLE_NODE_CIDRS HUDDLE_NODE_CIDRS_CEL HUDDLE_PROVIDER_IP HUDDLE_ADMIN_SUB HUDDLE_ATTACHMENT_ORIGINS"

USED=$(grep -o '\${HUDDLE_[A-Za-z0-9_]*}' "$SRC" | sort -u | sed 's/^\${//; s/}$//' || true)
TMP=$(mktemp)
trap 'rm -f "$TMP"' EXIT
cp "$SRC" "$TMP"

fail=0
for V in $USED; do
  case " $KNOWN " in
    *" $V "*) ;;
    *) echo "render-deploy: $SRC uses \${$V}, which is not a known placeholder" >&2; fail=1 ;;
  esac
done
[ "$fail" = 0 ] || exit 1

val() { # val NAME: the value of a base variable, validated
  eval "_v=\${$1:-}"
  if [ -z "$_v" ] || [ "$_v" = unset ]; then
    echo "render-deploy: $1 is empty or unset, and $SRC needs it (set it in the deploy step's environment)" >&2
    return 1
  fi
  case "$_v" in
    *[!A-Za-z0-9._:/,@=-]*)
      echo "render-deploy: $1 holds a character outside [A-Za-z0-9._:/,@=-]" >&2
      return 1 ;;
  esac
  case "$_v" in
    ,*|*,|*,,*)
      echo "render-deploy: $1 has an empty list element (a leading, trailing or doubled comma)" >&2
      return 1 ;;
  esac
  printf '%s' "$_v"
}
cel() { printf '%s' "$1" | sed "s/[^,][^,]*/'&'/g; s/,/, /g"; }

for V in $USED; do
  case "$V" in
    HUDDLE_NODE_CIDRS_CEL) B=$(val HUDDLE_NODE_CIDRS) || exit 1; R=$(cel "$B") ;;
    *) R=$(val "$V") || exit 1 ;;
  esac
  sed "s#\${$V}#$R#g" "$TMP" > "$TMP.n" && mv "$TMP.n" "$TMP"
done

if grep -q '\${HUDDLE_' "$TMP"; then
  echo "render-deploy: a placeholder survived rendering $SRC" >&2
  exit 1
fi
if [ "$DST" = - ]; then cat "$TMP"; else cp "$TMP" "$DST"; fi
