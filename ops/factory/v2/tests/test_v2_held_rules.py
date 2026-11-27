"""Tests for the prospective V2 held-family rules (rules/f02_mta1.py, rules/f03_c4v2.py, rules/f01_visibility.py, rules/lift.py)
and their admission / registry wiring (stdlib unittest; offline; no cluster).

  python3 -I -B ops/factory/v2/tests/test_v2_held_rules.py

Writes only under temporary directories. Reads (read-only, bounded, skipped when unreadable): the 5 sealed V1 F02 and F03 cases
(~/day9-live-roots/LOCAL-RESEARCH-V1 and LOCAL-RESEARCH-V1/approved), and the V1 roots the frozen F01 tool's validity check reads.
The real V2 approved root is only read (it must hold no lift).
"""
import copy
import json
import math
import os
import subprocess
import sys
import tempfile
import unittest
import warnings

HERE = os.path.dirname(os.path.abspath(__file__))
FACTORY = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, FACTORY)
sys.path.insert(0, HERE)

from v2 import admission, common, contract_builder as cb, registry  # noqa: E402
from v2.rules import f01_visibility as F01, f02_mta1 as F02, f03_c4v2 as F03, lift  # noqa: E402
import test_v2_core as core  # noqa: E402

N = cb.num
SEALED_F02 = all(os.path.isfile(v[0]) for v in F02.V1_CASES.values()) and os.path.isdir(F02._ROOTS)
SEALED_F03 = os.path.isdir(F03._ROOTS) and os.path.isdir(os.path.join(F03._LR, 'approved', 'factory'))
F01_V1_ROOTS = os.path.isdir(F01.load_tool().ROOTS)

# dossier section 2 (F02): case -> (pred E2 internal, measured max, B, amp)
F02_TABLE = {'lr-case-p22': (29.42, 16.04, 13.52, 1.02), 'lr-case-p24': (63.09, 52.44, 27.88, 1.88),
             'lr-d2-p10': (61.62, 33.24, 25.44, 1.25), 'lr-d2-p51': (63.02, 30.52, 28.52, 1.04),
             'lr-d2-p58': (33.50, 94.12, 14.64, 6.43)}
# dossier section 2 (F03): case -> (k, n, alpha % as printed)
F03_TABLE = {'lr-d2-p17': (715, 1415, 0.02), 'lr-d3-p04': (420, 821, 0.42), 'lr-d3-p20': (323, 675, 0.88),
             'lr-d3-p23': (312, 564, 1.63), 'lr-d3-p24': (385, 785, 0.53)}


def put(path, data, mode=None):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, 'w') as f:
        f.write(data if isinstance(data, str) else json.dumps(data, indent=1, sort_keys=True) + '\n')
    if mode is not None:
        os.chmod(path, mode)
    return path


def make_lift(d, mod, family, review_text=None):
    """An operator-side adoption in a scratch root (what the operator would do on the live root after the dossier's steps)."""
    dossier = put(d + '/in/DOSSIER-%s.md' % family, '# %s dossier (test)\n' % family)
    decision = put(d + '/in/DECISION-%s.md' % family, 'COMMAND CENTER - %s V2 (test decision text)\n' % family)
    dr = lift.draft(mod.LIFT_ID, family, mod.RULE_ID, mod.RULE_SHA256, os.path.abspath(mod.__file__), dossier, decision)
    rv = review_text if review_text is not None else 'VERDICT: NO BLOCKER\ndraft %s\ndossier %s\nrule %s\n' % (
        dr['content_sha256'], dr['dossier']['sha256'], mod.RULE_SHA256)
    review = put(d + '/in/REVIEW-%s.md' % family, rv)
    return lift.adopt(dr, review, d + '/approved'), dr


def make_f01_record(d, **over):
    draft = common.read_json(F01.DRAFT)
    decision = put(d + '/in/DECISION-F01.md', 'COMMAND CENTER - F01 V2 VISIBILITY AUTHORITY (test)\n')
    review = put(d + '/in/REVIEW-F01.md', 'VERDICT: NO BLOCKER\nrecord %s\nrule %s\ntool %s\n' % (
        F01.FROZEN['record_sha256'], F01.FROZEN['rule_sha256'], F01.FROZEN['tool_sha256']))
    rec = dict(draft, status='ADOPTED', adopted=True, scope='V2', draft_sha256=F01.FROZEN['record_sha256'],
               adoption_evidence={'decision': lift.ref(decision), 'review': lift.ref(review)})
    rec.update(over)
    return put(d + '/approved/factory/PV-F01V-1.json', rec, 0o444)


def f02_obs(i, amp, regime='small_sparse', ratios=None, breaching=0):
    return {'id': i, 'actuator': F02.ACTUATOR, 'regime': regime, 'amp': N(amp, 'MEASURED', 'test'), 'breaching_ticks': breaching,
            'ratios': {m: N(v, 'MEASURED', 'test') for m, v in (ratios or {}).items()}}


def f02_v1_evidence():
    return [f02_obs(c, amp, ratios={'internal': meas / pred}) for c, (pred, meas, _, amp) in sorted(F02_TABLE.items())]


def slot(pred_e2_internal, **stages):
    st = {'E2': {'internal': {'predicted': pred_e2_internal}}}
    st.update(stages)
    return {'traffic_budget': {'slots': [{'episode_mode': 'CONTROLLED_FAULT', 'production_id': 'P000002', 'stages': st}]}}


def ticks(B_values, t_inject, start=-112.5, step=15.0, breaching_at=None):
    out = [{'t': t_inject + start + i * step, 'phase': 'RUNNING', 'internal': float(v), 'observed': {},
            'breaching': breaching_at is not None and i == breaching_at} for i, v in enumerate(B_values)]
    return out


