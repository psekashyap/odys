"""Focused tests of rule D' (D-PRIME-1) on synthetic scrape worlds (stdlib only).

    python3 -I -B -m unittest apps/odys-demo/test_telemetry_acceptance_dprime.py
"""
import datetime
import hashlib
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import telemetry_acceptance_dprime as dp  # noqa: E402

NS = 'arena-ep-0123456789abcdef0123'
S_MS = 1794694059000 + 382      # window.start (ms part); the view start has extra ns digits
START = '2026-11-14T22:07:39.382846455Z'
MF = '2026-11-14T22:07:24.382846455Z'
END = '2026-11-14T22:08:39.382846455Z'
MF_MS, END_MS = S_MS - 15000, S_MS + 60000
GRID = list(range(MF_MS, END_MS + 1, 5000))


def at(ms):
    d = datetime.datetime.fromtimestamp(ms // 1000, tz=datetime.timezone.utc)
    return d.strftime('%Y-%m-%dT%H:%M:%S') + '.%03dZ' % (ms % 1000)


def tgt(pod, ip):
    return {'instance': ip + ':8080', 'job': 'arena-node', 'namespace': NS, 'pod': pod}


A = tgt('svc-000-aaaa-1', '10.0.0.1')     # scraped since before metrics_from (phase +2.3 s)
B = tgt('svc-001-bbbb-2', '10.0.0.2')     # a new pod: first scraped at start + 20.7 s
A_SCRAPES = [MF_MS - 2700 + 5000 * k for k in range(1, 17)]       # (mf, end]
B_SCRAPES = [S_MS + 20700 + 5000 * k for k in range(0, 8)]


class World:
    def __init__(self):
        self.raw = {}       # labels-key -> [(ms, value-string)]
        self.labels = {}
        self.view = []      # view metric series
        self.records = []

    def series(self, labels, pts, view_pts=None, record=True):
        k = dp.key_of(labels)
        self.raw[k] = list(pts)
        self.labels[k] = labels
        if view_pts is None:
            view_pts = prom(pts)
        # like the projector: the view keeps [metrics_from, end] in exact ns, so the ms-truncated grid start (just
        # before the sub-ms metrics_from) is in the raw record only
        s = {'name': labels['__name__'], 'service': labels['service'],
             'samples': [{'at': at(t), 'value': float(v)} for t, v in view_pts if t * 10**6 >= dp.ns(MF)]}
        for f in dp.FIELDS:
            if f in labels:
                s[f] = labels[f]
        self.view.append(s)
        if record:
            self.records.append({'Labels': labels, 'Samples': [{'At': at(t), 'Value': str(v)} for t, v in view_pts]})
        return s

    def up(self, t, scrapes, vals=None):
        lab = dict(t, __name__='up')
        self.raw[dp.key_of(lab)] = [(u, (vals or {}).get(u, '1')) for u in scrapes]
        self.labels[dp.key_of(lab)] = lab

    def build(self):
        view = {'window': {'start': START, 'end': END, 'metrics_from': MF}, 'metrics': list(self.view)}
        # frozen B/C: one fresh scrape-timestamp series per service, on the grid
        for svc, ph in (('svc-000', 2700), ('svc-001', 4300)):
            view['metrics'].append({'name': 'scrape_timestamp_seconds', 'service': svc,
                                    'samples': [{'at': at(g), 'value': (g - ph) / 1000.0} for g in GRID[1:]]})
        record = {'records': list(self.records)}
        res = [{'metric': self.labels[k], 'values': [[t / 1000.0, v] for t, v in pts]} for k, pts in self.raw.items()]
        scrapes = {'cover_lo_ms': MF_MS, 'cover_hi_ms': END_MS, 'query': '{namespace="%s"}[75000ms]' % NS, 'result': res}
        return view, record, scrapes


def prom(pts, grid=GRID, before=None):
    """Prometheus range-read semantics (latest at or before t, 5 m lookback); `before` is a pre-capture value."""
    out = []
    for g in grid:
        prev = [(t, v) for t, v in pts if t <= g]
        if prev:
            out.append((g, prev[-1][1]))
        elif before is not None:
            out.append((g, before))
    return out


def lab(name, t, **kw):
    svc = t['pod'][:7]
    return dict(t, __name__=name, service=svc, **kw)


def healthy():
    w = World()
    w.up(A, A_SCRAPES)
    w.up(B, B_SCRAPES)
    # existed at metrics_from: the view's sample at metrics_from comes from a pre-capture scrape
    w.series(lab('http_requests_total', A, endpoint='/api', status='200'),
             [(u, str(100 + i)) for i, u in enumerate(A_SCRAPES)], prom([(u, str(100 + i)) for i, u in enumerate(A_SCRAPES)], before='99'))
    # a new child on an existing target (fault-created error counter), first scraped at A_SCRAPES[6] > start
    w.series(lab('downstream_calls_total', A, call_slot='c0', outcome='error'),
             [(u, str(3 + 2 * i)) for i, u in enumerate(A_SCRAPES[6:])])
    # a replacement pod's series
    w.series(lab('datastore_ops_total', B, datastore_slot='d0', kind='postgres', op='query', outcome='ok'),
             [(u, str(10 * (i + 1))) for i, u in enumerate(B_SCRAPES)])
    # frozen rule C: the attempts family beside downstream_calls_total (existed at metrics_from)
    w.series(lab('downstream_attempts_total', A, call_slot='c0', attempt='first'),
             [(u, str(50 + i)) for i, u in enumerate(A_SCRAPES)], prom([(u, str(50 + i)) for i, u in enumerate(A_SCRAPES)], before='49'))
    return w


def codes(r):
    return sorted({c for x in r['dprime']['series'] for c in x['failures']})


class DPrime(unittest.TestCase):
    def test_positive_born_series_are_verified(self):
        r = dp.assess(*healthy().build())
        self.assertEqual(r['frozen']['verdict'], 'NOT_VERIFIED')
        self.assertEqual(r['frozen']['failures'], ['D: a counter series has fewer than 3 pre-roll samples'])
        self.assertEqual(r['verdict'], dp.VERDICT_OK, r['failures'])
        self.assertEqual(r['dprime']['born_in_window_verified'], 2)
        self.assertEqual(r['dprime']['frozen_clause2_ok'], 2)

    def mutate(self, fn):
        w = healthy()
        fn(w)
        return dp.assess(*w.build())

    def test_missing_stretch_lookback_filled(self):
        def fn(w):
            s = w.view[1]
            k = dp.key_of(w.records[1]['Labels'])
            pts = w.raw[k]
            w.raw[k] = pts[:3] + pts[6:]
            vp = prom(w.raw[k])
            s['samples'] = [{'at': at(t), 'value': float(v)} for t, v in vp]
            w.records[1]['Samples'] = [{'At': at(t), 'Value': v} for t, v in vp]
        r = self.mutate(fn)
        self.assertEqual(r['verdict'], dp.VERDICT_NO)
        self.assertIn('D4_UNBACKED_SAMPLE', codes(r))

    def test_failed_target_scrapes_lookback_filled(self):
        def fn(w):
            k = dp.key_of(w.records[1]['Labels'])
            gone = set(t for t, _ in w.raw[k][3:6])
            w.raw[k] = [p for p in w.raw[k] if p[0] not in gone]
            ku = dp.key_of(dict(A, __name__='up'))
            w.raw[ku] = [p for p in w.raw[ku] if p[0] not in gone]
            vp = prom(w.raw[k])
            w.view[1]['samples'] = [{'at': at(t), 'value': float(v)} for t, v in vp]
            w.records[1]['Samples'] = [{'At': at(t), 'Value': v} for t, v in vp]
        self.assertIn('D4_UNBACKED_SAMPLE', codes(self.mutate(fn)))

    def test_dropped_preroll_on_existing_series(self):
        def fn(w):
            s, r = w.view[0], w.records[0]
            s['samples'] = [p for p in s['samples'] if dp.ns(p['at']) >= dp.ns(START)]
            r['Samples'] = [p for p in r['Samples'] if dp.ns(p['At']) >= dp.ns(START)]
        r = self.mutate(fn)
        self.assertEqual(r['verdict'], dp.VERDICT_NO)
        self.assertIn('D2_BORN_BEFORE_START', codes(r))
        self.assertIn('D5_DROPPED_SAMPLE', codes(r))

    def test_resampled_series(self):
        def fn(w):
            k = dp.key_of(w.records[1]['Labels'])
            R = [(t, float(v)) for t, v in w.raw[k]]
            pts = []
            for g in GRID:
                a = [p for p in R if p[0] <= g]
                b = [p for p in R if p[0] > g]
                if a and b:
                    pts.append((g, a[-1][1] + (b[0][1] - a[-1][1]) * (g - a[-1][0]) / (b[0][0] - a[-1][0])))
                elif a:
                    pts.append((g, a[-1][1]))
            w.view[1]['samples'] = [{'at': at(t), 'value': v} for t, v in pts]
            w.records[1]['Samples'] = [{'At': at(t), 'Value': repr(v)} for t, v in pts]
        self.assertIn('D4_UNBACKED_SAMPLE', codes(self.mutate(fn)))

    def test_zero_backfilled_birth(self):
        def fn(w):
            first = dp.ms_of(w.view[1]['samples'][0]['at'])
            w.view[1]['samples'].insert(0, {'at': at(first - 5000), 'value': 0.0})
            w.records[1]['Samples'].insert(0, {'At': at(first - 5000), 'Value': '0'})
        self.assertIn('D4_UNBACKED_SAMPLE', codes(self.mutate(fn)))

    def test_join_uses_the_exact_metrics_from(self):
        # addendum A1: a record point between the ms-truncated grid start and the sub-ms metrics_from is outside
        # the window (the projector drops it), so it must not break the join
        w = healthy()
        w.records[2]['Samples'].insert(0, {'At': at(MF_MS), 'Value': '0'})
        r = dp.assess(*w.build())
        self.assertEqual(r['verdict'], dp.VERDICT_OK, r['failures'])
        v, rec, sc = healthy().build()
        self.assertEqual(rec['records'][0]['Samples'][0]['At'], at(MF_MS))
        self.assertNotEqual(v['metrics'][0]['samples'][0]['at'], at(MF_MS))
        self.assertEqual(dp.controls(v, rec, sc)['N2a']['constructed'], 2)

    def test_dropped_first_point(self):
        def fn(w):
            del w.view[2]['samples'][0]
            del w.records[2]['Samples'][0]
        self.assertIn('D5_DROPPED_SAMPLE', codes(self.mutate(fn)))

    def test_counter_reset(self):
        def fn(w):
            k = dp.key_of(w.records[2]['Labels'])
            w.raw[k][4] = (w.raw[k][4][0], '1')
            vp = prom(w.raw[k])
            w.view[2]['samples'] = [{'at': at(t), 'value': float(v)} for t, v in vp]
            w.records[2]['Samples'] = [{'At': at(t), 'Value': v} for t, v in vp]
        self.assertIn('D6_COUNTER_RESET_OR_INVALID', codes(self.mutate(fn)))

    def test_no_successful_scrape_before_birth(self):
        def fn(w):
            ku = dp.key_of(dict(A, __name__='up'))
            b = w.raw[dp.key_of(w.records[1]['Labels'])][0][0]
            w.raw[ku] = [(t, '0' if t < b else v) for t, v in w.raw[ku]]
        self.assertIn('D3_NO_ABSENCE_EVIDENCE', codes(self.mutate(fn)))

    def test_unjoinable_view_series(self):
        def fn(w):
            w.records[1]['Labels'] = dict(w.records[1]['Labels'], call_slot='c9')
        self.assertIn('J_UNMATCHED', codes(self.mutate(fn)))

    def test_missing_raw_series(self):
        def fn(w):
            del w.raw[dp.key_of(w.records[2]['Labels'])]
        self.assertIn('D1_RAW_ABSENT', codes(self.mutate(fn)))

    def test_capture_must_cover_the_preroll(self):
        v, rec, sc = healthy().build()
        sc['cover_lo_ms'] = MF_MS + 2
        r = dp.assess(v, rec, sc)
        self.assertEqual(r['verdict'], dp.VERDICT_NO)
        self.assertFalse(r['dprime']['evidence']['scrape_cover_ok'])

    def test_scrape_capture_time_is_rounded_like_prometheus(self):
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, 's.json')
            with open(p, 'w') as fh:
                json.dump({'time': 1794694779.3828464, 'query': '{namespace="x"}[735000ms]',
                           'resp': {'status': 'success', 'data': {'resultType': 'matrix', 'result': []}}}, fh)
            sc = dp.load_scrapes(p)
        self.assertEqual((sc['cover_lo_ms'], sc['cover_hi_ms']), (1794694044383, 1794694779383))

    def test_frozen_clause1_still_applies(self):
        v, rec, sc = healthy().build()
        v['window']['metrics_from'] = '2026-11-14T22:07:29.382846455Z'
        self.assertEqual(dp.assess(v, rec, sc)['verdict'], dp.VERDICT_NO)

    def test_frozen_abc_failures_are_kept(self):
        v, rec, sc = healthy().build()
        v['metrics'] = [m for m in v['metrics'] if m['name'] != 'scrape_timestamp_seconds']
        r = dp.assess(v, rec, sc)
        self.assertEqual(r['verdict'], dp.VERDICT_NO)
        self.assertTrue(any(f.startswith('B:') for f in r['failures']))

    def test_controls_on_the_synthetic_world(self):
        res = dp.controls(*healthy().build())
        for k in ('N1', 'N1b', 'N2a', 'N3'):
            self.assertGreater(res[k]['constructed'], 0, k)
            self.assertTrue(res[k]['met'], (k, res[k]))
        self.assertEqual(res['N2b']['constructed'], 2)
        self.assertEqual(res['N2b']['failed'], 0)   # the raw anchor itself altered: not detectable (disclosed)

    def test_view_loader_keeps_only_window_and_metrics(self):
        v, _, _ = healthy().build()
        full = dict(v, logs=[{'at': START, 'event': 'x', 'service': 'svc-000'}] * 3, traces=[], schema_version='arena.brainview.v1')
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, 'v.json')
            with open(p, 'w') as fh:
                json.dump(full, fh)
            got = dp.load_view_metrics(p)
        self.assertEqual(sorted(got), ['metrics', 'schema_version', 'window'])
        self.assertEqual(got['metrics'], v['metrics'])

    def test_refuses_a_changed_frozen_rule(self):
        with tempfile.TemporaryDirectory() as d:
            for f in ('telemetry_acceptance.py', 'telemetry_acceptance_dprime.py'):
                shutil.copy(os.path.join(HERE, f), d)
            with open(os.path.join(d, 'telemetry_acceptance.py'), 'a') as fh:
                fh.write('\n# edited\n')
            p = subprocess.run([sys.executable, '-I', '-B', '-c', 'import sys; sys.path.insert(0, %r); import telemetry_acceptance_dprime' % d],
                               capture_output=True, text=True)
        self.assertNotEqual(p.returncode, 0)
        self.assertIn('REFUSED', p.stderr + p.stdout)

    def test_frozen_rule_is_the_preregistered_one(self):
        with open(os.path.join(HERE, 'telemetry_acceptance.py'), 'rb') as fh:
            self.assertEqual(hashlib.sha256(fh.read()).hexdigest(), dp.FROZEN_SHA256)


