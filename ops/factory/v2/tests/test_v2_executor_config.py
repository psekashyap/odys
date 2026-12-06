"""Tests for B2/B4 executor_config.py (stdlib unittest).

  nice -n 19 python3 -I -B ops/factory/v2/tests/test_v2_executor_config.py

The Go side strict-decodes the fixtures this module writes (arena/cmd/arena-gate executor_config_fixtures_test.go); this test regenerates
them and requires byte equality with the committed copies (REGEN=1 rewrites them), so Python and Go read the same bytes. Every
record is also checked with the frozen iface validators (I5 executor-config.v1).
"""
import hashlib
import json
import os
import re
import shutil
import stat
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import common  # noqa: E402
from v2 import executor_config as xc  # noqa: E402
from v2.iface import executor as iexec  # noqa: E402
from v2.iface import fault as ifault  # noqa: E402
from v2.iface import world as iworld  # noqa: E402

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(HERE))))
ARENA = os.path.join(REPO, 'arena')
FIXTURES = os.path.join(ARENA, 'cmd', 'arena-gate', 'testdata', 'executor-config')

# The fixture world is arena-gate's v2World (day5 small_sparse seed 47001, HEALTHY_LOW): its first targetable service and its
# PostgreSQL datastore (probed from the generated world; the Go fixture test re-checks both against Generate).
TARGET = 'svc-002'
POSTGRES = 'ds-001'


def plan(**kw):
    p = {'schema': xc.PLAN_SCHEMA, 'scenario': 'E2', 'front_door_peak_milli_rps': 665,
         'timing': {'observation_window_s': 1200, 'baseline_s': 300, 'onset_jitter_s': 30, 'recovery_observation_s': 60,
                    'recovery_grace_s': 180},
         'phase_policy': {'baseline_consecutive': 2, 'baseline_poll_s': 20, 'baseline_timeout_s': 240, 'healthy_min_observation_s': 180,
                          'effect_min_evidence_s': 90, 'effect_consecutive': 3, 'effect_poll_s': 10, 'recovery_min_evidence_s': 30,
                          'recovery_consecutive': 2, 'recovery_poll_s': 10},
         'targeted_load': [{'service': TARGET, 'milli_rps': 100}],
         'datastore_by_step': {'m1': POSTGRES}}
    p.update(kw)
    return {k: v for k, v in p.items() if v is not None}


def fault_requirements():
    return ifault.example()


def contract(offset=420, ttl=300, family='F04', target=None):
    fr = fault_requirements()
    return {'contract_id': 'b2-fixture.F04.c1', 'scientific_sha256': '5' * 64,
            'schedule': {'steps': [{'step_id': 'm1', 'family': family, 'offset_s': offset, 'ttl_s': ttl}]},
            'members': {'compound_spec': None, 'by_step': {'m1': {
                'family': family, 'actuator': 'F-PG-LOCK-CONTENTION', 'target': {'service': target or TARGET, 'slot': 'd0'},
                'fault_requirements': {'schema': fr['schema'], 'sha256': fr['content_sha256']},
                'derivation_input': {'schema': 'odys.factory.v2.derivation-input.v1', 'sha256': '6' * 64}}}}}


AT = '2026-11-04T12:00:00Z'
DERIVATION = {'method': 'healthy queue-depth / rate quantile', 'evidence_ids': ['small-sparse-s4711/gate-a#healthy'], 'quantile': 0.99}
ANCHOR_IFACE = 'max_inflight_s' in repr(iexec.RECOVERY_ANCHOR.__dict__)  # iface I5 1.6


ANCHOR_C = lambda: contract(target='svc-orders')  # noqa: E731  (the I1 example world's fault target)


def profile_variant(edges):
    """The I1 example world with another dependency graph, and its measurement re-referenced."""
    prof = {k: v for k, v in iworld.example_profile().items() if k != 'content_sha256'}
    prof['dependency_graph'] = dict(prof['dependency_graph'], edges=edges)
    prof = common.stamp(prof)
    m = {k: v for k, v in MEAS().items() if k != 'content_sha256'}
    m['world_profile'] = {'schema': prof['schema'], 'sha256': prof['content_sha256']}
    return prof, common.stamp(m)


def long_world(timeout_ms=100000, source=None):
    """The I1 example world with a long synchronous edge timeout (a large in-flight bound), and its measurement re-referenced."""
    prof = {k: v for k, v in iworld.example_profile().items() if k != 'content_sha256'}
    prof['dependency_graph'] = dict(prof['dependency_graph'], edges=[dict(e, timeout_ms=timeout_ms) if e['kind'] == 'sync_http' else e
                                                                     for e in prof['dependency_graph']['edges']])
    if source:
        prof['world'] = dict(prof['world'], source=source)
        if source == 'discovery':
            prof['world'].update(environment={'schema': iworld.ENVIRONMENT_SCHEMA, 'sha256': '7' * 64}, generator=None, bundle_sha256=None)
    prof = common.stamp(prof)
    m = {k: v for k, v in MEAS().items() if k != 'content_sha256'}
    m['world_profile'] = {'schema': prof['schema'], 'sha256': prof['content_sha256']}
    return prof, common.stamp(m)


def anchored(test, p, **kw):
    """build() of an anchored plan: refused with the N-5 gate reason while the gate is closed (lead ruling, delta-3 N-5); the
    record once it opens (and iface I5 carries max_inflight_s, 1.6)."""
    if not xc.RECOVERY_ANCHOR_ENABLED:
        with test.assertRaisesRegex(xc.ExecutorConfigError, 'recovery_anchor disabled pending N-5'):
            build(p, **kw)
        return None
    if ANCHOR_IFACE:
        return build(p, **kw)
    with test.assertRaises(xc.ExecutorConfigError):
        build(p, **kw)
    return None


def FULL_PLAN():
    """The Go fixture plan: every optional options-v2 / world-overrides key."""
    return plan(drain_policy={'queue_depth_floor': 8, 'queue_depth_factor': 1.6, 'rate_factor': 1.3, 'rate_slack_rps': 1.5, 'lookback_s': 45,
                              'derivation': DERIVATION},
                pre_injection_screen={'amplification': 4, 'stress': 1.5, 'ceiling_rps': 300},
                scrape_interval_s=5,  # the anchor's bound is world-specific: tested against the I1 example world, not this fixture
                latency_buckets={'min_s': 0.005, 'max_s': 2.0, 'relative_width': 0.15})


