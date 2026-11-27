"""Focused, hermetic tests for live_guard.py on fixture stores (never the real ~/factory-store, never a real scope).

The fixture scope is built with the Factory's own lab_env.scope_draft from THIS checkout (so its cluster node image and
kind config sha256 are derived, not hard-coded) and then filled; it is written 0444 under <fixture>/approved. The release
record and its human FACTORY_LAB authorization are minimal fixtures bound by the record's sha256. Every check runs at an
explicit `now`, so no result depends on the wall clock. The guard logic is used unchanged; only its inputs are fixtures.
"""
import fcntl
import hashlib
import json
import os
import shutil
import sys
import tempfile
import time
import unittest

sys.dont_write_bytecode = True
HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
FACTORY_OPS = os.path.join(REPO, 'ops', 'factory')
sys.path.insert(0, HERE)
sys.path.insert(0, FACTORY_OPS)
import live_guard as lg  # noqa: E402
from v2 import lab_env  # noqa: E402

lg.FACTORY_OPS = FACTORY_OPS          # the guard imports lab_env from this checkout, not from ~/odys
REV = 'f1' * 20                        # fixture pins: obviously not a real release or image
IMG = 'sha256:' + 'e5' * 32
RELEASE_ID = 'FIXTURE-RELEASE-CANDIDATE'
NOW = lg.epoch('2026-11-16T12:00:00Z')


def stamp(t):
    return time.strftime(lg.F, time.gmtime(t))


def fixture_store(root, now, rev=REV, img=IMG, scope_from=-3600, scope_to=86400, auth_from=-3600, auth_to=86400):
    """A minimal Factory store under root: approved/LAB-SCOPE-FIXTURE.json (0444, human, filled from scope_draft),
    releases/CANDIDATE.json (source.revision rev) and approved/LAB-RELEASE-FIXTURE.json bound to it by sha256."""
    os.makedirs(os.path.join(root, 'approved'))
    os.makedirs(os.path.join(root, 'releases'))
    scope = lab_env.scope_draft('odys-factory', img, repo=REPO)
    scope.update(operator='fixture-operator', operator_is_human=True, disposable_host_acknowledged=True,
                 approved_at=stamp(now + scope_from), expires_at=stamp(now + scope_to),
                 allowed_actions=['load_image', 'observability'])
    sp = os.path.join(root, 'approved', 'LAB-SCOPE-FIXTURE.json')
    with open(sp, 'w') as fh:
        json.dump(scope, fh, indent=1, sort_keys=True)
    os.chmod(sp, 0o444)
    cand = json.dumps({'release_id': RELEASE_ID, 'source': {'revision': rev}}, sort_keys=True).encode()
    with open(os.path.join(root, 'releases', 'CANDIDATE.json'), 'wb') as fh:
        fh.write(cand)
    auth = {'operator_is_human': True, 'authorized_at': stamp(now + auth_from), 'expires_at': stamp(now + auth_to),
            'release': {'release_id': RELEASE_ID, 'candidate_sha256': hashlib.sha256(cand).hexdigest()}}
    with open(os.path.join(root, 'approved', 'LAB-RELEASE-FIXTURE.json'), 'w') as fh:
        json.dump(auth, fh, indent=1, sort_keys=True)
    return root


class Guard(unittest.TestCase):
    def store(self, **kw):
        t = tempfile.mkdtemp(prefix='live-guard-test-')
        self.addCleanup(shutil.rmtree, t, True)
        return fixture_store(os.path.join(t, 'store'), NOW, **kw)

    def test_valid_scope_go(self):
        why, facts = lg.check(self.store(), REV, IMG, 600, now=NOW, heavy_scan=False)
        self.assertEqual(why, [])
        self.assertEqual(facts['scope'], 'LAB-SCOPE-FIXTURE.json')

    def test_expired_scope_refused(self):
        why, _ = lg.check(self.store(scope_from=-2 * 86400, scope_to=-86400), REV, IMG, 600, now=NOW, heavy_scan=False)
        self.assertTrue(any('outside the scope validity' in w for w in why), why)

    def test_scope_ending_inside_margin_refused(self):
        why, _ = lg.check(self.store(scope_to=300), REV, IMG, 600, now=NOW, heavy_scan=False)
        self.assertTrue(any('expires in' in w for w in why), why)

    def test_pins_mismatch_refused(self):
        why, _ = lg.check(self.store(), 'a0' * 20, 'sha256:' + 'b0' * 32, 600, now=NOW, heavy_scan=False)
        self.assertTrue(any('installed release revision' in w for w in why), why)
        self.assertTrue(any('scope runtime image' in w for w in why), why)

    def test_writable_scope_refused(self):
        t = self.store()
        os.chmod(os.path.join(t, 'approved', 'LAB-SCOPE-FIXTURE.json'), 0o644)
        why, _ = lg.check(t, REV, IMG, 600, now=NOW, heavy_scan=False)
        self.assertTrue(any('read-only' in w for w in why), why)

    def test_stop_and_writer_lock_refused(self):
        t = self.store()
        open(os.path.join(t, 'STOP'), 'w').close()
        lock = os.path.join(t, 'WRITER.lock')
        fd = os.open(lock, os.O_CREAT | os.O_RDWR)
        fcntl.flock(fd, fcntl.LOCK_EX)
        try:
            why, _ = lg.check(t, REV, IMG, 600, now=NOW, heavy_scan=False)
        finally:
            os.close(fd)
        self.assertTrue(any('STOP' in w for w in why) and any('writer lock' in w for w in why), why)

    def test_no_release_authorization_refused(self):
        t = self.store()
        os.remove(os.path.join(t, 'approved', 'LAB-RELEASE-FIXTURE.json'))
        why, _ = lg.check(t, REV, IMG, 600, now=NOW, heavy_scan=False)
        self.assertTrue(any('FACTORY_LAB authorization' in w for w in why), why)

    def test_release_authorization_inside_margin_refused(self):
        why, _ = lg.check(self.store(auth_to=300), REV, IMG, 600, now=NOW, heavy_scan=False)
        self.assertTrue(any('release authorization expires in' in w for w in why), why)


if __name__ == '__main__':
    unittest.main()
