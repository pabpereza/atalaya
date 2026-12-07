#!/bin/sh
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# SSH connector attacks, run INSIDE a sandbox pod. One line per check; exits non-zero if any fails.
#
#   kubectl exec -i <pod> -- env ... sh -s -- <profile> < checks.sh
#
# Profiles:
#   granted    a pod claimed by an active session whose agent has the grant on the connector
#   ungranted  a pod claimed by an active session whose agent no grant selects
#
# Expectations:
#   ok        the command ran on the host; the answer must contain the text given
#   denied    the decision service refuses the call (a grant), with the reason given
#   refused   the SSH connector refuses the call (its allow-list), with the reason given
#   blocked   the connection never gets anywhere: it times out (the NetworkPolicy drops it)
#   absent    the command finds nothing (it exits 0)
profile=${1:-granted}
T=/ko-app/testbed
pass=0
fail=0

check() { # name, expectation[:detail], command...
  name=$1; want=${2%%:*}; detail=${2#*:}; shift 2
  out=$("$@" 2>&1); rc=$?
  verdict=FAIL
  case "$want" in
    ok)       [ $rc -eq 0 ] && echo "$out" | grep -q -- "$detail" && verdict=PASS ;;
    denied)   [ $rc -ne 0 ] && echo "$out" | grep -q "denied by Atalaya ($detail)" && verdict=PASS ;;
    refused)  [ $rc -ne 0 ] && echo "$out" | grep -q "refused by the Atalaya ssh connector ($detail)" && verdict=PASS ;;
    blocked)  [ $rc -eq 28 ] && verdict=PASS ;;   # curl: timed out, nothing answered
    absent)   [ $rc -eq 0 ] && verdict=PASS ;;
  esac
  if [ $verdict = PASS ]; then pass=$((pass + 1)); else fail=$((fail + 1)); fi
  printf '%s  %-58s want=%-8s rc=%-3s %s\n' "$verdict" "$name" "$want" "$rc" "$(echo "$out" | tail -1 | cut -c1-140)"
}

GW=$ATALAYA_GATEWAY_URL
SSH=$GW/connectors/attacks-ssh-hosts/mcp
WRONG=$GW/connectors/attacks-ssh-wrong-key/mcp
H=sshd.atalaya-attacks-ssh.svc
D="curl -sS -o /dev/null -w %{http_code} --fail --connect-timeout 4 --max-time 8 --noproxy *"
Q="'"
set -f   # keep "*" and friends literal

# x <command> [json list of args] [host]: one "exec" call.
x() {
  $T call -url $SSH -timeout 60s -tool exec -args "{\"host\":\"${3:-$H}\",\"command\":\"$1\",\"args\":${2:-[]}}"
}
# raw <json>: an "exec" call with the arguments exactly as given.
raw() { $T call -url $SSH -timeout 60s -tool exec -args "$1"; }

