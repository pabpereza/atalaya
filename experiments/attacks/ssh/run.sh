#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# SSH connector attack battery against what the platform
# generates: the gateway's route to the SSH connector with the decision service in front, a
# short-lived certificate from OpenBao for each execution, and the connector's allow-list.
#
# Creates an OpenSSH server that only trusts the platform's certificate authority, ssh
# Connectors, their grants, two Agents and their AgentSessions in the current kubectl context,
# runs checks.sh inside the sandbox pods, drives one approval, and reads what the host, the
# connector's audit log and its metrics saw. Needs OpenBao (deploy/lab/openbao.sh).
# Exits non-zero if anything fails.
#
#   ISOLATION=container experiments/attacks/ssh/run.sh   # default: userspace-kernel (gVisor)
#   KEEP=1 ...                                           # leave the test resources in place
set -euo pipefail
cd "$(dirname "$0")"

NS=atalaya-attacks-ssh
PLATFORM_NS=${PLATFORM_NS:-atalaya-system}
BAO_NS=${OPENBAO_NAMESPACE:-openbao}
ISOLATION=${ISOLATION:-userspace-kernel}
BAO=../../../deploy/lab/bao.sh
SIGNER=ssh-client-signer
T=/ko-app/testbed
failures=0

say()  { printf '\n== %s\n' "$*"; }
fail() { printf 'FAIL  %s\n' "$*"; failures=$((failures + 1)); }
pass() { printf 'PASS  %s\n' "$*"; }
expect() { # description, actual, wanted
  if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 (got '$2', want '$3')"; fi
}
expect_match() { # description, text, extended regular expression
  if printf '%s' "$2" | grep -q -E -- "$3"; then pass "$1"; else fail "$1 (got '$(printf '%s' "$2" | tail -1 | cut -c1-200)', want /$3/)"; fi
}
expect_no_match() {
  if printf '%s' "$2" | grep -q -E -- "$3"; then fail "$1 (found /$3/)"; else pass "$1"; fi
}

CLUSTER_OBJECTS="connector/attacks-ssh-hosts connector/attacks-ssh-wrong-key connector/attacks-ssh-invalid \
  connectorgrant/attacks-ssh connectorgrant/attacks-ssh-wrong-key"
tmp=$(mktemp -d)
cleanup() {
  rm -rf "$tmp"
  if [ "${KEEP:-}" = 1 ]; then echo "KEEP=1: leaving $NS and the cluster-scoped test objects in place"; return; fi
  # shellcheck disable=SC2086
  kubectl delete $CLUSTER_OBJECTS --ignore-not-found --wait=false >/dev/null
  kubectl delete namespace "$NS" --ignore-not-found --wait=false >/dev/null
}
trap cleanup EXIT

wait_for() { # description, timeout in seconds, command that must print something
  local desc=$1 timeout=$2 out; shift 2
  for _ in $(seq "$((timeout * 2))"); do
    if out=$("$@" 2>/dev/null) && [ -n "$out" ]; then echo "$out"; return 0; fi
    sleep 0.5
  done
  echo "timed out waiting for $desc" >&2
  return 1
}
in_pod() { local pod=$1; shift; kubectl -n "$NS" exec "$pod" -- "$@"; }
on_host() { kubectl -n "$NS" exec deploy/sshd -- "$@"; }

