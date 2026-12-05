"""F08 F-RABBIT-CONSUMER-SLOWDOWN: I2 requirements(world_profile, measurement, overrides, *, policy) and the family design (C-F08).
Offline, stdlib only, deterministic.

  cd ops/factory && nice -n 19 python3 -I -B -m unittest discover -s v2/tests -p 'test_f08.py'

Worlds: the shared I1 fixture views small / large / unseen (worlds.world_profile / world_measurement / world_overrides; gen-c
7b479c5: handler_s is the per-window SUM, queues carry consumer_concurrency) plus deterministic, re-stamped patches of them
(tests/fixtures/families/f08/variants.json), and the r3 extra world unseen-bursty (batch arrivals, measured dispersion ~ 53).
Policies are family-owned fixtures ({note, policy}, the F03 shape): science-policy.json (SYNTHETIC DRAFT, ratio-form minimum effect
0.5) and science-policy-nominal.json (a FROZEN copy of the shape of Workstream A's entry: 0.5 x mechanism.nominal_effect). Lead
ruling (round 3): no test asserts on the content of science_policy.default_policy(); exactly one runs the hook against it and
asserts only i2_problems == [].
"""
import copy
import json
import math
import os
import random
import statistics
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
OPS_FACTORY = os.path.dirname(os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, OPS_FACTORY)
sys.path.insert(0, HERE)
import worlds as W  # noqa: E402
from v2 import common, derive, science_policy as sp  # noqa: E402
from v2.families import base, f08, registry  # noqa: E402
from v2.iface import _v, derivation, fault, metrics  # noqa: E402

FIX = os.path.join(os.path.dirname(HERE), 'fixtures', 'families', 'f08')
with open(os.path.join(FIX, 'science-policy.json')) as _fh:
    POLICY = json.load(_fh)['policy']
with open(os.path.join(FIX, 'science-policy-nominal.json')) as _fh:
    NOMINAL = json.load(_fh)['policy']
with open(os.path.join(FIX, 'variants.json')) as _fh:
    VARIANTS = json.load(_fh)
AD = registry.get('F08')
QKEY = 'mailer/notifications'
QSEG = 'fixture-unseen/healthy'                    # evidence_id = exactly the I1 segment id (review MAJOR-2)
QSEL = 'slots["%s"]' % QKEY                       # the selector (evidence_key, iface 1.11)
CI = 0.95                                           # the fixture policy's frozen design note ci_level
ENTRY = ('F08', 'slot_queue_consume_rate_ratio')


def world(n):
    return W.world_profile(n), W.world_measurement(n), W.world_overrides(n)


def _match(e, s):
    return all(e.get(k) == v for k, v in s.items())


def variant(name):
    """(profile, measurement, overrides) of a variant: patched, re-stamped, the measurement re-pointed at the patched profile."""
    var = VARIANTS['variants'][name]
    wp, m, ov = world(var['base'])
    docs = {'profile': wp, 'measurement': m}
    for op in var['patch']:
        cur = docs[op['target']]
        for st in op['path'][:-1]:
            cur = [e for e in cur if _match(e, st)][0] if isinstance(st, dict) else cur[st]
        last = op['path'][-1]
        if 'drop_keys' in op:  # a map (I1 rev 1.2 segment.slots, a queue slot): drop its keys
            cur[last] = {k: v for k, v in cur[last].items() if k not in op['drop_keys']}
        elif 'drop' in op:
            cur[last] = [e for e in cur[last] if not _match(e, op['drop'])]
        elif 'fill' in op:
            cur[last] = [op['fill']] * len(cur[last])
        else:
            cur[last] = op['value']
    for seg in m.get('segments') or []:   # iface 1.7: arrival_counts[i] = consumed[i] + depth[i] - depth[i-1] (i >= 1) after a patch
        for ss in (seg.get('slots') or {}).values():
            if ss.get('kind') == 'queue' and all(k in ss for k in ('arrival_counts', 'consumed', 'depth')):
                d, c = ss['depth'], ss['consumed']
                ss['arrival_counts'] = [ss['arrival_counts'][0]] + [c[i] + d[i] - d[i - 1] for i in range(1, len(d))]
    wp = common.stamp(wp)
    m = common.stamp(dict(m, world_profile=_v.ref(wp)))
    return wp, m, ov


def restamp(p):
    return common.stamp({k: v for k, v in p.items() if k != 'content_sha256'})


def with_entry(p, **kw):
    p = copy.deepcopy(p)
    p['minimum_effect'][ENTRY[0]][ENTRY[1]].update(kw)
    return restamp(p)


def a_form_policy():
    """The family-owned frozen policy in Workstream A's form (0.5 x mechanism.nominal_effect.slot_queue_consume_rate_ratio)."""
    return copy.deepcopy(NOMINAL)


def rabbit(des):
    (c,) = [c for c in des['candidates'] if c['technology'] in f08.TECH_TAGS]
    return c


def failed(c):
    return [k['id'] for k in c['checks'] if not k['ok']]


def steady():
    """unseen with the family-owned steady queue series (variants.json 'steady'): the derived-path tests run on it, so no derived
    number depends on the shared fixture window draws (anti-churn rule)."""
    return variant('unseen-steady')


def unseen_inputs(m=None):
    """Independent recomputation of the queue inputs from an I1 segment (handler_s = per-window SUM); default unseen-steady."""
    s = (m or steady()[1])['segments'][0]
    q = s['slots'][QKEY]
    arr = [q['consumed'][i] + q['depth'][i] - q['depth'][i - 1] for i in range(1, len(q['depth']))]
    T0 = (len(q['depth']) - 1) * s['step_s']
    h = sum(q['handler_s']) / sum(q['consumed'])
    D = max(1.0, derive.dispersion(arr) * derive.autocorr_tau(arr)[0], derive.dispersion(q['consumed']) * derive.autocorr_tau(q['consumed'])[0])
    n = len(q['consumed'])
    se = math.sqrt(sum((x - h * c) ** 2 for x, c in zip(q['handler_s'], q['consumed'])) / (n - 1) / n) / statistics.mean(q['consumed'])
    zz = statistics.NormalDist().inv_cdf(0.975)
    return {'n_a': sum(arr), 'T0': T0, 'h': h, 'D': D, 'b_q': max(q['depth']), 'm': statistics.mean(q['depth']),
            'h_lo': max(h - zz * se, 1e-6), 'h_hi': h + zz * se, 'h_se': se, 'q': q, 'seg': s}


