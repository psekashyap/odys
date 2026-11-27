"""World planner (C3, Family Lead): candidate worlds beyond regime labels -> I1 world-profile.v2, or a quantified refusal.

Input is a concrete service graph, not a regime name: a `topology` (odys.factory.v2.topology.v1; any graph, preset or not) plus the
world-profile.v1 it is an instance of. The planner
  1. characterizes the graph: services, replicas, dependency density (edges / n(n-1)), sync / async / datastore edges, fan-in /
     fan-out, call depth from the front door, datastores and queues by technology, the front-door rate and the internal rate it
     induces (sum of planned sync-edge rates), the runtime-container count (the guard floor rule: services x replicas + 2);
  2. enumerates candidate worlds along the worldgen override axes (arena.worldgen.world-overrides.v1, overrides.go): replicas
     (2..3 per service, MAX_REPLICAS), targeted load (<= 2 streams, sum <= 3000 milli-rps, front door + sum <= the 3.0 rps ingress
     ceiling), PostgreSQL lock_timeout_ms (250, 1000) exclusive, the front-door rate, and the histogram layout latency_buckets
     (B's I5 key; log-spaced bounds whose relative width bounds the p95 interpolation bias): the planned bounds are carried in
     the I1 profile telemetry_cadence.histogram_bounds_s.http_request_duration_seconds;
  3. per candidate, emits the I1 world-profile.v2 (validated by iface.world) plus the world-overrides document (validated by
     iface.executor's OVERRIDES spec and its ordering / ceiling rules), or a refusal {class, reason, numbers} with the binding
     constraint and its numbers (REFUSAL_CLASSES of iface.fault: TOPOLOGY, CAPACITY, SAFETY_CEILING, EXECUTOR, ...).

Pure and offline: no cluster, no process, no clock (produced_at is an input). It derives no acceptance threshold and claims no
admissibility: that is A's compiler (derive / acceptance) on a measured world. An unseen (non-worldgen) topology yields a profile
with world.source 'discovery' and an environment reference to the topology record; the arena executor cannot yet run such a world
(arena_backend EXECUTOR_UNSUPPORTED), which is reported in `executor_support`, not hidden.
"""
import copy
import itertools
import math

from . import common, profile as prof
from .iface import _v, executor as ix, world as iw

TOPOLOGY_SCHEMA = 'odys.factory.v2.topology.v1'
PLAN_SCHEMA = 'odys.factory.v2.world-plan.v1'
INTERNAL_CEILING_MILLI_RPS = 300000          # guard v4 internal ceiling (300 rps), COMPOUND-F05-F09-r2
INGRESS_CEILING_MILLI_RPS = _v.INGRESS_CEILING_MILLI_RPS
TECH = dict(iw.WORLDGEN_KIND_TAGS)   # I1 rev 1.2 canonical tags (minio -> objectstore.s3, rabbitmq -> queue.amqp)
APP_ROLES = ('front_door', 'internal', 'service')
BACKING_ROLES = ('datastore', 'broker')


def _refusal(cls, reason, **numbers):
    return {'class': cls, 'reason': reason, 'numbers': numbers}


def topology_problems(t):
    """[] when t is a usable topology (names unique, one front door, edges / slots name known workloads); else the reasons."""
    why = []
    if not isinstance(t, dict):
        return ['topology is not an object']
    for k in ('services', 'edges', 'datastores', 'queues', 'traffic', 'telemetry'):
        if k not in t:
            why.append('topology.%s is missing' % k)
    if why:
        return why
    names = [s.get('name') for s in t['services']]
    if len(set(names)) != len(names):
        why.append('topology.services: names must be unique')
    bad = [n for n in names if not isinstance(n, str) or not _v.DNS_RE.match(n)]
    if bad:
        why.append('topology.services: %s are not DNS-1123 names' % bad)
    fd = [s['name'] for s in t['services'] if s.get('role') == 'front_door']
    if len(fd) != 1:
        why.append('topology.services: exactly one front_door (got %s)' % fd)
    known = set(names)
    for i, e in enumerate(t['edges']):
        if e.get('caller') not in known or e.get('callee') not in known:
            why.append('topology.edges[%d]: %s -> %s names an unknown workload' % (i, e.get('caller'), e.get('callee')))
    for d in t['datastores']:
        if d.get('kind') not in TECH or d.get('name') not in known or any(u not in known for u in d.get('users') or []):
            why.append('topology.datastores: %r names an unknown kind or workload' % d.get('name'))
    for q in t['queues']:
        if q.get('provider') not in ('kafka', 'rabbitmq') or not {q.get('producer'), q.get('consumer')} <= known:
            why.append('topology.queues: %r names an unknown provider or workload' % q.get('name'))
    return why


