"""`odys report <EPISODE>` (apps/odys-demo/odys_local.py report): regenerates the incident reports of an episode next to
its post-seal output, the template by default and the LLM text when a provider is configured (no key here: the template).

    python3 -I -B apps/odys-reports/tests/test_report_cli.py
"""
import io
import json
import os
import shutil
import socket
import sys
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from unittest import mock

TESTS = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(os.path.dirname(TESTS)))
sys.path.insert(0, TESTS)
sys.path.insert(0, os.path.join(REPO, 'apps', 'odys-demo'))
import fixture  # noqa: E402
import odys_local  # noqa: E402


def no_socket(*a, **k):
    raise AssertionError('a socket was opened')


class ReportCommand(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.d)
        self.root = os.path.join(self.d, 'post-seal')
        env = {k: v for k, v in os.environ.items() if k not in ('ANTHROPIC_API_KEY', 'OPENAI_API_KEY', 'ODYS_REPORTS_CONFIG')}
        env.update(HOME=os.path.join(self.d, 'home'), XDG_CACHE_HOME=os.path.join(self.d, 'cache'))
        for p in (mock.patch.dict(os.environ, env, clear=True), mock.patch.object(socket.socket, 'connect', no_socket),
                  mock.patch.object(socket, 'create_connection', no_socket)):
            p.start()
            self.addCleanup(p.stop)

    def run_main(self, *argv):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            rc = odys_local.main(list(argv))
        return rc, out.getvalue(), err.getvalue()

    def test_report_regenerates_the_latest_campaigns_reports_of_the_episode(self):
        older = fixture.build(os.path.join(self.root, 'campaign-20270101T000000Z'))
        newer = fixture.build(os.path.join(self.root, 'campaign-20270102T000000Z'))
        os.makedirs(os.path.join(self.root, 'campaign-20270103T000000Z', 'run'))       # a later campaign without the episode
        rc, out, err = self.run_main('report', fixture.EP, '--post-seal-root', self.root, '--json')
        self.assertEqual(rc, 0, err)
        step = json.loads(out)
        self.assertEqual((step['status'], step['decisions'], step['shown'], step['post_seal']), ('DONE', 3, {'template': 3, 'llm': 0}, newer))
        self.assertEqual(step['llm_statuses'], {'NO_KEY': 3}, 'the default provider without a key: the template is shown')
        self.assertTrue(os.path.isfile(os.path.join(newer, 'reports', fixture.EP, 'd000', 'INCIDENT-REPORT.md')))
        self.assertFalse(os.path.exists(os.path.join(older, 'reports')))

    def test_report_takes_a_named_post_seal_directory_and_template_only(self):
        ps = fixture.build(os.path.join(self.d, 'elsewhere', 'campaign-x'))
        rc, out, err = self.run_main('report', fixture.EP, '--post-seal-root', self.root, '--post-seal', ps, '--template')
        self.assertEqual(rc, 0, err)
        self.assertIn('3 decision(s)', out)
        with open(os.path.join(ps, 'reports', fixture.EP, 'd001', 'INCIDENT-REPORT.json')) as f:
            rec = json.load(f)
        self.assertEqual((rec['shown'], rec['llm']['status'], rec['badge']), ('template', 'TEMPLATE_REQUESTED', 'Template report'))

    def test_report_refuses_without_the_episode_or_with_a_bad_id(self):
        fixture.build(os.path.join(self.root, 'campaign-20270101T000000Z'))
        rc, out, _ = self.run_main('report', 'ep-0000000000000000000a', '--post-seal-root', self.root, '--json')
        self.assertEqual((rc, json.loads(out)['status']), (2, 'REFUSED'))
        self.assertIn('no post-seal output of ep-0000000000000000000a', json.loads(out)['reason'])
        for bad in ('../x', '-x', 'a/b'):
            rc, _, err = self.run_main('report', bad, '--post-seal-root', self.root)
            self.assertEqual(rc, 64, bad)
        rc, _, err = self.run_main('report', fixture.EP)
        self.assertEqual(rc, 64)
        self.assertIn('--post-seal-root', err)

    def test_a_refused_decision_makes_the_command_fail_but_the_others_are_written(self):
        ps = fixture.build(os.path.join(self.root, 'campaign-20270101T000000Z'))
        p = os.path.join(ps, 'run', fixture.EP, 'brain', 'd002', 'decision.json')
        with open(p) as f:
            d = json.load(f)
        d['confidence']['value'] = 0.01
        with open(p, 'w') as f:
            json.dump(d, f)
        rc, out, _ = self.run_main('report', fixture.EP, '--post-seal-root', self.root, '--json')
        self.assertEqual((rc, json.loads(out)['status'], len(json.loads(out)['refused'])), (3, 'PARTIAL', 1))
        self.assertTrue(os.path.isfile(os.path.join(ps, 'reports', fixture.EP, 'd000', 'INCIDENT-REPORT.md')))


if __name__ == '__main__':
    unittest.main()
