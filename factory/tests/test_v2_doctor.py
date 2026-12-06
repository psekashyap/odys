"""Focused offline tests for `cli.py doctor` (P1A + P1B). No cluster, no Docker and no network: kubectl is an in-process
fake or a small fake executable script in a temporary directory. Host facts (OS, CPU, /proc/meminfo, disk), `which`,
`sysctl` and `docker` are deterministic fakes. Nothing here proves behaviour on a real macOS or Linux host.

  python3 -I -B factory/tests/test_v2_doctor.py
"""
import atexit
import collections
import contextlib
import hashlib
import io
import json
import os
import shutil
import sys
import tempfile
import time
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from factory import cli, common, discovery, doctor  # noqa: E402


def node(name, ready=True, unschedulable=False, pressure=()):
    conds = [{'type': 'Ready', 'status': 'True' if ready else 'False'}] + [{'type': p, 'status': 'True'} for p in pressure]
    return {'metadata': {'name': name}, 'spec': {'unschedulable': unschedulable},
            'status': {'conditions': conds, 'allocatable': {'cpu': '4', 'memory': '16Gi', 'pods': '110',
                                                             'ephemeral-storage': '50Gi'},
                       'nodeInfo': {'kubeletVersion': 'v1.31.0', 'containerRuntimeVersion': 'containerd://1.7'}}}


class FakeKubectl:
    """Answers the read-only calls doctor and discovery make, from canned data. `fail` maps an args prefix to an error
    message. `can_i` maps 'verb resource' to 'yes'/'no'. Default: every permission is 'yes'."""

    def __init__(self, nodes=None, can_i=None, fail=None, api_resources=('pods', 'nodes.metrics.k8s.io'), namespaces=()):
        self.nodes = [node('n0')] if nodes is None else nodes
        self.namespaces = [{'metadata': {'name': n}, 'status': {'phase': ph}} for n, ph in namespaces]
        self.can_i, self.fail, self.api_resources = dict(can_i or {}), dict(fail or {}), api_resources
        self.calls, self.context = [], 'ctx-fake'

    def __call__(self, context, kubectl=None):  # used as make_kubectl
        self.context = context
        return self

    def run(self, *args):
        self.calls.append(args)
        for prefix, msg in self.fail.items():
            if args[:len(prefix)] == prefix:
                raise common.KubectlError(msg)
        if args[0] == 'version':
            return json.dumps({'serverVersion': {'gitVersion': 'v1.31.0', 'platform': 'linux/arm64'}})
        if args[0] == 'api-resources':
            return '\n'.join(self.api_resources) + '\n'
        if args[0] == 'auth':
            return self.can_i.get('%s %s' % (args[2], args[3]), 'yes') + '\n'
        if args[:3] == ('get', 'namespace', 'kube-system'):
            return json.dumps({'metadata': {'name': 'kube-system', 'uid': 'uid-123'}})
        if args[:2] == ('get', 'nodes'):
            return json.dumps({'items': self.nodes})
        if args[:2] == ('get', 'namespaces'):
            return json.dumps({'items': self.namespaces})
        if args[0] == 'get':
            return json.dumps({'items': []})
        raise AssertionError('unexpected call %r' % (args,))

    def json(self, *args):
        return json.loads(self.run(*args))


def by_id(report):
    return {c['id']: c for c in report['checks']}


GI = 1 << 30
DU = collections.namedtuple('DU', 'total used free')


class FakeHostRun:
    """Fake for doctor.run_host_command. `answers` maps argv[1:] tuples to (rc, stdout, stderr). Every call must pass the
    same allow-list the real runner enforces."""

    def __init__(self, answers=None):
        self.answers, self.calls = dict(answers or {}), []

    def __call__(self, argv):
        name, args = os.path.basename(argv[0]), list(argv[1:])
        assert name in doctor._HOST_COMMANDS and doctor._HOST_COMMANDS[name](args), 'not allow-listed: %r' % (argv,)
        self.calls.append(tuple(argv))
        return self.answers.get(tuple(args), (1, '', 'unexpected command in test'))


def which_of(**paths):
    return lambda name: paths.get(name)


_TMP = tempfile.mkdtemp(prefix='doctor-test-')
atexit.register(shutil.rmtree, _TMP, True)


def meminfo(text):
    path = os.path.join(_TMP, 'meminfo-%d' % abs(hash(text)))
    with open(path, 'w') as f:
        f.write(text)
    return path


LINUX_MEMINFO = 'MemTotal:       16384000 kB\nMemFree:         1000000 kB\nMemAvailable:   10240000 kB\n'


def linux_host(**over):
    h = {'system': lambda: 'Linux', 'machine': lambda: 'x86_64', 'cpu_count': lambda: 8,
         'meminfo': meminfo(LINUX_MEMINFO), 'disk_usage': lambda p: DU(100 * GI, 60 * GI, 40 * GI)}
    h.update(over)
    return h


def diag(**kw):
    """diagnose() with every host-side input deterministic: Linux host, no docker/kind/sysctl, no host commands."""
    kw.setdefault('context', 'ctx-a')
    kw.setdefault('kubectl', sys.executable)
    kw.setdefault('which', which_of())
    kw.setdefault('run', FakeHostRun())
    kw.setdefault('host', linux_host())
    kw.setdefault('workdir', '/work')
    return doctor.diagnose(**kw)


