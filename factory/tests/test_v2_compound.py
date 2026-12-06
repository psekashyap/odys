"""Tests for the V2 compound-interaction evaluator (stdlib unittest; synthetic exports, no cluster).

  nice -n 19 python3 -I -B factory/tests/test_v2_compound.py

The repo carries no sealed DC-1 / X32 rehearsal stage with a prometheus-export (the only E4 testdata,
arena/internal/dataset/testdata/def033/sealed/E4-*.json, is a single-fault dataset manifest), so the stage adapter is exercised on
a synthetic stage written in the q01c INTERFACE.md section 3 layout.
"""
import copy
import json
import os
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from factory import common, compound, measurement  # noqa: E402

T0 = 1_800_000_000.0
STEP = 5.0
LES = ('0.1', '0.5', '1', '2.5', '+Inf')


def iso(t):
    import datetime
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%fZ')


def gen(services, err, slow, rate=20.0, end=900.0, edges=(), edge_err=lambda t, s, c: 0.0, gap=None, noise=True):
    """Deterministic counters on a 5 s grid over [T0, T0 + end]. err/slow(t, svc) -> fraction for the step ending at t
    (t relative to T0). edges = [(service, call_slot)]."""
    ser = {}

    def add(metric, labels, t, inc):
        key = (metric, tuple(sorted(labels.items())))
        s = ser.setdefault(key, {'metric': dict(labels, __name__=metric), 'values': [], 'c': 0.0})
        s['c'] += inc
        s['values'].append([t, str(s['c'])])

    n = int(rate * STEP)
    i = 0
    t = 0.0
    while t <= end + 1e-9:
        at = T0 + t
        skip = gap and gap[0] <= t <= gap[1]
        mid = t - STEP / 2
        for svc in services:
            e = err(mid, svc)
            if noise and i % 2 and e == 0:
                e = 0.01
            bad = int(round(e * n))
            sl = int(round(slow(mid, svc) * n))
            if not skip:
                add('http_requests_total', {'service': svc, 'status': '200'}, at, n - bad)
                add('http_requests_total', {'service': svc, 'status': '500'}, at, bad)
            for le in LES:
                add('http_request_duration_seconds_bucket', {'service': svc, 'le': le}, at, n - sl if le in ('0.1', '0.5', '1') else n)
        for svc, slot in edges:
            bad = int(round(edge_err(mid, svc, slot) * n))
            add('downstream_calls_total', {'service': svc, 'call_slot': slot, 'outcome': 'ok'}, at, n - bad)
            add('downstream_calls_total', {'service': svc, 'call_slot': slot, 'outcome': 'error'}, at, bad)
            add('downstream_attempts_total', {'service': svc, 'call_slot': slot, 'attempt': 'first'}, at, n)
            add('downstream_attempts_total', {'service': svc, 'call_slot': slot, 'attempt': 'retry'}, at, bad)
        i += 1
        t += STEP
    out = {}
    for (metric, _), s in ser.items():
        out.setdefault(metric, {'status': 'success', 'data': {'resultType': 'matrix', 'result': []}})
        out[metric]['data']['result'].append({'metric': s['metric'], 'values': s['values']})
    return out


def within(t, a, b):
    return a <= t < b


# Independent (E3-like): a = F03 on svc-a [180, 420), b = F02 on svc-b [300, 540); baseline [0, 120].
A0, A1, B0, B1 = 180.0, 420.0, 300.0, 540.0


def spec_ind(b_delay=120):
    st = lambda sid, fam, svc, start: {'step_id': sid, 'family': fam, 'target': {'selector': {'name': svc}}, 'params': {},
                                       'start': start, 'duration_s': 240, 'cleanup': {'mandatory': True}}
    return {'relationship': 'independent',
            'steps': [st('a', 'F03', 'svc-a', {'at_s': 0}),
                      st('b', 'F02', 'svc-b', {'after': {'step': 'a', 'edge': 'start', 'delay_s': b_delay}})]}


def contract(**kw):
    c = {'schema': compound.CONTRACT_SCHEMA, 'id': 'test-contract', 'timing': {'tolerance_s': 2.0},
         'remediation': {'mode': False}, 'front_door_match': {'service': 'fd'}}
    c.update(kw)
    return c


