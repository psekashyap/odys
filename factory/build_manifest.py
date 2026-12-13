"""The build of this checkout (odys.factory.v2.build-manifest.v1): what `odys setup` built, and the check that the
executables a run stages are those bytes.

  build_manifest.py build [--home DIR] [--gomod DIR] [--no-image]   build the executables (and the runtime image) of THIS
                                                                    checkout into DIR/bin and write DIR/BUILD-MANIFEST.json
  build_manifest.py verify [--home DIR]                             re-hash the installed executables against the manifest
  build_manifest.py show [--home DIR]

The manifest is evidence, not an approval: it records the source revision (and whether the tree had local changes), the
Go toolchain, the content hash of every executable, the guard identities read from the source (guardbridge ceilings,
floors and live tick policy; the guard, runner and startup-barrier files and their hashes; the stage tools the executor
stages), and the runtime image ID. A run stages exactly the hashed executables (launch_prep) and the evidence of every
episode names the manifest it ran with. DIR defaults to $ODYS_BUILD_HOME, else ~/.local/state/odys/build.
"""
import argparse
import hashlib
import json
import os
import re
import stat
import shutil
import subprocess
import sys
import tempfile
import time

if __package__ in (None, ''):
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from factory import common  # noqa: E402
else:
    from . import common

SCHEMA = common.schema('build-manifest')
VERIFY_SCHEMA = common.schema('build-verification')
REPO = os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), '..'))
EXECUTABLES = ('arena-gate', 'arena-ctl', 'admit-tool', 'qualification-tool', 'episode-inspect', 'quiescence-eval', 'factory-target', 'stage-seal')
GUARDBRIDGE_GO = 'arena/internal/factory/guardbridge/guardbridge.go'
# The stage toolchain (formerly the Tool constants of arena/internal/factory/d9live/toolchain.go, parsed here): every
# stage tool the executor stages, by name, with its repository path. Their bytes are measured, never pinned (Rule 6).
STAGE_TOOLS = {
    'runner': 'tools/runner/runner.py',
    'guard': 'tools/guard/guard.py',
    'export_prom': 'tools/runner/export_prometheus.py',
    'driver_kafka': 'tools/drivers/kafka_qualification_driver.py',
    'driver_bad': 'tools/drivers/qualification_driver.py',
    'launch_episode': 'tools/runner/launch_episode.py',
}
GUARD_PY = 'tools/guard/guard.py'
RUNNER_PY = 'tools/runner/runner.py'
BARRIER_PY = 'factory/startup_barrier.py'
CEILING_KEYS = ('internal_http_rps_max', 'downstream_retry_rps_max', 'queue_depth_max', 'trace_max_spans',
                'trace_retained_fraction_max', 'cumulative_http_requests_max', 'ingress_rps_max')
MANIFEST = 'BUILD-MANIFEST.json'
ENV_HOME = 'ODYS_BUILD_HOME'
DEFAULT_HOME = '~/.local/state/odys/build'
DEFAULT_GOMOD = '~/factory-work/gomod-build'
ENV_GOMOD = 'ODYS_GOMOD'                # the module cache directory, when the default is not where it lives
HEX64 = re.compile(r'^[0-9a-f]{64}$')
GOARCH = {'x86_64': 'amd64', 'amd64': 'amd64', 'aarch64': 'arm64', 'arm64': 'arm64'}
ELF_MACHINE = {62: 'amd64', 183: 'arm64'}


class BuildRefused(RuntimeError):
    pass


def home(path=None, env=None):
    env = os.environ if env is None else env
    return os.path.abspath(os.path.expanduser(path or env.get(ENV_HOME) or DEFAULT_HOME))


def paths(build_home=None):
    h = home(build_home)
    return {'home': h, 'manifest': os.path.join(h, MANIFEST), 'bin': os.path.join(h, 'bin')}


def release(build_home=None):
    """The `release` input of a run: {manifest_path, bin_dir} of the build home."""
    p = paths(build_home)
    return {'manifest_path': p['manifest'], 'bin_dir': p['bin']}


def sha_bytes(b):
    return hashlib.sha256(b).hexdigest()


def regular(path):
    """Bytes of a regular, non-symlink file, or None."""
    try:
        st = os.lstat(path)
    except OSError:
        return None
    if not stat.S_ISREG(st.st_mode):
        return None
    with open(path, 'rb') as f:
        return f.read()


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


