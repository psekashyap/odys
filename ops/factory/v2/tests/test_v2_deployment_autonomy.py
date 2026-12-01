"""Deployment-autonomy refactor, offline: FACTORY_LAB release assurance (P1), scoped idempotent lab cluster lifecycle (P2),
host inotify configuration (P3), campaign preparation and nine-family / three-compound coverage (P4), integration defects
D2 / D4 (P5). No Docker, no kind, no cluster, no sudo: every external command goes to a fake.

  python3 -B -m unittest ops.factory.v2.tests.test_v2_deployment_autonomy
"""
import contextlib
import fcntl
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
from v2 import campaign as cm, cli, common, guard_config, lab_env, release_proof as rp  # noqa: E402
import test_v2_campaign as tc  # noqa: E402
import test_v2_p3_execution as tp3  # noqa: E402
import test_v2_release_proof as trp  # noqa: E402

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


# ================================================================ P1 release assurance
class LabReleaseTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.fx = trp.Fixture(self.tmp.name)
        self.cp, self.rec = self.fx.candidate_file()
        self.bd = self.fx.install()
        self.store = os.path.join(self.tmp.name, 'store')
        self.env = env()

    def tearDown(self):
        for d, _, fs in os.walk(self.tmp.name):
            for f in fs:
                os.chmod(os.path.join(d, f), 0o644)
        self.tmp.cleanup()

    def authorize(self, **kw):
        a = dict(cand_path=self.cp, environment=self.env, operator='operator.alice', acknowledgment=rp.LAB_ACK,
                 expires_at=ISO(NOW + 86400), approved_root=self.store, now=NOW)
        a.update(kw)
        return rp.lab_authorize(**a)

    def lab_record(self, edit=None, name='approved/LAB.json', mode=0o444):
        rec = rp.lab_draft(self.cp, self.env, 'operator.alice')
        rec.update(operator_is_human=True, reduced_assurance_acknowledgment=rp.LAB_ACK, authorized_at=ISO(NOW - 60),
                   expires_at=ISO(NOW + 3600))
        if edit:
            edit(rec)
        p = os.path.join(self.store, name)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        if os.path.exists(p):
            os.chmod(p, 0o644)
            os.remove(p)
        with open(p, 'w') as f:
            json.dump(rec, f)
        os.chmod(p, mode)
        return name

    def v(self, rel, assurance=rp.ASSURANCE_FACTORY_LAB, environment='default', bd=None, root=None):
        return rp.verify(self.cp, root or self.store, rel, bd or self.bd, environment=self.env if environment == 'default' else environment,
                         assurance=assurance, now=NOW)

    def why(self, rep):
        return ' '.join(c['detail'] for c in rep['checks'] if c['status'] != 'VERIFIED')

    def test_single_operator_lab_release_verifies_with_reduced_assurance(self):
        rel = self.authorize()
        self.assertTrue(rel.startswith('approved/LAB-RELEASE-'))
        self.assertEqual(os.stat(os.path.join(self.store, rel)).st_mode & 0o777, 0o444)
        rep = self.v(rel)
        self.assertEqual(rep['verdict'], 'VERIFIED', rep['checks'])
        self.assertEqual(rep['assurance'], {'required': 'FACTORY_LAB', 'achieved': 'FACTORY_LAB', 'reduced': True,
                                            'allowed_modes': ['FACTORY']})
        self.assertEqual(rep['execution_safety'], 'NOT_VERIFIED', 'an artifact verdict is never execution safety')
        rec = common.read_json(os.path.join(self.store, rel))
        self.assertEqual((rec['operator'], rec['allowed_modes'], rec['cluster']['kube_system_uid']), ('operator.alice', ['FACTORY'], UID))
        self.assertNotIn('independent_rebuild', json.dumps(rec), 'no fabricated second party')

    def test_qualify_and_production_keep_the_independent_rebuild_go(self):
        rel = self.authorize()
        for rep in (rp.verify(self.cp, self.store, rel, self.bd, environment=self.env, now=NOW),          # default profile
                    self.v(rel, assurance=rp.ASSURANCE_INDEPENDENT)):
            self.assertEqual(rep['verdict'], 'FAILED')
            self.assertIn('never satisfies INDEPENDENT_REBUILD', self.why(rep))
        aroot, grel = self.fx.approval(self.cp, self.rec)          # the unchanged second-party GO
        for prof in rp.ASSURANCE_PROFILES:
            rep = rp.verify(self.cp, aroot, grel, self.bd, environment=self.env, assurance=prof, now=NOW)
            self.assertEqual((rep['verdict'], rep['assurance']['achieved'], rep['assurance']['reduced']),
                             ('VERIFIED', 'INDEPENDENT_REBUILD', False), prof)
        # the GO rule itself is unchanged: approver == preparer is still refused
        aroot, grel = self.fx.approval(self.cp, self.rec, edit=lambda g: g.update(approved_by='release-engineer'))
        self.assertEqual(rp.verify(self.cp, aroot, grel, self.bd, now=NOW)['verdict'], 'FAILED')

    def test_integrity_checks_still_run_under_factory_lab(self):
        rel = self.authorize()
        bad = self.fx.install(alter='arena-gate')
        rep = self.v(rel, bd=bad)
        self.assertEqual(rep['verdict'], 'FAILED')
        self.assertIn('arena-gate', self.why(rep))
        rep = rp.verify(self.cp, self.store, rel, None, environment=self.env, assurance=rp.ASSURANCE_FACTORY_LAB, now=NOW)
        self.assertEqual(rep['verdict'], 'NOT_VERIFIED', 'no installed binaries -> not verified')

    def test_fail_closed_lab_records(self):
        cases = {
            'second party asserted': (lambda r: r.update(independent_rebuild={'built_by': 'someone'}), 'must not assert a second party'),
            'approver field': (lambda r: r.update(approved_by='bob'), 'must not assert a second party'),
            'qualify mode': (lambda r: r.update(allowed_modes=['FACTORY', 'QUALIFY']), 'allowed_modes'),
            'no ack': (lambda r: r.update(reduced_assurance_acknowledgment='ok'), 'acknowledgement'),
            'not human': (lambda r: r.update(operator_is_human=False), 'human operator'),
            'expired': (lambda r: r.update(expires_at=ISO(NOW - 1)), 'outside the validity'),
            'inverted': (lambda r: r.update(authorized_at=ISO(NOW - 10), expires_at=ISO(NOW - 20)), 'expires_at must be after'),
            'not yet': (lambda r: r.update(authorized_at=ISO(NOW + 10), expires_at=ISO(NOW + 20)), 'outside the validity'),
            'other cluster': (lambda r: r['cluster'].update(kube_system_uid='x'), 'the lab authorization names'),
            'other binaries': (lambda r: r['release']['binaries'].update({'arena-gate': '0' * 64}), 'binary hashes'),
            'other candidate': (lambda r: r['release'].update(candidate_sha256='0' * 64), 'names release'),
            'bad time': (lambda r: r.update(expires_at='tomorrow'), 'validity period'),
        }
        for label, (edit, msg) in cases.items():
            rep = self.v(self.lab_record(edit))
            self.assertEqual(rep['verdict'], 'FAILED', label)
            self.assertIn(msg, self.why(rep), label)
        rep = self.v(self.lab_record(), environment=None)
        self.assertIn('no stamped environment record', self.why(rep))
        rep = self.v(self.lab_record(), environment={'context': 'kind-odys-factory', 'cluster': {'uid': UID}})
        self.assertIn('no stamped environment record', self.why(rep), 'an unstamped environment is not evidence')
        rep = self.v(self.lab_record(mode=0o644))
        self.assertIn('writable', self.why(rep))
        rep = self.v(self.lab_record(), assurance='WHATEVER')
        self.assertEqual(rep['verdict'], 'FAILED')

    def test_draft_never_verifies_and_authorize_refuses_bad_input(self):
        draft = rp.lab_draft(self.cp, self.env)
        self.assertTrue(rp._unfilled()(draft))
        rel = self.lab_record(lambda r: r.update(rp.lab_draft(self.cp, self.env)))
        self.assertIn('draft placeholders', self.why(self.v(rel)))
        for kw, msg in (({'acknowledgment': 'yes'}, 'acknowledgement'), ({'expires_at': ISO(NOW - 5)}, 'expires_at'),
                        ({'environment': env(uid='')}, 'kube-system uid')):
            with self.assertRaises(rp.ProofRefused) as e:
                self.authorize(**kw)
            self.assertIn(msg, str(e.exception))

    def test_gate_a_never_takes_a_lab_release(self):
        rel = self.authorize()
        release = {'candidate_path': self.cp, 'approved_root': self.store, 'approval_rel': rel, 'bin_dir': self.bd,
                   'assurance': rp.ASSURANCE_FACTORY_LAB}
        b = guard_config.derive(release, None, self.env, None, 'gate_a', 'arena-x', 'exp', 'step')
        self.assertEqual(b['verdict'], 'FAILED')
        self.assertTrue(any('Gate-A is QUALIFY research' in r for r in b['reasons']), b['reasons'])
        b = guard_config.derive(dict(release, assurance=rp.ASSURANCE_INDEPENDENT), None, self.env, None, 'episode', 'arena-x', 'e', 's')
        self.assertTrue(any('never satisfies INDEPENDENT_REBUILD' in r for r in b['reasons']), 'default route refuses a lab record')

    def test_cli_lab_authorize_and_verify(self):
        ep = os.path.join(self.tmp.name, 'env.json')
        with open(ep, 'w') as f:
            json.dump(self.env, f)
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            rc = rp.main(['lab-authorize', self.cp, '--environment', ep, '--store', self.store, '--operator', 'op',
                          '--expires-at', ISO(time.time() + 3600), '--acknowledge', rp.LAB_ACK, '--i-am-the-human-operator'])
        self.assertEqual(rc, 0, out.getvalue())
        rel = json.loads(out.getvalue())['authorized']
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(rp.main(['verify', self.cp, '--approved-root', self.store, '--approval', rel, '--bin-dir', self.bd,
                                      '--assurance', 'FACTORY_LAB', '--environment', ep]), 0)
            self.assertEqual(rp.main(['verify', self.cp, '--approved-root', self.store, '--approval', rel, '--bin-dir', self.bd,
                                      '--environment', ep]), 3, 'default assurance refuses the lab record')


