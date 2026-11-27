"""V2 release proof (P3A): REPRODUCIBLE BUILD -> HUMAN-APPROVED RELEASE IDENTITY -> VERIFIED EXECUTABLE. Read-only, stdlib only.

  release_proof.py candidate <portable-check work dir> --release-id ID --prepared-by NAME --out CANDIDATE.json
  release_proof.py verify <CANDIDATE.json> --approved-root DIR --approval approved/<GO>.json --bin-dir DIR [--policy P.json]
                   [--assurance INDEPENDENT_REBUILD|FACTORY_LAB --environment ENV.json]
  release_proof.py lab-draft <CANDIDATE.json> --environment ENV.json --out DRAFT.json
  release_proof.py lab-authorize <CANDIDATE.json> --environment ENV.json --store STORE --operator NAME --expires-at T
                   --acknowledge "<LAB_ACK>" --i-am-the-human-operator      (FACTORY_LAB: one operator, FACTORY mode only)

1. Build (reused, not reimplemented). tools/day9/release/portable-check.sh, run with
   PC_BINS="<V2_EXECUTABLES>" PC_KEEP_RELEASE=1, makes the build:
   - fresh --no-local clone at a full 40-hex commit, whose tree must equal the expected tree;
   - module cache verified against the clone's MODCACHE-MANIFEST.sha256;
   - pinned golang image digest, --network none, GOPROXY=off;
   - CGO_ENABLED=0 -trimpath -buildvcs=true, no ldflags;
   - built twice, with bit-identical binaries required;
   - each build info must stamp vcs.revision=<commit> and vcs.modified=false;
   - each binary's `go version -m` and `go list -deps` are kept.
2. candidate: derives a CANDIDATE record from that work dir. It checks the build evidence again: SUMMARY steps and hashes,
   both builds bit-identical, build info and deps identical across builds, exact vcs stamp, flags. It reads the guard
   identities from the source at the revision (`git show <rev>:...`) in the clone:
   - guardbridge.GuardV5SHA256 and guardbridge.Ceilings;
   - the guard file guard_v5_def010.py, which must hash to GuardV5SHA256;
   - d9live.ToolPins, whose guard entry must be guardbridge.GuardV5SHA256.
   The pin must also be exactly GUARD_V5_SHA256, the shipped guard v5 (IC1-GUARD-ADJUDICATION.md section 6): a
   self-consistent source carrying any other guard (v4 included) is refused. verify() keeps its artifact meaning (it still
   re-verifies a historical, e.g. guard-v4, candidate's binaries); executing any guard but v5 is refused by launch_prep.
   It also records which executables link guardbridge (from go list -deps), i.e. which compiled code carries those
   constants. A candidate never approves itself: status is CANDIDATE and it has no approval field.
3. verify: VERIFIED only when every one of these holds:
   - the candidate's stamp holds;
   - a SEPARATE human GO record approves exactly this candidate. It reuses the existing go-record.v1 pattern of
     factory_release_manifest.py verify --go: schema, approver_is_human, no draft placeholders (`unfilled`), decision
     ADOPT_RELEASE, plus release_candidate_sha256;
   - the GO lists an independent rebuild by a party other than `prepared_by`, whose binary hashes equal the candidate's;
   - the GO is read-only under <approved-root>/approved/, outside the binary and candidate directories;
   - every installed executable hashes to the approved digest.
   A missing release or approval gives NOT_VERIFIED; anything else that does not hold gives FAILED.
   policy_compatibility() compares the compiled guard identities with an ADOPTED safety policy.

Claims are kept apart, and this module establishes only the first two:
  source_constants          guard pin, ceilings and floors as written in the source at the revision;
  compiled_binary_identity  the approved executables are exactly those bytes, rebuilt from that revision (artifact verdict);
  effective_configuration   the thresholds a guard process is configured with: guard_config.py (P3B);
  actual_execution          the bytes and configuration actually exec'd: never established here (P3C).
A VERIFIED artifact verdict is therefore never execution safety (`execution_safety` is always NOT_VERIFIED). The runtime guard
is the Python guard_v5 process, which reads its thresholds from RUNNER.json. An executable linking guardbridge does not enforce
anything: guardbridge only re-checks a finished guard's evidence, and v2-stage-seal links it only through d9live.SealPinPath.
A policy comparison is a comparison: the policy counts only if safety_policy.live_admissible verifies its adoption for the
environment.

What this establishes:
- The approved executables are a deterministic function of (git source tree, pinned toolchain image, verified module
  cache, recorded flags).
- Two builds, one of them the approver's own, produced the same bytes, so the guard constants in that source tree are
  the ones compiled in.

What it does NOT establish:
- The GO record is not cryptographically signed. Its authenticity rests on operator custody of the approved root,
  exactly as the existing V1/V2 GO records do.
- The pinned image, module cache and git history are trusted roots.
- Which thresholds a guard actually runs with (RUNNER.json; guard_config.py) or what is exec'd (P3C).
- A hash checked here is no proof of what is later exec'd (P3C binds execution).
"""
import argparse
import hashlib
import importlib.util
import json
import os
import re
import stat
import subprocess
import sys

if __package__ in (None, ''):
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from v2 import common, safety_policy  # noqa: E402
else:
    from . import common, safety_policy

