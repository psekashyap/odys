"""I1 odys.factory.v2.world-profile.v2 + odys.factory.v2.world-measurement.v1 (+ 1.5 odys.factory.v2.amplification-evidence.v1).

world-profile.v2 is one concrete world: every world-profile.v1 key (profile.py; validated by profile.validate on the v1 view, so
the v1 rules are not duplicated) plus the materialized world: its identity and source (discovery environment record or worldgen
bundle), the services with their datastore / queue slots, the dependency graph, the traffic plan and the telemetry cadence.

world-measurement.v1 is the independent pre-injection measurement of that world (a sealed Gate-A or healthy-stage export, or a
discovery / profiling capture): `segments` are derive.py `evidence[segment]` records with the same field names (evidence_id,
episode_id, phase, start, end, step_s, source, sha256, target/namespace {requests, errors}, latency {target, namespace, slot}
bucket increases keyed by `le`, latency_windows, slot {ops}, queue {depth, consumed, handler_s}, scrape {gaps_s}). Interface
rules beyond derive: start / end are RFC 3339 Z strings (derive.check_prospective accepts them via compound.ts); every latency
histogram states its bucket bounds (histogram_bounds_s) so the histogram resolution is explicit even for empty buckets; a
segment's sha256 is the sha256 of its files_read {relpath: sha256 from the stage SHA256SUMS} whenever files_read is given
(= derive.v1_stage_inputs `common.sha256_obj(S.read)`).

Conventions (1.2, stated here and enforced by the validator):
  - latency `le` maps are CUMULATIVE Prometheus buckets {le: count of observations <= le} (derive.quantile_from_buckets reads them
    so): counts never decrease with le and the +Inf bucket is present and holds the total. This holds for latency, every
    latency_windows entry, slots[*].latency and services[*].latency.
  - `segment.slots {"service/slot": {...}}` is THE per-slot convention (datastore or queue slot of that service). Family adapters
    use it, never an evidence_id suffix. The legacy single-slot `slot` / `queue` / latency.slot keys stay for derive.py.
  - `segment.services {service: {requests, errors, latency, histogram_bounds_s}}` is THE per-target / per-service convention for
    any service beyond the front door. The legacy `target` key stays for derive.py.
  - technology tags are the canonical vocabulary TECH_TAGS (= discovery.TECH_HINTS values); worldgen datastore / queue kinds map
    onto them through WORLDGEN_KIND_TAGS (minio -> objectstore.s3). A non-canonical alias (TAG_ALIASES) is refused with its
    canonical name.
  - 1.5 (C-F04): `segments[].slots{"svc/slot"}.ops_by_kind {kind: [per-window counts]}`, kind in query | update | insert |
    delete | other, splits a DATASTORE slot's ops by operation kind: each series has the ops length and, per window, the kinds
    sum to ops. (1.5, C-F02): `segments[].services{svc}.latency_windows`: the per-window cumulative le maps of that service, the
    same shape as the namespace `latency_windows` entries, and within the service's histogram_bounds_s.
  - 1.7 FIX (C-F02 fixture defect): where a segment carries both a latency map and latency_windows for one series (namespace
    latency.<which> / latency_windows.<which>, services[svc], slots[key]), the windows sum bucket by bucket to the segment map,
    and each window's +Inf equals that window's requests where a requests series is present (latency.target / .namespace against
    target / namespace requests; services[svc] against its requests). Buckets are compared on the union of the le keys, reading
    a map that omits an le as its cumulative step value there (the count at its largest present le below it, 0 if none), so an
    empty window map {} counts 0 everywhere. When every window map is empty the series carries no per-window data and is not
    summed. 1.10 FIX (X-1, REVIEW-GO-SEMANTICS-GEN-B-DELTA5-6a93fa8): the runtime increments the request counter before the
    histogram observation, so a request can land in adjacent windows of the two series; each window's +Inf equals that window's
    requests within +-1 (INF_WINDOW_TOLERANCE), and the segment totals (the segment map's +Inf against the sum of requests) agree
    within +-1 (the skew telescopes to s(last) - s(first) in [-1, +1]). The bucket sum stays EXACT.
  - 1.7 FIX (C-F08 fixture defect), queue conservation, the per-window convention of I10 queue_arrival_count: depth[i] is the
    depth at the END of window i, consumed[i] and arrival_counts[i] are counted IN window i, all of one length. Then for i >= 1
    arrival_counts[i] == consumed[i] + depth[i] - depth[i-1], within 1 message (rounding); window 0 is unchecked (its start depth
    is not in the series). Enforced on segment.queue and on every queue slot that carries arrival_counts, consumed and depth of
    one length.
  - 1.5 (C-F06): `gate_a.harness_check_latency_s` {value, provenance} (also allowed per service in `gate_a.per_service`) is the
    measured UPPER BOUND on one recovery / verification check from issue to verdict, in the same world before injection. It is an
    input to the phase-policy discovery and slack rules (I5 phase_policy discovery_lag_s and the recovery closing slack): F06
    otherwise assumes every check fits within one 10 s poll.
  - 1.5 amplification-evidence.v1 (C-F02) is the record a profile edge's `amplification_evidence` reference names:
    {schema, edge {from, to}, method, measured {ops_per_request, retries: each {value, ci_lo, ci_hi}}, evidence_ids (>= 1),
    segment_ref {schema, sha256} (the measurement segment record it was computed from), at, content_sha256}; ci_lo <= value <=
    ci_hi, and the edge joins two different services.
  - world-measurement `gate_a`: pre-injection Gate-A timings of the same world as {value, provenance} numbers.
    1.4 definitions: `kube_state_scrape_gaps_s` is the measured UPPER BOUND (the max gap between consecutive kube-state-metrics
    scrapes over the segment), not a median; `pod_churn_per_min` is the namespace-wide pod churn rate over the healthy
    pre-injection segment. 1.4 adds the optional `gate_a.per_service {service: {crash_to_ready_s?, rollout_s?, undo_s?}}`, each a
    {value, provenance} number like the others, with at least one timing per service; the top-level timings stay world-level.
"""
import bisect
import re

