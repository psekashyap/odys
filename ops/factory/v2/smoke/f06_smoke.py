"""FACTORY-V2 F06 smoke driver: ONE fault-only F-BAD-DEPLOY episode with no executor remediation (the Python connector is the
only executor; the episode recovers by experiment restoration), outside the V1 production supervisor, in the Day 8/D9 stage form (runner.py + guard v4 + launch_v2.py + the qual driver v6), so the guard
ledgers, receipt bundle, launcher admission, seals, Prometheus export, DQ v4 and Q01 run exactly as in production.

  f06_smoke.py plan      --seed N [--dry-run] [identity overrides]   choose target (factory-target), write targets + Gate-A configs
  f06_smoke.py preflight [--plan DIR | --seed N]                     single-writer + host + image + identity checks (read-only)
  f06_smoke.py run       --dry-run (--plan DIR | --seed N)           print every command, env var and file of the smoke
  f06_smoke.py run       --live --authorization FILE --plan DIR      (gated; never invoked by its author)
  f06_smoke.py stop      [--dry-run] [--reason TEXT]                 write ~/day9-ops/factory-v2/STOP; print the safe interrupt
  f06_smoke.py import    --plan DIR [--store DIR] [--dry-run]        V2-store measurement of the finished smoke (v1_import-style)

All state lives under ~/day9-ops/factory-v2/smoke/<smoke-id>/. Nothing here writes under ~/day9-ops/nine-family-v1 or
~/day9-live-roots: the sealed V1 slot lr-d4-p14/P000002 is read (only) as the configuration template. The only Kubernetes
writers are the pinned stage tools' children (arena-ctl/arena-gate, under runner.py and guard v4); this driver itself makes
read-only kubectl/docker calls (preflight) and starts runner.py.
"""
import argparse
import copy
import datetime
import fcntl
import hashlib
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import time

H = os.path.expanduser('~')
HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2 import seeds  # noqa: E402
REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(HERE))))
V2_ROOT = os.path.join(H, 'day9-ops', 'factory-v2')
SMOKE_ROOT = os.path.join(V2_ROOT, 'smoke')
V2_STOP = os.path.join(V2_ROOT, 'STOP')
V2_LOCK = os.path.join(V2_ROOT, 'WRITER.lock')
V1_LOCK = os.path.join(H, 'day9-ops', 'nine-family-v1', 'LOCAL-RESEARCH-V1', 'factory', 'WRITER.lock')
PROTECTED = (os.path.join(H, 'day9-ops', 'nine-family-v1'), os.path.join(H, 'day9-live-roots'))
TEMPLATE = os.path.join(H, 'day9-live-roots', 'LOCAL-RESEARCH-V1', 'lr-d4-p14', 'episodes', 'P000002')
V1_APPROVED = os.path.join(H, 'day9-ops', 'nine-family-v1', 'LOCAL-RESEARCH-V1', 'approved')
AUTHORITY = os.path.join(V1_APPROVED, 'factory', 'FACTORY-PV1-PROD-S05-C12', 'authority', 'lr-d4-p14.BAD_DEPLOY.LOW.json')
AUTHORITY_SHA = 'dce9ecf618813ed151c986fdbe56360c6f8cb5a33148560321a914bd99a15bda'
Q01_TOLERANCES = os.path.join(V1_APPROVED, 'C12', 'Q01-V2-TOLERANCES.json')
Q01_TOLERANCES_SHA = 'ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b'
C12_BAD_DEPLOY = os.path.join(H, 'day9-ops', 'nine-family-v1', 'build', '970428482ea6', 'bad-deploy')
RELEASE_ROOT = os.path.join(V2_ROOT, 'release')
DEFAULT_RELEASE = '2244f550623d'
# M1: every V2 controller binary and planning tool is the release copy (out-a/bin), verified against out-a/SHA256-bin.txt.
SEED_DOMAIN = (1901000000, 1919000000)  # operator-approved, half-open
SLOT = 'S000001'
FAMILY, ACTUATOR, SCENARIO = 'BAD_DEPLOY', 'F-BAD-DEPLOY', 'E2'
CLASSIFICATION = 'FACTORY-V2 SMOKE (outside the V1 production supervisor; not an H27 approval)'
KUBE_CONTEXT = 'kind-arena-day9'
KUBECTL = '/usr/local/bin/kubectl'
PYTHON = '/usr/bin/python3'
NODES = ['arena-day9-control-plane', 'arena-day9-worker', 'arena-day9-worker2']
SYSTEM_NS = ['default', 'kube-system', 'kube-public', 'kube-node-lease', 'arena-observability', 'local-path-storage']
WORLD_NS = re.compile(r'^arena-(d6|ep)-')
ARENA_PROCS = ('arena-gate', 'arena-ctl', 'arena-factory-production')
UNIT_PATTERNS = ('lr-*', 'arena-factory-*')
GATE_A_GAP_S = 125  # production: GATE_A_VERDICT -> EPISODE_START >= 120 s (Q01 min_gate_a_gap_seconds) + 5 s GateAGapMargin
GATE_A_GAP_MAX_S = 1800  # V2 smoke rule: the episode never starts more than 30 min after its Gate-A verdict (refused otherwise)
MEM_FLOOR_GIB = 50  # V1 HOST_GATE_DEFAULTS mem_available_min_gib (contract re-review r2 B-2): tighten-only, configurable upward only
V1_STOP_PATHS = (os.path.join(H, 'day9-ops', 'nine-family-v1', 'STOP'), os.path.join(H, 'day9-ops', 'nine-family-v1', 'LOCAL-RESEARCH-V1', 'STOP'))
V1_STOP_GLOB = os.path.join(H, 'day9-live-roots', 'LOCAL-RESEARCH-V1', '*', 'control', 'STOP')
POLL_S = 5
GUARD_INGRESS_MAX_MILLI = 3000  # guardbridge.Ceilings ingress_rps_max 3.0 (frozen; M1 traffic-ceiling rule)
MAX_CANDIDATES = 16  # candidates c = 0..15 of the partition (an ineligible or forbidden world advances c, recorded)
SEED_GRANT = 'v2-smoke-f06-1'  # the smoke's seed grant: one seed (max_for_grant 1)
STEP_TIMEOUT_S = {'gate_a': 4196, 'episode': 3599, 'export': 300, 'seal': 300, 'inspect': 300, 'dq': 900, 'q01': 300}
# After the one SIGINT: runner.py's own unwind bound (abort_wait_s + 120, as d9live's grace); then the guard's cleanup bound.
RUNNER_TEARDOWN_S = 600 + 120
GUARD_BOUND_S = 2 * 600 + 600 + 120
SHORT_TEARDOWN_S = 60
AUTH_SCHEMA = 'arena.v2.smoke-f06.authorization.v1'
PLAN_SCHEMA = 'arena.v2.smoke-f06.plan.v1'
# F06 expects no executor remediation: the Python connector is the only executor, and the episode recovers by experiment
# restoration alone. REMEDIATION_ENV is then always set and empty, so an inherited value never reaches a stage.
# The family cases (families/base.py) rebind EXECUTOR_REMEDIATION to True: they still expect the in-episode executor and its
# R-REM-1 check.
EXECUTOR_REMEDIATION = False
REMEDIATION_ENV = 'ARENA_FACTORY_AUTO_REMEDIATION'

# The stage toolchain: the unchanged Day 8 tools, pinned exactly as d9live.ToolPins / guardbridge / externaldq v4.
TOOLCHAIN = {
    'runner': ('day8eng/regress/cp-prep/tools/runner.py', 'deb231489902b1950c42ec8ac5a1a6e9fb324407e8b3a17f565680bb7f6413ef'),
    'guard': ('day8eng/c4-commander/guard_v4_def010.py', 'bdaf7c99ef3580ee55430c0d5fab3f59ed567b5fcb6d14a9c54ce07ad1ea0102'),
    'launch_v2': ('day8eng/regress/cp-prep/tools/launch_v2.py', '1e9551e8fd5984d19f0835b608fa549e28ed37fe438f307db540cccede6d4c8b'),
    'driver_bad': ('day8eng/def010/qual_driver_v6_def010.py', '0472992b3118bc521f6e09176a0bf47629c62a769945b35b2a0cfd7d9e1755b9'),
    'export_prom': ('day8eng/regress/cp-prep/tools/export_prom_v3.py', '559425075ab1a49ad63e04cd3a44863d56f904039005facdc9d5b9ab5efea377'),
    'dq_v4': ('tools/day9/dq4/stage_evidence_dq_v4.py', '982973ef58ae813399bf53afba72e8d4787685dcdd3806856e5faa7812bdee4b'),
    'eligibility_v4': ('tools/day9/dq4/c4_training_eligibility_v4.py', '9003b82c372aa707df9e5decdfa06e842bdee73ec7d09af4b775fb5d7be1d61e'),
    'corpus_v4': ('tools/day9/dq4/c4_corpus_build_v4.py', '353053e424c081e45dec48f5f737c23a3451e9ae2072313c8341c7ba42bcbd6b'),
}
# The bound post-run checks (FO-1 r2 / V2-SC-1 conformance), copied into the smoke's toolchain and pinned in the plan.
CHECK_TOOLS = {
    'freshness': 'ops/factory/admission/lr_scrape_freshness.py',
    'freshness_policy': 'ops/factory/records/FRESHNESS-POLICY-V1.json',
    'trace_check': 'ops/factory/preflight/lr_trace_check.py',
    # run only under EXECUTOR_REMEDIATION (the family cases)
    'remediation_check': 'ops/factory/v2/remediation_check.py',
}
# contract re-review r2 M-r2-3: the reviewed bytes of the post-run checks (freshness/trace = installed V1 LR/tools bytes)
CHECK_TOOL_PINS = {
    'freshness': 'f83193fe5e15dc9967c8e04e01ae6750bf2f96e28f02d304cca5758218e076df',
    'trace_check': '218f2d7a92e86ddc45bb435cd43de6243afc4281115d556a35aaf05019961554',
    'remediation_check': '05030e7f95a4598c304c0308b8efba03402627cdc6763358c6afaabe95a908a4',
}
# V1 HOST_GATE_DEFAULTS (installed arena_factory.py): the V2 host gate is at least this, tighten-only
HOST_GATE = {'mem_available_min_gib': 50, 'balloon_kb_max': 0, 'nodes_ready': 3, 'disk_free_min_gib': 50}
PROTECTED_REPOS = (os.path.join(H, 'autonomous-historical-lab-vm-2'), os.path.join(H, 'autonomous-historical-lab-vm-1'))
FRESHNESS_POLICY = 'FRESHNESS-POLICY-V1'
FRESHNESS_POLICY_SHA = '3bc1eeb3e2b9c77a2871b4d4397ef313f1f55c57bb51b0cce28f2b2da8e5b6dd'
# remediation.CatalogueDigest() of the release (sha256 of the compact JSON {version, entries}); used only under
# EXECUTOR_REMEDIATION (the family cases rebind it to their catalogue).
REMEDIATION_CATALOGUE_DIGEST = 'fe5f7fc3602a47288f9b302806550ced88cc6c000ba7a1b2eafcb85f38102aba'
FO_LABELS = {'episode_shape': 'FAULT_ONLY', 'mode_comparable': False, 'paired_training_eligible': False, 'dataset_role': 'FAULT_ONLY_EVALUATION'}
# V2 controller binaries (one build of the V2 branch; all must carry the same clean vcs revision).
V2_BINARIES = ('arena-gate', 'arena-ctl', 'admit-tool', 'gatea-tool', 'episode-inspect', 'quiescence-eval')
PLAN_TOOLS = ('factory-target', 'stage-seal')
RUN_DIRS = ('world-artifacts', 'journal', 'logs', 'proof', 'archive', 'dataset', 'telemetry')


class Refused(Exception):
    pass


# ---------------------------------------------------------------- small helpers

def sha_bytes(b):
    return hashlib.sha256(b).hexdigest()


def sha_file(p):
    with open(p, 'rb') as f:
        return sha_bytes(f.read())


def enc(obj):
    """The stage records' encoding (sorted keys, 2-space indent, trailing newline), as d9live encodeJSON."""
    return (json.dumps(obj, indent=2, sort_keys=True, ensure_ascii=False) + '\n').encode()


def now_iso():
    return datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


def read_bytes(p):
    with open(p, 'rb') as f:
        return f.read()


def load(p):
    with open(p) as f:
        return json.load(f)


def under(path, root):
    path, root = os.path.realpath(path), os.path.realpath(root)
    return path == root or path.startswith(root + os.sep)


def guard_write_path(path):
    """Every file this driver writes is under ~/day9-ops/factory-v2 and never under a V1 root."""
    if not under(path, V2_ROOT) or any(under(path, p) for p in PROTECTED):
        raise Refused('refusing to write %s (outside %s or inside a protected V1 root)' % (path, V2_ROOT))


def check_seed(seed):
    if not isinstance(seed, int) or not (SEED_DOMAIN[0] <= seed < SEED_DOMAIN[1]):
        raise Refused('seed %r is outside the operator-approved domain [%d, %d)' % (seed, SEED_DOMAIN[0], SEED_DOMAIN[1]))
    return seed


def smoke_ids(case, seed, generator_sha):
    """Deterministic, V2-scoped identities derived from the ledger case id (lr-d4-fo-pNN), the derived seed and the release
    revision (never a V1 campaign key): the smoke id (= the case id), the episode and the Gate-A world episode IDs."""
    def h(kind):
        return 'ep-' + sha_bytes(('arena.v2.smoke.f06|%s|%s|%d|%s' % (kind, case, seed, generator_sha)).encode())[:20]
    return case, h('episode'), h('gate-a')


def flatten(o, prefix=''):
    out = {}
    if isinstance(o, dict):
        for k, v in o.items():
            out.update(flatten(v, '%s.%s' % (prefix, k) if prefix else k))
    elif isinstance(o, list) and o and all(not isinstance(x, (dict, list)) for x in o):
        out[prefix] = o
    elif isinstance(o, list):
        for i, v in enumerate(o):
            out.update(flatten(v, '%s[%d]' % (prefix, i)))
    else:
        out[prefix] = o
    return out


def changed_fields(name, old, new):
    a, b = flatten(old), flatten(new)
    rows = []
    for k in sorted(set(a) | set(b)):
        if a.get(k, '<absent>') != b.get(k, '<absent>'):
            rows.append({'file': name, 'field': k, 'v1': a.get(k, '<absent>'), 'v2': b.get(k, '<absent>')})
    return rows


# ---------------------------------------------------------------- Go build info (no Go toolchain on the host)

def _uvarint(b, i):
    x = s = 0
    while True:
        c = b[i]
        i += 1
        x |= (c & 0x7f) << s
        if c < 0x80:
            return x, i
        s += 7


def go_build_info(path):
    """The Go version and vcs settings of a binary (runtime/debug.BuildInfo as `go version -m` prints it).

    Go >= 1.18 inline format: 16-byte magic '\\xff Go buildinf:', ptr size, flags (bit 1: inline strings), padding to 32,
    then two uvarint-length-prefixed strings: the Go version and the module info."""
    with open(path, 'rb') as f:
        raw = f.read()
    i = raw.find(b'\xff Go buildinf:')
    if i < 0 or not raw[i + 15] & 0x2:
        return {}
    j = i + 32
    n, j = _uvarint(raw, j)
    version = raw[j:j + n].decode()
    j += n
    n, j = _uvarint(raw, j)
    mod = raw[j:j + n].decode(errors='replace')
    out = {'go_version': version}
    for line in mod.splitlines():
        parts = line.split('\t')
        if len(parts) == 2 and parts[0] == 'build' and '=' in parts[1]:
            k, v = parts[1].split('=', 1)
            if k in ('vcs.revision', 'vcs.modified', 'vcs.time', 'vcs'):
                out[k] = v
    return out


# ---------------------------------------------------------------- single-writer and host checks (read-only)

def proc_locks_holders(path, locks_text=None):
    """PIDs holding a lock on path's inode per /proc/locks ("N: FLOCK ADVISORY WRITE PID MAJ:MIN:INODE START END")."""
    try:
        st = os.stat(path)
    except FileNotFoundError:
        return []
    key = '%02x:%02x:%d' % (os.major(st.st_dev), os.minor(st.st_dev), st.st_ino)
    if locks_text is None:
        with open('/proc/locks') as f:
            locks_text = f.read()
    out = []
    for line in locks_text.splitlines():
        parts = line.split()
        if '->' in parts:
            parts.remove('->')
        if len(parts) >= 6 and parts[5] == key:
            out.append(int(parts[4]))
    return out


def arena_processes(proc_root='/proc', self_pid=None):
    """Every arena-gate / arena-ctl / arena-factory-production process (argv[0] or exe basename), but this one."""
    self_pid = os.getpid() if self_pid is None else self_pid
    out = []
    for d in os.listdir(proc_root):
        if not d.isdigit() or int(d) == self_pid:
            continue
        try:
            with open(os.path.join(proc_root, d, 'cmdline'), 'rb') as f:
                argv = [a.decode(errors='replace') for a in f.read().split(b'\0') if a]
        except OSError:
            continue
        names = {os.path.basename(argv[0])} if argv else set()
        try:
            names.add(os.path.basename(os.readlink(os.path.join(proc_root, d, 'exe'))))
        except OSError:
            pass
        if names & set(ARENA_PROCS):
            out.append('pid %s %s' % (d, ' '.join(argv)[:200]))
    return out


