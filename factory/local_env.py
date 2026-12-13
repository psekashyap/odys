"""The ODYS-owned clusters on a workstation: disposable kind clusters this tool creates, runs on and deletes (stdlib).

    odys up [--clusters N]   create (or adopt again) N Factory-topology clusters, bounded, with the build's runtime image,
                             the provider images (Kafka, RabbitMQ, MinIO, PostgreSQL, Redis) and observability
    odys run S|--all         every scenario through the Factory's own runner, one episode at a time (execute)
    odys status | stop | down

`odys up` is the user's explicit request for bounded, disposable clusters; nothing else is asked for. Cluster i (0-based)
is named odys-local (i = 0) or odys-local-<i+1>, lives in its own home (cluster_slots: its kubeconfig, ledger, sessions,
writer lock LOCAL.lock and STOP latch) and has its own Prometheus port, PROM_PORT_BASE + i.

Safety rules (enforced below; the cluster lifecycle itself is lab_env.Lab, unchanged):
- only clusters named `odys-local` or `odys-local-<suffix>`; no other name can be given, so no other cluster can be
  addressed;
- its own kubeconfig file under its home: kind and kubectl never read or write ~/.kube/config, and kubectl always gets an
  explicit --context;
- a cluster is created only when absent. An existing one is used, or deleted, only when this tool's ledger recorded its
  kube-system UID, the live UID matches and its API server listens on loopback; anything else is refused and left alone;
- a start that does not finish deletes the cluster again only when its own `kind create` returned 0 and the node container
  is still the one kind made. A first Ctrl-C, SIGTERM or SIGHUP while `kind create` runs is held until kind has returned;
  a second one stops at once;
- CPU and memory of the node containers are capped (docker update) and read back; the pod count is capped in the kubelet
  configuration; free disk and the capacity of the container runtime are checked before anything is created;
- one writer per cluster (an exclusive lock), a STOP latch, a timeout on every external command;
- every change is appended to a hash-chained ledger, <home>/infra/LAB-<name>.events.jsonl.

RUN (execute). Each scenario is one Factory child (`cli.py factory ... run --family S`) on a verified cluster: the Factory
plans, admits, preflights, runs and verifies the cleanup of each episode itself. F06 and IC-1 first get their bad-deploy
image built, loaded on every node and verified (world_images.prepare_f06).

Exit: 0 done | 2 refused (a safety rule or a precondition) | 3 a prerequisite is missing or an episode failed | 64 usage.
"""
import contextlib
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

from . import common, lab_env, lifecycle, local_seeds

SCHEMA = 'odys.local.v1'
SESSION_SCHEMA = 'odys.local.session.v1'
SESSION_DECISION = 'LOCAL_DISPOSABLE_SESSION'
NAME_RE = re.compile(r'^odys-local(-[a-z0-9]{1,12})?$')
DEFAULT_NAME = 'odys-local'
ACTIONS = ('create_cluster', 'observability', 'teardown')
# The node topology of the local cluster. LOCAL: one node, for observation (the default). FACTORY: the Factory's own pinned
# three-node kind configuration (lab_env.kind_config), with the runtime image on every node: the only local cluster that
# the Factory's verifier (lab_env.Lab.verify) and its local admission (factory_cli.local_lab_context) accept.
TOPOLOGY_LOCAL, TOPOLOGY_FACTORY = 'LOCAL', 'FACTORY'
TOPOLOGIES = (TOPOLOGY_LOCAL, TOPOLOGY_FACTORY)
DIGEST_RE = re.compile(r'^sha256:[0-9a-f]{64}$')
# The mode of a session record issued before the session carried a remediation mode (OBSERVE, automatic remediation off):
# still a valid record, read as observe (session_mode).
MODE = 'OBSERVE'
# The one remediation mode switch (factory/policy/remediation-policy.json `mode`, overridden for one run by
# ODYS_REMEDIATION_MODE; connector/policy.py reads it): auto executes what the policy allows, observe decides and records only.
REMEDIATION_MODE_AUTO, REMEDIATION_MODE_OBSERVE = 'auto', 'observe'
REMEDIATION_MODES = (REMEDIATION_MODE_AUTO, REMEDIATION_MODE_OBSERVE)
REMEDIATION_MODE_ENV = 'ODYS_REMEDIATION_MODE'
# HIGH actions wait for an approval bound to their decision hash. Only the explicit campaign flag `odys run --approve-high
# auto` auto-approves them (recorded in CAMPAIGN.json, each approval recorded as "auto-approved by campaign configuration"
# with its decision hash and the source '--approve-high flag'). No policy file field or environment variable turns it on.
GIB = 2 ** 30
# The laptop profile. A 16 GiB workstation runs the container runtime in a VM of 8 to 12 GiB; the defaults leave room for
# it. These are safety bounds of the local cluster, not a claim about what a scenario world needs (WORLD_NEED below).
DEFAULT_LIMITS = {'cpus': 4, 'memory_gib': 8, 'max_pods': 60, 'min_free_disk_gib': 10}
# The range `up` accepts, up to a 32-vCPU host running the largest world (LARGE_WORLD_LIMITS). maxPods stays within the
# 254 pod addresses of kind's default /24 node pod CIDR.
LIMIT_RANGE = {'cpus': (2, 32), 'memory_gib': (4, 128), 'max_pods': (20, 250), 'min_free_disk_gib': (5, 200)}
MEMORY_HEADROOM_GIB = 1            # what the container runtime must have beyond the cluster's cap
SESSION_TTL_H, SESSION_TTL_MAX_H = 12, 24
# What admission needs for the smallest world the generator makes (profile small-sparse, 15 to 25 services):
# resources.assess on factory/profiles/small-sparse.json. Stated so that `status` and `run` can say it plainly.
WORLD_NEED = {'profile': 'small-sparse', 'services': '15-25', 'cpus': 7.5, 'memory_gib': 10.9, 'pods': 51}
# What the local cluster takes for itself before a world gets anything: the kind control plane and kube-system pods
# (kubeadm default requests, about 0.95 CPU, 0.29 GiB, 8 pods), the local-path provisioner and the observability pod
# (infra/arena-observability/deployment.yaml: 100m, 256Mi), plus memory the node uses beyond requests (kubelet,
# containerd, etcd, apiserver: about 1.5 GiB, an estimate) and disk for images (the kind node, runtime and world
# images: about 8 GiB, an estimate). Disk need is the guard's floor (disk_floor_gib, tools/guard/guard.py).
CLUSTER_OVERHEAD = {'cpus': 1.05, 'memory_gib': 0.55 + 1.5, 'pods': 10, 'free_disk_gib': 8}
DISK_NEED_GIB = 12
# The execution-capable profile: the smallest world plus that overhead, rounded up, with margin on memory and pods. The
# laptop defaults above stay the defaults; `up` takes these caps when they are asked for.
EXECUTION_LIMITS = {'cpus': 9, 'memory_gib': 14, 'max_pods': 64, 'min_free_disk_gib': 20}
# The caps of a 32-vCPU host (docs/SCALE.md). In the Factory topology node_caps gives each of the two workers 15.47 CPUs and
# 31,718 MiB, and each worker's kubelet admits 250 pods: a world gets 30.94 CPUs, 61.9 GiB and 500 pods. Every generated
# world, up to 200 services, fits the materializer's capacity check there (arena/internal/liveworld/scale_test.go).
# Admission (resources.assess, modelled usage for the profiles without live evidence) admits every built-in profile on
# these caps: large-dense needs 29.4 CPUs, 40.8 GiB and 354 pods. The resource guard stays the safety net.
LARGE_WORLD_LIMITS = {'cpus': 32, 'memory_gib': 64, 'max_pods': 250, 'min_free_disk_gib': 20}

EXIT_OK, EXIT_REFUSED, EXIT_PREREQUISITE, EXIT_BLOCKED = 0, 2, 3, 5

PROM_PORT_BASE = 19092          # factory_cli.PROM_PORT_BASE: cluster i forwards its Prometheus to PROM_PORT_BASE + i
MAX_CLUSTERS = 8
CLUSTERS_FILE = 'CLUSTERS.json'


def scenario_ids():
    """The scenarios `odys run --all` runs (planner.OFFERED), by code: F01-F09, DC-1v2, DC-2v2, IC-1, IC-2v2, QW-1v2. The code
    is a scenario's identity in every record; what users see and type is its plain name (scenario_names)."""
    from . import planner
    return list(planner.OFFERED)


def runnable_ids():
    """Every scenario `odys run <NAME>` takes and `odys scenarios` lists (planner.RUNNABLE): the 14 of scenario_ids() and
    the three healthy controls (HC-1..HC-3: healthy, healthy-harmless-deploy, healthy-traffic-surge), which run by name
    only and never with --all."""
    from . import planner
    return list(planner.RUNNABLE)


def cluster_name(index):
    return DEFAULT_NAME if index == 0 else '%s-%d' % (DEFAULT_NAME, index + 1)


def cluster_slots(base_home, n):
    """[{'index', 'name', 'home', 'prom_port'}] of `odys up --clusters n`: cluster 0 in the base home, cluster i in
    <base>/clusters/<name>; each has its own kubeconfig, ledger, writer lock and STOP latch."""
    if not isinstance(n, int) or isinstance(n, bool) or not 1 <= n <= MAX_CLUSTERS:
        raise LocalRefused('--clusters is 1 to %d (got %r)' % (MAX_CLUSTERS, n), 64)
    base = os.path.abspath(base_home)
    return [{'index': i, 'name': cluster_name(i), 'home': base if i == 0 else os.path.join(base, 'clusters', cluster_name(i)),
             'prom_port': PROM_PORT_BASE + i} for i in range(n)]


def cluster_store(store, name):
    """The store of cluster `name`: cluster 0 (DEFAULT_NAME) keeps the store itself, cluster i uses <store>/clusters/<name>, so
    clusters that run at once never share a writer lock, F06 records or run directories. The base store's STOP still stops
    every cluster (_launch_problem global_store)."""
    base = os.path.abspath(store)
    return base if name == DEFAULT_NAME else os.path.join(base, 'clusters', _local_name(name))


def registered_slots(base_home):
    """The slots `odys up` recorded in <base>/CLUSTERS.json (one slot, the base cluster, when there is no record)."""
    try:
        n = int(common.read_json(os.path.join(os.path.abspath(base_home), CLUSTERS_FILE))['clusters'])
    except (OSError, ValueError, KeyError, TypeError):
        n = 1
    return cluster_slots(base_home, max(1, min(n, MAX_CLUSTERS)))


def _register(base_home, n):
    os.makedirs(base_home, mode=0o700, exist_ok=True)
    path = os.path.join(os.path.abspath(base_home), CLUSTERS_FILE)
    tmp = path + '.tmp-%d' % os.getpid()
    with open(tmp, 'w') as f:
        json.dump({'schema': SCHEMA + '.clusters', 'clusters': n}, f)
    os.replace(tmp, path)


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
            raise LocalRefused('another `odys` command is changing this environment (%s is held): wait for it' % self.path)
        return self

    def __exit__(self, *exc):
        if self.fd is not None:
            fcntl.flock(self.fd, fcntl.LOCK_UN)
            os.close(self.fd)
        return False


WRITER_FD_ENV = 'ODYS_LOCAL_WRITER_FD'   # execute -> the Factory child: the fd of the writer lock execute holds for it


class _InheritedWriter:
    """The local writer lock a parent `odys` command holds and handed to this process (inherited_writer). Entering it
    re-verifies that the lock is still this one and held; leaving it never unlocks or closes (the lock is the parent's)."""

    def __init__(self, home, fd):
        self.home, self.fd = home, fd
        self.check()

    def check(self):
        path = home_paths(self.home)['lock']
        try:
            st, fst = os.lstat(path), os.fstat(self.fd)
        except (OSError, TypeError, ValueError, OverflowError) as e:
            raise LocalRefused('the inherited writer lock (fd %r) is not %s: %s' % (self.fd, path, e))
        if not stat.S_ISREG(st.st_mode) or (st.st_dev, st.st_ino) != (fst.st_dev, fst.st_ino):
            raise LocalRefused('the inherited writer lock (fd %r) is not %s' % (self.fd, path))
        try:   # the same open file description as the holder's: re-locking it succeeds; any other is refused
            fcntl.flock(self.fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            raise LocalRefused('the inherited writer lock (fd %r) is not the held lock of %s' % (self.fd, path))

    def __enter__(self):
        self.check()
        return self

    def __exit__(self, *exc):
        return False


def inherited_writer(home, fd):
    """The writer lock of `home` that the parent `odys run` (execute) holds and passed to this process as fd: verified to be
    <home>/LOCAL.lock (same device and inode, a regular file, no link) and held through that very open file description.
    LocalRefused otherwise. world_rbac / world_rbac_cleanup take it as `writer=` instead of taking the lock again."""
    if not isinstance(fd, int) or isinstance(fd, bool):
        raise LocalRefused('the inherited writer lock fd %r is not a file descriptor number' % (fd,))
    return _InheritedWriter(home, fd)


def writer_from_env(home, env=None):
    """inherited_writer for the fd named in $ODYS_LOCAL_WRITER_FD, or None when it is unset (then a command takes the lock
    itself). A set but unusable value is refused, never ignored."""
    v = (os.environ if env is None else env).get(WRITER_FD_ENV)
    if not v:
        return None
    if not v.isdigit():
        raise LocalRefused('%s=%r is not a file descriptor number' % (WRITER_FD_ENV, v))
    return inherited_writer(home, int(v))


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


def factory_kind_config(name, limits, repo=lab_env.REPO):
    """The Factory's pinned three-node kind configuration (lab_env.kind_config: the same nodes on the same pinned node image,
    only the name changed), with the bounds of the local profile added: the API server on loopback, the pod cap in every
    kubelet. The node count the Factory verifies is unchanged."""
    cfg, head = lab_env.kind_config(name, repo), 'name: %s\n' % name
    if cfg.count(head) != 1 or 'networking:' in cfg or 'kubeadmConfigPatches:' in cfg:
        raise LocalRefused('%s is not the configuration this profile extends' % lab_env.KIND_CONFIG_SRC)
    return cfg.replace(head, head + 'networking:\n  apiServerAddress: "127.0.0.1"\nkubeadmConfigPatches:\n  - |\n'
                       '    kind: KubeletConfiguration\n    maxPods: %d\n' % limits['max_pods'], 1)


def session_kind_config(rec, repo=lab_env.REPO):
    """The kind configuration a session was issued for (a session without a topology is a LOCAL one)."""
    name, limits = rec['cluster']['name'], rec['limits']
    return factory_kind_config(name, limits, repo) if rec.get('topology') == TOPOLOGY_FACTORY else local_kind_config(name, limits, repo)


def node_caps(name, limits, topology=TOPOLOGY_LOCAL):
    """[(node container, CPUs, memory MiB)]: the caps Docker enforces on each node container. One node holds the whole limit.
    In the Factory topology the control-plane (tainted by kind: no world pod runs there) gets the measured cluster overhead
    and the two workers share the rest, so that the caps together never exceed the session's limits."""
    mib = limits['memory_gib'] * 1024
    if topology != TOPOLOGY_FACTORY:
        return [('%s-control-plane' % name, limits['cpus'], mib)]
    cp_cpu, cp_mib = CLUSTER_OVERHEAD['cpus'], int(CLUSTER_OVERHEAD['memory_gib'] * 1024)
    w_cpu, w_mib = int((limits['cpus'] - cp_cpu) / 2 * 100) / 100.0, (mib - cp_mib) // 2
    if w_cpu <= 0 or w_mib <= 0:
        raise LocalRefused('the limits %s leave nothing for the workers of the Factory topology' % limits)
    return [('%s-control-plane' % name, cp_cpu, cp_mib), ('%s-worker' % name, w_cpu, w_mib), ('%s-worker2' % name, w_cpu, w_mib)]


def _local_name(name):
    if not isinstance(name, str) or not NAME_RE.match(name):
        raise LocalRefused('the local cluster is named odys-local or odys-local-<suffix> (lower-case letters and digits, at most 12): '
                           'got %r. No other cluster can be addressed here' % (name,), 64)
    return name


def new_session(name, limits, now, ttl_h=SESSION_TTL_H, user=None, repo=lab_env.REPO, topology=TOPOLOGY_LOCAL, runtime_image_digest=None,
                mode=REMEDIATION_MODE_AUTO):
    """The session record of `odys up`. mode (INTERFACES §2): auto (the default) or observe, the remediation mode the session
    allows (`odys up --mode`); automatic_remediation is true exactly for auto, and only an observe session is not valid for
    application remediation. `odys run` follows it and may only lower it (session_run_mode)."""
    _local_name(name)
    if mode not in REMEDIATION_MODES:
        raise LocalRefused('the session mode is auto or observe (got %r)' % (mode,), 64)
    if not isinstance(ttl_h, int) or isinstance(ttl_h, bool) or not 1 <= ttl_h <= SESSION_TTL_MAX_H:
        raise LocalRefused('the session lifetime is 1 to %d hours (got %r)' % (SESSION_TTL_MAX_H, ttl_h), 64)
    if topology not in TOPOLOGIES:
        raise LocalRefused('the topology is one of %s (got %r)' % (', '.join(TOPOLOGIES), topology), 64)
    if topology == TOPOLOGY_FACTORY and not DIGEST_RE.match(str(runtime_image_digest or '')):
        raise LocalRefused('the Factory topology needs the runtime image it will run, --runtime-image sha256:<64 hex> (the image ID '
                           'of %s that `cli.py setup image-build` reports); got %r' % (lab_env.RUNTIME_REPOSITORY, runtime_image_digest), 64)
    if topology == TOPOLOGY_LOCAL and runtime_image_digest is not None:
        raise LocalRefused('a runtime image goes with --topology factory: the one-node profile runs no episode', 64)
    cfg = factory_kind_config(name, limits, repo) if topology == TOPOLOGY_FACTORY else local_kind_config(name, limits, repo)
    rec = {'schema': SESSION_SCHEMA, 'decision': SESSION_DECISION,
           'issued_by': {'kind': 'COMMAND_INVOCATION', 'command': 'odys up', 'os_user': user or _user()},
           # stated in the record itself, so that nothing downstream can take it for an approval
           'operator_is_human': False, 'separate_human_review': False,
           'not_valid_for': ['a Factory lab', 'an external cluster', 'a production cluster', 'QUALIFY'] +
                            ([] if mode == REMEDIATION_MODE_AUTO else ['application remediation']),
           'issued_at': _iso(now), 'expires_at': _iso(now + ttl_h * 3600),
           'cluster': {'name': name, 'context': 'kind-%s' % name, 'node_image': local_node_image(repo),
                       'kind_config_sha256': hashlib.sha256(cfg.encode()).hexdigest()},
           'limits': dict(limits), 'mode': mode, 'automatic_remediation': mode == REMEDIATION_MODE_AUTO,
           'allowed_actions': list(ACTIONS), 'topology': topology}
    if topology == TOPOLOGY_FACTORY:
        rec['runtime_image'] = {'repository': lab_env.RUNTIME_REPOSITORY, 'digest': runtime_image_digest}
        rec['allowed_actions'] = list(ACTIONS) + ['load_image']
        # still no approval: what it is valid for is a Factory episode admitted by factory_cli.local_lab_context, which
        # re-verifies this cluster, the build of this checkout and the safety policy before every episode
        rec['not_valid_for'] = ['a Factory lab other than this cluster' if x == 'a Factory lab' else x for x in rec['not_valid_for']]
        rec['valid_for'] = ['FACTORY-route episodes on this owned local cluster, admitted by factory_cli.local_lab_context']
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
    m, auto = rec.get('mode', MODE), rec.get('automatic_remediation')
    if not ((m == REMEDIATION_MODE_AUTO and auto is True) or (m in (REMEDIATION_MODE_OBSERVE, MODE) and auto is False)):
        why.append('the mode must be auto with automatic remediation on, or observe with it off (got %r, %r)' % (m, auto))
    try:
        if not lab_env._epoch(rec['issued_at']) <= now < lab_env._epoch(rec['expires_at']):
            why.append('expired at %s (`odys up` issues a new one)' % rec['expires_at'])
    except (KeyError, ValueError, TypeError):
        why.append('issued_at / expires_at must be YYYY-MM-DDTHH:MM:SSZ')
    return why


def session_mode(rec):
    """The remediation mode a session allows: auto only for a record that says auto with automatic remediation on; every
    other record (observe, or one issued before the mode existed: OBSERVE or none) reads as observe."""
    if isinstance(rec, dict) and rec.get('mode') == REMEDIATION_MODE_AUTO and rec.get('automatic_remediation') is True:
        return REMEDIATION_MODE_AUTO
    return REMEDIATION_MODE_OBSERVE


def session_run_mode(slots, requested=None):
    """(mode, '') of `odys run` on these cluster slots [{'home', 'name'}], or (None, why) when refused (INTERFACES §2). The
    session mode is the ceiling: without --mode the run takes it (observe when any slot's session is observe); --mode observe
    is always allowed (lowering); --mode auto on an observe session is refused, naming the session. A slot without a session
    sets no ceiling: the run refuses it on its own (_launch_problem)."""
    observe = []
    for sl in slots:
        rec, path = latest_session(sl['home'], sl['name'])
        if rec is not None and session_mode(rec) != REMEDIATION_MODE_AUTO:
            observe.append(path)
    ceiling = REMEDIATION_MODE_OBSERVE if observe else REMEDIATION_MODE_AUTO
    if requested is None:
        return ceiling, ''
    if requested not in REMEDIATION_MODES:
        return None, '--mode is auto or observe (got %r)' % (requested,)
    if requested == REMEDIATION_MODE_AUTO and observe:
        return None, ('--mode auto is refused: the cluster session %s was issued in mode observe (`odys up --mode auto` issues '
                      'an auto session; `odys run --mode observe` runs on this one)' % ', '.join(observe))
    return requested, ''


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


def issue_session(home, name, limits, now, ttl_h=SESSION_TTL_H, topology=TOPOLOGY_LOCAL, runtime_image_digest=None,
                  mode=REMEDIATION_MODE_AUTO):
    rec = new_session(name, limits, now, ttl_h, topology=topology, runtime_image_digest=runtime_image_digest, mode=mode)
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
            print('odys: stopping once %s has ended; press Ctrl-C again to stop at once' % self.what, file=sys.stderr, flush=True)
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
        self.topology = session.get('topology') or TOPOLOGY_LOCAL
        self.node = '%s-control-plane' % self.name
        self.caps = node_caps(self.name, self.limits, self.topology)
        self.delete_argv = ['kind', 'delete', 'cluster', '--name', self.name, '--kubeconfig', self.paths['kubeconfig']]

    def _create(self, state):
        if state == 'STALE_LEDGER':
            self.ledger.event('STALE_LEDGER_RETIRED', previous=self.ledger.state())
        cfg = session_kind_config(self.scope, self.repo)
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
                         node_image=self.scope['cluster']['node_image'], kind_config=cfg_path, profile='LOCAL', topology=self.topology)
        self.ledger.event('CLUSTER_RECORDED', uid=out.strip())

    def _node_id(self):
        """The ID of the node container now named for this cluster, or None."""
        rc, out, _ = self.sh(['docker', 'inspect', '-f', '{{.Id}}', self.node], timeout_s=30)
        return out.strip() if rc == 0 and out.strip() else None

    def _still_created(self):
        """Whether the node container of this name is still the one that this start's `kind create` made."""
        return bool(self.created_node) and self._node_id() == self.created_node

    def applied_limits(self, node=None):
        """(cpus, memory_bytes) that Docker enforces on a node container (the control-plane by default) now, or (None, None)."""
        rc, out, _ = self.sh(['docker', 'inspect', '-f', '{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}}', node or self.node], timeout_s=30)
        parts = out.split()
        if rc != 0 or len(parts) != 2 or not all(p.isdigit() for p in parts):
            return None, None
        return int(parts[0]) / 1e9, int(parts[1])

    def _node_ok(self, node, cpus_cap, mib_cap):
        cpus, mem = self.applied_limits(node)
        return cpus is not None and 0 < cpus <= cpus_cap + 1e-9 and 0 < mem <= mib_cap * 2 ** 20

    def limits_ok(self):
        return all(self._node_ok(*c) for c in self.caps)

    def _apply_limits(self):
        if self.limits_ok():
            return
        for node, cpus, mib in self.caps:
            if self._node_ok(node, cpus, mib):
                continue
            mem = '%dg' % (mib // 1024) if mib % 1024 == 0 else '%dm' % mib
            extra = {'node': node, 'node_caps': {'cpus': cpus, 'memory_mib': mib}} if self.topology == TOPOLOGY_FACTORY else {}
            self._run_checked('LIMITS_APPLY', ['docker', 'update', '--cpus', str(cpus), '--memory', mem, '--memory-swap', mem, node], 60,
                              limits=self.limits, **extra)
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
                if self.topology == TOPOLOGY_FACTORY:
                    self._load_runtime_image()
                    done.append('load_image')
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
            if self.topology == TOPOLOGY_FACTORY:
                self._load_runtime_image()                 # lab_env.Lab._load_image: loads only onto nodes that lack it
        if (self.ledger.state() or {}).get('creating_since'):                  # recorded and bounded: the start has finished
            self.ledger.save(creating_since=None, creating_ended=None)
        if observability:
            self._observability()
            done.append('observability')
        v = self.verify(observability=observability)
        self.ledger.event('APPLY_DONE', steps=done, verify=v['status'])
        self.ledger.save(last_verify=v['status'])
        return {'schema': SCHEMA + '.up', 'cluster': self.name, 'steps_done': done, 'verify': v}

    def _load_runtime_image(self):
        """The Factory's own image load (lab_env.Lab._load_image: `kind load docker-image`, tag on every node, read back)."""
        try:
            self._load_image()
        except lab_env.LabRefused as e:
            raise LocalRefused(str(e)) from e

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
                    return 'It is left alone: %s. `odys status` says what is known' % why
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
                    'with resource caps that are not verified. `odys down` removes it if `odys status` says MANAGED; '
                    'otherwise `%s` does' % (rc, state, shlex.join(self.delete_argv)))
        if self.created_here is False and isinstance(e, Exception):
            state = self.classify(self.observe())[0]
            if state in ('ABSENT', 'STALE_LEDGER'):
                self.ledger.save(creating_since=None, creating_ended=None)
            else:
                self.ledger.save(creating_ended=str(e))
                if state == 'UNKNOWN_CLUSTER':
                    return ('A cluster named %s exists now. Nothing shows that this start made it, so it is left alone: '
                            '`odys status` says what is known' % self.name)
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
                           'it; then `odys up`' % (self.name, led['creating_since'], led['creating_ended'],
                                                         shlex.join(self.delete_argv)))
            else:
                reason += ('. But a start of this tool began creating %s at %s and has not been seen to finish: it was cut short, '
                           'or it is still running. Whether this cluster is what that start left, without resource caps, or '
                           'somebody else\'s is not shown here, so it is left alone. If no `odys` command is running and '
                           'nobody else created it, `%s` removes it; then `odys up`' % (
                               self.name, led['creating_since'], shlex.join(self.delete_argv)))
        return state, reason

    def _caps_check(self):
        got = {n: self.applied_limits(n) for n, _, _ in self.caps}
        return {'id': 'resource_caps', 'status': 'PASS' if self.limits_ok() else 'FAIL',
                'detail': 'node containers capped at %s (caps %s; limits %d CPUs, %d GiB)' % (
                    {n: (c, None if m is None else round(m / GIB, 2)) for n, (c, m) in got.items()},
                    {n: (c, round(mib / 1024, 2)) for n, c, mib in self.caps}, self.limits['cpus'], self.limits['memory_gib'])}

    def _factory_verify(self, o):
        """The Factory's own verifier, unchanged (lab_env.Lab.verify: the pinned node count, capacity, the runtime image on
        every node, observability, the ledger chain), with the bounds of the local profile added before the ledger check."""
        v = lab_env.Lab.verify(self, o)
        if v['state'] == 'MANAGED':
            pods = [lab_env._int((n['allocatable'] or {}).get('pods')) for n in o['nodes']]
            v['checks'][-1:-1] = [self._caps_check(), {
                'id': 'pod_cap', 'status': 'PASS' if pods and all(p is not None and p <= self.limits['max_pods'] for p in pods) else 'FAIL',
                'detail': 'allocatable pods per node %s, limit %d' % (pods, self.limits['max_pods'])}]
            v['status'] = 'VERIFIED' if all(c['status'] == 'PASS' for c in v['checks']) else 'NOT_VERIFIED'
        return v

    def verify(self, o=None, observability=True):
        o = o or self.observe()
        if self.topology == TOPOLOGY_FACTORY:
            return self._factory_verify(o)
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


