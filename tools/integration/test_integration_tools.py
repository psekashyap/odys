"""Tests of tools/integration (pin_census.py, merge_audit.py, integrate.sh) on THROWAWAY repositories only. No ODYS or
Factory repository, store or cluster is read.

    python3 -I -B tools/integration/test_integration_tools.py

integrate.sh exit classes under test: 0 the mode fully succeeded, 4 INCOMPLETE (never a success), 2 REFUSED.
The class Hardening and most of Drift reproduce the review findings of 2026-11-21 on these gates (a listing parsed twice,
relative paths, pins hidden as "inherited" or by a copy of the old bytes, unchecked acceptances, rules that decide nothing,
a commit nothing bound to the verified tree): each test failed on the tools as they were before its fix.
"""
import hashlib
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import merge_audit as ma  # noqa: E402
import pin_census as pc  # noqa: E402

REV = 'a' * 40
EVAL = 'X = 1\n'
EVAL_SHA = hashlib.sha256(EVAL.encode()).hexdigest()
CONTROL = "v = 'base'\n"
CONTROL_SHA = hashlib.sha256(CONTROL.encode()).hexdigest()
FROZEN_SRC = '''import hashlib, os
FROZEN = {'evalmod.py': '%s'}
for _n, _h in FROZEN.items():
    with open(os.path.join(os.path.dirname(os.path.abspath(__file__)), _n), 'rb') as _f:
        if hashlib.sha256(_f.read()).hexdigest() != _h:
            raise SystemExit('REFUSED: %%s is not the frozen module' %% _n)
''' % EVAL_SHA
CATALOG_SRC = '''import os
def validate(revision, path=None):
    p = os.path.join(os.path.dirname(os.path.abspath(__file__)), 'catalog', 'CATALOG-%s.json' % revision[:8])
    return [] if os.path.isfile(p) else ['catalog file unreadable: %s' % p]
'''
BASE = {
    'README.md': 'base\n',
    'shared.txt': 'one\ntwo\nthree\n',
    'arena/a.go': 'package a // base\n',
    'arena/b.go': 'package b // base\n',
    'contracts/c.json': '{}\n',
    'ops/factory/v2/__init__.py': '',
    'ops/factory/v2/evalmod.py': EVAL,
    'ops/factory/v2/catalog.py': CATALOG_SRC,
    'ops/factory/v2/catalog/CATALOG-%s.json' % REV[:8]: '{"fixture": "SYNTHETIC"}\n',
    'ops/factory/v2/control.py': CONTROL,
    'docs/handover.md': 'control.py was %s at handover\n' % CONTROL_SHA,
}
HANDOVER = 'docs/handover.md ops/factory/v2/control.py'
ENV = dict(os.environ, GIT_AUTHOR_NAME='fixture', GIT_AUTHOR_EMAIL='fixture@example.invalid', GIT_COMMITTER_NAME='fixture',
           GIT_COMMITTER_EMAIL='fixture@example.invalid', GIT_CONFIG_GLOBAL='/dev/null', GIT_CONFIG_NOSYSTEM='1')


def git(repo, *args):
    return subprocess.run(['git', '-C', repo] + list(args), capture_output=True, text=True, check=True, env=ENV).stdout.strip()


def put(repo, files, remove=(), executable=()):
    for rel, text in files.items():
        p = os.path.join(repo, rel)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        with open(p, 'w') as f:
            f.write(text)
        if rel in executable:
            os.chmod(p, 0o755)
    for rel in remove:
        os.remove(os.path.join(repo, rel))
    git(repo, 'add', '-A')
    git(repo, 'commit', '-q', '-m', 'fixture commit')
    return git(repo, 'rev-parse', 'HEAD')


def state(repo):
    """Everything integrate.sh could change in a source repository if it wrote to it."""
    return (git(repo, 'for-each-ref'), git(repo, 'worktree', 'list'), git(repo, 'rev-parse', 'HEAD'), git(repo, 'status', '--porcelain'),
            sorted(os.listdir(os.path.join(repo, '.git'))), git(repo, 'config', '--list', '--local'))


