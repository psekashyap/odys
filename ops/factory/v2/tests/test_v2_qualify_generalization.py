"""QUALIFY generalization tests (r1 after independent review 1): calibration registry, world-level prospective validation, the
cross-world transfer test with the TRANSFERRED hour-scale component, the bound baseline extension, the hash-bound freeze,
telemetry-quality classification and the verified outcome axes. Offline, deterministic, stdlib only (about 4 min).

  nice -n 19 python3 -I -B ops/factory/v2/tests/test_v2_qualify_generalization.py          (QG_REPORT=1 prints the result rows)

Worlds: tests/qualify_worlds.py (shapes from the generator's recorded regime statistics, 16-201 services, five regimes; seeded
telemetry; the reviewer's jump / regime model `jump_rate_h` / `jump_sd` and iid hour-scale offsets `sigma_seg`). Real sealed
episodes (read-only, ~/factory-store) are replayed by TestRealReplay when the store exists.

Review 1 findings and the tests that pin them (each fails on c301e3c):
  F1  TestHourScale (transferred hour-scale term covers in-stratum drift; drifting strata refuse; within-baseline shifts refuse)
  F2  TestValidation.test_world_level_* (INFEASIBLE = FAIL, world-level, H_MIN, drifting held-out worlds refuse)
  F3  TestValidation.test_coverage_never_widened_beyond_derivation
  F4  TestTransfer.test_parameter_missing_in_derivation_is_insufficient
  F5  TestTransfer.test_round_binding_and_bounds
  F6  TestAxes.test_records_are_verified
  F7  TestTelemetry.test_minor_review_items
Review 2 (delta) findings (each fails on fde4572):
  M1  TestLate (mandatory late pre-injection segment; freeze needs a CONFIRMED late check)
  M2  TestPolicyRevision (composite bound stated; rho_max = alpha would need H_MIN 77)
  M3  TestHourBound (prediction-form hour bound; coverage under heterogeneity)
  M4  TestValidation.test_validation_compares_the_contrast_quantity
  M5  TestLedger (durable per-world attempt ledger), TestAxes (verified records only)
"""
import copy
import json
import math
import os
import re
import stat
import statistics
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from v2 import common, science_policy as sp, qualify_transfer as qt, telemetry_quality as tq  # noqa: E402
from v2.iface import contract as icontract  # noqa: E402
import qualify_worlds as qw  # noqa: E402

P = sp.default_policy()
PP = sp.params(P)
SIG = 'namespace/lograte'
SIGS = [SIG]
TL = [900.0]
TK = '900'
BL, GAP = 1800.0, 600.0
LATE_PLAN = [[3600.0, 900.0]]           # review 2 M1: one late segment 60 min after the baseline end, 15 min (r2 design)
HZ = 3600.0 + 900.0 + GAP + TL[0]        # baseline END -> end of the judged window (after the late segment)
BOUNDS = {'baseline_s': [300.0, 3600.0]}
# timeline: calibration Gate-A evidence ends 2026-11-12T09:00Z; fresh baselines run from 18:00Z (30 min, extensions <= 60 min)
AT, AT1 = '2026-11-12T18:31:00Z', '2026-11-12T19:05:00Z'
DERIVED, VALIDATED_AT = '2026-11-12T09:50:00Z', '2026-11-12T10:00:00Z'
ADOPTED_AT = '2026-11-12T12:00:00Z'
H = 40                                   # >= H_MIN (18); at 40 up to 2 failing worlds are allowed (P(Bin(40, 0.2) <= 2) <= 0.02)
# derivation seed base per regime: small_sparse's first derivation set (seeds 1-4) is INFEASIBLE under the frozen screens (D-STAT-6a /
# memory) and is replaced by seeds 21-24 so that the regime can be exercised; large_dense stays INFEASIBLE for every set tried
# (its hour-scale component is detected by the frozen rules at its count level): it is the stratum-refusal case.
BASE = {'small_sparse': 21, 'small_dense': 1, 'medium_mixed': 1, 'large_sparse': 1, 'large_dense': 1}
REPORT = []


def build(regime, noise=None, hold_noise=None, holdouts=None, cid=None, base=None, hold_seeds=None):
    b = BASE[regime] if base is None else base
    ws = [qw.gate_a_world(regime, s, noise=noise, **kw) for s, kw in enumerate(qw.spanning(regime), b)]
    cal = qt.derive_calibration(cid or 'cal-%s-1' % regime.replace('_', '-'), regime, ws, TL, SIGS, P, DERIVED, 'calibration-preparer')
    seeds = hold_seeds if hold_seeds is not None else range(1000, 1000 + (H if holdouts is None else holdouts))
    hold = [qw.gate_a_world(regime, s, noise=hold_noise if hold_noise is not None else noise, **qw.interior(regime, s)) for s in seeds]
    return cal, qt.validate_calibration(cal, hold, P, VALIDATED_AT, BL)


def fresh_of(w, signals=SIGS, lengths=TL, family='F03', horizon=HZ, registered=None):
    n = sum(len(s['namespace']['requests']) for s in w['baseline_evidence']) * qw.STEP
    return {'features': w['features'], 'baseline_evidence': w['baseline_evidence'], 'signals': signals, 'judged_lengths_s': lengths,
            'family': family, 'horizon_s': horizon, 'registered_baseline_s': n if registered is None else registered}


LEDGER_ROOT = tempfile.mkdtemp(prefix='qg-ledger-')
_LC = [0]
LAST = {}


def new_ledger(world_id, registered, plan=None):
    """A fresh per-test transfer ledger (temporary root) with the world registered BEFORE its baseline (review 2 M5)."""
    _LC[0] += 1
    led = qt.TransferLedger(os.path.join(LEDGER_ROOT, 'l%d' % _LC[0]))
    led.register(world_id, registered, plan or LATE_PLAN, '2026-11-12T17:00:00Z')
    return led


def td(reg, fresh, policy, bounds, at, ledger=None, **kw):
    """Round 0 with a freshly registered ledger unless one is given."""
    if ledger is None:
        ledger = new_ledger((fresh.get('features') or {}).get('world_id'), fresh.get('registered_baseline_s') or 1.0)
    LAST['ledger'] = ledger
    return qt.transfer_decision(reg, fresh, policy, bounds, at, ledger=ledger, **kw)


def judge(reg, w, seed, noise=None, signals=SIGS, **kw):
    """The full pre-registered procedure: register; round 0; on EXTEND_BASELINE extend the same world once and take round 1 bound to
    round 0 (same ledger). The ledger is left in LAST['ledger'] for the late check."""
    d = td(reg, fresh_of(w, signals), P, BOUNDS, AT, **kw)
    if d['decision'] != 'EXTEND_BASELINE':
        return d, w
    w2 = qw.extend(w, seed, d['extension']['additional_seconds'], noise=noise)
    at1 = qw.iso(max([qt.acceptance._t(s['end']) for s in w2['baseline_evidence']] + [qt.acceptance._t(AT)]) + 60)   # after the extension
    return td(reg, fresh_of(w2, signals, registered=d['registered_baseline_s']), P, BOUNDS, at1, prior=d, ledger=LAST['ledger'], **kw), w2


def late_segments(d, w, seed, noise=None, plan=None):
    end = d['baseline']['end']
    return [qw.segment(w['features'], w['rates'], seed, 'late%d' % i, end + a, b, phase='baseline', noise=noise)
            for i, (a, b) in enumerate(plan or LATE_PLAN)]


def confirm(reg, d, w, seed, noise=None):
    """The mandatory late check (review 2 M1) on the planned late segment(s) of the same world."""
    late = late_segments(d, w, seed, noise)
    return qt.late_check(d, w['baseline_evidence'], late, reg, P, qw.iso(qt._ev_end(late) + 60), LAST['ledger']), late


def freeze_times(d, late=None):
    """(freeze_at, onset_at): one minute after the later of the decision, the baseline end and the late check; onset 2 min later."""
    t = max(qt.acceptance._t(d['decided_at']), d['baseline']['end'], (late or {}).get('late_end') or 0.0) + 60
    return qw.iso(t), qw.iso(t + 120)


def stat_lr(seg):
    return math.log((sum(seg['namespace']['requests']) + 0.5) / (TL[0] / qw.STEP))


class Regimes(object):
    """One calibration per regime (validated where the frozen screens allow), shared by the tests (deterministic)."""
    cache = {}

    @classmethod
    def get(cls):
        if not cls.cache:
            reg = qt.empty_registry()
            for r in qw.REGIME_ORDER:
                cand, val = build(r)
                cls.cache[r] = (cand, val)
                reg = qt.add_to_registry(reg, val)
            cls.cache['registry'] = reg
        return cls.cache


def adopted(val):
    ad = dict(qt.adoption_template(val), approved_by='Second Reviewer', decided_at=ADOPTED_AT,
              independent_review={'reviewer': 'Third Party', 'report_sha256': 'a' * 64})
    rv = dict(qt.revision_adoption_template(), approved_by='Operator', decided_at=ADOPTED_AT,
              independent_review={'reviewer': 'Stat Reviewer', 'report_sha256': 'b' * 64})
    return {val['content_sha256']: ad}, rv


# ---------------------------------------------------------------- schema check (subset of JSON Schema used by the schema file)

