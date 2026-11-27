"""Tests for the V2 prospective acceptance-derivation engine (stdlib unittest; synthetic inputs, no cluster, no V1 evidence needed).

  nice -n 19 python3 -I -B ops/factory/v2/tests/test_v2_derive.py
"""
import copy
import hashlib
import json
import math
import os
import random
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import derive as d  # noqa: E402

Z975, Z95, Z80 = d.z(0.975), d.z(0.95), d.z(0.8)

# The C12 Q01 v2 class-B values that matter here (synthetic copy; the pinned file is not read by the unit tests).
TOL = {'contract': 'arena.d9.q01.v2',
       'baseline': {'max_non2xx_ratio': 0.05, 'max_queue_depth': 5, 'min_requests_per_second': 0.5, 'require_targets_up': True},
       'telemetry': {'max_gap_seconds': 15, 'min_samples': 4},
       'timing': {'max_clock_skew_seconds': 1, 'min_baseline_seconds': 120, 'min_effect_seconds': 20, 'min_gate_a_gap_seconds': 120,
                  'min_pre_injection_seconds': 60, 'min_recovery_seconds': 20, 'pre_injection_seconds': 180},
       'pre_injection': {'non2xx_abs_delta': 0.005, 'p95_rel_delta': 0.25, 'queue_depth_add': 5, 'queue_depth_factor': 2},
       'post_recovery': {'non2xx_abs_delta': 0.01, 'p95_rel_delta': 0.25, 'queue_depth_add': 5, 'queue_depth_factor': 2},
       'recovery_observation': {'start_offset_seconds': 20},
       'families': {
           'F-BAD-DEPLOY': {'effect': [{'metric': 'target_non2xx_ratio_delta', 'op': '>=', 'value': 0.12}],
                            'effect_window': {'from': 'applied', 'start_offset_seconds': 15, 'to': 'cleared', 'end_offset_seconds': 0},
                            'recovery': [{'metric': 'target_non2xx_ratio_delta', 'op': '<=', 'value': 0.05}]},
           'F-MINIO-LATENCY': {'effect': [{'metric': 'slot_datastore_p95_delta_s', 'op': '>=', 'value': 0.21}],
                               'effect_window': {'from': 'applied', 'start_offset_seconds': 15, 'to': 'cleared', 'end_offset_seconds': 0},
                               'recovery': [{'metric': 'slot_datastore_p95_delta_s', 'op': '<=', 'value': 0.1}]},
           'F-RABBIT-CONSUMER-SLOWDOWN': {'effect': [{'metric': 'slot_queue_depth_growth', 'op': '>=', 'value': 29}],
                                          'effect_window': {'from': 'applied', 'start_offset_seconds': 15, 'to': 'cleared',
                                                            'end_offset_seconds': 0},
                                          'recovery': [{'metric': 'slot_queue_depth_growth', 'op': '<=', 'value': 2.5}]}}}
FREEZE = '2026-11-01T12:00:00Z'
T0 = d.compound.ts('2026-11-01T11:30:00Z')


def buckets(n, lat=(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5), shares=(0.1, 0.3, 0.3, 0.2, 0.08, 0.02, 0.0)):
    cum, run = {}, 0.0
    for le, s in zip(lat, shares):
        run += s * n
        cum[str(le)] = run
    cum['+Inf'] = float(n)
    return cum


def segment(nw=80, step=5.0, tgt=10, ns=60, err=0, eid='disc-1', ep='ep-discovery', phase='profiling', start=T0, rng=None, **extra):
    rng = rng or random.Random(7)
    tr = [tgt if rng is None else tgt + rng.choice((-1, 0, 1)) for _ in range(nw)]
    nr = [ns + rng.choice((-2, -1, 0, 1, 2)) for _ in range(nw)]
    s = {'evidence_id': eid, 'episode_id': ep, 'phase': phase, 'start': start, 'end': start + nw * step, 'step_s': step,
         'source': 'synthetic', 'sha256': 'x',
         'target': {'requests': tr, 'errors': [0] * nw}, 'namespace': {'requests': nr, 'errors': [err] + [0] * (nw - 1)},
         'latency': {'target': buckets(sum(tr)), 'namespace': buckets(sum(nr))},
         'scrape': {'gaps_s': [5.0] * 400}}
    s.update(extra)
    return s


