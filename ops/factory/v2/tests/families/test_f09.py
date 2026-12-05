"""F09 (F-MINIO-LATENCY) I2 requirements and science tests on the shared fixtures (C-F09). Offline, stdlib only, deterministic;
SYNTHETIC fixtures only. Every policy is the family-owned fixture policy tests/fixtures/families/f09/science-policy.json (lead ruling,
round 3): no test asserts on the content of A's science_policy.default_policy() (one test runs the hook against it, gate only).

Anti-churn (LEAD rule, FAMILY-REDERIVE-2e8e14e): no test pins a number derived from a fixture series (windows, rates, dispersion,
inflation, n_eff, criteria, power, fault lengths, quantiles). Such values are recomputed here from the fixture with an independent
minimal formula (the `ind_*` helpers), or checked as an invariant (the record against its own parameters, bounds, monotonicity).
Pinned: statuses and refusal classes, mechanism constants, constants of the family fixture policy, structural fields of the profile.

  cd ops/factory && nice -n 19 python3 -I -B -m unittest discover -s v2/tests -p test_f09.py
"""
import copy
import math
import os
import statistics
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
OPS_FACTORY = os.path.dirname(os.path.dirname(os.path.dirname(HERE)))
for p in (OPS_FACTORY, HERE, os.path.join(os.path.dirname(HERE), 'fixtures', 'families', 'f09')):
    if p not in sys.path:
        sys.path.insert(0, p)
import worlds as W  # noqa: E402
import f09_fixtures as F  # noqa: E402
from v2 import common  # noqa: E402
from v2.families import f09, registry  # noqa: E402
from v2.iface import _v, derivation as i3, fault as i2, metrics  # noqa: E402

AD = registry.ADAPTERS['F09']
L8, L30, UC = ('large', 'svc-008', 'ds-minio-0'), ('large', 'svc-030', 'ds-minio-0'), ('unseen', 'catalog', 'blobs')
DENSE = {'scale': 3, 'fd_tail_s': 0.1}      # SYNTHETIC: 3x slot traffic (summed shifts), front-door tail stopped at 0.1 s
CAT = metrics.names()
ENTRY = 'minimum_effect.F09.slot_datastore_p95_delta_s'
HEADROOM = 0.5                               # mechanism constant: worldgen SyncTimeoutHeadroom
POL = F.policy('r6')
ALPHA_CHECK = min(POL['alpha'], POL['family_wise']['alpha'] / 2)     # own fixture policy: two Holm checks
N_SUFF = math.ceil(math.log(ALPHA_CHECK / 2) / math.log(0.95) - 1e-12)


# ---------------------------------------------------------------- independent minimal recomputations from the fixture

def _les(cum):
    return sorted(((math.inf if k == '+Inf' else float(k)), c) for k, c in cum.items())


def ind_p95(cum):
    """Prometheus histogram_quantile(0.95) of a cumulative le map, written from scratch."""
    items = _les(cum)
    rank, lo, prev = 0.95 * items[-1][1], 0.0, 0.0
    for le, c in items:
        if c >= rank and c > 0:
            return lo if math.isinf(le) else lo + (le - lo) * (rank - prev) / (c - prev)
        lo, prev = le, c
    return lo


def ind_bucket(bounds, v):
    """(lo, hi] of the bounds containing v."""
    hi = min([b for b in bounds if b >= v - 1e-12] + [math.inf])
    return max([0.0] + [b for b in bounds if b < hi]), hi


def ind_p95_bucket(cum, bounds):
    rank = 0.95 * _les(cum)[-1][1]
    le = next(le for le, c in _les(cum) if c >= rank)
    return ind_bucket(bounds, le)


def ind_support_max(cum):
    top, prev = 0.0, 0.0
    for le, c in _les(cum):
        if c > prev:
            top = le
        prev = c
    return top


def ind_phi(xs):
    """Variance inflation of a per-window count series: max(1, var / mean) x (1 + rho) / (1 - rho), rho the lag-1 autocorrelation in
    [0, 0.95]."""
    n, mu = len(xs), sum(xs) / len(xs)
    var = sum((x - mu) ** 2 for x in xs) / (n - 1)
    rho = sum((xs[i] - mu) * (xs[i + 1] - mu) for i in range(n - 1)) / ((n - 1) * var) if var > 0 else 0.0
    rho = min(0.95, max(0.0, rho))
    return max(1.0, var / mu) * (1 + rho) / (1 - rho)


def ind_n_eff(rate, T, phi, power=POL['power']):
    mu = rate * T
    z = statistics.NormalDist().inv_cdf(power)
    return int(math.floor(max(0.0, mu - z * math.sqrt(phi * mu)) / phi))


def seg_of(m):
    (s,) = m['segments']
    return s


def ind_slot(m, key):
    """(rate per s, phi, scrape gap max, slot histogram, bounds) of segment.slots[key] of one single-segment measurement."""
    s = seg_of(m)
    ss = s['slots'][key]
    dur = _v.ts_epoch(s['end']) - _v.ts_epoch(s['start'])
    return sum(ss['ops']) / dur, ind_phi(ss['ops']), ss['latency'], ss['histogram_bounds_s']


def ind_gap(m, profile):
    return max([float(g) for g in seg_of(m)['scrape']['gaps_s']] + [float(profile['telemetry_cadence']['scrape_interval_s'])])


def ind_calls(profile, frm, to):
    e = next(e for e in profile['dependency_graph']['edges'] if (e['from'], e['to']) == (frm, to))
    return math.ceil(float(e['ops_per_request']['value']) - 1e-9)


# ---------------------------------------------------------------- shared harness

