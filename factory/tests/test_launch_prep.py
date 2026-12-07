"""Focused offline tests for factory/launch_prep.py (P3C1). No cluster, no Docker, no process is started.

Inputs:
- builds: build_fixture (a SYNTHETIC `odys setup` build: build_manifest.build with a fake toolchain, the guard and runner
  identities of this checkout);
- policies: the committed default safety policy (test_admission_modes.default_policy);
- base runner config: the repo's F05 smoke fixture RUNNER.json;
- guard and runner bytes: the real repository files.
None of this is real build or execution evidence.

  python3 -I -B factory/tests/test_launch_prep.py
"""
import copy
import glob
import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from factory import build_manifest as bm, common, guard_config as gc, launch_prep as lp  # noqa: E402
import test_core as core  # noqa: E402
import test_admission_modes as am  # noqa: E402
import build_fixture as bf  # noqa: E402

BASE = common.read_json(os.path.join(bf.REPO, 'factory/smoke/tests/fixtures/templates/F05/config/RUNNER.json'))
TOOLS = {'guard': os.path.join(bf.REPO, bm.GUARD_PY), 'runner': os.path.join(bf.REPO, bm.RUNNER_PY)}
REPO = bf.REPO
with open(TOOLS['guard'], 'rb') as _f:
    GUARD_BYTES = _f.read()


class LaunchPrepTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = self.tmp.name
        self.store = os.path.join(self.root, 'v2store')
        os.makedirs(self.store)
        self.e = core.env()
        self.spec = core.mk_spec(self.e, core.small_profile())
        self.policy = am.default_policy()
        os.makedirs(os.path.join(self.root, 'rel'))
        self.fx = bf.Fixture(os.path.join(self.root, 'rel'))
        self.release = self.fx.release_with(self.fx.install())
        self.runs = os.path.join(self.root, 'runs')
        os.makedirs(self.runs)

    def tearDown(self):
        lp._rmtree(self.root)
        self.tmp.cleanup()

    def prep(self, name='run1', **kw):
        a = dict(spec=self.spec, environment=self.e, release=self.release, policy=self.policy, policy_store=self.store,
                 stage='episode', namespace='arena-ep-0001', step='V2-F06-S000001-EPISODE', base_runner_config=BASE,
                 tool_sources=TOOLS, run_dir=os.path.join(self.runs, name))
        a.update(kw)
        return lp.prepare(**a)

    def refused(self, plan, contains, name='run1'):
        self.assertEqual(plan['status'], 'REFUSED')
        self.assertFalse(plan['fault_permitted'])
        self.assertTrue(any(contains in r for r in plan['reasons']), (contains, plan['reasons']))
        self.assertFalse(os.path.lexists(os.path.join(self.runs, name)), 'nothing staged on refusal')
        self.assertEqual(glob.glob(os.path.join(self.runs, '.launch-prep-*')), [], 'no half-staged temp dir left')

    def test_the_store_action_lock_is_sealed_for_the_guard_and_the_world_teardown(self):
        """C: the guard's fallback namespace delete reads RUNNER.json `action_lock`, the executor's world teardown
        ODYS_ACTION_LOCK (arena/internal/destroy): both take the store lock the remediation executor holds."""
        lock = os.path.join(self.store, 'ACTION.lock')
        plan = self.prep(action_lock=lock)
        self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
        rc = common.read_json(os.path.join(plan['run_dir'], 'config', 'RUNNER.json'))
        self.assertEqual(rc['action_lock'], lock)
        self.assertEqual((rc.get('experiment_env') or {}).get('ODYS_ACTION_LOCK'), lock)
        self.refused(self.prep(name='run2', action_lock='relative/ACTION.lock'), 'absolute', name='run2')
        rc0 = common.read_json(os.path.join(self.prep(name='run3')['run_dir'], 'config', 'RUNNER.json'))
        self.assertNotIn('action_lock', rc0, 'without a store lock nothing is sealed')

    def test_the_guard_fallback_delete_takes_the_store_action_lock(self):
        """The guard's action_lock() (the guard runs from its config at import, so the function is loaded from source):
        HELD when free; waits while the executor holds it; past its bound cleanup goes ahead NOT_HELD (never withheld)."""
        import ast
        import fcntl
        import time as _time
        src = open(os.path.join(REPO, 'tools', 'guard', 'guard.py')).read()
        fn = next(x for x in ast.parse(src).body if isinstance(x, ast.FunctionDef) and x.name == 'action_lock')
        lock = os.path.join(self.store, 'ACTION.lock')
        g = {'os': os, 'fcntl': fcntl, 'time': _time, 'beat': lambda: None, 'ACTION_LOCK_WAIT_S': 0.3,
             'CFG': {'action_lock': lock}}
        exec(compile(ast.Module(body=[fn], type_ignores=[]), 'guard.py', 'exec'), g)
        fd, how = g['action_lock']()
        self.assertEqual(how, 'HELD')
        fd2, how2 = g['action_lock']()                       # held (by the executor, here by fd): past the bound
        self.assertEqual((fd2, how2[:9]), (None, 'NOT_HELD:'))
        os.close(fd)
        g['CFG'] = {}
        self.assertEqual(g['action_lock'](), (None, 'NONE'))

    # ---- a valid preparation, with no process started
    def test_valid_preparation_starts_nothing(self):
        boom = mock.Mock(side_effect=AssertionError('preparation must not start a process'))
        with mock.patch.object(subprocess, 'Popen', boom), mock.patch.object(subprocess, 'run', boom), \
                mock.patch.object(os, 'execv', boom), mock.patch.object(os, 'execve', boom), mock.patch.object(os, 'fork', boom):
            plan = self.prep()
        self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
        boom.assert_not_called()
        self.assertEqual((plan['execution_status'], plan['fault_permitted']), ('NOT_EXECUTION_VERIFIED', False))
        self.assertEqual(plan['guard_first']['status'], 'NOT_IMPLEMENTED')
        self.assertTrue(common.verify_stamp(plan))
        rd = plan['run_dir']
        self.assertEqual(common.read_json(os.path.join(rd, 'PLAN.json')), plan)
        for n in bm.EXECUTABLES:
            p = os.path.join(rd, 'bin', n)
            self.assertEqual(stat.S_IMODE(os.lstat(p).st_mode), 0o500)
            self.assertTrue(os.access(p, os.X_OK), '0500 is executable for the owner; 0400 would not be')
            self.assertEqual(common.sha256_file(p), self.fx.bins[n])
        for rel in ('tools/guard.py', 'tools/runner.py', 'config/RUNNER.json'):
            self.assertEqual(stat.S_IMODE(os.lstat(os.path.join(rd, rel)).st_mode), 0o400)
        self.assertEqual(common.sha256_file(os.path.join(rd, 'tools/guard.py')), bf.V5)
        self.assertEqual(plan['staged']['tools/guard.py']['sha256'], bf.V5)
        self.assertEqual([n for n in os.listdir(os.path.join(rd, 'tools')) if 'guard' in n], ['guard.py'], 'only the measured guard is staged')
        self.assertEqual(common.sha256_file(os.path.join(rd, 'tools/runner.py')), self.fx.manifest['guard']['runner_sha256'])
        self.assertEqual(stat.S_IMODE(os.lstat(os.path.join(rd, 'bin')).st_mode), 0o500)
        self.assertEqual(stat.S_IMODE(os.lstat(os.path.join(rd, 'state')).st_mode), 0o700)
        self.assertEqual(os.listdir(os.path.join(rd, 'state')), [])
        rc = common.read_json(os.path.join(rd, 'config', 'RUNNER.json'))
        self.assertEqual(plan['runner_config_sha256'], common.sha256_file(os.path.join(rd, 'config', 'RUNNER.json')))
        self.assertEqual((rc['namespace'], rc['step'], rc['interval_s'], rc['consecutive']),
                         ('arena-ep-0001', 'V2-F06-S000001-EPISODE', 15, 2))
        self.assertEqual(rc['guard'], os.path.join(rd, 'tools/guard.py'))
        self.assertEqual(rc['preflight']['cluster_uid'], 'uid-1')
        self.assertEqual(rc['preflight']['file_sha256'][os.path.join(rd, 'bin', 'arena-gate')], self.fx.bins['arena-gate'])
        self.assertEqual(plan['launch']['runner_argv'][3:], [os.path.join(rd, 'tools/runner.py'), os.path.join(rd, 'config/RUNNER.json'),
                                                             plan['runner_config_sha256']])
        it = plan['launch']['interpreter']   # P3: measured on the host (not release-attested), pinned in the runner preflight
        self.assertEqual((it['status'], it['realpath']), ('HOST_MEASURED', os.path.realpath(sys.executable)))
        self.assertEqual(it['sha256'], common.sha256_file(it['realpath']))
        self.assertEqual(rc['preflight']['file_sha256'][it['realpath']], it['sha256'])
        self.assertEqual(plan['launch']['runner_argv'][0], it['realpath'])
        self.assertEqual(plan['binding']['spec_sha256'], core.specmod.spec_sha256(self.spec))
        self.assertEqual(lp.verify_staged(plan), [])

    def test_thresholds_come_from_the_derivation_not_the_template(self):
        weak = copy.deepcopy(BASE)
        weak['thresholds'].update(ingress_rps_max=9.0, wall_clock_s=99999, disk_floor_gib=1)
        plan = self.prep(base_runner_config=weak)
        self.assertEqual(plan['status'], 'PREPARED')
        rc = common.read_json(os.path.join(plan['run_dir'], 'config', 'RUNNER.json'))
        self.assertEqual((rc['thresholds']['ingress_rps_max'], rc['thresholds']['wall_clock_s'], rc['thresholds']['disk_floor_gib']),
                         (3.0, 3599, 12.0))
        self.assertEqual(sorted(c['key'] for c in plan['guard_config']['template_conflicts']),
                         ['disk_floor_gib', 'ingress_rps_max', 'wall_clock_s'])
        self.assertEqual(sorted(rc['thresholds']), sorted(gc.GUARD_THRESHOLD_KEYS))

    # ---- required negatives
    def test_missing_build(self):
        self.refused(self.prep(release={}), 'guard configuration binding NOT_VERIFIED')
        os.remove(self.fx.paths['manifest'])
        self.refused(self.prep(), 'build')

    def test_wrong_binary_hash(self):
        with open(os.path.join(self.release['bin_dir'], 'quiescence-eval'), 'ab') as f:
            f.write(b'x')
        self.refused(self.prep(), 'quiescence-eval')

    def test_wrong_guard_or_runner_hash(self):
        for name in ('guard', 'runner'):
            bad = os.path.join(self.root, name + '-modified.py')
            shutil.copyfile(TOOLS[name], bad)
            with open(bad, 'a') as f:
                f.write('# modified\n')
            self.refused(self.prep(tool_sources=dict(TOOLS, **{name: bad})), 'trusted pin')
        self.refused(self.prep(tool_sources={'guard': TOOLS['guard']}), 'no source')

    def test_only_the_measured_guard_is_staged(self):
        other = os.path.join(self.root, 'another-guard.py')   # any guard other than the measured one of this checkout
        shutil.copyfile(TOOLS['guard'], other)
        with open(other, 'a') as f:
            f.write('# another guard\n')
        other_sha = common.sha256_file(other)
        self.assertNotEqual(other_sha, bf.V5)
        self.refused(self.prep(tool_sources=dict(TOOLS, guard=other)), 'trusted pin')
        # defense in depth: even under a VERIFIED binding, a build manifest naming another guard than the measured guard of
        # this checkout is refused before staging
        with mock.patch.object(bm, 'checkout_guard_sha', return_value=other_sha):
            plan = self.prep()
        self.refused(plan, 'is not the guard of this checkout')

    def test_unusable_policy(self):
        self.refused(self.prep(policy=None), 'no safety policy supplied')
        dropped = am.default_policy(tamper=lambda p: p.update(invariants=p['invariants'][1:]))
        self.refused(self.prep(policy=dropped), 'safety policy not usable')
        # a policy ceiling below the compiled one: the executor could not enforce it
        strict = am.default_policy(declared={'guard.ceilings.ingress': {'value': 1.0}})
        self.refused(self.prep(policy=strict), 'exceeds the policy')

    def test_changed_runner_thresholds_after_preparation(self):
        plan = self.prep()
        p = os.path.join(plan['run_dir'], 'config', 'RUNNER.json')
        os.chmod(os.path.join(plan['run_dir'], 'config'), 0o700)
        os.chmod(p, 0o600)
        rc = common.read_json(p)
        rc['thresholds']['ingress_rps_max'] = 30.0
        with open(p, 'w') as f:
            json.dump(rc, f)
        self.assertTrue(any('config/RUNNER.json hashes' in w for w in lp.verify_staged(plan)))
        self.assertFalse(lp.fault_permitted(plan, guard_ready={'claimed': True})['permitted'])
        b = gc.derive(self.release, self.policy, self.e, self.store, 'episode', 'arena-ep-0001', self.spec['experiment_id'],
                      'V2-F06-S000001-EPISODE', BASE['thresholds'])
        self.assertEqual(gc.check_runner_config(rc, b, GUARD_BYTES)['status'], 'FAILED')

    def test_wrong_namespace_or_experiment(self):
        self.refused(self.prep(namespace=''), 'namespace is required')
        other_env = core.env(extra_ns=('x',))
        self.refused(self.prep(spec=core.mk_spec(other_env, core.small_profile())), 'the signed spec binds another environment')
        plan = self.prep()
        rc = common.read_json(os.path.join(plan['run_dir'], 'config', 'RUNNER.json'))
        for kw in ({'namespace': 'arena-ep-0002'}, {'experiment_id': 'v2-other-001'}):
            args = dict(namespace='arena-ep-0001', experiment_id=self.spec['experiment_id'], **{})
            args.update(kw)
            b = gc.derive(self.release, self.policy, self.e, self.store, 'episode', args['namespace'], args['experiment_id'],
                          'V2-F06-S000001-EPISODE', BASE['thresholds'])
            if 'namespace' in kw:
                self.assertEqual(gc.check_runner_config(rc, b, GUARD_BYTES)['status'], 'FAILED')
            self.assertNotEqual(b['content_sha256'], plan['guard_config']['binding_sha256'], 'the plan is bound to one binding')
        bad_spec = dict(self.spec, seed=-1)
        self.refused(self.prep(spec=bad_spec, run_dir=os.path.join(self.runs, 'run2')), 'spec:', name='run2')

    def test_symlink_and_path_substitution(self):
        link = os.path.join(self.root, 'guard-link.py')
        os.symlink(TOOLS['guard'], link)
        self.refused(self.prep(tool_sources=dict(TOOLS, guard=link)), 'symlink')
        bin_link = os.path.join(self.root, 'bin-link')
        os.symlink(self.release['bin_dir'], bin_link)
        self.refused(self.prep(release=dict(self.release, bin_dir=bin_link)), 'symlink')
        runs_link = os.path.join(self.root, 'runs-link')
        os.symlink(self.runs, runs_link)
        plan = self.prep(run_dir=os.path.join(runs_link, 'run9'))
        self.assertEqual(plan['status'], 'REFUSED')
        self.assertTrue(any('symlink' in r for r in plan['reasons']))
        os.mkdir(os.path.join(self.runs, 'run1'))
        self.assertTrue(any('already exists' in r for r in self.prep()['reasons']))
        os.rmdir(os.path.join(self.runs, 'run1'))
        plan = self.prep()
        target = os.path.join(plan['run_dir'], 'bin', 'arena-gate')
        os.chmod(os.path.join(plan['run_dir'], 'bin'), 0o700)
        os.remove(target)
        os.symlink(os.path.join(self.release['bin_dir'], 'arena-gate'), target)
        self.assertTrue(any('symlink' in w or 'not a regular file' in w for w in lp.verify_staged(plan)))

    def test_missing_guard_ready_evidence(self):
        plan = self.prep()
        r = lp.fault_permitted(plan)
        self.assertFalse(r['permitted'])
        self.assertTrue(any('no guard-ready evidence' in x for x in r['reasons']))
        r = lp.fault_permitted(plan, guard_ready={'GUARD_STARTED': True, 'TICK': 1})
        self.assertFalse(r['permitted'], 'even claimed readiness cannot permit a fault without a verified barrier')
        self.assertTrue(any('no verified guard-first barrier' in x for x in r['reasons']))
        self.assertFalse(lp.fault_permitted({'status': 'PREPARED'})['permitted'])

    def test_guard_first_finding_matches_the_runner(self):
        with open(TOOLS['runner']) as f:
            src = f.read()
        self.assertLess(src.index("record('EXPERIMENT_STARTED'"), src.index("record('GUARD_STARTED'"))
        guard = GUARD_BYTES.decode()
        self.assertIn("while 'gate' not in read_pids():", guard)


if __name__ == '__main__':
    unittest.main(verbosity=2)