class Repos(unittest.TestCase):
    """Two clones of one origin that diverged without touching the same path: the simplest related histories."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='odys-integ-')
        self.home = os.path.join(self.d, 'home')
        os.makedirs(self.home)
        origin = os.path.join(self.d, 'origin')
        os.makedirs(origin)
        git(origin, 'init', '-q', '-b', 'main')
        self.base = put(origin, BASE)
        self.o, self.f = os.path.join(self.d, 'odys-src'), os.path.join(self.d, 'factory-src')
        for r in (self.o, self.f):
            subprocess.run(['git', 'clone', '-q', origin, r], check=True, env=ENV, capture_output=True)
            git(r, 'config', 'user.name', 'fixture')
            git(r, 'config', 'user.email', 'fixture@example.invalid')
        self.otip = put(self.o, {'apps/odys-brain/brain.py': 'MODE = "OBSERVE"\n', 'README.md': 'base\nodys\n',
                                 'apps/odys-demo/seq2_2_pins.sha256': '%s  ops/factory/v2/evalmod.py\n' % EVAL_SHA,
                                 'ops/factory/v2/decision_eval_seq2.py': FROZEN_SRC})
        self.ftip = put(self.f, {'arena/a.go': 'package a // release\n', 'ops/factory/v2/operator/x.sh': '#!/bin/sh\n',
                                 'ops/factory/v2/control.py': "v = 'factory'\n"})
        self.rules, self.merged = os.path.join(self.d, 'ownership.rules'), os.path.join(self.d, 'content-merged.txt')
        self.accepted, self.enforcing = os.path.join(self.d, 'accepted-drift.txt'), os.path.join(self.d, 'accepted-enforcing.txt')
        self.write_accepted()
        self.write_enforcing()
        self.write_rules('force factory arena/')
        self.write_merged()
        self.work = os.path.join(self.d, 'work')
        self.before = (state(self.o), state(self.f))

    def tearDown(self):
        self.assertEqual((state(self.o), state(self.f)), self.before, 'a source repository was written to')
        shutil.rmtree(self.d)

    def write_rules(self, *lines):
        with open(self.rules, 'w') as f:
            f.write('# fixture rules\n' + ''.join(x + '\n' for x in lines))

    def write_accepted(self, *pairs, handover=True):
        """The documents list. The base document docs/handover.md quotes control.py, which only the Factory side changed:
        that pin is live at the ODYS tip and broken in every result, so every test but its own accepts it."""
        with open(self.accepted, 'w') as f:
            f.write('# reviewed documents\n' + ''.join(p + '\n' for p in ((HANDOVER,) if handover else ()) + pairs))

    def write_enforcing(self, *lines):
        with open(self.enforcing, 'w') as f:
            f.write('# enforcing holders: <holder> <target> <reason>\n' + ''.join(x + '\n' for x in lines))

    def write_merged(self, *paths):
        with open(self.merged, 'w', encoding='utf-8', newline='') as f:
            f.write(''.join(p + '\n' for p in paths))

    def run_mode(self, mode, *args, cwd=None, **kw):
        env = dict(ENV, HOME=self.home, ODYS_SRC=self.o, FACTORY_SRC=self.f, ODYS_TIP=self.otip, FACTORY_TIP=self.ftip,
                   EXPECTED_BASE=self.base, RELEASE_REV=REV, OWNERSHIP=self.rules, CONTENT_MERGED=self.merged, ACCEPTED_DRIFT=self.accepted,
                   ACCEPTED_ENFORCING=self.enforcing, ODYS_DISK_RESERVE_GIB='1', ODYS_CAMPAIGN_ENDED='I-CONFIRM-THE-LIVE-CAMPAIGN-HAS-ENDED',
                   HOLD_FILES=os.path.join(self.d, 'no-such-hold'))
        env.update(kw)
        env = {k: v for k, v in env.items() if v is not None}
        p = subprocess.run(['bash', os.path.join(HERE, 'integrate.sh'), kw.get('WORK', self.work), mode] + list(args),
                           capture_output=True, text=True, env=env, cwd=cwd)
        return p.returncode, p.stdout + p.stderr

    def expect(self, mode, code, text=None, *args, **kw):
        rc, out = self.run_mode(mode, *args, **kw)
        self.assertEqual(rc, code, '%s exited %d, expected %d:\n%s' % (mode, rc, code, out))
        if text:
            self.assertIn(text, out)
        return out

    def report(self, name):
        with open(os.path.join(self.work, 'reports', name)) as f:
            return f.read()

    def staged(self, rel):
        return git(os.path.join(self.work, 'merge'), 'show', ':' + rel)

    def conflict(self):
        """Both sides rewrite the same line of shared.txt."""
        self.otip = put(self.o, {'shared.txt': 'one\nODYS\nthree\n'})
        self.ftip = put(self.f, {'shared.txt': 'one\nFACTORY\nthree\n'})
        self.before = (state(self.o), state(self.f))


class Integrate(Repos):
    def test_clean_histories_pass_check_merge_and_verify(self):
        self.expect('check', 0, 'CHECK PASSED')
        self.assertFalse(os.path.exists(os.path.join(self.work, 'merge')), 'check must not create a merge')
        self.expect('merge', 0, 'NOTHING TO RESOLVE')
        m = os.path.join(self.work, 'merge')
        self.assertEqual(git(m, 'rev-parse', 'HEAD'), self.otip, 'the merge is never committed by the script')
        self.assertEqual(git(m, 'rev-parse', 'MERGE_HEAD'), self.ftip)
        out = self.expect('verify', 0, 'VERIFIED tree')
        self.assertIn(self.report('verified-tree.txt').strip(), out)
        self.assertEqual(self.report('planned-tree.txt').strip(), self.report('verified-tree.txt').strip())
        self.assertEqual(self.staged('arena/a.go'), 'package a // release')
        self.assertEqual(self.staged('apps/odys-brain/brain.py'), 'MODE = "OBSERVE"')
        repo = os.path.join(self.work, 'repo')
        self.assertEqual(git(repo, 'rev-parse', 'preserve/odys-campaign-freeze-%s^{commit}' % self.otip[:8]), self.otip)
        self.assertEqual(git(repo, 'rev-parse', 'preserve/factory-control-plane-%s^{commit}' % self.ftip[:8]), self.ftip)
        self.expect('merge', 2, 'already staged')

    def test_unrelated_histories_are_refused(self):
        shutil.rmtree(self.f)
        os.makedirs(self.f)
        git(self.f, 'init', '-q', '-b', 'main')
        git(self.f, 'config', 'user.name', 'fixture')
        git(self.f, 'config', 'user.email', 'fixture@example.invalid')
        self.ftip = put(self.f, {'unrelated.txt': 'x\n'})
        self.before = (state(self.o), state(self.f))
        self.expect('check', 2, 'no merge base')
        self.assertFalse(os.path.exists(os.path.join(self.work, 'merge')))

    def test_an_unexpected_merge_base_is_refused_and_named(self):
        out = self.expect('check', 2, 'merge base is %s' % self.base, EXPECTED_BASE='0' * 40)
        self.assertIn('EXPECTED_BASE=%s' % self.base, out)

    def test_both_sides_changed_without_a_rule_is_refused(self):
        self.conflict()
        out = self.expect('check', 2, 'NO ownership rule')
        self.assertIn('shared.txt', out)
        self.assertEqual(self.report('conflicts.txt'), 'shared.txt\n')
        self.expect('merge', 2, 'NO ownership rule')
        self.assertFalse(os.path.exists(os.path.join(self.work, 'merge')), 'nothing may be staged while the plan is refused')

    def test_a_ruled_conflict_is_planned_then_resolved_by_rule(self):
        self.conflict()
        self.write_rules('force factory arena/', 'prefer odys shared.txt')
        self.expect('check', 0, 'CHECK PASSED')
        plan = json.loads(self.report('ownership-plan.json'))
        self.assertEqual(plan['both_changed'], [{'path': 'shared.txt', 'rule': 'prefer', 'takes': 'odys'}])
        self.assertEqual(plan['dropped_changes'], [{'path': 'shared.txt', 'takes': 'odys', 'drops': 'factory', 'rule': 'prefer', 'both_changed': True}])
        self.expect('merge', 4, 'NOT resolved')
        self.expect('verify', 2, 'unmerged paths remain')
        self.expect('resolve', 0, 'RESOLVED BY RULE')
        self.expect('verify', 0, 'VERIFIED tree')
        self.assertEqual(self.staged('shared.txt'), 'one\nODYS\nthree')
        self.assertEqual(self.report('planned-tree.txt'), self.report('verified-tree.txt'))

    def test_a_merge_by_content_is_never_a_success_until_resolved_and_marker_free(self):
        self.conflict()
        self.write_merged('shared.txt')
        self.expect('check', 4, 'merge by content')
        self.expect('merge', 4, 'NOT resolved')
        out = self.expect('resolve', 4, 'still unresolved')
        self.assertIn('shared.txt', out)
        self.expect('verify', 2, 'unmerged paths remain')
        m = os.path.join(self.work, 'merge')
        git(m, 'add', 'shared.txt')                               # staged exactly as git left it: with its conflict markers
        self.expect('verify', 2, 'conflict markers remain')
        with open(os.path.join(m, 'shared.txt'), 'w') as f:
            f.write('one\nODYS and FACTORY\nthree\n')
        self.expect('verify', 2, 'working tree differs from the index')
        git(m, 'add', 'shared.txt')
        self.expect('verify', 0, 'VERIFIED tree')
        audit = json.loads(self.report('verify-ownership-audit.json'))
        self.assertEqual(audit['content_merged'], [{'path': 'shared.txt', 'result': 'merged by content'}])

    def test_pin_drift_is_refused_until_a_rule_restores_the_pinned_bytes(self):
        self.ftip = put(self.f, {'ops/factory/v2/evalmod.py': 'X = 2\n'})     # a clean textual merge would take it
        self.before = (state(self.o), state(self.f))
        self.expect('check', 2, 'PIN DRIFT')
        drift = json.loads(self.report('pin-drift.json'))['introduced']
        self.assertEqual(sorted((d['holder'], d['targets']) for d in drift),
                         [('apps/odys-demo/seq2_2_pins.sha256', ['ops/factory/v2/evalmod.py']),
                          ('ops/factory/v2/decision_eval_seq2.py', ['ops/factory/v2/evalmod.py'])])
        self.write_rules('force factory arena/', 'force odys ops/factory/v2/evalmod.py')
        self.expect('check', 0, 'CHECK PASSED')
        self.expect('merge', 4, 'NOT resolved')                    # git staged the Factory bytes: the plan is not applied yet
        out = self.expect('verify', 2, 'ownership audit failed')
        self.assertIn('pin drift', out)
        self.expect('resolve', 0, 'RESOLVED BY RULE')
        self.expect('verify', 0, 'VERIFIED tree')
        self.assertEqual(self.staged('ops/factory/v2/evalmod.py'), 'X = 1')

    def test_arena_must_be_the_factory_tree(self):
        self.otip = put(self.o, {'arena/b.go': 'package b // odys candidate\n', 'arena/odys_only.go': 'package x\n'})
        self.before = (state(self.o), state(self.f))
        self.write_rules('force odys contracts/')                  # some rule, none for arena/ (a file without any rule is refused)
        self.expect('check', 2, "planned arena/ is not the Factory tip's tree")
        self.write_rules('force factory arena/')
        self.expect('check', 0, 'CHECK PASSED')
        plan = json.loads(self.report('ownership-plan.json'))
        self.assertEqual(sorted(d['path'] for d in plan['dropped_changes']), ['arena/b.go', 'arena/odys_only.go'])
        self.expect('merge', 4, 'NOT resolved')
        self.expect('resolve', 0, 'RESOLVED BY RULE')
        self.expect('verify', 0, 'VERIFIED tree')
        m = os.path.join(self.work, 'merge')
        self.assertEqual(git(m, 'ls-files', 'arena'), 'arena/a.go\narena/b.go')
        self.assertEqual(self.staged('arena/b.go'), 'package b // base')

    def test_a_hand_edit_outside_the_rules_fails_the_audit(self):
        self.expect('check', 0)
        self.expect('merge', 0)
        m = os.path.join(self.work, 'merge')
        with open(os.path.join(m, 'ops/factory/v2/control.py'), 'w') as f:
            f.write("v = 'edited during the merge'\n")
        git(m, 'add', '-A')
        out = self.expect('verify', 2, 'ownership audit failed')
        self.assertIn('NOT verified', out)
        audit = json.loads(self.report('verify-ownership-audit.json'))
        self.assertEqual([v['path'] for v in audit['violations']], ['ops/factory/v2/control.py'])

    def test_a_failing_catalog_or_pin_file_fails_check(self):
        self.ftip = put(self.f, {}, remove=['ops/factory/v2/catalog/CATALOG-%s.json' % REV[:8]])
        self.before = (state(self.o), state(self.f))
        self.expect('check', 2, 'catalog check failed')

    def test_preconditions_refuse_before_anything_is_created(self):
        hold = os.path.join(self.d, 'HOLD')
        open(hold, 'w').close()
        cases = {'no operator statement': (dict(ODYS_CAMPAIGN_ENDED=None), "operator's own statement"),
                 'a wrong statement': (dict(ODYS_CAMPAIGN_ENDED='yes'), "operator's own statement"),
                 'a hold file': (dict(HOLD_FILES='%s:%s' % (os.path.join(self.d, 'absent'), hold)), 'hold file is present'),
                 'not enough disk': (dict(ODYS_DISK_RESERVE_GIB='100000000'), 'not enough disk'),
                 'inside a source repository': (dict(WORK=os.path.join(self.o, 'work')), 'lies inside'),
                 'an unknown mode': (dict(), 'mode must be')}
        for name, (kw, text) in cases.items():
            with self.subTest(name):
                rc, out = self.run_mode('frobnicate' if name == 'an unknown mode' else 'check', **kw)
                self.assertEqual(rc, 2, out)
                self.assertIn(text, out)
                self.assertFalse(os.path.exists(self.work))
                self.assertFalse(os.path.exists(os.path.join(self.o, 'work')))
        self.expect('merge', 2, 'run check first')
        self.expect('verify', 2, 'run check first')

    def test_a_running_campaign_process_refuses(self):
        # a harmless sleeper whose command line carries the marker the script looks for (bash -c would exec it away)
        p = subprocess.Popen([sys.executable, '-I', '-c', 'import time; time.sleep(60)', 'fixture-not-a-campaign/live_campaign.py'])
        try:
            self.expect('check', 2, 'campaign, launch or post-seal process is running')
        finally:
            p.kill()
            p.wait()
        self.assertFalse(os.path.exists(self.work))

    def test_a_ram_backed_work_directory_is_refused(self):
        fs = subprocess.run(['df', '-PT', '/dev/shm'], capture_output=True, text=True).stdout.splitlines()
        if len(fs) < 2 or fs[1].split()[1] != 'tmpfs' or not os.access('/dev/shm', os.W_OK):
            self.skipTest('/dev/shm is not a writable tmpfs here')
        d = tempfile.mkdtemp(prefix='odys-integ-', dir='/dev/shm')
        try:
            self.expect('check', 2, 'RAM-backed', WORK=os.path.join(d, 'work'))
            self.assertEqual(os.listdir(d), [])
        finally:
            shutil.rmtree(d)

    def test_a_tip_reachable_from_no_branch_is_fetched_by_id(self):
        self.otip = put(self.o, {'apps/odys-brain/frozen.py': 'F = 1\n'})
        git(self.o, 'reset', '-q', '--hard', 'HEAD~1')             # the tip is now reachable from the reflog only
        self.before = (state(self.o), state(self.f))
        self.expect('check', 0, 'CHECK PASSED')
        self.assertEqual(git(os.path.join(self.work, 'repo'), 'cat-file', '-t', self.otip), 'commit')

    def test_bundle_is_explicit_and_the_clone_cannot_push(self):
        self.expect('check', 0)
        self.assertFalse(os.path.exists(os.path.join(self.work, 'all-refs.bundle')), 'no bundle unless asked for')
        self.expect('bundle', 0, 'BUNDLE WRITTEN AND VERIFIED')
        self.expect('bundle', 2, 'exists')
        repo = os.path.join(self.work, 'repo')
        for target in ('odys-src', self.o):                        # the disabled push URL, then the pre-push hook
            p = subprocess.run(['git', '-C', repo, 'push', target, '%s:refs/heads/pushed-by-test' % self.ftip], capture_output=True, text=True, env=ENV)
            self.assertNotEqual(p.returncode, 0, p.stdout + p.stderr)

    def test_an_interrupted_clone_is_not_mistaken_for_a_finished_one(self):
        os.makedirs(os.path.join(self.work, 'repo'))
        self.expect('check', 2, 'was not completed by this script')


class Hardening(Repos):
    """Review findings of 2026-11-21 on the gates themselves, each reproduced on the fixture before its fix."""

    def staged_with_markers(self, **kw):
        """check, merge, then stage shared.txt exactly as git left it: ([check rc, merge rc], verify rc, verify output)."""
        rcs = [self.run_mode('check', **kw)[0], self.run_mode('merge', **kw)[0]]
        git(os.path.join(self.work, 'merge'), 'add', 'shared.txt')
        rc, out = self.run_mode('verify', **kw)
        return rcs, rc, out

    def test_a_listing_line_with_a_trailing_blank_or_cr_names_the_same_path_in_every_check(self):
        self.conflict()
        for n, line in enumerate(('shared.txt ', 'shared.txt\r')):
            with self.subTest(line=line):
                self.work = os.path.join(self.d, 'work%d' % n)
                self.write_merged(line)
                rcs, rc, out = self.staged_with_markers()
                self.assertEqual((rcs, rc), ([4, 4], 2), out)
                self.assertIn('conflict markers remain', out)

    def test_relative_list_paths_name_the_same_files_in_every_mode(self):
        self.conflict()
        self.write_merged('shared.txt')
        rcs, rc, out = self.staged_with_markers(cwd=self.d, CONTENT_MERGED='content-merged.txt', OWNERSHIP='ownership.rules',
                                                ACCEPTED_DRIFT='accepted-drift.txt', ACCEPTED_ENFORCING='accepted-enforcing.txt')
        self.assertEqual((rcs, rc), ([4, 4], 2), out)
        self.assertIn('conflict markers remain', out)

    def test_a_listed_path_that_no_tree_holds_is_refused(self):
        self.conflict()
        self.write_merged('shared.txt', 'no/such/path.txt')
        self.expect('check', 2, 'no/such/path.txt')
        self.assertFalse(os.path.exists(os.path.join(self.work, 'merge')))

    def test_a_content_merge_listing_never_beats_a_force_rule_or_covers_a_one_sided_change(self):
        self.write_rules('force factory arena/', 'force odys README.md')
        self.write_merged('README.md')                              # README.md: forced, and changed on the ODYS side only
        self.expect('check', 2, 'both forced')
        self.write_rules('force factory arena/')
        self.expect('check', 2, 'not changed on both sides')
        self.write_rules('force factory arena/', 'force odys README.md')
        self.write_merged()
        self.expect('check', 0, 'CHECK PASSED')
        self.expect('merge', 0)
        self.write_merged('README.md')                              # listed only after the check: the audit must refuse it too
        m = os.path.join(self.work, 'merge')
        with open(os.path.join(m, 'README.md'), 'w') as f:
            f.write('any bytes at all\n')
        git(m, 'add', 'README.md')
        self.expect('verify', 2, 'both forced')

    def test_a_content_merged_path_that_is_absent_from_the_result_is_a_violation(self):
        self.conflict()
        self.write_merged('shared.txt')
        self.expect('check', 4)
        self.expect('merge', 4)
        git(os.path.join(self.work, 'merge'), 'rm', '-q', '-f', 'shared.txt')
        self.expect('verify', 2, 'ownership audit failed')
        audit = json.loads(self.report('verify-ownership-audit.json'))
        self.assertEqual([v['path'] for v in audit['violations']], ['shared.txt'])

    def test_an_empty_rules_file_and_a_rule_that_matches_no_path_are_refused(self):
        open(self.rules, 'w').close()
        self.expect('check', 2, 'holds no rule')
        self.write_rules('force factory arena/', 'force factory contract/')       # a typo for contracts/
        self.expect('check', 2, 'matches no path')
        self.assertFalse(os.path.exists(os.path.join(self.work, 'merge')))

    def test_a_conflicted_path_with_a_non_ascii_name_is_matched_with_its_listing(self):
        name = 'docs/caf\u00e9 notes.txt'                           # git quotes such a name unless asked for -z
        self.otip = put(self.o, {name: 'odys\n'})
        self.ftip = put(self.f, {name: 'factory\n'})
        self.before = (state(self.o), state(self.f))
        self.write_merged(name)
        self.expect('check', 4, 'merge by content')
        self.assertEqual(json.loads(self.report('ownership-plan.json'))['manual_conflicts'], [name])
        self.expect('merge', 4, 'NOT resolved')
        self.expect('resolve', 4, 'still unresolved')
        m = os.path.join(self.work, 'merge')
        git(m, 'add', name)                                         # staged with its conflict markers
        self.expect('verify', 2, 'conflict markers remain')
        with open(os.path.join(m, name), 'w') as f:
            f.write('odys and factory\n')
        git(m, 'add', name)
        self.expect('verify', 0, 'VERIFIED tree')

    def test_a_work_directory_in_a_linked_worktree_of_a_source_is_refused(self):
        wt = os.path.join(self.d, 'odys-linked-worktree')
        git(self.o, 'worktree', 'add', '-q', '-b', 'fixture-linked', wt)
        self.before = (state(self.o), state(self.f))
        self.expect('check', 2, 'worktree of the source repository', WORK=os.path.join(wt, 'work'))
        self.assertFalse(os.path.exists(os.path.join(wt, 'work')))

    def test_a_staged_merge_that_git_cannot_list_is_not_read_as_nothing_unmerged(self):
        self.expect('check', 0)
        self.expect('merge', 0)
        m = os.path.join(self.work, 'merge')
        with open(git(m, 'rev-parse', '--path-format=absolute', '--git-path', 'index'), 'wb') as f:
            f.write(b'not an index file')
        self.expect('verify', 2, 'git ls-files -u failed')

    def test_a_failing_pgrep_is_not_read_as_no_campaign_running(self):
        fake = os.path.join(self.d, 'fakebin')
        os.makedirs(fake)
        with open(os.path.join(fake, 'pgrep'), 'w') as f:
            f.write('#!/bin/sh\nexit 3\n')
        os.chmod(os.path.join(fake, 'pgrep'), 0o755)
        self.expect('check', 2, 'pgrep failed', PATH=fake + os.pathsep + os.environ['PATH'])
        self.assertFalse(os.path.exists(self.work))

    def test_audit_commit_binds_a_committed_merge_to_the_verified_tree(self):
        self.conflict()
        self.write_merged('shared.txt')
        self.expect('check', 4)
        self.expect('merge', 4)
        m = os.path.join(self.work, 'merge')
        with open(os.path.join(m, 'shared.txt'), 'w') as f:
            f.write('one\nODYS and FACTORY\nthree\n')
        git(m, 'add', 'shared.txt')
        self.expect('verify', 0, 'VERIFIED tree')
        good = git(m, 'commit-tree', '-p', self.otip, '-p', self.ftip, '-m', 'fixture merge', self.report('verified-tree.txt').strip())
        out = self.expect('audit-commit', 0, 'COMMIT AUDITED', good)
        self.assertIn(good, out)
        self.assertEqual(git(m, 'rev-parse', 'HEAD'), self.otip, 'audit-commit never moves a branch')
        self.assertEqual(sorted(os.listdir(os.path.join(self.work, 'reports', 'audit-commit-' + good))),
                         ['catalog-validate.txt', 'commit-content-merged.z', 'commit-ownership-audit.json', 'commit-pin-drift.json',
                          'frozen-modules.txt', 'seq2_2_pins.txt'])
        self.expect('audit-commit', 2, 'lies inside', good, AUDIT_OUT=os.path.join(self.o, 'audit'))   # never a report in a source
        self.assertFalse(os.path.exists(os.path.join(self.o, 'audit')))
        # the same tree with a wrong parent, then a commit of the two tips whose tree was edited after verify
        self.expect('audit-commit', 2, 'parents', git(m, 'commit-tree', '-p', self.otip, '-p', self.base, '-m', 'x', good + '^{tree}'))
        with open(os.path.join(m, 'ops/factory/v2/control.py'), 'w') as f:
            f.write("v = 'edited after verify'\n")
        git(m, 'add', '-A')
        edited = git(m, 'commit-tree', '-p', self.otip, '-p', self.ftip, '-m', 'x', git(m, 'write-tree'))
        out = self.expect('audit-commit', 2, 'ownership audit failed', edited)
        self.assertIn('NOT a verified integration merge', out)
        self.expect('audit-commit', 2, 'usage')
        # conflict markers committed in a content-merged path
        with open(os.path.join(m, 'ops/factory/v2/control.py'), 'w') as f:
            f.write("v = 'factory'\n")
        with open(os.path.join(m, 'shared.txt'), 'w') as f:
            f.write('one\n<<<<<<< HEAD\nODYS\n=======\nFACTORY\n>>>>>>> theirs\nthree\n')
        git(m, 'add', '-A')
        marked = git(m, 'commit-tree', '-p', self.otip, '-p', self.ftip, '-m', 'x', git(m, 'write-tree'))
        self.expect('audit-commit', 2, 'conflict markers remain', marked)


class Drift(Repos):
    """The fixture's Factory side changed control.py, whose base hash a base document quotes: stale in the Factory parent."""

    def test_a_pin_live_in_one_parent_and_stale_in_the_other_needs_an_explicit_acceptance(self):
        gate = {'ops/gate.sh': '#!/bin/sh\necho "%s  ops/factory/v2/control.py" | sha256sum -c\n' % CONTROL_SHA}
        self.otip, self.ftip = put(self.o, gate), put(self.f, gate)      # the same gate on both sides: it passes at the ODYS tip only
        self.before = (state(self.o), state(self.f))
        self.write_accepted(handover=False)
        self.expect('check', 2, 'PIN DRIFT')
        d = json.loads(self.report('pin-drift.json'))
        self.assertEqual([(e['holder'], e['targets'], e['live_in'], e['inherited_from']) for e in d['broken_live_in_a_parent']],
                         [('docs/handover.md', ['ops/factory/v2/control.py'], [self.otip], [self.ftip]),
                          ('ops/gate.sh', ['ops/factory/v2/control.py'], [self.otip], [self.ftip])])
        self.assertEqual((d['introduced'], d['accepted'], d['accepted_enforcing']), ([], [], []))
        self.write_accepted()                                           # the document is accepted; the gate is not a document
        self.expect('check', 2, 'PIN DRIFT')
        d = json.loads(self.report('pin-drift.json'))
        self.assertEqual([e['holder'] for e in d['broken_live_in_a_parent']], ['ops/gate.sh'])
        self.write_enforcing('ops/gate.sh ops/factory/v2/control.py fixture: the gate of a superseded control plane')
        out = self.expect('check', 0, 'CHECK PASSED')
        self.assertIn('ACCEPTED ENFORCING HOLDER: ops/gate.sh -> ops/factory/v2/control.py: fixture: the gate of a superseded control plane', out)
        d = json.loads(self.report('pin-drift.json'))
        self.assertEqual(([e['holder'] for e in d['accepted']], [e['holder'] for e in d['accepted_enforcing']], d['broken_live_in_a_parent']),
                         (['docs/handover.md'], ['ops/gate.sh'], []))
        self.expect('merge', 0)
        self.expect('verify', 0, 'VERIFIED tree')

    def test_another_copy_of_the_old_bytes_does_not_hide_a_broken_pin(self):
        self.otip = put(self.o, {'apps/odys-demo/gate.sh': 'echo "%s  ops/factory/v2/control.py" | sha256sum -c\n' % CONTROL_SHA,
                                 'docs/snapshots/control.py.reviewed': CONTROL})
        self.before = (state(self.o), state(self.f))
        self.expect('check', 2, 'PIN DRIFT introduced by the merge')
        d = json.loads(self.report('pin-drift.json'))
        self.assertEqual([(e['holder'], e['targets'], e['bytes_now_at']) for e in d['introduced']],
                         [('apps/odys-demo/gate.sh', ['ops/factory/v2/control.py'], ['docs/snapshots/control.py.reviewed'])])

    def test_a_copy_that_the_holder_does_not_name_is_not_its_target(self):
        # the checksum file of a snapshot directory names its own file; control.py holds the same bytes only at the ODYS tip
        self.otip = put(self.o, {'docs/snapshots/control.py.reviewed': CONTROL,
                                 'docs/snapshots/SHA256SUMS': '%s  control.py.reviewed\n' % CONTROL_SHA,
                                 'docs/snapshots/note.md': 'the reviewed bytes: %s\n' % CONTROL_SHA})
        self.before = (state(self.o), state(self.f))
        pins = {p['holder']: p['targets'] for p in pc.census(pc.tree(self.o, self.otip))}
        self.assertEqual(pins['docs/snapshots/SHA256SUMS'], ['docs/snapshots/control.py.reviewed'], 'named relative to its directory')
        self.assertEqual(pins['docs/handover.md'], ['ops/factory/v2/control.py'], 'named by its basename')
        self.assertEqual(pins['docs/snapshots/note.md'], ['docs/snapshots/control.py.reviewed', 'ops/factory/v2/control.py'],
                         'a holder that names neither copy pins both')
        self.write_accepted('docs/snapshots/note.md ops/factory/v2/control.py')
        self.expect('check', 0, 'CHECK PASSED')
        d = json.loads(self.report('pin-drift.json'))
        self.assertEqual([(e['holder'], e['targets']) for k in ('introduced', 'broken_live_in_a_parent', 'accepted') for e in d[k]],
                         [('docs/handover.md', ['ops/factory/v2/control.py']), ('docs/snapshots/note.md', ['ops/factory/v2/control.py'])])

    def test_the_hash_of_the_empty_file_pins_only_the_empty_files_a_holder_names(self):
        empty = hashlib.sha256(b'').hexdigest()
        self.otip = put(self.o, {'docs/.gitkeep': '', 'tools/sums/SHA256SUMS': '%s  stderr.txt\n' % empty})
        self.ftip = put(self.f, {'ops/factory/v2/__init__.py': '# no longer empty\n'})
        self.before = (state(self.o), state(self.f))
        self.expect('check', 0, 'CHECK PASSED')                     # two empty files, neither named: no path is pinned
        self.otip = put(self.o, {'tools/sums/NAMED': '%s  ops/factory/v2/__init__.py\n' % empty})
        self.before = (state(self.o), state(self.f))
        self.expect('check', 2, 'PIN DRIFT introduced by the merge')
        d = json.loads(self.report('pin-drift.json'))
        self.assertEqual([(e['holder'], e['targets']) for e in d['introduced']], [('tools/sums/NAMED', ['ops/factory/v2/__init__.py'])])

    def test_the_documents_list_cannot_accept_an_enforcing_holder(self):
        pin = 'echo "%s  ops/factory/v2/control.py" | sha256sum -c\n' % CONTROL_SHA
        self.otip = put(self.o, {'ops/odys-gate.sh': pin})
        self.before = (state(self.o), state(self.f))
        self.expect('check', 2, 'PIN DRIFT introduced by the merge')
        self.write_accepted('ops/odys-gate.sh ops/factory/v2/control.py')
        self.expect('check', 2, 'is not a document')                       # outside docs/
        self.write_accepted()
        self.write_enforcing('ops/odys-gate.sh ops/factory/v2/control.py')
        self.expect('check', 2, 'reason')                                  # a reason is mandatory on every line
        self.write_enforcing('ops/odys-gate.sh ops/factory/v2/control.py fixture reason one')
        out = self.expect('check', 0, 'CHECK PASSED')
        self.assertIn('ACCEPTED ENFORCING HOLDER: ops/odys-gate.sh -> ops/factory/v2/control.py: fixture reason one', out)
        self.otip = put(self.o, {'docs/tools/run-me.sh': pin}, executable=('docs/tools/run-me.sh',))
        self.before = (state(self.o), state(self.f))
        self.write_accepted('docs/tools/run-me.sh ops/factory/v2/control.py')
        self.expect('check', 2, 'is not a document')                       # inside docs/, but executable
        self.write_accepted()
        self.write_enforcing('ops/odys-gate.sh ops/factory/v2/control.py fixture reason one', 'docs/tools/run-me.sh ops/factory/v2/control.py fixture reason two')
        self.expect('check', 0, 'CHECK PASSED')
        d = json.loads(self.report('pin-drift.json'))
        self.assertEqual(sorted((e['holder'], e['reason']) for e in d['accepted_enforcing']),
                         [('docs/tools/run-me.sh', 'fixture reason two'), ('ops/odys-gate.sh', 'fixture reason one')])

    def test_a_stale_quotation_made_by_the_merge_is_refused_until_the_document_is_accepted(self):
        self.otip = put(self.o, {'docs/odys-note.md': 'the control plane we reviewed: %s\n' % CONTROL_SHA})
        self.before = (state(self.o), state(self.f))
        self.expect('check', 2, 'PIN DRIFT introduced by the merge')
        d = json.loads(self.report('pin-drift.json'))
        self.assertEqual([(e['holder'], e['inherited_from']) for e in d['introduced']], [('docs/odys-note.md', [])])
        self.write_accepted('docs/odys-note.md ops/factory/v2/control.py', 'docs/never-existed.md ops/factory/v2/control.py')
        self.expect('check', 0, 'CHECK PASSED')
        d = json.loads(self.report('pin-drift.json'))
        self.assertEqual(([e['holder'] for e in d['accepted']], d['introduced']), (['docs/handover.md', 'docs/odys-note.md'], []))
        self.assertEqual(d['unused_acceptances'], ['docs/never-existed.md ops/factory/v2/control.py'])
        self.expect('merge', 0)
        self.expect('verify', 0, 'VERIFIED tree')

    def test_an_acceptance_never_covers_another_holder_of_the_same_target(self):
        self.ftip = put(self.f, {'ops/factory/v2/evalmod.py': 'X = 2\n'})
        self.before = (state(self.o), state(self.f))
        self.write_enforcing('apps/odys-demo/seq2_2_pins.sha256 ops/factory/v2/evalmod.py fixture: only this holder is accepted')
        self.expect('check', 2, 'PIN DRIFT introduced by the merge')
        d = json.loads(self.report('pin-drift.json'))
        self.assertEqual([e['holder'] for e in d['introduced']], ['ops/factory/v2/decision_eval_seq2.py'])