def app_services(t):
    return [s for s in t['services'] if s.get('role', 'internal') not in BACKING_ROLES]


def characterize(t, overrides=None):
    """The measured-free structural characteristics of one candidate world (numbers only; no claims)."""
    apps = app_services(t)
    names = {s['name'] for s in apps}
    rep = {s['name']: int(s.get('replicas', 1)) for s in apps}
    for r in (overrides or {}).get('replicas', []):
        rep[r['service']] = r['replicas']
    sync = [e for e in t['edges'] if e['kind'] == 'sync' and e['caller'] in names and e['callee'] in names]
    ds_edges = sum(len(d['users']) for d in t['datastores'])
    n = len(apps)
    fan_out, fan_in = {}, {}
    for e in sync:
        fan_out[e['caller']] = fan_out.get(e['caller'], 0) + 1
        fan_in[e['callee']] = fan_in.get(e['callee'], 0) + 1
    fd = next(s['name'] for s in apps if s.get('role') == 'front_door')
    depth, frontier, seen = 0, {fd}, {fd}
    while frontier:
        nxt = {e['callee'] for e in sync if e['caller'] in frontier} - seen
        if not nxt:
            break
        depth, seen, frontier = depth + 1, seen | nxt, nxt
    front = int((overrides or {}).get('front_door_milli_rps') or t['traffic']['front_door_milli_rps'])
    scale = front / float(t['traffic']['front_door_milli_rps'])
    targeted = sum(s['milli_rps'] for s in (overrides or {}).get('targeted_load', []))
    internal = int(round(sum(e.get('rps', 0) for e in sync) * 1000 * scale)) + targeted
    by = lambda xs, key: {k: sum(1 for x in xs if x[key] == k) for k in sorted({x[key] for x in xs})}  # noqa: E731
    return {'services': n, 'replicas_total': sum(rep.values()), 'runtime_containers': sum(rep.values()) + 2,
            'edges_sync': len(sync), 'edges_datastore': ds_edges, 'edges_async': 2 * len(t['queues']),
            'dependency_density': round(len(sync) / float(n * (n - 1)), 6) if n > 1 else 0.0,
            'max_fan_out': max(fan_out.values() or [0]), 'max_fan_in': max(fan_in.values() or [0]), 'call_depth': depth,
            'unreached_services': sorted(names - seen), 'datastores': by(t['datastores'], 'kind'), 'queues': by(t['queues'], 'provider'),
            'front_door_milli_rps': front, 'targeted_milli_rps': targeted, 'ingress_milli_rps': front + targeted,
            'internal_milli_rps_planned': internal, 'scrape_interval_s': t['telemetry']['scrape_interval_s']}


def overrides_problems(doc, front_door_peak_milli, world_services):
    """iface.executor OVERRIDES structure + its rules (sorted unique replicas / lock_timeouts, targeted-load ceilings)."""
    out = []
    ix.OVERRIDES.check(doc, 'world_overrides', out)
    if out:
        return out
    if not any(doc.get(k) for k in ('replicas', 'lock_timeouts', 'targeted_load', 'latency_buckets')):
        out.append('world_overrides: carries at least one override (null otherwise)')
    if doc.get('latency_buckets'):
        ix.latency_buckets_rule(doc['latency_buckets'], 'world_overrides.latency_buckets', out)
    for key, field in (('replicas', 'service'), ('lock_timeouts', 'datastore')):
        names = [r[field] for r in doc.get(key, [])]
        if names != sorted(names) or len(set(names)) != len(names):
            out.append('world_overrides.%s: sorted, each %s once' % (key, field))
    _v.targeted_load_rule(doc.get('targeted_load', []), 'world_overrides.targeted_load', out, front_door_peak_milli, world_services)
    return out


