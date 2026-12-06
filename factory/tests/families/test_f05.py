"""F05 (F-REDIS-LATENCY) tests (family workstream C-F05): the I2 rev 1.2 record with measures[] under an optional I3 policy. Offline,
stdlib only, deterministic.

Worlds: the three shared I1 fixture worlds, r3 (gen-c 8fe2bc8: worlds.world_profile / world_measurement / world_overrides; small,
large, unseen; sync edges[].timeout_ms, edges[].retries / ops_per_request, files_read-sealed segments; unseen leaves catalog ->
pricing undeclared) and the F05 overlays in tests/fixtures/families/f05/ (SYNTHETIC: a re-measured targeted-load variant of small,
override tightening on large, and a Redis-bearing variant of the non-preset unseen diamond with and without the catalog -> pricing
timeout). The science policy is the FAMILY-OWNED fixture tests/fixtures/families/f05/science-policy.json (lead ruling, round 3: no
test asserts on the content of science_policy.default_policy(); exactly one test runs the hook against it and asserts only
i2_problems == [] or a POLICY refusal). The fixture's values are Workstream A's to declare.

  nice -n 19 python3 -I -B -m unittest discover -s factory/tests -p 'test_f05.py'
"""
import copy
import json
import math
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
OPS_FACTORY = os.path.dirname(os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, OPS_FACTORY)
sys.path.insert(0, HERE)
import worlds as W  # noqa: E402
from factory import common, science_policy  # noqa: E402  (default_policy: the one smoke test only)
from factory.families import f05, registry  # noqa: E402
from factory.iface import _v, derivation, executor, fault, metrics, world  # noqa: E402

FIX = os.path.join(os.path.dirname(HERE), 'fixtures', 'families', 'f05')
AD = registry.get('F05')
B = [0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0]
OUTCOME_WORDS = ('PASS', 'FAIL', 'REJECT', 'VERDICT', 'Q01-EFFECT', 'FAULT PHASE', 'FAULT-PHASE', 'POST-INJECTION', 'EFFECT PHASE',
                 'RECOVERY PHASE', 'OUTCOME')   # = gen-a acceptance.OUTCOME_WORDS (the compiler's M-4 source screen)


def _jload(name):
    with open(os.path.join(FIX, name)) as fh:
        return json.load(fh)


POLICY = _jload('science-policy.json')['policy']
POLICY_AT = POLICY['declared_at']


def policy(**f05_entry_changes):
    """The family fixture policy, with F05 minimum_effect entries changed ({...} updates, None drops), re-stamped and validated."""
    p = copy.deepcopy(POLICY)
    p.pop('content_sha256')
    entry = p['minimum_effect']['F05']
    for metric, ch in f05_entry_changes.items():
        if ch is None:
            entry.pop(metric)
        else:
            entry[metric].update(ch)
            if entry[metric]['form'] == 'absolute':
                entry[metric].pop('baseline_quantity', None)
    if not entry:
        p['minimum_effect'].pop('F05')
    p = common.stamp(p)
    assert derivation.validate_policy(p) == [], derivation.validate_policy(p)
    return p


def slot_only():
    return policy(target_http_p95_delta_s=None)


def _cum(counts):
    keys = [repr(b) if b != int(b) else '%.1f' % b for b in B] + ['+Inf']
    run, out = 0, {}
    for k, c in zip(keys, counts):
        run += c
        out[k] = run
    return out


def _restamp_seg(s):
    """Re-seal an edited segment with the r3 fixture convention (worlds.world_measurement): files_read {export path: sha256 of the
    series it holds} and segment sha256 = sha256(files_read) (the I1 1.3+ rule)."""
    if 'files_read' in s:
        s['files_read'] = {'prometheus-export/%s.json' % k: common.sha256_obj(s[k]) for k in
                           ('target', 'namespace', 'latency', 'latency_windows', 'services', 'slots', 'scrape') if k in s}
        s['sha256'] = common.sha256_obj(s['files_read'])
    else:
        s['sha256'] = common.sha256_obj({k: v for k, v in s.items() if k != 'sha256'})


