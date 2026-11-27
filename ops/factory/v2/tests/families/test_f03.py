"""F03 (F-ERROR-RATE) family tests (family workstream C-F03, round 2): I2 rev 1.2 requirements on the three shared I1 fixture worlds
and the F03 variants under an I3 science policy (given, missing, default without the F03 consistency entry, invalid), the measures[]
interface (I10 metrics, nominal effects), prospective parameter provenance (no V1_REFERENCE, dated, evidence ids), the exact
binomial arithmetic, the Type I allocation, the alignment to rules/f03_c4v2.py version 2, the hold at authorization and remediation
catalogue v2. Offline, stdlib only, deterministic.

  cd ops/factory && nice -n 19 python3 -I -B -m unittest discover -s v2/tests -p 'test_f03.py'
"""
import copy
import json
import math
import os
import sys
import tempfile
import unittest
from statistics import NormalDist

HERE = os.path.dirname(os.path.abspath(__file__))
OPS_FACTORY = os.path.dirname(os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, OPS_FACTORY)
sys.path.insert(0, HERE)
import worlds as W  # noqa: E402
from v2 import common  # noqa: E402
from v2 import remediation_check_v2 as rc2  # noqa: E402
from v2 import science_policy as sp  # noqa: E402
from v2.families import base, f03, registry  # noqa: E402
from v2.iface import _v, derivation, fault, metrics  # noqa: E402
from v2.rules import f03_c4v2  # noqa: E402

FIX = os.path.join(os.path.dirname(HERE), 'fixtures', 'families', 'f03')
VARIANTS = os.path.join(FIX, 'variants.json')
with open(os.path.join(FIX, 'science-policy.json')) as _fh:
    POLICY = json.load(_fh)['policy']        # TEST FIXTURE: science-policy-v1-r1 + minimum_effect.F03.binomial_fraction_consistency
AD = registry.get('F03')
P = 0.5
VARIANT_NAMES = ('long_fault', 'noisy_baseline', 'bursty', 'trickle', 'no_target', 'no_metrics', 'closed_loop', 'runtime_off',
                 'overdispersed_baseline')


def _without_consistency(pol):
    r = copy.deepcopy(pol)
    r.pop('content_sha256')
    r['policy_id'] = 'f03-test-fixture-policy-no-c'
    r['minimum_effect']['F03'].pop('binomial_fraction_consistency')
    return common.stamp(r)


POLICY_NO_C = _without_consistency(POLICY)    # family-owned: the fixture policy without the F03 consistency entry


def world(name):
    return W.world_profile(name), W.world_measurement(name), W.world_overrides(name)


def req(name, **kw):
    return AD.requirements(*world(name), **kw)


def _set(o, keys, val):
    k = keys[0]
    if k == '*':
        for x in o:
            _set(x, keys[1:], val)
        return
    k = int(k) if isinstance(o, list) else k
    if len(keys) == 1:
        o[k] = copy.deepcopy(val)
    else:
        _set(o[k], keys[1:], val)


def variant(name):
    """(world_profile, measurement, overrides) of a shared I1 fixture with the F03 variant edits applied and re-stamped."""
    with open(VARIANTS) as fh:
        v = json.load(fh)['variants'][name]
    wp, m, ov = (copy.deepcopy(x) for x in world(v['base']))
    for path, val in v['edits']:
        head, rest = path.split('.', 1)
        _set({'profile': wp, 'measurement': m}[head], rest.split('.'), val)
    wp.pop('content_sha256')
    wp = common.stamp(wp)
    m['world_profile'] = _v.ref(wp)
    m.pop('content_sha256')
    return wp, common.stamp(m), ov


def vreq(name, **kw):
    return AD.requirements(*variant(name), **kw)


def restamp(rec, **edits):
    r = copy.deepcopy(rec)
    r.pop('content_sha256')
    for k, v in edits.items():
        r[k] = v
    return common.stamp(r)


def full_cdf(c, n, p):
    """Untruncated reference P(X <= c) (exact lgamma sum over 0..c)."""
    return sum(math.exp(math.lgamma(n + 1) - math.lgamma(x + 1) - math.lgamma(n - x + 1) + x * math.log(p) + (n - x) * math.log1p(-p))
               for x in range(0, c + 1))


def seg(m):
    (x,) = [g for g in m['segments'] if '#' not in g['evidence_id']]
    return x


def series_of(wp, m, svc):
    sg = seg(m)
    return (sg.get('services') or {}).get(svc) or (sg['target'] if svc == wp['traffic_plan']['front_door']['service'] else None)


def rate_of(wp, m, svc):
    sg = seg(m)
    return sum(series_of(wp, m, svc)['requests']) / (_v.ts_epoch(sg['end']) - _v.ts_epoch(sg['start']))


def guard_of(wp, m):
    sg = seg(m)
    return float(max(list(sg['scrape']['gaps_s']) + [sg['step_s'], wp['telemetry_cadence']['scrape_interval_s']]))


def disp_of(xs):
    mean = sum(xs) / len(xs)
    return sum((x - mean) ** 2 for x in xs) / (len(xs) - 1) / mean


def pois_tail(c, mu):
    """Independent P(N >= c), N ~ Poisson(mu): 1 - the plain log-space pmf sum over 0..c-1."""
    return 1.0 - sum(math.exp(x * math.log(mu) - mu - math.lgamma(x + 1)) for x in range(c))


def c_power(n, p, p0u, delta, a):
    """Independent power of the two-sided F03-C test at n (full binomial sums): critical values at a / 4 per tail."""
    p_hi = p + (1 - p) * p0u
    lo = max([c for c in range(n + 1) if full_cdf(c, n, p) <= a / 4] or [-1])
    hi = min([c for c in range(n + 1) if 1 - full_cdf(c - 1, n, p_hi) <= a / 4] or [n + 1])

    def rej(q):
        return (full_cdf(lo, n, q) if lo >= 0 else 0.0) + (1 - full_cdf(hi - 1, n, q) if hi <= n else 0.0)
    return min(rej(p - delta), rej(p_hi + delta)), lo, hi


def check_mu(t, mu, n_req, d, level=0.99):
    """The predicted mean reaches n_req with probability >= level: exact Poisson when D <= 1, the normal bound otherwise."""
    if d is None or d <= 1:
        t.assertGreaterEqual(pois_tail(n_req, mu), level - 1e-9)
        t.assertLess(pois_tail(n_req, mu - 0.01), level)
    else:
        z = NormalDist().inv_cdf(level)
        t.assertAlmostEqual(mu - z * math.sqrt(d * mu), n_req, places=6)


def all_records():
    """Every I2 record the tests reason about: shared worlds and variants, under no policy and the two family-owned policies."""
    out = []
    for pol in (None, POLICY_NO_C, POLICY):
        for w in W.NAMES:
            out.append(('%s/%s' % (w, pol and pol['policy_id']), req(w, policy=pol), W.world_measurement(w)))
        for v in VARIANT_NAMES:
            a = variant(v)
            out.append(('%s/%s' % (v, pol and pol['policy_id']), AD.requirements(*a, policy=pol), a[1]))
    return out


