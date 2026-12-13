"""`odys status`: one read-only sheet of the build, the safety policy, the clusters, the latches and the locks.

    python3 -I -B apps/odys-cli/test_odys_status.py

Held here: the sheet is the Factory's own answers (build_manifest.verify, safety_policy.load, local_env sessions, the host
gate on one sample) and never a guess; `ready` is false with every reason `odys run` would refuse on; nothing is written and
no lock is taken; --require-idle answers from the writer lock and the process table; the Mission Control refusal counts are
read, never escalated. No approval, authorization or release record is read: none exists.
"""
import fcntl
import hashlib
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from contextlib import redirect_stdout
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, HERE)
sys.path.insert(0, REPO)
sys.path.insert(0, os.path.join(REPO, 'factory', 'tests'))
import build_fixture as bf  # noqa: E402
import odys_status as st  # noqa: E402
from factory import local_env as le, safety_policy as sp  # noqa: E402

NOW = 1795200000                                                      # 2026-11-20T18:40:00Z
REV = 'c' * 40
PROBE = {'mem_available_gib': 40.0, 'mem_total_gib': 64.0, 'balloon_present': False, 'balloon_now_gib': 0.0,
         'disk_free_gib': 200.0, 'cpus': 8, 'balloon_kb': 0}


def digest(root):
    h = hashlib.sha256()
    for d, dirs, fs in sorted(os.walk(root)):
        dirs.sort()
        for f in sorted(fs):
            p = os.path.join(d, f)
            with open(p, 'rb') as fh:
                h.update(os.path.relpath(p, root).encode() + b'\0' + fh.read() + str(os.stat(p).st_mtime_ns).encode())
    return h.hexdigest()


class Store(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='odys-status-')
        self.addCleanup(shutil.rmtree, self.d, True)
        self.s = os.path.join(self.d, 'store')
        os.makedirs(self.s)
        self.local = os.path.join(self.d, 'local')
        env = {'ODYS_LOCAL_HOME': self.local, 'HOLD_FILES': os.path.join(self.d, 'no-hold')}
        self.enterContext(mock.patch.dict(os.environ, env))
        os.environ.pop(sp.ENV_PATH, None)

    def sheet(self, build_home=None, **kw):
        kw.setdefault('probe', lambda: dict(PROBE))
        return st.collect(self.s, now=NOW, heavy=lambda: [], build_home=build_home or os.path.join(self.d, 'no-build'),
                          local_home=self.local, head=REV, **kw)


