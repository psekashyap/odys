"""Tests of the LOCAL development environment (ops/factory/v2/local_env.py) on a simulated container runtime.

    python3 -I -B ops/factory/v2/tests/test_v2_local_env.py

No Docker daemon, kind or cluster is touched: every external command goes to FakeHost, which keeps the state a real host
would (kind clusters, node containers and their caps, kubeconfig contexts, namespaces) and records each argv. What these
tests hold: `up` creates only its own named cluster, bounded, and refuses anything it does not own; a start that does not
finish deletes only a cluster that its own `kind create` reported as created, records a removal only when the cluster is
seen to be gone, revalidates the cluster before it records or removes it, holds a stop while `kind create` runs and
explains what it leaves; nothing is asked of the user; the session record cannot serve as a Factory
approval; `run` executes nothing; `down` deletes only what the ledger proves this tool created; one writer at a time;
STOP holds.
"""
import contextlib
import glob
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
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2 import catalog, common, lab_env, lifecycle, local_env as le  # noqa: E402
from v2 import factory_cli, store as store_mod  # noqa: E402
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

    def __call__(self, argv, timeout_s=None, input_text=None, new_session=False):
        self.calls.append(list(argv))
        if new_session:
            self.isolated.append(list(argv))
        a = list(argv)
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
            if rest[:3] == ['get', 'namespace', 'kube-system']:
                return 0, c['uid'], ''
            if rest[:2] == ['get', 'nodes']:
                return 0, json.dumps({'items': [{'metadata': {'name': a[2][len('kind-'):] + '-control-plane'},
                                                 'status': {'conditions': [{'type': 'Ready', 'status': 'True'}],
                                                            'allocatable': {'cpu': '8', 'memory': '16Gi', 'pods': str(c['pods'])}}}]}), ''
            if rest[:2] == ['get', 'namespaces']:
                return 0, ' '.join(c['ns']), ''
            if rest[:2] == ['get', 'namespace']:
                return (0, rest[2], '') if rest[2] in c['ns'] else (1, '', 'namespaces "%s" not found' % rest[2])
            if rest[:2] == ['create', 'namespace']:
                if rest[2] in c['ns']:
                    return 1, '', 'namespaces "%s" already exists' % rest[2]
                c['ns'].append(rest[2])
                return 0, '', ''
            if rest[:2] == ['apply', '-f']:
                return self._apply_rbac(c, common.read_text(rest[2]))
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
            if kind not in ('Role', 'ClusterRole'):
                continue
            ns = next((ln.split(': ', 1)[1] for ln in lines if ln.startswith('  namespace: ')), None)
            rule = None
            for ln in lines:
                if ln.startswith('- apiGroups: '):
                    rule = {'names': None}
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
        self.assertEqual((out['mode'], out['automatic_remediation']), ('OBSERVE', False))
        for call in self.host.calls:
            if call[0] == 'kubectl' and call[1:3] != ['config', 'view']:
                self.assertEqual(call[1:3], ['--context', 'kind-odys-local'], 'kubectl always gets the explicit local context')
        kinds = self.event_kinds()
        self.assertEqual(kinds[:4], ['SESSION_ISSUED', 'CREATE_CLUSTER', 'CLUSTER_RECORDED', 'LIMITS_APPLY'])
        self.assertTrue(lab_env.Ledger(self.home, 'odys-local').chain_ok())

    def test_up_prepares_an_observe_only_connector_bound_to_the_local_cluster(self):
        from v2.connector import engine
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
        self.assertEqual(sha, con['config_sha256'], 'the identity an operator pins (governance live.connector_config_sha256)')
        self.assertEqual((cfg['mode'], cfg['executor']['enabled']), ('OBSERVE', False), 'nothing is enabled: never live by itself')
        self.assertEqual((con['mode'], con['executor_enabled']), ('OBSERVE', False))
        exe = cfg['executor']
        self.assertEqual((exe['kubeconfig'], exe['context']), (os.path.join(self.home, 'kubeconfig'), 'kind-odys-local'),
                         'bound to the local cluster only, never ~/.kube/config or another context')
        self.assertEqual(engine.executor_binding_problems(exe), [], 'kubectl and kubeconfig are pinned by the sha256 of their bytes')
        self.assertEqual(con['executor_binding_problems'], [])
        before = os.stat(con['config']).st_ino
        again = self.up(now=NOW + 60, sh=kind_writes_kubeconfig, which=lambda t: kubectl if t == 'kubectl' else '/usr/bin/tool')
        self.assertEqual(again['connector']['config_sha256'], sha, 'the same cluster gives the same config')
        self.assertEqual(os.stat(con['config']).st_ino, before, 'an unchanged config is not rewritten')

    def test_the_connector_config_says_what_does_not_bind_when_the_kubeconfig_cannot_be_read(self):
        out = self.up()                                    # the fake kind writes no kubeconfig and no kubectl exists
        con = out['connector']
        self.assertEqual((con['mode'], con['executor_enabled'], con['config_problems']), ('OBSERVE', False, []))
        self.assertIn('executor.kubeconfig_sha256', con['executor_binding_problems'])
        self.assertIn('executor.kubectl_sha256', con['executor_binding_problems'])

    # ------------------------------------------------------------------------------------------- rbac
    def adopted_policy(self, namespace='shop', tag='p'):
        """An ADOPTED remediation policy, through the real lifecycle (operator delegation, draft, independent review, adopt)."""
        from v2.connector import policy as pol
        d = os.path.join(self.d, 'policy-' + tag)
        os.makedirs(os.path.join(d, 'approvals'))
        deleg = os.path.join(d, 'DELEGATION.md')
        with open(deleg, 'w') as f:
            f.write('operator delegation: adopt a local remediation policy\n')
        body = {'policy_id': 'local-pol', 'version': 1, 'principals': ['odys-brain'], 'approvers': ['alice'],
                'namespaces_allowed': [namespace], 'approvals_dir': os.path.join(d, 'approvals'), 'approval_required': ['rollback', 'load_shed'],
                'budgets': {'global': {'max': 5, 'window_s': 3600}, 'per_service': {'max': 2, 'window_s': 3600}},
                'cooldowns': {'per_target_s': 300, 'global_s': 0},
                'blast_radius': {'max_pods_affected': 4, 'max_capacity_reduction_fraction': 0.5},
                'capacity': {'scale_up_requires_headroom': True, 'safety_margin': 0.25, 'max_environment_age_s': 900},
                'rollout_suppression': {'refuse_while_rollout_in_progress': True, 'refuse_experiment_namespaces': True},
                'max_ttl_s': 900, 'executor_timeout_s': 30,
                'rules': [{'rule_id': 'checkout', 'selector': {'namespace': namespace, 'kind': 'deployment', 'name': 'checkout'},
                           'actions': ['restart', 'scale', 'rollback'], 'scale': {'min_replicas': 1, 'max_replicas': 4, 'max_step': 2}}]}
        draft = pol.draft(deleg, {'ref': 'OP-1', 'text': 'I delegate policy adoption.'}, body)
        review = os.path.join(d, 'REVIEW.md')
        with open(review, 'w') as f:
            f.write('VERDICT: NO BLOCKER\nreviewed draft %s\n' % draft['content_sha256'])
        path = pol.adopt(draft, review, os.path.join(d, 'adopted'))
        return path, common.read_json(path)['content_sha256']

    def rbac(self, policy, sha, **kw):
        kw.setdefault('sh', self.host)
        kw.setdefault('now', NOW + 30)
        return le.rbac(self.home, policy, sha, **kw)

    def test_rbac_grants_the_executor_exactly_the_adopted_policy_on_the_owned_cluster(self):
        from v2.connector import policy as pol
        self.up()
        self.host.clusters['odys-local']['ns'].append('shop')
        policy, sha = self.adopted_policy()
        before = len(self.host.calls)
        out = self.rbac(policy, sha)
        self.assertEqual(out['status'], 'VERIFIED', out)
        rec = common.read_json(policy)
        with open(out['manifest']) as f:
            self.assertEqual(f.read(), pol.rbac_manifest(rec, le.RBAC_SA_NAMESPACE, le.RBAC_SA), 'the existing generator, unchanged')
        self.assertEqual(os.stat(out['manifest']).st_mode & 0o777, 0o444)
        self.assertEqual(self.host.clusters['odys-local']['rbac_applies'], [pol.rbac_manifest(rec, le.RBAC_SA_NAMESPACE, le.RBAC_SA)])
        self.assertIn(le.RBAC_SA_NAMESPACE, self.host.clusters['odys-local']['ns'])
        pos = [c for c in out['checks'] if c['expect'] == 'yes']
        neg = [c for c in out['checks'] if c['expect'] == 'no']
        self.assertEqual(len(pos), len(pol.executor_can_i(rec)), 'every permission the policy needs is checked')
        self.assertGreaterEqual(len(neg), 6)
        self.assertTrue(all(c['result'] == c['expect'] for c in out['checks']), out['checks'])
        for call in self.host.calls[before:]:
            if call[0] == 'kubectl' and call[1:3] != ['config', 'view']:
                self.assertEqual(call[1:3], ['--context', 'kind-odys-local'], 'only the exact local context is addressed')
            if 'can-i' in call:
                self.assertEqual(call[-2:], ['--as', 'system:serviceaccount:%s:%s' % (le.RBAC_SA_NAMESPACE, le.RBAC_SA)],
                                 'checked as the executor identity, never as the admin kubeconfig')
        self.assertEqual(self.event_kinds()[-1], 'RBAC_APPLIED')
        self.assertEqual((out['policy_sha256'], out['executor_enabled']), (sha, False), 'the executor stays disabled: OBSERVE')
        cfg = common.read_json(os.path.join(self.home, 'connector', 'config.json'))
        self.assertEqual((cfg['mode'], cfg['executor']['enabled']), ('OBSERVE', False))

    def test_rbac_twice_is_idempotent(self):
        self.up()
        self.host.clusters['odys-local']['ns'].append('shop')
        policy, sha = self.adopted_policy()
        first = self.rbac(policy, sha)
        ino = os.stat(first['manifest']).st_ino
        n = len(self.host.calls)
        second = self.rbac(policy, sha, now=NOW + 90)
        self.assertEqual(second['status'], 'VERIFIED')
        self.assertEqual((second['manifest'], second['manifest_sha256']), (first['manifest'], first['manifest_sha256']))
        self.assertEqual(os.stat(second['manifest']).st_ino, ino, 'the manifest is written once')
        self.assertFalse([c for c in self.host.calls[n:] if c[0] == 'kubectl' and c[3:4] == ['create']], 'the namespace is not created again')
        self.assertEqual(self.host.clusters['odys-local']['ns'].count(le.RBAC_SA_NAMESPACE), 1)

    def test_an_identity_with_more_than_the_policy_fails_the_negative_checks(self):
        self.up()
        c = self.host.clusters['odys-local']
        c['ns'].append('shop')
        c['extra'] = [('shop', {'resources': ['secrets'], 'verbs': ['get'], 'names': None})]   # a binding odys did not make
        policy, sha = self.adopted_policy()
        out = self.rbac(policy, sha)
        self.assertEqual(out['status'], 'NOT_VERIFIED')
        self.assertEqual([x['argv'][2:4] for x in out['checks'] if x['result'] != x['expect']], [['get', 'secrets']])
        self.assertEqual(self.event_kinds()[-1], 'RBAC_NOT_VERIFIED')

    def test_rbac_refuses_anything_that_is_not_the_owned_local_cluster_and_an_exactly_pinned_policy(self):
        policy, sha = self.adopted_policy()
        with self.assertRaises(le.LocalRefused) as cm:                      # nothing created yet
            self.rbac(policy, sha)
        self.assertIn('no local cluster', str(cm.exception))
        self.assertEqual(self.host.calls, [])
        self.up()
        self.host.clusters['odys-local']['ns'].append('shop')
        for bad_sha, why in (('0' * 64, 'operator-pinned'), ('', 'pinned sha256')):
            with self.assertRaises(le.LocalRefused) as cm:
                self.rbac(policy, bad_sha)
            self.assertIn(why, str(cm.exception))
        n = len(self.host.calls)
        self.host.clusters['odys-local']['uid'] = 'replaced-cluster'          # not the cluster the ledger recorded
        with self.assertRaises(le.LocalRefused) as cm:
            self.rbac(policy, sha)
        self.assertIn('UNKNOWN_CLUSTER', str(cm.exception))
        self.assertFalse([c for c in self.host.calls[n:] if 'apply' in c or 'create' in c], 'a mismatched target is never changed')

    def test_rbac_refuses_reserved_and_absent_namespaces(self):
        self.up()
        # kube-*, default, local-path-storage and arena-* are refused by the policy itself at adoption; the connector's own
        # service-account namespace is one a policy may name but the local cluster reserves
        for ns, why in ((le.RBAC_SA_NAMESPACE, 'reserved namespace'),
                        ('shop', 'does not exist in the local cluster')):
            policy, sha = self.adopted_policy(namespace=ns, tag=ns)
            n = len(self.host.calls)
            with self.assertRaises(le.LocalRefused) as cm:
                self.rbac(policy, sha)
            self.assertIn(why, str(cm.exception))
            self.assertFalse([c for c in self.host.calls[n:] if c[0] == 'kubectl' and c[3:4] in (['apply'], ['create'])])

    def test_rbac_refuses_under_stop_and_with_an_expired_session(self):
        self.up()
        self.host.clusters['odys-local']['ns'].append('shop')
        policy, sha = self.adopted_policy()
        open(os.path.join(self.home, 'STOP'), 'w').close()
        with self.assertRaises(le.LocalRefused) as cm:
            self.rbac(policy, sha)
        self.assertIn('STOP', str(cm.exception))
        os.unlink(os.path.join(self.home, 'STOP'))
        with self.assertRaises(le.LocalRefused) as cm:
            self.rbac(policy, sha, now=NOW + 400 * 3600)
        self.assertIn('expired', str(cm.exception))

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
                    self.assertIn('`odys local down`', str(cm.exception))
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
        self.assertIn('If no `odys local` command is running', reason, 'and the removal is offered only for when none runs')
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
        self.assertIn('`odys local down` first', str(cm.exception), 'the limits of a recorded cluster are fixed for its life')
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
        self.assertIn('`odys local down` first', str(cm.exception))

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
            self.assertIn('another `odys local` command', str(cm.exception))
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
        for change in ({'automatic_remediation': True}, {'mode': 'AUTO_RECOVER'}, {'expires_at': '2099-01-01T00:00:00Z'}):
            self.assertTrue(le.session_problems(dict(rec, **change), 'odys-local', NOW + 1), change)
        self.assertTrue(le.session_problems(rec, 'odys-local-x', NOW + 1), 'a session is for one cluster')

    def test_the_session_is_not_an_approval_and_the_factory_does_not_accept_it(self):
        """The simplified local permission must not reach the Factory path: not as a lab scope, not from the local home,
        and not when somebody copies it into a store's approved/ directory."""
        out = self.up()
        rec = common.read_json(out['session']['path'])
        self.assertIs(rec['operator_is_human'], False)
        self.assertIs(rec['separate_human_review'], False)
        self.assertIn('a Factory lab', rec['not_valid_for'])
        with self.assertRaises(factory_cli.FactoryRefused):
            factory_cli.lab_context(self.home)                                 # the local home is not an operator store
        store = os.path.join(self.d, 'store')
        store_mod.init(store, 'synthetic-operator')
        approved = os.path.join(store, 'approved')
        planted = os.path.join(approved, 'LAB-SCOPE-99.json')
        shutil.copy(out['session']['path'], planted)
        self.assertTrue(lab_env.scope_problems(rec, planted, store, NOW + 1), 'lab_env refuses it as an infrastructure scope')
        with self.assertRaises(lab_env.LabRefused):
            lab_env.load_scope(store, 'approved/LAB-SCOPE-99.json', now=NOW + 1)
        self.assertEqual(store_mod.problems(store), [])
        with self.assertRaises(factory_cli.FactoryRefused) as cm:
            factory_cli.lab_context(store, now=NOW + 1)
        self.assertIn('no human-approved LAB infrastructure scope', str(cm.exception))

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

    def test_run_and_status_state_the_world_fit_and_world_size_stays_until_the_session_caps_fit(self):
        self.up()
        out = le.run(self.home, ['F03'], now=NOW + 1)
        self.assertFalse(out['world_fit']['fits'])
        self.assertIn('WORLD_SIZE', out['scenarios'][0]['blockers'])
        self.assertIn('--cpus %(cpus)d --memory-gib %(memory_gib)d --max-pods %(max_pods)d --min-free-disk-gib %(min_free_disk_gib)d'
                      % le.EXECUTION_LIMITS, out['blockers']['WORLD_SIZE']['needs'])
        self.assertFalse(self.status()['world_fit']['fits'])
        le.down(self.home, sh=self.host)
        self.host.cpus, self.host.memory = 12, 16 * le.GIB
        self.assertEqual(self.up(limits=dict(le.EXECUTION_LIMITS))['status'], 'UP')
        out = le.run(self.home, ['F03', 'F02'], now=NOW + 2)
        self.assertTrue(out['world_fit']['fits'])
        self.assertTrue(self.status()['world_fit']['fits'])
        for r in out['scenarios']:
            self.assertNotIn('WORLD_SIZE', r['blockers'])
            self.assertTrue({'RELEASE_BUILD', 'LOCAL_ADMISSION', 'CAPACITY_CALIBRATION'} <= set(r['blockers']), 'the others still hold')
        self.assertNotIn('WORLD_SIZE', out['blockers'])
        self.assertEqual((out['status'], out['executed']), ('BLOCKED', 0))

    def test_run_executes_nothing_and_says_why_for_each_of_the_fourteen(self):
        self.up()
        calls = len(self.host.calls)
        out = le.run(self.home, le.scenario_ids(), now=NOW + 1)
        self.assertEqual(len(self.host.calls), calls, 'run never addresses the cluster')
        self.assertEqual((out['status'], out['executed']), ('BLOCKED', 0))
        self.assertEqual([r['scenario'] for r in out['scenarios']], list(catalog.SCENARIOS))
        self.assertEqual(len(out['scenarios']), 14)
        self.assertEqual(out['counts'], {'RUNNABLE_AND_VERIFIED': 0, 'IMPLEMENTED_NOT_TESTED': 0, 'BLOCKED_BY_DEPENDENCY': 14, 'UNSUPPORTED': 0, 'FAILED': 0})
        for r in out['scenarios']:
            self.assertFalse(r['executed'])
            self.assertTrue(set(le.COMMON_BLOCKERS) <= set(r['blockers']))
            self.assertTrue(all(b in out['blockers'] and out['blockers'][b]['needs'] for b in r['blockers']))
        last = self.events()[-1]
        self.assertEqual((last['kind'], last['status']), ('RUN_REFUSED', 'BLOCKED'), 'the ledger records a refusal, never an execution')
        with self.assertRaises(le.LocalRefused) as cm:
            le.run(self.home, ['F99'])
        self.assertEqual(cm.exception.code, 64)

    def test_the_scenario_blockers_are_what_the_planner_answers_for_a_release_of_this_repository(self):
        """The table is checked against the planner itself, on an empty operator store, for a release whose revision is this
        checkout's commit: what it offers has no scenario blocker, and each refusal is the blocker the table names."""
        import subprocess
        from v2 import planner
        head = subprocess.run(['git', '-C', lab_env.REPO, 'rev-parse', 'HEAD'], capture_output=True, text=True).stdout.strip()
        if len(head) != 40:
            self.skipTest('not a git checkout: the planner identifies a release by its commit')
        store = os.path.join(self.d, 'store')
        store_mod.init(store, 'synthetic-operator')
        words = {'PRE_INJECTION_GATE': 'F02-MTA-1', 'LOCK_CONTENTION_LANE': 'F04-BOUNDED-LOCK', 'BAD_DEPLOY_IMAGE': 'bad-deploy image',
                 'PROVIDER_ACTUATOR': 'provider actuator', 'RELEASE_BINDING': 'RELEASE_NOT_INSTALLED'}
        for s in catalog.SCENARIOS:
            with self.subTest(s):
                why = planner.offer_problem(s, None, store, {'revision': head})
                table = le.SCENARIO_BLOCKERS.get(s, ())
                if not table:
                    self.assertIsNone(why, 'the planner offers %s on a release built here' % s)
                else:
                    self.assertTrue(any(words[b] in why for b in table), '%s: %s' % (s, why))
        self.assertEqual(planner.planner_identity(head)[1], [], 'the planner accepts the public commit as a release source')
        self.assertEqual(sorted(s for s in catalog.SCENARIOS if s not in le.SCENARIO_BLOCKERS), ['F01', 'F03', 'F05'])

    def test_every_blocker_names_code_that_exists(self):
        for b, d in le.BLOCKERS.items():
            for word in d['where'].replace(',', ' ').split():
                if '/' in word:
                    self.assertTrue(os.path.exists(os.path.join(lab_env.REPO, word)), '%s: %s' % (b, word))
        self.assertEqual(set(le.SCENARIO_BLOCKERS) | {'F01', 'F03', 'F05'}, set(catalog.SCENARIOS))
        self.assertEqual({b for bs in le.SCENARIO_BLOCKERS.values() for b in bs} | set(le.COMMON_BLOCKERS), set(le.BLOCKERS), 'no unused blocker')
        self.assertEqual(set(le.COMPOUND_MEMBERS), set(catalog.COMPOUND_KEYS))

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

    def test_the_plan_on_the_factory_topology_says_what_execute_would_run_and_what_the_factory_still_checks(self):
        self.up_factory()
        out = le.run(self.home, ['F01', 'F02'], now=NOW + 1)
        f01, f02 = out['scenarios']
        self.assertNotIn('LOCAL_ADMISSION', f01['blockers'], 'a Factory-topology session is the local admission (local_lab_context)')
        self.assertEqual(f02['blockers'][-1], 'PRE_INJECTION_GATE', 'the scenario gate stays')
        self.assertEqual((out['status'], out['executed']), ('BLOCKED', 0), 'still a plan: nothing was executed')
        self.assertIn('--execute', out['reason'])
        self.assertNotIn('no scenario can be executed', json.dumps(out))
        one_node = le.run(self.home + '-x', ['F01'], now=NOW + 1)
        self.assertIn('LOCAL_ADMISSION', one_node['scenarios'][0]['blockers'], 'without a Factory-topology session it stays')
        self.assertIn('--topology factory', le.BLOCKERS['LOCAL_ADMISSION']['needs'])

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
        self.assertIn('odys local down', str(cm.exception))


