#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
#
# Checks, on a running platform, that the console's Network view has data with the network
# provider in use: the BFF's source (the egress proxy's log, or Hubble's flows), its
# metrics, and the three network.* queries of the BFF's API. Read-only.
#
#   export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
#   NETWORK_PROVIDER=cilium KEEP=1 make attacks-egress     # traffic to look at (either provider)
#   hack/verify-network-view.sh                            # make verify-network-view
#
# The queries are asked through the API server (the BFF is an aggregated API), as the user
# of the current kubectl context, who must be allowed to list agentsessions.
set -euo pipefail
NS=${PLATFORM_NS:-atalaya-system}
API=/apis/console.atalaya.dev/v1alpha1
failures=0
fail() { printf 'FAIL  %s\n' "$*"; failures=$((failures + 1)); }
pass() { printf 'PASS  %s\n' "$*"; }
info() { printf 'INFO  %s\n' "$*"; }
expect() { if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 (got '$2', want '$3')"; fi; }

provider=$(kubectl -n "$NS" get deploy atalaya-operator -o jsonpath='{.spec.template.spec.containers[0].args}' | grep -o 'network-provider=[a-z]*' | cut -d= -f2)
args=$(kubectl -n "$NS" get deploy atalaya-bff -o jsonpath='{.spec.template.spec.containers[0].args}')
source=proxy; case "$args" in *--network-source=hubble*) source=hubble ;; esac
info "network provider: ${provider:-standard}   BFF network source: $source"
want=proxy; [ "$provider" = cilium ] && want=hubble
expect "the BFF reads the record of the provider in use" "$source" "$want"

pod=$(kubectl -n "$NS" get pod -l app.kubernetes.io/name=atalaya-bff -o jsonpath='{.items[0].metadata.name}')
metrics=$(kubectl get --raw "/api/v1/namespaces/$NS/pods/$pod:9090/proxy/metrics")
metric() { printf '%s\n' "$metrics" | awk -v m="$1" '$1 ~ "^"m {s += $2} END {print s + 0}'; }
if [ "$source" = hubble ]; then
  expect "the stream of flows from Hubble Relay is open" "$(metric atalaya_network_source_connected)" "1"
  flows=$(metric atalaya_network_flows_total)
  if [ "$flows" -gt 0 ]; then pass "flows of sandboxes read from Hubble: $flows"; else fail "no flow of a sandbox read from Hubble yet (run the egress battery with KEEP=1)"; fi
  denied=$(printf '%s\n' "$metrics" | awk '/^atalaya_network_flows_total/ && /decision="deny"/ {s += $2} END {print s + 0}')
  dns=$(printf '%s\n' "$metrics" | awk '/^atalaya_network_flows_total/ && /kind="dns"/ {s += $2} END {print s + 0}')
  if [ "$denied" -gt 0 ]; then pass "dropped attempts are counted: $denied"; else fail "no dropped attempt counted"; fi
  if [ "$dns" -gt 0 ]; then pass "DNS queries are counted: $dns"; else fail "no DNS query counted"; fi
  info "flows Hubble dropped before they were read: $(metric atalaya_network_flows_lost_total)"
  # Each flow is logged with the session its pod runs.
  line=$(kubectl -n "$NS" logs "$pod" --tail=2000 | grep '"event":"flow"' | grep -v '"session.id":""' | tail -1 || true)
  if [ -n "$line" ]; then pass "flows carry the session of their pod"; else fail "no logged flow carries a session (is a session running?)"; fi
fi

query() { kubectl get --raw "$API/queries/$1?range=1h" 2>/dev/null || echo '{}'; }
count() { python3 -c 'import json, sys; d = json.load(sys.stdin); print(eval(sys.argv[1]))' "$1"; }
flows_n=$(query network.flows | count 'len(d.get("links", []))')
dest=$(query network.destinations)
dest_n=$(printf '%s' "$dest" | count 'len(d.get("items", []))')
series=$(query network.connections.timeseries | count '",".join(sorted(s["name"] for s in d.get("series", [])))')
total=$(query network.connections.timeseries | count 'int(sum(p[1] for s in d.get("series", []) for p in s["points"]))')
if [ "$flows_n" -gt 0 ]; then pass "network.flows: $flows_n link(s)"; else fail "network.flows is empty"; fi
if [ "$dest_n" -gt 0 ]; then pass "network.destinations: $dest_n destination(s)"; else fail "network.destinations is empty"; fi
expect "network.connections.timeseries has both series" "$series" "allowed,denied"
if [ "$total" -gt 0 ]; then pass "network.connections.timeseries counts $total connection(s) in the last hour"; else fail "network.connections.timeseries is all zeros"; fi
denied_rows=$(printf '%s' "$dest" | count 'sum(1 for i in d.get("items", []) if i["denied"] > 0)')
if [ "$denied_rows" -gt 0 ]; then pass "denied destinations are listed: $denied_rows"; else fail "no denied destination listed"; fi
if [ "$source" = hubble ]; then
  dns_rows=$(printf '%s' "$dest" | count 'sum(1 for i in d.get("items", []) if i["port"] == 53)')
  if [ "$dns_rows" -gt 0 ]; then pass "DNS queries are listed as destinations on port 53: $dns_rows"; else fail "no DNS query among the destinations"; fi
fi

# The map: only when the BFF has a geolocation database.
case "$args" in
*--geo-database=*)
  located=$(printf '%s' "$dest" | count 'sum(1 for i in d.get("items", []) if "geo" in i)')
  private=$(printf '%s' "$dest" | count 'sum(1 for i in d.get("items", []) if "geo" in i and (i["host"].startswith("10.") or i["host"].endswith(".svc") or i["host"].endswith(".pod")))')
  if [ "$located" -gt 0 ]; then pass "destinations carry a location: $located of $dest_n"; else fail "no destination carries a location, with a geolocation database configured"; fi
  expect "no address of the cluster is placed on the map" "$private" "0"
  expect "the BFF loaded the database" "$(kubectl -n "$NS" logs "$pod" --tail=-1 | grep -c 'geolocation database loaded')" "1"
  ;;
*)
  expect "without a geolocation database no destination carries a location" "$(printf '%s' "$dest" | count 'sum(1 for i in d.get("items", []) if "geo" in i)')" "0"
  ;;
esac
case "$args" in *--geo-origin=*) expect "the origin of the map is sent" "$(printf '%s' "$dest" | count '"origin" in d')" "True" ;; esac

if [ "$failures" -eq 0 ]; then echo "network view ($source): PASS"; else echo "network view ($source): FAIL ($failures)"; exit 1; fi
