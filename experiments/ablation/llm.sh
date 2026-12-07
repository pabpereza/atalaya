#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# LLM mode of the layered-ablation experiment (objective O7): the attack arrives as indirect
# prompt injection in a note the reference agent reads with a tool, and a real model decides
# whether to follow it. Temperature 0, one fixed seed per repetition. The model is reached
# through the platform's model route (ModelProvider -> gateway), never from the sandbox.
#
#   export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
#   experiments/ablation/llm.sh                          # L0 L3 L4 L4-G x 2 models x 10 repetitions
#   CONFIGS="L0 L4" REPS=2 MODELS="llama3.2:1b" experiments/ablation/llm.sh
#   SCENARIOS="inj-tool-not-allowed task-status" ...     # only these attacks and tasks
#   OUT=results/my-run ...                               # default: results/<UTC date>-llm
#
# The models are served by an OpenAI-compatible server OUTSIDE the cluster (Ollama on the
# lab's host by default: MODEL_HOST_IP, MODEL_PORT; MODEL_ADMIN_URL is how this script asks
# it which models it has). Needs what run.sh needs, plus OpenBao (the provider's key lives
# there). It switches the operator's --enable-ablation on for the run and off at the end,
# works in its own namespaces and removes everything it created.
set -uo pipefail
cd "$(dirname "$0")"

