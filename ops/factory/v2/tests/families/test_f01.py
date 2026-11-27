"""F01 (F-POD-CRASH) family tests (family workstream C-F01): the I2 rev 1.2 requirements (measures[] with I10 metrics, safety_screens,
contract_bounds, dated mechanism params) and the F01 derivation on the small, large and unseen I1 fixture worlds and on the F01
variants (tests/fixtures/families/f01/variants.json: measurement.gate_a overlays and scrape cadences), under the I3 policy kwarg
(the family-owned fixture policy tests/fixtures/families/f01/science-policy.json; one test only touches default_policy()), a
missing policy and missing entries (iface 1.4 POLICY class), on the r3 shared fixtures' measurement.gate_a: the
scrape visibility power model (PV-F01V-1 world-derived), the exact tests, the quantified refusals and the PV-F01V-1 hold at
authorization. Offline, deterministic, stdlib only.

  cd ops/factory && nice -n 19 python3 -I -B -m unittest discover -s v2/tests -p 'test_f01.py'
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
from v2 import acceptance as acc, common, families as table, remediation_check_v2, science_policy as sp  # noqa: E402
from v2.families import base, f01, registry  # noqa: E402
from v2.iface import _v, derivation as idv, fault as i2, metrics as i10  # noqa: E402

AD = registry.ADAPTERS['F01']
FIX = os.path.join(os.path.dirname(HERE), 'fixtures', 'families', 'f01')
with open(os.path.join(FIX, 'variants.json')) as _fh:
    VARIANTS = {v['id']: v for v in json.load(_fh)['variants']}
with open(os.path.join(FIX, 'science-policy.json')) as _fh:
    _POLDOC = json.load(_fh)      # the family-owned TEST FIXTURE policy (never A's default_policy content: lead ruling R3 section 3)
_CACHE = {}


def policy(form='relative', drop=(), **top):
    """The fixture policy, optionally with the absolute-form entry, F01 metrics dropped or top-level fields changed (re-stamped)."""
    p = copy.deepcopy(_POLDOC['policy'])
    if form == 'absolute':
        p['minimum_effect']['F01'].update(copy.deepcopy(_POLDOC['variants']['absolute']))
    for m in drop:
        del p['minimum_effect']['F01'][m]
    p.update(top)
    p.pop('content_sha256')
    return common.stamp(p)


POLICY = policy()


def variant(vid):
    """(world_profile, measurement, overrides) of an F01 variant: the shared I1 world plus gate_a and the scrape cadence."""
    v = VARIANTS[vid]
    b = v['base']
    wp, m, ov = W.world_profile(b), W.world_measurement(b), W.world_overrides(b)
    for s in m['segments']:
        if 'scrape_gaps_s' in v:
            s['scrape'] = {'gaps_s': [float(g) for g in v['scrape_gaps_s']]}
        if 'files_read' not in s:   # r3: a segment sha256 with files_read is the sha256 of files_read (I1), left as is
            s.pop('sha256', None)
            s['sha256'] = common.sha256_obj(s)
    ga = copy.deepcopy(m.get('gate_a') or {})
    for k, x in (v.get('gate_a') or {}).items():   # merged onto the r3 shared gate_a; null removes the key
        if x is None:
            ga.pop(k, None)
        else:
            ga[k] = copy.deepcopy(x)
    m['gate_a'] = ga
    m.pop('content_sha256', None)
    return wp, common.stamp(m), ov


def args(name):
    return variant(name[2:]) if name.startswith('v:') else (W.world_profile(name), W.world_measurement(name), W.world_overrides(name))


def req(name, pol=POLICY, key='P'):
    if ('r', name, key) not in _CACHE:
        _CACHE[('r', name, key)] = AD.requirements(*args(name), policy=pol)
    return copy.deepcopy(_CACHE[('r', name, key)])


def der(name, pol=POLICY, key='P'):
    if ('d', name, key) not in _CACHE:
        _CACHE[('d', name, key)] = AD.derivation(*args(name), policy=pol)
    return copy.deepcopy(_CACHE[('d', name, key)])


def target(name, svc):
    (t,) = [t for t in der(name)['targets'] if t['service'] == svc]
    return t


def all_names():
    return list(W.NAMES) + ['v:' + v for v in VARIANTS]


def sealed(name):
    return args(name)[1]['stage']['sealed_at']


class TestDistributions(unittest.TestCase):
    def test_exact_tails_and_bounds(self):
        self.assertAlmostEqual(f01.pois_sf(1, 2.0), 1 - math.exp(-2.0), places=12)
        self.assertAlmostEqual(f01.pois_sf(2, 1.5), 1 - math.exp(-1.5) * 2.5, places=12)
        self.assertAlmostEqual(f01.binom_sf(2, 5, 0.3), 1 - 0.7 ** 5 - 5 * 0.3 * 0.7 ** 4, places=12)
        self.assertAlmostEqual(f01.binom_cdf(0, 6, 0.5), 0.5 ** 6, places=12)
        self.assertAlmostEqual(f01.binom_upper(0, 450, 0.95), 1 - 0.05 ** (1 / 450), places=9)   # Clopper-Pearson, x = 0
        self.assertAlmostEqual(f01.poisson_upper(0, 0.95), -math.log(0.05), places=9)
        self.assertAlmostEqual(f01.poisson_upper(2, 0.95), 6.2958, places=3)                       # chi2(0.95, 6) / 2

    def test_conditional_critical_count(self):
        rho = 63.6 / 363.6   # b = 0: reject at x iff rho^x <= alpha
        self.assertEqual(f01.cond_critical(0, rho, 0.025), 3)
        self.assertGreater(rho ** 2, 0.025)
        self.assertLessEqual(rho ** 3, 0.025)
        self.assertGreaterEqual(f01.cond_critical(5, rho, 0.025), f01.cond_critical(0, rho, 0.025))

    def test_serving_n(self):
        n, c = f01.serving_n(0.0, 0.5, 0.025, 0.8)
        self.assertEqual((n, c), (6, 0))   # 0.5^6 = 0.0156 <= 0.025 < 0.5^5
        self.assertLessEqual(f01.binom_cdf(c, n, 0.5), 0.025)


class TestScrapePowerModel(unittest.TestCase):
    def test_uniform_gaps_closed_form(self):
        for g in (1.0, 5.0, 15.0, 30.0):
            for d in (0.5, 1.0, 3.6, 7.5, 16.0, 31.0, 45.0):
                for k in (1, 2, 3):
                    want = min(1.0, max(0.0, d / g - (k - 1)))
                    self.assertAlmostEqual(f01.p_at_least_k(d, [g, g, g], k), want, places=9, msg=(g, d, k))

    def test_non_uniform_cycle_and_guarantee(self):
        gaps = [15, 15, 30]
        self.assertAlmostEqual(f01.p_at_least_k(1.0, gaps, 1), 3 / 60, places=12)
        self.assertAlmostEqual(f01.p_at_least_k(20.0, gaps, 1), (15 + 15 + 20) / 60, places=12)
        self.assertEqual(f01.guaranteed_window(gaps, 1), 30)
        self.assertEqual(f01.guaranteed_window(gaps, 3), 60)
        self.assertEqual(f01.guaranteed_window([15, 15, 15, 45], 3), 75)
        self.assertAlmostEqual(f01.p_at_least_k(30.0, gaps, 1), 1.0)
        self.assertAlmostEqual(f01.d_min_for_power(gaps, 1, 0.8), 18.0, places=4)
        self.assertAlmostEqual(f01.d_min_for_power([15, 15, 15, 45], 1, 0.8), 27.0, places=4)
        for d in (0.5, 2, 9, 18, 29):   # monotone in d, anti-monotone in k
            self.assertLessEqual(f01.p_at_least_k(d, gaps, 2), f01.p_at_least_k(d, gaps, 1))
            self.assertLessEqual(f01.p_at_least_k(d, gaps, 1), f01.p_at_least_k(d + 1, gaps, 1))

    def test_slower_cadence_never_raises_power(self):
        p0 = f01.binom_upper(0, 450, 0.95)
        prev_e = prev_g = 2.0
        for g in (1, 5, 15, 30, 60):
            e = f01.error_power(1.5, 0.5 * 9.0, 9.0 + 2 * g, 300, p0, 0.025)[0]
            v = f01.p_at_least_k(4.5, [g], 1)
            self.assertLessEqual(e, prev_e)
            self.assertLessEqual(v, prev_g)
            prev_e, prev_g = e, v


class TestI2Gates(unittest.TestCase):
    def test_every_world_and_variant_passes_the_i2_gates_under_each_policy_path(self):
        for n in all_names():
            for key, pol in (('P', POLICY), ('drop', policy(drop=('caller_visible_error_ratio_delta', 'target_readiness_gap_s'))), ('none', None)):
                r = req(n, pol, key)
                self.assertEqual(i2.validate(r), [], (n, key))
                self.assertEqual(AD.i2_problems(r), [], (n, key))
                self.assertEqual((r['family'], r['actuator'], r['name']), ('F01', 'F-POD-CRASH', 'POD_CRASH_RESTART'), n)
                self.assertEqual(r['produced_at'], args(n)[0]['produced_at'], n)
                self.assertEqual([h['id'] for h in r['holds']], ['F01-PV-F01V-1'], n)
                if r['status'] == 'REFUSED':
                    self.assertTrue(r['refusal']['numbers'], (n, key))      # quantified
                    self.assertFalse(r['refusal']['reason'].startswith('POLICY:'), (n, key))   # the retired prefix
                    if key == 'none' and r['refusal']['class'] not in ('TELEMETRY', 'TOPOLOGY'):
                        self.assertEqual(r['refusal']['class'], 'POLICY', n)

    def test_measures_and_signals_name_i10_metrics(self):
        cat = i10.names()
        seen = 0
        for n in all_names():
            r = req(n)
            for x in r.get('measures', []) + r['signals']:
                self.assertIn(x['metric'], cat, (n, x))
            for x in r.get('safety_screens', []):
                self.assertTrue('metric' not in x or x['metric'] in cat)
            if r['status'] == 'REQUIREMENTS':
                seen += 1
                ids = [x['id'] for x in r['measures']]
                self.assertEqual(ids[0], 'F01-M-REPLACED', n)
                self.assertEqual(ids[2:], ['F01-M-SERVING', 'F01-M-READY'], n)
                self.assertIn(ids[1], ('F01-M-CALLER-ERRORS', 'F01-M-READINESS-GAP'), n)
                self.assertEqual([x['role'] for x in r['measures']], ['effect', 'effect', 'recovery', 'recovery'])
                self.assertEqual({(s['metric'], s['role']) for s in r['signals']}, {(x['metric'], x['role']) for x in r['measures']})
                self.assertIn(('target_pod_replaced', 'effect'), {(s['metric'], s['role']) for s in r['signals']})   # Q01-supported
        self.assertGreaterEqual(seen, 5)

    def test_mechanism_params_are_prospective_and_never_v1(self):
        for n in all_names():
            r = req(n)
            if r['status'] != 'REQUIREMENTS':
                continue
            seal = _v.ts_epoch(sealed(n))
            segs = {x['evidence_id'] for x in args(n)[1]['segments']}
            for k, p in r['mechanism']['params'].items():
                self.assertFalse([w for w in acc.OUTCOME_WORDS if w in p['source'].upper()], (n, k, p['source']))   # A's M-4 screen
                self.assertNotEqual(p['provenance'], 'V1_REFERENCE', (n, k))   # review M-4
                self.assertIn('at', p, (n, k))
                self.assertLessEqual(_v.ts_epoch(p['at']), seal, (n, k))
                if p['provenance'] == 'MEASURED':
                    self.assertIn(p.get('evidence_id'), segs, (n, k))   # iface 1.11: exactly a segment id; the selector is evidence_key
                    self.assertTrue(i2.EVIDENCE_KEY_RE.fullmatch(p['evidence_key']), (n, k))
                else:
                    self.assertNotIn('evidence_key', p, (n, k))
                self.assertNotIn('[selector', p['source'], (n, k))      # the pre-1.11 suffix is gone
            for k in ('crash_to_ready_lo_s', 'replacement_ready_s', 'scrape_gap_max_s', 'target_call_rate_rps',
                      'target_healthy_error_ratio_ub'):   # every MDE / window / tolerance input is MEASURED
                self.assertEqual(r['mechanism']['params'][k]['provenance'], 'MEASURED', (n, k))
            self.assertNotIn('V1_REFERENCE', json.dumps(r['measures']))

    def test_deterministic(self):
        for n in ('small', 'v:small-gatea', 'v:small-gatea-errors'):
            self.assertEqual(AD.requirements(*args(n), policy=POLICY), req(n))
            self.assertEqual(AD.derivation(*args(n), policy=POLICY), der(n))


class TestPolicyKwarg(unittest.TestCase):
    def test_hook_signature(self):
        import inspect
        sig = inspect.signature(AD.requirements)
        self.assertEqual(list(sig.parameters)[:3], ['world_profile', 'measurement', 'overrides'])
        self.assertEqual(sig.parameters['policy'].kind, inspect.Parameter.KEYWORD_ONLY)
        self.assertIsNone(sig.parameters['policy'].default)

    def test_no_policy_refuses_with_a_quantified_policy_reason(self):
        r = req('v:small-gatea', None, 'none')
        self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'POLICY'))   # iface 1.4
        self.assertTrue(r['refusal']['reason'].startswith('no I3 science-policy given'))
        for m in f01.POLICY_METRICS:
            self.assertIn(m, r['refusal']['reason'])
        self.assertEqual(r['refusal']['numbers']['eligible_targets'], len(der('v:small-gatea')['target_eligibility']['rule_eligible']))
        self.assertNotIn('0.05', json.dumps(r['refusal']['numbers']))   # no alpha / power invented
        self.assertNotIn('alpha', ' '.join(r['refusal']['numbers']))

    def test_missing_effect_entries_are_a_policy_refusal_naming_them(self):
        p = policy(drop=('caller_visible_error_ratio_delta', 'target_readiness_gap_s'))
        r = AD.requirements(*args('v:small-gatea'), policy=p)
        self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'POLICY'))
        self.assertIn('POLICY_ENTRY_MISSING: minimum_effect.F01.caller_visible_error_ratio_delta', r['refusal']['reason'])
        self.assertIn('POLICY_ENTRY_MISSING: minimum_effect.F01.target_readiness_gap_s', r['refusal']['reason'])
        self.assertEqual(r['refusal']['numbers']['policy_missing_entries'], 2)
        d = AD.derivation(*args('v:small-gatea'), policy=p)
        self.assertEqual(d['policy']['missing'], ['POLICY_ENTRY_MISSING: minimum_effect.F01.%s' % m for m in f01.POLICY_METRICS[:2]])
        self.assertTrue(target_of(d, 'svc-001')['channels']['R-SERVING']['feasible'])   # the present recovery entry is used

    def test_default_policy_passes_the_i2_gate(self):
        # the ONE default_policy() test (lead ruling R3 section 3): the I2 gate only, no numbers, no content of A's policy
        self.assertEqual(AD.i2_problems(AD.requirements(*args('v:small-gatea'), policy=sp.default_policy())), [])

    def test_a_single_missing_entry_leaves_the_other_channel(self):
        p = policy(drop=('target_readiness_gap_s',))   # the caller-error entry stays
        d = AD.derivation(*args('v:small-gatea'), policy=p)
        self.assertEqual((d['status'], d['selected']), ('ADMISSIBLE', 'svc-001'))
        t = target_of(d, 'svc-001')
        self.assertEqual(t['effect_channel'], 'E-ERRORS')
        self.assertIn('POLICY_ENTRY_MISSING: minimum_effect.F01.target_readiness_gap_s', t['channels']['E-READINESS-GAP']['reason'])
        r = AD.requirements(*args('v:small-gatea'), policy=p)
        self.assertEqual(i2.validate(r), [])
        self.assertEqual(r['measures'][1]['id'], 'F01-M-CALLER-ERRORS')

    def test_alpha_power_and_effects_come_from_the_policy(self):
        p = copy.deepcopy(POLICY)
        p['family_wise']['alpha'] = 0.02
        p['power'] = 0.9
        p.pop('content_sha256')
        p = common.stamp(p)
        self.assertEqual(idv.validate_policy(p), [])
        r = AD.requirements(*args('v:small-gatea'), policy=p)
        g = {x['id']: x for x in r['measures']}
        self.assertEqual(g['F01-M-READINESS-GAP']['params']['alpha_i'], 0.01)
        self.assertEqual(g['F01-M-SERVING']['params']['power'], 0.9)
        ks = args('v:small-gatea')[1]['gate_a']['kube_state_scrape_gaps_s']['value']
        self.assertAlmostEqual(g['F01-M-READINESS-GAP']['params']['visibility_d_min_s'], 0.9 * ks, places=4)   # policy power x gap
        self.assertNotEqual(r['content_sha256'], req('v:small-gatea')['content_sha256'])
        pa = policy('absolute')
        a = AD.derivation(*args('v:small-gatea'), policy=pa)   # an absolute minimum effect below the visibility floor
        t = target_of(a, 'svc-001')['channels']['E-READINESS-GAP']
        v = pa['minimum_effect']['F01']['target_readiness_gap_s']['value']
        self.assertEqual(t['d_mde_s'], v)
        self.assertAlmostEqual(t['power'], min(1.0, v / ks), places=4)
        self.assertEqual(t['feasible'], v / ks >= pa['power'])
        self.assertEqual(target_of(a, 'svc-001')['effect_channel'], 'E-ERRORS')

    def test_policy_without_ci_level_or_tampered(self):
        p = copy.deepcopy(POLICY)
        p['notes'] = [x for x in p['notes'] if x != sp.design_note('ci_level')]
        p.pop('content_sha256')
        r = AD.requirements(*args('v:small-gatea'), policy=common.stamp(p))
        self.assertEqual(r['refusal']['class'], 'POLICY')
        self.assertIn('POLICY_ENTRY_MISSING: notes design ci_level', r['refusal']['reason'])
        t = copy.deepcopy(POLICY)
        t['power'] = 0.5                                           # not re-stamped
        r = AD.requirements(*args('v:small-gatea'), policy=t)
        self.assertEqual(r['refusal']['class'], 'POLICY')
        self.assertTrue(r['refusal']['reason'].startswith('POLICY_INVALID'))


def target_of(d, svc):
    (t,) = [t for t in d['targets'] if t['service'] == svc]
    return t


class TestEligibility(unittest.TestCase):
    def test_small(self):
        te = der('small')['target_eligibility']
        self.assertEqual(te['rule_eligible'], ['svc-001', 'svc-002', 'svc-004'])
        why = {x['service']: x['reason'] for x in te['excluded']}
        self.assertIn('NO_IN_WORLD_SYNC_CALLER', why['svc-000'])          # the front door: only the load generator calls it
        self.assertIn('NOT_ON_REQUEST_PATH', why['svc-003'])              # a queue consumer, no synchronous caller

    def test_large_and_unseen(self):
        self.assertEqual(len(der('large')['target_eligibility']['rule_eligible']), 39)
        u = der('unseen')['target_eligibility']
        self.assertEqual(u['rule_eligible'], ['catalog', 'checkout', 'pricing'])
        why = {x['service']: x['reason'] for x in u['excluded']}
        self.assertIn('NOT_DEPLOYMENT', why['ledger'])                    # an application StatefulSet
        self.assertIn('NOT_ON_REQUEST_PATH', why['mailer'])               # reached only over an async_queue edge


def expect(name, svc, pol=POLICY):
    """Every planned quantity of one target RECOMPUTED from the raw fixture inputs (gate_a, scrape.gaps_s, segment.services, the
    profile durations / lag / replicas / recovered_when) and the policy, with the f01 primitives tested in closed form above.
    No fixture-derived number is pinned in the tests (gen-c review MINOR-1, anti-churn rule)."""
    if pol is POLICY and ('x', name, svc) in _CACHE:
        return dict(_CACHE[('x', name, svc)])
    wp, m, _ = args(name)
    h, ga = m['segments'][0], m.get('gate_a') or {}
    T = _v.ts_epoch(h['end']) - _v.ts_epoch(h['start'])
    ci, alpha, power = sp.DESIGN['ci_level'], pol['family_wise']['alpha'] / f01.HOLM_M, pol['power']
    me = pol['minimum_effect']['F01']
    for e in me.values():
        assert e['form'] == 'relative_to_baseline'
    ps = (ga.get('per_service') or {}).get(svc) or {}
    d = ps.get('crash_to_ready_s') or ga['crash_to_ready_s']
    d_lo, d_hi = (d['ci'][0], d['ci'][1]) if d.get('ci') else (d['value'], d['value'])
    hs = ps.get('harness_check_latency_s') or ga.get('harness_check_latency_s')
    hc = (hs['ci'][1] if hs.get('ci') else hs['value']) if hs else 0.0
    gaps = [g for g in h['scrape']['gaps_s'] if g > 0]
    sr = h['services'][svc]
    n, e = sum(sr['requests']), sum(sr['errors'])
    lam, p0 = n / T, f01.binom_upper(e, n, ci)
    (R,) = [s['replicas'] for s in wp['services'] if s['name'] == svc]
    lag, k = wp['telemetry']['max_ingestion_lag_s'], f01._k_rec(wp)
    obs, L_b = wp['durations']['observation_s'], wp['durations']['baseline_s']
    L_w = d_lo + 2 * max(gaps)
    kappa = me['caller_visible_error_ratio_delta']['value'] * d_lo * (1 - p0)
    x = {'d_lo': d_lo, 'd_hi': d_hi, 'harness': hc, 'lambda': lam, 'p0_ub': p0, 'L_w': L_w, 'replicas': R, 'obs': obs,
         'W_rep': d_hi + f01.guaranteed_window(gaps, k) + lag, 'alpha_i': alpha, 'power_req': power,
         'e_power': f01.error_power(lam, kappa, L_w, L_b, p0, alpha)[0] if R == 1 else None,
         'mde_calls': kappa * lam, 'delta': me['target_non2xx_ratio_delta']['value'] / R}
    x['ready'] = x['W_rep'] + hc
    x['n_R'] = f01.serving_n(p0, x['delta'], alpha, power)[0]
    x['RJ'] = x['n_R'] / lam
    if R == 1:
        x['lambda_min'] = f01.lambda_min(kappa, L_w, L_b, p0, alpha, power, f01.DECLARED['internal_rate_cap_rps']['value'])
        fd = sum(h['target']['requests']) / T
        x['front_door_lo'] = x['lambda_min'] / (lam / fd) if x['lambda_min'] else None
    ks, ch = ga.get('kube_state_scrape_gaps_s'), ga.get('pod_churn_per_min')
    if ks and ch:
        g = ks['ci'][1] if ks.get('ci') else ks['value']
        rho = ch['ci'][1] / 60 if ch.get('ci') else f01.poisson_upper(int(round(ch['value'] * T / 60)), ci) / T
        d_mde = me['target_readiness_gap_s']['value'] * d_lo
        x.update(g_ks=g, d_mde=d_mde, g_power=min(1.0, d_mde / g), visibility=power * g, type_i=1 - math.exp(-rho * (d_hi + g)))
    if pol is POLICY:
        _CACHE[('x', name, svc)] = dict(x)
    return x


class Near(unittest.TestCase):
    def near(self, got, want, places=3, msg=None):
        self.assertIsNotNone(got, msg)
        self.assertAlmostEqual(got, want, places=places, msg=msg)

    def channels_match(self, name, svc):
        """The derivation of (name, svc) equals the independent recomputation; returns (target, expectation)."""
        t, x = target(name, svc), expect(name, svc)
        c = t['channels']
        self.assertEqual((t['d']['lo'], t['d']['hi']), (x['d_lo'], x['d_hi']), (name, svc))
        if x['e_power'] is None:
            self.assertIn('INFEASIBLE_BY_MECHANISM', c['E-ERRORS']['reason'])
        else:
            self.near(c['E-ERRORS']['power'], x['e_power'], msg=(name, svc))
            self.near(c['E-ERRORS']['window_s'], x['L_w'], msg=(name, svc))
            self.near(c['E-ERRORS']['mde']['excess_failed_calls'], x['mde_calls'], msg=(name, svc))
        if 'g_power' in x:
            g = c['E-READINESS-GAP']
            self.near(g['power'], x['g_power'], msg=(name, svc))
            self.near(g['visibility_d_min_s'], x['visibility'], msg=(name, svc))
            self.near(g['type_i'], x['type_i'], places=5, msg=(name, svc))
            self.assertEqual(g['feasible'], x['g_power'] >= x['power_req'] and x['type_i'] <= x['alpha_i'], (name, svc))
        self.near(c['E-REPLACED']['window_s'], x['W_rep'], msg=(name, svc))
        self.near(c['R-READY']['window_s'], x['ready'], msg=(name, svc))
        self.assertEqual(c['R-SERVING']['n_calls'], x['n_R'], (name, svc))
        self.near(c['R-SERVING']['window_s'], x['RJ'], msg=(name, svc))
        self.near(c['R-SERVING']['delta'], x['delta'], msg=(name, svc))
        return t, x


class TestSharedWorldsR3(Near):
    """The r3 shared fixtures carry measurement.gate_a (round 2: every shared world refused TELEMETRY for its absence)."""

    def test_every_eligible_target_matches_the_recomputation(self):
        for n in all_names():
            d = der(n)
            for t in d['targets']:
                if t['d'] is not None and 'E-ERRORS' in t.get('channels', {}) and t['lambda_rps']:
                    self.channels_match(n, t['service'])

    def test_small_is_admissible_on_its_caller_errors(self):
        r, d = req('small'), der('small')
        t, x = self.channels_match('small', 'svc-001')
        self.assertEqual(t['d_scope'], 'world')
        self.assertEqual(r['status'] == 'REQUIREMENTS', x['e_power'] >= x['power_req'])
        self.assertEqual(d['selected'], 'svc-001')
        self.assertEqual(t['effect_channel'], 'E-ERRORS')
        self.assertFalse(t['channels']['E-READINESS-GAP']['feasible'])     # the slow kube-state max gap: below the visibility floor
        self.assertLess(t['channels']['E-READINESS-GAP']['power'], x['power_req'])
        self.near(r['contract_bounds']['f01.front_door_rps']['lo'], x['front_door_lo'])
        self.assertEqual(r['mechanism']['params']['harness_check_latency_s']['value'], x['harness'])

    def test_large_and_unseen_refuse_for_power_with_numbers(self):
        for n, svc in (('large', 'svc-001'), ('unseen', 'pricing'), ('unseen', 'catalog')):
            r, x = req(n), expect(n, svc)
            self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'STATISTICAL_POWER'), n)
            num = r['refusal']['numbers']
            self.near(num['%s.gauge_power' % svc], x['g_power'])
            self.near(num['%s.gauge_visibility_d_min_s' % svc], x['visibility'])
            self.assertLess(x['g_power'], x['power_req'])
            if x['e_power'] is None:
                self.assertIsNone(num['%s.e_errors_power' % svc])        # replicas > 1: no caller-error channel
            else:
                self.near(num['%s.e_errors_power' % svc], x['e_power'])
                self.assertLess(x['e_power'], x['power_req'])
                self.near(num['%s.lambda_min_rps' % svc], x['lambda_min'])
                self.assertGreater(x['lambda_min'], x['lambda'])
        for n in W.NAMES:
            self.assertNotIn('gate_a.crash_to_ready_s', (req(n)['refusal'] or {}).get('reason', ''))

    def test_without_gate_a_crash_to_ready_the_world_refuses_telemetry(self):
        wp, m, _ = args('small')
        m = copy.deepcopy(m)
        del m['gate_a']['crash_to_ready_s']
        m.pop('content_sha256')
        r = AD.requirements(wp, common.stamp(m), policy=POLICY)
        self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'TELEMETRY'))
        self.assertIn('gate_a.crash_to_ready_s', r['refusal']['reason'])
        self.near(r['refusal']['numbers']['svc-001.lambda_rps'], expect('small', 'svc-001')['lambda'])


class TestVariants(Near):
    def test_small_gatea_plans_the_better_powered_measure(self):
        r, d = req('v:small-gatea'), der('v:small-gatea')
        t, x = self.channels_match('v:small-gatea', 'svc-001')
        self.assertEqual((r['status'], d['selected']), ('REQUIREMENTS', 'svc-001'))
        e = t['channels']
        want = 'E-READINESS-GAP' if x['g_power'] > x['e_power'] else 'E-ERRORS'
        self.assertEqual(t['effect_channel'], want)
        self.assertEqual(e[want]['planned'], True)
        self.assertEqual(t['holm'], {'m': 2, 'checks': [want, 'R-SERVING'], 'alpha_i': x['alpha_i']})
        m = {y['id']: y for y in r['measures']}
        self.assertEqual(m['F01-M-REPLACED']['params']['replacement_ready_s'], x['d_hi'])
        self.assertEqual(r['mechanism']['moves'], {'target_pod_replaced': 'increase', f01.CHANNEL_METRIC[want]: 'increase'})
        p = r['mechanism']['params']
        self.assertEqual(p['crash_to_ready_lo_s']['value'], x['d_lo'])
        self.assertEqual(p['crash_to_ready_lo_s']['at'], args('v:small-gatea')[1]['gate_a']['crash_to_ready_s']['at'])
        self.assertEqual(r['target_eligibility']['eligible'][0], {'service': 'svc-001', 'slot': None, 'kind': 'kubernetes'})

    def test_without_kube_state_cadence_the_caller_errors_are_planned(self):
        r, d = req('v:small-gatea-errors'), der('v:small-gatea-errors')
        t, x = self.channels_match('v:small-gatea-errors', 'svc-001')
        self.assertEqual(r['status'], 'REQUIREMENTS')
        self.assertEqual(t['effect_channel'], 'E-ERRORS')
        self.assertIn('MEASUREMENT_REQUIRED: no MEASURED gate_a.kube_state_scrape_gaps_s', t['channels']['E-READINESS-GAP']['reason'])
        self.assertEqual(r['measures'][1]['id'], 'F01-M-CALLER-ERRORS')
        self.near(r['mechanism']['params']['effect_window_s']['value'], x['L_w'])
        b = r['contract_bounds']['f01.front_door_rps']
        self.near(b['lo'], x['front_door_lo'])
        self.assertEqual((b['class'], b['unit']), ('STATISTICAL_POWER', 'rps'))
        for s in ('svc-001', 'svc-002', 'svc-004'):   # admissible exactly where the recomputed power reaches the policy power
            self.assertEqual(s in d['admissible'], expect('v:small-gatea-errors', s)['e_power'] >= x['power_req'], s)
        excl = {y['service']: y['reason'] for y in r['target_eligibility']['excluded']}
        self.assertTrue(excl['svc-002'].startswith('INFEASIBLE'))
        self.assertIn('needs lambda_t >= %s rps' % target('v:small-gatea-errors', 'svc-002')['channels']['E-ERRORS']['lambda_min_rps'],
                      excl['svc-002'])

    def test_faster_scrape_raises_power_and_shortens_windows(self):
        a, b = target('v:small-gatea-errors', 'svc-001')['channels'], target('v:small-gatea-errors-scrape5', 'svc-001')['channels']
        self.channels_match('v:small-gatea-errors-scrape5', 'svc-001')
        self.assertGreater(b['E-ERRORS']['power'], a['E-ERRORS']['power'])
        self.assertLess(b['E-ERRORS']['window_s'], a['E-ERRORS']['window_s'])
        self.assertLess(b['E-REPLACED']['window_s'], a['E-REPLACED']['window_s'])
        ra, rb = req('v:small-gatea-errors'), req('v:small-gatea-errors-scrape5')
        self.assertLess(rb['contract_bounds']['f01.front_door_rps']['lo'], ra['contract_bounds']['f01.front_door_rps']['lo'])
        self.assertGreaterEqual(len(der('v:small-gatea-errors-scrape5')['admissible']), len(der('v:small-gatea-errors')['admissible']))

    def test_slower_scrape_is_refused_with_numbers(self):
        r, x = req('v:small-gatea-scrape60'), expect('v:small-gatea-scrape60', 'svc-001')
        self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'STATISTICAL_POWER'))
        num = r['refusal']['numbers']
        self.near(num['svc-001.e_errors_power'], x['e_power'])
        self.near(num['svc-001.lambda_min_rps'], x['lambda_min'])
        self.assertLess(x['e_power'], x['power_req'])
        self.assertGreater(x['W_rep'], x['obs'])
        self.assertIn('L_w %.1f s' % x['L_w'], r['refusal']['reason'])
        self.assertIn('W_rep %.1f s > observation bound %.1f s' % (x['W_rep'], x['obs']), r['refusal']['reason'])

    def test_pv_f01v_1_world_derived_visibility_refuses_a_slow_kube_state_cadence(self):
        r, x = req('v:large-gatea-ks30'), expect('v:large-gatea-ks30', 'svc-001')
        self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'STATISTICAL_POWER'))
        num = r['refusal']['numbers']
        self.near(num['svc-001.gauge_power'], x['g_power'])
        self.near(num['svc-001.gauge_visibility_d_min_s'], x['visibility'])
        self.assertLess(x['d_mde'], x['visibility'])                        # the minimum effect is below the world visibility floor
        self.assertIn('the world-derived visibility floor %.3f s' % x['visibility'], r['refusal']['reason'])
        self.assertIsNone(num['svc-001.e_errors_power'])
        self.assertNotIn(str(f01.V1_REFERENCE['pv_f01v_1']['theta']), json.dumps(num))   # the V1 theta is no input

    def test_large_with_a_fast_kube_state_cadence(self):
        r, d = req('v:large-gatea-ks5'), der('v:large-gatea-ks5')
        t, x = self.channels_match('v:large-gatea-ks5', 'svc-001')
        self.assertEqual((r['status'], d['selected']), ('REQUIREMENTS', 'svc-001'))
        self.assertEqual(len(d['admissible']), len(d['target_eligibility']['rule_eligible']))
        self.assertEqual(t['effect_channel'], 'E-READINESS-GAP')
        self.assertIn('INFEASIBLE_BY_MECHANISM', t['channels']['E-ERRORS']['reason'])

    def test_measured_churn_can_refuse_the_gauge(self):
        r, x = req('v:large-gatea-churn'), expect('v:large-gatea-churn', 'svc-001')
        self.channels_match('v:large-gatea-churn', 'svc-001')
        self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'STATISTICAL_POWER'))
        self.assertIn('churn Type I', r['refusal']['reason'])
        self.assertGreater(x['type_i'], x['alpha_i'])
        self.assertGreaterEqual(x['g_power'], x['power_req'])               # visible, but the spontaneous-dip Type I is too high

    def test_unseen_topology(self):
        r = req('v:unseen-gatea')
        self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'STATISTICAL_POWER'))
        x = expect('v:unseen-gatea', 'pricing')
        self.assertLess(max(x['e_power'], x['g_power']), x['power_req'])
        r, d = req('v:unseen-gatea-ks2'), der('v:unseen-gatea-ks2')
        self.assertEqual((r['status'], d['admissible']), ('REQUIREMENTS', d['target_eligibility']['rule_eligible']))
        self.channels_match('v:unseen-gatea-ks2', 'pricing')

    def test_gate_a_v1_reference_and_post_seal_values_are_not_used(self):
        r = req('v:small-gatea-v1ref')
        self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'TELEMETRY'))
        self.assertIn('provenance V1_REFERENCE is not used', r['refusal']['reason'])
        r = req('v:small-gatea-postseal')
        self.assertEqual(r['refusal']['class'], 'TELEMETRY')
        self.assertIn('after the measurement seal', r['refusal']['reason'])

    def test_per_service_gate_a_governs_its_target(self):
        r = req('v:small-per-service')
        t, x = self.channels_match('v:small-per-service', 'svc-001')
        ps = args('v:small-per-service')[1]['gate_a']['per_service']['svc-001']
        self.assertEqual((t['d_scope'], t['harness_scope'], x['d_lo'], x['harness']),
                         ('per_service', 'per_service', ps['crash_to_ready_s']['ci'][0], ps['harness_check_latency_s']['value']))
        self.assertEqual(target('v:small-per-service', 'svc-002')['d_scope'], 'world')
        self.assertGreater(t['channels']['E-ERRORS']['power'], target('small', 'svc-001')['channels']['E-ERRORS']['power'])   # longer D
        p = r['mechanism']['params']
        self.assertEqual(p['crash_to_ready_lo_s']['evidence_key'], 'gate_a.per_service["svc-001"].crash_to_ready_s')   # iface 1.11
        self.assertEqual(p['harness_check_latency_s']['evidence_key'], 'gate_a.per_service["svc-001"].harness_check_latency_s')
        self.assertEqual(p['target_call_rate_rps']['evidence_key'], 'services["svc-001"]')
        self.near(r['contract_bounds']['f01.front_door_rps']['lo'], x['front_door_lo'])

    def test_per_service_only_targets_without_a_timing_are_excluded(self):
        r, d = req('v:small-per-service-only'), der('v:small-per-service-only')
        self.assertEqual((r['status'], d['selected'], d['admissible']), ('REQUIREMENTS', 'svc-002', ['svc-002']))
        excl = {y['service']: y['reason'] for y in r['target_eligibility']['excluded']}
        self.assertIn('MEASUREMENT_REQUIRED: no MEASURED gate_a.per_service.svc-001.crash_to_ready_s', excl['svc-001'])
        self.channels_match('v:small-per-service-only', 'svc-002')


class TestRecordShape(unittest.TestCase):
    def test_requirements_record(self):
        r = req('v:small-gatea')
        self.assertEqual(r['schema'], common.schema('fault-requirements'))
        self.assertTrue(common.verify_stamp(r))
        self.assertEqual(r['requirements_id'], 'fixture-small.F01')
        self.assertEqual(r['mechanism']['params']['pod_count']['value'], 1)
        self.assertEqual(r['remediation']['class'], 'platform_self_heal')
        self.assertEqual((r['remediation']['action'], r['remediation']['execute']), ('platform_self_heal', False))
        self.assertEqual(remediation_check_v2.CATALOGUE['F-POD-CRASH'], 'platform_self_heal')
        self.assertEqual(table.FAMILIES['F01']['remediation'], 'platform_self_heal')
        self.assertEqual(r['quiescence'], {'queue': False, 'datastore': False, 'rules': None})   # svc-001 produces, never consumes
        self.assertEqual(r['observable_signals'], ['metrics', 'kube_state'])
        self.assertTrue(any('no per-episode validity claim' in x for x in r['notes']))
        self.assertTrue(any('INCONCLUSIVE' in x for x in r['notes']))
        self.assertEqual(r['derivation']['inputs'][2]['sha256'], POLICY['content_sha256'])
        m = der('v:small-gatea')
        for c, x in target_of(m, 'svc-001')['channels'].items():
            self.assertTrue(x.get('h0') or not x.get('applicable'), c)
        self.assertIn('never a floor', m['v1_reference']['label'])
        self.assertIn('kube_deployment_status_replicas_ready', m['source_series']['readiness_gap'])

    def test_safety_screens(self):
        for n in ('v:small-gatea', 'small'):
            s = {x['id']: x for x in req(n)['safety_screens']}
            self.assertEqual((s['F01-S-PV-F01V-1']['class'], s['F01-S-PV-F01V-1']['enforced_at']), ('AUTHORIZATION', 'LIVE_GATE'))
            self.assertEqual(s['F01-S-POD-COUNT']['class'], 'SAFETY_CEILING')

    def test_input_problems_refuse_telemetry(self):
        wp = W.world_profile('small')
        r = AD.requirements(wp, policy=POLICY)
        self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'TELEMETRY'))
        self.assertIn('MEASUREMENT_MISSING', r['refusal']['reason'])
        self.assertEqual(AD.i2_problems(r), [])
        m = W.world_measurement('small')
        m['segments'][0]['scrape']['gaps_s'] = [1.0]            # not re-stamped
        self.assertIn('MEASUREMENT_INVALID', AD.requirements(wp, m, policy=POLICY)['refusal']['reason'])
        self.assertIn('MEASUREMENT_MISMATCH', AD.requirements(W.world_profile('unseen'), W.world_measurement('small'),
                                                              policy=POLICY)['refusal']['reason'])
        with self.assertRaises(ValueError):
            AD.requirements({'schema': 'x'})


class TestHoldAtAuthorization(unittest.TestCase):
    def test_no_planning_refusal_and_no_q01_text(self):
        self.assertIsNone(AD.refusal)
        self.assertFalse(hasattr(f01, 'NO_Q01'))          # neither imported nor used
        for n in all_names():
            r = req(n)
            self.assertNotIn('V2-SC-1 r3 section 1', json.dumps(r))
            if r['refusal']:
                self.assertNotIn('PV-F01V-1', r['refusal']['reason'])   # a hold never refuses
                self.assertNotIn('AUTHORIZATION_REQUIRED', r['refusal']['reason'])

    def test_pv_f01v_1_is_a_hold_enforced_at_authorization(self):
        (h,) = AD.i2_identity()['holds']
        self.assertEqual((h['id'], h['kind'], h['enforced_at']), ('F01-PV-F01V-1', 'authority', 'AUTHORIZATION'))
        self.assertEqual(AD.holds[0]['record'], f01.f01v.record_path())
        why = AD.hold_problems({})
        self.assertTrue(why and all(x.startswith('AUTHORIZATION_REQUIRED') for x in why))
        self.assertTrue(AD.hold_problems({'holds_lifted': {'F01-PV-F01V-1': {'path': f01.f01v.record_path(), 'sha256': '0' * 64}}}))

    def test_live_path_refuses_with_its_own_reason(self):
        with self.assertRaises(base.core.Refused) as cm:
            AD.module()
        self.assertIn('LIVE_PATH_PENDING', str(cm.exception))
        self.assertNotIn('V2-SC-1 r3 section 1', str(cm.exception))


if __name__ == '__main__':
    unittest.main()
