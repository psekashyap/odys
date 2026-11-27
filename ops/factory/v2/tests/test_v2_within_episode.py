"""Tests for the within-episode effect assessment (within_episode.py). SYNTHETIC fixtures only (plus the pinned Q01 definition record
in the repository); no store, no cluster.

  nice -n 19 python3 -I -B ops/factory/v2/tests/test_v2_within_episode.py
"""
import copy
import json
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import within_episode as we  # noqa: E402

T0 = 1800000000.0
STEP = 15.0
APPLIED = T0 + 300.0
CLEARED = T0 + 420.0
REC_END = T0 + 480.0
OBS_END = T0 + 600.0
POD = 'svc-a-5c4b8c66b8-bcdfg'
POD2 = 'svc-a-5c4b8c66b8-hjklm'


def iso(t):
    import datetime
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%fZ')


def grid(a=T0, b=OBS_END):
    out, t = [], a
    while t <= b + 1e-9:
        out.append(t)
        t += STEP
    return out


def counters(err_in=lambda t: False, rps=4.0, drop=lambda t: False, service='svc-a', jitter=True):
    """http_requests_total 200 and 500 counters of one service on the 15 s grid; err_in(t) puts half the requests on 500."""
    ok, bad, v_ok, v_bad = [], [], 0.0, 0.0
    for i, t in enumerate(grid()):
        n = rps * STEP + ((i % 3) - 1 if jitter else 0)
        if err_in(t):
            v_ok, v_bad = v_ok + n / 2, v_bad + n / 2
        else:
            v_ok += n
        if not drop(t):
            ok.append((t, v_ok))
            bad.append((t, v_bad))
    lab = {'__name__': 'http_requests_total', 'service': service, 'endpoint': '/work', 'pod': POD}
    return [(dict(lab, status='200'), ok), (dict(lab, status='500'), bad)]


def up(pods_until=None):
    s1 = [(t, 1.0) for t in grid() if pods_until is None or t <= pods_until]
    s2 = [(t, 1.0) for t in grid() if pods_until is not None and t > pods_until]
    out = [({'__name__': 'up', 'pod': POD, 'job': 'arena'}, s1)]
    if s2:
        out.append(({'__name__': 'up', 'pod': POD2, 'job': 'arena'}, s2))
    return out


def manifest(faults=(('F-ERROR-RATE', APPLIED, CLEARED),)):
    return {'phases': {'baseline': {'start': iso(T0), 'end': iso(T0 + 120.0)},
                       'observation': {'start': iso(T0 + 150.0), 'end': iso(OBS_END)},
                       'faults': [{'fault_id': f, 'applied_at': iso(a), 'cleared_at': iso(c),
                                   'recovery': {'start': iso(c), 'end': iso(REC_END)}} for f, a, c in faults]}}


def journals(faults=(('F-ERROR-RATE', APPLIED, CLEARED),)):
    return [{'fault_id': f, 'applied_at': iso(a), 'removed_at': iso(c)} for f, a, c in faults]


def truth(faults=(('F-ERROR-RATE', 'svc-a'),)):
    return [{'fault_id': f, 'target': {'service': s, 'slot': '', 'provider_kind': 'workload_control'}} for f, s in faults]


def inp(series, **kw):
    d = {'episode_id': 'ep-00000000000000000000', 'scenario': 'F03', 'series': series, 'manifest': manifest(),
         'journals': journals(), 'truth_faults': truth(), 'telemetry': {'min_samples': 2, 'max_gap_s': 30.0, 'scrape_interval_s': 15.0},
         'gate_problems': [], 'observation_end': iso(OBS_END), 'data_state': 'SYNTHETIC', 'actuator_family': {'F-ERROR-RATE': 'F03'}}
    d.update(kw)
    return d


DEFS = None


def defs():
    global DEFS
    if DEFS is None:
        DEFS = we.load_definitions()
    return DEFS


def verdicts(o):
    if isinstance(o, dict):
        for k, v in o.items():
            if k in ('verdict', 'episode_verdict') and v is not None:
                yield v
            else:
                yield from verdicts(v)
    elif isinstance(o, list):
        for v in o:
            yield from verdicts(v)


def effect(rec, i=0, j=0):
    return rec['constituents'][i]['expected_effects'][j]


class Definitions(unittest.TestCase):
    def test_pinned_record_loads(self):
        d = defs()
        self.assertEqual(d['contract'], 'arena.d9.q01.v3')
        self.assertEqual(d['families']['F-ERROR-RATE']['effect'][0]['metric'], 'target_non2xx_ratio_delta')

    def test_wrong_pin_refused(self):
        with self.assertRaises(we.Refused):
            we.load_definitions(pin='0' * 64)