def _write_private(path, raw):
    """Write `raw` to `path` 0600 through a fresh temporary file (never through a symlink); unchanged bytes are not rewritten."""
    if _sha256_of(path) == hashlib.sha256(raw).hexdigest():
        return
    tmp = path + '.tmp'
    if os.path.lexists(tmp):
        os.unlink(tmp)
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, 'wb') as f:
        f.write(raw)
    os.replace(tmp, path)


# The executor's own identity on the local cluster: the ServiceAccount below, through a dedicated kubeconfig in the connector
# home that holds only a bounded-lifetime token of it (`kubectl create token --duration`), the API server and its CA; never
# the admin kubeconfig of the cluster (a client certificate, cluster-admin). What it may do is the per-world RBAC (world_rbac).
RBAC_SA_NAMESPACE, RBAC_SA = 'odys-connector', 'odys-remediation-connector'
EXECUTOR_SUBJECT = 'system:serviceaccount:%s:%s' % (RBAC_SA_NAMESPACE, RBAC_SA)
EXECUTOR_CONTEXT = 'odys-executor'
EXECUTOR_KUBECONFIG = 'executor-kubeconfig.json'
EXECUTOR_TOKEN_TTL_S = 8 * 3600      # at most; never beyond the session (connector_init's not_after)
EXECUTOR_TOKEN_MIN_S = 600           # the API server's minimum token lifetime
EXECUTOR_TOKEN_RENEW_S = 3600        # a token with less left than this is replaced by `odys local up` / `odys local rbac`
# Before `odys run` starts an episode's live loop (execute -> executor_credentials_for_episode) a token with less than this
# left is replaced, so the loop binds the connector config of a token that outlives the whole Factory child: planning and
# preflight, the episode (wall clock at most 3599 s), its cleanup, with margin. Inside an episode the token is never renewed
# (the run path's world_rbac: renew=False): a renewal rewrites connector/config.json (its executor kubeconfig sha256), and
# governance then refuses every decision of the loop that bound the earlier config (F06 ep-82baef0951ddfa52c1b3: the loop
# bound at 18:05:49, the episode's RBAC step re-minted at 18:08:40, LIVE_AUTHORITY refused every decision).
EXECUTOR_TOKEN_EPISODE_HORIZON_S = 3 * 3600


def executor_kubeconfig_path(home):
    return os.path.join(home_paths(home)['connector'], EXECUTOR_KUBECONFIG)


def executor_kubectl(lab, kubeconfig, *args, timeout_s=60):
    """kubectl AS the executor: its own kubeconfig and context only (an explicit --kubeconfig: the admin file is not read)."""
    return lab.sh([lab.kubectl, '--kubeconfig', kubeconfig, '--context', EXECUTOR_CONTEXT] + list(args), timeout_s=timeout_s)


def executor_whoami(lab, kubeconfig):
    """The user name the API server authenticates the executor kubeconfig as (`kubectl auth whoami`), None when it does not."""
    return (_json_or_none(*executor_kubectl(lab, kubeconfig, 'auth', 'whoami', '-o', 'json')[:2], key='status') or {}) \
        .get('userInfo', {}).get('username')


def _ensure_sa_namespace(lab):
    rc, out, _ = lab._k('get', 'namespaces', '-o', 'jsonpath={.items[*].metadata.name}', timeout_s=60)
    if rc != 0:
        raise LocalRefused('the namespaces of the local cluster could not be listed')
    if RBAC_SA_NAMESPACE not in out.split():
        lab._run_checked('RBAC_NAMESPACE', [lab.kubectl, '--context', lab.context, 'create', 'namespace', RBAC_SA_NAMESPACE], 60)


def ensure_executor_credentials(home, lab, now, not_after=None, renew_within_s=EXECUTOR_TOKEN_RENEW_S, renew=True):
    """The executor kubeconfig of the verified local cluster (the caller holds the writer lock and has classified it MANAGED):
    {kubeconfig, identity, expires_at, issued_now}. Kept while it names this cluster's API server and CA, its token has more than
    `renew_within_s` (default EXECUTOR_TOKEN_RENEW_S) left and the API server authenticates it as the executor ServiceAccount;
    else the namespace and the ServiceAccount are created when absent and a new token is minted for EXECUTOR_TOKEN_TTL_S, never
    past `not_after` (the session's expiry). Written 0600 as JSON: one cluster (server, CA data), one user (the token only), one
    context. The token never reaches the ledger or an argv. LocalRefused when the cluster's server or CA cannot be read, or the
    minted token is not a bounded token of the ServiceAccount.
    renew=False (inside an episode, whose live loop has bound the connector config): nothing is minted or rewritten. A token
    that still authenticates as the ServiceAccount is kept however little time it has left; one that does not (absent, another
    cluster, expired, another subject) is LocalRefused: fail closed, the loop's binding is never silently invalidated."""
    from .connector import executor as ex, schemas
    path = executor_kubeconfig_path(home)
    rc, out, _ = lab._k('config', 'view', '--raw', '--minify', '--flatten', '-o', 'json', timeout_s=30)
    clusters = _json_or_none(rc, out, 'clusters')
    cl = (clusters[0].get('cluster') or {}) if isinstance(clusters, list) and len(clusters) == 1 and isinstance(clusters[0], dict) else {}
    server, ca = cl.get('server'), cl.get('certificate-authority-data')
    if not (lab._loopback(server) and isinstance(ca, str) and ca):
        raise LocalRefused('the API server and CA of the local cluster could not be read from its kubeconfig')
    raw = None
    if os.path.isfile(path) and not os.path.islink(path):
        with open(path, 'rb') as f:
            raw = f.read(ex.KUBECONFIG_MAX_BYTES + 1)
    cur = _json_or_none(0, raw.decode('utf-8', 'replace'), 'clusters') if raw else None
    token = None
    if raw and not ex.kubeconfig_identity_problems(raw, now) and not ex.kubeconfig_external_refs(raw) \
            and cur == [{'name': 'odys-local', 'cluster': {'server': server, 'certificate-authority-data': ca}}]:
        token = json.loads(raw)['users'][0]['user']['token']
        left = ex.token_claims(token)['exp'] - now
        if left <= 0 or (renew and left <= renew_within_s) or executor_whoami(lab, path) != EXECUTOR_SUBJECT:
            token = None
    if token is None and not renew:
        raise LocalRefused('the executor kubeconfig %s does not authenticate as %s on this cluster, and it is never renewed inside '
                           'an episode (a renewal would invalidate the live loop\'s connector binding): renew it outside an '
                           'episode (`odys up`)' % (path, EXECUTOR_SUBJECT))
    issued = token is None
    if issued:
        _ensure_sa_namespace(lab)
        if lab._k('get', 'serviceaccount', RBAC_SA, '-n', RBAC_SA_NAMESPACE, '-o', 'name', timeout_s=60)[0] != 0:
            lab._run_checked('EXECUTOR_SERVICE_ACCOUNT', [lab.kubectl, '--context', lab.context, 'create', 'serviceaccount',
                                                          RBAC_SA, '-n', RBAC_SA_NAMESPACE], 60)
        ttl = EXECUTOR_TOKEN_TTL_S if not_after is None else min(EXECUTOR_TOKEN_TTL_S, int(not_after - now))
        ttl = max(ttl, EXECUTOR_TOKEN_MIN_S)
        token = lab._run_checked('EXECUTOR_TOKEN', [lab.kubectl, '--context', lab.context, 'create', 'token', RBAC_SA, '-n',
                                                    RBAC_SA_NAMESPACE, '--duration', '%ds' % ttl], 60,
                                 service_account=EXECUTOR_SUBJECT, duration_s=ttl).strip()
        doc = {'apiVersion': 'v1', 'kind': 'Config', 'current-context': EXECUTOR_CONTEXT,
               'clusters': [{'name': 'odys-local', 'cluster': {'server': server, 'certificate-authority-data': ca}}],
               'users': [{'name': RBAC_SA, 'user': {'token': token}}],
               'contexts': [{'name': EXECUTOR_CONTEXT, 'context': {'cluster': 'odys-local', 'user': RBAC_SA}}]}
        raw = (json.dumps(doc, indent=1, sort_keys=True) + '\n').encode()
        why = ex.kubeconfig_identity_problems(raw, now) + ex.kubeconfig_external_refs(raw)
        if why or ex.token_claims(token).get('sub') not in (None, EXECUTOR_SUBJECT):
            raise LocalRefused('the minted executor token is not a bounded token of %s (%s)' % (EXECUTOR_SUBJECT, '; '.join(why)))
        _write_private(path, raw)
        who = executor_whoami(lab, path)
        lab.ledger.event('EXECUTOR_TOKEN_ISSUED', service_account=EXECUTOR_SUBJECT, authenticated_as=who,
                         expires_at=schemas.iso(ex.token_claims(token)['exp']), kubeconfig_sha256=hashlib.sha256(raw).hexdigest())
        if who != EXECUTOR_SUBJECT:
            raise LocalRefused('the API server authenticates the executor kubeconfig as %r, not %s' % (who, EXECUTOR_SUBJECT))
    return {'kubeconfig': path, 'identity': EXECUTOR_SUBJECT, 'expires_at': schemas.iso(ex.token_claims(token)['exp']),
            'issued_now': issued}


STORE_ENV = 'ODYS_FACTORY_STORE'


def factory_store_base(env=None):
    """The base Factory store in use: $ODYS_FACTORY_STORE, else $HOME/factory-store; an empty value is unset. The same
    resolution as the odys entry point's STORE (which passes it to `odys run --store`), so the connector config of every
    cluster names the store that `odys run` and its Factory children use (cluster_store of it)."""
    env = os.environ if env is None else env
    base = env.get(STORE_ENV) or os.path.join(env.get('HOME') or os.path.expanduser('~'), 'factory-store')
    return os.path.abspath(os.path.expanduser(base))


def intervention_audit_dir(home):
    """<cluster home>/connector/interventions: the executor's intervention audit (connector/executor.py InterventionAudit),
    named by the connector config (intervention_audit_dir) and sealed into each episode's experiment env (live_lane_inputs)."""
    return os.path.join(home_paths(home)['connector'], 'interventions')


def live_lane_root(home):
    """<cluster home>/live-lane: the lane root of the live remediation loop (INTERFACES §5); `odys run` ensures it (0700)."""
    return os.path.join(home_paths(home)['home'], 'live-lane')


def live_lane_inputs(home):
    """The keyword arguments of factory_episode.prepare that seal the live lane and the intervention audit of this cluster home
    into an episode's experiment env (ARENA_BRAIN_LIVE_DIR, ARENA_BRAIN_LIVE_CADENCE_S, ODYS_INTERVENTION_AUDIT_DIR)."""
    return {'brain_live_dir': live_lane_root(home), 'intervention_audit_dir': intervention_audit_dir(home)}


