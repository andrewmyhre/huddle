# Ops sandbox: the stock Claude harness plus cluster and infrastructure
# tools (kubectl, helm, kustomize, k9s, argocd, flux, sops, age, kubeseal,
# terraform, AWS CLI, gh) and the basics (git, curl, jq, yq, Python with uv).
#
#   docker/build.sh ops
#
# Keeps the harness contract in docker/README.md. A kubeconfig or cloud
# keys come from project secrets, never the image: for example a secret
# KUBECONFIG_DATA the agent writes to $HOME/.kube/config, scoped to a
# ServiceAccount that can only touch what the project should.
ARG HARNESS_IMAGE
FROM ${HARNESS_IMAGE}

USER root
ARG DEBIAN_FRONTEND=noninteractive

RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates curl wget gnupg git openssh-client make \
      python3 python3-venv jq ripgrep tree file less procps \
      unzip xz-utils dnsutils iputils-ping netcat-openbsd \
      postgresql-client \
 && rm -rf /var/lib/apt/lists/*

WORKDIR /tmp/dl

# Each tool is pinned and checked against its release's checksum file.
ARG KUBECTL_VERSION=v1.37.1
RUN curl -fsSLO "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/amd64/kubectl" \
 && echo "$(curl -fsSL https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/amd64/kubectl.sha256)  kubectl" | sha256sum -c - \
 && install -m 0755 kubectl /usr/local/bin/ && rm -f /tmp/dl/*

ARG HELM_VERSION=v4.3.2
RUN curl -fsSLO "https://get.helm.sh/helm-${HELM_VERSION}-linux-amd64.tar.gz" \
 && echo "$(curl -fsSL https://get.helm.sh/helm-${HELM_VERSION}-linux-amd64.tar.gz.sha256sum | cut -d' ' -f1)  helm-${HELM_VERSION}-linux-amd64.tar.gz" | sha256sum -c - \
 && tar -xzf helm-*.tar.gz && install -m 0755 linux-amd64/helm /usr/local/bin/ && rm -rf /tmp/dl/*

ARG KUSTOMIZE_VERSION=v5.8.3
RUN curl -fsSLO "https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize%2F${KUSTOMIZE_VERSION}/kustomize_${KUSTOMIZE_VERSION}_linux_amd64.tar.gz" \
 && curl -fsSL "https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize%2F${KUSTOMIZE_VERSION}/checksums.txt" | grep " kustomize_${KUSTOMIZE_VERSION}_linux_amd64.tar.gz\$" | sha256sum -c - \
 && tar -xzf kustomize_*.tar.gz && install -m 0755 kustomize /usr/local/bin/ && rm -rf /tmp/dl/*

ARG K9S_VERSION=v0.51.0
RUN curl -fsSLO "https://github.com/derailed/k9s/releases/download/${K9S_VERSION}/k9s_Linux_amd64.tar.gz" \
 && curl -fsSL "https://github.com/derailed/k9s/releases/download/${K9S_VERSION}/checksums.sha256" | grep " k9s_Linux_amd64.tar.gz\$" | sha256sum -c - \
 && tar -xzf k9s_Linux_amd64.tar.gz k9s && install -m 0755 k9s /usr/local/bin/ && rm -rf /tmp/dl/*

ARG ARGOCD_VERSION=v3.6.2
RUN curl -fsSLO "https://github.com/argoproj/argo-cd/releases/download/${ARGOCD_VERSION}/argocd-linux-amd64" \
 && curl -fsSL "https://github.com/argoproj/argo-cd/releases/download/${ARGOCD_VERSION}/cli_checksums.txt" | grep " argocd-linux-amd64\$" | sha256sum -c - \
 && install -m 0755 argocd-linux-amd64 /usr/local/bin/argocd && rm -f /tmp/dl/*

ARG FLUX_VERSION=2.10.0
RUN curl -fsSLO "https://github.com/fluxcd/flux2/releases/download/v${FLUX_VERSION}/flux_${FLUX_VERSION}_linux_amd64.tar.gz" \
 && curl -fsSL "https://github.com/fluxcd/flux2/releases/download/v${FLUX_VERSION}/flux_${FLUX_VERSION}_checksums.txt" | grep " flux_${FLUX_VERSION}_linux_amd64.tar.gz\$" | sha256sum -c - \
 && tar -xzf flux_*.tar.gz && install -m 0755 flux /usr/local/bin/ && rm -rf /tmp/dl/*

ARG SOPS_VERSION=v3.13.3
RUN curl -fsSLO "https://github.com/getsops/sops/releases/download/${SOPS_VERSION}/sops-${SOPS_VERSION}.linux.amd64" \
 && curl -fsSL "https://github.com/getsops/sops/releases/download/${SOPS_VERSION}/sops-${SOPS_VERSION}.checksums.txt" | grep " sops-${SOPS_VERSION}.linux.amd64\$" | sha256sum -c - \
 && install -m 0755 "sops-${SOPS_VERSION}.linux.amd64" /usr/local/bin/sops && rm -f /tmp/dl/*

# age publishes no checksum file; the pinned version and TLS are the check.
ARG AGE_VERSION=v1.3.2
RUN curl -fsSL "https://github.com/FiloSottile/age/releases/download/${AGE_VERSION}/age-${AGE_VERSION}-linux-amd64.tar.gz" | tar -xz \
 && install -m 0755 age/age age/age-keygen /usr/local/bin/ && rm -rf /tmp/dl/*

ARG KUBESEAL_VERSION=0.41.2
RUN curl -fsSLO "https://github.com/bitnami-labs/sealed-secrets/releases/download/v${KUBESEAL_VERSION}/kubeseal-${KUBESEAL_VERSION}-linux-amd64.tar.gz" \
 && curl -fsSL "https://github.com/bitnami-labs/sealed-secrets/releases/download/v${KUBESEAL_VERSION}/sealed-secrets_${KUBESEAL_VERSION}_checksums.txt" | grep " kubeseal-${KUBESEAL_VERSION}-linux-amd64.tar.gz\$" | sha256sum -c - \
 && tar -xzf kubeseal-*.tar.gz kubeseal && install -m 0755 kubeseal /usr/local/bin/ && rm -rf /tmp/dl/*

ARG TERRAFORM_VERSION=1.17.2
RUN curl -fsSLO "https://releases.hashicorp.com/terraform/${TERRAFORM_VERSION}/terraform_${TERRAFORM_VERSION}_linux_amd64.zip" \
 && curl -fsSL "https://releases.hashicorp.com/terraform/${TERRAFORM_VERSION}/terraform_${TERRAFORM_VERSION}_SHA256SUMS" | grep " terraform_${TERRAFORM_VERSION}_linux_amd64.zip\$" | sha256sum -c - \
 && unzip -q terraform_*.zip terraform && install -m 0755 terraform /usr/local/bin/ && rm -rf /tmp/dl/*

ARG GH_VERSION=2.105.0
RUN curl -fsSLO "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_amd64.tar.gz" \
 && curl -fsSL "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_checksums.txt" | grep " gh_${GH_VERSION}_linux_amd64.tar.gz\$" | sha256sum -c - \
 && tar -xzf gh_*.tar.gz && install -m 0755 "gh_${GH_VERSION}_linux_amd64/bin/gh" /usr/local/bin/ && rm -rf /tmp/dl/*

# AWS CLI v2 (PGP-signed, not checksummed; pinned version and TLS).
ARG AWSCLI_VERSION=2.41.2
RUN curl -fsSL -o awscli.zip "https://awscli.amazonaws.com/awscli-exe-linux-x86_64-${AWSCLI_VERSION}.zip" \
 && unzip -q awscli.zip && ./aws/install --install-dir /usr/local/aws-cli --bin-dir /usr/local/bin \
 && rm -rf /tmp/dl/*

# uv and yq (yq as a Python tool so it shares jq's syntax).
ARG UV_VERSION=0.13.9
RUN curl -fsSLO "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-x86_64-unknown-linux-gnu.tar.gz" \
 && curl -fsSLO "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-x86_64-unknown-linux-gnu.tar.gz.sha256" \
 && sha256sum -c uv-x86_64-unknown-linux-gnu.tar.gz.sha256 \
 && tar -xzf uv-*.tar.gz && install -m 0755 uv-x86_64-unknown-linux-gnu/uv uv-x86_64-unknown-linux-gnu/uvx /usr/local/bin/ \
 && UV_TOOL_DIR=/opt/uv-tools UV_TOOL_BIN_DIR=/usr/local/bin uv tool install yq \
 && chmod -R a+rX /opt/uv-tools && rm -rf /tmp/dl/* /root/.cache

ENV PATH=/sessions/home/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

RUN kubectl version --client && helm version --short && kustomize version \
 && k9s version --short && argocd version --client --short && flux --version \
 && sops --version && age --version && kubeseal --version && terraform version \
 && gh --version && aws --version && yq --version && git --version

WORKDIR /workspace
USER 10001:10001
