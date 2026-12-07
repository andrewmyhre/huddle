# The huddle-go harness CLI image (IMM-3086, epic IMM-3084): the harness as a
# self-contained tree under /harness, in an image whose only job is to be the
# source of an init container. It copies /harness into an emptyDir that the
# toolbox container mounts read-only:
#
#   initContainers:
#     - name: harness-cli
#       image: <registry>/huddle-go-harness-cli@sha256:...
#       command: ["cp", "-a", "/harness/.", "/mnt/harness/"]
#       volumeMounts: [{name: harness, mountPath: /mnt/harness}]
#   containers: [{ volumeMounts: [{name: harness, mountPath: /harness, readOnly: true}] }]
#
# Built by the build-harness-cli step in .woodpecker.yml on every push to main,
# and locally from the repository root with:
#
#   docker build -f deploy/harness-cli.Dockerfile -t huddle-go-harness-cli .
#
# Layout, all root-owned (docs/design/harness-cli.md):
#   /harness/huddle-harness   the entry: a small sh launcher that execs bin/node
#   /harness/bin/node         the node the harness is tested on (22.23.4, glibc)
#   /harness/lib/main.mjs     the bundled harness
#   /harness/claude           the SDK's glibc native binary (HUDDLE_CLAUDE_CLI)
#   /harness/agent-docs/      agentdocs/pages, as /usr/share/huddle/agent-docs
#                             is in the stock image
# The toolbox needs only glibc, libstdc++6 and libgcc-s1 (node's own needs) and
# /bin/sh for the launcher.

FROM node:22.23.4-bookworm@sha256:7702d8aa4d5910871692af4480eb3ba86f23047a6417a44d857d06c95d060d3f AS build
# Bun is only the bundler here (the tarball ships Node, not Bun). esbuild would
# avoid a download, but it is not in the harness lockfile (vitest brings rolldown
# instead), so Bun stays, pinned by version and checked against the sha256 of
# bun-linux-x64.zip from the release's SHASUMS256.txt.
ARG BUN_VERSION=1.4.5
ARG BUN_SHA256=94559b3b528995a49452f9f2404cec74f2efd7d06e0a000a8cd214b02c3666eb
ENV COREPACK_ENABLE_DOWNLOAD_PROMPT=0
RUN corepack enable \
 && curl -fsSL -o /tmp/bun.zip "https://github.com/oven-sh/bun/releases/download/bun-v${BUN_VERSION}/bun-linux-x64.zip" \
 && echo "${BUN_SHA256}  /tmp/bun.zip" | sha256sum -c - \
 && unzip -q /tmp/bun.zip -d /opt \
 && ln -s /opt/bun-linux-x64/bun /usr/local/bin/bun \
 && rm /tmp/bun.zip
WORKDIR /src/harnesses/claude
COPY harnesses/claude/package.json harnesses/claude/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY harnesses/claude/ ./
# Writes /harness/huddle-harness, bin/node, lib/main.mjs and /harness/claude
# (the SDK's glibc native binary; the musl one is never copied), then runs
# `huddle-harness --version` as a smoke test, so a broken tree fails the build.
RUN scripts/package-cli.sh tarball /harness
COPY agentdocs/pages/ /harness/agent-docs/
# Nothing may be writable by anyone but root, and the files must be readable
# and (for the binaries) executable by the toolbox's user, whoever that is.
RUN chown -R 0:0 /harness && chmod -R go-w,a+rX /harness

# busybox (glibc build) rather than scratch: the init container needs `cp -a`
# (and sh), which scratch lacks. The glibc variant is a dynamically linked
# busybox that also ships /bin/cp, about 4 MiB; a static or musl busybox would
# also work, but this keeps the image to one pinned upstream with no extra build.
FROM busybox:1.37-glibc@sha256:42a9ff19af33811ee466b24c66384461d37c32dcc28d1d27d49b8aca816bd5ee
COPY --from=build --chown=0:0 /harness /harness
