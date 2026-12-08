#!/bin/sh
# IMM-3121: install both charts into an empty kind cluster, in the order an
# installer uses (huddle-platform, then huddle), and fail unless the API
# server admits every object. It is the install check IMM-3118 asked for.
#
# The pods are not required to run: the Secrets the charts name
# (dev-services and the rest) are SealedSecrets an installer applies, the
# digests below are fake, and nothing here can pull an image. So `helm
# install` runs without --wait, and what is checked is that every object,
# the ValidatingAdmissionPolicies and bindings included, was admitted and
# that the workloads exist. The addresses are the documentation range.
#
# Run from the repository root, with kubectl pointing at the kind cluster.
set -eu

CILIUM_CRD="${CILIUM_CRD:-https://raw.githubusercontent.com/cilium/cilium/v1.17.4/pkg/k8s/apis/cilium.io/client/crds/v2/ciliumnetworkpolicies.yaml}"
D=sha256:0000000000000000000000000000000000000000000000000000000000000000

# huddle-platform renders one CiliumNetworkPolicy (agents-apiserver-cnp.yaml)
# and has no switch to drop it, so the cluster gets that one CRD, pinned.
kubectl apply -f "$CILIUM_CRD"
# `kubectl wait` errors while a new CRD has no status.conditions yet, so retry.
i=0
until kubectl wait --for=condition=Established crd/ciliumnetworkpolicies.cilium.io --timeout=60s; do
  i=$((i + 1))
  [ "$i" -lt 10 ] || { echo "ci-kind-install: the CRD never became Established" >&2; exit 1; }
  sleep 3
done

helm install huddle-platform charts/huddle-platform -f charts/huddle-platform/values-dev.yaml

helm install huddle charts/huddle -n huddle-go-dev -f charts/huddle/values-dev.yaml \
  --set registry=192.168.77.10:30500 \
  --set hostIP=192.168.77.10 \
  --set providerIP=192.168.77.11 \
  --set 'nodeCIDRs={192.168.77.10/32}' \
  --set adminSub=ci-admin \
  --set 'attachmentOrigins={https://attachments.example.com}' \
  --set api.image.digest=$D --set ui.image.digest=$D \
  --set harnessClaude.image.digest=$D --set harnessCli.image.digest=$D \
  --set filesBroker.image.digest=$D \
  --set 'catalogImages[0].digest='$D --set 'catalogImages[1].digest='$D \
  --set 'catalogImages[2].digest='$D --set 'catalogImages[3].digest='$D

kubectl -n huddle-go-dev get deploy,ingress,service
kubectl -n huddle-go-agents get deploy,service
kubectl -n huddle-go-dev get deploy huddle-go-api huddle-go-ui postgres redis
kubectl -n huddle-go-agents get deploy huddle-files
echo "ci-kind-install: both charts installed; every object was admitted"