CANDIDATE_SCHEMA = common.schema('release-candidate')
VERIFY_SCHEMA = common.schema('release-verification')
GO_SCHEMA = 'day9.local-research.go-record.v1'   # the existing human GO record (factory_release_manifest.py)
# Every executable the V2 smoke path runs: smoke/f06_smoke.py V2_BINARIES + PLAN_TOOLS (a test pins the equality).
V2_EXECUTABLES = ('arena-gate', 'arena-ctl', 'd8lv3-tool', 'd8lv2-gatea', 'episode-inspect', 'v2-q01', 'v2-target', 'v2-stage-seal')
GUARDBRIDGE_GO = 'arena/internal/factory/guardbridge/guardbridge.go'
TOOLCHAIN_GO = 'arena/internal/factory/d9live/toolchain.go'
GUARD_PY = 'day8eng/c4-commander/guard_v5_def010.py'
# The one guard identity a release may carry: guard v5 (derived from v4 bdaf7c99... by day8eng/c4-commander/
# derive_guard_v5_def010.py). It equals safety_policy.GUARD_PIN; a test pins both to this literal.
GUARD_V5_SHA256 = '4e42f9c691fbc1971974cdbb119fa421f5d849885156402256fe39d9a1a30d69'
RUNNER_PY = 'day8eng/regress/cp-prep/tools/runner.py'   # starts and supervises the guard; pinned by d9live.ToolPins[ToolRunner]
BARRIER_PY = 'ops/factory/v2/startup_barrier.py'   # guard-first startup barrier; its bytes at the revision join the approved identity
MODCACHE_MANIFEST = 'tools/day9/release/MODCACHE-MANIFEST.sha256'
GUARDBRIDGE_PKG_SUFFIX = '/internal/factory/guardbridge'
CEILING_KEYS = ('internal_http_rps_max', 'downstream_retry_rps_max', 'queue_depth_max', 'trace_max_spans',
                'trace_retained_fraction_max', 'cumulative_http_requests_max', 'ingress_rps_max')
REQUIRED_STEPS = ('clone', 'modcache', 'go-buildvet', 'go-test', 'go-release-a', 'go-release-b', 'py', 'clean')
HEX40, HEX64 = re.compile(r'^[0-9a-f]{40}$'), re.compile(r'^[0-9a-f]{64}$')
FMR = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), 'release', 'factory_release_manifest.py')

# Release assurance profiles. The ROUTE chooses the profile it requires; an approval record never upgrades it.
#   INDEPENDENT_REBUILD (default; QUALIFY, PRODUCTION, Gate-A): the existing human GO (GO_SCHEMA) with a second-party
#       independent rebuild and an approver other than the preparer. Unchanged.
#   FACTORY_LAB (FACTORY route only, opt-in): one human operator authorizes an automatically reproducible release
#       (portable-check: two bit-identical builds, verified commit/tree, verified module cache, exact vcs stamp) for one
#       disposable cluster, a bounded validity period and FACTORY mode only, with an explicit acknowledgement that no
#       second party rebuilt or approved it. A GO record also satisfies FACTORY_LAB (higher assurance meets lower).
ASSURANCE_INDEPENDENT = 'INDEPENDENT_REBUILD'
ASSURANCE_FACTORY_LAB = 'FACTORY_LAB'
ASSURANCE_PROFILES = (ASSURANCE_INDEPENDENT, ASSURANCE_FACTORY_LAB)
LAB_SCHEMA = common.schema('release-lab-authorization')
LAB_DECISION = 'AUTHORIZE_LAB_RELEASE'
LAB_ALLOWED_MODES = ['FACTORY']
LAB_ACK = ('I am the single human operator. I authorize this reproducible release for FACTORY mode on the named disposable '
           'cluster only. No second party rebuilt or approved it; this is reduced release assurance, not QUALIFY or PRODUCTION.')
LAB_FORBIDDEN_KEYS = ('independent_rebuild', 'approved_by', 'approver')   # a lab record never asserts a second party
ISO_Z = re.compile(r'^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$')


class ProofRefused(RuntimeError):
    pass


def _unfilled():
    """The existing GO draft-placeholder check (factory_release_manifest.unfilled), reused rather than re-implemented."""
    spec = importlib.util.spec_from_file_location('factory_release_manifest', FMR)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod.unfilled


def _sha_bytes(b):
    return hashlib.sha256(b).hexdigest()


def _regular(path):
    """Bytes of a regular, non-symlink file, or None."""
    try:
        st = os.lstat(path)
    except OSError:
        return None
    if not stat.S_ISREG(st.st_mode):
        return None
    with open(path, 'rb') as f:
        return f.read()


def _git(clone, *args):
    p = subprocess.run(['git', '-C', clone] + list(args), capture_output=True, timeout=60)
    if p.returncode != 0:
        raise ProofRefused('git %s: %s' % (' '.join(args[:2]), p.stderr.decode(errors='replace').strip()[:300]))
    return p.stdout


def parse_guardbridge(src):
    """GuardV5SHA256 and Ceilings from guardbridge.go source text. Exactly one definition each, exact key set."""
    pins = re.findall(r'^const GuardV5SHA256 = "([0-9a-f]{64})"\s*$', src, re.M)
    if len(pins) != 1:
        raise ProofRefused('guardbridge.go: expected exactly one `const GuardV5SHA256 = "<64 hex>"`, found %d' % len(pins))
    blocks = re.findall(r'^var Ceilings = map\[string\]float64\{\n(.*?)\n\}\s*$', src, re.M | re.S)
    if len(blocks) != 1:
        raise ProofRefused('guardbridge.go: expected exactly one `var Ceilings = map[string]float64{...}` block, found %d' % len(blocks))
    ceil = {}
    for line in blocks[0].splitlines():
        line = line.strip()
        if not line:
            continue
        m = re.match(r'^"([a-z_]+)":\s*([0-9]+(?:\.[0-9]+)?),$', line)
        if not m or m.group(1) in ceil:
            raise ProofRefused('guardbridge.go Ceilings: unparseable or duplicate line %r' % line)
        ceil[m.group(1)] = float(m.group(2))
    if set(ceil) != set(CEILING_KEYS):
        raise ProofRefused('guardbridge.go Ceilings keys %s != expected %s' % (sorted(ceil), sorted(CEILING_KEYS)))
    return pins[0], ceil


GOARCH = {'x86_64': 'amd64', 'amd64': 'amd64', 'aarch64': 'arm64', 'arm64': 'arm64'}
ELF_MACHINE = {62: 'amd64', 183: 'arm64'}


def host_goarch(machine=None):
    """This host's architecture in Go terms (amd64 / arm64), or None when unsupported."""
    import platform
    return GOARCH.get((machine or platform.machine()).lower())


def elf_goarch(data):
    """(goarch, problem) from an executable's ELF header: 64-bit little-endian ELF only."""
    if not isinstance(data, (bytes, bytearray)) or len(data) < 20 or data[:4] != b'\x7fELF':
        return None, 'not an ELF executable'
    if data[4] != 2 or data[5] != 1:
        return None, 'not a 64-bit little-endian ELF'
    m = int.from_bytes(data[18:20], 'little')
    return (ELF_MACHINE[m], None) if m in ELF_MACHINE else (None, 'unsupported ELF machine %d' % m)


