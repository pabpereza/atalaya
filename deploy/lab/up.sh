#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Creates or starts the lab VM and installs the cluster add-ons Atalaya needs.
# Usage: deploy/lab/up.sh        Then: export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
set -euo pipefail

NAME=atalaya-lab
DIR=$(cd "$(dirname "$0")" && pwd)
KUBECONFIG_OUT=$HOME/.kube/atalaya-lab.yaml
CILIUM_VERSION=1.20.4
AGENT_SANDBOX_VERSION=v1.0.10

if ! limactl list -q | grep -qx "$NAME"; then
  limactl create --name "$NAME" --tty=false "$DIR/lima.yaml"
fi
limactl start "$NAME" --tty=false

mkdir -p "$(dirname "$KUBECONFIG_OUT")"
cp "$(limactl list "$NAME" --format '{{.Dir}}')/copied-from-guest/kubeconfig.yaml" "$KUBECONFIG_OUT"
sed -i '' -e 's/: default$/: atalaya-lab/' "$KUBECONFIG_OUT"
chmod 600 "$KUBECONFIG_OUT"
export KUBECONFIG=$KUBECONFIG_OUT

# Cilium as the CNI (network policies, FQDN rules and Hubble for the Cilium provider).
if ! kubectl -n kube-system get ds cilium >/dev/null 2>&1; then
  # Without kube-proxy, Cilium reaches the API server directly (the VM is the only node).
  # socketLB.hostNamespaceOnly: gVisor (and Kata) pods have their own network stack, which the
  # socket-level load balancer never sees, so their traffic to ClusterIPs must be translated
  # per packet. Without it a gVisor pod cannot reach any Service.
  cilium install --version "$CILIUM_VERSION" --set ipam.mode=kubernetes \
    --set kubeProxyReplacement=true --set k8sServiceHost=127.0.0.1 --set k8sServicePort=6443 \
    --set socketLB.hostNamespaceOnly=true
elif [ "$(kubectl -n kube-system get cm cilium-config -o jsonpath='{.data.bpf-lb-sock-hostns-only}')" != "true" ]; then
  cilium config set bpf-lb-sock-hostns-only true   # labs created before this setting was added
fi
cilium status --wait --wait-duration 5m >/dev/null
cilium hubble enable >/dev/null 2>&1 || true

# RuntimeClasses for the isolation levels (userspace-kernel and microvm).
kubectl apply -f - <<'YAML'
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata:
  name: gvisor
handler: runsc
YAML

# agent-sandbox with its extensions.
kubectl apply --server-side -f "https://github.com/kubernetes-sigs/agent-sandbox/releases/download/${AGENT_SANDBOX_VERSION}/sandbox-with-extensions.yaml" >/dev/null
kubectl -n agent-sandbox-system rollout status deploy/agent-sandbox-controller --timeout=180s

echo "Lab ready. export KUBECONFIG=$KUBECONFIG_OUT"