def MEAS():
    """The iface 1.5 example world-measurement (gate_a.harness_check_latency_s 3.2 s MEASURED, world level)."""
    return iworld.example_measurement()


def build(p=None, c=None, fr='default', **kw):
    kw.setdefault('measurement', MEAS())
    kw.setdefault('world_profile', iworld.example_profile())
    return xc.build(c or contract(), p or plan(), {'m1': fault_requirements()} if fr == 'default' else fr, produced_at=AT, **kw)


class Determinism(unittest.TestCase):
    def test_same_inputs_same_record_and_iface_valid(self):
        a, b = build(), build(json.loads(json.dumps(plan())))
        self.assertEqual(a, b)
        self.assertEqual(iexec.validate(a), [])
        self.assertEqual(a['contract_sha256'], contract()['scientific_sha256'])
        self.assertEqual(a['experiment_options_sha256'], hashlib.sha256(common.canonical(a['experiment_options'])).hexdigest())
        self.assertEqual(a['experiment_options']['schema'], 'arena.episodeharness.experiment-options.v2')
        self.assertEqual(a['experiment_options']['phase_policy']['version'], 'arena.phase-policy.v2')
        self.assertEqual(a['experiment_options']['timing']['faults'], [{'onset_s': 420, 'ttl_s': 300}])
        rev = {k: plan()[k] for k in reversed(list(plan()))}
        self.assertEqual(build(rev)['content_sha256'], a['content_sha256'])

    def test_files_are_exactly_canonical_bytes_write_once(self):
        d1, d2 = tempfile.mkdtemp(), tempfile.mkdtemp()
        try:
            r1 = xc.write(contract(), plan(), d1, {'m1': fault_requirements()}, produced_at=AT, measurement=MEAS())
            xc.write(contract(), plan(), d2, {'m1': fault_requirements()}, produced_at=AT, measurement=MEAS())
            for n, doc, sha in (('EXPERIMENT-OPTIONS.json', r1['experiment_options'], r1['experiment_options_sha256']),
                                ('WORLD-OVERRIDES.json', r1['world_overrides'], r1['world_overrides_sha256']),
                                ('EXECUTOR-CONFIG.json', r1, None)):
                with open(os.path.join(d1, n), 'rb') as f1, open(os.path.join(d2, n), 'rb') as f2:
                    raw = f1.read()
                    self.assertEqual(raw, f2.read(), n)
                self.assertEqual(raw, common.canonical(doc), n)
                if sha:
                    self.assertEqual(hashlib.sha256(raw).hexdigest(), sha, n)
                self.assertEqual(stat.S_IMODE(os.stat(os.path.join(d1, n)).st_mode), 0o444)
            w = xc.env_for(r1, d1)
            self.assertEqual(w['env'][xc.ENV_OPTIONS_SHA], r1['experiment_options_sha256'])
            self.assertEqual(w['env'][xc.ENV_OPTIONS], os.path.join(d1, 'EXPERIMENT-OPTIONS.json'))
            self.assertEqual(w['episode_config_patch']['episode']['world']['world_overrides'], r1['world_overrides'])
            with self.assertRaises(FileExistsError):
                xc.write(contract(), plan(), d1, {'m1': fault_requirements()}, produced_at=AT, measurement=MEAS())
        finally:
            for d in (d1, d2):
                for n in os.listdir(d):
                    os.chmod(os.path.join(d, n), 0o600)
                shutil.rmtree(d)

    def test_absent_overrides_are_null(self):
        r = build(plan(targeted_load=None, datastore_by_step=None), fr=None)
        self.assertIsNone(r['world_overrides'])
        self.assertIsNone(r['world_overrides_sha256'])
        self.assertIsNone(r['wiring']['world_overrides_path'])
        self.assertEqual(r['experiment_options']['targeted_load'], [])
        self.assertEqual(iexec.validate(r), [])


class Bounds(unittest.TestCase):
    def refused(self, p=None, c=None, fr='default'):
        with self.assertRaises(xc.ExecutorConfigError):
            build(p, c, fr)

    def test_refusals(self):
        t = plan()['timing']
        self.refused(plan(schema='x'))
        self.refused(dict(plan(), extra=1))
        self.refused(plan(scenario='E5'))
        self.refused(plan(scenario='E1'))  # one scheduled fault is not an E1
        self.refused(plan(timing=dict(t, observation_window_s=3600)))
        self.refused(plan(timing=dict(t, baseline_s=119)))
        self.refused(c=contract(offset=359))
        self.refused(plan(timing=dict(t, recovery_grace_s=62)))
        self.refused(c=contract(ttl=1200 - 420 - 30 - 60 + 1))
        pp = plan()['phase_policy']
        self.refused(plan(phase_policy=None))
        self.refused(plan(phase_policy=dict(pp, effect_poll_s=1)))
        self.refused(plan(phase_policy=dict(pp, recovery_consecutive=61)))
        self.refused(plan(phase_policy=dict(pp, effect_min_evidence_s=280)))
        self.refused(plan(phase_policy=dict(pp, recovery_min_evidence_s=31)))  # slack 19 s < the default's 20 s
        self.refused(plan(phase_policy=dict(pp, version='arena.phase-policy.v2')))  # the version is the producer's, not the plan's
        self.refused(plan(phase_policy=dict(pp, baseline_timeout_s=1700)))  # m-3: over 3599 s with the overheads
        self.refused(plan(targeted_load=[{'service': TARGET, 'milli_rps': 3001}]))
        self.refused(plan(targeted_load=[{'service': TARGET, 'milli_rps': 2336}]))  # 665 + 2336 > the 3000 ingress ceiling
        self.refused(plan(targeted_load=[{'service': 'svc-000', 'milli_rps': 1}]))
        self.refused(plan(targeted_load=[{'service': 'svc-2', 'milli_rps': 1}, {'service': 'svc-1', 'milli_rps': 1}]))
        self.refused(plan(replicas=[{'service': TARGET, 'replicas': 4}]))
        self.refused(plan(lock_timeouts=[{'datastore': POSTGRES, 'lock_timeout_ms': 250}]), fr=None)
        self.refused(plan(lock_timeouts=[{'datastore': POSTGRES, 'lock_timeout_ms': 1000}]), fr=None)
        self.refused(c={'contract_id': 'x'})

    def test_budget_matches_go(self):
        tm = dict(plan()['timing'], faults=[{'onset_s': 420, 'ttl_s': 300}])
        b = xc.budget(tm, plan()['phase_policy'])
        self.assertEqual(b, {'baseline_s': 260, 'span_s': 1200, 'in_run_context_s': 300 + 120 + 260 + 1200, 'total_s': 300 + 120 + 260 + 1200 + 360})
        # the B1 edge: the widest DefaultPhasePolicy window is 2504 s
        edge = {'observation_window_s': 2504, 'baseline_s': 120, 'faults': [{'onset_s': 180, 'ttl_s': 2504 - 180 - 30 - 60 - 180}],
                'onset_jitter_s': 30, 'recovery_observation_s': 60, 'recovery_grace_s': 180}
        self.assertEqual(xc.budget(edge)['total_s'], 3599)
        self.assertEqual(xc.budget(dict(edge, observation_window_s=2505))['total_s'], 3600)