def inputs(family='F06', **kw):
    seg = kw.pop('seg', None) or segment()
    mde = kw.pop('mde', {'target_non2xx_ratio_delta': {'value': 0.30, 'provenance': 'V1_REFERENCE', 'source': 'V1 smallest accepted',
                                                       'evidence_ids': ['q01-verdict-sha'], 'cited_episodes': ['ep-v1-a'],
                                                       'at': '2026-10-30T00:00:00Z'}})
    x = {'derivation_id': 't', 'mode': 'PROSPECTIVE', 'freeze_at': FREEZE, 'family': family,
         'target_episode': {'episode_id': 'ep-target', 'onset_at': '2026-11-01T12:10:00Z'},
         'world': {'id': 'w'}, 'evidence': [seg],
         'mechanism_params': {'fault_duration_s': d.num(90.0, 'DECLARED', 'plan', at='2026-11-01T11:00:00Z')},
         'science': {'alpha': 0.05, 'power': 0.8, 'precision': {'halfwidth_frac_of_criterion': 0.5, 'sd_rel': 0.5}, 'mde': mde,
                     'declared_at': '2026-11-01T10:00:00Z', 'declared_by': 'test'},
         'q01': {'record': 'synthetic', 'sha256': 'synthetic', 'tolerances': copy.deepcopy(TOL)},
         'capacity': {'internal_ceiling_rps': d.num(300.0, 'V1_REFERENCE', 'guard v4', evidence_id='guard'),
                      'planning_margin': d.num(0.9, 'V1_REFERENCE', 'margin', evidence_id='margin')},
         'require_pinned_q01': False}
    x.update(kw)
    return x