class Driver(unittest.TestCase):
    def build(self, d, tamper=False):
        import io
        import tarfile
        v, rec, sc = healthy().build()
        view_b = json.dumps(dict(v, logs=[], traces=[])).encode()
        rec_b = json.dumps(rec).encode()
        man = {'entries': [{'path': 'brain/brainview-5s.json', 'class': 'BRAIN', 'size': len(view_b),
                            'sha256': hashlib.sha256(view_b).hexdigest()},
                           {'path': 'observation/brain-metrics-5s.json', 'class': 'EVALUATOR', 'size': len(rec_b),
                            'sha256': hashlib.sha256(rec_b if not tamper else rec_b + b' ').hexdigest()}]}
        buf = io.BytesIO()
        with tarfile.open(fileobj=buf, mode='w') as tf:
            for name, b in (('manifest.json', json.dumps(man).encode()), ('brain/brainview-5s.json', view_b),
                            ('observation/brain-metrics-5s.json', rec_b)):
                ti = tarfile.TarInfo(name)
                ti.size = len(b)
                tf.addfile(ti, io.BytesIO(b))
        z = subprocess.run(['zstd', '-q', '-c'], input=buf.getvalue(), capture_output=True, check=True).stdout
        e = os.path.join(d, 'reshape', 'ep-x')
        os.makedirs(e)
        os.makedirs(os.path.join(d, 'cap'))
        for name, b in (('archive.tar.zst', z), ('brainview-5s.json', view_b)):
            with open(os.path.join(e, name), 'wb') as fh:
                fh.write(b)
        a = hashlib.sha256(z).hexdigest()
        with open(os.path.join(e, 'archive.sha256'), 'w') as fh:
            fh.write(a + '  archive.tar.zst\n')
        with open(os.path.join(e, 'BRAINVIEW-5S.sha256'), 'w') as fh:
            fh.write(hashlib.sha256(view_b).hexdigest() + '\n')
        with open(os.path.join(e, 'COMPLETE'), 'w') as fh:
            json.dump({'archive_sha256': a}, fh)
        res = [{'metric': dict(x['metric']), 'values': x['values']} for x in sc['result']]
        with open(os.path.join(d, 'cap', 'RUN.raw.json'), 'w') as fh:
            json.dump({'time': END_MS / 1000.0, 'query': sc['query'].replace('[75000ms]', '[%dms]' % (END_MS - MF_MS)),
                       'resp': {'status': 'success', 'data': {'resultType': 'matrix', 'result': res}}}, fh)
        with open(os.path.join(d, 'eps.txt'), 'w') as fh:
            fh.write('RUN ep-x rel\n')

    def run_driver(self, d):
        import dprime_retro
        return dprime_retro.main(['--episodes', os.path.join(d, 'eps.txt'), '--reshape', os.path.join(d, 'reshape'),
                                  '--captures', os.path.join(d, 'cap'), '--out', os.path.join(d, 'out')])

    def test_driver_end_to_end(self):
        with tempfile.TemporaryDirectory() as d:
            self.build(d)
            self.assertEqual(self.run_driver(d), 0)
            with open(os.path.join(d, 'out', 'SUMMARY.json')) as fh:
                s = json.load(fh)
        self.assertEqual(s['episodes']['ep-x']['verdict'], dp.VERDICT_OK)
        self.assertEqual(s['episodes']['ep-x']['frozen_verdict'], 'NOT_VERIFIED')
        self.assertTrue(s['controls_valid'])

    def test_driver_refuses_a_record_that_is_not_the_manifest_member(self):
        with tempfile.TemporaryDirectory() as d:
            self.build(d, tamper=True)
            with self.assertRaises(SystemExit):
                self.run_driver(d)


if __name__ == '__main__':
    unittest.main()
