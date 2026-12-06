"""Tests for the V2 experiment-specific contract builder (stdlib unittest; synthetic inputs, no cluster).

  nice -n 19 python3 -I -B ops/factory/v2/tests/test_v2_contract_builder.py
"""
import copy
import json
import math
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import common, contract_builder as cb, profile  # noqa: E402

N = cb.num
STEPS = [{'step_id': 'a', 'family': 'F05', 'offset_s': 120.0, 'ttl_s': 240.0},
         {'step_id': 'b', 'family': 'F09', 'offset_s': 240.0, 'ttl_s': 240.0}]
SAFETY = {'ceilings': {k: N(v, 'V1_REFERENCE', 'guard v4') for k, v in cb.GUARD_V4_CEILINGS.items()}}


def amp(fault, removal, n=20, regime='small_dense'):
    return {'family': {'n': n, 'regime': regime, 'fault': N(fault, 'MEASURED', 't'), 'removal': N(removal, 'MEASURED', 't')}}


def member(m=5.0, o=20.0, fault=1.5, removal=1.5, **kw):
    return {'http_mult': N(m, 'ESTIMATE', 'model'), 'ops_per_entry': N(o, 'ESTIMATE', 'model'),
            'amplification': kw.get('amplification') or amp(fault, removal),
            'baseline': {'op_sd_s': N(0.005, 'MEASURED', 't'), 'effect_s': N(kw.get('effect', 0.48), 'MEASURED', 't'),
                         'criterion_s': N(0.24, 'V1_REFERENCE', 't'), 'fault_sd_bound_s': N(0.0722, 'ESTIMATE', 't')},
            'retry_per_load': N(0.2323, 'V1_REFERENCE', 't')}


def inputs(A=20.0, peak=1.6, proven=True, **mk):
    return {'relationship': 'independent',
            'world': {'sum_http_mult': N(A, 'ESTIMATE', 'model'), 'safe_peak_rps': N(peak, 'ESTIMATE', 'model'),
                      'independence': {'proven': proven, 'detail': 'test'}},
            'healthy': {'internal_realized_over_planned': N(1.005, 'MEASURED', 't')},
            'members': {'a': member(**mk.get('a', {})), 'b': member(**mk.get('b', {}))},
            'guard_reference': {'ingress_burst': N(1.478, 'V1_REFERENCE', 't'), 'ingress_quantum': N(0.15, 'V1_REFERENCE', 't'),
                                'spans_per_request': N(3.6011, 'MEASURED', 't'), 'startup_equiv_s': N(687.82, 'V1_REFERENCE', 't'),
                                'queue_depth': N(188.4, 'V1_REFERENCE', 't')},
            'v1_reference': {'factor_internal': {'a': N(4.6934, 'V1_REFERENCE', 't'), 'b': N(1.3591, 'V1_REFERENCE', 't')},
                             'rho_internal': {'a': N(5.7, 'V1_REFERENCE', 't'), 'b': N(5.7, 'V1_REFERENCE', 't')},
                             'e3_stressed_max': N(0.8, 'V1_REFERENCE', 't'), 'stress': N(1.25, 'V1_REFERENCE', 't'),
                             'floor_rps': N(1.15, 'V1_REFERENCE', 't')}}


PROFILE = profile.builtin_profiles()['small-dense']


def build(mi, policy=None, steps=STEPS):
    return cb.build(None, PROFILE, steps, mi, SAFETY, policy)


class TestInputs(unittest.TestCase):
    def test_bare_number_and_bad_provenance_refused(self):
        mi = inputs()
        mi['world']['sum_http_mult'] = 20.0
        with self.assertRaises(cb.ContractError):
            build(mi)
        with self.assertRaises(cb.ContractError):
            N(1.0, 'GUESS', 'x')

    def test_safety_ceiling_never_raised(self):
        s = copy.deepcopy(SAFETY)
        s['ceilings']['internal'] = N(301.0, 'DECLARED', 'raise')
        with self.assertRaises(cb.ContractError):
            cb.build(None, PROFILE, STEPS, inputs(), s)

    def test_every_number_has_provenance_and_stamp(self):
        r = build(inputs())
        self.assertTrue(common.verify_stamp(r))
        self.assertEqual(r['status'], 'DRAFT')
        self.assertFalse(r['effective'])
        for k, v in r['provenance'].items():
            self.assertIn(v['provenance'], cb.PROVENANCES, k)


