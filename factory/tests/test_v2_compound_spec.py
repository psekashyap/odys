"""Tests for the generic N-member compound spec (odys.factory.v2.compound-spec.v1; stdlib unittest; synthetic worlds, no cluster).

  nice -n 19 python3 -I -B factory/tests/test_v2_compound_spec.py
"""
import copy
import json
import math
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from factory import common, compound, compound_spec as cs, contract_builder as cb, profile  # noqa: E402
from factory.iface import compound as i7, world as i1  # noqa: E402

N = cb.num
PROFILE = profile.builtin_profiles()['small-dense']
SAFETY = {'ceilings': {k: N(v, 'V1_REFERENCE', 'guard v4') for k, v in cb.GUARD_V4_CEILINGS.items()}}

# Synthetic private slot truth (config.SlotGroundTruth shape). front is the entry service.
WORLD = {'source': 'synthetic test world', 'entry_services': ['front'], 'slots': {
    'front': {'calls': {'c0': 'svc-a', 'c1': 'svc-b', 'c2': 'svc-c', 'c3': 'svc-x', 'c4': 'svc-e', 'c5': 'svc-s'}},
    'svc-a': {'datastores': {'d0': 'redis-a'}},
    'svc-s': {'datastores': {'d0': 'redis-a'}},                 # shares redis-a with svc-a
    'svc-b': {'datastores': {'d0': 'minio-b'}},
    'svc-c': {'calls': {'c0': 'queue:orders'}, 'queues': {'q0': 'orders'}},   # producer
    'svc-d': {'queues': {'q0': 'orders'}, 'datastores': {'d0': 'pg-d'}},     # consumer
    'svc-e': {},
    'svc-x': {'calls': {'c0': 'svc-y'}},
    'svc-y': {'datastores': {'d0': 'redis-y'}},
}}


FR = {'schema': common.schema('fault-requirements'), 'sha256': 'a' * 64}
WP = {'schema': common.schema('world-profile', 2), 'sha256': 'b' * 64}
TIM = {}   # content_sha256 -> the executor timing the spec was declared under


def mem(sid, fam, svc, slot=None, onset=120.0, ttl=240.0, signal=None):
    """An I7 member; `onset` is absolute (plan.go offset), turned into at_s from the first onset by spec()."""
    return {'step_id': sid, 'family': fam, 'target': {'service': svc, 'slot': slot}, '_onset': onset,
            'schedule': {'duration_s': int(ttl), 'clear': 'by_end'}, 'signal': signal or compound.DEFAULT_SIGNAL[fam],
            'fault_requirements': FR}


def edge(c, e, svc, slot):
    return {'from_step': c, 'to_step': e, 'service': svc, 'call_slot': slot, 'metric': cs.EDGE_I10}


def spec(members, rel='independent', window=720.0, edges=None, sid='t', world=None):
    t0 = min(m['_onset'] for m in members)
    ms = []
    for m in copy.deepcopy(members):
        m['schedule']['at_s'] = int(m.pop('_onset') - t0)
        ms.append(m)
    timing = {'observation_window_s': window, 'first_onset_s': t0}
    d = {'schema': cs.SCHEMA, 'spec_id': sid, 'relationship': rel, 'world_profile': WP, 'members': ms, 'propagation_edges': edges or [],
         'timing': {'tolerance_s': 2}, 'remediation': {'mode': False}, 'declared_at': '2026-11-04T10:00:00Z', 'declared_by': 'test'}
    s = cs.declare(d, world or WORLD, timing)
    TIM[s['content_sha256']] = timing
    return s


def T(s):
    return TIM[s['content_sha256']]


def V(s):
    return cs.validate(s, T(s))


def amp(fault, removal):
    return {'family': {'n': 20, 'regime': 'small_dense', 'fault': N(fault, 'MEASURED', 't'), 'removal': N(removal, 'MEASURED', 't')}}


def member_inputs(fault=1.5, removal=1.5, o=20.0, effect=0.48):
    return {'http_mult': N(5.0, 'ESTIMATE', 'model'), 'ops_per_entry': N(o, 'ESTIMATE', 'model'), 'amplification': amp(fault, removal),
            'baseline': {'op_sd_s': N(0.005, 'MEASURED', 't'), 'effect_s': N(effect, 'MEASURED', 't'),
                         'criterion_s': N(0.24, 'V1_REFERENCE', 't'), 'fault_sd_bound_s': N(0.0722, 'ESTIMATE', 't')},
            'retry_per_load': N(0.2323, 'V1_REFERENCE', 't')}


def inputs(sids, A=20.0, peak=1.6, **per):
    return {'world': {'sum_http_mult': N(A, 'ESTIMATE', 'model'), 'safe_peak_rps': N(peak, 'ESTIMATE', 'model')},
            'healthy': {'internal_realized_over_planned': N(1.005, 'MEASURED', 't')},
            'members': {s: member_inputs(**per.get(s, {})) for s in sids},
            'guard_reference': {'ingress_burst': N(1.478, 'V1_REFERENCE', 't'), 'ingress_quantum': N(0.15, 'V1_REFERENCE', 't'),
                                'spans_per_request': N(3.6011, 'MEASURED', 't'), 'startup_equiv_s': N(687.82, 'V1_REFERENCE', 't'),
                                'queue_depth': N(188.4, 'V1_REFERENCE', 't')}}


def plan(s, mi=None, world=WORLD, **kw):
    sids = [m['step_id'] for m in s['members']]
    return cs.plan(s, T(s), world, inputs(sids) if mi is None else mi, SAFETY, profile=PROFILE, **kw)


