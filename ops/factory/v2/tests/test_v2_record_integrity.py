"""Tests of record persistence: a record is stored completely, or not at all, and a recorded hash is the hash of the file.

    python3 -I -B ops/factory/v2/tests/test_v2_record_integrity.py

Covers common.write_once / write_bytes_once / write_all (the writer of the Factory's sealed records), the staging writer
of launch_prep, the Brain's and the live observer's record writers, the timestamp reader of the model-detection
evaluator and the heavy-lock path of the post-seal pipeline. Storage faults are simulated by replacing os.write: a short
write (fewer bytes than asked), a write that makes no progress, a full disk (ENOSPC) and an interruption after the
first bytes.
"""
import errno
import hashlib
import importlib.util
import json
import multiprocessing
import os
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.abspath(os.path.join(HERE, '..', '..', '..', '..'))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2 import common, launch_prep  # noqa: E402

REAL_WRITE = os.write


def _race_writer(args):
    """Child process: write this writer's own content to every path; report the hash, or EXISTS when another writer won."""
    d, k, n = args
    out = {}
    for i in range(n):
        name = 'race-%02d.json' % i
        try:
            out[name] = common.write_once(os.path.join(d, name), {'writer': k, 'pad': 'p' * (4000 + 500 * k)})
        except FileExistsError:
            out[name] = 'EXISTS'
    return out


def _slow_writer(args):
    """Child process: write one record a few bytes at a time, with pauses, so that others can watch or kill it."""
    path, obj, chunk, pause = args

    def slow(fd, data):
        time.sleep(pause)
        return REAL_WRITE(fd, bytes(data[:chunk]))
    os.write = slow
    return common.write_once(path, obj)


def _poll_reader(path, want, ready, report):
    """Child process: poll the final path until it holds the complete record; record every other size it saw."""
    seen = {'absent': 0, 'complete': 0, 'partial': []}
    with open(ready, 'w'):
        pass
    deadline = time.time() + 45
    while time.time() < deadline and seen['complete'] < 3:
        try:
            with open(path, 'rb') as f:
                n = len(f.read())
        except FileNotFoundError:
            seen['absent'] += 1
            continue
        if n == want:
            seen['complete'] += 1
        else:
            seen['partial'].append(n)
    with open(report, 'w') as f:
        json.dump(seen, f)


def run_children(fn, argsets):
    """Run fn(args) in one forked process per argument set, started together; their results in order."""
    with multiprocessing.get_context('fork').Pool(len(argsets)) as pool:
        return pool.map(fn, argsets)


def load(name, *rel):
    """A module of another component, loaded by path (they are scripts with their own import roots)."""
    path = os.path.join(REPO, *rel)
    spec = importlib.util.spec_from_file_location(name, path)
    mod = importlib.util.module_from_spec(spec)
    old = list(sys.path)
    sys.path.insert(0, os.path.dirname(path))
    try:
        spec.loader.exec_module(mod)
    finally:
        sys.path[:] = old
    return mod


def short(n):
    """os.write that stores at most n bytes per call."""
    return lambda fd, data: REAL_WRITE(fd, bytes(data[:n]))


def full_after(n):
    """os.write that stores n bytes in all, then reports a full disk."""
    left = [n]

    def write(fd, data):
        if left[0] <= 0:
            raise OSError(errno.ENOSPC, 'No space left on device')
        k = REAL_WRITE(fd, bytes(data[:left[0]]))
        left[0] -= k
        return k
    return write