from .. import common
from . import _v

PROFILE_SCHEMA = common.schema('world-profile', 2)
MEASUREMENT_SCHEMA = common.schema('world-measurement')
AMPLIFICATION_SCHEMA = common.schema('amplification-evidence')   # 1.5
OP_KINDS = ('query', 'update', 'insert', 'delete', 'other')      # 1.5 slots[*].ops_by_kind
SCHEMA = PROFILE_SCHEMA
ENVIRONMENT_SCHEMA = common.schema('environment')         # discovery.build_environment record
PRE_INJECTION_PHASES = ('discovery', 'profiling', 'healthy_episode', 'baseline', 'pre_injection')  # = derive (tested)
STAGE_KINDS = ('gate_a', 'healthy_episode', 'discovery', 'profiling')
DEP_SOURCES = ('declared', 'traces', 'service_mesh', 'network_flows')                             # = profile (tested)
EDGE_KINDS = ('sync_http', 'async_queue', 'datastore')
SERVICE_ROLES = ('front_door', 'service')
SLOT_RE = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$')
PATH_RE = re.compile(r'^[A-Za-z0-9._/#-]{1,256}$')
WHICH_RE = re.compile(r'^(target|namespace|slot)$')
# 1.2 canonical technology tags (= sorted set of discovery.TECH_HINTS values; tested) and the worldgen kind -> tag mapping.
TECH_TAGS = ('cache.memcached', 'cache.redis', 'db.cassandra', 'db.mongo', 'db.mysql', 'db.postgres', 'objectstore.s3',
             'obs.collector', 'obs.logs', 'obs.metrics', 'obs.traces', 'obs.ui', 'queue.amqp', 'queue.kafka', 'queue.nats')
WORLDGEN_KIND_TAGS = {'postgres': 'db.postgres', 'redis': 'cache.redis', 'minio': 'objectstore.s3', 'kafka': 'queue.kafka',
                      'rabbitmq': 'queue.amqp'}
TAG_ALIASES = {'object.minio': 'objectstore.s3', 'objectstore.minio': 'objectstore.s3', 'queue.rabbitmq': 'queue.amqp',
               'db.pg': 'db.postgres'}
TAG = _v.Str(_v.NAME_RE)   # shape here; the vocabulary is checked by _tag_rule (so an alias gets its canonical name)

# world-profile.v1 keys (profile.REQUIRED) carried unchanged; their content is profile.py's (open here, checked by profile.validate).
V1_KEYS = {'profile_id': _v.Str(_v.LID_RE), 'version': _v.Int(1), 'description': _v.Str(), 'topology': _v.Any(dict),
           'workloads': _v.Any(dict), 'dependencies': _v.Any(dict), 'traffic': _v.Any(dict), 'telemetry': _v.Any(dict),
           'baseline': _v.Any(dict), 'resource_envelope': _v.Any(dict), 'scheduling': _v.Any(dict), 'recovery': _v.Any(dict),
           'durations': _v.Any(dict), 'contracts': _v.Any(dict)}
STREAM = _v.Obj({'service': _v.Str(_v.DNS_RE), 'milli_rps': _v.Int(1, 3000)})
SLOT = _v.Obj({'slot': _v.Str(SLOT_RE), 'technology': TAG})
SERVICE = _v.Obj({'name': _v.Str(_v.DNS_RE), 'kind': _v.Enum('deployment', 'statefulset'), 'replicas': _v.Int(0, 1000),
                  'role': _v.Enum(*SERVICE_ROLES), 'technology_hint': _v.List(TAG, 0, 32),
                  'datastore_slots': _v.List(SLOT, 0, 64),
                  'queue_slots': _v.List(_v.Obj({'slot': _v.Str(SLOT_RE), 'technology': TAG,
                                                 'role': _v.Enum('consumer', 'producer')},
                                                # 1.2: consumer prefetch / concurrency and consumer service rate (consumer slots only)
                                                {'consumer_concurrency': _v.PVal(_v.Int(1, 10000)),
                                                 'consumer_rps': _v.PVal(_v.Num(0))}), 0, 64)},
                 {'runtime_control': _v.PVal(_v.Bool())})                          # 1.2: the workload accepts runtime fault control
EDGE = _v.Obj({'from': _v.Str(_v.DNS_RE), 'to': _v.Str(_v.DNS_RE), 'kind': _v.Enum(*EDGE_KINDS), 'slot': _v.Nullable(_v.Str(SLOT_RE))},
              {'timeout_ms': _v.Int(1, 600000),                                      # 1.1: the caller's timeout on the edge
               # 1.2: sync-edge amplification evidence ref; per-edge retries and downstream ops per caller request
               'amplification_evidence': _v.Nullable(_v.Ref()), 'retries': _v.PVal(_v.Int(0, 100)),
               'ops_per_request': _v.PVal(_v.Num(0))})
# 1.1: per-datastore settings; lock_timeout_ms mirrors world-overrides lock_timeouts (postgres only, (250, 1000) ms exclusive).
DATASTORE = _v.Obj({'name': _v.Str(SLOT_RE), 'technology': TAG},
                   {'lock_timeout_ms': _v.Nullable(_v.Int(251, 999))})
SERIES_FAMILY_RE = re.compile(r'^[a-z][a-z0-9_]{0,127}$')     # a Prometheus histogram family, e.g. http_request_duration_seconds
BOUNDS = _v.List(_v.Num(0, lo_open=True), 1, 256)

