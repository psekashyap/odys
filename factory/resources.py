"""Dynamic resource assessment.

Capacity is computed from the discovered environment, not from a host size:
  free = sum(allocatable of Ready, schedulable, pressure-free nodes) - used - observability overhead (measured or declared)
         - host reserve (optional, e.g. MemAvailable / balloon)
  used = per namespace max(requests of its running pods, its measured usage) when `namespace_usage` is supplied, summed; and never
         less than the cluster-wide `usage` measurement ({cpu_cores, memory_bytes} from metrics) when that is supplied. Without
         any measurement, used = requests (as before). The larger of requests/usage always wins (conservative).
  need = envelope x fault amplification x (1 + safety margin) x concurrency, per dimension:
    - evidence-derived envelope (profile version 2: `usage_cpu_cores` / `usage_memory_bytes` present): the envelope's
      cpu_cores / memory_bytes are the schedulable footprint (max of p95 requests and p95 measured usage), and only the part that
      a fault can grow is amplified:
          need = max(envelope x amp[pods], usage x amp[dimension]) x (1 + margin) x concurrency
      (requests grow only with extra pods, e.g. a RollingUpdate surge pod; usage grows with the fault itself);
    - envelope without measured usage (ESTIMATE, or requests-only evidence): need = envelope x amp x (1 + margin) x concurrency.
  pods need = envelope `pods` (max observed) x amp[pods] x (1 + margin) x concurrency, rounded up; without `pods`, the v1 rule
  (services_max x 1.2 + 5) x concurrency.
Fault amplification (fault_amplification()) is taken, per dimension, from the measured fault/baseline ratios in the profile:
`fault_amplification_by_family[F]` for each requested family that has one (max over the families of a compound), else the pooled
`fault_amplification_by_dimension`, else the scalar `fault_amplification` (an ESTIMATE where nothing was measured). The pods
dimension falls back to 1.0, not to the scalar: pod count does not grow with load, only with surge pods, which the safety margin
covers (25% of even the smallest world is more than one surge pod). The ratios and their evidence (sample counts, percentile,
sources) are derived by tools/derive_envelopes.py and recorded in the profile's `envelope_evidence`.
A shortfall is reported with the exact dimension, the numbers and their sources.
"""
import math

from . import common

GIB = float(1 << 30)


def node_capacity(environment):
    usable = [n for n in environment['nodes'] if n['ready'] and not n['unschedulable'] and not n['pressure']]
    excluded = [{'node': n['name'], 'why': ('not Ready' if not n['ready'] else 'unschedulable' if n['unschedulable']
                                            else 'pressure ' + ','.join(n['pressure']))}
                for n in environment['nodes'] if n not in usable]
    cpu = sum(n['allocatable']['cpu'] or 0 for n in usable)
    mem = sum(n['allocatable']['memory'] or 0 for n in usable)
    pods = sum(n['allocatable']['pods'] or 0 for n in usable)
    names = {n['name'] for n in usable}
    req_cpu = req_mem = 0.0
    running = 0
    for p in environment['pods']:
        if p['node'] not in names or p['phase'] not in ('Running', 'Pending'):
            continue
        running += 1
        for c in p['containers']:
            req_cpu += c['requests'].get('cpu') or 0
            req_mem += c['requests'].get('memory') or 0
    return {'nodes_usable': len(usable), 'nodes_excluded': excluded, 'allocatable': {'cpu': cpu, 'memory': mem, 'pods': pods},
            'requested': {'cpu': req_cpu, 'memory': req_mem, 'pods': running}}


DIMENSIONS = ('cpu', 'memory', 'pods')


def fault_amplification(profile, families=None):
    """Per-dimension fault amplification {cpu, memory, pods} and its source, from the profile's measured ratios."""
    env = profile['resource_envelope']
    scalar = float(env.get('fault_amplification', 1.0))
    pooled = env.get('fault_amplification_by_dimension') or {}
    by_family = env.get('fault_amplification_by_family') or {}
    amp, src = {}, {}
    for d in DIMENSIONS:
        if d in pooled:
            amp[d], src[d] = float(pooled[d]), 'measured pooled'
        elif d == 'pods':
            amp[d], src[d] = 1.0, 'none (pods do not amplify; margin covers surge)'
        else:
            amp[d], src[d] = scalar, 'scalar fault_amplification'
    fams = [f for f in (families or []) if f]
    if fams:
        vals = {d: [] for d in DIMENSIONS}
        for f in fams:
            for d in DIMENSIONS:
                if d in (by_family.get(f) or {}):
                    vals[d].append((float(by_family[f][d]), 'measured %s' % f))
                else:
                    vals[d].append((amp[d], '%s (%s not measured)' % (src[d], f)))
        for d in DIMENSIONS:
            amp[d], src[d] = max(vals[d])
    return {d: max(1.0, amp[d]) for d in DIMENSIONS}, src


