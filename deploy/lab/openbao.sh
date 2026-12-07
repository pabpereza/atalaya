#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Installs and configures OpenBao for the lab in the current kubectl
# context. Idempotent: running it again changes nothing, or brings the configuration back.
#
#   export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
#   deploy/lab/openbao.sh
#
# What it sets up:
#   - one OpenBao server (namespace "openbao"), integrated storage on a volume, unsealed on its own
#     with a static key kept in a Secret;
#   - a KV v2 engine at "platform/": credentials of connectors and model providers;
#   - an SSH engine at "ssh-client-signer/" as a certificate authority, with the role
#     "agent-readonly" (user certificates, one principal, 5 minutes, no extensions: no TTY,
#     no forwarding);
#   - Kubernetes auth: each platform component logs in with a short-lived token of its own
#     ServiceAccount (audience "openbao") and gets only the policy it needs.
#
# LAB ONLY. In production: several replicas (three or five raft peers), TLS on the listener,
# unsealing with a KMS or an HSM instead of a key in a Secret, the root token revoked after
# the initial configuration (it is kept here, in the Secret "openbao-init", so that this
# script and the attack batteries can write test secrets), audit devices enabled, and the
# configuration applied by a pipeline, not a shell script.
set -euo pipefail

OPENBAO_VERSION=${OPENBAO_VERSION:-2.7.2}
NS=${OPENBAO_NAMESPACE:-openbao}
PLATFORM_NS=${PLATFORM_NS:-atalaya-system}
KV_MOUNT=platform
SSH_MOUNT=ssh-client-signer
AUDIENCE=openbao

echo "== OpenBao $OPENBAO_VERSION in namespace $NS"
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl label namespace "$NS" pod-security.kubernetes.io/enforce=baseline --overwrite >/dev/null

# The static unseal key: generated once, never replaced (the storage is sealed with it).
if ! kubectl -n "$NS" get secret openbao-unseal >/dev/null 2>&1; then
  kubectl -n "$NS" create secret generic openbao-unseal --from-literal=key="$(openssl rand -base64 32)" >/dev/null
fi

kubectl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: ServiceAccount
metadata: { name: openbao, namespace: $NS }
---
# OpenBao checks the ServiceAccount tokens the platform components log in with (TokenReview).
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: { name: openbao-token-review }
roleRef: { apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: "system:auth-delegator" }
subjects:
- { kind: ServiceAccount, name: openbao, namespace: $NS }
---
apiVersion: v1
kind: ConfigMap
metadata: { name: openbao-config, namespace: $NS }
data:
  openbao.hcl: |
    ui       = false
    api_addr = "http://openbao.$NS.svc:8200"
    listener "tcp" {
      address     = "0.0.0.0:8200"
      tls_disable = true          # lab only
    }
    storage "raft" {              # integrated storage, a single node in the lab
      path    = "/openbao/data"
      node_id = "openbao-0"
    }
    seal "static" {               # lab only: the key is a Secret of this namespace
      current_key_id = "lab-1"
      current_key    = "file:///openbao/unseal/key"
    }
---
apiVersion: v1
kind: Service
metadata: { name: openbao, namespace: $NS }
spec:
  selector: { app.kubernetes.io/name: openbao }
  ports:
  - { name: http, port: 8200, targetPort: 8200 }
---
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: openbao
  namespace: $NS
  labels: { app.kubernetes.io/name: openbao }
spec:
  serviceName: openbao
  replicas: 1
  selector:
    matchLabels: { app.kubernetes.io/name: openbao }
  template:
    metadata:
      labels: { app.kubernetes.io/name: openbao }
    spec:
      serviceAccountName: openbao
      securityContext: { runAsNonRoot: true, runAsUser: 100, runAsGroup: 1000, fsGroup: 1000, seccompProfile: { type: RuntimeDefault } }
      containers:
      - name: openbao
        image: quay.io/openbao/openbao:$OPENBAO_VERSION
        command: ["bao", "server", "-config=/openbao/config/openbao.hcl"]
        env:
        - { name: BAO_ADDR, value: "http://127.0.0.1:8200" }
        - { name: HOME, value: /tmp }
        - name: POD_IP
          valueFrom: { fieldRef: { fieldPath: status.podIP } }
        - { name: BAO_CLUSTER_ADDR, value: "http://\$(POD_IP):8201" }
        ports:
        - { name: http, containerPort: 8200 }
        readinessProbe:
          # Ready once initialized and unsealed.
          httpGet: { path: "/v1/sys/health?standbyok=true", port: http }
          periodSeconds: 3
        securityContext: { allowPrivilegeEscalation: false, capabilities: { drop: ["ALL"] } }
        resources:
          requests: { cpu: 50m, memory: 96Mi }
          limits: { memory: 384Mi }
        volumeMounts:
        - { name: data, mountPath: /openbao/data }
        - { name: config, mountPath: /openbao/config }
        - { name: unseal, mountPath: /openbao/unseal, readOnly: true }
      volumes:
      - name: config
        configMap: { name: openbao-config }
      - name: unseal
        secret: { secretName: openbao-unseal }
  volumeClaimTemplates:
  - metadata: { name: data }
    spec:
      accessModes: ["ReadWriteOnce"]
      resources: { requests: { storage: 1Gi } }
