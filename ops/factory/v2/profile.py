"""World Profile contract (odys.factory.v2.world-profile.v1).

A profile describes a world independently of any particular cluster: its topology class and size, how its workloads and
dependencies are identified (selectors / declared edges, never object-name guesses), traffic, telemetry it needs, its resource
envelope, scheduling constraints, recovery strategy, durations and the scientific-contract / evidence / dataset schema versions.

`small_sparse`, `small_dense`, `medium_mixed` and `large_dense` are shipped as ordinary profiles under profiles/ - they are data,
not code paths. Any user-defined profile that validates is accepted on equal terms.

The built-in resource envelopes (version 2) are evidence-derived by tools/derive_envelopes.py; `envelope_evidence` records the
sample counts, percentile, method and source paths, and names every dimension that is NO_EVIDENCE (kept as an ESTIMATE).
"""
import json
import os

from . import common

SCHEMA = common.schema('world-profile')
HERE = os.path.dirname(os.path.abspath(__file__))
BUILTIN_DIR = os.path.join(HERE, 'profiles')

REQUIRED = {
    'schema': str, 'profile_id': str, 'version': int, 'description': str,
    'topology': dict, 'workloads': dict, 'dependencies': dict, 'traffic': dict, 'telemetry': dict,
    'baseline': dict, 'resource_envelope': dict, 'scheduling': dict, 'recovery': dict, 'durations': dict,
    'contracts': dict,
}
TOPOLOGY_CLASSES = ('sparse', 'dense', 'mixed', 'chain', 'star', 'custom')
TELEMETRY_SIGNALS = ('metrics', 'logs', 'traces', 'kube_events', 'kube_state')
DEP_SOURCES = ('declared', 'traces', 'service_mesh', 'network_flows')
AMP_DIMENSIONS = ('cpu', 'memory', 'pods')


def _num(v):
    return isinstance(v, (int, float)) and not isinstance(v, bool)


