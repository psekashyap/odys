"""Tests of apps/odys-demo/odys_status.py on SYNTHETIC stores. No lab store is read and no lock of one is touched.

    python3 -I -B apps/odys-demo/test_odys_status.py

The sheet must say exactly what the control plane would say on the same records: the pre-launch guard's reasons (the guard
is run on the same temporary store for comparison; it takes that store's lock, the sheet never does), the catalog's own
answer, and the Factory CLI's selection of records where it differs from the guard's.
"""
import fcntl
import hashlib
import io
import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import time
import unittest
from contextlib import redirect_stdout

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
import live_guard  # noqa: E402
import odys_status as st  # noqa: E402
from v2 import catalog, lab_env, release_proof as rp  # noqa: E402

sys.path.insert(0, os.path.join(REPO, 'ops', 'factory', 'v2', 'tests'))
import test_v2_admission_modes as am  # noqa: E402  (the Factory tests' own helper for a valid ADOPTED policy)
import test_v2_core as core  # noqa: E402
from v2 import host_capacity as hc  # noqa: E402

live_guard.FACTORY_OPS = os.path.join(REPO, 'ops', 'factory')        # compare against the control plane of THIS tree
NOW = 1795200000                                                      # 2026-11-20T18:40:00Z
REV, IMG, RID = 'c' * 40, 'sha256:' + 'e' * 64, 'SYNTHETIC-REL'
MARGIN = 5400


def iso(t):
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(t))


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
        self.s = os.path.join(self.d, 'store')
        for x in ('approved', 'releases'):
            os.makedirs(os.path.join(self.s, x))
        cand = {'fixture': 'SYNTHETIC', 'release_id': RID, 'source': {'revision': REV, 'tree': 't' * 40}, 'binaries': {'arena-ctl': {'sha256': 'b' * 64}}}
        raw = json.dumps(cand).encode()
        with open(os.path.join(self.s, 'releases', 'CANDIDATE.json'), 'wb') as f:
            f.write(raw)
        self.csha = hashlib.sha256(raw).hexdigest()
        self.n = 0
        os.environ['ODYS_FACTORY_OPS'] = os.path.join(self.d, 'no-control-plane')     # never the real launch checkout

    def tearDown(self):
        os.environ.pop('ODYS_FACTORY_OPS', None)
        for r, ds, fs in os.walk(self.d):
            for x in ds + fs:
                p = os.path.join(r, x)
                if not os.path.islink(p):
                    os.chmod(p, os.stat(p).st_mode | stat.S_IWUSR)
        shutil.rmtree(self.d)

    def put(self, name, doc, mtime=None):
        p = os.path.join(self.s, 'approved', name)
        with open(p, 'w') as f:
            f.write(doc if isinstance(doc, str) else json.dumps(doc))
        os.chmod(p, 0o444)
        self.n += 1
        t = mtime if mtime is not None else NOW - 10000 + self.n
        os.utime(p, (t, t))
        return p

    def scope(self, name='LAB-SCOPE-1.json', expires=NOW + 7200, img=IMG, **kw):
        c = 'odys-factory'
        doc = {'fixture': 'SYNTHETIC', 'schema': lab_env.SCOPE_SCHEMA, 'decision': lab_env.SCOPE_DECISION, 'operator': 'synthetic-operator',
               'operator_is_human': True, 'disposable_host_acknowledged': True, 'approved_at': iso(NOW - 3600), 'expires_at': iso(expires),
               'cluster': {'name': c, 'context': 'kind-' + c, 'node_image': lab_env.node_image(lab_env.REPO),
                           'kind_config_sha256': hashlib.sha256(lab_env.kind_config(c, lab_env.REPO).encode()).hexdigest()},
               'runtime_image': {'repository': lab_env.RUNTIME_REPOSITORY, 'digest': img}, 'allowed_actions': ['load_image', 'observability']}
        return self.put(name, doc, **kw)

    def release(self, stamp, expires, **over):
        doc = {'fixture': 'SYNTHETIC', 'schema': rp.LAB_SCHEMA, 'decision': rp.LAB_DECISION, 'assurance_profile': rp.ASSURANCE_FACTORY_LAB,
               'operator': 'synthetic-operator', 'operator_is_human': True, 'allowed_modes': rp.LAB_ALLOWED_MODES, 'reduced_assurance_acknowledgment': rp.LAB_ACK,
               'release': {'release_id': RID, 'candidate_sha256': self.csha, 'source_revision': REV, 'source_tree': 't' * 40, 'binaries': {'arena-ctl': 'b' * 64}},
               'cluster': {'context': 'kind-odys-factory', 'kube_system_uid': 'uid-1'}, 'authorized_at': iso(NOW - 3600), 'expires_at': iso(expires)}
        doc.update(over)
        return self.put('LAB-RELEASE-%s-%s.json' % (RID, stamp), doc)

    def sheet(self, now=NOW):
        before = digest(self.s)
        s = st.collect(self.s, MARGIN, now=now, heavy=lambda: [], pins=(REV, IMG, 'on'))
        self.assertEqual(digest(self.s), before, 'the status sheet must never write to the store')
        return s

    def guard(self, now=NOW):
        return live_guard.check(self.s, REV, IMG, MARGIN, now=now, heavy_scan=False)[0]


