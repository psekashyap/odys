"""Hermetic tests of the REAL apps/odys-demo/live_scenario.sh (never the real HOME, ~/odys, ~/factory-store or a cluster).

Each case runs `bash live_scenario.sh ...` with a clean environment whose HOME is a temporary directory holding:
  ~/odys/ops/factory/v2/cli.py   a stub (marker STUB_MARKER) that only records its argv, cwd and whether the BRAIN_5S
                                 ambient switch (and a sentinel variable) reached its environment, then exits;
  ~/factory-store                a fixture store (test_live_guard.fixture_store: 0444 human scope, release record,
                                 bound FACTORY_LAB authorization), valid at the real wall clock;
and PATH starts with a fake `ps` (the guard's heavy-workload scan reads `ps`; the fake lists a quiet host unless a case
asks for a heavy line). ODYS_FACTORY_OPS points the guard's lab_env import at this checkout (the stub tree has none).
The script itself is the repository file: either run in place (its committed release_pins.conf is the placeholder) or
through a symlink in a temporary app directory whose release_pins.conf is a fixture, so HERE resolves there and the
guard (also a symlink to the repository file) receives the fixture pins. Nothing in the scripts is mocked.
"""
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
import unittest

sys.dont_write_bytecode = True
HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
SCRIPT = os.path.join(HERE, 'live_scenario.sh')
GUARD = os.path.join(HERE, 'live_guard.py')
sys.path.insert(0, HERE)
import test_live_guard as tg  # noqa: E402  (fixture store builder; same lab_env, same fixture pins)
import test_pilot_gate as tpg  # noqa: E402  (pilot ledger + sealed record fixture)
import pilot_gate  # noqa: E402

REAL_HOME = os.path.realpath(os.path.expanduser('~'))
STUB_MARKER = 'ODYS-TEST-STUB-CLI-7c1e'
STUB = '''# %s: test stub standing in for ~/odys/ops/factory/v2/cli.py; records argv, never runs anything
import json, os, sys
here = os.path.dirname(os.path.abspath(__file__))
with open(os.path.join(here, 'CALLS.jsonl'), 'a') as fh:
    fh.write(json.dumps({'argv': sys.argv, 'cwd': os.getcwd(), 'isolated': sys.flags.isolated,
                         'env_brain_plane_5s': os.environ.get('ARENA_BRAIN_PLANE_5S'),
                         'env_has_brain_plane_5s': 'ARENA_BRAIN_PLANE_5S' in os.environ,
                         'env_sentinel': os.environ.get('ODYS_TEST_ENV_SENTINEL')}) + '\\n')
print('stub cli: recorded')
rc = os.path.join(here, 'STUB_RC')
sys.exit(int(open(rc).read()) if os.path.exists(rc) else 0)
''' % STUB_MARKER
PINS = 'REV=%s\nIMG=%s\nBRAIN5S=%s\n'
GOOD_PINS = PINS % (tg.REV, tg.IMG, 'off')
GOOD_PINS_ON = PINS % (tg.REV, tg.IMG, 'on')
ALLOWED = 'F01 F02 F03 F04 F05 F06 F07 F08 F09 DC-1v2 DC-2v2 IC-1 IC-2v2 QW-1v2'
FOLLOW_ON = ('F01', 'F02', 'F04', 'F05', 'F06', 'F07', 'F08', 'F09', 'DC-1v2', 'DC-2v2', 'IC-1', 'IC-2v2',
             'QW-1v2')   # every allowed scenario except the pilot F03 consults the gate
GO_ARGV = ['ops/factory/v2/cli.py', 'factory', 'campaign', '--suite', 'full-spectrum', '--only', 'F03',
           '--include-verified', '--authorize', '--accept-balloon-risk']