F05_F09 = [mem('a', 'F05', 'svc-a', 'd0', 120, 240), mem('b', 'F09', 'svc-b', 'd0', 240, 240)]
F06_F08 = [mem('a', 'F08', 'svc-d', 'q0', 120, 240), mem('b', 'F06', 'svc-e', None, 240, 240)]
CHAIN = [mem('a', 'F02', 'svc-x', None, 120, 240), mem('b', 'F01', 'svc-y', None, 240, 240)]
CHAIN_EDGES = [edge('a', 'b', 'svc-x', 'c0')]


class TestValidate(unittest.TestCase):
    def test_valid_specs(self):
        for ms, rel, ed in ((F05_F09, 'independent', None), (F06_F08, 'independent', None), (CHAIN, 'causal_chain', CHAIN_EDGES)):
            self.assertEqual(V(spec(ms, rel, edges=ed)), [])

    def test_n_below_two_refused(self):
        p = V(spec(F05_F09[:1]))
        self.assertTrue(any(x.startswith('members') for x in p), p)

    def test_duplicate_actuator_refused_like_plan_go(self):
        p = V(spec([mem('a', 'F05', 'svc-a', 'd0'), mem('b', 'F05', 'svc-y', 'd0', 240)]))
        self.assertTrue(any('DUPLICATE_FAULT_ID' in x for x in p), p)

    def test_schedule_exceeds_window(self):
        p = V(spec([mem('a', 'F05', 'svc-a', 'd0', 120, 240), mem('b', 'F09', 'svc-b', 'd0', 600, 240)]))
        self.assertTrue(any('SCHEDULE_EXCEEDS_WINDOW' in x for x in p), p)

    def test_namespace_attribution_metric_refused(self):
        # review MAJOR-3: a namespace-scoped metric cannot attribute a member (another member's effect moves it)
        s = spec(F06_F08)
        d = copy.deepcopy({k: v for k, v in s.items() if k != 'content_sha256'})
        d['attribution_plan']['member_metrics']['b'] = 'ns_non2xx_ratio_delta'
        d = common.stamp(d)
        TIM[d['content_sha256']] = T(s)
        p = cs.validate(d, T(s))
        self.assertTrue(any('ns_non2xx_ratio_delta' in x for x in p), p)
        # delta review MINOR-A: edge-scoped metrics are refused too (q01c v2 treats them as not member-scoped)
        d2 = copy.deepcopy({k: v for k, v in s.items() if k != 'content_sha256'})
        d2['attribution_plan']['member_metrics']['b'] = 'caller_visible_error_ratio_delta'
        d2 = common.stamp(d2)
        TIM[d2['content_sha256']] = T(s)
        self.assertTrue(any('caller_visible_error_ratio_delta' in x for x in cs.validate(d2, T(s))))
        self.assertNotIn('edge', cs.ATTRIBUTION_SERIES)
        for sig, ms in cs.SIGNAL_METRICS.items():
            for m in ms:
                self.assertIn(cs.i10.CATALOGUE[m]['series'], cs.ATTRIBUTION_SERIES, (sig, m))

    def test_slot_signal_needs_slot(self):
        p = V(spec([mem('a', 'F05', 'svc-a'), mem('b', 'F09', 'svc-b', 'd0', 240)]))
        self.assertTrue(any('datastore_slot' in x for x in p), p)

    def test_causal_chain_rules(self):
        late = [mem('a', 'F02', 'svc-x', None, 120, 100), mem('b', 'F01', 'svc-y', None, 240, 240)]
        p = V(spec(late, 'causal_chain', edges=CHAIN_EDGES))
        # I7 1.2 FIX (plan.go causal order) refuses it at the interface, before the semantic rule
        self.assertTrue(any('causal_chain schedule order is causal order' in x and 'before it ends' in x for x in p), p)
        same = [mem('a', 'F02', 'svc-x', None, 120, 240), mem('b', 'F01', 'svc-y', None, 120, 240)]
        p = V(spec(same, 'causal_chain', edges=CHAIN_EDGES))
        self.assertTrue(any('must start strictly after a starts' in x for x in p), p)   # I7 1.2 FIX, before the semantic rule
        p = V(spec(CHAIN, 'causal_chain'))
        self.assertTrue(any('at least one propagation edge' in x for x in p), p)
        # I7 lists carry no order: the schedule orders the chain
        self.assertEqual(V(spec(list(reversed(CHAIN)), 'causal_chain', edges=CHAIN_EDGES)), [])
        p = V(spec(F05_F09, 'independent', edges=CHAIN_EDGES))
        self.assertTrue(any('independent: propagation' in x for x in p), p)

    def test_structure_refusal_is_binding(self):
        r = plan(spec(F05_F09[:1]))
        self.assertEqual(r['verdict'], 'REFUSED')
        self.assertEqual(r['binding']['class'], 'STRUCTURE')
        self.assertTrue(common.verify_stamp(r))


