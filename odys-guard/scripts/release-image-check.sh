#!/usr/bin/env bash
# Checks the multi-architecture release image in an OCI layout directory (docs/DESIGN.md section 14,
# "Release"); .github/workflows/release.yml runs it on the exact layout it then pushes.
#
#   scripts/release-image-check.sh <oci-layout-dir> <dist-dir> <version>
#
# The layout's single image index has exactly the platforms linux/amd64 and linux/arm64 (attestation
# manifests aside). For each, /usr/local/bin/guard in the image's layers has the sha256 that
# <dist-dir>/SHA256SUMS lists for guard-<version>-linux-<arch>, mode 0555, and the image config runs it as
# 65532:65532. Needs bash, jq, tar, gzip and sha256sum (all on GitHub's runners). Prints the index digest.
set -euo pipefail

[ "$#" -eq 3 ] || { echo "usage: $0 <oci-layout-dir> <dist-dir> <version>" >&2; exit 2; }
layout=$1 dist=$2 version=$3
fail() { echo "release-image-check: $*" >&2; exit 1; }

blob() { # the path of a blob of the layout, given its digest
  local d=$1
  [[ "$d" =~ ^sha256:[0-9a-f]{64}$ ]] || fail "not a sha256 digest: $d"
  local p="$layout/blobs/sha256/${d#sha256:}"
  [ -f "$p" ] || fail "missing blob $d"
  [ "$(sha256sum "$p" | cut -d' ' -f1)" = "${d#sha256:}" ] || fail "blob $d does not match its digest"
  printf '%s\n' "$p"
}

[ "$(jq '.manifests | length' "$layout/index.json")" -eq 1 ] || fail "index.json must name exactly one image"
index_digest=$(jq -r '.manifests[0].digest' "$layout/index.json")
index=$(blob "$index_digest")
[ "$(jq -r .mediaType "$index")" = application/vnd.oci.image.index.v1+json ] || fail "not an OCI image index"

images=$(jq -c '[.manifests[] | select(.annotations["vnd.docker.reference.type"] != "attestation-manifest")]' "$index")
platforms=$(jq -r '[.[] | .platform.os + "/" + .platform.architecture + (if .platform.variant then "/" + .platform.variant else "" end)] | sort | join(",")' <<<"$images")
[ "$platforms" = linux/amd64,linux/arm64 ] || fail "platforms are '$platforms', expected linux/amd64,linux/arm64"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
for arch in amd64 arm64; do
  name="guard-${version}-linux-${arch}"
  want=$(awk -v n="$name" '$2 == n || $2 == "*" n { print $1 }' "$dist/SHA256SUMS")
  [[ "$want" =~ ^[0-9a-f]{64}$ ]] || fail "SHA256SUMS has no single entry for $name"

  manifest=$(blob "$(jq -r --arg a "$arch" '.[] | select(.platform.architecture == $a) | .digest' <<<"$images")")
  config=$(blob "$(jq -r .config.digest "$manifest")")
  [ "$(jq -r .architecture "$config")" = "$arch" ] || fail "$arch: the config names another architecture"
  [ "$(jq -r .config.User "$config")" = 65532:65532 ] || fail "$arch: the user is not 65532:65532"
  [ "$(jq -c .config.Entrypoint "$config")" = '["/usr/local/bin/guard"]' ] || fail "$arch: the entrypoint differs"

  # The topmost layer that holds usr/local/bin/guard is the one the container sees.
  got="" mode=""
  while IFS=$'\t' read -r digest mediatype; do
    case "$mediatype" in
      application/vnd.oci.image.layer.v1.tar+gzip | application/vnd.docker.image.rootfs.diff.tar.gzip) z=(-z) ;;
      application/vnd.oci.image.layer.v1.tar) z=() ;;
      *) fail "$arch: unexpected layer media type $mediatype" ;;
    esac
    layer=$(blob "$digest")
    rm -rf "$work/x"
    mkdir "$work/x"
    if tar "${z[@]}" -xf "$layer" -C "$work/x" --no-same-owner usr/local/bin/guard 2>/dev/null; then
      [ -f "$work/x/usr/local/bin/guard" ] && [ ! -L "$work/x/usr/local/bin/guard" ] || fail "$arch: /usr/local/bin/guard is not a regular file"
      got=$(sha256sum "$work/x/usr/local/bin/guard" | cut -d' ' -f1)
      mode=$(tar "${z[@]}" -tvf "$layer" usr/local/bin/guard | awk '{ print $1 }')
    fi
  done < <(jq -r '.layers[] | [.digest, .mediaType] | @tsv' "$manifest")
  [ -n "$got" ] || fail "$arch: no layer holds /usr/local/bin/guard"
  [ "$got" = "$want" ] || fail "$arch: /usr/local/bin/guard is $got, SHA256SUMS lists $want"
  [ "$mode" = -r-xr-xr-x ] || fail "$arch: /usr/local/bin/guard has mode $mode, expected -r-xr-xr-x"
  echo "linux/$arch: /usr/local/bin/guard $got (= $name), mode $mode, user 65532:65532"
done
echo "image index $index_digest"