def schema_problems(x, s, root, path='$'):
    if '$ref' in s:
        s = root['$defs'][s['$ref'].split('/')[-1]]
    out = []
    t = s.get('type')
    types = t if isinstance(t, list) else [t] if t else []
    pyt = {'object': dict, 'array': list, 'string': str, 'integer': int, 'number': (int, float), 'null': type(None), 'boolean': bool}
    if types and not any(isinstance(x, pyt[k]) and not (k in ('integer', 'number') and isinstance(x, bool)) for k in types):
        return ['%s: type %s not %s' % (path, type(x).__name__, types)]
    if 'const' in s and x != s['const']:
        out.append('%s: %r != const %r' % (path, x, s['const']))
    if 'enum' in s and x not in s['enum']:
        out.append('%s: %r not in %s' % (path, x, s['enum']))
    if 'pattern' in s and isinstance(x, str) and not re.search(s['pattern'], x):
        out.append('%s: %r !~ %s' % (path, x, s['pattern']))
    if isinstance(x, dict):
        for k in s.get('required', []):
            if k not in x:
                out.append('%s: missing %s' % (path, k))
        props = s.get('properties', {})
        for k, v in x.items():
            if k in props:
                out += schema_problems(v, props[k], root, path + '.' + k)
            elif s.get('additionalProperties') is False:
                out.append('%s: unexpected %s' % (path, k))
            elif isinstance(s.get('additionalProperties'), dict):
                out += schema_problems(v, s['additionalProperties'], root, path + '.' + k)
    if isinstance(x, list) and 'items' in s:
        for i, v in enumerate(x):
            out += schema_problems(v, s['items'], root, '%s[%d]' % (path, i))
    return out


# ---------------------------------------------------------------- calibration derivation

class TestCalibration(unittest.TestCase):
    def test_candidate_is_stamped_bound_and_never_effective(self):
        cand, val = Regimes.get()['medium_mixed']
        self.assertEqual(cand['status'], 'CANDIDATE')
        self.assertTrue(common.verify_stamp(cand))
        self.assertIs(cand['effective'], False)
        self.assertEqual(len(cand['derivation_worlds']), 4)
        for pv in cand['provenance'].values():
            self.assertTrue(pv['gate_a_coverage']['meets'])                     # D-STAT-4 unchanged for calibration worlds
            self.assertGreaterEqual(pv['gate_a_coverage']['span_s'], sp.DESIGN['MIN_GATE_A_SPAN_S'])
        e = cand['vif'][SIG][TK]
        self.assertEqual(e['status'], 'MEASURED')
        h = e['hour']
        self.assertGreaterEqual(h['gamma_hi'], max(w['gamma'] for w in e['per_world'].values()))   # never below a per-world value
        self.assertEqual(h['nu'], 4 * 2)                                                           # 4 worlds x (3 segments - 1)
        self.assertGreater(h['max_horizon_s'], HZ)
        self.assertEqual(val['status'], 'VALIDATED')
        self.assertEqual(val['supersedes'], cand['content_sha256'])

    def test_registry_matches_schema(self):
        with open(os.path.join(os.path.dirname(HERE), 'qualify_calibrations', 'calibration.schema.json')) as f:
            sch = json.load(f)
        reg = Regimes.get()['registry']
        self.assertEqual(schema_problems(json.loads(json.dumps(reg)), sch, sch), [])
        self.assertEqual(qt.registry_problems(reg), [])
        shipped = qt.load_registry()
        self.assertEqual(shipped['calibrations'], [])                          # no calibration exists yet (nothing fabricated)
        self.assertEqual(schema_problems(shipped, sch, sch), [])

    def test_registry_is_append_only_and_tamper_evident(self):
        reg = Regimes.get()['registry']
        with self.assertRaises(qt.TransferError):
            qt.add_to_registry(reg, Regimes.get()['medium_mixed'][1])
        bad = copy.deepcopy(reg)
        bad['calibrations'][1]['vif'][SIG][TK]['vif_hi'] = 1.0
        self.assertTrue(qt.registry_problems(bad))

    def test_world_without_dstat4_coverage_is_excluded_and_one_stratum(self):
        sp_ = qw.spanning('small_dense')
        short = qw.gate_a_world('small_dense', 9, segments=1, **qw.interior('small_dense', 9))
        cal = qt.derive_calibration('cal-x', 'small_dense', [qw.gate_a_world('small_dense', 1, **sp_[0]), short], TL, SIGS, P, AT, 'p')
        self.assertEqual(cal['status'], 'REFUSED')
        self.assertTrue(any('D-STAT-4' in r for e in cal['excluded_worlds'] for r in e['refusals']))
        mixed = [qw.gate_a_world('small_dense', 1, **sp_[0]), qw.gate_a_world('small_dense', 2, provider='rabbitmq', **sp_[1])]
        self.assertTrue(any('strata' in r for r in qt.derive_calibration('cal-y', 'small_dense', mixed, TL, SIGS, P, AT, 'p')['refusals']))
        early = qt.derive_calibration('cal-e', 'small_dense', [qw.gate_a_world('small_dense', s, **kw) for s, kw in enumerate(sp_, 1)],
                                      TL, SIGS, P, '2026-11-11T20:00:00Z', 'p')
        self.assertEqual(early['status'], 'REFUSED')                           # derived before its evidence ended

    def test_adoption_is_human_only(self):
        _, val = Regimes.get()['medium_mixed']
        self.assertTrue(any('placeholders' in w for w in qt.adoption_problems(qt.adoption_template(val), val, AT)))
        self.assertTrue(qt.revision_adoption_problems(qt.revision_adoption_template(), AT))
        self.assertTrue(qt.revision_adoption_problems(None, AT))


# ---------------------------------------------------------------- F1: the hour-scale component (transferred, not measured)