def parse_guardbridge(src):
    """Ceilings from guardbridge.go source text. Exactly one Ceilings block, exact key set."""
    blocks = re.findall(r'^var Ceilings = map\[string\]float64\{\n(.*?)\n\}\s*$', src, re.M | re.S)
    if len(blocks) != 1:
        raise BuildRefused('guardbridge.go: expected exactly one `var Ceilings = map[string]float64{...}` block, found %d' % len(blocks))
    ceil = {}
    for line in blocks[0].splitlines():
        line = line.strip()
        if not line:
            continue
        m = re.match(r'^"([a-z_]+)":\s*([0-9]+(?:\.[0-9]+)?),$', line)
        if not m or m.group(1) in ceil:
            raise BuildRefused('guardbridge.go Ceilings: unparseable or duplicate line %r' % line)
        ceil[m.group(1)] = float(m.group(2))
    if set(ceil) != set(CEILING_KEYS):
        raise BuildRefused('guardbridge.go Ceilings keys %s != expected %s' % (sorted(ceil), sorted(CEILING_KEYS)))
    return ceil


def parse_guard_rules(src):
    """MinFloors, OperationalKeys and the live tick policy (LiveIntervalS, LiveConsecutive) from guardbridge.go source text."""
    def one(pattern, what):
        m = re.findall(pattern, src, re.M)
        if len(m) != 1:
            raise BuildRefused('guardbridge.go: expected exactly one %s, found %d' % (what, len(m)))
        return m[0]
    floors = {}
    for k, v in re.findall(r'"([a-z_]+)":\s*([0-9]+(?:\.[0-9]+)?)',
                           one(r'^\s*MinFloors\s*=\s*map\[string\]float64\{([^}]*)\}\s*$', 'MinFloors map')):
        if k in floors:
            raise BuildRefused('guardbridge.go MinFloors: duplicate %s' % k)
        floors[k] = float(v)
    if set(floors) != {'disk_floor_gib', 'mem_available_floor_gib'}:
        raise BuildRefused('guardbridge.go MinFloors keys %s' % sorted(floors))
    ops = re.findall(r'"([a-z_]+)"', one(r'^\s*OperationalKeys\s*=\s*\[\]string\{([^}]*)\}\s*$', 'OperationalKeys list'))
    if len(set(ops)) != len(ops) or set(ops) != {'wall_clock_s', 'startup_timeout_s', 'abort_wait_s', 'cleanup_wait_s', 'teardown_timeout_s'}:
        raise BuildRefused('guardbridge.go OperationalKeys %s' % ops)
    return {'min_floors': floors, 'operational_keys': sorted(ops),
            'live_interval_s': int(one(r'^\s*LiveIntervalS\s*=\s*([0-9]+)\s*$', 'LiveIntervalS')),
            'live_consecutive': int(one(r'^\s*LiveConsecutive\s*=\s*([0-9]+)\s*$', 'LiveConsecutive'))}




def policy_ceilings(compiled):
    """guardbridge ceilings in safety-policy terms (guard.ceilings.*); trace = max spans x retained fraction."""
    return {'ingress': compiled['ingress_rps_max'], 'internal': compiled['internal_http_rps_max'],
            'retry': compiled['downstream_retry_rps_max'], 'cumulative': compiled['cumulative_http_requests_max'],
            'trace': compiled['trace_max_spans'] * compiled['trace_retained_fraction_max'], 'queue': compiled['queue_depth_max']}


def _read(repo, rel):
    b = regular(os.path.join(repo, rel))
    if b is None:
        raise BuildRefused('%s is missing from the checkout' % rel)
    return b


def checkout_guard_sha(repo=REPO):
    """The measured sha256 of the guard of this checkout (GUARD_PY). The guard is measured and recorded, never pinned in
    source: guardbridge.Evaluate takes the measured sha256 of the guard that ran."""
    return sha_bytes(_read(repo, GUARD_PY))


