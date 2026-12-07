#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# PostgreSQL for the audit trail and the conversation history in the
# lab. Idempotent: running it again keeps the data and the credentials and applies the schema
# again (the schema files are idempotent too).
#
#   export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
#   deploy/lab/postgres.sh
#
# What it leaves in the platform namespace:
#   Secret atalaya-postgres-owner   the owner's password: only PostgreSQL itself and the
#                                   schema job use it
#   Secret atalaya-audit-db         key "dsn": how the platform's components connect, as the
#                                   role "atalaya_app" (INSERT and SELECT on the audit trail)
# The passwords are random, generated here, and never written to a file.
set -euo pipefail
cd "$(dirname "$0")"

NS=${PLATFORM_NS:-atalaya-system}
ROOT=../..
random() { LC_ALL=C tr -dc 'a-zA-Z0-9' </dev/urandom | head -c 32 || true; }

secret_value() { # secret, key
  kubectl -n "$NS" get secret "$1" -o "jsonpath={.data.$2}" 2>/dev/null | base64 -d 2>/dev/null || true
}

echo "== credentials"
owner_password=$(secret_value atalaya-postgres-owner password)
if [ -z "$owner_password" ]; then
  owner_password=$(random)
  kubectl -n "$NS" create secret generic atalaya-postgres-owner --from-literal=password="$owner_password" >/dev/null
fi
app_password=$(secret_value atalaya-postgres-app password)
if [ -z "$app_password" ]; then
  app_password=$(random)
  kubectl -n "$NS" create secret generic atalaya-postgres-app --from-literal=password="$app_password" >/dev/null
fi
kubectl -n "$NS" create secret generic atalaya-audit-db \
  --from-literal=dsn="postgres://atalaya_app:${app_password}@atalaya-postgres.${NS}.svc:5432/atalaya?sslmode=disable" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null

echo "== PostgreSQL"
kubectl apply -f postgres/postgres.yaml >/dev/null
kubectl -n "$NS" rollout status statefulset/atalaya-postgres --timeout=180s

echo "== schema"
kubectl -n "$NS" create configmap atalaya-postgres-schema \
  --from-file=10-audit.sql="$ROOT/internal/audit/schema.sql" \
  --from-file=20-conversation.sql="$ROOT/internal/conversation/schema.sql" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$NS" delete job atalaya-postgres-schema --ignore-not-found >/dev/null
kubectl apply -f - >/dev/null <<YAML
apiVersion: batch/v1
kind: Job
metadata:
  name: atalaya-postgres-schema
  namespace: $NS
spec:
  backoffLimit: 4
  ttlSecondsAfterFinished: 600
  template:
    metadata:
      labels:
        app.kubernetes.io/name: atalaya-postgres-schema
    spec:
      restartPolicy: OnFailure
      automountServiceAccountToken: false
      securityContext:
        runAsNonRoot: true
        runAsUser: 70
        seccompProfile: { type: RuntimeDefault }
      containers:
      - name: psql
        image: docker.io/library/postgres:18.6-alpine
        command: ["sh", "-ec"]
        args:
        - |
          for f in /schema/*.sql; do
            psql -v ON_ERROR_STOP=1 -h atalaya-postgres -U atalaya_owner -d atalaya -f "\$f"
          done
          # The application role's password, passed as a variable so that it is never part of a command line.
          psql -v ON_ERROR_STOP=1 -h atalaya-postgres -U atalaya_owner -d atalaya -v pw="\$APP_PASSWORD" <<'SQL'
          ALTER ROLE atalaya_app PASSWORD :'pw';
          SQL
        env:
        - name: PGPASSWORD
          valueFrom: { secretKeyRef: { name: atalaya-postgres-owner, key: password } }
        - name: APP_PASSWORD
          valueFrom: { secretKeyRef: { name: atalaya-postgres-app, key: password } }
        securityContext:
          allowPrivilegeEscalation: false
          capabilities: { drop: ["ALL"] }
        volumeMounts:
        - { name: schema, mountPath: /schema, readOnly: true }
      volumes:
      - name: schema
        configMap: { name: atalaya-postgres-schema }
YAML
kubectl -n "$NS" wait job/atalaya-postgres-schema --for=condition=Complete --timeout=120s >/dev/null

echo "PostgreSQL ready: Secret $NS/atalaya-audit-db holds the DSN of the application role."