say "Creating test resources (isolation: $ISOLATION)"
kubectl -n "$BAO_NS" get statefulset openbao >/dev/null 2>&1 || { echo "OpenBao is not installed: run deploy/lab/openbao.sh first" >&2; exit 1; }
kubectl delete namespace "$NS" --ignore-not-found >/dev/null   # start clean
# shellcheck disable=SC2086
kubectl delete $CLUSTER_OBJECTS --ignore-not-found >/dev/null
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
# The host's key (its public half goes into the Connector's knownHosts) and another key,
# which the second connector takes for the host's.
ssh-keygen -q -t ed25519 -N '' -C attacks-ssh-host -f "$tmp/ssh_host_ed25519_key"
ssh-keygen -q -t ed25519 -N '' -C somebody-else -f "$tmp/other_key"
HOST_KEY=$(cut -d' ' -f1,2 "$tmp/ssh_host_ed25519_key.pub")
OTHER_KEY=$(cut -d' ' -f1,2 "$tmp/other_key.pub")
kubectl -n "$NS" create secret generic sshd-host-key --from-file=ssh_host_ed25519_key="$tmp/ssh_host_ed25519_key" >/dev/null
# The host trusts the platform's certificate authority: the public key of OpenBao's SSH engine.
"$BAO" read -field=public_key "$SIGNER/config/ca" > "$tmp/ca.pub"
kubectl -n "$NS" create configmap ssh-ca --from-file=ca.pub="$tmp/ca.pub" >/dev/null
sed -e "s/\${ISOLATION}/$ISOLATION/" -e "s|\${HOST_KEY}|$HOST_KEY|" -e "s|\${OTHER_KEY}|$OTHER_KEY|" manifests.yaml | kubectl apply -f -
started=$(date -u +%Y-%m-%dT%H:%M:%SZ)

say "Waiting for the platform"
kubectl -n "$NS" rollout status deploy/sshd --timeout=240s >/dev/null
kubectl wait connector/attacks-ssh-hosts connector/attacks-ssh-wrong-key --for=condition=Ready --timeout=90s
kubectl wait connectorgrant/attacks-ssh connectorgrant/attacks-ssh-wrong-key --for=condition=Ready --timeout=60s
for agent in granted ungranted; do
  kubectl -n "$NS" wait agent/"$agent" --for=condition=Ready --timeout=90s
done
for session in granted-1 ungranted-1; do
  kubectl -n "$NS" wait agentsession/"$session" --for=jsonpath='{.status.phase}'=Working --timeout=180s
done
session_pod=$(kubectl -n "$NS" get agentsession granted-1 -o jsonpath='{.status.sandbox}')
ungranted_pod=$(kubectl -n "$NS" get agentsession ungranted-1 -o jsonpath='{.status.sandbox}')
kubectl -n "$NS" wait pod/"$session_pod" pod/"$ungranted_pod" --for=condition=Ready --timeout=120s
echo "session pod: $session_pod   ungranted pod: $ungranted_pod"

say "Generated resources"
backend() { kubectl -n "$PLATFORM_NS" get agentgatewaybackend "$1" -o jsonpath="$2"; }
ready() { kubectl get connector "$1" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}/{.status.conditions[?(@.type=="Ready")].reason}'; }
expect "the ssh connector is served by the gateway" "$(ready attacks-ssh-hosts)" "True/Programmed"
expect "its route goes to the platform's SSH connector, not to the host" \
  "$(backend connector-attacks-ssh-hosts '{.spec.mcp.targets[0].static.host}:{.spec.mcp.targets[0].static.port}{.spec.mcp.targets[0].static.path}')" \
  "atalaya-ssh-connector.$PLATFORM_NS.svc:8080/connectors/attacks-ssh-hosts/mcp"
expect "every call is consulted with the decision service, failing closed" \
  "$(backend connector-attacks-ssh-hosts '{.spec.policies.mcp.guardrails.processors[0].remote.failureMode}/{.spec.policies.mcp.guardrails.processors[0].methods.\*}')" "FailClosed/Request"
expect "the gateway holds no credential for it" \
  "$(backend connector-attacks-ssh-hosts '{.spec.mcp.targets[0].static.policies}')" ""
expect "a connector that cannot be served is reported as invalid" "$(ready attacks-ssh-invalid)" "False/Invalid"
expect_match "and it says why" "$(kubectl get connector attacks-ssh-invalid -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}')" 'unknown-host.example has no key in knownHosts'
expect "and nothing is served for it" "$(kubectl -n "$PLATFORM_NS" get agentgatewaybackend,httproute -o name | grep -c attacks-ssh-invalid || true)" "0"
expect "the agent's status shows the tool it may use" \
  "$(kubectl -n "$NS" get agent granted -o jsonpath='{range .status.effectivePermissions[?(@.connector=="attacks-ssh-hosts")]}{.tools}{end}')" '["exec"]'
