"""The LOCAL development environment: one ODYS-owned, disposable kind cluster on a workstation (stdlib).

    odys local up      create (or adopt again) the local cluster, bounded, and issue a local session
    odys local status  what exists, who owns it, the limits in force, what is missing
    odys local run     the scenario capability of this checkout on the local cluster (see RUN below)
    odys local down    delete the local cluster, after verifying that this tool created it

What this is, and what it is not. `odys local up` is the user's explicit request for one bounded, disposable cluster. No
human approval record is asked for, because none of the approvals of a Factory lab is needed to create an empty kind
cluster that this tool owns. Nothing here weakens the Factory path: the local session is a different record, in a
different place, that says of itself that it is not a human approval, and the Factory accepts only a human lab scope
under <store>/approved/ (factory_cli.lab_context). A Factory lab, an external cluster and a production cluster inherit
nothing from it.

Safety rules (enforced below; the cluster lifecycle itself is lab_env.Lab, unchanged):
- one cluster, whose name is `odys-local` or `odys-local-<suffix>`; no other name can be given, so no other cluster can
  be addressed;
- its own kubeconfig file under the local home: kind and kubectl never read or write ~/.kube/config, and kubectl always
  gets an explicit --context;
- a cluster is created only when absent. An existing one is used, or deleted, only when this tool's ledger recorded its
  kube-system UID, the live UID matches and its API server listens on loopback; anything else is refused and left alone;
- a start that does not finish deletes the cluster again only when its own `kind create` returned 0 (kind answers a name
  that exists with an error and creates nothing then: assumed of kind, not verified here; so that cluster is taken to be
  the one it made) and the node container is still the one kind made, and records the removal once the cluster is seen
  to be gone. A first Ctrl-C, SIGTERM or SIGHUP while `kind create` runs is held until kind has returned (kind runs in its
  own session); a second one stops at once. After a failed or cut-short create nothing is deleted; the ledger keeps
  `creating_since` so that a leftover is explained, until a start has recorded and bounded its cluster, its removal was
  seen, `down` deleted the cluster it recorded, or its `kind create` failed and nothing of that name is there;
- CPU and memory of the node container are capped (docker update) and read back; the pod count is capped in the kubelet
  configuration; free disk and the capacity of the container runtime are checked before anything is created;
- one writer at a time (an exclusive lock), a STOP latch, a timeout on every external command;
- the mode is OBSERVE and automatic application remediation is off; no option here changes either;
- every change is appended to a hash-chained ledger, <home>/infra/LAB-<name>.events.jsonl.

RUN. Executing a fault scenario needs the arena executor and the Factory's planner, admission, guard and sealing. On a
public checkout that chain cannot start (SCENARIO_BLOCKERS: each blocker names the code that holds it), and several of
the blockers are in frozen, release-pinned files. `run` therefore reports, per scenario, why it cannot execute, and
exits 5. It never touches the cluster, and it never writes a record that could be read as an execution.

Exit: 0 done | 2 refused (a safety rule or a precondition) | 3 a prerequisite is missing | 5 blocked: the capability is
not available in this checkout | 64 usage.
"""
import fcntl
import hashlib
import json
import os
import platform
import re
import shlex
import shutil
import signal
import stat
import subprocess
import sys
import threading
import time

from . import campaign, catalog, common, families, lab_env, lifecycle, local_seeds

SCHEMA = 'odys.local.v1'
SESSION_SCHEMA = 'odys.local.session.v1'
SESSION_DECISION = 'LOCAL_DISPOSABLE_SESSION'
NAME_RE = re.compile(r'^odys-local(-[a-z0-9]{1,12})?$')
DEFAULT_NAME = 'odys-local'
ACTIONS = ('create_cluster', 'observability', 'teardown')
MODE = 'OBSERVE'
GIB = 2 ** 30
# The laptop profile. A 16 GiB workstation runs the container runtime in a VM of 8 to 12 GiB; the defaults leave room for
# it. These are safety bounds of the local cluster, not a claim about what a scenario world needs (WORLD_NEED below).
DEFAULT_LIMITS = {'cpus': 4, 'memory_gib': 8, 'max_pods': 60, 'min_free_disk_gib': 10}
LIMIT_RANGE = {'cpus': (2, 16), 'memory_gib': (4, 32), 'max_pods': (20, 110), 'min_free_disk_gib': (5, 200)}
MEMORY_HEADROOM_GIB = 1            # what the container runtime must have beyond the cluster's cap
SESSION_TTL_H, SESSION_TTL_MAX_H = 12, 24
# What admission needs for the smallest world the generator makes (profile small-sparse, 15 to 25 services):
# resources.assess on ops/factory/v2/profiles/small-sparse.json. Stated so that `status` and `run` can say it plainly.
WORLD_NEED = {'profile': 'small-sparse', 'services': '15-25', 'cpus': 7.5, 'memory_gib': 10.9, 'pods': 51}
# What the local cluster takes for itself before a world gets anything: the kind control plane and kube-system pods
# (kubeadm default requests, about 0.95 CPU, 0.29 GiB, 8 pods), the local-path provisioner and the observability pod
# (infra/arena-observability/deployment.yaml: 100m, 256Mi), plus memory the node uses beyond requests (kubelet,
# containerd, etcd, apiserver: about 1.5 GiB, an estimate) and disk for images (the kind node, runtime and world
# images: about 8 GiB, an estimate). Disk need is the guard's floor (disk_floor_gib, day8eng/c4-commander/make_stages_c4.py).
CLUSTER_OVERHEAD = {'cpus': 1.05, 'memory_gib': 0.55 + 1.5, 'pods': 10, 'free_disk_gib': 8}
DISK_NEED_GIB = 12
# The execution-capable profile: the smallest world plus that overhead, rounded up, with margin on memory and pods. The
# laptop defaults above stay the defaults; `up` takes these caps when they are asked for.
EXECUTION_LIMITS = {'cpus': 9, 'memory_gib': 14, 'max_pods': 64, 'min_free_disk_gib': 20}

EXIT_OK, EXIT_REFUSED, EXIT_PREREQUISITE, EXIT_BLOCKED = 0, 2, 3, 5

# ---------------------------------------------------------------- scenario capability (what `run` answers)
RUNNABLE_AND_VERIFIED, IMPLEMENTED_NOT_TESTED = 'RUNNABLE_AND_VERIFIED', 'IMPLEMENTED_NOT_TESTED'
BLOCKED_BY_DEPENDENCY, UNSUPPORTED, FAILED = 'BLOCKED_BY_DEPENDENCY', 'UNSUPPORTED', 'FAILED'