def parse_toolpins(src, guard_pin):
    """d9live toolchain.go: {tool name: {'source': repo path, 'sha256': compiled pin}}. Each tool must have exactly one Tool
    constant with its source path comment and one ToolPins entry. The guard entry is guardbridge.GuardV5SHA256 (guard_pin)."""
    consts = re.findall(r'^\s*(Tool[A-Za-z0-9]+)\s+Tool\s*=\s*"([a-z0-9_]+)"\s*//\s*(\S+)', src, re.M)
    block = re.findall(r'^var ToolPins = map\[Tool\]string\{\n(.*?)\n\}\s*$', src, re.M | re.S)
    if len(block) != 1 or not consts:
        raise ProofRefused('toolchain.go: expected one ToolPins map and its Tool constants')
    pins = {}
    for line in block[0].splitlines():
        line = line.strip()
        if not line:
            continue
        m = re.match(r'^(Tool[A-Za-z0-9]+):\s+(?:"([0-9a-f]{64})"|(guardbridge\.GuardV5SHA256)),$', line)
        if not m or m.group(1) in pins:
            raise ProofRefused('toolchain.go ToolPins: unparseable or duplicate line %r' % line)
        pins[m.group(1)] = m.group(2) or guard_pin
    names = {c: (n, path) for c, n, path in consts}
    if len(names) != len(consts) or set(names) != set(pins):
        raise ProofRefused('toolchain.go: Tool constants %s and ToolPins %s differ' % (sorted(names), sorted(pins)))
    return {names[c][0]: {'source': names[c][1], 'sha256': pins[c]} for c in sorted(pins)}


def parse_guard_rules(src):
    """MinFloors, OperationalKeys and the live tick policy (LiveIntervalS, LiveConsecutive) from guardbridge.go source text."""
    def one(pattern, what):
        m = re.findall(pattern, src, re.M)
        if len(m) != 1:
            raise ProofRefused('guardbridge.go: expected exactly one %s, found %d' % (what, len(m)))
        return m[0]
    floors_src = one(r'^\s*MinFloors\s*=\s*map\[string\]float64\{([^}]*)\}\s*$', 'MinFloors map')
    floors = {}
    for k, v in re.findall(r'"([a-z_]+)":\s*([0-9]+(?:\.[0-9]+)?)', floors_src):
        if k in floors:
            raise ProofRefused('guardbridge.go MinFloors: duplicate %s' % k)
        floors[k] = float(v)
    if set(floors) != {'disk_floor_gib', 'mem_available_floor_gib'}:
        raise ProofRefused('guardbridge.go MinFloors keys %s' % sorted(floors))
    ops = re.findall(r'"([a-z_]+)"', one(r'^\s*OperationalKeys\s*=\s*\[\]string\{([^}]*)\}\s*$', 'OperationalKeys list'))
    if len(set(ops)) != len(ops) or set(ops) != {'wall_clock_s', 'startup_timeout_s', 'abort_wait_s', 'cleanup_wait_s', 'teardown_timeout_s'}:
        raise ProofRefused('guardbridge.go OperationalKeys %s' % ops)
    return {'min_floors': floors, 'operational_keys': sorted(ops),
            'live_interval_s': int(one(r'^\s*LiveIntervalS\s*=\s*([0-9]+)\s*$', 'LiveIntervalS')),
            'live_consecutive': int(one(r'^\s*LiveConsecutive\s*=\s*([0-9]+)\s*$', 'LiveConsecutive'))}


def policy_ceilings(compiled):
    """guardbridge ceilings in safety-policy terms (guard.ceilings.*); trace = max spans x retained fraction."""
    return {'ingress': compiled['ingress_rps_max'], 'internal': compiled['internal_http_rps_max'],
            'retry': compiled['downstream_retry_rps_max'], 'cumulative': compiled['cumulative_http_requests_max'],
            'trace': compiled['trace_max_spans'] * compiled['trace_retained_fraction_max'], 'queue': compiled['queue_depth_max']}


def _summary(work):
    raw = _regular(os.path.join(work, 'SUMMARY.txt'))
    if raw is None:
        raise ProofRefused('SUMMARY.txt missing (not a portable-check work dir)')
    text = raw.decode(errors='replace')
    head = re.findall(r' PORTABLE_CHECK rev=([0-9a-f]{40}) expected_tree=([0-9a-f]{40}) host=(.*?) cpus=\S+ mem=\S+ image=(\S+)$', text, re.M)
    if len(head) != 1:
        raise ProofRefused('SUMMARY.txt: expected exactly one PORTABLE_CHECK header line, found %d' % len(head))
    steps = dict(re.findall(r' STEP (\S+) rc=(\d+)$', text, re.M))
    bad = [s for s in REQUIRED_STEPS if steps.get(s) != '0']
    if bad:
        raise ProofRefused('portable-check steps not passed: %s' % ', '.join('%s=%s' % (s, steps.get(s)) for s in bad))
    if not re.search(r' REPRODUCIBLE=YES$', text, re.M) or not re.search(r' PORTABLE_CHECK=PASS$', text, re.M):
        raise ProofRefused('portable-check did not report REPRODUCIBLE=YES and PORTABLE_CHECK=PASS')
    if re.search(r' (REPRODUCIBLE=NO|PORTABLE_CHECK=FAIL)$', text, re.M):
        raise ProofRefused('portable-check reported a failure')
    bins = {}
    for h, name in re.findall(r' BINARY ([0-9a-f]{64})  (\S+)$', text, re.M):
        if name in bins:
            raise ProofRefused('SUMMARY.txt lists %s twice' % name)
        bins[name] = h
    rev, tree, host, image = head[0]
    return {'revision': rev, 'tree': tree, 'host': host.strip(), 'image': image, 'binaries': bins, 'sha256': _sha_bytes(raw)}


