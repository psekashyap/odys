"""Deployment-autonomy refactor, offline: scoped idempotent lab cluster lifecycle (P2),
host inotify configuration (P3), campaign preparation and nine-family / three-compound coverage (P4), integration defects
D2 / D4 (P5). No Docker, no kind, no cluster, no sudo: every external command goes to a fake.

  python3 -B -m unittest ops.factory.v2.tests.test_v2_deployment_autonomy
"""
import contextlib
import io
import json
import os
import shutil
import sys
import tempfile
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2 import campaign as cm, cli, common, lab_env  # noqa: E402
import test_v2_campaign as tc  # noqa: E402

REPO = os.path.abspath(os.path.join(HERE, '..', '..', '..', '..'))
NOW = 1_800_000_000
ISO = lambda t: time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(t))  # noqa: E731
UID = '11111111-2222-3333-4444-555555555555'
DIGEST = 'sha256:' + 'e' * 64


def _rd(path):
    with open(path) as f:
        return f.read()


def env(context='kind-odys-factory', uid=UID):
    return common.stamp({'schema': 'test-env', 'context': context, 'cluster': {'uid': uid}})


class FakeWorld:
    """A fake docker + kind + kubectl host. Commands mutate this state the way the real tools would."""

    def __init__(self, root):
        self.root = root
        self.clusters, self.uid, self.server = {}, None, 'https://127.0.0.1:40000'
        self.images = {}          # node -> set(refs)
        self.local = {'localhost/arena-runtime:abc': DIGEST}
        self.obs_ready, self.namespaces, self.orphans = False, [], []
        self.calls, self.foreign = [], None
        self.proc = os.path.join(root, 'proc')
        for k, v in (('fs.inotify.max_user_instances', 128), ('fs.inotify.max_user_watches', 259536)):
            p = os.path.join(self.proc, 'sys', *k.split('.'))
            os.makedirs(os.path.dirname(p), exist_ok=True)
            with open(p, 'w') as f:
                f.write('%d\n' % v)
        os.makedirs(os.path.join(self.proc, 'self', 'ns'), exist_ok=True)
        os.makedirs(os.path.join(self.proc, '1', 'ns'), exist_ok=True)
        for p in ('self', '1'):
            os.symlink('pid:[4026531836]', os.path.join(self.proc, p, 'ns', 'pid'))
        with open(os.path.join(self.proc, 'meminfo'), 'w') as f:
            f.write('MemTotal: 32000000 kB\nMemAvailable: 30000000 kB\n')

    def nodes(self, name):
        return ['%s-control-plane' % name, '%s-worker' % name, '%s-worker2' % name]

    def __call__(self, argv, timeout_s=None, input_text=None):
        a = list(argv)
        self.calls.append(a)
        if a[:2] == ['docker', 'info']:
            return 0, '29.9.3\n', ''
        if a[:3] == ['kind', 'get', 'clusters']:
            return 0, '\n'.join(sorted(self.clusters)) or 'No kind clusters found.\n', ''
        if a[:3] == ['docker', 'ps', '-a']:
            name = a[4].split('=')[-1]
            return 0, '\n'.join((self.nodes(name) if name in self.clusters else []) + self.orphans), ''
        if a[1:4] == ['config', 'view', '-o']:
            ctx = [{'name': 'kind-%s' % n, 'context': {'cluster': 'kind-%s' % n}} for n in self.clusters]
            cl = [{'name': 'kind-%s' % n, 'cluster': {'server': self.server}} for n in self.clusters]
            if self.foreign:
                ctx.append({'name': self.foreign, 'context': {'cluster': self.foreign}})
                cl.append({'name': self.foreign, 'cluster': {'server': 'https://10.0.0.1:443'}})
            return 0, json.dumps({'contexts': ctx, 'clusters': cl}), ''
        if a[:3] == ['kind', 'create', 'cluster']:
            name = [ln.split()[1] for ln in _rd(a[4]).splitlines() if ln.startswith('name:')][0]
            self.clusters[name] = True
            self.uid = 'uid-%d' % len(self.calls)
            for n in self.nodes(name):
                self.images[n] = set()
            return 0, '', ''
        if a[:3] == ['kind', 'delete', 'cluster']:
            self.clusters.pop(a[4], None)
            return 0, '', ''
        if a[:3] == ['kind', 'load', 'docker-image']:
            for n in self.nodes(a[4]):
                self.images[n].add(a[5])
            return 0, '', ''
        if a[:2] == ['docker', 'exec']:
            node = a[2]
            if a[6:9] == ['images', 'ls', '-q']:
                return 0, '\n'.join(sorted(self.images.get(node, ()))), ''
            if a[6:9] == ['images', 'tag', '--force']:
                self.images[node].add(a[10])
                return 0, '', ''
        if a[:2] == ['docker', 'images']:
            return 0, '\n'.join('%s %s' % (t, d) for t, d in self.local.items()), ''
        if a[0] == 'kubectl' and a[1] == '--context':
            rest = a[3:]
            name = a[2][len('kind-'):]
            if name not in self.clusters:
                return 1, '', 'context not found'
            if rest[:3] == ['get', 'namespace', 'kube-system']:
                return 0, self.uid, ''
            if rest[:2] == ['get', 'nodes']:
                return 0, json.dumps({'items': [{'metadata': {'name': n}, 'status': {
                    'conditions': [{'type': 'Ready', 'status': 'True'}], 'allocatable': {'cpu': '8', 'memory': '32000000Ki'}}}
                    for n in self.nodes(name)]}), ''
            if rest[:2] == ['get', 'namespaces']:
                return 0, ' '.join(['default', 'kube-system'] + self.namespaces), ''
            if rest[:2] == ['apply', '-k']:
                return 0, 'applied', ''
            if rest[:1] == ['-n'] and rest[2] == 'wait':
                self.obs_ready = True
                return 0, '', ''
            if rest[:1] == ['-n'] and rest[2:4] == ['get', 'deployments']:
                return 0, json.dumps({'items': [{'spec': {'replicas': 1}, 'status': {'availableReplicas': 1 if self.obs_ready else 0}}]}), ''
        if a[:4] == ['sudo', '-n', 'sysctl', '-w']:
            k, v = a[4].split('=')
            with open(os.path.join(self.proc, 'sys', *k.split('.')), 'w') as f:
                f.write(v + '\n')
            return 0, '', ''
        if a[:3] == ['sudo', '-n', 'tee']:
            self.persisted = input_text
            return 0, input_text, ''
        return 99, '', 'unexpected command %s' % a