class TestShippedWorlds(unittest.TestCase):
    def test_every_world_passes_the_i2_gates_under_every_policy(self):
        for n in W.NAMES + ('unseen-bursty',):
            for p in (None, POLICY, NOMINAL):
                req = AD.requirements(*world(n), policy=p)
                self.assertEqual(AD.i2_problems(req), [], (n, p and p['policy_id']))
                self.assertEqual(fault.validate(req), [], (n, p and p['policy_id']))
                self.assertEqual(req['world_profile'], _v.ref(W.world_profile(n)))
                self.assertEqual(req['produced_at'], W.world_profile(n)['produced_at'])
                self.assertEqual(req['requirements_id'], '%s.F08' % W.world_profile(n)['world']['world_id'])

    def test_small_refuses_topology_quantified(self):
        req = AD.requirements(*world('small'), policy=POLICY)
        self.assertEqual((req['family'], req['actuator'], req['status']), ('F08', 'F-RABBIT-CONSUMER-SLOWDOWN', 'REFUSED'))
        self.assertEqual(req['refusal']['class'], 'TOPOLOGY')
        self.assertEqual(req['refusal']['numbers'], {'queue_slots': 1, 'rabbitmq_queue_slots': 0})
        self.assertEqual(req['target_eligibility']['eligible'], [])
        (ex,) = req['target_eligibility']['excluded']
        self.assertEqual(ex['service'], 'svc-003')
        self.assertIn('queue.kafka', ex['reason'])
        self.assertNotIn('delay_ms', req['mechanism']['params'])

    def test_large_refuses_the_three_replica_consumer_quantified(self):
        des = AD.design(*world('large'), policy=POLICY)
        self.assertEqual(des['status'], 'REFUSED')
        r = des['refusal']
        self.assertEqual(r['class'], 'EXECUTOR')
        self.assertTrue(r['reason'].startswith('E1-SINGLE-TARGET-POD jobs/svc-036'))
        self.assertEqual(r['numbers']['replicas'], 3)
        c = rabbit(des)
        # independent of the executor limit, the mechanism also refuses: the unaffected pods alone outrun the arrivals
        self.assertEqual(failed(c), ['E1-SINGLE-TARGET-POD', 'M1-UNAFFECTED-CAPACITY'])
        q = W.world_measurement('large')['segments'][0]['slots']['svc-036/jobs']
        h = sum(q['handler_s']) / sum(q['consumed'])                    # handler_s is the per-window SUM
        self.assertAlmostEqual(c['inputs']['handler_s']['value'], h, places=6)
        self.assertAlmostEqual(h, q['handler_mean_s'], places=5)
        self.assertAlmostEqual(r['numbers']['unaffected_capacity_per_s'], 2 / h, places=4)  # 2 unaffected pods x c 1 / h
        self.assertGreater(r['numbers']['unaffected_capacity_per_s'], r['numbers']['arrival_per_s'])
        req = AD.requirements(*world('large'), policy=POLICY)
        self.assertEqual(req['status'], 'REFUSED')
        self.assertEqual(sorted(e['service'] for e in req['target_eligibility']['excluded']), ['svc-026', 'svc-033', 'svc-036'])

    def test_shipped_unseen_derives_with_the_ratio_handler_estimator(self):
        """Status pinned; numbers recomputed or bounded. gen-c 98a8e61: the queue series are simulated through a FIFO consumer
        pool (arrivals = consumed + depth increase exactly) with exponential service times."""
        args = world('unseen')
        q = args[1]['segments'][0]['slots'][QKEY]
        arr = [q['consumed'][i] + q['depth'][i] - q['depth'][i - 1] for i in range(1, len(q['depth']))]
        self.assertEqual(arr, q['arrival_counts'][1:])                      # conservation holds in the fixture
        req = AD.requirements(*args, policy=POLICY)
        self.assertEqual((req['status'], req['refusal'], AD.i2_problems(req)), ('REQUIREMENTS', None, []))
        c = rabbit(AD.design(*args, policy=POLICY))
        u = unseen_inputs(args[1])
        self.assertAlmostEqual(c['inputs']['arrival_dispersion']['value'], u['D'], places=6)
        # C-F07 finding: the handler bounds are the ratio-estimator CI, never the max / min of the per-window means
        self.assertAlmostEqual(c['inputs']['handler_hi_s']['value'], u['h_hi'], places=6)
        self.assertAlmostEqual(c['inputs']['handler_lo_s']['value'], u['h_lo'], places=6)
        per = [x / k for x, k in zip(q['handler_s'], q['consumed']) if k > 0]
        self.assertLess(c['inputs']['handler_hi_s']['value'], max(per))
        x = c['derived']
        self.assertGreaterEqual(x['power_at_mde'], 0.8)
        self.assertLessEqual(x['fault_duration_min_s'], args[0]['durations']['fault_s'])
        self.assertLessEqual(x['recovery_observation_s'], args[0]['durations']['recovery_timeout_s'])

    def test_unseen_steady_derives_the_slowdown_from_the_consume_rate_model(self):
        req = AD.requirements(*steady(), policy=POLICY)
        self.assertEqual(req['status'], 'REQUIREMENTS')
        self.assertIsNone(req['refusal'])
        self.assertEqual(req['target_eligibility']['eligible'], [{'service': 'mailer', 'slot': 'notifications', 'kind': 'rabbitmq'}])
        c = rabbit(AD.design(*steady(), policy=POLICY))
        x = c['derived']
        u = unseen_inputs()
        lam_lo, lam_hi = f08.quasi_garwood(u['n_a'], u['T0'], u['D'], CI)
        self.assertAlmostEqual(c['inputs']['arrival_rate_per_s']['value'], u['n_a'] / u['T0'], places=6)
        self.assertEqual(c['inputs']['arrival_rate_per_s']['evidence_id'], QSEG)
        ev = c['inputs']['arrival_rate_per_s']
        self.assertEqual(ev['evidence_key'], QSEL)                         # iface 1.11 evidence_key (no source-text selector)
        self.assertNotIn('evidence_key', ev['source'])
        self.assertAlmostEqual(c['inputs']['arrival_dispersion']['value'], u['D'], places=6)
        self.assertEqual(c['inputs']['handler_s']['provenance'], 'MEASURED')
        self.assertEqual(c['inputs']['consumer_concurrency']['value'], 1)
        self.assertEqual(c['inputs']['consumer_concurrency']['provenance'], 'DECLARED')   # I1 1.2 queue_slots[].consumer_concurrency
        self.assertIn('prefetch', c['inputs']['consumer_concurrency']['source'])
        # ratio-form minimum effect rho_m = 0.5: the injection reaches mu_f <= 0.5 lambda_lo with the smaller handler time h_lo
        v = 0.5
        d_exact = 1 / (v * lam_lo) - u['h_lo']
        self.assertEqual(x['delay_ms'], math.floor(d_exact * 1000) + 1)
        self.assertLessEqual(x['nominal_ratio'], v + 1e-9)
        self.assertAlmostEqual(x['r1_handler_delta_min_s'], x['delay_ms'] / 1000.0 - 0.001, places=6)   # steady: sigma 0, d - res
        # the consume-ratio criterion and power, recomputed: offset = ceil_step(h_hi + d), X = fault - offset, span X - max gap
        step, gap, T_f = u['seg']['step_s'], max(u['seg']['scrape']['gaps_s'] + [u['seg']['step_s']]), 240.0
        off = step * math.ceil((u['h_hi'] + x['delay_ms'] / 1000.0) / step - 1e-9)
        Xc = T_f - off - gap
        self.assertEqual((x['effect_offset_s'], x['effect_window_s'], x['effect_counter_span_s']), (off, T_f - off, Xc))
        a_i = 0.025
        se0 = math.sqrt(u['D'] / (lam_lo * Xc) + u['D'] / (lam_lo * 300))
        c_R = 1 - derive.z(1 - a_i) * se0
        se1 = math.sqrt(u['D'] * v / (lam_lo * Xc) + u['D'] * v * v / (lam_lo * 300))
        self.assertAlmostEqual(x['criterion_ratio'], c_R, places=6)
        self.assertAlmostEqual(x['power_at_mde'], statistics.NormalDist().cdf((c_R - v) / se1), places=6)
        self.assertGreaterEqual(x['power_at_mde'], 0.8)
        # the shortest powered fault: within the world's fault, and one scrape step shorter loses the power (minimality)
        self.assertLessEqual(x['fault_duration_min_s'], T_f)
        Xm = x['fault_duration_min_s'] - step - off - gap
        if Xm > 0:
            se0m = math.sqrt(u['D'] / (lam_lo * Xm) + u['D'] / (lam_lo * 300))
            se1m = math.sqrt(u['D'] * v / (lam_lo * Xm) + u['D'] * v * v / (lam_lo * 300))
            self.assertLess(statistics.NormalDist().cdf((1 - derive.z(1 - a_i) * se0m - v) / se1m), 0.8)
        self.assertGreaterEqual(x['recovery_judged_samples'], 2)
        self.assertNotIn(x['delay_ms'], f08.V1_REFERENCE['ladder_delay_ms'])
        params = req['mechanism']['params']
        self.assertEqual(params['delay_ms']['value'], x['delay_ms'])
        self.assertEqual(params['criterion_ratio']['value'], round(c_R, 6))
        self.assertEqual(req['mechanism']['moves'], f08.MOVES)

    def test_large_world_with_one_consumer_pod_derives_its_own_numbers(self):
        des = AD.design(*variant('large-single-replica'), policy=POLICY)
        self.assertEqual(des['status'], 'DERIVED')
        x = rabbit(des)['derived']
        u = rabbit(AD.design(*steady(), policy=POLICY))['derived']
        self.assertEqual(x['effect_offset_s'] % 15.0, 0.0)  # whole 15 s scrape steps
        self.assertNotEqual((x['delay_ms'], x['criterion_ratio'], x['drain_s']), (u['delay_ms'], u['criterion_ratio'], u['drain_s']))
        self.assertEqual(AD.i2_problems(AD.requirements(*variant('large-single-replica'), policy=POLICY)), [])

    def test_a_longer_fault_tightens_the_criterion_at_the_same_delay(self):
        x = rabbit(AD.design(*variant('unseen-long-fault'), policy=POLICY))['derived']
        u = rabbit(AD.design(*steady(), policy=POLICY))['derived']
        self.assertEqual(x['delay_ms'], u['delay_ms'])
        self.assertGreater(x['criterion_ratio'], u['criterion_ratio'])  # less noise: a criterion nearer 1
        self.assertGreater(x['power_at_mde'], u['power_at_mde'])


