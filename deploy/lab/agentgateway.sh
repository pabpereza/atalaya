#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Installs agentgateway with its own controller and CRDs into the current
# kubectl context: the Gateway API CRDs, agentgateway's CRDs and its controller.
# Idempotent: running it again upgrades in place or does nothing.
#
#   export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
#   deploy/lab/agentgateway.sh
#
# It installs no Gateway: the Atalaya operator creates the platform's Gateway, its
# token validation and one route per Connector and ModelProvider (internal/gateway).
set -euo pipefail

AGENTGATEWAY_VERSION=${AGENTGATEWAY_VERSION:-v1.7.0}
GATEWAY_API_VERSION=${GATEWAY_API_VERSION:-v1.7.0}   # the version agentgateway v1.7.0 is built against
NAMESPACE=${AGENTGATEWAY_NAMESPACE:-agentgateway-system}
CHARTS=oci://cr.agentgateway.dev/charts

echo "== Gateway API $GATEWAY_API_VERSION (standard channel)"
kubectl apply --server-side -f \
  "https://github.com/kubernetes-sigs/gateway-api/releases/download/${GATEWAY_API_VERSION}/standard-install.yaml" >/dev/null
kubectl wait --for=condition=Established --timeout=60s \
  crd/gateways.gateway.networking.k8s.io crd/httproutes.gateway.networking.k8s.io >/dev/null

echo "== agentgateway $AGENTGATEWAY_VERSION CRDs"
helm upgrade --install agentgateway-crds "$CHARTS/agentgateway-crds" --version "$AGENTGATEWAY_VERSION" \
  --namespace "$NAMESPACE" --create-namespace --wait >/dev/null
kubectl wait --for=condition=Established --timeout=60s \
  crd/agentgatewaybackends.agentgateway.dev crd/agentgatewaypolicies.agentgateway.dev >/dev/null

echo "== agentgateway $AGENTGATEWAY_VERSION controller"
# Not used by Atalaya: the Istio integration (no mesh in the lab) and the model catalog API.
helm upgrade --install agentgateway "$CHARTS/agentgateway" --version "$AGENTGATEWAY_VERSION" \
  --namespace "$NAMESPACE" \
  --set istio.enabled=false \
  --set agentgatewayModels.enabled=false \
  --wait --timeout 5m >/dev/null
kubectl -n "$NAMESPACE" rollout status deploy/agentgateway --timeout=180s
kubectl wait --for=condition=Accepted --timeout=60s gatewayclass/agentgateway

echo "agentgateway $AGENTGATEWAY_VERSION ready (GatewayClass: agentgateway)."
