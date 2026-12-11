"""Tests of the LOCAL development environment (factory/local_env.py) on a simulated container runtime.

    python3 -I -B factory/tests/test_local_env.py

No Docker daemon, kind or cluster is touched: every external command goes to FakeHost, which keeps the state a real host
would (kind clusters, node containers and their caps, kubeconfig contexts, namespaces) and records each argv. What these
tests hold: `up` creates only its own named cluster, bounded, and refuses anything it does not own; a start that does not
finish deletes only a cluster that its own `kind create` reported as created, records a removal only when the cluster is
seen to be gone, revalidates the cluster before it records or removes it, holds a stop while `kind create` runs and
explains what it leaves; nothing is asked of the user; the session record is no approval; `run` (local_env.execute)
launches each scenario as one Factory child on the build of this checkout and the default policy, with no approval record,
and reads only its child's own record; `down` deletes only what the ledger proves this tool created; one writer at a time;
STOP holds.
"""
import base64
import contextlib
import hashlib
import io
import json
import os
import shlex
import signal
import stat
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from factory import common, lab_env, lifecycle, local_env as le  # noqa: E402
from factory.connector import executor as ex, schemas  # noqa: E402
from factory import factory_cli, safety_policy, store as store_mod  # noqa: E402
sys.path.insert(0, HERE)
import build_fixture as bf  # noqa: E402
from unittest import mock  # noqa: E402

GIB = 2 ** 30
NOW = 1_800_000_000


class FakeHost:
    """What docker, kind and kubectl would answer. `foreign` are kind clusters somebody else made."""

    def __init__(self, cpus=8, memory_gib=16, foreign=(), update_works=True, server='https://127.0.0.1:6443'):
        self.cpus, self.memory, self.update_works, self.server = cpus, memory_gib * GIB, update_works, server
        self.clusters = {n: {'uid': 'uid-foreign-' + n, 'id': 'ctr-foreign-' + n, 'caps': (0, 0), 'pods': 110, 'ns': ['kube-system']}
                         for n in foreign}
        self.calls, self.isolated, self.n = [], [], 0
        self.now, self.tokens = NOW, {}      # the API server's clock; the tokens it minted: token -> (cluster uid, subject, exp)

    def _mint(self, c, sa, ns, duration_s):
        sub = 'system:serviceaccount:%s:%s' % (ns, sa)
        seg = lambda o: base64.urlsafe_b64encode(json.dumps(o).encode()).decode().rstrip('=')  # noqa: E731
        tok = '%s.%s.sig%d' % (seg({'alg': 'RS256'}), seg({'sub': sub, 'iat': int(self.now), 'exp': int(self.now + duration_s)}),
                               len(self.tokens))
        self.tokens[tok] = (c['uid'], sub, self.now + duration_s)
        c.setdefault('minted', []).append(duration_s)
        return tok

    def _as_executor(self, a):
        """`kubectl --kubeconfig PATH --context CTX ...`: authenticated by the bearer token of that kubeconfig alone (a client
        certificate or a token this cluster did not mint, or one that expired, is Unauthorized)."""
        try:
            kc = json.loads(common.read_text(a[2]))
            ctx = next(x['context'] for x in kc['contexts'] if x['name'] == a[4])
            user = next(u['user'] for u in kc['users'] if u['name'] == ctx['user'])
            server = next(x['cluster']['server'] for x in kc['clusters'] if x['name'] == ctx['cluster'])
        except (OSError, ValueError, KeyError, StopIteration, TypeError):
            return 1, '', 'error: invalid kubeconfig'
        uid, sub, exp = self.tokens.get(user.get('token'), (None, None, 0))
        c = next((c for c in self.clusters.values() if c['uid'] == uid), None)
        if server != self.server or c is None or exp <= self.now:
            return 1, '', 'error: You must be logged in to the server (Unauthorized)'
        rest = a[5:]
        if rest[:2] == ['auth', 'whoami']:
            return 0, json.dumps({'status': {'userInfo': {'username': sub}}}), ''
        if rest[:2] == ['auth', 'can-i']:
            return self._can_i(c, rest[2:] + ['--as', sub])
        return 1, '', 'unexpected command: %s' % ' '.join(a)

    def __call__(self, argv, timeout_s=None, input_text=None, new_session=False):
        self.calls.append(list(argv))
        if new_session:
            self.isolated.append(list(argv))
        a = list(argv)
        if a[:2] == ['kubectl', '--kubeconfig'] and a[3:5] == ['--context', le.EXECUTOR_CONTEXT]:
            return self._as_executor(a)
        if a[:2] == ['docker', 'info']:
            return (0, '%d %d 29.0.0\n' % (self.cpus, self.memory), '') if 'NCPU' in a[-1] else (0, '29.0.0\n', '')
        if a[:3] == ['kind', 'get', 'clusters']:
            return 0, '\n'.join(sorted(self.clusters)) + '\n', ''
        if a[:3] == ['docker', 'ps', '-a']:
            name = a[4].split('=')[-1]
            return 0, ('%s-control-plane\n' % name) if name in self.clusters else '', ''
        if a[:3] == ['kubectl', 'config', 'view']:
            known = [n for n in self.clusters if not self.clusters[n].get('no_context')]
            return 0, json.dumps({'contexts': [{'name': 'kind-' + n, 'context': {'cluster': 'kind-' + n}} for n in known],
                                  'clusters': [{'name': 'kind-' + n, 'cluster': {'server': self.server}} for n in known]}), ''
        if a[:3] == ['kind', 'create', 'cluster']:
            cfg = common.read_text(a[a.index('--config') + 1])
            in_cfg = [ln.split()[1] for ln in cfg.splitlines() if ln.startswith('name: ')][0]
            name = a[a.index('--name') + 1] if '--name' in a else in_cfg
            if name != in_cfg:
                return 1, '', 'test double: --name %s and the config file (name %s) disagree' % (name, in_cfg)
            if name in self.clusters:
                return 1, '', 'node(s) already exist for a cluster with the name "%s"' % name
            self.n += 1
            pods = int([ln.split()[1] for ln in cfg.splitlines() if ln.strip().startswith('maxPods:')][0])
            self.clusters[name] = {'uid': '%08d-1111-4222-8333-444444444444' % self.n, 'id': 'ctr-%d' % self.n,
                                   'caps': (0, 0), 'pods': pods, 'ns': ['kube-system'], 'kubeconfig': a[a.index('--kubeconfig') + 1]}
            return 0, '', ''
        if a[:3] == ['kind', 'delete', 'cluster']:
            self.clusters.pop(a[a.index('--name') + 1], None)
            return 0, '', ''
        if a[:2] == ['docker', 'update']:
            c = self.clusters.get(a[-1][:-len('-control-plane')])
            if c is None:
                return 1, '', 'no such container'
            if self.update_works:
                c['caps'] = (int(float(a[a.index('--cpus') + 1]) * 1e9), int(a[a.index('--memory') + 1].rstrip('g')) * GIB)
            return 0, '', ''
        if a[:2] == ['docker', 'inspect']:
            c = self.clusters.get(a[-1][:-len('-control-plane')])
            if c is None:
                return 1, '', 'no such object'
            return (0, c['id'] + '\n', '') if '{{.Id}}' in a else (0, '%d %d\n' % c['caps'], '')
        if a[0] == 'kubectl' and a[1] == '--context':
            c = self.clusters.get(a[2][len('kind-'):])
            if c is None or c.get('no_context'):
                return 1, '', 'context not found'
            rest = a[3:]
            if rest[:2] == ['config', 'view']:            # the admin kubeconfig of kind: a client certificate (cluster-admin)
                return 0, json.dumps({'clusters': [{'name': a[2], 'cluster': {'server': self.server,
                                                                              'certificate-authority-data': 'Q0EtREFUQQ=='}}],
                                      'users': [{'name': a[2], 'user': {'client-certificate-data': 'Q0VSVA==',
                                                                         'client-key-data': 'S0VZ'}}],
                                      'contexts': [{'name': a[2], 'context': {'cluster': a[2], 'user': a[2]}}]}), ''
            if rest[:2] == ['get', 'serviceaccount']:
                ns = rest[rest.index('-n') + 1]
                return (0, 'serviceaccount/%s\n' % rest[2], '') if (ns, rest[2]) in c.get('sas', []) else \
                    (1, '', 'serviceaccounts "%s" not found' % rest[2])
            if rest[:2] == ['create', 'serviceaccount']:
                ns = rest[rest.index('-n') + 1]
                if ns not in c['ns']:
                    return 1, '', 'namespaces "%s" not found' % ns
                c.setdefault('sas', []).append((ns, rest[2]))
                return 0, '', ''
            if rest[:2] == ['create', 'token']:
                ns = rest[rest.index('-n') + 1]
                if (ns, rest[2]) not in c.get('sas', []):
                    return 1, '', 'serviceaccounts "%s" not found' % rest[2]
                return 0, self._mint(c, rest[2], ns, int(rest[rest.index('--duration') + 1].rstrip('s'))) + '\n', ''
            if rest[:3] == ['get', 'namespace', 'kube-system']:
                return 0, c['uid'], ''
            if rest[:2] == ['get', 'nodes']:
                return 0, json.dumps({'items': [{'metadata': {'name': a[2][len('kind-'):] + '-control-plane'},
                                                 'status': {'conditions': [{'type': 'Ready', 'status': 'True'}],
                                                            'allocatable': {'cpu': '8', 'memory': '16Gi', 'pods': str(c['pods'])}}}]}), ''
            if rest[:2] == ['get', 'namespaces']:
                return 0, ' '.join(c['ns']), ''
            if rest[:2] == ['get', 'namespace']:
                if rest[2] not in c['ns']:
                    return 1, '', 'namespaces "%s" not found' % rest[2]
                if rest[3:5] == ['-o', 'json']:
                    return 0, json.dumps({'metadata': {'name': rest[2], 'labels': c.get('ns_labels', {}).get(rest[2], {})}}), ''
                return 0, rest[2], ''
            if rest[:2] == ['get', 'pods']:
                return 0, json.dumps({'items': c.get('world_pods', {}).get(rest[rest.index('-n') + 1], [])}), ''
            if rest[:2] == ['create', 'namespace']:
                if rest[2] in c['ns']:
                    return 1, '', 'namespaces "%s" already exists' % rest[2]
                c['ns'].append(rest[2])
                return 0, '', ''
            if rest[:2] == ['apply', '-f']:
                return self._apply_rbac(c, common.read_text(rest[2]))
            if rest[:1] in (['delete'], ['get']) and len(rest) > 2 and rest[1] in RBAC_KINDS:
                kind, obj = RBAC_KINDS[rest[1]], rest[2]
                ns = rest[rest.index('-n') + 1] if '-n' in rest else None
                key = (kind, ns if kind in ('Role', 'RoleBinding') else None, obj)
                present = key in c.get('rbac_objects', {})
                if rest[0] == 'get':
                    return (0, '%s/%s\n' % (rest[1], obj), '') if present else \
                        (1, '', 'Error from server (NotFound): %ss "%s" not found' % (rest[1], obj))
                if not present:
                    return (0, '', '') if '--ignore-not-found' in rest else (1, '', 'Error from server (NotFound)')
                if key not in c.get('undeletable', ()):
                    rules = c['rbac_objects'].pop(key)
                    c['grants'] = [g for g in c.get('grants', []) if not any(g[1] is r for r in rules)]
                return 0, '%s "%s" deleted\n' % (rest[1], obj), ''
            if rest[:1] == ['apply']:
                c['ns'].append(lab_env.OBSERVABILITY_NS)
                return 0, '', ''
            if rest[:2] == ['auth', 'can-i']:
                return self._can_i(c, rest[2:])
            if 'wait' in rest:
                return 0, '', ''
            if rest[:2] == ['-n', lab_env.OBSERVABILITY_NS]:
                ok = lab_env.OBSERVABILITY_NS in c['ns']
                return 0, json.dumps({'items': [{'spec': {'replicas': 1}, 'status': {'availableReplicas': 1}}] if ok else []}), ''
        return 1, '', 'unexpected command: %s' % ' '.join(a)

    @staticmethod
    def _apply_rbac(c, text):
        """Record the RBAC rules a manifest grants to its subjects, read independently of the generator."""
        for doc in text.split('\n---\n'):
            lines = doc.splitlines()
            kind = next((ln.split(': ', 1)[1] for ln in lines if ln.startswith('kind: ')), None)
            ns = next((ln.split(': ', 1)[1] for ln in lines if ln.startswith('  namespace: ')), None)
            name = next((ln.split(': ', 1)[1] for ln in lines if ln.startswith('  name: ')), None)
            objs = c.setdefault('rbac_objects', {})
            if kind in ('ClusterRoleBinding', 'RoleBinding'):
                objs.setdefault((kind, ns if kind == 'RoleBinding' else None, name), [])
            if kind not in ('Role', 'ClusterRole'):
                continue
            old = objs.get((kind, ns if kind == 'Role' else None, name)) or []   # `kubectl apply` replaces a Role's rules
            c['grants'] = [g for g in c.get('grants', []) if not any(g[1] is r for r in old)]
            mine = objs[(kind, ns if kind == 'Role' else None, name)] = []
            rule = None
            for ln in lines:
                if ln.startswith('- apiGroups: '):
                    rule = {'names': None}
                    mine.append(rule)
                    c.setdefault('grants', []).append((ns if kind == 'Role' else None, rule))
                elif rule is not None and ln.startswith('  ') and ': [' in ln:
                    k, v = ln.strip().split(': ', 1)
                    rule[k] = json.loads(v)
            for _, r in c.get('grants', []):
                r['names'] = r.get('resourceNames')
        c.setdefault('rbac_applies', []).append(text)
        return 0, 'applied\n', ''

    @staticmethod
    def _can_i(c, args):
        """`auth can-i VERB RESOURCE[/NAME] [--subresource=S] [-n NS | --all-namespaces] [--as SUBJECT]`: without --as the caller
        is the cluster admin of a kind kubeconfig; with --as only the recorded grants (plus any `extra` ones) count."""
        verb, target, ns, sub, who = args[0], args[1], None, None, None
        i = 2
        while i < len(args):
            if args[i] == '-n':
                ns, i = args[i + 1], i + 2
            elif args[i] == '--as':
                who, i = args[i + 1], i + 2
            elif args[i].startswith('--subresource='):
                sub, i = args[i].split('=', 1)[1], i + 1
            else:
                i += 1
        if who is None:
            return 0, 'yes\n', ''
        res, _, name = target.partition('/')
        res = res + ('/' + sub if sub else '')
        for gns, r in c.get('grants', []) + c.get('extra', []):
            if gns is not None and gns != ns:
                continue
            if (res in r['resources'] or '*' in r['resources']) and (verb in r['verbs'] or '*' in r['verbs']) and \
                    (not r['names'] or (name and name in r['names'])):
                return 0, 'yes\n', ''
        return 1, 'no\n', ''

    def changes(self):
        """The commands that change the host."""
        return [c for c in self.calls if c[:3] in (['kind', 'create', 'cluster'], ['kind', 'delete', 'cluster']) or c[:2] == ['docker', 'update']
                or (c[0] == 'kubectl' and len(c) > 3 and c[3] in ('apply', 'create'))]   # kubectl --context CTX VERB


RBAC_KINDS = {'clusterrole': 'ClusterRole', 'clusterrolebinding': 'ClusterRoleBinding', 'role': 'Role', 'rolebinding': 'RoleBinding'}


def all_tools(_):
    return '/usr/bin/tool'


class Disk:
    def __init__(self, free_gib):
        self.f_bavail, self.f_frsize = int(free_gib * GIB), 1


FOREIGN = {'uid': 'uid-of-somebody-else', 'id': 'ctr-of-somebody-else', 'caps': (0, 0), 'pods': 110, 'ns': ['kube-system']}


class Outer(Exception):
    """SIGTERM or SIGHUP as the caller of `up` handles them in these tests: a test sees whether `up` handled one itself,
    and a signal never ends the test run."""


def _outer(signum, frame):
    raise Outer(signum)


def creating(a):
    return a[:3] == ['kind', 'create', 'cluster']


def deleting(a):
    return a[:3] == ['kind', 'delete', 'cluster']


def reading_uid(a):
    return a[0] == 'kubectl' and a[3:6] == ['get', 'namespace', 'kube-system']


def reading_node_id(a):
    return a[:2] == ['docker', 'inspect'] and '{{.Id}}' in a


def capping(a):
    return a[:2] == ['docker', 'update']


def asking_docker(a):
    return a[:2] == ['docker', 'info']


def appear(host, argv):
    """Somebody else creates the cluster (or replaces it) at this moment."""
    host.clusters['odys-local'] = dict(FOREIGN)


def send(*signals):
    """These signals arrive at this process just before the command runs, as from a terminal or `kill`."""
    def how(host, argv):
        for s in signals:
            os.kill(os.getpid(), s)
    return how


class Faulty(FakeHost):
    """A FakeHost with faults, each met once and in the order given: (at, how, done). `at` picks the command. `how` is what
    happens there: an exception to raise (KeyboardInterrupt is Ctrl-C), the exit status the command ends with, or a function
    called before the command runs as usual. `done` says whether the command took effect on the host before it was cut
    short or failed. What the faults stand for is assumed of the real tools, not verified here: a `kind create` that does
    not finish has made its node and not yet written its kubeconfig entry (kind writes that last; `done` 'whole' is the
    moment after), and a `kind delete` with `done` 'context' has removed the kubeconfig entry and left the node."""

    def __init__(self, *faults, **kw):
        super().__init__(**kw)
        self.faults = list(faults)

    def __call__(self, argv, timeout_s=None, input_text=None, new_session=False):
        a = list(argv)
        if not (self.faults and self.faults[0][0](a)):
            return super().__call__(argv, timeout_s, input_text, new_session)
        _, how, done = self.faults.pop(0)
        if not isinstance(how, (int, type)):
            how(self, a)
            return super().__call__(argv, timeout_s, input_text, new_session)
        if done and creating(a):
            before = set(self.clusters)
            super().__call__(argv, timeout_s, input_text, new_session)
            for n in set(self.clusters) - before:
                self.clusters[n]['no_context'] = done != 'whole'
        elif done == 'context':
            self.calls.append(a)
            self.clusters[a[a.index('--name') + 1]]['no_context'] = True
        elif done:
            super().__call__(argv, timeout_s, input_text, new_session)
        else:
            self.calls.append(a)
        if isinstance(how, int):
            return how, '', 'timeout after 900s: kind create cluster' if how == 124 else 'ERROR: it failed' if how else ''
        raise how


class LocalBase(unittest.TestCase):
    def setUp(self):
        self.d = os.path.realpath(tempfile.mkdtemp(prefix='odys-local-'))
        self.home = os.path.join(self.d, 'home')
        self.host = FakeHost()

    def tearDown(self):
        for r, ds, _ in os.walk(self.d):
            for x in ds:
                os.chmod(os.path.join(r, x), 0o700)
        shutil.rmtree(self.d)

    def events(self):
        return [json.loads(x) for x in common.read_text(os.path.join(self.home, 'infra', 'LAB-odys-local.events.jsonl')).splitlines()]

    def event_kinds(self):
        return [e['kind'] for e in self.events()]

    def up(self, **kw):
        kw.setdefault('sh', self.host)
        kw.setdefault('now', NOW)
        if isinstance(kw['sh'], FakeHost):
            kw['sh'].now = kw['now']
        kw.setdefault('which', all_tools)
        kw.setdefault('statvfs', lambda p: Disk(40))
        return le.up(self.home, **kw)

    def status(self):
        return le.status(self.home, sh=self.host, now=NOW + 5, which=all_tools)

    def ledger_state(self):
        return lab_env.Ledger(self.home, 'odys-local').state() or {}

    def delete_argv(self, name='odys-local'):
        """The command that removes the cluster: the one the tool runs itself, with the local kubeconfig."""
        return ['kind', 'delete', 'cluster', '--name', name, '--kubeconfig', os.path.join(self.home, 'kubeconfig')]

    @staticmethod
    def named_removal(text):
        """The removal command that a text names (in backticks), as a shell splits it; None when it names none."""
        i = text.find('`kind delete')
        return shlex.split(text[i + 1:text.index('`', i + 1)]) if i >= 0 else None

    @contextlib.contextmanager
    def outer_handlers(self):
        """SIGTERM and SIGHUP handled by the caller (they raise Outer), and the tool's stop message kept out of the test output."""
        prev = {s: signal.signal(s, _outer) for s in (signal.SIGTERM, signal.SIGHUP)}
        try:
            with mock.patch.object(sys, 'stderr', io.StringIO()):
                yield
        finally:
            for s, h in prev.items():
                signal.signal(s, h)