def namespace_requests(environment, nodes=None):
    """Requests of Running/Pending pods per namespace (on the given node names, default all)."""
    out = {}
    for p in environment['pods']:
        if (nodes is not None and p['node'] not in nodes) or p['phase'] not in ('Running', 'Pending'):
            continue
        r = out.setdefault(p.get('namespace'), {'cpu_cores': 0.0, 'memory_bytes': 0.0, 'pods': 0})
        r['pods'] += 1
        for c in p['containers']:
            r['cpu_cores'] += c['requests'].get('cpu') or 0
            r['memory_bytes'] += c['requests'].get('memory') or 0
    return out


def used_resources(environment, cap, usage=None, namespace_usage=None):
    """Cluster CPU/memory in use: per namespace max(requests, measured usage), never below the cluster-wide usage."""
    if namespace_usage:
        names = {n['name'] for n in environment['nodes'] if n['ready'] and not n['unschedulable'] and not n['pressure']}
        req = namespace_requests(environment, names)
        cpu = mem = 0.0
        for ns in set(req) | set(namespace_usage):
            r, u = req.get(ns) or {}, namespace_usage.get(ns) or {}
            cpu += max(r.get('cpu_cores', 0.0), u.get('cpu_cores') or 0)
            mem += max(r.get('memory_bytes', 0.0), u.get('memory_bytes') or 0)
    else:
        cpu, mem = cap['requested']['cpu'], cap['requested']['memory']
    return (max(cpu, cap['requested']['cpu'], (usage or {}).get('cpu_cores') or 0),
            max(mem, cap['requested']['memory'], (usage or {}).get('memory_bytes') or 0))


