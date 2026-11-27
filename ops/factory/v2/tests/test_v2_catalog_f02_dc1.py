"""F02 Path A + DC-1v2 rebind to f38adc38 under the catalog (branch factory-catalog-f02-dc1-rebind). Offline, SYNTHETIC scratch
stores with read-only copies of the sealed lane ledgers (~/factory-store/registry/f02-mta1) and LIFT-F02-MTA-1.json.

Negative controls: a wrong release / gate token is refused; without a catalog authorization F02 stays ORDINARY-limited and
DC-1 v2 D-2-limited (the 72427b7 records still count); the consumed records are not reactivated; under an in-force catalog
authorization only the per-campaign budget is replaced (the lane activation, void / open / halted refusals, the Path A rule and
the D-2 K rule stay); an INVALID DC-1 v2 or F02 launch is never a science sample.
"""
import glob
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
from v2 import catalog, common, family_inputs as fi  # noqa: E402
from v2.evaluator import compound_recovery_dc1 as crd  # noqa: E402
from v2.rules import f02_lane as L, f02_path_a as A  # noqa: E402
import test_v2_catalog as tc  # noqa: E402

REAL = os.path.expanduser('~/factory-store')
F38 = 'f38adc3806a9a6f25007f8bdfbb67881e1d225ad'
C5 = '3f5b8d5f0dac3e0bcc50f6dc0e6782c4db4e6a53'   # the consolidated candidate (port factory-port-3f5b8d5f)
R72 = '72427b77eb70b2c86df32ba21b2e254eab12db0c'
DD = 'dd843a6a63bba2dec26fe3a87ca237f022736644'
UID = '5e5e0005-0000-4000-8000-5e5e00000005'
GOV = {'state': 'GOVERNED', 'problems': []}


class Bindings(unittest.TestCase):
    def test_rebound_identities_and_wrong_release_or_token_refused(self):
        self.assertEqual((A.RELEASE_REVISION, A.HISTORICAL_RELEASES), (C5, (R72, F38)))
        self.assertEqual(crd.GATE_RELEASES, (R72, F38, C5))
        self.assertIn('release=%s' % C5, L.auth_line('/nonexistent', UID, path='A'))
        for tok in ('E2', 'E4/v11'):
            self.assertIsNone(fi.release_gate_problem(tok, F38), tok)
            self.assertTrue(fi.release_gate_problem(tok, DD).startswith('RELEASE_NOT_INSTALLED'), tok)
        for tok in ('E3/v10', 'E3', 'E4', 'E5'):
            self.assertTrue(fi.release_gate_problem(tok, F38), tok)
        self.assertIn('applies only to', fi.gate_shape_problem('E4/v11', ['F-ERROR-RATE', 'F-POD-CRASH']))
        self.assertTrue(fi.release_token_problem('E4/v11', F38), 'E4/v11 on f38adc38 stays catalog-only')
        self.assertNotIn(F38, fi.RELEASE_SCENARIO_TOKENS)
        self.assertTrue(fi.release_token_problem('E4/v11', C5), 'port MAJOR-1: compound tokens are catalog-only on 3f5b8d5f')
        self.assertTrue(fi.release_token_problem('E3/v10', C5))
        self.assertNotIn(C5, fi.RELEASE_SCENARIO_TOKENS)

    def test_the_contract_shas_changed_so_the_old_lift_no_longer_activates(self):
        self.assertNotEqual(L.CONTROL_A_SHA256, L.HISTORICAL_CONTROLS['A'][0])
        self.assertNotEqual(A.DC1_CONTRACT_SHA256, L.HISTORICAL_CONTROLS['DC1'][0])
        if os.path.exists(os.path.join(REAL, 'approved', 'LIFT-F02-MTA-1.json')):
            why = L.activation(os.path.join(REAL, 'approved'), path='A')   # read-only: the real adopted lift
            self.assertTrue(why, 'the 72427b7 lift must not activate the rebound Path A')
            self.assertTrue(A.dc1_activation(os.path.join(REAL, 'approved')))


