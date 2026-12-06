"""Kubernetes environment discovery (read-only).

`discover(kubectl)` reads the cluster through the Kubernetes API (via the bounded read-only `common.Kubectl`) and returns an
EnvironmentRecord (schema odys.factory.v2.environment.v1). `build_environment(raw)` is the pure part: it turns raw API documents
into the record, so it is testable from fixtures and reusable with any adapter that returns the same API objects.

Nothing here assumes a topology: node count, namespaces, workload names, controllers and observability are all discovered.
Dependency identity is NOT inferred from object names; `dependency_evidence` lists only edges proven by data supplied by the caller
(e.g. traces or a declared world profile), and is empty otherwise.
"""
from . import common

KINDS = {
    'nodes': ('get', 'nodes', '-o', 'json'),
    'namespaces': ('get', 'namespaces', '-o', 'json'),
    'deployments': ('get', 'deployments', '-A', '-o', 'json'),
    'statefulsets': ('get', 'statefulsets', '-A', '-o', 'json'),
    'daemonsets': ('get', 'daemonsets', '-A', '-o', 'json'),
    'pods': ('get', 'pods', '-A', '-o', 'json'),
    'services': ('get', 'services', '-A', '-o', 'json'),
    'endpoints': ('get', 'endpoints', '-A', '-o', 'json'),
    'ingresses': ('get', 'ingresses', '-A', '-o', 'json'),
    'hpas': ('get', 'horizontalpodautoscalers', '-A', '-o', 'json'),
    'storageclasses': ('get', 'storageclasses', '-o', 'json'),
    'pvs': ('get', 'persistentvolumes', '-o', 'json'),
    'pvcs': ('get', 'persistentvolumeclaims', '-A', '-o', 'json'),
    'networkpolicies': ('get', 'networkpolicies', '-A', '-o', 'json'),
    'crds': ('get', 'customresourcedefinitions', '-o', 'json'),
}

# Image / name hints are used ONLY to label a workload's likely *technology* (so admission can ask for the right adapter);
# they never establish a dependency edge and are reported as `hint` not `evidence`.
TECH_HINTS = {
    'kafka': 'queue.kafka', 'redpanda': 'queue.kafka', 'rabbitmq': 'queue.amqp', 'nats': 'queue.nats',
    'redis': 'cache.redis', 'memcached': 'cache.memcached', 'postgres': 'db.postgres', 'mysql': 'db.mysql',
    'mariadb': 'db.mysql', 'mongo': 'db.mongo', 'minio': 'objectstore.s3', 'cassandra': 'db.cassandra',
    'prometheus': 'obs.metrics', 'loki': 'obs.logs', 'tempo': 'obs.traces', 'jaeger': 'obs.traces',
    'otel': 'obs.collector', 'grafana': 'obs.ui',
}
# Controllers that may remediate on their own (remediation ownership must be known before a Factory remediates).
CONTROLLER_HINTS = {
    'argocd': 'gitops.argocd', 'argo-rollouts': 'rollout.argo', 'flux': 'gitops.flux', 'keda': 'autoscale.keda',
    'chaos-mesh': 'chaos.chaosmesh', 'litmus': 'chaos.litmus', 'kyverno': 'policy.kyverno', 'gatekeeper': 'policy.gatekeeper',
    'istio': 'mesh.istio', 'linkerd': 'mesh.linkerd', 'cert-manager': 'certs.certmanager',
}
CAN_I = [('create', 'pods'), ('delete', 'pods'), ('patch', 'deployments'), ('create', 'namespaces'),
         ('delete', 'namespaces'), ('create', 'networkpolicies'), ('get', 'pods/log'), ('create', 'pods/exec'),
         ('patch', 'deployments/scale'), ('list', 'events')]


def _items(doc):
    return (doc or {}).get('items') or []


def _hint(text, table):
    t = (text or '').lower()
    return sorted({v for k, v in table.items() if k in t})


