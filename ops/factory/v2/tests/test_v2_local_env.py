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
import io
import json
import os
import shlex
import signal
import shutil
import sys
import tempfile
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


class LocalEnv(unittest.TestCase):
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


if __name__ == '__main__':
    unittest.main()