BLOCKERS = {
    'RELEASE_BUILD': {
        'summary': 'the local profile builds and stages no executor release',
        'where': 'tools/day9/release/portable-check.sh (frozen), ops/factory/v2/release_proof.py candidate (frozen)',
        'needs': 'a release built by the release check from a committed revision (it verifies the Go modules against '
                 'arena/go.sum and runs the published Python checks; it has not yet been run in the pinned image on '
                 'this tree), and a local profile that stages it'},
    'LOCAL_ADMISSION': {
        'summary': 'the Factory starts an episode only under a human lab scope, a release authorization and an adopted '
                   'safety policy; a local session is deliberately none of these',
        'where': 'ops/factory/v2/factory_cli.py lab_context, ops/factory/v2/release_proof.py verify (frozen), '
                 'ops/factory/v2/safety_policy.py live_admissible',
        'needs': 'a reviewed admission path for the local profile that keeps the guard, the STOP latch, the limits and '
                 'the verified cleanup, and that an external cluster cannot use'},
    'CAPACITY_CALIBRATION': {
        'summary': 'a new store has no capacity calibration, and only a completed valid episode writes one',
        'where': 'ops/factory/v2/host_capacity.py admit, bootstrap',
        'needs': 'the first-world record of the Factory route (an explicit operator record, every floor measured); the '
                 'local profile writes none'},
    'WORLD_SIZE': {
        'summary': 'the smallest generated world (%(services)s services) needs about %(cpus)s CPUs, %(memory_gib)s GiB and '
                   '%(pods)s pods at admission, more than the default limits of the local profile' % WORLD_NEED,
        'where': 'arena/internal/worldgen/regimes.go (frozen), ops/factory/v2/profiles/small-sparse.json',
        'needs': 'a local cluster whose caps hold that world after what the cluster itself takes: `odys local down`, then '
                 '`odys local up --cpus %(cpus)d --memory-gib %(memory_gib)d --max-pods %(max_pods)d --min-free-disk-gib '
                 '%(min_free_disk_gib)d` (the container runtime needs one more GiB than the memory cap); or a smaller world '
                 'regime, which is a release change' % EXECUTION_LIMITS},
    'RELEASE_BINDING': {
        'summary': 'the versioned compound scenarios are offered only on releases listed for them; a release built from '
                   'this repository is not listed',
        'where': 'ops/factory/v2/family_inputs.py RELEASE_SCENARIO_TOKENS, ops/factory/v2/catalog.py RELEASE_BINDINGS (frozen)',
        'needs': 'an entry for the public release, with the evidence that its executor implements the scenario'},
    'PRE_INJECTION_GATE': {
        'summary': 'the latency scenario is held until its measurement rule is adopted, with measured observations of the '
                   'release in use',
        'where': 'ops/factory/v2/rules/f02_mta1.py, ops/factory/v2/family_inputs.py RELEASE_GATE_TOKENS',
        'needs': 'the adoption record and gate observations measured on the local release'},
    'LOCK_CONTENTION_LANE': {
        'summary': 'the database lock scenario is held until its bounded-lock rule is adopted, and is bound to the Factory '
                   'cluster context',
        'where': 'ops/factory/v2/f04_governance.py',
        'needs': 'a local equivalent of the bounded-lock governance'},
    'BAD_DEPLOY_IMAGE': {
        'summary': 'the bad-deployment scenarios need a verified faulty image on every node; the tool that verifies it is '
                   'not published',
        'where': 'ops/factory/v2/planner.py f06_problems, arena/Dockerfile.bad-deploy-v1',
        'needs': 'a published image verifier and its records for the local cluster'},
    'PROVIDER_ACTUATOR': {
        'summary': 'the Kafka, RabbitMQ and MinIO actuators are implemented but not qualified; each run needs an explicit '
                   'operator opt-in',
        'where': 'arena/internal/fault/actuator/unverified.go, ops/factory/v2/planner.py offer_problem',
        'needs': 'a provider qualification, or an explicit opt-in defined for the local profile'},
}
# What every scenario waits for. The planner itself has no objection to F01, F03 and F05 on a release built from this
# repository: planner.offer_problem offers them and planner.planner_identity accepts the public commit (tested).
COMMON_BLOCKERS = ('RELEASE_BUILD', 'LOCAL_ADMISSION', 'CAPACITY_CALIBRATION', 'WORLD_SIZE')
# What planner.offer_problem refuses in addition, per scenario, for a release built from this repository (tested against it).
SCENARIO_BLOCKERS = {
    'F02': ('PRE_INJECTION_GATE',), 'F04': ('LOCK_CONTENTION_LANE',), 'F06': ('BAD_DEPLOY_IMAGE',),
    'F07': ('PROVIDER_ACTUATOR',), 'F08': ('PROVIDER_ACTUATOR',), 'F09': ('PROVIDER_ACTUATOR',),
    'DC-1v2': ('RELEASE_BINDING', 'PRE_INJECTION_GATE'), 'DC-2v2': ('RELEASE_BINDING',), 'IC-1': ('BAD_DEPLOY_IMAGE',),
    'IC-2v2': ('RELEASE_BINDING',), 'QW-1v2': ('RELEASE_BINDING', 'PROVIDER_ACTUATOR'),
}
COMPOUND_MEMBERS = {'DC-1v2': ('F02', 'F01'), 'DC-2v2': ('F03', 'F01'), 'IC-1': ('F03', 'F06'), 'IC-2v2': ('F03', 'F01'),
                    'QW-1v2': ('F07', 'F01')}


def scenario_ids():
    return list(catalog.SCENARIOS)


def scenario_capability(scenario):
    """One row of the capability matrix of this checkout on the local profile. Nothing is executed to produce it."""
    if scenario not in catalog.SCENARIOS:
        raise LocalRefused('%r is not a scenario (one of: %s)' % (scenario, ', '.join(catalog.SCENARIOS)), 64)
    members = COMPOUND_MEMBERS.get(scenario, (scenario,))
    blockers = list(COMMON_BLOCKERS) + [b for b in SCENARIO_BLOCKERS.get(scenario, ())]
    return {'scenario': scenario, 'kind': 'compound' if scenario in COMPOUND_MEMBERS else 'family',
            'faults': [families.FAMILIES[m]['name'] for m in members], 'actuators': [families.FAMILIES[m]['actuator'] for m in members],
            'requires': sorted({t for m in members for t in (families.FAMILIES[m].get('requires') or {}).get('technology') or ()}),
            'status': BLOCKED_BY_DEPENDENCY, 'executed': False, 'blockers': blockers}


def world_fit(limits):
    """Whether the smallest world fits inside these caps after what the local cluster itself takes (CLUSTER_OVERHEAD).
    Arithmetic on the caps only: Factory admission still measures the cluster and the host when an episode is planned."""
    caps = {'cpus': limits['cpus'], 'memory_gib': limits['memory_gib'], 'pods': limits['max_pods'],
            'free_disk_gib': limits['min_free_disk_gib']}
    need = {'cpus': WORLD_NEED['cpus'], 'memory_gib': WORLD_NEED['memory_gib'], 'pods': WORLD_NEED['pods'], 'free_disk_gib': DISK_NEED_GIB}
    rows = []
    for k in ('cpus', 'memory_gib', 'pods', 'free_disk_gib'):
        avail = round(caps[k] - CLUSTER_OVERHEAD[k], 2)
        rows.append({'resource': k, 'cap': caps[k], 'overhead': CLUSTER_OVERHEAD[k], 'available': avail, 'need': need[k],
                     'short': round(max(0, need[k] - avail), 2)})
    return {'fits': all(r['short'] == 0 for r in rows), 'world': WORLD_NEED['profile'], 'resources': rows,
            'basis': 'the caps less the cluster overhead against the admission need of the smallest world; the overhead is '
                     'partly estimated, and admission measures again before any episode'}


class LocalRefused(RuntimeError):
    """A safety rule or a precondition says no. `code` is the process exit status."""

    def __init__(self, msg, code=EXIT_REFUSED):
        super().__init__(msg)
        self.code = code


# ---------------------------------------------------------------- where the local state lives
def default_home(env=None):
    """ODYS_LOCAL_HOME, or the per-user state directory ($XDG_STATE_HOME/odys/local, else ~/.local/state/odys/local)."""
    env = os.environ if env is None else env
    if env.get('ODYS_LOCAL_HOME'):
        return os.path.abspath(env['ODYS_LOCAL_HOME'])
    base = env.get('XDG_STATE_HOME') or os.path.join(os.path.expanduser('~'), '.local', 'state')
    return os.path.join(os.path.abspath(base), 'odys', 'local')


def home_paths(home):
    h = os.path.abspath(home)
    return {'home': h, 'kubeconfig': os.path.join(h, 'kubeconfig'), 'sessions': os.path.join(h, 'sessions'),
            'lock': os.path.join(h, 'LOCAL.lock'), 'stop': os.path.join(h, 'STOP'), 'infra': os.path.join(h, 'infra'),
            'plans': os.path.join(h, 'plans'), 'seeds': os.path.join(h, 'seeds'), 'connector': os.path.join(h, 'connector')}


def ensure_home(home):
    """Create the local home, private to the user. A home that others can write is refused: it holds the kubeconfig."""
    p = home_paths(home)
    for d in (p['home'], p['sessions'], p['infra']):
        os.makedirs(d, mode=0o700, exist_ok=True)
    st = os.lstat(p['home'])
    if os.path.islink(p['home']) or st.st_uid != os.getuid() or st.st_mode & 0o022:
        raise LocalRefused('the local home %s must be a directory of this user that no one else can write (chmod go-w)' % p['home'])
    return p


