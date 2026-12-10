"""F06 (F-BAD-DEPLOY) family tests (family workstream C-F06): the generic I2 rev 1.2 requirements(world_profile, measurement, overrides,
*, policy) on the shared small / large / unseen I1 fixture worlds (as given, and with the F06 measurement.gate_a, profile.release_runtime
and science policy of tests/fixtures/families/f06/) and on the 19-service p00-shaped world. Offline, deterministic, stdlib only.

  nice -n 19 python3 -I -B -m unittest discover -s factory/tests -p 'test_f06.py'
"""
import copy
import importlib.util
import json
import math
import os
import sys
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
OPS_FACTORY = os.path.dirname(os.path.dirname(os.path.dirname(HERE)))
FIX = os.path.join(os.path.dirname(HERE), 'fixtures', 'families', 'f06')
for p in (OPS_FACTORY, HERE, FIX):
    if p not in sys.path:
        sys.path.insert(0, p)
import worlds as W  # noqa: E402
# by path, under its own name: factory/evaluator/tests/fixtures has another make_fixtures, and one interpreter (pytest) may import both
_MF = importlib.util.spec_from_file_location('f06_make_fixtures', os.path.join(FIX, 'make_fixtures.py'))
M = importlib.util.module_from_spec(_MF)
_MF.loader.exec_module(M)
from factory import common, science_policy as sp  # noqa: E402
from factory.families import base, f06, registry  # noqa: E402
from factory.iface import _v, fault, metrics, world as iw  # noqa: E402

AD = registry.ADAPTERS['F06']
ALL = M.NAMES
REQ = ('small', 'large', 'p00-19svc')   # status REQUIREMENTS under the F06 fixture policy (statuses only: anti-churn rule)
_V = {}


def views(name):
    if name not in _V:
        _V[name] = M.views(name)
    return copy.deepcopy(_V[name])


def run(name, fn='derivation', **kw):
    wp, m, ov, pol = views(name)
    wp, m, pol = kw.pop('world_profile', wp), kw.pop('measurement', m), kw.pop('policy', pol)
    return getattr(AD, fn)(wp, m, ov, policy=pol)


_D = {}


def der(name):
    if name not in _D:
        _D[name] = run(name)
    return copy.deepcopy(_D[name])


def restamp(x):
    x = dict(x)
    x.pop('content_sha256', None)
    return common.stamp(x)


def reseal(seg):
    seg.pop('sha256', None)
    seg['sha256'] = common.sha256_obj(seg)
    return seg


def sel(d):
    return [t for t in d['targets'] if t['service'] == d['selected_target']][0]


def with_p95(policy, value):
    p = copy.deepcopy(policy)
    p['minimum_effect']['F06']['ns_http_p95_rel_delta']['value'] = value
    return restamp(p)


