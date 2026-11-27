"""F02 Path B: the versioned diagnostic contract V2-F02:E2v8/v1 (rules/f02_path_b.py, PROPOSED and inert). Offline, stdlib
unittest; writes only under temporary directories; reads the pinned arena source read-only.

  cd ops/factory && python3 -B v2/tests/test_v2_f02_path_b.py
"""
import hashlib
import json
import os
import struct
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
FACTORY = os.path.dirname(os.path.dirname(HERE))
REPO = os.path.dirname(os.path.dirname(FACTORY))
sys.path.insert(0, HERE)
sys.path.insert(0, FACTORY)

from v2 import common, executor_config as ec, factory_cli as fc, family_inputs as fi, handoff_check as hcheck, planner as pl  # noqa: E402
from v2.rules import f02_bootstrap as B, f02_mta1 as F02, f02_path_b as P, lift  # noqa: E402
from v2.tools import evidence_regression as er  # noqa: E402
import test_v2_zero_friction as zf  # noqa: E402

ARENA = os.path.join(REPO, 'arena')
FLOOR = {'amplification': 6.43, 'stress': 1.25, 'ceiling_rps': 300.0}


def put(path, text):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, 'w') as f:
        f.write(text)
    return path


def adopt(d, path_b=True, bootstrap=True, decision_lines=None, review_names=True, condition=None):
    """An operator-side adoption in a scratch store d (d/approved), as the lift package asks the operator to do."""
    lines = decision_lines if decision_lines is not None else ([B.DECISION_LINE] if bootstrap else []) + ([P.DECISION_LINE] if path_b else [])
    dossier = put(d + '/in/DOSSIER.md', '# test dossier\n')
    decision = put(d + '/in/DECISION.md', 'COMMAND CENTER - F02 (test decision)\n%s\n' % '\n'.join(lines))
    conds = ([B.condition()] if bootstrap else []) + ([condition or P.condition()] if path_b else [])
    dr = lift.draft(F02.LIFT_ID, 'F02', F02.RULE_ID, F02.RULE_SHA256, os.path.abspath(F02.__file__), dossier, decision, conditions=conds)
    review = put(d + '/in/REVIEW.md', 'VERDICT: NO BLOCKER\ndraft %s\ndossier %s\nrule %s\namendment %s\n%s\n' % (
        dr['content_sha256'], dr['dossier']['sha256'], F02.RULE_SHA256, B.RULE_SHA256, ('path-b ' + P.CONTRACT_SHA256) if review_names else ''))
    return lift.adopt(dr, review, d + '/approved')


