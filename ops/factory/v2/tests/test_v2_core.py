"""Targeted tests for ODYS Factory V2 core (stdlib unittest; no cluster, no network except a loopback test server).

  python3 -I -B -m unittest discover -s ops/factory/v2/tests -t ops/factory
"""
import copy
import json
import os
import socket
import sys
import tempfile
import threading
import unittest
import urllib.error
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import (admission, calibration, common, discovery, families, lifecycle, measurement,  # noqa: E402
                profile, remediation, resources, spec as specmod)
from v2.api import server  # noqa: E402

GI = 1 << 30


def node(name, cpu='8', mem='32Gi', ready=True, pressure=()):
    conds = [{'type': 'Ready', 'status': 'True' if ready else 'False'}] + [{'type': p, 'status': 'True'} for p in pressure]
    return {'metadata': {'name': name}, 'spec': {}, 'status': {'conditions': conds,
            'allocatable': {'cpu': cpu, 'memory': mem, 'pods': '110', 'ephemeral-storage': '100Gi'},
            'nodeInfo': {'kubeletVersion': 'v1.34.0', 'containerRuntimeVersion': 'containerd://2'}}}


def raw_env(n_nodes=2, extra_ns=(), techs=('redis',)):
    deps = [{'metadata': {'name': 'svc-%03d' % i, 'namespace': 'app'},
             'spec': {'replicas': 1, 'selector': {'matchLabels': {'app': 'svc-%03d' % i}}, 'strategy': {'type': 'RollingUpdate'},
                      'template': {'spec': {'containers': [{'name': 'c', 'image': 'example/%s:1' % (techs[i % len(techs)] if i < len(techs) else 'web'),
                                                            'resources': {'requests': {'cpu': '100m', 'memory': '128Mi'}}}]}}},
             'status': {'readyReplicas': 1}} for i in range(4)]
    pods = [{'metadata': {'name': 'p%d' % i, 'namespace': 'app', 'ownerReferences': []},
             'spec': {'nodeName': 'n0', 'containers': [{'name': 'c', 'image': 'x', 'resources': {'requests': {'cpu': '500m', 'memory': '1Gi'}}}]},
             'status': {'phase': 'Running', 'containerStatuses': [{'ready': True, 'restartCount': 0}]}} for i in range(4)]
    return {'nodes': {'items': [node('n%d' % i) for i in range(n_nodes)]},
            'namespaces': {'items': [{'metadata': {'name': n, 'labels': {}}, 'status': {'phase': 'Active'}}
                                     for n in ('kube-system', 'app') + tuple(extra_ns)]},
            'deployments': {'items': deps}, 'statefulsets': {'items': []}, 'daemonsets': {'items': []},
            'pods': {'items': pods}, 'services': {'items': []}, 'endpoints': {'items': []}, 'ingresses': {'items': []},
            'hpas': {'items': []}, 'storageclasses': {'items': []}, 'pvs': {'items': []}, 'pvcs': {'items': []},
            'networkpolicies': {'items': []}, 'crds': {'items': []},
            'version': {'serverVersion': {'gitVersion': 'v1.34.0', 'platform': 'linux/amd64'}},
            'can_i': {'%s %s' % vr: True for vr in discovery.CAN_I},
            'metrics': {'prometheus': 'http://x', 'ready': True, 'series': {'http_requests_total': 10, 'kube_pod_status_ready': 4},
                        'traces': True}}


def env(**kw):
    return discovery.build_environment(raw_env(**kw), 'ctx', experiment_namespace_regex=r'^arena-ep-',
                                       extra={'cluster_uid': 'uid-1', 'discovered_at': '2026-11-03T00:00:00Z'})


def small_profile():
    p = copy.deepcopy(profile.builtin_profiles()['small-sparse'])
    p['workloads']['namespace_selector'] = {'name_regex': '^app$'}
    p['resource_envelope'].update(cpu_cores=2.0, memory_bytes=4 * GI)
    return p


def mk_spec(e, p, steps=None, mode=True, seed=7):
    return {'schema': specmod.SCHEMA, 'experiment_id': 'v2-smoke-001', 'seed': seed, 'factory_auto_remediation': mode,
            'profile': {'profile_id': p['profile_id'], 'version': p['version'], 'sha256': profile.profile_sha256(p)},
            'environment': {'context': 'ctx', 'cluster_uid': 'uid-1', 'environment_sha256': e['content_sha256']},
            'budget': {'max_wallclock_s': 3600, 'grant_id': 'V2-G1'},
            'steps': steps or [{'step_id': 'a', 'family': 'F06', 'target': {'selector': {'name': 'svc-001'}},
                                'params': {}, 'start': {'at_s': 0}, 'duration_s': 240, 'cleanup': {'mandatory': True}}]}