class Sheet(Store):
    def setUp(self):
        super().setUp()
        # a recorded cluster runs unless a test says otherwise: its ledger exists and its node containers run (the sheet
        # never contacts a cluster; the container runtime is not asked in a unit test)
        for target, name, value in ((le, 'cluster_exists', True), (st, 'running_node_containers', 3)):
            p = mock.patch.object(target, name, return_value=value)
            p.start()
            self.addCleanup(p.stop)

    def built(self):
        with mock.patch.object(bf, 'DIGEST', 'sha256:' + 'e' * 64):
            return bf.Fixture(os.path.join(self.d, 'b'), revision=REV)

    def test_no_build_no_cluster_names_each_command_and_is_not_ready(self):
        s = self.sheet()
        self.assertNotEqual(s['build']['verdict'], 'VERIFIED')
        self.assertFalse(s['ready'])
        self.assertTrue(any('`odys setup`' in w for w in s['would_refuse']), s['would_refuse'])
        self.assertIn('no cluster with a session in force (`odys up`)', s['would_refuse'])
        self.assertEqual(s['policy']['policy_id'], 'ODYS-DEFAULT')
        self.assertEqual(s['policy']['sha256'], sp.policy_sha256(sp.load()))
        self.assertEqual(s['policy']['problems'], [])

    def test_the_build_of_this_checkout_is_verified_and_compared_with_head(self):
        fx = self.built()
        s = self.sheet(build_home=fx.home)
        b = s['build']
        self.assertEqual((b['verdict'], b['revision'], b['is_head'], b['problems']), ('VERIFIED', REV, True, []))
        self.assertEqual(b['runtime_image'], 'sha256:' + 'e' * 64)
        self.assertFalse(any('build' in w for w in s['would_refuse']))
        other = st.build_block(fx.home, head='a' * 40)
        self.assertFalse(other['is_head'])
        self.assertIn('(HEAD is aaaaaaaaaaaa)', st.render(dict(s, build=other)))

    def test_a_policy_that_does_not_load_is_reported_not_guessed(self):
        bad = os.path.join(self.d, 'policy.json')
        with open(bad, 'w') as f:
            f.write('{')
        with mock.patch.dict(os.environ, {sp.ENV_PATH: bad}):
            s = self.sheet()
        self.assertEqual((s['policy']['path'], s['policy']['policy_id']), (bad, None))
        self.assertTrue(any(w.startswith('safety policy: ') for w in s['would_refuse']))
        self.assertIsNone(s['host']['meets_host_gate_now'], 'no policy: the host gate is not evaluated, never shown as met')
        self.assertIn('NOT LOADED', st.render(s))

    def test_the_host_block_is_the_factorys_own_gate_on_one_sample(self):
        s = self.sheet()
        self.assertTrue(s['host']['meets_host_gate_now'], s['host'])
        low = self.sheet(probe=lambda: dict(PROBE, mem_available_gib=1.0))
        self.assertIs(low['host']['meets_host_gate_now'], False)
        self.assertTrue(low['host']['reasons'])
        self.assertIn('the host gate is not met now', low['would_refuse'])
        boom = self.sheet(probe=lambda: 1 / 0)
        self.assertIsNone(boom['host']['meets_host_gate_now'])
        self.assertIn('could not be evaluated: ZeroDivisionError', boom['host']['reasons'][0])

    def test_the_stop_latch_a_hold_file_and_a_held_writer_lock_close_the_path(self):
        os.symlink(os.path.join(self.d, 'gone'), os.path.join(self.s, 'STOP'))       # a dangling link is a latch
        hold = os.path.join(self.d, 'HOLD')
        open(hold, 'w').close()
        with mock.patch.dict(os.environ, {'HOLD_FILES': hold}):
            s = self.sheet()
        self.assertTrue(s['stop_latch'])
        self.assertIn('the STOP latch %s exists' % os.path.join(self.s, 'STOP'), s['would_refuse'])
        self.assertIn('a host hold file exists: %s' % hold, s['would_refuse'])
        lock = os.path.join(self.s, 'WRITER.lock')
        open(lock, 'w').close()
        if st.lock_state(lock) == 'UNKNOWN':
            self.skipTest('/proc/locks is not readable here')
        fd = os.open(lock, os.O_RDONLY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX)
            self.assertIn('the store writer lock is HELD', self.sheet()['would_refuse'])
        finally:
            os.close(fd)

    def test_clusters_come_from_the_records_and_a_valid_session_is_needed(self):
        home = os.path.join(self.local, 'odys-local')
        slot = {'name': 'odys-local', 'home': home, 'prom_port': 19092}
        rec = {'expires_at': '2026-11-20T20:00:00Z', 'topology': 'factory'}
        with mock.patch.object(le, 'registered_slots', return_value=[slot]), \
                mock.patch.object(le, 'latest_session', return_value=(rec, 'p')), \
                mock.patch.object(le, 'session_problems', return_value=[]), \
                mock.patch.object(le, 'cluster_exists', return_value=True), \
                mock.patch.object(st, 'running_node_containers', return_value=3):
            s = self.sheet()
        [c] = s['clusters']
        self.assertEqual(c['state'], 'up')
        self.assertEqual((c['name'], c['prom_port'], c['session_valid'], c['expires_at'], c['stop_latch']),
                         ('odys-local', 19092, True, '2026-11-20T20:00:00Z', False))
        self.assertNotIn('no cluster with a session in force (`odys up`)', s['would_refuse'])
        self.assertIn('session until 2026-11-20T20:00:00Z', st.render(s))
        with mock.patch.object(le, 'registered_slots', return_value=[slot]), \
                mock.patch.object(le, 'latest_session', return_value=(None, None)):
            s = self.sheet()
        self.assertEqual(s['clusters'][0]['session_problems'], ['no session (`odys up`)'])
        self.assertIn('no cluster with a session in force (`odys up`)', s['would_refuse'])
        with mock.patch.object(le, 'registered_slots', side_effect=OSError('unreadable')):
            s = self.sheet()
        self.assertEqual((s['clusters'], s['clusters_problem']), ([], 'OSError: unreadable'))

    def test_a_cluster_that_is_down_says_down_and_shows_its_record_as_the_last_session(self):
        slot = {'name': 'odys-local', 'home': os.path.join(self.local, 'odys-local'), 'prom_port': 19092}
        rec = {'expires_at': '2026-12-09T13:50:09Z', 'topology': 'factory'}
        cases = (('torn down', dict(exists=False, nodes=3), 'torn down or never created (its ledger)'),
                 ('no containers', dict(exists=True, nodes=0), 'no node container runs'))
        for name, c, why in cases:
            with self.subTest(name), mock.patch.object(le, 'registered_slots', return_value=[slot]), \
                    mock.patch.object(le, 'latest_session', return_value=(rec, 'p')), \
                    mock.patch.object(le, 'session_problems', return_value=[]), \
                    mock.patch.object(le, 'cluster_exists', return_value=c['exists']), \
                    mock.patch.object(st, 'running_node_containers', return_value=c['nodes']):
                s = self.sheet()
                [row] = s['clusters']
                self.assertEqual((row['state'], row['state_why'], row['session_valid']), ('down', why, False))
                self.assertIn('no cluster with a session in force (`odys up`)', s['would_refuse'])
                text = st.render(s)
                self.assertIn('cluster        odys-local     down (%s)' % why, text)
                self.assertIn('    last session: until 2026-12-09T13:50:09Z, prometheus :19092', text)
                self.assertNotIn('session until', text)
        with mock.patch.object(le, 'registered_slots', return_value=[slot]), \
                mock.patch.object(le, 'latest_session', return_value=(rec, 'p')), \
                mock.patch.object(le, 'session_problems', return_value=[]), \
                mock.patch.object(le, 'cluster_exists', return_value=True), \
                mock.patch.object(st, 'running_node_containers', return_value=None):
            [row] = self.sheet()['clusters']
        self.assertEqual((row['state'], row['session_valid']), ('up', True), 'a silent runtime leaves the ledger\'s word')

    def test_every_registered_cluster_shows_its_own_store(self):
        slots = [{'name': 'odys-local', 'home': os.path.join(self.local, 'a'), 'prom_port': 19092},
                 {'name': 'odys-local-1', 'home': os.path.join(self.local, 'b'), 'prom_port': 19093}]
        rec = {'expires_at': '2026-11-20T20:00:00Z', 'topology': 'factory'}
        c1 = le.cluster_store(self.s, 'odys-local-1')
        os.makedirs(c1)
        os.symlink('nowhere', os.path.join(c1, 'STOP'))    # a dangling link is a latch, as the Factory reads it
        with mock.patch.object(le, 'registered_slots', return_value=slots), \
                mock.patch.object(le, 'latest_session', return_value=(rec, 'p')), \
                mock.patch.object(le, 'session_problems', return_value=[]), \
                mock.patch.object(le, 'cluster_exists', return_value=True), \
                mock.patch.object(st, 'running_node_containers', return_value=3):
            s = self.sheet()
        a, b = s['clusters']
        self.assertEqual((a['store'], b['store']), (os.path.abspath(self.s), c1))
        self.assertEqual((a['store_stop_latch'], b['store_stop_latch']), (False, True))
        self.assertEqual((a['store_writer_lock'], b['store_writer_lock']), ('ABSENT', 'ABSENT'))
        text = st.render(s)
        self.assertIn('store %s' % c1, text)
        self.assertIn('store STOP SET', text)
        self.assertNotIn('no cluster with a session in force (`odys up`)', s['would_refuse'], 'cluster 0 can still run')
        with mock.patch.object(le, 'registered_slots', return_value=slots[1:]), \
                mock.patch.object(le, 'latest_session', return_value=(rec, 'p')), \
                mock.patch.object(le, 'session_problems', return_value=[]):
            s = self.sheet()
        self.assertIn('the STOP latch of cluster odys-local-1 (%s) exists' % os.path.join(c1, 'STOP'), s['would_refuse'])

    def test_ready_needs_everything_and_the_sheet_writes_nothing(self):
        fx = self.built()
        rec = {'expires_at': '2026-11-20T20:00:00Z', 'topology': 'factory'}
        before = digest(self.d)
        with mock.patch.object(le, 'registered_slots', return_value=[{'name': 'odys-local', 'home': self.local, 'prom_port': 19092}]), \
                mock.patch.object(le, 'latest_session', return_value=(rec, 'p')), mock.patch.object(le, 'session_problems', return_value=[]):
            s = self.sheet(build_home=fx.home)
        self.assertEqual((s['ready'], s['would_refuse']), (True, []))
        self.assertIn('ready          yes: `odys run <scenario>` or `odys run --all`', st.render(s))
        self.assertEqual(digest(self.d), before, 'a status sheet writes nothing and takes no lock')
        text = json.dumps(s)
        for word in ('authoriz', 'approv', 'GO.json', 'release_id', 'LAB-SCOPE'):
            self.assertNotIn(word, text, 'no approval, authorization or release record is read: %s' % word)