class Wrapper(unittest.TestCase):
    def setUp(self):
        self.t = os.path.realpath(tempfile.mkdtemp(prefix='live-wrappers-test-'))
        self.addCleanup(shutil.rmtree, self.t, True)
        self.home = os.path.join(self.t, 'home')
        v2 = os.path.join(self.home, 'odys', 'ops', 'factory', 'v2')
        os.makedirs(v2)
        self.stub = os.path.join(v2, 'cli.py')
        with open(self.stub, 'w') as fh:
            fh.write(STUB)
        self.calls = os.path.join(v2, 'CALLS.jsonl')
        self.store = tg.fixture_store(os.path.join(self.home, 'factory-store'), time.time())
        self.bin = os.path.join(self.t, 'bin')
        os.makedirs(self.bin)
        self.fake_ps('bash\n')
        self.app = os.path.join(self.t, 'app')
        os.makedirs(self.app)
        os.symlink(SCRIPT, os.path.join(self.app, 'live_scenario.sh'))
        os.symlink(GUARD, os.path.join(self.app, 'live_guard.py'))
        for f in ('pilot_gate.py', 'live_campaign.py'):
            os.symlink(os.path.join(HERE, f), os.path.join(self.app, f))
        self.pins(GOOD_PINS)

    def fake_ps(self, listing):
        p = os.path.join(self.bin, 'ps')
        with open(p, 'w') as fh:
            fh.write('#!/bin/sh\ncat <<"EOF"\n%sEOF\n' % listing)
        os.chmod(p, 0o755)

    def pins(self, text):
        p = os.path.join(self.app, 'release_pins.conf')
        if os.path.lexists(p):
            os.remove(p)
        with open(p, 'w') as fh:
            fh.write(text)
        return p

    def open_pilot(self, rev=None, pin_dir=None):
        if rev is None:   # the REV of the pin file next to the wrapper being run (the wrapper binds the pilot ledger to it)
            pf = os.path.join(pin_dir or self.app, 'release_pins.conf')
            revs = [l[4:] for l in open(pf).read().splitlines() if l.startswith('REV=')] if os.path.exists(pf) else []
            rev = revs[0] if len(revs) == 1 and re.match(r'^[0-9a-f]{40}$', revs[0]) else tg.REV
        # what live_campaign.py --mode pilot leaves while it runs the pilot: the pins-bound ledger with just its CAMPAIGN_START
        led = os.path.join(self.home, 'odys-work', 'live-shadow', 'PILOT-F03-%s-LEDGER.jsonl' % (rev or tg.REV)[:12])
        if not os.path.exists(led):
            os.makedirs(os.path.dirname(led), exist_ok=True)
            with open(led, 'w') as fh:
                fh.write(json.dumps({'event': 'CAMPAIGN_START', 'mode': 'pilot', 'scenarios': ['F03']}) + '\n')
            fd = pilot_gate.acquire_pilot_lock(led)    # the running pilot driver's lock, held by this test process
            self.assertIsNotNone(fd)
            self.addCleanup(os.close, fd)
        return led

    def run_wrapper(self, *args, script=None, extra_env=None, pilot_open=True):
        if pilot_open and args and args[0] == 'F03':
            self.open_pilot(pin_dir=os.path.dirname(script) if script else None)
        home = os.path.realpath(self.home)
        # hermeticity: never the real HOME, never the real ~/odys or ~/factory-store, and the CLI is our stub
        self.assertNotEqual(home, REAL_HOME)
        self.assertTrue(home.startswith(self.t + os.sep))
        with open(self.stub) as fh:
            self.assertIn(STUB_MARKER, fh.read())
        env = {'PATH': '%s:/usr/bin:/bin' % self.bin, 'HOME': home, 'LANG': 'C.UTF-8',
               'ODYS_FACTORY_OPS': os.path.join(REPO, 'ops', 'factory')}
        env.update(extra_env or {})
        p = subprocess.run(['bash', script or os.path.join(self.app, 'live_scenario.sh')] + list(args), env=env,
                           cwd=self.t, capture_output=True, text=True, timeout=120)
        return p.returncode, p.stdout + p.stderr

    def cli_calls(self):
        if not os.path.exists(self.calls):
            return []
        with open(self.calls) as fh:
            return [json.loads(line) for line in fh if line.strip()]

    def assert_refused_before_anything(self, rc, out, msg):
        self.assertEqual(rc, 2, out)
        self.assertIn('NOT LAUNCHED: ', out)
        self.assertIn(msg, out)
        self.assertNotIn('live_guard', out)                          # the guard never ran
        self.assertEqual(self.cli_calls(), [])                       # the CLI stub was never called
        made = [os.path.relpath(os.path.join(d, f), self.home) for d, _, fs in os.walk(os.path.join(self.home, 'odys-work')) for f in fs]
        self.assertEqual([m for m in made if not os.path.basename(m).startswith('PILOT-F03-')], [], out)   # no log, nothing created

    # ---------------------------------------------------------------- scenario allowlist (operator decision 8)
    def test_excluded_and_unknown_scenarios_refused(self):
        # only the 14 catalog scenarios of 3f5b8d5f; each one's own authority is the Factory's
        for scen in ('F10', 'DC-1', 'QW-1', 'IC-1v2', 'f03', 'f01', 'F03 ', ' F03', 'F03,F06', '',
                     'all', 'IC-2', 'DC-2v2 ', '*'):
            with self.subTest(scenario=scen):
                rc, out = self.run_wrapper(scen)
                self.assert_refused_before_anything(rc, out, 'is not allowed (allowed: %s)' % ALLOWED)

    def test_no_scenario_refused(self):
        rc, out = self.run_wrapper()
        self.assert_refused_before_anything(rc, out, 'usage: live_scenario.sh <SCENARIO>; allowed: %s' % ALLOWED)

    # ---------------------------------------------------------------- follow-on: pilot gate and provider opt-in
    def follow_on_pins(self, b5='off', optin='example-owner-test'):
        return PINS % (tg.REV, tg.IMG, b5) + ('OPTIN=%s\n' % optin if optin is not None else '')

    def test_follow_on_refused_without_pilot(self):
        self.pins(self.follow_on_pins())
        for scen in FOLLOW_ON:
            with self.subTest(scenario=scen):
                rc, out = self.run_wrapper(scen)
                self.assert_refused_before_anything(rc, out, 'pilot gate refused')
                self.assertIn('REFUSED: pilot ledger', out)

    def test_follow_on_refused_when_pilot_ran_under_other_pins(self):
        self.pins(self.follow_on_pins(b5='off'))
        led, _ = tpg.pilot_fixture(self.home, brain5s='on', pins={'REV': tg.REV, 'IMG': tg.IMG, 'BRAIN5S': 'on'})
        rc, out = self.run_wrapper('F01')
        self.assertEqual(rc, 2, out)
        self.assertIn('NOT LAUNCHED: pilot gate refused', out)
        self.assertIn("BRAIN5S='on'", out)
        self.assertNotIn('live_guard', out)
        self.assertEqual(self.cli_calls(), [])
        self.assertEqual(os.listdir(os.path.dirname(led)), [os.path.basename(led)])   # no wrapper log written

    def test_provider_scenarios_need_the_operator_opt_in_pin(self):
        for optin, msg in ((None, 'needs the operator\'s provider opt-in'), ('UNFILLED', 'needs the operator\'s provider opt-in'),
                           ('Bad Name', 'is not an operator name'), ('$(touch SOURCED)', 'is not an operator name'),
                           ('', 'is not an operator name')):
            for scen in ('F07', 'F08', 'F09', 'QW-1v2'):
                with self.subTest(optin=optin, scenario=scen):
                    self.pins(self.follow_on_pins(optin=optin))
                    rc, out = self.run_wrapper(scen)
                    self.assert_refused_before_anything(rc, out, msg)
        self.pins(self.follow_on_pins() + 'OPTIN=other\n')
        rc, out = self.run_wrapper('F07')
        self.assert_refused_before_anything(rc, out, 'at most one OPTIN= line')
        self.assertFalse(os.path.exists(os.path.join(self.t, 'SOURCED')))

    def test_follow_on_launches_after_a_clean_pilot(self):
        tpg.pilot_fixture(self.home, brain5s='off', pins={'REV': tg.REV, 'IMG': tg.IMG, 'BRAIN5S': 'off'})
        self.pins(self.follow_on_pins())
        for scen in FOLLOW_ON + ('F03',):   # every gated scenario, and F03 as a follow-on (its second launch)
            with self.subTest(scenario=scen):
                n = len(self.cli_calls())
                rc, out = self.run_wrapper(scen)
                self.assertEqual(rc, 0, out)
                self.assertIn('pilot gate: PASS', out)
                argv = self.cli_calls()[n]['argv']
                want = GO_ARGV[:6] + [scen] + GO_ARGV[7:]
                if scen in ('F07', 'F08', 'F09', 'QW-1v2'):
                    want += ['--provider-opt-in', 'example-owner-test']
                self.assertEqual(argv, want)

    def test_f03_pilot_never_needs_the_gate_or_opt_in(self):
        # the pilot itself: no ledger, OPTIN absent or UNFILLED -> launched exactly as before
        for text in (GOOD_PINS, GOOD_PINS + 'OPTIN=UNFILLED\n'):
            with self.subTest(pins=text):
                self.pins(text)
                n = len(self.cli_calls())
                rc, out = self.run_wrapper('F03')
                self.assertEqual(rc, 0, out)
                self.assertNotIn('pilot gate', out)
                self.assertEqual(self.cli_calls()[n]['argv'], GO_ARGV)

    def test_f03_outside_its_pilot_needs_the_gate(self):
        # review 1beec237 MINOR-1: F03 skips the gate only while live_campaign.py --mode pilot runs it
        self.pins(self.follow_on_pins())
        rc, out = self.run_wrapper('F03', pilot_open=False)                     # no pilot in progress (no ledger)
        self.assert_refused_before_anything(rc, out, 'pilot gate refused')
        tpg.pilot_fixture(self.home, brain5s='off', ticks=1, pins={'REV': tg.REV, 'IMG': tg.IMG, 'BRAIN5S': 'off'})
        rc, out = self.run_wrapper('F03')                                       # a recorded but failed pilot
        self.assertEqual(rc, 2, out)
        self.assertIn('NOT LAUNCHED: pilot gate refused', out)
        self.assertEqual(self.cli_calls(), [])

    def test_f03_ledger_left_open_by_a_dead_driver_is_gated(self):
        # review RR-MINOR-1: an 'in progress' ledger whose driver no longer holds the pilot lock is not a running pilot
        self.pins(self.follow_on_pins())
        led = os.path.join(self.home, 'odys-work', 'live-shadow', 'PILOT-F03-%s-LEDGER.jsonl' % tg.REV[:12])
        os.makedirs(os.path.dirname(led))
        with open(led, 'w') as fh:
            fh.write(json.dumps({'event': 'CAMPAIGN_START', 'mode': 'pilot', 'scenarios': ['F03']}) + '\n')
        rc, out = self.run_wrapper('F03', pilot_open=False)
        self.assertEqual(rc, 2, out)
        self.assertIn('NOT LAUNCHED: pilot gate refused', out)
        self.assertEqual(self.cli_calls(), [])

    def test_wrapper_driver_and_gate_lists_agree(self):
        import live_campaign
        import pilot_gate
        text = open(os.path.join(HERE, 'live_scenario.sh')).read()
        arr = lambda name: tuple(re.search(r'^%s=\(([^)]*)\)$' % name, text, re.M).group(1).split())  # noqa: E731
        self.assertEqual(re.search(r'^PILOT_SCENARIO=(\S+)$', text, re.M).group(1), pilot_gate.PILOT)
        self.assertEqual(pilot_gate.PILOT, live_campaign.PILOT)
        self.assertEqual(arr('FOLLOW_ON_SCENARIOS'), live_campaign.FOLLOW_ON)
        self.assertEqual(arr('PROVIDER_SCENARIOS'), ('F07', 'F08', 'F09', 'QW-1v2'))
        self.assertEqual(set(arr('FOLLOW_ON_SCENARIOS')) - set(FOLLOW_ON), {'F03'})

    def test_extra_arguments_refused(self):
        for extra in (['--only', 'F06'], ['--provider-opt-in', 'someone'], ['F06'], ['--suite', 'other'], ['']):
            with self.subTest(extra=extra):
                rc, out = self.run_wrapper('F03', *extra)
                self.assert_refused_before_anything(rc, out, 'no further arguments are accepted')

    # ---------------------------------------------------------------- pin file
    def test_committed_pin_file_refuses_on_this_fixture(self):
        # the repository file with its own committed pin file: while it is the placeholder, refused before anything;
        # once a reviewed commit fills it, it must be well formed and the guard refuses it against this fixture store
        # (whose release is the fixture REV), so the CLI stub is never called either way
        with open(os.path.join(HERE, 'release_pins.conf')) as fh:
            values = [ln for ln in fh.read().splitlines() if ln.startswith(('REV=', 'IMG=', 'BRAIN5S='))]
        rc, out = self.run_wrapper('F03', script=SCRIPT)
        if any('UNFILLED' in v for v in values):
            self.assert_refused_before_anything(rc, out, 'still holds the placeholder')
        else:
            self.assertNotIn('NOT LAUNCHED: pin file', out)
            self.assert_guard_refused(rc, out, 'is not the pinned')

    def test_placeholder_pins_refused(self):
        for text in (PINS % ('UNFILLED', 'UNFILLED', 'UNFILLED'), PINS % (tg.REV, 'UNFILLED', 'off'),
                     PINS % ('UNFILLED', tg.IMG, 'on'), PINS % (tg.REV, tg.IMG, 'UNFILLED'),
                     PINS % (tg.REV, 'UNFILLED', 'UNFILLED')):
            with self.subTest(pins=text):
                self.pins(text)
                rc, out = self.run_wrapper('F03')
                self.assert_refused_before_anything(rc, out, 'still holds the placeholder')

    def test_malformed_pins_refused(self):
        rev, img = tg.REV, tg.IMG
        b5 = 'BRAIN5S=off\n'
        cases = {
            'REV=%s\nIMG=%s\n' % (rev[:39], img) + b5: "is not 40 lowercase hex",
            'REV=%s\nIMG=%s\n' % (rev.upper(), img) + b5: "is not 40 lowercase hex",
            'REV=%s0\nIMG=%s\n' % (rev, img) + b5: "is not 40 lowercase hex",
            'REV= %s\nIMG=%s\n' % (rev, img) + b5: "is not 40 lowercase hex",
            'REV=%s\nIMG=%s\n' % (rev, img[len('sha256:'):]) + b5: "is not sha256:<64 lowercase hex>",
            'REV=%s\nIMG=%s \n' % (rev, img) + b5: "is not sha256:<64 lowercase hex>",
            'REV=%s\nIMG=sha512:%s\n' % (rev, img[7:]) + b5: "is not sha256:<64 lowercase hex>",
            'REV=%s\n' % rev + b5: 'exactly one REV= and one IMG= line',
            'IMG=%s\n' % img + b5: 'exactly one REV= and one IMG= line',
            'REV=%s\nREV=%s\nIMG=%s\n' % (rev, rev, img) + b5: 'exactly one REV= and one IMG= line',
            '': 'exactly one REV= and one IMG= line',
            'REV=%s\nIMG=%s\nexport X=1\n' % (rev, img) + b5: 'unexpected line',
            'REV="%s"\nIMG=%s\n' % (rev, img) + b5: "is not 40 lowercase hex",
            ' REV=%s\nIMG=%s\n' % (rev, img) + b5: 'unexpected line',
            'REV=%s\nIMG=%s\n' % (rev, img) + b5 + 'LIVE_LANE=yes\n': "LIVE_LANE 'yes' is not on or off",
            'REV=%s\nIMG=%s\n' % (rev, img) + b5 + 'LIVE_LANE=on\nLIVE_LANE=on\n': 'at most one LIVE_LANE= line',
        }
        for text, msg in cases.items():
            with self.subTest(pins=text):
                self.pins(text)
                rc, out = self.run_wrapper('F03')
                self.assert_refused_before_anything(rc, out, msg)

    def test_brain5s_pin_unfilled_missing_or_invalid_refused(self):
        # the operator's 5 s decision is refused at the same pins stage as IMG: before the guard, no log, no CLI call
        base = 'REV=%s\nIMG=%s\n' % (tg.REV, tg.IMG)
        cases = {
            base + 'BRAIN5S=UNFILLED\n': 'still holds the placeholder',
            base: 'exactly one BRAIN5S= line (BRAIN5S 0)',
            base + 'BRAIN5S=on\nBRAIN5S=off\n': 'exactly one BRAIN5S= line (BRAIN5S 2)',
            base + 'BRAIN5S=off\nBRAIN5S=off\n': 'exactly one BRAIN5S= line (BRAIN5S 2)',
            base + ' BRAIN5S=on\n': 'unexpected line',
            base + 'brain5s=on\n': 'unexpected line',
        }
        for bad in ('ON', 'Off', 'on ', ' on', '"on"', "'off'", '', 'true', 'false', '1', '0', 'yes', 'no',
                    'enabled', 'on,off', 'on off', '$(touch SOURCED)', 'onx', 'of'):
            cases[base + 'BRAIN5S=%s\n' % bad] = "BRAIN5S '%s' is not on or off" % bad
        for text, msg in cases.items():
            with self.subTest(pins=text):
                self.pins(text)
                rc, out = self.run_wrapper('F03', extra_env={'ARENA_BRAIN_PLANE_5S': 'on'})
                self.assert_refused_before_anything(rc, out, msg)
                self.assertNotIn('brain_5s_control', out)
        self.assertFalse(os.path.exists(os.path.join(self.t, 'SOURCED')))

    def test_pin_file_is_never_sourced(self):
        canary = os.path.join(self.t, 'SOURCED')
        self.pins('REV=$(touch %s)\nIMG=%s\nBRAIN5S=off\n' % (canary, tg.IMG))
        rc, out = self.run_wrapper('F03')
        self.assert_refused_before_anything(rc, out, 'is not 40 lowercase hex')
        self.assertFalse(os.path.exists(canary))

    def test_missing_or_symlinked_pin_file_refused(self):
        p = os.path.join(self.app, 'release_pins.conf')
        os.remove(p)
        rc, out = self.run_wrapper('F03')
        self.assert_refused_before_anything(rc, out, 'is missing or not a regular file')
        real = os.path.join(self.t, 'elsewhere.conf')
        with open(real, 'w') as fh:
            fh.write(GOOD_PINS)
        os.symlink(real, p)
        rc, out = self.run_wrapper('F03')
        self.assert_refused_before_anything(rc, out, 'is missing or not a regular file')

    # ---------------------------------------------------------------- live_guard refusal: the CLI is never called
    def assert_guard_refused(self, rc, out, why):
        self.assertEqual(rc, 3, out)
        self.assertIn('live_guard verdict: REFUSED', out)
        self.assertIn(why, out)
        self.assertIn('NOT LAUNCHED: live_guard refused', out)        # the line live_campaign.py looks for
        self.assertEqual(self.cli_calls(), [])
        self.assertNotIn('brain_5s_control', out)

    def test_guard_refusal_stop_latch(self):
        open(os.path.join(self.store, 'STOP'), 'w').close()
        rc, out = self.run_wrapper('F03')
        self.assert_guard_refused(rc, out, 'the STOP latch is set')

    def test_guard_refusal_pins_differ_from_installed_release(self):
        for mode in ('off', 'on'):
            with self.subTest(brain5s=mode):
                self.pins(PINS % ('a0' * 20, 'sha256:' + 'b0' * 32, mode))
                rc, out = self.run_wrapper('F03', extra_env={'ARENA_BRAIN_PLANE_5S': 'on'})
                self.assert_guard_refused(rc, out, 'is not the pinned')

    def test_guard_refusal_with_brain5s_on_never_reaches_the_control(self):
        # BRAIN5S=on is valid at the pins stage, but a guard refusal still stops before the BRAIN-5S-CONTROL block
        self.pins(GOOD_PINS_ON)
        open(os.path.join(self.store, 'STOP'), 'w').close()
        rc, out = self.run_wrapper('F03', extra_env={'ARENA_BRAIN_PLANE_5S': 'on'})
        self.assert_guard_refused(rc, out, 'the STOP latch is set')
        self.assertNotIn('--brain-plane-5s', out)

    def test_guard_refusal_expired_scope(self):
        shutil.rmtree(self.store)
        tg.fixture_store(self.store, time.time(), scope_from=-2 * 86400, scope_to=-86400)
        rc, out = self.run_wrapper('F03')
        self.assert_guard_refused(rc, out, 'outside the scope validity')

    def test_guard_refusal_heavy_host(self):
        self.fake_ps('bash\ngo test ./internal/...\n')
        rc, out = self.run_wrapper('F03')
        self.assert_guard_refused(rc, out, 'heavy background workload running')

    # ---------------------------------------------------------------- GO path
    def test_go_path_exactly_one_f03_campaign(self):
        rc, out = self.run_wrapper('F03')
        self.assertEqual(rc, 0, out)
        self.assertIn('live_guard verdict: GO', out)
        self.assertIn('brain_5s_control: off (', out)
        self.assertLess(out.index('live_guard verdict: GO'), out.index('brain_5s_control: '))
        calls = self.cli_calls()
        self.assertEqual(len(calls), 1, calls)
        self.assertEqual(calls[0]['argv'], GO_ARGV)          # off: exactly the unpatched-CLI argv, no 5 s option
        self.assertFalse(calls[0]['env_has_brain_plane_5s'])
        self.assertEqual(calls[0]['cwd'], os.path.join(os.path.realpath(self.home), 'odys'))
        self.assertEqual(calls[0]['isolated'], 1)
        logs = [f for f in os.listdir(os.path.join(self.home, 'odys-work', 'live-shadow')) if not f.startswith('PILOT-')]
        self.assertEqual(len(logs), 1)
        self.assertTrue(logs[0].startswith('F03-') and logs[0].endswith('.log'))
        with open(os.path.join(self.home, 'odys-work', 'live-shadow', logs[0])) as fh:
            log = fh.read()
        self.assertIn('pins REV=%s IMG=%s' % (tg.REV, tg.IMG), log)
        self.assertIn('stub cli: recorded', log)
        self.assertIn('exit=0 log=', log)

    def test_go_path_with_the_live_lane_pin(self):
        # odys-live-v1: the release pins may declare LIVE_LANE=on (odys lab reads it); the wrapper launches unchanged
        self.pins(PINS % (tg.REV, tg.IMG, 'off') + 'LIVE_LANE=on\n')
        rc, out = self.run_wrapper('F03')
        self.assertEqual(rc, 0, out)
        self.assertIn('live_guard verdict: GO', out)
        self.assertEqual(len(self.cli_calls()), 1)
        self.assertEqual(self.cli_calls()[0]['argv'], GO_ARGV)

    def test_go_path_brain5s_on_appends_the_option(self):
        self.pins(GOOD_PINS_ON)
        rc, out = self.run_wrapper('F03')
        self.assertEqual(rc, 0, out)
        self.assertIn('brain_5s_control: on (', out)
        self.assertLess(out.index('live_guard verdict: GO'), out.index('brain_5s_control: '))
        calls = self.cli_calls()
        self.assertEqual(len(calls), 1, calls)
        self.assertEqual(calls[0]['argv'], GO_ARGV + ['--brain-plane-5s', 'on'])
        self.assertFalse(calls[0]['env_has_brain_plane_5s'])
        logs = [f for f in os.listdir(os.path.join(self.home, 'odys-work', 'live-shadow')) if not f.startswith('PILOT-')]
        with open(os.path.join(self.home, 'odys-work', 'live-shadow', logs[0])) as fh:
            log = fh.read()
        self.assertIn('BRAIN5S=on', log)
        self.assertIn('brain_5s_control: on (', log)

    def test_ambient_brain_plane_5s_never_reaches_the_cli(self):
        # an exported ARENA_BRAIN_PLANE_5S (any value) is unset in both modes; a sentinel proves the env is recorded
        for mode, extra in (('off', []), ('on', ['--brain-plane-5s', 'on'])):
            for ambient in ('on', 'off', '', 'ON'):
                with self.subTest(brain5s=mode, ambient=ambient):
                    if os.path.exists(self.calls):
                        os.remove(self.calls)
                    self.pins(PINS % (tg.REV, tg.IMG, mode))
                    rc, out = self.run_wrapper('F03', extra_env={'ARENA_BRAIN_PLANE_5S': ambient,
                                                                 'ODYS_TEST_ENV_SENTINEL': 'seen'})
                    self.assertEqual(rc, 0, out)
                    calls = self.cli_calls()
                    self.assertEqual(len(calls), 1, calls)
                    self.assertEqual(calls[0]['env_sentinel'], 'seen')        # the stub does see the wrapper's env
                    self.assertFalse(calls[0]['env_has_brain_plane_5s'], calls[0])
                    self.assertIsNone(calls[0]['env_brain_plane_5s'])
                    self.assertEqual(calls[0]['argv'], GO_ARGV + extra)
                    self.assertIn('brain_5s_control: %s (' % mode, out)

    def test_go_path_propagates_cli_exit_code(self):
        with open(os.path.join(os.path.dirname(self.stub), 'STUB_RC'), 'w') as fh:
            fh.write('3')
        rc, out = self.run_wrapper('F03')
        self.assertEqual(rc, 3, out)
        self.assertIn('exit=3 log=', out)
        self.assertEqual(len(self.cli_calls()), 1)

    def test_symlinked_scripts_are_the_repository_files(self):
        for name, src in (('live_scenario.sh', SCRIPT), ('live_guard.py', GUARD)):
            with open(os.path.join(self.app, name), 'rb') as a, open(src, 'rb') as b:
                self.assertEqual(hashlib.sha256(a.read()).hexdigest(), hashlib.sha256(b.read()).hexdigest())

    # ------------------------------------- live_campaign.py --live-observe under the operator's exact interpreter flags
    def run_driver(self, observe):
        """The REAL apps/odys-demo/live_campaign.py, run as the operator runs it (`python3 -I -B`, so the script's directory
        is NOT on sys.path), with the hermetic HOME. Each case refuses at the --live-observe check, before the pilot lock,
        the ledger, the wrapper, the guard or the CLI."""
        home = os.path.realpath(self.home)
        self.assertNotEqual(home, REAL_HOME)

        def snapshot():
            out = {}
            for d, _, fs in os.walk(self.store):
                for f in fs:
                    with open(os.path.join(d, f), 'rb') as fh:
                        out[os.path.join(d, f)] = hashlib.sha256(fh.read()).hexdigest()
            return out
        before = snapshot()
        env = {'PATH': '%s:/usr/bin:/bin' % self.bin, 'HOME': home, 'LANG': 'C.UTF-8',
               'ODYS_FACTORY_OPS': os.path.join(REPO, 'ops', 'factory')}
        p = subprocess.run([sys.executable, '-I', '-B', os.path.join(HERE, 'live_campaign.py'), '--mode', 'pilot',
                            '--live-observe', observe, '--freeze-worktree', REPO, '--', 'F03'],
                           env=env, cwd=self.t, capture_output=True, text=True, timeout=60)
        out = p.stdout + p.stderr
        self.assertNotIn('Traceback', out)
        self.assertNotIn('ModuleNotFoundError', out)
        self.assertEqual(p.returncode, 2, out)
        self.assertIn('NOT STARTED: nothing launched, no ledger written', out)
        self.assertEqual(self.cli_calls(), [])                                         # no campaign, no episode
        self.assertFalse(os.path.exists(os.path.join(self.home, 'odys-work')), out)    # no pilot ledger, lock or log
        self.assertEqual(snapshot(), before)                                           # the store is unchanged
        self.assertFalse(os.path.exists(os.path.join(self.store, 'catalog-uses')))     # no catalog use recorded
        return out

    def test_driver_live_observe_missing_directory_refused_under_isolated_mode(self):
        out = self.run_driver(os.path.join(self.t, 'no-such-dir'))
        self.assertIn('REFUSED: --live-observe must be an existing directory', out)

    def test_driver_live_observe_inside_the_factory_store_refused_under_isolated_mode(self):
        d = os.path.join(self.store, 'observe')
        os.mkdir(d)
        out = self.run_driver(d)
        self.assertRegex(out, r'REFUSED: --live-observe .*inside (the|a) Factory store')

    def test_driver_live_observe_unexpanded_tilde_refused_under_isolated_mode(self):
        # the driver makes the path absolute first (<cwd>/~/...), which does not exist: refused, and nothing named '~' is made
        out = self.run_driver('~/odys-live/pilot-1')
        self.assertIn('REFUSED: --live-observe must be an existing directory', out)
        self.assertFalse(os.path.lexists(os.path.join(self.t, '~')))


if __name__ == '__main__':
    unittest.main()