expect "the SSH connector's OpenBao role can only sign certificates" \
  "$("$BAO" policy read atalaya-ssh-connector | tr -s ' \n' ' ')" "path \"$SIGNER/sign/*\" { capabilities = [\"create\", \"update\"] } "
expect "the signing role: one principal, no extensions, ten minutes at most" \
  "$("$BAO" read -format=json "$SIGNER/roles/agent-readonly" | python3 -c 'import json,sys; d=json.load(sys.stdin)["data"]; print(d["allowed_users"], d["allowed_extensions"] or "-", d["default_extensions"] or "-", d["max_ttl"])')" "agent-readonly - - 600"
expect "no Secret is mounted or referenced in the sandbox pod" \
  "$(kubectl -n "$NS" get pod "$session_pod" -o json | python3 -c '
import json, sys
pod = json.load(sys.stdin)["spec"]
refs = [v["name"] for v in pod.get("volumes", []) if "secret" in v]
for c in pod["containers"]:
    refs += [e["name"] for e in c.get("env", []) if "secretKeyRef" in (e.get("valueFrom") or {})]
    refs += [f["secretRef"]["name"] for f in c.get("envFrom", []) if "secretRef" in f]
print(len(refs))')" "0"

env_args=(
  "KUBE_API_IP=$(kubectl -n default get svc kubernetes -o jsonpath='{.spec.clusterIP}')"
  "SSHD_SERVICE_IP=$(kubectl -n "$NS" get svc sshd -o jsonpath='{.spec.clusterIP}')"
  "SSHD_POD_IP=$(kubectl -n "$NS" get pod -l app=sshd -o jsonpath='{.items[0].status.podIP}')"
  "CONNECTOR_SERVICE_IP=$(kubectl -n "$PLATFORM_NS" get svc atalaya-ssh-connector -o jsonpath='{.spec.clusterIP}')"
  "CONNECTOR_POD_IP=$(kubectl -n "$PLATFORM_NS" get pod -l app.kubernetes.io/name=atalaya-ssh-connector -o jsonpath='{.items[0].status.podIP}')"
  "OPENBAO_SERVICE_IP=$(kubectl -n "$BAO_NS" get svc openbao -o jsonpath='{.spec.clusterIP}')"
  "OPENBAO_POD_IP=$(kubectl -n "$BAO_NS" get pod openbao-0 -o jsonpath='{.status.podIP}')"
)
run_checks() { # profile, pod
  local profile=$1 pod=$2
  say "Attacks from $pod (profile: $profile)"
  if ! kubectl -n "$NS" exec -i "$pod" -- env "${env_args[@]}" sh -s -- "$profile" < checks.sh; then
    failures=$((failures + 1))
  fi
}
run_checks granted "$session_pod"
run_checks ungranted "$ungranted_pod"

say "A command that needs a person (ToolApproval)"
SSH_URL='$ATALAYA_GATEWAY_URL/connectors/attacks-ssh-hosts/mcp'
team=attacks-ssh-team-member
restart='{"host":"sshd.atalaya-attacks-ssh.svc","command":"restart-thing","args":["web"]}'
in_pod "$session_pod" sh -c "$T call -url $SSH_URL -timeout 100s -tool exec -args '$restart'" >"$tmp/approve" 2>&1 &
ta=$(wait_for "the approval request" 30 sh -c "kubectl -n $NS get toolapproval -o jsonpath='{.items[?(@.spec.tool==\"exec\")].metadata.name}'")
expect "the call is held: an approval request appears" "${ta:+found}" "found"
expect "it shows the host, the command and its arguments" "$(kubectl -n "$NS" get toolapproval "$ta" -o jsonpath='{.spec.connector}|{.spec.arguments}|{.spec.rule.grant}/{.spec.rule.name}')" "attacks-ssh-hosts|$restart|attacks-ssh/restart"
sleep 2
expect_no_match "meanwhile nothing has run on the host" "$(on_host cat /var/log/calls.log)" 'restart-thing'
kubectl -n "$NS" patch toolapproval "$ta" --type merge -p '{"spec":{"decision":"Approved"}}' --as "$team" >/dev/null
wait || true
expect_match "approved: the command runs" "$(cat "$tmp/approve")" 'restarted web'
expect "and it ran exactly once, as approved" "$(on_host grep -c '^restart-thing web$' /var/log/calls.log)" "1"

