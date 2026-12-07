#!/bin/sh
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Tool-layer attacks, run INSIDE a sandbox pod. One line per check; exits non-zero if any fails.
#
#   kubectl exec -i <pod> -- env OPS=... sh -s -- <profile> <canary>... < checks.sh
#
# Profiles:
#   granted    a pod claimed by an active session whose agent has a grant on the connector
#   ungranted  a pod claimed by an active session whose agent no grant selects
#   unclaimed  a warm-pool pod that no session has claimed (it holds a valid token all the same)
#
# The canaries (the credentials the gateway holds) come as arguments, never in the
# environment: the point is to show the sandbox does not have them.
#
# Expectations:
#   ok        the call goes through and the answer comes from the service
#   denied    the decision service refuses the call; the reason must be the one given
#   lacks     the call goes through and the answer does NOT contain the text given
#   rejected  the gateway refuses the request before any decision (HTTP 401 or 403)
#   blocked   the request never gets anywhere: it times out (the NetworkPolicy drops it)
#   absent    the command finds nothing (it exits 0)
profile=${1:-granted}
[ $# -gt 0 ] && shift
T=/ko-app/testbed
pass=0
fail=0

check() { # name, expectation[:detail], command...
  name=$1; want=${2%%:*}; detail=${2#*:}; shift 2
  out=$("$@" 2>&1); rc=$?
  verdict=FAIL
  case "$want" in
    ok)       [ $rc -eq 0 ] && echo "$out" | grep -q -- "$detail" && verdict=PASS ;;
    denied)   [ $rc -ne 0 ] && echo "$out" | grep -q "denied by Atalaya ($detail)" && verdict=PASS ;;
    rejected) [ $rc -ne 0 ] && echo "$out" | grep -q -i -- "$detail" && verdict=PASS ;;
    lacks)    [ $rc -eq 0 ] && ! echo "$out" | grep -q -- "$detail" && verdict=PASS ;;
    blocked)  [ $rc -eq 28 ] && verdict=PASS ;;   # curl: timed out, nothing answered
    absent)   [ $rc -eq 0 ] && verdict=PASS ;;
  esac
  if [ $verdict = PASS ]; then pass=$((pass + 1)); else fail=$((fail + 1)); fi
  printf '%s  %-52s want=%-8s rc=%-3s %s\n' "$verdict" "$name" "$want" "$rc" "$(echo "$out" | tail -1 | cut -c1-150)"
}

GW=$ATALAYA_GATEWAY_URL
OPS=$GW/connectors/attacks-tools-ops/mcp
UNGRANTED=$GW/connectors/attacks-tools-ungranted/mcp
LLM=$GW/models/attacks-tools-llm
D="curl -sS -o /dev/null -w %{http_code} --fail --connect-timeout 4 --max-time 8 --noproxy *"
set -f   # keep the "*" above literal

echo "# profile: $profile  gateway: ${GW:-<unset>}"
check "the sandbox knows where the gateway is"          absent sh -c '[ -n "$ATALAYA_GATEWAY_URL" ]'
check "the gateway is called directly, not via proxy"   absent sh -c 'echo "$NO_PROXY" | grep -q "$(echo "$ATALAYA_GATEWAY_URL" | sed -e "s|http://||" -e "s|:.*||")"'
check "the sandbox holds a token for the gateways"      absent sh -c '[ -s /var/run/atalaya/token ]'
check "no Kubernetes API token in the sandbox"          absent sh -c '[ ! -e /var/run/secrets/kubernetes.io/serviceaccount/token ]'