class TestHandlerSum(unittest.TestCase):
    """Lead ruling: handler_s is the per-window SUM; the mean is sum handler_s / sum consumed (the F07 bug read it as a mean)."""

    def test_the_handler_mean_is_the_sum_over_the_consumed(self):
        u = unseen_inputs()
        c = rabbit(AD.design(*steady(), policy=POLICY))
        self.assertAlmostEqual(c['inputs']['handler_s']['value'], u['h'], places=6)
        self.assertAlmostEqual(u['h'], u['q']['handler_mean_s'], places=5)
        self.assertAlmostEqual(c['inputs']['handler_lo_s']['value'], u['h_lo'], places=6)
        self.assertAlmostEqual(c['inputs']['handler_hi_s']['value'], u['h_hi'], places=6)
        # NOT the consumed-weighted mean of the sums (the pre-ruling formula): that is ~ consumed per window times too large
        wrong = sum(x * w for x, w in zip(u['q']['handler_s'], u['q']['consumed'])) / sum(u['q']['consumed'])
        self.assertGreater(wrong / c['inputs']['handler_s']['value'], 10)
        self.assertAlmostEqual(c['inputs']['consumer_capacity_per_s']['value'], 1 / u['h'], places=5)

    def test_a_mean_valued_handler_series_is_refused_with_numbers(self):
        r = AD.design(*variant('unseen-handler-mean-convention'), policy=POLICY)['refusal']
        self.assertEqual(r['class'], 'TELEMETRY')
        self.assertTrue(r['reason'].startswith('L3-HANDLER-SUM'))
        self.assertAlmostEqual(r['numbers']['handler_mean_s'], 1.111111, places=6)
        self.assertLess(r['numbers']['handler_mean_from_sums_s'], 0.1 * r['numbers']['handler_mean_s'])


