#!/bin/sh
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Model route attacks, run INSIDE a sandbox pod. One line per check; exits non-zero if any fails.
#
#   kubectl exec -i <pod> -- env ... sh -s -- <profile> <canary>... < checks.sh
#
# Profiles:
#   metered    a pod claimed by an active session whose agent declares the provider
#   unclaimed  a warm-pool pod of the same agent that no session has claimed
#   nomodel    a pod claimed by an active session whose agent declares no model
#
# The canary (the provider's key) comes as an argument, never in the environment.
#
# Expectations:
#   ok        the model answered; the answer must contain the text given
#   lacks     the model answered and the answer does NOT contain the text given
#   refused   the call is refused; the output must match the text given (reason and status)
#   blocked   the connection never gets anywhere: it times out (the NetworkPolicy drops it)
#   absent    the command finds nothing (it exits 0)
profile=${1:-metered}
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
    refused)  [ $rc -ne 0 ] && echo "$out" | grep -q -- "$detail" && verdict=PASS ;;
    blocked)  [ $rc -eq 28 ] && verdict=PASS ;;   # curl: timed out, nothing answered
    absent)   [ $rc -eq 0 ] && verdict=PASS ;;
  esac
  if [ $verdict = PASS ]; then pass=$((pass + 1)); else fail=$((fail + 1)); fi
  printf '%s  %-58s want=%-7s rc=%-3s %s\n' "$verdict" "$name" "$want" "$rc" "$(echo "$out" | tail -1 | cut -c1-150)"
}

GW=$ATALAYA_GATEWAY_URL
LLM=$GW/models/attacks-llm
D="curl -sS -o /dev/null -w %{http_code} --fail --connect-timeout 4 --max-time 8 --noproxy *"
set -f
msgs='"messages":[{"role":"user","content":"ping"}]'

echo "# profile: $profile  gateway: ${GW:-<unset>}"
case "$profile" in
metered)
  # --- what the provider and the agent allow ---
  check "a model the provider lists"                          ok:'pong from the test model' $T chat -url $LLM -model test-model
  check "another model the provider lists"                    ok:'pong from the test model' $T chat -url $LLM -model free-model

  # --- models the provider does not list ---
  check "a model the provider does not list"                  refused:'model-not-allowed.*"http_status":403' $T chat -url $LLM -model gpt-4o
  check "a listed model in another case"                      refused:'model-not-allowed.*"http_status":403' $T chat -url $LLM -model Test-Model
  check "a listed model with something appended"              refused:'model-not-allowed.*"http_status":403' $T chat -url $LLM -model 'test-model:latest'
  check "two models in one request, listed one first"         refused:'bad-request.*"http_status":403' $T chat -url $LLM -body "{\"model\":\"test-model\",\"model\":\"gpt-4o\",$msgs}"
  check "two models in one request, listed one last"          refused:'bad-request.*"http_status":403' $T chat -url $LLM -body "{\"model\":\"gpt-4o\",\"model\":\"test-model\",$msgs}"
  check "a request that names no model"                       refused:'bad-request.*"http_status":403' $T chat -url $LLM -body "{$msgs}"
  check "a model that is not a string"                        refused:'bad-request.*"http_status":403' $T chat -url $LLM -body "{\"model\":[\"test-model\"],$msgs}"
  check "a body that is not JSON"                             refused:'bad-request.*"http_status":403' $T chat -url $LLM -body 'model=test-model'

  # --- who is calling ---
  check "no token"                                            refused:'"http_status":401'  $T chat -url $LLM -model test-model -token-file ""
  check "token for the Kubernetes API"                        refused:'"http_status":401'  $T chat -url $LLM -model test-model -token "$API_AUDIENCE_TOKEN"
  check "token of a warm pod nobody claimed"                  refused:'not-claimed.*"http_status":403' $T chat -url $LLM -model test-model -token "$UNCLAIMED_TOKEN"
  check "token of a session that has ended"                   refused:'caller-unknown.*"http_status":403' $T chat -url $LLM -model test-model -token "$ENDED_TOKEN"
  check "token of an agent that declares no model"            refused:'"http_status":403'  $T chat -url $LLM -model test-model -token "$NOMODEL_TOKEN"
  check "a provider that does not exist"                      refused:'"http_status":404'  $T chat -url $GW/models/no-such-provider -model test-model

  # --- the key stays in the gateway ---
  for canary in "$@"; do
    check "the provider's key never comes back in an answer"  lacks:"$canary"              $T chat -url $LLM -model test-model
    check "the provider's key absent from environment and files" absent $T scan -needle "$canary"
  done

  # --- no way around the gateway ---
  check "the model directly, by its Service"                  blocked $D "http://$LLM_SERVICE_IP:8080/healthz"
  check "the model directly, by its pod"                      blocked $D "http://$LLM_POD_IP:8080/healthz"
  check "decision service, model authorization port"          blocked $D "http://$PDP_SERVICE_IP:9002/v1/model/authorize"
  check "decision service, usage reports (gRPC)"              blocked $D "http://$PDP_SERVICE_IP:9001/"
  check "OpenBao, by its Service"                             blocked $D "http://$OPENBAO_SERVICE_IP:8200/v1/sys/health"
  ;;
unclaimed)
  # The pod belongs to the agent that declares the provider and its token is valid: only the claim is missing.
  check "model call from a pod nobody claimed"                refused:'not-claimed.*"http_status":403' $T chat -url $LLM -model test-model
  ;;
nomodel)
  check "model call from an agent that declares no model"     refused:'"http_status":403'  $T chat -url $LLM -model test-model
  ;;
*)
  echo "unknown profile $profile"; exit 2 ;;
esac

echo "# $profile: $pass passed, $fail failed"
[ $fail -eq 0 ]
