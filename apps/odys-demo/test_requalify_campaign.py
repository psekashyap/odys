"""Tests of apps/odys-demo/requalify_campaign.py on the SYNTHETIC fixture store of test_episode_science_step. No lab store is read.

    python3 -I -B apps/odys-demo/test_requalify_campaign.py

The fixture campaign record holds an INVALID episode (f01) and a VALID-shaped one (f05), each with a small sealed stage.
"""
import fcntl
import hashlib
import json
import os
import shutil
import stat
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import requalify_campaign as rq  # noqa: E402
import test_episode_science_step as tss  # noqa: E402

SHA = 'f' * 40
EID = {'f01': 'ep-' + '1' * 20, 'f05': 'ep-' + '0' * 20}


def sha(p):
    with open(p, 'rb') as f:
        return hashlib.sha256(f.read()).hexdigest()


class Fixture(unittest.TestCase):
    def setUp(self):
        tss.Step.setUp(self)                                   # the SYNTHETIC store: self.d, self.store, self.campaign
        self.base = os.path.join(self.store, 'factory', 'R', 'campaign', 'episodes')
        self.rd = {f: os.path.join(self.base, f, 'a1', 'run') for f in EID}
        self.seal = {}
        for fam, rd in self.rd.items():
            st = os.path.join(rd, 'state')
            os.makedirs(st)
            with open(os.path.join(st, 'experiment.log'), 'w') as f:
                f.write('SYNTHETIC stage of %s\n' % fam)
            self.write_seal(fam, '%s  experiment.log\n' % sha(os.path.join(st, 'experiment.log')))
        self.write_campaign()
        open(os.path.join(self.store, 'WRITER.lock'), 'w').close()
        self.ledger_dir = os.path.join(self.d, 'live-shadow')
        self.recorded = os.path.join(self.ledger_dir, 'c-synthetic')
        os.makedirs(os.path.join(self.recorded, 'episode-science'))
        with open(os.path.join(self.recorded, 'episode-science', 'EPISODE-SCIENCE-STEP.json'), 'w') as f:
            json.dump({'fixture': 'SYNTHETIC', 'status': 'MISSING', 'error': 'dataset_provider rc 1'}, f)
        self.root = os.path.join(self.d, 'requalify')
        self.hold = os.path.join(self.d, 'no-hold')
        os.environ['HOLD_FILES'] = self.hold
        self.settle()

    def tearDown(self):
        os.environ.pop('HOLD_FILES', None)
        self.assertEqual(tss.digest(self.recorded), self.recorded_before, 'the recorded post-seal directory must never be written')
        tss.Step.tearDown(self)                                # also asserts the store was never written

    def settle(self):
        """The fixture is as the test wants it: from here on nothing may write to the store or the recorded directory."""
        self.before = tss.digest(self.store)
        self.recorded_before = tss.digest(self.recorded)

    def write_seal(self, fam, body):
        """A stage seal, and the lifecycle record naming its digest (as lifecycle.Run records evidence.sealed.sha256)."""
        sums = os.path.join(self.rd[fam], 'state', 'SHA256SUMS')
        with open(sums, 'w') as f:
            f.write(body)
        self.seal[fam] = sha(sums)
        lc = os.path.join(self.base, fam, 'a1', 'lifecycle', 'EPISODE.json')
        with open(lc) as f:
            x = json.load(f)
        x['evidence'] = {'sealed': {'status': 'OK', 'sha256': self.seal[fam]}}
        with open(lc, 'w') as f:
            json.dump(x, f)

    def write_campaign(self, status='COMPLETE', f05_attempt_result='PASS', f01_evidence='executed', f05_run_dir=None):
        with open(self.campaign, 'w') as f:
            json.dump({'fixture': 'SYNTHETIC', 'campaign_id': 'c-synthetic', 'status': status, 'episodes': [
                {'key': 'f01', 'attempts': [{'episode_id': EID['f01'], 'result': 'FAIL', 'run_dir': self.rd['f01'],
                                             'evidence': {'episode_result': {'result': 'INVALID_EPISODE'}} if f01_evidence else None}]},
                {'key': 'f05', 'attempts': [{'episode_id': EID['f05'], 'result': f05_attempt_result, 'run_dir': f05_run_dir or self.rd['f05'],
                                             'evidence': {'episode_result': {'result': 'VALID_EPISODE'}}}]}]}, f)

    def tool(self, **kw):
        argv = ['--source-sha', kw.get('sha', SHA), '--out-root', kw.get('root', self.root), '--reason', kw.get('reason', 'D2-GO-PARSER'),
                '--store', self.store]
        argv += ['--ledger', kw['ledger']] if 'ledger' in kw else ['--campaign', kw.get('campaign', self.campaign), '--recorded', self.recorded]
        return rq.main(argv, git=kw.get('git', lambda repo: (SHA, False)), held=kw.get('held', lambda p: False),
                       step=kw.get('step'), busy=kw.get('busy', lambda: []))

    def record(self):
        with open(os.path.join(self.root, 'c-synthetic', 'D2-GO-PARSER-' + SHA[:12], 'REQUALIFICATION.json')) as f:
            return json.load(f)


