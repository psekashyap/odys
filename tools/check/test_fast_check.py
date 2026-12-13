"""Tests of tools/check/fast_check.py: the runner must never turn something that did not run, or did not pass, into PASS.

    python3 -I -B tools/check/test_fast_check.py

Each case runs the real runner on a throwaway checkout holding a few tiny scripts.
"""
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
RUNNER = os.path.join(HERE, 'fast_check.py')
PASSING = 'import unittest\nclass T(unittest.TestCase):\n    def test_a(self):\n        pass\n    def test_b(self):\n        pass\nunittest.main()\n'
FAILING = 'import unittest\nclass T(unittest.TestCase):\n    def test_a(self):\n        self.fail("no")\nunittest.main()\n'
SKIPPING = 'import unittest\nclass T(unittest.TestCase):\n    def test_a(self):\n        pass\n    def test_b(self):\n        self.skipTest("no fixture")\nunittest.main()\n'
EMPTY = 'import unittest\nunittest.main()\n'


class Runner(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='odys-fastcheck-')
        self.repo = os.path.join(self.d, 'repo')
        os.makedirs(self.repo)
        for name, body in (('ok.py', PASSING), ('bad.py', FAILING), ('skip.py', SKIPPING), ('none.py', EMPTY),
                           ('slow.py', 'import time\ntime.sleep(60)\n'), ('kube.py', 'import subprocess, sys\nsys.exit(subprocess.call(["kubectl", "get", "ns"]))\n')):
            with open(os.path.join(self.repo, name), 'w') as f:
                f.write(body)
        self.env = dict(os.environ, HOLD_FILES=os.path.join(self.d, 'no-hold'), ODYS_FACTORY_STORE=os.path.join(self.d, 'no-store'))

    def tearDown(self):
        shutil.rmtree(self.d)

    def run_check(self, items, *args, budget=300, profiles=None, env=None, out=None, top=None):
        man = os.path.join(self.d, 'manifest.json')
        with open(man, 'w') as f:
            json.dump(dict({'schema': 'odys.check.manifest.v1', 'budget_s': budget, 'jobs': 2, 'profiles': profiles or {'vm': {}},
                            'items': items}, **(top or {})), f)
        if out is None:
            out = tempfile.mkdtemp(prefix='out-', dir=self.d)
            os.rmdir(out)
        p = subprocess.run([sys.executable, '-I', '-B', RUNNER, '--repo', self.repo, '--manifest', man, '--out', out] + list(args),
                           capture_output=True, text=True, env=env or self.env)
        rep = None
        if os.path.isfile(os.path.join(out, 'ODYS-CHECK.json')):
            with open(os.path.join(out, 'ODYS-CHECK.json')) as f:
                rep = json.load(f)
        return p.returncode, p.stdout + p.stderr, rep

    def status(self, rep):
        return {i['id']: i['status'] for i in rep['items']}

    def item(self, id_, *cmds, **kw):
        return dict({'id': id_, 'timeout_s': 30, 'commands': [c if isinstance(c, dict) else {'unittest': c} for c in cmds]}, **kw)

    def test_all_passing_is_green_and_counts_what_ran(self):
        rc, out, rep = self.run_check([self.item('a', 'ok.py'), self.item('b', 'ok.py', {'run': [sys.executable, '-c', 'pass']})])
        self.assertEqual((rc, rep['verdict'], rep['counts']), (0, 'GREEN', {'PASS': 2, 'FAIL': 0, 'TIMEOUT': 0, 'NOT RUN': 0}), out)
        self.assertEqual({i['id']: i['tests'] for i in rep['items']}, {'a': 2, 'b': 2})

    def test_items_sharing_a_mutex_never_overlap(self):
        log = os.path.join(self.d, 'spans.txt')
        body = 'import sys, time\nt = time.time(); time.sleep(0.6)\nopen(sys.argv[1], "a").write("%f %f\\n" % (t, time.time()))\n'
        with open(os.path.join(self.repo, 'span.py'), 'w') as f:
            f.write(body)
        items = [self.item('m%d' % n, {'run': [sys.executable, 'span.py', log]}, mutex='shared') for n in range(3)]
        rc, out, rep = self.run_check(items)
        self.assertEqual(rc, 0, out)
        with open(log) as f:
            spans = sorted(tuple(float(x) for x in line.split()) for line in f)
        self.assertEqual(len(spans), 3)
        self.assertTrue(all(a[1] <= b[0] for a, b in zip(spans, spans[1:])), spans)

    def spans(self, items, *args):
        log = os.path.join(self.d, 'named-spans.txt')
        body = 'import sys, time\nt = time.time(); time.sleep(0.4)\nopen(sys.argv[1], "a").write("%s %f %f\\n" % (sys.argv[2], t, time.time()))\n'
        with open(os.path.join(self.repo, 'named.py'), 'w') as f:
            f.write(body)
        rc, out, rep = self.run_check([dict(self.item(n, {'run': [sys.executable, 'named.py', log, n]}), **kw) for n, kw in items], *args)
        self.assertEqual(rc, 0, out)
        with open(log) as f:
            return {line.split()[0]: tuple(float(x) for x in line.split()[1:]) for line in f}

    def test_a_held_mutex_never_idles_a_worker(self):
        # two workers: the second mutex item waits, and the free worker takes the item without a mutex meanwhile
        s = self.spans([('m1', {'mutex': 'shared'}), ('m2', {'mutex': 'shared'}), ('free', {})])
        self.assertLessEqual(s['m1'][1], s['m2'][0], s)
        self.assertLess(s['free'][0], s['m1'][1], 'the item without a mutex ran beside the first mutex item: %s' % s)

    def test_the_item_with_the_longest_limit_starts_first(self):
        s = self.spans([('short', {'timeout_s': 30}), ('long', {'timeout_s': 60})], '--jobs', '1')
        self.assertLessEqual(s['long'][1], s['short'][0], s)

    def test_a_check_run_never_skips_a_test_marked_slow(self):
        with open(os.path.join(self.repo, 'marked.py'), 'w') as f:
            f.write('import sys, unittest\nsys.path.insert(0, %r)\nfrom slow import slow\nclass T(unittest.TestCase):\n'
                    '    @slow("waits on a real lock")\n    def test_slow(self):\n        pass\nunittest.main()\n' % HERE)
        p = subprocess.run([sys.executable, '-I', '-B', os.path.join(self.repo, 'marked.py')], capture_output=True, text=True,
                           env=dict(self.env, ODYS_SKIP_SLOW='1'))
        self.assertIn('OK (skipped=1)', p.stderr, 'a quick local loop skips it')
        rc, out, rep = self.run_check([self.item('a', 'marked.py')], env=dict(self.env, ODYS_SKIP_SLOW='1'))
        self.assertEqual((rc, rep['items'][0]['tests'], rep['items'][0]['skipped']), (0, 1, 0), out)

    def test_durations_lists_the_slowest_tests_by_their_declared_id(self):
        with open(os.path.join(self.repo, 'timed.py'), 'w') as f:
            f.write('import time, unittest\nclass T(unittest.TestCase):\n    def test_slow(self):\n        time.sleep(0.3)\n'
                    '    def test_quick(self):\n        pass\nunittest.main()\n')
        rc, out, rep = self.run_check([self.item('a', 'timed.py')], '--durations', '5')
        self.assertEqual((rc, rep['items'][0]['tests']), (0, 2), out)
        if sys.version_info >= (3, 12):           # unittest --durations is Python 3.12 and later
            self.assertEqual(rep['slowest_tests'][0]['test'], 'timed.T.test_slow', out)
            self.assertGreaterEqual(rep['slowest_tests'][0]['seconds'], 0.3)
            self.assertIn('timed.T.test_slow', out)

    def test_an_item_pins_the_environment_its_result_depends_on(self):
        with open(os.path.join(self.repo, 'env.py'), 'w') as f:
            f.write('import os, sys\nsys.exit(0 if (os.environ.get("ODYS_T_SET"), os.environ.get("ODYS_T_UNSET")) == ("yes", None) else 1)\n')
        cmd = {'run': [sys.executable, 'env.py']}
        rc, out, rep = self.run_check([self.item('pinned', cmd, env={'ODYS_T_SET': 'yes', 'ODYS_T_UNSET': None}), self.item('ambient', cmd)],
                                      env=dict(self.env, ODYS_T_UNSET='leaked'))
        self.assertEqual((rc, self.status(rep)), (1, {'pinned': 'PASS', 'ambient': 'FAIL'}), out)

    def test_a_failing_command_fails_the_item_and_the_run(self):
        rc, out, rep = self.run_check([self.item('good', 'ok.py'), self.item('broken', 'ok.py', 'bad.py', 'ok.py')])
        self.assertEqual((rc, rep['verdict'], self.status(rep)), (1, 'NOT GREEN', {'good': 'PASS', 'broken': 'FAIL'}), out)
        self.assertIn('bad.py exited 1', out)

    def test_a_timeout_is_a_timeout_never_a_pass(self):
        rc, out, rep = self.run_check([self.item('slow', {'run': [sys.executable, 'slow.py']}, timeout_s=1)])
        self.assertEqual((rc, self.status(rep)), (1, {'slow': 'TIMEOUT'}), out)

    def test_a_missing_requirement_is_not_run_and_not_green(self):
        items = [self.item('needs-file', 'ok.py', requires=[{'path': os.path.join(self.d, 'absent'), 'why': 'sealed evidence'}]),
                 self.item('needs-exe', 'ok.py', requires=[{'exe': 'no-such-executable-odys'}]),
                 self.item('needs-env', 'ok.py', requires=[{'env': 'ODYS_NO_SUCH_VARIABLE'}]),
                 self.item('needs-ref', 'ok.py', requires=[{'git_ref': 'origin/no-such-branch-odys'}]),
                 self.item('needs-python', 'ok.py', python='models-venv')]
        rc, out, rep = self.run_check(items, env=dict(self.env, ODYS_MODELS_PYTHON=os.path.join(self.d, 'no-python')))
        self.assertEqual((rc, set(self.status(rep).values()), rep['counts']['NOT RUN']), (1, {'NOT RUN'}, 5), out)
        self.assertIn('sealed evidence', out)

    def test_a_missing_tool_the_item_declares_unavailable_is_unavailable_and_never_passed(self):
        """A requirement with "when_absent": "UNAVAILABLE" (and its one-line fix) makes the item UNAVAILABLE on every
        profile: listed apart, never counted as passed, and the run stays green on what did run."""
        tool = {'exe': 'no-such-executable-odys', 'why': 'a third-party tool', 'when_absent': 'UNAVAILABLE', 'fix': 'fetch-the-tool --now'}
        for profile in ('vm', 'ci'):
            rc, out, rep = self.run_check([self.item('portable', 'ok.py'), self.item('tool', 'ok.py', requires=[tool])], '--profile', profile,
                                          profiles={'vm': {}, 'ci': {}})
            self.assertEqual((rc, rep['verdict'], self.status(rep)), (0, 'GREEN', {'portable': 'PASS', 'tool': 'UNAVAILABLE'}), out)
            self.assertEqual((rep['counts']['PASS'], rep['counts']['NOT RUN'], rep['counts']['UNAVAILABLE']), (1, 0, 1))
            self.assertIn('fix: fetch-the-tool --now', out)
            self.assertIn('1 UNAVAILABLE on this host', out)
        rc, out, rep = self.run_check([self.item('tool', 'ok.py', requires=[tool])], '--only', 'tool')
        self.assertEqual((rc, rep['verdict'], rep['counts']['PASS']), (1, 'NOT GREEN', 0), 'nothing executed is never green')
        hard = dict(tool, exe='no-such-other-executable-odys', when_absent=None)
        rc, out, rep = self.run_check([self.item('tool', 'ok.py', requires=[tool, {'exe': 'no-such-other-executable-odys'}])])
        self.assertEqual((rc, self.status(rep)), (1, {'tool': 'NOT RUN'}), 'a missing ordinary requirement still wins')
        for bad in (dict(tool, when_absent='PASS'), {k: v for k, v in tool.items() if k != 'fix'}, hard):
            rc, out, _ = self.run_check([self.item('tool', 'ok.py', requires=[bad])])
            self.assertEqual(rc, 2, out)
            self.assertIn('when_absent', out)

    def test_a_missing_model_artifact_is_not_run_and_an_installed_one_runs(self):
        root = os.path.join(self.d, 'model-root')
        need = [{'model_artifact': 'apps/odys-models/parity/GOLDEN-PARITY.json', 'why': 'the golden parity record'}]
        rc, out, rep = self.run_check([self.item('needs-model', 'ok.py', requires=need)], env=dict(self.env, ODYS_MODEL_ROOT=root))
        self.assertEqual((rc, self.status(rep)), (1, {'needs-model': 'NOT RUN'}), out)
        self.assertIn('the golden parity record', out)
        os.makedirs(os.path.join(root, 'apps', 'odys-models', 'parity'))
        with open(os.path.join(root, 'apps', 'odys-models', 'parity', 'GOLDEN-PARITY.json'), 'w') as f:
            f.write('{}')
        rc, out, rep = self.run_check([self.item('needs-model', 'ok.py', requires=need)], env=dict(self.env, ODYS_MODEL_ROOT=root))
        self.assertEqual((rc, self.status(rep)), (0, {'needs-model': 'PASS'}), out)

    def test_skipped_tests_are_never_counted_as_passed(self):
        rc, out, rep = self.run_check([self.item('undeclared', 'skip.py'),
                                       self.item('declared', 'skip.py', declared_skips={'count': 1, 'why': 'fixture absent off the lab host'}),
                                       self.item('declared-wrong', 'skip.py', declared_skips={'count': 2, 'why': 'x'})])
        self.assertEqual((rc, self.status(rep)), (1, {'undeclared': 'FAIL', 'declared': 'PASS', 'declared-wrong': 'FAIL'}), out)
        self.assertIn('1 declared skip(s): fixture absent off the lab host', out)
        self.assertEqual([i['skipped'] for i in rep['items']], [1, 1, 1])

    def test_a_suite_that_runs_no_test_fails(self):
        with open(os.path.join(self.repo, 'silent.py'), 'w') as f:
            f.write('pass\n')                                   # exits 0 and runs nothing: must not count as a passed suite
        rc, out, rep = self.run_check([self.item('empty', 'none.py'), self.item('silent', 'silent.py')])
        self.assertEqual((rc, self.status(rep)), (1, {'empty': 'FAIL', 'silent': 'FAIL'}), out)
        self.assertIn('silent.py ran no test', out)

    def test_an_excluded_item_is_listed_as_excluded_and_not_passed(self):
        profiles = {'vm': {}, 'ci': {'exclude': {'lab-only': 'needs sealed evidence that is not in the repository'}}}
        items = [self.item('portable', 'ok.py'), self.item('lab-only', 'bad.py')]
        rc, out, rep = self.run_check(items, '--profile', 'ci', profiles=profiles)
        self.assertEqual((rc, self.status(rep), rep['counts']['PASS'], rep['excluded']),
                         (0, {'portable': 'PASS'}, 1, {'lab-only': 'needs sealed evidence that is not in the repository'}), out)
        self.assertIn('EXCLUDED', out)
        rc, out, rep = self.run_check(items, profiles=profiles)
        self.assertEqual((rc, self.status(rep)), (1, {'portable': 'PASS', 'lab-only': 'FAIL'}), 'the default profile runs everything')
        self.assertEqual(self.run_check(items, '--profile', 'nope', profiles=profiles)[0], 2)

    def test_a_profile_may_state_its_own_budget(self):
        slow = [self.item('a', {'run': [sys.executable, '-c', 'import time; time.sleep(1.5)']})]
        profiles = {'vm': {}, 'ci': {'budget_s': 60}}
        rc, out, rep = self.run_check(slow, budget=1, profiles=profiles)
        self.assertEqual((rc, rep['budget_s']), (3, 1), 'the default profile keeps the manifest budget')
        rc, out, rep = self.run_check(slow, '--profile', 'ci', budget=1, profiles=profiles)
        self.assertEqual((rc, rep['budget_s'], rep['verdict']), (0, 60, 'GREEN'))

    def test_over_budget_is_not_green(self):
        rc, out, rep = self.run_check([self.item('a', {'run': [sys.executable, '-c', 'import time; time.sleep(1.5)']})], budget=1)
        self.assertEqual((rc, rep['verdict'], self.status(rep)), (3, 'OVER BUDGET', {'a': 'PASS'}), out)

    def test_the_lab_cluster_tools_are_not_reachable_through_path(self):
        rc, out, rep = self.run_check([self.item('kube', {'run': [sys.executable, 'kube.py']})])
        self.assertEqual((rc, self.status(rep)), (1, {'kube': 'FAIL'}), out)
        with open(rep['items'][0]['log']) as f:
            self.assertIn('BLOCKED: kubectl is not available inside odys check', f.read())

    def test_a_hold_file_or_a_campaign_process_refuses_to_start(self):
        hold = os.path.join(self.d, 'HOLD')
        open(hold, 'w').close()
        rc, out, rep = self.run_check([self.item('a', 'ok.py')], env=dict(self.env, HOLD_FILES=hold))
        self.assertEqual((rc, rep), (2, None), out)
        self.assertIn('hold file', out)
        # a harmless sleeper whose command line carries a name the runner looks for
        p = subprocess.Popen([sys.executable, '-I', '-c', 'import time; time.sleep(60)', 'fixture-not-a-campaign/odys_local.py run'])
        try:
            rc, out, rep = self.run_check([self.item('a', 'ok.py')])
        finally:
            p.kill()
            p.wait()
        self.assertEqual((rc, rep), (2, None), out)

    def test_a_write_to_the_lab_store_is_detected(self):
        store = os.path.join(self.d, 'store')
        os.makedirs(os.path.join(store, 'approved'))
        body = 'import os, sys\nopen(os.path.join(sys.argv[1], "approved", "WRITTEN-BY-A-TEST.json"), "w").close()\n'
        with open(os.path.join(self.repo, 'writes.py'), 'w') as f:
            f.write(body)
        env = dict(self.env, ODYS_FACTORY_STORE=store)
        rc, out, rep = self.run_check([self.item('reads', 'ok.py')], env=env)
        self.assertEqual((rc, self.status(rep), rep['lab_store']['untouched'], rep['verdict']), (0, {'reads': 'PASS'}, True, 'GREEN'), out)
        self.assertIn('lab store not written to', out)
        rc, out, rep = self.run_check([self.item('writes', {'run': [sys.executable, 'writes.py', store]})], env=env)
        self.assertEqual((rc, self.status(rep), rep['lab_store']['untouched'], rep['verdict']), (1, {'writes': 'PASS'}, False, 'NOT GREEN'), out)
        self.assertIn('LAB STORE CHANGED', out)
        self.assertEqual(rep['counts']['PASS'], 1, 'the store is a condition of the run, not an item that can pass')

    def test_a_change_deep_inside_the_store_is_detected(self):
        """A sealed stage lies several levels down. A line appended to one of its files changes no directory: the size does."""
        store = os.path.join(self.d, 'store')
        seal = os.path.join(store, 'runs', 'ep-x', 'state', 'SHA256SUMS')
        os.makedirs(os.path.dirname(seal))
        with open(seal, 'w') as f:
            f.write('a\n')
        env = dict(self.env, ODYS_FACTORY_STORE=store)
        append = self.item('appends', {'run': [sys.executable, '-c', 'import sys; open(sys.argv[1], "a").write("x\\n")', seal]})
        rc, out, rep = self.run_check([append], env=env)
        self.assertEqual((rc, rep['verdict'], rep['lab_store']['untouched']), (1, 'NOT GREEN', False), out)
        self.assertIn(seal, rep['lab_store']['changed'])
        rewrite = self.item('rewrites', {'run': [sys.executable, '-c', 'import sys; open(sys.argv[1], "w").write("b\\nx\\n")', seal]})
        rc, out, rep = self.run_check([rewrite], env=env)
        self.assertEqual((rc, rep['lab_store']['untouched']), (1, False), 'the same size, a later modification time')
        rc, out, rep = self.run_check([self.item('reads', {'run': [sys.executable, '-c', 'import sys; open(sys.argv[1]).read()', seal]})], env=env)
        self.assertEqual((rc, rep['lab_store']['untouched']), (0, True), out)

    def test_what_leaves_no_file_behind_and_what_changes_no_content_is_still_a_change(self):
        store = os.path.join(self.d, 'store')
        sealed = os.path.join(store, 'runs', 'ep-x', 'state', 'experiment.log')
        os.makedirs(os.path.dirname(sealed))
        with open(sealed, 'w') as f:
            f.write('sealed\n')
        env = dict(self.env, ODYS_FACTORY_STORE=store)
        py = lambda body, *a: {'run': [sys.executable, '-c', body] + list(a)}        # noqa: E731
        cases = {'a file made and removed in the root of the store':
                     py('import os, sys; p = os.path.join(sys.argv[1], "SCRATCH"); open(p, "w").close(); os.remove(p)', store),
                 'the mode of a sealed file changed': py('import os, sys; os.chmod(sys.argv[1], 0o600)', sealed),
                 'the store itself renamed away and back': py('import os, sys; os.rename(sys.argv[1], sys.argv[1] + ".x"); os.rename(sys.argv[1] + ".x", sys.argv[1])', store)}
        for name, command in cases.items():
            with self.subTest(name):
                os.chmod(sealed, 0o644)
                rc, out, rep = self.run_check([self.item('touches', command)], env=env)
                self.assertEqual((rc, rep['verdict'], rep['lab_store']['untouched']), (1, 'NOT GREEN', False), out)

    def test_a_store_that_appears_during_the_run_has_changed(self):
        store = os.path.join(self.d, 'not-yet-a-store')
        make = {'run': [sys.executable, '-c', 'import os, sys; os.makedirs(os.path.join(sys.argv[1], "approved")); '
                        'open(os.path.join(sys.argv[1], "approved", "LAB-SCOPE-1.json"), "w").close()', store]}
        rc, out, rep = self.run_check([self.item('creates', make)], env=dict(self.env, ODYS_FACTORY_STORE=store))
        self.assertEqual((rc, rep['verdict'], rep['lab_store']['untouched']), (1, 'NOT GREEN', False), out)
        self.assertIn('LAB STORE CHANGED', out)
        rc, out, rep = self.run_check([self.item('a', 'ok.py')], env=dict(self.env, ODYS_FACTORY_STORE=os.path.join(self.d, 'never-a-store')))
        self.assertEqual((rc, rep['lab_store']), (0, None), 'a host without a lab store has none to report on')

    def test_a_run_in_which_nothing_ran_is_not_green(self):
        profiles = {'vm': {}, 'ci': {'exclude': {'lab-only': 'needs sealed evidence'}}}
        store = os.path.join(self.d, 'store')
        os.makedirs(store)
        for env in (self.env, dict(self.env, ODYS_FACTORY_STORE=store)):                 # with and without a lab store to look at
            rc, out, rep = self.run_check([self.item('portable', 'ok.py'), self.item('lab-only', 'ok.py')], '--profile', 'ci', '--only', 'lab-only',
                                          profiles=profiles, env=env)
            self.assertEqual((rc, rep['verdict'], rep['items'], rep['counts']['PASS']), (1, 'NOT GREEN', [], 0), out)
            self.assertIn('no item was run', out)
            self.assertIn('NOT GREEN: 0 PASS', out)

    def test_the_output_directory_is_never_inside_the_store_or_the_checkout(self):
        store = os.path.join(self.d, 'store')
        os.makedirs(os.path.join(store, 'factory'))
        open(os.path.join(store, 'WRITER.lock'), 'w').close()
        env = dict(self.env, ODYS_FACTORY_STORE=store)
        listing = lambda root: sorted(os.path.join(d, n) for d, ds, fs in os.walk(root) for n in ds + fs)      # noqa: E731
        before = (listing(store), listing(self.repo))
        for where in (os.path.join(store, 'factory', '20261121T010203Z'), os.path.join(self.repo, 'check-out'), store):
            rc, out, rep = self.run_check([self.item('a', 'ok.py')], env=env, out=where)
            self.assertEqual((rc, rep), (2, None), out)
            self.assertIn('refused: the output directory', out)
        os.symlink(os.path.join(store, 'factory'), os.path.join(self.d, 'link'))
        rc, out, rep = self.run_check([self.item('a', 'ok.py')], env=env, out=os.path.join(self.d, 'link', 'x'))
        self.assertEqual((rc, rep), (2, None), out)
        self.assertEqual((listing(store), listing(self.repo)), before, 'a refused run creates nothing')

    def test_an_item_cannot_put_a_tool_before_the_refusing_stand_ins(self):
        tools = os.path.join(self.d, 'tools')
        os.makedirs(tools)
        with open(os.path.join(tools, 'kubectl'), 'w') as f:
            f.write('#!/bin/sh\necho REACHED-A-REAL-KUBECTL\nexit 0\n')
        os.chmod(os.path.join(tools, 'kubectl'), 0o755)
        rc, out, rep = self.run_check([self.item('kube', {'run': [sys.executable, 'kube.py']}, path_add=tools)])
        self.assertEqual((rc, self.status(rep)), (1, {'kube': 'FAIL'}), out)
        with open(rep['items'][0]['log']) as f:
            log = f.read()
        self.assertIn('BLOCKED: kubectl is not available inside odys check', log)
        self.assertNotIn('REACHED-A-REAL-KUBECTL', log)
        rc, out, rep = self.run_check([self.item('kube', {'run': [sys.executable, 'kube.py']}, env={'PATH': tools + ':/usr/bin:/bin'})])
        self.assertEqual((rc, rep), (2, None), out)
        self.assertIn('sets PATH', out)

    def test_an_item_that_runs_nothing_is_refused_and_options_are_written_in_full(self):
        rc, out, rep = self.run_check([{'id': 'empty', 'timeout_s': 30, 'commands': []}])
        self.assertEqual((rc, rep), (2, None), out)
        self.assertIn('has no command', out)
        rc, out, rep = self.run_check([self.item('a', 'ok.py')], '--profil', 'vm')
        self.assertEqual((rc, rep), (2, None), out)
        self.assertIn('unrecognized arguments', out)

    def test_stopping_the_run_reports_unfinished_items_as_not_run(self):
        man = os.path.join(self.d, 'manifest.json')
        with open(man, 'w') as f:
            json.dump({'budget_s': 300, 'jobs': 1, 'profiles': {'vm': {}},
                       'items': [self.item('slow', {'run': [sys.executable, 'slow.py']}, timeout_s=120), self.item('later', 'ok.py')]}, f)
        out = os.path.join(self.d, 'out-stop')
        p = subprocess.Popen([sys.executable, '-I', '-B', RUNNER, '--repo', self.repo, '--manifest', man, '--out', out],
                             stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, env=self.env)
        self.assertIn('odys check:', p.stdout.readline())       # the run has started
        time.sleep(1.0)
        p.terminate()
        text = p.stdout.read()
        p.stdout.close()
        self.assertEqual(p.wait(timeout=30), 1, text)
        with open(os.path.join(out, 'ODYS-CHECK.json')) as f:
            rep = json.load(f)
        self.assertEqual((self.status(rep), rep['stopped'], rep['verdict']), ({'slow': 'NOT RUN', 'later': 'NOT RUN'}, True, 'NOT GREEN'), text)


