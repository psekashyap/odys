"""Tests for tools/world_search.py pure functions (stdlib unittest; synthetic judgments, no binaries, no cluster).

  nice -n 19 python3 -I -B ops/factory/v2/tests/test_v2_world_search.py
"""
import importlib.util
import math
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
_spec = importlib.util.spec_from_file_location('world_search', os.path.join(os.path.dirname(HERE), 'tools', 'world_search.py'))
ws = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(ws)


def judgment():
    """front -> a -> b (redis ds-1); front -> c (minio ds-2); a publishes queue q1 consumed by w."""
    t = lambda fam, svc, rps, slot=None: dict({'fault_family': fam, 'service': svc, 'expected_rps': rps, 'min_caller_timeout_ms': 1000,
                                               'worst_call_latency_ms': 5}, **({'slot': slot} if slot else {}))
    return {'judgment': {'verdict': 'ELIGIBLE', 'safe_peak_milli_rps': 4000, 'target_milli_rps': 1000, 'service_count': 5,
                         'async_provider': 'rabbitmq', 'world_bundle_sha256': 'x' * 64},
            'datastores': {'redis': ['ds-1'], 'minio': ['ds-2']},
            'queues': [{'name': 'q1', 'producer': 'a', 'consumer': 'w', 'backing_resource': ''}],
            'slots': {'front': {'calls': {'c0': 'a', 'c1': 'c'}, 'routes': {}, 'queues': {}, 'datastores': {}},
                      'a': {'calls': {'c0': 'b', 'c1': 'queue:q1'}, 'routes': {}, 'queues': {'q0': 'q1'}, 'datastores': {}},
                      'b': {'calls': {}, 'routes': {}, 'queues': {}, 'datastores': {'d0': 'ds-1'}},
                      'c': {'calls': {}, 'routes': {}, 'queues': {}, 'datastores': {'d0': 'ds-2'}},
                      'w': {'calls': {}, 'routes': {}, 'queues': {'q0': 'q1'}, 'datastores': {}}},
            'nine_family_targets': [t('SERVICE_ERROR', 'front', 1.0), t('SERVICE_ERROR', 'a', 2.0), t('SERVICE_ERROR', 'b', 2.0),
                                    t('SERVICE_ERROR', 'c', 1.0), t('SERVICE_ERROR', 'w', 0.0), t('REDIS_SLOW', 'b', 2.0, 'd0'),
                                    t('MINIO_LATENCY', 'c', 1.0, 'd0'), t('RABBIT_CONSUMER_SLOWDOWN', 'w', 0.0, 'q0')]}


class TestWorldFacts(unittest.TestCase):
    def setUp(self):
        self.w = ws.world_facts(judgment())

    def test_amplification_and_targets(self):
        self.assertEqual(self.w['lam'], 1.0)
        self.assertAlmostEqual(self.w['A'], 6.0)
        self.assertEqual([t['service'] for t in self.w['targets']['F05']], ['b'])
        self.assertEqual(self.w['targets']['F05'][0]['datastore'], 'ds-1')
        q = self.w['targets']['F08'][0]
        self.assertEqual((q['queue'], q['producer'], q['publishes_per_exec']), ('q1', 'a', 1))
        self.assertAlmostEqual(q['queue_mult'], 2.0)

    def test_closures_and_independence(self):
        self.assertIn('svc:w', self.w['closures']['a'])          # through the queue
        self.assertIn('ds:ds-1', self.w['closures']['a'])
        self.assertTrue(ws.independent(self.w, 'b', 'c'))
        self.assertFalse(ws.independent(self.w, 'a', 'b'))
        self.assertFalse(ws.independent(self.w, 'front', 'c'))

    def test_targeted_upper_bound(self):
        self.assertAlmostEqual(ws.targeted_A(self.w, 'a'), (2.0 + 2.0 + 0.0) / 2.0)
        self.assertEqual(ws.targeted_A(self.w, 'w'), math.inf)

    def test_ineligible_world_is_compact(self):
        j = judgment()
        j['judgment']['verdict'] = 'PROFILE_INELIGIBLE'
        w = ws.world_facts(j)
        self.assertNotIn('targets', w)
        self.assertEqual(ws.world_facts({'error': 'boom', 'exit': 1})['verdict'], 'JUDGE_ERROR')