class TestGates(unittest.TestCase):
    def test_shared_worlds_as_given(self):
        """The r3 shared fixtures exactly as given (gate_a, release_runtime on the worldgen worlds) under the F06 fixture policy."""
        want = {'small': ('REQUIREMENTS', None), 'large': ('REQUIREMENTS', None), 'unseen': ('REFUSED', 'MECHANISM')}
        pol = views('small')[3]
        for n in W.NAMES:
            rec = AD.requirements(W.world_profile(n), W.world_measurement(n), W.world_overrides(n), policy=pol)
            self.assertEqual(rec, run(n, 'requirements'), n)
            self.assertEqual((AD.i2_problems(rec), fault.validate(rec)), ([], []), n)
            self.assertEqual((rec['status'], (rec['refusal'] or {}).get('class')), want[n], n)
            self.assertEqual(rec['holds'], [])
            self.assertEqual(rec['produced_at'], W.world_profile(n)['produced_at'])
            self.assertEqual(rec['compound_roles_allowed'], ['B'])
        self.assertTrue(run('unseen', 'requirements')['refusal']['reason'].startswith('BINDING: the world profile carries no release_runtime'))

    def test_requirements_worlds(self):
        for n in REQ:
            wp, m, ov, pol = views(n)
            self.assertEqual(iw.validate_profile(wp), [], n)
            self.assertEqual(iw.validate_measurement(m), [], n)
            rec = AD.requirements(wp, m, ov, policy=pol)
            self.assertEqual(fault.validate(rec), [], n)
            self.assertEqual(AD.i2_problems(rec), [], n)
            self.assertEqual(rec['status'], 'REQUIREMENTS', n)
            d = der(n)   # selection invariant: the first FEASIBLE target in service-name order; eligible = every FEASIBLE target
            feas = [t['service'] for t in d['targets'] if t['verdict'] == 'FEASIBLE']
            self.assertEqual((d['selected_target'], feas), (feas[0], sorted(feas)), n)
            self.assertEqual(rec['target_eligibility']['eligible'], [{'service': x, 'slot': None, 'kind': 'kubernetes'} for x in feas], n)
            self.assertEqual(rec['world_profile']['sha256'], wp['content_sha256'])
            self.assertEqual((rec['remediation']['class'], rec['remediation']['action'], rec['remediation']['execute']),
                             ('rollout_undo', 'rollout_undo', True))
            self.assertEqual(rec['compound_roles_allowed'], ['B'])
            self.assertTrue(0 < rec['effect_window_s'] <= fault.MAX_EFFECT_WINDOW_S)
            self.assertEqual(rec['effect_window_s'], sel(der(n))['effect']['remediated']['effect_window_s'])
            json.dumps(rec, allow_nan=False)
        self.assertEqual(run('p00-19svc', 'requirements')['mechanism']['params']['min_running_containers']['value'], 21)

    def test_the_one_default_policy_run(self):
        """The ONE run against A's science_policy.default_policy (LEAD ruling, FAMILY-ROUND3 3): the I2 gate only, no numbers."""
        for n in ALL:
            self.assertEqual(AD.i2_problems(run(n, 'requirements', policy=sp.default_policy())), [], n)

    def test_absent_post_recovery_entries_are_named(self):
        p = copy.deepcopy(views('p00-19svc')[3])
        for m in ('ns_non2xx_ratio_delta', 'ns_http_p95_rel_delta'):
            del p['minimum_effect']['F06'][m]
        rec = run('p00-19svc', 'requirements', policy=restamp(p))
        self.assertEqual(rec['status'], 'REQUIREMENTS')
        post = {m['id']: m['params'] for m in rec['measures'] if m['id'].startswith('F06-M-POST')}
        self.assertEqual(post['F06-M-POST-NS-P95']['policy_entry_missing'], 'minimum_effect.F06.ns_http_p95_rel_delta')
        self.assertEqual(post['F06-M-POST-NS-NON2XX']['policy_entry_missing'], 'minimum_effect.F06.ns_non2xx_ratio_delta')
        self.assertNotIn('mde', post['F06-M-POST-NS-P95'])
        self.assertTrue(any(x.startswith('POLICY entries absent') for x in rec['notes']))

    def test_measures_metrics_are_in_i10(self):
        cat = metrics.names()
        for n in ALL:
            for s in run(n, 'requirements')['signals']:
                self.assertIn(s['metric'], cat)
        for n in REQ:
            rec = run(n, 'requirements')
            ids = [m['id'] for m in rec['measures']]
            self.assertEqual(ids, ['F06-M-EFFECT', 'F06-M-RECOVERY', 'F06-M-POD-IDENTITY', 'F06-M-POST-NS-NON2XX', 'F06-M-POST-NS-P95'])
            for m in rec['measures']:
                self.assertIn(m['metric'], cat, (n, m['id']))
            for s in rec['signals']:
                self.assertIn(s['metric'], cat)
            self.assertEqual([m['role'] for m in rec['measures']], ['effect'] + ['recovery'] * 4)
            for x in rec['safety_screens']:
                self.assertIn(x['class'], fault.SCREEN_CLASSES)
            self.assertEqual(rec['contract_bounds']['max_clock_skew_s']['hi'], views(n)[1]['segments'][0]['step_s'])

    def test_mechanism_params_are_prospective_and_never_v1(self):
        for n in REQ:
            wp, m, ov, pol = views(n)
            rec = AD.requirements(wp, m, ov, policy=pol)
            seal = _v.ts_epoch(m['stage']['sealed_at'])
            for k, p in rec['mechanism']['params'].items():
                self.assertEqual(set(p) >= {'value', 'provenance', 'source', 'at'}, True, (n, k))
                self.assertNotEqual(p['provenance'], 'V1_REFERENCE', (n, k))
                self.assertLessEqual(_v.ts_epoch(p['at']), seal, (n, k))
                if p['provenance'] == 'MEASURED':
                    self.assertTrue(p.get('evidence_id'), (n, k))
            for k in ('rollout_s', 'undo_s', 'harness_check_latency_s', 'in_flight_bound_s', 'max_scrape_gap_s', 'effect_start_offset_s',
                      'recovery_start_offset_s'):
                self.assertEqual(rec['mechanism']['params'][k]['provenance'], 'MEASURED', (n, k))
            self.assertEqual(set(rec['mechanism']['params']) & {'alpha', 'power', 'planning_alpha', 'family_wise_alpha'}, set())

    def test_params_pass_the_compiler_input_screen(self):
        """MAJOR-2: A's check_inputs: a MEASURED evidence_id is exactly a segment evidence_id of the measurement (no '#selector', no
        comma list) and no source cites an outcome / fault-phase word."""
        from factory import acceptance
        for n in REQ:
            wp, m, ov, pol = views(n)
            ids = {s['evidence_id'] for s in m['segments']}
            for k, p in run(n, 'requirements')['mechanism']['params'].items():
                self.assertFalse([w for w in acceptance.OUTCOME_WORDS if w in p['source'].upper()], (n, k))
                if p['provenance'] == 'MEASURED':
                    self.assertIn(p['evidence_id'], ids, (n, k))
            params = run(n, 'requirements')['mechanism']['params']
            self.assertTrue(f06.EVIDENCE_EXT)   # iface 1.11 (gen-iface b963026)
            for k in ('rollout_s', 'undo_s', 'harness_check_latency_s'):
                self.assertEqual(params[k]['evidence_key'], 'gate_a.%s' % k, (n, k))
            for k in ('effect_start_offset_s', 'recovery_start_offset_s', 'restore_to_clearance_s'):
                self.assertEqual(params[k]['evidence_ids'], [params[k]['evidence_id']], (n, k))
                self.assertNotIn('evidence_key', params[k])

    def test_evidence_key_and_ids_once_the_interface_defines_them(self):
        with mock.patch.object(f06, 'EVIDENCE_EXT', True):
            p = f06._p(1.0, 'MEASURED', 'x', '2026-11-03T23:48:00Z', 'seg-a', 'gate_a.rollout_s', ['seg-a'])
        self.assertEqual((p['evidence_id'], p['evidence_key'], p['evidence_ids']), ('seg-a', 'gate_a.rollout_s', ['seg-a']))
        with mock.patch.object(f06, 'EVIDENCE_EXT', False):
            p = f06._p(1.0, 'MEASURED', 'x', '2026-11-03T23:48:00Z', 'seg-a', 'gate_a.rollout_s', ['seg-a'])
        self.assertEqual(set(p), {'value', 'provenance', 'source', 'at', 'evidence_id'})

    def test_executor_floors_come_from_base(self):
        fl = base.executor_floors()
        self.assertEqual((f06.MAX_EXPERIMENT_WINDOW_S, f06.MIN_ONSET_AFTER_BASELINE_S), (int(fl['max_window_s']), int(fl['min_onset_after_baseline_s'])))
        tm = sel(der('p00-19svc'))['timing']
        self.assertEqual(tm['onset_s'], tm['baseline_s'] + int(fl['min_onset_after_baseline_s']))
        self.assertEqual(run('p00-19svc', 'requirements')['contract_bounds']['observation_window_s']['hi'], int(fl['max_window_s']))

    def test_deterministic_and_pure(self):
        for n in ALL:
            self.assertEqual(run(n, 'requirements'), run(n, 'requirements'), n)

    def test_fixtures_regenerate_byte_identical(self):
        for name, data in sorted(M.outputs().items()):
            with open(os.path.join(FIX, name), 'rb') as fh:
                self.assertEqual(fh.read(), data, name)

    def test_the_reviewed_plan_path_is_unchanged(self):
        self.assertIs(AD.module(), base.core)
        self.assertFalse(hasattr(AD, 'holds'))
        self.assertEqual(f06.COMPOUND_ROLES_ALLOWED, ('B',))


