"""Tests of apps/odys-demo/campaign_report.py on a SYNTHETIC ledger and synthetic recorded outputs. No lab store is read.

    python3 -I -B apps/odys-demo/test_campaign_report.py
"""
import json
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import campaign_report as cr  # noqa: E402


def put(path, doc):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, 'w') as f:
        json.dump(doc, f)


class Report(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='campreport-')
        self.root = os.path.join(self.d, 'live-shadow')
        run = os.path.join(self.d, 'store', 'factory', 'R')
        # F03: sealed VALID episode with a journalled fault, score records, Brain summary and both evaluations
        put(os.path.join(run, 'campaign', 'episodes', 'f03', 'a1', 'run', 'state', 'run', 'journal', 'ep-1', 'F-ERROR-RATE.json'),
            {'fixture': 'SYNTHETIC', 'fault_id': 'F-ERROR-RATE', 'provider_ref': 'deployments/svc-a', 'applied_at': '2026-11-20T16:00:20Z', 'removed_at': '2026-11-20T16:00:44Z'})
        c1 = os.path.join(self.root, 'c-1')
        put(os.path.join(c1, 'run', 'ep-1', 'models', 'scores', 'r1_M4.json'),
            {'fixture': 'SYNTHETIC', 'stream': {'stream_id': 'M4'}, 'status': 'SCORED', 'verdict': 'ANOMALOUS', 'score': 2.0, 'threshold': {'value': 1.0},
             'binding': {'subject': {'id': 'svc-a'}, 'window': {'from': '2026-11-20T16:00:30Z', 'to': '2026-11-20T16:00:45Z'}}})
        put(os.path.join(c1, 'run', 'SUMMARY.brain.json'), {'source_git_sha': 'a' * 40, 'episodes': [
            {'episode_id': 'ep-1', 'n_decisions': 11, 'final_reason': 'SYMPTOMS_RESOLVED', 'view': {'used': '5s'},
             'models_summary': {'streams': {'M4': {'status_counts': {'SCORED': 1}}}}}]})
        put(os.path.join(c1, 'run', 'evaluator', 'SEQUENCE-SUMMARY.5s.json'), {'episodes_detail': [
            {'episode_id': 'ep-1', 'overall': 'PARTIAL', 'recovered_by': 'EXPERIMENT_SAFETY_RESTORATION', 'brain_credited_for_recovery': False,
             'first_decision': {'detection': 'DETECTED_DURING_FAULT', 'delay_s': 10.3, 'diagnosis': 'MATCH', 'action': 'APPROPRIATE'},
             'trajectory': {'final_diagnosis': 'MATCH'}, 'leakage_ok': True, 'sealed_before_truth': True}]})
        put(os.path.join(c1, 'eval-seq2-2', 'ep-1', 'eval-seq', 'DECISION-EVAL-SEQ-2.2.json'),
            {'outcome': 'PARTIAL', 'reasons': ['DECISION_PARTIAL'], 'detection': {'verdict': 'DETECTED_DURING_FAULT'}, 'blinding': 'NON_BLIND',
             'evaluation_mode': 'RETROSPECTIVE', 'counts': {'action': {'GOOD': 10, 'LAGGED': 1}, 'reasons': {'ACTION_LAGGED': 1}}})
        put(os.path.join(c1, 'run', 'ep-1', 'governance-seq', 'SEQUENCE-GOVERNANCE.json'),
            {'counts': {'dispositions': {'ACTION_ALLOWED': 1, 'NO_ACTION': 2}}, 'executor_factory_calls_run': 0, 'execution': 'NEVER: C0 is not implemented'})
        put(os.path.join(c1, 'episode-science', 'EPISODE-SCIENCE-STEP.json'),
            {'status': 'MISSING', 'error': 'RuntimeError: dataset_provider rc 1', 'episodes': [
                {'lifecycle': 'factory/R/campaign/episodes/f03/a1/lifecycle/EPISODE.json', 'episode_id': None, 'q1': 'MISSING', 'q2': 'MISSING'}]})
        # F08: sealed INVALID episode: no Brain run, no scores
        os.makedirs(os.path.join(run, 'campaign', 'episodes', 'f08', 'a1', 'run', 'state'))
        self.ledger = os.path.join(self.root, 'L.jsonl')
        with open(self.ledger, 'w') as f:
            f.write(''.join(json.dumps(e) + '\n' for e in (
                {'event': 'CAMPAIGN_START', 'at': '2026-11-20T14:48:39Z', 'mode': 'follow-on', 'frozen_odys': 'a' * 40, 'scenarios': ['F03', 'F08', 'IC-1']},
                {'event': 'SCENARIO', 'scenario': 'F03', 'campaign_id': 'c-1', 'run_dir': run, 'guard_breaching_ticks': {'f03': 1},
                 'episodes': [{'key': 'f03', 'episode_id': 'ep-1', 'episode_result': 'VALID_EPISODE', 'result': 'PASS', 'manifestation': 'OBSERVED',
                               'recovery': 'RECOVERED', 'cleanup': 'CLEAN', 'seal_sha256': 's' * 64}]},
                {'event': 'SCENARIO', 'scenario': 'F08', 'campaign_id': 'c-2', 'run_dir': run, 'guard_breaching_ticks': {'f08': 0},
                 'episodes': [{'key': 'f08', 'episode_id': 'ep-2', 'episode_result': 'INVALID_EPISODE', 'result': 'FAIL', 'manifestation': 'UNKNOWN',
                               'recovery': 'UNKNOWN', 'cleanup': 'CLEAN', 'seal_sha256': 't' * 64}]},
                {'event': 'CAMPAIGN_STOP', 'at': '2026-11-20T18:25:35Z', 'reason': ['guard breaching ticks f03 = 1']})))
        self.index = os.path.join(self.d, 'INDEX.json')
        put(self.index, {'requalified_by': {'source_git_sha': 'c' * 40}, 'scenarios': [
            {'requalification': {'episodes': [{'episode_id': 'ep-1', 'q1': 'VALID', 'q2': 'REFUSE', 'q1_reasons': [], 'q2_reasons': ['PROSPECTIVE_REGISTRATION_MISSING']}]}},
            {'requalification': {'episodes': [{'episode_id': 'ep-2', 'q1': 'INVALID', 'q2': 'REFUSE', 'q1_reasons': ['EXECUTION_INVALID_EPISODE'], 'q2_reasons': ['Q1_INVALID']}]}}]})

    def tearDown(self):
        shutil.rmtree(self.d)

    def test_a_stopped_campaign_is_reported_as_stopped_with_what_was_never_launched(self):
        doc = cr.build(self.ledger)
        self.assertEqual(doc['driver_campaign']['terminal_event'], {'event': 'CAMPAIGN_STOP', 'at': '2026-11-20T18:25:35Z', 'reason': ['guard breaching ticks f03 = 1']})
        self.assertEqual((doc['scenarios_never_launched'], doc['driver_campaign']['produced_by_odys_commit']), (['IC-1'], 'a' * 40))
        text = cr.render(doc)
        self.assertIn('**Terminal event: CAMPAIGN_STOP** at 2026-11-20T18:25:35Z, reason `guard breaching ticks f03 = 1`', text)
        self.assertIn('Launched: 2 of 3 planned scenarios. Never launched: IC-1.', text)
        self.assertNotIn('COMPLETE', text)

    def test_science_is_shown_as_recorded_until_a_requalification_is_given(self):
        rows = {r['scenario']: r for r in cr.build(self.ledger)['episodes']}
        self.assertEqual((rows['F03']['science']['q1'], rows['F03']['science']['q2']), ('MISSING', 'MISSING'), 'the record of the time is not improved on')
        self.assertIn('dataset_provider rc 1', rows['F03']['science_step_error_at_the_time'])
        self.assertEqual(rows['F08']['science']['q1'], cr.NA)
        rows = {r['scenario']: r for r in cr.build(self.ledger, index_path=self.index)['episodes']}
        self.assertEqual((rows['F03']['science']['q1'], rows['F03']['science']['q2'], rows['F03']['science']['source']), ('VALID', 'REFUSE', 'requalified by ' + 'c' * 12))
        self.assertEqual((rows['F08']['science']['q1'], rows['F08']['science']['q2']), ('INVALID', 'REFUSE'), 'the INVALID episode stays INVALID and stays in the report')

    def test_the_rows_are_the_recorded_values(self):
        doc = cr.build(self.ledger, index_path=self.index)
        f03, f08 = doc['episodes']
        self.assertEqual((f03['guard_breaching_ticks'], f03['factory']['episode_result'], f03['faults'][0]['cells']), (1, 'VALID_EPISODE', {'M4': '1/1 @25.0s'}))
        b = f03['brain']
        self.assertEqual((b['decisions'], b['first_decision']['delay_s'], b['seq2_2']['outcome'], b['seq2_2']['decision_reasons'], b['governance']['executor_calls']),
                         (11, 10.3, 'PARTIAL', {'ACTION_LAGGED': 1}, 0))
        self.assertIsNone(f08['brain'])
        self.assertEqual(f08['faults'][0]['status'], 'NOT_SCORED')
        text = cr.render(doc)
        self.assertIn('| F03 | 11 | DETECTED_DURING_FAULT at 10.3 s; diagnosis MATCH; action APPROPRIATE | MATCH | PARTIAL | PARTIAL | {"ACTION_LAGGED": 1} |', text)
        self.assertIn('| F08 | no Brain run (INVALID_EPISODE) |', text)
        self.assertIn('| F08 | `ep-2` | INVALID_EPISODE | UNKNOWN | UNKNOWN | CLEAN | 0 | INVALID | REFUSE |', text)
        self.assertIn('Not a detection rate, not a qualification', text)

    def test_a_ledger_without_a_terminal_event_says_so(self):
        with open(self.ledger) as f:
            lines = f.read().splitlines()[:-1]
        with open(self.ledger, 'w') as f:
            f.write('\n'.join(lines) + '\n')
        doc = cr.build(self.ledger)
        self.assertIsNone(doc['driver_campaign']['terminal_event'])
        self.assertIn('NONE RECORDED (the driver may still be running)', cr.render(doc))

    def test_outputs_are_write_once(self):
        md, js = os.path.join(self.d, 'r.md'), os.path.join(self.d, 'r.json')
        self.assertEqual(cr.main(['--ledger', self.ledger, '--out-md', md, '--out-json', js]), 0)
        with open(js) as f:
            self.assertEqual(json.load(f)['plane'], 'EVALUATOR')
        import contextlib
        import io
        with open(md, 'rb') as f:
            first = f.read()
        open(os.path.join(self.root, 'DRIVER-LEDGER.jsonl'), 'w').close()      # what marks the place a driver keeps its ledgers in
        err = io.StringIO()
        with contextlib.redirect_stderr(err), contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(cr.main(['--ledger', self.ledger, '--out-md', md]), 2)                     # refused before the report is built
            self.assertEqual(cr.main(['--ledger', self.ledger, '--out-json', os.path.join(self.root, 'IN-THE-RECORDED-ROOT.json')]), 2)
        self.assertIn('--out-md: %s exists: a new path is required' % md, err.getvalue())
        self.assertFalse(os.path.exists(os.path.join(self.root, 'IN-THE-RECORDED-ROOT.json')))
        with open(md, 'rb') as f:
            self.assertEqual(f.read(), first)

    def test_a_stop_reason_written_as_one_string_is_shown_as_it_is(self):
        """The driver writes its stop reasons as a list. One string must not be spelled out letter by letter."""
        doc = cr.build(self.ledger)
        doc['driver_campaign']['terminal_event'] = {'event': 'CAMPAIGN_STOP', 'at': '2026-11-20T18:25:35Z', 'reason': 'operator stop'}
        self.assertIn('reason `operator stop`', cr.render(doc))
        doc['driver_campaign']['terminal_event']['reason'] = ['guard breaching ticks x = 1', 'second']
        self.assertIn('reason `guard breaching ticks x = 1; second`', cr.render(doc))


if __name__ == '__main__':
    unittest.main(verbosity=0)
