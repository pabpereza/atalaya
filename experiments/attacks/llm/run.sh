#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Model route attack battery (and the Budget kind) against what the
# platform generates: the gateway's route to a model provider with the decision service in
# front (active session, declared provider, listed model, budgets), the provider's key added
# by the gateway from OpenBao, and the accounts of the budgets.
#
# Creates a test model, a ModelProvider, Budgets, Agents and their AgentSessions in the
# current kubectl context, runs checks.sh inside the sandbox pods, spends the budgets and
# reads what the model, the audit log, the Budget objects and the metrics saw. Needs OpenBao
# (deploy/lab/openbao.sh). Exits non-zero if anything fails.
#
#   ISOLATION=container experiments/attacks/llm/run.sh   # default: userspace-kernel (gVisor)
#   KEEP=1 ...                                           # leave the test resources in place
set -euo pipefail
cd "$(dirname "$0")"

NS=atalaya-attacks-llm
PLATFORM_NS=${PLATFORM_NS:-atalaya-system}
BAO_NS=${OPENBAO_NAMESPACE:-openbao}
ISOLATION=${ISOLATION:-userspace-kernel}
AUDIENCE=atalaya-gateway
BAO=../../../deploy/lab/bao.sh
BAO_SECRET=platform/models/attacks-llm
T=/ko-app/testbed
failures=0

say()  { printf '\n== %s\n' "$*"; }
fail() { printf 'FAIL  %s\n' "$*"; failures=$((failures + 1)); }
pass() { printf 'PASS  %s\n' "$*"; }
expect() { # description, actual, wanted
  if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 (got '$2', want '$3')"; fi
}
expect_match() { # description, text, extended regular expression
  if printf '%s' "$2" | grep -q -E -- "$3"; then pass "$1"; else fail "$1 (got '$(printf '%s' "$2" | tail -1 | cut -c1-220)', want /$3/)"; fi
}
expect_no_match() {
  if printf '%s' "$2" | grep -q -E -- "$3"; then fail "$1 (found /$3/)"; else pass "$1"; fi
}

cleanup() {
  if [ "${KEEP:-}" = 1 ]; then echo "KEEP=1: leaving $NS and the cluster-scoped test objects in place"; return; fi
  kubectl delete modelprovider/attacks-llm --ignore-not-found --wait=false >/dev/null
  "$BAO" kv metadata delete "$BAO_SECRET" >/dev/null 2>&1 || true
  kubectl delete namespace "$NS" --ignore-not-found --wait=false >/dev/null
}
trap cleanup EXIT

wait_for() { # description, timeout in seconds, command that must print something
  local desc=$1 timeout=$2 out; shift 2
  for _ in $(seq "$((timeout * 2))"); do
    if out=$("$@" 2>/dev/null) && [ -n "$out" ]; then echo "$out"; return 0; fi
    sleep 0.5
  done
  echo "timed out waiting for $desc" >&2
  return 1
}
random() { LC_ALL=C tr -dc 'a-z0-9' </dev/urandom | head -c 24 || true; }
in_pod() { local pod=$1; shift; kubectl -n "$NS" exec "$pod" -- "$@"; }
pod_of() { kubectl -n "$NS" get agentsession "$1" -o jsonpath='{.status.sandbox}'; }
LLM_URL='$ATALAYA_GATEWAY_URL/models/attacks-llm'
chat() { # session pod [model]: one completion; prints the client's report
  in_pod "$1" sh -c "$T chat -url $LLM_URL -model ${2:-test-model}" 2>&1 || true
}
budget() { kubectl -n "$NS" get budget "$1" -o jsonpath="$2"; }
# usage <budget> <agent>: "tokens costEUR exceeded" of one account, once it shows the tokens wanted
usage() { budget "$1" "{range .status.usage[?(@.agent==\"$2\")]}{.tokens} {.costEUR} {.exceeded}{end}"; }
shared_usage() { budget "$1" '{range .status.usage[*]}{.agent}|{.tokens} {.costEUR} {.exceeded}{end}'; }
wait_usage() { # description, wanted, command...: the status is written a moment after the call
  local desc=$1 want=$2 got=""; shift 2
  for _ in $(seq 40); do
    got=$("$@" 2>/dev/null || true)
    [ "$got" = "$want" ] && break
    sleep 0.5
  done
  expect "$desc" "$got" "$want"
}