class TestContract(unittest.TestCase):
    def test_contract_values(self):
        c = P.CONTRACT
        self.assertEqual(P.CONTRACT_SHA256, common.sha256_obj(c))
        self.assertEqual((c['scenario_identity'], c['non_comparable_with']), ('V2-F02:E2v8/v1', ['E2']))
        self.assertEqual(P.TIMING, {'observation_window_s': 720, 'baseline_s': 120, 'onset_s': 180, 'onset_jitter_s': 120, 'ttl_s': 240,
                                    'recovery_observation_s': 60, 'recovery_grace_s': 180})
        self.assertEqual(c['onset']['range_s'], [180, 300])
        self.assertEqual(c['params'], pl.FAMILIES['F02']['params'])
        self.assertEqual(P.DECISION_LINE, 'ADOPT-F02-PATH: B scenario_identity=V2-F02:E2v8/v1 contract_sha256=' + P.CONTRACT_SHA256)

    def test_one_canonical_options_file_through_executor_config(self):
        doc = P.options_for(dict(FLOOR, metric='internal_http_rps'))
        self.assertEqual(doc['schema'], 'arena.episodeharness.experiment-options.v2')
        self.assertEqual(doc['phase_policy'], dict(ec.DEFAULT_PHASE_POLICY, version='arena.phase-policy.v2'))
        self.assertEqual(doc['timing'], {'observation_window_s': 720, 'baseline_s': 120, 'faults': [{'onset_s': 180, 'ttl_s': 240}],
                                         'onset_jitter_s': 120, 'recovery_observation_s': 60, 'recovery_grace_s': 180})
        self.assertEqual(doc['pre_injection_screen'], dict(FLOOR, metric='internal_http_rps'))
        self.assertEqual(doc['targeted_load'], [])
        self.assertNotIn('discovery_lag_s', doc['phase_policy'], 'no unmeasured lag is declared')
        self.assertEqual(ec.budget(doc['timing'], doc['phase_policy'])['total_s'], 1875)
        with tempfile.TemporaryDirectory() as d:
            sha = ec.write_options(d + '/o.json', doc)
            with open(d + '/o.json', 'rb') as f:
                raw = f.read()
            self.assertEqual(raw, ec.encode(doc))
            self.assertEqual(sha, hashlib.sha256(raw).hexdigest())
            self.assertEqual(os.stat(d + '/o.json').st_mode & 0o777, 0o444)
            self.assertEqual(P.verify_options_file(d + '/o.json', sha), [])
            self.assertTrue(P.verify_options_file(d + '/o.json', '0' * 64))
            with self.assertRaises(FileExistsError):
                ec.write_options(d + '/o.json', doc)

    def test_missing_screen_and_screen_fields_are_refused_never_defaulted(self):
        with self.assertRaises(P.PathBRefused):
            P.options_for(None)
        for k in FLOOR:
            with self.assertRaises(P.PathBRefused):
                P.options_for({x: v for x, v in FLOOR.items() if x != k})
        with self.assertRaises(P.PathBRefused):
            P.options_for(dict(FLOOR, ceiling_rps=301.0))
        t = dict(ec.DEFAULT_PHASE_POLICY)
        timing = {'observation_window_s': 720, 'baseline_s': 120, 'faults': [{'onset_s': 180, 'ttl_s': 240}], 'onset_jitter_s': 120,
                  'recovery_observation_s': 60, 'recovery_grace_s': 180}
        with self.assertRaisesRegex(ec.ExecutorConfigError, 'discovery lag'):
            ec.f02_v8_options(timing, dict(t, discovery_lag_s=5, discovery_lag_provenance='MEASURED'), FLOOR)
        with self.assertRaisesRegex(ec.ExecutorConfigError, 'exactly one fault'):
            ec.f02_v8_options(dict(timing, faults=[]), t, FLOOR)
        with self.assertRaises(ec.ExecutorConfigError):
            ec.f02_v8_options(dict(timing, faults=[{'onset_s': 179, 'ttl_s': 240}]), t, FLOOR)   # onset >= baseline + 60
        low = P.options_for(dict(FLOOR, amplification=6.43))
        low['pre_injection_screen']['amplification'] = 2.0
        self.assertTrue(any('below the rule floor' in x for x in P.options_problems(low)))

    def test_onset_is_the_release_draw(self):
        for ep, seed in (('ep-0000000000000000f201', 8980238664066100059), ('ep-x', 1)):
            h = hashlib.sha256(('arena.episodeharness.onset.v1\x00%s\x00%d' % (ep, seed)).encode()).digest()
            self.assertEqual(P.onset_s(ep, seed), 180 + struct.unpack('>Q', h[:8])[0] % 121)
            self.assertTrue(180 <= P.onset_s(ep, seed) <= 300)


class TestActivation(unittest.TestCase):
    def test_inert_without_each_condition(self):
        with tempfile.TemporaryDirectory() as d:
            self.assertIn('no adoption record', P.activation(d + '/approved')[0])
        with tempfile.TemporaryDirectory() as d:
            adopt(d, path_b=False)
            self.assertIn('did not adopt Path B', P.activation(d + '/approved')[0])
        with tempfile.TemporaryDirectory() as d:
            adopt(d, decision_lines=[B.DECISION_LINE, 'ADOPT-F02-PATH: A'])
            self.assertTrue(any('exact line' in x for x in P.activation(d + '/approved')))
        with tempfile.TemporaryDirectory() as d:
            adopt(d, review_names=False)
            self.assertTrue(any('review does not name' in x for x in P.activation(d + '/approved')))
        with tempfile.TemporaryDirectory() as d:
            adopt(d, condition=dict(P.condition(), contract_sha256='0' * 64))
            self.assertTrue(any('new review and decision' in x for x in P.activation(d + '/approved')))
        with tempfile.TemporaryDirectory() as d:
            adopt(d)
            self.assertEqual(P.activation(d + '/approved'), [])
            other = put(d + '/edited.py', '# edited\n')
            self.assertTrue(any('options_compiler' in x for x in P.activation(d + '/approved', compiler_path=other)))
            self.assertTrue(any('module' in x for x in P.activation(d + '/approved', module_path=other)))
            s, basis, why = P.effective(d, d + '/approved')
            self.assertEqual(why, [])
            self.assertEqual({k: s[k] for k in FLOOR}, FLOOR)
            self.assertIn('BOOTSTRAP 1/5', basis)

    def test_path_b_without_the_bootstrap_lane_has_no_screen(self):
        with tempfile.TemporaryDirectory() as d:
            adopt(d, bootstrap=False)
            self.assertEqual(P.activation(d + '/approved'), [])
            _, _, why = P.effective(d, d + '/approved')
            self.assertTrue(why and 'screen is unavailable' in why[0], why)
            self.assertIn('is held', pl.offer_problem('F02', store_root=d))