class TestScheduleAndComposition(unittest.TestCase):
    def test_segments_and_removal(self):
        seg, rem = cb.segments(STEPS)
        self.assertEqual([(a, b, on) for a, b, on in seg], [(120, 240, ('a',)), (240, 360, ('a', 'b')), (360, 480, ('b',))])
        self.assertEqual(rem, [(360.0, 'a', ('b',)), (480.0, 'b', ())])

    def test_peak_multiplier(self):
        mi = inputs(a={'fault': 3.0, 'removal': 1.2}, b={'fault': 4.0, 'removal': 7.0})
        r = build(mi)
        # overlap 3 x 4 = 12; a removed while b active 1.2 x 4 = 4.8; b removed alone 7
        self.assertAlmostEqual(r['amplification']['peak_multiplier'], 12.0)
        self.assertAlmostEqual(r['amplification']['additive_estimate_peak'], 7.0)
        mi = inputs(a={'fault': 3.0, 'removal': 6.0}, b={'fault': 4.0, 'removal': 1.0})
        self.assertAlmostEqual(build(mi)['amplification']['peak_multiplier'], 24.0)

    def test_windows(self):
        w = cb.windows(STEPS, 15.0)
        self.assertEqual(w['baseline'], [0.0, 120.0])
        self.assertEqual(w['members']['a']['alone_s'], 105.0)
        self.assertEqual(w['members']['a']['overlap_s'], 120.0)
        self.assertEqual(w['members']['b']['alone_s'], 120.0)
        self.assertEqual(w['members']['b']['overlap_s'], 105.0)


class TestPower(unittest.TestCase):
    def test_band_rate(self):
        r15, n15 = cb.band_rate(120, 15, 5, 30, 0.8)
        r24, n24 = cb.band_rate(120, 24, 5, 30, 0.8)
        self.assertEqual((n15, n24), (8, 5))
        self.assertLess(r24, r15)
        self.assertEqual(cb.band_rate(120, 30, 5, 30, 0.8)[0], math.inf)
        self.assertGreaterEqual(cb.poisson_sf(30, cb.mu_for(30, 0.8)), 0.8)

    def test_floor_scales_with_ops_per_entry(self):
        lo = build(inputs(a={'o': 10.0}))['members']['a']['lam_floor']
        hi = build(inputs(a={'o': 20.0}))['members']['a']['lam_floor']
        self.assertAlmostEqual(lo, 2 * hi)

    def test_unpowerable_effect(self):
        r = build(inputs(a={'effect': 0.2}))
        self.assertEqual(r['verdict'], 'INADMISSIBLE')
        self.assertTrue(any(c['class'] == 'STATISTICAL_POWER' for c in r['causes']))

    def test_v1_http_floor_optional(self):
        r = build(inputs(), {'target_http_floor': N(1.15, 'V1_REFERENCE', 'lr_traffic_budget.py')})
        self.assertIn('target_http_floor.a', r['envelope']['lower_bounds'])
        self.assertEqual(r['envelope']['lower_bounds']['target_http_floor.a']['class'], 'V1_PLANNING_BUDGET')


