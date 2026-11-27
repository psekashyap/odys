"""Hermetic tests of pilot_gate.py and live_campaign.py's plan refusals (temporary HOME; never the real store or a cluster).

pilot_fixture() builds what `live_campaign.py --mode pilot` leaves behind after a clean F03 pilot (pilot_gate.PILOT): the pilot
ledger at the pins-bound path under HOME and a sealed-record directory (RESULT.json, campaign/CAMPAIGN.json, SUITE-SCORECARD.md) that
live_campaign.assess re-reads. Each negative case breaks exactly one condition.
"""
import glob
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest

sys.dont_write_bytecode = True
HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import live_campaign  # noqa: E402
import pilot_gate  # noqa: E402

REV = 'c' * 40
IMG = 'sha256:' + 'd' * 64
EP = 'ep-0000000000000000test'
ATTEMPT = {'episode_id': EP, 'seed': 1, 'result': 'PASS',
           'evidence': {'episode_result': {'result': 'VALID_EPISODE'}, 'manifestation': 'OBSERVED', 'recovery': 'RECOVERED',
                        'cleanup': 'CLEAN', 'escalation': None, 'interrupted': False, 'stopped': False,
                        'surviving_descendants': [], 'failures': [], 'seal_sha256': 'e' * 64},
           'namespace_present_after': False, 'reasons': []}


def pilot_fixture(home, brain5s='on', attempt=None, ticks=0, post_rc=0, extra=(), pins=None, scen_patch=None):
    run = os.path.join(home, 'factory-store', 'factory', '20261118T000000Z')
    os.makedirs(os.path.join(run, 'campaign'))
    with open(os.path.join(run, 'RESULT.json'), 'w') as fh:
        json.dump({'result': 'COMPLETE', 'refused': []}, fh)
    with open(os.path.join(run, 'campaign', 'CAMPAIGN.json'), 'w') as fh:
        json.dump({'campaign_id': 'c-test', 'status': 'COMPLETE', 'stop_reason': None,
                   'episodes': [{'key': 'f03', 'attempts': [attempt or ATTEMPT]}]}, fh)
    with open(os.path.join(run, 'SUITE-SCORECARD.md'), 'w') as fh:
        fh.write('| Scenario | Guard breaching ticks |\n|---|---|\n| f03 | %d |\n' % ticks)
    stop, summ = live_campaign.assess(run)
    scen = dict(summ, event='SCENARIO', scenario='F03', rc=0, outcome='EXECUTED', global_stop=stop,
                pins=pins or {'REV': REV, 'IMG': IMG, 'BRAIN5S': brain5s})
    scen.update(scen_patch or {})
    recs = [{'event': 'CAMPAIGN_START', 'mode': 'pilot', 'scenarios': ['F03']}, scen,
            {'event': 'ODYS_POST_SEAL', 'scenario': 'F03', 'rc': post_rc}] + list(extra) + [{'event': 'CAMPAIGN_END'}]
    led = os.path.join(home, 'odys-work', 'live-shadow', 'PILOT-F03-%s-LEDGER.jsonl' % (pins or {}).get('REV', REV)[:12])
    os.makedirs(os.path.dirname(led), exist_ok=True)
    with open(led, 'w') as fh:
        for r in recs:
            fh.write(json.dumps(r) + '\n')
    return led, run