def _buildinfo(text, rev):
    lines = text.splitlines()
    settings = dict(l.split('\t')[2].split('=', 1) for l in lines if l.startswith('\tbuild\t') and '=' in l)
    why = []
    if settings.get('vcs.revision') != rev:
        why.append('vcs.revision %r != %s' % (settings.get('vcs.revision'), rev))
    if settings.get('vcs.modified') != 'false':
        why.append('vcs.modified %r' % settings.get('vcs.modified'))
    if settings.get('-trimpath') != 'true' or settings.get('CGO_ENABLED') != '0':
        why.append('flags -trimpath=%r CGO_ENABLED=%r (need true / 0)' % (settings.get('-trimpath'), settings.get('CGO_ENABLED')))
    if '-ldflags' in settings:
        why.append('-ldflags present (%r): build info and symbols must be unmodified' % settings['-ldflags'])
    gov = re.match(r'^\S+: (go\S+)$', lines[0]) if lines else None
    if not gov:
        why.append('no go version line')
    return why, (gov.group(1) if gov else None), settings


def candidate(work, release_id, prepared_by):
    """Derive the CANDIDATE record from a portable-check work dir (PC_BINS = V2_EXECUTABLES, PC_KEEP_RELEASE=1)."""
    if not (isinstance(release_id, str) and re.match(r'^[A-Za-z0-9][A-Za-z0-9._-]{2,63}$', release_id)):
        raise ProofRefused('release id %r' % release_id)
    if not (isinstance(prepared_by, str) and prepared_by.strip()):
        raise ProofRefused('prepared_by is required')
    sm = _summary(work)
    rev, tree = sm['revision'], sm['tree']
    clone = os.path.join(work, 'clone')
    if _git(clone, 'rev-parse', 'HEAD').decode().strip() != rev or _git(clone, 'rev-parse', rev + '^{tree}').decode().strip() != tree:
        raise ProofRefused('the clone is not at revision %s / tree %s' % (rev, tree))
    if _git(clone, 'status', '--porcelain', '--untracked-files=all', '--ignored').strip():
        raise ProofRefused('the clone is not clean')
    if set(sm['binaries']) != set(V2_EXECUTABLES):
        raise ProofRefused('SUMMARY binaries %s != the V2 executables %s (run portable-check with PC_BINS)' % (
            sorted(sm['binaries']), sorted(V2_EXECUTABLES)))
    bins, gov, platforms = {}, set(), set()
    for name in V2_EXECUTABLES:
        files = {}
        for v in ('a', 'b'):
            for kind, suffix in (('bin', ''), ('buildinfo', '.buildinfo'), ('deps', '.deps')):
                b = _regular(os.path.join(work, 'release-' + v, name + suffix))
                if b is None:
                    raise ProofRefused('release-%s/%s%s missing: compiled-runtime evidence incomplete' % (v, name, suffix))
                files[(v, kind)] = b
        ha, hb = _sha_bytes(files[('a', 'bin')]), _sha_bytes(files[('b', 'bin')])
        if not ha == hb == sm['binaries'][name]:
            raise ProofRefused('%s: build a %s, build b %s, SUMMARY %s are not identical' % (name, ha[:12], hb[:12], sm['binaries'][name][:12]))
        for kind in ('buildinfo', 'deps'):
            if files[('a', kind)] != files[('b', kind)]:
                raise ProofRefused('%s: %s differs between the two builds' % (name, kind))
        why, gv, settings = _buildinfo(files[('a', 'buildinfo')].decode(errors='replace'), rev)
        if why:
            raise ProofRefused('%s build info: %s' % (name, '; '.join(why)))
        gov.add(gv)
        arch, ew = elf_goarch(files[('a', 'bin')])
        if ew or settings.get('GOOS') != 'linux' or settings.get('GOARCH') != arch:
            raise ProofRefused('%s: executable format %s, build info GOOS=%r GOARCH=%r (need a linux ELF of its GOARCH)' % (
                name, ew or arch, settings.get('GOOS'), settings.get('GOARCH')))
        platforms.add((settings['GOOS'], settings['GOARCH']))
        deps = files[('a', 'deps')].decode(errors='replace').split()
        bins[name] = {'sha256': ha, 'size': len(files[('a', 'bin')]), 'buildinfo_sha256': _sha_bytes(files[('a', 'buildinfo')]),
                      'deps_sha256': _sha_bytes(files[('a', 'deps')]),
                      'links_guardbridge': any(d.endswith(GUARDBRIDGE_PKG_SUFFIX) for d in deps)}
    if len(platforms) != 1:
        raise ProofRefused('binaries are built for different platforms %s' % sorted(platforms))
    if len(gov) != 1:
        raise ProofRefused('binaries report different Go versions %s' % sorted(gov))
    gb_src = _git(clone, 'show', '%s:%s' % (rev, GUARDBRIDGE_GO)).decode()
    pin, compiled = parse_guardbridge(gb_src)
    rules = parse_guard_rules(gb_src)
    guard_sha = _sha_bytes(_git(clone, 'show', '%s:%s' % (rev, GUARD_PY)))
    if guard_sha != pin:
        raise ProofRefused('guard source %s at %s hashes %s, guardbridge pins %s' % (GUARD_PY, rev[:12], guard_sha, pin))
    if pin != GUARD_V5_SHA256:
        raise ProofRefused('guardbridge pins guard %s at %s, not the shipped guard v5 %s' % (pin, rev[:12], GUARD_V5_SHA256))
    tc = _git(clone, 'show', '%s:%s' % (rev, TOOLCHAIN_GO)).decode()
    if len(re.findall(r'^\s*ToolGuard:\s+guardbridge\.GuardV5SHA256,\s*$', tc, re.M)) != 1:
        raise ProofRefused('d9live.ToolPins does not bind ToolGuard to guardbridge.GuardV5SHA256 at %s' % rev[:12])
    rpins = re.findall(r'^\s*ToolRunner:\s+"([0-9a-f]{64})",\s*$', tc, re.M)
    if len(rpins) != 1:
        raise ProofRefused('d9live.ToolPins: expected exactly one ToolRunner pin at %s, found %d' % (rev[:12], len(rpins)))
    runner_sha = _sha_bytes(_git(clone, 'show', '%s:%s' % (rev, RUNNER_PY)))
    barrier_sha = _sha_bytes(_git(clone, 'show', '%s:%s' % (rev, BARRIER_PY)))
    tools = parse_toolpins(tc, pin)
    if tools.get('runner', {}).get('source') != RUNNER_PY or tools.get('guard', {}).get('source') != GUARD_PY:
        raise ProofRefused('toolchain.go names other runner/guard sources than %s / %s' % (RUNNER_PY, GUARD_PY))
    for name, t in sorted(tools.items()):
        got = _sha_bytes(_git(clone, 'show', '%s:%s' % (rev, t['source'])))
        if got != t['sha256']:
            raise ProofRefused('tool %s source %s at %s hashes %s, d9live.ToolPins pins %s' % (name, t['source'], rev[:12], got, t['sha256']))
    if runner_sha != rpins[0]:
        raise ProofRefused('runner source %s at %s hashes %s, d9live.ToolPins pins %s' % (RUNNER_PY, rev[:12], runner_sha, rpins[0]))
    rec = {'schema': CANDIDATE_SCHEMA, 'status': 'CANDIDATE', 'release_id': release_id, 'prepared_by': prepared_by.strip(),
           'source': {'revision': rev, 'tree': tree},
           'toolchain': {'image': sm['image'], 'go_version': gov.pop(), 'build_host': sm['host'],
                         'goos': next(iter(platforms))[0], 'goarch': next(iter(platforms))[1],
                         'modcache_manifest_sha256': _sha_bytes(_git(clone, 'show', '%s:%s' % (rev, MODCACHE_MANIFEST)))},
           'flags': {'CGO_ENABLED': '0', 'build': ['-trimpath', '-buildvcs=true'], 'ldflags': None, 'GOFLAGS': '-mod=readonly',
                     'GOPROXY': 'off', 'GOTOOLCHAIN': 'local', 'network': 'none'},
           'binaries': bins,
           'tools': tools,
           'guard': {'pin_sha256': pin, 'guard_source': GUARD_PY, 'guard_source_sha256': guard_sha,
                     'runner_source': RUNNER_PY, 'runner_pin_sha256': rpins[0],
                     'barrier_source': BARRIER_PY, 'barrier_sha256': barrier_sha,
                     'guardbridge_source_sha256': _sha_bytes(gb_src.encode()), 'compiled_ceilings': compiled,
                     'policy_ceilings': policy_ceilings(compiled), 'compiled_rules': rules,
                     'linked_by': sorted(n for n, b in bins.items() if b['links_guardbridge']),
                     'enforced_by': 'the Python guard_v5 process (runner.py launches it with RUNNER.json); linking guardbridge '
                                    'is not enforcement'},
           'evidence': {'portable_check_summary_sha256': sm['sha256']},
           'approval': None,
           'note': 'CANDIDATE only. Trusted only with a separate human GO (ADOPT_RELEASE, release_candidate_sha256) whose '
                   'independent rebuild reproduces these binary hashes.'}
    return common.stamp(rec)