class Guard(Store):
    def test_the_sheet_gives_the_guards_own_reasons_on_the_same_records(self):
        steps = [('an empty store', lambda: None),
                 ('a scope that is about to expire', lambda: self.scope(expires=NOW + 600)),
                 ('a valid scope, no release authorization', lambda: self.scope('LAB-SCOPE-2.json')),
                 ('an expired release authorization', lambda: self.release('2026-11-20T150000Z', NOW - 60)),
                 ('one bound to another candidate', lambda: self.release('2026-11-20T160000Z', NOW + 20000, release={
                     'release_id': RID, 'candidate_sha256': 'f' * 64, 'source_revision': REV, 'source_tree': 't' * 40, 'binaries': {'arena-ctl': 'b' * 64}})),
                 ('one not approved by a human', lambda: self.release('2026-11-20T161000Z', NOW + 20000, operator_is_human=False)),
                 ('one that is not valid yet', lambda: self.release('2026-11-20T162000Z', NOW + 20000, authorized_at=iso(NOW + 100))),
                 ('a release authorization inside the margin', lambda: self.release('2026-11-20T170000Z', NOW + 1000)),
                 ('a renewed release authorization', lambda: self.release('2026-11-20T180000Z', NOW + 9000)),
                 ('the scope renewed as well', lambda: self.scope('LAB-SCOPE-3.json', expires=NOW + 8000)),
                 ('another runtime image in the newest scope', lambda: self.scope('LAB-SCOPE-4.json', expires=NOW + 8000, img='sha256:' + 'f' * 64)),
                 ('the STOP latch', lambda: open(os.path.join(self.s, 'STOP'), 'w').close())]
        seen = []
        for name, arrange in steps:
            with self.subTest(name):
                arrange()
                s = self.sheet()
                self.assertEqual(s['pre_launch_guard']['would_refuse'], self.guard(), name)
                self.assertEqual(s['launch_path'], 'CLOSED' if s['pre_launch_guard']['would_refuse'] else 'OPEN_FOR_THE_GUARD')
                facts = live_guard.check(self.s, REV, IMG, MARGIN, now=NOW, heavy_scan=False)[1]
                self.assertEqual(s['release_authorization']['live_guard_expires_at'],
                                 iso(NOW + facts['release_auth_left_s']) if 'release_auth_left_s' in facts else None,
                                 'the expiry the sheet shows for the guard is the one the guard itself found: %s' % name)
                seen.append(bool(s['pre_launch_guard']['would_refuse']))
        self.assertEqual(seen, [True] * 8 + [False, False, True, True], 'the fixture walks through both verdicts')

    def test_open_means_the_last_guarded_launch_is_the_earlier_expiry_minus_the_margin(self):
        self.scope(expires=NOW + 8000)
        self.release('2026-11-20T180000Z', NOW + 9000)
        s = self.sheet()
        self.assertEqual((s['launch_path'], s['last_guarded_launch'], s['release_authorization']['consumers_agree'], s['lab_scope']['consumers_agree']),
                         ('OPEN_FOR_THE_GUARD', iso(NOW + 8000 - MARGIN), True, True))
        self.assertEqual(s['release_authorization']['cluster_binding'], 'NOT_CHECKED_HERE')
        self.assertIn('open for the pre-launch guard; last guarded launch %s' % iso(NOW + 8000 - MARGIN), st.render(s))
        later = self.sheet(now=NOW + 8000 - MARGIN + 1)
        self.assertEqual((later['launch_path'], later['last_guarded_launch']), ('CLOSED', None), 'one second later the guard refuses, and so does the sheet')
        self.assertEqual(later['pre_launch_guard']['would_refuse'], self.guard(now=NOW + 8000 - MARGIN + 1))
        text = st.render(later)
        self.assertIn('to reopen, the operator runs: the next ops/factory/v2/operator/2x-adopt-lab-scope-N.sh (human-only)', text,
                      'the scope is what ran into the margin, so its script is the one named')
        self.assertNotIn('-release-<rev8>.sh', text, 'the release authorization is still outside the margin')
        self.assertIn('60-adopt-catalog-authorization.sh', text, 'and no catalog authorization is in force in this store')
        both = st.render(self.sheet(now=NOW + 9000 - MARGIN + 1))
        self.assertIn('1x-*-release-<rev8>.sh', both)
        self.assertIn('2x-adopt-lab-scope-N.sh', both)

    def test_a_held_writer_lock_and_a_heavy_workload_close_the_path(self):
        self.scope(expires=NOW + 8000)
        self.release('2026-11-20T180000Z', NOW + 9000)
        lock = os.path.join(self.s, 'WRITER.lock')
        open(lock, 'w').close()
        if st.lock_state(lock) == 'UNKNOWN':
            self.skipTest('/proc/locks is not readable here')
        self.assertEqual(self.sheet()['writer_lock'], 'FREE')
        fd = os.open(lock, os.O_RDONLY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX)
            s = st.collect(self.s, MARGIN, now=NOW, heavy=lambda: [], pins=(REV, IMG, 'on'))
            self.assertEqual((s['writer_lock'], s['pre_launch_guard']['would_refuse']), ('HELD', ['another process holds the Factory writer lock']))
        finally:
            os.close(fd)
        s = st.collect(self.s, MARGIN, now=NOW, heavy=lambda: ['go test ./...'], pins=(REV, IMG, 'on'))
        self.assertEqual(s['pre_launch_guard']['would_refuse'], ["heavy background workload running: ['go test ./...']"])

    def test_the_sheet_never_takes_a_lock(self):
        """The sheet asks the guard's own function, and the guard probes the writer lock by taking it. Inside the sheet that
        probe is answered from /proc/locks: the real locking call must never run, with the lock free or held."""
        self.scope(expires=NOW + 8000)
        self.release('2026-11-20T180000Z', NOW + 9000)
        open(os.path.join(self.s, 'WRITER.lock'), 'w').close()
        calls, real = [], fcntl.flock

        def forbidden(fd, op):
            calls.append(op)
            return real(fd, op)

        fcntl.flock = forbidden
        try:
            s = self.sheet()
            with redirect_stdout(io.StringIO()):
                st.main(['--store', self.s, '--json'])
            st.idle_problems(self.s)
        finally:
            fcntl.flock = real
        self.assertEqual(calls, [], 'the status sheet took a lock')
        self.assertEqual(s['pre_launch_guard']['would_refuse'], [])
        import live_guard
        self.assertIs(live_guard.fcntl, fcntl, 'the guard has its own locking module back after the sheet')
        fcntl.flock = forbidden
        try:
            self.assertEqual(self.guard(), [], 'control: the guard itself does take the lock, and this test would see it')
        finally:
            fcntl.flock = real
        self.assertTrue(calls)
        with open(os.path.join(HERE, 'odys_status.py')) as f:
            src = f.read()
        for word in ('import fcntl', 'fcntl.flock(', 'lockf('):
            self.assertNotIn(word, src.split('"""', 2)[2], 'the status sheet must stay lock-free: %s' % word)


    def test_where_the_guard_itself_fails_the_sheet_says_closed(self):
        """The guard does not survive every malformed record. Where it fails outright nothing is launched, and the sheet, which
        asks the guard's own function, says so instead of showing an open path."""
        self.scope(expires=NOW + 8000)
        self.release('2026-11-20T180000Z', NOW + 9000)
        self.assertEqual(self.sheet()['launch_path'], 'OPEN_FOR_THE_GUARD')
        for name in ('LAB-RELEASE-zzz.json', 'LAB-SCOPE-9.json'):          # one more record that is a list, not an object
            with self.subTest(name):
                p = self.put(name, '[]')
                with self.assertRaises(AttributeError):
                    self.guard()                                           # control: the real guard fails on this store
                s = self.sheet()
                self.assertEqual(s['launch_path'], 'CLOSED')
                self.assertIn('the pre-launch guard itself fails on this store (AttributeError', s['pre_launch_guard']['would_refuse'][0])
                self.assertIn('launch path           CLOSED', st.render(s))
                self.assertIsNone(s['last_guarded_launch'])
                os.chmod(p, 0o644)
                os.remove(p)
                self.assertEqual(self.sheet()['launch_path'], 'OPEN_FOR_THE_GUARD')

    def test_a_writer_lock_the_guard_cannot_open_closes_the_path(self):
        if os.geteuid() == 0:
            self.skipTest('root opens every file')
        self.scope(expires=NOW + 8000)
        self.release('2026-11-20T180000Z', NOW + 9000)
        lock = os.path.join(self.s, 'WRITER.lock')
        open(lock, 'w').close()
        os.chmod(lock, 0)
        with self.assertRaises(PermissionError):
            self.guard()
        s = st.collect(self.s, MARGIN, now=NOW, heavy=lambda: [], pins=(REV, IMG, 'on'))
        self.assertEqual(s['launch_path'], 'CLOSED')
        self.assertIn('the pre-launch guard itself fails on this store (PermissionError', s['pre_launch_guard']['would_refuse'][0])

    def test_an_expiry_the_guard_cannot_read_is_no_authorization(self):
        self.scope(expires=NOW + 8000)
        self.release('2026-11-20T180000Z', NOW + 9000, expires_at='2026-11-20T21:09:60Z')      # second 60: the guard's parser refuses it
        s = self.sheet()
        self.assertEqual(s['pre_launch_guard']['would_refuse'], self.guard())
        self.assertEqual(s['pre_launch_guard']['would_refuse'], ['no valid human FACTORY_LAB authorization bound to the installed release'])
        self.assertEqual((s['launch_path'], s['release_authorization']['live_guard_expires_at']), ('CLOSED', None))

    def test_a_dangling_stop_latch_closes_the_path(self):
        """The guard reads the latch with a test that follows links; the Factory's preflight does not, and refuses. The sheet
        shows the latch as the Factory reads it."""
        self.scope(expires=NOW + 8000)
        self.release('2026-11-20T180000Z', NOW + 9000)
        os.symlink(os.path.join(self.d, 'nowhere'), os.path.join(self.s, 'STOP'))
        self.assertEqual(self.guard(), [], 'control: the guard does not see a dangling link')
        s = st.collect(self.s, MARGIN, now=NOW, heavy=lambda: [], pins=(REV, IMG, 'on'))
        self.assertTrue(s['stop_latch'])
        self.assertEqual(s['launch_path'], 'CLOSED')
        self.assertIn('the STOP latch is a dangling link', s['pre_launch_guard']['would_refuse'][0])
        self.assertIn('STOP latch            SET', st.render(s))
        os.remove(os.path.join(self.s, 'STOP'))

    def test_what_cannot_be_read_is_neither_open_nor_idle(self):
        self.scope(expires=NOW + 8000)
        self.release('2026-11-20T180000Z', NOW + 9000)
        open(os.path.join(self.s, 'WRITER.lock'), 'w').close()
        real = st.lock_state
        st.lock_state = lambda path, st_=None: 'UNKNOWN'           # a host without a readable lock table
        try:
            s = st.collect(self.s, MARGIN, now=NOW, heavy=lambda: [], pins=(REV, IMG, 'on'))
            self.assertEqual(s['launch_path'], 'CLOSED')
            self.assertIn('the state of the Factory writer lock cannot be read here', s['pre_launch_guard']['would_refuse'][-1])
            self.assertEqual(len(st.idle_problems(self.s)), 1)
            self.assertIn('cannot be read', st.idle_problems(self.s)[0])
        finally:
            st.lock_state = real
        import requalify_campaign as rq
        real, rq.busy_processes = rq.busy_processes, lambda: None
        try:
            self.assertEqual(st.idle_problems(self.s), ['the process table cannot be read'])
        finally:
            rq.busy_processes = real

    def test_the_heavy_scan_leaves_out_only_its_own_process(self):
        p = subprocess.Popen(['python3', '-c', 'import time; time.sleep(60)', 'a line that names odys_status and runs go test ./...'],
                             executable=sys.executable)   # a short argv[0]: the scan keeps 100 characters of a line
        try:
            seen = False
            for _ in range(50):
                found = st.heavy_processes()
                if found is None:
                    self.skipTest('the process table is not readable here')
                seen = any('names odys_status and runs go test' in x for x in found)
                if seen:
                    break
                time.sleep(0.1)
            self.assertTrue(seen, 'a heavy process is listed whatever else its command line names')
        finally:
            p.kill()
            p.wait()