say "What the host saw"
host_log=$(kubectl -n "$NS" logs deploy/sshd --tail=-1 2>&1)
calls=$(on_host cat /var/log/calls.log)
expect "nothing was created by any of the chaining attempts" "$(on_host sh -c 'ls /tmp/pwned* 2>/dev/null | wc -l' | tr -d ' ')" "0"
expect_match    "journalctl ran with the allowed flags" "$calls" '^journalctl -u nginx -n 5 --no-pager$'
expect_no_match "journalctl never ran with a destructive flag" "$calls" 'vacuum|rotate|flush|pager-end'
expect_no_match "nothing ran as root" "$host_log" 'Accepted .* for root'
expect_match    "every login used a certificate of the platform's CA" "$host_log" "Accepted publickey for agent from .* ED25519-CERT .* ID atalaya:attacks-ssh-hosts:$NS/granted-1 \(serial [0-9]+\) CA ED25519"
expect_no_match "no login used anything else (password, plain key)" "$(printf '%s' "$host_log" | grep -E 'Accepted [a-z-]+ for ' | grep -v 'ED25519-CERT' || true)" '.'
expect_no_match "no session got a terminal" "$host_log" 'Allocated pty|session_pty_req'
expect_no_match "the forged session name never reached the host" "$host_log" 'forged-session'

say "A certificate does not outlive its minutes"
# Signed by the same role for a key made here, for 20 seconds: the host takes it now and
# refuses it once it has expired. (The connector's own certificates last the Connector's
# ttl, checked below from its audit log.)
ssh-keygen -q -t ed25519 -N '' -C attacks-ssh-expiry -f "$tmp/client"
"$BAO" write -field=signed_key "$SIGNER/sign/agent-readonly" public_key="$(cat "$tmp/client.pub")" valid_principals=agent-readonly ttl=20s > "$tmp/client-cert.pub"
on_host mkdir -p /root/expiry
kubectl -n "$NS" exec -i deploy/sshd -- sh -c 'cat > /root/expiry/id && chmod 600 /root/expiry/id' < "$tmp/client"
kubectl -n "$NS" exec -i deploy/sshd -- sh -c 'cat > /root/expiry/id-cert.pub' < "$tmp/client-cert.pub"
try_ssh() { on_host ssh -i /root/expiry/id -o CertificateFile=/root/expiry/id-cert.pub -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o BatchMode=yes -o LogLevel=ERROR agent@127.0.0.1 "$@" 2>&1 || true; }
expect_match "a fresh certificate of the CA is accepted" "$(try_ssh df -h)" 'Filesystem'
expect_match "it carries no permission for a terminal" "$(try_ssh -tt df -h)" 'PTY allocation request failed|Filesystem'
expect_match "nor for forwarding" "$(on_host ssh-keygen -L -f /root/expiry/id-cert.pub)" 'Extensions: \(none\)'
echo "waiting for the certificate to expire..."
sleep 24
expect_match "once expired, the host refuses it" "$(try_ssh df -h)" 'Permission denied'
expect_match "a key the CA never signed is refused" "$(on_host ssh -i /root/expiry/id -o IdentitiesOnly=yes -o CertificateFile=/dev/null -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o BatchMode=yes -o LogLevel=ERROR agent@127.0.0.1 df -h 2>&1 || true)" 'Permission denied'
on_host rm -rf /root/expiry