def _container_limits(pod_spec):
    out = []
    for c in (pod_spec or {}).get('containers') or []:
        r = c.get('resources') or {}
        out.append({'name': c.get('name'), 'image': c.get('image'),
                    'requests': {k: common.parse_quantity(v) for k, v in (r.get('requests') or {}).items()},
                    'limits': {k: common.parse_quantity(v) for k, v in (r.get('limits') or {}).items()}})
    return out


def serves_metrics_api(api_resources):
    """True when the API serves the metrics.k8s.io group. `kubectl api-resources -o name` lists group resources as
    `<resource>.<group>` (e.g. `nodes.metrics.k8s.io`); a resource name has no dot, so the group is everything after the
    first dot and must be exactly metrics.k8s.io (custom.metrics.k8s.io / external.metrics.k8s.io are other APIs).
    A bare group or `group/version` form is accepted too."""
    return any(r == 'metrics.k8s.io' or r.startswith('metrics.k8s.io/') or r.partition('.')[2] == 'metrics.k8s.io'
               for r in api_resources or [])


def build_environment(raw, context, system_namespaces=None, experiment_namespace_regex=None, extra=None):
    """Pure: raw = {kind: api-doc} (+ 'version', 'can_i', 'api_resources', 'metrics'). Returns the EnvironmentRecord."""
    import re
    sysns = set(system_namespaces or ('kube-system', 'kube-public', 'kube-node-lease', 'local-path-storage'))
    exp_re = re.compile(experiment_namespace_regex) if experiment_namespace_regex else None
    errors = dict(raw.get('_errors') or {})

    nodes = []
    for n in _items(raw.get('nodes')):
        st = n.get('status') or {}
        conds = {c.get('type'): c.get('status') for c in st.get('conditions') or []}
        alloc = st.get('allocatable') or {}
        nodes.append({'name': n['metadata']['name'],
                      'ready': conds.get('Ready') == 'True',
                      'pressure': sorted(k for k in ('MemoryPressure', 'DiskPressure', 'PIDPressure') if conds.get(k) == 'True'),
                      'unschedulable': bool((n.get('spec') or {}).get('unschedulable')),
                      'taints': [t.get('key') + ':' + t.get('effect', '') for t in (n.get('spec') or {}).get('taints') or []],
                      'allocatable': {'cpu': common.parse_quantity(alloc.get('cpu')),
                                      'memory': common.parse_quantity(alloc.get('memory')),
                                      'pods': common.parse_quantity(alloc.get('pods')),
                                      'ephemeral_storage': common.parse_quantity(alloc.get('ephemeral-storage'))},
                      'kubelet': ((st.get('nodeInfo') or {}).get('kubeletVersion')),
                      'runtime': ((st.get('nodeInfo') or {}).get('containerRuntimeVersion'))})

    pods = []
    for p in _items(raw.get('pods')):
        st = p.get('status') or {}
        pods.append({'namespace': p['metadata'].get('namespace'), 'name': p['metadata']['name'],
                     'node': (p.get('spec') or {}).get('nodeName'), 'phase': st.get('phase'),
                     'owner': [(o.get('kind'), o.get('name')) for o in p['metadata'].get('ownerReferences') or []],
                     'restarts': sum((c.get('restartCount') or 0) for c in st.get('containerStatuses') or []),
                     'ready': all(c.get('ready') for c in st.get('containerStatuses') or []) if st.get('containerStatuses') else False,
                     'containers': _container_limits(p.get('spec'))})

    workloads = []
    for kind in ('deployments', 'statefulsets', 'daemonsets'):
        for w in _items(raw.get(kind)):
            spec = w.get('spec') or {}
            tmpl = ((spec.get('template') or {}).get('spec')) or {}
            images = [c.get('image') for c in tmpl.get('containers') or []]
            st = w.get('status') or {}
            workloads.append({'kind': kind[:-1], 'namespace': w['metadata'].get('namespace'), 'name': w['metadata']['name'],
                              'replicas': spec.get('replicas'), 'ready_replicas': st.get('readyReplicas') or st.get('numberReady'),
                              'selector': (spec.get('selector') or {}).get('matchLabels') or {},
                              'images': images, 'strategy': (spec.get('strategy') or spec.get('updateStrategy') or {}).get('type'),
                              'containers': _container_limits(tmpl),
                              'technology_hint': _hint(' '.join(images) + ' ' + w['metadata']['name'], TECH_HINTS),
                              'controller_hint': _hint(' '.join(images) + ' ' + w['metadata']['name'], CONTROLLER_HINTS)})

    endpoints = {}
    for e in _items(raw.get('endpoints')):
        key = '%s/%s' % (e['metadata'].get('namespace'), e['metadata']['name'])
        endpoints[key] = sum(len(s.get('addresses') or []) for s in e.get('subsets') or [])
    services = []
    for s in _items(raw.get('services')):
        ns, name = s['metadata'].get('namespace'), s['metadata']['name']
        spec = s.get('spec') or {}
        services.append({'namespace': ns, 'name': name, 'type': spec.get('type'),
                         'selector': spec.get('selector') or {}, 'ports': [p.get('port') for p in spec.get('ports') or []],
                         'ready_endpoints': endpoints.get('%s/%s' % (ns, name), 0)})

    namespaces = []
    for n in _items(raw.get('namespaces')):
        name = n['metadata']['name']
        role = 'system' if name in sysns else ('experiment' if exp_re and exp_re.search(name) else 'application')
        namespaces.append({'name': name, 'phase': (n.get('status') or {}).get('phase'), 'role': role,
                           'labels': n['metadata'].get('labels') or {}})

    crds = sorted(c['metadata']['name'] for c in _items(raw.get('crds')))
    controllers = sorted({h for w in workloads for h in w['controller_hint']} |
                         {CONTROLLER_HINTS[k] for k in CONTROLLER_HINTS for c in crds if k.replace('-', '') in c.replace('-', '')})
    technologies = sorted({h for w in workloads for h in w['technology_hint']})

    obs = dict(raw.get('metrics') or {})
    obs.setdefault('metrics_api', serves_metrics_api(raw.get('api_resources')))
    obs['in_cluster_hints'] = sorted(t for t in technologies if t.startswith('obs.'))

    version = raw.get('version') or {}
    server = version.get('serverVersion') or {}
    record = {
        'schema': common.schema('environment'),
        'discovered_at': (extra or {}).get('discovered_at') or common.utcnow(),
        'context': context,
        'cluster': {'uid': (extra or {}).get('cluster_uid'),
                    'kubernetes_version': server.get('gitVersion'),
                    'platform': server.get('platform'),
                    'node_count': len(nodes), 'ready_nodes': sum(1 for n in nodes if n['ready'])},
        'nodes': nodes,
        'namespaces': namespaces,
        'workloads': workloads,
        'pods': pods,
        'services': services,
        'ingresses': [{'namespace': i['metadata'].get('namespace'), 'name': i['metadata']['name'],
                       'class': (i.get('spec') or {}).get('ingressClassName')} for i in _items(raw.get('ingresses'))],
        'autoscalers': [{'namespace': h['metadata'].get('namespace'), 'name': h['metadata']['name'],
                         'target': ((h.get('spec') or {}).get('scaleTargetRef') or {}).get('name'),
                         'min': (h.get('spec') or {}).get('minReplicas'), 'max': (h.get('spec') or {}).get('maxReplicas')}
                        for h in _items(raw.get('hpas'))],
        'storage': {'classes': [{'name': s['metadata']['name'], 'provisioner': s.get('provisioner'),
                                 'default': (s['metadata'].get('annotations') or {}).get(
                                     'storageclass.kubernetes.io/is-default-class') == 'true'}
                                for s in _items(raw.get('storageclasses'))],
                    'pv_count': len(_items(raw.get('pvs'))), 'pvc_count': len(_items(raw.get('pvcs')))},
        'network_policies': [{'namespace': n['metadata'].get('namespace'), 'name': n['metadata']['name']}
                             for n in _items(raw.get('networkpolicies'))],
        'crds': crds,
        'controllers': controllers,
        'technologies': technologies,
        'observability': obs,
        'rbac': raw.get('can_i') or {},
        'experiment_namespaces_active': sorted(n['name'] for n in namespaces if n['role'] == 'experiment'),
        'dependency_evidence': list((extra or {}).get('dependency_evidence') or []),
        'discovery_errors': errors,
    }
    return common.stamp(record)