class TestPolicy(unittest.TestCase):
    def test_no_policy_is_a_quantified_policy_refusal(self):
        for n in ('small', 'large', 'p00-19svc'):   # unseen refuses on its binding first
            r = run(n, 'requirements', policy=None)
            self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'POLICY'), n)
            self.assertTrue(r['refusal']['reason'].startswith('POLICY: no science-policy.v1 given'), n)
            self.assertIn('minimum_effect.F06.target_non2xx_ratio_delta', r['refusal']['reason'])
            self.assertEqual(r['refusal']['numbers']['policy_given'], False)
            self.assertEqual(AD.i2_problems(r), [])

    def test_missing_effect_entry_is_named(self):
        p = copy.deepcopy(views('p00-19svc')[3])
        del p['minimum_effect']['F06']['target_non2xx_ratio_delta']
        r = run('p00-19svc', 'requirements', policy=restamp(p))
        self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'POLICY'))
        self.assertIn('has no minimum_effect.F06.target_non2xx_ratio_delta', r['refusal']['reason'])
        self.assertEqual(r['refusal']['numbers']['policy_entries_missing'], 1)

    def test_altered_policy_is_refused(self):
        p = copy.deepcopy(views('small')[3])
        p['power'] = 0.95  # not restamped
        r = run('small', 'requirements', policy=p)
        self.assertTrue(r['refusal']['reason'].startswith('POLICY: the science policy is not a valid I3'))
        self.assertEqual(r['refusal']['class'], 'POLICY')

    def test_alpha_and_power_come_from_the_policy(self):
        base_d = der('p00-19svc')
        self.assertAlmostEqual(base_d['policy']['planning_alpha'], 0.05 / 6, places=12)
        p = copy.deepcopy(views('p00-19svc')[3])
        p['power'], p['family_wise']['alpha'] = 0.95, 0.02
        d = run('p00-19svc', policy=restamp(p))
        self.assertAlmostEqual(d['policy']['planning_alpha'], 0.02 / 6, places=12)
        a, b = sel(base_d)['effect'], sel(d)['effect']
        self.assertEqual(b['power_target'], 0.95)
        self.assertGreater(b['effective_n_required'], a['effective_n_required'])
        self.assertGreaterEqual(b['power_at_delta_min'], 0.95)

    def test_count_assurance_from_the_policy(self):
        d = der('p00-19svc')
        self.assertEqual((d['policy']['assurance_source'], d['policy']['assurance']), ('policy count_assurance.level', 0.99))
        p = copy.deepcopy(views('p00-19svc')[3])
        del p['count_assurance']   # then the policy power (0.8) is the count assurance, stated as such
        lo = run('p00-19svc', policy=restamp(p))
        self.assertEqual((lo['policy']['assurance'], lo['policy']['assurance_source'].split(' (')[0]), (0.8, 'policy power'))
        self.assertGreater(sel(d)['effect']['effect_window_s_required'], sel(lo)['effect']['effect_window_s_required'])

    def test_absolute_mde_form(self):
        p = copy.deepcopy(views('p00-19svc')[3])
        p['minimum_effect']['F06']['target_non2xx_ratio_delta'].update(form='absolute', value=0.08, unit='ratio')
        del p['minimum_effect']['F06']['target_non2xx_ratio_delta']['baseline_quantity']
        e = sel(run('p00-19svc', policy=restamp(p)))['effect']
        self.assertEqual(e['delta_min'], 0.08)
        self.assertGreater(e['effective_n_required'], sel(der('p00-19svc'))['effect']['effective_n_required'])

    def test_p95_resolution_against_the_policy_minimum_effect(self):
        """A p95 the histogram cannot resolve at the policy minimum effect is refused before the run (shared V1 buckets), not on p00."""
        for n in ('small', 'large', 'p00-19svc'):
            wp, m, ov, pol = views(n)
            d = AD.derivation(wp, m, ov, policy=with_p95(pol, 0.2))
            for t in d['targets']:
                pr = t.get('post_recovery') or {}
                if pr.get('p95_bucket_half_width_rel') is None:
                    continue
                lo, hi = pr['p95_bucket']   # record <-> its own parameters: the half-width is the p95 bucket's, relative to the p95
                self.assertAlmostEqual(pr['p95_bucket_half_width_rel'], (hi - lo) / 2 / pr['p95_healthy_s'], places=4)
                self.assertTrue(lo <= pr['p95_healthy_s'] <= hi)
                self.assertEqual('P95_RESOLUTION' in [x.split(':')[0] for x in t['reasons']], pr['p95_bucket_half_width_rel'] >= 0.2, (n, t['service']))
        for n in ('small', 'large'):   # the shared V1 buckets cannot resolve a 0.2 p95 departure; p00's finer buckets can
            wp, m, ov, pol = views(n)
            r = AD.requirements(wp, m, ov, policy=with_p95(pol, 0.2))
            self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'STATISTICAL_POWER'), n)
        self.assertEqual(run('p00-19svc', 'requirements', policy=with_p95(views('p00-19svc')[3], 0.2))['status'], 'REQUIREMENTS')