class F04LockTimeout(unittest.TestCase):
    """B4: F04's declared mechanism lock_timeout_ms (I2) reaches world_overrides.lock_timeouts."""

    def test_derived_from_the_member_requirements(self):
        want = fault_requirements()['mechanism']['params']['lock_timeout_ms']['value']
        r = build()
        self.assertEqual(r['world_overrides']['lock_timeouts'], [{'datastore': POSTGRES, 'lock_timeout_ms': want}])

    def test_agreeing_plan_kept_disagreeing_or_unnamed_refused(self):
        want = fault_requirements()['mechanism']['params']['lock_timeout_ms']['value']
        self.assertEqual(build(plan(lock_timeouts=[{'datastore': POSTGRES, 'lock_timeout_ms': want}]))['world_overrides']['lock_timeouts'],
                         [{'datastore': POSTGRES, 'lock_timeout_ms': want}])
        with self.assertRaises(xc.ExecutorConfigError):
            build(plan(lock_timeouts=[{'datastore': POSTGRES, 'lock_timeout_ms': want + 100}]))
        with self.assertRaises(xc.ExecutorConfigError):
            build(plan(datastore_by_step=None))
        other = dict(fault_requirements(), content_sha256='7' * 64)
        with self.assertRaises(xc.ExecutorConfigError):  # not the member's pinned requirements record
            build(fr={'m1': other})

    def test_other_family_ignores_mechanism(self):
        self.assertNotIn('lock_timeouts', build(plan(), contract(family='F05'))['world_overrides'])


class LatencyBuckets(unittest.TestCase):
    """Histogram refinement: the arena.telemetry.latency-buckets.log.v1 rule (Go: worldgen LatencyBucketBounds)."""

    def test_rule_and_resolution(self):
        b = xc.latency_bucket_bounds(0.005, 2.0, 0.15)
        self.assertEqual(len(b), 44)
        self.assertEqual(b[:4], [0.005, 0.00575, 0.0066125, 0.00760438])  # iterative: round6(0.0066125 x 1.15)
        self.assertEqual(b, iexec.log_buckets(0.005, 2.0, 0.15)['bounds_s'])
        self.assertTrue(b[-2] < 2.0 <= b[-1])
        r = xc.latency_resolution(b)
        self.assertAlmostEqual(r['max_relative_width'], 0.15, places=4)
        for bad in ((0.00005, 1, 0.1), (0.01, 31, 0.1), (0.1, 0.1, 0.1), (0.01, 1, 0.019), (0.01, 1, 1.01), (0.0001, 30, 0.05), (0.5, 1, 1.0)):
            with self.assertRaises(xc.ExecutorConfigError):
                xc.latency_bucket_bounds(*bad)

    def test_range_from_a_measured_histogram(self):
        cum = {'0.005': 0, '0.01': 10, '0.025': 300, '0.05': 800, '0.1': 980, '0.25': 999, '0.5': 1000, '+Inf': 1000}
        self.assertEqual(xc.latency_range_from_histogram(cum), (0.005, 0.25))  # q 0.999 = 999 of 1000 is in (0.1, 0.25]
        self.assertEqual(xc.latency_range_from_histogram(cum, floor_s=1.0), (0.005, 1.0))
        with self.assertRaises(xc.ExecutorConfigError):
            xc.latency_range_from_histogram({'0.1': 0, '+Inf': 10})
        with self.assertRaises(xc.ExecutorConfigError):
            xc.latency_range_from_histogram({'0.1': 0, '+Inf': 0})

    def test_override_emitted(self):
        r = xc._latency_buckets({'min_s': 0.005, 'max_s': 2.0, 'relative_width': 0.15})
        self.assertEqual(r['rule'], 'arena.telemetry.latency-buckets.log.v1')
        self.assertEqual(r['bounds_s'], xc.latency_bucket_bounds(0.005, 2.0, 0.15))
        with self.assertRaises(xc.ExecutorConfigError):
            xc._latency_buckets({'min_s': 0.005, 'max_s': 2.0})
        rec = build(plan(latency_buckets={'min_s': 0.005, 'max_s': 2.0, 'relative_width': 0.15}))
        self.assertEqual(rec['world_overrides']['latency_buckets'], r)
        self.assertEqual(r, iexec.log_buckets(0.005, 2.0, 0.15))
        self.assertEqual(iexec.validate(rec), [])

    def test_go_fixture(self):
        """LATENCY-BUCKETS.json is this rule's output; worldgen validates it against its own rule (executor_config_fixtures_test.go)."""
        doc = xc._latency_buckets({'min_s': 0.005, 'max_s': 2.0, 'relative_width': 0.15})
        p = os.path.join(FIXTURES, 'LATENCY-BUCKETS.json')
        if os.environ.get('REGEN') == '1':
            with open(p, 'wb') as f:
                f.write(common.canonical(doc))
        with open(p, 'rb') as f:
            self.assertEqual(f.read(), common.canonical(doc))