def guard_identity(repo=REPO):
    """The guard identities of the checkout: compiled limits parsed from guardbridge.go, the guard/runner/barrier files and
    every stage tool with its content hash."""
    gb = _read(repo, GUARDBRIDGE_GO).decode()
    compiled = parse_guardbridge(gb)
    rules = parse_guard_rules(gb)
    tools = {}
    for name, rel in sorted(STAGE_TOOLS.items()):
        tools[name] = {'source': rel, 'sha256': sha_bytes(_read(repo, rel))}
    guard_sha = sha_bytes(_read(repo, GUARD_PY))
    return tools, {'guard_source': GUARD_PY, 'guard_source_sha256': guard_sha, 'pin_sha256': guard_sha,
                   'runner_source': RUNNER_PY, 'runner_sha256': sha_bytes(_read(repo, RUNNER_PY)),
                   'barrier_source': BARRIER_PY, 'barrier_sha256': sha_bytes(_read(repo, BARRIER_PY)),
                   'guardbridge_source_sha256': sha_bytes(gb.encode()), 'compiled_ceilings': compiled,
                   'policy_ceilings': policy_ceilings(compiled), 'compiled_rules': rules,
                   'enforced_by': 'the Python guard_v5 process (runner.py launches it with RUNNER.json)'}


def _run(argv, cwd=None, env=None, timeout=1800):
    p = subprocess.run(argv, cwd=cwd, env=env, capture_output=True, text=True, timeout=timeout)
    return p.returncode, p.stdout, p.stderr


def source_identity(repo=REPO, run=_run):
    rc, rev, _ = run(['git', '-C', repo, 'rev-parse', 'HEAD'], timeout=60)
    rev = rev.strip()
    if rc != 0 or not re.match(r'^[0-9a-f]{40}$', rev):
        raise BuildRefused('cannot read the checkout revision (git rev-parse HEAD)')
    rc, st, _ = run(['git', '-C', repo, 'status', '--porcelain', '--untracked-files=no'], timeout=60)
    return {'revision': rev, 'modified': rc != 0 or bool(st.strip())}


def vcs_build_root(repo, src, run=_run, log=print):
    """(directory to build the arena executables in, temporary directory to remove or None). Go stamps vcs.revision and
    vcs.modified into an executable only when the module sits in a checkout whose .git is a DIRECTORY; in a git worktree
    (.git is a file) it stamps nothing, and preflight's docker_image_provenance then refuses every episode ('the executable
    build identity is modified or unavailable'). So a clean worktree is built from a temporary `git clone --shared` of its
    recorded HEAD (the same committed bytes, a real .git directory, removed after the build). A modified checkout is built
    in place: its executables say what they are and preflight refuses them, as it should."""
    arena = os.path.join(repo, 'arena')
    if os.path.isdir(os.path.join(repo, '.git')) or src['modified']:
        return arena, None
    tmp = tempfile.mkdtemp(prefix='odys-build-src-')
    clone = os.path.join(tmp, 'src')
    for argv in (['git', 'clone', '-q', '--shared', '--no-checkout', repo, clone],
                 ['git', '-C', clone, 'checkout', '-q', '--detach', src['revision']]):
        rc, out, err = run(argv, timeout=600)
        if rc != 0:
            shutil.rmtree(tmp, ignore_errors=True)
            raise BuildRefused('%s failed: %s' % (' '.join(argv[:3]), (err or out).strip()[-300:]))
    log('building from a clean clone of %s (a git worktree: Go stamps no VCS identity there)' % src['revision'][:12])
    return os.path.join(clone, 'arena'), tmp


