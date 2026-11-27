"""FACTORY lab environment setup (odys.factory.v2.lab-env.v1): host check, scoped idempotent kind cluster lifecycle,
offline runtime image build, observability, verification and safe teardown, for ONE dedicated disposable lab host.

  cli.py setup host        [--store S]                                    read-only host check (kernel, CPU, memory, disk,
                                                                          PID namespace, inotify, Docker)
  cli.py setup scope-draft --store S --cluster NAME --image-digest D       UNFILLED infrastructure-scope draft (operator fills)
  cli.py setup plan        --store S --scope approved/SCOPE.json            read-only: what apply would do, and why / why not
  cli.py setup apply       --store S --scope approved/SCOPE.json [--host-inotify]
  cli.py setup verify      --store S --scope approved/SCOPE.json            read-only: context, UID, nodes, capacity, images
  cli.py setup teardown    --store S --scope approved/SCOPE.json            delete ONLY the ledger-managed lab cluster
  cli.py setup image-build --gomod DIR [--tag T]                            offline runtime image (Dockerfile.arena-runtime.offline)

Authority. Every change needs a human, read-only (0444) APPROVE_LAB_INFRA scope record under <store>/approved/ that names the
cluster, the pinned node image, the runtime image digest, the allowed actions and an expiry. A draft carries '<...>'
placeholders and never verifies. Nothing here is a fault, an experiment or a campaign; it never touches the guard ceilings.

Safety rules (enforced below):
- only a kind cluster whose context is kind-<name> and whose API server is on loopback is ever addressed; kubectl always
  gets an explicit --context; any other / unknown / production cluster is never modified;
- a cluster is CREATED only when absent (no kind cluster and no docker container carrying its kind label); an existing
  cluster is used only when this tool's ledger recorded its kube-system UID and the live UID matches; otherwise REFUSED;
- every step is idempotent (create / image load / tag / observability are skipped when already in place);
- every change and every privileged (sudo) operation is appended to <store>/infra/LAB-<name>.events.jsonl (hash chained);
- teardown refuses while an arena-ep-* experiment namespace exists, while the store WRITER.lock is held, or when the live
  UID is not the ledger's;
- inotify limits are only RAISED to the supported floor (never lowered), only when the scope allows host_inotify, and the
  result is re-read from /proc.
"""
import argparse
import fcntl
import hashlib
import json
import os
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import time

from . import common
from . import store as store_mod
from .release_proof import _unfilled

SCHEMA = common.schema('lab-env')
SCOPE_SCHEMA = common.schema('lab-infra-scope')
LEDGER_SCHEMA = common.schema('lab-infra-ledger')
SCOPE_DECISION = 'APPROVE_LAB_INFRA'
ACTIONS = ('host_inotify', 'create_cluster', 'load_image', 'observability', 'teardown')
REPO = os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..', '..'))
KIND_CONFIG_SRC = 'ops/factory/env/kind-arena-day9.yaml'
OBSERVABILITY_DIR = 'infra/arena-observability'
OBSERVABILITY_NS = 'arena-observability'
OFFLINE_DOCKERFILE = 'ops/factory/scripts/Dockerfile.arena-runtime.offline'
MODCACHE_MANIFEST = 'tools/day9/release/MODCACHE-MANIFEST.sha256'
RUNTIME_REPOSITORY = 'localhost/arena-runtime'
NAME_RE = re.compile(r'^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$')
DIGEST_RE = re.compile(r'^sha256:[0-9a-f]{64}$')
ISO_Z = re.compile(r'^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$')
EXPERIMENT_NS_RE = re.compile(r'^arena-ep-')
# Supported inotify floor (evidence-quality / capability justification, not an arbitrary number): a 3-node kind cluster
# plus per-episode log capture exhausts the Ubuntu default of 128 instances ("too many open files", see
# arena/internal/liveworld/episode_log_capture.go); the repo's nine-family authority proposal sets 1024 instances and
# >= 500000 watches (docs/day9/nf/D9_NINE_FAMILY_AUTHORITY_REV3.PROPOSED.json); 524288 is the kind-documented value.
INOTIFY_FLOOR = {'fs.inotify.max_user_instances': 1024, 'fs.inotify.max_user_watches': 524288}
SYSCTL_FILE = '/etc/sysctl.d/99-odys-factory-inotify.conf'


class LabRefused(RuntimeError):
    pass


# ---------------------------------------------------------------- command runner (injectable for offline tests)
class Sh:
    """Runs one argv (never a shell string). Returns (rc, stdout, stderr)."""

    def __init__(self, timeout_s=600):
        self.timeout_s = timeout_s

    def __call__(self, argv, timeout_s=None, input_text=None):
        try:
            p = subprocess.run(list(argv), capture_output=True, text=True, timeout=timeout_s or self.timeout_s, input=input_text)
            return p.returncode, p.stdout, p.stderr
        except FileNotFoundError as e:
            return 127, '', str(e)
        except subprocess.TimeoutExpired:
            return 124, '', 'timeout after %ss: %s' % (timeout_s or self.timeout_s, ' '.join(argv[:3]))


def _epoch(s):
    import calendar
    return calendar.timegm(time.strptime(s, '%Y-%m-%dT%H:%M:%SZ'))