class Idle(Store):
    """`odys plan` takes the Factory writer lock for an instant, and a campaign that meets a competing writer stops. It asks
    this first."""

    def ask(self):
        err = io.StringIO()
        real, sys.stderr = sys.stderr, err
        try:
            return st.main(['--store', self.s, '--require-idle']), err.getvalue()
        finally:
            sys.stderr = real

    def test_idle_only_while_the_lock_is_free_and_no_campaign_process_runs(self):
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
        p = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(60)', 'apps/odys-demo/live_campaign.py', '--mode', 'synthetic-name-only'])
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


class Selection(Store):
    def test_an_unreadable_newest_scope_fails_the_cli_and_is_skipped_by_the_guard_and_both_are_shown(self):
        self.scope('LAB-SCOPE-1.json', expires=NOW + 8000)
        self.release('2026-11-20T180000Z', NOW + 9000)
        self.put('LAB-SCOPE-2.json', '{"decision": "APPROVE_LAB_INFRA", ')       # newest by modification time, truncated
        s = self.sheet()
        self.assertEqual(s['lab_scope']['record'], 'LAB-SCOPE-1.json', 'the guard and the catalog skip the unreadable record')
        self.assertEqual(s['lab_scope']['factory_cli_selects']['record'], 'LAB-SCOPE-2.json')
        self.assertIn('the Factory CLI would fail on this record', s['lab_scope']['factory_cli_selects']['problem'])
        self.assertFalse(s['lab_scope']['consumers_agree'])
        self.assertFalse(s['consumers_agree'])
        self.assertEqual(s['pre_launch_guard']['would_refuse'], self.guard())
        self.assertIn('CONSUMERS DISAGREE: LAB-SCOPE-2.json the Factory CLI would fail on this record', st.render(s))

    def test_the_cli_reads_the_last_named_release_authorization_the_guard_the_latest_valid_one(self):
        self.scope(expires=NOW + 8000)
        self.release('2026-11-20T170000Z', NOW + 9000)                           # still valid, expires later
        self.release('2026-11-20T180000Z', NOW - 60)                             # named last, already expired
        s = self.sheet()
        ra = s['release_authorization']
        self.assertEqual((ra['factory_cli']['record'], ra['live_guard_expires_at'], ra['catalog_expires_at'], ra['consumers_agree']),
                         ('LAB-RELEASE-%s-2026-11-20T180000Z.json' % RID, iso(NOW + 9000), iso(NOW + 9000), False))
        self.assertTrue(any('expire' in w or 'valid' in w or 'outside' in w for w in ra['factory_cli']['problems']), ra['factory_cli']['problems'])
        self.assertIn('CONSUMERS DISAGREE: the CLI and the guard do not select the same authorization', st.render(s))
        self.assertEqual(s['pre_launch_guard']['would_refuse'], self.guard(), 'the guard itself is satisfied; the sheet still shows the disagreement')

    def test_the_selection_rules_are_still_the_control_planes(self):
        """The sheet repeats two lines of factory_cli.lab_context. If they change, this test fails and the sheet must follow."""
        with open(os.path.join(REPO, 'ops', 'factory', 'v2', 'factory_cli.py')) as f:
            src = f.read()
        self.assertIn("scopes = sorted(glob.glob(os.path.join(store_root, 'approved', 'LAB-SCOPE*.json')), key=os.path.getmtime)", src)
        self.assertIn("for p in sorted(glob.glob(os.path.join(store_root, 'approved', 'LAB-RELEASE-%s-*.json' % cand['release_id'])), reverse=True):", src)

    def test_the_catalog_block_is_the_catalogs_own_answer(self):
        self.scope(expires=NOW + 8000)
        self.release('2026-11-20T180000Z', NOW + 9000)
        s = self.sheet()
        grec, gwhy = catalog.governing(self.s, NOW)
        self.assertEqual((grec, s['catalog']['state'], s['catalog']['record']), (None, 'NONE', None), 'no catalog authorization in this store')
        self.put('CATALOG-AUTH-1.json', '{"release": ')                           # unreadable: it governs, and refuses
        s = self.sheet()
        grec, gwhy = catalog.governing(self.s, NOW)
        self.assertEqual((s['catalog']['state'], s['catalog']['record'], s['catalog']['problems']), ('NOT_IN_FORCE', 'CATALOG-AUTH-1.json', gwhy))
        self.assertEqual({k: v['state'] for k, v in s['catalog']['scenarios'].items()}, {k: catalog.route(self.s, k, NOW)['state'] for k in catalog.SCENARIOS})
        self.assertIn('catalog authorization CATALOG-AUTH-1.json  NOT_IN_FORCE', st.render(s))


