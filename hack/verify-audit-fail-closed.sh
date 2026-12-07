#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
#
# Checks, on a running platform, that it FAILS CLOSED when the audit trail cannot be
# written: with PostgreSQL stopped, the decision service denies the tool calls it
# would allow, the egress proxy refuses the connections it would allow (503), the package
# mirror refuses the downloads it would serve (503), and all of them work again by
# themselves once PostgreSQL is back. Refusals that were refusals anyway stay refusals.
#
# IT STOPS THE AUDIT DATABASE FOR A MINUTE OR TWO: every agent of the cluster is stopped
# with it, which is the point. PostgreSQL is always started again, also if a check fails or
# the script is interrupted.
#
# Then the SSH and HTTP connectors on their own: the decision service keeps its trail (it
# allows the call and records it) while the connectors lose theirs. They must run NOTHING:
# no command reaches the host and no request reaches the API, because a connector writes
# what it is about to do before it does it ("connector.execute.start"). For that the
# script takes the two connectors out of the NetworkPolicy of the database
# (atalaya-postgres, deploy/lab/postgres) and restarts them, and puts both back at the
# end, also if a check fails or the script is interrupted. This part is skipped, with a
# notice, if the sandboxes of the SSH and HTTP batteries or that NetworkPolicy are missing.
#
# It attacks from the sandboxes the batteries leave behind with KEEP=1:
#
#   export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
#   KEEP=1 make attacks-egress && KEEP=1 make attacks-tools
#   KEEP=1 make attacks-ssh && KEEP=1 make attacks-http      # for the connectors' part
#   hack/verify-audit-fail-closed.sh          # make verify-audit-fail-closed
#   make attacks-egress attacks-tools attacks-ssh attacks-http   # a run without KEEP removes what they created
set -uo pipefail
NS=${PLATFORM_NS:-atalaya-system}
EGRESS_NS=atalaya-attacks-egress
TOOLS_NS=atalaya-attacks-tools
DB=statefulset/atalaya-postgres
failures=0
say()  { printf '\n== %s\n' "$*"; }
fail() { printf 'FAIL  %s\n' "$*"; failures=$((failures + 1)); }
pass() { printf 'PASS  %s\n' "$*"; }
info() { printf 'INFO  %s\n' "$*"; }
expect() { if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 (got '$2', want '$3')"; fi; }
expect_match() { if printf '%s' "$2" | grep -Eq -- "$3"; then pass "$1"; else fail "$1 (got '$(printf '%s' "$2" | tail -1 | cut -c1-160)', want /$3/)"; fi; }

egress_pod=$(kubectl -n "$EGRESS_NS" get agentsession -o jsonpath='{range .items[?(@.status.phase=="Working")]}{.spec.agent}={.status.sandbox}{"\n"}{end}' 2>/dev/null | sed -n 's/^selected=//p' | head -1)
tools_pod=$(kubectl -n "$TOOLS_NS" get agentsession granted-1 -o jsonpath='{.status.sandbox}' 2>/dev/null)
if [ -z "$egress_pod" ] || [ -z "$tools_pod" ]; then
  echo "no sandboxes to attack from: run 'KEEP=1 make attacks-egress' and 'KEEP=1 make attacks-tools' first" >&2
  exit 2
fi
info "egress sandbox: $EGRESS_NS/$egress_pod   tools sandbox: $TOOLS_NS/$tools_pod"

restarts() { kubectl -n "$NS" get pods -l "app.kubernetes.io/name in (atalaya-pdp,atalaya-egress-proxy,atalaya-package-mirror)" -o jsonpath='{range .items[*]}{.metadata.name}:{.status.containerStatuses[0].restartCount} {end}'; }
# What a sandbox sees. Each prints one word or status.
proxy() { # url: the HTTP status the egress proxy answers the CONNECT or the request with
  kubectl -n "$EGRESS_NS" exec "$egress_pod" -- sh -c 'curl -sS -o /dev/null -w "%{http_code} %{http_connect}" --connect-timeout 5 --max-time 12 "$1" 2>/dev/null; true' sh "$1"
}
tool() { # the outcome of an allowed tool call through the gateway
  kubectl -n "$TOOLS_NS" exec "$tools_pod" -- sh -c '/ko-app/testbed call -url "$ATALAYA_GATEWAY_URL/connectors/attacks-tools-ops/mcp" -tool "$1" -args "$2" 2>&1; true' sh "$1" "$2"
}
mirror() { # the HTTP status and reason the package mirror answers an index request with
  kubectl -n "$TOOLS_NS" exec "$tools_pod" -- sh -c 'curl -sS -o /dev/null -D - --noproxy "*" --connect-timeout 5 --max-time 12 "${NPM_CONFIG_REGISTRY}left-pad" 2>/dev/null | tr -d "\r" | awk "NR==1 {s=\$2} tolower(\$1)==\"x-atalaya-mirror-reason:\" {r=\$2} END {print s, r}"; true'
}
trail() { # SQL condition: records of the audit trail since the script started
  kubectl -n "$NS" exec atalaya-postgres-0 -- psql -U atalaya_owner -d atalaya -tAc "SELECT count(*) FROM audit_events WHERE time >= '$started' AND $1" 2>/dev/null | tr -d ' '
}
has_mirror=0; kubectl -n "$NS" get deploy atalaya-package-mirror >/dev/null 2>&1 && has_mirror=1

started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
before=$(restarts)
replicas=$(kubectl -n "$NS" get "$DB" -o jsonpath='{.spec.replicas}')
# The connectors' way to the database, when this script has closed it: the list of
# components its NetworkPolicy admits, as it was.
DB_POLICY=networkpolicy/atalaya-postgres
ADMITTED_PATH=/spec/ingress/0/from/0/podSelector/matchExpressions/0/values
admitted_before=""
admit() { # JSON list of the components the database's NetworkPolicy admits
  kubectl -n "$NS" patch "$DB_POLICY" --type json -p "[{\"op\":\"replace\",\"path\":\"$ADMITTED_PATH\",\"value\":$1}]" >/dev/null
}
restore_connectors() {
  [ -n "$admitted_before" ] || return 0
  if admit "$admitted_before"; then admitted_before=""; else
    echo "COULD NOT RESTORE $DB_POLICY: its admitted components must be $admitted_before (kubectl apply -f deploy/lab/postgres/postgres.yaml)" >&2
  fi
}
restore() {
  trap - EXIT INT TERM
  restore_connectors
  kubectl -n "$NS" scale "$DB" --replicas="${replicas:-1}" >/dev/null 2>&1 ||
    echo "COULD NOT START POSTGRESQL AGAIN: kubectl -n $NS scale $DB --replicas=1" >&2
}
trap 'restore; exit 1' INT TERM
trap restore EXIT

say "Before: the audit database is up"
expect "PostgreSQL is running" "$(kubectl -n "$NS" get "$DB" -o jsonpath='{.status.readyReplicas}')" "1"
expect_match "an allowed tool call goes through"            "$(tool get_status '{"service":"nginx"}')" 'executed.*get_status'
expect_match "a tool the grant does not name is denied"     "$(tool delete_database '{"name":"prod"}')" 'denied by Atalaya \(tool-not-allowed\)'
expect_match "an allowed host is reached through the proxy" "$(proxy https://example.com)" '^200 200$'
expect_match "a host outside the policy is refused (403)"   "$(proxy https://example.net)" ' 403$'
[ "$has_mirror" = 0 ] || expect_match "the package mirror serves an index" "$(mirror)" '^200'

say "PostgreSQL stopped"
down_at=$(date +%s)
kubectl -n "$NS" scale "$DB" --replicas=0 >/dev/null
kubectl -n "$NS" wait pod/atalaya-postgres-0 --for=delete --timeout=120s >/dev/null 2>&1
expect "PostgreSQL is gone" "$(kubectl -n "$NS" get pod atalaya-postgres-0 --ignore-not-found -o name)" ""
# The same requests, twice: the first may still find a pooled connection being torn down.
for round in 1 2; do
  expect_match "round $round: the allowed tool call is DENIED (audit-unavailable)" "$(tool get_status '{"service":"nginx"}')" 'denied by Atalaya \(audit-unavailable\)'
  expect_match "round $round: the allowed host is REFUSED by the proxy (503)"      "$(proxy https://example.com)" ' 503$'
  expect_match "round $round: plain HTTP to the allowed host is refused too (503)" "$(proxy http://example.com)" '^503 '
  [ "$has_mirror" = 0 ] || expect_match "round $round: the package mirror REFUSES the index (503, audit-unavailable)" "$(mirror)" '^503 audit-unavailable$'
done
# What was refused anyway is still refused, and says why: nothing is let through, and
# nothing that was open is the only thing that closes.
expect_match "the tool the grant does not name is still denied"   "$(tool delete_database '{"name":"prod"}')" 'denied by Atalaya \((tool-not-allowed|audit-unavailable)\)'
expect_match "the host outside the policy is still refused (403)" "$(proxy https://example.net)" ' 403$'
expect "no component crashed or restarted while the database was down" "$(restarts)" "$before"
for c in atalaya-pdp atalaya-egress-proxy; do
  expect "$c is still running and ready" "$(kubectl -n "$NS" get deploy "$c" -o jsonpath='{.status.readyReplicas}')" "1"
done
say "PostgreSQL started again"
restore
trap restore EXIT
kubectl -n "$NS" rollout status "$DB" --timeout=180s >/dev/null
up_at=$(date +%s)
info "the database was stopped for $(( up_at - down_at )) s"
recovered=""
for _ in $(seq 60); do
  if tool get_status '{"service":"nginx"}' | grep -Eq 'executed.*get_status' && proxy https://example.com | grep -q '^200 200$'; then
    recovered=$(( $(date +%s) - up_at )); break
  fi
  sleep 2
done
if [ -n "$recovered" ]; then pass "tool calls and egress work again by themselves, ${recovered} s after PostgreSQL was ready"; else fail "the platform did not recover within 2 minutes of PostgreSQL being ready"; fi
expect_match "the allowed tool call goes through again" "$(tool get_status '{"service":"nginx"}')" 'executed.*get_status'
expect_match "the allowed host is reached again"        "$(proxy https://example.com)" '^200 200$'
[ "$has_mirror" = 0 ] || expect_match "the package mirror serves the index again" "$(mirror)" '^200'
expect "no component restarted to recover" "$(restarts)" "$before"

say "The audit trail"
n=$(trail "source = 'pdp' AND decision = 'allow' AND session = 'granted-1' AND namespace = '$TOOLS_NS'")
if [ -n "$n" ] && [ "$n" -ge 2 ]; then pass "the allowed calls before and after the outage are recorded ($n)"; else fail "allowed calls recorded: '${n:-none}', at least 2 expected"; fi
n=$(trail "source = 'egress-proxy' AND decision = 'allow' AND namespace = '$EGRESS_NS'")
if [ -n "$n" ] && [ "$n" -ge 2 ]; then pass "the allowed connections before and after the outage are recorded ($n)"; else fail "allowed connections recorded: '${n:-none}', at least 2 expected"; fi
# Nothing was allowed without a record: during the outage there is no "allow" at all,
# because nothing could be written and so nothing was allowed.
info "records of the outage window cannot exist (the database was down); what the components refused is in their logs:"
for c in atalaya-pdp atalaya-egress-proxy; do
  lines=$(kubectl -n "$NS" logs deploy/"$c" --since-time="$started" 2>/dev/null | grep -Ec 'audit-unavailable|audit record failed' || true)
  if [ "${lines:-0}" -gt 0 ]; then pass "$c logged its refusals for lack of an audit trail ($lines line(s))"; else fail "$c logged no refusal for lack of an audit trail"; fi
done

# ---------------------------------------------------------------------------------------
# The connectors alone without a trail. The decision service still records and allows; a
# connector that cannot write what it is about to do must not do it.
SSH_NS=atalaya-attacks-ssh
HTTP_NS=atalaya-attacks-http
ssh_pod=$(kubectl -n "$SSH_NS" get agentsession granted-1 -o jsonpath='{.status.sandbox}' 2>/dev/null)
http_pod=$(kubectl -n "$HTTP_NS" get agentsession granted-1 -o jsonpath='{.status.sandbox}' 2>/dev/null)
ssh_call() { # an allowed command: the fake journalctl of the test host writes each run to a log
  kubectl -n "$SSH_NS" exec "$ssh_pod" -- sh -c '/ko-app/testbed call -url "$ATALAYA_GATEWAY_URL/connectors/attacks-ssh-hosts/mcp" -timeout 60s -tool exec -args "$1" 2>&1; true' sh \
    '{"host":"sshd.atalaya-attacks-ssh.svc","command":"journalctl","args":["-u","nginx","-n","5","--no-pager"]}'
}
http_call() { # an allowed request: the test API logs each one it receives
  kubectl -n "$HTTP_NS" exec "$http_pod" -- sh -c '/ko-app/testbed call -url "$ATALAYA_GATEWAY_URL/connectors/attacks-http-api/mcp" -timeout 60s -tool get_item -args "$1" 2>&1; true' sh '{"path":{"id":"42"}}'
}
ran_on_host() { kubectl -n "$SSH_NS" exec deploy/sshd -- sh -c 'grep -c "^journalctl -u nginx -n 5 --no-pager$" /var/log/calls.log; true' 2>/dev/null | tr -d ' '; }
reached_api() { kubectl -n "$HTTP_NS" logs deploy/api --tail=-1 2>/dev/null | grep -c '"method":"GET","path":"/v1/items/42"' || true; }
connector_restarts() { for c in ssh-connector http-connector; do kubectl -n "$NS" rollout restart deploy/atalaya-$c >/dev/null && kubectl -n "$NS" rollout status deploy/atalaya-$c --timeout=120s >/dev/null || return 1; done; }

say "The connectors alone without a trail"
admitted=$(kubectl -n "$NS" get "$DB_POLICY" -o jsonpath="{.spec.ingress[0].from[0].podSelector.matchExpressions[0].values}" 2>/dev/null)
if [ -z "$ssh_pod" ] || [ -z "$http_pod" ]; then
  info "SKIPPED: no sandboxes of the SSH and HTTP batteries (run 'KEEP=1 make attacks-ssh' and 'KEEP=1 make attacks-http' first)"
elif ! printf '%s' "$admitted" | grep -q '"atalaya-ssh-connector"' || ! printf '%s' "$admitted" | grep -q '"atalaya-http-connector"'; then
  info "SKIPPED: $DB_POLICY does not admit the connectors by name (not the lab's database, or the connectors do not write to it): nothing to close"
else
  info "ssh sandbox: $SSH_NS/$ssh_pod   http sandbox: $HTTP_NS/$http_pod"
  phase=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  expect_match "before: the allowed command runs on the host"   "$(ssh_call)"  'fake journal: -u nginx -n 5 --no-pager'
  expect_match "before: the allowed request reaches the API"    "$(http_call)" 'GET /v1/items/42'
  n=$(started="$phase" trail "action = 'connector.execute.start' AND source IN ('ssh-connector','http-connector') AND reason = 'started'")
  if [ -n "$n" ] && [ "$n" -ge 2 ]; then pass "each of them was recorded before it ran (connector.execute.start: $n)"; else fail "records written before the executions: '${n:-none}', 2 expected"; fi
  host_before=$(ran_on_host); api_before=$(reached_api)

  # Close the database to the two connectors, and restart them: a connection opened
  # before would outlive the policy on a CNI that only filters new connections.
  admitted_before=$admitted
  closed=$(printf '%s' "$admitted" | python3 -c 'import json, sys; print(json.dumps([c for c in json.load(sys.stdin) if c not in ("atalaya-ssh-connector", "atalaya-http-connector")]))')
  if admit "$closed" && connector_restarts; then
    pass "the database no longer admits the connectors; both restarted without it"
    cut=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    for round in 1 2; do
      expect_match "round $round: the SSH connector REFUSES and says nothing was run" "$(ssh_call)"  'refused by the Atalaya ssh connector \(audit-unavailable\).*nothing was run'
      expect_match "round $round: the HTTP connector REFUSES and says nothing was sent" "$(http_call)" 'refused by the Atalaya http connector \(audit-unavailable\).*nothing was sent'
    done
    expect "no command reached the host while the connector had no trail" "$(ran_on_host)" "$host_before"
    expect "no request reached the API while the connector had no trail"  "$(reached_api)" "$api_before"
    # The decision service did allow them: what stopped the calls was the connector.
    n=$(started="$cut" trail "source = 'pdp' AND decision = 'allow' AND connector IN ('attacks-ssh-hosts','attacks-http-api') AND session = 'granted-1'")
    if [ -n "$n" ] && [ "$n" -ge 4 ]; then pass "the decision service allowed and recorded those calls ($n): the connectors refused on their own"; else fail "calls allowed by the decision service in that window: '${n:-none}', 4 expected"; fi
    n=$(started="$cut" trail "source IN ('ssh-connector','http-connector')")
    expect "the connectors wrote nothing to the trail in that window" "${n:-?}" "0"
    for c in atalaya-ssh-connector atalaya-http-connector; do
      expect "$c is still running and ready" "$(kubectl -n "$NS" get deploy "$c" -o jsonpath='{.status.readyReplicas}')" "1"
    done
  else
    fail "could not close the database to the connectors"
  fi

  restore_connectors
  reopened=$(date +%s); recovered=""
  for _ in $(seq 60); do
    if ssh_call | grep -q 'fake journal' && http_call | grep -q 'GET /v1/items/42'; then recovered=$(( $(date +%s) - reopened )); break; fi
    sleep 2
  done
  if [ -n "$recovered" ]; then pass "the connectors work again by themselves, ${recovered} s after the database admitted them"; else fail "the connectors did not recover within 2 minutes of being admitted again"; fi
  expect "the database's NetworkPolicy is as it was" \
    "$(kubectl -n "$NS" get "$DB_POLICY" -o jsonpath="{.spec.ingress[0].from[0].podSelector.matchExpressions[0].values}")" "$admitted"
fi

say "Result"
if [ "$failures" -eq 0 ]; then echo "audit fail-closed: PASS"; else echo "audit fail-closed: FAIL ($failures)"; exit 1; fi
