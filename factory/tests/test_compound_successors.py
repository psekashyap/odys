"""Versioned compound successors (IC-2v2 E3/v10, DC-2v2 E4/v11, QW-1v2 E4/v11), offline (SYNTHETIC fixtures, no cluster).

The successors run under the exact executor tokens E3/v10 and E4/v11, which the build of this checkout implements; they are
offered and launched on it with no release binding. The v1 entries keep their holds and their crediting and are not offered.
"""
import json
import os
import sys
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
from factory import common, executor_config as ec, factory_cli as fc, factory_episode as fe, family_inputs as fi  # noqa: E402
from factory import planner as pl  # noqa: E402
import test_factory_route as fr  # noqa: E402
import test_zero_friction as zf  # noqa: E402

REV = 'f' * 40   # SYNTHETIC build revision
V2 = {'IC-2v2': ('V2-IC-2:F03+F01/v2', 'E3/v10', 'V2-IC-2:F03+F01/v1'),
      'DC-2v2': ('V2-DC-2:F03>F01/v2', 'E4/v11', 'V2-DC-2:F03>F01/v1'),
      'QW-1v2': ('V2-QW-1:F07>F01/v2', 'E4/v11', 'V2-QW-1:F07>F01/v1')}


def members(comp, svc_a='svc-001', svc_b='svc-004'):
    a = ({'fact': zf.fact(svc_a, 'KAFKA_CONSUMER_SLOWDOWN', 'q0'), 'actuator': 'F-KAFKA-CONSUMER-SLOWDOWN', 'provider_kind': 'kafka',
          'params': {'partition': -1}, 'topic': 'queue-003'} if comp.startswith('QW') else
         {'fact': zf.fact(svc_a, 'SERVICE_ERROR'), 'actuator': 'F-ERROR-RATE', 'provider_kind': 'workload_control',
          'params': {'error_ppm': 500000}})
    return [a, {'fact': zf.fact(svc_b), 'actuator': 'F-POD-CRASH', 'provider_kind': 'kubernetes', 'params': {'pod_count': 1}}]


def selection(comp, key=None, **kw):
    m = members(comp, **kw)
    return {'family': comp, 'campaign_id': pl.campaign_id('5e5e0005-18fa', comp), 'key': key or comp.lower() + '.1', 'seed': 9,
            'service_count': 16, 'world_bundle_sha256': 'a' * 64,
            'choice': {'members': m, 'compound': dict(pl.COMPOUNDS[comp], key=comp), 'fact': m[0]['fact']}}


class Identities(zf.Base):
    def test_successors_are_distinct_versioned_entries_and_v1_is_untouched(self):
        for k, (cid, tok, sup) in V2.items():
            c = pl.COMPOUNDS[k]
            self.assertEqual((c['id'], c['scenario'], c['supersedes']), (cid, tok, sup))
            self.assertEqual(c['members'][1], 'F01', 'both tokens require the F01 member second')
            self.assertNotIn('contract_hold', c)
        self.assertEqual(pl.COMPOUNDS['IC-2']['id'], 'V2-IC-2:F03+F01/v1')
        self.assertEqual(pl.COMPOUNDS['DC-2']['id'], 'V2-DC-2:F03>F01/v1')
        self.assertEqual(pl.COMPOUNDS['QW-1']['id'], 'V2-QW-1:F07>F01/v1')
        self.assertEqual(pl.COMPOUNDS['IC-1']['id'], 'V2-IC-1:F03+F06/v1')
        for k in ('IC-2', 'DC-2'):
            self.assertIn('RELEASE_CHANGE_REQUIRED', pl.COMPOUNDS[k]['contract_hold'], 'the v1 holds stay')
            self.assertEqual(pl.COMPOUNDS[k]['scenario'], k == 'IC-2' and 'E3' or 'E4')
        self.assertEqual(fi.VERSIONED_SCENARIOS, {
            'E3/v10': {'base': 'E3', 'second_actuator': 'F-POD-CRASH', 'min_max_run_s': 1560},
            'E4/v11': {'base': 'E4', 'second_actuator': 'F-POD-CRASH', 'min_max_run_s': 1680}})
        self.assertFalse(hasattr(fi, 'RELEASE_SCENARIO_TOKENS'), 'no release list: the build of this checkout implements both')
        for k in V2:
            self.assertIn(k, fc.COMPOUND_PREFERENCE)

    def test_candidate_key_lists_are_distinct_pre_registered_lists(self):
        for k, v1 in (('IC-2v2', 'IC-2'), ('DC-2v2', 'DC-2'), ('QW-1v2', 'QW-1')):
            cid, c2 = pl.candidate_seeds('5e5e0005-18fa', k, set(), n=64)
            _, c1 = pl.candidate_seeds('5e5e0005-18fa', v1, set(), n=64)
            self.assertEqual(cid, 'odys-factory/5e5e0005/' + k)
            self.assertTrue(all(key.startswith(k.lower() + '.') for key, _ in c2))
            self.assertFalse({s for _, s in c1} & {s for _, s in c2}, 'v2 seeds are not the v1 list')
        consumed = {pl.candidate_seeds('5e5e0005-18fa', 'DC-2v2', set(), n=1)[1][0][1]}
        self.assertEqual(pl.candidate_seeds('5e5e0005-18fa', 'DC-2v2', consumed, n=1)[1][0][0], 'dc-2v2.2', 'a consumed seed is skipped')