def faults(a=(A0, A1), b=(B0, B1), rem=None):
    rem = rem or {}
    return [{'step_id': 'a', 'fault_id': 'F-ERROR-RATE', 'family': 'F03', 'target': {'service': 'svc-a'},
             'applied_at': None if a[0] is None else T0 + a[0], 'cleared_at': T0 + a[1], 'remediation': rem.get('a'),
             'recovery': {'criterion': 'RECOVERED', 'start': iso(T0 + a[1]), 'end': iso(T0 + a[1] + 60)}},
            {'step_id': 'b', 'fault_id': 'F-SERVICE-LATENCY', 'family': 'F02', 'target': {'service': 'svc-b'},
             'applied_at': T0 + b[0], 'cleared_at': T0 + b[1], 'remediation': rem.get('b'),
             'recovery': {'criterion': 'RECOVERED', 'start': iso(T0 + b[1]), 'end': iso(T0 + b[1] + 60)}}]


def ind_export(boost=0.0, b_slow=0.8, a_err=0.2, rate=20.0, **kw):
    def err(t, svc):
        if svc == 'svc-a' and within(t, A0, A1):
            return a_err + (boost if within(t, B0, A1) else 0.0)
        return 0.0

    def slow(t, svc):
        return b_slow if svc == 'svc-b' and within(t, B0, B1) else 0.0
    return gen(('fd', 'svc-a', 'svc-b'), err, slow, rate=rate, **kw)


def run_ind(export=None, mf=None, c=None, tl=None, **kw):
    return compound.evaluate(export if export is not None else ind_export(), mf or faults(),
                             tl or compound.timeline_for(spec_ind()), [[T0, T0 + 120]], c or contract(), **kw)


class TestCIRule(unittest.TestCase):
    def mk(self, k, n):
        return measurement.m(k / n, n=n, ci=measurement.wilson(k, n))

    def test_overlapping_cis_do_not_count(self):
        d = compound.ci_disjoint(self.mk(15, 100), self.mk(10, 100))
        self.assertFalse(d['disjoint'])
        self.assertEqual(d['direction'], 'OVERLAPPING')
        self.assertAlmostEqual(d['delta'], 0.05)

    def test_disjoint_cis_count_with_direction(self):
        self.assertEqual(compound.ci_disjoint(self.mk(1500, 10000), self.mk(1000, 10000))['direction'], 'ABOVE')
        self.assertEqual(compound.ci_disjoint(self.mk(1000, 10000), self.mk(1500, 10000))['direction'], 'BELOW')

    def test_missing_is_not_a_comparison(self):
        self.assertIsNone(compound.ci_disjoint(measurement.m(None, 'MISSING'), self.mk(1, 10)))
        self.assertIsNone(compound.ci_disjoint(measurement.m(0.3, n=None), self.mk(1, 10)))  # no CI (e.g. a quantile)

    def test_same_effect_low_traffic_not_interacting(self):
        lo = run_ind(ind_export(boost=0.1, rate=2.0))
        hi = run_ind(ind_export(boost=0.1, rate=20.0))
        self.assertEqual(lo['classification'], 'BOTH_INJECTED_NO_MEASURABLE_INTERACTION', lo['reasons'])
        self.assertEqual(hi['classification'], 'BOTH_INJECTED_INTERACTING', hi['reasons'])
        d = lo['combined']['system.error_ratio']['interaction']
        self.assertFalse(d['disjoint'])
        self.assertGreater(d['delta'], 0)  # the numbers are reported even when they do not count


