"""Contract-driven V2 queue admission vs the pinned V1 tool lr_queue_effect_evidence.py (read-only on both sides).

  nice -n 19 python3 -I -B ops/factory/v2/evaluator/tests/test_queue_admission.py

On every sealed C13 F07 / F08 V1 slot (~/day9-live-roots/LOCAL-RESEARCH-V1, read-only; skipped when absent): with a frozen I4
contract carrying the V1 values (G 14 / 29, ceiling 2.5, drain 20 s) in a non-V1 record, the v2 entry point reproduces the V1 tool
rule by rule; with other values it diverges; a contract pinning the V1 record is refused. The V1 tool is loaded from its file
(sha256 pinned) and never modified.
"""
import copy
import hashlib
import importlib.util
import json
import math
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
FACTORY = os.path.dirname(os.path.dirname(os.path.dirname(HERE)))
REPO = os.path.dirname(os.path.dirname(FACTORY))
sys.path.insert(0, FACTORY)
sys.path.insert(0, os.path.join(HERE, 'fixtures'))

from v2.iface import evaluation as i6  # noqa: E402
from v2.evaluator import queue_admission as QA  # noqa: E402
from v2.evaluator import v1_stage  # noqa: E402
import make_fixtures as MF  # noqa: E402

V1_TOOL = os.path.join(FACTORY, 'admission', 'lr_queue_effect_evidence.py')
LR = os.path.expanduser('~/day9-live-roots/LOCAL-RESEARCH-V1')
C13_RECORD = os.path.join(v1_stage.LR_HOME, 'approved', 'C13', 'Q01-V3-TOLERANCES.json')
C13_SHA = '14e9fc63b7a14891351ab4a1120a393513da08c14e48f4491bd2986dd6de77a5'
with open(os.path.join(HERE, 'fixtures', 'v1-stages.json')) as _f:
    STAGES = [s for s in json.load(_f)['stages'] if s['actuator_id'] in QA.QUEUE_ACTUATORS and s['contract'] == 'arena.d9.q01.v3']
FAMILY = {'F-KAFKA-CONSUMER-SLOWDOWN': 'F07', 'F-RABBIT-CONSUMER-SLOWDOWN': 'F08'}


def v1_tool():
    spec = importlib.util.spec_from_file_location('lr_queue_effect_evidence_v1', V1_TOOL)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


ONE_CONSUMER = {'consumer_concurrency': {'value': 1, 'provenance': 'DECLARED'}, 'replicas': {'value': 1, 'provenance': 'DECLARED'}}


def write_contract(d, record, act, service, slot, G, ceiling, n=1, unit='observations', pin_sha=None, recovery=True, must_validate=True,
                   specs=None, planning=ONE_CONSUMER):
    """A frozen I4 contract in d pinning `record` (a dict) at d/tolerances.json; pin_sha overrides the pinned sha."""
    os.makedirs(d, exist_ok=True)
    raw = (json.dumps(record, indent=1, sort_keys=True) + '\n').encode() if isinstance(record, dict) else record
    with open(os.path.join(d, 'tolerances.json'), 'wb') as f:
        f.write(raw)
    if specs is None:
        specs = [('effect', ('QA-G', 'slot_queue_depth_growth', '>=', G, 'increase', 'threshold', 'episode', n, unit, None, G * 2))]
        if recovery:
            specs.append(('recovery', ('QA-CEIL', 'slot_queue_depth_growth', '<=', ceiling, 'decrease', 'threshold', 'episode', n, unit, None, 0.0)))
    tol = json.loads(raw)
    c = MF.make_contract('qa-%s' % FAMILY[act].lower(), FAMILY[act], act, service, slot, specs, raw, tol, must_validate=must_validate,
                         planning=planning)
    if pin_sha is not None:
        c = {k: v for k, v in c.items() if k not in ('content_sha256', 'scientific_sha256')}
        c['acceptance']['tolerances']['sha256'] = pin_sha
        from v2.iface import contract as i4
        from v2 import common
        c['scientific_sha256'] = i4.scientific_sha256(c)
        c = common.stamp(c)
    p = os.path.join(d, 'contract.json')
    with open(p, 'w') as f:
        f.write(json.dumps(c, indent=1, sort_keys=True) + '\n')
    return p


def qa(cp, stage, **kw):
    """QA.evaluate with the record bound by sha only (I4 1.3: the contract carries no tolerances path)."""
    kw.setdefault('tolerances_path', os.path.join(os.path.dirname(cp), 'tolerances.json'))
    return QA.evaluate(cp, stage, **kw)


def v4_queue_record(base, act, effect, recovery):
    """A stamped v4 record from a v3 record's values with the given (id, metric, op, value, direction, unit) criteria."""
    from v2 import common
    r = copy.deepcopy(base)
    r.update(schema='arena.d9.q01-tolerances.v4', contract='arena.d9.q01.v4', preregistered_by='Synthetic Fixture Author',
             shape={'scenario_shape': 'E2', 'fault_count': 1},
             derivation={'derivation_sha256': MF.DERIVATION_SHA, 'policy_sha256': MF.policy_sha(), 'frozen_at': MF.iso(MF.T0 + 300)})
    fam = r['families'][act]

    def crit(spec):
        cid, metric, op, value, direction, unit = spec
        return {'metric': metric, 'op': op, 'value': value, 'check': {
            'id': cid, 'h0': 'H0 of %s' % cid, 'h1': 'H1 of %s' % cid, 'direction': direction, 'test': 'threshold',
            'alpha_allocated': {'holm_family': 'episode', 'family_alpha': 0.05, 'm': len(effect) + len(recovery), 'design_alpha': 0.05 / (len(effect) + len(recovery)),
                                'rank_rule': 'bonferroni'}, 'n_required': {'value': 1, 'unit': unit}, 'n_effective_inflation': 1.4,
            'histogram_resolution': {'applies': False, 'bounds_s': None}}}
    r['families'] = {act: {'effect_window': fam['effect_window'], 'effect': [crit(x) for x in effect], 'recovery': [crit(x) for x in recovery]}}
    r.pop('anchored_recovery', None)
    return common.stamp(r)


