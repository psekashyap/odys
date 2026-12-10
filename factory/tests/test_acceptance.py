"""Tests for the derived acceptance compiler (acceptance.py) and its simulation validation (stdlib unittest; synthetic worlds with a
fixed RNG seed; the r4-review replay uses the in-repo derive_out records; no cluster, no V1 evidence read).

  nice -n 19 python3 -I -B factory/tests/test_acceptance.py
"""
import bisect
import copy
import json
import math
import os
import random
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from factory import acceptance as acc, derive as d, science_policy as sp  # noqa: E402

FREEZE = '2026-11-05T12:00:00Z'
SEAL = '2026-11-05T11:45:00Z'                         # the Gate-A stage seal: evidence ends before it, the freeze follows within 1800 s
T0 = d.compound.ts('2026-11-05T11:00:00Z')
NW = 1200                                             # 100 min of 5 s Gate-A windows: >= K_REP x the judged windows
POLICY = sp.default_policy()
BOUNDS = {'baseline_s': [30.0, 1200.0], 'pre_injection_s': [30.0, 600.0], 'ttl_s': [30.0, 900.0], 'recovery_s': [30.0, 900.0],
          'total_s': 3599.0 - 600.0, 'source': 'synthetic class-S bounds (V2-SC-1 r3 section 0 E2 wall clock 3599 s minus deploy / '
                                                'warm / teardown 600 s)', 'sha256': 'b' * 64, 'at': '2026-11-01T00:00:00Z',
          'seal_to_freeze_max_s': 1800.0}
SKEW = d.num(1.0, 'MEASURED', 'synthetic clock-skew bound', at='2026-11-05T10:00:00Z')
FINE_LE = sorted(set([round(0.001 * 1.15 ** i, 9) for i in range(70)] + [0.25]))   # geometric 1 ms .. ~17 s (ratio 1.15) + the 0.25 s
#                                                                                  lock-wait bound


def lognorm_cdf(x, mu, sg):
    if x <= 0:
        return 0.0
    return 0.5 * (1 + math.erf((math.log(x) - mu) / (sg * math.sqrt(2))))


def bucket_probs(le, mu, sg, shift=0.0):
    ps, prev = [], 0.0
    for b in le:
        c = lognorm_cdf(b - shift, mu, sg)
        ps.append(max(0.0, c - prev))
        prev = c
    ps.append(max(0.0, 1 - prev))
    return ps


def multinomial(rng, n, ps):
    out, rem, rp = [], n, 1.0
    for p in ps[:-1]:
        if rem <= 0 or rp <= 0:
            out.append(0)
            continue
        k = rng.binomialvariate(rem, min(1.0, max(0.0, p / rp)))
        out.append(k)
        rem -= k
        rp -= p
    out.append(rem)
    return out


def cum_map(le, counts):
    run, cum = 0.0, {}
    for b, c in zip(le, counts):
        run += c
        cum[repr(b)] = run
    cum['+Inf'] = run + counts[-1]
    return cum


def poisson(rng, mu):
    if mu < 30:
        L, k, p = math.exp(-mu), 0, 1.0
        while True:
            p *= rng.random()
            if p <= L:
                return k
            k += 1
    return max(0, int(round(rng.gauss(mu, math.sqrt(mu)))))


class World:
    """A synthetic healthy world: Poisson arrivals, binomial non-2xx, lognormal latency on a fixed bucket layout."""

    def __init__(self, ns_rps, tgt_rps, p0_ns, p0_t, mu_ns=math.log(0.02), sg_ns=0.6, mu_t=math.log(0.01), sg_t=0.5, le=FINE_LE,
                 slot_rps=None, mu_s=math.log(0.002), sg_s=0.4, queue=None):
        self.ns, self.t, self.p_ns, self.p_t = ns_rps, tgt_rps, p0_ns, p0_t
        self.mu_ns, self.sg_ns, self.mu_t, self.sg_t, self.le = mu_ns, sg_ns, mu_t, sg_t, le
        self.slot, self.mu_s, self.sg_s, self.queue = slot_rps, mu_s, sg_s, queue

    def segment(self, rng, nw=NW, step=5.0, eid='w-healthy', start=None):
        if start is None:
            start = d.compound.ts(SEAL) - 60 - nw * step
        tr, te, nr, ne = [], [], [], []
        lat_t, lat_ns, win_t, win_ns = [0] * (len(self.le) + 1), [0] * (len(self.le) + 1), [], []
        pt, pn = bucket_probs(self.le, self.mu_t, self.sg_t), bucket_probs(self.le, self.mu_ns, self.sg_ns)
        so, lat_s, win_s = [], [0] * (len(self.le) + 1), []
        ps = bucket_probs(self.le, self.mu_s, self.sg_s)
        qd, qc, qh = [], [], []
        for _ in range(nw):
            a = poisson(rng, self.t * step)
            b = poisson(rng, (self.ns - self.t) * step)
            ea = rng.binomialvariate(a, self.p_t) if a else 0
            eb = rng.binomialvariate(b, self.p_ns) if b else 0
            tr.append(a), te.append(ea), nr.append(a + b), ne.append(ea + eb)
            ct = multinomial(rng, a, pt)
            cn = [x + y for x, y in zip(ct, multinomial(rng, b, pn))]
            lat_t = [x + y for x, y in zip(lat_t, ct)]
            lat_ns = [x + y for x, y in zip(lat_ns, cn)]
            win_t.append(cum_map(self.le, ct))
            win_ns.append(cum_map(self.le, cn))
            if self.slot:
                o = poisson(rng, self.slot * step)
                so.append(o)
                cs = multinomial(rng, o, ps)
                lat_s = [x + y for x, y in zip(lat_s, cs)]
                win_s.append(cum_map(self.le, cs))
            if self.queue:
                c = poisson(rng, self.queue['rate'] * step)
                qc.append(c)
                qh.append(c * self.queue['handler_s'])
                qd.append(0 if rng.random() > self.queue['rate'] * self.queue['handler_s'] / self.queue['conc'] else 1)
        files = {'prometheus-export/http_requests_total.json': 'c' * 64, 'prometheus-export/%s.json' % eid: 'd' * 64}
        s = {'evidence_id': eid, 'episode_id': 'ep-gate-a', 'phase': 'healthy_episode', 'start': start, 'end': start + nw * step,
             'step_s': step, 'source': 'synthetic', 'sha256': d.common.sha256_obj(files), 'files_read': files,
             'target': {'requests': tr, 'errors': te}, 'namespace': {'requests': nr, 'errors': ne},
             'latency': {'target': cum_map(self.le, lat_t), 'namespace': cum_map(self.le, lat_ns)},
             'latency_windows': {'target': win_t, 'namespace': win_ns}, 'scrape': {'gaps_s': [step] * (nw - 1)}}
        if self.slot:
            s['slot'] = {'ops': so}
            s['latency']['slot'] = cum_map(self.le, lat_s)
            s['latency_windows']['slot'] = win_s
        if self.queue:
            s['queue'] = {'depth': qd, 'consumed': qc, 'handler_s': qh}
        return s


def P(v, src='synthetic I2 mechanism parameter', prov='DECLARED'):
    kw = {'evidence_id': 'w-healthy'} if prov == 'MEASURED' else {}
    return d.num(v, prov, src, at='2026-11-05T09:00:00Z', **kw)


def requirements(family, **params):
    mp = {'F06': {'error_fraction': P(1.0), 'coverage': P(1.0)}, 'F03': {'error_fraction': P(0.3), 'coverage': P(1.0)},
          'F02': {'latency_ms': P(250.0), 'coverage': P(1.0)}, 'F05': {'latency_ms': P(100.0), 'coverage': P(1.0)},
          'F09': {'latency_ms': P(100.0), 'coverage': P(1.0)},
          'F07': {'consumer_concurrency': P(1.0)}, 'F08': {'consumer_concurrency': P(1.0), 'delay_ms': P(2000.0)},
          'F01': {'replacement_ready_s': P(30.0, prov='MEASURED'), 'target_replicas': P(2.0)},
          'F04': {'update_share': P(0.5), 'lock_timeout_ms': P(500.0)}}[family]
    mp.update({k: P(v) for k, v in params.items()})
    return {'schema': 'odys.factory.v2.fault-requirements.v1', 'family': family, 'actuator': d.MECHANISMS[family]['actuator'],
            'declared_at': '2026-11-05T09:00:00Z', 'mechanism_params': mp, 'queues': family in ('F07', 'F08')}


def inputs_for(world, family, seed=11, nw=NW, req=None, **kw):
    rng = random.Random(seed)
    seg = world.segment(rng, nw=nw)
    x = {'derivation_id': 'acc-%s' % family, 'family': family, 'freeze_at': FREEZE, 'evidence': [seg], 'clock_skew_s': SKEW,
         'stage': {'sealed_at': SEAL, 'sha256sums_sha256': '5' * 64}, 'subject': 'w-test.%s' % family,
         'requirements': req or requirements(family), 'science_policy': POLICY, 'bounds': copy.deepcopy(BOUNDS),
         'identity': {'campaign_id': 'CAMP-V2-TEST', 'cluster_uid': 'uid-test'}, 'signer': 'Test Operator'}
    x['planned_params'] = {k: v for k, v in x['requirements']['mechanism_params'].items() if v.get('provenance') == 'DECLARED'}
    x.update(kw)
    return x