PROFILE_REQUIRED = dict({'schema': _v.Const(PROFILE_SCHEMA)}, **V1_KEYS, **{
    'world': _v.Obj({'world_id': _v.Str(_v.NAME_RE), 'source': _v.Enum('discovery', 'worldgen'), 'namespace': _v.Str(_v.DNS_RE),
                     'environment': _v.Nullable(_v.Ref(ENVIRONMENT_SCHEMA)),
                     'generator': _v.Nullable(_v.Obj({'kind': _v.Str(_v.NAME_RE), 'regime': _v.Str(_v.NAME_RE), 'seed': _v.Int(0),
                                                      'revision': _v.Str(_v.NAME_RE)})),
                     'bundle_sha256': _v.Nullable(_v.Sha())}),
    'derived_from_profile': _v.Obj({'profile_id': _v.Str(_v.LID_RE), 'schema': _v.Str(_v.NAME_RE), 'sha256': _v.Sha()}),
    'services': _v.List(SERVICE, 1, 500),
    'dependency_graph': _v.Obj({'source': _v.Enum(*DEP_SOURCES), 'edges': _v.List(EDGE, 0, 5000)}),
    'traffic_plan': _v.Obj({'model': _v.Str(), 'load_profile': _v.Str(_v.NAME_RE),
                            'front_door': _v.Obj({'service': _v.Str(_v.DNS_RE), 'plan_milli_rps': _v.List(_v.Int(1, 3000), 1, 64)}),
                            'targeted_load': _v.List(STREAM, 0, 2)}),
    'telemetry_cadence': _v.Obj({'scrape_interval_s': _v.Num(0, lo_open=True), 'export_step_s': _v.Num(0, lo_open=True),
                                 'measured': _v.Bool(), 'source': _v.Str()},
                                {'histogram_bounds_s': _v.Map(BOUNDS, SERIES_FAMILY_RE, 1, 32)}),   # 1.1: per series family
    'produced_at': _v.Ts(), 'producer': _v.Str(), 'content_sha256': _v.Sha()})
PROFILE_OPTIONAL = {'envelope_evidence': _v.Any(dict), 'notes': _v.List(_v.Str(), 0, 64),
                    'datastores': _v.List(DATASTORE, 1, 256),                                      # 1.1
                    'release_runtime': _v.Ref()}                                                   # 1.2: {schema, sha256}
PROFILE_SPEC = _v.Obj(PROFILE_REQUIRED, PROFILE_OPTIONAL)

NONNEG = _v.List(_v.Num(0), 0, 100000)
COUNTS = _v.Obj({'requests': NONNEG, 'errors': NONNEG})
HIST = _v.Map(_v.Num(0), _v.LE_RE)
SLOT_KEY_RE = re.compile(r'^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?/[A-Za-z0-9][A-Za-z0-9._-]{0,63}$')   # "service/slot"
QUEUE = _v.Obj({'depth': NONNEG, 'consumed': NONNEG, 'handler_s': NONNEG},
               {'arrival_counts': NONNEG, 'handler_mean_s': _v.Num(0)})                            # 1.1: arrivals, handler mean
# 1.1: per-slot series of one segment, keyed "service/slot" (datastore or queue slot of that service).
SLOT_SERIES = _v.Obj({'kind': _v.Enum('datastore', 'queue')},
                     {'ops': NONNEG, 'timeouts': NONNEG, 'latency': HIST, 'latency_windows': _v.List(HIST, 0, 100000),
                      'histogram_bounds_s': BOUNDS, 'depth': NONNEG, 'consumed': NONNEG, 'handler_s': NONNEG,
                      'arrival_counts': NONNEG, 'handler_mean_s': _v.Num(0),
                      'ops_by_kind': _v.Obj({}, {k: NONNEG for k in OP_KINDS})})                    # 1.5 (C-F04)
DESIGN_EFFECT = _v.Obj({'value': _v.Num(0, lo_open=True), 'method': _v.Str()})                  # 1.1
SERVICE_SERIES = _v.Obj({'requests': NONNEG, 'errors': NONNEG}, {'latency': HIST, 'histogram_bounds_s': BOUNDS,   # 1.2
                                                                  'latency_windows': _v.List(HIST, 0, 100000)})     # 1.5 (C-F02)
GATE_A_KEYS = ('rollout_s', 'undo_s', 'crash_to_ready_s', 'pod_churn_per_min', 'kube_state_scrape_gaps_s',
               'harness_check_latency_s')                                                        # 1.5: harness_check_latency_s
GATE_A_SERVICE_KEYS = ('crash_to_ready_s', 'rollout_s', 'undo_s', 'harness_check_latency_s')    # 1.4 (C-F01); 1.5 (C-F06)
GATE_A = _v.Obj({}, dict({k: _v.PVal(_v.Num(0)) for k in GATE_A_KEYS},                           # 1.2
                         per_service=_v.Map(_v.Obj({}, {k: _v.PVal(_v.Num(0)) for k in GATE_A_SERVICE_KEYS}), _v.DNS_RE, 1, 500)))
SEGMENT = _v.Obj({'evidence_id': _v.Str(_v.NAME_RE), 'episode_id': _v.Str(_v.NAME_RE), 'phase': _v.Enum(*PRE_INJECTION_PHASES),
                  'start': _v.Ts(), 'end': _v.Ts(), 'step_s': _v.Num(0, lo_open=True), 'source': _v.Str(), 'sha256': _v.Sha(),
                  'target': COUNTS, 'namespace': COUNTS, 'scrape': _v.Obj({'gaps_s': NONNEG})},
                 {'latency': _v.Map(HIST, WHICH_RE, 1, 3), 'latency_windows': _v.Map(_v.List(HIST, 0, 100000), WHICH_RE, 1, 3),
                  'histogram_bounds_s': _v.Map(_v.List(_v.Num(0, lo_open=True), 1, 256), WHICH_RE, 1, 3),
                  'slot': _v.Obj({'ops': NONNEG}), 'queue': QUEUE,
                  'files_read': _v.Map(_v.Sha(), PATH_RE, 1, 4096),
                  'slots': _v.Map(SLOT_SERIES, SLOT_KEY_RE, 1, 64), 'design_effect': DESIGN_EFFECT,
                  'services': _v.Map(SERVICE_SERIES, _v.DNS_RE, 1, 500)})          # 1.2: per-service series beyond the front door