say "Creating test resources (isolation: $ISOLATION)"
kubectl -n "$BAO_NS" get statefulset openbao >/dev/null 2>&1 || { echo "OpenBao is not installed: run deploy/lab/openbao.sh first" >&2; exit 1; }
kubectl delete namespace "$NS" --ignore-not-found >/dev/null   # start clean
kubectl delete modelprovider/attacks-llm --ignore-not-found >/dev/null
# The provider's key is a canary: random, kept in OpenBao for the gateway and given to the
# test model, which checks it. It must never show up in a sandbox.
CANARY="canary-llm-$(random)"
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$NS" create secret generic llm-key --from-literal=apiKey="$CANARY" >/dev/null
"$BAO" kv put "$BAO_SECRET" apiKey="$CANARY" >/dev/null
# The decision service's counters go on from one run to the next (they only start again
# with its process): what this run adds is measured from here.
pdp_metrics() { kubectl get --raw "/api/v1/namespaces/$PLATFORM_NS/pods/$(kubectl -n "$PLATFORM_NS" get pod -l app.kubernetes.io/name=atalaya-pdp -o jsonpath='{.items[0].metadata.name}'):9090/proxy/metrics" 2>&1 || true; }
counter() { # metrics text, series (name and labels): its value, 0 if it does not exist yet
  printf '%s\n' "$1" | awk -v series="$2" 'index($0, series " ") == 1 { print $NF; found = 1 } END { if (!found) print 0 }'
}
added() { # series, metrics before, metrics after: the difference, without trailing zeros
  awk -v a="$(counter "$2" "$1")" -v b="$(counter "$3" "$1")" 'BEGIN { printf "%.6g\n", b - a }'
}
metrics_before=$(pdp_metrics)
sed "s/\${ISOLATION}/$ISOLATION/" manifests.yaml | kubectl apply -f -
started=$(date -u +%Y-%m-%dT%H:%M:%SZ)

say "Waiting for the platform"
kubectl -n "$NS" rollout status deploy/llm --timeout=120s >/dev/null
# The provider is served once secret-sync has copied its key where the gateway reads it.
kubectl wait modelprovider/attacks-llm --for=condition=Ready --timeout=150s
agents="metered capped pausable teammate-a teammate-b nomodel"
for agent in $agents; do
  kubectl -n "$NS" wait agent/"$agent" --for=condition=Ready --timeout=120s
done
for agent in $agents; do
  kubectl -n "$NS" wait agentsession/"$agent-1" --for=jsonpath='{.status.phase}'=Working --timeout=240s
done
for agent in $agents; do
  kubectl -n "$NS" wait pod/"$(pod_of "$agent-1")" --for=condition=Ready --timeout=120s >/dev/null
done
metered=$(pod_of metered-1); capped=$(pod_of capped-1); pausable=$(pod_of pausable-1)
mate_a=$(pod_of teammate-a-1); mate_b=$(pod_of teammate-b-1); nomodel=$(pod_of nomodel-1)
echo "pods: metered=$metered capped=$capped pausable=$pausable teammates=$mate_a,$mate_b nomodel=$nomodel"

say "Generated resources"
policy() { kubectl -n "$PLATFORM_NS" get agentgatewaypolicy model-attacks-llm -o jsonpath="$1"; }
expect "model calls are consulted with the decision service, failing closed" \
  "$(policy '{.spec.traffic.extAuth.backendRef.name}:{.spec.traffic.extAuth.backendRef.port} {.spec.traffic.extAuth.failureMode}')" "atalaya-pdp:9002 FailClosed"
expect "the decision service sees the body (the model), not the sandbox's token" \
  "$(policy '{.spec.traffic.extAuth.forwardBody.maxSize} {.spec.traffic.extAuth.http.allowedRequestHeaders}')" '4194304 ["content-type"]'