SMALL = World(ns_rps=20.0, tgt_rps=5.0, p0_ns=0.002, p0_t=0.002)
LARGE = World(ns_rps=60.0, tgt_rps=15.0, p0_ns=0.001, p0_t=0.001)


def compiled(world, family, **kw):
    return d.derive(inputs_for(world, family, **kw))


class TestPolicy(unittest.TestCase):
    def test_policy_valid_and_sha_pinned(self):
        self.assertEqual(sp.validate(POLICY), [])
        from factory.iface import validate_any
        self.assertEqual(validate_any(POLICY), [])
        self.assertFalse(POLICY['v1_defaults_used'])
        bad = dict(POLICY, power=0.5)                                     # altered without restamping
        self.assertTrue(any('content_sha256' in w for w in sp.validate(bad)))
        bad2 = d.common.stamp(dict({k: v for k, v in POLICY.items() if k != 'content_sha256'}, attenuation={'value': 0.3, 'justification': 'x'}))
        self.assertTrue(any('attenuation' in w for w in sp.validate(bad2)))
        me = copy.deepcopy(POLICY['minimum_effect'])
        me['F06']['target_non2xx_ratio_delta']['baseline_quantity'] = 'target.p0'        # an entry not relative to its rule's quantity
        bad3 = d.common.stamp(dict({k: v for k, v in POLICY.items() if k != 'content_sha256'}, minimum_effect=me))
        self.assertTrue(any('F06' in w for w in sp.validate(bad3)))
        me = copy.deepcopy(POLICY['minimum_effect'])
        me['F03']['binomial_fraction_consistency']['value'] = 1.2                         # a relative entry must be a fraction in (0, 1)
        bad4 = d.common.stamp(dict({k: v for k, v in POLICY.items() if k != 'content_sha256'}, minimum_effect=me))
        self.assertTrue(any('F03' in w for w in sp.validate(bad4)))


class TestTwoWorlds(unittest.TestCase):
    """Same code, different worlds: different justified requirements, each with provenance."""

    @classmethod
    def setUpClass(cls):
        cls.s = compiled(SMALL, 'F06')
        cls.l = compiled(LARGE, 'F06')

    def test_both_compile(self):
        for r in (self.s, self.l):
            self.assertIn(r['status'], ('COMPILED', 'COMPILED_PARTIAL'), r.get('refusals'))
            self.assertTrue(acc.verify(r))

    def test_requirements_differ(self):
        ws, wl = self.s['windows'], self.l['windows']
        self.assertNotEqual(ws, wl)
        self.assertGreater(ws['effect_s'] + ws['baseline_s'], wl['effect_s'] + wl['baseline_s'])
        ts, tl = self.s['tolerances'], self.l['tolerances']
        self.assertNotEqual(ts['post_recovery'], tl['post_recovery'])
        self.assertNotEqual(ts['families'], tl['families'])
        self.assertNotEqual(ts['baseline']['min_requests_per_second'], tl['baseline']['min_requests_per_second'])

    def test_every_check_states_its_science(self):
        for r in (self.s, self.l):
            for c in r['checks']:
                for k in ('H0', 'H1', 'direction', 'meaning', 'alpha', 'alpha_allocation', 'power', 'power_required', 'mde',
                          'n_required', 'ess_rule', 'threshold', 'status'):
                    self.assertIn(k, c, (c['id'], k))
                self.assertEqual(c['status'], 'COMPILED', c)
                self.assertGreaterEqual(c['power'], c['power_required'] - 1e-12, c['id'])
                if c['group'] == 'rejection':
                    self.assertAlmostEqual(c['alpha'], r['holm']['alpha_per_check'])
            self.assertAlmostEqual(r['holm']['alpha_per_check'] * r['holm']['m'], 0.05)
            self.assertIn('NOT controlled', r['controlled'])

    def test_no_v1_number_governs(self):
        """Replacing the V1 reference table changes no compiled value: v1_reference is a label, never a floor / cap / veto."""
        saved = dict(acc.V1_REFERENCE)
        try:
            for k in acc.V1_REFERENCE:
                acc.V1_REFERENCE[k] = 1e-6 if isinstance(acc.V1_REFERENCE[k], float) else 10 ** 6
            r2 = compiled(SMALL, 'F06')
        finally:
            acc.V1_REFERENCE.clear()
            acc.V1_REFERENCE.update(saved)
        self.assertEqual(r2['tolerances'], self.s['tolerances'])
        self.assertEqual(r2['windows'], self.s['windows'])
        for c in self.s['checks']:
            if c.get('v1_reference'):
                self.assertFalse(c['v1_reference']['governs'])


class TestRefusals(unittest.TestCase):
    def test_stale_gate_a_segment_refused(self):
        """MAX_GATE_A_AGE_S (7 d): an oldest Gate-A segment starting more than 7 days before freeze_at is refused, with its age."""
        x = inputs_for(SMALL, 'F03')
        old = copy.deepcopy(x['evidence'][0])
        old['evidence_id'] = 'w-old'
        old['start'] -= 8 * 86400.0
        old['end'] -= 8 * 86400.0
        x['evidence'] = [old] + x['evidence']
        r = d.derive(x)
        self.assertEqual(r['status'], 'REFUSED')
        self.assertTrue(any('MAX_GATE_A_AGE_S' in z['detail'] and 'd) before freeze_at' in z['detail'] for z in r['refusals']),
                        r['refusals'])

    def test_evidence_key_resolution(self):
        """iface 1.11: an I2 evidence_key resolves against its segment's sub-series (slots, services, gate_a, gate_a.per_service)."""
        shape = acc._shape({'slots': {'svc-a/pg': {'ops': [1]}}, 'services': {'svc-a': {}},
                            'gate_a': {'crash_to_ready_s': 3.0, 'per_service': {'svc-a': {'undo_s': 1.0}}}})
        for ok in ('slots["svc-a/pg"]', 'services["svc-a"]', 'gate_a.crash_to_ready_s', 'gate_a.per_service["svc-a"].undo_s'):
            self.assertTrue(acc.resolve_evidence_key(shape, ok), ok)
        for bad in ('slots["svc-b/pg"]', 'gate_a.missing', 'gate_a.per_service["svc-b"].undo_s', 'queues["x"]', 'slots[svc]'):
            self.assertFalse(acc.resolve_evidence_key(shape, bad), bad)

    def test_infeasible_world_refused_with_numbers(self):
        tiny = World(ns_rps=0.3, tgt_rps=0.05, p0_ns=0.01, p0_t=0.01)
        r = compiled(tiny, 'F03', req=requirements('F03', error_fraction=0.05))
        self.assertEqual(r['status'], 'REFUSED')
        self.assertIsNone(r['tolerances'])
        self.assertTrue(any(x['class'] == 'STATISTICAL_POWER' for x in r['refusals']), r['refusals'])
        diag = r['diagnostics']
        self.assertTrue(diag)
        for x in diag:
            self.assertIn('why', x)
        self.assertTrue(any(isinstance(x.get('power'), float) and x['power'] < x['power_required'] for x in diag), diag)

    def test_post_freeze_inputs_refused(self):
        for mut in (lambda x: x['evidence'][0].update(end=d.compound.ts(FREEZE) + 1),
                    lambda x: x['requirements']['mechanism_params']['error_fraction'].update(at='2026-11-05T12:00:01Z'),
                    lambda x: x['requirements'].update(declared_at='2026-11-05T13:00:00Z'),
                    lambda x: x.update(derived_at='2026-11-05T12:30:00Z'),
                    lambda x: x['bounds'].update(at='2026-11-06T00:00:00Z'),
                    lambda x: x.update(target_episode={'episode_id': 'ep-t', 'onset_at': '2026-11-05T11:59:00Z'})):
            x = inputs_for(SMALL, 'F06')
            mut(x)
            r = d.derive(x)
            self.assertEqual(r['status'], 'REFUSED')
            self.assertTrue(any(f['class'] == 'POST_FREEZE_INPUT' for f in r['refusals']), r['refusals'])

    def test_fault_phase_evidence_refused(self):
        x = inputs_for(SMALL, 'F06')
        x['evidence'][0]['phase'] = 'effect'
        r = d.derive(x)
        self.assertTrue(any(f['class'] == 'NOT_PRE_INJECTION' for f in r['refusals']))

    def test_unsupported_listed_never_dropped(self):
        req = requirements('F04')
        req['signals'] = [{'metric': 'slot_op_rate_ratio', 'role': 'effect'}, {'metric': 'ns_non2xx_ratio_delta', 'role': 'effect'},
                          {'metric': 'slot_lock_wait_ratio', 'role': 'evidence'},
                          {'metric': 'slot_lock_timeout_55p03_ratio', 'role': 'effect'}]
        w = World(ns_rps=60.0, tgt_rps=15.0, p0_ns=0.001, p0_t=0.001, slot_rps=20.0)
        r = compiled(w, 'F04', req=req)
        names = {u['metric'] for u in r['unsupported']}
        self.assertTrue({'slot_lock_wait_ratio', 'slot_lock_timeout_55p03_ratio'} <= names, r['unsupported'])
        if r['status'] != 'REFUSED':
            self.assertEqual(r['status'], 'COMPILED_PARTIAL')

    def test_mechanism_param_required(self):
        req = requirements('F02')
        del req['mechanism_params']['latency_ms']
        r = compiled(LARGE, 'F02', req=req)
        self.assertEqual(r['status'], 'REFUSED')
        self.assertIn('latency_ms', json.dumps(r['diagnostics']))