class TestIndependent(unittest.TestCase):
    def test_interacting(self):
        r = run_ind(ind_export(boost=0.3))
        self.assertEqual(r['classification'], 'BOTH_INJECTED_INTERACTING', r['reasons'])
        self.assertTrue(common.verify_stamp(r))
        self.assertEqual(r['schema'], 'odys.factory.v2.compound-evaluation.v1')
        self.assertEqual({m['status'] for m in r['members'].values()}, {'MANIFESTED'})
        er = r['combined']['system.error_ratio']
        self.assertEqual(er['larger_alone'], 'a')
        self.assertTrue(er['interaction']['disjoint'])
        self.assertEqual(er['interaction']['direction'], 'ABOVE')
        self.assertIn('additive_reference', er)
        self.assertTrue(any(x.startswith('INTERACTION system.error_ratio') for x in r['reasons']))
        self.assertEqual(r['timing']['status'], 'PASS')
        self.assertEqual(r['windows']['overlap'], [[T0 + B0, T0 + A1]])
        self.assertTrue(r['recovery']['captured'])
        self.assertEqual(r['evaluator_acceptance']['status'], 'ACCEPTED')
        self.assertNotIn('score', json.dumps(r).lower())

    def test_no_measurable_interaction(self):
        r = run_ind()
        self.assertEqual(r['classification'], 'BOTH_INJECTED_NO_MEASURABLE_INTERACTION', r['reasons'])
        self.assertIn('NO_MEASURABLE_INTERACTION: no CI signal has OVERLAP disjoint from the larger member-ALONE value', r['reasons'])
        for k in ('system.error_ratio', 'system.slow_fraction', 'front_door.error_ratio'):
            self.assertFalse(r['combined'][k]['interaction']['disjoint'], k)
        q = r['combined']['system.latency_quantile']['overlap']
        self.assertEqual((q['status'], q['quantile'], q['ci95']), ('MEASURED', 0.99, None))  # reported, never decides

    def test_additive_effects_are_not_interaction(self):
        # Integration-lead rule: both members raise the shared system error ratio, the overlap equals the SUM of their
        # excesses (overlap > larger-alone, CIs disjoint) - that is additivity, not interaction.
        def err(t, svc):
            if svc == 'svc-a' and within(t, A0, A1):
                return 0.2
            if svc == 'svc-b' and within(t, B0, B1):
                return 0.2
            return 0.0
        r = run_ind(gen(('fd', 'svc-a', 'svc-b'), err, lambda t, s: 0.8 if s == 'svc-b' and within(t, B0, B1) else 0.0, rate=40.0))
        er = r['combined']['system.error_ratio']
        self.assertTrue(er['interaction']['disjoint'])          # the larger-alone rule alone would have fired
        self.assertFalse(er['additive_test']['departs'], er['additive_test'])
        self.assertNotEqual(r['classification'], 'BOTH_INJECTED_INTERACTING', r['reasons'])

    def test_only_one_manifested(self):
        r = run_ind(ind_export(b_slow=0.0))
        self.assertEqual(r['classification'], 'ONLY_ONE_MANIFESTED', r['reasons'])
        self.assertEqual(r['only_manifested'], 'a')
        self.assertEqual(r['members']['b']['status'], 'NOT_MANIFESTED')
        r = run_ind(ind_export(a_err=0.0))
        self.assertEqual((r['classification'], r['only_manifested']), ('ONLY_ONE_MANIFESTED', 'b'))

    def test_none_manifested_inadmissible(self):
        r = run_ind(ind_export(a_err=0.0, b_slow=0.0))
        self.assertEqual(r['classification'], 'INADMISSIBLE')
        self.assertTrue(any('no member manifested' in x for x in r['reasons']))


class TestInvalidTelemetry(unittest.TestCase):
    def test_scrape_gap(self):
        r = run_ind(ind_export(boost=0.3, gap=(350, 400)))
        self.assertEqual(r['classification'], 'INVALID_TELEMETRY', r['reasons'])
        self.assertEqual(r['telemetry']['metrics']['http_requests_total']['status'], 'INVALID')

    def test_metric_absent(self):
        ex = ind_export()
        del ex['http_request_duration_seconds_bucket']
        r = run_ind(ex)
        self.assertEqual(r['classification'], 'INVALID_TELEMETRY')
        self.assertTrue(any('http_request_duration_seconds_bucket: absent' in x for x in r['reasons']))

    def test_missing_target_kept_distinct(self):
        mf = faults()
        mf[1]['target'] = {'service': 'svc-zzz'}  # no traffic recorded for this target
        r = run_ind(mf=mf)
        self.assertEqual(r['classification'], 'INVALID_TELEMETRY')
        self.assertEqual(r['members']['b']['status'], 'MISSING')
        self.assertEqual(r['members']['a']['status'], 'MANIFESTED')

    def test_short_export(self):
        r = run_ind(ind_export(end=500))
        self.assertEqual(r['classification'], 'INVALID_TELEMETRY')

    def test_external_inconclusive(self):
        r = run_ind(ind_export(boost=0.3), external_verdict={'evaluator': 'q01c', 'outcome': 'INCONCLUSIVE'})
        self.assertEqual(r['classification'], 'INVALID_TELEMETRY')