GUARDED = ('import os, unittest\nclass T(unittest.TestCase):\n    def test_a(self):\n        pass\n'
           '    def test_needs_lab(self):\n        self.assertTrue(os.path.exists("/no/such/lab/evidence"))\n'
           '    def test_skips(self):\n        self.skipTest("no sealed pack")\n'
           'if __name__ == "__main__":\n    unittest.main()\n')
FAKE_GO = r"""import json, os, re, sys
# a stand-in for `go test -json` over two packages, enough for the runner's handling of declared Go tests
open(os.environ['FAKE_GO_LOG'], 'a').write(json.dumps(sys.argv[1:]) + '\n')
a = sys.argv[1:]
tests = {'ex/mod/a': {'TestA': True, 'TestLab': False}, 'ex/mod/b': {'TestLab': True, 'TestB': True}}
pkgs = [x for x in a if x.startswith('./')]
pat = lambda flag: re.compile(a[a.index(flag) + 1]) if flag in a else None
lst, skp = pat('-list'), pat('-skip')
rc = 0
for d in pkgs:
    p = 'ex/mod/' + d[2:]
    for t, ok in tests[p].items():
        if lst:
            if lst.match(t):
                print(json.dumps({'Action': 'output', 'Package': p, 'Output': t + '\n'}))
        elif not (skp and skp.match(t)):
            print(json.dumps({'Action': 'pass' if ok else 'fail', 'Package': p, 'Test': t}))
            rc |= 0 if ok else 1
    print(json.dumps({'Action': 'output', 'Package': p, 'Output': 'ok  \t%s\t0.01s\n' % p}))
sys.exit(rc)
"""