MEASUREMENT_REQUIRED = {
    'schema': _v.Const(MEASUREMENT_SCHEMA), 'measurement_id': _v.Str(_v.NAME_RE), 'world_profile': _v.Ref(PROFILE_SCHEMA),
    'namespace': _v.Str(_v.DNS_RE),
    'stage': _v.Obj({'kind': _v.Enum(*STAGE_KINDS), 'path': _v.Str(), 'sha256sums_sha256': _v.Sha(), 'sealed_at': _v.Ts()}),
    'exporter': _v.Obj({'tool': _v.Str(), 'sha256': _v.Sha()}), 'measured_at': _v.Ts(), 'segments': _v.List(SEGMENT, 1, 64),
    'content_sha256': _v.Sha()}
MEASUREMENT_OPTIONAL = {'notes': _v.List(_v.Str(), 0, 64), 'gate_a': GATE_A}
MEASUREMENT_SPEC = _v.Obj(MEASUREMENT_REQUIRED, MEASUREMENT_OPTIONAL)
REQUIRED, OPTIONAL, SPEC = PROFILE_REQUIRED, PROFILE_OPTIONAL, PROFILE_SPEC


def v1_view(p):
    """The world-profile.v1 record a v2 profile carries (profile.validate input)."""
    from .. import profile  # lazy: profile.py may import iface later
    v = {k: p[k] for k in V1_KEYS if k in p}
    if 'envelope_evidence' in p:
        v['envelope_evidence'] = p['envelope_evidence']
    v['schema'] = profile.SCHEMA
    return v


def _profile_rules(p, out):
    from .. import profile
    _v.stamp_rule(p, out)
    out.extend('v1 profile: %s' % w for w in profile.validate(v1_view(p)))
    names = [s['name'] for s in p['services']]
    if len(set(names)) != len(names):
        out.append('services: names must be unique')
    fd = [s['name'] for s in p['services'] if s['role'] == 'front_door']
    if len(fd) != 1:
        out.append('services: exactly one front_door service is required (got %s)' % fd)
    elif p['traffic_plan']['front_door']['service'] != fd[0]:
        out.append('traffic_plan.front_door.service: %r is not the front_door service %r' % (p['traffic_plan']['front_door']['service'], fd[0]))
    for i, e in enumerate(p['dependency_graph']['edges']):
        if e['from'] not in names or (e['kind'] != 'datastore' and e['to'] not in names):
            out.append('dependency_graph.edges[%d]: %s -> %s names a service the world does not have' % (i, e['from'], e['to']))
        if e['kind'] != 'sync_http' and e['slot'] is None:
            out.append('dependency_graph.edges[%d]: a %s edge names its slot' % (i, e['kind']))
    w = p['world']
    if w['source'] == 'discovery' and w['environment'] is None:
        out.append('world.environment: a discovered world references its discovery environment record')
    if w['source'] == 'worldgen' and (w['generator'] is None or w['bundle_sha256'] is None):
        out.append('world.generator / world.bundle_sha256: a worldgen world names its generator and bundle')
    if p['derived_from_profile']['profile_id'] != p['profile_id']:
        out.append('derived_from_profile.profile_id: must be the carried profile_id %r' % p['profile_id'])
    _v.targeted_load_rule(p['traffic_plan']['targeted_load'], 'traffic_plan.targeted_load', out,
                          max(p['traffic_plan']['front_door']['plan_milli_rps']), set(names) - set(fd))
    for fam, bb in sorted((p['telemetry_cadence'].get('histogram_bounds_s') or {}).items()):
        if any(y <= x for x, y in zip(bb, bb[1:])):
            out.append('telemetry_cadence.histogram_bounds_s.%s: must be strictly ascending' % fam)
    for i, e in enumerate(p['dependency_graph']['edges']):
        if e['kind'] != 'sync_http' and e.get('amplification_evidence') is not None:
            out.append('dependency_graph.edges[%d].amplification_evidence: a sync_http edge only' % i)
    tags = [('services[%d].technology_hint[%d]' % (i, j), t) for i, sv in enumerate(p['services']) for j, t in enumerate(sv['technology_hint'])]
    tags += [('services[%d].%s[%d].technology' % (i, k, j), d['technology']) for i, sv in enumerate(p['services'])
             for k in ('datastore_slots', 'queue_slots') for j, d in enumerate(sv[k])]
    tags += [('datastores[%d].technology' % i, d['technology']) for i, d in enumerate(p.get('datastores', []))]
    for at, t in tags:
        _tag_rule(t, at, out)
    for i, sv in enumerate(p['services']):
        for j, q in enumerate(sv['queue_slots']):
            if q['role'] != 'consumer' and ('consumer_concurrency' in q or 'consumer_rps' in q):
                out.append('services[%d].queue_slots[%d]: consumer_concurrency / consumer_rps describe a consumer slot only' % (i, j))
    slots = {d['slot']: d['technology'] for sv in p['services'] for d in sv['datastore_slots']}
    ds = [d['name'] for d in p.get('datastores', [])]
    if len(set(ds)) != len(ds):
        out.append('datastores: names must be unique')
    for i, d in enumerate(p.get('datastores', [])):
        if slots.get(d['name']) != d['technology']:
            out.append('datastores[%d]: %s (%s) is not a datastore slot of a service' % (i, d['name'], d['technology']))
        if d.get('lock_timeout_ms') is not None and d['technology'] != 'db.postgres':
            out.append('datastores[%d].lock_timeout_ms: only a db.postgres datastore has a lock timeout' % i)