def discover(kubectl, system_namespaces=None, experiment_namespace_regex=r'^arena-(d6|ep)-', prometheus=None,
             dependency_evidence=None):
    """Read-only live discovery. A kind that cannot be read is recorded in discovery_errors (never invented)."""
    raw, errors = {}, {}
    for kind, args in KINDS.items():
        try:
            raw[kind] = kubectl.json(*args)
        except common.KubectlError as e:
            errors[kind] = str(e)
    try:
        raw['version'] = kubectl.json('version', '-o', 'json')
    except common.KubectlError as e:
        errors['version'] = str(e)
    try:
        raw['api_resources'] = [l.split()[-1] if l.split() else '' for l in
                                kubectl.run('api-resources', '-o', 'name').splitlines()]
    except common.KubectlError as e:
        errors['api_resources'] = str(e)
    can = {}
    for verb, res in CAN_I:
        try:
            can['%s %s' % (verb, res)] = kubectl.run('auth', 'can-i', verb, res, '--all-namespaces').strip() == 'yes'
        except common.KubectlError:
            can['%s %s' % (verb, res)] = False
    raw['can_i'] = can
    raw['metrics'] = probe_prometheus(prometheus) if prometheus else {'prometheus': None}
    uid = None
    try:
        uid = kubectl.json('get', 'namespace', 'kube-system', '-o', 'json')['metadata']['uid']
    except (common.KubectlError, KeyError):
        pass
    raw['_errors'] = errors
    return build_environment(raw, kubectl.context, system_namespaces, experiment_namespace_regex,
                             {'cluster_uid': uid, 'dependency_evidence': dependency_evidence})


