"""Port factory-port-3f5b8d5f: the consolidated candidate 3f5b8d5f (f38adc38 + guard v5 + the Kafka deploy retry). Offline,
SYNTHETIC scratch stores (read-only copies of ~/factory-store records where named).

Proof 1: ONE LIFT-F02-MTA-1 (with the DC-1 condition) + ONE catalog authorization admit N sequential F02 (ORDINARY) and N DC-1 v2
launches; launch N+1 is refused by the catalog budget, never by "a new lift / decision is required".
Proof 2 / item 5: F06 and IC-1 are SUPPORTED on 3f5b8d5f only with a guard-v5 adopted policy AND bad-image records bound to this
release and its good image; records bound to 72427b7 or a guard-v4 policy refuse.
PENDING_BUILD: until the post-build commit fills family_inputs.CONSOLIDATED_BUILD every admission on 3f5b8d5f refuses.
"""
import copy
import glob
import hashlib
import json
import os
import shutil
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(HERE, '..', '..'))
from v2 import catalog, common, family_inputs as fi, planner as pl  # noqa: E402
from v2.rules import f02_lane as L, f02_path_a as A  # noqa: E402
import test_v2_catalog as tc  # noqa: E402
import test_v2_patha_control_plane as tp  # noqa: E402

REAL = os.path.expanduser('~/factory-store')
C5 = '3f5b8d5f0dac3e0bcc50f6dc0e6782c4db4e6a53'
R72 = '72427b77eb70b2c86df32ba21b2e254eab12db0c'
V5 = '4e42f9c691fbc1971974cdbb119fa421f5d849885156402256fe39d9a1a30d69'
V4 = 'bdaf7c99ef3580ee55430c0d5fab3f59ed567b5fcb6d14a9c54ce07ad1ea0102'
UID = 'synthetic-uid-3f5b'
IMG = 'sha256:' + 'e' * 64
RID = 'SYNTHETIC-3f5b8d5-CONSOLIDATED'
BUILT_CANDIDATE = os.path.expanduser('~/factory-work/rc-cons-CANDIDATE.json')


def w444(path, doc):
    with open(path, 'w') as f:
        json.dump(doc, f)
    os.chmod(path, 0o444)


class PendingBuild(unittest.TestCase):
    def test_the_pre_build_state_refused_every_admission(self):
        with mock.patch.dict(fi.CONSOLIDATED_BUILD, {'candidate_sha256': fi.PENDING_BUILD}):
            self.assertIn('PENDING_BUILD', fi.pending_build_problem(C5))
            with tempfile.TemporaryDirectory() as d:
                os.makedirs(d + '/releases')
                os.makedirs(d + '/approved')
                with open(d + '/releases/CANDIDATE.json', 'w') as f:
                    json.dump({'source': {'revision': C5}}, f)
                for k in catalog.SCENARIOS:
                    self.assertIn('PENDING_BUILD', pl.offer_problem(k, 'testoperator', d), k)

    @unittest.skipUnless(os.path.exists(BUILT_CANDIDATE), 'needs the lane-B build record (read-only)')
    def test_post_build_no_pending_refusal_but_still_refused_without_adoptions(self):
        # the POST-BUILD values are the build records' own
        self.assertIsNone(fi.pending_build_problem(C5))
        self.assertEqual(fi.CONSOLIDATED_BUILD['candidate_sha256'], common.sha256_file(BUILT_CANDIDATE))
        self.assertEqual(common.read_json(BUILT_CANDIDATE)['release_id'], fi.CONSOLIDATED_BUILD['release_id'])
        self.assertEqual(A.CANDIDATE_SHA256, fi.CONSOLIDATED_BUILD['candidate_sha256'])
        with tempfile.TemporaryDirectory() as d:
            os.makedirs(d + '/releases')
            os.makedirs(d + '/approved')
            shutil.copy(BUILT_CANDIDATE, d + '/releases/CANDIDATE.json')   # installed byte-identical
            self.assertEqual(common.sha256_file(d + '/releases/CANDIDATE.json'), fi.CONSOLIDATED_BUILD['candidate_sha256'])
            offers = {k: pl.offer_problem(k, 'testoperator', d) for k in catalog.SCENARIOS}
            self.assertFalse([k for k, v in offers.items() if v and 'PENDING_BUILD' in v])
            for k in ('F02', 'F04', 'F06', 'IC-1', 'IC-2v2', 'DC-2v2', 'QW-1v2', 'DC-1v2'):
                self.assertTrue(offers[k], k)   # still refused without lift / records / catalog adoption
            cand, csha = catalog.installed(d)
            self.assertIsNone(catalog.release_auth_expiry(d, cand, csha, __import__('time').time()),
                              'no FACTORY_LAB authorization of 3f5b8d5f: the lab context refuses every run')
            self.assertEqual(catalog.governing(d), (None, []))


