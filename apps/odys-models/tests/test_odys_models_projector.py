"""Day 9 fixture projector on a SYNTHETIC raw export (no custody data): label allowlist, closed sets, freshness drops,
no merging, window clipping, variants, and the structural leakage precheck.

  python3 -I -B -m unittest discover -s apps/odys-models/tests -p 'test_odys_models_projector.py'
"""
import json
import os
import sys
import tempfile
import unittest

sys.dont_write_bytecode = True
HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))

from odys_models import brainview, common, projector  # noqa: E402


def common_ts(s):
    return common.parse_ts_ns(s) / 1e9

T0 = 1_800_000_000.0     # export step grid: T0 + 5k
POD_A, POD_B = 'svc-000-7db75b5fd4-m5bs4', 'svc-000-7db75b5fd4-x7k2p'
TGT_A, TGT_B = {'instance': '10.0.0.1:8080', 'pod': POD_A}, {'instance': '10.0.0.2:8080', 'pod': POD_B}
EXTRA = {'job': 'arena-node', 'namespace': 'arena-ep-0123456789abcdef0123'}


def series(name, labels, tgt, values):
    return {'metric': dict(labels, __name__=name, **tgt, **EXTRA), 'values': [[T0 + 5 * k, str(v)] for k, v in values]}


def write(d, name, result):
    with open(os.path.join(d, name + '.json'), 'w') as fh:
        json.dump({'status': 'success', 'data': {'resultType': 'matrix', 'result': result}}, fh)


