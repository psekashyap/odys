"""Shared fixture worlds for the family tests (Family Lead, C0). Three SYNTHETIC worlds, deterministic, never evidence:

  small   small_sparse regime: 8 workloads (5 services + Redis, PostgreSQL, Kafka), one Kafka queue, scrape 15 s
  large   large_dense regime: 46 workloads (40 services x 2-3 replicas + Redis, 2 PostgreSQL with lock_timeout_ms 500, MinIO, Kafka,
          RabbitMQ), 3 queues, targeted load on svc-017
  unseen  a non-preset topology (profile topology class 'custom', not a worldgen regime, no svc-NNN names): a fan-in diamond with
          PostgreSQL (lock_timeout_ms 400), MinIO and a RabbitMQ work queue; no Redis, no Kafka; scrape 30 s with a 60 s gap

Each file (worlds/<name>.json) holds
  profile      a world-profile.v1 document (profile.validate == []): a builtin profile copy (envelope_evidence dropped) or, for
               unseen, a custom one
  world        the concrete world: services [{name, workload_kind, replicas, technology, role, rps, median_latency_s}], edges
               [{caller, callee, kind sync|async, rps}], datastores [{name, kind, users, lock_timeout_ms}], queues [{name, provider,
               broker, producer, consumer, arrival_rps, consumer_rps}], traffic (front door, targeted load, ingress / internal
               ceilings, milli-rps), telemetry (scrape_interval_s, observed_gaps_s, signals)
  measurement  {'segments': [the pre-injection healthy segment: per-service requests / errors / latency histogram with bucket
               bounds; per-queue arrived / consumed / depth; scrape interval and gaps; its sha256]}
  world_sha256 common.sha256_obj(world)

With iface frozen (factory-v2-gen e5116be) the I1 views are derived from these files by the C3 world planner:
  world_profile(name)      I1 world-profile.v2 (iface.world.validate_profile == []): world_planner.to_world_profile of the fixture
                           topology under its overrides; small / large carry a synthetic worldgen identity (regime label, bundle =
                           world_sha256), unseen is source 'discovery' (a non-preset graph)
  world_overrides(name)    arena.worldgen.world-overrides.v1 or None (large: targeted load svc-017 400 milli-rps + lock_timeout_ms
                           500 on both PostgreSQL; unseen: lock_timeout_ms 400 on pg-main; small: none). I1 has no lock_timeout
                           field: a family that needs it (F04) reads it here (request to the lead: carry it in I1 or the I3 input)
  world_measurement(name)  I1 world-measurement.v1 rev 1.2 (iface.world.validate_measurement == []): ONE healthy segment with
                           the front door as `target`, the namespace totals, CUMULATIVE `le` latency maps ('+Inf' = total)
                           with histogram_bounds_s, scrape gaps; `services {svc}` for every service beyond the front door and
                           `slots {"svc/slot"}` for every datastore user (ops, timeouts, latency) and queue producer / consumer
                           (depth, consumed, handler_s, arrival_counts) - never an evidence_id suffix
load(name) still returns the raw fixture document. Families never edit these files; a fixture change is requested from the Family
Lead. Per-family extra fixtures belong in tests/fixtures/families/fNN/.
"""
import copy
import json
import math
import os
import random
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
OPS_FACTORY = os.path.dirname(os.path.dirname(os.path.dirname(HERE)))
if OPS_FACTORY not in sys.path:
    sys.path.insert(0, OPS_FACTORY)
from v2 import common, profile as prof, world_planner as wpl  # noqa: E402

WORLDS_DIR = os.path.join(HERE, 'worlds')
NAMES = ('small', 'large', 'unseen')
SCHEMA = 'odys.factory.v2.tests.family-fixture-world.v1'
_CACHE = {}


# The raw per-service healthy totals are GENERATED from the world (MINOR-11): requests = round(rps x 300 s), errors at a fixed small
# per-service rate, a lognormal (sigma 0.6) latency histogram at the declared median on the arena buckets, queue arrivals =
# round(arrival_rps x 300 s). Deterministic (the JSON files carry only the world; this is the one source of the segment).
RAW_BOUNDS = [0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0]
RAW_DUR_S = 300


