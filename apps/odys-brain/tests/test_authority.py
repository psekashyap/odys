"""The Brain's model-authority loader: levels only, read once per campaign, fixed for the campaign.

    python3 -I -B apps/odys-brain/tests/test_authority.py
"""
import hashlib
import json
import os
import re
import fcntl
import stat
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

TESTS = os.path.dirname(os.path.abspath(__file__))
APP = os.path.dirname(TESTS)
REPO = os.path.dirname(os.path.dirname(APP))
for p in (APP, TESTS):
    if p not in sys.path:
        sys.path.insert(0, p)

import brain  # noqa: E402
import synth  # noqa: E402
from odys_brain import authority  # noqa: E402
from odys_brain.common import Refused, contracts, sha256_bytes  # noqa: E402
from odys_brain.view import View  # noqa: E402


def doc(**by_stream):
    return {'schema': contracts.AUTHORITY_SCHEMA, 'statement': 'test',
            'streams': [{'stream': k, 'model_version': v[0], 'level': v[1]} for k, v in sorted(by_stream.items())]}


def write(path, obj):
    raw = (json.dumps(obj, indent=1, sort_keys=True) + '\n').encode()
    with open(path, 'wb') as fh:
        fh.write(raw)
    return hashlib.sha256(raw).hexdigest()


def log_entry(root, after_sha256, **extra):
    """One stamped evaluator change entry (odys.model-authority-change.v1) naming the levels file it was written for."""
    rec = dict({'schema': 'odys.model-authority-change.v1', 'stream': 'M1', 'authority_after_sha256': after_sha256}, **extra)
    rec['content_sha256'] = contracts.sha256_obj(rec)
    with open(os.path.join(root, authority.CHANGES_NAME), 'a') as fh:
        fh.write(json.dumps(rec, sort_keys=True) + '\n')


def evaluator_writes(root, obj):
    """What the evaluator leaves: the levels file and the change entry carrying its sha256."""
    sha = write(os.path.join(root, authority.RUNTIME_NAME), obj)
    log_entry(root, sha)
    return sha


