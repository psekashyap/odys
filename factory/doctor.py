"""`doctor`: read-only environment diagnostic for ODYS Factory V2 (P1).

It reuses `common.Kubectl` (the bounded runner, which allows only read-only verbs), `discovery.discover` and
`resources.host_probe`. It never writes to a cluster or to Docker: no namespace is created, no image is pulled or loaded,
nothing is built and no experiment is run. The only host commands it runs are in `_HOST_COMMANDS` (`sysctl -n`,
`docker info`, `docker image inspect`).

Every check has a status:
- PASS: the check ran and passed.
- FAIL: the check ran, or found definite evidence, and did not pass.
- UNKNOWN: the check ran but its answer could not be determined.
- NOT_CHECKED: the check was not run, because it was not requested, an input is missing, or an earlier check failed.

Missing evidence is never reported as PASS. The exit code is 0 only when every mandatory check is PASS, otherwise 3.

Capacity has three separate scopes, which are never mixed:
- HOST_OS: what this machine's OS reports.
- DOCKER_ENGINE: what `docker info` reports. On Docker Desktop this is the Linux VM, not the Mac.
- KUBERNETES_NODE_ALLOCATABLE: per-node allocatable, as reported by Kubernetes.
No resource thresholds are applied; the figures are reported for the operator and for admission.

The doctor never declares an environment safe for live fault injection. Its output is diagnostic only. Live work still needs
admission (`admission.admit`) and an adopted authorization.
"""
import hashlib
import json
import os
import platform
import re
import shutil
import subprocess
import time

from . import build_manifest, common, discovery, resources

STATUSES = ('PASS', 'FAIL', 'UNKNOWN', 'NOT_CHECKED')
EXIT_OK, EXIT_MANDATORY = 0, 3
LIVE_INJECTION_NOTICE = ('Doctor output never authorizes live fault injection. A live experiment additionally needs '
                         'admission (cli.py admit) and an adopted authorization.')
SUPPORTED_HOST_OS = ('Linux', 'Darwin')
MEMINFO = '/proc/meminfo'
IMAGE_REF_RE = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._/:@+-]{0,254}$')
HOST_CMD_TIMEOUT_S = 15

# Each Factory world is created as its own Namespace and destroyed by deleting it (worldgen emits `kind: Namespace`), so
# isolation and cleanup need these two verbs. The other discovery.CAN_I probes are advisory; admission decides per family.
MANDATORY_PERMISSIONS = ('create namespaces', 'delete namespaces')

# (regex on the kubectl message, class, actionable remedy). The first match wins.
_ERROR_CLASSES = (
    (r'context "[^"]*" does not exist|context was not found|no context exists', 'CONTEXT_NOT_FOUND',
     'The context is not in the kubeconfig. List contexts with `kubectl config get-contexts` and pass one with --context.'),
    (r'forbidden', 'FORBIDDEN',
     'The context authenticated but is not authorized for this read. Ask a cluster admin for the RBAC permission named '
     'in the message.'),
    (r'unauthorized|must be logged in|provide credentials', 'UNAUTHENTICATED',
     'The API server rejected the credentials. Refresh or re-create the credentials of this context.'),
    (r'x509|certificate', 'TLS',
     'TLS verification failed. Check that the kubeconfig cluster CA matches the API server.'),
    (r'unable to connect|connection refused|no such host|i/o timeout|timed out|no route to host|connect: ', 'UNREACHABLE',
     'The API server did not answer. Check that the cluster is running (for kind: `kind get clusters`, `docker ps`) and '
     'that the server address in the kubeconfig is reachable from this host.'),
)


def classify_error(message):
    """Return (class, remedy) for a kubectl error message."""
    m = str(message or '')
    for pattern, cls, remedy in _ERROR_CLASSES:
        if re.search(pattern, m, re.IGNORECASE):
            return cls, remedy
    return 'ERROR', 'See the kubectl message for the cause.'


def _check(cid, status, mandatory, detail, remedy=None, **data):
    assert status in STATUSES
    c = {'id': cid, 'status': status, 'mandatory': mandatory, 'detail': detail}
    if remedy:
        c['remedy'] = remedy
    if data:
        c['data'] = data
    return c


def _not_checked(cid, mandatory, why):
    return _check(cid, 'NOT_CHECKED', mandatory, why)


def resolve_kubectl(path, which=shutil.which):
    """Return the absolute path of an executable kubectl, or None."""
    if os.sep in path:
        return os.path.abspath(path) if os.path.isfile(path) and os.access(path, os.X_OK) else None
    return which(path)