def connector_init(home, lab=None, which=shutil.which, env=None, now=None, not_after=None, name=DEFAULT_NAME, store=None,
                   renew_within_s=EXECUTOR_TOKEN_RENEW_S, renew=True):
    """The connector configuration and state directory of the local cluster, for `odys doctor connector` and `odys govern`:
    the executor runs as its own ServiceAccount through the dedicated executor kubeconfig (ensure_executor_credentials, issued
    when `lab` is the verified local cluster; never the admin kubeconfig), with kubectl and that kubeconfig pinned by the sha256
    of their bytes, and the world records under <home>/connector. Written 0600 (the only configuration the connector Engine
    accepts); rewritten only when the binding changed (a new cluster, a renewed token, another store). The approvals are under
    the one approvals root (connector/approvals.py default_root). The mode is the remediation policy's (auto | observe, the one
    switch: connector/policy.py); what the executor may touch is the per-world RBAC (world_rbac).
    factory_store: cluster_store(store, name), store by default factory_store_base(env): the store whose STOP, WRITER.lock,
    WRITER-HOLDER.json and ACTION.lock the Engine reads. intervention_audit_dir: <home>/connector/interventions (0700). Both
    are derived on every call (up, world_rbac, a token renewal), never kept from an earlier one.
    renew_within_s, renew: ensure_executor_credentials's (renew=False inside an episode: the token is never re-minted)."""
    from .connector import engine, policy as pol
    now = time.time() if now is None else now
    p = home_paths(home)
    fstore = cluster_store(store if store is not None else factory_store_base(env), name)
    state = os.path.join(p['connector'], 'state')
    worlds = os.path.join(p['connector'], 'worlds')
    audit = intervention_audit_dir(home)
    for d in (state, worlds, audit):
        os.makedirs(d, mode=0o700, exist_ok=True)
    os.chmod(p['connector'], 0o700)
    os.chmod(audit, 0o700)
    cred, cred_problems = None, []
    if lab is None:
        cred_problems = ['the local cluster is not verified: the executor credentials were not issued']
    else:
        try:
            cred = ensure_executor_credentials(home, lab, now, not_after, renew_within_s=renew_within_s, renew=renew)
        except (LocalRefused, lab_env.LabRefused) as e:
            cred_problems = [str(e)]
    kubectl = which('kubectl')
    kubectl = os.path.realpath(kubectl) if kubectl else None
    kc = executor_kubeconfig_path(home)
    exe = {'kind': 'kubectl', 'context': EXECUTOR_CONTEXT, 'kubeconfig': kc, 'kubeconfig_sha256': _sha256_of(kc)}
    if kubectl:
        exe.update(kubectl=kubectl, kubectl_sha256=_sha256_of(kubectl))
    cfg = {'schema': engine.CONFIG_SCHEMA, 'principal': CONNECTOR_PRINCIPAL, 'executor': exe, 'worlds_dir': worlds,
           'factory_store': fstore, 'intervention_audit_dir': audit}
    path = os.path.join(p['connector'], 'config.json')
    _write_private(path, (json.dumps(cfg, indent=1, sort_keys=True) + '\n').encode())
    _, problems, sha = engine.load_config_bound(path)
    try:
        mode, policy_problems = pol.mode(pol.load(None, env), env), []
    except pol.PolicyRefused as e:
        mode, policy_problems = None, [str(e)]
    return {'config': path, 'state_dir': state, 'config_sha256': sha, 'config_problems': problems, 'worlds_dir': worlds,
            'factory_store': fstore, 'intervention_audit_dir': audit, 'mode': mode, 'policy_problems': policy_problems, 'executor_kubeconfig': kc,
            'executor_identity': cred and cred['identity'], 'executor_token_expires_at': cred and cred['expires_at'],
            'executor_credentials_problems': cred_problems, 'executor_binding_problems': engine.executor_binding_problems(exe)}


def _container_env(container):
    return {e.get('name'): e.get('value') for e in container.get('env') or [] if isinstance(e, dict) and 'value' in e}


def world_postgres(pods, dependency=None):
    """The world's PostgreSQL from `kubectl get pods -o json` items: {dependency, pod, container, user, database} of the one
    running, ODYS-owned pod with a container named postgres (named by its app.kubernetes.io/name label; `dependency` selects
    one), None when the world has none. LocalRefused when several match or the database identity cannot be read."""
    from .connector import policy as pol, schemas
    found = _postgres_pods(pods, dependency)
    if len(found) > 1:
        raise LocalRefused('the world runs several PostgreSQL pods (%s): name one with --postgres'
                           % ', '.join(sorted('%s/%s' % (f['dependency'], f['pod']) for f in found)))
    if not found:
        return None
    pg = found[0]
    if not (pg['dependency'] and schemas.DNS_RE.fullmatch(str(pg['pod'])) and pol.PG_IDENT_RE.fullmatch(str(pg['user']))
            and pol.PG_IDENT_RE.fullmatch(str(pg['database']))):
        raise LocalRefused('the world PostgreSQL %r has no usable name, user or database' % (pg,))
    return pg


def _postgres_pods(pods, dependency=None):
    """Every running, ODYS-owned pod with a container named postgres in `kubectl get pods -o json` items (world_postgres)."""
    from .connector import policy as pol
    found = []
    for item in pods:
        meta, spec = item.get('metadata') or {}, item.get('spec') or {}
        labels = meta.get('labels') or {}
        if any(labels.get(k) != v for k, v in pol.OWNER_LABELS.items()) or (item.get('status') or {}).get('phase') != 'Running' \
                or meta.get('deletionTimestamp'):
            continue
        c = next((c for c in spec.get('containers') or [] if c.get('name') == 'postgres'), None)
        dep = labels.get('app.kubernetes.io/name')
        if c is None or (dependency and dep != dependency):
            continue
        e = _container_env(c)
        user = e.get('POSTGRES_USER') or 'postgres'
        found.append({'dependency': dep, 'pod': meta.get('name'), 'container': 'postgres', 'user': user,
                      'database': e.get('POSTGRES_DB') or user})
    return found


def _json_or_none(rc, out, key):
    if rc != 0:
        return None
    try:
        return json.loads(out).get(key)
    except (ValueError, AttributeError):
        return None


def world_rbac(home, namespace, name=DEFAULT_NAME, postgres=None, policy_path=None, sh=None, now=None, lab_cls=LocalLab,
               env=None, which=shutil.which, several_postgres='refuse', writer=None, renew=True):
    """Give the connector executor the least-privilege RBAC of ONE world on the ODYS-owned local cluster, from the remediation
    policy (connector/policy.py world_permissions: the actions the policy allows, and for terminate_db_connections `pods/exec`
    `create` on exactly the world's PostgreSQL pod). Only the ledger-verified local cluster (MANAGED: ledger UID = live
    kube-system UID, loopback API server, exact kind-odys-local context through the local kubeconfig) under a valid session,
    only an arena-* namespace that exists and carries both ownership labels; refused under STOP. The manifest is written once
    (0444) and applied idempotently; every generated permission is checked present and a fixed set of others absent
    (policy.must_deny: cluster-admin, secrets, exec into other pods, ...), AS the executor: through its own kubeconfig
    (connector_init, which issues or renews it), authenticated as its ServiceAccount (`auth whoami`). When verified, the world record <home>/connector/worlds/<namespace>.json names the PostgreSQL the
    Engine may terminate connections on. A PostgreSQL pod that is replaced gets a new name: run this again for the world
    (the run path does, WorldRbac). Several running PostgreSQL pods and no `postgres`: refused, or with several_postgres=
    'no_exec' (the run path) the world gets the policy's other actions and no pods/exec at all. `writer`: the local writer
    lock a parent `odys run` holds for this process (inherited_writer); without it the lock is taken here. renew=False (the run
    path, inside an episode: rbac_after_world_created): the executor token is never renewed here (ensure_executor_credentials);
    `odys run` renewed it before the episode's live loop bound the connector config (executor_credentials_for_episode)."""
    from .connector import engine, policy as pol
    now = time.time() if now is None else now
    _local_name(name)
    p = home_paths(home)
    if _stopped(home):
        raise LocalRefused('the STOP latch %s exists: nothing is changed' % p['stop'])
    if not pol.WORLD_NS_RE.fullmatch(str(namespace)):
        raise LocalRefused('RBAC is generated for ODYS world namespaces (arena-*) only, not %r' % (namespace,))
    try:
        doc = pol.load(policy_path, env)
    except pol.PolicyRefused as e:
        raise LocalRefused(str(e))
    if not latest_session(home, name)[0]:
        raise LocalRefused('no local cluster was created from %s (`odys up` first)' % p['home'])
    with writer or Writer(home):
        srec, _ = latest_session(home, name)
        if not srec:
            raise LocalRefused('no local cluster was created from %s (`odys up` first)' % p['home'])
        why = session_problems(srec, name, now)
        if why:
            raise LocalRefused('the local session is not valid: %s' % '; '.join(why))
        lab = lab_cls(home, srec, sh=sh or LocalSh(p['kubeconfig']))
        state, reason = lab.classify(lab.observe())
        if state != 'MANAGED':
            raise LocalRefused('RBAC refused (%s): %s' % (state, reason))
        meta = _json_or_none(*lab._k('get', 'namespace', namespace, '-o', 'json', timeout_s=60)[:2], key='metadata')
        view = {'exists': isinstance(meta, dict), 'labels': (meta or {}).get('labels') or {},
                'deleting': bool((meta or {}).get('deletionTimestamp'))}
        bad = pol.ownership_problems(namespace, view)
        if bad:
            raise LocalRefused('RBAC refused: %s' % '; '.join(bad))
        pg = None
        if 'terminate_db_connections' in doc['actions']:
            items = _json_or_none(*lab._k('get', 'pods', '-n', namespace, '-o', 'json', timeout_s=60)[:2], key='items')
            if not isinstance(items, list):
                raise LocalRefused('the pods of %s could not be listed' % namespace)
            several = not postgres and several_postgres == 'no_exec' and len(_postgres_pods(items)) > 1
            pg = None if several else world_postgres(items, postgres)
            if pg is None and postgres:
                raise LocalRefused('no running ODYS-owned PostgreSQL %r in %s' % (postgres, namespace))
        pod = pg and pg['pod']
        rdoc = pol.world_policy(doc, pod)
        manifest = pol.rbac_manifest(rdoc, namespace, pod, RBAC_SA_NAMESPACE, RBAC_SA)
        msha = hashlib.sha256(manifest.encode()).hexdigest()
        os.makedirs(p['connector'], mode=0o700, exist_ok=True)
        path = os.path.join(p['connector'], 'rbac-%s-%s.yaml' % (namespace, msha[:16]))
        if _sha256_of(path) != msha:
            if os.path.lexists(path):
                raise LocalRefused('%s exists with other content: not overwritten' % path)
            fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o444)
            with os.fdopen(fd, 'w') as f:
                f.write(manifest)
        con = connector_init(home, lab, which, env, now, lab_env._epoch(srec['expires_at']), name=name, renew=renew)
        if con['executor_credentials_problems']:
            raise LocalRefused('the executor credentials could not be issued: %s' % '; '.join(con['executor_credentials_problems']))
        psha = pol.sha256(doc)
        lab._run_checked('RBAC_APPLY', [lab.kubectl, '--context', lab.context, 'apply', '-f', path], 120,
                         namespace=namespace, policy_sha256=psha, manifest_sha256=msha)
        kc, who = con['executor_kubeconfig'], EXECUTOR_SUBJECT
        seen = executor_whoami(lab, kc)
        checks = [{'argv': ['auth', 'whoami'], 'expect': who, 'result': seen}]
        for expect, argvs in (('yes', pol.can_i(rdoc, namespace, pod)), ('no', pol.must_deny(namespace))):
            for argv in argvs:
                rc, out, _ = executor_kubectl(lab, kc, *argv)
                checks.append({'argv': list(argv), 'expect': expect,
                               'result': 'yes' if (rc, out.strip()) == (0, 'yes') else 'no' if (rc, out.strip()) == (1, 'no') else
                               'unanswered'})
        bad = [c for c in checks if c['result'] != c['expect']]
        record = None
        if not bad:
            record = os.path.join(p['connector'], 'worlds', '%s.json' % namespace)
            os.makedirs(os.path.dirname(record), mode=0o700, exist_ok=True)
            _write_private(record, (json.dumps({'schema': engine.WORLD_SCHEMA, 'namespace': namespace, 'postgres': pg,
                                                'manifest_sha256': msha}, indent=1, sort_keys=True) + '\n').encode())
        lab.ledger.event('RBAC_APPLIED' if not bad else 'RBAC_NOT_VERIFIED', namespace=namespace, policy_sha256=psha,
                         manifest_sha256=msha, checks=len(checks), failed=[' '.join(c['argv']) for c in bad])
        return {'schema': SCHEMA + '.rbac', 'cluster': name, 'status': 'NOT_VERIFIED' if bad else 'VERIFIED', 'namespace': namespace,
                'postgres': pg, 'policy_sha256': psha, 'manifest': path, 'manifest_sha256': msha, 'service_account': who,
                'executor_kubeconfig': kc, 'world_record': record, 'checks': checks, 'mode': pol.mode(doc, env),
                'connector': con}


def world_rbac_objects(namespace, sa_name=RBAC_SA):
    """The RBAC objects world_rbac creates for one world (connector/policy.py rbac_manifest), as kubectl (kind, name, namespace),
    in the order they are removed: the cluster-scoped binding and role first, then the namespaced ones."""
    cr = '%s-%s-ns-read' % (sa_name, namespace)
    return [('clusterrolebinding', cr, None), ('clusterrole', cr, None), ('rolebinding', sa_name, namespace), ('role', sa_name, namespace)]


def world_rbac_cleanup(home, namespace, name=DEFAULT_NAME, sh=None, lab_cls=LocalLab, writer=None):
    """Remove the RBAC world_rbac granted the executor for ONE world when that world is torn down, and verify it gone. The
    world record <home>/connector/worlds/<namespace>.json goes first (the Engine then acts on that world no more); then the
    ClusterRoleBinding and ClusterRole <sa>-<namespace>-ns-read (cluster-scoped: they outlive the namespace) and the Role and
    RoleBinding in the namespace are deleted by exact name (--ignore-not-found) on the ledger-verified local cluster only
    (MANAGED), and each is read back NotFound. Like `odys local down` it runs under STOP and after the session expired: it only
    removes what this tool granted. A cluster that is gone (ABSENT, STALE_LEDGER) took the objects with it: VERIFIED with no
    command. Any other cluster state is refused and nothing is changed. VERIFIED when every object is gone, else NOT_VERIFIED
    (run it again). `writer` as for world_rbac."""
    from .connector import policy as pol
    _local_name(name)
    if not pol.WORLD_NS_RE.fullmatch(str(namespace)):
        raise LocalRefused('RBAC is removed for ODYS world namespaces (arena-*) only, not %r' % (namespace,))
    p = home_paths(home)
    record = os.path.join(p['connector'], 'worlds', '%s.json' % namespace)
    out = {'schema': SCHEMA + '.rbac-cleanup', 'cluster': name, 'namespace': namespace, 'world_record_removed': False,
           'verified_gone': [], 'remaining': []}

    def drop_record():
        if os.path.lexists(record):
            os.unlink(record)
            out['world_record_removed'] = True

    srec, _ = latest_session(home, name)
    if not srec:
        drop_record()
        return dict(out, status='VERIFIED', reason='no local cluster was created from %s' % p['home'])
    with writer or Writer(home):
        lab = lab_cls(home, srec, sh=sh or LocalSh(p['kubeconfig']))
        state, reason = lab.classify(lab.observe())
        if state in ('ABSENT', 'STALE_LEDGER'):
            drop_record()
            return dict(out, status='VERIFIED', reason='the local cluster is gone and its RBAC with it (%s)' % state)
        if state != 'MANAGED':
            raise LocalRefused('RBAC cleanup refused (%s): %s' % (state, reason))
        drop_record()
        for kind, obj, ns in world_rbac_objects(namespace):
            where = ['-n', ns] if ns else []
            rc, _, err = lab._k('delete', kind, obj, *where, '--ignore-not-found', timeout_s=60)
            lab.ledger.event('RBAC_DELETE', object='%s/%s' % (kind, obj), namespace=ns, rc=rc, stderr=err.strip()[-300:])
            grc, _, gerr = lab._k('get', kind, obj, *where, '-o', 'name', timeout_s=60)
            gone = grc != 0 and 'notfound' in gerr.replace(' ', '').lower()
            if gone:
                out['verified_gone'].append({'object': '%s/%s' % (kind, obj), 'namespace': ns})
            else:
                out['remaining'].append('%s/%s' % (kind, obj))
        ok = not out['remaining']
        lab.ledger.event('RBAC_REMOVED' if ok else 'RBAC_REMOVAL_NOT_VERIFIED', namespace=namespace,
                         removed=[v['object'] for v in out['verified_gone']], remaining=out['remaining'],
                         world_record_removed=out['world_record_removed'])
        return dict(out, status='VERIFIED' if ok else 'NOT_VERIFIED',
                    reason='every RBAC object of the world is verified gone' if ok else
                    'still present or not verifiable: %s (run it again)' % ', '.join(out['remaining']))


def rbac_after_world_created(namespace, env=None, home=None, **kw):
    """The run path's call once a world namespace exists on the local cluster (WorldRbac.poll): world_rbac in `home`, by
    default the default local home (ODYS_LOCAL_HOME, else the per-user state directory). It runs inside the episode, after
    the episode's live loop bound the connector config: the executor token is never renewed here (renew=False)."""
    env = os.environ if env is None else env
    kw.setdefault('renew', False)
    return world_rbac(home or default_home(env), namespace, env=env, **kw)


def rbac_after_world_destroyed(namespace, env=None, home=None, **kw):
    """The run path's call when a world is torn down (WorldRbac.teardown): world_rbac_cleanup in `home` (default as above)."""
    env = os.environ if env is None else env
    return world_rbac_cleanup(home or default_home(env), namespace, **kw)


def executor_credentials_for_episode(home, name=DEFAULT_NAME, now=None, sh=None, lab_cls=LocalLab, env=None, which=shutil.which):
    """`odys run`'s step right before it starts an episode's live loop (execute; the caller holds this cluster's writer lock):
    the executor token is renewed when it has EXECUTOR_TOKEN_EPISODE_HORIZON_S or less left (never past the session), and the
    connector config is written for it (connector_init), BEFORE the loop binds that config. The episode itself never renews
    (rbac_after_world_created: renew=False), so the config the loop binds is the one in force for the whole episode. The
    connector_init result; LocalRefused when the cluster is not MANAGED under a valid session or the credentials cannot be
    issued (nothing of the wave is launched)."""
    now = time.time() if now is None else now
    p = home_paths(home)
    srec, _ = latest_session(home, name)
    if not srec:
        raise LocalRefused('no local cluster was created from %s (`odys up` first)' % p['home'])
    why = session_problems(srec, name, now)
    if why:
        raise LocalRefused('the local session is not valid: %s' % '; '.join(why))
    lab = lab_cls(home, srec, sh=sh or LocalSh(p['kubeconfig']))
    state, reason = lab.classify(lab.observe())
    if state != 'MANAGED':
        raise LocalRefused('the executor credentials are renewed only on the MANAGED cluster (%s): %s' % (state, reason))
    con = connector_init(home, lab, which, env, now, lab_env._epoch(srec['expires_at']), name=name,
                         renew_within_s=EXECUTOR_TOKEN_EPISODE_HORIZON_S)
    if con['executor_credentials_problems']:
        raise LocalRefused('the executor credentials could not be issued: %s' % '; '.join(con['executor_credentials_problems']))
    return con