class LocalEnv(LocalBase):

    # ------------------------------------------------------------------------------------------- up
    def test_up_creates_one_bounded_cluster_of_its_own_and_asks_nothing(self):
        out = self.up()
        self.assertEqual(out['status'], 'UP', out)
        self.assertEqual(sorted(self.host.clusters), ['odys-local'])
        c = self.host.clusters['odys-local']
        self.assertEqual(c['caps'], (4 * 10 ** 9, 8 * GIB), 'CPU and memory of the node container are capped and read back')
        self.assertEqual(c['pods'], 60, 'the pod cap is in the kubelet configuration')
        self.assertEqual(c['kubeconfig'], os.path.join(self.home, 'kubeconfig'), 'kind writes the local kubeconfig, never ~/.kube/config')
        self.assertEqual({ch['id']: ch['status'] for ch in out['verify']['checks']},
                         {'cluster_state': 'PASS', 'nodes': 'PASS', 'resource_caps': 'PASS', 'pod_cap': 'PASS', 'observability': 'PASS', 'ledger_chain': 'PASS'})
        self.assertEqual((out['mode'], out['automatic_remediation']), ('auto', True))
        for call in self.host.calls:
            if call[0] == 'kubectl' and call[1:3] != ['config', 'view']:
                self.assertIn(call[1:3] if call[1] == '--context' else call[3:5],
                              (['--context', 'kind-odys-local'], ['--context', le.EXECUTOR_CONTEXT]),
                              'kubectl always gets the explicit local context, or the executor\'s own')
        kinds = self.event_kinds()
        self.assertEqual(kinds[:4], ['SESSION_ISSUED', 'CREATE_CLUSTER', 'CLUSTER_RECORDED', 'LIMITS_APPLY'])
        self.assertTrue(lab_env.Ledger(self.home, 'odys-local').chain_ok())

    def test_up_prepares_an_observe_only_connector_bound_to_the_local_cluster(self):
        from factory.connector import engine
        kubectl = os.path.join(self.d, 'kubectl')
        with open(kubectl, 'wb') as f:
            f.write(b'#!/bin/sh\n')
        host = self.host

        def kind_writes_kubeconfig(argv, **kw):
            r = host(argv, **kw)
            if argv[:3] == ['kind', 'create', 'cluster'] and r[0] == 0:
                with open(argv[argv.index('--kubeconfig') + 1], 'w') as f:
                    f.write('apiVersion: v1\nkind: Config\nclusters: []\n')
            return r
        kind_writes_kubeconfig.calls = host.calls
        out = self.up(sh=kind_writes_kubeconfig, which=lambda t: kubectl if t == 'kubectl' else '/usr/bin/tool')
        con = out['connector']
        self.assertEqual(con['config'], os.path.join(self.home, 'connector', 'config.json'))
        self.assertEqual(con['state_dir'], os.path.join(self.home, 'connector', 'state'))
        self.assertEqual(os.stat(con['config']).st_mode & 0o777, 0o600, 'operator-owned 0600: the only config the Engine accepts')
        self.assertEqual(os.stat(con['state_dir']).st_mode & 0o777, 0o700)
        cfg, problems, sha = engine.load_config_bound(con['config'])
        self.assertEqual(problems, [], 'the connector Engine accepts the generated config')
        self.assertEqual(sha, con['config_sha256'], 'the identity governance binds (ConnectorBinding.config_sha256)')
        self.assertNotIn('mode', cfg, 'the one mode switch is the remediation policy')
        self.assertNotIn('enabled', cfg['executor'])
        self.assertNotIn('approvals_dir', cfg, 'the approvals are under the one approvals root (approvals.default_root)')
        self.assertEqual(cfg['worlds_dir'], con['worlds_dir'])
        self.assertEqual(con['worlds_dir'], os.path.join(self.home, 'connector', 'worlds'))
        self.assertIn(con['mode'], ('auto', 'observe'))
        exe = cfg['executor']
        kc = os.path.join(self.home, 'connector', le.EXECUTOR_KUBECONFIG)
        self.assertEqual((exe['kubeconfig'], exe['context']), (kc, le.EXECUTOR_CONTEXT),
                         'the executor uses only its own kubeconfig: never the admin kubeconfig, ~/.kube/config or another context')
        self.assertEqual(engine.executor_binding_problems(exe), [], 'kubectl and kubeconfig are pinned by the sha256 of their bytes')
        self.assertEqual((con['executor_binding_problems'], con['executor_credentials_problems']), ([], []))
        self.assertEqual(os.stat(kc).st_mode & 0o777, 0o600)
        doc = common.read_json(kc)
        self.assertEqual(doc['clusters'], [{'name': 'odys-local', 'cluster': {'server': 'https://127.0.0.1:6443',
                                                                             'certificate-authority-data': 'Q0EtREFUQQ=='}}],
                         'the API server and the CA of the local cluster')
        [user] = doc['users']
        self.assertEqual(list(user['user']), ['token'], 'a bearer token only: no client certificate or key')
        self.assertNotIn('client-certificate', common.read_text(kc))
        self.assertEqual(ex.kubeconfig_identity_problems(common.read_text(kc).encode(), NOW), [])
        claims = ex.token_claims(user['user']['token'])
        self.assertEqual((claims['sub'], claims['exp'] - claims['iat']), (le.EXECUTOR_SUBJECT, le.EXECUTOR_TOKEN_TTL_S),
                         'a token of the executor ServiceAccount with a bounded lifetime')
        self.assertEqual(con['executor_identity'], le.EXECUTOR_SUBJECT)
        self.assertEqual(con['executor_token_expires_at'], schemas.iso(NOW + le.EXECUTOR_TOKEN_TTL_S))
        minted = [c for c in host.calls if c[3:5] == ['create', 'token']]
        self.assertEqual(minted, [['kubectl', '--context', 'kind-odys-local', 'create', 'token', le.RBAC_SA, '-n', le.RBAC_SA_NAMESPACE,
                                   '--duration', '%ds' % le.EXECUTOR_TOKEN_TTL_S]])
        ledger = common.read_text(os.path.join(self.home, 'infra', 'LAB-odys-local.events.jsonl'))
        self.assertNotIn(user['user']['token'], ledger, 'the token never reaches the ledger')
        self.assertIn('EXECUTOR_TOKEN_ISSUED', self.event_kinds())
        before = os.stat(con['config']).st_ino
        again = self.up(now=NOW + 60, sh=kind_writes_kubeconfig, which=lambda t: kubectl if t == 'kubectl' else '/usr/bin/tool')
        self.assertEqual(again['connector']['config_sha256'], sha, 'the same cluster and a token with time left give the same config')
        self.assertEqual(os.stat(con['config']).st_ino, before, 'an unchanged config is not rewritten')
        self.assertEqual(len([c for c in host.calls if c[3:5] == ['create', 'token']]), 1, 'the token is not minted again')

    def test_the_executor_token_is_renewed_before_it_expires_and_never_outlives_the_session(self):
        self.up()
        first = common.read_text(os.path.join(self.home, 'connector', le.EXECUTOR_KUBECONFIG))
        late = NOW + le.EXECUTOR_TOKEN_TTL_S - le.EXECUTOR_TOKEN_RENEW_S + 1        # less than the renewal margin left
        out = self.up(now=late)
        con = out['connector']
        self.assertEqual(con['executor_credentials_problems'], [])
        self.assertNotEqual(common.read_text(con['executor_kubeconfig']), first, 'a new token')
        self.assertEqual(con['executor_token_expires_at'], schemas.iso(NOW + 12 * 3600), 'never past the session expiry')
        self.assertEqual(self.host.clusters['odys-local']['minted'], [le.EXECUTOR_TOKEN_TTL_S, 12 * 3600 - (late - NOW)])
        self.assertEqual(self.host.clusters['odys-local']['sas'], [(le.RBAC_SA_NAMESPACE, le.RBAC_SA)], 'one ServiceAccount')

    def test_the_executor_refuses_the_admin_kubeconfig_of_the_local_cluster(self):
        # kind's admin kubeconfig authenticates with a client certificate (cluster-admin): never the executor's identity
        from factory.connector import engine
        self.up()
        admin = json.loads(self.host(['kubectl', '--context', 'kind-odys-local', 'config', 'view', '--raw', '--minify', '-o', 'json'])[1])
        raw = json.dumps(admin).encode()
        self.assertTrue([p for p in ex.kubeconfig_identity_problems(raw) if 'client-certificate-data' in p])
        cfg = common.read_json(os.path.join(self.home, 'connector', 'config.json'))
        exe = dict(cfg['executor'], kubeconfig=os.path.join(self.d, 'admin.json'), kubeconfig_sha256=hashlib.sha256(raw).hexdigest())
        with open(exe['kubeconfig'], 'wb') as f:
            f.write(raw)
        self.assertTrue([p for p in engine.executor_binding_problems(exe) if 'own bounded identity' in p])

    def test_the_connector_config_says_what_does_not_bind_when_the_credentials_cannot_be_issued(self):
        self.host.server = 'https://127.0.0.1:6443'
        real = self.host.__call__
        host = self.host

        def no_tokens(argv, **kw):
            return (1, '', 'error: tokens are disabled') if argv[3:5] == ['create', 'token'] else real(argv, **kw)
        no_tokens.calls = host.calls
        out = self.up(sh=no_tokens)                         # no token, and no kubectl exists
        con = out['connector']
        self.assertEqual((con['config_problems'], con['policy_problems']), ([], []))
        self.assertIn('tokens are disabled', ' '.join(con['executor_credentials_problems']))
        self.assertIsNone(con['executor_identity'])
        self.assertIn('executor.kubeconfig_sha256', con['executor_binding_problems'])
        self.assertIn('executor.kubectl_sha256', con['executor_binding_problems'])
        self.assertFalse(os.path.exists(con['executor_kubeconfig']))

    # ------------------------------------------------------------------------------------------- connector config: the store (INTERFACES §1)
    def connector_cfg(self):
        return common.read_json(os.path.join(self.home, 'connector', 'config.json'))

    def test_the_connector_config_names_the_cluster_store_and_the_intervention_audit(self):
        from factory.connector import engine
        store = os.path.join(self.d, 'store')
        out = self.up(env={'ODYS_FACTORY_STORE': store})
        cfg, problems, _ = engine.load_config_bound(out['connector']['config'])
        self.assertEqual(problems, [])
        self.assertEqual(cfg['principal'], 'odys-local', 'the live governance config uses the same principal')
        self.assertEqual(cfg['factory_store'], le.cluster_store(store, 'odys-local'))
        audit = os.path.join(self.home, 'connector', 'interventions')
        self.assertEqual(cfg['intervention_audit_dir'], audit)
        self.assertEqual(le.intervention_audit_dir(self.home), audit)
        self.assertEqual(os.stat(audit).st_mode & 0o777, 0o700)
        self.assertEqual((out['connector']['factory_store'], out['connector']['intervention_audit_dir']), (cfg['factory_store'], audit))

    def test_the_store_comes_from_the_one_resolution_of_the_entry_point(self):
        """ODYS_FACTORY_STORE, else $HOME/factory-store (the odys entry point's STORE); an empty value is unset."""
        home = os.path.join(self.d, 'user')
        self.assertEqual(le.factory_store_base({'ODYS_FACTORY_STORE': '/srv/s'}), '/srv/s')
        self.assertEqual(le.factory_store_base({'ODYS_FACTORY_STORE': '', 'HOME': home}), os.path.join(home, 'factory-store'))
        self.assertEqual(le.factory_store_base({'HOME': home}), os.path.join(home, 'factory-store'))
        self.up(env={'HOME': home})
        self.assertEqual(self.connector_cfg()['factory_store'], os.path.join(home, 'factory-store'))

    def test_live_lane_inputs_name_the_lane_root_and_the_intervention_audit_of_the_home(self):
        from factory import family_inputs as fi
        got = le.live_lane_inputs(self.home)
        self.assertEqual(got, {'brain_live_dir': os.path.join(self.home, 'live-lane'),
                               'intervention_audit_dir': os.path.join(self.home, 'connector', 'interventions')})
        self.assertEqual([fi.sealed_dir_problem(k, v) for k, v in got.items()], [None, None], 'sealable as they are')

    def test_another_cluster_names_its_own_store(self):
        store = os.path.join(self.d, 'store')
        con = le.connector_init(self.home, None, all_tools, {'ODYS_FACTORY_STORE': store}, NOW, name='odys-local-2')
        self.assertEqual(con['factory_store'], os.path.join(store, 'clusters', 'odys-local-2'))
        self.assertEqual(self.connector_cfg()['factory_store'], os.path.join(store, 'clusters', 'odys-local-2'))
        con = le.connector_init(self.home, None, all_tools, {}, NOW, name='odys-local-2', store=store)
        self.assertEqual(con['factory_store'], os.path.join(store, 'clusters', 'odys-local-2'), 'an explicit store wins')

    def test_world_rbac_rewrites_the_store_every_time(self):
        a, b = os.path.join(self.d, 'a'), os.path.join(self.d, 'b')
        self.up(env={'ODYS_FACTORY_STORE': a})
        self.assertEqual(self.connector_cfg()['factory_store'], a)
        self.world()
        out = self.rbac(env={'ODYS_FACTORY_STORE': b})
        self.assertEqual(out['status'], 'VERIFIED')
        self.assertEqual(self.connector_cfg()['factory_store'], b, 'derived on every connector_init, never only in up')
        self.assertEqual(out['connector']['factory_store'], b)

    # ------------------------------------------------------------------------------------------- per-world RBAC
    WORLD = 'arena-shop'
    PG_POD = 'orders-db-7c9f8d6b5-x2k4q'

    @staticmethod
    def pod(name, app, postgres=True, owned=True, phase='Running', user='arena', db='arena'):
        labels = {'app.kubernetes.io/name': app}
        if owned:
            labels.update({'arena.aiops/owned': 'true', 'app.kubernetes.io/managed-by': 'arena-ctl'})
        c = {'name': 'postgres' if postgres else 'app'}
        if postgres:
            c['env'] = [{'name': 'POSTGRES_USER', 'value': user}, {'name': 'POSTGRES_PASSWORD', 'value': 'x'},
                        {'name': 'POSTGRES_DB', 'value': db}]
        return {'metadata': {'name': name, 'labels': labels}, 'spec': {'containers': [c]}, 'status': {'phase': phase}}

    def world(self, ns=WORLD, pods=None, owned=True):
        """An ODYS world namespace on the local cluster (the arena ownership labels) with its pods (default: the app and its
        PostgreSQL, as arena/internal/worldgen renderPostgresDeployment makes it)."""
        c = self.host.clusters['odys-local']
        c['ns'].append(ns)
        c.setdefault('ns_labels', {})[ns] = {'arena.aiops/owned': 'true', 'app.kubernetes.io/managed-by': 'arena-ctl'} if owned else {}
        c.setdefault('world_pods', {})[ns] = [self.pod('checkout-5d8f-abcde', 'checkout', postgres=False),
                                              self.pod(self.PG_POD, 'orders-db')] if pods is None else pods
        return c

    def rbac(self, ns=WORLD, **kw):
        kw.setdefault('sh', self.host)
        kw.setdefault('now', NOW + 30)
        kw.setdefault('env', {})
        kw.setdefault('which', all_tools)
        self.host.now = kw['now']
        return le.world_rbac(self.home, ns, **kw)

    def test_world_rbac_grants_exec_on_exactly_the_world_postgres_pod(self):
        from factory.connector import engine, policy as pol
        self.up()
        c = self.world()
        doc = pol.load(None, {})
        before = len(self.host.calls)
        out = self.rbac()
        self.assertEqual(out['status'], 'VERIFIED', [x for x in out['checks'] if x['result'] != x['expect']])
        expected = pol.rbac_manifest(doc, self.WORLD, self.PG_POD, le.RBAC_SA_NAMESPACE, le.RBAC_SA)
        with open(out['manifest']) as f:
            self.assertEqual(f.read(), expected)
        self.assertEqual(os.stat(out['manifest']).st_mode & 0o777, 0o444)
        self.assertEqual(c['rbac_applies'], [expected])
        # the rule as the cluster recorded it (FakeHost parses the manifest independently of the generator)
        execs = [(ns, r) for ns, r in c['grants'] if 'pods/exec' in r['resources'] or 'pods' in r['resources']]
        self.assertEqual(sorted((ns, r['resources'][0], tuple(r['verbs']), tuple(r['names'])) for ns, r in execs),
                         [(self.WORLD, 'pods', ('get',), (self.PG_POD,)), (self.WORLD, 'pods/exec', ('create',), (self.PG_POD,))],
                         'pods/exec create and pods get, both bound to the PostgreSQL pod name, in the world namespace only')
        who = out['service_account']
        can = lambda *a: self.host._can_i(c, list(a) + ['--as', who])[1].strip()  # noqa: E731
        self.assertEqual(can('create', 'pods/' + self.PG_POD, '--subresource=exec', '-n', self.WORLD), 'yes')
        self.assertEqual(can('create', 'pods/checkout-5d8f-abcde', '--subresource=exec', '-n', self.WORLD), 'no')
        self.assertEqual(can('create', 'pods', '--subresource=exec', '-n', self.WORLD), 'no')
        self.assertEqual(can('create', 'pods/' + self.PG_POD, '--subresource=exec', '-n', 'arena-other'), 'no')
        self.assertEqual(can('delete', 'pods/' + self.PG_POD, '-n', self.WORLD), 'no')
        pos = [x for x in out['checks'] if x['expect'] == 'yes']
        self.assertEqual(len(pos), len(pol.can_i(doc, self.WORLD, self.PG_POD)), 'every generated permission is checked')
        negatives = [x['argv'] for x in out['checks'] if x['expect'] == 'no']
        self.assertEqual(negatives, [list(a) for a in pol.must_deny(self.WORLD)])
        for q in (['auth', 'can-i', 'create', 'pods/%s' % pol.NEGATIVE_POD, '--subresource=exec', '-n', self.WORLD],
                  ['auth', 'can-i', '*', '*', '--all-namespaces'], ['auth', 'can-i', 'list', 'secrets', '--all-namespaces'],
                  ['auth', 'can-i', 'create', 'pods', '--subresource=exec', '-n', 'kube-system']):
            self.assertIn(q, negatives, 'no exec into any other pod, no secrets, no cluster-admin')
        self.assertEqual(out['checks'][0], {'argv': ['auth', 'whoami'], 'expect': le.EXECUTOR_SUBJECT, 'result': le.EXECUTOR_SUBJECT},
                         'the API server authenticates the executor kubeconfig as the ServiceAccount')
        kc = os.path.join(self.home, 'connector', le.EXECUTOR_KUBECONFIG)
        self.assertEqual(out['executor_kubeconfig'], kc)
        self.assertEqual(len([call for call in self.host.calls[before:] if 'can-i' in call]), len(out['checks']) - 1)
        for call in self.host.calls[before:]:
            if call[0] != 'kubectl':
                continue
            if 'can-i' in call or 'whoami' in call:
                self.assertEqual(call[1:5], ['--kubeconfig', kc, '--context', le.EXECUTOR_CONTEXT],
                                 'asked AS the executor through its own kubeconfig, never as the admin kubeconfig')
                self.assertNotIn('--as', call, 'not impersonated by the admin')
            elif call[1:3] != ['config', 'view']:
                self.assertEqual(call[1:3], ['--context', 'kind-odys-local'], 'only the exact local context is addressed')
        rec = common.read_json(out['world_record'])
        self.assertEqual(rec, {'schema': engine.WORLD_SCHEMA, 'namespace': self.WORLD, 'manifest_sha256': out['manifest_sha256'],
                               'postgres': {'dependency': 'orders-db', 'pod': self.PG_POD, 'container': 'postgres', 'user': 'arena',
                                            'database': 'arena'}})
        self.assertEqual(engine.world_binding(os.path.join(self.home, 'connector', 'worlds'), self.WORLD), rec,
                         'the record the Engine reads for terminate_db_connections')
        self.assertEqual(self.event_kinds()[-1], 'RBAC_APPLIED')

    def test_world_rbac_fails_when_the_executor_kubeconfig_is_not_the_service_account(self):
        self.up()
        self.world()
        real = self.host._as_executor
        self.host._as_executor = lambda a: (0, json.dumps({'status': {'userInfo': {'username': 'kubernetes-admin'}}}), '') \
            if 'whoami' in a else real(a)
        with self.assertRaises(le.LocalRefused) as cm:
            self.rbac()
        self.assertIn("as 'kubernetes-admin'", str(cm.exception))
        self.assertFalse(os.path.exists(os.path.join(self.home, 'connector', 'worlds', self.WORLD + '.json')))
        self.assertNotIn('rbac_applies', self.host.clusters['odys-local'], 'nothing is applied for an identity that is not the executor')

    def test_world_rbac_twice_is_idempotent(self):
        self.up()
        self.world()
        first = self.rbac()
        ino = os.stat(first['manifest']).st_ino
        n = len(self.host.calls)
        second = self.rbac(now=NOW + 90)
        self.assertEqual(second['status'], 'VERIFIED')
        self.assertEqual((second['manifest'], second['manifest_sha256']), (first['manifest'], first['manifest_sha256']))
        self.assertEqual(os.stat(second['manifest']).st_ino, ino, 'the manifest is written once')
        self.assertFalse([c for c in self.host.calls[n:] if c[0] == 'kubectl' and c[3:4] == ['create']], 'the namespace is not created again')
        self.assertEqual(self.host.clusters['odys-local']['ns'].count(le.RBAC_SA_NAMESPACE), 1)

    def test_an_identity_with_more_than_the_world_rbac_fails_the_negative_checks_and_gets_no_world_record(self):
        from factory.connector import policy as pol
        self.up()
        c = self.world()
        c['extra'] = [(self.WORLD, {'resources': ['pods/exec'], 'verbs': ['create'], 'names': None})]   # exec into every pod
        out = self.rbac()
        self.assertEqual(out['status'], 'NOT_VERIFIED')
        self.assertEqual(sorted(x['argv'][3] for x in out['checks'] if x['result'] != x['expect']),
                         ['pods', 'pods/%s' % pol.NEGATIVE_POD])
        self.assertIsNone(out['world_record'])
        self.assertFalse(os.path.exists(os.path.join(self.home, 'connector', 'worlds', self.WORLD + '.json')),
                         'no world record: the Engine cannot terminate connections in an unverified world')
        self.assertEqual(self.event_kinds()[-1], 'RBAC_NOT_VERIFIED')

    def test_a_world_without_postgres_gets_no_pod_permission(self):
        self.up()
        c = self.world(pods=[self.pod('checkout-5d8f-abcde', 'checkout', postgres=False),
                             self.pod('foreign-db-0', 'foreign-db', owned=False),          # not ODYS-owned
                             self.pod('old-db-0', 'old-db', phase='Succeeded')])           # not running
        out = self.rbac()
        self.assertEqual((out['status'], out['postgres']), ('VERIFIED', None))
        self.assertFalse([r for _, r in c['grants'] if any(x.startswith('pods') for x in r['resources'])])
        self.assertIsNone(common.read_json(out['world_record'])['postgres'])
        with self.assertRaises(le.LocalRefused) as cm:
            self.rbac(postgres='orders-db')
        self.assertIn('no running ODYS-owned PostgreSQL', str(cm.exception))

    def test_several_postgres_pods_need_one_named(self):
        self.up()
        self.world(pods=[self.pod(self.PG_POD, 'orders-db'), self.pod('users-db-0', 'users-db', user='u1', db='users')])
        with self.assertRaises(le.LocalRefused) as cm:
            self.rbac()
        self.assertIn('several PostgreSQL pods', str(cm.exception))
        out = self.rbac(postgres='users-db')
        self.assertEqual(out['postgres'], {'dependency': 'users-db', 'pod': 'users-db-0', 'container': 'postgres', 'user': 'u1',
                                           'database': 'users'})

    def test_world_postgres_refuses_an_unusable_database_identity(self):
        with self.assertRaises(le.LocalRefused):
            le.world_postgres([self.pod('db-0', 'db', user='x; DROP')])
        self.assertEqual(le.world_postgres([self.pod('db-0', 'db', user='', db='')])['user'], 'postgres', 'the image default')

    def test_world_rbac_refuses_anything_but_an_owned_world_on_the_owned_cluster(self):
        with self.assertRaises(le.LocalRefused) as cm:                      # nothing created yet
            self.rbac()
        self.assertIn('no local cluster', str(cm.exception))
        self.assertEqual(self.host.calls, [])
        self.up()
        self.world()
        self.world('arena-foreign', owned=False)
        bad_policy = os.path.join(self.d, 'policy.json')
        with open(bad_policy, 'w') as f:
            json.dump({'schema': 'odys.remediation-policy.v1', 'mode': 'auto'}, f)
        n = len(self.host.calls)
        for ns, kw, why in (('shop', {}, 'world namespaces (arena-*) only'), ('kube-system', {}, 'world namespaces'),
                            (le.RBAC_SA_NAMESPACE, {}, 'world namespaces'), ('arena-absent', {}, 'does not exist'),
                            ('arena-foreign', {}, 'lacks the ownership label'),
                            (self.WORLD, {'policy_path': bad_policy}, 'not usable')):
            with self.assertRaises(le.LocalRefused, msg=ns) as cm:
                self.rbac(ns, **kw)
            self.assertIn(why, str(cm.exception))
        self.assertFalse([c for c in self.host.calls[n:] if c[0] == 'kubectl' and c[3:4] in (['apply'], ['create'])])
        self.host.clusters['odys-local']['uid'] = 'replaced-cluster'          # not the cluster the ledger recorded
        with self.assertRaises(le.LocalRefused) as cm:
            self.rbac()
        self.assertIn('UNKNOWN_CLUSTER', str(cm.exception))
        self.assertFalse([c for c in self.host.calls[n:] if 'apply' in c or 'create' in c], 'a mismatched target is never changed')

    def test_world_rbac_refuses_under_stop_and_with_an_expired_session(self):
        self.up()
        self.world()
        open(os.path.join(self.home, 'STOP'), 'w').close()
        with self.assertRaises(le.LocalRefused) as cm:
            self.rbac()
        self.assertIn('STOP', str(cm.exception))
        os.unlink(os.path.join(self.home, 'STOP'))
        with self.assertRaises(le.LocalRefused) as cm:
            self.rbac(now=NOW + 400 * 3600)
        self.assertIn('expired', str(cm.exception))

    # ------------------------------------------------------------------------------------------- per-world RBAC cleanup
    def rbac_objects(self, ns):
        c = self.host.clusters.get('odys-local') or {}
        return sorted(k for k in c.get('rbac_objects', {}) if k[1] == ns or k[2] == '%s-%s-ns-read' % (le.RBAC_SA, ns))

    def test_world_rbac_cleanup_deletes_the_world_rbac_by_name_and_verifies_it_gone(self):
        self.up()
        self.world()
        self.world('arena-other')
        self.assertEqual(self.rbac()['status'], 'VERIFIED')
        self.assertEqual(self.rbac('arena-other')['status'], 'VERIFIED')
        cr = '%s-%s-ns-read' % (le.RBAC_SA, self.WORLD)
        self.assertEqual(self.rbac_objects(self.WORLD), [('ClusterRole', None, cr), ('ClusterRoleBinding', None, cr),
                                                         ('Role', self.WORLD, le.RBAC_SA), ('RoleBinding', self.WORLD, le.RBAC_SA)])
        other = self.rbac_objects('arena-other')
        record = os.path.join(self.home, 'connector', 'worlds', self.WORLD + '.json')
        self.assertTrue(os.path.exists(record))
        n = len(self.host.calls)
        out = le.world_rbac_cleanup(self.home, self.WORLD, sh=self.host)
        self.assertEqual(out['status'], 'VERIFIED', out)
        self.assertEqual(self.rbac_objects(self.WORLD), [], 'the ClusterRole, ClusterRoleBinding, Role and RoleBinding are gone')
        self.assertEqual(self.rbac_objects('arena-other'), other, 'another world keeps its RBAC')
        self.assertFalse(os.path.exists(record), 'the Engine has no world record for a world torn down')
        self.assertTrue(os.path.exists(os.path.join(self.home, 'connector', 'worlds', 'arena-other.json')))
        c = self.host.clusters['odys-local']
        self.assertEqual(self.host._can_i(c, ['get', 'namespaces/' + self.WORLD, '--as', le.EXECUTOR_SUBJECT])[1].strip(), 'no')
        self.assertEqual(self.host._can_i(c, ['get', 'namespaces/arena-other', '--as', le.EXECUTOR_SUBJECT])[1].strip(), 'yes')
        deletes = [x[3:] for x in self.host.calls[n:] if x[0] == 'kubectl' and x[3:4] == ['delete']]
        self.assertEqual(deletes, [['delete', 'clusterrolebinding', cr, '--ignore-not-found'], ['delete', 'clusterrole', cr, '--ignore-not-found'],
                                   ['delete', 'rolebinding', le.RBAC_SA, '-n', self.WORLD, '--ignore-not-found'],
                                   ['delete', 'role', le.RBAC_SA, '-n', self.WORLD, '--ignore-not-found']],
                         'by exact name only, never by label or wildcard')
        for x in self.host.calls[n:]:
            if x[0] == 'kubectl' and x[1] != 'config':
                self.assertEqual(x[1:3], ['--context', 'kind-odys-local'])
        self.assertEqual(sorted(v['object'] for v in out['verified_gone']),
                         sorted(['clusterrolebinding/' + cr, 'clusterrole/' + cr, 'rolebinding/%s' % le.RBAC_SA, 'role/%s' % le.RBAC_SA]))
        self.assertEqual(self.event_kinds()[-1], 'RBAC_REMOVED')
        again = le.world_rbac_cleanup(self.home, self.WORLD, sh=self.host)
        self.assertEqual(again['status'], 'VERIFIED', 'idempotent: nothing left to delete is verified gone again')

    def test_world_rbac_cleanup_that_leaves_an_object_is_not_verified(self):
        self.up()
        self.world()
        self.rbac()
        cr = '%s-%s-ns-read' % (le.RBAC_SA, self.WORLD)
        self.host.clusters['odys-local']['undeletable'] = [('ClusterRole', None, cr)]
        out = le.world_rbac_cleanup(self.home, self.WORLD, sh=self.host)
        self.assertEqual(out['status'], 'NOT_VERIFIED')
        self.assertEqual(out['remaining'], ['clusterrole/' + cr])
        self.assertFalse(os.path.exists(os.path.join(self.home, 'connector', 'worlds', self.WORLD + '.json')),
                         'the world record is removed first: the Engine acts on no world being torn down')
        self.assertEqual(self.event_kinds()[-1], 'RBAC_REMOVAL_NOT_VERIFIED')
        del self.host.clusters['odys-local']['undeletable']
        self.assertEqual(le.world_rbac_cleanup(self.home, self.WORLD, sh=self.host)['status'], 'VERIFIED', 'and can be retried')

    def test_world_rbac_cleanup_runs_under_stop_and_after_the_session_expired_but_never_on_another_cluster(self):
        self.up()
        self.world()
        self.rbac()
        open(os.path.join(self.home, 'STOP'), 'w').close()
        self.host.now = NOW + 400 * 3600
        self.assertEqual(le.world_rbac_cleanup(self.home, self.WORLD, sh=self.host)['status'], 'VERIFIED',
                         'removing what this tool granted is always allowed, as `odys local down` is')
        self.world('arena-two')
        for ns in ('shop', 'kube-system', le.RBAC_SA_NAMESPACE, 'arena-*', 'arena-a b'):
            with self.assertRaises(le.LocalRefused, msg=ns):
                le.world_rbac_cleanup(self.home, ns, sh=self.host)
        n = len(self.host.calls)
        self.host.clusters['odys-local']['uid'] = 'replaced-cluster'
        with self.assertRaises(le.LocalRefused) as cm:
            le.world_rbac_cleanup(self.home, 'arena-two', sh=self.host)
        self.assertIn('UNKNOWN_CLUSTER', str(cm.exception))
        self.assertFalse([x for x in self.host.calls[n:] if 'delete' in x], 'a cluster that is not the ledger\'s is never changed')

    def test_world_rbac_cleanup_after_the_cluster_is_gone_is_verified_without_a_command(self):
        self.assertEqual(le.world_rbac_cleanup(self.home, self.WORLD, sh=self.host)['status'], 'VERIFIED', 'no cluster was made')
        self.assertEqual(self.host.calls, [])
        self.up()
        self.world()
        self.rbac()
        le.down(self.home, sh=self.host)
        n = len(self.host.calls)
        out = le.world_rbac_cleanup(self.home, self.WORLD, sh=self.host)
        self.assertEqual(out['status'], 'VERIFIED')
        self.assertIn('cluster', out['reason'])
        self.assertFalse([x for x in self.host.calls[n:] if 'delete' in x])
        self.assertFalse(os.path.exists(os.path.join(self.home, 'connector', 'worlds', self.WORLD + '.json')))

    def test_the_run_path_grants_a_world_its_rbac_after_creation_and_removes_it_at_teardown(self):
        self.up()
        self.world()
        self.host.now = NOW + 30
        env = {'ODYS_LOCAL_HOME': self.home}
        out = le.rbac_after_world_created(self.WORLD, env=env, sh=self.host, now=NOW + 30, which=all_tools)
        self.assertEqual((out['status'], out['namespace']), ('VERIFIED', self.WORLD))
        self.assertTrue(self.rbac_objects(self.WORLD))
        out = le.rbac_after_world_destroyed(self.WORLD, env=env, sh=self.host)
        self.assertEqual(out['status'], 'VERIFIED')
        self.assertEqual(self.rbac_objects(self.WORLD), [])

    # ---- the executor token and the live loop's connector binding (F06 ep-82baef0951ddfa52c1b3)
    def config_sha(self):
        return common.sha256_file(os.path.join(self.home, 'connector', 'config.json'))

    def minted(self):
        return list(self.host.clusters['odys-local']['minted'])

    def test_the_episode_rbac_step_never_renews_the_token_the_live_loop_bound(self):
        # F06: the token had 48 min left when the loop bound the connector config; the episode's RBAC step re-minted it
        # 3 min later (less than EXECUTOR_TOKEN_RENEW_S left), rewrote config.json, and governance refused every decision
        self.up()
        self.world()
        bound = self.config_sha()                       # what the live loop's governance.operator_binding read
        late = NOW + le.EXECUTOR_TOKEN_TTL_S - 48 * 60
        self.host.now = late
        # env None: the process environment `odys up` wrote the config with (the child inherits it)
        out = le.rbac_after_world_created(self.WORLD, home=self.home, sh=self.host, now=late, which=all_tools)
        self.assertEqual(out['status'], 'VERIFIED')
        self.assertEqual(self.minted(), [le.EXECUTOR_TOKEN_TTL_S], 'no token is minted inside an episode')
        self.assertEqual(self.config_sha(), bound, 'the connector config the loop bound is unchanged')
        # the operator command outside an episode still renews (the original rule)
        le.world_rbac(self.home, self.WORLD, sh=self.host, now=late, which=all_tools)
        self.assertEqual(len(self.minted()), 2)

    def test_an_unusable_token_inside_an_episode_is_refused_never_reminted(self):
        self.up()
        self.world()
        bound = self.config_sha()
        expired = NOW + le.EXECUTOR_TOKEN_TTL_S + 60    # the session (12 h) is still in force
        self.host.now = expired
        with self.assertRaisesRegex(le.LocalRefused, 'never renewed inside an episode'):
            le.rbac_after_world_created(self.WORLD, home=self.home, sh=self.host, now=expired, which=all_tools)
        self.assertEqual(self.minted(), [le.EXECUTOR_TOKEN_TTL_S])
        self.assertEqual(self.config_sha(), bound)

    def test_odys_run_renews_the_token_before_the_live_loop_binds_when_it_would_not_outlive_the_episode(self):
        self.up()
        self.world()
        first = self.config_sha()
        early = NOW + le.EXECUTOR_TOKEN_TTL_S - le.EXECUTOR_TOKEN_EPISODE_HORIZON_S - 60
        self.host.now = early
        con = le.executor_credentials_for_episode(self.home, now=early, sh=self.host, which=all_tools)
        self.assertEqual((self.minted(), con['config_sha256']), ([le.EXECUTOR_TOKEN_TTL_S], first), 'enough left: kept')
        loop_start = NOW + le.EXECUTOR_TOKEN_TTL_S - 48 * 60   # F06's loop start: 48 min left
        self.host.now = loop_start
        con = le.executor_credentials_for_episode(self.home, now=loop_start, sh=self.host, which=all_tools)
        self.assertEqual(len(self.minted()), 2, 'renewed before the loop binds')
        bound = self.config_sha()
        self.assertEqual(con['config_sha256'], bound)
        self.assertNotEqual(bound, first)
        self.assertGreater(schemas.parse_ts(con['executor_token_expires_at']) - loop_start, le.EXECUTOR_TOKEN_RENEW_S)
        rbac_at = loop_start + 171                       # the episode's RBAC step, 2 min 51 s later (F06)
        self.host.now = rbac_at
        out = le.rbac_after_world_created(self.WORLD, home=self.home, sh=self.host, now=rbac_at, which=all_tools)
        self.assertEqual(out['status'], 'VERIFIED')
        self.assertEqual((len(self.minted()), self.config_sha()), (2, bound), 'the binding the loop read stays in force')

    # ---- the episode's world (WorldRbac: arena_episode's supervision loop polls it, its cleanup tears it down)
    def watcher(self):
        t = [0.0]
        return le.WorldRbac(self.home, sh=self.host, clock=lambda: t[0], env={}, apply_kw={'now': NOW + 30, 'which': all_tools}), t

    def exec_pods(self, ns=WORLD):
        c = self.host.clusters['odys-local']
        return sorted(r['names'][0] for gns, r in c.get('grants', []) if gns == ns and 'pods/exec' in r['resources'])

    def test_the_episode_world_gets_its_rbac_once_it_exists_and_again_when_postgres_is_replaced(self):
        self.up()
        self.host.now = NOW + 30
        w, t = self.watcher()
        self.assertIsNone(w.poll(self.WORLD), 'no namespace yet: nothing is granted')
        self.assertFalse(self.rbac_objects(self.WORLD))
        self.world()
        t[0] = 1.0
        self.assertIsNone(w.poll(self.WORLD), 'within the poll interval nothing is read')
        t[0] = 20.0
        ev = w.poll(self.WORLD)
        self.assertEqual((ev['event'], ev['postgres_pod']), ('WORLD_RBAC_APPLIED', self.PG_POD))
        self.assertEqual(self.exec_pods(), [self.PG_POD], 'one verb on one pod: exec on exactly the running PostgreSQL pod')
        rec = common.read_json(os.path.join(self.home, 'connector', 'worlds', self.WORLD + '.json'))
        self.assertEqual(rec['postgres']['pod'], self.PG_POD)
        applies = len(self.host.clusters['odys-local']['rbac_applies'])
        t[0] = 40.0
        self.assertIsNone(w.poll(self.WORLD), 'the same pod: nothing is applied again')
        self.assertEqual(len(self.host.clusters['odys-local']['rbac_applies']), applies)
        # PostgreSQL runs as a Deployment: a restart replaces the pod, under a new name
        c = self.host.clusters['odys-local']
        c['world_pods'][self.WORLD] = [self.pod('checkout-5d8f-abcde', 'checkout', postgres=False),
                                       self.pod('orders-db-7c9f8d6b5-new01', 'orders-db', phase='Pending')]
        t[0] = 60.0
        ev = w.poll(self.WORLD)
        self.assertEqual((ev['event'], ev['postgres_pod']), ('WORLD_RBAC_APPLIED', None))
        self.assertEqual(self.exec_pods(), [], 'while no PostgreSQL pod runs, the Role names none: the old name is withdrawn')
        self.assertIsNone(common.read_json(os.path.join(self.home, 'connector', 'worlds', self.WORLD + '.json'))['postgres'])
        c['world_pods'][self.WORLD][1] = self.pod('orders-db-7c9f8d6b5-new01', 'orders-db')
        t[0] = 80.0
        ev = w.poll(self.WORLD)
        self.assertEqual((ev['event'], ev['postgres_pod']), ('WORLD_RBAC_APPLIED', 'orders-db-7c9f8d6b5-new01'))
        self.assertEqual(self.exec_pods(), ['orders-db-7c9f8d6b5-new01'], 're-applied for the replacement pod only')
        out = w.teardown(self.WORLD)
        self.assertEqual(out['status'], 'VERIFIED')
        self.assertEqual(self.rbac_objects(self.WORLD), [])
        self.assertFalse(os.path.exists(os.path.join(self.home, 'connector', 'worlds', self.WORLD + '.json')))

    def test_a_world_with_several_postgres_pods_gets_no_exec_and_a_failed_grant_is_retried(self):
        self.up()
        self.host.now = NOW + 30
        self.world(pods=[self.pod('a-db-1', 'a-db'), self.pod('b-db-1', 'b-db')])
        w, t = self.watcher()
        t[0] = 20.0
        ev = w.poll(self.WORLD)
        self.assertEqual((ev['event'], ev['postgres_pod']), ('WORLD_RBAC_APPLIED', None))
        self.assertEqual(self.exec_pods(), [], 'which PostgreSQL to terminate connections on is ambiguous: no exec at all')
        self.assertTrue(self.rbac_objects(self.WORLD), 'the policy\'s other actions are still granted')
        # a refused grant (STOP) is an event, never an exception in the supervision loop, and is retried
        w2, t2 = self.watcher()
        open(le.home_paths(self.home)['stop'], 'w').close()
        t2[0] = 20.0
        ev = w2.poll(self.WORLD)
        self.assertEqual(ev['event'], 'WORLD_RBAC_NOT_APPLIED')
        self.assertIn('STOP', ev['reason'])
        os.unlink(le.home_paths(self.home)['stop'])
        t2[0] = 40.0
        self.assertEqual(w2.poll(self.WORLD)['event'], 'WORLD_RBAC_APPLIED')

    def test_teardown_that_cannot_verify_says_so(self):
        self.up()
        self.host.now = NOW + 30
        self.world()
        w, t = self.watcher()
        t[0] = 20.0
        w.poll(self.WORLD)
        with le.Writer(self.home):              # another odys command holds the local writer lock throughout
            out = w.teardown(self.WORLD, attempts=2, wait_s=0)
        self.assertEqual(out['status'], 'NOT_VERIFIED')
        self.assertIn('another', out['reason'])
        self.assertTrue(self.rbac_objects(self.WORLD))
        self.assertEqual(w.teardown(self.WORLD)['status'], 'VERIFIED')

    def test_under_odys_run_the_episode_uses_the_writer_lock_execute_holds(self):
        """`odys run` (execute) holds <home>/LOCAL.lock around the Factory child, and the child's episode grants and removes the
        world RBAC: it must use that held writer (the inherited fd), not take the lock again, and only that writer."""
        self.up()
        self.host.now = NOW + 30
        self.world()
        with le.Writer(self.home) as held:      # as execute holds it while the child runs
            plain, t = self.watcher()
            t[0] = 20.0
            self.assertEqual(plain.poll(self.WORLD)['event'], 'WORLD_RBAC_NOT_APPLIED', 'taking the lock again is refused')
            t0 = [0.0]
            w = le.WorldRbac(self.home, sh=self.host, clock=lambda: t0[0], env={}, apply_kw={'now': NOW + 30, 'which': all_tools},
                             writer=le.inherited_writer(self.home, held.fd))
            t0[0] = 20.0
            ev = w.poll(self.WORLD)
            self.assertEqual((ev['event'], ev['postgres_pod']), ('WORLD_RBAC_APPLIED', self.PG_POD))
            self.assertEqual(w.teardown(self.WORLD, attempts=1)['status'], 'VERIFIED')
            self.assertEqual(self.rbac_objects(self.WORLD), [])
            with self.assertRaises(le.LocalRefused, msg='the inherited writer never releases the lock'):
                le.Writer(self.home).__enter__()
            other = os.path.join(self.d, 'other.lock')
            fd = os.open(other, os.O_RDWR | os.O_CREAT, 0o600)
            self.addCleanup(os.close, fd)
            for bad in (fd, 'x', None, 10 ** 6):
                with self.subTest(bad=bad), self.assertRaises(le.LocalRefused):
                    le.inherited_writer(self.home, bad)
            fd2 = os.open(le.home_paths(self.home)['lock'], os.O_RDWR)   # the same file, but not the held lock
            self.addCleanup(os.close, fd2)
            with self.assertRaises(le.LocalRefused):
                le.inherited_writer(self.home, fd2)

    def test_each_factory_child_inherits_exactly_its_own_cluster_writer_lock(self):
        """_launch_many hands every child the held writer lock of its own cluster (ODYS_LOCAL_WRITER_FD + pass_fds), in a
        single- and a two-cluster wave; a child gets no other cluster's lock, and a child started any other way none."""
        code = ('import fcntl, os, sys; fd = int(os.environ["%s"]); st = os.fstat(fd); fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB); '
                'other = int(sys.argv[2]) if len(sys.argv) > 2 else -1\n'
                'try:\n os.fstat(other); sys.exit(8)\nexcept OSError: pass\n'
                'sys.exit(0 if st.st_ino == int(sys.argv[1]) else 9)' % le.WRITER_FD_ENV)
        homes = [os.path.join(self.d, 'h%d' % i) for i in range(2)]
        for h in homes:
            os.makedirs(h, mode=0o700)
        with le.Writer(homes[0]) as a, le.Writer(homes[1]) as b:
            ino = [os.stat(le.home_paths(h)['lock']).st_ino for h in homes]
            env = [dict(os.environ, **{le.WRITER_FD_ENV: str(w.fd)}) for w in (a, b)]
            self.assertEqual(le._launch([sys.executable, '-I', '-c', code, str(ino[0])], env[0], self.d), 0, 'single cluster')
            self.assertEqual(le._launch_many([([sys.executable, '-I', '-c', code, str(ino[0]), str(b.fd)], env[0], self.d),
                                              ([sys.executable, '-I', '-c', code, str(ino[1]), str(a.fd)], env[1], self.d)]),
                             [0, 0], 'two clusters: each child holds its own lock and sees no other')
            other = subprocess.run([sys.executable, '-I', '-c', code, str(ino[0])], env=env[0], cwd=self.d)
            self.assertNotEqual(other.returncode, 0, 'a child started any other way does not get it')

    def test_up_twice_changes_nothing_the_second_time(self):
        self.up()
        before = len(self.host.changes())
        out = self.up(now=NOW + 60)
        self.assertEqual(out['status'], 'UP')
        self.assertFalse(out['session']['issued_now'], 'the session in force is used again')
        again = self.host.changes()[before:]
        self.assertEqual([c[:3] for c in again], [['kubectl', '--context', 'kind-odys-local']], 'only the idempotent observability apply')

    def test_a_cluster_of_that_name_that_odys_did_not_create_is_never_touched(self):
        self.host = FakeHost(foreign=['odys-local'])
        with self.assertRaises(le.LocalRefused) as cm:
            self.up()
        self.assertIn('UNKNOWN_CLUSTER', str(cm.exception))
        self.assertEqual(self.host.changes(), [])
        self.assertIn('odys-local', self.host.clusters)

    def test_another_cluster_is_never_addressed_and_no_other_name_can_be_given(self):
        self.host = FakeHost(foreign=['odys-factory', 'prod'])
        self.up()
        self.assertEqual(sorted(self.host.clusters), ['odys-factory', 'odys-local', 'prod'])
        for call in self.host.calls:
            self.assertNotIn('kind-odys-factory', call)
            self.assertNotIn('kind-prod', call)
        for bad in ('odys-factory', 'prod', 'kind', 'odys-local-', 'odys-local-UPPER', 'odys-local-waytoolongsuffix', '', 'odys-local/../x'):
            with self.subTest(bad), self.assertRaises(le.LocalRefused):
                self.up(name=bad)
            with self.subTest(bad + ' down'), self.assertRaises(le.LocalRefused):
                le.down(self.home, bad, sh=self.host)
        self.up(name='odys-local-b2')
        self.assertIn('odys-local-b2', self.host.clusters)

    def test_a_cluster_whose_uid_changed_is_not_ours_any_more(self):
        self.up()
        self.host.clusters['odys-local']['uid'] = 'uid-somebody-else'          # deleted and recreated outside this tool
        for f in (lambda: self.up(now=NOW + 5), lambda: le.down(self.home, sh=self.host)):
            before = len(self.host.changes())
            with self.assertRaises(le.LocalRefused) as cm:
                f()
            self.assertIn('never modified', str(cm.exception))
            self.assertEqual(len(self.host.changes()), before)

    def test_an_api_server_that_is_not_on_loopback_is_refused_and_the_cluster_removed_again(self):
        self.host = FakeHost(server='https://10.0.0.7:6443')
        with self.assertRaises(le.LocalRefused):
            self.up()
        self.assertEqual(self.host.clusters, {}, 'what this invocation created and could not own is deleted again')

    def test_caps_that_cannot_be_read_back_fail_the_start_and_leave_no_unbounded_cluster(self):
        self.host = FakeHost(update_works=False)
        with self.assertRaises(le.LocalRefused) as cm:
            self.up()
        self.assertIn('could not be read back', str(cm.exception))
        self.assertEqual(self.host.clusters, {})

    # ------------------------------------------------------------------------------------------- a start that does not finish
    def test_kind_is_told_the_name_of_the_cluster_to_create_and_only_kind_runs_in_its_own_session(self):
        self.up(name='odys-local-b2')
        self.assertEqual([c[c.index('--name') + 1] if '--name' in c else None for c in self.host.calls if creating(c)], ['odys-local-b2'],
                         'the name goes to kind itself, which by its help text takes --name before KIND_CLUSTER_NAME and the config file')
        self.assertEqual([c[:3] for c in self.host.isolated], [['kind', 'create', 'cluster']],
                         'kind create runs in its own session; every other command as before')

    def test_a_cluster_that_somebody_else_created_meanwhile_is_not_deleted_when_the_create_fails(self):
        self.host = Faulty((creating, appear, None))                           # after `up` has looked and before kind runs
        with self.assertRaises((le.LocalRefused, lab_env.LabRefused)) as cm:
            self.up()
        self.assertIn('already exist', str(cm.exception), 'kind refuses the name and creates nothing')
        self.assertEqual([c[:3] for c in self.host.changes()], [['kind', 'create', 'cluster']], 'this start created nothing, so it deletes nothing')
        self.assertEqual({n: c['uid'] for n, c in self.host.clusters.items()}, {'odys-local': 'uid-of-somebody-else'})
        self.assertNotIn('CREATE_ROLLED_BACK', self.event_kinds())
        self.assertFalse(self.ledger_state().get('torn_down'), 'and the ledger records no removal')
        self.assertIn('exists now', str(cm.exception), 'the refusal says that something of that name is there')
        reason = self.status()['cluster']['reason']
        self.assertIn('already exist', reason, 'afterwards the tool repeats what kind answered')
        self.assertIn('already existed means somebody else', reason, 'and does not present that cluster as its own leftover')

    def test_what_one_start_created_does_not_entitle_another_start(self):
        """A start deletes only after its own `kind create` returned 0: not when it was refused before kind ran, and not
        because an earlier start of the same object created (and removed) a cluster."""
        self.host = Faulty((capping, 1, False))
        le.ensure_home(self.home)
        session = le.new_session('odys-local', dict(le.DEFAULT_LIMITS), NOW)
        good = session['cluster']['kind_config_sha256']
        lab = le.LocalLab(self.home, session, sh=self.host)
        session['cluster']['kind_config_sha256'] = '0' * 64                    # the session records another configuration
        with self.assertRaises(le.LocalRefused) as cm:
            lab.apply()
        self.assertIn('kind configuration', str(cm.exception))
        self.assertEqual((self.host.changes(), self.ledger_state()), ([], {}), 'refused before kind ran: nothing deleted, nothing recorded')
        session['cluster']['kind_config_sha256'] = good
        with self.assertRaises(lab_env.LabRefused):
            lab.apply()                                                        # created, could not be bounded, removed again
        self.assertEqual((self.host.clusters, len([c for c in self.host.calls if deleting(c)])), ({}, 1))
        session['cluster']['kind_config_sha256'] = '0' * 64
        with self.assertRaises(le.LocalRefused):
            lab.apply()
        self.assertEqual(len([c for c in self.host.calls if deleting(c)]), 1, 'the earlier creation is no proof for this start')
        self.assertEqual(self.event_kinds()[-1], 'CREATE_ROLLED_BACK', 'and it records nothing about a removal of its own')

    def test_an_interruption_after_kind_created_the_cluster_removes_it_again(self):
        """kind returned 0 for a name that did not exist, so the cluster is the one this start made: Ctrl-C or SIGTERM before
        it is recorded, or before its caps are in force, removes it again and records that, and the next start finds nothing
        in its way."""
        cases = (('Ctrl-C before the cluster is recorded', reading_uid, KeyboardInterrupt, KeyboardInterrupt),
                 ('SIGTERM before the cluster is recorded', reading_uid, send(signal.SIGTERM), lifecycle.Terminated),
                 ('Ctrl-C before its caps are in force', capping, KeyboardInterrupt, KeyboardInterrupt))
        for i, (when, at, how, error) in enumerate(cases):
            with self.subTest(when), self.outer_handlers():
                self.home, self.host = os.path.join(self.d, 'home-%d' % i), Faulty((at, how, False))
                with self.assertRaises(BaseException) as cm:
                    self.up()
                self.assertIsInstance(cm.exception, error, 'SIGTERM ends the start as Ctrl-C does')
                self.assertEqual(self.host.clusters, {}, 'no unbounded cluster is left behind')
                self.assertEqual(self.event_kinds()[-1], 'CREATE_ROLLED_BACK')
                self.assertIs(self.ledger_state().get('torn_down'), True, 'the removal that was seen is recorded')
                self.assertEqual(self.status()['status'], 'ABSENT')
                self.assertEqual(le.down(self.home, sh=self.host)['status'], 'ALREADY_ABSENT')
                self.assertEqual(self.up(now=NOW + 60)['status'], 'UP')
                self.assertEqual(self.host.clusters['odys-local']['caps'], (4 * 10 ** 9, 8 * GIB))

    def test_a_signal_just_after_kind_returned_still_removes_what_it_created(self):
        self.assertTrue(hasattr(le, 'HoldSignals'), 'kind create runs with stops held')
        real, fired = le.HoldSignals.__exit__, []

        def exit_then_ctrl_c(hold, *exc):
            real(hold, *exc)
            if not fired:                                                      # the first hold to end is the one around kind create
                fired.append(1)
                os.kill(os.getpid(), signal.SIGINT)
            return False

        with mock.patch.object(le.HoldSignals, '__exit__', exit_then_ctrl_c), self.assertRaises(KeyboardInterrupt):
            self.up()
        self.assertEqual((self.host.clusters, self.event_kinds()[-1]), ({}, 'CREATE_ROLLED_BACK'))

    def test_the_removal_takes_only_the_cluster_that_this_start_created(self):
        self.host = Faulty()
        self.up()                                                              # odys-local is up, and stays
        self.host.faults.append((capping, KeyboardInterrupt, False))
        with self.assertRaises(KeyboardInterrupt):
            self.up(name='odys-local-b2')
        self.assertEqual([c[3:5] for c in self.host.calls if deleting(c)], [['--name', 'odys-local-b2']])
        self.assertEqual(sorted(self.host.clusters), ['odys-local'])
        self.assertEqual(self.status()['status'], 'MANAGED')

    def test_a_cluster_that_was_replaced_after_kind_created_it_is_neither_recorded_nor_deleted(self):
        """rc 0 from `kind create` shows which cluster this start made; it does not cover a cluster of the same name that
        replaces it afterwards. The node container kind made is checked again before the cluster is recorded or removed."""
        def replaced_then_ctrl_c(host, argv):
            appear(host, argv)
            raise KeyboardInterrupt

        cases = (('replaced, then Ctrl-C before it is recorded', (reading_uid, replaced_then_ctrl_c, None), KeyboardInterrupt),
                 ('replaced before it is recorded', (reading_uid, appear, None), le.LocalRefused),
                 ('which node kind made could not be read', [(reading_node_id, 1, False)] * 3, le.LocalRefused))
        for i, (what, faults, error) in enumerate(cases):
            with self.subTest(what):
                self.home, self.host = os.path.join(self.d, 'home-%d' % i), Faulty(*(faults if isinstance(faults, list) else [faults]))
                with self.assertRaises(BaseException) as cm:
                    self.up()
                self.assertIsInstance(cm.exception, error)
                self.assertEqual([c[:3] for c in self.host.changes()], [['kind', 'create', 'cluster']],
                                 'nothing is recorded, capped or deleted for a cluster this start cannot show to be its own')
                self.assertIsNone(self.ledger_state().get('uid'))
                self.assertEqual(self.event_kinds()[-1], 'CREATE_ROLLBACK_REFUSED')
                told = str(cm.exception) + ' '.join(getattr(cm.exception, '__notes__', []))
                self.assertIn('left alone', told)
                reason = self.status()['cluster']['reason']
                self.assertIn('not the one this start created', reason)
                self.assertEqual(self.named_removal(reason), self.delete_argv())
                self.assertEqual(self.host.clusters['odys-local']['caps'], (0, 0), 'and no cap was applied to it')

    def test_a_stop_while_kind_is_creating_lets_kind_end_then_removes_what_it_reported_as_created(self):
        """Ctrl-C, SIGTERM or SIGHUP while `kind create` runs: kind runs on (in its own session, so a terminal's Ctrl-C does
        not reach it), the tool says it will stop once kind has ended, and when kind has returned 0 the cluster it made is
        removed again and the removal recorded; then the stop takes effect. Also when stderr cannot be written."""
        closed = io.StringIO()
        closed.close()
        cases = (('SIGINT', signal.SIGINT, KeyboardInterrupt, io.StringIO()), ('SIGTERM', signal.SIGTERM, lifecycle.Terminated, io.StringIO()),
                 ('SIGHUP', signal.SIGHUP, lifecycle.Terminated, io.StringIO()), ('SIGINT, stderr closed', signal.SIGINT, KeyboardInterrupt, closed))
        for i, (what, sig, error, err) in enumerate(cases):
            with self.subTest(what), self.outer_handlers(), mock.patch.object(sys, 'stderr', err):
                self.home, self.host = os.path.join(self.d, 'home-%d' % i), Faulty((creating, send(sig), None))
                with self.assertRaises(BaseException) as cm:
                    self.up()
                self.assertIsInstance(cm.exception, error)
                self.assertEqual(self.host.clusters, {}, 'what kind reported as created is removed again')
                self.assertEqual(self.event_kinds()[-2:], ['CREATE_CLUSTER', 'CREATE_ROLLED_BACK'])
                self.assertEqual([c[:3] for c in self.host.isolated], [['kind', 'create', 'cluster'], ['kind', 'delete', 'cluster']])
                if not err.closed:
                    self.assertIn('press Ctrl-C again to stop at once', err.getvalue())
                self.assertIs(signal.getsignal(signal.SIGINT), signal.default_int_handler, 'the handlers are put back')
                self.assertIs(signal.getsignal(signal.SIGTERM), _outer)
                self.assertEqual(self.up(now=NOW + 60)['status'], 'UP')

    def test_a_ctrl_c_while_a_hold_puts_the_handlers_back_leaves_none_of_its_own_in_place(self):
        self.assertTrue(hasattr(le, 'HoldSignals'), 'kind create and kind delete run with stops held')
        real, fired = signal.signal, []

        def setting(s, h):                                                     # Ctrl-C arrives as SIGINT's handler is put back
            prev = real(s, h)
            if s == signal.SIGINT and h is signal.default_int_handler and not fired:
                fired.append(1)
                os.kill(os.getpid(), signal.SIGINT)
            return prev

        with self.outer_handlers():
            with mock.patch.object(signal, 'signal', setting), self.assertRaises(KeyboardInterrupt):
                with le.HoldSignals('a command'):
                    pass
            self.assertEqual((signal.getsignal(signal.SIGTERM), signal.getsignal(signal.SIGHUP)), (_outer, _outer))

    def test_a_hangup_the_caller_ignores_stays_ignored(self):
        prev = signal.signal(signal.SIGHUP, signal.SIG_IGN)                    # nohup odys local up
        try:
            self.host = Faulty((creating, send(signal.SIGHUP), None))
            self.assertEqual(self.up()['status'], 'UP')
            self.assertIs(signal.getsignal(signal.SIGHUP), signal.SIG_IGN)
        finally:
            signal.signal(signal.SIGHUP, prev)

    def test_a_stop_at_once_while_kind_is_creating_deletes_nothing_and_the_leftover_is_explained(self):
        """A second Ctrl-C (or a kill) while kind runs: kind is stopped after it made its node and before it returned.
        Whether that node is this start's cannot be shown (kind never said so), so nothing is deleted. The tool then says
        what happened and what removes the cluster, instead of calling it somebody else's, and works again once it is gone.
        The local home has a space in its path: the named command is quoted as a shell needs it."""
        for i, done in enumerate((True, 'whole')):                             # kind had not yet written its kubeconfig entry, or just had
            with self.subTest(kubeconfig_entry=done == 'whole'):
                self.home, self.host = os.path.join(self.d, 'state dir %d' % i, 'home'), Faulty((creating, KeyboardInterrupt, done))
                with self.assertRaises(KeyboardInterrupt):
                    self.up()
                self.assertEqual({n: c['caps'] for n, c in self.host.clusters.items()}, {'odys-local': (0, 0)}, 'the node kind made is there, unbounded')
                changed = [c[:3] for c in self.host.changes()]
                self.assertEqual(changed, [['kind', 'create', 'cluster']], 'nothing is deleted without proof of ownership')
                st = self.status()
                self.assertEqual(st['status'], 'UNKNOWN_CLUSTER')
                told = [st['cluster']['reason']]
                for f in (lambda: self.up(now=NOW + 10), lambda: le.down(self.home, sh=self.host)):
                    with self.assertRaises(le.LocalRefused) as cm:
                        f()
                    told.append(str(cm.exception))
                for text in told:
                    self.assertIn('has not been seen to finish', text, 'the leftover of an interrupted start is not presented as a foreign cluster')
                    self.assertEqual(self.named_removal(text), self.delete_argv(), 'and the refusal says what removes it')
                self.assertEqual([c[:3] for c in self.host.changes()], changed, 'still never modified')
                del self.host.clusters['odys-local']                           # the operator removes it, as told
                self.assertEqual(self.up(now=NOW + 60)['status'], 'UP')
                self.assertEqual(self.host.clusters['odys-local']['caps'], (4 * 10 ** 9, 8 * GIB))

    def test_a_stop_at_once_before_kind_made_anything_leaves_nothing_in_the_way(self):
        with self.outer_handlers():
            self.host = Faulty((creating, send(signal.SIGINT, signal.SIGINT), None))   # two Ctrl-C: the second stops at once
            with self.assertRaises(KeyboardInterrupt):
                self.up()
        self.assertEqual(self.host.changes(), [], 'kind was stopped before it ran: nothing to delete')
        self.assertTrue(self.ledger_state().get('creating_since'), 'nothing is looked at right after a stop, so the ledger keeps the start')
        self.assertIs(signal.getsignal(signal.SIGINT), signal.default_int_handler)
        st = self.status()
        self.assertEqual(st['status'], 'ABSENT')
        self.assertNotIn('start of this tool', st['cluster']['reason'], 'nothing is there, so there is nothing to explain')
        self.host.clusters['odys-local'] = dict(FOREIGN, no_context=True)      # a node that the stopped kind was still making shows up
        self.assertIn('has not been seen to finish', self.status()['cluster']['reason'], 'and is explained')
        del self.host.clusters['odys-local']
        self.assertEqual(le.down(self.home, sh=self.host)['status'], 'ALREADY_ABSENT')
        self.assertEqual(self.up(now=NOW + 60, limits={'cpus': 2, 'memory_gib': 4})['status'], 'UP', 'also with other limits: no cluster exists')
        self.assertEqual(self.host.clusters['odys-local']['caps'], (2 * 10 ** 9, 4 * GIB))

    def test_a_create_that_ends_with_an_error_after_kind_made_its_node_deletes_nothing_and_says_so(self):
        """kind is killed at the runner's time limit (124) after it made its node: kind never reported a cluster as created.
        Nothing is deleted; the refusal says that something of that name exists now, and afterwards the tool repeats how the
        create ended and what removes the node. When nothing can be seen any more, the refusal does not say that."""
        self.host = Faulty((creating, 124, True))
        with self.assertRaises((le.LocalRefused, lab_env.LabRefused)) as cm:
            self.up()
        self.assertEqual([c[:3] for c in self.host.changes()], [['kind', 'create', 'cluster']], 'nothing is deleted')
        self.assertEqual({n: c['caps'] for n, c in self.host.clusters.items()}, {'odys-local': (0, 0)})
        self.assertIn('(rc 124)', str(cm.exception))
        self.assertIn('exists now', str(cm.exception))
        st = self.status()
        self.assertEqual(st['status'], 'UNKNOWN_CLUSTER')
        self.assertIn('(rc 124)', st['cluster']['reason'], 'how the create ended')
        self.assertEqual(self.named_removal(st['cluster']['reason']), self.delete_argv())
        del self.host.clusters['odys-local']
        self.assertEqual(self.up(now=NOW + 60)['status'], 'UP')
        self.home, self.host = os.path.join(self.d, 'home-2'), Faulty((creating, 1, True), (asking_docker, 1, False))
        with self.assertRaises(lab_env.LabRefused) as cm:
            self.up()                                                          # the runtime stops answering after the failed create
        self.assertNotIn('exists now', str(cm.exception))

    def test_a_start_that_left_nothing_is_not_held_against_a_later_cluster(self):
        """The note about an unfinished start is for a cluster that the start may have left. It is not given once the cluster
        of that start was seen to be removed again, when its `kind create` ended with an error and nothing of that name was
        there (also over a stale ledger), or once its cluster was recorded and bounded."""
        cases = (('removed again', (reading_uid, KeyboardInterrupt, False), KeyboardInterrupt, False),
                 ('kind create failed and made nothing', (creating, 1, False), lab_env.LabRefused, False),
                 ('kind create failed over a stale ledger', (creating, 1, False), lab_env.LabRefused, True))
        for i, (what, fault, error, stale) in enumerate(cases):
            with self.subTest(what):
                self.home, self.host = os.path.join(self.d, 'home-%d' % i), Faulty()
                if stale:
                    self.up()
                    del self.host.clusters['odys-local']                       # removed outside the tool: STALE_LEDGER
                self.host.faults.append(fault)
                with self.assertRaises(error):
                    self.up(now=NOW + 60)
                self.assertIsNone(self.ledger_state().get('creating_since'), 'the ledger holds no unfinished start')
                self.host.clusters['odys-local'] = dict(FOREIGN)               # later, somebody else creates a cluster of that name
                st = self.status()
                self.assertEqual(st['status'], 'UNKNOWN_CLUSTER')
                self.assertNotIn('start of this tool', st['cluster']['reason'])
        with self.subTest('recorded and bounded'):
            self.home, self.host = os.path.join(self.d, 'home-finished'), FakeHost()
            self.assertEqual(self.up()['status'], 'UP')
            self.assertIsNone(self.ledger_state().get('creating_since'))
            self.host.clusters['odys-local']['uid'] = 'uid-of-somebody-else'   # later, replaced outside this tool
            st = self.status()
            self.assertEqual(st['status'], 'UNKNOWN_CLUSTER')
            self.assertNotIn('start of this tool', st['cluster']['reason'])

    def test_a_removal_that_was_not_seen_to_happen_is_not_recorded_as_one(self):
        """The cluster this start created cannot be bounded or recorded, and then is not seen to be gone. The ledger records
        that the removal was not seen, and no removal; the error says so and names what removes it; a recorded cluster is
        removed by `down`, an unrecorded one is explained afterwards."""
        cases = (('kind delete returns 0 and the cluster is still listed', [(deleting, 0, False)], {'update_works': False}, 'MANAGED',
                  'could not be read back'),
                 ('kind delete returns 0 and leaves the node without its context', [(deleting, 0, 'context')], {'update_works': False},
                  'UNKNOWN_CLUSTER', 'could not be read back'),
                 ('the API server is not on loopback and the removal fails', [(deleting, 1, False)], {'server': 'https://10.0.0.7:6443'},
                  'UNKNOWN_CLUSTER', 'not on loopback'))
        for i, (what, faults, kw, state, why) in enumerate(cases):
            with self.subTest(what):
                self.home, self.host = os.path.join(self.d, 'home-%d' % i), Faulty(*faults, **kw)
                with self.assertRaises(le.LocalRefused) as cm:
                    self.up()
                self.assertIn('odys-local', self.host.clusters)
                self.assertEqual([c for c in self.host.calls if deleting(c)], [self.delete_argv()])
                last = self.events()[-1]
                self.assertEqual((last['kind'], last.get('state')), ('CREATE_ROLLBACK_INCOMPLETE', state), 'the ledger records that the removal was not seen')
                self.assertFalse(self.ledger_state().get('torn_down'), 'and no removal')
                self.assertEqual(cm.exception.code, le.EXIT_REFUSED)
                self.assertIn(why, str(cm.exception), 'the error says why the start failed')
                self.assertIn('could not be removed again', str(cm.exception), 'that the cluster it created may still be there')
                self.assertEqual(self.named_removal(str(cm.exception)), self.delete_argv(), 'and what removes it')
                if state == 'MANAGED':
                    self.assertIn('`odys down`', str(cm.exception))
                    self.assertEqual(le.down(self.home, sh=self.host)['status'], 'DELETED', 'it is recorded as ours, so `down` removes it')
                else:
                    reason = self.status()['cluster']['reason']
                    self.assertIn('has not been seen to finish', reason, 'a start is unfinished until its cluster is recorded and bounded')
                    self.assertEqual(self.named_removal(reason), self.delete_argv())

    def test_a_removal_whose_outcome_could_not_be_looked_at_is_recorded_as_not_observed(self):
        self.host = Faulty((capping, 1, False), (asking_docker, OSError, False))
        with self.assertRaises(Exception):
            self.up()
        last = self.events()[-1]
        self.assertEqual((last['kind'], last.get('state')), ('CREATE_ROLLBACK_INCOMPLETE', 'NOT_OBSERVED'), 'the started removal is recorded')
        self.assertFalse(self.ledger_state().get('torn_down'), 'and no removal is claimed')

    def test_ctrl_c_and_a_removal_that_fails_or_is_interrupted_records_no_removal(self):
        cases = (('the removal fails', (deleting, 1, False), 'CREATE_ROLLBACK_INCOMPLETE'),
                 ('Ctrl-C twice as the removal starts', (deleting, send(signal.SIGINT, signal.SIGINT), None), 'CREATE_CLUSTER'))
        for i, (what, fault, last_event) in enumerate(cases):
            with self.subTest(what), self.outer_handlers():
                self.home, self.host = os.path.join(self.d, 'home-%d' % i), Faulty((reading_uid, KeyboardInterrupt, False), fault)
                with self.assertRaises(KeyboardInterrupt) as cm:
                    self.up()
                self.assertEqual(self.host.faults, [], 'the removal was started')
                self.assertIn('odys-local', self.host.clusters)
                if last_event == 'CREATE_ROLLBACK_INCOMPLETE':
                    self.assertIn('could not be removed again', ' '.join(getattr(cm.exception, '__notes__', [])),
                                  'what is left is told with the interruption')
                self.assertEqual(self.event_kinds()[-1], last_event)
                self.assertFalse(self.ledger_state().get('torn_down'), 'the ledger records no removal')
                st = self.status()
                self.assertEqual(st['status'], 'UNKNOWN_CLUSTER')
                self.assertIn('has not been seen to finish', st['cluster']['reason'], 'and the leftover is explained')

    def test_one_ctrl_c_while_the_removal_runs_lets_it_finish(self):
        with self.outer_handlers():
            self.host = Faulty((reading_uid, KeyboardInterrupt, False), (deleting, send(signal.SIGINT), None))
            with self.assertRaises(KeyboardInterrupt):
                self.up()
        self.assertEqual((self.host.clusters, self.event_kinds()[-1]), ({}, 'CREATE_ROLLED_BACK'))

    def test_status_while_a_start_is_still_running_does_not_offer_to_delete_its_cluster_unconditionally(self):
        seen = []

        class Asked(FakeHost):                         # a second terminal asks for the status while kind is creating: its node is there
            def __call__(host, argv, timeout_s=None, input_text=None, new_session=False):
                out = super().__call__(argv, timeout_s, input_text, new_session)
                if creating(list(argv)) and not seen:
                    seen.append(le.status(self.home, sh=host, now=NOW + 1, which=all_tools))
                return out

        self.host = Asked()
        self.assertEqual(self.up()['status'], 'UP')
        reason = seen[0]['cluster']['reason']
        self.assertIn('still running', reason, 'a start that has not been seen to finish may still be running')
        self.assertIn('If no `odys` command is running', reason, 'and the removal is offered only for when none runs')
        self.assertEqual(self.status()['status'], 'MANAGED')

    def test_down_of_the_cluster_an_unfinished_start_created_ends_that_start(self):
        self.host = Faulty((deleting, 1, False), update_works=False)           # created and recorded, not bounded, not removed again
        with self.assertRaises(le.LocalRefused):
            self.up()
        self.assertEqual(le.down(self.home, sh=self.host)['status'], 'DELETED')
        self.assertIsNone(self.ledger_state().get('creating_since'), 'what that start created was recorded and is now deleted')
        self.host.clusters['odys-local'] = dict(FOREIGN)                       # later, somebody else's cluster of that name
        self.assertNotIn('start of this tool', self.status()['cluster']['reason'], 'it is not presented as that start\'s leftover')

    def test_the_create_counts_as_this_starts_once_kind_returned_0_even_if_the_ledger_cannot_record_it(self):
        real = lab_env.Ledger.event

        def event(ledger, kind, **data):
            if kind == 'CREATE_CLUSTER':
                raise OSError(28, 'No space left on device')
            return real(ledger, kind, **data)

        with mock.patch.object(lab_env.Ledger, 'event', event):
            with self.assertRaises(Exception):
                self.up()
        self.assertEqual(self.host.clusters, {}, 'kind reported the cluster as created, so it is removed again, not left unbounded')
        self.assertEqual([c[:3] for c in self.host.changes()], [['kind', 'create', 'cluster'], ['kind', 'delete', 'cluster']])

    def test_an_unfinished_start_whose_cluster_is_recorded_keeps_its_limits_and_the_next_start_finishes_it(self):
        self.host = Faulty((capping, KeyboardInterrupt, False), (deleting, 1, False))   # recorded, not bounded, not removed
        with self.assertRaises(KeyboardInterrupt):
            self.up()
        st = self.status()
        self.assertEqual(st['status'], 'MANAGED', 'a recorded cluster is the tool\'s own')
        self.assertEqual({c['id']: c['status'] for c in st['verify']['checks']}['resource_caps'], 'FAIL', 'and its missing caps are shown')
        with self.assertRaises(le.LocalRefused) as cm:
            self.up(now=NOW + 30, limits={'cpus': 2, 'max_pods': 110})
        self.assertIn('`odys down` first', str(cm.exception), 'the limits of a recorded cluster are fixed for its life')
        self.assertEqual(self.up(now=NOW + 60)['status'], 'UP', 'the same limits bound it')
        self.assertIsNone(self.ledger_state().get('creating_since'), 'and that start has finished')

    def test_prerequisites_are_checked_before_anything_is_created(self):
        cases = ((dict(which=lambda t: None if t == 'kind' else '/x'), 'tool_kind', le.EXIT_PREREQUISITE),
                 (dict(sh=FakeHost(cpus=2)), 'runtime_cpus', le.EXIT_REFUSED),
                 (dict(sh=FakeHost(memory_gib=8)), 'runtime_memory', le.EXIT_REFUSED),      # 8 GiB cap needs 9 with headroom
                 (dict(statvfs=lambda p: Disk(3)), 'free_disk', le.EXIT_REFUSED))
        for kw, check, code in cases:
            with self.subTest(check):
                host = kw.get('sh', self.host)
                with self.assertRaises(le.LocalRefused) as cm:
                    self.up(**kw)
                self.assertEqual(cm.exception.code, code)
                self.assertIn(check, str(cm.exception))
                self.assertIn('Do: ', str(cm.exception), 'a refusal says what to do')
                self.assertEqual(host.changes(), [])
        with self.assertRaises(le.LocalRefused) as cm:
            self.up(which=lambda t: None, system='Darwin')
        self.assertIn('brew install kind', str(cm.exception))

    def test_limits_are_bounded_and_fixed_for_the_life_of_the_cluster(self):
        for bad in ({'cpus': 1}, {'cpus': 64}, {'memory_gib': 2}, {'max_pods': 500}, {'cpus': True}, {'memory_gib': 6.5}):
            with self.subTest(bad), self.assertRaises(le.LocalRefused) as cm:
                self.up(limits=bad)
            self.assertEqual(cm.exception.code, 64)
        self.up(limits={'cpus': 2, 'memory_gib': 4})
        self.assertEqual(self.host.clusters['odys-local']['caps'], (2 * 10 ** 9, 4 * GIB))
        with self.assertRaises(le.LocalRefused) as cm:
            self.up(limits={'cpus': 6})
        self.assertIn('`odys down` first', str(cm.exception))

    def test_stop_and_a_second_writer_refuse(self):
        le.ensure_home(self.home)
        open(os.path.join(self.home, 'STOP'), 'w').close()
        with self.assertRaises(le.LocalRefused) as cm:
            self.up()
        self.assertIn('STOP latch', str(cm.exception))
        os.unlink(os.path.join(self.home, 'STOP'))
        with le.Writer(self.home):
            with self.assertRaises(le.LocalRefused) as cm:
                self.up()
            self.assertIn('another `odys` command', str(cm.exception))
        self.assertEqual(self.host.changes(), [])

    def test_a_home_that_others_can_write_is_refused(self):
        os.makedirs(self.home, mode=0o700)
        os.chmod(self.home, 0o777)
        with self.assertRaises(le.LocalRefused):
            self.up()

    # ------------------------------------------------------------------------------------------- the session record
    def test_the_session_expires_and_up_issues_a_new_one_without_recreating_the_cluster(self):
        first = self.up()
        late = NOW + 13 * 3600
        st = le.status(self.home, sh=self.host, now=late, which=all_tools)
        self.assertFalse(st['session']['valid'])
        self.assertIn('expired', st['session']['problems'][0])
        again = self.up(now=late)
        self.assertTrue(again['session']['issued_now'])
        self.assertNotEqual(again['session']['path'], first['session']['path'])
        self.assertTrue(os.path.exists(first['session']['path']), 'the earlier session record is kept, not replaced')
        self.assertEqual(len([c for c in self.host.changes() if c[:3] == ['kind', 'create', 'cluster']]), 1)
        with self.assertRaises(le.LocalRefused):
            self.up(ttl_h=48)

    def test_a_session_that_was_edited_is_not_valid(self):
        out = self.up()
        rec = common.read_json(out['session']['path'])
        self.assertEqual(os.stat(out['session']['path']).st_mode & 0o777, 0o444)
        self.assertEqual(le.session_problems(rec, 'odys-local', NOW + 1), [])
        for change in ({'automatic_remediation': False}, {'mode': 'observe'}, {'mode': 'AUTO_RECOVER'}, {'expires_at': '2099-01-01T00:00:00Z'}):
            self.assertTrue(le.session_problems(dict(rec, **change), 'odys-local', NOW + 1), change)
        self.assertTrue(le.session_problems(rec, 'odys-local-x', NOW + 1), 'a session is for one cluster')

    # ------------------------------------------------------------------------------------------- the session mode (INTERFACES §2)
    def test_the_session_mode_is_auto_by_default_and_says_so(self):
        rec = le.new_session('odys-local', dict(le.DEFAULT_LIMITS), NOW)
        self.assertEqual((rec['mode'], rec['automatic_remediation']), ('auto', True))
        self.assertNotIn('application remediation', rec['not_valid_for'])
        self.assertEqual(le.session_problems(rec, 'odys-local', NOW + 1), [])
        self.assertEqual(le.session_mode(rec), 'auto')

    def test_an_observe_session_keeps_automatic_remediation_off(self):
        rec = le.new_session('odys-local', dict(le.DEFAULT_LIMITS), NOW, mode='observe')
        self.assertEqual((rec['mode'], rec['automatic_remediation']), ('observe', False))
        self.assertIn('application remediation', rec['not_valid_for'])
        self.assertEqual(le.session_problems(rec, 'odys-local', NOW + 1), [])
        self.assertEqual(le.session_mode(rec), 'observe')
        with self.assertRaises(le.LocalRefused) as cm:
            le.new_session('odys-local', dict(le.DEFAULT_LIMITS), NOW, mode='AUTO_RECOVER')
        self.assertEqual(cm.exception.code, 64)

    def test_an_old_record_reads_as_observe(self):
        """Records issued before the mode existed carry mode OBSERVE (or none) with automatic remediation off: still valid
        sessions, read as observe."""
        rec = le.new_session('odys-local', dict(le.DEFAULT_LIMITS), NOW, mode='observe')
        old = {k: v for k, v in rec.items() if k != 'content_sha256'}
        old.update(mode='OBSERVE', automatic_remediation=False,
                   not_valid_for=['a Factory lab', 'an external cluster', 'a production cluster', 'QUALIFY', 'application remediation'])
        old = common.stamp(old)
        self.assertEqual(le.session_problems(old, 'odys-local', NOW + 1), [])
        self.assertEqual(le.session_mode(old), 'observe')
        none = common.stamp({k: v for k, v in old.items() if k not in ('content_sha256', 'mode')})
        self.assertEqual(le.session_problems(none, 'odys-local', NOW + 1), [])
        self.assertEqual(le.session_mode(none), 'observe')

    def test_a_mode_that_contradicts_automatic_remediation_is_not_valid(self):
        rec = le.new_session('odys-local', dict(le.DEFAULT_LIMITS), NOW)
        base = {k: v for k, v in rec.items() if k != 'content_sha256'}
        for mode, auto in (('auto', False), ('observe', True), ('OBSERVE', True), ('AUTO_RECOVER', True), ('AUTO_RECOVER', False),
                           (None, True), ('auto', None), ('auto', 'true')):
            bad = common.stamp(dict(base, mode=mode, automatic_remediation=auto))
            self.assertTrue(le.session_problems(bad, 'odys-local', NOW + 1), (mode, auto))

    def test_up_issues_the_session_in_the_mode_asked_and_a_new_one_when_it_changes(self):
        first = self.up()
        self.assertEqual((first['mode'], first['automatic_remediation']), ('auto', True))
        same = self.up(now=NOW + 60)
        self.assertFalse(same['session']['issued_now'])
        obs = self.up(now=NOW + 120, mode='observe')
        self.assertTrue(obs['session']['issued_now'], 'another mode is another session')
        self.assertEqual((obs['mode'], obs['automatic_remediation']), ('observe', False))
        self.assertEqual(common.read_json(obs['session']['path'])['mode'], 'observe')
        self.assertEqual(len([c for c in self.host.changes() if c[:3] == ['kind', 'create', 'cluster']]), 1, 'the cluster is kept')
        self.assertEqual(le.status(self.home, sh=self.host, now=NOW + 130, which=all_tools)['mode'], 'observe')

    def test_run_mode_follows_the_session_and_may_only_lower_it(self):
        self.up(mode='observe')
        slot = [{'home': self.home, 'name': 'odys-local'}]
        self.assertEqual(le.session_run_mode(slot, None), ('observe', ''), 'no --mode: the session mode')
        self.assertEqual(le.session_run_mode(slot, 'observe'), ('observe', ''))
        mode, why = le.session_run_mode(slot, 'auto')
        self.assertIsNone(mode)
        self.assertIn('observe', why)
        self.assertIn(os.path.join(self.home, 'sessions'), why, 'the reason names the session')
        self.up(now=NOW + 60, mode='auto')
        self.assertEqual(le.session_run_mode(slot, None), ('auto', ''))
        self.assertEqual(le.session_run_mode(slot, 'observe'), ('observe', ''), 'lowering is allowed')
        self.assertEqual(le.session_run_mode([{'home': os.path.join(self.d, 'none'), 'name': 'odys-local'}], None), ('auto', ''),
                         'no session: nothing to follow (the run refuses it on its own)')

    def test_the_session_is_not_an_approval(self):
        """The session record says what it is: an invocation of `odys up`, not a person's approval; the Factory admits an
        episode on it only through local_lab_context, which re-verifies the cluster, the build and the policy."""
        out = self.up()
        rec = common.read_json(out['session']['path'])
        self.assertIs(rec['operator_is_human'], False)
        self.assertIs(rec['separate_human_review'], False)
        self.assertEqual(rec['issued_by']['command'], 'odys up')
        self.assertIn('a Factory lab', rec['not_valid_for'])
        self.assertFalse(hasattr(factory_cli, 'lab_context'), 'no human-approved lab scope route is left')

    # ------------------------------------------------------------------------------------------- status, run, down
    def test_status_is_read_only_and_works_with_nothing_there(self):
        st = le.status(self.home, sh=self.host, now=NOW, which=lambda t: None, system='Linux')
        self.assertEqual((st['status'], st['session']), ('ABSENT', None))
        self.assertTrue(all(t['remedy'] for t in st['tools']))
        self.assertFalse(os.path.exists(self.home), 'status creates nothing')
        self.assertEqual(self.host.calls, [])
        self.up()
        before = len(self.host.changes())
        st = le.status(self.home, sh=self.host, now=NOW + 1, which=all_tools)
        self.assertEqual((st['status'], st['verify']['status']), ('MANAGED', 'VERIFIED'))
        self.assertEqual(len(self.host.changes()), before)

    def test_the_newest_session_wins_also_when_several_are_issued_in_the_same_second(self):
        os.makedirs(le.home_paths(self.home)['sessions'], exist_ok=True)
        for i in range(12):                 # SESSION-<t>.json, then -1 ... -11: ordered by issue, not by spelling
            le.issue_session(self.home, le.DEFAULT_NAME, dict(le.DEFAULT_LIMITS, max_pods=20 + i), NOW)
            self.assertEqual(le.latest_session(self.home, le.DEFAULT_NAME)[0]['limits']['max_pods'], 20 + i)
        le.issue_session(self.home, le.DEFAULT_NAME, dict(le.DEFAULT_LIMITS, max_pods=99), NOW + 1)
        self.assertEqual(le.latest_session(self.home, le.DEFAULT_NAME)[0]['limits']['max_pods'], 99)

    def test_the_execution_profile_fits_the_smallest_world_after_the_cluster_overhead_and_the_default_does_not(self):
        self.assertEqual(le.resolve_limits(dict(le.EXECUTION_LIMITS)), le.EXECUTION_LIMITS, 'inside the limit range, so `up` accepts it')
        fit = le.world_fit(le.EXECUTION_LIMITS)
        self.assertTrue(fit['fits'], fit)
        rows = {r['resource']: r for r in fit['resources']}
        self.assertEqual(set(rows), {'cpus', 'memory_gib', 'pods', 'free_disk_gib'})
        self.assertEqual((rows['cpus']['need'], rows['memory_gib']['need'], rows['pods']['need']),
                         (le.WORLD_NEED['cpus'], le.WORLD_NEED['memory_gib'], le.WORLD_NEED['pods']))
        for r in fit['resources']:          # what the world may use is the cap less what the cluster itself takes
            self.assertAlmostEqual(r['available'], r['cap'] - r['overhead'])
            self.assertGreater(r['overhead'], 0)
            self.assertEqual(r['short'], 0)
        default = le.world_fit(le.DEFAULT_LIMITS)
        self.assertFalse(default['fits'])
        self.assertEqual({r['resource'] for r in default['resources'] if r['short'] > 0}, {'cpus', 'memory_gib', 'pods', 'free_disk_gib'})
        # just below the need in any one resource does not fit, whatever the others give
        for k, less in (('cpus', 8), ('memory_gib', 12), ('max_pods', 60), ('min_free_disk_gib', 19)):
            with self.subTest(k):
                self.assertFalse(le.world_fit(dict(le.EXECUTION_LIMITS, **{k: less}))['fits'])

    def test_status_states_the_world_fit_and_execute_refuses_until_the_session_caps_fit(self):
        self.up()
        self.assertFalse(self.status()['world_fit']['fits'])
        le.down(self.home, sh=self.host)
        self.host.cpus, self.host.memory = 12, 16 * le.GIB
        self.assertEqual(self.up(limits=dict(le.EXECUTION_LIMITS))['status'], 'UP')
        self.assertTrue(self.status()['world_fit']['fits'])

    def test_down_deletes_only_the_cluster_the_ledger_proves_is_ours(self):
        self.assertEqual(le.down(self.home, sh=self.host)['status'], 'ALREADY_ABSENT')
        self.assertEqual(self.host.calls, [])
        self.host = FakeHost(foreign=['odys-factory'])
        self.up()
        open(os.path.join(self.home, 'STOP'), 'w').close()                     # removing what we own is allowed under STOP
        r = le.down(self.home, sh=self.host)
        self.assertEqual(r['status'], 'DELETED')
        self.assertEqual(sorted(self.host.clusters), ['odys-factory'])
        self.assertEqual(le.down(self.home, sh=self.host)['status'], 'ALREADY_ABSENT')
        kinds = self.event_kinds()
        self.assertEqual(kinds[-2:], ['DELETE_CLUSTER', 'TEARDOWN_VERIFIED'])
        os.unlink(os.path.join(self.home, 'STOP'))
        self.assertEqual(self.up(now=NOW + 100)['status'], 'UP', 'a new cluster after a verified teardown')

    def test_down_refuses_while_an_experiment_namespace_exists(self):
        self.up()
        self.host.clusters['odys-local']['ns'].append('arena-ep-0001')
        with self.assertRaises(le.LocalRefused) as cm:
            le.down(self.home, sh=self.host)
        self.assertIn('experiment namespaces present', str(cm.exception))
        self.assertIn('odys-local', self.host.clusters)

    def test_the_local_command_runner_fixes_the_kubeconfig(self):
        sh = le.LocalSh(os.path.join(self.d, 'kc'))
        sid = [sys.executable, '-I', '-c', 'import os; print(os.getsid(0))']
        self.assertEqual((int(sh(sid)[1]), int(sh(sid, new_session=True)[1]) != os.getsid(0)), (os.getsid(0), True),
                         'a command runs in its own session only when asked: then a Ctrl-C at the terminal reaches only the tool')
        rc, out, _ = sh([sys.executable, '-I', '-c', 'import os; print(os.environ["KUBECONFIG"])'])
        self.assertEqual((rc, out.strip()), (0, os.path.join(self.d, 'kc')))
        self.assertEqual(sh(['/nonexistent/odys-tool'])[0], 127)
        self.assertEqual(sh([sys.executable, '-I', '-c', 'import time; time.sleep(5)'], timeout_s=1)[0], 124, 'every command is bounded')

    def test_the_default_home_is_configurable_and_never_a_fixed_home_directory(self):
        self.assertEqual(le.default_home({'ODYS_LOCAL_HOME': '/x/y'}), '/x/y')
        self.assertEqual(le.default_home({'XDG_STATE_HOME': '/s'}), '/s/odys/local')
        self.assertTrue(le.default_home({}).endswith(os.path.join('.local', 'state', 'odys', 'local')))