class Offer(zf.Base):
    def test_successors_are_offered_on_the_build_of_this_checkout(self):
        for k in V2:
            self.assertIsNone(pl.offer_problem(k, self.store), k)
            self.assertIsNone(pl.offer_problem(k, self.store, {'revision': REV}), k)
        # the v1 entries stay registered for their sealed evidence but are not offered, and their holds stay
        for k in ('IC-2', 'DC-2'):
            self.assertIn('is not offered (superseded', pl.offer_problem(k, self.store))
            self.assertIn('RELEASE_CHANGE_REQUIRED', pl.COMPOUNDS[k]['contract_hold'])


class Inputs(zf.Base):
    def test_inputs_carry_the_exact_token_and_identity(self):
        for k, (cid, tok, sup) in V2.items():
            with self.subTest(k):
                out = pl.write_inputs(selection(k), {'regime': 'small_sparse', 'seed': 0}, self.e, os.path.join(self.root, 'in-' + k))
                spec, tg = common.read_json(out['spec']), common.read_json(out['targets'])
                self.assertEqual((out['scenario'], out['scenario_identity'], out['executor_scenario']), (tok, cid, tok))
                self.assertEqual((spec['scenario_identity'], spec['executor_scenario'], spec['non_comparable_with']), (cid, tok, [sup]))
                acts = [m['actuator'] for m in members(k)]
                self.assertEqual(fe.spec_route(spec, tg), (tok, acts))
                self.assertEqual(fe.spec_route(spec, tg, tok), (tok, acts))
                if tok == 'E4/v11':
                    self.assertEqual([s['duration_s'] for s in spec['steps']], [360, 180], 'the v4 E4 schedule (v11 keeps it)')
                    self.assertEqual(spec['steps'][1]['start'], {'after': {'step': 'a', 'edge': 'start', 'delay_s': 120}})
                else:
                    self.assertEqual(spec['steps'][1]['start'], {'at_s': 120}, 'the E3 schedule (v10 keeps it)')
                self.assertEqual(fc.scenario_identity({'experiment_id': spec['experiment_id'], 'steps': spec['steps']}), k)
        # the v1 inputs are byte-identical in what they bind: no token, no identity, bare shape
        v1 = pl.write_inputs(selection('DC-2'), {'regime': 'small_sparse', 'seed': 0}, self.e, os.path.join(self.root, 'in-v1'))
        s1 = common.read_json(v1['spec'])
        self.assertEqual(v1['scenario'], 'E4')
        self.assertNotIn('executor_scenario', s1)
        self.assertNotIn('scenario_identity', s1)

    def test_one_service_causal_chain_gets_one_target_per_member(self):
        out = pl.write_inputs(selection('QW-1v2', svc_b='svc-001'), {'regime': 'small_sparse', 'seed': 0}, self.e,
                              os.path.join(self.root, 'in-qw'))
        tg = common.read_json(out['targets'])
        f = tg['episode']['faults']
        self.assertEqual((f['F-KAFKA-CONSUMER-SLOWDOWN']['ref'], f['F-POD-CRASH']['ref']), ('target/svc-001', 'target/svc-001/b'))
        self.assertEqual((tg['targets']['target/svc-001']['kind'], tg['targets']['target/svc-001']['slot']), ('kafka', 'q0'))
        self.assertEqual(tg['targets']['target/svc-001/b']['kind'], 'kubernetes')

    def test_spec_route_binds_the_token(self):
        out = pl.write_inputs(selection('IC-2v2'), {'regime': 'small_sparse', 'seed': 0}, self.e, os.path.join(self.root, 'in'))
        spec, tg = common.read_json(out['spec']), common.read_json(out['targets'])
        for bad in ('E3', 'E4/v11', 'E4'):
            with self.assertRaises(fe.FactoryEpisodeRefused):
                fe.spec_route(spec, tg, bad)
        for tok in ('E4/v11', 'E3/v9', 'E3/v7'):
            with self.assertRaises(fe.FactoryEpisodeRefused):
                fe.spec_route(dict(spec, executor_scenario=tok), tg)
        bare = {k: v for k, v in spec.items() if k != 'executor_scenario'}
        self.assertEqual(fe.spec_route(bare, tg)[0], 'E3')
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'executor scenario'):
            fe.spec_route(bare, tg, 'E3/v10')   # a caller cannot upgrade a spec that does not name the token
        one = dict(spec, steps=spec['steps'][:1])
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'one-step'):
            fe.spec_route(one, tg)

    def test_executor_options_are_refused_for_versioned_scenarios(self):
        for tok in ('E3/v10', 'E4/v11'):
            with self.assertRaisesRegex(ec.ExecutorConfigError, 'takes no experiment options'):
                ec.build({'contract_id': 'c', 'scientific_sha256': 'x'}, {'schema': ec.PLAN_SCHEMA, 'scenario': tok,
                                                                          'front_door_peak_milli_rps': 1, 'timing': {},
                                                                          'phase_policy': {}}, produced_at='2026-11-12T00:00:00Z')


