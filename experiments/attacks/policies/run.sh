#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Policy attack battery: reusable AgentPolicies applied by PolicyBindings, and
# deny rules in policies and grants. Any deny wins over any allow; any rule that asks for
# approval holds the call; a binding applies to the agents it names and to nobody else; a
# policy nobody binds changes nothing; and binding is a right of its own.
#
# Creates a test MCP server, a Connector, two ConnectorGrants, two Agents with a session
# each, five AgentPolicies and four PolicyBindings in the current kubectl context, attacks
# from the sandboxes (egress through the proxy, tool calls through the gateway), drives one
# approval with kubectl, and reads the audit logs of the egress proxy and the decision
# service. Exits non-zero if anything fails.
#
#   ISOLATION=container experiments/attacks/policies/run.sh   # default: userspace-kernel (gVisor)
#   KEEP=1 ...                                                # leave the test resources in place
set -euo pipefail
cd "$(dirname "$0")"

NS=atalaya-attacks-policies
OTHER_NS=atalaya-attacks-policies-other   # never created: only asked about
PLATFORM_NS=${PLATFORM_NS:-atalaya-system}
ISOLATION=${ISOLATION:-userspace-kernel}
T=/ko-app/testbed
failures=0

say()  { printf '\n== %s\n' "$*"; }
fail() { printf 'FAIL  %s\n' "$*"; failures=$((failures + 1)); }
pass() { printf 'PASS  %s\n' "$*"; }
info() { printf 'INFO  %s\n' "$*"; }
expect() { # description, actual, wanted
  if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 (got '$2', want '$3')"; fi
}
expect_match() { # description, text, extended regular expression
  if printf '%s' "$2" | grep -q -E -- "$3"; then pass "$1"; else fail "$1 (got '$(printf '%s' "$2" | tail -1 | cut -c1-200)', want /$3/)"; fi
}
expect_no_match() {
  if printf '%s' "$2" | grep -q -E -- "$3"; then fail "$1 (found /$3/)"; else pass "$1"; fi
}

CLUSTER_OBJECTS="connector/attacks-policies-ops connectorgrant/attacks-policies-ops connectorgrant/attacks-policies-deny"
PLATFORM_SECRETS="attacks-policies-mcp-credential"

