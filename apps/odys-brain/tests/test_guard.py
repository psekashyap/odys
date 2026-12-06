"""SI3 S1 (gate G5): the Brain input allowlist also accepts <name>.brainview-5s.json, and nothing else changes.

    python3 -I -B -m unittest discover -s apps/odys-brain/tests -p 'test_*.py'

Every evaluator-side name and directory is still refused (with the new suffix too), real-path and symlink escapes are
refused, and the only names the widened pattern adds are exactly <name>.brainview-5s.json.
"""
import contextlib
import hashlib
import io
import itertools
import json
import os
import re
import shutil
import sys
import tempfile
import unittest

TESTS = os.path.dirname(os.path.abspath(__file__))
APP = os.path.dirname(TESTS)
REPO = os.path.dirname(os.path.dirname(APP))
for p in (APP, TESTS):
    if p not in sys.path:
        sys.path.insert(0, p)

from odys_brain import guard  # noqa: E402
from odys_brain.common import Refused  # noqa: E402
from odys_brain.view import load_view  # noqa: E402

FIX = os.path.join(REPO, 'factory', 'tests', 'fixtures', 'brainview_episodes', 'f06', 'brainview.json')
# the frozen pattern before S1 (freeze-2 047296f3, guard.py:15)
OLD = re.compile(r'^(?:[A-Za-z0-9][A-Za-z0-9._-]*\.)?brainview\.json$')
NEW_5S = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._-]*\.brainview-5s\.json$')
EP = 'ep-0123456789abcdef0123'


def _refused(path, kind='brainview'):
    try:
        guard.check(path, kind)
    except Refused:
        return True
    return False