def world_namespaces(names):
    return sorted(n for n in names if WORLD_NS.match(n)), sorted(n for n in names if n not in SYSTEM_NS)


def sh(argv, timeout=60):
    p = subprocess.run(argv, capture_output=True, text=True, timeout=timeout)
    return p.returncode, p.stdout, p.stderr


def host_memory(meminfo_text=None):
    """(Balloon kB, MemAvailable kB) from /proc/meminfo; an absent Balloon line is 0 (kind-load.sh's rule)."""
    if meminfo_text is None:
        meminfo_text = read_bytes('/proc/meminfo').decode()
    vals = {}
    for ln in meminfo_text.splitlines():
        parts = ln.split()
        if len(parts) >= 2 and parts[0].endswith(':'):
            vals[parts[0][:-1]] = int(parts[1])
    return vals.get('Balloon', 0), vals.get('MemAvailable', 0)


def git_lock_files(repos=PROTECTED_REPOS):
    out = []
    for r in repos:
        g = os.path.join(r, '.git')
        if os.path.isfile(g):
            try:
                g = os.path.join(r, open(g).read().split('gitdir:', 1)[-1].strip())
            except OSError:
                continue
        if not os.path.isdir(g):
            continue
        for dp, _, fs in os.walk(g):
            if dp.count(os.sep) - g.count(os.sep) >= 3:
                continue
            out += [os.path.join(dp, f) for f in fs if f.endswith('.lock')]
    return out


def preflight_checks(plan, run_cmd=sh, proc_locks=proc_locks_holders, procs=arena_processes, own_pids=(), mem_floor_gib=MEM_FLOOR_GIB,
                     meminfo=None):
    """Returns [(check, ok, detail)]. Every call is read-only. own_pids: this driver's pids (the executor holds the V2 lock)."""
    if mem_floor_gib < MEM_FLOOR_GIB:
        raise Refused('the memory floor is configurable upward only (>= %d GiB)' % MEM_FLOOR_GIB)
    res = []

    def add(name, ok, detail=''):
        res.append((name, bool(ok), detail))

    add('V2_STOP_ABSENT', not os.path.lexists(V2_STOP), V2_STOP)
    held = proc_locks(V1_LOCK)
    add('V1_WRITER_LOCK_NOT_HELD', not held, '%s held by %s' % (V1_LOCK, held) if held else V1_LOCK)
    held2 = [x for x in proc_locks(V2_LOCK) if x not in set(own_pids)]
    add('V2_WRITER_LOCK_FREE', not held2, '%s held by %s' % (V2_LOCK, held2) if held2 else V2_LOCK)
    others = procs()
    add('NO_ARENA_PROCESS', not others, '; '.join(others) or 'none')
    code, out, err = run_cmd(['systemctl', '--user', 'list-units', '--state=active', '--no-legend', '--plain'] + list(UNIT_PATTERNS))
    units = [ln.split()[0] for ln in out.splitlines() if ln.strip()] if code == 0 else ['<systemctl failed: %s>' % err.strip()[:120]]
    add('NO_V1_USER_UNIT_ACTIVE', not units, ', '.join(units) or 'none')
    code, out, err = run_cmd([KUBECTL, '--context', KUBE_CONTEXT, 'get', 'namespaces', '-o', 'jsonpath={.items[*].metadata.name}'])
    if code == 0:
        worlds, nonsys = world_namespaces(out.split())
        add('NO_ARENA_WORLD_NAMESPACE', not worlds, ', '.join(worlds) or 'none')
        add('NO_NON_SYSTEM_NAMESPACE (runner.py preflight)', not nonsys, ', '.join(nonsys) or 'none')
    else:
        add('NO_ARENA_WORLD_NAMESPACE', False, 'kubectl get namespaces failed: %s' % err.strip()[:160])
    code, out, err = run_cmd([KUBECTL, '--context', KUBE_CONTEXT, 'get', 'ns', 'kube-system', '-o', 'jsonpath={.metadata.uid}'])
    add('CLUSTER_UID', code == 0 and out.strip() == plan['cluster']['cluster_uid'], 'observed %r, plan %s' % (out.strip(), plan['cluster']['cluster_uid']))
    rt = plan['runtime']
    for node in NODES:
        code, out, err = run_cmd(['docker', 'exec', node, 'crictl', 'images', '--digests'])
        good = rt['good_digest'].split(':')[1][:13] in out
        bad = rt['bad_digest'].split(':')[1][:13] in out
        add('IMAGES_ON_NODE %s' % node, code == 0 and good and bad, 'good %s %s, bad %s %s' % (rt['good_digest'][:19], good, rt['bad_digest'][:19], bad))
    code, out, err = run_cmd(['docker', 'image', 'inspect', '--format', '{{index .Config.Labels "org.opencontainers.image.revision"}}',
                              rt['image_repository'] + '@' + rt['good_digest']])
    label = out.strip()
    add('RUNTIME_OCI_REVISION == CONTROLLER REVISION', code == 0 and label == plan['revision'],
        'runtime image label %r, V2 controller revision %r (liveworld production_build_provenance.go refuses a mismatch)' % (label or err.strip()[:80], plan['revision']))
    add('WORLD GENERATOR SHA == CONTROLLER REVISION', rt['generator_sha'] == plan['revision'],
        'generator_sha %s (qual_driver_v6 candidate_revision and DQ v4 ID_SOURCE require one revision)' % rt['generator_sha'])
    rel = plan.get('release') or {}
    for name, b in sorted(plan['binaries'].items()):
        ok = os.path.isfile(b['path']) and sha_file(b['path']) == b['sha256'] == rel.get('bin_sha256', {}).get(name)
        add('BINARY %s (plan == release == file)' % name, ok and b.get('vcs_modified') == 'false' and b.get('vcs_revision') == plan['revision'],
            '%s sha256 %s rev %s modified %s' % (b['path'], b['sha256'], b.get('vcs_revision'), b.get('vcs_modified')))
    for name, b in sorted(plan['plan_tools'].items()):
        ok = os.path.isfile(b['path']) and sha_file(b['path']) == b['sha256'] == rel.get('bin_sha256', {}).get(name)
        add('PLAN TOOL %s (plan == release == file)' % name, ok, '%s sha256 %s' % (b['path'], b['sha256']))
    q = plan['q01_tolerances']
    add('Q01 RECORD PIN (C12 v2)', os.path.isfile(q['path']) and sha_file(q['path']) == q['sha256'] == Q01_TOLERANCES_SHA, '%s %s' % (q['path'], q['sha256']))
    for name, t in sorted((plan.get('checks_toolchain') or {}).items()):
        add('CHECK TOOL %s' % name, os.path.isfile(t['path']) and sha_file(t['path']) == t['sha256'], t['path'])
    for name, t in sorted(plan['toolchain'].items()):
        ok = os.path.isfile(t['path']) and sha_file(t['path']) == t['sha256']
        src_ok = os.path.isfile(t.get('source', '')) and sha_file(t['source']) == t['sha256']
        add('TOOL %s' % name, ok, t['path'] if ok else '%s not copied yet (plan not written); pinned source %s %s'
            % (t['path'], t.get('source'), 'matches' if src_ok else 'DOES NOT match'))
    for name in ('image_verify', 'nodes_verify'):
        r = rt[name]
        add('BAD_DEPLOY %s' % name, os.path.isfile(r['path']) and sha_file(r['path']) == r['sha256'], r['path'])
    st = os.statvfs(H)
    free = st.f_bavail * st.f_frsize / 2 ** 30
    add('DISK_FREE >= 50 GiB', free >= HOST_GATE['disk_free_min_gib'], '%.1f GiB' % free)
    code, out, err = run_cmd([KUBECTL, '--context', KUBE_CONTEXT, 'get', 'nodes', '--no-headers'])
    ready = sum(1 for ln in out.splitlines() if len(ln.split()) > 1 and ln.split()[1] == 'Ready') if code == 0 else 0
    add('NODES_READY == %d' % HOST_GATE['nodes_ready'], ready == HOST_GATE['nodes_ready'], '%d Ready' % ready)
    nlocks = git_lock_files()
    add('NO_GIT_LOCK_IN_PROTECTED_REPOS', not nlocks, ', '.join(nlocks) or 'none')
    try:
        bal, avail = host_memory(meminfo)
        add('BALLOON == 0', bal == 0, '%d kB' % bal)
        add('MEM_AVAILABLE >= %d GiB' % mem_floor_gib, avail >= mem_floor_gib * 2 ** 20, '%.1f GiB' % (avail / 2 ** 20))
    except (OSError, ValueError) as e:
        add('BALLOON == 0', False, repr(e))
        add('MEM_AVAILABLE >= %d GiB' % mem_floor_gib, False, repr(e))
    seed = plan.get('seed_record') or {}
    add('SEED DOMAIN ADOPTED', seed.get('domain_status') == 'ADOPTED', '%s %s' % (seed.get('domain_id'), seed.get('domain_status')))
    add('PLAN_HAS_NO_BLOCKER', not plan.get('blockers'), '; '.join(plan.get('blockers') or []) or 'none')
    return res


# ---------------------------------------------------------------- plan

def binary_ref(path):
    if not os.path.isfile(path):
        return {'path': path, 'sha256': '<MISSING>', 'vcs_revision': '<MISSING>', 'vcs_modified': '<MISSING>', 'go_version': '<MISSING>'}
    bi = go_build_info(path)
    return {'path': path, 'sha256': sha_file(path), 'vcs_revision': bi.get('vcs.revision', '<NO VCS STAMP>'),
            'vcs_modified': bi.get('vcs.modified', '<NO VCS STAMP>'), 'go_version': bi.get('go_version', '<UNKNOWN>')}


def run_v2_target(tool, seed, generator_sha, digest, episode_id, gate_a_id, world_bytes, runner=None):
    """Runs cmd/factory-target on the smoke world (fed on stdin: nothing is written) under the stage's MinIO image contract."""
    argv = [tool, '-authority', AUTHORITY, '-world', '/dev/stdin', '-family', FAMILY, '-seed', str(seed), '-generator-sha', generator_sha,
            '-image-digest', digest, '-episode-id', episode_id, '-gate-a-episode-id', gate_a_id]
    env = {'ARENA_MINIO_IMAGE_CONTRACT': 'arena.minio-image.v2', 'PATH': '/usr/bin:/bin'}
    if runner is None:
        p = subprocess.run(argv, input=world_bytes, capture_output=True, timeout=120, env=env)
        code, out, err = p.returncode, p.stdout.decode(), p.stderr.decode()
    else:
        code, out, err = runner(argv, world_bytes, env)
    if code != 0:
        raise Refused('factory-target refused: %s' % err.strip()[:400])
    return argv, env, out


def release_inputs(release_root):
    """The release's identity, read-only and verified: RELEASE-MANIFEST.json against its .sha256, out-a/SHA256-bin.txt
    against the manifest's binaries_sha256 and every listed binary against both; the runtime/bad images, the runtime revision
    label, IMAGE-VERIFY (sha == manifest) and, once kind-load.sh/verify-nodes.sh ran, NODES-VERIFY. Raises Refused."""
    man_path = os.path.join(release_root, 'RELEASE-MANIFEST.json')
    raw = read_bytes(man_path)
    pin = read_bytes(man_path + '.sha256').decode().split()[0]
    if sha_bytes(raw) != pin:
        raise Refused('%s does not match its pin %s' % (man_path, pin))
    man = json.loads(raw)
    rev = man['rev']
    bins = {}
    for ln in read_bytes(os.path.join(release_root, 'out-a', 'SHA256-bin.txt')).decode().splitlines():
        if ln.strip():
            h, name = ln.split()
            bins[name] = h
    if bins != man['binaries_sha256']:
        raise Refused('out-a/SHA256-bin.txt is not the manifest binaries_sha256')
    bin_dir = os.path.join(release_root, 'out-a', 'bin')
    for name in V2_BINARIES + PLAN_TOOLS:
        path = os.path.join(bin_dir, name)
        if name not in bins:
            raise Refused('release %s does not list %s' % (rev[:12], name))
        if not os.path.isfile(path) or sha_file(path) != bins[name]:
            raise Refused('release tool %s is not the released %s' % (path, bins[name]))
    ri, bi = man['runtime_image'], man['bad_deploy_image']
    if ri['revision_label'] != rev or bi['revision_label'] != rev or ri['labels'].get('org.opencontainers.image.revision') != rev:
        raise Refused('release runtime/bad image revision labels are not the release revision %s' % rev)
    repo = ri['ref'].split('@', 1)[0]
    iv = os.path.join(release_root, 'bad-deploy', 'IMAGE-VERIFY.json')
    if sha_file(iv) != bi['image_verify_sha256']:
        raise Refused('%s is not the released IMAGE-VERIFY %s' % (iv, bi['image_verify_sha256']))
    return {'root': release_root, 'short': os.path.basename(release_root.rstrip('/')), 'rev': rev, 'manifest_sha256': pin, 'bin_dir': bin_dir,
            'bin_sha256': {n: bins[n] for n in V2_BINARIES + PLAN_TOOLS},
            'runtime': {'generator_sha': rev, 'image_repository': repo, 'good_digest': ri['id'], 'bad_reference': bi['ref'],
                        'recipe_sha256': bi['recipe_sha256'], 'image_verify': iv,
                        'nodes_verify': os.path.join(release_root, 'bad-deploy', 'NODES-VERIFY.json'), 'runtime_label': ri['revision_label']}}


def verify_tools(plan):
    """M1: every binary and planning tool the plan names still hashes to the plan's pin and the release's. Returns problems."""
    bad = []
    rel = plan.get('release') or {}
    for group in ('binaries', 'plan_tools'):
        for name, b in sorted(plan[group].items()):
            want = rel.get('bin_sha256', {}).get(name)
            got = sha_file(b['path']) if os.path.isfile(b['path']) else '<MISSING>'
            if got != b['sha256'] or want is None or got != want:
                bad.append('%s %s sha256 %s (plan %s, release %s)' % (group, b['path'], got, b['sha256'], want))
    return bad


def seed_ledger(domain, store=None, forbidden=None):
    return seeds.Ledger(store or V2_ROOT, domain, seeds.load_v1_forbidden() if forbidden is None else forbidden)


def load_seed_domain(path, rev):
    """The V2 seed domain record: the adopted v2-fo1 record at path (status ADOPTED admits a claim), or, without one, the
    candidate record for this release (a plan from it is a dry run: it can derive, never claim). Its selector generator_sha256
    must be the release revision and its range the operator-approved domain."""
    d = seeds.load_domain(path) if path else seeds.candidate_domain(generator_sha256=rev)
    sel = d.get('selector') or {}
    if sel.get('generator_sha256') != rev:
        raise Refused('seed domain %s generator_sha256 %r is not the release revision %s' % (d.get('domain_id'), sel.get('generator_sha256'), rev))
    if (d['start'], d['end']) != SEED_DOMAIN or d.get('domain_id') != 'v2-fo1':
        raise Refused('seed domain %s [%d, %d) is not v2-fo1 [%d, %d)' % (d.get('domain_id'), d['start'], d['end'], SEED_DOMAIN[0], SEED_DOMAIN[1]))
    return d


def next_partition(domain, states):
    """The first partition with no claim ever (outcome-blind: claims are made in partition order)."""
    used = {r.get('partition') for r in states.values()}
    for k in range(seeds.n_partitions(domain)):
        if k not in used:
            return k
    raise Refused('every partition of %s is claimed' % domain.get('domain_id'))


