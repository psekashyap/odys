"""The Brain's model-authority loader: levels only, read once per campaign, fixed for the campaign.

    python3 -I -B apps/odys-brain/tests/test_authority.py
"""
import hashlib
import json
import os
import re
import stat
import sys
import tempfile
import unittest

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
                         ('ADVISE', 'ACT_LOW', 'SHADOW', 'SHADOW'))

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
        for forbidden in ('SCORECARD', 'decision_eval', 'MODEL-AUTHORITY-CHANGES', 'model_authority', 'ops/factory'):
            self.assertNotIn(forbidden, src, forbidden)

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
        runtime = os.path.join(root, authority.RUNTIME_NAME)
        first = write(runtime, doc(M1=('v1', 'ADVISE')))
        pinned = os.path.join(root, 'campaign-1', authority.PINNED_NAME)
        a = authority.pin(root, pinned)
        self.assertEqual(a.file_sha256, first)
        self.assertEqual(stat.S_IMODE(os.stat(pinned).st_mode), 0o444)
        write(runtime, doc(M1=('v1', 'ACT_LOW')))           # the evaluator promotes M1 mid-campaign
        again = authority.pin(root, pinned)
        self.assertEqual((again.file_sha256, again.level('M1', 'v1')), (first, 'ADVISE'))
        self.assertEqual(authority.load(pinned).file_sha256, first)
        # the next campaign takes the promotion
        self.assertEqual(authority.pin(root, os.path.join(root, 'campaign-2', authority.PINNED_NAME)).level('M1', 'v1'),
                         'ACT_LOW')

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
        sha = write(os.path.join(root, authority.RUNTIME_NAME), doc(M3=('v3', 'ADVISE')))
        pinned = os.path.join(self.d, 'c', authority.PINNED_NAME)
        self.assertEqual(brain.main(['authority-pin', '--work-root', root, '--out', pinned]), 0)
        self.assertEqual(authority.load(pinned).file_sha256, sha)
        self.assertTrue(re.fullmatch(r'[0-9a-f]{64}', sha))


if __name__ == '__main__':
    unittest.main()