class TestPolicyPath(unittest.TestCase):
    """alpha, power, count_assurance and the minimum effects come from the I3 policy only; a missing entry is named."""

    def test_the_policy_fixture_is_a_valid_i3_policy(self):
        self.assertEqual(derivation.validate_policy(POLICY), [])
        self.assertEqual(derivation.validate_policy(POLICY_NO_C), [])
        self.assertEqual(POLICY['count_assurance'], {'level': 0.99})   # stated in the fixture, not read from A's design notes
        self.assertEqual(POLICY['status'], 'DRAFT')
        self.assertIn('TEST FIXTURE', POLICY['declared_by'])
        self.assertFalse(hasattr(f03, 'PROPOSED_POLICY'))       # no family-held alpha / power / rho any more

    def test_no_policy_is_a_quantified_policy_refusal(self):
        for w in W.NAMES:
            r = req(w)
            self.assertEqual(AD.i2_problems(r), [], w)
            self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'POLICY'), w)       # iface 1.4 class
            self.assertTrue(r['refusal']['reason'].startswith('the science policy lacks science-policy.v1'), w)
            n = r['refusal']['numbers']
            self.assertIn('minimum_effect.F03.binomial_fraction_consistency', n['policy_missing'])
            self.assertIsNone(n['alpha_fw'])
            self.assertIsNone(n['n_required_c'])
            self.assertGreater(n['n_pred'], 0)                     # the policy-free facts are still stated
            self.assertGreater(n['rate_rps'], 0)
        d = AD.design(*world('small'))
        self.assertEqual((d['policy']['alpha_fw'], d['family_wise']['alpha_c'], d['policy']['power']), (None, None, None))

    def test_default_policy_names_the_missing_consistency_entry(self):
        """The ONE test against A's default_policy() (LEAD ruling, round 3): the record is I2-valid and, when refused for the policy,
        it is class POLICY naming a missing F03 entry. No numbers are asserted."""
        r = req('small', policy=sp.default_policy())
        self.assertEqual(AD.i2_problems(r), [])
        if r['refusal'] and r['refusal']['class'] == 'POLICY':
            self.assertIn('minimum_effect.F03.', r['refusal']['numbers']['policy_missing'])

    def test_a_missing_consistency_entry_is_a_policy_refusal(self):
        for w in W.NAMES:
            r = req(w, policy=POLICY_NO_C)
            self.assertEqual(AD.i2_problems(r), [], w)
            self.assertEqual(r['refusal']['class'], 'POLICY', w)
            self.assertEqual(r['refusal']['numbers']['policy_missing'], 'minimum_effect.F03.binomial_fraction_consistency')
            self.assertTrue(r['refusal']['reason'].startswith('the science policy lacks minimum_effect.F03.binomial_fraction'))
            self.assertNotIn('POLICY:', r['refusal']['reason'])            # the interim prefix is retired
            n = r['refusal']['numbers']
            self.assertEqual((n['alpha_fw'], n['power'], n['n_required_c']), (0.05, 0.8, None))
            self.assertIsInstance(n['n_required_e'], int)          # E and R are sized from the policy entry that exists
            self.assertIsInstance(n['n_required_r'], int)
            m = {x['id']: x for x in r['measures']}
            self.assertTrue(m['F03-M-C']['params']['minimum_effect_source'].startswith('MISSING: minimum_effect.F03.binomial'))
        d = AD.design(*world('small'), policy=POLICY_NO_C)
        self.assertEqual(d['policy']['count_assurance'], 0.99)
        self.assertEqual(d['policy']['sources']['count_assurance'], 'science policy f03-test-fixture-policy-no-c count_assurance.level')

    def test_alpha_power_and_effects_follow_the_policy(self):
        tight = restamp(POLICY, alpha=0.02, power=0.9, family_wise=dict(POLICY['family_wise'], alpha=0.02))
        self.assertEqual(derivation.validate_policy(tight), [])
        d0, d1 = AD.design(*variant('long_fault'), policy=POLICY), AD.design(*variant('long_fault'), policy=tight)
        self.assertAlmostEqual(d1['family_wise']['alpha_c'], 0.02 / 3)
        self.assertEqual((d1['policy']['alpha_fw'], d1['policy']['power']), (0.02, 0.9))
        r0, r1 = d0['targets'][0], d1['targets'][0]
        self.assertGreater(r1['n_required']['C'], r0['n_required']['C'])
        me = copy.deepcopy(POLICY['minimum_effect'])
        me['F03']['binomial_fraction_consistency']['value'] = 0.2
        wide = restamp(POLICY, minimum_effect=me)
        r2 = AD.design(*variant('long_fault'), policy=wide)['targets'][0]
        self.assertAlmostEqual(r2['minimum_effect']['C'], 0.2 * P)
        self.assertLess(r2['n_required']['C'], r0['n_required']['C'])
        self.assertAlmostEqual(r0['minimum_effect']['E'], 0.5 * P * (1 - r0['baseline']['p0_upper']['E']))

    def test_invalid_or_misdirected_policy_refuses(self):
        bad = dict(POLICY, alpha=0.5)                              # altered without re-stamping
        r = req('small', policy=bad)
        self.assertEqual(r['refusal']['class'], 'POLICY')
        self.assertIn('the science policy is not a valid I3', r['refusal']['reason'])
        me = copy.deepcopy(POLICY['minimum_effect'])
        me['F03']['binomial_fraction_consistency']['baseline_quantity'] = 'target.p95'
        r = req('small', policy=restamp(POLICY, minimum_effect=me))
        self.assertIn('must be relative to mechanism.nominal_effect.binomial_fraction_consistency', r['refusal']['reason'])
        self.assertEqual(r['refusal']['class'], 'POLICY')
        self.assertEqual(AD.i2_problems(r), [])