def _tag_rule(t, at, out):
    if t in TAG_ALIASES:
        out.append('%s: %r is not a canonical technology tag; use %r' % (at, t, TAG_ALIASES[t]))
    elif t not in TECH_TAGS:
        out.append('%s: %r is not a canonical technology tag %s' % (at, t, list(TECH_TAGS)))


QUEUE_CONSERVATION_TOL = 1      # messages (rounding)


def _queue_conservation(q, at, out):
    """1.7: arrival_counts[i] == consumed[i] + depth[i] - depth[i-1] (i >= 1), depth at the end of window i."""
    if not all(k in q for k in ('arrival_counts', 'consumed', 'depth')):
        return
    a, c, d = q['arrival_counts'], q['consumed'], q['depth']
    if not len(a) == len(c) == len(d):
        return
    bad = [i for i in range(1, len(a)) if abs(a[i] - (c[i] + d[i] - d[i - 1])) > QUEUE_CONSERVATION_TOL]
    if bad:
        out.append('%s: arrival_counts[i] != consumed[i] + depth[i] - depth[i-1] (within %d message) at windows %s'
                   % (at, QUEUE_CONSERVATION_TOL, bad))


def _step(h, k):
    """A cumulative le map's count at le k (its value at the largest present le <= k; 0 if none)."""
    kv = _v.le_value(k)
    best = None
    for x in h:
        if _v.le_value(x) <= kv and (best is None or _v.le_value(x) > _v.le_value(best)):
            best = x
    return h[best] if best is not None else 0


def _stepper(h):
    """_step(h, k) for many k: h's (le, count) pairs sorted once and found by bisection, instead of a scan of every key per k.
    The same value as _step: the first key of a repeated le value (dict order), and nothing at or below a NaN le."""
    first = {}
    for x in h:
        v = _v.le_value(x)
        if v == v and v not in first:
            first[v] = h[x]
    les = sorted(first)
    counts = [first[v] for v in les]

    def at(k):
        kv = _v.le_value(k)
        if kv != kv:
            return 0
        i = bisect.bisect_right(les, kv)
        return counts[i - 1] if i else 0
    return at


INF_WINDOW_TOLERANCE = 1        # 1.10 (X-1): +Inf vs requests, per window and over the segment


def _windows_sum(total, windows, at, out, requests=None):
    """1.7: latency_windows sum bucket by bucket to the segment map; each window's +Inf is that window's requests."""
    if not windows or all(not w for w in windows):
        return
    keys = sorted(set(total).union(*windows), key=_v.le_value)
    steps, step_total = [_stepper(w) for w in windows], _stepper(total)
    bad = [k for k in keys if abs(sum(at(k) for at in steps) - step_total(k)) > 1e-9]
    if bad:
        out.append('%s: the windows do not sum to the segment latency map at le %s' % (at, bad))
    if requests is not None:
        if len(requests) != len(windows):
            out.append('%s: one window per requests window (%d windows, %d requests)' % (at, len(windows), len(requests)))
        else:
            tol = INF_WINDOW_TOLERANCE + 1e-9
            off = [j for j, (w, r) in enumerate(zip(windows, requests)) if abs(w.get('+Inf', 0) - r) > tol]
            if off:
                out.append('%s: window +Inf must equal that window\'s requests within %d at windows %s'
                           % (at, INF_WINDOW_TOLERANCE, off))
            if abs(_step(total, '+Inf') - sum(requests)) > tol:
                out.append('%s: the segment +Inf %g and the requests total %g differ by more than %d'
                           % (at, _step(total, '+Inf'), sum(requests), INF_WINDOW_TOLERANCE))


def _queue_lengths(q, at, out):
    n = {k: len(q[k]) for k in ('consumed', 'handler_s', 'arrival_counts') if k in q}
    if len(set(n.values())) > 1:
        out.append('%s: %s must be per-window series of one length' % (at, ' / '.join(sorted(n))))


