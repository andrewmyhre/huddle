# Coding sandbox: the stock Claude harness plus a general toolchain for
# writing code and running tests (git, Go, Python with uv, Node and
# TypeScript, build tools, AWS CLI, kubectl, helm, gh, database clients).
#
# Build it on top of a stock harness image, pinned by digest:
#   docker/build.sh coding <stock harness image@sha256:...>
#
# The harness contract this file must keep (docker/README.md):
#   - FROM a stock harness image, never another base;
#   - no ENTRYPOINT or CMD (the stock image's entrypoint runs the harness);
#   - end as USER 10001:10001 with WORKDIR /workspace;
#   - write nothing the agent needs at runtime outside /workspace,
#     /sessions and /tmp: the pod's root filesystem is read-only.
# Credentials (AWS keys, a kubeconfig, a GitHub token) are never baked in:
# add them as project secrets, which reach the agent as env vars.
#
# The first stage, cline-tools (IMM-2856), is the issue-flow scripts: the
# pinned cline CLI plus the scripts in flow/ on PATH, with the few tools they
# call. It is a stage of its own so CI builds just it (the check-coding-image
# step) on a stand-in base, without the toolchain downloads below. The final
# stage starts FROM it, so the image still derives from the stock harness.
ARG HARNESS_IMAGE
FROM ${HARNESS_IMAGE} AS cline-tools