def _raw_hist(n, median_s):
    def cdf(x):
        return 0.5 * (1 + math.erf(math.log(x / median_s) / (0.6 * math.sqrt(2))))
    cum = [int(round(n * cdf(b))) for b in RAW_BOUNDS]
    counts, prev = [], 0
    for c in cum:
        counts.append(c - prev)
        prev = c
    counts.append(n - prev)
    return {'bounds_s': list(RAW_BOUNDS), 'counts': counts, 'total': n}


def generate_segment(world):
    """The raw healthy segment of a fixture world (per-service totals, latency histograms, queue arrivals), generated."""
    svc = {}
    for i, sv in enumerate(world['services']):
        n = int(round(sv['rps'] * RAW_DUR_S))
        svc[sv['name']] = {'requests': n, 'errors': int(n * (0.001 + 0.0005 * (i % 3))), 'latency': _raw_hist(n, sv['median_latency_s'])}
    q = {}
    for x in world['queues']:
        arrived = int(round(x['arrival_rps'] * RAW_DUR_S))
        q[x['name']] = {'arrived': arrived}
    seg = {'segment': 'healthy', 'stage': 'gate-a', 'duration_s': RAW_DUR_S, 'services': svc, 'queues': q,
           'scrape': {'interval_s': world['telemetry']['scrape_interval_s'], 'gaps_s': world['telemetry']['observed_gaps_s']}}
    seg['sha256'] = common.sha256_obj(seg)
    return seg


def problems(doc):
    """[] when a fixture world is intact (schema, profile valid, world and segment sha256 recomputed); otherwise the reasons."""
    why = []
    if not isinstance(doc, dict) or doc.get('schema') != SCHEMA:
        return ['not a %s document' % SCHEMA]
    why += ['profile: ' + x for x in prof.validate(doc.get('profile'))]
    if common.sha256_obj(doc.get('world')) != doc.get('world_sha256'):
        why.append('world_sha256 does not match the world')
    for seg in (doc.get('measurement') or {}).get('segments') or []:
        body = {k: v for k, v in seg.items() if k != 'sha256'}
        if common.sha256_obj(body) != seg.get('sha256'):
            why.append('segment %s sha256 does not match' % seg.get('segment'))
    return why


def load(name):
    """A deep copy of fixture world `name` (small | large | unseen), verified (ValueError when damaged)."""
    if name in EXTRA:
        doc = load(EXTRA[name])
        doc['fixture_id'] = name
        for q in doc['world']['queues']:
            q['arrival_pattern'] = {'kind': 'batch', 'period_windows': 4}   # every 4th window carries the arrivals of four
        doc['world_sha256'] = common.sha256_obj(doc['world'])
        return doc
    if name not in NAMES:
        raise KeyError('unknown fixture world %r (%s)' % (name, ', '.join(NAMES + tuple(EXTRA))))
    if name not in _CACHE:
        with open(os.path.join(WORLDS_DIR, name + '.json')) as fh:
            doc = json.load(fh)
        doc['measurement'] = {'segments': [generate_segment(doc['world'])], 'generated': 'worlds.generate_segment (MINOR-11)'}
        why = problems(doc)
        if why:
            raise ValueError('fixture world %s: %s' % (name, '; '.join(why)))
        _CACHE[name] = doc
    return copy.deepcopy(_CACHE[name])


def all_worlds():
    return {n: load(n) for n in NAMES}


# lead dating ruling: discovery (profile) < measurement segment < seal; MEASURED values dated <= the seal
PRODUCED_AT = '2026-11-03T23:40:00Z'   # discovery / planning of the world profile
GATE_A_AT = '2026-11-03T23:48:00Z'     # the Gate-A stage of the same world (MEASURED gate_a values)
SEGMENT = ('2026-11-03T23:50:00Z', '2026-11-03T23:55:00Z')   # the healthy pre-injection segment
SEALED_AT = '2026-11-03T23:56:00Z'     # stage seal
MEASURED_AT = '2026-11-03T23:58:00Z'   # export of the sealed stage
EXTRA = {'unseen-bursty': 'unseen'}
# SYNTHETIC release-runtime ref of the worldgen fixture worlds (I1 1.2 profile.release_runtime); a discovered world has none
RELEASE_RUNTIME = {'schema': 'odys.factory.v2.release-runtime.v1', 'id': 'fixture-r2',
                   'sha256': common.sha256_obj({'fixture': 'release runtime of the SYNTHETIC worldgen worlds', 'release': '938618dea665'})}    # extra fixture worlds (not in NAMES): batch arrivals on the unseen RabbitMQ queue (D > 1)