# Host commands doctor may run. All are read-only. Anything else is refused.
_HOST_COMMANDS = {
    'sysctl': lambda a: len(a) == 2 and a[0] == '-n' and a[1] in ('hw.memsize',),
    'docker': lambda a: tuple(a) == ('info', '--format', '{{json .}}') or (
        len(a) == 3 and a[:2] == ['image', 'inspect'] and bool(IMAGE_REF_RE.match(a[2]))),
}


def run_host_command(argv, timeout_s=HOST_CMD_TIMEOUT_S):
    """Run one allow-listed read-only host command. Returns (rc, stdout, stderr); rc is None if it could not run."""
    name, args = os.path.basename(argv[0]), list(argv[1:])
    if name not in _HOST_COMMANDS or not _HOST_COMMANDS[name](args):
        raise ValueError('refused: %r is not an allow-listed read-only host command' % (argv,))
    try:
        p = subprocess.run(list(argv), capture_output=True, timeout=timeout_s)
    except (OSError, subprocess.TimeoutExpired) as e:
        return None, '', str(e)
    return p.returncode, p.stdout.decode(errors='replace'), p.stderr.decode(errors='replace')


class _Recording:
    """Pass-through over a Kubectl that remembers the error of every failed call. Discovery stores a failed `auth can-i`
    as False; the recorded error lets doctor report that case as UNKNOWN instead of as a denial."""

    def __init__(self, kubectl):
        self._k, self.context, self.errors = kubectl, kubectl.context, {}

    def run(self, *args):
        try:
            return self._k.run(*args)
        except common.KubectlError as e:
            self.errors[args] = str(e)
            raise

    def json(self, *args):
        return json.loads(self.run(*args))


def diagnose(context, kubectl='kubectl', prometheus=None, experiment_namespace_regex=None, images=(), workdir=None,
             make_kubectl=common.Kubectl, which=shutil.which, run=run_host_command, host=None, release_candidate=None,
             executor_config=None, make_executor_kubectl=common.Kubectl):
    """Run the read-only checks and return the doctor report (schema odys.factory.v2.doctor-report.v1).

    `host` optionally overrides the host facts sources (system, machine, cpu_count, meminfo, disk_usage); tests use it.
    `executor_config` (the operator remediation connector config) adds the mandatory `executor permissions` check."""
    checks = []
    blocked = None  # reason the later mandatory checks could not run

    exp_re, exp_err = None, None
    if experiment_namespace_regex:
        try:
            re.compile(experiment_namespace_regex)
            exp_re = experiment_namespace_regex
        except re.error as e:
            exp_err = str(e)

    path = resolve_kubectl(kubectl, which)
    if path:
        checks.append(_check('kubectl', 'PASS', True, 'kubectl executable found: %s' % path, path=path))
    else:
        checks.append(_check('kubectl', 'FAIL', True, 'kubectl executable not found or not executable: %s' % kubectl,
                             'Install kubectl (https://kubernetes.io/docs/tasks/tools/) or pass its path with --kubectl PATH.'))
        blocked = 'not checked: kubectl is not available'

    env = None
    if not blocked:
        k = _Recording(make_kubectl(context, kubectl=path))
        try:
            server = (k.json('version', '-o', 'json') or {}).get('serverVersion') or {}
        except (common.KubectlError, ValueError) as e:
            cls, remedy = classify_error(e)
            msg = str(e).strip()
            if cls == 'CONTEXT_NOT_FOUND':
                checks.append(_check('context', 'FAIL', True, msg, remedy, error_class=cls))
                blocked = 'not checked: context %r does not exist' % context
                checks.append(_not_checked('api_reachable', True, blocked))
            else:
                checks.append(_check('context', 'UNKNOWN', True,
                                     'the context could not be confirmed because the API server did not answer'))
                checks.append(_check('api_reachable', 'FAIL', True, msg, remedy, error_class=cls))
                blocked = 'not checked: the Kubernetes API is not reachable through context %r' % context
        else:
            if server.get('gitVersion'):
                checks.append(_check('context', 'PASS', True, 'context %r resolved' % context))
                checks.append(_check('api_reachable', 'PASS', True, 'API server answered: %s' % server['gitVersion'],
                                     kubernetes_version=server.get('gitVersion'), platform=server.get('platform')))
            else:
                checks.append(_check('context', 'UNKNOWN', True, 'kubectl returned no server version'))
                checks.append(_check('api_reachable', 'FAIL', True, 'kubectl version returned no serverVersion',
                                     'Check that the server address in the kubeconfig points at a Kubernetes API server.'))
                blocked = 'not checked: the Kubernetes API server version could not be read'
        if not blocked:
            try:
                env = discovery.discover(k, experiment_namespace_regex=exp_re, prometheus=prometheus)
            except Exception as e:  # noqa: BLE001 - reported as UNKNOWN, never raised
                checks.append(_check('discovery', 'UNKNOWN', False, 'discovery failed: %s' % str(e)[:300]))
                blocked = 'not checked: discovery did not complete'

    if env is None:
        checks.append(_not_checked('nodes', True, blocked))
        for perm in MANDATORY_PERMISSIONS:
            checks.append(_not_checked('permission: ' + perm, True, blocked))
    else:
        checks.extend(_env_checks(env, k, prometheus))

    if not prometheus:
        checks.append(_not_checked('prometheus', False, 'not checked: no --prometheus URL given'))
    elif env is None:
        checks.append(_not_checked('prometheus', False, blocked))

    checks.append(_experiment_namespace_check(env, experiment_namespace_regex, exp_err, blocked))
    checks.append(executor_permission_check(executor_config, make_executor_kubectl))

    host_facts, host_checks = _host_checks(workdir or os.getcwd(), which, run, host or {})
    host_arch = build_manifest.host_goarch(host_facts.get('arch') or '')
    host_checks.append(_release_platform_check(release_candidate, host_facts.get('os'), host_arch))
    checks.extend(host_checks)
    docker_path = which('docker')
    engine, engine_check = _docker_engine_check(docker_path, run)
    checks.append(engine_check)
    checks.extend(_image_checks(images, docker_path, engine_check['status'], run, host_arch))

    mandatory_ok = all(c['status'] == 'PASS' for c in checks if c['mandatory'])
    report = {
        'schema': common.schema('doctor-report'),
        'generated_at': common.utcnow(),
        'context': context,
        'kubectl': path or kubectl,
        'overall': 'MANDATORY_CHECKS_PASS' if mandatory_ok else 'MANDATORY_CHECKS_NOT_PASSED',
        'exit_code': EXIT_OK if mandatory_ok else EXIT_MANDATORY,
        'counts': {s: sum(1 for c in checks if c['status'] == s) for s in STATUSES},
        'live_injection_readiness': 'NOT_ASSESSED',
        'notice': LIVE_INJECTION_NOTICE,
        'cluster': (env or {}).get('cluster'),
        'host': host_facts,
        'docker_engine': engine,
        'nodes': [dict({k2: n[k2] for k2 in ('name', 'ready', 'pressure', 'unschedulable', 'allocatable')},
                       scope='KUBERNETES_NODE_ALLOCATABLE')
                  for n in (env or {}).get('nodes') or []],
        'checks': checks,
    }
    return report


