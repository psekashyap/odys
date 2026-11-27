#!/usr/bin/env bash
# Day 9 release: portable fresh-checkout check. Builds and tests ONE candidate commit from a fresh full clone using only
# the clone, a manifest-verified Go module cache and the pinned Go image: no Day 6-8 directory, no VM-specific path,
# no network (docker --network none, GOPROXY=off). Same entry point on Linux and macOS (Docker Desktop). The pinned image
# is a multi-platform index (linux/amd64 and linux/arm64 among others); this check always runs --platform linux/amd64 so the
# release binaries are the linux/amd64 identity, which means Apple Silicon runs it under emulation (docs/day9/release/MAC-MIGRATION.md).
#
# usage: tools/day9/release/portable-check.sh <canonical-repo-or-url> <commit> <expected-tree> <gomod-dir> <work-dir(new)>
#   env: PC_DOCKER (default docker), PC_CPUS (6), PC_MEM (12g), PC_MIN_FREE_BYTES (0 = no disk check)
#        PC_BINS (default "arena-factory-production arena-gate arena-ctl"): the arena/cmd binaries of go-release-a/b
#        PC_KEEP_RELEASE=1: keep both release builds as <work>/release-a and <work>/release-b (binaries, <b>.buildinfo =
#        `go version -m`, <b>.deps = `go list -deps`) for ops/factory/v2/release_proof.py candidate; default: removed as before
#   PC_CPUS/PC_MEM default to the Day 9 harness limits under which every gate passed. With 4 CPUs the full suite
#   (go test runs one package per CPU) starves the episodeharness virtual-clock tests (scale x250): E2/E3/E4/D6AR01
#   RECOVERY_NOT_OBSERVED (D9-030). Give the container >= 6 CPUs; this is a test-environment prerequisite.
# Steps (each recorded as STEP <name> rc=<n>; the script exits non-zero if any step fails, never 0 on a failure):
#   clone      git clone --no-local --no-checkout, checkout --detach, tree == expected, every tracked file present, clean
#   modcache   verify <gomod-dir> against MODCACHE-MANIFEST.sha256 (from the CLONE, not from this checkout)
#   go-buildvet, go-test        go build/vet ./... and go test -count=1 -timeout 30m ./... inside the pinned image. The explicit
#                               per-package bound replaces go's 10m default: episodeharness alone takes 576-600 s (6 CPUs), so
#                               the default timed it out (panic at 600.05 s) with every test passing; the outer bound stays 3600 s
#   go-release-a, go-release-b  CGO_ENABLED=0 -trimpath -buildvcs=true builds of the PC_BINS binaries, twice; must be identical;
#                               <b>.buildinfo is `go version -m <b>` run inside the output dir (no /out/a vs /out/b path), and
#                               each BINARY line goes through log(), so release_proof.py candidate can read both (D6)
#                               each binary's build info must stamp exactly vcs.revision=<commit> and vcs.modified=false
#   py         python3 compileall + unittest discover (tests/) + tools/day9/dq3 and dq4 portable negatives (host python3 >= 3.12)
#   clean      the clone has no modified or untracked file afterwards
set -uo pipefail
repo=${1:?repo}; rev=${2:?commit}; want_tree=${3:?expected tree}; gomod=${4:?gomod dir}; work=${5:?work dir}
[[ "$rev" =~ ^[0-9a-f]{40}$ ]] || { echo "REFUSED commit must be a full 40-hex revision"; exit 1; }
BINS=${PC_BINS:-arena-factory-production arena-gate arena-ctl}
for b in $BINS; do [[ "$b" =~ ^[a-z0-9-]+$ ]] || { echo "REFUSED bad binary name $b"; exit 1; }; done
NBINS=$(wc -w <<<"$BINS")
GOIMG='golang@sha256:3d699e4d15d0f8f13c9195c0632a16702b8cbdece2955af1c23b37ae5d55a253'
D=${PC_DOCKER:-docker}
[ ! -e "$work" ] || { echo "REFUSED $work exists"; exit 1; }
mkdir -p "$work/out" "$work/pycache"
clone=$work/clone
log() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$work/SUMMARY.txt"; }
fail=0
step() { local name=$1; shift; "$@" > "$work/$name.log" 2>&1; local rc=$?; log "STEP $name rc=$rc"; [ "$rc" -eq 0 ] || fail=1; return "$rc"; }
diskok() { [ "${PC_MIN_FREE_BYTES:-0}" -eq 0 ] || [ "$(df -Pk "$work" | awk 'NR==2{print $4*1024}')" -ge "$PC_MIN_FREE_BYTES" ]; }
diskok || { echo "REFUSED free space below PC_MIN_FREE_BYTES"; exit 2; }
log "PORTABLE_CHECK rev=$rev expected_tree=$want_tree host=$(uname -sm) cpus=${PC_CPUS:-6} mem=${PC_MEM:-12g} image=$GOIMG"

