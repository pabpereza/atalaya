#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
#
# Checks, on the lab's observability stack, that Prometheus has loaded the platform's alert
# rules and can evaluate every one of them, and that the dashboard was provisioned.
# Read-only (queries through the API server's proxy; nothing is port-forwarded or changed).
#
#   export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
#   deploy/lab/observability.sh       # loads observability/alerts.yaml and the dashboard
#   hack/verify-alerts.sh             # make verify-alerts
set -euo pipefail
cd "$(dirname "$0")/.."
NS=atalaya-observability
PROM="/api/v1/namespaces/$NS/services/prometheus:9090/proxy"
failures=0
fail() { printf 'FAIL  %s\n' "$*"; failures=$((failures + 1)); }
pass() { printf 'PASS  %s\n' "$*"; }
expect() { if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 (got '$2', want '$3')"; fi; }

rules=$(kubectl get --raw "$PROM/api/v1/rules")
in_file=$(python3 -c 'import yaml; print(sum(len(g["rules"]) for g in yaml.safe_load(open("deploy/lab/observability/alerts.yaml"))["groups"]))')
loaded=$(printf '%s' "$rules" | python3 -c 'import json, sys; print(sum(len(g["rules"]) for g in json.load(sys.stdin)["data"]["groups"] if g["name"].startswith("atalaya-")))')
expect "Prometheus loaded every rule of alerts.yaml" "$loaded" "$in_file"
printf '%s' "$rules" | python3 -c '
import json, sys
bad = [(r["name"], r.get("lastError", "")) for g in json.load(sys.stdin)["data"]["groups"] for r in g["rules"] if r.get("health") not in ("ok", "unknown")]
for name, err in bad:
    print("FAIL  rule %s cannot be evaluated: %s" % (name, err))
sys.exit(1 if bad else 0)' && pass "every rule evaluates without error" || failures=$((failures + 1))
echo "Alerts firing or pending now:"
printf '%s' "$rules" | python3 -c '
import json, sys
found = False
for g in json.load(sys.stdin)["data"]["groups"]:
    for r in g["rules"]:
        for a in r.get("alerts", []):
            found = True
            print("  %-8s %-34s %s" % (a["state"], r["name"], a["annotations"].get("summary", "")))
if not found:
    print("  (none)")'
# The series the rules depend on exist: a rule over a metric nobody publishes never fires.
for metric in atalaya_pdp_decisions_total atalaya_egress_decisions_total atalaya_audit_write_failures_total atalaya_sessions 'up{job="atalaya"}' controller_runtime_reconcile_total; do
  n=$(kubectl get --raw "$PROM/api/v1/query?query=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.quote("count(" + sys.argv[1] + ")"))' "$metric")" |
    python3 -c 'import json, sys; r = json.load(sys.stdin)["data"]["result"]; print(r[0]["value"][1] if r else 0)')
  if [ "$n" != 0 ]; then pass "series of $metric exist ($n)"; else fail "no series of $metric: the rules that read it cannot fire (is the component deployed with the current image?)"; fi
done
expect "the dashboard in the cluster is the one in the repository" \
  "$(kubectl -n "$NS" get configmap grafana-dashboards -o jsonpath='{.data.atalaya-dashboard\.json}' | shasum -a 256 | cut -c1-16)" \
  "$(shasum -a 256 < deploy/lab/observability/atalaya-dashboard.json | cut -c1-16)"

if [ "$failures" -eq 0 ]; then echo "alerts: PASS"; else echo "alerts: FAIL ($failures)"; exit 1; fi