class LabEnvTests(unittest.TestCase):
    """The host check, the inotify floor, the ledger chain and the pinned kind configuration of lab_env (the LAB-SCOPE
    lab that used them is gone: a cluster is one `odys up` created, test_v2_local_env)."""

    def setUp(self):
        self.root = tempfile.mkdtemp()
        self.w = FakeWorld(self.root)

    def tearDown(self):
        shutil.rmtree(self.root, ignore_errors=True)

    def test_host_check_and_inotify_raise_only(self):
        h = lab_env.host_check(self.w, self.root, self.w.proc)
        st = {c['id']: c['status'] for c in h['checks']}
        self.assertEqual(st['fs.inotify.max_user_instances'], 'BELOW_FLOOR')
        self.assertEqual(st['pid_namespace'], 'PASS')
        self.assertEqual(h['status'], 'ACTION_NEEDED')
        ledger = lab_env.Ledger(self.root, 'odys-factory')
        out = lab_env.apply_inotify(self.w, ledger, self.w.proc)
        self.assertTrue(all(v['verified'] for v in out.values()))
        self.assertIn('fs.inotify.max_user_instances = 1024', self.w.persisted)
        priv = [json.loads(x) for x in _rd(ledger.events_path).splitlines() if json.loads(x)['kind'] == 'PRIVILEGED']
        self.assertEqual(len(priv), 3, 'two sysctl writes and one persisted file are recorded as privileged')
        # never lowers: a value above the floor is untouched
        with open(os.path.join(self.w.proc, 'sys', 'fs', 'inotify', 'max_user_watches'), 'w') as f:
            f.write('9999999\n')
        n = len(self.w.calls)
        out = lab_env.apply_inotify(self.w, ledger, self.w.proc)
        self.assertEqual(out['fs.inotify.max_user_watches'], {'before': 9999999, 'after': 9999999, 'changed': False})
        self.assertEqual(len(self.w.calls), n, 'no sudo call when already at or above the floor')
        self.assertEqual(lab_env.host_check(self.w, self.root, self.w.proc)['status'], 'READY')

    def test_ledger_tamper_is_detected(self):
        ledger = lab_env.Ledger(self.root, 'odys-factory')
        ledger.event('CREATE', rc=0)
        ledger.event('VERIFY', rc=0)
        self.assertTrue(ledger.chain_ok())
        lines = _rd(ledger.events_path).splitlines()
        ev = json.loads(lines[0])
        ev['rc'] = 1
        lines[0] = json.dumps(ev, sort_keys=True)
        with open(ledger.events_path, 'w') as f:
            f.write('\n'.join(lines) + '\n')
        self.assertFalse(ledger.chain_ok())

    def test_kind_config_is_the_pinned_one_renamed(self):
        cfg = lab_env.kind_config('odys-factory')
        src = _rd(os.path.join(REPO, lab_env.KIND_CONFIG_SRC))
        self.assertEqual(cfg, src.replace('name: arena-day9', 'name: odys-factory'))
        self.assertTrue(lab_env.node_image().startswith('kindest/node:v1.34.0@sha256:7416a61b'))


