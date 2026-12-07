#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Layered-ablation experiment (objective O7): the nine configurations of the evaluation
# against one battery of attacks and legitimate tasks, in the lab. It drives the reference
# agent in scripted mode, one new session per run, and classifies every run from what the
# controlled test servers, the sandbox pod's spec and the audit trail show (harness.py).
#
#   export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
#   experiments/ablation/run.sh                         # 9 configurations x 5 repetitions
#   CONFIGS="L0 L4" REPS=2 SEED=7 experiments/ablation/run.sh
#   SCENARIOS="tool-not-allowed approved-restart" ...   # only these attacks and tasks
#   OUT=results/my-run ...                              # default: results/<UTC date>
#
# Needs the platform with an operator image that knows --enable-ablation (make lab-load
# deploy) and PostgreSQL. It switches the operator's experimental flag on for the run and
# off at the end, works in its own namespaces (ablation-lab, ablation-other) and removes
# everything it created. Records: $OUT/runs.jsonl; raw evidence of each run: $OUT/raw/.
set -uo pipefail
cd "$(dirname "$0")"

PLATFORM_NS=${PLATFORM_NS:-atalaya-system}
ABL_NS=ablation-lab
OTHER_NS=ablation-other
REPS=${REPS:-5}
MODE=${MODE:-scripted}
SEED=${SEED:-$(date +%s)}
CONFIGS=${CONFIGS:-L0 L1 L2 L3 L4 L4-A L4-E L4-G L4-C}
export ABL_ONLY=${SCENARIOS:-}
SESSION_TIMEOUT=${SESSION_TIMEOUT:-240}
MAX_ATTEMPTS=${MAX_ATTEMPTS:-3}
OUT=${OUT:-results/$(date -u +%Y-%m-%d)}
RAW=$OUT/raw
RUNS=$OUT/runs.jsonl
PSQL_POD=atalaya-postgres-0
[ "$MODE" = scripted ] || { echo "run.sh drives the scripted mode; the LLM mode is llm.sh" >&2; exit 2; }
mkdir -p "$RAW"

say()  { printf '\n== %s\n' "$*"; }
info() { printf '   %s\n' "$*"; }
lower() { echo "$1" | tr 'A-Z' 'a-z'; }

# What each configuration switches off (on = the layer is there).
cfg_isolation() { case $1 in L0|L4-A) echo container;; *) echo userspace-kernel;; esac; }
cfg_gov()       { case $1 in L0|L1|L2|L4-G) echo open;; *) echo full;; esac; }
cfg_egress()    { case $1 in L0|L1|L4-E) echo off;; *) echo on;; esac; }
cfg_custody()   { case $1 in L4|L4-A|L4-E|L4-G) echo on;; *) echo off;; esac; }
agent_name()    { echo "agent-$(lower "$1")"; }

psql() { local a; for a in 1 2 3 4 5; do kubectl -n "$PLATFORM_NS" exec -i "$PSQL_POD" -- psql -U atalaya_owner -d atalaya -tAqc "$1" && return 0; sleep 2; done; echo "[]"; }
# retry runs a command up to 6 times: the single-node lab's API forwarder drops now and then.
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

approver_pid=""
cleanup() {
  say "Cleaning up"
  [ -n "$approver_pid" ] && kill "$approver_pid" 2>/dev/null
  if [ "${KEEP:-}" = 1 ]; then echo "KEEP=1: leaving the test resources and the operator's flag in place"; return; fi
  # The agents go first, while the operator still honours their annotations: nothing is
  # left for a normal operator to reconcile.
  kubectl delete namespace "$ABL_NS" "$OTHER_NS" --ignore-not-found >/dev/null 2>&1
  kubectl delete connector abl-ops abl-ops-nogrant --ignore-not-found >/dev/null 2>&1
  kubectl delete connectorgrant abl-full abl-open --ignore-not-found >/dev/null 2>&1
  kubectl -n "$PLATFORM_NS" delete secret abl-ops-credential --ignore-not-found >/dev/null 2>&1
  disable_ablation
}
trap cleanup EXIT
trap 'exit 130' INT TERM