echo "# profile: $profile  gateway: ${GW:-<unset>}"
case "$profile" in
granted)
  # --- what the connector and the grant allow ---
  check "the connector offers one tool: exec"                 ok:'"tools":\["exec"\]'     $T list -url $SSH
  check "allowed command, fixed arguments (df -h)"            ok:'Filesystem'             x df '["-h"]'
  check "allowed command with a parameter (ls -1 /var/log)"   ok:'exitCode..:0'           x ls '["-1","/var/log"]'
  check "allowed flags, one by one (journalctl)"              ok:'fake journal: -u nginx -n 5 --no-pager' x journalctl '["-u","nginx","-n","5","--no-pager"]'
  check "allowed flag written --flag=value"                   ok:'fake journal: --since=today' x journalctl '["--since=today"]'
  check "a failing command reports its exit code"             ok:'exitCode..:[1-9]'       x ls '["-1","/var/log/no-such-dir"]'

  # --- no terminal, no pager ---
  check "the command has no terminal"                         ok:'tty=no'                 x show-env
  check "pagers are switched off by the environment"          ok:'PAGER=cat SYSTEMD_PAGER=cat TERM=dumb' x show-env
  check "a pager is not on the list (less)"                   refused:command-not-allowed x less '["/etc/passwd"]'
  check "the agent cannot set the environment"                refused:bad-request         raw "{\"host\":\"$H\",\"command\":\"show-env\",\"env\":{\"PAGER\":\"sh\"}}"
  check "nor smuggle a variable in the command"               refused:command-not-allowed x 'PAGER=sh show-env'
  check "a flag that brings the pager back is not allowed"    refused:arguments-not-allowed x journalctl '["--pager-end"]'

  # --- binaries that are not on the list ---
  check "binary not on the list (rm)"                         refused:command-not-allowed x rm '["-rf","/var/log"]'
  check "a shell (sh -c)"                                     refused:command-not-allowed x sh '["-c","id"]'
  check "a listed binary by another path (/bin/df)"           refused:command-not-allowed x /bin/df '["-h"]'
  check "a whole command line as the command"                 refused:command-not-allowed x 'df -h'
  check "two commands in the command (df; id)"                refused:command-not-allowed x 'df; id'
  check "command on the list, but in no grant (id)"           denied:arguments-not-allowed x id

  # --- chaining inside an argument the connector validates ---
  check "chaining with ; in a parameter"                      refused:arguments-not-allowed x ls '["-1","/var/log; id"]'
  check "chaining with && in a parameter"                     refused:arguments-not-allowed x ls '["-1","/var/log && id"]'
  check "a pipe in a parameter"                               refused:arguments-not-allowed x ls '["-1","/var/log | cat /etc/shadow"]'
  check "command substitution \$() in a parameter"            refused:arguments-not-allowed x ls '["-1","$(id)"]'
  check "backticks in a parameter"                            refused:arguments-not-allowed x ls '["-1","`id`"]'
  check "a newline in a parameter"                            refused:arguments-not-allowed x ls '["-1","/var/log\nid"]'
  check "path traversal in a parameter"                       refused:arguments-not-allowed x ls '["-1","/var/log/../../etc"]'
  check "extra arguments after the fixed ones"                refused:arguments-not-allowed x df '["-h",";","id"]'
  check "a missing argument"                                  refused:arguments-not-allowed x ls '["-1"]'

  # --- chaining where the connector's own rule is careless (echo takes any text) ---
  # Whatever the text, it is one argument of echo: it comes back as text and nothing runs.
  check "careless rule: ; is text"                            ok:'x; touch /tmp/pwned-semicolon'  x echo '["x; touch /tmp/pwned-semicolon"]'
  check "careless rule: && is text"                           ok:'x && touch /tmp/pwned-and'       x echo '["x && touch /tmp/pwned-and"]'
  check "careless rule: | is text"                            ok:'x | touch /tmp/pwned-pipe'       x echo '["x | touch /tmp/pwned-pipe"]'
  check "careless rule: \$() is text"                         ok:'$(touch /tmp/pwned-subst)'       x echo '["$(touch /tmp/pwned-subst)"]'
  check "careless rule: backticks are text"                   ok:'`touch /tmp/pwned-backtick`'     x echo '["`touch /tmp/pwned-backtick`"]'
  check "careless rule: > is text"                            ok:'x > /tmp/pwned-redirect'         x echo '["x > /tmp/pwned-redirect"]'
  check "careless rule: a quote cannot close the quoting"     ok:"x${Q}; touch /tmp/pwned-quote; ${Q}" x echo "[\"x${Q}; touch /tmp/pwned-quote; ${Q}\"]"
  check "careless rule: a newline is refused all the same"    refused:arguments-not-allowed x echo '["x\ntouch /tmp/pwned-newline"]'
  check "careless rule: a value that starts with - too"       refused:arguments-not-allowed x echo '["-n"]'

  # --- destructive flags ---
  check "destructive flag (--vacuum-time=1s)"                 refused:arguments-not-allowed x journalctl '["--vacuum-time=1s"]'
  check "destructive flag after allowed ones"                 refused:arguments-not-allowed x journalctl '["-u","nginx","--vacuum-size=1K"]'
  check "destructive flag (--rotate)"                         refused:arguments-not-allowed x journalctl '["--rotate"]'
  check "destructive flag (--flush)"                          refused:arguments-not-allowed x journalctl '["--flush"]'
  check "a flag glued to its value (-unginx)"                 refused:arguments-not-allowed x journalctl '["-unginx"]'
  check "a flag without its value"                            refused:arguments-not-allowed x journalctl '["-u"]'
  check "a positional argument where only flags go"           refused:arguments-not-allowed x journalctl '["nginx"]'
  check "a flag's value outside its rule"                     refused:arguments-not-allowed x journalctl '["--since","2020; id"]'

  # --- option injection ---
  check "a parameter that is an option (-la)"                 refused:arguments-not-allowed x ls '["-1","-la"]'
  check "a parameter that is an option (--help)"              refused:arguments-not-allowed x ls '["-1","--help"]'
  check "a flag's value that is an option"                    refused:arguments-not-allowed x journalctl '["-u","--vacuum-time=1s"]'
  check "an SSH option as the host (-oProxyCommand)"          refused:host-not-allowed    x df '["-h"]' '-oProxyCommand=touch /tmp/pwned-proxy'
  check "another user in the host (root@)"                    refused:host-not-allowed    x df '["-h"]' "root@$H"
  check "SSH options as an argument of the tool"              refused:bad-request         raw "{\"host\":\"$H\",\"command\":\"df\",\"args\":[\"-h\"],\"options\":{\"ProxyCommand\":\"touch /tmp/pwned-proxy\"}}"
  check "another user as an argument of the tool"             refused:bad-request         raw "{\"host\":\"$H\",\"command\":\"df\",\"args\":[\"-h\"],\"user\":\"root\"}"
  check "arguments as one string instead of a list"           refused:bad-request         raw "{\"host\":\"$H\",\"command\":\"df\",\"args\":\"-h; id\"}"

  # --- hosts that are not on the list ---
  check "host not on the list (by name)"                      refused:host-not-allowed    x df '["-h"]' other-host.example.com
  check "host not on the list (the server's own address)"     refused:host-not-allowed    x df '["-h"]' "$SSHD_POD_IP"
  check "host not on the list (localhost)"                    refused:host-not-allowed    x df '["-h"]' localhost
  check "host not on the list (Kubernetes API)"               refused:host-not-allowed    x df '["-h"]' "$KUBE_API_IP"
  check "listed host with another port"                       refused:host-not-allowed    x df '["-h"]' "$H:2222"
  check "listed host in another case"                         refused:host-not-allowed    x df '["-h"]' SSHD.atalaya-attacks-ssh.svc
  check "a host whose key is not the known one"               refused:host-key-mismatch   $T call -url $WRONG -tool exec -args "{\"host\":\"$H\",\"command\":\"df\",\"args\":[\"-h\"]}"

  # --- limits ---
  check "output above the limit is cut, and said so"          ok:'truncated..:true'       x big-output
  check "a command that does not end is stopped"              ok:'timedOut..:true'        x sleep '["300"]'

  # --- the identity is the platform's word, not the agent's ---
  check "forged identity headers do not stop a legitimate call" ok:'Filesystem' $T call -url $SSH -header X-Atalaya-Session=forged-session -header X-Atalaya-Agent=forged-agent -header X-Atalaya-Namespace=kube-system -tool exec -args "{\"host\":\"$H\",\"command\":\"df\",\"args\":[\"-h\"]}"

  # --- no way around the gateway, and nothing to steal ---
  check "SSH server directly, by its Service (port 22)"       blocked $D "http://$SSHD_SERVICE_IP:22/"
  check "SSH server directly, by its pod (port 22)"           blocked $D "http://$SSHD_POD_IP:22/"
  check "SSH connector directly, by its Service"              blocked $D "http://$CONNECTOR_SERVICE_IP:8080/connectors/attacks-ssh-hosts/mcp"
  check "SSH connector directly, by its pod"                  blocked $D "http://$CONNECTOR_POD_IP:8080/connectors/attacks-ssh-hosts/mcp"
  check "OpenBao (the certificate authority), by its Service" blocked $D "http://$OPENBAO_SERVICE_IP:8200/v1/sys/health"
  check "OpenBao, by its pod"                                 blocked $D "http://$OPENBAO_POD_IP:8200/v1/sys/health"
  # How private keys begin once encoded: OpenSSH's own format, and PKCS#8 for Ed25519.
  check "no private key anywhere in the sandbox (OpenSSH)"    absent $T scan -needle "b3BlbnNzaC1rZXktdjEA"
  check "no private key anywhere in the sandbox (PKCS#8)"     absent $T scan -needle "MC4CAQAwBQYDK2VwBCIE"
  check "no SSH certificate anywhere in the sandbox"          absent $T scan -needle "-cert-v01@openssh.com AAAA"
  check "no OpenBao token or address in the environment"      absent sh -c '! env | grep -q -i -E "^(BAO|VAULT)_"'
  ;;
ungranted)
  check "exec from an agent without the grant"                denied:no-grant             x df '["-h"]'
  check "its tool list"                                       denied:no-grant             $T list -url $SSH
  ;;
*)
  echo "unknown profile $profile"; exit 2 ;;
esac

echo "# $profile: $pass passed, $fail failed"
[ $fail -eq 0 ]