class WorldRbac:
    """The executor RBAC of ONE episode's world on the local cluster, in the run path (factory_cli.run_family ->
    factory_episode.run -> arena_episode.GuardedArenaBackend). The executor creates the world namespace inside the episode,
    so the episode supervisor calls poll() on every turn of its supervision loop, before and while anything in the world
    can be remediated:

      - once the namespace exists, rbac_after_world_created grants the executor ServiceAccount exactly the policy's actions
        there, and `pods/exec` `create` on exactly the one running PostgreSQL pod (world_rbac; several PostgreSQL pods: no
        exec at all). Until then the executor has no Role in the world and the Engine no PostgreSQL binding for it;
      - PostgreSQL runs as a Deployment, so a restart gives its pod a new name. poll() reads the world's pods every
        interval_s and applies again whenever the running PostgreSQL pod is not the one last granted. In between, the Role
        names the old pod (gone) or none: the HIGH action terminate_db_connections is refused, never widened;
      - a grant that is refused or does not verify is an event, never an exception in the supervision loop, and is tried
        again at the next interval.

    teardown() removes the world's RBAC with rbac_after_world_destroyed and verifies every object gone; the episode's
    cleanup is CLEAN only when it is VERIFIED. Under `odys run` the local writer lock is already held by execute for the
    whole run: `writer` is that lock (inherited_writer, from $ODYS_LOCAL_WRITER_FD), so the single-writer rule holds without
    taking the lock a second time."""

    def __init__(self, home, name=DEFAULT_NAME, sh=None, kubectl='kubectl', env=None, interval_s=15.0, clock=time.monotonic,
                 sleep=time.sleep, apply_kw=None, writer=None):
        self.home, self.name, self.env, self.interval_s = home, _local_name(name), env, interval_s
        self.sh = sh or LocalSh(home_paths(home)['kubeconfig'])
        self.kubectl, self.clock, self.sleep, self.apply_kw = kubectl, clock, sleep, dict(apply_kw or {})
        self.writer = writer   # the writer lock `odys run` holds for this process (inherited_writer), else None: take it
        self.granted, self.last_poll = (), None   # granted: the PostgreSQL pod (or None) the last VERIFIED grant was for

    def _k(self, *args):
        return self.sh([self.kubectl, '--context', 'kind-%s' % self.name] + list(args), timeout_s=60)

    def _wanted(self, namespace):
        """(namespace exists, the one running PostgreSQL pod that should hold exec or None), from two read-only reads."""
        rc, _, _ = self._k('get', 'namespace', namespace, '-o', 'name')[:3]
        if rc != 0:
            return False, None
        items = _json_or_none(*self._k('get', 'pods', '-n', namespace, '-o', 'json')[:2], key='items')
        if not isinstance(items, list):
            raise LocalRefused('the pods of %s could not be listed' % namespace)
        found = _postgres_pods(items)
        return True, found[0]['pod'] if len(found) == 1 else None

    def poll(self, namespace):
        """Grant or re-grant the world's RBAC when needed; returns an event dict when it acted, else None. Never raises."""
        now = self.clock()
        if self.last_poll is not None and now - self.last_poll < self.interval_s:
            return None
        self.last_poll = now
        try:
            exists, pod = self._wanted(namespace)
            if not exists or self.granted == (namespace, pod):
                return None
            out = rbac_after_world_created(namespace, env=self.env, home=self.home, name=self.name, sh=self.sh,
                                           several_postgres='no_exec', writer=self.writer, **self.apply_kw)
        except (LocalRefused, lab_env.LabRefused, OSError, ValueError) as e:
            return {'event': 'WORLD_RBAC_NOT_APPLIED', 'namespace': namespace, 'reason': str(e)[:300]}
        if out['status'] != 'VERIFIED':
            return {'event': 'WORLD_RBAC_NOT_APPLIED', 'namespace': namespace, 'manifest_sha256': out['manifest_sha256'],
                    'reason': 'not verified: %s' % [' '.join(c['argv']) for c in out['checks'] if c['result'] != c['expect']][:5]}
        self.granted = (namespace, pod)
        return {'event': 'WORLD_RBAC_APPLIED', 'namespace': namespace, 'postgres_pod': (out['postgres'] or {}).get('pod'),
                'manifest_sha256': out['manifest_sha256'], 'policy_sha256': out['policy_sha256']}

    def teardown(self, namespace, attempts=3, wait_s=5):
        """Remove the world's RBAC and verify it gone (rbac_after_world_destroyed); a refusal (e.g. another odys command
        holds the local writer lock) is retried. {'status': VERIFIED | NOT_VERIFIED, ...}. Never raises."""
        self.granted = ()
        reason = None
        for i in range(max(1, attempts)):
            try:
                out = rbac_after_world_destroyed(namespace, env=self.env, home=self.home, name=self.name, sh=self.sh,
                                                 writer=self.writer)
                if out['status'] == 'VERIFIED':
                    return out
                reason = out.get('reason')
            except (LocalRefused, lab_env.LabRefused, OSError, ValueError) as e:
                reason = str(e)[:300]
            if i + 1 < attempts and wait_s:
                self.sleep(wait_s)
        return {'schema': SCHEMA + '.rbac-cleanup', 'namespace': namespace, 'status': 'NOT_VERIFIED', 'reason': reason}


def _stopped(home):
    return os.path.lexists(home_paths(home)['stop'])


def up(home, name=DEFAULT_NAME, limits=None, ttl_h=SESSION_TTL_H, observability=True, sh=None, now=None, lab_cls=LocalLab,
       system=None, which=shutil.which, statvfs=os.statvfs, topology=TOPOLOGY_LOCAL, runtime_image_digest=None, env=None,
       mode=REMEDIATION_MODE_AUTO):
    """Create (or adopt again) the local cluster and issue its session. mode: the session's remediation mode (`odys up --mode
    auto|observe`, default auto, INTERFACES §2); a session in force in another mode is replaced by a new one (the cluster is
    kept). env: the environment the connector config resolves the store from (connector_init; default os.environ)."""
    now = time.time() if now is None else now
    _local_name(name)                                  # before anything else: no command is run for a name that is not ours
    if mode not in REMEDIATION_MODES:
        raise LocalRefused('--mode is auto or observe (got %r)' % (mode,), 64)
    limits = resolve_limits(limits)
    p = ensure_home(home)
    if _stopped(home):
        raise LocalRefused('the STOP latch %s exists: nothing is created or changed (remove it to continue; `odys down` still works)' % p['stop'])
    sh = sh or LocalSh(p['kubeconfig'])
    with Writer(home):
        rec, path = latest_session(home, name)
        existing = lab_cls(home, rec, sh=sh).ledger.state() if rec else None
        same = rec and rec['limits'] == limits and (rec.get('topology') or TOPOLOGY_LOCAL) == topology and \
            (rec.get('runtime_image') or {}).get('digest') == runtime_image_digest
        if existing and existing.get('uid') and not existing.get('torn_down') and rec and not same:
            raise LocalRefused('the local cluster %s exists with the limits %s, topology %s and runtime image %s: `odys down` first '
                               'to create it otherwise' % (name, rec['limits'], rec.get('topology') or TOPOLOGY_LOCAL,
                                                           (rec.get('runtime_image') or {}).get('digest')))
        checks = preflight(p['home'], limits, sh, system, which, statvfs)
        bad = [c for c in checks if c['status'] != 'PASS']
        if bad:
            e = LocalRefused('; '.join('%s: %s. Do: %s' % (c['id'], c['detail'], c['remedy']) for c in bad),
                             EXIT_PREREQUISITE if any(c['id'].startswith('tool_') or c['id'] == 'container_runtime' for c in bad) else EXIT_REFUSED)
            e.checks = checks
            raise e
        if not same or session_problems(rec, name, now) or session_mode(rec) != mode:   # another mode: another session
            rec, path = issue_session(home, name, limits, now, ttl_h, topology, runtime_image_digest, mode=mode)
            issued = True
        else:
            issued = False
        lab = lab_cls(home, rec, sh=sh)
        if issued:
            lab.ledger.event('SESSION_ISSUED', session=os.path.basename(path), session_sha256=rec['content_sha256'], expires_at=rec['expires_at'],
                             mode=rec['mode'])
        out = lab.apply(observability=observability)
        out['connector'] = connector_init(home, lab if out['verify'].get('state') == 'MANAGED' else None, which, env, now=now,
                                          not_after=lab_env._epoch(rec['expires_at']), name=name)
        out.update(session={'path': path, 'expires_at': rec['expires_at'], 'issued_now': issued}, kubeconfig=p['kubeconfig'],
                   context=rec['cluster']['context'], limits=limits, mode=session_mode(rec),
                   automatic_remediation=session_mode(rec) == REMEDIATION_MODE_AUTO, preflight=checks,
                   status='UP' if out['verify']['status'] == 'VERIFIED' else 'NOT_VERIFIED')
        return out


def status(home, name=DEFAULT_NAME, sh=None, now=None, lab_cls=LocalLab, system=None, which=shutil.which):
    """Read-only. Works with nothing installed and nothing created."""
    now = time.time() if now is None else now
    _local_name(name)
    p = home_paths(home)
    out = {'schema': SCHEMA + '.status', 'home': p['home'], 'kubeconfig': p['kubeconfig'], 'mode': session_mode(None),
           'automatic_remediation': False,
           'stop_latch': _stopped(home), 'tools': tool_rows(system, which), 'world_need': WORLD_NEED,
           'cluster': {'name': name, 'context': 'kind-%s' % name, 'state': 'ABSENT', 'reason': 'no local cluster was created here'},
           'session': None, 'limits': None, 'world_fit': world_fit(DEFAULT_LIMITS)}
    rec, path = latest_session(home, name)
    if rec:
        why = session_problems(rec, name, now)
        out['session'] = {'path': path, 'issued_at': rec.get('issued_at'), 'expires_at': rec.get('expires_at'), 'valid': not why, 'problems': why,
                          'mode': session_mode(rec)}
        out.update(mode=session_mode(rec), automatic_remediation=session_mode(rec) == REMEDIATION_MODE_AUTO)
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


FACTORY_RUNNER = 'factory_cli.run_family (child process)'
FACTORY_CLI = os.path.join(lab_env.REPO, 'factory', 'cli.py')
REMEDIATION = ('the remediation mode is passed to the Factory child as --mode (it sets $ODYS_REMEDIATION_MODE for the remediation '
               'side); --approve-high auto is passed only as the explicit argument, recorded in CAMPAIGN.json and handed to the '
               'post-seal governance by argument: no policy file or environment variable turns it on')


class ChildInterrupted(Exception):
    """The Factory child was interrupted (Ctrl-C reached it): it has exited, after its own cleanup. Nothing more is launched.
    rcs: the exit status of every child of the wave that was launched (one per child, in launch order)."""

    def __init__(self, rc, rcs=None):
        super().__init__('the Factory child was interrupted (exit %s)' % rc)
        self.rc = rc
        self.rcs = list(rcs) if rcs is not None else [rc]


class WaveFailed(Exception):
    """A child of the wave could not be started (or the runner failed): the children that did start were waited for. rcs:
    their exit status, in launch order; error: what failed."""

    def __init__(self, rcs, error):
        super().__init__('%s: %s' % (type(error).__name__, error))
        self.rcs, self.error = list(rcs), error


class Terminated(KeyboardInterrupt):
    """SIGTERM or SIGHUP reached this tool outside a wave (preparing images, admitting, post-seal): handled like a Ctrl-C, so
    the campaign record says INTERRUPTED and nothing more is launched."""

    def __init__(self, signum):
        super().__init__('signal %d' % signum)
        self.signum = signum


@contextlib.contextmanager
def _terminate_as_interrupt():
    """While a campaign runs, SIGTERM and SIGHUP raise Terminated (a signal the caller ignores stays ignored). A wave and a
    post-seal step swap in _launch_many's own handlers, which pass the signal on to their children, then put these back."""
    prev = {}
    if threading.current_thread() is threading.main_thread():
        def on_signal(signum, frame):
            raise Terminated(signum)
        for s in (signal.SIGTERM, signal.SIGHUP):
            prev[s] = signal.getsignal(s)
            if prev[s] is not signal.SIG_IGN:
                signal.signal(s, on_signal)
    try:
        yield
    finally:
        for s, h in prev.items():
            signal.signal(s, h)


def _launch_many(jobs):
    """The children that run the Factory, one per cluster of a wave [(argv, env, cwd)]: each its own process, its own exit
    status, all started before any is waited for. A Ctrl-C reaches them as it reaches this tool (one process group), and the
    Factory then stops each episode and verifies its cleanup (lifecycle F5, S12: further signals are deferred until the
    record is written). SIGTERM and SIGHUP sent to this tool alone (a service manager, a closed terminal) are passed on to every
    child, which stops the same way. This tool waits for all of them, however long it takes, and holds the writer lock of
    every cluster meanwhile: it never kills a child (subprocess.run would, a quarter of a second after a Ctrl-C, and so cut
    off the cleanup), and after an interruption it launches nothing more (ChildInterrupted, with every exit status). A child
    that cannot be started ends the wave once the started ones have exited (WaveFailed, with their exit status). The
    children's own progress goes to this tool's stderr: the operator sees it, and with --json stdout stays exactly one JSON
    document."""
    got, children = [], []

    def on_signal(signum, frame):
        got.append(signum)
        if signum != signal.SIGINT:                      # SIGINT reaches the children through the process group already
            for c in children:
                c.send_signal(signum)
    prev = {}
    if threading.current_thread() is threading.main_thread():
        for s in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            prev[s] = signal.getsignal(s)
            if prev[s] is not signal.SIG_IGN:            # a signal the caller ignores (nohup) stays ignored
                signal.signal(s, on_signal)
    rcs, failed = [], None
    try:
        early = len(got)
        try:
            for argv, env, cwd in jobs:
                fd = (env or {}).get(WRITER_FD_ENV)      # the child's own cluster writer lock, held here; nothing else
                children.append(subprocess.Popen(argv, env=env, cwd=cwd, stdout=sys.stderr,
                                                 **({'pass_fds': (int(fd),)} if fd else {})))
        except Exception as x:                           # noqa: BLE001 -- the started children are still waited for
            failed = x
        finally:
            for s in got[early:]:                        # arrived while the children were being started: they get them now
                for c in children:
                    c.send_signal(s)
            for c in children:                           # a child that could not start: the ones that did are waited for
                while True:
                    try:
                        rcs.append(c.wait())
                        break
                    except KeyboardInterrupt:            # only when no handler could be set (not the main thread)
                        got.append(signal.SIGINT)
    finally:
        for s, h in prev.items():
            signal.signal(s, h)
    if got:
        raise ChildInterrupted(rcs[0] if len(rcs) == 1 else rcs, rcs)
    if failed is not None:
        raise WaveFailed(rcs, failed)
    return rcs


def _launch(argv, env, cwd):
    """The one child of a single-cluster wave (_launch_many)."""
    return _launch_many([(argv, env, cwd)])[0]


def _run_wave(runner, jobs):
    """The exit status of every job of a wave. The production runner starts them together (_launch_many); another runner
    (a test double) runs them one after the other. An interruption stops the wave: ChildInterrupted carries the exit status
    of every child that was launched, and the rest of the wave is not launched; a runner failure is WaveFailed, likewise."""
    if runner is _launch:
        return _launch_many(jobs)
    rcs = []
    for argv, env, cwd in jobs:
        try:
            rcs.append(runner(argv, env=env, cwd=cwd))
        except ChildInterrupted as e:
            raise ChildInterrupted(e.rc, rcs + [e.rc])
        except Exception as e:                           # noqa: BLE001 -- the launched ones are examined by the caller
            raise WaveFailed(rcs, e)
    return rcs


# ---------------------------------------------------------------- the live remediation loop of `odys run` (INTERFACES §5)
LIVE_LOOP_PY = os.path.join(lab_env.REPO, 'apps', 'odys-cli', 'live_loop.py')    # launched as a process, never imported
LIVE_LOOP_STOP, LIVE_LOOP_LOG, LIVE_LOOP_RECORD = 'STOP-LOOP', 'loop.log', 'LIVE-LOOP.json'
LIVE_LOOP_STOP_WAIT_S, LIVE_LOOP_TERM_WAIT_S = 120, 10


def ensure_lane_root(home):
    """The cluster's lane root: a real directory of this user, 0700 (created so when absent). Anything else is refused:
    governance reads the live views only from a root no one else can write."""
    root = live_lane_root(home)
    try:
        os.mkdir(root, 0o700)
    except FileExistsError:
        pass
    st = os.lstat(root)
    if not stat.S_ISDIR(st.st_mode) or st.st_uid != os.getuid():
        raise LocalRefused('the live lane root %s is not a directory of this user (a symlink or another owner is refused)' % root)
    if stat.S_IMODE(st.st_mode) != 0o700:
        os.chmod(root, 0o700)
    return root


def live_out_dir(post_seal_root, campaign_id, home):
    """Where the live loops of a campaign write: <post-seal root>/<campaign id>/live (each episode under <episode id>/,
    outside run/<ep>), else, without a post-seal root, <cluster home>/live-loop/<campaign id>."""
    if post_seal_root:
        return os.path.join(post_seal_dir(post_seal_root, campaign_id), 'live')
    return os.path.join(home_paths(home)['home'], 'live-loop', campaign_id)


def live_loop_record(info, out, episode_id):
    """The campaign record's live_loop entry of one episode: the loop's pid, exit status, how it was stopped and the sha256
    of the LIVE-LOOP.json it wrote for the episode (None when it wrote none)."""
    p = os.path.join(out, episode_id, LIVE_LOOP_RECORD) if episode_id else None
    sha = _sha256_of(p) if p else None
    return dict(info or {'pid': None, 'exit': None, 'stopped_by': None}, out=out,
                live_loop_json=p if sha else None, live_loop_json_sha256=sha)


class LiveLoops:
    """The production launcher of the live loops: ONE `live_loop.py` per Factory child, started by this process before the
    child, so it is the child's sibling and never its descendant (the child refuses to start with children and counts its
    descendants at cleanup). Its own session (start_new_session: a Ctrl-C at the terminal reaches the Factory, not the loop;
    the loop's Brain steps share its process group), stdin from /dev/null, stdout and stderr appended to <out>/loop.log
    (never a pipe or a tee of the child), no inherited descriptor (close_fds: the writer lock stays with this tool and the
    child), ODYS_REMEDIATION_MODE set to the campaign mode. stop: <out>/STOP-LOOP, up to wait_s for the loops to exit, then
    SIGTERM to each loop's process group, then after term_s SIGKILL."""

    def __init__(self, script=LIVE_LOOP_PY, py=None, wait_s=LIVE_LOOP_STOP_WAIT_S, term_s=LIVE_LOOP_TERM_WAIT_S, poll_s=0.5):
        self.script, self.py = script, py or sys.executable
        self.wait_s, self.term_s, self.poll_s = wait_s, term_s, poll_s

    def argv(self, slot, out, campaign_id, mode):
        return [self.py, '-I', '-B', self.script, '--cluster-home', home_paths(slot['home'])['home'], '--store', slot['store'],
                '--lane-root', live_lane_root(slot['home']), '--out', out, '--campaign', campaign_id, '--mode', mode]

    def start(self, slot, out, campaign_id, mode):
        os.makedirs(out, mode=0o700, exist_ok=True)
        stop = os.path.join(out, LIVE_LOOP_STOP)
        if os.path.lexists(stop):                    # a previous wave's stop request: not this loop's
            os.unlink(stop)
        env = {k: v for k, v in os.environ.items() if k not in (WRITER_FD_ENV, 'KUBECONFIG')}
        env[REMEDIATION_MODE_ENV] = mode
        log = os.open(os.path.join(out, LIVE_LOOP_LOG), os.O_WRONLY | os.O_CREAT | os.O_APPEND | os.O_NOFOLLOW, 0o600)
        try:
            p = subprocess.Popen(self.argv(slot, out, campaign_id, mode), cwd=lab_env.REPO, env=env, stdin=subprocess.DEVNULL,
                                 stdout=log, stderr=log, close_fds=True, start_new_session=True)
        finally:
            os.close(log)
        return {'name': slot['name'], 'pid': p.pid, 'proc': p, 'out': out}

    def signal_stop(self, handles):
        for out in sorted({h['out'] for h in handles}):
            fd = os.open(os.path.join(out, LIVE_LOOP_STOP), os.O_WRONLY | os.O_CREAT | os.O_NOFOLLOW, 0o600)
            os.close(fd)

    def stop(self, handles):
        """{slot name: {pid, exit, stopped_by}} once every loop has exited. A Ctrl-C while waiting goes straight to SIGTERM and
        SIGKILL, then is raised again: no loop outlives this tool."""
        self.signal_stop(handles)
        how = {h['name']: 'STOP-LOOP' for h in handles}
        interrupted = None

        def wait(deadline):
            while time.monotonic() < deadline and any(h['proc'].poll() is None for h in handles):
                time.sleep(self.poll_s)
        try:
            wait(time.monotonic() + self.wait_s)
        except KeyboardInterrupt as x:
            interrupted = x
        for sig, name, grace in ((signal.SIGTERM, 'SIGTERM', self.term_s), (signal.SIGKILL, 'SIGKILL', None)):
            alive = [h for h in handles if h['proc'].poll() is None]
            if not alive:
                break
            for h in alive:
                how[h['name']] = name
                try:
                    os.killpg(h['pid'], sig)
                except ProcessLookupError:
                    pass
            if grace is not None:
                try:
                    wait(time.monotonic() + grace)
                except KeyboardInterrupt as x:
                    interrupted = interrupted or x
        out = {h['name']: {'pid': h['pid'], 'exit': h['proc'].wait(), 'stopped_by': how[h['name']]} for h in handles}
        if interrupted is not None:
            raise interrupted
        return out


def hold_list(store):
    """The host hold files, ':'-separated, whether they exist or not: HOLD_FILES (an empty value is unset and never disables
    the hold), else ~/odys-work/completion/LIVE-HOLD and the store's STOP: the rule of tools/odys-hold/hold-check.sh and
    hold-run.sh, which the odys wrapper applies before it starts anything (requalify_campaign.hold_files is the same rule)."""
    return os.environ.get('HOLD_FILES') or (os.path.expanduser('~/odys-work/completion/LIVE-HOLD') + ':' + os.path.join(store, 'STOP'))


