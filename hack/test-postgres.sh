#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Runs the tests that need a real PostgreSQL (the append-only audit trail and the
# conversation store) against the lab's instance, through a port-forward. Each test creates
# its own database and drops it; the lab's data is not touched.
#
#   export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
#   hack/test-postgres.sh [go test flags]
set -euo pipefail
cd "$(dirname "$0")/.."
NS=${PLATFORM_NS:-atalaya-system}
PORT=${PORT:-55432}

password=$(kubectl -n "$NS" get secret atalaya-postgres-owner -o jsonpath='{.data.password}' | base64 -d)
kubectl -n "$NS" port-forward svc/atalaya-postgres "$PORT":5432 >/dev/null 2>&1 &
forward=$!
trap 'kill $forward 2>/dev/null || true' EXIT
for _ in $(seq 50); do nc -z 127.0.0.1 "$PORT" 2>/dev/null && break; sleep 0.2; done

ATALAYA_TEST_POSTGRES_DSN="postgres://atalaya_owner:${password}@127.0.0.1:${PORT}/atalaya?sslmode=disable" \
  go test -count=1 "$@" ./internal/audit/... ./internal/conversation/... ./internal/connector/...