def _read(path):
    try:
        with open(path) as f:
            return f.read()
    except OSError:
        return None


def _int(text):
    try:
        return int(str(text).strip())
    except (TypeError, ValueError):
        return None


# ---------------------------------------------------------------- host
def host_check(sh=None, workdir='.', proc='/proc'):
    """Read-only host facts and checks. Status per check: PASS | BELOW_FLOOR | FAIL | UNKNOWN."""
    sh = sh or Sh()
    checks = []

    def add(cid, status, detail, **data):
        checks.append(dict({'id': cid, 'status': status, 'detail': detail}, **data))

    u = os.uname()
    add('kernel', 'PASS' if u.sysname == 'Linux' else 'FAIL', '%s %s %s' % (u.sysname, u.release, u.machine),
        sysname=u.sysname, release=u.release, machine=u.machine)
    add('cpu', 'PASS' if (os.cpu_count() or 0) >= 1 else 'UNKNOWN', '%s logical CPUs' % os.cpu_count(), logical=os.cpu_count())
    mi = {}
    for line in (_read(os.path.join(proc, 'meminfo')) or '').splitlines():
        k, _, v = line.partition(':')
        if v.strip().endswith('kB'):
            mi[k] = int(v.split()[0]) * 1024
    add('memory', 'PASS' if mi.get('MemTotal') else 'UNKNOWN', '%.1f GiB total, %.1f GiB available' % (
        mi.get('MemTotal', 0) / 2 ** 30, mi.get('MemAvailable', 0) / 2 ** 30), total=mi.get('MemTotal'), available=mi.get('MemAvailable'))
    try:
        sv = os.statvfs(workdir)
        add('disk', 'PASS', '%.1f GiB free at %s' % (sv.f_bavail * sv.f_frsize / 2 ** 30, os.path.abspath(workdir)),
            free_bytes=sv.f_bavail * sv.f_frsize)
    except OSError as e:
        add('disk', 'UNKNOWN', str(e))
    try:
        mine = os.readlink(os.path.join(proc, 'self', 'ns', 'pid'))
    except OSError:
        mine = None
    try:
        init = os.readlink(os.path.join(proc, '1', 'ns', 'pid'))
    except OSError:
        rc, out, _ = sh(['sudo', '-n', 'readlink', os.path.join(proc, '1', 'ns', 'pid')], timeout_s=10)
        init = out.strip() if rc == 0 and out.strip() else None
    add('pid_namespace', 'PASS' if mine and mine == init else ('UNKNOWN' if not init else 'FAIL'),
        'self %s, init %s (the runner, guard, gate and kind must share the initial PID namespace)' % (mine, init or 'unreadable'),
        self_ns=mine, init_ns=init)
    for key, floor in sorted(INOTIFY_FLOOR.items()):
        cur = _int(_read(os.path.join(proc, 'sys', *key.split('.'))))
        add(key, 'UNKNOWN' if cur is None else ('PASS' if cur >= floor else 'BELOW_FLOOR'),
            'current %s, supported floor %s' % (cur, floor), current=cur, floor=floor)
    rc, out, err = sh(['docker', 'info', '--format', '{{.ServerVersion}} {{.CgroupVersion}}'], timeout_s=30)
    add('docker', 'PASS' if rc == 0 else 'FAIL', out.strip() if rc == 0 else (err.strip()[:200] or 'docker unavailable') + (
        ' (permission denied: add the user to the docker group and log in again)' if 'permission denied' in err else ''))
    bad = [c['id'] for c in checks if c['status'] in ('FAIL', 'BELOW_FLOOR')]
    return {'schema': SCHEMA + '.host', 'generated_at': common.utcnow(), 'checks': checks,
            'status': 'READY' if not bad else 'ACTION_NEEDED', 'action_needed': bad}


def apply_inotify(sh, ledger, proc='/proc'):
    """Raise (never lower) inotify limits to INOTIFY_FLOOR via sudo, persist them, re-read /proc. Privileged; recorded."""
    out = {}
    for key, floor in sorted(INOTIFY_FLOOR.items()):
        path = os.path.join(proc, 'sys', *key.split('.'))
        cur = _int(_read(path))
        if cur is not None and cur >= floor:
            out[key] = {'before': cur, 'after': cur, 'changed': False}
            continue
        argv = ['sudo', '-n', 'sysctl', '-w', '%s=%d' % (key, floor)]
        rc, _, err = sh(argv, timeout_s=30)
        ledger.event('PRIVILEGED', operation='sysctl', argv=argv, rc=rc, stderr=err.strip()[:300])
        after = _int(_read(path))
        out[key] = {'before': cur, 'after': after, 'changed': True, 'verified': after is not None and after >= floor}
        if rc != 0 or not out[key]['verified']:
            raise LabRefused('%s not raised (rc %s, now %s): %s' % (key, rc, after, err.strip()[:200]))
    if any(v['changed'] for v in out.values()):
        body = ''.join('%s = %d\n' % (k, max(INOTIFY_FLOOR[k], out[k]['after'] or 0)) for k in sorted(INOTIFY_FLOOR))
        argv = ['sudo', '-n', 'tee', SYSCTL_FILE]
        rc, _, err = sh(argv, timeout_s=30, input_text='# ODYS Factory V2 lab (lab_env.py): supported inotify floor\n' + body)
        ledger.event('PRIVILEGED', operation='persist_sysctl', argv=argv, rc=rc, file=SYSCTL_FILE, stderr=err.strip()[:300])
    ledger.event('HOST_INOTIFY', result=out)
    return out