class TestProfile(unittest.TestCase):
    def test_builtins_valid_and_data_only(self):
        b = profile.builtin_profiles()
        self.assertEqual(sorted(b), ['large-dense', 'medium-mixed', 'small-dense', 'small-sparse'])
        for p in b.values():
            self.assertEqual(profile.validate(p), [])

    def test_hardcoded_names_refused_and_user_profile_ok(self):
        p = small_profile()
        p['profile_id'] = 'my-shop-v3'
        self.assertEqual(profile.validate(p), [])
        p['workloads']['names'] = ['checkout']
        self.assertTrue(any('selector' in w for w in profile.validate(p)))

    def test_bad_baseline(self):
        p = small_profile()
        p['baseline']['min_duration_s'] = 5
        self.assertTrue(any('baseline' in w for w in profile.validate(p)))


class TestDiscoveryResources(unittest.TestCase):
    def test_environment_record(self):
        e = env(extra_ns=('arena-ep-123',))
        self.assertEqual(e['cluster']['node_count'], 2)
        self.assertEqual(e['experiment_namespaces_active'], ['arena-ep-123'])
        self.assertIn('cache.redis', e['technologies'])
        self.assertEqual(e['dependency_evidence'], [])  # never inferred from names
        self.assertTrue(common.verify_stamp(e))

    def test_kubectl_refuses_writes(self):
        k = common.Kubectl('ctx', kubectl='/bin/false')
        for verb in ('delete', 'apply', 'patch', 'create'):
            with self.assertRaises(common.KubectlError):
                k.run(verb, 'pods')

    def test_quantities(self):
        self.assertEqual(common.parse_quantity('250m'), 0.25)
        self.assertEqual(common.parse_quantity('2Gi'), 2 * GI)

    def test_resource_shortfall_exact(self):
        p = small_profile()
        p['resource_envelope']['memory_bytes'] = 200 * GI
        a = resources.assess(env(), p)
        self.assertEqual(a['verdict'], 'RESOURCE_BLOCKED')
        self.assertEqual([s['dimension'] for s in a['shortfalls']], ['memory'])

    def test_resources_scale_with_cluster(self):
        p = small_profile()
        p['resource_envelope']['cpu_cores'] = 12
        self.assertEqual(resources.assess(env(n_nodes=1), p)['verdict'], 'RESOURCE_BLOCKED')
        self.assertEqual(resources.assess(env(n_nodes=4), p)['verdict'], 'OK')

    def test_builtin_envelopes_carry_evidence(self):
        for p in profile.builtin_profiles().values():
            self.assertEqual(p['version'], 2)
            self.assertIn('sample_count', p['envelope_evidence'])
            self.assertNotIn('ESTIMATE (0.12 core', p['resource_envelope']['envelope_source'])
        ss = profile.builtin_profiles()['small-sparse']
        self.assertGreaterEqual(ss['envelope_evidence']['sample_count']['usage_cases_v1'], 10)

    def test_namespace_usage_and_family_amplification(self):
        p = small_profile()
        base = resources.assess(env(), p)
        # measured usage above the namespace's requests (4 x 0.5 core / 1 GiB) reduces free capacity
        hot = resources.assess(env(), p, namespace_usage={'app': {'cpu_cores': 6.0, 'memory_bytes': 10 * GI}})
        self.assertAlmostEqual(base['free']['cpu'] - hot['free']['cpu'], 4.0)
        self.assertAlmostEqual(base['free']['memory'] - hot['free']['memory'], 6 * GI)
        cold = resources.assess(env(), p, namespace_usage={'app': {'cpu_cores': 0.1, 'memory_bytes': 1}})
        self.assertEqual(cold['free'], base['free'])  # requests still win when usage is below them
        amp, _ = resources.fault_amplification(p, ['F09'])
        self.assertEqual(amp['cpu'], p['resource_envelope']['fault_amplification_by_family']['F09']['cpu'])
        amp4, src4 = resources.fault_amplification(p, ['F04'])  # not measured: pooled, and said so
        self.assertEqual(amp4['cpu'], p['resource_envelope']['fault_amplification_by_dimension']['cpu'])
        self.assertIn('F04 not measured', src4['cpu'])
        legacy = copy.deepcopy(p)
        for k in ('usage_cpu_cores', 'usage_memory_bytes', 'pods', 'fault_amplification_by_dimension', 'fault_amplification_by_family', 'prior'):
            legacy['resource_envelope'].pop(k)
        legacy['resource_envelope']['fault_amplification'] = 1.5
        self.assertAlmostEqual(resources.assess(env(), legacy)['need']['cpu'], 2.0 * 1.5 * 1.25)  # v1 rule unchanged

    def test_tighten_only_floor(self):
        # V2-SC-1 M-4: a measured envelope/amplification below the prior estimate never lowers the need.
        p = copy.deepcopy(profile.builtin_profiles()['small-sparse'])
        p['resource_envelope']['prior'] = {'cpu_cores': 9.0, 'memory_bytes': 40 * GI, 'fault_amplification': 1.5}
        n = resources.assess(env(), p, families=['F06'])['need']
        self.assertGreaterEqual(n['cpu'], 9.0 * 1.5 * 1.25)
        self.assertGreaterEqual(n['memory'], 40 * GI * 1.5 * 1.25)

    def test_host_balloon_blocks(self):
        a = resources.assess(env(), small_profile(), host={'balloon_bytes': GI, 'mem_available_bytes': 60 * GI})
        self.assertIn('host_balloon', [s['dimension'] for s in a['shortfalls']])


