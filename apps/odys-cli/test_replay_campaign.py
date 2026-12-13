"""Tests of apps/odys-cli/replay_campaign.py on the SYNTHETIC sealed fixture of test_requalify_campaign. No lab store is read
and no pipeline step is run: the steps are stubs here (the real ones are exercised by the final acceptance on sealed
evidence).

    python3 -I -B apps/odys-cli/test_replay_campaign.py
"""
import json
import os
import re
import stat
import sys
import unittest
import unittest.mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import replay_campaign as rc  # noqa: E402
import test_replay_compare as trc  # noqa: E402
import test_requalify_campaign as trq  # noqa: E402

SHA = 'e' * 40


class Replay(trq.Fixture):
    def setUp(self):
        trq.Fixture.setUp(self)
        self.root = os.path.join(self.d, 'replay')
        self.out = os.path.join(self.root, 'c-synthetic', SHA[:12])
        self.calls = []

    def stub(self, fail=None, digest='b2' * 32, between=None):
        """A step runner that records its calls and writes what the real step would leave: a post-seal tree by this commit."""
        def step(name, argv, log, timeout_s):
            self.calls.append((name, argv))
            with open(log, 'w') as f:
                f.write('SYNTHETIC %s\n' % name)
            if name == fail:
                return 3, 'refused: SYNTHETIC failure of %s' % name
            if name == 'run-seq':
                trc.tree(self.out, SHA, '2026-11-21T06:25:00Z', digest)
                if between:
                    between()
            return 0, 'ok'
        return step

    def tool(self, **kw):
        argv = ['--campaign', kw.get('campaign', self.campaign), '--out-root', kw.get('root', self.root), '--store', self.store]
        argv += ['--recorded', kw['recorded']] if kw.get('recorded') else []
        argv += ['--m5-gate', kw['m5_gate']] if kw.get('m5_gate') else []
        self.said = []
        self.reports = []
        return rc.main(argv, git=kw.get('git', lambda repo: (SHA, [])), held=kw.get('held', lambda p: False), busy=kw.get('busy', lambda: []),
                       step=kw.get('step', self.stub()), log=self.said.append, report=kw.get('report', self.report_stub))

    def report_stub(self, out, episode):
        """The detached report step (local_env.report_step with launch_detached): recorded here, never started."""
        self.reports.append((out, episode))
        return {'status': 'STARTED', 'pid': 4242, 'log': os.path.join(out, 'logs', episode + '.report.log'),
                'dir': os.path.join(out, 'reports', episode)}

    def with_sequence(self, step):
        """The stub step, and the run step also leaves a Brain sequence for the episode (what the real run-seq writes)."""
        def run(name, argv, log, timeout_s):
            r = step(name, argv, log, timeout_s)
            if name == 'run-seq' and r[0] == 0:
                os.makedirs(os.path.join(self.out, 'run', trc.EP, 'brain'), exist_ok=True)
                with open(os.path.join(self.out, 'run', trc.EP, 'brain', 'sequence.json'), 'w') as f:
                    f.write('{}')
            return r
        return run

    def record(self):
        with open(os.path.join(self.out, 'REPLAY.json')) as f:
            return json.load(f)

    def recorded_tree(self):
        """Give the recorded directory the outputs an earlier commit would have written for the same evidence."""
        trc.tree(self.recorded, 'a' * 40, '2026-11-20T16:30:00Z', 'a1' * 32)
        self.settle()

    def test_the_steps_run_in_order_into_a_new_directory(self):
        self.assertEqual(self.tool(), 0, self.said)
        self.assertEqual([n for n, _ in self.calls], ['evidence-pack', 'run-seq'])
        r = self.record()
        self.assertEqual((r['status'], r['source_git_sha'], r['campaign_id'], r['inputs_stable'], r['blinding_requested'], r['blind']),
                         ('OK', SHA, 'c-synthetic', True, 'NON_BLIND', False))
        self.assertEqual([(s['step'], s['rc']) for s in r['steps']], [('evidence-pack', 0), ('run-seq', 0)])
        self.assertNotIn('comparison', r)
        self.assertEqual(stat.S_IMODE(os.stat(os.path.join(self.out, 'REPLAY.json')).st_mode), 0o444)
        self.assertEqual(stat.S_IMODE(os.stat(os.path.join(self.out, 'logs')).st_mode), 0o700)
        self.assertEqual(self.tool(), 2, 'a second replay by the same commit into the same root is refused (write-once)')
        self.assertIn('exists (write-once)', self.said[0])

    def test_the_incident_report_step_is_started_detached_for_every_replayed_episode(self):
        self.assertEqual(self.tool(step=self.with_sequence(self.stub())), 0, self.said)
        self.assertEqual(self.reports, [(self.out, trc.EP)])
        r = self.record()
        self.assertEqual(r['status'], 'OK', 'the report step never changes the replay status')
        self.assertEqual([(x['episode'], x['status'], x['pid']) for x in r['reports']], [(trc.EP, 'STARTED', 4242)])

    def test_a_report_step_that_cannot_start_never_changes_the_replay(self):
        def refuse(out, episode):
            raise OSError('no exec')
        self.assertEqual(self.tool(step=self.with_sequence(self.stub()), report=refuse), 0, self.said)
        r = self.record()
        self.assertEqual((r['status'], r['reports'][0]['status']), ('OK', 'FAILED'))
        self.assertIn('no exec', r['reports'][0]['reason'])

    def test_no_report_step_for_a_failed_or_unstable_replay(self):
        self.assertEqual(self.tool(step=self.with_sequence(self.stub(fail='run-seq'))), 3)
        self.assertEqual((self.reports, self.record()['reports']), ([], []))

    def test_the_default_report_step_is_the_detached_step_of_odys_run(self):
        sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
        from factory import local_env
        seen = []
        with unittest.mock.patch.object(local_env, 'launch_detached', lambda argv, stdout, cwd: seen.append(argv) or 4343):
            os.makedirs(os.path.join(self.d, 'o', 'run', 'ep-1', 'brain'))
            os.makedirs(os.path.join(self.d, 'o', 'logs'))
            with open(os.path.join(self.d, 'o', 'run', 'ep-1', 'brain', 'sequence.json'), 'w') as f:
                f.write('{}')
            got = rc.start_reports(os.path.join(self.d, 'o'))
        self.assertEqual([(x['episode'], x['status'], x['pid']) for x in got], [('ep-1', 'STARTED', 4343)])
        self.assertTrue(seen[0][3].endswith('incident_report.py'))

    def test_the_steps_are_the_post_seal_steps_of_odys_run(self):
        """local_env.post_seal_steps (what `odys run` runs after each sealed episode) is the reference for the post-seal
        pipeline: the same two tools, in the same order, on the same store, campaign record and output layout. It adds one
        episode at a time (--episode / --only, --append) and asks to be a blind candidate; a replay of a whole recorded
        campaign by a later commit asks NON_BLIND. If the steps of odys run change, this fails and the replay follows."""
        sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
        from factory import local_env
        theirs = dict(local_env.post_seal_steps('STORE', 'CAMPAIGN', 'EP', 'OUT', py='python3'))
        # the live root of `odys run` is its post-seal directory's live/ (OUT/live); a replay reads the live records of that
        # same directory, the one --recorded names (live_root_of): here the recorded post-seal directory is 'OUT' too
        live = rc.live_root_of('OUT')
        self.assertEqual(live, os.path.join('OUT', 'live'))
        mine = dict(rc.steps('STORE', 'CAMPAIGN', 'OUT', py='python3', live_root=live))
        self.assertEqual(list(mine), ['evidence-pack', 'run-seq'])
        self.assertEqual(list(theirs), ['evidence', 'run'])
        for (_, ours), (_, odys_run) in zip(rc.steps('STORE', 'CAMPAIGN', 'OUT', py='python3', live_root=live), theirs.items()):
            self.assertEqual(os.path.basename(ours[3]), os.path.basename(odys_run[3]))
            per_episode = {'--episode', '--only', '--append', 'EP', '--approve-high', 'auto', 'BLIND_CANDIDATE', 'NON_BLIND'}
            self.assertEqual([x for x in ours[4:] if x not in per_episode], [x for x in odys_run[4:] if x not in per_episode])
        blinding = lambda argv: argv[argv.index('--blinding') + 1]  # noqa: E731  (--live-root now follows it in both)
        self.assertEqual((blinding(mine['run-seq']), blinding(theirs['run'])), ('NON_BLIND', 'BLIND_CANDIDATE'),
                         'a replay by a later commit never asks to be a blind candidate')

    def test_the_live_records_are_the_recorded_ones_and_an_input(self):
        """With --recorded, run-seq is handed <recorded>/live (the live loop's records cannot be re-created by a replay); a
        live record that changes during the run voids the replay. Without --recorded there is no live root."""
        self.assertEqual(self.tool(), 0, self.said)
        self.assertNotIn('--live-root', dict(self.calls)['run-seq'])
        self.assertIsNone(self.record()['live_root'])
        os.makedirs(os.path.join(self.recorded, 'live', trc.EP))
        with open(os.path.join(self.recorded, 'live', trc.EP, 'LIVE-LOOP.json'), 'w') as f:
            f.write('{"fixture": "SYNTHETIC"}')
        self.recorded_tree()
        self.calls = []
        self.root = os.path.join(self.d, 'replay-2')
        self.out = os.path.join(self.root, 'c-synthetic', SHA[:12])
        self.assertEqual(self.tool(recorded=self.recorded), 0, self.said)
        argv = dict(self.calls)['run-seq']
        self.assertEqual(argv[argv.index('--live-root') + 1], os.path.join(self.recorded, 'live'))
        r = self.record()
        self.assertEqual(r['live_root'], os.path.join(self.recorded, 'live'))
        self.assertIn('live:%s/LIVE-LOOP.json' % trc.EP, r['sealed_inputs'])

        def live_record_changes():
            with open(os.path.join(self.recorded, 'live', trc.EP, 'LIVE-LOOP.json'), 'a') as f:
                f.write(' ')
        self.root = os.path.join(self.d, 'replay-3')
        self.out = os.path.join(self.root, 'c-synthetic', SHA[:12])
        self.assertEqual(self.tool(recorded=self.recorded, step=self.stub(between=live_record_changes)), 1)
        r = self.record()
        self.assertEqual((r['status'], r['inputs_stable']), ('INPUTS_NOT_STABLE', False))
        self.assertIn('live:%s/LIVE-LOOP.json' % trc.EP, r['instability'][0])
        self.settle()

    def test_refusals_write_nothing(self):
        other = os.path.join(self.d, 'OTHER.json')
        with open(other, 'w') as f:
            json.dump({'campaign_id': 'c-running', 'status': 'RUNNING'}, f)
        cases = {'tracked change': dict(git=lambda r: (SHA, [' M apps/odys-cli/pipeline.py'])),
                 'untracked file': dict(git=lambda r: (SHA, ['?? apps/odys-cli/new.py'])),
                 'lock held': dict(held=lambda p: True), 'lock state unknown': dict(held=lambda p: None),
                 'a campaign process': dict(busy=lambda: ['python3 apps/odys-cli/live_campaign.py --mode follow-on']),
                 'process table unreadable': dict(busy=lambda: None),
                 'not a campaign record of this store': dict(campaign=other),
                 'inside the store': dict(root=os.path.join(self.store, 'x')),
                 'inside the recorded directory': dict(root=os.path.join(self.recorded, 'x'), recorded=self.recorded),
                 'recorded is not a directory': dict(recorded=os.path.join(self.d, 'absent'))}
        for name, kw in cases.items():
            with self.subTest(name):
                self.assertEqual(self.tool(**kw), 2, name)
                self.assertEqual(self.said[-1], 'NOT STARTED: nothing written')
                self.assertFalse(os.path.exists(self.root))
                self.assertEqual(self.calls, [])
        open(self.hold, 'w').close()
        try:
            self.assertEqual(self.tool(), 2, 'a host hold file')
        finally:
            os.remove(self.hold)
        self.assertFalse(os.path.exists(self.root))

    def test_an_unfinished_or_unsealed_or_altered_episode_is_never_replayed(self):
        def unsealed():
            os.remove(os.path.join(self.rd['f05'], 'state', 'SHA256SUMS'))

        def altered():
            with open(os.path.join(self.rd['f05'], 'state', 'experiment.log'), 'a') as f:
                f.write('one more line after the seal\n')

        for name, arrange, why in (('an attempt that has not ended', lambda: self.write_campaign(f05_attempt_result=None), 'the attempt has not ended'),
                                   ('a record that is not COMPLETE', lambda: self.write_campaign(status='RUNNING'), "status is 'RUNNING', not COMPLETE"),
                                   ('a sealed file altered after the seal', altered, 'experiment.log does not match its seal'),
                                   ('an executed attempt without a seal', unsealed, 'its stage is not sealed')):
            with self.subTest(name):
                self.write_campaign()
                arrange()
                self.settle()
                self.assertEqual(self.tool(), 2, name)
                self.assertIn(why, self.said[0])
                self.assertFalse(os.path.exists(self.root))

    def test_a_failing_step_stops_the_chain_and_is_named(self):
        self.assertEqual(self.tool(step=self.stub(fail='run-seq')), 3)
        self.assertEqual([n for n, _ in self.calls], ['evidence-pack', 'run-seq'], 'nothing runs after a failed step')
        r = self.record()
        self.assertEqual((r['status'], r['steps'][-1]['step'], r['steps'][-1]['rc']), ('STEP_FAILED', 'run-seq', 3))
        self.assertIn('SYNTHETIC failure of run-seq', r['steps'][-1]['last_line'])

    def test_inputs_that_change_during_the_run_void_the_replay(self):
        states = iter([False, True])                           # the writer lock: free before, held after
        self.assertEqual(self.tool(held=lambda p: next(states)), 1)
        r = self.record()
        self.assertEqual((r['status'], r['inputs_stable']), ('INPUTS_NOT_STABLE', False))
        self.assertNotIn('comparison', r)

    def test_a_link_cannot_move_the_output_into_the_store_and_a_changed_input_voids_the_replay(self):
        os.makedirs(self.root)
        os.symlink(os.path.join(self.store, 'planted'), os.path.join(self.root, 'c-synthetic'))
        self.assertEqual(self.tool(), 2)
        self.assertIn('inside the store', self.said[0])
        self.assertFalse(os.path.lexists(os.path.join(self.store, 'planted')))
        os.remove(os.path.join(self.root, 'c-synthetic'))

        def sealed_file_changes():
            with open(os.path.join(self.rd['f05'], 'state', 'experiment.log'), 'a') as f:
                f.write('appended during the replay\n')

        self.assertEqual(self.tool(step=self.stub(between=sealed_file_changes)), 1)
        r = self.record()
        self.assertEqual((r['status'], r['inputs_stable']), ('INPUTS_NOT_STABLE', False))
        self.assertIn('a sealed stage no longer verifies', r['instability'][0])
        self.settle()

    def test_the_replay_root_is_never_the_place_the_recorded_outputs_are_kept(self):
        """A replay goes to <root>/<campaign id>/<commit>. Where <root>/<campaign id> is itself a recorded post-seal
        directory, that would be inside the record, whether or not --recorded names it."""
        self.recorded_tree()
        recorded, root = self.recorded, os.path.dirname(self.recorded)
        self.assertEqual(os.path.basename(recorded), 'c-synthetic', 'the fixture keeps the recorded outputs under the campaign id')
        for kw in (dict(root=root), dict(root=root, recorded=recorded)):
            with self.subTest(sorted(kw)):
                self.assertEqual(self.tool(**kw), 2)
                self.assertIn('NOT STARTED: nothing written', self.said)
                self.assertFalse(os.path.exists(os.path.join(recorded, SHA[:12])))          # tearDown: the recorded tree is unchanged
        self.assertTrue(any('inside a post-seal directory' in x or 'post-seal outputs' in x or 'recorded outputs' in x for x in self.said), self.said)
        open(os.path.join(self.d, 'OTHER-LEDGER.jsonl'), 'w').close()           # a driver ledger beside the replay root
        self.assertEqual(self.tool(), 2)
        self.assertTrue(any('inside recorded outputs' in x for x in self.said), self.said)
        self.assertFalse(os.path.exists(self.root))
        os.remove(os.path.join(self.d, 'OTHER-LEDGER.jsonl'))

    def test_with_a_recorded_directory_the_content_is_compared(self):
        self.recorded_tree()
        self.assertEqual(self.tool(recorded=self.recorded), 0, self.said)
        r = self.record()
        self.assertEqual((r['comparison']['verdict'], r['comparison']['unexplained_count'], r['comparison']['missing']), ('CONTENT_REPRODUCED', 0, 0))
        self.assertEqual(r['comparison']['produced_by'], {'recorded': 'a' * 40, 'replay': SHA})
        with open(os.path.join(self.out, 'REPLAY-COMPARISON.json')) as f:
            self.assertEqual(json.load(f)['verdict'], 'CONTENT_REPRODUCED')

    def test_a_replay_whose_content_differs_is_not_a_success(self):
        self.recorded_tree()

        def change():
            p = os.path.join(self.out, 'run', trc.EP, 'models', 'scores', 'sc-1_M4.json')
            with open(p) as f:
                d = json.load(f)
            d['verdict'] = 'ANOMALOUS'
            with open(p, 'w') as f:
                json.dump(d, f)

        self.assertEqual(self.tool(recorded=self.recorded, step=self.stub(between=change)), 1)
        self.assertEqual(self.record()['comparison']['verdict'], 'CONTENT_DIFFERS')

    # ---- the M5 gate state (SHADOW-only adoption of 2026-11-24)
    def obs_path(self, root):
        return os.path.join(root, 'run', trc.EP, 'models', 'observability.json')

    def set_m5(self, root, parity='M5_SHADOW_COMPUTATIONAL_PARITY (SHADOW scoring only; synthetic computational agreement', scored=1):
        with open(self.obs_path(root)) as f:
            d = json.load(f)
        for sid in rc.M5_STREAMS:
            d['streams'][sid] = {'parity': parity, 'status_counts': {'SCORED': scored, 'NOT_SCOREABLE': 0}}
        with open(self.obs_path(root), 'w') as f:
            json.dump(d, f)

    def env_seen(self):
        """A step runner that also records the gate variable each step ran under."""
        base, self.env = self.stub(), []

        def step(name, argv, log, timeout_s):
            self.env.append(os.environ.get(rc.M5_GATE_ENV))
            return base(name, argv, log, timeout_s)
        return step

    def test_the_gate_variable_is_the_models_own(self):
        sys.path.insert(0, os.path.join(rc.REPO, 'apps', 'odys-models'))
        from odys_models import parity
        self.assertEqual((rc.M5_GATE_ENV, rc.M5_GATE_CLOSED), (parity.M5_SC_REPLAY_ENV, parity.M5_SC_REPLAY_CLOSED))

    def test_a_pre_adoption_recording_is_identified_and_a_current_replay_of_it_is_reproduced_or_labelled(self):
        self.recorded_tree()
        st, just = rc.m5_gate_state(os.path.join(self.recorded, 'run'))
        self.assertEqual(st, 'CLOSED_PRE_ADOPTION')
        self.assertEqual(len(just[0]['sha256']), 64)
        # current mode never closes the class, even when the variable is set around the tool
        os.environ[rc.M5_GATE_ENV] = rc.M5_GATE_CLOSED
        self.addCleanup(os.environ.pop, rc.M5_GATE_ENV, None)
        self.assertEqual(self.tool(recorded=self.recorded, step=self.env_seen()), 0, self.said)
        self.assertEqual(self.env, [None] * 2)
        self.assertEqual(os.environ.get(rc.M5_GATE_ENV), rc.M5_GATE_CLOSED, 'the caller\'s environment is restored')
        r = self.record()
        self.assertEqual((r['m5_gate']['mode'], r['m5_gate']['recorded_state'], r['m5_gate']['replay_state'], r['historical_reproduction']),
                         ('CURRENT', 'CLOSED_PRE_ADOPTION', 'CLOSED_PRE_ADOPTION', True))

    def test_a_current_replay_with_the_class_open_is_cross_version_never_historical(self):
        self.recorded_tree()
        self.assertEqual(self.tool(recorded=self.recorded, step=self.stub(between=lambda: self.set_m5(self.out))), 1)
        r = self.record()
        self.assertEqual((r['m5_gate']['recorded_state'], r['m5_gate']['replay_state'], r['historical_reproduction']),
                         ('CLOSED_PRE_ADOPTION', 'SHADOW_ADOPTED', False))
        self.assertEqual(r['comparison']['verdict'], 'CONTENT_DIFFERS')
        self.assertTrue(any('historical reproduction: NO' in x for x in self.said))

    def test_the_recorded_mode_closes_the_class_only_for_its_steps_and_records_why(self):
        self.recorded_tree()
        self.assertEqual(self.tool(recorded=self.recorded, m5_gate='recorded', step=self.env_seen()), 0, self.said)
        self.assertEqual(self.env, [rc.M5_GATE_CLOSED] * 2)
        self.assertIsNone(os.environ.get(rc.M5_GATE_ENV))
        g = self.record()['m5_gate']
        self.assertEqual((g['mode'], g['closed_by_replay'], g['recorded_state'], g['replay_state']), ('RECORDED', True, 'CLOSED_PRE_ADOPTION', 'CLOSED_PRE_ADOPTION'))
        self.assertTrue(g['meaning'].startswith('HISTORICAL_COMPATIBILITY'))
        self.assertEqual(g['justification'][0]['m5_parity'], {'M5-D01': 'GOLDEN_VECTOR_PARITY_UNVERIFIED', 'M5-D02': 'GOLDEN_VECTOR_PARITY_UNVERIFIED'})

    def test_the_recorded_mode_refuses_without_an_identifiable_recorded_state(self):
        self.assertEqual(self.tool(m5_gate='recorded'), 2)                     # no --recorded
        self.assertFalse(os.path.exists(self.out))
        trc.tree(self.recorded, 'a' * 40, '2026-11-20T16:30:00Z', 'a1' * 32)
        with open(self.obs_path(self.recorded)) as f:
            d = json.load(f)
        d['streams']['M5-D01']['status_counts']['SCORED'] = 3                  # GOLDEN_VECTOR_PARITY_UNVERIFIED yet scored: not one state
        with open(self.obs_path(self.recorded), 'w') as f:
            json.dump(d, f)
        self.settle()
        self.assertEqual(self.tool(recorded=self.recorded, m5_gate='recorded'), 2)
        self.assertFalse(os.path.exists(self.out))
        self.assertTrue(any('not one identifiable state' in x for x in self.said))

    def test_the_recorded_mode_fails_when_the_replay_does_not_show_the_recorded_state(self):
        self.recorded_tree()
        self.assertEqual(self.tool(recorded=self.recorded, m5_gate='recorded', step=self.stub(between=lambda: self.set_m5(self.out))), 3)
        r = self.record()
        self.assertEqual(r['status'], 'STEP_FAILED')
        self.assertIn('did not reproduce the recorded M5 gate state', r['m5_gate']['problem'])
        self.assertFalse(r['historical_reproduction'])

    def test_a_replay_that_lacks_a_recorded_file_is_incomplete(self):
        self.recorded_tree()
        gone = lambda: os.remove(os.path.join(self.out, 'run', 'CAMPAIGN-SCORECARD.json'))   # noqa: E731
        self.assertEqual(self.tool(recorded=self.recorded, step=self.stub(between=gone)), 3)
        self.assertEqual(self.record()['comparison']['verdict'], 'INCOMPLETE')


