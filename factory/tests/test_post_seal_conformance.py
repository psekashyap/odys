#!/usr/bin/env python3
"""The `conformance` post-seal step (local_env.conformance_step, post_seal, the campaign summary): tools/formal/conform.py
replays the episode's journals after the `run` step and writes CONFORMANCE.json; a violation is shown and never changes
post_seal's status, the episode's result or the campaign's status. Offline: fake step launchers, temporary directories.

  python3 -I -B factory/tests/test_post_seal_conformance.py
"""
import json
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from factory import local_env as le, store as store_mod  # noqa: E402
from factory.connector import engine as eng  # noqa: E402

CID = 'campaign-20270101T000000Z'


def conformance_writer(result, rc, violations=()):
    """A conformance launcher that writes the record conform.py would and exits as it would."""
    seen = []

    def launch(argv, stdout, cwd):
        seen.append(argv)
        path = argv[argv.index('--write') + 1]
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, 'w') as f:
            json.dump({'schema': 'odys.conformance.v1', 'episode_id': argv[argv.index('--episode') + 1], 'result': result,
                       'steps_checked': 3, 'violations': list(violations), 'spec': 'formal/OdysSafety.tla',
                       'checked_at': '2027-01-01T00:00:00Z'}, f)
        return rc
    return launch, seen


VIOLATION = {'step': 2, 'action': 'EngineStart', 'invariant_or_rule': 'NoActionAfterStop', 'detail': 'x'}