class TestTopologyAndComposition(unittest.TestCase):
    def test_closure_port(self):
        self.assertEqual(cs.closure_of(WORLD['slots'], 'svc-x', 'c0'), {'service:svc-x', 'service:svc-y', 'datastore:redis-y'})
        self.assertEqual(cs.closure_of(WORLD['slots'], 'svc-d', 'q0'), {'service:svc-d', 'datastore:pg-d', 'queue:orders'})
        # the producer's call slot reaches the queue's consumer
        self.assertIn('service:svc-d', cs.closure_of(WORLD['slots'], 'svc-c', 'c0'))
        with self.assertRaises(ValueError):
            cs.closure_of(WORLD['slots'], 'svc-a', 'd9')

    def test_disjoint_targets_compose_additively(self):
        r = plan(spec(F05_F09), inputs(['a', 'b'], a={'fault': 3.0, 'removal': 1.2}, b={'fault': 4.0, 'removal': 7.0}))
        c = r['composition']
        self.assertEqual(c['rule'], 'additive')
        self.assertEqual(c['contract_builder_composition'], 'additive')
        # overlap 1 + 2 + 3 = 6 (multiplicative would be 12); b removed alone = 7
        self.assertAlmostEqual(c['peak'], 7.0)
        self.assertAlmostEqual(c['peak_multiplicative'], 12.0)
        self.assertAlmostEqual(c['contract_peak'], c['peak'])
        self.assertEqual([p['composition'] for p in r['topology']['pairwise']], ['additive'])

    def test_overlapping_targets_compose_multiplicatively(self):
        r = plan(spec(CHAIN, 'causal_chain', edges=CHAIN_EDGES), inputs(['a', 'b'], a={'fault': 3.0, 'removal': 1.2},
                                                                        b={'fault': 4.0, 'removal': 1.0}))
        self.assertEqual(r['composition']['rule'], 'multiplicative')
        self.assertAlmostEqual(r['composition']['peak'], 12.0)
        self.assertAlmostEqual(r['composition']['contract_peak'], 12.0)

    def test_grouped_rule(self):
        amps = {s: {'fault': 2.0, 'removal': 2.0} for s in 'abc'}
        self.assertAlmostEqual(cs.compose_amplification(amps, 'abc', [['a', 'b'], ['c']]), 1 + 3 + 1)
        self.assertEqual(cs.composition_rule([['a', 'b'], ['c']]), 'grouped')

    def test_independent_overlap_refused_with_shared_nodes(self):
        r = plan(spec([mem('a', 'F05', 'svc-a', 'd0'), mem('b', 'F09', 'svc-s', 'd0', 240)]))
        self.assertEqual(r['verdict'], 'REFUSED')
        self.assertEqual(r['binding']['class'], 'TOPOLOGY')
        self.assertEqual(r['binding']['value'], 1)
        self.assertIn('datastore:redis-a', r['binding']['detail'])

    def test_entry_service_refused(self):
        r = plan(spec([mem('a', 'F06', 'front'), mem('b', 'F09', 'svc-b', 'd0', 240)]))
        self.assertEqual(r['binding']['class'], 'TOPOLOGY')

    def test_no_world_refused(self):
        r = plan(spec(F05_F09), world=None)
        self.assertEqual(r['binding']['constraint'], 'world.slot_truth')

    def test_causal_chain_needs_dependency_path(self):
        ms = [mem('a', 'F02', 'svc-e', None, 120, 240), mem('b', 'F01', 'svc-y', None, 240, 240)]
        r = plan(spec(ms, 'causal_chain', edges=CHAIN_EDGES))
        self.assertEqual(r['binding']['constraint'], 'causal_path.a->b')


class TestPairs(unittest.TestCase):
    """F05+F09, F06+F08 and a non-reference pair each compose or are refused with the binding constraint."""

    def _check(self, r):
        self.assertIn(r['verdict'], cs.VERDICTS)
        self.assertTrue(common.verify_stamp(r))
        b = r['binding']
        self.assertIn(b['class'], cs.CLASSES)
        self.assertTrue(b['constraint'] and b['detail'])
        return b

    def test_f05_f09_composes(self):
        r = plan(spec(F05_F09))
        b = self._check(r)
        self.assertEqual(r['verdict'], 'COMPOSABLE', r['causes'])
        self.assertLessEqual(b['value'], b['limit'])
        self.assertEqual({s['status'] for s in r['measurement_sufficiency'].values()}, {'SUFFICIENT'})
        self.assertEqual({a['separation'] for a in r['attribution']['members'].values()}, {'TARGET_DISJOINT'})

    def test_f05_f09_refused_on_a_guard_ceiling(self):
        r = plan(spec(F05_F09), inputs(['a', 'b'], A=200.0, a={'fault': 6.0, 'removal': 6.0}, b={'fault': 6.0, 'removal': 6.0}))
        b = self._check(r)
        self.assertEqual(r['verdict'], 'REFUSED')
        self.assertTrue(b['constraint'].startswith('guard.'), b)
        self.assertIn(b['class'], ('SAFETY_CEILING', 'V1_PLANNING_BUDGET'))
        self.assertTrue(isinstance(b['lam_hi'], float) and isinstance(b['lam_lo'], float))
        self.assertLess(b['lam_hi'], b['lam_lo'])

    def test_f06_f08_composes_or_refuses(self):
        r = plan(spec(F06_F08))
        self._check(r)
        self.assertEqual(r['composition']['rule'], 'additive')
        tl, mem_ = cs.evaluator_timeline(spec(F06_F08), T(spec(F06_F08)))
        self.assertEqual(mem_['a'], {'signal': 'queue_backlog'})
        r = plan(spec(F06_F08), inputs(['a', 'b'], a={'o': 0.001}))
        b = self._check(r)
        self.assertEqual(r['verdict'], 'REFUSED')
        # the conflict: member a's power floor above the tightest upper bound
        self.assertEqual(b.get('lower_bound_class'), 'STATISTICAL_POWER')
        self.assertEqual(b['lam_lo_from'], 'power.a')
        self.assertGreater(b['lam_lo'], b['lam_hi'])
        self.assertEqual(r['measurement_sufficiency']['a']['status'], 'INSUFFICIENT')

    def test_non_reference_pair(self):
        ms = [mem('a', 'F03', 'svc-e', None, 120, 240), mem('b', 'F04', 'svc-d', 'd0', 240, 240, 'latency')]
        r = plan(spec(ms))
        self._check(r)
        self.assertEqual(r['composition']['rule'], 'additive')


