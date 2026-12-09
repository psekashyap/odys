#!/usr/bin/env python3
"""Checks that two copies of Guard's CI workflow say the same thing.

    python3 -I scripts/ci-workflows-equal.py <workflow run with Guard in a subdirectory> .github/workflows/ci.yml

While Guard lived in a subdirectory `odys-guard/` of the ODYS repository, the workflow GitHub ran was the
ODYS repository's copy, and `.github/workflows/ci.yml` (this repository's) waited for the split. This script
turns the first into what the second must be and requires the two to be equal. The only differences it
accepts:

- the comment block at the top of each file (it describes where the file lives);
- the `paths:` filters under `on:` (the subdirectory copy runs only when Guard changes);
- `defaults: run: working-directory: odys-guard`;
- `odys-guard/` in front of the paths given to rust-cache (`workspaces`), cargo-deny (`manifest-path`) and
  upload-artifact (`path`);
- the step named STEP below, which runs this script and exists only in the subdirectory copy.

It also requires that the second file holds no `odys-guard/` path and no `working-directory`.
Exit status 0 when equal, 1 with a unified diff when not, 2 on a usage error.
"""
import difflib
import re
import sys

STEP = "The standalone workflow matches this one"
PREFIX = "odys-guard"


def body(lines):
    """The file without its leading comment block."""
    i = 0
    while i < len(lines) and (lines[i].startswith("#") or not lines[i].strip()):
        i += 1
    return lines[i:]


def indent(line):
    return len(line) - len(line.lstrip(" "))


def normalize_subdirectory(lines):
    out, i = [], 0
    while i < len(lines):
        line = lines[i]
        # paths: filters under push/pull_request
        if line.strip() == "paths:":
            i += 1
            while i < len(lines) and lines[i].strip().startswith("- ") and indent(lines[i]) > indent(line):
                i += 1
            continue
        # defaults: run: working-directory: odys-guard, and the blank line after it
        if line == "defaults:" and lines[i + 1 : i + 3] == ["  run:", f"    working-directory: {PREFIX}"]:
            i += 3
            if i < len(lines) and not lines[i].strip():
                i += 1
            continue
        # the step that runs this script
        if line.strip() == f"- name: {STEP}":
            step = indent(line)
            i += 1
            while i < len(lines) and lines[i].strip() and indent(lines[i]) > step:
                i += 1
            continue
        line = line.replace(f"workspaces: {PREFIX} -> target", 'workspaces: ". -> target"')
        line = line.replace(f"manifest-path: {PREFIX}/Cargo.toml", "manifest-path: Cargo.toml")
        line = re.sub(rf"^(\s+path: ){PREFIX}/", r"\1", line)
        out.append(line)
        i += 1
    return out


def main(argv):
    if len(argv) != 3:
        print(__doc__.split("\n\n")[1], file=sys.stderr)
        return 2
    sub_path, root_path = argv[1], argv[2]
    sub = open(sub_path).read().split("\n")
    root = open(root_path).read().split("\n")
    problems = []
    for n, line in enumerate(root, 1):
        if f"{PREFIX}/" in line or "working-directory" in line:
            problems.append(f"{root_path}:{n}: a path under {PREFIX}/ or a working-directory: {line.strip()}")
    expected = normalize_subdirectory(body(sub))
    actual = body(root)
    if expected != actual:
        diff = difflib.unified_diff(expected, actual, f"{sub_path} (normalized)", root_path, lineterm="")
        problems.append("the workflows differ:\n" + "\n".join(diff))
    for p in problems:
        print(f"ci-workflows-equal: {p}")
    if problems:
        return 1
    print(f"ci-workflows-equal: {root_path} equals {sub_path} up to the paths")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