def _env_checks(env, k, prometheus):
    call_errors = k.errors
    out = []
    errs = env.get('discovery_errors') or {}

    nodes = env.get('nodes') or []
    if 'nodes' in errs:
        cls, remedy = classify_error(errs['nodes'])
        out.append(_check('nodes', 'FAIL' if cls == 'FORBIDDEN' else 'UNKNOWN', True,
                          'nodes could not be read: %s' % errs['nodes'],
                          remedy if cls == 'FORBIDDEN' else remedy + ' (the node list is needed to size worlds)',
                          error_class=cls))
    else:
        usable = [n['name'] for n in nodes if n['ready'] and not n['unschedulable']]
        if usable:
            out.append(_check('nodes', 'PASS', True, '%d of %d nodes Ready and schedulable' % (len(usable), len(nodes)),
                              usable=usable))
        else:
            out.append(_check('nodes', 'FAIL', True, 'no Ready, schedulable node (%d nodes found)' % len(nodes),
                              'Check node status with `kubectl get nodes` and `kubectl describe node <name>`.'))
        pressured = ['%s:%s' % (n['name'], ','.join(n['pressure'])) for n in nodes if n['pressure']]
        if pressured:
            out.append(_check('node_pressure', 'FAIL', False, 'nodes under pressure: %s' % ' '.join(pressured),
                              'Free memory, disk or PIDs on these nodes before sizing worlds on them.'))
        elif nodes:
            out.append(_check('node_pressure', 'PASS', False, 'no node reports Memory/Disk/PID pressure'))

    other = sorted(k2 for k2 in errs if k2 != 'nodes')
    if other:
        out.append(_check('discovery_reads', 'UNKNOWN', False,
                          'some reads failed, so their part of the environment is unknown: %s' % ', '.join(other),
                          'See each message. FORBIDDEN means the context lacks get/list on that resource.',
                          errors={k2: {'class': classify_error(errs[k2])[0], 'message': errs[k2]} for k2 in other}))
    else:
        out.append(_check('discovery_reads', 'PASS', False, 'all %d discovery reads succeeded' % len(discovery.KINDS)))

    rbac = env.get('rbac') or {}
    for verb, res in discovery.CAN_I:
        key = '%s %s' % (verb, res)
        mandatory = key in MANDATORY_PERMISSIONS
        err = call_errors.get(('auth', 'can-i', verb, res, '--all-namespaces'))
        if err is not None:
            cls, remedy = classify_error(err)
            out.append(_check('permission: ' + key, 'UNKNOWN', mandatory,
                              'the permission could not be determined: %s' % err, remedy, error_class=cls))
        elif rbac.get(key) is True:
            out.append(_check('permission: ' + key, 'PASS', mandatory, 'allowed (all namespaces)'))
        elif key in rbac:
            why = ('each Factory world is an isolated namespace that must be created and destroyed' if mandatory
                   else 'some fault families or evidence steps may need it; admission decides per family')
            out.append(_check('permission: ' + key, 'FAIL', mandatory, 'denied: `kubectl auth can-i %s %s` = no; %s'
                              % (verb, res, why),
                              'Grant `%s` on `%s` to the identity of this context (ClusterRole + binding), or use a '
                              'context that has it.' % (verb, res)))
        else:
            out.append(_not_checked('permission: ' + key, mandatory, 'not checked: discovery returned no answer'))

    obs = env.get('observability') or {}
    if 'api_resources' in errs:
        out.append(_check('metrics_api', 'UNKNOWN', False, 'api-resources could not be listed'))
    elif obs.get('metrics_api'):
        out.append(_check('metrics_api', 'PASS', False, 'metrics.k8s.io is served'))
    else:
        out.append(_check('metrics_api', 'FAIL', False, 'metrics.k8s.io is not served; measured usage is unavailable',
                          'Install metrics-server if measured namespace usage is wanted.'))

    if prometheus:
        if obs.get('ready'):
            series = obs.get('series') or {}
            missing = sorted(s for s, v in series.items() if v is None)
            out.append(_check('prometheus', 'PASS', False, 'Prometheus ready at %s' % prometheus,
                              series=series, unanswered_series=missing))
        else:
            out.append(_check('prometheus', 'FAIL', False, 'Prometheus not ready at %s: %s'
                              % (prometheus, obs.get('error', 'readiness endpoint did not return 200')),
                              'Check the URL (for an in-cluster Prometheus, a `kubectl port-forward` to it) and retry.'))
    return out