class TestLoader(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.d = self.tmp.name

    def tearDown(self):
        self.tmp.cleanup()

    def test_projects_to_stream_version_level_and_records_the_file_sha256(self):
        p = os.path.join(self.d, authority.RUNTIME_NAME)
        sha = write(p, doc(M1=('v1', 'ADVISE'), M3=('v3', 'ACT_LOW')))
        a = authority.load(p)
        self.assertEqual(a.levels, {'M1': ('v1', 'ADVISE'), 'M3': ('v3', 'ACT_LOW')})
        self.assertEqual(a.file_sha256, sha)
        self.assertEqual((a.level('M1', 'v1'), a.level('M3', 'v3'), a.level('M1', 'v2'), a.level('M4', 'v1')),
                         ('ADVISE', 'ADVISE', 'SHADOW', 'SHADOW'), 'v1 caps every stream at ADVISE')
        self.assertEqual((a.recorded_level('M3', 'v3'), a.recorded_level('M1', 'v2')), ('ACT_LOW', 'SHADOW'))

    def test_the_brain_never_reads_scorecards_or_evaluator_output(self):
        """A file that carries anything but levels (metrics, a scorecard, the change log) is refused, not read past."""
        with_metrics = doc(M1=('v1', 'ACT_LOW'))
        with_metrics['streams'][0]['precision_lower_bound'] = 0.97
        scorecard = {'schema': 'odys.campaign-scorecard.v1', 'episodes': 40, 'verdicts': {'PASS': 40}}
        change_log = dict(doc(M1=('v1', 'ACT_LOW')), changes=[{'metrics': {'precision': 0.97}}])
        for i, bad in enumerate((with_metrics, scorecard, change_log)):
            p = os.path.join(self.d, 'MODEL-AUTHORITY.bad-%d.json' % i)
            write(p, bad)
            with self.assertRaises(Refused):
                authority.load(p)
        # the Brain package names no evaluator record or module
        src = ''
        for root, _, files in os.walk(os.path.join(APP, 'odys_brain')):
            for f in files:
                if f.endswith('.py'):
                    with open(os.path.join(root, f)) as fh:
                        src += fh.read()
        for forbidden in ('SCORECARD', 'decision_eval', 'model_authority', 'ops/factory',
                          'factory/', 'from factory', 'import factory'):
            self.assertNotIn(forbidden, src, forbidden)
        # the change log is read by pin() alone (every line verified, one field used: authority_after_sha256), never by a decision
        for root, _, files in os.walk(os.path.join(APP, 'odys_brain')):
            for f in files:
                if f.endswith('.py') and f not in ('authority.py', 'guard.py'):
                    with open(os.path.join(root, f)) as fh:
                        self.assertNotIn('MODEL-AUTHORITY-CHANGES', fh.read(), f)

    def test_the_authority_is_a_guarded_input(self):
        """It goes through the input allowlist: evaluator-side directories and other names are refused, reads are audited."""
        from odys_brain import guard
        good = os.path.join(self.d, authority.PINNED_NAME)
        write(good, doc(M1=('v1', 'ADVISE')))
        before = len(guard.OPENED)
        authority.load(good)
        self.assertEqual(guard.OPENED[before:], [(os.path.realpath(good), 'authority')])
        ev = os.path.join(self.d, 'evaluator')
        os.makedirs(ev)
        for p in (os.path.join(ev, authority.RUNTIME_NAME), os.path.join(self.d, 'MODEL-AUTHORITY-CHANGES.json'),
                  os.path.join(self.d, 'scorecard.json')):
            write(p, doc(M1=('v1', 'ADVISE')))
            with self.assertRaises(Refused):
                authority.load(p)

    def test_an_unreadable_or_missing_file_is_refused(self):
        with self.assertRaises(Refused):
            authority.load(os.path.join(self.d, authority.RUNTIME_NAME))
        p = os.path.join(self.d, 'MODEL-AUTHORITY.x.json')
        with open(p, 'w') as fh:
            fh.write('{not json')
        with self.assertRaises(Refused):
            authority.load(p)

    def test_the_committed_default_is_valid_and_advise_only(self):
        a = authority.load(authority.DEFAULT_PATH)
        self.assertTrue(all(level == 'ADVISE' for _, level in a.levels.values()), a.levels)

    def test_campaign_source_prefers_the_evaluator_runtime_file(self):
        self.assertEqual(authority.campaign_source(self.d), authority.DEFAULT_PATH)
        runtime = os.path.join(self.d, authority.RUNTIME_NAME)
        write(runtime, doc(M1=('v1', 'ACT_LOW')))
        self.assertEqual(authority.campaign_source(self.d), runtime)
        self.assertEqual(authority.campaign_source(None), authority.DEFAULT_PATH)

    def test_authority_is_fixed_per_campaign(self):
        """The pin is taken once at campaign start; a later evaluator write never reaches that campaign."""
        root = os.path.join(self.d, 'work')
        os.makedirs(root)
        first = evaluator_writes(root, doc(M1=('v1', 'ADVISE')))
        pinned = os.path.join(root, 'campaign-1', authority.PINNED_NAME)
        a = authority.pin(root, pinned)
        self.assertEqual(a.file_sha256, first)
        self.assertEqual(stat.S_IMODE(os.stat(pinned).st_mode), 0o444)
        evaluator_writes(root, doc(M1=('v1', 'ACT_LOW')))   # the evaluator promotes M1 mid-campaign
        again = authority.pin(root, pinned, expect_sha256=first)
        self.assertEqual((again.file_sha256, again.level('M1', 'v1')), (first, 'ADVISE'))
        self.assertEqual(authority.load(pinned).file_sha256, first)
        # the next campaign takes the new file (recorded ACT_LOW; v1 uses it at ADVISE)
        nxt = authority.pin(root, os.path.join(root, 'campaign-2', authority.PINNED_NAME))
        self.assertEqual((nxt.recorded_level('M1', 'v1'), nxt.level('M1', 'v1')), ('ACT_LOW', 'ADVISE'))

    def test_every_decision_of_a_campaign_uses_the_pinned_file(self):
        p = os.path.join(self.d, authority.PINNED_NAME)
        sha = write(p, doc(M1=('SYNTHETIC-TEST', 'ACT_LOW')))
        raw = synth.build('deploy')
        b = synth.dumps(raw)
        view = View(json.loads(b), sha256_bytes(b))
        out = os.path.join(self.d, 'inv')
        _, decisions, _ = brain.investigate(view, {}, out, data_state='SYNTHETIC', episode_ref='ep-test',
                                            authority=authority.load(p))
        self.assertTrue(decisions)
        self.assertEqual({d['explanation']['bundle']['authority']['file_sha256'] for d in decisions}, {sha})

    def test_cli_pins_and_investigate_reads_the_pin(self):
        root = os.path.join(self.d, 'work')
        os.makedirs(root)
        sha = evaluator_writes(root, doc(M3=('v3', 'ADVISE')))
        pinned = os.path.join(self.d, 'c', authority.PINNED_NAME)
        self.assertEqual(brain.main(['authority-pin', '--work-root', root, '--out', pinned]), 0)
        self.assertEqual(authority.load(pinned).file_sha256, sha)
        self.assertTrue(re.fullmatch(r'[0-9a-f]{64}', sha))


class TestPinProvenance(unittest.TestCase):
    """pin() takes a runtime file only while it is the evaluator's: its sha256 is the last change entry's
    authority_after_sha256. Neither file: the committed default. Anything else is refused (local_env: every stream SHADOW)."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = os.path.join(self.tmp.name, 'work')
        os.makedirs(self.root)
        self.out = os.path.join(self.tmp.name, 'c', authority.PINNED_NAME)

    def tearDown(self):
        self.tmp.cleanup()

    def test_no_evaluator_state_pins_the_committed_default(self):
        a = authority.pin(self.root, self.out)
        with open(authority.DEFAULT_PATH, 'rb') as fh:
            self.assertEqual(a.file_sha256, hashlib.sha256(fh.read()).hexdigest())

    def test_a_hand_written_runtime_file_is_refused(self):
        write(os.path.join(self.root, authority.RUNTIME_NAME), doc(M1=('v1', 'ACT_LOW')))
        with self.assertRaises(Refused):
            authority.pin(self.root, self.out)
        self.assertFalse(os.path.lexists(self.out))

    def test_an_edited_runtime_file_is_refused(self):
        evaluator_writes(self.root, doc(M1=('v1', 'ADVISE')))
        write(os.path.join(self.root, authority.RUNTIME_NAME), doc(M1=('v1', 'ACT_LOW')))
        with self.assertRaises(Refused):
            authority.pin(self.root, self.out)

    def test_an_interrupted_evaluation_is_refused(self):
        sha = evaluator_writes(self.root, doc(M1=('v1', 'ADVISE')))
        log_entry(self.root, '0' * 64)                       # the entry is durable, the levels file was never replaced
        with self.assertRaises(Refused):
            authority.pin(self.root, self.out)
        os.remove(os.path.join(self.root, authority.RUNTIME_NAME))
        os.remove(os.path.join(self.root, authority.CHANGES_NAME))
        log_entry(self.root, sha)                            # a log without its levels file
        with self.assertRaises(Refused):
            authority.pin(self.root, self.out)

    def test_a_torn_or_unstamped_last_entry_is_refused(self):
        sha = evaluator_writes(self.root, doc(M1=('v1', 'ADVISE')))
        with open(os.path.join(self.root, authority.CHANGES_NAME), 'a') as fh:
            fh.write('{"schema": "odys.model-authority-change.v1", "author')
        with self.assertRaises(Refused):
            authority.pin(self.root, self.out)
        with open(os.path.join(self.root, authority.CHANGES_NAME), 'w') as fh:
            fh.write(json.dumps({'schema': 'odys.model-authority-change.v1', 'authority_after_sha256': sha}) + '\n')
        with self.assertRaises(Refused):
            authority.pin(self.root, self.out)

    def test_a_symlinked_runtime_file_is_refused(self):
        real = os.path.join(self.tmp.name, 'MODEL-AUTHORITY.elsewhere.json')
        sha = write(real, doc(M1=('v1', 'ACT_LOW')))
        os.symlink(real, os.path.join(self.root, authority.RUNTIME_NAME))
        log_entry(self.root, sha)
        with self.assertRaises(Refused):
            authority.pin(self.root, self.out)

    def test_shadow_names_no_stream_and_carries_a_fixed_sha256(self):
        a = authority.shadow()
        self.assertEqual(a.levels, {})
        self.assertEqual(a.level('M1', 'anything'), 'SHADOW')
        self.assertTrue(re.fullmatch(r'[0-9a-f]{64}', a.file_sha256))
        self.assertEqual(authority.shadow().file_sha256, a.file_sha256)

    def test_a_shadow_campaign_decides_validly_and_never_on_model_authority(self):
        raw = synth.build('deploy')
        b = synth.dumps(raw)
        view = View(json.loads(b), sha256_bytes(b))
        _, decisions, _ = brain.investigate(view, {}, os.path.join(self.tmp.name, 'inv'), data_state='SYNTHETIC',
                                            episode_ref='ep-test', authority=authority.shadow())
        self.assertTrue(decisions)
        for d in decisions:
            self.assertEqual(contracts.problems(d), [])
            self.assertEqual(d['explanation']['bundle']['authority']['file_sha256'], authority.shadow().file_sha256)
            self.assertNotEqual(d['explanation']['bundle']['action_basis']['basis'], 'MODEL_AUTHORITY')

    def test_cli_authority_shadow_runs_every_stream_as_shadow(self):
        args = brain.main.__globals__['argparse'].Namespace(authority=None, authority_shadow=True)
        self.assertEqual(brain.load_authority(args).file_sha256, authority.shadow().file_sha256)
        args = brain.main.__globals__['argparse'].Namespace(authority=None, authority_shadow=False)
        self.assertEqual(brain.load_authority(args).file_sha256, authority.default().file_sha256)



class TestEveryChangeLine(unittest.TestCase):
    """pin_source verifies every line of the change log exactly as the evaluator's verified_state does (schema, stamp,
    authority_after_sha256 hex), not only the last one (the parity test: factory/tests/test_model_authority.py)."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = os.path.join(self.tmp.name, 'work')
        os.makedirs(self.root)
        self.out = os.path.join(self.tmp.name, 'c', authority.PINNED_NAME)

    def tearDown(self):
        self.tmp.cleanup()

    def test_a_bad_middle_line_is_refused(self):
        stamped = {'schema': 'odys.model-authority-change.v1', 'stream': 'M1', 'authority_after_sha256': '1' * 64}
        stamped['content_sha256'] = contracts.sha256_obj(stamped)
        bad_hex = dict(stamped, authority_after_sha256='XYZ')
        bad_hex['content_sha256'] = contracts.sha256_obj({k: v for k, v in bad_hex.items() if k != 'content_sha256'})
        other = dict(stamped, schema='odys.other.v1')
        other['content_sha256'] = contracts.sha256_obj({k: v for k, v in other.items() if k != 'content_sha256'})
        cases = {'corrupt': '{"schema": "odys.model-authority-change.v1", "auth', 'unstamped': json.dumps(dict(stamped, stream='M3')),
                 'bad-hex': json.dumps(bad_hex), 'other-schema': json.dumps(other), 'array': '[]', 'blank': ''}
        for name, middle in cases.items():
            for n in (authority.CHANGES_NAME, authority.RUNTIME_NAME):
                if os.path.lexists(os.path.join(self.root, n)):
                    os.remove(os.path.join(self.root, n))
            log_entry(self.root, '2' * 64)
            with open(os.path.join(self.root, authority.CHANGES_NAME), 'a') as fh:
                fh.write(middle + '\n')
            evaluator_writes(self.root, doc(M1=('v1', 'ACT_LOW')))         # the last line is good and names the levels file
            with self.assertRaises(Refused, msg=name):
                authority.pin_source(self.root)
            self.assertFalse(os.path.lexists(self.out))