def build(build_home=None, gomod=None, repo=REPO, run=_run, image=True, image_build=None, log=print):
    """Build every executable of EXECUTABLES (CGO_ENABLED=0 -trimpath, offline with the module cache `gomod`) into
    <home>/bin, optionally the runtime image (lab_env.image_build), and write <home>/BUILD-MANIFEST.json. Returns it."""
    p = paths(build_home)
    gomod = os.path.abspath(os.path.expanduser(gomod or os.environ.get(ENV_GOMOD) or DEFAULT_GOMOD))
    src = source_identity(repo, run)
    tools, guard = guard_identity(repo)
    os.makedirs(p['bin'], mode=0o755, exist_ok=True)
    env = dict(os.environ, CGO_ENABLED='0', GOFLAGS='-mod=mod', GOTOOLCHAIN='local', GOMODCACHE=gomod)
    arena = os.path.join(repo, 'arena')
    if not os.path.isdir(gomod):
        # Fetch the build closure of ./cmd/... only: that is what tools/build/MODCACHE-MANIFEST.sha256 pins and what the
        # runtime image build verifies. `go mod download` also fetches test-only modules (testify, go-internal, ...), and
        # the extra files make the cache fail that check (MODCACHE_MISMATCH).
        log('downloading the arena module cache into %s' % gomod)
        rc, out, err = run(['go', 'list', '-deps', './cmd/...'], cwd=arena, env=env)
        if rc != 0:
            raise BuildRefused('go list -deps ./cmd/... (module download) failed: %s' % (err or out).strip()[-400:])
    env['GOPROXY'] = 'off'
    rc, gov, err = run(['go', 'env', 'GOVERSION', 'GOOS', 'GOARCH'], cwd=arena, env=env, timeout=60)
    if rc != 0 or len(gov.split()) != 3:
        raise BuildRefused('go env failed: %s' % err.strip()[:300])
    go_version, goos, goarch = gov.split()
    bins = {}
    where, tmp = vcs_build_root(repo, src, run, log)
    try:
        for name in EXECUTABLES:
            out = os.path.join(p['bin'], name)
            log('building %s' % name)
            rc, so, se = run(['go', 'build', '-trimpath', '-o', out, './cmd/' + name], cwd=where, env=env)
            if rc != 0:
                raise BuildRefused('go build ./cmd/%s failed: %s' % (name, (se or so).strip()[-600:]))
            b = regular(out)
            if b is None:
                raise BuildRefused('go build wrote no regular file %s' % out)
            bins[name] = {'sha256': sha_bytes(b), 'size': len(b)}
    finally:
        if tmp:
            shutil.rmtree(tmp, ignore_errors=True)
    img = None
    if image:
        from . import lab_env
        log('building the runtime image %s (offline)' % lab_env.RUNTIME_REPOSITORY)
        r = (image_build or lab_env.image_build)(gomod, repo=repo)
        img = {'repository': lab_env.RUNTIME_REPOSITORY, 'image_id': r['image_id'], 'tag': r['tag'], 'revision': r['revision']}
    rec = common.stamp({'schema': SCHEMA, 'build_id': '%s-%s' % (src['revision'][:12], time.strftime('%Y%m%dT%H%M%SZ', time.gmtime())),
                        'built_at': common.utcnow(), 'source': src,
                        'toolchain': {'go_version': go_version, 'goos': goos, 'goarch': goarch,
                                      'flags': {'CGO_ENABLED': '0', 'build': ['-trimpath'], 'GOPROXY': 'off'}},
                        'binaries': bins, 'tools': tools, 'guard': guard, 'runtime_image': img})
    tmp = p['manifest'] + '.tmp'
    with open(tmp, 'w') as f:
        json.dump(rec, f, indent=1, sort_keys=True)
    os.replace(tmp, p['manifest'])
    return rec


def load(manifest_path):
    """A stamped manifest record, or raises BuildRefused."""
    raw = regular(manifest_path) if manifest_path else None
    if raw is None:
        raise BuildRefused('no build manifest at %s (run `./odys setup`)' % manifest_path)
    try:
        rec = json.loads(raw)
    except ValueError:
        raise BuildRefused('build manifest %s is not JSON' % manifest_path)
    if not isinstance(rec, dict) or rec.get('schema') != SCHEMA or not common.verify_stamp(rec):
        raise BuildRefused('%s is not a stamped %s record' % (manifest_path, SCHEMA))
    if set(rec.get('binaries') or {}) != set(EXECUTABLES) or not all(
            HEX64.match(str(b.get('sha256'))) for b in rec['binaries'].values()):
        raise BuildRefused('build manifest %s does not list every executable with a sha256' % manifest_path)
    return rec