def _measurement_rules(m, out):
    _v.stamp_rule(m, out)
    for svc, t in sorted(((m.get('gate_a') or {}).get('per_service') or {}).items()):
        if not t:
            out.append('gate_a.per_service.%s: names at least one of %s' % (svc, list(GATE_A_SERVICE_KEYS)))
    ids = [s['evidence_id'] for s in m['segments']]
    if len(set(ids)) != len(ids):
        out.append('segments: evidence_id must be unique')
    t_meas = _v.ts_epoch(m['measured_at'])
    for i, s in enumerate(m['segments']):
        at = 'segments[%d]' % i
        a, b = _v.ts_epoch(s['start']), _v.ts_epoch(s['end'])
        if b <= a:
            out.append('%s: end <= start' % at)
        if b > t_meas:
            out.append('%s: ends after measured_at' % at)
        series = [(which, s[which]) for which in ('target', 'namespace')]
        series += [('services.%s' % k, v) for k, v in sorted((s.get('services') or {}).items())]
        for which, sr in series:
            r, e = sr['requests'], sr['errors']
            if len(r) != len(e):
                out.append('%s.%s: requests and errors must be per-window series of one length' % (at, which))
            elif any(x > y for x, y in zip(e, r)):
                out.append('%s.%s: errors exceed requests in a window' % (at, which))
        if 'queue' in s:
            _queue_lengths(s['queue'], '%s.queue' % at, out)
            _queue_conservation(s['queue'], '%s.queue' % at, out)
        for key, ss in sorted((s.get('slots') or {}).items()):
            sat = '%s.slots.%s' % (at, key)
            q = {k for k in ('depth', 'consumed', 'handler_s', 'arrival_counts', 'handler_mean_s') if k in ss}
            d = {k for k in ('ops', 'timeouts', 'ops_by_kind') if k in ss}
            if (ss['kind'] == 'datastore' and q) or (ss['kind'] == 'queue' and d):
                out.append('%s: a %s slot carries no %s series' % (sat, ss['kind'], sorted(q if ss['kind'] == 'datastore' else d)))
            if ss['kind'] == 'queue':
                _queue_lengths({k: ss.get(k, []) for k in ('consumed', 'handler_s', 'arrival_counts') if k in ss}, sat, out)
                _queue_conservation(ss, sat, out)
            if 'ops' in ss and 'timeouts' in ss and (len(ss['ops']) != len(ss['timeouts']) or
                                                     any(x > y for x, y in zip(ss['timeouts'], ss['ops']))):
                out.append('%s: timeouts must be a per-window series of the ops length, never above ops' % sat)
            if 'ops_by_kind' in ss:
                obk = ss['ops_by_kind']
                if not obk or 'ops' not in ss:
                    out.append('%s.ops_by_kind: splits the slot ops (needs ops and at least one kind)' % sat)
                elif any(len(v) != len(ss['ops']) for v in obk.values()):
                    out.append('%s.ops_by_kind: every kind series has the ops length' % sat)
                else:
                    bad = [j for j, n in enumerate(ss['ops']) if abs(sum(v[j] for v in obk.values()) - n) > 1e-9]
                    if bad:
                        out.append('%s.ops_by_kind: the kinds do not sum to ops in windows %s' % (sat, bad))
            if 'latency' in ss:
                bb = ss.get('histogram_bounds_s')
                if bb is None:
                    out.append('%s.histogram_bounds_s: is required with latency (histogram resolution)' % sat)
                elif any(y <= x for x, y in zip(bb, bb[1:])) or [k for k in ss['latency'] if k != '+Inf' and float(k) not in bb]:
                    out.append('%s.latency: buckets must be in strictly ascending histogram_bounds_s' % sat)
                else:
                    _v.cumulative_rule(ss['latency'], '%s.latency' % sat, out)
            for j, h in enumerate(ss.get('latency_windows') or []):
                if h:
                    _v.cumulative_rule(h, '%s.latency_windows[%d]' % (sat, j), out)
            if 'latency' in ss:
                _windows_sum(ss['latency'], ss.get('latency_windows'), '%s.latency_windows' % sat, out)
        bounds = s.get('histogram_bounds_s') or {}
        for which, h in sorted((s.get('latency') or {}).items()):
            bb = bounds.get(which)
            if bb is None:
                out.append('%s.histogram_bounds_s.%s: is required with latency.%s (histogram resolution)' % (at, which, which))
                continue
            if any(y <= x for x, y in zip(bb, bb[1:])):
                out.append('%s.histogram_bounds_s.%s: must be strictly ascending' % (at, which))
            _v.cumulative_rule(h, '%s.latency.%s' % (at, which), out, bb)
        for which, ws in sorted((s.get('latency_windows') or {}).items()):
            for j, h in enumerate(ws):
                if h:
                    _v.cumulative_rule(h, '%s.latency_windows.%s[%d]' % (at, which, j), out)
            if which in (s.get('latency') or {}):
                req = s[which]['requests'] if which in ('target', 'namespace') else None
                _windows_sum(s['latency'][which], ws, '%s.latency_windows.%s' % (at, which), out, req)
        for svc, sr in sorted((s.get('services') or {}).items()):
            if 'latency' in sr:
                bb = sr.get('histogram_bounds_s')
                if bb is None:
                    out.append('%s.services.%s.histogram_bounds_s: is required with latency (histogram resolution)' % (at, svc))
                elif any(y <= x for x, y in zip(bb, bb[1:])):
                    out.append('%s.services.%s.histogram_bounds_s: must be strictly ascending' % (at, svc))
                else:
                    _v.cumulative_rule(sr['latency'], '%s.services.%s.latency' % (at, svc), out, bb)
            if sr.get('latency_windows'):
                bb = sr.get('histogram_bounds_s')
                if bb is None:
                    out.append('%s.services.%s.histogram_bounds_s: is required with latency_windows (histogram resolution)' % (at, svc))
                else:
                    for j, h in enumerate(sr['latency_windows']):
                        if h:
                            _v.cumulative_rule(h, '%s.services.%s.latency_windows[%d]' % (at, svc, j), out, bb)
                if 'latency' in sr:
                    _windows_sum(sr['latency'], sr['latency_windows'], '%s.services.%s.latency_windows' % (at, svc), out,
                                 sr['requests'])
        if 'files_read' in s and s['sha256'] != common.sha256_obj(s['files_read']):
            out.append('%s.sha256: is not the sha256 of files_read' % at)


# 1.5 (C-F02): amplification-evidence.v1, the record a world-profile edge's amplification_evidence reference names.
CI_VALUE = _v.Obj({'value': _v.Num(0), 'ci_lo': _v.Num(0), 'ci_hi': _v.Num(0)})
AMPLIFICATION_REQUIRED = {
    'schema': _v.Const(AMPLIFICATION_SCHEMA), 'edge': _v.Obj({'from': _v.Str(_v.DNS_RE), 'to': _v.Str(_v.DNS_RE)}),
    'method': _v.Str(), 'measured': _v.Obj({'ops_per_request': CI_VALUE, 'retries': CI_VALUE}),
    'evidence_ids': _v.List(_v.Str(_v.NAME_RE), 1, 256), 'segment_ref': _v.Obj({'schema': _v.Str(_v.NAME_RE), 'sha256': _v.Sha()}),
    'at': _v.Ts(), 'content_sha256': _v.Sha()}
AMPLIFICATION_SPEC = _v.Obj(AMPLIFICATION_REQUIRED, {})