class TestNMembers(unittest.TestCase):
    N3 = [mem('a', 'F05', 'svc-a', 'd0', 120, 180), mem('b', 'F09', 'svc-b', 'd0', 240, 240),
          mem('c', 'F08', 'svc-d', 'q0', 420, 240)]

    def test_n3_composes_additively(self):
        r = plan(spec(self.N3))
        self.assertEqual(r['n_members'], 3)
        self.assertEqual(r['composition']['rule'], 'additive')
        self.assertEqual(len(r['topology']['pairwise']), 3)
        self.assertEqual(set(r['measurement_sufficiency']), {'a', 'b', 'c'})
        self.assertIn(r['verdict'], cs.VERDICTS)
        ep = cs.episode_plan(spec(self.N3), T(spec(self.N3)))
        self.assertEqual([f['FaultID'] for f in ep['Faults']], ['F-REDIS-LATENCY', 'F-MINIO-LATENCY', 'F-RABBIT-CONSUMER-SLOWDOWN'])
        tl, _ = cs.evaluator_timeline(spec(self.N3), T(spec(self.N3)))
        self.assertEqual(tl['overlaps'], [('a', 'b'), ('b', 'c')])

    def test_n3_joint_recovery_window_refusal_is_quantitative(self):
        ms = copy.deepcopy(self.N3)
        ms[2]['_onset'], ms[2]['schedule']['duration_s'] = 420, 280
        r = plan(spec(ms))
        self.assertEqual(r['binding']['class'], 'RECOVERY')
        self.assertAlmostEqual(r['binding']['value'], 760.0)
        self.assertAlmostEqual(r['binding']['limit'], 720.0)

    def test_n3_causal_chain(self):
        world = copy.deepcopy(WORLD)
        world['slots']['svc-y']['calls'] = {'c0': 'svc-e'}
        ms = [mem('a', 'F02', 'svc-x', None, 120, 240), mem('b', 'F01', 'svc-y', None, 180, 240), mem('c', 'F06', 'svc-e', None, 240, 240)]
        ed = CHAIN_EDGES + [edge('b', 'c', 'svc-y', 'c0')]
        self.assertEqual(V(spec(ms, 'causal_chain', edges=ed, world=world)), [])
        r = plan(spec(ms, 'causal_chain', edges=ed, world=world), world=world)
        self.assertEqual(r['composition']['rule'], 'multiplicative')
        self.assertEqual(r['topology']['groups'], [['a', 'b', 'c']])
        # a's own signal is contaminated by b and c (they lie in its closure): only its ALONE window separates it
        self.assertEqual(r['attribution']['members']['a']['separation'], 'TEMPORAL_ALONE')
        self.assertEqual(r['attribution']['members']['c']['separation'], 'TARGET_DISJOINT')
        # missing middle edge refused
        self.assertTrue(any('b -> c' in x for x in V(spec(ms, 'causal_chain', edges=CHAIN_EDGES, world=world))))

    def test_not_separable_refused(self):
        # b nested inside a: no ALONE window for b, and on a chain a's target reaches b: ATTRIBUTION refusal for b? b is TARGET_DISJOINT
        # (a not in b's closure), a keeps ALONE windows; make a fully covered instead.
        ms = [mem('a', 'F02', 'svc-x', None, 120, 240), mem('b', 'F01', 'svc-y', None, 121, 400)]
        r = plan(spec(ms, 'causal_chain', edges=CHAIN_EDGES))
        a = r['attribution']['members']['a']
        self.assertEqual(a['separation'], 'NOT_SEPARABLE')
        self.assertEqual(r['binding']['class'], 'ATTRIBUTION')


class TestHook(unittest.TestCase):
    def test_contract_hook(self):
        s = spec(F05_F09)
        topo, _, _ = cs.topology(cs.resolve(s, T(s)), WORLD)
        h = cs.contract_hook(s, topo, inputs(['a', 'b']), timing=T(s))
        self.assertEqual(h['policy']['composition'], 'additive')
        self.assertTrue(h['measured_inputs']['world']['independence']['proven'])
        self.assertEqual([s['step_id'] for s in h['steps']], ['a', 'b'])

    def test_budget_fn_boundary(self):
        seen = {}

        def fake(env, prof, steps, mi, safety, pol, cid):
            seen['pol'] = pol
            return cb.build(env, prof, steps, mi, safety, pol, contract_id=cid)
        plan(spec(F05_F09), budget_fn=fake)
        self.assertEqual(seen['pol']['composition'], 'additive')

    def test_unassessed_without_inputs(self):
        r = cs.plan(spec(F05_F09), T(spec(F05_F09)), WORLD)
        self.assertEqual(r['binding']['constraint'], 'shared_budget')
        self.assertEqual(r['measurement_sufficiency']['a']['status'], 'UNASSESSED')