class TestPlanner(unittest.TestCase):
    def test_parity_refusal_stands_unless_path_b_is_adopted(self):
        with tempfile.TemporaryDirectory() as d:
            adopt(d, path_b=False)
            hp = pl.hold_problems('F02', d)
            self.assertTrue(any('RELEASE_CHANGE_REQUIRED' in x for x in hp), hp)
        with tempfile.TemporaryDirectory() as d:
            adopt(d)
            self.assertEqual(pl.hold_problems('F02', d), [])
            self.assertIsNone(pl.offer_problem('F02', store_root=d))
            os.chmod(d + '/in/DECISION.md', 0o644)
            put(d + '/in/DECISION.md', 'changed\n')
            self.assertIn('is held', pl.offer_problem('F02', store_root=d), 'an edited decision re-imposes the hold')

    def test_f02_is_planned_under_its_own_identity(self):
        self.assertEqual(pl.key_family('F02'), 'F02V8')
        self.assertEqual(pl.key_family('F01'), 'F01')
        cid, c = pl.candidate_seeds('5e5e0005-0000', pl.key_family('F02'), set(), n=1)
        eid = pl.experiment_id(cid, c[0][0])
        self.assertEqual(eid, 'odys-factory-5e5e0005-f02v8-f02v8-1')
        self.assertEqual(P.identity_of_experiment_id(eid), 'V2-F02:E2v8/v1')
        self.assertEqual(fc.scenario_identity({'experiment_id': eid, 'steps': [{'family': 'F02'}]}), 'V2-F02:E2v8/v1')
        self.assertIsNone(P.identity_of_experiment_id('odys-factory-5e5e0005-f02-f02-1'))
        self.assertEqual(pl.scenario_identity('F02'), {'scenario_identity': 'V2-F02:E2v8/v1', 'non_comparable_with': ['E2']})
        self.assertEqual(pl.scenario_identity('F03'), {})


class TestJudge(zf.Base):
    def setUp(self):
        super().setUp()
        self.calibrate()

    def judge(self, rec):
        return pl.judge_candidate('F02', rec, self.policy, self.store, zf.host(60.0), accept_balloon_risk=True)

    def test_v8_front_door_is_projected_conservatively(self):
        f = [zf.fact('svc-003', 'LATENCY_DEGRADATION', expected_rps=0.5)]
        ok, why, ch = self.judge(zf.world(1, facts=f, rps=1800, episode_milli=1000, http_per_request=20.0))
        self.assertTrue(ok, why)
        self.assertEqual(ch['front_door_rps'], 1.8, 'the v8 load-profile rate is above the executed projection: judged at 1.8')
        x = ch['executor_contract']
        self.assertEqual((x['scenario_identity'], x['scenario_version'], x['front_door']['v8_rps'], x['front_door']['judged_rps']),
                         ('V2-F02:E2v8/v1', 8, 1.8, 1.8))
        self.assertEqual((x['onset_range_s'], x['ttl_s'], x['phase_policy']['version']), ([180, 300], 240, 'arena.phase-policy.v2'))
        ok, why, ch = self.judge(zf.world(2, facts=f, rps=400, episode_milli=1000))
        self.assertTrue(ok, why)
        self.assertEqual((ch['front_door_rps'], ch['executor_contract']['front_door']['v8_rps']), (1.0, 0.4), 'max of both rates')
        ok, why, _ = self.judge(zf.world(3, facts=f, rps=3500, episode_milli=1000))
        self.assertFalse(ok)
        self.assertIn('exceeds the release bound 3.0 rps', why)
        ok, why, _ = self.judge(zf.world(4, facts=f, eligible='INELIGIBLE'))
        self.assertFalse(ok)
        ok, _, ch = pl.judge_candidate('F03', zf.world(5, facts=[zf.fact('svc-003', 'SERVICE_ERROR')]), self.policy, self.store,
                                       zf.host(60.0), accept_balloon_risk=True)
        self.assertIsNone(ch['executor_contract'], 'other families are unchanged')