class TestHourScale(unittest.TestCase):
    def test_hour_term_added_beyond_the_baseline_and_bounded_horizon(self):
        R = Regimes.get()
        w = qw.fresh_world('medium_mixed', 101, BL, **qw.interior('medium_mixed', 101))
        d, w2 = judge(R['registry'], w, 101)
        self.assertEqual(d['decision'], 'ACCEPTED', d['reasons'])
        tv = d['transferred'][SIG][TK]
        self.assertTrue(tv['hour_applied'])
        self.assertAlmostEqual(tv['V_hour'], 2 * R['medium_mixed'][1]['vif'][SIG][TK]['hour']['gamma_hi'])
        self.assertAlmostEqual(tv['V'], tv['V_short'] + tv['V_hour'])
        self.assertGreater(tv['V_contrast'], tv['V'])
        far =td(R['registry'], fresh_of(w, horizon=100 * 3600.0), P, BOUNDS, AT)
        self.assertEqual(far['decision'], 'STATISTICAL_INSUFFICIENT')          # no extrapolation of the hour-scale component
        self.assertTrue(any('no extrapolation of the hour-scale' in r for r in far['reasons']))
        self.assertEqual(td(R['registry'], dict(fresh_of(w), horizon_s=None), P, BOUNDS, AT)['decision'], 'INVALID_INPUT')

    def test_in_stratum_drift_is_covered(self):
        """(a) fresh worlds of the calibrated stratum (its own hour-scale offsets): V >= the true long-run variance (independent
        windows hours apart) and V_contrast >= the true baseline-to-window contrast variance."""
        R = Regimes.get()
        rows = []
        for seed in range(101, 107):
            w = qw.fresh_world('medium_mixed', seed, BL, **qw.interior('medium_mixed', seed))
            d, _ = judge(R['registry'], w, seed)
            if d['decision'] != 'ACCEPTED':
                continue
            tv = d['transferred'][SIG][TK]
            lr = statistics.variance([stat_lr(qw.segment(w['features'], w['rates'], 999, 'tv%d' % i, qw.T0, TL[0])) for i in range(150)])
            cs = []
            for i in range(80):
                t0 = qw.T0 + 7 * 86400.0 + i * 10000.0
                b = qw.segment(w['features'], w['rates'], seed, 'pb%d' % i, t0, BL)
                ww = qw.segment(w['features'], w['rates'], seed, 'pw%d' % i, t0 + BL + GAP, TL[0])
                cs.append(stat_lr(ww) - math.log((sum(b['namespace']['requests']) + 0.5) / (BL / qw.STEP)))
            ct = statistics.variance(cs)
            self.assertLessEqual(lr, tv['V'], seed)
            self.assertLessEqual(ct, tv['V_contrast'], seed)
            rows.append({'seed': seed, 'true_longrun_over_V': lr / tv['V'], 'true_contrast_over_V_contrast': ct / tv['V_contrast']})
        self.assertGreaterEqual(len(rows), 4)
        REPORT.append({'case': 'F1(a) medium_mixed in-stratum', 'rows': rows,
                       'power_cost_mde_multiplier_median': statistics.median(math.sqrt(1 / r['true_contrast_over_V_contrast']) for r in rows)})

    def test_drifting_strata_refuse(self):
        """(b) a stratum whose derivation worlds shift on the hour scale (iid offsets or the reviewer's jump model): the frozen rules
        make the entry INFEASIBLE, so no calibration validates and the 200-service large_dense stratum (whose hour-scale component
        the frozen rules detect at its count level) is refused."""
        for name, nz in (('sigma_seg 0.05', {'sigma_seg': 0.05}), ('jump 1/h x 0.1', {'jump_rate_h': 1, 'jump_sd': 0.1}),
                         ('jump 1/h x 0.3', {'jump_rate_h': 1, 'jump_sd': 0.3})):
            ws = [qw.gate_a_world('medium_mixed', s, noise=nz, **kw) for s, kw in enumerate(qw.spanning('medium_mixed'), 1)]
            c = qt.derive_calibration('cal-drift', 'medium_mixed', ws, TL, SIGS, P, DERIVED, 'p')
            self.assertEqual(c['vif'][SIG][TK]['status'], 'INFEASIBLE', name)
            REPORT.append({'case': 'F1(b) drifting derivation %s' % name, 'entry': 'INFEASIBLE'})
        R = Regimes.get()
        self.assertEqual(R['large_dense'][1]['status'], 'REFUSED')
        w = qw.fresh_world('large_dense', 12, BL, services=200, fan_x=1.0, async_x=1.0)
        d = td(R['registry'], fresh_of(w), P, BOUNDS, AT)
        self.assertIn(d['decision'], ('REFUSED_OUTSIDE_COVERAGE', 'NO_CALIBRATION'))
        REPORT.append({'case': 'F1(b) 200-service large_dense', 'decision': d['decision']})

    def test_jump_model_false_departure(self):
        """(c) the reviewer's e6 jump model (rate 1/h) on fresh worlds judged under the validated medium_mixed calibration, BEFORE
        (r1: null window 10 min after the baseline, no late segment) and AFTER the mandatory late check (r2: null window 10 min after
        the late segment). At jump_sd 0 the false-departure rate is <= nominal with no late-check refusal in-stratum; for jumping
        fresh worlds (outside the stratum) the late check must lower the per-world false-departure rate; rates are REPORTED."""
        R = Regimes.get()
        rows = {}
        for js in (0.0, 0.2):
            nz = {'jump_rate_h': 1, 'jump_sd': js} if js else None
            n = acc = fp = acc2 = fp2 = late_ref = 0
            for seed in range(300, 360):
                w = qw.fresh_world('medium_mixed', seed, BL, noise=nz, **qw.interior('medium_mixed', seed))
                d, w2 = judge(R['registry'], w, seed, noise=nz)
                n += 1
                if d['decision'] != 'ACCEPTED':
                    continue
                acc += 1
                tv = d['transferred'][SIG][TK]
                end = d['baseline']['end']
                z0 = (stat_lr(qw.segment(w['features'], w['rates'], seed, 'null0', end + GAP, TL[0], noise=nz)) - tv['guard_reference'])
                fp += abs(z0 / math.sqrt(tv['V_contrast'])) > 1.959963984540054
                lc, late = confirm(R['registry'], d, w2, seed, nz)
                if lc['status'] != 'CONFIRMED':
                    late_ref += 1
                    continue
                acc2 += 1
                tl_ = lc['parameters'][SIG][TK]                     # r2: the late segment is the reference (closest to onset)
                z = (stat_lr(qw.segment(w['features'], w['rates'], seed, 'null', qt._ev_end(late) + GAP, TL[0], noise=nz))
                     - tl_['guard_reference']) / math.sqrt(tl_['V_contrast'])
                fp2 += abs(z) > 1.959963984540054
            rows[js] = {'case': 'M1 e6 jump_sd %g' % js, 'worlds': n, 'accepted_r1': acc, 'false_departure_per_world_r1': fp / n,
                        'late_refusals': late_ref, 'accepted_r2': acc2, 'false_departure_per_world_r2': fp2 / n,
                        'false_departure_among_accepted_r2': fp2 / acc2 if acc2 else None}
            REPORT.append(rows[js])
        self.assertGreater(rows[0.0]['accepted_r2'], 50)
        self.assertEqual(rows[0.0]['late_refusals'], 0)
        self.assertLessEqual(rows[0.0]['false_departure_per_world_r2'], 0.05)
        self.assertLessEqual(rows[0.2]['false_departure_per_world_r2'], rows[0.2]['false_departure_per_world_r1'])

    def test_within_baseline_level_shift_refuses(self):
        R = Regimes.get()
        w = qw.fresh_world('medium_mixed', 111, BL, **qw.interior('medium_mixed', 111))
        b = w['baseline_evidence'][0]
        h = len(b['namespace']['requests']) // 2
        b['namespace']['requests'] = b['namespace']['requests'][:h] + [int(c * 1.15) for c in b['namespace']['requests'][h:]]
        d = td(R['registry'], fresh_of(w), P, BOUNDS, AT)
        self.assertEqual(d['decision'], 'NOT_EQUIVALENT')
        self.assertTrue(any(x.get('param') == 'level_stability' and x['status'] == 'FAIL' for x in d['tests']))


# ---------------------------------------------------------------- F2 / F3: validation

class TestValidation(unittest.TestCase):
    def test_h_min_and_tolerance_rule(self):
        self.assertEqual(qt.holdout_min(P), 18)
        self.assertEqual(qt.allowed_failures(17, P), -1)
        self.assertEqual(qt.allowed_failures(18, P), 0)
        self.assertEqual(qt.allowed_failures(40, P), 2)
        for Hh in (18, 30, 40, 60):          # the guarantee: P(VALIDATED | per-world failure rate 1 - power) <= SELFTEST_GAMMA
            x = qt.allowed_failures(Hh, P)
            self.assertLessEqual(qt.acceptance._binom_cdf(x, Hh, 0.2), PP['SELFTEST_GAMMA'])
        cand, _ = Regimes.get()['medium_mixed']
        few = qt.validate_calibration(cand, [qw.gate_a_world('medium_mixed', s, **qw.interior('medium_mixed', s)) for s in range(1000, 1010)],
                                      P, VALIDATED_AT, BL)
        self.assertEqual(few['status'], 'REFUSED')
        self.assertTrue(any('H_MIN' in r for r in few['refusals']))

    def test_world_level_infeasible_counts_as_fail(self):
        _, val = Regimes.get()['medium_mixed']
        fails = [w for w in val['validation']['worlds'] if w['status'] == 'FAIL']
        self.assertTrue(any('INFEASIBLE' in m for w in fails for m in w['why']))      # (on c301e3c skipped, not counted)
        self.assertEqual(val['validation']['failing_worlds'], len(fails))
        self.assertLessEqual(len(fails), val['validation']['allowed_failing_worlds'])

    def test_world_level_drifting_holdouts_refuse(self):
        cand, _ = Regimes.get()['medium_mixed']
        for share, nz in ((1.0, {'sigma_seg': 0.2}), (0.3, {'sigma_seg': 0.2}), (0.3, {'jump_rate_h': 1, 'jump_sd': 0.1})):
            nd = int(round(H * share))
            hold = [qw.gate_a_world('medium_mixed', s, noise=nz if i < nd else None, **qw.interior('medium_mixed', s))
                    for i, s in enumerate(range(3000, 3000 + H))]
            v = qt.validate_calibration(cand, hold, P, VALIDATED_AT, BL)
            self.assertEqual(v['status'], 'REFUSED', (share, nz, v['validation']['failing_worlds']))
            REPORT.append({'case': 'F2 drifting held-out share %g %s' % (share, nz), 'status': v['status'],
                           'failing_worlds': v['validation']['failing_worlds'], 'H': v['validation']['H']})
        w = qw.gate_a_world('medium_mixed', 1, **qw.spanning('medium_mixed')[0])          # a derivation world reused
        self.assertEqual(qt.validate_calibration(cand, [w], P, VALIDATED_AT, BL)['status'], 'REFUSED')
        with self.assertRaises(qt.TransferError):
            qt.validate_calibration(Regimes.get()['medium_mixed'][1], [w], P, VALIDATED_AT, BL)

    def test_validation_compares_the_contrast_quantity(self):
        """M4: each held-out check compares the world's own contrast variance (within x (1 + T / baseline) + 2 gamma_own) with the
        transferred V_contrast (on fde4572 only V_point vs V); a calibration whose VIF and hour bound are shrunk fails on it."""
        cand, val = Regimes.get()['medium_mixed']
        ck = [c for c in val['validation']['checks'] if 'own_contrast' in c]
        self.assertTrue(ck)
        self.assertTrue(all(c['own_contrast'] <= c['transferred_V_contrast'] for c in ck if c['status'] == 'PASS'))
        rec = {k: v for k, v in copy.deepcopy(cand).items() if k != 'content_sha256'}
        e = rec['vif'][SIG][TK]
        e['vif_hi'] *= 0.02
        e['hour']['gamma_hi'] *= 1e-3
        shrunk = common.stamp(rec)
        hold = [qw.gate_a_world('medium_mixed', s, **qw.interior('medium_mixed', s)) for s in range(1000, 1004)]
        v = qt.validate_calibration(shrunk, hold, P, VALIDATED_AT, BL)
        self.assertEqual(v['status'], 'REFUSED')
        self.assertTrue(any('own contrast variance' in m for w in v['validation']['worlds'] for m in w['why']))

    def test_coverage_never_widened_beyond_derivation(self):
        for r in ('small_dense', 'medium_mixed', 'large_sparse'):
            cand, val = Regimes.get()[r]
            self.assertEqual(val['coverage']['numeric'], cand['coverage']['numeric'])
            self.assertEqual(val['coverage']['counts_per_window'], cand['coverage']['counts_per_window'])
            passed = {w['world_id'] for w in val['validation']['worlds'] if w['status'] == 'PASS'}
            for p, mx in val['coverage']['noise_max']['namespace'].items():
                if mx is None:
                    continue
                self.assertGreaterEqual(mx, cand['coverage']['noise_max']['namespace'][p])
            self.assertTrue(passed)
        # a REFUSED validation keeps the candidate coverage untouched (on c301e3c a failing held-out world could widen it)
        cand, _ = Regimes.get()['medium_mixed']
        hold = [qw.gate_a_world('medium_mixed', s, noise={'sigma': 0.25}, **qw.interior('medium_mixed', s)) for s in range(4000, 4018)]
        v = qt.validate_calibration(cand, hold, P, VALIDATED_AT, BL)
        self.assertEqual(v['status'], 'REFUSED')
        self.assertEqual(v['coverage'], cand['coverage'])