# ------------------------------------------------------------------------------------------------ the Factory topology
DIGEST = 'sha256:' + 'ab' * 32


class FactoryHost(FakeHost):
    """FakeHost for a cluster made from the Factory's pinned three-node kind configuration: a control-plane and two workers,
    each its own node container with its own caps and its own containerd image store."""

    def __init__(self, local_image=DIGEST, **kw):
        kw.setdefault('cpus', 12)
        kw.setdefault('memory_gib', 24)
        super().__init__(**kw)
        self.local_image = local_image

    def _node(self, container):
        for n, c in self.clusters.items():
            if container in c.get('nodes', {}):
                return c, c['nodes'][container]
            if container == n + '-control-plane':
                return c, None
        return None, None

    def __call__(self, argv, timeout_s=None, input_text=None, new_session=False):
        a = list(argv)
        if a and os.path.basename(a[0]) == 'kubectl':
            a[0] = 'kubectl'
        if a[:3] == ['kind', 'create', 'cluster']:
            rc = super().__call__(a, timeout_s, input_text, new_session)
            if rc[0] == 0:
                cfg = common.read_text(a[a.index('--config') + 1])
                name = [ln.split()[1] for ln in cfg.splitlines() if ln.startswith('name: ')][0]
                roles = [ln.split(':', 1)[1].strip() for ln in cfg.splitlines() if ln.strip().startswith('- role:')]
                names, w = [], 0
                for r in roles:
                    w += r == 'worker'
                    names.append('%s-control-plane' % name if r == 'control-plane' else '%s-worker%s' % (name, '' if w == 1 else w))
                self.clusters[name]['nodes'] = {n: {'caps': (0, 0), 'images': set()} for n in names}
            return rc
        if a[:2] in (['docker', 'update'], ['docker', 'inspect']):
            self.calls.append(list(argv))
            c, node = self._node(a[-1])
            if c is None:
                return 1, '', 'no such container'
            if node is None:
                return super().__call__(a, timeout_s, input_text, new_session)
            if a[1] == 'update':
                m = a[a.index('--memory') + 1]
                mem = int(m[:-1]) * (GIB if m.endswith('g') else 2 ** 20)
                if self.update_works:
                    node['caps'] = (int(float(a[a.index('--cpus') + 1]) * 1e9), mem)
                    if a[-1].endswith('-control-plane'):
                        c['caps'] = node['caps']
                return 0, '', ''
            return (0, c['id'] + '\n', '') if '{{.Id}}' in a else (0, '%d %d\n' % node['caps'], '')
        if a[:2] == ['docker', 'images']:
            self.calls.append(list(argv))
            return 0, ('%s:t1 %s\n' % (lab_env.RUNTIME_REPOSITORY, self.local_image)) if self.local_image else '', ''
        if a[:4] == ['kind', 'load', 'docker-image', '--name']:
            self.calls.append(list(argv))
            for node in self.clusters[a[4]]['nodes'].values():
                node['images'].add(a[5])
            return 0, '', ''
        if a[:2] == ['docker', 'exec'] and a[3:6] == ['ctr', '-n', 'k8s.io']:
            self.calls.append(list(argv))
            c, node = self._node(a[2])
            node = node if node is not None else (c or {}).get('nodes', {}).get(a[2])
            if node is None:
                return 1, '', 'no such container'
            if a[6:8] == ['images', 'ls']:
                return 0, '\n'.join(sorted(node['images'])) + '\n', ''
            if a[6:8] == ['images', 'tag'] and a[-2] in node['images']:
                node['images'].add(a[-1])
                return 0, '', ''
            return 1, '', 'ctr: unexpected'
        if a[:1] == ['kubectl'] and a[3:5] == ['get', 'nodes']:
            self.calls.append(list(argv))
            c = self.clusters.get(a[2][len('kind-'):])
            if c is None:
                return 1, '', 'context not found'
            nodes = list(c.get('nodes') or [a[2][len('kind-'):] + '-control-plane'])
            return 0, json.dumps({'items': [{'metadata': {'name': n}, 'status': {'conditions': [{'type': 'Ready', 'status': 'True'}],
                                                                               'allocatable': {'cpu': '4', 'memory': '6Gi', 'pods': str(c['pods'])}}}
                                            for n in nodes]}), ''
        return super().__call__(a, timeout_s, input_text, new_session)