class Records(unittest.TestCase):
    def setUp(self):
        self.d = os.path.realpath(tempfile.mkdtemp(prefix='odys-records-'))
        self.path = os.path.join(self.d, 'RECORD.json')
        self.obj = {'schema': 'synthetic', 'values': list(range(200)), 'text': 'x' * 500}
        self.bytes = (json.dumps(self.obj, indent=1, sort_keys=True) + '\n').encode()

    def tearDown(self):
        shutil.rmtree(self.d)

    def on_disk(self, path=None):
        with open(path or self.path, 'rb') as f:
            return f.read()

    def assert_nothing_left(self):
        self.assertEqual(os.listdir(self.d), [], 'no record and no temporary file')

    # ------------------------------------------------------------------------------- common.write_once
    def test_the_returned_hash_is_the_hash_of_the_stored_file(self):
        sha = common.write_once(self.path, self.obj)
        self.assertEqual(self.on_disk(), self.bytes)
        self.assertEqual(sha, hashlib.sha256(self.on_disk()).hexdigest())
        self.assertEqual(sha, common.sha256_file(self.path))
        self.assertEqual(os.stat(self.path).st_mode & 0o777, 0o444)
        self.assertEqual(os.listdir(self.d), ['RECORD.json'])
        common.write_once(os.path.join(self.d, 'OTHER.json'), self.obj, mode=0o644)
        self.assertEqual(os.stat(os.path.join(self.d, 'OTHER.json')).st_mode & 0o777, 0o644)

    def test_a_short_write_is_completed_not_recorded_short(self):
        """The defect: os.write stored 10 bytes, the file stayed 10 bytes long, and the hash returned was that of the
        bytes that were meant to be written."""
        with mock.patch('os.write', short(10)):
            sha = common.write_once(self.path, self.obj)
        self.assertEqual(self.on_disk(), self.bytes)
        self.assertEqual(sha, common.sha256_file(self.path))

    def test_a_full_disk_leaves_no_record(self):
        for stored in (0, 1, 10, len(self.bytes) - 1):
            with self.subTest(stored=stored):
                with mock.patch('os.write', full_after(stored)), self.assertRaises(OSError) as cm:
                    common.write_once(self.path, self.obj)
                self.assertEqual(cm.exception.errno, errno.ENOSPC)
                self.assert_nothing_left()
        self.assertEqual(common.write_once(self.path, self.obj), common.sha256_file(self.path), 'and the record can be written afterwards')

    def test_a_write_that_makes_no_progress_is_an_error(self):
        with mock.patch('os.write', lambda fd, data: 0), self.assertRaises(common.IncompleteWrite):
            common.write_once(self.path, self.obj)
        self.assert_nothing_left()

    def test_an_interrupted_write_leaves_no_record(self):
        def interrupted(fd, data):
            REAL_WRITE(fd, bytes(data[:7]))
            raise KeyboardInterrupt
        with mock.patch('os.write', interrupted), self.assertRaises(KeyboardInterrupt):
            common.write_once(self.path, self.obj)
        self.assert_nothing_left()

    def test_bytes_that_do_not_read_back_are_refused(self):
        with mock.patch.object(common, 'sha256_file', lambda p: '0' * 64), self.assertRaises(common.IncompleteWrite):
            common.write_once(self.path, self.obj)
        self.assert_nothing_left()

    def test_an_existing_record_is_never_replaced(self):
        common.write_once(self.path, self.obj)
        before = self.on_disk()
        with self.assertRaises(FileExistsError):
            common.write_once(self.path, {'other': 1})
        self.assertEqual(self.on_disk(), before)
        self.assertEqual(os.listdir(self.d), ['RECORD.json'])
        link = os.path.join(self.d, 'LINK.json')
        os.symlink(os.path.join(self.d, 'elsewhere.json'), link)               # a dangling link is not written through
        with self.assertRaises(FileExistsError):
            common.write_once(link, self.obj)
        self.assertFalse(os.path.exists(os.path.join(self.d, 'elsewhere.json')))

    def test_a_second_writer_that_wins_the_race_is_not_overwritten(self):
        real_link = os.link

        def raced(src, dst, **kw):
            with open(dst, 'w') as f:                                          # the other writer publishes first
                f.write('theirs')
            return real_link(src, dst, **kw)
        with mock.patch('os.link', raced), self.assertRaises(FileExistsError):
            common.write_once(self.path, self.obj)
        self.assertEqual(self.on_disk(), b'theirs')
        self.assertEqual(os.listdir(self.d), ['RECORD.json'])

    def writers(self):
        brain = load('odys_brain_cli_writers', 'apps', 'odys-brain', 'brain.py')
        obs = load('odys_live_observer_writers', 'apps', 'odys-demo', 'live_observer.py')
        return (('common', common.write_once, FileExistsError), ('brain', brain.write_once, brain.Refused), ('observer', obs.write_once, FileExistsError))

    def test_a_filesystem_without_hard_links_is_refused_with_nothing_published(self):
        """Fail closed. Without link(2) a complete record cannot get its final name atomically and exclusively; creating the
        final name and then writing into it would expose a partial record. So nothing is written at all."""
        for name, write, _ in self.writers():
            for code in (errno.EPERM, errno.ENOTSUP, errno.EOPNOTSUPP, errno.ENOSYS):
                with self.subTest(name=name, errno=code):
                    with mock.patch('os.link', side_effect=OSError(code, os.strerror(code))), self.assertRaises(OSError) as cm:
                        write(self.path, self.obj)
                    if name != 'brain':
                        self.assertIsInstance(cm.exception, common.AtomicPublishUnavailable)
                        self.assertIn('not written', str(cm.exception))
                    self.assert_nothing_left()
        with mock.patch('os.link', side_effect=OSError(errno.EACCES, 'Permission denied')), self.assertRaises(PermissionError):
            common.write_once(self.path, self.obj)                             # any other link error is passed on as it is
        self.assert_nothing_left()

    def test_a_directory_that_cannot_be_flushed_is_refused_before_anything_is_published(self):
        real = os.fsync

        def no_dir_fsync(fd):
            if stat.S_ISDIR(os.fstat(fd).st_mode):
                raise OSError(errno.EINVAL, 'Invalid argument')
            return real(fd)
        for name, write, _ in self.writers():
            with self.subTest(name):
                with mock.patch('os.fsync', no_dir_fsync), self.assertRaises(OSError) as cm:
                    write(self.path, self.obj)
                if name != 'brain':
                    self.assertIsInstance(cm.exception, common.AtomicPublishUnavailable)
                self.assert_nothing_left()

    def test_a_flush_that_fails_after_publication_is_reported_as_not_durable(self):
        real, seen = os.fsync, []

        def second_dir_fsync_fails(fd):
            if stat.S_ISDIR(os.fstat(fd).st_mode):
                seen.append(1)
                if len(seen) == 2:
                    raise OSError(errno.EIO, 'Input/output error')
            return real(fd)
        with mock.patch('os.fsync', second_dir_fsync_fails), self.assertRaises(common.NotDurable) as cm:
            common.write_once(self.path, self.obj)
        self.assertNotIsInstance(cm.exception, common.IncompleteWrite, 'the two failures are told apart')
        self.assertNotIsInstance(cm.exception, FileExistsError, 'and it is not mistaken for a record that was already there')
        self.assertEqual(self.on_disk(), self.bytes, 'the record is complete: the error says it is not known to be durable')
        self.assertEqual(os.listdir(self.d), ['RECORD.json'])
        self.assertEqual((cm.exception.record_path, cm.exception.record_sha256), (self.path, common.sha256_file(self.path)))
        # a caller that retries: the record is there, so the retry is refused like any second write. Nothing is replaced,
        # repaired or flushed again, whether the retry carries the same content or other content
        for again in (self.obj, {'other': 1}):
            with self.assertRaises(FileExistsError):
                common.write_once(self.path, again)
            self.assertEqual(self.on_disk(), self.bytes)
        self.assertEqual(os.listdir(self.d), ['RECORD.json'])

    def test_the_brain_writer_has_the_same_semantics_after_publication(self):
        brain = load('odys_brain_cli_notdurable', 'apps', 'odys-brain', 'brain.py')
        real, seen = os.fsync, []

        def second_dir_fsync_fails(fd):
            if stat.S_ISDIR(os.fstat(fd).st_mode):
                seen.append(1)
                if len(seen) == 2:
                    raise OSError(errno.EIO, 'Input/output error')
            return real(fd)
        with mock.patch('os.fsync', second_dir_fsync_fails), self.assertRaises(brain.NotDurable) as cm:
            brain.write_once(self.path, self.obj)
        self.assertNotIsInstance(cm.exception, brain.Refused)
        self.assertEqual(self.on_disk(), self.bytes)
        with self.assertRaises(brain.Refused):
            brain.write_once(self.path, self.obj)                              # the retry: refused, the record untouched
        self.assertEqual((self.on_disk(), os.listdir(self.d)), (self.bytes, ['RECORD.json']))
        calls, real_link = [], os.link

        def fsync(fd):
            calls.append('fsync-dir' if stat.S_ISDIR(os.fstat(fd).st_mode) else 'fsync-file')
            return real(fd)

        def link(src, dst, **kw):
            calls.append('link')
            self.assertEqual((os.stat(src).st_size, os.stat(src).st_mode & 0o777), (len(self.bytes), 0o444))
            return real_link(src, dst, **kw)
        other = os.path.join(self.d, 'other.json')
        with mock.patch('os.fsync', fsync), mock.patch('os.link', link):
            brain.write_once(other, self.obj)
        self.assertEqual(calls, ['fsync-file', 'fsync-dir', 'link', 'fsync-dir'], 'the same order as the shared writer')

    def test_a_file_flush_that_fails_leaves_nothing(self):
        real = os.fsync

        def file_fsync_fails(fd):
            if stat.S_ISREG(os.fstat(fd).st_mode):
                raise OSError(errno.EIO, 'Input/output error')
            return real(fd)
        for name, write, _ in self.writers():
            with self.subTest(name), mock.patch('os.fsync', file_fsync_fails), self.assertRaises(OSError):
                write(self.path, self.obj)
            self.assert_nothing_left()

    def test_a_mode_change_that_fails_leaves_nothing(self):
        for name, write, _ in self.writers():
            with self.subTest(name), mock.patch('os.fchmod', side_effect=PermissionError(errno.EPERM, 'Operation not permitted')), \
                    self.assertRaises(PermissionError):
                write(self.path, self.obj)
            self.assert_nothing_left()

    def test_the_order_is_data_flush_directory_flush_link_directory_flush(self):
        """The final name must not exist before the data and the directory were flushed."""
        calls, real_fsync, real_link = [], os.fsync, os.link

        def fsync(fd):
            calls.append('fsync-dir' if stat.S_ISDIR(os.fstat(fd).st_mode) else 'fsync-file')
            self.assertEqual(os.path.lexists(self.path), calls.count('link') == 1)
            return real_fsync(fd)

        def link(src, dst, **kw):
            calls.append('link')
            self.assertEqual(os.stat(src).st_size, len(self.bytes), 'the temporary file is complete when it is linked')
            self.assertEqual(os.stat(src).st_mode & 0o777, 0o444, 'and already has its final mode')
            return real_link(src, dst, **kw)
        with mock.patch('os.fsync', fsync), mock.patch('os.link', link):
            common.write_once(self.path, self.obj)
        self.assertEqual(calls, ['fsync-file', 'fsync-dir', 'link', 'fsync-dir'])

    def test_a_directory_without_write_permission_is_an_error_and_nothing_changes(self):
        if os.geteuid() == 0:
            self.skipTest('root is not stopped by directory permissions')
        os.chmod(self.d, 0o500)
        try:
            for name, write, _ in self.writers():
                with self.subTest(name), self.assertRaises(PermissionError):
                    write(self.path, self.obj)
            self.assertEqual(os.listdir(self.d), [])
        finally:
            os.chmod(self.d, 0o700)

    def test_a_temporary_name_that_cannot_be_removed_does_not_spoil_the_record(self):
        with mock.patch('os.unlink', side_effect=OSError(errno.EBUSY, 'busy')):
            sha = common.write_once(self.path, self.obj)
        self.assertEqual((self.on_disk(), sha), (self.bytes, common.sha256_file(self.path)))
        left = [x for x in os.listdir(self.d) if x != 'RECORD.json']
        self.assertEqual(len(left), 1)
        self.assertTrue(left[0].startswith('.RECORD.json.') and left[0].endswith('.tmp'), 'hidden, and never matched as a record')
        self.assertEqual(self.on_disk(os.path.join(self.d, left[0])), self.bytes, 'a leftover is itself complete')

    # ------------------------------------------------------------------------------- other processes
    def test_of_many_processes_writing_one_record_exactly_one_wins_and_the_record_is_whole(self):
        """Adversarial: 8 processes started together, 25 paths each, every process writes its own content to every path."""
        results = run_children(_race_writer, [(self.d, k, 25) for k in range(8)])
        self.assertEqual(sorted(os.listdir(self.d)), sorted('race-%02d.json' % i for i in range(25)), 'no temporary file is left')
        for i in range(25):
            name = 'race-%02d.json' % i
            winners = [(k, r[name]) for k, r in enumerate(results) if r[name] != 'EXISTS']
            self.assertEqual(len(winners), 1, '%s: exactly one writer succeeds, the others are refused' % name)
            k, sha = winners[0]
            doc = json.loads(self.on_disk(os.path.join(self.d, name)))
            self.assertEqual((doc['writer'], common.sha256_file(os.path.join(self.d, name))), (k, sha), 'the stored record is the winner\'s, whole')
            self.assertEqual(len(doc['pad']), 4000 + 500 * k)
        self.assertGreater(len({w for i in range(25) for w, r in enumerate(results) if r['race-%02d.json' % i] != 'EXISTS'}), 1,
                           'the processes really raced: more than one of them won a path')

    def test_a_reader_in_another_process_never_sees_a_partial_record(self):
        """A writer that stores 64 bytes at a time with pauses, and a reader that polls the final path the whole time."""
        big = {'pad': 'x' * 200000}
        want = (json.dumps(big, indent=1, sort_keys=True) + '\n').encode()
        ready = os.path.join(self.d, 'READY')
        reader = multiprocessing.get_context('fork').Process(target=_poll_reader, args=(self.path, len(want), ready, os.path.join(self.d, 'SEEN')))
        reader.start()
        try:
            while not os.path.exists(ready):
                time.sleep(0.01)
            results = run_children(_slow_writer, [(self.path, big, 64, 0.0005)])
        finally:
            reader.join(60)
        self.assertEqual(results[0], hashlib.sha256(want).hexdigest())
        seen = json.loads(self.on_disk(os.path.join(self.d, 'SEEN')))
        self.assertEqual(seen['partial'], [], 'sizes other than "absent" and "complete" that the reader observed')
        self.assertGreater(seen['absent'], 50, 'the reader was polling while the record was being written')
        self.assertGreater(seen['complete'], 0)

    def test_a_writer_killed_at_any_point_leaves_no_record_or_the_whole_record(self):
        big = {'pad': 'y' * 100000}
        want = (json.dumps(big, indent=1, sort_keys=True) + '\n').encode()
        outcomes = set()
        for n, delay in enumerate((0.0, 0.01, 0.03, 0.06, 0.1, 0.15, 0.25, 0.4)):
            path = os.path.join(self.d, 'killed-%d.json' % n)
            p = multiprocessing.get_context('fork').Process(target=_slow_writer, args=((path, big, 512, 0.001),))
            p.start()
            time.sleep(delay)
            os.kill(p.pid, signal.SIGKILL)
            p.join(30)
            if os.path.lexists(path):
                self.assertEqual(self.on_disk(path), want, 'killed after %s s: a record that exists is whole' % delay)
                outcomes.add('complete')
            else:
                outcomes.add('absent')
                for left in [x for x in os.listdir(self.d) if x.startswith('.killed-%d.json.' % n)]:
                    os.unlink(os.path.join(self.d, left))                      # the leftover temporary file, safe to delete
                self.assertEqual(common.write_once(path, big), hashlib.sha256(want).hexdigest(), 'and the record can then be written')
        self.assertIn('absent', outcomes, 'at least one writer was killed before it published')

    def test_a_missing_directory_is_an_error_and_creates_nothing(self):
        with self.assertRaises(FileNotFoundError):
            common.write_once(os.path.join(self.d, 'no', 'such', 'RECORD.json'), self.obj)
        self.assert_nothing_left()

    def test_write_all_writes_every_byte(self):
        fd = os.open(self.path, os.O_WRONLY | os.O_CREAT, 0o600)
        try:
            with mock.patch('os.write', short(3)):
                common.write_all(fd, self.bytes)
        finally:
            os.close(fd)
        self.assertEqual(self.on_disk(), self.bytes)

    # ------------------------------------------------------------------------------- the other record writers
    def test_launch_staging_writes_every_byte(self):
        with mock.patch('os.write', short(5)):
            launch_prep._write_exact(self.path, self.bytes, 0o555)
        self.assertEqual(self.on_disk(), self.bytes)
        with mock.patch('os.write', lambda fd, data: 0), self.assertRaises(OSError):
            launch_prep._write_exact(os.path.join(self.d, 'second'), self.bytes, 0o555)

    def test_the_brain_writes_a_sealed_record_completely_once_and_without_a_race(self):
        brain = load('odys_brain_cli_under_test', 'apps', 'odys-brain', 'brain.py')
        with mock.patch('os.write', short(9)):
            brain.write_once(self.path, self.obj)
        self.assertEqual(self.on_disk(), self.bytes)
        self.assertEqual(os.stat(self.path).st_mode & 0o777, 0o444)
        with self.assertRaises(brain.Refused):
            brain.write_once(self.path, {'other': 1})
        self.assertEqual(self.on_disk(), self.bytes)
        other = os.path.join(self.d, 'decision.json')
        real_link = os.link

        def raced(src, dst, **kw):                                             # the defect: exists() then replace() overwrote
            with open(dst, 'w') as f:
                f.write('theirs')
            return real_link(src, dst, **kw)
        with mock.patch('os.link', raced), self.assertRaises(brain.Refused):
            brain.write_once(other, self.obj)
        self.assertEqual(self.on_disk(other), b'theirs')
        third = os.path.join(self.d, 'trace.json')
        with mock.patch('os.write', full_after(4)), self.assertRaises(OSError):
            brain.write_once(third, self.obj)
        self.assertEqual(sorted(os.listdir(self.d)), ['RECORD.json', 'decision.json'], 'a failed write leaves neither a record nor a temporary file')

    def test_the_live_observer_leaves_no_truncated_read_only_record(self):
        obs = load('odys_live_observer_under_test', 'apps', 'odys-demo', 'live_observer.py')
        with mock.patch('os.write', full_after(6)), self.assertRaises(OSError):
            obs.write_once(self.path, self.obj)                                # the defect: a 0444 file of 6 bytes that could not be rewritten
        self.assert_nothing_left()
        with mock.patch('os.write', short(11)):
            obs.write_once(self.path, self.obj)
        self.assertEqual(self.on_disk(), self.bytes)
        self.assertEqual(os.stat(self.path).st_mode & 0o777, 0o444)
        with self.assertRaises(FileExistsError):
            obs.write_once(self.path, {'other': 1})

    # ------------------------------------------------------------------------------- time and the heavy lock
    def test_the_model_evaluator_reads_any_number_of_fractional_digits(self):
        md = load('odys_model_detection_under_test', 'apps', 'odys-demo', 'model_detection.py')
        base = md.ts('2026-01-02T03:04:05Z')                                   # a made-up instant
        for text, micro in (('.5', 500000), ('.12', 120000), ('.123', 123000), ('.1234', 123400), ('.12345', 123450), ('.123456', 123456),
                            ('.123456789', 123456), ('.999999999', 999999), ('', 0)):
            with self.subTest(text):
                t = md.ts('2026-01-02T03:04:05%sZ' % text)
                self.assertEqual((t - base).total_seconds(), micro / 1e6)
                self.assertEqual(t.utcoffset().total_seconds(), 0)
        self.assertEqual(md.ts('2026-01-02T03:04:05.250+00:00'), md.ts('2026-01-02T03:04:05.25Z'))
        self.assertLess(md.ts('2026-01-02T03:04:05.9Z'), md.ts('2026-01-02T03:04:06Z'), 'a fraction is never rounded into the next second')
        for bad in ('2026-01-02T03:04:05', '2026-01-02 03:04:05Z', '2026-01-02T03:04:05.Z', '2026-01-02T03:04:05+01:00', 'not a time', ''):
            with self.subTest(bad), self.assertRaises(ValueError):
                md.ts(bad)

    def test_the_pipeline_takes_the_heavy_lock_the_environment_names(self):
        code = ('import importlib.util, sys; sys.path.insert(0, %r); '
                's = importlib.util.spec_from_file_location("p", %r); m = importlib.util.module_from_spec(s); s.loader.exec_module(m); print(m.LOCK)'
                % (os.path.join(REPO, 'apps', 'odys-demo'), os.path.join(REPO, 'apps', 'odys-demo', 'pipeline.py')))

        def lock(env):
            base = {k: v for k, v in os.environ.items() if k != 'ODYS_HEAVY_LOCK'}
            return subprocess.run([sys.executable, '-I', '-B', '-c', code], capture_output=True, text=True, env=dict(base, **env), check=True).stdout.strip()
        named = os.path.join(self.d, 'h.lock')
        self.assertEqual(lock({'ODYS_HEAVY_LOCK': named}), named)
        self.assertEqual(lock({}), os.path.expanduser('~/odys-work/.heavy.lock'), 'the documented default when the variable is not set')
        self.assertEqual(lock({'ODYS_HEAVY_LOCK': ''}), os.path.expanduser('~/odys-work/.heavy.lock'))


if __name__ == '__main__':
    unittest.main()