# ---------------------------------------------------------------- transfer

class TestTransfer(unittest.TestCase):
    def test_inside_coverage_accepted_across_regimes(self):
        R = Regimes.get()
        for regime in qw.REGIME_ORDER:
            val = R[regime][1]
            if val['status'] != 'VALIDATED':
                REPORT.append({'regime': regime, 'calibration': val['status'], 'refusals': val['refusals'][-1:]})
                continue
            accepted = 0
            for seed in (101, 102, 103):
                w = qw.fresh_world(regime, seed, BL, **qw.interior(regime, seed))
                d, _ = judge(R['registry'], w, seed)
                self.assertTrue(common.verify_stamp(d))
                self.assertNotEqual(d['decision'], 'EXTEND_BASELINE')
                ratio = None
                if d['decision'] == 'ACCEPTED':
                    accepted += 1
                    self.assertEqual(d['selected']['calibration_id'], 'cal-%s-1' % regime.replace('_', '-'))
                    self.assertEqual(d['usable_for'], 'DRAFT')
                    own = qt.world_entry(qw.gate_a_world(regime, seed, **qw.interior(regime, seed)), TL, SIGS, PP)
                    o = own['signals'][SIG][TK]
                    if 'V_point' in o:
                        ratio = o['V_point'] / d['transferred'][SIG][TK]['V']
                        self.assertLessEqual(ratio, 1.0, (regime, seed))
                REPORT.append({'regime': regime, 'seed': seed, 'services': w['features']['services'], 'decision': d['decision'],
                               'looks': d['extension_round'] + 1, 'baseline_s': d['baseline'].get('seconds'),
                               'own_longrun_over_V': ratio})
            self.assertGreaterEqual(accepted, 1, regime)
        self.assertGreaterEqual(sum(R[r][1]['status'] == 'VALIDATED' for r in qw.REGIME_ORDER), 4)

    def test_outside_coverage_refused(self):
        R = Regimes.get()
        reg = R['registry']
        only_small = qt.add_to_registry(qt.empty_registry(), R['small_sparse'][1])
        cases = {'200 services vs a 16-26 service calibration': (only_small, qw.fresh_world('large_dense', 7, BL, services=200)),
                 '15 services': (reg, qw.fresh_world('small_sparse', 8, BL, services=15)),
                 'provider mix rabbitmq': (reg, qw.fresh_world('small_dense', 9, BL, provider='rabbitmq', **qw.interior('small_dense', 9))),
                 'host profile (mac)': (reg, qw.fresh_world('small_dense', 10, BL, host='darwin-amd64-docker-desktop',
                                                            **qw.interior('small_dense', 10)))}
        for name, (rg, w) in cases.items():
            d = td(rg, fresh_of(w), P, BOUNDS, AT)
            self.assertEqual(d['decision'], 'REFUSED_OUTSIDE_COVERAGE', (name, d['decision']))
            self.assertEqual(d['transferred'], {})
            REPORT.append({'case': name, 'decision': d['decision'], 'first_problem': d['candidates'][0]['problems'][0]})
        w = qw.fresh_world('small_dense', 11, BL, **qw.interior('small_dense', 11))
        w2 = copy.deepcopy(w)
        w2['features']['generator_sha'] = 'f' * 40
        self.assertEqual(td(reg, fresh_of(w2), P, BOUNDS, AT)['decision'], 'REFUSED_OUTSIDE_COVERAGE')
        d = td(reg, fresh_of(w, lengths=[1800.0]), P, BOUNDS, AT)
        self.assertEqual(d['decision'], 'REFUSED_OUTSIDE_COVERAGE')

    def test_measured_mismatch_inside_structural_coverage(self):
        reg = Regimes.get()['registry']
        loud = qw.fresh_world('medium_mixed', 31, BL, noise={'sigma': 0.25}, **qw.interior('medium_mixed', 31))
        d = td(reg, fresh_of(loud), P, BOUNDS, AT)
        self.assertEqual(d['decision'], 'NOT_EQUIVALENT', d['tests'])
        amp = qw.fresh_world('medium_mixed', 32, BL, rps_per_service=5.0, **qw.interior('medium_mixed', 32))
        d = td(reg, fresh_of(amp), P, BOUNDS, AT)
        self.assertEqual(d['decision'], 'NOT_EQUIVALENT')
        self.assertTrue(any(t['status'] == 'FAIL' and t['param'] == 'counts_per_window' for t in d['tests']))

    def test_one_preregistered_test_no_shopping(self):
        _, qv = Regimes.get()['medium_mixed']
        _, lv = build('medium_mixed', noise={'sigma': 0.25}, cid='cal-z-loud')
        if lv['status'] != 'VALIDATED':
            self.skipTest('the loud calibration did not validate: %s' % lv['refusals'][-1:])
        reg = qt.add_to_registry(qt.add_to_registry(qt.empty_registry(), qv), lv)
        w = qw.fresh_world('medium_mixed', 41, BL, noise={'sigma': 0.25}, **qw.interior('medium_mixed', 41))
        d = td(reg, fresh_of(w), P, BOUNDS, AT)
        self.assertEqual(d['selected']['calibration_id'], 'cal-medium-mixed-1')
        self.assertEqual(d['decision'], 'NOT_EQUIVALENT')

    def test_parameter_missing_in_derivation_is_insufficient(self):
        """F4: a calibrated parameter missing in any derivation world gives noise_max None, and every fresh decision is INSUFFICIENT
        (on c301e3c the parameter dropped out of noise_max and was never tested)."""
        _, val = Regimes.get()['medium_mixed']
        dw = [{'world_id': i, 'noise': copy.deepcopy(val['provenance'][i]['noise'])} for i in val['derivation_worlds']]
        del dw[0]['noise']['namespace']['phi']
        self.assertIsNone(qt._noise_max(dw, ['namespace'])['namespace']['phi'])
        rec = {k: v for k, v in val.items() if k != 'content_sha256'}
        rec['coverage'] = dict(val['coverage'], noise_max=qt._noise_max(dw, ['namespace']))
        rec['calibration_id'] = 'cal-missing-phi'
        reg = qt.add_to_registry(qt.empty_registry(), common.stamp(rec))
        for seed in (101, 102):
            w = qw.fresh_world('medium_mixed', seed, BL, **qw.interior('medium_mixed', seed))
            d = td(reg, fresh_of(w), P, BOUNDS, AT)
            self.assertEqual(d['decision'], 'STATISTICAL_INSUFFICIENT')
            self.assertTrue(any(t['param'] == 'phi' and t['status'] == 'INSUFFICIENT' for t in d['tests']))

    def test_round_binding_and_bounds(self):
        """F5: round 1 only with the stamped round-0 EXTEND decision of the same world and its registered baseline prefix; the
        baseline length must be the registered length and inside bounds.baseline_s; no third look."""
        R = Regimes.get()
        reg = R['registry']
        ext = None
        for seed in range(201, 216):
            w = qw.fresh_world('medium_mixed', seed, 600.0, **qw.interior('medium_mixed', seed))
            led = new_ledger(w['features']['world_id'], 600.0)
            d = qt.transfer_decision(reg, fresh_of(w), P, BOUNDS, AT, ledger=led)
            if d['decision'] == 'EXTEND_BASELINE':
                ext = (seed, w, d, led)
                break
        self.assertIsNotNone(ext)
        seed, w, d0, led = ext
        w2 = qw.extend(w, seed, d0['extension']['additional_seconds'])
        tampered = common.stamp(dict({k: v for k, v in d0.items() if k != 'content_sha256'}, world_id='other'))
        self.assertEqual(qt.transfer_decision(reg, fresh_of(w2, registered=600.0), P, BOUNDS, AT1, prior=tampered, ledger=led)['decision'],
                         'INVALID_INPUT')
        forged = dict(d0, extension_round=0)
        forged['baseline'] = dict(d0['baseline'], seconds=1.0)
        self.assertEqual(qt.transfer_decision(reg, fresh_of(w2, registered=600.0), P, BOUNDS, AT1, prior=forged, ledger=led)['decision'],
                         'INVALID_INPUT')
        other = qw.fresh_world('medium_mixed', seed, 600.0 + d0['extension']['additional_seconds'], **qw.interior('medium_mixed', seed))
        self.assertEqual(qt.transfer_decision(reg, fresh_of(other, registered=600.0), P, BOUNDS, AT1, prior=d0, ledger=led)['decision'],
                         'INVALID_INPUT')                                                                       # no prefix
        ok = qt.transfer_decision(reg, fresh_of(w2, registered=600.0), P, BOUNDS, AT1, prior=d0, ledger=led)
        self.assertNotIn(ok['decision'], ('EXTEND_BASELINE', 'INVALID_INPUT'), ok['reasons'])
        self.assertEqual((ok['extension_round'], ok['prior_sha256']), (1, d0['content_sha256']))
        self.assertEqual(qt.transfer_decision(reg, fresh_of(w2, registered=600.0), P, BOUNDS, AT1, prior=d0, ledger=led)['decision'],
                         'INVALID_INPUT')                                                                       # round 1 once
        self.assertEqual(qt.transfer_decision(reg, fresh_of(w2, registered=600.0), P, BOUNDS, AT1, ledger=led)['decision'],
                         'INVALID_INPUT')                                                                       # round 0 never again
        self.assertEqual(qt.transfer_decision(reg, fresh_of(w2), P, BOUNDS, AT1, prior=ok, ledger=led)['decision'], 'INVALID_INPUT')
        tiny = qw.fresh_world('medium_mixed', 77, 120.0, **qw.interior('medium_mixed', 77))
        d = td(reg, fresh_of(tiny), P, BOUNDS, AT)
        self.assertEqual(d['decision'], 'INVALID_INPUT')                        # 120 s < bounds.baseline_s minimum 300 s
        self.assertTrue(any('minimum' in r for r in d['reasons']))

    def test_missing_evidence_is_never_accepted(self):
        reg = Regimes.get()['registry']
        w = qw.fresh_world('medium_mixed', 51, BL, **qw.interior('medium_mixed', 51))
        self.assertEqual(td(reg, dict(fresh_of(w), baseline_evidence=[]), P, BOUNDS, AT)['decision'], 'INVALID_INPUT')
        post = copy.deepcopy(w)
        post['baseline_evidence'][0]['phase'] = 'fault'
        self.assertEqual(td(reg, fresh_of(post), P, BOUNDS, AT)['decision'], 'INVALID_INPUT')
        silent = copy.deepcopy(w)
        silent['baseline_evidence'][0]['namespace']['requests'] = [0] * len(silent['baseline_evidence'][0]['namespace']['requests'])
        self.assertNotEqual(td(reg, fresh_of(silent), P, BOUNDS, AT)['decision'], 'ACCEPTED')
        nof = copy.deepcopy(w)
        del nof['features']['regime']
        self.assertEqual(td(reg, fresh_of(nof), P, BOUNDS, AT)['decision'], 'INVALID_INPUT')
        self.assertEqual(td(qt.empty_registry(), fresh_of(w), P, BOUNDS, AT)['decision'], 'NO_CALIBRATION')
        self.assertEqual(td(reg, fresh_of(w), P, BOUNDS, '2026-11-12T00:00:00Z')['decision'], 'INVALID_INPUT')

    def test_deterministic_and_frozen_only_with_adoptions(self):
        R = Regimes.get()
        val = R['medium_mixed'][1]
        w = qw.fresh_world('medium_mixed', 102, BL, **qw.interior('medium_mixed', 102))
        a, _ = judge(R['registry'], w, 102)
        b, _ = judge(R['registry'], w, 102)                                   # another ledger root: compare without it
        strip = lambda x: {k: v for k, v in x.items() if k not in ('content_sha256', 'ledger', 'prior_sha256')}  # noqa: E731
        self.assertEqual(strip(a), strip(b))
        self.assertEqual(a['decision'], 'ACCEPTED')
        ads, rv = adopted(val)
        self.assertEqual(qt.adoption_problems(list(ads.values())[0], val, AT), [])
        d2, _ = judge(R['registry'], w, 102, adoptions=ads, revision_adoption=rv)
        self.assertEqual(d2['usable_for'], 'FROZEN')
        bad = {k: dict(v, approved_by='calibration-preparer') for k, v in ads.items()}
        d3, _ = judge(R['registry'], w, 102, adoptions=bad, revision_adoption=rv)
        self.assertEqual(d3['usable_for'], 'DRAFT')