def hold_files(store):
    """The host hold files that exist (hold_list)."""
    return [f for f in hold_list(store).split(':') if f and os.path.lexists(f)]


# Heavy work that must not share the host with an episode: the guard's memory floors and the host gate assume a quiet host
# (the first live F01 episode lost 23 GiB of MemAvailable to a concurrent build). The same list `odys status` shows.
HEAVY_WORK = ('go test', 'go build', 'go vet', 'npm ', 'vitest', 'playwright')
# -ww: the full command line whatever COLUMNS says. Without it ps cuts each line at the terminal width when COLUMNS is in
# the environment (pytest sets it; some shells export it), and a process whose marker lies past the cut goes unseen.
PS_ARGS = ('ps', '-e', '-ww', '-o', 'pid=,args=')


def heavy_processes(ps=None):
    """[args] of the heavy work running on this host (HEAVY_WORK), other than this process. A scan that cannot run is itself
    reported, so the check fails closed."""
    try:
        out = ps() if ps else subprocess.run(list(PS_ARGS), capture_output=True, text=True, timeout=10, check=True).stdout
    except (OSError, subprocess.SubprocessError) as e:
        return ['(the process scan failed: %s)' % e]
    busy = []
    for line in out.splitlines():
        pid, _, args = line.strip().partition(' ')
        if pid != str(os.getpid()) and any(h in args for h in HEAVY_WORK):
            busy.append(args.strip()[:100])
    return busy


def heavy_lock_held(path=None):
    """True when another process holds the shared heavy lock (ODYS_HEAVY_LOCK, default ~/odys-work/.heavy.lock): `odys check`,
    builds and the demo take it. A missing lock file is not held."""
    path = path or os.environ.get('ODYS_HEAVY_LOCK') or os.path.expanduser('~/odys-work/.heavy.lock')
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
    except OSError:
        return False
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        fcntl.flock(fd, fcntl.LOCK_UN)
        return False
    except OSError:
        return True
    finally:
        os.close(fd)


def busy_host():
    """'' or why the host is too busy for an episode: heavy work running (heavy_processes) or the heavy lock held."""
    why = []
    if heavy_lock_held():
        why.append('another process holds the heavy lock (%s)' % (os.environ.get('ODYS_HEAVY_LOCK') or '~/odys-work/.heavy.lock'))
    busy = heavy_processes()
    if busy:
        why.append('heavy work is running: %s' % '; '.join(busy[:3]))
    return '; '.join(why)


def _launch_problem(home, store, name, now, session_sha=None, busy=busy_host, global_store=None):
    """('' or why not, session record, world fit): may the next episode be launched now? Asked before the first one and again
    before every later one: the STOP latches (local and store), the host hold files, a session in force (and the same record as at the start), the
    Factory topology, caps that hold the smallest world, a host with no heavy work (busy_host). The child then re-verifies the
    cluster and the store itself, and the host gate and the guard's memory floors hold during the episode."""
    from . import store as store_mod
    p = home_paths(home)
    for stop in (p['stop'], store_mod.paths(store)['stop']) + ((store_mod.paths(global_store)['stop'],) if global_store else ()):
        if os.path.lexists(stop):
            return 'the STOP latch %s exists: nothing is launched' % stop, None, None
    held = hold_files(global_store or store)
    if held:
        return 'a hold file exists (%s): nothing is launched' % ', '.join(held), None, None
    rec, _ = latest_session(home, name)
    if not rec:
        return 'no cluster session (`odys up`)', None, None
    why = session_problems(rec, name, now)
    if why:
        return 'the local session is not in force: %s' % '; '.join(why), rec, None
    if session_sha and rec.get('content_sha256') != session_sha:
        return ('the local session changed during this invocation (%s, now %s): nothing more is launched' % (
            session_sha[:12], str(rec.get('content_sha256'))[:12])), rec, None
    if rec.get('topology') != TOPOLOGY_FACTORY:
        return ('the cluster is the one-node profile; the Factory runs on its pinned three-node topology: `odys down`, '
                'then `odys up`'), rec, None
    fit = world_fit(rec['limits'])
    if not fit['fits']:
        return 'the session limits %s do not hold the smallest world (%s)' % (rec['limits'], fit), rec, fit
    loaded = busy() if busy else ''
    if loaded:
        return 'the host is busy, nothing is launched: %s' % loaded, rec, fit
    return '', rec, fit


def _new_invocation_dir(store, now):
    """The next free <store>/factory/<UTC>[-N] directory, created here exclusively (os.mkdir, 0700) for one child: a Factory
    process that allocates its own directory can never take it (factory_cli.invocation_dir skips a name that exists), and
    the child claims it once (factory_cli.INVOCATION_CLAIM) before it writes anything there."""
    parent = os.path.join(store, 'factory')
    os.makedirs(parent, mode=0o700, exist_ok=True)
    base = os.path.join(parent, time.strftime('%Y%m%dT%H%M%SZ', time.gmtime(now)))
    for n in range(100):
        d = base + ('-%d' % n if n else '')
        try:
            os.mkdir(d, 0o700)
            return d
        except FileExistsError:
            continue
    raise LocalRefused('a hundred Factory invocations began in the second of %s: refused' % base)


def _claimed_here(inv):
    """Whether this process's child (or this process) claimed the invocation directory: its claim names it."""
    from . import factory_cli
    try:
        c = common.read_json(os.path.join(inv, factory_cli.INVOCATION_CLAIM))
    except (OSError, ValueError):
        return False
    return isinstance(c, dict) and os.getpid() in (c.get('pid'), c.get('ppid'))


def _runner_go_given(inv):
    """Whether the Factory gave the runner GO in this invocation (fe.OPERATOR_GO beside a plan): the episode started."""
    from . import factory_episode as fe
    return any(fe.OPERATOR_GO in fs for _, _, fs in os.walk(inv))


def _child_outcome(scenario, inv, rc, executed):
    """What one child did, from its exit status AND its own RESULT.json: exit 0 alone is not a success. An executed episode
    succeeded only as VALID_EPISODE with CLEAN cleanup; a plan only as PLANNED. A record is read only from the directory its
    own child claimed; without one, the runner GO (fe.OPERATOR_GO) tells a refusal before anything ran (exit 3) from an
    episode that started and ended without a record: its cleanup is unknown and nothing more is launched."""
    out = {'record': None, 'result': None, 'cleanup': None, 'episode_id': None, 'scorecard': None, 'unsafe_cleanup': False}
    if os.path.lexists(os.path.join(inv, 'RESULT.json')) and not _claimed_here(inv):
        return dict(out, outcome='FAILED', reason='the record in %s was not claimed by this invocation\'s child (exit %s): it is not '
                                                  'its record and is not read' % (inv, rc))
    path = os.path.join(inv, 'RESULT.json')
    try:
        res = common.read_json(path)
    except (OSError, ValueError) as e:
        if _runner_go_given(inv):
            return dict(out, outcome='FAILED', unsafe_cleanup=True, reason=(
                'the child ended (exit %s) after the runner GO without its RESULT.json: the episode\'s cleanup is unknown; '
                'nothing more is launched (`odys status`, the run directory under %s)' % (rc, inv)))
        if rc == 0:
            return dict(out, outcome='FAILED', reason='the child exited 0 without its RESULT.json (%s): not a success' % type(e).__name__)
        if rc == 3:
            return dict(out, outcome='REFUSED', reason='the Factory refused before the runner GO; nothing ran (exit 3)')
        return dict(out, outcome='FAILED', reason='the child failed before the runner GO without a record (exit %s); nothing ran' % rc)
    out['record'] = path
    if not isinstance(res, dict) or res.get('family') != scenario:
        return dict(out, outcome='FAILED', reason='the record %s names %s, not %s' % (path, (res or {}).get('family') if isinstance(res, dict) else '?', scenario))
    last = (res.get('attempts') or [{}])[-1]
    out.update(result=last.get('result'), cleanup=last.get('cleanup'), episode_id=last.get('episode_id'), scorecard=last.get('scorecard'))
    if last.get('balloon'):                       # the child's own admission measurement replaces the one taken at launch
        out['balloon'] = last['balloon']
    if last.get('would_build'):                   # a plan: the image the executed run builds first (F06, IC-1)
        out['would_build'] = last['would_build']
    if executed:
        if 'cleanup' in last and last.get('cleanup') != 'CLEAN':
            out['unsafe_cleanup'] = True
        if rc == 0 and out['result'] == 'VALID_EPISODE' and out['cleanup'] == 'CLEAN':
            return dict(out, outcome='VALID', reason='')
        if out['result'] == 'REFUSED':
            return dict(out, outcome='REFUSED', reason='the Factory refused the episode: REFUSED (exit %s) %s' % (rc, last.get('reason') or ''))
        return dict(out, outcome='FAILED', reason='not a valid episode: %s, cleanup %s (exit %s)%s' % (
            out['result'], out['cleanup'], rc, ': no further episode is launched' if out['unsafe_cleanup'] else ''))
    if rc == 0 and str(out['result']).startswith('PLANNED'):
        return dict(out, outcome='PLANNED', reason='')
    return dict(out, outcome='REFUSED' if out['result'] == 'REFUSED' else 'FAILED', reason='not planned: %s (exit %s)' % (out['result'], rc))


def _ensure_store(store):
    """The store, created when absent or empty (store.ensure) before anything is written under it: a fresh host's first run
    must not leave <store>/factory in a directory that has no STORE.json, which every later store.ensure refuses."""
    from . import store as store_mod
    try:
        return store_mod.ensure(store)
    except store_mod.StoreRefused as e:
        raise LocalRefused(str(e))


def prepare_images(home, store, name, scenarios, sh=None, log=None, build_home=None):
    """World images for these scenarios on this cluster: F06 / IC-1 get their verified bad-deploy image
    (world_images.prepare_f06). Returns what was done."""
    from . import build_manifest, world_images
    log = log or (lambda m: print(m, file=sys.stderr))
    if not world_images.needs_f06(scenarios):
        return {}
    _ensure_store(store)
    rec, _ = latest_session(home, name)
    p = home_paths(home)
    try:
        man = build_manifest.load(build_manifest.paths(build_home)['manifest'])
    except build_manifest.BuildRefused as e:
        raise LocalRefused(str(e), EXIT_PREREQUISITE)
    ctx = rec['cluster']['context']
    try:
        nodes, uid = world_images.cluster_facts(ctx, p['kubeconfig'])
        b = world_images.prepare_f06(store, name, ctx, p['kubeconfig'], man, nodes, uid, sh=sh or LocalSh(p['kubeconfig']), log=log)
    except world_images.ImagesRefused as e:
        raise LocalRefused(str(e))
    return {'f06': b}


# ---------------------------------------------------------------- the campaign record of `odys run`
CAMPAIGN_SCHEMA = SCHEMA + '.campaign'
CAMPAIGN_ID_RE = re.compile(r'^campaign-[0-9]{8}T[0-9]{6}Z(-[1-9][0-9]?)?$')
# an episode with one of these outcomes ended (or was refused before anything ran): `odys run --resume` does not launch it again
FINISHED = ('VALID', 'PLANNED', 'REFUSED', 'FAILED')
DEMO = os.path.join(lab_env.REPO, 'apps', 'odys-cli')
POST_SEAL_BLINDING = 'BLIND_CANDIDATE'     # requested; the evaluator's own per-episode label is authoritative


def campaign_paths(store, campaign_id):
    """<store>/campaigns/<campaign id>/: CAMPAIGN.json (the record) and CAMPAIGN.lock (one `odys run` at a time per campaign)."""
    d = os.path.join(os.path.abspath(store), 'campaigns', campaign_id)
    return {'dir': d, 'record': os.path.join(d, 'CAMPAIGN.json'), 'lock': os.path.join(d, 'CAMPAIGN.lock')}


def _new_campaign_id(store, now):
    """The next free campaign-<UTC>[-N] of this second; its directory is created here exclusively (0700)."""
    parent = os.path.join(os.path.abspath(store), 'campaigns')
    os.makedirs(parent, mode=0o700, exist_ok=True)
    base = 'campaign-' + time.strftime('%Y%m%dT%H%M%SZ', time.gmtime(now))
    for n in range(100):
        cid = base + ('-%d' % n if n else '')
        try:
            os.mkdir(os.path.join(parent, cid), 0o700)
            return cid
        except FileExistsError:
            continue
    raise LocalRefused('a hundred campaigns began in the second of %s: refused' % base)


def load_campaign(store, campaign_id):
    """The campaign record of <store>/campaigns/<campaign id>, or LocalRefused."""
    if not CAMPAIGN_ID_RE.match(str(campaign_id)):
        raise LocalRefused('--resume %r is not a campaign id (campaign-<UTC>[-N], as `odys run` printed it)' % campaign_id, 64)
    path = campaign_paths(store, campaign_id)['record']
    try:
        rec = common.read_json(path)
    except (OSError, ValueError) as e:
        raise LocalRefused('campaign %s: no readable record %s (%s)' % (campaign_id, path, type(e).__name__))
    if not isinstance(rec, dict) or rec.get('schema') != CAMPAIGN_SCHEMA or rec.get('campaign_id') != campaign_id or \
            not isinstance(rec.get('episodes'), list):
        raise LocalRefused('campaign %s: %s is not its campaign record (%s)' % (campaign_id, path, CAMPAIGN_SCHEMA))
    return rec


def _save_campaign(rec, path):
    """CAMPAIGN.json, rewritten atomically after every transition: an interrupted run leaves a whole record."""
    rec['updated_at'] = _iso(time.time())
    _write_private(path, (json.dumps(rec, indent=1, sort_keys=True) + '\n').encode())


class _CampaignLock(Writer):
    """CAMPAIGN.lock: two `odys run` invocations never write one campaign record."""

    def __init__(self, path):
        self.path, self.fd = path, None


def _store_writer_held(store):
    """Whether a process holds the store's writer lock (an episode is running on it). A missing lock file is not held."""
    from . import store as store_mod
    try:
        fd = os.open(store_mod.paths(store)['writer_lock'], os.O_RDONLY | os.O_NOFOLLOW)
    except OSError:
        return False
    try:
        fcntl.flock(fd, fcntl.LOCK_SH | fcntl.LOCK_NB)
        fcntl.flock(fd, fcntl.LOCK_UN)
        return False
    except OSError:
        return True
    finally:
        os.close(fd)


def post_seal_dir(out_root, campaign_id):
    """Where the post-seal output of a campaign goes: <out root>/<campaign id>/{evidence,run,logs}."""
    return os.path.join(os.path.abspath(out_root), campaign_id)


# ---- earned model authority on the run path (factory/model_authority.py, apps/odys-brain/odys_brain/authority.py)
AUTHORITY_PIN = 'MODEL-AUTHORITY.campaign.json'      # <post-seal dir>/: the campaign's authority, pinned once at its start
BRAIN_PY = os.path.join(lab_env.REPO, 'apps', 'odys-brain', 'brain.py')
MODEL_AUTHORITY_PY = os.path.join(lab_env.REPO, 'factory', 'model_authority.py')
AUTHORITY_TIMEOUT_S = 300
AUTHORITY_SHADOW = 'SHADOW'      # post_seal_steps authority: every model stream SHADOW (brain.py --authority-shadow)
EVALUATOR_STATE = ('MODEL-AUTHORITY.json', 'MODEL-AUTHORITY-CHANGES.jsonl')    # <post-seal root>/, the evaluator's files


def _authority_tool(argv, timeout):
    """(exit status or None, the tail of its output) of one offline authority tool."""
    try:
        p = subprocess.run(argv, cwd=lab_env.REPO, capture_output=True, text=True, timeout=timeout)
        return p.returncode, (p.stdout + p.stderr)[-2000:]
    except (OSError, subprocess.SubprocessError) as x:
        return None, '%s: %s' % (type(x).__name__, x)


def _shadow(reason):
    return {'status': 'SHADOW', 'pin': None, 'reason': reason + '; every model stream runs SHADOW for this campaign'}


def _regular_sha256(path):
    """sha256 of a regular file that is not a symlink, else None."""
    return common.sha256_file(path) if os.path.isfile(path) and not os.path.islink(path) else None


def campaign_authority_pin(out_root, campaign_id, prior=None, run=_authority_tool):
    """Fix the campaign's earned model authority at its start: `brain.py authority-pin` copies <post-seal root>/MODEL-AUTHORITY.json,
    only while it is the evaluator's (its sha256 is the last change entry's authority_after_sha256), else (no evaluator state at
    all) the committed default, to <post-seal dir>/MODEL-AUTHORITY.campaign.json once, read-only. Returns the campaign record's
    authority: PINNED {pin, file_sha256, source EVALUATOR | COMMITTED_DEFAULT, reused} | COMMITTED_DEFAULT (no evaluator state
    and the default could not be pinned) | SHADOW {reason}: the evaluator's file exists but cannot be pinned (unreadable,
    truncated, a symlink, refused by the Brain's guard, a provenance mismatch, a timeout), never the more permissive default.
    A resume (`prior`) reuses the pin only while its sha256 is the recorded one; a pin is never rewritten mid-campaign, a
    SHADOW campaign stays so, a COMMITTED_DEFAULT campaign stays so only while no evaluator state exists (once it does, also
    for a record of older code that wrote COMMITTED_DEFAULT on any failure, the campaign becomes SHADOW with its reason,
    never re-pinned upward), and a pin the record does not name is never trusted. Never raises."""
    pin = os.path.join(post_seal_dir(out_root, campaign_id), AUTHORITY_PIN)
    root = os.path.abspath(out_root)
    st = (prior or {}).get('status')
    state = any(os.path.lexists(os.path.join(root, n)) for n in EVALUATOR_STATE)
    if st == 'COMMITTED_DEFAULT' and state:
        return _shadow('the campaign was recorded COMMITTED_DEFAULT (%s) and evaluator state now exists under %s: the committed '
                       'default is never the authority of a campaign while evaluator state exists, and a campaign is never '
                       're-pinned mid-campaign' % (prior.get('reason'), root))
    if st in ('COMMITTED_DEFAULT', 'SHADOW'):
        return prior
    try:
        if st == 'PINNED':
            sha = _regular_sha256(pin)
            if sha is not None and sha == prior.get('file_sha256'):
                return dict(prior, reused=True)
            return _shadow('the campaign pin %s is missing or is not the file the campaign record names (sha256 %s, recorded %s);'
                           ' a campaign is never re-pinned mid-campaign' % (pin, sha, prior.get('file_sha256')))
        if os.path.lexists(pin):
            return _shadow('a campaign pin %s exists that the campaign record does not name: it is never trusted' % pin)
        os.makedirs(os.path.dirname(pin), mode=0o700, exist_ok=True)
        rc, out = run([sys.executable, '-I', '-B', BRAIN_PY, 'authority-pin', '--work-root', root, '--out', pin],
                      AUTHORITY_TIMEOUT_S)
        sha = _regular_sha256(pin)
        if rc == 0 and sha is not None:
            return {'status': 'PINNED', 'pin': pin, 'file_sha256': sha, 'reused': False,
                    'source': 'EVALUATOR' if state else 'COMMITTED_DEFAULT'}
        reason = 'authority-pin exited %s: %s' % (rc, out[-500:])
    except Exception as x:  # noqa: BLE001 -- recorded
        reason = 'authority-pin failed: %s: %s' % (type(x).__name__, x)
    if state:
        return _shadow('the evaluator authority under %s exists but could not be pinned (%s)' % (root, reason))
    return {'status': 'COMMITTED_DEFAULT', 'pin': None, 'reason': reason}


def _campaign_authority(campaign_path):
    """The campaign record's authority record, or None (no record, unreadable, or none recorded)."""
    try:
        au = common.read_json(campaign_path).get('authority')
    except (OSError, ValueError, AttributeError):
        return None
    return au if isinstance(au, dict) else None