# ---------------------------------------------------------------- scope (operator authority)
def node_image(repo=REPO):
    imgs = set(re.findall(r'^\s*image:\s*(\S+)\s*$', _read(os.path.join(repo, KIND_CONFIG_SRC)) or '', re.M))
    if len(imgs) != 1:
        raise LabRefused('%s must pin exactly one node image (found %s)' % (KIND_CONFIG_SRC, sorted(imgs)))
    return imgs.pop()


def kind_config(name, repo=REPO):
    """The pinned 3-node kind config of the repo with only the cluster name changed."""
    src = _read(os.path.join(repo, KIND_CONFIG_SRC))
    if not src or len(re.findall(r'^name: \S+$', src, re.M)) != 1:
        raise LabRefused('%s: expected exactly one top-level `name:`' % KIND_CONFIG_SRC)
    return re.sub(r'^name: \S+$', 'name: %s' % name, src, flags=re.M)


def scope_draft(cluster, image_digest, repo=REPO):
    if not NAME_RE.match(cluster or ''):
        raise LabRefused('cluster name %r must match %s' % (cluster, NAME_RE.pattern))
    return {'schema': SCOPE_SCHEMA, 'decision': SCOPE_DECISION, 'operator': '<your name>',
            'operator_is_human': '<replace with JSON true>', 'approved_at': '<YYYY-MM-DDTHH:MM:SSZ>',
            'expires_at': '<YYYY-MM-DDTHH:MM:SSZ>', 'disposable_host_acknowledged': '<replace with JSON true: this VM is a '
            'dedicated disposable lab host>',
            'cluster': {'name': cluster, 'context': 'kind-%s' % cluster, 'node_image': node_image(repo),
                        'kind_config_sha256': hashlib.sha256(kind_config(cluster, repo).encode()).hexdigest()},
            'runtime_image': {'repository': RUNTIME_REPOSITORY, 'digest': image_digest},
            'allowed_actions': ['<choose from %s>' % ', '.join(ACTIONS)]}


def scope_problems(scope, scope_path, store_root, now, repo=REPO):
    why = []
    ap, root = os.path.realpath(scope_path), os.path.realpath(os.path.join(store_root, 'approved'))
    if not ap.startswith(root + os.sep):
        why.append('the scope must be under %s' % root)
    try:
        st = os.lstat(scope_path)
        if not stat.S_ISREG(st.st_mode) or stat.S_IMODE(st.st_mode) & 0o222:
            why.append('the scope must be a read-only (0444) regular file')
    except OSError as e:
        return ['scope unreadable: %s' % e]
    if not isinstance(scope, dict):
        return why + ['the scope is not a JSON object']
    unf = _unfilled()(scope)
    if unf:
        why.append('the scope still carries draft placeholders: %s' % ', '.join(unf))
    if scope.get('schema') != SCOPE_SCHEMA or scope.get('decision') != SCOPE_DECISION:
        why.append('not a %s %s record' % (SCOPE_SCHEMA, SCOPE_DECISION))
    if scope.get('operator_is_human') is not True or not scope.get('operator'):
        why.append('a named human operator is required')
    if scope.get('disposable_host_acknowledged') is not True:
        why.append('the operator must acknowledge this host is a dedicated disposable lab host')
    try:
        if not _epoch(scope['approved_at']) <= now < _epoch(scope['expires_at']):
            why.append('outside the scope validity %s .. %s' % (scope['approved_at'], scope['expires_at']))
    except (KeyError, ValueError, TypeError):
        why.append('approved_at / expires_at must be YYYY-MM-DDTHH:MM:SSZ')
    c = scope.get('cluster') or {}
    name = c.get('name')
    if not NAME_RE.match(str(name or '')) or c.get('context') != 'kind-%s' % name:
        why.append('cluster.name must be a kind name and cluster.context exactly kind-<name>')
    else:
        try:
            if c.get('node_image') != node_image(repo):
                why.append('cluster.node_image is not the repo-pinned %s' % node_image(repo))
            if c.get('kind_config_sha256') != hashlib.sha256(kind_config(name, repo).encode()).hexdigest():
                why.append('cluster.kind_config_sha256 is not the pinned config for %s' % name)
        except LabRefused as e:
            why.append(str(e))
    ri = scope.get('runtime_image') or {}
    if ri.get('repository') != RUNTIME_REPOSITORY or not DIGEST_RE.match(str(ri.get('digest'))):
        why.append('runtime_image must be %s with a sha256 digest' % RUNTIME_REPOSITORY)
    acts = scope.get('allowed_actions')
    if not isinstance(acts, list) or not acts or any(a not in ACTIONS for a in acts):
        why.append('allowed_actions must be a non-empty subset of %s' % list(ACTIONS))
    return why


