#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Switches the network provider of a running platform in the current context.
#
#   hack/network-provider.sh cilium     # Cilium policies, filtering on the node
#   hack/network-provider.sh standard   # NetworkPolicy and the egress proxy (the default)
#   hack/network-provider.sh status
#
# It changes what config/network-cilium changes and nothing else of the platform: the
# operator's --network-provider flag, the RBAC that goes with it (config/network-cilium/
# rbac.yaml) and where the BFF reads the Network view's data from (--network-source=hubble
# with Cilium, where no egress proxy logs the connections; the proxy's log with the
# standard provider). The BFF is restarted when its source changes: the consoles lose their
# streams for a moment and reconnect. Going back to "standard" also removes every Cilium
# policy the Cilium provider generated: left behind, they would keep the agents' hosts open
# for direct connections, past the proxy.
#
# The operator then rewrites every agent's sandbox template. Warm sandboxes are replaced;
# sandboxes of running sessions keep the environment they started with, so switch when no
# session is running.
set -euo pipefail
cd "$(dirname "$0")/.."

NS=${PLATFORM_NS:-atalaya-system}
DEPLOY=deploy/atalaya-operator
LABEL=atalaya.dev/network-provider=cilium

current() {
  kubectl -n "$NS" get "$DEPLOY" -o jsonpath='{.spec.template.spec.containers[0].args}' |
    python3 -c 'import json,sys; print(next((a.split("=",1)[1] for a in json.load(sys.stdin) if a.startswith("--network-provider=")), "standard"))'
}

set_flag() { # provider
  local index
  index=$(kubectl -n "$NS" get "$DEPLOY" -o jsonpath='{.spec.template.spec.containers[0].args}' |
    python3 -c 'import json,sys; a=json.load(sys.stdin); print(next((i for i,x in enumerate(a) if x.startswith("--network-provider=")), -1))')
  if [ "$index" -ge 0 ]; then
    kubectl -n "$NS" patch "$DEPLOY" --type=json \
      -p "[{\"op\":\"replace\",\"path\":\"/spec/template/spec/containers/0/args/$index\",\"value\":\"--network-provider=$1\"}]"
  else
    kubectl -n "$NS" patch "$DEPLOY" --type=json \
      -p "[{\"op\":\"add\",\"path\":\"/spec/template/spec/containers/0/args/-\",\"value\":\"--network-provider=$1\"}]"
  fi
  kubectl -n "$NS" rollout status "$DEPLOY" --timeout=180s
}

BFF=deploy/atalaya-bff
SOURCE_FLAG=--network-source

bff_source() {
  kubectl -n "$NS" get "$BFF" -o jsonpath='{.spec.template.spec.containers[0].args}' 2>/dev/null |
    python3 -c 'import json,sys
raw = sys.stdin.read().strip()
args = json.loads(raw) if raw else None
print("absent" if args is None else next((a.split("=",1)[1] for a in args if a.startswith("--network-source=")), "proxy"))'
}

# The BFF's --network-source: "hubble" adds the flag, "proxy" removes it (the default, as in
# config/default). Nothing is touched, and nothing restarts, when it is already right or
# the platform runs without the BFF.
set_bff_source() { # hubble|proxy
  local now index
  now=$(bff_source)
  [ "$now" != absent ] || { echo "no $BFF in $NS: the Network view is not deployed"; return 0; }
  [ "$now" != "$1" ] || return 0
  index=$(kubectl -n "$NS" get "$BFF" -o jsonpath='{.spec.template.spec.containers[0].args}' |
    python3 -c 'import json,sys; a=json.load(sys.stdin); print(next((i for i,x in enumerate(a) if x.startswith("--network-source=")), -1))')
  if [ "$1" = hubble ] && [ "$index" -ge 0 ]; then
    kubectl -n "$NS" patch "$BFF" --type=json \
      -p "[{\"op\":\"replace\",\"path\":\"/spec/template/spec/containers/0/args/$index\",\"value\":\"$SOURCE_FLAG=hubble\"}]"
  elif [ "$1" = hubble ]; then
    kubectl -n "$NS" patch "$BFF" --type=json \
      -p "[{\"op\":\"add\",\"path\":\"/spec/template/spec/containers/0/args/-\",\"value\":\"$SOURCE_FLAG=hubble\"}]"
  else
    kubectl -n "$NS" patch "$BFF" --type=json \
      -p "[{\"op\":\"remove\",\"path\":\"/spec/template/spec/containers/0/args/$index\"}]"
  fi
  kubectl -n "$NS" rollout status "$BFF" --timeout=180s
}

case "${1:-status}" in
status)
  echo "network provider: $(current)"
  echo "BFF network source: $(bff_source)" >&2
  ;;
cilium)
  kubectl get crd ciliumnetworkpolicies.cilium.io ciliumclusterwidenetworkpolicies.cilium.io >/dev/null ||
    { echo "this cluster has no Cilium policies: the Cilium provider needs Cilium as the CNI" >&2; exit 1; }
  kubectl apply -f config/network-cilium/rbac.yaml
  [ "$(current)" = cilium ] || set_flag cilium
  set_bff_source hubble
  echo "network provider: cilium"
  ;;
standard)
  # The operator first, so that nothing writes the policies again; then what it left.
  [ "$(current)" = standard ] || set_flag standard
  if kubectl get crd ciliumnetworkpolicies.cilium.io >/dev/null 2>&1; then
    kubectl delete ciliumnetworkpolicies.cilium.io --all-namespaces -l "$LABEL" --ignore-not-found
    kubectl delete ciliumclusterwidenetworkpolicies.cilium.io -l "$LABEL" --ignore-not-found
  fi
  kubectl delete -f config/network-cilium/rbac.yaml --ignore-not-found
  set_bff_source proxy
  echo "network provider: standard"
  ;;
*)
  echo "usage: $0 cilium|standard|status" >&2; exit 2 ;;
esac