@unittest.skipUnless(os.path.isdir(os.path.join(REAL, 'registry', 'f02-mta1')), 'needs the sealed lane ledgers (read-only)')
class LegacyBudgets(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix='f02rb-')
        self.s = os.path.join(self.tmp, 'store')
        shutil.copytree(os.path.join(REAL, 'registry'), os.path.join(self.s, 'registry'))
        os.makedirs(os.path.join(self.s, 'approved'))
        shutil.copy(os.path.join(REAL, 'approved', 'LIFT-F02-MTA-1.json'), os.path.join(self.s, 'approved'))
        self.ap = os.path.join(self.s, 'approved')
        self.before = {p: catalog._sha_file(p) for p in glob.glob(os.path.join(self.s, 'registry', '**', '*.json'), recursive=True)}

    def tearDown(self):
        for root, dirs, files in os.walk(self.tmp):
            for n in dirs + files:
                os.chmod(os.path.join(root, n), 0o700)
        shutil.rmtree(self.tmp)

    def test_historical_72427b7_records_stay_intact_and_counted(self):
        launches, closes, why = L.ledger(self.s, 'A')
        self.assertEqual(why, [])
        self.assertEqual(sum(1 for r in launches if r['phase'] == 'ORDINARY'), 1)
        launches, closes, why = L.ledger(self.s, 'DC1')
        self.assertEqual((len(launches), why), (3, []))

    def test_F02_without_catalog_is_still_ORDINARY_limited(self):
        with mock.patch.object(L, 'activation', return_value=[]):   # as if the operator had re-adopted the lift
            self.assertEqual(L.catalog_route(self.s, 'A')['state'], 'NONE')
            phase, why = L.launch_problems(self.s, self.ap, UID, 'A')
            self.assertEqual(phase, 'ORDINARY')
            self.assertIn('the ORDINARY launch budget is used (1 of 1', ' '.join(why))
            self.assertIn('bootstrap-campaign authorization', ' '.join(why))   # the per-campaign auth file is still required
            with mock.patch.object(L, 'catalog_route', return_value={'state': 'REFUSED', 'problems': ['budget used']}):
                why = L.launch_problems(self.s, self.ap, UID, 'A')[1]
                self.assertIn('catalog F02: budget used', ' '.join(why))
                self.assertNotIn('ORDINARY launch budget is used', ' '.join(why), 'governed: the catalog refusal is the reason')
            with mock.patch.object(L, 'catalog_route', return_value=GOV):   # catalog budget replaces ORDINARY + its auth file
                self.assertEqual(L.launch_problems(self.s, self.ap, UID, 'A'), ('ORDINARY', []))
                os.makedirs(os.path.join(self.s, 'registry', 'f02-mta1', 'voids'), exist_ok=True)
                with mock.patch.object(L.base, 'voids', return_value=['VOID-1.json']):   # a void still refuses under the catalog
                    self.assertIn('re-imposed', ' '.join(L.launch_problems(self.s, self.ap, UID, 'A')[1]))
        # without the (re-)adoption nothing is offered, catalog or not
        with mock.patch.object(L, 'catalog_route', return_value=GOV):
            self.assertTrue(L.launch_problems(self.s, self.ap, UID, 'A')[1])

    def test_consumed_DC1_D2_launch_is_not_reactivated(self):
        self.assertEqual(L.catalog_route(self.s, 'DC1')['state'], 'NONE')
        why = L.dc1_launch_problems(self.s, self.ap)[1]
        self.assertIn('launch budget of this D-2 adoption is used (1 of 1)', ' '.join(why))
        with mock.patch.object(L, 'catalog_route', return_value=GOV):
            self.assertEqual(L.dc1_launch_problems(self.s, self.ap)[1], [])   # the catalog budget replaces only the D-2 count
            with mock.patch.object(L.base, 'voids', return_value=['VOID-1.json']):
                self.assertIn('re-imposed', ' '.join(L.dc1_launch_problems(self.s, self.ap)[1]))
        # the begin path still requires dc1_activation (the D-2 K rule): the old lift does not satisfy the rebound contract
        self.assertTrue(A.dc1_activation(self.ap))
        after = {p: catalog._sha_file(p) for p in glob.glob(os.path.join(self.s, 'registry', '**', '*.json'), recursive=True)}
        self.assertEqual(after, self.before, 'no lane / D-2 record was rewritten')


