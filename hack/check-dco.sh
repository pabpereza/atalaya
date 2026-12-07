#!/usr/bin/env bash
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
#
# Developer Certificate of Origin: every commit carries a "Signed-off-by:" line of its
# author (git commit -s). Checks the commits of a range and lists those that do not.
#
#   hack/check-dco.sh origin/main..HEAD
#   hack/check-dco.sh <base sha>..<head sha>        # what CI runs
#
# Merge commits are not checked (they are made by the forge).
set -euo pipefail
range=${1:?usage: hack/check-dco.sh <range>, e.g. origin/main..HEAD}

bad=0
checked=0
while read -r sha; do
  [ -n "$sha" ] || continue
  checked=$((checked + 1))
  author=$(git show -s --format='%an <%ae>' "$sha")
  # The trailer must name the author: somebody else's sign-off does not certify this commit.
  if ! git show -s --format='%(trailers:key=Signed-off-by,valueonly)' "$sha" | grep -Fxq "$author"; then
    printf 'missing "Signed-off-by: %s":  %s\n' "$author" "$(git show -s --format='%h %s' "$sha")"
    bad=$((bad + 1))
  fi
done < <(git rev-list --no-merges "$range")

if [ "$bad" -gt 0 ]; then
  echo
  echo "$bad of $checked commit(s) are not signed off. Sign them with: git commit -s --amend   (or git rebase --signoff <base>)"
  exit 1
fi
echo "DCO: $checked commit(s) signed off"
