"""Tests for tools/qualify_replay.release_assurance. D2: a malformed approved/GO-*.json must not abort episode science and must
never raise the assurance label. SYNTHETIC records only; no lab store is read.

  python3 -I -B ops/factory/v2/tests/test_v2_release_assurance.py

The defect as it happened (the live campaign of 2026-11-20): a superseded policy-adoption GO record in the lab store had lost its opening
brace. `json.load` raised "Extra data: line 2 column 16", dataset_provider exited 1 and every episode of every campaign was
recorded with Q1 MISSING and Q2 MISSING. MALFORMED['lost-opening-brace'] is that shape, with synthetic content.
"""
import contextlib
import io
import json
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2.tools import qualify_replay as rp  # noqa: E402

REV, OTHER = 'a' * 40, 'b' * 40
# every body below made the previous code raise; several NAME the revision, which must still not upgrade the label
MALFORMED = {
    'lost-opening-brace': '\n  "approved_at": "2026-11-19T01:04:34Z",\n  "decisions": {"independent_rebuild": {"source_revision": "%s"}}\n}\n' % REV,
    'truncated': '{"decisions": {"independent_rebuild": {"source_revision": "%s"' % REV,
    'empty': '',
    'top-level-list': '[{"decisions": {"independent_rebuild": {"source_revision": "%s"}}}]' % REV,
    'top-level-string': '"GO"',
    'top-level-null': 'null',
    'decisions-string': json.dumps({'decisions': 'ADOPT_RELEASE'}),
    'decisions-list': json.dumps({'decisions': [{'independent_rebuild': {'source_revision': REV}}]}),
    'rebuild-string': json.dumps({'decisions': {'independent_rebuild': REV}}),
    'rebuild-list': json.dumps({'decisions': {'independent_rebuild': [REV]}}),
}


def go(rev):
    return {'fixture': 'SYNTHETIC', 'decisions': {'independent_rebuild': {'source_revision': rev}}}