class TestCanonicalAndEdges(unittest.TestCase):
    def test_spec_sha_is_listing_order_free(self):
        a, b = spec(F05_F09), spec(list(reversed(F05_F09)))
        self.assertEqual(cs.spec_sha256(a), cs.spec_sha256(b))
        self.assertEqual(plan(a)['spec_canonical_sha256'], plan(b)['spec_canonical_sha256'])
        self.assertEqual(a['content_sha256'], b['content_sha256'])   # declare() stamps the canonical listing

    def test_duplicate_edge_refused(self):
        p = V(spec(CHAIN, 'causal_chain', edges=CHAIN_EDGES + copy.deepcopy(CHAIN_EDGES)))
        self.assertTrue(any('duplicates an earlier edge' in x for x in p), p)

    def test_judged_window_handed_to_the_builder(self):
        r = plan(spec(F05_F09))
        a = r['measurement_sufficiency']['a']
        self.assertEqual(a['separation'], 'TARGET_DISJOINT')
        self.assertIn(a['powered_on'], ('judged', 'alone'))
        h = cs.contract_hook(spec(F05_F09), judged={'a': 225.0}, timing=T(spec(F05_F09)))
        self.assertEqual(h['steps'][0]['judged_window_s'], 225.0)


class TestI7Conformance(unittest.TestCase):
    """compound_spec consumes the frozen I7 (v2.iface.compound) and I1 (v2.iface.world) records; it defines no schema."""

    def test_schema_is_the_interface(self):
        self.assertIs(cs.SCHEMA, i7.SCHEMA)
        self.assertEqual(cs.SIGNAL_KINDS, i7.SIGNALS)
        for s in (spec(F05_F09), spec(CHAIN, 'causal_chain', edges=CHAIN_EDGES)):
            self.assertEqual(i7.validate(s), [])
            self.assertTrue(common.verify_stamp(s))

    def test_interface_problems_come_first(self):
        s = copy.deepcopy(spec(F05_F09))
        s['members'][0]['schedule']['at_s'] = 'soon'
        self.assertEqual(cs.validate(s), i7.validate(s))
        r = cs.plan(s, {'observation_window_s': 720, 'first_onset_s': 120}, WORLD)
        self.assertEqual(r['binding']['class'], 'STRUCTURE')

    def test_iface_example_is_refused_semantically(self):
        # I7 1.2 FIX: the example is the plan.go chain a -> b -> c (schedule order); it declares the edge b -> c only, and the
        # semantic rule needs an edge for every consecutive cause -> effect pair
        ex = i7.example()
        self.assertEqual(i7.validate(ex), [])
        p = cs.validate(ex)
        self.assertEqual(p, ['causal_chain: no propagation edge for a -> b'], p)

    def test_declared_budget_must_match_the_world(self):
        s = spec(F05_F09)
        d = dict(s, shared_budget={'composition': 'multiplicative', 'basis': 'wrong', 'disjoint_targets': False})
        d = common.stamp({k: v for k, v in d.items() if k != 'content_sha256'})
        TIM[d['content_sha256']] = T(s)
        r = plan(d)
        self.assertEqual(r['binding']['constraint'], 'shared_budget.declared')

    def test_references_are_schema_sha(self):
        s = spec(F05_F09)
        r = plan(s)
        self.assertEqual(r['spec'], {'schema': cs.SCHEMA, 'sha256': s['content_sha256']})
        acc = cs.acceptance_plan(s, r)
        self.assertEqual(acc['plan'], {'schema': cs.PLAN_SCHEMA, 'sha256': r['content_sha256']})
        self.assertTrue(common.verify_stamp(acc))
        self.assertEqual(cs.executor_timing(s, T(s)), [{'onset_s': 120, 'ttl_s': 240}, {'onset_s': 240, 'ttl_s': 240}])

    def test_i1_world_profile(self):
        w = i1.example_profile()
        self.assertEqual(i1.validate(w), [])
        wp = {'schema': w['schema'], 'sha256': w['content_sha256']}
        ms = [mem('a', 'F07', 'svc-worker', 'orders-q', 120, 240), mem('b', 'F04', 'svc-orders', 'pg-main', 240, 240)]
        s = spec(ms, world=w)
        d = dict({k: v for k, v in s.items() if k != 'content_sha256'}, world_profile=wp)
        d = common.stamp(d)
        TIM[d['content_sha256']] = T(s)
        # svc-orders publishes to svc-worker's queue: the closures overlap, so independent is refused (and declared multiplicative)
        self.assertEqual(d['shared_budget']['composition'], 'multiplicative')
        r = plan(d, world=w)
        self.assertEqual(r['binding']['class'], 'TOPOLOGY', r['causes'])
        self.assertIn('queue:svc-worker:orders-q', str(r['topology']['pairwise']))
        # a world other than the one the spec references is refused
        r2 = plan(spec(ms, world=w), world=w)
        self.assertEqual(r2['binding']['constraint'], 'world_profile')
        with self.assertRaises(ValueError):
            cs.i1_closure_of(w, 'svc-orders', 'orders-q', 'queue_backlog')