class TestEnvelope(unittest.TestCase):
    def test_admissible_candidate(self):
        r = build(inputs())
        self.assertEqual(r['verdict'], 'ADMISSIBLE_CANDIDATE', r['causes'])
        e = r['envelope']
        self.assertIn(e['lam_chosen'], e['world_plans_rps'])
        self.assertLessEqual(e['lam_lo'], e['lam_chosen'])
        self.assertLessEqual(e['lam_chosen'], e['lam_hi'])
        self.assertLessEqual(r['at_rate']['predicted']['internal'], 0.9 * 300 + 1e-9)
        self.assertIn('front door', cb.contract_text(r))

    def test_safety_ceiling_binding(self):
        r = build(inputs(A=40.0, a={'fault': 4.19, 'removal': 7.8}, b={'fault': 4.19, 'removal': 7.8}))
        self.assertEqual(r['verdict'], 'INADMISSIBLE')
        self.assertEqual(r['binding']['class'], 'SAFETY_CEILING')
        self.assertEqual(r['binding']['constraint'], 'guard.internal')

    def test_planning_margin_binding(self):
        # find an amplification where lam_lo's internal lies between 0.9 x and 1.0 x the ceiling
        for x in [1 + i / 50 for i in range(400)]:
            r = build(inputs(a={'fault': x, 'removal': x}, b={'fault': x, 'removal': x}), {'executor': {'plans': 'any'}})
            if r['binding']:
                break
        self.assertEqual(r['binding']['class'], 'V1_PLANNING_BUDGET')

    def test_topology(self):
        r = build(inputs(proven=False))
        self.assertEqual(r['binding']['class'], 'TOPOLOGY')

    def test_executor_no_world_plan(self):
        x = {'fault': 4.0, 'removal': 4.0}
        r = build(inputs(peak=6.0, a=x, b=x))  # world LOW plan 1.5 rps lies above the internal cap (~0.67 rps)
        self.assertEqual(r['verdict'], 'INADMISSIBLE')
        self.assertEqual(r['binding']['class'], 'EXECUTOR')
        r2 = build(inputs(peak=6.0, a=x, b=x), {'executor': {'plans': 'any'}})
        self.assertEqual(r2['verdict'], 'ADMISSIBLE_CANDIDATE')

    def test_class_pool_and_regime_condition(self):
        a = {'family': {'n': 3, 'regime': 'small_sparse', 'fault': N(1.2, 'MEASURED', 'f'), 'removal': N(1.1, 'MEASURED', 'f')},
             'class': {'n': 19, 'regime': 'small_sparse', 'class_id': 'cb', 'fault': N(2.0, 'MEASURED', 'c'),
                       'removal': N(2.5, 'MEASURED', 'c')}}
        mi = inputs()
        mi['members']['a']['amplification'] = a
        r = build(mi)
        self.assertEqual(r['members']['a']['amplification']['fault'], 2.0)
        self.assertIn('capability class', r['members']['a']['amplification']['basis'])
        self.assertTrue(any('small_sparse' in c for c in r['conditions']))
        r = build(mi, {'min_evidence_n': 3})
        self.assertEqual(r['members']['a']['amplification']['fault'], 1.2)

    def test_v1_reference_reproduces_registered_contradiction(self):
        r = build(inputs(A=38.6, a={'m': 5.0}, b={'m': 8.5}))
        v1 = r['v1_reference']
        self.assertTrue(v1['empty'])
        self.assertAlmostEqual(v1['lam_hi_p3d10'] * 38.6, 0.926, places=3)

    def test_amplification_bound(self):
        mi = inputs(A=40.0)
        b = cb.amplification_bound(None, PROFILE, STEPS, mi, SAFETY)
        self.assertGreater(b['x_max'], 1.0)
        self.assertEqual(b['contract']['verdict'], 'ADMISSIBLE_CANDIDATE')
        x = b['x_max'] * 1.01
        mi2 = inputs(A=40.0, a={'fault': x, 'removal': x}, b={'fault': x, 'removal': x})
        self.assertEqual(build(mi2)['verdict'], 'INADMISSIBLE')

    def test_single_member(self):
        mi = inputs()
        del mi['members']['b']
        r = build(mi, steps=[{'step_id': 'a', 'family': 'F05', 'offset_s': 180.0, 'ttl_s': 240.0}])
        self.assertEqual(r['scope']['relationship'], 'single')
        self.assertNotIn('interaction_contrast', r['members']['a']['power_requirements'])