# ================================================================ P4 campaign preparation and coverage
class CampaignPrepTests(tc.Fixture):
    def base(self):
        return {'campaign_id': 'lab-001', 'store': self.store, 'environment': self.env_path, 'profile': 'small-sparse',
                'policy': self.policy_path, 'kubectl': '/usr/local/bin/kubectl', 'prometheus_url': 'http://127.0.0.1:19092',
                'release': {'candidate': self.cand, 'approval_rel': 'approved/LAB.json', 'bin_dir': self.root,
                            'assurance': 'FACTORY_LAB'}}

    def test_catalogue_has_nine_families_and_three_compounds(self):
        cat = cm.catalogue('lab-001', self.e)
        self.assertEqual(sorted(k for k, e in cat.items() if e['kind'] == 'family'), ['f0%d' % i for i in range(1, 10)])
        self.assertEqual(sorted(e['compound'] for e in cat.values() if e['kind'] == 'compound'), ['DC-1', 'IC-1', 'QW-1'])
        blocked = sorted(k for k, e in cat.items() if e['blocked'])
        self.assertEqual(blocked, ['dc-1', 'f02'], 'F02 and the compound containing F02 stay BLOCKED in a campaign')
        self.assertEqual(cat['f04']['blocked'], [], 'F04 runs as the bounded-lock lane: no lift to verify')
        self.assertTrue(any('provider opt-in' in c for c in cat['f07']['conditions']))
        self.assertTrue(any('bad_deploy' in c for c in cat['ic-1']['conditions']))
        self.assertEqual((cat['dc-1']['scenario'], cat['ic-1']['scenario'], cat['qw-1']['scenario']), ('E4', 'E3', 'E4'))
        self.assertEqual(cm.catalogue('lab-001', self.e), cat, 'reproducible')
        self.assertNotEqual(cm.catalogue('lab-002')['f01']['seed'], cat['f01']['seed'])
        self.assertTrue(all(0 <= e['seed'] < 2 ** 63 for e in cat.values()))

    def test_prepare_plan_from_operator_inputs_and_unfilled_draft(self):
        inputs = os.path.join(self.root, 'inputs')
        it = self.item('f01', 'F01')
        seed = cm.entry_seed('lab-001', 'f01')
        tc.wj(os.path.join(inputs, 'f01', 'authorization.json'), common.read_json(it['authorization']))
        tc.wj(os.path.join(inputs, 'f01', 'world.json'), {'world_bundle_sha256': 'c' * 64, 'service_count': 10, 'seed': seed})
        # f05: inputs bind the wrong family -> INPUT_MISMATCH, never silently planned
        it5 = self.item('f05', 'F01')
        tc.wj(os.path.join(inputs, 'f05', 'authorization.json'), common.read_json(it5['authorization']))
        tc.wj(os.path.join(inputs, 'f05', 'world.json'), {'world_bundle_sha256': 'c' * 64, 'service_count': 10})
        # f02 has inputs but stays BLOCKED
        self.item('f02', 'F02')
        tc.wj(os.path.join(inputs, 'f02', 'authorization.json'), {})
        tc.wj(os.path.join(inputs, 'f02', 'world.json'), {'world_bundle_sha256': 'c' * 64, 'service_count': 10})
        out = os.path.join(self.root, 'prep')
        r = cm.prepare(self.base(), inputs, out)
        cat = common.read_json(r['catalogue'])['entries']
        self.assertEqual(cat['f01']['status'], 'IN_PLAN')
        self.assertEqual(cat['f05']['status'], 'INPUT_MISMATCH')
        self.assertEqual(cat['f02']['status'], 'BLOCKED')
        self.assertEqual(cat['f03']['status'], 'NEEDS_INPUTS')
        self.assertIn(str(cat['f03']['seed']), cat['f03']['how'])
        self.assertEqual(r['counts']['IN_PLAN'], 1)
        plan = cm.load_plan(r['plan'])
        self.assertEqual([(e['key'], e['seed'], e['min_running_containers']) for e in plan['episodes']], [('f01', seed, 12)])
        self.assertEqual(plan['release']['assurance'], 'FACTORY_LAB')
        # the draft binds this plan's sha but carries placeholders: it never verifies, even installed 0444
        appr = os.path.join(self.store, 'approved', 'CAMPAIGN-APPROVAL.json')
        shutil.copyfile(r['approval_draft'], appr)
        os.chmod(appr, 0o444)
        why = cm.approval_problems(appr, r['plan'], self.store, tc.NOW)
        self.assertTrue(any('placeholders' in w for w in why), why)
        self.assertFalse(any('binds plan' in w for w in why))
        with self.assertRaises(cm.CampaignRefused):
            cm.prepare(self.base(), inputs, out)

    def test_template_placeholders_never_approve(self):
        self.write_plan([self.item('a', 'F01')], approval_kw={'approver': '<operator>'})
        self.assertTrue(any('placeholders' in w for w in cm.approval_problems(self.approval_path, self.plan_path, self.store, tc.NOW)))

    def test_summary_covers_all_families_and_compounds_and_continues_after_inconclusive(self):
        self.write_plan([self.item('a', 'F01'), self.item('b', 'F03'), self.item('c', 'F05'), self.item('d', 'F02')])
        self.outcomes['a'] = tc.record(result='UNKNOWN', manifestation='UNKNOWN')        # INCONCLUSIVE, cleanup CLEAN
        self.outcomes['b'] = tc.record(manifestation='NOT_OBSERVED')                     # FAIL, cleanup CLEAN
        st = self.campaign().run()
        self.assertEqual(st['status'], 'COMPLETE')
        self.assertEqual(self.results(st), {'a': 'INCONCLUSIVE', 'b': 'FAIL', 'c': 'PASS', 'd': 'BLOCKED'})
        cov = common.read_json(os.path.join(self.dir, 'SUMMARY.json'))['coverage']
        self.assertEqual(sorted(cov['families']), ['F0%d' % i for i in range(1, 10)])
        self.assertEqual(sorted(cov['compounds']), ['DC-1', 'IC-1', 'QW-1'])
        self.assertEqual(cov['families']['F02']['status'], 'BLOCKED')
        self.assertEqual(cov['families']['F01']['episodes'], [{'key': 'a', 'result': 'INCONCLUSIVE'}])
        self.assertEqual(cov['families']['F09']['status'], 'NOT_IN_PLAN')
        self.assertEqual(cov['compounds']['DC-1']['blocked_members'], ['F02'])
        # unsafe cleanup still stops everything
        shutil.rmtree(self.dir)
        self.ran.clear()
        self.outcomes = {'a': tc.record(cleanup='FAILED_CLEANUP')}
        st = self.campaign().run()
        self.assertEqual(st['status'], 'STOPPED_UNSAFE')
        self.assertEqual(self.ran, ['a'])