# ---------------------------------------------------------------- freeze

class TestFreeze(unittest.TestCase):
    def setUp(self):
        R = Regimes.get()
        w = qw.fresh_world('medium_mixed', 103, BL, **qw.interior('medium_mixed', 103))
        self.d, self.w = judge(R['registry'], w, 103)
        self.assertEqual(self.d['decision'], 'ACCEPTED', self.d['reasons'])
        self.lc, self.late = confirm(R['registry'], self.d, self.w, 103)
        self.assertEqual(self.lc['status'], 'CONFIRMED', self.lc['reasons'])

    def test_freeze_binds_and_verifies(self):
        fz_at, on = freeze_times(self.d, self.lc)
        fz = qt.freeze(self.d, self.lc, fz_at, 'operator', planned_onset_at=on)
        self.assertEqual(fz['status'], 'FROZEN_PROSPECTIVE')
        self.assertEqual(fz['late_sha256'], self.lc['content_sha256'])
        ev = self.w['baseline_evidence']
        self.assertEqual(qt.verify_freeze(fz, self.d, on, ev, self.lc), [])
        self.assertTrue(qt.verify_freeze(fz, self.d, on, ev))                                       # no late record
        self.assertTrue(qt.verify_freeze(fz, self.d, fz_at, ev, self.lc))                           # onset not after freeze
        far = qw.iso(self.d['baseline']['end'] + HZ + 60)
        self.assertTrue(any('horizon' in x for x in qt.verify_freeze(fz, self.d, far, ev, self.lc)))
        bad = copy.deepcopy(fz)
        bad['parameters'][SIG][TK]['V'] *= 10
        self.assertTrue(qt.verify_freeze(bad, self.d, on, ev, self.lc))
        other = copy.deepcopy(ev)
        other[0]['namespace']['requests'][0] += 1
        self.assertTrue(qt.verify_freeze(fz, self.d, on, other, self.lc))
        with self.assertRaises(qt.TransferError):
            qt.freeze(self.d, self.lc, fz_at, 'operator', planned_onset_at=far)
        with self.assertRaises(qt.TransferError):                                                   # a late check of another decision
            qt.freeze(self.d, common.stamp(dict({k: v for k, v in self.lc.items() if k != 'content_sha256'}, decision_sha256='0' * 64)),
                      fz_at, 'operator')
        with self.assertRaises(qt.TransferError):                                                   # freeze before the late segment ended
            qt.freeze(self.d, self.lc, qw.iso(self.lc['late_end'] - 60), 'operator')
        refused = common.stamp(dict({k: v for k, v in self.d.items() if k != 'content_sha256'}, decision='NOT_EQUIVALENT'))
        with self.assertRaises(qt.TransferError):
            qt.freeze(refused, self.lc, fz_at, 'operator')

    def test_seal_is_write_once_readonly(self):
        fz = qt.freeze(self.d, self.lc, freeze_times(self.d, self.lc)[0], 'operator')
        with tempfile.TemporaryDirectory() as tdir:
            pth = os.path.join(tdir, 'FREEZE.json')
            self.assertEqual(qt.seal_freeze(fz, pth), common.sha256_file(pth))
            self.assertFalse(os.stat(pth).st_mode & (stat.S_IWUSR | stat.S_IWGRP | stat.S_IWOTH))
            with self.assertRaises(Exception):
                qt.seal_freeze(fz, pth)


# ---------------------------------------------------------------- M1: the mandatory late pre-injection segment

class TestLate(unittest.TestCase):
    def test_late_check_confirms_in_stratum_and_refuses_drift(self):
        R = Regimes.get()
        w = qw.fresh_world('medium_mixed', 105, BL, **qw.interior('medium_mixed', 105))
        d, w2 = judge(R['registry'], w, 105)
        self.assertEqual(d['decision'], 'ACCEPTED')
        lc, late = confirm(R['registry'], d, w2, 105)
        self.assertEqual(lc['status'], 'CONFIRMED')
        self.assertTrue(common.verify_stamp(lc))
        # the same world with a 20 % level shift between the baseline and the late segment
        w = qw.fresh_world('medium_mixed', 106, BL, **qw.interior('medium_mixed', 106))
        d, w2 = judge(R['registry'], w, 106)
        late = late_segments(d, w2, 106)
        late[0]['namespace']['requests'] = [int(c * 1.2) for c in late[0]['namespace']['requests']]
        lc = qt.late_check(d, w2['baseline_evidence'], late, R['registry'], P, qw.iso(qt._ev_end(late) + 60), LAST['ledger'])
        self.assertEqual(lc['status'], 'NOT_EQUIVALENT')
        with self.assertRaises(qt.TransferError):
            qt.freeze(d, lc, freeze_times(d, lc)[0], 'operator')

    def test_late_segment_rules(self):
        R = Regimes.get()
        w = qw.fresh_world('medium_mixed', 107, BL, **qw.interior('medium_mixed', 107))
        d, w2 = judge(R['registry'], w, 107)
        led = LAST['ledger']
        ev = w2['baseline_evidence']
        chk = lambda late, at=None: qt.late_check(d, ev, late, R['registry'], P, at or qw.iso(qt._ev_end(late) + 60), led)  # noqa: E731
        self.assertEqual(chk([], AT)['status'], 'INVALID_INPUT')                                    # mandatory
        early = late_segments(d, w2, 107, plan=[[1800.0, 900.0]])                                   # < MIN_GATE_A_GAP_S after the end
        self.assertEqual(chk(early)['status'], 'INVALID_INPUT')
        short = late_segments(d, w2, 107, plan=[[3600.0, 300.0]])                                   # shorter than the judged window
        self.assertEqual(chk(short)['status'], 'INVALID_INPUT')
        unregistered = late_segments(d, w2, 107, plan=[[5400.0, 900.0]])                            # not the registered plan
        self.assertEqual(chk(unregistered)['status'], 'INVALID_INPUT')
        good = late_segments(d, w2, 107)
        self.assertEqual(chk(good, AT)['status'], 'INVALID_INPUT')                                  # checked before it ended
        self.assertEqual(chk(good)['status'], 'CONFIRMED')
        self.assertEqual(chk(good)['status'], 'INVALID_INPUT')                                      # once (ledger)