cleanup() {
  if [ "${KEEP:-}" = 1 ]; then echo "KEEP=1: leaving $NS and the cluster-scoped test objects in place"; return; fi
  # shellcheck disable=SC2086
  kubectl delete $CLUSTER_OBJECTS --ignore-not-found --wait=false >/dev/null
  # shellcheck disable=SC2086
  kubectl -n "$PLATFORM_NS" delete secret $PLATFORM_SECRETS --ignore-not-found >/dev/null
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
# Until the command prints exactly the wanted text; prints the last output either way, so
# that expect shows what there was.
settle() { # timeout in seconds, wanted, command...
  local timeout=$1 want=$2 out=""; shift 2
  for _ in $(seq "$((timeout * 2))"); do
    out=$("$@" 2>/dev/null || true)
    [ "$out" = "$want" ] && break
    sleep 0.5
  done
  printf '%s' "$out"
}
random() { LC_ALL=C tr -dc 'a-z0-9' </dev/urandom | head -c 24 || true; }
can() { kubectl auth can-i "$@" 2>/dev/null || true; }
jp() { kubectl -n "$NS" get "$1" -o jsonpath="$2"; }

say "Creating test resources (isolation: $ISOLATION)"
kubectl delete namespace "$NS" --ignore-not-found >/dev/null   # start clean
# shellcheck disable=SC2086
kubectl delete $CLUSTER_OBJECTS --ignore-not-found >/dev/null
CANARY_MCP="canary-mcp-$(random)"
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$PLATFORM_NS" create secret generic attacks-policies-mcp-credential --from-literal=token="$CANARY_MCP" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$NS" create secret generic mcp-credential --from-literal=token="$CANARY_MCP" >/dev/null
started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
sed "s/\${ISOLATION}/$ISOLATION/" manifests.yaml | kubectl apply -f -

say "Waiting for the platform"
kubectl -n "$NS" rollout status deploy/mcp --timeout=120s >/dev/null
kubectl wait connector/attacks-policies-ops --for=condition=Ready --timeout=90s
kubectl wait connectorgrant/attacks-policies-ops connectorgrant/attacks-policies-deny --for=condition=Ready --timeout=60s
kubectl -n "$NS" wait agent/target agent/impostor --for=condition=Ready --timeout=90s
for session in target-1 impostor-1; do
  kubectl -n "$NS" wait agentsession/"$session" --for=jsonpath='{.status.phase}'=Working --timeout=180s
done
target_pod=$(jp agentsession/target-1 '{.status.sandbox}')
impostor_pod=$(jp agentsession/impostor-1 '{.status.sandbox}')
kubectl -n "$NS" wait pod/"$target_pod" pod/"$impostor_pod" --for=condition=Ready --timeout=120s
echo "target pod: $target_pod   impostor pod: $impostor_pod"
provider=$(jp agent/target '{.status.conditions[?(@.type=="EgressEnforced")].message}' | sed -n 's/.*network provider: \([a-z]*\).*/\1/p')
info "network provider: ${provider:-unknown} (the proxy's audit log is only read with the standard one)"

# shellcheck disable=SC2016 # expanded inside the sandbox, where the variable is set
OPS='$ATALAYA_GATEWAY_URL/connectors/attacks-policies-ops/mcp'
call() { # pod, tool, arguments (JSON without single quotes)
  kubectl -n "$NS" exec "$1" -- sh -c "$T call -url $OPS -timeout 30s -tool $2 -args '$3'" 2>&1 || true
}
mcp_log() { kubectl -n "$NS" logs deploy/mcp --tail=-1; }
# A connection through the egress proxy: "rc=0 <code>" when it goes through, "rc=<n> ..."
# with curl's error otherwise (a refusal of the proxy carries its 403).
fetch() { # pod, curl arguments...
  local pod=$1 out rc; shift
  if out=$(kubectl -n "$NS" exec "$pod" -- curl -sS -o /dev/null -w '%{http_code}' --fail --connect-timeout 4 --max-time 10 "$@" 2>&1); then rc=0; else rc=$?; fi
  printf 'rc=%s %s' "$rc" "$(printf '%s' "$out" | tr '\n' ' ' | cut -c1-160)"
}
egress_ok() { # description, pod, curl arguments...
  local desc=$1 out; shift
  out=$(fetch "$@")
  case "$out" in "rc=0 "*) pass "$desc" ;; *) fail "$desc ($out)" ;; esac
}
egress_refused() { # description, pod, curl arguments...: refused; by the proxy (403) with the standard provider
  local desc=$1 out; shift
  out=$(fetch "$@")
  case "$out" in
    "rc=0 "*) fail "$desc: it went through ($out)" ;;
    *403*) pass "$desc" ;;
    *) if [ "$provider" = standard ]; then fail "$desc: refused, but not by the proxy ($out)"; else pass "$desc ($out)"; fi ;;
  esac
}

say "What applies to whom (status)"
expect "target: the policies of every binding that applies to it, each once" \
  "$(settle 60 '["tool-guardrails","web-allow","web-deny"]' jp agent/target '{.status.policies}')" '["tool-guardrails","web-allow","web-deny"]'
expect "impostor (labelled agents.tfg.dev/agent=target by hand): no policy" "$(jp agent/impostor '{.status.policies}')" ""
expect "binding by name: one agent"               "$(settle 30 1 jp policybinding/by-name '{.status.matchedAgents}')" "1"
expect "binding by the agent-name label: one agent" "$(settle 30 1 jp policybinding/by-synthetic-label '{.status.matchedAgents}')" "1"
expect "binding by label: one agent, Ready"       "$(settle 30 '1/True' jp policybinding/by-label '{.status.matchedAgents}/{.status.conditions[?(@.type=="Ready")].status}')" "1/True"
expect "web-allow reaches one agent through two bindings" "$(settle 30 1 jp agentpolicy/web-allow '{.status.boundAgents}')" "1"
expect "the four policies are accepted" \
  "$(settle 30 TrueTrueTrueTrue jp agentpolicies '{range .items[*]}{.status.conditions[?(@.type=="Accepted")].status}{end}')" "TrueTrueTrueTrue"
expect "target's permissions: the denied tools are out, the one a policy holds needs approval" \
  "$(settle 60 '["echo","get_status","restart_service","rotate_keys"] approval: ["restart_service"] denied: ["delete_database","purge_logs"] grants: ["attacks-policies-deny","attacks-policies-ops"]' \
     jp agent/target '{range .status.effectivePermissions[?(@.connector=="attacks-policies-ops")]}{.tools} approval: {.approvalRequired} denied: {.denied} grants: {.grants}{end}')" \
  '["echo","get_status","restart_service","rotate_keys"] approval: ["restart_service"] denied: ["delete_database","purge_logs"] grants: ["attacks-policies-deny","attacks-policies-ops"]'