class TestGuardFloor(unittest.TestCase):
    def test_19_service_world_keeps_21(self):
        d = der('p00-19svc')
        g = d['guard_floor']
        self.assertEqual((g['value'], g['inputs']['arena_node_deployments'], g['inputs']['arena_node_replicas']), (21, 19, 19))
        self.assertTrue(g['equals_services_plus_2'])
        self.assertTrue(g['reviewed_builder_runnable'])
        self.assertEqual(base.guard_floor(19, 21)['value'], 21)
        self.assertEqual(d['constraints'], [])
        self.assertEqual(d['verdict'], 'FEASIBLE')

    def test_other_worlds_differ_and_count_replicas(self):
        want = {'small': (7, 5, 5), 'large': (91, 40, 89), 'unseen': (12, 6, 10)}
        for n, (v, deps, reps) in want.items():
            g = f06.guard_floor_for(W.world_profile(n))
            self.assertEqual((g['value'], g['inputs']['arena_node_deployments'], g['inputs']['arena_node_replicas']), (v, deps, reps), n)
            self.assertFalse(g['reviewed_builder_runnable'])
            self.assertTrue(any(c.startswith('C-2') for c in der(n)['constraints']), n)
        self.assertIn('F06-S-REVIEWED-BUILDER', [x['id'] for x in run('large', 'requirements')['safety_screens']])
        self.assertTrue(f06.guard_floor_for(W.world_profile('small'))['equals_services_plus_2'])
        for n in ('large', 'unseen'):
            g = f06.guard_floor_for(W.world_profile(n))
            self.assertGreater(g['value'], g['services_plus_2'])