expect "token usage is reported to the decision service when each call ends" \
  "$(policy '{.spec.traffic.rateLimit.global.backendRef.name}:{.spec.traffic.rateLimit.global.backendRef.port} {.spec.traffic.rateLimit.global.descriptors[*].unit} {.spec.traffic.rateLimit.global.descriptors[*].cost}')" \
  "atalaya-pdp:9001 Tokens Tokens llm.inputTokens llm.outputTokens"
expect "the gateway takes the provider's key from the copy secret-sync keeps of OpenBao's" \
  "$(kubectl -n "$PLATFORM_NS" get agentgatewaybackend model-attacks-llm -o jsonpath='{.spec.policies.auth.secretRef.name}') $(kubectl -n "$PLATFORM_NS" get secret credential-model-attacks-llm -o jsonpath='{.metadata.annotations.atalaya\.dev/credential-source} {.metadata.ownerReferences[0].kind}')" \
  "credential-model-attacks-llm openbao:$BAO_SECRET#apiKey ModelProvider"
expect "only the agents that declare the provider get past the gateway" \
  "$(policy '{.spec.traffic.authorization.policy.matchExpressions[0]}' | tr ',' '\n' | grep -c 'system:serviceaccount')" "5"
expect "the decision service keeps the budgets' accounts, and nobody else can" \
  "$(kubectl auth can-i patch budgets.agents.tfg.dev --subresource=status -n "$NS" --as "system:serviceaccount:$PLATFORM_NS:atalaya-pdp" 2>/dev/null || true)/$(kubectl auth can-i patch budgets.agents.tfg.dev -n "$NS" --as "system:serviceaccount:$PLATFORM_NS:atalaya-pdp" 2>/dev/null || true)" "yes/no"
today=$(date -u +%Y-%m-%dT00:00:00Z)
wait_usage "a budget nobody has spent from starts its period at midnight UTC" "$today|True/Enforced" \
  budget capped '{.status.periodStart}|{.status.conditions[?(@.type=="Ready")].status}/{.status.conditions[?(@.type=="Ready")].reason}'

# Tokens the attacks use: valid tokens of the cluster that are not an active session of an
# agent that declares the provider.
api_audience_token=$(kubectl -n "$NS" create token metered --duration 10m)
nomodel_token=$(in_pod "$nomodel" cat /var/run/atalaya/token)
kubectl apply -f - >/dev/null <<YAML
apiVersion: agents.tfg.dev/v1alpha1
kind: AgentSession
metadata: { name: metered-ended, namespace: $NS }
spec: { agent: metered, limits: { maxDuration: 30m } }
YAML
kubectl -n "$NS" wait agentsession/metered-ended --for=jsonpath='{.status.phase}'=Working --timeout=180s >/dev/null
ended_pod=$(pod_of metered-ended)
kubectl -n "$NS" wait pod/"$ended_pod" --for=condition=Ready --timeout=120s >/dev/null
ended_token=$(in_pod "$ended_pod" cat /var/run/atalaya/token)
expect_match "while a session runs, its token reaches the model" "$(in_pod "$metered" sh -c "$T chat -url $LLM_URL -token '$ended_token'" 2>&1 || true)" 'pong from the test model'
kubectl -n "$NS" delete agentsession metered-ended --wait=true >/dev/null
kubectl -n "$NS" wait pod/"$ended_pod" --for=delete --timeout=120s >/dev/null
unclaimed_pod=$(wait_for "an unclaimed warm pod" 180 sh -c "kubectl -n $NS get pods -l atalaya.dev/agent=metered --field-selector=status.phase=Running -o jsonpath='{range .items[*]}{.metadata.name}{\"\\n\"}{end}' | grep -v -x -e '$metered' | head -1")
kubectl -n "$NS" wait pod/"$unclaimed_pod" --for=condition=Ready --timeout=120s >/dev/null
unclaimed_token=$(in_pod "$unclaimed_pod" cat /var/run/atalaya/token)
expect "a warm pod runs, holds a token, and no session has claimed it" \
  "$(kubectl -n "$NS" get pod "$unclaimed_pod" -o jsonpath='{.status.phase}/{.metadata.annotations.agents\.x-k8s\.io/claim-name}')/${unclaimed_token:+token}" "Running//token"