class TestWiring(zf.Base):
    lifecycle = zf.FamilyStatus.lifecycle

    def sel(self):
        return {'schema': pl.SCHEMA, 'family': 'F02', 'campaign_id': 'odys-factory/5e5e0005/F02V8', 'key': 'f02v8.5', 'seed': 77,
                'world_bundle_sha256': 'a' * 64, 'service_count': 16, 'preview_only': False, 'held_by': None,
                'choice': {'fact': {'service': 'svc-001', 'slot': ''}, 'actuator': 'F-SERVICE-LATENCY', 'provider_kind': 'workload_control',
                           'params': {'latency_ms': 100}, 'services': 16}}

    def env(self):
        return {'cluster': {'uid': '5e5e0005-x'}, 'context': 'kind-x', 'content_sha256': 'e' * 64}

    def test_inputs_need_the_adoption_and_pin_the_options(self):
        block = {'regime': 'small_sparse', 'seed': 0, 'load_profile': 'HEALTHY_LOW'}
        with self.assertRaisesRegex(pl.PlannerRefused, 'Path B'):
            pl.write_inputs(self.sel(), block, self.env(), os.path.join(self.root, 'in0'), store_root=self.store)
        self.assertFalse(os.path.exists(os.path.join(self.root, 'in0')))
        adopt(self.store)
        out = pl.write_inputs(self.sel(), block, self.env(), os.path.join(self.root, 'in1'), store_root=self.store)
        self.assertEqual(out['experiment_options'], os.path.join(self.root, 'in1', 'experiment-options.json'))
        self.assertEqual(out['experiment_options_sha256'], common.sha256_file(out['experiment_options']))
        self.assertEqual(P.verify_options_file(out['experiment_options'], out['experiment_options_sha256']), [])
        self.assertEqual((out['scenario_identity'], out['non_comparable_with']), ('V2-F02:E2v8/v1', ['E2']))
        spec = common.read_json(out['spec'])
        self.assertEqual((spec['scenario_identity'], spec['experiment_id']), ('V2-F02:E2v8/v1', 'odys-factory-5e5e0005-f02v8-f02v8-5'))
        self.assertIn('BOOTSTRAP 1/5', out['screen_basis'])

    def test_family_inputs_refuse_a_wrong_pin(self):
        t = put(os.path.join(self.root, 't.json'), json.dumps({'episode': {'faults': {'F-SERVICE-LATENCY': {
            'ref': 'w/svc-001', 'service': 'svc-001', 'params': {'latency_ms': 100}}}}}))
        o = put(os.path.join(self.root, 'o.json'), '{}')
        cand = {'binaries': {'arena-gate': {'sha256': 'b' * 64}}, 'source': {'revision': 'c' * 40}}
        kw = dict(run_dir=os.path.join(self.root, 'r'), candidate=cand, policy=self.policy, actuators=['F-SERVICE-LATENCY'], scenario='E2',
                  episode_id='ep-a', episode_seed=1, targets_path=t, expected_world_bundle_sha256='d' * 64, cluster_uid='u',
                  kube_context='c', prometheus_url='http://x', experiment_options=o)
        with self.assertRaisesRegex(fi.FamilyInputsRefused, 'pinned'):
            fi.factory_episode_launch(experiment_options_sha256='0' * 64, **kw)
        out = fi.factory_episode_launch(experiment_options_sha256=common.sha256_file(o), **kw)
        self.assertEqual(out['experiment']['env']['ARENA_V2_EXPERIMENT_OPTIONS_SHA256'], common.sha256_file(o))

    def test_v8_runs_are_never_credited_as_ordinary_f02(self):
        self.lifecycle('ep-v8', 'F02', experiment_id='odys-factory-5e5e0005-f02v8-f02v8-1')
        st = fc.family_status(self.store)
        self.assertEqual(st['F02']['live_episodes'], [])
        self.assertEqual(st['F02']['diagnostic_contract'], {'scenario_identity': 'V2-F02:E2v8/v1', 'non_comparable_with': ['E2'],
                                                            'episodes': ['ep-v8'], 'credited_as_e2': False})
        rows = [{'episode_id': 'ep-v8', 'scenario': 'V2-F02:E2v8/v1', 'cleanup': 'CLEAN', 'execution': 'VALID_EPISODE', 'effect': 'OBSERVED',
                 'recovery': 'RECOVERED', 'guard': 'X', 'seal_ok': True, 'archive_ok': True, 'sealed': True, 'archive_present': True,
                 'dataset': None, 'seed': 1, 'provenance': {}}]
        bad = er.check(rows, {'F02': {'live_episodes': ['ep-v8'], 'manifestation_only_episodes': []}})
        self.assertTrue(any(b.startswith('I6 ep-v8') for b in bad), bad)

    def test_handoff_export_carries_the_options_bytes(self):
        rd = os.path.join(self.root, 'run')
        o = put(os.path.join(rd, 'staged', 'experiment-options.json'), '{"x":1}')
        os.makedirs(os.path.join(rd, 'config'))
        t = put(os.path.join(rd, 'staged', 'targets.json'), '{}')
        common.write_once(os.path.join(rd, 'config', 'RUNNER.json'), {'experiment_env': {
            'ARENA_QUALIFY_TARGETS': t, 'ARENA_V2_EXPERIMENT_OPTIONS': o, 'ARENA_V2_EXPERIMENT_OPTIONS_SHA256': 'abc'}})
        common.write_once(os.path.join(rd, 'config', 'BARRIER.json'), {'experiment_argv': [
            '/x/bin/arena-gate', 'factory-run', 'E2', 'ep-a', '1', 'F-SERVICE-LATENCY']})
        fx = os.path.join(self.root, 'fx', 'f02')
        hcheck.export_fixture(rd, fx)
        L = common.read_json(os.path.join(fx, 'launch.json'))
        self.assertEqual(L['env']['ARENA_V2_EXPERIMENT_OPTIONS'], '/fixtures/f02/experiment-options.json')
        self.assertEqual(L['env']['ARENA_V2_EXPERIMENT_OPTIONS_SHA256'], 'abc', 'the pin is unchanged')
        self.assertEqual((L['expect'], L['expect_error']), ('REFUSED_FACTORY_RUN', hcheck.HARNESS_TIMEOUT_REFUSAL),
                         'the 1-minute test harness refuses any optioned run; the production replay decides')
        self.assertEqual((L['production_expect'], L['production_expect_error']), ('ADMITTED', ''))
        self.assertEqual(common.read_text(os.path.join(fx, 'experiment-options.json')), '{"x":1}')