def build_plan(release_root=None, domain_path=None, now=None, template=TEMPLATE, target_runner=None, dry=False, ledger=None,
               max_candidates=MAX_CANDIDATES):
    """Builds the plan in memory from one verified release and the seed ledger: {'plan', 'files', 'copies'}. Writes nothing.

    The seed is never chosen by hand: partition k = the first unclaimed partition, candidates c = 0, 1, ... derived by
    seeds.derive_seed; a forbidden or ineligible candidate advances c and is recorded (outcome-blind: judged before any deploy)."""
    rel = release_inputs(release_root or os.path.join(RELEASE_ROOT, DEFAULT_RELEASE))
    tpl = {
        'targets': load(os.path.join(template, 'plan', 'targets.json')),
        'qual': load(os.path.join(template, 'gate-a', 'config', 'QUAL-DRIVER.json')),
        'gate_runner': load(os.path.join(template, 'gate-a', 'config', 'RUNNER.json')),
        'allow': load(os.path.join(template, 'gate-a', 'config', 'BAD-DEPLOY-ALLOWANCE.json')),
    }
    tw = tpl['targets']['episode']['world']
    tq = tpl['qual']
    binaries = {b: binary_ref(os.path.join(rel['bin_dir'], b)) for b in V2_BINARIES}
    tools_bin = rel['bin_dir']
    blockers = []
    for name, b in sorted(binaries.items()):
        if b['vcs_revision'] != rel['rev'] or b['vcs_modified'] != 'false':
            raise Refused('release binary %s is not a clean build of %s (vcs %s modified %s)' % (b['path'], rel['rev'], b['vcs_revision'], b['vcs_modified']))
    revision = rel['rev']
    rt = rel['runtime']
    good_digest, repo, bad_ref = rt['good_digest'], rt['image_repository'], rt['bad_reference']
    bad_digest = bad_ref.split('@', 1)[1]
    generator_sha, iv, nv, recipe = rt['generator_sha'], rt['image_verify'], rt['nodes_verify'], rt['recipe_sha256']
    if recipe != tq['bad_deploy']['variants']['1']['recipe_sha256']:
        blockers.append('the release bad-v1 recipe %s is not the reviewed recipe %s' % (recipe, tq['bad_deploy']['variants']['1']['recipe_sha256']))
    if not os.path.isfile(nv):
        blockers.append('NODES-VERIFY %s is missing: kind-load.sh -> verify-nodes.sh has not run (after the V1 freeze); re-plan after it' % nv)
    domain = load_seed_domain(domain_path, revision)
    if domain.get('status') != 'ADOPTED':
        blockers.append('seed domain %s is %s, not ADOPTED: the seed can be derived but not claimed (C-A3-1)' % (domain['domain_id'], domain['status']))
    if ledger is None:
        ledger = seed_ledger(domain)
    # Read-only for a plan that is not written: no ledger yet means no claim yet (states() would create the ledger's lock file).
    k = next_partition(domain, ledger.states() if os.path.exists(ledger.path) else {})
    case = seeds.case_id(domain, k)
    tool = os.path.join(tools_bin, 'factory-target')
    skipped = []
    chosen = None
    for c in range(max_candidates):
        cand = seeds.derive_seed(domain, k, c)
        check_seed(cand)
        why = seeds.forbidden_reason(domain, ledger.forbidden, cand)
        if why:
            skipped.append({'c': c, 'seed': cand, 'reason': 'FORBIDDEN: ' + why})
            continue
        _, ep, ga = smoke_ids(case, cand, generator_sha)
        world = dict(tw, seed=cand, generator_sha=generator_sha, arena_image_digest=good_digest, arena_image_repository=repo)
        argv, env_note, out = run_v2_target(tool, cand, generator_sha, good_digest, ep, ga, enc({'episode': {'world': world}}), runner=target_runner)
        tgt = json.loads(out)
        if tgt['verdict'] != 'ELIGIBLE' or not tgt['eligible_targets']:
            skipped.append({'c': c, 'seed': cand, 'reason': 'NOT_ELIGIBLE: %s %s (%d eligible F06 targets)' % (
                tgt['verdict'], tgt.get('detail', ''), len(tgt.get('eligible_targets') or []))})
            continue
        peak = max(tgt.get('target_milli_rps') or 0, tgt.get('target_peak_milli_rps') or 0)
        if peak > GUARD_INGRESS_MAX_MILLI:
            skipped.append({'c': c, 'seed': cand, 'reason': 'GUARD_CEILING: planned front-door rate %d milli-rps > guard v4 ingress_rps_max '
                            '%d milli-rps (DAY9-M1-TRAFFIC-CEILING-BLOCKER: a slot above the frozen guard ceiling is not runnable)' % (peak, GUARD_INGRESS_MAX_MILLI)})
            continue
        chosen = (c, cand, world, argv, env_note, tgt)
        break
    if chosen is None:
        raise Refused('partition %d (%s): no eligible candidate in c < %d: %s' % (k, case, max_candidates, skipped))
    c_sel, seed, world, argv, env_note, tgt = chosen
    smoke_id, episode_id, gate_a_id = smoke_ids(case, seed, generator_sha)
    sdir = os.path.join(SMOKE_ROOT, smoke_id)
    stage = os.path.join(sdir, 'episodes', SLOT)
    gdir = os.path.join(stage, 'gate-a')
    tc_dir = os.path.join(sdir, 'toolchain')
    if blockers:
        tgt['note'] = 'judged under generator %s; a plan with blockers is illustrative only' % generator_sha
    first = tgt['first_eligible_target']
    svc = first['service']

    bad_digest_ref = bad_ref
    gate_ns = 'arena-' + gate_a_id
    toolchain = {}
    copies = {}
    for name, (tool_rel, pin) in TOOLCHAIN.items():
        src = os.path.join(REPO, tool_rel)
        if sha_file(src) != pin:
            raise Refused('toolchain %s at %s is not the pinned %s' % (name, src, pin))
        dst = os.path.join(tc_dir, os.path.basename(tool_rel))
        copies[dst] = src
        toolchain[name] = {'path': dst, 'sha256': pin, 'source': src}
    checks_toolchain = {}
    for name, rel_path in CHECK_TOOLS.items():
        if name.startswith('remediation_check') and not EXECUTOR_REMEDIATION:
            continue  # no R-REM-1 check without the executor
        src = os.path.join(REPO, rel_path)
        dst = os.path.join(tc_dir, os.path.basename(rel_path))
        copies[dst] = src
        got = sha_file(src)
        if name in CHECK_TOOL_PINS and got != CHECK_TOOL_PINS[name]:
            raise Refused('check tool %s at %s is %s, not the reviewed %s' % (name, src, got, CHECK_TOOL_PINS[name]))
        checks_toolchain[name] = {'path': dst, 'sha256': got, 'source': src}
    if checks_toolchain['freshness_policy']['sha256'] != FRESHNESS_POLICY_SHA:
        raise Refused('FRESHNESS-POLICY-V1 record is not %s' % FRESHNESS_POLICY_SHA)
    plan_tools = {t: binary_ref(os.path.join(tools_bin, t)) for t in PLAN_TOOLS}
    for t, ref in plan_tools.items():
        if ref['sha256'] != rel['bin_sha256'][t]:
            raise Refused('planning tool %s is not the released %s' % (ref['path'], rel['bin_sha256'][t]))
    cluster_uid = tq['cluster_uid']

    # ---- targets.json (from the template; every changed field is listed)
    targets = copy.deepcopy(tpl['targets'])
    targets['episode']['world'] = world
    f = targets['episode']['faults'][ACTUATOR]
    f['service'], f['ref'] = svc, 'target/' + SLOT.lower()
    targets['targets'] = {f['ref']: copy.deepcopy(tpl['targets']['targets']['target/p000002'])}
    t = targets['targets'][f['ref']]
    t['deployment'] = svc
    t['bad_deploy']['good_image'] = repo + '@' + good_digest
    t['bad_deploy']['variants']['1'].update(image=bad_digest_ref, recipe_sha256=recipe, source_revision=generator_sha)
    t['bad_images'] = {'1': bad_digest_ref}

    # ---- Gate-A QUAL-DRIVER.json
    q = copy.deepcopy(tq)
    q.update(arena_ctl=binaries['arena-ctl']['path'], arena_ctl_sha256=binaries['arena-ctl']['sha256'],
             arena_gate=binaries['arena-gate']['path'], arena_gate_sha256=binaries['arena-gate']['sha256'],
             d8lv3_tool=binaries['admit-tool']['path'], d8lv3_tool_sha256=binaries['admit-tool']['sha256'],
             gatea_tool=binaries['gatea-tool']['path'], gatea_tool_sha256=binaries['gatea-tool']['sha256'],
             candidate_revision=generator_sha, deploy_args=tgt['gate_a_deploy_args'], evidence_root=gdir,
             expected_world_bundle_sha256=tgt['world_bundle_sha256'], image_digest=good_digest, image_repository=repo,
             namespace=gate_ns, operator_go=os.path.join(gdir, 'config', 'OPERATOR-GO.json'), out_dir=os.path.join(gdir, 'qual'),
             receipt_dir=os.path.join(gdir, 'receipts'), seed=seed, target_deployment=svc, target_ref='target/' + gate_a_id,
             target_fact={'fault_family': FAMILY, 'service': svc, 'expected_rps': first['expected_rps'],
                          'min_caller_timeout_ms': first['min_caller_timeout_ms'], 'worst_call_latency_ms': first['worst_call_latency_ms']},
             note='deploy_args = production.EpisodeSpec(...).Args() of the smoke world under the Gate-A world episode id %s (cmd/factory-target)' % gate_a_id)
    q['expected_build_provenance'] = dict(tq['expected_build_provenance'], generator_revision=generator_sha, runtime_revision=generator_sha,
                                          runtime_image_digest=good_digest, runtime_image_reference=repo + '@' + good_digest)
    q['bad_deploy'] = dict(tq['bad_deploy'], bad_images={'1': bad_digest_ref}, image_verify=iv, nodes_verify=nv,
                           image_verify_sha256=sha_file(iv) if os.path.isfile(iv) else '<MISSING>',
                           nodes_verify_sha256=sha_file(nv) if os.path.isfile(nv) else '<MISSING>',
                           variants={'1': dict(tq['bad_deploy']['variants']['1'], recipe_sha256=recipe, source_revision=generator_sha)})
    qual_bytes = enc(q)
    qual_path = os.path.join(gdir, 'config', 'QUAL-DRIVER.json')

    allow_resolved = {'container': 'arena-node', 'deployment': svc, 'image_digest': bad_digest, 'image_reference': bad_digest_ref}
    allow = copy.deepcopy(tpl['allow'])
    allow.update(approved_allowance=dict(tpl['allow']['approved_allowance'], image_digest=bad_digest, image_reference=bad_digest_ref),
                 bad_image=bad_digest_ref, classification=CLASSIFICATION, cluster_uid=cluster_uid, generator_sha=generator_sha,
                 good_image=repo + '@' + good_digest, production_id=SLOT, recipe_sha256=recipe, resolved_allowance=allow_resolved,
                 source_revision=generator_sha, step='V2-F06-%s-GATE-A' % SLOT, target_service=svc, world_bundle_sha256=tgt['world_bundle_sha256'])

    # ---- Gate-A RUNNER.json (d9live runnerConfig keys; the template's thresholds unchanged)
    gr = copy.deepcopy(tpl['gate_runner'])
    pins = {qual_path: sha_bytes(qual_bytes)}
    for b in ('arena-ctl', 'arena-gate', 'gatea-tool', 'admit-tool'):
        pins[binaries[b]['path']] = binaries[b]['sha256']
    for n in ('guard', 'driver_bad', 'runner'):
        pins[toolchain[n]['path']] = toolchain[n]['sha256']
    gr.update(bad_deploy_allow=allow_resolved, classification=CLASSIFICATION, guard=toolchain['guard']['path'],
              experiment_argv=[PYTHON, '-I', toolchain['driver_bad']['path'], qual_path], image_digest=good_digest,
              image_reference=repo + '@' + good_digest, namespace=gate_ns, operator_go=os.path.join(gdir, 'config', 'OPERATOR-GO.json'),
              state_dir=os.path.join(gdir, 'state'), step='V2-F06-%s-GATE-A' % SLOT)
    gr['experiment_env'] = dict(tpl['gate_runner']['experiment_env'], ARENA_FACTORY_V4_CONTEXT='', **{REMEDIATION_ENV: ''})
    gr['preflight'] = dict(tpl['gate_runner']['preflight'], cluster_uid=cluster_uid, file_sha256=pins)

    files = {
        os.path.join(stage, 'plan', 'targets.json'): enc(targets),
        qual_path: qual_bytes,
        os.path.join(gdir, 'config', 'RUNNER.json'): enc(gr),
        os.path.join(gdir, 'config', 'BAD-DEPLOY-ALLOWANCE.json'): enc(allow),
        os.path.join(sdir, 'V2-TARGET.json'): enc(tgt),
    }
    changes = (changed_fields('plan/targets.json', tpl['targets'], targets) + changed_fields('gate-a/config/QUAL-DRIVER.json', tq, q)
               + changed_fields('gate-a/config/RUNNER.json', tpl['gate_runner'], gr)
               + changed_fields('gate-a/config/BAD-DEPLOY-ALLOWANCE.json', tpl['allow'], allow))
    plan = {
        'schema': PLAN_SCHEMA, 'classification': CLASSIFICATION, 'created_at': now or now_iso(), 'smoke_id': smoke_id, 'slot': SLOT,
        'seed': seed, 'seed_domain': list(SEED_DOMAIN),
        'seed_record': {'domain_id': domain['domain_id'], 'domain_status': domain['status'], 'domain_path': domain_path,
                        'domain_sha256': seeds.common.sha256_obj(domain), 'partition': k, 'case_id': case, 'c': c_sel,
                        'grant_id': SEED_GRANT, 'skipped_candidates': skipped, 'ledger': ledger.path,
                        'derivation': 'seeds.derive_seed(v2-fo1, k=%d, c=%d) (template.go seedAt revision 3)' % (k, c_sel)}, 'family': FAMILY, 'actuator': ACTUATOR, 'scenario': SCENARIO, 'params': f['params'],
        'factory_auto_remediation': 'true' if EXECUTOR_REMEDIATION else 'false', 'revision': generator_sha,
        'cluster': {'kube_context': KUBE_CONTEXT, 'cluster_uid': cluster_uid, 'nodes': NODES},
        'runtime': {'generator_sha': generator_sha, 'image_repository': repo, 'good_digest': good_digest, 'bad_digest': bad_digest,
                    'bad_reference': bad_digest_ref, 'recipe_sha256': recipe, 'runtime_label': rt['runtime_label'],
                    'image_verify': {'path': iv, 'sha256': q['bad_deploy']['image_verify_sha256']},
                    'nodes_verify': {'path': nv, 'sha256': q['bad_deploy']['nodes_verify_sha256']}},
        'binaries': binaries, 'plan_tools': plan_tools, 'toolchain': toolchain, 'checks_toolchain': checks_toolchain,
        'remediation_catalogue_digest': REMEDIATION_CATALOGUE_DIGEST if EXECUTOR_REMEDIATION else None, 'fo_labels': FO_LABELS,
        'release': {k: rel[k] for k in ('short', 'root', 'rev', 'manifest_sha256', 'bin_sha256')},
        'judge_authority': {'path': AUTHORITY, 'sha256': AUTHORITY_SHA, 'use': 'contracts, deployment and the BAD_DEPLOY family rule for '
                            'production.WorldJudge / EligibleTargets; Gate-A attempt-id authority digest (read-only V1 file)'},
        'q01_tolerances': {'path': Q01_TOLERANCES, 'sha256': Q01_TOLERANCES_SHA},
        'v2_target': {'argv': argv, 'env': env_note, 'output_sha256': sha_bytes(files[os.path.join(sdir, 'V2-TARGET.json')]),
                      'verdict': tgt['verdict'], 'world_bundle_sha256': tgt['world_bundle_sha256'],
                      'materialized_bundle_sha256': tgt['materialized_bundle_sha256'], 'service_count': tgt['service_count'],
                      'target_milli_rps': tgt['target_milli_rps'], 'async_provider': tgt.get('async_provider', ''),
                      'eligible_targets': len(tgt['eligible_targets']), 'order': tgt['order']},
        'target': dict(first, selection='FIRST of factory-target eligible_targets (outcome-blind: fixed before any deploy)'),
        'episode': {'episode_id': episode_id, 'namespace': 'arena-' + episode_id, 'gate_a_episode_id': gate_a_id, 'gate_a_namespace': gate_ns,
                    'smoke_dir': sdir, 'stage_dir': stage, 'gate_a_dir': gdir, 'evaluator_private': os.path.join(sdir, 'evaluator-private', SLOT)},
        'template': {'path': template, 'note': 'sealed V1 slot read as the configuration template only'},
        'files': {p: sha_bytes(b) for p, b in sorted(files.items())},
        'toolchain_copies': {d: s for d, s in sorted(copies.items())},
        'changed_fields': changes, 'blockers': blockers,
    }
    plan['conformance'] = conformance(plan)
    return {'plan': plan, 'files': files, 'copies': copies}


def plan_bytes(plan):
    return enc(plan)


def write_plan(built, ledger=None):
    """Claims the plan's seed in the V2 SEED-LEDGER (C-A3-4: the derived candidate c of the case partition; refused unless the
    domain is ADOPTED), then writes the plan files write-once. A claimed seed is never reused, whatever happens next."""
    p = built['plan']
    sdir = p['episode']['smoke_dir']
    guard_write_path(sdir)
    if p['blockers']:
        raise Refused('the plan has blockers: %s' % '; '.join(p['blockers']))
    if os.path.lexists(sdir):
        raise Refused('%s exists: a smoke plan is written once' % sdir)
    sr = p['seed_record']
    led = ledger or seed_ledger(load_seed_domain(sr['domain_path'], p['revision']))
    try:
        ev = led.claim(p['seed'], sr['case_id'], SEED_GRANT, c=sr['c'], max_for_grant=1)
    except seeds.SeedRefused as ex:
        raise Refused('seed claim refused: %s' % ex)
    sr['claim'] = {'seq': ev['seq'], 'sha256': ev['sha256'], 'at': ev['at']}
    os.makedirs(os.path.join(sdir, 'toolchain'), 0o700)
    for dst, src in built['copies'].items():
        guard_write_path(dst)
        shutil.copyfile(src, dst)
        os.chmod(dst, 0o444)
        if sha_file(dst) != sha_file(src):
            raise Refused('toolchain copy %s differs' % dst)
    for path, raw in sorted(built['files'].items()):
        write_once(path, raw)
    write_once(os.path.join(sdir, 'PLAN.json'), plan_bytes(p))
    return os.path.join(sdir, 'PLAN.json')