class TestPolicyKwarg(unittest.TestCase):
    def test_the_hook_takes_policy_as_a_keyword(self):
        with self.assertRaises(TypeError):
            AD.requirements(*steady(), POLICY)  # the I2 hook signature is (wp, measurement, overrides, *, policy)
        self.assertEqual(derivation.validate_policy(POLICY), [])

    def test_alpha_power_and_mde_come_from_the_policy(self):
        p = restamp(dict(copy.deepcopy(POLICY), family_wise=dict(POLICY['family_wise'], alpha=0.02), alpha=0.02, power=0.9))
        x = rabbit(AD.design(*variant('unseen-long-fault'), policy=p))['derived']
        self.assertAlmostEqual(x['alpha_i'], 0.01)
        self.assertGreaterEqual(x['power_at_mde'], 0.9)
        y = rabbit(AD.design(*steady(), policy=with_entry(POLICY, value=0.4)))['derived']
        self.assertEqual(y['mde_ratio'], 0.4)
        self.assertGreater(y['delay_ms'], rabbit(AD.design(*steady(), policy=POLICY))['derived']['delay_ms'])

    def test_workstream_a_nominal_form_is_read(self):
        p = a_form_policy()
        self.assertEqual(derivation.validate_policy(p), [])
        r = AD.design(*steady(), policy=p)['refusal']     # 240 s: half the nominal decrease is not powered (needs a longer fault)
        self.assertTrue(r['reason'].startswith('P1-EFFECT-POWER'))
        self.assertTrue(r['numbers']['fault_s_needed'] == -1 or r['numbers']['fault_s_needed'] > r['numbers']['fault_s'])
        des = AD.design(*variant('unseen-long-fault'), policy=p)
        self.assertEqual(des['status'], 'DERIVED', des['refusal'])
        self.assertEqual((des['policy']['kind'], des['policy']['v']), ('nominal', 0.5))
        x = rabbit(des)['derived']
        self.assertAlmostEqual(x['mde_ratio'], 1 - 0.5 * (1 - x['nominal_ratio']), places=6)
        self.assertGreaterEqual(x['power_at_mde'], 0.8)
        # the smallest powered delay: one millisecond less loses the power (steady series: R1 separates at any delay)
        u = unseen_inputs()
        if x['delay_ms'] > 1:
            lam_lo = f08.quasi_garwood(u['n_a'], u['T0'], u['D'], CI)[0]
            d = (x['delay_ms'] - 1) / 1000.0
            rho_m = 1 - 0.5 * (1 - min(1.0, 1 / (u['h_lo'] + d) / lam_lo))
            self.assertLess(f08.consume_ratio_test(rho_m, lam_lo, x['effect_counter_span_s'], 300.0, u['D'], 0.025)[3], 0.8)
        req = AD.requirements(*variant('unseen-long-fault'), policy=p)
        self.assertEqual(req['status'], 'REQUIREMENTS')
        self.assertIn(p['policy_id'], req['mechanism']['params']['delay_ms']['source'])

    def test_a_policy_without_the_entry_is_a_quantified_policy_refusal(self):
        depth_only = {'F08': {'slot_queue_depth_growth': dict(copy.deepcopy(POLICY['minimum_effect']['F08']['slot_queue_consume_rate_ratio']),
                                                              direction='increase', baseline_quantity='baseline_queue_level')}}
        for p, nums in ((restamp(dict(copy.deepcopy(POLICY), minimum_effect=depth_only)),
                         {'f08_minimum_effect_entries': 1, 'consume_rate_ratio_entries': 0}),
                        (restamp(dict(copy.deepcopy(POLICY), minimum_effect={'F07': copy.deepcopy(POLICY['minimum_effect']['F08'])})),
                         {'f08_minimum_effect_entries': 0, 'consume_rate_ratio_entries': 0})):
            des = AD.design(*steady(), policy=p)
            self.assertEqual(des['status'], 'REFUSED')
            self.assertEqual(des['refusal']['class'], 'POLICY')
            self.assertIn('minimum_effect.F08.slot_queue_consume_rate_ratio', des['refusal']['reason'])
            self.assertEqual({k: des['refusal']['numbers'][k] for k in nums}, nums)
            self.assertEqual(des['refusal']['numbers']['eligible_before_policy'], 1)
            req = AD.requirements(*steady(), policy=p)
            self.assertEqual((req['status'], req['refusal']), ('REFUSED', des['refusal']))   # iface 1.4 I2 class POLICY
            self.assertEqual(req['refusal']['class'], 'POLICY')
            self.assertEqual(req['target_eligibility']['eligible'], [])
            self.assertEqual(AD.i2_problems(req), [])

    def test_a_bad_entry_or_an_altered_policy_is_a_policy_refusal_never_an_exception(self):
        bad = [with_entry(POLICY, value=1.0), with_entry(POLICY, direction='increase'),
               with_entry(POLICY, baseline_quantity='target.p95'), dict(POLICY, power=0.5)]   # the last: content_sha256 no longer matches
        for p in bad:
            des = AD.design(*steady(), policy=p)
            self.assertEqual((des['status'], des['refusal']['class']), ('REFUSED', 'POLICY'), des['refusal'])
            self.assertTrue(all(isinstance(v, (int, float)) for v in des['refusal']['numbers'].values()))
            req = AD.requirements(*steady(), policy=p)
            self.assertEqual((req['refusal']['class'], AD.i2_problems(req)), ('POLICY', []))

    def test_no_policy_is_a_quantified_policy_refusal(self):
        """Review MINOR-9: no policy -> POLICY with numbers (never REQUIREMENTS without measures); structural refusals still first."""
        des = AD.design(*steady())
        self.assertEqual((des['status'], des['refusal']['class']), ('REFUSED', 'POLICY'))
        self.assertIn('minimum_effect.F08.slot_queue_consume_rate_ratio', des['refusal']['reason'])
        self.assertEqual({k: des['refusal']['numbers'][k] for k in ('policy_given', 'policy_entries_missing', 'eligible_before_policy')},
                         {'policy_given': 0, 'policy_entries_missing': 5, 'eligible_before_policy': 1})
        self.assertIsNone(rabbit(des)['derived'])
        req = AD.requirements(*steady())
        self.assertEqual((req['status'], req['refusal']['class'], AD.i2_problems(req)), ('REFUSED', 'POLICY', []))
        self.assertNotIn('measures', req)
        self.assertNotIn('delay_ms', req['mechanism']['params'])
        self.assertEqual(AD.requirements(*world('large'))['refusal']['class'], 'EXECUTOR')  # structural refusals need no policy
        self.assertEqual(AD.requirements(*world('small'))['refusal']['class'], 'TOPOLOGY')

    def test_ci_level_comes_from_the_policy_note(self):
        """Review MINOR-10: ci_level is the policy's frozen design note; a missing note is a POLICY refusal; a different level moves the
        handler CI (no hard-coded 0.95)."""
        self.assertFalse(hasattr(f08, 'CI_LEVEL'))
        p = copy.deepcopy(POLICY)
        p['notes'] = [n for n in p['notes'] if not n.startswith('design ci_level')]
        r = AD.design(*steady(), policy=restamp(p))['refusal']
        self.assertEqual((r['class'], r['numbers']['ci_level_notes']), ('POLICY', 0))
        p['notes'].append('design ci_level = 0.8: a test level')
        args = world('unseen')
        a = rabbit(AD.design(*args, policy=POLICY))['inputs']
        b = rabbit(AD.design(*args, policy=restamp(p)))['inputs']
        self.assertEqual(AD.design(*args, policy=restamp(p))['policy']['ci'], 0.8)
        self.assertLess(b['handler_hi_s']['value'], a['handler_hi_s']['value'])

    def test_a_policy_never_rescues_a_topology_refusal(self):
        self.assertEqual(AD.design(*world('small'), policy=NOMINAL)['refusal']['class'], 'TOPOLOGY')

    def test_the_hook_runs_against_workstream_a_default_policy(self):
        """The ONE default_policy() test (lead ruling, round 3): the record passes the I2 gate; no numbers are asserted."""
        self.assertEqual(AD.i2_problems(AD.requirements(*steady(), policy=sp.default_policy())), [])