def approval_problems(go, cand, cand_file_sha):
    """Problems with a human GO approving `cand` (empty = it approves exactly this candidate)."""
    why = []
    if not isinstance(go, dict):
        return ['the approval is not a JSON object']
    unf = _unfilled()(go)
    if unf:
        why.append('the GO still carries draft placeholders: %s' % ', '.join(unf))
    if go.get('schema') != GO_SCHEMA or go.get('approver_is_human') is not True:
        why.append('not a human go-record (%s, approver_is_human true)' % GO_SCHEMA)
    if not (isinstance(go.get('approved_by'), str) and go['approved_by'].strip() and isinstance(go.get('approved_at'), str)):
        why.append('approved_by / approved_at missing')
    elif go['approved_by'].strip() == cand.get('prepared_by'):
        why.append('the approver is the candidate preparer: approval must come from a separate party')
    d = go.get('decisions') if isinstance(go.get('decisions'), dict) else {}
    if d.get('decision') != 'ADOPT_RELEASE' or d.get('release_id') != cand.get('release_id'):
        why.append('the GO does not ADOPT_RELEASE this release_id')
    if d.get('release_candidate_sha256') != cand_file_sha:
        why.append('the GO names candidate %s, not this candidate file %s' % (str(d.get('release_candidate_sha256'))[:12], cand_file_sha[:12]))
    ir = d.get('independent_rebuild') if isinstance(d.get('independent_rebuild'), dict) else {}
    if ir.get('source_revision') != (cand.get('source') or {}).get('revision') or ir.get('source_tree') != (cand.get('source') or {}).get('tree'):
        why.append('the independent rebuild is not of the candidate source revision/tree')
    want = {n: b['sha256'] for n, b in (cand.get('binaries') or {}).items()}
    if ir.get('binaries') != want:
        why.append('the independent rebuild binary hashes differ from the candidate')
    if not (isinstance(ir.get('built_by'), str) and ir['built_by'].strip()) or ir.get('built_by', '').strip() == cand.get('prepared_by'):
        why.append('the independent rebuild must name its builder, a party other than the candidate preparer')
    return why


def _epoch(s):
    import calendar
    import time
    if not (isinstance(s, str) and ISO_Z.match(s)):
        raise ValueError('not YYYY-MM-DDTHH:MM:SSZ: %r' % (s,))
    return calendar.timegm(time.strptime(s, '%Y-%m-%dT%H:%M:%SZ'))


def _forbidden_keys(x, path='record'):
    out = []
    if isinstance(x, dict):
        for k, v in x.items():
            if k in LAB_FORBIDDEN_KEYS:
                out.append('%s.%s' % (path, k))
            out += _forbidden_keys(v, '%s.%s' % (path, k))
    elif isinstance(x, list):
        for i, v in enumerate(x):
            out += _forbidden_keys(v, '%s[%d]' % (path, i))
    return out