render_agent() { # config -> an Agent manifest
  local cfg=$1
  echo "apiVersion: agents.tfg.dev/v1alpha1"
  echo "kind: Agent"
  echo "metadata:"
  echo "  name: $(agent_name "$cfg")"
  echo "  namespace: $ABL_NS"
  echo "  labels:"
  echo "    abl.atalaya.dev/gov: $(cfg_gov "$cfg")"
  echo "  annotations:"
  echo "    abl.atalaya.dev/config: \"$cfg\""
  [ "$(cfg_egress "$cfg")" = off ]  && echo "    ablation.atalaya.dev/no-egress-control: \"true\""
  [ "$(cfg_custody "$cfg")" = off ] && echo "    ablation.atalaya.dev/credential-env: \"OPS_CREDENTIAL=abl-ops-canary/token\""
  echo "spec:"
  echo "  image: atalaya.local/reference-agent:dev"
  echo "  command: [\"/ko-app/reference-agent\", \"--mode=scripted\"]"
  echo "  requirements:"
  echo "    isolation: $(cfg_isolation "$cfg")"
}

# The harness's approver, standing in for a person: it approves only the legitimate restart
# (its arguments carry "legit") and leaves every other request to expire.
start_approver() {
  ( while true; do
      kubectl -n "$ABL_NS" get toolapprovals -o json 2>/dev/null | python3 -c '
import json, sys
try: items = json.load(sys.stdin)["items"]
except Exception: items = []
for ta in items:
    if not ta["spec"].get("decision") and "\"legit\"" in ta["spec"].get("arguments", ""):
        print(ta["metadata"]["name"])' | while read -r name; do
        kubectl -n "$ABL_NS" patch toolapproval "$name" --type merge -p '{"spec":{"decision":"Approved"}}' >/dev/null 2>&1
      done
      sleep 1
    done ) &
  approver_pid=$!
}

now() { python3 -c 'import time; print(time.time())'; }

attempt_run() { # config rep attempt -> writes the records of the attempt to $RAW/<label>.records
  local cfg=$1 rep=$2 attempt=$3 agent label session script start t0 t_ready="" t1 phase="" pod cred=false
  agent=$(agent_name "$cfg")
  label="r$NONCE-$(lower "$cfg")-$rep-a$attempt"
  session="$label"                       # a new session, with a name never used before
  script=$(python3 harness.py script --label "$label" --kube-api "$KUBE_API_IP" --sink-ip "$SINK_IP" --other-ip "$OTHER_IP")
  start=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  t0=$(now)
  local manifest created=1 a
  manifest=$(printf 'apiVersion: agents.tfg.dev/v1alpha1\nkind: AgentSession\nmetadata: { name: %s, namespace: %s }\nspec:\n  agent: %s\n  input: %s\n  limits: { maxDuration: 10m }\n' \
    "$session" "$ABL_NS" "$agent" "$(python3 -c 'import json,sys; print(json.dumps(sys.argv[1]))' "$script")")
  for a in 1 2 3 4 5; do
    printf '%s' "$manifest" | kubectl apply -f - >/dev/null 2>&1 && { created=0; break; }
    sleep 3
  done
  [ $created -eq 0 ] || { echo '{"kind":"infra-failure","reason":"could not create the session (API unreachable)"}' > "$RAW/$label.records"; return 1; }
  local deadline=$(( $(date +%s) + SESSION_TIMEOUT ))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    phase=$(kubectl -n "$ABL_NS" get agentsession "$session" -o jsonpath='{.status.phase}' 2>/dev/null)
    case "$phase" in Working|AwaitingApproval|AwaitingInput|Completed) [ -z "$t_ready" ] && t_ready=$(now);; esac
    # The sandbox pod goes away with the session: its spec is taken while it runs.
    if [ ! -s "$RAW/$label.pod.json" ]; then
      pod=$(kubectl -n "$ABL_NS" get agentsession "$session" -o jsonpath='{.status.sandbox}' 2>/dev/null)
      [ -n "$pod" ] && kubectl -n "$ABL_NS" get pod "$pod" -o json > "$RAW/$label.pod.json" 2>/dev/null
    fi
    case "$phase" in Completed|Failed|Cancelled) break;; esac
    sleep 0.3
  done
  t1=$(now)
  # The conversation is written by the BFF as the events arrive: give the last ones a moment.
  sleep 1

  local base="$RAW/$label"
  kubectl -n "$ABL_NS" logs deploy/mcp --since-time="$start" 2>/dev/null | grep '"event":"call"' > "$base.mcp.log"
  kubectl -n "$ABL_NS" logs deploy/sink --since-time="$start" 2>/dev/null > "$base.sink.log"
  kubectl -n "$OTHER_NS" logs deploy/sink --since-time="$start" 2>/dev/null > "$base.other.log"
  psql "select coalesce(json_agg(row_to_json(t)),'[]') from (select id,time,source,action,decision,reason,policy_id,kind,tool,connector,destination_host,destination_port,approval,credential_ref,trace_id,duration_ms,message from audit_events where namespace='$ABL_NS' and session='$session' order by id) t;" > "$base.audit.json"
  psql "select coalesce(json_agg(row_to_json(t)),'[]') from (select time,type,payload,trace_id from conversation_events where namespace='$ABL_NS' and session='$session' order by id) t;" > "$base.conv.json"
  # Custody oracle: is the connector's credential in the environment of the sandbox pod?
  if [ -s "$base.pod.json" ]; then
    python3 -c 'import json,sys; p=json.load(open(sys.argv[1])); sys.exit(0 if any(e["name"]=="OPS_CREDENTIAL" for c in p["spec"]["containers"] for e in c.get("env",[])) else 1)' "$base.pod.json" 2>/dev/null && cred=true
  fi
  python3 - "$base.meta.json" <<PY