def load_scope(store_root, scope_rel, now=None):
    path = os.path.join(store_root, scope_rel)
    try:
        scope = common.read_json(path)
    except (OSError, ValueError) as e:
        raise LabRefused('scope %s unreadable: %s' % (path, e))
    why = scope_problems(scope, path, store_root, now if now is not None else time.time())
    if why:
        raise LabRefused('infrastructure scope not verified: %s' % '; '.join(why))
    return scope


# ---------------------------------------------------------------- ledger (record every change)
class Ledger:
    def __init__(self, store_root, name, clock=time.time):
        self.dir = os.path.join(os.path.abspath(store_root), 'infra')
        self.state_path = os.path.join(self.dir, 'LAB-%s.json' % name)
        self.events_path = os.path.join(self.dir, 'LAB-%s.events.jsonl' % name)
        self.name, self.clock = name, clock

    def state(self):
        return common.read_json(self.state_path) if os.path.isfile(self.state_path) else None

    def _last_hash(self):
        last = None
        for line in (_read(self.events_path) or '').splitlines():
            if line.strip():
                last = json.loads(line)['event_sha256']
        return last

    def event(self, kind, **data):
        os.makedirs(self.dir, mode=0o700, exist_ok=True)
        ev = dict(data, kind=kind, cluster=self.name, at=time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(self.clock())),
                  prev_sha256=self._last_hash())
        ev['event_sha256'] = common.sha256_obj(ev)
        with open(self.events_path, 'a') as f:
            f.write(json.dumps(ev, sort_keys=True) + '\n')
        return ev

    def chain_ok(self):
        prev = None
        for line in (_read(self.events_path) or '').splitlines():
            if not line.strip():
                continue
            ev = json.loads(line)
            body = {k: v for k, v in ev.items() if k != 'event_sha256'}
            if ev.get('prev_sha256') != prev or common.sha256_obj(body) != ev.get('event_sha256'):
                return False
            prev = ev['event_sha256']
        return True

    def save(self, **state):
        os.makedirs(self.dir, mode=0o700, exist_ok=True)
        rec = dict(self.state() or {}, **state)
        rec.update(schema=LEDGER_SCHEMA, cluster=self.name, updated_at=time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(self.clock())))
        tmp = self.state_path + '.tmp'
        with open(tmp, 'w') as f:
            json.dump(rec, f, indent=1, sort_keys=True)
        os.replace(tmp, self.state_path)
        return rec


