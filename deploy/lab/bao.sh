#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Runs the OpenBao CLI inside the lab's OpenBao pod with the root token the installer kept
# (deploy/lab/openbao.sh). LAB ONLY: it is how the attack batteries and you write test
# secrets; nothing in the platform uses the root token.
#
#   deploy/lab/bao.sh kv put platform/connectors/github-api value=ghp_...
#   deploy/lab/bao.sh read -field=public_key ssh-client-signer/config/ca
set -euo pipefail
NS=${OPENBAO_NAMESPACE:-openbao}
ROOT=$(kubectl -n "$NS" get secret openbao-init -o jsonpath='{.data.root_token}' | base64 -d)
exec kubectl -n "$NS" exec -i openbao-0 -- env BAO_TOKEN="$ROOT" bao "$@"