def f01_world(kind, mrps):
    """A synthetic lr-plan (test_lr_f01_visibility.py rworld): front door round-robin to svc-001 and the target svc-002; 'direct':
    svc-001 calls svc-002 on every entry it serves (an observable c-slot caller); 'route_only': no c-slot caller."""
    t = 'svc-002'

    def svc(name, role, calls=(), routing=None):
        ep = {'path': '/work', 'weight': 100, 'calls': [dict(c) for c in calls], 'datastore': []}
        if routing:
            ep['routing'] = {'policy': 'round_robin', 'targets': list(routing)}
        return {'service': {'name': name, 'role': role}, 'endpoints': [ep], 'consumers': []}

    def sync(x):
        return {'kind': 'sync', 'target': x, 'path': '/work', 'timeout_ms': 1000}
    one = [sync('svc-003')] + ([] if kind == 'route_only' else [sync(t)])
    cfgs = {'svc-000': svc('svc-000', 'front_door', routing=['svc-001', t]), 'svc-001': svc('svc-001', 'mid', one),
            t: svc(t, 'mid', [sync('svc-004')]), 'svc-003': svc('svc-003', 'leaf'), 'svc-004': svc('svc-004', 'leaf')}
    s = {'production_id': 'P000002', 'episode_mode': 'CONTROLLED_FAULT', 'target_milli_rps': mrps, 'target_peak_milli_rps': mrps,
         'service_configs': cfgs, 'runtime_containers_by_deployment': ['%s=1x1' % n for n in sorted(cfgs)],
         'scheduled_world_bundle_sha256': 'synthetic', 'controlled_fault': {'actuator_id': 'F-POD-CRASH', 'params': {'pod_count': 1},
                                                                            'target_service': t}}
    return {'schema': 'lr-plan.v1', 'schedule_sha256': 'synthetic-%s-%d' % (kind, mrps), 'slots': [s]}


def fake_v2_f01_stage(root, outage_s, cohort='kind-arena-day9-32vcpu'):
    st = root + '/x-f01/episodes/P000002'
    put(st + '/plan/context.json', {'runtime_cohort_id': cohort})
    put(st + '/run/journal/ep/F-POD-CRASH.json', {'applied_at': '2026-12-01T00:00:00Z',
                                                  'removed_at': '2026-12-01T00:00:0%sZ' % ('%.1f' % outage_s).zfill(3)})


def setUpModule():
    # the frozen F01 tool bytes (9f1df158, never edited) leave files to the garbage collector
    warnings.filterwarnings('ignore', category=ResourceWarning)


# ===================================================================================================== lift records



def f03_design(n_pred_c=None):
    """A FROZEN F03 design (families/f03.py) on the shared small fixture world at error_ppm 500000 (p = 0.5), target svc-000;
    n_pred_c re-stamps it with another planned C sample size (admission tests)."""
    sys.path.insert(0, os.path.join(HERE, 'families'))
    import worlds as W
    from v2.families import f03
    with open(os.path.join(HERE, 'fixtures', 'families', 'f03', 'science-policy.json')) as fh:
        pol = json.load(fh)['policy']   # C-F03 round 2: the design is sized under a policy that names the F03 entries
    d = f03.design(W.world_profile('small'), W.world_measurement('small'), None, policy=pol, error_ppm=500000)
    if n_pred_c is not None:
        d = {k: v for k, v in d.items() if k != 'content_sha256'}
        d['targets'] = [dict(r, n_pred=dict(r['n_pred'], C=float(n_pred_c))) for r in d['targets']]
        d = common.stamp(d)
    return d


def rec_c4(store, case, seed, k, n, p=0.5, d=None):
    return F03.record_c4(store, case, seed, k, n, p, design=d or f03_design(), service='svc-000')

class TestLift(unittest.TestCase):
    def test_absent_lift_is_a_hold(self):
        with tempfile.TemporaryDirectory() as d:
            rec, p = F02.adoption(d)
            self.assertIsNone(rec)
            self.assertTrue(p and 'no adoption record' in p[0] and 'LIFT-F02-MTA-1.json' in p[0])

    def test_adopt_and_verify(self):
        with tempfile.TemporaryDirectory() as d:
            path, _ = make_lift(d, F02, 'F02')
            self.assertEqual(os.stat(path).st_mode & 0o777, 0o444)
            self.assertEqual(F02.adoption(d + '/approved')[1], [])
            with self.assertRaises(lift.LiftRefused):   # write once
                make_lift(d, F02, 'F02')

    def test_tamper_and_drift_void_the_lift(self):
        with tempfile.TemporaryDirectory() as d:
            path, _ = make_lift(d, F03, 'F03')
            os.chmod(path, 0o644)
            self.assertTrue(any('0444' in x for x in F03.adoption(d + '/approved')[1]))
            rec = common.read_json(path)
            rec['family'] = 'F02'
            put(path, rec, 0o444)
            p = F03.adoption(d + '/approved')[1]
            self.assertTrue(any('edited' in x for x in p) and any('family' in x for x in p), p)
        with tempfile.TemporaryDirectory() as d:
            make_lift(d, F03, 'F03')
            other = put(d + '/mod.py', '# other bytes\n')   # the reviewed module bytes changed
            p = lift.verify(d + '/approved', F03.LIFT_ID, 'F03', F03.RULE_ID, F03.RULE_SHA256, other)[1]
            self.assertTrue(any('reviewed bytes' in x for x in p), p)
            p = lift.verify(d + '/approved', F03.LIFT_ID, 'F03', F03.RULE_ID, 'f' * 64, os.path.abspath(F03.__file__))[1]
            self.assertTrue(any('new review' in x for x in p), p)
            os.chmod(d + '/in/DECISION-F03.md', 0o644)
            put(d + '/in/DECISION-F03.md', 'changed\n')
            self.assertTrue(any('decision' in x and 're-hash' in x for x in F03.adoption(d + '/approved')[1]))

    def test_adopt_refusals(self):
        with tempfile.TemporaryDirectory() as d:
            with self.assertRaises(lift.LiftRefused):
                make_lift(d, F02, 'F02', review_text='VERDICT: BLOCKER\n')
        with tempfile.TemporaryDirectory() as d:
            with self.assertRaises(lift.LiftRefused):   # the review must name draft, dossier and rule sha256
                make_lift(d, F02, 'F02', review_text='VERDICT: NO BLOCKER\nnothing named\n')
        dr = {'schema': lift.SCHEMA, 'status': 'DRAFT'}
        with self.assertRaises(lift.LiftRefused):
            lift.adopt(common.stamp(dr), '/nonexistent', os.path.join(lift.PROTECTED[0], 'x'))
        rec, p = lift.verify(os.path.join(lift.PROTECTED[0], 'approved'), F02.LIFT_ID, 'F02', F02.RULE_ID, F02.RULE_SHA256, F02.__file__)
        self.assertTrue(p and 'protected' in p[0])

    def test_the_live_v2_root_holds_no_lift(self):
        """Nothing is lifted by this change: every held family is still held in the real V2 approved root (read-only)."""
        lifts = admission.held_lifts()
        self.assertEqual(sorted(lifts), ['F01', 'F02', 'F03'])
        self.assertTrue(all(lifts[f] for f in lifts), lifts)