class TestFrameworkRequests(unittest.TestCase):
    """D-a (multi-source load, shared-ancestor cross-term, removal guard bands, per-target-request amplification) and D-b
    (window_s, per-member effect windows, I2 adapter bounds, I2 role constraints), all generic."""

    def test_removal_guard_band(self):
        r = plan(spec(F05_F09))
        b = r['windows']['members']['b']
        self.assertEqual(b['alone'], [[375.0, 480.0]])         # a removed at 360 s: (360, 375] is a's removal transient
        self.assertEqual(b['guard_cut'], [[360.0, 375.0]])
        r0 = plan(spec(F05_F09), policy={'removal_guard_s': 0.0})
        self.assertEqual(r0['windows']['members']['b']['alone'], [[360.0, 480.0]])
        steps = cs.contract_hook(spec(F05_F09), effect_caps={'b': 105.0}, timing=T(spec(F05_F09)))['steps']
        self.assertEqual(steps[1]['effect_window_s'], 105.0)
        tl, _ = cs.evaluator_timeline(spec(F05_F09), T(spec(F05_F09)))
        self.assertEqual(tl['removal_guard_s'], 15.0)

    def test_window_s_from_the_timing(self):
        h = cs.contract_hook(spec(F05_F09), measured_inputs=inputs(['a', 'b']), timing=T(spec(F05_F09)))
        self.assertEqual(h['measured_inputs']['window_s']['value'], 720.0)

    def test_member_effect_window(self):
        mi = inputs(['a', 'b'])
        mi['members']['a']['effect_window_s'] = N(100.0, 'DECLARED', 'remediated member: effect ends at the remediation')
        r = plan(spec(F05_F09), mi)
        self.assertEqual(r['effect_windows_s'], {'a': 100.0})
        self.assertEqual(r['windows']['members']['a']['effect'], [135.0, 220.0])
        self.assertEqual(r['windows']['members']['a']['alone'], [[135.0, 220.0]])

    def test_multi_source_load(self):
        load = {'front_door_rps': N(0.25, 'DECLARED', 'executor minimum'),
                'streams': [{'service': 'svc-a', 'rps': N(1.0, 'DECLARED', 'design'), 'amplification': N(2.0, 'ESTIMATE', 'closure'),
                             'ops_per_request': N(1.0, 'ESTIMATE', 'one slot op per execution')}]}
        r = plan(spec(F05_F09), load=load)
        self.assertEqual(r['load']['total_rps'], 1.25)
        self.assertAlmostEqual(r['load']['A_eff'], (0.25 * 20.0 + 1.0 * 2.0) / 1.25)
        self.assertEqual(r['shared_budget']['binding']['lam_chosen'] if r['verdict'] == 'COMPOSABLE' else 1.25, 1.25)
        hi = dict(load, streams=[dict(load['streams'][0], rps=N(3.0, 'DECLARED', 'too much'))])
        r = plan(spec(F05_F09), load=hi)
        c = next(c for c in r['causes'] if c['constraint'] == 'load.ingress')
        self.assertEqual((c['class'], c['value'], c['limit']), ('EXECUTOR', 3.25, 3.0))
        self.assertAlmostEqual(cs.targeted_amplification(WORLD, 'svc-x', {'svc-x': 1.0, 'svc-y': 2.0}), 3.0)

    def test_per_target_request_amplification(self):
        mi = inputs(['a', 'b'])
        mi['members']['a']['amplification_per_target_request'] = {
            'family': {'n': 20, 'regime': 'small_dense', 'fault': N(40.0, 'MEASURED', 'k'), 'removal': N(30.0, 'MEASURED', 'k')}}
        h = cs.contract_hook(spec(F05_F09), measured_inputs=mi, timing=T(spec(F05_F09)))
        a = h['measured_inputs']['members']['a']['amplification']['family']
        self.assertAlmostEqual(a['fault']['value'], 1 + 40.0 * 5.0 / 20.0)
        self.assertAlmostEqual(a['removal']['value'], 1 + 30.0 * 5.0 / 20.0)
        self.assertEqual(a['fault']['provenance'], 'ESTIMATE')

    def test_shared_ancestor_cross_term(self):
        w = copy.deepcopy(WORLD)
        w['slots']['front']['calls'] = {'c0': 'svc-m'}
        w['slots']['svc-m'] = {'calls': {'c0': 'svc-a', 'c1': 'svc-b'}}
        s = spec(F05_F09, world=w)
        mi = inputs(['a', 'b'], a={'fault': 3.0, 'removal': 1.2}, b={'fault': 4.0, 'removal': 7.0})
        r = plan(s, mi, world=w)
        self.assertEqual(r['topology']['ancestors'], {'a': ['front', 'svc-m'], 'b': ['front', 'svc-m']})
        self.assertAlmostEqual(r['composition']['peak'], 7.0)          # r2 default: additive, no cross-term
        r = plan(s, mi, world=w, policy={'cross_term': {'basis': 'shared_ancestor', 'include_entry': False}})
        self.assertEqual(r['composition']['cross_term']['rho'], {'a+b': 1.0})
        self.assertAlmostEqual(r['composition']['peak'], 12.0)         # rho 1: the pair multiplies
        self.assertEqual(r['composition']['contract_builder_composition'], 'multiplicative')
        amps = {'a': {'fault': 3.0, 'removal': 1.0}, 'b': {'fault': 4.0, 'removal': 1.0}}
        self.assertAlmostEqual(cs.compose_amplification(amps, 'ab', [['a'], ['b']], rho={frozenset('ab'): 0.25}), 1 + 2 + 3 + 0.25 * 6)
        rw = plan(spec(F05_F09), policy={'cross_term': {'basis': 'shared_ancestor'}})
        self.assertEqual(rw['composition']['cross_term']['rho'], {'a+b': 0.0})   # only the entry service is shared

    def test_roles_from_the_family_adapter(self):
        s = spec(F06_F08)
        req = {FR['sha256']: {'requirements_id': 'test.only-b', 'compound_roles_allowed': ['B']}}
        p = cs.validate(s, T(s), req)
        self.assertEqual(len(p), 1, p)
        self.assertIn('member a (F08) is compound role A', p[0])
        self.assertEqual(cs.validate(s, T(s), {FR['sha256']: {'requirements_id': 'any'}}), [])
        with open(cs.__file__) as fh:
            self.assertNotIn("'F06'", fh.read())   # no family is named in compound_spec

    def test_i2_requirements_and_adapter_bounds(self):
        from factory.iface import fault as i2
        ex = i2.example()
        ref = {'schema': ex['schema'], 'sha256': ex['content_sha256']}
        ms = [mem('a', 'F04', 'svc-d', 'd0', 120, 240, 'datastore_latency'), mem('b', 'F09', 'svc-b', 'd0', 240, 240)]
        ms[0]['fault_requirements'] = ref
        s = spec(ms)
        r = plan(s, requirements={ex['content_sha256']: ex})
        got = {c['constraint']: c['class'] for c in r['causes']}
        self.assertNotIn('spec', got)   # the example allows ['any'] role (I2: 'any' stands alone and allows every role)
        self.assertEqual(got.get('requirements.a.target'), 'TOPOLOGY')   # the example's eligible target is svc-orders/pg-main
        self.assertEqual(got.get('requirements.b'), 'STRUCTURE')         # no record supplied for b
        eb = {'lower': {'k': {'lam': N(9.0, 'DECLARED', 'adapter floor'), 'class': 'STATISTICAL_POWER', 'detail': 'test'}}}
        h = cs.contract_hook(spec(F05_F09), measured_inputs=inputs(['a', 'b']), extra_bounds={'lower': {'a.k': eb['lower']['k']}},
                             timing=T(spec(F05_F09)))
        self.assertIn('a.k', h['policy']['extra_bounds']['lower'])