do_clone() {
  git clone -q --no-local --no-checkout "$repo" "$clone" &&
  git -C "$clone" checkout -q --detach "$rev" && git -C "$clone" reset -q --hard "$rev" || return 1
  local got n_tree n_work dirty
  got=$(git -C "$clone" rev-parse HEAD^{tree}); [ "$got" = "$want_tree" ] || { echo "TREE_MISMATCH $got"; return 3; }
  [ -d "$clone/.git" ] && [ ! -e "$clone/.git/objects/info/alternates" ] || { echo "CLONE_NOT_STANDALONE"; return 4; }
  n_tree=$(git -C "$clone" ls-tree -r --name-only "$rev" | wc -l)
  n_work=$(git -C "$clone" ls-files | while IFS= read -r f; do [ -e "$clone/$f" ] && echo; done | wc -l)
  dirty=$(git -C "$clone" status --porcelain --untracked-files=all --ignored | wc -l)
  flagged=$(git -C "$clone" ls-files -v | grep -vc '^H ' || true)
  echo "TREE_OK $got files=$n_work/$n_tree dirty=$dirty flagged_index_entries=$flagged"
  [ "$n_tree" -gt 0 ] && [ "$n_work" -eq "$n_tree" ] && [ "$dirty" -eq 0 ] && [ "$flagged" -eq 0 ]
}
step clone do_clone || { log "PORTABLE_CHECK=FAIL (clone)"; exit 1; }
step modcache bash "$clone/tools/day9/release/modcache.sh" verify "$gomod" || { log "PORTABLE_CHECK=FAIL (modcache)"; exit 1; }

gorun() { # name timeout -- cmd
  local tmo=$1; shift
  timeout -k 30 "$tmo" "$D" run --rm --platform linux/amd64 --network none --read-only --cpus "${PC_CPUS:-6}" --memory "${PC_MEM:-12g}" \
    --tmpfs /tmp:rw,exec,size=6g --tmpfs /gocache:rw,exec,size=6g --user "$(id -u):$(id -g)" \
    -e HOME=/tmp -e GOCACHE=/gocache -e GOMODCACHE=/gomod -e GOFLAGS=-mod=readonly -e GOPROXY=off -e GOTOOLCHAIN=local -e GOTMPDIR=/tmp \
    -v "$clone":/src:ro -v "$gomod":/gomod:ro -v "$work/out":/out:rw -w /src/arena "$GOIMG" bash -o pipefail -c "$1"
}
step go-buildvet gorun 2400 'go version && go build ./... && go vet ./... && echo BUILD_VET_OK'
step go-test gorun 3600 'go test -count=1 -timeout 30m ./...'
REL='set -e; mkdir -p /out/$0; for b in '"$BINS"'; do CGO_ENABLED=0 go build -trimpath -buildvcs=true -o /out/$0/$b ./cmd/$b; (cd /out/$0 && go version -m $b) > /out/$0/$b.buildinfo; grep -q "vcs.revision='"$rev"'" /out/$0/$b.buildinfo; grep -q "vcs.modified=false" /out/$0/$b.buildinfo; go list -deps ./cmd/$b > /out/$0/$b.deps; done; cd /out/$0 && sha256sum '"$BINS"
step go-release-a gorun 1800 "bash -c '$REL' a"
step go-release-b gorun 1800 "bash -c '$REL' b"
if [ -s "$work/go-release-a.log" ] && diff <(grep -E '^[0-9a-f]{64} ' "$work/go-release-a.log") <(grep -E '^[0-9a-f]{64} ' "$work/go-release-b.log") > /dev/null &&
   [ "$(grep -cE '^[0-9a-f]{64} ' "$work/go-release-a.log")" -eq "$NBINS" ]; then
  log "REPRODUCIBLE=YES"; grep -E '^[0-9a-f]{64} ' "$work/go-release-a.log" | while IFS= read -r l; do log "BINARY $l"; done
else
  log "REPRODUCIBLE=NO"; fail=1
fi
do_py() (
  cd "$clone" && export PYTHONPYCACHEPREFIX="$work/pycache" &&
  python3 -m compileall -q services/api-gateway services/orders-service services/inventory-service services/worker-service scripts &&
  python3 -B -m unittest discover -s tests -p 'test_*.py' &&
  python3 -I -B tools/day9/dq3/tests/test_dq3_portable.py &&
  python3 -I -B tools/day9/dq4/tests/test_dq4_portable.py
)
step py do_py
do_clean() { local n; n=$(git -C "$clone" status --porcelain --untracked-files=all --ignored | wc -l); echo "dirty_entries=$n"; [ "$n" -eq 0 ]; }
step clean do_clean
if [ "${PC_KEEP_RELEASE:-0}" = 1 ]; then mv "$work/out/a" "$work/release-a" && mv "$work/out/b" "$work/release-b" || fail=1
else rm -rf "$work/out"/a "$work/out"/b; fi
if [ "$fail" -eq 0 ]; then log "PORTABLE_CHECK=PASS"; else log "PORTABLE_CHECK=FAIL"; fi
exit "$fail"