class TestEligibility(unittest.TestCase):
    def test_front_door_async_only_and_statefulsets_are_not_targets(self):
        e = {n: {x['service']: x for x in AD.eligibility(W.world_profile(n))} for n in W.NAMES}
        self.assertTrue(e['small']['svc-000']['reasons'][0].startswith('NO_IN_WORLD_CALLER'))
        self.assertFalse(e['small']['svc-003']['eligible'])  # Kafka consumer, async only
        self.assertEqual(sorted(k for k, v in e['small'].items() if v['eligible']), ['svc-001', 'svc-002', 'svc-004'])
        self.assertEqual(sorted(k for k, v in e['unseen'].items() if not v['eligible']), ['gateway', 'ledger', 'mailer', 'thumbnailer'])
        self.assertTrue(e['unseen']['ledger']['reasons'][0].startswith('KIND'))

    def test_targeted_load_is_not_caller_traffic(self):
        t = [x for x in der('large')['targets'] if x['service'] == 'svc-017'][0]
        self.assertAlmostEqual(t['caller_rps'], t['rps'] - 0.4, places=5)

    def test_replica_bound(self):
        wp = copy.deepcopy(W.world_profile('small'))
        wp['services'][1]['replicas'] = 11
        x = {e['service']: e for e in AD.eligibility(wp)}['svc-001']
        self.assertTrue(x['reasons'][0].startswith('REPLICAS'))

    def test_series_come_from_segment_services(self):
        wp, m, ov, pol = views('p00-19svc')
        t = sel(der('p00-19svc'))
        s = m['segments'][0]['services']['svc-001']
        self.assertEqual(t['effect']['baseline']['requests'], sum(s['requests']))
        self.assertEqual(t['post_recovery']['histogram_provenance'], 'MEASURED (segment latency.namespace)')
        self.assertEqual(sel(der('large'))['post_recovery']['histogram_provenance'], 'MEASURED (segment latency.namespace)')   # r3
        seg = m['segments'][0]   # without latency.namespace: the sum of the front-door and per-service maps
        del seg['latency']['namespace'], seg['histogram_bounds_s']['namespace']
        reseal(seg)
        d = AD.derivation(wp, restamp(m), ov, policy=pol)
        self.assertTrue(sel(d)['post_recovery']['histogram_provenance'].startswith('DERIVED (sum of the front-door'))
        self.assertEqual(sel(d)['post_recovery']['in_flight_bound_s'], t['post_recovery']['in_flight_bound_s'])