def build(case, pol='r6', profile=None, **kw):
    name, svc, slot = case
    p = profile or F.arena_profile(name)
    m = F.slot_measurement(name, svc, slot, p, **kw)
    return p, m, (F.policy(pol) if isinstance(pol, str) else pol)


def run(case, pol='r6', science=False, profile=None, **kw):
    p, m, P = build(case, pol, profile, **kw)
    f = AD.science if science else AD.requirements
    return f(p, m, policy=P, target='%s/%s' % (case[1], case[2]))


def vals(rec):
    return {k: v['value'] for k, v in rec['mechanism']['params'].items()}


def gates(tc, rec, measurement=None):
    """The I2 gate plus the round-2 invariants: I10 metrics, provenance with `at` (at or before the seal), evidence ids on MEASURED,
    no V1_REFERENCE parameter."""
    tc.assertEqual(i2.validate(rec), [])
    tc.assertEqual(AD.i2_problems(rec), [])
    for x in rec.get('measures', []):
        tc.assertIn(x['metric'], CAT)
    for s in rec['signals']:
        tc.assertIn(s['metric'], CAT)
    seal = _v.ts_epoch(measurement['stage']['sealed_at']) if measurement else None
    for k, v in rec['mechanism']['params'].items():
        tc.assertNotEqual(v['provenance'], 'V1_REFERENCE', k)
        tc.assertIn('at', v, k)
        if v['provenance'] == 'MEASURED':
            tc.assertTrue(v.get('evidence_id'), k)
        if seal is not None:
            tc.assertLessEqual(_v.ts_epoch(v['at']), seal, k)


def assert_budget_invariant(tc, P):
    """latency_ms_max is the binding edge's floor((headroom x timeout - W) / N) of the record's own parameters (or <= 0)."""
    want = math.floor((HEADROOM * P['caller_timeout_ms'] / 1000.0 - P['healthy_worst_latency_s']) / P['binding_callee_slot_ops_per_request']
                      * 1000 + 1e-9)
    tc.assertEqual(P['latency_ms_max'], max(want, 0))


def assert_min_effect_invariant(tc, P, m, key, policy_term):
    """min_effect_s = max(policy term, full-width resolution floor w_b + w_s, noise floor), recomputed from the fixture histogram."""
    _, _, cum, bounds = ind_slot(m, key)
    x0 = ind_p95(cum)
    lo, hi = ind_p95_bucket(cum, bounds)
    b = P['min_effect_s']
    s_lo, s_hi = ind_bucket(bounds, x0 + b)
    tc.assertAlmostEqual(P['slot_p95_s'], x0, places=6)
    tc.assertAlmostEqual(P['min_effect_policy_term_s'], policy_term(x0), places=6)
    tc.assertAlmostEqual(P['min_effect_resolution_floor_s'], (hi - lo) + (s_hi - s_lo), places=6)   # FULL widths (r6 r3 R6-3.4)
    tc.assertAlmostEqual(b, max(P['min_effect_policy_term_s'], P['min_effect_resolution_floor_s'], P['min_effect_noise_floor_s']), places=6)


def assert_effect_invariants(tc, P, bounds):
    """Non-inferiority criterion above the boundary b, a difference of two histogram edges; latency_ms >= ceil(b) and powered."""
    edges = [0.0] + list(bounds)
    tc.assertGreater(P['effect_criterion_s'], P['min_effect_s'])
    tc.assertTrue(any(abs((y - x) - P['effect_criterion_s']) < 1e-6 for x in edges for y in edges))
    tc.assertGreaterEqual(P['latency_ms'], math.ceil(P['min_effect_s'] * 1000 - 1e-9))
    tc.assertEqual(P['latency_ms'], max(math.ceil(P['min_effect_s'] * 1000 - 1e-9), P['resolvable_effect_ms']))
    tc.assertGreaterEqual(P['power_lb_at_latency_ms'], POL['power'])
    tc.assertGreater(P['recovery_tolerance_s'], 0)