# ------------------------------------------------------------------- the Factory's own runner from `odys local run`
class LocalFactoryBase(FactoryBase):
    """The fixture: a Factory-topology local cluster, its kubeconfig, an operator store with the owner's own release and
    policy acts standing as fixtures, verified kubectl and module cache."""

    def setUp(self):
        super().setUp()
        self.out = self.up_factory()
        self.kubeconfig = os.path.join(self.home, 'kubeconfig')
        with open(self.kubeconfig, 'w') as f:
            f.write('apiVersion: v1\n')
        os.chmod(self.kubeconfig, 0o600)
        self.store = os.path.join(self.d, 'store')
        store_mod.init(self.store, 'synthetic-operator')
        os.makedirs(os.path.join(self.store, 'releases'), mode=0o700, exist_ok=True)
        common.write_once(os.path.join(self.store, 'releases', 'CANDIDATE.json'),
                          {'release_id': 'r1', 'source': {'revision': 'c' * 40}}, mode=0o444)
        # fixtures standing for the owner's own existing acts (`release lab-authorize`, policy adoption): never made by the code
        common.write_once(os.path.join(self.store, 'approved', 'LAB-RELEASE-r1-1.json'), {'fixture': True}, mode=0o444)
        common.write_once(os.path.join(self.store, 'approved', 'POLICY-1.ADOPTED.json'), {'fixture': True}, mode=0o444)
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
    """C1/C2: factory_cli.local_lab_context admits the verified ODYS-owned local cluster in place of the human LAB-SCOPE and
    keeps every other requirement of lab_context; `odys local run S --execute` reaches factory_cli.run_family in a child."""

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
                mock.patch.object(factory_cli, 'fresh_environment', lambda ctx, out, kubectl=None: seen.setdefault('discovery', kubectl) and
                                  {'cluster': {'uid': 'u'}}), \
                mock.patch.object(factory_cli, 'verify_authority_base', lambda *a: None), \
                mock.patch.object(factory_cli.planner, 'ensure_planner', ensure):
            with self.assertRaises(Stop):
                factory_cli.plan_episode(lab, 'F01', os.path.join(self.d, 'work'), 1, False, log=lambda s: None)
        self.assertEqual(seen, {'ident': k, 'discovery': k, 'modcache': m})
        calls = []
        with mock.patch.object(factory_cli.subprocess, 'run', lambda argv, **kw: calls.append(argv) or
                               mock.Mock(returncode=0, stdout='uid-1')):
            factory_cli.lab_env_uid(lab)
        self.assertEqual(calls[0][0], k)
        self.assertEqual(factory_cli._kubectl({}), factory_cli.KUBECTL_DEFAULT, 'a lab without configured paths keeps the defaults')
        self.assertEqual(factory_cli._modcache({}), os.path.expanduser(factory_cli.MODCACHE_DEFAULT))

    def test_the_prepare_step_hands_the_runner_the_verified_kubectl(self):
        k, _ = self.tools
        lab = {'store': self.store, 'policy': {}, 'release': {}, 'kubectl': k}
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
                factory_cli._prepare_selected(lab, sel, {}, {}, os.path.join(self.d, 'w'), 1, False, None, None)
        self.assertEqual(got['kubectl'], k)

    # ---- C1
    def test_the_verified_owned_local_cluster_is_admitted_with_the_release_and_policy_of_the_store(self):
        lab = self.ctx()
        self.assertEqual(lab['profile'], 'LOCAL')
        self.assertEqual((lab['store'], lab['local_home'], lab['context']), (self.store, os.path.abspath(self.home), 'kind-odys-local'))
        self.assertEqual(lab['scope_path'], self.out['session']['path'], 'the session takes the place of the human LAB-SCOPE')
        self.assertIs(lab['scope']['operator_is_human'], False, 'and says that it is no human approval')
        self.assertEqual(lab['lab_verify']['status'], 'VERIFIED')
        self.assertEqual({c['id'] for c in lab['lab_verify']['checks']} >= {'nodes', 'runtime_image', 'observability', 'ledger_chain',
                                                                             'resource_caps'}, True, lab['lab_verify']['checks'])
        self.assertEqual((lab['image_repository'], lab['image_digest']), (lab_env.RUNTIME_REPOSITORY, DIGEST))
        self.assertEqual(lab['release']['approval_rel'], os.path.join('approved', 'LAB-RELEASE-r1-1.json'))
        self.assertEqual(lab['release']['assurance'], factory_cli.release_proof.ASSURANCE_FACTORY_LAB)
        self.assertEqual(os.path.basename(lab['policy_path']), 'POLICY-1.ADOPTED.json')
        self.assertEqual((lab['kubectl'], lab['modcache']), self.tools)
        with self.assertRaises(factory_cli.FactoryRefused):
            factory_cli.lab_context(self.store, now=NOW + 5)    # lab_context is unchanged: still no human scope, still refused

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
        with mock.patch.dict(factory_cli.catalog_bindings(), {'c' * 40: {'runtime_image': {'digest': 'sha256:' + 'cd' * 32}}}):
            refused('catalog')
        self.ctx()                                             # all restored: admitted again
        os.chmod(os.path.join(self.store, 'approved'), 0o700)
        os.remove(os.path.join(self.store, 'approved', 'POLICY-1.ADOPTED.json'))
        refused('ADOPTED')
        os.remove(os.path.join(self.store, 'approved', 'LAB-RELEASE-r1-1.json'))
        refused('FACTORY_LAB release authorization')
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

    # ---- `odys local run` -> child factory_cli -> run_family
    def child_argv(self, scenario, inv, authorize=True, opt_in=None):
        k, m = self.tools
        argv = [sys.executable, '-I', '-B', os.path.join(lab_env.REPO, 'ops', 'factory', 'v2', 'cli.py'), 'factory', '--store', self.store,
                '--local-home', os.path.abspath(self.home), '--local-name', 'odys-local', '--kubectl', k, '--modcache', m,
                '--invocation-dir', inv, 'run', '--family', scenario]
        return argv + (['--authorize'] if authorize else []) + (['--provider-opt-in', opt_in] if opt_in else [])

    @staticmethod
    def child_record(argv, result='VALID_EPISODE', cleanup='CLEAN', family=None):
        """What the Factory child leaves: it claims the invocation directory that the adapter created (the real
        factory_cli.invocation_dir) and writes its RESULT.json there."""
        d = factory_cli.invocation_dir(argv[argv.index('--store') + 1], argv[argv.index('--invocation-dir') + 1])
        fam = family or argv[argv.index('--family') + 1]
        common.write_once(os.path.join(d, 'RESULT.json'), {'family': fam, 'attempts': [
            {'attempt': 1, 'episode_id': 'ep-' + fam, 'result': result, 'cleanup': cleanup,
             'scorecard': os.path.join(d, fam.lower() + '-a1', 'SCORECARD.md')}]}, mode=0o444)
        return d

    def recorder(self, outcomes=None, side=None):
        """A runner that is a well-behaved child: records the launch, writes the record the Factory would, returns its exit."""
        launched = []

        def runner(argv, env, cwd):
            launched.append((argv, env, cwd))
            fam = argv[argv.index('--family') + 1]
            rc, result, cleanup = (outcomes or {}).get(fam, (0, 'VALID_EPISODE' if '--authorize' in argv else 'PLANNED (not executed)', 'CLEAN'))
            if result is not None:
                self.child_record(argv, result, cleanup)
            if side:
                side(fam)
            return rc
        return runner, launched

    def execute(self, scenarios, **kw):
        kw.setdefault('authorize', True)
        kw.setdefault('tools', self.tools)
        kw.setdefault('now', NOW + 5)
        return le.execute(self.home, self.store, scenarios, **kw)

    # ---- the launch
    def test_each_episode_is_one_factory_child_with_its_own_new_invocation_directory_and_the_verified_tools(self):
        runner, launched = self.recorder()
        out = self.execute(['F01', 'F03', 'F05'], runner=runner)          # one clock reading for all three: the same UTC second
        invs = [a[a.index('--invocation-dir') + 1] for a, _, _ in launched]
        self.assertEqual([a for a, _, _ in launched], [self.child_argv(s, i) for s, i in zip(('F01', 'F03', 'F05'), invs)])
        base = os.path.join(self.store, 'factory', time.strftime('%Y%m%dT%H%M%SZ', time.gmtime(NOW + 5)))
        self.assertEqual(invs, [base, base + '-1', base + '-2'], 'three invocations in one second, three directories; no clock is advanced')
        self.assertTrue(all(os.path.isfile(os.path.join(i, factory_cli.INVOCATION_CLAIM)) for i in invs), 'each claimed by its own child')
        self.assertTrue(all(e['KUBECONFIG'] == self.kubeconfig and c == os.path.join(lab_env.REPO, 'ops', 'factory') for _, e, c in launched))
        self.assertEqual((out['status'], out['execution'], out['runner']), ('COMPLETE', 'BOUNDED_LOCAL', 'factory_cli.run_family (child process)'))
        self.assertEqual([(r['scenario'], r['exit'], r['result'], r['cleanup']) for r in out['results']],
                         [(s, 0, 'VALID_EPISODE', 'CLEAN') for s in ('F01', 'F03', 'F05')])
        self.assertEqual([r['record'] for r in out['results']], [os.path.join(i, 'RESULT.json') for i in invs])
        self.assertEqual((out['mode'], out['automatic_remediation']), ('OBSERVE', False))
        self.assertIn('LIVE_CLOSED', out['remediation'])
        plan_only = self.execute(['F01'], runner=runner, authorize=False)
        self.assertNotIn('--authorize', launched[-1][0], 'without the explicit request the Factory only plans')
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
                self.assertEqual(len(launched), 1, 'the first episode that does not succeed ends the invocation')
                self.assertEqual(out['not_launched'], ['F03'])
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
        """Not only before the first episode: the STOP latches, the session (in force, the same record), the topology and the caps
        are checked again before every later one; the child then re-verifies the cluster and the store itself."""
        rec, path = le.latest_session(self.home, 'odys-local')
        clock = iter([NOW + 5, NOW + 400 * 3600])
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
        for scenarios, word in ((['F02'], 'not offered on the local profile'), (['F99'], 'unknown scenario'), ([], 'unknown scenario')):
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
        with le.Writer(self.home):                                           # another `odys local` command holds the writer lock
            with self.assertRaisesRegex(le.LocalRefused, 'is held'):
                self.execute(['F01'], runner=runner)
        for bad in ('Op', 'a b', '-x', 'x' * 65, ''):
            with self.assertRaisesRegex(le.LocalRefused, 'operator name'):
                self.execute(['F07'], runner=runner, provider_opt_in=bad)
        with mock.patch.object(factory_cli, 'tool_paths', mock.Mock(side_effect=factory_cli.FactoryRefused('kubectl /usr/local/bin/kubectl is not an executable file'))):
            with self.assertRaisesRegex(le.LocalRefused, 'kubectl') as e:
                self.execute(['F01'], runner=runner, tools=None)
        self.assertEqual(e.exception.code, le.EXIT_PREREQUISITE)

    def test_all_runs_only_what_the_local_profile_offers_one_by_one_and_names_every_gate(self):
        runner, launched = self.recorder()
        out = self.execute(le.scenario_ids(), runner=runner, suite=True)
        offered = [s for s in le.scenario_ids() if not le.SCENARIO_BLOCKERS.get(s)]
        self.assertEqual(offered, ['F01', 'F03', 'F05'])
        self.assertEqual([a[a.index('--family') + 1] for a, _, _ in launched], offered, 'sequential, one child per episode')
        self.assertEqual(out['status'], 'INCOMPLETE', 'every offered episode succeeded, but 11 requested scenarios did not run')
        self.assertIn('not offered on the local profile', out['reason'])
        self.assertIn('F02 (PRE_INJECTION_GATE)', out['reason'])
        runner, _ = self.recorder()
        self.assertEqual(self.execute(['F01', 'F03', 'F05'], runner=runner, suite=True)['status'], 'COMPLETE',
                         'complete when every requested scenario ran and succeeded')
        self.assertEqual({x['scenario']: x['gates'] for x in out['not_offered']},
                         {s: list(b) for s, b in le.SCENARIO_BLOCKERS.items()}, 'no scenario gate is skipped silently')
        runner, launched = self.recorder()
        out = self.execute(le.scenario_ids(), runner=runner, suite=True, provider_opt_in='op')
        self.assertEqual([a[a.index('--family') + 1] for a, _, _ in launched], ['F01', 'F03', 'F05', 'F07', 'F08', 'F09'])
        self.assertEqual([a[a.index('--family') + 1] for a, _, _ in launched if '--provider-opt-in' in a], ['F07', 'F08', 'F09'],
                         'the consent reaches only the provider scenarios')
        self.assertTrue(all(a[-2:] == ['--provider-opt-in', 'op'] for a, _, _ in launched if '--provider-opt-in' in a))
        self.assertIn('QW-1v2', [x['scenario'] for x in out['not_offered']], 'the opt-in waives only the provider gate')
        self.assertEqual(out['status'], 'INCOMPLETE')
        with mock.patch.dict(le.SCENARIO_BLOCKERS, {s: ('RELEASE_BUILD',) for s in le.scenario_ids()}):
            with self.assertRaisesRegex(le.LocalRefused, 'nothing that the local profile offers'):
                self.execute(le.scenario_ids(), runner=runner, suite=True)

    def test_the_provider_opt_in_is_passed_through_only_when_the_operator_names_themself(self):
        runner, launched = self.recorder()
        with self.assertRaisesRegex(le.LocalRefused, 'F07 \\(PROVIDER_ACTUATOR\\)'):
            self.execute(['F07'], runner=runner)
        self.execute(['F07'], runner=runner, provider_opt_in='op')
        inv = launched[0][0][launched[0][0].index('--invocation-dir') + 1]
        self.assertEqual([a for a, _, _ in launched], [self.child_argv('F07', inv, opt_in='op')], 'the Factory checks the name')
        with self.assertRaisesRegex(le.LocalRefused, 'QW-1v2 \\(RELEASE_BINDING\\)'):
            self.execute(['QW-1v2'], runner=runner, provider_opt_in='op')
        self.assertEqual(len(launched), 1, 'the opt-in waives only the provider blocker')

    def test_consent_is_recorded_as_self_declared_for_the_provider_scenarios_only_and_never_assumed(self):
        import getpass
        runner, launched = self.recorder()
        out = self.execute(le.scenario_ids(), runner=runner, suite=True, provider_opt_in='op')
        c = out['provider_consent']
        self.assertEqual((c['name'], c['self_declared'], c['authenticated'], c['os_user']), ('op', True, False, getpass.getuser()),
                         'a name the operator typed is a declaration, not an authenticated identity')
        self.assertEqual(c['applies_to'], ['F07', 'F08', 'F09', 'QW-1v2'], 'the requested scenarios that need provider consent')
        self.assertEqual(c['authorized'], ['F07', 'F08', 'F09'], 'offered and run under the consent; QW-1v2 stays gated')
        self.assertEqual({r['scenario']: r['provider_consent'] for r in out['results']},
                         {'F01': None, 'F03': None, 'F05': None, 'F07': 'op', 'F08': 'op', 'F09': 'op'})
        runner, launched = self.recorder()
        out = self.execute(le.scenario_ids(), runner=runner, suite=True)
        self.assertIsNone(out['provider_consent'], 'no consent unless the operator names themself')
        self.assertFalse(any('--provider-opt-in' in a for a, _, _ in launched))
        self.assertEqual([a[a.index('--family') + 1] for a, _, _ in launched], ['F01', 'F03', 'F05'])
        with self.assertRaisesRegex(le.LocalRefused, 'no provider scenario') as e:   # consent for nothing it applies to
            self.execute(['F01'], runner=runner, provider_opt_in='op')
        self.assertEqual(e.exception.code, 64)
        self.assertEqual(len(launched), 3, 'nothing more was launched')

    def test_the_factory_itself_refuses_a_provider_episode_without_valid_consent(self):
        from v2 import planner
        for opt, why in ((None, 'name yourself as its opt-in'), ('Not A Name', 'is not an operator name'), ('', 'name yourself')):
            for s in ('F07', 'F08', 'F09'):
                with self.subTest(s=s, opt=opt):
                    self.assertIn(why, planner.offer_problem(s, opt))
        self.assertIsNone(planner.offer_problem('F07', 'op'))
        self.assertIsNone(planner.offer_problem('F01', None), 'no consent is asked of a scenario without a provider actuator')

    def test_f04_is_offered_only_when_the_verified_lift_binds_this_owned_cluster(self):
        sys.path.insert(0, HERE)
        import test_v2_f04_activation as t4
        runner, launched = self.recorder()
        with self.assertRaisesRegex(le.LocalRefused, 'F04 \\(LOCK_CONTENTION_LANE\\)'):
            self.execute(['F04'], runner=runner)                              # no lift: the lane stays closed
        uid = le._owned_uid(self.home, 'odys-local')
        other = t4.local_fixture(os.path.join(self.d, 'other-store'), uid='99999999-1111-4222-8333-444444444444',
                                 auth_uid='99999999-1111-4222-8333-444444444444')
        self.assertTrue(other)
        with mock.patch.object(le, '_f04_lane_problems', wraps=le._f04_lane_problems) as lane:
            with self.assertRaisesRegex(le.LocalRefused, 'F04 \\(LOCK_CONTENTION_LANE\\)'):
                le.execute(self.home, os.path.join(self.d, 'other-store'), ['F04'], authorize=True, tools=self.tools, now=NOW + 5,
                           runner=runner)                                 # a lift for another cluster of that name
            self.assertTrue(lane.called)
        t4.local_fixture(self.store, uid=uid, auth_uid=uid)
        self.execute(['F04'], runner=runner)
        self.assertEqual([a[a.index('--family') + 1] for a, _, _ in launched], ['F04'], 'the Factory itself then checks the lift again')

    def test_f06_and_ic1_are_offered_only_when_the_bad_image_records_verify_for_this_release_and_image(self):
        """Review finding 5: BAD_DEPLOY_IMAGE closes once IMAGE-VERIFY / NODES-VERIFY verify (planner.f06_problems, records
        only, for the installed release and the session's runtime image); the Factory child then checks them again against
        the lab's nodes and kube-system UID (fail closed)."""
        from v2 import planner as pl
        runner, launched = self.recorder()
        with self.assertRaisesRegex(le.LocalRefused, 'F06 \\(BAD_DEPLOY_IMAGE\\)'):
            self.execute(['F06'], runner=runner)                            # no records: closed
        seen = []

        def records_ok(store, runtime_image=None, revision=None, **kw):
            seen.append((store, runtime_image, revision, kw))
            return {'bad_image': 'x'}, []
        with mock.patch.object(pl, 'f06_problems', records_ok):
            self.execute(['F06', 'IC-1'], runner=runner)
        self.assertEqual([a[a.index('--family') + 1] for a, _, _ in launched], ['F06', 'IC-1'])
        self.assertEqual(seen[0][1:3], ('%s@%s' % (lab_env.RUNTIME_REPOSITORY, DIGEST), 'c' * 40))
        with mock.patch.object(pl, 'f06_problems', lambda *a, **k: (None, ['NODES-VERIFY was made from another IMAGE-VERIFY'])), \
                self.assertRaisesRegex(le.LocalRefused, 'IC-1 \\(BAD_DEPLOY_IMAGE\\)'):
            self.execute(['IC-1'], runner=runner)

    def test_status_tells_offered_from_authorized_and_assumes_no_consent(self):
        store = os.path.join(self.d, 'status-store')
        store_mod.init(store, 'synthetic-operator')
        st = factory_cli.family_status(store, families=('F01', 'F07', 'QW-1v2'))
        self.assertEqual((st['F07']['OFFERED'], st['F07']['AUTHORIZED']), ('YES', 'NO'),
                         'offered once an operator names themself; status itself names nobody')
        self.assertIn('--provider-opt-in', st['F07']['authorization_detail'])
        self.assertEqual((st['F01']['OFFERED'], st['F01']['AUTHORIZED']), ('YES', 'YES'), 'no consent is needed')
        self.assertEqual(st['QW-1v2']['OFFERED'], 'NO')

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
                self.assertEqual(out['not_launched'], ['F03'])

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
                self.assertEqual(out['not_launched'], ['F03'])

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
        doubles of test_v2_seed_stream / test_v2_zero_friction. Replaced (and only these): plan_episode, fe.run, lab_authority,
        scorecard, record_run_calibration, ensure_docker, launch_children_problem, the cluster command runner (FactoryHost);
        planner.consume_seed is spied on and runs for real. The clock is fixed, never advanced."""
        seen = {'consume_seed': [], 'scorecard': [], 'fe_run': [], 'authority': [], 'plan': [], 'context': [], 'writer_held': []}
        real_consume, real_ctx = factory_cli.planner.consume_seed, factory_cli.local_lab_context
        valid = {'outcome': 'COMPLETE', 'cleanup': {'status': 'CLEAN'}, 'episode_result': {'result': 'VALID_EPISODE'}}

        def plan_(lab, family, work, attempt, accept, log=None, provider_opt_in=None):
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

        def run_(store, env, profile, spec, auth, release, policy, plan_path, lifecycle_dir, accept_balloon_risk=False):
            seen['fe_run'].append({'store': store, 'spec': spec, 'auth': auth, 'release': release})
            open(os.path.join(os.path.dirname(plan_path), factory_cli.fe.OPERATOR_GO), 'w').close()
            return valid

        def authority(lab, environment, spec_sha, seed, scope_text, argv, out_path, **kw):
            seen['authority'].append({'lab_scope': lab['scope_path'], 'seed': seed, 'argv': argv})
            common.write_once(out_path, {'status': 'ADOPTED', 'seeds': [seed]}, mode=0o444)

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
            self.assertEqual(argv[:5], [sys.executable, '-I', '-B', os.path.join(lab_env.REPO, 'ops', 'factory', 'v2', 'cli.py'), 'factory'])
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
                    mock.patch.object(factory_cli, 'lab_authority', authority), \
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
        self.assertEqual([a['lab_scope'] for a in seen['authority']], [self.out['session']['path']] * 3)
        self.assertEqual([r['store'] for r in seen['fe_run']], [self.store] * 3, 'fe.run is the episode runner, on the operator store')
        self.assertEqual([r['spec'] for r in seen['fe_run']], [{'family': f} for f in ('F01', 'F03', 'F05')])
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
        out = self.execute(['F01'], runner=runner, authorize=False)
        self.assertEqual((seen['fe_run'], out['status']), ([], 'PLANNED'), 'without --execute nothing runs')
        runner, seen = self.in_process(gate='memory below the policy floor')
        out = self.execute(['F01', 'F03'], runner=runner)
        self.assertEqual((seen['rc'], seen['fe_run'], out['status'], out['not_launched']), ([3], [], 'REFUSED', ['F03']),
                         'the Factory capacity gate governs, per episode')
        runner, seen = self.in_process(launch_problem='a child process is running')
        out = self.execute(['F01'], runner=runner)
        self.assertEqual((seen['rc'], seen['fe_run'], out['status']), ([3], [], 'REFUSED'))
        self.host.clusters['odys-local']['uid'] = 'a-replaced-cluster'           # the same name, not the cluster odys created
        runner, seen = self.in_process()
        out = self.execute(['F01'], runner=runner)
        self.assertEqual((seen['rc'], seen['fe_run'], out['status']), ([3], [], 'REFUSED'), 'a replaced cluster is not admitted')
        self.assertNotIn('lab', seen)

    def test_missing_authority_in_the_store_refuses_inside_the_child(self):
        approved = os.path.join(self.store, 'approved')
        os.chmod(approved, 0o700)
        for name, word in (('LAB-RELEASE-r1-1.json', 'release'), ('POLICY-1.ADOPTED.json', 'policy')):
            with self.subTest(name):
                keep = os.path.join(self.d, name)
                shutil.move(os.path.join(approved, name), keep)
                runner, seen = self.in_process()
                out = self.execute(['F01'], runner=runner)
                self.assertEqual((seen['rc'], seen['fe_run'], out['status']), ([3], [], 'REFUSED'), 'no %s: nothing runs' % word)
                self.assertNotIn('lab', seen)
                shutil.move(keep, os.path.join(approved, name))

        def no_capacity(lab, family, *a, **kw):
            raise factory_cli.FactoryRefused('no capacity calibration and no first-world bootstrap record in force')
        runner, seen = self.in_process(plan=no_capacity)
        out = self.execute(['F01', 'F03'], runner=runner)
        self.assertEqual((seen['rc'], seen['fe_run'], out['status'], out['not_launched']), ([3], [], 'REFUSED', ['F03']))


class RealFactoryChecks(LocalFactoryBase):
    """The Factory's own release, policy, capacity and authority code on the local lab context (no double of them): the
    successful episode-level doubles of LocalFactory and PublicExecute never stand in for a refusal."""

    def lab(self):
        return self.ctx()

    def environment(self):
        return {'context': 'kind-odys-local', 'cluster': {'uid': self.host.clusters['odys-local']['uid']}}

    def test_the_real_release_proof_refuses_a_release_authorization_that_does_not_verify(self):
        lab = self.lab()
        self.assertEqual(lab['profile'], 'LOCAL')
        with self.assertRaisesRegex(factory_cli.FactoryRefused, 'the FACTORY_LAB release does not verify now'):
            factory_cli.verify_authority_base(lab, self.environment())

    def test_the_real_policy_admission_refuses_a_policy_that_is_not_live_admissible(self):
        from v2 import release_proof
        lab = self.lab()
        verified = {'verdict': 'VERIFIED', 'checks': []}                 # the release alone stands verified here
        with mock.patch.object(release_proof, 'verify', lambda *a, **k: verified):
            with self.assertRaisesRegex(factory_cli.FactoryRefused, 'not live-admissible'):
                factory_cli.verify_authority_base(lab, self.environment())

    def test_the_real_capacity_admission_admits_one_first_world_launch_from_a_bootstrap_record(self):
        from v2 import host_capacity as hc, safety_policy
        pol = safety_policy.current_environment_policy()
        h = {'mem_available_gib': 30.0, 'mem_total_gib': 31.3, 'cpus': 8, 'disk_free_gib': 60.0, 'balloon_present': False,
             'balloon_now_gib': 0.0, 'balloon_kb': 0, 'measured': True}
        first = hc.admit(14, pol, self.store, host=h, requested_memory_mib=4096, requested_cpu_milli=2000)
        self.assertNotEqual(first['status'], hc.VERIFIED, 'a new store has no calibration: refused')
        hc.bootstrap(self.store, pol, 'synthetic-operator', 14, now=NOW)
        once = hc.admit(14, pol, self.store, host=h, requested_memory_mib=4096, requested_cpu_milli=2000, now=NOW + 60)
        self.assertEqual(once['status'], hc.VERIFIED, once)
        hc.record_bootstrap_use(self.store, pol, os.path.join(self.d, 'PLAN.json'), 'ep-1', now=NOW + 61)
        again = hc.admit(14, pol, self.store, host=h, requested_memory_mib=4096, requested_cpu_milli=2000, now=NOW + 62)
        self.assertNotEqual(again['status'], hc.VERIFIED, 'the bootstrap record admits one launch, not the suite')

    def test_the_real_authority_record_names_the_local_session_not_a_lab_scope(self):
        from v2 import safety_policy
        lab = dict(self.lab(), policy=safety_policy.current_environment_policy())
        out = os.path.join(self.d, 'authorization.json')
        rec = factory_cli.lab_authority(lab, self.environment(), 'a' * 64, 7, 'one F01 episode', ['odys', 'factory'], out, now=NOW)
        a = rec['authority']
        self.assertIsNone(a['lab_scope'], 'no human lab scope stands behind a local episode')
        self.assertEqual(a['local_session'], {'path': lab['scope_path'], 'content_sha256': lab['scope']['content_sha256']})
        self.assertEqual(rec['cluster_uid'], self.host.clusters['odys-local']['uid'])
        self.assertNotIn('provider_opt_in', a, 'no consent is recorded that nobody gave')

    def test_the_real_authority_record_keeps_the_provider_consent_as_a_self_declared_name(self):
        import getpass
        from v2 import safety_policy
        lab = dict(self.lab(), policy=safety_policy.current_environment_policy())
        out = os.path.join(self.d, 'authorization-f07.json')
        rec = factory_cli.lab_authority(lab, self.environment(), 'a' * 64, 7, 'one F07 episode', ['odys', 'factory'], out, now=NOW,
                                        provider_opt_in='op')
        c = rec['authority']['provider_opt_in']
        self.assertEqual((c['operator'], c['self_declared'], c['authenticated'], c['os_user']), ('op', True, False, getpass.getuser()))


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
    lab_authority, scorecard, record_run_calibration, ensure_docker, launch_children_problem and the cluster command runner
    (FactoryHost, replayed from the state the test wrote). local_lab_context and planner.consume_seed run for real and are
    logged; run_family, the RESULT.json record and the exit status are the Factory's own."""
    state = common.read_json(os.path.join(state_dir, 'state.json'))
    fixed = state['now']
    time.time = lambda: fixed
    if os.path.basename(script) != 'cli.py':
        return
    host = FactoryHost()
    host.clusters = _clusters_from_json(state['clusters'])

    def log(**kw):
        with open(os.path.join(state_dir, 'seen.jsonl'), 'a') as f:
            f.write(json.dumps(kw, sort_keys=True) + '\n')
    real_ctx, real_consume = factory_cli.local_lab_context, factory_cli.planner.consume_seed
    valid = {'outcome': 'COMPLETE', 'cleanup': {'status': 'CLEAN'}, 'episode_result': {'result': 'VALID_EPISODE'}}

    def ctx(store, home, **kw):
        log(fn='local_lab_context', home=home, kubeconfig=os.environ.get('KUBECONFIG'))
        return real_ctx(store, home, **kw)

    def plan_(lab, family, work, attempt, accept, log_=None, provider_opt_in=None, **kw):
        log(fn='plan_episode', family=family, profile=lab.get('profile'), kubectl=lab.get('kubectl'))
        rd = os.path.join(lab['store'], 'runs', 'ep-%s' % family)
        os.makedirs(rd, exist_ok=True)
        os.makedirs(work, exist_ok=True)
        spec = os.path.join(work, 'spec.json')
        common.write_once(spec, {'family': family}, mode=0o444)
        return {'episode_id': 'ep-%s' % family, 'plan_sha256': 'p' * 64, 'plan_path': os.path.join(rd, 'PLAN.json'),
                'preflight': {'verdict': 'VERIFIED', 'checks': []}, 'environment': {'cluster': {'uid': 'u'}},
                'inputs': {'spec_sha256': 's', 'spec': spec}, 'selection': {'seed': 5, 'service_count': 16}}

    def run_(store, env, profile, spec, auth, release, policy, plan_path, lifecycle_dir, accept_balloon_risk=False, **kw):
        log(fn='fe.run', family=spec['family'], store=store, auth=auth['status'])
        open(os.path.join(os.path.dirname(plan_path), factory_cli.fe.OPERATOR_GO), 'w').close()
        return valid

    def authority(lab, environment, spec_sha, seed, scope_text, argv, out_path, **kw):
        log(fn='lab_authority', scope=lab['scope_path'], argv=argv)
        common.write_once(out_path, {'status': 'ADOPTED', 'seeds': [seed]}, mode=0o444)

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
    factory_cli.lab_authority = authority
    factory_cli.planner.consume_seed = consume
    factory_cli.scorecard = card
    factory_cli.record_run_calibration = lambda lab, prepared, rec, log=None: globals()['_log_calibration'](state_dir, prepared)