def host(avail=60.0, balloon_now=0.0, disk=120.0):
    return {'mem_total_gib': 64.0, 'mem_available_gib': avail, 'balloon_present': True, 'balloon_deflate_on_oom': True,
            'balloon_now_gib': balloon_now, 'cpus': 8, 'disk_free_gib': disk, 'at': 'x'}


class Host(Store):
    def adopt(self):
        policy = am.adopted_policy(core.env(), os.path.join(self.d, 'policy-store'))      # floors: 51 GiB memory, 6 GiB disk (the candidate default)
        self.put('POLICY-SYNTHETIC.ADOPTED.json', policy)
        return policy

    def test_without_an_adopted_policy_the_gate_is_not_evaluated_and_never_shown_as_met(self):
        s = st.collect(self.s, MARGIN, now=NOW, heavy=lambda: [], pins=(REV, IMG, 'on'), probe=host)
        self.assertEqual((s['host']['meets_host_gate_now'], s['host']['policy']), (None, None))
        self.assertIn('no ADOPTED safety policy', s['host']['reasons'][0])
        self.assertIn('host gate         not evaluated', st.render(s))

    def test_the_host_block_is_the_factorys_own_gate_on_one_sample(self):
        policy = self.adopt()
        for name, sample in (('a settled host', host()), ('an inflated balloon', host(balloon_now=3.0)), ('low memory', host(avail=20.0)),
                             ('low disk', host(disk=5.9)), ('all three', host(avail=20.0, balloon_now=3.0, disk=5.0)),
                             ('disk at the floor', host(disk=6.0))):
            with self.subTest(name):
                before = digest(self.s)
                s = st.collect(self.s, MARGIN, now=NOW, heavy=lambda: [], pins=(REV, IMG, 'on'), probe=lambda: sample)
                self.assertEqual(digest(self.s), before)
                t = [0.0]                    # the gate itself, given no time to wait: its first sample is its verdict on this host state
                g = hc.host_gate(policy, probe_fn=lambda: sample, sleep=lambda x: t.__setitem__(0, t[0] + 1e9), clock=lambda: t[0])
                self.assertEqual((s['host']['meets_host_gate_now'], s['host']['reasons']), (g['samples'][0]['clean'], g['samples'][0]['reasons']))
                self.assertEqual(s['host']['policy'], 'POLICY-SYNTHETIC.ADOPTED.json')
                self.assertEqual(s['host']['meets_host_gate_now'], name in ('a settled host', 'disk at the floor'))
                if name == 'all three':
                    self.assertIn('disk free 5.0 GiB < host-gate floor 6 GiB', st.render(s))
                    self.assertIn('host gate         NOT MET now', st.render(s))

    def test_a_policy_the_factory_would_refuse_is_reported_not_guessed(self):
        self.put('POLICY-SYNTHETIC.ADOPTED.json', {'policy_id': 'SYNTHETIC', 'limits': {}})
        s = st.collect(self.s, MARGIN, now=NOW, heavy=lambda: [], pins=(REV, IMG, 'on'), probe=host)
        self.assertIsNone(s['host']['meets_host_gate_now'])
        self.assertIn('could not be evaluated: PolicyRefused', s['host']['reasons'][0])

    def test_the_policy_selection_is_still_the_control_planes(self):
        with open(os.path.join(REPO, 'ops', 'factory', 'v2', 'factory_cli.py')) as f:
            self.assertIn("pols = sorted(glob.glob(os.path.join(store_root, 'approved', 'POLICY-*.ADOPTED.json')), key=os.path.getmtime)", f.read())