def calibrated_max_services(environment, profile, families=None):
    """The largest service count n for which a world of this profile, scaled per service, fits the environment's free
    capacity under assess()'s own rule: need(n) = max(requests per service x n x pods amplification, usage per service x n
    x fault amplification) x (1 + margin), per dimension, with pods at 1.2 n + 5 (the profile's topology floor). Per-service
    figures are the profile's envelope over its services_max (envelope_evidence.usage.services_max, else
    envelope_evidence.requests.services.max). A report for docs/SCALE.md and the planner's explanations: admission itself
    is still assess() on the selected world's profile."""
    env = profile['resource_envelope']
    ev = profile.get('envelope_evidence') or {}
    n_max = (ev.get('usage') or {}).get('services_max') or ((ev.get('requests') or {}).get('services') or {}).get('max')
    if not n_max:
        return None
    cap = node_capacity(environment)
    amp, _ = fault_amplification(profile, families)
    margin = float(env.get('safety_margin', 0.25))
    used_cpu, used_mem = used_resources(environment, cap)
    free = {'cpu': cap['allocatable']['cpu'] - used_cpu, 'memory': cap['allocatable']['memory'] - used_mem,
            'pods': cap['allocatable']['pods'] - cap['requested']['pods']}
    per = {}
    for d, ek, uk in (('cpu', 'cpu_cores', 'usage_cpu_cores'), ('memory', 'memory_bytes', 'usage_memory_bytes')):
        per[d] = max(env[ek] * amp['pods'], (env.get(uk) or 0) * amp[d]) * (1 + margin) / float(n_max)
    best = {d: int(free[d] // per[d]) for d in per}
    best['pods'] = int((free['pods'] - 5) // 1.2)
    binding = min(best, key=best.get)
    return {'services': max(0, best[binding]), 'binding': binding, 'by_dimension': best,
            'per_service_need': {'cpu_cores': round(per['cpu'], 4), 'memory_gib': round(per['memory'] / (1 << 30), 4)}}


def assess(environment, profile, concurrency=1, usage=None, observability_overhead=None, host=None, namespace_usage=None,
           families=None):
    """Return {verdict: OK|RESOURCE_BLOCKED, free, need, shortfalls[], sources}.

    usage: cluster-wide measured {cpu_cores, memory_bytes}; namespace_usage: {namespace: {cpu_cores, memory_bytes}} measured per
    namespace (e.g. kubelet /metrics/resource sums); families: the spec's fault families (selects measured amplification).
    """
    cap = node_capacity(environment)
    env = profile['resource_envelope']
    amp, amp_src = fault_amplification(profile, families)
    margin = float(env.get('safety_margin', 0.25))
    mult = (1 + margin) * concurrency
    need = {}
    for d, ek, uk in (('cpu', 'cpu_cores', 'usage_cpu_cores'), ('memory', 'memory_bytes', 'usage_memory_bytes')):
        if env.get(uk):
            need[d] = max(env[ek] * amp['pods'], env[uk] * amp[d]) * mult
        else:
            need[d] = env[ek] * amp[d] * mult
    if env.get('pods'):
        need['pods'] = math.ceil(env['pods'] * amp['pods'] * (1 + margin) - 1e-9) * concurrency
    else:
        need['pods'] = (profile['topology']['services_max'] * 1.2 + 5) * concurrency
    # V2-SC-1 tighten-only (contract review r1 M-4): V1-derived measurements may only RAISE a need. When the profile keeps the
    # prior (pre-measurement) envelope, every dimension's need is floored at the need that prior envelope implied.
    prior = profile['resource_envelope'].get('prior')
    if isinstance(prior, dict):
        pm = float(prior.get('fault_amplification', 1.5)) * (1 + float(profile['resource_envelope'].get('safety_margin', 0.25))) * concurrency
        need['cpu'] = max(need['cpu'], float(prior['cpu_cores']) * pm)
        need['memory'] = max(need['memory'], float(prior['memory_bytes']) * pm)
        need['pods'] = max(need['pods'], (profile['topology']['services_max'] * 1.2 + 5) * concurrency)
    used_cpu, used_mem = used_resources(environment, cap, usage, namespace_usage)
    obs = observability_overhead or {'cpu': 0.0, 'memory': 0.0}
    free = {'cpu': cap['allocatable']['cpu'] - used_cpu - obs.get('cpu', 0),
            'memory': cap['allocatable']['memory'] - used_mem - obs.get('memory', 0),
            'pods': cap['allocatable']['pods'] - cap['requested']['pods']}
    shortfalls = []
    for k in ('cpu', 'memory', 'pods'):
        if free[k] < need[k]:
            shortfalls.append({'dimension': k, 'free': round(free[k], 3), 'need': round(need[k], 3),
                               'unit': {'cpu': 'cores', 'memory': 'bytes', 'pods': 'pods'}[k]})
    # Host-level reserve (a kind cluster shares one host: node allocatable over-states real memory).
    if host:
        if host.get('balloon_bytes'):
            shortfalls.append({'dimension': 'host_balloon', 'free': 0, 'need': 0, 'unit': 'bytes',
                               'detail': 'hypervisor balloon inflated by %d bytes' % host['balloon_bytes']})
        mavail = host.get('mem_available_bytes')
        floor = host.get('mem_available_floor_bytes', 0)
        if mavail is not None and mavail - need['memory'] < floor:
            shortfalls.append({'dimension': 'host_memory', 'free': mavail, 'need': need['memory'] + floor, 'unit': 'bytes',
                               'detail': 'host MemAvailable minus the experiment need would fall below the floor %.1f GiB' % (floor / GIB)})
    if cap['nodes_usable'] == 0:
        shortfalls.append({'dimension': 'nodes', 'free': 0, 'need': 1, 'unit': 'nodes', 'detail': 'no Ready schedulable node'})
    return {'schema': common.schema('resource-assessment'),
            'verdict': 'RESOURCE_BLOCKED' if shortfalls else 'OK',
            'capacity': cap, 'free': free, 'need': need, 'shortfalls': shortfalls, 'concurrency': concurrency,
            'amplification': amp,
            'sources': {'envelope': env.get('envelope_source', 'profile'),
                        'usage': ('per-namespace measured usage' if namespace_usage else 'metrics' if usage else 'requests only')
                        + (' + cluster metrics' if namespace_usage and usage else ''),
                        'amplification': amp_src, 'host': 'host probe' if host else 'none'}}


def host_probe(meminfo='/proc/meminfo'):
    """Local host reserve (only meaningful when the cluster runs on this host, e.g. kind)."""
    out = {}
    try:
        for line in open(meminfo):
            k, v = line.split(':', 1)
            if k == 'MemAvailable':
                out['mem_available_bytes'] = int(v.split()[0]) * 1024
            if k == 'Balloon':
                out['balloon_bytes'] = int(v.split()[0]) * 1024
    except OSError:
        pass
    return out