def _can_i_answer(k, argv):
    """'yes' | 'no' | an error class for one `kubectl auth can-i` (kubectl answers no with exit 1 and `no` on stdout, so only an
    exit 1 with nothing but `no` or warnings is a no; anything else is not an answer)."""
    try:
        return 'yes' if k.run(*argv).strip() == 'yes' else 'no'
    except common.KubectlError as e:
        m = re.search(r'rc 1:(.*)$', str(e), re.S)
        if m and all(ln.strip() in ('', 'no') or ln.strip().startswith('Warning:') for ln in m.group(1).splitlines()):
            return 'no'
        return classify_error(e)[0] or 'UNKNOWN'


def executor_permission_check(config_path, make_kubectl=common.Kubectl, clock=None):
    """The remediation executor's own identity, asked AS that identity (read-only `auth can-i` with the pinned kubectl,
    kubeconfig and context of the connector config), holds every permission the remediation policy generates for each world it
    has RBAC for (policy.can_i of every world record in worlds_dir) and is denied every privilege it must not have
    (policy.must_deny: cluster-admin, secrets, exec into other pods, deletion, RBAC escalation, system namespaces). The
    kubeconfig must be the executor's bounded service-account token, unexpired (no client certificate: never the admin's)."""
    cid = 'executor permissions'
    if not config_path:
        return _not_checked(cid, False, 'not checked: no remediation connector config given (executor_config)')
    from .connector import engine as eng, executor as ex, policy as pol  # the connector's own loaders: one permission set
    remedy = ('Generate and apply the world\'s least-privilege RBAC (`odys local rbac --namespace arena-<world>`: '
              'connector.policy.rbac_manifest of the remediation policy), then run doctor again.')
    cfg, p, _ = eng.load_config_bound(config_path)
    p = list(p) or eng.executor_binding_problems((cfg or {}).get('executor'))
    exe = (cfg or {}).get('executor') or {}
    if not p:
        p = ['executor.%s bytes are not the pinned bytes' % k for k in ('kubectl', 'kubeconfig')
             if common.sha256_file(exe[k]) != exe[k + '_sha256']] if all(os.path.isfile(exe[k]) for k in ('kubectl', 'kubeconfig')) \
            else ['executor kubectl or kubeconfig is missing']
    if not p:
        with open(exe['kubeconfig'], 'rb') as f:
            p = ['executor.kubeconfig: %s' % x for x in ex.kubeconfig_identity_problems(f.read(), (clock or time.time)())]
    doc, pp = None, []
    if not p:
        try:
            doc = pol.load(cfg.get('policy_path'))
        except pol.PolicyRefused as e:
            pp = [str(e)]
    worlds = pol.world_records(cfg.get('worlds_dir')) if doc else []
    if doc and not worlds:
        pp = ['no world RBAC has been generated (no world record in %s)' % cfg.get('worlds_dir')]
    if p or pp:
        return _check(cid, 'FAIL', True, 'the executor identity was not checked: %s' % ', '.join(p or pp)[:400],
                      'Fix the connector config (the pinned executor kubectl, its own service-account kubeconfig from `odys '
                      'local up`, its context, a usable remediation policy) and generate the world RBAC, then run doctor again.')
    k = make_kubectl(exe['context'], kubectl=exe['kubectl'], kubeconfig=exe['kubeconfig'])
    missing, extra, manifests, asked = [], [], [], 0
    for w in worlds:
        pod = (w.get('postgres') or {}).get('pod')
        wdoc = pol.world_policy(doc, pod)
        manifests.append(pol.rbac_manifest(wdoc, w['namespace'], pod))
        for expect, argvs in (('yes', pol.can_i(wdoc, w['namespace'], pod)), ('no', pol.must_deny(w['namespace']))):
            for argv in argvs:
                asked += 1
                got = _can_i_answer(k, argv)
                if got != expect:
                    (missing if expect == 'yes' else extra).append('%s (%s)' % (' '.join(argv[2:]), got))
    sha = hashlib.sha256(''.join(manifests).encode()).hexdigest()
    names = ', '.join(w['namespace'] for w in worlds)
    if missing or extra:
        return _check(cid, 'FAIL', True, 'the executor identity (context %r) %s' % (exe['context'], '; '.join(
            ([('lacks or could not confirm %d of the generated permissions of %s: %s' % (len(missing), names, '; '.join(missing)))]
             if missing else []) + ([('holds or could not be shown to lack %d privileges it must not have: %s'
                                      % (len(extra), '; '.join(extra)))] if extra else [])))[:1500],
                      remedy if missing and not extra else 'The executor identity has more than the world RBAC grants (or its '
                      'answer could not be read): remove every other binding of %s, never run the executor as an admin '
                      'kubeconfig, then run doctor again.' % pol.EXECUTOR_SUBJECT, executor_rbac_sha256=sha)
    return _check(cid, 'PASS', True, 'the executor identity (context %r) holds every generated permission of %s and is denied '
                  'each of the privileges it must not have (%d questions asked as that identity)' % (exe['context'], names, asked),
                  executor_rbac_sha256=sha)