class TestSharedWorlds(unittest.TestCase):
    """small / large / unseen under the fixture policy: each a quantified STATISTICAL_POWER refusal. Anti-churn (LEAD rule): no
    number derived from a fixture series is pinned; each is recomputed from the fixture or checked against the record."""

    def test_the_i2_gates(self):
        for w in W.NAMES:
            for pol in (None, POLICY_NO_C, POLICY):
                r = req(w, policy=pol)
                self.assertEqual(AD.i2_problems(r), [], w)
                self.assertEqual(fault.validate(r), [], w)

    def test_refusals_are_quantified(self):
        """Statuses and classes pinned; every number recomputed from the fixture or checked against the record's own parameters."""
        for w in W.NAMES:
            wp, m = W.world_profile(w), W.world_measurement(w)
            front = wp['traffic_plan']['front_door']['service']
            r = req(w, policy=POLICY)
            self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'STATISTICAL_POWER'), w)
            self.assertEqual(r['target_eligibility']['eligible'], [], w)
            n = r['refusal']['numbers']
            d = AD.design(*world(w), policy=POLICY)
            (row,) = [x for x in d['targets'] if x['service'] == n['target']]
            rates = {x['service']: rate_of(wp, m, x['service']) for x in d['targets']}
            self.assertEqual(rates[n['target']], max(rates.values()), w)                  # the busiest target is reported
            self.assertAlmostEqual(n['rate_rps'], rates[n['target']], places=6)
            g = guard_of(wp, m)
            win = wp['durations']['fault_s'] - 2 * g
            self.assertEqual(n['effect_window_s'], win)
            self.assertAlmostEqual(n['n_pred'], rates[n['target']] * win, places=3)
            self.assertEqual(n['error_ppm'], 500000)
            dd = disp_of(series_of(wp, m, n['target'])['requests'])
            self.assertAlmostEqual(row['baseline']['dispersion'], dd, places=12)
            for k in ('E', 'C', 'R'):
                self.assertEqual(row['n_required_raw'][k], row['n_required'][k])      # deff 1 in the shared worlds
                check_mu(self, row['mu_required'][k], row['n_required_raw'][k], dd)
            wins = {'E': win, 'C': win, 'R': wp['durations']['observation_s'] - 2 * g}
            self.assertEqual(n['binding_check'], max('ECR', key=lambda k: (row['mu_required'][k] / wins[k], k)))
            self.assertAlmostEqual(n['mu_required'], row['mu_required'][n['binding_check']], places=3)
            self.assertLess(n['n_pred'], n['mu_required'])                                # INFEASIBLE is consistent
            fr = math.ceil(max(row['mu_required']['C'], row['mu_required']['E']) / rates[n['target']] + 2 * g)
            orq = math.ceil(row['mu_required']['R'] / rates[n['target']] + 2 * g)
            self.assertEqual(n['fault_s_required'], fr)
            du = wp['durations']
            self.assertEqual(n['feasible_with_longer_fault'], du['baseline_s'] + max(fr, du['fault_s']) + max(orq, du['observation_s'])
                             + du['recovery_timeout_s'] <= base.WALL_CLOCK_BOUNDS['episode'])
            tp = wp['traffic_plan']
            head = max(0.0, (_v.INGRESS_CEILING_MILLI_RPS - max(tp['front_door']['plan_milli_rps'])
                             - sum(x['milli_rps'] for x in tp.get('targeted_load') or [])) / 1000.0)
            self.assertAlmostEqual(n['targeted_load_headroom_rps'], head, places=6)
            self.assertEqual(n['feasible_with_targeted_load'],
                             rates[n['target']] + head >= row['mu_required'][n['binding_check']] / wins[n['binding_check']])
            self.assertTrue(r['refusal']['reason'].startswith('INFEASIBLE: the busiest eligible target %s' % n['target']), w)

    def test_n_required_is_the_exact_power_crossing(self):
        """Independent full-sum power of F03-C at the record's n_required (>= policy power) and one below (< policy power)."""
        d = AD.design(*world('small'), policy=POLICY)
        row = [x for x in d['targets'] if x['service'] == d['primary_target']][0]
        n0, a_c = row['n_required']['C'], d['family_wise']['alpha_c']
        self.assertAlmostEqual(a_c, POLICY['family_wise']['alpha'] / 3)
        for n, ok in ((n0, True), (n0 - 1, False)):
            pw, _, _ = c_power(n, P, row['baseline']['p0_upper']['C'], row['minimum_effect']['C'], a_c)
            self.assertEqual(pw >= POLICY['power'], ok, (n, pw))
        for k in ('E', 'R'):
            sc = row['scan'][k]
            self.assertGreaterEqual(sc['power_at_n_required'], POLICY['power'])
            self.assertLess(sc['power_at_n_required_minus_1'], POLICY['power'])

    def test_every_service_is_sized_on_its_own_series(self):
        """I1 rev 1.2: segment.services carries every non-front-door service; each is a sized candidate or excluded with a reason."""
        for w in W.NAMES:
            wp, m = W.world_profile(w), W.world_measurement(w)
            front = wp['traffic_plan']['front_door']['service']
            ex = {e['service']: e['reason'] for e in req(w, policy=POLICY)['target_eligibility']['excluded']}
            self.assertEqual(set(ex), {s['name'] for s in wp['services']}, w)
            d = AD.design(*world(w), policy=POLICY)
            rows = {r['service']: r for r in d['targets']}
            for s in wp['services']:
                if s['kind'] != 'deployment':
                    self.assertIn('F03 requires a deployment', ex[s['name']])
                    continue
                self.assertTrue(ex[s['name']].startswith('INFEASIBLE C'), ex[s['name']])
                want = m['segments'][0]['target'] if s['name'] == front else m['segments'][0]['services'][s['name']]
                self.assertEqual(rows[s['name']]['baseline']['requests'], sum(want['requests']))
            self.assertEqual(rows[front]['series'], 'segment.target')
        self.assertIn('kind statefulset', {e['service']: e['reason'] for e in req('unseen')['target_eligibility']['excluded']}['ledger'])

    def test_deterministic_and_pure(self):
        for w in W.NAMES:
            a, b = req(w, policy=POLICY), req(w, policy=POLICY)
            self.assertEqual(a['content_sha256'], b['content_sha256'], w)
            self.assertTrue(common.verify_stamp(a))
            self.assertEqual(a['produced_at'], W.world_profile(w)['produced_at'])
            self.assertEqual(a['world_profile'], _v.ref(W.world_profile(w)))
            d = AD.design(*world(w), policy=POLICY)
            self.assertEqual(d['content_sha256'], AD.design(*world(w), policy=POLICY)['content_sha256'])
            self.assertIn(d['content_sha256'], a['notes'][0])
            self.assertIn({'schema': POLICY['schema'], 'sha256': POLICY['content_sha256']}, a['derivation']['inputs'])

    def test_i2_content(self):
        r = req('small', policy=POLICY)
        self.assertEqual((r['family'], r['name'], r['actuator']), ('F03', 'SERVICE_ERROR', 'F-ERROR-RATE'))
        self.assertEqual(r['requires'], {'workload_kinds': ['deployment'], 'rbac': [], 'technology': [], 'runtime_control': True})
        self.assertEqual(r['mechanism']['moves'], {'target_non2xx_ratio_delta': 'increase', 'ns_non2xx_ratio_delta': 'increase'})
        mp = r['mechanism']['params']
        self.assertEqual((mp['error_ppm']['value'], mp['error_ppm']['provenance']), (500000, 'DECLARED'))
        self.assertEqual((mp['error_fraction']['value'], mp['coverage']['value']), (0.5, 1.0))   # A's error_fraction rule inputs
        self.assertEqual(mp['scrape_guard_s']['provenance'], 'MEASURED')
        roles = {(s['role'], s['metric']) for s in r['signals']}
        self.assertTrue({('effect', 'target_non2xx_ratio_delta'), ('effect', 'ns_non2xx_ratio_delta'),
                         ('mechanism', 'binomial_fraction_consistency'), ('recovery', 'target_non2xx_ratio_delta'),
                         ('quiescence', 'target_non2xx_ratio_delta')} <= roles)
        self.assertEqual(r['quiescence'], {'queue': False, 'datastore': False, 'rules': None})
        self.assertEqual(r['authority_refs'], [{'path': 'ops/factory/v2/rules/f03_c4v2.py#RULE', 'sha256': f03_c4v2.RULE_SHA256}])


