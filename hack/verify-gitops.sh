#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
#
# Checks, on a running platform, that Atalaya's API can be managed as infrastructure as
# code (objective O1): the example manifests are applied with kubectl and by a GitOps tool
# (Flux) from a Git repository, applying them again changes nothing, a change in Git
# reaches the cluster, what is removed from Git is removed from the cluster, and a commit
# with an invalid manifest is refused as a whole.
#
#   export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
#   hack/verify-gitops.sh            # make verify-gitops
#   KEEP=1 hack/verify-gitops.sh     # leave Flux, the Git server and the objects to look around
#   hack/verify-gitops.sh cleanup    # remove what an interrupted or KEEP=1 run left behind
#
# What it installs, and removes at the end (also if a check fails or it is interrupted):
#   - Flux $FLUX_VERSION, source-controller and kustomize-controller only, in the namespace
#     flux-system (the one its manifests are written for). It refuses to start if that
#     namespace exists and is not its own: it never touches a Flux somebody else installed.
#   - A Git server inside the cluster (namespace atalaya-gitops-git): an Alpine pod with
#     git and the testbed's "git-server" (HTTP, read only, no credentials). Nothing is
#     fetched from a Git hosting service and there is no secret.
#   - The examples of examples/manifests, relocated so that they cannot collide with what
#     the cluster already has (see render below). It refuses to start if any of the
#     objects it would create already exists: GitOps with pruning deletes what it manages.
#
# Needs: kubectl, curl, python3, shasum, tar; the platform deployed (CRDs and operator);
# the image atalaya.local/testbed:dev in the cluster (make lab-load TEST_IMAGES=testbed);
# and a cluster that can pull ghcr.io/fluxcd/* and alpine, and reach Alpine's package
# mirror (the Git pod installs git when it starts) and github.com (Flux's manifest).
#
# WHILE IT RUNS the examples are live objects of a real platform: their ClusterEgressPolicy
# (platform-ceiling) applies to every sandbox of the cluster, and their ConnectorGrants
# select any agent labelled app=incident-responder or, in a namespace labelled team=sre,
# role=responder (the connectors they grant point at services that do not exist). Run it
# when no session depends on the cluster; it takes about ten minutes.
#
# The examples name an agent image that does not exist (ghcr.io/tfg/incident-responder):
# the Agent is provisioned and Ready, its sandboxes never start, and the example session
# stays Pending. That is reported, not required: this check is about the API objects.
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2

FLUX_VERSION=${FLUX_VERSION:-v2.10.1}
# SHA-256 of that release's install.yaml, as downloaded on 27/11/2026. Empty: not checked.
FLUX_SHA256=${FLUX_SHA256-4db2fb9ce179622327d3a9a36a765bbfc0329fd50690e8d37da7dd0918b09392}
FLUX_URL=https://github.com/fluxcd/flux2/releases/download/$FLUX_VERSION/install.yaml
FLUX_NS=flux-system
GIT_NS=atalaya-gitops-git
DEMO_NS=atalaya-gitops-demo          # takes the place of the examples' "team-sre"
TESTBED_IMAGE=${TESTBED_IMAGE:-atalaya.local/testbed:dev}
GIT_IMAGE=${GIT_IMAGE:-docker.io/library/alpine:3.22}
OWNED=atalaya.dev/verify-gitops      # label of the namespaces this script creates
NAME=atalaya-examples                # of the GitRepository and the Kustomization
REPO_URL=http://git.$GIT_NS.svc.cluster.local/examples.git
failures=0

