"""F02 (F-SERVICE-LATENCY) family tests (family workstream C-F02): I2 rev 1.2 requirements (measures[], safety_screens[],
contract_bounds{}) on the small, large and unseen I1 fixture worlds under the I3 science policy (policy kwarg), the timeout budget from
the I1 sync edges (timeout_ms, ops_per_request), dated mechanism provenance, the full-width resolution term of the interpolated p95
checks, the F02-MTA-1 safety screen (edge amplification_evidence refs), the retry worst case, observe-only remediation and the traffic
hold at authorization. Offline, deterministic, stdlib only.

  cd ops/factory && nice -n 19 python3 -I -B -m unittest discover -s v2/tests -p 'test_f02.py'

Fixtures (tests/fixtures/families/f02/): v1_amplification_evidence.json, a copy of the 5 sealed V1 F02 E2 observations
(rules/f02_mta1.v1_evidence(), read-only) against which the adapter's pinned table is checked; timeout_overlay.json, a SYNTHETIC overlay
(the unseen world's deliberately undeclared catalog -> pricing timeout); science-policy.json, the F02-owned I3 test policy (lead
ruling: no test asserts on the content of science_policy.default_policy(); one test runs the hook against it and asserts i2_problems
only).
"""
import copy
import json
import math
import os
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
OPS_FACTORY = os.path.dirname(os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, OPS_FACTORY)
sys.path.insert(0, HERE)
import worlds as W  # noqa: E402
from v2 import common, remediation, remediation_check_v2, science_policy as sp  # noqa: E402
from v2.families import base, f02 as F, registry  # noqa: E402
from v2.iface import derivation as i3, fault, metrics, world as iw  # noqa: E402
from v2.rules import f02_mta1  # noqa: E402

FX = os.path.join(os.path.dirname(HERE), 'fixtures', 'families', 'f02')
with open(os.path.join(FX, 'v1_amplification_evidence.json')) as fh:
    EVIDENCE = json.load(fh)['observations']
with open(os.path.join(FX, 'timeout_overlay.json')) as fh:
    OVERLAY = json.load(fh)
with open(os.path.join(FX, 'science-policy.json')) as fh:
    POLICY = json.load(fh)['policy']         # F02-owned I3 test policy (nominal-effect form 0.5, ns entry 0.5, count assurance 0.99)
AD = registry.get('F02')
MDE_FEEDING = ('latency_ms', 'min_effect_s', 'effect_cut_s', 'recovery_cut_s', 'baseline_p95_ucb_s', 'effect_window_s',
               'recovery_window_s', 'fault_duration_s', 'design_effect', 'target_rate_rps', 'max_latency_ms', 'coverage')


def restamp(x):
    return common.stamp({k: v for k, v in x.items() if k != 'content_sha256'})


def measured(name):
    """The shared I1 r3 measurement (measured design_effect, per-service and namespace latency_windows)."""
    m = W.world_measurement(name)
    assert iw.validate_measurement(m) == [], iw.validate_measurement(m)
    return m


def overlaid_unseen(edit=None):
    """The unseen profile with the SYNTHETIC catalog -> pricing timeout; edit {(from, to): {key: value | None}} changes edges."""
    wp = W.world_profile('unseen')
    for e in wp['dependency_graph']['edges']:
        if e['kind'] != 'sync_http':
            continue
        e.update(OVERLAY['edges'].get('%s->%s' % (e['from'], e['to']), {}))
        for k, v in ((edit or {}).get((e['from'], e['to'])) or {}).items():
            if v is None:
                e.pop(k, None)
            else:
                e[k] = v
    wp = restamp(wp)
    assert iw.validate_profile(wp) == [], iw.validate_profile(wp)
    return wp


def policy_without_f02(p=POLICY):
    """The fixture policy with its target_http_p95_delta_s entry moved to F05 (I10 lists F05 for it since 1.4): valid, no F02 entry."""
    q = copy.deepcopy(p)
    q['minimum_effect'] = {'F05': {'target_http_p95_delta_s': q['minimum_effect']['F02']['target_http_p95_delta_s']}}
    return restamp(q)


def adapter(**kw):
    ad = F.F02Adapter()
    for k, v in kw.items():
        setattr(ad, k, v)
    return ad


def edge_record(frm, to, ops, retries, m):
    """A SYNTHETIC I1 1.5 amplification-evidence.v1 record for one edge (ops / retries {value, ci_lo, ci_hi})."""
    return common.stamp({'schema': iw.AMPLIFICATION_SCHEMA, 'edge': {'from': frm, 'to': to},
                         'method': 'SYNTHETIC test record: downstream_calls_total ratio per window, batch-means 95 % CI',
                         'measured': {'ops_per_request': ops, 'retries': retries}, 'evidence_ids': [m['segments'][0]['evidence_id']],
                         'segment_ref': {'schema': m['schema'], 'sha256': m['content_sha256']}, 'at': m['segments'][0]['end']})


# ---------------------------------------------------------------- independent minimal recomputations (LEAD anti-churn rule)
# Tests never pin a number derived from the fixture series; they recompute it here from the fixture with a minimal formula written
# independently of f02.py, or assert an invariant. Pinned: statuses, refusal classes, mechanism / rule constants, fixture-policy
# constants and structural fields.
NOMINAL_FRACTION = POLICY['minimum_effect']['F02']['target_http_p95_delta_s']['value']   # fixture-policy constant


def ix_cum(sr):
    lat = sr['latency']
    return sorted((float(k), v) for k, v in lat.items() if k != '+Inf'), lat['+Inf']


def ix_worst_s(sr):
    """The smallest bound holding every observation (the upper bound of the highest non-empty bucket)."""
    cum, n = ix_cum(sr)
    return next(b for b, c in cum if c >= n)


def ix_p95_bucket(sr):
    cum, n = ix_cum(sr)
    r = math.ceil(0.95 * n - 1e-9)
    i = next(i for i, (b, c) in enumerate(cum) if c >= r)
    return (cum[i - 1][0] if i else 0.0), cum[i][0]


def ix_seconds(seg):
    return F._ts(seg['end']) - F._ts(seg['start'])


def ix_rate(m, svc):
    seg = m['segments'][0]
    return seg['services'][svc]['latency']['+Inf'] / ix_seconds(seg)


def ix_B(m):
    seg = m['segments'][0]
    return sum(seg['namespace']['requests']) / ix_seconds(seg)


def ix_max_gap(m):
    seg = m['segments'][0]
    return max([float(seg['step_s'])] + [float(x) for x in seg['scrape']['gaps_s']])


def ix_budget_ms(timeout_ms, worst_s, calls):
    """Largest integer delay with calls x delay + worst < timeout (strict)."""
    return math.ceil((timeout_ms - worst_s * 1000.0) / calls - 1e-9) - 1


def ix_widest_overlap(bounds, lo, hi):
    prev, w = 0.0, 0.0
    for b in bounds:
        if b > lo + 1e-12 and prev < hi - 1e-12:
            w = max(w, b - prev)
        prev = b
    return w