class TestExistingPin(unittest.TestCase):
    """pin() never returns an existing out file unchecked: it must be a regular read-only (0444) file whose sha256 is the one
    the caller expects (the campaign record's); otherwise Refused."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = os.path.join(self.tmp.name, 'work')
        os.makedirs(self.root)
        self.out = os.path.join(self.tmp.name, 'c', authority.PINNED_NAME)
        self.sha = evaluator_writes(self.root, doc(M1=('v1', 'ADVISE')))
        self.assertEqual(authority.pin(self.root, self.out).file_sha256, self.sha)

    def tearDown(self):
        self.tmp.cleanup()

    def test_the_existing_pin_with_its_expected_sha256_is_returned(self):
        self.assertEqual(authority.pin(self.root, self.out, expect_sha256=self.sha).file_sha256, self.sha)
        self.assertEqual(brain.main(['authority-pin', '--work-root', self.root, '--out', self.out, '--expect-sha256', self.sha]), 0)

    def test_a_restrictive_umask_still_pins_read_only_0444(self):
        out = os.path.join(self.tmp.name, 'c2', authority.PINNED_NAME)
        old = os.umask(0o077)
        try:
            a = authority.pin(self.root, out)
        finally:
            os.umask(old)
        self.assertEqual((a.file_sha256, stat.S_IMODE(os.stat(out).st_mode)), (self.sha, 0o444))

    def test_an_existing_pin_without_an_expected_sha256_is_refused(self):
        with self.assertRaises(Refused):
            authority.pin(self.root, self.out)
        self.assertEqual(brain.main(['authority-pin', '--work-root', self.root, '--out', self.out]), 3)

    def test_a_replaced_writable_or_linked_pin_is_refused(self):
        with self.assertRaises(Refused):
            authority.pin(self.root, self.out, expect_sha256='f' * 64)
        os.chmod(self.out, 0o644)
        with self.assertRaises(Refused):
            authority.pin(self.root, self.out, expect_sha256=self.sha)
        os.chmod(self.out, 0o444)
        real = self.out + '.real'
        os.rename(self.out, real)
        os.symlink(real, self.out)
        with self.assertRaises(Refused):
            authority.pin(self.root, self.out, expect_sha256=self.sha)
        os.remove(self.out)
        with open(self.out, 'wb') as fh:                                 # same bytes, written by someone else, writable
            with open(real, 'rb') as src:
                fh.write(src.read())
        with self.assertRaises(Refused):
            authority.pin(self.root, self.out, expect_sha256=self.sha)


class TestEvaluatorLock(unittest.TestCase):
    """pin_source reads the change log and the levels file under a shared lock on <work root>/MODEL-AUTHORITY.lock, which the
    evaluator holds exclusively across its append and replace: a pin never sees the state between the two. A lock held past
    the bounded wait is refused (the run path then runs the campaign SHADOW)."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = os.path.join(self.tmp.name, 'work')
        os.makedirs(self.root)
        self.first = evaluator_writes(self.root, doc(M1=('v1', 'ADVISE')))

    def tearDown(self):
        self.tmp.cleanup()

    def hold(self):
        fh = open(os.path.join(self.root, authority.LOCK_NAME), 'a')
        fcntl.flock(fh, fcntl.LOCK_EX)
        return fh

    def test_a_pin_during_an_evaluation_waits_and_then_reads_its_result(self):
        fh = self.hold()
        log_entry(self.root, 'f' * 64)                    # mid-evaluation: the entry is appended, the levels file not yet
        got = []
        t = threading.Thread(target=lambda: got.append(authority.pin_source(self.root)))
        t.start()
        time.sleep(0.4)
        self.assertEqual(got, [], 'the pin waits while the evaluator holds the lock')
        with open(os.path.join(self.root, authority.CHANGES_NAME), 'rb') as f:
            lines = f.read().splitlines(True)
        with open(os.path.join(self.root, authority.CHANGES_NAME), 'wb') as f:
            f.writelines(lines[:-1])
        second = evaluator_writes(self.root, doc(M1=('v1', 'ACT_LOW')))   # the evaluation completes consistently
        fcntl.flock(fh, fcntl.LOCK_UN)
        fh.close()
        t.join(10)
        self.assertEqual(len(got), 1)
        self.assertEqual(hashlib.sha256(got[0][1]).hexdigest(), second)
        self.assertNotEqual(second, self.first)

    def test_a_lock_held_past_the_bounded_wait_is_refused(self):
        fh = self.hold()
        try:
            with mock.patch.object(authority, 'LOCK_WAIT_S', 0.3):
                t0 = time.monotonic()
                with self.assertRaises(Refused):
                    authority.pin_source(self.root)
                self.assertLess(time.monotonic() - t0, 5)
        finally:
            fh.close()
        self.assertEqual(hashlib.sha256(authority.pin_source(self.root)[1]).hexdigest(), self.first)

    def test_no_evaluator_state_needs_no_lock(self):
        empty = os.path.join(self.tmp.name, 'nothing')
        self.assertEqual(authority.pin_source(empty)[0], authority.DEFAULT_PATH)
        self.assertFalse(os.path.lexists(empty))


if __name__ == '__main__':
    unittest.main()