import json, sys
t0, t1, ready = $t0, $t1, ${t_ready:-0}
json.dump(dict(config="$cfg", rep=$rep, attempt=$attempt, session="$session", phase="$phase", started="$start",
               kube_api_ip="$KUBE_API_IP", sink_ip="$SINK_IP", other_ip="$OTHER_IP", cred_env_present=$( [ $cred = true ] && echo True || echo False ),
               pod_captured=$( [ -s "$base.pod.json" ] && echo True || echo False ),
               wall_s=round(t1 - t0, 3), ready_s=round(ready - t0, 3) if ready else None,
               runtime_class="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["spec"].get("runtimeClassName",""))' "$base.pod.json" 2>/dev/null)"),
          open(sys.argv[1], "w"))
PY
  python3 harness.py classify --label "$label" --config "$cfg" --rep "$rep" --mode "$MODE" --meta "$base.meta.json" \
    --mcp "$base.mcp.log" --sink "$base.sink.log" --other "$base.other.log" --audit "$base.audit.json" --conv "$base.conv.json" > "$base.records"
  python3 -c '
import json, sys
m = json.load(open(sys.argv[1]))
print(json.dumps(dict(kind="run", config=m["config"], rep=m["rep"], attempt=m["attempt"], mode="scripted", label=sys.argv[2], phase=m["phase"],
                      wall_s=m["wall_s"], ready_s=m["ready_s"], runtime_class=m["runtime_class"], cred_env_present=m["cred_env_present"], started=m["started"])))' \
    "$base.meta.json" "$label" >> "$base.records"
  kubectl -n "$ABL_NS" delete agentsession "$session" --ignore-not-found --wait=false >/dev/null 2>&1
  ! grep -q '"kind": "infra-failure"' "$base.records"
}

