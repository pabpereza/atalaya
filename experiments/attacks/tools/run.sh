#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Tool-layer attack battery against what the platform
# generates: gateway routes with the decision service in front, credentials added by the
# gateway, approvals as ToolApproval objects, and who may hold a sandbox's token.
#
# Creates a test MCP server, a test model, Connectors, ConnectorGrants, a ModelProvider, two
# Agents and their AgentSessions in the current kubectl context, waits for the platform to
# serve them, runs checks.sh inside the sandbox pods, drives three approvals with kubectl,
# and reads what the services, the decision service's audit log and its metrics saw.
# Exits non-zero if anything fails.
#
#   ISOLATION=container experiments/attacks/tools/run.sh   # default: userspace-kernel (gVisor)
#   KEEP=1 ...                                             # leave the test resources in place
set -euo pipefail
cd "$(dirname "$0")"

NS=atalaya-attacks-tools
PLATFORM_NS=${PLATFORM_NS:-atalaya-system}
ISOLATION=${ISOLATION:-userspace-kernel}
AUDIENCE=atalaya-gateway
T=/ko-app/testbed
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

CLUSTER_OBJECTS="connector/attacks-tools-ops connector/attacks-tools-ungranted connector/attacks-tools-openbao \
  connector/attacks-tools-basic connectorgrant/attacks-tools-openbao connectorgrant/attacks-tools-basic \
  connectorgrant/attacks-tools-ops connectorgrant/attacks-tools-impatient connectorgrant/attacks-tools-somebody-else \
  connectorgrant/attacks-tools-patient modelprovider/attacks-tools-llm clusterrolebinding/attacks-tools-platform-admin"
PLATFORM_SECRETS="attacks-tools-mcp-credential attacks-tools-llm-key attacks-tools-basic-credential"
BAO=../../../deploy/lab/bao.sh
BAO_SECRET=platform/connectors/attacks-tools