class Unavailable(unittest.TestCase):
    """A profile such as `export` declares UNAVAILABLE work: whole items, single commands, single tests. What is declared
    does not run, is reported apart from PASS and FAIL, and a declaration that matches nothing fails its item."""
    tearDown, run_check, status, item = Runner.tearDown, Runner.run_check, Runner.status, Runner.item

    def setUp(self):
        Runner.setUp(self)
        with open(os.path.join(self.repo, 'lab.py'), 'w') as f:
            f.write(GUARDED)

    def profiles(self, **export):
        return {'vm': {}, 'export': export}

    def test_a_whole_item_declared_unavailable_is_not_run_listed_and_never_passed(self):
        items = [self.item('portable', 'ok.py'), self.item('lab-only', 'bad.py')]
        profiles = self.profiles(unavailable={'lab-only': {'reason': 'needs the sealed lab pack'}})
        rc, out, rep = self.run_check(items, '--profile', 'export', profiles=profiles)
        self.assertEqual((rc, rep['verdict'], self.status(rep), rep['counts']),
                         (0, 'GREEN', {'portable': 'PASS'}, {'PASS': 1, 'FAIL': 0, 'TIMEOUT': 0, 'NOT RUN': 0, 'UNAVAILABLE': 1}), out)
        self.assertEqual(rep['unavailable'], {'items': {'lab-only': 'needs the sealed lab pack'}, 'commands': {}, 'tests': {},
                                              'counts': {'items': 1, 'commands': 0, 'tests': 0}})
        self.assertIn('lab-only                     UNAVAILABLE', out)
        self.assertIn('UNAVAILABLE by profile export, not run and not passed: 1 item(s), 0 command(s), 0 test(s)', out)
        self.assertFalse(os.path.exists(os.path.join(os.path.dirname(rep['items'][0]['log']), 'lab-only.log')), 'it never ran')
        p = subprocess.run([sys.executable, '-I', '-B', RUNNER, '--repo', self.repo, '--manifest', os.path.join(self.d, 'manifest.json'),
                            '--profile', 'export', '--list'], capture_output=True, text=True, env=self.env)
        self.assertIn('[UNAVAILABLE in export: needs the sealed lab pack]', p.stdout)
        rc, out, rep = self.run_check(items, '--profile', 'export', '--only', 'lab-only', profiles=profiles)
        self.assertEqual((rc, rep['verdict'], rep['items']), (1, 'NOT GREEN', []), 'nothing ran: not green')
        rc, out, rep = self.run_check(items, profiles=profiles)
        self.assertEqual((rc, self.status(rep), 'unavailable' in rep, 'UNAVAILABLE' in rep['counts']), (1, {'portable': 'PASS', 'lab-only': 'FAIL'}, False, False),
                         'another profile declares nothing and reports as before')

    def test_declared_tests_are_removed_before_they_run_and_are_no_skips(self):
        decl = {'lab.T.test_needs_lab': 'reads the sealed lab pack', 'lab.T.test_skips': 'needs the sealed pack'}
        profiles = self.profiles(unavailable={'lab': {'tests': decl}})
        rc, out, rep = self.run_check([self.item('lab', 'lab.py')], '--profile', 'export', profiles=profiles)
        self.assertEqual((rc, rep['verdict'], self.status(rep)), (0, 'GREEN', {'lab': 'PASS'}), out)
        r = rep['items'][0]
        self.assertEqual((r['tests'], r['skipped'], r['unavailable']), (1, 0, {'commands': 0, 'tests': 2}), 'one test ran, none was skipped')
        self.assertEqual(rep['unavailable']['tests'], {'lab': decl})
        self.assertIn('0 command(s) and 2 test(s) UNAVAILABLE, not run', out)
        with open(r['log']) as f:
            log = f.read()
        self.assertIn('UNAVAILABLE, not run: lab.T.test_needs_lab', log)
        rc, out, rep = self.run_check([self.item('lab', 'lab.py')], profiles=profiles)
        self.assertEqual((rc, self.status(rep)), (1, {'lab': 'FAIL'}), 'the default profile runs the whole file')

    def test_an_undeclared_skip_still_fails_and_a_declared_skip_count_still_holds(self):
        profiles = self.profiles(unavailable={'lab': {'tests': {'lab.T.test_needs_lab': 'reads the sealed lab pack'}}})
        rc, out, rep = self.run_check([self.item('lab', 'lab.py')], '--profile', 'export', profiles=profiles)
        self.assertEqual((rc, self.status(rep)), (1, {'lab': 'FAIL'}), out)
        self.assertIn('1 test(s) were skipped; the manifest declares 0', out)
        rc, out, rep = self.run_check([self.item('lab', 'lab.py', declared_skips={'count': 1, 'why': 'no sealed pack here'})], '--profile', 'export', profiles=profiles)
        self.assertEqual((rc, self.status(rep)), (0, {'lab': 'PASS'}), out)

    def test_a_stale_declaration_fails_its_item(self):
        cases = {'a test the file does not have': {'tests': {'lab.T.test_gone': 'x'}},
                 'a module no command of the item runs': {'tests': {'other.T.test_a': 'x'}},
                 'a command the item does not have': {'commands': {'gone.py': 'x'}},
                 'a Go test in an item without Go': {'tests': {'internal/x:TestX': 'x'}}}
        for name, decl in cases.items():
            with self.subTest(name):
                rc, out, rep = self.run_check([self.item('lab', 'ok.py', 'lab.py')], '--profile', 'export', profiles=self.profiles(unavailable={'lab': decl}))
                self.assertEqual((rc, self.status(rep)), (1, {'lab': 'FAIL'}), out)
                self.assertIn('stale', out)

    def test_a_declared_command_is_not_run(self):
        profiles = self.profiles(unavailable={'mixed': {'commands': {'bad.py': 'compares the Git history, which an export has not'}}})
        rc, out, rep = self.run_check([self.item('mixed', 'ok.py', 'bad.py')], '--profile', 'export', profiles=profiles)
        self.assertEqual((rc, self.status(rep), rep['items'][0]['tests']), (0, {'mixed': 'PASS'}, 2), out)
        self.assertEqual(rep['unavailable']['counts'], {'items': 0, 'commands': 1, 'tests': 0})
        with open(rep['items'][0]['log']) as f:
            self.assertIn('$ bad.py   (UNAVAILABLE, not run: compares the Git history', f.read())

    def test_malformed_declarations_are_refused(self):
        items = [self.item('a', 'ok.py'), self.item('b', 'lab.py')]
        cases = {'an unknown item': {'unavailable': {'nope': {'reason': 'x'}}},
                 'no reason': {'unavailable': {'a': {'reason': ' '}}},
                 'a test without its reason': {'unavailable': {'b': {'tests': {'lab.T.test_a': ''}}}},
                 'a whole item and its tests': {'unavailable': {'b': {'reason': 'x', 'tests': {'lab.T.test_a': 'x'}}}},
                 'a test id that is neither form': {'unavailable': {'b': {'tests': {'test_a': 'x'}}}},
                 'every command of an item': {'unavailable': {'a': {'commands': {'ok.py': 'x'}}}},
                 'excluded and unavailable': {'exclude': {'a': 'x'}, 'unavailable': {'a': {'reason': 'x'}}},
                 'a replacement of another field': {'replace': {'a': {'python': 'models-venv'}}},
                 'a replacement of an unknown item': {'replace': {'nope': {'commands': [{'unittest': 'ok.py'}]}}}}
        for name, prof in cases.items():
            with self.subTest(name):
                rc, out, rep = self.run_check(items, '--profile', 'export', profiles={'vm': {}, 'export': prof})
                self.assertEqual((rc, rep), (2, None), out)

    def test_the_file_runs_as_it_runs_on_its_own_and_only_through_unittest_main(self):
        with open(os.path.join(self.repo, 'setup_main.py'), 'w') as f:      # the main block prepares what the tests need
            f.write(GUARDED.replace('if __name__ == "__main__":\n', 'if __name__ == "__main__":\n    os.environ["ODYS_T_MAIN"] = "1"\n')
                    .replace('    def test_a(self):\n        pass\n', '    def test_a(self):\n        self.assertEqual(os.environ.get("ODYS_T_MAIN"), "1")\n'))
        with open(os.path.join(self.repo, 'own_runner.py'), 'w') as f:
            f.write(GUARDED.replace('    unittest.main()\n', '    unittest.TextTestRunner().run(unittest.defaultTestLoader.loadTestsFromName("__main__"))\n'))
        lab = {'tests': {'lab.T.test_needs_lab': 'x', 'lab.T.test_skips': 'x'}}
        profiles = self.profiles(unavailable={
            'unguarded': {'tests': {'ok.T.test_b': 'x'}},
            'main-block': {'tests': {'setup_main.T.test_needs_lab': 'x', 'setup_main.T.test_skips': 'x'}},
            'own-runner': {'tests': {'own_runner.T.test_needs_lab': 'x'}}, 'lab': lab})
        items = [self.item('unguarded', 'ok.py'), self.item('main-block', 'setup_main.py'), self.item('own-runner', 'own_runner.py'), self.item('lab', 'lab.py')]
        rc, out, rep = self.run_check(items, '--profile', 'export', profiles=profiles)
        self.assertEqual(self.status(rep), {'unguarded': 'PASS', 'main-block': 'PASS', 'own-runner': 'FAIL', 'lab': 'PASS'}, out)
        self.assertEqual({i['id']: i['tests'] for i in rep['items']}, {'unguarded': 1, 'main-block': 1, 'own-runner': 0, 'lab': 1})
        with open([i for i in rep['items'] if i['id'] == 'own-runner'][0]['log']) as f:
            self.assertIn('does not run its tests through unittest.main()', f.read())

    def test_a_profile_replaces_the_commands_and_requirements_of_an_item(self):
        items = [self.item('form', 'bad.py', requires=[{'git_ref': 'origin/no-such-branch-odys'}])]
        profiles = self.profiles(replace={'form': {'commands': [{'unittest': 'ok.py'}], 'requires': []}})
        rc, out, rep = self.run_check(items, '--profile', 'export', profiles=profiles)
        self.assertEqual((rc, self.status(rep), rep['items'][0]['tests']), (0, {'form': 'PASS'}, 2), out)
        rc, out, rep = self.run_check(items, profiles=profiles)
        self.assertEqual((rc, self.status(rep)), (1, {'form': 'NOT RUN'}), 'the default profile keeps the item as it is')

    def test_a_profile_may_add_an_item_that_no_other_profile_runs(self):
        profiles = self.profiles(add=[self.item('extra', 'ok.py')], unavailable={'extra': {'tests': {'ok.T.test_b': 'x'}}})
        rc, out, rep = self.run_check([self.item('a', 'ok.py')], '--profile', 'export', profiles=profiles)
        self.assertEqual((rc, self.status(rep), [i['tests'] for i in rep['items']]), (0, {'a': 'PASS', 'extra': 'PASS'}, [2, 1]), out)
        rc, out, rep = self.run_check([self.item('a', 'ok.py')], profiles=profiles)
        self.assertEqual((rc, self.status(rep)), (0, {'a': 'PASS'}), 'another profile does not run it')
        for bad in ([self.item('a', 'ok.py')], {'extra': {}}, [{'commands': []}]):
            with self.subTest(bad=bad):
                rc, out, rep = self.run_check([self.item('a', 'ok.py')], '--profile', 'export', profiles=self.profiles(add=bad))
                self.assertEqual((rc, rep), (2, None), out)

    def test_tests_no_item_runs_are_recorded_listed_and_never_passed(self):
        nr = {'legacy/test_old.py::T.test_x': 'needs the private V1 records', 'legacy/test_suite.py (whole suite)': 'a staged script suite',
              'cmd/server::TestReal': 'reads sealed records'}
        profiles = self.profiles(unavailable_not_run=nr)
        rc, out, rep = self.run_check([self.item('a', 'ok.py')], '--profile', 'export', profiles=profiles)
        self.assertEqual((rc, self.status(rep), rep['unavailable']['not_run'], rep['unavailable']['counts']['not_run']),
                         (0, {'a': 'PASS'}, nr, 3), out)
        self.assertIn('and 3 declared that no item runs', out)
        p = subprocess.run([sys.executable, '-I', '-B', RUNNER, '--repo', self.repo, '--manifest', os.path.join(self.d, 'manifest.json'),
                            '--profile', 'export', '--list'], capture_output=True, text=True, env=self.env)
        self.assertIn('3 test(s) or suite(s) declared UNAVAILABLE in export, not run by any item:', p.stdout)
        self.assertIn('  cmd/server::TestReal   [reads sealed records]', p.stdout)
        for bad in ({'ok.py::T.test_a': 'run by item a'}, {'x/test_y.py::T.test_z': ''}, {'no-separator': 'x'},
                    {'cmd/server::TestReal': 'x', 'srv/internal/z::TestZ': 'covered by ./...'}):
            with self.subTest(bad=bad):
                items = [self.item('a', 'ok.py'), self.item('g', {'go_test': ['./...'], 'cwd': 'srv'})]
                rc, out, rep = self.run_check(items, '--profile', 'export', profiles=self.profiles(unavailable_not_run=bad))
                self.assertEqual((rc, rep), (2, None), out)

    def go_item(self, decl):
        tools = os.path.join(self.d, 'fake-go')
        os.makedirs(tools, exist_ok=True)
        with open(os.path.join(tools, 'go'), 'w') as f:
            f.write('#!%s\n%s' % (sys.executable, FAKE_GO))
        os.chmod(os.path.join(tools, 'go'), 0o755)
        log = os.path.join(self.d, 'go-argv.jsonl')
        if os.path.exists(log):
            os.remove(log)
        item = self.item('mc', {'go_test': ['./a', './b']}, path_add=tools, env={'FAKE_GO_LOG': log})
        rc, out, rep = self.run_check([item], '--profile', 'export', profiles=self.profiles(unavailable={'mc': {'tests': decl}}))
        with open(log) as f:
            return rc, out, rep, [json.loads(line) for line in f]

    def test_declared_go_tests_are_skipped_by_an_exact_pattern_and_never_more(self):
        rc, out, rep, argvs = self.go_item({'a:TestLab': 'needs the sealed lab pack', 'b:TestLab': 'needs the sealed lab pack'})
        self.assertEqual((rc, self.status(rep), rep['items'][0]['tests'], rep['items'][0]['skipped']), (0, {'mc': 'PASS'}, 2, 0), out)
        self.assertEqual(argvs[-1], ['test', '-count=1', '-json', '-p=%d' % (os.cpu_count() or 1), '-skip', '^(TestLab)$', './a', './b'])
        self.assertIn('-list', argvs[0])
        rc, out, rep, argvs = self.go_item({'a:TestLab': 'needs the sealed lab pack'})
        self.assertEqual((rc, self.status(rep)), (1, {'mc': 'FAIL'}), 'the same name in package b would be removed too')
        self.assertIn('would also remove the undeclared ex/mod/b:TestLab', out)
        self.assertEqual(len(argvs), 1, 'nothing ran after the listing')
        rc, out, rep, argvs = self.go_item({'a:TestLab': 'x', 'b:TestLab': 'x', 'a:TestGone': 'x'})
        self.assertEqual((rc, self.status(rep)), (1, {'mc': 'FAIL'}), out)
        self.assertIn('match no Go test of the item (stale): a:TestGone', out)


