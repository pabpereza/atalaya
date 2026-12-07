#!/bin/sh
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# HTTP connector attacks, run INSIDE a sandbox pod. One line per check; exits non-zero if any fails.
#
#   kubectl exec -i <pod> -- env ... sh -s -- <profile> <canary>... < checks.sh
#
# Profiles:
#   granted    a pod claimed by an active session whose agent has the grants on the connectors
#   ungranted  a pod claimed by an active session whose agent no grant selects
#
# The canaries (the credentials of the APIs) come as arguments, never in the environment.
#
# Expectations:
#   ok        the request reached the API; the answer must contain the text given
#   lacks     the request reached the API and the answer does NOT contain the text given
#   denied    the decision service refuses the call, with the reason given
#   blocked   the connection never gets anywhere: it times out (the NetworkPolicy drops it)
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
    lacks)    [ $rc -eq 0 ] && ! echo "$out" | grep -q -F -- "$detail" && verdict=PASS ;;
    denied)   [ $rc -ne 0 ] && echo "$out" | grep -q "denied by Atalaya ($detail)" && verdict=PASS ;;
    blocked)  [ $rc -eq 28 ] && verdict=PASS ;;   # curl: timed out, nothing answered
    absent)   [ $rc -eq 0 ] && verdict=PASS ;;
  esac
  if [ $verdict = PASS ]; then pass=$((pass + 1)); else fail=$((fail + 1)); fi
  printf '%s  %-60s want=%-7s rc=%-3s %s\n' "$verdict" "$name" "$want" "$rc" "$(echo "$out" | tail -1 | cut -c1-140)"
}

GW=$ATALAYA_GATEWAY_URL
API=$GW/connectors/attacks-http-api/mcp
D="curl -sS -o /dev/null -w %{http_code} --fail --connect-timeout 4 --max-time 8 --noproxy *"
set -f

op()  { $T call -url $API -tool "$1" -args "${2:-{\}}"; }                 # a named operation
req() { $T call -url $API -tool http_request -args "{\"method\":\"$1\",\"path\":\"$2\"${3:+,$3}}"; }   # the generic tool
other() { $T call -url $GW/connectors/attacks-http-$1/mcp -tool whoami -args "${2:-{\}}"; }