class TestProjector(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.TemporaryDirectory()
        d = cls.d = cls.tmp.name
        ks = range(0, 13)
        http = {'service': 'svc-000', 'endpoint': '/work', 'status': '200'}
        write(d, 'http_requests_total', [series('http_requests_total', http, TGT_A, [(k, 10 * k) for k in ks]),
                                         series('http_requests_total', http, TGT_B, [(k, 3 * k) for k in ks])])   # equal projected labels
        write(d, 'downstream_attempts_total', [
            series('downstream_attempts_total', {'service': 'svc-000', 'call_slot': 'c0', 'attempt': 'first'}, TGT_A, [(k, k) for k in ks]),
            series('downstream_attempts_total', {'service': 'svc-000', 'call_slot': 'c0', 'attempt': 'hedge'}, TGT_A, [(k, k) for k in ks]),
            series('downstream_attempts_total', {'service': 'svc-000', 'call_slot': 'r0', 'attempt': 'first'}, TGT_A, [(k, k) for k in ks])])
        write(d, 'downstream_calls_total', [series('downstream_calls_total', {'service': 'svc-000', 'call_slot': 'c0', 'outcome': 'ok'}, TGT_A,
                                                   [(k, k) for k in ks] [:5] + [(5, 'NaN')] + [(k, k) for k in ks][6:])])
        write(d, 'up', [series('up', {}, TGT_A, [(k, 1) for k in ks])])         # not a catalogue family: never projected
        # scrape timestamps: target A fresh except step 3 (same scrape as step 2) and step 7 (6 s old);
        # target B has no timestamp for step 4
        sa = {k: T0 + 5 * k - 1.5 for k in ks}
        sa[3] = sa[2]
        sa[7] = T0 + 5 * 7 - 6.0
        sb = {k: T0 + 5 * k - 0.5 for k in ks if k != 4}
        res = [{'metric': dict(TGT_A, **EXTRA), 'values': [[T0 + 5 * k, '%.3f' % v] for k, v in sorted(sa.items())]},
               {'metric': dict(TGT_B, **EXTRA), 'values': [[T0 + 5 * k, '%.3f' % v] for k, v in sorted(sb.items())]}]
        with open(os.path.join(d, 'SCRAPE-TIMESTAMPS.json'), 'w') as fh:
            json.dump({'status': 'success', 'data': {'resultType': 'matrix', 'result': res}}, fh)
        cls.doc, cls.stats = projector.project(d, T0 + 2.5, 3)       # window (T0+2.5, T0+47.5]: steps 1..9

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    def by(self, name):
        return [m for m in self.doc['metrics'] if m['name'] == name]

    def test_labels_allowlist_and_closed_set(self):
        for m in self.doc['metrics']:
            self.assertFalse({'pod', 'instance', 'namespace', 'job', '__name__'} & set(m), m)
            self.assertEqual(set(m) - {'name', 'samples'}, brainview.SERIES[m['name']])
        att = self.by('downstream_attempts_total')
        self.assertEqual(sorted((m['call_slot'], m['attempt']) for m in att), [('c0', 'first'), ('c0', 'other'), ('r0', 'first')])  # hedge -> other; RC-3 keeps r0
        self.assertEqual(self.stats['series_dropped_by_label'], {})
        self.assertFalse(self.by('up'))
        self.assertEqual(brainview.scan(self.doc), [])

    def test_no_merge_and_window_clip(self):
        http = self.by('http_requests_total')
        self.assertEqual(len(http), 2)                                             # equal labels stay two series
        a = [s for s in http if s['samples'][-1]['value'] == 90][0]
        ts = [s['at'] for s in a['samples']]
        self.assertEqual(ts[0], '2027-01-15T08:00:05Z')                             # step 0 is before the window start
        self.assertEqual(len(ts), len(set(ts)))

    def test_freshness_drops_counted(self):
        st = self.stats
        self.assertEqual(st['dropped_scrape_not_newer'], 5)        # step 3 of target A, in each of its 5 kept series
        self.assertEqual(st['dropped_scrape_older_than_step'], 5)  # step 7 of target A
        self.assertEqual(st['dropped_no_scrape_timestamp'], 1)     # step 4 of target B
        self.assertEqual(st['dropped_non_finite'], 1)
        a = [s for s in self.by('http_requests_total') if s['samples'][-1]['value'] == 90][0]
        self.assertEqual([s['value'] for s in a['samples']], [10, 20, 40, 50, 60, 80, 90])   # never filled in
        self.assertEqual(self.doc['completeness']['metrics'], {'status': 'INCOMPLETE'})

    def test_variants(self):
        thin, st = projector.project(self.d, T0 + 2.5, 3, thin_to_window_end=True)
        for m in thin['metrics']:
            self.assertLessEqual(len(m['samples']), 3)
        self.assertGreater(st['thinned'], 0)
        noatt, _ = projector.project(self.d, T0 + 2.5, 3, drop_families=('downstream_attempts_total',))
        self.assertFalse([m for m in noatt['metrics'] if m['name'] == 'downstream_attempts_total'])

    def test_rc_shape_preroll_scrape_join_and_go_bytes(self):
        """Candidate shape: metrics_from = start - 15 s with the real pre-roll points, scrape_timestamp_seconds joined per pod
        from SCRAPE-TIMESTAMPS at the step instants of that pod's inflight_requests, no freshness drop, Go Marshal bytes."""
        write(self.d, 'inflight_requests', [series('inflight_requests', {'service': 'svc-000'}, TGT_A, [(k, 1) for k in range(0, 13) if k != 9]),
                                            series('inflight_requests', {'service': 'svc-000'}, TGT_B, [(k, 2) for k in range(0, 13)])])
        try:
            doc, st = projector.project_rc(self.d, T0 + 17.5, 2)            # window [T0+17.5, T0+47.5], metrics_from T0+2.5
            self.assertEqual(doc['window'], {'start': '2027-01-15T08:00:17.5Z', 'end': '2027-01-15T08:00:47.5Z', 'metrics_from': '2027-01-15T08:00:02.5Z'})
            self.assertEqual(list(doc), ['schema_version', 'window', 'completeness', 'logs', 'metrics', 'traces', 'kubernetes'])
            sts = [m for m in doc['metrics'] if m['name'] == 'scrape_timestamp_seconds']
            self.assertEqual(len(sts), 2)                                   # one per pod, pod label dropped
            self.assertEqual([set(m) for m in sts], [{'name', 'service', 'samples'}] * 2)
            a = [m for m in sts if len(m['samples']) == 8][0]                # target A: steps 1..9 minus 9 (no inflight point)
            self.assertEqual([x['value'] for x in a['samples']][:3], [T0 + 5 - 1.5, T0 + 10 - 1.5, T0 + 10 - 1.5])   # step 3 re-read: kept, not dropped
            self.assertEqual(st['scrape_ts_unjoined_points'], 1)            # target B has no timestamp at step 4
            http = [m for m in doc['metrics'] if m['name'] == 'http_requests_total']
            self.assertEqual(min(common_ts(x['at']) for m in http for x in m['samples']), T0 + 5)    # pre-roll kept
            self.assertGreater(st['preroll_points'], 0)
            raw = projector.go_marshal(doc)
            self.assertEqual(json.loads(raw), doc)                           # canonical-JSON comparable
            self.assertNotIn(b' ', raw)
            self.assertIn(b'"at":"2027-01-15T08:00:05Z","value":10}', raw)
            names = [(m['name'], m['service'], projector.go_json(m)) for m in doc['metrics']]
            self.assertEqual(names, sorted(names))                           # Go sortSeries order
            v = brainview.View(None, 'p', doc=doc)
            self.assertEqual(brainview.scan(doc), [])
            self.assertEqual(v.freshness('svc-000', T0 + 15), 'STALE')       # target A re-read at step 3
            self.assertEqual(v.freshness('svc-000', T0 + 20), 'FRESH')       # step 4: B has no point, every point there (A) is fresh
            self.assertEqual(v.freshness('svc-000', T0 + 35), 'STALE')       # step 7: A's scrape is 6 s old (ingestion lag >= 1 step)
            self.assertEqual(v.freshness('svc-000', T0 + 30), 'FRESH')
        finally:
            os.remove(os.path.join(self.d, 'inflight_requests.json'))

    def test_go_float_and_time_formats(self):
        for v, want in ((126.0, '126'), (0.1, '0.1'), (1e-05, '0.00001'), (1.5e-07, '1.5e-7'), (2.5e21, '2.5e+21'), (-3.25, '-3.25'),
                        (1793089165.877, '1793089165.877'), (0.0, '0')):
            self.assertEqual(projector.go_float(v), want, v)
        self.assertEqual(projector.go_time(1_793_089_165_877_000_000), '2026-10-27T08:19:25.877Z')
        self.assertEqual(projector.go_time(1_793_089_165_000_000_000), '2026-10-27T08:19:25Z')

    def test_leakage_precheck_passes(self):
        problems, stats = projector.leakage_precheck(self.doc)
        self.assertEqual(problems, [])
        self.assertGreater(stats['keys'], 20)


if __name__ == '__main__':
    unittest.main()