# ===================================================================================================== F02-MTA-1

class TestF02(unittest.TestCase):
    def k(self, **over):
        inp = dict({'regime': 'small_sparse', 'evidence': f02_v1_evidence()}, **over)
        k, p = F02.derive(inp)
        return k, p

    def test_rule_pins(self):
        self.assertEqual(F02.RULE_SHA256, common.sha256_obj(F02.RULE))
        self.assertEqual(common.sha256_file(F02.RHO_PATH), F02.RHO_SHA256)
        self.assertEqual(F02.RULE['amplification']['a_floor']['provenance'], 'V1_REFERENCE')
        self.assertEqual(F02.V1_REFERENCE['provenance'], 'V1_REFERENCE')

    def test_derive_v1_world_reproduces_the_dossier_constants(self):
        k, p = self.k()
        self.assertEqual(p, [])
        self.assertEqual(k['A']['value'], 6.43)
        self.assertEqual(k['A']['provenance'], 'V1_REFERENCE')   # floor binds: measured 6.43 is not above it
        self.assertAlmostEqual(k['B_max_rps'], 37.325, places=3)
        self.assertAlmostEqual(k['l1_e2_internal_cap_rps'], 85.409, places=3)
        self.assertEqual(k['rho']['E2']['internal']['value'], 2.81)
        self.assertEqual(k['rho']['E2']['cumulative']['value'], 1.359)
        self.assertEqual(k['rho']['E2']['trace']['value'], 1.043)
        self.assertEqual(k['rho']['E1']['internal']['value'], 1.661)
        self.assertEqual(k['evidence_n'], 5)

    def test_world_evidence_only_raises(self):
        ev = f02_v1_evidence() + [f02_obs('v2-w1', 7.5, ratios={'internal': 3.2})]
        k, p = self.k(evidence=ev)
        self.assertEqual(p, [])
        self.assertEqual((k['A']['value'], k['A']['provenance']), (7.5, 'MEASURED'))
        self.assertEqual((k['rho']['E2']['internal']['value'], k['rho']['E2']['internal']['provenance']), (3.2, 'MEASURED'))
        self.assertLess(k['B_max_rps'], 37.32)
        low = [f02_obs('w%d' % i, 1.4, ratios={'internal': 0.5}) for i in range(6)]
        k, p = self.k(evidence=low)
        self.assertEqual(p, [])
        self.assertEqual(k['A']['value'], 6.43)                      # never lowered below the raise-only floor
        self.assertEqual(k['rho']['E2']['internal']['value'], 2.81)

    def test_derive_refusals(self):
        _, p = self.k(ceilings={'internal': N(301.0, 'DECLARED', 'raise attempt')})
        self.assertTrue(any('never raises a guard ceiling' in x for x in p), p)
        k, p = self.k(ceilings={'internal': N(250.0, 'DECLARED', 'tighter')})
        self.assertEqual((p, k['ceilings']['internal']['value']), ([], 250.0))
        self.assertAlmostEqual(k['B_max_rps'], 250 / (6.43 * 1.25))
        _, p = self.k(stress=N(1.1, 'DECLARED', 'lower'))
        self.assertTrue(any('stress' in x for x in p))
        k, p = self.k(stress=N(1.5, 'DECLARED', 'higher'))
        self.assertEqual((p, k['stress']['value']), ([], 1.5))
        _, p = self.k(regime='small_dense')
        self.assertTrue(any('n = 0 < 5' in x and 'not transferred' in x for x in p), p)
        _, p = self.k(evidence=f02_v1_evidence()[:4])
        self.assertTrue(any('n = 4 < 5' in x for x in p))
        bad = f02_v1_evidence()
        bad[0]['amp'] = N(1.0, 'ESTIMATE', 'not measured')
        _, p = self.k(evidence=bad)
        self.assertTrue(any('MEASURED is required' in x for x in p))
        _, p = self.k(regime=None)
        self.assertTrue(any('regime is required' in x for x in p))
        with tempfile.TemporaryDirectory() as d:
            t = put(d + '/rho.json', common.read_text(F02.RHO_PATH).replace('2.81', '2.80'))
            _, p = self.k(rho_table=t)
            self.assertTrue(any('not the pinned' in x for x in p))

    def test_l1_v1_cases_all_admitted(self):
        k, _ = self.k()
        fr = []
        for c, (pred, _, _, _) in sorted(F02_TABLE.items()):
            r = F02.screen_l1(slot(pred), k)
            self.assertEqual(r['verdict'], 'PASS', (c, r['reasons']))
            fr.append(r['binding']['fraction'])
        self.assertAlmostEqual(min(fr), 0.3446, places=3)
        self.assertAlmostEqual(max(fr), 0.7391, places=3)

    def test_l1_cap_and_fail_closed(self):
        k, _ = self.k()
        self.assertEqual(F02.screen_l1(slot(85.40), k)['verdict'], 'PASS')
        r = F02.screen_l1(slot(85.42), k)
        self.assertEqual(r['verdict'], 'CANNOT_MEET')
        self.assertIn('CANNOT_MEET', r['reasons'][0])
        r = F02.screen_l1(slot(10.0, GATE_A={'queue': {'predicted': 401.0}}), k)   # every stage x metric, rho default 1
        self.assertEqual(r['verdict'], 'CANNOT_MEET')
        self.assertTrue(any('GATE_A queue' in x for x in r['reasons']))
        r = F02.screen_l1(slot(10.0, E1={'internal': {'predicted': 145.0}}), k)    # E1 internal rho 1.661: cap 144.49
        self.assertEqual(r['verdict'], 'CANNOT_MEET')
        self.assertEqual(F02.screen_l1({'traffic_budget': {'slots': [{'episode_mode': 'CONTROLLED_FAULT', 'stages': {
            'GATE_A': {'internal': {'predicted': 1.0}}}}]}}, k)['verdict'], 'CANNOT_MEET')
        self.assertEqual(F02.screen_l1(slot('x'), k)['verdict'], 'CANNOT_MEET')
        self.assertEqual(F02.screen_l1({}, k)['verdict'], 'CANNOT_MEET')

    def test_l2_v1_cases_all_admitted(self):
        k, _ = self.k()
        t = 1000.0
        fr = {}
        for c, (_, meas, B, _) in sorted(F02_TABLE.items()):
            r = F02.screen_l2(ticks([B] * 7, t), t, t, k)
            self.assertEqual(r['verdict'], 'ADMIT', (c, r['reasons']))
            fr[c] = r
        self.assertAlmostEqual(fr['lr-d2-p58']['bound'], 117.67, places=2)
        self.assertGreater(fr['lr-d2-p58']['bound'], 94.12)     # the bound covers the measured p58 peak
        self.assertAlmostEqual(min(r['fraction'] for r in fr.values()), 0.362, places=3)
        self.assertAlmostEqual(max(r['fraction'] for r in fr.values()), 0.764, places=3)

    def test_l2_refusals(self):
        k, _ = self.k()
        t = 1000.0
        self.assertEqual(F02.screen_l2(ticks([37.30] * 7, t), t, t, k)['verdict'], 'ADMIT')
        r = F02.screen_l2(ticks([37.33] * 7, t), t, t, k)
        self.assertEqual(r['verdict'], 'TRAFFIC_ADMISSION_REFUSED')
        self.assertIn('B_max', r['reasons'][0])
        self.assertIn('no injection', r['outcome_on_refusal'])
        r = F02.screen_l2(ticks([10] * 5, t, start=-105), t, t, k)
        self.assertTrue(r['reasons'] and r['reasons'][0].startswith('missing telemetry'))
        r = F02.screen_l2(ticks([10] * 6, t, start=-118, step=8), t, t, k)   # 6 ticks, then 63 s without one
        self.assertTrue(any('gap' in x for x in r['reasons']), r)
        r = F02.screen_l2(ticks([10] * 7, t, breaching_at=6), t, t, k)
        self.assertTrue(any('breaching' in x for x in r['reasons']))
        self.assertEqual(F02.screen_l2(ticks([10] * 7, t), t, t + 1, k)['verdict'], 'TRAFFIC_ADMISSION_REFUSED')   # after injection
        r = F02.screen_l2(ticks([10] * 7, t - 120), t, t, k)      # every tick outside the window
        self.assertEqual(r['verdict'], 'TRAFFIC_ADMISSION_REFUSED')
        r = F02.screen_l2(ticks([10] * 7, t), t + 200, t + 100, k)   # decided early: telemetry not yet there
        self.assertEqual(r['verdict'], 'TRAFFIC_ADMISSION_REFUSED')

    def test_void_and_hold_return(self):
        k, _ = self.k()
        self.assertFalse(F02.void_check(f02_obs('v2-a', 6.43), k)['void'])
        self.assertTrue(F02.void_check(f02_obs('v2-b', 6.44), k)['void'])
        self.assertTrue(F02.void_check(f02_obs('v2-c', 1.0, breaching=1), k)['void'])
        with tempfile.TemporaryDirectory() as d:
            self.assertIsNone(F02.record_void(d, f02_obs('v2-a', 2.0), k))
            p = F02.record_void(d, f02_obs('v2-b', 7.0), k)
            self.assertEqual(os.stat(p).st_mode & 0o777, 0o444)
            self.assertEqual(F02.voids(d), [p])
            c = F02.admission_causes({'step_id': 'a'}, {'prediction': slot(10)}, store=d)
            self.assertEqual(c[0][0], 'AUTHORIZATION_REQUIRED')
            with self.assertRaises(FileExistsError):
                F02.record_void(d, f02_obs('v2-b', 7.0), k)

    def test_pre_injection_gate_refuses_without_lift(self):
        with tempfile.TemporaryDirectory() as d:
            r = F02.pre_injection(d, d, {'regime': 'small_sparse', 'evidence': f02_v1_evidence()}, '/nonexistent', 1000.0, 1000.0)
            self.assertEqual(r['verdict'], 'TRAFFIC_ADMISSION_REFUSED')
            self.assertTrue(r['reasons'][0].startswith('AUTHORIZATION_REQUIRED'))
            make_lift(d, F02, 'F02')
            lp = put(d + '/GUARD-LEDGER.jsonl', '')
            r = F02.pre_injection(d + '/approved', d, {'regime': 'small_sparse', 'evidence': f02_v1_evidence()}, lp, 1000.0, 1000.0)
            self.assertTrue(r['reasons'][0].startswith('missing telemetry'), r)

    @unittest.skipUnless(SEALED_F02, 'sealed V1 F02 evidence not readable')
    def test_sealed_v1_evidence_reproduces_the_table(self):
        ev = F02.v1_evidence()
        for o in ev:
            pred, meas, B, amp = F02_TABLE[o['id']]
            self.assertAlmostEqual(o['B']['value'], B, places=2, msg=o['id'])
            self.assertAlmostEqual(o['amp']['value'], amp, delta=0.006, msg=o['id'])
            self.assertAlmostEqual(o['measured_max']['internal'], meas, places=2)
            self.assertAlmostEqual(o['predicted_e2']['internal'], pred, delta=0.006)
            self.assertEqual(o['breaching_ticks'], 0)
            _, pf8, led8 = F02.V1_CASES[o['id']]
            self.assertEqual((o['sources']['preflight']['sha256'][:8], o['sources']['ledger']['sha256'][:8]), (pf8, led8))
        r = F02.retro()
        self.assertEqual(r['problems'], [])
        self.assertEqual([c['l1'] for c in r['cases']], ['PASS'] * 5)
        self.assertEqual([c['l2'] for c in r['cases']], ['ADMIT'] * 5)
        self.assertFalse(any(c['void_if_v2'] for c in r['cases']))
        self.assertEqual({m: v['value'] for m, v in r['constants']['rho']['E2'].items()},
                         {'internal': 2.81, 'cumulative': 1.359, 'trace': 1.043})