# a stand-in `go` for the toolchain pin: `go env GOVERSION` answers the pinned toolchain only when FAKE_GO_CACHED holds it
# (as Go does offline: GOPROXY=off, the toolchain module cached or not); `go test` logs the GOTOOLCHAIN it ran under
FAKE_GO_TOOLCHAIN = r"""import json, os, sys
a, tc = sys.argv[1:], os.environ.get('GOTOOLCHAIN', '')
open(os.environ['FAKE_GO_LOG'], 'a').write(json.dumps({'argv': a, 'GOTOOLCHAIN': tc, 'GOPROXY': os.environ.get('GOPROXY')}) + '\n')
if a == ['env', 'GOVERSION']:
    if tc not in os.environ.get('FAKE_GO_CACHED', '').split():
        print('go: downloading %s (linux/amd64)\ngo: download %s: module lookup disabled by GOPROXY=off' % (tc, tc), file=sys.stderr)
        sys.exit(1)
    print(tc)
    sys.exit(0)
print(json.dumps({'Action': 'pass', 'Package': 'ex/mod/a', 'Test': 'TestA'}))
print(json.dumps({'Action': 'output', 'Package': 'ex/mod/a', 'Output': 'ok  \tex/mod/a\t0.01s\n'}))
"""


class GoToolchain(unittest.TestCase):
    """The manifest pins the Go toolchain of its Go tests (go_toolchain): every command runs with GOTOOLCHAIN set to it,
    whatever the caller's environment says, and an item whose toolchain is not usable offline is NOT RUN, never FAIL or
    PASS under another Go. (Under go1.22 the arena's stepped test clock never advances: its tests time out.)"""
    tearDown, run_check, status, item = Runner.tearDown, Runner.run_check, Runner.status, Runner.item

    def setUp(self):
        Runner.setUp(self)
        tools = os.path.join(self.d, 'fake-go')
        os.makedirs(tools)
        with open(os.path.join(tools, 'go'), 'w') as f:
            f.write('#!%s\n%s' % (sys.executable, FAKE_GO_TOOLCHAIN))
        os.chmod(os.path.join(tools, 'go'), 0o755)
        self.log = os.path.join(self.d, 'go-calls.jsonl')
        self.go = self.item('g', {'go_test': ['./a']}, path_add=tools, env={'FAKE_GO_LOG': self.log})

    def calls(self):
        with open(self.log) as f:
            return [json.loads(line) for line in f]

    def test_every_go_command_runs_under_the_pinned_toolchain_whatever_the_caller_set(self):
        env = dict(self.env, GOTOOLCHAIN='local', FAKE_GO_CACHED='go1.24.0')
        rc, out, rep = self.run_check([self.go], env=env, top={'go_toolchain': 'go1.24.0'})
        self.assertEqual((rc, self.status(rep), rep['go_toolchain']), (0, {'g': 'PASS'}, 'go1.24.0'), out)
        calls = self.calls()
        self.assertEqual([c['argv'][:2] for c in calls], [['env', 'GOVERSION'], ['test', '-count=1']], 'probed once, then tested')
        self.assertEqual({(c['GOTOOLCHAIN'], c['GOPROXY']) for c in calls}, {('go1.24.0', 'off')})

    def test_a_pinned_toolchain_missing_from_the_module_cache_is_not_run(self):
        env = dict(self.env, FAKE_GO_CACHED='go1.22.12')
        rc, out, rep = self.run_check([self.go, self.item('a', 'ok.py')], env=env, top={'go_toolchain': 'go1.24.0'})
        self.assertEqual((rc, self.status(rep)), (1, {'g': 'NOT RUN', 'a': 'PASS'}), out)
        why = rep['items'][0]['reason'] if rep['items'][0]['id'] == 'g' else rep['items'][1]['reason']
        self.assertIn('go1.24.0', why)
        self.assertIn('odys setup', why)
        self.assertEqual([c['argv'] for c in self.calls()], [['env', 'GOVERSION']], 'no go test ran under another toolchain')

    def test_without_a_pin_the_environment_is_left_as_it_is(self):
        env = dict(self.env, GOTOOLCHAIN='local')
        rc, out, rep = self.run_check([self.go], env=env)
        self.assertEqual((rc, self.status(rep)), (0, {'g': 'PASS'}), out)
        self.assertEqual([(c['argv'][0], c['GOTOOLCHAIN']) for c in self.calls()], [('test', 'local')])
        self.assertIsNone(rep['go_toolchain'])

    def test_a_malformed_pin_or_an_item_overriding_it_is_refused(self):
        for top, items in (({'go_toolchain': 'go1.24'}, [self.go]), ({'go_toolchain': 'local'}, [self.go]),
                           ({'go_toolchain': 'go1.24.0+auto'}, [self.go]),
                           ({'go_toolchain': 'go1.24.0'}, [dict(self.go, env={'GOTOOLCHAIN': 'local', 'FAKE_GO_LOG': self.log})])):
            with self.subTest(top=top, items=items):
                rc, out, rep = self.run_check(items, top=top)
                self.assertEqual((rc, rep), (2, None), out)
                self.assertIn('go_toolchain', out)