class Math(unittest.TestCase):
    def test_order_statistic_min_n(self):
        self.assertEqual(d.order_stat_min_n(0.95, 0.05), 72)               # ln(0.025)/ln(0.95) = 71.92
        self.assertEqual(d.order_stat_min_n(0.5, 0.05), 6)                 # ln(0.025)/ln(0.5) = 5.32
        n = d.order_stat_min_n(0.95, 0.05)
        self.assertGreaterEqual(1 - 0.95 ** n, 0.975)
        self.assertLess(1 - 0.95 ** (n - 1), 0.975)

    def test_wilson_n_at_zero_closed_form(self):
        for eps in (0.06, 0.025, 0.1):
            self.assertEqual(d.wilson_n(0.0, eps, Z975), math.ceil(Z975 ** 2 / (2 * eps) - Z975 ** 2 - 1e-9))
        n = d.wilson_n(0.2, 0.05, Z975)
        self.assertLessEqual(d.wilson_halfwidth(0.2, n, Z975), 0.05)
        self.assertGreater(d.wilson_halfwidth(0.2, n - 1, Z975), 0.05)

    def test_quantile_n_closed_form(self):
        self.assertEqual(d.quantile_n(0.95, 2.0, 0.05, Z975), math.ceil(0.95 * 0.05 * (Z975 / (2.0 * 0.05)) ** 2 - 1e-9))
        self.assertEqual(d.quantile_n(0.95, 0.0, 0.05, Z975), math.inf)

    def test_mu_for_count_solves_its_equation(self):
        for n, D, p in ((30, 1.0, 0.8), (72, 2.5, 0.9), (5, 0.3, 0.8)):
            mu = d.mu_for_count(n, D, p)
            self.assertAlmostEqual(mu - d.z(p) * math.sqrt(D * mu), n, places=9)
            self.assertAlmostEqual(d.lower_count(mu, D, p), n, places=9)
        self.assertAlmostEqual(d.mu_for_count(10, 1.0, 0.5), 10.0, places=12)   # z_0.5 = 0

    def test_effect_n_limits_and_closed_form(self):
        c, mde, s0, s1, phi = 0.12, 0.30, 0.01, 0.21, 1.0
        # n_b -> infinity: n = max(phi s0 (za/c)^2, s1 / ((mde - c)^2 / (zb^2 phi)))
        n_inf = d.effect_n(c, mde, s0, s1, phi, Z95, Z80, 1e18)
        self.assertAlmostEqual(n_inf, max(phi * s0 * (Z95 / c) ** 2, s1 * Z80 ** 2 * phi / (mde - c) ** 2), places=9)
        n = d.effect_n(c, mde, s0, s1, phi, Z95, Z80, 50.0)
        self.assertAlmostEqual(Z80 * math.sqrt(phi * (s1 / n + s0 / 50.0)), mde - c, places=9)   # the power side binds here
        self.assertEqual(d.effect_n(0.12, 0.10, s0, s1, phi, Z95, Z80, 100.0), math.inf)       # MDE below the criterion
        self.assertEqual(d.effect_n(c, mde, s0, s1, phi, Z95, Z80, 0.5), math.inf)             # baseline too short

    def test_balanced_n_closed_form(self):
        self.assertAlmostEqual(d.balanced_n(0.24, 0.40, 0.04, 0.04, 2.0, Z95, Z80),
                               max(2 * 2.0 * 0.04 * (Z95 / 0.24) ** 2, 2.0 * 0.08 * (Z80 / 0.16) ** 2), places=12)
        n = d.balanced_n(0.12, 0.30, 0.01, 0.21, 1.0, Z95, Z80)
        self.assertLessEqual(d.effect_n(0.12, 0.30, 0.01, 0.21, 1.0, Z95, Z80, n), n + 1e-9)

    def test_tolerance_inverse(self):
        tol = d.tol_needed(0.0475, 3.0, Z975, 200, 1000)
        self.assertAlmostEqual(tol, Z975 * math.sqrt(3.0 * 0.0475 * (1 / 200 + 1 / 1000)), places=12)
        self.assertAlmostEqual(d.n_for_tol(0.0475, 3.0, Z975, tol, 1000), 200, places=6)
        self.assertEqual(d.n_for_tol(0.0475, 3.0, Z975, 1e-6, 1000), math.inf)

    def test_autocorr_tau_hand_computed(self):
        tau, rho, m = d.autocorr_tau([1, 2, 3, 4, 5])
        self.assertAlmostEqual(rho[0], 0.4)                                  # (2 + 0 + 0 + 2) / 5 / 2
        self.assertAlmostEqual(tau, 1.8)
        tau, rho, m = d.autocorr_tau([1, -1] * 20)                           # rho_1 = -0.975: truncated, tau = 1
        self.assertEqual((tau, m), (1.0, 0))
        self.assertEqual(d.autocorr_tau([3, 3, 3, 3])[0], 1.0)

    def test_chi2_wilson_hilferty(self):
        self.assertAlmostEqual(d.chi2_quantile(0.975, 10), 20.483, delta=0.05)
        self.assertAlmostEqual(d.chi2_quantile(0.025, 10), 3.247, delta=0.05)

    def test_quantile_from_buckets(self):
        q = d.quantile_from_buckets({0.1: 50, 0.2: 90, 0.5: 100, math.inf: 100}, 0.95)
        self.assertAlmostEqual(q['x'], 0.35)                                 # rank 95 in (0.2, 0.5], 90 -> 100
        self.assertAlmostEqual(q['f'], 10 / (100 * 0.3))
        self.assertEqual(q['max_finite_le_observed'], 0.5)
        self.assertTrue(d.quantile_from_buckets({0.1: 50, math.inf: 100}, 0.95)['in_inf'])

    def test_queue_effect_time(self):
        self.assertAlmostEqual(d.queue_effect_time(2.0, 2.0, 0.0, 29, 1, 0.8), 15.0)   # no arrival noise: (c + b) / g
        T = d.queue_effect_time(2.0, 2.0, 1.0, 29, 1, 0.8)
        self.assertAlmostEqual(2.0 * T - Z80 * math.sqrt(2.0 * T), 30.0, places=9)
        self.assertEqual(d.queue_effect_time(0.0, 2.0, 1.0, 29, 1, 0.8), math.inf)

    def test_poisson_quantile(self):
        self.assertEqual(d.poisson_quantile(0.975, 0.0), 0)
        self.assertEqual(d.poisson_quantile(0.975, 0.02), 0)                 # P(0) = exp(-0.02) = 0.980 >= 0.975
        self.assertEqual(d.poisson_quantile(0.975, 0.03), 1)                 # P(0) = 0.970 < 0.975
        self.assertEqual(d.poisson_quantile(0.5, 3.0), 3)