class TestRefusals(unittest.TestCase):
    def test_measurement_of_another_world_is_refused(self):
        d = run('p00-19svc', measurement=views('small')[1])
        self.assertTrue(d['reasons'][0].startswith('INPUT: the measurement'))

    def test_tampered_segment_and_prospectivity(self):
        wp, m, ov, pol = views('p00-19svc')
        m['segments'][0]['services']['svc-001']['errors'][0] += 1
        d = AD.derivation(wp, restamp(m), ov, policy=pol)
        self.assertTrue(any(r.startswith('INPUT_HASH_MISMATCH: segment') for r in d['reasons']))
        wp, m, ov, pol = views('p00-19svc')
        m['stage']['sealed_at'] = '2026-11-03T23:50:00Z'   # the segment ends 23:55, after this seal
        d = AD.derivation(wp, restamp(m), ov, policy=pol)
        self.assertTrue(any(r.startswith('PROSPECTIVITY: segment') for r in d['reasons']))

    def test_gate_a_is_required_measured_and_timing_only(self):
        wp, m, ov, pol = views('p00-19svc')
        del m['gate_a']['undo_s']
        r = AD.requirements(wp, restamp(m), ov, policy=pol)
        self.assertEqual(r['refusal']['class'], 'TELEMETRY')
        self.assertTrue(r['refusal']['reason'].startswith("MEASUREMENT_MISSING: measurement.gate_a lacks ['undo_s']"))
        wp, m, ov, pol = views('p00-19svc')
        m['gate_a']['rollout_s']['provenance'] = 'V1_REFERENCE'
        self.assertTrue(AD.derivation(wp, restamp(m), ov, policy=pol)['reasons'][0].startswith('PROSPECTIVITY: measurement.gate_a.rollout_s'))
        wp, m, ov, pol = views('p00-19svc')
        m['gate_a']['effect_non2xx_delta'] = {'value': 0.2, 'provenance': 'MEASURED'}   # an effect magnitude never enters
        self.assertTrue(AD.derivation(wp, restamp(m), ov, policy=pol)['reasons'][0].startswith('INPUT: not a valid I1 world-measurement'))

    def test_per_service_gate_a_governs_for_its_target(self):
        wp, m, ov, pol = views('p00-19svc')
        m['gate_a']['per_service'] = {'svc-001': {'rollout_s': {'value': 70.0, 'provenance': 'MEASURED', 'source': 'test', 'at': m['stage']['sealed_at'],
                                                                'evidence_id': 'per-svc-001'}}}
        d = AD.derivation(wp, restamp(m), ov, policy=pol)
        t1, t2 = d['targets'][0], d['targets'][1]
        self.assertEqual(t1['gate_a_paths'], {'harness_check_latency_s': 'harness_check_latency_s', 'rollout_s': 'per_service.svc-001.rollout_s',
                                              'undo_s': 'undo_s'})
        self.assertEqual(t2['gate_a_paths'], {'harness_check_latency_s': 'harness_check_latency_s', 'rollout_s': 'rollout_s', 'undo_s': 'undo_s'})
        D = t1['post_recovery']['in_flight_bound_s']
        self.assertAlmostEqual(t1['effect']['start_offset_s'], 70.0 + D + t1['max_scrape_gap_s'] + t1['skew_allowance_s'], places=4)
        rec = AD.requirements(wp, restamp(m), ov, policy=pol)
        ro = rec['mechanism']['params']['rollout_s']
        self.assertEqual((ro['value'], ro['evidence_id']), (70.0, m['segments'][0]['evidence_id']))
        self.assertIn('measurement.gate_a.per_service.svc-001.rollout_s', ro['source'])
        self.assertEqual(ro['evidence_key'], 'gate_a.per_service["svc-001"].rollout_s')
        self.assertEqual(fault.validate(rec), [])
        m['gate_a']['per_service']['svc-001']['rollout_s']['provenance'] = 'ESTIMATE'
        self.assertTrue(AD.derivation(wp, restamp(m), ov, policy=pol)['reasons'][0].startswith('PROSPECTIVITY: measurement.gate_a.per_service.svc-001'))

    def test_discovered_world_binding_refusal_is_genuine(self):
        """unseen (source discovery) carries no release_runtime: no pinned bad-v1 build of its workloads exists, so the image swap
        cannot be bound. It is the ONLY blocker: with a release-runtime ref supplied the same world is REQUIREMENTS."""
        wp, m, ov, pol = views('unseen')
        self.assertEqual((wp['world']['source'], wp.get('release_runtime')), ('discovery', None))
        d = AD.derivation(wp, m, ov, policy=pol)
        self.assertEqual((d['reasons'], d['targets']), (['BINDING: the world profile carries no release_runtime {schema, sha256} (I1 1.2): no '
                                                         'pinned good / bad-v1 image pair to swap'], []))
        wp2 = restamp(dict(wp, release_runtime=dict(W.RELEASE_RUNTIME)))
        r = AD.requirements(wp2, restamp(dict(m, world_profile=_v.ref(wp2))), ov, policy=pol)
        self.assertEqual((r['status'], r['target_eligibility']['eligible'][0]['service']), ('REQUIREMENTS', 'catalog'))

    def test_release_runtime_binding(self):
        self.assertEqual(der('p00-19svc')['binding']['status'], 'BOUND_BY_REF')
        wp, m, ov, pol = views('p00-19svc')
        for change in (lambda p: p.pop('release_runtime'), lambda p: p['release_runtime'].__setitem__('schema', 'odys.factory.v2.other.v1')):
            wp2 = copy.deepcopy(wp)
            change(wp2)
            wp2 = restamp(wp2)
            m2 = restamp(dict(m, world_profile=_v.ref(wp2)))
            r = AD.requirements(wp2, m2, ov, policy=pol)
            self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'MECHANISM'))
            self.assertTrue(r['refusal']['reason'].startswith('BINDING'))
            self.assertEqual(AD.i2_problems(r), [])

    def test_a_thin_baseline_is_refused_for_power(self):
        wp, m, ov, pol = views('p00-19svc')
        s = m['segments'][0]
        s['services']['svc-001']['requests'] = [1] * len(s['services']['svc-001']['requests'])
        reseal(s)
        t = AD.derivation(wp, restamp(m), ov, policy=pol)['targets'][0]
        self.assertTrue(t['effect']['reason'].startswith('STATISTICAL_POWER'))
        self.assertEqual(t['verdict'], 'INFEASIBLE')

    def test_shared_world_refusals_follow_their_own_records(self):
        """Every per-target refusal is consistent with its own record (anti-churn rule: no fixture-derived number is pinned)."""
        for n in ('small', 'large'):
            wp, m, ov, pol = views(n)
            seg = m['segments'][0]
            ns_n = sum(seg['namespace']['requests'])
            for t in der(n)['targets']:
                codes = {r.split(':')[0] for r in t['reasons']}
                self.assertEqual(t['verdict'] == 'FEASIBLE', not codes, (n, t['service']))
                self.assertLessEqual(codes, {'STATISTICAL_POWER', 'WALL_CLOCK', 'MECHANISM_SHARE', 'P95_RESOLUTION', 'MEASUREMENT_INSUFFICIENT'})
                if 'WALL_CLOCK' in codes:
                    self.assertTrue(t['timing']['observation_window_s'] > 3599 or t['effect']['remediated']['effect_window_s'] > 3599)
                if 'STATISTICAL_POWER' in codes:
                    self.assertIn('INFEASIBLE', (t['effect']['status'], t['family_recovery']['status'], t['post_recovery']['status']))
                pr = t.get('post_recovery') or {}
                if 'non2xx' in pr:   # independent minimal formula: share = target requests / namespace requests of the fixture segment
                    share = sum(seg['services'][t['service']]['requests']) / ns_n
                    self.assertAlmostEqual(pr['non2xx']['mde'], 0.5 * 0.25 * 1.0 * share * (1 - pr['non2xx']['p0_upper']), places=5)
                self.assertGreaterEqual(t['namespace_series']['tau'], 1.0)
            t = sel(der(n))
            self.assertIsNotNone(t['post_recovery']['non2xx']['n_required'], n)


