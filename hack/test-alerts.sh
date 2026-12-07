#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Checks and tests the platform's alert rules (deploy/lab/observability/alerts.yaml) with
# promtool: the syntax of every rule, and the cases of alerts_test.yaml.
#
#   hack/test-alerts.sh            # make test-alerts
#
# promtool comes with Prometheus (brew install prometheus, or the release archive). Without
# it in the PATH, PROMTOOL_IMAGE runs it from a container image with docker or podman:
#   PROMTOOL_IMAGE=quay.io/prometheus/prometheus:v3.16.0 hack/test-alerts.sh
# and without a container runtime either, PROMTOOL_IN_CLUSTER=1 runs it in a short-lived pod
# of the current kubectl context, from the image of the lab's Prometheus (or PROMTOOL_IMAGE):
#   PROMTOOL_IN_CLUSTER=1 hack/test-alerts.sh
set -euo pipefail
cd "$(dirname "$0")/../deploy/lab/observability"

if command -v promtool >/dev/null 2>&1; then
  run() { promtool "$@"; }
elif [ -n "${PROMTOOL_IMAGE:-}" ]; then
  runtime=$(command -v docker || command -v podman) || { echo "PROMTOOL_IMAGE is set but neither docker nor podman is installed" >&2; exit 2; }
  run() { "$runtime" run --rm -v "$PWD:/rules:ro" -w /rules --entrypoint promtool "$PROMTOOL_IMAGE" "$@"; }
elif [ "${PROMTOOL_IN_CLUSTER:-}" = 1 ]; then
  # The promtool of the image the lab's Prometheus runs (the pinned version, already on the
  # node): a short-lived pod with a scratch volume gets the two files, runs promtool and is
  # deleted. Nothing is installed anywhere, and the running Prometheus is not touched.
  ns=${OBSERVABILITY_NS:-atalaya-observability}
  image=${PROMTOOL_IMAGE:-$(kubectl -n "$ns" get deploy prometheus -o jsonpath='{.spec.template.spec.containers[0].image}' 2>/dev/null)}
  [ -n "$image" ] || { echo "PROMTOOL_IN_CLUSTER=1 but no Prometheus in $ns to take the image from (deploy/lab/observability.sh), and no PROMTOOL_IMAGE" >&2; exit 2; }
  pod=atalaya-promtool-$$
  trap 'kubectl -n "$ns" delete pod "$pod" --ignore-not-found --wait=false >/dev/null 2>&1 || true' EXIT
  kubectl -n "$ns" apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: $pod
  labels: { app.kubernetes.io/name: atalaya-promtool }
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  terminationGracePeriodSeconds: 0
  securityContext: { runAsNonRoot: true, runAsUser: 65534, seccompProfile: { type: RuntimeDefault } }
  containers:
  - name: promtool
    image: $image
    imagePullPolicy: IfNotPresent
    command: ["sleep", "600"]
    workingDir: /work
    securityContext: { allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: { drop: ["ALL"] } }
    resources: { requests: { cpu: 10m, memory: 32Mi }, limits: { memory: 128Mi } }
    volumeMounts:
    - { name: work, mountPath: /work }
    - { name: tmp, mountPath: /tmp }      # promtool keeps the test's storage there
  volumes:
  - { name: work, emptyDir: { sizeLimit: 8Mi } }
  - { name: tmp, emptyDir: { sizeLimit: 64Mi } }
YAML
  kubectl -n "$ns" wait pod/"$pod" --for=condition=Ready --timeout=120s >/dev/null
  for f in alerts.yaml alerts_test.yaml; do
    kubectl -n "$ns" exec -i "$pod" -- sh -c "cat > /work/$f" < "$f"
  done
  echo "promtool of $image, in the pod $ns/$pod"
  run() { kubectl -n "$ns" exec "$pod" -- promtool "$@"; }
else
  echo "promtool is not installed: install Prometheus, set PROMTOOL_IMAGE, or set PROMTOOL_IN_CLUSTER=1 (see the header of this script)" >&2
  exit 2
fi

run check rules alerts.yaml
run test rules alerts_test.yaml