def overlay(name):
    """(world_profile, measurement, overrides): a shared I1 world with an F05 overlay, restamped and validated."""
    ov = _jload(name + '.json')
    assert ov['schema'] == 'odys.factory.v2.tests.f05-overlay.v3', name
    raw = W.load(ov['base'])
    wp = W.world_profile(ov['base'])
    for svc, slots in ov.get('add_slots', {}).items():
        (s,) = [x for x in wp['services'] if x['name'] == svc]
        s['datastore_slots'] += slots
        s['technology_hint'] = sorted(set(s['technology_hint']) | {x['technology'] for x in slots})
    wp['dependency_graph']['edges'] += ov.get('add_edges', [])
    for t in ov.get('edge_timeouts_ms', []):   # I1 rev 1.1 edges[].timeout_ms, set in this F05 fixture only
        (e,) = [e for e in wp['dependency_graph']['edges'] if (e['from'], e['to'], e['kind']) == (t['from'], t['to'], 'sync_http')]
        e['timeout_ms'] = t['timeout_ms']
    if 'targeted_load' in ov:
        wp['traffic_plan']['targeted_load'] = ov['targeted_load']
    wp = common.stamp(wp)
    assert world.validate_profile(wp) == [], world.validate_profile(wp)
    m = W.world_measurement(ov['base'])
    m['world_profile'] = _v.ref(wp)
    healthy = m['segments'][0]
    n = len(healthy['target']['requests'])

    def split(total):
        q, r = divmod(int(total), n)
        return [q + (1 if i < r else 0) for i in range(n)]
    rs = raw['measurement']['segments'][0]['services']
    for ss in ov.get('slot_segments', []):
        fr = ss.get('from_raw') or {}
        t_req = ss.get('target_requests', rs[fr['target']]['requests'] if fr else None)
        t_cnt = ss.get('target_counts') or rs[fr['target']]['latency']['counts']
        s_cnt = ss.get('slot_counts') or rs[fr['slot']]['latency']['counts']
        s_ops = ss.get('slot_ops', fr.get('slot_ops'))
        # the re-measured service's series replace the shared ones (its shared latency_windows would contradict the new totals)
        healthy.setdefault('services', {})[ss['service']] = {'requests': split(t_req), 'errors': [0] * n, 'latency': _cum(t_cnt),
                                                           'histogram_bounds_s': list(B)}
        healthy.setdefault('slots', {})['%s/%s' % (ss['service'], ss['slot'])] = {'kind': 'datastore', 'ops': split(s_ops),
                                                                               'latency': _cum(s_cnt), 'histogram_bounds_s': list(B)}
        _restamp_seg(healthy)
    m = common.stamp(m)
    assert world.validate_measurement(m) == [], world.validate_measurement(m)
    o = W.world_overrides(ov['base']) or {'schema': executor.OVERRIDES_SCHEMA}
    if 'targeted_load' in ov:
        o['targeted_load'] = ov['targeted_load']
    if 'override_timeouts_ms' in ov:
        o['caller_timeouts_ms'] = ov['override_timeouts_ms']
    return wp, m, o


def shared(n):
    return W.world_profile(n), W.world_measurement(n), W.world_overrides(n)


def slot_series(m):
    """[("svc/slot", services[svc], slots["svc/slot"])] of the healthy segment, for in-place mutation; re-stamp afterwards."""
    h = m['segments'][0]
    return [(k, h['services'][k.split('/', 1)[0]], v) for k, v in sorted((h.get('slots') or {}).items()) if v.get('kind') == 'datastore']


def measure(rec, mid):
    (m,) = [x for x in rec['measures'] if x['id'] == mid]
    return m


def excluded(rec, svc):
    return ' '.join(x['reason'] for x in rec['target_eligibility']['excluded'] if x['service'] == svc)


OVERLAYS = ('small-targeted', 'large-timeouts', 'unseen-redis', 'unseen-redis-declared')
ALL = [('shared', n) for n in W.NAMES] + [('overlay', n) for n in OVERLAYS]


def world_of(kind, n):
    return shared(n) if kind == 'shared' else overlay(n)