class PostSealConformance(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='ps-conformance-')
        self.addCleanup(shutil.rmtree, self.d, True)
        self.store = os.path.join(self.d, 'store')
        os.makedirs(self.store)
        self.root = os.path.join(self.d, 'ps')
        self.order = []

    def steps(self, argv, stdout, cwd):
        """The evidence and run steps: the run step writes the Brain sequence and both scorecards."""
        self.order.append(os.path.basename(argv[3]))
        if argv[3].endswith('pipeline.py'):
            out = argv[argv.index('--out') + 1]
            os.makedirs(os.path.join(out, 'ep-1', 'brain'), exist_ok=True)
            for f in ('ep-1/brain/sequence.json', 'ep-1/SCORECARD.json', 'CAMPAIGN-SCORECARD.json'):
                with open(os.path.join(out, f), 'w') as fh:
                    fh.write('{}')
        return 0

    def report(self, argv, stdout, cwd):
        self.order.append(os.path.basename(argv[3]))
        return 4242

    def post_seal(self, conformance_launch):
        def conf(argv, stdout, cwd):
            self.order.append(os.path.basename(argv[3]))
            return conformance_launch(argv, stdout, cwd)
        return le.post_seal(self.store, self.store, '/r/CAMPAIGN.json', CID, 'ep-1', self.root, launch=self.steps,
                            report_launch=self.report, conformance_launch=conf)

    def test_it_runs_after_run_and_before_the_report_and_writes_conformance_json(self):
        launch, seen = conformance_writer('PASS', 0)
        res = self.post_seal(launch)
        self.assertEqual(self.order, ['evidence_pack.py', 'pipeline.py', 'conform.py', 'incident_report.py'])
        out = le.post_seal_dir(self.root, CID)
        path = os.path.join(out, 'run', 'ep-1', 'CONFORMANCE.json')
        argv = seen[0]
        self.assertEqual(argv[:4], [sys.executable, '-I', '-B', le.CONFORM_PY])
        self.assertEqual(argv[4:11], ['check', '--episode', 'ep-1', '--post-seal', out, '--write', path])
        self.assertEqual([argv[i + 1] for i, a in enumerate(argv) if a == '--stop'], [store_mod.paths(self.store)['stop']] * 2)
        self.assertEqual((res['status'], res['reason']), ('DONE', ''))
        self.assertEqual(res['conformance'], {'status': 'DONE', 'rc': 0, 'result': 'PASS', 'path': path, 'violations': 0,
                                              'log': os.path.join(out, 'logs', 'ep-1.conformance.log')})

    def test_a_violation_is_shown_and_never_changes_the_post_seal_status(self):
        launch, _ = conformance_writer('VIOLATION', 1, [VIOLATION])
        res = self.post_seal(launch)
        self.assertEqual((res['status'], res['step']), ('DONE', None))
        self.assertEqual((res['conformance']['status'], res['conformance']['result'], res['conformance']['violations']),
                         ('DONE', 'VIOLATION', 1))
        self.assertIn('conformance VIOLATION: 1 step(s)', res['reason'])
        self.assertEqual(res['report']['status'], 'STARTED', 'the report step still starts')

    def test_odys_self_telemetry_carries_this_episodes_conformance_after_the_step(self):
        """docs/OBSERVABILITY.md: run-seq flushes ODYS's own telemetry before conformance runs, so post_seal collects it
        again after the step; odys_conformance_violations_total then counts this episode's violation."""
        steps = self.steps

        def with_evidence(argv, stdout, cwd):
            if argv[3].endswith('evidence_pack.py'):
                os.makedirs(argv[argv.index('--out') + 1], exist_ok=True)
            return steps(argv, stdout, cwd)
        self.steps = with_evidence
        launch, _ = conformance_writer('VIOLATION', 1, [VIOLATION])
        res = self.post_seal(launch)
        self.assertEqual((res['status'], res['conformance']['result']), ('DONE', 'VIOLATION'))
        prom = os.path.join(le.post_seal_dir(self.root, CID), 'run', 'self-telemetry', 'odys-self.prom')
        with open(prom) as f:
            lines = [ln for ln in f.read().splitlines() if ln.startswith('odys_conformance_violations_total')]
        self.assertEqual(lines, ['odys_conformance_violations_total 1'])

    def test_a_failing_self_telemetry_refresh_changes_no_post_seal_result(self):
        """The collector runs as a child: one that fails, cannot start or hangs changes nothing."""
        bad = os.path.join(self.d, 'collector.py')
        hang = os.path.join(self.d, 'hang.py')
        for path, body in ((bad, 'import sys\nsys.exit(3)\n'), (hang, 'import time\ntime.sleep(60)\n')):
            with open(path, 'w') as f:
                f.write(body)
        for collector, timeout in ((bad, 30), (os.path.join(self.d, 'missing.py'), 30), (hang, 0.5)):
            with self.subTest(collector=collector):
                self.order = []
                self.addCleanup(setattr, le, 'SELF_OBS', le.SELF_OBS)
                self.addCleanup(setattr, le, 'SELF_OBS_TIMEOUT_S', le.SELF_OBS_TIMEOUT_S)
                le.SELF_OBS, le.SELF_OBS_TIMEOUT_S = collector, timeout
                launch, _ = conformance_writer('PASS', 0)
                res = self.post_seal(launch)
                self.assertEqual((res['status'], res['reason'], res['conformance']['result'], res['report']['status']),
                                 ('DONE', '', 'PASS', 'STARTED'))

    def test_the_decision_path_never_imports_the_collector(self):
        """docs/OBSERVABILITY.md: local_env (which the decision path reaches) launches the collector as a child, never
        imports it, so no module of the decision path reads what the incident reports write (apps/odys-reports/tests/
        test_boundary.py)."""
        import ast
        with open(le.__file__) as f:
            tree = ast.parse(f.read())
        names = {a.name for n in ast.walk(tree) if isinstance(n, (ast.Import, ast.ImportFrom)) for a in n.names}
        self.assertFalse({'self_observability', 'self_metrics', 'self_traces'} & names)
        self.assertEqual(le.SELF_OBS, os.path.join(os.path.dirname(le.__file__), 'self_observability.py'))

    def test_a_checker_that_cannot_run_never_changes_the_post_seal_status(self):
        def broken(argv, stdout, cwd):
            raise OSError('no exec')
        res = self.post_seal(broken)
        self.assertEqual((res['status'], res['reason']), ('DONE', ''))
        self.assertEqual(res['conformance']['status'], 'FAILED')
        self.assertIn('no exec', res['conformance']['reason'])

        launch, _ = conformance_writer('PASS', 2)          # an exit that does not match the record: not a finished check
        self.order.clear()
        res = self.post_seal(launch)
        self.assertEqual((res['status'], res['conformance']['status']), ('DONE', 'FAILED'))

    def test_any_checker_fault_is_failed_and_changes_nothing_else(self):
        """A record that is valid JSON but not an object, and a launcher that raises: FAILED, and the post-seal status, its
        reason and the report step stand."""
        def not_an_object(argv, stdout, cwd):
            with open(argv[argv.index('--write') + 1], 'w') as f:
                f.write('["PASS"]')
            return 0

        def raises(argv, stdout, cwd):
            raise RuntimeError('checker fault')
        for launch, why in ((not_an_object, 'AttributeError'), (raises, 'checker fault')):
            self.order.clear()
            res = self.post_seal(launch)
            self.assertEqual((res['status'], res['step'], res['reason']), ('DONE', None, ''))
            self.assertEqual((res['conformance']['status'], res['conformance']['result']), ('FAILED', None))
            self.assertIn(why, res['conformance']['reason'])
            self.assertEqual(res['report']['status'], 'STARTED')

    def test_an_interrupted_child_during_the_check_is_still_an_interruption(self):
        def interrupted(argv, stdout, cwd):
            raise le.ChildInterrupted(130)
        with self.assertRaises(le.PostSealInterrupted) as e:
            self.post_seal(interrupted)
        self.assertEqual(e.exception.result['status'], 'DONE')

    def test_its_log_is_listed_with_the_other_steps_logs(self):
        launch, _ = conformance_writer('PASS', 0)
        res = self.post_seal(launch)
        self.assertEqual(sorted(res['logs']), ['conformance', 'evidence', 'run'])
        self.assertEqual(res['logs']['conformance'], res['conformance']['log'])

    def test_an_earlier_record_never_stands_for_this_try(self):
        launch, _ = conformance_writer('VIOLATION', 1, [VIOLATION])
        self.post_seal(launch)
        self.order.clear()
        res = self.post_seal(lambda argv, stdout, cwd: 0)   # exits 0, writes nothing
        self.assertEqual((res['conformance']['status'], res['conformance']['result']), ('FAILED', None))
        self.assertFalse(os.path.exists(res['conformance']['path']))

    def test_an_interrupt_during_the_check_keeps_the_finished_post_seal(self):
        def ctrl_c(argv, stdout, cwd):
            raise KeyboardInterrupt
        with self.assertRaises(le.PostSealInterrupted) as e:
            self.post_seal(ctrl_c)
        self.assertEqual(e.exception.result['status'], 'DONE')
        self.assertEqual(e.exception.result['conformance']['status'], 'NOT_RUN')

    def test_the_real_checker_end_to_end(self):
        """tools/formal/conform.py itself, as a child: no journal is UNAVAILABLE; a governance ledger whose SHADOW submission
        executed is a VIOLATION (exit 1); neither changes the post-seal status."""
        def real(argv, stdout, cwd):
            return le._launch_step(argv, stdout, cwd)
        res = self.post_seal(real)
        self.assertEqual((res['status'], res['conformance']['status'], res['conformance']['result']), ('DONE', 'DONE', 'UNAVAILABLE'))
        gov = os.path.join(le.post_seal_dir(self.root, CID), 'run', '_governance', 'ep-1')
        os.makedirs(gov)
        eng.AuditLog(os.path.join(gov, 'GOVERNANCE-LEDGER.jsonl')).append(
            'CONNECTOR', 1767225600.0, decision_id='dec-1', connector={'mode': 'SHADOW', 'executed': True})
        self.order.clear()
        res = self.post_seal(real)
        self.assertEqual((res['status'], res['conformance']['rc'], res['conformance']['result']), ('DONE', 1, 'VIOLATION'))
        with open(res['conformance']['path']) as f:
            doc = json.load(f)
        self.assertEqual([v['invariant_or_rule'] for v in doc['violations']], ['NoExecutionOutsideLiveMode'])


class CampaignSummary(unittest.TestCase):
    def episodes(self, *results):
        return [{'scenario': 'F0%d' % i, 'episode_id': 'ep-F0%d' % i, 'outcome': 'VALID', 'reason': '',
                 'post_seal': {'status': 'DONE', 'conformance': {'status': 'DONE', 'result': r} if r else None}}
                for i, r in enumerate(results, 1)]

    def test_the_summary_names_each_violation_and_the_campaign_status_stands(self):
        eps = self.episodes('PASS', 'VIOLATION', 'UNAVAILABLE', None)
        self.assertEqual(le._campaign_conformance(eps), {'results': {'NOT_RUN': 1, 'PASS': 1, 'UNAVAILABLE': 1, 'VIOLATION': 1},
                                                         'violations': ['ep-F02']})
        self.assertEqual(le._campaign_status(eps, False, '/ps'), ('COMPLETE', ''))


if __name__ == '__main__':
    unittest.main()