# ---------------------------------------------------------------- simulation: false-rejection and power

def window_counts(rng, rate, T):
    return poisson(rng, rate * T)


def interp_p95(le, counts):
    q = d.quantile_from_buckets({(math.inf if k == '+Inf' else float(k)): v for k, v in cum_map(le, counts).items()}, 0.95)
    return q['x'] if q else math.nan


def ns_window(rng, w, T, p_t_extra=0.0, shift_t=0.0, scale=1.0):
    """One namespace window: (requests, errors, p95) with an optional target error excess, target latency shift (seconds) or a
    namespace-wide multiplicative latency change (scale: every p95 moves by exactly that factor)."""
    a = poisson(rng, w.t * T)
    b = poisson(rng, (w.ns - w.t) * T)
    ea = rng.binomialvariate(a, min(1.0, w.p_t + p_t_extra)) if a else 0
    eb = rng.binomialvariate(b, w.p_ns) if b else 0
    ls = math.log(scale)
    ct = multinomial(rng, a, bucket_probs(w.le, w.mu_t + ls, w.sg_t, shift_t))
    cn = [x + y for x, y in zip(ct, multinomial(rng, b, bucket_probs(w.le, w.mu_ns + ls, w.sg_ns)))]
    return {'n': a + b, 'e': ea + eb, 'p95': interp_p95(w.le, cn), 'tn': a, 'te': ea, 'tp95': interp_p95(w.le, ct)}


def episode_rejects(rng, w, rec, extra_post=0.0, pre_scale=1.0):
    """Q01 rejection-family decision on a healthy (null) episode: baseline, pre-injection, post-recovery, family recovery."""
    t = rec['tolerances']
    W = rec['windows']
    B = ns_window(rng, w, W['baseline_s'])
    Pw = ns_window(rng, w, W['pre_injection_s'], scale=pre_scale)
    R = ns_window(rng, w, W['recovery_s'], p_t_extra=extra_post)
    rej = []
    bl = t['baseline']
    if B['n'] == 0 or B['e'] / B['n'] > bl['max_non2xx_ratio']:
        rej.append('baseline.non2xx')
    if B['n'] / W['baseline_s'] < bl['min_requests_per_second']:
        rej.append('baseline.rps')
    for name, X, s in (('pre', Pw, t['pre_injection']), ('post', R, t['post_recovery'])):
        if X['n'] == 0 or abs(X['e'] / X['n'] - B['e'] / B['n']) > s['non2xx_abs_delta']:
            rej.append(name + '.non2xx')
        if not B['p95'] > 0 or abs(X['p95'] - B['p95']) / B['p95'] > s['p95_rel_delta']:
            rej.append(name + '.p95')
    fam = list(t['families'].values())[0]
    for c in fam.get('recovery', []):
        if c['metric'] == 'target_non2xx_ratio_delta':
            dlt = (R['te'] / R['tn'] if R['tn'] else 0.0) - (B['te'] / B['tn'] if B['tn'] else 0.0)
            if dlt > c['value']:
                rej.append('family_recovery')
    return rej


class CWorld:
    """A correlated healthy world (review B-1; after the reviewer's sim_robust.py): AR(1) log-multipliers on the request rate, the
    error probability and the log-latency level (per 5 s step), Poisson arrivals, binomial non-2xx, lognormal per-request latency on
    FINE_LE; optionally a target-latency shift and an M/M/c-like queue (Poisson or batch arrivals, per-second service)."""

    def __init__(self, ns, tgt, p0, rho_r=0.0, sd_r=0.0, rho_e=0.0, sd_e=0.0, rho_l=0.0, sd_l=0.0, mu_l=math.log(0.02), sg=0.6, queue=None,
                 reg_dwell=None, reg_e=0.0, reg_l=0.0, inc_rate=0.0, inc_len=24, inc_e=1.0, inc_l=0.0):
        self.__dict__.update(ns=ns, tgt=tgt, p0=p0, rho_r=rho_r, sd_r=sd_r, rho_e=rho_e, sd_e=sd_e, rho_l=rho_l, sd_l=sd_l, mu_l=mu_l,
                             sg=sg, queue=queue, reg_dwell=reg_dwell, reg_e=reg_e, reg_l=reg_l, inc_rate=inc_rate, inc_len=inc_len,
                             inc_e=inc_e, inc_l=inc_l)
        self.last_state = None

    def start(self, rng):
        return {'z': [rng.gauss(0, 1) for _ in range(3)], 'depth': 0, 'reg': 1 if (self.reg_dwell and rng.random() < 0.5) else 0, 'inc': 0}

    def step(self, rng, st, p_extra=0.0, shift_t=0.0, scale=1.0, slow=None):
        zz = st['z']
        for i, rho in enumerate((self.rho_r, self.rho_e, self.rho_l)):
            zz[i] = rho * zz[i] + math.sqrt(1 - rho * rho) * rng.gauss(0, 1)
        if self.reg_dwell and rng.random() < 1.0 / self.reg_dwell:       # two-state regime (review RS3 / RS5), mean dwell in steps
            st['reg'] = 1 - st['reg']
        rg = st.get('reg', 0) - 0.5
        # compound-Poisson incidents (re-review #3 INC / INC2, after the reviewer's sim3.IWorld): start rate inc_rate per step, geometric
        # length (mean inc_len steps), error x inc_e and latency log-shift inc_l while active
        if st.get('inc', 0) > 0:
            st['inc'] -= 1
        elif self.inc_rate and rng.random() < self.inc_rate:
            st['inc'] = 1 + int(rng.expovariate(1.0 / self.inc_len))
        on = st.get('inc', 0) > 0
        m = math.exp(self.sd_r * zz[0] - self.sd_r ** 2 / 2)
        pe = min(1.0, self.p0 * math.exp(self.sd_e * zz[1] - self.sd_e ** 2 / 2) * math.exp(self.reg_e * rg) * (self.inc_e if on else 1.0))
        a = poisson(rng, self.tgt * STEP * m)
        b = poisson(rng, (self.ns - self.tgt) * STEP * m)
        ea = rng.binomialvariate(a, min(1.0, pe + p_extra)) if a else 0
        eb = rng.binomialvariate(b, pe) if b else 0
        mu = self.mu_l + self.sd_l * zz[2] + math.log(scale) + self.reg_l * rg + (self.inc_l if on else 0.0)
        ct, cn = [0] * (len(FINE_LE) + 1), [0] * (len(FINE_LE) + 1)
        for _ in range(a):
            i = bisect.bisect_left(FINE_LE, rng.lognormvariate(mu, self.sg) + shift_t)
            ct[i] += 1
            cn[i] += 1
        for _ in range(b):
            cn[bisect.bisect_left(FINE_LE, rng.lognormvariate(mu, self.sg))] += 1
        q = None
        if self.queue:
            Q = self.queue
            cons = 0
            for _ in range(int(STEP)):                       # 1 s sub-steps
                arr = poisson(rng, Q['rate'] / Q.get('batch', 1)) * Q.get('batch', 1)
                st['depth'] += arr
                mu_s = (Q['conc'] / Q['handler_s']) if slow is None else slow
                srv = min(st['depth'], poisson(rng, mu_s))
                st['depth'] -= srv
                cons += srv
            q = (st['depth'], cons, cons * Q['handler_s'])
        return a, ea, a + b, ea + eb, ct, cn, q

    def segments(self, rng, n=3, nw=NW, gap_steps=720):
        """D-STAT-4: n Gate-A segments of nw windows drawn from ONE continuing world, consecutive segments gap_steps apart (the
        world keeps evolving in the gaps); the last ends 60 s before the seal; last_state = the state at the last segment's end."""
        st = self.start(rng)
        for _ in range(60):
            self.step(rng, st)
        out = []
        for i in range(n):
            if i:
                for _ in range(gap_steps):
                    self.step(rng, st)
            seg = self.segment(rng, nw=nw, eid='w-healthy-%d' % (i + 1), state=st,
                               end=d.compound.ts(SEAL) - 60 - (n - 1 - i) * (nw + gap_steps) * STEP)
            out.append(seg)
        return out

    def segment(self, rng, nw=NW, eid='w-healthy', state=None, end=None):
        st = self.start(rng) if state is None else state
        for _ in range(60 if state is None else 0):          # warm the AR states and the queue
            self.step(rng, st)
        rec = {k: [] for k in ('tr', 'te', 'nr', 'ne', 'wt', 'wn', 'qd', 'qc', 'qh')}
        lt, ln = [0] * (len(FINE_LE) + 1), [0] * (len(FINE_LE) + 1)
        for _ in range(nw):
            a, ea, n, e, ct, cn, q = self.step(rng, st)
            for k, v in (('tr', a), ('te', ea), ('nr', n), ('ne', e)):
                rec[k].append(v)
            rec['wt'].append(cum_map(FINE_LE, ct))
            rec['wn'].append(cum_map(FINE_LE, cn))
            lt = [x + y for x, y in zip(lt, ct)]
            ln = [x + y for x, y in zip(ln, cn)]
            if q:
                rec['qd'].append(q[0])
                rec['qc'].append(q[1])
                rec['qh'].append(q[2])
        self.last_state = copy.deepcopy(st)
        start = (d.compound.ts(SEAL) - 60 if end is None else end) - nw * STEP
        files = {'prometheus-export/http_requests_total.json': 'c' * 64, 'prometheus-export/%s.json' % eid: 'd' * 64}
        s = {'evidence_id': eid, 'episode_id': 'ep-gate-a', 'phase': 'healthy_episode', 'start': start, 'end': start + nw * STEP,
             'step_s': STEP, 'source': 'synthetic', 'sha256': d.common.sha256_obj(files), 'files_read': files,
             'target': {'requests': rec['tr'], 'errors': rec['te']}, 'namespace': {'requests': rec['nr'], 'errors': rec['ne']},
             'latency': {'target': cum_map(FINE_LE, lt), 'namespace': cum_map(FINE_LE, ln)},
             'latency_windows': {'target': rec['wt'], 'namespace': rec['wn']}, 'scrape': {'gaps_s': [STEP] * (nw - 1)}}
        if self.queue:
            s['queue'] = {'depth': rec['qd'], 'consumed': rec['qc'], 'handler_s': rec['qh']}
        return s


