# The huddle-go Claude harness image: harnesses/claude built to dist/ in
# stage 1 and run as node /app/dist/main.js by the non-root harness user.
# Built by the build-harness-claude step in .woodpecker.yml on every push
# to main, and locally from the repository root with:
#
#   docker build -f deploy/harness-claude.Dockerfile -t huddle-go-harness-claude .
#
# Stage 1 installs from the lockfile, builds dist/ and prunes to
# production deps; stage 2 is the slim node image carrying dist/,
# node_modules and package.json under /app. It bakes in no credentials:
# the launch environment (HUDDLE_HUB_ADDR, hub token, launch id) arrives
# as container env at launch.

FROM node:22.23.4-bookworm AS build
# corepack reads the pinned pnpm from harnesses/claude/package.json's packageManager.
ENV COREPACK_ENABLE_DOWNLOAD_PROMPT=0
RUN corepack enable
WORKDIR /src/harnesses/claude
COPY harnesses/claude/package.json harnesses/claude/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY harnesses/claude/ ./
RUN pnpm build
# dist/ carries the compiled *.test.js files (tsconfig includes all of src);
# they import vitest, which the prune removes, so drop them.
RUN find dist -name '*.test.js' -delete
# pnpm installs both linux x64 claude binaries; bookworm is glibc and the
# SDK tries the glibc package first, so the musl one (about 314MB) is dead.
RUN pnpm prune --prod \
 && rm -rf node_modules/.pnpm/@anthropic-ai+claude-agent-sdk-linux-x64-musl@*

FROM node:22.23.4-bookworm-slim AS runtime
# git, for the worktree a dispatched child works in (IMM-2656), and curl with
# ca-certificates, which agents reach for first (IMM-2901; curl only recommends
# the CA bundle). Nothing else: no recommends, the apt lists
# are dropped in the same layer, and the build fails if curl is not on PATH.
RUN apt-get update \
 && apt-get install -y --no-install-recommends git curl ca-certificates \
 && rm -rf /var/lib/apt/lists/* \
 && curl --version
COPY --from=build /src/harnesses/claude/dist /app/dist
COPY --from=build /src/harnesses/claude/node_modules /app/node_modules
COPY --from=build /src/harnesses/claude/package.json /app/package.json
# The agent docs (agentdocs/pages, IMM-2766), read by the agent's Read tool
# from the system prompt's block.
COPY agentdocs/pages/ /usr/share/huddle/agent-docs/
# The harness user (uid 10001, gid 10001). The container runs with a
# read-only root filesystem and only /workspace, /sessions and /tmp
# writable, so nothing writes under /app at runtime.
RUN groupadd --gid 10001 harness \
 && useradd --uid 10001 --gid 10001 --no-create-home --shell /usr/sbin/nologin harness \
 && mkdir -p /sessions/home \
 && chown -R 10001:10001 /sessions
ENV NODE_ENV=production CLAUDE_CONFIG_DIR=/sessions HOME=/sessions/home
WORKDIR /workspace
USER 10001:10001
ENTRYPOINT ["node", "/app/dist/main.js"]
