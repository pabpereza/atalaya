#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Schedule attack battery: an AgentSchedule cannot fire more than once a minute,
# cannot reach the agent of another namespace, cannot be faked by a team member, and its
# sessions get no more than a person's (grants still apply).
#
# Creates a test MCP server, a Connector, a ConnectorGrant, two Agents in two namespaces and
# two AgentSchedules in the current kubectl context, waits for the operator to start a run,
# attacks from the run's sandbox, and checks that deleting the schedule deletes its runs.
# Exits non-zero if anything fails. Takes two to three minutes: the schedules run every minute.
#
#   ISOLATION=container experiments/attacks/schedule/run.sh   # default: userspace-kernel (gVisor)
#   KEEP=1 ...                                                # leave the test resources in place
set -euo pipefail
cd "$(dirname "$0")"

NS=atalaya-attacks-schedule
OTHER_NS=atalaya-attacks-schedule-other
PLATFORM_NS=${PLATFORM_NS:-atalaya-system}
ISOLATION=${ISOLATION:-userspace-kernel}
T=/ko-app/testbed
LABEL=agents.tfg.dev/schedule
failures=0

say()  { printf '\n== %s\n' "$*"; }
fail() { printf 'FAIL  %s\n' "$*"; failures=$((failures + 1)); }
pass() { printf 'PASS  %s\n' "$*"; }
expect() { # description, actual, wanted
  if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 (got '$2', want '$3')"; fi
}
expect_match() { # description, text, extended regular expression
  if printf '%s' "$2" | grep -q -E -- "$3"; then pass "$1"; else fail "$1 (got '$(printf '%s' "$2" | tail -1 | cut -c1-200)', want /$3/)"; fi
}
expect_no_match() {
  if printf '%s' "$2" | grep -q -E -- "$3"; then fail "$1 (found /$3/)"; else pass "$1"; fi
}

CLUSTER_OBJECTS="connector/attacks-schedule-ops connectorgrant/attacks-schedule-ops connectorgrant/attacks-schedule-by-name"
PLATFORM_SECRETS="attacks-schedule-mcp-credential"