class TestAllowlist5s(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix='odys-guard-')
        self.brain = os.path.join(self.tmp, 'pack', 'brain')
        self.evald = os.path.join(self.tmp, 'pack', 'evaluator')
        os.makedirs(self.brain)
        os.makedirs(self.evald)

    def tearDown(self):
        shutil.rmtree(self.tmp)

    def _file(self, d, name, data=b'{}'):
        p = os.path.join(d, name)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        with open(p, 'wb') as fh:
            fh.write(data)
        return p

    def test_5s_name_accepted(self):
        for n in (EP + '.brainview-5s.json', 'x.brainview-5s.json', 'a.b-c_d.brainview-5s.json'):
            p = self._file(self.brain, n)
            self.assertEqual(guard.check(p, 'brainview'), os.path.realpath(p))

    def test_15s_names_still_accepted(self):
        for n in ('brainview.json', EP + '.brainview.json'):
            p = self._file(self.brain, n)
            self.assertEqual(guard.check(p, 'brainview'), os.path.realpath(p))

    def test_near_miss_names_refused(self):
        for n in ('brainview-5s.json', '.brainview-5s.json', '-x.brainview-5s.json', 'x.brainview-5S.json',
                  'x.Brainview-5s.json', 'x.brainview-15s.json', 'x.brainview-5.json', 'x.brainview_5s.json',
                  'x.brainview5s.json', 'x.brainview-5s.json.bak', 'x.brainview-5s.jsonx', 'x.brainview-5s-x.json',
                  'x.brainview-5s', 'brain-metrics-5s.json', 'x.brain-metrics-5s.json', 'brainview-5s.json.json',
                  'x brainview-5s.json', 'x.brainview-5s.JSON'):
            p = self._file(self.brain, n)
            self.assertTrue(_refused(p), n)

    def test_evaluator_side_names_with_the_new_suffix_refused(self):
        for n in ('truth.brainview-5s.json', EP + '.truth.brainview-5s.json', 'outcome.brainview-5s.json',
                  'SCENARIOS.brainview-5s.json', 'EVALUATOR.brainview-5s.json', 'x.evaluator.brainview-5s.json',
                  'lifecycle.brainview-5s.json', 'journal.brainview-5s.json', 'disposition.brainview-5s.json',
                  'label.brainview-5s.json', 'labels.brainview-5s.json', 'evidence_pack.brainview-5s.json',
                  'GroundTRUTH.brainview-5s.json'):
            p = self._file(self.brain, n)
            self.assertTrue(_refused(p), n)

    def test_evaluator_side_directories_refused(self):
        for d in sorted(guard.FORBIDDEN_DIRS):
            p = self._file(os.path.join(self.tmp, 'x', d, 'y'), EP + '.brainview-5s.json')
            self.assertTrue(_refused(p), d)
            with self.assertRaises(Refused):
                guard.list_dir(os.path.dirname(p), 'brainview')

    def test_symlink_to_an_evaluator_file_refused(self):
        targets = [self._file(self.evald, 'SCENARIOS.json'),                     # evaluator dir and name
                   self._file(self.evald, EP + '.brainview-5s.json'),            # allowed name, evaluator dir
                   self._file(os.path.join(self.tmp, 'obs'), 'brain-metrics-5s.json'),   # the EVALUATOR raw member name
                   self._file(os.path.join(self.tmp, 'truth'), 'x.brainview.json'),
                   self._file(os.path.join(self.tmp, 'a'), 'truth.json'),
                   self._file(os.path.join(self.tmp, 'a', 'lifecycle'), 'EPISODE.json')]
        for i, t in enumerate(targets):
            link = os.path.join(self.brain, 'ok%d.brainview-5s.json' % i)
            os.symlink(t, link)
            self.assertTrue(_refused(link), t)
            with self.assertRaises(Refused):
                guard.open_input(link, 'brainview')

    def test_relative_symlink_and_dotdot_escape_refused(self):
        self._file(self.evald, EP + '.brainview-5s.json')
        link = os.path.join(self.brain, 'r.brainview-5s.json')
        os.symlink(os.path.join('..', 'evaluator', EP + '.brainview-5s.json'), link)
        self.assertTrue(_refused(link))
        self.assertTrue(_refused(os.path.join(self.brain, '..', 'evaluator', EP + '.brainview-5s.json')))

    def test_symlinked_directory_escape_refused(self):
        self._file(self.evald, EP + '.brainview-5s.json')
        dlink = os.path.join(self.brain, 'view5s')
        os.symlink(self.evald, dlink)
        self.assertTrue(_refused(os.path.join(dlink, EP + '.brainview-5s.json')))
        with self.assertRaises(Refused):
            guard.list_dir(dlink, 'brainview')

    def test_symlink_chain_resolves_to_the_real_name(self):
        real = self._file(os.path.join(self.tmp, 'store'), 'outcome.json')
        mid = os.path.join(self.tmp, 'store', 'mid.brainview.json')
        os.symlink(real, mid)
        link = os.path.join(self.brain, EP + '.brainview-5s.json')
        os.symlink(mid, link)
        self.assertTrue(_refused(link))

    def test_benign_symlink_judged_by_its_target(self):
        real = self._file(os.path.join(self.tmp, 'views'), EP + '.brainview-5s.json')
        link = os.path.join(self.brain, 'alias.brainview-5s.json')
        os.symlink(real, link)
        self.assertEqual(guard.check(link, 'brainview'), real)
        link2 = os.path.join(self.brain, 'alias2.brainview-5s.json')
        os.symlink(self._file(os.path.join(self.tmp, 'views'), 'data.json'), link2)
        self.assertTrue(_refused(link2))          # the target's name is not an allowed brainview name

    def test_list_dir_skips_everything_but_allowed_views(self):
        self._file(self.brain, EP + '.brainview-5s.json')
        self._file(self.brain, EP + '.brainview.json')
        self._file(self.brain, 'truth.brainview-5s.json')
        self._file(self.brain, 'brain-metrics-5s.json')
        self._file(self.brain, 'brainview-5s.json')
        os.symlink(self._file(self.evald, 'z.brainview-5s.json'), os.path.join(self.brain, 'zz.brainview-5s.json'))
        ok, skipped = guard.list_dir(self.brain, 'brainview')
        self.assertEqual([os.path.basename(p) for p in ok], [EP + '.brainview-5s.json', EP + '.brainview.json'])
        self.assertEqual(len(skipped), 4)

    def test_only_brainview_5s_names_are_new(self):
        """Over a generated corpus, the widened pattern accepts exactly OLD | <name>.brainview-5s.json."""
        stems = ['', 'a', 'ep-1', 'A9', '-a', '.a', '_a', 'a.b', 'a b', 'a/b']
        mids = ['brainview', 'brainview-5s', 'brainview-15s', 'brainview_5s', 'Brainview', 'brainview-5S', 'view',
                'brainview-5s.brainview', 'brainview.brainview-5s']
        tails = ['.json', '.JSON', '.json.bak', '', '.jso']
        n = 0
        for s, m, t in itertools.product(stems, mids, tails):
            name = (s + '.' if s else '') + m + t
            want = bool(OLD.match(name) or NEW_5S.match(name))
            self.assertEqual(bool(guard.KINDS['brainview'].match(name)), want, name)
            n += 1
        self.assertGreater(n, 400)

    def test_other_kinds_unchanged(self):
        self.assertEqual(guard.KINDS['index'].pattern, r'^BRAIN-INDEX\.json$')
        self.assertEqual(guard.KINDS['score'].pattern, r'^[A-Za-z0-9][A-Za-z0-9._-]*\.json$')
        self.assertEqual(guard.FORBIDDEN_DIRS, frozenset((
            'evaluator', 'journal', 'disclosures', 'dataset', 'datasets', 'manifests', 'day9', 'factory-v2',
            'odys-research-assets', 'custody', 'c13-sealing', 'lifecycle', 'truth')))
        self.assertEqual(guard.FORBIDDEN_NAME_RE.pattern,
                         r'(?i)(^EPISODE\.json$|truth|outcome|SCENARIOS|EVALUATOR|lifecycle|journal|disposition|'
                         r'label|evidence_pack|\.tsv$)')

    def test_load_view_5s_name_needs_its_hash(self):
        with open(FIX, 'rb') as fh:
            data = fh.read()
        sha = hashlib.sha256(data).hexdigest()
        p = self._file(self.brain, EP + '.brainview-5s.json', data)
        view, prov = load_view(p, expected_sha256=sha)
        self.assertEqual(prov['verification'], 'GIVEN_HASH')
        self.assertEqual(view.sha, sha)
        with self.assertRaises(Refused):
            load_view(p, expected_sha256='0' * 64)
        # a BRAIN-INDEX next to it that does not list the 5 s file name: without a given hash the view is refused
        with open(os.path.join(self.brain, 'BRAIN-INDEX.json'), 'w') as fh:
            json.dump({'episodes': [{'file': EP + '.brainview.json', 'episode_id': EP, 'brainview_sha256': '1' * 64}]}, fh)
        with self.assertRaises(Refused):
            load_view(p)
        view, prov = load_view(p, expected_sha256=sha)
        self.assertEqual(prov['verification'], 'GIVEN_HASH')

    def test_cli_decide_on_a_5s_name(self):
        import brain as cli
        with open(FIX, 'rb') as fh:
            data = fh.read()
        p = self._file(self.brain, EP + '.brainview-5s.json', data)
        out = os.path.join(self.tmp, 'out')
        with contextlib.redirect_stdout(io.StringIO()):
            rc = cli.main(['decide', '--brainview', p, '--sha256', hashlib.sha256(data).hexdigest(), '--out', out,
                           '--source-sha', '3' * 40])
        self.assertEqual(rc, 0)
        self.assertIn((os.path.realpath(p), 'brainview'), guard.OPENED)


if __name__ == '__main__':
    unittest.main()