# ===================================================================================================== F03-C4-V2

class TestF03(unittest.TestCase):
    def test_class_b_acceptance_unchanged(self):
        blk, p = F03.acceptance_block()
        self.assertEqual(p, [])
        self.assertEqual(blk['tolerance_non2xx'], 0.05)
        self.assertEqual(F03.RULE['c4']['v1_reference']['tolerance_non2xx'], 0.05)
        with tempfile.TemporaryDirectory() as d:
            src = common.read_text(F03.RELEASE_PY).replace("'tolerance_non2xx': 0.05", "'tolerance_non2xx': 0.06")
            _, p = F03.acceptance_block(put(d + '/factory_release.py', src))
            self.assertTrue(any('class B' in x for x in p) and any('0.06' in x for x in p), p)

    def test_alpha_per_case(self):
        for c, (k, n, a_pct) in F03_TABLE.items():
            self.assertAlmostEqual(100 * F03.alpha(n, 0.5), a_pct, delta=0.006, msg=c)
        self.assertAlmostEqual(100 * F03.alpha(700, 0.5), 0.72, delta=0.005)
        self.assertAlmostEqual(100 * F03.alpha(709, 0.5), 0.85, delta=0.005)

    def test_floor_is_derived_from_the_declared_level(self):
        f = F03.derive_floor(0.5)
        self.assertEqual(f['level'], 0.0085)
        self.assertEqual(f['n_min'], 710)                     # alpha(709) = 0.8520 % > 0.85 %
        self.assertGreater(f['alpha_at_n_min_minus_1'], 0.0085)
        self.assertLessEqual(f['sup_alpha_n_ge_n_min'], 0.0085)
        self.assertLessEqual(f['hoeffding_bound_at_n_h'], 0.0085)
        for n in range(710, f['hoeffding_from_n'] + 1):
            self.assertLessEqual(F03.alpha(n, 0.5), 0.0085)
        self.assertLessEqual(F03.derive_floor(0.5, level=0.008520)['n_min'], 700)   # the dossier's 700 is level 0.852 %
        self.assertGreater(F03.derive_floor(0.5, level=0.005)['n_min'], 710)
        self.assertEqual(F03.V1_REFERENCE['dossier_floor_n'], 700)

    def test_c4_and_power_on_the_v1_cases(self):
        fl = F03.derive_floor(0.5)
        st = {c: F03.judge_c4(k, n, 0.5, floor=fl) for c, (k, n, _) in F03_TABLE.items()}
        self.assertEqual({c: s['status'] for c, s in st.items()},
                         {'lr-d2-p17': 'PASS', 'lr-d3-p04': 'PASS', 'lr-d3-p20': 'PASS', 'lr-d3-p23': 'FAIL', 'lr-d3-p24': 'PASS'})
        self.assertEqual(sorted(c for c, s in st.items() if s['below_power_floor']), ['lr-d3-p20', 'lr-d3-p23'])
        self.assertAlmostEqual(st['lr-d3-p23']['z'], 2.53, places=2)
        self.assertIn('alpha(564)', st['lr-d3-p23']['disclosure'])
        # version 2: the power screen needs the frozen design; the V1 floor stays a disclosed V1 reference (below_power_floor above)
        pw = {c: F03.screen_power({'target_call_rate': N(n / 224.4, 'ESTIMATE', 'test'), 'window_s': N(224.4, 'MEASURED', 'test')}, 0.5)
              for c, (_, n, _) in F03_TABLE.items()}
        self.assertTrue(all(r['verdict'] == 'CANNOT_MEET' and 'frozen design' in r['reasons'][0] for r in pw.values()))
        self.assertAlmostEqual(1 - math.prod(1 - s['alpha_n'] for s in st.values()), 0.0344, places=4)
        self.assertEqual(F03.judge_c4(0, 0, 0.5)['status'], 'MISSING')
        self.assertEqual(F03.judge_c4(28, 50, 0.5)['status'], 'FAIL')   # the V1 REFERENCE band: 0.56 is outside +-0.05
        d = f03_design()
        self.assertEqual(F03.judge_c(d, 'svc-000', 28, 50)['status'], 'INCONCLUSIVE')   # governing F03-C: n 50 has no power
        self.assertEqual(F03.judge_c(d, 'svc-000', 1080, 2000)['status'], 'FAIL')       # 0.54 inside +-0.05, rejected at alpha_C / 4
        self.assertEqual(F03.judge_c(d, 'svc-000', 1000, 2000)['status'], 'PASS')
        self.assertEqual(F03.judge_c4(27, 50, 0.5)['status'], 'PASS')

    def test_power_screen_refusals(self):
        r = F03.screen_power({}, 0.5)
        self.assertEqual(r['verdict'], 'CANNOT_MEET')
        self.assertIn('fail closed', r['reasons'][0])
        r = F03.screen_power({'target_call_rate': 5.0, 'window_s': N(224, 'MEASURED', 't')}, 0.5)   # V1 inputs alone never size n
        self.assertEqual(r['verdict'], 'CANNOT_MEET')
        ok = {'design': f03_design(n_pred_c=1300), 'service': 'svc-000'}
        r = F03.screen_power(ok, 0.5)
        self.assertEqual((r['verdict'], r['n_required'], r['v1_reference']['governing']), ('PASS', 1245, False))
        self.assertEqual(F03.screen_power(dict(ok, design=f03_design()), 0.5)['verdict'], 'CANNOT_MEET')   # 270 < 1245
        self.assertEqual(F03.screen_power(ok, 0.1)['verdict'], 'CANNOT_MEET')                             # p is the design's
        bad = dict(ok['design'], content_sha256='0' * 64)
        self.assertIn('does not verify', F03.screen_power(dict(ok, design=bad), 0.5)['reasons'][0])

    def test_tripwire(self):
        tw = F03.tripwire([dict(id=c, k=k, n=n, p=0.5) for c, (k, n, _) in F03_TABLE.items()])
        g = tw['groups'][0]
        self.assertFalse(tw['tripped'])
        self.assertAlmostEqual(g['offset'], 0.0059, places=4)
        self.assertAlmostEqual(g['bound'], 0.0300, places=4)
        self.assertAlmostEqual(g['phi'], 1.70, places=2)
        biased = [dict(id=c, k=k, n=n, p=0.5) for c, (k, n, _) in F03_TABLE.items()]
        biased += [dict(id='v2-%d' % i, k=1080, n=2000, p=0.5) for i in range(10)]   # each 0.54: every one passes C4
        self.assertTrue(all(F03.judge_c4(1080, 2000, 0.5)['status'] == 'PASS' for _ in [0]))
        self.assertTrue(F03.tripwire(biased)['tripped'])
        two = F03.tripwire([dict(id='a', k=50, n=100, p=0.5), dict(id='b', k=10, n=100, p=0.1)])
        self.assertEqual(len(two['groups']), 2)

    def test_fail_ledger_permanent_reblock_and_registry_hook(self):
        with tempfile.TemporaryDirectory() as d:
            st = F03.state(d)
            self.assertEqual((st['reblocked'], st['fail_count']), (False, 1))   # lr-d3-p23 is FAIL #1
            with self.assertRaises(F03.RuleError):   # version 2: a V2 outcome is judged by the frozen design, never by +-0.05 alone
                F03.record_c4(d, 'lr-d4-fo-p00', 1903000000, 360, 720, 0.5)
            r = rec_c4(d, 'lr-d4-fo-p00', 1903000000, 360, 720)            # n 720 < n_required: INCONCLUSIVE, never a re-block
            self.assertEqual((r['c4']['status'], r['reblock']), ('INCONCLUSIVE', None))
            r = rec_c4(d, 'lr-d4-fo-p01', 1903000001, 1000, 2000)
            self.assertEqual((r['c4']['status'], r['reblock']), ('PASS', None))
            self.assertEqual(common.read_json(r['outcome'])['c4_v1_reference']['governing'], False)
            self.assertIsNone(F03.registry_refusal(d, ['F03']))
            self.assertIsNone(F03.registry_refusal(d, ['F03'], 'QUALIFIED', 1903000001))
            self.assertIn('C4 PASS', F03.registry_refusal(d, ['F03'], 'QUALIFIED', 1903000000))   # INCONCLUSIVE never qualifies
            with self.assertRaises(F03.RuleError):
                rec_c4(d, 'lr-d4-fo-p01', 1903000001, 1000, 2000)          # write once
            with self.assertRaises(F03.RuleError):
                rec_c4(d, 'lr-d3-p23', 1, 312, 564)                       # V1 is never re-recorded
            r = rec_c4(d, 'lr-d4-fo-p02', 1903000002, 400, 720)            # 0.5556: F03-C FAIL at alpha_C / 4 - the second FAIL
            self.assertEqual(r['c4']['status'], 'FAIL')
            self.assertTrue(r['reblock'] and os.stat(r['reblock']).st_mode & 0o777 == 0o444)
            self.assertIn('C4 FAIL #2', common.read_json(r['reblock'])['reason'])
            st = F03.state(d)
            self.assertEqual((st['reblocked'], st['fail_count']), (True, 2))
            self.assertIn('re-blocked permanently', F03.registry_refusal(d, ['F03']))
            c = F03.admission_causes({'step_id': 'a', 'params': {'error_ppm': 500000}}, {}, store=d)
            self.assertEqual(c[0][:2], ('SCIENTIFICALLY_UNSUPPORTED', 'a.F03-C4-V2.reblocked'))
            R = registry.Registry(d)
            with self.assertRaises(registry.RegistryRefused) as e:
                R.begin_attempt('F03', 'small-sparse@2', 'C', 11)
            self.assertIn('re-blocked permanently', str(e.exception))
            with self.assertRaises(registry.RegistryRefused):
                R.begin_attempt('compound:simultaneous:F03+F06', 'small-sparse@2', 'C', 12)
            self.assertEqual(R.begin_attempt('F06', 'small-sparse@2', 'C', 13)['attempt'], 1)   # other families unaffected

    def test_edited_ledger_fails_closed(self):
        with tempfile.TemporaryDirectory() as d:
            r = rec_c4(d, 'lr-d4-fo-p03', 5, 360, 720)
            rec = common.read_json(r['outcome'])
            rec['c4']['status'] = 'PASS'
            rec['c4']['k'] = 1
            os.chmod(r['outcome'], 0o644)
            put(r['outcome'], rec)
            self.assertTrue(F03.state(d)['reblocked'])

    def test_tripwire_reblock_through_the_ledger(self):
        with tempfile.TemporaryDirectory() as d:
            rb = None
            for i in range(12):
                rb = rec_c4(d, 'lr-d4-fo-q%02d' % i, 100 + i, 1030, 2000)['reblock'] or rb   # each PASSes F03-C
            self.assertTrue(rb)
            self.assertIn('tripwire', common.read_json(rb)['reason'])
            self.assertTrue(F03.state(d)['reblocked'])

    @unittest.skipUnless(SEALED_F03, 'sealed V1 F03 evidence not readable')
    def test_sealed_v1_counts(self):
        r = F03.retro()
        self.assertTrue(all(c['matches_dossier'] for c in r['cases']), [(c['case'], c['k'], c['n']) for c in r['cases']])
        self.assertEqual([c['c4_v1_reference'] for c in r['cases']], ['PASS', 'PASS', 'PASS', 'FAIL', 'PASS'])
        self.assertEqual(r['floor']['n_min'], 710)
        self.assertFalse(r['tripwire']['tripped'])