class Prospectivity(unittest.TestCase):
    def refused(self, x, frag):
        r = d.derive(x)
        self.assertEqual(r['status'], 'REFUSED', r.get('refusals'))
        self.assertTrue(any(frag in w for w in r['refusals']), r['refusals'])
        self.assertNotIn('items', r)
        return r

    def test_clean_inputs_pass(self):
        self.assertEqual(d.check_prospective(inputs()), [])
        self.assertEqual(d.derive(inputs())['status'], 'DRAFT')

    def test_evidence_at_or_after_freeze(self):
        f = d.compound.ts(FREEZE)
        self.refused(inputs(seg=segment(start=f - 400.0)), 'at or after freeze_at')       # 80 x 5 s: ends exactly at freeze
        self.refused(inputs(seg=segment(start=f + 10.0)), 'at or after freeze_at')

    def test_fault_phase_and_non_pre_injection(self):
        self.refused(inputs(seg=segment(phase='effect')), 'not pre-injection')
        self.refused(inputs(seg=segment(phase='effect', ep='ep-target')), 'fault-phase evidence of the same episode')
        self.refused(inputs(seg=segment(phase='recovery', ep='ep-other')), 'not pre-injection')

    def test_target_episode_after_onset_and_late_freeze(self):
        x = inputs(seg=segment(ep='ep-target', phase='pre_injection'))
        self.assertEqual(d.check_prospective(x), [])                                     # its own pre-onset segment is pre-injection
        x['target_episode']['onset_at'] = '2026-11-01T11:35:00Z'                         # segment ends 11:36:40
        r = self.refused(x, 'freeze_at')
        self.assertTrue(any('ends at/after its onset' in w for w in r['refusals']))

    def test_missing_ids_and_times(self):
        s = segment()
        s.pop('evidence_id')
        self.refused(inputs(seg=s), 'no evidence_id')
        s = segment()
        s['end'] = None
        self.refused(inputs(seg=s), 'start and end times')
        x = inputs()
        x.pop('freeze_at')
        self.refused(x, 'freeze_at is required')

    def test_mde_citation_rules(self):
        m = {'target_non2xx_ratio_delta': {'value': 0.3, 'provenance': 'V1_REFERENCE', 'source': 's', 'evidence_ids': ['e'],
                                           'cited_episodes': ['ep-target'], 'at': '2026-10-30T00:00:00Z'}}
        self.refused(inputs(mde=m), 'cites the target episode')
        m['target_non2xx_ratio_delta'].update(cited_episodes=['ep-x'], at='2026-11-02T00:00:00Z')
        self.refused(inputs(mde=m), 'science.mde.target_non2xx_ratio_delta: dated')
        m['target_non2xx_ratio_delta'].update(at='2026-10-30T00:00:00Z', evidence_ids=[])
        self.refused(inputs(mde=m), 'needs evidence_ids')

    def test_science_declared_after_freeze(self):
        x = inputs()
        x['science']['declared_at'] = '2026-11-01T12:00:00Z'
        self.refused(x, 'declared at')
        x['mode'] = 'RETROSPECTIVE_V1_REPLAY'                                            # disclosed replay: design constants only
        r = d.derive(x)
        self.assertEqual(r['status'], 'REPLAY')
        self.assertIn('retrospective_disclosure', r)

    def test_mechanism_param_dated_after_freeze(self):
        x = inputs()
        x['mechanism_params']['fault_duration_s']['at'] = '2026-11-01T12:30:00Z'
        self.refused(x, 'mechanism_params.fault_duration_s: dated')
        x['mechanism_params']['fault_duration_s'] = {'value': 90, 'provenance': 'DECLARED', 'source': 'plan'}
        self.refused(x, 'no time (at) and no evidence_id')

    def test_q01_pin_and_mechanism_direction(self):
        x = inputs(require_pinned_q01=True)
        self.refused(x, 'is not the pinned C12-Q01-v2 binding')
        x = inputs()
        x['q01']['tolerances']['families']['F-BAD-DEPLOY']['effect'][0]['op'] = '<='
        self.refused(x, 'contradicts the mechanism direction')