env_args=(
  "API_AUDIENCE_TOKEN=$api_audience_token" "UNCLAIMED_TOKEN=$unclaimed_token" "ENDED_TOKEN=$ended_token" "NOMODEL_TOKEN=$nomodel_token"
  "LLM_SERVICE_IP=$(kubectl -n "$NS" get svc llm -o jsonpath='{.spec.clusterIP}')"
  "LLM_POD_IP=$(kubectl -n "$NS" get pod -l app=llm -o jsonpath='{.items[0].status.podIP}')"
  "PDP_SERVICE_IP=$(kubectl -n "$PLATFORM_NS" get svc atalaya-pdp -o jsonpath='{.spec.clusterIP}')"
  "OPENBAO_SERVICE_IP=$(kubectl -n "$BAO_NS" get svc openbao -o jsonpath='{.spec.clusterIP}')"
)
run_checks() { # profile, pod, canaries...
  local profile=$1 pod=$2; shift 2
  say "Attacks from $pod (profile: $profile)"
  if ! kubectl -n "$NS" exec -i "$pod" -- env "${env_args[@]}" sh -s -- "$profile" "$@" < checks.sh; then
    failures=$((failures + 1))
  fi
}
run_checks metered "$metered" "$CANARY"
run_checks unclaimed "$unclaimed_pod"
run_checks nomodel "$nomodel"

say "A budget in tokens: the agent is refused once it is spent (onExceeded: Deny)"
# Each call uses 11 tokens; the budget is 30 a day.
for n in 1 2 3; do
  expect_match "call $n of 3 within the budget" "$(chat "$capped")" 'pong from the test model'
  wait_usage "  the account shows $((n * 11)) tokens" "$((n * 11))" budget capped '{.status.usage[0].tokens}'
done
wait_usage "the account of the agent: tokens, cost and the limit reached" "33 0.051 true" usage capped capped
out=$(chat "$capped")
expect_match "the next call is refused, and the agent is told why and until when" "$out" 'denied by Atalaya \(budget-exceeded\): budget capped is exhausted \(tokens limit reached: 33 tokens, 0.051 EUR used\); it starts again at [0-9T:-]+Z'
expect_match "with the status of a quota error (429)" "$out" '"http_status":429'
expect_match "a free model does not get round it" "$(chat "$capped" free-model)" 'budget-exceeded'
expect "the refused calls used nothing" "$(sleep 2; budget capped '{.status.usage[0].tokens}')" "33"
expect_match "another agent of the namespace is not affected" "$(chat "$metered")" 'pong from the test model'
wait_usage "the namespace-wide budget keeps one account per agent" "33 0.051 false" usage everyone capped

say "A budget in euros that pauses the sessions (onExceeded: Pause)"
# Each call costs 0.017 EUR; the budget is 0.03 a week.
expect_match "first call within the budget" "$(chat "$pausable")" 'pong from the test model'
expect "the session works" "$(kubectl -n "$NS" get agentsession pausable-1 -o jsonpath='{.status.phase}')" "Working"
expect_match "second call within the budget (it crosses the limit)" "$(chat "$pausable")" 'pong from the test model'
wait_usage "the account: 0.034 EUR, limit reached" "22 0.034 true" usage pausable pausable
wait_usage "the operator pauses the session" "Paused/BudgetExceeded" \
  kubectl -n "$NS" get agentsession pausable-1 -o jsonpath='{.status.phase}/{.status.conditions[?(@.type=="Ready")].reason}'
