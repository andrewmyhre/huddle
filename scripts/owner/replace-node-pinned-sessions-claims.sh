#!/usr/bin/env bash
# Owner script (IMM-3134): deletes the session-data claims that sit on a
# node-local StorageClass, so the next launch recreates them on the configured
# network class (longhorn, ReadWriteMany for the project sessions claim). An
# agent does NOT run this; the owner does, with an admin kubeconfig.
#
#   KUBECONFIG=~/admin.conf scripts/owner/replace-node-pinned-sessions-claims.sh [namespace] [-y]
#
# namespace defaults to huddle-go-prod-agents.
#
# It deletes ONLY claims that match all three tests:
#   1. the name is project-<uuid>-sessions or session-<uuid>-repos
#   2. the claim's StorageClass has the provisioner rancher.io/local-path (read
#      from the StorageClass objects, no class name is hardcoded)
#   3. no pod in the namespace mounts it (any pod, in any phase)
# Everything else is left alone, and so are claims it skips for being mounted
# (stop their sessions and run it again).
#
# It lists what it would delete and asks "Delete these claims? [y/N]". With -y
# it does not ask. With no terminal on stdin and no -y it prints how to rerun
# with -y and exits 2 without deleting anything.
#
# Effect: a session whose claim is replaced loses its SDK transcript (the
# messages in the database are kept) and resumes fresh. The claim's data is
# gone: dev and prod data are disposable (IMM-3134).
#
# Exit codes: 0 done or nothing to do, 1 a kubectl call failed, 2 not
# confirmed, 64 bad usage.
set -euo pipefail

ns=huddle-go-prod-agents
yes=0
for a in "$@"; do
  case "$a" in
    -y|--yes) yes=1 ;;
    -h|--help) sed -n '2,27p' "$0"; exit 0 ;;
    -*) echo "unknown option: $a" >&2; exit 64 ;;
    *) ns=$a ;;
  esac
done

uuid='[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}'
name_re="^(project-${uuid}-sessions|session-${uuid}-repos)\$"

# Classes whose provisioner is the node-local one.
local_classes=$(kubectl get storageclass \
  -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.provisioner}{"\n"}{end}' |
  awk -F'\t' '$2 == "rancher.io/local-path" { print $1 }')
if [ -z "$local_classes" ]; then
  echo "No StorageClass uses the rancher.io/local-path provisioner. Nothing to do."
  exit 0
fi

claims=$(kubectl -n "$ns" get pvc \
  -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.spec.storageClassName}{"\n"}{end}')
mounted=$(kubectl -n "$ns" get pods \
  -o jsonpath='{range .items[*]}{range .spec.volumes[*]}{.persistentVolumeClaim.claimName}{"\n"}{end}{end}')

doomed=()
while IFS=$'\t' read -r name class; do
  [ -n "$name" ] || continue
  [[ $name =~ $name_re ]] || continue
  grep -qxF -- "$class" <<<"$local_classes" || continue
  if grep -qxF -- "$name" <<<"$mounted"; then
    echo "skip (mounted by a pod): $name [$class]"
    continue
  fi
  doomed+=("$name")
  echo "replace: $name [$class]"
done <<<"$claims"

if [ "${#doomed[@]}" -eq 0 ]; then
  echo "No unmounted node-local session claims in $ns. Nothing to do."
  exit 0
fi

if [ "$yes" -ne 1 ]; then
  if [ ! -t 0 ]; then
    echo "${#doomed[@]} claim(s) would be deleted from $ns. Not confirmed: stdin is not a terminal." >&2
    echo "Rerun with -y to delete them: $0 $ns -y" >&2
    exit 2
  fi
  read -r -p "Delete these ${#doomed[@]} claims from $ns? [y/N] " reply
  case "$reply" in
    y|Y|yes|YES) ;;
    *) echo "Not confirmed. Nothing deleted." >&2; exit 2 ;;
  esac
fi

for name in "${doomed[@]}"; do
  kubectl -n "$ns" delete pvc "$name" --wait=false
done
echo "Deleted ${#doomed[@]} claim(s). The next launch recreates each on the configured class."