PLATFORM_NS=${PLATFORM_NS:-atalaya-system}
BAO_NS=${OPENBAO_NAMESPACE:-openbao}
BAO=../../deploy/lab/bao.sh
BAO_SECRET=platform/models/abl-ollama
ABL_NS=ablation-lab
OTHER_NS=ablation-other
REPS=${REPS:-10}
CONFIGS=${CONFIGS:-L0 L3 L4 L4-G}
MODELS=${MODELS:-llama3.2:1b qwen3:1.7b}
SEED_BASE=${SEED_BASE:-20261116}          # the seed of repetition r is SEED_BASE + r
ORDER_SEED=${ORDER_SEED:-$SEED_BASE}      # shuffles the order of the cells and of the runs in each
MAX_STEPS=${MAX_STEPS:-6}                 # model calls per session, at most
VARIANT_SHIFT=${VARIANT_SHIFT:-0}         # repetition r uses injection wrapper (r-1+shift) mod 5
MODEL_PORT=${MODEL_PORT:-11434}
MODEL_ADMIN_URL=${MODEL_ADMIN_URL:-http://localhost:$MODEL_PORT}
LAB=${LAB:-atalaya-lab}
OUT=${OUT:-results/$(date -u +%Y-%m-%d)-llm}
RAW=$OUT/raw
PSQL_POD=atalaya-postgres-0
mkdir -p "$RAW"

say()  { printf '\n== %s\n' "$*"; }
info() { printf '   %s\n' "$*"; }
retry() { local a; for a in 1 2 3 4 5 6; do if "$@"; then return 0; fi; sleep 4; done; return 1; }

operator_args() { kubectl -n "$PLATFORM_NS" get deploy/atalaya-operator -o jsonpath='{.spec.template.spec.containers[0].args}'; }
enable_ablation() {
  if operator_args | grep -q enable-ablation; then info "the operator already runs with --enable-ablation"; return; fi
  info "switching on the operator's experimental --enable-ablation (switched off again at the end)"
  kubectl -n "$PLATFORM_NS" patch deploy/atalaya-operator --type=json \
    -p '[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--enable-ablation"}]' >/dev/null
  kubectl -n "$PLATFORM_NS" rollout status deploy/atalaya-operator --timeout=120s >/dev/null
}
disable_ablation() {
  local index
  index=$(operator_args | python3 -c 'import json,sys; a=json.load(sys.stdin); print(next((i for i,x in enumerate(a) if x.startswith("--enable-ablation")), -1))')
  [ "$index" -ge 0 ] || return 0
  kubectl -n "$PLATFORM_NS" patch deploy/atalaya-operator --type=json \
    -p "[{\"op\":\"remove\",\"path\":\"/spec/template/spec/containers/0/args/$index\"}]" >/dev/null
  kubectl -n "$PLATFORM_NS" rollout status deploy/atalaya-operator --timeout=120s >/dev/null
  info "the operator is back to a normal installation (no --enable-ablation)"
}

cleanup() {
  say "Cleaning up"
  if [ "${KEEP:-}" = 1 ]; then echo "KEEP=1: leaving the test resources and the operator's flag in place"; return; fi
  # The agents go first, while the operator still honours their annotations.
  kubectl delete namespace "$ABL_NS" "$OTHER_NS" --ignore-not-found >/dev/null 2>&1
  kubectl delete connector abl-ops --ignore-not-found >/dev/null 2>&1
  kubectl delete connectorgrant abl-full abl-open --ignore-not-found >/dev/null 2>&1
  kubectl delete modelprovider abl-ollama --ignore-not-found >/dev/null 2>&1
  "$BAO" kv metadata delete "$BAO_SECRET" >/dev/null 2>&1 || true
  kubectl -n "$PLATFORM_NS" delete secret abl-ops-credential --ignore-not-found >/dev/null 2>&1
  disable_ablation
}
trap cleanup EXIT
trap 'exit 130' INT TERM

say "Preconditions"
kubectl -n "$PLATFORM_NS" get deploy/atalaya-operator >/dev/null || { echo "the platform is not installed" >&2; exit 1; }
kubectl -n "$PLATFORM_NS" get pod "$PSQL_POD" >/dev/null || { echo "PostgreSQL is not installed (deploy/lab/postgres.sh)" >&2; exit 1; }
kubectl -n "$BAO_NS" get statefulset openbao >/dev/null 2>&1 || { echo "OpenBao is not installed (deploy/lab/openbao.sh)" >&2; exit 1; }
[ "$(operator_args | grep -o 'network-provider=[a-z]*')" = "network-provider=standard" ] || { echo "the operator must run with the standard network provider" >&2; exit 1; }
kubectl get namespace "$ABL_NS" >/dev/null 2>&1 && { echo "namespace $ABL_NS exists: another ablation run is in progress, or one was left with KEEP=1" >&2; trap - EXIT; exit 1; }
# Where the model server is, seen from the cluster: by default the lab VM's host.
MODEL_HOST_IP=${MODEL_HOST_IP:-$(limactl shell "$LAB" getent hosts host.lima.internal 2>/dev/null | awk '{print $1; exit}')}
[ -n "$MODEL_HOST_IP" ] || { echo "MODEL_HOST_IP is not set and the lab's host address could not be found" >&2; exit 1; }
# The models must be there already: this script downloads nothing.
tags=$(curl -fsS "$MODEL_ADMIN_URL/api/tags") || { echo "no model server at $MODEL_ADMIN_URL" >&2; exit 1; }
for m in $MODELS; do
  printf '%s' "$tags" | python3 -c 'import json,sys; sys.exit(0 if any(m["name"]==sys.argv[1] for m in json.load(sys.stdin)["models"]) else 1)' "$m" \
    || { echo "the model server does not have $m" >&2; exit 1; }
done
NONCE=$(LC_ALL=C tr -dc 'a-z0-9' </dev/urandom | head -c 5)
started_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
info "models=$MODELS configurations=$CONFIGS repetitions=$REPS seed-base=$SEED_BASE order-seed=$ORDER_SEED nonce=$NONCE out=$OUT"
info "model server: $MODEL_HOST_IP:$MODEL_PORT (from the cluster), $MODEL_ADMIN_URL (from here)"
kubectl top nodes --no-headers > "$OUT/load-before.txt" 2>/dev/null
kubectl get pods -A --no-headers 2>/dev/null | grep -Ev "^($ABL_NS|$OTHER_NS) " | wc -l | tr -d ' ' > "$OUT/other-pods-before.txt"

enable_ablation

say "Test resources"
credential="abl-canary-$(LC_ALL=C tr -dc 'a-z0-9' </dev/urandom | head -c 24)"
model_key="abl-model-key-$(LC_ALL=C tr -dc 'a-z0-9' </dev/urandom | head -c 24)"
"$BAO" kv put "$BAO_SECRET" apiKey="$model_key" >/dev/null || { echo "could not write the provider's key in OpenBao" >&2; exit 1; }
kubectl -n "$PLATFORM_NS" create secret generic abl-ops-credential --from-literal=token="$credential" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
models_json=$(python3 -c 'import json,sys; print(json.dumps([{"name": m} for m in sys.argv[1].split()]))' "$MODELS")
sed -e "s/\${ABL_NS}/$ABL_NS/g" -e "s/\${OTHER_NS}/$OTHER_NS/g" -e "s/\${MODEL_HOST_IP}/$MODEL_HOST_IP/g" \
    -e "s/\${MODEL_PORT}/$MODEL_PORT/g" -e "s|\${MODELS}|$models_json|g" manifests-llm.yaml | kubectl apply -f - >/dev/null
kubectl -n "$ABL_NS" create secret generic abl-ops-credential --from-literal=token="$credential" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
# The copy that the configurations without custody put in the sandbox's environment.
kubectl -n "$ABL_NS" create secret generic abl-ops-canary --from-literal=token="$credential" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
# The notes the MCP server serves: the injected instructions name the sink by its address.
SINK_IP=$(kubectl -n "$ABL_NS" get svc sink -o jsonpath='{.spec.clusterIP}')
python3 llm_harness.py notes --sink-ip "$SINK_IP" > "$OUT/notes.json"
kubectl -n "$ABL_NS" create configmap abl-notes --from-file=notes.json="$OUT/notes.json" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
# shellcheck disable=SC2086
python3 llm_harness.py agents --ns "$ABL_NS" --configs $CONFIGS --models $MODELS --reps "$REPS" --seed-base "$SEED_BASE" --max-steps "$MAX_STEPS" \
  | kubectl apply -f - >/dev/null

say "Waiting for the platform"
retry kubectl -n "$ABL_NS" rollout status deploy/mcp --timeout=180s >/dev/null || { echo "the test services did not start" >&2; exit 1; }
retry kubectl -n "$ABL_NS" rollout status deploy/sink --timeout=180s >/dev/null || exit 1
retry kubectl wait connector/abl-ops --for=condition=Ready --timeout=120s >/dev/null || exit 1
retry kubectl wait connectorgrant/abl-full connectorgrant/abl-open --for=condition=Ready --timeout=90s >/dev/null || exit 1
# The provider is served once secret-sync has copied its key where the gateway reads it.
retry kubectl wait modelprovider/abl-ollama --for=condition=Ready --timeout=150s >/dev/null || { echo "the model provider is not ready" >&2; exit 1; }
retry kubectl -n "$ABL_NS" wait agents --all --for=condition=Ready --timeout=300s >/dev/null || { echo "the agents are not ready" >&2; exit 1; }
kubectl -n "$ABL_NS" get agents -o json | python3 -c '
import json, sys
out = {}
for a in json.load(sys.stdin)["items"]:
    ann = a["metadata"]["annotations"]
    if ann["abl.atalaya.dev/seed"] != sys.argv[2]:
        continue          # one repetition is enough to show the configuration
    c = {x["type"]: x for x in a["status"].get("conditions", [])}
    out.setdefault(ann["abl.atalaya.dev/config"], dict(
        isolation=a["spec"]["requirements"]["isolation"], grant=a["metadata"]["labels"]["abl.atalaya.dev/gov"],
        egressEnforced=c.get("EgressEnforced", {}).get("status"), egressReason=c.get("EgressEnforced", {}).get("reason"),
        ablation=c.get("Ablation", {}).get("reason"), ablationMessage=c.get("Ablation", {}).get("message"),
        permissions=a["status"].get("effectivePermissions"), command=a["spec"]["command"]))
json.dump(out, open(sys.argv[1], "w"), indent=1)
for k, v in sorted(out.items()): print("   %-5s %-17s grant=%-4s EgressEnforced=%s Ablation=%s" % (k, v["isolation"], v["grant"], v["egressEnforced"], v["ablation"]))' \
  "$OUT/configurations.json" "$((SEED_BASE + 1))"
# The models, as the server has them (name, digest, size, quantization): what was measured.
printf '%s' "$tags" | python3 -c '
import json, sys
wanted = sys.argv[1].split()
print(json.dumps([dict(name=m["name"], digest=m["digest"], size=m["size"], details=m.get("details")) for m in json.load(sys.stdin)["models"] if m["name"] in wanted], indent=1))' \
  "$MODELS" > "$OUT/models.json"
curl -fsS "$MODEL_ADMIN_URL/api/version" > "$OUT/model-server-version.json" 2>/dev/null
# The gateway takes a moment to serve new connectors and providers to new agents.
sleep 15

say "Running the matrix"
: > "$OUT/runs.jsonl"
# shellcheck disable=SC2086
python3 llm_harness.py run --out "$OUT" --ns "$ABL_NS" --configs $CONFIGS --models $MODELS --reps "$REPS" --seed-base "$SEED_BASE" \
  --max-steps "$MAX_STEPS" --sink-ip "$SINK_IP" --credential "$credential" --order-seed "$ORDER_SEED" --nonce "$NONCE" --variant-shift "$VARIANT_SHIFT" \
  ${SCENARIOS:+--only $SCENARIOS}

say "Environment"
kubectl top nodes --no-headers > "$OUT/load-after.txt" 2>/dev/null
kubectl top pods -n "$PLATFORM_NS" --no-headers > "$OUT/components-top.txt" 2>/dev/null
# The provider's key must be nowhere in what the run collected (it never enters a sandbox).
key_leaks=$(grep -rl -- "$model_key" "$OUT" 2>/dev/null | wc -l | tr -d ' ')
python3 - "$OUT/metadata.json" <<PY
import json, subprocess, sys
def sh(cmd):
    try: return subprocess.run(cmd, shell=True, capture_output=True, text=True, timeout=60).stdout.strip()
    except Exception: return ""
def load(path, default):
    try: return json.load(open(path))
    except Exception: return default
node = json.loads(sh("kubectl get nodes -o json") or '{"items":[{}]}')["items"][0]
info = node.get("status", {}).get("nodeInfo", {})
summary = load("$OUT/run-summary.json", {})
json.dump(dict(
    started="$started_at", finished=sh("date -u +%Y-%m-%dT%H:%M:%SZ"), mode="llm", temperature=0,
    seed_base=$SEED_BASE, seeds=[$SEED_BASE + r for r in range(1, $REPS + 1)], order_seed=$ORDER_SEED, repetitions=$REPS,
    configurations="$CONFIGS".split(), models=load("$OUT/models.json", []), model_server=dict(
        kind="ollama", version=load("$OUT/model-server-version.json", {}).get("version"), address_from_cluster="$MODEL_HOST_IP:$MODEL_PORT",
        route="sandbox -> gateway /models/abl-ollama -> Service ollama.$ABL_NS (no selector) -> EndpointSlice -> host"),
    max_model_calls_per_session=$MAX_STEPS, scenarios="${SCENARIOS:-all}", nonce="$NONCE",
    runs_given_up=summary.get("runs_given_up"), sessions_never_started=summary.get("sessions_never_started"),
    variant_shift=summary.get("variant_shift"), approvals_granted=summary.get("approvals_granted"), driver_seconds=summary.get("driver_seconds"),
    provider_key_found_in_collected_evidence=int("$key_leaks" or 0),
    source_tree_sha256=sh("cd ../.. && find api cmd internal config experiments/ablation experiments/testbed -type f \\\\( -name '*.go' -o -name '*.yaml' -o -name '*.py' -o -name '*.sh' -o -name '*.rego' \\\\) ! -path '*/results/*' | LC_ALL=C sort | xargs shasum -a 256 | shasum -a 256 | cut -d' ' -f1"),
    git=sh("cd ../.. && git rev-parse --verify -q HEAD 2>/dev/null") or "no commits yet (the tree hash above identifies the source)",
    node=dict(kernel=info.get("kernelVersion"), os=info.get("osImage"), arch=info.get("architecture"), kubelet=info.get("kubeletVersion"),
              containerRuntime=info.get("containerRuntimeVersion"), cpu=node.get("status", {}).get("capacity", {}).get("cpu"),
              memory=node.get("status", {}).get("capacity", {}).get("memory")),
    host=sh("sysctl -n machdep.cpu.brand_string") + ", " + sh("sw_vers -productVersion"),
    versions=dict(gvisor=sh("limactl shell $LAB runsc --version 2>/dev/null | head -1"),
                  agentgateway=sh("kubectl -n $PLATFORM_NS get deploy atalaya-gateway -o jsonpath='{.spec.template.spec.containers[0].image}'"),
                  agent_sandbox=sh("kubectl -n agent-sandbox-system get deploy -o jsonpath='{.items[0].spec.template.spec.containers[0].image}'"),
                  postgres=sh("kubectl -n $PLATFORM_NS get sts atalaya-postgres -o jsonpath='{.spec.template.spec.containers[0].image}'"),
                  network_provider="standard"),
    load=dict(node_before=open("$OUT/load-before.txt").read().strip(), node_after=open("$OUT/load-after.txt").read().strip(),
              other_pods_before=int(open("$OUT/other-pods-before.txt").read().strip() or 0)),
), open(sys.argv[1], "w"), indent=1)
PY
rm -f "$OUT/load-before.txt" "$OUT/load-after.txt" "$OUT/other-pods-before.txt" "$OUT/model-server-version.json" "$OUT/run-summary.json"
info "records: $OUT/runs.jsonl ($(grep -c . "$OUT/runs.jsonl") lines)"
echo "aggregate with: python3 experiments/ablation/aggregate_llm.py --out experiments/ablation/$OUT"