def write_once(path, raw, mode=0o444):
    guard_write_path(path)
    os.makedirs(os.path.dirname(path), 0o700, exist_ok=True)
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, mode)
    with os.fdopen(fd, 'wb') as f:
        f.write(raw)
        f.flush()
        os.fsync(f.fileno())


def load_plan(pdir):
    raw = read_bytes(os.path.join(pdir, 'PLAN.json'))
    plan = json.loads(raw)
    for path, want in plan['files'].items():
        if sha_file(path) != want:
            raise Refused('plan file %s changed since the plan was written' % path)
    return plan, sha_bytes(raw)


# ---------------------------------------------------------------- the stage steps (dry-run prints them; live runs them)

def gate_a_go(plan, auth_sha, operator, rc_sha):
    """The per-stage GO record runner.py reads (it checks the step and config sha256 only). An authorization need not name an
    operator (Rule 4): the GO carries one only when the authorization names it."""
    g = plan['episode']['gate_a_dir']
    go = {'schema': 'arena.day9.operator-go.v1', 'classification': CLASSIFICATION, 'step': 'V2-F06-%s-GATE-A' % SLOT,
            'config_sha256': rc_sha, 'config_path': os.path.join(g, 'config', 'RUNNER.json'), 'received_at': '<at launch>',
            'authorization_sha256': auth_sha, 'minio_image_contract': 'arena.minio-image.v2',
            'minio_image': 'cgr.dev/chainguard/minio@sha256:ad134b2dd572ae0d989d6807c3e45516cc75a34883a8021db2ff04be5d1d496a',
            'scope': 'V2-F06-%s-GATE-A: one stage under the named V2 smoke authorization; never retried' % SLOT}
    if str(operator or '').strip():
        go['operator'] = operator
    return go


def episode_env(plan):
    st, b = plan['episode']['stage_dir'], plan['binaries']
    run = os.path.join(st, 'run')
    tpl = load(os.path.join(plan['template']['path'], 'config', 'RUNNER.json'))['experiment_env']
    env = dict(tpl)
    env.update({
        'ARENA_QUALIFY_TARGETS': os.path.join(st, 'plan', 'targets.json'), 'ARENA_QUALIFY_KUBE_CONTEXT': KUBE_CONTEXT,
        'ARENA_KUBECTL_CONTEXT': KUBE_CONTEXT, 'ARENA_WORLD_ARTIFACT_ROOT': os.path.join(run, 'world-artifacts'),
        'ARENA_EPISODE_TELEMETRY_ROOT': os.path.join(run, 'telemetry'), 'ARENA_EPISODE_LOG_ROOT': os.path.join(run, 'logs'),
        'ARENA_EPISODE_PROOF_ROOT': os.path.join(run, 'proof'), 'ARENA_EPISODE_JOURNAL_DIR': os.path.join(run, 'journal'),
        'ARENA_EPISODE_ARCHIVE_DIR': os.path.join(run, 'archive'), 'ARENA_DATASET_DIR': os.path.join(run, 'dataset'),
        'ARENA_PROMETHEUS_URL': 'http://127.0.0.1:19092',
        # No production context: ARENA_FACTORY_V4_CONTEXT empty (arena-gate factory.go: "" = the pre-Factory-v4 Gate-B run);
        # every D9 pilot key empty (no pilot authority, no slot Gate-A envelope).
        'ARENA_FACTORY_V4_CONTEXT': '', 'ARENA_D9_PILOT_AUTHORITY': '', 'ARENA_D9_PILOT_AUTHORITY_SHA256': '',
        'ARENA_D9_SLOT_GATE_A_RECEIPT': '', 'ARENA_D9_CLUSTER_UID': '', 'ARENA_D9_ALLOW_PROVIDER_UNVERIFIED': '',
        'ARENA_D9_PROVIDER_QUALIFY_OPERATOR': '', 'ARENA_DIAGNOSTIC_MINIO_IMAGE': '', 'ARENA_EPISODE_PG_ROUTE': '',
        'ARENA_MINIO_IMAGE_CONTRACT': 'arena.minio-image.v2',
        REMEDIATION_ENV: 'true' if EXECUTOR_REMEDIATION else '',
        'PATH': os.path.dirname(b['arena-gate']['path']) + ':/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin',
    })
    return env


def launch_config(plan, receipt_sha='<sha256 of credentials/F-BAD-DEPLOY.json>', attempt='<receipt qualification_episode_id>',
                  gate_result_sha='<sha256 of gate-a/state/RESULT.json>', targets_sha=None):
    st, b, e = plan['episode']['stage_dir'], plan['binaries'], plan['episode']
    targets_path = os.path.join(st, 'plan', 'targets.json')
    world = load(targets_path)['episode']['world'] if os.path.isfile(targets_path) else '<plan targets.json episode.world>'
    return {
        'schema': 'day8-live02.launch-v2.v1', 'classification': CLASSIFICATION, 'stage': SLOT, 'episode_id': e['episode_id'],
        'episode_seed': plan['seed'], 'command': ['run', SCENARIO, ACTUATOR],
        'arena_gate': b['arena-gate']['path'], 'arena_gate_sha256': b['arena-gate']['sha256'],
        'admit_tool': b['admit-tool']['path'], 'admit_tool_sha256': b['admit-tool']['sha256'],
        'targets': targets_path, 'targets_sha256': targets_sha or plan['files'][targets_path],
        'expected_binding': {'executable_sha256': b['arena-gate']['sha256'], 'go_version': b['arena-gate']['go_version'],
                             'vcs_revision': plan['revision'], 'kube_context': KUBE_CONTEXT, 'cluster_uid': plan['cluster']['cluster_uid']},
        'expected_world_bundle_sha256': plan['v2_target']['world_bundle_sha256'], 'expected_world': world,
        'evidence_root': st, 'receipt_bundle_dir': os.path.join(st, 'receipts'),
        'roots': [{'actuator': ACTUATOR, 'kind': 'kubernetes', 'service': plan['target']['service'], 'slot': '', 'params': plan['params']}],
        'receipts': [{'actuator': ACTUATOR, 'source_path': os.path.join(st, 'credentials', ACTUATOR + '.json'), 'sha256': receipt_sha,
                      'params': plan['params'], 'attempt_id': attempt, 'target_ref': 'target/' + e['gate_a_episode_id'],
                      'gate_stage': e['gate_a_dir'], 'gate_service': plan['target']['service'], 'gate_slot': '',
                      'gate_result_sha256': gate_result_sha}],
        'refused_receipt_dirs': [],
    }


def episode_runner_config(plan, launch_sha, receipt_sha):
    st, b, t = plan['episode']['stage_dir'], plan['binaries'], plan['toolchain']
    tpl = load(os.path.join(plan['template']['path'], 'config', 'RUNNER.json'))
    rc = copy.deepcopy(tpl)
    launch = os.path.join(st, 'config', 'LAUNCH.json')
    pins = {launch: launch_sha, os.path.join(st, 'credentials', ACTUATOR + '.json'): receipt_sha,
            os.path.join(st, 'plan', 'targets.json'): plan['files'][os.path.join(st, 'plan', 'targets.json')]}
    for n in ('arena-ctl', 'arena-gate', 'admit-tool'):
        pins[b[n]['path']] = b[n]['sha256']
    for n in ('guard', 'launch_v2', 'runner'):
        pins[t[n]['path']] = t[n]['sha256']
    rt = plan['runtime']
    rc.update(bad_deploy_allow={'container': 'arena-node', 'deployment': plan['target']['service'], 'image_digest': rt['bad_digest'],
                                'image_reference': rt['bad_reference']},
              classification=CLASSIFICATION, experiment_argv=[PYTHON, '-I', '-B', t['launch_v2']['path'], launch],
              experiment_env=episode_env(plan), guard=t['guard']['path'], image_digest=rt['good_digest'],
              image_reference=rt['image_repository'] + '@' + rt['good_digest'], namespace=plan['episode']['namespace'],
              operator_go=os.path.join(st, 'config', 'OPERATOR-GO.json'), state_dir=os.path.join(st, 'state'), step='V2-F06-%s-EPISODE' % SLOT)
    rc['preflight'] = dict(tpl['preflight'], cluster_uid=plan['cluster']['cluster_uid'], file_sha256=pins)
    return rc


def dq_argv(plan, seal_file):
    st, t, e = plan['episode']['stage_dir'], plan['toolchain'], plan['episode']
    out = os.path.join(e['evaluator_private'], 'external-dq', 'out')
    x = ['--expect-source', plan['revision'], '--expect-gate-sha', plan['binaries']['arena-gate']['sha256'],
         '--expect-image', plan['runtime']['good_digest'], '--expect-cluster-uid', plan['cluster']['cluster_uid']]
    dq = [PYTHON, '-I', '-B', t['dq_v4']['path'], st, 'fault', '--seal-file', seal_file] + x + \
         ['--expect-actuator', ACTUATOR, '--expect-scenario', SCENARIO, '--out', os.path.join(out, 'dq.json')]
    el = [PYTHON, '-I', '-B', t['eligibility_v4']['path'], e['episode_id'], st, 'fault', os.path.join(out, 'eligibility.json'),
          '--dq-tool', t['dq_v4']['path'], '--seal-file', seal_file] + x[:6] + \
         ['--expect-bundle', plan['v2_target']['world_bundle_sha256'], '--expect-episode-id', e['episode_id']] + x[6:] + \
         ['--expect-actuator', ACTUATOR, '--expect-scenario', SCENARIO]
    return dq, el


def q01_argv(plan, gate_a_end='<GATE_A_VERDICT time from SMOKE-LEDGER.jsonl>', queues='<from the world artifact>'):
    """cmd/quiescence-eval with exactly the plan's pinned Q01 record (C12 v2 ddf3e512; C-A4-1)."""
    e = plan['episode']
    argv = [plan['binaries']['quiescence-eval']['path'], '-stage-dir', e['stage_dir'], '-gate-a-end', gate_a_end, '-episode-id', e['episode_id'],
            '-seed', str(plan['seed']), '-actuator', ACTUATOR, '-target-service', plan['target']['service'],
            '-campaign-id', 'D9_MULTISEED_PILOT_V1', '-cluster-uid', plan['cluster']['cluster_uid'], '-tolerances', plan['q01_tolerances']['path']]
    if queues is True:
        argv.append('-queues-declared')
    elif queues is not False:
        argv.append('[-queues-declared iff the materialized world.json declares queues: %s]' % queues)
    return argv


def check_argv(plan, name, *args):
    return [PYTHON, '-I', '-B', plan['checks_toolchain'][name]['path']] + list(args)


def manifest_path(plan):
    return os.path.join(plan['episode']['stage_dir'], 'run', 'dataset', plan['episode']['episode_id'] + '.json')


def remediation_argv(plan):
    """The R-REM-1 checker call (EXECUTOR_REMEDIATION only: the family cases)."""
    return check_argv(plan, 'remediation_check', manifest_path(plan), '--mode', 'true', '--episode-id', plan['episode']['episode_id'],
                      '--catalogue-digest', plan['remediation_catalogue_digest'])


INDEPENDENT_EVAL_NEEDS = (
    'ops/factory/admission/lr_independent_eval.py verify <root> --release C12|C13 cannot judge a V2 stage: it needs a V1-shaped case root '
    '(ROOT_LAYOUT: D9-ROOT-BINDING.json, control/LEDGER-HEAD.json, epochs/E0001/SCHEDULE.json, an arena.factory.production-ledger.v1 '
    'ledger/ with SLOT_SELECTED/SLOT_PLANNED/GATE_A_VERDICT/STAGE_SEALED/EXTERNAL_DQ_VERDICT/GATE_A_QUIESCENCE/GENERATION_CLOSED), a '
    'release record LR/approved/<C12|C13>/RELEASE.json + SOURCE-MANIFEST (no V2 release is registered), a supervisor draft CASE-RESULT, '
    'the controller GATE-A envelope/verdict copy and experiment truth (not produced without ARENA_FACTORY_V4_CONTEXT). A V2 port must '
    'read SMOKE-LEDGER.jsonl and PLAN.json instead; until then R2-6 AGREE is a first-case human review item.')


def conformance(plan):
    """C-A4-2: each bound check -> the exact V2 command that runs it -> the record (and sha256) it is judged by."""
    e, t, ct, b = plan['episode'], plan['toolchain'], plan['checks_toolchain'], plan['binaries']
    g, st, priv = e['gate_a_dir'], e['stage_dir'], e['evaluator_private']
    seal_file = os.path.join(priv, 'external-dq', 'STAGE-SEAL.sha256')
    dq, el = dq_argv(plan, seal_file)
    R = []

    def row(check, binding, command, record, record_sha, status='RUN'):
        R.append({'check': check, 'binding': binding, 'command': command if isinstance(command, str) else ' '.join(command),
                  'record': record, 'record_sha256': record_sha, 'status': status})
    sr = plan['seed_record']
    row('seed', 'C-A3-4 / C-A4-3: derived candidate, claimed at plan, consumed at E2 start', 'seeds.Ledger.claim / consume (%s)' % sr['derivation'],
        sr['ledger'], 'domain %s' % sr['domain_sha256'], 'RUN' if sr['domain_status'] == 'ADOPTED' else 'BLOCKED: domain not ADOPTED')
    row('Gate-A (in-slot, fresh, world-bound)', 'FO-1 r2 episode shape; qual_driver_v6_def010 + arena-gate qualify',
        [PYTHON, '-I', '-B', t['runner']['path'], os.path.join(g, 'config', 'RUNNER.json'), plan['files'][os.path.join(g, 'config', 'RUNNER.json')]],
        os.path.join(g, 'receipts', ACTUATOR + '.json'), '<produced; QUALIFIED + V2 binding required>')
    for stage, name in ((g, 'Gate-A'), (st, 'episode')):
        row('guard v4 (%s stage)' % name, 'guardbridge pin %s' % t['guard']['sha256'], 'runner.py starts %s %s/config/RUNNER.json' % (t['guard']['path'], stage),
            os.path.join(stage, 'state', 'GUARD-RESULT.json'), '<produced; EXPERIMENT_EXITED + cleanup_verified>')
        row('freshness C-1 (%s stage)' % name, '%s %s (exporter v3)' % (FRESHNESS_POLICY, FRESHNESS_POLICY_SHA),
            check_argv(plan, 'freshness', 'assess', stage, FRESHNESS_POLICY), os.path.join(stage, 'prometheus-export', 'SCRAPE-TIMESTAMPS.json'),
            'tool %s' % ct['freshness']['sha256'])
        row('trace collection (%s stage)' % name, 'GO-1B B-1', check_argv(plan, 'trace_check', stage), os.path.join(stage, 'state', 'GUARD-LEDGER.jsonl'),
            'tool %s' % ct['trace_check']['sha256'])
    row('freshness C-2 (completed stages)', '%s %s' % (FRESHNESS_POLICY, FRESHNESS_POLICY_SHA), check_argv(plan, 'freshness', 'stages', e['smoke_dir']),
        e['smoke_dir'], 'tool %s' % ct['freshness']['sha256'])
    row('Q01 (C12 v2 record, F06 binding)', 'C-A4-1: pinned path + sha; any other file refused', q01_argv(plan), plan['q01_tolerances']['path'],
        plan['q01_tolerances']['sha256'])
    row('DQ v4 stage evidence', 'dq_v4 pins (dq-adoption a6da8a50)', dq, os.path.join(priv, 'external-dq', 'out', 'dq.json'), 'tool %s' % t['dq_v4']['sha256'])
    row('DQ v4 training eligibility', 'dq_v4 pins', el, os.path.join(priv, 'external-dq', 'out', 'eligibility.json'), 'tool %s' % t['eligibility_v4']['sha256'])
    if EXECUTOR_REMEDIATION:
        row('R-REM-1 (1a/1b/1f + mode)', 'remediation_check.py; release catalogue digest', remediation_argv(plan), manifest_path(plan),
            'catalogue %s; tool %s' % (plan['remediation_catalogue_digest'], ct['remediation_check']['sha256']))
        row('remediation evidence (M3 acceptance)', 'review M3: REMEDIATION_FINISHED SUCCEEDED, rollout_undo, RECOVERY_VERIFIED',
            'LiveRun.episode_result_checks', manifest_path(plan), '<produced>')
    else:
        row('no executor remediation', 'the Python connector is the only executor: the manifest carries no remediation report; '
            'recovery by experiment restoration (RECOVERY_VERIFIED)', 'LiveRun.episode_result_checks', manifest_path(plan), '<produced>')
    row('cleanup', 'no arena-* namespace, no leftover PV, guard cleanup_verified', 'kubectl get ns / get pv -o json (read-only); GUARD-RESULT',
        os.path.join(e['smoke_dir'], 'SMOKE-RESULT.json'), '<produced>')
    row('custody (seals)', 'custody.SealSlot + Reverify; local only', [plan['plan_tools']['stage-seal']['path'], g] , g + '.SEAL.sha256', '<produced>',
        'RUN (local seals); off-VM custody upload NOT RUN in V2')
    row('custody (episode seal)', 'custody.SealSlot + Reverify', [plan['plan_tools']['stage-seal']['path'], st], st + '.SEAL.sha256', '<produced>')
    row('independent evaluation AGREE', 'FO-1 r2 R2-6', 'ops/factory/admission/lr_independent_eval.py verify ...', '-', '-',
        'NOT RUNNABLE ON A V2 STAGE: ' + INDEPENDENT_EVAL_NEEDS)
    row('FO-ADMIT-0 export separation', 'FO_IN_PAIRED_EXPORT never; dataset_role FAULT_ONLY_EVALUATION',
        [PYTHON, '-I', '-B', os.path.join(HERE, 'f06_smoke.py'), 'import', '--plan', e['smoke_dir']],
        os.path.join(V2_ROOT, 'experiments', experiment_id(plan), 'EPISODE.json'), 'labels %s' % json.dumps(plan['fo_labels'], sort_keys=True))
    row('F07/F08 queue admission', 'R-5 C-4', '-', '-', '-', 'NOT_APPLICABLE (F06)')
    return R