class Gate(unittest.TestCase):
    def setUp(self):
        self.home = os.path.realpath(tempfile.mkdtemp(prefix='pilot-gate-test-'))
        self.addCleanup(shutil.rmtree, self.home, True)
        self.old_home = os.environ.get('HOME')
        os.environ['HOME'] = self.home
        self.addCleanup(os.environ.__setitem__, 'HOME', self.old_home)

    def check(self, b5='on'):
        return pilot_gate.check(REV, IMG, b5)

    def test_clean_pilot_passes(self):
        pilot_fixture(self.home)
        ok, why = self.check()
        self.assertTrue(ok, why)

    def test_no_ledger_refused(self):
        ok, why = self.check()
        self.assertFalse(ok)
        self.assertIn('is missing', why[0])

    def test_symlinked_ledger_refused(self):
        led, _ = pilot_fixture(self.home)
        real = led + '.real'
        os.rename(led, real)
        os.symlink(real, led)
        self.assertFalse(self.check()[0])

    def test_each_broken_condition_refuses(self):
        bad_attempts = []
        for k, v in (('result', 'FAIL'),):
            a = json.loads(json.dumps(ATTEMPT)); a[k] = v; bad_attempts.append(a)
        for k, v in (('cleanup', 'DIRTY'), ('manifestation', 'NOT_OBSERVED'), ('recovery', 'NOT_RECOVERED')):
            a = json.loads(json.dumps(ATTEMPT)); a['evidence'][k] = v; bad_attempts.append(a)
        a = json.loads(json.dumps(ATTEMPT)); a['evidence']['episode_result'] = {'result': 'INVALID_EPISODE'}
        bad_attempts.append(a)
        cases = [dict(attempt=a) for a in bad_attempts] + [
            dict(ticks=1), dict(post_rc=1), dict(brain5s='off'),
            dict(pins={'REV': 'a' * 40, 'IMG': IMG, 'BRAIN5S': 'on'}),
            dict(pins={'REV': REV, 'IMG': 'sha256:' + 'f' * 64, 'BRAIN5S': 'on'}),
            dict(extra=[{'event': 'CAMPAIGN_STOP', 'reason': 'x'}]),
            dict(extra=[{'event': 'SCENARIO', 'scenario': 'F03', 'outcome': 'EXECUTED'}]),
            dict(scen_patch={'rc': 1}), dict(scen_patch={'outcome': 'NOT_EXECUTED'}),
            dict(scen_patch={'global_stop': ['x']}), dict(scen_patch={'pins': None}),
            dict(scen_patch={'episodes': []}), dict(scen_patch={'run_dir': '/nonexistent-odys-test'}),
        ]
        for c in cases:
            with self.subTest(case=c):
                shutil.rmtree(os.path.join(self.home, 'factory-store'), True)
                shutil.rmtree(os.path.join(self.home, 'odys-work'), True)
                pilot_fixture(self.home, **c)
                ok, why = self.check()
                self.assertFalse(ok, c)
                self.assertTrue(why)

    def test_sealed_record_changed_after_ledger_refuses(self):
        # the ledger says PASS, but the sealed record re-read now says otherwise
        _, run = pilot_fixture(self.home)
        cp = os.path.join(run, 'campaign', 'CAMPAIGN.json')
        c = json.load(open(cp))
        c['episodes'][0]['attempts'][0]['evidence']['cleanup'] = 'FAILED_CLEANUP'
        json.dump(c, open(cp, 'w'))
        ok, why = self.check()
        self.assertFalse(ok)
        self.assertTrue(any('re-reading' in w or 'sealed pilot record' in w for w in why), why)

    def test_cli_exit_codes(self):
        env = dict(os.environ, HOME=self.home)
        argv = [sys.executable, '-I', '-B', os.path.join(HERE, 'pilot_gate.py'), '--rev', REV, '--img', IMG, '--brain5s', 'on']
        p = subprocess.run(argv, env=env, capture_output=True, text=True)
        self.assertEqual(p.returncode, 4, p.stdout)
        self.assertIn('REFUSED:', p.stdout)
        pilot_fixture(self.home)
        p = subprocess.run(argv, env=env, capture_output=True, text=True)
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)