class TestMeasuresAndProvenance(unittest.TestCase):
    def test_measures_are_i10_and_state_the_nominal_effect(self):
        cat = metrics.names()
        for tag, r, _ in all_records():
            if r['status'] == 'REFUSED' and 'measures' not in r:
                self.assertIn(r['refusal']['class'], ('TOPOLOGY', 'TELEMETRY', 'MECHANISM', 'STATISTICAL_POWER', 'POLICY'), tag)
                continue
            ids = [m['id'] for m in r['measures']]
            self.assertEqual(ids, ['F03-M-E', 'F03-M-C', 'F03-M-NS', 'F03-M-R'], tag)
            for m in r['measures']:
                self.assertIn(m['metric'], cat, tag)
                self.assertIsInstance(m['params']['nominal_effect'], float, (tag, m['id']))
                self.assertGreater(m['params']['nominal_effect'], 0, (tag, m['id']))
                self.assertTrue(m['params']['nominal_effect_formula'], (tag, m['id']))
                self.assertEqual(m['params']['injected_error_fraction_provenance'], 'DECLARED')
                self.assertNotIn('V1_REFERENCE', m['params']['injected_error_fraction_source'].split(';')[0].split(' ')[:3])
            for s in r['signals']:
                self.assertIn(s['metric'], cat, tag)

    def test_measure_content(self):
        wp, m, _ = variant('long_fault')
        r = AD.requirements(*variant('long_fault'), policy=POLICY)
        mm = {x['id']: x for x in r['measures']}
        c = mm['F03-M-C']
        self.assertEqual((c['metric'], c['role'], c['window']), ('binomial_fraction_consistency', 'effect', 'effect'))
        cp = c['params']
        self.assertEqual((cp['two_sided'], cp['governing'], cp['rejection_means'], cp['rule_sha256'], cp['rule_version']),
                         (True, True, 'FAIL', f03_c4v2.RULE_SHA256, 2))
        t = series_of(wp, m, 'svc-000')
        n0, k0 = sum(t['requests']), sum(t['errors'])
        p0 = (k0 + 0.5) / (n0 + 1)                                 # Jeffreys point, recomputed from the fixture series
        self.assertAlmostEqual(cp['nominal_effect'], P + (1 - P) * p0, places=9)   # I10 1.5: expected fraction p + (1 - p) p0
        self.assertLessEqual(cp['null_lo'], cp['nominal_effect'])
        self.assertLessEqual(cp['nominal_effect'], cp['null_hi'])
        self.assertIn('p + (1 - p) * p0', metrics.CATALOGUE['binomial_fraction_consistency']['aggregation'])
        self.assertEqual(k0, 0)                                    # a clean baseline: p0_L = 0, Delta_C = 0.1 x p (policy x mechanism)
        self.assertEqual((cp['null_lo'], cp['baseline_non2xx_lower'], cp['minimum_effect']), (0.5, 0.0, 0.1 * P))
        d = AD.design(*variant('long_fault'), policy=POLICY)
        self.assertEqual(cp['n_required'], d['targets'][0]['n_required']['C'])
        self.assertAlmostEqual(cp['alpha_c'], 0.05 / 3)
        self.assertAlmostEqual(cp['tail_level'], 0.05 / 12)
        self.assertEqual((cp['v1_reference_tolerance'], cp['v1_reference_governing']), (0.05, False))
        ns = mm['F03-M-NS']
        self.assertEqual((ns['metric'], ns['direction']), ('ns_non2xx_ratio_delta', 'increase'))
        share = n0 / sum(seg(m)['namespace']['requests'])          # the namespace = the HTTP-serving services (fixture)
        self.assertAlmostEqual(ns['params']['target_namespace_share'], share, places=9)
        self.assertAlmostEqual(ns['params']['nominal_effect'], share * P * (1 - p0), places=8)
        self.assertTrue(ns['params']['minimum_effect_source'].startswith('MISSING'))
        self.assertIn('F03', metrics.CATALOGUE['ns_non2xx_ratio_delta']['families'])   # I10 1.5
        self.assertAlmostEqual(mm['F03-M-E']['params']['nominal_effect'], P * (1 - p0), places=8)
        self.assertEqual((mm['F03-M-R']['role'], mm['F03-M-R']['direction'], mm['F03-M-R']['window']), ('recovery', 'decrease', 'recovery'))

    def test_no_mde_feeding_parameter_is_v1_reference_and_all_are_dated(self):
        for tag, r, meas in all_records():
            sealed = _v.ts_epoch(meas['stage']['sealed_at'])
            for k, p in r['mechanism']['params'].items():
                self.assertNotEqual(p['provenance'], 'V1_REFERENCE', (tag, k))
                self.assertIn('at', p, (tag, k))
                self.assertLessEqual(_v.ts_epoch(p['at']), sealed, (tag, k))   # r3 fixtures: profile < segment < seal
                if p['provenance'] == 'MEASURED':
                    self.assertTrue(p.get('evidence_id'), (tag, k))
                    self.assertLessEqual(_v.ts_epoch(p['at']), sealed, (tag, k))
                if k in ('error_ppm', 'error_fraction', 'coverage'):
                    self.assertEqual(p['provenance'], 'DECLARED', (tag, k))
                    self.assertLessEqual(_v.ts_epoch(p['at']), sealed, (tag, k))
        d = AD.design(*variant('long_fault'), policy=POLICY)
        self.assertEqual(d['mechanism']['v1_phi_hat_sensitivity']['provenance'], 'V1_REFERENCE')   # a label, feeds nothing
        self.assertEqual((d['v1_reference']['provenance'], d['v1_reference']['governing']), ('V1_REFERENCE', False))

    def test_safety_screens_and_contract_bounds(self):
        wp, m, _ = variant('long_fault')
        r = AD.requirements(*variant('long_fault'), policy=POLICY)
        sc = {x['id']: x for x in r['safety_screens']}
        self.assertEqual((sc['F03-S-HOLD']['class'], sc['F03-S-HOLD']['enforced_at']), ('AUTHORIZATION', 'LIVE_GATE'))
        self.assertIn(f03_c4v2.RULE_SHA256, sc['F03-S-REBLOCK']['ref'])
        row = AD.design(*variant('long_fault'), policy=POLICY)['targets'][0]
        g, rate = guard_of(wp, m), rate_of(wp, m, 'svc-000')
        mu = row['mu_required']
        cb = r['contract_bounds']
        self.assertEqual(cb['f03.svc_000.fault_s']['lo'], math.ceil(max(mu['C'], mu['E']) / rate + 2 * g))
        self.assertEqual(cb['f03.svc_000.observation_s']['lo'], math.ceil(mu['R'] / rate + 2 * g))
        bk = row['binding_check']
        win = {'E': wp['durations']['fault_s'] - 2 * g, 'C': wp['durations']['fault_s'] - 2 * g, 'R': wp['durations']['observation_s'] - 2 * g}
        self.assertAlmostEqual(cb['f03.svc_000.target_rps']['lo'], mu[bk] / win[bk], places=6)
        self.assertLessEqual(cb['f03.svc_000.fault_s']['lo'], wp['durations']['fault_s'])   # REQUIREMENTS: the declared fault suffices
        self.assertEqual({b['class'] for b in cb.values()}, {'STATISTICAL_POWER'})
        self.assertEqual(r['effect_window_s'], wp['durations']['fault_s'] - 2 * g)
        self.assertNotIn('contract_bounds', req('small', policy=POLICY))

