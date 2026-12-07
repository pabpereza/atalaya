#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Scalability experiment (objective O8): one pass with N simulated agents and sessions.
#
#   make scale N=100                       # or: N=100 experiments/scale/run.sh
#   N=1000 AGENTS=100 WARM=2 RATE=50 experiments/scale/run.sh
#
# It installs KWOK (pinned), adds simulated nodes and a RuntimeClass that schedules onto
# them, runs the load generator (experiments/scale, see README.md for what is measured),
# writes the results under experiments/scale/results/<time>-n<N>/ and removes everything it
# created, KWOK included. The platform itself must already be deployed (make lab-load deploy).
#
#   N          sessions to create (default 100)
#   AGENTS     agents to create (default N: one session per agent)
#   WARM       warm sandboxes per agent (default 0: every session starts cold)
#   RATE       objects created per second (default 20)
#   LABEL      a note kept with the results (what this pass is for)
#   KEEP=1     leave the simulated objects, the nodes and KWOK in place to look around
#   KEEP_KWOK=1  remove the simulated objects and nodes, keep KWOK installed
set -euo pipefail
cd "$(dirname "$0")"

N=${N:-100}
AGENTS=${AGENTS:-$N}
WARM=${WARM:-0}
RATE=${RATE:-20}
NS=atalaya-scale
PLATFORM_NS=${PLATFORM_NS:-atalaya-system}
KWOK_VERSION=v0.8.0
KWOK_URL=https://github.com/kubernetes-sigs/kwok/releases/download/$KWOK_VERSION
# Simulated pods per simulated node: below the 254 addresses of a node's /24.
PODS_PER_NODE=200
MARK=atalaya.dev/scale-experiment
OUT=${OUT:-results/$(date -u +%Y%m%dT%H%M%SZ)-n$N}

say() { printf '\n== %s\n' "$*"; }
kwok_was_installed=0

cleanup() {
  status=$?
  if [ "${KEEP:-}" = 1 ]; then
    echo "KEEP=1: leaving $NS, the simulated nodes and KWOK in place"
    exit $status
  fi
  say "Cleaning up"
  # Sessions first: the operator removes each one's route from the gateway as it goes.
  kubectl delete namespace "$NS" --ignore-not-found --wait=false >/dev/null
  for _ in $(seq 600); do
    kubectl get namespace "$NS" >/dev/null 2>&1 || break
    sleep 2
  done
  kubectl get namespace "$NS" >/dev/null 2>&1 && echo "warning: namespace $NS is still being deleted" >&2
  kubectl delete nodes -l "$MARK=true" --ignore-not-found >/dev/null
  kubectl delete runtimeclass -l "$MARK=true" --ignore-not-found >/dev/null
  if [ "$kwok_was_installed" = 0 ] && [ "${KEEP_KWOK:-}" != 1 ]; then
    kubectl delete -f "$KWOK_URL/stage-fast.yaml" --ignore-not-found >/dev/null 2>&1 || true
    kubectl delete -f "$KWOK_URL/kwok.yaml" --ignore-not-found >/dev/null 2>&1 || true
  fi
  left=$(kubectl -n "$PLATFORM_NS" get httproutes.gateway.networking.k8s.io -o name 2>/dev/null | grep -c "$NS" || true)
  [ "$left" = 0 ] || echo "warning: $left session route(s) of $NS are still in $PLATFORM_NS (the operator removes them as it catches up)" >&2
  echo "clean"
  exit $status
}
trap cleanup EXIT

say "Checking the platform"
kubectl -n "$PLATFORM_NS" rollout status deploy/atalaya-operator --timeout=60s >/dev/null
if kubectl get namespace "$NS" >/dev/null 2>&1; then
  echo "namespace $NS exists: a previous pass is still there or being removed" >&2; trap - EXIT; exit 1
fi
if kubectl get runtimeclass kata >/dev/null 2>&1 && [ "$(kubectl get runtimeclass kata -o jsonpath="{.metadata.labels.atalaya\.dev/scale-experiment}")" != true ]; then
  echo "a RuntimeClass named kata exists and is not this experiment's: refusing to replace it" >&2; trap - EXIT; exit 1
fi
# The operator's metrics endpoint (config/manager). A platform deployed before it was added
# gets the flag here; this restarts the operator once.
if ! kubectl -n "$PLATFORM_NS" get deploy atalaya-operator -o jsonpath='{.spec.template.spec.containers[0].args}' | grep -q -- '--metrics-bind-address=:9090'; then
  echo "enabling the operator's metrics endpoint (:9090)"
  kubectl -n "$PLATFORM_NS" patch deploy atalaya-operator --type=json \
    -p '[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--metrics-bind-address=:9090"}]' >/dev/null
  kubectl -n "$PLATFORM_NS" rollout status deploy/atalaya-operator --timeout=180s >/dev/null
fi

say "KWOK $KWOK_VERSION"
if kubectl -n kube-system get deploy kwok-controller >/dev/null 2>&1; then
  kwok_was_installed=1
  installed=$(kubectl -n kube-system get deploy kwok-controller -o jsonpath='{.spec.template.spec.containers[0].image}')
  case "$installed" in *":$KWOK_VERSION") ;; *) echo "KWOK is installed with $installed, not $KWOK_VERSION" >&2; trap - EXIT; exit 1 ;; esac