class TestEffectMeasure(unittest.TestCase):
    def test_h0_h1_alpha_and_power(self):
        d = der('p00-19svc')
        alpha = d['policy']['planning_alpha']
        for t in d['targets']:
            e = t['effect']
            self.assertEqual(e['status'], 'FEASIBLE')
            p0u = e['baseline']['p0_upper']
            self.assertAlmostEqual(e['delta_min'], 0.5 * 0.25 * (1 - p0u), places=5)
            n, c = e['effective_n_required'], e['criterion']
            k = math.ceil(c * n - 1e-6)
            self.assertLessEqual(1 - f06.binom_cdf(k - 1, n, p0u), alpha / 2 + 1e-9)  # exact false pass at the baseline bound
            self.assertGreaterEqual(e['power_at_delta_min'], d['policy']['power'])
            self.assertGreaterEqual(e['expected_delta'], e['delta_min'])
            for key in ('h0', 'h1', 'scientific_meaning', 'sample_sufficiency', 'inconclusive_when', 'infeasible_when'):
                self.assertTrue(e[key], key)

    def test_the_v1_constants_are_references_only(self):
        a = run('p00-19svc', 'requirements')
        bigger = {k: (v * 7 if isinstance(v, (int, float)) else v) for k, v in f06.V1_REFERENCE.items() if k != 'guard_floor_template_value'}
        with mock.patch.dict(f06.V1_REFERENCE, bigger):
            b = run('p00-19svc', 'requirements')
        for k in ('measures', 'contract_bounds', 'effect_window_s', 'target_eligibility'):
            self.assertEqual(a[k], b[k], k)
        self.assertEqual(a['mechanism']['params'], b['mechanism']['params'])

    def test_the_minimum_effect_follows_the_measured_baseline(self):
        wp, m, ov, pol = views('p00-19svc')
        s = m['segments'][0]
        sv = s['services']['svc-001']
        sv['errors'] = [1 if i % 6 == 0 and r else 0 for i, r in enumerate(sv['requests'])]  # a noisier target baseline
        reseal(s)
        b = AD.derivation(wp, restamp(m), ov, policy=pol)['targets'][0]['effect']
        a = der('p00-19svc')['targets'][0]['effect']
        self.assertGreater(b['baseline']['p0_upper'], a['baseline']['p0_upper'])
        self.assertLess(b['delta_min'], a['delta_min'])
        self.assertGreater(b['effective_n_required'], a['effective_n_required'])

    def test_autocorrelation_lowers_the_effective_sample(self):
        pol = der('p00-19svc')['policy']
        e1 = f06.effect_measure(900, 0, 1.0, 1.0, 1.0, pol)
        e3 = f06.effect_measure(900, 0, 1.0, 3.0, 1.0, pol)
        self.assertEqual((e1['baseline']['effective_requests'], e3['baseline']['effective_requests']), (900, 300))
        self.assertGreater(e3['effect_window_s_required'], e1['effect_window_s_required'])

    def test_remediated_member_window_derives_from_measured_undo(self):
        for t in der('p00-19svc')['targets']:
            e = t['effect']
            r = e['remediated']
            self.assertGreaterEqual(r['pre_undo_window_s'], e['effect_window_s_required'] - 1e-6)
            self.assertAlmostEqual(r['effect_window_s'], r['pre_undo_window_s'] + r['undo_s'], places=4)
            self.assertGreaterEqual(r['bad_share'], r['share_required'] - 1e-6)
            self.assertAlmostEqual(r['remediation_earliest_after_applied_s'], e['start_offset_s'] + r['pre_undo_window_s'], places=4)
        wp, m, ov, pol = views('p00-19svc')
        self.assertEqual(sel(der('p00-19svc'))['effect']['remediated']['undo_s'], m['gate_a']['undo_s']['value'])
        m['gate_a']['undo_s']['value'] = 120.0
        rec = AD.requirements(wp, restamp(m), ov, policy=pol)
        e = sel(AD.derivation(wp, restamp(m), ov, policy=pol))['effect']['remediated']
        self.assertAlmostEqual(e['pre_undo_window_s'], 120.0, places=4)  # share_required 0.5: w >= undo r / (1 - r) = undo
        self.assertAlmostEqual(rec['effect_window_s'], 240.0, places=4)
        self.assertEqual(rec['mechanism']['params']['undo_s']['value'], 120.0)

    def test_effect_offset_derives_from_measured_rollout(self):
        d = der('p00-19svc')
        t, ga = sel(d), d['inputs']['gate_a']
        D = t['post_recovery']['in_flight_bound_s']
        self.assertAlmostEqual(t['effect']['start_offset_s'], ga['rollout_s']['value'] + D + t['max_scrape_gap_s'] + t['skew_allowance_s'], places=4)