class TestVariants(unittest.TestCase):
    def test_long_fault_is_requirements(self):
        r = vreq('long_fault', policy=POLICY)
        self.assertEqual((r['status'], r['refusal']), ('REQUIREMENTS', None))
        self.assertEqual((AD.i2_problems(r), fault.validate(r)), ([], []))
        self.assertEqual([e['service'] for e in r['target_eligibility']['eligible']][0], 'svc-000')
        self.assertIn({'service': 'svc-001', 'slot': None, 'kind': 'service'}, r['target_eligibility']['eligible'])
        self.assertEqual(r['holds'][0]['enforced_at'], 'AUTHORIZATION')   # the hold never refuses planning
        wp, m, _ = variant('long_fault')
        d = AD.design(*variant('long_fault'), policy=POLICY)
        self.assertEqual(d['primary_target'], 'svc-000')
        row = d['targets'][0]
        win = wp['durations']['fault_s'] - 2 * guard_of(wp, m)
        self.assertAlmostEqual(row['n_pred']['C'], rate_of(wp, m, 'svc-000') * win, places=6)
        self.assertEqual(row['sufficient'], {'E': True, 'C': True, 'R': True})
        for k in ('E', 'C', 'R'):
            self.assertGreaterEqual(row['n_pred'][k], row['mu_required'][k], k)
            self.assertGreaterEqual(row['mu_required'][k], row['n_required'][k], k)
        reg = row['c_region_at_n_pred']
        n, a4 = reg['n'], d['family_wise']['alpha_c'] / 4
        self.assertEqual(n, int(math.floor(row['n_pred']['C'])))
        p_hi = P + (1 - P) * row['baseline']['p0_upper']['C']
        self.assertLessEqual(full_cdf(reg['c_lo'], n, P), a4)           # the exact extremes, recomputed by full sums
        self.assertGreater(full_cdf(reg['c_lo'] + 1, n, P), a4)
        self.assertLessEqual(1 - full_cdf(reg['c_hi'] - 1, n, p_hi), a4)
        self.assertGreater(1 - full_cdf(reg['c_hi'] - 2, n, p_hi), a4)
        self.assertLessEqual(reg['sup_type1'], d['family_wise']['alpha_c'] / 2)
        self.assertGreaterEqual(reg['power'], POLICY['power'])
        self.assertEqual(vreq('long_fault')['refusal']['class'], 'POLICY')   # same world, no policy: refused (iface 1.4 class)

    def test_runtime_control_off_excludes_the_target(self):
        r = vreq('runtime_off', policy=POLICY)
        self.assertEqual(r['status'], 'REQUIREMENTS')
        self.assertEqual([e['service'] for e in r['target_eligibility']['eligible']], ['svc-001'])
        ex = {e['service']: e['reason'] for e in r['target_eligibility']['excluded']}
        self.assertTrue(ex['svc-000'].startswith('runtime_control false'))
        self.assertEqual(r['measures'][0]['params']['series'], 'segment.services.svc-001')

    def test_missing_service_series_is_a_telemetry_exclusion(self):
        wp, m, ov = (copy.deepcopy(x) for x in variant('long_fault'))
        m['segments'][0]['services'].pop('svc-001')
        m.pop('content_sha256')
        r = AD.requirements(wp, common.stamp(m), ov, policy=POLICY)
        ex = {e['service']: e['reason'] for e in r['target_eligibility']['excluded']}
        self.assertTrue(ex['svc-001'].startswith('TELEMETRY: segment fixture-small/healthy has no request / error series'))
        self.assertEqual([e['service'] for e in r['target_eligibility']['eligible']], ['svc-000'])

    def test_baseline_errors_enter_the_composite_null(self):
        dn, dc = AD.design(*variant('noisy_baseline'), policy=POLICY), AD.design(*variant('long_fault'), policy=POLICY)
        noisy, clean = dn['targets'][0], dc['targets'][0]
        self.assertEqual(noisy['baseline']['errors'], 45)
        self.assertGreater(noisy['baseline']['p0_upper']['C'], 0.1)
        self.assertGreater(noisy['n_required']['R'], clean['n_required']['R'])
        # an exact injector over a 10 % baseline realises pi = p + (1 - p) p0 = 0.55: C accepts it there, and rejects it on a clean target
        self.assertEqual(f03.judge(dn, 'svc-000', 940, 1710, 18, 270)['F03-C']['status'], 'PASS')
        self.assertEqual(f03.judge(dc, 'svc-000', 940, 1710, 0, 270)['F03-C']['status'], 'FAIL')

    def test_measured_design_effect_widens_the_baseline_bounds(self):
        wp, m, _ = variant('overdispersed_baseline')
        do, dn = AD.design(*variant('overdispersed_baseline'), policy=POLICY), AD.design(*variant('noisy_baseline'), policy=POLICY)
        o, n = do['targets'][0], dn['targets'][0]
        t = series_of(wp, m, 'svc-000')
        n0, k0 = sum(t['requests']), sum(t['errors'])
        self.assertEqual(o['baseline']['design_effect'], 4.0)              # the variant's declared edit
        self.assertEqual((o['baseline']['n_effective'], o['baseline']['k_effective']), (n0 // 4, -(-k0 // 4)))
        self.assertEqual((n['baseline']['design_effect'], n['baseline']['n_effective']), (1.0, n0))
        for k in ('E', 'C'):
            self.assertGreater(o['baseline']['p0_upper'][k], n['baseline']['p0_upper'][k], k)
        for k in ('C', 'R'):                                        # the lower bounds widen downwards
            self.assertLess(o['baseline']['p0_lower'][k], n['baseline']['p0_lower'][k], k)
        self.assertEqual((o['baseline']['n_effective_lower'], o['baseline']['k_effective_lower']), (-(-n0 // 4), k0 // 4))
        for k in ('E', 'C', 'R'):                                   # the raw window must hold n_required x deff attempts
            self.assertEqual(o['n_required_raw'][k], math.ceil(o['n_required'][k] * 4.0))
        self.assertEqual(do['baseline_design_effect']['front_door']['provenance'], 'MEASURED')
        self.assertEqual(do['targets'][1]['baseline']['design_effect'], 1.0)       # segment.services: no measured deff

    def test_measured_dispersion_widens_the_margin(self):
        (wb, mb, _), (wc, mc, _) = variant('bursty'), variant('long_fault')
        db, dc = AD.design(*variant('bursty'), policy=POLICY), AD.design(*variant('long_fault'), policy=POLICY)
        b, c = db['targets'][0], dc['targets'][0]
        self.assertAlmostEqual(b['baseline']['dispersion'], disp_of(series_of(wb, mb, 'svc-000')['requests']), places=12)
        self.assertAlmostEqual(c['baseline']['dispersion'], disp_of(series_of(wc, mc, 'svc-000')['requests']), places=12)
        self.assertGreater(b['baseline']['dispersion'], c['baseline']['dispersion'])
        self.assertEqual(b['n_required'], c['n_required'])         # same counts, same sizing
        self.assertGreater(b['mu_required']['C'], c['mu_required']['C'])   # a larger margin (monotone in D)
        check_mu(self, b['mu_required']['C'], b['n_required_raw']['C'], b['baseline']['dispersion'])
        self.assertFalse(b['sufficient']['C'])                     # the bursty front door drops out; svc-001 stays eligible
        self.assertIn('svc-001', [e['service'] for e in vreq('bursty', policy=POLICY)['target_eligibility']['eligible']])
        self.assertNotIn('svc-000', [e['service'] for e in vreq('bursty', policy=POLICY)['target_eligibility']['eligible']])

    def test_low_traffic_refusal_is_quantified(self):
        r = vreq('trickle', policy=POLICY)
        self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'STATISTICAL_POWER'))
        self.assertEqual((AD.i2_problems(r), fault.validate(r)), ([], []))
        n = r['refusal']['numbers']
        wp, m, _ = variant('trickle')
        self.assertEqual(n['target'], 'gateway')
        self.assertAlmostEqual(n['rate_rps'], rate_of(wp, m, 'gateway'), places=6)
        self.assertAlmostEqual(n['n_pred'], rate_of(wp, m, 'gateway') * (wp['durations']['fault_s'] - 2 * guard_of(wp, m)), places=3)
        self.assertIsInstance(n['n_required_c'], int)
        self.assertLess(n['n_pred'], n['n_required_c'])
        self.assertIsNone(n['n_required_e'])                 # 15 baseline requests: p0_U is not below p0 + delta_E
        self.assertIn('E:', r['refusal']['reason'])
        self.assertEqual((n['feasible_with_targeted_load'], n['feasible_with_longer_fault']), (False, False))
        json.dumps(r, allow_nan=False)                       # no inf / nan in a record

    def test_topology_telemetry_mechanism_refusals(self):
        for name, cls in (('no_target', 'TOPOLOGY'), ('no_metrics', 'TELEMETRY'), ('closed_loop', 'MECHANISM')):
            r = vreq(name, policy=POLICY)
            self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', cls), name)
            self.assertEqual(r['target_eligibility']['eligible'], [], name)
            self.assertEqual(AD.i2_problems(r), [], name)
        r = AD.requirements(W.world_profile('small'), policy=POLICY)       # no measurement
        self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'TELEMETRY'))
        self.assertIn('no I1 world-measurement', r['refusal']['reason'])
        self.assertEqual(AD.i2_problems(r), [])
        r = AD.requirements(W.world_profile('small'), W.world_measurement('large'), policy=POLICY)   # another world's measurement
        self.assertEqual(r['refusal']['class'], 'TELEMETRY')
        self.assertIn('not this one', r['refusal']['reason'])

    def test_the_injected_fraction_is_a_dated_actuator_parameter(self):
        for ppm in (0, 1000000, 0.5, True, 800000):
            r = req('small', policy=POLICY, error_ppm=ppm)
            self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'MECHANISM'), ppm)
        self.assertEqual(req('small', policy=POLICY, error_ppm=500000)['content_sha256'], req('small', policy=POLICY)['content_sha256'])
        decl = {'value': 800000, 'provenance': 'DECLARED', 'source': 'experiment plan (declared before the Gate-A run)',
                'at': '2026-11-03T20:00:00Z'}
        d = AD.design(*variant('long_fault'), policy=POLICY, error_ppm=decl)
        self.assertEqual((d['mechanism']['p'], d['targets'][0]['minimum_effect']['C']), (0.8, 0.08000000000000002))
        d5 = AD.design(*variant('long_fault'), policy=POLICY)
        self.assertLess(d['targets'][0]['n_required']['C'], d5['targets'][0]['n_required']['C'])  # Var p (1 - p) falls, Delta_C grows
        self.assertEqual(d['mechanism']['error_ppm'], decl)
        for bad in (dict(decl, provenance='V1_REFERENCE'), dict(decl, provenance='MEASURED'), dict(decl, at='2026-11-04T01:00:00Z'),
                    dict(decl, at='yesterday')):
            r = req('small', policy=POLICY, error_ppm=bad)
            self.assertEqual(r['refusal']['class'], 'MECHANISM', bad)
        self.assertEqual(f03.ERROR_PPM['provenance'], 'DECLARED')
        self.assertIn('env.go liveDefaults', f03.ERROR_PPM['source'])