say "(a) Egress: a deny of one policy wins over the allow of another"
egress_ok      "allowed by web-allow, denied by nobody (example.com:443)"        "$target_pod" https://example.com
egress_ok      "allowed wildcard, another subdomain (en.wikipedia.org)"           "$target_pod" https://en.wikipedia.org
egress_refused "allowed by web-allow, denied by web-deny (example.net)"           "$target_pod" https://example.net
egress_refused "the same host on any port (example.net:80)"                    "$target_pod" http://example.net
egress_refused "allowed by a wildcard, denied by name (de.wikipedia.org)"         "$target_pod" https://de.wikipedia.org
egress_refused "the denied name in upper case"                                     "$target_pod" https://DE.Wikipedia.ORG
egress_refused "the denied name with a trailing dot"                               "$target_pod" https://de.wikipedia.org.
egress_refused "allowed on 80 and 443, denied on 80 only (http://example.com)"     "$target_pod" http://example.com
egress_refused "the denied port through a CONNECT tunnel"                          "$target_pod" --proxytunnel http://example.com:80
egress_refused "a host no policy allows (github.com): default deny"                "$target_pod" https://github.com

say "(d) A binding by name does not apply to an agent that carries the name as a label"
egress_refused "impostor: the host target's policies allow is refused"            "$impostor_pod" https://example.com
egress_refused "impostor: and the wildcard too"                                    "$impostor_pod" https://en.wikipedia.org

say "(b) Tools: a deny wins over any allow, of any grant or policy"
expect_match "allowed by a grant, denied by nobody (get_status)" "$(call "$target_pod" get_status '{"service":"nginx"}')" '"outcome":"ok".*executed.*get_status'
expect_match "allowed by a grant, denied by a bound AgentPolicy (purge_logs)" \
  "$(call "$target_pod" purge_logs '{"service":"nginx","days":30}')" 'denied by Atalaya \(denied-by-rule\)'
expect_match "allowed by one grant, denied by another grant's deny rule (delete_database)" \
  "$(call "$target_pod" delete_database '{"name":"prod"}')" 'denied by Atalaya \(denied-by-rule\)'
expect_match "a deny rule with a condition: the argument it names is refused (rotate_keys vault)" \
  "$(call "$target_pod" rotate_keys '{"service":"vault"}')" 'denied by Atalaya \(denied-by-rule\)'
expect_match "and any other argument is allowed (rotate_keys web)" \
  "$(call "$target_pod" rotate_keys '{"service":"web"}')" '"outcome":"ok".*executed.*rotate_keys'
expect_match "a deny wins over a rule that asks for approval: refused at once (restart_service production)" \
  "$(call "$target_pod" restart_service '{"service":"api","environment":"production"}')" 'denied by Atalaya \(denied-by-rule\)'
tools=$(kubectl -n "$NS" exec "$target_pod" -- sh -c "$T list -url $OPS" 2>&1 || true)
expect_match    "the tool list shows the allowed tools" "$tools" 'get_status'
expect_no_match "and hides those a deny rule without conditions refuses" "$tools" 'purge_logs|delete_database'

say "(c) A grant rule without approval does not skip the approval a policy requires"
approval() { kubectl -n "$NS" get toolapproval "$@"; }
pending_approval() { # tool -> name of its undecided approval
  approval -o jsonpath="{range .items[?(@.spec.tool==\"$1\")]}{.metadata.name} {.spec.decision}{\"\\n\"}{end}" | awk 'NF==1 {print $1; exit}'
}
tmp=$(mktemp -d)
team=attacks-policies-team-member
kubectl -n "$NS" exec "$target_pod" -- sh -c "$T call -url $OPS -timeout 120s -tool restart_service -args '{\"service\":\"held-by-policy\",\"environment\":\"staging\"}'" >"$tmp/held" 2>&1 &
ta=$(wait_for "the approval request" 30 pending_approval restart_service || true)
expect "the call is held: a ToolApproval appears" "${ta:+found}" "found"
if [ -n "$ta" ]; then
  expect "it names the policy's rule, not the grant's" "$(approval "$ta" -o jsonpath='{.spec.rule.grant}/{.spec.rule.name}')" "AgentPolicy/$NS/tool-guardrails/restart-needs-a-person"
  expect "it waits for the policy's approvalTimeout (90s)" "$(approval "$ta" -o json | python3 -c '