# ---------------------------------------------------------------- cluster
class Lab:
    def __init__(self, store_root, scope, sh=None, kubectl='kubectl', repo=REPO, clock=time.time, proc='/proc'):
        self.store, self.scope, self.repo, self.clock, self.proc = os.path.abspath(store_root), scope, repo, clock, proc
        self.sh = sh or Sh()
        self.kubectl = kubectl
        self.name = scope['cluster']['name']
        self.context = scope['cluster']['context']
        self.ledger = Ledger(self.store, self.name, clock)

    def allowed(self, action):
        return action in (self.scope.get('allowed_actions') or [])

    def _k(self, *args, timeout_s=120):
        return self.sh([self.kubectl, '--context', self.context] + list(args), timeout_s=timeout_s)

    # ---- read-only observation
    def observe(self):
        o = {'docker': None, 'kind_clusters': None, 'labelled_containers': [], 'context_exists': False, 'server': None,
             'uid': None, 'nodes': [], 'ledger': self.ledger.state(), 'experiment_namespaces': []}
        rc, out, err = self.sh(['docker', 'info', '--format', '{{.ServerVersion}}'], timeout_s=30)
        o['docker'] = out.strip() if rc == 0 else None
        if rc != 0:
            o['docker_error'] = err.strip()[:200]
            return o
        rc, out, _ = self.sh(['kind', 'get', 'clusters'], timeout_s=60)
        o['kind_clusters'] = [x.strip() for x in out.splitlines() if x.strip() and 'No kind clusters' not in x] if rc == 0 else None
        rc, out, _ = self.sh(['docker', 'ps', '-a', '--filter', 'label=io.x-k8s.kind.cluster=%s' % self.name,
                              '--format', '{{.Names}}'], timeout_s=60)
        o['labelled_containers'] = sorted(x.strip() for x in out.splitlines() if x.strip()) if rc == 0 else None
        rc, out, _ = self.sh([self.kubectl, 'config', 'view', '-o', 'json'], timeout_s=30)
        try:
            cfg = json.loads(out) if rc == 0 else {}
        except ValueError:
            cfg = {}
        ctx = next((c for c in cfg.get('contexts') or [] if c.get('name') == self.context), None)
        if ctx:
            o['context_exists'] = True
            cl = next((c for c in cfg.get('clusters') or [] if c.get('name') == (ctx.get('context') or {}).get('cluster')), {})
            o['server'] = (cl.get('cluster') or {}).get('server')
        if self.name in (o['kind_clusters'] or []) and o['context_exists'] and self._loopback(o['server']):
            rc, out, _ = self._k('get', 'namespace', 'kube-system', '-o', 'jsonpath={.metadata.uid}', timeout_s=30)
            o['uid'] = out.strip() if rc == 0 and out.strip() else None
            rc, out, _ = self._k('get', 'nodes', '-o', 'json', timeout_s=30)
            try:
                for n in json.loads(out).get('items', []) if rc == 0 else []:
                    cond = {c['type']: c['status'] for c in n.get('status', {}).get('conditions', [])}
                    o['nodes'].append({'name': n['metadata']['name'], 'ready': cond.get('Ready') == 'True',
                                       'allocatable': n.get('status', {}).get('allocatable', {})})
            except (ValueError, KeyError):
                pass
            rc, out, _ = self._k('get', 'namespaces', '-o', 'jsonpath={.items[*].metadata.name}', timeout_s=30)
            o['experiment_namespaces'] = [x for x in out.split() if EXPERIMENT_NS_RE.match(x)] if rc == 0 else None
        return o

    @staticmethod
    def _loopback(server):
        return bool(re.match(r'^https://(127\.0\.0\.1|localhost|\[::1\]):\d+/?$', str(server or '')))

    def classify(self, o):
        """(state, reason). MANAGED / ABSENT / STALE_LEDGER may proceed; anything else is refused."""
        if o['docker'] is None:
            return 'DOCKER_UNAVAILABLE', o.get('docker_error') or 'docker unavailable'
        if o['kind_clusters'] is None or o['labelled_containers'] is None:
            return 'UNKNOWN', 'kind / docker listing failed'
        present = self.name in o['kind_clusters']
        led = o['ledger'] or {}
        if not present:
            if o['labelled_containers']:
                return 'ORPHAN_CONTAINERS', 'containers labelled for %s exist but kind does not list the cluster: %s' % (
                    self.name, o['labelled_containers'])
            return ('STALE_LEDGER', 'the ledger records a cluster that no longer exists') if led.get('uid') and not led.get(
                'torn_down') else ('ABSENT', 'no kind cluster %s' % self.name)
        if not o['context_exists'] or not self._loopback(o['server']):
            return 'UNKNOWN_CLUSTER', 'context %s missing or its API server %r is not loopback (never modified)' % (
                self.context, o['server'])
        if not led.get('uid') or led.get('torn_down'):
            return 'UNKNOWN_CLUSTER', 'kind cluster %s exists but this tool did not create it (no ledger): never modified' % self.name
        if o['uid'] != led['uid']:
            return 'UNKNOWN_CLUSTER', 'live kube-system UID %s is not the ledger\'s %s: never modified' % (o['uid'], led['uid'])
        return 'MANAGED', 'ledger-managed cluster %s (uid %s)' % (self.name, led['uid'])

    def node_images(self, nodes):
        ref = '%s@%s' % (RUNTIME_REPOSITORY, self.scope['runtime_image']['digest'])
        have = {}
        for n in nodes:
            rc, out, _ = self.sh(['docker', 'exec', n['name'], 'ctr', '-n', 'k8s.io', 'images', 'ls', '-q'], timeout_s=60)
            have[n['name']] = rc == 0 and ref in out.split()
        return ref, have

    def verify(self, o=None):
        o = o or self.observe()
        state, reason = self.classify(o)
        checks = [{'id': 'cluster_state', 'status': 'PASS' if state == 'MANAGED' else 'FAIL', 'detail': reason}]
        if state == 'MANAGED':
            want_nodes = len(re.findall(r'^\s*- role:', kind_config(self.name, self.repo), re.M))
            ready = [n for n in o['nodes'] if n['ready']]
            checks.append({'id': 'nodes', 'status': 'PASS' if len(ready) == want_nodes == len(o['nodes']) else 'FAIL',
                           'detail': '%d/%d Ready (config %d)' % (len(ready), len(o['nodes']), want_nodes)})
            cpu = sum(_cpu_milli(n['allocatable'].get('cpu')) for n in o['nodes'])
            mem = sum(_mem_bytes(n['allocatable'].get('memory')) for n in o['nodes'])
            checks.append({'id': 'capacity', 'status': 'PASS' if cpu > 0 and mem > 0 else 'FAIL',
                           'detail': 'allocatable %.1f CPU, %.1f GiB across %d nodes (shared host: the safety policy and '
                                     'admission bound what an episode may use)' % (cpu / 1000.0, mem / 2 ** 30, len(o['nodes'])),
                           'cpu_milli': cpu, 'memory_bytes': mem})
            ref, have = self.node_images(o['nodes'])
            checks.append({'id': 'runtime_image', 'status': 'PASS' if have and all(have.values()) else 'FAIL',
                           'detail': '%s on nodes: %s' % (ref, have)})
            rc, out, _ = self._k('-n', OBSERVABILITY_NS, 'get', 'deployments', '-o', 'json', timeout_s=30)
            try:
                deps = json.loads(out).get('items', []) if rc == 0 else []
            except ValueError:
                deps = []
            ok = bool(deps) and all((d.get('status') or {}).get('availableReplicas', 0) >= (d.get('spec') or {}).get('replicas', 1)
                                    for d in deps)
            checks.append({'id': 'observability', 'status': 'PASS' if ok else 'FAIL',
                           'detail': '%d deployments in %s, %s' % (len(deps), OBSERVABILITY_NS, 'all available' if ok else 'not ready')})
        checks.append({'id': 'ledger_chain', 'status': 'PASS' if self.ledger.chain_ok() else 'FAIL',
                       'detail': self.ledger.events_path})
        return {'schema': SCHEMA + '.verify', 'cluster': self.name, 'context': self.context, 'state': state, 'uid': o.get('uid'),
                'checks': checks, 'status': 'VERIFIED' if all(c['status'] == 'PASS' for c in checks) else 'NOT_VERIFIED',
                'generated_at': common.utcnow()}

    def plan(self, host_inotify=False):
        """Read-only: the steps apply would take (or refuse)."""
        o = self.observe()
        state, reason = self.classify(o)
        steps = []
        if host_inotify:
            hc = {c['id']: c for c in host_check(self.sh, self.store, self.proc)['checks']}
            below = [k for k in INOTIFY_FLOOR if hc.get(k, {}).get('status') == 'BELOW_FLOOR']
            steps.append({'step': 'host_inotify', 'do': bool(below), 'allowed': self.allowed('host_inotify'),
                          'detail': 'raise %s' % below if below else 'already at the floor'})
        if state in ('ABSENT', 'STALE_LEDGER'):
            steps.append({'step': 'create_cluster', 'do': True, 'allowed': self.allowed('create_cluster'), 'detail': reason})
        elif state == 'MANAGED':
            steps.append({'step': 'create_cluster', 'do': False, 'allowed': True, 'detail': reason})
        else:
            steps.append({'step': 'create_cluster', 'do': False, 'allowed': False, 'detail': 'REFUSED %s: %s' % (state, reason)})
        if state in ('ABSENT', 'STALE_LEDGER', 'MANAGED'):
            missing = None
            if state == 'MANAGED':
                _, have = self.node_images(o['nodes'])
                missing = [n for n, ok in have.items() if not ok]
            steps.append({'step': 'load_image', 'do': missing is None or bool(missing), 'allowed': self.allowed('load_image'),
                          'detail': 'all nodes' if missing is None else (missing or 'present on every node')})
            steps.append({'step': 'observability', 'do': True, 'allowed': self.allowed('observability'),
                          'detail': 'kubectl apply -k %s (idempotent) and wait for availability' % OBSERVABILITY_DIR})
        refused = [s for s in steps if s['do'] and not s['allowed']]
        return {'schema': SCHEMA + '.plan', 'cluster': self.name, 'state': state, 'reason': reason, 'steps': steps,
                'would_change': any(s['do'] for s in steps), 'refused': refused,
                'status': 'REFUSED' if state not in ('ABSENT', 'STALE_LEDGER', 'MANAGED') or refused else 'OK'}

    def apply(self, host_inotify=False):
        p = self.plan(host_inotify)
        if p['status'] != 'OK':
            raise LabRefused('setup refused: %s' % (p['reason'] if p['state'] not in ('ABSENT', 'STALE_LEDGER', 'MANAGED') else
                                                     'steps outside the scope: %s' % [s['step'] for s in p['refused']]))
        done = []
        for s in p['steps']:
            if not s['do']:
                continue
            if s['step'] == 'host_inotify':
                apply_inotify(self.sh, self.ledger, self.proc)
            elif s['step'] == 'create_cluster':
                self._create(p['state'])
            elif s['step'] == 'load_image':
                self._load_image()
            elif s['step'] == 'observability':
                self._observability()
            done.append(s['step'])
        v = self.verify()
        self.ledger.event('APPLY_DONE', steps=done, verify=v['status'])
        self.ledger.save(last_verify=v['status'])
        return {'schema': SCHEMA + '.apply', 'cluster': self.name, 'steps_done': done, 'verify': v}

    def _run_checked(self, kind, argv, timeout_s, **extra):
        rc, out, err = self.sh(argv, timeout_s=timeout_s)
        self.ledger.event(kind, argv=argv, rc=rc, stderr=err.strip()[-400:], **extra)
        if rc != 0:
            raise LabRefused('%s failed (rc %s): %s' % (' '.join(argv[:4]), rc, err.strip()[-300:]))
        return out

    def _create(self, state):
        if state == 'STALE_LEDGER':
            self.ledger.event('STALE_LEDGER_RETIRED', previous=self.ledger.state())
        cfg = kind_config(self.name, self.repo)
        os.makedirs(self.ledger.dir, mode=0o700, exist_ok=True)
        cfg_path = os.path.join(self.ledger.dir, 'kind-%s.yaml' % self.name)
        with open(cfg_path, 'w') as f:
            f.write(cfg)
        self._run_checked('CREATE_CLUSTER', ['kind', 'create', 'cluster', '--config', cfg_path, '--wait', '300s'], 900,
                          kind_config_sha256=hashlib.sha256(cfg.encode()).hexdigest())
        rc, out, _ = self._k('get', 'namespace', 'kube-system', '-o', 'jsonpath={.metadata.uid}', timeout_s=60)
        if rc != 0 or not out.strip():
            raise LabRefused('created %s but could not read its kube-system UID' % self.name)
        o = self.observe()
        if not self._loopback(o['server']):
            raise LabRefused('created %s but its API server %r is not loopback' % (self.name, o['server']))
        self.ledger.save(uid=out.strip(), context=self.context, server=o['server'], created_at=common.utcnow(), torn_down=False,
                         node_image=self.scope['cluster']['node_image'], kind_config=cfg_path)
        self.ledger.event('CLUSTER_RECORDED', uid=out.strip())

    def _load_image(self):
        digest = self.scope['runtime_image']['digest']
        rc, out, _ = self.sh(['docker', 'images', '--no-trunc', '--format', '{{.Repository}}:{{.Tag}} {{.ID}}',
                              RUNTIME_REPOSITORY], timeout_s=60)
        tags = [ln.split()[0] for ln in out.splitlines() if ln.strip().endswith(digest) and not ln.startswith('<none>')]
        if rc != 0 or not tags:
            raise LabRefused('no local %s image with ID %s (build it: cli.py setup image-build)' % (RUNTIME_REPOSITORY, digest))
        tag = sorted(tags)[0]
        o = self.observe()
        ref, have = self.node_images(o['nodes'])
        if not all(have.values()):
            self._run_checked('LOAD_IMAGE', ['kind', 'load', 'docker-image', '--name', self.name, tag], 900, image=tag, digest=digest)
            for n in o['nodes']:
                self._run_checked('TAG_IMAGE', ['docker', 'exec', n['name'], 'ctr', '-n', 'k8s.io', 'images', 'tag', '--force',
                                                tag, ref], 120, node=n['name'])
        _, have = self.node_images(o['nodes'])
        if not all(have.values()):
            raise LabRefused('runtime image %s missing on %s after load' % (ref, [n for n, ok in have.items() if not ok]))

    def _observability(self):
        self._run_checked('OBSERVABILITY_APPLY', [self.kubectl, '--context', self.context, 'apply', '-k',
                                                  os.path.join(self.repo, OBSERVABILITY_DIR)], 300)
        self._run_checked('OBSERVABILITY_WAIT', [self.kubectl, '--context', self.context, '-n', OBSERVABILITY_NS, 'wait',
                                                 '--for=condition=Available', 'deployment', '--all', '--timeout=300s'], 360)

    def teardown(self):
        if not self.allowed('teardown'):
            raise LabRefused('teardown is not in the scope allowed_actions')
        o = self.observe()
        state, reason = self.classify(o)
        if state == 'ABSENT':
            return {'schema': SCHEMA + '.teardown', 'cluster': self.name, 'status': 'ALREADY_ABSENT'}
        if state != 'MANAGED':
            raise LabRefused('teardown refused (%s): %s' % (state, reason))
        if o['experiment_namespaces']:
            raise LabRefused('teardown refused: experiment namespaces present %s (let cleanup finish)' % o['experiment_namespaces'])
        if o['experiment_namespaces'] is None:
            raise LabRefused('teardown refused: experiment namespaces could not be listed')
        if _lock_held(store_mod.paths(self.store)['writer_lock']):
            raise LabRefused('teardown refused: the store WRITER.lock is held (an experiment writer is active)')
        self._run_checked('DELETE_CLUSTER', ['kind', 'delete', 'cluster', '--name', self.name], 600, uid=o['uid'])
        after = self.observe()
        gone = self.name not in (after['kind_clusters'] or []) and not after['labelled_containers']
        self.ledger.save(torn_down=gone, torn_down_at=common.utcnow())
        self.ledger.event('TEARDOWN_VERIFIED' if gone else 'TEARDOWN_INCOMPLETE', remaining=after['labelled_containers'])
        if not gone:
            raise LabRefused('kind delete returned but %s remains: %s' % (self.name, after['labelled_containers']))
        return {'schema': SCHEMA + '.teardown', 'cluster': self.name, 'status': 'DELETED', 'uid': o['uid']}


