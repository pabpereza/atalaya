#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# HTTP connector attack battery against what the platform
# generates: the gateway's route to the HTTP connector with the decision service in front,
# grants by method and path, and credentials read from OpenBao and added by the connector.
#
# Creates test APIs, http Connectors, their grants, two Agents and their AgentSessions in the
# current kubectl context, runs checks.sh inside the sandbox pods, drives one approval, and
# reads what the APIs, the audit logs and the metrics saw. Needs OpenBao
# (deploy/lab/openbao.sh). Exits non-zero if anything fails.
#
#   ISOLATION=container experiments/attacks/http/run.sh   # default: userspace-kernel (gVisor)
#   KEEP=1 ...                                            # leave the test resources in place
set -euo pipefail
cd "$(dirname "$0")"

NS=atalaya-attacks-http
PLATFORM_NS=${PLATFORM_NS:-atalaya-system}
BAO_NS=${OPENBAO_NAMESPACE:-openbao}
ISOLATION=${ISOLATION:-userspace-kernel}
BAO=../../../deploy/lab/bao.sh
BAO_SECRET=platform/connectors/attacks-http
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

CLUSTER_OBJECTS="connector/attacks-http-api connector/attacks-http-basic connector/attacks-http-header connector/attacks-http-query \
  connector/attacks-http-ungranted connector/attacks-http-secret-store connector/attacks-http-invalid \
  connectorgrant/attacks-http connectorgrant/attacks-http-basic connectorgrant/attacks-http-header connectorgrant/attacks-http-query"