def ix_inflation(windows, bounds):
    """max over bounds with 0 < X < N of max(1, Pearson) x (1 + 2 x the leading positive autocorrelations of the exceedance fraction)."""
    best = None
    for b in bounds:
        rows = []
        for w in windows:
            n = w['+Inf']
            rows.append((n, n - sum(v for k, v in w.items() if k != '+Inf' and abs(float(k) - b) < 1e-12)))
        N, X = sum(r[0] for r in rows), sum(r[1] for r in rows)
        if not 0 < X < N:
            continue
        p = X / N
        pearson = sum((x - n * p) ** 2 / (n * p * (1 - p)) for n, x in rows) / (len(rows) - 1)
        f = [x / n for n, x in rows]
        mu, L = sum(f) / len(f), len(f)
        c0 = sum((v - mu) ** 2 for v in f) / L
        tau = 1.0
        if c0 > 0:
            acc = 0.0
            for k in range(1, max(1, min(L // 4, 20)) + 1):
                rho = sum((f[i] - mu) * (f[i + k] - mu) for i in range(L - k)) / L / c0
                if rho <= 0:
                    break
                acc += rho
            tau = max(1.0, 1 + 2 * acc)
        v = max(1.0, pearson) * tau
        best = v if best is None else max(best, v)
    return best


def gates(tc, ad, rec, ctx, m=None):
    """The I2 gate: valid or a quantified refusal; I10 metrics; dated, non-V1 mechanism provenance."""
    tc.assertEqual(fault.validate(rec), [], ctx)
    tc.assertEqual(ad.i2_problems(rec), [], ctx)
    tc.assertEqual((rec['family'], rec['actuator'], rec['name']), ('F02', 'F-SERVICE-LATENCY', 'LATENCY_DEGRADATION'), ctx)
    if rec['refusal']:
        tc.assertTrue(rec['refusal']['numbers'], ctx)   # quantified
    cat = metrics.names()
    for x in rec.get('measures', []):
        tc.assertIn(x['metric'], cat, (ctx, x['id']))
    for x in rec.get('safety_screens', []):
        if 'metric' in x:
            tc.assertIn(x['metric'], cat, (ctx, x['id']))
    for k, p in rec['mechanism']['params'].items():
        tc.assertNotEqual(p['provenance'], 'V1_REFERENCE', (ctx, k))       # M-4: nothing MDE / window / tolerance feeding is V1
        tc.assertIn('at', p, (ctx, k))
        if p['provenance'] == 'MEASURED':
            tc.assertIn('evidence_id', p, (ctx, k))
        if m is not None:
            tc.assertLessEqual(F._ts(p['at']), F._ts(m['stage']['sealed_at']), (ctx, k))   # established at or before the seal


def unseen_declared_bound(wp, extra=()):
    """Independent: min over the declared sync edges on paths into pricing of the per-attempt budget (calls = ceil(ops) of the
    catalog / checkout -> pricing edge for the gateway edges; 1 for the edges into pricing)."""
    m = W.world_measurement('unseen')
    sv = m['segments'][0]['services']
    e = {(x['from'], x['to']): x for x in wp['dependency_graph']['edges'] if x['kind'] == 'sync_http'}
    calls = {'catalog': max(1, math.ceil(e[('catalog', 'pricing')]['ops_per_request']['value'] - 1e-9)),
             'checkout': max(1, math.ceil(e[('checkout', 'pricing')]['ops_per_request']['value'] - 1e-9)), 'pricing': 1}
    vals = [ix_budget_ms(x['timeout_ms'], ix_worst_s(sv[to]), calls[to]) for (fr, to), x in e.items()
            if to in calls and x.get('timeout_ms')]
    return min(vals)


class TestGatesOnTheSharedFixtures(unittest.TestCase):
    def test_i2_valid_and_deterministic_on_every_world(self):
        for n in W.NAMES:
            for m in (W.world_measurement(n), measured(n), None):
                for pol in (POLICY, None):
                    a = AD.requirements(W.world_profile(n), m, W.world_overrides(n), policy=pol)
                    gates(self, AD, a, (n, pol is None), m)
                    self.assertEqual(a, F.F02Adapter().requirements(W.world_profile(n), copy.deepcopy(m), W.world_overrides(n),
                                                                    policy=copy.deepcopy(pol)), n)
                    self.assertEqual(a['produced_at'], W.world_profile(n)['produced_at'])
                    self.assertEqual([h['id'] for h in a['holds']], [F.HOLD_ID])

    def test_shared_fixtures_results_are_quantified(self):
        r = {n: AD.requirements(W.world_profile(n), W.world_measurement(n), W.world_overrides(n), policy=POLICY) for n in W.NAMES}
        # small: REQUIREMENTS since r3 - the per-service latency_windows (I1 1.5) measure the svc-001 exceedance design effect
        self.assertEqual(r['small']['status'], 'REQUIREMENTS')
        self.assertEqual(r['small']['target_eligibility']['eligible'], [{'service': 'svc-001', 'slot': None, 'kind': 'service'}])
        f = r['large']['refusal']
        self.assertEqual(f['class'], 'TOPOLOGY')
        self.assertEqual((f['numbers']['topology_entry'], f['numbers']['topology_multi_replica'], f['numbers']['replica_counts_seen']), (1, 39, '2,3'))
        f = r['unseen']['refusal']
        self.assertEqual((f['class'], f['numbers']['furthest_candidate'], f['numbers']['edge_from'], f['numbers']['edge_to'], f['numbers']['missing']),
                         ('MECHANISM', 'pricing', 'catalog', 'pricing', 'timeout_ms'))
        self.assertEqual((f['numbers']['sync_edges_on_paths'], f['numbers']['edges_without_timeout_ms'],
                          f['numbers']['edges_without_ops_per_request']), (4, 1, 0))                    # structural edge counts
        self.assertEqual(f['numbers']['declared_edges_bound_max_latency_ms'], unseen_declared_bound(W.world_profile('unseen')))
        r = AD.requirements(W.world_profile('small'), policy=POLICY)
        self.assertEqual((r['refusal']['class'], r['refusal']['numbers']['segments']), ('TELEMETRY', 0))

    def test_the_one_default_policy_run(self):
        """Lead ruling (FAMILY-ROUND3 section 3): the only run against A's default_policy(); it asserts the I2 gate and nothing else."""
        r = AD.requirements(W.world_profile('small'), W.world_measurement('small'), policy=sp.default_policy())
        self.assertEqual(AD.i2_problems(r), [])


class TestUnseenRefusalIsGenuine(unittest.TestCase):
    """The unseen MECHANISM refusal is the fixture's deliberately undeclared catalog -> pricing timeout, not a missing reader."""

    def test_the_raw_fixture_and_i1_lack_exactly_that_timeout(self):
        raw = {(e['caller'], e['callee']): e.get('timeout_ms') for e in W.load('unseen')['world']['edges'] if e['kind'] == 'sync'}
        self.assertIsNone(raw[('catalog', 'pricing')])
        i1 = {(e['from'], e['to']): e.get('timeout_ms') for e in W.world_profile('unseen')['dependency_graph']['edges'] if e['kind'] == 'sync_http'}
        self.assertEqual(i1, {k: v for k, v in raw.items() if k in i1})       # every declared timeout reaches I1 unchanged
        self.assertEqual(sorted(k for k, v in i1.items() if v is None), [('catalog', 'pricing')])

    def test_f02_reads_every_declared_edge_and_proceeds_once_it_is_declared(self):
        m = measured('unseen')
        d = AD.derivation(overlaid_unseen(), m, policy=POLICY)['designs']['pricing']
        got = {(c['from'], c['to']): (c['timeout_ms'], c['timeout_provenance']) for c in d['timeout_budget']['edges']}
        self.assertEqual(got, {('gateway', 'catalog'): (800, 'DECLARED'), ('gateway', 'checkout'): (1500, 'DECLARED'),
                               ('checkout', 'pricing'): (600, 'DECLARED'), ('catalog', 'pricing'): (1000, 'DECLARED')})
        self.assertTrue(all(c['timeout_source'].startswith('I1 dependency_graph.edges[') for c in d['timeout_budget']['edges']))
        self.assertEqual(d['timeout_budget']['max_latency_ms']['value'], unseen_declared_bound(overlaid_unseen()))
        # an undeclared ops_per_request on a discovered world fails closed on that field
        r = AD.requirements(overlaid_unseen({('gateway', 'catalog'): {'ops_per_request': None}}), m, policy=POLICY)
        self.assertEqual((r['refusal']['class'], r['refusal']['numbers']['missing'], r['refusal']['numbers']['edges_without_timeout_ms']),
                         ('MECHANISM', 'ops_per_request', 0))
        # every edge declared: the next genuine gate is the safety screen (a discovered world has no regime: no evidence transfers)
        r = AD.requirements(overlaid_unseen(), m, policy=POLICY)
        gates(self, AD, r, 'unseen+overlay', m)
        self.assertEqual(r['refusal']['class'], 'SAFETY_CEILING')
        self.assertEqual((r['refusal']['numbers']['regime'], r['refusal']['numbers']['evidence_covering_latency']), (None, 5))
        self.assertLess(d['latency_ms']['value'], d['timeout_budget']['max_latency_ms']['value'])   # strictly under the budget
        self.assertEqual(d['baseline']['design_effect']['provenance'], 'MEASURED')   # pricing's own latency_windows
        sr = m['segments'][0]['services']['pricing']
        self.assertAlmostEqual(d['baseline']['design_effect']['value'], ix_inflation(sr['latency_windows'], sr['histogram_bounds_s']), 5)


class TestPolicyKwarg(unittest.TestCase):
    def setUp(self):
        self.wp, self.m = W.world_profile('small'), measured('small')

    def req(self, pol):
        r = AD.requirements(self.wp, self.m, policy=pol)
        gates(self, AD, r, pol and pol.get('policy_id'), self.m)
        return r

    def test_the_fixture_policy_is_valid_and_dated_before_the_seal(self):
        self.assertEqual(i3.validate_policy(POLICY), [])
        self.assertLess(F._ts(POLICY['declared_at']), F._ts(self.m['stage']['sealed_at']))

    def test_missing_policy_names_its_entries(self):
        r = self.req(None)
        self.assertEqual(r['refusal']['class'], 'POLICY')                  # iface 1.4 class (the "POLICY:" prefix is retired)
        self.assertEqual(r['refusal']['numbers'], {'policy_given': 0, 'missing_entries': 'family_wise.alpha, power, minimum_effect.F02.target_http_p95_delta_s'})
        self.assertEqual(r['mechanism']['params'], {})

    def test_missing_f02_entry_and_an_altered_policy_refuse(self):
        q = policy_without_f02()
        self.assertEqual(i3.validate_policy(q), [])
        r = self.req(q)
        self.assertEqual((r['refusal']['class'], r['refusal']['numbers']['missing_entry']), ('POLICY', 'minimum_effect.F02.target_http_p95_delta_s'))
        r = self.req(dict(POLICY, power=0.9))       # not re-stamped
        self.assertEqual((r['refusal']['class'], r['refusal']['numbers']['policy_problems'] > 0), ('POLICY', True))
        q = copy.deepcopy(POLICY)
        q['minimum_effect']['F02']['target_http_p95_delta_s']['baseline_quantity'] = 'something.else'
        r = self.req(restamp(q))
        self.assertEqual((r['refusal']['class'], r['refusal']['numbers']['unsupported_baseline_quantity']), ('POLICY', 'something.else'))

    def test_alpha_power_and_minimum_effect_come_from_the_policy(self):
        e1 = lambda r: [x for x in r['measures'] if x['id'] == 'F02-E1'][0]['params']  # noqa: E731
        base = self.req(POLICY)
        self.assertEqual(base['status'], 'REQUIREMENTS')
        self.assertEqual(e1(base)['design_alpha'], POLICY['family_wise']['alpha'] / 2)
        self.assertEqual((e1(base)['power_target'], e1(base)['count_assurance']), (POLICY['power'], POLICY['count_assurance']['level']))
        self.assertAlmostEqual(e1(base)['min_effect_s'], NOMINAL_FRACTION * e1(base)['latency_ms'] / 1000.0)   # x the nominal shift
        strict = copy.deepcopy(POLICY)
        strict.update(alpha=0.01, power=0.9)
        strict['family_wise']['alpha'] = 0.01
        r = self.req(restamp(strict))     # genuinely infeasible: R1 at alpha 0.005 / power 0.9 on 1.5 rps with the measured inflation
        if r['status'] == 'REQUIREMENTS':     # policy constants reach the design whichever way the world answers
            self.assertEqual((e1(r)['design_alpha'], e1(r)['power_target']), (0.005, 0.9))
        else:
            self.assertEqual((r['refusal']['class'], r['refusal']['numbers']['alpha_per_check']), ('STATISTICAL_POWER', 0.005))
        mid = copy.deepcopy(POLICY)
        mid.update(alpha=0.04)
        mid['family_wise']['alpha'] = 0.04
        r = self.req(restamp(mid))
        self.assertEqual(e1(r)['design_alpha'], 0.02)
        self.assertGreaterEqual(r['mechanism']['params']['recovery_window_s']['value'], base['mechanism']['params']['recovery_window_s']['value'])
        ex = self.req(i3.example_policy())                                   # baseline-relative form: value x the baseline p95 bucket bound
        exv = i3.example_policy()['minimum_effect']['F02']['target_http_p95_delta_s']['value']
        self.assertAlmostEqual(e1(ex)['min_effect_s'], exv * ix_p95_bucket(self.m['segments'][0]['services']['svc-001'])[1])
        ab = copy.deepcopy(POLICY)
        ab['minimum_effect']['F02']['target_http_p95_delta_s'] = dict(ab['minimum_effect']['F02']['target_http_p95_delta_s'], form='absolute',
                                                                      value=0.3, unit='s')
        del ab['minimum_effect']['F02']['target_http_p95_delta_s']['baseline_quantity']
        r = self.req(restamp(ab))
        bounds = self.m['segments'][0]['services']['svc-001']['histogram_bounds_s']
        self.assertEqual(e1(r)['min_effect_s'], 0.3)                                  # the policy's absolute value
        self.assertEqual(e1(r)['threshold_s'], min(b for b in bounds if b >= e1(r)['baseline_p95_ucb_s'] + 0.3 - 1e-12))
        self.assertNotIn(0.24, [e1(x)['threshold_s'] for x in (base, r, ex)])         # never V1's absolute criterion


class TestSmallWorld(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.wp, cls.m = W.world_profile('small'), measured('small')
        cls.r = AD.requirements(cls.wp, cls.m, None, policy=POLICY)
        cls.d = AD.derivation(cls.wp, cls.m, None, policy=POLICY)
        cls.x = cls.d['designs']['svc-001']

    def test_eligibility(self):
        self.assertEqual(self.r['status'], 'REQUIREMENTS')
        self.assertEqual(self.r['target_eligibility']['eligible'], [{'service': 'svc-001', 'slot': None, 'kind': 'service'}])
        why = {x['service']: x['reason'] for x in self.r['target_eligibility']['excluded']}
        self.assertTrue(why['svc-000'].startswith('TOPOLOGY: the entry service'))
        self.assertTrue(why['svc-003'].startswith('TOPOLOGY: no in-world sync_http caller'))   # async consumer only
        for svc in ('svc-002', 'svc-004'):
            self.assertTrue(why[svc].startswith('EXECUTOR: measured rate %.4g req/s' % ix_rate(self.m, svc)), why[svc])
            self.assertLess(ix_rate(self.m, svc), F.MIN_TARGET_RPS)
        self.assertIn(self.d['sha256'], self.r['notes'][0])

    def test_delay_is_derived_from_baseline_policy_and_timeout_budget(self):
        p = {k: v['value'] for k, v in self.r['mechanism']['params'].items()}
        sr = self.m['segments'][0]['services']['svc-001']
        bounds = sr['histogram_bounds_s']
        lo, b95 = ix_p95_bucket(sr)
        self.assertEqual(self.x['baseline']['p95_bucket_s'], [lo, b95])
        U0, mde, c, cr = p['baseline_p95_ucb_s'], p['min_effect_s'], p['effect_cut_s'], p['recovery_cut_s']
        self.assertIn(U0, bounds)
        self.assertGreaterEqual(U0, b95)                                    # an upper confidence bound of the p95, at or above its bucket
        self.assertAlmostEqual(mde, NOMINAL_FRACTION * p['latency_ms'] / 1000.0)
        self.assertEqual(c, min(b for b in bounds if b >= U0 + mde - 1e-12))   # the smallest bound clearing U0 + min effect
        self.assertIn(cr, bounds)
        self.assertTrue(U0 <= cr <= c)
        self.assertEqual(p['coverage'], 1.0)                                 # mechanism constant (registry.go: every request)
        self.assertEqual(p['max_latency_ms'], ix_budget_ms(1000, ix_worst_s(sr), 1))   # fixture timeout 1000 ms, ops 1.0
        self.assertTrue(F.ACTUATOR_BOUNDS_MS[0] <= p['latency_ms'] < p['max_latency_ms'])
        g, dur = ix_max_gap(self.m), self.wp['durations']
        self.assertEqual(p['fault_duration_s'], p['effect_window_s'] + 2 * g)
        self.assertLessEqual(p['fault_duration_s'], dur['fault_s'])
        self.assertTrue(4 * self.m['segments'][0]['step_s'] <= p['effect_window_s'])
        self.assertLessEqual(p['recovery_window_s'] + g + math.ceil(p['latency_ms'] / 1000.0), dur['recovery_timeout_s'])
        de = self.r['mechanism']['params']['design_effect']
        self.assertEqual(de['provenance'], 'MEASURED')
        self.assertAlmostEqual(de['value'], ix_inflation(sr['latency_windows'], bounds), 5)   # independent recomputation
        self.assertIn('windows vs segment histogram max count difference 0', de['source'])  # 2e8e14e: exact margins
        be = self.x['timeout_budget']['binding_edge']
        self.assertEqual((be['from'], be['to'], be['timeout_ms'], be['timeout_provenance'], be['target_calls']),
                         ('svc-000', 'svc-001', 1000, 'DECLARED', 1))
        self.assertEqual(be['callee_worst_s'], ix_worst_s(sr))
        self.assertTrue(be['timeout_source'].startswith('I1 dependency_graph.edges[svc-000 -> svc-001].timeout_ms'))
        tried = [t['latency_ms'] for t in self.x['search']]
        self.assertEqual(tried, sorted(tried))
        self.assertTrue(all(t < p['latency_ms'] for t in tried))           # smaller delays were tried first
        self.assertNotEqual(p['latency_ms'], self.d['v1_reference']['latency_ms']['value'])

    def test_measures_are_the_interface(self):
        ms = {x['id']: x for x in self.r['measures']}
        self.assertEqual(sorted(ms), ['F02-E1', 'F02-R1'])
        e1, r1 = ms['F02-E1'], ms['F02-R1']
        self.assertEqual((e1['metric'], e1['role'], e1['direction'], e1['window']), ('latency_exceedance_fraction', 'effect', 'increase', 'effect'))
        self.assertEqual((r1['metric'], r1['role'], r1['direction'], r1['window']), ('latency_exceedance_fraction', 'recovery', 'decrease', 'recovery'))
        for x in (e1, r1):
            for k in ('H0', 'H1', 'INFEASIBLE' if x is e1 else 'INCONCLUSIVE', 'alpha', 'power'):
                self.assertIn(k, x['definition'], (x['id'], k))
            self.assertEqual(x['params']['design_alpha'], 0.025)
            self.assertGreaterEqual(x['params']['n_required'], 1)
            self.assertLess(x['params']['n_required'], x['params']['expected_n'])   # count assurance: the window holds n_required
        n, k = e1['params']['n_eff_design'], e1['params']['k_crit']
        self.assertGreaterEqual(F.sf(n, e1['params']['shifted_exceedance_lcb'], k), 0.8)
        self.assertLessEqual(F.sf(n, 0.05, k), 0.025)
        self.assertGreater(F.sf(n, 0.05, k - 1), 0.025)
        n, k = r1['params']['n_eff_design'], r1['params']['k_lo']
        self.assertLessEqual(F.cdf(n, 0.05, k), 0.025)
        self.assertGreater(F.cdf(n, 0.05, k + 1), 0.025)
        self.assertIn('not a claim that every valid fault episode', self.d['holm']['controlled'])
        self.assertEqual((self.d['holm']['family'], self.d['holm']['m']), (['F02-E1', 'F02-R1'], 2))
        self.assertEqual(self.d['v1_reference']['target_http_p95_delta_s']['provenance'], 'V1_REFERENCE')
        cb, pv = self.r['contract_bounds']['latency_ms'], self.r['mechanism']['params']
        self.assertEqual((cb['lo'], cb['hi'], cb['unit'], cb['class']), (pv['latency_ms']['value'], pv['max_latency_ms']['value'], 'ms', 'SAFETY_CEILING'))

    def test_p95_delta_uses_the_full_bucket_width_and_is_omitted_when_not_powerable(self):
        e2 = self.x['optional']['F02-E2']
        sr = self.m['segments'][0]['services']['svc-001']
        lo, b95 = ix_p95_bucket(sr)
        d = self.x['latency_ms']['value'] / 1000.0
        self.assertAlmostEqual(e2['w_b_s'], b95 - lo)
        self.assertAlmostEqual(e2['w_s_s'], ix_widest_overlap(sr['histogram_bounds_s'], lo + d, b95 + d))
        self.assertEqual(e2['resolution_s'], e2['w_b_s'] + e2['w_s_s'])       # full widths, never half
        self.assertFalse(e2['powerable'])
        self.assertNotIn('F02-E2', [x['id'] for x in self.r['measures']])
        r2 = self.x['optional']['F02-R2']                                     # r3: namespace histogram + windows, fixture ns entry
        seg = self.m['segments'][0]
        nlo, nb = ix_p95_bucket({'latency': seg['latency']['namespace']})
        self.assertAlmostEqual(r2['w_b_s'], nb - nlo)
        self.assertEqual((r2['w_s_s'], r2['resolution_s']), (r2['w_b_s'], 2 * r2['w_b_s']))   # recovered = baseline bucket, full widths
        self.assertFalse(r2['powerable'])
        self.assertEqual(self.x['optional_not_measurable'], {})

    def test_safety_screens_and_the_l2_hook(self):
        s = self.x['safety']
        self.assertTrue(s['ok'])
        B = s['B']['value']
        self.assertEqual(B, round(ix_B(self.m), 6))                           # the namespace rate, recomputed
        self.assertEqual((s['A']['value'], s['stress']['value'], s['ceiling_internal']['value']), (6.43, 1.25, 300.0))   # rule constants
        self.assertEqual((s['predicted_internal_rps'], s['evidence_used']), (round(B * 6.43 * 1.25, 6), 5))
        # fixture edges declare retries 0 (I1 edges[].retries): the retry worst case adds nothing to B
        self.assertEqual((s['retry']['retries_max'], s['retry']['predicted_internal_rps']), (0, round(B * 1.25, 6)))
        self.assertTrue(s['retry']['retries_source'].startswith('I1 dependency_graph.edges[svc-000 -> svc-001].retries'))
        sc = {x['id']: x for x in self.r['safety_screens']}
        self.assertEqual((sc['F02-S-MTA1-L2']['class'], sc['F02-S-MTA1-L2']['enforced_at']), ('ADMISSION', 'ADMISSION'))
        self.assertIn('CAPABILITY_MISSING', sc['F02-S-MTA1-L2']['description'])
        self.assertEqual((sc['F02-HOLD-AF6DA589']['class'], sc['F02-HOLD-AF6DA589']['enforced_at']), ('AUTHORIZATION', 'LIVE_GATE'))
        self.assertEqual(self.r['contract_bounds']['f02.l2_internal_b_rps']['hi'], round(300 / (6.43 * 1.25), 6))
        for k in ('amplification_a', 'stress', 'internal_ceiling_rps'):     # V1_REFERENCE safety constants are not mechanism params
            self.assertNotIn(k, self.r['mechanism']['params'])

    def test_remediation_and_quiescence(self):
        rem = self.r['remediation']
        self.assertEqual((rem['class'], rem['action'], rem['execute'], rem['reason']),
                         ('restart_workload', 'restart_workload', False, 'OBSERVE_ONLY_EVIDENCE_PRESERVING'))
        self.assertTrue(rem['catalogue_entry'].startswith('arena.remediation-catalogue.v2 F-SERVICE-LATENCY'))
        self.assertEqual((AD.catalogue, AD.restart_workload, self.r['restart_review']), ('v2', True, False))
        self.assertIn('F02', remediation.catalogue(remediation.CATALOGUE_VERSION_V2)['observe_only'])
        self.assertIn('F-SERVICE-LATENCY', remediation_check_v2.OBSERVE_ONLY[remediation_check_v2.CATALOGUE_VERSION_V2])
        self.assertTrue(AD.catalogue_problems('/nonexistent', 'v1'))   # never mode true under v1
        self.assertEqual(self.r['quiescence'], {'queue': False, 'datastore': False, 'rules': None})
        self.assertEqual(self.r['mechanism']['moves'], {'target_http_p95_delta_s': 'increase', 'latency_exceedance_fraction': 'increase'})


def fine_bucket_measurement(ratio=1.02, start=0.02, top=2.5, design_effect_floor=None):
    """SYNTHETIC: svc-001 re-binned on a log grid (exponential latency, mean 20 ms, the same 450 requests). ratio 1.02 is the finest
    relative width B's I5 latency_buckets allow (relative_width >= 0.02); [20 ms, 2.5 s] keeps it to 244 bounds (I1 <= 256)."""
    m = measured('small')
    sr = m['segments'][0]['services']['svc-001']
    n = sr['latency']['+Inf']
    b, bounds = start, []
    while b < top:
        bounds.append(float('%.6g' % b))
        b *= ratio
    def cum(k):
        c = {repr(x): int(round(k * (1 - math.exp(-x / 0.02)))) for x in bounds}
        c['+Inf'] = k
        return c
    ks = [23 if i % 2 == 0 else 22 for i in range(20)]   # 450 requests in 20 windows, alternating (no step: no spurious autocorrelation)
    assert sum(ks) == n
    sr.update(latency=cum(n), histogram_bounds_s=bounds, latency_windows=[cum(k) for k in ks], requests=ks, errors=[0] * 20)
    if design_effect_floor:
        m['segments'][0]['design_effect'] = {'value': design_effect_floor, 'method': 'SYNTHETIC test floor'}
    return restamp(m)


class TestFullWidthP95Check(unittest.TestCase):
    def test_at_inflation_1_the_p95_delta_cannot_keep_up_with_e1(self):
        """On the 2 % grid at the measured inflation 1, E1's smallest powered delay leaves the interpolated check short of its
        effect power 1 - 0.2 / 2 at alpha / 4: it is recorded and omitted (a genuine design property, not a resolution artefact)."""
        x = AD.derivation(W.world_profile('small'), fine_bucket_measurement(), policy=POLICY)['designs']['svc-001']
        self.assertEqual(x['optional']['F02-E2']['design_shift_s'], x['latency_ms']['value'] / 1000.0)
        self.assertFalse(x['optional']['F02-E2']['powerable'])
        self.assertLess(x['optional']['F02-E2']['power'], 0.9)
        self.assertEqual([y['id'] for y in x['measures']], ['F02-E1', 'F02-R1'])

    def test_a_dropped_p95_delta_keeps_the_design_conservative(self):
        """SYNTHETIC design_effect floor 2.2: E2 is powerable in pass 1 (alpha / 4), but redesigning E1 / R1 at alpha / 3 leaves R1
        unpowered at 1.5 rps, so E2 is dropped and E1 / R1 keep their pass-1 design (m = 2): recorded, never silently included."""
        x = AD.derivation(W.world_profile('small'), fine_bucket_measurement(design_effect_floor=2.2), policy=POLICY)['designs']['svc-001']
        self.assertTrue(x['optional_pass1']['F02-E2']['powerable'])
        self.assertEqual(x['optional_pass2_refusal'][0], 'STATISTICAL_POWER')
        self.assertIn('F02-R1', x['optional_pass2_refusal'][1])
        self.assertEqual((x['m_design'], [y['id'] for y in x['measures']]), (2, ['F02-E1', 'F02-R1']))

    def test_a_fine_histogram_makes_the_p95_delta_a_third_holm_member(self):
        m = fine_bucket_measurement()
        q = copy.deepcopy(POLICY)                    # an I3-valid variant of the fixture policy: minimum effect 0.25 x the nominal shift
        q['minimum_effect']['F02']['target_http_p95_delta_s']['value'] = 0.25
        q = restamp(q)
        self.assertEqual(i3.validate_policy(q), [])
        r = AD.requirements(W.world_profile('small'), m, policy=q)
        gates(self, AD, r, 'fine', m)
        d = AD.derivation(W.world_profile('small'), m, policy=q)
        x = d['designs']['svc-001']
        e2 = x['optional']['F02-E2']
        self.assertTrue(e2['powerable'], e2)
        self.assertTrue(x['optional_pass1']['F02-E2']['powerable'])
        self.assertAlmostEqual(e2['resolution_s'], e2['w_b_s'] + e2['w_s_s'])
        self.assertEqual([y['id'] for y in r['measures']], ['F02-E1', 'F02-R1', 'F02-E2'])
        self.assertEqual((d['holm']['m'], x['a_check'], x['effect_power']), (3, 0.05 / 3, 1 - 0.2 / 2))
        p = [y for y in r['measures'] if y['id'] == 'F02-E2'][0]['params']
        self.assertGreater(p['threshold_s'], p['min_effect'] + p['resolution_s'])
        self.assertEqual(p['latency_ms'], r['mechanism']['params']['latency_ms']['value'])
        # the half-width bound the review rejected would claim more power than the full-width one used here
        sd, res = p['sd_s'], p['resolution_s']
        half = F._Phi((p['design_shift_s'] - res / 2 - (p['min_effect'] + res / 2 + F._z(1 - p['alpha']) * sd)) / sd)
        self.assertGreater(half, p['power'])

    def test_a_coarser_grid_leaves_the_p95_delta_out(self):
        m = fine_bucket_measurement(ratio=1.05, start=0.001, top=10)   # 5 % buckets: w_b + w_s eats the margin at E1's smallest delay
        x = AD.derivation(W.world_profile('small'), m, policy=POLICY)['designs']['svc-001']
        self.assertFalse(x['optional']['F02-E2']['powerable'])
        self.assertEqual([y['id'] for y in x['measures']], ['F02-E1', 'F02-R1'])
        self.assertIn('resolution', x['optional']['F02-E2']['why'])

    def test_coarse_buckets_never_pass_on_a_half_width_argument(self):
        h = F._Hist({'0.05': 421, '0.1': 448, '0.25': 450, '+Inf': 450}, [0.05, 0.1, 0.25])
        c = F._p95_delta_check(h, 0.225, 225, 1000, 0.1125, 0.025, 0.8, 'effect')
        self.assertEqual((c['w_b_s'], c['resolution_s']), (0.05, math.inf) if c['w_s_s'] == math.inf else (0.05, 0.05 + c['w_s_s']))
        self.assertFalse(c['powerable'])


class TestDesignEffect(unittest.TestCase):
    def test_an_uninformative_bound_is_never_read_as_inflation_1(self):
        bounds = [0.05, 0.1, 0.25]
        h = F._Hist({'0.05': 60, '0.1': 60, '0.25': 60, '+Inf': 60}, bounds)
        flat = {'0.05': 20, '0.1': 20, '0.25': 20, '+Inf': 20}          # no exceedance at any bound in any window: no information
        seg = {'evidence_id': 'synthetic', 'end': '2026-11-03T23:55:00Z', 'latency_windows': {'target': [flat] * 3}}
        self.assertIsNone(F._design_effect(seg, h, 0.05))
        w = [{'0.05': 18, '0.1': 20, '0.25': 20, '+Inf': 20}, {'0.05': 20, '0.1': 20, '0.25': 20, '+Inf': 20},
             {'0.05': 14, '0.1': 20, '0.25': 20, '+Inf': 20}]          # exceedances only above 0.05 s: that bound is the one read
        seg['latency_windows']['target'] = w
        d = F._design_effect(seg, F._Hist({'0.05': 52, '0.1': 60, '0.25': 60, '+Inf': 60}, bounds), 0.1)
        self.assertEqual(d['provenance'], 'MEASURED')
        self.assertIn('over 1 informative bounds', d['source'])
        self.assertGreater(d['value'], 1.0)                              # Pearson dispersion about 4.0 at 0.05 s (counts 2, 0, 6 of 20)


class TestQuantifiedRefusals(unittest.TestCase):
    def req(self, wp, m, ad=AD, ov=None, pol=POLICY):
        r = ad.requirements(wp, m, ov, policy=pol)
        gates(self, ad, r, r['refusal'], m)
        return r

    def small_edges(self, **kv):
        wp = W.world_profile('small')
        for e in wp['dependency_graph']['edges']:
            if e['to'] == 'svc-001' and e['kind'] == 'sync_http':
                for k, v in kv.items():
                    if v is None:
                        e.pop(k, None)
                    else:
                        e[k] = v
        return restamp(wp)

    def test_timeout_and_calls_per_request_bound_the_delay(self):
        m = measured('small')
        base = AD.derivation(W.world_profile('small'), m, policy=POLICY)['designs']['svc-001']['latency_ms']['value']
        worst = ix_worst_s(m['segments'][0]['services']['svc-001'])
        tight = int(worst * 1000 + base - 50)                 # SYNTHETIC timeout: the base design delay no longer fits under it
        r = self.req(self.small_edges(timeout_ms=tight), m)
        self.assertEqual(r['refusal']['class'], 'MECHANISM')
        self.assertEqual((r['refusal']['numbers']['max_latency_ms'], r['refusal']['numbers']['needed_latency_ms']),
                         (ix_budget_ms(tight, worst, 1), base))
        # calls per request multiply the delay seen UPSTREAM: catalog makes ceil(2.4) = 3 pricing calls per request, so the
        # gateway -> catalog attempt (800 ms) caps latency_ms at ceil((800 - catalog worst) / 3) - 1 (an edge INTO the target is
        # unaffected: each attempt carries its own per-attempt timeout)
        wp = overlaid_unseen()
        for e in wp['dependency_graph']['edges']:
            if (e['from'], e['to']) == ('catalog', 'pricing'):
                e['ops_per_request'] = {'value': 2.4, 'provenance': 'MEASURED', 'source': 'SYNTHETIC'}
        d = AD.derivation(restamp(wp), measured('unseen'), policy=POLICY)
        be = d['designs']['pricing']['timeout_budget']['binding_edge']
        sv = W.world_measurement('unseen')['segments'][0]['services']
        self.assertEqual((be['from'], be['to'], be['target_calls']), ('gateway', 'catalog', 3))
        self.assertEqual(be['max_latency_ms'], ix_budget_ms(800, ix_worst_s(sv['catalog']), 3))
        self.assertEqual(d['designs']['pricing']['timeout_budget']['max_latency_ms']['value'], be['max_latency_ms'])
        d = AD.derivation(self.small_edges(timeout_ms=None), m, policy=POLICY)   # a worldgen world: the cited generator value
        be = d['designs']['svc-001']['timeout_budget']['binding_edge']
        self.assertEqual((be['timeout_ms'], be['timeout_provenance']), (1000, 'DECLARED'))
        self.assertTrue(be['timeout_source'].startswith('worldgen layered_dag.go:157'))

    def test_edge_amplification_evidence_records(self):
        """I1 1.5: an edge's amplification_evidence ref names an amplification-evidence.v1 record (measured ops_per_request / retries with
        CIs). In hand and valid, its ci_hi (the pessimistic end) is used when above the profile value; not in hand, invalid or for
        another edge, it fails closed (MECHANISM)."""
        m = measured('unseen')
        rec = edge_record('catalog', 'pricing', {'value': 2.0, 'ci_lo': 1.6, 'ci_hi': 2.4}, {'value': 0, 'ci_lo': 0, 'ci_hi': 0}, m)
        self.assertEqual(iw.validate_amplification(rec), [])
        ref = {'schema': rec['schema'], 'sha256': rec['content_sha256']}
        wp = overlaid_unseen({('catalog', 'pricing'): {'amplification_evidence': ref}})
        self.assertEqual(iw.validate_profile(wp), [])
        d = AD.derivation(wp, m, policy=POLICY)
        be = adapter(edge_evidence=(rec,)).derivation(wp, m, policy=POLICY)['designs']['pricing']['timeout_budget']['binding_edge']
        self.assertEqual((be['from'], be['to'], be['target_calls']), ('gateway', 'catalog', 3))   # ceil(record ci_hi 2.4)
        self.assertEqual(be['max_latency_ms'], ix_budget_ms(800, ix_worst_s(m['segments'][0]['services']['catalog']), 3))
        r = d['refusal']                                                    # the default adapter holds no such record
        self.assertEqual((r['class'], r['numbers']['missing'], r['numbers']['edge_from']), ('MECHANISM', 'amplification_evidence', 'catalog'))
        self.assertIn('not in hand', r['reason'])
        other = edge_record('gateway', 'catalog', rec['measured']['ops_per_request'], rec['measured']['retries'], m)
        wp2 = overlaid_unseen({('catalog', 'pricing'): {'amplification_evidence': {'schema': other['schema'], 'sha256': other['content_sha256']}}})
        r = adapter(edge_evidence=(other,)).requirements(wp2, m, policy=POLICY)
        gates(self, AD, r, 'wrong-edge record', m)
        self.assertIn('is for edge gateway -> catalog', r['refusal']['reason'])

    def test_retry_worst_case_screen(self):
        m = measured('small')
        B, lam = ix_B(m), ix_rate(m, 'svc-001')
        mta1 = B * 6.43 * 1.25
        ceil_ = round(mta1 * 1.1, 3)                          # SYNTHETIC lower ceiling: the MTA-1 screen passes, retries 40 do not
        self.assertGreater((B + lam * 40) * 1.25, ceil_)
        low = {'ceilings': {'internal': {'value': ceil_, 'provenance': 'DECLARED', 'source': 'test: lower ceiling'}}}
        self.assertEqual(self.req(W.world_profile('small'), m, adapter(safety=low))['status'], 'REQUIREMENTS')
        wp = self.small_edges(retries={'value': 40, 'provenance': 'DECLARED', 'source': 'SYNTHETIC'})
        r = self.req(wp, m, adapter(safety=low))
        self.assertEqual((r['refusal']['class'], r['refusal']['numbers']['retries_max']), ('SAFETY_CEILING', 40))
        self.assertAlmostEqual(r['refusal']['numbers']['predicted_internal_rps'], (B + lam * 40) * 1.25, 4)

    def test_missing_foreign_or_shorter_evidence_refuses(self):
        wp, m = W.world_profile('small'), measured('small')
        r = self.req(wp, m, adapter(amplification_evidence=()))
        self.assertEqual((r['refusal']['class'], r['refusal']['numbers']['evidence_offered']), ('SAFETY_CEILING', 0))
        foreign = tuple(dict(o, regime='large_dense') for o in AD.amplification_evidence)
        self.assertIn('not transferred', self.req(wp, m, adapter(amplification_evidence=foreign))['refusal']['reason'])
        d_ms = AD.derivation(wp, m, policy=POLICY)['designs']['svc-001']['latency_ms']['value']
        short = tuple(dict(o, latency_ms=dict(o['latency_ms'], value=d_ms - 1)) for o in AD.amplification_evidence)
        r = self.req(wp, m, adapter(amplification_evidence=short))   # evidence below the derived delay covers nothing
        self.assertEqual((r['refusal']['class'], r['refusal']['numbers']['evidence_covering_latency']), ('SAFETY_CEILING', 0))

    def test_ceilings_are_never_raised_and_a_lower_one_binds(self):
        wp, m = W.world_profile('small'), measured('small')
        ceil_ = round(ix_B(m) * 6.43 * 1.25 * 0.9, 3)        # SYNTHETIC: 10 % under the world's own predicted internal rate
        low = adapter(safety={'ceilings': {'internal': {'value': ceil_, 'provenance': 'DECLARED', 'source': 'test: lower ceiling'}}})
        r = self.req(wp, m, low)
        self.assertEqual((r['refusal']['class'], r['refusal']['numbers']['ceiling_internal_rps']), ('SAFETY_CEILING', ceil_))
        high = adapter(safety={'ceilings': {'internal': {'value': 400.0, 'provenance': 'DECLARED', 'source': 'test: above guard v4'}}})
        self.assertIn('never raises a guard ceiling', self.req(wp, m, high)['refusal']['reason'])
        low_stress = adapter(safety={'stress': {'value': 1.0, 'provenance': 'DECLARED', 'source': 'test: below 1.25'}})
        self.assertIn('below the registered 1.25', self.req(wp, m, low_stress)['refusal']['reason'])

    def test_large_variant_screen_uses_the_measured_namespace_rate(self):
        """SYNTHETIC: svc-007 kept at 1 replica and the V1 observations RELABELLED large_dense, to exercise the screen on the large world:
        the namespace requests are scaled so that B x 6.43 x 1.25 is 20 % over the 300 rps ceiling (refused), then 20 % under (admitted)."""
        wp = W.world_profile('large')
        for s_ in wp['services']:
            if s_['name'] == 'svc-007':
                s_['replicas'] = 1
        wp = restamp(wp)
        ad = adapter(amplification_evidence=tuple(dict(o, regime='large_dense') for o in AD.amplification_evidence))
        base = measured('large')

        def scaled(f):
            m = copy.deepcopy(base)
            m['segments'][0]['namespace']['requests'] = [int(x * f) for x in m['segments'][0]['namespace']['requests']]
            m['segments'][0]['namespace']['errors'] = [0 for _ in m['segments'][0]['namespace']['requests']]
            return restamp(m)
        k = 300.0 / (ix_B(base) * 6.43 * 1.25)
        m = scaled(1.2 * k)
        r = self.req(wp, m, ad)
        self.assertEqual((r['refusal']['class'], r['refusal']['numbers']['furthest_candidate']), ('SAFETY_CEILING', 'svc-007'))
        self.assertEqual(r['refusal']['numbers']['B_rps'], round(ix_B(m), 6))
        self.assertGreaterEqual(r['refusal']['numbers']['predicted_internal_rps'], 300.0)
        m = scaled(0.8 * k)
        r = self.req(wp, m, ad)
        self.assertEqual([t['service'] for t in r['target_eligibility']['eligible']], ['svc-007'])
        self.assertEqual(r['mechanism']['params']['internal_b_rps']['value'], round(ix_B(m), 6))
        self.assertLess(ix_B(m) * 6.43 * 1.25, 300.0)

    def test_criterion_is_relative_to_the_world_baseline(self):
        wp, m = W.world_profile('small'), measured('small')
        seg = m['segments'][0]['services']['svc-001']
        keys = list(seg['latency'])
        vals = [seg['latency'][k] for k in keys]
        seg['latency'] = dict(zip(keys, [0] + vals[:-2] + [vals[-1]]))   # every observation one bucket slower
        d = AD.derivation(wp, m, policy=POLICY)['designs']['svc-001']
        d0 = AD.derivation(wp, measured('small'), policy=POLICY)['designs']['svc-001']
        self.assertGreater(d['baseline_p95_ucb']['value'], d0['baseline_p95_ucb']['value'])   # monotone in the baseline
        self.assertGreater(d['effect_cut_s']['value'], d0['effect_cut_s']['value'])

    def test_non_cumulative_histogram_and_missing_durations(self):
        wp, m = W.world_profile('small'), measured('small')
        seg = m['segments'][0]['services']['svc-001']
        ks = sorted((k for k in seg['latency'] if k != '+Inf'), key=float) + ['+Inf']
        cum = [seg['latency'][k] for k in ks]
        seg['latency'] = dict(zip(ks, [cum[0]] + [b - a for a, b in zip(cum, cum[1:])]))   # per-bucket counts
        self.assertIn('not a cumulative le histogram', AD.derivation(wp, m, policy=POLICY)['designs']['svc-001']['refusal'][1])
        wp = W.world_profile('small')
        del wp['durations']['fault_s']
        self.assertEqual(AD.derivation(wp, measured('small'), policy=POLICY)['refusal']['class'], 'EXECUTOR')


class TestEvidenceAndHolds(unittest.TestCase):
    def test_pinned_evidence_is_the_sealed_v1_set(self):
        self.assertEqual(sorted(e['id'] for e in F.V1_AMPLIFICATION_EVIDENCE), sorted(f02_mta1.V1_CASES))
        fx = {o['id']: o for o in EVIDENCE}
        for e in F.V1_AMPLIFICATION_EVIDENCE:
            o = fx[e['id']]
            self.assertEqual((e['amp'], e['B'], e['regime'], e['latency_ms'], e['breaching_ticks']),
                             (o['amp']['value'], o['B']['value'], o['regime'], o['latency_ms']['value'], o['breaching_ticks']))
            self.assertEqual((e['ledger_sha256'], e['journal_sha256']), (o['sources']['ledger']['sha256'], o['sources']['journal']['sha256']))
            self.assertEqual(e['ledger_sha256'][:8], f02_mta1.V1_CASES[e['id']][2])
        k, p = f02_mta1.derive({'regime': 'small_sparse', 'evidence': list(AD.amplification_evidence)})
        self.assertEqual((p, k['A']['value'], k['evidence_n']), ([], 6.43, 5))
        self.assertTrue(common.verify_stamp(F.V1_BUNDLE))

    def test_hold_is_declared_and_never_refuses_planning(self):
        (h,) = AD.holds
        self.assertEqual((h['id'], h['kind']), (F.HOLD_ID, 'operator_hold'))
        self.assertTrue(h['record'].endswith('LIFT-F02-MTA-1.json'))
        r = AD.requirements(W.world_profile('small'), measured('small'), policy=POLICY)
        self.assertEqual(r['status'], 'REQUIREMENTS')
        self.assertEqual([(x['id'], x['kind'], x['enforced_at']) for x in r['holds']], [(F.HOLD_ID, 'operator_hold', 'AUTHORIZATION')])
        self.assertIn('af6da589', r['holds'][0]['ref'])
        self.assertNotIn('is under the operator traffic-risk hold', AD.refusal)
        self.assertIn('enforced at authorization', AD.refusal)

    def test_authorization_requires_a_verified_lift(self):
        with tempfile.TemporaryDirectory() as d:
            rec = os.path.join(d, 'approved', 'LIFT-F02-MTA-1.json')
            ad = adapter(holds=(dict(AD.holds[0], record=rec),), lift_root=os.path.join(d, 'approved'), void_store=os.path.join(d, 'store'))
            why = ad.hold_problems({})
            self.assertTrue(why and all(x.startswith('AUTHORIZATION_REQUIRED') for x in why), why)
            os.makedirs(os.path.dirname(rec))
            with open(rec, 'w') as fh:
                fh.write('{}')
            why = ad.hold_problems({'holds_lifted': {F.HOLD_ID: {'path': rec, 'sha256': base.core.sha_file(rec)}}})
            self.assertTrue(why, 'a named but unverified LIFT record must still refuse')
            self.assertTrue(all('LIFT-F02-MTA-1 does not verify' in x for x in why), why)

    def test_live_driver_stays_refused(self):
        with self.assertRaises(F.core.Refused):
            AD.module()


class TestBinomialHelpers(unittest.TestCase):
    def test_critical_values_and_bounds(self):
        for n in (10, 45, 200):
            self.assertLessEqual(F.sf(n, 0.05, F.crit_upper(n, 0.05, 0.025)), 0.025)
            self.assertLessEqual(F.cdf(n, 0.05, F.crit_lower(n, 0.05, 0.025)), 0.025)
        self.assertEqual(F.crit_lower(10, 0.05, 0.025), -1)   # too few observations to ever reject the recovery null
        lo, hi = F.wilson(2, 450, 0.025)
        self.assertTrue(0 <= lo < 2 / 450 < hi < 0.02)
        self.assertIsNone(F.quantile_ucb_rank(10, 0.95, 0.025))
        r = F.quantile_ucb_rank(225, 0.95, 0.025)
        self.assertGreaterEqual(F.cdf(225, 0.95, r - 1), 0.975)
        self.assertLess(F.cdf(225, 0.95, r - 2), 0.975)
        n = F.n_eff_assured(1.5, 60.0, 2.0, 0.8)
        self.assertLess(math.ceil(n * 2.0), 1.5 * 60.0)


if __name__ == '__main__':
    unittest.main()
