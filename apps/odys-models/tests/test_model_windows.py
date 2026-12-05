"""Per-window model state and its Prometheus exposition: scores only from sealed records, clean abstention (stdlib).

  python3 -I -B apps/odys-models/tests/test_model_windows.py
"""
import json
import os
import re
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
from odys_models import windows  # noqa: E402

EXAMPLE = os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(HERE))), 'contracts', 'examples', 'score.scored-synthetic.json')


def rec(stream, service, to, score=None, reason=None, contrib=None, kind='SERVICE', verdict='NOT_ANOMALOUS'):
    scored = reason is None
    return {'schema': 'odys.model.score.v1', 'mode': 'SHADOW', 'score_id': 'sc-%s-%s-%s' % (stream, service, to),
            'binding': {'subject': {'kind': kind, 'id': service}, 'window': {'from': '2026-01-01T00:00:00Z', 'to': to}},
            'stream': {'stream_id': stream}, 'status': 'SCORED' if scored else 'NOT_SCOREABLE',
            'score': score if scored else None, 'verdict': verdict if scored else None,
            'not_scoreable': None if scored else {'reason': reason, 'detail': 'detail of ' + reason},
            'contributions': {'supported': bool(contrib), 'method': 'SHAP' if contrib else None,
                              'values': [{'feature': f, 'contribution': c} for f, c in (contrib or [])]}}


class Windows(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='odys-windows-')
        self.scores = os.path.join(self.d, 'scores')
        os.makedirs(self.scores)

    def tearDown(self):
        shutil.rmtree(self.d)

    def put(self, *recs):
        for r in recs:
            with open(os.path.join(self.scores, r['score_id'] + '.json'), 'w') as fh:
                json.dump(r, fh)

    def test_latest_window_per_stream_and_service_with_top_signals(self):
        self.put(rec('M1', 'svc-a', '2026-01-01T00:11:45Z', 0.1),
                 rec('M1', 'svc-a', '2026-01-01T00:12:00Z', 0.9, contrib=[('a', 0.1), ('b', -0.7), ('c', 0.3), ('d', 0.05), ('e', float('nan'))],
                     verdict='ANOMALOUS'),
                 rec('M1', 'svc-b', '2026-01-01T00:12:00Z', reason='STALE_SOURCE'),
                 rec('M2', 'svc-a', '2026-01-01T00:12:00Z', reason='MISSING_FEATURES'),
                 rec('M5-D01', '', '2026-01-01T00:12:00Z', reason='FEATURE_CADENCE_MISMATCH', kind='VIEW'))
        s = windows.summary(self.scores)
        by = {(e['stream'], e['service']): e for e in s['windows']}
        self.assertEqual(len(s['windows']), 4)
        a = by[('M1', 'svc-a')]
        self.assertEqual((a['status'], a['score'], a['verdict'], a['window_to']), ('SCORED', 0.9, 'ANOMALOUS', '2026-01-01T00:12:00Z'))
        self.assertEqual([x['feature'] for x in a['top_signals']], ['b', 'c', 'a'])          # by magnitude, NaN dropped
        b = by[('M1', 'svc-b')]
        self.assertEqual((b['status'], b['score'], b['abstain_reason'], b['top_signals']), ('ABSTAIN', None, 'STALE_SOURCE', []))
        self.assertEqual(by[('M5-D01', '')]['subject_kind'], 'VIEW')
        self.assertEqual(s['counts'], {'SCORED': 2, 'ABSTAIN': 3})
        self.assertEqual(s['abstain_reasons'], {'FEATURE_CADENCE_MISMATCH': 1, 'MISSING_FEATURES': 1, 'STALE_SOURCE': 1})
        self.assertIsNone(s['abstain_all'])

    def test_a_record_without_a_finite_score_is_never_shown_as_scored(self):
        r = rec('M1', 'svc-a', '2026-01-01T00:12:00Z', 0.5)
        r['score'] = None
        self.put(r)
        e = windows.summary(self.scores)['windows'][0]
        self.assertEqual((e['status'], e['score']), ('ABSTAIN', None))

    def test_prometheus_emits_no_sample_for_an_abstaining_window(self):
        self.put(rec('M1', 'svc-a', '2026-01-01T00:12:00Z', 0.25), rec('M1', 'svc-b', '2026-01-01T00:12:00Z', reason='STALE_SOURCE'),
                 rec('M5-D01', '', '2026-01-01T00:12:00Z', reason='FEATURE_CADENCE_MISMATCH', kind='VIEW'))
        text = windows.prometheus(windows.summary(self.scores))
        samples = [l for l in text.splitlines() if l and not l.startswith('#')]
        self.assertIn('odys_anomaly_score{stream="M1",service="svc-a"} 0.25', samples)
        self.assertFalse([l for l in samples if l.startswith('odys_anomaly_score') and 'svc-b' in l])
        self.assertFalse([l for l in samples if re.search(r'\b(NaN|nan)\b', l)])
        self.assertIn('odys_model_abstain{stream="M1",service="svc-b",reason="STALE_SOURCE"} 1', samples)
        self.assertIn('odys_model_abstain{stream="M5-D01",service="*",reason="FEATURE_CADENCE_MISMATCH"} 1', samples)
        self.assertIn('odys_model_window_end_seconds{stream="M1",service="svc-b"} 1767226320', samples)
        self.assertIn('# TYPE odys_anomaly_score gauge', text)

    def test_no_record_at_all_abstains_for_every_stream_with_the_reason(self):
        for summ in (windows.summary(self.scores), windows.abstain_all(windows.MODELS_UNAVAILABLE, 'not installed')):
            text = windows.prometheus(summ)
            self.assertNotRegex(text, r'(?m)^odys_anomaly_score\{')
            self.assertRegex(text, r'(?m)^odys_model_abstain\{stream="\*",service="\*",reason="MODELS_(FAILED|UNAVAILABLE)"\} 1$')

    def test_label_values_are_escaped_and_the_file_is_replaced_whole(self):
        self.put(rec('M1', 'svc"x\\y', '2026-01-01T00:12:00Z', 1.0))
        p = os.path.join(self.d, 'odys-models.prom')
        windows.write_prometheus(p, windows.summary(self.scores))
        with open(p) as fh:
            self.assertIn('service="svc\\"x\\\\y"', fh.read())
        windows.write_prometheus(p, windows.abstain_all(windows.MODELS_OFF, 'off'))
        with open(p) as fh:
            self.assertNotIn('odys_anomaly_score{', fh.read())
        self.assertEqual([n for n in os.listdir(self.d) if n.startswith('.')], [])

    def test_the_contract_example_reads(self):
        with open(EXAMPLE) as fh:
            r = json.load(fh)
        e = windows.window_entry(r)
        self.assertEqual((e['status'], e['score'], e['top_signals']), ('SCORED', 0.42, [{'feature': 'http_latency_mean_s', 'contribution': 0.42}]))


if __name__ == '__main__':
    unittest.main()
