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


class LiveTruthExpectedAction(unittest.TestCase):
    """score-live re-derives each recorded step's expected action by this checkout's evaluator rule
    (decision_eval.expected_action): a provider-latency escalation (F05, F09) is the expected action on the faulted service;
    a family with a catalogued cluster action keeps it; without the family or catalogued remediation the recorded value stays."""

    def setUp(self):
        self.psr = tempfile.mkdtemp(prefix='rr-live-truth-')
        self.addCleanup(shutil.rmtree, self.psr)

    def record(self, family, rem, recorded, target='svc-002'):
        p = os.path.join(self.psr, CID, 'run', EP, 'eval-seq', 'SEQUENCE-EVALUATION.json')
        os.makedirs(os.path.dirname(p), exist_ok=True)
        exp = [{'step_id': 'a', 'catalogued_remediation': rem, 'expected_action': recorded, 'target': target}]
        with open(p, 'w') as f:
            json.dump({'truth': {'onset_at': '2026-12-07T16:48:13.5Z', 'removed_at': '2026-12-07T16:58:13Z',
                                 'steps': [{'step_id': 'a', 'family': family, 'target': target}]},
                       'decisions': [{'action': {'expected': exp}}]}, f)
        return rr.live_truth(self.psr, os.path.join(self.psr, 'no-store'), CID, EP)

    def test_provider_latency_escalation_is_expected(self):
        for fam in ('F05', 'F09'):
            with self.subTest(fam):
                t = self.record(fam, 'none', None)
                self.assertEqual((t['expected'], t['targets'], t['source']), ([['escalate', 'svc-002']], ['svc-002'], 'SEQUENCE-EVALUATION'))

    def test_cluster_actions_are_kept_and_nothing_else_expects_an_escalation(self):
        for fam, rem, want in (('F03', 'restart_workload', [['restart', 'svc-002']]), ('F06', 'rollout_undo', [['rollback', 'svc-002']]),
                               ('F04', 'terminate_db_connections', [['terminate_db_connections', 'svc-002']]), ('F01', 'platform_self_heal', [])):
            with self.subTest(fam):
                self.assertEqual(self.record(fam, rem, None)['expected'], want)

    def test_an_entry_without_family_or_catalogue_keeps_its_recorded_action(self):
        self.assertEqual(self.record(None, 'none', 'restart')['expected'], [['restart', 'svc-002']])
        self.assertEqual(self.record('F05', 'unknown-remediation', None)['expected'], [])


if __name__ == '__main__':
    unittest.main()