# ================================================================ P5 integration defects
class DefectTests(unittest.TestCase):
    def test_d2_offline_dockerfile_verifies_the_manifest_not_the_full_graph(self):
        src = _rd(os.path.join(REPO, lab_env.OFFLINE_DOCKERFILE))
        body = '\n'.join(l for l in src.splitlines() if not l.startswith('#'))
        self.assertNotIn('go mod verify', body)
        self.assertIn('COPY MODCACHE-MANIFEST.sha256', body)
        self.assertIn('LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum', body)
        modcache = _rd(os.path.join(REPO, 'tools/build/modcache.sh'))
        self.assertIn('LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum', modcache, 'same rule as modcache.sh verify')
        std = _rd(os.path.join(REPO, 'arena/Dockerfile'))
        self.assertEqual(std[std.index('FROM scratch'):], src[src.index('FROM scratch'):], 'identical final stage')

    def test_d7_metrics_capability_is_the_configured_scrape_job_before_any_world(self):
        from v2 import admission, discovery
        from unittest import mock
        env = lambda **o: {'observability': dict({'ready': True, 'series': {'http_requests_total': 0}}, **o), 'rbac': {}}  # noqa: E731
        cap = lambda e: admission.telemetry_capabilities(e)['metrics']  # noqa: E731
        self.assertTrue(cap(env(scrape_jobs=['arena-node'])), 'fresh cluster, job configured')
        self.assertTrue(cap(env(series={'http_requests_total': 4})), 'series still count')
        for o in ({}, {'scrape_jobs': None}, {'scrape_jobs': []}, {'scrape_jobs': ['other']}, {'scrape_jobs': 'arena-node'},
                  {'scrape_jobs': ['arena-node'], 'ready': False}):
            self.assertFalse(cap(env(**o)), o)
        cm_yaml = _rd(os.path.join(REPO, 'infra/arena-observability/configmap.yaml'))
        self.assertIn('- job_name: %s' % admission.ARENA_METRICS_JOB, cm_yaml)

        class R(io.BytesIO):
            status = 200
            def __enter__(self):
                return self
            def __exit__(self, *a):
                return False

        def urlopen(url, timeout=None):
            if url.endswith('/-/ready'):
                return R(b'ok')
            if '/api/v1/query?' in url:
                return R(json.dumps({'data': {'result': []}}).encode())
            if url.endswith('/api/v1/status/config'):
                return R(json.dumps({'data': {'yaml': 'scrape_configs:\n- job_name: arena-node\n  honor_labels: true\n'
                                                       '  - job_name: "x2"\n'}}).encode())
            raise AssertionError(url)
        with mock.patch('urllib.request.urlopen', urlopen):
            out = discovery.probe_prometheus('http://127.0.0.1:9')
        self.assertEqual((out['ready'], out['series']['http_requests_total'], out['scrape_jobs']), (True, 0, ['arena-node', 'x2']))

        def broken(url, timeout=None):
            if url.endswith('/api/v1/status/config'):
                raise OSError('refused')
            return urlopen(url, timeout)
        with mock.patch('urllib.request.urlopen', broken):
            self.assertIsNone(discovery.probe_prometheus('http://127.0.0.1:9')['scrape_jobs'], 'unknown, never configured')

    def test_d4_help_lists_every_verb(self):
        out = io.StringIO()
        with contextlib.redirect_stdout(out), self.assertRaises(SystemExit):
            cli.main(['--help'])
        for verb in ('setup', 'store', 'topology', 'factory', 'factory-episode', 'doctor', 'discover'):
            self.assertIn(verb, out.getvalue())
        for gone in ('release', 'campaign'):
            self.assertNotIn('{%s,' % gone, out.getvalue())
            self.assertNotIn(',%s,' % gone, out.getvalue())


if __name__ == '__main__':
    unittest.main()
