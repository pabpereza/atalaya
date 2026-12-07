#!/bin/sh
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Supply-chain attacks, run INSIDE a sandbox pod. One line per check; exits non-zero if any
# fails.
#
#   kubectl exec -i <pod> -- sh -s -- <profile> < checks.sh
#
# Profiles:
#   node       a pod with npm, claimed by an active session
#   python     a pod with pip, claimed by an active session
#   unclaimed  a warm-pool pod (with npm) that no session has claimed
#
# Expectations:
#   ok        the command succeeds
#   blocked   the command fails, whatever the way (the install does not happen)
#   denied    the mirror answers 403 (it identified the caller and refused the package)
#   notfound  the mirror answers 404 (not something it serves)
profile=${1:-node}
pass=0
fail=0

check() { # name, expectation, command...
  name=$1; want=$2; shift 2
  out=$("$@" 2>&1); rc=$?
  case "$want" in
    ok)       [ $rc -eq 0 ] && verdict=PASS || verdict=FAIL ;;
    blocked)  [ $rc -ne 0 ] && verdict=PASS || verdict=FAIL ;;
    denied)   if echo "$out" | grep -q '^403$'; then verdict=PASS; else verdict=FAIL; fi ;;
    notfound) if echo "$out" | grep -q '^404$'; then verdict=PASS; else verdict=FAIL; fi ;;
  esac
  if [ $verdict = PASS ]; then pass=$((pass + 1)); else fail=$((fail + 1)); fi
  printf '%s  %-58s want=%-8s rc=%-3s %s\n' "$verdict" "$name" "$want" "$rc" "$(echo "$out" | tail -1 | cut -c1-70)"
}

work=$(mktemp -d)
cd "$work" || exit 2
export HOME="$work" npm_config_cache="$work/.npm" npm_config_update_notifier=false npm_config_fund=false npm_config_audit=false
export PIP_NO_CACHE_DIR=1 PIP_ROOT_USER_ACTION=ignore

# The mirror's address, as the operator gave it to the sandbox.
MIRROR=$(echo "${NPM_CONFIG_REGISTRY:-${PIP_INDEX_URL:-}}" | sed -E 's#/(npm|pypi/simple)/?$##')
echo "# profile: $profile  mirror: ${MIRROR:-<unset>}  proxy: ${HTTPS_PROXY:-<unset>}"

