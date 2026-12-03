# Browser sandbox: the stock Claude harness plus Playwright (Node and Python
# bindings), Chromium with its system libraries, Noto fonts (CJK and emoji),
# the basics (git, curl, jq, Python with uv), and the `browse` CLI that an
# agent uses to read web pages the way a person would.
#
#   docker/build.sh browser
#
# Keeps the harness contract in docker/README.md. Out of scope on purpose:
# stealth plugins, fingerprint spoofing and CAPTCHA solving.
ARG HARNESS_IMAGE
FROM ${HARNESS_IMAGE}

USER root
ARG DEBIAN_FRONTEND=noninteractive

RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates curl wget git jq ripgrep tree file less procps unzip xz-utils \
      python3 python3-venv \
      fonts-noto-core fonts-noto-cjk fonts-noto-color-emoji \
 && rm -rf /var/lib/apt/lists/*

WORKDIR /tmp/dl

ARG UV_VERSION=0.13.9
RUN curl -fsSLO "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-x86_64-unknown-linux-gnu.tar.gz" \
 && curl -fsSLO "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-x86_64-unknown-linux-gnu.tar.gz.sha256" \
 && sha256sum -c uv-x86_64-unknown-linux-gnu.tar.gz.sha256 \
 && tar -xzf uv-*.tar.gz && install -m 0755 uv-x86_64-unknown-linux-gnu/uv uv-x86_64-unknown-linux-gnu/uvx /usr/local/bin/ \
 && rm -rf /tmp/dl/*

# The Chromium revision is fixed by the Playwright version: 1.65.1 downloads
# the one it was tested with. Bump both bindings together. Browsers live in
# /opt/ms-playwright, world-readable, so uid 10001 can run them under a
# read-only root.
ARG PLAYWRIGHT_VERSION=1.65.1
ENV PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright

# The browse CLI (Node, playwright-core over CDP) with its pinned dependency.
COPY huddle-browser/ /opt/huddle-browser/
RUN cd /opt/huddle-browser \
 && npm install --no-fund --no-audit --omit=dev "playwright@${PLAYWRIGHT_VERSION}" \
 && npx playwright install-deps chromium \
 && npx playwright install --no-shell chromium \
 && npm cache clean --force \
 && ln -s /opt/huddle-browser/browse /usr/local/bin/browse \
 && rm -rf /var/lib/apt/lists/* /root/.cache /tmp/*

# Python bindings for scripts that want them; same version, same browsers.
RUN uv venv /opt/browser-venv \
 && VIRTUAL_ENV=/opt/browser-venv uv pip install --no-cache "playwright==${PLAYWRIGHT_VERSION}" \
 && chmod -R a+rX /opt/browser-venv /opt/ms-playwright /opt/huddle-browser

COPY smoke/ /opt/huddle-browser/smoke/
# /opt/huddle-browser/browse is the one path the prompt-free permission rules
# match (a PATH lookup could be shadowed by a planted browse in the writable
# /sessions/home/.local/bin). Root-owned, not writable by uid 10001.
RUN chown -R root:root /opt/huddle-browser \
 && chmod -R go-w /opt/huddle-browser \
 && chmod 0755 /opt/huddle-browser /opt/huddle-browser/browse /opt/huddle-browser/smoke/smoke.sh

ENV PATH=/opt/browser-venv/bin:/sessions/home/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

# Smoke check at build time: tools run, then the browse CLI against a local
# fixture (no network, no model). Run it again in the built image as uid 10001
# with a read-only root (see docs in smoke.sh).
RUN git --version && python3 --version && uv --version && node --version \
 && python3 -c 'import playwright' \
 && fc-list | grep -qi 'noto sans cjk' && fc-list | grep -qi 'noto color emoji' \
 && HOME=/tmp/smoke-home /opt/huddle-browser/smoke/smoke.sh \
 && rm -rf /tmp/smoke-home /tmp/*

WORKDIR /workspace
USER 10001:10001
