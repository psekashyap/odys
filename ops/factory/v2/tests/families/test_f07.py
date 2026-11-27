"""F07 F-KAFKA-CONSUMER-SLOWDOWN I2 tests (family workstream C-F07): requirements(world_profile, measurement, overrides, *, policy) on
the shared I1 small / large / unseen fixture views and on the F07 variants (tests/fixtures/families/f07/variants.json), under the
family-owned I3 fixture policy (tests/fixtures/families/f07/science-policy.json; never A's evolving default_policy(), LEAD round-3
ruling: one smoke test only) and without one. Offline, stdlib only, deterministic.

  cd ops/factory && nice -n 19 python3 -I -B -m unittest discover -s v2/tests -p 'test_f07.py'
"""
import copy
import inspect
import json
import math
import os
import statistics
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
OPS_FACTORY = os.path.dirname(os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, OPS_FACTORY)
sys.path.insert(0, HERE)
import worlds as W  # noqa: E402
from v2 import common, science_policy as sp  # noqa: E402
from v2.families import base, f07, registry  # noqa: E402
from v2.iface import _v, fault, metrics, world as iw  # noqa: E402

FIX = os.path.join(os.path.dirname(HERE), 'fixtures', 'families', 'f07')
VARIANTS = os.path.join(FIX, 'variants.json')
with open(VARIANTS) as _fh:
    SPECS = json.load(_fh)['variants']
AD = registry.get('F07')
ND = statistics.NormalDist()
with open(os.path.join(FIX, 'science-policy.json')) as _fh:
    POLICY = json.load(_fh)['policy']        # TEST FIXTURE: a snapshot of science-policy-v1-r1, re-identified (family-owned)
WORLDS = W.NAMES + ('unseen-bursty',)       # r3: the bursty queue world is not in NAMES
# parameters that feed the MDE, a window or a tolerance (review M-4: never V1_REFERENCE)
MDE_FEEDING = ('consumer_concurrency', 'consumer_rate_healthy', 'handler_mean_s', 'arrival_rate', 'arrival_dispersion', 'baseline_depth_max',
               'baseline_depth_plan', 'depth_tail_rho', 'effect_criterion', 'effect_mde_growth_rate', 'effect_alpha', 'effect_power_required',
               'fault_duration_s', 'effect_window_s', 'drain_band', 'drain_s', 'recovery_observation_s', 'consumer_rps', 'pause_inflight_records',
               'poll_batch_records')


def policy_with(**edit):
    """A re-stamped copy of the default policy with top-level / family_wise edits (validated by science_policy.validate)."""
    p = copy.deepcopy(POLICY)
    for k, v in edit.items():
        if k == 'fw_alpha':
            p['family_wise']['alpha'] = v
        elif k == 'drop_f07':
            p['minimum_effect'].pop('F07')
        else:
            p[k] = v
    p.pop('content_sha256')
    return common.stamp(p)


def inputs(n):
    return W.world_profile(n), W.world_measurement(n), W.world_overrides(n)


def req_of(n, policy=POLICY):
    return AD.requirements(*inputs(n), policy=policy)


def _select(lst, sel):
    hits = [i for i, x in enumerate(lst) if isinstance(x, dict) and all(x.get(k) == v for k, v in sel.items())]
    assert len(hits) == 1, (sel, hits)
    return hits[0]


def _walk(doc, path):
    cur = doc
    for p in path[:-1]:
        cur = cur[_select(cur, p)] if isinstance(p, dict) else cur[p]
    last = path[-1]
    return cur, (_select(cur, last) if isinstance(last, dict) else last)


def restamp(wp, m, tag):
    """Re-stamp a patched profile / measurement. A segment with files_read (r3) is hashed over its files: the patch is recorded as one
    more SYNTHETIC file entry 'variant/<tag>' (the sha256 of the patched segment), so the I1 rule sha256 = sha256(files_read) holds and
    the record says it was derived."""
    wp = common.stamp(wp)
    m['world_profile'] = _v.ref(wp)
    for s in m['segments']:
        body = common.sha256_obj({k: v for k, v in s.items() if k not in ('sha256', 'files_read')})
        if 'files_read' in s:
            s['files_read'] = dict(s['files_read'], **{'variant/%s' % tag: body})
            s['sha256'] = common.sha256_obj(s['files_read'])
        else:
            s['sha256'] = body
    return wp, common.stamp(m)


def variant(name):
    """(spec, world_profile, measurement, overrides) of one variant: patched, re-stamped and (unless rehash false) valid I1."""
    spec = [v for v in SPECS if v['name'] == name][0]
    wp, m, ov = inputs(spec['base'])
    docs = {'profile': wp, 'measurement': m}
    for p in spec['patches']:
        parent, key = _walk(docs[p['doc']], p['path'])
        if p['op'] == 'arrivals':       # I1 1.7: arrival_counts[i] = consumed[i] + depth[i] - depth[i-1] (window 0: consumed + depth)
            q = parent[key]
            c, d = q['consumed'], q['depth']
            q['arrival_counts'] = [max(0, int(round(c[i] + d[i] - (d[i - 1] if i else 0.0)))) for i in range(len(c))]
        elif p['op'] == 'handler_mean':   # per-message handler time h: handler_s[i] = h x consumed[i] (window SUM), from the current counts
            q = parent[key]
            q['handler_s'] = [round(p['value'] * c, 6) for c in q['consumed']]
            q['handler_mean_s'] = p['value']
        elif p['op'] == 'set':
            parent[key] = copy.deepcopy(p['value'])
        else:
            del parent[key]
    if spec.get('rehash', True):
        wp, m = restamp(wp, m, name)
        assert iw.validate_profile(wp) == [], (name, iw.validate_profile(wp))
        assert iw.validate_measurement(m) == [], (name, iw.validate_measurement(m))
    return spec, wp, m, ov


def vreq(name, policy=POLICY):
    return AD.requirements(*variant(name)[1:], policy=policy)


def vder(name, policy=POLICY):
    return AD.derivation(*variant(name)[1:], policy=policy)


def pv(req, k):
    return req['mechanism']['params'][k]['value']


CI = float([n.split('=')[1].split(':')[0] for n in POLICY['notes'] if n.startswith('design ci_level =')][0])   # fixture policy constant