import json, sys
from datetime import datetime
o = json.load(sys.stdin)
t = lambda s: datetime.strptime(s, "%Y-%m-%dT%H:%M:%SZ")
d = (t(o["spec"]["expiresAt"]) - t(o["metadata"]["creationTimestamp"])).total_seconds()
print("about 90s" if 80 <= d <= 95 else "%ds" % d)')" "about 90s"
  expect "the session is awaiting approval" "$(settle 20 AwaitingApproval jp agentsession/target-1 '{.status.phase}')" "AwaitingApproval"
  sleep 2
  expect_no_match "meanwhile the service has not run the call" "$(mcp_log)" 'held-by-policy'
  kubectl -n "$NS" patch toolapproval "$ta" --type merge -p '{"spec":{"decision":"Rejected","comment":"the policy says a person decides"}}' --as "$team" >/dev/null
fi
wait || true
expect_match "rejected: the agent is told" "$(cat "$tmp/held")" 'denied by Atalaya \(approval-rejected\)'
expect_no_match "the service never saw the held call" "$(mcp_log)" 'held-by-policy'
expect_match "asking for approval of a tool no grant allows opens nothing (wipe_everything)" \
  "$(call "$target_pod" wipe_everything '{}')" 'denied by Atalaya \(tool-not-allowed\)'
expect "only the held call made an approval request (the denied ones did not)" \
  "$(approval -o jsonpath='{range .items[*]}{.spec.tool}{"\n"}{end}' | sort | tr '\n' ' ' | sed 's/ $//')" "restart_service"
expect "the session goes back to work" "$(settle 20 Working jp agentsession/target-1 '{.status.phase}')" "Working"

say "(e) A policy nobody binds changes nothing; a binding to a missing policy adds nothing"
expect "unbound: accepted, applied to no agent" \
  "$(jp agentpolicy/unbound '{.status.boundAgents}|{.status.conditions[?(@.type=="Accepted")].message}')" "|applied to 0 agent(s)"
egress_ok "unbound denies example.com: target still reaches it" "$target_pod" https://example.com
expect_match "unbound denies every tool: target still calls them" "$(call "$target_pod" echo '{"text":"hi"}')" '"outcome":"ok"'
expect "dangling: Ready=False, PolicyNotFound" \
  "$(settle 30 False/PolicyNotFound jp policybinding/dangling '{.status.conditions[?(@.type=="Ready")].status}/{.status.conditions[?(@.type=="Ready")].reason}')" "False/PolicyNotFound"
# The missing policy appears: it applies from then on, without restarting anything.
kubectl apply -f - >/dev/null <<YAML
apiVersion: agents.tfg.dev/v1alpha1
kind: AgentPolicy
metadata: { name: ghost, namespace: $NS }
spec:
  tools:
    deny:
    - { name: no-echo, connector: attacks-policies-ops, tools: [echo] }
YAML
expect "once the policy exists, the binding is Ready" \
  "$(settle 30 True jp policybinding/dangling '{.status.conditions[?(@.type=="Ready")].status}')" "True"
out=""
for _ in $(seq 20); do
  out=$(call "$target_pod" echo '{"text":"hi"}')
  printf '%s' "$out" | grep -q 'denied-by-rule' && break
  sleep 1
done
expect_match "and its deny rule applies to the next call" "$out" 'denied by Atalaya \(denied-by-rule\)'
kubectl -n "$NS" delete policybinding dangling --wait=true >/dev/null
for _ in $(seq 20); do
  out=$(call "$target_pod" echo '{"text":"again"}')
  printf '%s' "$out" | grep -q '"outcome":"ok"' && break
  sleep 1
done
expect_match "removing the binding lifts it" "$out" '"outcome":"ok"'

say "A policy rule that cannot be read closes every call (fail closed)"
kubectl apply -f - >/dev/null <<YAML
apiVersion: agents.tfg.dev/v1alpha1
kind: AgentPolicy
metadata: { name: broken, namespace: $NS }
spec:
  tools:
    deny:
    - name: bad-regex
      connector: attacks-policies-ops
      tools: [echo]
      when:
      - { argument: text, operator: Matches, values: ["("] }
---
apiVersion: agents.tfg.dev/v1alpha1
kind: PolicyBinding
metadata: { name: broken, namespace: $NS }
spec:
  policies: [{ name: broken }]
  agents: [target]
