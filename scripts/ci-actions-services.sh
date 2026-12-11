#!/bin/sh
# ci-actions-services.sh starts the throwaway Postgres and Redis the Go test
# jobs in .github/workflows/pr.yml use (IMM-2945), the same images and flags as
# deploy/test-services. GitHub service containers cannot take command
# arguments (max_connections, --requirepass), so the jobs run these with
# docker instead. The password is a fixed throwaway on a runner VM that is
# discarded after the job; it is not a secret.
#
# IMM-3210: the images are the GHCR mirrors of ci/mirror-images.txt, pinned by
# digest and pulled with no credential, so a Docker Hub outage cannot fail
# the job (docs/ci-fork-prs.md, "CI images and their mirrors").
#
# It prints nothing secret and exits non-zero if a service is not ready in 60s.
set -eu

PW=${CI_TEST_PASSWORD:-huddle-ci-throwaway}

docker run -d --name ci-postgres -p 5432:5432 \
  -e POSTGRES_USER=huddle -e POSTGRES_DB=huddle_test -e POSTGRES_PASSWORD="$PW" \
  ghcr.io/andrewmyhre/ci-mirror/postgres:18.6-alpine@sha256:9ba53c7d41ea093baf5c1ba635ba5434c4f979880527d49bb7d9237d3193085b -c max_connections=300 >/dev/null
docker run -d --name ci-redis -p 6379:6379 \
  ghcr.io/andrewmyhre/ci-mirror/redis:8.10-alpine@sha256:2a58d42216369bf49c5054fd0c6dd01586c1805f84af3ec93a3bcb88f8d119cd --requirepass "$PW" --save "" --appendonly no >/dev/null

# Readiness is probed over TCP on the mapped ports, from the host side, because
# the Postgres entrypoint runs a temporary init server (unix socket only) that
# answers a socket pg_isready and then restarts. Bounded at 60s.
i=0
until docker exec ci-postgres pg_isready -h 127.0.0.1 -p 5432 -U huddle -d huddle_test >/dev/null 2>&1 \
  && bash -c 'exec 3<>/dev/tcp/127.0.0.1/5432' 2>/dev/null \
  && bash -c 'exec 3<>/dev/tcp/127.0.0.1/6379 && printf "AUTH %s\r\nPING\r\n" "$1" >&3 && timeout 3 head -n 2 <&3 | grep -q PONG' _ "$PW" 2>/dev/null; do
  i=$((i + 1))
  if [ "$i" -ge 60 ]; then
    echo "ci-actions-services: Postgres or Redis not ready after 60s" >&2
    exit 1
  fi
  sleep 1
done
echo "ci-actions-services: Postgres and Redis are ready"