class FactoryBase(LocalBase):
    def setUp(self):
        super().setUp()
        self.host = FactoryHost()

    def up_factory(self, **kw):
        kw.setdefault('limits', dict(le.EXECUTION_LIMITS))
        kw.setdefault('topology', le.TOPOLOGY_FACTORY)
        kw.setdefault('runtime_image_digest', DIGEST)
        return self.up(**kw)


class FactoryTopology(FactoryBase):
    """The execution-capable local cluster is the Factory's own pinned three-node topology (lab_env.kind_config), verified by
    the Factory's own verifier (lab_env.Lab.verify): a one-node cluster is never taken for it."""

    def test_the_factory_session_records_the_pinned_three_node_configuration_and_the_runtime_image(self):
        rec = le.new_session('odys-local', dict(le.EXECUTION_LIMITS), NOW, topology=le.TOPOLOGY_FACTORY, runtime_image_digest=DIGEST)
        cfg = le.session_kind_config(rec)
        pinned = lab_env.kind_config('odys-local')
        self.assertEqual([ln for ln in cfg.splitlines() if ln.strip().startswith(('- role:', 'image:'))],
                         [ln for ln in pinned.splitlines() if ln.strip().startswith(('- role:', 'image:'))],
                         'the same nodes on the same pinned node image as the Factory lab')
        self.assertEqual(len([ln for ln in cfg.splitlines() if ln.strip().startswith('- role:')]), 3)
        self.assertIn('apiServerAddress: "127.0.0.1"', cfg)
        self.assertIn('maxPods: %d' % le.EXECUTION_LIMITS['max_pods'], cfg)
        self.assertEqual(rec['cluster']['kind_config_sha256'], __import__('hashlib').sha256(cfg.encode()).hexdigest())
        self.assertEqual(rec['runtime_image'], {'repository': lab_env.RUNTIME_REPOSITORY, 'digest': DIGEST})
        self.assertEqual(rec['topology'], le.TOPOLOGY_FACTORY)
        self.assertIn('load_image', rec['allowed_actions'])
        self.assertIs(rec['operator_is_human'], False, 'still no human approval')
        self.assertEqual(le.session_problems(rec, 'odys-local', NOW + 1), [])
        local = le.new_session('odys-local', dict(le.DEFAULT_LIMITS), NOW)
        self.assertEqual(local['topology'], le.TOPOLOGY_LOCAL)
        self.assertNotIn('runtime_image', local)
        for bad in ({'runtime_image_digest': None}, {'runtime_image_digest': 'sha256:short'}, {'topology': 'TWO_NODE'}):
            kw = dict({'topology': le.TOPOLOGY_FACTORY, 'runtime_image_digest': DIGEST}, **bad)
            with self.assertRaises(le.LocalRefused, msg=bad):
                le.new_session('odys-local', dict(le.EXECUTION_LIMITS), NOW, **kw)

    def test_up_creates_three_capped_nodes_with_the_runtime_image_that_the_factory_verifier_accepts(self):
        out = self.up_factory()
        self.assertEqual(out['verify']['status'], 'VERIFIED', out['verify'])
        self.assertIn('load_image', out['steps_done'])
        nodes = self.host.clusters['odys-local']['nodes']
        self.assertEqual(sorted(nodes), ['odys-local-control-plane', 'odys-local-worker', 'odys-local-worker2'])
        self.assertTrue(all(n['caps'][0] > 0 and n['caps'][1] > 0 for n in nodes.values()), 'every node container is capped')
        self.assertLessEqual(sum(n['caps'][0] for n in nodes.values()), le.EXECUTION_LIMITS['cpus'] * 1e9 + 1)
        self.assertLessEqual(sum(n['caps'][1] for n in nodes.values()), le.EXECUTION_LIMITS['memory_gib'] * GIB)
        ref = '%s@%s' % (lab_env.RUNTIME_REPOSITORY, DIGEST)
        self.assertTrue(all(ref in n['images'] for n in nodes.values()), 'the runtime image is on every node')
        rec = common.read_json(out['session']['path'])
        lab = le.LocalLab(self.home, rec, sh=self.host)
        v = lab_env.Lab.verify(lab)                       # the Factory's own verifier, unchanged
        self.assertEqual(v['status'], 'VERIFIED', [c for c in v['checks'] if c['status'] != 'PASS'])

    def test_the_one_node_local_cluster_does_not_satisfy_the_factory_verifier(self):
        out = self.up()
        rec = common.read_json(out['session']['path'])
        rec_scope = dict(rec, runtime_image={'repository': lab_env.RUNTIME_REPOSITORY, 'digest': DIGEST})
        v = lab_env.Lab.verify(le.LocalLab(self.home, rec_scope, sh=self.host))
        self.assertEqual(v['status'], 'NOT_VERIFIED')
        self.assertEqual({c['id'] for c in v['checks'] if c['status'] != 'PASS'}, {'nodes', 'runtime_image'})

    def test_a_factory_start_without_the_local_runtime_image_removes_what_it_created(self):
        self.host.local_image = None
        with self.assertRaises(le.LocalRefused) as cm:
            self.up_factory()
        self.assertIn(lab_env.RUNTIME_REPOSITORY, str(cm.exception))
        self.assertNotIn('odys-local', self.host.clusters, 'the cluster this start created is removed again')

    def test_an_existing_cluster_of_the_other_topology_is_not_reused(self):
        self.up()
        with self.assertRaises(le.LocalRefused) as cm:
            self.up_factory()
        self.assertIn('odys down', str(cm.exception))


# ------------------------------------------------------------------- the Factory's own runner from `odys local run`
class LocalFactoryBase(FactoryBase):
    """The fixture: a Factory-topology local cluster, its kubeconfig, an operator store, a SYNTHETIC build of `odys setup`
    (build_fixture, whose runtime image is the session's) named by ODYS_BUILD_HOME, the committed default policy, verified
    kubectl and module cache. No approval record of any kind."""

    def setUp(self):
        super().setUp()
        self.out = self.up_factory()
        self.kubeconfig = os.path.join(self.home, 'kubeconfig')
        with open(self.kubeconfig, 'w') as f:
            f.write('apiVersion: v1\n')
        os.chmod(self.kubeconfig, 0o600)
        self.store = os.path.join(self.d, 'store')
        store_mod.init(self.store, 'synthetic-operator')
        with mock.patch.object(bf, 'DIGEST', DIGEST):
            self.build = bf.Fixture(os.path.join(self.d, 'b'), revision='c' * 40)
        self.enterContext(mock.patch.dict(os.environ, {'ODYS_BUILD_HOME': self.build.home}))
        os.environ.pop('ODYS_SAFETY_POLICY', None)
        self.tools = self.make_tools()
        self.env = {'KUBECONFIG': self.kubeconfig}

    def make_tools(self):
        k = os.path.join(self.d, 'bin', 'kubectl')
        os.makedirs(os.path.dirname(k), mode=0o755)
        with open(k, 'w') as f:
            f.write('#!/bin/sh\nexit 0\n')
        os.chmod(k, 0o755)
        m = os.path.join(self.d, 'gomod')
        os.makedirs(m, mode=0o700)
        return factory_cli.tool_paths(k, m)

    def lab_cls(self, home, session, kubectl='kubectl'):
        return le.LocalLab(home, session, sh=self.host, kubectl=kubectl)

    def ctx(self, **kw):
        kw.setdefault('now', NOW + 5)
        kw.setdefault('tools', self.tools)
        kw.setdefault('env', self.env)
        kw.setdefault('lab_cls', self.lab_cls)
        return factory_cli.local_lab_context(self.store, self.home, **kw)



