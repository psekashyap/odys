"""Contract v4: every single-fault I10 metric on a synthetic export with known values, the stated rank rules, non-inferiority,
tolerances located by sha, the provisional policy-adoption fields and Q01-RECOVERY-ANCHOR (stdlib unittest; no cluster, no Go).

  nice -n 19 python3 -I -B factory/evaluator/tests/test_q01_contract.py
"""
import base64
import copy
import hashlib
import json
import math
import os
import shutil
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(HERE))))
sys.path.insert(0, HERE)

from factory import common  # noqa: E402
from factory.iface import contract as i4  # noqa: E402
from factory.iface import metrics as i10  # noqa: E402
from factory.evaluator import evaluate as E  # noqa: E402
from factory.evaluator import prom  # noqa: E402
from factory.evaluator import q01  # noqa: E402
from factory.evaluator import tolerances as T  # noqa: E402
from factory.evaluator import q01_contract as v4  # noqa: E402
import test_evaluator as TE  # noqa: E402

B, W, AFTER = (0.0, 100.0), (200.0, 300.0), (230.0, 400.0)
STEPS = [float(t) for t in range(0, 401, 10)]
SVC, SLOT, EID = 'svc-001', 'q0', 'ep-0000000000000000aaaa'
OLD_POD, NEW_POD = 'svc-001-bcdfgh-bcdfg', 'svc-001-jklmnp-jklmn'


def counter(rate, **labels):
    """A counter whose per-second rate is rate(t) (piecewise), sampled every 10 s."""
    v, vals = 0.0, []
    for i, t in enumerate(STEPS):
        if i:
            v += rate(t - 5) * 10
        vals.append(v)
    return prom.Series(labels, list(STEPS), vals)


def gauge(fn, steps=STEPS, **labels):
    return prom.Series(labels, list(steps), [float(fn(t)) for t in steps])


def in_w(t):
    return W[0] <= t <= W[1] + 50


class FakeExport(prom.Export):
    def __init__(self, metrics):
        self.metrics, self.step, self.namespace, self.start, self.end = metrics, 10.0, 'arena-' + EID, 0.0, 400.0


def world_stage(tmp):
    def cfg(name, role, calls=(), routes=None):
        lines = ['service:', '    name: %s' % name, '    role: %s' % role, 'endpoints:', '    - path: /work']
        lines.append('      calls:' + (' []' if not calls else ''))
        for c in calls:
            lines += ['        - target: %s' % c, '          kind: sync']
        if routes:
            lines += ['      routing:', '        policy: round_robin', '        targets:'] + ['            - %s' % r for r in routes]
        return ('\n'.join(lines) + '\n').encode()
    files = {'configs/svc-000.yaml': cfg('svc-000', 'front_door', calls=['svc-001']),
             'configs/svc-002.yaml': cfg('svc-002', 'mid', routes=['svc-001']),
             'configs/svc-003.yaml': cfg('svc-003', 'mid', routes=['svc-001', 'svc-002'])}
    d = os.path.join(tmp, 'stage', 'run', 'world-artifacts', 'worlds')
    os.makedirs(d)
    with open(os.path.join(d, 'w.json'), 'w') as f:
        json.dump({'EpisodeID': EID, 'WorldFiles': {k: base64.b64encode(v).decode() for k, v in files.items()}}, f)
    return os.path.join(tmp, 'stage')


def hist(name, fast_rate, slow_rate, bounds=('0.05', '0.1', '0.25', '0.5', '+Inf'), **labels):
    """Observations: fast ones <= 0.05 s, slow ones in (0.25, 0.5] s."""
    out = []
    for le in bounds:
        def rate(t, le=le):
            r = fast_rate(t)
            if le in ('0.5', '+Inf'):
                r += slow_rate(t)
            return r
        out.append(counter(rate, le=le, __name__=name, **labels))
    return out


def export():
    tgt = {'service': SVC}
    slot = {'service': SVC, 'datastore_slot': 'd0'}
    q = {'service': SVC, 'queue_slot': SLOT}
    m = {}
    m['http_requests_total'] = [
        counter(lambda t: 4.0, status='200', endpoint='/work', service='svc-000'),
        counter(lambda t: 10.0 if in_w(t) else 5.0, status='200', endpoint='/work', **tgt),
        counter(lambda t: 0.5, status='500', endpoint='/work', **tgt)]
    m['http_request_duration_seconds_bucket'] = hist('h', lambda t: 7.0 if in_w(t) else 10.0, lambda t: 3.0 if in_w(t) else 0.0, **tgt)
    m['downstream_calls_total'] = [counter(lambda t: 8.0 if in_w(t) else 10.0, service='svc-000', call_slot='c0', outcome='ok'),
                                   counter(lambda t: 2.0 if in_w(t) else 0.0, service='svc-000', call_slot='c0', outcome='error')]
    m['downstream_attempts_total'] = [counter(lambda t: 9.0, service='svc-000', call_slot='c0', attempt='first'),
                                      counter(lambda t: 1.0 if in_w(t) else 0.0, service='svc-000', call_slot='c0', attempt='retry')]
    m['datastore_duration_seconds_bucket'] = hist('d', lambda t: 6.0 if in_w(t) else 10.0, lambda t: 4.0 if in_w(t) else 0.0, **slot)
    m['datastore_ops_total'] = [counter(lambda t: 9.0, outcome='ok', **slot),
                                counter(lambda t: 1.0 if in_w(t) else 0.0, outcome='timeout', **slot)]
    m['queue_depth'] = [gauge(lambda t: 2.0 * (t - 200) + 3 if in_w(t) else 3.0, **q)]
    m['queue_consume_duration_seconds_count'] = [counter(lambda t: 1.5 if in_w(t) else 3.0, **q)]
    m['queue_consume_duration_seconds_sum'] = [counter(lambda t: 0.45 if in_w(t) else 0.3, **q)]
    m['queue_redelivered_total'] = [counter(lambda t: 0.2 if in_w(t) else 0.0, **q)]
    m['queue_kafka_partition_offset'] = [
        counter(lambda t: 2.0, offset='log_end', partition='0', **q),
        gauge(lambda t: (2.0 * t - 5) if not in_w(t) else (2.0 * t - 5 - (t - 200) * 0.45), offset='committed', partition='0', **q),
        counter(lambda t: 0.5 if in_w(t) else 1.0, offset='position', partition='0', **q)]
    m['up'] = [gauge(lambda t: 1, steps=[t for t in STEPS if t <= 220], pod=OLD_POD, service=SVC),
               gauge(lambda t: 1, steps=[t for t in STEPS if t >= 250], pod=NEW_POD, service=SVC)]
    return FakeExport(m)


class Metrics(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.mkdtemp()
        cls.stage = world_stage(cls.tmp)

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp)

    def m(self, metric, slot='', **check):
        sub = {'target_service': SVC, 'target_slot': slot, 'stage_dir': self.stage, 'episode_id': EID}
        ctx = q01.Context(export(), sub, {'min_samples': 4, 'max_gap_seconds': 15}, (100.0, 200.0))
        r = v4.measure(ctx, {'metric': metric, 'check': check}, B, W, AFTER, W)
        self.assertEqual(r.why, '', metric)
        return r

    def test_values(self):
        cases = {   # metric: (slot, check, value, n)
            'target_readiness_gap_s': ('', {}, 30.0, 1.0),
            'caller_visible_error_ratio_delta': ('', {}, 0.2, 1000.0),
            'downstream_retry_fraction': ('', {}, 0.1, 1000.0),
            'ns_internal_http_rate_ratio': ('', {}, 10.5 / 5.5, 550.0),
            'target_http_p95_ratio': ('', {}, (0.25 + 0.25 * (0.95 - 0.7) / 0.3) / 0.0475, 1000.0),
            'ns_http_p95_rel_delta': ('', {}, ((0.25 + 0.25 * (0.95 - 0.7) / 0.3) - 0.0475) / 0.0475, 1000.0),
            'latency_exceedance_fraction': ('', {'threshold_s': 0.25}, 0.3, 1000.0),
            'ns_request_rate': ('', {}, 4.0 + 10.0 + 0.5, 1450.0),
            'baseline_non2xx_level': ('', {}, 0.5 / 9.5, 950.0),
            'slot_lock_wait_fraction': ('d0', {}, 0.4, 1000.0),
            'slot_datastore_slow_fraction': ('d0', {'slow_threshold_s': 0.25}, 0.4, 1000.0),
            'slot_lock_timeout_rate': ('d0', {}, 1.0, 900.0),
            'slot_queue_growth_rate': (SLOT, {}, 2.0, 11.0),
            'slot_queue_arrival_rate': (SLOT, {}, 2.0 + 1.5, 150.0),
            'slot_queue_consume_rate_ratio': (SLOT, {}, 0.5, 150.0),
            'slot_queue_handler_mean_s': (SLOT, {}, 0.3 - 0.1, 150.0),
            'baseline_queue_level': (SLOT, {}, 3.0, 11.0),
            'queue_arrival_count': (SLOT, {}, 200.0 + 150.0, 350.0),
            'queue_redelivered_total': (SLOT, {}, 20.0, 150.0),
            # I10 1.4: lag = log_end - position (B: 2t - t, max 100; W: 2t - (200 + (t - 200) / 2), max 350 at t = 300)
            'kafka_offset_lag_growth': (SLOT, {}, 250.0, 11.0),
            'kafka_position_advance': (SLOT, {}, 0.5, 50.0),
        }
        for metric, (slot, check, value, n) in sorted(cases.items()):
            with self.subTest(metric=metric):
                self.assertIn(metric, i10.CATALOGUE)
                r = self.m(metric, slot, **check)
                self.assertAlmostEqual(r.v, value, places=9)
                self.assertAlmostEqual(r.n, n, places=9)

    def test_kafka_lag_uses_position_not_committed(self):
        x = export()
        q = {'service': SVC, 'queue_slot': SLOT}
        off = x.sel('queue_kafka_partition_offset', q)
        by = {s.labels['offset']: dict(zip(s.t, s.v)) for s in off}
        self.assertNotEqual(by['committed'], by['position'])   # the fixture separates the two definitions

        def growth(kind):
            lag = lambda w: max(by['log_end'][t] - by[kind][t] for t in by['log_end'] if w[0] <= t <= w[1])  # noqa: E731
            return lag(W) - lag(B)
        self.assertEqual((growth('position'), growth('committed')), (250.0, 45.0))
        self.assertEqual(self.m('kafka_offset_lag_growth', SLOT).v, growth('position'))

    def test_extras(self):
        self.assertEqual(self.m('target_readiness_gap_s').extra, {'gap_scrapes': 0.0, 'scrape_step_s': 10.0})
        self.assertEqual(self.m('caller_visible_error_ratio_delta').extra, {'edges': 2.0})   # svc-000/c0 and svc-002/r0; svc-003's shared route excluded

    def test_world_edges_and_front_door(self):
        from factory.evaluator import worldcfg
        cfgs = worldcfg.configs(self.stage, EID, prom._read)
        self.assertEqual(worldcfg.edges_into(cfgs, SVC), [('svc-000', 'c0'), ('svc-002', 'r0')])
        self.assertEqual(worldcfg.front_door(cfgs), 'svc-000')

    def test_slot_metric_without_slot_is_missing(self):
        sub = {'target_service': SVC, 'target_slot': '', 'stage_dir': self.stage, 'episode_id': EID}
        ctx = q01.Context(export(), sub, {'min_samples': 4, 'max_gap_seconds': 15}, (100.0, 200.0))
        self.assertIn('no slot', v4.measure(ctx, {'metric': 'slot_queue_growth_rate', 'check': {}}, B, W, AFTER, W).why)

    def test_threshold_not_a_bucket_bound_is_missing(self):
        sub = {'target_service': SVC, 'target_slot': '', 'stage_dir': self.stage, 'episode_id': EID}
        ctx = q01.Context(export(), sub, {'min_samples': 4, 'max_gap_seconds': 15}, (100.0, 200.0))
        why = v4.measure(ctx, {'metric': 'latency_exceedance_fraction', 'check': {'threshold_s': 0.3}}, B, W, AFTER, W).why
        self.assertIn('not a bucket bound', why)