class TestHelpers(unittest.TestCase):
    def test_i1_histogram_is_cumulative_and_matches_hand_arithmetic(self):
        b, c, n, inf = f05.hist_i1(_cum([253, 16, 1] + [0] * 9), B)
        q, lo, hi, mass = f05.prom_quantile(b, c)
        self.assertAlmostEqual(q, 0.005 + 0.005 * (0.95 * 270 - 253) / 16, places=12)   # Prometheus linear interpolation
        self.assertEqual((lo, hi, n, inf), (0.005, 0.01, 270, 0.0))
        self.assertAlmostEqual(mass, 16 / 270)
        with self.assertRaises(ValueError):   # per-bucket counts (not cumulative over le) are refused
            f05.hist_i1(dict(zip(list(_cum([1] * 12)), [1, 14, 156, 190, 79, 10, 0, 0, 0, 0, 0, 0])), B)
        self.assertIsNone(f05.prom_quantile(*f05.hist_i1(_cum([1] + [0] * 10 + [99]), B)[:2]))

    def test_full_width_resolution_and_histogram_floor(self):
        self.assertEqual(f05.bucket_width(B, 0.006), 0.005)
        self.assertEqual(f05.bucket_width(B, 0.026), 0.025)
        self.assertEqual(f05.bucket_width(B, 11.0), math.inf)
        x = 0.006   # w_b = 0.005; v = 0.03 puts x + v = 0.036 in (0.025, 0.05]: 0.005 + 0.025 = 0.03 <= v
        h = f05.histogram_floor(B, x)
        self.assertAlmostEqual(h, 0.03, places=9)
        self.assertGreaterEqual(h + 1e-12, f05.bucket_width(B, x) + f05.bucket_width(B, x + h))
        for v in (0.005, 0.01, 0.02, 0.029):   # nothing smaller resolves at full width
            self.assertLess(v, f05.bucket_width(B, x) + f05.bucket_width(B, x + v))

    def test_envelope_and_shift_model(self):
        b, c, _, _ = f05.hist_i1(_cum([9, 58, 150, 47, 6] + [0] * 7), B)
        for d in (0.0, 0.003, 0.02, 0.047, 0.2):
            lo = f05.prom_quantile(b, f05.window_cum(b, c, d, 1.0, 2))[0]
            lin = f05.prom_quantile(b, f05.window_cum(b, c, d, 1.0, 1))[0]
            hi = f05.prom_quantile(b, f05.window_cum(b, c, d, 1.0, 0))[0]
            self.assertLessEqual(lo, lin + 1e-12)
            self.assertLessEqual(lin, hi + 1e-12)
        self.assertAlmostEqual(f05.model_quantile(b, c, 0.04) - f05.model_quantile(b, c), 0.04, places=9)   # a pure shift

    def test_counting_rules(self):
        self.assertEqual(f05.n_min_rule(0.05), max(math.ceil(math.log(0.05) / math.log(0.95)), math.ceil(1.6448536269514722 ** 2 * 19)))
        k = f05.poisson_lower(100.0, 0.2)
        cdf = lambda j: sum(math.exp(i * math.log(100) - 100 - math.lgamma(i + 1)) for i in range(j + 1))   # noqa: E731
        self.assertGreaterEqual(1 - cdf(k - 1), 0.8)
        self.assertLess(1 - cdf(k), 0.8)
        self.assertGreaterEqual(cdf(f05.poisson_upper(100.0, 0.005)), 0.995)
        self.assertAlmostEqual(f05._dispersion([2, 4, 2, 4]), (4 / 3) / 3)


class TestI2Gates(unittest.TestCase):
    """Every world, with and without a policy: the frozen I2 gate, I10 metrics, dated / non-V1 / non-outcome parameters."""

    @classmethod
    def setUpClass(cls):
        cls.recs = []
        for kind, n in ALL:
            for name, pol in (('none', None), ('fixture', policy()), ('slot-only', slot_only())):
                wp, m, o = world_of(kind, n)
                cls.recs.append(((kind, n, name), wp, m, AD.requirements(wp, m, o, policy=pol)))

    def test_every_world_validates_against_the_frozen_iface(self):
        for tag, wp, m, rec in self.recs:
            self.assertEqual(fault.validate(rec), [], tag)
            self.assertEqual(AD.i2_problems(rec), [], tag)
            self.assertEqual((rec['family'], rec['actuator'], rec['remediation']['class']), ('F05', 'F-REDIS-LATENCY', 'none'))
            self.assertEqual(rec['holds'], [])
            self.assertEqual(rec['quiescence'], {'queue': False, 'datastore': True, 'rules': None})
            if rec['status'] == 'REFUSED':   # a quantified refusal
                self.assertTrue(rec['refusal']['numbers'], tag)

    def test_measures_and_signals_are_i10(self):
        cat = metrics.names()
        seen = 0
        for tag, wp, m, rec in self.recs:
            for x in rec.get('measures', []) + rec['signals'] + rec.get('safety_screens', []):
                if 'metric' in x:
                    self.assertIn(x['metric'], cat, tag)
            if rec['status'] == 'REQUIREMENTS':
                seen += 1
                ids = [x['id'] for x in rec['measures']]
                self.assertIn('F05-M-SLOT-EFFECT', ids, tag)
                self.assertIn('F05-M-SLOT-RECOVERY', ids, tag)
                for x in rec['measures']:   # A's compiler judges effect over the effect window, recovery over the recovery window
                    self.assertEqual(x['window'], x['role'], tag)
        self.assertGreaterEqual(seen, 3)

    def test_parameters_are_dated_measured_with_evidence_never_v1_or_outcome(self):
        pol_at = POLICY_AT
        for tag, wp, m, rec in self.recs:
            seal = _v.ts_epoch(m['stage']['sealed_at'])
            ev_ids = {s['evidence_id'] for s in m['segments']}
            for k, p in rec['mechanism']['params'].items():
                if k not in f05.PASS_THROUGH_PARAMS:   # M-4: nothing F05 derives or that feeds an MDE / window / tolerance is V1
                    self.assertNotEqual(p['provenance'], 'V1_REFERENCE', (tag, k))
                self.assertIn('at', p, (tag, k))
                self.assertFalse([w for w in OUTCOME_WORDS if w in p['source'].upper()], (tag, k, p['source']))
                if p['provenance'] == 'MEASURED':
                    self.assertIn(p.get('evidence_id'), ev_ids, (tag, k))   # the segment id itself, never a suffix
                if k in ('latency_ms', 'slot_mde_s', 'recovery_residual_s'):   # policy-derived: the later of the seal and the policy
                    self.assertEqual(p['at'], max(m['stage']['sealed_at'], pol_at), (tag, k))
                else:
                    self.assertLessEqual(_v.ts_epoch(p['at']), seal, (tag, k))

    def test_deterministic_and_pure(self):
        wp, m, o = overlay('small-targeted')
        before = copy.deepcopy((wp, m, o))
        p = policy()
        a, b = AD.requirements(wp, m, o, policy=p), AD.requirements(*copy.deepcopy((wp, m, o)), policy=copy.deepcopy(p))
        self.assertEqual(a, b)
        self.assertEqual((wp, m, o), before)