def post_seal_authority(out, campaign_path):
    """(the post_seal result's authority record, post_seal_steps authority, whether governance gets the campaign record): the
    campaign pin only while its sha256 is the one the campaign record names; the committed default only when no evaluator
    state exists under the post-seal root at all and the record says COMMITTED_DEFAULT or neither a record (with an authority
    record) nor a pin exists; SHADOW in every other case (evaluator state with a record that proves no valid pin: unreadable,
    without an authority record, COMMITTED_DEFAULT; a missing, replaced or unnamed pin; a SHADOW campaign)."""
    rec = _campaign_authority(campaign_path)
    pin = os.path.join(out, AUTHORITY_PIN)
    st = (rec or {}).get('status')
    state = [n for n in EVALUATOR_STATE if os.path.lexists(os.path.join(os.path.dirname(os.path.abspath(out)), n))]
    if st == 'PINNED':
        sha = _regular_sha256(pin)
        if sha is not None and sha == rec.get('file_sha256'):
            return {'source': 'CAMPAIGN_PIN', 'pin': pin}, pin, True
        return {'source': 'SHADOW', 'pin': None, 'reason': 'the campaign pin %s is missing or is not the file the campaign record '
                'names' % pin}, AUTHORITY_SHADOW, True
    if st == 'COMMITTED_DEFAULT' or (rec is None and not os.path.lexists(pin)):
        if state:
            return {'source': 'SHADOW', 'pin': None, 'reason': 'evaluator state exists (%s) and the campaign record proves no valid '
                    'pin (authority %s): the committed default is never used while evaluator state exists'
                    % (', '.join(state), st or 'unreadable or not recorded')}, AUTHORITY_SHADOW, rec is not None
        return {'source': 'COMMITTED_DEFAULT', 'pin': None}, None, rec is not None
    if rec is None:
        return {'source': 'SHADOW', 'pin': None, 'reason': 'the campaign record does not name the pin %s' % pin}, AUTHORITY_SHADOW, \
            False
    return {'source': 'SHADOW', 'pin': None, 'reason': 'the campaign authority is %s: %s' % (st, rec.get('reason'))}, \
        AUTHORITY_SHADOW, True


def campaign_authority_evaluate(out_root, run=_authority_tool):
    """`model_authority.py evaluate` over every verified scorecard under the post-seal root, once a campaign's post-seal ended.
    Never raises: its outcome is recorded and changes no episode or campaign result."""
    try:
        rc, out = run([sys.executable, '-I', '-B', MODEL_AUTHORITY_PY, 'evaluate', '--work-root', os.path.abspath(out_root)],
                      AUTHORITY_TIMEOUT_S)
    except Exception as x:  # noqa: BLE001
        rc, out = None, '%s: %s' % (type(x).__name__, x)
    return {'status': 'DONE' if rc == 0 else 'FAILED', 'rc': rc, 'output': out[-2000:]}


# ---- each SHADOW model stream's agreement with the truth, over the campaign (evaluator plane)
MODEL_AGREEMENT_PY = os.path.join(DEMO, 'model_detection.py')     # launched as a child, never imported
MODEL_AGREEMENT_FILE = 'MODEL-AGREEMENT-CAMPAIGN.json'             # <post-seal dir>/, written by the tool
MODEL_AGREEMENT_TIMEOUT_S = 300
MODEL_AGREEMENT_SPLIT = ('fault_windows_judged', 'fault_alarms', 'detection_rate', 'healthy_windows_judged', 'false_alarms',
                         'false_alarm_rate', 'not_scoreable_reasons')      # recorded when the campaign file carries them


def campaign_model_agreement(out_dir, run=_authority_tool):
    """Once a campaign's post-seal ended: `model_detection.py --agreement-campaign <post-seal dir>` sums, per model stream,
    the agreement records the evaluator wrote after each episode's seal (run/<ep>/eval-seq/MODEL-AGREEMENT.json, pipeline
    run-seq) into <post-seal dir>/MODEL-AGREEMENT-CAMPAIGN.json. Evaluator plane: it reads no Brain input and is never one.
    Returns {'status': DONE | FAILED | NOT_RUN, 'path', and for DONE 'episodes' (counted) and 'streams' {stream: {agree,
    judged, abstained, agreement_rate[, the detection / false-alarm split, not_scoreable_reasons]}}, else 'reason'}. Never
    raises, and changes no episode or campaign result."""
    path = os.path.join(out_dir, MODEL_AGREEMENT_FILE)
    res = {'status': 'NOT_RUN', 'path': path}
    if not os.path.isdir(os.path.join(out_dir, 'run')):
        return dict(res, reason='no post-seal run under %s' % out_dir)
    try:
        rc, out = run([sys.executable, '-I', '-B', MODEL_AGREEMENT_PY, '--agreement-campaign', out_dir], MODEL_AGREEMENT_TIMEOUT_S)
    except Exception as x:  # noqa: BLE001 -- recorded
        rc, out = None, '%s: %s' % (type(x).__name__, x)
    if rc != 0:
        return dict(res, status='FAILED', reason='exit %s: %s' % (rc, (out or '')[-500:]))
    try:
        doc = common.read_json(path)
        streams = {m: dict({k: s[k] for k in ('agree', 'judged', 'abstained', 'agreement_rate')},
                           **{k: s[k] for k in MODEL_AGREEMENT_SPLIT if k in s}) for m, s in sorted(doc['streams'].items())}
        return dict(res, status='DONE', episodes=doc.get('counted'), streams=streams)
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as x:
        return dict(res, status='FAILED', reason='exit 0 without a readable %s (%s)' % (MODEL_AGREEMENT_FILE, type(x).__name__))


def post_seal_steps(base_store, campaign_path, episode_id, out, approve_high=None, mode=None, py=None, authority=None,
                    campaign_record=False):
    """[(step, argv)] of the post-seal pipeline of one episode into `out` (post_seal; replay_campaign.steps runs the same two
    tools over a whole recorded campaign). mode: the campaign's remediation mode, handed to governance by argument.
    authority: the campaign's pinned authority file, handed to the Brain (None: the Brain reads the committed default;
    AUTHORITY_SHADOW: every stream SHADOW). campaign_record: hand campaign_path to governance, which accepts a MODEL_AUTHORITY
    basis only on the authority that record names. The live loop's records (<out>/live/<ep>/LIVE-LOOP.json, INTERFACES §5)
    reach the evaluator as a separate input (--live-root <out>/live), never the Brain or the post-seal governance."""
    py = [py or sys.executable, '-I', '-B']
    ev, run = os.path.join(out, 'evidence'), os.path.join(out, 'run')
    return [('evidence', py + [os.path.join(DEMO, 'evidence_pack.py'), 'build', '--store', base_store, '--campaign', campaign_path,
                               '--episode', episode_id, '--append', '--out', ev]),
            ('run', py + [os.path.join(DEMO, 'pipeline.py'), 'run-seq', '--evidence', ev, '--out', run, '--only', episode_id,
                          '--append', '--blinding', POST_SEAL_BLINDING, '--live-root', os.path.join(out, 'live')]
             + (['--approve-high', approve_high] if approve_high else [])
             + (['--mode', mode] if mode else [])
             + (['--authority-shadow'] if authority == AUTHORITY_SHADOW else ['--authority', authority] if authority else [])
             + (['--campaign-record', campaign_path] if campaign_record else []))]


CONFORM_PY = os.path.join(lab_env.REPO, 'tools', 'formal', 'conform.py')     # launched as a child, never imported


SELF_OBS = os.path.join(lab_env.REPO, 'factory', 'self_observability.py')     # launched as a child, never imported
SELF_OBS_TIMEOUT_S = 30    # the collector stops reading after its own 10 s budget; this bounds the child as a whole


def self_telemetry_refresh(run, py=None):
    """Collect ODYS's own telemetry of `run` again after the conformance step (docs/OBSERVABILITY.md): run-seq writes it
    before conformance has run, so its record and odys-self.prom would miss this episode's result. The collector runs as
    a bounded child and is never imported here: the decision path reaches this module, and the collector reads what the
    incident reports write (the report boundary test). Passive: evaluation-side only; a child that fails,
    cannot start or overruns changes nothing."""
    try:
        subprocess.run([py or sys.executable, '-I', '-B', SELF_OBS, 'collect', '--run', run], stdin=subprocess.DEVNULL,
                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=SELF_OBS_TIMEOUT_S, check=False)
    except (OSError, subprocess.SubprocessError, ValueError):
        pass


def conformance_step(out, episode_id, stops, launch, py=None):
    """The `conformance` post-seal step, after `run`: tools/formal/conform.py replays the episode's journals under `out`
    (governance ledger, approvals, connector audit, intervention records) as a behaviour of formal/OdysSafety.tla and writes
    out/run/EP/CONFORMANCE.json (odys.conformance.v1). Evaluation side only: it reads journals and never changes a decision,
    the sealed record, post_seal's status or the episode's result. Returns {status, rc, result, path, violations, log}:
    status DONE when the checker ran (exit 0: PASS or UNAVAILABLE; exit 1: VIOLATION), FAILED when it could not."""
    path = os.path.join(out, 'run', episode_id, 'CONFORMANCE.json')
    log = os.path.join(out, 'logs', '%s.conformance.log' % episode_id)
    argv = [py or sys.executable, '-I', '-B', CONFORM_PY, 'check', '--episode', episode_id, '--post-seal', out, '--write', path]
    for stop in stops:
        argv += ['--stop', stop]
    rec = {'status': 'FAILED', 'rc': None, 'result': None, 'path': path, 'violations': 0, 'log': log}
    try:
        if os.path.lexists(path):
            os.unlink(path)                    # a record of an earlier try never stands for this one
        fd = os.open(log, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, 'w') as fh:
            rec['rc'] = launch(argv, stdout=fh, cwd=lab_env.REPO)
        with open(path) as f:
            doc = json.load(f)
        rec.update(result=doc.get('result'), violations=len(doc.get('violations') or []))
        rec['status'] = 'DONE' if (rec['rc'], rec['result']) in ((0, 'PASS'), (0, 'UNAVAILABLE'), (1, 'VIOLATION')) else 'FAILED'
    except ChildInterrupted:
        raise                                  # an interruption, not a checker fault: post_seal keeps its finished result
    except Exception as x:                     # any checker fault is FAILED here and changes nothing else
        rec.update(status='FAILED', result=None, violations=0, reason='%s: %s' % (type(x).__name__, x))
    return rec


STEP_GRACE_S = 30          # how long a signalled post-seal step (and what it started) has to end before SIGKILL


def _signal_group(pgid, signum):
    try:
        os.killpg(pgid, signum)
    except (ProcessLookupError, PermissionError):
        pass


def _group_gone(pgid):
    try:
        os.killpg(pgid, 0)
    except ProcessLookupError:
        return True
    except PermissionError:
        return False
    return False


class StepStopped(Exception):
    """A step that _launch_step ended because its stop_when asked: args (status, reason), e.g. ('TIMEOUT', ...)."""


def _launch_step(argv, stdout, cwd, grace=STEP_GRACE_S, stop_when=None):
    """One post-seal step (an offline tool: evidence_pack.py, pipeline.py and the heavy children it starts), its output and
    errors into `stdout` (its log). It runs in its own process group: SIGINT, SIGTERM and SIGHUP that reach this tool go to
    the whole group (a Ctrl-C no longer reaches it through the terminal, so it is passed on too). After a signal, the step
    has `grace` seconds to end, then its group is killed (SIGKILL); once its leader has exited, what remains of the group
    gets SIGTERM, the same bounded wait and SIGKILL. Nothing it started outlives it. A signal is raised afterwards as
    ChildInterrupted; otherwise the exit status is returned. stop_when (polled while the step runs): None, or (status,
    reason) to end it now (a timeout, a hold): the group gets SIGTERM and the same bounded end, then StepStopped is raised."""
    got, box, stopped = [], [], []

    def on_signal(signum, frame):
        got.append(signum)
        if box:
            _signal_group(box[0].pid, signum)
    prev = {}
    if threading.current_thread() is threading.main_thread():
        for s in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            prev[s] = signal.getsignal(s)
            if prev[s] is not signal.SIG_IGN:
                signal.signal(s, on_signal)
    try:
        child = subprocess.Popen(argv, cwd=cwd, stdout=stdout, stderr=subprocess.STDOUT, start_new_session=True)
        box.append(child)
        for s in list(got):                              # arrived while it was being started
            _signal_group(child.pid, s)
        deadline, killed = None, False
        while True:
            if got and deadline is None:
                deadline = time.monotonic() + grace
            try:
                rc = child.wait(timeout=0.2)
                break
            except subprocess.TimeoutExpired:
                if stop_when is not None and not stopped and not got:
                    stopped.extend(stop_when() or ())
                    if stopped:
                        _signal_group(child.pid, signal.SIGTERM)
                        deadline = time.monotonic() + grace
                if deadline is not None and not killed and time.monotonic() >= deadline:
                    _signal_group(child.pid, signal.SIGKILL)
                    killed = True
        if got or stopped:                               # the leader ended: the rest of its group goes too
            _signal_group(child.pid, signal.SIGTERM)
            end = time.monotonic() + grace
            while not _group_gone(child.pid) and time.monotonic() < end:
                time.sleep(0.1)
            if not _group_gone(child.pid):
                _signal_group(child.pid, signal.SIGKILL)
    finally:
        for s, h in prev.items():
            signal.signal(s, h)
    if got:
        raise ChildInterrupted(rc)
    if stopped:
        raise StepStopped(*stopped)
    return rc


def post_seal(base_store, cluster_store_, campaign_path, campaign_id, episode_id, out_root, approve_high=None, mode=None, launch=None,
              report_launch=None, conformance_launch=None):
    """The post-seal pipeline of ONE sealed episode of a campaign, into post_seal_dir(out_root, campaign id):
      1. evidence_pack.py build --campaign CAMPAIGN.json --episode EP --append: the episode's sealed Brain-safe view joins the
         campaign's evidence pack (evidence/), verified against its archive and dataset record;
      2. pipeline.py run-seq --only EP --append --mode M: model scores, the Brain sequence (sealed decisions), governance
         (NoExecutor, the campaign's mode and --approve-high by argument) and the evaluator: run/EP/SCORECARD.json, and
         run/CAMPAIGN-SCORECARD.json recomputed over every episode of the campaign so far.
    It is called only for an episode whose child ended with VALID_EPISODE and CLEAN cleanup, after the child exited: the
    episode's decisions were sealed in the episode, and the evaluator seals the sequence again before it reads truth. It
    refuses while the episode's store writer lock is held. Nothing here touches Kubernetes or writes to the store. Both
    steps may run again for the same episode (a resumed campaign): a finished step is verified and left as it is, a half
    one is replaced. Each step is a child of launch (default _launch_step: its own process group, its stderr in its log;
    a signal reaches the whole group, which is waited for, then killed after a grace period) and the interruption is
    raised (ChildInterrupted) once it has ended.
    Returns {'status': DONE | FAILED, 'out', 'step', 'reason', 'logs', 'mode', 'report'}: DONE only when the run step exited 0
    and both the episode's scorecard and the campaign scorecard exist; a failure never changes the episode's result. Once
    the run step exited 0 and the status is settled, the incident report step is started detached (report_step with
    report_launch, default launch_detached) and never waited for: 'report' records only that it started (its pid) and
    never changes 'status'; the step records its own state. Before it, the conformance step (conformance_step with
    conformance_launch, default _launch_step) replays the episode's journals against formal/OdysSafety.tla: 'conformance'
    records it, a VIOLATION is named in 'reason', and neither ever changes 'status'. An interruption while either is
    being started is raised as PostSealInterrupted, which carries this finished result, so the campaign keeps it."""
    launch = launch or _launch_step
    out = post_seal_dir(out_root, campaign_id)
    logs = os.path.join(out, 'logs')
    res = {'status': 'FAILED', 'out': out, 'step': None, 'reason': '', 'logs': {}, 'mode': mode}
    if _store_writer_held(cluster_store_):
        return dict(res, step='seal', reason='the writer lock of %s is held: an episode is running on that store' % cluster_store_)
    for d in (os.path.dirname(out), out, logs):
        os.makedirs(d, mode=0o700, exist_ok=True)
    res['authority'], auth, with_record = post_seal_authority(out, campaign_path)
    for step, argv in post_seal_steps(base_store, campaign_path, episode_id, out, approve_high, mode, authority=auth,
                                      campaign_record=with_record):
        log = os.path.join(logs, '%s.%s.log' % (episode_id, step))
        res['logs'][step] = log
        fd = os.open(log, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, 'w') as fh:
            rc = launch(argv, stdout=fh, cwd=lab_env.REPO)
        if rc != 0:
            return dict(res, step=step, reason='%s exited %s (log %s)' % (os.path.basename(argv[3]), rc, log))
    run = os.path.join(out, 'run')
    card, camp = os.path.join(run, episode_id, 'SCORECARD.json'), os.path.join(run, 'CAMPAIGN-SCORECARD.json')
    missing = [p for p in (card, camp) if not os.path.isfile(p)]
    if missing:
        res = dict(res, step='run', reason='no scorecard: %s (log %s)' % (', '.join(missing), res['logs'].get('run')))
    else:
        res = dict(res, status='DONE', run=run, scorecard=card, campaign_scorecard=camp)
    try:
        from . import store as store_mod
        res['conformance'] = conformance_step(out, episode_id, [store_mod.paths(st)['stop'] for st in (cluster_store_, base_store)],
                                              conformance_launch or _launch_step)
        res['logs']['conformance'] = res['conformance']['log']
        if res['conformance']['result'] == 'VIOLATION':    # loud, and never a change of status or of the episode's result
            res['reason'] = '; '.join(x for x in (res['reason'], 'conformance VIOLATION: %d step(s) formal/OdysSafety.tla does '
                                                  'not allow (%s)' % (res['conformance']['violations'], res['conformance']['path'])) if x)
        if res['status'] == 'DONE':
            self_telemetry_refresh(res['run'])
        res['report'] = report_step(out, episode_id, report_launch or launch_detached, hold=hold_list(base_store))
    except (KeyboardInterrupt, ChildInterrupted) as x:
        res.setdefault('conformance', {'status': 'NOT_RUN', 'reason': 'interrupted before the conformance step ended'})
        res['report'] = {'status': 'NOT_RUN', 'reason': 'interrupted before the report step started', 'log': None,
                         'dir': os.path.join(out, 'reports', episode_id)}
        raise PostSealInterrupted(res, getattr(x, 'signum', None))
    return res


class PostSealInterrupted(KeyboardInterrupt):
    """An interruption that arrived once post_seal had finished its own steps (while the detached report step was being
    started). It carries post_seal's finished result: the campaign records it as it is and still stops. signum: the signal
    (SIGTERM, SIGHUP) when it was one (Terminated), None for a Ctrl-C."""

    def __init__(self, result, signum=None):
        super().__init__('interrupted after the post-seal finished')
        self.result, self.signum = result, signum


REPORTS = os.path.join(lab_env.REPO, 'apps', 'odys-reports', 'incident_report.py')     # launched as a child, never imported
_DETACHED = []      # report steps started by this process: polled (reaped) on every later start, never waited for


def launch_detached(argv, stdout, cwd):
    """Start argv in a session of its own (start_new_session: neither a Ctrl-C of the campaign's terminal nor a signal to
    its process group reaches it), stdin closed, its output and errors into `stdout`; return its pid at once. Nothing
    waits for it: the child bounds its own run (its deadline and its SIGALRM backstop). Children started earlier that have
    ended are reaped here."""
    _DETACHED[:] = [p for p in _DETACHED if p.poll() is None]
    child = subprocess.Popen(argv, cwd=cwd, stdin=subprocess.DEVNULL, stdout=stdout, stderr=subprocess.STDOUT,
                             start_new_session=True, close_fds=True)
    _DETACHED.append(child)
    return child.pid


def report_step(out, episode_id, launch, py=None, hold=None):
    """Start the incident reports of one episode, after the evaluator: a child that reads only the sealed Brain records and
    governance verdicts under out/run/EP and writes out/reports/EP, its state included (RUNNING, then DONE, PARTIAL,
    NOT_RUN, FAILED, ABORTED_BY_HOLD or STOPPED, with its own deadline and backstop). It starts only when the Brain sequence
    exists. `launch` starts it and returns its pid without waiting (launch_detached). Only that it started is recorded
    here, apart: it never changes post_seal's status, its resume or the episode's outcome, and this module reads nothing
    the reports write. A start that fails is FAILED here, nothing more.
    The child runs in a session of its own, outside the process group a hold stops (tools/odys-hold/hold-run.sh), so it is
    told the host hold files (hold: hold_list of the campaign's store; default hold_list of ~/factory-store, hold-run.sh's
    own default) and watches them itself: a hold ends it before its next LLM request, or during one (ABORTED_BY_HOLD)."""
    rep = {'status': 'NOT_RUN', 'reason': '', 'log': None, 'dir': os.path.join(out, 'reports', episode_id)}
    if not os.path.isfile(os.path.join(out, 'run', episode_id, 'brain', 'sequence.json')):
        return dict(rep, reason='no Brain sequence for %s' % episode_id)
    log = rep['log'] = os.path.join(out, 'logs', '%s.report.log' % episode_id)
    hold = hold if hold is not None else hold_list(os.path.expanduser('~/factory-store'))
    argv = [py or sys.executable, '-I', '-B', REPORTS, '--hold-files', hold, '--post-seal', out, '--episode', episode_id]
    try:
        fd = os.open(log, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, 'w') as fh:
            pid = launch(argv, stdout=fh, cwd=lab_env.REPO)
    except Exception as e:  # noqa: BLE001 - a report failure is recorded, never raised into the post-seal pipeline
        return dict(rep, status='FAILED', reason='the report step did not start: %s: %s (log %s)' % (type(e).__name__, str(e)[:300], log))
    return dict(rep, status='STARTED', pid=pid)