USER root
ARG DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl git jq python3 procps \
 && rm -rf /var/lib/apt/lists/*

# The cline CLI, pinned with its whole dependency tree: cline-tools/package.json
# names the version and package-lock.json fixes every transitive package, so a
# rebuild pulls the same code. Installed under /opt (read-only at runtime); its
# state goes to $FLOW_HOME (~/.cline under HOME=/sessions/home) and the per-run
# --data-dir the scripts make. Its provider config is written at run time from
# env by flow-config, so nothing secret or per-install is baked in.
COPY cline-tools/ /opt/cline-tools/
RUN cd /opt/cline-tools && npm ci --omit=dev --no-fund --no-audit \
 && ln -s /opt/cline-tools/node_modules/cline/bin/cline /usr/local/bin/cline \
 && chmod -R a+rX /opt/cline-tools \
 && npm cache clean --force

# The scripts (docker/coding/flow/, tests in docker/coding/cline-check.sh). The
# directory is also FLOW_SCRIPTS' default: each script finds its siblings next
# to itself. The old cline-* command names stay as symlinks for one release
# (IMM-2884); /opt/huddle-cline is a compatibility link to the same directory.
COPY flow/ /opt/huddle-flow/
RUN chmod -R a+rX /opt/huddle-flow \
 && for f in /opt/huddle-flow/*; do ln -s "$f" "/usr/local/bin/$(basename "$f")"; done \
 && ln -s /opt/huddle-flow /opt/huddle-cline \
 && for old in cline-flow:issue-flow cline-issue:flow-issue cline-review:flow-review cline-fix:flow-fix cline-ci:flow-ci cline-merge:flow-merge cline-split:flow-split cline-autocheck:flow-autocheck cline-config:flow-config cline-excerpt:flow-excerpt cline-progress:flow-progress cline-stream:flow-stream cline-status-hook:flow-status-hook cline-watchdog:flow-watchdog cline-git-auth:flow-git-auth; do ln -s "${old#*:}" "/usr/local/bin/${old%%:*}"; done \
 && cline --version \
 && ! flow-config --print >/dev/null 2>&1 \
 && FLOW_MODEL_URL=http://llama-swap.invalid:9100/v1 flow-config --print >/dev/null \
 && issue-flow </dev/null 2>&1 | grep -q 'usage: issue-flow' \
 && cline-flow </dev/null 2>&1 | grep -q 'usage: issue-flow'

FROM cline-tools

USER root
ARG DEBIAN_FRONTEND=noninteractive

# Distribution packages: version control, build tools, Python, shells and
# the usual command-line helpers, plus database clients.
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates curl wget gnupg \
      git git-lfs openssh-client \
      build-essential pkg-config make cmake \
      python3 python3-dev python3-pip python3-venv \
      jq ripgrep fd-find tree file less procps psmisc lsof \
      unzip zip xz-utils bzip2 \
      sqlite3 postgresql-client default-mysql-client redis-tools \
      dnsutils iputils-ping netcat-openbsd \
      vim-tiny nano \
 && ln -s /usr/bin/fdfind /usr/local/bin/fd \
 && rm -rf /var/lib/apt/lists/*

# Go, from the official tarball, checksum-verified.
ARG GO_VERSION=1.27.4
ARG GO_SHA256=7226736c2339719cda28fbf3a54d71aa63bcefe376e98cef00034268dab24840
RUN curl -fsSL -o /tmp/go.tgz "https://go.dev/dl/go${GO_VERSION}.linux-amd64.tar.gz" \
 && echo "${GO_SHA256}  /tmp/go.tgz" | sha256sum -c - \
 && tar -C /usr/local -xzf /tmp/go.tgz \
 && rm /tmp/go.tgz

# uv (Python packages and virtual environments; system pip is
# externally managed on Debian, so agents use uv or a venv).
ARG UV_VERSION=0.13.9
RUN cd /tmp \
 && curl -fsSLO "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-x86_64-unknown-linux-gnu.tar.gz" \
 && curl -fsSLO "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-x86_64-unknown-linux-gnu.tar.gz.sha256" \
 && sha256sum -c uv-x86_64-unknown-linux-gnu.tar.gz.sha256 \
 && tar -xzf uv-x86_64-unknown-linux-gnu.tar.gz \
 && install -m 0755 uv-x86_64-unknown-linux-gnu/uv uv-x86_64-unknown-linux-gnu/uvx /usr/local/bin/ \
 && rm -rf /tmp/uv-*

# kubectl, checksum-verified. Match the cluster's minor version.
ARG KUBECTL_VERSION=v1.37.1
RUN cd /tmp \
 && curl -fsSLO "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/amd64/kubectl" \
 && echo "$(curl -fsSL https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/amd64/kubectl.sha256)  kubectl" | sha256sum -c - \
 && install -m 0755 kubectl /usr/local/bin/kubectl \
 && rm kubectl

# helm, checksum-verified.
ARG HELM_VERSION=v4.3.2
RUN cd /tmp \
 && curl -fsSLO "https://get.helm.sh/helm-${HELM_VERSION}-linux-amd64.tar.gz" \
 && echo "$(curl -fsSL https://get.helm.sh/helm-${HELM_VERSION}-linux-amd64.tar.gz.sha256sum | cut -d' ' -f1)  helm-${HELM_VERSION}-linux-amd64.tar.gz" | sha256sum -c - \
 && tar -xzf "helm-${HELM_VERSION}-linux-amd64.tar.gz" \
 && install -m 0755 linux-amd64/helm /usr/local/bin/helm \
 && rm -rf /tmp/helm-* /tmp/linux-amd64

# GitHub CLI, checksum-verified.
ARG GH_VERSION=2.105.0
RUN cd /tmp \
 && curl -fsSLO "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_amd64.tar.gz" \
 && curl -fsSL "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_checksums.txt" \
      | grep " gh_${GH_VERSION}_linux_amd64.tar.gz\$" | sha256sum -c - \
 && tar -xzf "gh_${GH_VERSION}_linux_amd64.tar.gz" \
 && install -m 0755 "gh_${GH_VERSION}_linux_amd64/bin/gh" /usr/local/bin/gh \
 && rm -rf /tmp/gh_*

# AWS CLI v2, pinned. AWS publishes a PGP signature rather than a
# checksum; the pinned version and TLS are the check here.
ARG AWSCLI_VERSION=2.41.2
RUN cd /tmp \
 && curl -fsSL -o awscli.zip "https://awscli.amazonaws.com/awscli-exe-linux-x86_64-${AWSCLI_VERSION}.zip" \
 && unzip -q awscli.zip \
 && ./aws/install --install-dir /usr/local/aws-cli --bin-dir /usr/local/bin \
 && rm -rf /tmp/aws /tmp/awscli.zip

# Node is the stock image's own (the harness runs on it). Add pnpm and
# yarn through corepack, prepared at build time into a shared, read-only
# home so nothing is downloaded at runtime, plus TypeScript tooling.
# The pod root is read-only, so the prepared versions live in a read-only seed
# (/opt/corepack-seed) and COREPACK_HOME at runtime is a writable per-project
# path under HOME, which flow_corepack_home (flow-git-auth) fills from the seed.
# PNPM_REPO_VERSION is the pnpm huddle-go's ui/package.json `packageManager`
# pins; cline-check.sh fails if the two drift. A repo that pins another version
# downloads it into the writable home.
ARG PNPM_VERSION=12.21.0
ARG PNPM_REPO_VERSION=9.15.9
ARG TYPESCRIPT_VERSION=7.0.2
ENV COREPACK_HOME=/sessions/home/.cache/corepack COREPACK_ENABLE_DOWNLOAD_PROMPT=0
RUN corepack enable \
 && export COREPACK_HOME=/opt/corepack-seed \
 && corepack prepare "pnpm@${PNPM_REPO_VERSION}" \
 && corepack prepare "pnpm@${PNPM_VERSION}" --activate \
 && corepack prepare yarn@stable --activate \
 && npm install -g --no-fund --no-audit "typescript@${TYPESCRIPT_VERSION}" tsx \
 && npm cache clean --force \
 && chmod -R a+rX /opt/corepack-seed

# Runtime paths. HOME is /sessions/home (persistent per project), so Go's
# module cache, uv's cache and user npm globals live there and survive
# between conversations. The stock image sets NODE_ENV=production for the
# harness; these keep npm and pnpm installing devDependencies anyway, which
# tests need.
ENV GOPATH=/sessions/home/go \
    GOTOOLCHAIN=local \
    NPM_CONFIG_PREFIX=/sessions/home/.npm-global \
    npm_config_include=dev \
    npm_config_production=false \
    PATH=/sessions/home/go/bin:/sessions/home/.npm-global/bin:/sessions/home/.local/bin:/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

# Smoke check at build time: every tool runs.
RUN git --version && go version && python3 --version && uv --version \
 && node --version && pnpm --version && tsc --version \
 && kubectl version --client && helm version --short && gh --version \
 && aws --version && psql --version && rg --version >/dev/null

WORKDIR /workspace
USER 10001:10001