def run(fake, **kw):
    return diag(make_kubectl=fake, **kw)


class DoctorTests(unittest.TestCase):
    def test_missing_kubectl_fails_and_runs_nothing(self):
        def never(*a, **k):
            raise AssertionError('kubectl must not be invoked when it is missing')
        r = diag(kubectl='/nonexistent/dir/kubectl', make_kubectl=never)
        c = by_id(r)
        self.assertEqual(c['kubectl']['status'], 'FAIL')
        self.assertIn('--kubectl PATH', c['kubectl']['remedy'])
        self.assertEqual(c['nodes']['status'], 'NOT_CHECKED')
        self.assertEqual(c['permission: create namespaces']['status'], 'NOT_CHECKED')
        self.assertEqual(r['exit_code'], doctor.EXIT_MANDATORY)
        self.assertEqual(r['overall'], 'MANDATORY_CHECKS_NOT_PASSED')

    def test_missing_kubectl_on_path(self):
        r = diag(kubectl='kubectl', make_kubectl=lambda *a, **k: self.fail('must not run'))
        self.assertEqual(by_id(r)['kubectl']['status'], 'FAIL')
        self.assertEqual(r['exit_code'], 3)

    def test_cli_json_exit_code_for_missing_kubectl(self):
        buf = io.StringIO()
        real = doctor.diagnose
        det = {'which': which_of(), 'run': FakeHostRun(), 'host': linux_host()}
        with contextlib.redirect_stdout(buf), \
                mock.patch.object(doctor, 'diagnose', side_effect=lambda *a, **k: real(*a, **dict(k, **det))):
            rc = cli.main(['doctor', '--context', 'ctx-a', '--kubectl', '/nonexistent/kubectl', '--json'])
        self.assertEqual(rc, 3)
        r = json.loads(buf.getvalue())
        self.assertEqual(r['schema'], 'odys.factory.v2.doctor-report.v1')
        self.assertEqual(r['live_injection_readiness'], 'NOT_ASSESSED')

    def test_cli_requires_context(self):
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as e:
            cli.main(['doctor'])
        self.assertEqual(e.exception.code, 2)

    def test_invalid_context_through_real_runner(self):
        # A fake kubectl executable that behaves like kubectl given an unknown --context; it exercises common.Kubectl.
        with tempfile.TemporaryDirectory() as d:
            exe = os.path.join(d, 'kubectl')
            with open(exe, 'w') as f:
                f.write('#!/bin/sh\necho \'error: context "nope" does not exist\' >&2\nexit 1\n')
            os.chmod(exe, 0o755)
            r = diag(context='nope', kubectl=exe)
        c = by_id(r)
        self.assertEqual(c['kubectl']['status'], 'PASS')
        self.assertEqual(c['context']['status'], 'FAIL')
        self.assertEqual(c['context']['data']['error_class'], 'CONTEXT_NOT_FOUND')
        self.assertIn('kubectl config get-contexts', c['context']['remedy'])
        self.assertEqual(c['api_reachable']['status'], 'NOT_CHECKED')
        self.assertEqual(c['nodes']['status'], 'NOT_CHECKED')
        self.assertEqual(r['exit_code'], 3)

    def test_unreachable_api(self):
        fake = FakeKubectl(fail={('version',): 'version -o json: rc 1: Unable to connect to the server: dial tcp '
                                               '127.0.0.1:6443: connect: connection refused'})
        r = run(fake)
        c = by_id(r)
        self.assertEqual(c['context']['status'], 'UNKNOWN')
        self.assertEqual(c['api_reachable']['status'], 'FAIL')
        self.assertEqual(c['api_reachable']['data']['error_class'], 'UNREACHABLE')
        self.assertEqual(c['nodes']['status'], 'NOT_CHECKED')
        self.assertEqual(fake.calls, [('version', '-o', 'json')], 'no discovery after an unreachable API')
        self.assertEqual(r['exit_code'], 3)

    def test_accessible_simulated_cluster(self):
        fake = FakeKubectl(nodes=[node('n0'), node('n1', ready=False)])
        r = run(fake)
        c = by_id(r)
        for cid in ('kubectl', 'context', 'api_reachable', 'nodes', 'permission: create namespaces',
                    'permission: delete namespaces', 'discovery_reads', 'metrics_api', 'node_pressure'):
            self.assertEqual(c[cid]['status'], 'PASS', cid)
        self.assertEqual(c['nodes']['data']['usable'], ['n0'])
        self.assertEqual(c['prometheus']['status'], 'NOT_CHECKED')
        self.assertEqual(c['experiment_namespaces']['status'], 'NOT_CHECKED')
        self.assertEqual(c['docker_engine']['status'], 'NOT_CHECKED')
        self.assertEqual(c['images']['status'], 'NOT_CHECKED')
        self.assertEqual(r['exit_code'], 0)
        self.assertEqual(r['overall'], 'MANDATORY_CHECKS_PASS')
        self.assertEqual(r['live_injection_readiness'], 'NOT_ASSESSED')
        self.assertEqual(r['cluster']['uid'], 'uid-123')
        self.assertEqual([n['name'] for n in r['nodes']], ['n0', 'n1'])
        for args in fake.calls:  # read-only: every call is a READ_VERB (common.Kubectl enforces this live)
            self.assertIn(args[0], common.READ_VERBS)
        text = doctor.render(r)
        self.assertIn('MANDATORY_CHECKS_PASS (exit 0)', text)
        self.assertIn('never authorizes live fault injection', text)

    def test_no_ready_node_fails(self):
        r = run(FakeKubectl(nodes=[node('n0', ready=False), node('n1', unschedulable=True)]))
        self.assertEqual(by_id(r)['nodes']['status'], 'FAIL')
        self.assertEqual(r['exit_code'], 3)

    def test_failed_permission_check(self):
        fake = FakeKubectl(can_i={'create namespaces': 'no', 'create pods/exec': 'no'},
                           fail={('auth', 'can-i', 'delete', 'namespaces'): 'auth can-i delete: rc 1: Unauthorized'})
        r = run(fake)
        c = by_id(r)
        cn = c['permission: create namespaces']
        self.assertEqual((cn['status'], cn['mandatory']), ('FAIL', True))
        self.assertIn('ClusterRole', cn['remedy'])
        # A probe that errored is UNKNOWN, never a silent denial and never a PASS.
        dn = c['permission: delete namespaces']
        self.assertEqual(dn['status'], 'UNKNOWN')
        self.assertEqual(dn['data']['error_class'], 'UNAUTHENTICATED')
        pe = c['permission: create pods/exec']
        self.assertEqual((pe['status'], pe['mandatory']), ('FAIL', False))
        self.assertEqual(c['permission: get pods/log']['status'], 'PASS')
        self.assertEqual(r['exit_code'], 3)

    def test_forbidden_node_read(self):
        fake = FakeKubectl(fail={('get', 'nodes'): 'get nodes -o: rc 1: Error from server (Forbidden): nodes is forbidden: '
                                                   'User "dev" cannot list resource "nodes"'})
        r = run(fake)
        c = by_id(r)
        self.assertEqual(c['nodes']['status'], 'FAIL')
        self.assertEqual(c['nodes']['data']['error_class'], 'FORBIDDEN')
        self.assertEqual(r['exit_code'], 3)

    def test_other_read_failures_are_unknown_not_pass(self):
        fake = FakeKubectl(fail={('get', 'customresourcedefinitions'): 'rc 1: Error from server (Forbidden): forbidden',
                                 ('api-resources',): 'rc 1: timed out'})
        c = by_id(run(fake))
        self.assertEqual(c['discovery_reads']['status'], 'UNKNOWN')
        self.assertEqual(c['discovery_reads']['data']['errors']['crds']['class'], 'FORBIDDEN')
        self.assertEqual(c['metrics_api']['status'], 'UNKNOWN')

    def test_metrics_api_absent_is_fail_advisory(self):
        r = run(FakeKubectl(api_resources=('pods', 'deployments.apps')))
        self.assertEqual(by_id(r)['metrics_api']['status'], 'FAIL')
        self.assertFalse(by_id(r)['metrics_api']['mandatory'])
        self.assertEqual(r['exit_code'], 0)

    def test_prometheus_not_ready_is_fail_advisory(self):
        down = {'prometheus': 'http://prom.invalid', 'ready': False, 'series': {}, 'error': 'connection refused'}
        with mock.patch.object(discovery, 'probe_prometheus', return_value=down):
            r = run(FakeKubectl(), prometheus='http://prom.invalid')
        p = by_id(r)['prometheus']
        self.assertEqual((p['status'], p['mandatory']), ('FAIL', False))
        self.assertIn('connection refused', p['detail'])
        self.assertEqual(r['exit_code'], 0)

    def test_prometheus_ready_reports_unanswered_series(self):
        up = {'prometheus': 'http://prom.invalid', 'ready': True, 'series': {'up': 12, 'kube_pod_status_ready': None}}
        with mock.patch.object(discovery, 'probe_prometheus', return_value=up):
            p = by_id(run(FakeKubectl(), prometheus='http://prom.invalid'))['prometheus']
        self.assertEqual(p['status'], 'PASS')
        self.assertEqual(p['data']['unanswered_series'], ['kube_pod_status_ready'])

    def test_every_status_is_in_vocabulary(self):
        for fake in (FakeKubectl(), FakeKubectl(can_i={'create namespaces': 'no'})):
            for ch in run(fake)['checks']:
                self.assertIn(ch['status'], doctor.STATUSES)
        self.assertEqual(len([cid for cid in discovery.CAN_I]), 10)



