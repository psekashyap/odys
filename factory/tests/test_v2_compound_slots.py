"""COMPOUND-IC-V2: per-member slot signals of the compound evaluator - queue backlog (queue_depth, F07/F08, the registered
slot_queue_depth_growth form) and datastore latency (datastore_duration_seconds_bucket, F05/F09, the registered
slot_datastore_p95_delta_s form) - with MISSING kept distinct from NOT_MANIFESTED. Synthetic exports only."""
import copy
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from factory import compound  # noqa: E402
import test_v2_compound as base  # noqa: E402

T0, STEP = base.T0, base.STEP
A0, A1, B0, B1 = base.A0, base.A1, base.B0, base.B1
DS_LES = ('0.005', '0.01', '0.025', '0.05', '0.1', '0.25', '0.5', '1', '+Inf')


def _add(out, metric, labels, points):
    out.setdefault(metric, {'status': 'success', 'data': {'resultType': 'matrix', 'result': []}})
    out[metric]['data']['result'].append({'metric': dict(labels, __name__=metric), 'values': [[t, str(v)] for t, v in points]})


def grid(end=900.0):
    t = 0.0
    while t <= end + 1e-9:
        yield t
        t += STEP


def export(f06_err=0.25, growth=90, queue=True, consume=True, ds=False, ds_delay_bucket='0.5', end=900.0):
    """fd, svc-a (F08 consumer, queue slot q0), svc-b (F06 target, or F09 with datastore slot d0)."""
    def err(t, svc):
        return f06_err if svc == 'svc-b' and base.within(t, B0, B1) and not ds else 0.0
    out = base.gen(('fd', 'svc-a', 'svc-b'), err, lambda t, s: 0.0, end=end)
    if queue:
        # depth 0-1 healthy; under the slowdown it grows linearly to `growth` + 1 over the effect interval, then drains in 20 s.
        pts = []
        for t in grid(end):
            if A0 + 15 <= t < A1:
                d = 1 + growth * (t - A0 - 15) / (A1 - A0 - 15 - STEP)
            elif A1 <= t < A1 + 20:
                d = max(0.0, (1 + growth) * (1 - (t - A1) / 20))
            else:
                d = (int(t / STEP) % 2)
            pts.append((T0 + t, round(d)))
        _add(out, 'queue_depth', {'service': 'svc-a', 'queue_slot': 'q0'}, pts)
    if consume:
        s = n = 0.0
        ps, pn = [], []
        for t in grid(end):
            n += 5
            s += 5 * (1.0 if A0 <= t < A1 else 0.02)
            ps.append((T0 + t, s))
            pn.append((T0 + t, n))
        _add(out, 'queue_consume_duration_seconds_sum', {'service': 'svc-a', 'queue_slot': 'q0'}, ps)
        _add(out, 'queue_consume_duration_seconds_count', {'service': 'svc-a', 'queue_slot': 'q0'}, pn)
    if ds:
        c = {le: 0.0 for le in DS_LES}
        series = {le: [] for le in DS_LES}
        for t in grid(end):
            on = base.within(t - STEP / 2, B0, B1)
            for le in DS_LES:
                v = float(le) if le != '+Inf' else 1e9
                lat = (float(ds_delay_bucket) - 0.01) if on else 0.004
                c[le] += 40 if lat <= v else 0
                series[le].append((T0 + t, c[le]))
        for le in DS_LES:
            _add(out, 'datastore_duration_seconds_bucket', {'service': 'svc-b', 'datastore_slot': 'd0', 'kind': 'minio', 'op': 'get',
                                                            'le': le}, series[le])
    return out


def faults(b_fid='F-BAD-DEPLOY', b_fam='F06', b_slot=None, a_slot='q0'):
    f = base.faults()
    f[0].update({'fault_id': 'F-RABBIT-CONSUMER-SLOWDOWN', 'family': 'F08', 'target': {'service': 'svc-a', 'slot': a_slot}})
    f[1].update({'fault_id': b_fid, 'family': b_fam, 'target': {'service': 'svc-b', 'slot': b_slot}})
    return f


def contract(**members):
    m = {'a': {'min_growth': 29}}
    m.update(members)
    return base.contract(members=m)


def run(ex=None, mf=None, c=None):
    return compound.evaluate(ex if ex is not None else export(), mf or faults(), compound.timeline_for(base.spec_ind()),
                             [[T0, T0 + 120]], c or contract())