def _experiment_namespace_check(env, pattern, pattern_error, blocked):
    cid = 'experiment_namespaces'
    if not pattern:
        return _not_checked(cid, False, 'not checked: pass --experiment-namespace-regex PATTERN to detect active '
                                        'experiment namespaces (no historical default is assumed)')
    if pattern_error:
        return _check(cid, 'FAIL', False, 'invalid --experiment-namespace-regex %r: %s' % (pattern, pattern_error),
                      'Pass a valid Python regular expression.')
    if env is None:
        return _not_checked(cid, False, blocked)
    errs = env.get('discovery_errors') or {}
    if 'namespaces' in errs:
        cls, remedy = classify_error(errs['namespaces'])
        return _check(cid, 'UNKNOWN', False, 'namespaces could not be listed, so active experiments are unknown: %s'
                      % errs['namespaces'], remedy, error_class=cls, pattern=pattern)
    phases = {n['name']: n.get('phase') for n in env.get('namespaces') or []}
    active = [{'name': n, 'phase': phases.get(n)} for n in env.get('experiment_namespaces_active') or []]
    if active:
        return _check(cid, 'FAIL', False, '%d namespace(s) match %r: %s' % (
            len(active), pattern, ', '.join('%s(%s)' % (a['name'], a['phase']) for a in active)),
            'An experiment may be running or was not cleaned up. Confirm no other writer is active before any run; '
            'admission makes the execution decision.', pattern=pattern, matches=active)
    return _check(cid, 'PASS', False, 'no namespace matches %r. This covers only this pattern; it does not prove that no '
                  'experiment exists under another naming scheme.' % pattern, pattern=pattern, matches=[],
                  proves_no_experiment=False)