class I10Rev15(unittest.TestCase):
    """slot_lock_wait_fraction's planned bound (metrics.lock_wait_bound_s) and binomial_fraction_consistency's expected fraction."""

    def ctx(self, x, slot=''):
        sub = {'target_service': SVC, 'target_slot': slot, 'stage_dir': '', 'episode_id': EID}
        return q01.Context(x, sub, {'min_samples': 4, 'max_gap_seconds': 15}, (100.0, 200.0))

    def lock_wait(self, bounds):
        x = export()
        x.metrics['datastore_duration_seconds_bucket'] = hist('d', lambda t: 6.0 if in_w(t) else 10.0, lambda t: 4.0 if in_w(t) else 0.0,
                                                              bounds=bounds, service=SVC, datastore_slot='d0')
        return v4.measure(self.ctx(x, 'd0'), {'metric': 'slot_lock_wait_fraction', 'check': {}}, B, W, AFTER, W)

    def test_lock_wait_bound_layouts(self):
        from factory.iface import metrics as i10m
        self.assertEqual(i10m.lock_wait_bound_s([0.05, 0.1, 0.25, 0.5]), 0.25)
        self.assertEqual(i10m.lock_wait_bound_s([0.1, 0.25033, 0.5]), 0.25033)
        self.assertIsNone(i10m.lock_wait_bound_s([0.2, 1.0]))
        for bounds in (('0.05', '0.1', '0.25', '0.5', '+Inf'), ('0.1', '0.25033', '0.5', '+Inf')):
            with self.subTest(bounds=bounds):
                m = self.lock_wait(bounds)
                self.assertEqual(m.why, '')
                self.assertAlmostEqual(m.v, 0.4, places=12)   # the slow observations lie above the planned bound
        m = self.lock_wait(('0.2', '1', '+Inf'))
        self.assertTrue(m.why.startswith('TELEMETRY:'), m.why)

    class Ev(object):
        def __init__(self):
            self.checks, self.unsupported, self.v4_pending, self.all_v4_criteria = [], [], [], []

        def add(self, cid, status, detail='', values=None):
            self.checks.append({'id': cid, 'status': status, 'detail': detail, 'values': dict(values or {})})

    def consistency(self, error_ppm, w):
        chk = {'id': 'c1', 'h0': 'h0', 'h1': 'h1', 'direction': 'increase', 'test': 'binomial_two_sided', 'n_effective_inflation': None,
               'alpha_allocated': {'holm_family': 'c', 'family_alpha': 0.05, 'm': 1, 'design_alpha': 0.05, 'rank_rule': 'bonferroni'},
               'n_required': {'value': 1, 'unit': 'requests'}, 'p0': None, 'error_ppm': error_ppm}
        ev = self.Ev()
        v4.judge(ev, 'Q01-EFFECT', self.ctx(export()), B, w, AFTER, w, [{'metric': 'binomial_fraction_consistency', 'op': '<=', 'value': 0.5, 'check': chk}])
        return ev.checks[0]

    def test_expected_fraction_from_error_ppm_and_the_baseline(self):
        pb = 50.0 / 550.0   # in-window baseline: 5 rps 200 + 0.5 rps 500 over [0, 100]
        for ppm, w in ((0.0, B), (20000.0, B), (0.0, W)):
            with self.subTest(ppm=ppm, window=w):
                c = self.consistency(ppm, w)
                v = c['values']
                pi = ppm / 1e6
                self.assertAlmostEqual(v['p0'], pi + (1 - pi) * pb, places=15)
                self.assertEqual((v['p_injected'], v['p_baseline']), (pi, pb))
                self.assertAlmostEqual(v['p_value'], v4.two_sided(int(v['n']), int(v['k']), v['p0']), places=15)
                self.assertEqual(c['status'], 'PASS' if v['p_value'] > 0.05 else 'FAIL')
                self.assertEqual(set(v) - {'design_alpha', 'n_required', 'n_needed', 'value', 'n'},
                                 {'p0', 'p_injected', 'p_baseline', 'k', 'p_value', 'k_eff_floor', 'k_eff_ceil', 'n_eff'})
        self.assertEqual(self.consistency(0.0, B)['status'], 'PASS')    # realised = baseline, nothing injected
        self.assertEqual(self.consistency(0.0, W)['status'], 'FAIL')    # 50 / 1050 is not consistent with 1 / 11

    def test_record_rules(self):
        t = v4_record()
        band = t['families']['F-ERROR-RATE']['recovery'][0]
        band['metric'] = 'binomial_fraction_consistency'
        band['check'].update(test='binomial_two_sided', p0=None, error_ppm=30000.0)
        self.assertFalse([p for p in T.validate(t) if 'error_ppm' in p or 'p0' in p], T.validate(t))
        band['check']['p0'] = 0.03
        self.assertTrue(any('error_ppm' in p for p in T.validate(t)))
        band['check'].update(p0=None, error_ppm=1e6)
        self.assertTrue(any('error_ppm' in p for p in T.validate(t)))
        t = v4_record()
        t['families']['F-ERROR-RATE']['effect'][0]['check']['error_ppm'] = 1000.0
        self.assertTrue(any("error_ppm is binomial_fraction_consistency" in p for p in T.validate(t)))


def v4_record():
    with open(os.path.join(TE.FX, 'q01-errors', 'tolerances.json'), 'rb') as f:
        return T.parse(f.read())


class RankRules(unittest.TestCase):
    def test_classes(self):
        for rule, want in (('', None), (None, None), ('bonferroni', 'bonferroni'), ('holm_stepdown', 'holm'),
                           ('holm', None), ('Holm step-down', None), ('Bonferroni at design_alpha', None), ('sidak', None)):
            self.assertEqual(v4.rank_class(rule), want, rule)

    def problems(self, fn):
        t = v4_record()
        fn(t)
        return T.validate(t)

    def test_unknown_rule_refused(self):
        def f(t):
            t['families']['F-ERROR-RATE']['effect'][1]['check']['alpha_allocated']['rank_rule'] = 'Holm step-down'
        self.assertTrue(any('is not bonferroni or holm_stepdown' in p for p in self.problems(f)))

    def test_holm_needs_all_binomial_upper(self):
        def f(t):
            t['families']['F-ERROR-RATE']['effect'][1]['check']['alpha_allocated']['rank_rule'] = 'holm_stepdown'
        self.assertTrue(any('needs all m = 1 checks binomial_upper' in p for p in self.problems(f)))

    def test_one_class_per_family(self):
        def f(t):
            fam = t['families']['F-ERROR-RATE']
            for c in fam['effect'][:1]:
                c['check']['alpha_allocated'].update(holm_family='mix', m=2, design_alpha=0.025, rank_rule='holm_stepdown')
            fam['effect'][1]['check']['alpha_allocated'].update(holm_family='mix', m=2, design_alpha=0.025, rank_rule='bonferroni')
        self.assertTrue(any('different rank rules' in p for p in self.problems(f)))

    def test_stated_bonferroni_decides_at_design_alpha(self):
        c = TE.Case('q01-errors', tempfile.mkdtemp())
        c.rewrite_tolerances(lambda t: t['families']['F-ERROR-RATE']['effect'][0]['check']['alpha_allocated'].__setitem__('rank_rule', 'bonferroni'))
        row = next(x for x in c.independent()['checks'] if x['id'] == 'Q01-EFFECT:f03_c4')
        self.assertEqual((row['status'], row['values']['rule_holm']), ('PASS', 0.0))
        self.assertNotIn('holm_threshold', row['values'])
        # the contract still states Holm for f03_c4: the binding compares the rule class
        c.synthetic_driver()
        r = c.run()
        self.assertEqual(r['disposition'], E.INVALID)
        self.assertTrue(any('CONTRACT_RECORD_MISMATCH' in x and 'f03_c4' in x for x in r['reasons']))


