"""Tests of apps/odys-demo/model_detection.py on SYNTHETIC score records and a synthetic sealed stage. No lab store is read.

    python3 -I -B apps/odys-demo/test_model_detection.py
"""
import datetime as dt
import json
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import model_detection as md  # noqa: E402

BASE = dt.datetime(2026, 11, 20, 16, 0, 0)


def at(seconds):
    return (BASE + dt.timedelta(seconds=seconds)).strftime('%Y-%m-%dT%H:%M:%SZ')


def record(stream, service, start_s, verdict='NOT_ANOMALOUS', status='SCORED', score=0.1):
    """One 15 s window of one service: the fields the tool reads from an odys score record."""
    return {'fixture': 'SYNTHETIC', 'stream': {'stream_id': stream}, 'status': status, 'verdict': verdict if status == 'SCORED' else None,
            'score': score if status == 'SCORED' else None, 'threshold': {'value': 1.0},
            'binding': {'subject': {'id': service}, 'window': {'from': at(start_s), 'to': at(start_s + 15)}},
            'contributions': {'values': [{'feature': 'err', 'contribution': 3.0}, {'feature': 'lat', 'contribution': -5.0}, {'feature': 'q', 'contribution': 0.1},
                                         {'feature': 'x', 'contribution': 0.0}]}}


