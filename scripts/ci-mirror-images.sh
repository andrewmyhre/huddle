#!/bin/sh
# ci-mirror-images.sh copies the Docker Hub images listed in
# ci/mirror-images.txt to their mirrors (IMM-3210, docs/ci-fork-prs.md).
#
#   sh scripts/ci-mirror-images.sh <mirror prefix> [--insecure]
#
# Only the lines whose mirror repository starts with <mirror prefix> are
# copied: ghcr.io/andrewmyhre/ci-mirror/ from .github/workflows/ci-mirror.yml,
# registry.registry.svc.cluster.local:5000/ci-mirror/ from the Woodpecker step
# mirror-ci-images (plain HTTP, so it passes --insecure).
#
# Each image is copied from <source>@<digest>, never the moving tag, to
# <mirror>:<tag> with crane, which keeps the manifest bytes and so the digest.
# The script then reads the mirror's digest back and fails if it differs.
# A source tag that has moved on Docker Hub is reported, not followed: a bump
# is an edit to the list. Needs crane on PATH and, for the push, a login to
# the mirror registry. Prints nothing secret.
set -eu

PREFIX=${1:?usage: ci-mirror-images.sh <mirror prefix> [--insecure]}
INSECURE=
if [ "${2:-}" = "--insecure" ]; then
  INSECURE=--insecure
fi
LIST=${CI_MIRROR_LIST:-ci/mirror-images.txt}

n=0
fail=0
# The list is read on fd 3 so crane cannot consume it from stdin.
while read -r src digest mirror rest <&3; do
  case "$src" in ""|\#*) continue ;; esac
  case "$mirror" in "$PREFIX"*) ;; *) continue ;; esac
  if [ -n "$rest" ]; then
    echo "ci-mirror-images: extra fields on the line for $src" >&2
    exit 1
  fi
  tag=${src##*:}
  dst="$mirror:$tag"
  echo "ci-mirror-images: $src@$digest -> $dst"
  # --insecure lets crane use plain HTTP for every registry in the call, so
  # also for the Docker Hub source. That is safe: the source is fetched by
  # its pinned digest, which crane verifies, and the mirror's digest is
  # re-checked below.
  # A failed copy or digest is reported and the next image is tried; the
  # script still exits non-zero at the end.
  # shellcheck disable=SC2086 # INSECURE is empty or one flag.
  if ! crane copy $INSECURE "$src@$digest" "$dst"; then
    echo "ci-mirror-images: copy of $src@$digest to $dst failed" >&2
    fail=1
    continue
  fi
  # shellcheck disable=SC2086
  if ! got=$(crane digest $INSECURE "$dst"); then
    echo "ci-mirror-images: reading the digest of $dst failed" >&2
    fail=1
    continue
  fi
  if [ "$got" != "$digest" ]; then
    echo "ci-mirror-images: $dst has digest $got, want $digest" >&2
    fail=1
  fi
  now=$(crane digest "$src" 2>/dev/null || echo unknown)
  if [ "$now" != "$digest" ]; then
    echo "ci-mirror-images: note: $src now points at $now; the list pins $digest (bump it in ci/mirror-images.txt if wanted)"
  fi
  n=$((n + 1))
done 3< "$LIST"

if [ "$n" -eq 0 ]; then
  echo "ci-mirror-images: no line in $LIST mirrors to $PREFIX" >&2
  exit 1
fi
if [ "$fail" -ne 0 ]; then
  exit 1
fi
echo "ci-mirror-images: $n images mirrored under $PREFIX"