def _host_checks(workdir, which, run, src):
    """Host OS facts (scope HOST_OS) and their checks. No thresholds: figures are reported, not judged."""
    system = (src.get('system') or platform.system)()
    machine = (src.get('machine') or platform.machine)()
    cpus = (src.get('cpu_count') or os.cpu_count)()
    meminfo = src.get('meminfo', MEMINFO)
    disk_usage = src.get('disk_usage') or shutil.disk_usage
    out = []
    facts = {'scope': 'HOST_OS', 'os': system, 'arch': machine, 'logical_cpus': cpus,
             'mem_total_bytes': None, 'mem_available_bytes': None, 'workdir': workdir, 'disk': None,
             'note': 'Figures reported by this machine\'s OS. With Docker Desktop (macOS) the containers and kind nodes '
                     'run in a VM whose limits are DOCKER_ENGINE and KUBERNETES_NODE_ALLOCATABLE, not these.'}

    if system in SUPPORTED_HOST_OS:
        out.append(_check('host_os', 'PASS', False, '%s %s' % (system, machine), os=system, arch=machine))
    else:
        out.append(_check('host_os', 'FAIL', False, 'unsupported host OS %r (%s); supported: Linux, macOS' % (system, machine),
                          'Run the Factory from a Linux or macOS host.', os=system, arch=machine))
    out.append(_check('host_cpu', 'PASS', False, '%d logical CPUs (HOST_OS)' % cpus, logical_cpus=cpus) if cpus else
               _check('host_cpu', 'UNKNOWN', False, 'logical CPU count not reported by the OS'))

    total, total_src, avail, avail_why = None, None, None, None
    if system == 'Linux':
        try:
            for line in open(meminfo):
                key, v = line.split(':', 1)
                if key == 'MemTotal':
                    total, total_src = int(v.split()[0]) * 1024, meminfo + ' MemTotal'
                    break
        except (OSError, ValueError):
            pass
        avail = resources.host_probe(meminfo).get('mem_available_bytes')
        avail_why = '%s has no MemAvailable' % meminfo
    elif system == 'Darwin':
        sysctl = which('sysctl') or ('/usr/sbin/sysctl' if os.path.exists('/usr/sbin/sysctl') else None)
        if sysctl:
            rc, so, _ = run([sysctl, '-n', 'hw.memsize'])
            if rc == 0 and so.strip().isdigit():
                total, total_src = int(so.strip()), 'sysctl hw.memsize'
        avail_why = ('macOS exposes no single available-memory figure; deriving one from vm_stat would be an '
                     'estimate, so none is reported')
    else:
        avail_why = 'no memory source for this OS'
    facts['mem_total_bytes'], facts['mem_available_bytes'] = total, avail
    out.append(_check('host_memory_total', 'PASS', False, '%.1f GiB total (HOST_OS, %s)' % (total / (1 << 30), total_src),
                      bytes=total, source=total_src) if total else
               _check('host_memory_total', 'UNKNOWN', False, 'total memory could not be read'))
    out.append(_check('host_memory_available', 'PASS', False, '%.1f GiB available (HOST_OS, %s MemAvailable)'
                      % (avail / (1 << 30), meminfo), bytes=avail, source=meminfo + ' MemAvailable') if avail else
               _check('host_memory_available', 'UNKNOWN', False, 'available memory not measured: %s' % avail_why))

    try:
        du = disk_usage(workdir)
        facts['disk'] = {'path': workdir, 'total_bytes': du.total, 'free_bytes': du.free}
        out.append(_check('host_disk', 'PASS', False, '%.1f GiB free of %.1f GiB on the filesystem of %s' % (
            du.free / (1 << 30), du.total / (1 << 30), workdir), path=workdir, total_bytes=du.total, free_bytes=du.free))
    except OSError as e:
        out.append(_check('host_disk', 'UNKNOWN', False, 'disk space of %s could not be read: %s' % (workdir, e),
                          'Pass an existing directory with --workdir PATH.'))

    # The guard (guard_v4) and the startup barrier read /proc: they execute only on Linux. macOS can manage, not execute.
    proc_ok = (src.get('proc_ok') or (lambda: os.path.isfile('/proc/self/stat') and os.path.isfile('/proc/self/cmdline')))()
    if system == 'Linux' and proc_ok:
        out.append(_check('execution_host', 'PASS', False, 'Linux with /proc: can execute the guard and the startup barrier'))
    elif system == 'Darwin':
        out.append(_check('execution_host', 'FAIL', False, 'macOS can manage the Factory but cannot execute the Linux-only guard '
                          'and startup barrier (/proc)', 'Run the Factory, its kubectl context and this doctor inside a Linux '
                          'VM on this Mac (with the cluster reachable from it), sized for the chosen profile.'))
    else:
        out.append(_check('execution_host', 'FAIL', False, '%s%s: the guard and startup barrier need Linux /proc' % (
            system, '' if proc_ok else ' without /proc'), 'Use a Linux host or VM.'))
    for tool, why in (('docker', 'needed to run a local kind cluster'), ('kind', 'needed to create local kind clusters')):
        p = which(tool)
        out.append(_check('tool: ' + tool, 'PASS', False, 'found on PATH: %s (installed; this does not show it is running)'
                          % p, path=p) if p else
                   _check('tool: ' + tool, 'FAIL', False, '%s not found on PATH; %s' % (tool, why),
                          'Install %s if this host will run a local kind cluster; a remote cluster does not need it.' % tool))
    return facts, out