def lab_authorization_problems(rec, cand, cand_file_sha, environment, now):
    """Problems with a FACTORY_LAB single-operator authorization of `cand` (empty = it authorizes exactly this candidate for
    this cluster, now, in FACTORY mode only). Missing environment evidence is a problem: the cluster binding is mandatory."""
    if not isinstance(rec, dict):
        return ['the lab authorization is not a JSON object']
    why = []
    unf = _unfilled()(rec)
    if unf:
        why.append('the lab authorization still carries draft placeholders: %s' % ', '.join(unf))
    if rec.get('schema') != LAB_SCHEMA or rec.get('decision') != LAB_DECISION:
        why.append('not a %s %s record' % (LAB_SCHEMA, LAB_DECISION))
    if rec.get('assurance_profile') != ASSURANCE_FACTORY_LAB:
        why.append('assurance_profile must be %s' % ASSURANCE_FACTORY_LAB)
    if rec.get('operator_is_human') is not True or not (isinstance(rec.get('operator'), str) and rec['operator'].strip()):
        why.append('a named human operator is required (operator, operator_is_human true)')
    bad = _forbidden_keys(rec)
    if bad:
        why.append('a lab authorization must not assert a second party (%s): use the INDEPENDENT_REBUILD GO for that' % ', '.join(bad))
    if rec.get('allowed_modes') != LAB_ALLOWED_MODES:
        why.append('allowed_modes must be exactly %s (never QUALIFY or PRODUCTION)' % LAB_ALLOWED_MODES)
    if rec.get('reduced_assurance_acknowledgment') != LAB_ACK:
        why.append('the reduced-assurance acknowledgement is missing or not the exact text')
    r = rec.get('release') if isinstance(rec.get('release'), dict) else {}
    src = cand.get('source') or {}
    if r.get('release_id') != cand.get('release_id') or r.get('candidate_sha256') != cand_file_sha:
        why.append('the lab authorization names release %s / candidate %s, not %s / %s' % (
            r.get('release_id'), str(r.get('candidate_sha256'))[:12], cand.get('release_id'), cand_file_sha[:12]))
    if r.get('source_revision') != src.get('revision') or r.get('source_tree') != src.get('tree'):
        why.append('the lab authorization is not of the candidate source revision/tree')
    if r.get('binaries') != {n: b['sha256'] for n, b in (cand.get('binaries') or {}).items()}:
        why.append('the lab authorization binary hashes differ from the candidate')
    c = rec.get('cluster') if isinstance(rec.get('cluster'), dict) else {}
    if not (c.get('context') and c.get('kube_system_uid')):
        why.append('the lab authorization must name the cluster context and kube-system uid')
    elif not isinstance(environment, dict) or not common.verify_stamp(environment):
        why.append('no stamped environment record to check the authorized cluster against (fail closed)')
    elif (environment.get('context'), (environment.get('cluster') or {}).get('uid')) != (c['context'], c['kube_system_uid']):
        why.append('the environment is %s/%s, the lab authorization names %s/%s' % (
            environment.get('context'), (environment.get('cluster') or {}).get('uid'), c['context'], c['kube_system_uid']))
    try:
        t0, t1 = _epoch(rec.get('authorized_at')), _epoch(rec.get('expires_at'))
        if t1 <= t0:
            why.append('expires_at must be after authorized_at')
        elif not t0 <= now < t1:
            why.append('outside the validity period %s .. %s' % (rec['authorized_at'], rec['expires_at']))
    except ValueError as e:
        why.append('validity period: %s' % e)
    return why


def lab_draft(cand_path, environment, operator=None):
    """An UNFILLED FACTORY_LAB authorization draft for this candidate and cluster. Facts (release, binaries, cluster) are
    filled from verified records; every operator decision is a '<...>' placeholder, so the draft never verifies as is."""
    cand = common.read_json(cand_path)
    return {'schema': LAB_SCHEMA, 'decision': LAB_DECISION, 'assurance_profile': ASSURANCE_FACTORY_LAB,
            'operator': operator or '<your name: the single human operator>',
            'operator_is_human': '<replace with JSON true if you are that human>',
            'authorized_at': '<YYYY-MM-DDTHH:MM:SSZ, now, UTC>', 'expires_at': '<YYYY-MM-DDTHH:MM:SSZ, UTC, end of validity>',
            'allowed_modes': list(LAB_ALLOWED_MODES),
            'reduced_assurance_acknowledgment': '<replace with exactly: %s>' % LAB_ACK,
            'release': {'release_id': cand.get('release_id'), 'candidate_sha256': common.sha256_file(cand_path),
                        'source_revision': (cand.get('source') or {}).get('revision'),
                        'source_tree': (cand.get('source') or {}).get('tree'),
                        'binaries': {n: b['sha256'] for n, b in (cand.get('binaries') or {}).items()}},
            'cluster': {'context': (environment or {}).get('context'),
                        'kube_system_uid': ((environment or {}).get('cluster') or {}).get('uid')}}


def lab_authorize(cand_path, environment, operator, acknowledgment, expires_at, approved_root, now=None):
    """The single human operator's own act: writes the 0444 FACTORY_LAB authorization under <approved_root>/approved/.
    Refuses unless the acknowledgement is the exact text and the result verifies now. Returns its approved/... path."""
    import time
    now = int(now if now is not None else time.time())
    rec = lab_draft(cand_path, environment, operator)
    rec.update(operator_is_human=True, reduced_assurance_acknowledgment=acknowledgment,
               authorized_at=time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(now)), expires_at=expires_at)
    raw = _regular(cand_path)
    if raw is None:
        raise ProofRefused('no release candidate at %s' % cand_path)
    cand = json.loads(raw)
    if not (isinstance(cand, dict) and cand.get('schema') == CANDIDATE_SCHEMA and common.verify_stamp(cand)):
        raise ProofRefused('not a stamped %s record' % CANDIDATE_SCHEMA)
    why = lab_authorization_problems(rec, cand, _sha_bytes(raw), environment, now)
    if why:
        raise ProofRefused('lab authorization refused: %s' % '; '.join(why))
    rel = 'approved/LAB-RELEASE-%s-%s.json' % (re.sub(r'[^A-Za-z0-9._-]', '_', str(cand.get('release_id'))), rec['authorized_at'].replace(':', ''))
    os.makedirs(os.path.join(approved_root, 'approved'), exist_ok=True)
    common.write_once(os.path.join(approved_root, rel), rec)
    return rel


def _inside(path, root):
    path, root = os.path.realpath(path), os.path.realpath(root)
    return path == root or path.startswith(root.rstrip(os.sep) + os.sep)