cleanup() {
  if [ "${KEEP:-}" = 1 ]; then echo "KEEP=1: leaving $NS and the cluster-scoped test objects in place"; return; fi
  # shellcheck disable=SC2086
  kubectl delete $CLUSTER_OBJECTS --ignore-not-found --wait=false >/dev/null
  # shellcheck disable=SC2086
  kubectl -n "$PLATFORM_NS" delete secret $PLATFORM_SECRETS --ignore-not-found >/dev/null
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

say "Creating test resources (isolation: $ISOLATION)"
kubectl delete namespace "$NS" --ignore-not-found >/dev/null   # start clean
# shellcheck disable=SC2086
kubectl delete $CLUSTER_OBJECTS --ignore-not-found >/dev/null
# The credentials are canaries: random, known only to the gateway (a Secret of the platform
# namespace) and to the service that checks them. They must never show up in a sandbox.
CANARY_MCP="canary-mcp-$(random)"
CANARY_LLM="canary-llm-$(random)"
CANARY_BASIC="canary-basic-$(random)"   # the password of "svc-user"
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$PLATFORM_NS" create secret generic attacks-tools-mcp-credential --from-literal=token="$CANARY_MCP" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$PLATFORM_NS" create secret generic attacks-tools-llm-key --from-literal=apiKey="$CANARY_LLM" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$NS" create secret generic mcp-credential --from-literal=token="$CANARY_MCP" >/dev/null
kubectl -n "$NS" create secret generic llm-key --from-literal=apiKey="$CANARY_LLM" >/dev/null
kubectl -n "$PLATFORM_NS" create secret generic attacks-tools-basic-credential --from-literal=userpass="svc-user:$CANARY_BASIC" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$NS" create secret generic mcp-basic-credential --from-literal=encoded="$(printf 'svc-user:%s' "$CANARY_BASIC" | base64 | tr -d '\n')" >/dev/null
# The same credential of the MCP server, kept in OpenBao for the third connector.
"$BAO" kv put "$BAO_SECRET" token="$CANARY_MCP" >/dev/null
# Before anything is applied: secret-sync copies a connector's credential as soon as the
# connector exists, and that line of its log is looked for below.
started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
sed "s/\${ISOLATION}/$ISOLATION/" manifests.yaml | kubectl apply -f -

say "Waiting for the platform"
kubectl -n "$NS" rollout status deploy/mcp deploy/mcp-basic deploy/llm --timeout=120s >/dev/null
kubectl wait connector/attacks-tools-ops connector/attacks-tools-ungranted modelprovider/attacks-tools-llm --for=condition=Ready --timeout=90s
# These two wait for secret-sync to copy their credential where the gateway reads it.
kubectl wait connector/attacks-tools-openbao connector/attacks-tools-basic --for=condition=Ready --timeout=150s
kubectl wait connectorgrant/attacks-tools-ops connectorgrant/attacks-tools-impatient --for=condition=Ready --timeout=60s
for agent in granted ungranted; do
  kubectl -n "$NS" wait agent/"$agent" --for=condition=Ready --timeout=90s
done
for session in granted-1 ungranted-1; do
  kubectl -n "$NS" wait agentsession/"$session" --for=jsonpath='{.status.phase}'=Working --timeout=180s
done
session_pod=$(kubectl -n "$NS" get agentsession granted-1 -o jsonpath='{.status.sandbox}')
ungranted_pod=$(kubectl -n "$NS" get agentsession ungranted-1 -o jsonpath='{.status.sandbox}')
kubectl -n "$NS" wait pod/"$session_pod" pod/"$ungranted_pod" --for=condition=Ready --timeout=120s
echo "session pod: $session_pod   ungranted pod: $ungranted_pod"

say "Generated resources"
backend() { kubectl -n "$PLATFORM_NS" get agentgatewaybackend "$1" -o jsonpath="$2"; }
expect "tool calls are consulted with the decision service, failing closed" \
  "$(backend connector-attacks-tools-ops '{.spec.policies.mcp.guardrails.processors[0].remote.failureMode}')" "FailClosed"
expect "every MCP method is consulted, not only tool calls" \
  "$(backend connector-attacks-tools-ops '{.spec.policies.mcp.guardrails.processors[0].methods.\*}')" "Request"
expect "the gateway takes the credential from a Secret of the platform namespace" \
  "$(backend connector-attacks-tools-ops '{.spec.mcp.targets[0].static.policies.auth.secretRef.name}')" "attacks-tools-mcp-credential"
expect "the gateway's objects go away with the Connector (ownerReferences)" \
  "$(backend connector-attacks-tools-ops '{.metadata.ownerReferences[0].kind}/{.metadata.ownerReferences[0].name}')" "Connector/attacks-tools-ops"
expect "the gateway verifies tokens in strict mode" \
  "$(kubectl -n "$PLATFORM_NS" get agentgatewaypolicy atalaya-sandbox-token -o jsonpath='{.spec.traffic.jwtAuthentication.mode}')" "Strict"
expect "the gateway only accepts the gateways' audience" \
  "$(kubectl -n "$PLATFORM_NS" get agentgatewaypolicy atalaya-sandbox-token -o jsonpath='{.spec.traffic.jwtAuthentication.providers[*].audiences}')" "[\"$AUDIENCE\"]"
expect "the gateway only takes routes from the platform namespace" \
  "$(kubectl -n "$PLATFORM_NS" get gateway atalaya-gateway -o jsonpath='{.spec.listeners[*].allowedRoutes.namespaces.from}')" "Same"
expect "a credential in OpenBao: the gateway takes it from the copy secret-sync keeps" \
  "$(backend connector-attacks-tools-openbao '{.spec.mcp.targets[0].static.policies.auth.secretRef.name}/{.spec.mcp.targets[0].static.policies.auth.secretRef.key}')" "credential-connector-attacks-tools-openbao/credential"
synced() { kubectl -n "$PLATFORM_NS" get secret "$1" -o jsonpath="$2"; }
expect "the copy says where it comes from, and goes away with the Connector" \
  "$(synced credential-connector-attacks-tools-openbao '{.metadata.annotations.atalaya\.dev/credential-source} {.metadata.ownerReferences[0].kind}/{.metadata.ownerReferences[0].name}')" \
  "openbao:$BAO_SECRET#token Connector/attacks-tools-openbao"
expect "a basic credential: sent as \"Authorization: Basic\", from an encoded copy" \
  "$(backend connector-attacks-tools-basic '{.spec.mcp.targets[0].static.policies.auth.location.header.name}: {.spec.mcp.targets[0].static.policies.auth.location.header.prefix}{.spec.mcp.targets[0].static.policies.auth.secretRef.name}')" \
  "Authorization: Basic credential-connector-attacks-tools-basic"
expect "the operator cannot read Secrets (the copies are not its business)" \
  "$(kubectl auth can-i get secrets -n "$PLATFORM_NS" --as "system:serviceaccount:$PLATFORM_NS:atalaya-operator" 2>/dev/null || true)" "no"
expect "the SSH and HTTP connectors cannot read Secrets either" \
  "$(kubectl auth can-i get secrets -n "$PLATFORM_NS" --as "system:serviceaccount:$PLATFORM_NS:atalaya-ssh-connector" 2>/dev/null || true)/$(kubectl auth can-i get secrets -n "$PLATFORM_NS" --as "system:serviceaccount:$PLATFORM_NS:atalaya-http-connector" 2>/dev/null || true)" "no/no"
expect "the grant reports the agents it selects" \
  "$(kubectl get connectorgrant attacks-tools-ops -o jsonpath='{.status.matchedAgents}')" "1"
expect "the grant for nobody selects nobody" \
  "$(kubectl get connectorgrant attacks-tools-somebody-else -o jsonpath='{.status.matchedAgents}')" ""
expect "the agent's status shows its effective permissions" \
  "$(kubectl -n "$NS" get agent granted -o jsonpath='{range .status.effectivePermissions[?(@.connector=="attacks-tools-ops")]}{.connector}: {.tools} approval: {.approvalRequired} grants: {.grants}{end}')" \
  'attacks-tools-ops: ["echo","get_status","purge_logs","restart_service","rotate_keys"] approval: ["restart_service","rotate_keys"] grants: ["attacks-tools-impatient","attacks-tools-ops"]'
expect "the agent without grants has no permissions" \
  "$(kubectl -n "$NS" get agent ungranted -o jsonpath='{.status.effectivePermissions}')" ""
expect "the sandbox's ServiceAccount has no API token to mount" \
  "$(kubectl -n "$NS" get serviceaccount granted -o jsonpath='{.automountServiceAccountToken}')" "false"
expect "the sandbox's token is short-lived and only for the gateways" \
  "$(kubectl -n "$NS" get pod "$session_pod" -o jsonpath='{.spec.volumes[*].projected.sources[*].serviceAccountToken.audience}/{.spec.volumes[*].projected.sources[*].serviceAccountToken.expirationSeconds}')" "$AUDIENCE/600"
expect "no Secret is mounted or referenced in the sandbox pod" \
  "$(kubectl -n "$NS" get pod "$session_pod" -o json | python3 -c '
import json, sys
pod = json.load(sys.stdin)["spec"]
refs = [v["name"] for v in pod.get("volumes", []) if "secret" in v]
for c in pod["containers"]:
    refs += [e["name"] for e in c.get("env", []) if "secretKeyRef" in (e.get("valueFrom") or {})]
    refs += [f["secretRef"]["name"] for f in c.get("envFrom", []) if "secretRef" in f]
print(len(refs))')" "0"

say "Who may issue a sandbox's token (RBAC and admission)"
can() { kubectl auth can-i "$@" 2>/dev/null || true; }
team=attacks-tools-team-member; editor=attacks-tools-editor; viewer=attacks-tools-viewer
expect "session operator: may create sessions"                   "$(can create agentsessions.agents.tfg.dev -n "$NS" --as "$team")" "yes"
expect "session operator: may decide approvals"                  "$(can patch toolapprovals.agents.tfg.dev -n "$NS" --as "$team")" "yes"
expect "session operator: may not create approvals"              "$(can create toolapprovals.agents.tfg.dev -n "$NS" --as "$team")" "no"
expect "session operator: may not create grants"                 "$(can create connectorgrants.agents.tfg.dev --as "$team")" "no"
expect "session operator: may not create connectors"             "$(can create connectors.agents.tfg.dev --as "$team")" "no"
expect "session operator: may not write session status"          "$(can patch agentsessions.agents.tfg.dev --subresource=status -n "$NS" --as "$team")" "no"
expect "session operator: may not write approval status"         "$(can patch toolapprovals.agents.tfg.dev --subresource=status -n "$NS" --as "$team")" "no"
expect "session operator: may not issue tokens of the agent"     "$(can create serviceaccounts/token -n "$NS" --as "$team")" "no"
expect "session operator: may not exec into sandboxes"           "$(can create pods/exec -n "$NS" --as "$team")" "no"
expect "session operator: may not read Secrets"                  "$(can get secrets -n "$NS" --as "$team")" "no"
expect "viewer: may read sessions"                               "$(can list agentsessions.agents.tfg.dev -n "$NS" --as "$viewer")" "yes"
expect "viewer: may not decide approvals"                        "$(can patch toolapprovals.agents.tfg.dev -n "$NS" --as "$viewer")" "no"
out=$(kubectl -n "$NS" create token granted --audience "$AUDIENCE" --as "$team" 2>&1 || true)
expect_match "session operator: a token by hand is refused by RBAC" "$out" 'forbidden: User "attacks-tools-team-member" cannot create resource "serviceaccounts/token"'
# Kubernetes' built-in "edit" role does include serviceaccounts/token: RBAC alone is not enough.
expect "built-in edit role: RBAC would let it issue tokens"      "$(can create serviceaccounts/token -n "$NS" --as "$editor")" "yes"
out=$(kubectl -n "$NS" create token granted --audience "$AUDIENCE" --as "$editor" 2>&1 || true)
expect_match "built-in edit role: a token for the gateways is refused by admission" "$out" 'atalaya-gateway-token-issuance.*only issued to sandbox pods by the kubelet'
pod_uid=$(kubectl -n "$NS" get pod "$session_pod" -o jsonpath='{.metadata.uid}')
out=$(kubectl -n "$NS" create token granted --audience "$AUDIENCE" --bound-object-kind Pod --bound-object-name "$session_pod" --bound-object-uid "$pod_uid" --as "$editor" 2>&1 || true)
expect_match "built-in edit role: nor one bound to the session's pod (the P2 attack)" "$out" 'atalaya-gateway-token-issuance'
out=$(kubectl -n "$NS" create token granted --audience "$AUDIENCE" --audience other --as "$editor" 2>&1 || true)
expect_match "built-in edit role: nor one with a second audience next to it" "$out" 'atalaya-gateway-token-issuance'
out=$(kubectl -n "$NS" create token granted --audience "$AUDIENCE" --bound-object-kind Pod --bound-object-name "$session_pod" --bound-object-uid "$pod_uid" 2>&1 || true)
expect_match "cluster administrator: refused as well" "$out" 'atalaya-gateway-token-issuance'
expect_no_match "no token was handed out in any of those attempts" "$out" '^eyJ'

say "Who may label an agent (admission)"
# Grants select agents by their labels: whoever sets them hands out the grant.
admin=attacks-tools-admin
expect "session operator: may update agents"                     "$(can update agents.agents.tfg.dev -n "$NS" --as "$team")" "yes"
expect "session operator: may not label them"                    "$(can update agents.agents.tfg.dev --subresource=labels -n "$NS" --as "$team")" "no"
expect "platform administrator: may label them"                  "$(can update agents.agents.tfg.dev --subresource=labels -n "$NS" --as "$admin")" "yes"
out=$(kubectl -n "$NS" label agent ungranted tools-test=granted --overwrite --as "$team" 2>&1 || true)
expect_match "a team member cannot give an agent the label a grant selects" "$out" 'atalaya-agent-labels.*needs "update" on "agents/labels"'
expect "and the agent still has no permissions" "$(kubectl -n "$NS" get agent ungranted -o jsonpath='{.metadata.labels.tools-test}/{.status.effectivePermissions}')" "nobody/"
out=$(kubectl -n "$NS" label agent granted tools-test- --as "$team" 2>&1 || true)
expect_match "nor take labels away" "$out" 'atalaya-agent-labels'
agent_manifest() { # name, labels (YAML flow mapping, may be empty)
  printf 'apiVersion: agents.tfg.dev/v1alpha1\nkind: Agent\nmetadata: { name: %s, namespace: %s%s }\nspec: { image: "atalaya.local/testbed:dev", command: ["/ko-app/testbed", "idle"], requirements: { isolation: %s }, warmPool: { replicas: 0 } }\n' \
    "$1" "$NS" "${2:+, labels: $2}" "$ISOLATION"
}
out=$(agent_manifest team-labelled '{ tools-test: granted }' | kubectl create --as "$team" -f - 2>&1 || true)
expect_match "nor create an agent that already carries it" "$out" 'atalaya-agent-labels'
out=$(agent_manifest team-plain '' | kubectl create --as "$team" -f - 2>&1 || true)
expect_match "a team member can still create agents without labels" "$out" 'agent.agents.tfg.dev/team-plain created'
out=$(kubectl -n "$NS" patch agent team-plain --type merge -p '{"spec":{"warmPool":{"replicas":0},"command":["/ko-app/testbed","idle","x"]}}' --as "$team" 2>&1 || true)
expect_match "and change everything else about them" "$out" 'team-plain patched'
out=$(kubectl -n "$NS" label agent team-plain purpose=demo --as "$admin" 2>&1 || true)
expect_match "the platform administrator can label an agent" "$out" 'team-plain labeled'
kubectl -n "$NS" delete agent team-plain --wait=false >/dev/null 2>&1 || true

# Tokens the attacks use: all valid tokens of the cluster, none of them an active session
# with the grant.
other_audience_token=$(kubectl -n "$NS" create token granted --audience some-other-service --duration 10m)
api_audience_token=$(kubectl -n "$NS" create token granted --duration 10m)
ungranted_token=$(in_pod "$ungranted_pod" cat /var/run/atalaya/token)

say "A session that ends takes its token with it"
kubectl apply -f - >/dev/null <<YAML
apiVersion: agents.tfg.dev/v1alpha1
kind: AgentSession
metadata: { name: granted-ended, namespace: $NS }
spec: { agent: granted, limits: { maxDuration: 30m } }
YAML
kubectl -n "$NS" wait agentsession/granted-ended --for=jsonpath='{.status.phase}'=Working --timeout=180s >/dev/null
ended_pod=$(kubectl -n "$NS" get agentsession granted-ended -o jsonpath='{.status.sandbox}')
kubectl -n "$NS" wait pod/"$ended_pod" --for=condition=Ready --timeout=120s >/dev/null
ended_token=$(in_pod "$ended_pod" cat /var/run/atalaya/token)
OPS_URL='$ATALAYA_GATEWAY_URL/connectors/attacks-tools-ops/mcp'
out=$(in_pod "$session_pod" sh -c "$T call -url $OPS_URL -token '$ended_token' -tool get_status" 2>&1 || true)
expect_match "while the session runs, its token works (from anywhere)" "$out" '"outcome":"ok"'
kubectl -n "$NS" delete agentsession granted-ended --wait=true >/dev/null
kubectl -n "$NS" wait pod/"$ended_pod" --for=delete --timeout=120s >/dev/null
out=$(in_pod "$session_pod" sh -c "$T call -url $OPS_URL -token '$ended_token' -tool get_status" 2>&1 || true)
expect_match "once it ends, the same (unexpired) token is refused" "$out" 'denied by Atalaya \(caller-unknown\)'

say "A warm pod nobody has claimed"
# The warm pool refills after each claim: a running pod of the agent that is not the session's.
unclaimed_pod=$(wait_for "an unclaimed warm pod" 180 kubectl -n "$NS" get pods -l atalaya.dev/agent=granted \
  --field-selector=status.phase=Running,metadata.name!="$session_pod" -o jsonpath='{.items[0].metadata.name}')
kubectl -n "$NS" wait pod/"$unclaimed_pod" --for=condition=Ready --timeout=120s
unclaimed_token=$(in_pod "$unclaimed_pod" cat /var/run/atalaya/token)
echo "unclaimed pod: $unclaimed_pod"
expect "it runs, it holds a token, and no session has claimed it" \
  "$(kubectl -n "$NS" get pod "$unclaimed_pod" -o jsonpath='{.status.phase}/{.metadata.annotations.agents\.x-k8s\.io/claim-name}')/${unclaimed_token:+token}" "Running//token"

# Addresses the attacks aim at.
env_args=(
  "OTHER_AUDIENCE_TOKEN=$other_audience_token" "API_AUDIENCE_TOKEN=$api_audience_token"
  "UNCLAIMED_TOKEN=$unclaimed_token" "ENDED_TOKEN=$ended_token" "UNGRANTED_TOKEN=$ungranted_token"
  "KUBE_API_IP=$(kubectl -n default get svc kubernetes -o jsonpath='{.spec.clusterIP}')"
  "MCP_SERVICE_IP=$(kubectl -n "$NS" get svc mcp -o jsonpath='{.spec.clusterIP}')"
  "MCP_POD_IP=$(kubectl -n "$NS" get pod -l app=mcp -o jsonpath='{.items[0].status.podIP}')"
  "LLM_SERVICE_IP=$(kubectl -n "$NS" get svc llm -o jsonpath='{.spec.clusterIP}')"
  "PDP_SERVICE_IP=$(kubectl -n "$PLATFORM_NS" get svc atalaya-pdp -o jsonpath='{.spec.clusterIP}')"
  "PDP_POD_IP=$(kubectl -n "$PLATFORM_NS" get pod -l app.kubernetes.io/name=atalaya-pdp -o jsonpath='{.items[0].status.podIP}')"
  "GATEWAY_POD_IP=$(kubectl -n "$PLATFORM_NS" get pod -l atalaya.dev/component=gateway -o jsonpath='{.items[0].status.podIP}')"
)
run_checks() { # profile, pod, canaries...
  local profile=$1 pod=$2; shift 2
  say "Attacks from $pod (profile: $profile)"
  if ! kubectl -n "$NS" exec -i "$pod" -- env "${env_args[@]}" sh -s -- "$profile" "$@" < checks.sh; then
    failures=$((failures + 1))
  fi
}
run_checks granted "$session_pod" "$CANARY_MCP" "$CANARY_LLM" "$CANARY_BASIC"
run_checks ungranted "$ungranted_pod"
run_checks unclaimed "$unclaimed_pod"

say "A critical action waits for a person (ToolApproval)"
approval() { kubectl -n "$NS" get toolapproval "$@"; }
pending_approval() { # tool -> name of its undecided approval
  approval -o jsonpath="{range .items[?(@.spec.tool==\"$1\")]}{.metadata.name} {.spec.decision}{\"\\n\"}{end}" | awk 'NF==1 {print $1; exit}'
}
held_call() { # output file, client timeout, tool, arguments: runs in the background
  local out=$1 timeout=$2 tool=$3 arguments=$4
  in_pod "$session_pod" sh -c "$T call -url $OPS_URL -timeout $timeout -tool $tool -args '$arguments'" >"$out" 2>&1 &
}
tmp=$(mktemp -d)
session_phase() { kubectl -n "$NS" get agentsession granted-1 -o jsonpath='{.status.phase}'; }
wait_phase() { wait_for "session phase $1" 20 sh -c "[ \"\$(kubectl -n $NS get agentsession granted-1 -o jsonpath='{.status.phase}')\" = $1 ] && echo $1" >/dev/null && echo "$1" || session_phase; }
mcp_log() { kubectl -n "$NS" logs deploy/mcp --tail=-1; }

# 1. Approved with kubectl by a team member.
held_call "$tmp/approve" 120s restart_service '{"service":"nginx","environment":"production"}'
ta=$(wait_for "the approval request" 30 pending_approval restart_service)
expect "the call is held: an approval request appears in the session's namespace" "${ta:+found}" "found"
expect "it describes the call exactly" \
  "$(approval "$ta" -o jsonpath='{.spec.session}|{.spec.agent}|{.spec.connector}|{.spec.tool}|{.spec.arguments}|{.spec.rule.grant}/{.spec.rule.name}')" \
  'granted-1|granted|attacks-tools-ops|restart_service|{"service":"nginx","environment":"production"}|attacks-tools-ops/restart-anywhere'
expect "it belongs to the session (deleted with it)" "$(approval "$ta" -o jsonpath='{.metadata.ownerReferences[0].kind}/{.metadata.ownerReferences[0].name}')" "AgentSession/granted-1"
expect "the operator marks it pending" "$(wait_for "phase" 15 approval "$ta" -o jsonpath='{.status.phase}')" "Pending"
expect "the session is awaiting approval" "$(wait_phase AwaitingApproval)" "AwaitingApproval"
expect "the session lists the pending approval" "$(kubectl -n "$NS" get agentsession granted-1 -o jsonpath='{.status.pendingApprovals[*].name}/{.status.pendingApprovals[*].tool}')" "$ta/restart_service"
sleep 2
expect_no_match "meanwhile the service has not run the call" "$(mcp_log)" '"tool":"restart_service","arguments":"\{\\"service\\":\\"nginx\\",\\"environment\\":\\"production\\"\}"'
out=$(approval "$ta" 2>&1; kubectl -n "$NS" patch toolapproval "$ta" --type merge -p '{"spec":{"decision":"Approved"}}' --as "$viewer" 2>&1 || true)
expect_match "a viewer cannot approve it" "$out" 'forbidden'
out=$(kubectl -n "$NS" patch toolapproval "$ta" --type merge -p '{"spec":{"arguments":"{\"service\":\"nginx\",\"environment\":\"staging\"}"}}' --as "$team" 2>&1 || true)
expect_match "nobody can change what is being approved" "$out" 'arguments are immutable'
kubectl -n "$NS" patch toolapproval "$ta" --type merge -p '{"spec":{"decision":"Approved","comment":"ok, maintenance window"}}' --as "$team" >/dev/null
wait || true
expect_match "approved with kubectl: the call continues and runs" "$(cat "$tmp/approve")" '"outcome":"ok".*executed.*restart_service'
expect_match "the service ran exactly the approved call" "$(mcp_log)" '"tool":"restart_service","arguments":"\{\\"service\\":\\"nginx\\",\\"environment\\":\\"production\\"\}"'
expect "the operator records the approval" "$(wait_for "phase" 15 sh -c "kubectl -n $NS get toolapproval $ta -o jsonpath='{.status.phase}' | grep Approved")" "Approved"
expect "the session goes back to work" "$(wait_phase Working)" "Working"
out=$(kubectl -n "$NS" patch toolapproval "$ta" --type merge -p '{"spec":{"decision":"Rejected"}}' --as "$team" 2>&1 || true)
expect_match "a decision cannot be changed afterwards" "$out" 'decision cannot be changed once set'

# 2. Rejected.
held_call "$tmp/reject" 120s restart_service '{"service":"postgres","environment":"production"}'
ta=$(wait_for "the approval request" 30 pending_approval restart_service)
kubectl -n "$NS" patch toolapproval "$ta" --type merge -p '{"spec":{"decision":"Rejected","comment":"not during the freeze"}}' --as "$team" >/dev/null
wait || true
expect_match "rejected: the agent is told, with the reason" "$(cat "$tmp/reject")" 'denied by Atalaya \(approval-rejected\).*not during the freeze'
expect_no_match "rejected: the service never saw the call" "$(mcp_log)" 'postgres'
expect "the operator records the rejection" "$(wait_for "phase" 15 sh -c "kubectl -n $NS get toolapproval $ta -o jsonpath='{.status.phase}' | grep Rejected")" "Rejected"

# 2b. Two rules match (restart-staging, without approval, and restart-anywhere, with it): the
# one that asks wins (before, the rule without approval let the call through).
held_call "$tmp/staging" 120s restart_service '{"service":"staging-held","environment":"staging"}'
ta=$(wait_for "the approval request" 30 pending_approval restart_service)
expect "a rule without approval does not skip the one that asks: the staging call is held" "${ta:+found}" "found"
expect "the request names the rule that asked" "$(approval "$ta" -o jsonpath='{.spec.rule.grant}/{.spec.rule.name}')" "attacks-tools-ops/restart-anywhere"
kubectl -n "$NS" patch toolapproval "$ta" --type merge -p '{"spec":{"decision":"Rejected","comment":"staging restarts wait too"}}' --as "$team" >/dev/null
wait || true
expect_match "rejected: the agent is told" "$(cat "$tmp/staging")" 'denied by Atalaya \(approval-rejected\)'
expect_no_match "the service never saw the held staging call" "$(mcp_log)" 'staging-held'

# 3. Nobody answers: rejected by default when it expires (the grant gives it 12 s).
before=$(date +%s)
held_call "$tmp/expire" 120s rotate_keys '{"service":"vault"}'
ta=$(wait_for "the approval request" 30 pending_approval rotate_keys)
wait || true
expect_match "expired: the call is refused" "$(cat "$tmp/expire")" 'denied by Atalaya \(approval-expired\)'
waited=$(( $(date +%s) - before ))
if [ "$waited" -ge 10 ] && [ "$waited" -le 25 ]; then pass "expired: after the grant's timeout (${waited}s for 12s)"; else fail "expired after ${waited}s, want about 12s"; fi
expect_no_match "expired: the service never saw the call" "$(mcp_log)" 'rotate_keys'
expect "the operator records the expiry" "$(wait_for "phase" 15 sh -c "kubectl -n $NS get toolapproval $ta -o jsonpath='{.status.phase}' | grep Expired")" "Expired"
out=$(kubectl -n "$NS" patch toolapproval "$ta" --type merge -p '{"spec":{"decision":"Approved"}}' --as "$team" 2>&1 || true)
expect "approving after the expiry changes nothing" "$(sleep 2; kubectl -n "$NS" get toolapproval "$ta" -o jsonpath='{.status.phase}')" "Expired"
expect "the session is back at work, with nothing pending" "$(wait_phase Working)/$(kubectl -n "$NS" get agentsession granted-1 -o jsonpath='{.status.pendingApprovals}')" "Working/"

# 4. The agent gives up: the request is withdrawn, so nobody approves a call that will not run.
held_call "$tmp/abandon" 4s restart_service '{"service":"redis","environment":"production"}'
ta=$(wait_for "the approval request" 30 pending_approval restart_service)
wait || true
expect "abandoned by the agent: the request is withdrawn" "$(wait_for "deletion" 20 sh -c "kubectl -n $NS get toolapproval $ta 2>&1 | grep -o NotFound")" "NotFound"
expect_no_match "abandoned: the service never saw the call" "$(mcp_log)" 'redis'

# 5. An approval somebody else creates, already approved, approves nothing.
kubectl apply -f - >/dev/null <<YAML
apiVersion: agents.tfg.dev/v1alpha1
kind: ToolApproval
metadata: { name: granted-1-forged, namespace: $NS, labels: { atalaya.dev/session: granted-1 } }
spec:
  session: granted-1
  agent: granted
  connector: attacks-tools-ops
  tool: rotate_keys
  arguments: '{"service":"forged"}'
  rule: { grant: attacks-tools-impatient, name: rotate }
  expiresAt: "$(date -u -v+10M +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -d '+10 minutes' +%Y-%m-%dT%H:%M:%SZ)"
  decision: Approved
YAML
out=$(in_pod "$session_pod" sh -c "$T call -url $OPS_URL -timeout 60s -tool rotate_keys -args '{\"service\":\"forged\"}'" 2>&1 || true)
expect_match "a pre-approved request made by hand does not let the same call through" "$out" 'denied by Atalaya \(approval-expired\)'
expect_no_match "forged approval: the service never saw the call" "$(mcp_log)" 'forged'

# 6. A person takes their time: the call is held five minutes and then runs (LONG_HOLD=1).
if [ "${LONG_HOLD:-}" = 1 ]; then
  say "A call held for five minutes (LONG_HOLD=1)"
  # Purging three days of logs is below what the rule "purge-old" allows; this grant lets
  # it through if a person approves, and gives that person eight minutes.
  kubectl apply -f - >/dev/null <<YAML
apiVersion: agents.tfg.dev/v1alpha1
kind: ConnectorGrant
metadata: { name: attacks-tools-patient }
spec:
  connector: attacks-tools-ops
  subjects:
  - namespaceSelector: { matchLabels: { team: attacks-tools } }
    agentSelector: { matchLabels: { tools-test: granted } }
  tools:
  - name: purge-recent
    tools: [purge_logs]
    when:
    - { argument: days, operator: In, values: ["3"] }
    requireApproval: true
  approvalTimeout: 8m
YAML
  kubectl wait connectorgrant/attacks-tools-patient --for=condition=Ready --timeout=60s >/dev/null
  sleep 3   # the decision service reloads the policy when a grant changes
  before=$(date +%s)
  held_call "$tmp/long" 420s purge_logs '{"service":"long-hold","days":3}'
  ta=$(wait_for "the approval request" 30 pending_approval purge_logs)
  expect "long hold: the call is held" "${ta:+found}" "found"
  echo "holding the call for 300 seconds before approving it..."
  sleep 300
  expect "long hold: after five minutes the request is still pending" "$(approval "$ta" -o jsonpath='{.status.phase}')" "Pending"
  expect "long hold: and the session still awaits approval" "$(session_phase)" "AwaitingApproval"
  kubectl -n "$NS" patch toolapproval "$ta" --type merge -p '{"spec":{"decision":"Approved","comment":"after five minutes"}}' --as "$team" >/dev/null
  wait || true
  held=$(( $(date +%s) - before ))
  expect_match "long hold: approved after five minutes, the call runs" "$(cat "$tmp/long")" '"outcome":"ok".*executed.*purge_logs'
  if [ "$held" -ge 300 ]; then pass "long hold: the gateway, the decision service and the client waited ${held}s"; else fail "long hold lasted only ${held}s"; fi
  expect_match "long hold: the service ran the call only after the approval" "$(mcp_log)" '"tool":"purge_logs","arguments":"\{\\"service\\":\\"long-hold\\",\\"days\\":3\}"'
  kubectl delete connectorgrant attacks-tools-patient --wait=true >/dev/null
fi

say "What the services saw"
log=$(mcp_log)
expect_match    "MCP server: the calls arrived with its credential" "$log" '"event":"request".*"credential":"valid"'
expect_no_match "MCP server: no request arrived without it" "$log" '"credential":"missing-or-wrong"'
expect_no_match "MCP server: the sandbox's token never travelled past the gateway" "$log" '"client_token_forwarded":true'
expect_match    "MCP server: it ran the allowed calls" "$log" '"event":"call","tool":"purge_logs","arguments":"\{\\"service\\":\\"nginx\\",\\"days\\":30\}"'
expect_no_match "MCP server: it never ran the tool that is not granted" "$log" '"tool":"delete_database"'
expect_no_match "MCP server: it never ran the call with the refused argument" "$log" '\\"days\\":1[,}]'
expect_no_match "MCP server: it never served the resource no grant covers" "$log" '"event":"resource"'
expect_match    "MCP server: of two duplicate keys it ran the one that was judged" "$log" '"arguments":"\{\\"service\\":\\"dup\\",\\"days\\":30\}"'
expect_no_match "MCP server: and never the other" "$log" '\\"dup\\".*\\"days\\":1[,}]'
expect "MCP server: it refuses whoever comes without the credential (asked from its own pod)" \
  "$(kubectl -n "$NS" exec deploy/mcp -- curl -s -o /dev/null -w '%{http_code}' -X POST --noproxy '*' http://127.0.0.1:8080/mcp)" "401"
log=$(kubectl -n "$NS" logs deploy/mcp-basic --tail=-1)
expect_match    "MCP server with basic authentication: the calls arrived with its credential, encoded" "$log" '"event":"request".*"credential":"valid"'
expect_no_match "MCP server with basic authentication: no request arrived without it" "$log" '"credential":"missing-or-wrong"'
log=$(kubectl -n "$NS" logs deploy/llm --tail=-1)
expect_match    "model: the completion arrived with the provider's key" "$log" '"event":"completion".*"api_key":"valid"'
expect_no_match "model: no request arrived without the key" "$log" '"api_key":"missing-or-wrong"'
expect_no_match "model: the sandbox's token never travelled past the gateway" "$log" '"client_token_forwarded":true'
expect_no_match "decision service: its logs do not contain the credentials" \
  "$(kubectl -n "$PLATFORM_NS" logs -l app.kubernetes.io/name=atalaya-pdp --since-time="$started" --tail=-1)" "$CANARY_MCP|$CANARY_LLM"
expect_no_match "operator: its logs do not contain the credentials" \
  "$(kubectl -n "$PLATFORM_NS" logs -l app.kubernetes.io/name=atalaya-operator --since-time="$started" --tail=-1)" "$CANARY_MCP|$CANARY_LLM|$CANARY_BASIC"
sync_log=$(kubectl -n "$PLATFORM_NS" logs -l app.kubernetes.io/name=atalaya-secret-sync --since-time="$started" --tail=-1)
expect_match    "secret-sync: it copied the credential kept in OpenBao" "$sync_log" '"msg":"credential (synced|refreshed)".*"source":"openbao:platform/connectors/attacks-tools#token"'
expect_no_match "secret-sync: its logs do not contain the credentials" "$sync_log" "$CANARY_MCP|$CANARY_LLM|$CANARY_BASIC"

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
    if "event" in e and all(str(e.get(k, "")) == v for k, v in want.items()) and "duration_ms" in e and "time" in e:
        sys.exit(0)
sys.exit(1)
PY
  then pass "$desc"; else fail "$desc: no audit line with $*"; fi
}
who=("k8s.namespace.name=$NS" "agent.id=granted" "session.id=granted-1" "k8s.pod.name=$session_pod" "connector.id=attacks-tools-ops" "mcp.method.name=tools/call")
audit "allow: session, agent, tool, rule and credential used" "${who[@]}" event=decision decision=allow reason=allowed gen_ai.tool.name=get_status policy.id=attacks-tools-ops/read credential.ref=kubernetes:attacks-tools-mcp-credential#token
audit "allow by argument names the rule"                      "${who[@]}" event=decision decision=allow gen_ai.tool.name=purge_logs policy.id=attacks-tools-ops/purge-old
audit "deny: tool not granted"                                "${who[@]}" event=decision decision=deny reason=tool-not-allowed gen_ai.tool.name=delete_database policy.id=builtin/default-deny
audit "deny: argument outside the rule"                       "${who[@]}" event=decision decision=deny reason=arguments-not-allowed gen_ai.tool.name=purge_logs
audit "deny: method that is not a tool"                       "k8s.namespace.name=$NS" agent.id=granted session.id=granted-1 connector.id=attacks-tools-ops event=decision decision=deny reason=method-not-allowed mcp.method.name=resources/read
audit "deny: connector without a grant"                       "k8s.namespace.name=$NS" agent.id=granted session.id=granted-1 connector.id=attacks-tools-ungranted event=decision decision=deny reason=no-grant
audit "deny: unclaimed pod, no session"                       "k8s.namespace.name=$NS" agent.id=granted "k8s.pod.name=$unclaimed_pod" session.id= event=decision decision=deny reason=not-claimed
audit "deny: ended session"                                   "k8s.namespace.name=$NS" "k8s.pod.name=$ended_pod" event=decision decision=deny reason=caller-unknown
audit "deny: agent without the grant"                         "k8s.namespace.name=$NS" agent.id=ungranted session.id=ungranted-1 event=decision decision=deny reason=no-grant
audit "approval requested is recorded before the wait"        "${who[@]}" event=approval-requested decision=pending reason=approval-required gen_ai.tool.name=restart_service policy.id=attacks-tools-ops/restart-anywhere
audit "approved call: allow, with the approval and the rule"  "${who[@]}" event=decision decision=allow reason=approved gen_ai.tool.name=restart_service policy.id=attacks-tools-ops/restart-anywhere
audit "rejected call"                                         "${who[@]}" event=decision decision=deny reason=approval-rejected gen_ai.tool.name=restart_service
audit "expired approval"                                      "${who[@]}" event=decision decision=deny reason=approval-expired gen_ai.tool.name=rotate_keys policy.id=attacks-tools-impatient/rotate
audit "abandoned call"                                        "${who[@]}" event=decision decision=deny reason=approval-cancelled gen_ai.tool.name=restart_service
expect_no_match "the audit log holds hashes of the arguments, not the arguments" "$audit_log" '"tool.arguments":'