class RunStep(unittest.TestCase):
    def test_a_step_log_is_private_and_a_timeout_is_not_a_success(self):
        import tempfile
        d = tempfile.mkdtemp(prefix='replay-step-')
        try:
            rcode, last = rc.run_step('x', [sys.executable, '-I', '-c', 'print("first"); print("SYNTHETIC last line")'], os.path.join(d, 'x.log'), 30)
            self.assertEqual((rcode, last), (0, 'SYNTHETIC last line'))
            self.assertEqual(stat.S_IMODE(os.stat(os.path.join(d, 'x.log')).st_mode), 0o600)
            rcode, _ = rc.run_step('y', [sys.executable, '-I', '-c', 'import sys; sys.exit(7)'], os.path.join(d, 'y.log'), 30)
            self.assertEqual(rcode, 7)
            rcode, last = rc.run_step('z', [sys.executable, '-I', '-c', 'import time; print("started", flush=True); time.sleep(60)'],
                                      os.path.join(d, 'z.log'), 1)
            self.assertEqual((rcode, last), ('TIMEOUT', 'started'))
            with self.assertRaises(FileExistsError):
                rc.run_step('x', [sys.executable, '-I', '-c', 'pass'], os.path.join(d, 'x.log'), 30)
        finally:
            __import__('shutil').rmtree(d)


class Checkout(unittest.TestCase):
    def test_untracked_files_make_a_checkout_unclean(self):
        import shutil
        import subprocess
        import tempfile
        d = tempfile.mkdtemp(prefix='replay-git-')
        try:
            g = lambda *a: subprocess.run(['git', '-C', d, '-c', 'user.name=t', '-c', 'user.email=t@invalid'] + list(a), check=True, capture_output=True)  # noqa: E731
            g('init', '-q')
            open(os.path.join(d, 'a'), 'w').close()
            g('add', 'a')
            g('commit', '-q', '-m', 'a')
            head, dirty = rc.clean_checkout(d)
            self.assertEqual((len(head), dirty), (40, []))
            open(os.path.join(d, 'b'), 'w').close()
            self.assertEqual(rc.clean_checkout(d)[1], ['?? b'])
        finally:
            shutil.rmtree(d)


if __name__ == '__main__':
    unittest.main(verbosity=0)