class LocalFactory(LocalFactoryBase):
    """C1/C2: factory_cli.local_lab_context admits only the verified ODYS-owned cluster, with the build of this checkout and
    the safety policy; `odys run S` reaches factory_cli.run_family in a child."""

    # ---- C2
    def test_kubectl_and_the_module_cache_are_configurable_and_verified(self):
        k, m = self.tools
        self.assertEqual((factory_cli.KUBECTL_DEFAULT, factory_cli.MODCACHE_DEFAULT), ('/usr/local/bin/kubectl', '~/factory-work/gomod-build'))
        for bad_k, bad_m, word in (('kubectl', m, 'absolute'), (k + '-missing', m, 'executable'), (k, m + '-missing', 'directory'),
                                   (k, 'gomod', 'absolute')):
            with self.assertRaisesRegex(factory_cli.FactoryRefused, word, msg=(bad_k, bad_m)):
                factory_cli.tool_paths(bad_k, bad_m)
        os.chmod(k, 0o775)
        with self.assertRaisesRegex(factory_cli.FactoryRefused, 'writ'):
            factory_cli.tool_paths(k, m)
        os.chmod(k, 0o755)
        with mock.patch.dict(os.environ, {factory_cli.MODCACHE_ENV: m}):
            self.assertEqual(factory_cli.tool_paths(k), (k, m), 'ODYS_GOMOD names the cache when --modcache is not given')
            self.assertEqual(factory_cli._modcache({}), m)
            with self.assertRaisesRegex(factory_cli.FactoryRefused, 'directory'):
                factory_cli.tool_paths(k, m + '-missing')
        with mock.patch.dict(os.environ, {factory_cli.MODCACHE_ENV: m + '-missing'}):
            with self.assertRaisesRegex(factory_cli.FactoryRefused, 'directory'):
                factory_cli.tool_paths(k)
        os.chmod(m, 0o777)
        with self.assertRaisesRegex(factory_cli.FactoryRefused, 'writ'):
            factory_cli.tool_paths(k, m)

    def test_the_episode_path_uses_the_verified_paths_of_the_lab(self):
        k, m = self.tools
        lab = {'store': self.store, 'context': 'kind-odys-local', 'policy': {}, 'candidate': {'source': {'revision': 'c' * 40}},
               'kubectl': k, 'modcache': m}
        seen = {}

        class Stop(Exception):
            pass

        def ensure(store, rev, modcache):
            seen['modcache'] = modcache
            raise Stop()
        with mock.patch.object(factory_cli, 'lab_identity', lambda lab_: seen.setdefault('ident', factory_cli._kubectl(lab_)) and {}), \
                mock.patch.object(factory_cli.planner, 'offer_problem', lambda *a, **kw: None), \
                mock.patch.object(factory_cli.hc, 'host_gate', lambda *a, **kw: {'status': factory_cli.hc.VERIFIED, 'reason': 'ok'}), \
                mock.patch.object(factory_cli, 'fresh_environment', lambda ctx, out, kubectl=None, port=None:
                                  seen.setdefault('discovery', kubectl) and {'cluster': {'uid': 'u'}}), \
                mock.patch.object(factory_cli, 'verify_build_and_policy', lambda *a: None), \
                mock.patch.object(factory_cli.planner, 'ensure_planner', ensure):
            with self.assertRaises(Stop):
                factory_cli.plan_episode(lab, 'F01', os.path.join(self.d, 'work'), 1, log=lambda s: None)
        self.assertEqual(seen, {'ident': k, 'discovery': k, 'modcache': m})
        calls = []
        with mock.patch.object(factory_cli.subprocess, 'run', lambda argv, **kw: calls.append(argv) or
                               mock.Mock(returncode=0, stdout='uid-1')):
            factory_cli.lab_env_uid(lab)
        self.assertEqual(calls[0][0], k)
        self.assertEqual(factory_cli._kubectl({}), factory_cli.KUBECTL_DEFAULT, 'a lab without configured paths keeps the defaults')
        with mock.patch.dict(os.environ, {}, clear=False):
            os.environ.pop(factory_cli.MODCACHE_ENV, None)    # the operator's shell may name one (odys.env): not this test's
            self.assertEqual(factory_cli._modcache({}), os.path.expanduser(factory_cli.MODCACHE_DEFAULT))

    def test_the_prepare_step_hands_the_runner_the_verified_kubectl(self):
        k, _ = self.tools
        lab = {'store': self.store, 'policy': {}, 'release': {}, 'kubectl': k, 'candidate': {}, 'local_home': self.home}
        got = {}

        class Stop(Exception):
            pass

        def prepare(*a, **kw):
            got['kubectl'] = a[11]
            raise Stop()
        sel = {'campaign_id': 'c', 'key': 'f01.1', 'seed': 1, 'world_bundle_sha256': 'w'}
        with mock.patch.object(factory_cli.planner, 'write_inputs', lambda *a, **kw: {'spec': 's', 'targets': 't', 'min_running_containers': 1,
                                                                                         'scenario': None}), \
                mock.patch.object(factory_cli.common, 'read_json', lambda p: {}), \
                mock.patch.object(factory_cli.planner, 'bad_deploy_allow', lambda *a: None), \
                mock.patch.object(factory_cli.cm, 'gate_kwargs', lambda i: {}), mock.patch.object(factory_cli.fe, 'prepare', prepare):
            with self.assertRaises(Stop):
                factory_cli._prepare_selected(lab, sel, {}, {}, os.path.join(self.d, 'w'), 1, None, None)
        self.assertEqual(got['kubectl'], k)

    # ---- C1
    def test_the_verified_owned_local_cluster_is_admitted_with_the_build_and_the_policy(self):
        lab = self.ctx()
        self.assertEqual(lab['profile'], 'LOCAL')
        self.assertEqual((lab['store'], lab['local_home'], lab['context']), (self.store, os.path.abspath(self.home), 'kind-odys-local'))
        self.assertEqual(lab['scope_path'], self.out['session']['path'], 'the session of `odys up` names the cluster')
        self.assertIs(lab['scope']['operator_is_human'], False, 'and says that it is no human approval')
        self.assertEqual(lab['lab_verify']['status'], 'VERIFIED')
        self.assertEqual({c['id'] for c in lab['lab_verify']['checks']} >= {'nodes', 'runtime_image', 'observability', 'ledger_chain',
                                                                             'resource_caps'}, True, lab['lab_verify']['checks'])
        self.assertEqual((lab['image_repository'], lab['image_digest']), (lab_env.RUNTIME_REPOSITORY, DIGEST))
        self.assertEqual(lab['release'], self.build.release, 'the build of `odys setup`')
        self.assertEqual(lab['candidate']['source']['revision'], 'c' * 40)
        self.assertEqual(lab['policy_path'], safety_policy.path(), 'the committed default policy')
        self.assertEqual(safety_policy.problems(lab['policy']), [])
        self.assertEqual((lab['kubectl'], lab['modcache']), self.tools)
        self.assertFalse(os.path.lexists(os.path.join(self.store, 'approved', 'LAB-RELEASE-r1-1.json')), 'no record was needed')

    def test_local_admission_refuses_what_it_cannot_verify(self):
        cases = []

        def refused(word, **kw):
            with self.assertRaisesRegex(factory_cli.FactoryRefused, word):
                self.ctx(**kw)
            cases.append(word)
        refused('KUBECONFIG', env={'KUBECONFIG': os.path.join(self.d, 'other')})
        refused('KUBECONFIG', env={})
        os.chmod(self.kubeconfig, 0o644)
        refused('no one else')
        os.chmod(self.kubeconfig, 0o600)
        with mock.patch.object(factory_cli.os, 'getuid', return_value=os.getuid() + 1):
            refused('owned by')
        refused('expired', now=NOW + 400 * 3600)
        with open(le.home_paths(self.home)['stop'], 'w'):
            pass
        refused('STOP')
        os.remove(le.home_paths(self.home)['stop'])
        with open(store_mod.paths(self.store)['stop'], 'w'):
            pass
        refused('STOP')
        os.remove(store_mod.paths(self.store)['stop'])
        node = self.host.clusters['odys-local']['nodes']['odys-local-worker2']
        imgs = set(node['images'])
        node['images'].clear()
        refused('does not verify')
        node['images'] |= imgs
        other = bf.Fixture(os.path.join(self.d, 'b2'), revision='c' * 40)     # a build whose runtime image is not the cluster's
        with mock.patch.dict(os.environ, {'ODYS_BUILD_HOME': other.home}):
            refused('runtime image')
        self.ctx()                                             # all restored: admitted again
        bad = os.path.join(self.d, 'policy.json')
        pol = safety_policy.load()
        pol['invariants'] = pol['invariants'][1:]
        common.write_once(bad, pol, mode=0o600)
        with mock.patch.dict(os.environ, {'ODYS_SAFETY_POLICY': bad}):
            refused('safety policy')
        with mock.patch.dict(os.environ, {'ODYS_BUILD_HOME': os.path.join(self.d, 'no-build')}):
            refused('odys setup')
        self.assertEqual(len(cases), 11)

    def test_the_one_node_local_cluster_and_any_other_cluster_are_refused(self):
        le.down(self.home, sh=self.host)
        self.assertNotIn('odys-local', self.host.clusters)
        self.up(limits=dict(le.EXECUTION_LIMITS), now=NOW + 3)            # the one-node local profile
        with self.assertRaisesRegex(factory_cli.FactoryRefused, 'three-node'):
            self.ctx(now=NOW + 6)
        rec, path = le.latest_session(self.home, 'odys-local')
        foreign = common.stamp(dict({k: v for k, v in rec.items() if k != 'content_sha256'},
                                    cluster=dict(rec['cluster'], name='arena-day9', context='kind-arena-day9')))
        with mock.patch.object(le, 'latest_session', lambda home, name: (foreign, path)):
            with self.assertRaisesRegex(factory_cli.FactoryRefused, 'not a local cluster|another cluster'):
                self.ctx(now=NOW + 6)

    # ---- `odys run` -> child factory_cli -> run_family
    def child_argv(self, scenario, inv, plan_only=False):
        k, m = self.tools
        argv = [sys.executable, '-I', '-B', os.path.join(lab_env.REPO, 'factory', 'cli.py'), 'factory', '--store', self.store,
                '--local-home', os.path.abspath(self.home), '--local-name', 'odys-local', '--prom-port', str(le.PROM_PORT_BASE),
                '--kubectl', k, '--modcache', m, '--invocation-dir', inv, 'run', '--family', scenario, '--mode', 'auto']
        return argv + (['--plan-only'] if plan_only else [])

    @staticmethod
    def child_record(argv, result='VALID_EPISODE', cleanup='CLEAN', family=None):
        """What the Factory child leaves: it claims the invocation directory that the adapter created (the real
        factory_cli.invocation_dir) and writes its RESULT.json there."""
        d = factory_cli.invocation_dir(argv[argv.index('--store') + 1], argv[argv.index('--invocation-dir') + 1])
        fam = family or argv[argv.index('--family') + 1]
        a = {'attempt': 1, 'episode_id': 'ep-' + fam, 'result': result, 'cleanup': cleanup,
             'scorecard': os.path.join(d, fam.lower() + '-a1', 'SCORECARD.md')}
        if result == 'REFUSED' and cleanup is None:
            del a['cleanup']                             # run_family: a refused attempt started nothing and has no cleanup
        common.write_once(os.path.join(d, 'RESULT.json'), {'family': fam, 'attempts': [a]}, mode=0o444)
        return d

    def recorder(self, outcomes=None, side=None):
        """A runner that is a well-behaved child: records the launch, writes the record the Factory would, returns its exit."""
        launched = []

        def runner(argv, env, cwd):
            launched.append((argv, env, cwd))
            fam = argv[argv.index('--family') + 1]
            rc, result, cleanup = (outcomes or {}).get(fam, (0, 'PLANNED (not executed)' if '--plan-only' in argv else 'VALID_EPISODE', 'CLEAN'))
            if result is not None:
                self.child_record(argv, result, cleanup)
            if side:
                side(fam)
            return rc
        return runner, launched

    def execute(self, scenarios, **kw):
        kw.setdefault('tools', self.tools)
        kw.setdefault('prepare', lambda *a: {})
        kw.setdefault('now', NOW + 5)
        kw.setdefault('busy', lambda: '')                    # the host scan is a double here (BusyHost tests the real one)
        kw.setdefault('balloon', lambda: {'decision': 'ADMIT', 'reason': 'a double', 'measured_at': 'campaign launch'})
        kw.setdefault('authority_run', lambda argv, timeout: (1, 'the authority tools are doubles here'))
        kw.setdefault('science_fn', lambda *a, **k: {'status': 'OK', 'reason': 'the episode science step is a double here'})
        kw.setdefault('agreement_run', lambda argv, timeout: (1, 'the model agreement tool is a double here'))
        return le.execute(self.home, self.store, scenarios, **kw)

    # ---- earned model authority on the run path
    def authority_double(self, pin_rc=0, eval_rc=0):
        """brain.py authority-pin / model_authority.py evaluate doubles: records each call; a pin call writes its --out."""
        calls = []

        def run(argv, timeout):
            calls.append(argv)
            if argv[4] == 'authority-pin' and pin_rc == 0:
                out = argv[argv.index('--out') + 1]
                with open(out, 'w') as fh:
                    fh.write('{"schema": "odys.model-authority.v1", "statement": "pinned", "streams": []}\n')
            return (pin_rc if argv[4] == 'authority-pin' else eval_rc), 'double'
        return run, calls

    def test_a_campaign_pins_its_authority_once_and_evaluates_after_its_scorecards(self):
        runner, _ = self.recorder()
        root = os.path.join(self.d, 'ps')
        ps, ps_calls = self.post_sealer()
        run, calls = self.authority_double()
        out = self.execute(['F01', 'F03'], runner=runner, post_seal_root=root, post_seal_fn=ps, authority_run=run)
        pin = os.path.join(le.post_seal_dir(root, out['campaign_id']), le.AUTHORITY_PIN)
        self.assertEqual([c[4] for c in calls], ['authority-pin', 'evaluate'])       # pinned at the start, evaluated at the end
        self.assertEqual(calls[0][calls[0].index('--work-root') + 1:], [os.path.realpath(root), '--out', pin])
        self.assertEqual(calls[1][-2:], ['--work-root', os.path.realpath(root)])
        self.assertEqual((calls[0][3], calls[1][3]), (le.BRAIN_PY, le.MODEL_AUTHORITY_PY))
        rec = common.read_json(out['campaign'])
        self.assertEqual((rec['authority']['status'], rec['authority']['pin'], rec['authority']['reused']), ('PINNED', pin, False))
        self.assertEqual(rec['authority']['file_sha256'], common.sha256_file(pin))
        self.assertEqual(rec['authority_evaluation']['status'], 'DONE')
        # a resume reuses the pin, never rewrites it, and evaluates again
        before = common.sha256_file(pin)
        again = self.execute(None, runner=runner, resume=out['campaign_id'], post_seal_root=root, post_seal_fn=ps, authority_run=run)
        rec = common.read_json(again['campaign'])
        self.assertEqual([c[4] for c in calls], ['authority-pin', 'evaluate', 'evaluate'])
        self.assertEqual((rec['authority']['status'], rec['authority']['reused'], common.sha256_file(pin)), ('PINNED', True, before))

    def test_the_record_and_pin_post_seal_hands_governance_are_accepted_by_it(self):
        """The real pin and the real campaign record: post_seal_steps hands run-seq --campaign-record <store>/campaigns/<id>/
        CAMPAIGN.json and --authority <post-seal dir>/MODEL-AUTHORITY.campaign.json, and governance.campaign_authority accepts
        exactly that pair (and refuses the record with another --authority)."""
        from factory import governance as gv
        runner, _ = self.recorder()
        root = os.path.join(self.d, 'ps')
        checked = []

        def run(argv, timeout):                         # the real brain.py authority-pin; evaluate is not under test here
            return le._authority_tool(argv, timeout) if argv[4] == 'authority-pin' else (3, 'not run')

        def ps(base, cstore, record, cid, ep, ps_root, approve_high=None, mode=None):
            out = le.post_seal_dir(ps_root, cid)
            _, auth, with_record = le.post_seal_authority(out, record)
            argv = dict(le.post_seal_steps(base, record, ep, out, authority=auth, campaign_record=with_record))['run']
            rec, pin = argv[argv.index('--campaign-record') + 1], argv[argv.index('--authority') + 1]
            checked.append((gv.campaign_authority(rec, pin), gv.campaign_authority(rec, None)[0], common.sha256_file(pin)))
            return {'status': 'DONE', 'out': out}
        self.execute(['F01'], runner=runner, post_seal_root=root, post_seal_fn=ps, authority_run=run)
        self.assertEqual(len(checked), 1)
        (sha, why), without, pinned = checked[0]
        self.assertEqual((sha, why, without), (pinned, '', None))

    def test_an_authority_failure_is_recorded_and_never_fails_an_episode(self):
        runner, _ = self.recorder()
        root = os.path.join(self.d, 'ps')
        ps, _ = self.post_sealer()
        run, calls = self.authority_double(pin_rc=3, eval_rc=3)
        out = self.execute(['F01'], runner=runner, post_seal_root=root, post_seal_fn=ps, authority_run=run)
        rec = common.read_json(out['campaign'])
        self.assertEqual((out['status'], rec['episodes'][0]['outcome'], rec['episodes'][0]['post_seal']['status']),
                         ('COMPLETE', 'VALID', 'DONE'))
        self.assertEqual((rec['authority']['status'], rec['authority']['pin']), ('COMMITTED_DEFAULT', None))
        self.assertIn('authority-pin', rec['authority']['reason'])
        self.assertEqual(rec['authority_evaluation']['status'], 'FAILED')
        # a campaign that started on the committed default stays on it: a resume never pins mid-campaign
        run2, calls2 = self.authority_double()
        again = self.execute(None, runner=runner, resume=out['campaign_id'], post_seal_root=root, post_seal_fn=ps, authority_run=run2)
        self.assertEqual([c[4] for c in calls2], ['evaluate'])
        self.assertEqual(common.read_json(again['campaign'])['authority']['status'], 'COMMITTED_DEFAULT')

    def test_no_authority_tool_runs_for_a_plan_or_without_a_post_seal_root(self):
        runner, _ = self.recorder()
        run, calls = self.authority_double()
        self.execute(['F01'], runner=runner, authority_run=run)
        self.execute(['F01'], runner=runner, plan_only=True, post_seal_root=os.path.join(self.d, 'ps'), authority_run=run)
        self.assertEqual(calls, [])

    def test_the_real_pin_is_the_committed_default_and_the_post_seal_brain_reads_it(self):
        """brain.py authority-pin for real (no evaluator file yet: the committed default), then post_seal hands the pin to the
        Brain step; without a pin it hands none and records the committed default."""
        root = os.path.join(self.d, 'ps')
        cid = 'campaign-20270101T000000Z'
        a = le.campaign_authority_pin(root, cid)
        self.assertEqual((a['status'], a['reused']), ('PINNED', False), a)
        with open(os.path.join(lab_env.REPO, 'apps', 'odys-models', 'MODEL-AUTHORITY.json'), 'rb') as fh:
            self.assertEqual(a['file_sha256'], hashlib.sha256(fh.read()).hexdigest())
        self.assertEqual(stat.S_IMODE(os.stat(a['pin']).st_mode), 0o444)
        seen = []

        def launch(argv, stdout, cwd):          # the evidence step succeeds, the Brain step fails: no scorecard needed
            seen.append(argv)
            return 0 if 'evidence_pack.py' in ' '.join(argv) else 1
        record = self.campaign_record(a)
        res = le.post_seal(self.store, self.store, record, cid, 'ep-1', root, launch=launch)
        self.assertEqual(res['authority'], {'source': 'CAMPAIGN_PIN', 'pin': a['pin']})
        self.assertIn('pipeline.py', ' '.join(seen[-1]))
        self.assertEqual(seen[-1][seen[-1].index('--authority') + 1], a['pin'])
        self.assertEqual(seen[-1][seen[-1].index('--campaign-record') + 1], record, 'governance reads the campaign record')
        steps = dict(le.post_seal_steps(self.store, '/r/CAMPAIGN.json', 'ep-1', '/o'))
        self.assertNotIn('--authority', steps['run'])
        self.assertNotIn('--campaign-record', steps['run'])
        res = le.post_seal(self.store, self.store, '/r/CAMPAIGN.json', 'campaign-20270102T000000Z', 'ep-1', root, launch=launch)
        self.assertEqual(res['authority'], {'source': 'COMMITTED_DEFAULT', 'pin': None})
        self.assertNotIn('--authority', seen[-1])

    def campaign_record(self, authority):
        p = os.path.join(self.d, 'CAMPAIGN-%d.json' % len(os.listdir(self.d)))
        with open(p, 'w') as fh:
            json.dump({'schema': le.CAMPAIGN_SCHEMA, 'authority': authority}, fh)
        return p

    def evaluator_state(self, root, levels=b'{"schema": "odys.model-authority.v1", "statement": "x", "streams": []}\n',
                        log=True):
        """What the evaluator leaves under the post-seal root: its levels file and the stamped change entry naming it."""
        os.makedirs(root, exist_ok=True)
        with open(os.path.join(root, 'MODEL-AUTHORITY.json'), 'wb') as fh:
            fh.write(levels)
        if log:
            sys.path.insert(0, os.path.join(lab_env.REPO, 'contracts'))
            import odys_contracts as oc
            rec = {'schema': 'odys.model-authority-change.v1', 'authority_after_sha256': hashlib.sha256(levels).hexdigest()}
            rec['content_sha256'] = oc.sha256_obj(rec)
            with open(os.path.join(root, 'MODEL-AUTHORITY-CHANGES.jsonl'), 'a') as fh:
                fh.write(json.dumps(rec) + '\n')

    def test_an_evaluator_file_that_cannot_be_pinned_runs_every_stream_shadow_never_the_default(self):
        """The real brain.py authority-pin. The evaluator's file exists but is hand-written, truncated, under a directory the
        Brain's guard refuses, or a symlink: SHADOW with the reason. The committed default only when no evaluator state exists."""
        cases = {'hand-written': lambda r: self.evaluator_state(r, log=False),
                 'truncated': lambda r: self.evaluator_state(r, levels=b'{"schema": "odys.model-auth'),
                 'edited': lambda r: (self.evaluator_state(r), open(os.path.join(r, 'MODEL-AUTHORITY.json'), 'a').write(' ')),
                 'guard-refused': lambda r: self.evaluator_state(r)}
        for name, make in cases.items():
            root = os.path.join(self.d, 'datasets' if name == 'guard-refused' else 'r-' + name, 'ps')
            make(root)
            a = le.campaign_authority_pin(root, 'campaign-20270101T000000Z')
            self.assertEqual((a['status'], a['pin']), ('SHADOW', None), name)
            self.assertIn('SHADOW', a['reason'], name)
        good = os.path.join(self.d, 'good', 'ps')
        self.evaluator_state(good)
        a = le.campaign_authority_pin(good, 'campaign-20270101T000000Z')
        self.assertEqual((a['status'], a['source']), ('PINNED', 'EVALUATOR'), a)
        fresh = le.campaign_authority_pin(os.path.join(self.d, 'fresh', 'ps'), 'campaign-20270101T000000Z')
        self.assertEqual((fresh['status'], fresh['source']), ('PINNED', 'COMMITTED_DEFAULT'))

    def test_a_pin_the_campaign_record_does_not_name_is_never_used(self):
        root = os.path.join(self.d, 'ps')
        cid = 'campaign-20270101T000000Z'
        a = le.campaign_authority_pin(root, cid)
        pin = a['pin']
        os.chmod(pin, 0o644)
        with open(pin, 'w') as fh:                                       # replaced mid-campaign
            fh.write('{"schema": "odys.model-authority.v1", "statement": "mine", "streams": []}\n')
        again = le.campaign_authority_pin(root, cid, prior=a)            # a resume compares, never re-pins
        self.assertEqual(again['status'], 'SHADOW')
        self.assertIn('never re-pinned', again['reason'])
        self.assertEqual(le.campaign_authority_pin(root, cid, prior=again), again, 'a SHADOW campaign stays SHADOW')
        self.assertEqual(le.campaign_authority_pin(root, cid)['status'], 'SHADOW', 'a pin no record names is not trusted')
        seen = []

        def launch(argv, stdout, cwd):
            seen.append(argv)
            return 0 if 'evidence_pack.py' in ' '.join(argv) else 1
        for rec, why in ((a, 'is not the file'), ({'status': 'SHADOW', 'pin': None, 'reason': 'refused'}, 'refused'),
                         (None, 'does not name')):
            record = self.campaign_record(rec) if rec is not None else '/r/CAMPAIGN.json'
            res = le.post_seal(self.store, self.store, record, cid, 'ep-1', root, launch=launch)
            self.assertEqual((res['authority']['source'], res['authority']['pin']), ('SHADOW', None), why)
            self.assertIn(why, res['authority']['reason'])
            self.assertIn('--authority-shadow', seen[-1], why)
            self.assertNotIn('--authority', seen[-1], why)
        os.remove(pin)                                                   # a PINNED campaign whose pin is gone
        res = le.post_seal(self.store, self.store, self.campaign_record(a), cid, 'ep-1', root, launch=launch)
        self.assertEqual(res['authority']['source'], 'SHADOW')
        res = le.post_seal(self.store, self.store, self.campaign_record({'status': 'COMMITTED_DEFAULT', 'pin': None}), cid,
                           'ep-1', root, launch=launch)
        self.assertEqual(res['authority'], {'source': 'COMMITTED_DEFAULT', 'pin': None})
        self.assertNotIn('--authority-shadow', seen[-1])
        self.assertIn('--campaign-record', seen[-1])

    def test_with_evaluator_state_a_record_that_proves_no_pin_runs_shadow_never_the_default(self):
        """post_seal: the committed default only when no evaluator state exists under the post-seal root at all. With evaluator
        state, a record that is unreadable, names no authority, or says COMMITTED_DEFAULT runs every stream SHADOW."""
        cid = 'campaign-20270101T000000Z'
        seen = []

        def launch(argv, stdout, cwd):
            seen.append(argv)
            return 0 if 'evidence_pack.py' in ' '.join(argv) else 1
        unreadable = os.path.join(self.d, 'unreadable.json')
        with open(unreadable, 'w') as fh:
            fh.write('{')
        no_key = os.path.join(self.d, 'no-key.json')
        with open(no_key, 'w') as fh:
            json.dump({'schema': le.CAMPAIGN_SCHEMA}, fh)
        records = {'unreadable': unreadable, 'no-authority': no_key, 'missing': os.path.join(self.d, 'nowhere.json'),
                   'committed-default': self.campaign_record({'status': 'COMMITTED_DEFAULT', 'pin': None, 'reason': 'x'})}
        for name, record in records.items():
            for state in (False, True):
                root = os.path.join(self.d, '%s-%s' % (name, state), 'ps')
                os.makedirs(root)
                if state:
                    self.evaluator_state(root)
                res = le.post_seal(self.store, self.store, record, cid, 'ep-1', root, launch=launch)
                if state:
                    self.assertEqual((res['authority']['source'], res['authority']['pin']), ('SHADOW', None), name)
                    self.assertIn('evaluator', res['authority']['reason'], name)
                    self.assertIn('--authority-shadow', seen[-1], name)
                else:
                    self.assertEqual(res['authority']['source'], 'COMMITTED_DEFAULT', name)
                    self.assertNotIn('--authority-shadow', seen[-1], name)
                self.assertNotIn('--authority', seen[-1], name)

    def test_a_resumed_committed_default_campaign_runs_shadow_once_evaluator_state_exists(self):
        """A campaign recorded COMMITTED_DEFAULT (the default could not be pinned, or a record of older code that wrote it on
        any failure) stays so only while no evaluator state exists; on a resume with evaluator state it becomes SHADOW, with
        its reason, and is never re-pinned upward."""
        root = os.path.join(self.d, 'ps')
        cid = 'campaign-20270101T000000Z'
        prior = {'status': 'COMMITTED_DEFAULT', 'pin': None, 'reason': 'authority-pin exited 3'}
        self.assertEqual(le.campaign_authority_pin(root, cid, prior=prior), prior)
        self.evaluator_state(root)
        calls = []
        a = le.campaign_authority_pin(root, cid, prior=prior, run=lambda argv, t: calls.append(argv) or (0, ''))
        self.assertEqual((a['status'], a['pin']), ('SHADOW', None))
        self.assertIn('COMMITTED_DEFAULT', a['reason'])
        self.assertEqual(calls, [], 'never re-pinned upward')
        self.assertEqual(le.campaign_authority_pin(root, cid, prior=a), a, 'and it stays SHADOW')
        # through execute: the first run cannot pin (no evaluator state: COMMITTED_DEFAULT), the resume finds evaluator state
        runner, _ = self.recorder()
        root2 = os.path.join(self.d, 'ps2')
        ps, _ = self.post_sealer()
        run, _ = self.authority_double(pin_rc=3, eval_rc=3)
        out = self.execute(['F01'], runner=runner, post_seal_root=root2, post_seal_fn=ps, authority_run=run)
        self.assertEqual(common.read_json(out['campaign'])['authority']['status'], 'COMMITTED_DEFAULT')
        self.evaluator_state(root2)
        run2, calls2 = self.authority_double()
        again = self.execute(None, runner=runner, resume=out['campaign_id'], post_seal_root=root2, post_seal_fn=ps,
                             authority_run=run2)
        rec = common.read_json(again['campaign'])['authority']
        self.assertEqual(rec['status'], 'SHADOW')
        self.assertIn('COMMITTED_DEFAULT', rec['reason'])
        self.assertEqual([c[4] for c in calls2], ['evaluate'])

    # ---- the launch
    def test_each_episode_is_one_factory_child_with_its_own_new_invocation_directory_and_the_verified_tools(self):
        runner, launched = self.recorder()
        out = self.execute(['F01', 'F03', 'F05'], runner=runner)          # one clock reading for all three: the same UTC second
        invs = [a[a.index('--invocation-dir') + 1] for a, _, _ in launched]
        self.assertEqual([a for a, _, _ in launched], [self.child_argv(s, i) for s, i in zip(('F01', 'F03', 'F05'), invs)])
        base = os.path.join(self.store, 'factory', time.strftime('%Y%m%dT%H%M%SZ', time.gmtime(NOW + 5)))
        self.assertEqual(invs, [base, base + '-1', base + '-2'], 'three invocations in one second, three directories; no clock is advanced')
        self.assertTrue(all(os.path.isfile(os.path.join(i, factory_cli.INVOCATION_CLAIM)) for i in invs), 'each claimed by its own child')
        self.assertTrue(all(e['KUBECONFIG'] == self.kubeconfig and c == lab_env.REPO for _, e, c in launched))
        self.assertEqual((out['status'], out['execution'], out['runner']), ('COMPLETE', 'BOUNDED', 'factory_cli.run_family (child process)'))
        self.assertEqual([(r['scenario'], r['exit'], r['result'], r['cleanup']) for r in out['results']],
                         [(s, 0, 'VALID_EPISODE', 'CLEAN') for s in ('F01', 'F03', 'F05')])
        self.assertEqual([r['record'] for r in out['results']], [os.path.join(i, 'RESULT.json') for i in invs])
        self.assertEqual((out['mode'], out['approve_high']), ('auto', None), 'auto by default')
        self.assertIn('ODYS_REMEDIATION_MODE', out['remediation'])
        plan_only = self.execute(['F01'], runner=runner, plan_only=True)
        self.assertEqual(launched[-1][0][-1], '--plan-only')
        self.assertEqual((plan_only['status'], plan_only['execution'], plan_only['results'][0]['outcome']), ('PLANNED', 'PLAN_ONLY', 'PLANNED'))

    def test_exit_0_is_a_success_only_with_the_childs_own_valid_record(self):
        cases = [((0, None, None), 'FAILED', 'without its RESULT.json'),
                 ((0, 'PLANNED (not executed)', 'CLEAN'), 'FAILED', 'PLANNED'),
                 ((0, 'VALID_EPISODE', 'FAILED_RESIDUE'), 'FAILED', 'cleanup FAILED_RESIDUE'),
                 ((0, 'VALID_EPISODE', None), 'FAILED', 'cleanup None'),
                 ((3, 'INVALID_EPISODE', 'CLEAN'), 'FAILED', 'INVALID_EPISODE'),
                 ((3, 'INCONCLUSIVE_EPISODE', 'CLEAN'), 'FAILED', 'INCONCLUSIVE_EPISODE'),
                 ((3, 'REFUSED', None), 'REFUSED', 'REFUSED'),
                 ((3, None, None), 'REFUSED', 'before the runner GO'),
                 ((1, None, None), 'FAILED', 'exit 1')]
        for outcome, status, word in cases:
            with self.subTest(outcome):
                runner, launched = self.recorder({'F01': outcome})
                out = self.execute(['F01', 'F03'], runner=runner)
                self.assertEqual(out['status'], status)
                self.assertIn(word, out['results'][0]['reason'])
                unsafe = outcome[0] == 0 and outcome[1] == 'VALID_EPISODE'      # a cleanup that is not CLEAN
                self.assertEqual(len(launched), 1 if unsafe else 2, 'only an unclean or unknown cleanup ends the invocation')
                self.assertEqual(out['not_launched'], ['F03'] if unsafe else [])
                self.assertNotEqual(out['results'][0]['outcome'], 'VALID')
        runner, _ = self.recorder()
        bad = []

        def other_family(argv, env, cwd):
            bad.append(argv)
            self.child_record(argv, family='F05')
            return 0
        out = self.execute(['F01'], runner=other_family)
        self.assertEqual(out['status'], 'FAILED')
        self.assertIn('names F05', out['results'][0]['reason'])

    def test_a_cleanup_that_is_not_clean_or_a_stop_ends_the_invocation(self):
        runner, launched = self.recorder({'F01': (3, 'INCONCLUSIVE_EPISODE', 'CLEANUP_UNKNOWN')})
        out = self.execute(['F01', 'F03', 'F05'], runner=runner)
        self.assertEqual((out['status'], [a[a.index('--family') + 1] for a, _, _ in launched], out['not_launched']), ('FAILED', ['F01'], ['F03', 'F05']))
        self.assertTrue(out['results'][0]['unsafe_cleanup'])
        self.assertIn('RUN_FACTORY_STOPPED', self.event_kinds())

        def latch(fam):
            open(store_mod.paths(self.store)['stop'], 'w').close()   # e.g. the Factory latched STOP on a cleanup escalation
        runner, launched = self.recorder(side=latch)
        out = self.execute(['F01', 'F03'], runner=runner)
        self.assertEqual((out['status'], len(launched), out['not_launched']), ('REFUSED', 1, ['F03']))
        self.assertIn('STOP latch', out['reason'])

    def test_every_launch_is_admitted_again_at_its_own_boundary(self):
        """Not only before the campaign: the STOP latches, the session (in force, the same record), the topology and the caps
        are checked again right before every launch; the child then re-verifies the cluster and the store itself."""
        rec, path = le.latest_session(self.home, 'odys-local')
        clock = iter([NOW + 5, NOW + 5, NOW + 400 * 3600])
        runner, launched = self.recorder()
        out = self.execute(['F01', 'F03'], runner=runner, now=None, clock=lambda: next(clock))
        self.assertEqual((out['status'], len(launched)), ('REFUSED', 1))
        self.assertIn('expired', out['reason'], 'the session ran out between two episodes')

        def replace_session(fam):
            le.issue_session(self.home, 'odys-local', rec['limits'], NOW + 5, topology=le.TOPOLOGY_FACTORY, runtime_image_digest=DIGEST)
        runner, launched = self.recorder(side=replace_session)
        out = self.execute(['F01', 'F03'], runner=runner)
        self.assertEqual((out['status'], len(launched)), ('REFUSED', 1))
        self.assertIn('session changed', out['reason'])

        def home_stop(fam):
            open(os.path.join(self.home, 'STOP'), 'w').close()
        runner, launched = self.recorder(side=home_stop)
        out = self.execute(['F01', 'F03'], runner=runner, now=NOW + 7)
        self.assertEqual((out['status'], len(launched)), ('REFUSED', 1))
        self.assertIn(os.path.join(self.home, 'STOP'), out['reason'])

    def test_refusals_before_anything_is_launched(self):
        def runner(*a, **kw):
            raise AssertionError('nothing is launched')
        for scenarios, word in ((['F99'], 'unknown scenario'), ([], 'unknown scenario')):
            with self.assertRaisesRegex(le.LocalRefused, word):
                self.execute(scenarios, runner=runner)
        for stop in (store_mod.paths(self.store)['stop'], os.path.join(self.home, 'STOP')):
            open(stop, 'w').close()
            with self.assertRaisesRegex(le.LocalRefused, 'STOP'):
                self.execute(['F01'], runner=runner)
            os.remove(stop)
        with self.assertRaisesRegex(le.LocalRefused, 'expired'):
            self.execute(['F01'], runner=runner, now=NOW + 400 * 3600)
        rec, path = le.latest_session(self.home, 'odys-local')
        small = common.stamp(dict({k: v for k, v in rec.items() if k != 'content_sha256'}, limits=dict(le.DEFAULT_LIMITS)))
        with mock.patch.object(le, 'latest_session', lambda home, name: (small, path)):
            with self.assertRaisesRegex(le.LocalRefused, 'do not hold the smallest world'):
                self.execute(['F01'], runner=runner)
        one_node = common.stamp(dict({k: v for k, v in rec.items() if k != 'content_sha256'}, topology=le.TOPOLOGY_LOCAL))
        with mock.patch.object(le, 'latest_session', lambda home, name: (one_node, path)):
            with self.assertRaisesRegex(le.LocalRefused, 'three-node'):
                self.execute(['F01'], runner=runner)
        with le.Writer(self.home):                                           # another `odys` command holds the writer lock
            with self.assertRaisesRegex(le.LocalRefused, 'is held'):
                self.execute(['F01'], runner=runner)
        with mock.patch.object(factory_cli, 'tool_paths', mock.Mock(side_effect=factory_cli.FactoryRefused('kubectl /usr/local/bin/kubectl is not an executable file'))):
            with self.assertRaisesRegex(le.LocalRefused, 'kubectl') as e:
                self.execute(['F01'], runner=runner, tools=None)
        self.assertEqual(e.exception.code, le.EXIT_PREREQUISITE)

    def test_all_runs_the_fourteen_one_by_one_with_no_gate_of_a_person(self):
        runner, launched = self.recorder()
        out = self.execute(list(le.scenario_ids()), runner=runner)
        self.assertEqual(len(le.scenario_ids()), 14)
        self.assertEqual([a[a.index('--family') + 1] for a, _, _ in launched], list(le.scenario_ids()), 'sequential, one child each')
        self.assertEqual(out['status'], 'COMPLETE')
        self.assertTrue(all('--provider-opt-in' not in a and '--authorize' not in a for a, _, _ in launched))

    def test_the_bad_deploy_image_is_prepared_once_before_f06_and_ic1_and_never_for_a_plan(self):
        """The F06 / IC-1 bad image is built and verified on this cluster (prepare_images -> world_images.prepare_f06) before
        the first child; the child then checks the records again against the lab's nodes and kube-system UID."""
        seen = []
        runner, launched = self.recorder()
        out = self.execute(['F01', 'F06', 'IC-1'], runner=runner, prepare=lambda home, store, name, sc: seen.append(list(sc)) or {'f06': 'b'})
        self.assertEqual((seen, out['prepared']), ([['F06']], {'f06': 'b'}), 'prepared at the first scenario that needs it, then reused')
        self.assertEqual([a[a.index('--family') + 1] for a, _, _ in launched], ['F01', 'F06', 'IC-1'])
        self.execute(['F06'], runner=runner, plan_only=True, prepare=lambda *a: seen.append('plan'))
        self.assertEqual(len(seen), 1, 'a plan builds nothing')

    def test_a_bad_image_that_does_not_prepare_refuses_only_the_scenarios_that_need_it(self):
        """`odys run --all`: an F06 image preparation failure refuses F06 (and IC-1, tried again at its own turn) and the run
        goes on with every other scenario; it never aborts the invocation."""
        tried = []
        runner, launched = self.recorder()

        def refuse(home, store, name, sc):
            tried.append(list(sc))
            raise le.LocalRefused('the bad image does not verify')
        out = self.execute(['F06', 'F01', 'IC-1', 'F03'], runner=runner, prepare=refuse)
        self.assertEqual(tried, [['F06'], ['IC-1']])
        self.assertEqual([a[a.index('--family') + 1] for a, _, _ in launched], ['F01', 'F03'])
        rows = {r['scenario']: r for r in out['results']}
        self.assertEqual([r['scenario'] for r in out['results']], ['F06', 'F01', 'IC-1', 'F03'])
        for s in ('F06', 'IC-1'):
            self.assertEqual((rows[s]['outcome'], rows[s]['argv'], rows[s]['unsafe_cleanup']), ('REFUSED', None, False))
            self.assertIn('does not verify', rows[s]['reason'])
        self.assertEqual((rows['F01']['outcome'], rows['F03']['outcome']), ('VALID', 'VALID'))
        self.assertEqual((out['status'], out['not_launched']), ('REFUSED', []))

    def test_a_fresh_host_store_is_created_before_anything_is_written_under_it(self):
        """First run on a fresh host: the store directory does not exist. execute creates it (store.ensure) before it makes
        <store>/factory, so the child's own store.ensure finds a valid store, not a non-empty directory without STORE.json."""
        self.store = os.path.join(self.d, 'fresh', 'store')
        self.assertFalse(os.path.lexists(self.store))
        at_launch = []
        runner, launched = self.recorder(side=lambda fam: at_launch.append(store_mod.problems(self.store)))
        out = self.execute(['F01'], runner=runner)
        self.assertEqual((out['status'], at_launch), ('COMPLETE', [[]]))
        self.assertEqual(store_mod.ensure(self.store)['root'], self.store, 'the child would accept it')

    def test_prepare_images_creates_an_absent_store_before_the_f06_records(self):
        from factory import world_images
        store = os.path.join(self.d, 'fresh2', 'store')
        seen = []
        with mock.patch.object(world_images, 'cluster_facts', lambda ctx, kc: (['n1'], 'uid-1')), \
                mock.patch.object(world_images, 'prepare_f06', lambda st, *a, **k: seen.append(store_mod.problems(st)) or 'bound'):
            out = le.prepare_images(self.home, store, 'odys-local', ['F06'], log=lambda m: None, build_home=self.build.home)
        self.assertEqual((out, seen), ({'f06': 'bound'}, [[]]))

    def test_an_interruption_lets_the_child_finish_its_cleanup_and_launches_nothing_more(self):
        class Child:
            def __init__(self, argv, env, cwd):
                self.waits, self.killed = 0, False

            def wait(self):
                self.waits += 1
                if self.waits == 1:
                    raise KeyboardInterrupt          # Ctrl-C reaches both; the Factory stops the episode and cleans up (lifecycle S12)
                return 130

            def kill(self):
                self.killed = True
        made, streams = [], []
        with mock.patch.object(le.subprocess, 'Popen', lambda argv, env, cwd, stdout: streams.append(stdout) or made.append(Child(argv, env, cwd)) or made[-1]):
            with self.assertRaises(le.ChildInterrupted) as e:
                le._launch(['x'], env={}, cwd='/')
        self.assertEqual((e.exception.rc, made[0].waits, made[0].killed), (130, 2, False), 'waited for the child, never killed it')
        self.assertEqual(streams, [sys.stderr], 'the child talks to the operator on stderr: stdout stays one JSON document with --json')

        def interrupted(argv, env, cwd):
            raise le.ChildInterrupted(130)
        out = self.execute(['F01', 'F03'], runner=interrupted)
        self.assertEqual((out['status'], out['not_launched'], out['results'][0]['exit']), ('INTERRUPTED', ['F03'], 130))
        self.assertIn('RUN_FACTORY_INTERRUPTED', self.event_kinds())

    def test_the_adapter_creates_each_invocation_directory_and_reads_only_a_record_its_own_child_claimed(self):
        seen = []

        def child(argv, env, cwd):                       # the directory exists, empty and private, before the child starts
            d = argv[argv.index('--invocation-dir') + 1]
            seen.append((os.path.isdir(d) and not os.path.islink(d), os.listdir(d), stat.S_IMODE(os.lstat(d).st_mode)))
            self.child_record(argv)
            return 0
        self.assertEqual(self.execute(['F01'], runner=child)['status'], 'COMPLETE')
        self.assertEqual(seen, [(True, [], 0o700)])

        def foreign(argv, env, cwd):                     # another process claimed it and wrote its record; the child refused
            d = argv[argv.index('--invocation-dir') + 1]
            common.write_once(os.path.join(d, factory_cli.INVOCATION_CLAIM), {'pid': 1, 'ppid': 1}, mode=0o444)
            common.write_once(os.path.join(d, 'RESULT.json'), {'family': 'F01', 'attempts': [
                {'episode_id': 'ep-other', 'result': 'VALID_EPISODE', 'cleanup': 'FAILED_RESIDUE'}]}, mode=0o444)
            return 3
        for rc in (3, 0):
            with self.subTest(exit=rc):
                out = self.execute(['F01', 'F03'], runner=lambda a, env, cwd: foreign(a, env, cwd) and rc)
                r = out['results'][0]
                self.assertEqual((r['record'], r['episode_id'], r['result'], r['unsafe_cleanup']), (None, None, None, False),
                                 'nothing of the other process\'s record is attributed to this child')
                self.assertNotEqual(r['outcome'], 'VALID')
                self.assertIn('not claimed by this invocation', r['reason'])
                self.assertEqual(out['not_launched'], [], 'not a success: reported, and the next scenario runs')

    def test_without_a_record_the_runner_go_tells_a_refusal_from_a_failure_whose_cleanup_is_unknown(self):
        def child(rc, go):
            def run(argv, env, cwd):
                d = factory_cli.invocation_dir(argv[argv.index('--store') + 1], argv[argv.index('--invocation-dir') + 1])
                if go:                                   # the runner GO was given (fe.OPERATOR_GO beside the plan): it ran
                    run_dir = os.path.join(d, 'f01-a1', 'run')
                    os.makedirs(run_dir)
                    common.write_once(os.path.join(run_dir, 'OPERATOR-GO.json'), {'go': True}, mode=0o444)
                return rc
            return run
        cases = [((3, False), 'REFUSED', False, 'before the runner GO'),
                 ((1, False), 'FAILED', False, 'exit 1'),
                 ((3, True), 'FAILED', True, 'after the runner GO'),
                 ((1, True), 'FAILED', True, 'after the runner GO'),
                 ((-9, True), 'FAILED', True, 'cleanup is unknown')]
        for (rc, go), status, unsafe, word in cases:
            with self.subTest(exit=rc, go=go):
                out = self.execute(['F01', 'F03'], runner=child(rc, go))
                r = out['results'][0]
                self.assertEqual((out['status'], r['outcome'], r['unsafe_cleanup']), (status, status, unsafe))
                self.assertIn(word, r['reason'])
                self.assertEqual(out['not_launched'], ['F03'] if unsafe else [], 'an unknown cleanup ends the invocation')

    def test_a_host_hold_stops_the_launch_before_the_first_and_every_later_episode(self):
        hold = os.path.join(self.d, 'LIVE-HOLD')
        runner, launched = self.recorder(side=lambda fam: open(hold, 'w').close() if fam == 'F01' else None)
        with mock.patch.dict(os.environ, {'HOLD_FILES': hold}):
            out = self.execute(['F01', 'F03', 'F05'], runner=runner, clock=iter([NOW + 5, NOW + 6, NOW + 7]).__next__)
            self.assertEqual(([a[a.index('--family') + 1] for a, _, _ in launched], out['status'], out['not_launched']),
                             (['F01'], 'REFUSED', ['F03', 'F05']))
            self.assertIn('hold file', out['reason'])
            with self.assertRaisesRegex(le.LocalRefused, 'hold file'):
                self.execute(['F01'], runner=runner)
        self.assertEqual(len(launched), 1)

    def test_heavy_work_or_the_heavy_lock_stops_the_launch_before_the_first_and_every_later_episode(self):
        """The busy-host guard (formerly the pre-launch live_guard): no episode starts while a build, a Go test, npm, vitest or
        playwright runs, or while another process holds the shared heavy lock; checked before every launch."""
        loads = iter(['', '', 'heavy work is running: go test ./...'])
        runner, launched = self.recorder()
        out = self.execute(['F01', 'F03'], runner=runner, busy=lambda: next(loads), clock=iter([NOW + 5, NOW + 5, NOW + 6]).__next__)
        self.assertEqual(([a[a.index('--family') + 1] for a, _, _ in launched], out['status'], out['not_launched']),
                         (['F01'], 'REFUSED', ['F03']))
        self.assertIn('the host is busy', out['reason'])
        with self.assertRaisesRegex(le.LocalRefused, 'the host is busy.*go build'):
            self.execute(['F01'], runner=runner, busy=lambda: 'heavy work is running: go build ./cmd/arena-gate')
        self.assertEqual(len(launched), 1)

    def test_the_busy_host_scan_sees_a_long_command_line_whatever_columns_says(self):
        """ps cuts each line at the terminal width when COLUMNS is in the environment (pytest sets it); the scan asks for the
        whole line (-ww), so heavy work named past column 80 is still seen."""
        pad = '/' + 'x' * 120
        p = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(30)', pad, 'go vet ./...'])
        self.addCleanup(p.wait)
        self.addCleanup(p.kill)
        with mock.patch.dict(os.environ, {'COLUMNS': '20'}):
            for _ in range(50):
                busy = le.heavy_processes()
                if any(pad in b or 'go vet' in b for b in busy):
                    break
                time.sleep(0.1)
        self.assertTrue(any('python' in b and 'time.sleep(30)' in b for b in busy), busy)

    def test_the_busy_host_scan_names_heavy_work_and_fails_closed(self):
        table = '  1 /sbin/init\n 77 go test -timeout 30m ./...\n 78 node npm run build\n%d python3 x.py go build\n' % os.getpid()
        self.assertEqual(le.heavy_processes(lambda: table), ['go test -timeout 30m ./...', 'node npm run build'],
                         'this process itself is not counted')
        self.assertEqual(le.heavy_processes(lambda: '  1 /sbin/init\n'), [])

        def broken():
            raise OSError('no ps')
        self.assertTrue(le.heavy_processes(broken), 'a scan that cannot run reports the host as busy')
        lock = os.path.join(self.d, 'heavy.lock')
        self.assertFalse(le.heavy_lock_held(lock), 'no lock file: not held')
        open(lock, 'w').close()
        self.assertFalse(le.heavy_lock_held(lock))
        import fcntl
        with open(lock) as f:
            fcntl.flock(f, fcntl.LOCK_EX)
            self.assertTrue(le.heavy_lock_held(lock))
            with mock.patch.dict(os.environ, {'ODYS_HEAVY_LOCK': lock}), mock.patch.object(le, 'heavy_processes', lambda ps=None: []):
                self.assertIn('heavy lock', le.busy_host())
        with mock.patch.dict(os.environ, {'ODYS_HEAVY_LOCK': lock}), mock.patch.object(le, 'heavy_processes', lambda ps=None: ['go vet ./...']):
            self.assertIn('go vet', le.busy_host())
        with mock.patch.dict(os.environ, {'ODYS_HEAVY_LOCK': lock}), mock.patch.object(le, 'heavy_processes', lambda ps=None: []):
            self.assertEqual(le.busy_host(), '')

    def test_the_cluster_name_reaches_the_child(self):
        runner, launched = self.recorder()
        self.execute(['F01'], runner=runner)
        a = launched[0][0]
        self.assertEqual(a[a.index('--local-name') + 1], 'odys-local')
        seen = []

        def context(store, home, **kw):
            seen.append(kw.get('name'))
            raise factory_cli.FactoryRefused('stop here')
        with mock.patch.object(factory_cli, 'local_lab_context', context), \
                mock.patch.object(factory_cli, 'ensure_docker', lambda argv: None), \
                mock.patch.object(factory_cli, 'launch_children_problem', lambda: None):
            self.assertEqual(factory_cli.main(['--store', self.store, '--local-home', self.home, '--local-name', 'odys-local-2',
                                               'run', '--family', 'F01']), 3)
        self.assertEqual(seen, ['odys-local-2'], 'the child admits the cluster the adapter checked, never another')

    def test_sigterm_and_sighup_reach_the_child_which_is_waited_for_and_never_killed(self):
        for signum in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT):
            with self.subTest(signal=signum):
                class Child:
                    def __init__(self, argv, env, cwd, stdout):
                        self.waits, self.sent, self.killed = 0, [], False

                    def wait(self):
                        self.waits += 1
                        if self.waits == 1:
                            os.kill(os.getpid(), signum)     # to the adapter only (a service manager, a closed terminal)
                            os.kill(os.getpid(), signum)     # and again: still waited for
                        return 143

                    def send_signal(self, s):
                        self.sent.append(s)

                    def kill(self):
                        self.killed = True
                made = []
                before = {s: signal.getsignal(s) for s in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)}
                with mock.patch.object(le.subprocess, 'Popen', lambda *a, **k: made.append(Child(*a, **k)) or made[-1]):
                    with self.assertRaises(le.ChildInterrupted) as e:
                        le._launch(['x'], env={}, cwd='/')
                c = made[0]
                self.assertEqual((e.exception.rc, c.killed), (143, False), 'waited for its own exit, never killed')
                # SIGINT reaches the child through the process group; SIGTERM and SIGHUP sent to the adapter alone are passed on
                self.assertEqual(c.sent, [] if signum == signal.SIGINT else [signum, signum])
                self.assertEqual({s: signal.getsignal(s) for s in before}, before, 'the handlers are restored')

    def test_a_signal_before_the_child_started_is_passed_on_once_it_runs(self):
        class Child:
            def __init__(self, argv, env, cwd, stdout):
                self.sent = []

            def wait(self):
                return 143

            def send_signal(self, s):
                self.sent.append(s)
        made = []

        def popen(*a, **k):
            os.kill(os.getpid(), signal.SIGTERM)         # arrives while the child is being started
            made.append(Child(*a, **k))
            return made[-1]
        with mock.patch.object(le.subprocess, 'Popen', popen):
            with self.assertRaises(le.ChildInterrupted):
                le._launch(['x'], env={}, cwd='/')
        self.assertEqual(made[0].sent, [signal.SIGTERM])

    # ---- the child: factory_cli in this process, on the real admission, the real run_family and the real RESULT/exit
    def in_process(self, plan=None, run=None, gate=None, launch_problem=None):
        """A runner that is the child: factory_cli.main in this process, on the real local admission, with the episode-level
        doubles of test_seed_stream / test_zero_friction. Replaced (and only these): plan_episode, fe.run,
        scorecard, record_run_calibration, ensure_docker, launch_children_problem, the cluster command runner (FactoryHost);
        planner.consume_seed is spied on and runs for real. The clock is fixed, never advanced."""
        seen = {'consume_seed': [], 'scorecard': [], 'fe_run': [], 'authority': [], 'plan': [], 'context': [], 'writer_held': []}
        real_consume, real_ctx = factory_cli.planner.consume_seed, factory_cli.local_lab_context
        valid = {'outcome': 'COMPLETE', 'cleanup': {'status': 'CLEAN'}, 'episode_result': {'result': 'VALID_EPISODE'}}

        def plan_(lab, family, work, attempt, log=None, environment=None, plan_only=False):
            seen['lab'] = lab
            seen['plan'].append(family)
            if gate:
                raise factory_cli.FactoryRefused('host gate: %s' % gate)
            rd = os.path.join(self.store, 'runs', 'ep-%s' % family)
            os.makedirs(rd, exist_ok=True)
            spec = os.path.join(work, 'spec.json')
            os.makedirs(work, exist_ok=True)
            common.write_once(spec, {'family': family}, mode=0o444)
            return {'episode_id': 'ep-%s' % family, 'plan_sha256': 'p' * 64, 'plan_path': os.path.join(rd, 'PLAN.json'),
                    'preflight': {'verdict': 'VERIFIED', 'checks': []}, 'environment': {'cluster': {'uid': 'u'}},
                    'inputs': {'spec_sha256': 's', 'spec': spec}, 'selection': {'seed': 5, 'service_count': 16}}

        def run_(store, env, profile, spec, release, policy, plan_path, lifecycle_dir, world_access=None):
            seen['fe_run'].append({'store': store, 'spec': spec, 'release': release, 'world_access': world_access})
            open(os.path.join(os.path.dirname(plan_path), factory_cli.fe.OPERATOR_GO), 'w').close()
            return valid

        def consume(store, seed, ep, reason):
            seen['consume_seed'].append((store, seed, ep))
            return real_consume(store, seed, ep, reason)

        def card(prepared, rec, out_dir, store_root=None):
            seen['scorecard'].append({'rec': rec, 'store_root': store_root})
            return {'result': rec['episode_result']['result'], 'fault_manifestation': 'OBSERVED', 'cleanup': rec['cleanup']['status']}

        def ctx(*a, **kw):
            seen['context'].append(a[1])
            return real_ctx(*a, **kw)

        def runner(argv, env, cwd):
            self.assertEqual(argv[:5], [sys.executable, '-I', '-B', os.path.join(lab_env.REPO, 'factory', 'cli.py'), 'factory'])
            try:
                with le.Writer(self.home):
                    seen['writer_held'].append(False)
            except le.LocalRefused:
                seen['writer_held'].append(True)       # the adapter holds the local writer lock while the child runs
            with mock.patch.dict(os.environ, env), mock.patch.object(factory_cli, 'ensure_docker', lambda a: None), \
                    mock.patch.object(factory_cli, 'launch_children_problem', lambda: launch_problem), \
                    mock.patch.object(le, 'LocalSh', lambda kubeconfig: self.host), \
                    mock.patch.object(factory_cli, 'local_lab_context', ctx), \
                    mock.patch.object(factory_cli, 'plan_episode', plan or plan_), mock.patch.object(factory_cli.fe, 'run', run or run_), \
                    mock.patch.object(factory_cli.planner, 'consume_seed', consume), \
                    mock.patch.object(factory_cli, 'scorecard', card), \
                    mock.patch.object(factory_cli, 'record_run_calibration', lambda *a, **k: seen.setdefault('calibration', []).append(a[1]['episode_id'])), \
                    mock.patch.object(factory_cli.time, 'time', lambda: NOW + 5):
                rc = factory_cli.main(argv[5:])
            seen.setdefault('rc', []).append(rc)
            return rc
        return runner, seen

    def test_local_run_reaches_the_authoritative_factory_runner_for_f01_f03_f05(self):
        runner, seen = self.in_process()
        out = self.execute(['F01', 'F03', 'F05'], runner=runner)
        self.assertEqual((seen['rc'], out['status']), ([0, 0, 0], 'COMPLETE'), out)
        self.assertEqual(seen['lab']['profile'], 'LOCAL')
        self.assertEqual(seen['context'], [os.path.abspath(self.home)] * 3, 'every child admits the cluster again (local_lab_context)')
        self.assertEqual(seen['plan'], ['F01', 'F03', 'F05'], 'every child plans its own episode (host gate, capacity, seed)')
        self.assertEqual(seen['writer_held'], [True] * 3, 'the local writer lock is held around each child, which does not take it again')
        self.assertEqual([r['release'] for r in seen['fe_run']], [self.build.release] * 3, 'the build of this checkout')
        self.assertEqual([r['store'] for r in seen['fe_run']], [self.store] * 3, 'fe.run is the episode runner, on the operator store')
        self.assertEqual([r['spec'] for r in seen['fe_run']], [{'family': f} for f in ('F01', 'F03', 'F05')])
        self.assertEqual({(type(r['world_access']).__name__, r['world_access'].home, r['world_access'].name) for r in seen['fe_run']},
                         {('WorldRbac', self.home, le.DEFAULT_NAME)}, 'every episode grants and removes its world\'s executor RBAC')
        self.assertEqual({type(r['world_access'].writer).__name__ for r in seen['fe_run']}, {'_InheritedWriter'},
                         'under the writer lock execute holds for the child (ODYS_LOCAL_WRITER_FD), not a second one')
        self.assertEqual(seen['consume_seed'], [(self.store, 5, 'ep-%s' % f) for f in ('F01', 'F03', 'F05')],
                         'the seed reconciliation is the planner\'s own ledger')
        self.assertEqual([c['rec']['cleanup']['status'] for c in seen['scorecard']], ['CLEAN'] * 3)
        self.assertEqual(seen['calibration'], ['ep-F01', 'ep-F03', 'ep-F05'])
        for r in out['results']:
            res = common.read_json(r['record'])
            self.assertEqual((res['family'], res['attempts'][0]['result'], bool(res['attempts'][0]['seed_reconciliation'])),
                             (r['scenario'], 'VALID_EPISODE', True), 'the adapter read the Factory\'s own RESULT record of that child')
        self.assertEqual(len({os.path.dirname(r['record']) for r in out['results']}), 3, 'three children in one second, three records')

    def test_local_run_refusals_inside_the_factory_child(self):
        runner, seen = self.in_process()
        out = self.execute(['F01'], runner=runner, plan_only=True)
        self.assertEqual((seen['fe_run'], out['status']), ([], 'PLANNED'), 'with --plan-only nothing runs')
        runner, seen = self.in_process(gate='memory below the policy floor')
        out = self.execute(['F01', 'F03'], runner=runner)
        self.assertEqual((seen['rc'], seen['fe_run'], out['status'], out['not_launched']), ([3, 3], [], 'REFUSED', []),
                         'the Factory host gate governs, per episode')
        runner, seen = self.in_process(launch_problem='a child process is running')
        out = self.execute(['F01'], runner=runner)
        self.assertEqual((seen['rc'], seen['fe_run'], out['status']), ([3], [], 'REFUSED'))
        self.host.clusters['odys-local']['uid'] = 'a-replaced-cluster'           # the same name, not the cluster odys created
        runner, seen = self.in_process()
        out = self.execute(['F01'], runner=runner)
        self.assertEqual((seen['rc'], seen['fe_run'], out['status']), ([3], [], 'REFUSED'), 'a replaced cluster is not admitted')
        self.assertNotIn('lab', seen)

    def test_a_missing_build_or_an_unusable_policy_refuses_inside_the_child(self):
        bad = os.path.join(self.d, 'policy.json')
        pol = safety_policy.load()
        pol['limits']['guard']['ceilings']['ingress']['value'] = 0
        common.write_once(bad, pol, mode=0o600)
        for var, val in (('ODYS_BUILD_HOME', os.path.join(self.d, 'no-build')), ('ODYS_SAFETY_POLICY', bad)):
            with self.subTest(var), mock.patch.dict(os.environ, {var: val}):
                runner, seen = self.in_process()
                out = self.execute(['F01'], runner=runner)
                self.assertEqual((seen['rc'], seen['fe_run'], out['status']), ([3], [], 'REFUSED'), '%s: nothing runs' % var)
                self.assertNotIn('lab', seen)

        def no_capacity(lab, family, *a, **kw):
            raise factory_cli.FactoryRefused('cluster capacity: the nodes cannot be read')
        runner, seen = self.in_process(plan=no_capacity)
        out = self.execute(['F01', 'F03'], runner=runner)
        self.assertEqual((seen['rc'], seen['fe_run'], out['status'], out['not_launched']), ([3, 3], [], 'REFUSED', []))


    # ---- the campaign record, resume, post-seal
    def post_sealer(self, fail=()):
        """A post-seal double: records each call and what the episode's record said at that moment."""
        calls = []

        def post_seal(base, cstore, record, cid, ep, root, approve_high=None, mode=None):
            rec = common.read_json(record)
            entry = next(e for e in rec['episodes'] if e['episode_id'] == ep)
            calls.append({'base': base, 'cstore': cstore, 'record': record, 'cid': cid, 'ep': ep, 'root': root, 'approve_high': approve_high,
                          'mode': mode,
                          'entry': (entry['outcome'], entry['result'], entry['cleanup'], (entry['post_seal'] or {}).get('status'))})
            if ep in fail:
                raise RuntimeError('evidence pack refused')
            return {'status': 'DONE', 'out': le.post_seal_dir(root, cid)}
        return post_seal, calls

    def test_the_campaign_record_holds_its_settings_every_episode_and_its_post_seal(self):
        runner, launched = self.recorder({'F03': (3, 'INVALID_EPISODE', 'CLEAN')})
        root = os.path.join(self.d, 'post-seal')
        ps, calls = self.post_sealer(fail=('ep-F05',))
        out = self.execute(['F01', 'F03', 'F05'], runner=runner, post_seal_root=root, post_seal_fn=ps, approve_high='auto', profile='medium')
        rec = common.read_json(out['campaign'])
        self.assertEqual(out['campaign'], os.path.join(self.store, 'campaigns', out['campaign_id'], 'CAMPAIGN.json'))
        self.assertRegex(out['campaign_id'], le.CAMPAIGN_ID_RE)
        self.assertEqual((rec['schema'], rec['campaign_id'], rec['profile'], rec['mode'], rec['approve_high'], rec['plan_only'], rec['scenarios']),
                         (le.CAMPAIGN_SCHEMA, out['campaign_id'], 'medium', 'auto', 'auto', False, ['F01', 'F03', 'F05']))
        self.assertEqual((rec['status'], out['status']), ('FAILED', 'FAILED'))
        self.assertEqual([(e['scenario'], e['outcome'], e['result'], e['cluster'], e['episode_id']) for e in rec['episodes']],
                         [('F01', 'VALID', 'VALID_EPISODE', 'odys-local', 'ep-F01'), ('F03', 'FAILED', 'INVALID_EPISODE', 'odys-local', 'ep-F03'),
                          ('F05', 'VALID', 'VALID_EPISODE', 'odys-local', 'ep-F05')])
        self.assertEqual(rec['episodes'][0]['run_dir'], os.path.join(self.store, 'runs', 'ep-F01'))
        self.assertEqual([c['ep'] for c in calls], ['ep-F01', 'ep-F05'], 'post-seal only for a valid episode (VALID_EPISODE, CLEAN)')
        self.assertEqual({c['entry'] for c in calls}, {('VALID', 'VALID_EPISODE', 'CLEAN', 'RUNNING')},
                         'post-seal starts only after the child ended with its sealed, valid record')
        self.assertEqual({(c['base'], c['cstore'], c['root'], c['approve_high']) for c in calls},
                         {(os.path.abspath(self.store), os.path.abspath(self.store), root, 'auto')})
        self.assertEqual([e['post_seal']['status'] if e['post_seal'] else None for e in rec['episodes']], ['DONE', None, 'FAILED'])
        self.assertIn('evidence pack refused', rec['episodes'][2]['post_seal']['reason'])
        self.assertEqual((rec['post_seal'], rec['post_seal_dir']), ({'DONE': 1, 'FAILED': 1}, le.post_seal_dir(root, out['campaign_id'])))
        self.assertEqual(len(launched), 3, 'a post-seal failure stops nothing')
        self.assertEqual([a[-2:] for a, _, _ in launched], [['--approve-high', 'auto']] * 3, 'the flag reaches each child by argument')
        plan = self.execute(['F01'], runner=runner, plan_only=True, post_seal_root=root, post_seal_fn=ps)
        self.assertEqual((plan['status'], len(calls)), ('PLANNED', 2), 'a plan has no post-seal')
        with self.assertRaisesRegex(le.LocalRefused, 'post-seal root') as e:
            self.execute(['F01'], runner=runner, post_seal_root=os.path.join(self.store, 'out'), post_seal_fn=ps)
        self.assertEqual(e.exception.code, 64)
        nothing = self.execute(['F01'], runner=runner)
        self.assertEqual(common.read_json(nothing['campaign'])['episodes'][0]['post_seal']['status'], 'NOT_RUN')

    def test_the_campaign_records_the_memory_balloon_of_every_episode_admitted_or_refused(self):
        """Measured at admission, recorded in CAMPAIGN.json either way: the child's own admission record when it wrote one,
        else the measurement taken at the launch (a child refused before its record, e.g. by an inflated balloon)."""
        admitted = {'present': True, 'reported': True, 'size_gib': 0.0, 'inflated': False, 'decision': 'ADMIT',
                    'reason': 'the memory balloon is not inflated', 'measured_at': 'admission'}
        inflated = {'present': True, 'reported': True, 'size_gib': 3.0, 'inflated': True, 'decision': 'REFUSE',
                    'reason': 'the memory balloon is inflated: 3.00 GiB now', 'measured_at': 'campaign launch'}

        def runner(argv, env, cwd):
            fam = argv[argv.index('--family') + 1]
            if fam == 'F03':
                return 3                                          # refused before its record: nothing ran
            d = factory_cli.invocation_dir(argv[argv.index('--store') + 1], argv[argv.index('--invocation-dir') + 1])
            common.write_once(os.path.join(d, 'RESULT.json'), {'family': fam, 'attempts': [
                {'attempt': 1, 'episode_id': 'ep-' + fam, 'result': 'VALID_EPISODE', 'cleanup': 'CLEAN', 'balloon': admitted}]}, mode=0o444)
            return 0
        out = self.execute(['F01', 'F03'], runner=runner, balloon=lambda: dict(inflated))
        eps = {e['scenario']: e for e in common.read_json(out['campaign'])['episodes']}
        self.assertEqual((eps['F01']['outcome'], eps['F01']['balloon']), ('VALID', admitted))
        self.assertEqual((eps['F03']['outcome'], eps['F03']['balloon']), ('REFUSED', inflated))
        with mock.patch('factory.host_capacity.probe', lambda: {'balloon_present': True, 'balloon_now_gib': None}):
            b = le.balloon_at_launch()
        self.assertEqual((b['decision'], b['unreported_setting'], b['measured_at']), ('REFUSE', 'refuse', 'campaign launch'))
        with mock.patch('factory.host_capacity.probe', mock.Mock(side_effect=OSError('no /proc'))):
            self.assertEqual(le.balloon_at_launch()['decision'], 'NOT_VERIFIED')

    def test_resume_continues_an_interrupted_campaign_and_skips_the_finished_episodes(self):
        runner, launched = self.recorder()

        def interrupt_at_f03(argv, env, cwd):
            if argv[argv.index('--family') + 1] == 'F03':
                raise le.ChildInterrupted(130)
            return runner(argv, env, cwd)
        ps, calls = self.post_sealer()
        root = os.path.join(self.d, 'post-seal')
        out = self.execute(['F01', 'F03', 'F05'], runner=interrupt_at_f03, mode='observe', post_seal_root=root, post_seal_fn=ps)
        rec = common.read_json(out['campaign'])
        self.assertEqual((out['status'], rec['status'], out['not_launched'], rec['not_launched']), ('INTERRUPTED', 'INTERRUPTED', ['F05'], ['F05']))
        self.assertEqual([e['outcome'] for e in rec['episodes']], ['VALID', 'INTERRUPTED', 'NOT_LAUNCHED'])
        launched.clear()
        with self.assertRaisesRegex(le.LocalRefused, 'not a campaign id') as e:
            self.execute(None, runner=runner, resume='../x')
        self.assertEqual(e.exception.code, 64)
        with self.assertRaisesRegex(le.LocalRefused, 'no readable record'):
            self.execute(None, runner=runner, resume='campaign-20000101T000000Z')
        again = self.execute(None, runner=runner, resume=out['campaign_id'], post_seal_root=root, post_seal_fn=ps)
        self.assertEqual((again['campaign_id'], again['campaign'], again['resumed'], again['status']), (out['campaign_id'], out['campaign'], True, 'COMPLETE'))
        self.assertEqual([a[a.index('--family') + 1] for a, _, _ in launched], ['F03', 'F05'], 'F01 finished: not launched again')
        self.assertEqual({a[a.index('--mode') + 1] for a, _, _ in launched}, {'observe'}, "the campaign's own settings")
        rec = common.read_json(out['campaign'])
        self.assertEqual([e['outcome'] for e in rec['episodes']], ['VALID'] * 3)
        self.assertEqual([x['outcome'] for x in rec['episodes'][1]['earlier']], ['INTERRUPTED'], 'the interrupted try is kept')
        self.assertEqual(len(rec['resumed_at']), 1)
        self.assertEqual([c['ep'] for c in calls], ['ep-F01', 'ep-F03', 'ep-F05'], 'each valid episode post-sealed once')
        launched.clear()
        done = self.execute(None, runner=runner, resume=out['campaign_id'])
        self.assertEqual((launched, done['status'], done['results']), ([], 'COMPLETE', []), 'nothing left to launch')

    def test_a_stop_between_episodes_is_recorded_and_a_resume_after_it_is_cleared_continues(self):
        def latch(fam):
            open(store_mod.paths(self.store)['stop'], 'w').close()
        runner, launched = self.recorder(side=latch)
        out = self.execute(['F01', 'F03'], runner=runner)
        rec = common.read_json(out['campaign'])
        self.assertEqual((rec['status'], rec['not_launched'], [e['outcome'] for e in rec['episodes']]), ('REFUSED', ['F03'], ['VALID', 'NOT_LAUNCHED']))
        self.assertIn('STOP latch', rec['reason'])
        with self.assertRaisesRegex(le.LocalRefused, 'STOP'):
            self.execute(None, runner=runner, resume=out['campaign_id'])
        os.remove(store_mod.paths(self.store)['stop'])
        runner, launched = self.recorder()
        again = self.execute(None, runner=runner, resume=out['campaign_id'])
        self.assertEqual(([a[a.index('--family') + 1] for a, _, _ in launched], again['status']), (['F03'], 'COMPLETE'))

    def test_a_ctrl_c_during_post_seal_is_recorded_and_the_resume_runs_it(self):
        runner, launched = self.recorder()
        root = os.path.join(self.d, 'post-seal')

        def cut(*a, **kw):
            raise KeyboardInterrupt
        out = self.execute(['F01', 'F03'], runner=runner, post_seal_root=root, post_seal_fn=cut)
        rec = common.read_json(out['campaign'])
        self.assertEqual((out['status'], len(launched), out['not_launched']), ('INTERRUPTED', 1, ['F03']))
        self.assertEqual((rec['episodes'][0]['outcome'], rec['episodes'][0]['post_seal']['status']), ('VALID', 'NOT_RUN'))
        ps, calls = self.post_sealer()
        again = self.execute(None, runner=runner, resume=out['campaign_id'], post_seal_root=root, post_seal_fn=ps)
        self.assertEqual(([c['ep'] for c in calls], again['status']), (['ep-F01', 'ep-F03'], 'COMPLETE'))

    def test_a_failed_post_seal_is_not_a_complete_campaign_and_a_resume_retries_it(self):
        runner, launched = self.recorder()
        root = os.path.join(self.d, 'post-seal')
        ps, calls = self.post_sealer(fail=('ep-F03',))
        out = self.execute(['F01', 'F03'], runner=runner, post_seal_root=root, post_seal_fn=ps)
        self.assertEqual(out['status'], 'POST_SEAL_FAILED')
        self.assertIn('F03', out['reason'])
        self.assertEqual([e['outcome'] for e in common.read_json(out['campaign'])['episodes']], ['VALID', 'VALID'], 'the results stand')
        ps2, calls2 = self.post_sealer()
        launched.clear()
        again = self.execute(None, runner=runner, resume=out['campaign_id'], post_seal_root=root, post_seal_fn=ps2)
        self.assertEqual(([c['ep'] for c in calls2], launched, again['status']), (['ep-F03'], [], 'COMPLETE'))

    def test_the_campaign_mode_reaches_the_post_seal_governance_by_argument(self):
        runner, _ = self.recorder()
        ps, calls = self.post_sealer()
        self.execute(['F01'], runner=runner, mode='observe', post_seal_root=os.path.join(self.d, 'ps'), post_seal_fn=ps)
        self.assertEqual([c['mode'] for c in calls], ['observe'])
        steps = dict(le.post_seal_steps(self.store, '/r/CAMPAIGN.json', 'ep-1', '/o', approve_high='auto', mode='observe'))
        self.assertEqual(steps['run'][-4:], ['--approve-high', 'auto', '--mode', 'observe'])

    def test_the_live_record_reaches_the_post_seal_evaluator_as_a_separate_input(self):
        """The live loop writes <post-seal dir>/live/<ep>/LIVE-LOOP.json (INTERFACES §5): run-seq gets the live root, which it
        hands to the evaluator only; the evidence step never sees it."""
        steps = dict(le.post_seal_steps(self.store, '/r/CAMPAIGN.json', 'ep-1', '/o/c', mode='auto'))
        run = steps['run']
        self.assertEqual(run[run.index('--live-root') + 1], '/o/c/live')
        self.assertNotIn('--live-root', steps['evidence'])
        self.assertLess(run.index('--live-root'), run.index('--mode'))

    def test_a_resumed_scenario_refused_at_preparation_keeps_its_earlier_attempt(self):
        def interrupt(argv, env, cwd):
            raise le.ChildInterrupted(130)
        out = self.execute(['F06'], runner=interrupt)

        def refuse(*a):
            raise le.LocalRefused('no image builder')
        again = self.execute(None, runner=interrupt, resume=out['campaign_id'], prepare=refuse)
        e = common.read_json(again['campaign'])['episodes'][0]
        self.assertEqual((e['outcome'], [x['outcome'] for x in e.get('earlier', [])]), ('REFUSED', ['INTERRUPTED']))

    def test_a_post_seal_root_reached_through_a_symlink_into_the_store_is_refused(self):
        os.makedirs(os.path.join(self.store, 'x'), exist_ok=True)
        link = os.path.join(self.d, 'ps-link')
        os.symlink(os.path.join(self.store, 'x'), link)
        runner, launched = self.recorder()
        with self.assertRaisesRegex(le.LocalRefused, 'post-seal root') as e:
            self.execute(['F01'], runner=runner, post_seal_root=link)
        self.assertEqual((e.exception.code, launched), (64, []))

    def test_post_seal_is_done_only_with_both_scorecards(self):
        self.execute(['F01'], runner=self.recorder()[0])
        root = os.path.join(self.d, 'ps')
        seen = []

        def launch(write):
            def run(argv, stdout, cwd):
                seen.append(argv)
                out = argv[argv.index('--out') + 1]
                if write and argv[3].endswith('pipeline.py'):
                    os.makedirs(os.path.join(out, 'ep-1'), exist_ok=True)
                    for f in ('ep-1/SCORECARD.json', 'CAMPAIGN-SCORECARD.json'):
                        with open(os.path.join(out, f), 'w') as fh:
                            fh.write('{}')
                return 0
            return run
        res = le.post_seal(self.store, self.store, '/r/CAMPAIGN.json', 'campaign-20270101T000000Z', 'ep-1', root, launch=launch(False))
        self.assertEqual((res['status'], res['step']), ('FAILED', 'run'))
        self.assertIn('no scorecard', res['reason'])
        res = le.post_seal(self.store, self.store, '/r/CAMPAIGN.json', 'campaign-20270101T000000Z', 'ep-1', root, launch=launch(True),
                           mode='auto')
        self.assertEqual(res['status'], 'DONE')
        self.assertEqual(seen[-1][-2:], ['--mode', 'auto'])
        self.assertEqual(res['report']['status'], 'NOT_RUN', 'no Brain sequence: no incident report step')
        self.assertNotIn('pid', res['report'])

    def _post_seal_with_report(self, report, scorecards=True):
        """post_seal into a fresh root with a fake launcher: the run step writes the Brain sequence (and the scorecards);
        the report step goes to `report(argv, stdout, cwd)` (the detached launcher: it returns a pid, it never waits)."""
        seen, started = [], []

        def run(argv, stdout, cwd):
            seen.append(argv)
            if argv[3].endswith('pipeline.py'):
                out = argv[argv.index('--out') + 1]
                os.makedirs(os.path.join(out, 'ep-1', 'brain'), exist_ok=True)
                for f in ('ep-1/brain/sequence.json',) + (('ep-1/SCORECARD.json', 'CAMPAIGN-SCORECARD.json') if scorecards else ()):
                    with open(os.path.join(out, f), 'w') as fh:
                        fh.write('{}')
            return 0

        def detached(argv, stdout, cwd):
            started.append((argv, list(seen)))
            return report(argv, stdout, cwd)
        res = le.post_seal(self.store, self.store, '/r/CAMPAIGN.json', 'campaign-20270101T000000Z', 'ep-1',
                           tempfile.mkdtemp(prefix='ps-', dir=self.d), launch=run, mode='auto', report_launch=detached)
        return res, seen, started

    def test_the_incident_report_step_is_started_detached_after_the_evaluator_and_recorded_apart(self):
        res, seen, started = self._post_seal_with_report(lambda argv, stdout, cwd: 4242)
        self.assertEqual([os.path.basename(a[3]) for a in seen], ['evidence_pack.py', 'pipeline.py'], 'post_seal never waits for it')
        argv, before = started[0]
        self.assertEqual([os.path.basename(a[3]) for a in before], ['evidence_pack.py', 'pipeline.py'])
        self.assertEqual(argv[-4:], ['--post-seal', res['out'], '--episode', 'ep-1'])
        self.assertEqual(argv[:3], [sys.executable, '-I', '-B'])
        self.assertTrue(argv[3].endswith('incident_report.py'))
        self.assertEqual(res['status'], 'DONE')
        self.assertEqual((res['report']['status'], res['report']['pid'], res['report']['reason']), ('STARTED', 4242, ''))
        self.assertEqual(res['report']['log'], os.path.join(res['out'], 'logs', 'ep-1.report.log'))
        self.assertEqual(res['report']['dir'], os.path.join(res['out'], 'reports', 'ep-1'))
        self.assertNotIn('report', res['logs'], 'the report log is not one of the pipeline steps')

    def test_a_report_step_that_cannot_start_never_changes_the_post_seal_status(self):
        def refuse(argv, stdout, cwd):
            raise OSError('no exec')
        res, _, _ = self._post_seal_with_report(refuse)
        self.assertEqual((res['status'], res['step'], res['reason']), ('DONE', None, ''))
        self.assertEqual(res['report']['status'], 'FAILED')
        self.assertIn('no exec', res['report']['reason'])
        res, _, _ = self._post_seal_with_report(refuse, scorecards=False)
        self.assertEqual((res['status'], res['step'], res['report']['status']), ('FAILED', 'run', 'FAILED'))

    def test_an_interrupt_while_the_report_step_starts_keeps_the_finished_post_seal(self):
        def ctrl_c(argv, stdout, cwd):
            raise KeyboardInterrupt
        with self.assertRaises(le.PostSealInterrupted) as e:
            self._post_seal_with_report(ctrl_c)
        self.assertIsInstance(e.exception, KeyboardInterrupt, 'the campaign still stops')
        self.assertEqual(e.exception.result['status'], 'DONE')
        self.assertEqual(e.exception.result['report']['status'], 'NOT_RUN')
        self.assertIn('interrupted', e.exception.result['report']['reason'])

    def test_an_interrupt_after_a_finished_post_seal_never_turns_it_into_not_run(self):
        runner, launched = self.recorder()
        root = os.path.join(self.d, 'post-seal')

        def done_then_cut(base, cstore, record, cid, ep, root, approve_high=None, mode=None):
            raise le.PostSealInterrupted({'status': 'DONE', 'out': le.post_seal_dir(root, cid),
                                          'report': {'status': 'NOT_RUN', 'reason': 'interrupted before the report step started'}})
        out = self.execute(['F01', 'F03'], runner=runner, post_seal_root=root, post_seal_fn=done_then_cut)
        rec = common.read_json(out['campaign'])
        self.assertEqual((out['status'], len(launched)), ('INTERRUPTED', 1))
        self.assertEqual((rec['episodes'][0]['outcome'], rec['episodes'][0]['post_seal']['status']), ('VALID', 'DONE'))
        ps, calls = self.post_sealer()
        self.execute(None, runner=runner, resume=out['campaign_id'], post_seal_root=root, post_seal_fn=ps)
        self.assertEqual([c['ep'] for c in calls], ['ep-F03'], 'the finished post-seal (and its evaluator) is not run again')

    def test_a_sigterm_while_the_report_step_starts_is_recorded_as_that_signal(self):
        def term(argv, stdout, cwd):
            raise le.Terminated(signal.SIGTERM)
        with self.assertRaises(le.PostSealInterrupted) as e:
            self._post_seal_with_report(term)
        self.assertEqual(e.exception.signum, signal.SIGTERM)
        self.assertEqual(e.exception.result['status'], 'DONE')
        runner, _ = self.recorder()
        root = os.path.join(self.d, 'post-seal')

        def done_then_term(base, cstore, record, cid, ep, root, approve_high=None, mode=None):
            raise le.PostSealInterrupted({'status': 'DONE', 'out': le.post_seal_dir(root, cid)}, signal.SIGTERM)
        out = self.execute(['F01', 'F03'], runner=runner, post_seal_root=root, post_seal_fn=done_then_term)
        self.assertEqual(out['status'], 'INTERRUPTED')
        self.assertIn('signal 15', out['reason'])
        self.assertNotIn('Ctrl-C', out['reason'])

    # ---- episode science (Q1/Q2) of every `odys run` campaign
    def scientist(self, fail=None):
        """An episode-science double: records each call and the post-seal state of every episode at that moment."""
        calls = []

        def science(base, record, out_dir, watch):
            rec = common.read_json(record)
            calls.append({'base': base, 'record': record, 'out_dir': out_dir, 'watch': watch,
                          'post_seal': [(e['scenario'], (e.get('post_seal') or {}).get('status')) for e in rec['episodes']],
                          'state': (rec.get('episode_science') or {}).get('status')})
            if fail:
                raise fail
            return {'status': 'OK', 'path': os.path.join(out_dir, 'episode-science'), 'q1': {'INVALID': 1, 'VALID': 1},
                    'q2': {'REFUSE': 2}, 'episodes': 2}
        return science, calls

    def test_episode_science_runs_once_per_campaign_after_the_last_post_seal(self):
        runner, launched = self.recorder({'F03': (3, 'INVALID_EPISODE', 'CLEAN')})
        root = os.path.join(self.d, 'post-seal')
        ps, _ = self.post_sealer()
        sci, calls = self.scientist()
        out = self.execute(['F01', 'F03', 'F05'], runner=runner, post_seal_root=root, post_seal_fn=ps, science_fn=sci)
        psd = le.post_seal_dir(os.path.realpath(root), out['campaign_id'])
        self.assertEqual(len(calls), 1, 'once per campaign')
        self.assertEqual(calls[0]['post_seal'], [('F01', 'DONE'), ('F03', None), ('F05', 'DONE')], 'after the last post-seal')
        self.assertEqual((calls[0]['base'], calls[0]['record'], calls[0]['out_dir'], calls[0]['state']),
                         (os.path.abspath(self.store), out['campaign'], psd, 'RUNNING'))
        self.assertIn(store_mod.paths(self.store)['stop'], calls[0]['watch'])
        self.assertIn(le.home_paths(self.home)['stop'], calls[0]['watch'])
        rec = common.read_json(out['campaign'])
        self.assertEqual(rec['episode_science'], dict(out['episode_science']))
        self.assertEqual((rec['episode_science']['status'], rec['episode_science']['path']), ('OK', os.path.join(psd, 'episode-science')))
        # a resume that launches nothing does not run it again; a plan never runs it
        self.execute(None, runner=runner, resume=out['campaign_id'], post_seal_root=root, post_seal_fn=ps, science_fn=sci)
        self.assertEqual(len(calls), 1)
        self.execute(['F01'], runner=runner, plan_only=True, post_seal_root=root, post_seal_fn=ps, science_fn=sci)
        self.assertEqual(len(calls), 1)

    def test_episode_science_waits_for_the_final_set_and_a_resume_runs_it(self):
        runner, _ = self.recorder()

        def interrupt_at_f03(argv, env, cwd):
            if argv[argv.index('--family') + 1] == 'F03':
                raise le.ChildInterrupted(130)
            return runner(argv, env, cwd)
        root = os.path.join(self.d, 'post-seal')
        ps, _ = self.post_sealer()
        sci, calls = self.scientist()
        out = self.execute(['F01', 'F03'], runner=interrupt_at_f03, post_seal_root=root, post_seal_fn=ps, science_fn=sci)
        self.assertEqual((out['status'], calls), ('INTERRUPTED', []))
        self.assertEqual(common.read_json(out['campaign'])['episode_science']['status'], 'NOT_RUN')
        again = self.execute(None, runner=runner, resume=out['campaign_id'], post_seal_root=root, post_seal_fn=ps, science_fn=sci)
        self.assertEqual((again['status'], len(calls)), ('COMPLETE', 1))
        self.assertEqual(calls[0]['post_seal'], [('F01', 'DONE'), ('F03', 'DONE')])
        # a step that did not run to its end (here: interrupted) runs again on the next resume
        rec = common.read_json(out['campaign'])
        rec['episode_science'] = {'status': 'INTERRUPTED'}
        os.chmod(out['campaign'], 0o600)
        with open(out['campaign'], 'w') as f:
            json.dump(rec, f)
        self.execute(None, runner=runner, resume=out['campaign_id'], post_seal_root=root, post_seal_fn=ps, science_fn=sci)
        self.assertEqual(len(calls), 2)

    def test_a_resume_that_reruns_a_post_seal_runs_the_episode_science_again(self):
        runner, launched = self.recorder()
        root = os.path.join(self.d, 'post-seal')
        failing, _ = self.post_sealer(fail=('ep-F05',))
        sci, calls = self.scientist()
        out = self.execute(['F01', 'F05'], runner=runner, post_seal_root=root, post_seal_fn=failing, science_fn=sci)
        self.assertEqual((out['status'], len(calls)), ('POST_SEAL_FAILED', 1))
        self.assertEqual(calls[0]['post_seal'], [('F01', 'DONE'), ('F05', 'FAILED')])
        # the resume launches no episode; it re-runs F05's post-seal, so Q1/Q2 are computed again over its output
        ps, ps_calls = self.post_sealer()
        n = len(launched)
        again = self.execute(None, runner=runner, resume=out['campaign_id'], post_seal_root=root, post_seal_fn=ps, science_fn=sci)
        self.assertEqual((again['status'], len(launched), [c['ep'] for c in ps_calls]), ('COMPLETE', n, ['ep-F05']))
        self.assertEqual(len(calls), 2)
        self.assertEqual(calls[1]['post_seal'], [('F01', 'DONE'), ('F05', 'DONE')])
        self.assertEqual(common.read_json(out['campaign'])['episode_science']['status'], 'OK')
        # nothing left to re-run: the next resume leaves it as it is
        self.execute(None, runner=runner, resume=out['campaign_id'], post_seal_root=root, post_seal_fn=ps, science_fn=sci)
        self.assertEqual(len(calls), 2)

    def test_an_episode_science_failure_never_changes_the_campaign(self):
        runner, _ = self.recorder()
        root = os.path.join(self.d, 'post-seal')
        ps, _ = self.post_sealer()
        for fail, status in ((RuntimeError('provider exploded'), 'FAILED'), (KeyboardInterrupt(), 'INTERRUPTED'),
                             (le.ChildInterrupted(130), 'INTERRUPTED')):
            with self.subTest(status=status, fail=type(fail).__name__):
                sci, calls = self.scientist(fail=fail)
                out = self.execute(['F01'], runner=runner, post_seal_root=root, post_seal_fn=ps, science_fn=sci)
                rec = common.read_json(out['campaign'])
                self.assertEqual((out['status'], rec['status'], len(calls)), ('COMPLETE', 'COMPLETE', 1))
                self.assertEqual(rec['episode_science']['status'], status)

    def test_the_run_summary_shows_the_episode_science(self):
        import importlib.util
        spec = importlib.util.spec_from_file_location('odys_local_summary', os.path.join(lab_env.REPO, 'apps', 'odys-cli', 'odys_local.py'))
        cli = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(cli)
        out = {'status': 'COMPLETE', 'campaign_id': 'c1', 'resumed': False, 'execution': 'BOUNDED', 'clusters': ['odys-local'],
               'profile': 'small-sparse', 'mode': 'shadow', 'approve_high': None, 'reason': '', 'results': [], 'not_launched': [],
               'campaign': '/s/CAMPAIGN.json', 'post_seal_dir': None}
        counts = dict(out, episode_science={'status': 'OK', 'episodes': 2, 'q1': {'INVALID': 1, 'VALID': 1}, 'q2': {},
                                            'path': '/p/episode-science'})
        self.assertIn('Episode science (Q1/Q2): OK, 2 episodes, Q1 INVALID 1, VALID 1, Q2 -  /p/episode-science',
                      cli._human('run', counts))
        reason = dict(out, episode_science={'status': 'STOPPED', 'reason': 'a hold or STOP exists'})
        self.assertIn('Episode science (Q1/Q2): STOPPED  (a hold or STOP exists)', cli._human('run', reason))
        self.assertNotIn('Episode science', cli._human('run', out))

    # ---- each model stream's agreement with the truth, over the campaign (apps/odys-cli/model_detection.py)
    def test_the_run_summary_shows_the_model_agreement_per_stream(self):
        import importlib.util
        spec = importlib.util.spec_from_file_location('odys_local_summary', os.path.join(lab_env.REPO, 'apps', 'odys-cli', 'odys_local.py'))
        cli = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(cli)
        out = {'status': 'COMPLETE', 'campaign_id': 'c1', 'resumed': False, 'execution': 'BOUNDED', 'clusters': ['odys-local'],
               'profile': 'small-sparse', 'mode': 'shadow', 'approve_high': None, 'reason': '', 'results': [], 'not_launched': [],
               'campaign': '/s/CAMPAIGN.json', 'post_seal_dir': None,
               'episode_science': {'status': 'OK', 'episodes': 2, 'q1': {'VALID': 2}, 'q2': {}, 'path': '/p/episode-science'}}
        done = dict(out, model_agreement={'status': 'DONE', 'episodes': 2, 'path': '/p/MODEL-AGREEMENT-CAMPAIGN.json', 'streams': {
            'M1': {'agree': 4, 'judged': 6, 'abstained': 0, 'agreement_rate': 0.666667},
            'M5-D01': {'agree': 0, 'judged': 0, 'abstained': 3, 'agreement_rate': None}}})
        text = cli._human('run', done)
        self.assertIn('Model agreement: M1 4/6 (66.7%), M5-D01 0/0 (abstained)  (2 episodes)  /p/MODEL-AGREEMENT-CAMPAIGN.json', text)
        lines = text.split('\n')
        self.assertEqual(lines.index([x for x in lines if x.startswith('Model agreement')][0]),
                         lines.index([x for x in lines if x.startswith('Episode science')][0]) + 1, 'next to the episode science')
        split = dict(out, model_agreement={'status': 'DONE', 'episodes': 2, 'path': '/p/M.json', 'streams': {
            'M1': {'agree': 4, 'judged': 6, 'abstained': 0, 'agreement_rate': 0.666667, 'fault_windows_judged': 4, 'fault_alarms': 3,
                   'detection_rate': 0.75, 'healthy_windows_judged': 2, 'false_alarms': 1, 'false_alarm_rate': 0.5},
            'M5-D01': {'agree': 0, 'judged': 0, 'abstained': 3, 'agreement_rate': None, 'not_scoreable_reasons': {'NO_THRESHOLD': 3}}}})
        self.assertIn('Model agreement: M1 4/6 (66.7%) detection 3/4 (75.0%) false alarm 1/2 (50.0%), '
                      'M5-D01 0/0 (abstained: NO_THRESHOLD 3)  (2 episodes)  /p/M.json', cli._human('run', split))
        failed = dict(out, model_agreement={'status': 'FAILED', 'reason': 'exit 2'})
        self.assertIn('Model agreement: FAILED  (exit 2)', cli._human('run', failed))
        self.assertNotIn('Model agreement', cli._human('run', out))

    def agreement_double(self, rc=0, streams=None):
        """model_detection.py --agreement-campaign double: records each call and writes the campaign file it names."""
        calls = []

        def run(argv, timeout):
            calls.append(argv)
            if rc == 0:
                d = argv[argv.index('--agreement-campaign') + 1]
                with open(os.path.join(d, le.MODEL_AGREEMENT_FILE), 'w') as fh:
                    json.dump({'schema': 'odys.evaluator.model-agreement-campaign.v1', 'counted': 1, 'streams': streams or {
                        'M1': {'agree': 3, 'disagree': 1, 'abstained': 0, 'judged': 4, 'agreement_rate': 0.75, 'episodes': 1,
                               'verdicts': {'DETECTED': 1}}}}, fh)
            return rc, 'double'
        return run, calls

    def test_the_campaign_model_agreement_runs_at_the_end_and_is_recorded(self):
        runner, _ = self.recorder()
        root = os.path.join(self.d, 'ps')
        ps0, _ = self.post_sealer()

        def ps(base, cstore, record, cid, ep, ps_root, approve_high=None, mode=None):
            os.makedirs(os.path.join(le.post_seal_dir(ps_root, cid), 'run'), mode=0o700, exist_ok=True)
            return ps0(base, cstore, record, cid, ep, ps_root, approve_high, mode)
        run, calls = self.agreement_double()
        out = self.execute(['F01', 'F03'], runner=runner, post_seal_root=root, post_seal_fn=ps, agreement_run=run)
        psd = le.post_seal_dir(os.path.realpath(root), out['campaign_id'])
        self.assertEqual(calls, [[sys.executable, '-I', '-B', le.MODEL_AGREEMENT_PY, '--agreement-campaign', psd]], 'once, at the end')
        rec = common.read_json(out['campaign'])
        self.assertEqual(rec['model_agreement'], out['model_agreement'])
        self.assertEqual((out['model_agreement']['status'], out['model_agreement']['path'], out['model_agreement']['episodes']),
                         ('DONE', os.path.join(psd, le.MODEL_AGREEMENT_FILE), 1))
        self.assertEqual(out['model_agreement']['streams'], {'M1': {'agree': 3, 'judged': 4, 'abstained': 0, 'agreement_rate': 0.75}})
        split = {'M1': {'agree': 3, 'disagree': 1, 'abstained': 0, 'judged': 4, 'agreement_rate': 0.75, 'episodes': 1,
                        'fault_windows_judged': 2, 'fault_alarms': 2, 'detection_rate': 1.0, 'healthy_windows_judged': 2,
                        'false_alarms': 1, 'false_alarm_rate': 0.5, 'not_scoreable_reasons': {'INSUFFICIENT_HISTORY': 4}}}
        run2, _ = self.agreement_double(streams=split)
        rec2 = le.campaign_model_agreement(psd, run=run2)
        self.assertEqual(rec2['streams']['M1'], {k: v for k, v in split['M1'].items() if k not in ('disagree', 'episodes')})
        # a plan never runs it
        self.execute(['F01'], runner=runner, plan_only=True, post_seal_root=root, post_seal_fn=ps, agreement_run=run)
        self.assertEqual(len(calls), 1)

    def test_a_model_agreement_failure_is_recorded_and_never_changes_the_campaign(self):
        runner, _ = self.recorder()
        root = os.path.join(self.d, 'ps')
        ps0, _ = self.post_sealer()

        def ps(base, cstore, record, cid, ep, ps_root, approve_high=None, mode=None):
            os.makedirs(os.path.join(le.post_seal_dir(ps_root, cid), 'run'), mode=0o700, exist_ok=True)
            return ps0(base, cstore, record, cid, ep, ps_root, approve_high, mode)
        run, calls = self.agreement_double(rc=2)
        out = self.execute(['F01'], runner=runner, post_seal_root=root, post_seal_fn=ps, agreement_run=run)
        self.assertEqual((out['status'], out['model_agreement']['status']), ('COMPLETE', 'FAILED'))

        def boom(argv, timeout):
            raise OSError('cannot start')
        out = self.execute(['F01'], runner=runner, post_seal_root=root, post_seal_fn=ps, agreement_run=boom)
        self.assertEqual((out['status'], out['model_agreement']['status']), ('COMPLETE', 'FAILED'))

    def test_no_post_seal_run_no_model_agreement(self):
        run, calls = self.agreement_double()
        r = le.campaign_model_agreement(os.path.join(self.d, 'nothing'), run=run)
        self.assertEqual((r['status'], calls), ('NOT_RUN', []))

    def test_the_real_model_agreement_tool_aggregates_the_campaign(self):
        psd = os.path.join(self.d, 'ps', 'c-1')
        os.makedirs(os.path.join(psd, 'run'), mode=0o700)
        r = le.campaign_model_agreement(psd)
        self.assertEqual((r['status'], r['episodes'], r['streams']), ('DONE', 0, {}))
        self.assertEqual(common.read_json(r['path'])['schema'], 'odys.evaluator.model-agreement-campaign.v1')

    def science_stub(self, body):
        stub = os.path.join(self.d, 'stub-science.py')
        with open(stub, 'w') as f:
            f.write(body)
        self.enterContext(mock.patch.object(le, 'EPISODE_SCIENCE_PY', stub))
        out_dir = os.path.join(self.d, 'ps', 'campaign-x')
        os.makedirs(os.path.join(out_dir, 'run'))
        return out_dir

    def test_episode_science_step_records_its_status_path_and_counts(self):
        out_dir = self.science_stub(
            'import json, os, sys\nout = sys.argv[sys.argv.index("--out") + 1]\nos.makedirs(out)\n'
            'eps = [{"q1": "VALID", "q2": "REFUSE"}, {"q1": "INVALID", "q2": "REFUSE"}]\n'
            'json.dump({"status": "OK", "error": None, "episodes": eps}, open(os.path.join(out, "EPISODE-SCIENCE-STEP.json"), "w"))\n')
        os.makedirs(os.path.join(out_dir, 'episode-science'))           # an earlier run: kept beside the new one
        r = le.episode_science(self.store, os.path.join(self.store, 'campaigns', 'c', 'CAMPAIGN.json'), out_dir, [])
        self.assertEqual((r['status'], r['path'], r['q1'], r['q2'], r['episodes']),
                         ('OK', os.path.join(out_dir, 'episode-science'), {'INVALID': 1, 'VALID': 1}, {'REFUSE': 2}, 2))
        self.assertEqual(len([n for n in os.listdir(out_dir) if n.startswith('episode-science.replaced-')]), 1)

    def test_episode_science_honours_the_holds_and_its_timeout(self):
        out_dir = self.science_stub('import time\ntime.sleep(60)\n')
        stop = store_mod.paths(self.store)['stop']
        campaign = os.path.join(self.store, 'campaigns', 'c', 'CAMPAIGN.json')
        open(stop, 'w').close()
        r = le.episode_science(self.store, campaign, out_dir, [stop])
        self.assertEqual(r['status'], 'STOPPED')
        self.assertIn('not started', r['reason'])
        os.remove(stop)
        threading.Timer(1.0, lambda: open(stop, 'w').close()).start()
        t = time.monotonic()
        r = le.episode_science(self.store, campaign, out_dir, [stop], grace=2)
        self.assertEqual(r['status'], 'STOPPED')
        self.assertLess(time.monotonic() - t, 30)
        os.remove(stop)
        r = le.episode_science(self.store, campaign, out_dir, [stop], timeout=1, grace=2)
        self.assertEqual(r['status'], 'TIMEOUT')

    def test_resume_post_seals_a_valid_episode_whose_post_seal_never_started(self):
        """An interruption during the post-seal of the first episode of a multi-cluster wave leaves the wave's other VALID
        entries with post_seal None (seal() stopped before them). --resume post-seals them too: the campaign completes."""
        runner, _ = self.recorder()
        root = os.path.join(self.d, 'post-seal')
        ps, calls = self.post_sealer()
        out = self.execute(['F01', 'F03'], runner=runner, post_seal_root=root, post_seal_fn=ps)
        rec = common.read_json(out['campaign'])
        rec['episodes'][0]['post_seal'] = {'status': 'NOT_RUN', 'reason': 'interrupted'}
        rec['episodes'][1]['post_seal'] = None                    # the wave's next entry: seal() never reached it
        rec['status'] = 'INTERRUPTED'
        os.chmod(out['campaign'], 0o600)
        with open(out['campaign'], 'w') as f:
            json.dump(rec, f)
        ps, calls = self.post_sealer()
        again = self.execute(None, runner=runner, resume=out['campaign_id'], post_seal_root=root, post_seal_fn=ps)
        self.assertEqual(sorted(c['ep'] for c in calls), ['ep-F01', 'ep-F03'])
        self.assertEqual(again['status'], 'COMPLETE', again['reason'])

    def test_the_report_child_is_told_the_hold_files_of_the_campaign(self):
        res, seen, started = self._post_seal_with_report(lambda argv, stdout, cwd: 4242)
        argv, _ = started[0]
        self.assertEqual(argv[-4:], ['--post-seal', res['out'], '--episode', 'ep-1'])
        held = argv[argv.index('--hold-files') + 1]
        self.assertEqual(held, le.hold_list(self.store))
        with mock.patch.dict(os.environ, {'HOLD_FILES': '/x/LIVE-HOLD:/x/STOP'}):
            self.assertEqual(le.hold_list(self.store), '/x/LIVE-HOLD:/x/STOP')
        with mock.patch.dict(os.environ, {'HOLD_FILES': ''}):
            self.assertEqual(le.hold_list(self.store).split(':'),
                             [os.path.expanduser('~/odys-work/completion/LIVE-HOLD'), os.path.join(self.store, 'STOP')])

    def test_the_detached_report_child_honours_a_hold_and_exits_at_once(self):
        """The real incident report child, launched detached as post_seal launches it (its own session, outside any
        hold-run.sh group): with a hold file present it makes no LLM request and records ABORTED_BY_HOLD."""
        sys.path.insert(0, os.path.join(lab_env.REPO, 'apps', 'odys-reports', 'tests'))
        import fixture
        out = fixture.build(tempfile.mkdtemp(prefix='ps-', dir=self.d))
        os.makedirs(os.path.join(out, 'logs'))
        hold = os.path.join(self.d, 'LIVE-HOLD')
        with open(hold, 'w'):
            pass
        home = tempfile.mkdtemp(prefix='home-', dir=self.d)
        env = {k: v for k, v in os.environ.items() if not k.endswith('_API_KEY')}
        env.update(HOME=home, HOLD_FILES=hold + ':' + os.path.join(self.d, 'no-STOP'))
        with mock.patch.dict(os.environ, env, clear=True):
            rep = le.report_step(out, fixture.EP, le.launch_detached, hold=le.hold_list(self.store))
        try:
            self.assertEqual(rep['status'], 'STARTED')
            child = next(p for p in le._DETACHED if p.pid == rep['pid'])
            self.assertEqual(child.wait(timeout=60), 8)
        finally:
            for p in le._DETACHED:
                if p.poll() is None:
                    os.killpg(p.pid, signal.SIGKILL)
                    p.wait(timeout=10)
        st = common.read_json(os.path.join(out, 'reports', fixture.EP, 'REPORT-STEP.json'))
        self.assertEqual(st['status'], 'ABORTED_BY_HOLD')
        self.assertIn(hold, st['reason'])

    def test_the_detached_launcher_returns_at_once_and_the_child_has_its_own_session(self):
        slow = os.path.join(self.d, 'slow-report')
        with open(slow, 'w') as f:
            f.write('#!/bin/sh\nsleep 30\n')
        os.chmod(slow, 0o700)
        out = tempfile.mkdtemp(prefix='ps-', dir=self.d)
        os.makedirs(os.path.join(out, 'run', 'ep-1', 'brain'))
        os.makedirs(os.path.join(out, 'logs'))
        with open(os.path.join(out, 'run', 'ep-1', 'brain', 'sequence.json'), 'w') as f:
            f.write('{}')
        t0 = time.monotonic()
        rep = le.report_step(out, 'ep-1', le.launch_detached, py=slow)
        try:
            self.assertLess(time.monotonic() - t0, 5, 'the report step is never waited for')
            self.assertEqual(rep['status'], 'STARTED')
            self.assertEqual(os.getsid(rep['pid']), rep['pid'], 'its own session: no terminal signal of the campaign reaches it')
            self.assertEqual(os.stat(rep['log']).st_mode & 0o077, 0)
        finally:
            os.killpg(rep['pid'], signal.SIGKILL)
            for p in le._DETACHED:
                p.wait(timeout=10)

    def test_a_signal_during_post_seal_reaches_its_child_and_the_record_says_interrupted(self):
        runner, _ = self.recorder()
        got = {}

        def step(argv, stdout, cwd):
            got['ino'] = os.fstat(stdout.fileno()).st_ino
            raise le.ChildInterrupted(143)
        with mock.patch.object(le, '_launch_step', step):
            out = self.execute(['F01', 'F03'], runner=runner, post_seal_root=os.path.join(self.d, 'ps'))
        rec = common.read_json(out['campaign'])
        self.assertEqual((out['status'], rec['episodes'][0]['post_seal']['status']), ('INTERRUPTED', 'NOT_RUN'))
        log = os.path.join(out['post_seal_dir'], 'logs', 'ep-F01.evidence.log')
        self.assertEqual(got['ino'], os.stat(log).st_ino, 'the post-seal child runs under the step launcher, into its log')

    def test_a_post_seal_step_writes_its_stderr_to_its_log(self):
        log = os.path.join(self.d, 'step.log')
        with open(log, 'w') as fh:
            rc = le._launch_step([sys.executable, '-c', 'import sys; print("out"); sys.stderr.write("refused: damaged\\n"); sys.exit(1)'],
                                 stdout=fh, cwd=self.d)
        with open(log) as fh:
            text = fh.read()
        self.assertEqual(rc, 1)
        self.assertIn('out', text)
        self.assertIn('refused: damaged', text, 'a refusal printed on stderr is in the log')

    def test_a_signal_reaches_the_whole_post_seal_step_and_nothing_outlives_it(self):
        """The step runs in its own process group: SIGINT, SIGTERM and SIGHUP go to the whole group (pipeline.py's heavy
        children too); a member that ignores them is killed after the grace period. Nothing outlives the step."""
        grand = ("import signal, sys, time; signal.signal(signal.SIGTERM, signal.SIG_IGN); signal.signal(signal.SIGINT, signal.SIG_IGN); "
                 "signal.signal(signal.SIGHUP, signal.SIG_IGN); open(sys.argv[1], 'w').write('ready'); time.sleep(60)")

        def alive(pid):
            try:
                os.kill(pid, 0)
            except ProcessLookupError:
                return False
            try:
                with open('/proc/%d/stat' % pid) as f:
                    return f.read().rsplit(')', 1)[1].split()[0] != 'Z'
            except OSError:
                return True
        for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
            with self.subTest(sig):
                ready, pidf = os.path.join(self.d, 'ready-%d' % sig), os.path.join(self.d, 'pid-%d' % sig)
                child = ("import subprocess, sys, time; p = subprocess.Popen([sys.executable, '-c', %r, %r]); "
                         "open(%r, 'w').write(str(p.pid)); time.sleep(60)" % (grand, ready, pidf))

                def send():
                    for _ in range(200):
                        if os.path.exists(ready):            # the step's handlers are in place once its child runs
                            os.kill(os.getpid(), sig)
                            return
                        time.sleep(0.05)
                threading.Thread(target=send, daemon=True).start()
                t0 = time.monotonic()
                with open(os.path.join(self.d, 'step-%d.log' % sig), 'w') as fh:
                    with self.assertRaises(le.ChildInterrupted):
                        le._launch_step([sys.executable, '-c', child], stdout=fh, cwd=self.d, grace=1)
                with open(pidf) as f:
                    gpid = int(f.read())
                for _ in range(50):
                    if not alive(gpid):
                        break
                    time.sleep(0.1)
                self.assertFalse(alive(gpid), 'the heavy grandchild is gone too')
                self.assertLess(time.monotonic() - t0, 30)

    def test_sigterm_outside_a_wave_is_recorded_interrupted(self):
        runner, launched = self.recorder()
        before = signal.getsignal(signal.SIGTERM)

        def term(*a, **kw):
            os.kill(os.getpid(), signal.SIGTERM)
            time.sleep(1)
            return {'status': 'DONE'}
        out = self.execute(['F01', 'F03'], runner=runner, post_seal_root=os.path.join(self.d, 'ps'), post_seal_fn=term)
        rec = common.read_json(out['campaign'])
        self.assertEqual((out['status'], rec['status'], len(launched)), ('INTERRUPTED', 'INTERRUPTED', 1))
        self.assertIn('signal 15', rec['reason'])
        self.assertEqual(rec['episodes'][0]['post_seal']['status'], 'NOT_RUN')
        self.assertIs(signal.getsignal(signal.SIGTERM), before, 'the handler is the caller\'s again')

    # ---- the live remediation loop of every episode (INTERFACES §5)
    class LoopDouble:
        """The live loop launcher's double: records start / signal_stop / stop in one event list with the runner's launches."""

        def __init__(self, events):
            self.events, self.n = events, 0

        def start(self, slot, out, campaign_id, mode):
            self.n += 1
            root = le.live_lane_root(slot['home'])
            self.events.append(('start', slot['name'], out, campaign_id, mode, stat.S_IMODE(os.lstat(root).st_mode)))
            return {'name': slot['name'], 'pid': 4000 + self.n, 'out': out}

        def signal_stop(self, handles):
            self.events.append(('signal_stop', [h['pid'] for h in handles]))

        def stop(self, handles):
            self.events.append(('stop', [h['pid'] for h in handles]))
            return {h['name']: {'pid': h['pid'], 'exit': 0, 'stopped_by': 'STOP-LOOP'} for h in handles}

    def loop_runner(self, events, fail=None):
        runner, _ = self.recorder()

        def run(argv, env, cwd):
            fam = argv[argv.index('--family') + 1]
            events.append(('child', fam))
            if fail and fam in fail:
                raise fail[fam]
            return runner(argv, env, cwd)
        return run

    def test_every_episode_runs_one_live_loop_started_before_its_child_and_stopped_after_it(self):
        events, shas = [], []
        root = os.path.join(self.d, 'post-seal')
        ps, _ = self.post_sealer()
        run = self.loop_runner(events)

        def capture(argv, env, cwd):                          # the child; then what its loop leaves for its episode
            rc = run(argv, env, cwd)
            fam = argv[argv.index('--family') + 1]
            d = os.path.join(events[0][2], 'ep-' + fam)
            os.makedirs(d, exist_ok=True)
            shas.append(common.write_once(os.path.join(d, le.LIVE_LOOP_RECORD), {'episode_id': 'ep-' + fam}))
            return rc
        out = self.execute(['F01', 'F03'], runner=capture, post_seal_root=root, post_seal_fn=ps, live_loop=self.LoopDouble(events),
                           mode='observe')
        self.assertEqual(out['status'], 'COMPLETE')
        live_dir = os.path.join(le.post_seal_dir(root, out['campaign_id']), 'live')
        lane_mode = 0o700
        self.assertEqual(events, [('start', 'odys-local', live_dir, out['campaign_id'], 'observe', lane_mode), ('child', 'F01'),
                                  ('signal_stop', [4001]), ('stop', [4001]),
                                  ('start', 'odys-local', live_dir, out['campaign_id'], 'observe', lane_mode), ('child', 'F03'),
                                  ('signal_stop', [4002]), ('stop', [4002])])
        rec = common.read_json(out['campaign'])
        self.assertEqual(rec['live_dir'], live_dir)
        for e, pid, sha in zip(rec['episodes'], (4001, 4002), shas):
            ll = e['live_loop']
            self.assertEqual((ll['pid'], ll['exit'], ll['stopped_by'], ll['live_loop_json_sha256']), (pid, 0, 'STOP-LOOP', sha))
            self.assertEqual(ll['live_loop_json'], os.path.join(live_dir, e['episode_id'], le.LIVE_LOOP_RECORD))
        root_dir = le.live_lane_root(self.home)
        self.assertEqual((root_dir, stat.S_IMODE(os.lstat(root_dir).st_mode)), (os.path.join(self.home, 'live-lane'), 0o700))

    def test_the_live_loop_is_stopped_on_every_exit_path_of_the_wave(self):
        for fail, status in ((le.ChildInterrupted(130), 'INTERRUPTED'), (OSError('no exec'), 'FAILED'),
                             (KeyboardInterrupt(), 'INTERRUPTED'), (le.Terminated(signal.SIGTERM), 'INTERRUPTED'),
                             (RuntimeError('anything'), 'FAILED')):
            with self.subTest(type(fail).__name__):
                events = []
                out = self.execute(['F01', 'F03'], runner=self.loop_runner(events, fail={'F01': fail}),
                                   live_loop=self.LoopDouble(events))
                self.assertEqual(out['status'], status)
                self.assertEqual([x[0] for x in events], ['start', 'child', 'signal_stop', 'stop'], 'F03 never launched')
                rec = common.read_json(out['campaign'])
                self.assertEqual(rec['episodes'][0]['live_loop']['pid'], 4001)
                self.assertEqual(rec['live_dir'], os.path.join(self.home, 'live-loop', out['campaign_id']),
                                 'without a post-seal root: under the cluster home')

    def test_no_live_loop_for_a_plan_and_none_by_default_for_a_test_runner(self):
        events = []
        runner, launched = self.recorder()
        self.execute(['F01'], runner=runner, plan_only=True, live_loop=self.LoopDouble(events))
        self.assertEqual(events, [])
        out = self.execute(['F01'], runner=runner)
        self.assertNotIn('live_dir', common.read_json(out['campaign']))
        self.assertIsNone(common.read_json(out['campaign'])['episodes'][0].get('live_loop'))

    def test_execute_itself_refuses_auto_on_an_observe_session(self):
        rec, _ = le.latest_session(self.home, 'odys-local')
        le.issue_session(self.home, 'odys-local', rec['limits'], NOW + 5, topology=le.TOPOLOGY_FACTORY, runtime_image_digest=DIGEST,
                         mode='observe')
        events = []
        with self.assertRaisesRegex(le.LocalRefused, 'mode observe') as e:
            self.execute(['F01'], runner=self.loop_runner(events), live_loop=self.LoopDouble(events), mode='auto')
        self.assertEqual((e.exception.code, events), (le.EXIT_REFUSED, []))
        out = self.execute(['F01'], runner=self.loop_runner(events), live_loop=self.LoopDouble(events), mode='observe')
        self.assertEqual((out['status'], events[0][4]), ('COMPLETE', 'observe'))

    def test_a_lane_root_that_is_not_this_users_directory_launches_nothing(self):
        os.symlink(self.d, os.path.join(self.home, 'live-lane'))
        events = []
        out = self.execute(['F01'], runner=self.loop_runner(events), live_loop=self.LoopDouble(events))
        self.assertEqual((out['status'], events), ('FAILED', []))
        self.assertIn('live lane root', out['reason'])
        self.assertEqual(common.read_json(out['campaign'])['episodes'][0]['outcome'], 'NOT_LAUNCHED')

    def test_the_executor_token_is_renewed_before_each_live_loop_binds_never_after(self):
        events = []

        def renew(sl, t):
            events.append(('renew', sl['name']))
        out = self.execute(['F01', 'F03'], runner=self.loop_runner(events), live_loop=self.LoopDouble(events), executor_renew=renew)
        self.assertEqual(out['status'], 'COMPLETE')
        self.assertEqual([x[0] for x in events], ['renew', 'start', 'child', 'signal_stop', 'stop',
                                                  'renew', 'start', 'child', 'signal_stop', 'stop'])
        events = []
        self.execute(['F01'], runner=self.loop_runner(events), plan_only=True, live_loop=self.LoopDouble(events),
                     executor_renew=renew)
        self.assertEqual(events, [('child', 'F01')], 'a plan binds no loop and renews nothing')

    def test_executor_credentials_that_cannot_be_renewed_launch_nothing_of_the_wave(self):
        events = []

        def refuse(sl, t):
            events.append(('renew', sl['name']))
            raise le.LocalRefused('the API server refuses tokens')
        out = self.execute(['F01'], runner=self.loop_runner(events), live_loop=self.LoopDouble(events), executor_renew=refuse)
        self.assertEqual((out['status'], events), ('REFUSED', [('renew', 'odys-local')]), 'no loop, no child')
        self.assertIn('executor credentials before the episode: the API server refuses tokens', out['reason'])
        self.assertEqual(common.read_json(out['campaign'])['episodes'][0]['outcome'], 'NOT_LAUNCHED')