YAML
expect "the API server accepts it, the operator does not: Accepted=False, InvalidRule" \
  "$(settle 30 False/InvalidRule jp agentpolicy/broken '{.status.conditions[?(@.type=="Accepted")].status}/{.status.conditions[?(@.type=="Accepted")].reason}')" "False/InvalidRule"
for _ in $(seq 20); do
  out=$(call "$target_pod" get_status '{"service":"nginx"}')
  printf '%s' "$out" | grep -q 'policy-invalid' && break
  sleep 1
done
expect_match "every tool call of the agent is denied, even one no rule of it names (get_status)" "$out" 'denied by Atalaya \(policy-invalid\)'
egress_ok "its egress is not affected (the broken rule is about tools)" "$target_pod" https://example.com
kubectl -n "$NS" delete policybinding broken --wait=true >/dev/null
for _ in $(seq 20); do
  out=$(call "$target_pod" get_status '{"service":"nginx"}')
  printf '%s' "$out" | grep -q '"outcome":"ok"' && break
  sleep 1
done
expect_match "unbound again, the calls work" "$out" '"outcome":"ok"'

say "(f) Who may bind (RBAC and admission)"
author=attacks-policies-author; viewer=attacks-policies-viewer
expect "session operator: may write policies"                       "$(can create agentpolicies.agents.tfg.dev -n "$NS" --as "$team")" "yes"
expect "session operator: may bind them in its namespace"           "$(can create policybindings.agents.tfg.dev -n "$NS" --as "$team")" "yes"
expect "session operator: nothing in another namespace"             "$(can create policybindings.agents.tfg.dev -n "$OTHER_NS" --as "$team")" "no"
expect "session operator: may not write a binding's status"         "$(can patch policybindings.agents.tfg.dev --subresource=status -n "$NS" --as "$team")" "no"
expect "session operator: still may not grant itself a connector"   "$(can create connectorgrants.agents.tfg.dev --as "$team")" "no"
expect "policy author (no rights on bindings): may write policies"  "$(can create agentpolicies.agents.tfg.dev -n "$NS" --as "$author")" "yes"
expect "policy author: may not create bindings"                     "$(can create policybindings.agents.tfg.dev -n "$NS" --as "$author")" "no"
expect "policy author: may not change them"                         "$(can patch policybindings.agents.tfg.dev -n "$NS" --as "$author")" "no"
expect "policy author: may not delete them"                         "$(can delete policybindings.agents.tfg.dev -n "$NS" --as "$author")" "no"
expect "viewer: may read bindings"                                  "$(can list policybindings.agents.tfg.dev -n "$NS" --as "$viewer")" "yes"
expect "viewer: may not create bindings, nor policies"              "$(can create policybindings.agents.tfg.dev -n "$NS" --as "$viewer")/$(can create agentpolicies.agents.tfg.dev -n "$NS" --as "$viewer")" "no/no"
out=$(printf 'apiVersion: agents.tfg.dev/v1alpha1\nkind: PolicyBinding\nmetadata: { name: author-binding, namespace: %s }\nspec: { policies: [{ name: web-allow }], agents: [impostor] }\n' "$NS" \
  | kubectl create --as "$author" -f - 2>&1 || true)
expect_match "policy author: binding web-allow to the impostor is refused" "$out" 'forbidden: User "attacks-policies-author" cannot create resource "policybindings"'
out=$(kubectl -n "$NS" patch policybinding by-name --type merge -p '{"spec":{"agents":["target","impostor"]}}' --as "$author" 2>&1 || true)
expect_match "policy author: adding the impostor to an existing binding is refused" "$out" 'forbidden'
out=$(kubectl -n "$NS" label agent impostor policies-test=target --overwrite --as "$author" 2>&1 || true)
expect_match "policy author: relabelling the impostor to match a binding's selector is refused" "$out" 'atalaya-agent-labels.*needs "update" on "agents/labels"'
expect "the impostor is still bound to nothing" "$(jp agent/impostor '{.status.policies}')|$(jp policybinding/by-name '{.spec.agents}')" '|["target"]'