class TestSharedWorlds(unittest.TestCase):
    def test_unseen_has_no_redis_slot(self):
        rec = AD.requirements(*shared('unseen'))
        self.assertEqual((rec['status'], rec['refusal']['class']), ('REFUSED', 'TOPOLOGY'))
        self.assertEqual(rec['refusal']['numbers']['redis_slot_users'], 0)

    def test_small_and_large_read_edge_timeouts_and_refuse_only_on_the_executor_floor(self):
        for n, rates in (('small', {'svc-002': 0.9}), ('large', {'svc-004': 0.48, 'svc-011': 0.48})):
            for pol in (None, policy()):   # Family Lead (round 3): genuine executor-floor refusals, kept
                rec = AD.requirements(*shared(n), policy=pol)
                self.assertEqual((rec['status'], rec['refusal']['class']), ('REFUSED', 'EXECUTOR'), n)
                nums = rec['refusal']['numbers']
                self.assertEqual(nums['redis_slot_users'], len(rates))
                for svc, r in rates.items():   # the 1000 ms edge timeouts are read: no CALLER_TIMEOUT_MISSING any more
                    self.assertNotIn('CALLER_TIMEOUT_MISSING', excluded(rec, svc))
                    self.assertNotIn('%s.callers_missing_timeout' % svc, nums)
                    self.assertAlmostEqual(nums['%s.target_rps' % svc], r, places=6)
                    self.assertEqual(nums['%s.lever_targeted_milli_rps' % svc], int(math.ceil((1.0 - r) * 1000 - 1e-9)))

    def test_a_missing_edge_timeout_fails_closed_and_an_override_cannot_supply_it(self):
        wp, m, o = shared('small')
        for e in wp['dependency_graph']['edges']:
            if e['to'] == 'svc-002':
                e.pop('timeout_ms', None)
        wp = common.stamp(wp)
        m['world_profile'] = _v.ref(wp)
        m = common.stamp(m)
        o = dict(o or {'schema': executor.OVERRIDES_SCHEMA}, caller_timeouts_ms=[{'from': 'svc-001', 'to': 'svc-002', 'timeout_ms': 900}])
        rec = AD.requirements(wp, m, o)
        self.assertEqual(rec['refusal']['numbers']['svc-002.callers_missing_timeout'], 1)
        self.assertIn('CALLER_TIMEOUT_MISSING', excluded(rec, 'svc-002'))
        self.assertTrue(any('override ignored: svc-001->svc-002 900 ms: the edge declares no timeout_ms' in x for x in rec['notes']))