class RWorld(CWorld):
    """The re-review #3 / #4 reviewer's generator (scratch r3 / r4 simlib.CWorld), with this suite's step interface: latent AR(1)
    rate / error / latency factors and an optional common factor, drawn BEFORE the step's counts (the reviewer's draw order), a
    two-state regime and a periodic latency term. Its RNG stream differs from CWorld's, so the same world parameters give other
    Gate-A samples (re-review #4: W7 on this generator compiled 2 / 10 seeds at 3b04036)."""

    def __init__(self, ns, tgt, p0, cf_rho=0.0, cf_r=0.0, cf_e=0.0, cf_l=0.0, per=None, per_l=0.0, **kw):
        CWorld.__init__(self, ns, tgt, p0, **kw)
        self.__dict__.update(cf_rho=cf_rho, cf_r=cf_r, cf_e=cf_e, cf_l=cf_l, per=per, per_l=per_l)

    def start(self, rng):
        reg = 1 if (self.reg_dwell and rng.random() < 0.5) else 0
        return [rng.gauss(0, 1), rng.gauss(0, 1), rng.gauss(0, 1), rng.gauss(0, 1), reg, rng.randrange(self.per or 1), 0]

    def latent(self, rng, st):
        """The reviewer's CWorld.latent + IWorld incidents (sim3.IWorld): AR updates, regime, period, then the incident state."""
        for i, rho in enumerate((self.rho_r, self.rho_e, self.rho_l, self.cf_rho)):
            st[i] = rho * st[i] + math.sqrt(1 - rho * rho) * rng.gauss(0, 1)
        if self.reg_dwell and rng.random() < 1.0 / self.reg_dwell:
            st[4] = 1 - st[4]
        if self.per:
            st[5] = (st[5] + 1) % self.per
        m = math.exp(self.sd_r * st[0] + self.cf_r * st[3] - (self.sd_r ** 2 + self.cf_r ** 2) / 2)
        pe = min(1.0, self.p0 * math.exp(self.sd_e * st[1] + self.cf_e * st[3] - (self.sd_e ** 2 + self.cf_e ** 2) / 2)
                 * math.exp(self.reg_e * (st[4] - 0.5)))
        mu = self.mu_l + self.sd_l * st[2] + self.cf_l * st[3] + self.reg_l * (st[4] - 0.5)
        if self.per:
            mu += self.per_l * math.sin(2 * math.pi * st[5] / self.per)
        if st[6] > 0:
            st[6] -= 1
        elif self.inc_rate and rng.random() < self.inc_rate:
            st[6] = 1 + int(rng.expovariate(1.0 / self.inc_len))
        if st[6] > 0:
            pe, mu = min(1.0, pe * self.inc_e), mu + self.inc_l
        return m, pe, mu

    def segments(self, rng, n=3, nw=NW, gap_steps=720):
        """The reviewer's sim5.pooled_continuing draw order: warm-up and gaps advance the LATENT state only (no count draws)."""
        st = self.start(rng)
        for _ in range(60):
            self.latent(rng, st)
        out = []
        for i in range(n):
            if i:
                for _ in range(gap_steps):
                    self.latent(rng, st)
            out.append(self.segment(rng, nw=nw, eid='w-healthy-%d' % (i + 1), state=st,
                                    end=d.compound.ts(SEAL) - 60 - (n - 1 - i) * (nw + gap_steps) * STEP))
        return out

    def step(self, rng, st, p_extra=0.0, shift_t=0.0, scale=1.0, slow=None):
        m, pe, mu = self.latent(rng, st)
        mu += math.log(scale)
        a = poisson(rng, self.tgt * STEP * m)
        b = poisson(rng, (self.ns - self.tgt) * STEP * m)
        ea = rng.binomialvariate(a, min(1.0, pe + p_extra)) if a else 0
        eb = rng.binomialvariate(b, pe) if b else 0
        ct, cn = [0] * (len(FINE_LE) + 1), [0] * (len(FINE_LE) + 1)
        for _ in range(a):
            i = bisect.bisect_left(FINE_LE, rng.lognormvariate(mu, self.sg) + shift_t)
            ct[i] += 1
            cn[i] += 1
        for _ in range(b):
            cn[bisect.bisect_left(FINE_LE, rng.lognormvariate(mu, self.sg))] += 1
        return a, ea, a + b, ea + eb, ct, cn, None


STEP = 5.0


def cwin(w, rng, st, T, **kw):
    out = {'tn': 0, 'te': 0, 'n': 0, 'e': 0, 'qmax': 0}
    cn, ct = [0] * (len(FINE_LE) + 1), [0] * (len(FINE_LE) + 1)
    for _ in range(int(round(T / STEP))):
        a, ea, n, e, c1, c2, q = w.step(rng, st, **kw)
        out['tn'] += a
        out['te'] += ea
        out['n'] += n
        out['e'] += e
        ct = [x + y for x, y in zip(ct, c1)]
        cn = [x + y for x, y in zip(cn, c2)]
        if q:
            out['qmax'] = max(out['qmax'], q[0])
    out['p95'], out['tp95'] = interp_p95(FINE_LE, cn), interp_p95(FINE_LE, ct)
    return out


def cskip(w, rng, st, T, **kw):
    for _ in range(int(round(T / STEP))):
        w.step(rng, st, **kw)


def c_guard(rec, B, W, P=None, R=None):
    """The episode-vs-Gate-A guards as the evaluator judges them: any departure -> INCONCLUSIVE (not a rejection)."""
    wins = {'baseline': (B, W['baseline_s']), 'pre_injection': (P, W['pre_injection_s'])}     # D-STAT-2: pre-injection only
    for c in rec['checks']:
        if c['group'] != 'guard':
            continue
        Z, T = wins[c.get('window') or 'baseline']
        if Z is None:
            continue
        k = T / STEP
        x = {'ratio': (Z['e'] / Z['n']) if Z['n'] else 0.0, 'p95': Z['p95'], 'lograte': math.log((Z['n'] + 0.5) / k)}[c['stat']]
        if not (abs(x - c['reference']) <= c['threshold']):
            return True
    return False


def exact_reject(chk, B, X, d, a):
    """The evaluator's exact baseline-relative binomial test (lead ruling; iface 1.7 amended D-STAT-1): on the dispersion-deflated
    effective counts floor(k / infl), floor(n / infl) (infl = the check's pinned inflation), reject H0 p_w <= p_B + d when the window
    count exceeds the Binomial(n_w, min(1, U_B + d)) upper a/2 quantile, U_B = Clopper-Pearson upper of the baseline at a/2."""
    infl = max(1.0, (chk.get('ess_rule') or {}).get('inflation') or 1.0)
    from factory.iface import metrics as im          # iface 1.8 directional effective counts (k_w, n_b floor; n_w, k_b ceil)
    e = im.effective_counts('binomial_upper', infl, k_w=X['te'], n_w=X['tn'], k_b=B['te'], n_b=B['tn'])
    nb, kb, nw, kw = e['n_b'], e['k_b'], e['n_w'], e['k_w']
    if nb < 1 or nw < 1:
        return False
    q = min(1.0, acc.cp_upper(min(kb, nb), nb, a / 2) + d)
    if q >= 1:
        return False
    return min(kw, nw) > acc._cp_crit(nw, q, a / 2)


def exact_pass(ec, B, X, d):
    return exact_reject(ec, B, X, d, ec['alpha'])


SCIENTIFIC_ROLES = ('effect', 'recovery', 'post_recovery', 'baseline', 'stationarity', 'pre_injection')
INTEGRITY_CLASSES = ('freeze', 'identity', 'lifecycle', 'seal', 'tolerances_binding', 'telemetry_integrity', 'window_integrity')