# D2 acceptance on the evaluator's synthetic independent episode (test_v2_compound): a = F03 on svc-a [180, 420),
# b = F02 on svc-b [300, 540), baseline [0, 120].
sys.path.insert(0, HERE)
import test_v2_compound as tc  # noqa: E402

ACC_WORLD = {'source': 'acceptance test world', 'entry_services': ['fd'],
             'slots': {'fd': {'calls': {'c0': 'svc-a', 'c1': 'svc-b'}}, 'svc-a': {}, 'svc-b': {}}}
ACC_SPEC = spec([mem('a', 'F03', 'svc-a', None, tc.A0, 240), mem('b', 'F02', 'svc-b', None, tc.B0, 240)], window=900.0, sid='acc',
                world=ACC_WORLD)


class TestAcceptance(unittest.TestCase):
    def setUp(self):
        self.plan = cs.plan(ACC_SPEC, T(ACC_SPEC), ACC_WORLD, inputs(['a', 'b']), SAFETY, profile=PROFILE)
        self.assertEqual(self.plan['verdict'], 'COMPOSABLE', self.plan['causes'])

    def evaluate(self, export):
        tl, mem_ = cs.evaluator_timeline(ACC_SPEC, T(ACC_SPEC))
        c = tc.contract(members=mem_, recovery={'members': True})
        return tc.compound.evaluate(export, tc.faults(), tl, [[tc.T0, tc.T0 + 120]], c)

    def test_holm(self):
        self.assertEqual(cs.holm({'x': 0.01, 'y': 0.04, 'z': 0.03}, 0.05), {'x': True, 'z': False, 'y': False})
        self.assertEqual(cs.holm({'x': 0.01, 'y': 0.02}, 0.05), {'x': True, 'y': True})

    def test_plan_states_hypotheses_and_holm(self):
        acc = cs.acceptance_plan(ACC_SPEC, self.plan)
        self.assertEqual(acc['feasibility'], 'FEASIBLE')
        self.assertEqual([c['check_id'] for c in acc['family']], ['M-a-MANIFEST', 'M-b-MANIFEST'])
        for c in acc['family']:
            self.assertTrue(c['H0'] and c['H1'] and c['direction'])
        self.assertEqual(acc['holm']['thresholds'], [0.025, 0.05])
        self.assertIn('not a claim that every valid fault episode', acc['controlled'])
        self.assertTrue(any(n.startswith('COUNTERBALANCED ORDER') for n in acc['design_notes']))
        self.assertEqual(acc['interaction']['status'], 'REPORT_ONLY')

    def test_judge_never_governs(self):
        # review MAJOR-4: acceptance_plan / judge are DRAFT planning aids; the compound rule is q01c v2 on the frozen I4 contract
        acc = cs.acceptance_plan(ACC_SPEC, self.plan)
        self.assertEqual((acc['status'], acc['effective'], acc['governing']), ('DRAFT', False, False))
        self.assertIn('arena.d9.q01c.v2', acc['governed_by'])
        ev = self.evaluate(tc.ind_export(boost=0.3))
        v = cs.judge(acc, ev)
        self.assertEqual((v['disposition'], v['governing'], v['status']), (None, False, 'DRAFT'))
        self.assertEqual(v['advisory_label'], 'ADVISORY_PASS', v['reasons'])
        self.assertNotIn('TRAINABLE', json.dumps({k: x for k, x in v.items() if k not in ('reasons', 'checks', 'acceptance', 'evaluation')}))
        self.assertTrue(common.verify_stamp(v))
        self.assertTrue(all(v['checks'][k]['holm_rejected'] for k in ('M-a-MANIFEST', 'M-b-MANIFEST')))
        v = cs.judge(acc, self.evaluate(tc.ind_export(b_slow=0.0)))
        self.assertEqual((v['disposition'], v['advisory_label']), (None, 'ADVISORY_REJECT'), v['reasons'])
        self.assertTrue(any(r.startswith('M-b-MANIFEST') for r in v['reasons']), v['reasons'])

    def test_powered_interaction_enters_the_family(self):
        acc = cs.acceptance_plan(ACC_SPEC, self.plan, {'interaction_mde': 0.9})
        self.assertEqual(acc['interaction']['status'], 'POWERED', acc['interaction'])
        self.assertEqual(acc['holm']['K'], 4)
        v = cs.judge(acc, self.evaluate(tc.ind_export(boost=0.3)))
        self.assertIn(v['interaction'], ('INTERACTING', 'NOT_DETECTED'))

    def test_required_interaction_unpowered_is_infeasible(self):
        acc = cs.acceptance_plan(ACC_SPEC, self.plan, {'interaction_mde': 1e-6, 'interaction_required': True})
        self.assertEqual(acc['feasibility'], 'INFEASIBLE')
        self.assertEqual(acc['binding']['class'], 'STATISTICAL_POWER')
        self.assertGreater(acc['binding']['value'], acc['binding']['limit'])
        self.assertEqual(cs.judge(acc, self.evaluate(tc.ind_export()))['advisory_label'], 'ADVISORY_INVALID')

    def test_refused_plan_is_infeasible(self):
        r = cs.plan(ACC_SPEC, T(ACC_SPEC), None, inputs(['a', 'b']), SAFETY, profile=PROFILE)
        acc = cs.acceptance_plan(ACC_SPEC, r)
        self.assertEqual((acc['feasibility'], acc['binding']['constraint']), ('INFEASIBLE', 'world.slot_truth'))

    def test_missing_joint_recovery_is_inconclusive(self):
        acc = cs.acceptance_plan(ACC_SPEC, self.plan)
        tl, mem_ = cs.evaluator_timeline(ACC_SPEC, T(ACC_SPEC))
        ev = tc.compound.evaluate(tc.ind_export(boost=0.3), tc.faults(), tl, [[tc.T0, tc.T0 + 120]], tc.contract(members=mem_))
        self.assertEqual(cs.judge(acc, ev)['advisory_label'], 'ADVISORY_INCONCLUSIVE')