def _log_calibration(state_dir, prepared):
    with open(os.path.join(state_dir, 'seen.jsonl'), 'a') as f:
        f.write(json.dumps({'fn': 'record_run_calibration', 'episode': prepared['episode_id']}) + '\n')


class PublicExecute(LocalFactoryBase):
    """Part D: the actual public entry point, `./odys local run <S>|--all --execute`, as an operator types it: the odys wrapper
    (its option rules, the hold check, the store it passes), odys_local.py, local_env.execute (its checks, its fixed argv with
    --authorize, its own RESULT.json reading), a real Factory child process (cli.py factory -> factory_cli.main ->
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
                'import test_v2_local_env\n'
                'test_v2_local_env.public_doubles(os.environ["ODYS_TEST_DOUBLES"], args[0])\n'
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

    def test_odys_local_run_execute_reaches_the_authoritative_runner_for_f01_f03_f05(self):
        for s in ('F01', 'F03', 'F05'):
            with self.subTest(s):
                rc, out, err = self.odys('local', 'run', s, '--execute', *self.tool_args(), '--json')
                self.assertEqual(rc, 0, out + err)
                r = json.loads(out)                                       # exactly one JSON document on stdout
                self.assertIn('record: %s' % r['results'][0]['record'], err, "the Factory's own progress reaches the operator on stderr")
                self.assertEqual((r['status'], r['execution'], r['authorize']), ('COMPLETE', 'BOUNDED_LOCAL', True))
                [x] = r['results']
                self.assertEqual((x['scenario'], x['outcome'], x['result'], x['cleanup'], x['exit']), (s, 'VALID', 'VALID_EPISODE', 'CLEAN', 0))
                self.assertEqual((x['argv'][0], x['argv'][-1]), (self.py, '--authorize'), 'a real child; --authorize added by local_env')
                self.assertEqual(common.read_json(x['record'])['family'], s, "the Factory's own RESULT.json of that child")
                self.assertTrue(x['record'].startswith(os.path.join(self.store, 'factory') + os.sep))
        self.assertEqual([r['family'] for r in self.seen('plan_episode')], ['F01', 'F03', 'F05'])
        self.assertEqual({r['profile'] for r in self.seen('plan_episode')}, {'LOCAL'})
        self.assertEqual({r['kubectl'] for r in self.seen('plan_episode')}, {self.tools[0]}, 'the verified kubectl throughout')
        self.assertEqual([(r['home'], r['kubeconfig']) for r in self.seen('local_lab_context')],
                         [(os.path.abspath(self.home), self.kubeconfig)] * 3, 'each child admits the owned cluster again')
        self.assertEqual([r['family'] for r in self.seen('fe.run')], ['F01', 'F03', 'F05'])
        self.assertEqual([(r['seed'], r['episode']) for r in self.seen('planner.consume_seed')], [(5, 'ep-F01'), (5, 'ep-F03'), (5, 'ep-F05')])
        self.assertEqual([r['cleanup'] for r in self.seen('scorecard')], ['CLEAN'] * 3)
        self.assertEqual([r['episode'] for r in self.seen('record_run_calibration')], ['ep-F01', 'ep-F03', 'ep-F05'])
        self.assertEqual([e['authorize'] for e in self.events() if e['kind'] == 'RUN_FACTORY_CHILD'], [True] * 3)
        self.assertFalse(os.path.exists(self.calls), 'no docker, kind or kubectl outside the doubles')

    def test_odys_local_run_all_execute_runs_what_the_profile_offers_one_by_one_and_names_every_gate(self):
        rc, out, err = self.odys('local', 'run', '--all', '--execute', *self.tool_args(), '--json')
        self.assertEqual(rc, 4, 'INCOMPLETE: the offered episodes ran, the other requested scenarios stay blocked\n' + out + err)
        r = json.loads(out)
        self.assertEqual(r['status'], 'INCOMPLETE')
        self.assertEqual([x['scenario'] for x in r['results']], ['F01', 'F03', 'F05'])
        dirs = [os.path.dirname(x['record']) for x in r['results']]
        self.assertEqual(len(set(dirs)), 3, 'three children in one (fixed) second: three invocation directories')
        self.assertEqual(sorted(x['scenario'] for x in r['not_offered']), sorted(le.SCENARIO_BLOCKERS))
        self.assertEqual(len(self.seen('local_lab_context')), 3, 'every episode is admitted by its own child')
        rc, out, err = self.odys('local', 'run', '--all', '--execute', *self.tool_args())
        self.assertIn('NOT OFFERED on the local profile: PRE_INJECTION_GATE', out)

    def test_refusals_through_the_public_entry_point(self):
        approved = os.path.join(self.store, 'approved')
        os.chmod(approved, 0o700)
        shutil.move(os.path.join(approved, 'LAB-RELEASE-r1-1.json'), os.path.join(self.d, 'kept.json'))
        rc, out, err = self.odys('local', 'run', '--all', '--execute', *self.tool_args(), '--json')
        self.assertEqual(rc, 2, out + err)
        r = json.loads(out)
        self.assertEqual((r['status'], r['results'][0]['outcome'], r['not_launched']), ('REFUSED', 'REFUSED', ['F03', 'F05']))
        self.assertEqual((self.seen('fe.run'), self.seen('plan_episode')), ([], []), 'no release authorization: nothing planned or run')
        shutil.move(os.path.join(self.d, 'kept.json'), os.path.join(approved, 'LAB-RELEASE-r1-1.json'))
        open(store_mod.paths(self.store)['stop'], 'w').close()
        rc, out, err = self.odys('local', 'run', 'F01', '--execute', *self.tool_args(), '--json')
        self.assertEqual(rc, 2, out + err)
        self.assertIn('STOP latch', json.loads(out)['reason'])
        os.remove(store_mod.paths(self.store)['stop'])
        hold = os.path.join(self.d, 'HOLD')
        open(hold, 'w').close()
        rc, out, err = self.odys('local', 'run', 'F01', '--execute', *self.tool_args(), env=dict(self.odys_env, HOLD_FILES=hold))
        self.assertEqual(rc, 9, out + err)
        with le.Writer(self.home):
            rc, out, err = self.odys('local', 'run', 'F01', '--execute', *self.tool_args(), '--json')
        self.assertEqual(rc, 2, out + err)
        self.assertIn('is held', json.loads(out)['reason'])
        self.assertEqual(self.seen('fe.run'), [])
        rc, out, err = self.odys('local', 'run', 'F01', '--json')
        self.assertEqual(rc, 5, out + err)
        self.assertEqual(json.loads(out)['execution'], 'NONE: plan only, no episode was executed', 'without --execute: the plan, nothing run')
        self.assertEqual(len(self.seen('local_lab_context')), 1, 'one child in all: the one that refused for the release authorization; '
                                                                  'STOP, the hold, the writer lock and the plan started none')


# ---------------------------------------------------------------- C3: the DEF-010 bad-image verifier and the F06 node identity
from v2 import planner as pl  # noqa: E402


def _bad_image_verifier():
    import importlib.util
    p = os.path.join(lab_env.REPO, 'ops', 'factory', 'v2', 'f06_image_verify.py')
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
    """C3: ops/factory/v2/f06_image_verify.py (the producer of the records planner.f06_problems reads) records IMAGE-VERIFY and
    NODES-VERIFY only from what it observed, only when every check passes, and never replaces a record; f06_problems then
    accepts them for this release, and refuses F06 at an executable admission whose node identity is unavailable."""

    REV = 'a' * 40
    GOOD_ID = 'sha256:' + '1' * 64
    BAD_ID = 'sha256:' + '2' * 64

    def setUp(self):
        super().setUp()
        self.v = _bad_image_verifier()
        self.store = os.path.join(self.d, 'store')
        os.makedirs(os.path.join(self.store, 'releases'))
        with open(os.path.join(self.store, 'releases', 'CANDIDATE.json'), 'w') as f:
            json.dump({'source': {'revision': self.REV}}, f)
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
        with open(os.path.join(self.store, 'releases', 'CANDIDATE.json'), 'w') as f:
            json.dump({'source': {'revision': 'c' * 40}}, f)                  # the images were built from another revision
        with self.assertRaisesRegex(self.v.Refused, 'good_revision'):
            self.v.verify_images(self.store, self.good_ref, 'localhost/arena-runtime:bad-v1', sh=_ImageSh(imgs, hist))
        os.remove(os.path.join(self.store, 'releases', 'CANDIDATE.json'))
        with self.assertRaisesRegex(self.v.Refused, 'no readable installed release'):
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
        r = subprocess.run([sys.executable, '-I', '-B', os.path.join(lab_env.REPO, 'ops', 'factory', 'v2', 'f06_image_verify.py'),
                            'images', '--store', self.store, '--good-image', 'localhost/arena-runtime:latest', '--bad-tag', 'x'],
                           capture_output=True, text=True, timeout=120)
        self.assertEqual(r.returncode, 1, r.stderr)
        self.assertEqual(json.loads(r.stdout)['verdict'], 'REFUSED')
        r = subprocess.run([sys.executable, '-I', '-B', os.path.join(lab_env.REPO, 'ops', 'factory', 'v2', 'f06_image_verify.py'),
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
        self.assertIn('kube-system uid', str(pl.offer_problem('IC-1', 'operator', self.store, no_uid)))
        self.assertIsNone(pl.offer_problem('F06', store_root=self.store), 'the preview stays records-only')
        wd = os.path.join(self.d, 'sel')
        for fam in ('F06', 'IC-1'):
            with self.subTest(family=fam), self.assertRaises(pl.PlannerRefused) as cm:
                pl.select(fam, None, None, {}, self.store, 'ks-uid-1', wd, provider_opt_in='operator', lab_identity=None,
                          planner_fn=lambda *a, **kw: self.fail('a select without the lab identity never plans F06'))
            self.assertIn('node identity is unavailable', str(cm.exception))
        lab = {'store': self.store, 'context': 'kind-odys-local', 'policy': {}, 'candidate': {'source': {'revision': self.REV}}}
        for ident, rx in ((no_uid, 'kube-system uid'), (dict(full, nodes=None), 'node identity is unavailable')):
            with self.subTest(ident=sorted(ident)), \
                    mock.patch.object(factory_cli, 'lab_identity', lambda lab_, ident=ident: dict(ident)), \
                    mock.patch.object(factory_cli.planner, 'offer_problem', lambda *a, **kw: None), \
                    mock.patch.object(factory_cli.hc, 'host_gate', lambda *a, **kw: self.fail('refused before the host gate')), \
                    self.assertRaises(factory_cli.FactoryRefused) as cm:
                factory_cli.plan_episode(lab, 'F06', os.path.join(self.d, 'work'), 1, False, log=lambda s: None)
            self.assertIn(rx, str(cm.exception))


class Prepare(LocalFactoryBase):
    """Part F: `odys local prepare` is one ordered account of the operator's preparation, made by the checks that already
    exist (store.problems, the session record, release_proof.verify, catalog.release_auth_expiry, catalog.adopted_policy,
    host_capacity, f04_governance, planner.f06_problems). It applies only the administrative store init, and only with an
    explicit operator name; every owner decision stays a command the owner runs."""

    def prepare(self, store=None, **kw):
        kw.setdefault('now', NOW + 5)
        return le.prepare(self.home, store or self.store, **kw)

    def step(self, out, sid):
        return next(s for s in out['steps'] if s['id'] == sid)

    def approved_files(self, store=None):
        return sorted(os.listdir(os.path.join(store or self.store, 'approved')))

    def test_the_steps_come_in_order_and_each_is_admin_live_or_an_owner_decision(self):
        out = self.prepare()
        self.assertEqual([s['id'] for s in out['steps']], list(le.PREPARE_STEPS))
        for s in out['steps']:
            self.assertIn(s['kind'], ('ADMIN', 'LIVE', 'DECISION'))
            self.assertIn(s['state'], ('DONE', 'TODO', 'APPLIED'))
            if s['state'] != 'DONE':
                self.assertTrue(s['command'], s)
        self.assertEqual(out['next'], next(s['id'] for s in out['steps'] if s['state'] != 'DONE'))
        new = le.prepare(self.home, os.path.join(self.d, 'fresh-store'), operator='synthetic-operator', now=NOW + 5)
        self.assertEqual((new['steps'][0]['state'], new['next']), ('APPLIED', 'release_candidate'), 'the step just done is not next')

    def test_a_new_store_is_initialised_only_with_an_explicit_operator_and_never_over_records(self):
        new = os.path.join(self.d, 'new-store')
        out = self.prepare(new)
        self.assertEqual(self.step(out, 'store')['state'], 'TODO')
        self.assertFalse(os.path.lexists(new))
        out = self.prepare(new, operator='synthetic-operator')
        self.assertEqual(self.step(out, 'store')['state'], 'APPLIED')
        self.assertEqual(store_mod.problems(new), [])
        self.assertEqual(self.step(self.prepare(new, operator='synthetic-operator'), 'store')['state'], 'DONE')
        busy = os.path.join(self.d, 'busy')
        os.makedirs(busy, mode=0o700)
        common.write_once(os.path.join(busy, 'something'), {'x': 1})
        out = self.prepare(busy, operator='synthetic-operator')
        self.assertEqual(self.step(out, 'store')['state'], 'TODO')
        self.assertIn('not an empty directory', self.step(out, 'store')['detail'])
        self.assertEqual(os.listdir(busy), ['something'])

    def test_it_takes_no_owner_decision_and_writes_nothing_into_an_existing_store(self):
        before = sorted(os.path.relpath(os.path.join(r, f), self.store) for r, _, fs in os.walk(self.store) for f in fs)
        out = self.prepare(operator='synthetic-operator')
        after = sorted(os.path.relpath(os.path.join(r, f), self.store) for r, _, fs in os.walk(self.store) for f in fs)
        self.assertEqual(before, after)
        for s in out['steps']:
            if s['kind'] == 'DECISION':
                self.assertNotEqual(s['state'], 'APPLIED', s)
        self.assertEqual(out['applied'], [])

    def test_the_release_step_reuses_release_verification_of_the_installed_binaries(self):
        s = self.step(self.prepare(), 'release_candidate')
        self.assertEqual(s['state'], 'TODO')
        self.assertIn('installed_executables', s['detail'])
        self.assertIn(os.path.expanduser('~/factory-release/r1/bin'), s['detail'])

    def test_the_release_authorization_counts_only_an_unexpired_human_authorization_of_this_candidate(self):
        self.assertEqual(self.step(self.prepare(), 'release_authorization')['state'], 'TODO')   # the fixture is no authorization
        csha = common.sha256_file(os.path.join(self.store, 'releases', 'CANDIDATE.json'))
        rec = {'operator_is_human': True, 'release': {'candidate_sha256': csha}, 'expires_at': '2030-01-01T00:00:00Z'}
        common.write_once(os.path.join(self.store, 'approved', 'LAB-RELEASE-r1-2.json'), rec, mode=0o444)
        self.assertEqual(self.step(self.prepare(), 'release_authorization')['state'], 'DONE')
        self.assertEqual(self.step(self.prepare(now=catalog._epoch('2030-01-01T00:00:00Z')), 'release_authorization')['state'], 'TODO')
        other = dict(rec, release={'candidate_sha256': 'f' * 64})
        os.chmod(os.path.join(self.store, 'approved', 'LAB-RELEASE-r1-2.json'), 0o600)
        os.unlink(os.path.join(self.store, 'approved', 'LAB-RELEASE-r1-2.json'))
        common.write_once(os.path.join(self.store, 'approved', 'LAB-RELEASE-r1-3.json'), other, mode=0o444)
        self.assertEqual(self.step(self.prepare(), 'release_authorization')['state'], 'TODO')
        self.assertEqual(self.step(self.prepare(), 'release_authorization')['kind'], 'DECISION')

    def test_the_first_launch_is_the_owner_statement_printed_verbatim_and_never_made(self):
        from v2 import host_capacity
        s = self.step(self.prepare(), 'first_launch')
        self.assertEqual((s['kind'], s['state']), ('DECISION', 'TODO'))
        self.assertIn(host_capacity.BOOTSTRAP_STATEMENT, s['command'])
        self.assertFalse(os.listdir(os.path.join(self.store, 'capacity')) if os.path.isdir(os.path.join(self.store, 'capacity')) else [])

    def test_the_runtime_image_step_is_done_by_the_factory_topology_session_and_not_by_the_one_node_profile(self):
        self.assertEqual(self.step(self.prepare(), 'runtime_image')['state'], 'DONE')
        self.assertIn(DIGEST, self.step(self.prepare(), 'runtime_image')['detail'])
        other = os.path.join(self.d, 'home2')
        out = le.prepare(other, self.store, now=NOW + 5)
        self.assertEqual(self.step(out, 'runtime_image')['state'], 'TODO')
        self.assertIn('--topology factory', self.step(out, 'runtime_image')['command'])
        self.assertEqual(le.up(other, sh=FakeHost(), now=NOW, which=all_tools, statvfs=lambda p: Disk(40))['status'], 'UP')
        s = self.step(le.prepare(other, self.store, now=NOW + 5), 'runtime_image')
        self.assertEqual(s['state'], 'TODO')
        self.assertIn('one-node profile', s['detail'])

    def test_the_f04_step_names_this_owned_cluster_and_its_uid_for_the_owner_decision(self):
        from v2 import f04_governance
        uid = le._owned_uid(self.home, 'odys-local')
        self.assertTrue(uid)
        s = self.step(self.prepare(), 'f04_decision')
        self.assertEqual((s['kind'], s['state']), ('DECISION', 'TODO'))
        self.assertIn(f04_governance.cluster_token('kind-odys-local', uid), s['detail'])

    def test_the_f06_step_is_live_and_waits_for_real_verification_records(self):
        s = self.step(self.prepare(), 'f06_images')
        self.assertEqual((s['kind'], s['state']), ('LIVE', 'TODO'))
        self.assertIn('f06_image_verify.py', s['command'])
        self.assertIn('no verified bad-deploy image', s['detail'])

    def test_the_odys_local_tool_routes_prepare_with_its_store(self):
        import importlib.util
        spec = importlib.util.spec_from_file_location('odys_local_t', os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(
            os.path.dirname(HERE)))), 'apps', 'odys-demo', 'odys_local.py'))
        ol = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(ol)
        buf = io.StringIO()
        with mock.patch.dict(os.environ, {'ODYS_LOCAL_HOME': self.home}), mock.patch.object(sys, 'stdout', buf):
            code = ol.main(['prepare', '--store', self.store, '--json'])
        out = json.loads(buf.getvalue())
        self.assertEqual((code, out['schema'], out['store']), (le.EXIT_BLOCKED, le.PREPARE_SCHEMA, os.path.abspath(self.store)))
        with mock.patch.object(sys, 'stdout', io.StringIO()):
            self.assertEqual(ol.main(['prepare', '--json']), 64)
            self.assertEqual(ol.main(['prepare', '--store', os.path.join(self.d, 'x'), '--operator', 'Not A Name', '--json']), 64)
        self.assertFalse(os.path.lexists(os.path.join(self.d, 'x')))



class F04Route(LocalFactoryBase):
    """Part B: the public route to the existing F04 decision for the owned-local cluster. `f04-decide` writes the decision
    exactly as f04_governance.decision_text for kind-<name> and the kube-system UID of this tool's ledger, only on the owner's
    explicit statement, and drafts the lift (rules/lift.draft); `f04-adopt` adopts it with the owner's independent review
    (rules/lift.adopt). It writes no review, no approval of anything else, and nothing for another cluster."""
    prepare, step, approved_files = Prepare.prepare, Prepare.step, Prepare.approved_files

    def setUp(self):
        super().setUp()
        sys.path.insert(0, HERE)
        import test_v2_f04_activation as t4
        from v2 import f04_governance as G
        self.t4, self.G = t4, G
        self.uid = le._owned_uid(self.home, 'odys-local')
        self.f4 = os.path.join(self.d, 'f4-store')
        store_mod.init(self.f4, 'synthetic-operator')
        # fixtures standing for the owner's release and its human FACTORY_LAB authorization of THIS cluster (never the code's)
        t4.govern_fixture(self.f4, now=NOW, release_edit=lambda r: r['cluster'].update(context='kind-odys-local', kube_system_uid=self.uid))
        sc = os.path.join(self.f4, 'approved', 'LAB-SCOPE-FIXTURE.json')
        os.chmod(sc, 0o644)
        os.remove(sc)
        self.dossier = os.path.join(self.d, 'PACKAGE.md')
        with open(self.dossier, 'w') as f:
            f.write('# the package the owner reviewed (OFFLINE TEST FIXTURE)\n')

    def decide(self, **kw):
        kw.setdefault('operator', self.t4.OPERATOR)
        kw.setdefault('dossier', self.dossier)
        kw.setdefault('human', True)
        kw.setdefault('now', NOW + 5)
        return le.f04_decide(self.home, kw.pop('store', self.f4), **kw)

    def review(self, out, path=None):
        path = path or os.path.join(self.d, 'REVIEW.md')
        with open(path, 'w') as f:
            f.write('VERDICT: NO BLOCKER\nOFFLINE TEST FIXTURE - NOT AN INDEPENDENT REVIEW\ndraft %s\ndossier %s\nrule %s\n' % (
                out['draft_content_sha256'], out['dossier_sha256'], self.t4.F4.RULE_SHA256))
        return path

    def test_decide_writes_the_exact_decision_for_this_owned_cluster_and_a_draft_and_approves_nothing(self):
        before = self.approved_files(self.f4)
        out = self.decide()
        cand, csha = self.G.installed_release(self.f4)
        with open(self.dossier, 'rb') as f:
            dsha = hashlib.sha256(f.read()).hexdigest()
        text = self.G.read_decision(out['decision'])
        self.assertEqual(text, self.G.decision_text(self.t4.OPERATOR, le._iso(NOW + 5), cand, csha, dsha, 'kind-odys-local', self.uid))
        self.assertEqual(self.G.decision_problems(text, cand, csha, dsha, 'kind-odys-local', self.uid), (self.t4.OPERATOR, []))
        dr = common.read_json(out['draft'])
        self.assertEqual((dr['status'], dr['decision']['path'], dr['dossier']['sha256']), ('DRAFT', out['decision'], dsha))
        for p in (out['decision'], out['dossier'], out['draft']):
            self.assertFalse(os.stat(p).st_mode & 0o222, p)
        self.assertEqual(self.approved_files(self.f4), before, 'no lift, review or approval is written')
        self.assertIn('VERDICT: NO BLOCKER', out['review_needs'])
        self.assertEqual(self.step(self.prepare(self.f4), 'f04_decision')['state'], 'TODO')

    def test_decide_refuses_without_the_owner_statement_a_cluster_an_authorization_or_the_authorizing_operator(self):
        cases = {'the owner statement': dict(human=False), 'an operator name': dict(operator='Not A Name'),
                 'the release authorization operator': dict(operator='someone-else'),
                 'a dossier': dict(dossier=os.path.join(self.d, 'absent.md'))}
        for why, kw in cases.items():
            with self.subTest(why):
                with self.assertRaises(le.LocalRefused):
                    self.decide(**kw)
        with self.assertRaisesRegex(le.LocalRefused, 'no local cluster'):
            le.f04_decide(os.path.join(self.d, 'no-home'), self.f4, operator=self.t4.OPERATOR, dossier=self.dossier, human=True,
                          now=NOW + 5)
        with self.assertRaisesRegex(le.LocalRefused, 'FACTORY_LAB'):
            self.decide(now=NOW + 2 * 86400)   # the authorization has expired
        self.assertFalse(os.path.lexists(os.path.join(self.f4, 'proposals', 'f04')) and os.listdir(os.path.join(self.f4, 'proposals', 'f04')),
                         'a refused decision writes nothing')

    def test_adopt_with_the_owners_review_binds_this_cluster_once(self):
        out = self.decide()
        with self.assertRaisesRegex(le.LocalRefused, 'review'):
            le.f04_adopt(self.home, self.f4, out['draft'], os.path.join(self.d, 'absent-review.md'))
        res = le.f04_adopt(self.home, self.f4, out['draft'], self.review(out))
        self.assertEqual(res['binds'], [])
        self.assertIn('LIFT-F04-BOUNDED-LOCK.json', self.approved_files(self.f4))
        self.assertEqual(le._f04_lane_problems(self.f4, self.home, 'odys-local'), [])
        self.assertEqual(self.step(self.prepare(self.f4), 'f04_decision')['state'], 'DONE')
        with self.assertRaises(le.LocalRefused):
            le.f04_adopt(self.home, self.f4, out['draft'], self.review(out))   # write-once: one lift

    def test_adopt_refuses_a_draft_whose_decision_names_another_cluster(self):
        out = self.decide()
        other = '99999999-1111-4222-8333-444444444444'
        dec = os.path.join(self.d, 'OTHER-DECISION.md')
        cand, csha = self.G.installed_release(self.f4)
        with open(dec, 'w') as f:
            f.write(self.G.decision_text(self.t4.OPERATOR, le._iso(NOW), cand, csha, out['dossier_sha256'], 'kind-odys-local', other))
        F4, lift = self.t4.F4, self.t4.lift
        dr = lift.draft(F4.LIFT_ID, F4.FAMILY, F4.RULE_ID, F4.RULE_SHA256, os.path.abspath(F4.__file__), out['dossier'], dec)
        bad = os.path.join(self.d, 'OTHER-DRAFT.json')
        common.write_once(bad, dr)
        with self.assertRaisesRegex(le.LocalRefused, 'kind-odys-local'):
            le.f04_adopt(self.home, self.f4, bad, self.review(dict(out, draft_content_sha256=dr['content_sha256'])))
        self.assertNotIn('LIFT-F04-BOUNDED-LOCK.json', self.approved_files(self.f4))

    def test_prepare_names_the_public_route_and_the_odys_local_tool_routes_it(self):
        s = self.step(self.prepare(self.f4), 'f04_decision')
        self.assertIn('odys local f04-decide', s['command'])
        self.assertIn('odys local f04-adopt', s['command'])
        import importlib.util
        spec = importlib.util.spec_from_file_location('odys_local_t', os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(
            os.path.dirname(HERE)))), 'apps', 'odys-demo', 'odys_local.py'))
        ol = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(ol)
        args = ['f04-decide', '--store', self.f4, '--operator', self.t4.OPERATOR, '--dossier', self.dossier, '--json']
        with mock.patch.dict(os.environ, {'ODYS_LOCAL_HOME': self.home}), mock.patch.object(sys, 'stdout', io.StringIO()):
            self.assertEqual(ol.main(args), le.EXIT_REFUSED, 'the owner statement is required')
        buf = io.StringIO()
        with mock.patch.dict(os.environ, {'ODYS_LOCAL_HOME': self.home}), mock.patch.object(sys, 'stdout', buf):
            self.assertEqual(ol.main(args + ['--i-am-the-human-operator']), le.EXIT_OK)
        out = json.loads(buf.getvalue())
        buf = io.StringIO()
        with mock.patch.dict(os.environ, {'ODYS_LOCAL_HOME': self.home}), mock.patch.object(sys, 'stdout', buf):
            self.assertEqual(ol.main(['f04-adopt', '--store', self.f4, '--draft', out['draft'], '--review', self.review(out), '--json']),
                             le.EXIT_OK)
        self.assertEqual(json.loads(buf.getvalue())['binds'], [])


if __name__ == '__main__':
    unittest.main()
