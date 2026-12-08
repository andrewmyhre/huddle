#!/bin/sh
# prod-select-build.sh TRIGGER RECORDED [DEPLOYED] (IMM-2827)
#
# deploy-prod deploys the latest build that reached dev: RECORDED, the commit
# the old deploy-dev step (removed in IMM-3126, so the record is frozen)
# wrote into ConfigMap huddle-go-image-digests after its images rolled out on dev and answered the smoke checks. TRIGGER is the commit the
# manual run was started on (the head of main when it was fired). It may be
# newer than RECORDED, because its own build is still running or went red,
# and that is fine: prod gets RECORDED, never TRIGGER's untested manifests.
# DEPLOYED is what prod runs now, from the huddle-go/commit annotation that
# deploy-prod writes on Deployment huddle-go-api after a deploy passes; empty
# on the first deploy.
#
# DEPLOY_COMMIT (optional, a manual-run variable) names the commit the person
# deploying means to ship. When set, RECORDED must equal it. It is also the
# only way to deploy a RECORDED that is older than DEPLOYED (a rollback): the
# record moves backwards when an old main push pipeline is re-run or an older
# deploy finishes late, and without DEPLOY_COMMIT that is refused.
#
# Run it in the pipeline's clone, which must hold TRIGGER's full history (the
# manual clone in .woodpecker.yml is not partial). It exits 0 and logs which
# commit goes out and how far behind TRIGGER it is, or exits 1 and refuses.
# It changes nothing; deploy-prod checks RECORDED out afterwards.
# deploy_digests_test.go (TestDeployProdReadsTheRecordedDigests) runs it
# through the deploy-prod step against a scratch repository.
set -eu

TRIGGER="${1:-}"
REC="${2:-}"
DEPLOYED="${3:-}"
WANT="${DEPLOY_COMMIT:-}"

is_sha() {
  [ "${#1}" -eq 40 ] && printf '%s' "$1" | grep -Eq '^[0-9a-f]{40}$'
}

if ! is_sha "${TRIGGER}"; then
  echo "build: the run's commit ${TRIGGER:-nothing} is not a full commit id" >&2
  exit 1
fi
if [ -n "${WANT}" ] && ! is_sha "${WANT}"; then
  echo "build: DEPLOY_COMMIT=${WANT} is not a full 40-character commit id" >&2
  exit 1
fi
if [ -z "${REC}" ]; then
  echo "build: no build has reached dev yet (configmap huddle-go-image-digests records no commit); the old deploy-dev step that wrote it is gone (IMM-3126): move prod through docs/prod-cutover.md" >&2
  exit 1
fi
if ! is_sha "${REC}"; then
  echo "build: the record names ${REC}, which is not a full commit id; refusing" >&2
  exit 1
fi
if [ -n "${WANT}" ] && [ "${WANT}" != "${REC}" ]; then
  echo "build: DEPLOY_COMMIT is ${WANT}, but the latest build that reached dev is ${REC}; refusing (wait for ${WANT}'s main push pipeline to finish deploying to dev, or unset DEPLOY_COMMIT)" >&2
  exit 1
fi
# A shallow clone cannot answer the ancestry questions below, and its
# answers would read as a foreign record.
if [ "$(git rev-parse --is-shallow-repository)" != false ]; then
  echo "build: the clone is shallow, so the record's ancestry cannot be checked; the manual clone (clone-history in .woodpecker.yml) must set partial: false" >&2
  exit 1
fi
if ! git cat-file -e "${REC}^{commit}"; then
  echo "build: the recorded commit ${REC} is not in the history of ${TRIGGER}; refusing a foreign record" >&2
  exit 1
fi
if ! git merge-base --is-ancestor "${REC}" "${TRIGGER}"; then
  echo "build: the recorded commit ${REC} is not an ancestor of ${TRIGGER}; refusing a foreign record" >&2
  exit 1
fi

# Never move prod back to an older build unless DEPLOY_COMMIT asks for it.
if [ -z "${DEPLOYED}" ]; then
  echo "build: prod records no deployed commit yet (no huddle-go/commit annotation), so there is no backwards check"
elif ! is_sha "${DEPLOYED}"; then
  echo "build: prod's huddle-go/commit annotation is ${DEPLOYED}, not a commit id; ignoring it"
elif [ "${DEPLOYED}" = "${REC}" ]; then
  echo "build: prod already runs ${REC}; deploying it again"
elif ! git cat-file -e "${DEPLOYED}^{commit}"; then
  echo "build: prod runs ${DEPLOYED}, which is not in this history; no backwards check"
elif git merge-base --is-ancestor "${REC}" "${DEPLOYED}"; then
  BACK=$(git rev-list --count "${REC}..${DEPLOYED}")
  if [ "${WANT}" != "${REC}" ]; then
    echo "build: the recorded commit ${REC} is ${BACK} commit(s) older than ${DEPLOYED}, which prod runs now; refusing to move prod backwards (to roll back on purpose, run again with DEPLOY_COMMIT=${REC})" >&2
    exit 1
  fi
  echo "build: rolling prod back ${BACK} commit(s), from ${DEPLOYED} to ${REC}, as DEPLOY_COMMIT asks"
fi

SUBJECT=$(git log -1 --format=%s "${REC}")
echo "build: deploying ${REC} (${SUBJECT}), the latest build that reached dev"
BEHIND=$(git rev-list --count "${REC}..${TRIGGER}")
if [ "${BEHIND}" -eq 0 ]; then
  echo "build: it is the run's own commit, 0 commits behind"
else
  echo "build: it is ${BEHIND} commit(s) behind the run's commit ${TRIGGER} ($(git log -1 --format=%s "${TRIGGER}"))"
  echo "build: the newer commits have not finished deploying to dev (still building, or red), so they are not deployed:"
  git log --format='build:   %h %s' "${REC}..${TRIGGER}" | head -n 10
fi