# ================================================================ P1 at the execution boundary (prepared guarded plans)
class BoundaryAssuranceTests(tp3.P3Fixture):
    def lab_release(self):
        rel = rp.lab_authorize(self.release['candidate_path'], self.e, 'operator.alice', rp.LAB_ACK,
                               ISO(time.time() + 3600), self.release['approved_root'])
        return dict(self.release, approval_rel=rel, assurance=rp.ASSURANCE_FACTORY_LAB)

    def test_lab_release_prepares_and_verifies_only_under_its_own_profile(self):
        lab = self.lab_release()
        plan = self.prep('lab', release=lab)
        self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
        self.assertEqual(plan['release']['assurance'], {'required': 'FACTORY_LAB', 'achieved': 'FACTORY_LAB', 'reduced': True,
                                                        'allowed_modes': ['FACTORY']})
        self.assertEqual(self.boundary(plan, release=lab)['verdict'], 'VERIFIED', self.boundary(plan, release=lab)['checks'])
        no_profile = {k: v for k, v in lab.items() if k != 'assurance'}
        self.assertEqual(self.failed(self.boundary(plan, release=no_profile)), {'release', 'release_assurance', 'guard_config_and_policy'})

    def test_default_plan_never_accepts_a_downgraded_profile(self):
        plan = self.prep('go')
        self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
        self.assertEqual(plan['release']['assurance']['achieved'], 'INDEPENDENT_REBUILD')
        self.assertEqual(self.boundary(plan)['verdict'], 'VERIFIED')
        self.assertEqual(self.failed(self.boundary(plan, release=dict(self.release, assurance=rp.ASSURANCE_FACTORY_LAB))),
                         {'release_assurance'}, 'a plan prepared under INDEPENDENT_REBUILD is not run under FACTORY_LAB')
        self.assertEqual(self.failed(self.boundary(plan, release=self.lab_release())), {'release_assurance'})

    def test_default_route_refuses_to_prepare_with_a_lab_record(self):
        lab = self.lab_release()
        plan = self.prep('x', release={k: v for k, v in lab.items() if k != 'assurance'})
        self.assertEqual(plan['status'], 'REFUSED')
        self.assertIn('never satisfies INDEPENDENT_REBUILD', ' '.join(plan['reasons']))