class TestSharedWorlds(unittest.TestCase):
    """The shared I1 fixture worlds through the hook signature requirements(world_profile, measurement, overrides, *, policy)."""

    STATUS = {'small': 'TOPOLOGY', 'large': 'MECHANISM', 'unseen': 'EXECUTOR'}   # under the family fixture policy

    def test_each_world_under_the_family_policy(self):
        for n in W.NAMES:
            m = W.world_measurement(n)
            rec = AD.requirements(W.world_profile(n), m, W.world_overrides(n), policy=POL)
            gates(self, rec, m)
            self.assertEqual((rec['status'], rec['refusal']['class']), ('REFUSED', self.STATUS[n]), n)
        small = AD.requirements(W.world_profile('small'), W.world_measurement('small'), policy=POL)
        self.assertEqual(small['refusal']['numbers']['eligible_targets'], 0)
        unseen = AD.requirements(W.world_profile('unseen'), W.world_measurement('unseen'), policy=POL)
        self.assertFalse(unseen['refusal']['numbers']['runtime_control'])          # structural: a discovery world

    def test_large_mechanism_refusal_matches_its_own_parameters(self):
        p, m = W.world_profile('large'), W.world_measurement('large')
        rec = AD.requirements(p, m, policy=POL)
        P, n = vals(rec), rec['refusal']['numbers']
        assert_budget_invariant(self, P)
        self.assertLess(P['latency_ms_max'], 1)                                     # no admissible delay
        for k in ('latency_ms_max', 'healthy_worst_latency_s', 'caller_timeout_ms'):
            self.assertEqual(n[k], P[k], k)
        self.assertEqual(P['healthy_worst_latency_s'], ind_support_max(seg_of(m)['latency']['target']))   # the front-door route binds
        self.assertEqual(n['callee_slot_ops_per_request'], ind_calls(p, 'svc-002', 'svc-008') + ind_calls(p, 'svc-003', 'svc-008'))

    def test_without_a_policy_refuses_policy_after_topology_executor_and_telemetry(self):
        got = {}
        for n in W.NAMES:
            m = W.world_measurement(n)
            rec = AD.requirements(W.world_profile(n), m, W.world_overrides(n))
            gates(self, rec, m)
            got[n] = rec['refusal']['class']
        self.assertEqual(got, {'small': 'TOPOLOGY', 'large': 'POLICY', 'unseen': 'EXECUTOR'})
        m = W.world_measurement('large')
        rec = AD.requirements(W.world_profile('large'), m)
        n = rec['refusal']['numbers']
        self.assertIn(ENTRY, rec['refusal']['reason'])
        self.assertEqual((n['policy_supplied'], n['f09_entry_present']), (False, False))
        self.assertAlmostEqual(n['slot_p95_s'], ind_p95(seg_of(m)['slots']['svc-008/ds-minio-0']['latency']), places=6)
        self.assertEqual(n['latency_ms_max'], vals(rec)['latency_ms_max'])

    def test_the_shared_slot_series_are_read_from_segment_slots(self):
        m = W.world_measurement('large')
        ss = seg_of(m)['slots']['svc-008/ds-minio-0']
        S = AD.science(W.world_profile('large'), m, policy=POL)
        self.assertEqual(S['target'], {'service': 'svc-008', 'slot': 'ds-minio-0', 'kind': 'minio'})
        self.assertAlmostEqual(S['params']['slot_p95_s']['value'], ind_p95(ss['latency']), places=6)
        self.assertEqual(S['params']['slot_p95_s']['evidence_id'], seg_of(m)['evidence_id'])
        self.assertEqual(S['measured']['slot_hist_count'], ss['latency']['+Inf'])
        self.assertEqual(S['measured']['slot_ops_count'], sum(ss['ops']))
        self.assertEqual(S['measured']['ops_by_kind'], {k: sum(v) for k, v in ss['ops_by_kind'].items()})
        self.assertAlmostEqual(S['params']['slot_ops_variance_inflation']['value'], ind_phi(ss['ops']), places=6)

    def test_without_a_measurement_refuses_telemetry_after_topology_and_executor(self):
        got = {n: AD.requirements(W.world_profile(n), policy=POL)['refusal']['class'] for n in W.NAMES}
        self.assertEqual(got, {'small': 'TOPOLOGY', 'large': 'TELEMETRY', 'unseen': 'EXECUTOR'})
        rec = AD.requirements(W.world_profile('large'))
        self.assertEqual(rec['refusal']['numbers']['measurement_segments'], 0)
        self.assertIn('also refused (POLICY)', ' '.join(rec['notes']))
        gates(self, rec)

    def test_deterministic_and_pure(self):
        for n in W.NAMES:
            a = AD.requirements(W.world_profile(n), W.world_measurement(n), W.world_overrides(n), policy=POL)
            b = AD.requirements(W.world_profile(n), W.world_measurement(n), W.world_overrides(n), policy=POL)
            self.assertEqual(a, b)
            self.assertEqual(a['produced_at'], W.world_profile(n)['produced_at'])

    def test_identity_opt_in_remediation_holds(self):
        rec = AD.requirements(W.world_profile('large'), W.world_measurement('large'), policy=POL)
        self.assertEqual(rec['provider_opt_in'], {'actuator': 'F-MINIO-LATENCY', 'qualify_operator': 'p-operator'})
        self.assertEqual(rec['holds'], [])            # provider-unverified is provider_opt_in + an ADMISSION screen, not a hold
        scr = {x['id']: x for x in rec['safety_screens']}
        self.assertEqual((scr['F09-S-PROVIDER-OPT-IN']['class'], scr['F09-S-PROVIDER-OPT-IN']['enforced_at']), ('ADMISSION', 'LIVE_GATE'))
        self.assertNotIn('operator', scr['F09-S-PROVIDER-OPT-IN']['description'].replace('no named operator', ''))   # Rule 4
        self.assertEqual(rec['remediation']['class'], 'none')
        self.assertFalse(rec['remediation']['execute'])
        self.assertFalse(rec['restart_review'])
        self.assertEqual(rec['quiescence'], {'queue': False, 'datastore': True, 'rules': None})

    def test_eligibility_on_the_shared_worlds(self):
        rec = AD.requirements(W.world_profile('large'), W.world_measurement('large'))
        self.assertEqual(rec['target_eligibility']['eligible'], [{'service': 'svc-008', 'slot': 'ds-minio-0', 'kind': 'minio'},
                                                                 {'service': 'svc-030', 'slot': 'ds-minio-0', 'kind': 'minio'}])
        self.assertEqual(len(rec['target_eligibility']['excluded']), len(W.world_profile('large')['services']) - 2)
        un = AD.requirements(W.world_profile('unseen'), W.world_measurement('unseen'))
        self.assertEqual([t['service'] for t in un['target_eligibility']['eligible']], ['catalog'])
        self.assertIn('thumbnailer', [e['service'] for e in un['target_eligibility']['excluded']])

    def test_the_hook_against_a_default_policy_passes_the_i2_gate(self):
        """The ONE run against A's science_policy.default_policy() (lead ruling): the gate only, no numbers."""
        from v2 import science_policy as sp
        p, m, _ = build(L8, **DENSE)
        rec = AD.requirements(p, m, policy=sp.default_policy(), target='svc-008/ds-minio-0')
        self.assertEqual(AD.i2_problems(rec), [])