class TestEveryRefusalIsQuantified(unittest.TestCase):
    """base.requirements rule: a refusal carries its numbers. Every F03 refusal path (design inputs and verdicts) is driven here."""

    def assertQuantified(self, r, cls, tag):
        self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', cls), tag)
        self.assertTrue(r['refusal']['numbers'], '%s: an unquantified refusal %r' % (tag, r['refusal']))
        self.assertEqual(AD.i2_problems(r), [], tag)
        json.dumps(r, allow_nan=False)

    @staticmethod
    def _edit(name, profile=None, measurement=None):
        wp, m, ov = (copy.deepcopy(x) for x in world(name))
        if profile:
            profile(wp)
            wp.pop('content_sha256')
            wp = common.stamp(wp)
            m['world_profile'] = _v.ref(wp)
        if measurement:
            measurement(m)
        m.pop('content_sha256', None)
        return wp, common.stamp(m), ov

    def test_no_measurement_names_the_absent_series(self):
        for w in W.NAMES:
            wp = W.world_profile(w)
            r = AD.requirements(wp, None, None, policy=POLICY)
            self.assertQuantified(r, 'TELEMETRY', w)
            n = r['refusal']['numbers']
            self.assertEqual((n['measurements_required'], n['measurements_present']), (1, 0), w)
            self.assertEqual((n['target_requests_required_min'], n['target_requests_present']), (1, 0), w)
            self.assertIn('segment.target.requests', n['series_missing'])
            self.assertEqual(n['front_door'], wp['traffic_plan']['front_door']['service'])
            self.assertEqual(n['candidate_targets_by_topology'],
                             sum(1 for s in wp['services'] if s['kind'] == 'deployment' and s['role'] in ('front_door', 'service')))
            self.assertEqual(n['front_door_plan_rps'], max(wp['traffic_plan']['front_door']['plan_milli_rps']) / 1000.0)
            self.assertEqual(n['fault_s_declared'], wp['durations']['fault_s'])
            self.assertQuantified(AD.requirements(wp), 'TELEMETRY', w + ' (no policy, no measurement)')

    def test_design_input_refusals(self):
        def seg0(m):
            return m['segments'][0]
        cases = [
            ('not a measurement', W.world_profile('small'), {'schema': 'x'}, 'TELEMETRY'),
            ('another world', W.world_profile('small'), W.world_measurement('large'), 'TELEMETRY'),
            ('no segment', *self._edit('small', measurement=lambda m: m.update(segments=[]))[:2], 'TELEMETRY'),
            ('unequal series', *self._edit('small', measurement=lambda m: seg0(m)['target'].update(errors=[0]))[:2], 'TELEMETRY'),
            ('negative count', *self._edit('small', measurement=lambda m: seg0(m)['target']['requests'].__setitem__(0, -1))[:2], 'TELEMETRY'),
            ('errors above requests', *self._edit('small', measurement=lambda m: seg0(m)['target']['errors'].__setitem__(
                0, seg0(m)['target']['requests'][0] + 1))[:2], 'TELEMETRY'),
            ('bad service series', *self._edit('small', measurement=lambda m: seg0(m)['services']['svc-001'].update(requests=[]))[:2],
             'TELEMETRY'),
            ('no fault_s', *self._edit('small', profile=lambda wp: wp['durations'].update(fault_s=0))[:2], 'TELEMETRY'),
            ('no seal', *self._edit('small', measurement=lambda m: m['stage'].pop('sealed_at'))[:2], 'TELEMETRY'),
            ('segment after seal', *self._edit('small', measurement=lambda m: m['stage'].update(sealed_at='2026-11-03T23:51:00Z'))[:2],
             'TELEMETRY')]
        for tag, wp, m, cls in cases:
            self.assertQuantified(AD.requirements(wp, m, None, policy=POLICY), cls, tag)
        r = AD.requirements(*cases[-1][1:3], None, policy=POLICY)
        self.assertEqual(r['refusal']['numbers']['segment_end_after_seal_s'], 240.0)    # 23:55 end vs the edited 23:51 seal
        r = AD.requirements(*cases[2][1:3], None, policy=POLICY)
        self.assertEqual((r['refusal']['numbers']['pre_injection_segments_required'], r['refusal']['numbers']['pre_injection_segments_present']),
                         (1, 0))

    def test_policy_and_mechanism_refusals(self):
        me = copy.deepcopy(POLICY['minimum_effect'])
        me['F03']['binomial_fraction_consistency']['baseline_quantity'] = 'target.p95'
        for tag, pol in (('invalid policy', dict(POLICY, alpha=0.5)), ('misdirected entry', restamp(POLICY, minimum_effect=me)),
                         ('no policy', None), ('no consistency entry', POLICY_NO_C)):
            self.assertQuantified(req('small', policy=pol), 'POLICY', tag)
        decl = {'value': 800000, 'provenance': 'DECLARED', 'source': 'plan', 'at': '2026-11-03T20:00:00Z'}
        for ppm in (0, 1000000, 0.5, True, 800000, dict(decl, provenance='V1_REFERENCE'), dict(decl, at='2026-11-04T01:00:00Z'),
                    dict(decl, at='yesterday'), dict(decl, value=0)):
            self.assertQuantified(req('small', policy=POLICY, error_ppm=ppm), 'MECHANISM', repr(ppm))
        n = req('small', policy=POLICY, error_ppm=dict(decl, value=0))['refusal']['numbers']
        self.assertEqual((n['error_ppm_present'], n['error_ppm_min'], n['error_ppm_max_exclusive']), (0, 1, 1000000))

    def test_verdict_refusals(self):
        for name, cls in (('no_target', 'TOPOLOGY'), ('no_metrics', 'TELEMETRY'), ('closed_loop', 'MECHANISM'),
                          ('trickle', 'STATISTICAL_POWER')):
            self.assertQuantified(vreq(name, policy=POLICY), cls, name)
        for w in W.NAMES:
            self.assertQuantified(req(w, policy=POLICY), 'STATISTICAL_POWER', w)