class Idle(Store):
    """A command that takes the Factory writer lock asks this first: a run that meets a competing writer stops."""

    def ask(self):
        err = io.StringIO()
        real, sys.stderr = sys.stderr, err
        try:
            return st.main(['--store', self.s, '--require-idle']), err.getvalue()
        finally:
            sys.stderr = real

    def test_idle_only_while_the_lock_is_free_and_no_factory_process_runs(self):
        lock = os.path.join(self.s, 'WRITER.lock')
        open(lock, 'w').close()
        if st.lock_state(lock) == 'UNKNOWN':
            self.skipTest('/proc/locks is not readable here')
        before = digest(self.s)
        self.assertEqual((st.idle_problems(self.s), self.ask()), ([], (0, '')))
        fd = os.open(lock, os.O_RDONLY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX)
            rc, text = self.ask()
            self.assertEqual(rc, 2)
            self.assertIn('the Factory writer lock of %s is held' % self.s, text)
            self.assertIn('NOT STARTED', text)
        finally:
            os.close(fd)
        p = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(60)', 'factory/cli.py factory', '--synthetic-name-only'])
        try:
            why = []
            for _ in range(50):
                why = st.idle_problems(self.s)
                if why:
                    break
                time.sleep(0.1)
            self.assertEqual(len(why), 1)
            self.assertIn('a campaign, launch or post-seal process is running', why[0])
            self.assertEqual(self.ask()[0], 2)
        finally:
            p.kill()
            p.wait()
        self.assertEqual(self.ask(), (0, ''))
        self.assertEqual(digest(self.s), before, 'asking writes nothing and takes nothing')

    def test_a_store_that_does_not_exist_is_idle(self):
        self.assertEqual(st.idle_problems(os.path.join(self.d, 'no-store')), [])