class SingleFamily(unittest.TestCase):
    def test_supported_error_rate(self):
        rec = we.assess(inp(counters(err_in=lambda t: APPLIED < t <= CLEARED)), defs())
        e = effect(rec)
        self.assertEqual(e['verdict'], we.SUPPORTED)
        self.assertGreater(e['magnitude']['value'], 0.4)
        self.assertEqual(e['expected_direction'], 'increase')
        self.assertFalse(e['v1_reference_threshold']['applied'])
        self.assertEqual(rec['episode_verdict'], we.SUPPORTED)
        self.assertEqual(e['recovery']['post']['placement'], 'WITHIN_HEALTHY_ENVELOPE')
        self.assertEqual(rec['data_state'], 'SYNTHETIC')
        self.assertEqual(rec['qualify_status'], 'NOT_QUALIFY')
        self.assertIn('NOT QUALIFY', rec['not_qualify'])
        self.assertFalse(rec['label_alignment']['model_input_allowed'])
        self.assertEqual({v for v in verdicts(rec)} - set(we.VERDICTS), set())

    def test_no_change_not_supported(self):
        rec = we.assess(inp(counters()), defs())
        self.assertEqual(effect(rec)['verdict'], we.NOT_SUPPORTED)
        self.assertEqual(rec['episode_verdict'], we.NOT_SUPPORTED)

    def test_missing_effect_window_measurements_insufficient(self):
        s = counters(err_in=lambda t: APPLIED < t <= CLEARED, drop=lambda t: APPLIED - 1 < t <= CLEARED + 1)
        rec = we.assess(inp(s), defs())
        e = effect(rec)
        self.assertEqual(e['verdict'], we.INSUFFICIENT)
        self.assertNotEqual(rec['episode_verdict'], we.SUPPORTED)
        self.assertFalse(e['coverage']['effect']['ok'])

    def test_no_series_at_all_insufficient(self):
        rec = we.assess(inp([]), defs())
        self.assertEqual(effect(rec)['verdict'], we.INSUFFICIENT)
        self.assertEqual(rec['episode_verdict'], we.INSUFFICIENT)

    def test_short_healthy_reference_insufficient(self):
        # only two healthy samples: one healthy interval (< 2) -> no variability reference
        s = counters(err_in=lambda t: APPLIED < t <= CLEARED, drop=lambda t: t < APPLIED - 16.0)
        rec = we.assess(inp(s, manifest=dict(manifest(), phases=dict(manifest()['phases'],
                                                                      baseline={'start': iso(APPLIED - 30.0), 'end': iso(APPLIED - 1.0)}))),
                        defs())
        self.assertEqual(effect(rec)['verdict'], we.INSUFFICIENT)
        self.assertTrue(any('healthy envelope' in r for r in effect(rec)['reasons']))

    def test_verification_gate_never_supported(self):
        rec = we.assess(inp(counters(err_in=lambda t: APPLIED < t <= CLEARED), gate_problems=['VERIFICATION_SEAL_OK=False']), defs())
        self.assertEqual(effect(rec)['verdict'], we.INSUFFICIENT)
        self.assertIn('VERIFICATION_SEAL_OK=False', effect(rec)['reasons'])

    def test_missing_telemetry_tolerance_insufficient(self):
        rec = we.assess(inp(counters(err_in=lambda t: APPLIED < t <= CLEARED), telemetry={}), defs())
        self.assertEqual(effect(rec)['verdict'], we.INSUFFICIENT)

    def test_unknown_actuator_insufficient(self):
        f = (('F-UNKNOWN', APPLIED, CLEARED),)
        rec = we.assess(inp(counters(), manifest=manifest(f), journals=journals(f), truth_faults=truth((('F-UNKNOWN', 'svc-a'),))),
                        defs())
        self.assertEqual(rec['constituents'][0]['verdict'], we.INSUFFICIENT)

    def test_missing_target_insufficient(self):
        rec = we.assess(inp(counters(err_in=lambda t: APPLIED < t <= CLEARED), truth_faults=[]), defs())
        self.assertEqual(effect(rec)['verdict'], we.INSUFFICIENT)

    def test_window_clamped_to_first_capture(self):
        # the capture starts after baseline.start: the cumulative counter must not be read as a baseline increase
        s = [(lab, [(t, v + 10000.0) for t, v in smp]) for lab, smp in counters(err_in=lambda t: APPLIED < t <= CLEARED)]
        rec = we.assess(inp(s, manifest=dict(manifest(), phases=dict(manifest()['phases'],
                                                                      baseline={'start': iso(T0 - 5.0), 'end': iso(T0 + 120.0)}))),
                        defs())
        self.assertEqual(effect(rec)['statistic']['baseline'], 0.0)