def c_disposition(scientific_fails, guard_departed, integrity_fails=(), effect_passed=True):
    """D-STAT-5 as amended by D-STAT-5a: an integrity / precondition FAIL is never downgraded (INVALID, outside the false-REJECT claim);
    otherwise a MEASURED pre-injection guard departure downgrades every SCIENTIFIC FAIL to MISSING (INCONCLUSIVE); otherwise a
    scientific FAIL is a REJECT; otherwise PASS when the effect criteria pass, else REJECT (effect not shown)."""
    if integrity_fails:
        return 'INVALID'
    if guard_departed:
        return 'INCONCLUSIVE'
    if scientific_fails:
        return 'REJECT'
    return 'PASS' if effect_passed else 'REJECT'


def c_episode(w, rng, rec, eff=None, post=None, state=None, gap_steps=0, keep=False):
    """One contiguous episode under the compiled record: (rejection-family hits, effect criterion passed, guard INCONCLUSIVE).
    Every rejection-family hit here is a SCIENTIFIC check (baseline, pre-injection, post-recovery, family recovery): the simulated
    episodes are integrity-clean by construction (freeze, identity, seal, binding, telemetry and window integrity hold), so the
    disposition is c_disposition(rej, guard) and INVALID never arises.
    eff / post: step kwargs applied during the effect window / the judged recovery window (the null episode applies none).
    state: start from this latent state (the Gate-A end: the 'continuing' model) after gap_steps; else a fresh start."""
    t, W = rec['tolerances'], rec['windows']
    if state is not None:
        st = copy.deepcopy(state)
        cskip(w, rng, st, gap_steps * STEP)
    else:
        st = w.start(rng)
        cskip(w, rng, st, 60)
    B = cwin(w, rng, st, W['baseline_s'])
    P = cwin(w, rng, st, W['pre_injection_s'])
    cskip(w, rng, st, W['effect_offset_s'], **(eff or {}))
    X = cwin(w, rng, st, W['effect_s'], **(eff or {}))
    cskip(w, rng, st, W['recovery_offset_s'], **(post or {}))
    R = cwin(w, rng, st, W['recovery_s'], **(post or {}))
    gd = c_guard(rec, B, W, P)
    r = lambda Z: Z['e'] / Z['n'] if Z['n'] else 0.0  # noqa: E731
    rt = lambda Z: Z['te'] / Z['tn'] if Z['tn'] else 0.0  # noqa: E731
    bl, rej = t['baseline'], []
    if not B['n'] or r(B) > bl['max_non2xx_ratio']:
        rej.append('base.err')
    if B['n'] / W['baseline_s'] < bl['min_requests_per_second']:
        rej.append('base.rps')
    if w.queue and B['qmax'] > bl['max_queue_depth']:
        rej.append('base.queue')
    for nm, Z, s in (('pre', P, t['pre_injection']), ('post', R, t['post_recovery'])):
        if abs(r(Z) - r(B)) > s['non2xx_abs_delta']:
            rej.append(nm + '.err')
        if not B['p95'] > 0 or abs(Z['p95'] - B['p95']) / B['p95'] > s['p95_rel_delta']:
            rej.append(nm + '.p95')
        if w.queue and Z['qmax'] > max(s['queue_depth_factor'] * B['qmax'], B['qmax'] + s['queue_depth_add']):
            rej.append(nm + '.queue')
    fam = list(t['families'].values())[0]
    by = {c['id']: c for c in rec['checks']}
    for c in fam.get('recovery', []):
        if c['metric'] == 'target_non2xx_ratio_delta' and rt(R) - rt(B) > c['value']:
            rej.append('fam.rec')
        if c['metric'] == 'target_non2xx_ratio_delta':
            rc = [k for k in by.values() if k['id'].startswith('recovery.') and k.get('metric') == 'target_non2xx_ratio_delta']
            if rc and exact_reject(rc[0], B, R, 0.0, rec['holm']['alpha_per_check']):
                rej.append('fam.rec.cp')                  # the evaluator's deflated union-bound CP test (D-STAT-1)
        if c['metric'] == 'target_http_p95_delta_s' and R['tp95'] - B['tp95'] > c['value']:
            rej.append('fam.rec')
    ok = True
    for c in fam['effect']:
        if c['metric'] == 'target_non2xx_ratio_delta':
            ok = ok and (rt(X) - rt(B)) >= c['value']
        elif c['metric'] == 'target_http_p95_delta_s':
            ok = ok and (X['tp95'] - B['tp95']) >= c['value']
    ok = ok and not gd
    if keep:
        return rej, ok, gd, {'B': B, 'X': X, 'R': R}
    return rej, ok, gd


def c_compile(w, fam, seed, req=None, nw=NW, segments=1, gap_steps=720):
    x = inputs_for(SMALL, fam, req=req or requirements(fam))
    x['evidence'] = ([w.segment(random.Random(seed), nw=nw)] if segments == 1 else
                     w.segments(random.Random(seed), n=segments, nw=nw, gap_steps=gap_steps))
    return d.derive(x)


def se3(p, n):
    return 3 * math.sqrt(max(p, 1e-9) * (1 - p) / n)


SIM_LOG = []          # (world, seed, model, status / rate) rows, printed at the end of the robust suite


class TestDispositionPrecedence(unittest.TestCase):
    def test_d_stat_5a_scope(self):
        """D-STAT-5a: the guard downgrade covers scientific checks only; an integrity / precondition FAIL is INVALID whatever the guards."""
        self.assertEqual(c_disposition(['post.err'], True), 'INCONCLUSIVE')
        self.assertEqual(c_disposition(['fam.rec'], False), 'REJECT')
        self.assertEqual(c_disposition([], True, effect_passed=True), 'INCONCLUSIVE')
        for ic in INTEGRITY_CLASSES:
            self.assertEqual(c_disposition([], True, integrity_fails=[ic]), 'INVALID')
            self.assertEqual(c_disposition(['pre.p95'], True, integrity_fails=[ic]), 'INVALID')
        self.assertEqual(c_disposition([], False), 'PASS')
        self.assertEqual(c_disposition([], False, effect_passed=False), 'REJECT')

    def test_zero_observation_windows_dropped_from_p95_memory(self):
        """F's question: a base window with zero observations is dropped from the p95 (and lock-share) unit series, as the V2
        evaluator does; it is never entered as 0.0."""
        le = ['0.01', '0.05', '+Inf']
        full, empty = {'0.01': 3.0, '0.05': 9.0, '+Inf': 10.0}, {'0.01': 0.0, '0.05': 0.0, '+Inf': 0.0}
        ws = acc.WinStats({'step_s': 5.0, 'segments': [{'n': 3, 'latency_windows': {'namespace': [full, empty, full]}}]},
                          {'namespace': le})
        seg = ws._series('p95', 'namespace')[0]
        u = ws._unit('p95', 'namespace', seg)[0]
        self.assertEqual(len(u), 2)
        self.assertTrue(all(x < 0 for x in u))                 # log-latency means; no 0.0 entry