class MoreOptions(unittest.TestCase):
    """drain_policy, pre_injection_screen, recovery_anchor and the jitter / scrape-interval rule."""

    def test_bounds_and_emission(self):
        o = {'drain_policy': xc._drain_policy({'queue_depth_floor': 8, 'queue_depth_factor': 1.6, 'rate_factor': 1.3, 'rate_slack_rps': 1.5,
                                               'lookback_s': 45, 'derivation': DERIVATION}),
             'pre_injection_screen': xc._screen({'amplification': 4, 'stress': 1.5, 'ceiling_rps': 300}),
             'recovery_anchor': xc._anchor({'mode': 'after_restore_tail', 'tail_s': 2}, iworld.example_profile(), MEAS(), None, ['svc-orders'])}
        self.assertEqual(o['recovery_anchor'], {'mode': 'after_restore_tail', 'tail_s': 2, 'max_inflight_s': 2.01,
                                                'max_inflight_provenance': 'DECLARED'})
        self.assertEqual(o['pre_injection_screen']['metric'], 'internal_http_rps')
        for f, bad in ((xc._drain_policy, {'queue_depth_floor': 101, 'queue_depth_factor': 2, 'rate_factor': 1.5, 'rate_slack_rps': 2, 'lookback_s': 30,
                                           'derivation': DERIVATION}),
                       (xc._drain_policy, {'queue_depth_floor': 5, 'queue_depth_factor': 5.5, 'rate_factor': 1.5, 'rate_slack_rps': 2, 'lookback_s': 30,
                                           'derivation': DERIVATION}),
                       (xc._drain_policy, {'queue_depth_floor': 5, 'queue_depth_factor': 2, 'rate_factor': 1.5, 'rate_slack_rps': 60.5, 'lookback_s': 30,
                                           'derivation': DERIVATION}),
                       (xc._drain_policy, {'queue_depth_floor': 8, 'queue_depth_factor': 2, 'rate_factor': 1.5, 'rate_slack_rps': 2, 'lookback_s': 30}),
                       (xc._drain_policy, {'queue_depth_floor': 5, 'queue_depth_factor': 2, 'rate_factor': 1.5, 'rate_slack_rps': 2, 'lookback_s': 31}),
                       (xc._drain_policy, {'queue_depth_floor': 8, 'queue_depth_factor': 2, 'rate_factor': 1.5, 'rate_slack_rps': 2, 'lookback_s': 30,
                                           'derivation': dict(DERIVATION, quantile=1)}),
                       (xc._drain_policy, {'queue_depth_floor': 5, 'queue_depth_factor': 2, 'rate_factor': 1.5, 'rate_slack_rps': 2, 'lookback_s': 30.5}),
                       (xc._screen, {'amplification': 4, 'stress': 1.5, 'ceiling_rps': 300.5}),
                       (xc._screen, {'amplification': 0.5, 'stress': 1.5, 'ceiling_rps': 100}),
                       (lambda a: xc._anchor(a, iworld.example_profile(), MEAS(), None, ['svc-orders']), {'mode': 'calls_started_after_removal', 'tail_s': 2}),
                       (lambda a: xc._anchor(a, iworld.example_profile(), MEAS(), None, ['svc-orders']), {'mode': 'after_restore_tail', 'tail_s': 301}),
                       (lambda a: xc._anchor(a, iworld.example_profile(), MEAS(), None, ['svc-orders']), {'mode': 'after_restore_tail', 'tail_s': 3})):  # > 2.01 s
            with self.assertRaises(xc.ExecutorConfigError):
                f(bad)

    def test_jitter_below_scrape_interval_refused(self):
        t = plan()['timing']
        with self.assertRaises(xc.ExecutorConfigError):
            build(plan(scrape_interval_s=10, timing=dict(t, onset_jitter_s=9)))
        rec = build(plan(scrape_interval_s=10, timing=dict(t, onset_jitter_s=10)))
        self.assertEqual(rec['experiment_options']['scrape_interval_s'], 10)
        self.assertEqual(iexec.validate(rec), [])

    def test_tail_in_window_and_budget(self):
        tm = dict(plan()['timing'], faults=[{'onset_s': 420, 'ttl_s': 300}])
        self.assertEqual(xc.budget(tm, plan()['phase_policy'], 600)['span_s'], 420 + 30 + 300 + 180 + 600 + 60)
        t = plan()['timing']
        prof, m = long_world()  # in-flight bound ~200 s
        anchored(self, plan(timing=dict(t, observation_window_s=1010, recovery_grace_s=263), recovery_anchor={'mode': 'after_restore_tail', 'tail_s': 200}),
                 c=ANCHOR_C(), world_profile=prof, measurement=m)
        with self.assertRaises(xc.ExecutorConfigError):  # 420 + 30 + 300 + 200 + 60 = 1010 > 1009
            build(plan(timing=dict(t, observation_window_s=1009, recovery_grace_s=263), recovery_anchor={'mode': 'after_restore_tail', 'tail_s': 200}),
                  ANCHOR_C(), world_profile=prof, measurement=m)

    def test_full_build_when_the_iface_knows_the_keys(self):
        rec = anchored(self, plan(drain_policy={'queue_depth_floor': 8, 'queue_depth_factor': 1.6, 'rate_factor': 1.3, 'rate_slack_rps': 1.5,
                                                'lookback_s': 45, 'derivation': DERIVATION},
                                  pre_injection_screen={'amplification': 4, 'stress': 1.5, 'ceiling_rps': 300},
                                  recovery_anchor={'mode': 'after_restore_tail', 'tail_s': 2}, scrape_interval_s=5), c=ANCHOR_C())
        if rec is None:
            return
        self.assertEqual(iexec.validate(rec), [])
        for k in ('drain_policy', 'pre_injection_screen', 'recovery_anchor', 'scrape_interval_s'):
            self.assertIn(k, rec['experiment_options'])
        self.assertEqual(rec['experiment_options']['recovery_anchor']['max_inflight_s'], 2.01)