class HealthyCoverage(unittest.TestCase):
    ERR = staticmethod(lambda t: APPLIED < t <= CLEARED)

    def test_gap_inside_healthy_window_insufficient(self):
        s = counters(err_in=self.ERR, drop=lambda t: T0 + 150.0 < t < T0 + 200.0)
        rec = we.assess(inp(s), defs())
        e = effect(rec)
        self.assertEqual(e['verdict'], we.INSUFFICIENT)
        self.assertFalse(e['coverage']['healthy']['ok'])

    def test_gap_between_captures_is_unobserved_not_missing(self):
        s = counters(err_in=self.ERR, drop=lambda t: T0 + 150.0 < t < T0 + 200.0)
        caps = [(iso(T0), iso(T0 + 150.0)), (iso(T0 + 195.0), iso(OBS_END))]
        rec = we.assess(inp(s, capture_windows=caps), defs())
        e = effect(rec)
        self.assertTrue(e['coverage']['healthy']['ok'])
        self.assertEqual(e['coverage']['healthy']['unobserved_between_captures_s'], 45.0)
        self.assertEqual(e['verdict'], we.SUPPORTED)


def hist(lat_in, service='svc-a', les=(0.1, 0.25, 0.5)):
    """Cumulative http duration buckets: lat_in(t) gives the share of requests above 0.1 s (all below 0.25 s)."""
    out = {le: [] for le in les + (float('inf'),)}
    acc = {le: 0.0 for le in out}
    for t in grid():
        n = 60.0
        hi = lat_in(t) * n
        for le in out:
            acc[le] += (n - hi) if le == 0.1 else n
            out[le].append((t, acc[le]))
    return [({'__name__': 'http_request_duration_seconds_bucket', 'service': service, 'le': '+Inf' if le == float('inf') else str(le)},
             smp) for le, smp in out.items()]