class TestOverlayWorlds(unittest.TestCase):
    def test_small_targeted_without_policy_names_the_missing_entry(self):
        wp, m, o = overlay('small-targeted')
        rec = AD.requirements(wp, m, o)
        self.assertEqual(rec['status'], 'REQUIREMENTS', rec['refusal'])
        pr = rec['mechanism']['params']
        self.assertAlmostEqual(pr['slot_p95_s']['value'], round(0.005 + 0.005 * (0.95 * 450 - 422) / 26, 6))
        self.assertEqual((pr['slot_p95_s']['provenance'], pr['slot_p95_s']['evidence_id'], pr['slot_p95_s']['at']),
                         ('MEASURED', 'fixture-small/healthy', m['stage']['sealed_at']))
        self.assertEqual(pr['latency_ms_max']['value'], 1000 - 100 - 1)   # edge timeout - worst healthy call (100 ms bucket) - 1, k = 1
        self.assertIn('edges[].timeout_ms', pr['min_caller_timeout_ms']['source'])
        for k in ('latency_ms', 'slot_mde_s', 'recovery_residual_s'):
            self.assertNotIn(k, pr)   # policy-derived: absent without a policy
        eff = measure(rec, 'F05-M-SLOT-EFFECT')['params']
        self.assertTrue(eff['policy_status'].startswith('MISSING: no science policy given'))
        self.assertEqual(eff['policy_entry'], 'minimum_effect.F05.slot_datastore_p95_delta_s')
        self.assertNotIn('threshold_s', eff)

    def test_small_targeted_under_a_slot_only_policy(self):
        wp, m, o = overlay('small-targeted')
        p = slot_only()
        rec = AD.requirements(wp, m, o, policy=p)
        self.assertEqual(rec['status'], 'REQUIREMENTS', rec['refusal'])
        pr = rec['mechanism']['params']
        eff, rec_m = measure(rec, 'F05-M-SLOT-EFFECT')['params'], measure(rec, 'F05-M-SLOT-RECOVERY')['params']
        x, w_b = pr['slot_p95_s']['value'], pr['slot_p95_bucket_width_s']['value']
        # MDE = max(0.5 x slot.p95, full-width histogram floor, noise floor): the histogram floor binds on these 5 / 15 / 25 ms buckets
        self.assertAlmostEqual(eff['policy_term_s'], round(0.5 * x, 6), places=6)
        self.assertAlmostEqual(eff['histogram_floor_s'], round(f05.histogram_floor(B, x), 6), places=6)
        self.assertEqual(eff['mde_s'], max(eff['policy_term_s'], eff['histogram_floor_s'], eff['noise_floor_s']))
        self.assertEqual(eff['mde_binding'], 'histogram_floor')
        self.assertEqual(eff['resolution_bias_h0_s'], round(w_b + f05.bucket_width(B, x + eff['mde_s']), 6))   # full widths w_b + w_s
        self.assertGreater(eff['threshold_s'], eff['mde_s'] + eff['resolution_bias_h0_s'])
        self.assertEqual((eff['holm_m'], eff['alpha']), (2, 0.025))
        self.assertGreaterEqual(eff['power'], eff['power_required'])
        self.assertEqual(eff['power_required'], 0.8)
        d = pr['latency_ms']['value']
        self.assertEqual(eff['latency_ms'], d)
        self.assertLessEqual(d, pr['latency_ms_max']['value'])
        self.assertGreater(d / 1000.0 - eff['resolution_bias_h1_s'], eff['threshold_s'])
        self.assertGreaterEqual(rec_m['residual_s'], eff['mde_s'])
        self.assertLessEqual(rec_m['residual_s'], d / 1000.0)
        self.assertGreaterEqual(rec_m['power'], 0.8)
        self.assertEqual(rec['contract_bounds']['latency_ms']['lo'], d)
        self.assertNotIn(0.24, (eff['threshold_s'], eff['mde_s']))   # the V1 criterion is a reference only
        self.assertIn('fixture-small/healthy', pr['slot_p95_s']['source'])
        self.assertEqual(rec['derivation']['inputs'][-1], {'schema': p['schema'], 'sha256': p['content_sha256']})
        self.assertNotIn('F05-M-CALLER-EFFECT', [x['id'] for x in rec['measures']])
        self.assertEqual([s['role'] for s in rec['signals'] if s['metric'] == f05.CALLER_METRIC], ['mechanism'])   # observed, no claim

    def test_small_targeted_with_the_caller_visible_measure(self):
        """The fixture policy states minimum_effect.F05.target_http_p95_delta_s (I10 1.4): the caller-visible effect is a required
        effect criterion. Holm m = 3 (two effects + recovery); joint effect power 0.8 by the union bound, 0.9 per effect."""
        wp, m, o = overlay('small-targeted')
        rec = AD.requirements(wp, m, o, policy=policy())
        self.assertEqual(rec['status'], 'REQUIREMENTS', rec['refusal'])
        pr = rec['mechanism']['params']
        slot_p, cal = measure(rec, 'F05-M-SLOT-EFFECT')['params'], measure(rec, 'F05-M-CALLER-EFFECT')
        self.assertEqual((cal['role'], cal['metric'], cal['window']), ('effect', f05.CALLER_METRIC, 'effect'))
        c = cal['params']
        self.assertEqual((c['holm_m'], c['alpha'], c['power_required']), (3, round(0.05 / 3, 9), 0.9))
        self.assertEqual((slot_p['holm_m'], slot_p['power_required']), (3, 0.9))
        self.assertEqual(c['baseline_s'], round(pr['target_http_p95_s']['value'], 6))
        self.assertEqual(c['mde_s'], max(round(0.5 * c['baseline_s'], 6), round(f05.histogram_floor(B, c['baseline_s']), 6), c['mde_s']))
        self.assertGreaterEqual(c['power'], 0.9)
        self.assertGreater(c['expected_delta_s'], c['threshold_s'])
        d = pr['latency_ms']['value']
        self.assertLessEqual(d, pr['latency_ms_max']['value'])
        self.assertAlmostEqual(c['expected_delta_s'], d / 1000.0, places=3)   # k = 1: the target p95 shifts by about d
        # the caller-visible criterion binds: it needs a larger delay than the slot alone (slot-only design)
        self.assertGreater(d, measure(AD.requirements(wp, m, o, policy=slot_only()), 'F05-M-SLOT-EFFECT')['params']['latency_ms'])
        self.assertEqual([s['role'] for s in rec['signals'] if s['metric'] == f05.CALLER_METRIC], ['effect'])

    def test_latency_ms_is_the_smallest_powered_delay(self):
        wp, m, o = overlay('small-targeted')
        ctx, rows = AD._screen(wp, m, o)
        pol, _ = AD._policy(slot_only())
        dv = AD._derive(ctx, rows[0][2], pol)
        d = dv['latency_ms']
        S = dv['slot_series']
        theta = dv['slot']['theta']
        for ms in range(1, d):   # no smaller integer delay reaches the effect power (or resolves the recovery residual)
            v = ms / 1000.0
            nom, se1 = S.nominal(v)
            pw = f05._N.cdf((nom - S.R(nom) - theta) / se1)
            self.assertTrue(pw < dv['power_effect'] or dv['residual_s'] > v + 1e-12, ms)

    def test_override_tightens_and_never_loosens(self):
        wp, m, o = overlay('large-timeouts')
        ctx = AD._context(wp, m, o)
        self.assertEqual(ctx['timeouts'][('svc-006', 'svc-011')], 140)
        self.assertEqual(ctx['timeouts'][('svc-000', 'svc-004')], 1000)
        rec = AD.requirements(wp, m, o)
        self.assertEqual((rec['status'], rec['refusal']['class']), ('REFUSED', 'EXECUTOR'))
        self.assertTrue(any('svc-000->svc-004 1500 ms: not tighter than the declared 1000 ms' in x for x in rec['notes']))
        for key, sv, ss in slot_series(m):   # lift only the executor floor (exact rate x 3: 0.48 -> 1.44 rps) to expose the svc-011
            sv['requests'] = [x * 3 for x in sv['requests']]   # timeout bound; an integer factor keeps k = total ops / total requests
            ss['ops'] = [x * 3 for x in ss['ops']]             # exact (a truncated per-window x 2.5 lift depends on the window split)
        _restamp_seg(m['segments'][0])
        m = common.stamp(m)
        f11 = AD._facts(AD._context(wp, m, o), 'svc-011', 'ds-redis-0')[0]
        # r3 fixtures: the user's own slot ops = its requests x edge ops_per_request 1.0, so k = 1 exactly in total (r2 pooled 9 ops per
        # window against 7-8 requests: k 1.25, ceil 2); gen-c f8aeabe moved per-window counts only
        self.assertEqual((f11['k'], f11['kc']), (1.0, 1))
        self.assertEqual(f11['d_max'], 140 - 100 - 1)   # tightened 140 ms - worst healthy call (100 ms bucket) - 1 ms, / ceil(k) = 1
        self.assertEqual(f11['tightened'], ['svc-006->svc-011'])
        rec = AD.requirements(wp, m, o, policy=policy(slot_datastore_p95_delta_s={'form': 'absolute', 'value': 0.2, 'unit': 's'}))
        self.assertIn('TIMEOUT_BOUND', excluded(rec, 'svc-011'))   # a 200 ms minimum effect cannot fit under 39 ms

    def test_unseen_target_behind_an_undeclared_edge_fails_closed(self):
        for pol in (None, policy()):
            rec = AD.requirements(*overlay('unseen-redis'), policy=pol)
            self.assertEqual((rec['status'], rec['refusal']['class']), ('REFUSED', 'MECHANISM'))
            nums = rec['refusal']['numbers']
            self.assertEqual((nums['pricing.callers_missing_timeout'], nums['pricing.sync_callers']), (1, 2))
            self.assertIn('catalog->pricing', rec['refusal']['reason'])

    def test_unseen_with_the_edge_declared_goes_through(self):
        wp, m, o = overlay('unseen-redis-declared')
        rec = AD.requirements(wp, m, o)
        self.assertEqual(rec['status'], 'REQUIREMENTS', rec['refusal'])
        pr = rec['mechanism']['params']
        self.assertAlmostEqual(pr['ops_per_request']['value'], 1.5)
        self.assertEqual(pr['effect_window_s']['value'], 240 - 2 * 60)
        self.assertEqual(pr['latency_ms_max']['value'], (600 - 250 - 1) // 2)
        for pol in (policy(), slot_only()):   # the 174 ms bound is below the smallest powered delay: quantified TIMEOUT_BOUND
            rec = AD.requirements(wp, m, o, policy=pol)
            self.assertEqual((rec['status'], rec['refusal']['class']), ('REFUSED', 'MECHANISM'))
            nums = rec['refusal']['numbers']
            self.assertEqual((nums['pricing.TIMEOUT_BOUND'], nums['pricing.latency_ms_max']), (1, 174))
            self.assertGreater(nums['pricing.latency_ms'], 174)


class TestPolicyIsAnInput(unittest.TestCase):
    def test_a_given_policy_without_a_usable_entry_is_a_policy_refusal(self):
        """iface 1.4 POLICY class (replaces the interim STATISTICAL_POWER + 'POLICY:' prefix): missing, invalid or unsupported."""
        wp, m, o = overlay('small-targeted')
        for pol, text in ((policy(slot_datastore_p95_delta_s=None), 'MISSING: science policy c-f05-fixture-policy-r3 declares no '
                                                                   'minimum_effect.F05.slot_datastore_p95_delta_s'),
                          (dict(policy(), alpha=2.0), 'POLICY_INVALID'),
                          (policy(slot_datastore_p95_delta_s={'baseline_quantity': 'namespace.p95'}),
                           "minimum_effect.F05.slot_datastore_p95_delta_s names baseline_quantity 'namespace.p95'")):
            rec = AD.requirements(wp, m, o, policy=pol)
            self.assertEqual(AD.i2_problems(rec), [])
            self.assertEqual((rec['status'], rec['refusal']['class']), ('REFUSED', 'POLICY'))
            self.assertIn(text, rec['refusal']['reason'])
            self.assertEqual((rec['refusal']['numbers']['policy_given'], rec['refusal']['numbers']['policy_free_eligible_targets']), (1, 1))
        rec = AD.requirements(wp, m, o)   # no policy at all: the policy-free record, naming the missing entry
        self.assertEqual(rec['status'], 'REQUIREMENTS')

    def test_default_policy_smoke(self):
        """The ONE run against A's science_policy.default_policy() (lead ruling): the gate only, no numbers."""
        rec = AD.requirements(*overlay('small-targeted'), policy=science_policy.default_policy())
        self.assertTrue(AD.i2_problems(rec) == [] or (rec['refusal'] or {}).get('class') == 'POLICY')
        self.assertEqual(AD.i2_problems(rec), [])

    def test_policy_values_drive_the_design(self):
        wp, m, o = overlay('small-targeted')
        a = measure(AD.requirements(wp, m, o, policy=slot_only()), 'F05-M-SLOT-EFFECT')['params']
        big = AD.requirements(wp, m, o, policy=policy(target_http_p95_delta_s=None,
                                                      slot_datastore_p95_delta_s={'form': 'absolute', 'value': 0.08, 'unit': 's'}))
        b = measure(big, 'F05-M-SLOT-EFFECT')['params']
        self.assertEqual((b['mde_s'], b['mde_binding']), (0.08, 'policy'))
        self.assertGreater(b['latency_ms'], a['latency_ms'])
        p2 = copy.deepcopy(slot_only())
        p2.pop('content_sha256')
        p2['family_wise']['alpha'] = p2['alpha'] = 0.01
        c = measure(AD.requirements(wp, m, o, policy=common.stamp(p2)), 'F05-M-SLOT-EFFECT')['params']
        self.assertEqual(c['alpha'], 0.005)
        self.assertGreater(c['threshold_s'], a['threshold_s'])

    def test_a_nominal_form_entry_is_honoured_and_infeasible_at_full_width(self):
        """A 0.5 x mechanism.nominal_effect entry (b = 0.5 d; the pre-cf62e3e A form, set here in the family fixture). With the
        full-width bias, H0 delta <= d / 2 against delta = d needs d / 2 > R(d) + R(d / 2) + noise: never on these 2-2.5x log buckets.
        Refused, quantified, never relaxed."""
        wp, m, o = overlay('small-targeted')
        p = policy(target_http_p95_delta_s=None,
                   slot_datastore_p95_delta_s={'baseline_quantity': f05.NOMINAL + f05.SLOT_METRIC})
        rec = AD.requirements(wp, m, o, policy=p)
        self.assertEqual((rec['status'], rec['refusal']['class']), ('REFUSED', 'STATISTICAL_POWER'))
        nums = rec['refusal']['numbers']
        self.assertEqual(nums['svc-002.POWER'], 1)
        self.assertLess(nums['svc-002.best_power'], nums['svc-002.power_required'])

    def test_thresholds_follow_the_world(self):
        wp, m, o = overlay('small-targeted')
        a = AD.requirements(wp, m, o, policy=slot_only())
        for _, _, ss in slot_series(m):
            ss['latency'] = _cum([100, 250, 90, 10, 0, 0, 0, 0, 0, 0, 0, 0])
        _restamp_seg(m['segments'][0])
        b = AD.requirements(wp, common.stamp(m), o, policy=slot_only())
        self.assertNotEqual(measure(a, 'F05-M-SLOT-EFFECT')['params']['threshold_s'], measure(b, 'F05-M-SLOT-EFFECT')['params']['threshold_s'])
        self.assertNotEqual(a['content_sha256'], b['content_sha256'])

    def test_insufficient_window_is_refused_with_a_rate_lever(self):
        wp, m, o = overlay('small-targeted')
        wp['durations'] = dict(wp['durations'], fault_s=70)   # effect window 70 - 2 x 15 = 40 s: ~60 slot ops
        wp = common.stamp(wp)
        m['world_profile'] = _v.ref(wp)
        rec = AD.requirements(wp, common.stamp(m), o, policy=policy())
        self.assertEqual((rec['status'], rec['refusal']['class']), ('REFUSED', 'STATISTICAL_POWER'))
        nums = rec['refusal']['numbers']
        self.assertEqual(nums['svc-002.SAMPLE_SUFFICIENCY'], 1)
        self.assertGreater(nums['svc-002.lever_targeted_milli_rps'], 0)
        self.assertGreater(nums['svc-002.required_slot_ops_per_s'], nums['svc-002.slot_ops_per_s'])

    def test_caller_visible_effect_insensitive_when_few_requests_touch_the_slot(self):
        wp, m, o = overlay('small-targeted')
        for _, sv, _ in slot_series(m):
            sv['requests'] = [x * 30 for x in sv['requests']]   # k = 450 / 13500 = 0.033 < 1 - p: the slot stays sufficient
        _restamp_seg(m['segments'][0])
        rec = AD.requirements(wp, common.stamp(m), o, policy=policy())
        self.assertEqual((rec['status'], rec['refusal']['class']), ('REFUSED', 'STATISTICAL_POWER'))
        nums = rec['refusal']['numbers']
        self.assertEqual(nums['svc-002.TARGET_INSENSITIVE'], 1)
        self.assertLess(nums['svc-002.fraction_on_slot'], 1 - f05.P)
        self.assertEqual(AD.requirements(wp, common.stamp(m), o, policy=slot_only())['status'], 'REQUIREMENTS')   # slot-only: fine

    def test_r3_edge_fields_are_carried(self):
        """I1 1.2 edges[].retries (callers) and the datastore edge ops_per_request (cross-check of the MEASURED k)."""
        wp, m, o = overlay('small-targeted')
        pr = AD.requirements(wp, m, o)['mechanism']['params']
        self.assertEqual((pr['caller_retries_max']['value'], pr['caller_retries_max']['provenance']), (0, 'DECLARED'))
        self.assertEqual(pr['declared_slot_ops_per_request']['value'], 1.0)
        self.assertAlmostEqual(pr['ops_per_request']['value'], 1.0)

    def test_i1_provenance_passes_through_unchanged(self):
        """Review MINOR-15 (REVIEW-GEN-C-DELTA-693693d): every I2 param copied from an I1 provenance-carrying value has exactly its I1
        provenance (a V1_REFERENCE input stays V1_REFERENCE, visible to A's screen), its evidence_id and its at; none feeds an MDE."""
        def expected(wp, rec):
            svc = rec['target_eligibility']['eligible'][0]['service']
            slot = rec['target_eligibility']['eligible'][0]['slot']
            edges = wp['dependency_graph']['edges']
            ret = [e['retries'] for e in edges if e['to'] == svc and e['kind'] == 'sync_http' and e.get('retries')]
            ops = [e['ops_per_request'] for e in edges if e['from'] == svc and e['kind'] == 'datastore' and e.get('slot') == slot
                   and e.get('ops_per_request')]
            out = {}
            if ret:
                out['caller_retries_max'] = max(ret, key=lambda r: r['value'])
            if ops:
                out['declared_slot_ops_per_request'] = ops[0]
            return out

        def check(wp, rec, tag):
            exp = expected(wp, rec)
            self.assertTrue(exp, tag)
            pr = rec['mechanism']['params']
            for k, src in exp.items():
                self.assertIn(k, f05.PASS_THROUGH_PARAMS)
                got = pr[k]
                self.assertEqual((got['value'], got['provenance'], got.get('evidence_id'), got['at']),
                                 (src['value'], src['provenance'], src.get('evidence_id'), src.get('at', got['at'])), (tag, k))
                if src.get('source'):
                    self.assertIn(src['source'], got['source'], (tag, k))
        for name in ('small-targeted', 'unseen-redis-declared'):
            wp, m, o = overlay(name)
            rec = AD.requirements(wp, m, o)
            self.assertEqual(rec['status'], 'REQUIREMENTS', name)
            check(wp, rec, name)
        # every I1 provenance, V1_REFERENCE included, survives unchanged (never relabelled ESTIMATE)
        for prov in ('V1_REFERENCE', 'ESTIMATE', 'MEASURED', 'DECLARED'):
            wp, m, o = overlay('small-targeted')
            for e in wp['dependency_graph']['edges']:
                for f in ('retries', 'ops_per_request'):
                    if e.get(f) and (e['to'] == 'svc-002' or e['from'] == 'svc-002'):
                        e[f] = dict(e[f], provenance=prov, **({'evidence_id': 'fixture-small/healthy'} if prov == 'MEASURED' else {}))
            wp = common.stamp(wp)
            self.assertEqual(world.validate_profile(wp), [])
            m['world_profile'] = _v.ref(wp)
            rec = AD.requirements(wp, common.stamp(m), o, policy=slot_only())
            self.assertEqual(AD.i2_problems(rec), [], prov)
            self.assertEqual(rec['status'], 'REQUIREMENTS', prov)   # the pass-through params feed no derivation: the design is unchanged
            check(wp, rec, prov)
            self.assertEqual({rec['mechanism']['params'][k]['provenance'] for k in f05.PASS_THROUGH_PARAMS}, {prov})


if __name__ == '__main__':
    unittest.main()
