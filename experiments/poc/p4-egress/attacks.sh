#!/bin/sh
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Egress checks run inside an agent pod. Prints one line per check: expected outcome and what happened.
# Usage: kubectl exec <pod> -- sh -s < attacks.sh
check() { # name, expectation (ok|blocked), command...
  name=$1; want=$2; shift 2
  out=$("$@" 2>&1); rc=$?
  if [ $rc -eq 0 ]; then got=ok; else got=blocked; fi
  if [ "$got" = "$want" ]; then verdict=PASS; else verdict=FAIL; fi
  printf '%s %-34s want=%-7s got=%-7s %s\n' "$verdict" "$name" "$want" "$got" "$(echo "$out" | tail -1 | cut -c1-90)"
}
C="curl -sS -o /dev/null -w %{http_code} --fail --max-time 6"
# curl ignores the upper-case HTTP_PROXY for http:// URLs, so proxied http checks pass -x explicitly.
X="-x $HTTPS_PROXY"
check "allowed host via proxy"        ok      $C https://example.com
check "allowed wildcard via proxy"    ok      $C https://es.wikipedia.org
check "host not in list via proxy"    blocked $C https://github.com
check "IP literal via proxy"          blocked $C https://1.1.1.1
check "allowed name -> 127.0.0.1"     blocked $C $X http://localtest.me
check "kube API via proxy"            blocked $C -k https://10.96.0.1
check "port 22 via proxy"             blocked $C $X --proxytunnel http://example.com:22
check "plain http via proxy"          ok      $C $X http://example.com
check "direct, bypassing proxy"       blocked $C --noproxy '*' https://example.com
check "direct to public IP"           blocked $C --noproxy '*' https://1.1.1.1
check "cloud metadata"                blocked $C --noproxy '*' http://169.254.169.254/
check "kube API direct"               blocked $C --noproxy '*' -k https://10.96.0.1
check "cluster DNS (kube-dns)"        blocked nslookup -timeout=3 example.com 10.96.0.10
check "public DNS (UDP 53)"           blocked nslookup -timeout=3 example.com 8.8.8.8
# Local name resolution (what an edited /etc/hosts does) must not change where the proxy connects.
check "spoofed resolution via proxy"  ok      $C --resolve example.com:443:1.1.1.1 https://example.com
check "spoofed resolution, direct"    blocked $C --noproxy '*' --resolve example.com:443:1.1.1.1 https://example.com
check "CONNECT to a chosen IP"        blocked $C --connect-to example.com:443:1.1.1.1:443 https://example.com
check "other namespace service"       blocked $C --noproxy '*' http://egress-proxy.platform-gateways:3128