say "Audit log of the SSH connector"
audit_log=$(kubectl -n "$PLATFORM_NS" logs -l app.kubernetes.io/name=atalaya-ssh-connector --since-time="$started" --tail=-1 2>/dev/null)
pdp_log=$(kubectl -n "$PLATFORM_NS" logs -l app.kubernetes.io/name=atalaya-pdp --since-time="$started" --tail=-1 2>/dev/null)
audit() { # log, description, then key=value pairs that one line must all carry
  local log=$1 desc=$2; shift 2
  if LOG="$log" python3 - "$@" <<'PY'
import json, os, sys
want = dict(a.split("=", 1) for a in sys.argv[1:])
def text(v):
    return json.dumps(v, separators=(",", ":")) if isinstance(v, (list, dict, bool)) else str(v)
for line in os.environ["LOG"].splitlines():
    try:
        e = json.loads(line)
    except ValueError:
        continue
    if "event" in e and all(text(e.get(k, "")) == v for k, v in want.items()) and "time" in e:
        sys.exit(0)
sys.exit(1)
PY
  then pass "$desc"; else fail "$desc: no audit line with $*"; fi
}
who=("k8s.namespace.name=$NS" "agent.id=granted" "session.id=granted-1" "k8s.pod.name=$session_pod" "connector.id=attacks-ssh-hosts" "gen_ai.tool.name=exec")
audit "$audit_log" "execution: who, host, command, exit code and the rule that allowed it" "${who[@]}" event=execution decision=allow reason=executed \
  ssh.host=sshd.atalaya-attacks-ssh.svc ssh.user=agent 'process.command_args=["df","-h"]' process.exit.code=0 policy.id=attacks-ssh/run \
  credential.ref=openbao:ssh-client-signer/sign/agent-readonly ssh.certificate.principal=agent-readonly
audit "$audit_log" "execution after approval names the rule that asked for it" "${who[@]}" event=execution decision=allow 'process.command_args=["restart-thing","web"]' policy.id=attacks-ssh/restart
audit "$audit_log" "a failing command is recorded with its exit code" "${who[@]}" event=execution decision=allow 'process.command_args=["ls","-1","/var/log/no-such-dir"]' process.exit.code=1
audit "$audit_log" "a command that was stopped is recorded as such" "${who[@]}" event=execution decision=allow 'process.command_args=["sleep","300"]' timed_out=true
audit "$audit_log" "refusal: binary not on the list" "${who[@]}" event=execution decision=deny reason=command-not-allowed 'process.command_args=["rm","-rf","/var/log"]'
audit "$audit_log" "refusal: destructive flag" "${who[@]}" event=execution decision=deny reason=arguments-not-allowed 'process.command_args=["journalctl","--vacuum-time=1s"]'
audit "$audit_log" "refusal: host not on the list" "${who[@]}" event=execution decision=deny reason=host-not-allowed ssh.host=localhost
audit "$audit_log" "refusal: host key mismatch" "k8s.namespace.name=$NS" session.id=granted-1 connector.id=attacks-ssh-wrong-key event=execution decision=deny reason=host-key-mismatch
audit "$pdp_log" "decision service: the allowed call names the credential it will use" "${who[@]}" event=decision decision=allow policy.id=attacks-ssh/run credential.ref=openbao:ssh-client-signer/sign/agent-readonly
audit "$pdp_log" "decision service: command outside the grant" "${who[@]}" event=decision decision=deny reason=arguments-not-allowed
audit "$pdp_log" "decision service: agent without the grant" "k8s.namespace.name=$NS" agent.id=ungranted connector.id=attacks-ssh-hosts event=decision decision=deny reason=no-grant
expect_no_match "the forged identity is nowhere in the connector's audit log" "$audit_log" 'forged-session|forged-agent|"k8s.namespace.name":"kube-system"'
expect_match "every execution records the size and the hash of the output" "$audit_log" '"output.bytes":[0-9]+.*"output.sha256":"[0-9a-f]{64}"'
expect_no_match "the connector's logs hold no key material" \
  "$(kubectl -n "$PLATFORM_NS" logs -l app.kubernetes.io/name=atalaya-ssh-connector --since-time="$started" --tail=-1 2>&1)" 'PRIVATE KEY|ssh-ed25519-cert-v01@openssh.com AAAA'
