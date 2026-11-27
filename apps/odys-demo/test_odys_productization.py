"""odys setup, odys lab and odys package: the default experience needs no authority, the lab guide only reads and names
human-only steps, and the package is one commit without the private research custody (stdlib unittest)."""
import hashlib
import io
import json
import os
import subprocess
import sys
import tarfile
import tempfile
import unittest
from contextlib import redirect_stdout
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(REPO, 'tools', 'package'))
import build_package  # noqa: E402
import odys_lab  # noqa: E402
import odys_setup  # noqa: E402


def sheet(**over):
    """A status sheet (odys_status.collect shape) with every authority in force."""
    s = {'at': '2026-11-24T00:00:00Z', 'launch_path': 'OPEN', 'stop_latch': False, 'hold_files': [], 'writer_lock': 'FREE', 'heavy_processes': [],
         'host': {'meets_host_gate_now': True, 'reasons': []},
         'launch_control_plane': {'present': True, 'clean': True, 'git_head': 'f' * 40, 'path': '/x/ops/factory', 'is_this_checkout': False},
         'release': {'matches_pin': True, 'release_id': 'R', 'revision': '3f5b8d5f' + '0' * 32},
         'release_authorization': {'left': '5 h', 'factory_cli': {'record': 'LAB-RELEASE-R.json', 'problems': []}},
         'lab_scope': {'left': '4 h', 'record': 'LAB-SCOPE-14.json', 'problems': []},
         'catalog': {'state': 'IN_FORCE', 'record': 'CATALOG-AUTH-3.json', 'scenarios': {'F01': {}}, 'problems': []},
         'pre_launch_guard': {'would_refuse': []}}
    s.update(over)
    return s


class LabGuide(unittest.TestCase):
    def test_everything_in_force_needs_no_operator_step(self):
        self.assertEqual([x['step'] for x in odys_lab.steps(sheet()) if x['state'] == odys_lab.ACTION], [])

    def test_each_expired_authority_names_its_human_only_script_and_its_bounds(self):
        s = sheet(launch_path='CLOSED', pre_launch_guard={'would_refuse': ['no valid human FACTORY_LAB authorization']},
                  release_authorization={'left': None, 'factory_cli': {'record': 'LAB-RELEASE-R.json', 'problems': ['outside the validity period']}},
                  lab_scope={'left': None, 'record': 'LAB-SCOPE-14.json', 'problems': ['outside the scope validity']},
                  catalog={'state': 'NOT_IN_FORCE', 'record': 'CATALOG-AUTH-3.json', 'scenarios': {}, 'problems': ['expired']})
        by = {x['step']: x for x in odys_lab.steps(s)}
        self.assertIn('HUMAN-ONLY: ops/factory/v2/operator/15-renew-release-3f5b8d5f.sh', by['release authorization']['do'])
        self.assertIn('HUMAN-ONLY: ops/factory/v2/operator/28-adopt-lab-scope-15.sh', by['lab scope']['do'])   # the next scope's script exists
        self.assertIn('60-adopt-catalog-authorization.sh', by['catalog authorization']['do'])
        self.assertEqual(by['pre-launch guard']['state'], odys_lab.ACTION)
        for x in by.values():
            self.assertNotIn('--authorize', x['do'] or '')

    def test_without_the_operator_scripts_the_guide_names_the_separate_procedure_not_a_script(self):
        s = sheet(launch_path='CLOSED', release_authorization={'left': None, 'factory_cli': {'record': None, 'problems': ['missing']}},
                  lab_scope={'left': None, 'record': None, 'problems': ['missing']},
                  catalog={'state': 'NOT_IN_FORCE', 'record': None, 'scenarios': {}, 'problems': ['missing']})
        with tempfile.TemporaryDirectory() as d, mock.patch.object(odys_lab, 'OPERATOR', os.path.join(d, 'absent')):
            by = {x['step']: x for x in odys_lab.steps(s)}
        for step in ('release authorization', 'lab scope', 'catalog authorization'):
            self.assertIn('separate lab authorization procedure', by[step]['do'])
            self.assertNotIn('None', by[step]['do'])
            self.assertNotIn('.sh', by[step]['do'])

    def test_the_guide_reads_and_writes_nothing_and_starts_no_process(self):
        with tempfile.TemporaryDirectory() as d:
            before = sorted(os.listdir(d))
            with mock.patch.object(odys_lab.odys_status, 'collect', return_value=sheet()) as c, \
                    mock.patch('subprocess.run', side_effect=AssertionError('a process was started')), \
                    mock.patch('subprocess.Popen', side_effect=AssertionError('a process was started')):
                with redirect_stdout(io.StringIO()) as out:
                    rc = odys_lab.main(['--store', d])
            self.assertEqual(rc, 0)
            c.assert_called_once()
            self.assertEqual(sorted(os.listdir(d)), before)
            self.assertIn('never `odys`, never an agent', out.getvalue())

    def test_the_live_lane_is_read_from_the_pins_and_never_blocks(self):
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, 'pins')
            with open(p, 'w') as f:
                f.write('REV=3f5b8d5f IMG=sha256:x BRAIN5S=on\n# LIVE_LANE=on in a comment does not count\n')
            self.assertIs(odys_lab.live_lane_pinned(p), False)
            with open(p, 'a') as f:
                f.write('REV=abc IMG=sha256:y BRAIN5S=on LIVE_LANE=on\n')
            self.assertIs(odys_lab.live_lane_pinned(p), True)
            self.assertIsNone(odys_lab.live_lane_pinned(os.path.join(d, 'missing')))
        with mock.patch.object(odys_lab, 'live_lane_pinned', return_value=False):
            by = {x['step']: x for x in odys_lab.steps(sheet())}
        self.assertEqual(by['live Brain lane']['state'], odys_lab.INFO)
        self.assertIn('new arena release', by['live Brain lane']['do'])

    def test_no_store_is_not_a_lab_and_points_at_the_demo(self):
        with redirect_stdout(io.StringIO()) as out:
            rc = odys_lab.main(['--store', os.path.join(tempfile.gettempdir(), 'odys-no-such-store-%d' % os.getpid())])
        self.assertEqual(rc, 3)
        self.assertIn('odys demo', out.getvalue())