EPISODE_SCIENCE_PY = os.path.join(DEMO, 'episode_science_step.py')
EPISODE_SCIENCE_TIMEOUT_S = 1200        # the whole step; each of its two tools is bounded by EPISODE_SCIENCE_TOOL_TIMEOUT_S
EPISODE_SCIENCE_TOOL_TIMEOUT_S = 540
EPISODE_SCIENCE_DONE = ('OK', 'MISSING')   # ran to its end (MISSING: fail closed); any other state runs again on --resume


def episode_science(base_store, campaign_path, out_dir, watch, launch=None, py=None, timeout=EPISODE_SCIENCE_TIMEOUT_S,
                    grace=STEP_GRACE_S):
    """Q1 (episode validity) and Q2 (dataset admission) of every episode of one `odys run` campaign, VALID or INVALID:
    apps/odys-cli/episode_science_step.py over the campaign record, into out_dir/episode-science (the campaign's post-seal
    directory, where Mission Control reads it; an earlier run there is kept as episode-science.replaced-<UTC>). The step
    reads the stores read-only and fails closed (MISSING). It runs in its own process group (_launch_step), bounded by
    `timeout`, and ends when a path of `watch` (the host hold files and the STOP latches) appears; it never starts while
    one exists. Returns {'status': OK | MISSING | STOPPED | TIMEOUT | FAILED, 'path', 'reason', 'log', and from the step's
    record 'episodes', 'q1', 'q2' counts, 'error'}. Nothing here changes the campaign's or an episode's result."""
    out = os.path.join(out_dir, 'episode-science')
    res = {'status': 'NOT_RUN', 'path': out, 'reason': '', 'log': os.path.join(out_dir, 'logs', 'episode-science.log')}

    def holds():
        return [f for f in watch if f and os.path.lexists(f)]
    if holds():
        return dict(res, status='STOPPED', reason='a hold or STOP exists (%s): not started' % ', '.join(holds()))
    os.makedirs(os.path.dirname(res['log']), mode=0o700, exist_ok=True)
    if os.path.lexists(out):
        os.rename(out, '%s.replaced-%s' % (out, time.strftime('%Y%m%dT%H%M%SZ', time.gmtime())))
    argv = [py or sys.executable, '-I', '-B', EPISODE_SCIENCE_PY, '--store', base_store, '--campaign', campaign_path, '--out', out,
            '--post-seal-root', os.path.join(out_dir, 'run'), '--timeout-s', str(EPISODE_SCIENCE_TOOL_TIMEOUT_S)]
    end = time.monotonic() + timeout

    def stop_when():
        if holds():
            return 'STOPPED', 'a hold or STOP appeared (%s)' % ', '.join(holds())
        return ('TIMEOUT', 'still running after %s s' % timeout) if time.monotonic() >= end else None
    fd = os.open(res['log'], os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, 0o600)
    try:
        with os.fdopen(fd, 'w') as fh:
            rc = (launch or _launch_step)(argv, stdout=fh, cwd=lab_env.REPO, grace=grace, stop_when=stop_when)
    except StepStopped as x:
        return dict(res, status=x.args[0], reason=x.args[1])
    try:
        with open(os.path.join(out, 'EPISODE-SCIENCE-STEP.json')) as f:
            step = json.load(f)
    except (OSError, ValueError) as x:
        return dict(res, status='FAILED', reason='exit %s without its record: %s (log %s)' % (rc, type(x).__name__, res['log']))
    eps = [e for e in step.get('episodes') or [] if isinstance(e, dict)]
    count = {q: {} for q in ('q1', 'q2')}
    for e in eps:
        for q, n in count.items():
            n[str(e.get(q))] = n.get(str(e.get(q)), 0) + 1
    return dict(res, status=step.get('status') if step.get('status') in EPISODE_SCIENCE_DONE else 'MISSING',
                error=step.get('error'), episodes=len(eps), **{q: dict(sorted(n.items())) for q, n in count.items()})


def _campaign_science(camp, record, launched, final, watch, science_fn):
    """camp['episode_science'] at the end of an invocation. It runs once the campaign's every scenario has been launched
    (`final`) and its post-seal has been tried, when this invocation launched an episode or ran a post-seal again (`launched`)
    or no earlier run ended (EPISODE_SCIENCE_DONE); before that it is NOT_RUN and `odys run --resume ID` runs it. A failure or an interruption is
    recorded, never raised: the campaign's status stands."""
    prev = camp.get('episode_science') or {}
    if camp.get('plan_only'):
        return
    if not camp.get('post_seal_root'):
        camp['episode_science'] = {'status': 'NOT_RUN', 'reason': 'no post-seal root was given'}
    elif not final:
        if launched or not prev:
            camp['episode_science'] = {'status': 'NOT_RUN', 'reason': 'runs once every scenario has been launched: '
                                                                      '`odys run --resume %s`' % camp['campaign_id']}
    elif launched or prev.get('status') not in EPISODE_SCIENCE_DONE:
        camp['episode_science'] = {'status': 'RUNNING'}
        _save_campaign(camp, record)
        try:
            camp['episode_science'] = science_fn(camp['store'], record, camp['post_seal_dir'], watch)
        except (KeyboardInterrupt, ChildInterrupted):
            camp['episode_science'] = {'status': 'INTERRUPTED', 'reason': '`odys run --resume %s` runs it' % camp['campaign_id']}
        except Exception as x:    # noqa: BLE001 -- recorded; it never changes the campaign's result
            camp['episode_science'] = {'status': 'FAILED', 'reason': '%s: %s' % (type(x).__name__, str(x)[:500])}


def _episode_entry(scenario):
    return {'scenario': scenario, 'outcome': 'PENDING', 'cluster': None, 'exit': None, 'reason': '', 'record': None, 'result': None,
            'cleanup': None, 'episode_id': None, 'run_dir': None, 'scorecard': None, 'unsafe_cleanup': False, 'argv': None,
            'post_seal': None}


def _campaign_status(episodes, plan_only, post_seal_root=None):
    """The status of a campaign whose every launch happened: the worst outcome, else PLANNED / COMPLETE. With a post-seal
    root, a campaign whose episodes all ended VALID but whose post-seal of one of them did not finish is POST_SEAL_FAILED
    (`odys run --resume ID` runs it again); the episodes' own results stand."""
    bad = [e for e in episodes if e['outcome'] not in ('VALID', 'PLANNED')]
    if bad:
        return ('FAILED' if any(e['outcome'] == 'FAILED' for e in bad) else 'REFUSED'), \
            '; '.join('%s: %s' % (e['scenario'], e['reason'] or e['outcome']) for e in bad)[:2000]
    unsealed = [e for e in episodes if post_seal_root and not plan_only and e['outcome'] == 'VALID' and
                (e.get('post_seal') or {}).get('status') != 'DONE']
    if unsealed:
        return 'POST_SEAL_FAILED', '; '.join('%s: post-seal %s: %s' % (e['scenario'], (e.get('post_seal') or {}).get('status'),
                                                                        (e.get('post_seal') or {}).get('reason', '')) for e in unsealed)[:2000]
    return ('PLANNED' if plan_only else 'COMPLETE'), ''


def _campaign_conformance(episodes):
    """{results: {PASS|VIOLATION|UNAVAILABLE|FAILED|NOT_RUN: n}, violations: [episode ids]} of the conformance steps of the
    campaign's post-seals: the summary shows a violation; the campaign's status and the episodes' results stand as decided."""
    results, violations = {}, []
    for e in episodes:
        if not e.get('post_seal'):
            continue
        c = e['post_seal'].get('conformance') or {}
        r = c.get('result') or c.get('status') or 'NOT_RUN'
        results[r] = results.get(r, 0) + 1
        if r == 'VIOLATION':
            violations.append(e.get('episode_id') or e.get('scenario'))
    return {'results': dict(sorted(results.items())), 'violations': violations}


def _keep_earlier(e):
    """An episode launched again on --resume (or refused at preparation then) keeps its earlier try under 'earlier'. A
    scenario that never launched has no try to keep."""
    if e['outcome'] not in ('PENDING', 'NOT_LAUNCHED'):
        e.setdefault('earlier', []).append({k: v for k, v in e.items() if k != 'earlier'})


def balloon_at_launch():
    """The memory balloon as admission measures it (host_capacity.balloon_state on a fresh probe, with the safety policy in
    force), recorded with each episode of CAMPAIGN.json at its launch; the child's own admission record replaces it when the
    child writes one. Either way the campaign holds the state, whether the episode was admitted or refused."""
    from . import host_capacity as hc, safety_policy
    try:
        b = hc.balloon_state(hc.probe(), safety_policy.effective_limits(safety_policy.load())['limits'])
    except Exception as e:   # noqa: BLE001 - recorded as not measured; the child's admission still measures and decides
        b = {'decision': hc.NOT_VERIFIED, 'reason': 'not measured: %s: %s' % (type(e).__name__, e)}
    return dict(b, measured_at='campaign launch')