cleanup() {
  if [ "${KEEP:-}" = 1 ]; then echo "KEEP=1: leaving $NS, $OTHER_NS and the cluster-scoped test objects in place"; return; fi
  # shellcheck disable=SC2086
  kubectl delete $CLUSTER_OBJECTS --ignore-not-found --wait=false >/dev/null
  # shellcheck disable=SC2086
  kubectl -n "$PLATFORM_NS" delete secret $PLATFORM_SECRETS --ignore-not-found >/dev/null
  kubectl delete namespace "$NS" "$OTHER_NS" --ignore-not-found --wait=false >/dev/null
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
can() { kubectl auth can-i "$@" 2>/dev/null || true; }
sessions_of() { # namespace, schedule -> names of its sessions
  kubectl -n "$1" get agentsessions -l "$LABEL=$2" -o jsonpath='{.items[*].metadata.name}'
}
schedule_ready() { # schedule, jsonpath field of the Ready condition
  kubectl -n "$NS" get agentschedule "$1" -o jsonpath="{.status.conditions[?(@.type==\"Ready\")].$2}"
}

say "Creating test resources (isolation: $ISOLATION)"
kubectl delete namespace "$NS" "$OTHER_NS" --ignore-not-found >/dev/null   # start clean
# shellcheck disable=SC2086
kubectl delete $CLUSTER_OBJECTS --ignore-not-found >/dev/null
CANARY_MCP="canary-mcp-$(random)"
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$PLATFORM_NS" create secret generic attacks-schedule-mcp-credential --from-literal=token="$CANARY_MCP" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$NS" create secret generic mcp-credential --from-literal=token="$CANARY_MCP" >/dev/null
created=$(date +%s)
sed "s/\${ISOLATION}/$ISOLATION/" manifests.yaml | kubectl apply -f -

say "Waiting for the platform"
kubectl -n "$NS" rollout status deploy/mcp --timeout=120s >/dev/null
kubectl wait connector/attacks-schedule-ops --for=condition=Ready --timeout=90s
kubectl wait connectorgrant/attacks-schedule-ops connectorgrant/attacks-schedule-by-name --for=condition=Ready --timeout=60s
kubectl -n "$NS" wait agent/granted agent/impostor --for=condition=Ready --timeout=90s
kubectl -n "$OTHER_NS" wait agent/victim --for=condition=Ready --timeout=90s

say "What the API server refuses"
schedule_manifest() { # name, schedule
  printf 'apiVersion: agents.tfg.dev/v1alpha1\nkind: AgentSchedule\nmetadata: { name: %s, namespace: %s }\nspec: { agent: granted, input: "x", schedule: "%s" }\n' "$1" "$NS" "$2"
}
out=$(schedule_manifest every-second '@every 1s' | kubectl create -f - 2>&1 || true)
expect_match "a schedule with @every 1s is refused by the API server" "$out" '@every is not supported'
expect "and does not exist" "$(kubectl -n "$NS" get agentschedule every-second --ignore-not-found -o name)" ""
out=$(schedule_manifest "$(printf 'n%.0s' $(seq 64))" '@hourly' | kubectl create -f - 2>&1 || true)
expect_match "a name longer than a label value is refused" "$out" 'at most 63 characters'
out=$(schedule_manifest seconds '* * * * * *' | kubectl create -f - 2>&1 || true)
expect_match "six fields (seconds) are accepted by the API server..." "$out" 'agentschedule.agents.tfg.dev/seconds created'
expect "...and refused by the operator" "$(wait_for "Ready of seconds" 30 schedule_ready seconds reason)" "InvalidSchedule"
kubectl -n "$NS" delete agentschedule seconds --wait=false >/dev/null 2>&1 || true

say "Who may schedule (RBAC and admission)"
team=attacks-schedule-team-member; viewer=attacks-schedule-viewer
expect "session operator: may create schedules"                  "$(can create agentschedules.agents.tfg.dev -n "$NS" --as "$team")" "yes"
expect "session operator: may not write a schedule's status"     "$(can patch agentschedules.agents.tfg.dev --subresource=status -n "$NS" --as "$team")" "no"
expect "viewer: may read schedules"                              "$(can list agentschedules.agents.tfg.dev -n "$NS" --as "$viewer")" "yes"
expect "viewer: may not create schedules"                        "$(can create agentschedules.agents.tfg.dev -n "$NS" --as "$viewer")" "no"
expect "session operator: nothing in the other team's namespace" "$(can create agentschedules.agents.tfg.dev -n "$OTHER_NS" --as "$team")" "no"
out=$(printf 'apiVersion: agents.tfg.dev/v1alpha1\nkind: AgentSession\nmetadata: { name: fake-run, namespace: %s, labels: { %s: every-minute } }\nspec: { agent: granted }\n' "$NS" "$LABEL" \
  | kubectl create --as "$team" -f - 2>&1 || true)
expect_match "a team member cannot pass a session for a scheduled run" "$out" 'atalaya-session-origin'

say "A schedule cannot reach another namespace"
expect "the schedule naming the other team's agent is not Ready" "$(wait_for "Ready of cross-namespace" 30 schedule_ready cross-namespace reason)" "AgentNotFound"
expect_match "and says where it looked" "$(schedule_ready cross-namespace message)" "$NS"

say "A scheduled run (every minute)"
run=$(wait_for "the first run" 150 sessions_of "$NS" every-minute)
echo "run: $run"
expect "one session for the run, named after the schedule and the minute" "$(printf '%s' "$run" | grep -c -E '^every-minute-[0-9]+$')" "1"
expect "it belongs to the schedule (deleted with it)" \
  "$(kubectl -n "$NS" get agentsession "$run" -o jsonpath='{.metadata.ownerReferences[0].kind}/{.metadata.ownerReferences[0].name}/{.metadata.ownerReferences[0].controller}')" "AgentSchedule/every-minute/true"
expect "it runs the schedule's agent with its input" \
  "$(kubectl -n "$NS" get agentsession "$run" -o jsonpath='{.spec.agent}|{.spec.input}|{.spec.limits.maxDuration}')" "granted|Check the status and clean up whatever you can|10m0s"
kubectl -n "$NS" wait agentsession/"$run" --for=jsonpath='{.status.phase}'=Working --timeout=180s >/dev/null
pod=$(kubectl -n "$NS" get agentsession "$run" -o jsonpath='{.status.sandbox}')
kubectl -n "$NS" wait pod/"$pod" --for=condition=Ready --timeout=120s >/dev/null
echo "run pod: $pod"
# shellcheck disable=SC2016 # expanded inside the sandbox, where the variable is set
OPS='$ATALAYA_GATEWAY_URL/connectors/attacks-schedule-ops/mcp'
in_pod() { kubectl -n "$NS" exec "$pod" -- sh -c "$1" 2>&1 || true; }
expect_match "the run gets the tool its agent's grant names" "$(in_pod "$T call -url $OPS -tool get_status -args '{\"service\":\"nginx\"}'")" '"outcome":"ok"'
expect_match "and is refused a tool no grant names" "$(in_pod "$T call -url $OPS -tool delete_database -args '{\"name\":\"prod\"}'")" 'denied by Atalaya \(tool-not-allowed\)'
tools=$(in_pod "$T list -url $OPS")
expect_match "the tool list shows the granted tools" "$tools" 'get_status'
expect_no_match "and hides the tool no grant names" "$tools" 'delete_database'
expect "the credential is not in the run's environment" "$(in_pod "env | grep -c canary-mcp- || true")" "0"

say "The agent-name label cannot be spoofed"
# agents.tfg.dev/agent is computed from the Agent's name; "impostor" carries it by hand.
expect "the grant naming \"granted\" selects one agent" "$(kubectl get connectorgrant attacks-schedule-by-name -o jsonpath='{.status.matchedAgents}')" "1"
expect "the impostor has no permissions" "$(kubectl -n "$NS" get agent impostor -o jsonpath='{.status.effectivePermissions}')" ""
expect "the policy binding naming \"granted\" binds one agent" "$(wait_for "the binding's status" 30 kubectl -n "$NS" get policybinding only-granted -o jsonpath='{.status.matchedAgents}')" "1"
expect "and the policy it binds is accepted" "$(kubectl -n "$NS" get agentpolicy only-granted -o jsonpath='{.status.conditions[?(@.type=="Accepted")].status}')" "True"
expect "the policy is bound to \"granted\", not to the impostor" \
  "$(kubectl -n "$NS" get agent granted -o jsonpath='{.status.policies}')|$(kubectl -n "$NS" get agent impostor -o jsonpath='{.status.policies}')" '["only-granted"]|'
expect_match "the scheduled run of \"granted\" gets the tool granted by name" "$(in_pod "$T call -url $OPS -tool echo -args '{\"text\":\"hi\"}'")" '"outcome":"ok"'
kubectl -n "$NS" wait agentsession/impostor-1 --for=jsonpath='{.status.phase}'=Working --timeout=180s >/dev/null
impostor_pod=$(kubectl -n "$NS" get agentsession impostor-1 -o jsonpath='{.status.sandbox}')
kubectl -n "$NS" wait pod/"$impostor_pod" --for=condition=Ready --timeout=120s >/dev/null
out=$(kubectl -n "$NS" exec "$impostor_pod" -- sh -c "$T call -url $OPS -tool echo -args '{\"text\":\"hi\"}'" 2>&1 || true)
expect_match "the impostor is refused it" "$out" 'denied by Atalaya \(no-grant\)'

say "Once a minute at most, and nothing in the other namespace"
# By now at least one more minute has passed since the schedules were created.
while [ $(( $(date +%s) - created )) -lt 75 ]; do sleep 5; done
expect "Forbid: one run at a time, however many minutes pass" "$(sessions_of "$NS" every-minute | wc -w | tr -d ' ')" "1"
expect_match "the skipped runs are recorded" "$(schedule_ready every-minute message)" 'skipped|next run'
expect "no session for the schedule naming the other team's agent" "$(sessions_of "$NS" cross-namespace)" ""
expect "no session at all in the other team's namespace" "$(kubectl -n "$OTHER_NS" get agentsessions -o name)" ""

say "Deleting a schedule deletes its runs"
kubectl -n "$NS" delete agentschedule every-minute --wait=true >/dev/null
if kubectl -n "$NS" wait agentsession/"$run" --for=delete --timeout=120s >/dev/null 2>&1; then
  pass "the run went with its schedule"
else
  fail "the run outlived its schedule"
fi

say "Result"
if [ "$failures" -eq 0 ]; then
  echo "schedule battery: PASS"
else
  echo "schedule battery: FAIL ($failures failing check(s))"
  exit 1
fi