# ===================================================================================================== F01 visibility wrapper

class TestF01(unittest.TestCase):
    def test_frozen_pins(self):
        self.assertEqual(common.sha256_file(F01.TOOL), F01.FROZEN['tool_sha256'])
        self.assertEqual(common.sha256_file(F01.DRAFT), F01.FROZEN['record_sha256'])
        T = F01.load_tool()
        self.assertEqual(T.RULE_SHA256, F01.FROZEN['rule_sha256'])
        self.assertEqual((T.RULE['theta'], T.RULE['outage_shift_s'], T.VALIDITY_FLOOR_S), (0.95, -0.5, 1.30))
        self.assertEqual([o['case'] for o in T.RULE['outages']], ['lr-d2-p09', 'lr-case-p29', 'lr-d2-p43', 'lr-d2-p61', 'lr-d2-p13'])

    def test_not_adopted_refuses_everything(self):
        with tempfile.TemporaryDirectory() as d:
            r = F01.evaluate_plan(f01_world('direct', 4000), d, [d])
            self.assertEqual((r['verdict'], r['class']), ('REFUSE', 'AUTHORIZATION_REQUIRED'))
            self.assertNotIn('tool_result', r)
            y = F01.yield_check([{'id': 'a', 'plan': f01_world('direct', 4000)}], d, [d])
            self.assertEqual((y['verdict'], y['class'], y['screened']), ('REFUSE', 'AUTHORIZATION_REQUIRED', 0))
        r = F01.evaluate_plan(f01_world('direct', 4000))     # the real V2 root: not adopted
        self.assertEqual(r['class'], 'AUTHORIZATION_REQUIRED')

    def test_adoption_checks(self):
        with tempfile.TemporaryDirectory() as d:
            make_f01_record(d)
            self.assertEqual(F01.adoption(d + '/approved')[1], [])
        for over, needle in (({'scope': 'V1'}, 'scope'), ({'status': 'UNSIGNED_DRAFT'}, 'not an ADOPTED'),
                             ({'draft_sha256': 'x'}, 'draft_sha256'), ({'tool': {'sha256': 'f' * 64}}, 'pins tool')):
            with tempfile.TemporaryDirectory() as d:
                make_f01_record(d, **over)
                p = F01.adoption(d + '/approved')[1]
                self.assertTrue(any(needle in x for x in p), (over, p))
        with tempfile.TemporaryDirectory() as d:
            rule = copy.deepcopy(common.read_json(F01.DRAFT)['rule'])
            rule['theta'] = 0.9
            make_f01_record(d, rule=rule, rule_sha256=F01._canon_sha(rule))
            self.assertTrue(any('frozen rule' in x for x in F01.adoption(d + '/approved')[1]))
        with tempfile.TemporaryDirectory() as d:
            p = make_f01_record(d)
            os.chmod(p, 0o644)
            self.assertTrue(any('writable' in x for x in F01.adoption(d + '/approved')[1]))
        p = F01.adoption(os.path.join(lift.PROTECTED[0], 'LOCAL-RESEARCH-V1', 'approved'))[1]
        self.assertTrue(p and 'protected V1 root' in p[0])

    @unittest.skipUnless(F01_V1_ROOTS, 'V1 roots for the tool validity check not readable')
    def test_screen_adopted(self):
        with tempfile.TemporaryDirectory() as d:
            make_f01_record(d)
            ap, v2 = d + '/approved', d + '/v2roots'
            os.makedirs(v2)
            r = F01.evaluate_plan(f01_world('direct', 4000), ap, [v2])
            self.assertEqual(r['verdict'], 'PASS', r['reasons'])
            self.assertGreaterEqual(r['p_obs'], 0.95)
            r = F01.evaluate_plan(f01_world('direct', 1000), ap, [v2])         # low load: touches every 2 s, outage 1.30 s
            self.assertEqual(r['verdict'], 'REFUSE')
            self.assertLess(r['p_obs'], 0.95)
            r = F01.evaluate_plan(f01_world('route_only', 4000), ap, [v2])    # only routing reaches the target
            self.assertEqual((r['verdict'], r['class']), ('REFUSE', 'SCIENTIFICALLY_UNSUPPORTED'))
            r = F01.evaluate_plan(f01_world('direct', 4000), ap, [d + '/missing'])
            self.assertEqual(r['verdict'], 'REFUSE')                          # a missing V2 root fails closed
            fake_v2_f01_stage(v2, 1.0)                                         # a 32-vCPU outage under 1.30 s voids the rule
            r = F01.evaluate_plan(f01_world('direct', 4000), ap, [v2])
            self.assertEqual(r['verdict'], 'REFUSE')
            self.assertTrue(any('void for V2' in x for x in r['reasons']), r['reasons'])
        with tempfile.TemporaryDirectory() as d:
            make_f01_record(d)
            fake_v2_f01_stage(d + '/v2roots', 1.5)
            self.assertEqual(F01.evaluate_plan(f01_world('direct', 4000), d + '/approved', [d + '/v2roots'])['verdict'], 'PASS')

    @unittest.skipUnless(F01_V1_ROOTS, 'V1 roots for the tool validity check not readable')
    def test_yield_check_and_cli(self):
        with tempfile.TemporaryDirectory() as d:
            make_f01_record(d)
            ap, v2 = d + '/approved', d + '/v2roots'
            os.makedirs(v2)
            led = d + '/scratch/P9-LEDGER.jsonl'
            os.makedirs(os.path.dirname(led))
            y = F01.yield_check([{'id': 'route', 'plan': f01_world('route_only', 4000)}, {'id': 'direct', 'plan': f01_world('direct', 4000)}],
                                ap, [v2], led)
            self.assertEqual((y['screened'], y['pass'], y['first_pass'], y['verdict']), (2, 1, 'direct', 'QUALIFIABLE_CANDIDATES_EXIST'))
            self.assertAlmostEqual(y['batch_disclosure']['3'], 1 - 0.95 ** 3)
            self.assertEqual(len(common.read_text(led).splitlines()), 2)
            y = F01.yield_check([{'id': 'low', 'plan': f01_world('direct', 1000)}], ap, [v2])
            self.assertEqual((y['pass'], y['verdict']), (0, 'NOT_QUALIFIABLE_IN_V2'))
            y = F01.yield_check([], ap, [v2], os.path.join(lift.PROTECTED[1], 'x.jsonl'))
            self.assertEqual(y['class'], 'INADMISSIBLE')
            put(d + '/c/route.json', f01_world('route_only', 4000))
            put(d + '/c/direct.json', f01_world('direct', 4000))
            man = put(d + '/c/MANIFEST.json', {'candidates': [{'id': 'route', 'plan': 'route.json'}, {'id': 'direct', 'plan': 'direct.json'}]})
            cmd = [sys.executable, '-I', '-B', os.path.abspath(F01.__file__), 'yield', '--candidates', man, '--v2-root', v2]
            r = subprocess.run(cmd + ['--approved', ap], capture_output=True, text=True, timeout=600)
            self.assertEqual(r.returncode, 0, r.stderr[-800:])
            self.assertEqual(json.loads(r.stdout)['pass'], 1)
            r = subprocess.run(cmd + ['--approved', d + '/empty'], capture_output=True, text=True, timeout=600)
            self.assertEqual(r.returncode, 4)
            self.assertEqual(json.loads(r.stdout)['class'], 'AUTHORIZATION_REQUIRED')