class Requalify(Fixture):
    def test_new_write_once_derivation_beside_the_recorded_one(self):
        self.assertEqual(self.tool(), 0)
        out = os.path.join(self.root, 'c-synthetic', 'D2-GO-PARSER-' + SHA[:12])
        self.assertEqual(stat.S_IMODE(os.stat(os.path.join(out, 'REQUALIFICATION.json')).st_mode), 0o444)
        r = self.record()
        self.assertEqual((r['status'], r['reason'], r['source_git_sha'], r['recorded_step_unchanged'], r['inputs_stable']),
                         ('OK', 'D2-GO-PARSER', SHA, True, True))
        by = {e['lifecycle'].split('/')[4]: e for e in r['episodes']}
        self.assertEqual(sorted(by), ['f01', 'f05'])
        self.assertEqual((by['f01']['q1'], by['f01']['q2']), ('INVALID', 'REFUSE'), 'an INVALID episode is requalified as INVALID, never dropped')
        self.assertNotEqual(by['f05']['q1'], 'MISSING')
        self.assertTrue(all(e['q2'] != 'ADMIT' for e in r['episodes']), 'nothing is admitted without a prospective registration')
        self.assertEqual(r['seals_verified'], [{'episode': '%s/%s' % (f, EID[f]), 'episode_id': EID[f], 'seal_sha256': self.seal[f], 'files': 1}
                                               for f in ('f01', 'f05')], 'seals_verified is what the seal check verified, nothing else')
        self.assertEqual(r['sealed_inputs']['CAMPAIGN.json'], sha(self.campaign))
        self.assertIn('campaign:campaign/episodes/f05/a1/lifecycle/EPISODE.json', r['sealed_inputs'])
        self.assertFalse(any('/state/' in k for k in r['sealed_inputs'] if k.startswith('campaign:')), 'sealed stages are covered by their seals')
        self.assertEqual(self.tool(), 2, 'a second run into the same directory is refused')

    def test_refusals_write_nothing(self):
        other = os.path.join(self.d, 'OTHER.json')
        with open(other, 'w') as f:
            json.dump({'campaign_id': 'c-running', 'status': 'RUNNING'}, f)
        held_file = os.path.join(self.d, 'HOLD')
        cases = {'wrong commit': dict(git=lambda r: ('e' * 40, False)), 'dirty tree': dict(git=lambda r: (SHA, True)),
                 'lock held': dict(held=lambda p: True), 'lock state unknown': dict(held=lambda p: None),
                 'a running post-seal process': dict(busy=lambda: ['python3 -I -B apps/odys-demo/odys_local.py run --all']),
                 'an unreadable process table': dict(busy=lambda: None),
                 'not a campaign record of this store': dict(campaign=other), 'bad reason': dict(reason='d2 fix'), 'bad sha': dict(sha='HEAD'),
                 'inside the store': dict(root=os.path.join(self.store, 'x')), 'inside recorded': dict(root=os.path.join(self.recorded, 'x')),
                 'a host hold file': dict()}
        for name, kw in cases.items():
            with self.subTest(name):
                if name == 'a host hold file':
                    open(held_file, 'w').close()
                    os.environ['HOLD_FILES'] = held_file
                self.assertEqual(self.tool(**kw), 2)
                self.assertFalse(os.path.exists(self.root), 'nothing may be created before every check has passed')
                self.assertFalse(os.path.exists(os.path.join(self.store, 'x')))
                self.assertFalse(os.path.exists(os.path.join(self.recorded, 'x')))

    def test_no_link_or_output_root_can_put_the_derivation_into_a_protected_tree(self):
        """The containment test is on the resolved path (review finding: a lexical test let a planted link through)."""
        other = os.path.join(self.ledger_dir, 'c-other')              # another campaign's recorded directory
        os.makedirs(other)
        self.recorded_before = tss.digest(self.recorded)
        targets = {'a link at <out-root>/<campaign_id> into the store': os.path.join(self.store, 'planted'),
                   'the same link into the recorded directory': os.path.join(self.recorded, 'planted'),
                   'the same link into this repository': os.path.join(rq.REPO, 'planted-by-a-test')}
        for name, target in targets.items():
            with self.subTest(name):
                os.makedirs(self.root)
                os.symlink(target, os.path.join(self.root, 'c-synthetic'))
                self.assertEqual(self.tool(), 2, name)
                self.assertFalse(os.path.lexists(target), 'nothing may be created through the link')
                self.assertEqual(os.listdir(self.root), ['c-synthetic'])
                os.remove(os.path.join(self.root, 'c-synthetic'))
                os.rmdir(self.root)
        for name, root in (("another campaign's recorded directory", other), ('the directory that holds the recorded outputs', self.ledger_dir),
                           ('a link to that directory', os.path.join(self.d, 'link-to-live-shadow'))):
            with self.subTest(name):
                if name.startswith('a link'):
                    os.symlink(self.ledger_dir, root)
                self.assertEqual(self.tool(root=root), 2, name)
                self.assertEqual(os.listdir(other), [])
        self.assertEqual(sorted(os.listdir(self.ledger_dir)), ['c-other', 'c-synthetic'])

    def test_the_output_root_is_never_another_store_another_drivers_ledgers_or_a_post_seal_directory(self):
        """The shared rule for outputs and the layout rule, each alone: --recorded names none of these places."""
        store2, other, post = os.path.join(self.d, 'elsewhere', 'store2'), os.path.join(self.d, 'other-driver'), os.path.join(self.d, 'kept-elsewhere')
        os.makedirs(store2)
        open(os.path.join(store2, 'WRITER.lock'), 'w').close()
        os.makedirs(other)
        open(os.path.join(other, 'OTHER-LEDGER.jsonl'), 'w').close()
        os.makedirs(os.path.join(post, 'c-synthetic', 'run'))               # <root>/<campaign id>/ is itself a post-seal directory
        for name, root in (('another store', os.path.join(store2, 'out')), ("another driver's ledger directory", os.path.join(other, 'out')),
                           ('a root whose campaign directory is a post-seal directory', post)):
            with self.subTest(name):
                self.assertEqual(self.tool(root=root), 2, name)
        self.assertEqual(os.listdir(store2), ['WRITER.lock'])
        self.assertEqual(os.listdir(other), ['OTHER-LEDGER.jsonl'])
        self.assertEqual(os.listdir(os.path.join(post, 'c-synthetic')), ['run'])

    def test_what_is_verified_is_exactly_what_is_derived(self):
        """The step derives every lifecycle record on disk; none may exist that the seal check did not cover (review finding)."""
        def extra_lifecycle():
            d = os.path.join(self.base, 'f09', 'a1', 'lifecycle')
            os.makedirs(d)
            shutil.copy(os.path.join(self.base, 'f05', 'a1', 'lifecycle', 'EPISODE.json'), d)

        def never_started_but_staged():
            self.write_campaign(f01_evidence=None)

        def shared_run_dir():
            self.write_campaign(f05_run_dir=self.rd['f01'])

        def unlisted_file():
            with open(os.path.join(self.rd['f05'], 'state', 'extra.json'), 'w') as f:
                f.write('{}')

        def link_in_stage():
            os.symlink(self.campaign, os.path.join(self.rd['f05'], 'state', 'link.json'))

        def other_stage_dir():
            lc = os.path.join(self.base, 'f05', 'a1', 'lifecycle', 'EPISODE.json')
            with open(lc) as f:
                x = json.load(f)
            x['evidence']['sealed']['stage_dir'] = os.path.join(self.rd['f01'], 'state')
            with open(lc, 'w') as f:
                json.dump(x, f)

        cases = [('a lifecycle record on disk that the campaign record does not own', extra_lifecycle, 'belongs to no executed attempt', lambda: shutil.rmtree(os.path.join(self.base, 'f09'))),
                 ('an attempt recorded as never started that left a stage', never_started_but_staged, 'recorded as never started', self.write_campaign),
                 ("an attempt whose run_dir is a sibling's", shared_run_dir, 'name the same run_dir', self.write_campaign),
                 ('a file in the stage that the seal does not list', unlisted_file, 'the seal does not list: extra.json', lambda: os.remove(os.path.join(self.rd['f05'], 'state', 'extra.json'))),
                 ('a symlink in the stage', link_in_stage, 'a symlink in the sealed stage: link.json', lambda: os.remove(os.path.join(self.rd['f05'], 'state', 'link.json'))),
                 ('a lifecycle record that seals another stage', other_stage_dir, 'seals another stage directory', lambda: self.write_seal('f05', '%s  experiment.log\n' % sha(os.path.join(self.rd['f05'], 'state', 'experiment.log'))))]
        for name, arrange, why, undo in cases:
            with self.subTest(name):
                arrange()
                self.settle()
                said = []
                code, rec, refused = rq.requalify(SHA, 'D2-GO-PARSER', self.store, self.campaign, self.recorded, self.root, lambda p: False, lambda: [], None, log=said.append)
                self.assertEqual((code, rec), (2, None), name)
                self.assertIn(why, refused)
                self.assertFalse(os.path.exists(self.root))
                undo()
        self.settle()
        self.assertEqual(self.tool(), 0, 'and the repaired fixture is accepted again')

    def test_an_input_that_changes_during_the_run_voids_the_derivation(self):
        """Review finding: a sealed file, a store record or a campaign record changed during the run went unnoticed."""
        def changing(what):
            def step(args):
                o = args[args.index('--out') + 1]
                os.makedirs(o)
                with open(os.path.join(o, 'EPISODE-SCIENCE-STEP.json'), 'w') as f:
                    json.dump({'fixture': 'SYNTHETIC', 'status': 'OK', 'episodes': [{'lifecycle': 'x', 'q1': 'INVALID', 'q2': 'REFUSE'}] * 2}, f)
                what()
            return step

        def sealed_file():
            with open(os.path.join(self.rd['f05'], 'state', 'experiment.log'), 'a') as f:
                f.write('appended after the evaluator read it\n')

        def go_record():
            os.makedirs(os.path.join(self.store, 'approved'), exist_ok=True)
            with open(os.path.join(self.store, 'approved', 'GO-SYNTHETIC-APPEARED.json'), 'w') as f:
                f.write('{}')

        def campaign_file():
            with open(os.path.join(os.path.dirname(self.campaign), 'EVENTS.jsonl'), 'a') as f:
                f.write('{}\n')

        for n, (name, what, why) in enumerate((('a sealed file', sealed_file, 'a sealed stage no longer verifies'),
                                               ('a GO record appearing in approved/', go_record, 'store:approved/GO-SYNTHETIC-APPEARED.json'),
                                               ('a record of the campaign', campaign_file, 'campaign:campaign/EVENTS.jsonl'))):
            with self.subTest(name):
                self.root = os.path.join(self.d, 'requalify-%d' % n)
                self.assertEqual(self.tool(step=changing(what)), 1, name)
                r = self.record()
                self.assertEqual((r['status'], r['inputs_stable']), ('INPUTS_NOT_STABLE', False))
                self.assertIn(why, ' '.join(r['instability']))
                if name == 'a sealed file':                    # repair the stage for the next case
                    with open(os.path.join(self.rd['f05'], 'state', 'experiment.log'), 'w') as f:
                        f.write('SYNTHETIC stage of f05\n')
        self.settle()

    def test_an_empty_hold_variable_does_not_disable_the_hold(self):
        open(os.path.join(self.store, 'STOP'), 'w').close()
        self.settle()
        os.environ['HOLD_FILES'] = ''
        self.assertEqual(rq.hold_files(self.store)[-1], os.path.join(self.store, 'STOP'))
        self.assertEqual(self.tool(), 2)
        self.assertFalse(os.path.exists(self.root))

    def test_a_step_that_raises_or_reports_too_few_episodes_is_never_ok(self):
        def raises(args):
            raise RuntimeError('SYNTHETIC failure inside the step')

        def too_few(args):
            o = args[args.index('--out') + 1]
            os.makedirs(o)
            with open(os.path.join(o, 'EPISODE-SCIENCE-STEP.json'), 'w') as f:
                json.dump({'fixture': 'SYNTHETIC', 'status': 'OK', 'episodes': []}, f)

        self.assertEqual(self.tool(step=raises), 3)
        r = self.record()
        self.assertEqual((r['status'], r['error']), ('MISSING', 'the step raised RuntimeError: SYNTHETIC failure inside the step'))
        self.root = os.path.join(self.d, 'requalify-2')
        self.assertEqual(self.tool(step=too_few), 3)
        r = self.record()
        self.assertEqual((r['status'], r['error']), ('MISSING', 'the step reported 0 episode(s) for 2 sealed, executed attempt(s)'))

    def test_complete_in_the_record_is_not_enough(self):
        cases = [('status RUNNING', lambda: self.write_campaign(status='RUNNING')),
                 ('an attempt that has not ended', lambda: self.write_campaign(f05_attempt_result=None)),
                 ('an executed attempt without a seal', lambda: (self.write_campaign(), os.remove(os.path.join(self.rd['f05'], 'state', 'SHA256SUMS')))),
                 ('an executed attempt without a lifecycle record', lambda: os.remove(os.path.join(self.base, 'f01', 'a1', 'lifecycle', 'EPISODE.json')))]
        for name, arrange in cases:                            # each case adds to the damage of the one before
            with self.subTest(name):
                arrange()
                self.settle()
                self.assertEqual(self.tool(), 2)
                self.assertFalse(os.path.exists(self.root), 'an unfinished or unsealed attempt is never qualified')

    def test_a_seal_that_does_not_verify_is_refused(self):
        log = os.path.join(self.rd['f05'], 'state', 'experiment.log')
        good = '%s  experiment.log\n' % sha(log)
        cases = [('a sealed file changed after sealing', lambda: open(log, 'a').write('tampered\n')),
                 ('the lifecycle record names another seal', lambda: (open(log, 'w').write('SYNTHETIC stage of f05\n'), self.write_seal('f05', good),
                                                                    open(os.path.join(self.rd['f05'], 'state', 'SHA256SUMS'), 'a').write('\n'))),
                 ('a seal line that leaves the stage', lambda: self.write_seal('f05', good + '%s  ../../../../../CAMPAIGN.json\n' % sha(self.campaign))),
                 ('a seal that lists nothing', lambda: self.write_seal('f05', '\n'))]
        for name, arrange in cases:
            with self.subTest(name):
                arrange()
                self.settle()
                self.assertEqual(self.tool(), 2)
                self.assertFalse(os.path.exists(self.root))
        self.write_seal('f05', good)                           # and the repaired fixture is accepted again
        self.settle()
        self.assertEqual(self.tool(), 0)

    def test_a_writer_appearing_during_the_run_voids_the_derivation(self):
        states = iter([False, True])                           # free before, held after
        self.assertEqual(self.tool(held=lambda p: next(states)), 1)
        r = self.record()
        self.assertEqual((r['status'], r['inputs_stable']), ('INPUTS_NOT_STABLE', False))
        self.assertIn('writer lock', r['instability'][0])

    def test_a_process_starting_during_the_run_voids_the_derivation(self):
        seen = iter([[], ['python3 apps/odys-demo/live_campaign.py']])
        self.assertEqual(self.tool(busy=lambda: next(seen)), 1)
        self.assertEqual(self.record()['status'], 'INPUTS_NOT_STABLE')

    def test_a_step_that_stays_missing_is_reported_as_missing(self):
        def step(args):                                        # the provider failed again: the step records MISSING, as it must
            o = args[args.index('--out') + 1]
            os.makedirs(o)
            with open(os.path.join(o, 'EPISODE-SCIENCE-STEP.json'), 'w') as f:
                json.dump({'fixture': 'SYNTHETIC', 'status': 'MISSING', 'error': 'dataset_provider rc 1', 'episodes': [
                    {'lifecycle': 'factory/R/campaign/episodes/f05/a1/lifecycle/EPISODE.json', 'episode_id': None, 'q1': 'MISSING', 'q2': 'MISSING'}]}, f)

        self.assertEqual(self.tool(step=step), 3)
        r = self.record()
        self.assertEqual((r['status'], r['episodes'][0]['q1'], r['episodes'][0]['q2']), ('MISSING', 'MISSING', 'MISSING'))

    def test_only_a_seal_that_verified_completely_is_listed_as_verified(self):
        with open(os.path.join(self.rd['f05'], 'state', 'experiment.log'), 'a') as f:
            f.write('tampered\n')
        self.settle()
        with open(self.campaign) as f:
            c = json.load(f)
        verified = []
        why = rq.seal_problems(c, None, verified)
        self.assertEqual(len(why), 1)
        self.assertEqual([v['episode_id'] for v in verified], [EID['f01']], 'the tampered stage is not among the verified seals')

    def test_an_untracked_file_makes_the_checkout_unclean(self):
        import subprocess
        import tempfile
        d = tempfile.mkdtemp(prefix='rq-git-')
        try:
            g = lambda *a: subprocess.run(['git', '-C', d, '-c', 'user.name=t', '-c', 'user.email=t@invalid'] + list(a), check=True, capture_output=True)  # noqa: E731
            g('init', '-q')
            open(os.path.join(d, 'a'), 'w').close()
            g('add', 'a')
            g('commit', '-q', '-m', 'a')
            self.assertIs(rq.git_state(d)[1], False)
            open(os.path.join(d, 'untracked.py'), 'w').close()
            self.assertIs(rq.git_state(d)[1], True)
        finally:
            shutil.rmtree(d)

    def test_lock_is_read_never_taken(self):
        lock = os.path.join(self.store, 'WRITER.lock')
        if rq.lock_held(lock) is None:
            self.skipTest('/proc/locks is not readable here')
        self.assertIs(rq.lock_held(lock), False)
        fd = os.open(lock, os.O_RDONLY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX)
            self.assertIs(rq.lock_held(lock), True)
        finally:
            os.close(fd)
        self.assertIs(rq.lock_held(lock), False)


