"""Tests of apps/odys-cli/model_detection.py on SYNTHETIC score records and a synthetic sealed stage. No lab store is read.

    python3 -I -B apps/odys-cli/test_model_detection.py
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


REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, REPO)
from factory import common  # noqa: E402


class TargetAgreement(unittest.TestCase):
    """describe() also counts, over the windows of the fault TARGET, agreement with the truth: ANOMALOUS during the fault's
    active interval and NOT_ANOMALOUS outside it agree; a record without a verdict of either kind abstains."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='modagr-')

    def tearDown(self):
        shutil.rmtree(self.d)

    def put(self, recs):
        os.makedirs(os.path.join(self.d, 's'))
        for i, r in enumerate(recs):
            with open(os.path.join(self.d, 's', 'r%03d_%s.json' % (i, r['stream']['stream_id'])), 'w') as f:
                json.dump(r, f)
        return os.path.join(self.d, 's')

    def test_each_target_window_agrees_disagrees_or_abstains(self):
        sd = self.put([record('M1', 'svc-a', 0), record('M1', 'svc-a', 0, 'ANOMALOUS'),                 # pre: agree, disagree
                       record('M1', 'svc-a', 15, 'ANOMALOUS'), record('M1', 'svc-a', 30),                # fault: agree, disagree
                       record('M1', 'svc-a', 45), record('M1', 'svc-a', 60, 'ANOMALOUS'),                # post: agree, disagree
                       record('M1', 'svc-a', 15, status='NOT_SCOREABLE'), record('M1', 'svc-a', 30, 'NO_THRESHOLD'),  # abstain x2
                       record('M1', 'svc-b', 30, 'ANOMALOUS'), record('M1', 'svc-b', 0, status='NOT_SCOREABLE')])   # not the target
        o = md.describe(sd, 'svc-a', at(20), at(44))['M1']
        self.assertEqual((o['agree_target'], o['disagree_target'], o['abstained_target']), (3, 3, 2))
        self.assertEqual(o['post_fault_windows_target'], 2, 'post-fault SCORED windows of the target are counted')

    def test_a_fault_that_was_never_removed_is_active_to_the_end(self):
        sd = self.put([record('M2', 'svc-a', 0), record('M2', 'svc-a', 300, 'ANOMALOUS')])
        o = md.describe(sd, 'svc-a', at(20), None)['M2']
        self.assertEqual((o['fault_windows_target'], o['agree_target'], o['disagree_target']), (1, 2, 0))


SEQ_EVAL = 'odys.decision-sequence-eval.5s.v1'


