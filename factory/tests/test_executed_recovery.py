"""C1-C: a governed execution receipt -> measured recovery -> Engine.record_outcome, offline.

The governed LIVE path runs with the connector's FakeExecutor (no cluster). Telemetry is a sealed stage in the existing collector's
export shape (prometheus-export/*.json Prometheus range matrices + SHA256SUMS, read by measure_export.SealedStage), built here as
a test fixture. Missing, insufficient or contradictory telemetry must give PENDING_MEASUREMENT or INCONCLUSIVE, never RECOVERED.
  python3 -I -B factory/tests/test_executed_recovery.py
"""
import hashlib
import importlib.util
import json
import os
import sys
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from factory import common, executed_recovery as er, governance as gv  # noqa: E402
from factory.connector import engine as eng, schemas  # noqa: E402


def _governance_tests():
    spec = importlib.util.spec_from_file_location('odys_test_governance_fixtures', os.path.join(HERE, 'test_governance.py'))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


tg = _governance_tests()  # the governance suite's live fixture (LiveBase, live_pair, obs) - reused, not copied
O = tg.oc.ts_epoch(tg.EXAMPLE['incident']['opened_at'])  # the timeline anchor (T_DEC - 40): the governed restart runs at T_DEC + 5 = O + 45
# The fixture decision's incident opened_at (test_governance.OPENED_AT, T_DEC - 100 = O - 60 since the 90 s min_effect_observed_s):
# the fixture telemetry turns bad there, so the service is degraded when the incident opens (as a real detection is), and the
# baseline [opened_at - 360, opened_at - 60] and pre-action windows [opened_at, action start] are measured from it.
OPENED = tg.oc.ts_epoch(tg.OPENED_AT)
STEP = 5