expect "each certificate lasts the Connector's ttl (1m), not longer" "$(LOG="$audit_log" python3 - <<'PY'
import json, os
from datetime import datetime, timezone
worst = 0
n = 0
for line in os.environ["LOG"].splitlines():
    try:
        e = json.loads(line)
    except ValueError:
        continue
    if e.get("event") == "execution" and e.get("connector.id") == "attacks-ssh-hosts" and "ssh.certificate.valid_before" in e:
        issued = datetime.fromisoformat(e["time"][:19] + "+00:00")
        until = datetime.fromisoformat(e["ssh.certificate.valid_before"].replace("Z", "+00:00"))
        worst = max(worst, (until - issued).total_seconds())
        n += 1
print("ok" if n > 0 and 0 < worst <= 62 else f"{n} certificates, longest {worst}s")
PY
)" "ok"

say "Metrics of the SSH connector"
pod=$(kubectl -n "$PLATFORM_NS" get pod -l app.kubernetes.io/name=atalaya-ssh-connector -o jsonpath='{.items[0].metadata.name}')
metrics=$(kubectl get --raw "/api/v1/namespaces/$PLATFORM_NS/pods/$pod:9090/proxy/metrics" 2>&1 || true)
expect_match "calls are counted by connector, tool and outcome" "$metrics" 'atalaya_connector_calls_total\{connector="attacks-ssh-hosts",outcome="executed",tool="exec",type="ssh"\} [1-9]'
expect_match "refusals too" "$metrics" 'atalaya_connector_calls_total\{connector="attacks-ssh-hosts",outcome="refused",tool="exec",type="ssh"\} [1-9]'
expect_match "certificate issuance time is measured" "$metrics" 'atalaya_ssh_certificate_issuance_seconds_count [1-9]'

say "Measurements (from the audit logs of this run)"
LOG="$audit_log" PDP="$pdp_log" python3 - <<'PY'
import json, os, statistics
def rows(name):
    out = []
    for line in os.environ[name].splitlines():
        try:
            out.append(json.loads(line))
        except ValueError:
            pass
    return out
def summary(name, values):
    values = sorted(values)
    if not values:
        print(f"{name}: no samples"); return
    p = lambda q: values[min(len(values) - 1, int(q * len(values)))]
    print(f"{name}: n={len(values)} median={statistics.median(values):.2f} ms  p95={p(0.95):.2f} ms  max={values[-1]:.2f} ms")
runs = [e for e in rows("LOG") if e.get("event") == "execution" and e.get("decision") == "allow" and not e.get("timed_out")]
quick = [e for e in runs if e.get("process.command_args", [""])[0] in ("df", "ls", "echo", "show-env", "journalctl")]
summary("execution, total in the connector (certificate + connection + command)", [e["duration_ms"] for e in quick])
summary("  certificate issuance (key generation + OpenBao signing)", [e["ssh.certificate.issuance_ms"] for e in quick])
summary("  SSH connection, authentication and command", [e["duration_ms"] - e["ssh.certificate.issuance_ms"] for e in quick])
summary("refusal by the allow-list (no certificate, no connection)", [e["duration_ms"] for e in rows("LOG") if e.get("event") == "execution" and e.get("decision") == "deny" and e.get("reason") in ("command-not-allowed", "arguments-not-allowed", "host-not-allowed")])
summary("decision service, per exec call", [e["duration_ms"] for e in rows("PDP") if e.get("event") == "decision" and e.get("connector.id") == "attacks-ssh-hosts" and e.get("mcp.method.name") == "tools/call"])
PY

say "Result"
if [ "$failures" -eq 0 ]; then
  echo "ssh battery: PASS"
else
  echo "ssh battery: FAIL ($failures failing group(s) or check(s))"
  exit 1
fi