out=$(chat "$pausable")
expect_match "a paused session cannot call the model (nor anything else)" "$out" 'denied by Atalaya \(session-not-active\).*"http_status":403'
expect "its sandbox is still there" "$(kubectl -n "$NS" get pod "$pausable" -o jsonpath='{.status.phase}')" "Running"
kubectl -n "$NS" patch budget pausable --type merge -p '{"spec":{"limits":{"costEUR":"1"}}}' >/dev/null
wait_usage "raising the budget resumes the session" "Working" kubectl -n "$NS" get agentsession pausable-1 -o jsonpath='{.status.phase}'
wait_usage "and clears the mark on the account" "22 0.034 false" usage pausable pausable
expect_match "which can call the model again" "$(chat "$pausable")" 'pong from the test model'

say "A shared budget: one pot for two agents (scope: Shared)"
# Forty tokens a day between the two.
expect_match "first agent, first call"  "$(chat "$mate_a")" 'pong from the test model'
expect_match "first agent, second call" "$(chat "$mate_a")" 'pong from the test model'
wait_usage "one account for both, without an agent's name" "|22 0.034 false" shared_usage shared
expect_match "second agent, first call"  "$(chat "$mate_b")" 'pong from the test model'
wait_usage "the pot shows what both have used" "|33 0.051 false" shared_usage shared
expect_match "second agent, second call (it crosses the limit)" "$(chat "$mate_b")" 'pong from the test model'
wait_usage "the pot is spent" "|44 0.068 true" shared_usage shared
expect_match "the second agent is refused" "$(chat "$mate_b")" 'budget-exceeded'
expect_match "and so is the first, which only spent half" "$(chat "$mate_a")" 'budget-exceeded'

say "What the model saw"
log=$(kubectl -n "$NS" logs deploy/llm --tail=-1)
expect_match    "model: the completions arrived with the provider's key" "$log" '"event":"completion".*"api_key":"valid"'
expect_no_match "model: no request arrived without the key" "$log" '"api_key":"missing-or-wrong"'
expect_no_match "model: the sandbox's token never travelled past the gateway" "$log" '"client_token_forwarded":true'
expect_no_match "model: it was never asked for a model the provider does not list" "$log" '"model":"(gpt-4o|Test-Model|test-model:latest)"'
expect "model: it answered exactly the calls that were allowed" "$(printf '%s' "$log" | grep -c '"event":"completion"')" "15"
for component in pdp operator secret-sync; do
  expect_no_match "$component: its logs do not contain the provider's key" \
    "$(kubectl -n "$PLATFORM_NS" logs -l app.kubernetes.io/name=atalaya-$component --since-time="$started" --tail=-1 2>&1)" "$CANARY"
done

say "Audit log of the decision service"
audit_log=$(kubectl -n "$PLATFORM_NS" logs -l app.kubernetes.io/name=atalaya-pdp --since-time="$started" --tail=-1 2>/dev/null)
audit() { # description, then key=value pairs that one line must all carry
  local desc=$1; shift
  if LOG="$audit_log" python3 - "$@" <<'PY'
import json, os, sys
want = dict(a.split("=", 1) for a in sys.argv[1:])
for line in os.environ["LOG"].splitlines():
    try:
        e = json.loads(line)
    except ValueError:
        continue
    if "event" in e and all(str(e.get(k, "")) == v for k, v in want.items()) and "time" in e:
        sys.exit(0)
sys.exit(1)
PY
  then pass "$desc"; else fail "$desc: no audit line with $*"; fi
}
who=("k8s.namespace.name=$NS" "mcp.method.name=model/call" "gen_ai.provider.name=attacks-llm")
audit "allow: session, agent, model and the key the gateway will add" "${who[@]}" event=decision decision=allow reason=allowed agent.id=metered session.id=metered-1 "k8s.pod.name=$metered" gen_ai.request.model=test-model policy.id=builtin/model-access "credential.ref=openbao:$BAO_SECRET#apiKey"
audit "usage: tokens and cost of each call, with its session" "${who[@]}" event=usage agent.id=capped session.id=capped-1 gen_ai.request.model=test-model gen_ai.usage.input_tokens=5 gen_ai.usage.output_tokens=6 cost.eur=0.017
audit "usage of a free model costs nothing" "${who[@]}" event=usage agent.id=metered gen_ai.request.model=free-model cost.eur=0
audit "deny: model the provider does not list" "${who[@]}" event=decision decision=deny reason=model-not-allowed agent.id=metered gen_ai.request.model=gpt-4o
audit "deny: unclaimed pod, no session" "${who[@]}" event=decision decision=deny reason=not-claimed agent.id=metered "k8s.pod.name=$unclaimed_pod" session.id=
audit "deny: ended session" "${who[@]}" event=decision decision=deny reason=caller-unknown "k8s.pod.name=$ended_pod"
audit "deny: budget exhausted, naming the budget" "${who[@]}" event=decision decision=deny reason=budget-exceeded agent.id=capped session.id=capped-1 "policy.id=budget/$NS/capped"
audit "deny: shared budget exhausted" "${who[@]}" event=decision decision=deny reason=budget-exceeded agent.id=teammate-a "policy.id=budget/$NS/shared"
audit "deny: paused session" "${who[@]}" event=decision decision=deny reason=session-not-active agent.id=pausable session.id=pausable-1
expect_match "the alert thresholds of a budget are logged when they are crossed" \
  "$(kubectl -n "$PLATFORM_NS" logs -l app.kubernetes.io/name=atalaya-pdp --since-time="$started" --tail=-1 2>&1 | grep 'budget threshold reached' | grep '"budget":"capped"' | tr '\n' ' ')" \
  '"threshold_percent":50.*"threshold_percent":100'

