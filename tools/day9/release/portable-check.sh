#!/usr/bin/env bash
# Day 9 release: portable fresh-checkout check. Builds and tests ONE candidate commit from a fresh full clone using only
# the clone, a Go module cache verified against the clone's arena/go.sum, and the pinned Go image: no Day 6-8 directory,
# no VM-specific path, and no network for any Go command of a build, test or module verification: each runs in the pinned
# image under docker --network none with GOPROXY=off. The host-side parts (the clone, the cache content check, the test
# selection helper, the py step) make no network call of their own, but this script does not isolate the host's network.
# Same entry point on Linux and macOS (Docker Desktop). The pinned image
# is a multi-platform index (linux/amd64 and linux/arm64 among others); this check always runs --platform linux/amd64 so the
# release binaries are the linux/amd64 identity, which means Apple Silicon runs it under emulation (docs/day9/release/MAC-MIGRATION.md).
#
# usage: tools/day9/release/portable-check.sh <canonical-repo-or-url> <commit> <expected-tree> <gomod-dir> <work-dir(new)>
#   env: PC_DOCKER (default docker), PC_CPUS (6), PC_MEM (12g), PC_MIN_FREE_BYTES (0 = no disk check)
#        PC_BINS (default "arena-factory-production arena-gate arena-ctl"): the arena/cmd binaries of go-release-a/b
#        PC_KEEP_RELEASE=1: keep both release builds as <work>/release-a and <work>/release-b (binaries, <b>.buildinfo =
#        `go version -m`, <b>.deps = `go list -deps`) for ops/factory/v2/release_proof.py candidate; default: removed as before
#        PC_MODFETCH=1: <gomod-dir> must not exist; it is first filled by `go mod download` in the pinned image (step
#        modfetch, the ONLY step with a network: the runtime's default network, egress not restricted here; the Go tool
#        is pointed at FETCH_PROXY and FETCH_SUMDB below, -mod=readonly, the clone read-only). What
#        it fetched is trusted no further than any other cache: the modcache step below verifies it in full. SUMMARY
#        records MODULE_FETCH ran=yes with the proxy and checksum database, or ran=no; PORTABLE_CHECK_SCRIPT records
#        this script's own sha256 (release_proof.py candidate requires it to be the script at the revision).
#   PC_CPUS/PC_MEM default to the Day 9 harness limits under which every gate passed. With 4 CPUs the full suite
#   (go test runs one package per CPU) starves the episodeharness virtual-clock tests (scale x250): E2/E3/E4/D6AR01
#   RECOVERY_NOT_OBSERVED (D9-030). Give the container >= 6 CPUs; this is a test-environment prerequisite.
# Steps (each recorded as STEP <name> rc=<n>; the script exits non-zero if any step fails, never 0 on a failure):
#   clone      git clone --no-local --no-checkout, checkout --detach, tree == expected, every tracked file present, clean
#   modcache   verify <gomod-dir> against arena/go.sum of the CLONE (the committed module checksums, so part of the tree
#              identity): every module zip, every go.mod and every EXTRACTED module tree (the files the compiler reads; go
#              build itself does not re-hash them) must hash to its go.sum h1 line; a file that is none of these and not
#              download metadata (list, .info, .lock, sumdb tiles: never compiled, different in every download) is refused,
#              as is any link. Then either the cache is byte-identical to MODCACHE-MANIFEST.sha256 (mode=manifest, the
#              former rule, still recognised) or `go mod verify` must pass offline in the pinned image (mode=go.sum).
#              No cache has to be distributed: a download of the modules go.sum names passes; nothing else does.
#              SUMMARY records MODCACHE_VERIFIED mode=<manifest|go.sum> manifest=<its sha256|none> go_mod_verify=<passed|not-run>.
#   go-buildvet, go-test        go build/vet ./... and go test -count=1 -timeout 30m ./... inside the pinned image. The explicit
#                               per-package bound replaces go's 10m default: episodeharness alone takes 576-600 s (6 CPUs), so
#                               the default timed it out (panic at 600.05 s) with every test passing; the outer bound stays 3600 s
#                               Which tests: every test of every package, less the tests the clone's own check manifest
#                               (tools/check/manifest.json, profile export, item arena-go) declares UNAVAILABLE in a public
#                               export, each by package and name with its reason: the list `odys check --profile export`
#                               uses, read by the same code (tools/check/go_selection.py); this script holds no test name.
#                               All tests are listed first; a declaration that matches no test, or whose name would also
#                               remove a test of another package, fails the step, as does a malformed manifest. After the
#                               run every other listed test must have run to pass or skip (go test -json): a test that did
#                               not run, one that failed, a declared test that ran, or a skip count other than the
#                               manifest's fails the step. SUMMARY records listed/unavailable/eligible/passed counts.
#                               That manifest is an ordinary file, so both it and the helper are held to the frozen pin
#                               tools/day9/release/GO-TEST-SELECTION: go_selection.py and fast_check.py (which it imports
#                               when it loads, so its code runs inside select and ran) must each hash to their helper line
#                               before either runs, and the selection (command, skip count, every test left out) and the skip
#                               pattern must be exactly the pinned ones before any test runs. GO_TEST_EVIDENCE records the
#                               sha256 of the pin, both helper files and the kept selection, listing, skip pattern and go
#                               test -json events.
#                               The skip count is an unprivileged run's: run as root, the tests that need root run instead
#                               of skipping and the step fails (closed). Run this script as an ordinary account.
#   go-release-a, go-release-b  CGO_ENABLED=0 -trimpath -buildvcs=true builds of the PC_BINS binaries, twice; must be identical;
#                               <b>.buildinfo is `go version -m <b>` run inside the output dir (no /out/a vs /out/b path), and
#                               each BINARY line goes through log(), so release_proof.py candidate can read both (D6)
#                               each binary's build info must stamp exactly vcs.revision=<commit> and vcs.modified=false
#   py         the clone's own offline check (tools/check/fast_check.py, profile export) for the items imports (every
#              Python source compiles, every entry module imports), pins (frozen paths, evaluator pins, public identity
#              ledger, at the clone's HEAD) and factory-contracts (the control plane this release is run by); host
#              python3 >= 3.12. An item that fails, times out or does not run fails the step.
#   clean      the clone has no modified or untracked file afterwards
set -uo pipefail
repo=${1:?repo}; rev=${2:?commit}; want_tree=${3:?expected tree}; gomod=${4:?gomod dir}; work=${5:?work dir}
[[ "$rev" =~ ^[0-9a-f]{40}$ ]] || { echo "REFUSED commit must be a full 40-hex revision"; exit 1; }
[[ "$gomod" = /* && "$work" = /* ]] || { echo "REFUSED <gomod-dir> and <work-dir> must be absolute paths"; exit 1; }
[ "${PC_MODFETCH:-0}" != 1 ] || [ ! -e "$gomod" ] || { echo "REFUSED PC_MODFETCH=1 fills a new <gomod-dir>; $gomod exists"; exit 1; }
BINS=${PC_BINS:-arena-factory-production arena-gate arena-ctl}
for b in $BINS; do [[ "$b" =~ ^[a-z0-9-]+$ ]] || { echo "REFUSED bad binary name $b"; exit 1; }; done
NBINS=$(wc -w <<<"$BINS")
GOIMG='golang@sha256:3d699e4d15d0f8f13c9195c0632a16702b8cbdece2955af1c23b37ae5d55a253'
D=${PC_DOCKER:-docker}
[ ! -e "$work" ] || { echo "REFUSED $work exists"; exit 1; }
mkdir -p "$work/out" "$work/pycache"
clone=$work/clone
log() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$work/SUMMARY.txt"; }
sha_of() { sha256sum < "$1" | cut -c1-64; }
fail=0
step() { local name=$1; shift; "$@" > "$work/$name.log" 2>&1; local rc=$?; log "STEP $name rc=$rc"; [ "$rc" -eq 0 ] || fail=1; return "$rc"; }
diskok() { [ "${PC_MIN_FREE_BYTES:-0}" -eq 0 ] || [ "$(df -Pk "$work" | awk 'NR==2{print $4*1024}')" -ge "$PC_MIN_FREE_BYTES" ]; }
diskok || { echo "REFUSED free space below PC_MIN_FREE_BYTES"; exit 2; }
log "PORTABLE_CHECK rev=$rev expected_tree=$want_tree host=$(uname -sm) cpus=${PC_CPUS:-6} mem=${PC_MEM:-12g} image=$GOIMG"
log "PORTABLE_CHECK_SCRIPT sha256=$(sha_of "${BASH_SOURCE[0]}")"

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
gorun() { # name timeout -- cmd
  local tmo=$1; shift
  timeout -k 30 "$tmo" "$D" run --rm --platform linux/amd64 --network none --read-only --cpus "${PC_CPUS:-6}" --memory "${PC_MEM:-12g}" \
    --tmpfs /tmp:rw,exec,size=6g --tmpfs /gocache:rw,exec,size=6g --user "$(id -u):$(id -g)" \
    -e HOME=/tmp -e GOCACHE=/gocache -e GOMODCACHE=/gomod -e GOFLAGS=-mod=readonly -e GOPROXY=off -e GOTOOLCHAIN=local -e GOTMPDIR=/tmp \
    -v "$clone":/src:ro -v "$gomod":/gomod:ro -v "$work/out":/out:rw -w /src/arena "$GOIMG" bash -o pipefail -c "$1"
}
do_modfetch() {
  mkdir "$gomod" &&
  timeout -k 30 1800 "$D" run --rm --platform linux/amd64 --read-only --cpus "${PC_CPUS:-6}" --memory "${PC_MEM:-12g}" \
    --tmpfs /tmp:rw,exec,size=2g --user "$(id -u):$(id -g)" \
    -e HOME=/tmp -e GOCACHE=/tmp/gocache -e GOMODCACHE=/gomod -e GOFLAGS=-mod=readonly -e GOPROXY="$FETCH_PROXY" \
    -e GOSUMDB="$FETCH_SUMDB" -e GONOSUMDB= -e GONOSUMCHECK= -e GOPRIVATE= -e GOINSECURE= -e GOTOOLCHAIN=local \
    -v "$clone":/src:ro -v "$gomod":/gomod:rw -w /src/arena "$GOIMG" bash -o pipefail -c 'go version && go mod download && echo MODFETCH_OK'
}
FETCH_PROXY=https://proxy.golang.org FETCH_SUMDB=sum.golang.org   # the only network this script names: the optional fetch's
if [ "${PC_MODFETCH:-0}" = 1 ]; then
  log "MODULE_FETCH ran=yes goproxy=$FETCH_PROXY gosumdb=$FETCH_SUMDB"
  step modfetch do_modfetch || { log "PORTABLE_CHECK=FAIL (modfetch)"; exit 1; }
else
  log "MODULE_FETCH ran=no"
fi
do_modcache() {
  local mode=go.sum
  [ -d "$gomod" ] || { echo "MODCACHE_MISSING $gomod"; return 2; }
  [ -f "$clone/arena/go.sum" ] || { echo "MODCACHE_NO_GO_SUM"; return 2; }
  if bash "$clone/tools/day9/release/modcache.sh" verify "$gomod"; then mode=manifest; fi
  python3 -I -B - "$gomod" "$clone/arena/go.sum" <<'PY' || return 4
import base64, hashlib, os, re, stat, sys, zipfile
root, gosum = os.path.realpath(sys.argv[1]), sys.argv[2]
def refuse(why):
    print('MODCACHE_REFUSED ' + why); sys.exit(4)
def h1(pairs):   # golang.org/x/mod/sumdb/dirhash.Hash1: sha256 over the sorted lines "<sha256 of file>  <name>\n"
    s = hashlib.sha256()
    for name, rd in sorted(pairs, key=lambda p: p[0].encode()):
        if '\n' in name: refuse('line break in the file name %r' % name)
        f = hashlib.sha256()
        with rd() as fh:
            for blk in iter(lambda: fh.read(1 << 20), b''): f.update(blk)
        s.update(('%s  %s\n' % (f.hexdigest(), name)).encode())
    return 'h1:' + base64.b64encode(s.digest()).decode()
def tree(top):   # (directories, files) below top; anything that is neither (a link, a device) is refused
    for d, dirs, files in os.walk(top):
        dirs.sort()
        for n in dirs + files:
            m = os.lstat(os.path.join(d, n)).st_mode
            if not (stat.S_ISDIR(m) or stat.S_ISREG(m)): refuse('not a regular file or directory: ' + os.path.join(d, n))
        yield d, dirs, sorted(files)
unesc = lambda p: re.sub(r'!([a-z])', lambda m: m.group(1).upper(), p)   # module cache case encoding
want = {}
for ln in open(gosum, encoding='utf-8'):
    f = ln.split()
    if len(f) != 3 or not f[2].startswith('h1:') or want.setdefault((f[0], f[1]), f[2]) != f[2]: refuse('go.sum line %r' % ln)
if os.path.islink(sys.argv[1]) or sorted(n for n in os.listdir(root) if not os.path.isdir(os.path.join(root, n))):
    refuse('the cache root is a link or holds a file')
bad, zips, mods, trees, meta = [], {}, 0, 0, 0
for d, dirs, files in tree(os.path.join(root, 'cache')):   # 1. the downloads: zips and go.mod files against go.sum
    rel = os.path.relpath(d, root).replace(os.sep, '/')
    if rel == 'cache':
        bad += ['unknown entry cache/' + n for n in files + dirs if n not in ('lock', 'download')]
    elif rel == 'cache/download/sumdb' or rel.startswith('cache/download/sumdb/'):
        meta += len(files)
    elif rel.endswith('/@v'):
        esc = rel[len('cache/download/'):-len('/@v')]
        bad += ['directory inside ' + rel for _ in dirs]
        dirs[:] = []
        for n in files:
            p = os.path.join(d, n)
            if n == 'list' or n.endswith(('.info', '.lock')):
                meta += 1
            elif n.endswith('.mod'):
                mods += 1
                if h1([('go.mod', lambda p=p: open(p, 'rb'))]) != want.get((unesc(esc), unesc(n[:-4]) + '/go.mod')):
                    bad.append('%s@%s: go.mod is not the one go.sum lists' % (esc, n[:-4]))
            elif n.endswith('.zip'):
                try:
                    z = zipfile.ZipFile(p)
                    got = h1([(i.filename, lambda z=z, i=i: z.open(i)) for i in z.infolist()])
                except (OSError, ValueError, zipfile.BadZipFile) as e:
                    got = 'unreadable (%s)' % type(e).__name__
                if got != want.get((unesc(esc), unesc(n[:-4]))):
                    bad.append('%s@%s: zip is not the one go.sum lists' % (esc, n[:-4]))
                if not os.path.isfile(p + 'hash') or open(p + 'hash').read().strip() != got:
                    bad.append('%s@%s: the ziphash file does not match the zip' % (esc, n[:-4]))
                zips[esc + '@' + n[:-4]] = (unesc(esc), unesc(n[:-4]))
            elif not (n.endswith('.ziphash') and n[:-4] in files):
                bad.append('unknown file %s/%s' % (rel, n))
    else:
        bad += ['unknown file %s/%s' % (rel, n) for n in files]
unextracted = dict(zips)
for d, dirs, files in tree(root):                            # 2. the extracted trees: what the compiler reads
    rel = os.path.relpath(d, root).replace(os.sep, '/')
    if rel == '.':
        dirs[:] = [n for n in dirs if n != 'cache']
    elif '@' in rel.rsplit('/', 1)[-1]:
        names = [os.path.join(dd, n) for dd, _, ff in tree(d) for n in ff]
        dirs[:] = []
        if rel not in zips:
            bad.append('extracted tree %s has no verified zip beside it' % rel)
            continue
        mod, ver = zips[rel]
        unextracted.pop(rel, None)
        trees += 1
        pre = '%s@%s/' % (mod, ver)
        if h1([(pre + os.path.relpath(p, d).replace(os.sep, '/'), lambda p=p: open(p, 'rb')) for p in names]) != want.get((mod, ver)):
            bad.append('extracted tree %s is not the content go.sum lists' % rel)
    else:
        bad += ['file outside a module tree: %s/%s' % (rel, n) for n in files]
if not trees or not mods:
    bad.append('no module in the cache')
if bad:
    print('\n'.join('MODCACHE_REFUSED ' + b for b in bad[:60])); sys.exit(4)
print('MODCACHE_CONTENT_OK go.sum=%s zips=%d trees=%d gomods=%d unextracted_zips=%d metadata_files_not_compiled=%d' % (
    hashlib.sha256(open(gosum, 'rb').read()).hexdigest(), len(zips), trees, mods, len(unextracted), meta))
PY
  local man=none vfy=not-run   # what was verified, for the record: the committed manifest's bytes, or go mod verify
  if [ "$mode" = manifest ]; then
    man=$(sha_of "$clone/tools/day9/release/MODCACHE-MANIFEST.sha256") || return 5
  else
    gorun 900 'go version && go mod verify' | tee "$work/go-mod-verify.out" || { echo "MODCACHE_GO_MOD_VERIFY_FAILED"; return 5; }
    [ "$(tail -n 1 "$work/go-mod-verify.out")" = 'all modules verified' ] || { echo "MODCACHE_GO_MOD_VERIFY_FAILED"; return 5; }
    vfy=passed
  fi
  echo "MODCACHE_VERIFIED mode=$mode manifest=$man go_mod_verify=$vfy"
}
step modcache do_modcache || { log "PORTABLE_CHECK=FAIL (modcache)"; exit 1; }
log "$(grep -E '^MODCACHE_(CONTENT_OK|VERIFIED) ' "$work/modcache.log" | tr '\n' ' ')"

step go-buildvet gorun 2400 'go version && go build ./... && go vet ./... && echo BUILD_VET_OK'
do_gotest() { # the tests a public export cannot run are the ones tools/check/manifest.json declares for `odys check --profile export`,
              # held to the frozen pin tools/day9/release/GO-TEST-SELECTION (the helper files' bytes and the whole selection)
  local sel=$work/go-test-selection sc=$clone/tools/check/go_selection.py pin=$clone/tools/day9/release/GO-TEST-SELECTION pat rc hf hp hs \
    hsel= himp= ok='^(\^\([A-Za-z0-9_]+(\|[A-Za-z0-9_]+)*\)\$)?$'
  mkdir "$sel" || return 6
  gorun 1800 "go test -count=1 -json -list '.*' ./..." > "$sel/listing.json" || { echo "GO_TEST_REFUSED listing every test failed"; return 6; }
  # the helper and the module it imports when it loads (its code runs inside select and ran): each exactly as pinned
  [ "$(grep -c '^helper' "$pin" 2>/dev/null)" = 2 ] ||
    { echo "GO_TEST_REFUSED tools/day9/release/GO-TEST-SELECTION is missing or does not name exactly the two helper files"; return 6; }
  for hf in tools/check/go_selection.py tools/check/fast_check.py; do
    hp=$(sed -n "s|^helper ${hf//./\\.} \([0-9a-f]\{64\}\)\$|\1|p" "$pin")
    [ "$(grep -c "^helper ${hf//./\\.} " "$pin")" = 1 ] && [ -n "$hp" ] ||
      { echo "GO_TEST_REFUSED tools/day9/release/GO-TEST-SELECTION is missing or does not name exactly the two helper files"; return 6; }
    hs=$(sha_of "$clone/$hf" 2>/dev/null)
    [ "$hs" = "$hp" ] ||
      { echo "GO_TEST_REFUSED $hf (sha256 ${hs:-missing}) is not the helper tools/day9/release/GO-TEST-SELECTION pins ($hp)"; return 6; }
    if [ "$hf" = tools/check/go_selection.py ]; then hsel=$hs; else himp=$hs; fi
  done
  python3 -I -B "$sc" select --manifest "$clone/tools/check/manifest.json" --profile export --item arena-go --cwd arena \
    '--go-test=-timeout 30m ./...' --listing "$sel/listing.json" --out "$sel" || return 6
  pat=$(cat "$sel/skip-pattern") && [[ "$pat" =~ $ok ]] || { echo "GO_TEST_REFUSED skip pattern"; return 6; }
  python3 -I -B - "$pin" "$sel" <<'PY' || return 6
import json, sys
pin, sel = sys.argv[1], sys.argv[2]
want = [l.rstrip('\n') for l in open(pin, encoding='utf-8') if l.strip() and not l.startswith(('#', 'helper '))]
doc = json.load(open(sel + '/selection.json', encoding='utf-8'))
names = sorted(u['declared'] for u in doc['unavailable'])
got = ['item %s %s' % (doc['profile'], doc['item']), 'go_test ' + ' '.join(doc['go_test']), 'cwd ' + doc['cwd'],
       'declared_skips %d' % doc['declared_skips']] + ['unavailable ' + n for n in names]
if got != want:
    print('GO_TEST_REFUSED the selection differs from tools/day9/release/GO-TEST-SELECTION (- pinned, + selected; same lines: order)')
    print(''.join('GO_TEST_PIN_DIFF -%s\n' % l for l in want if l not in got) + ''.join('GO_TEST_PIN_DIFF +%s\n' % l for l in got if l not in want), end='')
    sys.exit(6)
pat = open(sel + '/skip-pattern', encoding='utf-8').read().rstrip('\n')
if pat != doc['skip_pattern'] or set(pat[2:-2].split('|') if pat else ()) != {n.split(':', 1)[1] for n in names}:
    print('GO_TEST_REFUSED the skip pattern does not name exactly the pinned tests: %r' % pat)
    sys.exit(6)
print('GO_TEST_PINNED the selection and its skip pattern are the ones tools/day9/release/GO-TEST-SELECTION pins')
PY
  gorun 3600 "go test -count=1 -json -timeout 30m ${pat:+-skip '$pat' }./..." > "$work/go-test.json"; rc=$?
  python3 -I -B "$sc" ran --selection "$sel" --events "$work/go-test.json" --rc "$rc" || return 1
  echo "GO_TEST_EVIDENCE pin_sha256=$(sha_of "$pin") helper_sha256=$hsel helper_import_sha256=$himp" \
    "selection_sha256=$(sha_of "$sel/selection.json")" \
    "listing_sha256=$(sha_of "$sel/listing.json") skip_pattern_sha256=$(sha_of "$sel/skip-pattern") events_sha256=$(sha_of "$work/go-test.json")"
  [ "$rc" -eq 0 ]
}
step go-test do_gotest
log "$(grep -E '^GO_TEST_(SELECTION|RAN|EVIDENCE) ' "$work/go-test.log" | tr '\n' ' ')"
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
  python3 -I -B tools/check/fast_check.py --profile export --only imports,pins,factory-contracts --out "$work/py-check"
)
step py do_py
do_clean() { local n; n=$(git -C "$clone" status --porcelain --untracked-files=all --ignored | wc -l); echo "dirty_entries=$n"; [ "$n" -eq 0 ]; }
step clean do_clean
if [ "${PC_KEEP_RELEASE:-0}" = 1 ]; then mv "$work/out/a" "$work/release-a" && mv "$work/out/b" "$work/release-b" || fail=1
else rm -rf "$work/out"/a "$work/out"/b; fi
if [ "$fail" -eq 0 ]; then log "PORTABLE_CHECK=PASS"; else log "PORTABLE_CHECK=FAIL"; fi
exit "$fail"