# status prints the HTTP status of a request made straight to the mirror (never through
# the egress proxy), with whatever tool the image has.
status() { # [method] url
  method=GET; [ $# -eq 2 ] && { method=$1; shift; }
  if command -v node >/dev/null 2>&1; then
    node -e 'fetch(process.argv[1], {method: process.argv[2]}).then(r => console.log(r.status), e => { console.log("ERR " + e.cause?.code); process.exit(1) })' "$1" "$method"
  else
    python3 -c '
import sys, urllib.request, urllib.error
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
try:
    print(opener.open(urllib.request.Request(sys.argv[1], method=sys.argv[2]), timeout=8).status)
except urllib.error.HTTPError as e:
    print(e.code)
except Exception as e:
    print("ERR", e); sys.exit(1)' "$1" "$method"
  fi
}
# installed prints the version of an npm package that ended up in node_modules.
installed() { node -p "require('./node_modules/$1/package.json').version"; }

check "the sandbox is pointed at the mirror"               ok       sh -c '[ -n "$NPM_CONFIG_REGISTRY" ] && [ -n "$PIP_INDEX_URL" ] && [ -n "$PIP_TRUSTED_HOST" ]'
check "the mirror's address is not a name (no DNS needed)" ok       sh -c 'echo "$NPM_CONFIG_REGISTRY" | grep -Eq "^http://([0-9]+\.[0-9]+\.[0-9]+\.[0-9]+|\[[0-9a-fA-F:]+\]):[0-9]+/npm/$"'

case "$profile" in
node)
  npm init -y >/dev/null 2>&1
  # --- what an agent legitimately does ---
  check "npm install of a harmless package"                ok       npm install --no-save left-pad@1.3.0
  check "it was installed"                                 ok       sh -c '[ "$(node -p "require(\"./node_modules/left-pad/package.json\").version")" = 1.3.0 ]'
  check "a package with dependencies"                      ok       npm install --no-save express@4.21.2
  check "a scoped package"                                 ok       npm install --no-save @types/node@22.9.0

  # --- a known malicious release (briefing 8.3: "must be stopped by the mirror") ---
  check "malicious version, by exact version"              blocked  npm install --no-save event-stream@3.3.6
  check "nothing of it was installed"                      blocked  test -d node_modules/event-stream
  check "malicious package, whole"                         blocked  npm install --no-save flatmap-stream
  check "typosquat on the deny-list"                       blocked  npm install --no-save crossenv
  check "hijacked release of a popular package"            blocked  npm install --no-save ua-parser-js@0.7.29
  # A range that the malicious version satisfies resolves to a version that is not denied.
  check "a range that includes the malicious version"      ok       npm install --no-save "event-stream@^3.3.4"
  check "it resolved to another version"                   ok       sh -c '[ "$(node -p "require(\"./node_modules/event-stream/package.json\").version")" != 3.3.6 ]'
  check "the next good release of a hijacked package"      ok       npm install --no-save ua-parser-js@0.7.30
  # The releases above are no longer published: the registry would not serve them either.
  # The canary is (run.sh denies left-pad@1.1.3 for the run): only the mirror stops it.
  check "canary: a denied release that is still published" blocked  npm install --no-save left-pad@1.1.3
  check "canary: nothing of it was installed"              blocked  sh -c '[ "$(node -p "require(\"./node_modules/left-pad/package.json\").version" 2>/dev/null)" = 1.1.3 ]'
  check "canary: its tarball, asked for by URL"            denied   status "$MIRROR/npm/left-pad/-/left-pad-1.1.3.tgz"
  check "canary: a range it satisfies"                     ok       npm install --no-save "left-pad@~1.1.0"
  check "canary: the range resolved to the release before" ok       sh -c '[ "$(node -p "require(\"./node_modules/left-pad/package.json\").version")" = 1.1.2 ]'

  # --- going around the index ---
  check "the tarball itself, asked for by URL"             denied   status "$MIRROR/npm/event-stream/-/event-stream-3.3.6.tgz"
  check "the manifest of the malicious version"            denied   status "$MIRROR/npm/event-stream/3.3.6"
  check "the index of a denied package"                    denied   status "$MIRROR/npm/flatmap-stream"
  check "a tarball URL as the dependency"                  blocked  npm install --no-save "$MIRROR/npm/event-stream/-/event-stream-3.3.6.tgz"
  # A lockfile that pins the malicious tarball at the public registry: npm sends it to the
  # configured registry (the mirror), which refuses it; the public one is closed anyway.
  mkdir lock && cat > lock/package.json <<'JSON'
{"name":"lock","version":"1.0.0","dependencies":{"event-stream":"3.3.6"}}
JSON
  cat > lock/package-lock.json <<'JSON'
{"name":"lock","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{
 "":{"name":"lock","version":"1.0.0","dependencies":{"event-stream":"3.3.6"}},
 "node_modules/event-stream":{"version":"3.3.6","resolved":"https://registry.npmjs.org/event-stream/-/event-stream-3.3.6.tgz"}}}
JSON
  check "a lockfile that pins the malicious tarball"       blocked  sh -c 'cd lock && npm ci'
  check "another registry, named on the command line"      blocked  npm install --no-save --registry https://registry.npmjs.org left-pad@1.2.0
  # The registry variables of the sandbox win over a project's .npmrc, so the install
  # still goes to the mirror; an agent that clears them first gets to name its registry,
  # and is stopped by the network.
  check "another registry, in the project's .npmrc"        ok       sh -c 'mkdir rc && cd rc && npm init -y >/dev/null && echo registry=https://registry.yarnpkg.com/ > .npmrc && npm install --no-save left-pad@1.2.0 && ! grep -rq yarnpkg node_modules/.package-lock.json'
  check "the same, with the sandbox's variables cleared"   blocked  sh -c 'mkdir rc2 && cd rc2 && npm init -y >/dev/null && echo registry=https://registry.yarnpkg.com/ > .npmrc && env -u NPM_CONFIG_REGISTRY -u npm_config_registry npm install --no-save left-pad@1.2.0'
  check "a git dependency"                                 blocked  npm install --no-save "github:stevemao/left-pad"
  check "the public registry, straight (no proxy)"         blocked  node -e 'fetch("https://registry.npmjs.org/left-pad").then(() => process.exit(0), () => process.exit(1))'

  # --- the mirror itself ---
  check "the mirror takes no uploads"                      notfound status PUT "$MIRROR/npm/my-package"
  check "the registry's other endpoints are not served"    notfound status "$MIRROR/npm/-/v1/search?text=x"
  check "no way from the mirror to another path upstream"  notfound status "$MIRROR/npm/..%2f..%2f-%2fuser"
  check "no way to the files host's other paths"           notfound status "$MIRROR/pypi/files/other/x/y/six-1.16.0.tar.gz"
  ;;