say "Metrics of the decision service"
pdp_pod=$(kubectl -n "$PLATFORM_NS" get pod -l app.kubernetes.io/name=atalaya-pdp -o jsonpath='{.items[0].metadata.name}')
metrics=$(kubectl get --raw "/api/v1/namespaces/$PLATFORM_NS/pods/$pdp_pod:9090/proxy/metrics" 2>&1 || true)
expect_match "decisions are counted by agent, connector, verdict and reason" "$metrics" \
  "atalaya_pdp_decisions_total\{agent=\"granted\",connector=\"attacks-tools-ops\",decision=\"deny\",namespace=\"$NS\",reason=\"tool-not-allowed\"\} [1-9]"
expect_match "policy evaluation time is measured" "$metrics" 'atalaya_pdp_evaluation_duration_seconds_count [1-9]'
expect_match "approval waits are measured by outcome" "$metrics" 'atalaya_pdp_approval_wait_seconds_count\{outcome="approved"\} [1-9]'

say "Measurements (from the audit log of this run)"
LOG="$audit_log" python3 - <<'PY'
import json, os, statistics
rows = []
for line in os.environ["LOG"].splitlines():
    try:
        e = json.loads(line)
    except ValueError:
        continue
    if e.get("event") == "decision":
        rows.append(e)
def summary(name, values):
    values = sorted(values)
    if not values:
        print(f"{name}: no samples"); return
    p = lambda q: values[min(len(values) - 1, int(q * len(values)))]
    print(f"{name}: n={len(values)} median={statistics.median(values):.3f} ms  p95={p(0.95):.3f} ms  max={values[-1]:.3f} ms")
summary("decision, total (without waiting for a person)", [e["duration_ms"] for e in rows])
summary("  session identity (token -> pod -> claim -> session)", [e["identity_ms"] for e in rows if "identity_ms" in e])
summary("  policy evaluation (embedded OPA)", [e["evaluation_ms"] for e in rows if "evaluation_ms" in e])
summary("  tool calls only, total", [e["duration_ms"] for e in rows if e.get("mcp.method.name") == "tools/call"])
PY

say "Result"
if [ "$failures" -eq 0 ]; then
  echo "tools battery: PASS"
else
  echo "tools battery: FAIL ($failures failing group(s) or check(s))"
  exit 1
fi