class HostTests(unittest.TestCase):
    """P1B host and filesystem diagnostics (scope HOST_OS). Simulated hosts only."""

    def test_linux_host_facts(self):
        r = run(FakeKubectl())
        c = by_id(r)
        for cid in ('host_os', 'host_cpu', 'host_memory_total', 'host_memory_available', 'host_disk'):
            self.assertEqual(c[cid]['status'], 'PASS', cid)
        h = r['host']
        self.assertEqual((h['scope'], h['os'], h['arch'], h['logical_cpus']), ('HOST_OS', 'Linux', 'x86_64', 8))
        self.assertEqual(h['mem_total_bytes'], 16384000 * 1024)
        self.assertEqual(h['mem_available_bytes'], 10240000 * 1024)  # resources.host_probe MemAvailable
        self.assertEqual(h['disk'], {'path': '/work', 'total_bytes': 100 * GI, 'free_bytes': 40 * GI})
        self.assertIn('MemAvailable', c['host_memory_available']['data']['source'])
        self.assertEqual(r['nodes'][0]['scope'], 'KUBERNETES_NODE_ALLOCATABLE')
        self.assertEqual(r['exit_code'], 0)

    def test_linux_without_memavailable_is_unknown(self):
        r = run(FakeKubectl(), host=linux_host(meminfo=meminfo('MemTotal: 2048 kB\nMemFree: 1024 kB\n')))
        c = by_id(r)
        self.assertEqual(c['host_memory_total']['status'], 'PASS')
        self.assertEqual(c['host_memory_available']['status'], 'UNKNOWN')
        self.assertIsNone(r['host']['mem_available_bytes'])

    def test_linux_unreadable_meminfo_is_unknown(self):
        c = by_id(run(FakeKubectl(), host=linux_host(meminfo=os.path.join(_TMP, 'absent'))))
        self.assertEqual(c['host_memory_total']['status'], 'UNKNOWN')
        self.assertEqual(c['host_memory_available']['status'], 'UNKNOWN')

    def test_macos_total_from_sysctl_and_no_invented_available(self):
        hr = FakeHostRun({('-n', 'hw.memsize'): (0, '34359738368\n', '')})
        r = run(FakeKubectl(), which=which_of(sysctl='/usr/sbin/sysctl'), run=hr,
                host=linux_host(system=lambda: 'Darwin', machine=lambda: 'arm64', cpu_count=lambda: 10))
        c = by_id(r)
        self.assertEqual(c['host_os']['status'], 'PASS')
        self.assertEqual(c['host_memory_total']['status'], 'PASS')
        self.assertEqual(r['host']['mem_total_bytes'], 32 * GI)
        self.assertEqual(c['host_memory_total']['data']['source'], 'sysctl hw.memsize')
        self.assertEqual(c['host_memory_available']['status'], 'UNKNOWN')
        self.assertIn('estimate', c['host_memory_available']['detail'])
        self.assertIsNone(r['host']['mem_available_bytes'])
        self.assertEqual(hr.calls, [('/usr/sbin/sysctl', '-n', 'hw.memsize')])

    def test_macos_sysctl_failure_is_unknown(self):
        hr = FakeHostRun({('-n', 'hw.memsize'): (1, '', 'sysctl: unknown oid')})
        c = by_id(run(FakeKubectl(), which=which_of(sysctl='/usr/sbin/sysctl'), run=hr,
                      host=linux_host(system=lambda: 'Darwin')))
        self.assertEqual(c['host_memory_total']['status'], 'UNKNOWN')

    def test_unsupported_os(self):
        r = run(FakeKubectl(), host=linux_host(system=lambda: 'Windows'))
        c = by_id(r)
        self.assertEqual((c['host_os']['status'], c['host_os']['mandatory']), ('FAIL', False))
        self.assertEqual(c['host_memory_total']['status'], 'UNKNOWN')
        self.assertEqual(c['host_memory_available']['status'], 'UNKNOWN')

    def test_cpu_count_unknown(self):
        self.assertEqual(by_id(run(FakeKubectl(), host=linux_host(cpu_count=lambda: None)))['host_cpu']['status'],
                         'UNKNOWN')

    def test_disk_unreadable_is_unknown(self):
        def boom(p):
            raise FileNotFoundError(2, 'No such file or directory', p)
        c = by_id(run(FakeKubectl(), host=linux_host(disk_usage=boom), workdir='/nope'))
        self.assertEqual(c['host_disk']['status'], 'UNKNOWN')
        self.assertIn('--workdir', c['host_disk']['remedy'])

    def test_host_checks_run_even_without_kubectl(self):
        c = by_id(diag(kubectl='/nonexistent/kubectl'))
        self.assertEqual(c['kubectl']['status'], 'FAIL')
        self.assertEqual(c['host_disk']['status'], 'PASS')