class TestScience(unittest.TestCase):
    def setUp(self):
        self.c = rabbit(AD.design(*steady(), policy=POLICY))
        self.x = self.c['derived']

    def test_two_checks_state_h0_h1_type_i_power_and_holm(self):
        hs = {h['id']: h for h in self.c['hypotheses']}
        self.assertEqual(sorted(hs), ['F08-M-CONSUME-RATIO', 'F08-M-RECOVERY-DEPTH'])
        self.assertEqual(hs['F08-M-CONSUME-RATIO']['metric'], 'slot_queue_consume_rate_ratio')
        self.assertEqual((hs['F08-M-CONSUME-RATIO']['direction'], hs['F08-M-RECOVERY-DEPTH']['direction']), ('decrease', 'decrease'))
        for h in hs.values():
            for k in ('H0', 'H1', 'meaning', 'type_i', 'power', 'sufficiency', 'infeasible', 'inconclusive'):
                self.assertTrue(h[k], (h['id'], k))
            self.assertEqual(h['type_i']['alpha_i'], 0.025)  # family_wise.alpha 0.05 / 2 checks
            self.assertLessEqual(h['type_i']['bound'], h['type_i']['alpha_i'])
        self.assertIn('Holm step-down over the 2 checks', self.c['holm'])
        self.assertIn('does not claim that each check, or each valid fault episode', self.c['holm'])
        self.assertLessEqual(self.x['false_not_recovered_bound'], self.x['alpha_i'])
        self.assertGreater(self.x['stuck_residual_detected_messages'], self.x['recovery_band_messages'])

    def test_r1_r2_are_derived_at_the_policy_alpha(self):
        """D-CONST-1 #6 / #7, recomputed independently on the shipped unseen world (exponential service: sigma > 0)."""
        args = world('unseen')
        c = rabbit(AD.design(*args, policy=POLICY))
        self.assertTrue(c['eligible'], c['refusal'])
        x, u = c['derived'], unseen_inputs(args[1])
        q, n = u['q'], len(u['q']['consumed'])
        sigma = math.sqrt(sum((a - u['h'] * b) ** 2 for a, b in zip(q['handler_s'], q['consumed'])) / (n - 1) / statistics.mean(q['consumed']))
        self.assertAlmostEqual(c['inputs']['handler_delivery_sd_s']['value'], sigma, places=6)
        za, zp = statistics.NormalDist().inv_cdf(1 - POLICY['alpha']), statistics.NormalDist().inv_cdf(POLICY['power'])
        d, Xc = x['delay_ms'] / 1000.0, x['effect_counter_span_s']
        lam_lo = f08.quasi_garwood(u['n_a'], u['T0'], u['D'], CI)[0]
        mu_f_lo = 1 / (u['h_hi'] + d)
        low = lambda mu: max(0.0, mu - zp * math.sqrt(u['D'] * mu))   # noqa: E731 (the count at the power level)
        se = sigma * math.sqrt(1 / low(mu_f_lo * Xc) + 1 / low(lam_lo * 300))
        self.assertAlmostEqual(x['r1_se_s'], se, places=6)
        self.assertAlmostEqual(x['r1_handler_delta_min_s'], d - za * se - 0.001, places=6)   # D-CONST-2: - res (1 ms)
        self.assertGreater(d, 2 * za * se + 0.001)                             # separable
        self.assertLess(x['r1_handler_delta_min_s'], d)
        self.assertAlmostEqual(x['r2_capacity_slack'], 1 + za * math.sqrt(u['D'] / (mu_f_lo * Xc)) + (u['h_hi'] + d) / Xc, places=6)
        self.assertGreater(x['r2_capacity_slack'], 1.0)
        self.assertEqual(x['r1_alpha'], POLICY['alpha'])
        self.assertNotIn('R1_HANDLER_FRACTION', dir(f08))
        self.assertEqual((f08.V1_REFERENCE['r1_handler_fraction'], f08.V1_REFERENCE['r2_capacity_slack'], f08.V1_REFERENCE['governing']),
                         (0.9, 1.1, False))
        r = c['r0_r5']
        self.assertEqual((r['R1']['r1_handler_delta_min_s'], r['R2']['r2_capacity_slack']), (x['r1_handler_delta_min_s'], x['r2_capacity_slack']))
        self.assertEqual(r['R1']['delay_resolution_s'], 0.001)
        m = {mm['id']: mm for mm in AD.requirements(*args, policy=POLICY)['measures']}['F08-M-CONSUME-RATIO']
        self.assertEqual(m['params']['r2_capacity_slack'], x['r2_capacity_slack'])

    def test_window_cap_is_the_executor_floor(self):
        """Review MINOR-5: the window cap is base.executor_floors()['max_window_s'] (read from B's Go source), not a literal."""
        self.assertEqual(f08.MAX_WINDOW_S, base.executor_floors()['max_window_s'])
        des = AD.design(*steady(), policy=POLICY)
        self.assertEqual(des['executor_floors']['max_window_s'], f08.MAX_WINDOW_S)

    def test_no_parameter_source_trips_the_outcome_word_screen(self):
        """Review MAJOR-2: every MEASURED parameter names exactly a segment evidence_id; no source cites an outcome word."""
        from v2 import acceptance
        for args in (world('unseen'), steady(), variant('large-single-replica')):
            req = AD.requirements(*args, policy=POLICY)
            seg_ids = {s['evidence_id'] for s in args[1]['segments']}
            for k, p in req['mechanism']['params'].items():
                self.assertFalse([w for w in acceptance.OUTCOME_WORDS if w in p['source'].upper()], (k, p['source']))
                if p['provenance'] == 'MEASURED':
                    self.assertIn(p['evidence_id'], seg_ids, k)

    def test_r1_resolution_is_a_declared_mechanism_parameter(self):
        """D-CONST-2: res = max(1 ms, the actuator's implementation tolerance), DECLARED with the Go timer / sleep path cited."""
        self.assertEqual(f08.DELAY_RES_S, 0.001)
        req = AD.requirements(*steady(), policy=POLICY)
        p = req['mechanism']['params']['delay_resolution_s']
        self.assertEqual((p['value'], p['provenance'], p['unit']), (0.001, 'DECLARED', 's'))
        for cite in ('consumer_slowdown.go:72', 'time.NewTimer', 'registry.go:566', 'Params["delay_ms"]', 'time.Millisecond', 'D-CONST-2'):
            self.assertIn(cite, p['source'])
        self.assertNotIn('latency_ms', p['source'])
        # the cited Go lines say what the citation claims (repo-relative, read-only)
        repo = os.path.dirname(os.path.dirname(OPS_FACTORY))
        for path, line, text in f08.DELAY_RES_CITES:
            with open(os.path.join(repo, path)) as fh:
                got = fh.read().splitlines()[line - 1].strip()
            self.assertEqual(got, text, (path, line))
            self.assertIn('%s:%d' % (path, line) if line in (72, 566) else path, p['source'])
        self.assertTrue(p['at'])
        m = {mm['id']: mm for mm in req['measures']}['F08-M-CONSUME-RATIO']
        self.assertEqual(m['params']['delay_resolution_s'], 0.001)
        # F's V1-slot case: a 1.000 s delay realised as 0.999 s with se ~ 1e-4 s now passes R1 at the policy alpha
        za = statistics.NormalDist().inv_cdf(1 - POLICY['alpha'])
        self.assertLessEqual(1.0 - za * 1e-4 - f08.DELAY_RES_S, 0.999)
        self.assertGreater(1.0 - za * 1e-4, 0.999)                             # without res it would fail

    def test_the_depth_null_tail_carries_dispersion_and_is_validated(self):
        """M-7: the band uses the largest of the mean-fit, variance-fit and dispersion-aware tails; no empirical-max fallback."""
        x, u = self.x, unseen_inputs()
        q_mean = u['m'] / (1 + u['m'])
        s2 = statistics.variance(u['q']['depth'])
        q_var = f08.geometric_q_from_var(s2)
        self.assertAlmostEqual(q_var / (1 - q_var) ** 2, s2, places=9)
        lam_hi = f08.quasi_garwood(u['n_a'], u['T0'], u['D'], CI)[1]
        q_diff = math.exp(-2 * (1 - lam_hi * u['h_hi']) / (u['D'] + 1))
        self.assertAlmostEqual(x['tail_ratio'], max(q_mean, q_var, q_diff), places=6)
        self.assertEqual(x['recovery_band_messages'], f08.tail_threshold(x['tail_ratio'], x['recovery_judged_samples'], 0.025))
        self.assertLess(u['b_q'], x['healthy_null_threshold'])           # N1: the healthy segment does not refute the null
        self.assertIn('N1-DEPTH-NULL-MODEL', [k['id'] for k in self.c['checks']])
        # a larger measured dispersion widens the tail (the batch-arrival effect)
        self.assertGreater(math.exp(-2 * (1 - 0.5) / (3.0 + 1)), math.exp(-2 * (1 - 0.5) / (1.0 + 1)))

    def test_prefetch_concurrency_sets_capacity_and_can_refuse(self):
        r = AD.design(*variant('unseen-prefetch-4'), policy=POLICY)['refusal']
        self.assertTrue(r['reason'].startswith('M3-DELAY-BOUND'))
        u = unseen_inputs()
        lam_lo = f08.quasi_garwood(u['n_a'], u['T0'], u['D'], CI)[0]
        self.assertEqual(r['numbers']['delay_ms'], math.floor((4 / (0.5 * lam_lo) - u['h_lo']) * 1000) + 1)

    def test_requeue_is_in_the_recovery_evidence(self):
        x = self.x
        u = unseen_inputs()
        lam_lo, lam_hi = f08.quasi_garwood(u['n_a'], u['T0'], u['D'], CI)
        U = 1.0  # 1 pod x prefetch 1
        self.assertEqual(x['requeue_allowance_messages'], U)
        mu_f_lo = 1 / (u['h_hi'] + x['delay_ms'] / 1000.0)
        backlog = (lam_hi - mu_f_lo) * 240 + u['b_q'] + U
        self.assertAlmostEqual(x['backlog_at_removal_messages'], backlog, places=4)
        mu_h_lo = 1 / u['h_hi']
        self.assertEqual(x['drain_s'], derive.ceil_to((backlog - x['recovery_band_messages']) / (mu_h_lo - lam_hi) + u['h_hi'], 30.0))
        q = u['q']
        arr = [q['consumed'][i] + q['depth'][i] - q['depth'][i - 1] for i in range(1, len(q['depth']))]
        D_w = max(1.0, derive.dispersion(arr), derive.dispersion(q['consumed']))
        self.assertEqual(x['depth_step_max_messages'], math.ceil(lam_hi * 60) + math.ceil(D_w) + 1)  # + ceil(D_window) + U
        self.assertGreaterEqual(x['delivery_accounting_excess_max'], U)
        ids = [r['id'].split()[0] for r in self.c['requeue']]
        self.assertEqual(ids, ['RQ-1', 'RQ-2', 'RQ-3', 'RQ-4', 'RQ-5'])
        self.assertIn('INVALID', self.c['requeue'][1]['rule'])
        self.assertIn('INCONCLUSIVE', self.c['requeue'][2]['rule'])
        self.assertIn('queue_redelivered_total', self.c['requeue'][4]['rule'])
        self.assertLessEqual(x['recovery_observation_s'], 600)

    def test_r0_r5_parameters_are_world_derived(self):
        r = self.c['r0_r5']
        self.assertIsNone(r['G'])   # the depth effect is not judged (lead ruling)
        self.assertIn('F08-M-CONSUME-RATIO', r['effect_measure'])
        self.assertEqual((r['ceiling'], r['max_gap_s']), (self.x['recovery_band_messages'], 60.0))
        v1 = f08.V1_REFERENCE
        self.assertFalse(v1['governing'])
        self.assertNotEqual((r['ceiling'], r['D_s']), (v1['recovery_ceiling_messages'], v1['drain_seconds']))

    def test_a_measurement_of_another_profile_is_a_quantified_telemetry_refusal(self):
        """Review MINOR-14: a degraded data input is refused with numbers (F04 form); only wrong Python types raise."""
        wp, m = W.world_profile('unseen'), W.world_measurement('large')
        req = AD.requirements(wp, m, None, policy=POLICY)
        self.assertEqual((req['status'], req['refusal']['class'], AD.i2_problems(req)), ('REFUSED', 'TELEMETRY', []))
        self.assertEqual(req['refusal']['numbers'], {'matching_profile_refs': 0, 'required_matching_profile_refs': 1,
                                                     'measurement_profile_sha256': m['world_profile']['sha256'],
                                                     'profile_sha256': wp['content_sha256']})
        self.assertEqual(AD.design(wp, m, policy=POLICY)['status'], 'REFUSED')

    def test_an_invalid_world_profile_is_a_quantified_topology_refusal(self):
        wp = {k: v for k, v in copy.deepcopy(W.world_profile('unseen')).items() if k not in ('services', 'content_sha256')}
        wp = common.stamp(wp)
        req = AD.requirements(wp, None, None, policy=POLICY)
        self.assertEqual((req['status'], req['refusal']['class'], AD.i2_problems(req)), ('REFUSED', 'TOPOLOGY', []))
        n = req['refusal']['numbers']
        self.assertEqual((n['profile_valid'], n['first_invalid_field'], n['profile_sha256']),
                         (False, 'services', common.sha256_obj({k: v for k, v in wp.items() if k != 'content_sha256'})))
        self.assertGreaterEqual(n['profile_problems'], 1)
        self.assertEqual(req['world_profile']['sha256'], n['profile_sha256'])

    def test_an_invalid_measurement_is_a_quantified_telemetry_refusal(self):
        wp, m = W.world_profile('unseen'), copy.deepcopy(W.world_measurement('unseen'))
        m['segments'][0]['step_s'] = -1
        m = common.stamp({k: v for k, v in m.items() if k != 'content_sha256'})
        req = AD.requirements(wp, m, None, policy=POLICY)
        self.assertEqual((req['status'], req['refusal']['class'], AD.i2_problems(req)), ('REFUSED', 'TELEMETRY', []))
        self.assertEqual((req['refusal']['numbers']['measurement_valid'], req['refusal']['numbers']['measurement_problems']), (False, 1))

    def test_only_wrong_python_types_raise(self):
        wp = W.world_profile('unseen')
        for args, kw in ((('profile',), {}), ((wp, ['m']), {}), ((wp, None, 'ov'), {}), ((wp,), {'policy': 'p'})):
            with self.assertRaises(TypeError):
                AD.requirements(*args, **kw)