class Cli(unittest.TestCase):
    def test_the_tool_list_names_what_is_absent_and_what_it_is_for(self):
        ts = st.tools()
        self.assertEqual([t['tool'] for t in ts], ['python', 'git', 'model runtime', 'go', 'node'])
        self.assertTrue(all(t['needed_for'] for t in ts))
        text = '\n'.join(st.render_tools([{'tool': 'go', 'found': None, 'needed_for': 'Mission Control servers and their tests'},
                                          {'tool': 'git', 'found': '2.43.0', 'needed_for': 'x'}]))
        self.assertIn('go ABSENT, git 2.43.0', text)
        self.assertIn('go is absent: needed for Mission Control servers and their tests', text)

    def test_options_are_written_in_full(self):
        with self.assertRaises(SystemExit), redirect_stdout(io.StringIO()):
            real, sys.stderr = sys.stderr, io.StringIO()
            try:
                st.main(['--stor', tempfile.gettempdir()])
            finally:
                sys.stderr = real


def refusal_counts(server, windows):
    return {'schema': 'odys.refusal-counts.v1', 'server': server, 'window_s': 60, 'keep': 60,
            'codes': ['unauthorized', 'forbidden', 'forbidden_origin', 'rate_limited'],
            'windows': [{'start': s, 'counts': c} for s, c in windows]}