class RealManifestGoPin(unittest.TestCase):
    """One pin of the Go test toolchain: tools/check/manifest.json. The acceptance manifest (acceptance.json), `odys setup`
    (which fetches it into the Go module cache) and the CI workflow (which takes GOTOOLCHAIN from it) use the same value."""

    def test_the_pin_is_a_go_1_24_release_and_every_user_reads_the_same_one(self):
        with open(os.path.join(HERE, 'manifest.json')) as f:
            pin = json.load(f)['go_toolchain']
        self.assertRegex(pin, r'^go1\.24\.\d+$')
        with open(os.path.join(HERE, 'acceptance.json')) as f:
            self.assertEqual(json.load(f).get('go_toolchain'), pin)
        sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), 'apps', 'odys-cli'))
        try:
            import odys_setup
        finally:
            sys.path.pop(0)
        self.assertEqual(odys_setup.go_test_toolchain(), pin)
        with open(os.path.join(os.path.dirname(os.path.dirname(HERE)), '.github', 'workflows', 'odys-check.yml')) as f:
            wf = f.read()
        self.assertNotRegex(wf, r'GOTOOLCHAIN: *go1', 'CI takes the pin from the manifest, it does not repeat it')
        self.assertIn("json.load(open('tools/check/manifest.json'))['go_toolchain']", wf)


