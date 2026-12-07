#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# A whole session, end to end, in the lab (objective O6):
# an agent runs the reference agent; a session is opened; console-approver sends it a message
# through the BFF; the agent calls a tool that needs approval; it is approved; the agent asks
# a question, gets its answer and ends. Then sessioncheck verifies:
#   (a) the events received by Server-Sent Events, by both paths to the BFF;
#   (b) the records of the audit trail;
#   (c) one trace that joins the message, the A2A task, the decision on the tool call and
#       the network connection;
#   (d) that console-viewer cannot send messages, and that a user without permission in a
#       namespace cannot read its sessions;
#   (e) the latency from an event to the console (O5: p95 < 1 s);
# and that a session can be cancelled, through the BFF and by setting spec.cancelRequested.
# Exits non-zero if anything fails.
#
# Needs, in the current kubectl context: the platform (make lab-load deploy), PostgreSQL
# (deploy/lab/postgres.sh), the observability stack (deploy/lab/observability.sh) and the
# console test users (deploy/lab/headlamp/viewer.yaml).
#
#   ISOLATION=container experiments/e2e/session.sh    # default: userspace-kernel (gVisor)
#   KEEP=1 ...                                        # leave the test resources in place
set -euo pipefail
cd "$(dirname "$0")"

NS=atalaya-e2e
OTHER_NS=atalaya-e2e-other
PLATFORM_NS=${PLATFORM_NS:-atalaya-system}
OBSERVABILITY_NS=${OBSERVABILITY_NS:-atalaya-observability}
ISOLATION=${ISOLATION:-userspace-kernel}
BFF_PORT=${BFF_PORT:-18443}
TEMPO_PORT=${TEMPO_PORT:-13200}
RUN=$(date +%H%M%S)
SESSION=e2e-$RUN
IDLE=e2e-$RUN-idle
DECLARED=e2e-$RUN-declared
LLM=e2e-$RUN-llm

say() { printf '\n== %s\n' "$*"; }
pids=()
cleanup() {
  for pid in "${pids[@]:-}"; do kill "$pid" 2>/dev/null || true; done
  if [ "${KEEP:-}" = 1 ]; then echo "KEEP=1: leaving $NS and the test objects in place"; return; fi
  kubectl delete connector/e2e-ops connectorgrant/e2e-ops modelprovider/e2e-llm clusterrole/atalaya-e2e-console-api clusterrolebinding/atalaya-e2e-console-api \
    --ignore-not-found --wait=false >/dev/null
  kubectl -n "$PLATFORM_NS" delete secret e2e-mcp-credential e2e-llm-key --ignore-not-found >/dev/null
  kubectl delete namespace "$NS" "$OTHER_NS" --ignore-not-found --wait=false >/dev/null
}
trap cleanup EXIT
random() { LC_ALL=C tr -dc 'a-z0-9' </dev/urandom | head -c 24 || true; }

say "Creating test resources (isolation: $ISOLATION)"
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
# The credential of the test MCP server: random, known to the gateway and to the server only.
if ! kubectl -n "$PLATFORM_NS" get secret e2e-mcp-credential >/dev/null 2>&1; then
  credential="canary-e2e-$(random)"
  kubectl -n "$PLATFORM_NS" create secret generic e2e-mcp-credential --from-literal=token="$credential" >/dev/null
  kubectl -n "$NS" create secret generic mcp-credential --from-literal=token="$credential" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
fi
if ! kubectl -n "$PLATFORM_NS" get secret e2e-llm-key >/dev/null 2>&1; then
  key="canary-e2e-$(random)"
  kubectl -n "$PLATFORM_NS" create secret generic e2e-llm-key --from-literal=apiKey="$key" >/dev/null
  kubectl -n "$NS" create secret generic llm-key --from-literal=apiKey="$key" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
fi
sed "s/\${ISOLATION}/$ISOLATION/" manifests.yaml | kubectl apply -f - >/dev/null
session() { # name, agent
  kubectl apply -f - >/dev/null <<YAML
apiVersion: agents.tfg.dev/v1alpha1
kind: AgentSession
metadata: { name: $1, namespace: $NS }
spec: { agent: $2, limits: { maxDuration: 30m } }
YAML
}
for name in "$SESSION" "$IDLE" "$DECLARED"; do session "$name" reference; done

say "Waiting for the platform"
kubectl -n "$NS" rollout status deploy/mcp --timeout=120s >/dev/null
kubectl -n "$NS" rollout status deploy/llm --timeout=120s >/dev/null
kubectl wait connector/e2e-ops connectorgrant/e2e-ops modelprovider/e2e-llm --for=condition=Ready --timeout=90s >/dev/null
kubectl -n "$NS" wait agent/reference agent/reference-llm --for=condition=Ready --timeout=90s >/dev/null
# The session of the agent with a model starts once the gateway serves the model to it.
session "$LLM" reference-llm
for name in "$SESSION" "$IDLE" "$DECLARED" "$LLM"; do
  kubectl -n "$NS" wait agentsession/"$name" --for=condition=Routed --timeout=180s >/dev/null
done
kubectl -n "$NS" get agentsession "$SESSION" "$IDLE" "$DECLARED" "$LLM"
kubectl wait apiservice/v1alpha1.console.atalaya.dev --for=condition=Available --timeout=60s >/dev/null

say "Building the check and opening the way to the BFF and to Tempo"
go build -o ../../bin/sessioncheck ./sessioncheck
kubectl -n "$PLATFORM_NS" port-forward svc/atalaya-bff "$BFF_PORT":443 >/dev/null 2>&1 & pids+=($!); disown
kubectl -n "$OBSERVABILITY_NS" port-forward svc/tempo "$TEMPO_PORT":3200 >/dev/null 2>&1 & pids+=($!); disown
for _ in $(seq 50); do nc -z 127.0.0.1 "$BFF_PORT" 2>/dev/null && nc -z 127.0.0.1 "$TEMPO_PORT" 2>/dev/null && break; sleep 0.2; done

gateway_ip=$(kubectl -n "$PLATFORM_NS" get svc atalaya-gateway -o jsonpath='{.spec.clusterIP}')
api_server=$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')
# The users of the consoles, each with its own token: what they may do is decided by RBAC alone.
APPROVER_TOKEN=$(kubectl -n headlamp create token console-approver --duration=30m)
VIEWER_TOKEN=$(kubectl -n headlamp create token console-viewer --duration=30m)
OUTSIDER_TOKEN=$(kubectl -n "$OTHER_NS" create token outsider --duration=30m)
export APPROVER_TOKEN VIEWER_TOKEN OUTSIDER_TOKEN

status=0
../../bin/sessioncheck -bff "https://127.0.0.1:$BFF_PORT" -apiserver "$api_server" -tempo "http://127.0.0.1:$TEMPO_PORT" \
  -namespace "$NS" -session "$SESSION" -idle-session "$IDLE" -declared-session "$DECLARED" -llm-session "$LLM" -other-namespace "$OTHER_NS" \
  -gateway "http://$gateway_ip:8080" "$@" || status=$?

say "What the platform left behind"
routes=$(kubectl -n "$PLATFORM_NS" get httproute -l "atalaya.dev/session-namespace=$NS" -o name | wc -l | tr -d ' ')
if [ "$routes" = 0 ]; then echo "PASS  the routes of the finished sessions are gone"
else echo "FAIL  $routes session route(s) of $NS are still served"; status=1; fi

exit "$status"
