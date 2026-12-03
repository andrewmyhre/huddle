#!/usr/bin/env bash
# Update the go-web-base template glue (ADR 0001 section 6.2, IMM-2293).
#
# Never run plain `copier update`: the excludes are NOT recorded in
# .copier-answers.yml, so every update must repeat them or the template's
# versions of huddle-specific files are re-rendered into the tree. This script
# is the one place they are written down. Modelled on acme-app's
# scripts/copier-update.sh, with huddle's own protected paths added.
#
# The first update (v0.4.0 to v0.7.0, IMM-2293) kept huddle-go's own version of
# every file it touched. The template's v0.6.0 changes need core v0.6.0 (admin
# site settings, a core migration, a sign-up policy on sign-in), which changes
# routes and sign-in behaviour, and huddle-go is on core v0.5.0 (D4: no wire
# change in this move). The kept-out files were go.mod, go.sum, the UI's
# openapi.json and openapi.d.ts, package.json, pnpm-lock.yaml, +page.svelte,
# page.test.ts, vite.config.ts, deploy/ui-nginx.conf and docs/roles.md, and the
# new ui/src/routes/settings page. When huddle-go bumps core, re-run
# review exactly those files by hand against the template.
#
# Run from a clean working tree. Extra arguments pass through, e.g.
#   scripts/copier-update.sh --vcs-ref v0.8.0
set -euo pipefail
cd "$(dirname "$0")/.."
exec uvx copier@9.19.1 update --trust --defaults \
  -x deploy/dev \
  -x deploy/prod \
  -x pipeline_deploy_test.go \
  "$@"