class ControlPlane(unittest.TestCase):
    """The live launch path runs a separate checkout. The sheet must say which commit it is and whether it is this code."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='odys-cp-')

    def tearDown(self):
        shutil.rmtree(self.d)

    def checkout(self, name, files, commit=True):
        import subprocess
        top = os.path.join(self.d, name)
        for rel, body in files.items():
            p = os.path.join(top, 'ops', 'factory', rel)
            os.makedirs(os.path.dirname(p), exist_ok=True)
            with open(p, 'w') as f:
                f.write(body)
        if commit:
            # no automatic maintenance or gc: a newer git runs it detached after a commit, writing in .git while it is digested
            g = lambda *a: subprocess.run(['git', '-C', top, '-c', 'user.name=t', '-c', 'user.email=t@invalid', '-c', 'maintenance.auto=false',  # noqa: E731
                                           '-c', 'gc.auto=0'] + list(a), check=True, capture_output=True)
            g('init', '-q')
            g('add', '-A')
            g('commit', '-q', '-m', 'x')
        return top

    def test_the_same_sources_another_commit_and_a_changed_file_are_told_apart(self):
        files = {'v2/cli.py': 'A\n', 'v2/factory_cli.py': 'B\n', 'v2/operator/60.sh': 'C\n', 'v2/tests/test_x.py': 'ignored\n'}
        mine = self.checkout('mine', files, commit=False)
        same = self.checkout('same', dict(files, **{'v2/tests/test_x.py': 'tests are not launch code\n'}))
        c = st.launch_control_plane(repo=mine, ops=os.path.join(same, 'ops', 'factory'))
        self.assertEqual((c['present'], c['is_this_checkout'], c['clean'], c['differing_files'], c['files_compared']), (True, False, True, [], 3))
        self.assertRegex(c['git_head'], r'^[0-9a-f]{40}$')
        self.assertIn('the same control-plane files as this checkout (3 files)', st.render_control_plane(c)[0])
        other = self.checkout('other', dict(files, **{'v2/factory_cli.py': 'CHANGED\n', 'v2/catalog.py': 'only there\n'}))
        c = st.launch_control_plane(repo=mine, ops=os.path.join(other, 'ops', 'factory'))
        self.assertEqual(c['differing_files'], ['v2/catalog.py', 'v2/factory_cli.py'])
        text = '\n'.join(st.render_control_plane(c))
        self.assertIn('2 of 4 control-plane files differ from this checkout: v2/catalog.py, v2/factory_cli.py', text)
        self.assertIn('nothing pins its revision: confirm it before a launch', text)
        with open(os.path.join(other, 'ops', 'factory', 'v2', 'cli.py'), 'a') as f:
            f.write('edited after the commit\n')
        self.assertIn('(TRACKED CHANGES)', st.render_control_plane(st.launch_control_plane(repo=mine, ops=os.path.join(other, 'ops', 'factory')))[0])

    def test_a_difference_outside_the_python_sources_is_a_difference(self):
        """The control plane is more than its Python files: the lab scope is checked against the cluster definition."""
        files = {'v2/cli.py': 'A\n', 'env/kind-arena.yaml': 'nodes: 1\n', 'v2/__pycache__/cli.cpython-312.pyc': 'cache\n', 'v2/stale.pyc': 'cache\n'}
        mine = self.checkout('mine', files, commit=False)
        other = self.checkout('other', dict(files, **{'env/kind-arena.yaml': 'nodes: 2\n', 'v2/__pycache__/cli.cpython-312.pyc': 'other cache\n',
                                                      'v2/stale.pyc': 'other cache\n'}))
        c = st.launch_control_plane(repo=mine, ops=os.path.join(other, 'ops', 'factory'))
        self.assertEqual((c['differing_files'], c['files_compared']), (['env/kind-arena.yaml'], 2))

    def test_no_separate_checkout_and_this_checkout_are_said_plainly(self):
        mine = self.checkout('mine', {'v2/cli.py': 'A\n'}, commit=False)
        c = st.launch_control_plane(repo=mine, ops=os.path.join(self.d, 'absent'))
        self.assertEqual((c['present'], c['git_head']), (False, None))
        self.assertIn('a live launch cannot be started from this host', st.render_control_plane(c)[0])
        c = st.launch_control_plane(repo=mine, ops=os.path.join(mine, 'ops', 'factory'))
        self.assertTrue(c['is_this_checkout'])
        self.assertIn('this checkout', st.render_control_plane(c)[0])

    def test_reading_the_other_checkout_changes_nothing_in_it(self):
        files = {'v2/cli.py': 'A\n'}
        mine, other = self.checkout('mine', files, commit=False), self.checkout('other', files)
        before = digest(other)
        st.launch_control_plane(repo=mine, ops=os.path.join(other, 'ops', 'factory'))
        self.assertEqual(digest(other), before, 'not even the index of the other checkout is refreshed')


class Cli(unittest.TestCase):
    def test_the_tool_list_names_what_is_absent_and_what_it_is_for(self):
        ts = st.tools()
        self.assertEqual([t['tool'] for t in ts], ['python', 'git', 'model runtime', 'go', 'node'])
        self.assertTrue(all(t['needed_for'] for t in ts))
        text = '\n'.join(st.render_tools([{'tool': 'go', 'found': None, 'needed_for': 'Mission Control servers and their tests'},
                                          {'tool': 'git', 'found': '2.43.0', 'needed_for': 'x'}]))
        self.assertIn('go ABSENT, git 2.43.0', text)
        self.assertIn('go is absent: needed for Mission Control servers and their tests', text)

    def test_without_a_store_it_says_so_and_shows_the_pins(self):
        buf = io.StringIO()
        with redirect_stdout(buf):
            rc = st.main(['--store', os.path.join(tempfile.gettempdir(), 'odys-no-such-store')])
        self.assertEqual(rc, 0)
        self.assertIn('no Factory store at', buf.getvalue())
        self.assertIn('Nothing is authorized here', buf.getvalue())

    def test_a_control_plane_that_is_not_one_is_refused_plainly(self):
        d = tempfile.mkdtemp(prefix='odys-status-cli-')
        try:
            p = subprocess.run([sys.executable, '-I', '-B', os.path.join(HERE, 'odys_status.py'), '--store', d],
                               env=dict(os.environ, ODYS_FACTORY_OPS=os.path.join(d, 'nothing-here')), capture_output=True, text=True)
            self.assertEqual(p.returncode, 2, p.stderr)
            self.assertIn('holds no Factory control plane', p.stderr)
            self.assertNotIn('Traceback', p.stderr)
        finally:
            shutil.rmtree(d)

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
        with redirect_stdout(buf):
            rc = st.main(list(argv))
        return rc, buf.getvalue()

    def test_without_a_store_the_sheet_shows_the_refusal_warnings(self):
        b = self.counts('brain-REFUSALS.json', refusal_counts('brain', [('2026-11-20T18:00:00Z', {'unauthorized': 30, 'forbidden': 1})]))
        e = self.counts('eval-REFUSALS.json', refusal_counts('eval', []))
        rc, out = self.run_main('--store', os.path.join(self.d, 'no-store'), '--refusal-counts', b, '--refusal-counts', e)
        self.assertEqual(rc, 0)
        self.assertIn('security refusals    1 warning', out)
        self.assertIn('WARNING brain unauthorized: 30 refusals in 60 s from 2026-11-20T18:00:00Z (threshold 20)', out)
        self.assertIn('eval: 0 windows', out)

    def test_with_a_store_the_sheet_carries_the_refusal_section_and_writes_nothing(self):
        self.scope(expires=NOW + 8000)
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
