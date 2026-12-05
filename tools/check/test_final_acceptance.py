"""Tests of tools/check/final_acceptance.py: which launches of a ledger are replayed, and its refusals. SYNTHETIC ledger only.

    python3 -I -B tools/check/test_final_acceptance.py
"""
import contextlib
import io
import json
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import final_acceptance as fa  # noqa: E402


class Launches(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='final-acc-')
        self.ledger = os.path.join(self.d, 'L.jsonl')
        ep = lambda key, result, seal: {'key': key, 'episode_id': 'ep-' + key, 'episode_result': result, 'seal_sha256': seal}   # noqa: E731
        with open(self.ledger, 'w') as f:
            f.write(''.join(json.dumps(e) + '\n' for e in (
                {'event': 'CAMPAIGN_START', 'scenarios': ['F03', 'F08', 'F01', 'IC-1']},
                {'event': 'SCENARIO', 'scenario': 'F03', 'campaign_id': 'c-1', 'campaign_record': '/s/factory/A/campaign/CAMPAIGN.json', 'episodes': [ep('f03', 'VALID_EPISODE', 'a' * 64)]},
                {'event': 'ODYS_POST_SEAL', 'scenario': 'F03', 'rc': 0},
                {'event': 'SCENARIO', 'scenario': 'F08', 'campaign_id': 'c-2', 'campaign_record': '/s/factory/B/campaign/CAMPAIGN.json', 'episodes': [ep('f08', 'INVALID_EPISODE', 'b' * 64)]},
                {'event': 'SCENARIO', 'scenario': 'F01', 'campaign_id': 'c-3', 'campaign_record': '/s/factory/C/campaign/CAMPAIGN.json',
                 'episodes': [{'key': 'f01', 'episode_id': 'ep-x', 'episode_result': None, 'result': 'BLOCKED', 'seal_sha256': None}]},
                {'event': 'CAMPAIGN_STOP', 'reason': ['x']})))

    def tearDown(self):
        shutil.rmtree(self.d)

    def test_prune_removes_only_the_evidence_pack_and_the_run(self):
        # the merged evaluator writes inside run/; there are no separate eval-seq2 trees to prune
        self.assertEqual(fa.BULKY, ('evidence', 'run'))

    def test_only_a_launch_with_a_sealed_valid_episode_is_replayed_and_the_others_say_why(self):
        got = fa.launches(self.ledger)
        self.assertEqual([(s, cid, ok) for s, cid, _, _, ok, _ in got], [('F03', 'c-1', True), ('F08', 'c-2', False), ('F01', 'c-3', False)])
        self.assertEqual(got[0][3], os.path.join(self.d, 'c-1'), 'the recorded outputs are beside the ledger')
        self.assertEqual((got[1][5], got[2][5]), ('no sealed VALID episode: f08 INVALID_EPISODE', 'no sealed VALID episode: f01 BLOCKED'))

    def test_what_was_planned_and_never_launched_is_named_and_the_verdict_cannot_be_read_as_more(self):
        self.assertEqual(fa.plan_of(self.ledger), (['IC-1'], {'event': 'CAMPAIGN_STOP', 'reason': ['x']}))
        self.assertEqual(fa.verdict_of({'PASS': 5}), 'ALL STEPS PASSED')
        v = fa.verdict_of({'PASS': 5, 'NOT REPLAYED': 2, 'NOT LAUNCHED': 1})
        self.assertNotIn('ALL STEPS PASSED', v)
        self.assertEqual(v, 'EVERY STEP THAT RAN PASSED; 2 launch(es) NOT REPLAYED and 1 scenario(s) NOT LAUNCHED: listed, never counted as passed')
        for bad in ({'PASS': 5, 'FAIL': 1}, {'PASS': 5, 'NOT RUN': 1}, {'FAIL': 1, 'NOT REPLAYED': 2}):
            self.assertEqual(fa.verdict_of(bad), 'NOT ALL STEPS PASSED')

    def test_the_output_is_never_inside_a_store_or_recorded_outputs(self):
        os.makedirs(os.path.join(self.d, 'store'))
        open(os.path.join(self.d, 'store', 'WRITER.lock'), 'w').close()
        os.makedirs(os.path.join(self.d, 'recorded'))
        open(os.path.join(self.d, 'recorded', 'X-LEDGER.jsonl'), 'w').close()
        def started(*a, **k):                # without the refusal the runner would start a real acceptance run: fail at once instead
            raise AssertionError('the acceptance run was started')

        real, fa.run = fa.run, started
        try:
            for out in (os.path.join(self.d, 'store', 'acc'), os.path.join(self.d, 'recorded', 'c-1', 'acc')):
                buf = io.StringIO()
                with contextlib.redirect_stdout(buf):
                    self.assertEqual(fa.main(['--out', out, self.ledger]), 2)
                self.assertIn('refused: --out:', buf.getvalue())
                self.assertFalse(os.path.exists(out))
        finally:
            fa.run = real

    def test_it_refuses_an_existing_output_directory_and_one_inside_the_repository(self):
        for out in (self.d, os.path.join(fa.REPO, 'acceptance-out-never-created')):
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                self.assertEqual(fa.main(['--out', out, self.ledger]), 2)
            self.assertIn('refused:', buf.getvalue())
        self.assertFalse(os.path.exists(os.path.join(fa.REPO, 'acceptance-out-never-created')))


if __name__ == '__main__':
    unittest.main(verbosity=0)