class Writer:
    """The single writer of the local environment: an exclusive, non-blocking lock on <home>/LOCAL.lock."""

    def __init__(self, home):
        self.path, self.fd = home_paths(home)['lock'], None

    def __enter__(self):
        self.fd = os.open(self.path, os.O_RDWR | os.O_CREAT, 0o600)
        try:
            fcntl.flock(self.fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            os.close(self.fd)
            self.fd = None
            raise LocalRefused('another `odys local` command is changing this environment (%s is held): wait for it' % self.path)
        return self

    def __exit__(self, *exc):
        if self.fd is not None:
            fcntl.flock(self.fd, fcntl.LOCK_UN)
            os.close(self.fd)
        return False


# ---------------------------------------------------------------- prerequisites
INSTALL = {
    'Darwin': {'docker': 'install Docker Desktop (https://docs.docker.com/desktop/setup/install/mac-install/) or Colima '
                         '(`brew install colima docker && colima start --cpu 6 --memory 12`), and start it',
               'kind': '`brew install kind`', 'kubectl': '`brew install kubectl`'},
    'Linux': {'docker': 'install Docker Engine (https://docs.docker.com/engine/install/), add your user to the docker group '
                        'and log in again',
              'kind': 'install kind 0.30 or newer (https://kind.sigs.k8s.io/docs/user/quick-start/#installation)',
              'kubectl': 'install kubectl (https://kubernetes.io/docs/tasks/tools/)'},
}


def tool_rows(system=None, which=shutil.which):
    system = system or platform.system()
    hints = INSTALL.get(system) or INSTALL['Linux']
    return [{'tool': t, 'found': which(t), 'ok': bool(which(t)), 'remedy': None if which(t) else hints[t]}
            for t in ('docker', 'kind', 'kubectl')]


def runtime_capacity(sh):
    """What the container runtime can give: CPUs and memory of the Docker daemon (on macOS, of its VM), or the error."""
    rc, out, err = sh(['docker', 'info', '--format', '{{.NCPU}} {{.MemTotal}} {{.ServerVersion}}'], timeout_s=30)
    parts = out.split()
    if rc != 0 or len(parts) < 3 or not parts[0].isdigit() or not parts[1].isdigit():
        return {'ok': False, 'error': (err.strip() or out.strip() or 'docker info failed')[:300]}
    return {'ok': True, 'cpus': int(parts[0]), 'memory_bytes': int(parts[1]), 'server_version': parts[2]}


def resolve_limits(overrides=None):
    lim = dict(DEFAULT_LIMITS)
    for k, v in (overrides or {}).items():
        if v is None:
            continue
        lo, hi = LIMIT_RANGE[k]
        if not isinstance(v, int) or isinstance(v, bool) or not lo <= v <= hi:
            raise LocalRefused('%s must be a whole number from %d to %d (got %r)' % (k, lo, hi, v), 64)
        lim[k] = v
    return lim


def preflight(home, limits, sh, system=None, which=shutil.which, statvfs=os.statvfs):
    """Read-only checks before anything is created. Each: {id, status PASS|FAIL, detail, remedy}."""
    checks = []

    def add(cid, ok, detail, remedy=None):
        checks.append({'id': cid, 'status': 'PASS' if ok else 'FAIL', 'detail': detail, 'remedy': None if ok else remedy})

    tools = tool_rows(system, which)
    for t in tools:
        add('tool_' + t['tool'], t['ok'], t['found'] or 'not on PATH', t['remedy'])
    if all(t['ok'] for t in tools):
        cap = runtime_capacity(sh)
        add('container_runtime', cap['ok'], 'Docker %s' % cap['server_version'] if cap['ok'] else cap['error'],
            'start the container runtime; `docker info` must work for this user')
        if cap['ok']:
            add('runtime_cpus', cap['cpus'] >= limits['cpus'], '%d CPUs available, the local cluster is capped at %d' % (cap['cpus'], limits['cpus']),
                'give the container runtime at least %d CPUs (Docker Desktop: Settings, Resources), or lower --cpus' % limits['cpus'])
            need = (limits['memory_gib'] + MEMORY_HEADROOM_GIB) * GIB
            add('runtime_memory', cap['memory_bytes'] >= need,
                '%.1f GiB available, the local cluster is capped at %d GiB (plus %d GiB headroom)' % (
                    cap['memory_bytes'] / GIB, limits['memory_gib'], MEMORY_HEADROOM_GIB),
                'give the container runtime at least %d GiB (Docker Desktop: Settings, Resources), or lower --memory-gib' % (
                    limits['memory_gib'] + MEMORY_HEADROOM_GIB))
    try:
        probe = home
        while not os.path.isdir(probe):
            probe = os.path.dirname(probe)
        sv = statvfs(probe)
        free = sv.f_bavail * sv.f_frsize / GIB
        add('free_disk', free >= limits['min_free_disk_gib'], '%.1f GiB free at %s, floor %d GiB' % (free, probe, limits['min_free_disk_gib']),
            'free disk space (the node image and the pulled images need several GiB), or lower --min-free-disk-gib')
    except OSError as e:
        add('free_disk', False, str(e), 'the local home must be on a readable filesystem')
    return checks


# ---------------------------------------------------------------- the local session record
def _iso(t):
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(t))


def local_node_image(repo=lab_env.REPO):
    return lab_env.node_image(repo)        # the node image the repository pins, one for every environment


def local_kind_config(name, limits, repo=lab_env.REPO):
    """One control-plane node on the pinned node image, API server on loopback, the pod cap in the kubelet."""
    return ('apiVersion: kind.x-k8s.io/v1alpha4\nkind: Cluster\nname: %s\nnetworking:\n  apiServerAddress: "127.0.0.1"\n'
            'kubeadmConfigPatches:\n  - |\n    kind: KubeletConfiguration\n    maxPods: %d\n'
            'nodes:\n  - role: control-plane\n    image: %s\n' % (name, limits['max_pods'], local_node_image(repo)))


def _local_name(name):
    if not isinstance(name, str) or not NAME_RE.match(name):
        raise LocalRefused('the local cluster is named odys-local or odys-local-<suffix> (lower-case letters and digits, at most 12): '
                           'got %r. No other cluster can be addressed here' % (name,), 64)
    return name


def new_session(name, limits, now, ttl_h=SESSION_TTL_H, user=None, repo=lab_env.REPO):
    _local_name(name)
    if not isinstance(ttl_h, int) or isinstance(ttl_h, bool) or not 1 <= ttl_h <= SESSION_TTL_MAX_H:
        raise LocalRefused('the session lifetime is 1 to %d hours (got %r)' % (SESSION_TTL_MAX_H, ttl_h), 64)
    cfg = local_kind_config(name, limits, repo)
    rec = {'schema': SESSION_SCHEMA, 'decision': SESSION_DECISION,
           'issued_by': {'kind': 'COMMAND_INVOCATION', 'command': 'odys local up', 'os_user': user or _user()},
           # stated in the record itself, so that nothing downstream can take it for an approval
           'operator_is_human': False, 'separate_human_review': False,
           'not_valid_for': ['a Factory lab', 'an external cluster', 'a production cluster', 'QUALIFY', 'application remediation'],
           'issued_at': _iso(now), 'expires_at': _iso(now + ttl_h * 3600),
           'cluster': {'name': name, 'context': 'kind-%s' % name, 'node_image': local_node_image(repo),
                       'kind_config_sha256': hashlib.sha256(cfg.encode()).hexdigest()},
           'limits': dict(limits), 'mode': MODE, 'automatic_remediation': False, 'allowed_actions': list(ACTIONS)}
    return common.stamp(rec)


def _user():
    try:
        import getpass
        return getpass.getuser()
    except Exception:   # noqa: BLE001 -- no passwd entry (a container): the uid still identifies the account
        return 'uid-%d' % os.getuid()


def session_problems(rec, name, now):
    why = []
    if not isinstance(rec, dict) or rec.get('schema') != SESSION_SCHEMA or rec.get('decision') != SESSION_DECISION:
        return ['not a %s record' % SESSION_SCHEMA]
    if not common.verify_stamp(rec):
        why.append('the content hash does not match: the record was changed after it was issued')
    c = rec.get('cluster') or {}
    if c.get('name') != name or c.get('context') != 'kind-%s' % name or not NAME_RE.match(str(c.get('name') or '')):
        why.append('issued for another cluster (%s)' % c.get('name'))
    if rec.get('mode') != MODE or rec.get('automatic_remediation') is not False:
        why.append('the mode must be %s with automatic remediation off' % MODE)
    try:
        if not lab_env._epoch(rec['issued_at']) <= now < lab_env._epoch(rec['expires_at']):
            why.append('expired at %s (`odys local up` issues a new one)' % rec['expires_at'])
    except (KeyError, ValueError, TypeError):
        why.append('issued_at / expires_at must be YYYY-MM-DDTHH:MM:SSZ')
    return why