class EpisodeAgreement(unittest.TestCase):
    """The per-episode record <run>/<ep>/eval-seq/MODEL-AGREEMENT.json, built after the evaluator sealed and read truth, and
    the campaign aggregate <post-seal dir>/MODEL-AGREEMENT-CAMPAIGN.json over every episode of the run."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='modagr-ep-')
        os.chmod(self.d, 0o700)
        self.run = os.path.join(self.d, 'run')

    def tearDown(self):
        for root, dirs, files in os.walk(self.d):
            for n in dirs + files:
                os.chmod(os.path.join(root, n), 0o700)
        shutil.rmtree(self.d)

    def episode(self, ep, recs, steps, clearing=(), sealed_before_truth=True, overall='PASS', evaluation=True, files=None,
                summary=None):
        """A synthetic evaluated episode: score records and the evaluator's stamped sequence evaluation (its truth block)."""
        sd = os.path.join(self.run, ep, 'models', 'scores')
        os.makedirs(sd, mode=0o700)
        for i, r in enumerate(recs):
            with open(os.path.join(sd, 'sc_%s_%03d_%s.json' % (ep, i, r['stream']['stream_id'])), 'w') as f:
                json.dump(r, f)
        if summary is not None:
            with open(os.path.join(self.run, ep, 'models', 'SUMMARY.json'), 'w') as f:
                json.dump(summary, f)
        work = os.path.join(self.run, ep, 'eval-seq')
        os.makedirs(work, mode=0o700)
        if evaluation:
            truth = {'truth_seal': 'sha256:' + 'a' * 64, 'onset_at': min(s['applied_at'] for s in steps),
                     'removed_at': max(s['removed_at'] for s in steps if s['removed_at']),
                     'steps': [dict({'family': 'F03', 'mechanism': 'ERROR_RATE'}, **s) for s in steps],
                     'remediation_clearing': {'applies': bool(clearing), 'steps': [{'step_id': k, 'cleared_at': v} for k, v in clearing]}}
            if files is not None:
                truth['files'] = files
            if clearing:
                truth['fault_cleared_at'] = max(v for _, v in clearing)
            common.write_once(os.path.join(work, 'SEQUENCE-EVALUATION.json'), common.stamp(
                {'schema': SEQ_EVAL, 'fixture': 'SYNTHETIC', 'episode_id': ep, 'scenario': 'F03', 'sealed_before_truth': sealed_before_truth,
                 'intake': {'content_sha256': 'b' * 64, 'sealed_at': at(-60)}, 'overall': overall, 'truth': truth}))
        return os.path.join(self.run, ep)

    def standard(self, ep='ep-1', **kw):
        recs = [record('M1', 'svc-a', 0), record('M1', 'svc-a', 15, 'ANOMALOUS'), record('M1', 'svc-a', 30, 'ANOMALOUS'),
                record('M1', 'svc-a', 45),
                record('M3', 'svc-a', 0, 'ANOMALOUS'), record('M3', 'svc-a', 15), record('M3', 'svc-a', 30), record('M3', 'svc-a', 45),
                record('M5-D01', 'svc-a', 15, status='NOT_SCOREABLE'), record('M5-D01', 'svc-a', 30, status='NOT_SCOREABLE'),
                record('M1', 'svc-b', 30, 'ANOMALOUS')]
        return self.episode(ep, recs, [{'step_id': 'a', 'target': 'svc-a', 'applied_at': at(20), 'removed_at': at(44)}], **kw)

    def test_the_record_counts_agreement_per_stream_and_gives_each_stream_a_verdict(self):
        ep = self.standard()
        rec = md.episode_agreement(ep)
        self.assertEqual((rec['schema'], rec['plane'], rec['episode_id'], rec['scenario']), (md.AGREEMENT_SCHEMA, 'EVALUATOR', 'ep-1', 'F03'))
        self.assertTrue(common.verify_stamp(rec))
        s = rec['streams']
        self.assertEqual({k: (v['agree'], v['disagree'], v['abstained'], v['agreement_rate'], v['verdict']) for k, v in s.items()},
                         {'M1': (4, 0, 0, 1.0, 'DETECTED'), 'M3': (1, 3, 0, 0.25, 'MISSED'), 'M5-D01': (0, 0, 2, None, 'ABSTAINED')})
        self.assertEqual(rec['faults'][0]['active'], [at(20), at(44)])
        self.assertEqual(rec['faults'][0]['active_end_source'], 'JOURNAL_REMOVAL')
        self.assertEqual(rec['sequence_evaluation']['path'], os.path.join('eval-seq', 'SEQUENCE-EVALUATION.json'))
        self.assertEqual(rec['episode_overall'], 'PASS')

    def test_the_remediation_clearing_end_closes_the_active_interval(self):
        ep = self.standard(clearing=[('a', at(29))])
        rec = md.episode_agreement(ep)
        self.assertEqual((rec['faults'][0]['active'], rec['faults'][0]['active_end_source']), ([at(20), at(29)], 'REMEDIATION_CLEARING'))
        self.assertEqual((rec['streams']['M1']['agree'], rec['streams']['M1']['disagree']), (3, 1), 'the 30-45 s window is after the clearing')

    def test_the_record_is_written_once_read_only_and_a_retry_leaves_it(self):
        ep = self.standard()
        path, status = md.write_episode_agreement(ep)
        self.assertEqual((path, status), (os.path.join(ep, 'eval-seq', md.AGREEMENT_FILE), 'WRITTEN'))
        self.assertEqual(os.stat(path).st_mode & 0o777, 0o444)
        before = common.sha256_file(path)
        self.assertEqual(md.write_episode_agreement(ep), (path, 'EXISTS'))
        self.assertEqual(common.sha256_file(path), before)

    def test_a_record_that_does_not_verify_is_refused_never_replaced(self):
        ep = self.standard()
        path, _ = md.write_episode_agreement(ep)
        os.chmod(path, 0o600)
        doc = common.read_json(path)
        doc['streams']['M3']['agree'] = 4
        with open(path, 'w') as f:
            json.dump(doc, f)
        with self.assertRaises(md.AgreementRefused):
            md.write_episode_agreement(ep)

    def test_no_truth_is_read_before_the_evaluator_sealed_and_read_it(self):
        for kw, why in (({'evaluation': False}, 'no sequence evaluation'), ({'sealed_before_truth': False}, 'sealed before truth')):
            with self.subTest(why=why):
                ep = self.standard(ep='ep-%s' % why.replace(' ', '-'), **kw)
                with self.assertRaises(md.AgreementRefused) as c:
                    md.write_episode_agreement(ep)
                self.assertIn(why, str(c.exception))
                self.assertFalse(os.path.exists(os.path.join(ep, 'eval-seq', md.AGREEMENT_FILE)))

    def test_a_tampered_sequence_evaluation_is_refused(self):
        ep = self.standard()
        p = os.path.join(ep, 'eval-seq', 'SEQUENCE-EVALUATION.json')
        os.chmod(p, 0o600)
        doc = common.read_json(p)
        doc['truth']['steps'][0]['removed_at'] = at(100)
        with open(p, 'w') as f:
            json.dump(doc, f)
        with self.assertRaises(md.AgreementRefused):
            md.episode_agreement(ep)

    def test_a_compound_episode_scores_each_fault_on_its_own_target(self):
        recs = [record('M4', 'svc-a', 15, 'ANOMALOUS'), record('M4', 'svc-a', 60), record('M4', 'svc-b', 15),
                record('M4', 'svc-b', 60, 'ANOMALOUS')]
        ep = self.episode('ep-c', recs, [{'step_id': 'a', 'target': 'svc-a', 'applied_at': at(20), 'removed_at': at(44)},
                                         {'step_id': 'b', 'target': 'svc-b', 'applied_at': at(62), 'removed_at': at(70)}])
        rec = md.episode_agreement(ep)
        self.assertEqual([(f['step_id'], f['target']) for f in rec['faults']], [('a', 'svc-a'), ('b', 'svc-b')])
        m4 = rec['streams']['M4']
        self.assertEqual((m4['agree'], m4['disagree'], m4['verdict']), (4, 0, 'DETECTED'))

    # ---- a queue fault (recorded: F07, campaign-20261207T150212Z ep-abd593e045c0c97c001f, target svc-011 = the consumer
    # of queue-001 through its slot q0, technology queue.kafka; no model scored svc-011, every stream was NO_TARGET_WINDOWS)
    def world(self, queues=({'name': 'queue-001', 'producer': 'svc-p', 'consumer': 'svc-c', 'backing_resource': ''},),
              slots=(('svc-c', 'q0', 'queue-001'), ('svc-p', 'q0', 'queue-001'))):
        import base64
        import hashlib

        def b64(o):
            return base64.b64encode(json.dumps(o).encode()).decode()
        services = {}
        for svc, slot, q in slots:
            services.setdefault(svc, []).append({'slot': slot, 'target': q})
        doc = {'WorldBundleSHA256': 'w' * 64, 'WorldFiles': {
            'world_truth.json': b64({'topology': {'queues': list(queues)}}),
            'private/slot_map.json': b64({'services': [{'service': s, 'slots': {'calls': [], 'routes': [], 'queues': q,
                                                                                  'datastores': []}} for s, q in services.items()]})}}
        d = os.path.join(self.d, 'store', 'runs', 'x', 'state', 'run', 'world-artifacts', 'worlds')
        os.makedirs(d, exist_ok=True)
        p = os.path.join(d, 'materialized-%s.json' % ('0' * 64))
        with open(p, 'w') as f:
            json.dump(doc, f)
        with open(p, 'rb') as f:
            return p, hashlib.sha256(f.read()).hexdigest()

    def queue_episode(self, ep='ep-q', files=None, recs=None):
        recs = recs if recs is not None else [
            record('M1', 'svc-p', 0), record('M1', 'svc-p', 15, 'ANOMALOUS'), record('M1', 'svc-p', 30, 'ANOMALOUS'),
            record('M1', 'svc-p', 45), record('M1', 'svc-x', 30, 'ANOMALOUS')]
        if files is None:
            p, sha = self.world()
            files = [{'path': '/x/EPISODE.json', 'sha256': '1' * 64}, {'path': p, 'sha256': sha}]
        step = {'step_id': 'a', 'family': 'F07', 'mechanism': 'QUEUE_CONSUMER_SLOWDOWN', 'target': 'svc-c', 'applied_at': at(20),
                'removed_at': at(44), 'technology_evidence': {'service': 'svc-c', 'slot': 'q0', 'technology': 'queue.kafka'}}
        return self.episode(ep, recs, [step], files=files)

    def test_a_queue_fault_counts_the_windows_of_the_queues_producer_and_consumer(self):
        rec = md.episode_agreement(self.queue_episode())
        f = rec['faults'][0]
        self.assertEqual((f['target'], f['target_services'], f['target_services_source']),
                         ('svc-c', ['svc-c', 'svc-p'], 'QUEUE_ENDPOINTS:queue-001'))
        m1 = rec['streams']['M1']
        self.assertEqual((m1['agree'], m1['disagree'], m1['verdict']), (4, 0, 'DETECTED'))

    def test_a_queue_fault_whose_world_cannot_be_read_keeps_its_target_and_says_why(self):
        p, sha = self.world()
        for name, files in (('no world', [{'path': '/x/EPISODE.json', 'sha256': '1' * 64}]),
                            ('digest', [{'path': p, 'sha256': 'f' * 64}])):
            with self.subTest(name):
                rec = md.episode_agreement(self.queue_episode('ep-q-' + name.replace(' ', '-'), files=files))
                f = rec['faults'][0]
                self.assertEqual(f['target_services'], ['svc-c'])
                self.assertTrue(f['target_services_source'].startswith('TARGET (queue endpoints unresolved:'), f)
                self.assertEqual(rec['streams']['M1']['verdict'], 'NO_TARGET_WINDOWS')

    def test_a_service_fault_counts_only_its_target(self):
        rec = md.episode_agreement(self.standard())
        self.assertEqual((rec['faults'][0]['target_services'], rec['faults'][0]['target_services_source']), (['svc-a'], 'TARGET'))

    # ---- detection and false-alarm rates, and why a stream abstained
    def test_each_stream_reports_detection_and_false_alarm_rates_and_its_not_scoreable_reasons(self):
        recs = [record('M1', 'svc-a', 0, 'ANOMALOUS'), record('M1', 'svc-a', 60), record('M1', 'svc-a', 75),   # healthy: 1 FA of 3
                record('M1', 'svc-a', 15, 'ANOMALOUS'), record('M1', 'svc-a', 30),                             # fault: 1 of 2
                record('M5-D01', 'svc-a', 15, status='NOT_SCOREABLE')]
        summary = {'streams': {'M1': {'reasons': {'INSUFFICIENT_HISTORY': 3}}, 'M5-D01': {'reasons': {'NO_THRESHOLD': 7}}}}
        ep = self.episode('ep-r', recs, [{'step_id': 'a', 'target': 'svc-a', 'applied_at': at(20), 'removed_at': at(44)}],
                          summary=summary)
        s = md.episode_agreement(ep)['streams']
        m1 = s['M1']
        self.assertEqual((m1['fault_windows_judged'], m1['fault_alarms'], m1['detection_rate']), (2, 1, 0.5))
        self.assertEqual((m1['healthy_windows_judged'], m1['false_alarms'], m1['false_alarm_rate']), (3, 1, round(1 / 3, 6)))
        self.assertEqual(m1['not_scoreable_reasons'], {'INSUFFICIENT_HISTORY': 3})
        m5 = s['M5-D01']
        self.assertEqual((m5['detection_rate'], m5['false_alarm_rate'], m5['not_scoreable_reasons']), (None, None, {'NO_THRESHOLD': 7}))
        md.write_episode_agreement(ep)
        doc = md.campaign_agreement(self.d)
        t = doc['streams']
        self.assertEqual((t['M1']['fault_windows_judged'], t['M1']['fault_alarms'], t['M1']['detection_rate'],
                          t['M1']['healthy_windows_judged'], t['M1']['false_alarms'], t['M1']['false_alarm_rate']),
                         (2, 1, 0.5, 3, 1, round(1 / 3, 6)))
        self.assertEqual(t['M5-D01']['not_scoreable_reasons'], {'NO_THRESHOLD': 7})
        self.assertEqual(md.summary_line(doc), 'M1 3/5 (60.0%) detection 1/2 (50.0%) false alarm 1/3 (33.3%), '
                                               'M5-D01 0/0 (abstained: NO_THRESHOLD 7)')

    def test_an_episode_without_score_records_has_no_stream(self):
        ep = self.episode('ep-n', [], [{'step_id': 'a', 'target': 'svc-a', 'applied_at': at(20), 'removed_at': at(44)}])
        rec = md.episode_agreement(ep)
        self.assertEqual((rec['streams'], rec['status']), ({}, 'NO_SCORE_RECORDS'))

    def test_the_cli_writes_the_episode_record(self):
        import contextlib
        import io
        ep = self.standard()
        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(md.main(['--agreement-episode', ep]), 0)
        self.assertTrue(os.path.isfile(os.path.join(ep, 'eval-seq', md.AGREEMENT_FILE)))
        self.assertIn('M1 4/4 (100.0%)', out.getvalue())
        with contextlib.redirect_stderr(io.StringIO()), contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(md.main(['--agreement-episode', os.path.join(self.run, 'nope')]), 2)

    # ---- the campaign
    def campaign(self):
        md.write_episode_agreement(self.standard('ep-1'))
        recs = [record('M1', 'svc-a', 0, 'ANOMALOUS'), record('M1', 'svc-a', 15), record('M3', 'svc-a', 15, 'ANOMALOUS'),
                record('M5-D01', 'svc-a', 15, status='NOT_SCOREABLE')]
        md.write_episode_agreement(self.episode('ep-2', recs, [{'step_id': 'a', 'target': 'svc-a', 'applied_at': at(20), 'removed_at': at(44)}]))
        self.episode('ep-3', [], [], evaluation=False)          # sealed, never evaluated: no record
        with open(os.path.join(self.run, 'SUMMARY.brain.json'), 'w') as f:
            json.dump({'episodes': [{'episode_id': e} for e in ('ep-1', 'ep-2', 'ep-3', 'ep-4')]}, f)
        return self.d

    def test_the_campaign_aggregate_sums_every_episode_per_stream(self):
        doc = md.campaign_agreement(self.campaign())
        self.assertEqual((doc['schema'], doc['plane'], doc['campaign_id']), (md.CAMPAIGN_SCHEMA, 'EVALUATOR', os.path.basename(self.d)))
        self.assertTrue(common.verify_stamp(doc))
        t = doc['streams']
        self.assertEqual((t['M1']['agree'], t['M1']['disagree'], t['M1']['abstained'], t['M1']['episodes']), (4, 2, 0, 2))
        self.assertEqual(t['M1']['agreement_rate'], round(4 / 6, 6))
        self.assertEqual(t['M1']['verdicts'], {'DETECTED': 1, 'MISSED': 1})
        self.assertEqual((t['M3']['agree'], t['M3']['disagree'], t['M3']['verdicts']), (2, 3, {'DETECTED': 1, 'MISSED': 1}))
        self.assertEqual((t['M5-D01']['abstained'], t['M5-D01']['agreement_rate'], t['M5-D01']['verdicts']), (3, None, {'ABSTAINED': 2}))
        self.assertEqual({e['episode_id']: e['status'] for e in doc['episodes']},
                         {'ep-1': 'COUNTED', 'ep-2': 'COUNTED', 'ep-3': 'NO_RECORD', 'ep-4': 'NO_RECORD'})
        self.assertEqual(md.summary_line(doc), 'M1 4/6 (66.7%) detection 2/3 (66.7%) false alarm 1/3 (33.3%), '
                                               'M3 2/5 (40.0%) detection 1/3 (33.3%) false alarm 1/2 (50.0%), M5-D01 0/0 (abstained)')

    def test_a_record_that_does_not_verify_is_not_counted(self):
        d = self.campaign()
        p = os.path.join(self.run, 'ep-2', 'eval-seq', md.AGREEMENT_FILE)
        os.chmod(p, 0o600)
        doc = common.read_json(p)
        doc['streams']['M1']['agree'] = 99
        with open(p, 'w') as f:
            json.dump(doc, f)
        out = md.campaign_agreement(d)
        self.assertEqual({e['episode_id']: e['status'] for e in out['episodes']}['ep-2'], 'INVALID_RECORD')
        self.assertEqual(out['streams']['M1']['agree'], 4)

    def test_the_campaign_file_is_replaced_whole_on_each_recompute(self):
        import contextlib
        import io
        d = self.campaign()
        path = md.write_campaign_agreement(d)
        self.assertEqual(path, os.path.join(d, md.CAMPAIGN_FILE))
        self.assertEqual(os.stat(path).st_mode & 0o777, 0o444)
        self.assertEqual(common.read_json(path)['streams']['M1']['episodes'], 2)
        md.write_episode_agreement(self.standard('ep-5'))
        md.write_campaign_agreement(d)
        self.assertEqual(common.read_json(path)['streams']['M1']['episodes'], 3, 'an episode added since is counted')
        self.assertEqual([n for n in os.listdir(d) if n.startswith('.')], [], 'no temporary file is left')
        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(md.main(['--agreement-campaign', d]), 0)
        self.assertIn('Model agreement: M1 ', out.getvalue())

    def test_without_a_post_seal_run_the_campaign_is_refused(self):
        with self.assertRaises(md.AgreementRefused):
            md.campaign_agreement(os.path.join(self.d, 'nothing-here'))


if __name__ == '__main__':
    unittest.main(verbosity=0)