class DiscoveryLag(unittest.TestCase):
    """F TestF101 follow-up: recovery_observation_s >= closing + max(20 s, discovery_lag_s + recovery poll)."""

    def pp(self, **kw):
        return dict(plan()['phase_policy'], **kw)

    def test_boundary(self):
        tm = dict(plan()['timing'], faults=[{'onset_s': 420, 'ttl_s': 300}])
        for lag, prov in ((10, 'MEASURED'), (9.9, 'DECLARED'), (0.5, 'ESTIMATE')):
            q = xc._phase_policy(self.pp(discovery_lag_s=lag, discovery_lag_provenance=prov), tm)  # the executor rule admits it
            self.assertEqual((q['discovery_lag_s'], q['discovery_lag_provenance']), (lag, prov))
            with self.assertRaises(xc.ExecutorConfigError):  # gen-f MINOR-8: the lag comes from the measurement, not the plan
                build(plan(phase_policy=self.pp(discovery_lag_s=lag, discovery_lag_provenance=prov)))
        for kw in ({'discovery_lag_s': 10.5, 'discovery_lag_provenance': 'MEASURED'}, {'discovery_lag_s': 5},
                   {'discovery_lag_provenance': 'MEASURED'}, {'discovery_lag_s': 5, 'discovery_lag_provenance': 'GUESS'},
                   {'discovery_lag_s': 61, 'discovery_lag_provenance': 'MEASURED'},
                   {'recovery_min_evidence_s': 31, 'discovery_lag_s': 0.5, 'discovery_lag_provenance': 'MEASURED'}):
            with self.assertRaises(xc.ExecutorConfigError, msg=str(kw)):
                xc._phase_policy(self.pp(**kw), tm)

    def test_go_mirror(self):
        e = open(os.path.join(ARENA, 'internal/episodeharness/experiment_options.go')).read()
        self.assertIn('json:"discovery_lag_s,omitempty"', e)
        self.assertIn('json:"discovery_lag_provenance,omitempty"', e)
        self.assertRegex(e, r'MaxDiscoveryLagS\s*=\s*%d\b' % xc.MAX_DISCOVERY_LAG_S)
        for p in xc.DISCOVERY_LAG_PROVENANCES:
            self.assertIn('"%s": true' % p, e)


class ReviewFixes(unittest.TestCase):
    """REVIEW-GO-SEMANTICS-GEN-B-2ffda60 MAJOR-2/3, MINOR-1/2/4, NITs."""

    def pp(self, **kw):
        return dict(plan()['phase_policy'], **kw)

    def refused(self, p, c=None):
        with self.assertRaises(xc.ExecutorConfigError):
            build(p, c)

    def test_non_vacuity_floors(self):
        for kw in ({'effect_min_evidence_s': 14}, {'recovery_min_evidence_s': 14}, {'healthy_min_observation_s': 14},
                   {'effect_consecutive': 1}, {'recovery_consecutive': 1}, {'baseline_timeout_s': 39},
                   {'effect_min_evidence_s': 261, 'effect_consecutive': 3, 'effect_poll_s': 10}):  # effect stall slack 19 s
            self.refused(plan(phase_policy=self.pp(**kw)))
        build(plan(phase_policy=self.pp(effect_min_evidence_s=15, recovery_min_evidence_s=15, healthy_min_observation_s=15)))
        build(plan(phase_policy=self.pp(effect_min_evidence_s=260, effect_consecutive=3, effect_poll_s=10)))  # 280 = 300 - 20
        self.refused(plan(scrape_interval_s=11))  # recovery evidence 30 s < 3 x 11 s

    def test_contract_window(self):
        c = contract()
        c['acceptance'] = {'checks': [{'id': 'eff', 'role': 'effect', 'n_required': {'value': 91, 'unit': 'seconds'}}]}
        self.refused(plan(), c)
        c['acceptance']['checks'][0]['n_required']['value'] = 90
        build(plan(), c)

    def test_grace_covers_the_tail(self):
        t = plan()['timing']
        prof, m = long_world()
        with self.assertRaises(xc.ExecutorConfigError):
            build(plan(timing=dict(t, recovery_grace_s=82), recovery_anchor={'mode': 'after_restore_tail', 'tail_s': 20}), ANCHOR_C(),
                  world_profile=prof, measurement=m)
        anchored(self, plan(timing=dict(t, recovery_grace_s=83), recovery_anchor={'mode': 'after_restore_tail', 'tail_s': 20}),
                 c=ANCHOR_C(), world_profile=prof, measurement=m)

    def test_drain_derivation_and_iface(self):
        self.assertEqual(xc.drain_looser({'queue_depth_floor': 5, 'queue_depth_factor': 2, 'rate_factor': 1.5, 'rate_slack_rps': 2, 'lookback_s': 30}), [])
        rec = build(plan(drain_policy={'queue_depth_floor': 4, 'queue_depth_factor': 2, 'rate_factor': 1.2, 'rate_slack_rps': 1, 'lookback_s': 30}))
        self.assertNotIn('derivation', rec['experiment_options']['drain_policy'])
        self.assertEqual(iexec.validate(rec), [])
        rec = build(FULL_PLAN())
        self.assertEqual(rec['experiment_options']['drain_policy']['derivation'], DERIVATION)
        self.assertEqual(iexec.validate(rec), [])

    def test_produced_at_required_and_atomic_write(self):
        with self.assertRaises(xc.ExecutorConfigError):
            xc.build(contract(), plan(), {'m1': fault_requirements()})
        d = tempfile.mkdtemp()
        try:
            # a pre-existing final name refuses before anything is written, and leaves no other file or temporary behind
            open(os.path.join(d, 'EXECUTOR-CONFIG.json'), 'w').close()
            with self.assertRaises(FileExistsError):
                xc.write(contract(), plan(), d, {'m1': fault_requirements()}, produced_at=AT, measurement=MEAS())
            self.assertEqual(sorted(os.listdir(d)), ['EXECUTOR-CONFIG.json'])
        finally:
            shutil.rmtree(d)

    def test_env_carries_the_overrides_pin(self):
        rec = build()
        w = xc.env_for(rec, '/tmp/x')
        self.assertEqual(w['env'][xc.ENV_OVERRIDES_SHA], rec['world_overrides_sha256'])
        self.assertNotIn(xc.ENV_OVERRIDES_SHA, xc.env_for(build(plan(targeted_load=None, datastore_by_step=None), fr=None), '/tmp/x')['env'])

    def test_go_pins_minor5(self):
        g = lambda rel: open(os.path.join(ARENA, rel)).read()  # noqa: E731
        d, e, gate = g('internal/drainprobe/drainprobe.go'), g('internal/episodeharness/experiment_options.go'), g('cmd/arena-gate/experiment_options.go')
        for name, v in (('MaxQueueDepthFloor', xc.DRAIN_BOUNDS['queue_depth_floor'][1]), ('MaxRateSlackRPS', xc.DRAIN_BOUNDS['rate_slack_rps'][1])):
            self.assertRegex(d, r'%s\s*=\s*%s\b' % (name, v), name)
        self.assertRegex(d, r'MaxPolicyFactor\s*=\s*%s\b' % re.escape(repr(xc.DRAIN_BOUNDS['rate_factor'][1])))
        self.assertRegex(d, r'MinPolicyFactor\s*=\s*%s\b' % re.escape(repr(xc.DRAIN_BOUNDS['rate_factor'][0])))
        self.assertRegex(d, r'MinLookback\s*=\s*%d \* time.Second' % xc.DRAIN_BOUNDS['lookback_s'][0])
        self.assertRegex(d, r'MaxLookback\s*=\s*%d \* time.Second' % xc.DRAIN_BOUNDS['lookback_s'][1])
        self.assertRegex(d, r'DefaultPolicy = Policy\{QueueDepthFloor: %d, QueueDepthFactor: %d, RateFactor: %s, RateSlackRPS: %d, Lookback: %d \* time.Second\}'
                         % (xc.DRAIN_DEFAULT['queue_depth_floor'], xc.DRAIN_DEFAULT['queue_depth_factor'], xc.DRAIN_DEFAULT['rate_factor'],
                            xc.DRAIN_DEFAULT['rate_slack_rps'], xc.DRAIN_DEFAULT['lookback_s']))
        self.assertRegex(e, r'InternalCeilingRPS\s*=\s*%s\b' % re.escape(repr(xc.INTERNAL_CEILING_RPS)))
        self.assertRegex(e, r'MaxScreenFactor\s*=\s*%s\b' % re.escape(repr(xc.MAX_SCREEN_FACTOR)))
        self.assertRegex(e, r'MaxRecoveryTailS\s*=\s*%d\b' % xc.MAX_TAIL_S)
        self.assertRegex(e, r'MaxScrapeIntervalS\s*=\s*60\b')
        self.assertRegex(e, r'RuntimeScrapeInterval\s*=\s*%d \* time.Second' % xc.RUNTIME_SCRAPE_INTERVAL_S)
        self.assertRegex(e, r'MinEvidenceConsecutive\s*=\s*%d\b' % xc.MIN_EVIDENCE_CONSECUTIVE)
        self.assertIn('"%s"' % xc.ENV_OVERRIDES_SHA, gate)