def latest_session(home, name):
    """(record, path) of the newest session issued for this cluster, or (None, None). Unreadable files are skipped."""
    d = home_paths(home)['sessions']
    names = [(m.group(1), int(m.group(2) or 0), fn) for fn in (os.listdir(d) if os.path.isdir(d) else [])
             for m in [re.fullmatch(r'SESSION-(\d{8}T\d{6}Z)(?:-(\d+))?\.json', fn)] if m]
    for _, _, fn in sorted(names, reverse=True):     # by issue time, then by the same-second counter (issue_session)
        try:
            rec = common.read_json(os.path.join(d, fn))
        except (OSError, ValueError):
            continue
        if isinstance(rec, dict) and (rec.get('cluster') or {}).get('name') == name:
            return rec, os.path.join(d, fn)
    return None, None


def issue_session(home, name, limits, now, ttl_h=SESSION_TTL_H):
    rec = new_session(name, limits, now, ttl_h)
    d = home_paths(home)['sessions']
    base = 'SESSION-%s' % time.strftime('%Y%m%dT%H%M%SZ', time.gmtime(now))
    n = 0
    while True:                                        # a second session in the same second gets its own name
        path = os.path.join(d, '%s%s.json' % (base, '-%d' % n if n else ''))
        try:
            common.write_once(path, rec, mode=0o444)
            return rec, path
        except FileExistsError:
            n += 1


# ---------------------------------------------------------------- the cluster
class HoldSignals:
    """While an external command that must not be cut short runs, Ctrl-C, SIGTERM and SIGHUP wait for it: like the
    deferral of lifecycle.Run.execute during CLEANUP, except that a second signal stops at once. The first one is held
    and raise_held() raises it once the command has returned (SIGTERM and SIGHUP as lifecycle.Terminated). A signal the
    caller ignores (nohup) stays ignored. Handlers can be set only in the main thread; elsewhere nothing is held."""
    SIGNALS = (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)

    def __init__(self, what):
        self.what, self.held, self.prev = what, [], {}

    def _hold(self, signum, frame):
        if self.held:
            self._restore()
            raise KeyboardInterrupt('signal %d again while %s ran: stopped at once' % (signum, self.what))
        self.held.append(signum)
        try:
            print('odys local: stopping once %s has ended; press Ctrl-C again to stop at once' % self.what, file=sys.stderr, flush=True)
        except (OSError, ValueError):                  # the terminal is gone (SIGHUP) or stderr is closed: hold all the same
            pass

    def _restore(self):
        prev, self.prev = self.prev, {}
        for s in reversed(list(prev)):                 # SIGINT last: a Ctrl-C meanwhile leaves no handler of this behind
            signal.signal(s, prev[s])

    def __enter__(self):
        if threading.current_thread() is threading.main_thread():
            for s in self.SIGNALS:
                if signal.getsignal(s) not in (signal.SIG_IGN, None):
                    self.prev[s] = signal.signal(s, self._hold)
        return self

    def __exit__(self, *exc):
        self._restore()
        return False

    def raise_held(self):
        if self.held:
            if self.held[0] == signal.SIGINT:
                raise KeyboardInterrupt('held until %s had ended' % self.what)
            raise lifecycle.Terminated('signal %d, held until %s had ended' % (self.held[0], self.what))


class LocalSh(lab_env.Sh):
    """lab_env's command runner with KUBECONFIG fixed to the local home's own file: kind and kubectl started here can
    neither read nor change another kubeconfig. With new_session, the command runs in its own session: a Ctrl-C at the
    terminal then reaches only this tool, which decides what happens to the command."""

    def __init__(self, kubeconfig, timeout_s=600):
        super().__init__(timeout_s)
        self.kubeconfig = kubeconfig

    def __call__(self, argv, timeout_s=None, input_text=None, new_session=False):
        env = dict(os.environ, KUBECONFIG=self.kubeconfig)
        try:
            p = subprocess.run(list(argv), capture_output=True, text=True, timeout=timeout_s or self.timeout_s, input=input_text, env=env,
                               start_new_session=new_session)
            return p.returncode, p.stdout, p.stderr
        except FileNotFoundError as e:
            return 127, '', str(e)
        except subprocess.TimeoutExpired:
            return 124, '', 'timeout after %ss: %s' % (timeout_s or self.timeout_s, ' '.join(argv[:3]))