class NonInferiority(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp()

    def tearDown(self):
        shutil.rmtree(self.tmp)

    def test_recorded_and_judged_against_the_criterion(self):
        c = TE.Case('q01-latency', self.tmp)
        c.rewrite_tolerances(lambda t: t['families']['F-SERVICE-LATENCY']['effect'][0]['check'].__setitem__(
            'non_inferiority', {'rho': 0.8, 'nominal': 0.125, 'bar': 0.1}))
        row = next(x for x in c.independent()['checks'] if x['id'] == 'Q01-EFFECT:f02_p95')
        self.assertEqual(row['status'], 'PASS')
        self.assertEqual((row['values']['rho'], row['values']['nominal']), (0.8, 0.125))

    def test_rules(self):
        t = v4_record()
        t['families']['F-ERROR-RATE']['effect'][1]['check']['non_inferiority'] = {'rho': 0.8, 'nominal': 0.25, 'bar': 0.21}
        self.assertTrue(any('bar' in p for p in T.validate(t)))
        t['families']['F-ERROR-RATE']['effect'][1]['check']['non_inferiority'] = {'rho': 1.5, 'nominal': 0.25, 'bar': 0.2}
        self.assertTrue(any('rho' in p for p in T.validate(t)))
        t = v4_record()
        t['families']['F-ERROR-RATE']['effect'][0]['check']['non_inferiority'] = {'rho': 0.8, 'nominal': 0.12, 'bar': 0.1}
        self.assertTrue(any('threshold checks only' in p for p in T.validate(t)))


class ContractRules(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        self.c = TE.Case('pass', self.tmp)

    def tearDown(self):
        shutil.rmtree(self.tmp)

    def test_tolerances_bound_by_sha_only(self):
        self.assertNotIn('path', TE.load(self.c.contract)['acceptance']['tolerances'])
        r = self.c.run(tolerances_path=None)
        self.assertEqual(r['disposition'], E.INVALID)   # no path and no explicit file
        self.assertIn('TOLERANCES', TE.failed(r))
        tol = os.path.join(self.tmp, 'elsewhere.json')
        shutil.copy(self.c.tolerances, tol)
        self.assertEqual(self.c.run(tolerances_path=tol)['disposition'], E.TRAINABLE)
        with open(tol, 'a') as f:
            f.write(' ')
        self.assertIn('TOLERANCES', TE.failed(self.c.run(tolerances_path=tol)))   # the pinned sha is always verified

    def invalid(self, fn, text):
        self.c.rewrite_contract(fn)
        r = self.c.run()
        self.assertEqual(r['disposition'], E.INVALID)
        self.assertTrue(any(text in x for x in r['reasons']), r['reasons'])

    def test_frozen_needs_measurement_seal(self):
        self.invalid(lambda k: k.pop('measurement_seal'), 'carries a measurement_seal')

    def test_no_policy_adoption_is_read(self):
        """Rule 4: the fixtures carry no policy_adoption (an operator approval record) and are judged; an old contract that still
        carries one is accepted whatever it states, as the Go binding decodes it leniently and ignores it."""
        self.assertNotIn('policy_adoption', TE.load(self.c.contract))
        self.assertEqual(self.c.run()['disposition'], E.TRAINABLE)
        for old in ({'policy_sha256': 'c' * 64, 'status': 'PROPOSED', 'proposal': {'id': 'p', 'sha256': 'd' * 64}},
                    {'policy_sha256': 'c' * 64, 'status': 'ADOPTED', 'proposal': {'id': 'p', 'sha256': 'd' * 64},
                     'adoption_record': {'schema': 'go-adopt', 'sha256': 'e' * 64}, 'decided_at': '2027-01-15T08:05:00Z',
                     'decided_by': 'someone'},
                    'ADOPTED'):
            with self.subTest(old=old):
                c = TE.Case('pass', tempfile.mkdtemp(dir=self.tmp))
                c.rewrite_contract(lambda k, old=old: k.__setitem__('policy_adoption', old))
                r = c.run()
                self.assertEqual(r['disposition'], E.TRAINABLE, r['reasons'])

    def test_seal_before_freeze_and_not_after_derivation(self):
        self.invalid(lambda k: k['measurement_seal'].__setitem__('sealed_at', '2027-01-15T08:06:00Z'), 'strictly before freeze_at')
        c = TE.Case('pass', tempfile.mkdtemp())
        c.rewrite_contract(lambda k: k['measurement_seal'].__setitem__('sealed_at', '2027-01-15T07:30:00Z'))   # derivation T0 - 3600
        r = c.run()
        self.assertTrue(any('lifecycle.derivation.at' in x for x in r['reasons']), r['reasons'])

    def test_draft_is_never_evaluated(self):
        self.invalid(lambda k: k.__setitem__('status', 'DRAFT'), 'CONTRACT_STATUS')

    def test_measurement_stage_sums_verified(self):
        r = self.c.run(measurement_stage=None)
        self.assertEqual(r['disposition'], E.INVALID)
        self.assertIn('MEASUREMENT_SEAL', TE.failed(r))
        other = os.path.join(self.tmp, 'm2')
        shutil.copytree(os.path.join(self.c.dir, 'measurement'), other)
        with open(os.path.join(other, 'SHA256SUMS'), 'a') as f:
            f.write('0' * 64 + '  extra\n')
        r = self.c.run(measurement_stage=other)
        self.assertIn('MEASUREMENT_SEAL', TE.failed(r))
        self.assertEqual(self.c.run()['disposition'], E.TRAINABLE)

    def test_rank_rule_enum_and_method(self):
        self.invalid(lambda k: k['acceptance']['checks'][0]['alpha_allocated'].__setitem__('rank_rule', 'Holm step-down: r-th smallest'),
                     'rank_rule')
        c = TE.Case('pass', tempfile.mkdtemp())
        self.c = c
        self.invalid(lambda k: k['acceptance']['family_wise'].__setitem__('method', 'sidak'), 'family_wise.method')
        c = TE.Case('pass', tempfile.mkdtemp())
        self.c = c
        self.invalid(lambda k: [x['alpha_allocated'].__setitem__('rank_rule', 'holm_stepdown') for x in k['acceptance']['checks']],
                     'bonferroni allows only the bonferroni rank rule')


class GuardCheck(unittest.TestCase):
    """I4 / I10 1.7 guard checks and on_fail: guards live only in the record's guard_checks, bound both ways to contract guards."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        self.c = TE.Case('q01-latency', self.tmp)

    def tearDown(self):
        shutil.rmtree(self.tmp)

    def raised_effect(self, guard=None, on_fail=None, contract_on_fail=None):
        """Probe d1 shape: the effect criterion raised to >= 1.0 (measured 0.438), guard / on_fail optionally set."""
        def rec(t):
            chk = t['families']['F-SERVICE-LATENCY']['effect'][0]
            chk['value'] = 1.0
            if guard is not None:
                chk['check']['guard'] = guard
            if on_fail is not None:
                chk['check']['on_fail'] = on_fail
        self.c.rewrite_tolerances(rec)

        def con(k):
            k['acceptance']['checks'][0]['criterion']['value'] = 1.0
            k['acceptance']['checks'][0]['mde_ref']['value'] = 2.0
            if contract_on_fail is not None:
                k['acceptance']['checks'][0]['on_fail'] = contract_on_fail
        self.c.rewrite_contract(con)
        self.c.synthetic_driver()
        return self.c.run()

    def test_d1_record_only_guard_is_still_refused(self):
        r = self.raised_effect(guard=True)
        self.assertEqual(r['disposition'], E.INVALID)
        self.assertIn('TOLERANCES', TE.failed(r))
        self.assertTrue(any('never a guard' in x for x in r['reasons']), r['reasons'])

    def test_d1_without_the_guard_is_reject(self):
        self.assertEqual(self.raised_effect()['disposition'], E.REJECT)

    def test_non_guard_on_fail_inconclusive_is_refused(self):
        """I4 1.8: on_fail INCONCLUSIVE only on a guard: refused in the record and in the contract binding (INVALID, never a
        downgraded FAIL)."""
        r = self.raised_effect(on_fail='INCONCLUSIVE', contract_on_fail='INCONCLUSIVE')
        self.assertEqual(r['disposition'], E.INVALID, r['reasons'])
        self.assertIn('TOLERANCES', TE.failed(r))
        txt = 'on_fail INCONCLUSIVE is allowed only on a guard check'
        self.assertTrue(any(txt in x and 'RECORD_INVALID' in x for x in r['reasons']), r['reasons'])
        self.assertTrue(any(txt in x and 'contract check f02_p95' in x for x in r['reasons']), r['reasons'])
        self.assertFalse([x for x in r['checks'] if 'ON_FAIL_INCONCLUSIVE' in str(x.get('detail'))])

    def test_contract_only_non_guard_on_fail_inconclusive_is_refused(self):
        r = self.raised_effect(contract_on_fail='INCONCLUSIVE')
        self.assertEqual(r['disposition'], E.INVALID, r['reasons'])
        self.assertTrue(any('contract check f02_p95: on_fail INCONCLUSIVE is allowed only on a guard check' in x for x in r['reasons']), r['reasons'])

    def test_fail_as_has_no_non_guard_downgrade(self):
        self.assertEqual(v4.fail_as({'on_fail': 'INCONCLUSIVE'}), ('FAIL', ''))
        self.assertEqual(v4.fail_as({'on_fail': 'INCONCLUSIVE', 'guard': True}), ('MISSING', 'GUARD_DEPARTURE: '))

    def test_on_fail_must_be_bound(self):
        r = self.raised_effect(on_fail='INCONCLUSIVE')   # the contract says REJECT (absent)
        self.assertEqual(r['disposition'], E.INVALID)
        self.assertTrue(any('guard / on_fail' in x for x in r['reasons']), r['reasons'])

    def test_q01_guard_fixture_is_inconclusive(self):
        g = TE.Case('q01-guard', tempfile.mkdtemp())
        row = next(x for x in g.independent()['checks'] if x['id'] == 'Q01-GUARD:G-GATE-A')
        self.assertEqual((row['status'], row['detail']), ('MISSING', 'gate_a_departure: two_sample_departure is not specified yet (fail-closed)'))
        self.assertEqual(set(row['values']), {'design_alpha', 'n_required', 'n_needed'})
        g.synthetic_driver()
        self.assertEqual(g.run()['disposition'], E.INCONCLUSIVE)

    def guard_case(self, effect=None, recovery=None, departure=False):
        g = TE.Case('q01-guard', tempfile.mkdtemp())
        if effect is not None or recovery is not None:
            def rec(t):
                fam = t['families']['F-SERVICE-LATENCY']
                if effect is not None:
                    fam['effect'][0]['value'] = effect
                if recovery is not None:
                    fam['recovery'][0]['value'] = recovery
            g.rewrite_tolerances(rec)

            def con(k):
                if effect is not None:
                    k['acceptance']['checks'][0]['criterion']['value'] = effect
                    k['acceptance']['checks'][0]['mde_ref']['value'] = effect * 2
                if recovery is not None:
                    k['acceptance']['checks'][1]['criterion']['value'] = recovery
            g.rewrite_contract(con)
        if not departure:
            return g.independent()
        real = v4.measure

        def measured_departure(ctx, c, *a):   # internal test hook: a measured gate_a_departure of 5.0 against the guard's <= 2.0
            return v4.Measured(v=5.0, n=30.0) if c['metric'] == 'gate_a_departure' else real(ctx, c, *a)
        with mock.patch.object(v4, 'measure', measured_departure):
            return g.independent()

    def test_guard_departure_with_a_failing_effect_is_inconclusive(self):
        v = self.guard_case(effect=1.0, departure=True)   # f02_p95 0.438 >= 1.0 fails
        by = {x['id']: x for x in v['checks']}
        self.assertTrue(by['Q01-GUARD:G-GATE-A']['detail'].startswith('GUARD_DEPARTURE'), by['Q01-GUARD:G-GATE-A'])
        row = by['Q01-EFFECT:f02_p95']
        self.assertEqual(row['status'], 'MISSING')
        self.assertTrue(row['detail'].startswith('GUARD_DEPARTURE: target_http_p95_delta_s = '), row['detail'])
        self.assertEqual(row['values'], self.guard_case(effect=1.0)['checks'][[x['id'] for x in v['checks']].index('Q01-EFFECT:f02_p95')]['values'])
        self.assertEqual(v['outcome'], 'INCONCLUSIVE')

    def test_hook_departures_equal_the_iface_oracle(self):
        for kw in ({'effect': 1.0, 'departure': True}, {'recovery': 0.5, 'departure': True}, {'effect': 1.0}, {'recovery': 0.5}):
            with self.subTest(**kw):
                g = TE.Case('q01-guard', tempfile.mkdtemp())
                ev_box = {}
                real_verdict = q01.Evaluation.verdict

                def spy(ev):
                    out = real_verdict(ev)
                    ev_box['ev'] = ev
                    return out
                with mock.patch.object(q01.Evaluation, 'verdict', spy):
                    v = self.guard_case(**kw)
                k = TE.load(os.path.join(TE.FX, 'q01-guard', 'contract.json'))
                GateADeparture.assert_oracle(self, k, ev_box['ev'], v)

    def test_departure_never_downgrades_q01_freeze(self):
        """D-STAT-5a: a measured departure + a Q01-FREEZE FAIL (the record frozen after the application): the Q01-FREEZE row stays
        FAIL (REJECT independently) and the contract path is INVALID (the lifecycle / record-binding preconditions)."""
        g = TE.Case('q01-guard', tempfile.mkdtemp())
        g.rewrite_tolerances(lambda t: t['derivation'].__setitem__('frozen_at', '2027-01-15T08:20:00Z'))   # T0 + 1200: after applied
        real = v4.measure

        def measured_departure(ctx, c, *a):
            return v4.Measured(v=5.0, n=30.0) if c['metric'] == 'gate_a_departure' else real(ctx, c, *a)
        with mock.patch.object(v4, 'measure', measured_departure):
            v = g.independent()
            g.synthetic_driver()
            r = g.run()
        by = {x['id']: x for x in v['checks']}
        self.assertTrue(by['Q01-GUARD:G-GATE-A']['detail'].startswith('GUARD_DEPARTURE'))
        self.assertEqual(by['Q01-FREEZE']['status'], 'FAIL', by['Q01-FREEZE'])
        self.assertFalse(by['Q01-FREEZE']['detail'].startswith('GUARD_DEPARTURE'))
        self.assertEqual(v['outcome'], 'REJECT')
        self.assertEqual(r['disposition'], E.INVALID, r['reasons'])
        self.assertTrue({'LIFECYCLE', 'TOLERANCES'} & TE.failed(r), r['reasons'])
        rows = [{'id': 'G-GATE-A', 'kind': 'scientific', 'role': 'baseline', 'guard': True, 'verdict': 'FAIL'},
                {'id': 'Q01-FREEZE', 'kind': 'freeze', 'role': None, 'guard': False, 'verdict': 'FAIL'}]
        self.assertEqual(i4.guard_disposition(rows), 'INVALID')   # iface 1.10: the same disposition
        self.assertEqual(i4.guard_precedence(rows)['Q01-FREEZE'], ('FAIL', None))

    def test_scientific_id_set(self):
        for cid in ('Q01-EFFECT:x', 'Q01-FAMILY-RECOVERY:x', 'Q01-STATIONARITY:x', 'Q01-RECOVERY', 'Q01-POST-RECOVERY', 'Q01-BASELINE',
                    'Q01-PRE-INJECTION'):
            self.assertTrue(q01.is_scientific(cid), cid)
        for cid in ('Q01-TOL', 'Q01-ID', 'Q01-FREEZE', 'Q01-APPLY', 'Q01-REMOVE', 'Q01-DISPOSITION', 'Q01-WINDOWS', 'Q01-GATE-A-GAP',
                    'Q01-TELEMETRY', 'Q01-CAPTURE', 'Q01-RECOVERY-WINDOW', 'Q01-RECOVERY-ANCHOR', 'Q01-QUEUE-DRAIN', 'Q01-GUARD:G',
                    'Q01-RECOVERY-ANCHOR:x', 'Q01-EFFECT'):
            self.assertFalse(q01.is_scientific(cid), cid)

    def test_guard_departure_with_a_failing_recovery_is_inconclusive(self):
        """D-STAT-5 (reverses L-1): a measured departure turns every FAIL, recovery included, into MISSING GUARD_DEPARTURE."""
        v = self.guard_case(recovery=0.5, departure=True)
        by = {x['id']: x for x in v['checks']}
        self.assertTrue(by['Q01-GUARD:G-GATE-A']['detail'].startswith('GUARD_DEPARTURE'))
        row = by['Q01-FAMILY-RECOVERY:f02_p95_ratio']
        self.assertEqual(row['status'], 'MISSING', row)
        self.assertTrue(row['detail'].startswith('GUARD_DEPARTURE: '), row['detail'])
        self.assertEqual(row['values'], next(x for x in self.guard_case(recovery=0.5)['checks'] if x['id'] == row['id'])['values'])
        self.assertEqual(v['outcome'], 'INCONCLUSIVE')
        self.assertFalse([x for x in v['checks'] if x['status'] == 'FAIL' or 'GUARD_PRECEDENCE' in x['detail']])

    def test_unmeasured_guard_with_a_failing_recovery_is_reject(self):
        v = self.guard_case(recovery=0.5)
        self.assertEqual(next(x for x in v['checks'] if x['id'] == 'Q01-FAMILY-RECOVERY:f02_p95_ratio')['status'], 'FAIL')
        self.assertEqual(v['outcome'], 'REJECT')

    def test_unmeasured_guard_with_a_failing_effect_is_reject(self):
        v = self.guard_case(effect=1.0)
        self.assertEqual(next(x for x in v['checks'] if x['id'] == 'Q01-EFFECT:f02_p95')['status'], 'FAIL')
        self.assertEqual(v['outcome'], 'REJECT')   # 'not specified yet' is no departure

    def test_stationarity_guard_refused(self):
        g = TE.Case('q01-guard', tempfile.mkdtemp())
        g.rewrite_contract(lambda k: k['acceptance']['checks'][-1].__setitem__('role', 'stationarity'))
        g.synthetic_driver()
        r = g.run()
        self.assertEqual(r['disposition'], E.INVALID)
        self.assertTrue(any('baseline' in x for x in r['reasons']), r['reasons'])

    def test_contract_guard_missing_from_the_record_is_refused(self):
        g = TE.Case('q01-guard', tempfile.mkdtemp())
        g.rewrite_tolerances(lambda t: t.pop('guard_checks'))
        g.synthetic_driver()
        r = g.run()
        self.assertEqual(r['disposition'], E.INVALID)
        self.assertTrue(any('not in the record guard_checks' in x for x in r['reasons']), r['reasons'])

    def test_record_rules(self):
        base = TE.load(os.path.join(TE.FX, 'q01-guard', 'tolerances.json'))
        cases = []
        t = json.loads(json.dumps(base)); t['guard_checks'][0]['metric'] = 'target_http_p95_delta_s'; cases.append((t, 'guard_checks entry is a guard'))
        t = json.loads(json.dumps(base)); t['guard_checks'][0]['check']['on_fail'] = 'REJECT'; cases.append((t, 'guard_checks entry is a guard'))
        t = json.loads(json.dumps(base)); t['families']['F-SERVICE-LATENCY']['effect'][0]['metric'] = 'gate_a_departure'
        cases.append((t, 'judged only by a guard_checks entry'))
        t = json.loads(json.dumps(base)); t['guard_checks'][0]['check']['id'] = 'f02_p95'; cases.append((t, 'unique id'))
        t = json.loads(json.dumps(base)); t['families']['F-SERVICE-LATENCY']['effect'][0]['check']['on_fail'] = 'MAYBE'
        cases.append((t, 'on_fail'))
        for t, text in cases:
            with self.subTest(text=text):
                self.assertTrue(any(text in p for p in T.validate(T.parse(json.dumps(t).encode()))), T.validate(T.parse(json.dumps(t).encode())))
        t = json.loads(json.dumps(base)); t['families']['F-SERVICE-LATENCY']['effect'][0]['check']['guard'] = False
        self.assertFalse([p for p in T.validate(T.parse(json.dumps(t).encode())) if 'guard' in p])   # absent = false

    def test_disposition_rules_bound_to_the_record(self):
        g = TE.Case('q01-guard', tempfile.mkdtemp())
        g.rewrite_contract(lambda k: k['acceptance']['checks'][-1]['disposition_rules']['inconclusive'].__setitem__('max_gap_s', 20))
        g.synthetic_driver()
        r = g.run()
        self.assertEqual(r['disposition'], E.INVALID)
        self.assertTrue(any('max_gap_s' in x for x in r['reasons']), r['reasons'])

    def test_contract_guard_field_refused_and_tampering_detected(self):
        """REVIEW-GEN-F-2960a99 p1 (regression): a guard on the contract side is not an I4 field, and with it a tampered stamp,
        scientific_sha256 and executor placeholder are refused (the full iface validation runs, never filtered): INVALID."""
        def con(k):
            g = copy.deepcopy(k['acceptance']['checks'][0])
            g.update(id='g_base', role='baseline', direction='decrease', guard=True, criterion=dict(g['criterion'], op='<=', value=1.0),
                     alpha_allocated=dict(g['alpha_allocated'], holm_family='guard', m=1, design_alpha=0.05, rank_rule='bonferroni'),
                     mde_ref=dict(g['mde_ref'], value=0.0))
            k['acceptance']['checks'].append(g)
        self.c.rewrite_contract(con)
        self.c.synthetic_driver()
        k = TE.load(self.c.contract)
        self.assertTrue(any('guard' in p for p in E.contract_problems(k)))
        k['scientific_sha256'], k['content_sha256'] = '0' * 64, '1' * 64
        k['executor'] = {'schema': k['executor']['schema'], 'sha256': '0' * 64}
        TE.dump(self.c.contract, k)
        self.assertTrue(E.contract_problems(k))   # the guard key is a structure error: refused, never filtered
        control = copy.deepcopy(k)
        control['acceptance']['checks'] = [x for x in control['acceptance']['checks'] if 'guard' not in x]
        self.assertTrue(any('content_sha256' in p or 'scientific_sha256' in p for p in E.contract_problems(control)))   # without it, the tamper shows
        r = self.c.run()
        self.assertEqual(r['disposition'], E.INVALID)
        self.assertIn('CONTRACT', TE.failed(r))



def bb_pmf(n, p, phi):
    """{k: P(K = k)} of a beta-binomial with variance inflation phi over the binomial (phi = 1: the binomial itself)."""
    sd = math.sqrt(n * p * (1 - p) * phi) + 1
    lo, hi = max(0, int(n * p - 25 * sd)), min(n, int(n * p + 25 * sd) + 1)
    if phi <= 1 + 1e-12:
        lb = lambda k: math.lgamma(n + 1) - math.lgamma(k + 1) - math.lgamma(n - k + 1) + k * math.log(p) + (n - k) * math.log1p(-p)
        return {k: math.exp(lb(k)) for k in range(lo, hi + 1) if lb(k) > -70}
    rho = (phi - 1) / (n - 1)
    ab = 1 / rho - 1
    a, b = p * ab, (1 - p) * ab
    lbeta = math.lgamma(a + b) - math.lgamma(a) - math.lgamma(b)
    out = {}
    for k in range(lo, hi + 1):
        lp = (math.lgamma(n + 1) - math.lgamma(k + 1) - math.lgamma(n - k + 1) + math.lgamma(k + a) + math.lgamma(n - k + b)
              - math.lgamma(n + a + b) + lbeta)
        if lp > -70:
            out[k] = math.exp(lp)
    return out


def deflated_upper_size(nB, nw, pB, d, a, phi, infl):
    """Exact size, at the H0 boundary p_w = pB + d with beta-binomial(phi) counts, of binomial_upper on counts deflated by infl."""
    W, Bd = bb_pmf(nw, min(1.0, pB + d), phi), bb_pmf(nB, pB, phi)
    nw_eff, nB_eff = v4.deflate_ceil(nw, infl), v4.deflate_floor(nB, infl)   # the delta-2 directional rule (v4.upper_counts)
    kws = sorted(W)
    tail_raw, run = {}, 0.0
    for k in reversed(kws):
        run += W[k]
        tail_raw[k] = run
    crit, tot = {}, 0.0
    for kB, pr in Bd.items():
        kB_eff = min(v4.deflate_ceil(kB, infl), nB_eff)
        if kB_eff not in crit:
            null = min(1.0, v4.clopper_pearson_upper(kB_eff, nB_eff, a / 2) + d)
            if null >= 1:
                crit[kB_eff] = None
            else:
                lo, hi = 0, nw_eff + 1   # the least k_eff with tail(nw_eff, k_eff, null) <= a / 2
                while lo < hi:
                    mid = (lo + hi) // 2
                    if v4.tail(nw_eff, mid, null) <= a / 2:
                        hi = mid
                    else:
                        lo = mid + 1
                crit[kB_eff] = lo
        c = crit[kB_eff]
        if c is None or c > nw_eff:
            continue
        first = next((k for k in kws if min(v4.deflate_floor(k, infl), nw_eff) >= c), None)   # the least raw kw whose k_eff rejects
        tot += pr * (tail_raw[first] if first is not None else 0.0)
    return tot


class DeflatedCounts(unittest.TestCase):
    """D-STAT-1: on over-dispersed (beta-binomial phi) counts, binomial_upper on counts deflated by infl = phi keeps size <= alpha in
    every cell of the reviewer's od.py grid; undeflated (infl = 1) it exceeds alpha at phi = 3."""
    ROWS = ((720, 420, 0.01, 0.05, 0.05), (720, 420, 0.05, 0.02, 0.025), (12000, 3000, 0.004, 0.006, 0.025))
    PHIS = (1.0, 1.5, 2.0, 3.0)

    def test_size_table(self):
        over = []
        for nB, nw, pB, d, a in self.ROWS:
            line = []
            for phi in self.PHIS:
                sz = deflated_upper_size(nB, nw, pB, d, a, phi, phi)
                line.append('phi %.1f %.3f' % (phi, sz))
                with self.subTest(nB=nB, phi=phi):
                    self.assertLessEqual(sz, a)
            raw3 = deflated_upper_size(nB, nw, pB, d, a, 3.0, 1.0)
            over.append(raw3 > a)
            sys.stderr.write('\nD-STAT-1 nB=%d nw=%d pB=%.3f d=%.3f a=%.3f deflated: %s | undeflated phi 3: %.3f'
                             % (nB, nw, pB, d, a, ', '.join(line), raw3))
        self.assertTrue(any(over))

    def test_deflate(self):
        fl, ce = v4.deflate_floor, v4.deflate_ceil
        self.assertEqual((fl(63.0, 1.4), fl(360.0, 1.4), fl(84.0, 1.4), fl(7.0, 1.0)), (45, 257, 60, 7))
        self.assertEqual((ce(360.0, 1.4), ce(84.0, 1.4), ce(7.0, 1.0), ce(0.0, 1.4)), (258, 60, 7, 0))
        self.assertEqual(33 / 1.1 < 30, True)   # IEEE: 29.999999999999996
        self.assertEqual((fl(33, 1.1), ce(33, 1.1)), (30, 30))   # delta-2 D-2: 1e-9 either way

    def test_counts_equal_the_iface_reference(self):
        """I10 1.8 metrics.effective_counts is the reference rounding: upper / two-sided / band counts equal it over a grid (the
        evaluator only adds the k <= n cap, which the reference leaves to the caller)."""
        for infl in (1.0, 1.1, 1.2, 1.4, 1.5, 2.0, 3.0, 7.0 / 3):
            for n in (0, 1, 7, 33, 66, 99, 143, 210, 360, 1001):
                for k in sorted(x for x in {0, 1, n // 3, n // 2, n - 1, n} if 0 <= x <= n):
                    with self.subTest(infl=infl, n=n, k=k):
                        ref = i10.effective_counts('binomial_upper', infl, k_w=k, n_w=n, k_b=k, n_b=n)
                        self.assertEqual(v4.upper_counts(k, n, k, n, infl),
                                         (min(ref['k_w'], ref['n_w']), ref['n_w'], min(ref['k_b'], ref['n_b']), ref['n_b']))
                        ref = i10.effective_counts('binomial_two_sided', infl, k_w=k, n_w=n)
                        _, kf, kc, ne = v4.two_sided_counts(k, n, 0.3, infl)
                        self.assertEqual((sorted({kf, kc}), ne), (sorted({min(x, ref['n_w']) for x in ref['k_w']}), ref['n_w']))
                        self.assertEqual(v4.deflate_floor(n, infl), i10.effective_counts('binomial_band', infl, n_w=n)['n_w'])

    # review-genf/probes/d5_rounding.py rows
    UPPER_ROWS = ((84, 212, 36, 362, 0.10, 3.0), (60, 214, 20, 361, 0.10, 3.0), (84, 210, 36, 360, 0.20, 1.4), (47, 143, 13, 251, 0.10, 2.0))
    TWO_SIDED_ROWS = ((50, 210, 0.30, 3.0), (77, 210, 0.30, 3.0), (52, 210, 0.30, 1.4), (100, 210, 0.40, 3.0))

    def test_upper_caps_k_at_n_after_rounding(self):
        """k_B = n_B (and k_w = n_w) with infl > 1: ce(k) can exceed fl(n); the effective k is capped at its n (Go upperEff)."""
        for k, infl in ((100, 3.0), (10, 3.0), (8, 1.4), (101, 2.0)):
            with self.subTest(k=k, infl=infl):
                kw, nw, kb, nb = v4.upper_counts(k, k, k, k, infl)
                self.assertGreater(v4.deflate_ceil(k, infl), v4.deflate_floor(k, infl))   # the case that needs the cap
                self.assertEqual(kb, nb)
                self.assertLessEqual(kw, nw)
                self.assertEqual((kb, nb), (v4.deflate_floor(k, infl), v4.deflate_floor(k, infl)))
        self.assertEqual(v4.upper_counts(100, 100, 100, 100, 3.0), (33, 34, 33, 33))
        self.assertEqual(v4.UpperTest(*v4.upper_counts(100, 100, 100, 100, 3.0), 0.1).u(0.025), 1.0)   # kB = nB: U = 1, never rejects

    def test_upper_rounding_is_the_probe_conservative_column(self):
        """delta-2 D-1: k_w down, n_w up, k_B up, n_B down; p* = the probe's 'conservative' column (plain floor / ceil there)."""
        fl, ce = math.floor, math.ceil
        for kw, nw, kB, nB, d, infl in self.UPPER_ROWS:
            with self.subTest(kw=kw, nw=nw, kB=kB, nB=nB):
                got = v4.UpperTest(*v4.upper_counts(kw, nw, kB, nB, infl), d).p_value()
                probe = v4.UpperTest(fl(kw / infl), ce(nw / infl), ce(kB / infl), fl(nB / infl), d).p_value()
                self.assertEqual(got, probe)
                self.assertGreaterEqual(got, v4.UpperTest(fl(kw / infl), fl(nw / infl), fl(kB / infl), fl(nB / infl), d).p_value())
        self.assertAlmostEqual(v4.UpperTest(*v4.upper_counts(47, 143, 13, 251, 2.0), 0.1).p_value(), 0.0464, places=4)
        self.assertEqual(v4.upper_counts(10, 10, 10, 10, 3.0), (3, 4, 3, 3))   # ce(10/3) = 4 for n_w; k_B capped at n_B

    def test_two_sided_is_the_max_of_floor_and_ceil(self):
        for k, n, p0, infl in self.TWO_SIDED_ROWS:
            with self.subTest(k=k, n=n, p0=p0):
                p, kf, kc, ne = v4.two_sided_counts(k, n, p0, infl)
                self.assertEqual((kf, kc, ne), (v4.deflate_floor(k, infl), v4.deflate_ceil(k, infl), v4.deflate_ceil(n, infl)))
                self.assertEqual(p, max(v4.two_sided(ne, kf, p0), v4.two_sided(ne, kc, p0)))
        self.assertAlmostEqual(v4.two_sided_counts(50, 210, 0.30, 3.0)[0], 0.3613, places=4)   # the probe's 0.24 -> 0.36 row
        self.assertEqual(v4.two_sided_counts(10, 10, 0.5, 3.0)[1:], (3, 4, 4))


class StationarityChecks(unittest.TestCase):
    """Review delta-2: the contract's NON-guard role baseline / stationarity checks are the record's stationarity_checks (bound both
    ways, check.role = the contract role), judged as Q01-STATIONARITY:<id> after the family groups and before guard_checks."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        self.c = TE.Case('q01-stationarity', self.tmp)

    def tearDown(self):
        shutil.rmtree(self.tmp)

    def run_case(self):
        self.c.synthetic_driver()
        return self.c.run()

    def test_fixture(self):
        v = self.c.independent()
        ids = [x['id'] for x in v['checks']]
        rows = [x for x in v['checks'] if x['id'].startswith('Q01-STATIONARITY:')]
        self.assertEqual([(x['id'], x['status']) for x in rows], [('Q01-STATIONARITY:s_base_err', 'PASS'), ('Q01-STATIONARITY:s_pre_err', 'PASS')])
        self.assertGreater(ids.index('Q01-STATIONARITY:s_base_err'), ids.index('Q01-FAMILY-RECOVERY:f02_p95_ratio'))
        self.assertEqual(rows[1]['values']['value'], 0.0)
        self.assertEqual(self.run_case()['disposition'], E.TRAINABLE)

    def test_order_before_the_guards(self):
        g = TE.load(os.path.join(TE.FX, 'q01-guard', 'tolerances.json'))['guard_checks']
        self.c.rewrite_tolerances(lambda t: t.__setitem__('guard_checks', g))
        v = self.c.independent()
        ids = [x['id'] for x in v['checks'] if ':' in x['id']]
        self.assertEqual(ids[-3:], ['Q01-STATIONARITY:s_base_err', 'Q01-STATIONARITY:s_pre_err', 'Q01-GUARD:G-GATE-A'])

    def test_stationarity_fail_rejects(self):
        self.c.rewrite_tolerances(lambda t: t['stationarity_checks'][1].__setitem__('value', -0.01))
        self.c.rewrite_contract(lambda k: k['acceptance']['checks'][3]['criterion'].__setitem__('value', -0.01))
        r = self.run_case()
        self.assertEqual(r['disposition'], E.REJECT, r['reasons'])
        self.assertEqual(next(x for x in r['checks'] if x['id'] == 'Q01-STATIONARITY:s_pre_err')['verdict'], 'FAIL')

    def test_contract_check_missing_from_the_record(self):
        self.c.rewrite_tolerances(lambda t: t.pop('stationarity_checks'))
        r = self.run_case()
        self.assertEqual(r['disposition'], E.INVALID)
        for cid in ('baseline check s_base_err', 'stationarity check s_pre_err'):
            self.assertTrue(any('contract %s is not in the record stationarity_checks' % cid in x for x in r['reasons']), r['reasons'])

    def test_record_entry_without_a_contract_check(self):
        self.c.rewrite_contract(lambda k: k['acceptance'].__setitem__('checks', [x for x in k['acceptance']['checks'] if x['id'] != 's_pre_err']))
        r = self.run_case()
        self.assertEqual(r['disposition'], E.INVALID)
        self.assertTrue(any('record check s_pre_err has no contract check' in x for x in r['reasons']), r['reasons'])

    def test_record_entry_bound_to_an_effect_check(self):
        self.c.rewrite_contract(lambda k: k['acceptance']['checks'][3].__setitem__('role', 'effect'))
        r = self.run_case()
        self.assertEqual(r['disposition'], E.INVALID)
        self.assertTrue(any('s_pre_err is a effect check in the contract but a stationarity_checks entry' in x for x in r['reasons']), r['reasons'])

    def test_role_must_equal_the_contract_role(self):
        reasons = E.record_matches_contract(dict(T.parse(open(self.c.tolerances, 'rb').read()), stationarity_checks=[
            dict(x, check=dict(x['check'], role='stationarity' if x['check']['role'] == 'baseline' else 'baseline'))
            for x in T.parse(open(self.c.tolerances, 'rb').read())['stationarity_checks']]), TE.load(self.c.contract)['acceptance']['checks'])
        self.assertTrue(any("check s_base_err role record 'stationarity', contract 'baseline'" in x for x in reasons), reasons)

    def test_record_rules(self):
        base = TE.load(self.c.tolerances)
        cases = []
        t = json.loads(json.dumps(base)); t['stationarity_checks'][0]['metric'] = 'ns_non2xx_ratio_delta'; cases.append((t, 'a role baseline check judges'))
        t = json.loads(json.dumps(base)); t['stationarity_checks'][1]['metric'] = 'baseline_queue_level'
        t['stationarity_checks'][1]['check']['n_required']['unit'] = 'observations'; cases.append((t, 'a role stationarity check judges'))
        t = json.loads(json.dumps(base)); t['stationarity_checks'][1]['check']['role'] = 'effect'; cases.append((t, "check.role 'effect'"))
        t = json.loads(json.dumps(base)); t['stationarity_checks'][1]['check']['role'] = ''; cases.append((t, "check.role ''"))
        t = json.loads(json.dumps(base)); t['stationarity_checks'][1]['check']['test'] = 'binomial_band'; cases.append((t, 'is a threshold check'))
        t = json.loads(json.dumps(base)); t['stationarity_checks'][0]['check']['guard'] = True; cases.append((t, 'never a guard'))
        t = json.loads(json.dumps(base)); t['stationarity_checks'][0]['metric'] = 'gate_a_departure'; cases.append((t, 'judged only by a guard_checks entry'))
        t = json.loads(json.dumps(base)); t['families']['F-SERVICE-LATENCY']['effect'][0]['check']['role'] = 'stationarity'
        cases.append((t, 'check.role is a stationarity_checks field'))
        t = json.loads(json.dumps(base)); t['stationarity_checks'][0]['check']['on_fail'] = 'INCONCLUSIVE'
        cases.append((t, 'on_fail INCONCLUSIVE is allowed only on a guard check'))
        for t, text in cases:
            with self.subTest(text=text):
                got = T.validate(T.parse(json.dumps(t).encode()))
                self.assertTrue(any(text in p for p in got), got)
        self.assertEqual(T.validate(T.parse(json.dumps(base).encode())), [])
        v3 = json.loads(json.dumps(TE.load(os.path.join(TE.FX, 'pass', 'tolerances.json'))))
        v3['stationarity_checks'] = base['stationarity_checks']
        self.assertTrue(any('stationarity_checks' in p for p in T.validate(T.parse(json.dumps(v3).encode()))))


class gate_on(object):
    """The gate_a_departure.v1 test hook (v4.set_gate_a_departure_enabled), restored on exit."""

    def __enter__(self):
        self.prev = v4.set_gate_a_departure_enabled(True)

    def __exit__(self, *a):
        v4.set_gate_a_departure_enabled(self.prev)


class GateADeparture(unittest.TestCase):
    """A's gate_a_departure.v1 spec (e1284f1a): section 4 judged behind the gate (default off), section 5 verified here only."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp()

    def tearDown(self):
        shutil.rmtree(self.tmp)

    def case(self, name):
        return TE.Case(name, tempfile.mkdtemp(dir=self.tmp))

    def guards(self, c):
        return {x['id']: x for x in c.independent()['checks'] if x['id'].startswith('Q01-GUARD:')}

    def run_gate(self, c):
        with gate_on():
            c.synthetic_driver()
            return c.run()

    def test_gate_is_off_by_default(self):
        self.assertFalse(v4.GATE_A_DEPARTURE_ENABLED)
        for name in ('q01-gate-pass', 'q01-gate-departure', 'q01-guard'):
            for row in self.guards(self.case(name)).values():
                self.assertEqual((row['status'], row['detail']), ('MISSING', 'gate_a_departure: two_sample_departure is not specified yet (fail-closed)'))
        self.assertEqual(v4.set_gate_a_departure_enabled(False), False)

    def test_fixtures_gate_on(self):
        want = {'q01-gate-pass': {'g_lograte_base': 'PASS', 'g_ratio_pre': 'PASS', 'g_p95_pre': 'PASS'},
                'q01-gate-departure': {'g_lograte_pre': 'MISSING', 'g_ratio_base': 'PASS'},
                'q01-gate-missing': {'g_ratio_pre': 'MISSING', 'g_lograte_base': 'PASS'},
                'q01-gate-heavy': {'g_lograte_pre': 'PASS', 'g_lograte_base': 'PASS'}}
        for name, rows in want.items():
            with self.subTest(case=name), gate_on():
                got = self.guards(self.case(name))
                self.assertEqual({k.split(':', 1)[1]: v['status'] for k, v in got.items()}, rows)
                for v in got.values():
                    self.assertTrue({'design_alpha', 'n_required', 'n_needed', 'reference', 'se', 'criterion'} <= set(v['values']))
                    if v['status'] == 'PASS':
                        self.assertLessEqual(abs(v['values']['d']), v['values']['criterion'])
                        self.assertAlmostEqual(v['values']['d'], (v['values']['value'] - v['values']['reference']) / v['values']['se'], places=12)
        with gate_on():
            dep = self.guards(self.case('q01-gate-departure'))['Q01-GUARD:g_lograte_pre']
            self.assertTrue(dep['detail'].startswith('GUARD_DEPARTURE: |D| = '), dep['detail'])
            self.assertGreater(abs(dep['values']['d']), dep['values']['criterion'])
            mis = self.guards(self.case('q01-gate-missing'))['Q01-GUARD:g_ratio_pre']
            self.assertTrue(mis['detail'].startswith('gate_a_departure: base window edge 1800000300.000 of the judged pre_injection window'), mis['detail'])
            self.assertNotIn('value', mis['values'])
            p = self.guards(self.case('q01-gate-pass'))
            self.assertAlmostEqual(p['Q01-GUARD:g_p95_pre']['values']['value'], 0.04 + 0.01 * 0.95, places=12)   # all in (0.04, 0.05]
            self.assertEqual(p['Q01-GUARD:g_ratio_pre']['values']['value'], 0.0)
            self.assertAlmostEqual(p['Q01-GUARD:g_lograte_base']['values']['value'], math.log((720 + 0.5) / 18), places=12)

    def test_end_to_end_with_section_5(self):
        for name, disp, note in (('q01-gate-pass', E.TRAINABLE, 'GATE_A_VERIFIED'), ('q01-gate-departure', E.INCONCLUSIVE, 'GATE_A_VERIFIED'),
                                 ('q01-gate-missing', E.INCONCLUSIVE, 'GATE_A_SERIES_ABSENT'), ('q01-gate-heavy', E.TRAINABLE, 'GATE_A_VERIFIED')):
            with self.subTest(case=name):
                r = self.run_gate(self.case(name))
                self.assertEqual(r['disposition'], disp, r['reasons'])
                self.assertTrue(any(x.startswith(note) for x in r['reasons']), r['reasons'])
                if note == 'GATE_A_VERIFIED':
                    self.assertFalse([x for x in r['reasons'] if 'GATE_A_SERIES_ABSENT' in x])

    def rewrite_line(self, c, gid, fn):
        def edit(chk):
            parts = chk['tolerance_ref'].split(' ')
            kv = dict(p.split('=', 1) for p in parts[1:])
            fn(kv)
            chk['tolerance_ref'] = parts[0] + ' ' + ' '.join('%s=%s' % x for x in kv.items())
        c.rewrite_tolerances(lambda t: [edit(x['check']) for x in t['guard_checks'] if x['check']['id'] == gid])
        c.rewrite_contract(lambda k: [edit(x) for x in k['acceptance']['checks'] if x['id'] == gid])

    def test_gate_departure_turns_an_effect_fail_inconclusive_end_to_end(self):
        c = self.case('q01-gate-departure')
        c.rewrite_tolerances(lambda t: t['families']['F-SERVICE-LATENCY']['effect'][0].__setitem__('value', 1.0))
        c.rewrite_contract(lambda k: (k['acceptance']['checks'][0]['criterion'].__setitem__('value', 1.0),
                                      k['acceptance']['checks'][0]['mde_ref'].__setitem__('value', 2.0)))
        r = self.run_gate(c)
        self.assertEqual(r['disposition'], E.INCONCLUSIVE, r['reasons'])
        self.assertTrue(any(x.startswith('Q01-EFFECT:f02_p95 MISSING: GUARD_DEPARTURE: ') for x in r['reasons']), r['reasons'])
        c = self.case('q01-gate-pass')   # no departure: the FAIL stands
        c.rewrite_tolerances(lambda t: t['families']['F-SERVICE-LATENCY']['effect'][0].__setitem__('value', 1.0))
        c.rewrite_contract(lambda k: (k['acceptance']['checks'][0]['criterion'].__setitem__('value', 1.0),
                                      k['acceptance']['checks'][0]['mde_ref'].__setitem__('value', 2.0)))
        self.assertEqual(self.run_gate(c)['disposition'], E.REJECT)

    def test_post_guard_statuses_equal_the_iface_oracle(self):
        """iface 1.9 contract.guard_precedence / guard_disposition (D-STAT-5) are the oracle: on every v4 fixture (gate on for
        q01-gate-*) the evaluator's pre-rule statuses (a measured guard departure as its raw FAIL) mapped through the oracle equal its
        own post-rule statuses, details and outcome; plus the hook-injected departure cases of GuardCheck."""
        names = sorted(d for d in os.listdir(TE.FX) if d.startswith('q01-'))
        self.assertIn('q01-gate-departure-recovery', names)
        seen = set()
        for name in names:
            with self.subTest(case=name):
                c = self.case(name)
                prev = v4.set_gate_a_departure_enabled(name.startswith('q01-gate-'))
                try:
                    with open(c.tolerances, 'rb') as f:
                        raw = f.read()
                    ev = q01.Evaluation(dict(c.subject, stage_dir=c.stage, gate_a_end=TE.gojson.GoTime.parse(c.subject['gate_a_end'])),
                                        T.parse(raw), hashlib.sha256(raw).hexdigest())
                    v = ev.verdict()
                finally:
                    v4.set_gate_a_departure_enabled(prev)
                seen.add(self.assert_oracle(TE.load(c.contract), ev, v))
        self.assertEqual(seen, {'TRAINABLE', 'INVALID', 'INCONCLUSIVE', 'REJECT'})   # INVALID: q01-anchor-over (a window-kind FAIL)

    @staticmethod
    def contract_id(cid):
        return cid.split(':', 1)[1] if cid.startswith(('Q01-EFFECT:', 'Q01-FAMILY-RECOVERY:', 'Q01-GUARD:', 'Q01-STATIONARITY:')) else cid

    # iface 1.10 rows: the evaluator's own Q01 checks by kind (the scientific ones with their role), contract checks by id
    Q01_SCIENTIFIC_ROLE = {'Q01-RECOVERY': 'recovery', 'Q01-POST-RECOVERY': 'post_recovery', 'Q01-BASELINE': 'baseline',
                           'Q01-PRE-INJECTION': 'pre_injection'}
    Q01_INTEGRITY_KIND = {'Q01-TOL': 'binding', 'Q01-ID': 'identity', 'Q01-FREEZE': 'freeze', 'Q01-CAPTURE': 'lifecycle',
                          'Q01-APPLY': 'lifecycle', 'Q01-REMOVE': 'lifecycle', 'Q01-DISPOSITION': 'lifecycle', 'Q01-TELEMETRY': 'telemetry',
                          'Q01-WINDOWS': 'window', 'Q01-GATE-A-GAP': 'window', 'Q01-RECOVERY-WINDOW': 'window',
                          'Q01-RECOVERY-ANCHOR': 'window', 'Q01-QUEUE-DRAIN': 'window'}

    def oracle_rows(self, contract, ev):
        cid = GateADeparture.contract_id
        verdicts = {cid(i): s for i, s in ev.pre_guard_statuses if ':' in i}
        integrity = {i: (GateADeparture.Q01_INTEGRITY_KIND[i], s) for i, s in ev.pre_guard_statuses if i in GateADeparture.Q01_INTEGRITY_KIND}
        rows = i4.contract_rows(contract, verdicts, integrity)
        rows += [{'id': i, 'kind': 'scientific', 'role': GateADeparture.Q01_SCIENTIFIC_ROLE[i], 'guard': False, 'verdict': s}
                 for i, s in ev.pre_guard_statuses if i in GateADeparture.Q01_SCIENTIFIC_ROLE]
        mapped = {r['id'] for r in rows}
        unmapped = [i for i, _ in ev.pre_guard_statuses if cid(i) not in mapped and i not in mapped]
        self.assertEqual(unmapped, [], 'every check has an iface 1.10 row')
        return rows

    def assert_oracle(self, contract, ev, v, contract_disposition=None):
        """iface 1.10 contract_rows / guard_precedence / guard_disposition (role- and kind-aware, D-STAT-5a) as the oracle: the
        evaluator's post-rule statuses (and GUARD_DEPARTURE details) equal the oracle's on every row. The disposition: the oracle's
        INVALID (an integrity FAIL) is the contract path's INVALID only for the lifecycle / binding kinds the evaluator raises as
        preconditions; for a Q01 integrity FAIL the independent outcome stays REJECT (review delta-3 MINOR, ledger ruling), which
        is asserted here as a known, stated difference."""
        cid = GateADeparture.contract_id
        rows = GateADeparture.oracle_rows(self, contract, ev)
        post = i4.guard_precedence(rows)
        mine = {cid(x['id']): x for x in v['checks']}
        mine.update({x['id']: x for x in v['checks']})
        for i, (status, detail) in post.items():
            self.assertEqual(mine[i]['status'], status, i)
            if detail is not None:
                self.assertTrue(mine[i]['detail'].startswith(i4.GUARD_DEPARTURE), mine[i])
        disp = i4.guard_disposition(rows)
        got = {'PASS': 'TRAINABLE'}.get(v['outcome'], v['outcome'])
        if disp == 'INVALID':
            self.assertEqual(got, 'REJECT')   # the stated difference (an integrity FAIL inside Q01)
            if contract_disposition is not None:
                self.assertIn(contract_disposition, ('INVALID', 'REJECT'))
        else:
            self.assertEqual(got, disp)
        return disp

    def test_departure_recovery_fixture(self):
        with gate_on():
            v = self.case('q01-gate-departure-recovery').independent()
        by = {x['id']: x for x in v['checks']}
        self.assertTrue(by['Q01-GUARD:g_lograte_pre']['detail'].startswith('GUARD_DEPARTURE: |D| = '))
        row = by['Q01-FAMILY-RECOVERY:f02_p95_ratio']
        self.assertEqual(row['status'], 'MISSING')
        self.assertTrue(row['detail'].startswith('GUARD_DEPARTURE: target_http_p95_ratio = '), row['detail'])
        self.assertEqual(v['outcome'], 'INCONCLUSIVE')
        r = self.run_gate(self.case('q01-gate-departure-recovery'))
        self.assertEqual(r['disposition'], E.INCONCLUSIVE, r['reasons'])
        with self.subTest('gate off: the guard is unmeasured, the recovery FAIL stands'):
            self.assertEqual(self.case('q01-gate-departure-recovery').independent()['outcome'], 'REJECT')

    def test_window_length_disagreement_is_invalid(self):
        c = self.case('q01-gate-pass')
        self.rewrite_line(c, 'g_lograte_base', lambda kv: kv.update(length_s='170.0', base_windows='17'))
        with gate_on():
            row = self.guards(c)['Q01-GUARD:g_lograte_base']
        self.assertEqual(row['status'], 'FAIL')
        self.assertTrue(row['detail'].startswith('INVALID: the judged baseline window is 180.000 s'), row['detail'])
        r = self.run_gate(c)
        self.assertEqual(r['disposition'], E.INVALID)
        self.assertTrue(any(x.startswith('GATE_A: Q01-GUARD:g_lograte_base INVALID: ') for x in r['reasons']), r['reasons'])

    def test_section_5_mismatch_is_invalid(self):
        c = self.case('q01-gate-pass')
        self.rewrite_line(c, 'g_ratio_pre', lambda kv: kv.update(se=repr(float(kv['se']) * (1 + 1e-6))))
        r = self.run_gate(c)
        self.assertEqual(r['disposition'], E.INVALID)
        self.assertTrue(any(x.startswith('GATE_A_VERIFY: Q01-GUARD:g_ratio_pre: the pinned') for x in r['reasons']), r['reasons'])
        self.assertTrue(any('se pinned' in x for x in r['reasons']), r['reasons'])
        c = self.case('q01-gate-pass')
        self.rewrite_line(c, 'g_ratio_pre', lambda kv: kv.update(se=repr(float(kv['se']) * (1 + 1e-10))))   # within 1e-9 relative
        self.assertEqual(self.run_gate(c)['disposition'], E.TRAINABLE)

    def test_record_rules(self):
        base = TE.load(os.path.join(TE.FX, 'q01-gate-pass', 'tolerances.json'))
        line = base['guard_checks'][0]['check']['tolerance_ref']
        cases = (('', 'is not a gate_a_departure.v1 line'), (line.replace('statistic=lograte', 'statistic=mean'), "statistic 'mean'"),
                 (line.replace('series=namespace', 'series=target'), "series 'target'"),
                 (line.replace('window=baseline', 'window=recovery'), "window 'recovery'"),
                 (line.replace('base_windows=18', 'base_windows=17'), 'is not round(length_s / step_s)'),
                 (line.replace('base_windows=18', 'base_windows=18.5'), 'base_windows='),
                 (line.replace('q=0.95', 'q=1.0'), 'q in (0, 1)'), (line.replace(' se=', ' se=-'), 'must be > 0'),
                 (line.replace('reference=', 'reference=0x'), 'reference='), (line + ' broken', 'is not key=value'))
        for ref, text in cases:
            with self.subTest(text=text):
                t = json.loads(json.dumps(base))
                t['guard_checks'][0]['check']['tolerance_ref'] = ref
                got = T.validate(T.parse(json.dumps(t).encode()))
                self.assertTrue(any(text in p and 'pins gate_a_departure.v1' in p for p in got), got)
        t = json.loads(json.dumps(base))
        t['guard_checks'][0]['value'] = round(t['guard_checks'][0]['value'] + 1e-6, 9)
        self.assertTrue(any('is not <= z_crit' in p for p in T.validate(T.parse(json.dumps(t).encode()))))
        t = json.loads(json.dumps(base))
        t['guard_checks'][0]['value'] += 4e-10   # 10 significant digits
        self.assertFalse([p for p in T.validate(T.parse(json.dumps(t).encode())) if 'z_crit' in p])
        self.assertEqual(T.validate(T.parse(json.dumps(base).encode())), [])

    def test_tolerance_ref_bound_to_the_contract(self):
        c = self.case('q01-gate-pass')
        c.rewrite_contract(lambda k: [x.__setitem__('tolerance_ref', x['tolerance_ref'].replace('q=0.95', 'q=0.9'))
                                      for x in k['acceptance']['checks'] if x['id'] == 'g_p95_pre'])
        r = self.run_gate(c)
        self.assertEqual(r['disposition'], E.INVALID)
        self.assertTrue(any('guard g_p95_pre tolerance_ref record' in x for x in r['reasons']), r['reasons'])

    def test_quantile_and_parse_units(self):
        inf = math.inf
        self.assertAlmostEqual(v4.quantile_from_cum([0.1, 0.2, inf], [10, 20, 20], 0.95)[0], 0.19, places=12)
        self.assertAlmostEqual(v4.quantile_from_cum([0.1, 0.2, inf], [10, 20, 20], 0.5)[0], 0.1, places=12)
        self.assertEqual(v4.quantile_from_cum([0.1, 0.2, inf], [10, 10, 20], 0.95)[0], None)   # +Inf
        self.assertEqual(v4.quantile_from_cum([0.1, inf], [0, 0], 0.95)[0], None)              # no observation
        self.assertAlmostEqual(v4.quantile_from_cum([0.1, 0.2, inf], [10, 10, 10], 1 - 1e-12)[0], 0.1, places=10)   # first j with c_j >= rank
        self.assertAlmostEqual(v4.quantile_from_cum([0.1, 0.2, inf], [0, 10, 10], 0.5)[0], 0.15, places=12)
        # spec v2 section 4: per base-window map, a missing bound takes the map's running maximum, a present bound keeps its own
        # value; the maps are summed bound by bound in time order
        self.assertEqual(v4._window_maps_cum([{0.1: 5, 0.2: 3, inf: 9}]), ([0.1, 0.2, inf], [5, 3, 9]))
        self.assertEqual(v4._window_maps_cum([{0.1: 5, inf: 9}, {0.2: 2, inf: 4}]), ([0.1, 0.2, inf], [5, 7, 13]))
        g, why = v4.parse_gate_line('gate_a_departure.v1 statistic=ratio series=namespace window=baseline length_s=25.0 step_s=10.0 '
                                    'base_windows=3 q=0.95 reference=0.1 se=0.01 z_crit=2.0 extra=carried')
        self.assertEqual((g['k'], g['statistic'], why), (3, 'ratio', ''))   # round(2.5) = 3 (Go math.Round, half away from zero)

    def test_pinned_summation_order(self):
        """Spec v2 5.8: plain IEEE left-to-right sums (no fsum, no reordering), placements from per-segment prefix sums."""
        self.assertEqual(v4._lsum([1e16, 1.0, -1e16]), 0.0)   # math.fsum gives 1.0: the pinned order is not compensated
        self.assertEqual(math.fsum([1e16, 1.0, -1e16]), 1.0)
        self.assertEqual(v4._mean_var([1e16, 1.0, -1e16])[0], 0.0)
        self.assertEqual(v4._prefix([1.0, 2.0, 3.0]), [0.0, 1.0, 3.0, 6.0])
        import inspect
        for fn in (v4._gate_segments, v4._placement_stat, v4._placements, v4._unit_components, v4._tau_hi, v4.gate_verify, v4._mean_var,
                   v4.gate_statistic, v4._window_count, v4._window_maps_cum):
            self.assertNotIn('fsum', inspect.getsource(fn), fn.__name__)
        sg = v4._gate_segments({'segments': [{'step_s': 10.0, 'namespace': {'requests': [1, 2, 3, 4], 'errors': [0, 1, 0, 1]}}]}, 'ratio', 10.0)[0][0]
        self.assertEqual(v4._placement_stat(sg, 'ratio', 1, 2, 0.95), 1 / 5)   # (Perr[3] - Perr[1]) / (Preq[3] - Preq[1])

    def test_d_stat_6_kurtosis_refusal(self):
        """Spec v2 5.5 (D-STAT-6): kappa > KURTOSIS_MAX = 2 is INFEASIBLE: a pinned line the compiler must have refused."""
        segs = [{'step_s': 10.0, 'namespace': {'requests': [40 + ((i * 7 + si) % 5) + (5000 if i % 97 == 0 else 0) for i in range(600)],
                                               'errors': [0] * 600}} for si in range(2)]
        g = {'statistic': 'lograte', 'step_s': 10.0, 'length_s': 20.0, 'q': 0.95, 'k': 2}
        got, why = v4.gate_verify(g, {'segments': segs})
        self.assertEqual(why, '')
        self.assertGreater(got['kappa'], v4.GATE_KURTOSIS_MAX)
        self.assertTrue(got['infeasible'].startswith('D-STAT-6'))
        self.assertTrue(v4.gate_verify_problems(dict(g, **{k: got[k] for k in v4.GATE_VERIFY_KEYS}), got)[0].startswith('D-STAT-6'))
        for case in ('q01-gate-pass', 'q01-gate-heavy'):
            wm = TE.load(os.path.join(TE.FX, case, 'measurement', 'world-measurement.json'))
            for c in TE.load(os.path.join(TE.FX, case, 'tolerances.json'))['guard_checks']:
                got, _ = v4.gate_verify(v4.parse_gate_line(c['check']['tolerance_ref'])[0], wm)
                self.assertLessEqual(got['kappa'], v4.GATE_KURTOSIS_MAX)

    def test_section_5_hand_case(self):
        """Two segments of constant 40 / 50 requests per base window: reference = the mean of the two placement statistics,
        V_between = their sample variance, V(T) = the pooled variance of 42 + 42 placements."""
        segs = [{'step_s': 10.0, 'namespace': {'requests': [r] * 100, 'errors': [0] * 100}} for r in (40, 50)]
        g = {'statistic': 'lograte', 'step_s': 10.0, 'length_s': 180.0, 'q': 0.95, 'k': 18}
        a, b = math.log((720 + 0.5) / 18), math.log((900 + 0.5) / 18)
        per = v4._placements(v4._gate_segments({'segments': segs}, 'lograte', 10.0)[0], 'lograte', 18, 0.95)
        self.assertEqual([len(x) for x in per], [42, 42])
        got, why = v4.gate_verify(g, {'segments': segs})
        self.assertEqual(why, '')
        self.assertAlmostEqual(got['reference'], (a + b) / 2, places=12)
        self.assertAlmostEqual(got['V_between'], (a - b) ** 2 / 2, places=12)
        self.assertEqual(v4._svar([a] * 42 + [b] * 42), ((a - b) / 2) ** 2 * 84 / 83)

    def test_section_5_jittered_hand_values(self):
        segs = TE.load(os.path.join(TE.FX, 'q01-gate-pass', 'measurement', 'world-measurement.json'))['segments']
        g = {'statistic': 'lograte', 'step_s': 10.0, 'length_s': 180.0, 'q': 0.95, 'k': 18}
        got, why = v4.gate_verify(g, {'segments': segs})
        per = [[math.log((math.fsum(sg['namespace']['requests'][i:i + 18]) + 0.5) / 18) for i in range(0, len(sg['namespace']['requests']) - 17, 2)]
               for sg in segs]
        pooled = [v for vs in per for v in vs]
        self.assertAlmostEqual(got['reference'], math.fsum(pooled) / len(pooled), places=12)
        m = [math.fsum(vs) / len(vs) for vs in per]
        self.assertAlmostEqual(got['V_between'], (m[0] - m[1]) ** 2 / 2, places=15)
        self.assertGreaterEqual(got['tau_hi_windows'], 1.0)
        self.assertAlmostEqual(got['V_reference'], got['V_window'] / got['blocks'], places=15)
        self.assertAlmostEqual(got['se'], math.sqrt(got['V_window'] + got['V_reference']), places=15)
        self.assertAlmostEqual(got['blocks'], (300 + 260) * 10.0 / max(180.0, 2 * got['tau_hi_windows'] * 10.0), places=9)
        self.assertIsNone(v4.gate_verify(dict(g, statistic='p95'), {'segments': [{'step_s': 10.0, 'namespace': {'requests': [1]}}]})[0])
        self.assertIsNone(v4.gate_verify(g, {'segments': [dict(segs[0], step_s=5.0)]})[0])


class AnchorConfirmation(unittest.TestCase):
    """N-2: the record recovery_anchor's max_inflight_s / provenance (I5 1.6) and the D-3 tail decision (gen-b delta-4 N5-a TailVerdictFor)."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp()

    def tearDown(self):
        shutil.rmtree(self.tmp)

    def anchor_row(self, case, **conf):
        c = TE.Case(case, tempfile.mkdtemp(dir=self.tmp))
        mpath = os.path.join(c.stage, 'run', 'dataset', c.subject['episode_id'] + '.json')
        if conf:
            m = TE.load(mpath)
            rc = m['phases']['faults'][0]['recovery_confirmation']
            for k, v in conf.items():
                if v is None:
                    rc.pop(k, None)
                else:
                    rc[k] = v
            TE.dump(mpath, m)
        return next(x for x in c.independent()['checks'] if x['id'] == 'Q01-RECOVERY-ANCHOR')

    def confirmation(self, case):
        sub = TE.load(os.path.join(TE.FX, case, 'subject.json'))
        return TE.load(os.path.join(TE.FX, case, 'stage', 'run', 'dataset', sub['episode_id'] + '.json'))['phases']['faults'][0]['recovery_confirmation']

    RECOMPUTED = {'max_inflight_s', 'pre_count', 'pre_failures', 'tail_exercised', 'inflight_bound', 'tail_affected', 'broken_cdf',
                  'failure_lower_p', 'rate_lower_per_s', 'recovery_start_after_removal_s'}

    def test_fixtures(self):
        """N5-a: q01-anchor IN_FLIGHT_ONLY confirmed PASS; q01-anchor-over ABOVE_IN_FLIGHT_BOUND confirmed FAIL; q01-anchor-readfailed
        READ_FAILED unconfirmed PASS."""
        a = self.anchor_row('q01-anchor')
        self.assertEqual(a['status'], 'PASS', a['detail'])
        self.assertEqual(set(a['values']), self.RECOMPUTED | {'tail_s'})
        v = a['values']
        self.assertEqual((v['pre_count'], v['pre_failures'], v['tail_exercised'], v['tail_affected'], v['inflight_bound'], v['tail_s']),
                         (2400.0, 2400.0, 400.0, 3.0, 387.0, 20.0))
        self.assertEqual(v['rate_lower_per_s'], 19.333262858419765)
        self.assertEqual(v['failure_lower_p'], 0.9988739596237807)
        b = self.anchor_row('q01-anchor-over')
        self.assertEqual(b['status'], 'FAIL')
        self.assertTrue(b['detail'].startswith('a confirmed recovery without an IN_FLIGHT_ONLY tail decision (ABOVE_IN_FLIGHT_BOUND)'), b['detail'])
        self.assertEqual(set(b['values']), self.RECOMPUTED)
        self.assertEqual((b['values']['tail_exercised'], b['values']['tail_affected'], b['values']['inflight_bound']), (2000.0, 390.0, 387.0))
        c = self.anchor_row('q01-anchor-readfailed')
        self.assertEqual(c['status'], 'PASS', c['detail'])
        rf = TE.Case('q01-anchor-readfailed', tempfile.mkdtemp(dir=self.tmp)).independent()
        row = next(x for x in rf['checks'] if x['id'] == 'Q01-RECOVERY')   # RECOVERY_NOT_OBSERVED with the unconfirmed confirmation
        self.assertEqual(row['status'], 'FAIL')
        self.assertIn("harness recovery 'RECOVERY_NOT_OBSERVED'", row['detail'])
        self.assertEqual(rf['outcome'], 'REJECT')
        self.assertEqual(self.confirmation('q01-anchor-readfailed')['tail_decision']['verdict'], 'READ_FAILED')

    def test_confirmation_without_its_fields_fails(self):
        for k in ('tail_affected', 'inflight_bound', 'pre_removal', 'attribution', 'tail_decision'):
            with self.subTest(field=k):
                a = self.anchor_row('q01-anchor', **{k: None})
                self.assertEqual((a['status'], a['detail']), ('FAIL', 'an AFTER_RESTORE_TAIL recovery_confirmation without tail_affected, '
                                                                      'inflight_bound, pre_removal, attribution and tail_decision'))
                self.assertEqual(a['values'], {'recovery_start_after_removal_s': 20.0})

    @staticmethod
    def shift(t, d):
        import datetime
        return (datetime.datetime.strptime(t, '%Y-%m-%dT%H:%M:%SZ') + datetime.timedelta(seconds=d)).strftime('%Y-%m-%dT%H:%M:%SZ')

    def test_read_windows(self):
        rc = self.confirmation('q01-anchor')
        for read, text in (('pre_removal', 'pre_removal is not the fault-active period [applied, clearance)'),
                           ('attribution', 'the attribution read is not the tail [clearance, recovery start)')):
            for key, d in (('window_start', 1), ('window_end', -1)):
                with self.subTest(read=read, key=key):
                    a = self.anchor_row('q01-anchor', **{read: dict(rc[read], **{key: self.shift(rc[read][key], d)})})
                    self.assertEqual((a['status'], a['detail']), ('FAIL', text))

    def test_max_inflight_must_be_frozen(self):
        c = TE.Case('q01-anchor', tempfile.mkdtemp(dir=self.tmp))
        c.rewrite_tolerances(lambda t: (t['recovery_anchor'].pop('max_inflight_s'), t['recovery_anchor'].__setitem__('max_inflight_provenance', '')))
        a = next(x for x in c.independent()['checks'] if x['id'] == 'Q01-RECOVERY-ANCHOR')
        self.assertEqual((a['status'], a['detail']), ('FAIL', 'max_inflight_s is not frozen: the in-flight bound cannot be recomputed'))

    def test_recorded_decision_must_match_its_recomputation(self):
        rc = self.confirmation('q01-anchor')
        td, at, pr = rc['tail_decision'], rc['attribution'], rc['pre_removal']
        for patch, text in (({'tail_decision': dict(td, alpha=0.1)}, "are not the rule's 0.05 / 20"),
                            ({'tail_decision': dict(td, min_pre_count=10)}, "are not the rule's 0.05 / 20"),
                            ({'tail_affected': 4}, "tail_affected 4 is not the attribution read's affected-call count 3"),
                            ({'tail_decision': dict(td, pre_count=2399)}, "the tail decision's inputs"),
                            ({'tail_decision': dict(td, pre_failures=2399)}, "the tail decision's inputs"),
                            ({'tail_decision': dict(td, pre_window_ns=td['pre_window_ns'] + 1)}, "the tail decision's inputs"),
                            ({'tail_decision': dict(td, tail_exercised=401)}, "the tail decision's inputs"),
                            ({'inflight_bound': 386}, 'does not match its recomputation'),
                            ({'tail_decision': dict(td, inflight_bound=386)}, 'does not match its recomputation'),
                            ({'tail_decision': dict(td, verdict='NOT_SEPARABLE')}, 'does not match its recomputation'),
                            ({'tail_decision': dict(td, rate_lower_per_s=td['rate_lower_per_s'] * (1 + 1e-8))}, 'does not match its recomputation'),
                            ({'tail_decision': dict(td, failure_lower_p=td['failure_lower_p'] - 1e-8)}, 'does not match its recomputation'),
                            ({'tail_decision': dict(td, broken_cdf=1e-8)}, 'does not match its recomputation'),
                            ({'attribution': dict(at, reason='timed out')}, 'does not match its recomputation'),   # READ_FAILED recomputed
                            ({'pre_removal': dict(pr, observations=dict(pr['observations'], timeout_ops=1)),
                              'tail_decision': dict(td, pre_failures=2401)}, 'does not match its recomputation')):   # f_pre > n_pre
            with self.subTest(patch=sorted(patch)):
                a = self.anchor_row('q01-anchor', **patch)
                self.assertEqual(a['status'], 'FAIL')
                self.assertIn(text, a['detail'])
                self.assertEqual(set(a['values']), self.RECOMPUTED)
        a = self.anchor_row('q01-anchor', tail_decision=dict(td, rate_lower_per_s=td['rate_lower_per_s'] * (1 + 1e-10)))
        self.assertEqual(a['status'], 'PASS')   # within 1e-9 x max(1, |a|, |b|)

    def test_unconfirmed_above_bound_is_not_a_fail(self):
        self.assertEqual(self.anchor_row('q01-anchor-over', confirmed=False)['status'], 'PASS')

    def test_signals_are_not_affected_counts(self):
        self.assertEqual(v4.read_counts({'exercised_ops': 10, 'affected_ops': 2, 'timeout_ops': 1, 'mutation_present': 1, 'target_reachable': 1,
                                         'mutation_applied': 1}), (10, 3))
        self.assertEqual(v4.read_counts({}), (0, 0))

    def test_tail_verdict_pinned_values(self):
        """gen-b delta-4 N5-a, the lead's pinned rows (pre window 120 s, tail 20 s, max_inflight 20 s)."""
        S = 1000000000

        def tv(n_pre, f_pre, n_tail, k, pre=120):
            return v4.tail_verdict(n_pre, f_pre, pre * S, 20 * S, 20 * S, n_tail, k)
        d = tv(2400, 2400, 400, 3)
        self.assertEqual((d['verdict'], d['inflight_bound'], d['rate_lower_per_s'], d['failure_lower_p']),
                         ('IN_FLIGHT_ONLY', 387, 19.333262858419765, 0.9988739596237807))
        self.assertLess(d['broken_cdf'], 1e-100)
        d = tv(2400, 2400, 2000, 390)
        self.assertEqual((d['verdict'], d['inflight_bound'], d['rate_lower_per_s'], d['failure_lower_p']),
                         ('ABOVE_IN_FLIGHT_BOUND', 387, 19.333262858419765, 0.9988739596237807))
        d = tv(2400, 240, 10, 1)
        self.assertEqual((d['verdict'], d['inflight_bound'], d['rate_lower_per_s'], d['failure_lower_p']),
                         ('NOT_SEPARABLE', 387, 19.333262858419765, 0.09037338739353944))
        self.assertAlmostEqual(d['broken_cdf'], 0.7731300768973122, delta=1e-12)
        d = tv(2400, 240, 60, 1)
        self.assertEqual((d['verdict'], d['failure_lower_p']), ('IN_FLIGHT_ONLY', 0.09037338739353944))
        self.assertAlmostEqual(d['broken_cdf'], 0.023684775225306515, delta=1e-12)
        d = tv(2400, 0, 400, 0)
        self.assertEqual((d['verdict'], d['failure_lower_p'], d['broken_cdf']), ('NOT_SEPARABLE', 0.0, 1.0))
        d = tv(2400, 2400, 0, 0)
        self.assertEqual((d['verdict'], d['broken_cdf']), ('NOT_SEPARABLE', 1.0))
        d = tv(10, 10, 400, 0)
        self.assertEqual((d['verdict'], d['inflight_bound'], d['rate_lower_per_s']), ('PRE_COUNT_LOW', 1, 0.04519604000813606))
        d = tv(25, 25, 30, 0)
        self.assertEqual((d['verdict'], d['inflight_bound'], d['rate_lower_per_s'], d['failure_lower_p']),
                         ('IN_FLIGHT_ONLY', 3, 0.14484745800442017, 0.9023464939939491))
        self.assertAlmostEqual(d['broken_cdf'], 4.9049570062593975e-31, delta=1e-40)
        for bad in ((2400, 2400, 400, 3, 0), (2400, 2401, 400, 3, 120), (2400, -1, 400, 3, 120), (2400, 2400, 400, 401, 120),
                    (2400, 2400, 400, -1, 120)):
            with self.subTest(bad=bad):
                self.assertEqual(tv(*bad[:4], pre=bad[4])['verdict'], 'READ_FAILED')
        self.assertEqual(v4.tail_verdict(2400, 2400, 120 * S, 0, 20 * S, 400, 3)['verdict'], 'READ_FAILED')
        self.assertEqual(v4.tail_verdict(2400, 2400, 120 * S, 20 * S, 0, 400, 3)['verdict'], 'READ_FAILED')
        self.assertEqual((v4.poisson_lower(0), v4.wilson_lower(0, 10), v4.wilson_lower(3, 0)), (0.0, 0.0, 0.0))
        self.assertEqual((v4.tail_binomial_cdf(-1, 5, 0.5), v4.tail_binomial_cdf(5, 5, 0.5), v4.tail_binomial_cdf(2, 5, 0.0),
                          v4.tail_binomial_cdf(2, 5, 1.0)), (0.0, 1.0, 1.0, 0.0))
        self.assertAlmostEqual(v4.tail_binomial_cdf(2, 5, 0.5), 16 / 32, places=15)
        self.assertEqual(v4.go_seconds(1500000000), 1.5)

    def test_end_to_end_dispositions(self):
        for case, want in (('q01-anchor', E.TRAINABLE), ('q01-anchor-over', E.REJECT), ('q01-anchor-readfailed', E.REJECT)):
            with self.subTest(case=case):
                c = TE.Case(case, tempfile.mkdtemp())
                c.synthetic_driver()
                self.assertEqual(c.run()['disposition'], want)

    def test_record_rules(self):
        t = TV_record('q01-anchor')
        self.assertEqual(T.validate(t), [])
        for patch, text in (({'max_inflight_provenance': ''}, 'go together'), ({'max_inflight_s': 15.0}, '>= tail_s'),
                            ({'max_inflight_s': 301.0}, '(0, 300]'), ({'max_inflight_provenance': 'GUESSED'}, 'MEASURED')):
            with self.subTest(patch=patch):
                bad = json.loads(json.dumps(t))
                bad['recovery_anchor'].update(patch)
                self.assertTrue(any(text in p for p in T.validate(bad)), T.validate(bad))

    def test_d4_probe_max_inflight_is_parsed(self):
        raw = TE.load(os.path.join(TE.FX, 'q01-latency', 'tolerances.json'))
        raw.pop('content_sha256', None)
        raw['recovery_anchor'] = {'mode': 'AFTER_RESTORE_TAIL', 'tail_s': 2, 'max_inflight_s': 2.75, 'max_inflight_provenance': 'DECLARED'}
        t = T.parse(json.dumps(common.stamp(raw), sort_keys=True).encode())   # no unknown-field refusal any more
        self.assertEqual(T.validate(t), [])


def TV_record(case):
    with open(os.path.join(TE.FX, case, 'tolerances.json'), 'rb') as f:
        return T.parse(f.read())


class FrozenGolden(unittest.TestCase):
    """iface examples/experiment-contract.v2.FROZEN-SYNTHETIC.json is the FROZEN-path golden: every rule holds; one broken is refused."""
    GOLDEN = os.path.join(os.path.dirname(os.path.abspath(i4.__file__)), 'examples', 'experiment-contract.v2.FROZEN-SYNTHETIC.json')

    def broken(self, fn):
        c = {k: v for k, v in TE.load(self.GOLDEN).items() if k not in ('content_sha256', 'scientific_sha256')}
        fn(c)
        c['scientific_sha256'] = i4.scientific_sha256(c)
        return E.contract_problems(common.stamp(c))

    def test_golden_passes(self):
        g = TE.load(self.GOLDEN)
        self.assertEqual(g['status'], 'FROZEN')
        self.assertEqual(E.contract_problems(g), [])

    def test_golden_carries_no_approval_record(self):
        g = TE.load(self.GOLDEN)
        self.assertNotIn('policy_adoption', g)
        self.assertNotIn('decided_by', json.dumps(g))
        self.assertEqual(self.broken(lambda c: c.__setitem__('policy_adoption', {'status': 'PROPOSED'})), [])

    def test_each_rule_refused(self):
        for name, fn in (('sealed_at = freeze_at', lambda c: c['measurement_seal'].__setitem__('sealed_at', c['freeze_at'])),
                         ('no measurement_seal', lambda c: c.pop('measurement_seal')),
                         ('free-text rank rule', lambda c: c['acceptance']['checks'][0]['alpha_allocated'].__setitem__('rank_rule', 'Holm step-down'))):
            with self.subTest(rule=name):
                self.assertTrue(self.broken(fn), name)

    def test_scientific_view_drops_the_tolerances_path(self):
        g = TE.load(self.GOLDEN)
        moved = json.loads(json.dumps(g))
        moved['acceptance']['tolerances']['path'] = 'elsewhere/Q01-TOLERANCES.json'
        self.assertEqual(i4.scientific_sha256(moved), i4.scientific_sha256(g))


class RecoveryAnchor(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        self.c = TE.Case('q01-latency', self.tmp)
        self.manifest = os.path.join(self.c.stage, 'run', 'dataset', TE.load(os.path.join(self.c.dir, 'subject.json'))['episode_id'] + '.json')

    def tearDown(self):
        shutil.rmtree(self.tmp)

    def set_fault(self, **kv):
        """phases.faults[0] fields (gen-b manifest.go: recovery_anchor, recovery_tail_ns)."""
        m = TE.load(self.manifest)
        m['phases']['faults'][0].update(kv)
        TE.dump(self.manifest, m)

    def set_phases(self, **kv):
        """phases fields (gen-b manifest.go: onset_shift_ns, v8 only)."""
        m = TE.load(self.manifest)
        m['phases'].update(kv)
        TE.dump(self.manifest, m)

    def anchor(self):
        return next(x for x in self.c.independent()['checks'] if x['id'] == 'Q01-RECOVERY-ANCHOR')

    def test_unfrozen_after_restore_tail_fails(self):
        self.set_fault(recovery_anchor='AFTER_RESTORE_TAIL', recovery_tail_ns=20000000000)
        self.assertEqual(self.anchor()['status'], 'FAIL')

    def test_frozen_tail_without_confirmation_fails_closed_and_mismatches_fail(self):
        # review delta-4 MINOR-2: a frozen AFTER_RESTORE_TAIL episode with no recovery_confirmation has no tail decision
        self.c.rewrite_tolerances(lambda t: t.__setitem__('recovery_anchor', {'mode': 'AFTER_RESTORE_TAIL', 'tail_s': 20}))
        self.set_fault(recovery_anchor='AFTER_RESTORE_TAIL', recovery_tail_ns=20000000000)
        self.set_phases(onset_shift_ns=5000000000)
        a = self.anchor()
        self.assertEqual((a['status'], a['values']), ('FAIL', {'recovery_start_after_removal_s': 20.0, 'tail_s': 20.0}))
        self.assertIn('without its recovery_confirmation', a['detail'])
        self.set_fault(recovery_tail_ns=30000000000)
        self.assertEqual(self.anchor()['status'], 'FAIL')
        self.set_fault(recovery_anchor='REMOVAL', recovery_tail_ns=20000000000)
        self.assertEqual(self.anchor()['status'], 'FAIL')

    def test_frozen_tail_but_start_differs_fails(self):
        self.c.rewrite_tolerances(lambda t: t.__setitem__('recovery_anchor', {'mode': 'AFTER_RESTORE_TAIL', 'tail_s': 10}))
        self.set_fault(recovery_anchor='AFTER_RESTORE_TAIL', recovery_tail_ns=10000000000)
        self.assertEqual(self.anchor()['status'], 'FAIL')   # RECOVERY starts 20 s after the removal

    def test_record_bounds(self):
        t = v4_record()
        t['recovery_anchor'] = {'mode': 'AFTER_RESTORE_TAIL', 'tail_s': 301}
        self.assertTrue(any('recovery_anchor' in p for p in T.validate(t)))

    def test_onset_shift_tolerated(self):
        before = self.c.independent()
        self.set_phases(onset_shift_ns=1000000000)   # phases.onset_shift_ns (v8): ignored for judging
        after = self.c.independent()
        self.assertEqual(after['outcome'], 'PASS')
        self.assertEqual([(c['id'], c['status'], c['values']) for c in after['checks']], [(c['id'], c['status'], c['values']) for c in before['checks']])


if __name__ == '__main__':
    unittest.main()