@unittest.skipUnless(os.path.isdir(os.path.join(ARENA, 'internal', 'episodeharness')), 'arena source not present')
class TestReleaseV8Facts(unittest.TestCase):
    """The release facts the contract and the planner projection rest on (read-only source text, release c4328fd)."""

    def src(self, rel):
        return common.read_text(os.path.join(ARENA, rel))

    def test_v8_front_door_onset_and_policy(self):
        exp = self.src('internal/episodeharness/experiment_v2.go')
        self.assertIn('const ExperimentVersion = 8', exp)
        self.assertIn('ExperimentPhasePolicyVersion = "arena.phase-policy.v2"', exp)
        self.assertIn('case planPeakRPS(p.Traffic) > IndependentCompoundIngressCeilingRPS:', exp)
        self.assertIn('RecoveryDiscoveryLag = 2 * time.Second', exp)
        self.assertIn('const IndependentCompoundIngressCeilingRPS = 3.0', self.src('internal/episodeharness/compound_e3_traffic.go'))
        on = self.src('internal/episodeharness/onset.go')
        self.assertIn('return 0, j, j > 0', on)
        self.assertIn('onsetDomain = "arena.episodeharness.onset.v1"', on)
        self.assertIn('return int64(binary.BigEndian.Uint64(sum[:8]) % uint64(steps))', on)
        self.assertIn('onsetDomain + "\\x00" + in.EpisodeID + "\\x00" + strconv.FormatInt(in.EpisodeSeed, 10)', on)
        lp = self.src('internal/worldgen/load_profile.go')
        self.assertIn('LoadProfileHealthyLow:           {shape: trafficShapeSteady, permille: lowPermille},', lp)
        self.assertIn('p = trafficprofile.Profile{Kind: kind, BaseRPS: base}', lp)
        self.assertIn('base := arrival.MilliRPS(r.TargetMilliRPS).RPS()', lp)
        self.assertIn('spec.LoadProfileTraffic = true', self.src('internal/fault/live/episode.go'))
        fr = self.src('cmd/arena-gate/factoryrun.go')
        self.assertIn('needsScreen := slices.Contains(faultIDs, actuator.ActuatorServiceLatency)', fr)
        self.assertIn('F02 needs the pre-injection screen in its sealed options; none declared', fr)


if __name__ == '__main__':
    unittest.main()