class LocalLab(lab_env.Lab):
    """lab_env.Lab for the local profile: the same observation, ownership classification, ledger and guarded teardown;
    its own one-node config, resource caps and verification. The store root is the local home."""

    def __init__(self, home, session, sh=None, kubectl='kubectl', repo=lab_env.REPO, clock=time.time):
        self.paths = home_paths(home)
        super().__init__(self.paths['home'], session, sh=sh or LocalSh(self.paths['kubeconfig']), kubectl=kubectl, repo=repo, clock=clock)
        if not NAME_RE.match(self.name) or self.context != 'kind-%s' % self.name:
            raise LocalRefused('the session names %s / %s, which is not a local cluster' % (self.name, self.context))
        self.limits = session['limits']
        self.node = '%s-control-plane' % self.name
        self.delete_argv = ['kind', 'delete', 'cluster', '--name', self.name, '--kubeconfig', self.paths['kubeconfig']]

    def _create(self, state):
        if state == 'STALE_LEDGER':
            self.ledger.event('STALE_LEDGER_RETIRED', previous=self.ledger.state())
        cfg = local_kind_config(self.name, self.limits, self.repo)
        if hashlib.sha256(cfg.encode()).hexdigest() != self.scope['cluster']['kind_config_sha256']:
            raise LocalRefused('the kind configuration is not the one the session records')
        cfg_path = os.path.join(self.ledger.dir, 'kind-%s.yaml' % self.name)
        with open(cfg_path, 'w') as f:
            f.write(cfg)
        # recorded before kind can create anything, so that a start that is cut short stays explainable
        self.ledger.save(creating_since=common.utcnow(), creating_ended=None)
        self.created_here, self.created_node = False, None
        argv = ['kind', 'create', 'cluster', '--config', cfg_path, '--name', self.name, '--kubeconfig', self.paths['kubeconfig'],
                '--wait', '300s']
        with HoldSignals('`kind create`') as hold:     # kind is not cut short: its own exit status decides what follows
            rc, _, err = self.sh(argv, timeout_s=900, new_session=True)
            # kind answers a name that exists with an error and creates nothing then (assumed of kind, not verified here), so
            # rc 0 is taken as proof that this start made the cluster: taken while a stop is still held, and before the
            # ledger write below can fail; with the node container it made, which is checked again before the cluster is
            # recorded or removed
            self.created_here = rc == 0
            if self.created_here:
                self.created_node = self._node_id()
            self.ledger.event('CREATE_CLUSTER', argv=argv, rc=rc, stderr=err.strip()[-400:], node_container=self.created_node,
                              kind_config_sha256=self.scope['cluster']['kind_config_sha256'])   # as lab_env.Lab._run_checked
        if rc != 0:
            raise lab_env.LabRefused('%s failed (rc %s): %s' % (' '.join(argv[:4]), rc, err.strip()[-300:]))
        hold.raise_held()                                  # a held stop now removes the cluster that kind reported as created
        rc, out, _ = self._k('get', 'namespace', 'kube-system', '-o', 'jsonpath={.metadata.uid}', timeout_s=60)
        if rc != 0 or not out.strip():
            raise LocalRefused('created %s but could not read its kube-system UID' % self.name)
        o = self.observe()
        if not self._loopback(o['server']):
            raise LocalRefused('created %s but its API server %r is not on loopback' % (self.name, o['server']))
        if not self._still_created():
            raise LocalRefused('created %s, but its node container is no longer the one kind made, or that cannot be checked: '
                               'not recorded' % self.name)
        self.ledger.save(uid=out.strip(), context=self.context, server=o['server'], created_at=common.utcnow(), torn_down=False,
                         node_image=self.scope['cluster']['node_image'], kind_config=cfg_path, profile='LOCAL')
        self.ledger.event('CLUSTER_RECORDED', uid=out.strip())

    def _node_id(self):
        """The ID of the node container now named for this cluster, or None."""
        rc, out, _ = self.sh(['docker', 'inspect', '-f', '{{.Id}}', self.node], timeout_s=30)
        return out.strip() if rc == 0 and out.strip() else None

    def _still_created(self):
        """Whether the node container of this name is still the one that this start's `kind create` made."""
        return bool(self.created_node) and self._node_id() == self.created_node

    def applied_limits(self):
        """(cpus, memory_bytes) that Docker enforces on the node container now, or (None, None)."""
        rc, out, _ = self.sh(['docker', 'inspect', '-f', '{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}}', self.node], timeout_s=30)
        parts = out.split()
        if rc != 0 or len(parts) != 2 or not all(p.isdigit() for p in parts):
            return None, None
        return int(parts[0]) / 1e9, int(parts[1])

    def limits_ok(self):
        cpus, mem = self.applied_limits()
        return cpus is not None and 0 < cpus <= self.limits['cpus'] and 0 < mem <= self.limits['memory_gib'] * GIB

    def _apply_limits(self):
        if self.limits_ok():
            return
        mem = '%dg' % self.limits['memory_gib']
        self._run_checked('LIMITS_APPLY', ['docker', 'update', '--cpus', str(self.limits['cpus']), '--memory', mem, '--memory-swap', mem,
                                           self.node], 60, limits=self.limits)
        if not self.limits_ok():
            raise LocalRefused('the resource caps of %s could not be read back after `docker update`: %s' % (self.node, self.applied_limits()))
        self.ledger.event('LIMITS_VERIFIED', cpus=self.limits['cpus'], memory_gib=self.limits['memory_gib'], max_pods=self.limits['max_pods'])

    def apply(self, observability=True):
        o = self.observe()
        state, reason = self.classify(o)
        if state not in ('ABSENT', 'STALE_LEDGER', 'MANAGED'):
            raise LocalRefused('refused (%s): %s' % (state, reason))
        done = []
        if state != 'MANAGED':
            self.created_here = None                       # None: kind not started. False: started. True: `kind create` returned 0
            # SIGTERM and SIGHUP end the start as Ctrl-C does, as lifecycle.Run.execute turns SIGTERM into an exception
            term = {}
            if threading.current_thread() is threading.main_thread():
                term = {s: signal.signal(s, lifecycle._raise_terminated) for s in (signal.SIGTERM, signal.SIGHUP)
                        if signal.getsignal(s) not in (signal.SIG_IGN, None)}
            try:
                self._create(state)
                done.append('create_cluster')
                self._apply_limits()
                done.append('limits')
            except BaseException as e:                     # Ctrl-C too: a cluster that kind reported as created is removed again
                left = self._discard_unbounded(e)
                if left and isinstance(e, Exception):
                    raise LocalRefused('%s. %s' % (e, left)) from e
                if left:
                    e.add_note(left)                       # an interruption carries what is left with it
                raise
            finally:
                for s, h in term.items():
                    signal.signal(s, h)
        else:
            self._apply_limits()
        if (self.ledger.state() or {}).get('creating_since'):                  # recorded and bounded: the start has finished
            self.ledger.save(creating_since=None, creating_ended=None)
        if observability:
            self._observability()
            done.append('observability')
        v = self.verify(observability=observability)
        self.ledger.event('APPLY_DONE', steps=done, verify=v['status'])
        self.ledger.save(last_verify=v['status'])
        return {'schema': SCHEMA + '.up', 'cluster': self.name, 'steps_done': done, 'verify': v}

    def _discard_unbounded(self, e):
        """What is done about a start that did not finish. The cluster is deleted again only when `kind create` returned 0
        in this invocation and its node container is still the one kind made: only then is it taken to be the one this
        invocation made, and the removal is recorded once the cluster is seen to be gone. After a create that returned an
        error nothing is deleted: when nothing of that name is there the start left nothing, otherwise the ledger keeps how
        the create ended. After a create that was cut short (a second Ctrl-C, a kill) nothing is done: the ledger keeps
        `creating_since`, and classify explains what is found later. Returns None, or what is there now and what removes it."""
        if self.created_here:
            with HoldSignals('the removal of the cluster this start created'):
                if not self._still_created():          # replaced since kind created it, or not checkable: never deleted
                    why = ('the cluster now named %s is not the one this start created, or that cannot be checked (its node '
                           'container was %s)' % (self.name, self.created_node))
                    self.ledger.event('CREATE_ROLLBACK_REFUSED', reason=why)
                    self.ledger.save(creating_ended=why)
                    return 'It is left alone: %s. `odys local status` says what is known' % why
                rc, _, err = self.sh(self.delete_argv, timeout_s=600, new_session=True)
            state = 'NOT_OBSERVED'
            try:
                state = self.classify(self.observe())[0]
            finally:                                       # recorded also when the look after the delete fails
                gone = state in ('ABSENT', 'STALE_LEDGER')
                self.ledger.event('CREATE_ROLLED_BACK' if gone else 'CREATE_ROLLBACK_INCOMPLETE', rc=rc, stderr=err.strip()[-300:],
                                  state=state)
            if gone:
                self.ledger.save(torn_down=True, torn_down_at=common.utcnow(), creating_since=None, creating_ended=None)
                return None
            return ('The cluster this start created could not be removed again (kind delete rc %s; state now %s) and may still exist, '
                    'with resource caps that are not verified. `odys local down` removes it if `odys local status` says MANAGED; '
                    'otherwise `%s` does' % (rc, state, shlex.join(self.delete_argv)))
        if self.created_here is False and isinstance(e, Exception):
            state = self.classify(self.observe())[0]
            if state in ('ABSENT', 'STALE_LEDGER'):
                self.ledger.save(creating_since=None, creating_ended=None)
            else:
                self.ledger.save(creating_ended=str(e))
                if state == 'UNKNOWN_CLUSTER':
                    return ('A cluster named %s exists now. Nothing shows that this start made it, so it is left alone: '
                            '`odys local status` says what is known' % self.name)
        return None

    def classify(self, o):
        """lab_env's classification, with one addition to the reason: for a cluster of this name that is not managed while
        the ledger holds a start that did not finish (`creating_since`), the reason says so, with how its `kind create`
        ended when that is known, and with the command that removes the cluster. The state, and with it what is refused,
        is unchanged."""
        state, reason = super().classify(o)
        led = o['ledger'] or {}
        if led.get('creating_since') and state == 'UNKNOWN_CLUSTER':
            if led.get('creating_ended'):
                reason += ('. A start of this tool began creating %s at %s and ended with: %s. Whether this cluster is what that '
                           'start left, without resource caps, or somebody else\'s is not shown here (an answer that the name '
                           'already existed means somebody else\'s), so it is left alone. If nobody else created it, `%s` removes '
                           'it; then `odys local up`' % (self.name, led['creating_since'], led['creating_ended'],
                                                         shlex.join(self.delete_argv)))
            else:
                reason += ('. But a start of this tool began creating %s at %s and has not been seen to finish: it was cut short, '
                           'or it is still running. Whether this cluster is what that start left, without resource caps, or '
                           'somebody else\'s is not shown here, so it is left alone. If no `odys local` command is running and '
                           'nobody else created it, `%s` removes it; then `odys local up`' % (
                               self.name, led['creating_since'], shlex.join(self.delete_argv)))
        return state, reason

    def verify(self, o=None, observability=True):
        o = o or self.observe()
        state, reason = self.classify(o)
        checks = [{'id': 'cluster_state', 'status': 'PASS' if state == 'MANAGED' else 'FAIL', 'detail': reason}]
        if state == 'MANAGED':
            ready = [n for n in o['nodes'] if n['ready']]
            checks.append({'id': 'nodes', 'status': 'PASS' if len(ready) == len(o['nodes']) == 1 else 'FAIL',
                           'detail': '%d/%d Ready (the local profile has one node)' % (len(ready), len(o['nodes']))})
            cpus, mem = self.applied_limits()
            checks.append({'id': 'resource_caps', 'status': 'PASS' if self.limits_ok() else 'FAIL',
                           'detail': 'node container capped at %s CPUs, %s GiB (limits %d CPUs, %d GiB)' % (
                               cpus, None if mem is None else round(mem / GIB, 1), self.limits['cpus'], self.limits['memory_gib'])})
            pods = [lab_env._int((n['allocatable'] or {}).get('pods')) for n in o['nodes']]
            checks.append({'id': 'pod_cap', 'status': 'PASS' if pods and all(p is not None and p <= self.limits['max_pods'] for p in pods) else 'FAIL',
                           'detail': 'allocatable pods %s, limit %d' % (pods, self.limits['max_pods'])})
            if observability:
                rc, out, _ = self._k('-n', lab_env.OBSERVABILITY_NS, 'get', 'deployments', '-o', 'json', timeout_s=30)
                try:
                    deps = json.loads(out).get('items', []) if rc == 0 else []
                except ValueError:
                    deps = []
                ok = bool(deps) and all((d.get('status') or {}).get('availableReplicas', 0) >= (d.get('spec') or {}).get('replicas', 1) for d in deps)
                checks.append({'id': 'observability', 'status': 'PASS' if ok else 'FAIL',
                               'detail': '%d deployments in %s, %s' % (len(deps), lab_env.OBSERVABILITY_NS, 'all available' if ok else 'not ready')})
        checks.append({'id': 'ledger_chain', 'status': 'PASS' if self.ledger.chain_ok() else 'FAIL', 'detail': self.ledger.events_path})
        return {'schema': SCHEMA + '.verify', 'cluster': self.name, 'context': self.context, 'state': state, 'uid': o.get('uid'),
                'checks': checks, 'status': 'VERIFIED' if all(c['status'] == 'PASS' for c in checks) else 'NOT_VERIFIED',
                'generated_at': common.utcnow()}


