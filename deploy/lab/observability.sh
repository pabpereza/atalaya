#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Observability stack of the lab: OTel Collector, Prometheus, Tempo, Loki and Grafana, each as
# one small process (observability/stack.yaml). Idempotent: running it again applies changes
# and restarts only what changed its configuration.
#
#   export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
#   deploy/lab/observability.sh
#   kubectl -n atalaya-observability port-forward svc/grafana 3000:3000     # user "admin"
#   kubectl -n atalaya-observability get secret grafana-admin -o jsonpath='{.data.password}' | base64 -d
#
# The platform's components find the collector through the ConfigMap atalaya-telemetry of
# the platform namespace, which this script writes. Without it they run with tracing off.
set -euo pipefail
cd "$(dirname "$0")"

NS=atalaya-observability
PLATFORM_NS=${PLATFORM_NS:-atalaya-system}
random() { LC_ALL=C tr -dc 'a-zA-Z0-9' </dev/urandom | head -c 24 || true; }

kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
if ! kubectl -n "$NS" get secret grafana-admin >/dev/null 2>&1; then
  kubectl -n "$NS" create secret generic grafana-admin --from-literal=password="$(random)" >/dev/null
fi
kubectl -n "$NS" create configmap grafana-dashboards --from-file=observability/atalaya-dashboard.json \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
# The platform's alert rules, for Prometheus (observability/alerts.yaml; their tests: make test-alerts).
kubectl -n "$NS" create configmap prometheus-rules --from-file=observability/alerts.yaml \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null

echo "== stack"
kubectl apply -f observability/stack.yaml >/dev/null
# A changed ConfigMap does not restart its pods: stamp each Deployment with the hash of its
# configuration, so that it restarts when, and only when, the configuration changes.
for name in otel-collector prometheus tempo loki grafana; do
  case $name in
    grafana) maps="grafana-provisioning grafana-dashboards" ;;
    prometheus) maps="prometheus prometheus-rules" ;;
    *) maps=$name ;;
  esac
  hash=$(for m in $maps; do kubectl -n "$NS" get configmap "$m" -o jsonpath='{.data}'; done | shasum -a 256 | cut -c1-16)
  kubectl -n "$NS" patch deployment "$name" --type merge \
    -p "{\"spec\":{\"template\":{\"metadata\":{\"annotations\":{\"atalaya.dev/config-hash\":\"$hash\"}}}}}" >/dev/null
done
for name in loki tempo prometheus otel-collector grafana; do
  kubectl -n "$NS" rollout status deployment/"$name" --timeout=300s
done

echo "== telemetry endpoints for the platform"
kubectl -n "$PLATFORM_NS" create configmap atalaya-telemetry \
  --from-literal=OTEL_EXPORTER_OTLP_ENDPOINT="http://otel-collector.$NS.svc:4317" \
  --from-literal=ATALAYA_TELEMETRY_COLLECTOR="otel-collector.$NS.svc:4318" \
  --from-literal=PROMETHEUS_URL="http://prometheus.$NS.svc:9090" \
  --from-literal=LOKI_URL="http://loki.$NS.svc:3100" \
  --from-literal=TEMPO_URL="http://tempo.$NS.svc:3200" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null

echo "Observability ready. Memory in use:"
kubectl -n "$NS" top pods 2>/dev/null || echo "(metrics not available yet: kubectl -n $NS top pods)"