# ================================================================ P2 / P3 lab environment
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
    def setUp(self):
        self.root = tempfile.mkdtemp()
        self.store = os.path.join(self.root, 'store')
        os.makedirs(os.path.join(self.store, 'approved'))
        self.w = FakeWorld(self.root)

    def tearDown(self):
        for d, _, fs in os.walk(self.root):
            for f in fs:
                p = os.path.join(d, f)
                if not os.path.islink(p):
                    os.chmod(p, 0o644)
        shutil.rmtree(self.root, ignore_errors=True)

    def scope(self, actions=lab_env.ACTIONS, edit=None, mode=0o444, name='approved/SCOPE.json'):
        s = lab_env.scope_draft('odys-factory', DIGEST)
        s.update(operator='operator.alice', operator_is_human=True, approved_at=ISO(time.time() - 60),
                 expires_at=ISO(time.time() + 3600), disposable_host_acknowledged=True, allowed_actions=list(actions))
        if edit:
            edit(s)
        p = os.path.join(self.store, name)
        if os.path.exists(p):
            os.chmod(p, 0o644)
            os.remove(p)
        with open(p, 'w') as f:
            json.dump(s, f)
        os.chmod(p, mode)
        return name

    def lab(self, **kw):
        return lab_env.Lab(self.store, lab_env.load_scope(self.store, self.scope(**kw)), sh=self.w, proc=self.w.proc)

    def creates(self):
        return [c for c in self.w.calls if c[:3] == ['kind', 'create', 'cluster']]

    def test_scope_is_human_readonly_current_and_complete(self):
        self.assertTrue(lab_env._unfilled()(lab_env.scope_draft('odys-factory', DIGEST)), 'the draft is unfilled')
        with self.assertRaises(lab_env.LabRefused):
            lab_env.load_scope(self.store, self.scope(edit=lambda s: s.update(lab_env.scope_draft('odys-factory', DIGEST))))
        for edit, msg in ((lambda s: s.update(expires_at=ISO(time.time() - 1)), 'validity'),
                          (lambda s: s.update(disposable_host_acknowledged=False), 'disposable'),
                          (lambda s: s['cluster'].update(context='gke_prod'), 'kind-<name>'),
                          (lambda s: s['cluster'].update(node_image='kindest/node:latest'), 'node_image'),
                          (lambda s: s.update(allowed_actions=['create_cluster', 'delete_everything']), 'allowed_actions'),
                          (lambda s: s['runtime_image'].update(digest='latest'), 'runtime_image')):
            with self.assertRaises(lab_env.LabRefused) as e:
                lab_env.load_scope(self.store, self.scope(edit=edit))
            self.assertIn(msg, str(e.exception))
        with self.assertRaises(lab_env.LabRefused) as e:
            lab_env.load_scope(self.store, self.scope(mode=0o644))
        self.assertIn('0444', str(e.exception))

    def test_create_when_absent_then_idempotent(self):
        lab = self.lab()
        p = lab.plan()
        self.assertEqual((p['state'], p['status']), ('ABSENT', 'OK'))
        r = lab.apply()
        self.assertEqual(r['steps_done'], ['create_cluster', 'load_image', 'observability'])
        self.assertEqual(r['verify']['status'], 'VERIFIED', r['verify']['checks'])
        self.assertEqual(len(self.creates()), 1)
        led = lab.ledger.state()
        self.assertEqual((led['uid'], led['torn_down']), (self.w.uid, False))
        self.assertTrue(all('localhost/arena-runtime@' + DIGEST in s for s in self.w.images.values()))
        # second run: nothing is re-created or re-loaded
        n_load = sum(1 for c in self.w.calls if c[:3] == ['kind', 'load', 'docker-image'])
        r2 = self.lab().apply()
        self.assertEqual(r2['steps_done'], ['observability'], 'apply -k is idempotent; create / load are skipped')
        self.assertEqual(len(self.creates()), 1)
        self.assertEqual(sum(1 for c in self.w.calls if c[:3] == ['kind', 'load', 'docker-image']), n_load)
        self.assertTrue(lab.ledger.chain_ok())
        kinds = [json.loads(l)['kind'] for l in _rd(lab.ledger.events_path).splitlines()]
        self.assertIn('CREATE_CLUSTER', kinds)
        self.assertIn('CLUSTER_RECORDED', kinds)
        # every kubectl call names the lab context explicitly
        self.assertTrue(all(c[1:3] == ['--context', 'kind-odys-factory'] for c in self.w.calls if c[0] == 'kubectl' and c[1] != 'config'))

    def test_unknown_or_foreign_clusters_are_never_modified(self):
        self.w.clusters['odys-factory'] = True       # exists, but this tool has no ledger for it
        self.w.uid = 'someone-elses'
        p = self.lab().plan()
        self.assertEqual((p['state'], p['status']), ('UNKNOWN_CLUSTER', 'REFUSED'))
        with self.assertRaises(lab_env.LabRefused):
            self.lab().apply()
        with self.assertRaises(lab_env.LabRefused):
            self.lab().teardown()
        self.assertFalse([c for c in self.w.calls if c[:2] in (['kind', 'create'], ['kind', 'delete'], ['kind', 'load'])])
        # a managed cluster whose UID changed (re-created behind our back) is unknown too
        self.w.clusters.clear()
        lab = self.lab()
        lab.apply()
        self.w.uid = 'replaced'
        self.assertEqual(self.lab().plan()['state'], 'UNKNOWN_CLUSTER')
        # a non-loopback API server is never addressed
        self.w.uid = lab.ledger.state()['uid']
        self.w.server = 'https://34.1.2.3:443'
        self.assertEqual(self.lab().plan()['state'], 'UNKNOWN_CLUSTER')
        # orphan kind containers without a cluster
        self.w.clusters.clear()
        self.w.orphans = ['odys-factory-worker']
        self.assertEqual(self.lab().plan()['state'], 'ORPHAN_CONTAINERS')

    def test_scope_limits_actions(self):
        p = self.lab(actions=('load_image', 'observability')).plan()
        self.assertEqual(p['status'], 'REFUSED')
        self.assertEqual([s['step'] for s in p['refused']], ['create_cluster'])
        with self.assertRaises(lab_env.LabRefused):
            self.lab(actions=('load_image', 'observability')).apply()
        self.assertFalse(self.creates())

    def test_missing_local_image_refuses_load(self):
        self.w.local = {}
        with self.assertRaises(lab_env.LabRefused) as e:
            self.lab().apply()
        self.assertIn('image-build', str(e.exception))

    def test_teardown_guards(self):
        self.lab().apply()
        self.w.namespaces = ['arena-ep-abc']
        with self.assertRaises(lab_env.LabRefused) as e:
            self.lab().teardown()
        self.assertIn('experiment namespaces', str(e.exception))
        self.w.namespaces = []
        lock = os.path.join(self.store, 'WRITER.lock')
        fd = open(lock, 'a')
        fcntl.flock(fd, fcntl.LOCK_EX)
        try:
            with self.assertRaises(lab_env.LabRefused) as e:
                self.lab().teardown()
            self.assertIn('WRITER.lock', str(e.exception))
        finally:
            fcntl.flock(fd, fcntl.LOCK_UN)
            fd.close()
        with self.assertRaises(lab_env.LabRefused):
            self.lab(actions=('create_cluster',)).teardown()
        r = self.lab().teardown()
        self.assertEqual(r['status'], 'DELETED')
        self.assertNotIn('odys-factory', self.w.clusters)
        self.assertTrue(self.lab().ledger.state()['torn_down'])
        self.assertEqual(self.lab().teardown()['status'], 'ALREADY_ABSENT')
        # after teardown a fresh cluster may be created again (ledger marks the old one torn down)
        self.assertEqual(self.lab().plan()['state'], 'ABSENT')

    def test_host_check_and_inotify_raise_only(self):
        h = lab_env.host_check(self.w, self.root, self.w.proc)
        st = {c['id']: c['status'] for c in h['checks']}
        self.assertEqual(st['fs.inotify.max_user_instances'], 'BELOW_FLOOR')
        self.assertEqual(st['pid_namespace'], 'PASS')
        self.assertEqual(h['status'], 'ACTION_NEEDED')
        self.w.clusters.clear()
        p = self.lab(actions=('create_cluster', 'load_image', 'observability')).plan(host_inotify=True)
        self.assertEqual([s['step'] for s in p['refused']], ['host_inotify'], 'inotify needs its own scope action')
        lab = self.lab()
        out = lab_env.apply_inotify(self.w, lab.ledger, self.w.proc)
        self.assertTrue(all(v['verified'] for v in out.values()))
        self.assertIn('fs.inotify.max_user_instances = 1024', self.w.persisted)
        priv = [json.loads(l) for l in _rd(lab.ledger.events_path).splitlines() if json.loads(l)['kind'] == 'PRIVILEGED']
        self.assertEqual(len(priv), 3, 'two sysctl writes and one persisted file are recorded as privileged')
        # never lowers: a value above the floor is untouched
        with open(os.path.join(self.w.proc, 'sys', 'fs', 'inotify', 'max_user_watches'), 'w') as f:
            f.write('9999999\n')
        n = len(self.w.calls)
        out = lab_env.apply_inotify(self.w, lab.ledger, self.w.proc)
        self.assertEqual(out['fs.inotify.max_user_watches'], {'before': 9999999, 'after': 9999999, 'changed': False})
        self.assertEqual(len(self.w.calls), n, 'no sudo call when already at or above the floor')
        self.assertEqual(lab_env.host_check(self.w, self.root, self.w.proc)['status'], 'READY')

    def test_ledger_tamper_is_detected(self):
        lab = self.lab()
        lab.apply()
        lines = _rd(lab.ledger.events_path).splitlines()
        ev = json.loads(lines[0])
        ev['rc'] = 0 if ev.get('rc') else 1
        lines[0] = json.dumps(ev, sort_keys=True)
        with open(lab.ledger.events_path, 'w') as f:
            f.write('\n'.join(lines) + '\n')
        self.assertFalse(lab.ledger.chain_ok())
        self.assertEqual({c['id']: c['status'] for c in lab.verify()['checks']}['ledger_chain'], 'FAIL')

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
                            'assurance': rp.ASSURANCE_FACTORY_LAB}}

    def test_catalogue_has_nine_families_and_three_compounds(self):
        cat = cm.catalogue('lab-001', self.e)
        self.assertEqual(sorted(k for k, e in cat.items() if e['kind'] == 'family'), ['f0%d' % i for i in range(1, 10)])
        self.assertEqual(sorted(e['compound'] for e in cat.values() if e['kind'] == 'compound'), ['DC-1', 'IC-1', 'QW-1'])
        blocked = sorted(k for k, e in cat.items() if e['blocked'])
        self.assertEqual(blocked, ['dc-1', 'f02', 'f04'], 'F02, F04 and the compound containing F02 stay BLOCKED')
        self.assertTrue(any('F-PG-LOCK-CONTENTION' in b for b in cat['f04']['blocked']))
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
        modcache = _rd(os.path.join(REPO, 'tools/day9/release/modcache.sh'))
        self.assertIn('LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum', modcache, 'same rule as modcache.sh verify')
        std = _rd(os.path.join(REPO, 'arena/Dockerfile'))
        self.assertEqual(std[std.index('FROM scratch'):], src[src.index('FROM scratch'):], 'identical final stage')

    def test_d5_portable_check_go_test_has_an_explicit_package_bound(self):
        # episodeharness takes ~576-600 s on 6 CPUs; go's implicit 10m default panicked it with every test passing.
        sh = _rd(os.path.join(REPO, 'tools/day9/release/portable-check.sh'))
        line = [l.strip() for l in sh.splitlines() if 'go test -count=1 -json -timeout' in l and not l.lstrip().startswith('#')]
        self.assertEqual(len(line), 1)
        self.assertTrue(line[0].startswith('gorun 3600 "go test -count=1 -json -timeout 30m '), line)
        self.assertIn('step go-test do_gotest', sh.splitlines())
        self.assertLess(30 * 60, 3600, 'the package bound stays inside the outer container bound')

    def test_d6_portable_check_summary_and_buildinfo_are_what_candidate_reads(self):
        # Before D6 the script wrote untimestamped "BINARY ..." lines (rp._summary found none) and ran
        # `go version -m /out/<a|b>/<bin>`, whose first line differs between the two builds (buildinfo "differs").
        import hashlib
        import subprocess
        sh = _rd(os.path.join(REPO, 'tools/day9/release/portable-check.sh'))
        log_fn = [l for l in sh.splitlines() if l.startswith('log() {')]
        emit = [l.strip() for l in sh.splitlines() if l.strip().startswith('log "REPRODUCIBLE=YES"')]
        self.assertEqual((len(log_fn), len(emit)), (1, 1))
        self.assertIn('(cd /out/$0 && go version -m $b) > /out/$0/$b.buildinfo', sh)
        self.assertNotIn('go version -m /out/$0/$b', sh)
        names = sorted(rp.V2_EXECUTABLES)
        with tempfile.TemporaryDirectory() as work:
            with open(os.path.join(work, 'go-release-a.log'), 'w') as f:
                f.write(''.join('%s  %s\n' % (hashlib.sha256(n.encode()).hexdigest(), n) for n in names))
            head = ('log "PORTABLE_CHECK rev=%s expected_tree=%s host=Linux x86_64 cpus=6 mem=12g image=golang@sha256:%s"\n'
                    % ('1' * 40, '2' * 40, '3' * 64))
            steps = ''.join('log "STEP %s rc=0"\n' % s for s in rp.REQUIRED_STEPS)
            script = 'work=%s\n%s\n%s%s%s\nlog "PORTABLE_CHECK=PASS"\n' % (work, log_fn[0], head, steps, emit[0])
            subprocess.run(['bash', '-c', script], check=True, stdout=subprocess.DEVNULL)
            sm = rp._summary(work)
        self.assertEqual(sorted(sm['binaries']), names)
        self.assertEqual(sm['binaries'][names[0]], hashlib.sha256(names[0].encode()).hexdigest())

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

    def test_d3_runbook_build_passes_the_revision(self):
        rb = _rd(os.path.join(REPO, 'docs/factory-v2/FACTORY-INTEL-MAC-RUNBOOK.md'))
        for line in rb.splitlines():
            if line.startswith('docker build') and 'arena/Dockerfile' in line:
                self.assertIn('--build-arg ARENA_REVISION=', line)

    def test_d4_help_lists_every_verb(self):
        out = io.StringIO()
        with contextlib.redirect_stdout(out), self.assertRaises(SystemExit):
            cli.main(['--help'])
        for verb in ('setup', 'release', 'store', 'topology', 'campaign', 'factory-episode', 'doctor', 'discover'):
            self.assertIn(verb, out.getvalue())


if __name__ == '__main__':
    unittest.main()