def host_workers(limits):
    """The resources.assess environment of the Factory-topology workers node_caps gives these caps (nothing running)."""
    from v2 import local_env
    return {'nodes': [{'name': n, 'ready': True, 'unschedulable': False, 'pressure': [],
                       'allocatable': {'cpu': cpu, 'memory': mib * (1 << 20), 'pods': limits['max_pods']}}
                      for n, cpu, mib in local_env.node_caps('odys-local', limits, local_env.TOPOLOGY_FACTORY) if 'worker' in n],
            'pods': []}


class TestScale(unittest.TestCase):
    """docs/SCALE.md: the 32-vCPU caps, and modelled-usage admission of every built-in profile on them (the resource guard
    stays the safety net: caps, host gate and guard are unchanged)."""

    # (cores, GiB, pods) admission needs on the 32-vCPU caps (docs/SCALE.md "Admission per profile")
    NEED = {'small-sparse': (7.5, 10.92, 51), 'small-dense': (8.009, 13.2, 83), 'medium-mixed': (11.5, 17.5, 139),
            'large-dense': (29.375, 40.78, 354)}
    MODELED = ('small-dense', 'medium-mixed', 'large-dense')

    def test_the_32_vcpu_caps_are_the_capacity_the_go_scale_test_materializes_against(self):
        from v2 import local_env
        limits = local_env.LARGE_WORLD_LIMITS
        self.assertEqual(local_env.resolve_limits(dict(limits)), limits, 'inside the limit range, so `up` accepts it')
        w = host_workers(limits)['nodes']
        # arena/internal/liveworld/scale_test.go host32Capacity
        self.assertEqual((round(sum(n['allocatable']['cpu'] for n in w) * 1000), sum(n['allocatable']['memory'] for n in w) >> 20,
                          sum(n['allocatable']['pods'] for n in w)), (30940, 63436, 500))

    def test_the_unmeasured_profiles_admit_on_modelled_usage(self):
        b = profile.builtin_profiles()
        for pid in self.MODELED:
            with self.subTest(pid):
                env_ = b[pid]['resource_envelope']
                ss = b['small-sparse']['resource_envelope']
                self.assertEqual(b[pid]['envelope_evidence']['usage']['status'], 'MODELED')
                # memory: the measured small-sparse usage scaled by pods; CPU: at least the measured small-sparse usage
                self.assertAlmostEqual(env_['usage_memory_bytes'], ss['usage_memory_bytes'] * env_['pods'] / ss['pods'], delta=1)
                self.assertGreater(env_['usage_cpu_cores'], ss['usage_cpu_cores'])
                # the fault amplification 1.5 applies to the modelled usage; requests are not amplified (the request model)
                self.assertEqual((env_['fault_amplification'], env_['safety_margin']), (1.5, 0.25))
                self.assertEqual((env_['prior']['cpu_cores'], env_['prior']['memory_bytes'], env_['prior']['fault_amplification']),
                                 (env_['cpu_cores'], env_['memory_bytes'], 1.0))
        ss = b['small-sparse']['resource_envelope']
        self.assertEqual(b['small-sparse']['envelope_evidence']['usage']['status'], 'MEASURED_LIVE', 'small-sparse usage is measured')
        self.assertEqual(ss['prior']['fault_amplification'], 1.5, 'and keeps its tighten-only v1 floor')

    def test_every_profile_admits_on_the_32_vcpu_caps(self):
        from v2 import local_env
        host = host_workers(local_env.LARGE_WORLD_LIMITS)
        for pid, (cpu, gib, pods) in self.NEED.items():
            with self.subTest(pid):
                a = resources.assess(host, profile.builtin_profiles()[pid])
                self.assertEqual(a['verdict'], 'OK', a['shortfalls'])
                self.assertEqual((round(a['need']['cpu'], 3), round(a['need']['memory'] / (1 << 30), 2), a['need']['pods']),
                                 (cpu, gib, pods))
        env_ = profile.builtin_profiles()['large-dense']['resource_envelope']
        # large-dense: max(requests x 1.0, modelled usage x 1.5) x 1.25 = 23.5 x 1.25 cores, inside the 30.94 a world gets
        self.assertAlmostEqual(resources.assess(host, profile.builtin_profiles()['large-dense'])['need']['cpu'], env_['cpu_cores'] * 1.25)

    def test_the_guard_still_refuses_below_the_need(self):
        from v2 import local_env
        ld = profile.builtin_profiles()['large-dense']
        for k, less in (('cpus', 30), ('memory_gib', 40), ('max_pods', 170)):
            with self.subTest(k):
                a = resources.assess(host_workers(dict(local_env.LARGE_WORLD_LIMITS, **{k: less})), ld)
                self.assertEqual(a['verdict'], 'RESOURCE_BLOCKED')
        busy = host_workers(local_env.LARGE_WORLD_LIMITS)
        busy['pods'] = [{'node': busy['nodes'][0]['name'], 'phase': 'Running', 'namespace': 'other',
                         'containers': [{'requests': {'cpu': 2.0, 'memory': 0}}]}]
        self.assertEqual(resources.assess(busy, ld)['verdict'], 'RESOURCE_BLOCKED', 'what already runs counts against it')


