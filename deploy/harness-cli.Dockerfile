# DRAFT (IMM-3085 spike, epic IMM-3084). Not built by CI and not used by any
# deploy: production still builds deploy/harness-claude.Dockerfile.
#
# Builds the harness as a self-contained CLI and leaves it in a minimal image
# whose only job is to be the source of an init container, which copies
# /harness into an emptyDir that the sandbox container mounts read-only:
#
#   initContainers:
#     - name: harness-cli
#       image: <registry>/huddle-go-harness-cli:<tag>
#       command: ["cp", "-a", "/harness/.", "/mnt/harness/"]
#       volumeMounts: [{name: harness, mountPath: /mnt/harness}]
#   containers: [{ volumeMounts: [{name: harness, mountPath: /harness, readOnly: true}] }]
#
# Build from the repository root:
#   docker build -f deploy/harness-cli.Dockerfile -t huddle-go-harness-cli .
#
# VARIANT is the packaging approach, see docs/design/harness-cli.md:
# tarball (own node + bundled JS, the recommendation), sea, or bun.

FROM node:22.23.4-bookworm AS build
ARG VARIANT=tarball
ARG BUN_VERSION=1.4.5
# TODO(DRAFT): the Bun download below is not checksum-verified. Bun is only the
# bundler here (the tarball variant ships Node), so replace it with esbuild, or
# add a pinned sha256 and `sha256sum -c`, before this is built for real.
ENV COREPACK_ENABLE_DOWNLOAD_PROMPT=0
RUN corepack enable \
 && curl -fsSL -o /tmp/bun.zip "https://github.com/oven-sh/bun/releases/download/bun-v${BUN_VERSION}/bun-linux-x64.zip" \
 && unzip -q /tmp/bun.zip -d /opt \
 && ln -s /opt/bun-linux-x64/bun /usr/local/bin/bun \
 && rm /tmp/bun.zip
WORKDIR /src/harnesses/claude
COPY harnesses/claude/package.json harnesses/claude/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY harnesses/claude/ ./
# Writes /harness/huddle-harness, /harness/claude (the SDK's glibc native
# binary; the musl one is never copied) and, for tarball, bin/node and lib/main.mjs.
RUN scripts/package-cli.sh "$VARIANT" /harness

# busybox (glibc build) rather than scratch: the init container needs `cp`.
# TODO(DRAFT, MUST FIX BEFORE ANY REAL USE): pin busybox by digest
# (busybox:1.37-glibc@sha256:...) like the other images. A tag is mutable and
# this image's contents run in every sandbox.
FROM busybox:1.37-glibc
COPY --from=build /harness /harness