def healthy(t):
    return 0.01 + 0.01 * (int(t // 15) % 2)  # 1-2 % errors: a healthy band of non-zero width


def stage(root, err, service='checkout', start=OPENED - 400, end=O + 700, skip=(), name='stage', extra_series=None, traffic=lambda t: 100,
          namespace='arena-shop', series_namespace=None):
    """A sealed stage (test fixture) in the collector's shape (export_prometheus: SUMMARY.json names the exported namespace, every
    series carries its namespace label): request counters of `service` at 5 s, traffic(t) requests per step (100) with error
    ratio err(t). namespace None records none; series_namespace labels the series of another namespace than the stage's."""
    sns = namespace if series_namespace is None else series_namespace
    d = os.path.join(root, name)
    ok, bad, vo, vb = 0.0, 0.0, [], []
    t = start
    while t <= end:
        if t not in skip:
            vo.append([t, str(ok)])
            vb.append([t, str(bad)])
        ok += traffic(t) * (1 - err(t))
        bad += traffic(t) * err(t)
        t += STEP
    summary = dict({'start': start, 'end': end, 'step_s': STEP}, **({'namespace': namespace} if namespace is not None else {}))
    files = {'prometheus-export/SUMMARY.json': summary,
             'prometheus-export/http_requests_total.json': {'data': {'result': [
                 {'metric': {'namespace': sns, 'service': service, 'status': '200'}, 'values': vo},
                 {'metric': {'namespace': sns, 'service': service, 'status': '500'}, 'values': vb}] + list(extra_series or [])}}}
    sums = []
    for rel, obj in sorted(files.items()):
        p = os.path.join(d, rel)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        raw = json.dumps(obj, sort_keys=True).encode()
        with open(p, 'wb') as f:
            f.write(raw)
        sums.append('%s  %s\n' % (hashlib.sha256(raw).hexdigest(), rel))
    with open(os.path.join(d, 'SHA256SUMS'), 'w') as f:
        f.writelines(sums)
    return d


def incident_until(t_end):
    return lambda t: 0.5 if OPENED <= t < t_end else healthy(t)


class ExecutedRecovery(tg.LiveBase):
    def executed(self, **kw):
        d, t = tg.live_pair(**kw)
        g = self.live_gov()
        out = g.govern(d, trace=t, live_dir=tg.obs(d))
        self.assertTrue(out['connector']['executed'], out)
        self.assertEqual(out['connector']['final_outcome'], 'PENDING_MEASUREMENT')
        return g, d, out['verdict'], out['connector']

    def final(self):
        return [e for e in self.connector_audit() if e['kind'] == 'RESPONSE'][-1]['response']['final_outcome']

    def test_a_measured_recovery_is_recorded_once_with_its_identities(self):
        g, d, v, c = self.executed()
        self.clock.t = O + 700
        out = er.measure_and_record(g, d, v, c, stage(self.d, incident_until(O + 105)))
        r = out['record']
        self.assertEqual((r['status'], r['outcome']), ('MEASURED', 'RECOVERED'), r['reasons'])
        self.assertGreater(r['recovery']['value'], 0)
        idn = r['identity']
        self.assertEqual((idn['incident_id'], idn['decision_id'], idn['decision_sha256']),
                         (d['incident']['incident_id'], d['decision_id'], d['seal']['content_sha256']))
        self.assertEqual(idn['execution_receipt'], c['execution_receipt'])
        self.assertEqual(idn['request_sha256'], c['request_sha256'])
        self.assertEqual(OPENED, tg.oc.ts_epoch(d['incident']['opened_at']))
        self.assertEqual(r['baseline']['window'], [OPENED - 360, OPENED - 60])
        self.assertEqual(r['pre_action']['window'], [OPENED, O + 45])
        self.assertIs(r['pre_action']['in_band'], False, r['pre_action'])   # still failing when the action started
        self.assertEqual(r['post_window'], [O + 45, O + 645])
        self.assertTrue(common.verify_stamp(r))
        self.assertEqual(r['evidence']['export_sha256'], common.sha256_file(
            os.path.join(self.d, 'stage', 'prometheus-export', 'http_requests_total.json')))
        self.assertEqual(r['evaluated_at'], schemas.iso(O + 700))
        m = out['measurement']
        self.assertEqual(schemas.validate_measurement(m), [])
        self.assertEqual((m['outcome'], m['time_to_recovery_s'], m['sha256']), ('RECOVERED', r['recovery']['value'],
                                                                               r['content_sha256']))
        self.assertEqual(out['outcome']['final_outcome'], 'RECOVERED')
        self.assertEqual(self.final(), 'RECOVERED')
        with open(os.path.join(g.state_dir, er.RECORDS, r['content_sha256'] + '.json')) as f:
            self.assertEqual(json.load(f), r)
        with self.assertRaises(gv.GovernanceRefused):  # one outcome per execution
            er.measure_and_record(g, d, v, c, os.path.join(self.d, 'stage'))
        self.no_ops_beyond_the_restart()

    def no_ops_beyond_the_restart(self):
        self.assertEqual([o['op'] for o in self.fake.ops], ['rollout_restart'])

    def test_a_service_still_failing_after_the_window_is_not_recovered(self):
        g, d, v, c = self.executed()
        self.clock.t = O + 700
        out = er.measure_and_record(g, d, v, c, stage(self.d, incident_until(O + 10_000)))
        self.assertEqual((out['record']['status'], out['record']['outcome']), ('MEASURED', 'NOT_RECOVERED'))
        self.assertEqual(self.final(), 'NOT_RECOVERED')
        self.no_ops_beyond_the_restart()

    def test_an_unfinished_or_uncollected_window_stays_pending(self):
        g, d, v, c = self.executed()
        for name, now, kw in (('the post-action window has not elapsed', O + 300, {}),
                              ('the collector has not exported the window yet', O + 700, {'end': O + 400})):
            with self.subTest(name):
                self.clock.t = now
                out = er.measure_and_record(g, d, v, c, stage(self.d, incident_until(O + 105), name='s-%d' % now, **kw))
                self.assertEqual((out['record']['status'], out['record']['outcome']), ('PENDING_MEASUREMENT', None))
                self.assertIsNone(out['outcome'])
                self.assertIsNone(out['measurement'])
                self.assertEqual(self.final(), 'PENDING_MEASUREMENT')

    def test_missing_insufficient_or_contradictory_telemetry_is_inconclusive(self):
        cases = {
            'no healthy baseline was collected': dict(start=OPENED - 100),
            'a scrape gap inside the post-action window': dict(skip=set(range(int(O + 200), int(O + 260), STEP))),
            'no request series for the target service': dict(service='payments'),
            'a duplicate series contradicts the target counters': dict(extra_series=[
                {'metric': {'namespace': 'arena-shop', 'service': 'checkout', 'status': '200'}, 'values': [[O - 400, '5'], [O + 700, '1']]}]),
            'no requests in part of the post-action window (fresh scrapes, unmeasured windows, still failing)': dict(
                err=incident_until(O + 10_000), traffic=lambda t: 0 if O + 200 <= t < O + 300 else 100),
            'the target series vanish after a brief recovery (a stale, mostly unmeasured post-action window)': dict(
                err=incident_until(O + 50), skip=set(range(int(O + 120), int(O + 705), STEP))),
            'the service series are another namespace\'s': dict(series_namespace='other'),
            'a scrape gap inside the baseline': dict(skip=set(range(int(OPENED - 300), int(OPENED - 270), STEP))),
        }
        for i, (name, kw) in enumerate(sorted(cases.items())):
            with self.subTest(name):
                self.tearDown()
                self.setUp()
                g, d, v, c = self.executed()
                self.clock.t = O + 700
                kw = dict(kw)
                out = er.measure_and_record(g, d, v, c, stage(self.d, kw.pop('err', incident_until(O + 105)), **kw))
                self.assertEqual((out['record']['status'], out['record']['outcome']), ('MEASURED', 'INCONCLUSIVE'), name)
                self.assertIsNone(out['measurement'].get('time_to_recovery_s'))
                self.assertEqual(self.final(), 'INCONCLUSIVE', name)

    def test_nothing_is_measured_against_unbound_evidence(self):
        g, d, v, c = self.executed()
        self.clock.t = O + 700
        s = stage(self.d, incident_until(O + 105))
        d2, _ = tg.live_pair(did='dec-live-other', incident='inc-other')
        tampered = os.path.join(s, 'prometheus-export', 'http_requests_total.json')
        cases = {
            'another decision': lambda: er.measure_and_record(g, d2, v, c, s),
            'another receipt': lambda: er.measure_and_record(g, d, v, dict(c, execution_receipt=dict(
                c['execution_receipt'], sha256='0' * 64)), s),
            'another request': lambda: er.measure_and_record(g, d, v, dict(c, request_sha256='0' * 64), s),
            'an edited verdict': lambda: er.measure_and_record(g, d, dict(v, effective_mode='SHADOW'), c, s),
            'a never-executed connector record': lambda: er.measure_and_record(g, d, v, dict(c, executed=False,
                                                                                             execution_receipt=None), s),
            'a connector record that is not the ledger entry': lambda: er.measure_and_record(g, d, v, dict(
                c, final_outcome='RECOVERED'), s),
            'a stage exported from another namespace': lambda: er.measure_and_record(g, d, v, c, stage(
                self.d, incident_until(O + 105), namespace='other', name='s-other')),
            'a stage that records no namespace': lambda: er.measure_and_record(g, d, v, c, stage(
                self.d, incident_until(O + 105), namespace=None, name='s-none')),
        }
        for name, call in sorted(cases.items()):
            with self.subTest(name):
                with self.assertRaises(er.MeasurementRefused):
                    call()
        with open(tampered, 'ab') as f:
            f.write(b' ')
        with self.assertRaises(er.MeasurementRefused):  # the sealed export no longer matches its SHA256SUMS
            er.measure_and_record(g, d, v, c, s)
        self.assertEqual(self.final(), 'PENDING_MEASUREMENT')
        self.assertFalse(os.path.exists(os.path.join(g.state_dir, er.RECORDS)))

    def test_a_service_already_healthy_before_the_action_is_recorded_as_such(self):
        g, d, v, c = self.executed()
        self.clock.t = O + 700
        early = lambda t: 0.5 if OPENED - 60 <= t < OPENED - 30 else healthy(t)  # noqa: E731 - back in band before the incident opened
        out = er.measure_and_record(g, d, v, c, stage(self.d, early))
        r = out['record']
        self.assertEqual(r['outcome'], 'RECOVERED')
        self.assertTrue(r['pre_action']['in_band'], r['pre_action'])
        self.assertTrue(r['pre_action']['recovered_before_action'], r['pre_action'])

    def test_a_recovery_already_under_way_when_the_action_started_is_recorded_as_such(self):
        g, d, v, c = self.executed()
        self.clock.t = O + 700
        under_way = lambda t: 0.5 if OPENED <= t < O + 15 else healthy(t)  # noqa: E731 - back in band 30 s before the action
        r = er.measure_and_record(g, d, v, c, stage(self.d, under_way))['record']
        self.assertEqual(r['outcome'], 'RECOVERED')
        self.assertTrue(r['pre_action']['in_band'], r['pre_action'])
        self.assertEqual((r['pre_action']['recovered_before_action'], r['pre_action']['last_window_in_band']), (False, True),
                         r['pre_action'])

    def test_a_failed_record_write_leaves_the_execution_pending_and_measurable(self):
        g, d, v, c = self.executed()
        self.clock.t = O + 700
        s = stage(self.d, incident_until(O + 105))
        with mock.patch.object(er.common, 'write_once', side_effect=OSError('no space left on device')):
            with self.assertRaises(OSError):
                er.measure_and_record(g, d, v, c, s)
        self.assertEqual(self.final(), 'PENDING_MEASUREMENT')  # no outcome names a record that does not exist
        self.assertEqual([e for e in g.ledger.entries if e['kind'] == 'OUTCOME'], [])
        out = er.measure_and_record(g, d, v, c, s)
        self.assertEqual((out['record']['outcome'], self.final()), ('RECOVERED', 'RECOVERED'))

    def test_a_series_that_stops_before_the_window_ends_is_inconclusive(self):
        g, d, v, c = self.executed()
        idn = er.receipt(g, d, v, c)
        end = idn['action_finished_ts'] + 600
        s = stage(self.d, incident_until(O + 105), skip=set(range(int(end - 15), int(O + 705), STEP)))
        r = er.evaluate(idn, s, O + 700, step_s=30)  # 30 s windows still measure; the newest sample is 20 s old (> 3 x 5 s)
        self.assertEqual((r['status'], r['outcome']), ('MEASURED', 'INCONCLUSIVE'), r['reasons'])
        self.assertIn('stale', r['reasons'][-1])

    def test_a_persistent_ledger_is_verified_read_only_as_the_governor_does(self):
        g, d, v, c = self.executed()
        entries = gv.verified_ledger(g.state_dir)
        cstate = g.connector.state_dir
        idn = er.ledger_receipt(entries, cstate, v, c, decision=d)
        self.assertEqual({k: x for k, x in idn.items() if k != 'journal'}, er.receipt(g, d, v, c))
        self.assertEqual((idn['journal']['episode'], idn['journal']['intervention_audit']['pre_intervention_sha256'] is not None),
                         ('shop', True))
        self.assertEqual(er.ledger_receipt(entries, cstate, v, c)['decision_id'], d['decision_id'])   # without the decision
        restamped = common.stamp(dict({k: x for k, x in v.items() if k not in ('ledger', 'content_sha256')}, approval_sha256='0' * 64))
        d2, _ = tg.live_pair(did='dec-live-other', incident='inc-other')
        for name, args in (('an edited verdict', (dict(v, effective_mode='SHADOW'), c)),
                           ('a re-stamped verdict', (dict(restamped, ledger=v['ledger']), c)),
                           ('another connector record', (v, dict(c, executed=False)))):
            with self.subTest(name):
                with self.assertRaises(er.MeasurementRefused):
                    er.ledger_receipt(entries, cstate, *args)
        with self.assertRaises(er.MeasurementRefused):
            er.ledger_receipt(entries, cstate, v, c, decision=d2)

    def test_a_target_without_a_workload_service_is_inconclusive(self):
        g, d, v, c = self.executed()
        idn = dict(er.receipt(g, d, v, c), target={'namespace': 'arena-shop', 'dependency': 'redis'})
        r = er.evaluate(idn, stage(self.d, incident_until(O + 105)), O + 700)
        self.assertEqual((r['status'], r['outcome']), ('MEASURED', 'INCONCLUSIVE'))
        self.assertIn('workload', r['reasons'][-1])


def plane_view(errors_until, start=O - 600, end=O + 900, service='checkout', every=5):
    """A sealed Brain-view metric plane (test fixture, arena.brainview.v1 shape as far as the plane reader reads it): the
    `service` http_requests_total counters at `every` s, 2 ok per step, 1 error per step from O until errors_until."""
    ok, bad, oks, bads = 0, 0, [], []
    t = start
    while t <= end:
        ok += 2
        if O < t <= errors_until:
            bad += 1
        oks.append({'at': schemas.iso(int(t)), 'value': ok})
        bads.append({'at': schemas.iso(int(t)), 'value': bad})
        t += every
    return {'schema_version': 'arena.brainview.v1', 'window': {'start': schemas.iso(int(start)), 'end': schemas.iso(int(end))},
            'metrics': [{'name': 'http_requests_total', 'service': service, 'status': '200', 'samples': oks},
                        {'name': 'http_requests_total', 'service': service, 'status': '500', 'samples': bads}]}


STEP_F03 = {'step_id': 'a', 'family': 'F03', 'target': 'checkout', 'mechanism': 'ERROR_RATE'}


class SealedPlaneRecovery(unittest.TestCase):
    """Recovery of an executed live action measured from the episode's own sealed metric plane over [action end, + 180 s]
    (INTERFACES §6), never from a Prometheus export."""

    def m(self, view, start=O + 300, end=O + 305, step=STEP_F03):
        return er.measure_sealed_plane(view, step, start, end, O)

    def test_the_timing_constants_are_the_contract(self):
        self.assertEqual((er.EVALUATION_WINDOW_S, er.FAULT_BACKSTOP_S, er.APPROVAL_TTL_S, er.DETECTION_ALLOWANCE_S),
                         (180, 600, 300, 120))   # owner decision round 2: HIGH approval TTL 300 s, backstop 600 s
        self.assertEqual(er.FAULT_BACKSTOP_S, er.DETECTION_ALLOWANCE_S + er.APPROVAL_TTL_S + er.EVALUATION_WINDOW_S)

    def test_a_recovery_inside_the_window_is_measured(self):
        r = self.m(plane_view(O + 335))
        self.assertEqual((r['status'], r['outcome']), ('MEASURED', 'RECOVERED'), r['reasons'])
        self.assertEqual(r['pre_action']['state'], 'PRESENT')
        self.assertEqual(r['recovery_s'], 45.0)                        # first in-band bucket of 3 ends 45 s after the action
        self.assertEqual(r['recovered_at_ts'], O + 305 + 45)
        self.assertEqual(r['window_ts'], [O + 305, O + 305 + 180])
        self.assertEqual(r['schema'], er.SEALED_PLANE_SCHEMA)
        self.assertEqual(r['signal'], 'http_error_rate')

    def test_a_service_still_failing_at_the_window_end_is_not_recovered(self):
        r = self.m(plane_view(O + 10_000, end=O + 1200))
        self.assertEqual((r['status'], r['outcome'], r['recovery_s']), ('MEASURED', 'NOT_RECOVERED', None))

    def test_a_recovery_after_the_window_is_not_recovered_in_it(self):
        r = self.m(plane_view(O + 305 + 170, end=O + 1200))
        self.assertEqual(r['outcome'], 'NOT_RECOVERED')

    def test_a_service_back_before_the_action_is_recorded_as_such(self):
        r = self.m(plane_view(O + 200))
        self.assertEqual((r['outcome'], r['pre_action']['state']), ('RECOVERED', 'ABSENT'))

    def test_missing_or_short_telemetry_is_inconclusive(self):
        for name, view, step in (('the plane ends before the window does', plane_view(O + 335, end=O + 400), STEP_F03),
                                 ('no series of the target', plane_view(O + 335, service='cart'), STEP_F03),
                                 ('no healthy baseline before the onset', plane_view(O + 335, start=O - 20), STEP_F03),
                                 ('no data in the window', dict(plane_view(O + 335), metrics=[
                                     dict(m, samples=[s for s in m['samples'] if s['at'] < schemas.iso(int(O + 310))])
                                     for m in plane_view(O + 335)['metrics']]), STEP_F03)):
            with self.subTest(name):
                r = self.m(view, step=step)
                self.assertEqual(r['outcome'], 'INCONCLUSIVE', r['reasons'])
                self.assertIsNone(r['recovery_s'])


if __name__ == '__main__':
    unittest.main()