def candidate_overrides(t, axes):
    """Candidate override sets along the axes {'replicas': [1, 2, 3], 'replica_services': [...] (default: every non-front-door app
    service), 'targeted_load': [[{service, milli_rps}], ...], 'lock_timeout_ms': [None, 400, ...], 'front_door_milli_rps': [...]}.
    Each candidate is {'front_door_milli_rps', 'replicas', 'targeted_load', 'lock_timeouts'} (before validation)."""
    apps = app_services(t)
    rs = axes.get('replica_services') or sorted(s['name'] for s in apps if s.get('role') != 'front_door')
    pg = sorted(d['name'] for d in t['datastores'] if d['kind'] == 'postgres')
    out = []
    for r, tl, lt, fd, lb in itertools.product(axes.get('replicas', [1]), axes.get('targeted_load', [[]]), axes.get('lock_timeout_ms', [None]),
                                              axes.get('front_door_milli_rps', [t['traffic']['front_door_milli_rps']]),
                                              axes.get('latency_buckets', [None])):
        c = {'front_door_milli_rps': fd, 'replicas': [{'service': s, 'replicas': r} for s in sorted(rs)] if r != 1 else [],
             'targeted_load': sorted(copy.deepcopy(tl), key=lambda x: x['service']),
             'lock_timeouts': [{'datastore': d, 'lock_timeout_ms': lt} for d in pg] if lt is not None else []}
        if lb is not None:
            c['latency_buckets'] = latency_buckets(**lb) if 'bounds_s' not in lb else dict(lb)
        out.append(c)
    return out


def latency_buckets(min_s, max_s, relative_width):
    """B's I5 world-overrides latency_buckets (arena.telemetry.latency-buckets.log.v1) by the reference construction
    iface.executor.log_buckets: a log-spaced layout whose relative bucket width bounds the histogram interpolation bias."""
    return ix.log_buckets(min_s, max_s, relative_width)


def planned_bounds(world_profile, family='http_request_duration_seconds'):
    """The histogram bounds a world is planned to export (telemetry_cadence.histogram_bounds_s of the I1 profile), or None when
    the world keeps the release default layout."""
    return ((world_profile.get('telemetry_cadence') or {}).get('histogram_bounds_s') or {}).get(family)