def experiment_id(plan):
    return 'v2-smoke-f06-%s' % plan['seed_record']['case_id']


def steps(plan):
    """The ordered smoke: [(id, kind, title, payload)]. The live executor runs exactly these ids in this order (LiveRun.HANDLERS)."""
    e, t, b = plan['episode'], plan['toolchain'], plan['binaries']
    g, st, priv, sdir = e['gate_a_dir'], e['stage_dir'], e['evaluator_private'], e['smoke_dir']
    rc_path = os.path.join(g, 'config', 'RUNNER.json')
    rc_sha = plan['files'][rc_path]
    kctl = [KUBECTL, '--context', KUBE_CONTEXT]
    ex = [PYTHON, '-I', '-B', t['export_prom']['path']]
    seal_file = os.path.join(priv, 'external-dq', 'STAGE-SEAL.sha256')
    dq, el = dq_argv(plan, seal_file)
    S = []
    add = lambda *x: S.append(x)  # noqa: E731
    add('lock', 'lock', 'take the V2 single-writer flock %s (LOCK_EX|LOCK_NB; held to the end; refused if held)' % V2_LOCK, V2_LOCK)
    add('ledger', 'ledger', 'open SMOKE-LEDGER.jsonl (append-only, hash-chained; an existing ledger refuses: never retried)', os.path.join(sdir, 'SMOKE-LEDGER.jsonl'))
    add('tools', 'check', 'every binary / planning tool / stage tool / check tool / Q01 record re-hashed against the plan and the release (M1)', 'verify_tools')
    add('preflight-1', 'check', 'preflight (read-only; any FAIL fails the smoke)', 'preflight_checks')
    add('gate-a.go', 'write', 'Gate-A operator GO (from the authorization)', (os.path.join(g, 'config', 'OPERATOR-GO.json'),
        gate_a_go(plan, '<sha256 of the authorization file>', '<authorization operator>', rc_sha)))
    add('gate-a.runner', 'run', 'Gate-A stage: runner.py -> qual_driver_v6_def010.py (arena-ctl deploy, arena-gate qualify, destroy) + guard v4',
        {'argv': [PYTHON, '-I', '-B', t['runner']['path'], rc_path, rc_sha], 'cwd': g, 'log': os.path.join(g, 'runner-stdout.log'),
         'env': base_env(), 'timeout_s': STEP_TIMEOUT_S['gate_a'], 'on_stop_or_timeout': 'one SIGINT to the runner.py process group, wait %d s' % RUNNER_TEARDOWN_S,
         'writes': [os.path.join(g, 'RUNNER-START-TIME'), os.path.join(g, 'RUNNER-END-TIME')]})
    add('gate-a.guard', 'wait', 'Gate-A guard exited (state/PIDS.json guard pid; bound %d s)' % GUARD_BOUND_S, os.path.join(g, 'state', 'PIDS.json'))
    add('gate-a.result', 'check', 'Gate-A complete (d9live stageResult.complete) and receipt QUALIFIED for %s / target/%s / %s bound to the V2 arena-gate + cluster'
        % (ACTUATOR, e['gate_a_episode_id'], json.dumps(plan['params'])), [os.path.join(g, 'state', 'RESULT.json'), os.path.join(g, 'receipts', ACTUATOR + '.json')])
    add('gate-a.export', 'run', 'Gate-A Prometheus export', {'argv': ex + [e['gate_a_namespace'], '<gate-a RUNNER-START-TIME>', '<gate-a RUNNER-END-TIME>',
        os.path.join(g, 'prometheus-export'), KUBE_CONTEXT, plan['cluster']['cluster_uid']], 'log': os.path.join(g, 'export.log'), 'timeout_s': STEP_TIMEOUT_S['export']})
    add('gate-a.freshness', 'run', 'Gate-A freshness C-1 (%s)' % FRESHNESS_POLICY, {'argv': check_argv(plan, 'freshness', 'assess', g, FRESHNESS_POLICY),
        'stdout': os.path.join(priv, 'checks', 'gate-a-freshness.json'), 'timeout_s': STEP_TIMEOUT_S['inspect']})
    add('gate-a.trace', 'run', 'Gate-A trace collection', {'argv': check_argv(plan, 'trace_check', g), 'stdout': os.path.join(priv, 'checks', 'gate-a-trace.json'),
        'timeout_s': STEP_TIMEOUT_S['inspect']})
    add('gate-a.seal', 'run', 'seal the Gate-A stage', {'argv': [plan['plan_tools']['stage-seal']['path'], g], 'timeout_s': STEP_TIMEOUT_S['seal'],
        'writes': [os.path.join(g, 'SHA256SUMS'), g + '.SEAL.sha256']})
    add('gate-a.verdict', 'ledger', 'GATE_A_VERDICT (its instant is the gap origin and Q01 -gate-a-end)', 'QUALIFIED, receipt sha256, seal sha256, attempt id')
    add('credentials', 'write', 'credentials/F-BAD-DEPLOY.json = byte copy of the sealed Gate-A receipt (0444)', (os.path.join(st, 'credentials', ACTUATOR + '.json'), '<copy>'))
    add('gap', 'wait', 'Gate-A -> episode gap: wait until GATE_A_VERDICT + %d s (Q01 min 120 s + 5 s margin), STOP polled every %d s; refused '
        'if more than %d s elapsed' % (GATE_A_GAP_S, POLL_S, GATE_A_GAP_MAX_S), GATE_A_GAP_S)
    add('preflight-2', 'check', 'preflight again (own V2 lock excepted)', 'preflight_checks')
    add('episode.config', 'write', 'episode run tree + LAUNCH.json + BAD-DEPLOY-ALLOWANCE.json + RUNNER.json + OPERATOR-GO.json', (os.path.join(st, 'config', 'LAUNCH.json'),
        {'LAUNCH.json': launch_config(plan), 'RUNNER.json': episode_runner_config(plan, '<sha256 of LAUNCH.json>', '<receipt sha>'),
         'run tree (0700, must not exist)': [os.path.join(st, 'run')] + [os.path.join(st, 'run', d) for d in RUN_DIRS]}))
    add('seed.consume', 'ledger', 'SEED-LEDGER CONSUME of seed %d (%s) at E2 start; refused unless CLAIMED' % (plan['seed'], plan['seed_record']['case_id']),
        plan['seed_record']['ledger'])
    add('episode.runner', 'run', 'EPISODE: runner.py -> launch_v2.py (receipt bundle, admit-tool admission) -> execv arena-gate run %s' % SCENARIO,
        {'argv': [PYTHON, '-I', '-B', t['runner']['path'], os.path.join(st, 'config', 'RUNNER.json'), '<sha256 of episode RUNNER.json>'], 'cwd': st,
         'log': os.path.join(st, 'runner-stdout.log'), 'env': base_env(),
         'arena_gate_argv': [b['arena-gate']['path'], 'run', SCENARIO, os.path.join(st, 'receipts'), e['episode_id'], str(plan['seed']), ACTUATOR],
         'experiment_env': episode_env(plan), 'timeout_s': STEP_TIMEOUT_S['episode'],
         'on_stop_or_timeout': 'one SIGINT to the runner.py process group, wait %d s' % RUNNER_TEARDOWN_S})
    add('episode.guard', 'wait', 'episode guard exited (bound %d s)' % GUARD_BOUND_S, os.path.join(st, 'state', 'PIDS.json'))
    add('episode.result', 'check', 'episode result: RESULT complete; manifest present with no executor remediation report; journal '
        'RECOVERY_VERIFIED/RECOVERED; recovery class RECOVERED; GUARD-RESULT EXPERIMENT_EXITED + cleanup_verified; guard ledger ends '
        'GUARD_FINISHED', [os.path.join(st, 'state', 'RESULT.json'), manifest_path(plan)])
    add('episode.export', 'run', 'episode Prometheus export', {'argv': ex + [e['namespace'], '<RUNNER-START-TIME>', '<RUNNER-END-TIME>',
        os.path.join(st, 'prometheus-export'), KUBE_CONTEXT, plan['cluster']['cluster_uid']], 'log': os.path.join(st, 'export.log'), 'timeout_s': STEP_TIMEOUT_S['export']})
    add('episode.freshness', 'run', 'episode freshness C-1', {'argv': check_argv(plan, 'freshness', 'assess', st, FRESHNESS_POLICY),
        'stdout': os.path.join(priv, 'checks', 'episode-freshness.json'), 'timeout_s': STEP_TIMEOUT_S['inspect']})
    add('episode.trace', 'run', 'episode trace collection', {'argv': check_argv(plan, 'trace_check', st), 'stdout': os.path.join(priv, 'checks', 'episode-trace.json'),
        'timeout_s': STEP_TIMEOUT_S['inspect']})
    if EXECUTOR_REMEDIATION:
        add('remediation-check', 'run', 'R-REM-1 checker (CONFORMANT required)', {'argv': remediation_argv(plan),
            'stdout': os.path.join(priv, 'checks', 'R-REM-1.json'), 'timeout_s': STEP_TIMEOUT_S['inspect']})
    add('brain', 'run', 'Brain plane: episode-inspect --brain-safe (outside the stage)', {'argv': [b['episode-inspect']['path'], '--brain-safe',
        os.path.join(st, 'run', 'archive'), e['episode_id']], 'stdout': os.path.join(sdir, 'brain', 'BRAIN-VIEW.json'), 'timeout_s': STEP_TIMEOUT_S['inspect']})
    add('evaluator-view', 'run', 'evaluator view (private)', {'argv': [b['episode-inspect']['path'], '--evaluator', os.path.join(st, 'run', 'archive'), e['episode_id']],
        'stdout': os.path.join(priv, 'EVALUATOR-VIEW.json'), 'timeout_s': STEP_TIMEOUT_S['inspect']})
    add('episode.seal', 'run', 'seal the episode stage; copy the pin to external-dq/STAGE-SEAL.sha256', {'argv': [plan['plan_tools']['stage-seal']['path'], st],
        'timeout_s': STEP_TIMEOUT_S['seal'], 'writes': [os.path.join(st, 'SHA256SUMS'), st + '.SEAL.sha256', seal_file]})
    add('freshness-c2', 'run', 'freshness C-2 over the completed stages', {'argv': check_argv(plan, 'freshness', 'stages', sdir),
        'stdout': os.path.join(priv, 'checks', 'freshness-c2.json'), 'timeout_s': STEP_TIMEOUT_S['inspect']})
    add('dq', 'run', 'DQ v4 stage evidence', {'argv': dq, 'timeout_s': STEP_TIMEOUT_S['dq']})
    add('eligibility', 'run', 'DQ v4 training eligibility', {'argv': el, 'timeout_s': STEP_TIMEOUT_S['dq']})
    add('q01', 'run', 'Q01 (cmd/quiescence-eval, C12 v2 record pinned; any other file refused)', {'argv': q01_argv(plan),
        'stdout': os.path.join(priv, 'q01', 'Q01-VERDICT.json'), 'timeout_s': STEP_TIMEOUT_S['q01']})
    add('import', 'run', 'V2 store measurement, FO-ADMIT-0 labels (dataset_role FAULT_ONLY_EVALUATION; never paired); under the held V2 lock',
        {'argv': ['(in-process) import_smoke'], 'writes': [os.path.join(V2_ROOT, 'experiments', experiment_id(plan)), os.path.join(V2_ROOT, 'private', experiment_id(plan))]})
    add('cleanup', 'check', 'cleanup verification (always, also after a failure): no arena-* namespace, no PV bound to one, no arena process, '
        'guard cleanup_verified', [kctl + ['get', 'namespaces', '-o', 'jsonpath={.items[*].metadata.name}'], kctl + ['get', 'pv', '-o', 'json'],
                                  'arena processes (/proc)', 'GUARD-RESULT.json of every started stage'])
    add('result', 'write', 'SMOKE-RESULT.json (COMPLETE only if every step and check passed; else FAILED, never retried); release the V2 lock',
        (os.path.join(sdir, 'SMOKE-RESULT.json'), {'outcome': 'COMPLETE|FAILED', 'reasons': [], 'ledger_head_sha256': '<head>'}))
    return S


def base_env():
    """The environment every child starts from (runner.py overlays RUNNER.json experiment_env on it): nothing inherited."""
    return {'PATH': '/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin', 'HOME': H, 'LANG': 'C.UTF-8'}


def print_steps(plan, plan_sha, out=sys.stdout, written=False):
    w = out.write
    sr = plan['seed_record']
    w('# FACTORY-V2 F06 SMOKE DRY RUN  (nothing below was executed; nothing was written%s)\n' % (' except the plan' if written else ''))
    w('# case %s  seed %d (derived: %s; %d skipped candidates)  plan sha256 %s\n' % (sr['case_id'], plan['seed'], sr['derivation'], len(sr['skipped_candidates']), plan_sha))
    for x in sr['skipped_candidates']:
        w('#   skipped c=%d seed %d: %s\n' % (x['c'], x['seed'], x['reason']))
    w('# release %s (%s); target %s (expected %.4f rps; %d eligible; %s)\n' % (plan['release']['short'], plan['revision'], plan['target']['service'],
                                                                             plan['target']['expected_rps'], plan['v2_target']['eligible_targets'], plan['v2_target']['order']))
    w('# episode %s  gate-a world %s\n' % (plan['episode']['episode_id'], plan['episode']['gate_a_episode_id']))
    if plan['blockers']:
        w('# BLOCKERS (plan not writable, run --live refuses):\n')
        for x in plan['blockers']:
            w('#   - %s\n' % x)
    w('\n## CONFORMANCE (check -> command -> record sha)\n')
    for r in plan['conformance']:
        w('  - %s [%s]\n      binding: %s\n      command: %s\n      record:  %s  (%s)\n' % (r['check'], r['status'], r['binding'], r['command'], r['record'], r['record_sha256']))
    w('\n## plan files (written by `plan`; sha256)\n')
    for p, h in plan['files'].items():
        w('  %s  %s\n' % (h, p))
    for d, s in plan['toolchain_copies'].items():
        w('  copy %s -> %s\n' % (s, d))
    w('  %s (this record)\n' % os.path.join(plan['episode']['smoke_dir'], 'PLAN.json'))
    w('\n## changed fields vs the V1 template (%d)\n' % len(plan['changed_fields']))
    for c in plan['changed_fields']:
        w('  %s :: %s\n      v1 %s\n      v2 %s\n' % (c['file'], c['field'], json.dumps(c['v1'])[:300], json.dumps(c['v2'])[:300]))
    w('\n## steps (the live executor runs exactly these, in order; STOP polled every %d s during each process step)\n' % POLL_S)
    for i, (sid, kind, title, payload) in enumerate(steps(plan), 1):
        w('\n[%02d] %s %s: %s\n' % (i, sid, kind.upper(), title))
        if kind == 'write':
            path, content = payload
            w('  WRITE %s (write-once 0444)\n' % path)
            body = content if isinstance(content, str) else json.dumps(content, indent=2, sort_keys=True)
            for ln in body.splitlines():
                w('    | %s\n' % ln)
        elif kind == 'run':
            for k, v in payload.items():
                if k in ('env', 'experiment_env'):
                    w('  %s\n' % ('ENV (child)' if k == 'env' else 'EXPERIMENT ENV (RUNNER.json experiment_env)'))
                    for ek, ev in sorted(v.items()):
                        w('    %s=%s\n' % (ek, ev))
                elif k in ('argv', 'arena_gate_argv'):
                    w('  %s %s\n' % ('ARGV' if k == 'argv' else 'EXECV', ' '.join(v)))
                else:
                    w('  %s %s\n' % (k.upper(), v if not isinstance(v, list) else ' '.join(v)))
        elif kind == 'check' and isinstance(payload, list):
            for c in payload:
                w('  %s\n' % (' '.join(c) if isinstance(c, list) else c))
        else:
            w('  %s\n' % payload)


# ---------------------------------------------------------------- live gate