DESKTOP_INFO = json.dumps({'ServerVersion': '27.3.1', 'OperatingSystem': 'Docker Desktop', 'OSType': 'linux',
                           'Architecture': 'aarch64', 'NCPU': 4, 'MemTotal': 8 * GI})


class DockerAndImageTests(unittest.TestCase):
    """P1B Docker/kind availability and LOCAL_CACHE_ONLY image inspection. Docker itself is always a fake."""

    def tools(self, answers=None):
        return {'which': which_of(docker='/usr/bin/docker', kind='/usr/local/bin/kind'), 'run': FakeHostRun(answers)}

    def test_tools_absent(self):
        r = run(FakeKubectl())
        c = by_id(r)
        self.assertEqual((c['tool: docker']['status'], c['tool: docker']['mandatory']), ('FAIL', False))
        self.assertEqual(c['tool: kind']['status'], 'FAIL')
        self.assertEqual(c['docker_engine']['status'], 'NOT_CHECKED')
        self.assertIsNone(r['docker_engine'])
        self.assertEqual(r['exit_code'], 0, 'docker/kind are advisory (a remote cluster needs neither)')

    def test_tools_present_but_engine_down(self):
        kw = self.tools({('info', '--format', '{{json .}}'): (1, '', 'Cannot connect to the Docker daemon at '
                                                                     'unix:///var/run/docker.sock')})
        c = by_id(run(FakeKubectl(), images=['busybox:1.36'], **kw))
        self.assertEqual(c['tool: docker']['status'], 'PASS')
        self.assertIn('does not show it is running', c['tool: docker']['detail'])
        self.assertEqual(c['tool: kind']['status'], 'PASS')
        self.assertEqual(c['docker_engine']['status'], 'FAIL')
        self.assertIn('Cannot connect', c['docker_engine']['detail'])
        self.assertEqual(c['image: busybox:1.36']['status'], 'NOT_CHECKED')
        self.assertEqual([a[1] for a in kw['run'].calls], ['info'], 'no image inspect when the engine is down')

    def test_docker_server_errors_fail(self):
        info = json.dumps({'ServerErrors': ['permission denied while trying to connect']})
        c = by_id(run(FakeKubectl(), **self.tools({('info', '--format', '{{json .}}'): (0, info, '')})))
        self.assertEqual(c['docker_engine']['status'], 'FAIL')
        self.assertIn('permission denied', c['docker_engine']['detail'])

    def test_docker_engine_capacity_is_separate_from_host(self):
        r = run(FakeKubectl(), **self.tools({('info', '--format', '{{json .}}'): (0, DESKTOP_INFO, '')}))
        self.assertEqual(by_id(r)['docker_engine']['status'], 'PASS')
        e = r['docker_engine']
        self.assertEqual((e['scope'], e['ncpu'], e['mem_total_bytes'], e['os']), ('DOCKER_ENGINE', 4, 8 * GI, 'Docker Desktop'))
        self.assertEqual((r['host']['scope'], r['host']['logical_cpus']), ('HOST_OS', 8))
        text = doctor.render(r)
        self.assertIn('host (HOST_OS): Linux x86_64 cpus=8', text)
        self.assertIn('docker (DOCKER_ENGINE): Docker Desktop aarch64 cpus=4 mem=8.0Gi', text)
        self.assertIn('node (KUBERNETES_NODE_ALLOCATABLE) n0', text)

    def test_images_local_cache_only(self):
        present = json.dumps([{'Id': 'sha256:abc', 'RepoDigests': ['busybox@sha256:def'], 'Os': 'linux',
                               'Architecture': 'amd64'}])   # matches the simulated x86_64 Linux host
        kw = self.tools({('info', '--format', '{{json .}}'): (0, DESKTOP_INFO, ''),
                           ('image', 'inspect', 'busybox:1.36'): (0, present, ''),
                           ('image', 'inspect', 'ghcr.io/x/absent:1'): (1, '[]', 'Error: No such image: ghcr.io/x/absent:1'),
                           ('image', 'inspect', 'odd:1'): (1, '', 'error during connect: EOF')})
        c = by_id(run(FakeKubectl(), images=['busybox:1.36', 'ghcr.io/x/absent:1', 'odd:1', '--rm'], **kw))
        p = c['image: busybox:1.36']
        self.assertEqual(p['status'], 'PASS')
        self.assertEqual((p['data']['evidence_scope'], p['data']['kubernetes_availability']), ('LOCAL_CACHE_ONLY', 'UNKNOWN'))
        self.assertIn('does not show that a Kubernetes node has or can pull it', p['detail'])
        self.assertEqual(p['data']['repo_digests'], ['busybox@sha256:def'])
        a = c['image: ghcr.io/x/absent:1']
        self.assertEqual(a['status'], 'FAIL')
        self.assertEqual(a['data']['kubernetes_availability'], 'UNKNOWN')
        self.assertIn('may still pull it from a registry', a['detail'])
        self.assertEqual(c['image: odd:1']['status'], 'UNKNOWN')
        self.assertEqual(c['image: --rm']['status'], 'FAIL')  # refused before any command (no argument injection)
        self.assertNotIn(('/usr/bin/docker', 'image', 'inspect', '--rm'), kw['run'].calls)

    def test_no_images_requested(self):
        self.assertEqual(by_id(run(FakeKubectl()))['images']['status'], 'NOT_CHECKED')

    def test_host_command_allow_list_refuses_writes(self):
        for argv in (['docker', 'pull', 'busybox'], ['docker', 'image', 'rm', 'busybox'], ['docker', 'build', '.'],
                     ['kind', 'load', 'docker-image', 'x'], ['kind', 'create', 'cluster'], ['sysctl', '-w', 'a=b'],
                     ['docker', 'image', 'inspect', '--format', 'x'], ['docker', 'info'], ['kubectl', 'apply']):
            with self.assertRaises(ValueError, msg=argv):
                doctor.run_host_command(argv)