def v4_specs(effect, recovery, mde):
    return [('effect', (cid, m, op, v, d, 'threshold', 'episode', 1, u, None, mde[cid])) for cid, m, op, v, d, u in effect] + \
           [('recovery', (cid, m, op, v, d, 'threshold', 'episode', 1, u, None, mde[cid])) for cid, m, op, v, d, u in recovery]


def v1_under_review_rules(rules, stage):
    """The V1 tool's rules as the review rules restate them (REVIEW-GEN-F-2960a99): K5 shortfall MISSING (MINOR-4); R1
    hX - hB >= 0.9 x delay (M-5); R2 with the contract's capacity (here 1 x 1, the V1 assumption made explicit). Returns
    (rules, [changed rule ids with V1 -> review status])."""
    with open(os.path.join(stage, 'plan', 'targets.json')) as f:
        delay = float((next(iter(json.load(f)['episode']['faults'].values())).get('params') or {}).get('delay_ms') or 0) / 1000.0
    out, changed = [], []
    for r in rules:
        r = copy.deepcopy(r)
        old = r['status']
        if r['id'] == 'K5' and r['status'] == 'FAIL':
            r['status'] = 'MISSING'
        if r['id'] == 'R1':
            v = r['values']
            r['status'] = 'PASS' if v['handler_s'] - v['baseline_handler_s'] >= 0.9 * delay else 'FAIL'
        if r['status'] != old:
            changed.append('%s %s->%s' % (r['id'], old, r['status']))
        out.append(r)
    return out, changed


DERIVED_RULES = {'K3', 'R1', 'R2'}   # review delta-3 Q-1: on the contract's family-derived values only
# C-F07 E4 params with the reviewer's d7_k3 numbers (lambda_hi 50 rec/s, h_hi 0.2 s, alpha 0.05): 2 in flight + 15 = 17
F07_LIMIT_17 = {'limit_records': 17, 'pause_inflight_records': 2, 'pause_inflight_poisson_bound': 15, 'alpha': 0.05}
# C-F08 M-CONSUME-RATIO params of the C formulas (d 1 s, se 0.0002 s, res 1 ms, D 1.2, mu_f,lo 0.9/s, X' 100 s, h_hi 0.03 s)
_Z95 = QA.v4._z(0.95)
F08_C_LIKE = {'delay_ms': 1000, 'r1_alpha': 0.05, 'r1_se_s': 0.0002, 'delay_resolution_s': 0.001,
              'r1_handler_delta_min_s': 1.0 - _Z95 * 0.0002 - 0.001, 'arrival_dispersion': 1.2, 'fault_capacity_lo_per_s': 0.9,
              'effect_counter_span_s': 100.0, 'handler_hi_s': 0.03,
              'r2_capacity_slack': 1.0 + _Z95 * math.sqrt(1.2 / (0.9 * 100.0)) + (0.03 + 1.0) / 100.0}


def v1_equivalent_planning(act, v1_rules, delay):
    """Contract family-derived values chosen equal to the V1 tool's (K3 limit floor(max(2, 5 % of the log-end advance)), R1
    0.9 x delay, R2 slack 1.1): only there may the derived rules reproduce the V1 statuses."""
    if act == 'F-KAFKA-CONSUMER-SLOWDOWN':
        k3 = next((r for r in v1_rules if r['id'] == 'K3'), None)
        adv_end = (k3 or {}).get('values', {}).get('log_end_advance', 0.0)
        lim = int(math.floor(max(2, 0.05 * adv_end)))
        return dict(ONE_CONSUMER, measures={'F07-E4-PAUSE-HELD': {'limit_records': lim, 'pause_inflight_records': 2,
                                                                  'pause_inflight_poisson_bound': lim - 2}})
    return dict(ONE_CONSUMER, measures={'F08-M-CONSUME-RATIO': {'r1_handler_delta_min_s': 0.9 * delay, 'r1_alpha': 0.05,
                                                                 'r2_capacity_slack': 1.1, 'delay_resolution_s': 0.001}})


def verdict_of(rules):
    st = {r['status'] for r in rules} - {'NOT_APPLICABLE'}
    return 'FAIL' if 'FAIL' in st else ('MISSING' if 'MISSING' in st or not st else 'PASS')


def non_v1_copy(record, act=None, G=None):
    r = copy.deepcopy(record)
    r['preregistered_by'] = 'Synthetic Fixture Author'   # a different record (sha) carrying the same values
    if act is not None and G is not None:
        r['families'][act]['effect'][0]['value'] = G
    return r


class V1ToolPin(unittest.TestCase):
    def test_v1_tool_sha_pinned(self):
        with open(V1_TOOL, 'rb') as f:
            self.assertEqual(hashlib.sha256(f.read()).hexdigest(), QA.V1_TOOL_SHA256)
        self.assertTrue(QA.V1_TOOL_SHA256.startswith('50958d7a'))


