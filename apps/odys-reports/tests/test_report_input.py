"""The Brain-safe input of an incident report: which files are read, how they are verified, and the bundle handed to the
template and the LLM (stdlib only).

    python3 -I -B apps/odys-reports/tests/test_report_input.py
"""
import json
import os
import shutil
import sys
import tempfile
import unittest

TESTS = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(TESTS))
sys.path.insert(0, TESTS)
import fixture  # noqa: E402
import report_input as ri  # noqa: E402


class Inputs(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.out = fixture.build(os.path.join(self.d, 'campaign-x'))

    def tearDown(self):
        shutil.rmtree(self.d)

    def test_each_decision_is_read_with_its_sequence_and_verdict(self):
        items = ri.load_episode(self.out, fixture.EP)
        self.assertEqual([i['index'] for i in items], [0, 1, 2])
        for i in items:
            self.assertEqual(i['problems'], [])
            files = [x['file'] for x in i['inputs']]
            self.assertEqual(files, ['run/%s/brain/sequence.json' % fixture.EP, 'run/%s/brain/d%03d/decision.json' % (fixture.EP, i['index']),
                                     'run/%s/governance-seq/d%03d/VERDICT.json' % (fixture.EP, i['index'])])
            self.assertEqual([x['schema'] for x in i['inputs']], ['odys.decision.sequence.v1', 'odys.decision.v2', 'odys.governance.verdict.v1'])
            for f in files:
                self.assertTrue(ri.brain_safe(f), f)

    def test_only_brain_safe_paths_are_admitted(self):
        for rel in ('run/%s/SCORECARD.json' % fixture.EP, 'run/CAMPAIGN-SCORECARD.json', 'run/%s/eval/EVALUATION.json' % fixture.EP,
                    'evidence/evaluator/SCENARIOS.json', 'run/%s/APPENDED.json' % fixture.EP, 'run/%s/brain/../SCORECARD.json' % fixture.EP,
                    '/etc/passwd', 'run/%s/brain/d000/trace.json' % fixture.EP):
            self.assertFalse(ri.brain_safe(rel), rel)
        with self.assertRaises(ri.NotBrainSafe):
            ri.read_brain_safe(self.out, 'run/%s/SCORECARD.json' % fixture.EP)

    def test_a_tampered_decision_is_refused(self):
        p = os.path.join(self.out, 'run', fixture.EP, 'brain', 'd001', 'decision.json')
        with open(p) as f:
            d = json.load(f)
        d['explanation']['summary'] = 'edited'
        with open(p, 'w') as f:
            json.dump(d, f)
        items = ri.load_episode(self.out, fixture.EP)
        self.assertTrue(any('seal' in x for x in items[1]['problems']), items[1]['problems'])

    def test_a_verdict_of_another_decision_is_not_used(self):
        a = os.path.join(self.out, 'run', fixture.EP, 'governance-seq')
        shutil.copy(os.path.join(a, 'd000', 'VERDICT.json'), os.path.join(a, 'd001', 'VERDICT.json'))
        item = ri.load_episode(self.out, fixture.EP)[1]
        self.assertIsNone(item['verdict'])
        self.assertTrue(any('verdict' in n for n in item['notes']), item['notes'])
        self.assertEqual(item['problems'], [])

    def test_an_episode_without_a_sequence_has_no_reports(self):
        with self.assertRaises(ri.NoDecisions):
            ri.load_episode(self.out, 'ep-00000000000000000000')


class Bundle(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.d = tempfile.mkdtemp()
        cls.items = ri.load_episode(fixture.build(os.path.join(cls.d, 'c')), fixture.EP)
        cls.b = ri.build_bundle(cls.items[1])

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.d)

    def test_the_bundle_holds_the_decision_its_explanation_bundle_the_verdict_and_the_outcome(self):
        b = self.b
        self.assertEqual(b['schema'], 'odys.incident-report.input.v1')
        self.assertEqual(b['decision']['decision_id'], 'dec-test-rev2-d1')
        self.assertEqual(b['decision']['confidence']['value'], 0.8)
        self.assertEqual(b['explanation_bundle']['deploy_risk']['level'], 'MEDIUM')
        self.assertEqual(b['governance']['result'], 'REFUSED')
        self.assertEqual(b['governance']['refusals'][0]['rule'], 'APPROVAL_REQUIRED')
        self.assertEqual(b['recovery']['sequence']['final_reason'], 'REASSESSMENT_BUDGET_EXHAUSTED')
        self.assertEqual([x['index'] for x in b['recovery']['sequence']['later_decisions']], [2])
        ids = [e['id'] for e in b['evidence']]
        self.assertEqual(ids, ['ev-1', 'ev-2', 'ev-3', 'ev-4', 'governance:verdict', 'recovery:outcome'])

    def test_the_bundle_names_no_path_hash_pointer_or_source_identity(self):
        text = json.dumps(self.b)
        for word in ('sha256', 'json_pointer', 'source_git_sha', '/metrics/', self.d, 'idempotency_key', 'ledger', 'brainview'):
            self.assertNotIn(word, text)

    def test_numbers_are_rounded_once_by_odys_to_three_decimals(self):
        self.assertEqual(ri.rounded({'a': 0.7333333333, 'b': [1.0005, 2], 'c': True}), {'a': 0.733, 'b': [1.0, 2], 'c': True})

    def test_derived_durations_are_stated_in_seconds(self):
        self.assertEqual(self.b['derived']['onset_to_cutoff_s'], 30)
        self.assertEqual(self.b['derived']['cutoff_to_decided_s'], 5)

    def test_the_bundle_digest_is_deterministic(self):
        again = ri.build_bundle(ri.load_episode(os.path.join(self.d, 'c'), fixture.EP)[1])
        self.assertEqual(ri.digest(again), ri.digest(self.b))
        self.assertNotEqual(ri.digest(ri.build_bundle(self.items[0])), ri.digest(self.b))


if __name__ == '__main__':
    unittest.main()