class Refusals(Store):
    """The security refusal counts of the Mission Control servers (--refusal-counts) on the same read-only sheet."""

    def counts(self, name, doc):
        d = os.path.join(self.d, 'state')
        os.makedirs(d, exist_ok=True)
        p = os.path.join(d, name)
        with open(p, 'w') as f:
            f.write(doc if isinstance(doc, str) else json.dumps(doc))
        return p

    def run_main(self, *argv):
        buf = io.StringIO()
        with redirect_stdout(buf), mock.patch.dict(os.environ, {'ODYS_BUILD_HOME': os.path.join(self.d, 'no-build')}):
            rc = st.main(list(argv))
        return rc, buf.getvalue()

    def test_the_sheet_shows_the_refusal_warnings(self):
        b = self.counts('brain-REFUSALS.json', refusal_counts('brain', [('2026-11-20T18:00:00Z', {'unauthorized': 30, 'forbidden': 1})]))
        e = self.counts('eval-REFUSALS.json', refusal_counts('eval', []))
        rc, out = self.run_main('--store', os.path.join(self.d, 'no-store'), '--refusal-counts', b, '--refusal-counts', e)
        self.assertEqual(rc, 0)
        self.assertIn('security refusals    1 warning', out)
        self.assertIn('WARNING brain unauthorized: 30 refusals in 60 s from 2026-11-20T18:00:00Z (threshold 20)', out)
        self.assertIn('eval: 0 windows', out)

    def test_the_refusal_section_writes_nothing(self):
        b = self.counts('brain-REFUSALS.json', refusal_counts('brain', [('2026-11-20T18:00:00Z', {'rate_limited': 500})]))
        before = digest(os.path.dirname(b))
        rc, out = self.run_main('--store', self.s, '--json', '--refusal-counts', b)
        self.assertEqual(rc, 0)
        r = json.loads(out)['security_refusals']
        self.assertEqual([(w['server'], w['code'], w['count']) for w in r['warnings']], [('brain', 'rate_limited', 500)])
        self.assertEqual(r['problems'], [])
        self.assertEqual(digest(os.path.dirname(b)), before, 'the sheet must not write beside the count files (no escalation)')

    def test_a_count_file_not_written_yet_is_said_and_is_no_failure(self):
        rc, out = self.run_main('--store', os.path.join(self.d, 'no-store'), '--json',
                                '--refusal-counts', os.path.join(self.d, 'state', 'brain-REFUSALS.json'))
        self.assertEqual(rc, 0)
        r = json.loads(out)['security_refusals']
        self.assertEqual(([f['state'] for f in r['files']], r['warnings'], r['problems']), (['ABSENT'], [], []))

    def test_a_count_file_that_is_not_the_contract_is_a_problem_not_a_crash(self):
        bad = self.counts('brain-REFUSALS.json', dict(refusal_counts('brain', []), token='Bearer x'))
        rc, out = self.run_main('--store', os.path.join(self.d, 'no-store'), '--refusal-counts', bad)
        self.assertEqual(rc, 0)
        self.assertIn('problem: refusal counts', out)
        self.assertNotIn('Bearer', out)

    def test_a_threshold_config_is_read(self):
        b = self.counts('brain-REFUSALS.json', refusal_counts('brain', [('2026-11-20T18:00:00Z', {'forbidden': 2})]))
        c = self.counts('thresholds.json', {'schema': 'odys.refusal-thresholds.v1', 'dedup_s': 600, 'thresholds': {'forbidden': 2}})
        rc, out = self.run_main('--store', os.path.join(self.d, 'no-store'), '--json', '--refusal-counts', b, '--refusal-config', c)
        r = json.loads(out)['security_refusals']
        self.assertEqual((rc, [w['code'] for w in r['warnings']], r['thresholds']), (0, ['forbidden'], {'forbidden': 2}))

    def test_without_count_files_the_sheet_has_no_refusal_section(self):
        rc, out = self.run_main('--store', os.path.join(self.d, 'no-store'), '--json')
        self.assertEqual(rc, 0)
        self.assertNotIn('security_refusals', json.loads(out))


if __name__ == '__main__':
    unittest.main(verbosity=0)