class Setup(unittest.TestCase):
    def test_live_is_never_ready_and_demo_needs_only_go_node_and_web_dependencies(self):
        tools = [{'tool': 'python', 'found': '3.12.3'}, {'tool': 'go', 'found': None}, {'tool': 'node', 'found': None}, {'tool': 'model runtime', 'found': None}]
        rows = {r['mode']: r for r in odys_setup.readiness(tools)}
        self.assertFalse(rows['DEMO']['ready'])
        self.assertIn('go', rows['DEMO']['detail'])
        self.assertFalse(rows['LIVE']['ready'])
        self.assertIn('NOT_SCOREABLE', rows['SHADOW']['detail'])
        with mock.patch.object(odys_setup, 'web_deps_ready', return_value=True), \
                mock.patch.object(odys_setup, 'go_toolchain_problem', return_value=None), \
                mock.patch.object(odys_setup, 'node_problem', return_value=None), mock.patch.object(odys_setup.shutil, 'which', return_value='/usr/bin/x'):
            rows = {r['mode']: r for r in odys_setup.readiness([{'tool': 'go', 'found': '1.22'}, {'tool': 'node', 'found': '22.12'}])}
        self.assertTrue(rows['DEMO']['ready'])
        self.assertFalse(rows['LIVE']['ready'])

    def test_demo_is_not_ready_when_the_go_toolchain_or_node_on_path_is_missing(self):
        tools = [{'tool': 'go', 'found': '1.22.12'}, {'tool': 'node', 'found': '22.12'}]
        with mock.patch.object(odys_setup, 'web_deps_ready', return_value=True), mock.patch.object(odys_setup.shutil, 'which', return_value='/usr/bin/x'):
            with mock.patch.object(odys_setup, 'go_toolchain_problem', return_value='the go1.24.0 toolchain go.mod names'), \
                    mock.patch.object(odys_setup, 'node_problem', return_value=None):
                demo = odys_setup.readiness(tools)[0]
            self.assertFalse(demo['ready'])
            self.assertIn('go1.24.0', demo['detail'])
            with mock.patch.object(odys_setup, 'go_toolchain_problem', return_value=None), \
                    mock.patch.object(odys_setup, 'node_problem', return_value='node and npm on PATH (found only at /v/bin/node: export PATH=/v/bin:$PATH)'):
                demo = odys_setup.readiness(tools)[0]
            self.assertFalse(demo['ready'])
            self.assertIn('export PATH=/v/bin', demo['detail'])

    def test_node_only_at_the_fallback_is_not_on_path(self):
        with mock.patch.object(odys_setup.shutil, 'which', return_value=None), mock.patch.object(odys_setup, 'node_bin', return_value='/v/bin/node'):
            self.assertIn('export PATH=/v/bin:$PATH', odys_setup.node_problem())
        with mock.patch.object(odys_setup.shutil, 'which', return_value='/usr/bin/node'):
            self.assertIsNone(odys_setup.node_problem())

    def test_go_toolchain_probe_downloads_nothing_and_finds_the_module_cache(self):
        with tempfile.TemporaryDirectory() as d:
            cache, bindir = os.path.join(d, 'mod'), os.path.join(d, 'bin')
            os.makedirs(bindir)
            ver = os.path.join(d, 'version')

            def fake_go(version):
                with open(ver, 'w') as f:
                    f.write(version)
                with open(os.path.join(bindir, 'go'), 'w') as f:      # prints what `go env GOVERSION GOMODCACHE GOHOSTOS GOHOSTARCH` would
                    f.write('#!/bin/sh\n[ "$GOTOOLCHAIN" = local ] || exit 7\nprintf "%%s\\n%%s\\nlinux\\namd64\\n" "$(cat %s)" %s\n' % (ver, cache))
                os.chmod(os.path.join(bindir, 'go'), 0o755)

            env = {'PATH': bindir + os.pathsep + os.environ.get('PATH', '')}
            with mock.patch.dict(os.environ, env):
                os.environ.pop('GOTOOLCHAIN', None)
                fake_go('go1.22.12')
                why = odys_setup.go_toolchain_problem()
                self.assertIn('go1.24.0', why)
                self.assertIn('offline it cannot', why)
                tc = os.path.join(cache, 'golang.org', 'toolchain@v0.0.1-go1.24.0.linux-amd64', 'bin')
                os.makedirs(tc)
                open(os.path.join(tc, 'go'), 'w').close()
                self.assertIsNone(odys_setup.go_toolchain_problem())
                with mock.patch.dict(os.environ, {'GOTOOLCHAIN': 'local'}):
                    self.assertIn('GOTOOLCHAIN=local', odys_setup.go_toolchain_problem())
                fake_go('go1.24.3')
                self.assertIsNone(odys_setup.go_toolchain_problem())

    def test_check_installs_nothing(self):
        with mock.patch.object(odys_setup, 'prepare_web', side_effect=AssertionError('installed')), \
                mock.patch.object(odys_setup, 'prepare_go', side_effect=AssertionError('installed')), redirect_stdout(io.StringIO()):
            self.assertEqual(odys_setup.main(['--check', '--json']), 0)