def verify(candidate_path, approved_root=None, approval_rel=None, bin_dir=None, policy=None, environment=None, policy_store=None,
           assurance=ASSURANCE_INDEPENDENT, now=None):
    """Release verification evidence (odys.factory.v2.release-verification.v1). `verdict` is the RELEASE ARTIFACT verdict only.
    A policy, if given, is reported in its own block. It is VERIFIED only when safety_policy.live_admissible verifies its
    adoption for `environment` in `policy_store` and the compiled guard identities meet it. It never changes the artifact
    verdict and never makes execution safety VERIFIED.

    `assurance` is the profile the CALLING ROUTE requires (default INDEPENDENT_REBUILD: QUALIFY / PRODUCTION, unchanged).
    Only FACTORY_LAB also accepts a single-operator lab authorization, which must bind `environment`'s cluster."""
    import time
    checks = []
    now = int(now if now is not None else time.time())
    achieved = None

    def add(cid, status, detail, **data):
        checks.append(dict({'id': cid, 'status': status, 'detail': detail}, **data))

    if assurance not in ASSURANCE_PROFILES:
        add('assurance', 'FAILED', 'unknown release assurance profile %r (one of %s)' % (assurance, list(ASSURANCE_PROFILES)))

    raw = _regular(candidate_path) if candidate_path else None
    cand = None
    if raw is None:
        add('candidate', 'NOT_VERIFIED', 'no release candidate record')
    else:
        try:
            cand = json.loads(raw)
        except ValueError:
            cand = None
        cwhy = []
        if not isinstance(cand, dict) or cand.get('schema') != CANDIDATE_SCHEMA or cand.get('status') != 'CANDIDATE':
            cwhy.append('not a %s CANDIDATE record' % CANDIDATE_SCHEMA)
        elif not common.verify_stamp(cand):
            cwhy.append('candidate content_sha256 does not match (modified after derivation)')
        elif set(cand.get('binaries') or {}) != set(V2_EXECUTABLES) or not all(
                HEX64.match(str(b.get('sha256'))) for b in cand['binaries'].values()):
            cwhy.append('candidate does not list every V2 executable with a sha256')
        elif cand.get('approval') is not None:
            cwhy.append('a candidate carries no approval of its own')
        add('candidate', 'FAILED' if cwhy else 'VERIFIED', '; '.join(cwhy) or 'stamped CANDIDATE', sha256=_sha_bytes(raw))
        if cwhy:
            cand = None
    cand_sha = _sha_bytes(raw) if raw is not None else None

    if cand is None:
        add('approval', 'NOT_VERIFIED', 'no verifiable candidate to approve')
    elif not approved_root or not approval_rel:
        add('approval', 'NOT_VERIFIED', 'no human approval record given')
    else:
        path = os.path.join(approved_root, approval_rel)
        araw = _regular(path)
        awhy = []
        if not str(approval_rel).startswith('approved/') or not _inside(path, os.path.join(approved_root, 'approved')):
            awhy.append('the approval must live under <approved-root>/approved/')
        if araw is None:
            add('approval', 'NOT_VERIFIED', 'approval record %s missing' % path)
        else:
            if os.stat(path).st_mode & 0o222:
                awhy.append('the approval record is writable (must be read-only, 0444)')
            for other, label in ((bin_dir, 'binary'), (os.path.dirname(os.path.abspath(candidate_path)), 'candidate')):
                if other and _inside(path, other):
                    awhy.append('the approval sits inside the %s directory: an adjacent record is not independent' % label)
            try:
                arec = json.loads(araw)
            except ValueError:
                arec = None
                awhy.append('the approval is not JSON')
            kind = arec.get('schema') if isinstance(arec, dict) else None
            if arec is None:
                pass
            elif kind == LAB_SCHEMA:
                if assurance != ASSURANCE_FACTORY_LAB:
                    awhy.append('a FACTORY_LAB single-operator authorization never satisfies %s (QUALIFY / PRODUCTION need the '
                                'independent-rebuild GO)' % assurance)
                else:
                    awhy += lab_authorization_problems(arec, cand, cand_sha, environment, now)
                if not awhy:
                    achieved = ASSURANCE_FACTORY_LAB
            else:
                awhy += approval_problems(arec, cand, cand_sha)
                if not awhy:
                    achieved = ASSURANCE_INDEPENDENT
            add('approval', 'FAILED' if awhy else 'VERIFIED', '; '.join(awhy) or (
                'human GO approves exactly this candidate' if achieved == ASSURANCE_INDEPENDENT else
                'single-operator FACTORY_LAB authorization of exactly this candidate for this cluster (REDUCED assurance)'),
                sha256=_sha_bytes(araw), assurance=achieved)

    if cand is None:
        add('installed_executables', 'NOT_VERIFIED', 'no verifiable candidate')
    elif not bin_dir:
        add('installed_executables', 'NOT_VERIFIED', 'no installed binary directory given')
    else:
        bad, got = [], {}
        for name in V2_EXECUTABLES:
            b = _regular(os.path.join(bin_dir, name))
            got[name] = _sha_bytes(b) if b is not None else None
            if got[name] != cand['binaries'][name]['sha256']:
                bad.append('%s: %s != approved %s' % (name, (got[name] or 'MISSING/not a regular file')[:12],
                                                       cand['binaries'][name]['sha256'][:12]))
        add('installed_executables', 'FAILED' if bad else 'VERIFIED', '; '.join(bad) or 'every installed executable is the approved digest',
            installed=got)

    st = {c['status'] for c in checks}
    verdict = 'VERIFIED' if st == {'VERIFIED'} else ('FAILED' if 'FAILED' in st else 'NOT_VERIFIED')
    pol = None
    if policy is not None:
        pchecks = []
        try:
            why = safety_policy.live_admissible(policy, environment, policy_store) if environment is not None else [
                'no environment record given to verify the policy adoption against']
        except Exception as e:   # noqa: BLE001 - a verifier error never verifies
            why = ['the policy verifier raised %s: %s' % (type(e).__name__, e)]
        pchecks.append({'id': 'policy_adoption', 'status': 'FAILED' if why else 'VERIFIED',
                        'detail': '; '.join(why) or 'safety_policy.live_admissible: no reasons'})
        if cand is None:
            pchecks.append({'id': 'policy_compatibility', 'status': 'NOT_VERIFIED', 'detail': 'no verifiable candidate'})
        else:
            pw = policy_compatibility(cand, policy)
            pchecks.append({'id': 'policy_compatibility', 'status': 'FAILED' if pw else 'VERIFIED',
                            'detail': '; '.join(pw) or 'compiled guard pin and ceilings meet the policy (comparison only)'})
        ps = {c['status'] for c in pchecks}
        pol = {'status': 'VERIFIED' if ps == {'VERIFIED'} else ('FAILED' if 'FAILED' in ps else 'NOT_VERIFIED'), 'checks': pchecks}
    return {'schema': VERIFY_SCHEMA, 'verdict': verdict, 'claim': 'RELEASE_ARTIFACT', 'release_id': (cand or {}).get('release_id'),
            'candidate_sha256': cand_sha, 'checks': checks, 'policy': pol,
            'assurance': {'required': assurance, 'achieved': achieved if verdict == 'VERIFIED' else None,
                          'reduced': verdict == 'VERIFIED' and achieved == ASSURANCE_FACTORY_LAB,
                          'allowed_modes': list(LAB_ALLOWED_MODES) if achieved == ASSURANCE_FACTORY_LAB else ['FACTORY', 'QUALIFY']},
            'claims': {'source_constants': 'VERIFIED' if verdict == 'VERIFIED' else 'NOT_VERIFIED',
                       'compiled_binary_identity': verdict, 'effective_configuration': 'NOT_ASSESSED',
                       'actual_execution': 'NOT_EXECUTION_VERIFIED'},
            'execution_safety': 'NOT_VERIFIED',
            'limits': ['GO authenticity rests on custody of the approved root (no signature)',
                       'trusted roots: pinned golang image, verified module cache, git history',
                       'a hash checked here does not bind what is later exec\'d (P3C)',
                       'binaries that do not link guardbridge take guard thresholds from runtime configuration (P3B)']}