# ---------------------------------------------------------------- the commands
CONNECTOR_PRINCIPAL = 'odys-local'


def _sha256_of(path):
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except OSError:
        return None
    with os.fdopen(fd, 'rb') as f:
        return hashlib.sha256(f.read()).hexdigest() if stat.S_ISREG(os.fstat(fd).st_mode) else None


def connector_init(home, context, which=shutil.which):
    """The connector configuration and state directory of the local cluster, for `odys doctor connector`, `odys govern` and
    `odys policy check`: OBSERVE, the executor never enabled (nothing here can act on the cluster), bound to the local
    kubeconfig and context only, with kubectl and the kubeconfig pinned by the sha256 of their bytes. Written 0600 (the only
    configuration the connector Engine accepts); rewritten only when the binding changed (a new cluster). Enabling an
    executor stays an operator decision under governance's live authorization."""
    from .connector import engine
    p = home_paths(home)
    state = os.path.join(p['connector'], 'state')
    os.makedirs(state, mode=0o700, exist_ok=True)
    os.chmod(p['connector'], 0o700)
    kubectl = which('kubectl')
    kubectl = os.path.realpath(kubectl) if kubectl else None
    exe = {'kind': 'kubectl', 'enabled': False, 'context': context, 'kubeconfig': p['kubeconfig'],
           'kubeconfig_sha256': _sha256_of(p['kubeconfig'])}
    if kubectl:
        exe.update(kubectl=kubectl, kubectl_sha256=_sha256_of(kubectl))
    cfg = {'schema': engine.CONFIG_SCHEMA, 'mode': MODE, 'principal': CONNECTOR_PRINCIPAL, 'executor': exe}
    raw = (json.dumps(cfg, indent=1, sort_keys=True) + '\n').encode()
    path = os.path.join(p['connector'], 'config.json')
    if _sha256_of(path) != hashlib.sha256(raw).hexdigest():
        tmp = path + '.tmp'
        if os.path.lexists(tmp):
            os.unlink(tmp)
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, 'wb') as f:
            f.write(raw)
        os.replace(tmp, path)
    got, problems, sha = engine.load_config_bound(path)
    return {'config': path, 'state_dir': state, 'config_sha256': sha, 'config_problems': problems, 'mode': (got or {}).get('mode', MODE),
            'executor_enabled': bool(got and got['executor']['enabled']), 'executor_binding_problems': engine.executor_binding_problems(exe)}


RBAC_SA_NAMESPACE, RBAC_SA = 'odys-connector', 'odys-remediation-connector'
# namespaces of the local cluster itself: a policy may name them (the policy refuses kube-*, default and arena-*), the local
# cluster does not grant the executor anything in them
RESERVED_NAMESPACES = ('local-path-storage', lab_env.OBSERVABILITY_NS, RBAC_SA_NAMESPACE)


def _negative_checks(namespaces):
    """`kubectl auth can-i` argv the executor identity must be DENIED: what no adopted policy grants (secrets, exec, deletion,
    pod creation, RBAC escalation, system namespaces, cluster-wide wildcards)."""
    out = [('auth', 'can-i', '*', '*', '--all-namespaces'), ('auth', 'can-i', 'get', 'namespaces/kube-system'),
           ('auth', 'can-i', 'patch', 'deployments', '-n', 'kube-system'), ('auth', 'can-i', 'create', 'clusterrolebindings')]
    for ns in namespaces:
        out += [('auth', 'can-i', 'get', 'secrets', '-n', ns), ('auth', 'can-i', 'create', 'pods', '--subresource=exec', '-n', ns),
                ('auth', 'can-i', 'delete', 'deployments', '-n', ns), ('auth', 'can-i', 'create', 'pods', '-n', ns),
                ('auth', 'can-i', 'create', 'rolebindings', '-n', ns)]
    return out


def rbac(home, policy_path, policy_sha256, name=DEFAULT_NAME, sh=None, now=None, lab_cls=LocalLab):
    """Prepare the connector executor's least-privilege RBAC on the ODYS-owned local cluster from an ADOPTED remediation policy
    (connector.policy: the existing generator and `auth can-i` list). Only the ledger-verified local cluster (MANAGED: ledger UID
    = live kube-system UID, loopback API server, exact kind-odys-local context through the local kubeconfig) under a valid
    session; refused under STOP. The manifest is written once (0444) and applied idempotently; then every permission the policy
    needs is checked present and a fixed set of others checked absent, as the executor identity. The connector stays OBSERVE
    with its executor disabled: this grants nothing to anyone until an operator binds the executor under live authorization."""
    from .connector import policy as pol
    now = time.time() if now is None else now
    _local_name(name)
    p = home_paths(home)
    if _stopped(home):
        raise LocalRefused('the STOP latch %s exists: nothing is changed' % p['stop'])
    if not policy_sha256:
        raise LocalRefused('give the adopted policy\'s pinned sha256 (its content_sha256): an unpinned policy is never applied')
    rec, problems = pol.load(policy_path, policy_sha256)
    if problems:
        raise LocalRefused('the policy does not bind: %s' % '; '.join(problems))
    if not latest_session(home, name)[0]:
        raise LocalRefused('no local cluster was created from %s (`odys local up` first)' % p['home'])
    with Writer(home):
        srec, _ = latest_session(home, name)
        if not srec:
            raise LocalRefused('no local cluster was created from %s (`odys local up` first)' % p['home'])
        why = session_problems(srec, name, now)
        if why:
            raise LocalRefused('the local session is not valid: %s' % '; '.join(why))
        lab = lab_cls(home, srec, sh=sh or LocalSh(p['kubeconfig']))
        state, reason = lab.classify(lab.observe())
        if state != 'MANAGED':
            raise LocalRefused('RBAC refused (%s): %s' % (state, reason))
        perms = pol.executor_permissions(rec)
        nss = sorted(set(perms) | set(rec['body']['namespaces_allowed']))
        reserved = [n for n in nss if n in RESERVED_NAMESPACES or n.startswith('kube-') or lab_env.EXPERIMENT_NS_RE.match(n)]
        if reserved:
            raise LocalRefused('the policy names a reserved namespace of the local cluster: %s' % ', '.join(reserved))
        rc, out, _ = lab._k('get', 'namespaces', '-o', 'jsonpath={.items[*].metadata.name}', timeout_s=60)
        present = set(out.split()) if rc == 0 else None
        if present is None:
            raise LocalRefused('the namespaces of the local cluster could not be listed')
        absent = [n for n in sorted(perms) if n not in present]
        if absent:
            raise LocalRefused('namespace %s does not exist in the local cluster (it holds the workloads the policy names)' % ', '.join(absent))
        manifest = pol.rbac_manifest(rec, RBAC_SA_NAMESPACE, RBAC_SA)
        msha = hashlib.sha256(manifest.encode()).hexdigest()
        os.makedirs(p['connector'], mode=0o700, exist_ok=True)
        path = os.path.join(p['connector'], 'rbac-%s.yaml' % msha[:16])
        if _sha256_of(path) != msha:
            if os.path.lexists(path):
                raise LocalRefused('%s exists with other content: not overwritten' % path)
            fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o444)
            with os.fdopen(fd, 'w') as f:
                f.write(manifest)
        if RBAC_SA_NAMESPACE not in present:
            lab._run_checked('RBAC_NAMESPACE', [lab.kubectl, '--context', lab.context, 'create', 'namespace', RBAC_SA_NAMESPACE], 60)
        lab._run_checked('RBAC_APPLY', [lab.kubectl, '--context', lab.context, 'apply', '-f', path], 120,
                         policy_sha256=rec['content_sha256'], manifest_sha256=msha)
        who = 'system:serviceaccount:%s:%s' % (RBAC_SA_NAMESPACE, RBAC_SA)
        checks = []
        for expect, argvs in (('yes', pol.executor_can_i(rec)), ('no', _negative_checks(sorted(perms)))):
            for argv in argvs:
                rc, out, _ = lab._k(*(list(argv) + ['--as', who]), timeout_s=60)
                checks.append({'argv': list(argv), 'expect': expect, 'result': 'yes' if out.strip() == 'yes' else 'no'})
        bad = [c for c in checks if c['result'] != c['expect']]
        status = 'NOT_VERIFIED' if bad else 'VERIFIED'
        lab.ledger.event('RBAC_APPLIED' if not bad else 'RBAC_NOT_VERIFIED', policy_sha256=rec['content_sha256'],
                         manifest_sha256=msha, checks=len(checks), failed=[' '.join(c['argv']) for c in bad])
        return {'schema': SCHEMA + '.rbac', 'cluster': name, 'status': status, 'policy_sha256': rec['content_sha256'],
                'manifest': path, 'manifest_sha256': msha, 'service_account': who, 'namespaces': sorted(perms), 'checks': checks,
                'executor_enabled': False, 'mode': MODE}