class CampaignPlan(unittest.TestCase):
    """live_campaign.py refuses bad plans before launching anything (sg is never reached: PATH has no sg)."""

    def setUp(self):
        self.home = os.path.realpath(tempfile.mkdtemp(prefix='campaign-plan-test-'))
        self.addCleanup(shutil.rmtree, self.home, True)

    def run_driver(self, *args):
        env = {'HOME': self.home, 'PATH': '/nonexistent-odys-test', 'LANG': 'C.UTF-8'}
        p = subprocess.run([sys.executable, '-I', '-B', os.path.join(HERE, 'live_campaign.py')] + list(args), env=env,
                           capture_output=True, text=True, timeout=60)
        return p.returncode, p.stdout + p.stderr

    def assert_not_started(self, rc, out, msg):
        self.assertEqual(rc, 2, out)
        self.assertIn('NOT STARTED', out)
        self.assertIn(msg, out)
        self.assertEqual(glob.glob(os.path.join(self.home, 'odys-work', 'live-shadow', 'PILOT-*')), [])

    def test_pilot_mode_runs_only_f03_once(self):
        for scen in (['F01'], ['F05'], ['F03', 'F01'], ['F03', 'F03']):
            with self.subTest(scen=scen):
                rc, out = self.run_driver('--mode', 'pilot', '--freeze-worktree', self.home, *scen)
                self.assert_not_started(rc, out, 'REFUSED')

    def test_pilot_mode_refuses_an_existing_pilot_ledger(self):
        rev, img, b5 = live_campaign.read_pins()   # the driver binds the pilot ledger to the pins in release_pins.conf
        pilot_fixture(self.home, pins={'REV': rev, 'IMG': img, 'BRAIN5S': b5})
        rc, out = self.run_driver('--mode', 'pilot', '--freeze-worktree', self.home, 'F03')
        self.assertEqual(rc, 2, out)
        self.assertIn('already exists: there is exactly one pilot', out)

    def test_pilot_mode_refuses_other_ledger_path(self):
        rc, out = self.run_driver('--mode', 'pilot', '--out', os.path.join(self.home, 'x.jsonl'),
                                  '--freeze-worktree', self.home, 'F03')
        self.assert_not_started(rc, out, 'pilot mode writes only the pilot ledger')

    def test_follow_on_refuses_without_pilot_and_excluded_scenarios(self):
        out_led = os.path.join(self.home, 'FOLLOW.jsonl')
        rc, out = self.run_driver('--mode', 'follow-on', '--out', out_led, '--freeze-worktree', self.home, 'F01', 'F03')
        self.assert_not_started(rc, out, 'pilot gate: ')
        for scen in ('F10', 'IC-2', 'DC-1', 'f01', 'all'):
            with self.subTest(scen=scen):
                rc, out = self.run_driver('--mode', 'follow-on', '--out', out_led, '--freeze-worktree', self.home, scen)
                self.assert_not_started(rc, out, 'not follow-on scenarios')
        rc, out = self.run_driver('--mode', 'follow-on', '--out', out_led, '--freeze-worktree', self.home, 'F01', 'F01')
        self.assert_not_started(rc, out, 'listed twice')
        self.assertFalse(os.path.exists(out_led))

    def test_pilot_ledger_is_bound_to_the_pins(self):
        # a pilot under earlier pins (the f38adc38 PILOT-F05-LEDGER.jsonl) is never read: another REV, another ledger path
        self.assertEqual(pilot_gate.PILOT, live_campaign.PILOT)
        self.assertEqual(os.path.basename(pilot_gate.default_ledger(REV)), 'PILOT-F03-%s-LEDGER.jsonl' % REV[:12])
        self.assertNotEqual(pilot_gate.default_ledger(REV), pilot_gate.default_ledger('a' * 40))
        old = os.path.join(self.home, 'odys-work', 'live-shadow', 'PILOT-F05-LEDGER.jsonl')
        os.makedirs(os.path.dirname(old))
        with open(old, 'w') as fh:
            fh.write('{}\n')
        ok, why = pilot_gate.check(REV, IMG, 'on')
        self.assertFalse(ok)
        self.assertIn('is missing', why[0])

    def use_temp_home(self):
        old = os.environ.get('HOME')
        os.environ['HOME'] = self.home
        self.addCleanup(os.environ.__setitem__, 'HOME', old)

    def test_pilot_in_progress_only_while_the_pilot_runs(self):
        self.use_temp_home()
        led = pilot_gate.default_ledger(REV)
        self.assertTrue(led.startswith(self.home + os.sep))
        self.assertFalse(pilot_gate.pilot_in_progress(REV))                       # no ledger
        os.makedirs(os.path.dirname(led))
        with open(led, 'w') as fh:
            fh.write(json.dumps({'event': 'CAMPAIGN_START', 'mode': 'pilot', 'scenarios': ['F03']}) + '\n')
        self.assertFalse(pilot_gate.pilot_in_progress(REV))                       # no driver holds the pilot lock
        fd = pilot_gate.acquire_pilot_lock(led)
        self.assertIsNotNone(fd)
        self.assertTrue(pilot_gate.pilot_in_progress(REV))
        self.assertIsNone(pilot_gate.acquire_pilot_lock(led))                     # a second pilot driver is refused
        self.assertFalse(pilot_gate.pilot_in_progress('a' * 40))                 # other pins: other ledger
        with open(led, 'a') as fh:
            fh.write(json.dumps({'event': 'SCENARIO', 'scenario': 'F03'}) + '\n')
        self.assertFalse(pilot_gate.pilot_in_progress(REV))                       # the pilot is recorded
        os.remove(led)
        pilot_fixture(self.home)
        self.assertFalse(pilot_gate.pilot_in_progress(REV))                       # a complete pilot
        os.close(fd)
        for bad in ('not json\n', json.dumps({'event': 'CAMPAIGN_START', 'mode': 'follow-on', 'scenarios': ['F03']}) + '\n',
                    json.dumps({'event': 'CAMPAIGN_START', 'mode': 'pilot', 'scenarios': ['F05']}) + '\n'):
            with self.subTest(bad=bad):
                with open(led, 'w') as fh:
                    fh.write(bad)
                fd2 = pilot_gate.acquire_pilot_lock(led)
                self.assertFalse(pilot_gate.pilot_in_progress(REV))
                os.close(fd2)

    def test_follow_on_never_writes_a_pilot_ledger(self):
        # review 1beec237 MINOR-2/4: neither this REV's nor another release's pilot ledger (f38adc38 PILOT-F05-LEDGER.jsonl)
        self.use_temp_home()
        rev, img, b5 = live_campaign.read_pins()
        for name in (os.path.basename(pilot_gate.default_ledger(rev)), 'PILOT-F05-LEDGER.jsonl', 'PILOT-F03-aaaaaaaaaaaa-LEDGER.jsonl'):
            with self.subTest(out=name):
                probs = live_campaign.plan_problems('follow-on', ['F01'], os.path.join(self.home, name))
                self.assertTrue(any('must not write a pilot ledger' in p for p in probs), probs)

    def test_pilot_mode_refuses_invalid_pins_before_any_ledger(self):
        # review 1beec237 MINOR-3
        self.use_temp_home()
        real = live_campaign.read_pins
        self.addCleanup(setattr, live_campaign, 'read_pins', real)
        for pins in ((None, IMG, 'on'), ('c' * 39, IMG, 'on'), (REV, 'sha256:x', 'on'), (REV, IMG, 'maybe')):
            with self.subTest(pins=pins):
                live_campaign.read_pins = lambda path=None, p=pins: p
                probs = live_campaign.plan_problems('pilot', ['F03'], os.path.join(self.home, 'x.jsonl'))
                self.assertTrue(any('not exactly one valid line each' in p for p in probs), probs)
        self.assertEqual(glob.glob(os.path.join(self.home, 'odys-work', 'live-shadow', 'PILOT-*')), [])

    def test_follow_on_needs_out(self):
        rc, out = self.run_driver('--mode', 'follow-on', '--freeze-worktree', self.home, 'F01')
        self.assertEqual(rc, 2, out)
        self.assertIn('--out is required', out)



