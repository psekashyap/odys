"""odys setup and odys package: the default experience needs no authority, and the package is one commit without the private
research custody (stdlib unittest)."""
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
import odys_setup  # noqa: E402


class Setup(unittest.TestCase):
    def test_demo_needs_only_go_node_and_web_dependencies_and_local_names_its_tools(self):
        tools = [{'tool': 'python', 'found': '3.12.3'}, {'tool': 'go', 'found': None}, {'tool': 'node', 'found': None}, {'tool': 'model runtime', 'found': None}]
        rows = {r['mode']: r for r in odys_setup.readiness(tools)}
        self.assertFalse(rows['DEMO']['ready'])
        self.assertIn('go', rows['DEMO']['detail'])
        self.assertNotIn('LIVE', rows, 'no consent row: running on a cluster ODYS created is the consent')
        self.assertIn('NOT_SCOREABLE', rows['SHADOW']['detail'])
        self.assertIn('BUILD', rows)
        with mock.patch.object(odys_setup, 'web_deps_ready', return_value=True), \
                mock.patch.object(odys_setup, 'go_toolchain_problem', return_value=None), \
                mock.patch.object(odys_setup, 'node_problem', return_value=None), mock.patch.object(odys_setup.shutil, 'which', return_value='/usr/bin/x'):
            rows = {r['mode']: r for r in odys_setup.readiness([{'tool': 'go', 'found': '1.22'}, {'tool': 'node', 'found': '22.12'}])}
        self.assertTrue(rows['DEMO']['ready'])
        self.assertTrue(rows['LOCAL']['ready'], 'docker, kind and kubectl found')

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

    def test_the_go_test_toolchain_is_fetched_or_verified_outside_every_module(self):
        """`odys setup` asks the toolchain `odys check` pins (tools/check/manifest.json) for its version: online that fetches
        it into the module cache, offline (GOPROXY=off) it only verifies; a missing one is logged, never a crash."""
        self.assertRegex(odys_setup.go_test_toolchain() or '', r'^go1\.24\.\d+$')
        with tempfile.TemporaryDirectory() as d:
            calls = os.path.join(d, 'calls')
            with open(os.path.join(d, 'go'), 'w') as f:     # answers only for a toolchain listed in FAKE_CACHED
                f.write('#!/bin/sh\necho "$GOTOOLCHAIN ${GOPROXY:-direct} $(pwd) $*" >> %s\n'
                        'case " $FAKE_CACHED " in *" $GOTOOLCHAIN "*) echo "$GOTOOLCHAIN";; *) echo "go: download $GOTOOLCHAIN: '
                        'toolchain not available" >&2; exit 1;; esac\n' % calls)
            os.chmod(os.path.join(d, 'go'), 0o755)
            want = odys_setup.go_test_toolchain()
            for offline, cached, ok in ((False, want, True), (True, want, True), (True, 'go1.22.12', False)):
                lines = []
                with mock.patch.dict(os.environ, {'PATH': d + os.pathsep + os.environ.get('PATH', ''), 'FAKE_CACHED': cached,
                                                  'GOTOOLCHAIN': 'local'}):
                    # the caller's GOPROXY is not this test's input: `odys check` runs every item with GOPROXY=off, which the
                    # online case would otherwise inherit (patch.dict restores it afterwards)
                    os.environ.pop('GOPROXY', None)
                    self.assertEqual(odys_setup.prepare_go_test_toolchain(offline, lines.append), ok, (offline, cached))
                with open(calls) as f:
                    last = f.read().splitlines()[-1]
                self.assertEqual(last, '%s %s / env GOVERSION' % (want, 'off' if offline else 'direct'))
                self.assertIn('NOT AVAILABLE' if not ok else 'in the Go module cache', lines[-1])
                if not ok:
                    self.assertIn('toolchain not available', lines[-1])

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
            for must in ('odys', 'docs/QUICKSTART.md', 'apps/odys-mission-control/internal/odysrec/testdata/science/synthetic-incident/synthetic-fixture/EPISODE-SCIENCE-STEP.json',
                         'apps/odys-cli/odys_setup.py'):
                self.assertIn(root + must, names)
            self.assertEqual(set(ma['modes']), {'DEMO', 'REPLAY', 'SHADOW', 'LIVE', 'QUALIFIED', 'NOT QUALIFIED'})
            self.assertFalse(os.path.isdir(os.path.join(a, 'node_modules')))


if __name__ == '__main__':
    unittest.main()
