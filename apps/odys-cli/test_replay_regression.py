"""Tests of apps/odys-cli/replay_regression.py conformance (re-scoring conformance into a NEW directory) on a synthetic store
and post-seal root. No lab store is read and conform.py is not launched (a double records its argv and writes its record).

    python3 -I -B apps/odys-cli/test_replay_regression.py
"""
import argparse
import json
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import replay_regression as rr  # noqa: E402

CID, EP = 'campaign-20261207T134034Z', 'ep-acede9eeeb269797938b'


class Conformance(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='rr-conform-')
        self.store, self.psr = os.path.join(self.d, 'store'), os.path.join(self.d, 'post-seal')
        os.makedirs(os.path.join(self.store, 'campaigns', CID))
        with open(os.path.join(self.store, 'campaigns', CID, 'CAMPAIGN.json'), 'w') as f:
            json.dump({'clusters': [{'name': 'odys-local', 'store': self.store}],
                       'episodes': [{'episode_id': EP, 'result': 'VALID_EPISODE', 'scenario': 'F02'}]}, f)
        self.recorded = os.path.join(self.psr, CID, 'run', EP, 'CONFORMANCE.json')
        os.makedirs(os.path.dirname(self.recorded))
        os.makedirs(os.path.join(self.psr, CID, 'evidence'))
        with open(self.recorded, 'w') as f:
            json.dump({'result': 'UNAVAILABLE', 'steps_checked': 0, 'reason': 'verdict dec-x was made under policy a, not b'}, f)

    def tearDown(self):
        shutil.rmtree(self.d)

    def args(self, out, **kw):
        return argparse.Namespace(**dict(dict(out=out, store=self.store, post_seal_root=self.psr, campaign=None, policy=None,
                                              timeout_s=60), **kw))

    def double(self, calls):
        def launch(argv):
            calls.append(argv)
            with open(argv[argv.index('--write') + 1], 'w') as f:
                json.dump({'result': 'PASS', 'steps_checked': 38, 'violations': []}, f)
            return 0
        return launch

    def test_the_recorded_journals_are_re_scored_into_a_new_directory(self):
        out, calls = os.path.join(self.d, 'rescore'), []
        with open(self.recorded) as f:
            before = f.read()
        self.assertEqual(rr.cmd_conformance(self.args(out, policy='/p/policy.json'), launch=self.double(calls)), 0)
        argv = calls[0]
        self.assertEqual(argv[3:7], [rr.CONFORM_PY, 'check', '--episode', EP])
        self.assertEqual(argv[argv.index('--post-seal') + 1], os.path.join(self.psr, CID))
        self.assertEqual(argv[argv.index('--write') + 1], os.path.join(out, CID, 'run', EP, 'CONFORMANCE.json'))
        self.assertIn('--stop', argv)
        self.assertEqual(argv[-2:], ['--policy', '/p/policy.json'])
        with open(self.recorded) as f:
            self.assertEqual(f.read(), before, 'the recorded record is never written')
        with open(os.path.join(out, 'CONFORMANCE-RESCORE.json')) as f:
            doc = json.load(f)
        self.assertEqual([(r['recorded']['result'], r['rescored']['result']) for r in doc['episodes']], [('UNAVAILABLE', 'PASS')])

    def test_re_scoring_inside_the_recorded_evidence_or_over_a_record_is_refused(self):
        for out in (os.path.join(self.psr, CID), self.psr, os.path.join(self.store, 'x')):
            with self.subTest(out=out), self.assertRaises(SystemExit):
                rr.cmd_conformance(self.args(out), launch=self.double([]))
        out = os.path.join(self.d, 'again')
        rr.cmd_conformance(self.args(out), launch=self.double([]))
        with self.assertRaises(SystemExit):
            rr.cmd_conformance(self.args(out), launch=self.double([]))


if __name__ == '__main__':
    unittest.main()