def verify(manifest_path, bin_dir=None):
    """Build verification evidence: VERIFIED when the manifest is a stamped record and every executable in `bin_dir` hashes
    to it. A missing manifest or directory gives NOT_VERIFIED; anything else that does not hold gives FAILED."""
    checks = []
    raw = regular(manifest_path) if manifest_path else None
    man = None
    if raw is None:
        checks.append({'id': 'manifest', 'status': 'NOT_VERIFIED', 'detail': 'no build manifest (run `./odys setup`)'})
    else:
        try:
            man = load(manifest_path)
            checks.append({'id': 'manifest', 'status': 'VERIFIED', 'detail': 'stamped build manifest', 'sha256': sha_bytes(raw)})
        except BuildRefused as e:
            checks.append({'id': 'manifest', 'status': 'FAILED', 'detail': str(e), 'sha256': sha_bytes(raw)})
    if man is None:
        checks.append({'id': 'installed_executables', 'status': 'NOT_VERIFIED', 'detail': 'no verifiable manifest'})
    elif not bin_dir:
        checks.append({'id': 'installed_executables', 'status': 'NOT_VERIFIED', 'detail': 'no binary directory given'})
    else:
        bad, got = [], {}
        for name in EXECUTABLES:
            b = regular(os.path.join(bin_dir, name))
            got[name] = sha_bytes(b) if b is not None else None
            if got[name] != man['binaries'][name]['sha256']:
                bad.append('%s: %s != built %s' % (name, (got[name] or 'MISSING/not a regular file')[:12],
                                                  man['binaries'][name]['sha256'][:12]))
        checks.append({'id': 'installed_executables', 'status': 'FAILED' if bad else 'VERIFIED',
                       'detail': '; '.join(bad) or 'every installed executable is the built digest', 'installed': got})
    st = {c['status'] for c in checks}
    verdict = 'VERIFIED' if st == {'VERIFIED'} else ('FAILED' if 'FAILED' in st else 'NOT_VERIFIED')
    return {'schema': VERIFY_SCHEMA, 'verdict': verdict, 'build_id': (man or {}).get('build_id'),
            'manifest_sha256': sha_bytes(raw) if raw is not None else None, 'checks': checks}


def policy_compatibility(manifest, policy):
    """Problems between the compiled guard ceilings and a safety policy. The executor enforces its compiled ceilings, so a
    policy ceiling below a compiled one is refused: the runtime would enforce a looser limit than the policy states."""
    why = []
    L = (policy or {}).get('limits') or {}
    pc = (L.get('guard') or {}).get('ceilings') or {}
    for k, v in sorted(((manifest.get('guard') or {}).get('policy_ceilings') or {}).items()):
        lim = (pc.get(k) or {}).get('value')
        if not isinstance(lim, (int, float)) or isinstance(lim, bool):
            why.append('policy guard.ceilings.%s missing' % k)
        elif v > lim + 1e-9:
            why.append('compiled ceiling %s %.6g exceeds the policy %.6g (the runtime would enforce a looser limit)' % (k, v, lim))
    return why


def main(argv=None):
    ap = argparse.ArgumentParser(prog='build_manifest', description='build this checkout and record what was built')
    sub = ap.add_subparsers(dest='cmd', required=True)
    b = sub.add_parser('build')
    b.add_argument('--home', help='build home (default $%s, else %s)' % (ENV_HOME, DEFAULT_HOME))
    b.add_argument('--gomod', help='Go module cache directory (default $%s, else %s)' % (ENV_GOMOD, DEFAULT_GOMOD))
    b.add_argument('--no-image', action='store_true', help='build the executables only, not the runtime image')
    for n in ('verify', 'show'):
        sub.add_parser(n).add_argument('--home')
    a = ap.parse_args(argv)
    try:
        if a.cmd == 'build':
            rec = build(a.home, a.gomod, image=not a.no_image)
            print('build %s: %d executables%s; manifest %s' % (rec['build_id'], len(rec['binaries']),
                  ', runtime image %s' % rec['runtime_image']['image_id'][:19] if rec['runtime_image'] else '',
                  paths(a.home)['manifest']))
            return 0
        p = paths(a.home)
        if a.cmd == 'show':
            print(json.dumps(load(p['manifest']), indent=1, sort_keys=True))
            return 0
        rep = verify(p['manifest'], p['bin'])
        print(json.dumps(rep, indent=1, sort_keys=True))
        return 0 if rep['verdict'] == 'VERIFIED' else 3
    except BuildRefused as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3
    except Exception as e:   # noqa: BLE001 - lab_env.LabRefused from the image build
        if type(e).__name__ == 'LabRefused':
            print('REFUSED: %s' % e, file=sys.stderr)
            return 3
        raise


if __name__ == '__main__':
    sys.exit(main())