class Launch(zf.Base):
    def launch(self, tok, rev, acts=('F-ERROR-RATE', 'F-POD-CRASH'), max_run=3599, name='run'):
        tp = os.path.join(self.root, name + '-targets.json')
        with open(tp, 'w') as f:
            json.dump({'episode': {'faults': {a: {'params': {'p': 1}} for a in acts}}, 'targets': {}}, f)
        pol = json.loads(json.dumps(self.policy))
        with mock.patch.object(fi.safety_policy, 'effective_limits', lambda p: {'limits': {'wallclock.episode_max_s': max_run}}):
            return fi.factory_episode_launch(os.path.join(self.root, name), {'source': {'revision': rev},
                                             'binaries': {'arena-gate': {'sha256': 'e' * 64}}}, pol, list(acts), tok, 'ep-x', 9, tp,
                                             'a' * 64, 'uid-1', 'kind-x', 'http://127.0.0.1:9')

    def test_the_build_launches_the_exact_token_within_the_bounds(self):
        inp = self.launch('E3/v10', REV, name='a')
        self.assertEqual(inp['experiment']['argv'][1:3], ['factory-run', 'E3/v10'])
        self.assertEqual(self.launch('E4/v11', REV, max_run=1680, name='b')['experiment']['env']['ARENA_FACTORY_MAX_RUN_S'], '1680')
        with self.assertRaisesRegex(fi.FamilyInputsRefused, 'at least 1680 s'):
            self.launch('E4/v11', REV, max_run=1679, name='c')
        with self.assertRaisesRegex(fi.FamilyInputsRefused, 'at least 1560 s'):
            self.launch('E3/v10', REV, max_run=1559, name='d')
        with self.assertRaisesRegex(fi.FamilyInputsRefused, 'F-POD-CRASH second'):
            self.launch('E3/v10', REV, acts=('F-POD-CRASH', 'F-ERROR-RATE'), name='e')
        with self.assertRaisesRegex(fi.FamilyInputsRefused, 'FACTORY offers'):
            self.launch('E4/v9', REV, name='f')


class PreparedPlan(fr.FactoryRoute):
    """The shared preparation path (fe.prepare -> launch_prep) on a v2 compound spec."""
    _targets = fr.K_SpecBindingCompoundsProviders._targets
    _compound_spec = fr.K_SpecBindingCompoundsProviders._compound_spec

    def test_prepare_stages_the_token_on_the_build(self):
        steps = [fr.step('a', 'F03', 'svc-001', {'error_ppm': 500000}),
                 fr.step('b', 'F01', 'svc-002', {'pod_count': 1}, start={'at_s': 120})]
        spec = dict(self._compound_spec(steps), executor_scenario='E3/v10', scenario_identity='V2-IC-2:F03+F01/v2')
        tp = self._targets('ic2v2', {'F-ERROR-RATE': {'ref': 'workload/svc-001', 'service': 'svc-001', 'params': {'error_ppm': 500000}},
                                     'F-POD-CRASH': {'ref': 'kubernetes/svc-002', 'service': 'svc-002', 'params': {'pod_count': 1}}})
        _, plan = self.factory_plan('v2b', spec=spec, targets_path=tp, bad_deploy_allow=None, scenario='E3/v10')
        self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
        self.assertEqual(plan['guard_first']['original_experiment_argv'][1:],
                         ['factory-run', 'E3/v10', fr.EP, str(fr.SEED), 'F-ERROR-RATE', 'F-POD-CRASH'])


