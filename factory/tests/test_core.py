"""Targeted tests for ODYS Factory V2 core (stdlib unittest; no cluster, no network except a loopback test server).

  python3 -I -B -m unittest discover -s factory/tests -t .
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

from factory import (admission, common, discovery, families, lifecycle, measurement,  # noqa: E402
                profile, remediation, resources, spec as specmod)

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
    from factory import local_env
    return {'nodes': [{'name': n, 'ready': True, 'unschedulable': False, 'pressure': [],
                       'allocatable': {'cpu': cpu, 'memory': mib * (1 << 20), 'pods': limits['max_pods']}}
                      for n, cpu, mib in local_env.node_caps('odys-local', limits, local_env.TOPOLOGY_FACTORY) if 'worker' in n],
            'pods': []}


class TestScale(unittest.TestCase):
    """docs/SCALE.md: the 32-vCPU caps, and modelled-usage admission of every built-in profile on them (the resource guard
    stays the safety net: caps, host gate and guard are unchanged)."""

    # (cores, GiB, pods) admission needs on the 32-vCPU caps (docs/SCALE.md "Admission per profile"); large-dense is refused
    NEED = {'small-sparse': (7.5, 10.92, 51), 'small-dense': (9.567, 20.53, 83), 'medium-mixed': (16.846, 36.15, 139)}
    CALIBRATED = {'small-dense': 'CALIBRATED_LIVE', 'medium-mixed': 'CALIBRATED_LIVE', 'large-dense': 'CALIBRATED_EXTRAPOLATED'}
    # the 2026-12-09 24-vCPU sweep: worker p95 2.81 cores and a 6.03 GiB host peak at 38 services, x 1.5 headroom
    PER_SERVICE = (2.81 / 38 * 1.5, 6.03 / 38 * 1.5)

    def test_the_32_vcpu_caps_are_the_capacity_the_go_scale_test_materializes_against(self):
        from factory import local_env
        limits = local_env.LARGE_WORLD_LIMITS
        self.assertEqual(local_env.resolve_limits(dict(limits)), limits, 'inside the limit range, so `up` accepts it')
        w = host_workers(limits)['nodes']
        # arena/internal/liveworld/scale_test.go host32Capacity
        self.assertEqual((round(sum(n['allocatable']['cpu'] for n in w) * 1000), sum(n['allocatable']['memory'] for n in w) >> 20,
                          sum(n['allocatable']['pods'] for n in w)), (30940, 63436, 500))

    def test_the_larger_profiles_carry_the_live_per_service_calibration(self):
        b = profile.builtin_profiles()
        cpu, gib = self.PER_SERVICE
        for pid, status in self.CALIBRATED.items():
            with self.subTest(pid):
                env_, ev = b[pid]['resource_envelope'], b[pid]['envelope_evidence']
                n = ev['usage']['services_max']
                self.assertEqual(n, ev['requests']['services']['max'])
                self.assertEqual(ev['usage']['status'], status)
                self.assertAlmostEqual(env_['usage_cpu_cores'], n * cpu, places=3)
                self.assertAlmostEqual(env_['usage_memory_bytes'] / (1 << 30), n * gib, places=3)
                # the fault amplification 1.5 still applies to usage; requests and their prior floor are unchanged
                self.assertEqual((env_['fault_amplification'], env_['safety_margin']), (1.5, 0.25))
                self.assertEqual((env_['prior']['cpu_cores'], env_['prior']['memory_bytes'], env_['prior']['fault_amplification']),
                                 (env_['cpu_cores'], env_['memory_bytes'], 1.0))
        ss = b['small-sparse']['resource_envelope']
        self.assertEqual(b['small-sparse']['envelope_evidence']['usage']['status'], 'MEASURED_LIVE', 'small-sparse usage is measured')
        self.assertEqual(ss['prior']['fault_amplification'], 1.5, 'and keeps its tighten-only v1 floor')

    def test_the_calibrated_profiles_on_the_32_vcpu_caps(self):
        from factory import local_env
        host = host_workers(local_env.LARGE_WORLD_LIMITS)
        for pid, (cpu, gib, pods) in self.NEED.items():
            with self.subTest(pid):
                a = resources.assess(host, profile.builtin_profiles()[pid])
                self.assertEqual(a['verdict'], 'OK', a['shortfalls'])
                self.assertEqual((round(a['need']['cpu'], 3), round(a['need']['memory'] / (1 << 30), 2), a['need']['pods']),
                                 (cpu, gib, pods))
        a = resources.assess(host, profile.builtin_profiles()['large-dense'])
        self.assertEqual(a['verdict'], 'RESOURCE_BLOCKED', 'a 201-service world needs 201 x 0.111 x 1.5 x 1.25 = 41.8 cores')
        self.assertEqual([s['dimension'] for s in a['shortfalls']], ['cpu', 'memory'])
        self.assertAlmostEqual(a['need']['cpu'], 201 * self.PER_SERVICE[0] * 1.5 * 1.25, places=3)

    def test_the_largest_calibrated_world_on_the_24_vcpu_sweep_caps(self):
        """`odys up --cpus 20 --memory-gib 72 --max-pods 250` (the sweep's caps): a world gets 18.94 CPUs, 69.94 GiB and 500
        pods; one service needs 0.111 x 1.5 x 1.25 = 0.208 cores and 0.238 x 1.5 x 1.25 = 0.446 GiB, so CPU binds at 91."""
        from factory import local_env
        host = host_workers(dict(local_env.LARGE_WORLD_LIMITS, cpus=20, memory_gib=72, max_pods=250))
        for pid in self.CALIBRATED:
            with self.subTest(pid):
                m = resources.calibrated_max_services(host, profile.builtin_profiles()[pid])
                self.assertEqual((m['services'], m['binding']), (91, 'cpu'))
                self.assertEqual(m['per_service_need']['cpu_cores'], round(self.PER_SERVICE[0] * 1.5 * 1.25, 4))
        m = resources.calibrated_max_services(host_workers(local_env.LARGE_WORLD_LIMITS), profile.builtin_profiles()['large-dense'])
        self.assertEqual((m['services'], m['binding']), (138, 'memory'), 'on the 32-vCPU caps memory binds first')

    def test_the_guard_still_refuses_below_the_need(self):
        from factory import local_env
        ld = profile.builtin_profiles()['medium-mixed']
        for k, less in (('cpus', 17), ('memory_gib', 36), ('max_pods', 69)):
            with self.subTest(k):
                a = resources.assess(host_workers(dict(local_env.LARGE_WORLD_LIMITS, **{k: less})), ld)
                self.assertEqual(a['verdict'], 'RESOURCE_BLOCKED')
        busy = host_workers(local_env.LARGE_WORLD_LIMITS)
        busy['pods'] = [{'node': busy['nodes'][0]['name'], 'phase': 'Running', 'namespace': 'other',
                         'containers': [{'requests': {'cpu': 15.0, 'memory': 0}}]}]
        self.assertEqual(resources.assess(busy, ld)['verdict'], 'RESOURCE_BLOCKED', 'what already runs counts against it')
        self.assertEqual(resources.assess(host_workers(local_env.LARGE_WORLD_LIMITS), ld)['verdict'], 'OK')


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




if __name__ == '__main__':
    unittest.main()