class TestSingleFamilyRun(unittest.TestCase):
    """Run-1-shaped (F06 fault-only E2): fixed plan rate, remediation-limited effect window, a cited ratio acceptance."""
    STEP = [{'step_id': 'a', 'family': 'F06', 'offset_s': 180.0, 'ttl_s': 240.0, 'effect_window_s': 70.7}]

    def mi(self):
        mi = inputs(A=11.0, peak=4.545, a={'m': 2.2, 'o': 2.2})
        del mi['members']['b']
        mi['members']['a']['baseline'] = {'op_sd': N(0.3955, 'MEASURED', 'Bernoulli sd at the smallest V1 effect'),
                                          'effect': N(0.194, 'MEASURED', 'min V1 Q01-EFFECT'),
                                          'criterion': N(0.12, 'V1_REFERENCE', 'Q01 v2 ddf3e512')}
        mi['acceptance'] = {'record': 'Q01 v2', 'sha256': 'ddf3e512'}
        return mi

    def pol(self, rate, **kw):
        return dict({'band': None, 'effect_test': 'acceptance_threshold',
                     'executor': {'plans': 'fixed', 'fixed_rps': N(rate, 'MEASURED', 'plan')}}, **kw)

    def test_effect_window_override(self):
        w = cb.windows(self.STEP, 15.0)
        self.assertEqual(w['members']['a']['alone_s'], 70.7)

    def test_fixed_plan_admissible_and_cited(self):
        r = build(self.mi(), self.pol(1.136), steps=self.STEP)
        self.assertEqual(r['verdict'], 'ADMISSIBLE_CANDIDATE', r['causes'])
        self.assertEqual(r['envelope']['lam_chosen'], 1.136)
        self.assertNotIn('baseline_band', r['members']['a']['power_requirements'])
        self.assertEqual(r['acceptance']['sha256'], 'ddf3e512')
        et = r['members']['a']['power_requirements']['effect_test']
        self.assertLess(et['n_acceptance_threshold'], et['n_significance'])

    def test_fixed_plan_below_power_floor(self):
        r = build(self.mi(), self.pol(0.25, effect_test='significance'), steps=self.STEP)
        self.assertEqual(r['verdict'], 'INADMISSIBLE')
        self.assertEqual(r['binding']['class'], 'STATISTICAL_POWER')

    def test_fixed_plan_above_safety(self):
        mi = self.mi()
        mi['members']['a']['amplification'] = amp(30.0, 30.0)
        r = build(mi, self.pol(2.9), steps=self.STEP)
        self.assertEqual(r['verdict'], 'INADMISSIBLE')
        self.assertIn(r['binding']['class'], ('SAFETY_CEILING', 'V1_PLANNING_BUDGET'))
        self.assertTrue(r['binding']['constraint'].startswith('guard.'))


class TestExtraBounds(unittest.TestCase):
    """Family-adapter bounds (policy.extra_bounds) only add bounds and are named in the binding."""
    STEP = TestSingleFamilyRun.STEP

    def mi(self):
        return TestSingleFamilyRun.mi(self)

    def pol(self, **kw):
        return dict({'band': None, 'executor': {'plans': 'any'}}, **kw)

    def test_absent_is_unchanged(self):
        a = build(self.mi(), self.pol(), steps=self.STEP)
        b = build(self.mi(), self.pol(extra_bounds={}), steps=self.STEP)
        self.assertEqual(a['envelope'], b['envelope'])

    def test_lower_floor_binds(self):
        eb = {'lower': {'f01_visibility': {'lam': N(2.95, 'ESTIMATE', 't'), 'class': 'STATISTICAL_POWER', 'detail': 'visibility'}}}
        r = build(self.mi(), self.pol(extra_bounds=eb), steps=self.STEP)
        self.assertEqual(r['envelope']['lam_lo_from'], 'adapter.f01_visibility')
        self.assertEqual(r['verdict'], 'INADMISSIBLE')
        self.assertEqual(r['binding']['lower_bound_class'], 'STATISTICAL_POWER')
        self.assertIn('extra_bounds.lower.f01_visibility', r['provenance'])

    def test_upper_cap_binds(self):
        eb = {'upper': {'queue_cap': {'lam': N(0.1, 'V1_REFERENCE', 't'), 'class': 'SAFETY_CEILING'}}}
        r = build(self.mi(), self.pol(extra_bounds=eb), steps=self.STEP)
        self.assertEqual(r['envelope']['lam_hi_from'], 'adapter.queue_cap')
        self.assertEqual(r['binding']['class'], 'SAFETY_CEILING')

    def test_bad_class_refused(self):
        eb = {'lower': {'x': {'lam': N(1.0, 'ESTIMATE', 't'), 'class': 'NOPE'}}}
        with self.assertRaises(cb.ContractError):
            build(self.mi(), self.pol(extra_bounds=eb), steps=self.STEP)


