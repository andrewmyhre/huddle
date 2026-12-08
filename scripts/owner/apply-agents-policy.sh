#!/bin/sh
# apply-agents-policy.sh prod [--dry-run]
#
# Prod only since IMM-3126: dev's policies come from the huddle-platform chart,
# synced through the Argo Application huddle-platform-dev. This script and
# deploy/prod go in the prod follow-up listed in docs/prod-cutover.md.
#
# Re-applies deploy/<env>/agents-policy.yaml (the admission policies for
# harness pods, which the pipeline never applies) with the deploy values the
# cluster's current policies already carry, so an admin can apply a policy
# change with one command and no environment to set up. Run it from a huddle
# checkout at the commit to apply, as a cluster admin:
#
#   git pull && sh scripts/owner/apply-agents-policy.sh prod
#
# It reads HUDDLE_REGISTRY, HUDDLE_HOST_IP, HUDDLE_PROVIDER_IP and
# HUDDLE_NODE_CIDRS from the live
# <env> policies (a value already set in the environment wins), renders with
# scripts/render-deploy.sh, checks the result with a server-side dry run, then
# applies it. --dry-run stops after the check. The values are applied exactly
# as they are live: a node missing from the live list is reported, not
# added. The project namespace list (HUDDLE_PROJECT_NAMESPACES) is no longer
# read or needed (IMM-3114).
set -eu

die() { echo "apply-agents-policy: $*" >&2; exit 1; }

ENV=${1:-}
case "$ENV" in
dev) die "dev has no raw manifests any more: sync the Argo Application huddle-platform-dev (docs/deploy-config.md)" ;;
prod) POL=huddle-go-prod-api ;;
*) die "usage: apply-agents-policy.sh prod [--dry-run]" ;;
esac
DRY=${2:-}
cd "$(dirname "$0")/../.."
SRC=deploy/$ENV/agents-policy.yaml
[ -f "$SRC" ] || die "no $SRC; run it from a huddle checkout"
command -v kubectl >/dev/null || die "kubectl is not on PATH"

# var POLICY NAME: a live policy variable's CEL expression.
var() {
	kubectl get validatingadmissionpolicy "$1" -o jsonpath="{.spec.variables[?(@.name==\"$2\")].expression}" ||
		die "cannot read variable $2 of $1 (is this kubectl a cluster admin on the $ENV cluster?)"
}

# items EXPR: the quoted items of a CEL list, one per line.
items() { printf '%s\n' "$1" | grep -o "'[^']*'" | tr -d "'"; }

# extra LIVE_EXPR TEMPLATE_VAR: the live list's items the template does not
# list literally, joined by commas (the placeholder's value).
extra() {
	tmpl=$(grep -A1 -- "- name: $2\$" "$SRC" | tail -1)
	items "$1" | while read -r i; do
		items "$tmpl" | grep -qxF "$i" || printf '%s\n' "$i"
	done | paste -sd, -
}

prefix=$(var "$POL-harness-pods" prefix)
: "${HUDDLE_REGISTRY:=$(printf '%s' "$prefix" | sed -n "s#^'\(.*\)/huddle-go-harness-'\$#\1#p")}"
apiserver=$(var "$POL-harness-netpols" apiserverCIDR)
: "${HUDDLE_HOST_IP:=$(printf '%s' "$apiserver" | sed -n "s#^'\([0-9.]*\)/32'\$#\1#p")}"
: "${HUDDLE_PROVIDER_IP:=$(kubectl get validatingadmissionpolicy "$POL-harness-netpols" -o jsonpath='{.spec.validations[*].expression}' |
	grep -o "ipBlock.cidr == '[0-9.]*/32'" | head -1 | sed "s#.*'\([0-9.]*\)/32'#\1#")}"
: "${HUDDLE_NODE_CIDRS:=$(extra "$(var "$POL-harness-netpols" floorCIDRs)" floorCIDRs)}"
export HUDDLE_REGISTRY HUDDLE_HOST_IP HUDDLE_PROVIDER_IP HUDDLE_NODE_CIDRS

echo "registry          $HUDDLE_REGISTRY"
echo "host ip           $HUDDLE_HOST_IP"
echo "provider ip       $HUDDLE_PROVIDER_IP"
echo "node cidrs        $HUDDLE_NODE_CIDRS"

# Report what the live lists lack (read-only; nothing is added).
if nodes=$(kubectl get nodes -o jsonpath='{range .items[*]}{.status.addresses[?(@.type=="InternalIP")].address}{"\n"}{end}' 2>/dev/null); then
	for n in $nodes; do
		printf '%s\n' "$HUDDLE_NODE_CIDRS" | tr , '\n' | grep -qxF "$n/32" || echo "note: node $n is not in the node CIDRs"
	done
fi

OUT=$(mktemp)
trap 'rm -f "$OUT"' EXIT
sh scripts/render-deploy.sh "$SRC" "$OUT"
kubectl apply --dry-run=server -f "$OUT" >/dev/null || die "the server refused the rendered policy; nothing applied"
echo "dry run: accepted"
[ "$DRY" = "--dry-run" ] && { echo "dry run only; nothing applied"; exit 0; }
kubectl apply -f "$OUT"