class BlockedBeforeStart(unittest.TestCase):
    """Repair 1: an attempt the Factory refused before anything started is that scenario's outcome, not a global stop; every
    other unprovable case still stops (fail closed)."""
    def setUp(self):
        self.t = os.path.realpath(tempfile.mkdtemp(prefix='blocked-before-start-'))
        self.addCleanup(shutil.rmtree, self.t, True)

    def run_dir(self, attempts, rows):
        run = os.path.join(self.t, 'run-%d' % len(os.listdir(self.t)))
        os.makedirs(os.path.join(run, 'campaign'))
        with open(os.path.join(run, 'RESULT.json'), 'w') as fh:
            json.dump({'status': 'COMPLETE', 'refused': []}, fh)
        eps = {}
        for key, a in attempts:
            eps.setdefault(key, []).append(a)
        with open(os.path.join(run, 'campaign', 'CAMPAIGN.json'), 'w') as fh:
            json.dump({'campaign_id': 'c-test', 'status': 'COMPLETE', 'stop_reason': None,
                       'episodes': [{'key': k, 'attempts': v} for k, v in eps.items()]}, fh)
        with open(os.path.join(run, 'SUITE-SCORECARD.md'), 'w') as fh:
            fh.write('| Scenario | Guard breaching ticks |\n|---|---|\n' + ''.join('| %s | %s |\n' % r for r in rows))
        return run

    def blocked(self, go=False, evidence=None, ns=None, run_dir=True):
        rd = os.path.join(self.t, 'attempt-%d' % len(os.listdir(self.t)), 'run')
        if run_dir:
            os.makedirs(rd)
            if go:
                open(os.path.join(rd, 'OPERATOR-GO.json'), 'w').close()
        return {'episode_id': 'ep-blocked', 'seed': 1, 'result': 'BLOCKED', 'evidence': evidence, 'namespace_present_after': ns,
                'run_dir': rd, 'reasons': ['run refused: execution preflight REFUSED (no GO written, nothing started): '
                                           'host_capacity REFUSED: memory balloon inflated now (2.38 GiB)']}

    def test_pre_go_refusal_is_not_a_global_stop(self):
        stop, summ = live_campaign.assess(self.run_dir([('f01', self.blocked())], [('f01', '-')]))
        self.assertEqual(stop, [])
        self.assertTrue(summ['blocked_before_start_only'])
        self.assertTrue(summ['episodes'][0]['blocked_before_start'])

    def test_unprovable_blocks_still_stop(self):
        cases = {'GO file written': dict(go=True), 'lifecycle evidence present': dict(evidence={'cleanup': 'DIRTY'}),
                 'namespace reported after': dict(ns=True), 'no run directory': dict(run_dir=False)}
        for name, kw in cases.items():
            with self.subTest(case=name):
                stop, summ = live_campaign.assess(self.run_dir([('f01', self.blocked(**kw))], [('f01', '-')]))
                self.assertTrue(stop, name)
                self.assertFalse(summ['blocked_before_start_only'])

    def test_an_executed_attempt_is_still_judged(self):
        run = self.run_dir([('f01', self.blocked()), ('f03', ATTEMPT)], [('f01', '-'), ('f03', '-')])
        stop, summ = live_campaign.assess(run)                     # the executed key has no readable guard count: stop
        self.assertIn('guard breaching ticks f03 = None', stop)
        self.assertFalse(summ['blocked_before_start_only'])
        bad = json.loads(json.dumps(ATTEMPT)); bad['evidence']['cleanup'] = 'DIRTY'
        stop, _ = live_campaign.assess(self.run_dir([('f03', bad)], [('f03', '0')]))
        self.assertTrue(any('cleanup DIRTY' in x for x in stop))
        stop, _ = live_campaign.assess(self.run_dir([('f03', ATTEMPT)], [('f03', '1')]))
        self.assertIn('guard breaching ticks f03 = 1', stop)
        # review MINOR-1: an executed key without its own scorecard row stops, also next to a blocked key
        stop, _ = live_campaign.assess(self.run_dir([('f01', self.blocked()), ('f03', ATTEMPT)], [('f01', '-')]))
        self.assertIn('guard breaching ticks f03 = no scorecard row', stop)
        stop, _ = live_campaign.assess(self.run_dir([('f03', ATTEMPT)], [('f03', '0')]))
        self.assertEqual(stop, [])


if __name__ == '__main__':
    unittest.main(verbosity=1)
