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


class PodCrashEffect(unittest.TestCase):
    """The plane rule over a recorded episode: the crashed UID deleted and a new-UID pod of the same Deployment Ready at
    removed_at, inside [applied_at, removed_at] -> OBSERVED with no failed call."""
    EP = 'ep-0000000000000000c0de'
    CRASHED, NEW = 'de77e38c-0000-0000-0000-000000000001', '593334aa-0000-0000-0000-000000000002'

    def episode(self, pods, journal=None, effect='NOT_OBSERVED'):
        d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, d)
        st = os.path.join(d, 'runs', self.EP, 'state')
        os.makedirs(os.path.join(st, 'run', 'journal', self.EP))
        os.makedirs(os.path.join(st, 'run', 'logs', 'episodes'))
        j = {'actuation': 'APPLIED', 'target_identity': self.CRASHED, 'target_identity_known': True,
             'applied_at': '2026-12-08T04:50:40.473634654Z', 'removed_at': '2026-12-08T04:50:43Z', 'recovery': 'RECOVERED'}
        j.update(journal or {})
        with open(os.path.join(st, 'run', 'journal', self.EP, 'F-POD-CRASH.json'), 'w') as f:
            json.dump(j, f)
        with open(os.path.join(st, 'run', 'logs', 'episodes', 'episode-x-phase-final-log-capture-diagnostics.json'), 'w') as f:
            json.dump({'pods': pods}, f)
        with open(os.path.join(st, 'experiment.log'), 'w') as f:
            f.write('scenario: E2\nfault\tF-POD-CRASH\tCONTROLLER_RECONCILE\tAPPLIED\t%s\tRECOVERY_NOT_OBSERVED\n' % effect)
        return d

    def judge(self, d):
        out = os.path.join(d, 'out')
        with open(os.devnull, 'w') as null:
            old, sys.stdout = sys.stdout, null
            try:
                self.assertEqual(rr.main(['pod-crash-effect', '--store', d, '--out', out]), 0)
            finally:
                sys.stdout = old
        with open(os.path.join(out, 'POD-CRASH-EFFECT.json')) as f:
            return json.load(f)['episodes']

    def test_a_replaced_pod_is_observed_without_a_failed_call(self):
        rows = self.judge(self.episode([
            {'name': 'svc-001-54b8f4fb56-kx52n', 'uid': self.CRASHED, 'deleted': True},
            {'name': 'svc-001-54b8f4fb56-tk7h5', 'uid': self.NEW},
            {'name': 'svc-002-6c9d8f7b5d-aaaaa', 'uid': 'other'}]))
        self.assertEqual(len(rows), 1)
        self.assertEqual((rows[0]['recorded_effect'], rows[0]['plane_effect']), ('NOT_OBSERVED', 'OBSERVED'))
        self.assertEqual(rows[0]['replacement_uids'], [self.NEW])

    def test_no_replacement_or_no_termination_is_not_observed(self):
        only_crashed = [{'name': 'svc-001-54b8f4fb56-kx52n', 'uid': self.CRASHED, 'deleted': True},
                        {'name': 'svc-002-6c9d8f7b5d-aaaaa', 'uid': 'other'}]
        still_running = [{'name': 'svc-001-54b8f4fb56-kx52n', 'uid': self.CRASHED},
                         {'name': 'svc-001-54b8f4fb56-tk7h5', 'uid': self.NEW}]
        for pods, journal in ((only_crashed, None), (still_running, None),
                              (only_crashed[:1] + still_running[1:], {'removed_at': None}),
                              (only_crashed[:1] + still_running[1:], {'actuation': 'NOT_APPLIED'})):
            self.assertEqual(self.judge(self.episode(pods, journal))[0]['plane_effect'], 'NOT_OBSERVED', (pods, journal))