class LiveLoopLauncher(LocalBase):
    """The production launcher (LiveLoops) with a stand-in loop script: its own session, its log, no inherited descriptor,
    the campaign mode, and the stop sequence STOP-LOOP -> SIGTERM -> SIGKILL."""

    LOOP = r'''
import json, os, signal, sys, time
a = sys.argv[1:]
out = a[a.index('--out') + 1]
fds = sorted(int(x) for x in os.listdir('/proc/self/fd'))
with open(os.path.join(out, 'seen-%d.json' % os.getpid()), 'w') as f:
    json.dump({'argv': a, 'sid': os.getsid(0), 'pgid': os.getpgid(0), 'fds': fds,
               'mode': os.environ.get('ODYS_REMEDIATION_MODE'), 'writer_fd': os.environ.get('ODYS_LOCAL_WRITER_FD'),
               'stdin': os.readlink('/proc/self/fd/0')}, f)
print('loop started', flush=True)
how = os.environ.get('LOOP_BEHAVIOUR', 'obey')
if how == 'ignore-term':
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
while True:
    if how == 'obey' and os.path.exists(os.path.join(out, 'STOP-LOOP')):
        sys.exit(0)
    time.sleep(0.05)
'''

    def launcher(self, **kw):
        script = os.path.join(self.d, 'fake_loop.py')
        with open(script, 'w') as f:
            f.write(self.LOOP)
        return le.LiveLoops(script=script, poll_s=0.05, **kw)

    def start(self, launcher, out, behaviour='obey'):
        home = os.path.join(self.d, 'cluster')
        os.makedirs(home, mode=0o700, exist_ok=True)
        slot = {'home': home, 'name': 'odys-local', 'store': os.path.join(self.d, 'store')}
        with mock.patch.dict(os.environ, {'LOOP_BEHAVIOUR': behaviour, 'ODYS_LOCAL_WRITER_FD': '9'}):
            h = launcher.start(slot, out, 'campaign-x', 'observe')

        def reap():
            if h['proc'].poll() is None:
                os.killpg(h['pid'], signal.SIGKILL)
                h['proc'].wait()
        self.addCleanup(reap)
        for _ in range(200):
            seen = [x for x in os.listdir(out) if x.startswith('seen-')]
            if seen:
                break
            time.sleep(0.05)
        return slot, h, common.read_json(os.path.join(out, seen[0]))

    def test_one_loop_in_its_own_session_with_its_log_and_the_contract_argv(self):
        out = os.path.join(self.d, 'live')
        L = self.launcher()
        slot, h, seen = self.start(L, out)
        self.assertEqual(seen['argv'], ['--cluster-home', slot['home'], '--store', slot['store'], '--lane-root',
                                        os.path.join(slot['home'], 'live-lane'), '--out', out, '--campaign', 'campaign-x',
                                        '--mode', 'observe'])
        self.assertEqual((seen['sid'], seen['pgid']), (h['pid'], h['pid']), 'its own session and process group')
        self.assertNotEqual(seen['sid'], os.getsid(0))
        self.assertEqual(seen['fds'], [0, 1, 2, 3], 'stdin, the log on 1 and 2, and listdir\'s own descriptor: nothing inherited')
        self.assertEqual((seen['mode'], seen['writer_fd'], seen['stdin']), ('observe', None, '/dev/null'))
        info = L.stop([h])
        self.assertEqual(info, {'odys-local': {'pid': h['pid'], 'exit': 0, 'stopped_by': 'STOP-LOOP'}})
        with open(os.path.join(out, le.LIVE_LOOP_LOG)) as f:
            self.assertIn('loop started', f.read())
        L2 = self.launcher()
        _, h2, _ = self.start(L2, out)                      # the next wave: the earlier STOP-LOOP is not its stop
        time.sleep(0.3)
        self.assertIsNone(h2['proc'].poll())
        L2.stop([h2])

    def test_a_loop_that_does_not_stop_is_terminated_then_killed(self):
        out = os.path.join(self.d, 'live')
        for behaviour, how, rc in (('stay', 'SIGTERM', -signal.SIGTERM), ('ignore-term', 'SIGKILL', -signal.SIGKILL)):
            with self.subTest(behaviour):
                L = self.launcher(wait_s=0.3, term_s=0.3)
                _, h, _ = self.start(L, out, behaviour)
                t0 = time.monotonic()
                info = L.stop([h])
                self.assertEqual((info['odys-local']['stopped_by'], info['odys-local']['exit']), (how, rc))
                self.assertLess(time.monotonic() - t0, 10)
                for x in os.listdir(out):
                    if x.startswith('seen-'):
                        os.unlink(os.path.join(out, x))


