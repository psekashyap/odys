"""Focused offline tests for ops/factory/v2/guard_config.py (P3B). No build, no cluster, no Docker.

Builds come from build_fixture (a SYNTHETIC `odys setup` build of this checkout's guard sources, SYNTHETIC executables).
Policies are the committed default (test_v2_admission_modes.default_policy). Nothing here is real build or execution
evidence.

  python3 -I -B ops/factory/v2/tests/test_v2_guard_config.py
"""
import copy
import os
import re
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from v2 import admission, build_manifest as bm, common, guard_config as gc  # noqa: E402
import test_v2_core as core  # noqa: E402
import test_v2_admission_modes as am  # noqa: E402
import build_fixture as bf  # noqa: E402

GUARD_BYTES = open(os.path.join(bf.REPO, bm.GUARD_PY), 'rb').read()
TEMPLATE = {'internal_http_rps_max': 300, 'downstream_retry_rps_max': 30, 'queue_depth_max': 500, 'trace_max_spans': 400000,
            'trace_retained_fraction_max': 0.8, 'cumulative_http_requests_max': 120000, 'ingress_rps_max': 3.0,
            'disk_floor_gib': 12, 'mem_available_floor_gib': 4, 'wall_clock_s': 3599, 'startup_timeout_s': 900,
            'teardown_timeout_s': 600, 'abort_wait_s': 600, 'cleanup_wait_s': 600}


class GuardConfigTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.store = os.path.join(self.tmp.name, 'v2store')
        self.e = core.env()
        self.policy = am.default_policy()
        self.release = self.make_release(os.path.join(self.tmp.name, 'rel'))

    def tearDown(self):
        for d, _, fs in os.walk(self.tmp.name):
            for f in fs:
                if not os.path.islink(os.path.join(d, f)):
                    os.chmod(os.path.join(d, f), 0o644)
        self.tmp.cleanup()

    def make_release(self, root):
        os.makedirs(root)
        self.fx = bf.Fixture(root)
        return self.fx.release_with(self.fx.install())

    def derive(self, release='self', policy='self', env=None, stage='episode', template='self', **kw):
        return gc.derive(self.release if release == 'self' else release, self.policy if policy == 'self' else policy,
                         env or self.e, self.store, stage, kw.get('namespace', 'arena-ep-0001'),
                         kw.get('experiment_id', 'v2-smoke-001'), kw.get('step', 'V2-F06-S000001-EPISODE'),
                         TEMPLATE if template == 'self' else template)

    def runner(self, b, **th):
        return {'thresholds': dict(b['thresholds'], **th), 'interval_s': 15, 'consecutive': 2,
                'namespace': 'arena-ep-0001', 'step': 'V2-F06-S000001-EPISODE'}

    # ---- the runtime enforcement path
    def test_threshold_keys_are_exactly_what_the_guard_reads(self):
        src = GUARD_BYTES.decode()
        self.assertEqual(set(re.findall(r"T\['([a-z_]+)'\]", src)), set(gc.GUARD_THRESHOLD_KEYS))
        self.assertIn("CFG['interval_s'] == 15 and CFG['consecutive'] == 2", src)
        runner = open(os.path.join(bf.REPO, 'tools/runner/runner.py')).read()
        self.assertIn("[sys.executable, '-I', CFG['guard'], CFG_PATH]", runner, 'the guard runs with the RUNNER.json config')

    # ---- a correct derivation that is still not execution-verified
    def test_correct_derivation_is_not_execution_verified(self):
        b = self.derive()
        self.assertEqual(b['verdict'], 'VERIFIED', b['reasons'])
        self.assertEqual(b['execution_status'], 'NOT_EXECUTION_VERIFIED')
        self.assertEqual(b['claims'], {'source_constants': 'VERIFIED', 'compiled_binary_identity': 'VERIFIED',
                                       'effective_configuration': 'DERIVED', 'actual_execution': 'NOT_EXECUTION_VERIFIED'})
        self.assertEqual(b['thresholds'], dict(TEMPLATE, wall_clock_s=3599))
        self.assertEqual((b['interval_s'], b['consecutive']), (15, 2))
        self.assertEqual(b['enforced_by']['guard_pin_sha256'], bm.checkout_guard_sha())
        self.assertEqual(b['template_conflicts'], [])
        self.assertTrue(common.verify_stamp(b))
        self.assertEqual(self.derive(stage='gate_a', step='V2-F06-S000001-GATE-A')['thresholds']['wall_clock_s'], 4196)
        ok = gc.check_runner_config(self.runner(b), b, GUARD_BYTES)
        self.assertEqual((ok['status'], ok['execution_status']), ('CONFIG_MATCHES_BINDING', 'NOT_EXECUTION_VERIFIED'))

    # ---- missing evidence
    def test_missing_build_evidence(self):
        b = self.derive(release={})
        self.assertEqual((b['verdict'], b['thresholds']), ('NOT_VERIFIED', None))
        tampered = dict(self.release, bin_dir=self.tmp.name)
        self.assertEqual(self.derive(release=tampered)['verdict'], 'FAILED')

    def test_missing_or_unusable_policy(self):
        self.assertEqual(self.derive(policy=None)['verdict'], 'NOT_VERIFIED')
        dropped = am.default_policy(tamper=lambda p: p.update(invariants=p['invariants'][1:]))
        b = self.derive(policy=dropped)
        self.assertEqual((b['verdict'], b['thresholds'], b['policy']['status']), ('FAILED', None, 'NOT_VERIFIED'))

    def test_missing_guard_config(self):
        b = self.derive(template=None)
        self.assertEqual(b['verdict'], 'NOT_VERIFIED')
        self.assertTrue(any('abort_wait_s: no template value' in r for r in b['reasons']))
        r = gc.check_runner_config({'namespace': 'arena-ep-0001'}, self.derive(), GUARD_BYTES)
        self.assertIn('RUNNER.json has no thresholds', r['problems'])
        self.assertEqual(gc.check_runner_config(self.runner(self.derive()), self.derive(template=None), GUARD_BYTES)['status'], 'FAILED')

    # ---- mismatches
    def test_guard_pin_mismatch(self):
        good = self.derive()
        r = gc.check_runner_config(self.runner(good), good, GUARD_BYTES + b'# substituted\n')
        self.assertTrue(any('does not hash to the pinned guard' in p for p in r['problems']))
        self.assertTrue(any('not checked' in p for p in gc.check_runner_config(self.runner(good), good)['problems']))

    def test_weakened_ceiling(self):
        good = self.derive()
        r = gc.check_runner_config(self.runner(good, ingress_rps_max=5.0), good, GUARD_BYTES)
        self.assertEqual(r['status'], 'FAILED')
        r = gc.check_runner_config(self.runner(good, disk_floor_gib=2), good, GUARD_BYTES)
        self.assertEqual(r['status'], 'FAILED')
        tighter = am.default_policy(declared={'guard.ceilings.ingress': {'value': 2.0, 'source': 'operator'}})
        b = self.derive(policy=tighter)
        self.assertEqual(b['verdict'], 'FAILED', 'compiled 3.0 would run looser than the policy 2.0')
        floor = am.default_policy(declared={'guard.floors.disk_free_min_gib': {'value': 20, 'source': 'operator'}})
        self.assertEqual(self.derive(policy=floor)['thresholds']['disk_floor_gib'], 20, 'a floor can be raised')

    def test_wrong_threshold_key(self):
        good = self.derive()
        cfg = self.runner(good)
        cfg['thresholds']['ingress_max'] = cfg['thresholds'].pop('ingress_rps_max')
        r = gc.check_runner_config(cfg, good, GUARD_BYTES)
        self.assertTrue(any('unknown threshold keys' in p for p in r['problems']))
        self.assertTrue(any('missing threshold keys' in p for p in r['problems']))
        for k, v in (('interval_s', 5), ('consecutive', 1), ('namespace', 'arena-ep-other'), ('step', 'X')):
            cfg = dict(self.runner(good), **{k: v})
            self.assertEqual(gc.check_runner_config(cfg, good, GUARD_BYTES)['status'], 'FAILED', k)

    def test_template_conflicting_with_policy(self):
        t = dict(TEMPLATE, ingress_rps_max=5.0, disk_floor_gib=2, wall_clock_s=99999, extra_key=1)
        b = self.derive(template=t)
        kinds = {c['key']: c['kind'] for c in b['template_conflicts']}
        self.assertEqual(kinds, {'ingress_rps_max': 'WEAKER', 'disk_floor_gib': 'WEAKER', 'wall_clock_s': 'WEAKER',
                                 'extra_key': 'UNKNOWN_KEY'})
        self.assertEqual(b['thresholds']['ingress_rps_max'], 3.0, 'a template never supplies a policy-bounded value')
        self.assertEqual(gc.check_runner_config({'thresholds': t, 'interval_s': 15, 'consecutive': 2, 'namespace': 'arena-ep-0001',
                                                 'step': 'V2-F06-S000001-EPISODE'}, b, GUARD_BYTES)['status'], 'FAILED')
        b = self.derive(template=dict(TEMPLATE, abort_wait_s=601))
        self.assertEqual(b['verdict'], 'FAILED')
        self.assertEqual(self.derive(template=dict(TEMPLATE, cleanup_wait_s=0))['verdict'], 'FAILED')

    def test_tampered_binding(self):
        good = self.derive()
        forged = copy.deepcopy(good)
        forged['thresholds']['ingress_rps_max'] = 50.0
        self.assertEqual(gc.check_runner_config(self.runner(forged), forged, GUARD_BYTES)['status'], 'FAILED')
        restamped = common.stamp({k: v for k, v in dict(good, verdict='NOT_VERIFIED').items() if k != 'content_sha256'})
        self.assertEqual(gc.check_runner_config(self.runner(good), restamped, GUARD_BYTES)['status'], 'FAILED')

    def test_factory_still_blocked(self):
        es = admission.execution_safety(core.mk_spec(self.e, core.small_profile()), self.e, self.policy, self.store)
        st = {p['id']: p['status'] for p in es['prerequisites']}
        self.assertEqual((st['safety_policy'], st['runtime_guard_binding']), ('VERIFIED', 'NOT_VERIFIED'))
        lc = open(os.path.join(bf.REPO, 'ops/factory/v2/lifecycle.py')).read()
        self.assertIn("reasons.append('FACTORY execution refused: no trusted runtime guard/release verifier", lc)


if __name__ == '__main__':
    unittest.main(verbosity=2)