class CompoundMemberEffect(unittest.TestCase):
    """A member whose target an ODYS remediation replaced is OBSERVED on its original instance when the sealed live
    decisions carry evidence of it (the service, or a caller's call slot to it) inside [applied_at, remediation at)."""
    EP = 'ep-0000000000000000c0mp'

    def store(self, evidence, cutoff='2026-12-08T12:09:52.000Z'):
        import base64
        d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, d)
        run = os.path.join(d, 'runs', self.EP)
        os.makedirs(os.path.join(run, 'state', 'run', 'journal', self.EP))
        os.makedirs(os.path.join(run, 'state', 'run', 'world-artifacts', 'worlds'))
        os.makedirs(os.path.join(run, 'inputs'))
        with open(os.path.join(run, 'state', 'run', 'journal', self.EP, 'F-ERROR-RATE.json'), 'w') as f:
            json.dump({'fault_id': 'F-ERROR-RATE', 'applied_at': '2026-12-08T12:09:40.59Z', 'recovery': 'RECOVERED',
                       'replaced_by_remediation': {'decision_id': 'gov:dec-1', 'at': '2026-12-08T12:11:31Z'}}, f)
        with open(os.path.join(run, 'inputs', 'targets.json'), 'w') as f:
            json.dump({'episode': {'faults': {'F-ERROR-RATE': {'service': 'svc-002'}}}}, f)
        cfg = 'calls:\n    - target: svc-007\n      kind: sync\n    - target: svc-002\n      kind: sync\n'
        with open(os.path.join(run, 'state', 'run', 'world-artifacts', 'worlds', 'materialized-x.json'), 'w') as f:
            json.dump({'WorldFiles': {'configs/svc-010.yaml': base64.b64encode(cfg.encode()).decode()}}, f)
        with open(os.path.join(run, 'state', 'experiment.log'), 'w') as f:
            f.write('fault\tF-ERROR-RATE\tTARGET_NATIVE_TTL\tAPPLIED\tUNVERIFIABLE\tRECOVERY_NOT_OBSERVED\n')
        psr = os.path.join(d, 'post-seal')
        tick = os.path.join(psr, 'campaign-x', 'live', self.EP, '0007', 'brain')
        os.makedirs(tick)
        with open(os.path.join(tick, 'decision.json'), 'w') as f:
            json.dump({'decision_id': 'dec-7', 'data_cutoff': cutoff, 'evidence': [{'summary': evidence}]}, f)
        out = os.path.join(d, 'out')
        with open(os.devnull, 'w') as null:
            old, sys.stdout = sys.stdout, null
            try:
                self.assertEqual(rr.main(['compound-member-effect', '--store', d, '--post-seal-root', psr, '--out', out]), 0)
            finally:
                sys.stdout = old
        with open(os.path.join(out, 'COMPOUND-MEMBER-EFFECT.json')) as f:
            return json.load(f)['members']

    def test_a_caller_slot_to_the_service_before_the_restart_is_its_effect(self):
        m = self.store('downstream-call failure ratio svc-010[c1] confirmed above its baseline band at T (baseline 0)')
        self.assertEqual([(x['recorded']['effect'], x['replayed_effect']) for x in m], [('UNVERIFIABLE', 'OBSERVED')])

    def test_the_service_itself_named_with_a_slot_suffix_counts(self):
        self.assertEqual(self.store('queue depth svc-002[q0]: baseline 0 -> 11, 2 of 2 points (STRONG)')[0]['replayed_effect'],
                         'OBSERVED')

    def test_another_slot_another_service_or_after_the_restart_stays_unverifiable(self):
        for txt, cut in (('downstream-call failure ratio svc-010[c0] confirmed above its baseline band', None),
                         ('HTTP 5xx ratio svc-0021 confirmed above its baseline band', None),
                         ('HTTP 5xx ratio svc-002 confirmed above its baseline band', '2026-12-08T12:11:40.000Z')):
            got = self.store(txt, **({'cutoff': cut} if cut else {}))[0]['replayed_effect']
            self.assertEqual(got, 'UNVERIFIABLE', (txt, cut))


if __name__ == '__main__':
    unittest.main()