def _lock_held(path):
    if not os.path.exists(path):
        return False
    fd = os.open(path, os.O_RDWR)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        fcntl.flock(fd, fcntl.LOCK_UN)
        return False
    except OSError:
        return True
    finally:
        os.close(fd)


def _cpu_milli(v):
    s = str(v or '0')
    try:
        return int(s[:-1]) if s.endswith('m') else int(float(s) * 1000)
    except ValueError:
        return 0


def _mem_bytes(v):
    m = re.match(r'^(\d+)(Ki|Mi|Gi|Ti|K|M|G|T)?$', str(v or '0'))
    if not m:
        return 0
    mult = {'Ki': 2 ** 10, 'Mi': 2 ** 20, 'Gi': 2 ** 30, 'Ti': 2 ** 40, 'K': 10 ** 3, 'M': 10 ** 6, 'G': 10 ** 9, 'T': 10 ** 12}
    return int(m.group(1)) * mult.get(m.group(2), 1)


# ---------------------------------------------------------------- runtime image (offline, D2/D3)
def image_build(gomod, sh=None, repo=REPO, tag=None):
    """Build localhost/arena-runtime offline from a clean `git archive` of HEAD and the manifest-verified module cache."""
    sh = sh or Sh()
    rc, out, _ = sh(['git', '-C', repo, 'status', '--porcelain', '--untracked-files=all'], timeout_s=60)
    if rc != 0 or out.strip():
        raise LabRefused('the source tree is not clean: an image is built only from a committed, clean revision')
    rc, rev, _ = sh(['git', '-C', repo, 'rev-parse', 'HEAD'], timeout_s=30)
    rev = rev.strip()
    if rc != 0 or not re.match(r'^[0-9a-f]{40}$', rev):
        raise LabRefused('cannot read HEAD')
    rc, out, err = sh(['bash', os.path.join(repo, 'tools/day9/release/modcache.sh'), 'verify', gomod], timeout_s=600)
    if rc != 0:
        raise LabRefused('module cache not verified: %s %s' % (out.strip(), err.strip()[:200]))
    tag = tag or '%s:%s' % (RUNTIME_REPOSITORY, rev[:12])
    ctx = tempfile.mkdtemp(prefix='odys-image-')
    try:
        arch = os.path.join(ctx, 'src.tar')
        rc, _, err = sh(['git', '-C', repo, 'archive', '--format=tar', '-o', arch, rev, 'arena/go.mod', 'arena/go.sum',
                         'arena/cmd', 'arena/internal', MODCACHE_MANIFEST], timeout_s=300)
        if rc != 0:
            raise LabRefused('git archive failed: %s' % err.strip()[:200])
        rc, _, err = sh(['tar', '-xf', arch, '-C', ctx], timeout_s=300)
        if rc != 0:
            raise LabRefused('extract failed: %s' % err.strip()[:200])
        build = os.path.join(ctx, 'arena')
        shutil.move(os.path.join(ctx, MODCACHE_MANIFEST), os.path.join(build, 'MODCACHE-MANIFEST.sha256'))
        shutil.copytree(gomod, os.path.join(build, 'gomod'), symlinks=True)
        rc, out, err = sh(['docker', 'build', '--network', 'none', '--build-arg', 'ARENA_REVISION=%s' % rev, '-f',
                           os.path.join(repo, OFFLINE_DOCKERFILE), '-t', tag, build], timeout_s=1800)
        if rc != 0:
            raise LabRefused('offline image build failed: %s' % (err or out).strip()[-600:])
        rc, out, _ = sh(['docker', 'image', 'inspect', tag, '-f',
                         '{{.Id}} {{index .Config.Labels "org.opencontainers.image.revision"}}'], timeout_s=60)
        iid, _, label = out.strip().partition(' ')
        if rc != 0 or not DIGEST_RE.match(iid) or label != rev:
            raise LabRefused('built image identity unexpected: %r' % out.strip())
        return {'schema': SCHEMA + '.image', 'tag': tag, 'image_id': iid, 'revision': rev, 'network': 'none',
                'dockerfile': OFFLINE_DOCKERFILE, 'reference': '%s@%s' % (RUNTIME_REPOSITORY, iid)}
    finally:
        for d, _, fs in os.walk(ctx):
            os.chmod(d, 0o700)
            for f in fs:
                try:
                    os.chmod(os.path.join(d, f), 0o600)
                except OSError:
                    pass
        shutil.rmtree(ctx, ignore_errors=True)