class CatalogSamples(unittest.TestCase):
    """The synthetic f38adc38 catalog store of test_v2_catalog, with F02 and DC-1v2 listed."""

    def setUp(self):
        self.c = tc.Catalog('test_cooldown_active')
        self.c.setUp()

    def tearDown(self):
        self.c.tearDown()

    def test_invalid_F02_and_DC1v2_launches_are_never_science_samples(self):
        self.c.authorize(scenarios={'F02': (2, 0), 'DC-1v2': (2, 0)})
        specs = {'F02': {'steps': [{'family': 'F02'}]},
                 'DC-1v2': {'steps': [{'family': 'F02'}, {'family': 'F01'}], 'executor_scenario': 'E4/v11'}}
        eps = {'F02': 'ep-00000000000000000031', 'DC-1v2': 'ep-00000000000000000032'}
        for k, spec in specs.items():
            r, why = catalog.go_problems(self.c.s, spec, {'cluster': {'uid': tc.UID}})
            self.assertEqual((r['state'], why), ('GOVERNED', []), k)
            catalog.record_use(self.c.s, r, self.c.plan(k, eps[k]), spec, {'cluster': {'uid': tc.UID}})
        sci = os.path.join(self.c.tmp, 'S.jsonl')
        with open(sci, 'w') as f:
            for k, ep in eps.items():
                f.write(json.dumps({'schema': catalog.EPISODE_SCIENCE['schema'], 'episode_id': ep, 'q1': {'verdict': 'INVALID'},
                                    'q2': {'verdict': 'REFUSE'}}) + '\n')
        per = catalog.usage(self.c.s, [sci])['authorizations'][0]['scenarios']
        self.assertEqual({k: (v['launches'], v['science_samples']) for k, v in per.items()}, {'F02': (1, 0), 'DC-1v2': (1, 0)})

    def test_cluster_mismatch_refuses_before_any_lane_launch_is_written(self):
        # review delta r1 item 5: the live cluster uid reaches the lane-level catalog check
        self.c.authorize(scenarios={'F02': (1, 0), 'DC-1v2': (1, 0)})
        ap = os.path.join(self.c.s, 'approved')
        self.assertEqual(L.catalog_route(self.c.s, 'A', tc.UID)['state'], 'GOVERNED')
        r = L.catalog_route(self.c.s, 'A', 'another-uid')
        self.assertEqual(r['state'], 'REFUSED')
        self.assertIn('is not the authorized', ' '.join(r['problems']))
        self.assertEqual(L.dc1_launch_problems(self.c.s, ap, tc.UID)[1], [])
        self.assertIn('is not the authorized', ' '.join(L.dc1_launch_problems(self.c.s, ap, 'another-uid')[1]))
        with mock.patch.object(L, 'activation', return_value=[]), \
                mock.patch.object(L, 'lane_status', return_value={'state': 'CLOSED', 'used': 5, 'problems': []}):
            why = L.launch_problems(self.c.s, ap, 'another-uid', 'A')[1]
            self.assertIn('catalog F02', ' '.join(why))
            self.assertIn('is not the authorized', ' '.join(why))
        pp = self.c.plan('dc1x', 'ep-00000000000000000041')
        plan = {'run_dir': os.path.dirname(pp), 'expected_episode': {'episode_id': 'ep-00000000000000000041', 'episode_seed': 1}}
        spec = {'steps': [{'family': 'F02'}, {'family': 'F01'}], 'executor_scenario': 'E4/v11'}
        with mock.patch.object(A, 'dc1_activation', return_value=[]), mock.patch.object(L, 'dc1_spec_problems', return_value=[]), \
                mock.patch.object(L, 'dc1_effective', return_value=({}, 'b', [])), \
                mock.patch.object(L, '_gate_hook_problems', return_value=[]):
            with self.assertRaisesRegex(L.LaneRunRefused, 'is not the authorized'):
                L.begin_dc1(self.c.s, ap, spec, plan, {'cluster': {'uid': 'another-uid'}})
        d = os.path.join(self.c.s, 'registry', 'f02-mta1', 'dc1v2', 'ledger')
        self.assertEqual([n for n in os.listdir(d) if n.startswith('LAUNCH-')] if os.path.isdir(d) else [], [])

    def test_DC1v2_token_binding_is_release_exact(self):
        self.c.authorize(scenarios={'DC-1v2': (1, 0)})
        acts = ['F-SERVICE-LATENCY', 'F-POD-CRASH']
        self.assertIsNone(catalog.token_problem(self.c.s, 'E4/v11', acts, F38, tc.UID))
        self.assertIn('does not bind', catalog.token_problem(self.c.s, 'E4/v11', acts, R72, tc.UID))
        self.assertIsNotNone(catalog.token_problem(self.c.s, 'E3/v10', acts, F38, tc.UID))   # wrong token for the pair


if __name__ == '__main__':
    unittest.main()
