"""world_planner (C3) tests: topology -> candidate worlds -> I1 world-profile.v2 or a quantified refusal; an unseen non-preset
topology end to end offline (profile -> I2 requirements or refusal per family). Stdlib only, no cluster, no process.

  nice -n 19 python3 -I -B -m unittest factory/tests/test_v2_world_planner.py
"""
import copy
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, os.path.join(HERE, 'families'))
import worlds as W  # noqa: E402
from factory import common, world_planner as wp  # noqa: E402
from factory.iface import world as iw, fault as i2  # noqa: E402

AT = '2026-11-04T00:00:00Z'


def topo(name):
    d = W.load(name)
    return d['world'], d['profile']


def synthetic_star(n=12, rps=0.2):
    """A non-preset star + chain service graph built here (not a fixture file, not a worldgen regime)."""
    sv = [{'name': 'edge', 'workload_kind': 'deployment', 'replicas': 1, 'technology': [], 'role': 'front_door', 'rps': rps * n,
           'median_latency_s': 0.02}]
    ed = []
    for i in range(n):
        nm = 'leaf-%c' % (ord('a') + i)
        sv.append({'name': nm, 'workload_kind': 'deployment', 'replicas': 1, 'technology': [], 'role': 'internal', 'rps': rps,
                   'median_latency_s': 0.01})
        ed.append({'caller': 'edge' if i % 3 == 0 else 'leaf-%c' % (ord('a') + i - 1), 'callee': nm, 'kind': 'sync', 'rps': rps})
    sv.append({'name': 'store', 'workload_kind': 'statefulset', 'replicas': 1, 'technology': ['db.postgres'], 'role': 'datastore', 'rps': 1,
               'median_latency_s': 0.004})
    return {'topology_class': 'custom', 'regime': None, 'services': sv, 'edges': ed,
            'datastores': [{'name': 'store', 'kind': 'postgres', 'users': ['leaf-b', 'leaf-e'], 'lock_timeout_ms': None}],
            'queues': [], 'traffic': {'front_door_milli_rps': int(rps * n * 1000), 'targeted_load_milli_rps': {}},
            'telemetry': {'scrape_interval_s': 10, 'observed_gaps_s': [10, 10], 'signals': ['metrics']}}