@unittest.skipUnless(os.path.isdir(os.path.join(REAL, 'registry', 'f02-mta1')), 'needs the lab store (read-only)')
class Consolidated(unittest.TestCase):
    """A scratch store with the consolidated candidate INSTALLED and a SYNTHETIC post-build record (patched)."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix='c5-')
        s = self.s = os.path.join(self.tmp, 'store')
        for d in ('approved', 'releases', 'proposals', 'reports', 'runs', 'f06'):
            os.makedirs(os.path.join(s, d))
        cand = {'source': {'revision': C5}, 'release_id': RID, 'guard': {'pin_sha256': V5}}
        with open(os.path.join(s, 'releases', 'CANDIDATE.json'), 'w') as f:
            json.dump(cand, f)
        csha = common.sha256_file(os.path.join(s, 'releases', 'CANDIDATE.json'))
        built = {'release_id': RID, 'candidate_sha256': csha, 'runtime_image_digest': IMG}
        for p in (mock.patch.dict(fi.CONSOLIDATED_BUILD, built),):
            p.start()
            self.addCleanup(p.stop)
        p = mock.patch.dict(catalog.RELEASE_BINDINGS, {C5: catalog._consolidated_binding()})
        p.start()
        self.addCleanup(p.stop)
        self.catdir = os.path.join(self.tmp, 'catalog')
        os.makedirs(self.catdir)
        p = mock.patch.object(catalog, 'CATALOG_DIR', self.catdir)
        p.start()
        self.addCleanup(p.stop)
        with open(catalog.catalog_path(C5), 'wb') as f:
            f.write(catalog.render(catalog.build(C5)))
        w444(os.path.join(s, 'approved', 'LAB-RELEASE-%s-SYNTHETIC.json' % RID),
             {'operator_is_human': True, 'operator': 'testoperator', 'expires_at': tc.iso(6 * 3600),
              'release': {'release_id': RID, 'candidate_sha256': csha},
              'cluster': {'context': 'kind-odys-factory', 'kube_system_uid': UID}})
        w444(os.path.join(s, 'approved', 'LAB-SCOPE-99.json'),
             {'decision': 'APPROVE_LAB_INFRA', 'operator_is_human': True, 'operator': 'testoperator', 'expires_at': tc.iso(5 * 3600),
              'runtime_image': {'repository': 'localhost/arena-runtime', 'digest': IMG}})
        self.policy(V5)

    def tearDown(self):
        for root, dirs, files in os.walk(self.tmp):
            for n in dirs + files:
                os.chmod(os.path.join(root, n), 0o700)
        shutil.rmtree(self.tmp)

    def policy(self, pin):
        pol = common.read_json(glob.glob(os.path.join(REAL, 'approved', 'POLICY-*.ADOPTED.json'))[0])
        pol = copy.deepcopy(pol)
        pol['limits']['guard']['pin_sha256']['value'] = pin
        for p in glob.glob(os.path.join(self.s, 'approved', 'POLICY-*.ADOPTED.json')):
            os.chmod(p, 0o600)
            os.unlink(p)
        w444(os.path.join(self.s, 'approved', 'POLICY-SYNTHETIC.ADOPTED.json'), pol)

    def authorize(self, scenarios, n=1):
        doc = json.loads(tc.gen.proposal(self.s, n, scenarios))
        doc.pop('proposal_note')
        doc.update(approver='testoperator', approved_at=tc.iso(-60), valid_from=tc.iso(-60), valid_until=tc.iso(3600),
                   decision_text='SYNTHETIC', recorded_by='SYNTHETIC test')
        w444(os.path.join(self.s, 'approved', 'CATALOG-AUTH-%d.json' % n), doc)

    def f06_records(self, rev, good):
        iv = {'verdict': 'PASS', 'recipe_sha256': common.sha256_file(pl.F06_RECIPE), 'variant': pl.F06_VARIANT,
              'source_revision': rev, 'good_image': good, 'bad_image': 'localhost/arena-runtime@sha256:' + 'b' * 64}
        raw = json.dumps(iv).encode()
        for n in ('IMAGE-VERIFY.json', 'NODES-VERIFY.json'):
            if os.path.exists(os.path.join(self.s, 'f06', n)):
                os.chmod(os.path.join(self.s, 'f06', n), 0o600)
                os.unlink(os.path.join(self.s, 'f06', n))
        with open(os.path.join(self.s, 'f06', 'IMAGE-VERIFY.json'), 'wb') as f:
            f.write(raw)
        with open(os.path.join(self.s, 'f06', 'NODES-VERIFY.json'), 'w') as f:
            json.dump({'verdict': 'PASS', 'image_verify_sha256': hashlib.sha256(raw).hexdigest(), 'nodes': {}}, f)

    # ------------------------------------------------------------------ proof 2 / item 5
    def test_F06_and_IC1_supported_only_with_guard_v5_policy_and_records_of_this_release(self):
        e = catalog.load(C5)['entries']
        self.assertEqual({k: e[k]['status'] for k in ('F06', 'IC-1')}, {'F06': 'SUPPORTED', 'IC-1': 'SUPPORTED'})
        self.assertEqual(e['F06']['preconditions'], ['GUARD_V5_POLICY', 'F06_BAD_IMAGE_RECORDS'])
        self.authorize({'F06': (2, 0), 'IC-1': (2, 0)})
        self.f06_records(C5, 'localhost/arena-runtime@' + IMG)
        for k in ('F06', 'IC-1'):
            self.assertEqual(catalog.route(self.s, k)['state'], catalog.GOVERNED, catalog.route(self.s, k)['problems'])
        # negative: the records of the installed lab today (72427b7 / image 85a3c4d4)
        for n in ('IMAGE-VERIFY.json', 'NODES-VERIFY.json'):
            shutil.copy(os.path.join(REAL, 'f06', n), os.path.join(self.s, 'f06', n))
        for k in ('F06', 'IC-1'):
            r = catalog.route(self.s, k)
            self.assertEqual(r['state'], catalog.REFUSED, k)
            self.assertIn('is not the release revision', ' '.join(r['problems']))
            self.assertIn('is not the pinned runtime image', ' '.join(r['problems']))
        # negative: a policy pinning guard v4
        self.f06_records(C5, 'localhost/arena-runtime@' + IMG)
        self.policy(V4)
        self.assertIn('binds policy', ' '.join(catalog.governing(self.s)[1]))   # a policy change voids the old record (fail closed)
        self.authorize({'F06': (2, 0), 'IC-1': (2, 0)}, n=2)
        for k in ('F06', 'IC-1'):
            r = catalog.route(self.s, k)
            self.assertEqual(r['state'], catalog.REFUSED, k)
            self.assertIn('needs an adopted policy pinning guard %s' % V5[:12], ' '.join(r['problems']))

    # ------------------------------------------------------------------ port review MAJOR-1: compounds are catalog-only here
    COMPOUND_SPECS = {'IC-2v2': {'steps': [{'family': 'F03'}, {'family': 'F01'}], 'executor_scenario': 'E3/v10'},
                      'DC-2v2': {'steps': [{'family': 'F03'}, {'family': 'F01'}], 'executor_scenario': 'E4/v11'},
                      'QW-1v2': {'steps': [{'family': 'F07'}, {'family': 'F01'}], 'executor_scenario': 'E4/v11'},
                      'DC-1v2': {'steps': [{'family': 'F02'}, {'family': 'F01'}], 'executor_scenario': 'E4/v11'}}

    def assert_compounds(self, governed):
        env = {'cluster': {'uid': UID}}
        for k, spec in self.COMPOUND_SPECS.items():
            r, why = catalog.go_problems(self.s, spec, env)
            acts = [pl.FAMILIES[st['family']]['actuator'] for st in spec['steps']]
            tp_ = catalog.token_problem(self.s, spec['executor_scenario'], acts, C5, UID)
            if governed:
                self.assertEqual((r and r['state'], why, tp_), ('GOVERNED', [], None), k)
            else:
                self.assertIsNone(r, k)
                self.assertIn('needs the catalog route', ' '.join(why), k)
                self.assertIn('RELEASE_NOT_INSTALLED', ' '.join(why), k)
                self.assertIsNotNone(tp_, k)
                self.assertIn('RELEASE_NOT_INSTALLED', pl.offer_problem(k, 'testoperator', self.s), k)

    def test_major1_compound_tokens_run_only_while_the_catalog_governs(self):
        self.assertTrue(fi.release_token_problem('E3/v10', C5) and fi.release_token_problem('E4/v11', C5))
        self.assert_compounds(False)                                  # absent
        self.authorize({k: (2, 0) for k in self.COMPOUND_SPECS})
        self.assert_compounds(True)                                   # governed, within budget
        p = os.path.join(self.s, 'approved', 'CATALOG-AUTH-1.json')
        open(os.path.join(self.s, 'STOP'), 'w').close()
        self.assert_compounds(False)                                  # STOP
        os.unlink(os.path.join(self.s, 'STOP'))
        w444(catalog.revocation_path(self.s, catalog._sha_file(p)), {'schema': catalog.REVOCATION_SCHEMA})
        self.assert_compounds(False)                                  # revoked
        doc = json.loads(tc.gen.proposal(self.s, 2, {k: (2, 0) for k in self.COMPOUND_SPECS}))
        doc.pop('proposal_note')
        doc.update(approver='testoperator', approved_at=tc.iso(-7200), valid_from=tc.iso(-7200), valid_until=tc.iso(-60),
                   decision_text='SYNTHETIC', recorded_by='SYNTHETIC test')
        w444(os.path.join(self.s, 'approved', 'CATALOG-AUTH-2.json'), doc)
        self.assert_compounds(False)                                  # expired

    def test_major1_F06_and_IC1_run_only_through_the_catalog_on_3f5b8d5f(self):
        self.f06_records(C5, 'localhost/arena-runtime@' + IMG)          # valid records and a guard-v5 policy, but no catalog
        env = {'cluster': {'uid': UID}}
        for k, spec in (('F06', {'steps': [{'family': 'F06'}]}), ('IC-1', {'steps': [{'family': 'F03'}, {'family': 'F06'}]})):
            self.assertIn('runs only through the catalog', pl.offer_problem(k, None, self.s), k)
            self.assertIn('runs only through the catalog', ' '.join(catalog.go_problems(self.s, spec, env)[1]), k)
        self.authorize({'F06': (1, 0), 'IC-1': (1, 0)})
        for k, spec in (('F06', {'steps': [{'family': 'F06'}]}), ('IC-1', {'steps': [{'family': 'F03'}, {'family': 'F06'}]})):
            self.assertIsNone(catalog.catalog_only_problem(self.s, k), k)
            self.assertEqual(catalog.go_problems(self.s, spec, env)[0]['state'], 'GOVERNED', k)

    def test_major1_the_legacy_one_launch_DC1v2_grant_of_a_readopted_lift_is_not_usable(self):
        shutil.copytree(os.path.join(REAL, 'registry'), os.path.join(self.s, 'registry'))
        tp.adopt_a(self.s, dc1=True)                     # a freshly re-adopted lift: the legacy D-2 count restarts for it ...
        ap = os.path.join(self.s, 'approved')
        self.assertEqual(L.dc1_launch_problems(self.s, ap, UID)[1], [])
        why = catalog.go_problems(self.s, self.COMPOUND_SPECS['DC-1v2'], {'cluster': {'uid': UID}})[1]
        self.assertIn('RELEASE_NOT_INSTALLED', ' '.join(why))   # ... but E4/v11 is catalog-only: no legacy DC-1v2 on 3f5b8d5f
        self.assertIn('RELEASE_NOT_INSTALLED', pl.offer_problem('DC-1v2', None, self.s))

    # ------------------------------------------------------------------ proof 1
    def lane_record(self, path, kind, seq, ep, **extra):
        d = L._dir(self.s, path)
        os.makedirs(d, exist_ok=True)
        cs = A.DC1_CONTRACT_SHA256 if path == L.PATH_DC1 else L.CONTROL_A_SHA256
        rec = dict({'schema': L.LAUNCH_SCHEMA if kind == 'LAUNCH' else L.CLOSE_SCHEMA, 'control_sha256': cs, 'seq': seq,
                    'episode_id': ep, 'path': path}, **extra)
        common.write_once(os.path.join(d, '%s-%02d.json' % (kind, seq)), common.stamp(rec))

    def test_one_lift_and_one_catalog_authorization_admit_N_launches_then_the_catalog_budget_refuses(self):
        N = 3
        shutil.copytree(os.path.join(REAL, 'registry'), os.path.join(self.s, 'registry'))   # the sealed 72427b7 lane state
        tp.adopt_a(self.s, dc1=True)                                                          # ONE lift, with the DC-1 condition
        ap = os.path.join(self.s, 'approved')
        lift_sha = L._lift_sha(ap)
        self.authorize({'F02': (N, 0), 'DC-1v2': (N, 0)})
        self.assertEqual(L.lane_status(self.s, ap, 'A')['state'], 'CLOSED')
        env = {'cluster': {'uid': UID}}
        specs = {'F02': {'steps': [{'family': 'F02'}]},
                 'DC-1v2': {'steps': [{'family': 'F02'}, {'family': 'F01'}], 'executor_scenario': 'E4/v11'}}
        a0 = len(L.ledger(self.s, 'A')[0])
        d0 = len(L.ledger(self.s, L.PATH_DC1)[0])
        for i in range(1, N + 1):
            phase, why = L.launch_problems(self.s, ap, UID, 'A')
            self.assertEqual((phase, why), ('ORDINARY', []), i)
            self.assertEqual(L.dc1_launch_problems(self.s, ap, UID)[1], [], i)
            for k, spec in specs.items():
                r, gw = catalog.go_problems(self.s, spec, env)
                self.assertEqual((r and r['state'], gw), ('GOVERNED', []), (k, i))
                ep = 'ep-%020d' % (100 * i + (1 if k == 'F02' else 2))
                catalog.record_use(self.s, r, self.c_plan(k + str(i), ep), spec, env)
                path, seq = ('A', a0 + i) if k == 'F02' else (L.PATH_DC1, d0 + i)
                self.lane_record(path, 'LAUNCH', seq, ep, phase='ORDINARY' if k == 'F02' else 'DC1',
                                 **({'lift_sha256': lift_sha} if k == 'DC-1v2' else {}))
                self.lane_record(path, 'CLOSE', seq, ep, outcome='RECORDED')
        why = L.launch_problems(self.s, ap, UID, 'A')[1]
        self.assertIn('catalog F02', ' '.join(why))
        self.assertIn('launch budget of CATALOG-AUTH-1.json is used (%d of %d)' % (N, N), ' '.join(why))
        self.assertNotIn('a new operator decision is required', ' '.join(why), 'the refusal is the catalog budget')
        why = L.dc1_launch_problems(self.s, ap, UID)[1]
        self.assertIn('catalog DC-1v2', ' '.join(why))
        self.assertNotIn('D-2 adoption is used', ' '.join(why), 'the refusal is the catalog budget, not a new lift')
        # without the catalog the same lift is refused by the legacy per-lift / ORDINARY bounds (proof of the negative)
        os.chmod(os.path.join(ap, 'CATALOG-AUTH-1.json'), 0o644)
        self.assertIn('the ORDINARY launch budget is used', ' '.join(L.launch_problems(self.s, ap, UID, 'A')[1]))
        self.assertIn('D-2 adoption is used', ' '.join(L.dc1_launch_problems(self.s, ap, UID)[1]))

    def c_plan(self, name, ep):
        d = os.path.join(self.s, 'runs', name)
        os.makedirs(d)
        p = os.path.join(d, 'PLAN.json')
        common.write_once(p, {'expected_episode': {'episode_id': ep}}, mode=0o444)
        return p


if __name__ == '__main__':
    unittest.main()