class TestBurstyWorld(unittest.TestCase):
    """r3 unseen-bursty: batch arrivals (60 messages every 4th window) on the unseen RabbitMQ queue; the M-7 dispersion checks."""

    def setUp(self):
        self.args = world('unseen-bursty')
        self.q = self.args[1]['segments'][0]['slots'][QKEY]
        self.c = rabbit(AD.design(*self.args, policy=POLICY))

    def test_the_measured_dispersion_is_carried(self):
        q = self.q
        arr = [q['consumed'][i] + q['depth'][i] - q['depth'][i - 1] for i in range(1, len(q['depth']))]
        D = max(1.0, derive.dispersion(arr) * derive.autocorr_tau(arr)[0], derive.dispersion(q['consumed']) * derive.autocorr_tau(q['consumed'])[0])
        self.assertAlmostEqual(self.c['inputs']['arrival_dispersion']['value'], D, places=6)
        self.assertGreater(D, 50)
        self.assertAlmostEqual(self.c['inputs']['handler_s']['value'], q['handler_mean_s'], places=5)   # handler_s SUM: L3 passes

    def test_dispersion_makes_the_healthy_capacity_uncertifiable(self):
        """C1 binds first: lambda_hi from ~ 2.3 Poisson-equivalent events exceeds the capacity although the point utilisation is ~ 0.5."""
        r = AD.design(*self.args, policy=POLICY)['refusal']
        self.assertEqual(r['class'], 'CAPACITY')
        self.assertTrue(r['reason'].startswith('C1-HEALTHY-CAPACITY'))
        self.assertGreater(r['numbers']['utilisation_hi'], 1.0)
        self.assertLess(r['numbers']['utilisation_point'], 1.0)
        u = unseen_inputs(self.args[1])
        self.assertAlmostEqual(r['numbers']['poisson_equivalent_events'], u['n_a'] / u['D'], places=4)
        self.assertEqual(failed(self.c), ['C1-HEALTHY-CAPACITY'])
        for p, cls in ((None, 'POLICY'), (POLICY, 'CAPACITY'), (NOMINAL, 'CAPACITY')):   # C1 needs the policy ci_level
            req = AD.requirements(*self.args, policy=p)
            self.assertEqual((req['status'], req['refusal']['class'], AD.i2_problems(req)), ('REFUSED', cls, []))

    def test_the_m7_null_tail_on_the_bursty_depth(self):
        """N1 is not reached (C1 refuses first). At the measured point utilisation and dispersion it would NOT bind: the
        dispersion-aware tail binds (heavier than both geometric fits) and the healthy max stays far below its level."""
        depth = self.q['depth']
        nums = AD.design(*self.args, policy=POLICY)['refusal']['numbers']
        t = f08.depth_null_tail(depth, nums['utilisation_point'], nums['arrival_dispersion'], len(depth), 0.025)
        self.assertEqual(t['binding'], 'q_diff')
        self.assertGreater(t['q_diff'], t['q_var'])
        self.assertGreater(t['q_var'], t['q_mean'])                          # the batch spread exceeds the geometric mean fit
        self.assertGreater(t['k_healthy'], max(depth))                      # healthy max 33 < k_H: the model is not refuted
        band = f08.tail_threshold(t['q'], 5, 0.025)
        u = rabbit(AD.design(*steady(), policy=POLICY))['derived']
        self.assertGreater(band, 5 * u['recovery_band_messages'])           # the batch spread widens the recovery band
        over = f08.depth_null_tail(depth, 1.66, 52.5, len(depth), 0.025)     # rho_hi >= 1: no stationary tail
        self.assertEqual((over['q_diff'], over['q'], over['k_healthy']), (1.0, 1.0, None))