class Describe(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='moddet-')
        self.n = 0

    def tearDown(self):
        shutil.rmtree(self.d)

    def put(self, *recs, sub='scores'):
        os.makedirs(os.path.join(self.d, sub), exist_ok=True)
        for r in recs:
            self.n += 1
            with open(os.path.join(self.d, sub, 'r%03d_%s.json' % (self.n, r['stream']['stream_id'])), 'w') as f:
                json.dump(r, f)
        return os.path.join(self.d, sub)

    def test_windows_are_aligned_to_the_fault_interval_of_the_target(self):
        # fault on svc-a from 16:00:20 to 16:00:44; windows 0-15 (pre), 15-30 and 30-45 (fault), 45-60 (post)
        sd = self.put(record('M4', 'svc-a', 0, 'ANOMALOUS'), record('M4', 'svc-a', 15), record('M4', 'svc-a', 30, 'ANOMALOUS', score=2.5),
                      record('M4', 'svc-a', 45, 'ANOMALOUS'), record('M4', 'svc-b', 0, 'ANOMALOUS'), record('M4', 'svc-b', 30, 'ANOMALOUS'),
                      record('M5-D01', 'svc-a', 15, status='NOT_SCOREABLE'), record('M5-D01', 'svc-a', 30, status='NOT_SCOREABLE'))
        out = md.describe(sd, 'svc-a', at(20), at(44))
        m4 = out['M4']
        self.assertEqual((m4['pre_fault_windows_target'], m4['pre_fault_alarms_target'], m4['pre_fault_alarms_any']), (1, 1, 2))
        self.assertEqual((m4['fault_windows_target'], m4['fault_alarms_target'], m4['fault_alarms_other_services'], m4['post_fault_alarms_target']), (2, 1, 1, 1))
        self.assertEqual((m4['first_alarm_delay_s'], m4['first_alarm_score'], m4['first_alarm_threshold'], m4['max_target_score_in_fault']), (25.0, 2.5, 1.0, 2.5))
        self.assertEqual(m4['first_alarm_top_features'], ['lat', 'err', 'q'], 'by absolute contribution')
        self.assertEqual(md.cell(m4), '1/2 @25.0s (pre 1/1)')
        self.assertEqual((out['M5-D01']['scored'], out['M5-D01']['not_scoreable']), (0, 2))
        self.assertEqual(md.cell(out['M5-D01']), 'abstains (2 not scoreable)', 'a stream that did not score abstained: it is never a miss')

    def test_a_fault_shorter_than_every_window_overlaps_none_or_is_reported_as_such(self):
        sd = self.put(record('M1', 'svc-a', 0), record('M1', 'svc-a', 30))
        out = md.describe(sd, 'svc-a', at(16), at(19))             # a 3 s pod crash between the two windows
        self.assertEqual(out['M1']['fault_windows_target'], 0)
        self.assertEqual(md.cell(out['M1']), 'no overlapping window', 'not 0/0 and not a miss')

    def test_a_zero_maximum_is_kept(self):
        sd = self.put(record('M2', 'svc-a', 15, score=0.0), record('M2', 'svc-a', 30, score=-0.4))
        self.assertEqual(md.describe(sd, 'svc-a', at(20), at(44))['M2']['max_target_score_in_fault'], 0.0)

    def test_timestamps_with_nanoseconds_parse(self):
        self.assertEqual(md.ts('2026-01-02T03:04:05.123456789Z'), md.ts('2026-01-02T03:04:05.123456Z'))        # a made-up instant

    def test_the_ledger_walk_reads_the_sealed_journal_and_keeps_unscored_episodes_visible(self):
        root, run = os.path.join(self.d, 'live-shadow'), os.path.join(self.d, 'store', 'factory', 'R')
        j = os.path.join(run, 'campaign', 'episodes', 'f03', 'a1', 'run', 'state', 'run', 'journal', 'ep-1')
        os.makedirs(j)
        with open(os.path.join(j, 'F-ERROR-RATE.json'), 'w') as f:
            json.dump({'fixture': 'SYNTHETIC', 'fault_id': 'F-ERROR-RATE', 'provider_ref': 'deployments/svc-a', 'applied_at': at(20), 'removed_at': at(44)}, f)
        with open(os.path.join(j, 'F-POD-CRASH.json'), 'w') as f:
            json.dump({'fixture': 'SYNTHETIC', 'fault_id': 'F-POD-CRASH', 'provider_ref': 'deployments/svc-b', 'applied_at': None, 'removed_at': None}, f)
        self.put(record('M4', 'svc-a', 30, 'ANOMALOUS'), sub=os.path.join('live-shadow', 'c-1', 'run', 'ep-1', 'models', 'scores'))
        os.makedirs(os.path.join(run, 'campaign', 'episodes', 'f08', 'a1', 'run', 'state'))
        ledger = os.path.join(root, 'L.jsonl')
        with open(ledger, 'w') as f:
            f.write(''.join(json.dumps(e) + '\n' for e in (
                {'event': 'CAMPAIGN_START'},
                {'event': 'SCENARIO', 'scenario': 'F03', 'campaign_id': 'c-1', 'run_dir': run, 'episodes': [{'key': 'f03', 'episode_id': 'ep-1', 'episode_result': 'VALID_EPISODE'}]},
                {'event': 'SCENARIO', 'scenario': 'F08', 'campaign_id': 'c-2', 'run_dir': run, 'episodes': [{'key': 'f08', 'episode_id': 'ep-2', 'episode_result': 'INVALID_EPISODE'}]},
                {'event': 'CAMPAIGN_STOP'})))
        doc = md.from_ledger(ledger)
        self.assertEqual([(r['scenario'], r['fault_id'], r['status']) for r in doc['rows']],
                         [('F03', 'F-ERROR-RATE', 'DESCRIBED'), ('F03', 'F-POD-CRASH', 'NOT_APPLIED'), ('F08', None, 'NOT_SCORED')])
        self.assertEqual((doc['rows'][0]['target'], doc['rows'][0]['cells']), ('svc-a', {'M4': '1/1 @25.0s'}))
        self.assertEqual(doc['plane'], 'EVALUATOR')
        text = md.render(doc)
        self.assertIn('| F08 | `ep-2` | — | — | no score records for this episode (INVALID_EPISODE) |', text)
        self.assertIn('Not a detection rate', text)
        out = os.path.join(self.d, 'out.json')
        self.assertEqual(md.main(['--ledger', ledger, '--out', out]), 0)
        import contextlib
        import io
        open(os.path.join(self.d, 'store', 'WRITER.lock'), 'w').close()                    # what marks a Factory store
        err = io.StringIO()
        with contextlib.redirect_stderr(err), contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(md.main(['--ledger', ledger, '--out', out]), 2)                # write-once: refused before anything is read
            self.assertEqual(md.main(['--ledger', ledger, '--out', os.path.join(run, 'IN-THE-STORE.json')]), 2)
        self.assertIn('exists: a new path is required', err.getvalue())
        self.assertFalse(os.path.exists(os.path.join(run, 'IN-THE-STORE.json')))


if __name__ == '__main__':
    unittest.main(verbosity=0)