class NamespaceAndMetricsTests(unittest.TestCase):
    """P1B operator-selected experiment-namespace pattern and the discovery metrics.k8s.io fix."""

    NS = (('default', 'Active'), ('kube-system', 'Active'), ('odys-w-001', 'Active'), ('odys-w-002', 'Terminating'),
          ('arena-ep-old', 'Active'))

    def test_pattern_matches_reported(self):
        r = run(FakeKubectl(namespaces=self.NS), experiment_namespace_regex=r'^odys-w-')
        e = by_id(r)['experiment_namespaces']
        self.assertEqual((e['status'], e['mandatory']), ('FAIL', False))
        self.assertEqual(e['data']['matches'], [{'name': 'odys-w-001', 'phase': 'Active'},
                                                {'name': 'odys-w-002', 'phase': 'Terminating'}])
        self.assertIn('admission makes the execution decision', e['remedy'])
        self.assertEqual(r['exit_code'], 0, 'doctor stays diagnostic; admission decides')

    def test_no_match_is_not_proof_of_absence(self):
        e = by_id(run(FakeKubectl(namespaces=self.NS), experiment_namespace_regex=r'^nothing-'))['experiment_namespaces']
        self.assertEqual(e['status'], 'PASS')
        self.assertIs(e['data']['proves_no_experiment'], False)
        self.assertIn('does not prove', e['detail'])

    def test_no_pattern_assumes_no_historical_default(self):
        e = by_id(run(FakeKubectl(namespaces=self.NS)))['experiment_namespaces']
        self.assertEqual(e['status'], 'NOT_CHECKED')
        self.assertIn('no historical default', e['detail'])

    def test_unreadable_namespaces_is_unknown(self):
        fake = FakeKubectl(namespaces=self.NS, fail={('get', 'namespaces'): 'rc 1: Error from server (Forbidden): '
                                                                           'namespaces is forbidden'})
        e = by_id(run(fake, experiment_namespace_regex=r'^odys-w-'))['experiment_namespaces']
        self.assertEqual(e['status'], 'UNKNOWN')
        self.assertEqual(e['data']['error_class'], 'FORBIDDEN')

    def test_invalid_pattern(self):
        r = run(FakeKubectl(namespaces=self.NS), experiment_namespace_regex='(')
        self.assertEqual(by_id(r)['experiment_namespaces']['status'], 'FAIL')
        self.assertEqual(by_id(r)['api_reachable']['status'], 'PASS')

    def test_pattern_not_checked_when_api_unreachable(self):
        fake = FakeKubectl(fail={('version',): 'rc 1: Unable to connect to the server'})
        self.assertEqual(by_id(run(fake, experiment_namespace_regex='^x'))['experiment_namespaces']['status'], 'NOT_CHECKED')

    def test_discovery_metrics_group_names(self):
        f = discovery.serves_metrics_api
        self.assertTrue(f(['pods', 'nodes.metrics.k8s.io']))
        self.assertTrue(f(['pods.metrics.k8s.io']))
        self.assertTrue(f(['metrics.k8s.io/v1beta1']))
        self.assertTrue(f(['metrics.k8s.io']))
        self.assertFalse(f(['pods', 'deployments.apps']))
        self.assertFalse(f(['pods.custom.metrics.k8s.io', 'externalmetrics.external.metrics.k8s.io']))
        self.assertFalse(f([]))
        self.assertFalse(f(None))

    def test_discover_and_doctor_agree(self):
        for names, want in ((('pods', 'nodes.metrics.k8s.io'), True), (('pods', 'pods.custom.metrics.k8s.io'), False)):
            fake = FakeKubectl(api_resources=names)
            env = discovery.discover(fake, experiment_namespace_regex=None)
            self.assertIs(env['observability']['metrics_api'], want)
            self.assertEqual(by_id(run(FakeKubectl(api_resources=names)))['metrics_api']['status'],
                             'PASS' if want else 'FAIL')

    def test_cli_plumbs_p1b_flags(self):
        seen = {}

        def fake_diag(*a, **k):
            seen.update(k)
            return {'exit_code': 0, 'checks': []}
        with mock.patch.object(doctor, 'diagnose', side_effect=fake_diag), contextlib.redirect_stdout(io.StringIO()):
            rc = cli.main(['doctor', '--context', 'c', '--json', '--experiment-namespace-regex', '^w-',
                           '--image', 'a:1', '--image', 'b:2', '--workdir', '/data'])
        self.assertEqual(rc, 0)
        self.assertEqual((seen['experiment_namespace_regex'], seen['images'], seen['workdir']), ('^w-', ['a:1', 'b:2'], '/data'))

    def test_json_report_is_machine_readable(self):
        kw = {'which': which_of(docker='/usr/bin/docker'),
              'run': FakeHostRun({('info', '--format', '{{json .}}'): (0, DESKTOP_INFO, '')})}
        r = run(FakeKubectl(namespaces=self.NS), experiment_namespace_regex='^odys-', images=['x:1'], **kw)
        back = json.loads(json.dumps(r, sort_keys=True))
        self.assertEqual(back['live_injection_readiness'], 'NOT_ASSESSED')
        self.assertEqual(sum(back['counts'].values()), len(back['checks']))
        self.assertTrue(all(ch['status'] in doctor.STATUSES for ch in back['checks']))
        self.assertTrue(all('remedy' in ch for ch in back['checks'] if ch['status'] == 'FAIL'))