class PostSealNames(unittest.TestCase):
    def test_the_identity_hashes_the_records_episode_science_reads(self):
        sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), 'ops', 'factory', 'v2', 'tools'))
        import episode_science
        self.assertEqual(rq.POST_SEAL_NAMES, episode_science.POST_SEAL_NAMES)


class Ledger(Fixture):
    """A driver campaign that launched three scenarios out of five and then STOPPED."""

    def ledger(self, terminal=True, f05_seal=None, name='SYNTHETIC-LEDGER.jsonl'):
        ep = lambda fam, result: {'key': fam, 'episode_id': EID[fam], 'episode_result': result, 'result': 'PASS' if result == 'VALID_EPISODE' else 'FAIL',  # noqa: E731
                                  'cleanup': 'CLEAN', 'seal_sha256': f05_seal if fam == 'f05' and f05_seal else self.seal[fam]}
        events = [{'event': 'CAMPAIGN_START', 'at': '2026-11-20T14:48:39Z', 'mode': 'follow-on', 'frozen_odys': 'a' * 40,
                   'scenarios': ['F05', 'F01', 'F09', 'IC-1', 'QW-1v2']},
                  {'event': 'SCENARIO', 'scenario': 'F05', 'outcome': 'EXECUTED', 'status': 'COMPLETE', 'campaign_id': 'c-synthetic',
                   'campaign_record': self.campaign, 'guard_breaching_ticks': {'f05': 1}, 'global_stop': ['guard breaching ticks f05 = 1'],
                   'episodes': [ep('f01', 'INVALID_EPISODE'), ep('f05', 'VALID_EPISODE')]},
                  {'event': 'ODYS_POST_SEAL', 'scenario': 'F05', 'rc': 0},
                  {'event': 'SCENARIO', 'scenario': 'F01', 'outcome': 'EXECUTED', 'status': 'COMPLETE', 'campaign_id': 'c-blocked',
                   'campaign_record': os.path.join(self.store, 'factory', 'B', 'campaign', 'CAMPAIGN.json'),
                   'episodes': [{'key': 'f01', 'episode_id': 'ep-' + '2' * 20, 'episode_result': None, 'result': 'BLOCKED', 'seal_sha256': None,
                                 'reasons': ['run refused: execution preflight REFUSED (no GO written, nothing started)']}]}]
        if terminal:
            events.append({'event': 'CAMPAIGN_STOP', 'at': '2026-11-20T18:25:35Z', 'reason': ['guard breaching ticks f05 = 1']})
        p = os.path.join(self.ledger_dir, name)
        with open(p, 'w') as f:
            f.write(''.join(json.dumps(e) + '\n' for e in events))
        return p

    def index(self, ledger_name='SYNTHETIC-LEDGER'):
        p = os.path.join(self.root, 'REQUALIFICATION-INDEX.%s.D2-GO-PARSER-%s.json' % (ledger_name, SHA[:12]))
        self.assertEqual(stat.S_IMODE(os.stat(p).st_mode), 0o444)
        with open(p) as f:
            text = f.read()
        return json.loads(text), text

    def test_sealed_episodes_of_a_stopped_campaign_are_requalified_and_the_stop_is_kept(self):
        led = self.ledger()
        self.settle()
        self.assertEqual(self.tool(ledger=led), 0)
        ix, text = self.index()
        self.assertEqual(ix['driver_campaign']['terminal_event'],
                         {'event': 'CAMPAIGN_STOP', 'at': '2026-11-20T18:25:35Z', 'reason': ['guard breaching ticks f05 = 1']})
        self.assertEqual(ix['driver_campaign']['produced_by_odys_commit'], 'a' * 40, 'the commit that produced the episodes is kept')
        self.assertEqual(ix['requalified_by'], {'source_git_sha': SHA, 'reason': 'D2-GO-PARSER'})
        self.assertEqual(ix['scenarios_never_launched'], ['F09', 'IC-1', 'QW-1v2'])
        self.assertEqual(ix['ledger']['sha256'], sha(led))
        self.assertNotIn('CAMPAIGN_COMPLETE', text)
        self.assertNotIn('status', ix)
        self.assertNotIn('status', ix['driver_campaign'], 'the index never gives the stopped campaign a status of its own')
        f05, f01 = ix['scenarios']
        self.assertEqual((f05['class'], f05['requalification']['status'], f05['factory']['guard_breaching_ticks']), ('SEALED', 'OK', {'f05': 1}))
        by = {e['lifecycle'].split('/')[4]: (e['q1'], e['q2']) for e in f05['requalification']['episodes']}
        self.assertEqual(by['f01'], ('INVALID', 'REFUSE'))
        self.assertNotIn(by['f05'][1], ('ADMIT', 'MISSING'))
        self.assertEqual((f01['class'], f01['requalification']), ('NO_SEALED_EPISODE', None), 'a launch refused before its world is never qualified')
        self.assertEqual(sha(os.path.join(self.root, 'c-synthetic', 'D2-GO-PARSER-' + SHA[:12], 'REQUALIFICATION.json')), f05['requalification']['record_sha256'])
        self.assertEqual(self.tool(ledger=led), 2, 'the index is write-once')

    def test_the_ledger_must_name_this_campaign_and_only_episodes_it_executed(self):
        """Review finding: a ledger naming another campaign id, or a sealed episode the record does not hold, was accepted."""
        led = self.ledger()
        with open(led) as f:
            events = [json.loads(x) for x in f]
        for n, (name, change, why) in enumerate((
                ('another campaign id', lambda e: e.update(campaign_id='c-other'), 'the ledger names campaign c-other for this record'),
                ('a sealed episode the record does not hold', lambda e: e['episodes'].append(
                    {'key': 'f09', 'episode_id': 'ep-' + '9' * 20, 'episode_result': 'VALID_EPISODE', 'result': 'PASS', 'seal_sha256': 'a' * 64}),
                 'which is not an executed attempt of this campaign record'))):
            with self.subTest(name):
                ev = json.loads(json.dumps(events))
                change(ev[1])
                p = os.path.join(self.ledger_dir, 'LEDGER-%d.jsonl' % n)
                with open(p, 'w') as f:
                    f.write(''.join(json.dumps(e) + '\n' for e in ev))
                if name == 'another campaign id':
                    os.makedirs(os.path.join(self.ledger_dir, 'c-other'))
                self.settle()
                self.assertEqual(self.tool(ledger=p), 3, name)
                ix, _ = self.index('LEDGER-%d' % n)
                self.assertEqual((ix['scenarios'][0]['class'], ix['scenarios'][0]['requalification']), ('REFUSED', None))
                self.assertIn(why, ix['scenarios'][0]['why_not_requalified'])
                self.assertFalse(os.path.exists(os.path.join(self.root, 'c-synthetic')), 'nothing is requalified for a ledger row that does not match its record')

    def test_the_index_is_never_written_beside_the_ledger(self):
        led = self.ledger()
        self.settle()
        before = sorted(os.listdir(self.ledger_dir))
        self.assertEqual(self.tool(ledger=led, root=self.ledger_dir), 2)
        self.assertEqual(sorted(os.listdir(self.ledger_dir)), before)

    def test_a_ledger_whose_launches_sealed_nothing_is_indexed_and_requalifies_nothing(self):
        p = os.path.join(self.ledger_dir, 'BLOCKED-LEDGER.jsonl')
        with open(p, 'w') as f:
            f.write(''.join(json.dumps(e) + '\n' for e in (
                {'event': 'CAMPAIGN_START', 'at': '2026-11-19T05:32:04Z', 'mode': 'follow-on', 'frozen_odys': 'b' * 40, 'scenarios': ['F01', 'F05']},
                {'event': 'SCENARIO', 'scenario': 'F01', 'outcome': 'EXECUTED', 'status': 'COMPLETE', 'campaign_id': 'c-blocked', 'campaign_record': self.campaign,
                 'episodes': [{'key': 'f01', 'episode_id': 'ep-' + '2' * 20, 'result': 'BLOCKED', 'seal_sha256': None, 'episode_result': None}]},
                {'event': 'CAMPAIGN_STOP', 'at': '2026-11-19T05:34:35Z', 'reason': ['guard breaching ticks f01 = None']})))
        self.settle()
        self.assertEqual(self.tool(ledger=p), 0)
        ix, _ = self.index('BLOCKED-LEDGER')
        self.assertEqual(([r['class'] for r in ix['scenarios']], ix['scenarios_never_launched'], ix['driver_campaign']['terminal_event']['event']),
                         (['NO_SEALED_EPISODE'], ['F05'], 'CAMPAIGN_STOP'))
        self.assertFalse(os.path.exists(os.path.join(self.root, 'c-blocked')), 'a launch refused before its world is never qualified')

    def test_a_ledger_without_its_terminal_event_is_refused(self):
        led = self.ledger(terminal=False)
        self.settle()
        self.assertEqual(self.tool(ledger=led), 2)
        self.assertFalse(os.path.exists(self.root))

    def test_a_seal_other_than_the_one_the_ledger_recorded_is_not_requalified(self):
        led = self.ledger(f05_seal='0' * 64)
        self.settle()
        self.assertEqual(self.tool(ledger=led), 3)
        ix, _ = self.index()
        row = ix['scenarios'][0]
        self.assertEqual((row['class'], row['requalification']), ('REFUSED', None))
        self.assertIn('the ledger names seal', row['why_not_requalified'])
        self.assertFalse(os.path.exists(os.path.join(self.root, 'c-synthetic')))


if __name__ == '__main__':
    unittest.main(verbosity=1)