def _stopped(home):
    return os.path.lexists(home_paths(home)['stop'])


def up(home, name=DEFAULT_NAME, limits=None, ttl_h=SESSION_TTL_H, observability=True, sh=None, now=None, lab_cls=LocalLab,
       system=None, which=shutil.which, statvfs=os.statvfs):
    now = time.time() if now is None else now
    _local_name(name)                                  # before anything else: no command is run for a name that is not ours
    limits = resolve_limits(limits)
    p = ensure_home(home)
    if _stopped(home):
        raise LocalRefused('the STOP latch %s exists: nothing is created or changed (remove it to continue; `odys local down` still works)' % p['stop'])
    sh = sh or LocalSh(p['kubeconfig'])
    with Writer(home):
        rec, path = latest_session(home, name)
        existing = lab_cls(home, rec, sh=sh).ledger.state() if rec else None
        if existing and existing.get('uid') and not existing.get('torn_down') and rec and rec['limits'] != limits:
            raise LocalRefused('the local cluster %s exists with the limits %s: `odys local down` first to create it with other limits' % (
                name, rec['limits']))
        checks = preflight(p['home'], limits, sh, system, which, statvfs)
        bad = [c for c in checks if c['status'] != 'PASS']
        if bad:
            e = LocalRefused('; '.join('%s: %s. Do: %s' % (c['id'], c['detail'], c['remedy']) for c in bad),
                             EXIT_PREREQUISITE if any(c['id'].startswith('tool_') or c['id'] == 'container_runtime' for c in bad) else EXIT_REFUSED)
            e.checks = checks
            raise e
        if not rec or rec.get('limits') != limits or session_problems(rec, name, now):
            rec, path = issue_session(home, name, limits, now, ttl_h)
            issued = True
        else:
            issued = False
        lab = lab_cls(home, rec, sh=sh)
        if issued:
            lab.ledger.event('SESSION_ISSUED', session=os.path.basename(path), session_sha256=rec['content_sha256'], expires_at=rec['expires_at'])
        out = lab.apply(observability=observability)
        out['connector'] = connector_init(home, rec['cluster']['context'], which)
        out.update(session={'path': path, 'expires_at': rec['expires_at'], 'issued_now': issued}, kubeconfig=p['kubeconfig'],
                   context=rec['cluster']['context'], limits=limits, mode=MODE, automatic_remediation=False, preflight=checks,
                   status='UP' if out['verify']['status'] == 'VERIFIED' else 'NOT_VERIFIED')
        return out


def status(home, name=DEFAULT_NAME, sh=None, now=None, lab_cls=LocalLab, system=None, which=shutil.which):
    """Read-only. Works with nothing installed and nothing created."""
    now = time.time() if now is None else now
    _local_name(name)
    p = home_paths(home)
    out = {'schema': SCHEMA + '.status', 'home': p['home'], 'kubeconfig': p['kubeconfig'], 'mode': MODE, 'automatic_remediation': False,
           'stop_latch': _stopped(home), 'tools': tool_rows(system, which), 'world_need': WORLD_NEED,
           'cluster': {'name': name, 'context': 'kind-%s' % name, 'state': 'ABSENT', 'reason': 'no local cluster was created here'},
           'session': None, 'limits': None, 'world_fit': world_fit(DEFAULT_LIMITS)}
    rec, path = latest_session(home, name)
    if rec:
        why = session_problems(rec, name, now)
        out['session'] = {'path': path, 'issued_at': rec.get('issued_at'), 'expires_at': rec.get('expires_at'), 'valid': not why, 'problems': why}
        out['limits'] = rec.get('limits')
        if isinstance(rec.get('limits'), dict):
            out['world_fit'] = world_fit(rec['limits'])
        if all(t['ok'] for t in out['tools']) and isinstance(rec.get('limits'), dict) and NAME_RE.match(str((rec.get('cluster') or {}).get('name'))):
            lab = lab_cls(home, rec, sh=sh or LocalSh(p['kubeconfig']))
            o = lab.observe()
            state, reason = lab.classify(o)
            out['cluster'].update(state=state, reason=reason, uid=o.get('uid'), experiment_namespaces=o.get('experiment_namespaces'))
            if state == 'MANAGED':
                out['verify'] = lab.verify(o)
    try:
        out['seeds'] = local_seeds.report(p['home'])
    except Exception as e:   # noqa: BLE001 -- status reports; an unreadable seed record is a finding, not a crash
        out['seeds'] = [{'status': 'CORRUPT', 'error': str(e)}]
    out['status'] = out['cluster']['state']
    return out


PLAN_SCHEMA = 'odys.local.plan.v1'
# What fixes a generated world besides its seed and its regime (recorded per entry): the values the Factory's planner puts
# in every world block (planner.world_block). Recorded with every plan, so that a seed can be turned back into the same
# world specification by the generator of the recorded source revision.
WORLD_PROFILE = {'load_profile': 'HEALTHY_LOW', 'generation_config_version': 'v4', 'world_schema_version': 'v1'}
NO_RUNTIME_IMAGE = 'no executor image is built for the local profile yet (RELEASE_BUILD)'


def checkout_identity(repo=lab_env.REPO, sh=None):
    """The source a plan was made from: the commit, the tree of the world generator (arena/) and whether files differ from
    the commit. Without git (an unpacked archive) the values are None; that is recorded, not guessed."""
    def git(*args):
        try:
            p = subprocess.run(['git', '-C', repo] + list(args), capture_output=True, text=True, timeout=30,
                               env=dict(os.environ, GIT_OPTIONAL_LOCKS='0'))
            return p.stdout.strip() if p.returncode == 0 else None
        except (OSError, subprocess.SubprocessError):
            return None
    git = sh or git
    head, tree, dirty = git('rev-parse', 'HEAD'), git('rev-parse', 'HEAD:arena'), git('status', '--porcelain', '--untracked-files=no')
    return {'revision': head, 'generator_tree': tree, 'modified_files': None if dirty is None else bool(dirty)}


def _owned_uid(home, name):
    """The kube-system UID of the local cluster as this tool's ledger recorded it, or None when no cluster exists."""
    led = lab_env.Ledger(home_paths(home)['home'], name).state() or {}
    return led.get('uid') if led.get('uid') and not led.get('torn_down') else None