class TestRecoveryMeasures(unittest.TestCase):
    def test_family_recovery_one_bad_replica(self):
        for n in ALL:
            for t in der(n)['targets']:
                rc = t.get('family_recovery')
                if not rc or rc['status'] != 'FEASIBLE':
                    continue
                p0u = t['effect']['baseline']['p0_upper']
                self.assertAlmostEqual(rc['delta_nr'], 0.25 * (1 - p0u) / t['replicas'], places=5)
                self.assertLess(0, rc['criterion'])
                self.assertLess(rc['criterion'], rc['delta_nr'])

    def test_recovery_needs_no_executor_anchor(self):
        """Default anchor semantics: RJ starts at removed (ClearedAt) + D + scrape gap + step; rollout_s / undo_s precede removed and
        enter the wall-clock budget only; the after_restore_tail anchor is an optional GATED variant used by no window."""
        for n in REQ:
            d = der(n)
            ga = d['inputs']['gate_a']
            rec = run(n, 'requirements')
            self.assertEqual(rec['status'], 'REQUIREMENTS', n)
            self.assertNotIn('recovery_anchor_tail_s', rec['mechanism']['params'])
            mr = [m for m in rec['measures'] if m['id'] == 'F06-M-RECOVERY'][0]['params']
            self.assertEqual((mr['anchor'], mr['variant_status'].split(' ')[0]), ('removed', 'GATED'))
            for t in d['targets']:
                pr, tm = t.get('post_recovery') or {}, t.get('timing')
                if not tm:
                    continue
                to_clear = max(ga['rollout_s']['value'], ga['undo_s']['value'])
                self.assertAlmostEqual(pr['restore_to_clearance_s'], to_clear, places=4)
                self.assertAlmostEqual(pr['start_offset_s'], pr['in_flight_bound_s'] + t['recovery_scrape_term_s'] + t['skew_allowance_s'], places=4)
                self.assertEqual(pr['variant_after_restore_tail']['tail_s'], max(1, math.ceil(pr['in_flight_bound_s'])))
                self.assertGreaterEqual(pr['judged_window_s'], 2 * t['recovery_scrape_term_s'])
                self.assertGreaterEqual(pr['judged_window_s'], t['family_recovery']['judged_window_s_required'] - 1e-6)
                self.assertEqual(tm['observation_window_s'], tm['onset_s'] + tm['fault_ttl_s'] + math.ceil(to_clear) + tm['recovery_observation_s'])
        wp, m, ov, pol = views('p00-19svc')   # a slower undo lengthens the wall-clock budget, not the judged window's offset
        m['gate_a']['undo_s']['value'] = m['gate_a']['rollout_s']['value'] + 30.0
        a, b = sel(der('p00-19svc')), sel(AD.derivation(wp, restamp(m), ov, policy=pol))
        self.assertEqual(b['post_recovery']['start_offset_s'], a['post_recovery']['start_offset_s'])
        self.assertGreater(b['timing']['observation_window_s'], a['timing']['observation_window_s'])

    def test_harness_recovery_window(self):
        for n in ALL:
            for t in der(n)['targets']:
                hr, tm = t.get('harness_recovery'), t.get('timing')
                if not hr:
                    continue
                self.assertGreaterEqual(hr['recovery_observation_s'], hr['close_s'])
                self.assertGreaterEqual(hr['recovery_observation_s'], t['post_recovery']['start_offset_s'] + tm['judged_recovery_window_s'] - 1e-6)
                self.assertGreater(hr['recovery_grace_s'], hr['recovery_observation_s'] + 2)
                h = hr['check_latency_s']
                self.assertEqual(hr['check_step_s'], max(10, h))
                self.assertAlmostEqual(hr['close_s'], hr['first_met_check_s'] + 2 * hr['check_step_s'] + h, places=4)
                self.assertGreaterEqual(hr['first_met_check_s'], max(20, hr['anchor_tail_s'] + hr['first_call_after_tail_s']) - 1e-6)
                if tm['observation_window_s'] > 3599:
                    self.assertIn('WALL_CLOCK', ' '.join(t['reasons']))

    def test_measured_check_latency_replaces_the_one_poll_assumption(self):
        wp, m, ov, pol = views('p00-19svc')
        a = sel(der('p00-19svc'))['harness_recovery']
        self.assertEqual(a['check_latency_s'], m['gate_a']['harness_check_latency_s']['value'])
        m['gate_a']['harness_check_latency_s']['value'] = 25.0   # slower than the 10 s poll: checks run back to back, 25 s apart
        b = sel(AD.derivation(wp, restamp(m), ov, policy=pol))['harness_recovery']
        self.assertEqual(b['check_step_s'], 25.0)
        self.assertGreater(b['close_s'], a['close_s'])
        del m['gate_a']['harness_check_latency_s']
        r = AD.requirements(wp, restamp(m), ov, policy=pol)
        self.assertEqual(r['refusal']['class'], 'TELEMETRY')
        self.assertTrue(r['refusal']['reason'].startswith("MEASUREMENT_MISSING: measurement.gate_a lacks ['harness_check_latency_s']"))

    def test_holm_statement(self):
        t = der('small')['type_i']
        self.assertEqual(t['method'], 'Holm over the 6 hypotheses of HOLM_FAMILY')
        self.assertIn('ONE episode', t['controlled'])
        self.assertIn('Type II', t['not_controlled'])
        self.assertIn('PHASE_TIMEOUT', t['not_controlled'])
        self.assertIn('nor that each check or each valid episode has an alpha', t['not_controlled'])


if __name__ == '__main__':
    unittest.main()