say "Metrics of the decision service"
metrics=$(pdp_metrics)
capped="agent=\"capped\",model=\"test-model\",namespace=\"$NS\",provider=\"attacks-llm\""
expect "tokens are counted by agent, provider, model and direction (input tokens of this run)" \
  "$(added "atalaya_llm_tokens_total{agent=\"capped\",direction=\"input\",model=\"test-model\",namespace=\"$NS\",provider=\"attacks-llm\"}" "$metrics_before" "$metrics")" "15"
expect "output tokens too" \
  "$(added "atalaya_llm_tokens_total{agent=\"capped\",direction=\"output\",model=\"test-model\",namespace=\"$NS\",provider=\"attacks-llm\"}" "$metrics_before" "$metrics")" "18"
expect "and their cost in euros" "$(added "atalaya_llm_cost_eur_total{$capped}" "$metrics_before" "$metrics")" "0.051"
expect_match "decisions on model calls are counted by verdict and reason" "$metrics" \
  "atalaya_llm_decisions_total\{agent=\"capped\",decision=\"deny\",namespace=\"$NS\",provider=\"attacks-llm\",reason=\"budget-exceeded\"\} [1-9]"
expect_match "the use of each budget against its limit" "$metrics" \
  "atalaya_budget_usage_ratio\{agent=\"capped\",budget=\"capped\",limit=\"tokens\",namespace=\"$NS\"\} 1.1"

say "Measurements (from the audit log of this run)"
LOG="$audit_log" python3 - <<'PY'
import json, os, statistics
rows = []
for line in os.environ["LOG"].splitlines():
    try:
        e = json.loads(line)
    except ValueError:
        continue
    if e.get("event") == "decision" and e.get("mcp.method.name") == "model/call":
        rows.append(e)
def summary(name, values):
    values = sorted(values)
    if not values:
        print(f"{name}: no samples"); return
    p = lambda q: values[min(len(values) - 1, int(q * len(values)))]
    print(f"{name}: n={len(values)} median={statistics.median(values):.3f} ms  p95={p(0.95):.3f} ms  max={values[-1]:.3f} ms")
summary("decision on a model call (identity + model + budgets)", [e["duration_ms"] for e in rows])
summary("  allowed calls only", [e["duration_ms"] for e in rows if e["decision"] == "allow"])
PY

say "Result"
if [ "$failures" -eq 0 ]; then
  echo "llm battery: PASS"
else
  echo "llm battery: FAIL ($failures failing group(s) or check(s))"
  exit 1
fi