class TestInadmissible(unittest.TestCase):
    def test_late_start(self):
        r = run_ind(mf=faults(b=(B0 + 60, B1)))
        self.assertEqual(r['classification'], 'INADMISSIBLE')
        self.assertTrue(any(x.startswith('INADMISSIBLE: TIMING-START-b') for x in r['reasons']), r['reasons'])
        self.assertEqual(r['timing']['status'], 'FAIL')

    def test_within_tolerance_ok(self):
        r = run_ind(ind_export(boost=0.3), mf=faults(b=(B0 + 1.5, B1)))
        self.assertEqual(r['timing']['status'], 'PASS', r['timing'])

    def test_overrun_and_unapplied(self):
        r = run_ind(mf=faults(a=(A0, A1 + 30)))
        self.assertTrue(any('TIMING-CLEAR-a' in x for x in r['reasons']))
        r = run_ind(mf=faults(a=(None, A1)))
        self.assertEqual(r['classification'], 'INADMISSIBLE')
        self.assertTrue(any('never applied' in x for x in r['reasons']))

    def test_causal_after_cause_cleared(self):
        tl = compound.timeline_for(dict(spec_ind(), relationship='causal_chain'))
        c = contract(propagation={'edges': [{'name': 'x', 'match': {'service': 'svc-a', 'call_slot': 'c0'}}]})
        r = run_ind(mf=faults(b=(A1 + 10, B1)), tl=tl, c=c)
        self.assertEqual(r['classification'], 'INADMISSIBLE')
        self.assertTrue(any('TIMING-CAUSAL' in x for x in r['reasons']))

    def test_remediation_capture(self):
        c = contract(remediation={'mode': True})
        r = run_ind(ind_export(boost=0.3), c=c)
        self.assertEqual(r['classification'], 'INADMISSIBLE')
        self.assertTrue(any('no remediation record' in x for x in r['reasons']))
        fr = lambda a: {'fault_id': 'x', 'decision': {'action': a, 'execute': a == 'restart_workload', 'reason': 'EFFECT_OBSERVED'},
                        'outcome': 'SUCCEEDED' if a == 'restart_workload' else 'NO_ACTION',
                        'events': [{'name': 'REMEDIATION_STARTED'}, {'name': 'REMEDIATION_FINISHED'}]}
        r = run_ind(ind_export(boost=0.3), c=c, mf=faults(rem={'a': fr('restart_workload'), 'b': fr('restart_workload')}))
        self.assertEqual(r['classification'], 'BOTH_INJECTED_INTERACTING', r['reasons'])
        self.assertEqual(r['remediation']['members']['a']['events'], ['REMEDIATION_STARTED', 'REMEDIATION_FINISHED'])
        r = run_ind(ind_export(boost=0.3), mf=faults(rem={'a': fr('restart_workload')}))  # mode false + executed action
        self.assertEqual(r['classification'], 'INADMISSIBLE')

    def test_malformed_inputs(self):
        for c in (contract(timing={}), contract(remediation={}), {'id': 'x'}):
            self.assertEqual(run_ind(c=c)['classification'], 'INADMISSIBLE')
        self.assertEqual(run_ind(mf=faults()[:1])['classification'], 'INADMISSIBLE')
        tl = compound.timeline_for(dict(spec_ind(), relationship='parallel'))
        self.assertEqual(run_ind(tl=tl)['classification'], 'INADMISSIBLE')
        r = compound.evaluate(ind_export(), faults(), compound.timeline_for(spec_ind()), [[T0, T0 + 200]], contract())
        self.assertTrue(any('baseline window' in x for x in r['reasons']))

    def test_external_reject(self):
        r = run_ind(ind_export(boost=0.3), external_verdict={'evaluator': 'q01c', 'outcome': 'REJECT'})
        self.assertEqual(r['classification'], 'INADMISSIBLE')

    def test_every_class_is_from_the_closed_set(self):
        # five two-member classes plus PARTIALLY_MANIFESTED (N >= 3 only)
        self.assertEqual(len(compound.CLASSES), 6)
        self.assertEqual(compound.CLASSES[-1], 'PARTIALLY_MANIFESTED')