def to_world_profile(t, base_profile, world_id, namespace, produced_at, overrides=None, generator=None, bundle_sha256=None,
                     producer='ops/factory/v2/world_planner.py', release_runtime=None):
    """The I1 world-profile.v2 of topology t under overrides (stamped; not validated here)."""
    apps = app_services(t)
    names = {s['name'] for s in apps}
    rep = {s['name']: int(s.get('replicas', 1)) for s in apps}
    for r in (overrides or {}).get('replicas', []):
        rep[r['service']] = r['replicas']
    ds_slots, q_slots = {n: [] for n in names}, {n: [] for n in names}
    for d in t['datastores']:
        for u in d['users']:
            ds_slots[u].append({'slot': d['name'], 'technology': TECH[d['kind']]})
    for q in t['queues']:
        q_slots[q['producer']].append({'slot': q['name'], 'technology': TECH[q['provider']], 'role': 'producer'})
        cs = {'slot': q['name'], 'technology': TECH[q['provider']], 'role': 'consumer'}
        if q.get('consumer_concurrency'):   # I1 1.2 consumer slot: concurrency (with provenance) and service rate
            cc = q['consumer_concurrency']
            cs['consumer_concurrency'] = dict({'at': produced_at}, **cc) if isinstance(cc, dict) else {
                'value': int(cc), 'provenance': 'DECLARED', 'source': 'topology consumer_concurrency', 'at': produced_at}
        if q.get('consumer_rps') is not None:
            cs['consumer_rps'] = {'value': float(q['consumer_rps']), 'provenance': 'DECLARED', 'source': 'topology consumer_rps (planned)',
                                  'at': produced_at}
        q_slots[q['consumer']].append(cs)
    services = []
    for s in sorted(apps, key=lambda x: (x.get('role') != 'front_door', x['name'])):
        hint = sorted({x['technology'] for x in ds_slots[s['name']] + q_slots[s['name']]} |
                      {iw.TAG_ALIASES.get(t, t) for t in (s.get('technology') or [])})
        sv = {'name': s['name'], 'kind': s.get('workload_kind', 'deployment'), 'replicas': rep[s['name']],
              'role': 'front_door' if s.get('role') == 'front_door' else 'service', 'technology_hint': hint,
              'datastore_slots': sorted(ds_slots[s['name']], key=lambda x: x['slot']),
              'queue_slots': sorted(q_slots[s['name']], key=lambda x: (x['slot'], x['role']))}
        if s.get('runtime_control') is not None:   # I1 1.2: the workload accepts runtime fault control
            sv['runtime_control'] = {'value': bool(s['runtime_control']), 'provenance': 'DECLARED',
                                     'source': 'topology runtime_control (%s)' % t.get('source', 'declared topology'), 'at': produced_at}
        services.append(sv)
    def decl(v, what):  # a DECLARED configuration value: dated at the discovery / planning instant (<= the seal), source cited
        return {'value': v, 'provenance': 'DECLARED', 'source': 'topology %s (%s)' % (what, t.get('source', 'declared topology')),
                'at': produced_at}

    def sync_edge(e):
        x = {'from': e['caller'], 'to': e['callee'], 'kind': 'sync_http', 'slot': None}
        if e.get('timeout_ms'):
            x['timeout_ms'] = int(e['timeout_ms'])                       # I1 1.1: the caller's timeout on the edge
        if e.get('retries') is not None:
            x['retries'] = decl(int(e['retries']), 'edge retries')       # I1 1.2
        if e.get('ops_per_request') is not None:
            x['ops_per_request'] = decl(float(e['ops_per_request']), 'edge downstream calls per caller request')
        return x
    edges = [sync_edge(e) for e in t['edges'] if e['kind'] == 'sync' and e['caller'] in names and e['callee'] in names]
    edges += [dict({'from': u, 'to': d['name'], 'kind': 'datastore', 'slot': d['name']},
                   **({'ops_per_request': decl(float(d['ops_per_request']), 'datastore ops per user request')}
                      if d.get('ops_per_request') is not None else {}))
              for d in t['datastores'] for u in d['users']]
    edges += [{'from': q['producer'], 'to': q['consumer'], 'kind': 'async_queue', 'slot': q['name']} for q in t['queues']]
    edges.sort(key=lambda e: (e['from'], e['to'], e['kind'], e['slot'] or ''))
    fd = services[0]['name']
    front = int((overrides or {}).get('front_door_milli_rps') or t['traffic']['front_door_milli_rps'])
    rec = {k: copy.deepcopy(base_profile[k]) for k in iw.V1_KEYS}
    src = 'worldgen' if generator else 'discovery'
    rec.update({
        'schema': iw.PROFILE_SCHEMA,
        'world': {'world_id': world_id, 'source': src, 'namespace': namespace,
                  'environment': None if generator else {'schema': iw.ENVIRONMENT_SCHEMA, 'sha256': common.sha256_obj(t),
                                                         'id': 'topology:%s' % world_id},
                  'generator': generator, 'bundle_sha256': bundle_sha256},
        'derived_from_profile': {'profile_id': base_profile['profile_id'], 'schema': base_profile['schema'],
                                 'sha256': prof.profile_sha256(base_profile)},
        'services': services,
        'dependency_graph': {'source': 'declared', 'edges': edges},
        'traffic_plan': {'model': t['traffic'].get('model', 'open_loop_poisson'), 'load_profile': t['traffic'].get('load_profile', 'declared'),
                         'front_door': {'service': fd, 'plan_milli_rps': [front]},
                         'targeted_load': copy.deepcopy((overrides or {}).get('targeted_load', []))},
        'telemetry_cadence': dict({'scrape_interval_s': t['telemetry']['scrape_interval_s'],
                              'export_step_s': t['telemetry'].get('export_step_s', t['telemetry']['scrape_interval_s']),
                              'measured': bool(t['telemetry'].get('measured', False)),
                              'source': t['telemetry'].get('source', 'declared by the topology (not measured)')},
                             **({'histogram_bounds_s': {'http_request_duration_seconds': list((overrides or {})['latency_buckets']['bounds_s'])}}
                                if (overrides or {}).get('latency_buckets') else {})),
        'produced_at': produced_at, 'producer': producer})
    if release_runtime is not None:   # I1 1.2: the release whose runtime image / bad-deploy binding the world runs ({schema, sha256})
        rec['release_runtime'] = dict(release_runtime)
    lt = {x['datastore']: x['lock_timeout_ms'] for x in (overrides or {}).get('lock_timeouts', [])}
    if t['datastores']:  # I1 1.1 per-datastore settings; lock_timeout_ms mirrors world-overrides lock_timeouts (postgres only)
        rec['datastores'] = [dict({'name': d['name'], 'technology': TECH[d['kind']]},
                                  **({'lock_timeout_ms': lt[d['name']]} if d['name'] in lt else {}))
                             for d in sorted(t['datastores'], key=lambda d: d['name'])]
    return common.stamp(rec)