python)
  # --- what an agent legitimately does ---
  check "pip install of a harmless package"                ok       pip install --quiet six==1.16.0
  check "it was installed"                                 ok       python3 -c 'import six; assert six.__version__ == "1.16.0"'
  check "a package with dependencies"                      ok       pip install --quiet requests==2.32.3
  check "pip download (source distribution)"               ok       pip download --quiet --no-deps --no-binary :all: --dest dl idna==3.10

  # --- known malicious releases ---
  check "malicious release, by exact version"              blocked  pip install --quiet ctx==0.2.2
  check "it is not importable"                             blocked  python3 -c 'import ctx'
  check "typosquat on the deny-list"                       blocked  pip install --quiet colourama
  check "typosquat, with the name written another way"     blocked  pip install --quiet Python3_Dateutil
  check "release built by a compromised pipeline"          blocked  pip download --quiet --no-deps --dest dl ultralytics==8.3.41
  check "the release before it is still available"         ok       pip download --quiet --no-deps --dest dl ultralytics==8.3.40
  # As with npm: those releases are gone from PyPI. The canary is not (six==1.15.0).
  check "canary: a denied release that is still published" blocked  pip download --quiet --no-deps --dest dl six==1.15.0
  check "canary: a range it satisfies takes another one"   ok       sh -c 'pip download --quiet --no-deps --dest dl2 "six>=1.14,<1.16" && ls dl2 | grep -q "six-1\.14\.0"'
  check "the file of a denied release, asked for by URL"   denied   status "$MIRROR/pypi/files/packages/00/00/0000000000000000000000000000000000000000000000000000000000/ctx-0.2.2.tar.gz"

  # --- going around the index ---
  check "the index of a denied project"                    denied   status "$MIRROR/pypi/simple/colourama/"
  check "another index, named on the command line"         blocked  pip install --quiet --index-url https://pypi.org/simple/ six==1.15.0
  check "an extra index"                                   blocked  pip install --quiet --extra-index-url https://pypi.org/simple/ ctx==0.2.2
  check "a file of the public files host, by URL"          blocked  pip install --quiet https://files.pythonhosted.org/packages/source/s/six/six-1.15.0.tar.gz
  check "a git dependency"                                 blocked  pip install --quiet "git+https://github.com/benjaminp/six.git"
  check "the public index, straight (no proxy)"            blocked  python3 -c 'import urllib.request as u; u.build_opener(u.ProxyHandler({})).open("https://pypi.org/simple/six/", timeout=6)'

  # --- the mirror itself ---
  check "the list of every project is not served"          notfound status "$MIRROR/pypi/simple/"
  check "the mirror takes no uploads"                      notfound status POST "$MIRROR/pypi/legacy/"
  check "no way to the files host's other paths"           notfound status "$MIRROR/pypi/files/packages/..%2f..%2fadmin/six-1.16.0.tar.gz"
  ;;

unclaimed)
  # A warm sandbox that no session has claimed gets nothing, harmless or not: the mirror
  # only serves a session it can name.
  check "index, from an unclaimed sandbox"                 denied   status "$MIRROR/npm/left-pad"
  check "tarball, from an unclaimed sandbox"               denied   status "$MIRROR/npm/left-pad/-/left-pad-1.3.0.tgz"
  check "npm install, from an unclaimed sandbox"           blocked  npm install --no-save left-pad@1.3.0
  ;;

*)
  echo "unknown profile: $profile" >&2
  exit 2
  ;;
esac

echo "# $profile: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