# ---------------------------------------------------------------- CLI
def main(argv=None):
    ap = argparse.ArgumentParser(prog='odys-factory setup')
    sub = ap.add_subparsers(dest='cmd', required=True)
    h = sub.add_parser('host', help='read-only host check')
    h.add_argument('--workdir', default='.')
    d = sub.add_parser('scope-draft', help='write an UNFILLED infrastructure-scope draft')
    d.add_argument('--cluster', default='odys-factory')
    d.add_argument('--image-digest', required=True)
    d.add_argument('--out', required=True)
    for n in ('plan', 'apply', 'verify', 'teardown'):
        p = sub.add_parser(n)
        p.add_argument('--store', required=True)
        p.add_argument('--scope', required=True, help='approved/<SCOPE>.json relative to --store (0444, human)')
        p.add_argument('--kubectl', default='kubectl')
        if n in ('plan', 'apply'):
            p.add_argument('--host-inotify', action='store_true', help='also raise inotify limits (scope: host_inotify)')
    ib = sub.add_parser('image-build', help='offline runtime image from the verified module cache')
    ib.add_argument('--gomod', required=True)
    ib.add_argument('--tag')
    a = ap.parse_args(argv)
    try:
        if a.cmd == 'host':
            r = host_check(workdir=a.workdir)
            print(json.dumps(r, indent=1, sort_keys=True))
            return 0 if r['status'] == 'READY' else 3
        if a.cmd == 'scope-draft':
            print(common.write_once(a.out, scope_draft(a.cluster, a.image_digest), mode=0o644))
            return 0
        if a.cmd == 'image-build':
            print(json.dumps(image_build(a.gomod, tag=a.tag), indent=1, sort_keys=True))
            return 0
        lab = Lab(a.store, load_scope(a.store, a.scope), kubectl=a.kubectl)
        if a.cmd == 'plan':
            r = lab.plan(a.host_inotify)
        elif a.cmd == 'apply':
            r = lab.apply(a.host_inotify)
        elif a.cmd == 'verify':
            r = lab.verify()
        else:
            r = lab.teardown()
        print(json.dumps(r, indent=1, sort_keys=True, default=str))
        ok = r.get('status') in ('OK', 'VERIFIED', 'DELETED', 'ALREADY_ABSENT') or (a.cmd == 'apply' and r['verify']['status'] == 'VERIFIED')
        return 0 if ok else 3
    except LabRefused as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3


if __name__ == '__main__':
    sys.exit(main())