class TestAdapterBounds(unittest.TestCase):
    def test_f03_n700(self):
        b = ws.adapter_bounds('F03', {}, 2.0, 2.0, 225.0, 0.25)
        self.assertAlmostEqual(b['lower']['f03_c4_n700']['lam']['value'], 700.0 / 225.0 / 2.0)

    def test_f01_visibility(self):
        b = ws.adapter_bounds('F01', {}, 1.0, 1.0, 60.0, 0.5)
        self.assertAlmostEqual(b['lower']['f01_visibility']['lam']['value'], math.log(20) / 1.302, places=6)

    def test_queue_em2_and_cap_follow_stress(self):
        t = {'queue_mult': 2.0, 'queue': 'q1'}
        b = ws.adapter_bounds('F08', t, 0.0, 2.0, 225.0, 29.0)
        lq = max(1 + 1.5 * 29 / 225.0, (1 + 29 / 225.0) / 0.85)
        self.assertAlmostEqual(b['lower']['queue_growth_em2']['lam']['value'], lq / 2.0)
        em2 = lambda T: max(1 + 1.5 * 29 / T, (1 + 29 / T) / 0.85) / 2.0   # growth time = the member's effect window, <= 226 s
        self.assertAlmostEqual(ws.adapter_bounds('F08', t, 0.0, 2.0, 60.0, 29.0)['lower']['queue_growth_em2']['lam']['value'], em2(60.0))
        self.assertAlmostEqual(ws.adapter_bounds('F08', t, 0.0, 2.0, 400.0, 29.0)['lower']['queue_growth_em2']['lam']['value'], em2(226.0))
        self.assertAlmostEqual(b['upper']['queue_cap_f7g']['lam']['value'], 500 / (1.25 * 240 * 2.0))
        b1 = ws.adapter_bounds('F08', t, 0.0, 2.0, 225.0, 29.0, stress=1.0)
        self.assertAlmostEqual(b1['upper']['queue_cap_f7g']['lam']['value'], 500 / (240 * 2.0))

    def test_no_bounds_for_plain_families(self):
        self.assertEqual(ws.adapter_bounds('F06', {}, 1.0, 1.0, 70.0, 0.12), {'lower': {}, 'upper': {}})


def row(verdict, mode, headroom, binding=None, seed=1):
    return {'verdict': verdict, 'mode': mode, 'plan_reachable': True, 'headroom': headroom, 'seed': seed, 'rate_rps': 0.5,
            'binding': binding, 'amplification_basis': {'a': 'family F06 (n=17)'}, 'conditions': [], 'regime': 'small_sparse'}


class TestClassify(unittest.TestCase):
    def test_release_admissible_has_no_engineering_category(self):
        p, cats, best = ws.classify('F06', {'RELEASE_WORLD_PLAN': row('ADMISSIBLE_CANDIDATE', 'RELEASE_WORLD_PLAN', 2.0)}, {}, '', [])
        self.assertIsNone(p['category'])
        self.assertEqual(cats, [])

    def test_future_only_is_planner_limit(self):
        bm = {'RELEASE_WORLD_PLAN': row('INADMISSIBLE', 'RELEASE_WORLD_PLAN', 1.5, {'class': 'EXECUTOR', 'constraint': 'x'}),
              'FUTURE_CONTINUOUS': row('ADMISSIBLE_CANDIDATE', 'FUTURE_CONTINUOUS', 1.5)}
        p, cats, best = ws.classify('F07', bm, {}, '', [])
        self.assertEqual(p['category'], 2)
        self.assertEqual(best['mode'], 'FUTURE_CONTINUOUS')

    def test_safety_split_by_sensitivity(self):
        b = {'class': 'SAFETY_CEILING', 'constraint': 'guard.internal', 'detail': 'd'}
        bm = {'FUTURE_CONTINUOUS': row('INADMISSIBLE', 'FUTURE_CONTINUOUS', 0.5, b)}
        self.assertEqual(ws.classify('F09', bm, {'calibration': 'ADMISSIBLE_CANDIDATE'}, '', [])[0]['category'], 1)
        self.assertEqual(ws.classify('F09', bm, {'calibration': 'INADMISSIBLE', 'measured_amp_only': 'INADMISSIBLE'}, '', [])[0]['category'], 5)

    def test_power_split_by_window(self):
        b = {'class': 'STATISTICAL_POWER', 'constraint': 'power.a', 'detail': 'd'}
        bm = {'FUTURE_CONTINUOUS': row('INADMISSIBLE', 'FUTURE_CONTINUOUS', 0.5, b)}
        self.assertEqual(ws.classify('F05', bm, {'window': 'ADMISSIBLE_CANDIDATE'}, '', [])[0]['category'], 4)
        self.assertEqual(ws.classify('F05', bm, {'window': 'INADMISSIBLE'}, '', [])[0]['category'], 7)

    def test_authorization_and_blocking_checks(self):
        bm = {'RELEASE_WORLD_PLAN': row('ADMISSIBLE_CANDIDATE', 'RELEASE_WORLD_PLAN', 2.0)}
        p, cats, _ = ws.classify('F04', bm, {}, '', [{'category': 7, 'blocking': True, 'detail': 'joint infeasible'}])
        self.assertEqual(p['category'], 7)
        self.assertIn(6, [c['category'] for c in cats])
        p, cats, _ = ws.classify('C:F05+F09', {}, {}, 'none', [])
        self.assertEqual(p['category'], 2)
        self.assertIn(6, [c['category'] for c in cats])

    def test_rank_prefers_admissible_release_then_headroom(self):
        a = row('ADMISSIBLE_CANDIDATE', 'RELEASE_WORLD_PLAN', 1.1)
        b = row('ADMISSIBLE_CANDIDATE', 'FUTURE_CONTINUOUS', 9.0)
        c = row('INADMISSIBLE', 'RELEASE_WORLD_PLAN', 0.2)
        d = row('INADMISSIBLE', 'FUTURE_CONTINUOUS', 0.9)
        self.assertEqual(sorted([d, c, b, a], key=ws.rank_key, reverse=True), [a, b, d, c])


if __name__ == '__main__':
    unittest.main()