class MeasuredDiscoveryLag(unittest.TestCase):
    """gen-f review MINOR-8 / iface 1.5: discovery_lag_s = max(gate_a harness_check_latency_s over world and the fault members),
    MEASURED; recovery_observation_s derived from it when the plan omits it; absent measurement refused."""

    def meas(self, per_service=None, world=True):
        m = {k: v for k, v in MEAS().items() if k != 'content_sha256'}
        m['gate_a'] = dict(m['gate_a'])
        if not world:
            m['gate_a'].pop('harness_check_latency_s')
        if per_service is not None:
            ps = dict(m['gate_a'].get('per_service') or {})
            ps[TARGET] = {'harness_check_latency_s': {'value': per_service, 'provenance': 'MEASURED', 'source': 'Gate-A checks of ' + TARGET}}
            m['gate_a']['per_service'] = ps
        return common.stamp(m)

    def test_example_measurement(self):
        self.assertEqual(iworld.validate_measurement(MEAS()), [])
        rec = build()
        pp = rec['experiment_options']['phase_policy']
        self.assertEqual((pp['discovery_lag_s'], pp['discovery_lag_provenance']), (3.2, 'MEASURED'))
        self.assertIn('max(gate_a harness_check_latency_s over world)', rec['notes'][0])
        self.assertIn(MEAS()['content_sha256'], rec['notes'][0])
        self.assertEqual(iexec.validate(rec), [])

    def test_per_service_max_and_derived_recovery_observation(self):
        m = self.meas(per_service=12.5)
        self.assertEqual(iworld.validate_measurement(m), [])
        t = {k: v for k, v in plan()['timing'].items() if k != 'recovery_observation_s'}
        rec = build(plan(timing=t), measurement=m)
        o = rec['experiment_options']
        self.assertEqual(o['phase_policy']['discovery_lag_s'], 12.5)
        # recovery closes at 30 + (2 - 1) x 10 = 40; max(20, 12.5 + 10) = 22.5 -> 62.5 -> 63 s
        self.assertEqual(o['timing']['recovery_observation_s'], 63)
        self.assertTrue(any('recovery_observation_s 63 derived' in n for n in rec['notes']))
        self.assertEqual(iexec.validate(rec), [])
        with self.assertRaises(xc.ExecutorConfigError):  # the plan's 60 s no longer fits the measured lag
            build(plan(), measurement=m)
        # with the example's 3.2 s the default 20 s slack governs: 40 + 20 = 60
        rec = build(plan(timing=t))
        self.assertEqual(rec['experiment_options']['timing']['recovery_observation_s'], 60)

    def test_absent_measurement_refused(self):
        with self.assertRaises(xc.ExecutorConfigError):
            build(measurement=None)
        with self.assertRaises(xc.ExecutorConfigError):  # no harness check latency anywhere
            build(measurement=self.meas(world=False))
        build(measurement=self.meas(world=False, per_service=4.0))  # a fault member's own value suffices