# ---------------------------------------------------------------- M5: the per-world attempt ledger

class TestLedger(unittest.TestCase):
    def test_register_once_round0_once_and_chain(self):
        root = tempfile.mkdtemp(prefix='qg-led-')
        led = qt.TransferLedger(root)
        led.register('w-1', BL, LATE_PLAN, AT)
        with self.assertRaises(qt.TransferError):
            led.register('w-1', 900.0, LATE_PLAN, AT)                                              # re-registration refused
        R = Regimes.get()
        w = qw.fresh_world('medium_mixed', 108, BL, **qw.interior('medium_mixed', 108))
        self.assertEqual(qt.transfer_decision(R['registry'], fresh_of(w), P, BOUNDS, AT)['decision'], 'INVALID_INPUT')   # no ledger
        led2 = qt.TransferLedger(tempfile.mkdtemp(prefix='qg-led-'))
        self.assertEqual(qt.transfer_decision(R['registry'], fresh_of(w), P, BOUNDS, AT, ledger=led2)['decision'], 'INVALID_INPUT')
        led2.register(w['features']['world_id'], 900.0, LATE_PLAN, AT)                             # registered another length
        self.assertEqual(qt.transfer_decision(R['registry'], fresh_of(w), P, BOUNDS, AT, ledger=led2)['decision'], 'INVALID_INPUT')
        led3 = new_ledger(w['features']['world_id'], BL)
        d = qt.transfer_decision(R['registry'], fresh_of(w), P, BOUNDS, AT, ledger=led3)
        self.assertNotEqual(d['decision'], 'INVALID_INPUT')
        self.assertEqual(qt.transfer_decision(R['registry'], fresh_of(w), P, BOUNDS, AT, ledger=led3)['decision'], 'INVALID_INPUT')
        self.assertEqual([e['kind'] for e in led3.entries(w['features']['world_id'])], ['REGISTER', 'ROUND0'])
        pth = led3._path(w['features']['world_id'])
        lines = open(pth).read().splitlines()
        e = json.loads(lines[1])
        e['status'] = 'EXTEND_BASELINE'
        with open(pth, 'w') as fh:
            fh.write(lines[0] + '\n' + json.dumps(e) + '\n')
        with self.assertRaises(qt.TransferError):
            led3.entries(w['features']['world_id'])                                                 # a rewritten line breaks the chain


# ---------------------------------------------------------------- M3: the hour-scale bound for a NEW world

class TestHourBound(unittest.TestCase):
    def test_prediction_form(self):
        self.assertIsNone(qt.hour_bound([1.0, 0.0, 1.0, 1.0], [2, 2, 2, 2], 0.05))
        hom = qt.hour_bound([1.0] * 4, [2] * 4, 0.05)
        self.assertAlmostEqual(hom['prediction'], 1.0)
        self.assertEqual(hom['gamma_hi'], hom['chi2'])
        het = qt.hour_bound([0.2, 1.0, 3.0, 0.5], [2] * 4, 0.05)
        self.assertGreater(het['prediction'], het['chi2'])
        self.assertEqual(het['gamma_hi'], het['prediction'])
        e = Regimes.get()['medium_mixed'][0]['vif'][SIG][TK]['hour']
        self.assertGreaterEqual(e['gamma_hi'], max(e['gamma_chi2'], e['gamma_prediction']))

    def test_coverage_under_heterogeneity(self):
        """P(a NEW world's gamma > gamma_hi), k = 4 worlds x 3 segment means, Gaussian means plus a within-segment noise floor:
        <= 0.06 at between-world sd(log gamma) 0 / 0.5 / 1.0 (the chi-square bound alone: up to 0.16); heavy tails are REPORTED."""
        import random
        rnd = random.Random(5)

        def jump(g, rate):
            L, k, pr = math.exp(-rate), 0, 1.0
            while True:
                pr *= rnd.random()
                if pr <= L:
                    break
                k += 1
            return sum(rnd.gauss(0, 1) for _ in range(k)) * math.sqrt(g / rate)
        res = {}
        for sb in (0.0, 0.5, 1.0):
            for name, gen in (('gauss', lambda g: rnd.gauss(0, math.sqrt(g))), ('jump0.3', lambda g: jump(g, 0.3))):
                ex = exc = 0
                n = 3000
                for _ in range(n):
                    gs = [math.exp(rnd.gauss(0, sb)) for _ in range(4)]
                    hats = [statistics.variance([gen(g) + rnd.gauss(0, math.sqrt(0.05)) for _ in range(3)]) for g in gs]
                    b = qt.hour_bound(hats, [2] * 4, 0.05)
                    gnew = math.exp(rnd.gauss(0, sb))
                    ex += gnew > b['gamma_hi']
                    exc += gnew > b['chi2']
                res[(sb, name)] = (ex / n, exc / n)
                if name == 'gauss':
                    self.assertLessEqual(ex / n, 0.06, (sb, ex / n))
        REPORT.append({'case': 'M3 hour-bound coverage P(new > bound) (r2, chi2 only)', 'rows': {'%s sd %g' % (k[1], k[0]): v for k, v in res.items()}})


# ---------------------------------------------------------------- policy revision (PROPOSED only)

class TestPolicyRevision(unittest.TestCase):
    def test_revision_is_proposed_new_identity_and_states_the_composite_bound(self):
        r = qt.proposed_policy_revision()
        self.assertEqual((r['status'], r['effective']), ('PROPOSED', False))
        self.assertEqual(r['revision_id'], 'science-policy-v1-r2-transfer-t3')
        self.assertNotIn(r['content_sha256'], ('3ce637409c4de1b4bb42875a07925a893b5b993797a508cdab52d5ec79a5e0e1',     # t1
                                               'f15b036bff0cda85c91e7991f9705676a62647c6c937e635947ae410dadccd91'))    # t2
        self.assertTrue(common.verify_stamp(r))
        self.assertEqual(r['new_constants']['H_MIN']['value'], 18)
        self.assertEqual(r['new_constants']['MIN_LATE_SEGMENTS']['value'], 1)
        self.assertEqual(math.ceil(math.log(PP['SELFTEST_GAMMA']) / math.log(1 - PP['alpha_R'])), 77)   # rho_max = alpha: H_MIN 77
        self.assertIn('H_MIN = ceil(ln SELFTEST_GAMMA / ln(1 - alpha)) = 77', r['composite_bound'])
        self.assertIn('alpha + rho_max f_fail', r['composite_bound'])
        self.assertTrue(any('MANDATORY late pre-injection' in c for c in r['changes']))
        self.assertEqual(r['base_policy_sha256'], sp.policy_sha256(sp.default_policy()))
        self.assertEqual((sp.DESIGN['MIN_GATE_A_SPAN_S'], sp.DESIGN['MIN_GATE_A_SEGMENTS'], sp.DESIGN['MIN_GATE_A_GAP_S']), (21600, 3, 3600))
        self.assertEqual(sp.default_policy()['status'], 'PROPOSED')


# ---------------------------------------------------------------- telemetry quality

def grid(a, b, step=15.0, skip=()):
    return [(t, 10.0 * i) for i, t in enumerate([a + k * step for k in range(int((b - a) / step) + 1)]) if not any(x <= t <= y for x, y in skip)]


TOL = tq.gap_tolerance([15.0] * 40, 15.0, 60.0, 0.05)
WIN = {'baseline': [0.0, 300.0], 'effect': [300.0, 420.0], 'recovery': [420.0, 540.0]}