class TestRev12Reader(unittest.TestCase):
    """I1 rev 1.2 / 1.5 conventions: segment.slots (never an evidence_id suffix), cumulative le maps, canonical tag objectstore.s3."""

    def test_canonical_technology_tag_only(self):
        self.assertEqual(f09.MINIO_TECHNOLOGIES, ('objectstore.s3',))
        p = copy.deepcopy({k: v for k, v in W.world_profile('large').items() if k != 'content_sha256'})
        for s in p['services']:
            for d in s['datastore_slots']:
                if d['technology'] == 'objectstore.s3':
                    d['technology'] = 'object.minio'
        rec = AD.requirements(common.stamp(p), policy=POL)   # the I1 validator names the canonical tag: an invalid profile, TOPOLOGY
        self.assertEqual(AD.i2_problems(rec), [])
        self.assertEqual(rec['refusal']['class'], 'TOPOLOGY')
        self.assertFalse(rec['refusal']['numbers']['profile_valid'])
        self.assertIn("use 'objectstore.s3'", rec['refusal']['reason'])

    def test_an_evidence_id_suffix_segment_is_not_read(self):
        """Slot data only in a legacy '#slot:svc/slot' segment (latency.slot, slot.ops) and no segment.slots: TELEMETRY."""
        m = copy.deepcopy({k: v for k, v in W.world_measurement('large').items() if k != 'content_sha256'})
        (seg,) = m['segments']
        ss = seg.pop('slots')['svc-008/ds-minio-0']
        seg['evidence_id'] += '#slot:svc-008/ds-minio-0'
        seg['slot'] = {'ops': ss['ops']}
        seg['latency']['slot'] = ss['latency']
        seg['histogram_bounds_s']['slot'] = ss['histogram_bounds_s']
        seg['files_read'] = dict(seg['files_read'], **{'f09-test/legacy-slot.json': common.sha256_obj(ss)})
        seg['sha256'] = common.sha256_obj(seg['files_read'])
        m = common.stamp(m)
        rec = AD.requirements(W.world_profile('large'), m, policy=POL, target='svc-008/ds-minio-0')
        self.assertEqual(rec['refusal']['class'], 'TELEMETRY')
        self.assertFalse(rec['refusal']['numbers']['slot_histogram'])
        self.assertIn('segment.slots[svc-008/ds-minio-0]', rec['refusal']['reason'])

    def test_non_cumulative_le_maps_are_refused_telemetry(self):
        p, m, _ = build(L8, **DENSE)
        m = copy.deepcopy({k: v for k, v in m.items() if k != 'content_sha256'})
        lat = m['segments'][0]['slots']['svc-008/ds-minio-0']['latency']
        lat['0.01'] = lat['0.005'] - 1                    # a per-bucket (non-cumulative) count
        rec = AD.requirements(p, common.stamp(m), policy=POL)
        gates(self, rec)
        self.assertEqual(rec['refusal']['class'], 'TELEMETRY')
        self.assertIn('cumulative', rec['refusal']['reason'])
        n = rec['refusal']['numbers']
        self.assertFalse(n['measurement_valid'])
        self.assertGreaterEqual(n['measurement_problems'], 1)
        self.assertIn('slots.svc-008/ds-minio-0.latency', n['first_invalid_field'])
        self.assertNotIn('slot_p95_s', rec['mechanism']['params'])                 # nothing is read from an invalid measurement

    def test_a_malformed_measurement_is_a_quantified_refusal_on_every_world(self):
        """The base guarantee (test_base.TestEveryRefusalIsQuantified): a malformed measurement never raises."""
        for n in W.NAMES:
            m = {k: v for k, v in W.world_measurement(n).items() if k != 'content_sha256'}
            m['segments'] = [dict(m['segments'][0], target={'requests': [], 'errors': []})]
            for pol in (POL, None, {}):
                rec = AD.requirements(W.world_profile(n), common.stamp(m), W.world_overrides(n), policy=pol)
                gates(self, rec)
                self.assertEqual(rec['status'], 'REFUSED', n)
                self.assertTrue(rec['refusal']['numbers'], (n, rec['refusal']))
                if rec['target_eligibility']['eligible'] and W.world_profile(n)['world']['source'] == 'worldgen':
                    self.assertEqual(rec['refusal']['class'], 'TELEMETRY', n)
                    self.assertFalse(rec['refusal']['numbers']['measurement_valid'])

    def test_the_front_door_is_read_from_segment_target_and_services_from_segment_services(self):
        p, m, _ = build(L8, **DENSE)
        s = seg_of(m)
        M = f09.read_measurement(m, 'svc-008', 'ds-minio-0', 'svc-000')
        self.assertEqual(M['slot_ids'], [s['evidence_id']])
        self.assertEqual(M['fd_hist'].support_max(), ind_support_max(s['latency']['target']))
        self.assertEqual(M['fd_hist'].support_max(), DENSE['fd_tail_s'])           # structural: the variant's trim bound
        self.assertEqual(M['target_hist'].support_max(), ind_support_max(s['services']['svc-008']['latency']))
        self.assertEqual(sum(M['target_req']), sum(s['services']['svc-008']['requests']))
        self.assertEqual(M['slot'].n, sum(M['ops']))
        self.assertEqual(M['ops_by_kind'], {k: sum(v) for k, v in s['slots']['svc-008/ds-minio-0']['ops_by_kind'].items()})
        self.assertEqual(sum(M['ops_by_kind'].values()), sum(M['ops']))             # I1 1.5: kinds sum to ops