class Determinism(unittest.TestCase):
    def test_same_inputs_same_digest(self):
        a, b = d.derive(inputs()), d.derive(copy.deepcopy(inputs()))
        self.assertEqual(a['digest'], b['digest'])
        self.assertEqual(json.dumps(a, sort_keys=True), json.dumps(b, sort_keys=True))
        self.assertTrue(d.verify(a))
        self.assertEqual(a['freeze_at'], FREEZE)

    def test_any_input_change_changes_digest(self):
        a = d.derive(inputs())
        x = inputs()
        x['evidence'][0]['target']['requests'][3] += 1
        self.assertNotEqual(d.derive(x)['digest'], a['digest'])
        r = dict(a)
        r['items'] = dict(a['items'], extra=1)
        self.assertFalse(d.verify(r))


class Derivations(unittest.TestCase):
    """Closed-form worlds: constant per-window counts (dispersion ~0), no errors, 5 s scrape."""

    def world(self, tgt=10, nw=120, **kw):
        s = segment(nw=nw, tgt=tgt, rng=None, **kw)
        s['target']['requests'] = [tgt] * nw
        s['namespace']['requests'] = [60] * nw
        s['namespace']['errors'] = [0] * nw
        return s

    def test_f06_ratio_closed_form(self):
        x = inputs(seg=self.world())
        r = d.derive(x)
        it = r['items']
        rate = 10 / 5.0
        p0 = 0.5 / (1200 + 1)                                                      # Jeffreys point at 0 / 1200
        n_win = math.ceil(d.wilson_n(p0, 0.06, Z975) - 1e-9)
        self.assertEqual(it['window.min_samples']['value'], n_win)
        self.assertEqual(it['band.step_s']['value'], d.ceil_to(max(10.0, n_win / rate), 5.0))   # D ~ 0: mu = n
        self.assertEqual(it['band.min_windows']['value'], math.ceil(1 + 0.5 * (Z975 / 0.5) ** 2))  # tau = 1 for constant counts
        e = it['effect.window_s']['inputs']['per_criterion']['target_non2xx_ratio_delta']
        s0, s1 = p0 * (1 - p0), 0.30 * 0.70
        self.assertAlmostEqual(e['n_balanced'], d.balanced_n(0.12, 0.30, s0, s1, 1.0, Z95, Z80), places=6)
        n_e = max(d.effect_n(0.12, 0.30, s0, s1, 1.0, Z95, Z80, e['n_b']), n_win)
        self.assertAlmostEqual(e['n'], n_e, places=6)
        self.assertEqual(it['effect.window_s']['value'], d.ceil_to(max(n_e / rate, 2 * 5.0), 5.0))
        self.assertEqual(it['observation.cadence_s']['value'], 10.0)                # 2 x 5 s scrape
        self.assertEqual(it['telemetry.max_gap_s']['value'], 10.0)
        self.assertEqual(it['effect.start_offset_s']['value'], d.ceil_to(0.25 + 5 + 1, 5.0))  # max bucket 0.25 + scrape + skew
        self.assertEqual(it['planning.stress']['value'], 1.0)                      # constant rate: no burst

    def test_queue_drain_closed_form(self):
        nw = 120
        s = self.world(nw=nw)
        s['queue'] = {'depth': [1.0] * nw, 'consumed': [10] * nw, 'handler_s': [0.1] * nw}   # lambda 2/s, h = 0.01 s
        q = {'slot_queue_depth_growth': {'value': 60.0, 'provenance': 'V1_REFERENCE', 'source': 's', 'evidence_ids': ['e'],
                                         'at': '2026-10-30T00:00:00Z'}}
        x = inputs(family='F08', seg=s, mde=q)
        x['q01']['tolerances']['queue_drain'] = {'drain_seconds': 20, 'require_consumption': True}
        x['mechanism_params'].update(delay_ms=d.num(1000, 'DECLARED', 'plan', evidence_id='plan'),
                                     consumer_concurrency=d.num(1, 'ESTIMATE', 'worldgen', evidence_id='wg'))
        r = d.derive(x)
        self.assertEqual(r['status'], 'DRAFT', r.get('refusals'))
        dr = r['items']['recovery.queue_drain_s']['inputs']['drain']
        mu_h, mu_f, lam = 1 / 0.01, 1 / 1.01, 2.0
        backlog = (lam - mu_f) * 90.0 + 1.0
        self.assertAlmostEqual(dr['backlog'], backlog, places=6)
        self.assertAlmostEqual(dr['T_drain'], (backlog - min(max(2 * 1, 1 + 5), 1 + 2.5)) / (mu_h - lam), places=6)
        e = r['items']['effect.window_s']['inputs']['per_criterion']['slot_queue_depth_growth']
        self.assertAlmostEqual(e['T'], d.queue_effect_time(lam - mu_f, lam, e['D'], 29, 1.0, 0.8), places=6)
        self.assertEqual(r['items']['recovery.queue_drain_s']['compare']['label'], d.STRICTER)   # 5 s < 20 s

    def test_quantile_family_uses_order_statistic(self):
        s = self.world()
        s['slot'] = {'ops': [20] * 120}
        s['latency']['slot'] = buckets(2400)
        m = {'slot_datastore_p95_delta_s': {'value': 0.30, 'provenance': 'V1_REFERENCE', 'source': 's', 'evidence_ids': ['e'],
                                            'at': '2026-10-30T00:00:00Z'}}
        r = d.derive(inputs(family='F09', seg=s, mde=m))
        w = r['items']['window.min_p95_ops']
        self.assertEqual(w['inputs']['per_statistic']['n_order_statistic'], 72)
        f = r['measured']['slot.p95_density']['value']
        self.assertEqual(w['value'], max(72, d.quantile_n(0.95, f, 0.105, Z975)))
        self.assertEqual(w['compare_v1']['label'], d.STRICTER)                      # 72 > V1 min_p95_ops 20