class FactoryInvocationDir(LocalBase):
    """The same-second collision of <store>/factory/<UTC>: allocated exclusively, never by waiting for the next second."""

    def setUp(self):
        super().setUp()
        self.store = os.path.join(self.d, 'store')
        os.makedirs(self.store, mode=0o700)

    def test_two_invocations_in_the_same_second_get_two_directories(self):
        made = [factory_cli.invocation_dir(self.store, now=NOW) for _ in range(3)]
        base = os.path.join(self.store, 'factory', time.strftime('%Y%m%dT%H%M%SZ', time.gmtime(NOW)))
        self.assertEqual(made, [base, base + '-1', base + '-2'])
        self.assertEqual(sorted(made), made, 'the newest sorts last, as latest_report expects')
        self.assertTrue(all(os.path.isdir(d) and not os.listdir(d) for d in made))

    def test_a_named_invocation_directory_is_the_callers_empty_private_one_and_is_claimed_once(self):
        """--invocation-dir names the directory that `odys local run` created exclusively for this child (a Factory that
        allocates its own can never take that name); the child claims it once, so a record found there is that child's."""
        base = os.path.join(self.store, 'factory', time.strftime('%Y%m%dT%H%M%SZ', time.gmtime(NOW)))
        d = le._new_invocation_dir(self.store, NOW)
        self.assertEqual((d, os.listdir(d), stat.S_IMODE(os.lstat(d).st_mode)), (base, [], 0o700), 'created here, empty, private')
        self.assertEqual(factory_cli.invocation_dir(self.store, d), d)
        claim = common.read_json(os.path.join(d, factory_cli.INVOCATION_CLAIM))
        self.assertEqual((claim['pid'], claim['ppid']), (os.getpid(), os.getppid()))
        self.assertTrue(le._claimed_here(d), 'claimed by this process (or its child)')
        with self.assertRaisesRegex(factory_cli.FactoryRefused, 'not empty'):
            factory_cli.invocation_dir(self.store, d)
        self.assertEqual(factory_cli.invocation_dir(self.store, now=NOW), base + '-1', 'a Factory allocating its own skips it')
        with self.assertRaisesRegex(factory_cli.FactoryRefused, 'does not exist'):
            factory_cli.invocation_dir(self.store, base + '-7')
        os.mkdir(base + '-8', 0o755)
        with self.assertRaisesRegex(factory_cli.FactoryRefused, 'private'):
            factory_cli.invocation_dir(self.store, base + '-8')
        os.symlink(d, base + '-9')
        with self.assertRaisesRegex(factory_cli.FactoryRefused, 'not a link'):
            factory_cli.invocation_dir(self.store, base + '-9')
        for bad in (os.path.join(self.d, 'elsewhere', '20260101T000000Z'), os.path.join(self.store, 'factory', 'x'),
                    os.path.join(self.store, 'factory', 'sub', '20260101T000000Z'), os.path.join(self.store, '20260101T000000Z')):
            with self.assertRaisesRegex(factory_cli.FactoryRefused, '<store>/factory/<UTC>', msg=bad):
                factory_cli.invocation_dir(self.store, bad)
        other = le._new_invocation_dir(self.store, NOW)
        common.write_once(os.path.join(other, factory_cli.INVOCATION_CLAIM), {'pid': 1, 'ppid': 1}, mode=0o444)
        self.assertFalse(le._claimed_here(other), 'claimed by another process')


def _clusters_from_json(clusters):
    for c in clusters.values():
        for n in (c.get('nodes') or {}).values():
            n['images'], n['caps'] = set(n['images']), tuple(n['caps'])
        c['caps'] = tuple(c['caps'])
    return clusters


def public_doubles(state_dir, script):
    """Installed by the test interpreter of PublicExecute in every process it starts (odys_local.py, then each Factory child
    cli.py), never by production code. Every process reads one fixed clock (never advanced). In a Factory child, and only
    there, the episode-level functions are replaced, exactly those of LocalFactory.in_process: plan_episode, fe.run,
    scorecard, record_run_calibration, ensure_docker, launch_children_problem and the cluster command runner
    (FactoryHost, replayed from the state the test wrote). local_lab_context and planner.consume_seed run for real and are
    logged; run_family, the RESULT.json record and the exit status are the Factory's own. In odys_local.py, only the
    cluster side of the F06 / IC-1 image preparation (world_images.cluster_facts, prepare_f06) is replaced and logged."""
    state = common.read_json(os.path.join(state_dir, 'state.json'))
    fixed = state['now']
    time.time = lambda: fixed

    def log(**kw):
        with open(os.path.join(state_dir, 'seen.jsonl'), 'a') as f:
            f.write(json.dumps(kw, sort_keys=True) + '\n')
    if os.path.basename(script) != 'cli.py':
        from factory import world_images
        world_images.cluster_facts = lambda ctx, kubeconfig: (['odys-local-worker'], 'ks-uid')
        world_images.prepare_f06 = lambda store, name, ctx, kc, man, nodes, uid, **kw: log(fn='prepare_f06', name=name) or 'f06'
        le.heavy_processes = lambda ps=None: list(state.get('heavy') or [])   # the process table of the test's host
        # the cluster side of the executor token check before each live loop binds (execute's renew_by)
        le.executor_credentials_for_episode = lambda home, name, now, **kw: log(fn='executor_credentials_for_episode', name=name) or {}
        return
    host = FactoryHost()
    host.clusters = _clusters_from_json(state['clusters'])
    real_ctx, real_consume = factory_cli.local_lab_context, factory_cli.planner.consume_seed
    valid = {'outcome': 'COMPLETE', 'cleanup': {'status': 'CLEAN'}, 'episode_result': {'result': 'VALID_EPISODE'}}

    def ctx(store, home, **kw):
        log(fn='local_lab_context', home=home, kubeconfig=os.environ.get('KUBECONFIG'))
        return real_ctx(store, home, **kw)

    def plan_(lab, family, work, attempt, log_=None, **kw):
        log(fn='plan_episode', family=family, profile=lab.get('profile'), kubectl=lab.get('kubectl'))
        rd = os.path.join(lab['store'], 'runs', 'ep-%s' % family)
        os.makedirs(rd, exist_ok=True)
        os.makedirs(work, exist_ok=True)
        spec = os.path.join(work, 'spec.json')
        common.write_once(spec, {'family': family}, mode=0o444)
        return {'episode_id': 'ep-%s' % family, 'plan_sha256': 'p' * 64, 'plan_path': os.path.join(rd, 'PLAN.json'),
                'preflight': {'verdict': 'VERIFIED', 'checks': []}, 'environment': {'cluster': {'uid': 'u'}},
                'inputs': {'spec_sha256': 's', 'spec': spec}, 'selection': {'seed': 5, 'service_count': 16}}

    def run_(store, env, profile, spec, release, policy, plan_path, lifecycle_dir, **kw):
        log(fn='fe.run', family=spec['family'], store=store, manifest=release['manifest_path'])
        open(os.path.join(os.path.dirname(plan_path), factory_cli.fe.OPERATOR_GO), 'w').close()
        return valid

    def consume(store, seed, ep, reason):
        log(fn='planner.consume_seed', store=store, seed=seed, episode=ep)
        return real_consume(store, seed, ep, reason)

    def card(prepared, rec, out_dir, store_root=None):
        log(fn='scorecard', episode=prepared['episode_id'], cleanup=rec['cleanup']['status'])
        return {'result': rec['episode_result']['result'], 'fault_manifestation': 'OBSERVED', 'cleanup': rec['cleanup']['status']}
    factory_cli.ensure_docker = lambda a: None
    factory_cli.launch_children_problem = lambda: None
    le.LocalSh = lambda kubeconfig: host
    factory_cli.local_lab_context = ctx
    factory_cli.plan_episode = plan_
    factory_cli.fe.run = run_
    factory_cli.planner.consume_seed = consume
    factory_cli.scorecard = card
    factory_cli.record_run_calibration = lambda lab, prepared, rec, log=None: globals()['_log_calibration'](state_dir, prepared)


def _log_calibration(state_dir, prepared):
    with open(os.path.join(state_dir, 'seen.jsonl'), 'a') as f:
        f.write(json.dumps({'fn': 'record_run_calibration', 'episode': prepared['episode_id']}) + '\n')


