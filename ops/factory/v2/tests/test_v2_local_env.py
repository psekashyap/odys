"""Tests of the LOCAL development environment (ops/factory/v2/local_env.py) on a simulated container runtime.

    python3 -I -B ops/factory/v2/tests/test_v2_local_env.py

No Docker daemon, kind or cluster is touched: every external command goes to FakeHost, which keeps the state a real host
would (kind clusters, node containers and their caps, kubeconfig contexts, namespaces) and records each argv. What these
tests hold: `up` creates only its own named cluster, bounded, and refuses anything it does not own; nothing is asked of
the user; the session record cannot serve as a Factory approval; `run` executes nothing; `down` deletes only what the
ledger proves this tool created; one writer at a time; STOP holds.
"""
import json
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2 import catalog, common, lab_env, local_env as le  # noqa: E402
from v2 import factory_cli, store as store_mod  # noqa: E402

GIB = 2 ** 30
NOW = 1_800_000_000


class FakeHost:
    """What docker, kind and kubectl would answer. `foreign` are kind clusters somebody else made."""

    def __init__(self, cpus=8, memory_gib=16, foreign=(), update_works=True, server='https://127.0.0.1:6443'):
        self.cpus, self.memory, self.update_works, self.server = cpus, memory_gib * GIB, update_works, server
        self.clusters = {n: {'uid': 'uid-foreign-' + n, 'caps': (0, 0), 'pods': 110, 'ns': ['kube-system']} for n in foreign}
        self.calls, self.n = [], 0

    def __call__(self, argv, timeout_s=None, input_text=None):
        self.calls.append(list(argv))
        a = list(argv)
        if a[:2] == ['docker', 'info']:
            return (0, '%d %d 29.0.0\n' % (self.cpus, self.memory), '') if 'NCPU' in a[-1] else (0, '29.0.0\n', '')
        if a[:3] == ['kind', 'get', 'clusters']:
            return 0, '\n'.join(sorted(self.clusters)) + '\n', ''
        if a[:3] == ['docker', 'ps', '-a']:
            name = a[4].split('=')[-1]
            return 0, ('%s-control-plane\n' % name) if name in self.clusters else '', ''
        if a[:3] == ['kubectl', 'config', 'view']:
            return 0, json.dumps({'contexts': [{'name': 'kind-' + n, 'context': {'cluster': 'kind-' + n}} for n in self.clusters],
                                  'clusters': [{'name': 'kind-' + n, 'cluster': {'server': self.server}} for n in self.clusters]}), ''
        if a[:3] == ['kind', 'create', 'cluster']:
            cfg = common.read_text(a[a.index('--config') + 1])
            name = [ln.split()[1] for ln in cfg.splitlines() if ln.startswith('name: ')][0]
            if name in self.clusters:
                return 1, '', 'node(s) already exist for a cluster with the name "%s"' % name
            self.n += 1
            pods = int([ln.split()[1] for ln in cfg.splitlines() if ln.strip().startswith('maxPods:')][0])
            self.clusters[name] = {'uid': '%08d-1111-4222-8333-444444444444' % self.n, 'caps': (0, 0), 'pods': pods, 'ns': ['kube-system'], 'kubeconfig': a[a.index('--kubeconfig') + 1]}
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
            return (0, '%d %d\n' % c['caps'], '') if c else (1, '', 'no such object')
        if a[0] == 'kubectl' and a[1] == '--context':
            c = self.clusters.get(a[2][len('kind-'):])
            if c is None:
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
            if rest[:1] == ['apply']:
                c['ns'].append(lab_env.OBSERVABILITY_NS)
                return 0, '', ''
            if 'wait' in rest:
                return 0, '', ''
            if rest[:2] == ['-n', lab_env.OBSERVABILITY_NS]:
                ok = lab_env.OBSERVABILITY_NS in c['ns']
                return 0, json.dumps({'items': [{'spec': {'replicas': 1}, 'status': {'availableReplicas': 1}}] if ok else []}), ''
        return 1, '', 'unexpected command: %s' % ' '.join(a)

    def changes(self):
        """The commands that change the host."""
        return [c for c in self.calls if c[:3] in (['kind', 'create', 'cluster'], ['kind', 'delete', 'cluster']) or c[:2] == ['docker', 'update']
                or (c[0] == 'kubectl' and 'apply' in c)]


def all_tools(_):
    return '/usr/bin/tool'


class Disk:
    def __init__(self, free_gib):
        self.f_bavail, self.f_frsize = int(free_gib * GIB), 1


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