class Labelling(unittest.TestCase):
    def test_label_rules(self):
        self.assertEqual(d.label(135.0, [135.0, 210.0], 120, 'min'), d.STRICTER)
        self.assertEqual(d.label(135.0, [100.0, 210.0], 120, 'min'), d.SAME)
        self.assertEqual(d.label(60.0, [60.0, 90.0], 120, 'min'), d.LOOSER)
        self.assertEqual(d.label(10.0, [10.0, 10.0], 15, 'max'), d.STRICTER)
        self.assertEqual(d.label(0.4, [0.3, 0.5], 0.25, 'max'), d.LOOSER)
        self.assertEqual(d.label(0.12, [0.05, 0.2], 0.12, 'range'), d.SAME)
        self.assertEqual(d.label(0.12, [0.15, 0.2], 0.12, 'range'), d.LOOSER)
        self.assertEqual(d.label(20.0, None, 20, 'form'), d.SAME)
        self.assertEqual(d.label(25.0, None, 20, 'form'), d.LOOSER)
        self.assertEqual(d.label(math.inf, None, 20, 'min'), d.INFEASIBLE)
        self.assertEqual(d.label(None, None, 20, 'min'), d.NOT_DERIVED)

    def test_record_labels_and_r4_list(self):
        base = d.derive(inputs())
        v = base['items']['baseline.length_s']['value']
        for bound, want in ((v - 60.0, d.STRICTER), (v, d.SAME), (v + 600.0, d.LOOSER)):
            x = inputs()
            x['q01']['tolerances']['timing']['min_baseline_seconds'] = bound
            r = d.derive(x)
            c = r['items']['baseline.length_s']['compare']
            self.assertEqual(c['label'], want, (bound, c))
            in_r4 = any(e['item'] == 'baseline.length_s' for e in r['r4_required'])
            self.assertEqual(in_r4, want == d.LOOSER)
            self.assertIn('baseline.length_s', r['labels'][want])
            if want == d.LOOSER:
                self.assertIn('NOT applied', c['admissibility'])
            if want == d.STRICTER:
                self.assertIn('additive', c['admissibility'])

    def test_every_class_b_item_is_labelled(self):
        r = d.derive(inputs())
        for k, it in r['items'].items():
            if it['class'] == 'B':
                self.assertIn('compare', it, k)
                self.assertIn(it['compare']['label'], (d.SAME, d.STRICTER, d.LOOSER, d.NOT_DERIVED, d.INFEASIBLE), k)
            for kk in ('value', 'method', 'inputs', 'uncertainty'):
                self.assertIn(kk, it, (k, kk))

    def test_class_b_bounds_never_changed(self):
        x = inputs()
        before = copy.deepcopy(x['q01']['tolerances'])
        d.derive(x)
        self.assertEqual(x['q01']['tolerances'], before)