def probe_prometheus(url, timeout_s=5):
    """Readiness + a few capability probes of a Prometheus HTTP API (read-only GETs)."""
    import json as _j
    import urllib.parse
    import urllib.request
    out = {'prometheus': url, 'ready': False, 'series': {}}
    try:
        with urllib.request.urlopen(url.rstrip('/') + '/-/ready', timeout=timeout_s) as r:
            out['ready'] = r.status == 200
    except Exception as e:  # noqa: BLE001 - recorded, never raised
        out['error'] = str(e)[:200]
        return out
    for name in ('up', 'http_requests_total', 'http_request_duration_seconds_bucket', 'container_cpu_usage_seconds_total',
                 'container_memory_working_set_bytes', 'kube_pod_status_ready'):
        try:
            q = urllib.parse.urlencode({'query': 'count(%s)' % name})
            with urllib.request.urlopen(url.rstrip('/') + '/api/v1/query?' + q, timeout=timeout_s) as r:
                res = _j.loads(r.read())['data']['result']
                out['series'][name] = int(float(res[0]['value'][1])) if res else 0
        except Exception:  # noqa: BLE001
            out['series'][name] = None
    # D7: the configured scrape jobs (a capability, readable before any world exists; series exist only while one runs).
    try:
        with urllib.request.urlopen(url.rstrip('/') + '/api/v1/status/config', timeout=timeout_s) as r:
            text = _j.loads(r.read())['data']['yaml']
        import re as _re
        out['scrape_jobs'] = sorted(set(_re.findall(r'^\s*-?\s*job_name:\s*["\']?([A-Za-z0-9_.:-]+)["\']?\s*$', text, _re.M)))
    except Exception:  # noqa: BLE001 - recorded as unknown, never as configured
        out['scrape_jobs'] = None
    return out