# N = 3 independent through compound_spec.evaluator_timeline: a = F03 on svc-a [180, 420), b = F02 on svc-b [300, 540),
# c = F06 on svc-c [480, 720) (error ratio); baseline [0, 120].
C0, C1 = 480.0, 720.0


N3_TIMING = {'observation_window_s': 900, 'first_onset_s': A0}


def spec_n3():
    """An I7 (v2.iface.compound) spec, declared and stamped by compound_spec.declare."""
    from factory import compound_spec as cs
    fr = {'schema': common.schema('fault-requirements'), 'sha256': 'a' * 64}
    m = lambda sid, fam, svc, on: {'step_id': sid, 'family': fam, 'target': {'service': svc, 'slot': None}, 'signal': compound.DEFAULT_SIGNAL[fam],
                                   'schedule': {'at_s': int(on - A0), 'duration_s': 240, 'clear': 'by_end'}, 'fault_requirements': fr}
    world = {'source': 'n3 test', 'entry_services': ['fd'], 'slots': {'fd': {'calls': {'c0': 'svc-a', 'c1': 'svc-b', 'c2': 'svc-c'}},
                                                                     'svc-a': {}, 'svc-b': {}, 'svc-c': {}}}
    return cs.declare({'schema': cs.SCHEMA, 'spec_id': 'n3', 'relationship': 'independent',
                       'world_profile': {'schema': common.schema('world-profile', 2), 'sha256': 'b' * 64},
                       'members': [m('a', 'F03', 'svc-a', A0), m('b', 'F02', 'svc-b', B0), m('c', 'F06', 'svc-c', C0)],
                       'propagation_edges': [], 'timing': {'tolerance_s': 2}, 'remediation': {'mode': False},
                       'declared_at': '2026-11-04T10:00:00Z', 'declared_by': 'test'}, world, N3_TIMING)


def n3_export(c_err=0.2, boost=0.0, rate=20.0):
    def err(t, svc):
        if svc == 'svc-a' and within(t, A0, A1):
            return 0.2 + (boost if within(t, B0, A1) else 0.0)
        if svc == 'svc-c' and within(t, C0, C1):
            return c_err
        return 0.0
    return gen(('fd', 'svc-a', 'svc-b', 'svc-c'), err, lambda t, s: 0.8 if s == 'svc-b' and within(t, B0, B1) else 0.0, rate=rate,
               end=1000.0)


def n3_faults():
    f = faults()
    f.append({'step_id': 'c', 'fault_id': 'F-BAD-DEPLOY', 'family': 'F06', 'target': {'service': 'svc-c'},
              'applied_at': T0 + C0, 'cleared_at': T0 + C1,
              'recovery': {'criterion': 'RECOVERED', 'start': iso(T0 + C1), 'end': iso(T0 + C1 + 60)}})
    return f