# SYNTHETIC Gate-A timings per world (crash_to_ready_s, pod_churn_per_min, rollout_s, undo_s); kube_state gaps = max measured gap
GATE_A = {'small': (9.5, 0.02, 28.0, 24.0), 'large': (14.0, 0.06, 41.0, 35.0), 'unseen': (11.0, 0.03, 33.0, 29.0)}
HARNESS_CHECK_S = {'small': 2.5, 'large': 4.0, 'unseen': 3.0}   # SYNTHETIC measured upper bound of one recovery check (iface 1.5)
# SYNTHETIC datastore op mix (iface 1.5 slots[*].ops_by_kind): the update / insert share of each kind's ops (the rest is query);
# postgres 0.5 = the worldgen order-path mix C-F04 reads as update_share
OP_MIX = {'postgres': ('update', 0.5), 'redis': ('update', 0.2), 'minio': ('insert', 0.3)}


def world_overrides(name):
    """The fixture's arena.worldgen.world-overrides.v1 document, or None."""
    w = load(name)['world']
    ov = {}
    tl = [{'service': k, 'milli_rps': v} for k, v in sorted(w['traffic']['targeted_load_milli_rps'].items())]
    if tl:
        ov['targeted_load'] = tl
    lt = [{'datastore': d['name'], 'lock_timeout_ms': d['lock_timeout_ms']} for d in sorted(w['datastores'], key=lambda d: d['name'])
          if d['kind'] == 'postgres' and d.get('lock_timeout_ms')]
    if lt:
        ov['lock_timeouts'] = lt
    return dict({'schema': wpl.ix.OVERRIDES_SCHEMA}, **ov) if ov else None


def world_profile(name):
    """The I1 world-profile.v2 of fixture `name`: requirements(world_profile(n), world_measurement(n), world_overrides(n))."""
    doc = load(name)
    ov = world_overrides(name) or {}
    regime = doc['world']['regime']
    gen = {'kind': 'arena-worldgen', 'regime': regime, 'seed': 0, 'revision': '938618d'} if regime else None
    topo = dict(doc['world'], source='SYNTHETIC fixture tests/families/worlds/%s.json' % EXTRA.get(name, name))
    wp = wpl.to_world_profile(topo, doc['profile'], 'fixture-' + name, 'arena-fixture-' + name, PRODUCED_AT,
                              {k: v for k, v in ov.items() if k != 'schema'}, gen, doc['world_sha256'] if gen else None,
                              producer='ops/factory/v2/tests/families/worlds.py (SYNTHETIC fixture)',
                              release_runtime=RELEASE_RUNTIME if gen else None)
    why = wpl.iw.validate_profile(wp)
    if why:
        raise ValueError('fixture world %s: I1 profile: %s' % (name, '; '.join(why)))
    return wp


def _cumulative(counts):
    """Per-bucket counts -> CUMULATIVE `le` counts (Prometheus / derive / I1 convention, iface revision 1.2): '+Inf' = total."""
    out, c = [], 0
    for x in counts:
        c += x
        out.append(c)
    return out


_SALT = {}


def _lag1(x):
    m = sum(x) / float(len(x))
    d = [v - m for v in x]
    v = sum(e * e for e in d)
    return sum(a * b for a, b in zip(d, d[1:])) / v if v else 0.0


def world_measurement(name):
    """The I1 world-measurement.v1 of fixture `name`. The window draws use the first seed salt (0, 1, ...) whose target,
    namespace and per-service request series all have |lag-1 autocorrelation| <= 2 / sqrt(n windows): a SYNTHETIC fixture must not
    inject window memory (or anti-memory) by sampling chance either; the salt is deterministic."""
    if name not in _SALT:
        for salt in range(64):
            _SALT[name] = salt
            m = _world_measurement(name)
            s0 = m['segments'][0]
            series = [s0['target']['requests'], s0['namespace']['requests']] + [v['requests'] for v in (s0.get('services') or {}).values()]
            if all(abs(_lag1(x)) <= 2.0 / len(x) ** 0.5 for x in series if sum(x)):
                return m
        raise ValueError('fixture world %s: no window seed salt < 64 passes the memory screen' % name)
    return _world_measurement(name)