class TestSpec(unittest.TestCase):
    def setUp(self):
        self.e, self.p = env(), small_profile()

    def step(self, sid, fam, start, dur=120, tgt='svc-001'):
        return {'step_id': sid, 'family': fam, 'target': {'selector': {'name': tgt}}, 'params': {}, 'start': start,
                'duration_s': dur, 'cleanup': {'mandatory': True}}

    def test_kinds(self):
        s = mk_spec(self.e, self.p, [self.step('a', 'F02', {'at_s': 0}), self.step('b', 'F01', {'after': {'step': 'a', 'edge': 'start', 'delay_s': 60}}, tgt='svc-002')])
        self.assertEqual(specmod.validate(s, families.FAMILIES), [])
        self.assertEqual(specmod.timeline(s)['kind'], 'overlapping')
        s['steps'][1]['start'] = {'after': {'step': 'a', 'edge': 'end', 'delay_s': 0}}
        self.assertEqual(specmod.timeline(s)['kind'], 'sequential')
        s['steps'][1]['start'] = {'at_s': 0}
        self.assertEqual(specmod.timeline(s)['kind'], 'simultaneous')

    def test_refusals(self):
        s = mk_spec(self.e, self.p, [self.step('a', 'F02', {'after': {'step': 'b', 'edge': 'end'}}),
                                     self.step('b', 'F01', {'after': {'step': 'a', 'edge': 'end'}})])
        self.assertTrue(any('cycle' in w for w in specmod.validate(s, families.FAMILIES)))
        s = mk_spec(self.e, self.p)
        s['steps'][0]['cleanup'] = {'mandatory': False}
        self.assertTrue(any('cleanup' in w for w in specmod.validate(s)))
        s = mk_spec(self.e, self.p)
        s['steps'][0]['family'] = 'F99'
        self.assertTrue(specmod.validate(s, families.FAMILIES))

    def test_mode_flag_strict(self):
        self.assertIs(specmod.remediation_flag('true'), True)
        self.assertIs(specmod.remediation_flag('false'), False)
        for bad in ('1', 'yes', 'True', '', None, 0):
            with self.assertRaises(ValueError):
                specmod.remediation_flag(bad)


class FakeBackend(lifecycle.Backend):
    def __init__(self, fail_at=None, effect=True):
        self.calls, self.fail_at, self.effect = [], fail_at, effect

    def _c(self, name, r):
        self.calls.append(name)
        if name == self.fail_at:
            raise RuntimeError('boom at %s' % name)
        return r

    def baseline(self, spec):
        return self._c('baseline', {'status': 'MEASURED'})

    def inject(self, spec, step):
        return self._c('inject:' + step['step_id'], {'status': 'INJECTED'})

    def observe(self, spec, tl):
        return self._c('observe', {'status': 'OK', 'effect': {'observed': self.effect, 'observed_for_s': 90}})

    def remediate(self, spec, d):
        return self._c('remediate', {'status': 'DONE', 'action': d['action']})

    def recovery(self, spec):
        return self._c('recovery', {'status': 'MEASURED'})

    def seal(self, spec):
        return self._c('seal', {'status': 'OK', 'sha256': 'x' * 64})

    def cleanup(self, spec):
        return self._c('cleanup', {'status': 'CLEAN'})


ADMIT = {'verdict': 'ADMISSIBLE', 'content_sha256': 'a' * 64}