class TestNMembers(unittest.TestCase):
    def run3(self, export, mf=None):
        from factory import compound_spec as cs
        tl, _ = cs.evaluator_timeline(spec_n3(), N3_TIMING)
        return compound.evaluate(export, mf or n3_faults(), tl, [[T0, T0 + 120]], contract())

    def test_n3_all_manifested(self):
        r = self.run3(n3_export(boost=0.3))
        self.assertEqual(r['members_order'], ['a', 'b', 'c'])
        self.assertEqual({m['status'] for m in r['members'].values()}, {'MANIFESTED'}, r['reasons'])
        self.assertEqual(r['timing']['status'], 'PASS', r['timing'])
        ids = {c['check'] for c in r['timing']['checks']}
        self.assertTrue({'TIMING-OVERLAP-a-b', 'TIMING-NO-OVERLAP-a-c', 'TIMING-OVERLAP-b-c', 'TIMING-ORDER-b-c'} <= ids, ids)
        self.assertEqual(r['windows']['overlap'], [[T0 + B0, T0 + A1], [T0 + C0, T0 + B1]])
        self.assertIn(r['classification'], ('BOTH_INJECTED_INTERACTING', 'BOTH_INJECTED_NO_MEASURABLE_INTERACTION'))
        self.assertEqual(r['manifested'], ['a', 'b', 'c'])
        self.assertTrue(common.verify_stamp(r))

    def test_n3_partial(self):
        r = self.run3(n3_export(c_err=0.0))
        self.assertEqual(r['classification'], 'PARTIALLY_MANIFESTED', r['reasons'])
        self.assertEqual(r['manifested'], ['a', 'b'])
        self.assertEqual(r['evaluator_acceptance']['status'], 'NOT_ACCEPTED')

    def test_n3_manifest_count_mismatch(self):
        r = self.run3(n3_export(), mf=n3_faults()[:2])
        self.assertEqual(r['classification'], 'INADMISSIBLE')
        self.assertTrue(any('N >= 2 members with one manifest entry each' in x for x in r['reasons']), r['reasons'])


# DC-1 (causal_chain) through the sealed-stage adapter. X = svc-x (A: F-SERVICE-LATENCY), Y = svc-y (B: F-POD-CRASH),
# front door svc-fd calls X on c0, X calls Y on c0. Planned A at +180 s, B at +300 s (A.start + 120 s), TTL 240 s.
X, Y, FD = 'svc-x', 'svc-y', 'svc-fd'
PROOF = {'rule': 'DOWN1_REQUIRED_SYNC_CALLEE_NO_QUEUE_CONSUMER_ACYCLIC_V2', 'caller_x': X, 'callee_y': Y, 'edge_slots': ['c0'],
         'x_callers': [{'service': FD, 'slot': 'c0'}], 'y_callers': [{'service': X, 'slot': 'c0'}], 'entry_services': [FD]}


def dc1_export(propagate=True):
    def edge_err(t, svc, slot):
        crash = within(t, 300, 330)
        if svc == X:
            return 0.6 if crash else 0.0
        return 0.6 if (svc == FD and crash and propagate) else 0.0

    def err(t, svc):
        crash = within(t, 300, 330)
        if svc in (X, FD) and crash and propagate:
            return 0.6
        return 0.0

    def slow(t, svc):
        return 0.9 if svc in (X, FD) and within(t, 180, 420) else 0.0
    return gen((FD, X, Y), err, slow, edges=[(X, 'c0'), (FD, 'c0')], edge_err=edge_err)


def write_stage(d, export, b_applied=300.0):
    eid = 'p000001--dc1-test'

    def put(rel, obj):
        p = os.path.join(d, rel)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        with open(p, 'w') as f:
            json.dump(obj, f)
    faults_ = [{'fault_id': 'F-SERVICE-LATENCY', 'applied_at': iso(T0 + 180), 'cleared_at': iso(T0 + 420),
                'effect': {'criterion': 'OBSERVED'}, 'recovery': {'criterion': 'RECOVERED', 'start': iso(T0 + 420), 'end': iso(T0 + 480)}},
               {'fault_id': 'F-POD-CRASH', 'applied_at': iso(T0 + b_applied), 'cleared_at': iso(T0 + b_applied + 25),
                'effect': {'criterion': 'OBSERVED'}, 'recovery': {'criterion': 'RECOVERED', 'start': iso(T0 + 360), 'end': iso(T0 + 440)}}]
    put('run/dataset/%s.json' % eid, {'episode_id': eid, 'scenario_shape': 'E4', 'scenario_version': 6, 'catalogue_id': 'E4',
                                      'archive_sha256': '0' * 64,
                                      'phases': {'baseline': {'start': iso(T0), 'end': iso(T0 + 120)}, 'faults': faults_}})
    for f in faults_:
        put('run/journal/%s/%s.json' % (eid, f['fault_id']), {'episode_id': eid, 'fault_id': f['fault_id'],
                                                               'applied_at': f['applied_at'], 'removed_at': f['cleared_at']})
    for name, ex in export.items():
        put('prometheus-export/%s.json' % name, ex)
    return d