class TestExactTestPower(unittest.TestCase):
    """The compiler sizes power under exactly the evaluator's union-bound Clopper-Pearson test (coordinator ruling): the power is
    the sum over the baseline count, never a plug-in U_B, and the binomial CDF is exact at every n."""
    def test_binomial_cdf_exact_large_n(self):
        for k, n, p in ((3, 50, 0.05), (40, 3000, 0.012), (130, 9000, 0.0125)):
            direct = sum(math.comb(n, j) * p ** j * (1 - p) ** (n - j) for j in range(k + 1))
            self.assertAlmostEqual(acc._binom_cdf(k, n, p), direct, places=11)

    def test_power_is_the_sum_over_the_baseline_count(self):
        nw, nb, p0, d, alt, a = 3000, 12000, 0.004, 0.006, 0.012, 0.025
        brute = 0.0
        for kb in range(0, 200):
            pm = acc._binom_cdf(kb, nb, p0) - acc._binom_cdf(kb - 1, nb, p0)
            q = min(1.0, acc.cp_upper(kb, nb, a / 2) + d)
            brute += pm * (1 - acc._binom_cdf(acc._cp_crit(nw, q, a / 2), nw, p0 + alt))
        r = acc.cp_test(nw, nb, p0, d, p0 + alt, a)
        self.assertLessEqual(r['power'], brute + 1e-9)                 # a lower bound ...
        self.assertAlmostEqual(r['power'], brute, places=6)            # ... that is exact when the grid is per count
        plug = 1 - acc._binom_cdf(r['critical_count_at_expected'], nw, p0 + alt)
        self.assertGreater(plug, r['power'] + 0.005)                   # the plug-in overstates it here (0.462 vs 0.453)

    def test_reproduces_the_gen_f_review_power_table(self):
        """REVIEW-GEN-F-DELTA-7ab50ff M-2 'power new' column (exact enumeration with the evaluator's functions)."""
        for nb, nw, pb, d, eff, a, want in ((720, 420, .01, .05, .10, .05, .79), (720, 420, .01, .05, .08, .05, .32),
                                            (720, 420, .05, .02, .06, .025, .21), (2000, 1000, .01, .01, .03, .05, .71)):
            self.assertAlmostEqual(acc.cp_test(nw, nb, pb, d, pb + eff, a)['power'], want, delta=0.006)

    def test_power_under_iface18_directional_rounding(self):
        """iface 1.8 D-1 / D-2 (gen-iface fcd8a06): the evaluator tests floor(k_w / infl) against Binomial(ceil(n_w / infl), U_B + d),
        U_B from ceil(k_B / infl) of floor(n_B / infl); the compiler's power is the brute-force sum under exactly that, with
        ceil(k_B / infl) taken at K_B + 1 (conservative), and is never above the floor / floor power."""
        from factory.iface import metrics as im
        nw_raw, nb_raw, infl, p0, d, alt, a = 1500.0, 6000.0, 1.7, 0.004, 0.006, 0.014, 0.025
        r = acc.cp_test(nw_raw, nb_raw, p0, d, p0 + alt, a, infl=infl)
        nb, nt, nk = im.eff_floor(nb_raw, infl), im.eff_ceil(nw_raw, infl), im.eff_floor(nw_raw, infl)
        brute = 0.0
        for kb in range(0, 150):
            pm = acc._binom_cdf(kb, nb, p0) - acc._binom_cdf(kb - 1, nb, p0)
            q = min(1.0, acc.cp_upper(min(nb, kb + 1), nb, a / 2) + d)
            brute += pm * (1 - acc._binom_cdf(acc._cp_crit(nt, q, a / 2), nk, p0 + alt))
        self.assertAlmostEqual(r['power'], brute, places=6)
        old = acc.cp_test(nw_raw / infl, nb_raw / infl, p0, d, p0 + alt, a)           # the 3b04036 floor / floor model
        self.assertLessEqual(r['power'], old['power'] + 1e-12)
        self.assertEqual((r['n_w'], r['n_w_test'], r['n_b']), (nk, nt, nb))

    def test_grouped_bound_is_conservative(self):
        nw, nb, p0, d, alt, a = 20000, 200000, 0.01, 0.004, 0.008, 0.025
        r = acc.cp_test(nw, nb, p0, d, p0 + alt, a)
        saved = acc.CP_GRID
        try:
            acc.CP_GRID = 4000
            fine = acc.cp_test(nw, nb, p0, d, p0 + alt, a)
        finally:
            acc.CP_GRID = saved
        self.assertLessEqual(r['power'], fine['power'] + 1e-9)
        self.assertLess(fine['power'] - r['power'], 0.02)


EF = 0.06           # the regression worlds' planned F03 error fraction (re-review #3: at 0.03 every world refuses on exact-test power)