@unittest.skipUnless(os.path.isdir(LR) and os.path.isfile(C13_RECORD) and STAGES, 'sealed V1 roots or the C13 record absent')
class AgainstV1Tool(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.v1 = v1_tool()
        with open(C13_RECORD, 'rb') as f:
            raw = f.read()
        assert hashlib.sha256(raw).hexdigest() == C13_SHA
        cls.c13 = json.loads(raw)

    def setUp(self):
        self.tmp = tempfile.mkdtemp()

    def tearDown(self):
        shutil.rmtree(self.tmp)

    def slot(self, st):
        root = os.path.join(LR, st['case'])
        _, pin, _, _, _ = v1_stage.subject_of(root, st['seq'])
        stage = os.path.join(root, 'episodes', 'P%06d' % st['seq'])
        with open(os.path.join(stage, 'plan', 'targets.json')) as f:
            f0 = next(iter(json.load(f)['episode']['faults'].values()))
        return stage, pin, f0['service'], f0['slot']

    def test_v1_values_reproduce_the_v1_tool(self):
        self.changes, self.derived_changes = [], set()
        n = 0
        for st in STAGES:
            with self.subTest(stage='%s/%d' % (st['case'], st['seq'])):
                stage, pin, svc, slot = self.slot(st)
                act = st['actuator_id']
                want = self.v1.evaluate(stage, self.c13)
                fam = self.c13['families'][act]
                G, ceil = fam['effect'][0]['value'], fam['recovery'][0]['value']
                cp = write_contract(os.path.join(self.tmp, '%s-%d' % (st['case'], st['seq'])), non_v1_copy(self.c13), act, svc, slot, G, ceil)
                got = qa(cp, stage, seal_pin=pin)
                self.assertNotEqual(got['verdict'], 'REFUSED', got.get('reason'))
                strip = lambda rs: [(r['id'], r['status'], r['values']) for r in rs if r['id'] not in DERIVED_RULES]   # details are prose
                expected, changed = v1_under_review_rules(want['rules'], stage)
                self.assertEqual(strip(got['rules']), strip(expected))
                # Q-1: without the contract's family-derived values K3 / R1 / R2 do not govern (NOT_APPLICABLE)
                g_by, e_by = {r['id']: r for r in got['rules']}, {r['id']: r for r in expected}
                self.assertEqual([r['id'] for r in got['rules']], [r['id'] for r in expected])
                for rid in DERIVED_RULES & set(g_by):
                    self.assertEqual(g_by[rid]['status'], 'NOT_APPLICABLE', rid)
                    if e_by[rid]['status'] != 'NOT_APPLICABLE':
                        self.derived_changes.add('%s/%d %s %s->NOT_APPLICABLE' % (st['case'], st['seq'], rid, e_by[rid]['status']))
                self.assertEqual(got['verdict'], verdict_of(got['rules']))
                # with derived values equal to the V1 tool's, the derived rules reproduce the V1 statuses exactly
                with open(os.path.join(stage, 'plan', 'targets.json')) as f:
                    delay = float((next(iter(json.load(f)['episode']['faults'].values())).get('params') or {}).get('delay_ms') or 0) / 1000.0
                cp1 = write_contract(os.path.join(self.tmp, '%s-%d-v1eq' % (st['case'], st['seq'])), non_v1_copy(self.c13), act, svc, slot, G, ceil,
                                     planning=v1_equivalent_planning(act, want['rules'], delay))
                got1 = qa(cp1, stage, seal_pin=pin)
                self.assertEqual([(r['id'], r['status']) for r in got1['rules']], [(r['id'], r['status']) for r in expected])
                self.assertEqual(got1['verdict'], verdict_of(expected))
                self.changes.extend('%s/%d %s' % (st['case'], st['seq'], c) for c in changed)
                self.assertEqual((got['criterion'], got['ceiling'], got['drain_s']), (want['criterion'], want['ceiling'], want['drain_s']))
                for row in got['i6_checks']:
                    probs = []
                    i6.CHECK.check(row, 'row', probs)
                    self.assertEqual(probs, [])
                n += 1
        sys.stderr.write('\nqueue admission: %d C13 F07/F08 slots reproduce the V1 tool under the review rules; rule changes: %s; '
                         'D-CONST-1 status changes: %s\n' % (n, self.changes or 'none', sorted(self.derived_changes) or 'none'))
        self.assertGreaterEqual(n, 10)
        self.assertTrue(self.derived_changes)   # stated: every judged K3 / R1 / R2 of the V1 tool is NOT_APPLICABLE here

    def test_other_values_diverge(self):
        changed = 0
        for st in STAGES:
            stage, pin, svc, slot = self.slot(st)
            act = st['actuator_id']
            want = self.v1.evaluate(stage, self.c13)
            if want['verdict'] != 'PASS':
                continue
            cp = write_contract(os.path.join(self.tmp, '%s-%d' % (st['case'], st['seq'])), non_v1_copy(self.c13, act, 10000.0), act, svc, slot,
                                10000.0, 2.5)
            got = qa(cp, stage, seal_pin=pin)
            self.assertEqual(got['verdict'], 'FAIL', got.get('reason'))
            self.assertEqual(got['criterion'], 10000.0)
            failing = {r['id'] for r in got['rules'] if r['status'] == 'FAIL'}
            self.assertTrue(failing & {'K4', 'K6', 'R3', 'R4'}, failing)
            changed += 1
        self.assertGreater(changed, 0)

    def test_n_required_from_the_contract(self):
        st = next(s for s in STAGES if s['actuator_id'] == 'F-RABBIT-CONSUMER-SLOWDOWN' and s['recorded_outcome'] == 'PASS')
        stage, pin, svc, slot = self.slot(st)
        fam = self.c13['families'][st['actuator_id']]
        cp = write_contract(self.tmp, non_v1_copy(self.c13), st['actuator_id'], svc, slot, fam['effect'][0]['value'],
                            fam['recovery'][0]['value'], n=100000)
        got = qa(cp, stage, seal_pin=pin)
        self.assertEqual(next(r for r in got['rules'] if r['id'] == 'R4')['status'], 'MISSING')

    def test_v1_record_pinned_contract_refused(self):
        st = STAGES[0]
        stage, pin, svc, slot = self.slot(st)
        with open(C13_RECORD, 'rb') as f:
            raw = f.read()
        fam = self.c13['families'][st['actuator_id']]
        cp = write_contract(self.tmp, raw, st['actuator_id'], svc, slot, fam['effect'][0]['value'], fam['recovery'][0]['value'], must_validate=False)
        got = qa(cp, stage, seal_pin=pin)
        self.assertEqual(got['verdict'], 'REFUSED')
        self.assertTrue(got['reason'].startswith('QA_V1_RECORD_GOVERNING'), got['reason'])
        self.assertEqual(got['rules'], [])

    def test_wrong_seal_refused(self):
        st = STAGES[0]
        stage, pin, svc, slot = self.slot(st)
        fam = self.c13['families'][st['actuator_id']]
        cp = write_contract(self.tmp, non_v1_copy(self.c13), st['actuator_id'], svc, slot, fam['effect'][0]['value'], fam['recovery'][0]['value'])
        got = qa(cp, stage, seal_pin='0' * 64)
        self.assertEqual(got['verdict'], 'REFUSED')
        self.assertTrue(got['reason'].startswith('QA_SEAL'))


    def consume_contract(self, d, st, effect_value):
        stage, pin, svc, slot = self.slot(st)
        act = 'F-RABBIT-CONSUMER-SLOWDOWN'
        eff = [('QA-CONSUME', 'slot_queue_consume_rate_ratio', '<=', effect_value, 'decrease', 'messages')]
        rec = [('QA-CONSUME-REC', 'slot_queue_consume_rate_ratio', '>=', 0.5, 'increase', 'messages')]
        cp = write_contract(d, v4_queue_record(self.c13, act, eff, rec), act, svc, slot, 0, 0,
                            specs=v4_specs(eff, rec, {'QA-CONSUME': effect_value / 2, 'QA-CONSUME-REC': 0.9}))
        return cp, stage, pin

    def test_f08_admitted_on_consume_rate_ratio(self):
        f08 = [s for s in STAGES if s['actuator_id'] == 'F-RABBIT-CONSUMER-SLOWDOWN' and s['recorded_outcome'] == 'PASS']
        self.assertTrue(f08)
        for st in f08:
            with self.subTest(stage='%s/%d' % (st['case'], st['seq'])):
                cp, stage, pin = self.consume_contract(os.path.join(self.tmp, st['case']), st, 0.8)
                got = qa(cp, stage, seal_pin=pin)
                by = {r['id']: r for r in got['rules']}
                self.assertEqual(got['verdict'], 'PASS', (got.get('reason'), by['R1']['detail']))
                self.assertEqual((by['R1']['status'], by['R2']['status']), ('NOT_APPLICABLE', 'NOT_APPLICABLE'))   # Q-1: no derived values
                self.assertEqual({k: by[k]['status'] for k in ('R3', 'R4', 'R5')}, {'R3': 'NOT_APPLICABLE', 'R4': 'NOT_APPLICABLE', 'R5': 'NOT_APPLICABLE'})
                self.assertEqual((by['QE:QA-CONSUME']['status'], by['QR:QA-CONSUME-REC']['status']), ('PASS', 'PASS'))
                self.assertLess(by['QE:QA-CONSUME']['values']['value'], 0.8)
                self.assertFalse([r for r in got['i6_checks'] if r['id'].startswith('QA:R4')])   # NOT_APPLICABLE rules are not I6 rows
                cp2, _, _ = self.consume_contract(os.path.join(self.tmp, st['case'] + '-strict'), st, 0.5)
                self.assertEqual(qa(cp2, stage, seal_pin=pin)['verdict'], 'FAIL')   # the contract's value decides


class Capacity(unittest.TestCase):
    """M-5: R2's capacity is consumer_concurrency x replicas from the contract (or I1), never a single-consumer assumption."""

    @classmethod
    def setUpClass(cls):
        if not (os.path.isdir(LR) and os.path.isfile(C13_RECORD) and STAGES):
            raise unittest.SkipTest('sealed V1 roots or the C13 record absent')
        with open(C13_RECORD) as f:
            cls.c13 = json.load(f)
        cls.st = next(s for s in STAGES if s['actuator_id'] == 'F-RABBIT-CONSUMER-SLOWDOWN' and s['recorded_outcome'] == 'PASS')

    def run_with(self, planning):
        st = self.st
        root = os.path.join(LR, st['case'])
        _, pin, _, _, _ = v1_stage.subject_of(root, st['seq'])
        stage = os.path.join(root, 'episodes', 'P%06d' % st['seq'])
        with open(os.path.join(stage, 'plan', 'targets.json')) as f:
            f0 = next(iter(json.load(f)['episode']['faults'].values()))
        fam = self.c13['families'][st['actuator_id']]
        d = tempfile.mkdtemp()
        cp = write_contract(d, non_v1_copy(self.c13), st['actuator_id'], f0['service'], f0['slot'], fam['effect'][0]['value'],
                            fam['recovery'][0]['value'], planning=planning)
        got = qa(cp, stage, seal_pin=pin)
        return got, {r['id']: r for r in got['rules']}

    def test_absent_capacity_is_missing_never_fail(self):
        got, by = self.run_with({'measures': {'F08-M-CONSUME-RATIO': F08_C_LIKE}})
        self.assertEqual(by['R2']['status'], 'MISSING')
        self.assertEqual(got['verdict'], 'MISSING')
        self.assertIsNone(got['sources']['capacity'])

    def test_capacity_from_planning_with_provenance(self):
        m = {'F08-M-CONSUME-RATIO': F08_C_LIKE}
        got, by = self.run_with({'consumer_concurrency': {'value': 4, 'provenance': 'MEASURED'}, 'replicas': {'value': 2, 'provenance': 'DECLARED'},
                                 'measures': m})
        self.assertEqual(got['parameters']['capacity'], 8)
        self.assertIn('consumer_concurrency 4 x replicas 2', got['sources']['capacity'])
        one = self.run_with(dict(ONE_CONSUMER, measures=m))[1]['R2']['values']['capacity_per_s']
        self.assertAlmostEqual(by['R2']['values']['capacity_per_s'], 8 * one, places=9)


class FamilyDerived(unittest.TestCase):
    """Review delta-3 MAJOR Q-1: K3 / R1 / R2 on C-F07 / C-F08's family-derived values read from the contract (members planning
    measures), bound both ways; without them the rules do not govern (NOT_APPLICABLE, named)."""

    def f07(self, **kw):
        return {'planning': dict(ONE_CONSUMER, measures={'F07-E4-PAUSE-HELD': dict(F07_LIMIT_17, **kw)})}

    def f08(self, **kw):
        return {'planning': dict(ONE_CONSUMER, measures={'F08-M-CONSUME-RATIO': dict(F08_C_LIKE, **kw)})}

    def test_poisson_upper_is_c_f07s(self):
        self.assertEqual(QA.poisson_upper(0.0, 0.95), 0)
        self.assertEqual(QA.poisson_upper(2.0, 0.95), 5)   # P(X <= 4) = 0.947, P(X <= 5) = 0.983
        self.assertEqual(QA.poisson_upper(10.0, 0.95), 15)
        for mean in (0.3, 4.0, 37.5, 250.0):
            k = QA.poisson_upper(mean, 0.975)
            self.assertGreaterEqual(QA.v4.poisson_cdf(k, mean), 0.975 - 1e-12)
            self.assertLess(QA.v4.poisson_cdf(k - 1, mean), 0.975)

    def test_never_paused_consumer_is_not_a_pass(self):
        """The reviewer's d7_k3 case: log end 50 rec/s, handler 0.2 s, a consumer still draining at 4 rec/s over a 60 s pause
        advances 240 records. The removed F #5 allowance was 2 + Poisson_0.95(50 x 5 s) = 278 (PASS); C-F07's limit is
        2 + Poisson_0.95(lambda_hi 50 x h_hi 0.2) = 17 (FAIL)."""
        old = 2 + QA.poisson_upper(50 * 5.0, 0.95)
        dv, _ = QA.family_derived(self.f07(lambda_hi=50.0, handler_hi_s=0.2, alpha=0.05), 'F-KAFKA-CONSUMER-SLOWDOWN')
        self.assertEqual((old, dv['limit_records']), (278, 17))
        st, why, kv = QA.k3_rule(240.0, 3000.0, dv, 'contract')
        self.assertEqual(st, 'FAIL')
        self.assertEqual(kv['limit_records'], 17.0)
        self.assertEqual(QA.k3_rule(17.0, 3000.0, dv, 'contract')[0], 'PASS')
        self.assertEqual(QA.k3_rule(240.0, 3000.0, None, 'QA_NO_DERIVED_VALUES: x')[0], 'NOT_APPLICABLE')

    def test_f07_binding(self):
        ok, why = QA.family_derived(self.f07(poll_batch_records=1, lambda_hi=50.0, handler_hi_s=0.2, alpha=0.05), 'F-KAFKA-CONSUMER-SLOWDOWN')
        self.assertEqual((ok['limit_records'], ok['pause_inflight_records'], ok['pause_inflight_poisson_bound']), (17, 2, 15))
        self.assertIn('recomputed', why)
        none, why = QA.family_derived({'planning': ONE_CONSUMER}, 'F-KAFKA-CONSUMER-SLOWDOWN')
        self.assertIsNone(none)
        self.assertTrue(why.startswith('QA_NO_DERIVED_VALUES'), why)
        for kw, text in (({'limit_records': 18}, 'QA_DERIVED_MISMATCH: limit_records 18'),
                         ({'limit_records': None}, 'QA_DERIVED_INCOMPLETE'),
                         ({'poll_batch_records': 2}, 'QA_DERIVED_MISMATCH: pause_inflight_records 2'),
                         ({'lambda_hi': 50.0, 'handler_hi_s': 0.2, 'alpha': 0.01}, 'QA_DERIVED_MISMATCH: pause_inflight_poisson_bound 15'),
                         ({'lambda_hi': 50.0}, 'QA_DERIVED_INCOMPLETE'),   # an input without its partners
                         ({'limit_records': 17.5}, 'is not an integer'),
                         ({'pause_inflight_records': 'two'}, 'is not a number')):
            with self.subTest(kw=kw):
                with self.assertRaises(QA.Refused) as cm:
                    QA.family_derived(self.f07(**kw), 'F-KAFKA-CONSUMER-SLOWDOWN')
                self.assertIn(text, str(cm.exception))

    def test_f08_binding(self):
        ok, why = QA.family_derived(self.f08(), 'F-RABBIT-CONSUMER-SLOWDOWN')
        self.assertAlmostEqual(ok['r1_handler_delta_min_s'], F08_C_LIKE['r1_handler_delta_min_s'], places=15)
        self.assertIn('r1_handler_delta_min_s recomputed', why)
        self.assertIn('r2_capacity_slack recomputed', why)
        for kw, text in (({'r1_handler_delta_min_s': F08_C_LIKE['r1_handler_delta_min_s'] * (1 + 1e-8)}, 'r1_handler_delta_min_s'),
                         ({'r2_capacity_slack': F08_C_LIKE['r2_capacity_slack'] * (1 + 1e-8)}, 'r2_capacity_slack'),
                         ({'handler_hi_s': None}, 'QA_DERIVED_INCOMPLETE'),
                         ({'r1_alpha': None}, 'QA_DERIVED_INCOMPLETE'),
                         ({'delay_resolution_s': 0.0}, 'QA_DERIVED_MISMATCH')):
            with self.subTest(kw=kw):
                with self.assertRaises(QA.Refused) as cm:
                    QA.family_derived(self.f08(**kw), 'F-RABBIT-CONSUMER-SLOWDOWN')
                self.assertIn(text, str(cm.exception))
        ok, _ = QA.family_derived(self.f08(r1_handler_delta_min_s=F08_C_LIKE['r1_handler_delta_min_s'] * (1 + 1e-10)), 'F-RABBIT-CONSUMER-SLOWDOWN')
        self.assertTrue(ok)   # within 1e-9 relative
        bad = {'planning': dict(ONE_CONSUMER, delay_resolution_s=0.002, measures={'F08-M-CONSUME-RATIO': F08_C_LIKE})}
        with self.assertRaises(QA.Refused):
            QA.family_derived(bad, 'F-RABBIT-CONSUMER-SLOWDOWN')   # the planning-level D-CONST-2 value disagrees

    def slot_run(self, actuator, planning):
        t = AgainstV1Tool('test_n_required_from_the_contract')
        AgainstV1Tool.setUpClass()
        st = next(s for s in STAGES if s['actuator_id'] == actuator and s['recorded_outcome'] == 'PASS')
        stage, pin, svc, slot = t.slot(st)
        fam = t.c13['families'][st['actuator_id']]
        d = tempfile.mkdtemp()
        cp = write_contract(d, non_v1_copy(t.c13), st['actuator_id'], svc, slot, fam['effect'][0]['value'], fam['recovery'][0]['value'],
                            planning=planning)
        got = qa(cp, stage, seal_pin=pin)
        shutil.rmtree(d)
        return got, {r['id']: r for r in got.get('rules') or []}

    def test_end_to_end(self):
        if not (os.path.isdir(LR) and os.path.isfile(C13_RECORD)):
            self.skipTest('sealed V1 roots absent')
        got, by = self.slot_run('F-KAFKA-CONSUMER-SLOWDOWN', self.f07()['planning'])
        self.assertEqual(by['K3']['status'], 'PASS', by['K3']['detail'])   # the sealed pause held: advance <= 17
        self.assertLessEqual(by['K3']['values']['position_advance'], 17)
        got, by = self.slot_run('F-KAFKA-CONSUMER-SLOWDOWN', self.f07(limit_records=0, pause_inflight_records=0, pause_inflight_poisson_bound=0)['planning'])
        self.assertEqual(by['K3']['status'], 'PASS' if by['K3']['values']['position_advance'] <= 0 else 'FAIL')
        got, by = self.slot_run('F-KAFKA-CONSUMER-SLOWDOWN', self.f07(limit_records=18)['planning'])
        self.assertEqual(got['verdict'], 'REFUSED')
        self.assertTrue(got['reason'].startswith('QA_DERIVED_MISMATCH'), got['reason'])
        got, by = self.slot_run('F-RABBIT-CONSUMER-SLOWDOWN', self.f08()['planning'])
        r1, r2 = by['R1']['values'], by['R2']['values']
        self.assertEqual(r1['r1_handler_delta_min_s'], F08_C_LIKE['r1_handler_delta_min_s'])
        self.assertEqual(by['R1']['status'], 'PASS' if r1['handler_s'] - r1['baseline_handler_s'] >= r1['r1_handler_delta_min_s'] else 'FAIL')
        self.assertEqual(by['R2']['status'], 'PASS' if r2['consumed_per_s'] <= r2['r2_capacity_slack'] * r2['capacity_per_s'] else 'FAIL')
        got, by = self.slot_run('F-RABBIT-CONSUMER-SLOWDOWN', self.f08(delay_ms=900, r1_handler_delta_min_s=0.9 - QA.v4._z(0.95) * 0.0002 - 0.001,
                                                                       r2_capacity_slack=1 + QA.v4._z(0.95) * math.sqrt(1.2 / (0.9 * 100.0)) + (0.03 + 0.9) / 100.0)['planning'])
        self.assertEqual(by['R1']['status'], 'MISSING')
        self.assertTrue(by['R1']['detail'].startswith('QA_DELAY_NOT_THE_CONTRACT'), by['R1']['detail'])

    def test_without_derived_values_k3_r1_r2_do_not_govern(self):
        if not (os.path.isdir(LR) and os.path.isfile(C13_RECORD)):
            self.skipTest('sealed V1 roots absent')
        for act, rules in (('F-KAFKA-CONSUMER-SLOWDOWN', ('K3',)), ('F-RABBIT-CONSUMER-SLOWDOWN', ('R1', 'R2'))):
            got, by = self.slot_run(act, ONE_CONSUMER)
            for rid in rules:
                self.assertEqual(by[rid]['status'], 'NOT_APPLICABLE', by[rid])
                self.assertTrue(by[rid]['detail'].startswith('QA_NO_DERIVED_VALUES'), by[rid]['detail'])
            self.assertFalse([r for r in got['i6_checks'] if r['id'].split(':')[-1] in rules])   # never counted
        self.assertEqual(QA.MECHANISM, {'lag_agree_fraction': 0.9})   # #8 kept, V1-origin; no F formula left


class ExecutorReplicas(unittest.TestCase):
    """REVIEW-GEN-F-DELTA-7ab50ff N-4: the I1 fallback uses the replicas the I5 executor config deploys (world_overrides.replicas)."""

    def setUp(self):
        from v2 import common
        from v2.iface import contract as i4, executor as i5, world as i1
        self.tmp = tempfile.mkdtemp()
        self.wp = i1.example_profile()
        self.wp_path = os.path.join(self.tmp, 'world-profile.json')
        with open(self.wp_path, 'w') as f:
            json.dump(self.wp, f)
        ec = i5.example(i4.example_scientific_sha256())
        self.plain = self.write_ec('plain', ec)
        body = {k: v for k, v in ec.items() if k != 'content_sha256'}
        body['world_overrides'] = dict(body['world_overrides'], replicas=[{'service': 'svc-worker', 'replicas': 3}])
        body['world_overrides_sha256'] = common.sha256_obj(body['world_overrides'])
        self.over = self.write_ec('over', common.stamp(body))
        self.assertEqual(i5.validate(json.load(open(self.over))), [])

    def tearDown(self):
        shutil.rmtree(self.tmp)

    def write_ec(self, name, ec):
        p = os.path.join(self.tmp, name + '.json')
        with open(p, 'w') as f:
            json.dump(ec, f)
        return p

    def cap(self, ec_path):
        ref = json.load(open(ec_path))['content_sha256'] if ec_path else None
        return QA.world_profile_capacity(self.wp_path, self.wp['content_sha256'], 'svc-worker', 'orders-q', ec_path, ref)

    def test_override_used(self):
        c, prov = self.cap(self.over)
        self.assertEqual(c, 1 * 3)
        self.assertIn('world_overrides.replicas[svc-worker] = 3', prov)

    def test_no_override_uses_the_i1_value(self):
        c, prov = self.cap(self.plain)
        self.assertEqual(c, 1 * 1)
        self.assertIn('no world_overrides.replicas for svc-worker', prov)

    def test_without_the_executor_config_refused(self):
        c, prov = self.cap(None)
        self.assertIsNone(c)
        self.assertTrue(prov.startswith('QA_REPLICAS_OVERRIDDEN'), prov)

    def planned(self, ec_path, replicas):
        p = {'capacity': 4 * replicas, 'planning_replicas': replicas, 'service': 'svc-worker',
             'executor_ref': json.load(open(ec_path))['content_sha256'], 'capacity_source': 'contract members planning'}
        return QA.capacity_override_check(p, ec_path)

    def test_planning_replicas_cross_checked_against_the_override(self):
        """Review delta-2 NIT: planning replicas that differ from the executor config's override -> no capacity (R2 MISSING)."""
        c, prov = self.planned(self.over, 2)
        self.assertIsNone(c)
        self.assertTrue(prov.startswith('QA_REPLICAS_MISMATCH: contract members planning replicas 2'), prov)
        self.assertEqual(self.planned(self.over, 3)[0], 12)
        c, prov = self.planned(self.plain, 2)
        self.assertEqual(c, 8)
        self.assertIn('no world_overrides.replicas for svc-worker', prov)

    def test_unbound_executor_config_refused(self):
        with self.assertRaises(QA.Refused):
            QA.world_profile_capacity(self.wp_path, self.wp['content_sha256'], 'svc-worker', 'orders-q', self.over, '0' * 64)


class CLI(unittest.TestCase):
    """run_evaluator.py queue-admission: stable arguments and exit codes (fo_case maps REFUSED / MISSING / error to HALT)."""
    RUN = os.path.join(os.path.dirname(HERE), 'run_evaluator.py')

    def call(self, *args):
        import subprocess
        return subprocess.run([sys.executable, '-I', '-B', self.RUN, 'queue-admission'] + list(args), capture_output=True, text=True)

    def test_exit_codes_pinned(self):
        self.assertEqual(QA.EXIT, {'PASS': 0, 'FAIL': 1, 'MISSING': 2, 'REFUSED': 3})

    def test_usage_error_is_4_not_an_evaluation_code(self):
        self.assertEqual(self.call('--contract', 'x.json').returncode, 4)   # --stage missing
        self.assertEqual(self.call('--contract', 'x', '--stage', 'y', '--bogus').returncode, 4)
        self.assertEqual(self.call('--help').returncode, 0)

    def test_refused_is_3(self):
        fx = os.path.join(HERE, 'fixtures', 'synthetic', 'pass')
        r = self.call('--contract', os.path.join(fx, 'contract.json'), '--stage', os.path.join(fx, 'stage'),
                      '--seal-pin', '0' * 64, '--tolerances', os.path.join(fx, 'tolerances.json'))
        self.assertEqual(r.returncode, 3)
        self.assertEqual(json.loads(r.stdout)['verdict'], 'REFUSED')

    @unittest.skipUnless(os.path.isdir(LR) and os.path.isfile(C13_RECORD) and STAGES, 'sealed V1 roots or the C13 record absent')
    def test_pass_fail_missing_on_a_sealed_slot(self):
        with open(C13_RECORD) as f:
            c13 = json.load(f)
        st = next(s for s in STAGES if s['actuator_id'] == 'F-RABBIT-CONSUMER-SLOWDOWN' and s['recorded_outcome'] == 'PASS')
        root = os.path.join(LR, st['case'])
        _, pin, _, _, _ = v1_stage.subject_of(root, st['seq'])
        stage = os.path.join(root, 'episodes', 'P%06d' % st['seq'])
        with open(os.path.join(stage, 'plan', 'targets.json')) as f:
            f0 = next(iter(json.load(f)['episode']['faults'].values()))
        fam = c13['families'][st['actuator_id']]
        G, ceil = fam['effect'][0]['value'], fam['recovery'][0]['value']
        with tempfile.TemporaryDirectory() as tmp:
            for name, rec, g, n, want in (('pass', non_v1_copy(c13), G, 1, 0), ('fail', non_v1_copy(c13, st['actuator_id'], 10000.0), 10000.0, 1, 1),
                                          ('missing', non_v1_copy(c13), G, 100000, 2)):
                cp = write_contract(os.path.join(tmp, name), rec, st['actuator_id'], f0['service'], f0['slot'], g, ceil, n=n)
                r = self.call('--contract', cp, '--stage', stage, '--seal-pin', pin, '--tolerances', os.path.join(tmp, name, 'tolerances.json'))
                self.assertEqual(r.returncode, want, (name, r.stdout[-400:], r.stderr[-400:]))


class Refusals(unittest.TestCase):
    """Refused before any evidence is read (no V1 root needed)."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        with open(os.path.join(HERE, 'fixtures', 'synthetic', 'pass', 'tolerances.json')) as f:
            r = json.load(f)
        r['families'] = {'F-RABBIT-CONSUMER-SLOWDOWN': {
            'effect_window': {'from': 'applied', 'start_offset_seconds': 15, 'to': 'cleared', 'end_offset_seconds': 0},
            'effect': [{'metric': 'slot_queue_depth_growth', 'op': '>=', 'value': 29}],
            'recovery': [{'metric': 'slot_queue_depth_growth', 'op': '<=', 'value': 2.5}]}}
        self.rec = r
        self.stage = os.path.join(HERE, 'fixtures', 'synthetic', 'pass', 'stage')

    def tearDown(self):
        shutil.rmtree(self.tmp)

    def test_no_queue_recovery_check_refused(self):
        cp = write_contract(self.tmp, self.rec, 'F-RABBIT-CONSUMER-SLOWDOWN', 'svc-009', 'q0', 29, 2.5, recovery=False)
        got = qa(cp, self.stage)
        self.assertEqual((got['verdict'], got['reason'].split(':')[0]), ('REFUSED', 'QA_NO_RECOVERY_CRITERION'))

    def test_no_queue_effect_check_refused(self):
        r = v4_queue_record(self.rec, 'F-RABBIT-CONSUMER-SLOWDOWN', [('QA-ERR', 'target_non2xx_ratio_delta', '>=', 0.1, 'increase', 'requests')],
                            [('QA-CONSUME-REC', 'slot_queue_consume_rate_ratio', '>=', 0.5, 'increase', 'messages')])
        cp = write_contract(self.tmp, r, 'F-RABBIT-CONSUMER-SLOWDOWN', 'svc-009', 'q0', 0, 0,
                            specs=v4_specs([('QA-ERR', 'target_non2xx_ratio_delta', '>=', 0.1, 'increase', 'requests')],
                                           [('QA-CONSUME-REC', 'slot_queue_consume_rate_ratio', '>=', 0.5, 'increase', 'messages')],
                                           {'QA-ERR': 0.2, 'QA-CONSUME-REC': 0.9}))
        got = qa(cp, self.stage)
        self.assertEqual((got['verdict'], got['reason'].split(':')[0]), ('REFUSED', 'QA_NO_EFFECT_CRITERION'), got.get('reason'))

    def test_contract_value_not_in_record_refused(self):
        cp = write_contract(self.tmp, self.rec, 'F-RABBIT-CONSUMER-SLOWDOWN', 'svc-009', 'q0', 30, 2.5)
        got = qa(cp, self.stage)
        self.assertEqual(got['verdict'], 'REFUSED')
        self.assertIn('CONTRACT_RECORD_MISMATCH', got['reason'])

    def test_no_drain_window_refused(self):
        r = copy.deepcopy(self.rec)
        r['schema'], r['contract'], r['recovery_observation'] = 'arena.d9.q01-tolerances.v1', 'arena.d9.q01.v1', None
        cp = write_contract(self.tmp, r, 'F-RABBIT-CONSUMER-SLOWDOWN', 'svc-009', 'q0', 29, 2.5)
        got = qa(cp, self.stage)
        self.assertEqual((got['verdict'], got['reason'].split(':')[0]), ('REFUSED', 'QA_NO_DRAIN_WINDOW'))

    def test_stage_not_the_contract_refused(self):
        cp = write_contract(self.tmp, self.rec, 'F-RABBIT-CONSUMER-SLOWDOWN', 'svc-009', 'q0', 29, 2.5)
        got = qa(cp, self.stage)   # the synthetic stage has no plan/targets.json for a queue fault
        self.assertEqual(got['verdict'], 'REFUSED')

    def test_rule_metrics_are_not_mislabelled_as_i10(self):
        from v2.iface import metrics as i10
        self.assertIsNone(QA.PROVISIONAL_OF['K3'][0])   # absolute advance while paused is not the I10 kafka_position_advance
        self.assertEqual(QA.PROVISIONAL_OF['K6'][0], 'kafka_offset_lag_growth')   # I10 1.4: log_end - position, max X - max B
        for name in ('kafka_offset_lag_growth', 'kafka_position_advance', 'slot_queue_handler_mean_s'):
            self.assertIn(name, i10.CATALOGUE)
        self.assertFalse([n for n in i10.CATALOGUE if n.startswith('provisional_')])

if __name__ == '__main__':
    unittest.main()