class TestRecoveryTypeIAndDesignEffect(unittest.TestCase):
    """REVIEW-GEN-C-ea36232 MAJOR-1 (F03-R anti-conservative) and MINOR-2 (F03-E ignored the design effect)."""
    GRID = [(p0, n0, npost) for p0 in (0.002, 0.01, 0.03) for n0, npost in ((450, 300), (450, 2000), (5000, 2000))]  # the reviewer's

    @staticmethod
    def _pmf(x, n, q):
        return math.exp(math.lgamma(n + 1) - math.lgamma(x + 1) - math.lgamma(n - x + 1) + x * math.log(q) + (n - x) * math.log1p(-q))

    def _type1(self, p0, n0, npost, boundary):
        """Exact P(false 'recovered') at the TRUE boundary b(p0) = p0 + v p (1 - p0): summed over k0 ~ Bin(n0, p0) (no MC error)."""
        ent = POLICY['minimum_effect']['F03']['target_non2xx_ratio_delta']
        a = POLICY['family_wise']['alpha'] * 2 / 3 / 2            # the Holm floor of {E, R}
        bt = p0 + ent['value'] * P * (1 - p0)
        sd = math.sqrt(n0 * p0 * (1 - p0))
        t = 0.0
        for k0 in range(max(0, int(n0 * p0 - 10 * sd - 20)), min(n0, int(n0 * p0 + 10 * sd + 20)) + 1):
            c = f03.c_lower(npost, f03._clip(boundary(k0, n0, ent, a)), a / 2)
            t += self._pmf(k0, n0, p0) * f03.cdf(c, npost, bt)
        return t, a

    def test_false_recovered_rate_is_at_most_nominal(self):
        for p0, n0, npost in self.GRID:
            t, a = self._type1(p0, n0, npost, lambda k0, n0, ent, a: f03.r_boundary(k0, n0, P, ent, a)[0])
            self.assertLessEqual(t, a / 2, (p0, n0, npost, t))       # below the window level, hence below the check level a

    def test_the_grid_detects_the_old_rule(self):
        """The superseded boundary p0_U + delta_R(p0_U) is anti-conservative on the same grid (the test bites)."""
        def old(k0, n0, ent, a):
            u = f03.cp_upper(k0, n0, a / 2)
            return u + ent['value'] * P * (1 - u)
        worst = max(self._type1(p0, n0, npost, old)[0] for p0, n0, npost in self.GRID)
        self.assertGreater(worst, self._type1(0.002, 450, 300, old)[1])

    def test_r_is_tested_against_the_lower_bound(self):
        d = AD.design(*variant('noisy_baseline'), policy=POLICY)
        row = d['targets'][0]
        b = row['baseline']
        self.assertLess(b['p0_lower']['R'], (b['errors'] + 0.5) / (b['requests'] + 1))
        bnd, p0l, dr = f03.r_boundary(b['errors'], b['requests'], P, POLICY['minimum_effect']['F03']['target_non2xx_ratio_delta'],
                                      d['family_wise']['planning_alpha_e_r'])
        self.assertEqual((p0l, dr), (b['p0_lower']['R'], row['minimum_effect']['R']))
        mr = {x['id']: x for x in AD.requirements(*variant('noisy_baseline'), policy=POLICY)['measures']}['F03-M-R']['params']
        self.assertAlmostEqual(mr['test_boundary'], bnd, places=9)
        self.assertEqual(mr['baseline_bound_direction'], 'lower (conservative for PASS on rejection)')
        self.assertNotIn('baseline_non2xx_upper', mr)
        j = f03.judge(d, 'svc-000', 940, 1710, 18, 270)['F03-R']
        self.assertAlmostEqual(j['p_value'], f03.cdf(18, 270, bnd), places=12)

    def test_window_tests_use_the_directional_effective_counts(self):
        d = AD.design(*variant('overdispersed_baseline'), policy=POLICY)
        b = d['targets'][0]['baseline']
        infl = b['design_effect']
        k, n, kp, npost = 1001, 1710, 37, 271
        j = f03.judge(d, 'svc-000', k, n, kp, npost)
        ec = metrics.effective_counts('binomial_upper', infl, k_w=k, n_w=n, k_b=b['errors'], n_b=b['requests'])
        self.assertEqual((j['F03-E']['k_eff'], j['F03-E']['n_eff']), (ec['k_w'], ec['n_w']))
        self.assertEqual((ec['k_w'], ec['n_w']), (k // 4, -(-n // 4)))                    # k floor, n ceil
        self.assertEqual((b['k_effective'], b['n_effective']), (ec['k_b'], ec['n_b']))     # baseline k ceil, n floor
        self.assertGreaterEqual(j['F03-E']['p_value'], f03.sf(k, n, b['p0_upper']['E']))    # deflation never makes E easier to PASS
        self.assertEqual((j['F03-R']['k_eff'], j['F03-R']['n_eff']), (-(-kp // 4), npost // 4))   # R: k ceil, n floor
        tc = metrics.effective_counts('binomial_two_sided', infl, k_w=k, n_w=n)
        self.assertEqual((j['F03-C']['k_eff'], j['F03-C']['n_eff']), (tc['k_w'], tc['n_w']))
        clean = f03.judge(AD.design(*variant('long_fault'), policy=POLICY), 'svc-000', k, n, kp, npost)
        self.assertEqual((clean['F03-E']['k_eff'], clean['F03-E']['n_eff']), (k, n))          # deff 1: the raw counts


class TestBinomialArithmetic(unittest.TestCase):
    def test_truncated_tails_match_the_full_sum(self):
        for n, p, c in ((564, 0.5, 250), (1245, 0.5046, 660), (200, 0.01, 4), (60, 0.3, 30)):
            self.assertAlmostEqual(f03.cdf(c, n, p), full_cdf(c, n, p), places=10)     # truncation < 1e-12, recurrence rounding ~1e-12
            self.assertAlmostEqual(f03.sf(c, n, p), 1 - full_cdf(c - 1, n, p), places=10)

    def test_critical_values_are_the_exact_extremes(self):
        for n, p, a in ((564, 0.5, 0.004), (1710, 0.505, 0.004), (77, 0.06, 0.008)):
            lo, hi = f03.c_lower(n, p, a), f03.c_upper(n, p, a)
            self.assertLessEqual(f03.cdf(lo, n, p), a)
            self.assertGreater(f03.cdf(lo + 1, n, p), a)
            self.assertLessEqual(f03.sf(hi, n, p), a)
            self.assertGreater(f03.sf(hi - 1, n, p), a)

    def test_clopper_pearson_and_arrival_margin(self):
        self.assertAlmostEqual(f03.cp_upper(0, 450, 0.01), 1 - 0.01 ** (1 / 450), places=15)
        u = f03.cp_upper(45, 450, 0.004)
        self.assertAlmostEqual(f03.cdf(45, 450, u), 0.004, places=9)
        mu = f03.mu_required(1245, 0.01)
        self.assertGreaterEqual(f03.pois_sf(1245, mu), 0.99)
        self.assertLess(f03.pois_sf(1245, mu - 0.01), 0.99)
        self.assertEqual(f03.mu_required_d(1245, 0.01, 0.4), mu)
        md = f03.mu_required_d(1245, 0.05, 4.0)
        self.assertAlmostEqual(md - 1.6448536269514722 * math.sqrt(4.0 * md), 1245, places=6)

    def test_type1_never_exceeds_the_share_and_power_holds_from_n_required(self):
        a_c, a_pl = 0.05 / 3, 0.05 / 3
        p0u = f03.cp_upper(0, 450, a_c / 2)
        for n in (100, 564, 1245, 2000, 5000):
            self.assertLessEqual(f03.check_c(n, P, p0u, 0.05, a_c)[2], a_c / 2)   # the test half; the bound spends the other half
        sc = f03.n_required('C', P, p0u, 0.5 / 451, 0.05, a_c, 0.8)
        n0 = sc['n_required']
        self.assertEqual(n0, 1245)
        self.assertLess(sc['power_at_n_required_minus_1'], 0.8)
        for n in range(n0, sc['n_scan_hi'] + 1):
            self.assertGreaterEqual(f03.check_c(n, P, p0u, 0.05, a_c)[3], 0.8, n)
        e0u = f03.cp_upper(0, 450, a_pl / 2)
        for n in (16, 50, 300):
            self.assertLessEqual(f03.check_e(n, e0u, 0.5 / 451, 0.25, a_pl)[1], a_pl / 2)
            self.assertLessEqual(f03.check_r(n, e0u, 0.5 / 451, 0.05, a_pl)[1], a_pl / 2)
        self.assertIsNone(f03.n_required('E', P, 0.3, 0.03, 0.25, a_pl, 0.8)['n_required'])  # alternative inside the baseline bound

    def test_the_band_is_derived_not_inherited(self):
        """The derived acceptance region is wider than +-0.05 at n = 564 and narrower at large n, at a fixed share; the V1 band's
        false-fail rate moves with n instead (V1_REFERENCE)."""
        a_c = 0.05 / 3
        p0u = f03.cp_upper(0, 450, a_c / 2)
        half = {}
        for n in (564, 5000):
            lo, hi, t1, _ = f03.check_c(n, P, p0u, 0.05, a_c)
            half[n] = (P - (lo + 1) / n, (hi - 1) / n - P)
            self.assertLessEqual(t1, a_c / 2)
        self.assertGreater(min(half[564]), 0.05)
        self.assertLess(max(half[5000]), 0.05)
        self.assertAlmostEqual(f03_c4v2.alpha(564, P), 0.0163, places=4)          # dossier: lr-d3-p23 alpha(n) 1.63 %
        self.assertAlmostEqual(f03_c4v2.alpha(1415, P), 0.0002, places=4)         # lr-d2-p17 0.02 %
        d = AD.design(*world('small'), policy=POLICY)
        self.assertEqual(d['v1_reference']['dossier_floor_n_min'], 710)
        self.assertEqual((d['v1_reference']['governing'], d['v1_reference']['provenance']), (False, 'V1_REFERENCE'))


class TestTypeIAllocationJudgeAndRule(unittest.TestCase):
    def test_allocation_statement(self):
        d = AD.design(*world('small'), policy=POLICY)
        fw = d['family_wise']
        self.assertAlmostEqual(fw['alpha_c'] + fw['alpha_er'], fw['alpha_fw'])
        self.assertEqual((fw['m'], fw['alpha_fw']), (3, POLICY['family_wise']['alpha']))
        self.assertIn('Not a per-check or per-episode 5 % claim', fw['controlled'])
        self.assertIn('up to alpha_fw', fw['plain_holm_note'])
        self.assertEqual([c['id'] for c in d['checks']], ['F03-E', 'F03-C', 'F03-R'])
        self.assertEqual([c['rejection_means'] for c in d['checks']], ['PASS', 'FAIL', 'PASS'])
        for c in d['checks']:
            self.assertTrue(c['h0'] and c['h1'] and c['meaning'] and c['test'])
        self.assertEqual(d['policy']['ref']['policy_id'], 'f03-test-fixture-policy')

    def test_judge_outcomes(self):
        d = AD.design(*variant('long_fault'), policy=POLICY)
        ok = f03.judge(d, 'svc-000', 855, 1710, 0, 270)
        self.assertEqual({k: v['status'] for k, v in ok.items()}, {'F03-E': 'PASS', 'F03-C': 'PASS', 'F03-R': 'PASS'})
        self.assertEqual(f03.judge(d, 'svc-000', 1000, 1710, 0, 270)['F03-C']['status'], 'FAIL')
        self.assertEqual(f03.judge(d, 'svc-000', 855, 1710, 135, 270)['F03-R']['status'], 'FAIL')   # 0.5 after the clear
        v1 = f03.judge(d, 'svc-000', 312, 564, 0, 270)     # the V1 lr-d3-p23 counts: below n_required, not rejected -> INCONCLUSIVE
        self.assertEqual(v1['F03-C']['status'], 'INCONCLUSIVE')
        self.assertLess(v1['F03-C']['power_at_n'], 0.8)
        self.assertEqual(f03.judge(d, 'svc-000', 400, 564, 0, 270)['F03-C']['status'], 'FAIL')     # a rejection is valid at any n
        dd = AD.design(*variant('long_fault'), policy=POLICY_NO_C)             # C unsized: never PASS, a rejection still FAILs
        self.assertEqual(f03.judge(dd, 'svc-000', 855, 1710, 0, 270)['F03-C']['status'], 'INCONCLUSIVE')
        self.assertEqual(f03.judge(dd, 'svc-000', 1000, 1710, 0, 270)['F03-C']['status'], 'FAIL')
        with self.assertRaises(ValueError):
            f03.judge(AD.design(*variant('long_fault')), 'svc-000', 855, 1710, 0, 270)

    def test_aligned_to_rule_version_2(self):
        self.assertEqual((f03.RULE_SHA256, f03.RULE_VERSION, f03.RULE_ID),
                         (f03_c4v2.RULE_SHA256, f03_c4v2.RULE['version'], f03_c4v2.RULE_ID))
        self.assertEqual(f03.RULE_SHA256, 'ffc49d7bc220cc515d10fe6502ed521c8a4c7eecde7afda8fe06e0d71b03dd8a')
        d = AD.design(*variant('long_fault'), policy=POLICY)
        self.assertEqual(d['rule'], {'rule_id': 'F03-C4-V2', 'version': 2, 'rule_sha256': f03_c4v2.RULE_SHA256, 'governing_check': 'F03-C'})
        for k, n in ((855, 1710), (1000, 1710), (312, 564), (1080, 2000)):
            self.assertEqual(f03_c4v2.judge_c(d, 'svc-000', k, n)['status'], f03.judge(d, 'svc-000', k, n, 0, 270)['F03-C']['status'])
        self.assertEqual(f03_c4v2.judge_c(d, 'svc-000', 1080, 2000)['status'], 'FAIL')   # inside +-0.05, outside the derived band
        self.assertEqual(f03_c4v2.screen_power({'design': d, 'service': 'svc-000'}, P)['verdict'], 'PASS')
        small = AD.design(*world('small'), policy=POLICY)
        self.assertEqual(f03_c4v2.screen_power({'design': small, 'service': 'svc-000'}, P)['verdict'], 'CANNOT_MEET')
        unsized = AD.design(*variant('long_fault'), policy=POLICY_NO_C)
        self.assertEqual(f03_c4v2.screen_power({'design': unsized, 'service': 'svc-000'}, P)['verdict'], 'CANNOT_MEET')


class TestHoldRemediationAdapter(unittest.TestCase):
    def test_hold_is_enforced_at_authorization(self):
        self.assertEqual([(h['id'], h['kind']) for h in AD.holds], [('F03-C4-V2-U123', 'operator_hold')])
        self.assertEqual(AD.holds[0]['record'], os.path.join(f03_c4v2.lift.V2_APPROVED, 'LIFT-F03-C4-V2.json'))
        why = AD.hold_problems({})
        self.assertEqual(len(why), 1)
        self.assertTrue(why[0].startswith('AUTHORIZATION_REQUIRED: F03 hold F03-C4-V2-U123'), why)
        with tempfile.TemporaryDirectory() as tmp:
            rec = os.path.join(tmp, 'LIFT-F03-C4-V2.json')
            with open(rec, 'w') as fh:
                fh.write('{}\n')

            class Lifted(f03.F03Adapter):
                holds = (dict(f03.HOLD, record=rec),)
            ad = Lifted()
            self.assertTrue(ad.hold_problems({})[0].startswith('AUTHORIZATION_REQUIRED'))
            self.assertEqual(ad.hold_problems({'holds_lifted': {'F03-C4-V2-U123': {'path': rec, 'sha256': base.core.sha_file(rec)}}}), [])
        for tag, r, _ in all_records():   # planning never refuses on the hold: it is listed only
            self.assertEqual([(h['id'], h['kind'], h['enforced_at']) for h in r['holds']],
                             [('F03-C4-V2-U123', 'operator_hold', 'AUTHORIZATION')], tag)
            if r['refusal']:
                self.assertNotIn('U123', r['refusal']['reason'], tag)
        self.assertEqual(vreq('long_fault', policy=POLICY)['status'], 'REQUIREMENTS')   # held, yet planned

    def test_remediation_catalogue_v2_observe_only(self):
        self.assertEqual(AD.remediation, {'action': 'restart_workload', 'execute': False, 'reason': base.OBSERVE_ONLY_REASON})
        self.assertEqual((AD.catalogue, AD.restart_workload), ('v2', True))
        self.assertNotIn('restart_review', vars(f03.F03Adapter))
        self.assertEqual(rc2.CATALOGUE['F-ERROR-RATE'], 'restart_workload')
        self.assertIn('F-ERROR-RATE', rc2.OBSERVE_ONLY[rc2.CATALOGUE_VERSION_V2])
        rem = req('small', policy=POLICY)['remediation']
        self.assertEqual((rem['class'], rem['action'], rem['execute'], rem['reason']),
                         ('restart_workload', 'restart_workload', False, 'OBSERVE_ONLY_EVIDENCE_PRESERVING'))
        self.assertTrue(rem['catalogue_entry'].startswith('arena.remediation-catalogue.v2 F-ERROR-RATE'))

    def test_the_hook_signature(self):
        import inspect
        sig = inspect.signature(AD.requirements)
        self.assertEqual([(n, p.kind.name) for n, p in sig.parameters.items()],
                         [('world_profile', 'POSITIONAL_OR_KEYWORD'), ('measurement', 'POSITIONAL_OR_KEYWORD'),
                          ('overrides', 'POSITIONAL_OR_KEYWORD'), ('policy', 'KEYWORD_ONLY'), ('error_ppm', 'KEYWORD_ONLY')])

    def test_the_fault_only_driver_still_refuses_without_the_hold_as_a_planning_reason(self):
        with self.assertRaises(base.core.Refused) as cm:
            AD.module()
        self.assertIn('AUTHORIZATION_REQUIRED', str(cm.exception))
        self.assertNotIn('RE-BLOCKED', str(cm.exception))


if __name__ == '__main__':
    unittest.main()