def plan_world(t, base_profile, world_id, namespace, produced_at, candidate=None, generator=None, bundle_sha256=None, pods_max=None):
    """One candidate -> {'status': 'PROFILE', world_profile, world_overrides, characteristics, executor_support} or
    {'status': 'REFUSED', refusal {class, reason, numbers}, characteristics}. Never raises on a bad candidate."""
    tp = topology_problems(t)
    if tp:
        return {'schema': PLAN_SCHEMA, 'world_id': world_id, 'status': 'REFUSED', 'characteristics': None,
                'refusal': _refusal('TOPOLOGY', '; '.join(tp), problems=len(tp))}
    pv = prof.validate(base_profile)
    if pv:
        return {'schema': PLAN_SCHEMA, 'world_id': world_id, 'status': 'REFUSED', 'characteristics': None,
                'refusal': _refusal('TOPOLOGY', 'base profile invalid: ' + '; '.join(pv), problems=len(pv))}
    c = dict(candidate or {})
    ov = {k: c[k] for k in ('replicas', 'lock_timeouts', 'targeted_load', 'latency_buckets') if c.get(k)}
    ch = characterize(t, dict(ov, front_door_milli_rps=c.get('front_door_milli_rps')))
    res = {'schema': PLAN_SCHEMA, 'world_id': world_id, 'candidate': c, 'characteristics': ch}

    def refuse(cls, reason, **numbers):
        return dict(res, status='REFUSED', refusal=_refusal(cls, reason, **numbers))
    if ch['ingress_milli_rps'] > INGRESS_CEILING_MILLI_RPS:
        return refuse('SAFETY_CEILING', 'front door + targeted load exceeds the 3.0 rps ingress ceiling (guard v4; overrides.go CheckExternalLoad)',
                      front_door_milli_rps=ch['front_door_milli_rps'], targeted_milli_rps=ch['targeted_milli_rps'],
                      ceiling_milli_rps=INGRESS_CEILING_MILLI_RPS, excess_milli_rps=ch['ingress_milli_rps'] - INGRESS_CEILING_MILLI_RPS)
    if ch['internal_milli_rps_planned'] > INTERNAL_CEILING_MILLI_RPS:
        return refuse('SAFETY_CEILING', 'planned internal (sync-edge) rate exceeds the 300 rps guard internal ceiling',
                      internal_milli_rps=ch['internal_milli_rps_planned'], ceiling_milli_rps=INTERNAL_CEILING_MILLI_RPS)
    if pods_max is None:
        pods_max = base_profile['resource_envelope'].get('pods')
    if pods_max is not None and ch['runtime_containers'] > pods_max:
        return refuse('CAPACITY', 'runtime containers (replicas + arena-traffic + arena-trace-sink) exceed the profile resource envelope pods',
                      runtime_containers=ch['runtime_containers'], pods_max=pods_max)
    if ch['unreached_services']:
        res.setdefault('notes', []).append('services not reached from the front door by sync calls: %s' % ch['unreached_services'])
    doc = None
    if ov:
        doc = dict({'schema': ix.OVERRIDES_SCHEMA}, **ov)
        op = overrides_problems(doc, ch['front_door_milli_rps'], {s['name'] for s in app_services(t) if s.get('role') != 'front_door'})
        if op:
            return refuse('SAFETY_CEILING' if any('ceiling' in x or 'milli-rps' in x for x in op) else 'TOPOLOGY',
                          'world overrides invalid: ' + '; '.join(op), problems=len(op))
    wp = to_world_profile(t, base_profile, world_id, namespace, produced_at, dict(ov, front_door_milli_rps=c.get('front_door_milli_rps')),
                          generator, bundle_sha256)
    why = iw.validate_profile(wp)
    if why:
        return refuse('TOPOLOGY', 'I1 world-profile.v2 invalid: ' + '; '.join(why), problems=len(why))
    sup = ({'executable': True, 'executor': 'arena (worldgen bundle %s)' % (bundle_sha256 or '-')} if generator else
           {'executable': False, 'class': 'EXECUTOR', 'reason': 'arena_backend refuses external targets (EXECUTOR_UNSUPPORTED); the runner '
                                                                 'needs a worldgen identity (episodeharness/environment.go)'})
    return dict(res, status='PROFILE', world_profile=wp, world_overrides=doc,
                world_overrides_sha256=common.sha256_obj(doc) if doc else None, executor_support=sup)


