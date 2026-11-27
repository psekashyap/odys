"""Tests of apps/odys-demo/protected_paths.py on temporary trees. HOME is a temporary directory: no real store is read.

    python3 -I -B apps/odys-demo/test_protected_paths.py
"""
import contextlib
import io
import os
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import protected_paths as pp  # noqa: E402


class Protected(unittest.TestCase):
    def setUp(self):
        self.d = os.path.realpath(tempfile.mkdtemp(prefix='pp-'))
        self.home, os.environ['HOME'] = os.environ.get('HOME'), os.path.join(self.d, 'home')
        self.env_store = os.environ.pop('ODYS_FACTORY_STORE', None)
        for p in ('home/factory-store/approved', 'home/odys-work/live-shadow/c-1/run/_governance', 'store2/runs/ep-1/state', 'elsewhere/recorded/c-2/run',
                  'gov-state', 'work', 'repo/docs'):
            os.makedirs(os.path.join(self.d, p))
        for p in ('store2/WRITER.lock', 'elsewhere/recorded/X-LEDGER.jsonl', 'gov-state/GOVERNANCE-LEDGER.jsonl', 'work/a-file'):
            open(os.path.join(self.d, p), 'w').close()
        os.symlink(os.path.join(self.d, 'store2'), os.path.join(self.d, 'work', 'link-to-store'))
        os.symlink(os.path.join(self.d, 'nowhere'), os.path.join(self.d, 'work', 'dangling'))

    def tearDown(self):
        os.environ['HOME'] = self.home
        if self.env_store is not None:
            os.environ['ODYS_FACTORY_STORE'] = self.env_store
        shutil.rmtree(self.d)

    def why(self, rel, **kw):
        return pp.problem(os.path.join(self.d, rel), repo=os.path.join(self.d, 'repo'), **kw)

    def test_a_place_of_its_own_may_be_written(self):
        for rel in ('work/new', 'work/new/deeper/still', 'work', 'work/a-file', 'brand-new-root/x', 'repo-2/x', 'store22/x'):
            with self.subTest(rel):
                self.assertIsNone(self.why(rel))

    def test_every_protected_tree_is_refused_wherever_it_is(self):
        cases = {'home/factory-store/x': 'inside the Factory store', 'home/factory-store': 'inside the Factory store',
                 'home/factory-store/approved/NOTE.json': 'inside the Factory store',
                 'home/odys-work/live-shadow/REPORT.md': 'the recorded post-seal outputs',
                 'home/odys-work/live-shadow/c-1/run/_governance/new': 'the recorded post-seal outputs',
                 'repo/out': 'this repository', 'repo': 'this repository', 'repo/docs/x/y': 'this repository',
                 'store2/gov': 'a Factory store', 'store2/runs/ep-1/state/extra': 'a Factory store', 'store2': 'a Factory store',
                 'elsewhere/recorded/c-2/run/new': 'recorded outputs', 'elsewhere/recorded/NEW.md': 'recorded outputs',
                 'gov-state': 'an existing governance state', 'gov-state/again': 'an existing governance state'}
        for rel, word in cases.items():
            with self.subTest(rel):
                why = self.why(rel)
                self.assertIsNotNone(why, 'must be refused')
                self.assertIn(word, why)

    def test_the_store_in_use_is_protected_when_it_carries_no_mark(self):
        bare = os.path.join(self.d, 'bare-store')
        os.makedirs(bare)
        self.assertIsNone(self.why('bare-store/x'))
        self.assertIn('the Factory store', self.why('bare-store/x', store=bare))
        os.environ['ODYS_FACTORY_STORE'] = bare
        try:
            self.assertIn('the Factory store', self.why('bare-store/x'))
            self.assertIn('the default Factory store', self.why('home/factory-store/x'), 'the default store stays protected when another is in use')
        finally:
            del os.environ['ODYS_FACTORY_STORE']

    def test_a_link_cannot_move_an_output_into_a_protected_tree(self):
        self.assertIn('a Factory store', self.why('work/link-to-store/gov'))
        self.assertIn('a Factory store', self.why('work/link-to-store'))
        os.symlink(os.path.join(self.d, 'home', 'odys-work', 'live-shadow', 'c-1'), os.path.join(self.d, 'work', 'c'))
        self.assertIn('the recorded post-seal outputs', self.why('work/c/run/x'))
        self.assertIn('this repository', pp.problem(os.path.join(self.d, 'work', '..', 'repo', 'x'), repo=os.path.join(self.d, 'repo')))

    def test_new_refuses_what_exists_even_a_dangling_link(self):
        for rel in ('work', 'work/a-file', 'work/dangling'):
            with self.subTest(rel):
                self.assertIn('exists', self.why(rel, new=True))
        self.assertIsNone(self.why('work/not-yet', new=True))

    def test_a_directory_that_cannot_be_listed_is_a_refusal(self):
        if os.geteuid() == 0:
            self.skipTest('root lists every directory')
        closed = os.path.join(self.d, 'closed')
        os.makedirs(os.path.join(closed, 'inner'))
        os.chmod(closed, 0o000)
        try:
            self.assertIn('cannot be inspected', self.why('closed/inner/x'))
        finally:
            os.chmod(closed, 0o700)

    def test_this_checkout_and_empty_paths(self):
        self.assertIn('this repository', pp.problem(os.path.join(pp.REPO, 'anything')))
        self.assertIn('this repository', pp.problem(os.path.join(HERE, 'x.json')))
        for bad in ('', None):
            self.assertEqual(pp.problem(bad), 'no path was given')

    def test_the_path_is_judged_as_the_tool_will_open_it(self):
        """Nothing is expanded: a tool that opens '~/x' as given creates a directory named '~' in its working directory. So
        such a path is refused, and a relative path is judged from the working directory."""
        for bad in ('~/gov', '~', '~other/x', '~/odys-work/replay'):
            with self.subTest(bad):
                self.assertIn("begins with '~'", pp.problem(bad, repo=os.path.join(self.d, 'repo')))
        self.assertIsNone(self.why('work/~/x'), "a '~' that is not the first character is an ordinary name")
        # judged with its line break, a path would be handed on without it: 'store2' + line break is no store, 'store2' is one
        for bad in ('store2\n', 'work/x\n', 'work/a\tb', 'work/\x7f', '\nwork/x'):
            with self.subTest(repr(bad)):
                self.assertIn('control character', self.why(bad))
        here = os.getcwd()
        try:
            os.chdir(os.path.join(self.d, 'store2'))
            self.assertIn('a Factory store', pp.problem('gov', repo=os.path.join(self.d, 'repo')))
            self.assertIn('a Factory store', pp.problem('./runs/../gov2', repo=os.path.join(self.d, 'repo')))
            os.chdir(os.path.join(self.d, 'work'))
            self.assertIsNone(pp.problem('gov', repo=os.path.join(self.d, 'repo')))
            self.assertIn('a Factory store', pp.problem('../store2/gov', repo=os.path.join(self.d, 'repo')))
            self.assertEqual(pp.resolve('gov'), os.path.join(self.d, 'work', 'gov'))
            self.assertEqual(pp.resolve('~/x'), os.path.join(self.d, 'work', '~', 'x'), 'where a tool that opens it as given would write')
        finally:
            os.chdir(here)

    def test_trees_are_recognised_by_what_they_hold(self):
        for rel in ('never-locked-store/approved', 'copied-outputs/run/ep-1', 'other-checkout/ops', 'a-worktree/apps', 'home/work'):
            os.makedirs(os.path.join(self.d, rel))
        for rel in ('never-locked-store/STORE.json', 'copied-outputs/run/SUMMARY.brain.json', 'a-worktree/.git'):
            open(os.path.join(self.d, rel), 'w').close()
        os.makedirs(os.path.join(self.d, 'other-checkout', '.git'))
        cases = {'never-locked-store/gov': 'a Factory store', 'never-locked-store/approved/x.json': 'a Factory store',
                 'copied-outputs/run/new-directory': 'a post-seal directory', 'copied-outputs/NOTE.md': 'a post-seal directory',
                 'copied-outputs/run/ep-1/x.json': 'a post-seal directory',
                 'other-checkout/ops/x.json': 'a Git checkout', 'other-checkout/new': 'a Git checkout', 'a-worktree/apps/x': 'a Git checkout'}
        for rel, word in cases.items():
            with self.subTest(rel):
                self.assertIn(word, self.why(rel) or 'NOT REFUSED')
        # a home directory under version control does not make every destination below it a checkout
        os.makedirs(os.path.join(self.d, 'home', '.git'))
        self.assertIsNone(self.why('home/work/out'))
        self.assertIn('Factory store', self.why('home/factory-store/x'))
        os.makedirs(os.path.join(self.d, 'home', 'project', '.git'))
        self.assertIn('a Git checkout', self.why('home/project/out'))

    def test_sealed_evidence_is_recognised_wherever_it_is_copied(self):
        for rel in ('copy/odys/_governance', 'copy/factory/run/state', 'stage/state'):
            os.makedirs(os.path.join(self.d, rel))
        for rel in ('copy/ODYS-EVIDENCE-ROOT.json', 'copy/factory/run/state/SHA256SUMS', 'stage/state/SHA256SUMS'):
            open(os.path.join(self.d, rel), 'w').close()
        for rel in ('copy/odys/new-state', 'copy/NOTE.md', 'copy/factory/run/state/new', 'stage/state/extra-file', 'stage/state/deeper/x'):
            with self.subTest(rel):
                self.assertIn('inside sealed evidence', self.why(rel) or 'NOT REFUSED')
        self.assertIsNone(self.why('stage/beside-the-sealed-stage'))

    def test_a_lock_is_its_file_not_its_name(self):
        store, repo = os.path.join(self.d, 'store2'), os.path.join(self.d, 'repo')
        heavy, link, other = (os.path.join(self.d, 'work', n) for n in ('heavy.lock', 'h.lock', 'two-names.lock'))
        open(heavy, 'w').close()
        os.link(os.path.join(store, 'WRITER.lock'), link)                  # the writer lock of a store, under a name elsewhere
        os.link(os.path.join(self.d, 'work', 'a-file'), other)             # any file with a second name
        self.assertIsNone(pp.lock_problem(heavy, store, repo=repo))
        self.assertIsNone(pp.lock_problem(os.path.join(self.d, 'work', 'no-such.lock'), store, repo=repo))
        self.assertIn('is the writer lock of the Factory store', pp.lock_problem(link, store, repo=repo))
        self.assertIn('has 2 names', pp.lock_problem(link, os.path.join(self.d, 'bare'), repo=repo), 'also when it is not the store in use')
        self.assertIn('has 2 names', pp.lock_problem(other, store, repo=repo))
        self.assertIn('not a regular file', pp.lock_problem(os.path.join(self.d, 'work'), store, repo=repo))
        self.assertIn('inside the Factory store', pp.lock_problem(os.path.join(store, 'WRITER.lock'), store, repo=repo))
        with contextlib.redirect_stderr(io.StringIO()) as err:
            self.assertEqual(pp.main(['--lock', '--store', store, link]), 64)
            self.assertEqual(pp.main(['--lock', '--store', store, heavy]), 0)
        self.assertIn('under another name', err.getvalue())

    def test_a_tool_asks_about_all_its_outputs_first(self):
        ok, bad = os.path.join(self.d, 'work', 'ok.json'), os.path.join(self.d, 'store2', 'x.json')
        self.assertIsNone(pp.first_problem([('--out-json', ok), ('--out-md', None)]))
        why = pp.first_problem([('--out-json', ok), ('--out-md', bad)])
        self.assertTrue(why.startswith('--out-md: '), why)
        self.assertIn('inside a Factory store', why)
        self.assertIn('exists: a new path is required', pp.first_problem([('--out', os.path.join(self.d, 'work', 'a-file'))]))
        self.assertIsNone(pp.first_problem([('--out', os.path.join(self.d, 'work', 'a-file'))], new=False))

    def test_the_command_line_says_why_and_exits_64(self):
        run = lambda *a: subprocess.run([sys.executable, '-I', '-B', os.path.join(HERE, 'protected_paths.py')] + list(a), capture_output=True, text=True)   # noqa: E731
        ok = run('--store', os.path.join(self.d, 'store2'), os.path.join(self.d, 'work', 'x'), os.path.join(self.d, 'work', 'y'))
        self.assertEqual((ok.returncode, ok.stdout, ok.stderr), (0, '', ''))
        bad = run('--what', 'govern --state', '--new', os.path.join(self.d, 'work', 'x'), os.path.join(self.d, 'store2', 'gov'))
        self.assertEqual(bad.returncode, 64)
        self.assertIn('odys: govern --state:', bad.stderr)
        self.assertIn('inside a Factory store', bad.stderr)
        self.assertEqual(run('--new', os.path.join(self.d, 'work')).returncode, 64)
        self.assertEqual(run('--ne', os.path.join(self.d, 'work', 'x')).returncode, 2, 'an abbreviated option is not accepted')
        import contextlib
        import io
        with contextlib.redirect_stderr(io.StringIO()) as err:
            self.assertEqual(pp.main([os.path.join(self.d, 'work', 'x')]), 0)
            self.assertEqual(pp.main(['--what', 'check --out', os.path.join(self.d, 'work', 'x'), os.path.join(self.d, 'store2', 'gov')]), 64)
        self.assertIn('odys: check --out:', err.getvalue())
        shown = run('--print', os.path.join(self.d, 'work', 'link-to-store', '..', 'work', 'x'), os.path.join(self.d, 'work', 'y'))
        self.assertEqual((shown.returncode, shown.stdout.split()), (0, [os.path.join(self.d, 'work', 'x'), os.path.join(self.d, 'work', 'y')]),
                         'the caller hands the tool the path that was judged')
        self.assertEqual(run('--print', os.path.join(self.d, 'store2', 'x')).stdout, '')
        said = io.StringIO()
        with contextlib.redirect_stdout(said):
            self.assertEqual(pp.main(['--print', os.path.join(self.d, 'work', 'link-to-store', '..', 'work', 'x')]), 0)
        self.assertEqual(said.getvalue().split(), [os.path.join(self.d, 'work', 'x')])


if __name__ == '__main__':
    unittest.main(verbosity=1)