def _connector_fixtures():
    import importlib.util
    spec = importlib.util.spec_from_file_location('odys_test_v2_connector_fixtures_doctor', os.path.join(HERE, 'test_connector.py'))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class ExecutorKubectl:
    """make_kubectl test double for the executor identity: records how it was built and answers `auth can-i` as the world RBAC
    would: yes to what it grants, no (exit 1, `no` on stdout, as common.Kubectl raises it) to policy.must_deny, unless the
    question is in `deny` (no), `fail` (an error) or `allow` (yes: a privilege the identity must not have)."""

    def __init__(self, deny=(), fail=(), allow=()):
        from factory.connector import policy as pol
        self.deny, self.fail, self.allow, self.built, self.calls = set(deny), set(fail), set(allow), [], []
        self.denied = {' '.join(a[2:]) for a in pol.must_deny('arena-ep1')}

    def __call__(self, context, kubectl=None, kubeconfig=None):
        self.built.append({'context': context, 'kubectl': kubectl, 'kubeconfig': kubeconfig})
        self.context = context
        return self

    def run(self, *args):
        self.calls.append(args)
        assert args[:2] == ('auth', 'can-i'), args
        key = ' '.join(args[2:])
        if key in self.fail:
            raise common.KubectlError('auth can-i: rc 1: Unable to connect to the server: i/o timeout')
        if key in self.allow:
            return 'yes\n'
        if key in self.deny or key in self.denied:
            raise common.KubectlError('auth can-i: rc 1: ')
        return 'yes\n'