class DeltaReviewFixes(unittest.TestCase):
    """REVIEW-GO-SEMANTICS-GEN-B-DELTA-149edc6 N-1 .. N-4."""

    def test_inflight_bound_from_the_world(self):
        # per node: H(frontdoor) = 1000 ms x 2 + 10 ms backoff = 2.01 s; H(svc-orders) = pg-main lock 0.5 s; the front door's
        # cap already covers the lock it waits on, so nested times never add (delta-2 bound soundness)
        self.assertEqual(xc.max_inflight(iworld.example_profile(), MEAS(), targets=['svc-orders']), (2.01, 'DECLARED'))
        prof, m = long_world(5000)
        self.assertEqual(xc.max_inflight(prof, m, targets=['svc-orders'])[0], 10.01)
        with self.assertRaises(xc.ExecutorConfigError):  # the measurement of another world
            xc.max_inflight(prof, MEAS())
        with self.assertRaises(xc.ExecutorConfigError):  # no world profile
            xc._anchor({'mode': 'after_restore_tail', 'tail_s': 2})
        with self.assertRaises(xc.ExecutorConfigError):  # a target outside the world
            xc.max_inflight(iworld.example_profile(), MEAS(), targets=['svc-nope'])

    def test_reviewer_p2_p3(self):
        sync = lambda a, b: {'from': a, 'to': b, 'kind': 'sync_http', 'slot': None, 'timeout_ms': 1000,  # noqa: E731
                             'retries': {'value': 1, 'provenance': 'DECLARED', 'source': 'worldgen retry_budget'}}
        ds = {'from': 'svc-orders', 'to': 'pg-main', 'kind': 'datastore', 'slot': 'pg-main'}
        # P2 frontdoor -> svc-orders -> svc-worker (sync): H(svc-orders) = 2.01 + 0.5 = 2.51 (the old path sum: 4.52)
        p2, m2 = profile_variant([sync('frontdoor', 'svc-orders'), sync('svc-orders', 'svc-worker'), ds])
        self.assertEqual(xc.max_inflight(p2, m2, targets=['svc-worker'])[0], 2.51)
        # P3 frontdoor calls svc-orders and svc-worker sequentially: H(frontdoor) = 2.01 + 2.01 = 4.02 (the old max: 2.51)
        p3, m3 = profile_variant([sync('frontdoor', 'svc-orders'), sync('frontdoor', 'svc-worker'), ds])
        self.assertEqual(xc.max_inflight(p3, m3, targets=['svc-orders'])[0], 4.02)

    def test_backoff_default_only_for_worldgen_worlds(self):
        prof, m = long_world(1000, source='discovery')
        with self.assertRaises(xc.ExecutorConfigError):
            xc.max_inflight(prof, m, targets=['svc-orders'])
        d, prov = xc.max_inflight(prof, m, {'value_ms': 50, 'provenance': 'MEASURED', 'source': 'discovery retry config'}, ['svc-orders'])
        self.assertEqual(d, 2.05)

    def test_tail_above_the_bound_refused(self):
        with self.assertRaises(xc.ExecutorConfigError):
            build(plan(recovery_anchor={'mode': 'after_restore_tail', 'tail_s': 3}), ANCHOR_C())
        anchored(self, plan(recovery_anchor={'mode': 'after_restore_tail', 'tail_s': 2}), c=ANCHOR_C())

    def test_derivation_cites_measurement_evidence(self):
        bad = dict(DERIVATION, evidence_ids=['w#healthy_episode'])
        with self.assertRaises(xc.ExecutorConfigError):
            build(plan(drain_policy={'queue_depth_floor': 8, 'queue_depth_factor': 2, 'rate_factor': 1.5, 'rate_slack_rps': 2, 'lookback_s': 30,
                                     'derivation': bad}))
        build(plan(drain_policy={'queue_depth_floor': 8, 'queue_depth_factor': 2, 'rate_factor': 1.5, 'rate_slack_rps': 2, 'lookback_s': 30,
                                 'derivation': DERIVATION}))

    def test_declared_scrape_never_lowers_the_floor(self):
        pp = dict(plan()['phase_policy'], effect_min_evidence_s=14)
        with self.assertRaises(xc.ExecutorConfigError):
            xc._phase_policy(pp, dict(plan()['timing'], faults=[{'onset_s': 420, 'ttl_s': 300}]), 0.5)  # NEWa: 3 x max(0.5, 5)

    def test_every_n_required_unit(self):
        # example measurement rates: requests 0.5/s, operations 0.8/s (pg-main), messages 0.4167/s, windows 1/15 s
        def c(unit, value, role='effect', inflation=1.0):
            k = contract()
            k['acceptance'] = {'checks': [{'id': 'x', 'role': role, 'n_required': {'value': value, 'unit': unit},
                                           'n_effective_rule': {'inflation': inflation}}]}
            return k
        build(plan(), c('operations', 72))           # 72 / 0.8 = 90 s = effect_min_evidence_s
        with self.assertRaises(xc.ExecutorConfigError):
            build(plan(), c('operations', 73))       # 91.25 s
        with self.assertRaises(xc.ExecutorConfigError):
            build(plan(), c('operations', 60, inflation=1.3))   # 97.5 s
        build(plan(), c('requests', 45))             # 90 s
        build(plan(), c('windows', 6))               # 90 s
        with self.assertRaises(xc.ExecutorConfigError):
            build(plan(), c('messages', 38))         # 91.2 s
        for unit in ('events', 'observations'):     # no rate: refused
            with self.assertRaises(xc.ExecutorConfigError):
                build(plan(), c(unit, 1))
        build(plan(), c('seconds', 300, role='stationarity'))   # baseline_s 300
        with self.assertRaises(xc.ExecutorConfigError):
            build(plan(), c('seconds', 301, role='stationarity'))
        at = c('operations', 72)
        at['at_rate'] = {'rates_per_s': {'operations': 0.5}}     # min(contract 0.5, measured 0.8): 144 s
        with self.assertRaises(xc.ExecutorConfigError):
            build(plan(), at)
        at['at_rate'] = {'rates_per_s': {'operations': 2.0}}     # min(2.0, 0.8) = 0.8: the faster contract rate never shortens it
        build(plan(), at)
        at['acceptance']['checks'][0]['n_required']['value'] = 73
        with self.assertRaises(xc.ExecutorConfigError):
            build(plan(), at)


class AnchorGate(unittest.TestCase):
    """Lead gate (delta-3 N-5): every plan declaring a recovery_anchor is refused, whatever its tail."""

    def test_gate_constants_pinned_together(self):
        # delta-4 G-1: the Go gate (episodeharness RecoveryAnchorEnabled) and this one are the same value and reason
        e = open(os.path.join(ARENA, 'internal/episodeharness/experiment_options.go')).read()
        self.assertRegex(e, r'const RecoveryAnchorEnabled = %s\b' % ('true' if xc.RECOVERY_ANCHOR_ENABLED else 'false'))
        self.assertIn('const RecoveryAnchorDisabled = "%s"' % xc.RECOVERY_ANCHOR_DISABLED, e)

    def test_refused(self):
        self.assertFalse(xc.RECOVERY_ANCHOR_ENABLED)
        for tail in (1, 2, 3):
            with self.assertRaisesRegex(xc.ExecutorConfigError, '^recovery_anchor disabled pending N-5$'):
                build(plan(recovery_anchor={'mode': 'after_restore_tail', 'tail_s': tail}), ANCHOR_C())
        build(plan())  # without the key nothing changes