class SealedReads(unittest.TestCase):
    def test_unsealed_and_tampered_files_refused(self):
        with tempfile.TemporaryDirectory() as t:
            with self.assertRaises(d.DerivationError):
                d.Sealed(t, 1 << 20)
            p = os.path.join(t, 'a.json')
            with open(p, 'w') as f:
                f.write('{"x": 1}')
            with open(p, 'rb') as f:
                h = hashlib.sha256(f.read()).hexdigest()
            with open(os.path.join(t, 'SHA256SUMS'), 'w') as f:
                f.write('%s  a.json\n' % h)
            s = d.Sealed(t, 1 << 20)
            self.assertEqual(s.json('a.json'), {'x': 1})
            with self.assertRaises(d.DerivationError):
                s.json('b.json')                                                  # not listed
            with open(p, 'w') as f:
                f.write('{"x": 2}')
            with self.assertRaises(d.DerivationError):
                d.Sealed(t, 1 << 20).json('a.json')                               # sha mismatch
            with self.assertRaises(d.DerivationError):
                d.Sealed(t, 3).json('a.json')                                     # read bound

    def test_grid_increase_resets_and_late_series(self):
        v = [[0, '5'], [5, '7'], [10, '2'], [15, '4']]                             # reset at t=10 (counts from 0)
        a = d._grid_increase(v, [0, 5, 10, 15])
        self.assertEqual([a[i + 1] - a[i] for i in range(3)], [2.0, 2.0, 2.0])
        a = d._grid_increase([[10, '3'], [15, '4']], [0, 5, 10, 15])               # appears at 10: nothing before it
        self.assertEqual([a[i + 1] - a[i] for i in range(3)], [0.0, 0.0, 1.0])


class TestDerivedDispatch(unittest.TestCase):
    """derive() routes inputs carrying a science_policy to the derived-governs compiler (acceptance.py); inputs with a bound q01
    record keep the legacy DRAFT / REPLAY behaviour (the V1 replay function is unchanged)."""

    def test_derived_path(self):
        sys.path.insert(0, HERE)
        import test_v2_acceptance as ta
        r = d.derive(ta.inputs_for(ta.LARGE, 'F06'))
        self.assertEqual(r['schema'], 'odys.factory.v2.acceptance.v1')
        self.assertIn(r['status'], ('COMPILED', 'COMPILED_PARTIAL'))
        self.assertNotIn('q01_binding', r)

    def test_legacy_path_unchanged(self):
        r = d.derive(inputs())
        self.assertEqual(r['schema'], d.SCHEMA)
        self.assertEqual(r['status'], 'DRAFT')

    def test_measure_v2_adds_dispersion_tau_layout(self):
        M = d.measure_v2(inputs())
        for k in ('namespace.dispersion', 'namespace.tau', 'namespace.latency_le', 'namespace.latency_cum', 'target.tau'):
            self.assertIn(k, M)
        self.assertGreaterEqual(M['namespace.tau']['value'], 1.0)
        self.assertLessEqual(M['namespace.dispersion']['ci'][0], M['namespace.dispersion']['value'])
        legacy = d.measure(inputs(), 0.05)
        self.assertTrue(all(k in M for k in legacy))


if __name__ == '__main__':
    unittest.main(verbosity=1)