def indep(wp, m, consumer, slot):
    """An independent, minimal recomputation of the F07 measured inputs from the fixture series (LEAD anti-churn rule: derived
    numbers are recomputed, never pinned): conservation arrivals, D, lambda, the per-message handler time (handler_s = window SUM:
    ratio estimator, its window-residual standard error and upper ci end), the healthy service rate (point and pessimistic, capped
    by I1 consumer_rps), depth max / mean and the drainprobe band."""
    q = m['segments'][0]['slots']['%s/%s' % (consumer, slot)]
    c, d, h = q['consumed'], q['depth'], q['handler_s']
    arr = [max(0.0, c[i] + d[i] - d[i - 1]) for i in range(1, len(c))]
    T_s = (len(c) - 1) * float(m['segments'][0]['step_s'])
    mean = sum(arr) / len(arr)
    var = sum((x - mean) ** 2 for x in arr) / (len(arr) - 1)
    entry = [x for sv in wp['services'] if sv['name'] == consumer for x in sv['queue_slots'] if x['slot'] == slot][0]
    wins = [(hh, cc) for hh, cc in zip(h, c) if cc > 0 and hh > 0]
    N = sum(cc for _, cc in wins)
    h_bar = sum(hh for hh, _ in wins) / N                          # ratio estimator of the per-message handler time
    h_se = math.sqrt(sum((hh - h_bar * cc) ** 2 for hh, cc in wins) / (len(wins) - 1) * len(wins)) / N
    h_hi = h_bar + ND.inv_cdf(CI) * h_se                         # its upper end at the fixture policy's ci_level
    conc = entry.get('consumer_concurrency', {'value': 1})['value']
    cap = entry['consumer_rps']['value'] if 'consumer_rps' in entry and entry['consumer_rps']['provenance'] != 'V1_REFERENCE' else math.inf
    dmean = sum(d) / len(d)
    def lr(xs):    # long-run index of dispersion (var / mean) x tau, tau = 1 + 2 sum rho_k while rho_k > 0 (lags <= min(n // 4, 20))
        n, mu = len(xs), sum(xs) / len(xs)
        if not mu > 0:
            return None
        c0 = sum((v - mu) ** 2 for v in xs) / n
        rho = []
        for k in range(1, max(1, min(n // 4, 20)) + 1):
            r = sum((xs[i] - mu) * (xs[i + k] - mu) for i in range(n - k)) / n / c0 if c0 > 0 else 0.0
            if r <= 0:
                break
            rho.append(r)
        v = sum((x - mu) ** 2 for x in xs) / (n - 1)
        return v / mu * max(1.0, 1 + 2 * sum(rho))
    D = max([1.0] + [x for x in (lr(arr), lr([float(v) for v in c])) if x is not None])
    return {'n_a': sum(arr), 'T_s': T_s, 'lam': sum(arr) / T_s, 'D': D, 'h_bar': h_bar, 'h_se': h_se, 'h_hi': h_hi,
            'mu': min(conc / h_hi, cap), 'mu_pt': min(conc / h_bar, cap), 'dmax': max(d), 'dmean': dmean, 'band': max(5.0, 2.0 * max(d)),
            'rho_mean': dmean / (1 + dmean), 'w_lo': min(hh / cc for hh, cc in wins), 'w_hi': max(hh / cc for hh, cc in wins)}


class Gates(object):
    def gates(self, req):
        """The lead's gates: base i2_problems and iface fault.validate, plus F07's own shape, I10 names and provenance rules."""
        self.assertEqual(AD.i2_problems(req), [])
        self.assertEqual(fault.validate(req), [])
        self.assertEqual(req['remediation'], {'class': 'restart_workload', 'action': 'restart_workload', 'execute': False,
                                              'reason': 'OBSERVE_ONLY_EVIDENCE_PRESERVING',
                                              'catalogue_entry': 'arena.remediation-catalogue.v2 F-KAFKA-CONSUMER-SLOWDOWN -> restart_workload'})
        self.assertEqual([h['id'] for h in req['holds']], ['F07-C1-CATALOGUE-V2-ADOPTION'])
        self.assertEqual(req['quiescence'], {'queue': True, 'datastore': False, 'rules': 'K0-K7'})
        self.assertFalse(req['restart_review'])
        if req['refusal']:
            self.assertTrue(req['refusal']['numbers'], 'a refusal is quantified')
            self.assertNotIn('F07-C1', req['refusal']['reason'], 'a hold never refuses')
        q01 = base.BINDINGS['C13']['q01']
        self.assertNotIn(q01['sha256'], [r['sha256'] for r in req['authority_refs']], 'the C13 Q01 v3 record is not an authority (D-CONST-1)')
        self.assertEqual((req['v1_reference']['governing'], req['v1_reference']['record']['sha256']), (False, q01['sha256']))
        # MAJOR-2: A's check_inputs screens - MEASURED evidence ids are segment ids exactly, and no source cites an outcome word
        from v2 import acceptance
        for k, p in req['mechanism']['params'].items():
            self.assertFalse([w for w in acceptance.OUTCOME_WORDS if w in p['source'].upper()], (k, p['source']))
            if p['provenance'] == 'MEASURED':
                self.assertNotIn('slots[', p['evidence_id'], k)
                if 'evidence_key' in p:     # iface 1.11: a slot sub-series is named by its selector, never an evidence_id suffix
                    self.assertRegex(p['evidence_key'], r'^slots\["[^"]+/[^"]+"\]$', k)
        cat = metrics.names()
        for m in req.get('measures', []):
            self.assertIn(m['metric'], cat, m['id'])
        for s in req['signals']:
            self.assertIn(s['metric'], cat)
        auth = [s for s in req.get('safety_screens', []) if s['class'] == 'AUTHORIZATION']
        self.assertEqual([(s['id'], s['enforced_at']) for s in auth], [('F07-S-C1-ADOPTION', 'LIVE_GATE')])
        for k, p in req['mechanism']['params'].items():
            self.assertTrue(math.isfinite(p['value']), k)
            self.assertIn('at', p, k)                   # prospective provenance on every parameter
            if p['provenance'] == 'MEASURED':
                self.assertIn('evidence_id', p, k)
            if k in MDE_FEEDING:
                self.assertNotEqual(p['provenance'], 'V1_REFERENCE', k)
        if req['status'] == 'REQUIREMENTS':
            self.assertEqual(sorted(m['id'] for m in req['measures'] if m['role'] == 'effect'), sorted(f07.EFFECT_MEASURES))
            self.assertTrue(req['contract_bounds'])


class TestAdapter(unittest.TestCase):
    def test_declared_fields(self):
        self.assertEqual(AD.remediation, {'action': 'restart_workload', 'execute': False, 'reason': base.OBSERVE_ONLY_REASON})
        self.assertEqual((AD.catalogue, AD.restart_workload, getattr(AD, 'restart_review', False)), ('v2', True, False))
        self.assertEqual([(h['id'], h['kind'], h['record']) for h in AD.holds], [('F07-C1-CATALOGUE-V2-ADOPTION', 'review', base.ADOPTION_GO)])
        self.assertEqual(AD.provider_opt_in, {'actuator': 'F-KAFKA-CONSUMER-SLOWDOWN', 'qualify_operator': 'p-operator'})

    def test_hook_signature_has_keyword_only_policy(self):
        for fn in (AD.requirements, AD.derivation):
            sig = inspect.signature(fn)
            self.assertEqual(list(sig.parameters)[:3], ['world_profile', 'measurement', 'overrides'])
            self.assertEqual(sig.parameters['policy'].kind, inspect.Parameter.KEYWORD_ONLY)
            self.assertIsNone(sig.parameters['policy'].default)

    def test_authorization_split_no_lift_and_synthetic_lift(self):
        """Both stay AUTHORIZATION_REQUIRED at the live gate; neither changes the planning record."""
        no_lift = AD.hold_problems({})
        self.assertEqual(len(no_lift), 1)
        self.assertTrue(no_lift[0].startswith('AUTHORIZATION_REQUIRED: F07 hold F07-C1-CATALOGUE-V2-ADOPTION'))
        fake = {'path': VARIANTS, 'sha256': base.core.sha_file(VARIANTS)}  # a real file with its true sha256, not the ADOPTION_GO record
        synthetic = AD.hold_problems({'holds_lifted': {'F07-C1-CATALOGUE-V2-ADOPTION': fake}})
        self.assertEqual(len(synthetic), 1)
        self.assertTrue(synthetic[0].startswith('AUTHORIZATION_REQUIRED'))
        bad_sha = AD.hold_problems({'holds_lifted': {'F07-C1-CATALOGUE-V2-ADOPTION': {'path': base.ADOPTION_GO, 'sha256': '0' * 64}}})
        self.assertTrue(bad_sha and bad_sha[0].startswith('AUTHORIZATION_REQUIRED'))
        self.assertEqual(req_of('small')['status'], 'REQUIREMENTS')  # the hold is not a planning refusal


class TestPolicy(Gates, unittest.TestCase):
    def test_policy_values_drive_the_design(self):
        P = req_of('small')['mechanism']['params']
        self.assertEqual(P['effect_alpha']['value'], POLICY['family_wise']['alpha'])
        self.assertAlmostEqual(P['effect_power_required']['value'], 1 - (1 - POLICY['power']) / f07.K_EFFECT)
        self.assertIn(POLICY['policy_id'], P['effect_alpha']['source'])
        att = POLICY['minimum_effect']['F07']['slot_queue_depth_growth']['value']
        self.assertAlmostEqual(P['effect_mde_growth_rate']['value'], att * P['arrival_rate']['ci'][0], places=5)

    def test_stricter_policy_lengthens_the_fault_and_raises_the_criterion(self):
        base_p = req_of('small')['mechanism']['params']
        hi_pow = req_of('small', policy_with(power=0.95))
        self.gates(hi_pow)
        self.assertGreater(pv(hi_pow, 'fault_duration_s'), base_p['fault_duration_s']['value'])
        lo_a = req_of('small', policy_with(alpha=0.01, fw_alpha=0.01))
        self.gates(lo_a)
        self.assertGreater(pv(lo_a, 'effect_criterion'), base_p['effect_criterion']['value'])
        self.assertLessEqual(pv(lo_a, 'effect_type1_bound'), 0.01)

    def test_missing_policy_refuses_naming_the_entries_and_keeps_measured_params(self):
        req = req_of('small', policy=None)
        self.gates(req)
        self.assertEqual((req['status'], req['refusal']['class']), ('REFUSED', 'POLICY'))   # I2 rev 1.4 class
        self.assertTrue(req['refusal']['reason'].startswith('no I3 science-policy.v1 was given'))
        for e in ('family_wise.alpha', 'power', 'minimum_effect.F07.slot_queue_depth_growth', 'ci_level'):
            self.assertIn(e, req['refusal']['reason'])
        self.assertEqual(req['refusal']['numbers']['policy_entries_missing'], 4.0)
        P = req['mechanism']['params']
        self.assertAlmostEqual(P['consumer_rate_healthy']['value'], indep(*inputs('small')[:2], 'svc-003', 'orders')['mu_pt'], places=6)
        # policy-free measured facts are still carried (the point estimate; the CI end needs the policy ci_level)
        self.assertNotIn('fault_duration_s', P)                       # nothing policy-dependent is guessed
        self.assertEqual(AD.requirements(*inputs('small')), req, 'policy defaults to None: no hidden default policy')

    def test_missing_entry_and_invalid_policy(self):
        req = req_of('small', policy_with(drop_f07=True))
        self.gates(req)
        self.assertEqual(req['refusal']['class'], 'POLICY')
        self.assertIn('the science policy f07-test-fixture-policy-r1 has no entry minimum_effect.F07.slot_queue_depth_growth',
                      req['refusal']['reason'])
        self.assertEqual(req['refusal']['numbers']['policy_entries_missing'], 1.0)
        tampered = copy.deepcopy(POLICY)
        tampered['power'] = 0.5                                    # content_sha256 no longer matches
        req = req_of('small', tampered)
        self.gates(req)
        self.assertEqual(req['refusal']['class'], 'POLICY')
        self.assertTrue(req['refusal']['reason'].startswith('the science policy is not a valid I3'))

    def test_default_policy_smoke(self):
        """The ONE run against A's default_policy() (LEAD round-3 ruling): it asserts only the I2 gate, no numbers."""
        self.assertEqual(AD.i2_problems(req_of('small', sp.default_policy())), [])

    def test_topology_refusal_needs_no_policy(self):
        self.assertEqual(req_of('large', None)['refusal']['class'], 'TOPOLOGY')

    def test_derivation_cites_the_policy(self):
        req = req_of('small')
        self.assertIn(_v.ref(POLICY), req['derivation']['inputs'])
        self.assertIn(_v.ref(W.world_measurement('small')), req['derivation']['inputs'])


class TestSharedWorlds(Gates, unittest.TestCase):
    def test_gates_on_all_three_worlds(self):
        for n in WORLDS:
            for pol in (POLICY, None):
                with self.subTest(world=n, policy=pol is not None):
                    req = req_of(n, pol)
                    self.gates(req)
                    wp = W.world_profile(n)
                    self.assertEqual(req['world_profile'], _v.ref(wp))
                    self.assertEqual(req['produced_at'], wp['produced_at'])
                    self.assertEqual(req['requirements_id'], '%s.F07' % wp['world']['world_id'])

    def test_small_requirements_and_the_derived_numbers(self):
        req = req_of('small')
        self.assertEqual(req['status'], 'REQUIREMENTS')
        self.assertEqual(req['target_eligibility']['eligible'], [{'service': 'svc-003', 'slot': 'orders', 'kind': 'kafka'}])
        # pinned: mechanism constants, the profile's declared bounds and structural fields only (LEAD anti-churn rule)
        got = {k: pv(req, k) for k in ('partition', 'slowdown_factor', 'consumer_concurrency', 'consumer_rate_fault', 'recovery_bound_s',
                                        'poll_batch_records', 'class_s_window_s')}
        self.assertEqual(got, {'partition': -1, 'slowdown_factor': 1.0, 'consumer_concurrency': 1, 'consumer_rate_fault': 0.0,
                               'recovery_bound_s': 600.0, 'poll_batch_records': 1, 'class_s_window_s': 3599.0})
        P = req['mechanism']['params']
        # D-CONST-1 windows, recomputed from the I1 cadence and the profile (never the V1 5 s / 15 s / 120 s)
        wp, m, _ = inputs('small')
        seg = m['segments'][0]
        settle = max([float(g) for g in seg['scrape']['gaps_s']] + [float(seg['step_s'])])
        self.assertEqual(pv(req, 'pause_settle_s'), settle)
        self.assertEqual(pv(req, 'effect_window_offset_s'), settle + float(seg['step_s']))
        self.assertEqual(pv(req, 'baseline_window_s'), max(float(wp['durations']['baseline_s']), f07.CLASS_S['min_baseline_s']))
        self.assertEqual(pv(req, 'pause_inflight_records'), pv(req, 'consumer_concurrency') + pv(req, 'poll_batch_records'))
        x = indep(*inputs('small')[:2], 'svc-003', 'orders')       # recomputed from the fixture series
        for k, want in (('arrival_rate', x['lam']), ('arrival_dispersion', x['D']), ('handler_mean_s', x['h_bar']), ('handler_mean_se_s', x['h_se']),
                        ('consumer_rate_healthy', x['mu']), ('baseline_depth_max', x['dmax']), ('drain_band', x['band'])):
            self.assertAlmostEqual(P[k]['value'], want, places=5, msg=k)
        self.assertEqual(P['arrival_rate']['n'], x['n_a'])
        self.assertEqual([round(v, 5) for v in P['arrival_rate']['ci']], [round(v, 5) for v in f07.poisson_ci(x['n_a'], x['T_s'], x['D'], CI)])
        T_f = pv(req, 'fault_duration_s')
        self.assertEqual(T_f % 15, 0)                                  # on the measured step grid
        self.assertEqual(pv(req, 'effect_window_s'), T_f - pv(req, 'effect_window_offset_s'))
        self.assertLessEqual(pv(req, 'fault_duration_min_s'), pv(req, 'fault_duration_max_s'))
        self.assertGreaterEqual(pv(req, 'effect_criterion'), 1.0)
        for k in ('arrival_rate', 'consumer_rate_healthy', 'arrival_dispersion', 'baseline_depth_max', 'handler_mean_s'):
            self.assertEqual((P[k]['provenance'], P[k]['evidence_id'], P[k]['at']),
                             ('MEASURED', W.world_measurement('small')['segments'][0]['evidence_id'], '2026-11-03T23:55:00Z'), k)
            self.assertEqual(P[k]['evidence_key'], 'slots["svc-003/orders"]', k)
        seal = W.world_measurement('small')['stage']['sealed_at']
        for k, p in P.items():
            self.assertLessEqual(_v.ts_epoch(p['at']), _v.ts_epoch(seal), k)   # dated no later than the measurement seal
        self.assertEqual(P['consumer_concurrency']['provenance'], 'DECLARED')  # from I1, with the fixture's provenance
        self.assertIn('I1 services[svc-003].queue_slots[orders].consumer_concurrency', P['consumer_concurrency']['source'])
        self.assertGreater(pv(req, 'drain_s'), f07.V1_REFERENCE['drain_seconds'])  # not V1's 20 s
        self.assertEqual(req['effect_window_s'], pv(req, 'effect_window_s'))

    def test_measures_screens_and_bounds(self):
        req = req_of('small')
        M = {m['id']: m for m in req['measures']}
        self.assertEqual(sorted(M), sorted(f07.EFFECT_MEASURES + ('F07-R1-DRAIN', 'F07-R2-CATCH-UP', 'F07-R3-LAG-BACK')))
        self.assertEqual({m['metric'] for m in M.values()}, {'slot_queue_depth_growth', 'slot_queue_growth_rate', 'kafka_offset_lag_growth',
                                                             'kafka_position_advance', 'queue_arrival_count'})
        e1 = M['F07-E1-DEPTH-GROWTH']
        self.assertEqual((e1['role'], e1['direction'], e1['window']), ('effect', 'increase', 'effect'))
        self.assertEqual(e1['params']['criterion_messages'], pv(req, 'effect_criterion'))
        self.assertEqual(M['F07-E3-LAG-GROWTH']['params']['criterion_messages'], pv(req, 'effect_criterion'))
        for mid in ('F07-E3-LAG-GROWTH', 'F07-R3-LAG-BACK'):   # I10 rev 1.4: lag = log_end - position (the unread backlog)
            self.assertIn('log_end - position', M[mid]['definition'])
        q = metrics.CATALOGUE['kafka_offset_lag_growth']['source']['query']
        self.assertIn('{offset="position"}', q)
        self.assertNotIn('committed', q)
        with open(f07.__file__) as fh:
            self.assertNotIn('the compiler must name one', fh.read())
        self.assertEqual(M['F07-E4-PAUSE-HELD']['direction'], 'decrease')
        e4 = M['F07-E4-PAUSE-HELD']['params']
        self.assertEqual(e4['pause_inflight_records'], pv(req, 'consumer_concurrency') + pv(req, 'poll_batch_records'))
        lam_hi, h_hi = req['mechanism']['params']['arrival_rate']['ci'][1], req['mechanism']['params']['handler_mean_s']['ci'][1]
        mean, k, cdf, term = lam_hi * h_hi, 0, 0.0, None              # independent Poisson (1 - alpha) upper bound
        term = math.exp(-mean)
        cdf = term
        while cdf < 1 - POLICY['family_wise']['alpha']:
            k += 1
            term *= mean / k
            cdf += term
        self.assertEqual(e4['pause_inflight_poisson_bound'], k)
        self.assertEqual(e4['limit_records'], e4['pause_inflight_records'] + k)
        self.assertNotIn('k3_slack_fraction_v1_reference', e4)          # the V1 5 % log-end fraction is removed (D-CONST-1 #5)
        self.assertEqual(e4['alpha'], POLICY['family_wise']['alpha'])
        self.assertEqual(M['F07-E5-PRODUCTION']['params']['arrivals_needed_messages'],
                         pv(req, 'effect_criterion') + pv(req, 'baseline_depth_plan'))
        self.assertEqual(M['F07-R1-DRAIN']['params']['drain_band_messages'], pv(req, 'drain_band'))
        for k in ('arrival_dispersion', 'depth_dispersion_vs_geometric'):  # the M-7 facts A needs to validate the queue null model
            self.assertIn(k, M['F07-E2-GROWTH-RATE']['params'])
        self.assertEqual((req['contract_bounds']['ttl_s.lo']['lo'], req['contract_bounds']['ttl_s.lo']['class']),
                         (pv(req, 'fault_duration_min_s'), 'STATISTICAL_POWER'))
        self.assertEqual((req['contract_bounds']['ttl_s.hi']['hi'], req['contract_bounds']['ttl_s.hi']['class']),
                         (pv(req, 'fault_duration_max_s'), 'CAPACITY'))
        self.assertEqual(req['contract_bounds']['recovery_observation_s']['lo'], pv(req, 'recovery_observation_s'))
        S = {s['id']: s for s in req['safety_screens']}
        self.assertEqual((S['F07-S-QUIESCENT']['metric'], S['F07-S-QUIESCENT']['limit']),
                         ('baseline_queue_level', {'op': '<=', 'value': pv(req, 'drain_band')}))

    def test_small_independent_recheck_of_error_rates_drain_and_bounds(self):
        d = AD.derivation(*inputs('small'), policy=POLICY)
        t, P = d['planned'], d['planned']['params']
        a, pw = POLICY['family_wise']['alpha'], 1 - (1 - POLICY['power']) / 5
        rho, c, W_X, b = P['depth_tail_rho']['value'], P['effect_criterion']['value'], t['windows']['W_X'], P['baseline_depth_plan']['value']
        x = indep(*inputs('small')[:2], 'svc-003', 'orders')
        D, mu = x['D'], x['mu']
        self.assertAlmostEqual(rho, max(P['arrival_rate']['ci'][1] / mu, x['rho_mean']), places=5)
        self.assertLessEqual(W_X * rho ** c, a)       # Type I of E1 (union bound) at c
        self.assertGreater(W_X * rho ** (c - 1), a)   # and c is the smallest such
        T_f = P['fault_duration_s']['value']
        self.assertEqual(W_X, int(math.ceil((T_f - P['effect_window_offset_s']['value']) / 15.0)) + 1)
        lam_lo, lam_hi = P['arrival_rate']['ci']
        gap = max([float(g) for g in W.world_measurement('small')['segments'][0]['scrape']['gaps_s']] + [15.0])
        g, T_g = 0.5 * lam_lo, T_f - P['pause_settle_s']['value'] - gap  # fault - pause settle - largest observed gap
        power = 1 - ND.cdf(((c + b) - g * T_g) / math.sqrt(D * lam_lo * T_g))   # the variance carries the measured dispersion D
        self.assertAlmostEqual(power, P['effect_power']['value'], places=5)
        self.assertGreaterEqual(power, pw)
        T_g1 = T_g - 15  # one step shorter is not powered: T_f is the least disruptive powered duration
        self.assertLess(1 - ND.cdf(((c + b) - g * T_g1) / math.sqrt(D * lam_lo * T_g1)), pw)
        z95 = ND.inv_cdf(CI)
        B = lam_hi * T_f + z95 * math.sqrt(D * lam_hi * T_f) + b
        self.assertAlmostEqual(B, t['recovery']['backlog_hi'], delta=1e-3)   # lam_hi is published to 6 decimals
        net, owed = mu - lam_hi, B - P['drain_band']['value']
        s = (z95 * math.sqrt(lam_hi + mu) + math.sqrt(z95 ** 2 * (lam_hi + mu) + 4 * net * owed)) / (2 * net)
        self.assertAlmostEqual(s * s, t['recovery']['t_band'], delta=1e-3)
        self.assertGreater(s * s, owed / net)  # uncertainty lengthens the plain fluid drain
        self.assertLessEqual(t['recovery']['t_recovery'], 600)
        self.assertLessEqual(t['windows']['e2_used_s'], f07.CLASS_S['max_window_s'])
        self.assertLess(P['slowdown_factor_min']['value'], 1.0)  # the fixed pause has margin
        lo, hi = P['predicted_backlog']['ci']
        self.assertTrue(lo <= P['predicted_backlog']['value'] <= hi)
        qm = t['queue_model']
        self.assertEqual((qm['poll_batch_records'], qm['pause_inflight_records'], qm['consumer_concurrency']), (1, 2, 1))
        self.assertAlmostEqual(qm['geometric_variance'], x['dmean'] * (1 + x['dmean']), places=5)

    def test_handler_s_is_the_window_sum(self):
        """Lead ruling: handler_s is the window SUM; the handler time is the ratio estimator sum(handler_s) / sum(consumed)."""
        seg = W.world_measurement('small')['segments'][0]['slots']['svc-003/orders']
        self.assertGreater(max(seg['handler_s']), 1.0)
        P = AD.derivation(*inputs('small'), policy=POLICY)['planned']['params']
        x = indep(*inputs('small')[:2], 'svc-003', 'orders')
        self.assertAlmostEqual(P['handler_mean_s']['value'], sum(seg['handler_s']) / sum(seg['consumed']), places=6)
        self.assertEqual([round(v, 5) for v in P['handler_mean_s']['ci']],
                         [round(x['h_bar'] - ND.inv_cdf(CI) * x['h_se'], 5), round(x['h_hi'], 5)])
        self.assertAlmostEqual(P['consumer_rate_healthy']['value'], x['mu'], places=6)
        self.assertGreater(P['consumer_rate_healthy']['value'], 1.0 / max(seg['handler_s']))   # not the collapsed SUM reading

    def test_regression_no_order_statistic_bias_in_the_handler_time(self):
        """gen-c 98a8e61 (random service times): the largest per-window mean handler_s[i] / consumed[i] is an extreme order statistic
        far above the mean; using it refused small CAPACITY (recovery 604 s > 600 s). The upper ci end of the ratio estimator is used,
        and it lies below the largest window mean whenever the windows scatter."""
        x = indep(*inputs('small')[:2], 'svc-003', 'orders')
        self.assertLess(x['h_hi'], x['w_hi'])
        self.assertEqual(req_of('small')['status'], 'REQUIREMENTS')
        d = AD.derivation(*inputs('small'), policy=POLICY)['planned']
        self.assertAlmostEqual(d['inputs']['handler_hi_s'], x['h_hi'], places=5)
        self.assertEqual(d['inputs']['handler_window_mean_range_s'], [x['w_lo'], x['w_hi']])

    def test_large_refuses_topology_quantified(self):
        req = req_of('large')
        self.assertEqual((req['status'], req['refusal']['class']), ('REFUSED', 'TOPOLOGY'))
        self.assertEqual(req['refusal']['numbers'], {'excluded': 3.0, 'kafka_slots': 2.0, 'non_kafka_consumers': 1.0, 'queue_slots': 3.0})
        ex = {x['service']: x['reason'] for x in req['target_eligibility']['excluded']}
        self.assertEqual(sorted(ex), ['svc-026', 'svc-033', 'svc-036'])
        self.assertTrue(all('2 replicas' in ex[s] for s in ('svc-026', 'svc-033')))
        self.assertIn('F08', ex['svc-036'])

    def test_unseen_refuses_topology_no_kafka(self):
        req = req_of('unseen')
        self.assertEqual((req['status'], req['refusal']['class']), ('REFUSED', 'TOPOLOGY'))
        self.assertEqual(req['refusal']['numbers']['kafka_slots'], 0.0)
        self.assertEqual(req['refusal']['numbers']['non_kafka_consumers'], 1.0)
        self.assertIn('no Kafka queue slot', req['refusal']['reason'])
        self.assertIn('queue.amqp', req['refusal']['reason'])

    def test_measurement_missing_or_foreign_refuses_telemetry(self):
        wp = W.world_profile('small')
        for m in (None, W.world_measurement('large')):
            req = AD.requirements(wp, m, None, policy=POLICY)
            self.gates(req)
            self.assertEqual(req['refusal']['class'], 'TELEMETRY')
        self.assertIn('not this profile', AD.requirements(wp, W.world_measurement('large'), policy=POLICY)['refusal']['reason'])

    def test_deterministic_pure_and_overrides_ignored(self):
        for n in W.NAMES:
            wp, m, ov = inputs(n)
            pol = copy.deepcopy(POLICY)
            before = json.dumps([wp, m, ov, pol], sort_keys=True)
            a = AD.requirements(wp, m, ov, policy=pol)
            self.assertEqual(a, req_of(n))
            self.assertEqual(a, AD.requirements(wp, m, None, policy=pol))
            self.assertEqual(json.dumps([wp, m, ov, pol], sort_keys=True), before, 'the inputs are not mutated')

    def test_input_order_does_not_change_the_derivation(self):
        wp, m, _ = inputs('small')
        wp['services'].reverse()
        wp['dependency_graph']['edges'].reverse()
        wp = common.stamp(wp)
        m['world_profile'] = _v.ref(wp)
        m = common.stamp(m)
        self.assertEqual(AD.derivation(wp, m, policy=POLICY)['planned']['params'],
                         AD.derivation(*inputs('small'), policy=POLICY)['planned']['params'])


class TestVariants(Gates, unittest.TestCase):
    def test_every_variant_meets_its_expectation(self):
        self.assertGreaterEqual(len(SPECS), 30)
        for spec0 in SPECS:
            with self.subTest(variant=spec0['name']):
                spec, wp, m, ov = variant(spec0['name'])
                req = AD.requirements(wp, m, ov, policy=POLICY)
                self.gates(req)
                e = spec['expect']
                self.assertEqual(req['status'], e['status'], req['refusal'])
                if e['status'] == 'REFUSED':
                    self.assertEqual(req['refusal']['class'], e['class'], req['refusal']['reason'])
                    self.assertIn(e['reason_has'], req['refusal']['reason'])
                    continue
                self.assertEqual([[x['service'], x['slot']] for x in req['target_eligibility']['eligible']],
                                 [e['planned']] + [x for x in e['eligible'] if x != e['planned']])
                self.assertEqual(sorted(x['service'] for x in req['target_eligibility']['excluded']), sorted(e['excluded']))
                for svc, frag in (e.get('excluded_reason_has') or {}).items():
                    self.assertIn(frag, [x['reason'] for x in req['target_eligibility']['excluded'] if x['service'] == svc][0])
                d = AD.derivation(wp, m, ov, policy=POLICY)
                self.assertEqual([d['planned']['consumer'], d['planned']['queue']], e['planned'])
                self.assertLessEqual(d['planned']['recovery']['t_recovery'], pv(req, 'recovery_bound_s'))
                self.assertLessEqual(d['planned']['windows']['e2_used_s'], f07.CLASS_S['max_window_s'])
                self.assertGreaterEqual(pv(req, 'effect_power'), pv(req, 'effect_power_required'))
                self.assertLessEqual(pv(req, 'effect_type1_bound'), pv(req, 'effect_alpha'))
                self.assertLessEqual(pv(req, 'fault_duration_min_s'), pv(req, 'fault_duration_max_s'))

    def test_quantified_refusal_numbers(self):
        n = vreq('small-slow-drain')['refusal']['numbers']
        self.assertGreater(n['recovery_s'], n['recovery_bound_s'])
        self.assertAlmostEqual(n['net_drain_rate'], n['mu_h'] - n['lam_hi'], places=5)
        n = vreq('small-low-arrival')['refusal']['numbers']
        self.assertLess(n['power_at_room'], n['power_e1'])
        self.assertEqual(n['class_s_room_s'], 3599.0 - 360.0)
        self.assertGreaterEqual(vreq('small-saturated-consumer')['refusal']['numbers']['utilisation_hi'], 1.0)
        n = vreq('small-handler-mean-inconsistent')['refusal']['numbers']
        x = indep(*variant('small-handler-mean-inconsistent')[1:3], 'svc-003', 'orders')
        self.assertEqual(n['handler_mean_s'], 4.5)                       # the variant's own patched value
        self.assertAlmostEqual(n['window_mean_lo_s'], x['w_lo'], places=5)
        self.assertAlmostEqual(n['window_mean_hi_s'], x['w_hi'], places=5)
        self.assertGreater(n['handler_mean_s'], n['window_mean_hi_s'])

    def test_regression_window_sum_over_1s_with_many_messages_keeps_mu_h(self):
        """BUG fix (lead-verified): window SUMs above 1 s (0.3 s x the window's messages) are a 0.3 s handler; reading max(handler_s)
        as the handler time collapsed mu_h to 1 / max(handler_s) < lambda_hi and refused CAPACITY."""
        spec, wp, m, ov = variant('small-handler-sum-many-messages')
        seg = m['segments'][0]['slots']['svc-003/orders']
        self.assertTrue([h for h in seg['handler_s'] if h > 1.0], 'the regression needs window SUMs above 1 s')
        self.assertAlmostEqual(sum(seg['handler_s']) / sum(seg['consumed']), 0.3, places=5)   # a 0.3 s handler, whatever the counts
        P = AD.derivation(wp, m, ov, policy=POLICY)['planned']['params']
        self.assertAlmostEqual(P['handler_mean_s']['value'], 0.3)
        self.assertAlmostEqual(P['consumer_rate_healthy']['value'], indep(wp, m, 'svc-003', 'orders')['mu'], places=6)   # min(c / 0.3, rps)
        self.assertLess(1.0 / max(seg['handler_s']), P['arrival_rate']['ci'][1], 'the old reading would have refused CAPACITY')
        wp2, m2 = copy.deepcopy(wp), copy.deepcopy(m)
        del [q for s in wp2['services'] if s['name'] == 'svc-003' for q in s['queue_slots']][0]['consumer_rps']
        wp2, m2 = restamp(wp2, m2, 'no-consumer-rps')
        P2 = AD.derivation(wp2, m2, ov, policy=POLICY)['planned']['params']
        self.assertAlmostEqual(P2['consumer_rate_healthy']['value'], 1 / 0.3, places=5)  # no collapse: mu_h = c / 0.3 s

    def test_concurrency_provenance_paths(self):
        P = vder('small-no-concurrency-worldgen')['planned']['params']['consumer_concurrency']
        self.assertEqual((P['value'], P['provenance']), (1, 'DECLARED'))
        self.assertIn('arena/internal/queue/kafka.go:743', P['source'])
        self.assertIn('PollRecords(ctx, 1)', P['source'])
        # MINOR-6: the cited Go lines say what the citation claims (read from the source, repo-relative, read-only)
        repo = os.path.dirname(os.path.dirname(OPS_FACTORY))
        for path, line, text in f07.KAFKA_CITES:
            with open(os.path.join(repo, path)) as fh:
                self.assertEqual(fh.read().splitlines()[line - 1].strip(), text, (path, line))
        import re
        cited = set(re.findall(r'([A-Za-z0-9_/.-]+\.go):(\d+)', f07.KAFKA_CONCURRENCY_SRC + ' ' + f07.POLL_BATCH_SRC))
        self.assertTrue(cited)
        for path, line in cited:     # every path:line the sources cite is one of the checked lines
            self.assertTrue([c for c in f07.KAFKA_CITES if c[0].endswith(path) and c[1] == int(line)], (path, line))
        self.assertEqual(vreq('unseen-kafka-fast-no-concurrency')['refusal']['numbers']['consumer_concurrency_given'], 0.0)
        self.assertEqual(vreq('small-concurrency-2')['refusal']['numbers']['consumer_concurrency'], 2.0)

    def test_consumer_rps_binds_when_smaller(self):
        P = vder('small-consumer-rps-binding')['planned']['params']
        self.assertEqual(P['consumer_rate_healthy']['value'], 1.5)          # the variant's declared consumer_rps binds
        self.assertIn('binding: I1 consumer_rps', P['consumer_rate_healthy']['source'])
        # I1 says MEASURED, but its evidence is not a segment of this measurement: carried as DECLARED, saying why (MAJOR-2)
        self.assertEqual(P['consumer_rps']['provenance'], 'DECLARED')
        self.assertNotIn('evidence_id', P['consumer_rps'])
        self.assertIn('not a segment of this measurement', P['consumer_rps']['source'])
        self.assertGreater(P['drain_s']['value'], AD.derivation(*inputs('small'), policy=POLICY)['planned']['params']['drain_s']['value'])

    def test_unseen_kafka_uses_the_measured_coarse_telemetry(self):
        d = vder('unseen-kafka-fast-consumer')
        seg = variant('unseen-kafka-fast-consumer')[2]['segments'][0]
        step, gap = float(seg['step_s']), max([float(g) for g in seg['scrape']['gaps_s']] + [float(seg['step_s'])])
        self.assertEqual((d['planned']['inputs']['step_s'], d['planned']['inputs']['max_gap_s']), (step, gap))
        T_f = d['planned']['params']['fault_duration_s']['value']
        self.assertEqual(T_f % step, 0)                                    # on the measured step grid
        self.assertGreaterEqual(T_f - d['planned']['params']['effect_window_offset_s']['value'], gap + step)   # >= 2 samples after the gap

    def test_measured_consumer_rate_and_dispersion_are_used(self):
        P = vder('small-handler-measured')['planned']['params']
        self.assertAlmostEqual(P['handler_mean_s']['value'], 0.4)             # the variant's own handler time
        self.assertAlmostEqual(P['consumer_rate_healthy']['value'], indep(*variant('small-handler-measured')[1:3], 'svc-003', 'orders')['mu'], places=6)
        _, wp, m, _ = variant('small-overdispersed')
        P = AD.derivation(wp, m, policy=POLICY)['planned']['params']
        x = indep(wp, m, 'svc-003', 'orders')
        self.assertAlmostEqual(P['arrival_dispersion']['value'], x['D'], places=5)
        lo, hi = f07.poisson_ci(x['n_a'], x['T_s'], x['D'], CI)
        self.assertEqual([round(v, 5) for v in P['arrival_rate']['ci']], [round(lo, 5), round(hi, 5)])
        lo1, hi1 = f07.poisson_ci(x['n_a'], x['T_s'], 1.0, CI)
        self.assertGreaterEqual(hi - lo, hi1 - lo1)                          # D >= 1 never narrows the interval

    def test_bursty_arrivals_m7_dispersion_facts(self):
        """r3 unseen-bursty on Kafka (review M-7): the measured dispersion D widens the arrival CI and refuses with numbers; the refused
        records still carry D and the depth spread against the geometric null, so workstream A can validate or refuse the queue model."""
        lam_cap = vreq('unseen-bursty-kafka')
        self.gates(lam_cap)
        n = lam_cap['refusal']['numbers']
        self.assertGreaterEqual(n['utilisation_hi'], 1.0)
        self.assertLess(n['lam'], n['mu_h'])                 # the point rate drains; only the D-widened upper end does not
        P = lam_cap['mechanism']['params']
        _, wp, m, _ = variant('unseen-bursty-kafka')
        x = indep(wp, m, 'mailer', 'notifications')
        D = P['arrival_dispersion']['value']
        self.assertAlmostEqual(D, x['D'], places=5)
        q = m['segments'][0]['slots']['mailer/notifications']['depth']
        dvar = sum((v - x['dmean']) ** 2 for v in q) / (len(q) - 1)
        self.assertAlmostEqual(P['depth_dispersion_vs_geometric']['value'], dvar / (x['dmean'] * (1 + x['dmean'])), places=5)
        n_a = P['arrival_rate']['n']
        T_s = n_a / P['arrival_rate']['value']
        ci = float(f07.CI_NOTE.match([x for x in POLICY['notes'] if x.startswith('design ci_level')][0]).group(1))
        lo_D, hi_D = f07.poisson_ci(n_a, T_s, D, ci)
        _, hi_1 = f07.poisson_ci(n_a, T_s, 1.0, ci)
        self.assertAlmostEqual(hi_D, n['lam_hi'], delta=1e-4)
        self.assertLess(hi_1, n['mu_h'], 'without the measured dispersion the consumer would be judged sufficient')
        fast = vreq('unseen-bursty-kafka-fast-consumer')
        self.gates(fast)
        n = fast['refusal']['numbers']
        self.assertAlmostEqual(n['lam_lo'], lo_D, delta=1e-4)
        self.assertLess(n['power_at_room'], n['power_e1'])
        self.assertAlmostEqual(n['rho_eff'], max(n['lam_hi'] / n['mu_h'], x['rho_mean']), places=5)

    def test_two_eligible_topics_plan_the_least_disruptive(self):
        d = vder('large-both-single-replica')
        T = {t['queue']: t['params']['fault_duration_s']['value'] for t in d['targets']}
        self.assertEqual(d['planned']['queue'], min(T, key=lambda q: (T[q], q)))
        self.assertEqual(sorted(T), ['audit', 'events'])


class TestHelpers(unittest.TestCase):
    def test_numeric_helpers(self):
        lo, hi = f07.poisson_ci(180, 300, 1.0, 0.95)
        self.assertTrue(lo < 0.6 < hi)
        lo2, hi2 = f07.poisson_ci(180, 300, 4.0, 0.95)
        self.assertTrue(lo2 < lo and hi2 > hi)
        self.assertEqual(f07.tail_k(0.05, 10, 0.6), 11)
        self.assertEqual(f07.tail_k(0.05, 10, 0.0), 1)
        T = f07.grow_time(0.3, 0.6, 1.0, 20.0, 0.8)
        self.assertAlmostEqual(0.3 * T - f07.z(0.8) * math.sqrt(0.6 * T), 20.0, places=6)
        self.assertEqual(f07.grow_time(0.0, 0.6, 1.0, 20.0, 0.8), math.inf)
        t = f07.drain_time(100.0, 2.0, 0.6, 1.645)
        self.assertAlmostEqual(1.4 * t - 1.645 * math.sqrt(2.6 * t), 100.0, places=6)
        self.assertEqual(f07.drain_time(100.0, 0.6, 0.6, 1.645), math.inf)
        self.assertEqual(f07.drain_time(-1.0, 2.0, 0.6, 1.645), 0.0)

    def test_no_hard_coded_alpha_power_or_concurrency(self):
        self.assertFalse(hasattr(f07, 'POLICY'), 'the V1-era POLICY constant is gone: alpha / power come from the I3 policy')
        self.assertFalse(hasattr(f07, 'CONSUMER_CONCURRENCY'))
        for k in ('PAUSE_SETTLE_S', 'EFFECT_OFFSET_S', 'BASELINE_WINDOW_S', 'PAUSE_INFLIGHT_RECORDS', 'K3_SLACK_FRACTION'):
            self.assertFalse(hasattr(f07, k), 'D-CONST-1: %s is derived per world, not a V1 constant' % k)
        with open(f07.__file__) as fh:
            src = fh.read()
        for frag in ("'alpha_effect': 0.05", "'power': 0.8"):
            self.assertNotIn(frag, src)


if __name__ == '__main__':
    unittest.main()