class TestLifecycle(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.e, self.p = env(), small_profile()

    def run_(self, mode=True, backend=None, admission_=ADMIT, stop=False):
        b = backend or FakeBackend()
        r = lifecycle.Run(mk_spec(self.e, self.p, mode=mode), os.path.join(self.d, 'run'), b,
                          lambda sealed: {'verdict': 'ACCEPT'}, remediation.Policy())
        if stop:
            open(os.path.join(self.d, 'run', 'STOP'), 'w').close()
        return r, r.execute(self.e, admission_), b

    def test_mode_true_remediates_after_observation_then_cleans(self):
        r, rec, b = self.run_(True)
        self.assertEqual(rec['outcome'], 'COMPLETE')
        self.assertLess(b.calls.index('observe'), b.calls.index('remediate'))
        self.assertEqual(b.calls[-1], 'cleanup')
        self.assertEqual(rec['remediation']['decision']['action'], 'rollout_undo')
        self.assertTrue(lifecycle.verify_log(os.path.join(self.d, 'run', 'EVENTS.jsonl'))['ok'])

    def test_mode_false_never_remediates_but_cleans(self):
        r, rec, b = self.run_(False)
        self.assertNotIn('remediate', b.calls)
        self.assertEqual(rec['remediation']['decision']['reason'], 'MODE_DISABLED_BRAIN_VALIDATION')
        self.assertEqual(b.calls[-1], 'cleanup')

    def test_mode_locked(self):
        r, rec, b = self.run_(True)
        with self.assertRaises(lifecycle.ModeLocked):
            r.factory_auto_remediation = False
        self.assertTrue(r.factory_auto_remediation)

    def test_failure_and_stop_still_clean(self):
        r, rec, b = self.run_(True, FakeBackend(fail_at='observe'))
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertEqual(b.calls[-1], 'cleanup')
        self.assertNotIn('remediate', b.calls)
        r, rec, b = self.run_(True, stop=True)
        self.assertEqual(rec['outcome'], 'STOPPED')
        self.assertNotIn('inject:a', b.calls)
        self.assertEqual(b.calls, ['cleanup'])

    def test_refused_admission_never_injects(self):
        r, rec, b = self.run_(True, admission_={'verdict': 'RESOURCE_BLOCKED'})
        self.assertEqual(rec['outcome'], 'REFUSED')
        self.assertEqual(b.calls, [])

    def test_refused_admission_restores_the_sigterm_handler(self):
        # 2026-11-12: the refused path returned from inside execute()'s try and left lifecycle._raise_terminated installed
        import signal
        before = signal.getsignal(signal.SIGTERM)
        self.run_(True, admission_={'verdict': 'RESOURCE_BLOCKED'})
        self.assertIs(signal.getsignal(signal.SIGTERM), before)

    def test_no_effect_no_remediation(self):
        r, rec, b = self.run_(True, FakeBackend(effect=False))
        self.assertNotIn('remediate', b.calls)
        self.assertIn('NO_OBSERVED_EFFECT', rec['remediation']['decision']['reason'])


def export(values_ok, values_bad, t0=0, step=5):
    mk = lambda vals: [[t0 + i * step, v] for i, v in enumerate(vals)]
    return {'data': {'result': [{'metric': {'__name__': 'http_requests_total', 'status': '200'}, 'values': mk(values_ok)},
                                {'metric': {'__name__': 'http_requests_total', 'status': '500'}, 'values': mk(values_bad)}]}}


class TestMeasurement(unittest.TestCase):
    def test_increase_reset(self):
        self.assertEqual(measurement.increase([[0, 10], [5, 15], [10, 2], [15, 6]], 0, 15), (11.0, 1))

    def test_error_ratio_ci(self):
        e = export([0, 50, 100], [0, 50, 100])
        r = measurement.error_ratio(e, 0, 10, {'__name__': 'http_requests_total'})
        self.assertAlmostEqual(r['value'], 0.5)
        self.assertEqual(r['n'], 200)
        self.assertLess(r['ci95'][0], 0.5)
        self.assertGreater(r['ci95'][1], 0.5)
        self.assertEqual(measurement.error_ratio(e, 100, 200)['status'], 'MISSING')

    def test_f03_p23_false_fail_rate(self):
        # V1 evidence: lr-d3-p23 312/564 against 0.50 +- 0.05 -> exact-injector false-fail ~1.6% per case.
        self.assertAlmostEqual(measurement.binom_tail_outside(564, 0.5, 0.05), 0.016, places=3)

    def test_histogram_quantile(self):
        e = {'data': {'result': [{'metric': {'le': le}, 'values': [[0, 0], [10, c]]} for le, c in
                                 (('0.1', 50), ('0.5', 90), ('1', 100), ('+Inf', 100))]}}
        self.assertAlmostEqual(measurement.histogram_quantile(e, 0, 10, 0.5)['value'], 0.1)
        self.assertAlmostEqual(measurement.histogram_quantile(e, 0, 10, 0.95)['value'], 0.75)

    def test_freshness_gap(self):
        e = export([0, 1, 2], [0, 0, 0], step=60)
        self.assertEqual(measurement.freshness(e, 120, 5)['status'], 'INVALID')

    def test_recovery_time(self):
        pts = [(t, measurement.m(v)) for t, v in ((10, .5), (20, .02), (30, .01), (40, .01), (50, .01))]
        self.assertEqual(measurement.recovery_time(pts, 10, [0, .05])['value'], 10)


class TestCalibration(unittest.TestCase):
    def test_measurement_failure_is_not_fail(self):
        self.assertEqual(calibration.compare({'status': 'MISSING', 'value': None}, {'id': 'c', 'kind': 'max', 'value': 1})['status'], 'MISSING')

    def test_refit_to_rescue_refused(self):
        cur = {'id': 'C4', 'kind': 'band', 'lo': 0.45, 'hi': 0.55}
        wide = {'id': 'C4w', 'kind': 'band', 'lo': 0.40, 'hi': 0.60}
        p = calibration.propose('f03_ratio', cur, wide, [{'id': 'lr-d3-p23', 'value': 0.5532, 'verdict': 'FAIL'}], 'x')
        self.assertEqual(p['status'], 'REFUSED')
        self.assertFalse(p['effective'])

    def test_prospective_needs_disjoint(self):
        cur = {'id': 'm', 'kind': 'max', 'value': 1.0}
        p = calibration.propose('m', cur, {'id': 'm2', 'kind': 'max', 'value': 1.2}, [{'id': 'a', 'value': 0.9, 'verdict': 'PASS'}], 'x')
        self.assertEqual(calibration.validate_prospective(p, [{'id': 'a', 'value': 1}])['status'], 'REFUSED')
        self.assertEqual(calibration.validate_prospective(p, [{'id': 'b', 'value': 1.1}])['pass'], 1)

    def test_pooled_mismatch_f03(self):
        obs = [{'id': i, 'k': k, 'n': n} for i, k, n in (('p17', 715, 1415), ('p04', 420, 821), ('p20', 323, 675),
                                                          ('p23', 312, 564), ('p24', 385, 785))]
        r = calibration.mismatch(obs, {'p': 0.5, 'tol': 0.05})
        self.assertFalse(r['model_mismatch'])
        self.assertEqual(r['band_failures'], ['p23'])


class TestAdmission(unittest.TestCase):
    def setUp(self):
        self.e, self.p = env(), small_profile()
        self.contract = {'id': 'V2-SC-1', 'families': ['F06', 'F02', 'F01'], 'compound': {'sequential': True}}

    def test_admissible(self):
        s = mk_spec(self.e, self.p)
        a = admission.admit(self.e, self.p, s, self.contract)
        self.assertEqual(a['verdict'], 'ADMISSIBLE', a['causes'])

    def test_classes(self):
        busy = env(extra_ns=('arena-ep-9',))
        s2 = mk_spec(busy, self.p)
        self.assertEqual(admission.admit(busy, self.p, s2, self.contract)['verdict'], 'INADMISSIBLE')
        s3 = mk_spec(self.e, self.p, [dict(mk_spec(self.e, self.p)['steps'][0], family='F07')])
        a = admission.admit(self.e, self.p, s3, dict(self.contract, families=['F07']))
        self.assertEqual(a['verdict'], 'CAPABILITY_MISSING')
        self.assertTrue(any('queue.kafka' in c['detail'] for c in a['causes']))
        s4 = mk_spec(self.e, self.p)
        self.assertEqual(admission.admit(self.e, self.p, s4, {'id': 'x', 'families': []})['verdict'],
                         'SCIENTIFICALLY_UNSUPPORTED')
        big = copy.deepcopy(self.p)
        big['resource_envelope']['memory_bytes'] = 500 * GI
        s5 = mk_spec(self.e, big)
        self.assertEqual(admission.admit(self.e, big, s5, self.contract)['verdict'], 'RESOURCE_BLOCKED')

    def test_regime_name_is_not_a_reason(self):
        p = copy.deepcopy(self.p)
        p['profile_id'] = 'totally-new-regime'
        s = mk_spec(self.e, p)
        self.assertEqual(admission.admit(self.e, p, s, self.contract)['verdict'], 'ADMISSIBLE')

    def test_compound_needs_contract(self):
        st = mk_spec(self.e, self.p)['steps'][0]
        s = mk_spec(self.e, self.p, [st, dict(st, step_id='b', family='F02', start={'at_s': 0}, target={'selector': {'name': 'svc-002'}, 'runtime_control': True})])
        with tempfile.TemporaryDirectory() as d:   # no staged pre-injection gate: F02 is INADMISSIBLE (rules/f02_screen.py)
            a = admission.admit(self.e, self.p, s, dict(self.contract, compound={}), store=d)
        self.assertEqual(a['verdict'], 'INADMISSIBLE')
        self.assertTrue(any(c['check'] == 'b.F02-MTA-1.gate' for c in a['causes']), a['causes'])
        self.assertTrue(any(c['check'] == 'contract.compound' and c['class'] == 'SCIENTIFICALLY_UNSUPPORTED' for c in a['causes']))


class TestApi(unittest.TestCase):
    """API r2: public files only, fixed window, dense public seq, allowlist projections (review REVIEW-API-V2-r1)."""

    @classmethod
    def setUpClass(cls):
        cls.d = tempfile.mkdtemp()
        x = os.path.join(cls.d, 'experiments', 'x-abc123')
        os.makedirs(os.path.join(x, 'telemetry'))
        # private truth exists next to the public tree and must never be served
        os.makedirs(os.path.join(cls.d, 'private', 'x-abc123'))
        json.dump({'steps': [{'family': 'F06'}], 'seed': 7, 'verdict': {'verdict': 'ACCEPT'}},
                  open(os.path.join(cls.d, 'private', 'x-abc123', 'EPISODE.json'), 'w'))
        bv = json.dumps({'schema': 'arena.brainview.v1', 'metrics': []})
        ts = lambda i: '2026-11-03T16:%02d:%02dZ' % (i // 60 % 60, i % 60)  # noqa: E731
        json.dump({'id': 'x-abc123', 'lifecycle_state': 'FINISHED', 'window': {'start': ts(0), 'end': ts(1020), 'length_s': 1020},
                   'world_profile': {'profile_id': 'small-sparse', 'version': 1}, 'environment': {'context': 'ctx'},
                   'factory_auto_remediation': True, 'brainview_sha256': __import__('hashlib').sha256(bv.encode()).hexdigest(),
                   'steps': [{'family': 'F06'}], 'seed': 7},
                  open(os.path.join(x, 'PUBLIC.json'), 'w'))
        open(os.path.join(x, 'telemetry', 'brainview.json'), 'w').write(bv)
        with open(os.path.join(x, 'PUBLIC-EVENTS.jsonl'), 'w') as f:
            evs = [('WINDOW_OPEN', {}), ('K8S_EVENT', {'reason': 'Killing', 'message': 'arena fault actuator F01 seed=7'}),
                   ('SYMPTOM', {'signal': 'error_ratio'}), ('PHASE_ENTER', {}), ('WINDOW_CLOSE', {})]
            for i, (k, det) in enumerate(evs, 1):
                f.write(json.dumps({'seq': i, 'at': ts(i), 'kind': k, 'detail': det, 'family': 'F06'}) + '\n')
        json.dump({'series': [{'name': 'error_ratio', 'unit': 'ratio', 'points': [[ts(i), 0.01] for i in range(2500)]}],
                   'symptoms': [{'signal': 'error_ratio', 'first_seen': ts(3), 'last_seen': ts(9)}],
                   'dependency_health': [{'service_slot': 'svc-001', 'error_ratio_window': 0.0, 'requests': 5}]},
                  open(os.path.join(x, 'telemetry', 'OBSERVABLE.json'), 'w'))
        # malformed experiment must not break the list; symlinked file must not be followed
        y = os.path.join(cls.d, 'experiments', 'x-bad')
        os.makedirs(os.path.join(y, 'telemetry'))
        open(os.path.join(y, 'PUBLIC.json'), 'w').write('{"profile": "x"')
        os.symlink(os.path.join(cls.d, 'private', 'x-abc123', 'EPISODE.json'), os.path.join(y, 'telemetry', 'OBSERVABLE.json'))
        cls.tok = 't' * 40
        s = socket.socket()
        s.bind(('127.0.0.1', 0))
        cls.port = s.getsockname()[1]
        s.close()
        # intermediate-directory symlink into private/ must not be followed (review r2 m2)
        z = os.path.join(cls.d, 'experiments', 'x-mid')
        os.makedirs(z)
        json.dump({'window': {'start': ts(0), 'end': ts(1020), 'length_s': 1020}}, open(os.path.join(z, 'PUBLIC.json'), 'w'))
        os.makedirs(os.path.join(cls.d, 'private', 'tdir'))
        json.dump({'series': [{'name': 'PRIVATETRUTH', 'unit': 'x', 'points': []}], 'dependency_health': 5},
                  open(os.path.join(cls.d, 'private', 'tdir', 'OBSERVABLE.json'), 'w'))
        os.symlink(os.path.join(cls.d, 'private', 'tdir'), os.path.join(z, 'telemetry'))
        cal = [{'contract_id': 'C001', 'version': 1, 'status': 'PROPOSED', 'sha256': 'a' * 64},
               {'contract_id': 'F03-error-band', 'version': 1, 'status': 'PROPOSED', 'sha256': 'b' * 64}]
        cls.srv = server.make_server(cls.d, '127.0.0.1', cls.port, cls.tok, calibration_view=cal, mode=True)
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()

    @classmethod
    def tearDownClass(cls):
        cls.srv.shutdown()
        cls.srv.server_close()

    def get(self, path, tok=True, method='GET'):
        r = urllib.request.Request('http://127.0.0.1:%d%s' % (self.port, path), method=method)
        if tok:
            r.add_header('Authorization', 'Bearer ' + self.tok)
        try:
            with urllib.request.urlopen(r, timeout=5) as resp:
                return resp.status, json.loads(resp.read())
        except urllib.error.HTTPError as e:
            return e.code, json.loads(e.read())

    def test_health_unauth_rest_auth(self):
        self.assertEqual(self.get('/healthz', tok=False)[0], 200)
        self.assertEqual(self.get('/api/v1/factory/status', tok=False)[0], 401)
        st, b = self.get('/api/v1/factory/status')
        self.assertEqual(st, 200)
        self.assertFalse(b['brain_connected'])
        self.assertIs(b['factory_auto_remediation_configured'], True)

    def test_read_only(self):
        for m in ('POST', 'PUT', 'DELETE', 'PATCH', 'OPTIONS', 'TRACE'):
            self.assertEqual(self.get('/api/v1/factory/experiments', method=m)[0], 405)

    def test_sanitized_projection(self):
        st, b = self.get('/api/v1/factory/experiments/x-abc123')
        self.assertEqual(st, 200)
        blob = json.dumps(b)
        for leak in ('F06', '"seed"', 'ACCEPT', 'verdict', 'steps'):
            self.assertNotIn(leak, blob)
        self.assertEqual(b['window']['length_s'], server.PUBLIC_WINDOW_S)

    def test_events_dense_allowlisted(self):
        st, ev = self.get('/api/v1/factory/experiments/x-abc123/events')
        self.assertEqual(st, 200)
        kinds = [e['kind'] for e in ev['items']]
        self.assertNotIn('PHASE_ENTER', kinds)
        self.assertNotIn('arena fault', json.dumps(ev))
        self.assertEqual(ev['items'][1]['detail'], {'reason': 'Killing'})

    def test_series_capped(self):
        st, b = self.get('/api/v1/factory/experiments/x-abc123/telemetry')
        self.assertEqual(st, 200)
        self.assertEqual(len(b['series'][0]['points']), server.MAX_POINTS)
        self.assertTrue(b['series'][0]['truncated'])

    def test_brainview_only_when_sealed(self):
        st, b = self.get('/api/v1/factory/experiments/x-abc123/telemetry?plane=brainview')
        self.assertEqual(st, 200)
        self.assertEqual(self.get('/api/v1/factory/experiments/x-abc123/telemetry?plane=other')[0], 400)

    def test_malformed_and_symlink(self):
        st, b = self.get('/api/v1/factory/experiments')
        self.assertEqual(st, 200)
        bad = [i for i in b['items'] if i['id'] == 'x-bad'][0]
        self.assertIn('store_error', bad)
        st, t = self.get('/api/v1/factory/experiments/x-bad/telemetry')
        self.assertEqual(st, 200)
        self.assertNotIn('ACCEPT', json.dumps(t))

    def test_intermediate_symlink_and_calibration(self):
        st, b = self.get('/api/v1/factory/experiments/x-mid/telemetry')
        self.assertEqual(st, 200)
        self.assertNotIn('PRIVATETRUTH', json.dumps(b))
        st, c = self.get('/api/v1/factory/calibration')
        self.assertEqual(st, 200)
        self.assertEqual([x['contract_id'] for x in c['calibration']], ['C001'])

    def test_bounds_and_ids(self):
        self.assertEqual(self.get('/api/v1/factory/experiments?limit=1000')[0], 400)
        self.assertEqual(self.get('/api/v1/factory/experiments/..%2f..%2fetc')[0], 400)
        self.assertEqual(self.get('/api/v1/factory/experiments/nope')[0], 404)
        self.assertEqual(self.get('/api/v1/factory/experiments/x-abc123/events?cursor=abc')[0], 400)
        st, b = self.get('/api/v1/factory/fault-families')
        self.assertEqual(len(b['catalogue']), 9)

    def test_bind_refusals(self):
        for a in ('0.0.0.0', '8.8.8.8', '::', '::ffff:0.0.0.0', '0.0.0.1', '240.0.0.1', '192.0.2.1', '169.254.1.1'):
            with self.assertRaises(ValueError):
                server.check_bind(a)
        with self.assertRaises(ValueError):
            server.check_bind('10.0.0.5')
        self.assertEqual(server.check_bind('10.0.0.5', allow_private=True), '10.0.0.5')
        self.assertEqual(server.check_bind('::ffff:127.0.0.1'), '127.0.0.1')

    def test_deny_scan(self):
        with self.assertRaises(server.ApiError):
            server.deny_scan({'items': [{'fault_family': 'F01'}]})
        with self.assertRaises(server.ApiError):
            server.deny_scan({'items': [{'note': 'injected at t3'}]})
        server.deny_scan({'default_window': 1, 'step_s_hint': None} if False else {'window': {'start': 't0'}})


if __name__ == '__main__':
    unittest.main()
