"""Tests for the pre-injection detection review (tools/preinjection_review.py). SYNTHETIC fixtures only; no store, no cluster.

  nice -n 19 python3 -I -B ops/factory/v2/tests/test_v2_preinjection_review.py
"""
import datetime
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2.tools import preinjection_review as pr  # noqa: E402

T0 = 1800000000.0
ONSET = T0 + 600.0 + 0.4


def iso(t):
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%f')[:-3] + 'Z'


def rates_to_counter(rates, t0=T0):
    """[(t, cumulative)] on the 15 s grid from per-interval rates."""
    out, v = [(t0, 0.0)], 0.0
    for i, r in enumerate(rates):
        v += r * 15.0
        out.append((t0 + 15.0 * (i + 1), v))
    return out


def fixture(rates, service='svc-b', trig_idx=(20, 21)):
    """A sealed series and a brain view built from the same per-interval rates; the trigger is at rates[trig_idx]."""
    smp = rates_to_counter(rates)
    sealed = [({'__name__': 'http_requests_total', 'service': service, 'status': '200'}, smp),
              ({'__name__': 'http_requests_total', 'service': 'svc-0', 'status': '200'}, rates_to_counter([2.0] * len(rates)))]
    view = {'window': {'start': iso(T0), 'end': iso(T0 + 15.0 * len(rates))},
            'metrics': [{'name': 'http_requests_total', 'service': service, 'status': '200',
                         'samples': [{'at': iso(t), 'value': v} for t, v in smp]}],
            'kubernetes': {'events': []}}
    at = T0 + 15.0 * (trig_idx[-1] + 1)
    vals = ', '.join('%g' % rates[i] for i in trig_idx)
    ev = {'evidence_id': 'ev-001', 'kind': 'METRIC', 'json_pointer': '/metrics/0',
          'summary': 'HTTP request rate (req/s) %s confirmed above its baseline band at %s (baseline 3, anomalous values %s)'
                     % (service, iso(at), vals)}
    return sealed, view, ev


def run_metric(rates, onset=ONSET, caps=(), post_start=None, **kw):
    sealed, view, ev = fixture(rates, **kw)
    return pr.metric_trigger(ev, view['metrics'][0], view, {'entry_services': ['svc-0'], 'post_recovery_start': post_start}, onset,
                             sealed, 30.0, list(caps))


class MetricTrigger(unittest.TestCase):
    BASE = [3.0, 3.0, 1.0, 3.0, 4.0, 3.0, 1.0, 3.0, 2.0, 3.0, 3.0, 4.0, 1.0, 3.0, 3.0, 2.0, 3.0, 4.0, 3.0, 3.0]

    def test_level_without_persistence_is_undetermined(self):
        it = run_metric(self.BASE + [1.0, 1.0] + [3.0] * 30)
        self.assertTrue(it['reproduced'])
        self.assertEqual(it['reproduction']['recomputed_values'], [1.0, 1.0])
        self.assertEqual(it['trigger_values_beyond_reference'], [])
        self.assertEqual(it['healthy_reference']['trigger_run']['instants'], 2)
        self.assertEqual(it['healthy_reference']['longest_reference_run_at_trigger_level'], 1)
        self.assertFalse(it['persistence']['pre_onset_reference_has_run'])
        c, why = pr.classify([it])
        self.assertEqual(c, 'UNDETERMINED')
        self.assertIn('no reference run of 2', why[0])

    def test_level_and_persistence_is_false_alarm(self):
        base = list(self.BASE)
        base[6:8] = [1.0, 1.0]
        it = run_metric(base + [1.0, 1.0] + [3.0] * 30)
        self.assertTrue(it['persistence']['pre_onset_reference_has_run'])
        self.assertEqual(pr.classify([it])[0], 'BASELINE_FALSE_ALARM')

    def test_post_recovery_persistence_counts(self):
        rates = self.BASE + [1.0, 1.0] + [3.0] * 30 + [1.0, 1.0, 3.0, 3.0]
        it = run_metric(rates, post_start=T0 + 15.0 * 40)
        self.assertTrue(it['persistence']['post_recovery_reference_has_run'])
        self.assertEqual(pr.classify([it])[0], 'BASELINE_FALSE_ALARM')

    def test_band_mean_check(self):
        it = run_metric(self.BASE + [1.0, 1.0] + [3.0] * 30)
        self.assertIn('band_mean_matches_quoted_baseline', it['reproduction'])

    def test_beyond_baseline_is_independent(self):
        it = run_metric(self.BASE + [0.2, 0.2] + [3.0] * 30)
        self.assertEqual(it['trigger_values_beyond_reference'], [0.2, 0.2])
        self.assertEqual(pr.classify([it])[0], 'INDEPENDENT_ABNORMALITY')

    def test_unreproduced_is_undetermined(self):
        sealed, view, ev = fixture(self.BASE + [1.0, 1.0] + [3.0] * 30)
        ev['summary'] = ev['summary'].replace('anomalous values 1, 1', 'anomalous values 0.5, 0.5')
        it = pr.metric_trigger(ev, view['metrics'][0], view, {}, ONSET, sealed, 30.0, [])
        self.assertFalse(it['reproduced'])
        self.assertEqual(pr.classify([it])[0], 'UNDETERMINED')

    def test_unsupported_signal_is_undetermined(self):
        sealed, view, ev = fixture(self.BASE + [1.0, 1.0] + [3.0] * 30)
        ev['summary'] = ev['summary'].replace('HTTP request rate (req/s)', 'HTTP 5xx ratio')
        it = pr.metric_trigger(ev, view['metrics'][0], view, {}, ONSET, sealed, 30.0, [])
        self.assertEqual(pr.classify([it])[0], 'UNDETERMINED')

    def test_capture_boundary_is_measurement(self):
        rates = self.BASE + [1.0, 1.0] + [3.0] * 30
        b = T0 + 15.0 * 22
        it = run_metric(rates, caps=[{'window_start': iso(T0), 'window_end': iso(b)}])
        self.assertTrue(it['clock_measurement']['capture_boundary_on_trigger'])
        self.assertEqual(pr.classify([it])[0], 'CLOCK_OR_MEASUREMENT_ISSUE')

    def test_short_reference_undetermined(self):
        it = run_metric([3.0, 1.0, 1.0] + [3.0] * 10, trig_idx=(1, 2), onset=T0 + 15.0 * 3 + 5)
        self.assertLess(it['healthy_reference']['stats']['n'], 3)
        self.assertEqual(pr.classify([it])[0], 'UNDETERMINED')

    def test_lead_and_alignment(self):
        it = run_metric(self.BASE + [1.0, 1.0] + [3.0] * 30)
        cm = it['clock_measurement']
        self.assertGreater(cm['lead_s'], 15.0)
        self.assertFalse(cm['window_alignment_can_explain'])