class ExecutorPermissionTests(unittest.TestCase):
    """C1-B5: doctor (the existing setup mechanism) verifies, read-only, that the executor's own identity (the pinned kubectl,
    kubeconfig and context of the operator connector config) holds every permission the adopted policy generates, and names
    the generated manifest it checked. Applying it stays a human, out-of-band step. No cluster: kubectl is a test double."""

    def setUp(self):
        from factory.connector import engine as eng, policy as pol
        self.eng, self.pol = eng, pol
        self.tc = _connector_fixtures()
        self.f = self.tc.Fixture()
        self.addCleanup(shutil.rmtree, self.f.d, True)
        self.addCleanup(self.f.engine.close)
        self.kubectl = os.path.join(self.f.d, 'kubectl')
        self.tc.wt(self.kubectl, '#!/bin/sh\nexit 99\n')
        os.chmod(self.kubectl, 0o755)
        self.kubeconfig = os.path.join(self.f.d, 'kubeconfig')
        self.tc.wt(self.kubeconfig, self.tc.token_kubeconfig())  # test fixture: the executor's own token kubeconfig
        os.chmod(self.kubeconfig, 0o600)
        self.cfg = os.path.join(self.f.d, 'executor-connector.json')
        self.write()

    def write(self, **exe_over):
        c = common.read_json(self.f.cfg_path)
        pins = dict(kubectl=self.kubectl, kubectl_sha256=common.sha256_file(self.kubectl), kubeconfig=self.kubeconfig,
                    kubeconfig_sha256=common.sha256_file(self.kubeconfig))
        c['executor'] = dict(c['executor'], **dict(pins, **exe_over))
        c['executor'] = {k: v for k, v in c['executor'].items() if v is not None}
        if os.path.exists(self.cfg):
            os.chmod(self.cfg, 0o600)
        self.tc.wj(self.cfg, c)
        os.chmod(self.cfg, 0o600)

    def check(self, fake):
        r = run(FakeKubectl(), executor_config=self.cfg, make_executor_kubectl=fake)
        return by_id(r)['executor permissions'], r

    def expected(self):
        """The can-i argv of the fixture's one world (arena-ep1, its PostgreSQL pod) and the manifest it was checked against."""
        doc, pod = self.pol.load(self.f.policy_path), 'postgres-001-6b7c9-x2x9z'
        return list(self.pol.can_i(doc, self.tc.NS, pod)), self.pol.rbac_manifest(doc, self.tc.NS, pod)

    def test_every_generated_permission_held_by_the_executor_identity_passes(self):
        fake = ExecutorKubectl()
        c, r = self.check(fake)
        self.assertEqual(c['status'], 'PASS', c)
        self.assertTrue(c['mandatory'])
        argvs, manifest = self.expected()
        self.assertEqual(fake.calls, argvs + self.pol.must_deny(self.tc.NS), 'every grant, then every privilege it must lack')
        for q in (('auth', 'can-i', '*', '*', '--all-namespaces'), ('auth', 'can-i', 'list', 'secrets', '--all-namespaces'),
                  ('auth', 'can-i', 'create', 'pods/%s' % self.pol.NEGATIVE_POD, '--subresource=exec', '-n', self.tc.NS)):
            self.assertIn(q, fake.calls, 'no cluster-admin, no secrets, no exec on another pod')
        self.assertIn('denied', c['detail'])
        self.assertIn(('auth', 'can-i', 'create', 'pods/postgres-001-6b7c9-x2x9z', '--subresource=exec', '-n', self.tc.NS), argvs,
                      'terminate_db_connections: exec on exactly the world PostgreSQL pod')
        self.assertEqual(fake.built, [{'context': 'kind-test', 'kubectl': self.kubectl, 'kubeconfig': self.kubeconfig}])
        self.assertEqual(c['data']['executor_rbac_sha256'], hashlib.sha256(manifest.encode()).hexdigest())

    def test_an_identity_with_a_privilege_it_must_not_have_fails(self):
        for q in ('* * --all-namespaces', 'list secrets --all-namespaces', 'create pods --subresource=exec -n kube-system'):
            with self.subTest(q):
                c, r = self.check(ExecutorKubectl(allow={q}))
                self.assertEqual(c['status'], 'FAIL', c)
                self.assertIn(q, c['detail'])
                self.assertIn('must not have', c['detail'])
                self.assertEqual(r['exit_code'], doctor.EXIT_MANDATORY)
        c, _ = self.check(ExecutorKubectl(fail={'* * --all-namespaces'}))
        self.assertEqual(c['status'], 'FAIL', 'an absence that cannot be confirmed fails')

    def test_the_admin_kubeconfig_or_an_expired_token_is_never_used(self):
        for name, text in (('client certificate (kind admin)', self.tc.token_kubeconfig(
                                user={'client-certificate-data': 'Q0VSVA==', 'client-key-data': 'S0VZ'})),
                           ('expired token', self.tc.token_kubeconfig(iat=int(time.time()) - 7200))):
            with self.subTest(name):
                os.chmod(self.kubeconfig, 0o600)
                self.tc.wt(self.kubeconfig, text)
                self.write()
                fake = ExecutorKubectl()
                c, r = self.check(fake)
                self.assertEqual(c['status'], 'FAIL', c)
                self.assertIn('identity', c['detail'])
                self.assertEqual((fake.built, fake.calls), ([], []))

    def test_no_world_rbac_fails_and_checks_nothing(self):
        shutil.rmtree(self.f.worlds)
        fake = ExecutorKubectl()
        c, r = self.check(fake)
        self.assertEqual(c['status'], 'FAIL', c)
        self.assertIn('no world RBAC', c['detail'])
        self.assertEqual(fake.calls, [])

    def test_a_missing_or_undetermined_permission_fails(self):
        first = ' '.join(self.expected()[0][1][2:])
        for fake in (ExecutorKubectl(deny={first}), ExecutorKubectl(fail={first})):
            c, r = self.check(fake)
            self.assertEqual(c['status'], 'FAIL', c)
            self.assertIn(first, c['detail'])
            self.assertEqual(r['exit_code'], doctor.EXIT_MANDATORY)
            self.assertIn('rbac_manifest', c['remedy'])

    def test_an_unbound_or_changed_executor_identity_is_never_checked(self):
        for name, mutate in (('no kubectl pin', lambda: self.write(kubectl_sha256=None)),
                             ('kubectl bytes changed', lambda: self.tc.wt(self.kubectl, '#!/bin/sh\nexit 98\n')),
                             ('kubeconfig bytes changed', lambda: (os.chmod(self.kubeconfig, 0o600),
                                                                   self.tc.wt(self.kubeconfig, 'changed\n'))),
                             ('config not operator 0600', lambda: os.chmod(self.cfg, 0o644))):
            with self.subTest(name):
                self.setUp()
                mutate()
                fake = ExecutorKubectl()
                c, r = self.check(fake)
                self.assertEqual(c['status'], 'FAIL', c)
                self.assertEqual(fake.calls, [], name)

    def test_a_kubeconfig_with_external_credential_material_is_never_used(self):
        # pinned bytes that reference material outside themselves (here an exec plugin doctor would run) fail closed
        os.chmod(self.kubeconfig, 0o600)
        self.tc.wt(self.kubeconfig, 'apiVersion: v1\nkind: Config\nusers:\n- name: u\n  user:\n    exec:\n      command: fetch\n')
        self.write()  # re-pinned: the bytes are the operator's own
        fake = ExecutorKubectl()
        c, r = self.check(fake)
        self.assertEqual(c['status'], 'FAIL', c)
        self.assertIn('external credential', c['detail'])
        self.assertEqual((fake.built, fake.calls), ([], []))

    def test_the_doctor_command_routes_the_executor_config_to_the_permission_check(self):
        # C3 Part B: `odys-factory doctor --executor-config` reaches the same read-only check diagnose() runs
        fake, real, buf = ExecutorKubectl(), doctor.diagnose, io.StringIO()
        det = {'which': which_of(), 'run': FakeHostRun(), 'host': linux_host(), 'make_kubectl': FakeKubectl(),
               'make_executor_kubectl': fake}
        with contextlib.redirect_stdout(buf), \
                mock.patch.object(doctor, 'diagnose', side_effect=lambda *a, **k: real(*a, **dict(k, **det))):
            cli.main(['doctor', '--context', 'ctx-a', '--kubectl', sys.executable, '--json', '--executor-config', self.cfg])
        c = by_id(json.loads(buf.getvalue()))['executor permissions']
        self.assertEqual(c['status'], 'PASS', c)
        self.assertEqual(fake.calls, self.expected()[0] + self.pol.must_deny(self.tc.NS))

    def test_the_doctor_command_without_an_executor_config_does_not_check_it(self):
        seen = {}

        def fake_diag(*a, **k):
            seen.update(k)
            return {'exit_code': 0, 'checks': []}
        with mock.patch.object(doctor, 'diagnose', side_effect=fake_diag), contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(cli.main(['doctor', '--context', 'c', '--json']), 0)
        self.assertIsNone(seen['executor_config'])

    def test_not_requested_is_not_checked(self):
        r = run(FakeKubectl())
        self.assertEqual(by_id(r)['executor permissions']['status'], 'NOT_CHECKED')
        self.assertFalse(by_id(r)['executor permissions']['mandatory'])


if __name__ == '__main__':
    unittest.main(verbosity=2)