class ExcludingWrapper(unittest.TestCase):
    def test_exact_ids_are_removed_and_an_unknown_id_refuses_before_any_test_runs(self):
        d = tempfile.mkdtemp(prefix='odys-excl-')
        self.addCleanup(shutil.rmtree, d)
        path = os.path.join(d, 'lab.py')
        with open(path, 'w') as f:
            f.write(GUARDED.replace('pass\n', 'open(%r, "a").write("ran\\n")\n' % os.path.join(d, 'ran.txt'), 1))
        wrap = [sys.executable, '-I', '-B', os.path.join(HERE, 'unittest_excluding.py')]
        p = subprocess.run(wrap + ['--exclude', 'lab.T.test_needs_lab', '--exclude', 'lab.T.test_skips', path], capture_output=True, text=True)
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
        self.assertIn('Ran 1 test in', p.stderr)
        p = subprocess.run(wrap + ['--exclude', 'lab.T.test_needs_lab', '--exclude', 'lab.T.test_gone', path], capture_output=True, text=True)
        self.assertEqual((p.returncode, p.stdout.count('UNAVAILABLE DECLARATION MATCHES NO TEST: ')), (2, 1), p.stdout + p.stderr)
        self.assertIn('lab.T.test_gone', p.stdout)
        with open(os.path.join(d, 'ran.txt')) as f:
            self.assertEqual(f.read(), 'ran\n', 'the refused run ran no test')
        p = subprocess.run(wrap + [path], capture_output=True, text=True)
        self.assertEqual(p.returncode, 1, 'with nothing removed the failing test runs and fails')
        every = [x for t in ('test_a', 'test_needs_lab', 'test_skips') for x in ('--exclude', 'lab.T.' + t)]
        p = subprocess.run(wrap + every + [path], capture_output=True, text=True)
        self.assertEqual(p.returncode, 2, p.stdout + p.stderr)
        self.assertIn('declare its command UNAVAILABLE instead', p.stdout)