def _amplification_rules(a, out):
    _v.stamp_rule(a, out)
    if a['edge']['from'] == a['edge']['to']:
        out.append('edge: from and to must be different services')
    for k in ('ops_per_request', 'retries'):
        m = a['measured'][k]
        if not m['ci_lo'] <= m['value'] <= m['ci_hi']:
            out.append('measured.%s: must satisfy ci_lo <= value <= ci_hi' % k)
    if len(set(a['evidence_ids'])) != len(a['evidence_ids']):
        out.append('evidence_ids: must be unique')


def validate_amplification(obj):
    return _v.run(AMPLIFICATION_SPEC, obj, _amplification_rules)


def example_amplification():
    """The frontdoor -> svc-orders evidence the example profile edge references. segment_ref is illustrative: the profiling segment
    record it names is not built here (a measurement references its profile, so building it would close a hash cycle)."""
    return common.stamp({
        'schema': AMPLIFICATION_SCHEMA, 'edge': {'from': 'frontdoor', 'to': 'svc-orders'},
        'method': 'ratio of increase(downstream_calls_total{from=frontdoor,to=svc-orders}) to front-door requests per window; '
                  'retries from the retried-call counter; 95 % CI by batch means over the profiling segment',
        'measured': {'ops_per_request': {'value': 1.0, 'ci_lo': 0.97, 'ci_hi': 1.03},
                     'retries': {'value': 0.01, 'ci_lo': 0.0, 'ci_hi': 0.03}},
        'evidence_ids': ['small-sparse-s4711/profiling#edges'],
        'segment_ref': {'schema': MEASUREMENT_SCHEMA, 'sha256': '7' * 64},
        'at': '2026-11-04T08:50:00Z'})


def validate_profile(obj):
    return _v.run(PROFILE_SPEC, obj, _profile_rules)


def validate_measurement(obj):
    return _v.run(MEASUREMENT_SPEC, obj, _measurement_rules)


def validate(obj):
    if isinstance(obj, dict) and obj.get('schema') == MEASUREMENT_SCHEMA:
        return validate_measurement(obj)
    if isinstance(obj, dict) and obj.get('schema') == AMPLIFICATION_SCHEMA:
        return validate_amplification(obj)
    return validate_profile(obj)


def example_profile():
    from .. import profile
    base = profile.builtin_profiles()['small-sparse']
    rec = {k: base[k] for k in V1_KEYS}
    rec['envelope_evidence'] = base['envelope_evidence']
    rec.update({
        'schema': PROFILE_SCHEMA,
        'world': {'world_id': 'small-sparse-s4711', 'source': 'worldgen', 'namespace': 'arena-ep-0123456789abcdef0123',
                  'environment': None, 'generator': {'kind': 'arena-worldgen', 'regime': 'small_sparse', 'seed': 4711,
                                                     'revision': '938618d'},
                  'bundle_sha256': '1' * 64},
        'derived_from_profile': {'profile_id': base['profile_id'], 'schema': base['schema'], 'sha256': profile.profile_sha256(base)},
        'services': [
            {'name': 'frontdoor', 'kind': 'deployment', 'replicas': 1, 'role': 'front_door', 'technology_hint': [],
             'datastore_slots': [], 'queue_slots': []},
            {'name': 'svc-orders', 'kind': 'deployment', 'replicas': 1, 'role': 'service', 'technology_hint': ['db.postgres'],
             'datastore_slots': [{'slot': 'pg-main', 'technology': 'db.postgres'}], 'queue_slots': [],
             'runtime_control': {'value': True, 'provenance': 'MEASURED', 'source': 'arena-node runtime control endpoint probed at discovery'}},
            {'name': 'svc-worker', 'kind': 'deployment', 'replicas': 1, 'role': 'service', 'technology_hint': ['queue.kafka'],
             'datastore_slots': [], 'queue_slots': [{
                 'slot': 'orders-q', 'technology': 'queue.kafka', 'role': 'consumer',
                 'consumer_concurrency': {'value': 1, 'provenance': 'ESTIMATE',
                                          'source': 'worldgen async_provider.go: generated ConsumerConfig.Concurrency is 1'},
                 'consumer_rps': {'value': 50.0, 'provenance': 'MEASURED',
                                  'source': '1 / consume duration mean of the Gate-A export (queue_consume_duration_seconds)'}}]}],
        'dependency_graph': {'source': 'declared', 'edges': [
            {'from': 'frontdoor', 'to': 'svc-orders', 'kind': 'sync_http', 'slot': None, 'timeout_ms': 1000,
             'amplification_evidence': _v.ref(example_amplification(),
                                              path='evidence/small-sparse-s4711/frontdoor-svc-orders.json'),   # 1.5: the I1 record
             'retries': {'value': 1, 'provenance': 'DECLARED', 'source': 'worldgen service config retry_budget'},
             'ops_per_request': {'value': 1.0, 'provenance': 'MEASURED', 'source': 'Gate-A downstream_calls_total / front-door requests'}},
            {'from': 'svc-orders', 'to': 'pg-main', 'kind': 'datastore', 'slot': 'pg-main'},
            {'from': 'svc-orders', 'to': 'svc-worker', 'kind': 'async_queue', 'slot': 'orders-q'}]},
        'traffic_plan': {'model': 'open_loop_poisson', 'load_profile': 'factory-v4-healthy',
                         'front_door': {'service': 'frontdoor', 'plan_milli_rps': [1500]},
                         'targeted_load': [{'service': 'svc-orders', 'milli_rps': 500}]},
        'telemetry_cadence': {'scrape_interval_s': 5, 'export_step_s': 5, 'measured': True,
                              'source': 'median real scrape gap of the Gate-A export (SCRAPE-TIMESTAMPS)',
                              'histogram_bounds_s': {'http_request_duration_seconds': [0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0,
                                                                                       2.5, 5.0, 10.0],
                                                     'datastore_duration_seconds': [0.001, 0.005, 0.01, 0.05, 0.1, 0.25, 0.5, 1.0]}},
        'datastores': [{'name': 'pg-main', 'technology': 'db.postgres', 'lock_timeout_ms': 500}],
        'release_runtime': {'schema': 'odys.factory.v2.release-runtime.v1', 'sha256': '6' * 64, 'id': 'r3'},
        'produced_at': '2026-11-04T09:00:00Z', 'producer': 'ops/factory/v2/world_planner.py'})
    return common.stamp(rec)