def verify_authorization(path, plan, plan_sha):
    raw = read_bytes(path)
    a = json.loads(raw)
    why = []
    if a.get('schema') != AUTH_SCHEMA:
        why.append('schema %r' % a.get('schema'))
    if a.get('plan_sha256') != plan_sha:
        why.append('plan_sha256 %r is not this plan %s' % (a.get('plan_sha256'), plan_sha))
    if a.get('seed') != plan['seed']:
        why.append('seed %r is not the plan seed %d' % (a.get('seed'), plan['seed']))
    if a.get('cluster_uid') != plan['cluster']['cluster_uid']:
        why.append('cluster_uid %r is not the plan cluster %s' % (a.get('cluster_uid'), plan['cluster']['cluster_uid']))
    # No named operator (Rule 4) and no pin of f06_smoke.py's own bytes (Rule 6): the authorization binds the plan, the seed and
    # the owned cluster. Under EXECUTOR_REMEDIATION it still names the R-REM-1 checker bytes (review r2 m11).
    here = os.path.dirname(os.path.abspath(__file__))
    pinned = []
    if EXECUTOR_REMEDIATION:
        if a.get('factory_auto_remediation') != 'true':
            why.append('the authorization does not name factory_auto_remediation "true"')
        pinned.append(('remediation_check_sha256', os.path.join(os.path.dirname(here), 'remediation_check.py')))
        pin = ((plan.get('checks_toolchain') or {}).get('remediation_check') or {}).get('sha256')
        if a.get('remediation_check_sha256') != pin:  # delta review r3 m11: tie the authorization to the plan copy that runs
            why.append('remediation_check_sha256 %r is not the plan toolchain copy %r' % (a.get('remediation_check_sha256'), pin))
    for key, rel in pinned:
        try:
            cur = sha_bytes(read_bytes(rel))
        except OSError:
            cur = None
        if a.get(key) != cur:
            why.append('%s %r is not the running %s (%s)' % (key, a.get(key), os.path.basename(rel), cur))
    if why:
        raise Refused('authorization refused: ' + '; '.join(why))
    return a, sha_bytes(raw)


def live_gate(args, plan, plan_sha, preflight=None):
    """Every precondition of a live run. Returns (authorization, its sha256). Raises Refused."""
    if not args.authorization:
        raise Refused('--live needs --authorization FILE naming the plan sha256, seed and cluster uid')
    auth, auth_sha = verify_authorization(args.authorization, plan, plan_sha)
    if plan['blockers']:
        raise Refused('the plan has blockers: %s' % '; '.join(plan['blockers']))
    bad = verify_tools(plan)
    if bad:
        raise Refused('tools: ' + '; '.join(bad))
    fails = [c for c in (preflight or preflight_checks)(plan) if not c[1]]
    if fails:
        raise Refused('preflight: ' + '; '.join('%s (%s)' % (c[0], c[2]) for c in fails))
    return auth, auth_sha


# ---------------------------------------------------------------- live executor (B1)

class StepFailed(Exception):
    pass


class SmokeLedger:
    """Append-only, hash-chained SMOKE-LEDGER.jsonl (runner.py's ledger rule: previous_sha256 = sha256 of the previous line)."""
    SCHEMA = 'arena.v2.smoke-ledger.v1'

    def __init__(self, path, now):
        guard_write_path(path)
        if os.path.lexists(path):
            raise Refused('%s exists: this smoke was already attempted; never retried' % path)
        os.makedirs(os.path.dirname(path), 0o700, exist_ok=True)
        self.path, self.now, self.prev, self.seq = path, now, '', 0
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        os.close(fd)

    def record(self, event, step='', **data):
        self.seq += 1
        ev = {'schema': self.SCHEMA, 'seq': self.seq, 'previous_sha256': self.prev, 'at': self.now_iso(), 'event': event, 'step': step, 'data': data}
        raw = (json.dumps(ev, separators=(',', ':'), sort_keys=True) + '\n').encode()
        self.prev = sha_bytes(raw)
        fd = os.open(self.path, os.O_WRONLY | os.O_APPEND | os.O_NOFOLLOW)
        try:
            os.write(fd, raw)
            os.fsync(fd)
        finally:
            os.close(fd)
        return ev

    def now_iso(self):
        return datetime.datetime.fromtimestamp(self.now(), datetime.timezone.utc).isoformat()


def verify_smoke_ledger(path):
    prev, n = '', 0
    with open(path, 'rb') as f:
        for raw in f:
            ev = json.loads(raw)
            n += 1
            if ev.get('previous_sha256') != prev or ev.get('seq') != n:
                return False, n
            prev = sha_bytes(raw)
    return True, n


class StopWatch:
    """V2 STOP present -> stop. A V1 STOP (global or any LR root's control/STOP) stops the smoke only if it APPEARS or CHANGES after
    the smoke started: V1 is frozen with STOPs in place before the smoke may run, so a pre-existing V1 STOP is the freeze, and a new
    one is an operator emergency stop."""

    lock_holders = staticmethod(lambda path: proc_locks_holders(path))

    def __init__(self):
        self.base = self.snapshot()

    @staticmethod
    def snapshot():
        out = {}
        import glob as _glob
        for p in list(V1_STOP_PATHS) + sorted(_glob.glob(V1_STOP_GLOB)):
            try:
                st = os.stat(p)
                out[p] = (st.st_mtime_ns, st.st_size, st.st_ino)
            except OSError:
                out[p] = None
        return out

    def reason(self):
        if os.path.lexists(V2_STOP):
            return 'V2 STOP %s' % V2_STOP
        cur = self.snapshot()
        for p in sorted(set(cur) | set(self.base)):  # a globbed STOP that vanished is absent from cur: compare the union
            v = cur.get(p)
            if self.base.get(p) != v:
                return 'V1 STOP %s %s (V1 freeze marker changed)' % (p, 'disappeared' if v is None else 'appeared or changed')
        held = self.lock_holders(V1_LOCK)
        if held:
            return 'V1 writer lock %s is held by %s (single-writer violated)' % (V1_LOCK, held)
        return None