class TestRobustSimulation(unittest.TestCase):
    """Fixed-seed Monte Carlo on correlated and regime-switching healthy worlds (review B-1 and its re-review): the contract is
    compiled from ONE 100-minute Gate-A segment and judged on contiguous episodes of the same world, under two episode models:
    random-start (a fresh latent start) and CONTINUING (the episode starts at the Gate-A end state after a gap uniform in 0..30 min,
    the seal -> freeze bound: the realistic conditional FWER of a compiled contract). For every compile seed the compiler either
    REFUSES (with numbers) or the SIMULATED family-wise false rejection is <= alpha_R + 3 Monte-Carlo SE under both models (a guard
    departure is INCONCLUSIVE, not a rejection). N_NULL = 600 null episodes per model, N_ALT = 300 per alternative."""
    N_NULL, N_ALT = 600, 300

    @classmethod
    def tearDownClass(cls):
        print('\n  robust simulation (world, compile seed, model, outcome):')
        for row in SIM_LOG:
            print('   %-28s cs%-3d %-10s %s' % row)

    def _null(self, w, rec, seed, state=None):
        """(check-level FWER: some rejection check fires, before guard precedence; disposition REJECT: a rejection with no guard
        departure; INCONCLUSIVE: a guard departure)."""
        rng = random.Random(seed)
        hits = disp = inc = 0
        for _ in range(self.N_NULL):
            rej, _, ic = c_episode(w, rng, rec, state=state, gap_steps=rng.randrange(0, 361) if state is not None else 0)
            hits += bool(rej)
            dd = c_disposition(rej, ic)
            disp += dd == 'REJECT'
            inc += dd == 'INCONCLUSIVE'
        return hits / self.N_NULL, disp / self.N_NULL, inc / self.N_NULL

    def _check_world(self, name, w, fam, req, seeds, continuing=True, random_start=True, level='check', segments=1, gap_steps=720):
        """level 'check': every compiled seed holds the CHECK-level FWER (before guard precedence) <= 0.05 + 3 SE (re-review #3).
        level 'disposition': the world is outside the Gate-A representativeness assumption (regime switches with dwell >> Gate-A;
        r6 R6-3.2b residual): the DISPOSITION-level REJECT rate is asserted, the check-level rate is logged and disclosed."""
        out, bad = [], []
        for cs in seeds:
            rec = c_compile(w, fam, cs, req, segments=segments, gap_steps=gap_steps)
            if rec['status'] == 'REFUSED':
                self.assertTrue(rec['refusals'], name)
                SIM_LOG.append((name, cs, '-', 'REFUSED: ' + rec['refusals'][0]['detail'][:110]))
                out.append(('REFUSED', cs))
                continue
            state = copy.deepcopy(w.last_state)
            for model, st in (('random', None), ('continuing', state)):
                if (model == 'random' and not random_start) or (model == 'continuing' and not continuing):
                    continue
                fw, disp, inc = self._null(w, rec, 1000 + cs, st)
                SIM_LOG.append((name, cs, model, 'check FWER %.3f +- %.3f, REJECT %.3f, INCONCLUSIVE %.3f' % (
                    fw, math.sqrt(max(fw, 1e-3) * (1 - fw) / self.N_NULL), disp, inc)))
                # re-review #3: every compiled seed holds CHECK-level FWER <= 0.05 within 3 MC SE (or the compiler refuses); every
                # seed runs and is logged before the assertion
                if (fw if level == 'check' else disp) > 0.05 + se3(0.05, self.N_NULL):
                    bad.append((name, cs, model, level, fw, disp))
                out.append(('FWER', cs, model, fw))
        self.assertFalse(bad, bad)
        return out

    def test_iid_world_compiles_and_holds(self):
        res = self._check_world('iid', CWorld(12, 4, 0.002), 'F03', requirements('F03', error_fraction=EF), seeds=(5, 7))
        self.assertTrue(any(r[0] == 'FWER' for r in res), res)

    def test_w7_bursts_098_ten_seeds(self):
        """W7 (stationary long-memory bursts 0.98 / 1.2) over 10 compile seeds: REFUSE or hold, both episode models."""
        self._check_world('W7 bursts 0.98/1.2', CWorld(12, 4, 0.002, rho_e=0.98, sd_e=1.2), 'F03',
                          requirements('F03', error_fraction=EF), seeds=range(5, 15))

    def test_d_stat_6a_reviewer_generator(self):
        """D-STAT-6a (re-review #5): under the FROZEN rules (3 segments, 1 h apart; unshrunk kurtosis screen at KURTOSIS_MAX) every
        INC / INC2 seed on the REVIEWER's generator (sim5.pooled_continuing draw order) refuses or holds the disposition bound,
        INC cs5 included; the benign worlds (iid, W2, RS5, rare long incidents) are compiled and their refusal rate logged: the
        screen must not refuse everything."""
        fails = []
        for nm, w, seeds in (('rev INC', RWorld(12, 4, 0.002, inc_rate=1 / 540.0, inc_len=24, inc_e=15.0), range(5, 11)),
                             ('rev INC2', RWorld(12, 4, 0.002, inc_rate=1 / 360.0, inc_len=18, inc_e=10.0, inc_l=0.5), range(5, 11))):
            try:
                self._check_world(nm, w, 'F03', requirements('F03', error_fraction=EF), seeds=seeds, random_start=False,
                                  level='disposition', segments=3, gap_steps=720)
            except AssertionError as e:
                fails.append(str(e))
        compiled = 0
        for nm, w, seeds in (('rev iid', RWorld(12, 4, 0.002), range(1, 9)), ('rev W2', RWorld(12, 4, 0.002, rho_e=0.9, sd_e=1.0), range(1, 7)),
                             ('rev RARE', RWorld(12, 4, 0.002, inc_rate=1 / 8640.0, inc_len=240, inc_e=8.0), range(5, 9))):
            n_ok = 0
            for cs in seeds:
                rec = c_compile(w, 'F03', cs, requirements('F03', error_fraction=EF), segments=3, gap_steps=720)
                n_ok += rec['status'] != 'REFUSED'
            SIM_LOG.append((nm, 0, 'benign', 'compiled %d / %d (false-refusal %.2f)' % (n_ok, len(seeds), 1 - n_ok / len(seeds))))
            compiled += n_ok
        self.assertGreater(compiled, 0)
        self.assertFalse(fails, fails)

    @unittest.skipUnless(os.environ.get('V2_SLOW_BENIGN') == '1', 'slow (48 compiles, ~40 min): set V2_SLOW_BENIGN=1')
    def test_benign_iid_refusal_rate_24_seeds(self):
        """Re-review #6 pre-adoption disclosure: the benign iid refusal rate under the FROZEN rule on 24 seeds of each generator
        (V2-SC-1-r6-BENIGN-REFUSAL-RATE.md: 8 / 24 and 5 / 24, pooled 13 / 48 = 0.27 at gen-a 0a09287 + follow-up)."""
        refused = {}
        for nm, mk in (('own', lambda: CWorld(12, 4, 0.002)), ('rev', lambda: RWorld(12, 4, 0.002))):
            n = 0
            for cs in range(1, 25):
                rec = c_compile(mk(), 'F03', cs, requirements('F03', error_fraction=EF), segments=3, gap_steps=720)
                n += rec['status'] == 'REFUSED'
            refused[nm] = n
            SIM_LOG.append(('benign iid 24 seeds ' + nm, 0, 'benign', 'refused %d / 24 (%.3f)' % (n, n / 24.0)))
        self.assertLess(sum(refused.values()), 48)

    def test_w7_reviewer_generator(self):
        """Re-review #4: W7 (0.98 / 1.2) on the REVIEWER's generator, 10 compile seeds, single-segment (a DRAFT below D-STAT-4) and
        under the FROZEN D-STAT-4 coverage (3 segments, 1 h apart): REFUSE or hold the DISPOSITION-level REJECT (D-STAT-5: the
        r6 claim); the check-level rate is logged (single-segment cs7 / cs13 ~0.13, 3-segment cs8 0.083 at 3b04036+)."""
        fails = []
        for nm, segs in (('W7 reviewer gen', 1), ('3seg W7 reviewer gen', 3)):
            try:
                self._check_world(nm, RWorld(12, 4, 0.002, rho_e=0.98, sd_e=1.2), 'F03', requirements('F03', error_fraction=EF),
                                  seeds=range(5, 15), random_start=False, segments=segs, gap_steps=720, level='disposition')
            except AssertionError as e:
                fails.append(str(e))
        self.assertFalse(fails, fails)

    def test_regime_rs5_errors(self):
        """RS5: error regime (mean dwell 4 h, x 6), continuing episodes. Disposition level: a 4 h regime is outside what a 100-min
        Gate-A represents (r6 R6-3.2b); re-review #3 / r5 R6-9: check-level 0.10-0.13 in 3 compiled seeds (disclosed)."""
        self._check_world('RS5 error regime 4h x6', CWorld(12, 4, 0.002, reg_dwell=2880, reg_e=1.8), 'F03',
                          requirements('F03', error_fraction=EF), seeds=range(1, 11), random_start=False, level='disposition')

    def test_regime_rs3_latency(self):
        """RS3: latency regime (mean dwell 4 h, log-shift 0.4), continuing episodes. Disposition level (as RS5)."""
        self._check_world('RS3 latency regime 4h 0.4', CWorld(12, 4, 0.002, reg_dwell=2880, reg_l=0.4), 'F03',
                          requirements('F03', error_fraction=EF), seeds=range(1, 13), random_start=False, level='disposition')

    def test_multisegment_gate_a_rule(self):
        """D-STAT-4: the FROZEN Gate-A coverage rule (3 segments of 100 min, 1 h apart, span 7 h, drawn from ONE continuing world;
        pooled with the between-segment variance). In the incident and regime worlds every compiled seed must hold the
        DISPOSITION-level REJECT rate <= 0.05 + 3 SE (check level logged), or refuse; the iid world must still compile."""
        fails = []
        for nm, w, seeds in (('3seg INC', CWorld(12, 4, 0.002, inc_rate=1 / 540.0, inc_len=24, inc_e=15.0), range(5, 11)),
                             ('3seg INC2', CWorld(12, 4, 0.002, inc_rate=1 / 360.0, inc_len=18, inc_e=10.0, inc_l=0.5), range(5, 11)),
                             ('3seg RS3', CWorld(12, 4, 0.002, reg_dwell=2880, reg_l=0.4), range(1, 7)),
                             ('3seg RS5', CWorld(12, 4, 0.002, reg_dwell=2880, reg_e=1.8), range(1, 7))):
            try:
                self._check_world(nm, w, 'F03', requirements('F03', error_fraction=EF), seeds=seeds, random_start=False,
                                  level='disposition', segments=3, gap_steps=720)
            except AssertionError as e:
                fails.append(str(e))
        res = self._check_world('3seg iid', CWorld(12, 4, 0.002), 'F03', requirements('F03', error_fraction=EF), seeds=(5, 7),
                                random_start=False, segments=3, gap_steps=720)
        self.assertTrue(any(r[0] == 'FWER' for r in res), res)
        self.assertFalse(fails, fails)

    @unittest.expectedFailure
    def test_incident_worlds_inc_inc2(self):
        """Re-review #3 INC (error incidents: mean spacing 45 min, x15, mean 2 min) and INC2 (error + latency incidents: 30 min,
        x10, +0.5 log-latency, 1.5 min): compound-Poisson window statistics with short memory. REFUSE or hold check-level FWER.

        SINGLE-SEGMENT Gate-A (a DRAFT below the D-STAT-4 rule). EXPECTED FAILURE: seeds whose 100-min Gate-A holds no or only short incidents (INC cs6: 2
        incidents / 65 s; cs7: none; cs10: 2 / 125 s; INC2 cs7: 1 / 10 s) compile and give check-level FWER ~0.16-0.37 out of sample.
        The kurtosis-corrected dof and the Gate-A self-test refuse the Gate-As that show the tail (INC cs5, cs9; INC2 cs5, cs9); no
        Gate-A-only statistic can reveal a rare incident process the Gate-A sample does not contain. Every seed is logged."""
        fails = []
        for nm, w in (('INC err 45min x15 2min', CWorld(12, 4, 0.002, inc_rate=1 / 540.0, inc_len=24, inc_e=15.0)),
                      ('INC2 err+lat 30min x10', CWorld(12, 4, 0.002, inc_rate=1 / 360.0, inc_len=18, inc_e=10.0, inc_l=0.5))):
            try:
                self._check_world(nm, w, 'F03', requirements('F03', error_fraction=EF), seeds=range(5, 11), random_start=False)
            except AssertionError as e:
                fails.append(str(e))
        self.assertFalse(fails, fails)

    def test_latency_drift_099(self):
        self._check_world('latency drift 0.99/0.2', CWorld(12, 4, 0.002, rho_l=0.99, sd_l=0.2), 'F03',
                          requirements('F03', error_fraction=EF), seeds=(5, 6))

    def test_bursty_errors_09(self):
        self._check_world('bursty errors 0.9/1.0', CWorld(12, 4, 0.002, rho_e=0.9, sd_e=1.0), 'F03',
                          requirements('F03', error_fraction=EF), seeds=(5, 6))

    def test_mild_correlation_refuses_or_holds(self):
        w = CWorld(12, 4, 0.002, rho_r=0.5, sd_r=0.3, rho_e=0.5, sd_e=0.8, rho_l=0.6, sd_l=0.1)
        self._check_world('mild', w, 'F03', requirements('F03', error_fraction=EF), seeds=(5,))

    def test_effect_partial_and_full_injection(self):
        """M-1: a partial injection (delta = the non-inferiority boundary, rho x the nominal) passes at <= alpha + 3 SE; a full
        injection passes at >= the criterion's power - 3 SE, under the Q01 delta threshold AND under the evaluator's exact
        baseline-relative binomial test (Clopper-Pearson baseline bound, lead ruling); the recovery residual is detected; the
        realization curve (pass rate by realized fraction of the nominal effect) is recorded for r6."""
        w = CWorld(12, 4, 0.002)
        rec = c_compile(w, 'F03', 7, requirements('F03', error_fraction=EF))
        self.assertNotEqual(rec['status'], 'REFUSED', rec.get('refusals'))
        by = {c['id']: c for c in rec['checks']}
        ec, rc = by['effect.F03.target_non2xx_ratio_delta'], by['recovery.F03.target_non2xx_ratio_delta']
        full, b = ec['mde']['value'], ec['mde']['h0_boundary']
        curve, exact = {}, {}
        for frac in (0.5, 0.7, 0.8, 0.9, 1.0):
            rng = random.Random(int(77 + 100 * frac))
            n_ok = n_ex = n_g = 0
            for _ in range(self.N_ALT):
                res = c_episode(w, rng, rec, eff={'p_extra': frac * full}, keep=True)
                if res[2]:
                    continue                       # power is claimed conditional on no guard departure (re-review #3)
                n_g += 1
                n_ok += res[1]
                n_ex += exact_pass(ec, res[3]['B'], res[3]['X'], b)
            curve[frac], exact[frac] = n_ok / max(1, n_g), n_ex / max(1, n_g)
        SIM_LOG.append(('iid realization (Q01 delta)', 7, 'effect', ' '.join('%.1f:%.3f' % kv for kv in sorted(curve.items()))))
        SIM_LOG.append(('iid realization (exact CP)', 7, 'effect', ' '.join('%.1f:%.3f' % kv for kv in sorted(exact.items()))))
        for c_ in (curve, exact):
            self.assertLessEqual(c_[0.5], 0.05 + se3(0.05, self.N_ALT), c_)
            self.assertGreaterEqual(c_[1.0], ec['power_required'] - se3(ec['power_required'], self.N_ALT), c_)
        rng = random.Random(79)
        det = sum('fam.rec' in c_episode(w, rng, rec, post={'p_extra': rc['mde']['value']})[0] for _ in range(self.N_ALT)) / self.N_ALT
        self.assertGreaterEqual(det, rc['power_required'] - se3(rc['power_required'], self.N_ALT), det)

    def test_queue_worlds(self):
        """M-7: a Poisson-arrival queue compiles (or refuses) and holds the queue clauses' FWER; a batch-arrival queue (bursts of 8)
        is REFUSED because its arrival dispersion / depth tail falsifies the M/M/1 null model."""
        req = requirements('F07')
        wp = CWorld(12, 4, 0.002, queue={'rate': 2.0, 'handler_s': 0.05, 'conc': 1.0})
        self._check_world('Poisson queue', wp, 'F07', req, seeds=(5,))
        wb = CWorld(12, 4, 0.002, queue={'rate': 2.0, 'handler_s': 0.05, 'conc': 1.0, 'batch': 8})
        recb = c_compile(wb, 'F07', 5, req)
        self.assertEqual(recb['status'], 'REFUSED')
        SIM_LOG.append(('batch queue', 5, '-', 'REFUSED: ' + recb['refusals'][0]['detail'][:110]))