class TestTelemetry(unittest.TestCase):
    def test_tolerance_is_the_compiler_rule(self):
        self.assertEqual((TOL['max_gap_s'], TOL['min_samples']), (30.0, 4))

    def test_clean_tolerable_broken(self):
        self.assertEqual(tq.classify_telemetry({'ns': {'samples': grid(0, 540)}}, WIN, TOL)[0], 'CLEAN')
        self.assertEqual(tq.classify_telemetry({'ns': {'samples': grid(0, 540, skip=[(100, 110)])}}, WIN, TOL)[0], 'TOLERABLE_INTERRUPTION')
        self.assertEqual(tq.classify_telemetry({'ns': {'samples': grid(0, 540, skip=[(330, 380)])}}, WIN, TOL)[0], 'BROKEN_CRITICAL')
        self.assertEqual(tq.classify_telemetry({'ns': {'samples': grid(0, 540, skip=[(60, 110)])}}, WIN, TOL)[0], 'UNCERTAIN')

    def test_counter_resets(self):
        base = grid(0, 540)
        st, rows = tq.classify_telemetry({'ns': {'samples': [(t, v if t < 120 else v - 80.0 + 5.0) for t, v in base], 'rate_hi': 1.0}},
                                         WIN, TOL)
        self.assertEqual(st, 'TOLERABLE_INTERRUPTION')
        self.assertTrue(any(r.get('lost_bound') for r in rows))
        fx = [(t, v if t < 360 else v - 240.0 + 5.0) for t, v in base]
        self.assertEqual(tq.classify_telemetry({'ns': {'samples': fx, 'rate_hi': 1.0}}, WIN, TOL)[0], 'UNCERTAIN')
        self.assertEqual(tq.classify_telemetry({'ns': {'samples': [(t, v) for t, v in fx if not 330 < t < 375]}}, WIN, TOL)[0],
                         'BROKEN_CRITICAL')

    def test_async_lag_missing_and_groups(self):
        self.assertEqual(tq.classify_telemetry({'q': {'samples': [(t, 1.0) for t, _ in grid(0, 400)], 'kind': 'gauge'}}, WIN, TOL)[0],
                         'BROKEN_CRITICAL')
        lag = [(t, 1.0) for t, _ in grid(0, 540) if t not in (405.0, 525.0)]
        self.assertEqual(tq.classify_telemetry({'q': {'samples': lag, 'kind': 'gauge'}}, WIN, TOL)[0], 'TOLERABLE_INTERRUPTION')
        self.assertEqual(tq.classify_telemetry({'q': {'samples': [], 'kind': 'gauge'}}, WIN, TOL)[0], 'MISSING')
        old, new = grid(0, 360), [(t, v - 3600.0) for t, v in grid(375, 540)]
        self.assertEqual(tq.classify_telemetry({'ns': {'series': [old, new]}}, WIN, TOL)[0], 'CLEAN')

    def test_minor_review_items(self):
        """F7 (a) a tolerable gap in a critical window is flagged; (b) an event window NOT_ASSESSED blocks eligibility unless the
        event evidence is verified; (c) a reset with no rate bound is UNCERTAIN (on c301e3c: TOLERABLE with a 0 bound)."""
        st, rows = tq.classify_telemetry({'ns': {'samples': grid(0, 540, skip=[(340, 350)])}}, WIN, TOL)
        self.assertEqual(st, 'TOLERABLE_INTERRUPTION')
        self.assertTrue(any(r.get('critical_window_interruption') for r in rows))
        st, _ = tq.classify_telemetry({'ns': {'samples': [(t, v if t < 120 else v - 80.0 + 5.0) for t, v in grid(0, 540)]}}, WIN, TOL)
        self.assertEqual(st, 'UNCERTAIN')
        st, rows = tq.classify_telemetry({'ns': {'samples': grid(0, 540)}}, dict(WIN, effect={'window': [300.0, 302.0], 'judged_by': 'event'}), TOL)
        fx = facts(telemetry={'status': st, 'rows': rows})
        self.assertIn('TELEMETRY_EVENT_WINDOW_NOT_ASSESSED', tq._axes(fx)['reasons'])
        # the event evidence counts only as verified facts (from the evaluator record), never as a caller flag
        self.assertNotIn('TELEMETRY_EVENT_WINDOW_NOT_ASSESSED', tq._axes(dict(fx, event_evidence_verified=True))['reasons'])


# ---------------------------------------------------------------- axes (F6: verified records only)

def contract_records():
    rec = icontract.example_frozen()
    ad = {'schema': tq.CONTRACT_ADOPTION_SCHEMA, 'decision': 'ADOPT_QUALIFY_CONTRACT', 'approver_is_human': True,
          'contract_content_sha256': rec['content_sha256'], 'approved_by': 'Contract Reviewer', 'decided_at': ADOPTED_AT}
    return {'record': rec, 'adoption': ad}


def facts(**kw):
    """VERIFIED facts (the output shape of tq.verify_inputs) for the axis logic."""
    f = {'sealed': True, 'reasons_unverified': [], 'episode_id': 'ep-x', 'world_bundle_sha256': 'w' * 64, 'family': 'F04',
         'execution': 'VALID_EPISODE', 'recovery': 'RECOVERED', 'cleanup': 'CLEAN', 'factory_manifestation': 'OBSERVED',
         'integrity': {'seal_ok': True, 'archive_ok': True, 'provenance_ok': True}, 'telemetry': {'status': 'CLEAN', 'rows': []},
         'contract_problems': [], 'evaluation_problems': [], 'q01': {'effect': 'PASS', 'recovery': 'PASS'}, 'event_evidence_verified': False,
         'release_assurance': 'INDEPENDENT_REBUILD', 'release_problems': [], 'transfer': None, 'transfer_problems': []}
    f.update(kw)
    return f


STORE = os.path.expanduser('~/factory-store')


def store_episode():
    from v2.tools import evidence_regression as er, qualify_readiness as qr
    for lc, rd in er.episodes(STORE):
        a = qr.assess(lc, rd)
        if a['reasons'] == ['FACTORY_NOT_QUALIFIED']:
            return lc, rd
    return None