class TestPlanner(unittest.TestCase):
    def test_characteristics_go_beyond_regime_labels(self):
        s, l, u = (wp.characterize(topo(n)[0]) for n in W.NAMES)
        self.assertLess(s['services'], l['services'])
        self.assertNotEqual(s['dependency_density'], l['dependency_density'])
        self.assertEqual(u['datastores'], {'minio': 1, 'postgres': 1})
        self.assertEqual(u['queues'], {'rabbitmq': 1})
        self.assertEqual(s['runtime_containers'], s['replicas_total'] + 2)
        self.assertGreater(l['call_depth'], s['call_depth'])

    def test_unseen_topology_end_to_end_offline(self):
        t, p = topo('unseen')
        r = wp.plan_world(t, p, 'unseen-w0', 'arena-unseen-w0', AT, {'lock_timeouts': [{'datastore': 'pg-main', 'lock_timeout_ms': 400}]})
        self.assertEqual(r['status'], 'PROFILE', r.get('refusal'))
        self.assertEqual(iw.validate_profile(r['world_profile']), [])
        self.assertEqual(r['world_profile']['world']['source'], 'discovery')
        self.assertFalse(r['executor_support']['executable'])  # reported, not hidden: arena cannot run a non-worldgen world yet
        self.assertEqual(r['world_overrides_sha256'], common.sha256_obj(r['world_overrides']))
        from factory.families import registry
        for code, ad in sorted(registry.ADAPTERS.items()):  # profile -> I2 requirements or a quantified refusal, per family
            try:
                rec = ad.requirements(r['world_profile'], None, r['world_overrides'])
            except NotImplementedError:
                rec = ad.i2_refusal(r['world_profile'], 'MECHANISM', 'requirements(world_profile) not implemented yet', {'implemented': 0})
            self.assertEqual(i2.validate(rec), [], code)
            self.assertIn(rec['status'], ('REQUIREMENTS', 'REFUSED'))

    def test_a_synthetic_graph_never_seen_before(self):
        t = synthetic_star()
        p = copy.deepcopy(W.load('unseen')['profile'])
        r = wp.plan_world(t, p, 'star-w0', 'arena-star-w0', AT)
        self.assertEqual(r['status'], 'PROFILE', r.get('refusal'))
        self.assertEqual(len(r['world_profile']['services']), 13)
        self.assertIsNone(r['world_overrides'])

    def test_candidates_along_override_axes(self):
        t, p = topo('small')
        axes = {'replicas': [1, 2], 'targeted_load': [[], [{'service': 'svc-002', 'milli_rps': 1000}], [{'service': 'svc-002', 'milli_rps': 2000}]],
                'front_door_milli_rps': [1500]}
        res = wp.plan_candidates(t, p, 'small', 'arena-small', AT, axes)
        self.assertEqual(len(res), 6)
        ok = [x for x in res if x['status'] == 'PROFILE']
        bad = [x for x in res if x['status'] == 'REFUSED']
        self.assertTrue(ok and bad)
        for x in bad:  # 1500 + 2000 > 3000: refused with the binding constraint and its numbers
            self.assertEqual(x['refusal']['class'], 'SAFETY_CEILING')
            self.assertEqual(x['refusal']['numbers']['excess_milli_rps'], 500)
        for x in ok:
            self.assertEqual(iw.validate_profile(x['world_profile']), [])
        two = [x for x in ok if x['candidate']['replicas']]
        self.assertTrue(all(s['replicas'] == 2 for x in two for s in x['world_profile']['services'] if s['role'] == 'service'))
        self.assertEqual(len({x['world_profile']['content_sha256'] for x in ok}), len(ok))

    def test_refusals_are_quantified(self):
        t, p = topo('small')
        r = wp.plan_world(t, p, 'w', 'arena-w', AT, {'targeted_load': [{'service': 'svc-000', 'milli_rps': 100}]})
        self.assertEqual(r['status'], 'REFUSED')  # the front door is not a targeted-load service
        r = wp.plan_world(t, p, 'w', 'arena-w', AT, {'lock_timeouts': [{'datastore': 'ds-pg-0', 'lock_timeout_ms': 250}]})
        self.assertEqual(r['status'], 'REFUSED')  # (250, 1000) exclusive
        r = wp.plan_world(t, p, 'w', 'arena-w', AT, {'replicas': [{'service': 'svc-001', 'replicas': 3}]}, pods_max=5)
        self.assertEqual((r['status'], r['refusal']['class'], r['refusal']['numbers']['pods_max']), ('REFUSED', 'CAPACITY', 5))
        hot = copy.deepcopy(t)
        for e in hot['edges']:
            e['rps'] = 200.0
        r = wp.plan_world(hot, p, 'w', 'arena-w', AT)
        self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'SAFETY_CEILING'))
        self.assertGreater(r['refusal']['numbers']['internal_milli_rps'], wp.INTERNAL_CEILING_MILLI_RPS)
        broken = copy.deepcopy(t)
        broken['edges'].append({'caller': 'svc-000', 'callee': 'nowhere', 'kind': 'sync', 'rps': 1})
        self.assertEqual(wp.plan_world(broken, p, 'w', 'arena-w', AT)['refusal']['class'], 'TOPOLOGY')
        self.assertEqual(wp.plan_candidates(t, p, 'w', 'arena-w', AT, {'replicas': [1, 2, 3]}, max_candidates=2)[0]['refusal']['class'], 'CAPACITY')

    def test_latency_buckets_are_a_planned_world_config(self):
        t, p = topo('small')
        lb = wp.latency_buckets(0.001, 10.0, 0.2)
        r = wp.plan_world(t, p, 'w-lb', 'arena-w-lb', AT, {'latency_buckets': lb})
        self.assertEqual(r['status'], 'PROFILE', r.get('refusal'))
        self.assertEqual(r['world_overrides']['latency_buckets'], lb)
        self.assertEqual(wp.planned_bounds(r['world_profile']), lb['bounds_s'])
        self.assertIsNone(wp.planned_bounds(wp.plan_world(t, p, 'w', 'arena-w', AT)['world_profile']))  # release default layout
        bad = dict(lb, bounds_s=lb['bounds_s'][:-1])    # the last bound must be the first >= max_s
        self.assertEqual(wp.plan_world(t, p, 'w', 'arena-w', AT, {'latency_buckets': bad})['status'], 'REFUSED')
        cands = wp.candidate_overrides(t, {'latency_buckets': [None, {'min_s': 0.001, 'max_s': 10.0, 'relative_width': 0.2}]})
        self.assertEqual([('latency_buckets' in c) for c in cands], [False, True])

    def test_edge_timeouts_and_consumer_concurrency_reach_i1(self):
        u = W.world_profile('unseen')
        sync = {(e['from'], e['to']): e.get('timeout_ms') for e in u['dependency_graph']['edges'] if e['kind'] == 'sync_http'}
        self.assertEqual(sync[('gateway', 'catalog')], 800)
        self.assertIsNone(sync[('catalog', 'pricing')])   # a discovered world declares no timeout on this edge (fail-closed input)
        (c,) = [q for s in u['services'] for q in s['queue_slots'] if q['role'] == 'consumer']
        self.assertEqual((c['consumer_concurrency']['value'], c['consumer_concurrency']['provenance']), (1, 'DECLARED'))
        self.assertTrue(all(e.get('timeout_ms') == 1000 for e in W.world_profile('small')['dependency_graph']['edges'] if e['kind'] == 'sync_http'))

    def test_lock_timeouts_replanned_from_f04_contract_bounds(self):
        from factory.families import registry
        from factory import science_policy as sp
        ad = registry.ADAPTERS['F04']
        rec = ad.requirements(W.world_profile('large'), W.world_measurement('large'), W.world_overrides('large'), policy=sp.default_policy())
        self.assertEqual(rec['status'], 'REFUSED')
        ov, changes, refusals = wp.replan_lock_timeouts(W.world_overrides('large'), rec)
        self.assertEqual(refusals, [])
        self.assertTrue(changes and all(250 < c['to_ms'] < 1000 for c in changes), changes)
        t, p = topo('large')
        r = wp.plan_world(t, p, 'large-replan', 'arena-large-replan', AT, {k: v for k, v in ov.items() if k != 'schema'}, pods_max=1000)
        self.assertEqual(r['status'], 'PROFILE', r.get('refusal'))
        m = {k: v for k, v in W.world_measurement('large').items() if k != 'content_sha256'}
        m['world_profile'] = {'schema': r['world_profile']['schema'], 'sha256': r['world_profile']['content_sha256']}
        again = ad.requirements(r['world_profile'], common.stamp(m), r['world_overrides'], policy=sp.default_policy())
        self.assertEqual(again['status'], 'REQUIREMENTS', again.get('refusal'))   # ds-pg-0 at the recommended 475 ms
        bad = dict(rec, refusal=dict(rec['refusal'], numbers=dict(rec['refusal']['numbers'], **{'ds-pg-0.recommended_ms': 1200})))
        self.assertTrue(wp.replan_lock_timeouts(W.world_overrides('large'), bad)[2])   # never outside class-S

    def test_deterministic(self):
        t, p = topo('large')
        a = wp.plan_world(t, p, 'large', 'arena-large', AT, {'targeted_load': [{'service': 'svc-017', 'milli_rps': 400}]}, pods_max=1000)
        b = wp.plan_world(copy.deepcopy(t), copy.deepcopy(p), 'large', 'arena-large', AT, {'targeted_load': [{'service': 'svc-017', 'milli_rps': 400}]}, pods_max=1000)
        self.assertEqual(a['status'], 'PROFILE', a.get('refusal'))
        self.assertEqual(a['world_profile']['content_sha256'], b['world_profile']['content_sha256'])


if __name__ == '__main__':
    unittest.main()