def execute(home, store, scenarios, name=DEFAULT_NAME, plan_only=False, profile=None, mode=REMEDIATION_MODE_AUTO, approve_high=None,
            prom_port=PROM_PORT_BASE, tools=None, runner=_launch, now=None, clock=None, prepare=prepare_images, busy=busy_host,
            clusters=None, resume=None, post_seal_root=None, post_seal_fn=post_seal, authority_run=_authority_tool,
            science_fn=episode_science, balloon=balloon_at_launch, live_loop=None, agreement_run=_authority_tool,
            executor_renew=None, world=None):
    """`odys run S|--all` on the ODYS-owned Factory-topology cluster(s): the campaign runner. Each scenario is one episode
    through the Factory's own runner, recorded in the campaign record <store>/campaigns/<id>/CAMPAIGN.json.

    Nothing here plans, admits or runs an episode, and no seed is taken here (the planner reserves each seed from the
    cluster's own seed stream): each scenario is one child process, `cli.py factory --store STORE --local-home HOME
    --local-name NAME --prom-port P --invocation-dir DIR run --family S --mode M [--profile P] [--approve-high auto]
    [--plan-only]` (the entry point of `odys factory`), with KUBECONFIG set to that cluster's kubeconfig. The child is
    factory_cli: local_lab_context re-verifies the cluster, the build and the policy, then run_family plans (host gate,
    capacity, seed reservation, preflight) and runs the episode (fe.run with its guard, STOP and verified cleanup, the seed
    reconciliation, the scorecard, the capacity calibration).

    clusters: the slots [{'home', 'name', 'prom_port'}] of `odys up --clusters N` to spread the episodes over (default: this
    one cluster). Episodes run in waves: one episode per cluster at a time, each cluster with its own writer lock (held
    throughout), its own store (cluster_store) and its own Prometheus port; the next wave starts when every episode of
    the wave has ended. Never two episodes on one cluster.

    Checked before the campaign, before any world image is prepared, and again right before every wave launches (after its
    world images were prepared and after any post-seal), for every cluster (_launch_problem): the STOP latches, the hold files, a session in force and unchanged,
    the topology, the caps, no heavy work on the host; a refusal launches nothing of the wave. A child succeeded only with
    its own record (_child_outcome). A scenario that is refused or not valid is recorded and the next one is launched; an
    unclean or unknown cleanup, a STOP, a hold, an interruption (Ctrl-C, or SIGTERM/SIGHUP, passed on to the children) or a
    child that cannot be started ends the invocation, and the record says what was not launched. A child of an interrupted
    wave that had already ended with its own record keeps its outcome. Any other error still finishes the record (FAILED).

    Post-seal (post_seal_root given, not for a plan): after each wave, once the wave's outcomes (and an unclean cleanup's
    FAILED) are recorded, every episode of it that ended VALID_EPISODE with CLEAN cleanup goes through post_seal_fn
    (evidence pack, models, Brain, governance with the campaign's mode, evaluator) into <post_seal_root>/<campaign id>;
    its outcome is recorded with the episode and never changes the episode's result. A campaign whose post-seal did not
    finish is POST_SEAL_FAILED.

    resume: the id of an earlier campaign. Its scenarios, profile, mode, approve_high and plan setting are the record's; the
    episodes that finished (FINISHED) are not launched again, and a valid episode whose post-seal never ran, was cut off
    or failed gets it now.

    Episode science (post-seal root given, not for a plan): once every scenario has been launched, after the last
    post-seal, Q1/Q2 of every episode of the campaign, VALID or INVALID (science_fn, default episode_science), into
    <post_seal_root>/<campaign id>/episode-science; its status, path and counts are recorded as episode_science and never
    change the campaign's status (_campaign_science).

    Model agreement (post-seal root given, not for a plan): at the end of each invocation, after the authority evaluation,
    campaign_model_agreement (agreement_run runs the tool) sums each model stream's agreement with the truth over every
    episode of the campaign into <post_seal_root>/<campaign id>/MODEL-AGREEMENT-CAMPAIGN.json; recorded as model_agreement
    (and printed by `odys run` beside the episode science), never a change of the campaign's status.

    Live remediation loop (not for a plan): right before each wave, for every child of it, the cluster's lane root
    <cluster home>/live-lane is ensured (ensure_lane_root) and ONE live loop is started (live_loop, default LiveLoops for
    the production runner; a test runner gets the loop it is given, none by default), writing under live_out_dir
    (<post-seal root>/<campaign id>/live). Once the children exited, however the wave ended (normally, an interruption, a
    child that could not start, a termination or any exception), the loops are asked to stop (STOP-LOOP), waited for (up
    to LIVE_LOOP_STOP_WAIT_S, then SIGTERM, then SIGKILL) and each episode's entry records live_loop {pid, exit,
    stopped_by, live_loop_json_sha256}.

    Executor credentials (not for a plan): right before each wave launches, after its admission and before its live loops
    start, every cluster of the wave renews its executor token when it would not outlive the episode (executor_renew,
    default executor_credentials_for_episode for the production runner; a test runner gets the one it is given, none by
    default), so the connector config each loop binds stays in force through its episode, which never renews. A refusal
    launches nothing of the wave (REFUSED)."""
    from . import factory_cli, planner, scenario_names, store as store_mod, world_images
    clock = clock or ((lambda: now) if now is not None else time.time)
    now = clock() if now is None else now
    slots = [dict(sl) for sl in clusters] if clusters else [{'home': home, 'name': name, 'prom_port': prom_port}]
    for sl in slots:
        _local_name(sl['name'])
    if len({sl['name'] for sl in slots}) != len(slots):
        raise LocalRefused('a cluster is named twice: %s' % ', '.join(sl['name'] for sl in slots), 64)
    base_store = os.path.abspath(store)
    camp = load_campaign(base_store, resume) if resume else None
    if camp:
        scenarios, profile, mode, approve_high, plan_only = (camp['scenarios'], camp['profile'], camp['mode'], camp['approve_high'],
                                                             bool(camp['plan_only']))
        world = camp.get('world')
    else:
        # a plain name is taken for its code: the code is what the campaign record, the seed and the evidence carry
        scenarios = [scenario_names.resolve(x) or x for x in (scenarios or [])]
    if world:
        # `odys run S --world CAMPAIGN_ID:KEY`: one single-fault scenario on that world (planner.parse_pin / _select_pinned)
        planner.parse_pin(world)
        if len(scenarios or []) != 1:
            raise LocalRefused('--world pins the world of one scenario, not of %d' % len(scenarios or []), 64)
    unknown = [x for x in (scenarios or []) if x not in planner.RUNNABLE]
    if unknown or not scenarios:
        raise LocalRefused('unknown scenario %s (one of: %s)' % (', '.join(unknown) or '(none)', ', '.join(
            '%s (%s)' % (scenario_names.label(c), c) for c in planner.RUNNABLE)), 64)
    if profile is not None and profile not in planner.RUN_PROFILES:
        raise LocalRefused('unknown profile %r (one of: %s)' % (profile, ', '.join(planner.RUN_PROFILES)), 64)
    if mode not in REMEDIATION_MODES or approve_high not in (None, 'auto'):
        raise LocalRefused('--mode is auto or observe and --approve-high is auto (got %r, %r)' % (mode, approve_high), 64)
    if post_seal_root is not None:
        psr = os.path.realpath(post_seal_root)                # a symlink never reaches inside a store or the checkout
        for tree in (os.path.realpath(base_store), os.path.realpath(lab_env.REPO)):
            if psr == tree or psr.startswith(tree + os.sep):
                raise LocalRefused('the post-seal root %s lies inside %s: give one outside every store and checkout' % (psr, tree), 64)
        post_seal_root = psr
    for sl in slots:
        sl['store'] = cluster_store(base_store, sl['name'])
        why, rec, fit = _launch_problem(sl['home'], sl['store'], sl['name'], now, busy=busy, global_store=base_store)
        if why:
            raise LocalRefused(why if len(slots) == 1 else 'cluster %s: %s' % (sl['name'], why))
        sl.update(session_sha=rec['content_sha256'], fit=fit, env=dict(os.environ, KUBECONFIG=home_paths(sl['home'])['kubeconfig']),
                  prepared={})
    # the session mode is the ceiling of the mode this run executes (INTERFACES §2), checked on the very sessions pinned above
    # (every later launch re-checks they are unchanged): auto on an observe session is refused here too, not only by odys_local
    _, why = session_run_mode(slots, mode)
    if why:
        raise LocalRefused(why, EXIT_REFUSED)
    _ensure_store(base_store)
    for sl in slots:
        _ensure_store(sl['store'])
    try:
        k, m = tools or factory_cli.tool_paths()
    except factory_cli.FactoryRefused as e:
        raise LocalRefused(str(e), EXIT_PREREQUISITE)
    cwd = lab_env.REPO
    status, reason, left = None, '', []
    with contextlib.ExitStack() as locks:
        for sl in slots:
            held = locks.enter_context(Writer(sl['home']))
            # its Factory child changes world RBAC under this very lock: the fd goes to that child only (_launch_many)
            sl['env'][WRITER_FD_ENV] = str(held.fd)
            sl['ledger'] = lab_env.Ledger(home_paths(sl['home'])['home'], sl['name'])
        cid = camp['campaign_id'] if camp else _new_campaign_id(base_store, now)
        cp = campaign_paths(base_store, cid)
        locks.enter_context(_CampaignLock(cp['lock']))
        if camp:
            camp = load_campaign(base_store, cid)           # read again under its lock
            camp.setdefault('resumed_at', []).append(_iso(now))
        else:
            camp = {'schema': CAMPAIGN_SCHEMA, 'campaign_id': cid, 'created_at': _iso(now), 'scenarios': list(scenarios),
                    'profile': profile or planner.DEFAULT_RUN_PROFILE, 'mode': mode, 'approve_high': approve_high,
                    'world': world, 'plan_only': bool(plan_only), 'runner': FACTORY_RUNNER, 'store': base_store,
                    'episodes': [_episode_entry(s) for s in scenarios], 'post_seal_root': post_seal_root,
                    'post_seal_dir': post_seal_dir(post_seal_root, cid) if post_seal_root else None}
        if post_seal_root and not camp.get('post_seal_root'):
            camp.update(post_seal_root=post_seal_root, post_seal_dir=post_seal_dir(post_seal_root, cid))
        camp.update(status='RUNNING', reason='', clusters=[{'name': sl['name'], 'store': sl['store'], 'prom_port': int(sl['prom_port'])}
                                                         for sl in slots], not_launched=[])
        loops_by = live_loop if live_loop is not None else (LiveLoops() if runner is _launch else None)
        renew_by = executor_renew if executor_renew is not None else (
            (lambda sl, t: executor_credentials_for_episode(sl['home'], sl['name'], t, env=sl['env'])) if runner is _launch else None)
        live_out = live_out_dir(camp.get('post_seal_root'), cid, slots[0]['home'])
        if loops_by is not None and not plan_only:
            camp['live_dir'] = live_out
        if camp.get('post_seal_root') and not plan_only:     # earned model authority: pinned once, at the campaign's start
            camp['authority'] = campaign_authority_pin(camp['post_seal_root'], cid, camp.get('authority'), run=authority_run)
        _save_campaign(camp, cp['record'])
        by_scenario = {e['scenario']: e for e in camp['episodes']}
        results = []
        resume_hint = 'interrupted: `odys run --resume %s` runs it' % cid

        def seal(entries):
            """Post-seal every entry that ended VALID (VALID_EPISODE, CLEAN) and has none yet, in launch order. An interruption
            (Ctrl-C, SIGTERM/SIGHUP, passed on to the post-seal child) records NOT_RUN and ends the invocation."""
            for e in entries:
                if plan_only or e['outcome'] != 'VALID' or e.get('post_seal'):
                    continue
                if not camp.get('post_seal_root'):
                    e['post_seal'] = {'status': 'NOT_RUN', 'reason': 'no post-seal root was given'}
                    continue
                sl = next((s for s in slots if s['name'] == e['cluster']), None)
                cstore = sl['store'] if sl else cluster_store(base_store, e['cluster'])
                e['post_seal'] = {'status': 'RUNNING'}
                _save_campaign(camp, cp['record'])
                try:
                    e['post_seal'] = post_seal_fn(base_store, cstore, cp['record'], cid, e['episode_id'], camp['post_seal_root'],
                                                  approve_high=approve_high, mode=mode)
                except (KeyboardInterrupt, ChildInterrupted) as x:
                    # a post-seal that had finished (PostSealInterrupted) keeps its result: it is not run again on resume
                    e['post_seal'] = getattr(x, 'result', None) or {'status': 'NOT_RUN', 'reason': resume_hint}
                    _save_campaign(camp, cp['record'])
                    if isinstance(x, ChildInterrupted):
                        raise KeyboardInterrupt(str(x))
                    raise
                except Exception as x:    # noqa: BLE001 -- a post-seal failure is recorded; it never hides the episode result
                    e['post_seal'] = {'status': 'FAILED', 'reason': '%s: %s' % (type(x).__name__, x)}
                _save_campaign(camp, cp['record'])

        def unlaunch(e, prior, why):
            """An entry made ready for a launch that never happened: back to what it was before (a scenario that had never
            launched: NOT_LAUNCHED, with why)."""
            e.clear()
            e.update(prior)
            if e['outcome'] in ('PENDING', 'NOT_LAUNCHED'):
                e.update(outcome='NOT_LAUNCHED', reason=why)

        def refusal(t):
            """('REFUSED', why) when a cluster is not admitted now (_launch_problem: STOP, holds, session, caps, busy host)."""
            for sl in slots:
                why = _launch_problem(sl['home'], sl['store'], sl['name'], t, sl['session_sha'], busy=busy, global_store=base_store)[0]
                if why:
                    return 'REFUSED', why if len(slots) == 1 else 'cluster %s: %s' % (sl['name'], why)
            return None, ''

        wave, started, resealed, loops = [], False, False, []

        def stop_loops():
            """Stop the wave's live loops (they were asked to stop when its children exited) and record each episode's."""
            handles = list(loops)
            del loops[:]
            if handles:
                infos = loops_by.stop([h for _, h in handles])
                for s, h in handles:
                    e = by_scenario[s]
                    e['live_loop'] = live_loop_record(infos.get(h['name']), h['out'], e.get('episode_id'))
        with _terminate_as_interrupt():
            try:
                # on --resume: a valid episode whose post-seal never ran, was cut off or failed gets it now; so does one
                # whose post-seal never started (None): the rest of a wave whose seal() an interruption stopped
                again = [e for e in camp['episodes'] if e['outcome'] == 'VALID' and (e.get('post_seal') is None or
                         (e.get('post_seal') or {}).get('status') in ('NOT_RUN', 'RUNNING', 'FAILED'))]
                for e in again:
                    e['post_seal'] = None
                resealed = bool(again)          # a post-seal run again: the episode science runs again over its output
                seal(again)
                queue = [s for s in scenarios if by_scenario[s]['outcome'] not in FINISHED]
                while queue and not status:
                    picks = []
                    for sl in slots:
                        while queue and not status and not any(p[0] is sl for p in picks):
                            s = queue.pop(0)
                            e = by_scenario[s]
                            if not plan_only and not sl['prepared'] and world_images.needs_f06([s]):
                                status, reason = refusal(clock())   # no image build or kind load after a STOP, a hold, heavy work
                                if status:
                                    queue[:0] = [p[1] for p in picks] + [s]
                                    break
                                try:                         # this cluster's world images, once they prepare; else this one is refused
                                    sl['prepared'] = prepare(sl['home'], sl['store'], sl['name'], [s]) or {}
                                except LocalRefused as x:
                                    _keep_earlier(e)
                                    e.update(_episode_entry(s), outcome='REFUSED', cluster=sl['name'],
                                             reason='world image preparation: %s' % x,
                                             unsafe_cleanup=any(y.get('unsafe_cleanup') for y in e.get('earlier', [])))
                                    results.append(e)
                                    sl['ledger'].event('RUN_FACTORY_PREPARE_REFUSED', scenario=s, reason=str(x)[:500])
                                    continue
                            picks.append((sl, s))
                        if status:
                            break
                    if status:
                        break
                    if not picks:
                        continue
                    t = clock()
                    status, reason = refusal(t)              # right before the launch: admitted again, or nothing of the wave
                    if not status and renew_by is not None and not plan_only:
                        # before the wave's live loops bind the connector config: a token renewal never happens inside
                        # an episode (EXECUTOR_TOKEN_EPISODE_HORIZON_S)
                        for sl in {id(p[0]): p[0] for p in picks}.values():
                            try:
                                renew_by(sl, t)
                            except (LocalRefused, lab_env.LabRefused) as x:
                                status = 'REFUSED'
                                reason = 'executor credentials before the episode: %s' % x if len(slots) == 1 else \
                                    'cluster %s: executor credentials before the episode: %s' % (sl['name'], x)
                                sl['ledger'].event('RUN_EXECUTOR_CREDENTIALS_REFUSED', reason=str(x)[:500])
                                break
                    if status:
                        queue[:0] = [s for _, s in picks]
                        break
                    for sl, s in picks:
                        e = by_scenario[s]
                        prior = json.loads(json.dumps(e))
                        inv = _new_invocation_dir(sl['store'], t)
                        argv = [sys.executable, '-I', '-B', FACTORY_CLI, 'factory', '--store', sl['store'], '--local-home',
                                home_paths(sl['home'])['home'], '--local-name', sl['name'], '--prom-port', str(int(sl['prom_port'])),
                                '--kubectl', k, '--modcache', m, '--invocation-dir', inv, 'run', '--family', s, '--mode', mode] + \
                            (['--profile', profile] if profile else []) + (['--approve-high', approve_high] if approve_high else []) + \
                            (['--world', world] if world else []) + (['--plan-only'] if plan_only else [])
                        _keep_earlier(e)
                        e.update(outcome='RUNNING', cluster=sl['name'], argv=argv, invocation_dir=inv, reason='', post_seal=None,
                                 balloon=balloon(), live_loop=None)
                        wave.append((sl, s, inv, argv, prior))
                    _save_campaign(camp, cp['record'])
                    for sl, s, inv, argv, _ in wave:
                        sl['ledger'].event('RUN_FACTORY_CHILD', scenario=s, argv=argv, plan_only=bool(plan_only), invocation_dir=inv,
                                           campaign=cid)
                    interrupted = failed = None
                    if loops_by is not None and not plan_only:     # one live loop per child, started before it
                        for sl, s, _, _, _ in wave:
                            ensure_lane_root(sl['home'])
                        for sl, s, _, _, _ in wave:
                            loops.append((s, loops_by.start(sl, live_out, cid, mode)))
                    started = True
                    try:
                        rcs = _run_wave(runner, [(argv, sl['env'], cwd) for sl, _, _, argv, _ in wave])
                    except ChildInterrupted as x:
                        interrupted, rcs = x, x.rcs
                    except WaveFailed as x:
                        failed, rcs = x, x.rcs
                    finally:                                       # every child has exited, however the wave ended
                        if loops:
                            loops_by.signal_stop([h for _, h in loops])
                    done = []
                    for (sl, s, inv, argv, _), rc in zip(wave, rcs):
                        o = _child_outcome(s, inv, rc, not plan_only)
                        e = by_scenario[s]
                        if interrupted and o['record'] is None:     # stopped by the interruption: it never wrote its own record
                            o = dict(o, outcome='INTERRUPTED', reason=str(ChildInterrupted(rc)))
                            sl['ledger'].event('RUN_FACTORY_INTERRUPTED', scenario=s, exit=rc, not_launched=queue)
                        else:                                       # it ended with its own record: that outcome stands
                            sl['ledger'].event('RUN_FACTORY_CHILD_EXIT', scenario=s, exit=rc, outcome=o['outcome'], result=o['result'],
                                               cleanup=o['cleanup'], record=o['record'])
                        e.update(o, exit=rc, run_dir=os.path.join(sl['store'], 'runs', o['episode_id']) if o['episode_id'] else None)
                        if (interrupted or failed) and e['outcome'] == 'VALID' and not plan_only:
                            e['post_seal'] = {'status': 'NOT_RUN', 'reason': resume_hint}
                        results.append(e)
                        done.append(e)
                    why = 'interrupted before its launch' if interrupted else 'not launched: %s' % failed if failed else ''
                    for sl, s, _, _, prior in wave[len(rcs):]:        # the wave stopped before these
                        unlaunch(by_scenario[s], prior, why)
                    queue[:0] = [s for _, s, _, _, _ in wave[len(rcs):]]
                    stop_loops()
                    wave, started = [], False
                    # an episode whose cleanup is not known CLEAN ends the invocation: FAILED, recorded before any post-seal
                    unsafe = [e for e in done if e['unsafe_cleanup'] and e['outcome'] != 'INTERRUPTED']
                    if unsafe:
                        status, reason = 'FAILED', '; '.join('%s: %s' % (e['scenario'], e['reason']) for e in unsafe)
                    elif failed:
                        status, reason = 'FAILED', 'a child could not be started (%s); nothing more is launched' % failed
                    elif interrupted:                               # only the entries the interruption stopped
                        cut = [e for e in done if e['outcome'] == 'INTERRUPTED']
                        status, reason = 'INTERRUPTED', ('%s interrupted (exit %s); nothing more is launched' % (
                            ', '.join(e['scenario'] for e in cut), ', '.join(str(e['exit']) for e in cut)) if cut else
                            'interrupted after %s ended; nothing more is launched' % ', '.join(e['scenario'] for e in done))
                    if status:
                        camp.update(status=status, reason=reason)
                    _save_campaign(camp, cp['record'])
                    if interrupted or failed:
                        break
                    seal(done)
                left = list(queue)
            except KeyboardInterrupt as x:
                for sl, s, _, _, prior in (wave if not started else []):
                    unlaunch(by_scenario[s], prior, 'interrupted before its launch')
                if status != 'FAILED':
                    status, reason = 'INTERRUPTED', 'interrupted (%s) between episodes; nothing more is launched' % (
                        'signal %d' % x.signum if getattr(x, 'signum', None) else 'Ctrl-C')
                left = [s for s in scenarios if by_scenario[s]['outcome'] not in FINISHED]
            except Exception as x:        # noqa: BLE001 -- the record is finished (FAILED), whatever went wrong
                for sl, s, _, _, prior in (wave if not started else []):
                    unlaunch(by_scenario[s], prior, 'not launched: %s: %s' % (type(x).__name__, x))
                for e in camp['episodes']:
                    if e['outcome'] == 'RUNNING':                     # launched, and never examined: its cleanup is unknown
                        e.update(outcome='FAILED', unsafe_cleanup=True, reason='cleanup unknown: the runner failed after its launch')
                status, reason = 'FAILED', '%s: %s' % (type(x).__name__, x)
                left = [s for s in scenarios if by_scenario[s]['outcome'] not in FINISHED]
            finally:                                           # no live loop outlives the wave that started it
                stop_loops()
        for s in left:
            if by_scenario[s]['outcome'] == 'PENDING':
                by_scenario[s]['outcome'] = 'NOT_LAUNCHED'
        if status and left:
            for sl in slots:
                sl['ledger'].event('RUN_FACTORY_STOPPED', status=status, reason=reason, not_launched=left, campaign=cid)
        if not status:                                           # every scenario was launched: the worst outcome is the status
            status, reason = _campaign_status(camp['episodes'], plan_only, camp.get('post_seal_root'))
        ps = [e['post_seal'] for e in camp['episodes'] if e.get('post_seal')]
        camp.update(status=status, reason=reason, not_launched=left,
                    post_seal={st: sum(1 for p in ps if p.get('status') == st) for st in sorted({p.get('status') for p in ps})})
        camp['conformance'] = _campaign_conformance(camp['episodes'])          # shown, never a change of status
        if camp.get('post_seal_root') and not plan_only:     # the scorecards exist: the evaluator reassesses model authority
            camp['authority_evaluation'] = campaign_authority_evaluate(camp['post_seal_root'], run=authority_run)
            camp['model_agreement'] = campaign_model_agreement(camp['post_seal_dir'], run=agreement_run)   # shown, never a status
        watch = [f for f in hold_list(base_store).split(':') if f] + \
            [p for sl in slots for p in (home_paths(sl['home'])['stop'], store_mod.paths(sl['store'])['stop'])]
        _campaign_science(camp, cp['record'], bool(results) or resealed, not left and status != 'INTERRUPTED', watch, science_fn)
        _save_campaign(camp, cp['record'])
    first = slots[0]
    return {'schema': SCHEMA + '.execute', 'runner': FACTORY_RUNNER, 'store': first['store'], 'cluster': first['name'],
            'clusters': [sl['name'] for sl in slots], 'prom_port': int(first['prom_port']),
            'execution': 'PLAN_ONLY' if plan_only else 'BOUNDED', 'profile': profile or planner.DEFAULT_RUN_PROFILE, 'mode': mode,
            'approve_high': approve_high, 'prepared': first['prepared'] if len(slots) == 1 else {sl['name']: sl['prepared'] for sl in slots},
            'results': results, 'not_launched': left, 'status': status, 'reason': reason, 'records': os.path.join(first['store'], 'factory'),
            'world_fit': first['fit'], 'remediation': REMEDIATION, 'campaign_id': cid, 'campaign': cp['record'],
            'post_seal_dir': camp.get('post_seal_dir'), 'post_seal': camp['post_seal'], 'conformance': camp.get('conformance'),
            'resumed': bool(resume),
            'episode_science': camp.get('episode_science'), 'model_agreement': camp.get('model_agreement')}


def cluster_exists(slot, sh=None, lab_cls=None):
    """Whether the cluster of this slot was created and not torn down (its session and its ledger say so). Read-only."""
    rec, _ = latest_session(slot['home'], slot['name'])
    if not rec:
        return False
    try:
        state = (lab_cls or LocalLab)(slot['home'], rec, sh=sh).ledger.state() or {}
    except (OSError, ValueError, KeyError, TypeError, lab_env.LabRefused):
        return True                                      # unreadable: never assumed gone
    return bool(state.get('uid')) and not state.get('torn_down')


def _clusters_fit(slots, limits, capacity, sh_for=None, lab_cls=None):
    """Rule 5 for N clusters: the caps of every cluster that will run (these slots, each with its existing session's caps
    or the new ones) added up must fit what the container runtime has, less the memory reserve. A runtime that does not
    answer refuses here too."""
    cap = capacity()
    if not cap.get('ok'):
        raise LocalRefused('the container runtime does not answer (%s): the caps of %d clusters cannot be checked' % (
            cap.get('error'), len(slots)), EXIT_PREREQUISITE)
    cpus = mem = 0
    for sl in slots:
        rec, _ = latest_session(sl['home'], sl['name'])
        lim = (rec or {}).get('limits') if rec and cluster_exists(sl, sh=sh_for(sl) if sh_for else None, lab_cls=lab_cls) else None
        lim = lim or limits
        cpus += lim['cpus']
        mem += lim['memory_gib']
    need = (mem + MEMORY_HEADROOM_GIB) * GIB
    if cpus > cap['cpus'] or cap['memory_bytes'] < need:
        raise LocalRefused('%d clusters need %d CPUs and %d GiB (plus %d GiB reserve) together; the container runtime has %d CPUs '
                           'and %.1f GiB: run fewer clusters (--clusters), lower --cpus / --memory-gib, or give the runtime more' % (
                               len(slots), cpus, mem, MEMORY_HEADROOM_GIB, cap['cpus'], cap['memory_bytes'] / GIB), EXIT_REFUSED)
    return {'clusters': len(slots), 'cpus': cpus, 'memory_gib': mem, 'runtime': cap}


def up_clusters(base_home, n, build_home=None, ttl_h=SESSION_TTL_H, limits=None, observability=True, preload=True, sh_for=None,
                lab_cls=None, now=None, images=None, log=None, capacity=None, mode=REMEDIATION_MODE_AUTO):
    """`odys up --clusters n [--mode auto|observe]`: every slot (cluster_slots) up with the Factory topology, the build's
    runtime image and the execution caps, its session in `mode` (up), then the provider images loaded on its nodes. Refused before anything is created when the build of
    this checkout is missing (`odys setup`), when a registered cluster beyond n still exists (never deregistered: `odys
    down` first), or when the caps of all n clusters together do not fit the container runtime (_clusters_fit)."""
    from . import build_manifest, world_images
    log = log or (lambda m: print(m, file=sys.stderr))
    slots = cluster_slots(base_home, n)
    if mode not in REMEDIATION_MODES:
        raise LocalRefused('--mode is auto or observe (got %r)' % (mode,), 64)
    lim = resolve_limits(dict(limits or EXECUTION_LIMITS))
    extra = [sl for sl in registered_slots(base_home)[n:] if cluster_exists(sl, sh=sh_for(sl) if sh_for else None, lab_cls=lab_cls)]
    if extra:
        raise LocalRefused('cluster(s) %s still exist beyond --clusters %d: `odys down --cluster I` (or `odys down`) first, or ask '
                           'for --clusters %d' % (', '.join(sl['name'] for sl in extra), n, extra[-1]['index'] + 1), EXIT_REFUSED)
    try:
        man = build_manifest.load(build_manifest.paths(build_home)['manifest'])
    except build_manifest.BuildRefused as e:
        raise LocalRefused(str(e), EXIT_PREREQUISITE)
    digest = (man.get('runtime_image') or {}).get('image_id')
    if not DIGEST_RE.match(str(digest or '')):
        raise LocalRefused('the build manifest names no runtime image ID (`odys setup` builds it)', EXIT_PREREQUISITE)
    refs = sorted((images if images is not None else world_images.provider_images()).values())
    sh0 = sh_for(slots[0]) if sh_for else LocalSh(home_paths(slots[0]['home'])['kubeconfig'])
    fit = _clusters_fit(slots, lim, capacity or (lambda: runtime_capacity(sh0)), sh_for, lab_cls)
    _register(base_home, n)
    out = []
    for sl in slots:
        log('cluster %s (home %s, Prometheus port %d)' % (sl['name'], sl['home'], sl['prom_port']))
        r = up(sl['home'], sl['name'], dict(lim), ttl_h, observability, sh=sh_for(sl) if sh_for else None,
               now=now, lab_cls=lab_cls or LocalLab, topology=TOPOLOGY_FACTORY, runtime_image_digest=digest, mode=mode)
        if preload and r.get('status') == 'UP':
            try:
                r['provider_images'] = world_images.preload(sl['name'], refs, sh=sh_for(sl) if sh_for else None, log=log)
            except world_images.ImagesRefused as e:
                raise LocalRefused('provider images on %s: %s' % (sl['name'], e), EXIT_PREREQUISITE)
        out.append(dict(r, slot=sl))
    return {'schema': SCHEMA + '.up', 'clusters': out, 'capacity': fit,
            'status': 'UP' if all(r.get('status') == 'UP' for r in out) else 'NOT_VERIFIED'}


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