class TestAxes(unittest.TestCase):
    def test_axes_are_separate_and_never_upgrade(self):
        r = tq._axes(facts())
        self.assertEqual((r['outcome_class'], r['axes']['training_eligibility']), ('FAULT_MANIFESTED', 'ELIGIBLE'), r['reasons'])
        cases = {'INVALID_EXECUTION': dict(execution='INVALID_EPISODE'),
                 'BROKEN_CRITICAL_OBSERVABILITY': dict(telemetry={'status': 'BROKEN_CRITICAL', 'rows': []}),
                 'MISSING_EVIDENCE': dict(telemetry=None), 'UNCERTAIN_EVIDENCE': dict(telemetry={'status': 'UNCERTAIN', 'rows': []}),
                 'FAULT_FAILURE': dict(q01={'effect': 'FAIL', 'recovery': 'PASS'})}
        for oc, kw in cases.items():
            r = tq._axes(facts(**kw))
            self.assertEqual(r['outcome_class'], oc, kw)
            self.assertEqual(r['axes']['training_eligibility'], 'NOT_ELIGIBLE', kw)
        r = tq._axes(facts(q01={'effect': 'MISSING', 'recovery': 'MISSING'}))
        self.assertEqual((r['axes']['statistical_acceptance'], r['axes']['fault_manifestation']), ('INSUFFICIENT', 'UNDETERMINED'))
        self.assertEqual(tq._axes(facts(telemetry={'status': 'TOLERABLE_INTERRUPTION', 'rows': []}))['axes']['training_eligibility'], 'ELIGIBLE')
        self.assertIn('RELEASE_ASSURANCE_FACTORY_LAB (QUALIFY needs INDEPENDENT_REBUILD)', tq._axes(facts(release_assurance='FACTORY_LAB'))['reasons'])
        self.assertEqual(tq._axes(facts(cleanup='CLEANUP_UNKNOWN'))['axes']['recovery_cleanup']['status'], 'UNDETERMINED')
        self.assertIn('EVALUATOR_RECORD_UNVERIFIED', tq._axes(facts(evaluation_problems=['x']))['reasons'])
        self.assertIn('TRANSFER_UNVERIFIED', tq._axes(facts(transfer_problems=['x']))['reasons'])

    def test_caller_assertions_are_ignored(self):
        """M5 (on fde4572 these booleans / strings / dicts were trusted)."""
        ep = {'execution': {'result': 'VALID_EPISODE'}, 'recovery': 'RECOVERED', 'cleanup': 'CLEAN',
              'integrity': {'seal_ok': True, 'archive_ok': True, 'provenance_ok': True}, 'telemetry': {'status': 'CLEAN', 'rows': []},
              'q01': {'effect': 'PASS', 'recovery': 'PASS'}, 'release_assurance': 'INDEPENDENT_REBUILD', 'event_evidence_verified': True,
              'contract': {'frozen': True, 'adopted': True}}
        r = tq.classify_episode(ep)
        self.assertEqual(r['axes']['execution_validity'], 'INVALID')
        self.assertEqual(r['axes']['dataset_integrity'], 'UNVERIFIED')
        self.assertEqual(r['axes']['telemetry_quality'], 'MISSING')
        self.assertEqual(r['axes']['statistical_acceptance'], 'NOT_EVALUATED')
        self.assertIn('RELEASE_ASSURANCE_UNVERIFIED (QUALIFY needs INDEPENDENT_REBUILD)', r['reasons'])
        self.assertIn('SEALED_EPISODE_UNVERIFIED', r['reasons'])
        self.assertIn('TELEMETRY_RECORD_UNVERIFIED', r['reasons'])

    @unittest.skipUnless(os.path.isdir(os.path.join(STORE, 'factory')), 'no ~/factory-store')
    def test_sealed_facts_and_telemetry_record(self):
        lc, rd = store_episode()
        sealed = tq.sealed_facts(lc, rd)
        self.assertEqual(sealed['execution'], 'VALID_EPISODE')
        self.assertEqual(sealed['integrity'], {'seal_ok': True, 'archive_ok': True, 'provenance_ok': True})
        rel = sorted(k for k in sealed['sums'] if k.startswith('run/telemetry/'))[0]
        good = tq.telemetry_record(sealed['episode_id'], 'CLEAN', [], {rel: sealed['sums'][rel]})
        self.assertEqual(tq.telemetry_problems(good, sealed), [])
        r = tq.classify_episode({'lifecycle': lc, 'run_dir': rd, 'telemetry': good})
        self.assertEqual((r['axes']['execution_validity'], r['axes']['dataset_integrity'], r['axes']['telemetry_quality']),
                         ('VALID', 'INTACT', 'CLEAN'))
        self.assertEqual(r['axes']['training_eligibility'], 'NOT_ELIGIBLE')
        bad = tq.telemetry_record(sealed['episode_id'], 'CLEAN', [], {rel: '0' * 64})
        self.assertTrue(tq.telemetry_problems(bad, sealed))
        self.assertEqual(tq.classify_episode({'lifecycle': lc, 'run_dir': rd, 'telemetry': bad})['axes']['telemetry_quality'], 'MISSING')
        forged = dict(good, status='CLEAN', rows=[{'status': 'BROKEN_CRITICAL'}])                    # modified after stamping
        self.assertTrue(tq.telemetry_problems(forged, sealed))

    def test_evaluation_record(self):
        from v2.iface import evaluation as iev
        ev = iev.example()
        sealed = {'episode_id': ev['episode_id'], 'sums_sha256': ev['stage_seals']['episode']}
        self.assertEqual(tq.evaluation_problems(ev, sealed, {'scientific_sha256': ev['contract_sha256']}), [])
        self.assertEqual(tq.q01_from_evaluation(ev), {'effect': 'PASS', 'recovery': 'PASS'})
        self.assertTrue(tq.evaluation_problems(ev, dict(sealed, sums_sha256='1' * 64), {'scientific_sha256': ev['contract_sha256']}))
        self.assertTrue(tq.evaluation_problems(ev, dict(sealed, episode_id='ep-other'), {'scientific_sha256': ev['contract_sha256']}))
        self.assertTrue(tq.evaluation_problems(ev, sealed, {'scientific_sha256': '2' * 64}))
        self.assertTrue(tq.evaluation_problems(dict(ev, disposition='REJECT'), sealed, {'scientific_sha256': ev['contract_sha256']}))

    def test_release_assurance_is_recomputed(self):
        from v2 import release_proof as rp
        self.assertEqual(tq.release_assurance_of(None, {})[0], 'UNVERIFIED')
        with tempfile.TemporaryDirectory() as tdir:
            bins = {n: ('bin-%s' % n).encode() for n in rp.V2_EXECUTABLES}
            os.makedirs(os.path.join(tdir, 'bin'))
            for n, b in bins.items():
                with open(os.path.join(tdir, 'bin', n), 'wb') as fh:
                    fh.write(b)
            sha = {n: common.sha256_obj(None) if False else __import__('hashlib').sha256(b).hexdigest() for n, b in bins.items()}
            cand = common.stamp({'schema': rp.CANDIDATE_SCHEMA, 'status': 'CANDIDATE', 'release_id': 'rel-test', 'prepared_by': 'Preparer',
                                 'source': {'revision': 'a' * 40, 'tree': 'b' * 40}, 'binaries': {n: {'sha256': h} for n, h in sha.items()},
                                 'approval': None})
            os.makedirs(os.path.join(tdir, 'cand'))
            cp = os.path.join(tdir, 'cand', 'CANDIDATE.json')
            with open(cp, 'w') as fh:
                json.dump(cand, fh)
            go = {'schema': rp.GO_SCHEMA, 'approver_is_human': True, 'approved_by': 'Approver', 'approved_at': '2026-11-12T12:00:00Z',
                  'decisions': {'decision': 'ADOPT_RELEASE', 'release_id': 'rel-test', 'release_candidate_sha256': common.sha256_file(cp),
                                'independent_rebuild': {'source_revision': 'a' * 40, 'source_tree': 'b' * 40, 'binaries': sha,
                                                        'built_by': 'Rebuilder'}}}
            os.makedirs(os.path.join(tdir, 'root', 'approved'))
            gp = os.path.join(tdir, 'root', 'approved', 'GO.json')
            with open(gp, 'w') as fh:
                json.dump(go, fh)
            os.chmod(gp, 0o444)
            rel = {'candidate_path': cp, 'approved_root': os.path.join(tdir, 'root'), 'approval_rel': 'approved/GO.json',
                   'bin_dir': os.path.join(tdir, 'bin')}
            a, why = tq.release_assurance_of(rel, {'source_revision': 'a' * 40})
            self.assertEqual((a, why), ('INDEPENDENT_REBUILD', []))
            a, why = tq.release_assurance_of(rel, {'source_revision': 'c' * 40})                   # another revision than the episode
            self.assertEqual(a, 'UNVERIFIED')
            with open(os.path.join(tdir, 'bin', rp.V2_EXECUTABLES[0]), 'wb') as fh:
                fh.write(b'tampered')
            self.assertEqual(tq.release_assurance_of(rel, {'source_revision': 'a' * 40})[0], 'UNVERIFIED')

    def test_contract_bound_to_family_and_regime(self):
        rec = contract_records()['record']
        self.assertEqual(tq.contract_binding_problems(rec, {'family': 'F04', 'regime': 'small_sparse'}), [])
        self.assertTrue(tq.contract_binding_problems(rec, {'family': 'F05', 'regime': 'small_sparse'}))
        self.assertTrue(tq.contract_binding_problems(rec, {'family': 'F04', 'regime': 'large_dense'}))
        c = contract_records()
        self.assertEqual(tq.contract_problems(c, '2026-11-13T13:00:00Z'), [])
        self.assertTrue(tq.contract_problems(dict(c, adoption=dict(c['adoption'], decided_at='2026-11-13T14:00:00Z')), '2026-11-13T13:00:00Z'))

    def test_transfer_record_verification(self):
        R = Regimes.get()
        val = R['medium_mixed'][1]
        ads, rv = adopted(val)
        w = qw.fresh_world('medium_mixed', 104, BL, **qw.interior('medium_mixed', 104))
        d, w2 = judge(R['registry'], w, 104, adoptions=ads, revision_adoption=rv)
        self.assertEqual((d['decision'], d['usable_for']), ('ACCEPTED', 'FROZEN'))
        lc, _ = confirm(R['registry'], d, w2, 104)
        fz_at, on = freeze_times(d, lc)
        fz = qt.freeze(d, lc, fz_at, 'operator')
        sealed = {'world_bundle_sha256': w['features']['world_bundle_sha256'], 'family': 'F03'}
        ep = {'transfer': d, 'late': lc, 'freeze': fz, 'onset_at': on, 'baseline_evidence': w2['baseline_evidence']}
        self.assertEqual(tq.transfer_problems(ep, sealed), [])
        self.assertTrue(tq.transfer_problems(ep, dict(sealed, world_bundle_sha256='9' * 64)))
        self.assertTrue(tq.transfer_problems(ep, dict(sealed, family='F05')))
        self.assertTrue(tq.transfer_problems(dict(ep, late=None), sealed))
        self.assertTrue(tq.transfer_problems(dict(ep, onset_at=fz_at), sealed))
        self.assertTrue(tq.transfer_problems(dict(ep, transfer=dict(d, extra=1)), sealed))

    def test_generalization_counts_worlds_not_episodes(self):
        one = tq._axes(facts())
        self.assertEqual(tq.generalization([one])['level'], 'SINGLE_EPISODE')
        self.assertEqual(tq.generalization([one, one])['level'], 'SINGLE_WORLD')
        g = tq.generalization([one, tq._axes(facts(world_bundle_sha256='v' * 64))])
        self.assertEqual((g['level'], g['distinct_worlds']), ('WITHIN_STRATUM', 2))
        self.assertEqual(tq.generalization([tq._axes(facts(contract_problems=['x']))])['level'], 'NONE')


# ---------------------------------------------------------------- real sealed episodes (read-only)

@unittest.skipUnless(os.path.isdir(os.path.join(STORE, 'factory')), 'no ~/factory-store')
class TestRealReplay(unittest.TestCase):
    def test_sealed_episodes_stay_not_eligible(self):
        from v2.tools import evidence_regression as er, qualify_replay as qr
        qr._RA['store'] = STORE
        reg = qt.load_registry()
        rows = [qr.replay(lc, rd, reg, P) for lc, rd in er.episodes(STORE)]
        self.assertGreater(len(rows), 0)
        for r in rows:
            self.assertEqual(r['axes']['training_eligibility'], 'NOT_ELIGIBLE')
            self.assertIn('NO_FROZEN_ADOPTED_QUALIFY_CONTRACT', r['reasons'])
            self.assertIn(r['transfer_decision'], ('NO_CALIBRATION', 'INVALID_INPUT'))
            self.assertNotEqual(r['axes']['statistical_acceptance'], 'ACCEPTED')
        self.assertEqual(tq.generalization(rows)['level'], 'NONE')
        REPORT.append({'case': 'real sealed episodes', 'n': len(rows),
                       'outcomes': sorted({(r['outcome_class'], r['axes']['telemetry_quality']) for r in rows})})


def tearDownModule():
    if os.environ.get('QG_REPORT'):
        for r in REPORT:
            print(json.dumps(r, sort_keys=True, default=str))


if __name__ == '__main__':
    unittest.main()