class GoMirror(unittest.TestCase):
    """The Python mirrors equal the Go constants (source text)."""

    def go(self, rel):
        with open(os.path.join(ARENA, rel)) as f:
            return f.read()

    def test_constants(self):
        e = self.go('internal/episodeharness/experiment_options.go')
        for name, want in (('MaxExperimentWallClock', '3599 * time.Second'), ('ExperimentDeployOverhead', '%d * time.Second' % xc.DEPLOY_S),
                           ('ExperimentWarmOverhead', '%d * time.Second' % xc.WARM_S),
                           ('ExperimentTeardownOverhead', '%d * time.Second' % xc.TEARDOWN_S),
                           ('ExperimentFinalizeOverhead', '%d * time.Second' % xc.FINALIZE_S),
                           ('MinPhasePoll', '%d * time.Second' % xc.MIN_PHASE_POLL_S), ('MaxPhaseConsecutive', str(xc.MAX_PHASE_CONSECUTIVE)),
                           ('RecoveryDiscoveryLag', '%d * time.Second' % xc.RECOVERY_DISCOVERY_LAG_S),
                           ('RecoveryMargin', '%d * time.Second' % xc.RECOVERY_MARGIN_S),
                           ('ExperimentOptionsSchema', '"%s"' % xc.OPTIONS_V1), ('ExperimentOptionsSchemaV2', '"%s"' % xc.OPTIONS_V2),
                           ('ExperimentPhasePolicyVersion', '"%s"' % xc.PHASE_POLICY_VERSION)):
            self.assertRegex(e, r'%s\s*=\s*%s' % (name, re.escape(want)), name)
        for tag in xc.PHASE_KEYS + xc.TIMING_KEYS + ('phase_policy', 'targeted_load', 'version'):
            self.assertIn('json:"%s' % tag, e, tag)
        a = self.go('internal/episodeharness/adaptive.go')
        dp = a[a.index('var DefaultPhasePolicy'):a.index('// Validate refuses')]
        for k, v in xc.DEFAULT_PHASE_POLICY.items():
            go = ''.join(w.capitalize() for w in k.replace('_s', '').split('_'))
            m = re.search(r'%s:\s*([^,]+),' % go, dp)
            self.assertIsNotNone(m, go)
            val = m.group(1).strip()
            unit = {'time.Second': 1, 'time.Minute': 60}
            if val in unit:
                secs = unit[val]
            elif '*' in val:
                n, u = (x.strip() for x in val.split('*'))
                secs = int(n) * unit[u]
            else:
                secs = int(val)
            self.assertEqual(secs, v, go)
        o = self.go('internal/worldgen/overrides.go')
        for name, v in (('MaxReplicaOverride', xc.MAX_REPLICAS), ('MinLockTimeoutMs', xc.LOCK_TIMEOUT_OPEN[0]),
                        ('MaxLockTimeoutMs', xc.LOCK_TIMEOUT_OPEN[1]), ('MaxTargetedStreams', xc.MAX_STREAMS),
                        ('MaxTargetedStreamMilliRPS', xc.MAX_STREAM_MILLI_RPS)):
            self.assertRegex(o, r'%s\s*=\s*%d\b' % (name, v), name)
        self.assertIn('"%s"' % xc.WORLD_OVERRIDES, o)
        for name, v in (('MinLatencyRelativeWidth', xc.LATENCY_WIDTH[0]), ('MaxLatencyRelativeWidth', xc.LATENCY_WIDTH[1])):
            self.assertRegex(o, r'%s\s*=\s*%s\b' % (name, re.escape(repr(v))), name)
        self.assertIn('LatencyBucketsRule = "%s"' % xc.LATENCY_RULE, o)
        c = self.go('internal/config/config.go')
        for name, v in (('MinHistogramBuckets', xc.LATENCY_BOUNDS[0]), ('MaxHistogramBuckets', xc.LATENCY_BOUNDS[1]),
                        ('MinHistogramBoundS', xc.LATENCY_MIN_S), ('MaxHistogramBoundS', xc.LATENCY_MAX_S)):
            self.assertRegex(c, r'%s\s*=\s*%s\b' % (name, re.escape(repr(v))), name)
        g = self.go('cmd/arena-gate/experiment_options.go')
        self.assertIn('"%s"' % xc.ENV_OPTIONS, g)
        self.assertIn('"%s"' % xc.ENV_OPTIONS_SHA, g)


class GoFixtures(unittest.TestCase):
    """The committed fixtures the Go strict decoder reads are exactly what this module writes."""

    NAMES = ('EXPERIMENT-OPTIONS.json', 'WORLD-OVERRIDES.json', 'EXECUTOR-CONFIG.json')

    def test_fixtures(self):
        d = tempfile.mkdtemp()
        try:
            r = xc.write(contract(), FULL_PLAN(), d, {'m1': fault_requirements()}, produced_at=AT, measurement=MEAS(),
                         world_profile=iworld.example_profile())
            if os.environ.get('REGEN') == '1':
                os.makedirs(FIXTURES, exist_ok=True)
                for n in os.listdir(FIXTURES):
                    if n != 'LATENCY-BUCKETS.json':
                        os.chmod(os.path.join(FIXTURES, n), 0o644)
                        os.remove(os.path.join(FIXTURES, n))
                lines = []
                for n in self.NAMES:
                    shutil.copyfile(os.path.join(d, n), os.path.join(FIXTURES, n))
                    os.chmod(os.path.join(FIXTURES, n), 0o644)
                    lines.append('%s  %s\n' % (common.sha256_file(os.path.join(d, n)), n))
                with open(os.path.join(FIXTURES, 'SHA256SUMS'), 'w') as f:
                    f.write(''.join(lines))
            for n in self.NAMES:
                with open(os.path.join(d, n), 'rb') as a, open(os.path.join(FIXTURES, n), 'rb') as b:
                    self.assertEqual(a.read(), b.read(), n)
            with open(os.path.join(FIXTURES, 'SHA256SUMS')) as f:
                sums = dict(reversed(line.split()) for line in f if line.strip())
            self.assertEqual(sums['EXPERIMENT-OPTIONS.json'], r['experiment_options_sha256'])
            self.assertEqual(sums['WORLD-OVERRIDES.json'], r['world_overrides_sha256'])
            with open(os.path.join(FIXTURES, 'EXECUTOR-CONFIG.json')) as f:
                self.assertEqual(iexec.validate(json.load(f)), [])
        finally:
            for n in os.listdir(d):
                os.chmod(os.path.join(d, n), 0o600)
            shutil.rmtree(d)


if __name__ == '__main__':
    unittest.main()