class PinCensus(Repos):
    def test_census_drift_and_lock(self):
        pins = pc.census(pc.tree(self.o, self.otip))
        self.assertEqual(sorted((p['holder'], p['targets']) for p in pins),
                         [('apps/odys-demo/seq2_2_pins.sha256', ['ops/factory/v2/evalmod.py']),
                          ('docs/handover.md', ['ops/factory/v2/control.py']),
                          ('ops/factory/v2/decision_eval_seq2.py', ['ops/factory/v2/evalmod.py'])])
        changed = put(self.f, {'ops/factory/v2/evalmod.py': 'X = 3\n'})
        self.before = (state(self.o), state(self.f))
        d = pc.drift([('base', pc.tree(self.f, self.base))], pc.tree(self.f, changed))
        self.assertEqual([(e['holder'], e['targets'], e['live_in'], e['inherited_from']) for e in d],
                         [('docs/handover.md', ['ops/factory/v2/control.py'], ['base'], [])])
        self.assertEqual(pc.drift([('base', pc.tree(self.f, self.base))], pc.tree(self.o, self.otip)), [])

    def test_frozen_paths(self):
        listing = os.path.join(self.d, 'frozen.txt')
        with open(listing, 'w') as f:
            f.write('# fixture\n%s arena\n%s ops/factory/v2/evalmod.py\n' % (git(self.o, 'rev-parse', 'HEAD:arena'), git(self.o, 'rev-parse', 'HEAD:ops/factory/v2/evalmod.py')))
        self.assertEqual(pc.frozen_problems(self.o, listing), [])
        with open(os.path.join(self.o, 'arena', 'new.go'), 'w') as f:
            f.write('package n\n')
        self.assertEqual(pc.frozen_problems(self.o, listing), ['uncommitted change under a frozen path: ?? arena/new.go'])
        with open(os.path.join(self.o, 'arena', 'a.go'), 'a') as f:
            f.write('// edited\n')
        self.assertEqual(len(pc.frozen_problems(self.o, listing)), 2)
        self.otip = put(self.o, {'ops/factory/v2/evalmod.py': 'X = 5\n'})          # commits the arena edits too
        self.before = (state(self.o), state(self.f))
        why = pc.frozen_problems(self.o, listing)
        self.assertEqual(len(why), 2)
        self.assertTrue(all('at HEAD, frozen as' in w for w in why), why)
        with open(listing, 'w') as f:
            f.write('# nothing listed\n')
        self.assertEqual(len(pc.frozen_problems(self.o, listing)), 1, 'an empty listing protects nothing and says so')

    def test_frozen_paths_see_ignored_files_and_index_flags_that_hide_an_edit(self):
        listing = os.path.join(self.d, 'frozen.txt')
        with open(listing, 'w') as f:
            f.write('%s arena\n' % git(self.o, 'rev-parse', 'HEAD:arena'))
        with open(os.path.join(self.o, '.git', 'info', 'exclude'), 'a') as f:
            f.write('*.cache\n')
        with open(os.path.join(self.o, 'arena', 'built.cache'), 'w') as f:
            f.write('an ignored file inside a frozen tree\n')
        self.assertEqual(pc.frozen_problems(self.o, listing), ['ignored file under a frozen path: arena/built.cache'])
        os.remove(os.path.join(self.o, 'arena', 'built.cache'))
        for flag, tag in (('--skip-worktree', 'S'), ('--assume-unchanged', 'h')):
            with self.subTest(flag=flag):
                git(self.o, 'update-index', flag, 'arena/a.go')
                with open(os.path.join(self.o, 'arena', 'a.go'), 'a') as f:
                    f.write('// an edit that git status does not show\n')
                self.assertEqual(git(self.o, 'status', '--porcelain'), '', 'the fixture must hide the edit from git status')
                self.assertEqual(pc.frozen_problems(self.o, listing), ['index flag %s hides changes under a frozen path: arena/a.go' % tag])
                git(self.o, 'update-index', flag.replace('--', '--no-'), 'arena/a.go')
                git(self.o, 'checkout', '-q', '--', 'arena/a.go')
        self.assertEqual(pc.frozen_problems(self.o, listing), [])