def _docker_engine_check(docker, run):
    cid = 'docker_engine'
    if not docker:
        return None, _not_checked(cid, False, 'not checked: docker is not on PATH')
    rc, so, se = run([docker, 'info', '--format', '{{json .}}'])
    if rc is None:
        return None, _check(cid, 'UNKNOWN', False, 'docker info could not run: %s' % se.strip()[:300])
    info = None
    try:
        info = json.loads(so) if so.strip() else None
    except ValueError:
        pass
    server_errors = (info or {}).get('ServerErrors')
    if rc != 0 or server_errors or not (info or {}).get('ServerVersion'):
        return None, _check(cid, 'FAIL', False, 'Docker engine not reachable: %s' % (
            '; '.join(server_errors) if server_errors else se.strip()[:300] or 'no server information'),
            'Start Docker (Docker Desktop on macOS, the docker service on Linux) and check `docker info`.')
    engine = {'scope': 'DOCKER_ENGINE', 'server_version': info.get('ServerVersion'), 'os': info.get('OperatingSystem'),
              'os_type': info.get('OSType'), 'arch': info.get('Architecture'), 'ncpu': info.get('NCPU'),
              'mem_total_bytes': info.get('MemTotal')}
    mem = engine['mem_total_bytes']
    return engine, _check(cid, 'PASS', False, 'Docker %s on %s: %s CPUs, %s GiB (DOCKER_ENGINE)' % (
        engine['server_version'], engine['os'], engine['ncpu'], '%.1f' % (mem / (1 << 30)) if mem else 'UNKNOWN'), **engine)


def _release_platform_check(candidate_path, system, host_arch):
    cid = 'release_platform'
    if not candidate_path:
        return _not_checked(cid, False, 'not checked: pass --release-candidate BUILD-MANIFEST.json (`odys setup`) to compare the build platform')
    try:
        tc = common.read_json(candidate_path).get('toolchain') or {}
    except (OSError, ValueError) as e:
        return _check(cid, 'UNKNOWN', False, 'build manifest unreadable: %s' % e)
    rel = '%s/%s' % (tc.get('goos'), tc.get('goarch'))
    if tc.get('goos') == 'linux' and tc.get('goarch') == host_arch and system == 'Linux':
        return _check(cid, 'PASS', False, 'release %s matches this host' % rel, release=rel)
    return _check(cid, 'FAIL', False, 'release %s cannot execute on %s/%s' % (rel, system, host_arch),
                  'Run on a Linux %s host or VM, or run `odys setup` on this linux/%s host.' % (tc.get('goarch'), host_arch),
                  release=rel)