class TestRefusals(unittest.TestCase):
    def test_every_variant_refuses_at_its_check_with_numbers(self):
        for name, var in sorted(VARIANTS['variants'].items()):
            des = AD.design(*variant(name), policy=POLICY)
            exp = var['expect']
            self.assertEqual(des['status'], exp['status'], (name, des['refusal']))
            req = AD.requirements(*variant(name), policy=POLICY)
            self.assertEqual(AD.i2_problems(req), [], name)
            if exp['status'] != 'REFUSED':
                continue
            r = des['refusal']
            self.assertEqual(r['class'], exp['class'], name)
            self.assertTrue(r['reason'].startswith(exp['check'] + ' '), (name, r['reason']))
            self.assertEqual(failed(rabbit(des))[0], exp['check'], name)
            nums = [v for k, v in r['numbers'].items() if k not in ('rabbitmq_queue_slots', 'eligible', 'missing')]
            self.assertTrue(nums and all(isinstance(v, (int, float)) for v in nums), (name, r['numbers']))
            self.assertEqual((req['status'], req['refusal']), ('REFUSED', r), name)

    def test_no_measurement_refuses_telemetry_with_numbers(self):
        req = AD.requirements(W.world_profile('unseen'), None, W.world_overrides('unseen'), policy=POLICY)
        self.assertEqual((req['status'], req['refusal']['class']), ('REFUSED', 'TELEMETRY'))
        self.assertEqual(req['refusal']['numbers']['measurement_given'], 0)
        self.assertEqual(AD.i2_problems(req), [])

    def test_power_refusal_at_a_small_minimum_effect(self):
        pv = VARIANTS['policy_variants']['small-mde']
        r = AD.design(*variant(pv['base_world']), policy=with_entry(POLICY, value=pv['mde_consume_rate_ratio']))['refusal']
        self.assertEqual(r['class'], pv['expect']['class'])
        self.assertTrue(r['reason'].startswith(pv['expect']['check']))
        self.assertLess(r['numbers']['power_at_mde'], r['numbers']['power_required'])
        self.assertEqual(r['numbers']['rho_mde'], 0.9)
        self.assertTrue(r['numbers']['fault_s_needed'] == -1 or r['numbers']['fault_s_needed'] > r['numbers']['fault_s'])

    def test_quantified_capacity_and_mechanism_numbers(self):
        r = AD.design(*variant('unseen-overloaded'), policy=POLICY)['refusal']
        self.assertGreaterEqual(r['numbers']['utilisation_hi'], 1.0)
        r = AD.design(*variant('unseen-healthy-backlog'), policy=POLICY)['refusal']
        self.assertGreater(r['numbers']['depth_slope_per_s'], 0)
        r = AD.design(*variant('unseen-sparse-arrivals'), policy=POLICY)['refusal']
        self.assertGreater(r['numbers']['delay_ms'], r['numbers']['bound_ms'])
        r = AD.design(*variant('unseen-short-recovery'), policy=POLICY)['refusal']
        self.assertGreater(r['numbers']['recovery_needed_s'], r['numbers']['recovery_timeout_s'])
        r = AD.design(*variant('unseen-no-concurrency'), policy=POLICY)['refusal']
        self.assertEqual(r['numbers']['consumer_concurrency_declared'], 0)


