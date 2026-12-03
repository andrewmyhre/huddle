# Media sandbox: the stock Claude harness plus audio, video and image tools
# (ffmpeg, sox, ImageMagick, mediainfo, exiftool, flac, lame, opus,
# chromaprint), music tagging (beets, mutagen) and the basics (git, curl,
# jq, Python with uv, kubectl for the media namespace).
#
#   docker/build.sh media
#
# Keeps the harness contract in docker/README.md. Service API keys (Tv,
# Movies, Lidarr, Jellyfin) come from project secrets, never the image; the
# services themselves are reached through the project's Network tab.
ARG HARNESS_IMAGE
FROM ${HARNESS_IMAGE}

USER root
ARG DEBIAN_FRONTEND=noninteractive

RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates curl wget git openssh-client make \
      python3 python3-venv jq ripgrep tree file less procps unzip xz-utils \
      sqlite3 dnsutils netcat-openbsd \
      ffmpeg sox libsox-fmt-all imagemagick mediainfo libimage-exiftool-perl \
      flac lame opus-tools vorbis-tools mkvtoolnix libchromaprint-tools \
      gifsicle webp \
 && rm -rf /var/lib/apt/lists/*

WORKDIR /tmp/dl

ARG UV_VERSION=0.13.9
RUN curl -fsSLO "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-x86_64-unknown-linux-gnu.tar.gz" \
 && curl -fsSLO "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-x86_64-unknown-linux-gnu.tar.gz.sha256" \
 && sha256sum -c uv-x86_64-unknown-linux-gnu.tar.gz.sha256 \
 && tar -xzf uv-*.tar.gz && install -m 0755 uv-x86_64-unknown-linux-gnu/uv uv-x86_64-unknown-linux-gnu/uvx /usr/local/bin/ \
 && rm -rf /tmp/dl/*

# Python tools and libraries in one shared, read-only venv on PATH: beets
# (music library), yt-dlp, and the libraries the media scripts use.
RUN uv venv /opt/media-venv \
 && VIRTUAL_ENV=/opt/media-venv uv pip install --no-cache \
      beets pyacoustid mutagen requests pillow pyyaml yt-dlp \
 && chmod -R a+rX /opt/media-venv

ARG KUBECTL_VERSION=v1.37.1
RUN curl -fsSLO "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/amd64/kubectl" \
 && echo "$(curl -fsSL https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/amd64/kubectl.sha256)  kubectl" | sha256sum -c - \
 && install -m 0755 kubectl /usr/local/bin/ && rm -f /tmp/dl/*

# beets keeps its config and library database under $HOME (persistent).
ENV PATH=/opt/media-venv/bin:/sessions/home/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    BEETSDIR=/sessions/home/.config/beets

RUN ffmpeg -version && sox --version && convert -version \
 && mediainfo --version && exiftool -ver && fpcalc -version && BEETSDIR=/tmp/beets beet version \
 && yt-dlp --version && python3 -c 'import mutagen, requests, PIL, yaml' && kubectl version --client

WORKDIR /workspace
USER 10001:10001