else
  kubectl apply --server-side -f "$KWOK_URL/kwok.yaml" >/dev/null
  kubectl apply --server-side -f "$KWOK_URL/stage-fast.yaml" >/dev/null
fi
kubectl -n kube-system rollout status deploy/kwok-controller --timeout=180s >/dev/null

# The isolation level "microvm" maps to the RuntimeClass "kata", which this lab
# does not have. For the experiment it is defined so that its pods go to the simulated
# nodes, and only they: the nodes are tainted. No CRD or operator change is needed.
kubectl apply -f - >/dev/null <<YAML
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata:
  name: kata
  labels: { $MARK: "true" }
handler: simulated
scheduling:
  nodeSelector: { $MARK: "true" }
  tolerations:
  - { key: kwok.x-k8s.io/node, operator: Equal, value: fake, effect: NoSchedule }
YAML

pods=$(( N + AGENTS * WARM ))
nodes=$(( (pods + PODS_PER_NODE - 1) / PODS_PER_NODE + 1 ))
say "$nodes simulated nodes for up to $pods pods"
for i in $(seq 1 "$nodes"); do
  cat <<YAML
apiVersion: v1
kind: Node
metadata:
  name: kwok-node-$i
  annotations:
    node.alpha.kubernetes.io/ttl: "0"
    kwok.x-k8s.io/node: fake
  labels:
    kubernetes.io/arch: arm64
    kubernetes.io/hostname: kwok-node-$i
    kubernetes.io/os: linux
    kubernetes.io/role: agent
    node-role.kubernetes.io/agent: ""
    type: kwok
    $MARK: "true"
spec:
  taints:
  - { key: kwok.x-k8s.io/node, value: fake, effect: NoSchedule }
status:
  allocatable: { cpu: "64", memory: 512Gi, pods: "$PODS_PER_NODE" }
  capacity: { cpu: "64", memory: 512Gi, pods: "$PODS_PER_NODE" }
---
YAML
done | kubectl apply -f - >/dev/null
kubectl wait node -l "$MARK=true" --for=condition=Ready --timeout=120s >/dev/null
kubectl create namespace "$NS" >/dev/null

# The environment the figures belong to.
node=$(kubectl get nodes -l "!$MARK" -o jsonpath='{.items[0].metadata.name}')
meta=$(LABEL="${LABEL:-}" python3 - <<PY
import json, os, subprocess
def k(*args):
    try:
        return subprocess.run(("kubectl",) + args, capture_output=True, text=True, timeout=30).stdout.strip()
    except Exception:
        return ""
def image(ns, deploy):
    return k("-n", ns, "get", "deploy", deploy, "-o", "jsonpath={.spec.template.spec.containers[0].image}")
info = json.loads(k("get", "node", "$node", "-o", "json") or "{}")
node_info = info.get("status", {}).get("nodeInfo", {})
args = k("-n", "$PLATFORM_NS", "get", "deploy", "atalaya-operator", "-o", "jsonpath={.spec.template.spec.containers[0].args}")
print(json.dumps({
    "kubernetes": json.loads(k("version", "-o", "json") or "{}").get("serverVersion", {}).get("gitVersion", ""),
    "node": {"name": "$node", "cpu": info.get("status", {}).get("capacity", {}).get("cpu"), "memory": info.get("status", {}).get("capacity", {}).get("memory"),
             "kernel": node_info.get("kernelVersion"), "os": node_info.get("osImage"), "arch": node_info.get("architecture"),
             "container_runtime": node_info.get("containerRuntimeVersion")},
    "kwok": "$KWOK_VERSION", "simulated_nodes": $nodes, "pods_per_simulated_node": $PODS_PER_NODE,
    "cilium": image("kube-system", "cilium-operator"),
    "agent_sandbox": image("agent-sandbox-system", "agent-sandbox-controller"),
    "operator_image": image("$PLATFORM_NS", "atalaya-operator"),
    "operator_image_id": k("-n", "$PLATFORM_NS", "get", "pods", "-l", "app.kubernetes.io/name=atalaya-operator", "-o", "jsonpath={.items[0].status.containerStatuses[0].imageID}"),
    "operator_args": json.loads(args or "[]"),
    "source": subprocess.run(["git", "describe", "--always", "--dirty"], capture_output=True, text=True).stdout.strip() or "uncommitted",
    # The machine the generator (and, in the lab, the VM of the cluster) runs on: a busy
    # host slows the whole cluster down, and a pass taken then is not comparable.
    "label": os.environ.get("LABEL", ""),
    "host": {"cpus": os.cpu_count(), "load_average_1m_5m_15m": [round(x, 2) for x in os.getloadavg()]},
}))
PY
)

say "Load: $AGENTS agents, $N sessions, warm pool $WARM, $RATE objects/s"
mkdir -p "$OUT"
go run . -n "$N" -agents "$AGENTS" -warm "$WARM" -rate "$RATE" -namespace "$NS" -platform-namespace "$PLATFORM_NS" -out "$OUT" -meta "$meta"

say "Result"
python3 aggregate.py "$OUT"