# ---------------------------------------------------------------- replay of the r4-review case

DERIVE_OUT = os.path.join(os.path.dirname(HERE), 'derive_out', 'records')
PROM_LE = [0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0]   # the Prometheus client default layout of the V1 worlds


def replay_measured(case):
    """The MEASURED block of a sealed-V1 replay record (derive_out, in repo) plus its measured D / tau and the V1 bucket layout."""
    with open(os.path.join(DERIVE_OUT, 'v1-replay-%s.json' % case)) as f:
        r = json.load(f)
    m = {k: v for k, v in r['measured'].items()}
    wst = r['items']['band.step_s']['inputs']['D_tau']
    for s in ('target', 'namespace', 'slot', 'queue'):
        if '%s.rate' % s in m:
            m['%s.dispersion' % s] = {'value': wst['D_point'], 'ci': wst['D_ci'], 'provenance': 'MEASURED', 'source': 'replay D_tau'}
            m['%s.tau' % s] = {'value': wst['tau_point'], 'ci': wst['tau_ci'], 'provenance': 'MEASURED', 'source': 'replay D_tau'}
            if '%s.p95' % s in m:
                m['%s.latency_le' % s] = PROM_LE
    m['clock_skew_s'] = SKEW
    ev = [dict(e, end=e['end']) for e in r['evidence']]
    return r, {'evidence': ev, 'measured': m}


class TestR4Replay(unittest.TestCase):
    """REVIEW-V2-SC-1-r4-r1 M-1: the r4 LOOSER rule would have flipped 3 of 11 V1 POST-RECOVERY FAILs (lr-d2-p12 F05 |delta| 0.27 with a
    derived 0.98; lr-d3-p16 F07 +0.26 with 0.27; lr-d3-p58 F07 -0.31 with 2.15 in an INFEASIBLE world). Under the compiler a tolerance
    looser than V1 can appear only where both error controls hold: in these worlds the post-recovery p95 check is refused (power at
    the justified minimum effect fails, the histogram bucket is 67-123 % of the p95), so none of the three FAILs could be loosened."""

    CASES = {'lr-d2-p12': ('F05', 0.27), 'lr-d3-p16': ('F07', 0.26), 'lr-d3-p58': ('F07', 0.31)}

    def _req(self, fam):
        return requirements(fam)

    @unittest.skipUnless(os.path.isdir(DERIVE_OUT), 'the sealed-V1 replay records (factory/derive_out/records, from the V2 lab '
                         'branch) are not in this tree')
    def test_no_loosening_without_both_controls(self):
        """Each replayed world is REFUSED and gets no tolerance at all (fail-closed): its stored replay record carries neither the
        stage seal nor the raw per-window series the windowed variance needs, and its namespace p95 bucket (67-123 % of the p95)
        makes the p95 checks unpowerable under the full-width resolution bound. None of the three FAILs can be loosened."""
        for case, (fam, observed) in self.CASES.items():
            r4rec, meas = replay_measured(case)
            fz = d.compound.ts(r4rec['freeze_at'])
            req = dict(self._req(fam), declared_at=_iso(fz - 10))
            for p in req['mechanism_params'].values():
                p['at'] = _iso(fz - 10)
            pol_replay = sp.default_policy(declared_at=_iso(fz - 10))
            rec = acc.compile_acceptance(meas, req, pol_replay, dict(BOUNDS, at=_iso(fz - 10)), _iso(fz + 1),
                                         identity={'campaign_id': 'R', 'cluster_uid': 'R'})
            self.assertGreater(r4rec['items']['post_recovery.p95_rel_delta']['value'], 0.25, case)   # the r4 rule loosened it
            self.assertEqual(rec['status'], 'REFUSED', case)
            self.assertIsNone(rec['tolerances'])
            self.assertFalse(rec['checks'])
            # with the seal and the binding supplied, the p95 checks still fail closed on the measured layout
            meas2 = dict(meas, stage={'sealed_at': _iso(fz), 'sha256sums_sha256': '5' * 64})
            files = {'prometheus-export/x.json': 'c' * 64}
            meas2['evidence'] = [dict(e, files_read=files, sha256=d.common.sha256_obj(files)) for e in meas['evidence']]
            rec2 = acc.compile_acceptance(meas2, req, pol_replay, dict(BOUNDS, at=_iso(fz - 10)), _iso(fz + 1))
            self.assertEqual(rec2['status'], 'REFUSED', case)
            self.assertIsNone(rec2['tolerances'])

    def test_looser_than_v1_only_with_both_controls_property(self):
        """Across compiled synthetic worlds: every LOOSER_THAN_V1 label sits on a check whose alpha <= its allocation and whose power
        >= its requirement (the label is reported, it never changes the value)."""
        noisy = World(ns_rps=40.0, tgt_rps=10.0, p0_ns=0.001, p0_t=0.001, sg_ns=1.4)
        seen = 0
        for w, fam in ((SMALL, 'F06'), (LARGE, 'F06'), (LARGE, 'F02'), (noisy, 'F03'), (noisy, 'F06')):
            r = compiled(w, fam)
            if r['status'] == 'REFUSED':
                continue
            for c in r['checks']:
                lab = (c.get('v1_reference') or {}).get('label')
                if lab == 'LOOSER_THAN_V1':
                    seen += 1
                    self.assertEqual(c['status'], 'COMPILED')
                    self.assertGreaterEqual(c['power'], c['power_required'] - 1e-12)
                    if c['group'] == 'rejection':
                        self.assertLessEqual(c['alpha'], r['holm']['alpha_per_check'] + 1e-15)
                    else:
                        self.assertLessEqual(c['alpha'], 0.05 + 1e-15)
        self.assertGreater(seen, 0)


def _iso(t):
    import datetime
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


class TestQ01Shape(unittest.TestCase):
    def test_python_mirror_valid(self):
        for w, fam in ((LARGE, 'F06'), (LARGE, 'F02')):
            r = compiled(w, fam)
            self.assertNotEqual(r['status'], 'REFUSED', r.get('refusals'))
            self.assertEqual(acc.validate_tolerances(r['tolerances']), [])
            self.assertEqual(r['tolerances']['status'], 'PREREGISTERED')

    def test_unsigned_without_signer(self):
        x = inputs_for(LARGE, 'F06')
        x['signer'] = None
        r = d.derive(x)
        self.assertEqual(r['tolerances']['status'], 'UNSIGNED')

    def test_go_validator_round_trip(self):
        """The compiled record is accepted by the release quiescence-eval binary's LoadTolerances / Validate (exit != 2); skipped when absent."""
        binp = None
        for rel in ('938618dea665', '2244f550623d'):
            p = os.path.expanduser('~/day9-ops/factory-v2/release/%s/out-a/bin/quiescence-eval' % rel)
            if os.path.isfile(p) and os.access(p, os.X_OK):
                binp = p
                break
        if binp is None:
            self.skipTest('no release quiescence-eval binary')
        tmp = tempfile.mkdtemp()
        try:
            for w, fam in ((LARGE, 'F06'), (LARGE, 'F02')):
                r = compiled(w, fam)
                path = os.path.join(tmp, '%s.json' % fam)
                with open(path, 'wb') as f:
                    f.write(acc.tolerances_bytes(r))
                act = r['tolerances']['families'].keys().__iter__().__next__()
                p = subprocess.run([binp, '-stage-dir', tmp, '-gate-a-end', '2026-11-05T10:00:00Z', '-episode-id', 'ep-x', '-seed', '1',
                                    '-actuator', act, '-target-service', 'svc-1', '-campaign-id', 'CAMP-V2-TEST', '-cluster-uid',
                                    'uid-test', '-tolerances', path], capture_output=True, timeout=60)
                self.assertEqual(p.returncode, 0, p.stderr.decode()[-2000:])
        finally:
            shutil.rmtree(tmp)


if __name__ == '__main__':
    unittest.main()