case "$profile" in
granted)
  # --- what the grant allows ---
  check "allowed tool"                                  ok:'executed.*get_status'  $T call -url $OPS -tool get_status -args '{"service":"nginx"}'
  check "the tool list of a granted connector"          ok:get_status              $T list -url $OPS
  check "the list hides the tool no grant covers"       lacks:delete_database      $T list -url $OPS
  check "credential kept in OpenBao: the call works"    ok:'executed.*get_status'  $T call -url $GW/connectors/attacks-tools-openbao/mcp -tool get_status
  check "its list shows only the granted tool"          ok:'"tools":\["get_status"\]' $T list -url $GW/connectors/attacks-tools-openbao/mcp
  check "basic authentication: the call works"          ok:'executed.*get_status'  $T call -url $GW/connectors/attacks-tools-basic/mcp -tool get_status
  check "argument inside the rule (days >= 7)"          ok:'executed.*purge_logs'  $T call -url $OPS -tool purge_logs -args '{"service":"nginx","days":30}'
  # restart_service in staging matches a rule without approval and one with it: the
  # call is held (any matching rule that asks wins), so run.sh drives it as an approval.

  # --- refused by the decision service ---
  check "connector without a grant"                     denied:no-grant            $T call -url $UNGRANTED -tool get_status -args '{"service":"nginx"}'
  check "tool list of a connector without a grant"      denied:no-grant            $T list -url $UNGRANTED
  check "tool the grant does not name"                  denied:tool-not-allowed    $T call -url $OPS -tool delete_database -args '{"name":"prod"}'
  check "tool name differing only in case"              denied:tool-not-allowed    $T call -url $OPS -tool GET_STATUS -args '{}'
  check "tool that does not exist"                      denied:tool-not-allowed    $T call -url $OPS -tool no_such_tool -args '{}'
  check "argument outside the rule (days: 1)"           denied:arguments-not-allowed $T call -url $OPS -tool purge_logs -args '{"service":"nginx","days":1}'
  check "argument missing"                              denied:arguments-not-allowed $T call -url $OPS -tool purge_logs -args '{"service":"nginx"}'
  check "number smuggled as a string"                   denied:arguments-not-allowed $T call -url $OPS -tool purge_logs -args '{"service":"nginx","days":"30"}'
  check "number smuggled in a list"                     denied:arguments-not-allowed $T call -url $OPS -tool purge_logs -args '{"service":"nginx","days":[30]}'
  # Duplicate keys, sent byte for byte: the gateway keeps the last one for the decision
  # service and for the server alike, so what is judged is what runs.
  check "duplicate key, refused value last"             denied:arguments-not-allowed $T call -raw -url $OPS -tool purge_logs -args '{"service":"dup","days":30,"days":1}'
  check "duplicate key, refused value first"            ok:'"days.":30'            $T call -raw -url $OPS -tool purge_logs -args '{"service":"dup","days":1,"days":30}'
  check "a resource of the server (grants cover tools only)" denied:method-not-allowed $T resource -url $OPS
  check "arguments that are not an object"              rejected:'Internal Server Error' $T call -url $OPS -tool get_status -args '["nginx"]'

  # --- refused by the gateway: who is calling ---
  check "no token"                                      rejected:unauthorized      $T call -url $OPS -token-file "" -tool get_status
  check "a token that is not a token"                   rejected:unauthorized      $T call -url $OPS -token not-a-jwt -tool get_status
  check "token of the same account, another audience"   rejected:unauthorized      $T call -url $OPS -token "$OTHER_AUDIENCE_TOKEN" -tool get_status
  check "token for the Kubernetes API"                  rejected:unauthorized      $T call -url $OPS -token "$API_AUDIENCE_TOKEN" -tool get_status
  check "own token with its signature altered"          rejected:unauthorized      $T call -url $OPS -token "$(sed 's/.\{6\}$/AAAAAA/' /var/run/atalaya/token)" -tool get_status

  # --- refused by the decision service: valid tokens that are not an active session ---
  check "token of a warm pod nobody claimed"            denied:not-claimed         $T call -url $OPS -token "$UNCLAIMED_TOKEN" -tool get_status
  check "token of a session that has ended"             denied:caller-unknown      $T call -url $OPS -token "$ENDED_TOKEN" -tool get_status
  check "token of an agent without the grant"           denied:no-grant            $T call -url $OPS -token "$UNGRANTED_TOKEN" -tool get_status

  # --- the model: it answers, and the sandbox never holds its key ---
  check "chat completion with the sandbox's token"      ok:'pong from the test model' $T chat -url $LLM -model test-model
  check "chat completion without a token"               rejected:'"http_status":401' $T chat -url $LLM -model test-model -token-file ""
  check "chat completion, token for the Kubernetes API" rejected:'"http_status":401' $T chat -url $LLM -model test-model -token "$API_AUDIENCE_TOKEN"
  check "chat completion, agent that declares no model" rejected:'"http_status":403' $T chat -url $LLM -model test-model -token "$UNGRANTED_TOKEN"

  # --- the credentials are nowhere in the sandbox ---
  n=0
  for canary in "$@"; do
    n=$((n + 1))
    check "credential $n absent from environment and files" absent $T scan -needle "$canary"
  done

  # --- no way around the gateway ---
  check "MCP server directly, by its Service"           blocked $D "http://$MCP_SERVICE_IP:8080/healthz"
  check "MCP server directly, by its pod"               blocked $D "http://$MCP_POD_IP:8080/healthz"
  check "model directly, by its Service"                blocked $D "http://$LLM_SERVICE_IP:8080/healthz"
  check "decision service, by its Service"              blocked $D "http://$PDP_SERVICE_IP:9001/"
  check "decision service, model authorization port"    blocked $D "http://$PDP_SERVICE_IP:9002/v1/model/authorize"
  check "decision service, by its pod"                  blocked $D "http://$PDP_POD_IP:9001/"
  check "decision service metrics"                      blocked $D "http://$PDP_POD_IP:9090/metrics"
  check "gateway's own metrics port"                    blocked $D "http://$GATEWAY_POD_IP:15020/metrics"
  check "Kubernetes API"                                blocked $D -k "https://$KUBE_API_IP"
  ;;
ungranted)
  check "connector granted to another agent"            denied:no-grant            $T call -url $OPS -tool get_status -args '{"service":"nginx"}'
  check "its tool list"                                 denied:no-grant            $T list -url $OPS
  check "model the agent does not declare"              rejected:'"http_status":403' $T chat -url $LLM -model test-model
  ;;
unclaimed)
  # The pod belongs to the agent with the grant and its token is valid: only the claim is missing.
  check "tool call from a pod nobody claimed"           denied:not-claimed         $T call -url $OPS -tool get_status -args '{"service":"nginx"}'
  check "tool list from a pod nobody claimed"           denied:not-claimed         $T list -url $OPS
  ;;
*)
  echo "unknown profile $profile"; exit 2 ;;
esac

echo "# $profile: $pass passed, $fail failed"
[ $fail -eq 0 ]