# ===================================================================================================== admission wiring

class TestAdmissionWiring(unittest.TestCase):
    def setUp(self):
        self.e, self.p = core.env(), core.small_profile()
        self.contract = {'id': 'V2-SC-1', 'families': ['F01', 'F02', 'F03', 'F06']}

    def auth(self, s):
        return {'status': 'ADOPTED', 'spec_sha256': core.specmod.spec_sha256(s), 'cluster_uid': 'uid-1', 'seeds': [s['seed']]}

    def spec(self, family, params=None):
        st = {'step_id': 'a', 'family': family, 'target': {'selector': {'name': 'svc-001'}, 'runtime_control': True},
              'params': params or {}, 'start': {'at_s': 0}, 'duration_s': 240, 'cleanup': {'mandatory': True}}
        return core.mk_spec(self.e, self.p, [st], mode=False)

    def admit(self, s, d, fi=None):
        return admission.admit(self.e, self.p, s, self.auth(s), self.contract, approved_root=d + '/approved', store=d, family_inputs=fi)

    def test_holds_without_lift(self):
        with tempfile.TemporaryDirectory() as d:
            for fam, extra in (('F01', None), ('F02', None), ('F03', {'error_ppm': 500000})):
                a = self.admit(self.spec(fam, extra), d)
                self.assertEqual(a['verdict'], 'AUTHORIZATION_REQUIRED', (fam, a['causes']))
                h = [c for c in a['causes'] if c['check'] == 'a.hold.%s' % fam]
                self.assertEqual(len(h), 1)
                self.assertIn('inert' if fam != 'F01' else 'not adopted', h[0]['detail'])
            a = self.admit(self.spec('F03', {'error_ppm': 500000}), d)
            self.assertTrue(any(c['check'] == 'a.hold' for c in a['causes']))      # the V1 RE-BLOCKED state also stands
            self.assertEqual(self.admit(self.spec('F06'), d)['verdict'], 'ADMISSIBLE')   # non-held families unaffected

    def test_f02_lifted(self):
        with tempfile.TemporaryDirectory() as d:
            make_lift(d, F02, 'F02')
            s = self.spec('F02')
            base = {'regime': 'small_sparse', 'evidence': f02_v1_evidence(), 'prediction': slot(33.5)}
            a = self.admit(s, d, {'a': base})
            self.assertEqual(a['verdict'], 'CAPABILITY_MISSING')
            self.assertTrue(any(c['check'] == 'a.F02-MTA-1.L2' for c in a['causes']))
            ok = dict(base, l2_pre_injection_hook={'available': True, 'ref': 'test'})
            self.assertEqual(self.admit(s, d, {'F02': ok})['verdict'], 'ADMISSIBLE')
            a = self.admit(s, d, {'a': dict(ok, prediction=slot(90.0))})
            self.assertEqual(a['verdict'], 'INADMISSIBLE')
            self.assertTrue(any('CANNOT_MEET' in c['detail'] for c in a['causes']))
            self.assertEqual(self.admit(s, d, None)['verdict'], 'INADMISSIBLE')       # no inputs: fail closed
            k, _ = F02.derive(ok)
            F02.record_void(d, f02_obs('v2-x', 9.0), k)
            self.assertEqual(self.admit(s, d, {'a': ok})['verdict'], 'AUTHORIZATION_REQUIRED')

    def test_f03_lifted(self):
        with tempfile.TemporaryDirectory() as d:
            make_lift(d, F03, 'F03')
            s = self.spec('F03', {'error_ppm': 500000})
            good = {'design': f03_design(n_pred_c=1300), 'service': 'svc-000'}      # n_pred >= the design n_required[C] 1245
            a = self.admit(s, d, {'a': good})
            self.assertEqual(a['verdict'], 'ADMISSIBLE', a['causes'])                # the lift replaces the V1 RE-BLOCKED state for V2
            a = self.admit(s, d, {'a': dict(good, design=f03_design())})              # n_pred 270 < 1245
            self.assertEqual(a['verdict'], 'SCIENTIFICALLY_UNSUPPORTED')
            self.assertTrue(any('CANNOT_MEET' in c['detail'] for c in a['causes']))
            self.assertEqual(self.admit(self.spec('F03'), d, {'a': good})['verdict'], 'SCIENTIFICALLY_UNSUPPORTED')   # no error_ppm
            rec_c4(d, 'lr-d4-fo-p09', 99, 300, 720)                               # a V2 F03-C FAIL
            a = self.admit(s, d, {'a': good})
            self.assertEqual(a['verdict'], 'SCIENTIFICALLY_UNSUPPORTED')
            self.assertTrue(any(c['check'] == 'a.F03-C4-V2.reblocked' for c in a['causes']))

    @unittest.skipUnless(F01_V1_ROOTS, 'V1 roots for the tool validity check not readable')
    def test_f01_lifted(self):
        with tempfile.TemporaryDirectory() as d:
            make_f01_record(d)
            os.makedirs(d + '/v2roots')
            s = self.spec('F01')
            self.assertEqual(self.admit(s, d, {'a': {'plan': f01_world('direct', 4000), 'v2_roots': [d + '/v2roots']}})['verdict'], 'ADMISSIBLE')
            a = self.admit(s, d, {'a': {'plan': f01_world('route_only', 4000), 'v2_roots': [d + '/v2roots']}})
            self.assertEqual(a['verdict'], 'SCIENTIFICALLY_UNSUPPORTED')
            self.assertTrue(any(c['check'] == 'a.PV-F01V-1.P9' for c in a['causes']))
            self.assertEqual(self.admit(s, d, {})['verdict'], 'SCIENTIFICALLY_UNSUPPORTED')


class TestCli(unittest.TestCase):
    def run_cli(self, mod, *a):
        r = subprocess.run([sys.executable, '-I', '-B', os.path.abspath(mod.__file__)] + list(a), capture_output=True, text=True, timeout=300)
        return r.returncode, json.loads(r.stdout) if r.stdout.strip().startswith('{') else r.stdout + r.stderr

    def test_rule_and_floor(self):
        rc, doc = self.run_cli(F02, 'rule')
        self.assertEqual((rc, doc['rule_sha256'], doc['binding']), (0, F02.RULE_SHA256, False))
        rc, doc = self.run_cli(F03, 'floor')
        self.assertEqual((rc, doc['n_min'], doc['binding']), (0, 710, False))
        rc, doc = self.run_cli(F01, 'status')
        self.assertEqual((rc, doc['adopted_for_v2']), (4, False))


if __name__ == '__main__':
    unittest.main(verbosity=1)