def example_measurement():
    files = {'prometheus-export/http_requests_total.json': '2' * 64,
             'prometheus-export/http_request_duration_seconds_bucket.json': '3' * 64,
             'prometheus-export/SCRAPE-TIMESTAMPS.json': '4' * 64}
    seg = {'evidence_id': 'small-sparse-s4711/gate-a#healthy', 'episode_id': 'ep-gatea-0123456789abcd', 'phase': 'healthy_episode',
           'start': '2026-11-04T09:10:00Z', 'end': '2026-11-04T09:11:00Z', 'step_s': 15, 'source': 'sealed Gate-A stage export',
           'sha256': common.sha256_obj(files), 'files_read': files,
           'target': {'requests': [7, 8, 7, 8], 'errors': [0, 0, 0, 0]},
           'namespace': {'requests': [40, 42, 41, 39], 'errors': [0, 1, 0, 0]},
           'latency': {'target': {'0.05': 20, '0.1': 29, '0.25': 30, '+Inf': 30}},   # CUMULATIVE
           'histogram_bounds_s': {'target': [0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0]},
           'scrape': {'gaps_s': [5.0, 5.0, 5.1, 4.9]},
           'slots': {'svc-orders/pg-main': {'kind': 'datastore', 'ops': [12, 11, 12, 13], 'timeouts': [0, 0, 0, 0],
                                            'ops_by_kind': {'query': [8, 7, 8, 9], 'update': [3, 3, 3, 3], 'insert': [1, 1, 1, 1]},
                                            'latency': {'0.005': 30, '0.01': 45, '0.05': 48, '+Inf': 48},   # CUMULATIVE
                                            'histogram_bounds_s': [0.001, 0.005, 0.01, 0.05, 0.1, 0.25, 0.5, 1.0]},
                     'svc-worker/orders-q': {'kind': 'queue', 'depth': [0, 1, 0, 0], 'consumed': [6, 7, 6, 6],
                                             'handler_s': [0.12, 0.14, 0.12, 0.12], 'arrival_counts': [6, 8, 5, 6],
                                             'handler_mean_s': 0.02}},
           'services': {'svc-orders': {'requests': [7, 8, 7, 8], 'errors': [0, 0, 0, 0],
                                       'latency': {'0.05': 20, '0.1': 29, '0.25': 30, '+Inf': 30},
                                       'latency_windows': [{'0.05': 5, '0.1': 7, '+Inf': 7}, {'0.05': 5, '0.1': 8, '+Inf': 8},
                                                           {'0.05': 5, '0.1': 7, '+Inf': 7}, {'0.05': 5, '0.1': 7, '0.25': 8, '+Inf': 8}],
                                       'histogram_bounds_s': [0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0]},
                        'svc-worker': {'requests': [6, 7, 6, 6], 'errors': [0, 0, 1, 0]}},
           'design_effect': {'value': 1.4, 'method': 'integrated autocorrelation time of the per-window target counts '
                                                     '(initial positive sequence)'}}
    rec = {'schema': MEASUREMENT_SCHEMA, 'measurement_id': 'small-sparse-s4711-gate-a',
           'world_profile': _v.ref(example_profile()), 'namespace': 'arena-ep-0123456789abcdef0123',
           'stage': {'kind': 'gate_a', 'path': 'stages/small-sparse-s4711/gate-a', 'sha256sums_sha256': '5' * 64,
                     'sealed_at': '2026-11-04T09:12:00Z'},
           'exporter': {'tool': 'ops/factory/v2/measure_export.py', 'sha256': '6' * 64},
           'measured_at': '2026-11-04T09:13:00Z', 'segments': [seg],
           'gate_a': {'rollout_s': {'value': 42.0, 'provenance': 'MEASURED', 'source': 'Gate-A rollout of svc-orders (kube events)'},
                      'crash_to_ready_s': {'value': 11.5, 'provenance': 'MEASURED', 'source': 'Gate-A pod delete -> replacement Ready'},
                      'pod_churn_per_min': {'value': 0.0, 'provenance': 'MEASURED', 'source': 'healthy Gate-A segment pod events'},
                      'kube_state_scrape_gaps_s': {'value': 5.0, 'provenance': 'MEASURED',
                                                   'source': 'max kube_state scrape gap over the healthy Gate-A segment (upper bound)'},
                      'harness_check_latency_s': {'value': 3.2, 'provenance': 'MEASURED',
                                                  'source': 'max issue -> verdict time of the Gate-A recovery checks (upper bound)'},
                      'per_service': {'svc-orders': {
                          'crash_to_ready_s': {'value': 11.5, 'provenance': 'MEASURED', 'source': 'Gate-A pod delete -> replacement Ready'},
                          'rollout_s': {'value': 42.0, 'provenance': 'MEASURED', 'source': 'Gate-A rollout of svc-orders (kube events)'}}}}}
    return common.stamp(rec)


example = example_profile
EXAMPLES = {PROFILE_SCHEMA: example_profile, MEASUREMENT_SCHEMA: example_measurement, AMPLIFICATION_SCHEMA: example_amplification}
SPECS = {PROFILE_SCHEMA: PROFILE_SPEC, MEASUREMENT_SCHEMA: MEASUREMENT_SPEC, AMPLIFICATION_SCHEMA: AMPLIFICATION_SPEC}