class TestDerivation(unittest.TestCase):
    """Per-slot measurements (tests/fixtures/families/f09) under the family fixture policy and test variants."""

    def test_large_dense_requirements(self):
        p, m, _ = build(L8, **DENSE)
        rec = run(L8, **DENSE)
        gates(self, rec, m)
        self.assertEqual(rec['status'], 'REQUIREMENTS')
        P = vals(rec)
        key = 'svc-008/ds-minio-0'
        rate, phi, cum, bounds = ind_slot(m, key)
        g = ind_gap(m, p)
        self.assertAlmostEqual(P['slot_op_rate_per_s'], rate, places=6)
        self.assertAlmostEqual(P['slot_ops_variance_inflation'], phi, places=6)
        self.assertEqual(P['scrape_gap_max_s'], g)
        self.assertEqual(P['effect_window_s'], p['durations']['fault_s'] - 2 * g)
        self.assertEqual(P['baseline_window_s'], p['durations']['baseline_s'] - g)
        self.assertEqual(P['effect_window_ops_eff'], ind_n_eff(rate, P['effect_window_s'], phi))
        self.assertEqual(P['baseline_window_ops_eff'], ind_n_eff(rate, P['baseline_window_s'], phi))
        assert_min_effect_invariant(self, P, m, key, lambda x0: 0.5 * x0)          # own fixture policy: 0.5 x slot.p95
        assert_effect_invariants(self, P, bounds)
        assert_budget_invariant(self, P)
        self.assertLessEqual(P['latency_ms'], P['latency_ms_max'])
        self.assertEqual(P['sufficient_ops'], N_SUFF)
        self.assertEqual(P['alpha_check'], ALPHA_CHECK)
        # structural: r3 I1 edges into svc-008 (ops_per_request, retries); the binding edge is the front-door route
        self.assertEqual(P['target_slot_ops_per_front_door_request'], ind_calls(p, 'svc-002', 'svc-008') + ind_calls(p, 'svc-003', 'svc-008'))
        self.assertEqual(P['caller_timeout_ms'], 1000)
        self.assertEqual(P['caller_retries_max'], 0)
        self.assertIn('topology edge retries', rec['mechanism']['params']['caller_retries_max']['source'])
        # I1 1.5 ops_by_kind: every kind is delayed (executor.go), so the measured coverage is 1 (mechanism constant)
        cov = rec['mechanism']['params']['coverage']
        self.assertEqual((cov['value'], cov['provenance']), (1.0, 'MEASURED'))
        obk = seg_of(m)['slots'][key]['ops_by_kind']
        for kind, xs in obk.items():
            self.assertAlmostEqual(P['slot_op_share_%s' % kind], sum(xs) / sum(seg_of(m)['slots'][key]['ops']), places=6)
        self.assertEqual(rec['mechanism']['moves'], {'slot_datastore_p95_delta_s': 'increase', 'target_http_p95_delta_s': 'increase'})
        x0 = rec['mechanism']['params']['slot_p95_s']
        self.assertEqual((x0['provenance'], x0['evidence_id'], x0['at']), ('MEASURED', seg_of(m)['evidence_id'], seg_of(m)['end']))
        b = rec['contract_bounds']['front_door_rps']
        self.assertEqual(b['class'], 'STATISTICAL_POWER')
        self.assertTrue(0 < b['lo'] <= P['front_door_rps'])                         # sufficient at the measured load

    def test_measures_and_safety_screens(self):
        rec = run(L8, **DENSE)
        P = vals(rec)
        ms = {x['id']: x for x in rec['measures']}
        self.assertEqual(sorted(ms), ['F09-M-EFFECT', 'F09-M-RECOVERY'])
        e, r = ms['F09-M-EFFECT'], ms['F09-M-RECOVERY']
        self.assertEqual((e['role'], e['direction'], e['window'], e['metric']), ('effect', 'increase', 'effect', 'slot_datastore_p95_delta_s'))
        self.assertEqual((r['role'], r['direction'], r['window']), ('recovery', 'decrease', 'recovery'))
        self.assertEqual((e['params']['min_effect_s'], e['params']['latency_ms'], e['params']['criterion_s']),
                         (P['min_effect_s'], P['latency_ms'], P['effect_criterion_s']))
        self.assertIn(e['params']['min_effect_binding'], ('policy', 'resolution_floor', 'noise_floor'))
        self.assertEqual((e['params']['service'], e['params']['slot']), ('svc-008', 'ds-minio-0'))
        self.assertEqual(r['params']['tolerance_s'], P['recovery_tolerance_s'])
        scr = {x['id']: x for x in rec['safety_screens']}
        self.assertEqual(scr['F09-S-CALLER-TIMEOUT']['limit'], {'op': '<=', 'value': P['latency_ms_max']})
        self.assertEqual(scr['F09-S-ACTUATOR-BOUNDS']['limit'], {'op': '<=', 'value': 10000})
        self.assertEqual(scr['F09-S-RETRY-GUARD']['metric'], 'downstream_retry_fraction')

    def test_checks_state_h0_h1_type_i_power_and_rules(self):
        S = run(L8, science=True, **DENSE)
        for name in ('effect', 'recovery'):
            c = S['checks'][name]
            for k in ('H0', 'H1', 'decision', 'type_I', 'INFEASIBLE', 'INCONCLUSIVE', 'meaning', 'direction'):
                self.assertTrue(c[k], (name, k))
        self.assertIn('<= min_effect_s', S['checks']['effect']['H0'])            # r6 non-inferiority: partial / no injection
        self.assertIn('latency_ms / 1000', S['checks']['effect']['H1'])
        self.assertEqual(S['checks']['effect']['direction'], 'increase')
        self.assertEqual(S['checks']['recovery']['direction'], 'decrease')
        self.assertIn('holds', S['checks']['recovery']['type_I'])
        h = S['checks']['holm']
        self.assertEqual(h['family'], ['effect', 'recovery'])
        self.assertEqual(h['controlled'], i3.CONTROLLED)
        self.assertEqual(h['prospective_alpha_per_check'], ALPHA_CHECK)

    def test_amplification_requirement_is_per_world(self):
        S = run(L8, science=True, **DENSE)
        a, P = S['amplification'], {k: v['value'] for k, v in S['params'].items()}
        self.assertEqual(a['status'], 'MEASUREMENT_REQUIRED')
        self.assertFalse(a['per_world'])
        self.assertEqual(a['request_rate_predicted'], 1.0)
        self.assertEqual(a['request_rate_if_timeouts_fired'], 1 + P['caller_retries_max'])
        self.assertGreater(a['internal_rate_ratio_guard'], 1.0)
        self.assertGreater(a['target_concurrency_predicted'], 1.0)
        self.assertIn('latency_ms %d on svc-008/ds-minio-0' % P['latency_ms'], a['requirement'])

    def test_refusal_sample_insufficiency(self):
        pv = F.profile_variant(F.arena_profile('large'), durations={'fault_s': 120})
        p, m, _ = build(L8, profile=pv)
        rec = run(L8, profile=pv)
        gates(self, rec, m)
        self.assertEqual(rec['refusal']['class'], 'STATISTICAL_POWER')
        n = rec['refusal']['numbers']
        rate, phi, _, _ = ind_slot(m, 'svc-008/ds-minio-0')
        T_w = 120 - 2 * ind_gap(m, p)
        self.assertEqual(n['effect_window_s'], T_w)
        self.assertEqual(n['n_effect'], ind_n_eff(rate, T_w, phi))
        self.assertLess(n['n_effect'], N_SUFF)
        self.assertEqual(n['n_sufficient'], N_SUFF)
        self.assertNotIn('latency_ms', rec['mechanism']['params'])

    def test_refusal_caller_timeout_budget(self):
        rec = run(L30, **DENSE)                    # svc-030 sits behind many more sync call paths than svc-008
        gates(self, rec)
        self.assertEqual(rec['refusal']['class'], 'MECHANISM')
        n, P = rec['refusal']['numbers'], vals(rec)
        self.assertGreater(n['latency_ms'], n['latency_ms_max'])
        self.assertEqual(n['latency_ms_max'], P['latency_ms_max'])
        assert_budget_invariant(self, P)
        self.assertGreater(n['callee_slot_ops_per_request'], vals(run(L8, **DENSE))['target_slot_ops_per_front_door_request'])

    def test_absolute_policy_minimum_effect(self):
        p, m, _ = build(L8, **DENSE)
        rec = run(L8, pol='absolute_50ms', **DENSE)
        gates(self, rec)
        P = vals(rec)
        self.assertEqual(rec['mechanism']['params']['min_effect_policy_term_s']['provenance'], 'DECLARED')
        assert_min_effect_invariant(self, P, m, 'svc-008/ds-minio-0', lambda x0: 0.05)   # own fixture policy: absolute 0.05 s
        self.assertGreaterEqual(P['min_effect_s'], vals(run(L8, **DENSE))['min_effect_s'])   # a larger policy term never lowers b

    def test_unseen_non_preset_topology(self):
        p, m, _ = build(UC)
        rec = run(UC)
        gates(self, rec, m)
        P, n = vals(rec), rec['refusal']['numbers']
        self.assertEqual(rec['refusal']['class'], 'STATISTICAL_POWER')
        rate, phi, _, _ = ind_slot(m, 'catalog/blobs')
        g = ind_gap(m, p)
        self.assertEqual(P['scrape_gap_max_s'], g)
        self.assertEqual(n['effect_window_s'], p['durations']['fault_s'] - 2 * g)
        self.assertEqual(n['n_effect'], ind_n_eff(rate, n['effect_window_s'], phi))
        self.assertLess(min(n['n_effect'], n['n_baseline'], n['n_measurement_eff']), N_SUFF)
        # I1 edge timeout_ms: gateway -> catalog (structural 800 ms) binds the policy-free delay bound
        self.assertEqual(P['caller_timeout_ms'], 800)
        self.assertIn('gateway->catalog', rec['mechanism']['params']['caller_timeout_ms']['source'])
        assert_budget_invariant(self, P)
        self.assertEqual(rec['mechanism']['params']['coverage']['provenance'], 'MEASURED')

    def test_i1_edge_retries_and_ops_per_request_are_used(self):
        mv = {'value': 3.0, 'provenance': 'MEASURED', 'source': 'Gate-A downstream_calls_total / caller requests (SYNTHETIC)',
              'evidence_id': 'fixture-large/healthy', 'at': '2026-11-03T23:55:00Z'}
        rt = {'value': 3, 'provenance': 'DECLARED', 'source': 'worldgen service config retry_budget (SYNTHETIC)'}
        base = F.arena_profile('large')
        pv = F.profile_variant(base, edges={('svc-002', 'svc-008'): {'ops_per_request': mv, 'retries': rt}})
        rec = run(L8, profile=pv, **DENSE)
        gates(self, rec)
        P = vals(rec)
        self.assertEqual(P['target_slot_ops_per_front_door_request'], 3 + ind_calls(base, 'svc-003', 'svc-008'))
        assert_budget_invariant(self, P)
        self.assertLess(P['latency_ms_max'], vals(run(L8, **DENSE))['latency_ms_max'])   # more calls per request: a tighter bound
        self.assertEqual(P['caller_retries_max'], 3)
        if rec['status'] == 'REFUSED':
            self.assertEqual(rec['refusal']['class'], 'MECHANISM')
            self.assertGreater(rec['refusal']['numbers']['latency_ms'], rec['refusal']['numbers']['latency_ms_max'])
        S = run(L8, profile=pv, science=True, **DENSE)
        self.assertEqual(S['amplification']['request_rate_if_timeouts_fired'], 4)

    def test_runtime_control_false_refuses_executor(self):
        pv = F.profile_variant(F.arena_profile('large'), services={'svc-008': {'runtime_control': {
            'value': False, 'provenance': 'MEASURED', 'source': 'runtime control endpoint probe failed (SYNTHETIC)',
            'evidence_id': 'fixture-large/healthy'}}})
        rec = run(L8, profile=pv, **DENSE)
        gates(self, rec)
        self.assertEqual((rec['refusal']['class'], rec['refusal']['numbers']['runtime_control']), ('EXECUTOR', False))
        S = run(L8, science=True, **DENSE)
        self.assertEqual(S['runtime_control']['provenance'], 'DECLARED')            # the I1 services[].runtime_control record
        self.assertIn('topology runtime_control', S['runtime_control']['source'])

    def test_a_missing_caller_timeout_is_named_off_worldgen(self):
        pv = F.profile_variant(W.world_profile('unseen'), drop=[('gateway', 'catalog', 'timeout_ms')])
        S = run(UC, profile=pv, science=True)
        mech = [r for r in S['refusals'] if r['class'] == 'MECHANISM']
        self.assertEqual(mech[0]['numbers']['edges_missing_timeout'], 1)
        self.assertIn('gateway->catalog', mech[0]['reason'])
        self.assertEqual(S['refusals'][0]['class'], 'EXECUTOR')                     # discovery world

    def test_policy_missing_entry_or_unsupported_form_refuses_policy(self):
        for pol, present in ((None, False), ('none', False), ('nominal', True)):
            p, m, _ = build(L8, pol=pol, **DENSE)
            rec = run(L8, pol=pol, **DENSE)
            gates(self, rec, m)
            self.assertEqual(rec['status'], 'REFUSED', pol)
            self.assertEqual(rec['refusal']['class'], 'POLICY', pol)            # iface 1.4 (not STATISTICAL_POWER + 'POLICY:')
            self.assertIn(ENTRY, rec['refusal']['reason'])
            n, P = rec['refusal']['numbers'], vals(rec)
            self.assertEqual(n['f09_entry_present'], present, pol)
            self.assertEqual((n['slot_p95_s'], n['latency_ms_max']), (P['slot_p95_s'], P['latency_ms_max']), pol)   # policy-free facts
            for k in ('latency_ms', 'effect_criterion_s', 'min_effect_s', 'alpha_check', 'sufficient_ops'):
                self.assertNotIn(k, P, (pol, k))
            for x in rec['measures']:
                self.assertEqual(x['params']['policy_entry_missing'], ENTRY, pol)
            self.assertNotIn('contract_bounds', rec)
        nom = run(L8, pol='nominal', **DENSE)
        self.assertIn("baseline_quantity 'mechanism.nominal_effect.slot_datastore_p95_delta_s'", nom['refusal']['reason'])
        self.assertFalse(nom['refusal']['numbers']['entry_form_supported'])

    def test_an_invalid_policy_refuses_policy(self):
        bad = copy.deepcopy(POL)
        bad['power'] = 1.5                                                           # content_sha256 no longer matches either
        rec = run(L8, pol=bad, **DENSE)
        gates(self, rec)
        self.assertEqual((rec['refusal']['class'], rec['refusal']['numbers']['policy_valid']), ('POLICY', False))
        self.assertGreater(rec['refusal']['numbers']['policy_problems'], 0)

    def test_policy_kwarg_alpha_and_power_come_from_the_policy(self):
        loose = F.restamp_policy(POL, alpha=0.1, family_wise=dict(POL['family_wise'], alpha=0.1), power=0.9)
        a, b = run(L8, **DENSE), run(L8, pol=loose, **DENSE)
        self.assertEqual(vals(a)['alpha_check'], 0.025)                              # policy constants: min(0.05, 0.05 / 2)
        self.assertEqual(vals(b)['alpha_check'], 0.05)                               # min(0.1, 0.1 / 2)
        self.assertEqual((vals(a)['sufficient_ops'], vals(b)['sufficient_ops']), (86, 72))
        self.assertEqual(b['measures'][0]['params']['power'], 0.9)
        self.assertEqual(b['mechanism']['params']['alpha_check']['at'], F.POLICY_DECLARED_AT)

    def test_v1_values_never_govern(self):
        P = vals(run(L8, **DENSE))
        self.assertNotEqual(P['latency_ms'], f09.V1_REFERENCE['latency_ms'])
        self.assertNotEqual(P['effect_criterion_s'], f09.V1_REFERENCE['criterion_s'])
        self.assertNotEqual(P['min_effect_s'], f09.V1_REFERENCE['criterion_s'])
        self.assertFalse(f09.V1_REFERENCE['governing'])

    def test_deterministic(self):
        self.assertEqual(run(UC), run(UC))
        self.assertEqual(run(L8, science=True, **DENSE), run(L8, science=True, **DENSE))

    def test_target_defaults_to_the_slot_the_measurement_carries(self):
        p = F.arena_profile('large')
        m = F.slot_measurement('large', 'svc-030', 'ds-minio-0', p, scale=3)
        S = AD.science(p, m, policy=POL)
        self.assertEqual(S['target']['service'], 'svc-008')     # the shared segment carries slots for both users
        self.assertEqual(AD.science(p, m, policy=POL, target='svc-030/ds-minio-0')['target']['service'], 'svc-030')

    def test_degraded_inputs_are_quantified_refusals(self):
        """LEAD ruling: a measurement of another world profile, an invalid world profile, a non-eligible requested target and a
        measurement that is not sealed evidence are degraded data inputs, refused with numbers; only wrong Python types raise."""
        p = F.arena_profile('large')
        other = F.slot_measurement('unseen', 'catalog', 'blobs')
        rec = AD.requirements(p, other, policy=POL)                     # measures another profile: TELEMETRY, F04's numbers
        gates(self, rec)
        n = rec['refusal']['numbers']
        self.assertEqual(rec['refusal']['class'], 'TELEMETRY')
        self.assertEqual((n['matching_profile_refs'], n['required_matching_profile_refs']), (0, 1))
        self.assertEqual((n['measurement_profile_sha256'], n['profile_sha256']), (other['world_profile']['sha256'], p['content_sha256']))
        self.assertNotIn('slot_p95_s', rec['mechanism']['params'])
        rec = AD.requirements(p, None, policy=None, target='svc-001/ds-minio-0')   # not an eligible target: TOPOLOGY
        gates(self, rec)
        self.assertEqual(rec['refusal']['class'], 'TOPOLOGY')
        self.assertEqual((rec['refusal']['numbers']['requested_target_eligible'], rec['refusal']['numbers']['eligible_targets']), (False, 2))
        m = copy.deepcopy({k: v for k, v in F.slot_measurement('large', 'svc-008', 'ds-minio-0', p).items() if k != 'content_sha256'})
        m['stage']['sealed_at'] = '2026-11-03T23:54:00Z'          # a segment ending after its seal is not sealed evidence
        rec = AD.requirements(p, common.stamp(m), policy=POL)
        gates(self, rec)
        self.assertEqual(rec['refusal']['class'], 'TELEMETRY')
        self.assertIn('after the stage seal', rec['refusal']['reason'])
        self.assertEqual((rec['refusal']['numbers']['segments_after_seal'], rec['refusal']['numbers']['seconds_after_seal']), (1, 60.0))

    def test_an_invalid_world_profile_is_a_topology_refusal(self):
        p = W.world_profile('large')
        no_services = dict(copy.deepcopy(p), services=[])
        tampered = dict(copy.deepcopy(p), content_sha256='0' * 64)
        for bad, wid in ((no_services, p['world']['world_id']), (tampered, p['world']['world_id']), ({}, 'invalid-world-profile')):
            for m in (None, W.world_measurement('large')):
                rec = AD.requirements(bad, m, policy=POL)
                self.assertEqual(AD.i2_problems(rec), [])
                self.assertEqual((rec['status'], rec['refusal']['class']), ('REFUSED', 'TOPOLOGY'))
                n = rec['refusal']['numbers']
                self.assertFalse(n['profile_valid'])
                self.assertGreaterEqual(n['profile_problems'], 1)
                self.assertGreaterEqual(n['invalid_fields'], 1)
                self.assertTrue(n['first_invalid_field'])
                sha = common.sha256_obj({k: v for k, v in bad.items() if k != 'content_sha256'})
                self.assertEqual((rec['world_profile']['sha256'], n['profile_sha256']), (sha, sha))   # what was supplied
                self.assertEqual(rec['requirements_id'], '%s.F09' % wid)
        self.assertIn('services', AD.requirements(no_services)['refusal']['numbers']['first_invalid_field'])

    def test_only_wrong_python_types_raise(self):
        p, m = W.world_profile('large'), W.world_measurement('large')
        for kw in ({'world_profile': [p]}, {'world_profile': p, 'measurement': 'm'}, {'world_profile': p, 'policy': 'r6'},
                   {'world_profile': p, 'overrides': 3}, {'world_profile': p, 'measurement': m, 'target': 8}):
            wp = kw.pop('world_profile')
            with self.assertRaises(TypeError):
                AD.requirements(wp, **kw)