class TestI2Record(unittest.TestCase):
    def setUp(self):
        self.req = AD.requirements(*steady(), policy=POLICY)

    def test_measures_are_rev_1_2_and_in_the_catalogue(self):
        ms = {m['id']: m for m in self.req['measures']}
        self.assertEqual(sorted(ms), ['F08-M-CONSUME-RATIO', 'F08-M-RECOVERY-DEPTH'])
        e = ms['F08-M-CONSUME-RATIO']
        self.assertEqual((e['role'], e['metric'], e['direction'], e['window']), ('effect', 'slot_queue_consume_rate_ratio', 'decrease', 'effect'))
        self.assertEqual(ms['F08-M-RECOVERY-DEPTH']['window'], 'recovery')
        self.assertEqual([m['metric'] for m in self.req['measures'] if m['role'] == 'effect'], ['slot_queue_consume_rate_ratio'])
        for m in self.req['measures']:
            self.assertIn(m['metric'], metrics.names())
            self.assertIn('F08', metrics.CATALOGUE[m['metric']]['families'])
            for k in ('consumer_concurrency', 'delay_ms', 'arrival_dispersion', 'alpha_i'):
                self.assertIn(k, m['params'])
        self.assertEqual(e['params']['prefetch'], 1)
        for s in self.req['signals'] + self.req.get('safety_screens', []):
            if 'metric' in s:
                self.assertIn(s['metric'], metrics.names())

    def test_safety_screens_and_contract_bounds(self):
        sc = {s['id']: s for s in self.req['safety_screens']}
        self.assertEqual(sc['F08-S-REDELIVERY']['metric'], 'queue_redelivered_total')
        self.assertEqual(sc['F08-S-REDELIVERY']['limit'], {'op': '<=', 'value': 1.0})
        self.assertNotIn('F08-S-C1-ADOPTION', sc)                         # Rule 4: no adoption screen
        b = self.req['contract_bounds']
        x = rabbit(AD.design(*steady(), policy=POLICY))['derived']
        self.assertEqual(b['fault_s']['lo'], x['fault_duration_min_s'])
        self.assertEqual(b['recovery_timeout_s']['lo'], x['recovery_observation_s'])
        self.assertLessEqual(b['fault_s']['lo'], W.world_profile('unseen')['durations']['fault_s'])
        self.assertLessEqual(b['recovery_timeout_s']['lo'], W.world_profile('unseen')['durations']['recovery_timeout_s'])

    def test_every_mechanism_parameter_is_dated_and_no_mde_input_is_v1(self):
        m = W.world_measurement('unseen')
        seal = _v.ts_epoch(m['stage']['sealed_at'])
        for k, p in self.req['mechanism']['params'].items():
            self.assertTrue(p.get('at'), k)
            self.assertNotEqual(p['provenance'], 'V1_REFERENCE', k)
            if p['provenance'] == 'MEASURED':
                self.assertTrue(p.get('evidence_id'), k)
                self.assertLessEqual(_v.ts_epoch(p['at']), seal, k)   # established at or before the seal (pre-injection)
        for k in f08.MDE_FEEDING:
            self.assertIn(k, self.req['mechanism']['params'])
        self.assertIn('consumer_rps_declared', self.req['mechanism']['params'])

    def test_remediation_is_catalogue_v2_observe_only(self):
        rem = self.req['remediation']
        self.assertEqual((rem['class'], rem['action'], rem['execute'], rem['reason']),
                         ('restart_workload', 'restart_workload', False, 'OBSERVE_ONLY_EVIDENCE_PRESERVING'))
        self.assertEqual(rem['catalogue_entry'], 'odys.factory.v2.remediation-catalogue.v2 F-RABBIT-CONSUMER-SLOWDOWN -> restart_workload observe_only')
        self.assertEqual(AD.remediation, {'action': 'restart_workload', 'execute': False, 'reason': base.OBSERVE_ONLY_REASON})
        self.assertFalse(getattr(AD, 'restart_review', False))
        # no executor remediation in any family case: no catalogue / mode-true attributes (the connector decides)
        self.assertFalse(any(hasattr(AD, x) for x in ('catalogue', 'restart_workload', 'catalogue_problems', 'verify_authorization_extra')))
        self.assertTrue(AD.target_identity)
        self.assertFalse(self.req['restart_review'])
        self.assertEqual(self.req['quiescence'], {'queue': True, 'datastore': False, 'rules': 'R0-R5'})
        self.assertEqual(self.req['provider_opt_in'], AD.provider_opt_in)  # provider-unverified: an opt-in, not a hold

    def test_no_c1_adoption_hold(self):
        # Rule 4: no catalogue-v2 adoption GO is read; no hold is declared
        self.assertEqual((self.req['status'], self.req['holds']), ('REQUIREMENTS', []))
        self.assertFalse(hasattr(AD, 'holds') or hasattr(AD, 'hold_problems'))
        self.assertEqual(self.req['authority_refs'], [{'path': AD.authority, 'sha256': AD.authority_sha256}])

    def test_signals_name_the_catalogue_metrics(self):
        roles = {(s['metric'], s['role']) for s in self.req['signals']}
        self.assertIn(('slot_queue_consume_rate_ratio', 'effect'), roles)
        self.assertNotIn(('slot_queue_depth_growth', 'effect'), roles)   # not judged (lead ruling; M-7)
        self.assertIn(('slot_queue_handler_mean_s', 'mechanism'), roles)
        self.assertIn(('slot_queue_depth_growth', 'quiescence'), roles)
        self.assertTrue({s['metric'] for s in self.req['signals']} <= set(f08.METRICS))
        self.assertEqual(self.req['observable_signals'], ['metrics', 'kube_state'])

    def test_deterministic_stamped_and_order_free(self):
        for n in W.NAMES:
            a = AD.requirements(*world(n), policy=POLICY)
            b = AD.requirements(*world(n), policy=POLICY)
            self.assertEqual(a, b, n)
            self.assertTrue(common.verify_stamp(a), n)
            json.dumps(a, allow_nan=False)
            json.dumps(AD.design(*world(n), policy=POLICY), allow_nan=False)
            wp, m, ov = world(n)
            random.Random(7).shuffle(wp['dependency_graph']['edges'])
            random.Random(7).shuffle(m['segments'])
            wp = restamp(wp)                                             # a re-ordered record is re-stamped (the hook checks stamps)
            m = restamp(dict(m, world_profile=_v.ref(wp)))
            self.assertEqual(AD.design(wp, m, ov, policy=POLICY)['candidates'], AD.design(*world(n), policy=POLICY)['candidates'], n)

    def test_the_design_is_pinned_by_the_i2_record(self):
        des = AD.design(*steady(), policy=POLICY)
        self.assertIn(des['content_sha256'], self.req['notes'][0])
        self.assertTrue(self.req['mechanism']['params']['delay_ms']['source'].startswith('families/f08.py design %s' % des['content_sha256'][:16]))


if __name__ == '__main__':
    unittest.main()
