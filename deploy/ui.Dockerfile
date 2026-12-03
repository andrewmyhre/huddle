# The huddle-go UI image: the SvelteKit static build served by nginx as a
# non-root user. Built by the build-ui step in .woodpecker.yml on every push
# to main, and locally from the repository root with:
#
#   docker build -f deploy/ui.Dockerfile -t huddle-go-ui .
#
# Stage 1 installs from the lockfile and builds ui/build; stage 2 is
# nginx-unprivileged (uid 101, listening on 8080) with deploy/ui-nginx.conf.

FROM node:22.23.4-bookworm AS build
# corepack reads the pinned pnpm from ui/package.json's packageManager.
ENV COREPACK_ENABLE_DOWNLOAD_PROMPT=0
RUN corepack enable
WORKDIR /src/ui
COPY ui/package.json ui/pnpm-lock.yaml ui/.npmrc ./
RUN pnpm install --frozen-lockfile
COPY ui/ ./
RUN pnpm build
# The public agent docs (IMM-2806): the curated markdown set is copied from the
# repository at the same layout the script reads (the repository root is the
# parent of ui/), rendered into build/docs, and shipped in the same image, so
# the docs always match the deployed version. No runtime read of the repo.
COPY docs/public /src/docs/public
COPY client/README.md /src/client/README.md
COPY client/docs /src/client/docs
COPY agentdocs/pages /src/agentdocs/pages
RUN node scripts/build-docs.mjs
# The CSP allows SvelteKit's inline bootstrap script by hash, and the script's
# text changes every build, so the hash is computed here and written into the
# header file. The sed is checked: a placeholder left behind or no hash fails
# the build rather than shipping a policy that blocks the app.
COPY deploy/ui-security-headers.conf /src/ui-security-headers.conf
RUN HASHES="$(node scripts/csp-hashes.mjs build/index.html)" \
 && sed -i "s|@SCRIPT_HASHES@|${HASHES}|" /src/ui-security-headers.conf \
 && ! grep -q '@SCRIPT_HASHES@' /src/ui-security-headers.conf \
 && grep -q "sha256-" /src/ui-security-headers.conf

FROM nginxinc/nginx-unprivileged:1.30.6-alpine AS runtime
COPY deploy/ui-nginx.conf /etc/nginx/conf.d/default.conf
COPY --from=build /src/ui-security-headers.conf /etc/nginx/ui-security-headers.conf
COPY deploy/ui-docs-headers.conf /etc/nginx/ui-docs-headers.conf
COPY --from=build /src/ui/build /usr/share/nginx/html
EXPOSE 8080