def _world_measurement(name):
    """The I1 world-measurement.v1 of fixture `name` (SYNTHETIC healthy segment, never evidence)."""
    doc = load(name)
    wp = world_profile(name)
    seg = segment(doc)
    step = doc['world']['telemetry']['scrape_interval_s']
    n = int(seg['duration_s'] // step)

    draws = [0]
    salt = _SALT.get(name, 0)

    def split(total):
        """total over the n windows as a fixed-seed multinomial (uniform cells: independent Poisson-like window counts, no fake
        window memory in either direction; C-F02 / C-F06: a 23-then-22 step read as an autocorrelation time of 6.5, an alternating
        spread reads as anti-memory). Deterministic: the seed is the world name and the draw index."""
        draws[0] += 1
        rng = random.Random('fixture-windows|%s|%d|%d' % (name, salt, draws[0]))
        out = [0] * n
        for _ in range(int(total)):
            out[rng.randrange(n)] += 1
        return out
    fd = wp['traffic_plan']['front_door']['service']
    ft = seg['services'][fd]
    bounds = ft['latency']['bounds_s']
    keys = [repr(b) if b != int(b) else '%.1f' % b for b in bounds] + ['+Inf']

    def own(counts, total):
        """counts scaled to `total` observations (largest remainder): a series' own histogram, never a copy of another's."""
        tot = sum(counts) or 1
        raw = [c * float(total) / tot for c in counts]
        out = [int(x) for x in raw]
        for i in sorted(range(len(raw)), key=lambda i: (out[i] - raw[i], i))[:int(total) - sum(out)]:
            out[i] += 1
        return out

    def windows(counts, per_window, tag):
        """Per-window CUMULATIVE le maps (iface 1.5 latency_windows) that sum EXACTLY, bucket by bucket, to the segment histogram
        `counts` and window by window to per_window (iface 1.7): the segment's observations, labelled by bucket, are shuffled with a
        fixed seed and cut into the windows (hypergeometric, i.e. multinomial-like dispersion; C-F02: the scaled copies were
        under-dispersed and did not sum to the segment)."""
        assert sum(per_window) == sum(counts), (tag, sum(per_window), sum(counts))
        rng = random.Random('fixture-hist|%s|%d|%s' % (name, salt, tag))
        obs = [i for i, c in enumerate(counts) for _ in range(c)]
        rng.shuffle(obs)
        out, k = [], 0
        for r in per_window:
            cell = [0] * len(counts)
            for i in obs[k:k + r]:
                cell[i] += 1
            k += r
            out.append(cell)
        return out

    def cum_maps(cells):
        return [dict(zip(keys, _cumulative(c))) for c in cells]
    apps = [x['name'] for x in wp['services']]          # the HTTP-serving workloads (datastores / brokers are slots, not services)
    req_w = {a: split(seg['services'][a]['requests']) for a in apps}
    err_w = {a: split(seg['services'][a]['errors']) for a in apps}
    cells = {a: windows(seg['services'][a]['latency']['counts'], req_w[a], a) for a in apps}
    ns_req = [sum(x) for x in zip(*[req_w[a] for a in apps])]
    ns_err = [sum(x) for x in zip(*[err_w[a] for a in apps])]
    ns_counts = [sum(c) for c in zip(*[seg['services'][a]['latency']['counts'] for a in apps])]
    ns_cells = [[sum(c) for c in zip(*[cells[a][i] for a in apps])] for i in range(n)]
    s = {'evidence_id': 'fixture-%s/healthy' % name, 'episode_id': 'ep-fixture-%s' % name, 'phase': 'healthy_episode',
         'start': SEGMENT[0], 'end': SEGMENT[1], 'step_s': step, 'source': 'SYNTHETIC fixture (tests/families/worlds)',
         'target': {'requests': req_w[fd], 'errors': err_w[fd]},
         'namespace': {'requests': ns_req, 'errors': ns_err},
         'latency': {'target': dict(zip(keys, _cumulative(ft['latency']['counts']))),
                     'namespace': dict(zip(keys, _cumulative(ns_counts)))},
         'histogram_bounds_s': {'target': list(bounds), 'namespace': list(bounds)},
         'latency_windows': {'target': cum_maps(cells[fd]), 'namespace': cum_maps(ns_cells)},
         'scrape': {'gaps_s': [float(g) for g in seg['scrape']['gaps_s']]}}
    # I1 rev 1.2: per-service series (segment.services) for every service beyond the front door, per-slot series
    # (segment.slots "service/slot") for every datastore user and queue producer / consumer; latency maps CUMULATIVE.
    svcs = {}
    for sv in wp['services']:
        if sv['role'] == 'front_door':
            continue
        sm = seg['services'][sv['name']]
        svcs[sv['name']] = {'requests': req_w[sv['name']], 'errors': err_w[sv['name']],
                            'latency': dict(zip(keys, _cumulative(sm['latency']['counts']))), 'histogram_bounds_s': list(bounds),
                            'latency_windows': cum_maps(cells[sv['name']])}
    if svcs:
        s['services'] = svcs
    slots = {}
    for d in doc['world']['datastores']:
        dm = seg['services'][d['name']]
        opr = float(d.get('ops_per_request', 1.0))
        for u in d['users']:
            ops = int(round(seg['services'][u]['requests'] * opr))   # the user's own slot ops: its requests x ops_per_request
            ow = split(ops)
            kind, share = OP_MIX[d['kind']]
            mix = random.Random('fixture-opmix|%s|%d|%s|%s' % (name, salt, u, d['name']))   # MINOR-11: a binomial draw per window
            other = [sum(1 for _ in range(x) if mix.random() < share) for x in ow]
            slots['%s/%s' % (u, d['name'])] = {'kind': 'datastore', 'ops': ow, 'timeouts': [0] * n,
                                               'latency': dict(zip(keys, _cumulative(own(dm['latency']['counts'], ops)))),
                                               'histogram_bounds_s': list(bounds),
                                               'ops_by_kind': {'query': [x - y for x, y in zip(ow, other)], kind: other}}
    for q in doc['world']['queues']:
        qm = seg['queues'][q['name']]
        h = 1.0 / q['consumer_rps']
        arrivals = split(qm['arrived'])
        if (q.get('arrival_pattern') or {}).get('kind') == 'batch':   # batch arrivals: D > 1 (M-7 null-model validation)
            k = q['arrival_pattern']['period_windows']
            tot = sum(arrivals)
            arrivals = [0] * n
            hits = list(range(k - 1, n, k)) or [n - 1]
            for j, i in enumerate(hits):
                arrivals[i] = tot // len(hits) + (1 if j < tot % len(hits) else 0)
        # the queue is SIMULATED from the arrivals (C-F08: the series must conserve): each window's arrivals land at fixed-seed
        # uniform times in it, a FIFO consumer pool of consumer_concurrency servers serves them with fixed-seed exponential times
        # of mean 1 / consumer_rps; consumed[i] = completions in window i, handler_s[i] = the sum of their service times (lead
        # ruling: a per-window SUM), depth[i] = backlog at the end of window i (queued + in service), so in every window
        # arrival_counts[i] = consumed[i] + depth[i] - depth[i-1] exactly (depth[-1] = 0: the segment starts drained)
        conc = int(((q.get('consumer_concurrency') or {}).get('value')) or 1)
        rng = random.Random('fixture-queue|%s|%d|%s' % (name, salt, q['name']))
        times = sorted(i * step + rng.random() * step for i, a_ in enumerate(arrivals) for _ in range(a_))
        free = [0.0] * conc
        done = []
        for t_ in times:
            j = min(range(conc), key=lambda x: free[x])
            st = max(t_, free[j])
            d_ = rng.expovariate(1.0 / h)
            free[j] = st + d_
            done.append((st + d_, d_))
        consumed, handler, depth = [0] * n, [0.0] * n, []
        for t_, d_ in done:
            w = int(t_ // step)
            if w < n:
                consumed[w] += 1
                handler[w] += d_
        cum_a = cum_c = 0
        for i in range(n):
            cum_a += arrivals[i]
            cum_c += consumed[i]
            depth.append(float(cum_a - cum_c))
        # lead ruling: handler_s[i] is the per-window SUM (increase of queue_consume_duration_seconds_sum, measure_export.py);
        # the mean is handler_s / consumed (= handler_mean_s)
        served = sum(consumed)
        series = {'kind': 'queue', 'depth': depth, 'consumed': consumed,
                  'handler_s': [round(x, 6) for x in handler], 'arrival_counts': arrivals,
                  'handler_mean_s': round(sum(handler) / served, 6) if served else round(h, 6)}
        slots['%s/%s' % (q['consumer'], q['name'])] = series
        slots['%s/%s' % (q['producer'], q['name'])] = {'kind': 'queue', 'depth': list(depth), 'consumed': list(consumed),
                                                         'handler_s': list(series['handler_s']), 'arrival_counts': list(arrivals)}
    if slots:
        s['slots'] = slots
    # measured design effect: windowed variance of the target non-2xx fraction over its binomial variance (floored at 1)
    tr, te = s['target']['requests'], s['target']['errors']
    pbar = sum(te) / float(sum(tr) or 1)
    fr_ = [e / float(r) for e, r in zip(te, tr) if r]
    var_w = sum((f - pbar) ** 2 for f in fr_) / max(1, len(fr_) - 1)
    var_b = pbar * (1 - pbar) / (sum(tr) / float(len(tr) or 1)) if 0 < pbar < 1 else 0.0
    s['design_effect'] = {'value': round(max(1.0, var_w / var_b) if var_b > 0 else 1.0, 6),
                          'method': 'windowed variance of the target non-2xx fraction / binomial variance at the mean window n '
                                    '(%d windows; floored at 1; SYNTHETIC evenly split counts give 1)' % len(tr)}
    # files_read: the export files this segment stands for (SYNTHETIC paths), sha256 = sha256(files_read) (I1; A M-3 seal binding)
    s['files_read'] = {'prometheus-export/%s.json' % k: common.sha256_obj(s[k]) for k in
                       ('target', 'namespace', 'latency', 'latency_windows', 'services', 'slots', 'scrape') if k in s}
    s['sha256'] = common.sha256_obj(s['files_read'])
    segs = [s]
    ca, churn, roll, undo = GATE_A[EXTRA.get(name, name)]
    pv = lambda v, what: {'value': v, 'provenance': 'MEASURED', 'source': 'SYNTHETIC fixture Gate-A stage: %s' % what,  # noqa: E731
                          'at': GATE_A_AT}
    gate_a = {'crash_to_ready_s': pv(ca, 'pod delete -> replacement Ready'),
              'pod_churn_per_min': pv(churn, 'namespace-wide pod churn over the healthy segment (iface 1.4)'),
              'kube_state_scrape_gaps_s': pv(max(s['scrape']['gaps_s']), 'max measured kube-state scrape gap (iface 1.4)'),
              'rollout_s': pv(roll, 'RollingUpdate to Ready'), 'undo_s': pv(undo, 'rollout undo to Ready'),
              'harness_check_latency_s': pv(HARNESS_CHECK_S[EXTRA.get(name, name)], 'upper bound of one recovery check, issue to verdict')}
    rec = {'schema': wpl.iw.MEASUREMENT_SCHEMA, 'measurement_id': 'fixture-%s-healthy' % name, 'world_profile': wpl._v.ref(wp),
           'namespace': wp['world']['namespace'],
           'stage': {'kind': 'healthy_episode', 'path': 'tests/families/worlds/%s.json' % name, 'sha256sums_sha256': doc['world_sha256'],
                     'sealed_at': SEALED_AT},
           'exporter': {'tool': 'ops/factory/v2/tests/families/worlds.py', 'sha256': common.sha256_obj(seg)},
           'measured_at': MEASURED_AT, 'segments': segs, 'gate_a': gate_a}
    m = common.stamp(rec)
    why = wpl.iw.validate_measurement(m)
    if why:
        raise ValueError('fixture world %s: I1 measurement: %s' % (name, '; '.join(why)))
    return m


def services_with(doc, technology):
    """Workloads of the RAW fixture carrying a raw fixture tag (cache.redis, db.postgres, object.minio, queue.kafka, queue.rabbitmq);
    the I1 views use the canonical rev 1.2 tags (objectstore.s3, queue.amqp)."""
    return [s for s in doc['world']['services'] if technology in s['technology']]


def datastores(doc, kind):
    return [d for d in doc['world']['datastores'] if d['kind'] == kind]


def queues(doc, provider):
    return [q for q in doc['world']['queues'] if q['provider'] == provider]


def segment(doc, name='healthy'):
    (seg,) = [s for s in doc['measurement']['segments'] if s['segment'] == name]
    return seg