---
# Only the platform components that hold a role may reach OpenBao; sandboxes never can
# (their own policy stops them as well).
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: { name: openbao, namespace: $NS }
spec:
  podSelector:
    matchLabels: { app.kubernetes.io/name: openbao }
  policyTypes: ["Ingress"]
  ingress:
  - from:
    - namespaceSelector:
        matchLabels: { kubernetes.io/metadata.name: $PLATFORM_NS }
      podSelector:
        matchLabels: { atalaya.dev/secret-store-client: "true" }
    ports:
    - { protocol: TCP, port: 8200 }
YAML

echo "== waiting for the server"
for _ in $(seq 120); do
  phase=$(kubectl -n "$NS" get pod openbao-0 -o jsonpath='{.status.phase}' 2>/dev/null || true)
  [ "$phase" = Running ] && break
  sleep 2
done
[ "${phase:-}" = Running ] || { echo "openbao-0 is not running" >&2; kubectl -n "$NS" get pods >&2; exit 1; }

bao_raw() { kubectl -n "$NS" exec -i openbao-0 -- "$@"; }
for _ in $(seq 60); do
  status=$(bao_raw bao status -format=json 2>/dev/null || true)
  [ -n "$status" ] && break
  sleep 1
done
initialized=$(printf '%s' "$status" | python3 -c 'import json,sys; print(json.load(sys.stdin)["initialized"])')
if [ "$initialized" != True ]; then
  echo "== initializing"
  init=$(bao_raw bao operator init -format=json -recovery-shares=1 -recovery-threshold=1)
  kubectl -n "$NS" create secret generic openbao-init \
    --from-literal=root_token="$(printf '%s' "$init" | python3 -c 'import json,sys; print(json.load(sys.stdin)["root_token"])')" \
    --from-literal=init.json="$init" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
fi
kubectl -n "$NS" rollout status statefulset/openbao --timeout=120s >/dev/null

ROOT=$(kubectl -n "$NS" get secret openbao-init -o jsonpath='{.data.root_token}' | base64 -d)
bao() { kubectl -n "$NS" exec -i openbao-0 -- env BAO_TOKEN="$ROOT" bao "$@"; }

echo "== secret engines"
mounts=$(bao secrets list -format=json)
has_mount() { printf '%s' "$mounts" | python3 -c "import json,sys; sys.exit(0 if '$1/' in json.load(sys.stdin) else 1)"; }
has_mount "$KV_MOUNT"  || bao secrets enable -path="$KV_MOUNT" -version=2 kv >/dev/null
has_mount "$SSH_MOUNT" || bao secrets enable -path="$SSH_MOUNT" ssh >/dev/null
# The CA key is generated inside OpenBao and never leaves it.
bao read "$SSH_MOUNT/config/ca" >/dev/null 2>&1 || bao write "$SSH_MOUNT/config/ca" generate_signing_key=true key_type=ed25519 >/dev/null
# One principal, five minutes by default and ten at most, and no extensions at all: a
# certificate of this role cannot ask for a terminal or forward anything.
bao write "$SSH_MOUNT/roles/agent-readonly" - >/dev/null <<'JSON'
{
  "key_type": "ca",
  "allow_user_certificates": true,
  "allow_host_certificates": false,
  "allowed_users": "agent-readonly",
  "default_user": "agent-readonly",
  "allowed_extensions": "",
  "default_extensions": {},
  "allowed_critical_options": "",
  "allow_user_key_ids": true,
  "ttl": "5m",
  "max_ttl": "10m"
}
JSON

echo "== Kubernetes auth"
bao auth list -format=json | python3 -c "import json,sys; sys.exit(0 if 'kubernetes/' in json.load(sys.stdin) else 1)" \
  || bao auth enable kubernetes >/dev/null
# In a pod, OpenBao uses its own ServiceAccount token and the cluster CA to call TokenReview.
bao write auth/kubernetes/config kubernetes_host=https://kubernetes.default.svc >/dev/null

policy() { # name, then the policy on stdin
  bao policy write "$1" - >/dev/null
}
role() { # component: ServiceAccount atalaya-<component> of the platform namespace
  bao write "auth/kubernetes/role/atalaya-$1" \
    bound_service_account_names="atalaya-$1" bound_service_account_namespaces="$PLATFORM_NS" \
    audience="$AUDIENCE" token_policies="atalaya-$1" token_ttl=10m token_max_ttl=30m >/dev/null
}
# Copies credentials of mcp connectors and model providers into Secrets the gateway reads.
policy atalaya-secret-sync <<HCL
path "$KV_MOUNT/data/*" { capabilities = ["read"] }
HCL
role secret-sync
# Reads the credentials of http connectors, and nothing else.
policy atalaya-http-connector <<HCL
path "$KV_MOUNT/data/connectors/*" { capabilities = ["read"] }
HCL
role http-connector
# Signs short-lived SSH certificates; it can read no secret and cannot change the roles.
policy atalaya-ssh-connector <<HCL
path "$SSH_MOUNT/sign/*" { capabilities = ["create", "update"] }
HCL
role ssh-connector

echo "OpenBao $OPENBAO_VERSION ready: KV v2 at $KV_MOUNT/, SSH CA at $SSH_MOUNT/ (role agent-readonly)."
echo "SSH CA public key (for TrustedUserCAKeys on the hosts):"
bao read -field=public_key "$SSH_MOUNT/config/ca"