class TestQueueBacklog(unittest.TestCase):
    def test_f08_and_f06_both_manifest(self):
        r = run()
        a, b = r['members']['a'], r['members']['b']
        self.assertEqual(a['signal'], 'queue_backlog')
        self.assertEqual(a['match'], {'service': 'svc-a', 'queue_slot': 'q0'})
        self.assertEqual(a['status'], 'MANIFESTED', a['reason'])
        self.assertGreaterEqual(a['growth'], 29)
        self.assertGreater(a['handler_mean_s']['effect']['value'], 0.9)
        self.assertLess(a['handler_mean_s']['baseline']['value'], 0.1)
        self.assertEqual(b['signal'], 'error_ratio')
        self.assertEqual(b['status'], 'MANIFESTED', b['reason'])
        self.assertIn('queue_depth', r['telemetry']['required'])
        self.assertIn(r['classification'], ('BOTH_INJECTED_NO_MEASURABLE_INTERACTION', 'BOTH_INJECTED_INTERACTING'))

    def test_growth_below_criterion_is_not_manifested(self):
        r = run(export(growth=10))
        self.assertEqual(r['members']['a']['status'], 'NOT_MANIFESTED')
        self.assertEqual(r['classification'], 'ONLY_ONE_MANIFESTED')

    def test_absent_queue_series_is_missing_not_zero(self):
        r = run(export(queue=False))
        self.assertEqual(r['members']['a']['status'], 'MISSING')
        self.assertEqual(r['classification'], 'INVALID_TELEMETRY')
        self.assertTrue(any('queue_depth' in x for x in r['reasons']), r['reasons'])

    def test_other_slot_is_missing(self):
        r = run(mf=faults(a_slot='q9'))
        self.assertEqual(r['members']['a']['status'], 'MISSING')
        self.assertEqual(r['classification'], 'INVALID_TELEMETRY')

    def test_criterion_and_slot_are_required(self):
        c = base.contract(members={})
        self.assertEqual(run(c=c)['classification'], 'INADMISSIBLE')
        self.assertEqual(run(mf=faults(a_slot=None))['classification'], 'INADMISSIBLE')

    def test_handler_absent_is_reported_missing_and_does_not_decide(self):
        r = run(export(consume=False))
        self.assertEqual(r['members']['a']['status'], 'MANIFESTED')
        self.assertEqual(r['members']['a']['handler_mean_s']['effect']['status'], 'MISSING')


class TestDatastoreLatency(unittest.TestCase):
    def mf(self):
        return faults(b_fid='F-MINIO-LATENCY', b_fam='F09', b_slot='d0')

    def c(self, **kw):
        b = {'slow_threshold_s': 0.25, 'min_p95_delta_s': 0.21}
        b.update(kw)
        return contract(b=b)

    def test_f09_manifests_on_its_slot_with_the_registered_p95_criterion(self):
        r = run(export(ds=True), self.mf(), self.c())
        b = r['members']['b']
        self.assertEqual(b['signal'], 'datastore_latency')
        self.assertEqual(b['match'], {'service': 'svc-b', 'datastore_slot': 'd0'})
        self.assertEqual(b['status'], 'MANIFESTED', b['reason'])
        self.assertGreaterEqual(b['p95_delta']['value'], 0.21)
        self.assertIn('datastore_duration_seconds_bucket', r['telemetry']['required'])

    def test_p95_below_criterion_is_not_manifested(self):
        r = run(export(ds=True), self.mf(), self.c(min_p95_delta_s=0.6))
        self.assertEqual(r['members']['b']['status'], 'NOT_MANIFESTED')

    def test_absent_datastore_histogram_is_missing(self):
        r = run(export(ds=False), self.mf(), self.c())
        self.assertEqual(r['members']['b']['status'], 'MISSING')
        self.assertEqual(r['classification'], 'INVALID_TELEMETRY')

    def test_threshold_is_required(self):
        c = contract(b={'min_p95_delta_s': 0.21})
        self.assertEqual(run(export(ds=True), self.mf(), c)['classification'], 'INADMISSIBLE')

    def test_http_latency_default_is_no_longer_used_for_f05_f09(self):
        self.assertEqual(compound.DEFAULT_SIGNAL['F05'], 'datastore_latency')
        self.assertEqual(compound.DEFAULT_SIGNAL['F09'], 'datastore_latency')
        self.assertEqual(compound.DEFAULT_SIGNAL['F08'], 'queue_backlog')


class TestStageAdapter(unittest.TestCase):
    def test_targets_may_carry_a_slot(self):
        ex = export()
        src = copy.deepcopy(ex)
        run(ex)
        self.assertEqual(ex, src)  # the evaluator never mutates its inputs


if __name__ == '__main__':
    unittest.main()