def pid_alive(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    try:
        with open('/proc/%d/stat' % pid) as f:
            return f.read().split(')')[-1].split()[0] != 'Z'
    except OSError:
        return False


def stage_complete(result):
    """d9live stageResult.complete on RESULT.json (runner err handled by the caller)."""
    g = result.get('guard') or {}
    return (result.get('result') == 'COMPLETE' and g.get('outcome') == 'EXPERIMENT_EXITED' and g.get('cleanup_verified') is True
            and result.get('namespace_present_after') is False and result.get('aborted') is False)


def episode_result_problems(plan):
    """The post-E2 result checks (review B1 / M3). Returns a list of problems (empty = PASS)."""
    st, ep = plan['episode']['stage_dir'], plan['episode']['episode_id']
    why = []

    def jload(p):
        try:
            return load(p)
        except (OSError, ValueError) as e:
            why.append('%s: %s' % (p, e))
            return None
    res = jload(os.path.join(st, 'state', 'RESULT.json'))
    if res is not None and not stage_complete(res):
        why.append('RESULT.json is not complete: result %r guard %r namespace_present_after %r aborted %r' % (
            res.get('result'), res.get('guard'), res.get('namespace_present_after'), res.get('aborted')))
    m = jload(manifest_path(plan))
    if m is not None:
        # The Python connector is the only executor: an episode whose manifest reports an executor remediation is not this
        # smoke (the episode recovers by experiment restoration alone).
        if 'remediation' in m:
            why.append('manifest carries an executor remediation report %r; the Python connector is the only executor' % m.get('remediation'))
        if (m.get('decision') or {}).get('recovery_class') != 'RECOVERED':
            why.append('manifest recovery class %r' % (m.get('decision') or {}).get('recovery_class'))
        faults = (m.get('phases') or {}).get('faults') or []
        if not faults or (faults[0].get('recovery') or {}).get('criterion') != 'RECOVERED':
            why.append('manifest fault recovery criterion is not RECOVERED')
    j = jload(os.path.join(st, 'run', 'journal', ep, ACTUATOR + '.json'))
    if j is not None and (j.get('state') != 'RECOVERY_VERIFIED' or j.get('recovery') != 'RECOVERED'):
        why.append('journal state %r recovery %r (RECOVERY_VERIFIED / RECOVERED required)' % (j.get('state'), j.get('recovery')))
    why += guard_problems(st)
    return why


def guard_problems(stage):
    why = []
    try:
        gr = load(os.path.join(stage, 'state', 'GUARD-RESULT.json'))
    except (OSError, ValueError) as e:
        return ['GUARD-RESULT.json: %s' % e]
    if gr.get('outcome') != 'EXPERIMENT_EXITED' or gr.get('cleanup_verified') is not True:
        why.append('%s guard outcome %r cleanup_verified %r' % (stage, gr.get('outcome'), gr.get('cleanup_verified')))
    try:
        lines = [json.loads(x) for x in read_bytes(os.path.join(stage, 'state', 'GUARD-LEDGER.jsonl')).splitlines() if x.strip()]
    except (OSError, ValueError) as e:
        return why + ['GUARD-LEDGER.jsonl: %s' % e]
    if not lines or lines[-1].get('stage') != 'GUARD_FINISHED':
        why.append('%s guard ledger does not end with GUARD_FINISHED' % stage)
    return why


def queues_declared(stage):
    """-queues-declared from the deployed world (production.WorldDeclaresQueues: len(world.queues) > 0), read from the sealed
    materialized world artifact's world.json. None when it cannot be determined (Q01 is then not run: never guessed)."""
    import base64
    import glob as _glob
    arts = sorted(_glob.glob(os.path.join(stage, 'run', 'world-artifacts', 'worlds', 'materialized-*.json')))
    if len(arts) != 1:
        return None
    try:
        w = json.loads(base64.b64decode(load(arts[0])['WorldFiles']['world.json']))
    except (OSError, ValueError, KeyError, TypeError):
        return None
    q = w.get('queues')
    return bool(q) if isinstance(q, list) or q is None else None


class LiveRun:
    """The live smoke executor (review B1). Runs steps(plan) in order: the V2 flock held throughout, every step START/END in the
    hash-chained SMOKE-LEDGER, STOP polled every POLL_S s while a process runs (one SIGINT to its process group, then its own teardown
    bound; never SIGKILL, never a retry), per-step timeouts on the same path, the production Gate-A gap, result checks after each
    stage; any deviation marks the smoke FAILED and the cleanup verification still runs."""

    def __init__(self, plan, plan_sha, auth, auth_sha, popen=subprocess.Popen, run_cmd=sh, now=time.time, sleep=time.sleep,
                 killpg=os.killpg, alive=pid_alive, preflight=preflight_checks, procs=arena_processes, ledger=None, poll_s=POLL_S):
        self.plan, self.plan_sha, self.auth, self.auth_sha = plan, plan_sha, auth, auth_sha
        self.popen, self.run_cmd, self.now, self.sleep, self.killpg, self.alive = popen, run_cmd, now, sleep, killpg, alive
        self.preflight, self.procs, self.seed_ledger, self.poll_s = preflight, procs, ledger, poll_s
        self.ctx, self.failed, self.started_stages = {}, [], []
        self.sdir = plan['episode']['smoke_dir']

    # -- infrastructure
    def lock(self):
        guard_write_path(V2_LOCK)
        os.makedirs(os.path.dirname(V2_LOCK), exist_ok=True)
        fd = os.open(V2_LOCK, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            os.close(fd)
            raise Refused('the V2 writer lock %s is held by another process' % V2_LOCK)
        self.lock_fd = fd

    def unlock(self):
        fd = getattr(self, 'lock_fd', None)
        if fd is not None:
            fcntl.flock(fd, fcntl.LOCK_UN)
            os.close(fd)
            self.lock_fd = None

    def check_stop(self, step):
        r = self.stops.reason()
        if r:
            self.L.record('STOP_SEEN', step, reason=r)
            raise StepFailed('STOP: %s' % r)

    def verify_binary(self, argv):
        for group in ('binaries', 'plan_tools'):
            for name, b in self.plan[group].items():
                if argv and argv[0] == b['path'] and sha_file(b['path']) != b['sha256']:
                    raise StepFailed('%s no longer hashes to the plan pin %s' % (b['path'], b['sha256']))
        for ref in list(self.plan['toolchain'].values()) + list(self.plan['checks_toolchain'].values()):
            if ref['path'] in argv and sha_file(ref['path']) != ref['sha256']:
                raise StepFailed('%s no longer hashes to the plan pin %s' % (ref['path'], ref['sha256']))

    def run_proc(self, step, argv, timeout, teardown, cwd=None, log=None, stdout=None, env=None):
        """One supervised process. Returns its exit code; raises StepFailed on STOP / timeout (after the one SIGINT)."""
        self.check_stop(step)
        self.verify_binary(argv)
        env = env or base_env()
        self.L.record('START', step, argv=argv, env_keys=sorted(env), cwd=cwd, timeout_s=timeout)
        opened = []
        if stdout:
            for x in (stdout, stdout + '.stderr'):
                guard_write_path(x)
                os.makedirs(os.path.dirname(x), 0o700, exist_ok=True)
            fh, eh = open(stdout, 'xb'), open(stdout + '.stderr', 'xb')
            opened = [fh, eh]
        elif log:
            guard_write_path(log)
            os.makedirs(os.path.dirname(log), 0o700, exist_ok=True)
            fh = open(log, 'ab')
            eh, opened = subprocess.STDOUT, [fh]
        else:
            fh, eh = subprocess.DEVNULL, subprocess.DEVNULL
        t0, interrupted, t_int = self.now(), None, None
        try:
            p = self.popen(argv, cwd=cwd, env=env, stdout=fh, stderr=eh, start_new_session=True)
            while p.poll() is None:
                self.sleep(self.poll_s)
                if interrupted is None:
                    r = self.stops.reason()
                    if r:
                        interrupted = 'STOP: ' + r
                    elif self.now() - t0 > timeout:
                        interrupted = 'TIMEOUT after %d s (bound %d s)' % (self.now() - t0, timeout)
                    if interrupted:
                        self.killpg(p.pid, signal.SIGINT)
                        t_int = self.now()
                        self.L.record('SIGINT', step, pgid=p.pid, reason=interrupted, teardown_bound_s=teardown)
                elif self.now() - t_int > teardown:
                    self.L.record('TEARDOWN_BOUND_EXCEEDED', step, pgid=p.pid, waited_s=round(self.now() - t_int, 1),
                                  note='no SIGKILL: the guard (own session) owns cleanup; the cleanup verification decides')
                    break
            rc = p.poll()
        finally:
            for x in opened:
                x.close()
        outs = {}
        if stdout and os.path.isfile(stdout):
            outs[stdout] = sha_file(stdout)
        self.L.record('END', step, rc=rc, interrupted=interrupted, seconds=round(self.now() - t0, 1), outputs=outs)
        if interrupted:
            raise StepFailed('%s: %s' % (step, interrupted))
        return rc

    def wait_guard(self, step, stage):
        try:
            pid = int(load(os.path.join(stage, 'state', 'PIDS.json')).get('guard') or 0)
        except (OSError, ValueError):
            pid = 0
        t0 = self.now()
        while pid > 1 and self.alive(pid):
            if self.now() - t0 > GUARD_BOUND_S:
                self.L.record('GUARD_STILL_RUNNING', step, pid=pid, bound_s=GUARD_BOUND_S)
                raise StepFailed('%s: guard pid %d still running after %d s (never sealed or judged)' % (step, pid, GUARD_BOUND_S))
            self.sleep(self.poll_s)
        self.L.record('GUARD_EXITED', step, pid=pid, waited_s=round(self.now() - t0, 1))

    def write(self, step, path, raw, mode=0o444):
        write_once(path, raw, mode)
        self.L.record('WROTE', step, path=path, sha256=sha_bytes(raw))

    def stamp(self, path):
        self.write('stamp', path, (datetime.datetime.fromtimestamp(self.now(), datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ') + '\n').encode())

    # -- step handlers (ids == steps(plan) ids)
    def h_lock(self, sid):
        pass  # taken in execute() before the ledger exists

    def h_ledger(self, sid):
        pass  # opened in execute()

    def h_tools(self, sid):
        bad = verify_tools(self.plan)
        for ref in list(self.plan['toolchain'].values()) + list(self.plan['checks_toolchain'].values()):
            if not os.path.isfile(ref['path']) or sha_file(ref['path']) != ref['sha256']:
                bad.append('%s is not the plan pin %s' % (ref['path'], ref['sha256']))
        q = self.plan['q01_tolerances']
        if q['sha256'] != Q01_TOLERANCES_SHA or sha_file(q['path']) != q['sha256']:
            bad.append('Q01 record %s is not the pinned %s' % (q['path'], Q01_TOLERANCES_SHA))
        if bad:
            raise StepFailed('tools: ' + '; '.join(bad))

    def h_preflight(self, sid):
        res = self.preflight(self.plan, own_pids=(os.getpid(),))
        self.L.record('PREFLIGHT', sid, checks=[[n, ok, d] for n, ok, d in res])
        fails = [r for r in res if not r[1]]
        if fails:
            raise StepFailed('%s: %s' % (sid, '; '.join('%s (%s)' % (n, d) for n, ok, d in fails)))

    def h_gate_go(self, sid):
        g = self.plan['episode']['gate_a_dir']
        rc_path = os.path.join(g, 'config', 'RUNNER.json')
        go = dict(gate_a_go(self.plan, self.auth_sha, self.auth.get('operator'), self.plan['files'][rc_path]),
                  received_at=datetime.datetime.fromtimestamp(self.now(), datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ'))
        self.write(sid, os.path.join(g, 'config', 'OPERATOR-GO.json'), enc(go))

    def _stage_runner(self, sid, stage, rc_path, rc_sha, timeout):
        self.started_stages.append(stage)
        self.stamp(os.path.join(stage, 'RUNNER-START-TIME'))
        try:
            rc = self.run_proc(sid, [PYTHON, '-I', '-B', self.plan['toolchain']['runner']['path'], rc_path, rc_sha], timeout, RUNNER_TEARDOWN_S,
                               cwd=stage, log=os.path.join(stage, 'runner-stdout.log'))
        finally:
            self.ctx[stage + ':runner-end'] = True
        self.ctx[sid + ':rc'] = rc
        if rc != 0:
            raise StepFailed('%s: runner.py exit %r' % (sid, rc))

    def h_gate_runner(self, sid):
        g = self.plan['episode']['gate_a_dir']
        rc_path = os.path.join(g, 'config', 'RUNNER.json')
        self._stage_runner(sid, g, rc_path, self.plan['files'][rc_path], STEP_TIMEOUT_S['gate_a'])

    def h_gate_guard(self, sid):
        g = self.plan['episode']['gate_a_dir']
        self.wait_guard(sid, g)
        self.stamp(os.path.join(g, 'RUNNER-END-TIME'))

    def h_gate_result(self, sid):
        g, e, p = self.plan['episode']['gate_a_dir'], self.plan['episode'], self.plan
        why = []
        try:
            res = load(os.path.join(g, 'state', 'RESULT.json'))
            if not stage_complete(res):
                why.append('Gate-A RESULT not complete: %r' % {k: res.get(k) for k in ('result', 'guard', 'namespace_present_after', 'aborted')})
            rpath = os.path.join(g, 'receipts', ACTUATOR + '.json')
            rc = load(rpath)
            b = rc.get('binding') or {}
            params = {x['name']: x['value'] for x in rc.get('params', [])}
            if rc.get('result') != 'QUALIFIED' or rc.get('actuator_id') != ACTUATOR or rc.get('target_ref') != 'target/' + e['gate_a_episode_id'] \
                    or rc.get('provider_kind') != 'kubernetes' or params != p['params']:
                why.append('receipt is not QUALIFIED for %s / target/%s / %s' % (ACTUATOR, e['gate_a_episode_id'], p['params']))
            if (b.get('build') or {}).get('executable_sha256') != p['binaries']['arena-gate']['sha256'] or (b.get('build') or {}).get('vcs_revision') != p['revision'] \
                    or (b.get('build') or {}).get('vcs_modified') is not False or b.get('environment') != {'kube_context': KUBE_CONTEXT, 'cluster_uid': p['cluster']['cluster_uid']}:
                why.append('receipt binding is not the V2 arena-gate %s at %s on cluster %s' % (p['binaries']['arena-gate']['sha256'][:12], p['revision'][:12], p['cluster']['cluster_uid']))
            why += guard_problems(g)
            self.ctx.update(receipt_sha=sha_file(rpath), attempt=rc.get('qualification_episode_id'), gate_result_sha=sha_file(os.path.join(g, 'state', 'RESULT.json')))
        except (OSError, ValueError, KeyError, TypeError) as ex:
            why.append('Gate-A evidence unreadable: %r' % ex)
        self.L.record('CHECK', sid, problems=why)
        if why:
            raise StepFailed('%s: %s' % (sid, '; '.join(why)))

    def _export(self, sid, stage, namespace):
        start = read_bytes(os.path.join(stage, 'RUNNER-START-TIME')).decode().strip()
        end = read_bytes(os.path.join(stage, 'RUNNER-END-TIME')).decode().strip()
        argv = [PYTHON, '-I', '-B', self.plan['toolchain']['export_prom']['path'], namespace, start, end, os.path.join(stage, 'prometheus-export'),
                KUBE_CONTEXT, self.plan['cluster']['cluster_uid']]
        rc = self.run_proc(sid, argv, STEP_TIMEOUT_S['export'], SHORT_TEARDOWN_S, log=os.path.join(stage, 'export.log'))
        if rc != 0:
            raise StepFailed('%s: exporter exit %r' % (sid, rc))

    def _check_tool(self, sid, argv, stdout, fatal=True):
        """A bounded check process. A non-zero exit fails the smoke; before the episode it also stops it (fatal), after the episode
        stage the read-only evidence steps continue (record-and-continue, never a retry). STOP / timeout always stop it."""
        rc = self.run_proc(sid, argv, STEP_TIMEOUT_S['inspect'], SHORT_TEARDOWN_S, stdout=stdout)
        if rc != 0:
            msg = '%s: exit %r (see %s)' % (sid, rc, stdout)
            if fatal:
                raise StepFailed(msg)
            self.failed.append(msg)
        return rc

    def h_gate_export(self, sid):
        self._export(sid, self.plan['episode']['gate_a_dir'], self.plan['episode']['gate_a_namespace'])

    def h_gate_fresh(self, sid):
        g = self.plan['episode']['gate_a_dir']
        self._check_tool(sid, check_argv(self.plan, 'freshness', 'assess', g, FRESHNESS_POLICY), os.path.join(self.plan['episode']['evaluator_private'], 'checks', 'gate-a-freshness.json'))

    def h_gate_trace(self, sid):
        g = self.plan['episode']['gate_a_dir']
        self._check_tool(sid, check_argv(self.plan, 'trace_check', g), os.path.join(self.plan['episode']['evaluator_private'], 'checks', 'gate-a-trace.json'))

    def _seal(self, sid, stage):
        rc = self.run_proc(sid, [self.plan['plan_tools']['stage-seal']['path'], stage], STEP_TIMEOUT_S['seal'], SHORT_TEARDOWN_S,
                           stdout=os.path.join(self.sdir, 'seal-%s.out' % os.path.basename(stage)))
        pin = stage + '.SEAL.sha256'
        if rc != 0 or not os.path.isfile(pin):
            raise StepFailed('%s: seal exit %r, pin %s' % (sid, rc, 'present' if os.path.isfile(pin) else 'absent'))
        sum_ = read_bytes(pin).decode().strip()
        if sha_file(os.path.join(stage, 'SHA256SUMS')) != sum_:
            raise StepFailed('%s: SHA256SUMS is not the pinned seal' % sid)
        self.L.record('SEALED', sid, stage=stage, seal_sha256=sum_)
        return sum_

    def h_gate_seal(self, sid):
        self.ctx['gate_a_seal'] = self._seal(sid, self.plan['episode']['gate_a_dir'])

    def h_gate_verdict(self, sid):
        self.ctx['gate_a_verdict_at'] = self.now()
        ev = self.L.record('GATE_A_VERDICT', sid, state='QUALIFIED', receipt_sha256=self.ctx['receipt_sha'], seal_sha256=self.ctx['gate_a_seal'],
                           attempt_id=self.ctx['attempt'])
        self.ctx['gate_a_end'] = ev['at']

    def h_credentials(self, sid):
        e = self.plan['episode']
        raw = read_bytes(os.path.join(e['gate_a_dir'], 'receipts', ACTUATOR + '.json'))
        if sha_bytes(raw) != self.ctx['receipt_sha']:
            raise StepFailed('the sealed Gate-A receipt changed')
        self.write(sid, os.path.join(e['stage_dir'], 'credentials', ACTUATOR + '.json'), raw)

    def gap_elapsed(self):
        return self.now() - self.ctx['gate_a_verdict_at']

    def h_gap(self, sid):
        while self.gap_elapsed() < GATE_A_GAP_S:
            self.check_stop(sid)
            self.sleep(min(self.poll_s, max(0.0, GATE_A_GAP_S - self.gap_elapsed())))
        self.check_gap_max(sid)
        self.L.record('GAP_ELAPSED', sid, elapsed_s=round(self.gap_elapsed(), 1), required_s=GATE_A_GAP_S, max_s=GATE_A_GAP_MAX_S)

    def check_gap_max(self, sid):
        if self.gap_elapsed() > GATE_A_GAP_MAX_S:
            raise StepFailed('%s: %.0f s since GATE_A_VERDICT exceeds the %d s bound: the episode is refused (no retry)' % (sid, self.gap_elapsed(), GATE_A_GAP_MAX_S))

    def h_episode_config(self, sid):
        p, e = self.plan, self.plan['episode']
        st = e['stage_dir']
        for d in [os.path.join(st, 'run')] + [os.path.join(st, 'run', x) for x in RUN_DIRS]:
            guard_write_path(d)
            os.mkdir(d, 0o700)
        receipt_sha = self.ctx['receipt_sha']
        L = launch_config(p, receipt_sha=receipt_sha, attempt=self.ctx['attempt'], gate_result_sha=self.ctx['gate_result_sha'])
        lraw = enc(L)
        self.write(sid, os.path.join(st, 'config', 'LAUNCH.json'), lraw)
        allow = {'schema': 'arena.d9.bad-deploy-allowance.v1', 'classification': CLASSIFICATION, 'decision': 'GRANTED', 'episode_id': e['episode_id'],
                 'step': 'V2-F06-%s-EPISODE' % SLOT, 'target_service': p['target']['service'], 'gate_a_receipt_sha256': receipt_sha,
                 'resolved_allowance': {'container': 'arena-node', 'deployment': p['target']['service'], 'image_digest': p['runtime']['bad_digest'],
                                        'image_reference': p['runtime']['bad_reference']}, 'world_bundle_sha256': p['v2_target']['world_bundle_sha256']}
        self.write(sid, os.path.join(st, 'config', 'BAD-DEPLOY-ALLOWANCE.json'), enc(allow))
        rc = episode_runner_config(p, sha_bytes(lraw), receipt_sha)
        want = 'true' if EXECUTOR_REMEDIATION else ''
        if rc['experiment_env'].get(REMEDIATION_ENV) != want or rc['experiment_env'].get('ARENA_FACTORY_V4_CONTEXT') != '':
            raise StepFailed('episode RUNNER.json does not carry %s=%s with the production context cleared' % (REMEDIATION_ENV, want))
        rraw = enc(rc)
        self.write(sid, os.path.join(st, 'config', 'RUNNER.json'), rraw)
        self.ctx['episode_rc_sha'] = sha_bytes(rraw)
        go = dict(gate_a_go(p, self.auth_sha, self.auth.get('operator'), self.ctx['episode_rc_sha']), step='V2-F06-%s-EPISODE' % SLOT,
                  config_path=os.path.join(st, 'config', 'RUNNER.json'),
                  received_at=datetime.datetime.fromtimestamp(self.now(), datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ'),
                  scope='V2-F06-%s-EPISODE: one stage under the named V2 smoke authorization; never retried' % SLOT)
        self.write(sid, os.path.join(st, 'config', 'OPERATOR-GO.json'), enc(go))

    def h_seed_consume(self, sid):
        self.check_gap_max(sid)
        sr = self.plan['seed_record']
        led = self.seed_ledger or seed_ledger(load_seed_domain(sr['domain_path'], self.plan['revision']))
        try:
            ev = led.consume(self.plan['seed'], episode_ref=self.plan['episode']['episode_id'])
        except seeds.SeedRefused as ex:
            raise StepFailed('%s: %s' % (sid, ex))
        self.L.record('SEED_CONSUMED', sid, seed=self.plan['seed'], case_id=sr['case_id'], event_sha256=ev.get('sha256'))

    def h_episode_runner(self, sid):
        st = self.plan['episode']['stage_dir']
        self._stage_runner(sid, st, os.path.join(st, 'config', 'RUNNER.json'), self.ctx['episode_rc_sha'], STEP_TIMEOUT_S['episode'])

    def h_episode_guard(self, sid):
        st = self.plan['episode']['stage_dir']
        self.wait_guard(sid, st)
        self.stamp(os.path.join(st, 'RUNNER-END-TIME'))

    def h_episode_result(self, sid):
        why = episode_result_problems(self.plan)
        self.L.record('CHECK', sid, problems=why)
        if why:
            # Record-and-continue for the read-only evidence steps: the smoke is already FAILED, the evidence is still exported
            # and sealed for review (never a retry).
            self.failed.append('%s: %s' % (sid, '; '.join(why)))

    def h_episode_export(self, sid):
        self._export(sid, self.plan['episode']['stage_dir'], self.plan['episode']['namespace'])

    def h_episode_fresh(self, sid):
        st = self.plan['episode']['stage_dir']
        self._check_tool(sid, check_argv(self.plan, 'freshness', 'assess', st, FRESHNESS_POLICY), os.path.join(self.plan['episode']['evaluator_private'], 'checks', 'episode-freshness.json'), fatal=False)

    def h_episode_trace(self, sid):
        st = self.plan['episode']['stage_dir']
        self._check_tool(sid, check_argv(self.plan, 'trace_check', st), os.path.join(self.plan['episode']['evaluator_private'], 'checks', 'episode-trace.json'), fatal=False)

    def h_remediation(self, sid):
        self._check_tool(sid, remediation_argv(self.plan), os.path.join(self.plan['episode']['evaluator_private'], 'checks', 'R-REM-1.json'), fatal=False)

    def h_brain(self, sid):
        b, e = self.plan['binaries'], self.plan['episode']
        self._check_tool(sid, [b['episode-inspect']['path'], '--brain-safe', os.path.join(e['stage_dir'], 'run', 'archive'), e['episode_id']],
                         os.path.join(self.sdir, 'brain', 'BRAIN-VIEW.json'), fatal=False)

    def h_evaluator_view(self, sid):
        b, e = self.plan['binaries'], self.plan['episode']
        self._check_tool(sid, [b['episode-inspect']['path'], '--evaluator', os.path.join(e['stage_dir'], 'run', 'archive'), e['episode_id']],
                         os.path.join(e['evaluator_private'], 'EVALUATOR-VIEW.json'), fatal=False)

    def h_episode_seal(self, sid):
        e = self.plan['episode']
        sum_ = self._seal(sid, e['stage_dir'])
        self.write(sid, os.path.join(e['evaluator_private'], 'external-dq', 'STAGE-SEAL.sha256'), (sum_ + '\n').encode())

    def h_fresh_c2(self, sid):
        self._check_tool(sid, check_argv(self.plan, 'freshness', 'stages', self.sdir), os.path.join(self.plan['episode']['evaluator_private'], 'checks', 'freshness-c2.json'), fatal=False)

    def h_dq(self, sid):
        dq, _ = dq_argv(self.plan, os.path.join(self.plan['episode']['evaluator_private'], 'external-dq', 'STAGE-SEAL.sha256'))
        os.makedirs(os.path.dirname(dq[-1]), 0o700, exist_ok=True)
        rc = self.run_proc(sid, dq, STEP_TIMEOUT_S['dq'], SHORT_TEARDOWN_S, log=os.path.join(self.plan['episode']['evaluator_private'], 'external-dq', 'dq.log'))
        if rc != 0:
            self.failed.append('%s: DQ v4 exit %r' % (sid, rc))

    def h_eligibility(self, sid):
        _, el = dq_argv(self.plan, os.path.join(self.plan['episode']['evaluator_private'], 'external-dq', 'STAGE-SEAL.sha256'))
        rc = self.run_proc(sid, el, STEP_TIMEOUT_S['dq'], SHORT_TEARDOWN_S, log=os.path.join(self.plan['episode']['evaluator_private'], 'external-dq', 'eligibility.log'))
        if rc != 0:
            self.failed.append('%s: DQ v4 eligibility exit %r' % (sid, rc))

    def h_q01(self, sid):
        q = self.plan['q01_tolerances']
        if q['sha256'] != Q01_TOLERANCES_SHA or sha_file(q['path']) != Q01_TOLERANCES_SHA:
            raise StepFailed('%s: the Q01 record is not the pinned C12 v2 %s' % (sid, Q01_TOLERANCES_SHA))
        qd = queues_declared(self.plan['episode']['stage_dir'])
        if qd is None:
            self.failed.append('%s: -queues-declared undeterminable from the world artifact: Q01 not run' % sid)
            return
        out = os.path.join(self.plan['episode']['evaluator_private'], 'q01', 'Q01-VERDICT.json')
        if self._check_tool(sid, q01_argv(self.plan, self.ctx['gate_a_end'], qd), out, fatal=False) != 0:
            return
        v = load(out)
        if v.get('outcome') != 'PASS':
            self.failed.append('%s: Q01 outcome %r' % (sid, v.get('outcome')))

    def h_import(self, sid):
        xid = import_smoke(self.plan, V2_ROOT, lock_held=True)
        self.L.record('IMPORTED', sid, experiment_id=xid)

    def h_cleanup(self, sid):
        guard_failed = []
        for stage in self.started_stages:
            try:
                self.wait_guard(sid, stage)  # bounded; never seal, judge or release the lock while a guard still cleans up
            except StepFailed as ex:
                self.failed.append(str(ex))
                guard_failed.append(str(ex))
        why = cleanup_problems(self.plan, self.run_cmd, self.procs, self.started_stages, self.alive)
        self.L.record('CLEANUP_VERIFICATION', sid, problems=why)
        if why:
            self.failed.append('%s: %s' % (sid, '; '.join(why)))
        if why or guard_failed:  # delta review r3 m10: nothing else may start after an unverified cleanup
            self._write_v2_stop('cleanup verification failed: %s' % '; '.join(why + guard_failed))

    HANDLERS = {'lock': 'h_lock', 'ledger': 'h_ledger', 'tools': 'h_tools', 'preflight-1': 'h_preflight', 'gate-a.go': 'h_gate_go',
                'gate-a.runner': 'h_gate_runner', 'gate-a.guard': 'h_gate_guard', 'gate-a.result': 'h_gate_result', 'gate-a.export': 'h_gate_export',
                'gate-a.freshness': 'h_gate_fresh', 'gate-a.trace': 'h_gate_trace', 'gate-a.seal': 'h_gate_seal', 'gate-a.verdict': 'h_gate_verdict',
                'credentials': 'h_credentials', 'gap': 'h_gap', 'preflight-2': 'h_preflight', 'episode.config': 'h_episode_config',
                'seed.consume': 'h_seed_consume', 'episode.runner': 'h_episode_runner', 'episode.guard': 'h_episode_guard',
                'episode.result': 'h_episode_result', 'episode.export': 'h_episode_export', 'episode.freshness': 'h_episode_fresh',
                'episode.trace': 'h_episode_trace', 'remediation-check': 'h_remediation', 'brain': 'h_brain', 'evaluator-view': 'h_evaluator_view',
                'episode.seal': 'h_episode_seal', 'freshness-c2': 'h_fresh_c2', 'dq': 'h_dq', 'eligibility': 'h_eligibility', 'q01': 'h_q01',
                'import': 'h_import', 'cleanup': 'h_cleanup', 'result': None}

    @staticmethod
    def _write_v2_stop(reason):
        try:
            with open(V2_STOP, 'a') as f:
                f.write('%s %s\n' % (time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), reason))
        except OSError:
            pass

    def execute(self):
        """Runs the smoke once. Returns the SMOKE-RESULT record. Raises Refused only before anything was attempted."""
        import signal as _signal
        # review r2 m10: SIGINT/SIGTERM sent to the DRIVER become a V2 STOP (polled like any STOP), never an unhandled exit.
        prev = {}
        for sig in (_signal.SIGINT, _signal.SIGTERM, _signal.SIGHUP):
            try:
                prev[sig] = _signal.signal(sig, lambda s, f: self._write_v2_stop('driver received signal %d' % s))
            except (ValueError, OSError):
                pass
        self.lock()
        try:
            for p in (os.path.join(self.sdir, 'SMOKE-RESULT.json'),):
                if os.path.lexists(p):
                    raise Refused('%s exists: this smoke already ran; never retried' % p)
            self.L = SmokeLedger(os.path.join(self.sdir, 'SMOKE-LEDGER.jsonl'), self.now)
            self.stops = StopWatch()
            self.L.record('SMOKE_START', '', plan_sha256=self.plan_sha, authorization_sha256=self.auth_sha, operator=self.auth.get('operator'),
                          seed=self.plan['seed'], case_id=self.plan['seed_record']['case_id'], pid=os.getpid())
            aborted = None
            for sid, kind, title, payload in steps(self.plan):
                name = self.HANDLERS[sid]
                if name is None or sid == 'cleanup':
                    continue
                if aborted:
                    self.L.record('SKIPPED', sid, reason='the smoke is FAILED: %s' % aborted)
                    continue
                if sid == 'import' and self.failed:
                    self.L.record('SKIPPED', sid, reason='a FAILED smoke is never imported: %s' % self.failed[0])
                    continue
                self.L.record('STEP', sid, kind=kind, title=title)
                try:
                    getattr(self, name)(sid)
                except StepFailed as ex:
                    self.failed.append(str(ex))
                    aborted = str(ex)
                except Exception as ex:  # fail closed on anything unexpected
                    self.failed.append('%s: %r' % (sid, ex))
                    aborted = '%s: %r' % (sid, ex)
            self.L.record('STEP', 'cleanup', kind='check', title='cleanup verification')
            try:
                self.h_cleanup('cleanup')
            except Exception as ex:
                self.failed.append('cleanup: %r' % ex)
                self._write_v2_stop('cleanup verification failed: %r' % ex)  # review r2 m10: nothing else may start
            outcome = 'FAILED' if self.failed else 'COMPLETE'
            disposition = disposition_of(self.failed)
            self.L.record('SMOKE_END', 'result', outcome=outcome, reasons=self.failed)
            rec = {'schema': 'arena.v2.smoke-result.v1', 'classification': CLASSIFICATION, 'outcome': outcome, 'reasons': self.failed,
                   'disposition': disposition, 'validity': 'PENDING_R2_6' if disposition == 'PASS' else 'NOT_VALID',
                   'plan_sha256': self.plan_sha, 'ledger_head_sha256': self.L.prev, 'seed': self.plan['seed'],
                   'case_id': self.plan['seed_record']['case_id'], 'retry': 'NEVER'}
            write_once(os.path.join(self.sdir, 'SMOKE-RESULT.json'), enc(rec))
            return rec
        finally:
            self.unlock()
            for sig, h in prev.items():
                try:
                    _signal.signal(sig, h)
                except (ValueError, OSError):
                    pass


PRE_INJECTION_STEPS = ('lock', 'ledger', 'tools', 'preflight-1', 'gate-a.go')


def disposition_of(reasons):
    """Run 1 contract acceptance.dispositions (FO-1 r2 1.3 + V2-SC-1 r3 2/3): one disposition per smoke, from the failure
    reasons in order (each reason is prefixed with its step id)."""
    if not reasons:
        return 'PASS'
    sids = [str(r).split(':', 1)[0].strip() for r in reasons]
    text = ' '.join(str(r) for r in reasons)
    if 'remediation-check' in sids or 'cleanup' in sids or 'INVALID' in text:
        return 'INVALID'
    first = sids[0]
    if first in PRE_INJECTION_STEPS:
        return 'INADMISSIBLE'
    if 'STOP' in text or 'timeout' in text.lower() or first == 'gap':
        return 'INTERRUPTED'
    if first == 'gate-a.verdict':
        return 'GATE_A_NOT_QUALIFIED'
    if first in ('q01', 'dq', 'eligibility'):
        return 'REJECT'
    return 'INCONCLUSIVE'


def cleanup_problems(plan, run_cmd=sh, procs=arena_processes, started=(), alive=pid_alive):
    """Read-only: no arena-* world namespace, no PV bound to one, no arena process, every started stage's guard exited with
    cleanup_verified. Returns problems."""
    why = []
    code, out, err = run_cmd([KUBECTL, '--context', KUBE_CONTEXT, 'get', 'namespaces', '-o', 'jsonpath={.items[*].metadata.name}'])
    if code != 0:
        why.append('kubectl get namespaces failed: %s' % err.strip()[:160])
    else:
        worlds, _ = world_namespaces(out.split())
        if worlds:
            why.append('arena world namespaces left: %s' % worlds)
    code, out, err = run_cmd([KUBECTL, '--context', KUBE_CONTEXT, 'get', 'pv', '-o', 'json'])
    if code != 0:
        why.append('kubectl get pv failed: %s' % err.strip()[:160])
    else:
        try:
            left = [i['metadata']['name'] for i in json.loads(out).get('items', [])
                    if WORLD_NS.match(((i.get('spec') or {}).get('claimRef') or {}).get('namespace') or '')]
        except (ValueError, KeyError, TypeError) as ex:
            left = ['<unparseable: %r>' % ex]
        if left:
            why.append('persistent volumes bound to arena world namespaces left: %s' % left)
    others = procs()
    if others:
        why.append('arena processes still running: %s' % others)
    for stage in started:
        try:
            pid = int(load(os.path.join(stage, 'state', 'PIDS.json')).get('guard') or 0)
        except (OSError, ValueError):
            pid = 0
        if pid > 1 and alive(pid):
            why.append('%s guard pid %d still running' % (stage, pid))
        try:
            gr = load(os.path.join(stage, 'state', 'GUARD-RESULT.json'))
            if gr.get('cleanup_verified') is not True:
                why.append('%s guard cleanup_verified %r' % (stage, gr.get('cleanup_verified')))
        except (OSError, ValueError) as ex:
            why.append('%s GUARD-RESULT.json: %s' % (stage, ex))
    return why


def run_live(args, plan, plan_sha):
    """`run --live`: the gate, then the executor. Never invoked by its author."""
    auth, auth_sha = live_gate(args, plan, plan_sha)
    return LiveRun(plan, plan_sha, auth, auth_sha).execute()


# ---------------------------------------------------------------- stop

def stop(args, out=sys.stdout):
    rec = {'schema': 'arena.v2.stop.v1', 'at': now_iso(), 'reason': args.reason or 'operator stop', 'by': 'f06_smoke.py stop'}
    w = out.write
    if args.dry_run:
        w('DRY RUN: would write %s (0444):\n%s' % (V2_STOP, enc(rec).decode()))
    else:
        guard_write_path(V2_STOP)
        if os.path.lexists(V2_STOP):
            w('%s already present\n' % V2_STOP)
        else:
            write_once(V2_STOP, enc(rec))
            w('wrote %s\n' % V2_STOP)
    w('The running executor polls %s every %d s. On seeing it, it sends ONE SIGINT to the running step\'s process group (runner.py:\n'
      'it turns it into RUNNER_ERROR -> one SIGTERM to the experiment group, abort_wait_s=600 s; arena-gate unwinds its own restoration),\n'
      'waits that step\'s teardown bound (%d s for a stage), waits for the guard (own session, cleanup_wait_s, bound %d s), skips every\n'
      'later step, runs the read-only cleanup verification and writes SMOKE-RESULT.json FAILED. It never SIGKILLs, never retries.\n'
      'Manual equivalent if the executor is gone: kill -INT $(python3 -c \'import json;print(json.load(open("<stage>/state/PIDS.json"))["runner"])\')\n'
      'once; never signal arena-gate/arena-ctl directly, never kubectl delete; verify with kubectl --context %s get ns.\n'
      % (V2_STOP, POLL_S, RUNNER_TEARDOWN_S, GUARD_BOUND_S, KUBE_CONTEXT))


# ---------------------------------------------------------------- V2 store measurement (FO-ADMIT-0 labels)

def take_v2_lock():
    guard_write_path(V2_LOCK)
    fd = os.open(V2_LOCK, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        os.close(fd)
        raise Refused('the V2 writer lock %s is held' % V2_LOCK)
    return fd


def import_smoke(plan, store, dry=False, out=sys.stdout, lock_held=False):
    """The V2-store measurement of a finished smoke (v1_import.measure_root), labelled FAULT_ONLY_EVALUATION (FO-ADMIT-0: never paired).
    Takes the V2 writer lock unless the executor already holds it (m6)."""
    from v2 import common, v1_import  # noqa: E402
    xid = experiment_id(plan)
    pd = os.path.join(store, 'private', xid)
    xd = os.path.join(store, 'experiments')
    if dry:
        out.write('DRY RUN: would take %s, measure %s and write %s/{EPISODE.json (%s),telemetry/OBSERVABLE.json}, %s/MEASUREMENT.json\n'
                  % (V2_LOCK, plan['episode']['stage_dir'], xd, json.dumps(FO_LABELS, sort_keys=True), pd))
        return xid
    fd = None if lock_held else take_v2_lock()
    try:
        guard_write_path(xd)
        guard_write_path(pd)
        priv, obs, man = v1_import.measure_root(plan['episode']['smoke_dir'], SLOT)
        os.makedirs(pd, exist_ok=False)
        common.write_once(os.path.join(pd, 'MEASUREMENT.json'), common.stamp(dict(priv, source='V2_SMOKE', root=plan['episode']['smoke_dir'], slot=SLOT)))
        # contract re-review r2 M-r2-1: no FO case is VALID before the R2-6 independent re-computation is recorded
        common.write_once(os.path.join(pd, 'EPISODE.json'), dict(FO_LABELS, **{
            'schema': common.schema('episode'), 'experiment_id': xid, 'source': 'V2_SMOKE', 'validity': 'PENDING_R2_6',
            'profile': {'profile_id': 'small-sparse', 'version': 2}, 'environment': {'context': KUBE_CONTEXT},
            'factory_auto_remediation': 'true' if EXECUTOR_REMEDIATION else 'false', 'case_id': plan['seed_record']['case_id'], 'paired_export': 'NEVER (FO-ADMIT-0)',
            'provenance': {'root': plan['episode']['smoke_dir'], 'slot': SLOT, 'archive_sha256': man.get('archive_sha256')}}))
        win = obs['window']
        public = {'schema': common.schema('public-experiment'), 'lifecycle_state': 'FINISHED', 'window': win,
                  'world_profile': {'profile_id': 'small-sparse', 'version': 2}, 'environment': {'context': KUBE_CONTEXT},
                  'factory_auto_remediation': EXECUTOR_REMEDIATION, 'brainview_sha256': man.get('brainview_sha256')}
        evs = [{'kind': 'WINDOW_OPEN', 'at': win['start'], 'detail': {}}]
        evs += [{'kind': 'SYMPTOM', 'at': s['first_seen'], 'detail': {'signal': s['signal']}} for s in obs['symptoms']]
        evs += [{'kind': 'RECOVERY_OBSERVED', 'at': r['returned_to_baseline_at'], 'detail': {'signal': r['signal']}}
                for r in obs['recovery_observations'] if r['returned_to_baseline_at']]
        evs.append({'kind': 'WINDOW_CLOSE', 'at': win['end'], 'detail': {}})
        xid = v1_import.publish(store, xid, public, evs, obs)
        return xid
    finally:
        if fd is not None:
            fcntl.flock(fd, fcntl.LOCK_UN)
            os.close(fd)


# ---------------------------------------------------------------- CLI

def plan_from_args(args, dry):
    if getattr(args, 'plan', None):
        return load_plan(args.plan) + (True,)
    built = build_plan(release_root=os.path.join(RELEASE_ROOT, args.release), domain_path=args.domain, dry=dry)
    return built['plan'], sha_bytes(plan_bytes(built['plan'])), False


def main(argv=None, out=sys.stdout):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest='cmd', required=True)
    for name in ('plan', 'preflight', 'run', 'import'):
        p = sub.add_parser(name)
        p.add_argument('--plan')
        p.add_argument('--release', default=DEFAULT_RELEASE, help='release short id under %s (inputs taken and verified from it)' % RELEASE_ROOT)
        p.add_argument('--domain', help='the ADOPTED v2-fo1 seed-domain record (without it: the candidate record; derive only, no claim)')
        p.add_argument('--dry-run', action='store_true')
        p.add_argument('--mem-floor-gib', type=int, default=MEM_FLOOR_GIB)
        if name == 'run':
            p.add_argument('--live', action='store_true')
            p.add_argument('--authorization')
        if name == 'import':
            p.add_argument('--store', default=V2_ROOT)
    s = sub.add_parser('stop')
    s.add_argument('--dry-run', action='store_true')
    s.add_argument('--reason')
    args = ap.parse_args(argv)
    try:
        if args.cmd == 'stop':
            stop(args, out)
            return 0
        if getattr(args, 'mem_floor_gib', MEM_FLOOR_GIB) < MEM_FLOOR_GIB:
            raise Refused('--mem-floor-gib is configurable upward only (>= %d)' % MEM_FLOOR_GIB)
        if args.cmd == 'plan':
            if args.plan:
                raise Refused('plan derives its seed from the ledger; it takes no --plan')
            built = build_plan(release_root=os.path.join(RELEASE_ROOT, args.release), domain_path=args.domain, dry=args.dry_run)
            raw = plan_bytes(built['plan'])
            if args.dry_run or built['plan']['blockers']:
                out.write(('DRY RUN (plan not written, seed not claimed)' if args.dry_run else 'REFUSED (plan not written, seed not claimed: blockers)') + '\n')
                out.write(raw.decode())
                return 0 if args.dry_run else 3
            path = write_plan(built)
            out.write('plan %s sha256 %s (seed %d claimed for %s)\n' % (path, sha_bytes(raw), built['plan']['seed'], built['plan']['seed_record']['case_id']))
            return 0
        plan, plan_sha, written = plan_from_args(args, dry=True)
        pf = lambda pl, **kw: preflight_checks(pl, mem_floor_gib=args.mem_floor_gib, **kw)  # noqa: E731
        if args.cmd == 'preflight':
            res = pf(plan)
            for name, ok, detail in res:
                out.write('%-48s %s  %s\n' % (name, 'PASS' if ok else 'FAIL', detail))
            return 0 if all(r[1] for r in res) else 1
        if args.cmd == 'import':
            import_smoke(plan, args.store, dry=args.dry_run, out=out)
            return 0
        if args.cmd == 'run':
            if args.live and args.dry_run:
                raise Refused('--live and --dry-run are exclusive')
            if not args.live:
                if not args.dry_run:
                    raise Refused('run needs --dry-run (or --live --authorization FILE)')
                print_steps(plan, plan_sha, out, written)
                out.write('\n## preflight now (read-only)\n')
                for name, ok, detail in pf(plan):
                    out.write('  %-48s %s  %s\n' % (name, 'PASS' if ok else 'FAIL', detail))
                return 0
            if not written:
                raise Refused('--live needs a written plan (--plan DIR), never an in-memory one')
            rec = run_live(args, plan, plan_sha)
            out.write(json.dumps(rec, indent=1) + '\n')
            return 0 if rec['outcome'] == 'COMPLETE' else 1
    except Refused as e:
        out.write('REFUSED: %s\n' % e)
        return 3
    return 2


if __name__ == '__main__':
    sys.exit(main())