def _image_checks(images, docker, engine_status, run, host_arch=None):
    if not images:
        return [_not_checked('images', False, 'not checked: pass --image REF (repeatable) to inspect images')]
    out = []
    for ref in images:
        cid = 'image: ' + ref
        scope = {'evidence_scope': 'LOCAL_CACHE_ONLY', 'kubernetes_availability': 'UNKNOWN'}
        if not IMAGE_REF_RE.match(ref):
            out.append(_check(cid, 'FAIL', False, 'invalid image reference', 'Pass a reference such as repo/name:tag or '
                              'repo/name@sha256:<digest>.', **scope))
        elif not docker:
            out.append(_not_checked(cid, False, 'not checked: docker is not on PATH (LOCAL_CACHE_ONLY inspection needs it)'))
        elif engine_status != 'PASS':
            out.append(_not_checked(cid, False, 'not checked: the Docker engine is not reachable'))
        else:
            rc, so, se = run([docker, 'image', 'inspect', ref])
            if rc == 0:
                try:
                    img = (json.loads(so) or [{}])[0]
                except (ValueError, IndexError):
                    img = None
                if img is None:
                    out.append(_check(cid, 'UNKNOWN', False, 'docker image inspect returned unreadable output', **scope))
                    continue
                img_arch = build_manifest.GOARCH.get(str(img.get('Architecture')).lower(), img.get('Architecture'))
                if host_arch and (img.get('Os') != 'linux' or img_arch != host_arch):
                    out.append(_check(cid, 'FAIL', False, 'image is %s/%s; this host runs linux/%s (LOCAL_CACHE_ONLY)' % (
                        img.get('Os'), img.get('Architecture'), host_arch), 'Use the image built for this architecture.', **scope))
                    continue
                out.append(_check(cid, 'PASS', False, 'present in the local Docker cache (%s/%s). LOCAL_CACHE_ONLY: this '
                                  'does not show that a Kubernetes node has or can pull it.' % (
                                      img.get('Os'), img.get('Architecture')),
                                  'For kind, the image must be loaded into the nodes or served by a registry they reach.',
                                  id=img.get('Id'), repo_digests=img.get('RepoDigests') or [], os=img.get('Os'),
                                  arch=img.get('Architecture'), **scope))
            elif rc is not None and re.search(r'no such (image|object)', se, re.IGNORECASE):
                out.append(_check(cid, 'FAIL', False, 'not in the local Docker cache. LOCAL_CACHE_ONLY: Kubernetes may '
                                  'still pull it from a registry; that is not checked.',
                                  'Pull or build it locally if a local kind cluster needs it.', **scope))
            else:
                out.append(_check(cid, 'UNKNOWN', False, 'docker image inspect failed: %s' % se.strip()[:300], **scope))
    return out


def _gib(v):
    return '%.1fGi' % (v / (1 << 30)) if v else 'UNKNOWN'


def render(report):
    """Concise human-readable text."""
    lines = ['ODYS Factory V2 doctor  context=%s  kubectl=%s' % (report['context'], report['kubectl'])]
    h = report.get('host') or {}
    if h:
        d = h.get('disk') or {}
        lines.append('host (HOST_OS): %s %s cpus=%s mem_total=%s mem_available=%s disk_free=%s at %s' % (
            h.get('os'), h.get('arch'), h.get('logical_cpus'), _gib(h.get('mem_total_bytes')),
            _gib(h.get('mem_available_bytes')), _gib(d.get('free_bytes')), h.get('workdir')))
    e = report.get('docker_engine') or {}
    if e:
        lines.append('docker (DOCKER_ENGINE): %s %s cpus=%s mem=%s' % (e.get('os'), e.get('arch'), e.get('ncpu'),
                                                                        _gib(e.get('mem_total_bytes'))))
    cl = report.get('cluster') or {}
    if cl:
        lines.append('cluster: kubernetes %s, %s/%s nodes ready, uid %s' % (
            cl.get('kubernetes_version'), cl.get('ready_nodes'), cl.get('node_count'), cl.get('uid') or 'UNKNOWN'))
    for n in report.get('nodes') or []:
        a = n['allocatable'] or {}
        lines.append('  node (KUBERNETES_NODE_ALLOCATABLE) %s ready=%s cpu=%s mem=%s pods=%s%s%s' % (
            n['name'], n['ready'], a.get('cpu'), _gib(a.get('memory')), a.get('pods'),
            ' UNSCHEDULABLE' if n['unschedulable'] else '', (' pressure=' + ','.join(n['pressure'])) if n['pressure'] else ''))
    for c in report['checks']:
        lines.append('%-11s %s %s: %s' % (c['status'], 'M' if c['mandatory'] else ' ', c['id'], ' '.join(c['detail'].split())))
        if c.get('remedy') and c['status'] != 'PASS':
            lines.append('            fix: %s' % c['remedy'])
    lines.append('result: %s (exit %d)  counts: %s' % (
        report['overall'], report['exit_code'], ' '.join('%s=%d' % (s, report['counts'][s]) for s in STATUSES)))
    lines.append('M = mandatory. ' + report['notice'])
    return '\n'.join(lines)
