#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
#
# Checks, on a running platform, that the SSH and HTTP connectors keep their audit trail in
# PostgreSQL (config/default): how they are deployed, that the database
# lets them in, and that what they ran is in the trail. Read-only: it changes nothing.
#
#   export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
#   deploy/lab/postgres.sh && make deploy
#   make attacks-ssh attacks-http          # something for the connectors to record
#   hack/verify-connector-audit.sh         # make verify-connector-audit
#
# SINCE (default: one hour ago) bounds the records that count.
set -euo pipefail
NS=${PLATFORM_NS:-atalaya-system}
SINCE=${SINCE:-$(date -u -v-1H +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -d '1 hour ago' +%Y-%m-%dT%H:%M:%SZ)}
failures=0
fail() { printf 'FAIL  %s\n' "$*"; failures=$((failures + 1)); }
pass() { printf 'PASS  %s\n' "$*"; }
expect() { if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 (got '$2', want '$3')"; fi; }

for c in ssh-connector http-connector; do
  deploy=atalaya-$c
  expect "$c: runs with --audit=postgres" \
    "$(kubectl -n "$NS" get deploy "$deploy" -o jsonpath='{.spec.template.spec.containers[0].args}' | grep -c -- '--audit=postgres')" "1"
  expect "$c: takes the DSN from the Secret, never from an argument" \
    "$(kubectl -n "$NS" get deploy "$deploy" -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="ATALAYA_AUDIT_DSN")].valueFrom.secretKeyRef.name}')" "atalaya-audit-db"
  expect "$c: no DSN or password in its arguments" \
    "$(kubectl -n "$NS" get deploy "$deploy" -o jsonpath='{.spec.template.spec.containers[0].args}' | grep -Eci 'postgres://|password' || true)" "0"
  expect "$c: is ready" \
    "$(kubectl -n "$NS" get deploy "$deploy" -o jsonpath='{.status.readyReplicas}')" "1"
  expect "$c: the database's NetworkPolicy lets it in" \
    "$(kubectl -n "$NS" get networkpolicy atalaya-postgres -o jsonpath='{.spec.ingress[0].from[0].podSelector.matchExpressions[0].values}' | grep -c "\"$deploy\"")" "1"
  # Its log says how the trail was opened; an error there means every call is being refused.
  log=$(kubectl -n "$NS" logs deploy/"$deploy" --tail=-1 2>/dev/null || true)
  expect "$c: opened its audit trail in PostgreSQL" "$(printf '%s\n' "$log" | grep -c '"msg":"audit trail","mode":"postgres"')" "1"
  expect "$c: no failure opening the trail" "$(printf '%s\n' "$log" | grep -c 'audit trail not available' || true)" "0"
done
expect "the Secret with the DSN exists" "$(kubectl -n "$NS" get secret atalaya-audit-db -o jsonpath='{.data.dsn}' | wc -c | awk '{print ($1 > 0) ? "yes" : "no"}')" "yes"

# What is in the trail. Asked inside the database's own pod (local socket): no credential
# leaves the cluster or is printed.
rows() { # source
  kubectl -n "$NS" exec atalaya-postgres-0 -- psql -U atalaya_owner -d atalaya -tAc \
    "SELECT count(*) FROM audit_events WHERE source = '$1' AND action = 'connector.execute' AND time >= '$SINCE'" 2>/dev/null | tr -d ' '
}
for c in ssh-connector http-connector; do
  n=$(rows "$c")
  if [ -n "$n" ] && [ "$n" -gt 0 ]; then
    pass "$c: $n execution(s) in the audit trail since $SINCE"
  else
    fail "$c: no execution in the audit trail since $SINCE (run make attacks-ssh attacks-http first; records: '${n:-none}')"
  fi
done
expect "every record of a connector names its session" \
  "$(kubectl -n "$NS" exec atalaya-postgres-0 -- psql -U atalaya_owner -d atalaya -tAc \
     "SELECT count(*) FROM audit_events WHERE source IN ('ssh-connector','http-connector') AND time >= '$SINCE' AND session = ''" 2>/dev/null | tr -d ' ')" "0"

if [ "$failures" -eq 0 ]; then echo "connector audit trail in PostgreSQL: PASS"; else echo "connector audit trail in PostgreSQL: FAIL ($failures)"; exit 1; fi