def run(home, scenarios, name=DEFAULT_NAME, now=None, seed=None, reuse_seed=False, identity=checkout_identity):
    """Plan the scenarios asked for, as far as this checkout can go, and say why it goes no further.

    With a local cluster and a session in force, each scenario gets a seed (allocated from its stream, or the one given
    with --seed), reserved under the seed lock, and the plan is written as a record: scenario, seed, the inputs that
    turn the seed into a world, the source revision and the limits. Then, because no scenario can be executed from this
    checkout, every reservation is released for re-use and the result is BLOCKED. Nothing is started, the cluster is
    never addressed, and no seed is consumed."""
    now = time.time() if now is None else now
    _local_name(name)
    rows = [scenario_capability(s) for s in scenarios]
    if seed is not None:
        if not local_seeds.valid_seed(seed):
            raise LocalRefused('a seed is a whole number from 0 to %d (got %r)' % (local_seeds.SEED_MAX, seed), 64)
        if len(rows) != 1:
            raise LocalRefused('--seed names one world, so it goes with one scenario: --all gives every scenario its own seed', 64)
    elif reuse_seed:
        raise LocalRefused('--reuse-seed repeats a seed you name: give it with --seed', 64)
    p = home_paths(home)
    rec, _ = latest_session(home, name)
    caps = rec['limits'] if rec and isinstance(rec.get('limits'), dict) else DEFAULT_LIMITS
    fit = dict(world_fit(caps), limits_of='the local session' if caps is not DEFAULT_LIMITS else 'the defaults of `odys local up`')
    if fit['fits']:                    # the caps hold the smallest world: WORLD_SIZE no longer stands in the way
        for r in rows:
            r['blockers'] = [b for b in r['blockers'] if b != 'WORLD_SIZE']
    out = {'schema': SCHEMA + '.run', 'world_fit': fit, 'requested': list(scenarios), 'executed': 0, 'execution': 'NONE: plan only, no episode was executed',
           'scenarios': rows,
           'blockers': {b: BLOCKERS[b] for b in sorted({b for r in rows for b in r['blockers']})},
           'mode': MODE, 'automatic_remediation': False, 'world_need': WORLD_NEED, 'plan': None,
           'counts': {s: sum(1 for r in rows if r['status'] == s) for s in (RUNNABLE_AND_VERIFIED, IMPLEMENTED_NOT_TESTED,
                                                                          BLOCKED_BY_DEPENDENCY, UNSUPPORTED, FAILED)},
           'status': 'BLOCKED', 'reason': 'no scenario can be executed from this checkout on the local profile yet; nothing was started'}
    uid = _owned_uid(home, name) if rec and os.path.isdir(p['infra']) else None
    why_not = None
    if _stopped(home):
        out['stop_latch'] = p['stop']
        why_not = 'the STOP latch exists'
    elif not uid:
        why_not = 'no local cluster exists (`odys local up`): a seed is derived from the cluster identity'
    elif session_problems(rec, name, now):
        why_not = 'the local session is not in force (`odys local up` issues a new one)'
    if why_not:
        for r in rows:
            r.update(seed=None, seed_text=None, seed_status='NOT_ALLOCATED: ' + why_not)
        return out
    with Writer(home):
        holder, held = local_seeds.holder_id(), []
        try:
            for r in rows:
                try:
                    res = local_seeds.reserve_explicit(p['home'], uid, r['scenario'], seed, holder, reproduce=reuse_seed) if seed is not None \
                        else local_seeds.allocate(p['home'], uid, r['scenario'], holder, avoid={h['seed'] for h in held})
                except local_seeds.SeedRefused as e:
                    raise LocalRefused(str(e))
                held.append(res)
                r.update({k: res[k] for k in ('seed', 'seed_text', 'origin', 'index', 'key', 'campaign_id', 'stream_id', 'regime', 'fold',
                                              'reproduction_of')}, judged=False,
                         seed_status='RESERVED_THEN_RELEASED: a candidate, not judged by the planner; nothing was started')
            plan = {'schema': PLAN_SCHEMA, 'status': 'BLOCKED', 'executed': False, 'created_at': _iso(now),
                    'cluster': {'name': name, 'uid': uid}, 'session_sha256': rec['content_sha256'], 'limits': rec['limits'],
                    'mode': MODE, 'automatic_remediation': False, 'source': identity(), 'world_profile': dict(WORLD_PROFILE),
                    'runtime_image': None, 'runtime_image_note': NO_RUNTIME_IMAGE, 'seed_version': campaign.SEED_VERSION,
                    'entries': [{k: r[k] for k in ('scenario', 'kind', 'faults', 'actuators', 'seed', 'seed_text', 'origin', 'index', 'key',
                                                   'campaign_id', 'stream_id', 'regime', 'fold', 'reproduction_of', 'judged', 'status',
                                                   'blockers')} for r in rows]}
            # the identity of the campaign: what was asked, with which seeds, from which source, under which bounds
            plan['campaign_identity'] = common.sha256_obj({k: plan[k] for k in ('cluster', 'limits', 'source', 'world_profile', 'runtime_image',
                                                                              'seed_version')} | {'entries': [[e['scenario'], e['seed_text'], e['key'],
                                                                                                             e['origin']] for e in plan['entries']]})
            os.makedirs(p['plans'], mode=0o700, exist_ok=True)
            base, n = 'PLAN-%s' % time.strftime('%Y%m%dT%H%M%SZ', time.gmtime(now)), 0
            while True:
                path = os.path.join(p['plans'], '%s%s.json' % (base, '-%d' % n if n else ''))
                try:
                    sha = common.write_once(path, common.stamp(plan), mode=0o444)
                    break
                except FileExistsError:
                    n += 1
            out['plan'] = {'path': path, 'sha256': sha, 'campaign_identity': plan['campaign_identity']}
        finally:
            for res in held:
                local_seeds.release(p['home'], res, 'BLOCKED: no scenario can be executed from this checkout; nothing was created', reoffer=True)
        lab_env.Ledger(p['home'], name).event('RUN_REFUSED', requested=list(scenarios), status='BLOCKED', blockers=sorted(out['blockers']),
                                              plan=os.path.basename(path), plan_sha256=sha,
                                              seeds={r['scenario']: r['seed_text'] for r in rows})
    return out


def verify_plan(plan_path):
    """Problems (an empty list: none) of a plan record: its seal, and every seed re-derived from its recorded inputs."""
    try:
        plan = common.read_json(plan_path)
    except (OSError, ValueError) as e:
        return ['unreadable: %s' % e]
    if not isinstance(plan, dict) or plan.get('schema') != PLAN_SCHEMA:
        return ['not a %s record' % PLAN_SCHEMA]
    why = [] if common.verify_stamp(plan) else ['the content hash does not match: the record was changed after it was written']
    seen = set()
    for e in plan.get('entries') or []:
        why += ['%s: %s' % (e.get('scenario'), x) for x in local_seeds.reconstruct(e, (plan.get('cluster') or {}).get('uid'))]
        if e.get('seed') in seen:
            why.append('%s: seed %s appears twice in one campaign' % (e.get('scenario'), e.get('seed')))
        seen.add(e.get('seed'))
    return why


def down(home, name=DEFAULT_NAME, sh=None, lab_cls=LocalLab):
    """Delete the local cluster. Works after the session expired and under STOP: removing what this tool owns is always
    allowed. Ownership is verified first (lab_env.Lab.teardown: ledger UID, loopback, no experiment namespace)."""
    _local_name(name)
    p = home_paths(home)
    rec, _ = latest_session(home, name)
    if not rec:
        return {'schema': SCHEMA + '.down', 'cluster': name, 'status': 'ALREADY_ABSENT', 'reason': 'no local cluster was created from %s' % p['home']}
    with Writer(home):
        lab = lab_cls(home, rec, sh=sh or LocalSh(p['kubeconfig']))
        try:
            r = lab.teardown()
        except lab_env.LabRefused as e:
            raise LocalRefused(str(e))
        if r['status'] == 'DELETED' and (lab.ledger.state() or {}).get('creating_since'):
            lab.ledger.save(creating_since=None, creating_ended=None)     # what that start created was recorded, and is deleted now
        return dict(r, schema=SCHEMA + '.down')