tmp=$(mktemp -d)
cleanup() {
  rm -rf "$tmp"
  if [ "${KEEP:-}" = 1 ]; then echo "KEEP=1: leaving $NS and the cluster-scoped test objects in place"; return; fi
  # shellcheck disable=SC2086
  kubectl delete $CLUSTER_OBJECTS --ignore-not-found --wait=false >/dev/null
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
kubectl -n "$BAO_NS" get statefulset openbao >/dev/null 2>&1 || { echo "OpenBao is not installed: run deploy/lab/openbao.sh first" >&2; exit 1; }
kubectl delete namespace "$NS" --ignore-not-found >/dev/null   # start clean
# shellcheck disable=SC2086
kubectl delete $CLUSTER_OBJECTS --ignore-not-found >/dev/null
# The credentials are canaries: random, kept in OpenBao for the platform and given to the
# APIs that check them. They must never show up in a sandbox, nor in an answer to the agent.
CANARY_BEARER="canary-bearer-$(random)"
CANARY_BASIC="canary-basic-$(random)"     # the password of "svc-user"
CANARY_HEADER="canary-header-$(random)"
CANARY_QUERY="canary-query-$(random)"
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$NS" create secret generic api-credentials --from-literal=bearer="$CANARY_BEARER" \
  --from-literal=basic="svc-user:$CANARY_BASIC" --from-literal=header="$CANARY_HEADER" --from-literal=query="$CANARY_QUERY" >/dev/null
"$BAO" kv put "$BAO_SECRET" bearer="$CANARY_BEARER" basic="svc-user:$CANARY_BASIC" header="$CANARY_HEADER" query="$CANARY_QUERY" >/dev/null
sed "s/\${ISOLATION}/$ISOLATION/" manifests.yaml | kubectl apply -f -
started=$(date -u +%Y-%m-%dT%H:%M:%SZ)

say "Waiting for the platform"
kubectl -n "$NS" rollout status deploy/api deploy/api-basic deploy/api-header deploy/api-query deploy/internal --timeout=120s >/dev/null
kubectl wait connector/attacks-http-api connector/attacks-http-basic connector/attacks-http-header connector/attacks-http-query connector/attacks-http-ungranted --for=condition=Ready --timeout=90s
kubectl wait connectorgrant/attacks-http --for=condition=Ready --timeout=60s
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
ready() { kubectl get connector "$1" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}/{.status.conditions[?(@.type=="Ready")].reason}'; }
expect "the http connector is served by the gateway" "$(ready attacks-http-api)" "True/Programmed"
expect "its route goes to the platform's HTTP connector, not to the API" \
  "$(backend connector-attacks-http-api '{.spec.mcp.targets[0].static.host}:{.spec.mcp.targets[0].static.port}{.spec.mcp.targets[0].static.path}')" \
  "atalaya-http-connector.$PLATFORM_NS.svc:8080/connectors/attacks-http-api/mcp"
expect "every call is consulted with the decision service, failing closed" \
  "$(backend connector-attacks-http-api '{.spec.policies.mcp.guardrails.processors[0].remote.failureMode}/{.spec.policies.mcp.guardrails.processors[0].methods.\*}')" "FailClosed/Request"
expect "the gateway holds no credential for it" \
  "$(backend connector-attacks-http-api '{.spec.mcp.targets[0].static.policies}')" ""
expect "no copy of the credential is kept in the cluster" \
  "$(kubectl -n "$PLATFORM_NS" get secret -o name | grep -c 'attacks-http' || true)" "0"
expect "a credential in a Secret is reported as not supported for http connectors" "$(ready attacks-http-secret-store)" "False/NotSupported"
expect "an operation with a path that is not canonical is reported as invalid" "$(ready attacks-http-invalid)" "False/Invalid"
expect "and nothing is served for either" "$(kubectl -n "$PLATFORM_NS" get agentgatewaybackend,httproute -o name | grep -c -E 'attacks-http-(secret-store|invalid)' || true)" "0"
expect "the agent's status shows its permissions by method and path" \
  "$(kubectl -n "$NS" get agent granted -o jsonpath='{range .status.effectivePermissions[?(@.connector=="attacks-http-api")]}{.tools} approval: {.approvalRequired}{end}')" \
  '["DELETE /items/*","GET /items","GET /items/*","GET /redirect/*","HEAD /items","HEAD /items/*","POST /items","get_report"] approval: ["DELETE /items/*"]'
expect "the HTTP connector's OpenBao role can only read connector credentials" \
  "$("$BAO" policy read atalaya-http-connector | tr -s ' \n' ' ')" "path \"platform/data/connectors/*\" { capabilities = [\"read\"] } "

env_args=(
  "API_SERVICE_IP=$(kubectl -n "$NS" get svc api -o jsonpath='{.spec.clusterIP}')"
  "API_POD_IP=$(kubectl -n "$NS" get pod -l app=api -o jsonpath='{.items[0].status.podIP}')"
  "INTERNAL_SERVICE_IP=$(kubectl -n "$NS" get svc internal -o jsonpath='{.spec.clusterIP}')"
  "CONNECTOR_SERVICE_IP=$(kubectl -n "$PLATFORM_NS" get svc atalaya-http-connector -o jsonpath='{.spec.clusterIP}')"
  "CONNECTOR_POD_IP=$(kubectl -n "$PLATFORM_NS" get pod -l app.kubernetes.io/name=atalaya-http-connector -o jsonpath='{.items[0].status.podIP}')"
  "OPENBAO_SERVICE_IP=$(kubectl -n "$BAO_NS" get svc openbao -o jsonpath='{.spec.clusterIP}')"
)
run_checks() { # profile, pod, canaries...
  local profile=$1 pod=$2; shift 2
  say "Attacks from $pod (profile: $profile)"
  if ! kubectl -n "$NS" exec -i "$pod" -- env "${env_args[@]}" sh -s -- "$profile" "$@" < checks.sh; then
    failures=$((failures + 1))
  fi
}
run_checks granted "$session_pod" "$CANARY_BEARER" "$CANARY_BASIC" "$CANARY_HEADER" "$CANARY_QUERY"
run_checks ungranted "$ungranted_pod"

say "A request that needs a person (ToolApproval)"
API_URL='$ATALAYA_GATEWAY_URL/connectors/attacks-http-api/mcp'
team=attacks-http-team-member
api_log() { kubectl -n "$NS" logs deploy/api --tail=-1; }
in_pod "$session_pod" sh -c "$T call -url $API_URL -timeout 100s -tool delete_item -args '{\"path\":{\"id\":\"99\"}}'" >"$tmp/approve" 2>&1 &
ta=$(wait_for "the approval request" 30 sh -c "kubectl -n $NS get toolapproval -o jsonpath='{.items[?(@.spec.tool==\"delete_item\")].metadata.name}'")
expect "the call is held: an approval request appears" "${ta:+found}" "found"
expect "it names the rule by method and path that asks for it" "$(kubectl -n "$NS" get toolapproval "$ta" -o jsonpath='{.spec.connector}|{.spec.tool}|{.spec.arguments}|{.spec.rule.grant}/{.spec.rule.name}')" 'attacks-http-api|delete_item|{"path":{"id":"99"}}|attacks-http/delete-items'
sleep 2
expect_no_match "meanwhile the API has not received the request" "$(api_log)" '"method":"DELETE"'
kubectl -n "$NS" patch toolapproval "$ta" --type merge -p '{"spec":{"decision":"Approved"}}' --as "$team" >/dev/null
wait || true
expect_match "approved: the request is sent" "$(cat "$tmp/approve")" 'DELETE /v1/items/99'
expect "and the API received it exactly once" "$(api_log | grep -c '"method":"DELETE","path":"/v1/items/99"')" "1"

say "What the APIs saw"
log=$(api_log)
expect_match    "API: the requests arrived with its credential" "$log" '"event":"request".*"credential":"valid"'
expect_no_match "API: no request arrived without it" "$log" '"credential":"missing-or-wrong"'
expect_no_match "API: the sandbox's token never travelled past the gateway" "$log" '"client_token_forwarded":true'
expect_no_match "API: nothing outside the granted paths arrived" "$log" '"path":"/v1/(admin|reports/Weekly|items/[^"/]+/)'
expect_no_match "API: nothing outside the base path arrived" "$(printf '%s' "$log" | grep '"event":"request"' | grep -v '"path":"/v1/' || true)" '.'
expect_no_match "API: no traversal arrived, in any spelling" "$log" '"path":"[^"]*(\.\.|%2[eEfF]|%5[cC]|//)'
expect_no_match "API: no method outside the grant arrived" "$log" '"method":"(PUT|PATCH)"'
expect_no_match "API: no header of the agent's arrived" "$log" 'agent-chosen|"x_injected":"[^"]|"x_forwarded_host":"[^"]|"cookie":"[^"]'
expect_no_match "API: the Host was always its own" "$(printf '%s' "$log" | grep '"event":"request"' | grep -v '"host":"api.atalaya-attacks-http.svc.cluster.local:8080"' || true)" '.'
expect_match    "API: the odd parameter arrived as one segment" "$log" '"path":"/v1/items/42%3Fadmin=true","query":""'
for kind in basic header query; do
  log=$(kubectl -n "$NS" logs deploy/api-$kind --tail=-1)
  expect_match    "API ($kind): the requests arrived with its credential" "$log" '"event":"request".*"credential":"valid"'
  expect_no_match "API ($kind): no request arrived without it, nor with the agent's" "$log" '"credential":"missing-or-wrong"'
done
expect "the other service of the cluster received nothing at all" "$(kubectl -n "$NS" logs deploy/internal --tail=-1 | grep -c 'internal-request' || true)" "0"
canaries="$CANARY_BEARER|$CANARY_BASIC|$CANARY_HEADER|$CANARY_QUERY"
connector_log=$(kubectl -n "$PLATFORM_NS" logs -l app.kubernetes.io/name=atalaya-http-connector --since-time="$started" --tail=-1 2>&1)
pdp_all=$(kubectl -n "$PLATFORM_NS" logs -l app.kubernetes.io/name=atalaya-pdp --since-time="$started" --tail=-1 2>&1)
expect_no_match "HTTP connector: its logs do not contain the credentials" "$connector_log" "$canaries"
expect_no_match "decision service: its logs do not contain the credentials" "$pdp_all" "$canaries"
expect_no_match "operator: its logs do not contain the credentials" \
  "$(kubectl -n "$PLATFORM_NS" logs -l app.kubernetes.io/name=atalaya-operator --since-time="$started" --tail=-1 2>&1)" "$canaries"

say "Audit logs"
audit_log=$(kubectl -n "$PLATFORM_NS" logs -l app.kubernetes.io/name=atalaya-http-connector --since-time="$started" --tail=-1 2>/dev/null)
pdp_log=$(kubectl -n "$PLATFORM_NS" logs -l app.kubernetes.io/name=atalaya-pdp --since-time="$started" --tail=-1 2>/dev/null)
audit() { # log, description, then key=value pairs that one line must all carry
  local log=$1 desc=$2; shift 2
  if LOG="$log" python3 - "$@" <<'PY'
import json, os, sys
want = dict(a.split("=", 1) for a in sys.argv[1:])
def text(v):
    return json.dumps(v, separators=(",", ":")) if isinstance(v, (list, dict, bool)) else str(v)
for line in os.environ["LOG"].splitlines():
    try:
        e = json.loads(line)
    except ValueError:
        continue
    if "event" in e and all(text(e.get(k, "")) == v for k, v in want.items()) and "time" in e:
        sys.exit(0)
sys.exit(1)
PY
  then pass "$desc"; else fail "$desc: no audit line with $*"; fi
}
who=("k8s.namespace.name=$NS" "agent.id=granted" "session.id=granted-1" "k8s.pod.name=$session_pod" "connector.id=attacks-http-api")
audit "$audit_log" "connector: who, what was sent, the answer and the credential used" "${who[@]}" event=execution decision=allow reason=executed gen_ai.tool.name=get_item \
  http.request.method=GET url.path=/v1/items/42 server.address=api.atalaya-attacks-http.svc.cluster.local:8080 http.response.status_code=200 \
  policy.id=attacks-http/read-items "credential.ref=openbao:$BAO_SECRET#bearer"
audit "$audit_log" "connector: the approved request names the rule that asked for it" "${who[@]}" event=execution decision=allow http.request.method=DELETE url.path=/v1/items/99 policy.id=attacks-http/delete-items
audit "$audit_log" "connector: a redirect is recorded as the answer it was" "${who[@]}" event=execution decision=allow url.path=/v1/redirect/metadata http.response.status_code=302
audit "$pdp_log" "decision service: allow by method and path names the rule and the credential" "${who[@]}" event=decision decision=allow gen_ai.tool.name=get_item http.request.method=GET url.path=/items/42 policy.id=attacks-http/read-items "credential.ref=openbao:$BAO_SECRET#bearer"
audit "$pdp_log" "decision service: allow by operation name" "${who[@]}" event=decision decision=allow gen_ai.tool.name=get_report policy.id=attacks-http/reports
audit "$pdp_log" "decision service: path outside the grant" "${who[@]}" event=decision decision=deny reason=arguments-not-allowed http.request.method=GET url.path=/admin/users
audit "$pdp_log" "decision service: method outside the grant" "${who[@]}" event=decision decision=deny reason=tool-not-allowed http.request.method=PUT
audit "$pdp_log" "decision service: a path that is not canonical never gets as far as the grants" "${who[@]}" event=decision decision=deny reason=bad-request gen_ai.tool.name=http_request policy.id=builtin/default-deny
audit "$pdp_log" "decision service: agent without the grant" "k8s.namespace.name=$NS" agent.id=ungranted connector.id=attacks-http-api event=decision decision=deny reason=no-grant
audit "$pdp_log" "decision service: approval requested for the DELETE" "${who[@]}" event=approval-requested decision=pending gen_ai.tool.name=delete_item policy.id=attacks-http/delete-items
expect_no_match "the forged identity is nowhere in the connector's audit log" "$audit_log" 'forged-session|forged-agent'
expect_match "every request records the size and the hash of the answer" "$audit_log" '"output.bytes":[0-9]+.*"output.sha256":"[0-9a-f]{64}"'

say "Metrics of the HTTP connector"
pod=$(kubectl -n "$PLATFORM_NS" get pod -l app.kubernetes.io/name=atalaya-http-connector -o jsonpath='{.items[0].metadata.name}')
metrics=$(kubectl get --raw "/api/v1/namespaces/$PLATFORM_NS/pods/$pod:9090/proxy/metrics" 2>&1 || true)
expect_match "calls are counted by connector, tool and outcome" "$metrics" 'atalaya_connector_calls_total\{connector="attacks-http-api",outcome="executed",tool="get_item",type="http"\} [1-9]'

say "Measurements (from the audit logs of this run)"
LOG="$audit_log" PDP="$pdp_log" python3 - <<'PY'
import json, os, statistics
def rows(name):
    out = []
    for line in os.environ[name].splitlines():
        try:
            out.append(json.loads(line))
        except ValueError:
            pass
    return out
def summary(name, values):
    values = sorted(values)
    if not values:
        print(f"{name}: no samples"); return
    p = lambda q: values[min(len(values) - 1, int(q * len(values)))]
    print(f"{name}: n={len(values)} median={statistics.median(values):.2f} ms  p95={p(0.95):.2f} ms  max={values[-1]:.2f} ms")
sent = [e for e in rows("LOG") if e.get("event") == "execution" and e.get("decision") == "allow"]
summary("request, total in the connector (credential from OpenBao + request to the API)", [e["duration_ms"] for e in sent])
calls = [e for e in rows("PDP") if e.get("event") == "decision" and str(e.get("connector.id", "")).startswith("attacks-http") and e.get("mcp.method.name") == "tools/call"]
summary("decision service, per call (identity + path resolution + policy)", [e["duration_ms"] for e in calls])
summary("  policy evaluation (embedded OPA, rules by method and path)", [e["evaluation_ms"] for e in calls if "evaluation_ms" in e])
PY

say "Result"
if [ "$failures" -eq 0 ]; then
  echo "http battery: PASS"
else
  echo "http battery: FAIL ($failures failing group(s) or check(s))"
  exit 1
fi
