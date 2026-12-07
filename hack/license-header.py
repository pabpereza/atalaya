#!/usr/bin/env python3
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
"""Checks or writes the licence header of the source files.

The university's rules for a Trabajo Fin de Estudios ask that the source files, and not only
the project's page, say what the work is and who its author is. Every source file starts
with the licence, that statement and the author:

  Go, TypeScript, JavaScript, CSS   the block of hack/boilerplate.go.txt
  shell, Python                     the same three facts in three comment lines, after "#!"

    hack/license-header.py check [FILE...]     exit 1 and list the files without the header
    hack/license-header.py apply [FILE...]     write it (replacing an older header of ours)

Without files: every source file of the repository. Generated code (*.pb.go, zz_generated*),
dependencies and build output are left alone: generators write their own header.
"""
import os
import re
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
BLOCK = open(os.path.join(ROOT, "hack", "boilerplate.go.txt"), encoding="utf-8").read().strip() + "\n"
HASH = (
    "# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0\n"
    "# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería\n"
    "# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.\n"
)
BLOCK_SUFFIXES = (".go", ".ts", ".tsx", ".js", ".mjs", ".css")
HASH_SUFFIXES = (".sh", ".py")
# "kodata" is where `make console` copies the built web console for the BFF's image: build output.
SKIP_DIRS = {".git", "node_modules", "dist", "bin", "build", "coverage", "raw", "results", ".vite", "storybook-static", "kodata"}
GENERATED = re.compile(r"(\.pb\.go|zz_generated[^/]*\.go|\.d\.ts|\.min\.js)$")
# A block comment at the very top that is a licence header of this project, in any wording.
OLD_BLOCK = re.compile(r"\A/\*\n(?:(?!\*/).)*?Licensed under the Apache License(?:(?!\*/).)*?\*/\n+", re.S)
BUILD = re.compile(r"\A(?://go:build[^\n]*\n|// \+build[^\n]*\n)+\n")
OLD_HASH = re.compile(r"\A(#!.*\n)?# Copyright 2026 [^\n]*\n(?:# [^\n]*\n){0,3}")


def sources():
    for base, dirs, files in os.walk(ROOT):
        dirs[:] = sorted(d for d in dirs if d not in SKIP_DIRS)
        for name in sorted(files):
            path = os.path.join(base, name)
            if name.endswith(BLOCK_SUFFIXES + HASH_SUFFIXES) and not GENERATED.search(name):
                yield path


def with_header(path, text):
    """The text of the file with the current header, or None if it has it already."""
    if path.endswith(BLOCK_SUFFIXES):
        # gofmt keeps build constraints first: the header follows them.
        constraint = BUILD.match(text)
        lead = constraint.group(0) if constraint else ""
        body = text[len(lead):]
        body = body[len(BLOCK):] if body.startswith(BLOCK) else OLD_BLOCK.sub("", body, count=1)
        body = body.lstrip("\n")
        if not lead:
            constraint = BUILD.match(body)  # a header that came before the constraint
            lead = constraint.group(0) if constraint else ""
            body = body[len(lead):].lstrip("\n")
        fixed = lead + BLOCK + "\n" + body
        return None if fixed == text else fixed
    shebang = ""
    if text.startswith("#!"):
        shebang, _, text = text.partition("\n")
        shebang += "\n"
    if text.startswith(HASH):
        return None
    text = OLD_HASH.sub("", text, count=1) if text.startswith("# Copyright 2026 ") else text
    return shebang + HASH + text


def main():
    if len(sys.argv) < 2 or sys.argv[1] not in ("check", "apply"):
        sys.exit(__doc__)
    mode, files = sys.argv[1], [os.path.abspath(f) for f in sys.argv[2:]] or list(sources())
    missing = []
    for path in files:
        with open(path, encoding="utf-8") as f:
            text = f.read()
        fixed = with_header(path, text)
        if fixed is None:
            continue
        missing.append(os.path.relpath(path, ROOT))
        if mode == "apply":
            with open(path, "w", encoding="utf-8") as f:
                f.write(fixed)
    if mode == "apply":
        print(f"license-header: {len(missing)} file(s) updated, {len(files) - len(missing)} already had it")
    elif missing:
        print("These files do not start with the licence header (hack/license-header.py apply):")
        print("\n".join("  " + m for m in missing))
        sys.exit(1)
    else:
        print(f"license-header: {len(files)} file(s) checked")


if __name__ == "__main__":
    main()