class Package(unittest.TestCase):
    def test_one_commit_without_research_and_reproducible(self):
        with tempfile.TemporaryDirectory() as d:
            a, b = os.path.join(d, 'a'), os.path.join(d, 'b')
            with redirect_stdout(io.StringIO()):
                build_package.main(['--out', a])
                build_package.main(['--out', b])
            def load(x):
                with open(os.path.join(x, 'PACKAGE.json')) as f:
                    return json.load(f)
            ma, mb = load(a), load(b)
            self.assertEqual(ma['archive_sha256'], mb['archive_sha256'], 'the same commit gives the same bytes')
            head = subprocess.run(['git', '-C', REPO, 'rev-parse', 'HEAD'], capture_output=True, text=True, check=True).stdout.strip()
            self.assertEqual(ma['source_commit'], head)
            arc = os.path.join(a, ma['archive'])
            with open(arc, 'rb') as f:
                self.assertEqual(hashlib.sha256(f.read()).hexdigest(), ma['archive_sha256'])
            with tarfile.open(arc) as t:
                names = t.getnames()
            root = ma['name'] + '/'
            self.assertTrue(all(n == ma['name'] or n.startswith(root) for n in names))
            self.assertFalse([n for n in names if n.startswith(root + 'research/') or n == root + 'research'])
            for must in ('odys', 'docs/QUICKSTART.md', 'apps/odys-mission-control/internal/odysrec/testdata/science/rev2-synthetic/synthetic-fixture/EPISODE-SCIENCE-STEP.json',
                         'apps/odys-demo/odys_setup.py'):
                self.assertIn(root + must, names)
            self.assertEqual(set(ma['modes']), {'DEMO', 'REPLAY', 'SHADOW', 'LIVE', 'QUALIFIED', 'NOT QUALIFIED'})
            self.assertFalse(os.path.isdir(os.path.join(a, 'node_modules')))


if __name__ == '__main__':
    unittest.main()