class TestHelpers(unittest.TestCase):
    """Module helpers on literal inputs (not fixture series)."""

    def test_order_statistic_bounds(self):
        for n, a in ((86, 0.0125), (200, 0.05), (1000, 0.1)):
            k = f09.p95_rank(n)
            ph, pl = f09.p_hi(n, a), f09.p_lo(n, a)
            self.assertLessEqual(f09.binom_cdf(n, ph, k - 1), a + 1e-9)
            self.assertLessEqual(1 - f09.binom_cdf(n, pl, k - 1), a + 1e-9)
            self.assertLess(pl, 0.95)
            self.assertGreater(ph, 0.95)
        self.assertEqual(f09.n_sufficient(0.0125), 86)
        self.assertEqual(f09.n_sufficient(0.025), 72)

    def test_histogram_cumulative_and_full_widths(self):
        cum = {'0.005': 289, '0.01': 352, '0.025': 360, '+Inf': 360}
        h = f09.Hist(cum, [0.005, 0.01, 0.025, 0.05])
        self.assertAlmostEqual(h.quantile(0.95), ind_p95(cum))
        self.assertEqual(h.bucket_at(0.95), (0.005, 0.01))
        self.assertEqual(h.support_max(), ind_support_max(cum))
        self.assertEqual(h.lower_edge_of(0.055), 0.05)
        self.assertEqual(h.bucket_at(1.01)[1], math.inf)
        self.assertEqual(f09.upper_edge_of(h, 0.011), 0.025)
        self.assertEqual(f09.upper_edge_of(h, 0.01), 0.01)
        self.assertAlmostEqual(f09.width_at(h, 0.03), 0.025)
        self.assertEqual(f09.width_at(h, 0.06), math.inf)

    def test_dispersion_and_rate_floor(self):
        self.assertEqual(f09.dispersion([5, 5, 5, 5])[0], 1.0)
        for xs in ([1, 9, 1, 9, 1, 9], [3, 5, 4, 8, 2, 6, 7, 5]):
            self.assertAlmostEqual(f09.dispersion(xs)[0], ind_phi(xs))
        r = f09.rate_needed(86, 150.0, 1.3, 0.84)
        self.assertGreaterEqual(f09.planned_count(r * 1.000001, 150.0, 1.3, 0.84), 86)
        self.assertLess(f09.planned_count(r * 0.99, 150.0, 1.3, 0.84), 86)


if __name__ == '__main__':
    unittest.main()