class HistogramResolution(unittest.TestCase):
    F = (('F-SERVICE-LATENCY', APPLIED, CLEARED),)

    def test_same_bucket_is_insufficient(self):
        s = counters() + hist(lambda t: 0.5 if APPLIED < t <= CLEARED else 0.06 + 0.02 * ((t // 15) % 3))
        rec = we.assess(inp(s, scenario='F02', manifest=manifest(self.F), journals=journals(self.F),
                            truth_faults=truth((('F-SERVICE-LATENCY', 'svc-a'),))), defs())
        e = effect(rec)
        self.assertEqual(e['metric'], 'target_http_p95_delta_s')
        self.assertEqual(e['verdict'], we.INSUFFICIENT)
        self.assertTrue(e['histogram_resolution']['same_bucket'])
        self.assertTrue(any('HISTOGRAM_RESOLUTION' in r for r in e['reasons']))
        ex = {x['le']: x for x in e['histogram_resolution']['exceedance']}
        self.assertTrue(ex[0.1]['beyond_healthy_max'])       # the fraction above 0.1 s resolves what the p95 cannot

    def test_resolved_bucket_supported(self):
        s = counters() + hist(lambda t: 0.5 if APPLIED < t <= CLEARED else 0.01 * ((t // 15) % 3))
        rec = we.assess(inp(s, scenario='F02', manifest=manifest(self.F), journals=journals(self.F),
                            truth_faults=truth((('F-SERVICE-LATENCY', 'svc-a'),))), defs())
        self.assertEqual(effect(rec)['verdict'], we.SUPPORTED)
        self.assertFalse(effect(rec)['histogram_resolution']['same_bucket'])


class EdgeAlignedRate(unittest.TestCase):
    def test_aligned_rate_ignores_unaligned_edges(self):
        smp = [(T0 + 15.0 * i, 15.0 * i) for i in range(20)]          # exactly 1 op/s
        x = we.export_from([({'__name__': 'datastore_ops_total', 'service': 'svc-a', 'datastore_slot': 'd0'}, smp)])
        ctx = we.Ctx(x, 'svc-a', 'd0', {'min_samples': 2, 'max_gap_seconds': 30.0}, None)
        v, why = we.aligned_rate(ctx, 'datastore_ops_total', {'service': 'svc-a', 'datastore_slot': 'd0'}, (T0 + 1.0, T0 + 134.0))
        self.assertEqual(why, '')
        self.assertAlmostEqual(v, 1.0)


class PodReplaced(unittest.TestCase):
    F = (('F-POD-CRASH', APPLIED, APPLIED + 3.0),)

    def _inp(self, series):
        return inp(series, scenario='F01', manifest=manifest(self.F), journals=journals(self.F),
                   truth_faults=truth((('F-POD-CRASH', 'svc-a'),)), actuator_family={'F-POD-CRASH': 'F01'})

    def test_replaced_supported(self):
        rec = we.assess(self._inp(counters() + up(pods_until=APPLIED)), defs())
        self.assertEqual(effect(rec)['metric'], 'target_pod_replaced')
        self.assertEqual(effect(rec)['verdict'], we.SUPPORTED)
        self.assertEqual(rec['constituents'][0]['windows']['effect'][1] - rec['constituents'][0]['windows']['effect'][0], 60.0)

    def test_not_replaced(self):
        rec = we.assess(self._inp(counters() + up()), defs())
        self.assertEqual(effect(rec)['verdict'], we.NOT_SUPPORTED)

    def test_no_up_series_insufficient(self):
        rec = we.assess(self._inp(counters()), defs())
        self.assertEqual(effect(rec)['verdict'], we.INSUFFICIENT)


class Compound(unittest.TestCase):
    def test_constituents_separate_and_combined_description(self):
        F = (('F-ERROR-RATE', APPLIED, CLEARED), ('F-BAD-DEPLOY', APPLIED + 60.0, CLEARED))
        s = counters(err_in=lambda t: APPLIED < t <= CLEARED) + counters(service='svc-b')
        s[2] = (dict(s[2][0], pod='svc-b-5c4b8c66b8-bcdfg'), s[2][1])
        s[3] = (dict(s[3][0], pod='svc-b-5c4b8c66b8-bcdfg'), s[3][1])
        rec = we.assess(inp(s, scenario='IC-1', manifest=manifest(F), journals=journals(F),
                            truth_faults=truth((('F-ERROR-RATE', 'svc-a'), ('F-BAD-DEPLOY', 'svc-b')))), defs())
        self.assertTrue(rec['compound'])
        self.assertIsNone(rec['episode_verdict'])
        v = [c['verdict'] for c in rec['constituents']]
        self.assertEqual(v, [we.SUPPORTED, we.NOT_SUPPORTED])
        self.assertEqual(rec['constituents'][0]['target']['service'], 'svc-a')
        self.assertEqual(rec['constituents'][1]['target']['service'], 'svc-b')
        self.assertTrue(rec['constituents'][0]['overlap_with_other_constituents'])
        self.assertFalse(rec['combined']['all_constituents_supported'])
        self.assertIn('causal synergy', rec['combined']['claims_forbidden'])
        self.assertIn('namespace', rec['combined'])


class Combine(unittest.TestCase):
    def test_rule(self):
        self.assertEqual(we.combine([we.SUPPORTED, we.SUPPORTED]), we.SUPPORTED)
        self.assertEqual(we.combine([we.SUPPORTED, we.INSUFFICIENT]), we.INSUFFICIENT)
        self.assertEqual(we.combine([we.SUPPORTED, we.NOT_SUPPORTED]), we.NOT_SUPPORTED)
        self.assertEqual(we.combine([]), we.INSUFFICIENT)
        self.assertNotIn('QUALIFIED', we.VERDICTS)


class Run(unittest.TestCase):
    def test_out_inside_repo_or_store_refused(self):
        with self.assertRaises(we.Refused):
            we.run(tempfile.gettempdir(), os.devnull, os.path.join(we.REPO, 'nope'))
        d = tempfile.mkdtemp()
        try:
            with self.assertRaises(we.Refused):
                we.run(d, os.devnull, os.path.join(d, 'out'))
        finally:
            shutil.rmtree(d)

    def test_write_once(self):
        d = tempfile.mkdtemp()
        try:
            open(os.path.join(d, 'x'), 'w').close()
            with self.assertRaises(we.Refused):
                we.run(tempfile.mkdtemp(), os.devnull, d)
        finally:
            shutil.rmtree(d)

    def test_policy_context_unchanged(self):
        p = we.policy_context()
        self.assertEqual(p['kurtosis']['KURTOSIS_MAX'], 1)
        self.assertEqual(p['kurtosis']['evaluator_spec_value'], 2.0)
        self.assertEqual(p['real_qualified_records'], 0)
        self.assertEqual(p['real_learning_admission'], 0)
        self.assertEqual(p['science_policy']['status'], 'PROPOSED')


if __name__ == '__main__':
    unittest.main()