if __name__ == '__main__':
    unittest.main()


class TestI7Revision12(unittest.TestCase):
    """I7 1.2 optional fields (observation_window_s, member effect_window_s, min_growth / slow_threshold_s / match) and the I1 1.2+
    per-service / per-slot series conventions."""

    def _spec(self, **member_extra):
        ms = copy.deepcopy(F06_F08)
        for sid, extra in member_extra.items():
            for m in ms:
                if m['step_id'] == sid:
                    m.update(extra)
        return spec(ms)

    def _restamp(self, s, **top):
        d = dict({k: v for k, v in s.items() if k != 'content_sha256'}, **top)
        d = common.stamp(d)
        TIM[d['content_sha256']] = TIM[s['content_sha256']]
        return d

    def test_signal_params_travel_with_the_member(self):
        s = self._spec(a={'min_growth': 7}, b={'match': {'service': 'svc-b'}, 'effect_window_s': 60})
        self.assertEqual(i7.validate(s), [])
        r = cs.resolve(s, T(s))
        by = {m['step_id']: m for m in r['members']}
        self.assertEqual(by['a']['signal'], {'kind': 'queue_backlog', 'min_growth': 7})
        self.assertEqual(by['b']['signal'], {'kind': 'error_ratio', 'match': {'service': 'svc-b'}})
        self.assertEqual(by['b']['effect_window_s'], 60.0)
        tl, mem = cs.evaluator_timeline(s, T(s))
        self.assertEqual(mem['a']['min_growth'], 7)
        self.assertEqual(mem['b']['effect_window_s'], 60.0)
        self.assertEqual(cs.evaluator_timeline(s, T(s), effect_windows={'b': 45})[1]['b']['effect_window_s'], 45.0)

    def test_member_effect_window_bounds_the_plan_windows(self):
        s = self._spec(b={'effect_window_s': 60})
        r = plan(s)
        self.assertEqual(r['effect_windows_s'], {'b': 60.0})
        w = r['windows']['members']['b']
        self.assertAlmostEqual(w['effect'][1] - w['active'][0], 60.0)

    def test_spec_observation_window(self):
        s = self._spec()
        t = T(s)
        ends = max(m['schedule']['onset_s'] + m['schedule']['ttl_s'] for m in cs.resolve(s, t)['members']) - t['first_onset_s']
        ok = self._restamp(s, observation_window_s=int(math.ceil(ends)))
        self.assertEqual(cs.validate(ok, t), [])
        self.assertEqual(cs.resolve(ok)['observation_window_s'], float(int(math.ceil(ends))))   # no timing: first onset 0
        long_ = self._restamp(s, observation_window_s=int(t['observation_window_s']))
        p = cs.validate(long_, t)
        self.assertTrue(any('beyond the executor observation window' in x for x in p), p)
        short = self._restamp(s, observation_window_s=int(ends) - 10)
        self.assertTrue(any('observation_window_s' in x for x in cs.validate(short, t)))   # I7 rule: a member ends after it

    def test_i1_series_convention(self):
        s = self._spec()
        by = {m['step_id']: m for m in s['members']}
        self.assertEqual(cs.i1_series(by['a']), {'section': 'slots', 'key': 'svc-d/q0', 'kind': 'queue', 'series': ['depth', 'consumed']})
        self.assertEqual(cs.i1_series(by['b'])['section'], 'services')
        meas = {'segments': [{'slots': {'svc-d/q0': {'kind': 'queue', 'depth': [0, 1], 'consumed': [3, 3]}},
                              'services': {'svc-e': {'requests': [10, 10], 'errors': [0, 1]}}},
                             {'slots': {'svc-d/q0': {'kind': 'datastore', 'ops': [1]}}}]}
        got, why = cs.i1_member_series(meas, by['a'])
        self.assertEqual([g['segment'] for g in got], [0])
        self.assertEqual(len(why), 1)
        self.assertIn('kind', why[0])
        got, why = cs.i1_member_series(meas, by['b'])
        self.assertEqual((len(got), len(why)), (1, 1))
        self.assertIn('absent', why[0])
