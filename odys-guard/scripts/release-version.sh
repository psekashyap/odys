#!/usr/bin/env bash
# The release version (docs/DESIGN.md section 14, "Release"), used by .github/workflows/release.yml.
#
#   scripts/release-version.sh          prints the workspace version from Cargo.toml, e.g. 0.1.0
#   scripts/release-version.sh v0.1.0   the same, and fails unless the tag is "v" + that version
#
# It also fails unless the chart's appVersion (the image tag the chart pulls by default) is that version.
# The tag is an argument, never part of the script text. Exit status 0 on success, 1 on a mismatch, 2 on a
# usage error.
set -euo pipefail
cd "$(dirname "$0")/.."

[ "$#" -le 1 ] || { echo "usage: $0 [tag]" >&2; exit 2; }

version="$(awk '
  /^\[/ { in_pkg = ($0 == "[workspace.package]"); next }
  in_pkg && $1 == "version" && $2 == "=" { v = $3; gsub(/"/, "", v); print v; exit }
' Cargo.toml)"
if ! [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
  echo "error: no valid [workspace.package] version in Cargo.toml (found '${version}')" >&2
  exit 1
fi

app_version="$(awk '$1 == "appVersion:" { v = $2; gsub(/"/, "", v); print v; exit }' \
  deploy/helm/odys-guard/Chart.yaml)"
if [ "$app_version" != "$version" ]; then
  echo "error: the chart's appVersion '${app_version}' is not the workspace version '${version}'" >&2
  exit 1
fi

if [ "$#" -eq 1 ] && [ "$1" != "v${version}" ]; then
  echo "error: the tag '$1' is not v${version}, the workspace version in Cargo.toml" >&2
  exit 1
fi

printf '%s\n' "$version"