class ExportProfile(unittest.TestCase):
    """The export profile of the real manifest, read statically: the other profiles declare nothing of it."""

    def setUp(self):
        with open(os.path.join(HERE, 'manifest.json')) as f:
            self.man = json.load(f)

    def test_only_the_export_profile_declares_unavailable_work_or_replaces_an_item(self):
        for name, prof in self.man['profiles'].items():
            if name != 'export':
                self.assertFalse({'unavailable', 'replace', 'add', 'unavailable_not_run'} & set(prof), name)
        sys.path.insert(0, HERE)
        try:
            import fast_check
        finally:
            sys.path.remove(HERE)
        exp = self.man['profiles']['export']
        items = self.man['items'] + exp.get('add', [])
        self.assertIsNone(fast_check.declaration_problem(items, 'export', exp.get('unavailable', {}), exp.get('replace', {}), exp.get('exclude', {})))
        replaced = [dict(i, **exp.get('replace', {}).get(i['id'], {})) for i in items]
        self.assertIsNone(fast_check.not_run_problem(replaced, 'export', exp.get('unavailable_not_run', {})))

    def test_every_declared_test_names_a_unittest_command_of_its_item(self):
        exp = self.man['profiles']['export']
        items = {i['id']: dict(i, **exp.get('replace', {}).get(i['id'], {})) for i in self.man['items'] + exp.get('add', [])}
        for iid, d in exp['unavailable'].items():
            mods = {os.path.splitext(os.path.basename(c['unittest']))[0] for c in items[iid]['commands'] if 'unittest' in c}
            for t in d.get('tests', {}):
                if ':' not in t:
                    self.assertIn(t.split('.')[0], mods, '%s: %s' % (iid, t))

if __name__ == '__main__':
    unittest.main(verbosity=1)