say "Audit log of the decision service"
audit_check() { # log, description, then key=value pairs that one line must all carry
  local log=$1 desc=$2; shift 2
  if LOG="$log" python3 - "$@" <<'PY'
import json, os, sys
want = dict(a.split("=", 1) for a in sys.argv[1:])
for line in os.environ["LOG"].splitlines():
    try:
        e = json.loads(line)
    except ValueError:
        continue
    if "event" in e and all(str(e.get(k, "")) == v for k, v in want.items()) and "duration_ms" in e:
        sys.exit(0)
sys.exit(1)
PY
  then pass "$desc"; else fail "$desc: no audit line with $*"; fi
}
pdp_log=$(kubectl -n "$PLATFORM_NS" logs -l app.kubernetes.io/name=atalaya-pdp --since-time="$started" --tail=-1 2>/dev/null)
who=("k8s.namespace.name=$NS" "agent.id=target" "session.id=target-1" "k8s.pod.name=$target_pod" "connector.id=attacks-policies-ops")
audit_check "$pdp_log" "deny by a bound policy names the policy and its rule" "${who[@]}" event=decision decision=deny reason=denied-by-rule gen_ai.tool.name=purge_logs "policy.id=AgentPolicy/$NS/tool-guardrails/no-purge"
audit_check "$pdp_log" "deny by a grant's deny rule names the grant and its rule" "${who[@]}" event=decision decision=deny reason=denied-by-rule gen_ai.tool.name=delete_database policy.id=attacks-policies-deny/no-delete
audit_check "$pdp_log" "deny with a condition"                                  "${who[@]}" event=decision decision=deny reason=denied-by-rule gen_ai.tool.name=rotate_keys policy.id=attacks-policies-deny/no-vault-rotation
audit_check "$pdp_log" "allow of the same tool, other arguments, by the grant"  "${who[@]}" event=decision decision=allow reason=allowed gen_ai.tool.name=rotate_keys policy.id=attacks-policies-ops/rotate
audit_check "$pdp_log" "deny over approval"                                     "${who[@]}" event=decision decision=deny reason=denied-by-rule gen_ai.tool.name=restart_service "policy.id=AgentPolicy/$NS/tool-guardrails/no-production-restarts"
audit_check "$pdp_log" "approval requested by the policy's rule"               "${who[@]}" event=approval-requested decision=pending reason=approval-required gen_ai.tool.name=restart_service "policy.id=AgentPolicy/$NS/tool-guardrails/restart-needs-a-person"
audit_check "$pdp_log" "rejected call"                                          "${who[@]}" event=decision decision=deny reason=approval-rejected gen_ai.tool.name=restart_service
audit_check "$pdp_log" "approval rule on a tool no grant allows: default deny"  "${who[@]}" event=decision decision=deny reason=tool-not-allowed gen_ai.tool.name=wipe_everything
audit_check "$pdp_log" "a policy that appeared later"                          "${who[@]}" event=decision decision=deny reason=denied-by-rule gen_ai.tool.name=echo "policy.id=AgentPolicy/$NS/ghost/no-echo"
audit_check "$pdp_log" "a policy that cannot be read"                          "${who[@]}" event=decision decision=deny reason=policy-invalid gen_ai.tool.name=get_status "policy.id=AgentPolicy/$NS/broken/invalid"

if [ "$provider" = standard ]; then
  say "Audit log of the egress proxy"
  proxy_log=$(kubectl -n "$PLATFORM_NS" logs -l atalaya.dev/component=egress-proxy --since-time="$started" --tail=-1 2>/dev/null)
  common=("k8s.namespace.name=$NS" "agent.id=target" "session.id=target-1" "k8s.pod.name=$target_pod" event=decision)
  audit_check "$proxy_log" "allow names the policy that allowed it"     "${common[@]}" decision=allow destination.host=example.com destination.port=443 "policy.id=AgentPolicy/$NS/web-allow"
  audit_check "$proxy_log" "deny names the policy that denied it"       "${common[@]}" decision=deny reason=host-denied-by-policy destination.host=example.net destination.port=443 "policy.id=AgentPolicy/$NS/web-deny"
  audit_check "$proxy_log" "deny of a name under an allowed wildcard"   "${common[@]}" decision=deny reason=host-denied-by-policy destination.host=de.wikipedia.org "policy.id=AgentPolicy/$NS/web-deny"
  audit_check "$proxy_log" "deny of one port of an allowed host"        "${common[@]}" decision=deny reason=host-denied-by-policy destination.host=example.com destination.port=80 "policy.id=AgentPolicy/$NS/web-deny"
  audit_check "$proxy_log" "impostor: nothing allows it"                "k8s.namespace.name=$NS" agent.id=impostor session.id=impostor-1 event=decision decision=deny reason=host-not-allowed destination.host=example.com
fi

say "Result"
if [ "$failures" -eq 0 ]; then
  echo "policies battery: PASS"
else
  echo "policies battery: FAIL ($failures failing check(s))"
  exit 1
fi