class ReleaseAssurance(unittest.TestCase):
    def setUp(self):
        self.store = tempfile.mkdtemp(prefix='ra-')
        self.approved = os.path.join(self.store, 'approved')
        os.makedirs(self.approved)
        if hasattr(rp, '_GO_WARNED'):
            rp._GO_WARNED.clear()

    def tearDown(self):
        shutil.rmtree(self.store)

    def put(self, name, body):
        with open(os.path.join(self.approved, name), 'wb') as f:
            f.write(body if isinstance(body, bytes) else (body if isinstance(body, str) else json.dumps(body)).encode())

    def label(self, rev=REV):
        with contextlib.redirect_stderr(io.StringIO()):
            return rp.release_assurance(rev, self.store)

    def test_each_malformed_record_is_survived_and_never_upgrades(self):
        for name, body in sorted(MALFORMED.items()) + [('not-utf8', b'\xff\xfe{')]:
            with self.subTest(name):
                self.put('GO-%s.json' % name, body)
                self.assertEqual(self.label(), 'UNKNOWN')
                self.put('LAB-RELEASE-%s-SYNTHETIC.json' % REV[:12], '{}')
                self.assertEqual(self.label(), 'FACTORY_LAB')
                os.remove(os.path.join(self.approved, 'GO-%s.json' % name))
                os.remove(os.path.join(self.approved, 'LAB-RELEASE-%s-SYNTHETIC.json' % REV[:12]))

    def test_readable_records_decide_exactly_as_before(self):
        self.assertEqual(self.label(), 'UNKNOWN')
        self.put('GO-other.json', go(OTHER))
        self.assertEqual(self.label(), 'UNKNOWN')
        for falsy in ([], '', 0, None):                       # falsy `decisions` never raised and still does not count
            self.put('GO-falsy.json', {'decisions': falsy})
            self.assertEqual(self.label(), 'UNKNOWN')
        self.put('LAB-RELEASE-%s-SYNTHETIC.json' % REV[:12], '{}')
        self.assertEqual(self.label(), 'FACTORY_LAB')
        self.put('GO-match.json', go(REV))
        self.assertEqual(self.label(), 'INDEPENDENT_REBUILD')  # the rule itself is unchanged by the D2 fix
        self.assertEqual(self.label(''), 'UNKNOWN')

    def test_scan_continues_past_a_malformed_record(self):
        self.put('GO-0-malformed.json', MALFORMED['lost-opening-brace'])  # sorts before the readable record
        self.put('GO-1-match.json', go(REV))
        self.assertEqual(self.label(), 'INDEPENDENT_REBUILD')

    def test_unreadable_records_are_named_and_warned_once(self):
        self.put('GO-bad.json', MALFORMED['top-level-null'])
        os.mkdir(os.path.join(self.approved, 'GO-dir.json'))
        os.symlink(os.path.join(self.store, 'absent'), os.path.join(self.approved, 'GO-dangling.json'))
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            d1 = rp.release_assurance_detail(REV, self.store)
            rp.release_assurance_detail(REV, self.store)
        self.assertEqual(d1['label'], 'UNKNOWN')
        self.assertEqual([x['record'] for x in d1['go_records_unreadable']], ['GO-bad.json', 'GO-dangling.json', 'GO-dir.json'])
        self.assertTrue(all(x['problem'] for x in d1['go_records_unreadable']))
        self.assertEqual(err.getvalue().count('WARNING release_assurance'), 3)   # once per file, not per call

    def test_a_symlinked_go_record_is_never_read(self):
        """A valid adopting record reached only through a link must not count: not as an upgrade, and not silently."""
        self.put('elsewhere.json', go(REV))                      # does not match GO-*.json, so it is not scanned itself
        os.symlink(os.path.join(self.approved, 'elsewhere.json'), os.path.join(self.approved, 'GO-link.json'))
        self.put('LAB-RELEASE-%s-SYNTHETIC.json' % REV[:12], '{}')
        with contextlib.redirect_stderr(io.StringIO()):
            d = rp.release_assurance_detail(REV, self.store)
        self.assertEqual(d['label'], 'FACTORY_LAB')
        self.assertEqual([(x['record'], x['problem']) for x in d['go_records_unreadable']], [('GO-link.json', 'a symlink: not followed')])

    def test_an_oversized_record_is_not_read(self):
        self.put('GO-huge.json', json.dumps(dict(go(REV), pad='x' * (rp.GO_MAX_BYTES + 1))))
        with contextlib.redirect_stderr(io.StringIO()):
            d = rp.release_assurance_detail(REV, self.store)
        self.assertEqual((d['label'], [x['record'] for x in d['go_records_unreadable']]), ('UNKNOWN', ['GO-huge.json']))

    def test_no_revision_means_no_scan(self):
        self.put('GO-bad.json', MALFORMED['truncated'])
        self.assertEqual(rp.release_assurance_detail('', self.store), {'label': 'UNKNOWN', 'go_records_unreadable': []})


    def test_a_warning_that_cannot_be_printed_does_not_bring_the_crash_back(self):
        """Review finding: with stderr full or closed the warning print itself raised, which is the D2 shape again."""
        self.put('GO-bad.json', MALFORMED['truncated'])
        self.put('LAB-RELEASE-%s-SYNTHETIC.json' % REV[:12], '{}')

        class Full(io.StringIO):
            def write(self, _):
                raise OSError(28, 'No space left on device')

        closed = io.StringIO()
        closed.close()
        for name, stream in (('a full device', Full()), ('a closed stream', closed)):
            with self.subTest(name):
                rp._GO_WARNED.clear()
                with contextlib.redirect_stderr(stream):
                    d = rp.release_assurance_detail(REV, self.store)
                self.assertEqual((d['label'], [x['record'] for x in d['go_records_unreadable']]), ('FACTORY_LAB', ['GO-bad.json']))


if __name__ == '__main__':
    unittest.main(verbosity=1)