class PublicExecute(LocalFactoryBase):
    """Part D: the actual public entry point, `./odys run <S>|--all`, as an operator types it: the odys wrapper (its option
    rules, the hold check, the store it passes), odys_local.py, local_env.execute (its checks, its fixed argv, its own
    RESULT.json reading), a real Factory child process (cli.py factory -> factory_cli.main ->
    local_lab_context -> run_family -> RESULT.json, exit status). The interpreter the wrapper starts (ODYS_PYTHON) is a test
    interpreter that installs public_doubles in each process and starts the children through itself; nothing else differs."""

    def setUp(self):
        super().setUp()
        self.pub = os.path.join(self.d, 'public')
        os.makedirs(self.pub, mode=0o700)
        clusters = json.loads(json.dumps(self.host.clusters, default=sorted))
        common.write_once(os.path.join(self.pub, 'state.json'), {'now': NOW + 5, 'clusters': clusters}, mode=0o444)
        self.py = os.path.join(self.d, 'pybin', 'python')
        os.makedirs(os.path.dirname(self.py), mode=0o755)
        with open(self.py, 'w') as f:
            f.write('#!%s -I\n' % sys.executable + (
                'import os, runpy, sys\n'
                'sys.path[:0] = [%r, %r]\n'
                'args = sys.argv[1:]\n'
                'while args and args[0] in ("-I", "-B"):\n'
                '    args.pop(0)\n'
                'sys.argv = args\n'
                'sys.executable = os.path.abspath(__file__)\n'
                'import test_local_env\n'
                'test_local_env.public_doubles(os.environ["ODYS_TEST_DOUBLES"], args[0])\n'
                'runpy.run_path(args[0], run_name="__main__")\n') % (HERE, os.path.dirname(os.path.dirname(HERE))))
        os.chmod(self.py, 0o755)
        self.shims = os.path.join(self.d, 'shims')
        os.makedirs(self.shims)
        self.calls = os.path.join(self.d, 'shim-calls.log')
        for n in ('docker', 'kind', 'kubectl', 'helm'):
            with open(os.path.join(self.shims, n), 'w') as f:
                f.write('#!/bin/sh\necho "%s $*" >> "%s"\nexit 97\n' % (n, self.calls))
            os.chmod(os.path.join(self.shims, n), 0o755)
        self.odys_env = dict(os.environ, ODYS_PYTHON=self.py, ODYS_FACTORY_STORE=self.store, ODYS_LOCAL_HOME=self.home,
                             HOLD_FILES=os.path.join(self.d, 'no-hold'), ODYS_TEST_DOUBLES=self.pub,
                             ODYS_HEAVY_LOCK=os.path.join(self.d, 'heavy.lock'), ODYS_POST_SEAL_ROOT=os.path.join(self.d, 'post-seal'),
                             PATH=self.shims + os.pathsep + os.environ.get('PATH', ''), KUBECONFIG=os.path.join(self.d, 'no-kubeconfig'))
        for k in ('ODYS_LOCAL_CLUSTER', 'SHELLOPTS'):
            self.odys_env.pop(k, None)

    def odys(self, *args, env=None):
        p = subprocess.run(['bash', os.path.join(lab_env.REPO, 'odys')] + list(args), capture_output=True, text=True,
                           env=env or self.odys_env, timeout=300, cwd=self.d)
        return p.returncode, p.stdout, p.stderr

    def seen(self, fn=None):
        path = os.path.join(self.pub, 'seen.jsonl')
        rows = [json.loads(x) for x in common.read_text(path).splitlines()] if os.path.exists(path) else []
        return [r for r in rows if fn is None or r['fn'] == fn]

    def tool_args(self):
        k, m = self.tools
        return ['--kubectl', k, '--modcache', m]

    def test_odys_run_reaches_the_authoritative_runner_for_f01_f03_f05(self):
        for s in ('F01', 'F03', 'F05'):
            with self.subTest(s):
                rc, out, err = self.odys('run', s, *self.tool_args(), '--json')
                # the doubles seal no archive, so the real post-seal of each valid episode fails: exit 4, the results stand
                self.assertEqual(rc, 4, out + err)
                r = json.loads(out)                                       # exactly one JSON document on stdout
                self.assertIn('record: %s' % r['results'][0]['record'], err, "the Factory's own progress reaches the operator on stderr")
                self.assertEqual((r['status'], r['execution'], r['mode'], r['approve_high']), ('POST_SEAL_FAILED', 'BOUNDED', 'auto', None))
                self.assertIn('evidence_pack.py exited', r['reason'])
                [x] = r['results']
                self.assertEqual((x['scenario'], x['outcome'], x['result'], x['cleanup'], x['exit']), (s, 'VALID', 'VALID_EPISODE', 'CLEAN', 0))
                self.assertEqual((x['argv'][0], x['argv'][-2:]), (self.py, ['--profile', 'small-sparse']),
                                 'a real child with the default profile, and no approval option')
                self.assertNotIn('--authorize', x['argv'])
                self.assertEqual(common.read_json(x['record'])['family'], s, "the Factory's own RESULT.json of that child")
                self.assertTrue(x['record'].startswith(os.path.join(self.store, 'factory') + os.sep))
        self.assertEqual([r['family'] for r in self.seen('plan_episode')], ['F01', 'F03', 'F05'])
        self.assertEqual({r['profile'] for r in self.seen('plan_episode')}, {'LOCAL'})
        self.assertEqual({r['kubectl'] for r in self.seen('plan_episode')}, {self.tools[0]}, 'the verified kubectl throughout')
        self.assertEqual([(r['home'], r['kubeconfig']) for r in self.seen('local_lab_context')],
                         [(os.path.abspath(self.home), self.kubeconfig)] * 3, 'each child admits the owned cluster again')
        self.assertEqual([(r['family'], r['manifest']) for r in self.seen('fe.run')],
                         [(f, self.build.release['manifest_path']) for f in ('F01', 'F03', 'F05')], 'on the build of this checkout')
        self.assertEqual([(r['seed'], r['episode']) for r in self.seen('planner.consume_seed')], [(5, 'ep-F01'), (5, 'ep-F03'), (5, 'ep-F05')])
        self.assertEqual([r['cleanup'] for r in self.seen('scorecard')], ['CLEAN'] * 3)
        self.assertEqual([r['episode'] for r in self.seen('record_run_calibration')], ['ep-F01', 'ep-F03', 'ep-F05'])
        self.assertEqual([e['plan_only'] for e in self.events() if e['kind'] == 'RUN_FACTORY_CHILD'], [False] * 3)
        self.assertFalse(os.path.exists(self.calls), 'no docker, kind or kubectl outside the doubles')

    def test_odys_run_all_runs_the_fourteen_one_by_one(self):
        rc, out, err = self.odys('run', '--all', *self.tool_args(), '--json')
        self.assertEqual(rc, 4, out + err)                              # the doubles seal no archive: post-seal fails
        r = json.loads(out)
        self.assertEqual((r['status'], r['post_seal']), ('POST_SEAL_FAILED', {'FAILED': 14}))
        self.assertEqual([x['scenario'] for x in r['results']], list(le.scenario_ids()))
        self.assertEqual({x['outcome'] for x in r['results']}, {'VALID'})
        self.assertEqual(len({os.path.dirname(x['record']) for x in r['results']}), 14, 'one invocation directory per child')
        self.assertEqual(len(self.seen('local_lab_context')), 14, 'every episode is admitted by its own child')
        self.assertEqual([x['name'] for x in self.seen('prepare_f06')], ['odys-local'], 'the F06 / IC-1 image, once, before the first child')
        # the real episode science step ran once, after the last post-seal, over every episode; it never changes the status
        sci = common.read_json(r['campaign'])['episode_science']
        self.assertEqual((r['episode_science'], sci['episodes']), (sci, 14))
        self.assertIn(sci['status'], le.EPISODE_SCIENCE_DONE, sci)
        self.assertTrue(os.path.isfile(os.path.join(sci['path'], 'EPISODE-SCIENCE-STEP.json')))
        self.assertEqual(os.path.dirname(sci['path']), r['post_seal_dir'])

    def test_odys_run_world_pins_one_scenario_and_reaches_the_factory_child(self):
        """`odys run F09 --world CAMPAIGN_ID:KEY`: the pin is the campaign's, and its Factory child gets --world (planner
        select pins the world there); with --all, a malformed pin or a second scenario it is refused before anything runs."""
        pin = 'odys-factory/41fff1b3/F09:f09.10'
        rc, out, err = self.odys('run', 'F09', '--world', pin, '--plan', *self.tool_args(), '--json')
        self.assertEqual(rc, 0, out + err)
        r = json.loads(out)
        [x] = r['results']
        self.assertEqual(x['argv'][-3:], ['--world', pin, '--plan-only'])
        self.assertEqual(common.read_json(r['campaign'])['world'], pin)
        for args, why in ((('--all', '--world', pin), 'pins the world of one scenario'), (('F09', '--world', 'f09.10'), 'CAMPAIGN_ID:KEY')):
            with self.subTest(args):
                rc, out, err = self.odys('run', *args, '--plan', *self.tool_args(), '--json')
                self.assertEqual(rc, 64, out + err)
                self.assertIn(why, out + err)

    def test_odys_run_all_plan_plans_the_fourteen_offline_and_records_the_campaign(self):
        """The checkpoint command `./odys run --all --profile small-sparse --plan`: every scenario through its own Factory
        child to a verified plan, nothing executed, no image built, no Docker, kind or kubectl outside the doubles."""
        rc, out, err = self.odys('run', '--all', '--profile', 'small-sparse', '--plan', *self.tool_args(), '--json')
        self.assertEqual(rc, 0, out + err)
        r = json.loads(out)
        self.assertEqual((r['status'], r['execution'], r['profile'], r['mode']), ('PLANNED', 'PLAN_ONLY', 'small-sparse', 'auto'))
        self.assertEqual([(x['scenario'], x['outcome']) for x in r['results']], [(s, 'PLANNED') for s in le.scenario_ids()])
        self.assertTrue(all(x['argv'][-3:] == ['--profile', 'small-sparse', '--plan-only'] for x in r['results']))
        self.assertEqual([x['family'] for x in self.seen('plan_episode')], list(le.scenario_ids()))
        self.assertEqual((self.seen('fe.run'), self.seen('prepare_f06'), self.seen('planner.consume_seed')), ([], [], []),
                         'a plan runs nothing, builds no image and consumes no seed')
        rec = common.read_json(r['campaign'])
        self.assertEqual((rec['status'], rec['plan_only'], len(rec['episodes'])), ('PLANNED', True, 14))
        self.assertEqual({e['post_seal'] for e in rec['episodes']}, {None}, 'a plan has no post-seal')
        self.assertNotIn('episode_science', rec, 'nor episode science')
        self.assertFalse(os.path.exists(self.calls), 'no docker, kind or kubectl outside the doubles')
        rc, out, err = self.odys('run', '--resume', r['campaign_id'], *self.tool_args(), '--json')
        self.assertEqual((rc, json.loads(out)['results']), (0, []), 'a finished campaign has nothing left to resume')

    def test_refusals_through_the_public_entry_point(self):
        rc, out, err = self.odys('run', 'F01', *self.tool_args(), '--json',
                                 env=dict(self.odys_env, ODYS_BUILD_HOME=os.path.join(self.d, 'no-build')))
        self.assertEqual(rc, 2, out + err)
        r = json.loads(out)
        self.assertEqual((r['status'], r['results'][0]['outcome']), ('REFUSED', 'REFUSED'))
        self.assertEqual((self.seen('fe.run'), self.seen('plan_episode')), ([], []), 'no build: nothing planned or run')
        open(store_mod.paths(self.store)['stop'], 'w').close()
        rc, out, err = self.odys('run', 'F01', *self.tool_args(), '--json')
        self.assertEqual(rc, 2, out + err)
        self.assertIn('STOP latch', json.loads(out)['reason'])
        os.remove(store_mod.paths(self.store)['stop'])
        hold = os.path.join(self.d, 'HOLD')
        open(hold, 'w').close()
        rc, out, err = self.odys('run', 'F01', *self.tool_args(), env=dict(self.odys_env, HOLD_FILES=hold))
        self.assertEqual(rc, 9, out + err)
        with le.Writer(self.home):
            rc, out, err = self.odys('run', 'F01', *self.tool_args(), '--json')
        self.assertEqual(rc, 2, out + err)
        self.assertIn('is held', json.loads(out)['reason'])
        for removed in ('--execute', '--authorize', '--provider-opt-in'):
            rc, out, err = self.odys('run', 'F01', removed, *self.tool_args())
            self.assertEqual(rc, 64, (removed, out + err))
        self.assertEqual(self.seen('fe.run'), [])
        self.assertEqual(len(self.seen('local_lab_context')), 1, 'one child in all: the one that refused for the missing build; '
                                                                  'STOP, the hold, the writer lock and the usage errors started none')


# ---------------------------------------------------------------- C3: the DEF-010 bad-image verifier and the F06 node identity
from factory import planner as pl  # noqa: E402


def _bad_image_verifier():
    import importlib.util
    p = os.path.join(lab_env.REPO, 'factory', 'f06_image_verify.py')
    spec = importlib.util.spec_from_file_location('f06_image_verify', p)
    m = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(m)
    return m


class _ImageSh:
    """docker image inspect / history of two local images, as the Docker CLI prints them (no daemon)."""

    def __init__(self, images, history):
        self.images, self.history, self.calls = images, history, []

    def __call__(self, argv, timeout_s=None, input_text=None):
        self.calls.append(list(argv))
        ref = argv[-1]
        if argv[:3] == ['docker', 'image', 'inspect']:
            return (0, json.dumps([self.images[ref]]), '') if ref in self.images else (1, '[]', 'Error: No such image: %s' % ref)
        if argv[:3] == ['docker', 'image', 'history']:
            if ref not in self.history:
                return 1, '', 'Error: No such image'
            return 0, ''.join(json.dumps(h) + '\n' for h in self.history[ref]), ''
        return 127, '', 'unexpected %r' % argv


class _NodeKube:
    """A read-only kubectl double for `get nodes -o json` and the kube-system UID."""

    def __init__(self, nodes, uid='ks-uid-1', fail=False):
        self.nodes, self.uid, self.fail, self.calls = nodes, uid, fail, []

    def run(self, *args):
        self.calls.append(args)
        if args[0] != 'get':
            raise AssertionError('the verifier wrote to the cluster: %r' % (args,))
        if self.fail:
            raise common.KubectlError('get nodes: rc 1: connection refused')
        if args[1] == 'nodes':
            return json.dumps({'items': self.nodes})
        return self.uid


class BadImageVerifier(LocalBase):
    """C3: factory/f06_image_verify.py (the producer of the records planner.f06_problems reads) records IMAGE-VERIFY and
    NODES-VERIFY only from what it observed, only when every check passes, and never replaces a record; f06_problems then
    accepts them for this release, and refuses F06 at an executable admission whose node identity is unavailable."""

    REV = 'a' * 40
    GOOD_ID = 'sha256:' + '1' * 64
    BAD_ID = 'sha256:' + '2' * 64

    def setUp(self):
        super().setUp()
        self.v = _bad_image_verifier()
        self.store = os.path.join(self.d, 'store')
        os.makedirs(self.store)
        self.build = bf.Fixture(os.path.join(self.d, 'b'), revision=self.REV)   # the build of `odys setup` names the revision
        self.enterContext(mock.patch.dict(os.environ, {'ODYS_BUILD_HOME': self.build.home}))
        self.good_ref = 'localhost/arena-runtime@' + self.GOOD_ID
        self.bad_ref = 'localhost/arena-runtime@' + self.BAD_ID

    def images(self, **bad_over):
        cfg = {'Env': ['PATH=/usr/bin', 'ARENA_ROLE=node'], 'Labels': {'org.opencontainers.image.revision': self.REV},
               'Entrypoint': ['/arena-node'], 'Cmd': None, 'User': '65532', 'WorkingDir': '/', 'ExposedPorts': {'8080/tcp': {}},
               'Volumes': None}
        good = {'Id': self.GOOD_ID, 'RootFS': {'Layers': ['sha256:' + 'a' * 64, 'sha256:' + 'b' * 64]}, 'Config': cfg,
                'Os': 'linux', 'Architecture': 'amd64'}
        bcfg = dict(cfg, Env=cfg['Env'] + ['ARENA_DEPLOY_VARIANT=bad-v1'],
                    Labels=dict(cfg['Labels'], **{'arena.aiops/deploy-variant': 'bad-v1'}))
        bad = dict(good, Id=self.BAD_ID, Config=bcfg)
        for k, val in bad_over.items():
            if k.startswith('cfg_'):
                bad['Config'] = dict(bad['Config'], **{k[4:]: val})
            else:
                bad[k] = val
        hist = [{'CreatedBy': 'COPY arena-node /', 'Size': '41.2MB'}, {'CreatedBy': 'FROM scratch', 'Size': '0B'}]
        added = [{'CreatedBy': 'ENV ARENA_DEPLOY_VARIANT=bad-v1', 'Size': '0B'},
                 {'CreatedBy': 'LABEL arena.aiops/deploy-variant=bad-v1', 'Size': '0B'}]
        return {self.GOOD_ID: good, 'localhost/arena-runtime:bad-v1': bad}, {self.GOOD_ID: hist, 'localhost/arena-runtime:bad-v1': added + hist}

    def node(self, name, refs, ready='True'):
        return {'metadata': {'name': name, 'uid': 'uid-' + name},
                'status': {'conditions': [{'type': 'Ready', 'status': ready}], 'images': [{'names': [r]} for r in refs]}}

    def verified(self):
        imgs, hist = self.images()
        iv = self.v.verify_images(self.store, self.good_ref, 'localhost/arena-runtime:bad-v1', sh=_ImageSh(imgs, hist))
        names = ['odys-local-control-plane', 'odys-local-worker', 'odys-local-worker2']
        nv = self.v.verify_nodes(self.store, 'kind-odys-local', kube=_NodeKube([self.node(n, [self.good_ref, self.bad_ref]) for n in names]))
        return iv, nv, names

    def test_verified_records_are_what_the_planner_accepts_for_this_release_and_these_nodes(self):
        iv, nv, names = self.verified()
        self.assertEqual((iv['schema'], iv['verdict'], iv['variant'], iv['source_revision']),
                         ('day8-eng.def010.image-verify.v1', 'PASS', 'bad-v1', self.REV))
        self.assertEqual((iv['good_image'], iv['bad_image']), (self.good_ref, self.bad_ref))
        self.assertEqual(iv['recipe_sha256'], common.sha256_file(pl.F06_RECIPE))
        self.assertEqual({c['id'] for c in iv['checks']},
                         {'good_pinned', 'good_revision', 'bad_distinct', 'layers', 'env', 'labels', 'config', 'history'})
        self.assertEqual(sorted(nv['nodes']), names)
        self.assertEqual(nv['cluster_uid'], 'ks-uid-1')
        self.assertTrue(all(x['good']['names'] == [self.good_ref] and x['bad']['names'] == [self.bad_ref] for x in nv['nodes'].values()))
        for p in self.v.record_paths(self.store)[1:]:
            self.assertEqual(stat.S_IMODE(os.stat(p).st_mode), 0o444, 'a written record is read-only')
        ident = {'runtime_image': self.good_ref, 'revision': self.REV, 'nodes': names, 'cluster_uid': 'ks-uid-1'}
        b, why = pl.f06_problems(self.store, nodes_required=True, **ident)
        self.assertEqual(why, [])
        self.assertEqual((b['bad_image'], b['bad_digest'], b['source_revision']), (self.bad_ref, self.BAD_ID, self.REV))
        self.assertIsNone(pl.offer_problem('F06', store_root=self.store, lab_identity=ident))
        # another release, another good image, another node set: refused
        self.assertIn('source revision', ' '.join(pl.f06_problems(self.store, **dict(ident, revision='b' * 40))[1]))
        self.assertIn('pinned runtime image', ' '.join(pl.f06_problems(self.store, **dict(ident, runtime_image='x@sha256:' + '3' * 64))[1]))
        self.assertIn('NODES-VERIFY covers', ' '.join(pl.f06_problems(self.store, **dict(ident, nodes=names[:2]))[1]))
        # review finding 3: the records bind the cluster they were made on (its kube-system UID), not only node names
        self.assertIn('kube-system uid', ' '.join(pl.f06_problems(self.store, nodes_required=True, **dict(ident, cluster_uid='ks-uid-2'))[1]))
        self.assertIn('kube-system uid', ' '.join(pl.f06_problems(self.store, nodes_required=True, **dict(ident, cluster_uid=None))[1]))
        self.assertIn('kube-system uid', str(pl.offer_problem('F06', store_root=self.store, lab_identity=dict(ident, cluster_uid='ks-uid-2'))))
        self.assertIn('kube-system uid', str(pl.offer_problem('F06', store_root=self.store, lab_identity=dict(ident, cluster_uid=None))))
        self.assertIn('kube-system uid', str(pl.offer_problem('F06', store_root=self.store,
                                                              lab_identity={k: v for k, v in ident.items() if k != 'cluster_uid'})),
                      'an executable identity without the kube-system uid is a missing identity, never a node-names-only check')

    def test_the_factory_lab_identity_always_carries_the_cluster_uid_and_none_when_unreadable(self):
        """Review finding 3: the identity every executable admission uses (factory_cli.lab_identity) names the lab's kube-system
        UID, so a NODES-VERIFY made on another cluster with the same node names is refused, and an unreadable UID refuses."""
        lab = {'context': 'kind-odys-local', 'image_repository': 'localhost/arena-runtime', 'image_digest': self.GOOD_ID,
               'candidate': {'source': {'revision': self.REV}}}
        for script, want in (('case "$*" in *nodes*) echo "n1 n2";; *kube-system*) echo "ks-uid-9";; esac', 'ks-uid-9'),
                             ('case "$*" in *nodes*) echo "n1 n2";; *) exit 1;; esac', None)):
            k = os.path.join(self.d, 'kubectl-%s' % want)
            with open(k, 'w') as f:
                f.write('#!/bin/sh\n%s\n' % script)
            os.chmod(k, 0o755)
            ident = factory_cli.lab_identity(lab, kubectl=k)
            self.assertEqual((ident['nodes'], ident['cluster_uid']), (['n1', 'n2'], want))
        iv, nv, names = self.verified()
        ident = dict(factory_cli.lab_identity(lab, kubectl=k), nodes=names)
        self.assertIn('kube-system uid', str(pl.offer_problem('F06', store_root=self.store, lab_identity=ident)))

    def test_every_clause_of_the_identity_predicate_refuses_and_writes_nothing(self):
        cases = {
            'layers': dict(RootFS={'Layers': ['sha256:' + 'a' * 64, 'sha256:' + 'b' * 64, 'sha256:' + 'c' * 64]}),
            'env': dict(cfg_Env=['PATH=/usr/bin', 'ARENA_ROLE=node', 'ARENA_DEPLOY_VARIANT=bad-v1', 'EXTRA=1']),
            'labels': dict(cfg_Labels={'org.opencontainers.image.revision': self.REV}),
            'config': dict(cfg_Cmd=['--fault']),
            'bad_distinct': dict(Id=self.GOOD_ID),
        }
        for cid, over in cases.items():
            imgs, hist = self.images(**over)
            with self.subTest(cid), self.assertRaises(self.v.Refused) as cm:
                self.v.verify_images(self.store, self.good_ref, 'localhost/arena-runtime:bad-v1', sh=_ImageSh(imgs, hist))
            self.assertIn(cid, [c['id'] for c in cm.exception.checks if c['status'] == 'FAIL'])
            self.assertFalse(os.path.lexists(self.v.record_paths(self.store)[1]), cid)
        imgs, hist = self.images()
        hist['localhost/arena-runtime:bad-v1'][0]['Size'] = '12kB'          # an added layer in the history
        with self.assertRaisesRegex(self.v.Refused, 'history'):
            self.v.verify_images(self.store, self.good_ref, 'localhost/arena-runtime:bad-v1', sh=_ImageSh(imgs, hist))
        imgs, hist = self.images()
        with self.assertRaisesRegex(self.v.Refused, 'good_pinned'):            # the tag resolved to another good image
            self.v.verify_images(self.store, 'localhost/arena-runtime@' + self.GOOD_ID, 'localhost/arena-runtime:bad-v1',
                                 sh=_ImageSh(dict(imgs, **{self.GOOD_ID: dict(imgs[self.GOOD_ID], Id='sha256:' + '9' * 64)}), hist))
        with self.assertRaisesRegex(self.v.Refused, 'pinned'):
            self.v.verify_images(self.store, 'localhost/arena-runtime:latest', 'x', sh=_ImageSh(imgs, hist))
        other = bf.Fixture(os.path.join(self.d, 'b2'), revision='c' * 40)   # the images were built from another revision
        with mock.patch.dict(os.environ, {'ODYS_BUILD_HOME': other.home}), self.assertRaisesRegex(self.v.Refused, 'good_revision'):
            self.v.verify_images(self.store, self.good_ref, 'localhost/arena-runtime:bad-v1', sh=_ImageSh(imgs, hist))
        with mock.patch.dict(os.environ, {'ODYS_BUILD_HOME': os.path.join(self.d, 'no-build')}), \
                self.assertRaisesRegex(self.v.Refused, 'no readable build manifest'):
            self.v.verify_images(self.store, self.good_ref, 'localhost/arena-runtime:bad-v1', sh=_ImageSh(imgs, hist))
        self.assertFalse(os.path.lexists(self.v.record_paths(self.store)[0]), 'nothing at all was written')

    def test_nodes_refuse_unless_every_ready_node_holds_both_images(self):
        imgs, hist = self.images()
        self.v.verify_images(self.store, self.good_ref, 'localhost/arena-runtime:bad-v1', sh=_ImageSh(imgs, hist))
        both = [self.good_ref, self.bad_ref]
        cases = {
            'does not hold': [self.node('n1', both), self.node('n2', [self.good_ref])],
            'is not Ready': [self.node('n1', both), self.node('n2', both, ready='False')],
            'no nodes': [],
        }
        for why, nodes in cases.items():
            with self.subTest(why), self.assertRaisesRegex(self.v.Refused, why):
                self.v.verify_nodes(self.store, 'kind-odys-local', kube=_NodeKube(nodes))
        with self.assertRaisesRegex(self.v.Refused, 'could not be read|node image check failed'):
            self.v.verify_nodes(self.store, 'kind-odys-local', kube=_NodeKube([], fail=True))
        with self.assertRaisesRegex(self.v.Refused, 'kube-system UID'):
            self.v.verify_nodes(self.store, 'kind-odys-local', kube=_NodeKube([self.node('n1', both)], uid=''))
        self.assertFalse(os.path.lexists(self.v.record_paths(self.store)[2]))
        class Vanishing(_NodeKube):                 # the nodes are gone after the one read
            def run(self, *args):
                out = super().run(*args)
                if args[1] == 'nodes':
                    self.nodes = []
                return out
        rec = self.v.verify_nodes(self.store, 'kind-odys-local', kube=Vanishing([self.node('n1', both)]))
        self.assertEqual(sorted(rec['nodes']), ['n1'], 'the node list that was checked is the one recorded')
        os.chmod(self.v.record_paths(self.store)[2], 0o600)
        os.remove(self.v.record_paths(self.store)[2])
        class Appearing(_NodeKube):                 # review finding 2: a node joins after the node list was read
            def run(self, *args):
                out = super().run(*args)
                if args[1] == 'nodes':
                    self.nodes = self.nodes + [{'metadata': {'name': 'n-new', 'uid': 'u'},
                                                'status': {'conditions': [{'type': 'Ready', 'status': 'False'}], 'images': []}}]
                return out
        kube = Appearing([self.node('n1', both)])
        rec = self.v.verify_nodes(self.store, 'kind-odys-local', kube=kube)
        self.assertEqual(sorted(rec['nodes']), ['n1'], 'only the nodes that were checked are recorded')
        self.assertEqual(sum(1 for c in kube.calls if c[1] == 'nodes'), 1, 'one node list is both checked and recorded')
        os.chmod(self.v.record_paths(self.store)[2], 0o600)
        os.remove(self.v.record_paths(self.store)[2])
        kube = _NodeKube([self.node('n1', both)])
        self.v.verify_nodes(self.store, 'kind-odys-local', kube=kube)
        self.assertTrue(all(c[0] == 'get' for c in kube.calls), 'read-only')

    def test_nodes_need_a_pass_image_verify_and_no_record_is_ever_replaced(self):
        with self.assertRaisesRegex(self.v.Refused, 'run `images` first'):
            self.v.verify_nodes(self.store, 'kind-odys-local', kube=_NodeKube([]))
        d, iv_path, nv_path = self.v.record_paths(self.store)
        os.makedirs(d, mode=0o700)
        both = [self.good_ref, self.bad_ref]
        for over in ({'verdict': 'FAIL'}, {'schema': 'other'}, {'bad_image': 'localhost/arena-runtime:bad-v1'}):
            rec = dict({'schema': 'day8-eng.def010.image-verify.v1', 'verdict': 'PASS', 'good_image': self.good_ref,
                        'bad_image': self.bad_ref}, **over)
            with open(iv_path, 'w') as f:
                json.dump(rec, f)
            with self.subTest(over), self.assertRaisesRegex(self.v.Refused, 'is not a PASS record'):
                self.v.verify_nodes(self.store, 'kind-odys-local', kube=_NodeKube([self.node('n1', both)]))
            self.assertFalse(os.path.lexists(nv_path))
        os.remove(iv_path)
        iv, nv, _ = self.verified()
        before = [open(p, 'rb').read() for p in self.v.record_paths(self.store)[1:]]
        imgs, hist = self.images()
        with self.assertRaisesRegex(self.v.Refused, 'never replaced'):
            self.v.verify_images(self.store, self.good_ref, 'localhost/arena-runtime:bad-v1', sh=_ImageSh(imgs, hist))
        with self.assertRaisesRegex(self.v.Refused, 'never replaced'):
            self.v.verify_nodes(self.store, 'kind-odys-local', kube=_NodeKube([]))
        self.assertEqual([open(p, 'rb').read() for p in self.v.record_paths(self.store)[1:]], before)

    def test_the_command_line_exits_1_with_the_reason_and_writes_nothing(self):
        r = subprocess.run([sys.executable, '-I', '-B', os.path.join(lab_env.REPO, 'factory', 'f06_image_verify.py'),
                            'images', '--store', self.store, '--good-image', 'localhost/arena-runtime:latest', '--bad-tag', 'x'],
                           capture_output=True, text=True, timeout=120)
        self.assertEqual(r.returncode, 1, r.stderr)
        self.assertEqual(json.loads(r.stdout)['verdict'], 'REFUSED')
        r = subprocess.run([sys.executable, '-I', '-B', os.path.join(lab_env.REPO, 'factory', 'f06_image_verify.py'),
                            'images', '--store', self.store, '--good-im', 'x', '--bad-tag', 'x'], capture_output=True, text=True, timeout=120)
        self.assertEqual(r.returncode, 2, 'no abbreviated options')
        self.assertFalse(os.path.lexists(self.v.record_paths(self.store)[0]))

    def test_f06_is_refused_at_an_executable_admission_without_the_lab_node_identity(self):
        _, _, names = self.verified()
        ident = {'runtime_image': self.good_ref, 'revision': self.REV}
        for nodes in (None, []):
            with self.subTest(nodes=nodes):
                b, why = pl.f06_problems(self.store, nodes_required=True, **dict(ident, nodes=nodes))
                self.assertIsNone(b)
                self.assertIn('node identity is unavailable', ' '.join(why))
                self.assertIn('node identity is unavailable', pl.offer_problem('F06', store_root=self.store, lab_identity=dict(ident, nodes=nodes)))
        self.assertIn('node identity is unavailable', pl.offer_problem('F06', store_root=self.store, lab_identity=ident),
                      'a live identity without node names is a missing identity')
        # the preview stays honest and records-only: no lab identity, or the catalogue's records-only precondition
        self.assertIsNone(pl.offer_problem('F06', store_root=self.store))
        self.assertEqual(pl.f06_problems(self.store, runtime_image=self.good_ref, revision=self.REV)[1], [])
        os.chmod(os.path.join(self.store, 'f06'), 0o700)
        for p in self.v.record_paths(self.store)[1:]:
            os.chmod(p, 0o600)
            os.remove(p)
        self.assertIn('no verified bad-deploy image', pl.offer_problem('F06', store_root=self.store))

    def test_every_executable_f06_and_ic1_admission_refuses_without_the_node_and_cluster_identity(self):
        """Part A (scenario eligibility): the three executable boundaries -- offer_problem with a lab identity, a non-preview
        select, and plan_episode's bad-image binding -- refuse F06 and IC-1 when the node names or the kube-system uid are
        missing; only the preview (no lab identity) stays records-only."""
        _, _, names = self.verified()
        full = {'runtime_image': self.good_ref, 'revision': self.REV, 'nodes': names, 'cluster_uid': 'ks-uid-1'}
        no_uid = {k: v for k, v in full.items() if k != 'cluster_uid'}
        b, why = pl.f06_problems(self.store, nodes_required=True, **no_uid)
        self.assertIsNone(b)
        self.assertIn('kube-system uid', ' '.join(why))
        self.assertIn('kube-system uid', str(pl.offer_problem('IC-1', self.store, no_uid)))
        self.assertIsNone(pl.offer_problem('F06', store_root=self.store), 'the preview stays records-only')
        wd = os.path.join(self.d, 'sel')
        for fam in ('F06', 'IC-1'):
            with self.subTest(family=fam), self.assertRaises(pl.PlannerRefused) as cm:
                pl.select(fam, None, None, {}, self.store, 'ks-uid-1', wd, lab_identity=None,
                          planner_fn=lambda *a, **kw: self.fail('a select without the lab identity never plans F06'))
            self.assertIn('node identity is unavailable', str(cm.exception))
        lab = {'store': self.store, 'context': 'kind-odys-local', 'policy': {}, 'candidate': {'source': {'revision': self.REV}}}
        for ident, rx in ((no_uid, 'kube-system uid'), (dict(full, nodes=None), 'node identity is unavailable')):
            with self.subTest(ident=sorted(ident)), \
                    mock.patch.object(factory_cli, 'lab_identity', lambda lab_, ident=ident: dict(ident)), \
                    mock.patch.object(factory_cli.planner, 'offer_problem', lambda *a, **kw: None), \
                    mock.patch.object(factory_cli.hc, 'host_gate', lambda *a, **kw: self.fail('refused before the host gate')), \
                    self.assertRaises(factory_cli.FactoryRefused) as cm:
                factory_cli.plan_episode(lab, 'F06', os.path.join(self.d, 'work'), 1, log=lambda s: None)
            self.assertIn(rx, str(cm.exception))

    def test_a_plan_reports_a_missing_bad_image_as_would_build_and_an_executed_run_still_refuses(self):
        """`odys run --plan` builds nothing: F06 (and IC-1's F06 member) without its verified bad image is PLANNED with the
        image reported as WOULD_BUILD (the executed run builds, loads and verifies it from arena/Dockerfile.bad-deploy).
        The node and cluster identity is still required, and an executed run still refuses without verified records."""
        _, _, names = self.verified()
        full = {'runtime_image': self.good_ref, 'revision': self.REV, 'nodes': names, 'cluster_uid': 'ks-uid-1'}
        empty = os.path.join(self.d, 'empty-store')
        os.makedirs(empty)
        for fam in ('F06', 'IC-1'):
            with self.subTest(family=fam):
                self.assertIn('no verified bad-deploy image', str(pl.offer_problem(fam, empty, full)))
                self.assertIsNone(pl.offer_problem(fam, empty, full, bad_image_pending=True))
                self.assertIn('kube-system uid', str(pl.offer_problem(fam, empty, dict(full, cluster_uid=None), bad_image_pending=True)))

                class Stop(Exception):
                    pass

                def planner_fn(*a, **kw):
                    raise Stop()
                with self.assertRaisesRegex(pl.PlannerRefused, 'no verified bad-deploy image'):
                    pl.select(fam, 'exe', {}, {}, empty, 'ks-uid-1', os.path.join(self.d, 'sel'), host={'mem_available_gib': 60.0},
                              lab_identity=full, planner_fn=planner_fn)
                with self.assertRaises(Stop, msg='a plan goes on to judge worlds'):
                    pl.select(fam, 'exe', {}, safety_policy.load(), empty, 'ks-uid-1', os.path.join(self.d, 'sel'),
                              host={'mem_available_gib': 60.0}, lab_identity=full, planner_fn=planner_fn, bad_image_pending=True)
        lab = {'store': empty, 'context': 'kind-odys-local', 'policy': {}, 'candidate': {'source': {'revision': self.REV}},
               'image_repository': 'localhost/arena-runtime', 'image_digest': self.GOOD_ID}
        seen = {}
        sel = {'key': 'f06.7', 'seed': 7, 'explanation': 'eligible', 'rejected': []}
        with mock.patch.object(factory_cli, 'lab_identity', lambda lab_: dict(full)), \
                mock.patch.object(factory_cli.hc, 'host_gate', lambda *a, **kw: {'status': factory_cli.hc.VERIFIED, 'reason': 'ok'}), \
                mock.patch.object(factory_cli, 'fresh_environment', lambda *a, **kw: {'cluster': {'uid': 'ks-uid-1'}}), \
                mock.patch.object(factory_cli, 'verify_build_and_policy', lambda *a: None), \
                mock.patch.object(factory_cli.planner, 'ensure_planner', lambda *a: ('exe', 'tree')), \
                mock.patch.object(factory_cli, 'judge_authority', lambda *a: ({'cluster_cpu_milli': 1, 'cluster_memory_mib': 1,
                                                                              'cluster_pods': 1, 'nodes': []}, {})), \
                mock.patch.object(factory_cli.planner, 'world_block', lambda *a, **kw: {}), \
                mock.patch.object(factory_cli.planner, 'select', lambda *a, **kw: seen.setdefault('select', kw) and dict(sel)), \
                mock.patch.object(factory_cli.planner, 'release_seed', lambda store, s, why: seen.setdefault('released', why)), \
                mock.patch.object(factory_cli, '_prepare_selected', lambda *a, **kw: self.fail('a WOULD_BUILD plan writes no inputs')):
            out = factory_cli.run_family(lab, 'F06', 1, os.path.join(self.d, 'run'), log=lambda s: None, plan_only=True)
            a = out['attempts'][-1]
            self.assertEqual(a['result'], 'PLANNED (--plan-only: not executed)')
            self.assertEqual((a['would_build']['status'], a['would_build']['recipe']), ('WOULD_BUILD', 'arena/Dockerfile.bad-deploy'))
            self.assertIn('no verified bad-deploy image', ' '.join(a['would_build']['reasons']))
            self.assertEqual((a['world'], seen['select']['bad_image_pending'], seen['released']), ({'key': 'f06.7', 'seed': 7}, True, 'plan only'))
            with self.assertRaisesRegex(factory_cli.FactoryRefused, 'no verified bad-deploy image'):
                factory_cli.plan_episode(lab, 'F06', os.path.join(self.d, 'work-x'), 1, log=lambda s: None)
        inv = le._new_invocation_dir(empty, NOW)
        factory_cli.invocation_dir(empty, inv)
        common.write_once(os.path.join(inv, 'RESULT.json'), out, mode=0o444)
        planned = le._child_outcome('F06', inv, 0, False)
        self.assertEqual((planned['outcome'], planned['would_build']['status']), ('PLANNED', 'WOULD_BUILD'))


if __name__ == '__main__':
    unittest.main()