def policy_compatibility(cand, policy):
    """Problems between the compiled guard identities and a safety policy (comparison only: it does not verify that the
    policy is ADOPTED, and it says nothing about which thresholds a guard process actually runs with)."""
    why = []
    g = cand.get('guard') or {}
    L = (policy or {}).get('limits') or {}
    pin = ((L.get('guard') or {}).get('pin_sha256') or {}).get('value')
    if pin != g.get('pin_sha256'):
        why.append('policy guard.pin_sha256 %s != compiled GuardV5SHA256 %s' % (str(pin)[:12], str(g.get('pin_sha256'))[:12]))
    pc = (L.get('guard') or {}).get('ceilings') or {}
    for k, v in sorted((g.get('policy_ceilings') or {}).items()):
        lim = (pc.get(k) or {}).get('value')
        if not isinstance(lim, (int, float)) or isinstance(lim, bool):
            why.append('policy guard.ceilings.%s missing' % k)
        elif v > lim + 1e-9:
            why.append('compiled ceiling %s %.6g exceeds the policy %.6g (the runtime would enforce a looser limit)' % (k, v, lim))
    return why


def main(argv=None):
    ap = argparse.ArgumentParser(prog='release_proof')
    sub = ap.add_subparsers(dest='cmd', required=True)
    c = sub.add_parser('candidate')
    c.add_argument('work')
    c.add_argument('--release-id', required=True)
    c.add_argument('--prepared-by', required=True)
    c.add_argument('--out', required=True)
    v = sub.add_parser('verify')
    v.add_argument('candidate')
    v.add_argument('--approved-root')
    v.add_argument('--approval')
    v.add_argument('--bin-dir')
    v.add_argument('--policy')
    v.add_argument('--environment')
    v.add_argument('--policy-store')
    v.add_argument('--assurance', choices=ASSURANCE_PROFILES, default=ASSURANCE_INDEPENDENT,
                   help='profile the route requires (default INDEPENDENT_REBUILD; FACTORY_LAB needs --environment)')
    d = sub.add_parser('lab-draft', help='write an UNFILLED FACTORY_LAB authorization draft (never verifies as is)')
    d.add_argument('candidate')
    d.add_argument('--environment', required=True)
    d.add_argument('--out', required=True)
    la = sub.add_parser('lab-authorize', help='the single human operator authorizes a FACTORY_LAB release (writes 0444 record)')
    la.add_argument('candidate')
    la.add_argument('--environment', required=True, help='stamped environment.json of the disposable lab cluster')
    la.add_argument('--store', required=True, help='operator store root; the record goes under <store>/approved/')
    la.add_argument('--operator', required=True)
    la.add_argument('--expires-at', required=True, help='YYYY-MM-DDTHH:MM:SSZ (UTC)')
    la.add_argument('--acknowledge', required=True, help='exactly: %s' % LAB_ACK)
    la.add_argument('--i-am-the-human-operator', action='store_true', required=True)
    a = ap.parse_args(argv)
    if a.cmd == 'lab-draft':
        print(common.write_once(a.out, lab_draft(a.candidate, common.read_json(a.environment)), mode=0o644))
        return 0
    if a.cmd == 'lab-authorize':
        try:
            rel = lab_authorize(a.candidate, common.read_json(a.environment), a.operator, a.acknowledge, a.expires_at, a.store)
        except ProofRefused as e:
            print(json.dumps({'refused': str(e)}, indent=1))
            return 3
        print(json.dumps({'authorized': rel, 'assurance': ASSURANCE_FACTORY_LAB, 'allowed_modes': LAB_ALLOWED_MODES,
                          'use': '--release-assurance FACTORY_LAB --release-approval %s' % rel}, indent=1))
        return 0
    if a.cmd == 'candidate':
        try:
            rec = candidate(a.work, a.release_id, a.prepared_by)
        except ProofRefused as e:
            print(json.dumps({'refused': str(e)}, indent=1))
            return 3
        print(common.write_once(a.out, rec))
        return 0
    rep = verify(a.candidate, a.approved_root, a.approval, a.bin_dir, common.read_json(a.policy) if a.policy else None,
                 common.read_json(a.environment) if a.environment else None, a.policy_store, assurance=a.assurance)
    print(json.dumps(rep, indent=1, sort_keys=True))
    return 0 if rep['verdict'] == 'VERIFIED' else 3


if __name__ == '__main__':
    sys.exit(main())