def validate(p):
    """Return a list of problems (empty = valid). Never raises on bad input."""
    why = []
    if not isinstance(p, dict):
        return ['profile is not an object']
    for k, t in REQUIRED.items():
        if k not in p:
            why.append('missing %s' % k)
        elif not isinstance(p[k], t) or (t is int and isinstance(p[k], bool)):
            why.append('%s must be %s' % (k, t.__name__))
    if why:
        return why
    if p['schema'] != SCHEMA:
        why.append('schema must be %s' % SCHEMA)
    if not common.ID_RE.match(p['profile_id']):
        why.append('profile_id %r is not a lowercase id' % p['profile_id'])
    if p['version'] < 1:
        why.append('version must be >= 1')
    t = p['topology']
    if t.get('class') not in TOPOLOGY_CLASSES:
        why.append('topology.class must be one of %s' % (TOPOLOGY_CLASSES,))
    for k in ('services_min', 'services_max'):
        if not isinstance(t.get(k), int) or t[k] < 1:
            why.append('topology.%s must be a positive int' % k)
    if isinstance(t.get('services_min'), int) and isinstance(t.get('services_max'), int) and t['services_min'] > t['services_max']:
        why.append('topology.services_min > services_max')
    if not isinstance(t.get('async_components', []), list):
        why.append('topology.async_components must be a list')
    w = p['workloads']
    if not isinstance(w.get('namespace_selector'), dict) or not w['namespace_selector']:
        why.append('workloads.namespace_selector must be a non-empty object (labels or name regex)')
    if 'names' in w:
        why.append('workloads.names is not allowed: identify workloads by selector, not hardcoded names')
    d = p['dependencies']
    if d.get('source') not in DEP_SOURCES:
        why.append('dependencies.source must be one of %s' % (DEP_SOURCES,))
    if d.get('source') == 'declared' and not isinstance(d.get('edges'), list):
        why.append('dependencies.edges (list of [from_selector, to_selector]) is required when source=declared')
    sig = p['telemetry'].get('required', [])
    if not isinstance(sig, list) or any(s not in TELEMETRY_SIGNALS for s in sig):
        why.append('telemetry.required must be a subset of %s' % (TELEMETRY_SIGNALS,))
    if not isinstance(p['telemetry'].get('scrape_interval_s'), (int, float)) or p['telemetry']['scrape_interval_s'] <= 0:
        why.append('telemetry.scrape_interval_s must be > 0')
    b = p['baseline']
    if not isinstance(b.get('min_duration_s'), (int, float)) or b['min_duration_s'] < 30:
        why.append('baseline.min_duration_s must be >= 30 (in-episode healthy baseline)')
    if not isinstance(b.get('min_requests'), int) or b['min_requests'] < 1:
        why.append('baseline.min_requests must be a positive int')
    r = p['resource_envelope']
    for k in ('cpu_cores', 'memory_bytes'):
        if not isinstance(r.get(k), (int, float)) or r[k] <= 0:
            why.append('resource_envelope.%s must be > 0' % k)
    if not isinstance(r.get('fault_amplification', 1.0), (int, float)) or r.get('fault_amplification', 1.0) < 1.0:
        why.append('resource_envelope.fault_amplification must be >= 1.0')
    # Optional evidence-derived fields (resources.py): measured usage, pods, per-dimension / per-family amplification.
    for k in ('usage_cpu_cores', 'usage_memory_bytes'):
        if k in r and (not _num(r[k]) or r[k] <= 0):
            why.append('resource_envelope.%s must be > 0 when present' % k)
    if 'pods' in r and (not isinstance(r['pods'], int) or isinstance(r['pods'], bool) or r['pods'] < 1):
        why.append('resource_envelope.pods must be a positive int when present')
    amps = [('fault_amplification_by_dimension', r.get('fault_amplification_by_dimension'))]
    fams = r.get('fault_amplification_by_family')
    if fams is not None and not isinstance(fams, dict):
        why.append('resource_envelope.fault_amplification_by_family must be an object')
        fams = {}
    amps += [('fault_amplification_by_family.%s' % f, a) for f, a in (fams or {}).items()]
    for name, a in amps:
        if a is None:
            continue
        if not isinstance(a, dict) or any(d not in AMP_DIMENSIONS or not _num(v) or v < 1.0 for d, v in a.items()):
            why.append('resource_envelope.%s must map %s to numbers >= 1.0' % (name, '|'.join(AMP_DIMENSIONS)))
    if 'envelope_evidence' in p and not isinstance(p['envelope_evidence'], dict):
        why.append('envelope_evidence must be an object (sample counts, percentile, sources)')
    du = p['durations']
    for k in ('fault_s', 'observation_s', 'recovery_timeout_s'):
        if not isinstance(du.get(k), (int, float)) or du[k] <= 0:
            why.append('durations.%s must be > 0' % k)
    c = p['contracts']
    for k in ('scientific_contract', 'evidence_schema', 'dataset_schema'):
        if not isinstance(c.get(k), str) or not c[k]:
            why.append('contracts.%s must be a non-empty string' % k)
    rec = p['recovery']
    if rec.get('strategy') not in ('factory_remediation', 'platform_self_heal', 'fault_removal_only', 'external'):
        why.append('recovery.strategy must be factory_remediation|platform_self_heal|fault_removal_only|external')
    return why


def load(path):
    with open(path) as f:
        p = json.load(f)
    why = validate(p)
    if why:
        raise ValueError('%s: %s' % (path, '; '.join(why)))
    return p


def builtin_profiles():
    out = {}
    for n in sorted(os.listdir(BUILTIN_DIR)):
        if n.endswith('.json'):
            p = load(os.path.join(BUILTIN_DIR, n))
            out[p['profile_id']] = p
    return out


def profile_sha256(p):
    return common.sha256_obj(p)


def match_workloads(profile, environment):
    """Workloads of the environment selected by the profile's namespace / workload selectors (labels or regex)."""
    import re
    sel = profile['workloads']['namespace_selector']
    nsre = re.compile(sel['name_regex']) if sel.get('name_regex') else None
    nslabels = sel.get('labels') or {}
    ns_ok = {n['name'] for n in environment['namespaces']
             if (not nsre or nsre.search(n['name'])) and all(n['labels'].get(k) == v for k, v in nslabels.items())
             and n['role'] != 'system'}
    wl_labels = (profile['workloads'].get('workload_selector') or {}).get('labels') or {}
    return [w for w in environment['workloads'] if w['namespace'] in ns_ok
            and all(w['selector'].get(k) == v for k, v in wl_labels.items())]