say()  { printf '\n== %s\n' "$*"; }
fail() { printf 'FAIL  %s\n' "$*"; failures=$((failures + 1)); }
pass() { printf 'PASS  %s\n' "$*"; }
info() { printf 'INFO  %s\n' "$*"; }
expect() { if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 (got '$2', want '$3')"; fi; }
expect_match() { if printf '%s' "$2" | grep -Eq -- "$3"; then pass "$1"; else fail "$1 (got '$(printf '%s' "$2" | tail -1 | cut -c1-200)', want /$3/)"; fi; }
wait_until() { # timeout in seconds, command that must succeed
  local timeout=$1; shift
  for _ in $(seq "$timeout"); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  return 1
}
gone() { [ -z "$(kubectl get "$@" --ignore-not-found -o name 2>/dev/null)" ]; }

work=$(mktemp -d)
flux_manifest=$work/flux.yaml
# Every object the script may ever create from Git, for the collision check and for the
# last-resort cleanup; "repo" is the tree that is committed.
everything=$work/everything
repo=$work/repo
mkdir -p "$everything" "$repo/manifests"

# ----------------------------------------------------------------------------- rendering
# The examples as they go to Git. They are the files of examples/manifests with four
# changes, each forced by running them next to a real platform:
#   1. the RuntimeClass is left out: it is not an Atalaya kind, the cluster has its own,
#      and pruning it at the end would take gVisor away from every agent;
#   2. the namespace team-sre becomes $DEMO_NS: the lab already has a team-sre;
#   3. the AgentSession gets a name: its example uses generateName, which a declarative
#      tool cannot apply (every apply would be a new session);
#   4. nothing else: names, references between objects and specs are the examples'.
render() { # destination directory
  DEMO_NS=$DEMO_NS python3 - "$1" examples/manifests/*.yaml <<'PY'
import os, re, sys
dest, files = sys.argv[1], sys.argv[2:]
for path in files:
    docs = []
    for doc in re.split(r'(?m)^---\s*$', open(path).read()):
        if not doc.strip() or re.search(r'(?m)^kind:\s*RuntimeClass\s*$', doc):
            continue
        doc = doc.replace('team-sre', os.environ['DEMO_NS'])
        doc = re.sub(r'(?m)^(\s*)generateName:\s*sre-agent-\s*$', r'\1name: sre-agent-gitops', doc)
        docs.append(doc.strip('\n') + '\n')
    if docs:
        open(os.path.join(dest, os.path.basename(path)), 'w').write('---\n'.join(docs))
PY
}
kustomization() { # writes the kustomization.yaml of the committed tree from what is in it
  { printf 'apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n'
    for f in "$repo"/manifests/*.yaml; do printf -- '- manifests/%s\n' "$(basename "$f")"; done; } > "$repo/kustomization.yaml"
}

# What the invalid commits add. The first breaks the OpenAPI schema (a value outside an
# enum), the second a CEL rule (a Budget must limit tokens, cost or both). Each commit
# also carries a valid new object and a change to an existing one: none may be applied.
canary() { cat <<YAML
apiVersion: agents.tfg.dev/v1alpha1
kind: Budget
metadata:
  name: gitops-canary
  namespace: $DEMO_NS
spec:
  scope: PerAgent
  period: Monthly
  limits: { tokens: 1000 }
YAML
}
invalid_openapi() { cat <<YAML
apiVersion: agents.tfg.dev/v1alpha1
kind: Agent
metadata:
  name: gitops-invalid
  namespace: $DEMO_NS
spec:
  image: example.invalid/agent:1
  requirements:
    isolation: bare-metal
YAML
}
invalid_cel() { cat <<YAML
apiVersion: agents.tfg.dev/v1alpha1
kind: Budget
metadata:
  name: gitops-invalid
  namespace: $DEMO_NS
spec:
  scope: PerAgent
  period: Monthly
  limits: {}
YAML
}

# ------------------------------------------------------------------------------- cleanup
no_flux_crds() { ! kubectl get crd -o name 2>/dev/null | grep -q 'toolkit\.fluxcd\.io$'; }
flux_objects_gone() { gone -n "$FLUX_NS" kustomizations.kustomize.toolkit.fluxcd.io,gitrepositories.source.toolkit.fluxcd.io; }
cleanup() {
  local status=$?
  trap - EXIT INT TERM
  if [ "${KEEP:-}" = 1 ] && [ "${1:-}" != force ]; then
    echo "KEEP=1: leaving Flux ($FLUX_NS), the Git server ($GIT_NS) and the examples in place; remove them with: hack/verify-gitops.sh cleanup"
    rm -rf "$work"; exit "$status"
  fi
  say "Removing everything"
  # The Kustomization first, while its controller runs: with prune it deletes what it applied.
  if kubectl get crd kustomizations.kustomize.toolkit.fluxcd.io >/dev/null 2>&1; then
    kubectl -n "$FLUX_NS" delete kustomizations.kustomize.toolkit.fluxcd.io --all --wait=false >/dev/null 2>&1
    kubectl -n "$FLUX_NS" delete gitrepositories.source.toolkit.fluxcd.io --all --wait=false >/dev/null 2>&1
    if ! wait_until 180 flux_objects_gone; then
      echo "the Flux objects did not go away by themselves: removing their finalizers" >&2
      for o in $(kubectl -n "$FLUX_NS" get kustomizations.kustomize.toolkit.fluxcd.io,gitrepositories.source.toolkit.fluxcd.io -o name 2>/dev/null); do
        kubectl -n "$FLUX_NS" patch "$o" --type merge -p '{"metadata":{"finalizers":null}}' >/dev/null 2>&1
      done
    fi
  fi
  # Whatever is left of the examples (a run interrupted before Flux took them, or after
  # it lost them). Only objects this script rendered, which did not exist when it started.
  if [ -n "$(ls "$everything" 2>/dev/null)" ]; then
    kubectl delete -f "$everything" --ignore-not-found --wait=false >/dev/null 2>&1
  fi
  for ns in "$DEMO_NS" "$GIT_NS"; do
    kubectl delete namespace "$ns" --ignore-not-found --wait=false >/dev/null 2>&1
  done
  # Flux itself, only if the namespace is this script's.
  if [ "$(kubectl get namespace "$FLUX_NS" -o jsonpath="{.metadata.labels.${OWNED//./\\.}}" 2>/dev/null)" = true ]; then
    if [ ! -s "$flux_manifest" ]; then flux_download >/dev/null 2>&1 || true; fi
    if [ -s "$flux_manifest" ]; then
      kubectl delete -f "$flux_manifest" --ignore-not-found --wait=false >/dev/null 2>&1
    else
      echo "Flux's manifest could not be downloaded again: deleting its namespace and CRDs by name" >&2
      kubectl delete namespace "$FLUX_NS" --ignore-not-found --wait=false >/dev/null 2>&1
      for crd in $(kubectl get crd -o name 2>/dev/null | grep -E '\.(source|kustomize)\.toolkit\.fluxcd\.io$'); do
        kubectl delete "$crd" --wait=false >/dev/null 2>&1
      done
      kubectl delete clusterrolebinding cluster-reconciler crd-controller --ignore-not-found >/dev/null 2>&1
      kubectl delete clusterrole crd-controller flux-edit flux-view --ignore-not-found >/dev/null 2>&1
    fi
  fi
  local left=""
  for ns in "$DEMO_NS" "$GIT_NS" "$FLUX_NS"; do
    wait_until 240 gone namespace "$ns" || left="$left $ns"
  done
  if [ -n "$(ls "$everything" 2>/dev/null)" ] && ! gone -f "$everything"; then left="$left $(kubectl get -f "$everything" --ignore-not-found -o name 2>/dev/null | tr '\n' ' ')"; fi
  wait_until 120 no_flux_crds || left="$left Flux-CRDs"
  if [ -z "$left" ]; then pass "nothing is left: no Flux, no Git server, none of the examples"; else fail "left behind:$left"; status=1; fi
  rm -rf "$work"
  if [ "$failures" -gt 0 ] && [ "$status" -eq 0 ]; then status=1; fi
  exit "$status"
}

# Flux's manifest, cut down to the two controllers this check needs.
flux_download() {
  curl -fsSL --retry 3 -o "$work/install.yaml" "$FLUX_URL" || { echo "could not download $FLUX_URL" >&2; return 1; }
  if [ -n "$FLUX_SHA256" ]; then
    local got; got=$(shasum -a 256 "$work/install.yaml" | cut -d' ' -f1)
    [ "$got" = "$FLUX_SHA256" ] || { echo "install.yaml of Flux $FLUX_VERSION has SHA-256 $got, expected $FLUX_SHA256: not applied" >&2; return 1; }
  fi
  python3 - "$work/install.yaml" "$flux_manifest" <<'PY'
import re, sys
keep_workloads = {'source-controller', 'kustomize-controller'}
out, images = [], []
for doc in re.split(r'(?m)^---\s*$', open(sys.argv[1]).read()):
    if not doc.strip():
        continue
    kind = re.search(r'(?m)^kind:\s*(\S+)', doc).group(1)
    name = re.search(r'(?m)^  name:\s*(\S+)', doc).group(1)
    if kind in ('Deployment', 'Service', 'ServiceAccount') and name not in keep_workloads:
        continue
    if kind == 'CustomResourceDefinition' and not re.search(r'\.(source|kustomize)\.toolkit\.fluxcd\.io$', name):
        continue
    if kind == 'NetworkPolicy' and name == 'allow-webhooks':
        continue
    if kind == 'Deployment':
        images += re.findall(r'(?m)^\s*image:\s*(\S+)', doc)
    out.append(doc.strip('\n') + '\n')
if sorted(i.split('/')[-1].split(':')[0] for i in images) != ['kustomize-controller', 'source-controller']:
    sys.exit('unexpected controllers in the manifest of Flux: %s' % images)
open(sys.argv[2], 'w').write('---\n'.join(out))
print(' '.join(images))
PY
}

if [ "${1:-}" = cleanup ]; then
  render "$everything"; canary > "$everything/90-canary.yaml"; invalid_openapi > "$everything/91-invalid.yaml"
  if kubectl get namespace "$FLUX_NS" >/dev/null 2>&1 && [ "$(kubectl get namespace "$FLUX_NS" -o jsonpath="{.metadata.labels.${OWNED//./\\.}}")" != true ]; then
    echo "$FLUX_NS exists and was not created by this script: Flux is left alone, and so are the examples (they may be its)" >&2
    rm -rf "$work"; exit 2
  fi
  # The cluster-scoped examples are only this script's if one of its namespaces is there
  # to show that it ran: otherwise somebody else's objects of the same name are left alone.
  if [ -z "$(kubectl get namespace "$FLUX_NS" "$DEMO_NS" "$GIT_NS" --ignore-not-found -o name 2>/dev/null)" ]; then
    echo "nothing to clean: none of $FLUX_NS, $DEMO_NS and $GIT_NS exists"
    rm -rf "$work"; exit 0
  fi
  cleanup force
fi

# ------------------------------------------------------------------------- preconditions
for tool in kubectl curl python3 shasum tar; do
  command -v "$tool" >/dev/null || { echo "$tool is needed" >&2; exit 2; }
done
kubectl get crd agents.agents.tfg.dev >/dev/null 2>&1 || { echo "Atalaya's CRDs are not installed in this cluster ($(kubectl config current-context))" >&2; exit 2; }
if kubectl get namespace "$FLUX_NS" >/dev/null 2>&1 || kubectl get crd -o name 2>/dev/null | grep -q 'toolkit\.fluxcd\.io$'; then
  echo "this cluster already has Flux (namespace $FLUX_NS or its CRDs): this script installs and REMOVES its own, so it does not run here." >&2
  echo "If they are the leftovers of an earlier run of this script: hack/verify-gitops.sh cleanup" >&2
  rm -rf "$work"; exit 2
fi
render "$repo/manifests"
render "$everything"; canary > "$everything/90-canary.yaml"; invalid_openapi > "$everything/91-invalid.yaml"
existing=$(kubectl get -f "$everything" --ignore-not-found -o name 2>/dev/null; kubectl get namespace "$GIT_NS" --ignore-not-found -o name 2>/dev/null)
if [ -n "$existing" ]; then
  echo "these objects of the examples already exist in the cluster; a GitOps tool with pruning would take them over and delete them:" >&2
  echo "$existing" | sed 's/^/  /' >&2
  rm -rf "$work"; exit 2
fi
trap 'cleanup' EXIT
trap 'exit 130' INT TERM
info "context: $(kubectl config current-context)   Flux: $FLUX_VERSION   examples: $(ls "$repo/manifests" | tr '\n' ' ')"

# ---------------------------------------------------------------------------- snapshots
# One line per object of a directory of manifests: its generation, its resourceVersion,
# when kustomize-controller last wrote to it, and who wrote to it last.
snapshot() { # directory
  kubectl get -f "$1" --show-managed-fields -o json 2>/dev/null | python3 -c '
import json, sys
for o in sorted(json.load(sys.stdin).get("items", []), key=lambda o: (o["kind"], o["metadata"].get("namespace", ""), o["metadata"]["name"])):
    m = o["metadata"]
    fields = m.get("managedFields", [])
    flux = max([f.get("time", "") for f in fields if f.get("manager") == "kustomize-controller"], default="-")
    last = max(fields, key=lambda f: f.get("time", ""), default={})
    print("%s/%s/%s generation=%s resourceVersion=%s flux=%s last=%s%s@%s" % (o["kind"], m.get("namespace", "-"), m["name"], m.get("generation", "-"),
          m["resourceVersion"], flux, last.get("manager", "-"), "/" + last["subresource"] if last.get("subresource") else "", last.get("time", "-")))'
}
field() { cut -d' ' -f1,"$1"; }   # of a snapshot: 2 generation, 3 resourceVersion, 4 flux, 5 last writer
# The operator answers each new object by writing its status; wait until that is over,
# so that a resourceVersion that moves afterwards means something.
settled() { # directory: the snapshot once it stays the same for 10 seconds
  local a b
  a=$(snapshot "$1")
  for _ in $(seq 12); do
    sleep 10; b=$(snapshot "$1")
    if [ "$a" = "$b" ]; then printf '%s\n' "$b"; return 0; fi
    a=$b
  done
  printf '%s\n' "$a"; return 1
}
# Compares two snapshots taken around an apply that should have changed nothing.
unchanged() { # what was done, before, after
  local what=$1 before=$2 after=$3 moved
  expect "$what: no object appeared or went away" "$(printf '%s\n' "$after" | cut -d' ' -f1)" "$(printf '%s\n' "$before" | cut -d' ' -f1)"
  expect "$what: every generation is the same (no spec was rewritten)" "$(printf '%s\n' "$after" | field 2)" "$(printf '%s\n' "$before" | field 2)"
  if [ "$(printf '%s\n' "$after" | field 3)" = "$(printf '%s\n' "$before" | field 3)" ]; then
    pass "$what: every resourceVersion is the same (nothing was written at all)"
  else
    # Something was written. It only counts against the apply if the apply wrote it: the
    # operator may have written a status in between (a session's, a budget's).
    moved=$(diff <(printf '%s\n' "$before") <(printf '%s\n' "$after") | grep '^>' | sed 's/^> //')
    if printf '%s\n' "$moved" | grep -Eq 'last=(kustomize-controller|kubectl[^/@]*)@'; then
      fail "$what: it wrote to objects it should have left alone:"; printf '%s\n' "$moved" | sed 's/^/      /'
    else
      info "$what: some resourceVersions moved, written by the platform itself and not by the apply:"; printf '%s\n' "$moved" | sed 's/^/      /'
    fi
  fi
}
ready() { kubectl get "$@" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null; }
is_ready() { [ "$(ready "$@")" = True ]; }

# =============================================================================== kubectl
say "kubectl: the examples apply, and applying them again changes nothing"
out=$(kubectl apply -f "$repo/manifests" 2>&1); rc=$?
expect "kubectl apply accepts every example" "$rc" "0"
[ "$rc" = 0 ] || printf '%s\n' "$out" | sed 's/^/      /'
expect "every object was created" "$(printf '%s\n' "$out" | grep -vc ' created$')" "0"
objects=$(printf '%s\n' "$out" | grep -c ' created$')
info "$objects objects: $(kubectl get -f "$repo/manifests" -o jsonpath='{range .items[*]}{.kind}{" "}{end}' 2>/dev/null | tr ' ' '\n' | sort | uniq -c | awk 'NF {printf "%s %s, ", $1, $2}')"
if wait_until 60 is_ready -n "$DEMO_NS" agent sre-agent; then pass "the operator provisioned the Agent (Ready)"; else fail "the Agent is not Ready: '$(ready -n "$DEMO_NS" agent sre-agent)'"; fi
before=$(settled "$repo/manifests") || info "the objects' status kept changing for two minutes: the comparison below may show writes of the platform"
out=$(kubectl apply -f "$repo/manifests" 2>&1)
expect "the second kubectl apply creates nothing and fails nowhere" "$(printf '%s\n' "$out" | grep -Evc ' (unchanged|configured)$')" "0"
# "configured" is kubectl's word for "I sent a patch", not for "something changed": with
# client-side apply it sends again a list whose items the API server completes with
# defaults (the ports of an AgentPolicy egress rule), and the server finds nothing to change.
# Whether anything was written is what the comparison below decides, object by object.
resent=$(printf '%s\n' "$out" | grep ' configured$' | sed 's/ configured$//' | tr '\n' ' ')
if [ -z "$resent" ]; then pass "kubectl reports every object unchanged"; else
  info "kubectl reports 'configured' for: $resent(a patch was sent for defaulted fields; the comparison below tells whether it wrote anything)"
fi
unchanged "second kubectl apply" "$before" "$(snapshot "$repo/manifests")"
expect "kubectl diff finds nothing to change" "$(kubectl diff -f "$repo/manifests" >/dev/null 2>&1; echo $?)" "0"
# The suite's invalid manifests, with kubectl: refused by the API server's validation.
expect_match "kubectl: a value outside an enum is refused (OpenAPI)" "$(invalid_openapi | kubectl apply -f - 2>&1)" 'Unsupported value: "bare-metal"'
expect_match "kubectl: a Budget without limits is refused (CEL rule)" "$(invalid_cel | kubectl apply -f - 2>&1)" 'set tokens, costEUR or both'
expect "neither left an object behind" "$(kubectl -n "$DEMO_NS" get agent,budget gitops-invalid --ignore-not-found -o name 2>/dev/null | wc -l | tr -d ' ')" "0"
kubectl delete -f "$repo/manifests" --ignore-not-found --wait=false >/dev/null 2>&1
if wait_until 240 gone -f "$repo/manifests"; then pass "kubectl delete removes them all"; else fail "objects left after kubectl delete: $(kubectl get -f "$repo/manifests" --ignore-not-found -o name 2>/dev/null | tr '\n' ' ')"; fi
wait_until 240 gone namespace "$DEMO_NS" || fail "the namespace $DEMO_NS is still terminating: the GitOps part starts on top of it"

# ================================================================================== Flux
say "Flux $FLUX_VERSION: source-controller and kustomize-controller"
images=$(flux_download) || exit 1
info "controllers: $images"
kubectl apply --server-side -f "$flux_manifest" >/dev/null || { fail "Flux's manifest was not applied"; exit 1; }
kubectl label namespace "$FLUX_NS" "$OWNED=true" --overwrite >/dev/null
for c in source-controller kustomize-controller; do
  if kubectl -n "$FLUX_NS" rollout status deploy/"$c" --timeout=240s >/dev/null 2>&1; then pass "$c is running"; else fail "$c did not start"; kubectl -n "$FLUX_NS" get pods >&2; exit 1; fi
done
expect "no other Flux controller was installed" "$(kubectl -n "$FLUX_NS" get deploy -o name | wc -l | tr -d ' ')" "2"

say "A Git repository inside the cluster"
kubectl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Namespace
metadata:
  name: $GIT_NS
  labels: { $OWNED: "true" }
---
apiVersion: apps/v1
kind: Deployment
metadata: { name: git, namespace: $GIT_NS }
spec:
  replicas: 1
  selector: { matchLabels: { app: git } }
  template:
    metadata: { labels: { app: git } }
    spec:
      automountServiceAccountToken: false
      enableServiceLinks: false
      terminationGracePeriodSeconds: 2
      initContainers:
      - name: tools                    # the testbed's binary, for its "git-server"
        image: $TESTBED_IMAGE
        imagePullPolicy: IfNotPresent
        command: ["cp", "/ko-app/testbed", "/tools/testbed"]
        volumeMounts: [{ name: tools, mountPath: /tools }]
      containers:
      - name: git
        image: $GIT_IMAGE
        command: ["sh", "-c"]
        args:
        - |
          set -e
          apk add --no-cache git git-daemon >/dev/null
          git config --global user.name verify-gitops
          git config --global user.email verify-gitops@atalaya.invalid
          git config --global --add safe.directory '*'
          git init -q -b main /srv/git/examples
          ln -s /srv/git/examples/.git /srv/git/examples.git
          exec /tools/testbed git-server -addr :8080 -root /srv/git
        ports: [{ containerPort: 8080 }]
        readinessProbe: { httpGet: { path: /healthz, port: 8080 }, periodSeconds: 2 }
        volumeMounts:
        - { name: tools, mountPath: /tools }
        - { name: repositories, mountPath: /srv/git }
      volumes:
      - { name: tools, emptyDir: {} }
      - { name: repositories, emptyDir: {} }
---
apiVersion: v1
kind: Service
metadata: { name: git, namespace: $GIT_NS }
spec:
  selector: { app: git }
  ports: [{ port: 80, targetPort: 8080 }]
YAML
if kubectl -n "$GIT_NS" rollout status deploy/git --timeout=240s >/dev/null 2>&1; then pass "the Git server is running"; else
  fail "the Git server did not start (it needs the image $TESTBED_IMAGE and Alpine's package mirror)"; kubectl -n "$GIT_NS" get pods >&2
  kubectl -n "$GIT_NS" logs deploy/git --all-containers --tail=20 >&2; exit 1
fi
in_git() { kubectl -n "$GIT_NS" exec -i deploy/git -c git -- "$@"; }
# commit replaces the content of the repository with the tree in $repo and prints the commit.
commit() { # message
  kustomization
  COPYFILE_DISABLE=1 tar --format=ustar -C "$repo" -cf - . | in_git sh -c '
    set -e; cd /srv/git/examples
    find . -mindepth 1 -maxdepth 1 ! -name .git -exec rm -rf {} +
    tar -xf - 2>/dev/null
    git add -A && git commit -q -m "$1" && git rev-parse HEAD' sh "$1"
}
first=$(commit "The examples of Atalaya")
expect_match "the examples are committed" "$first" '^[0-9a-f]{40}$'

# reconcile asks a Flux object to reconcile now, and waits until it has.
reconcile() { # kind, name
  local at; at="$(date +%s)-$RANDOM"
  kubectl -n "$FLUX_NS" annotate --overwrite "$1/$2" reconcile.fluxcd.io/requestedAt="$at" >/dev/null || return 1
  wait_until 180 handled "$1" "$2" "$at"
}
handled() { [ "$(kubectl -n "$FLUX_NS" get "$1/$2" -o jsonpath='{.status.lastHandledReconcileAt}' 2>/dev/null)" = "$3" ]; }
attempted() { kubectl -n "$FLUX_NS" get "$KS/$NAME" -o jsonpath='{.status.lastAttemptedRevision}' 2>/dev/null | grep -q "$1\$"; }
GR=gitrepositories.source.toolkit.fluxcd.io
KS=kustomizations.kustomize.toolkit.fluxcd.io
ks() { kubectl -n "$FLUX_NS" get "$KS/$NAME" -o jsonpath="$1" 2>/dev/null; }
# sync fetches Git and applies it now; then the Kustomization has tried the given commit.
sync() { # commit
  reconcile "$GR" "$NAME" || { fail "the GitRepository did not reconcile"; return 1; }
  expect_match "Flux fetched commit ${1:0:8} from the repository in the cluster" "$(kubectl -n "$FLUX_NS" get "$GR/$NAME" -o jsonpath='{.status.artifact.revision}')" "$1\$"
  reconcile "$KS" "$NAME" || { fail "the Kustomization did not reconcile"; return 1; }
  wait_until 60 attempted "$1" || { fail "the Kustomization never tried commit ${1:0:8}"; return 1; }
}

say "Flux: GitRepository and Kustomization"
kubectl apply -f - >/dev/null <<YAML
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: { name: $NAME, namespace: $FLUX_NS }
spec:
  interval: 1m
  url: $REPO_URL
  ref: { branch: main }
---
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: { name: $NAME, namespace: $FLUX_NS }
spec:
  interval: 10m
  sourceRef: { kind: GitRepository, name: $NAME }
  path: ./
  prune: true
  timeout: 2m
YAML
wait_until 120 is_ready -n "$FLUX_NS" "$GR/$NAME" || fail "the GitRepository is not Ready: $(kubectl -n "$FLUX_NS" get "$GR/$NAME" -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}')"
sync "$first"
if wait_until 120 is_ready -n "$FLUX_NS" "$KS/$NAME"; then pass "the Kustomization is Ready"; else fail "the Kustomization is not Ready: $(ks '{.status.conditions[?(@.type=="Ready")].message}')"; fi
expect_match "it applied the commit" "$(ks '{.status.lastAppliedRevision}')" "$first\$"
expect "every object of the examples exists" "$(kubectl get -f "$repo/manifests" -o name 2>/dev/null | wc -l | tr -d ' ')" "$objects"
expect "every one of them is managed by the Kustomization" \
  "$(kubectl get -f "$repo/manifests" -o jsonpath="{range .items[*]}{.metadata.labels.kustomize\.toolkit\.fluxcd\.io/name}{'\n'}{end}" 2>/dev/null | grep -c "^$NAME\$")" "$objects"
if wait_until 60 is_ready -n "$DEMO_NS" agent sre-agent; then pass "the operator provisioned the Agent (Ready, EgressEnforced: $(kubectl -n "$DEMO_NS" get agent sre-agent -o jsonpath='{.status.conditions[?(@.type=="EgressEnforced")].status}'))"; else fail "the Agent is not Ready"; fi
# The objects that have a Ready condition, as the platform sees them. Connectors and model
# providers of the examples point at services and secrets that do not exist: what they
# report is listed, not required.
kubectl get -f "$repo/manifests" -o json 2>/dev/null | python3 -c '
import json, sys
for o in json.load(sys.stdin)["items"]:
    c = [c for c in o.get("status", {}).get("conditions", []) if c["type"] == "Ready"]
    phase = o.get("status", {}).get("phase")
    state = "Ready=%s (%s)" % (c[0]["status"], c[0].get("reason", "")) if c else ("phase=%s" % phase if phase else "no status yet" if o["kind"] != "Namespace" else "")
    if state:
        print("INFO  %s/%s: %s" % (o["kind"], o["metadata"]["name"], state))'

say "Flux: a second reconciliation changes nothing"
before=$(settled "$repo/manifests") || info "the objects' status kept changing for two minutes: the comparison below may show writes of the platform"
since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
reconcile "$KS" "$NAME" || fail "the Kustomization did not reconcile again"
unchanged "second reconciliation" "$before" "$(snapshot "$repo/manifests")"
expect "Flux last wrote to each object when it created it, not now" "$(snapshot "$repo/manifests" | field 4)" "$(printf '%s\n' "$before" | field 4)"
# Flux's own account of that reconciliation: per object, "unchanged", "configured" or "created".
report=$(kubectl -n "$FLUX_NS" logs deploy/kustomize-controller --since-time="$since" 2>/dev/null | python3 -c '
import json, sys
seen = {}
for line in sys.stdin:
    try:
        e = json.loads(line)
    except ValueError:
        continue
    if isinstance(e.get("output"), dict):   # one line per stage: namespaces first, then the rest
        seen.update(e["output"])
if not seen:
    print("no report")
else:
    changed = sorted(k for k, v in seen.items() if v != "unchanged")
    print("%d objects, changed: %s" % (len(seen), ", ".join(changed) or "none"))')
case "$report" in
  "no report") info "kustomize-controller's log has no per-object report for that reconciliation (its format may differ in this version): the comparison above stands on its own" ;;
  *"changed: none") pass "Flux's own report of that reconciliation: $report" ;;
  *) fail "Flux reports changes in a reconciliation that should have made none: $report" ;;
esac
expect "the Kustomization is still Ready" "$(ready -n "$FLUX_NS" "$KS/$NAME")" "True"

say "Flux: a change in Git reaches the cluster"
generations=$(snapshot "$repo/manifests" | field 2)
sed -i.bak 's/tokens: 200000/tokens: 250000/' "$repo/manifests/20-team-sre.yaml" && rm -f "$repo/manifests/20-team-sre.yaml.bak"
grep -q 'tokens: 250000' "$repo/manifests/20-team-sre.yaml" || fail "the example Budget has no 'tokens: 200000' to change: update this script"
second=$(commit "Raise the token limit of the SRE budget")
sync "$second"
expect "the Budget in the cluster has the new limit" "$(kubectl -n "$DEMO_NS" get budget sre-budget -o jsonpath='{.spec.limits.tokens}')" "250000"
expect_match "the Kustomization applied the new commit" "$(ks '{.status.lastAppliedRevision}')" "$second\$"
expect "only the Budget got a new generation" "$(diff <(printf '%s\n' "$generations") <(snapshot "$repo/manifests" | field 2) | grep -c '^>')" "1"

say "Flux: what is removed from Git is removed from the cluster (prune)"
expect "the ToolApproval and the session exist before" "$(kubectl -n "$DEMO_NS" get toolapproval/sre-agent-x7k2p-4f9c agentsession/sre-agent-gitops -o name 2>/dev/null | wc -l | tr -d ' ')" "2"
rm "$repo/manifests/40-approval.yaml" "$repo/manifests/30-session.yaml"
third=$(commit "Remove the session and the approval")
sync "$third"
if wait_until 120 gone -n "$DEMO_NS" toolapproval/sre-agent-x7k2p-4f9c agentsession/sre-agent-gitops; then pass "the ToolApproval and the AgentSession are gone from the cluster"; else fail "still there: $(kubectl -n "$DEMO_NS" get toolapproval,agentsession -o name | tr '\n' ' ')"; fi
if wait_until 60 gone -n "$DEMO_NS" sandboxclaims.extensions.agents.x-k8s.io/sre-agent-gitops; then pass "and so is what the operator had generated for the session"; else fail "the session's sandbox claim outlived it"; fi
objects=$((objects - 2))
expect "the rest of the examples is still there" "$(kubectl get -f "$repo/manifests" -o name 2>/dev/null | wc -l | tr -d ' ')" "$objects"
expect "the Kustomization is Ready" "$(ready -n "$FLUX_NS" "$KS/$NAME")" "True"

say "Flux: a commit with an invalid manifest is refused as a whole"
good=$third
cp -R "$repo/manifests" "$work/good"      # the tree the cluster must stay at
for case in openapi cel; do
  # In one commit: an invalid object, a valid new one, and a change to an existing one.
  canary > "$repo/manifests/90-canary.yaml"
  invalid_$case > "$repo/manifests/91-invalid.yaml"
  sed -i.bak 's/tokens: 250000/tokens: 999999/' "$repo/manifests/20-team-sre.yaml" && rm -f "$repo/manifests/20-team-sre.yaml.bak"
  generations=$(snapshot "$work/good" | field 2)
  bad=$(commit "An invalid manifest ($case) among valid changes")
  sync "$bad"
  expect "$case: the Kustomization is not Ready" "$(ready -n "$FLUX_NS" "$KS/$NAME")" "False"
  message=$(ks '{.status.conditions[?(@.type=="Ready")].message}')
  if [ "$case" = openapi ]; then
    expect_match "$case: it says which object and why (a value outside the enum)" "$message" 'gitops-invalid.*(Unsupported value|bare-metal)'
  else
    expect_match "$case: it says which object and why (the CEL rule)" "$message" 'gitops-invalid.*set tokens, costEUR or both'
  fi
  expect_match "$case: the last applied commit is still the good one" "$(ks '{.status.lastAppliedRevision}')" "$good\$"
  expect "$case: the invalid object does not exist" "$(kubectl -n "$DEMO_NS" get agent,budget gitops-invalid --ignore-not-found -o name 2>/dev/null | wc -l | tr -d ' ')" "0"
  expect "$case: the valid object of the same commit was not created" "$(kubectl -n "$DEMO_NS" get budget gitops-canary --ignore-not-found -o name 2>/dev/null | wc -l | tr -d ' ')" "0"
  expect "$case: the change to an existing object was not applied" "$(kubectl -n "$DEMO_NS" get budget sre-budget -o jsonpath='{.spec.limits.tokens}')" "250000"
  expect "$case: no object got a new generation" "$(snapshot "$work/good" | field 2)" "$generations"
  # Back to a valid tree: Flux recovers by itself.
  rm -f "$repo/manifests/90-canary.yaml" "$repo/manifests/91-invalid.yaml"
  cp "$work/good/20-team-sre.yaml" "$repo/manifests/20-team-sre.yaml"
  good=$(commit "Revert the invalid commit ($case)")
  sync "$good"
  if wait_until 60 is_ready -n "$FLUX_NS" "$KS/$NAME"; then pass "$case: once the commit is reverted the Kustomization is Ready again"; else fail "$case: the Kustomization did not recover: $(ks '{.status.conditions[?(@.type=="Ready")].message}')"; fi
done

say "Flux: deleting the Kustomization removes what it manages"
kubectl -n "$FLUX_NS" delete "$KS/$NAME" --wait=false >/dev/null
if wait_until 240 gone -f "$repo/manifests"; then pass "every object of the examples is gone, the namespace included"; else fail "left by the Kustomization: $(kubectl get -f "$repo/manifests" --ignore-not-found -o name 2>/dev/null | tr '\n' ' ')"; fi

say "Result"
if [ "$failures" -eq 0 ]; then echo "GitOps (O1): PASS"; else echo "GitOps (O1): FAIL ($failures)"; fi
# The EXIT trap removes Flux, the Git server and whatever is left, and sets the exit code.