TARGETS = {'F-SERVICE-LATENCY': X, 'F-POD-CRASH': Y}


class TestCausalChainStage(unittest.TestCase):
    def stage(self, **kw):
        td = tempfile.mkdtemp(prefix='v2cx-')
        self.addCleanup(lambda: __import__('shutil').rmtree(td, ignore_errors=True))
        return write_stage(td, **kw)

    def test_dc1_interacting(self):
        r = compound.evaluate_stage(self.stage(export=dc1_export()), compound.dc1_contract(PROOF), TARGETS)
        self.assertEqual(r['classification'], 'BOTH_INJECTED_INTERACTING', r['reasons'])
        self.assertTrue(common.verify_stamp(r))
        self.assertTrue(r['propagation']['observed'])
        edges = {e['name']: e for e in r['propagation']['edges']}
        self.assertTrue(edges['svc-x->svc-y']['observed'])
        self.assertTrue(edges['svc-fd.c0->svc-x']['observed'])
        self.assertEqual(edges['svc-x->svc-y']['overlap_vs_cause_alone']['direction'], 'ABOVE')
        self.assertIn('retry_fraction', edges['svc-x->svc-y'])
        self.assertTrue(r['combined']['front_door.error_ratio']['interaction']['disjoint'])
        self.assertEqual(r['members']['b']['effect_interval'], [T0 + 300, T0 + 360])
        self.assertTrue(r['proofs']['interaction_observed_where_claimed'])
        self.assertEqual(r['source']['scenario_shape'], 'E4')
        self.assertEqual(r['source']['journal_applied_skew_s'], {'F-SERVICE-LATENCY': 0.0, 'F-POD-CRASH': 0.0})

    def test_dc1_cascade_contained_no_measurable_interaction(self):
        # Y's crash fails X's calls to Y (B manifests, edge observed) but X absorbs it: nothing reaches the front door.
        r = compound.evaluate_stage(self.stage(export=dc1_export(propagate=False)), compound.dc1_contract(PROOF), TARGETS)
        self.assertEqual(r['classification'], 'BOTH_INJECTED_NO_MEASURABLE_INTERACTION', r['reasons'])
        edges = {e['name']: e for e in r['propagation']['edges']}
        self.assertTrue(edges['svc-x->svc-y']['observed'])
        self.assertFalse(edges['svc-fd.c0->svc-x']['observed'])
        self.assertEqual(r['evaluator_acceptance']['status'], 'NOT_ACCEPTED')

    def test_dc1_b_late_inadmissible(self):
        r = compound.evaluate_stage(self.stage(export=dc1_export(), b_applied=330.0), compound.dc1_contract(PROOF), TARGETS)
        self.assertEqual(r['classification'], 'INADMISSIBLE')
        self.assertTrue(any('TIMING-START-b' in x for x in r['reasons']))

    def test_causal_chain_needs_edges(self):
        c = compound.dc1_contract(PROOF)
        c['propagation'] = {'edges': []}
        r = compound.evaluate_stage(self.stage(export=dc1_export()), c, TARGETS)
        self.assertEqual(r['classification'], 'INADMISSIBLE')

    def test_stage_is_not_modified(self):
        d = self.stage(export=dc1_export())
        before = {os.path.join(a, f): common.sha256_file(os.path.join(a, f)) for a, _, fs in os.walk(d) for f in fs}
        compound.evaluate_stage(d, compound.dc1_contract(PROOF), TARGETS)
        after = {os.path.join(a, f): common.sha256_file(os.path.join(a, f)) for a, _, fs in os.walk(d) for f in fs}
        self.assertEqual(before, after)

    def test_deterministic(self):
        d = self.stage(export=dc1_export())
        a = compound.evaluate_stage(d, compound.dc1_contract(PROOF), TARGETS)
        b = compound.evaluate_stage(d, copy.deepcopy(compound.dc1_contract(PROOF)), TARGETS)
        self.assertEqual(a['content_sha256'], b['content_sha256'])


if __name__ == '__main__':
    unittest.main(verbosity=1)
