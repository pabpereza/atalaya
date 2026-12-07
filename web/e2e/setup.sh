#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Creates (or removes, with "down") what the browser checks need in the lab, in the current
# kubectl context: the namespace console-demo with the reference agent and its test services.
# Idempotent. The console test users come with the lab (deploy/lab/headlamp/viewer.yaml).
#
#   web/e2e/setup.sh          # create and wait
#   web/e2e/setup.sh down     # remove
set -euo pipefail
cd "$(dirname "$0")"

NS=console-demo
PLATFORM_NS=${PLATFORM_NS:-atalaya-system}
ISOLATION=${ISOLATION:-userspace-kernel}

if [ "${1:-}" = down ]; then
  kubectl delete connector/demo-ops connectorgrant/demo-ops modelprovider/demo-llm --ignore-not-found --wait=false
  kubectl -n "$PLATFORM_NS" delete secret console-demo-mcp-credential console-demo-llm-key --ignore-not-found
  kubectl delete namespace "$NS" --ignore-not-found --wait=false
  exit 0
fi

random() { LC_ALL=C tr -dc 'a-z0-9' </dev/urandom | head -c 24 || true; }
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
# Random credentials, known to the gateway (platform namespace) and to the test services only.
credential() { # platform secret, namespace secret, key
  kubectl -n "$PLATFORM_NS" get secret "$1" >/dev/null 2>&1 && return
  local value
  value="canary-console-$(random)"
  kubectl -n "$PLATFORM_NS" create secret generic "$1" --from-literal="$3=$value" >/dev/null
  kubectl -n "$NS" create secret generic "$2" --from-literal="$3=$value" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
}
credential console-demo-mcp-credential mcp-credential token
credential console-demo-llm-key llm-key apiKey

sed "s/\${ISOLATION}/$ISOLATION/" manifests.yaml | kubectl apply -f - >/dev/null

kubectl -n "$NS" rollout status deploy/mcp --timeout=120s >/dev/null
kubectl -n "$NS" rollout status deploy/llm --timeout=120s >/dev/null
kubectl wait connector/demo-ops connectorgrant/demo-ops modelprovider/demo-llm --for=condition=Ready --timeout=90s >/dev/null
kubectl -n "$NS" wait agent/reference agent/reference-llm --for=condition=Ready --timeout=120s >/dev/null
kubectl wait apiservice/v1alpha1.console.atalaya.dev --for=condition=Available --timeout=60s >/dev/null
kubectl -n "$NS" get agent