class TestV1Reproducible(unittest.TestCase):
    """build() (experiment-contract.v1) stays byte-reproducible for the record: goldens equal the 938618d base revision except the
    'adoption' text (reworded to the truth: no review or approval route, Rule 4), and the
    Run 1 F06 contract is regenerated by tools/run1_f06_contract.py deterministically (release binaries + sealed V1 evidence,
    read-only; skipped when they are absent). The sealed DRAFT 551dbfc9 carried a guard v4 source pin that the tool no longer
    writes (Rule 6), so the regenerated record is compared run against run, not against that DRAFT's bytes."""

    def test_goldens_equal_base_revision(self):
        self.assertEqual(build(inputs())['content_sha256'], '0cf6280b10f165a8ec12eeee0c3b414f3d43de12d342400ca7bcbd54971104f8')
        self.assertEqual(build(inputs(), steps=STEPS[:1])['content_sha256'],
                         'f58e408952d8ebca237295682a9c6e4a703030bb4f2b543fb7314c0620b652b9')

    def test_adoption_field_names_no_approval_route(self):
        a = build(inputs())['adoption']
        for word in ('operator authority', 'independent review', 'delegation'):
            self.assertNotIn(word, a)   # Rule 4: no approval chain; a v1 record is a DRAFT nothing adopts
        self.assertIn('no review or approval record', a)

    def test_run1_pins_no_tool_source(self):
        # Rule 6: the Run 1 tool cites the data records (Q01, FRESHNESS-POLICY-V1) by sha256, never the check / DQ tools' own
        # source; the plan's measured check-tool sha256 is recorded, not compared.
        sys.path.insert(0, os.path.join(os.path.dirname(HERE), 'tools'))
        try:
            import run1_f06_contract as r1
        finally:
            sys.path.pop(0)
        acc = json.dumps(r1.ACCEPTANCE)
        for tool_sha in ('f83193fe', '218f2d7a', '982973ef', '9003b82c', 'tool_sha256'):
            self.assertNotIn(tool_sha, acc)
        self.assertEqual(r1.ACCEPTANCE['q01']['sha256'], 'ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b')
        self.assertEqual(r1.ACCEPTANCE['freshness']['sha256'], '3bc1eeb3e2b9c77a2871b4d4397ef313f1f55c57bb51b0cce28f2b2da8e5b6dd')
        plan = {'checks_toolchain': {'freshness': {'sha256': '1' * 64}, 'trace_check': {'sha256': '2' * 64}}}
        self.assertEqual(r1._plan_pins(plan), 'MATCH')
        with self.assertRaises(SystemExit):
            r1._plan_pins(dict(plan, q01={'sha256': '3' * 64}))

    def test_new_options_absent_change_nothing(self):
        st = [dict(s) for s in STEPS]
        self.assertEqual(build(inputs(), steps=st)['content_sha256'], build(inputs())['content_sha256'])
        self.assertNotIn('judged_s', json.dumps(build(inputs())['schedule']))

    def test_run1_contract_is_deterministic(self):
        import subprocess
        import tempfile
        h = os.path.expanduser('~')
        args = {'dry': os.path.join(h, 'day9-ops/factory-v2/smoke/DRY-RUN-2.txt'),
                'amp': os.path.join(h, 'day9-ops/factory-v2/proposals/run1-f06-contract-evidence/V1-F06-AMPLIFICATION.json'),
                'env': os.path.join(h, 'day9-ops/factory-v2/environments/ENV-kind-arena-day9-2026-11-03T193050Z.json'),
                'bin': os.path.join(h, 'day9-ops/factory-v2/release/2244f550623d/out-a/bin/factory-target')}
        if not all(os.path.exists(p) for p in args.values()):
            self.skipTest('Run 1 inputs (release binaries / evidence) absent')
        tmp = tempfile.mkdtemp()
        got = []
        for n in ('a', 'b'):
            out = os.path.join(tmp, 'RUN1-%s.json' % n)
            p = subprocess.run([sys.executable, '-I', '-B', os.path.join(os.path.dirname(HERE), 'tools', 'run1_f06_contract.py'), '--dry-run',
                                args['dry'], '--amp', args['amp'], '--env', args['env'], '--out', out], capture_output=True, timeout=600)
            self.assertEqual(p.returncode, 0, p.stderr.decode()[-2000:])
            with open(out, 'rb') as f:
                got.append(f.read())
        self.assertEqual(got[0], got[1])
        self.assertNotIn(b'guard_v4_pin', got[0])
        import shutil
        shutil.rmtree(tmp)


if __name__ == '__main__':
    unittest.main()