class Runs(unittest.TestCase):
    def test_gap_breaks_run(self):
        vals = {0.0: 1.0, 15.0: 1.0, 45.0: 1.0, 60.0: 3.0, 75.0: 1.0}
        r = pr.runs(sorted(vals), vals, lambda v: v <= 1.0)
        self.assertEqual([len(x) for x in r], [2, 1, 1])

    def test_excised_trigger_run_not_bridged(self):
        # reference instants either side of an excised trigger run are not consecutive
        base = list(MetricTrigger.BASE)
        base[18] = 1.0                      # one at-level instant just before the trigger run
        it = run_metric(base + [1.0, 1.0] + [1.0, 3.0] + [3.0] * 30)
        self.assertEqual(it['healthy_reference']['longest_reference_run_at_trigger_level'], 1)


class EventTrigger(unittest.TestCase):
    def _view(self, at):
        return {'kubernetes': {'events': [{'at': at, 'type': 'Normal', 'reason': 'Killing', 'object_kind': 'Pod',
                                           'object_name': 'svc-a-5c4b8c66b8-bcdfg', 'count': 1}]}}

    def test_same_second_on_target_is_clock_issue(self):
        on = T0 + 0.222
        v = self._view(iso(T0)[:19] + 'Z')
        item = v['kubernetes']['events'][0]
        ev = {'evidence_id': 'ev-001', 'kind': 'K8S_STATUS', 'json_pointer': '/kubernetes/events/0', 'summary': 'Killing event'}
        up = [({'__name__': 'up', 'pod': 'svc-a-5c4b8c66b8-bcdfg'}, [(T0 - 30.0, 1.0), (T0 - 15.0, 1.0)])]
        it = pr.event_trigger(ev, item, v, {}, on, up, ['svc-a'])
        self.assertTrue(it['clock_measurement']['lead_within_resolution'])
        self.assertTrue(it['fault_target_relation']['on_fault_target'])
        self.assertTrue(it['fault_target_relation']['object_is_baseline_pod_of_target'])
        self.assertEqual(pr.classify([it])[0], 'CLOCK_OR_MEASUREMENT_ISSUE')

    def test_event_long_before_onset_not_clock(self):
        v = self._view(iso(T0)[:19] + 'Z')
        item = v['kubernetes']['events'][0]
        ev = {'evidence_id': 'ev-001', 'kind': 'K8S_STATUS', 'json_pointer': '/kubernetes/events/0', 'summary': 'Killing event'}
        it = pr.event_trigger(ev, item, v, {}, T0 + 90.0, [], ['svc-a'])
        self.assertFalse(it['clock_measurement']['lead_within_resolution'])
        self.assertEqual(pr.classify([it])[0], 'UNDETERMINED')


class Misc(unittest.TestCase):
    def test_classes_and_notice(self):
        self.assertNotIn('QUALIFIED', pr.CLASSES)
        self.assertIn('must not be used to change any Brain', pr.NOTICE)
        self.assertEqual(pr.classify([]), ('UNDETERMINED', ['no trigger evidence item']))

    def test_pointer(self):
        self.assertEqual(pr.pointer({'a': [{'b': 1}, {'b/c': 2}]}, '/a/1/b~1c'), 2)


if __name__ == '__main__':
    unittest.main()