def plan_candidates(t, base_profile, world_id, namespace, produced_at, axes=None, max_candidates=64, **kw):
    """Every candidate along the axes (bounded; refused when the product exceeds max_candidates): [plan_world(...)]."""
    cands = candidate_overrides(t, axes or {})
    if len(cands) > max_candidates:
        return [{'schema': PLAN_SCHEMA, 'world_id': world_id, 'status': 'REFUSED', 'characteristics': None,
                 'refusal': _refusal('CAPACITY', 'candidate product exceeds max_candidates', candidates=len(cands), max_candidates=max_candidates)}]
    return [plan_world(t, base_profile, '%s-c%02d' % (world_id, i), namespace, produced_at, c, **kw) for i, c in enumerate(cands)]


def replan_lock_timeouts(overrides, i2_record):
    """Re-plan PostgreSQL lock_timeouts from a family's I2 contract_bounds (C-F04): for every datastore whose record names a
    recommended lock_timeout_ms ('<ds>.recommended_ms' with '<ds>.lo_ms' / '<ds>.hi_ms' in its numbers, the contract_bounds
    'lock_timeout_ms.*' rows), set that value when it lies inside the family's [lo, hi] AND the class-S (250, 1000) ms exclusive
    bound. Returns (overrides or None, changes, refusals); never widens a bound, never invents a value."""
    nums = ((i2_record or {}).get('refusal') or {}).get('numbers') or {}
    if not ((i2_record or {}).get('contract_bounds') or {}):
        return overrides, [], []
    ov = dict(overrides or {'schema': ix.OVERRIDES_SCHEMA})
    cur = {x['datastore']: x['lock_timeout_ms'] for x in ov.get('lock_timeouts', [])}
    changes, refusals = [], []
    for k, v in sorted(nums.items()):
        if not k.endswith('.recommended_ms'):
            continue
        ds = k[:-len('.recommended_ms')]
        lo, hi = nums.get(ds + '.lo_ms'), nums.get(ds + '.hi_ms')
        if not all(isinstance(x, (int, float)) for x in (v, lo, hi)):
            refusals.append(_refusal('MECHANISM', '%s: the recommended lock_timeout_ms carries no [lo, hi] bound' % ds, datastore=ds))
            continue
        lo_s, hi_s = ix.MIN_LOCK_TIMEOUT_MS, ix.MAX_LOCK_TIMEOUT_MS
        if not (lo <= v <= hi and lo_s < v < hi_s):
            refusals.append(_refusal('SAFETY_CEILING', '%s: recommended %s ms is outside the family [%s, %s] or class-S (%d, %d) ms'
                                     % (ds, v, lo, hi, lo_s, hi_s), datastore=ds, recommended_ms=v, lo_ms=lo, hi_ms=hi))
            continue
        to = int(math.ceil(v))   # NIT: never truncate below an exclusive lower bound
        if not (lo <= to <= hi and lo_s < to < hi_s):
            refusals.append(_refusal('SAFETY_CEILING', '%s: recommended %s ms rounds up to %d ms, outside [%s, %s] / (%d, %d)'
                                     % (ds, v, to, lo, hi, lo_s, hi_s), datastore=ds, recommended_ms=v, lo_ms=lo, hi_ms=hi))
            continue
        if cur.get(ds) != to:
            changes.append({'datastore': ds, 'from_ms': cur.get(ds), 'to_ms': to,
                            'basis': 'I2 contract_bounds of %s (%s)' % (i2_record.get('family'), i2_record.get('requirements_id'))})
            cur[ds] = to
    if cur:
        ov['lock_timeouts'] = [{'datastore': d, 'lock_timeout_ms': cur[d]} for d in sorted(cur)]
    return ov, changes, refusals