class Crediting(zf.Base):
    lifecycle = zf.FamilyStatus.lifecycle

    def test_v2_runs_are_credited_only_to_their_exact_versioned_identity(self):
        two = [{'family': 'F03'}, {'family': 'F01'}]
        self.lifecycle('ep-ic2v2', 'F03', steps=two, experiment_id='odys-factory-5e5e0005-ic-2v2-ic-2v2-100086')
        self.lifecycle('ep-dc2v2', 'F03', steps=two, experiment_id='odys-factory-5e5e0005-dc-2v2-dc-2v2-1')
        self.lifecycle('ep-dc2v1', 'F03', steps=two, recovery='NOT_RECOVERED', experiment_id='odys-factory-5e5e0005-dc-2-dc-2-1')
        st = fc.family_status(self.store, tuple(fc.family_status.__defaults__[0]) + ('IC-2', 'DC-2'))
        # a v2 recovery is credited only through the compound-recovery v1 evaluator's PASS AND the operator's adoption
        # (test_compound_recovery.py); these SYNTHETIC records carry no sealed executor evidence: not credited
        self.assertEqual(st['IC-2v2']['live_episodes'], [])
        self.assertEqual(st['DC-2v2']['live_episodes'], [])
        self.assertEqual(st['IC-2v2']['manifestation_only_episodes'], ['ep-ic2v2'])
        self.assertEqual(st['DC-2v2']['manifestation_only_episodes'], ['ep-dc2v2'])
        self.assertEqual(st['DC-2v2']['compound_recovery']['episodes']['ep-dc2v2']['verdict'], 'INCONCLUSIVE')
        self.assertEqual(st['DC-2v2']['scenario_id'], 'V2-DC-2:F03>F01/v2')
        self.assertEqual((st['IC-2']['live_episodes'], st['DC-2']['live_episodes']), ([], []), 'v2 never credits v1')
        self.assertEqual(st['DC-2']['manifestation_only_episodes'], ['ep-dc2v1'], 'DC-2 v1 evidence stays v1, never re-credited')
        self.assertNotIn('ep-dc2v1', st['DC-2v2']['live_episodes'] + st['DC-2v2']['manifestation_only_episodes'])
        self.assertEqual(st['QW-1v2']['live_episodes'], [])

class OnlyArgumentKeepsTheVersionedKey(unittest.TestCase):
    """2026-11-12 install check: `--only IC-2v2` was upper-cased to IC-2V2 and refused as "not a scenario of the suite"."""

    def test_only_maps_case_insensitively_to_the_exact_key(self):
        from factory import planner as pl
        for typed, key in (('IC-2v2', 'IC-2v2'), ('ic-2v2', 'IC-2v2'), ('IC-2V2', 'IC-2v2'), ('dc-2v2', 'DC-2v2'),
                           ('QW-1V2', 'QW-1v2'), ('ic-1', 'IC-1'), ('f01', 'F01')):
            self.assertEqual(pl.compound_key(typed), key)

    def test_the_cli_uses_the_exact_key_for_only(self):
        import inspect
        from factory import factory_cli
        src = inspect.getsource(factory_cli.main)
        self.assertIn('planner.compound_key(a.family)', src)
        self.assertNotIn('only=a.only.upper() if a.only else None', src)

class CausalChainF01EffectNeedsAnotherService(unittest.TestCase):
    """QW-1v2 ep-<withheld> (2026-11-12): F07 and F01 both on svc-009; the crash replaced the pod carrying the Kafka
    actuation (TARGET_REPLACED), the cause was never removed, INVALID_EPISODE. A causal chain with an F01 effect must not
    put the effect on the cause's own service."""

    def test_same_service_f01_effect_is_refused(self):
        from factory import planner as pl
        # svc-009 is also called over HTTP, so it keeps calling svc-010 while its consumption is paused
        # (planner.effect_observability_problem; test_planner_effect_observability)
        rec = {'amplification': {'traffic_entries': ['svc-001'], 'world_edges': [{'from': 'svc-009', 'to': 'svc-010'}],
                                 'calls': [{'caller': 'svc-001', 'target': 'svc-009'}, {'caller': 'svc-009', 'target': 'svc-010'}],
                                 'slot_queues': {'svc-009': {'q0': 'queue-001'}}}}
        orig = pl._reach
        pl._reach = lambda r: ({'svc-009': {'svc-010'}, 'svc-010': set()}, {'svc-009': {'svc-010'}, 'svc-010': set()})
        try:
            for k in ('QW-1v2', 'QW-1', 'DC-2v2'):
                why = pl.relation_problem(k, {'service': 'svc-009'}, {'service': 'svc-009'}, rec)
                self.assertIsNotNone(why, k)
            self.assertIn('TARGET_REPLACED', pl.relation_problem('QW-1v2', {'service': 'svc-009'}, {'service': 'svc-009'}, rec))
            self.assertIsNone(pl.relation_problem('QW-1v2', {'service': 'svc-009', 'slot': 'q0'}, {'service': 'svc-010'}, rec),
                              'a direct callee stays eligible')
        finally:
            pl._reach = orig


if __name__ == '__main__':
    unittest.main()