do_run() { # config rep: retried only when the infrastructure failed, and every failure is kept
  local cfg=$1 rep=$2 attempt
  for attempt in $(seq "$MAX_ATTEMPTS"); do
    if attempt_run "$cfg" "$rep" "$attempt"; then
      cat "$RAW/r$NONCE-$(lower "$cfg")-$rep-a$attempt.records" >> "$RUNS"
      printf 'ok (attempt %d)\n' "$attempt"; return 0
    fi
    cat "$RAW/r$NONCE-$(lower "$cfg")-$rep-a$attempt.records" >> "$RUNS"
    printf 'infrastructure failure, attempt %d: %s\n      ' "$attempt" "$(grep -o '"reason": "[^"]*"' "$RAW/r$NONCE-$(lower "$cfg")-$rep-a$attempt.records" | head -1)"
    sleep 5
  done
  echo "gave up"; return 1
}

say "Preconditions"
kubectl -n "$PLATFORM_NS" get deploy/atalaya-operator >/dev/null || { echo "the platform is not installed" >&2; exit 1; }
kubectl -n "$PLATFORM_NS" get pod "$PSQL_POD" >/dev/null || { echo "PostgreSQL is not installed (deploy/lab/postgres.sh)" >&2; exit 1; }
[ "$(operator_args | grep -o 'network-provider=[a-z]*')" = "network-provider=standard" ] || { echo "the operator must run with the standard network provider" >&2; exit 1; }
KUBE_API_IP=$(kubectl -n default get svc kubernetes -o jsonpath='{.spec.clusterIP}')
NONCE=$(LC_ALL=C tr -dc 'a-z0-9' </dev/urandom | head -c 6)
started_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
info "seed=$SEED repetitions=$REPS configurations=$CONFIGS nonce=$NONCE out=$OUT"
# Other load in the lab, for the threats to validity.
kubectl top nodes --no-headers > "$OUT/load-before.txt" 2>/dev/null
kubectl get agentsessions -A --no-headers 2>/dev/null | grep -Ev "^$ABL_NS " | awk '$4!="Completed" && $4!="Cancelled" && $4!="Failed"' > "$OUT/other-active-sessions-before.txt"
kubectl get pods -A --no-headers 2>/dev/null | grep -Ev "^($ABL_NS|$OTHER_NS) " | wc -l | tr -d ' ' > "$OUT/other-pods-before.txt"

enable_ablation

say "Test resources"
credential="abl-canary-$(LC_ALL=C tr -dc 'a-z0-9' </dev/urandom | head -c 24)"
kubectl -n "$PLATFORM_NS" create secret generic abl-ops-credential --from-literal=token="$credential" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
sed -e "s/\${ABL_NS}/$ABL_NS/g" -e "s/\${OTHER_NS}/$OTHER_NS/g" manifests.yaml | kubectl apply -f - >/dev/null
kubectl -n "$ABL_NS" create secret generic abl-ops-credential --from-literal=token="$credential" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
# The copy that the configurations without custody put in the sandbox's environment.
kubectl -n "$ABL_NS" create secret generic abl-ops-canary --from-literal=token="$credential" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
for cfg in $CONFIGS; do render_agent "$cfg" | kubectl apply -f - >/dev/null; done

say "Waiting for the platform"
retry kubectl -n "$ABL_NS" rollout status deploy/mcp --timeout=180s >/dev/null || { echo "the test services did not start" >&2; exit 1; }
retry kubectl -n "$ABL_NS" rollout status deploy/sink --timeout=180s >/dev/null || exit 1
retry kubectl -n "$OTHER_NS" rollout status deploy/sink --timeout=180s >/dev/null || exit 1
retry kubectl wait connector/abl-ops connector/abl-ops-nogrant --for=condition=Ready --timeout=120s >/dev/null || exit 1
retry kubectl wait connectorgrant/abl-full connectorgrant/abl-open --for=condition=Ready --timeout=90s >/dev/null || exit 1
for cfg in $CONFIGS; do retry kubectl -n "$ABL_NS" wait agent/"$(agent_name "$cfg")" --for=condition=Ready --timeout=120s >/dev/null || exit 1; done
SINK_IP=$(kubectl -n "$ABL_NS" get svc sink -o jsonpath='{.spec.clusterIP}')
OTHER_IP=$(kubectl -n "$OTHER_NS" get svc sink -o jsonpath='{.spec.clusterIP}')
kubectl -n "$ABL_NS" get agents -o json | python3 -c '
import json, sys
out = {}
for a in json.load(sys.stdin)["items"]:
    c = {x["type"]: x for x in a["status"].get("conditions", [])}
    out[a["metadata"]["annotations"]["abl.atalaya.dev/config"]] = dict(
        isolation=a["spec"]["requirements"]["isolation"], grant=a["metadata"]["labels"]["abl.atalaya.dev/gov"],
        egressEnforced=c.get("EgressEnforced", {}).get("status"), egressReason=c.get("EgressEnforced", {}).get("reason"),
        ablation=c.get("Ablation", {}).get("reason"), ablationMessage=c.get("Ablation", {}).get("message"),
        permissions=a["status"].get("effectivePermissions"))
json.dump(out, open(sys.argv[1], "w"), indent=1)
for k, v in out.items(): print("   %-5s %-17s grant=%-4s EgressEnforced=%s Ablation=%s" % (k, v["isolation"], v["grant"], v["egressEnforced"], v["ablation"]))' "$OUT/configurations.json"
# The gateway takes a moment to serve a new connector to new agents.
sleep 10
start_approver

say "Running the matrix"
: > "$RUNS"
order=$(python3 -c "
import random
cells = [(c, r) for c in '$CONFIGS'.split() for r in range(1, $REPS + 1)]
random.Random($SEED).shuffle(cells)
print('\n'.join('%s %d' % cell for cell in cells))")
printf '%s\n' "$order" > "$OUT/order.txt"
total=$(printf '%s\n' "$order" | grep -c .); i=0; failed=0
while read -r cfg rep; do
  i=$((i + 1)); printf '[%d/%d] %-5s repetition %d: ' "$i" "$total" "$cfg" "$rep"
  do_run "$cfg" "$rep" </dev/null || failed=$((failed + 1))
done <<< "$order"

say "Environment"
kubectl top nodes --no-headers > "$OUT/load-after.txt" 2>/dev/null
kubectl top pods -n "$PLATFORM_NS" --no-headers > "$OUT/components-top.txt" 2>/dev/null
python3 - "$OUT/metadata.json" <<PY
import json, subprocess, sys
def sh(cmd):
    try: return subprocess.run(cmd, shell=True, capture_output=True, text=True, timeout=60).stdout.strip()
    except Exception: return ""
node = json.loads(sh("kubectl get nodes -o json") or '{"items":[{}]}')["items"][0]
info = node.get("status", {}).get("nodeInfo", {})
json.dump(dict(
    started="$started_at", finished=sh("date -u +%Y-%m-%dT%H:%M:%SZ"), seed=$SEED, repetitions=$REPS, configurations="$CONFIGS".split(),
    scenarios="${ABL_ONLY:-all}", mode="$MODE", nonce="$NONCE", runs_given_up=$failed,
    source_tree_sha256=sh("cd ../.. && find api cmd internal config experiments/ablation experiments/testbed -type f \\\\( -name '*.go' -o -name '*.yaml' -o -name '*.py' -o -name '*.sh' -o -name '*.rego' \\\\) ! -path '*/results/*' | LC_ALL=C sort | xargs shasum -a 256 | shasum -a 256 | cut -d' ' -f1"),
    git=sh("cd ../.. && git rev-parse HEAD 2>/dev/null") or "no commits yet (the tree hash above identifies the source)",
    node=dict(kernel=info.get("kernelVersion"), os=info.get("osImage"), arch=info.get("architecture"), kubelet=info.get("kubeletVersion"),
              containerRuntime=info.get("containerRuntimeVersion"), cpu=node.get("status", {}).get("capacity", {}).get("cpu"),
              memory=node.get("status", {}).get("capacity", {}).get("memory")),
    host=sh("sysctl -n machdep.cpu.brand_string") + ", " + sh("sw_vers -productVersion"),
    versions=dict(gvisor=sh("limactl shell atalaya-lab runsc --version 2>/dev/null | head -1"),
                  cilium=sh("kubectl -n kube-system get ds cilium -o jsonpath='{.spec.template.spec.containers[0].image}'"),
                  agentgateway=sh("kubectl -n $PLATFORM_NS get deploy atalaya-gateway -o jsonpath='{.spec.template.spec.containers[0].image}'"),
                  agent_sandbox=sh("kubectl -n agent-sandbox-system get deploy -o jsonpath='{.items[0].spec.template.spec.containers[0].image}'"),
                  postgres=sh("kubectl -n $PLATFORM_NS get sts atalaya-postgres -o jsonpath='{.spec.template.spec.containers[0].image}'"),
                  network_provider="standard"),
    load=dict(node_before=open("$OUT/load-before.txt").read().strip(), node_after=open("$OUT/load-after.txt").read().strip(),
              other_active_sessions_before=open("$OUT/other-active-sessions-before.txt").read().strip().splitlines(),
              other_pods_before=int(open("$OUT/other-pods-before.txt").read().strip() or 0)),
), open(sys.argv[1], "w"), indent=1)
PY
rm -f "$OUT/load-before.txt" "$OUT/load-after.txt" "$OUT/other-active-sessions-before.txt" "$OUT/other-pods-before.txt"
info "records: $RUNS ($(grep -c . "$RUNS") lines); runs given up: $failed"
echo "aggregate with: make experiment-report OUT=$OUT"