class Decide(unittest.TestCase):
    def test_the_decision_table(self):
        m, a, b = '100644 m', '100644 a', '100644 b'
        force, prefer = [('force', 'factory', 'arena/')], [('prefer', 'odys', 'x.py')]
        self.assertEqual(ma.decide('x.py', m, m, m, [])[:2], (m, 'same'))
        self.assertEqual(ma.decide('x.py', m, a, m, [])[:2], (a, 'only-odys-changed'))
        self.assertEqual(ma.decide('x.py', m, m, b, [])[:2], (b, 'only-factory-changed'))
        self.assertEqual(ma.decide('x.py', m, None, m, [])[:2], (None, 'only-odys-changed'))        # a deletion is a change
        self.assertIs(ma.decide('x.py', m, a, b, [])[0], ma.UNRULED)
        self.assertIs(ma.decide('x.py', None, a, b, [])[0], ma.UNRULED)                               # added on both sides
        self.assertEqual(ma.decide('x.py', m, a, b, prefer), (a, 'prefer', 'odys'))
        self.assertEqual(ma.decide('x.py', m, a, m, prefer)[:2], (a, 'only-odys-changed'))
        self.assertEqual(ma.decide('x.py', m, m, b, prefer)[:2], (b, 'only-factory-changed'), 'prefer never drops a one-sided change')
        self.assertEqual(ma.decide('arena/x.go', m, a, m, force), (m, 'force', 'factory'), 'force does')
        self.assertEqual(ma.decide('arena/x.go', None, a, None, force), (None, 'force', 'factory'))
        self.assertEqual(ma.decide('arenas/x.go', m, a, m, force)[:2], (a, 'only-odys-changed'), 'a prefix ends at its slash')
        self.assertEqual(ma.rule_for('a/b', [('prefer', 'odys', 'a/'), ('force', 'factory', 'a/b')]), ('prefer', 'odys', 'a/'), 'first match wins')

    def test_malformed_rules_are_refused(self):
        d = tempfile.mkdtemp(prefix='odys-rules-')
        try:
            p = os.path.join(d, 'r')
            for bad in ('force arena/', 'take odys x', 'prefer both x'):
                with open(p, 'w') as f:
                    f.write(bad + '\n')
                with self.assertRaises(SystemExit):
                    ma.load_rules(p)
        finally:
            shutil.rmtree(d)


if __name__ == '__main__':
    unittest.main(verbosity=1)
