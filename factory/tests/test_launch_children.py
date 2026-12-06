"""The live CLI refuses to start while it already has child processes (F06 ep-<withheld>: a launcher's
`> >(tee log)` made tee a child of the subreaper CLI, cleanup stopped it, CLEANUP_UNKNOWN). Real bash launchers, no cluster."""
import os
import subprocess
import sys
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from factory import factory_cli as fc  # noqa: E402

PROBE = ('import sys; sys.path.insert(0, %r); from factory import factory_cli as fc; '
         'w = fc.launch_children_problem(); print("REFUSED" if w else "OK"); print(w or "")') % os.path.dirname(os.path.dirname(HERE))


class LaunchChildren(unittest.TestCase):
    def run_bash(self, launcher):
        p = subprocess.run(['bash', '-c', launcher % ('%s -I -B -c %s' % (sys.executable, _q(PROBE)))], capture_output=True,
                           text=True, timeout=60)
        return p.stdout

    def test_process_substitution_logger_is_refused(self):
        out = self.run_bash('%s > >(cat)')
        self.assertIn('REFUSED', out)
        self.assertIn('(cat)', out)

    def test_pipe_logger_is_allowed(self):
        self.assertTrue(self.run_bash('set -o pipefail; %s 2>&1 | cat').startswith('OK'))

    def test_plain_launch_is_allowed(self):
        self.assertTrue(self.run_bash('%s').startswith('OK'))

    def test_zombies_are_ignored_and_live_children_named(self):
        self.assertIsNone(fc.launch_children_problem(lambda: [(7, 'old', True)]))
        w = fc.launch_children_problem(lambda: [(7, 'old', True), (8, 'tee -a x.log', False)])
        self.assertIn('8 (tee -a x.log)', w)
        self.assertNotIn('7 (old)', w)

    def test_run_refuses_before_touching_the_cluster(self):
        """Every `run` is checked (there is no separate authorized run): it refuses before Docker or the cluster."""
        with mock.patch.object(fc, 'launch_children_problem', lambda: 'has a child'), \
                mock.patch.object(fc, 'local_lab_context', side_effect=AssertionError('cluster touched')), \
                mock.patch.object(fc, 'ensure_docker', side_effect=AssertionError('docker touched')):
            for argv in (['run', '--family', 'F06'], ['run', '--all'], ['run', '--family', 'F01', '--plan-only']):
                self.assertEqual(fc.main(['--local-home', '/nonexistent-odys-home'] + argv), 3, argv)

    def test_read_only_commands_are_not_subject_to_the_check(self):
        with mock.patch.object(fc, 'launch_children_problem', side_effect=AssertionError('checked')), \
                mock.patch.object(fc, 'ensure_docker', side_effect=fc.FactoryRefused('stop here')):
            self.assertEqual(fc.main(['--local-home', '/nonexistent-odys-home', 'check']), 3)


def _q(s):
    import shlex
    return shlex.quote(s)


if __name__ == '__main__':
    unittest.main()


class BaselineVocabulary(unittest.TestCase):
    """The executor evidence reader maps the release's real baseline record (runner.go baseline(): criterion ADMITTED,
    stop reason MINIMUM_EVIDENCE_AND_STABLE) to MEASURED; anything else stays UNKNOWN (2026-11-12: every episode read
    UNKNOWN because the reader expected a 'STABLE' criterion the release never writes)."""

    def read(self, baseline):
        import json, tempfile
        from factory import arena_episode as ae
        d = tempfile.mkdtemp()
        os.makedirs(os.path.join(d, 'run', 'dataset'))
        with open(os.path.join(d, 'run', 'dataset', 'ep-x.json'), 'w') as f:
            json.dump({'episode_id': 'ep-x', 'episode_seed': 1, 'phases': {'baseline': baseline, 'faults': [
                {'fault_id': 'F-POD-CRASH', 'effect': {'criterion': 'OBSERVED'}, 'recovery': {'criterion': 'RECOVERED'}}]}}, f)
        return ae.executor_evidence(d)['baseline']

    def test_release_vocabulary(self):
        ok = {'criterion': 'ADMITTED', 'stop_reason': 'MINIMUM_EVIDENCE_AND_STABLE', 'consecutive': 1,
              'start': '2026-10-31T17:16:41Z', 'end': '2026-10-31T17:18:41Z'}
        self.assertEqual(self.read(ok), 'MEASURED')
        for bad in ({**ok, 'criterion': 'NOT_ADMITTED'}, {**ok, 'stop_reason': 'EVIDENCE_INCOMPLETE'}, {**ok, 'consecutive': 0},
                    {**ok, 'end': None}, {'criterion': 'STABLE', 'consecutive': 3}, {}):
            self.assertEqual(self.read(bad), 'UNKNOWN', bad)