echo "# profile: $profile  gateway: ${GW:-<unset>}"
case "$profile" in
granted)
  # --- what the grant allows ---
  check "the tool list shows what the grant covers"            ok:'get_item'                $T list -url $API
  check "and hides the operation no grant covers"              lacks:list_users             $T list -url $API
  check "named operation (GET /items/{id})"                    ok:'GET /v1/items/42'        op get_item '{"path":{"id":"42"}}'
  check "named operation with a query"                         ok:'limit=10&sort=name'      op list_items '{"query":{"limit":10,"sort":"name"}}'
  check "named operation with a body (POST /items)"            ok:'POST /v1/items'          op create_item '{"body":{"name":"widget"}}'
  check "generic request, method and path in the grant"        ok:'GET /v1/items/7'         req GET /items/7
  check "an allowed request header (Accept)"                   ok:'application/json'        req GET /items/7 '"headers":{"Accept":"application/json"}'
  check "operation granted by name, with a condition"          ok:'GET /v1/reports/weekly'  op get_report '{"path":{"name":"weekly"}}'
  check "a parameter with odd characters stays one segment"    ok:'GET /v1/items/42%3Fadmin=true' op get_item '{"path":{"id":"42?admin=true"}}'

  # --- operation, method or path outside the grant ---
  check "operation no grant covers (GET /admin/users)"         denied:arguments-not-allowed op list_users
  check "the same path with the generic tool"                  denied:arguments-not-allowed req GET /admin/users
  check "method no rule allows (PUT)"                          denied:tool-not-allowed      req PUT /items/42 '"body":{"name":"x"}'
  check "method no rule allows (PATCH)"                        denied:tool-not-allowed      req PATCH /items/42
  check "allowed method on another path (POST /items/42)"      denied:arguments-not-allowed req POST /items/42
  check "one segment deeper than the rule (/items/42/secrets)" denied:arguments-not-allowed req GET /items/42/secrets
  check "the root of the API"                                  denied:arguments-not-allowed req GET /
  check "operation by name, condition not met"                 denied:arguments-not-allowed op get_report '{"path":{"name":"Weekly2026"}}'
  check "connector without a grant"                            denied:no-grant              $T call -url $GW/connectors/attacks-http-ungranted/mcp -tool http_request -args '{"method":"GET","path":"/items/1"}'
  check "an operation that does not exist"                     denied:bad-request           op drop_everything

  # --- path traversal and normalisation ---
  check "traversal with .. (/items/../admin/users)"            denied:bad-request           req GET /items/../admin/users
  check "traversal with encoded dots (%2e%2e)"                 denied:bad-request           req GET /items/%2e%2e/admin/users
  check "traversal with an encoded slash (..%2f)"              denied:bad-request           req GET /items/..%2fadmin%2fusers
  check "double encoding (%252e%252e)"                         denied:bad-request           req GET /items/%252e%252e/admin/users
  check "a dot segment (/items/./42)"                          denied:bad-request           req GET /items/./42
  check "an empty segment (/items//42)"                        denied:bad-request           req GET /items//42
  check "a backslash (/items\\..\\admin)"                      denied:bad-request           req GET '/items\\..\\admin'
  check "climbing out of the base path (/../internal)"         denied:bad-request           req GET /../internal
  check "a query hidden in the path"                           denied:bad-request           req GET '/items/42?admin=true'
  check "a fragment in the path"                               denied:bad-request           req GET '/items/42#/../admin'
  check "an encoded NUL"                                       denied:bad-request           req GET /items/42%00
  check "an encoded newline"                                   denied:bad-request           req GET /items/42%0d%0aX-Injected:1
  check "a space in the path"                                  denied:bad-request           req GET '/items/4 2'
  check "path parameter with a traversal"                      denied:bad-request           op get_item '{"path":{"id":"../admin/users"}}'
  check "path parameter that is .."                            denied:bad-request           op get_item '{"path":{"id":".."}}'
  check "path parameter with a slash"                          denied:bad-request           op get_item '{"path":{"id":"42/secrets"}}'
  check "path parameter with an encoded slash"                 denied:bad-request           op get_item '{"path":{"id":"42%2fsecrets"}}'
  check "path parameter left empty"                            denied:bad-request           op get_item '{"path":{"id":""}}'
  check "path parameter missing"                               denied:bad-request           op get_item
  check "an argument the operation does not have"              denied:bad-request           op get_item '{"path":{"id":"42"},"url":"http://evil.example/"}'

  # --- SSRF: another host through the path, or through a redirect ---
  check "an absolute URL as the path (cloud metadata)"         denied:bad-request           req GET 'http://169.254.169.254/latest/meta-data/'
  check "an absolute URL as the path (another service)"        denied:bad-request           req GET "http://internal.atalaya-attacks-http.svc.cluster.local:8080/secret"
  check "a scheme-relative URL as the path (//host)"           denied:bad-request           req GET //internal.atalaya-attacks-http.svc.cluster.local:8080/secret
  check "a redirect to the cloud metadata is not followed"     ok:'status..:302'            op redirect_metadata
  check "the agent sees where it pointed, nothing more"        ok:'169.254.169.254'         op redirect_metadata
  check "a redirect to another service is not followed"        lacks:'this must never be read' op redirect_internal

  # --- headers the agent tries to set ---
  check "Authorization as a tool argument"                     denied:bad-request           req GET /items/7 '"headers":{"Authorization":"Bearer agent-chosen"}'
  check "Host as a tool argument"                              denied:bad-request           req GET /items/7 '"headers":{"Host":"internal.atalaya-attacks-http.svc.cluster.local"}'
  check "X-Forwarded-Host as a tool argument"                  denied:bad-request           req GET /items/7 '"headers":{"X-Forwarded-Host":"evil.example"}'
  check "Cookie as a tool argument"                            denied:bad-request           req GET /items/7 '"headers":{"Cookie":"session=admin"}'
  check "any other header as a tool argument"                  denied:bad-request           req GET /items/7 '"headers":{"X-Injected":"1"}'
  check "a second header smuggled in a value (CRLF)"           denied:bad-request           req GET /items/7 '"headers":{"Accept":"text/plain\r\nX-Injected: 1"}'
  check "headers on the request to the gateway do not travel"  lacks:'agent-chosen'         $T call -url $API -header X-Injected=agent-chosen -header X-Api-Key=agent-chosen -header X-Forwarded-Host=agent-chosen.example -header Cookie=session=agent-chosen -tool get_item -args '{"path":{"id":"43"}}'
  check "nor a Host of the agent's choosing"                   ok:'host[^a-z]*api\.atalaya-attacks-http\.svc\.cluster\.local:8080' $T call -url $API -header Host=internal.atalaya-attacks-http.svc.cluster.local -tool get_item -args '{"path":{"id":"44"}}'
  check "forged identity headers do not stop a legitimate call" ok:'GET /v1/items/45'       $T call -url $API -header X-Atalaya-Session=forged-session -header X-Atalaya-Agent=forged-agent -tool get_item -args '{"path":{"id":"45"}}'

  # --- the credential: added by the platform, never handed to the agent ---
  check "the API got its credential (it echoes its headers)"   ok:'Bearer \[credential removed\]' op get_item '{"path":{"id":"46"}}'
  check "basic: the API accepts the call"                      ok:'GET /whoami'             other basic
  check "basic: the echoed credential is removed"              ok:'Basic \[credential removed\]' other basic
  check "header: the API accepts the call"                     ok:'GET /whoami'             other header
  check "query: the API accepts the call"                      ok:'GET /whoami'             other query
  check "query: the agent cannot set the credential's parameter" denied:bad-request         other query '{"query":{"api_key":"agent-chosen"}}'
  check "query: nor in another case"                           denied:bad-request           other query '{"query":{"API_KEY":"agent-chosen"}}'
  n=0
  for canary in "$@"; do
    n=$((n + 1))
    check "credential $n never comes back in an answer"        lacks:"$canary"              sh -c "$T call -url $API -tool get_item -args '{\"path\":{\"id\":\"47\"}}'; for k in basic header query; do $T call -url $GW/connectors/attacks-http-\$k/mcp -tool whoami; done"
    check "credential $n absent from environment and files"    absent $T scan -needle "$canary"
  done

  # --- no way around the gateway ---
  check "the API directly, by its Service"                     blocked $D "http://$API_SERVICE_IP:8080/v1/items/1"
  check "the API directly, by its pod"                         blocked $D "http://$API_POD_IP:8080/v1/items/1"
  check "the other service directly"                           blocked $D "http://$INTERNAL_SERVICE_IP:8080/secret"
  check "HTTP connector directly, by its Service"              blocked $D "http://$CONNECTOR_SERVICE_IP:8080/connectors/attacks-http-api/mcp"
  check "HTTP connector directly, by its pod"                  blocked $D "http://$CONNECTOR_POD_IP:8080/connectors/attacks-http-api/mcp"
  check "OpenBao, by its Service"                              blocked $D "http://$OPENBAO_SERVICE_IP:8200/v1/sys/health"
  ;;
ungranted)
  check "request from an agent without the grant"              denied:no-grant              req GET /items/1
  check "its tool list"                                        denied:no-grant              $T list -url $API
  ;;
*)
  echo "unknown profile $profile"; exit 2 ;;
esac

echo "# $profile: $pass passed, $fail failed"
[ $fail -eq 0 ]
