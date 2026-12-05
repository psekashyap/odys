"""F09 family adapter (families/f09.py, owned by family workstream C-F09): F-MINIO-LATENCY, the arena-node DATASTORE_LATENCY client-path
delay on one MinIO (objectstore.s3) datastore slot.

The class attributes (V1 C12 template lr-d4-p10, authority, provider opt-in, remediation) are today's behaviour moved verbatim from
smoke/adapters.py by the C0 split and are unchanged: they drive the fault-only driver's plans. This module adds
  requirements(world_profile, measurement=None, overrides=None, *, policy=None, target=None)  the I2 hook (the base signature plus
      one optional keyword-only `target` '<service>/<slot>'): an odys.factory.v2.fault-requirements.v1 rev 1.2 record (measures[],
      safety_screens[], contract_bounds{}) built by FamilyAdapter.i2_record and checked by iface.fault.validate before it is returned;
  science(...)  everything behind that record: the target, the DECLARED / MEASURED inputs, the effect and recovery checks (H0, H1,
      direction, Type I allocation, power at the alternative, sample sufficiency, INFEASIBLE / INCONCLUSIVE rules), the per-world
      amplification requirement and every refusal that holds, each with its numbers (a plain dict, not an iface record).
Pure and deterministic: no cluster, no process, no clock, no file read.

Mechanism (arena source, read only):
  - arena/internal/fault/actuator/unverified.go defMinIOLatency: provider minio, operation minio.latency, latency_ms in [1, 10000],
    recovery TARGET_NATIVE_TTL, IMPLEMENTED_UNVERIFIED. The provider opt-in is carried as I2 provider_opt_in and an ADMISSION
    safety screen enforced at the LIVE_GATE (the run configuration's allow_provider_unverified; no named operator); it is never a
    hold and never a refusal here.
  - arena/internal/datastore/executor.go: the delay sleeps after the sampled cost "inside the operation's tracing interval and metrics
    interval", so every operation of the slot is shifted by exactly d = latency_ms / 1000 s (plus non-negative scheduler jitter): the
    slot p95 rises by d, and a request to a service Y waits N_Y x d longer, N_Y = target-slot operations per request of Y.
    The MinIO server is never touched.
  - arena/internal/telemetry/metrics.go: datastore_duration_seconds uses prometheus.DefBuckets. Bucket resolution (I1
    histogram_bounds_s) is the binding term of the effect check on DefBuckets; every resolution term uses FULL bucket widths
    (V2-SC-1 r6 r3 R6-3.4: w_b + w_s).
  - caller timeouts (I1 rev 1.2): every sync edge into a delayed service uses its I1 edges[].timeout_ms, edges[].retries and
    edges[].ops_per_request. Only for a worldgen world whose edge omits one is the worldgen value used, DECLARED from source:
    generator.go EdgeSpec TimeoutMs 1000 / RetryCount 1 and one sequential call per caller request; the front-door route is
    request_amplification.go FrontDoorRouteTimeoutMs 1000. SyncTimeoutHeadroom 0.5 (request_amplification.go) is the share of a
    caller's timeout a callee's worst execution may occupy: latency_ms_max = min over those edges of
    floor((0.5 x timeout - W_callee) / N_callee), W = the callee's measured healthy worst latency (upper edge of its highest
    non-empty I1 services{svc} bucket). Within that bound no caller times out, so no retry fires.
  - I1 1.5 ops_by_kind: the delay precedes the operation switch (executor.go), so every kind is delayed; the measured kind mix
    (segment.slots ops_by_kind) is the evidence for coverage = delayed kinds / ops = 1 (MEASURED when the split is present).
  - executor: services[].runtime_control (I1 1.2) False refuses EXECUTOR; a non-worldgen world refuses EXECUTOR (the arena
    executor needs a worldgen identity).

Derived acceptance governs (GEN-ENGINEERING-RULES section 5; V2-SC-1 r6 r3 R6-1 / R6-3 / R6-4):
  minimum effect   b = max(policy term, resolution floor, noise floor). The policy term is the I3 entry
                   minimum_effect.F09.slot_datastore_p95_delta_s: relative_to_baseline value x the measured healthy slot.p95
                   (baseline_quantity 'slot.p95'; r6 r3 R6-4.1: 0.5 x slot.p95), or an absolute value in seconds. The resolution
                   floor is w_b + w_s (full widths of the buckets holding the baseline p95 and the shifted p95 x0 + b). The noise
                   floor is z_{1 - alpha_check/2} x the order-statistic sd of the window-minus-baseline p95 at the planned effective
                   samples (parametric model; the measured between-window variance of R6-3.1 is applied by A's compiler).
  effect           non-inferiority: H0 delta <= b (partial / no injection), H1 delta = latency_ms / 1000 (the full pure shift);
                   latency_ms is the smallest whole-ms delay the slot histogram detects at the policy power, worst-case buckets.
  recovery         H0 a residual delta >= b persists; H1 delta = 0 (the TTL removed the delay).
Alpha, power and the Holm budget come only from the I3 policy. Without a policy, with an invalid one, or without an F09 entry of a
supported form, nothing statistical is derived and the record is REFUSED with the iface 1.4 class POLICY, naming the entry and
quantified by the policy-free facts of the world (slot p95, latency_ms_max, slot op rate). There is no default policy.
The V1 C12 criterion 0.21 s and V1 latency_ms 300 are comparative references only (V1_REFERENCE): never a floor, fallback,
ceiling or veto, and never a mechanism parameter.

Measurement convention (I1 rev 1.2): the target slot's series are segment.slots["<service>/<slot>"] (kind datastore: ops,
latency, histogram_bounds_s), the client service's are segment.services[<service>] (the front door's are segment.target); every
latency map is CUMULATIVE. No evidence_id suffix and no legacy latency.slot key is read (those stay for derive.py). Every
MEASURED parameter cites the evidence_id(s) of the segments it is computed from and is dated `at` = the end of the latest of
those segments (at or before the stage seal; a later one is an input error). DECLARED world / source facts are dated at the
earlier of the world profile's produced_at and the stage seal (the measured world had that configuration when it was sealed).
Policy-dependent values are dated at the later of that evidence time and the policy / entry declared_at: at or before the seal
exactly when the policy was declared before the seal (the r6 lifecycle order; the test fixtures follow it).
"""
import datetime
import math
import os
import statistics

from .base import APPROVED, FamilyAdapter, _lr  # noqa: F401

PRODUCER = 'ops/factory/v2/families/f09.py'
P95 = 0.95
MINIO_TECHNOLOGIES = ('objectstore.s3',)   # I1 rev 1.2 canonical tag (worldgen minio -> objectstore.s3; 'object.minio' is a refused alias)
QUEUE_RULES = {'queue.kafka': 'K0-K7', 'queue.amqp': 'R0-R5'}
HOLM_CHECKS = ('effect', 'recovery')                      # the episode's Holm family for F09; validity guards are not in it
DSHIST = 'datastore_duration_seconds_bucket'
METRIC = 'slot_datastore_p95_delta_s'
POLICY_ENTRY = 'minimum_effect.F09.%s' % METRIC
ACTUATOR_LATENCY_MS = (1, 10000)
SRC_ACTUATOR = 'arena/internal/fault/actuator/unverified.go defMinIOLatency latency_ms ParamBound {Min 1, Max 10000}'
WORLDGEN_EDGE_TIMEOUT_MS = 1000
WORLDGEN_RETRIES = 1
WORLDGEN_CALLS_PER_REQUEST = 1
ROUTE_TIMEOUT_MS = 1000
SRC_EDGE_TIMEOUT = 'arena/internal/worldgen/generator.go EdgeSpec TimeoutMs 1000 (worldgen sync-edge value; the I1 edge carries no timeout_ms)'
SRC_RETRIES = 'arena/internal/worldgen/generator.go EdgeSpec RetryCount 1 (worldgen sync-edge value; the I1 edge carries no retries)'
SRC_CALLS = ('arena/internal/worldgen/generator.go: one CallConfig per sync edge on the endpoint, Parallel false (one sequential call '
             'per caller request; the I1 edge carries no ops_per_request)')
SRC_ROUTE = 'arena/internal/worldgen/request_amplification.go FrontDoorRouteTimeoutMs 1000 (the route into the front door)'
SRC_COVERAGE = ('arena/internal/datastore/executor.go: the DATASTORE_LATENCY delay is applied to every operation of the target '
                'slot (coverage 1: a pure location shift of the slot latency law; science_policy latency_shift rule)')
SYNC_TIMEOUT_HEADROOM = 0.5
SRC_HEADROOM = 'arena/internal/worldgen/request_amplification.go SyncTimeoutHeadroom 0.5'
SRC_RUNTIME = 'arena-node workloads of a worldgen bundle accept runtime fault control (arena/internal/datastore/executor.go DATASTORE_LATENCY)'
V1_REFERENCE = {'criterion_s': 0.21, 'latency_ms': 300, 'governing': False,
                'source': 'V1 C12 Q01-V2-TOLERANCES (ddf3e512) F-MINIO-LATENCY slot p95 delta 0.21 s; lr-d4-p10 P000002 latency_ms 300'}
REFUSAL_ORDER = ('TOPOLOGY', 'EXECUTOR', 'TELEMETRY', 'POLICY', 'STATISTICAL_POWER', 'MECHANISM')   # POLICY: iface 1.4
_ND = statistics.NormalDist()


# ---------------------------------------------------------------- numeric helpers (stdlib only, deterministic)

def _epoch(ts):
    base, _, frac = ts.rstrip('Z').partition('.')
    t = datetime.datetime.strptime(base, '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc).timestamp()
    return t + (float('0.' + frac) if frac else 0.0)


def _r(x, nd=6):
    return round(float(x), nd)


def _num(v):
    """A JSON scalar for refusal numbers: finite numbers rounded, inf / nan -> None."""
    if isinstance(v, bool) or v is None or isinstance(v, str):
        return v
    if isinstance(v, int):
        return v
    return _r(v) if math.isfinite(v) else None


def binom_cdf(n, p, k):
    """P(X <= k), X ~ Binomial(n, p), in log space."""
    if k < 0:
        return 0.0
    if k >= n or p <= 0.0:
        return 1.0
    if p >= 1.0:
        return 0.0
    lp, lq, lg = math.log(p), math.log1p(-p), math.lgamma(n + 1)
    terms = [lg - math.lgamma(i + 1) - math.lgamma(n - i + 1) + i * lp + (n - i) * lq for i in range(k + 1)]
    mx = max(terms)
    return min(1.0, math.exp(mx) * sum(math.exp(t - mx) for t in terms))


def p95_rank(n):
    """Rank of the p95 order statistic among n operations (histogram_quantile: the first bucket with cum >= 0.95 n)."""
    return max(1, math.ceil(P95 * n - 1e-9))


def p_hi(n, a):
    """Smallest CDF level p with P(window p95 > Q(p)) = P(Bin(n, p) <= k - 1) <= a: the window p95 is <= Q(p_hi) w.p. >= 1 - a."""
    k, lo, hi = p95_rank(n), 0.0, 1.0
    for _ in range(60):
        mid = (lo + hi) / 2
        if binom_cdf(n, mid, k - 1) <= a:
            hi = mid
        else:
            lo = mid
    return hi


def p_lo(n, a):
    """Largest CDF level p with P(window p95 <= Q(p)) = P(Bin(n, p) >= k) <= a: the window p95 is > Q(p_lo) w.p. >= 1 - a."""
    k, lo, hi = p95_rank(n), 0.0, 1.0
    for _ in range(60):
        mid = (lo + hi) / 2
        if 1.0 - binom_cdf(n, mid, k - 1) <= a:
            lo = mid
        else:
            hi = mid
    return lo


def n_sufficient(a):
    """Distribution-free sample-sufficiency rule: the smallest n with 0.95^n <= a (an order statistic then bounds the p95 at level a)."""
    return math.ceil(math.log(a) / math.log(P95) - 1e-12)


class Hist:
    """A cumulative Prometheus bucket map {le: count} over explicit bounds (I1 histogram_bounds_s), read as a CDF at the bucket edges."""

    def __init__(self, cum, bounds):
        self.edges = [float(b) for b in bounds] + [math.inf]
        c = {(math.inf if k in ('+Inf', 'Inf') else float(k)): float(v) for k, v in cum.items()}
        run, self.cum = 0.0, []
        for e in self.edges:
            run = max(run, c.get(e, run))
            self.cum.append(run)
        self.n = self.cum[-1]

    def bucket_at(self, p):
        """(lo, hi] of the bucket holding the p-quantile (p > 1: the +Inf bucket)."""
        if p > 1.0 or self.n <= 0:
            return self.edges[-2], math.inf
        prev = 0.0
        for e, c in zip(self.edges, self.cum):
            if c >= p * self.n - 1e-9 and c > 0:
                return prev, e
            prev = e
        return self.edges[-2], math.inf

    def quantile(self, p):
        """histogram_quantile(p): linear interpolation in the containing bucket (Prometheus)."""
        rank, prev, pc = p * self.n, 0.0, 0.0
        for e, c in zip(self.edges, self.cum):
            if c >= rank - 1e-9 and c > 0:
                return prev if math.isinf(e) else prev + (e - prev) * ((rank - pc) / (c - pc) if c > pc else 0.0)
            prev, pc = e, c
        return prev

    def support_max(self):
        """Upper edge of the highest non-empty bucket (inf when the +Inf bucket has mass): the resolved healthy worst case."""
        top, pc = 0.0, 0.0
        for e, c in zip(self.edges, self.cum):
            if c > pc:
                top = e
            pc = c
        return top

    def mean(self):
        tot, pc, prev = 0.0, 0.0, 0.0
        for e, c in zip(self.edges, self.cum):
            tot += (c - pc) * (prev if math.isinf(e) else (prev + e) / 2)
            prev, pc = e, c
        return tot / self.n if self.n > 0 else math.nan

    def lower_edge_of(self, v):
        """Lower edge of the bucket (e_{i-1}, e_i] containing v."""
        return max([0.0] + [e for e in self.edges if e < v])

    def top_finite(self):
        return self.edges[-2]


def dispersion(series):
    """Variance inflation of a per-window count series: (index of dispersion, floored at 1) x AR(1) (1 + rho) / (1 - rho)."""
    xs = [float(x) for x in series]
    if len(xs) < 2:
        return 1.0, 1.0, 0.0
    mu = sum(xs) / len(xs)
    var = sum((x - mu) ** 2 for x in xs) / (len(xs) - 1)
    d = max(1.0, var / mu) if mu > 0 else 1.0
    rho = 0.0
    if len(xs) >= 3 and var > 0:
        rho = sum((xs[i] - mu) * (xs[i + 1] - mu) for i in range(len(xs) - 1)) / ((len(xs) - 1) * var)
        rho = min(0.95, max(0.0, rho))
    return d * (1 + rho) / (1 - rho), d, rho


def planned_count(rate, T, phi, z_pow):
    """Operations a window of T s plans at the measured rate: the power-level lower Poisson-with-dispersion count n_lo, and the
    effective sample size n_eff = floor(n_lo / phi)."""
    mu = rate * max(T, 0.0)
    n_lo = max(0.0, mu - z_pow * math.sqrt(phi * mu))
    return int(math.floor(n_lo / phi))


def detects(H, n_w, n_b, delta, c, side):
    """Worst-case bucket placement: the faulted window p95 is > Q(p_lo(n_w)) + delta and is measured at no less than the lower edge of
    its bucket; the baseline p95 is <= Q(p_hi(n_b)) and is measured at no more than the upper edge of its bucket (each w.p. >= 1 -
    side). True when the measured gap then exceeds c."""
    lo_w = H.bucket_at(p_lo(n_w, side))[0]
    hb = H.bucket_at(p_hi(n_b, side))[1]
    return H.lower_edge_of(lo_w + delta) - hb > c


def power_lb(H, n_w, n_b, delta, c):
    """Lower bound on the power at delta: the largest 1 - 2 b (b on a fixed log grid in [1e-6, 0.5]) at which detects() holds."""
    for k in range(0, 121):
        b = 0.5 * 10 ** (-(120 - k) / 20.0)
        if b >= 1e-6 and detects(H, n_w, n_b, delta, c, b):
            return 1 - 2 * b
    return 0.0


def resolvable_ms(H, n_w, n_b, c, side):
    """Smallest whole-ms shift at which detects() holds at `side`: the smallest effect this histogram resolves with the planned samples."""
    lo_w = H.bucket_at(p_lo(n_w, side))[0]
    hb = H.bucket_at(p_hi(n_b, side))[1]
    for e in H.edges[:-1]:
        if e - hb > c:
            return math.floor((e - lo_w) * 1000 + 1e-9) + 1
    return None


def _pnum(value, provenance, source, **kw):
    out = {'value': value, 'provenance': provenance, 'source': source}
    out.update({k: v for k, v in kw.items() if v is not None})
    return out


def upper_edge_of(H, v):
    """Upper edge of the bucket (e_{i-1}, e_i] containing v (inf beyond the top finite bound)."""
    return min([e for e in H.edges if e >= v - 1e-12])


def width_at(H, v):
    """FULL width of the bucket containing v (inf in the +Inf bucket): the resolution term (r6 r3 R6-3.4)."""
    hi = upper_edge_of(H, v)
    return hi - H.lower_edge_of(hi) if math.isfinite(hi) else math.inf


# ---------------------------------------------------------------- world reading (I1 rev 1.2)

def minio_slots(svc):
    return [s for s in svc['datastore_slots'] if s['technology'] in MINIO_TECHNOLOGIES]


def _sync_edges(p):
    return [e for e in p['dependency_graph']['edges'] if e['kind'] == 'sync_http']


def _reachable(p):
    fd = p['traffic_plan']['front_door']['service']
    adj = {}
    for e in p['dependency_graph']['edges']:
        if e['kind'] in ('sync_http', 'async_queue'):
            adj.setdefault(e['from'], set()).add(e['to'])
    seen, todo = {fd}, [fd]
    while todo:
        for nxt in sorted(adj.get(todo.pop(), ())):
            if nxt not in seen:
                seen.add(nxt)
                todo.append(nxt)
    return seen


def sync_paths(p, target):
    """Distinct sync_http call paths front door -> target. None when a sync cycle is met (unbounded added latency)."""
    adj = {}
    for e in _sync_edges(p):
        adj.setdefault(e['from'], []).append(e['to'])
    memo, stack = {}, set()

    def count(u):
        if u == target:
            return 1
        if u in memo:
            return memo[u]
        if u in stack:
            raise ValueError(u)
        stack.add(u)
        memo[u] = sum(count(v) for v in sorted(adj.get(u, ())))
        stack.discard(u)
        return memo[u]
    try:
        return count(p['traffic_plan']['front_door']['service'])
    except ValueError:
        return None


def eligibility(p):
    """(eligible targets [{service, slot, kind}], excluded [{service, reason}]) under the F09 rule."""
    reach = _reachable(p)
    elig, excl = [], []
    for s in p['services']:
        slots = minio_slots(s)
        consumer = any(q['role'] == 'consumer' for q in s['queue_slots'])
        if not slots:
            excl.append({'service': s['name'], 'reason': 'no MinIO datastore slot (technology %s)' % ' | '.join(MINIO_TECHNOLOGIES)})
        elif s['replicas'] < 1:
            excl.append({'service': s['name'], 'reason': 'MinIO slot %s but 0 replicas: no client to delay' % slots[0]['slot']})
        elif s['name'] not in reach and not consumer:
            excl.append({'service': s['name'], 'reason': 'MinIO slot %s but no request path from the front door: the slot sees no '
                                                         'traffic' % slots[0]['slot']})
        else:
            elig += [{'service': s['name'], 'slot': x['slot'], 'kind': 'minio'} for x in slots]
    return elig, excl


def slot_key(service, slot):
    return '%s/%s' % (service, slot)   # I1 rev 1.2 segment.slots key


def _merge(acc, key, cum, bounds):
    """Pool a CUMULATIVE le map into acc[key] = [cum, bounds, ok]: cumulative maps over one bucket layout add bucket-wise."""
    cur = acc.get(key)
    if cur is None:
        acc[key] = [{k: float(v) for k, v in cum.items()}, list(bounds), True]
        return
    if [float(b) for b in cur[1]] != [float(b) for b in bounds]:
        cur[2] = False
        return
    for k, v in cum.items():
        cur[0][k] = cur[0].get(k, 0.0) + float(v)


def read_measurement(m, service, slot, front_door=None):
    """The target slot's series, the client service's series and every per-service healthy histogram of one I1 rev 1.2
    measurement, pooled over its segments (see the module docstring)."""
    key = slot_key(service, slot)
    out = {'ids': [s['evidence_id'] for s in m['segments']], 'slot_ids': [], 'slot': None, 'svc_hist': {}, 'fd_hist': None,
           'ops': [], 'ops_by_kind': {}, 'target_req': [], 'fd_req': [], 'ns_req': [], 'gaps': [], 'duration_s': 0.0, 'slot_duration_s': 0.0,
           'end': None, 'slot_end': None, 'bounds_mismatch': []}
    acc = {}
    for s in m['segments']:
        dur = _epoch(s['end']) - _epoch(s['start'])
        out['duration_s'] += dur
        out['end'] = s['end'] if out['end'] is None or _epoch(s['end']) > _epoch(out['end']) else out['end']
        out['ns_req'] += list(s['namespace']['requests'])
        out['fd_req'] += list(s['target']['requests'])
        out['gaps'] += [float(g) for g in s['scrape']['gaps_s']]
        lat, hb = s.get('latency') or {}, s.get('histogram_bounds_s') or {}
        if 'target' in lat and 'target' in hb:          # segment.target is the front door (I1)
            _merge(acc, ('svc', front_door), lat['target'], hb['target'])
        for name, sr in sorted((s.get('services') or {}).items()):
            if 'latency' in sr and 'histogram_bounds_s' in sr:
                _merge(acc, ('svc', name), sr['latency'], sr['histogram_bounds_s'])
        ss = (s.get('slots') or {}).get(key)
        if ss and ss.get('kind') == 'datastore' and ss.get('ops') and 'latency' in ss and 'histogram_bounds_s' in ss:
            out['slot_ids'].append(s['evidence_id'])
            out['slot_duration_s'] += dur
            out['slot_end'] = s['end'] if out['slot_end'] is None or _epoch(s['end']) > _epoch(out['slot_end']) else out['slot_end']
            out['ops'] += list(ss['ops'])
            for kind, xs in sorted((ss.get('ops_by_kind') or {}).items()):   # I1 1.5: per-kind split of the slot ops
                out['ops_by_kind'][kind] = out['ops_by_kind'].get(kind, 0) + sum(xs)
            sv = (s.get('services') or {}).get(service)
            out['target_req'] += list((sv or {}).get('requests') or (s['target']['requests'] if service == front_door else []))
            _merge(acc, ('slot', key), ss['latency'], ss['histogram_bounds_s'])
    for (kind, name), (cum, bounds, ok) in sorted(acc.items(), key=lambda kv: (kv[0][0], str(kv[0][1]))):
        if not ok:
            out['bounds_mismatch'].append('%s %s' % (kind, name))
            continue
        h = Hist(cum, bounds)
        if kind == 'slot':
            out['slot'] = h
        else:
            out['svc_hist'][name] = h
    out['fd_hist'] = out['svc_hist'].get(front_door)
    out['target_hist'] = out['svc_hist'].get(service)
    return out


def _pv_value(x):
    return x.get('value') if isinstance(x, dict) else x


def _edge_fact(e, field, worldgen, default, src_default, at_decl, profile_ref):
    """One I1 1.2 edge number as a provenance record: the I1 value (its own provenance) or, for a worldgen world only, the cited
    worldgen source value (DECLARED). None when neither exists."""
    v = e.get(field)
    if v is not None:
        if isinstance(v, dict):
            prov = v['provenance']
            return _pnum(v['value'], prov, v.get('source') or 'I1 dependency_graph edge %s -> %s %s' % (e['from'], e['to'], field),
                         at=v.get('at') or at_decl,
                         evidence_id=(v.get('evidence_id') or profile_ref) if prov == 'MEASURED' else None)
        return _pnum(v, 'DECLARED', 'I1 dependency_graph edge %s -> %s %s' % (e['from'], e['to'], field), at=at_decl)
    if worldgen:
        return _pnum(default, 'DECLARED', src_default, at=at_decl)
    return None


def delay_budget(p, target, M, m_max, at_decl, profile_ref):
    """The caller-timeout bound on the delay (mechanism purity: slot latency, never caller timeouts / retries).
    N_Y = target-slot operations per request of Y (N_target = m_max; N_Y = sum over sync edges Y -> Z of calls_per_request x N_Z);
    each sync edge X -> Y with N_Y > 0, and the front-door route when N_fd > 0, bounds d by floor((h x timeout - W_Y) / N_Y)."""
    worldgen = p['world']['source'] == 'worldgen'
    fd = p['traffic_plan']['front_door']['service']
    edges = _sync_edges(p)
    calls = {}
    for e in edges:
        f = _edge_fact(e, 'ops_per_request', worldgen, WORLDGEN_CALLS_PER_REQUEST, SRC_CALLS, at_decl, profile_ref)
        calls[(e['from'], e['to'])] = f or _pnum(1, 'ESTIMATE', 'one call per caller request assumed (no I1 ops_per_request; not a '
                                                              'worldgen world)', at=at_decl)
    memo = {}

    def N(u):
        if u == target:
            return m_max
        if u not in memo:
            memo[u] = 0
            memo[u] = sum(math.ceil(float(calls[(e['from'], e['to'])]['value']) - 1e-9) * N(e['to']) for e in edges if e['from'] == u)
        return memo[u]
    W_fd = M['fd_hist'].support_max() if M['fd_hist'] is not None else math.inf
    cons, missing, retries = [], [], []
    for e in edges:
        nv = N(e['to'])
        if nv <= 0:
            continue
        t = _edge_fact(e, 'timeout_ms', worldgen, WORLDGEN_EDGE_TIMEOUT_MS, SRC_EDGE_TIMEOUT, at_decl, profile_ref)
        r = _edge_fact(e, 'retries', worldgen, WORLDGEN_RETRIES, SRC_RETRIES, at_decl, profile_ref)
        if r is not None:
            retries.append((r, e))
        if t is None:
            missing.append('%s->%s' % (e['from'], e['to']))
            continue
        h = M['svc_hist'].get(e['to'])
        W, w_src = (h.support_max(), 'services[%s]' % e['to']) if h is not None else (W_fd, 'front door end to end (no services[%s] '
                                                                                             'histogram; an upper bound on a sync path)' % e['to'])
        cons.append({'edge': '%s->%s' % (e['from'], e['to']), 'timeout': t, 'W': W, 'W_src': w_src, 'N': nv})
    n_fd = N(fd)
    if n_fd > 0:
        cons.append({'edge': 'route->%s' % fd, 'timeout': _pnum(ROUTE_TIMEOUT_MS, 'DECLARED', SRC_ROUTE, at=at_decl, unit='ms'),
                     'W': W_fd, 'W_src': 'front door end to end (segment.target)', 'N': n_fd})
    for c in cons:
        T = float(c['timeout']['value']) / 1000.0
        c['bound_ms'] = math.floor((SYNC_TIMEOUT_HEADROOM * T - c['W']) / c['N'] * 1000 + 1e-9) if math.isfinite(c['W']) else -math.inf
    binding = min(cons, key=lambda c: (c['bound_ms'], c['edge'])) if cons else None
    d_max = min(ACTUATOR_LATENCY_MS[1], binding['bound_ms']) if binding else ACTUATOR_LATENCY_MS[1]
    rmax = max(retries, key=lambda re_: (float(re_[0]['value']), re_[1]['from'], re_[1]['to'])) if retries else None
    return {'d_max': d_max, 'binding': binding, 'constraints': cons, 'missing_timeouts': missing, 'n_fd': n_fd, 'calls': calls,
            'retries_max': rmax}


def in_flight_s(budget, d_ms, w_target, m_max):
    """Worst in-flight latency of a delayed request at delay d_ms: max over the bounded callees of W_Y + N_Y d (and the target)."""
    return max([c['W'] + c['N'] * d_ms / 1000.0 for c in budget['constraints']] + [w_target + m_max * d_ms / 1000.0])


# ---------------------------------------------------------------- policy (I3)

def _policy_numbers(policy):
    m = len(HOLM_CHECKS)
    a_check = min(policy['alpha'], policy['family_wise']['alpha'] / m)
    beta = 1.0 - policy['power']
    return {'alpha': policy['alpha'], 'fw_alpha': policy['family_wise']['alpha'], 'm': m, 'alpha_check': a_check, 'a_side': a_check / 2,
            'power': policy['power'], 'b_side': beta / 2}


def policy_rule(policy):
    """(rule, entry, problem): rule ('slot.p95', fraction) | ('absolute', seconds) from the policy's F09 entry, else (None, entry,
    the missing / unsupported entry named)."""
    e = ((policy or {}).get('minimum_effect') or {}).get('F09', {}).get(METRIC)
    if not e:
        return None, None, 'science policy %s names no %s' % (policy['policy_id'], POLICY_ENTRY)
    if e['form'] == 'absolute':
        return ('absolute', float(e['value'])), e, None
    if e.get('baseline_quantity') == 'slot.p95':
        return ('slot.p95', float(e['value'])), e, None
    return None, e, ('science policy %s %s has baseline_quantity %r: V2-SC-1 r6 r3 R6-4.1 fixes the F09 slot p95 minimum effect as a '
                     "fraction of the measured healthy slot.p95 (baseline_quantity 'slot.p95'); this entry form is not derived" % (
                         policy['policy_id'], POLICY_ENTRY, e.get('baseline_quantity')))


def policy_problem(policy):
    """None when the policy supplies everything F09 needs; else (reason, numbers) for an iface 1.4 POLICY refusal (a required
    science-policy entry is missing or invalid). Never a default policy, never a V1 value."""
    from v2.iface import derivation as i3
    if policy is None:
        return ('no I3 science policy: alpha, power, family_wise.alpha and %s are required; the minimum effect, latency_ms, the effect '
                'criterion and the recovery tolerance are not derived (no default policy, no V1 value)' % POLICY_ENTRY,
                {'policy_supplied': False, 'f09_entry_present': False})
    why = i3.validate_policy(policy)
    if why:
        return ('the science policy is not a valid %s (%d problems: %s): nothing statistical is derived' % (
            i3.POLICY_SCHEMA, len(why), '; '.join(why[:3])), {'policy_supplied': True, 'policy_valid': False, 'policy_problems': len(why)})
    rule, entry, problem = policy_rule(policy)
    if rule is None:
        return (problem + '; the minimum effect, latency_ms and the thresholds are not derived',
                {'policy_supplied': True, 'policy_valid': True, 'f09_entry_present': entry is not None,
                 'entry_form_supported': False if entry is not None else None})
    return None


def minimum_effect(H, x0, rule, n_w, n_b, alpha_check):
    """b = max(policy term, resolution floor w_b + w_s(x0 + b), noise floor z_{1-alpha/2} sd); iterated to a fixed point because
    the shifted bucket depends on b. Returns {value, binding, terms}."""
    lo0, hi0 = H.bucket_at(P95)
    w_b = hi0 - lo0
    mech = rule[1] * x0 if rule[0] == 'slot.p95' else rule[1]
    mass = (H.cum[H.edges.index(hi0)] - (H.cum[H.edges.index(lo0)] if lo0 in H.edges else 0.0)) / H.n if H.n > 0 else 0.0
    f = mass / w_b if w_b > 0 else 0.0
    sd = math.sqrt(P95 * (1 - P95) * (1.0 / max(n_w, 1) + 1.0 / max(n_b, 1))) / f if f > 0 else math.inf
    noise = _ND.inv_cdf(1 - alpha_check / 2) * sd
    b = max(mech, noise, w_b)
    res = w_b
    for _ in range(64):
        res = w_b + width_at(H, x0 + b)
        nb = max(mech, noise, res)
        if not math.isfinite(nb) or abs(nb - b) < 1e-12:
            b = nb
            break
        b = nb
    terms = {'policy': mech, 'resolution_floor': res, 'noise_floor': noise}
    return {'value': b, 'binding': max(terms, key=lambda k: (terms[k], k)), 'terms': terms, 'density_per_s': f, 'sd_s': sd}


def _later(*ts):
    return max((t for t in ts if t), key=_epoch)


def _earlier(*ts):
    return min((t for t in ts if t), key=_epoch)


def rate_needed(n_req, T, phi, z_pow):
    """Smallest rate r with planned_count(r, T, phi, z_pow) >= n_req (closed form of mu - z sqrt(phi mu) >= n phi)."""
    if T <= 0:
        return math.inf
    s = (z_pow * math.sqrt(phi) + math.sqrt(z_pow ** 2 * phi + 4 * n_req * phi)) / 2
    return s * s / T


def _check_types(world_profile, measurement, policy, overrides=None):
    """Wrong Python types are the only inputs the hook raises on."""
    if not isinstance(world_profile, dict):
        raise TypeError('world_profile must be a dict (an I1 world-profile.v2), got %s' % type(world_profile).__name__)
    for name, v in (('measurement', measurement), ('policy', policy), ('overrides', overrides)):
        if v is not None and not isinstance(v, dict):
            raise TypeError('%s must be a dict or None, got %s' % (name, type(v).__name__))


def profile_refusal(world_profile):
    """None for a valid I1 world profile; else (surrogate, reason, numbers) for a quantified TOPOLOGY refusal (LEAD ruling: an invalid
    profile is a degraded data input). The surrogate carries only what the I2 record needs to reference what was supplied: the
    sha256 of the supplied object, its world_id and produced_at when they are well-formed, else named placeholders."""
    from v2 import common
    from v2.iface import _v, world as i1
    why = i1.validate_profile(world_profile)
    if not why:
        return None
    fields = sorted({str(w).split(':', 1)[0].strip() for w in why})
    w = world_profile.get('world') if isinstance(world_profile.get('world'), dict) else {}
    wid = w.get('world_id')
    wid = wid if isinstance(wid, str) and _v.NAME_RE.match(wid) else 'invalid-world-profile'
    pa, bad = world_profile.get('produced_at'), []
    _v.Ts().check(pa, 'produced_at', bad)
    pa = pa if not bad else '1970-01-01T00:00:00Z'
    sur = {'schema': i1.PROFILE_SCHEMA, 'world': {'world_id': wid}, 'produced_at': pa,
           'content_sha256': common.sha256_obj({k: v for k, v in world_profile.items() if k != 'content_sha256'})}
    reason = ('the world profile is not a valid %s (%d problems: %s): no target, call path, timeout or telemetry is read from it' % (
        i1.PROFILE_SCHEMA, len(why), '; '.join(str(x) for x in why[:3])))
    return sur, reason, {'profile_problems': len(why), 'invalid_fields': len(fields), 'first_invalid_field': fields[0][:200],
                         'profile_valid': False, 'profile_sha256': sur['content_sha256']}


class F09Adapter(FamilyAdapter):
    code, family, actuator, binding = 'F09', 'MINIO_LATENCY', 'F-MINIO-LATENCY', 'C12'
    template = _lr('lr-d4-p10', 'episodes', 'P000002')
    template_sums_sha256 = '6fe4d57a83f8ff38c055d108cd79833f23dd53f189040fb3c38a588560c16cfc'
    authority = os.path.join(APPROVED, 'factory', 'FACTORY-PV1-PROD-S05-C12', 'authority', 'lr-d4-p10.MINIO_LATENCY.LOW.json')
    authority_sha256 = 'e03ab6011f45b0f7d7abfe0857c32fb8be4855e62cd4c5df5302660428274378'
    driver_key, target_kind, seed_grant = 'driver_v5', 'minio', 'v2-fo-f09-1'
    provider_opt_in = {'actuator': 'F-MINIO-LATENCY', 'qualify_operator': 'p-operator'}
    remediation = {'action': 'none', 'execute': False, 'reason': 'NOT_SUPPORTED'}

    # ------------------------------------------------------------ inputs
    @staticmethod
    def _check_inputs(world_profile, measurement, policy):
        """Only wrong Python types raise (TypeError). An invalid world profile is refused TOPOLOGY by requirements() before this is
        called (profile_refusal; science() alone still raises ValueError on it). Returns None when the measurement is usable, else
        (reason, numbers) for a quantified TELEMETRY refusal: the measurement is not a valid I1 world-measurement.v1, measures
        another world profile (numbers as F04: matching_profile_refs 0, required_matching_profile_refs 1, both shas), or is not
        sealed pre-injection evidence (a segment ends after the stage seal). LEAD ruling: degraded data inputs, never caller errors."""
        from v2.iface import world as i1
        _check_types(world_profile, measurement, policy)
        why = i1.validate_profile(world_profile)
        if why:
            raise ValueError('world_profile is not a valid %s (requirements() refuses it TOPOLOGY): %s' % (
                i1.PROFILE_SCHEMA, '; '.join(why[:5])))
        if measurement is None:
            return None
        why = i1.validate_measurement(measurement)
        if why:
            fields = sorted({w.split(':', 1)[0].strip() for w in why})
            return ('the measurement is not a valid %s (%d problems: %s): no slot series, histogram or healthy latency is read from '
                    'it' % (i1.MEASUREMENT_SCHEMA, len(why), '; '.join(why[:3])),
                    {'measurement_problems': len(why), 'invalid_fields': len(fields), 'first_invalid_field': fields[0][:200],
                     'measurement_valid': False})
        if measurement['world_profile']['sha256'] != world_profile['content_sha256']:
            return ('the measurement %s is not of this world profile (ref %s, profile %s): nothing is read from it' % (
                measurement['measurement_id'], measurement['world_profile']['sha256'], world_profile['content_sha256']),
                {'matching_profile_refs': 0, 'required_matching_profile_refs': 1,
                 'measurement_profile_sha256': measurement['world_profile']['sha256'], 'profile_sha256': world_profile['content_sha256'],
                 'measurement_valid': True})
        seal = _epoch(measurement['stage']['sealed_at'])
        late = [s['evidence_id'] for s in measurement['segments'] if _epoch(s['end']) > seal]
        if late:
            last = max(_epoch(s['end']) for s in measurement['segments'])
            return ('measurement %s: segments %s end after the stage seal %s: not sealed pre-injection evidence' % (
                measurement['measurement_id'], late, measurement['stage']['sealed_at']),
                {'segments_after_seal': len(late), 'segments': len(measurement['segments']), 'seconds_after_seal': last - seal,
                 'measurement_valid': True})
        return None

    # ------------------------------------------------------------ science
    def science(self, world_profile, measurement=None, overrides=None, policy=None, target=None):
        """The F09 derivation for one I1 world (+ measurement, + I3 policy): see the module docstring. `overrides` is accepted for the
        hook's sake; F09 reads nothing from it (I1 rev 1.2 carries the edge timeouts and the targeted load is in the traffic_plan)."""
        from v2 import families as table
        bad_measurement = self._check_inputs(world_profile, measurement, policy)
        if bad_measurement is not None:
            measurement = None            # unusable: refused TELEMETRY below with its numbers, never read
        p = world_profile
        elig, excl = eligibility(p)
        at_decl = p['produced_at'] if measurement is None else _earlier(p['produced_at'], measurement['stage']['sealed_at'])
        S = {'family': self.code, 'actuator': self.actuator, 'world_id': p['world']['world_id'], 'target': None, 'eligible': elig,
             'excluded': excl, 'refusals': [], 'params': {}, 'checks': {}, 'amplification': None, 'notes': [], 'measures': [],
             'safety_screens': [], 'contract_bounds': {}, 'policy_entry_missing': None, 'at_declared': at_decl,
             'quiescence': {'queue': False, 'datastore': True, 'rules': None}, 'v1_reference': dict(V1_REFERENCE)}

        def refuse(cls, reason, **nums):
            S['refusals'].append({'class': cls, 'reason': reason, 'numbers': {k: _num(v) for k, v in sorted(nums.items())}})
        tel = p['telemetry']
        avail = set(tel.get('required') or []) | set(tel.get('optional') or [])
        S['observable_signals'] = [x for x in table.FAMILIES['F09']['telemetry'] if x in avail] or ['metrics']
        n_minio = sum(1 for s in p['services'] if minio_slots(s))
        if not elig:
            refuse('TOPOLOGY', 'no eligible target: %d of %d services have a MinIO datastore slot (%s); none has replicas and a request '
                   'path' % (n_minio, len(p['services']), ' | '.join(MINIO_TECHNOLOGIES)),
                   services=len(p['services']), services_with_minio_slot=n_minio, eligible_targets=0)
            return S
        fd = p['traffic_plan']['front_door']['service']
        if target is not None and not isinstance(target, str):
            raise TypeError('target must be a "<service>/<slot>" string, got %s' % type(target).__name__)
        tgt = self._target(p, measurement, elig, target)
        if tgt is None:
            refuse('TOPOLOGY', 'requested target %s is not an eligible F09 target of %s (eligible: %s)' % (
                target, p['world']['world_id'], ', '.join('%s/%s' % (t['service'], t['slot']) for t in elig)),
                eligible_targets=len(elig), requested_target_eligible=False)
            return S
        S['target'] = tgt
        svc = next(s for s in p['services'] if s['name'] == tgt['service'])
        rc = svc.get('runtime_control')
        S['runtime_control'] = dict(rc) if rc is not None else (
            {'value': True, 'provenance': 'DECLARED', 'source': SRC_RUNTIME} if p['world']['source'] == 'worldgen' else None)
        if p['world']['source'] != 'worldgen':
            refuse('EXECUTOR', 'DATASTORE_LATENCY is an arena-node runtime intervention (requires runtime_control); world %s is a %s '
                   'world, which the arena executor cannot run (world_planner executor_support)' % (p['world']['world_id'],
                                                                                                 p['world']['source']),
                   eligible_targets=len(elig), runtime_control=bool(rc and rc['value']))
        elif rc is not None and not rc['value']:
            refuse('EXECUTOR', 'services[%s].runtime_control is false (%s, %s): the workload does not accept the runtime delay' % (
                svc['name'], rc['provenance'], rc.get('source', 'I1')), eligible_targets=len(elig), runtime_control=False)
        if 'metrics' not in avail:
            refuse('TELEMETRY', 'the world exposes no metrics signal: %s cannot be observed' % DSHIST, signals_available=len(avail))
        consumer = [q for q in svc['queue_slots'] if q['role'] == 'consumer']
        if consumer:
            S['quiescence'] = {'queue': True, 'datastore': True, 'rules': QUEUE_RULES.get(consumer[0]['technology'], 'R0-R5')}
            S['notes'].append('target %s consumes queue slot %s: the client-path delay slows its handler, so queue quiescence %s is '
                              'required' % (svc['name'], consumer[0]['slot'], S['quiescence']['rules']))
        prm = S['params']
        prm['sync_timeout_headroom'] = _pnum(SYNC_TIMEOUT_HEADROOM, 'DECLARED', SRC_HEADROOM, at=at_decl, unit='fraction')
        prm['latency_ms_actuator_min'] = _pnum(ACTUATOR_LATENCY_MS[0], 'DECLARED', SRC_ACTUATOR, at=at_decl, unit='ms')
        prm['latency_ms_actuator_max'] = _pnum(ACTUATOR_LATENCY_MS[1], 'DECLARED', SRC_ACTUATOR, at=at_decl, unit='ms')
        prm['coverage'] = _pnum(1.0, 'DECLARED', SRC_COVERAGE, at=at_decl, unit='fraction')
        prob = policy_problem(policy)
        S['policy_rule'] = None
        if prob is None:
            rule, entry, _ = policy_rule(policy)
            S['policy_rule'] = {'rule': list(rule), 'entry': entry}
        else:
            S['policy_entry_missing'] = POLICY_ENTRY
            refuse('POLICY', prob[0], **prob[1])
        self._screens(S, None)
        self._measures(S, None, None)
        if sync_paths(p, svc['name']) is None:
            refuse('TOPOLOGY', 'a synchronous call cycle on the way to %s: the added latency per front-door request is unbounded' %
                   svc['name'], sync_paths=None)
            return S
        if bad_measurement is not None:
            refuse('TELEMETRY', bad_measurement[0], eligible_targets=len(elig), **bad_measurement[1])
            return S
        if measurement is None:
            refuse('TELEMETRY', 'no pre-injection world-measurement: the slot p95, its bucket and the healthy worst latencies that '
                   'derive latency_ms are unmeasured', measurement_segments=0, eligible_targets=len(elig))
            return S
        self._measured(S, p, measurement, policy, svc, fd, at_decl, refuse)
        return S

    @staticmethod
    def _target(p, measurement, elig, target):
        if target is not None:
            svc, _, slot = target.partition('/')
            t = next((t for t in elig if t['service'] == svc and t['slot'] == slot), None)
            return t                      # None: not eligible (refused TOPOLOGY by science())
        if measurement is not None:   # the first eligible target the measurement carries segment.slots data for
            fd = p['traffic_plan']['front_door']['service']
            for t in elig:
                if read_measurement(measurement, t['service'], t['slot'], fd)['slot'] is not None:
                    return t
        return elig[0]

    def _measured(self, S, p, measurement, policy, svc, fd, at_decl, refuse):
        tgt = S['target']
        key = slot_key(tgt['service'], tgt['slot'])
        M = read_measurement(measurement, tgt['service'], tgt['slot'], fd)
        prm = S['params']
        at = M['slot_end'] or M['end']
        ev = ','.join(M['slot_ids'] or M['ids'])
        S['evidence_ids'] = M['ids']
        S['at_measured'] = at
        profile_ref = 'world-profile:%s' % p['content_sha256'][:12]
        H = M['slot']
        if M['bounds_mismatch']:
            refuse('TELEMETRY', 'histogram bucket layouts differ between segments for %s: the pooled histogram is undefined' %
                   ', '.join(M['bounds_mismatch']), segments=len(measurement['segments']), series_mismatched=len(M['bounds_mismatch']))
            return
        if H is None or not M['ops'] or M['slot_duration_s'] <= 0:
            refuse('TELEMETRY', 'the measurement carries no segment.slots[%s] datastore series (ops, latency, histogram_bounds_s): the '
                   'baseline slot p95 is unmeasured' % key,
                   segments=len(measurement['segments']), slot_histogram=H is not None, slot_op_windows=len(M['ops']))
            return
        rate = sum(M['ops']) / M['slot_duration_s']
        phi, disp, rho = dispersion(M['ops'])
        x0 = H.quantile(P95)
        lo0, hi0 = H.bucket_at(P95)
        smax = H.support_max()
        g_max = max(M['gaps'] + [float(p['telemetry_cadence']['scrape_interval_s'])])
        de = next((e for e in p['dependency_graph']['edges'] if e['kind'] == 'datastore' and e['from'] == tgt['service']
                   and e['slot'] == tgt['slot']), {})
        tgt_req = sum(M['target_req'])
        if de.get('ops_per_request') is not None:
            m_rec = _edge_fact(de, 'ops_per_request', False, None, None, at_decl, profile_ref)
            m_bar = float(m_rec['value'])
        else:
            m_bar = sum(M['ops']) / tgt_req if tgt_req > 0 else None
            m_rec = _pnum(_num(m_bar), 'MEASURED', 'sum(segment.slots[%s].ops) / sum(segment.services[%s].requests)' % (key, tgt['service']),
                          at=at, unit='count', evidence_id=ev) if m_bar is not None else None
        m_max = max(1, math.ceil(m_bar - 1e-9)) if m_bar else 1
        fd_rate = sum(M['fd_req']) / M['duration_s'] if M['duration_s'] > 0 else 0.0
        Ht = M['target_hist'] if M['target_hist'] is not None else M['fd_hist']
        W_t = Ht.support_max() if Ht is not None else math.inf
        S['measured'] = {'slot_p95_s': _r(x0), 'p95_bucket': [_num(lo0), _num(hi0)], 'support_max_s': _num(smax),
                         'slot_op_rate_per_s': _r(rate), 'variance_inflation': _r(phi), 'slot_hist_count': int(H.n),
                         'slot_ops_count': int(sum(M['ops'])), 'scrape_gap_max_s': g_max, 'ops_per_request_mean': _num(m_bar),
                         'ops_per_request_max': m_max, 'front_door_rps': _r(fd_rate), 'target_healthy_worst_s': _num(W_t)}
        if not (math.isfinite(hi0) and math.isfinite(smax)):
            refuse('TELEMETRY', 'the healthy slot p95 or slot support lies in the +Inf bucket: the histogram cannot resolve the slot '
                   'latency', p95_bucket_hi_s=hi0, support_max_s=smax)
            return
        B = delay_budget(p, tgt['service'], M, m_max, at_decl, profile_ref)
        S['budget'] = {'d_max_ms': _num(B['d_max']), 'n_front_door': B['n_fd'], 'constraints': len(B['constraints']),
                       'binding_edge': B['binding']['edge'] if B['binding'] else None, 'missing_timeouts': list(B['missing_timeouts'])}
        prm.update({
            'slot_p95_s': _pnum(_r(x0), 'MEASURED', 'histogram_quantile(0.95) of I1 segment.slots[%s].latency (%s), the measured healthy '
                                'slot.p95' % (key, DSHIST), at=at, n=int(H.n), ci=[_r(lo0), _r(hi0)], unit='s', evidence_id=ev),
            'slot_p95_bucket_width_s': _pnum(_r(hi0 - lo0), 'MEASURED', 'FULL width of the segment.slots[%s].histogram_bounds_s bucket '
                                             'holding the healthy slot p95 (histogram resolution)' % key, at=at, unit='s', evidence_id=ev),
            'slot_support_max_s': _pnum(_r(smax), 'MEASURED', 'upper edge of the highest non-empty segment.slots[%s].latency bucket' % key,
                                        at=at, unit='s', evidence_id=ev),
            'slot_op_rate_per_s': _pnum(_r(rate), 'MEASURED', 'sum(segment.slots[%s].ops) / slot segment duration' % key, at=at,
                                        n=sum(M['ops']), unit='per_s', evidence_id=ev),
            'slot_ops_variance_inflation': _pnum(_r(phi), 'MEASURED', 'index of dispersion %.4g x AR(1) (1 + rho) / (1 - rho), rho %.4g, '
                                                 'of the per-window slot ops series (effective sample size n / phi)' % (disp, rho),
                                                 at=at, n=len(M['ops']), evidence_id=ev),
            'scrape_gap_max_s': _pnum(_r(g_max), 'MEASURED', 'max(scrape.gaps_s, telemetry_cadence.scrape_interval_s)', at=at, unit='s',
                                      evidence_id=','.join(M['ids'])),
            'front_door_rps': _pnum(_r(fd_rate), 'MEASURED', 'sum(segment.target.requests) / segment duration (the Gate-A load)', at=at,
                                    unit='rps', evidence_id=','.join(M['ids'])),
            'slot_ops_per_request_max': _pnum(m_max, 'ESTIMATE', 'max(1, ceil(slot ops per target request mean %s)); I1 carries no '
                                              'per-request maximum' % ('%.4g' % m_bar if m_bar else 'n/a'), at=at, unit='count')})
        if m_rec is not None:
            prm['slot_ops_per_request_mean'] = m_rec
        obk, n_ops = M['ops_by_kind'], sum(M['ops'])
        if obk and n_ops > 0:   # I1 1.5 ops_by_kind: the delay precedes the op switch (executor.go), so every kind is delayed
            for kind, c in sorted(obk.items()):
                prm['slot_op_share_%s' % kind] = _pnum(_r(c / n_ops), 'MEASURED', 'sum(segment.slots[%s].ops_by_kind.%s) / sum(ops) '
                                                       '(I1 1.5)' % (key, kind), at=at, n=c, unit='fraction', evidence_id=ev)
            prm['coverage'] = _pnum(_r(sum(obk.values()) / n_ops), 'MEASURED', '%s; measured: the delayed kinds %s carry %d of the %d '
                                    'slot ops (segment.slots[%s].ops_by_kind)' % (SRC_COVERAGE, '+'.join(sorted(obk)), sum(obk.values()),
                                                                                n_ops, key), at=at, n=n_ops, unit='fraction',
                                    evidence_id=ev)
            S['measured']['ops_by_kind'] = dict(sorted(obk.items()))
        if B['n_fd'] > 0:
            prm['target_slot_ops_per_front_door_request'] = _pnum(B['n_fd'], 'ESTIMATE', 'N_fd: sum over sync paths of the product of '
                                                                  'ceil(edge calls per request) x slot ops per target request max',
                                                                  at=at, unit='count')
        if B['retries_max'] is not None:
            r, e = B['retries_max']
            prm['caller_retries_max'] = dict(r, unit='count', source='%s (max over the sync edges into delayed services; edge %s -> %s)' % (
                r['source'], e['from'], e['to']))
        if B['missing_timeouts']:
            refuse('MECHANISM', 'caller timeout_ms is unknown for %d sync edge(s) into delayed services (%s): the I1 edges carry none and '
                   'the world is not a worldgen world, so the delay bound is unknown' % (len(B['missing_timeouts']),
                                                                                       ', '.join(B['missing_timeouts'])),
                   edges_missing_timeout=len(B['missing_timeouts']), constraints=len(B['constraints']))
            return
        b = B['binding']
        if b is not None:
            if not math.isfinite(b['W']):
                refuse('TELEMETRY', 'the healthy worst latency of %s (%s) is unmeasured or in the +Inf bucket: the caller-timeout budget '
                       'cannot be bounded' % (b['edge'], b['W_src']), healthy_worst_latency_s=b['W'])
                return
            prm['caller_timeout_ms'] = dict(b['timeout'], unit='ms', source='%s [binding edge %s]' % (b['timeout']['source'], b['edge']))
            prm['healthy_worst_latency_s'] = _pnum(_r(b['W']), 'MEASURED', 'upper edge of the highest non-empty bucket of %s (binding '
                                                   'edge %s)' % (b['W_src'], b['edge']), at=at, unit='s', evidence_id=','.join(M['ids']))
            prm['binding_callee_slot_ops_per_request'] = _pnum(b['N'], 'ESTIMATE', 'N of the binding callee (%s)' % b['edge'], at=at,
                                                               unit='count')
        d_max = B['d_max']
        S['measured']['latency_ms_max'] = d_max
        prm['latency_ms_max'] = _pnum(max(d_max, 0), 'ESTIMATE', ('min over the sync edges into delayed services and the front-door route '
                                                                  'of floor((%.3g x timeout - W_callee) / N_callee); binding %s: (%.3g x '
                                                                  '%.4g s - %.4g s) / %d' % (
                                                                      SYNC_TIMEOUT_HEADROOM, b['edge'], SYNC_TIMEOUT_HEADROOM,
                                                                      float(b['timeout']['value']) / 1000, b['W'], b['N'])) if b else
                                      'no sync caller of the target: bounded by the actuator max only', at=at, unit='ms')
        self._screens(S, d_max)
        if d_max < ACTUATOR_LATENCY_MS[0]:
            refuse('MECHANISM', 'no admissible delay: on %s the callee healthy worst latency %.4g s already uses the caller-timeout '
                   'headroom %.3g x %d ms (%d slot ops per callee request)' % (b['edge'], b['W'], SYNC_TIMEOUT_HEADROOM,
                                                                              int(b['timeout']['value']), b['N']),
                   latency_ms_max=d_max, healthy_worst_latency_s=b['W'], caller_timeout_ms=int(b['timeout']['value']),
                   callee_slot_ops_per_request=b['N'], sync_timeout_headroom=SYNC_TIMEOUT_HEADROOM)
        if S['policy_rule'] is None:   # POLICY already refused: quantify it with the policy-free facts of this world
            for r in S['refusals']:
                if r['class'] == 'POLICY':
                    r['numbers'].update(slot_p95_s=_num(x0), latency_ms_max=_num(d_max), slot_op_rate_per_s=_num(rate))
            self._measures(S, None, None)
            return
        rule, entry = tuple(S['policy_rule']['rule']), S['policy_rule']['entry']
        self._checks(S, p, H, policy, rule, entry, x0, lo0, hi0, rate, phi, g_max, B, W_t, m_max, m_bar, d_max, M, at, ev, fd_rate, refuse)

    def _checks(self, S, p, H, policy, rule, entry, x0, lo0, hi0, rate, phi, g_max, B, W_t, m_max, m_bar, d_max, M, at, ev, fd_rate,
                refuse):
        P = _policy_numbers(policy)
        prm, dur = S['params'], p['durations']
        at_pol = _later(policy['declared_at'], entry.get('declared_at'))
        at_der = _later(at, at_pol)
        z_pow = _ND.inv_cdf(policy['power'])
        T_w = float(dur['fault_s']) - 2 * g_max
        T_b = float(dur['baseline_s']) - g_max
        n_w, n_b = (planned_count(rate, t, phi, z_pow) for t in (T_w, T_b))
        n_meas = int(min(H.n, sum(M['ops'])) / phi)
        n_suff = n_sufficient(P['a_side'])
        prm.update({
            'alpha_check': _pnum(_r(P['alpha_check']), 'DECLARED', 'min(policy %s alpha, Holm family_wise.alpha / %d checks): the Holm '
                                 'first step, the prospective worst case' % (policy['policy_id'], P['m']), at=at_pol, unit='probability'),
            'effect_window_s': _pnum(_r(T_w), 'MEASURED', 'durations.fault_s - 2 x scrape_gap_max_s', at=at, unit='s',
                                     evidence_id=','.join(M['ids'])),
            'baseline_window_s': _pnum(_r(T_b), 'MEASURED', 'durations.baseline_s - scrape_gap_max_s', at=at, unit='s',
                                       evidence_id=','.join(M['ids'])),
            'effect_window_ops_eff': _pnum(n_w, 'MEASURED', 'floor((rate T - z_power sqrt(phi rate T)) / phi)', at=at_der, unit='count',
                                           evidence_id=ev),
            'baseline_window_ops_eff': _pnum(n_b, 'MEASURED', 'as effect_window_ops_eff over the baseline window', at=at_der, unit='count',
                                             evidence_id=ev),
            'sufficient_ops': _pnum(n_suff, 'DECLARED', 'ceil(ln(alpha_check / 2) / ln 0.95): distribution-free p95 order-statistic '
                                    'bound', at=at_pol, unit='count')})
        S['checks']['holm'] = {'method': 'holm', 'family': list(HOLM_CHECKS), 'family_wise_alpha': P['fw_alpha'],
                               'prospective_alpha_per_check': _r(P['alpha_check']), 'controlled': self._controlled(),
                               'not_in_family': 'validity guards (downstream_retry_fraction, caller_visible_error_ratio_delta, '
                                                'ns_internal_http_rate_ratio) invalidate the episode; they are not hypothesis tests'}

        def insufficient(pairs, **extra):
            short = [(k, n) for k, n in pairs if n < n_suff]
            if short:
                refuse('STATISTICAL_POWER', 'sample insufficiency: %s effective slot operations below the distribution-free p95 floor %d '
                       '(rate %.4g /s, variance inflation %.3g)' % (', '.join('%s %d' % kn for kn in short), n_suff, rate, phi),
                       n_effect=n_w, n_baseline=n_b, n_measurement_eff=n_meas, n_sufficient=n_suff, slot_op_rate_per_s=rate,
                       variance_inflation=phi, effect_window_s=T_w, **extra)
            return bool(short)
        if insufficient((('effect', n_w), ('baseline', n_b), ('measurement', n_meas))):
            return
        # ---- the minimum effect (I3 policy term, full-width resolution floor, noise floor)
        mde = minimum_effect(H, x0, rule, n_w, n_b, P['alpha_check'])
        b = mde['value']
        prov_b = 'DECLARED' if (rule[0] == 'absolute' and mde['binding'] == 'policy') else 'MEASURED'
        prm['min_effect_s'] = _pnum(_r(b), prov_b, 'max(policy term, resolution floor, noise floor) = max(%.4g, %.4g, %.4g) s, binding %s; '
                                    'policy %s %s: %s %s%s' % (
                                        mde['terms']['policy'], mde['terms']['resolution_floor'], mde['terms']['noise_floor'],
                                        mde['binding'], policy['policy_id'], POLICY_ENTRY, entry['form'], entry['value'],
                                        ' x slot_p95_s' if rule[0] == 'slot.p95' else ' s'),
                                    at=at_der if prov_b == 'MEASURED' else at_pol, unit='s',
                                    evidence_id=ev if prov_b == 'MEASURED' else None)
        prm['min_effect_policy_term_s'] = _pnum(_r(mde['terms']['policy']), 'MEASURED' if rule[0] == 'slot.p95' else 'DECLARED',
                                                ('policy value %s x slot_p95_s (r6 r3 R6-4.1)' % entry['value']) if rule[0] == 'slot.p95'
                                                else 'policy absolute %s s' % entry['value'], at=at_der if rule[0] == 'slot.p95' else at_pol,
                                                unit='s', evidence_id=ev if rule[0] == 'slot.p95' else None)
        if math.isfinite(mde['terms']['resolution_floor']):
            prm['min_effect_resolution_floor_s'] = _pnum(_r(mde['terms']['resolution_floor']), 'MEASURED', 'w_b + w_s: FULL widths of the '
                                                         'buckets holding the healthy p95 and the shifted p95 + min_effect_s', at=at,
                                                         unit='s', evidence_id=ev)
        if math.isfinite(mde['terms']['noise_floor']):
            prm['min_effect_noise_floor_s'] = _pnum(_r(mde['terms']['noise_floor']), 'MEASURED', 'z_{1 - alpha_check/2} x sqrt(0.95 x 0.05 '
                                                    'x (1/n_effect + 1/n_baseline)) / f(slot p95), f = bucket mass / full bucket width '
                                                    '(order-statistic model; parametric)', at=at_der, unit='s', evidence_id=ev)
        if not math.isfinite(b):
            refuse('TELEMETRY', 'the slot p95 shifted by the minimum effect lies beyond the top finite bucket %.4g s: the resolution '
                   'floor is unbounded' % H.top_finite(), top_finite_bucket_s=H.top_finite(), slot_p95_s=x0)
            return
        # ---- effect (non-inferiority): H0 delta <= b; H1 delta = latency_ms / 1000
        c_e = upper_edge_of(H, H.bucket_at(p_hi(n_w, P['a_side']))[1] + b) - H.bucket_at(p_lo(n_b, P['a_side']))[0]
        d_res = resolvable_ms(H, n_w, n_b, c_e, P['b_side']) if math.isfinite(c_e) else None
        if d_res is None:
            refuse('STATISTICAL_POWER', 'effect check unpowered: no delay within the finite slot histogram (top %.4g s) is detected at power '
                   '%.3g against H0 delta <= %.4g s (criterion %s s)' % (H.top_finite(), policy['power'], b, _num(c_e)),
                   min_effect_s=b, criterion_s=c_e, power_required=policy['power'], top_finite_bucket_s=H.top_finite(),
                   n_effect=n_w, n_baseline=n_b)
            return
        d_star = max(ACTUATOR_LATENCY_MS[0], math.ceil(b * 1000 - 1e-9), d_res)
        pw = power_lb(H, n_w, n_b, d_star / 1000.0, c_e)
        T_r = float(dur['observation_s']) - in_flight_s(B, d_star, W_t if math.isfinite(W_t) else 0.0, m_max) - 2 * g_max
        n_r = planned_count(rate, T_r, phi, z_pow)
        prm['recovery_window_s'] = _pnum(_r(T_r), 'MEASURED', 'durations.observation_s - worst in-flight latency of a delayed request '
                                         '(max over bounded callees of W + N x latency_ms) - 2 x scrape_gap_max_s', at=at_der, unit='s',
                                         evidence_id=','.join(M['ids']))
        prm['recovery_window_ops_eff'] = _pnum(n_r, 'MEASURED', 'as effect_window_ops_eff over the recovery window', at=at_der,
                                               unit='count', evidence_id=ev)
        if insufficient((('recovery', n_r),), n_recovery=n_r, recovery_window_s=T_r):
            return
        u_shift = H.bucket_at(p_hi(n_w, P['b_side']))[1] + d_star / 1000.0
        prm['effect_criterion_s'] = _pnum(_r(c_e), 'MEASURED', 'upper edge of the bucket of Q(p_hi(n_effect, alpha_check/2)) + min_effect_s '
                                          '- lower edge of the bucket of Q(p_lo(n_baseline, alpha_check/2)): full-width worst-case bucket '
                                          'placement under H0 delta <= min_effect_s', at=at_der, unit='s', evidence_id=ev)
        prm['power_lb_at_latency_ms'] = _pnum(_r(pw), 'MEASURED', 'worst-case (bucket-placement) power at delta = latency_ms from exact '
                                              'binomial order-statistic bounds', at=at_der, unit='probability', evidence_id=ev)
        prm['resolvable_effect_ms'] = _pnum(d_res, 'MEASURED', 'smallest whole-ms shift detected at the policy power against H0 delta <= '
                                            'min_effect_s, every bucket placed adversarially', at=at_der, unit='ms', evidence_id=ev)
        S['checks']['effect'] = {
            'metric': METRIC, 'series': 'slot', 'direction': 'increase',
            'meaning': 'the target slot operations became slower by more than the minimum effect: the slot p95 rose (client-path delay '
                       'inside datastore_duration_seconds)',
            'H0': 'partial or no injection: delta p95 <= min_effect_s %.4g s' % b,
            'H1': 'full injection: delta p95 = latency_ms / 1000 = %.4g s (a pure shift)' % (d_star / 1000.0),
            'decision': 'reject H0 (EFFECT) iff measured window slot p95 - baseline slot p95 > criterion %.4g s' % c_e,
            'criterion_s': _r(c_e), 'min_effect_s': _r(b), 'min_effect_binding': mde['binding'], 'latency_ms': d_star,
            'type_I': 'P(reject | delta <= min_effect_s) <= alpha_check %.4g: two exact-binomial order-statistic events at alpha_check / 2 '
                      'each, full-width bucket placement worst case' % P['alpha_check'],
            'power_at_latency_ms_lb': _r(pw), 'power_required': policy['power'], 'resolvable_effect_ms': d_res,
            'sample_rule': 'effective slot ops >= %d in the effect, baseline and recovery windows and in the measurement' % n_suff,
            'INFEASIBLE': 'before the run: no powered latency_ms within the finite histogram, effective ops < %d, the faulted p95 beyond the '
                          'top finite bucket, or latency_ms > latency_ms_max %d' % (n_suff, d_max),
            'INCONCLUSIVE': 'after the run: realized effective ops in a window < %d, a scrape gap in a window > %.4g s, the measured window '
                            'p95 in the +Inf bucket, or a validity guard tripped (retries / caller errors above baseline: not a pure '
                            'latency mechanism)' % (n_suff, g_max)}
        if u_shift > H.top_finite():
            refuse('TELEMETRY', 'the faulted slot p95 (up to %.4g s) would fall beyond the top finite bucket %.4g s: unresolvable' % (
                u_shift, H.top_finite()), faulted_p95_upper_s=u_shift, top_finite_bucket_s=H.top_finite(), latency_ms=d_star)
        # ---- recovery: H0 residual slowdown >= b; H1 recovered (the delay expires at its TTL deadline)
        tau = H.bucket_at(p_hi(n_r, P['b_side']))[1] - H.bucket_at(p_lo(n_b, P['b_side']))[0]
        rec_ok = detects(H, n_r, n_b, b, tau, P['a_side'])
        prm['recovery_tolerance_s'] = _pnum(_r(tau), 'MEASURED', 'upper edge of the bucket of Q(p_hi(n_recovery, beta/2)) - lower edge of '
                                            'the bucket of Q(p_lo(n_baseline, beta/2))', at=at_der, unit='s', evidence_id=ev)
        S['checks']['recovery'] = {
            'metric': METRIC, 'series': 'slot', 'direction': 'decrease',
            'meaning': 'the slot returned to its healthy latency after the actuator TTL deadline (TARGET_NATIVE_TTL)',
            'H0': 'not recovered: a residual slowdown delta p95 >= min_effect_s %.4g s persists' % b,
            'H1': 'recovered: delta p95 = 0 (the client-path delay is removed entirely at its deadline)',
            'decision': 'reject H0 (RECOVERED) iff measured recovery-window slot p95 - baseline slot p95 <= tolerance %.4g s' % tau,
            'tolerance_s': _r(tau), 'window_s': _r(T_r), 'n_recovery_eff': n_r,
            'type_I': 'P(declare recovered | residual >= min_effect) <= alpha_check %.4g (full-width worst-case buckets): %s' % (
                P['alpha_check'], 'holds' if rec_ok else 'DOES NOT HOLD'),
            'power': 'P(declare recovered | recovered) >= %.3g by construction (beta / 2 per order-statistic event)' % policy['power'],
            'INFEASIBLE': 'before the run: the Type I bound fails at the planned recovery samples, or effective ops < %d' % n_suff,
            'INCONCLUSIVE': 'after the run: realized effective ops < %d or a scrape gap > %.4g s in the recovery window' % (n_suff, g_max)}
        if not rec_ok:
            refuse('STATISTICAL_POWER', 'recovery check cannot bound its Type I at alpha_check %.4g: a residual slowdown of min_effect '
                   '%.4g s is not separable from the tolerance %.4g s at %d recovery ops' % (P['alpha_check'], b, tau, n_r),
                   tolerance_s=tau, min_effect_s=b, n_recovery=n_r, alpha_check=P['alpha_check'])
        # ---- the injected delay
        if d_star > d_max:
            bb = B['binding']
            refuse('MECHANISM', 'latency_ms %d (the smallest powered delay) exceeds the caller-timeout budget %d ms: callers would time out '
                   'and retry, so the fault would stop being pure slot latency (binding %s: headroom %.3g x timeout %d ms, callee healthy '
                   'worst %.4g s, %d slot ops per callee request)' % (d_star, d_max, bb['edge'], SYNC_TIMEOUT_HEADROOM,
                                                                     int(bb['timeout']['value']), bb['W'], bb['N']),
                   latency_ms=d_star, latency_ms_max=d_max, healthy_worst_latency_s=bb['W'], callee_slot_ops_per_request=bb['N'],
                   caller_timeout_ms=int(bb['timeout']['value']))
        prm['latency_ms'] = _pnum(d_star, 'MEASURED', 'max(ceil(min_effect_s x 1000), resolvable_effect_ms): the smallest whole-ms delay '
                                  'detected at the policy power against H0 delta <= min_effect_s; admissible iff <= latency_ms_max',
                                  at=at_der, unit='ms', evidence_id=ev)
        # ---- the load floor the samples need (contract_builder extra_bounds: a lower floor on the front-door rate)
        r_need = rate_needed(n_suff, min(T_w, T_b, T_r), phi, z_pow)
        lam_lo = fd_rate * r_need / rate if rate > 0 else math.inf
        if math.isfinite(lam_lo) and lam_lo > 0:
            S['contract_bounds']['front_door_rps'] = {
                'lo': _r(lam_lo), 'unit': 'rps', 'class': 'STATISTICAL_POWER',
                'detail': 'F09 sample sufficiency: the slot op rate scales with the front-door rate (measured %.4g slot ops/s at %.4g rps); '
                          '%d effective slot ops in the shortest judged window %.4g s need %.4g slot ops/s (phi %.3g, z_power %.3g)' % (
                              rate, fd_rate, n_suff, min(T_w, T_b, T_r), r_need, phi, z_pow)}
        self._screens(S, d_max, d_star)
        self._measures(S, S['checks'], policy)
        S['amplification'] = self._amplification(p, M, S['target'], d_star, m_bar, T_w, T_b, P, z_pow, B)

    # ------------------------------------------------------------ I2 1.2 measures / safety screens
    @staticmethod
    def _measures(S, checks, policy):
        tgt, prm = S['target'], S['params']
        if not tgt:
            return
        base = {'service': tgt['service'], 'slot': tgt['slot'], 'quantile': P95}
        if 'slot_p95_s' in prm:
            base['slot_p95_s'] = prm['slot_p95_s']['value']
        q = ('histogram_quantile(0.95, sum by (le) (increase(%s{service=%s,datastore_slot=%s}[W]))) over window W' % (
            DSHIST, tgt['service'], tgt['slot']))
        eff = dict(base)
        rec = dict(base)
        if checks and 'effect' in checks:
            e, r = checks['effect'], checks.get('recovery') or {}
            eff.update(min_effect_s=e['min_effect_s'], min_effect_binding=e['min_effect_binding'], latency_ms=e['latency_ms'],
                       criterion_s=e['criterion_s'], alpha=prm['alpha_check']['value'], power=policy['power'],
                       power_lb=e['power_at_latency_ms_lb'], n_sufficient=prm['sufficient_ops']['value'],
                       window_s=prm['effect_window_s']['value'], baseline_window_s=prm['baseline_window_s']['value'],
                       policy_id=policy['policy_id'])
            if r:
                rec.update(min_effect_s=e['min_effect_s'], tolerance_s=r['tolerance_s'], alpha=prm['alpha_check']['value'],
                           power=policy['power'], window_s=r['window_s'], n_sufficient=prm['sufficient_ops']['value'],
                           policy_id=policy['policy_id'])
        elif S.get('policy_entry_missing'):
            eff['policy_entry_missing'] = rec['policy_entry_missing'] = S['policy_entry_missing']
        S['measures'] = [
            {'id': 'F09-M-EFFECT', 'role': 'effect', 'metric': METRIC, 'direction': 'increase', 'window': 'effect',
             'definition': '%s on the effect window minus the same on the baseline window; non-inferiority: H0 delta <= min_effect_s '
                           '(partial / no injection), H1 delta = latency_ms / 1000 (the full pure shift); min_effect_s = max(policy %s '
                           'term, full-width resolution floor, noise floor)' % (q, POLICY_ENTRY), 'params': eff},
            {'id': 'F09-M-RECOVERY', 'role': 'recovery', 'metric': METRIC, 'direction': 'decrease', 'window': 'recovery',
             'definition': '%s on the recovery window (after the TTL deadline) minus the same on the baseline window; H0 a residual '
                           'delta >= min_effect_s persists, H1 delta = 0' % q, 'params': rec}]

    @staticmethod
    def _screens(S, d_max, d_star=None):
        tgt = S['target']
        out = [{'id': 'F09-S-ACTUATOR-BOUNDS', 'class': 'SAFETY_CEILING', 'enforced_at': 'PLANNING',
                'description': 'latency_ms within the actuator ParamBound [%d, %d] ms' % ACTUATOR_LATENCY_MS, 'ref': SRC_ACTUATOR,
                'limit': {'op': '<=', 'value': ACTUATOR_LATENCY_MS[1]}}]
        if d_max is not None:
            out.append({'id': 'F09-S-CALLER-TIMEOUT', 'class': 'SAFETY_CEILING', 'enforced_at': 'PLANNING',
                        'description': 'latency_ms <= latency_ms_max %d: on every sync edge into a delayed service (and the front-door '
                                       'route) the callee healthy worst latency plus N x latency_ms stays within %.3g x the caller '
                                       'timeout, so no caller times out and no retry fires%s' % (
                                           d_max, SYNC_TIMEOUT_HEADROOM, '' if d_star is None else ' (planned %d ms)' % d_star),
                        'ref': SRC_HEADROOM, 'limit': {'op': '<=', 'value': d_max}})
        if tgt:
            out.append({'id': 'F09-S-AMPLIFICATION', 'class': 'ADMISSION', 'enforced_at': 'ADMISSION',
                        'description': 'safety admission uses the F09 amplification measured on this world (one single-member calibration '
                                       'injection on %s/%s); a class-pool or profile envelope value is comparative only' % (
                                           tgt['service'], tgt['slot'])})
            out.append({'id': 'F09-S-RETRY-GUARD', 'class': 'ADMISSION', 'enforced_at': 'RUNTIME', 'metric': 'downstream_retry_fraction',
                        'description': 'validity guard: retries on edges into delayed services stay at the healthy baseline (a rise '
                                       'means caller timeouts fired: the episode is INVALID, not FAIL)'})
        if S['quiescence']['queue']:
            out.append({'id': 'F09-S-QUEUE-QUIESCENCE', 'class': 'QUIESCENCE', 'enforced_at': 'ADMISSION',
                        'description': 'the target consumes a queue: queue quiescence %s before injection' % S['quiescence']['rules']})
        out.append({'id': 'F09-S-PROVIDER-OPT-IN', 'class': 'ADMISSION', 'enforced_at': 'LIVE_GATE',
                    'description': 'F-MINIO-LATENCY is IMPLEMENTED_UNVERIFIED: it runs only when the run configuration allows '
                                   'provider-unverified actuators (gate_a_policy.allow_provider_unverified); no named operator '
                                   '(Rule 4), never a planning refusal',
                    'ref': 'arena/internal/fault/actuator/unverified.go defMinIOLatency'})
        S['safety_screens'] = out

    @staticmethod
    def _controlled():
        from v2.iface import derivation as i3
        return i3.CONTROLLED

    @staticmethod
    def _amplification(p, M, tgt, d_star, m_bar, T_w, T_b, P, z_pow, B):
        r_ns = sum(M['ns_req']) / M['duration_s'] if M['duration_s'] > 0 else 0.0
        phi_ns = dispersion(M['ns_req'])[0]
        nw, nb = planned_count(r_ns, T_w, phi_ns, z_pow), planned_count(r_ns, T_b, phi_ns, z_pow)
        guard = math.exp(_ND.inv_cdf(1 - P['alpha_check']) * math.sqrt(phi_ns * (1.0 / max(nw, 1) + 1.0 / max(nb, 1))))
        w_u = M['target_hist'].mean() if M['target_hist'] is not None else math.nan
        conc = 1 + (m_bar or 1) * d_star / 1000.0 / w_u if (math.isfinite(w_u) and w_u > 0) else None
        env = p.get('resource_envelope') or {}
        fam = (env.get('fault_amplification_by_family') or {}).get('F09')
        rmax = int(B['retries_max'][0]['value']) if B['retries_max'] is not None else None
        return {
            'request_rate_predicted': 1.0,
            'request_rate_basis': 'open-loop arrivals and latency_ms <= latency_ms_max: no caller timeout, so no retry (retries fire only '
                                  'on failure); a pure delay leaves the internal request rate unchanged',
            'request_rate_if_timeouts_fired': (1 + rmax) if rmax is not None else None,
            'request_rate_if_timeouts_fired_basis': 'per edge into a delayed service: 1 + edges[].retries (max %s) attempts if the bound '
                                                    'were violated; excluded by F09-S-CALLER-TIMEOUT' % rmax,
            'internal_rate_ratio_guard': _r(guard),
            'guard_rule': 'episode INVALID (not FAIL) when ns_internal_http_rate_ratio > exp(z(1 - alpha_check) sqrt(phi_ns (1/n_w + '
                          '1/n_b))) or downstream_retry_fraction / caller_visible_error_ratio_delta rise above baseline',
            'target_concurrency_predicted': _r(conc) if conc is not None else None,
            'target_concurrency_basis': "Little's law at the target: in-flight (fault) / in-flight (healthy) = 1 + ops per request x "
                                        'latency / mean healthy target latency (memory held by in-flight requests; a sleep adds no cpu)',
            'envelope_value': (fam or {}).get('memory', env.get('fault_amplification')), 'envelope_source': env.get('envelope_source'),
            'per_world': False, 'status': 'MEASUREMENT_REQUIRED',
            'requirement': 'safety admission uses an F09 amplification measured on THIS world: max over cpu / memory / pods of peak '
                           '(fault) / peak (pre-fault) of one single-member F09 calibration injection at latency_ms %d on %s/%s; the '
                           'profile envelope value (class pool or ESTIMATE) is comparative only' % (d_star, tgt['service'], tgt['slot'])}

    # ------------------------------------------------------------ I2
    def requirements(self, world_profile, measurement=None, overrides=None, *, policy=None, target=None):
        """I2 fault-requirements.v1 (rev 1.2) for one I1 world profile (+ I1 measurement, + world-overrides, + I3 science policy, +
        target '<service>/<slot>'). REQUIREMENTS carries the eligible MinIO slots, the signals, measures[], safety_screens[],
        contract_bounds{}, the mechanism and every parameter the inputs derive; REFUSED carries the first refusal in REFUSAL_ORDER with
        its numbers (science() lists them all)."""
        from v2 import families as table
        from v2.iface import fault as i2
        _check_types(world_profile, measurement, policy, overrides)
        bad = profile_refusal(world_profile)
        if bad is not None:
            sur, reason, nums = bad
            rec = self.i2_refusal(sur, 'TOPOLOGY', reason, nums,
                                  notes=['the I2 world_profile reference is the sha256 of the supplied (invalid) object; world_id / '
                                         'produced_at are its own when well-formed, else placeholders',
                                         'V1 references (comparative only, never governing): %s' % V1_REFERENCE['source']])
            why = i2.validate(rec)
            if why:
                raise ValueError('F09 produced an invalid %s record: %s' % (i2.SCHEMA, '; '.join(why[:5])))
            return rec
        S = self.science(world_profile, measurement=measurement, overrides=overrides, policy=policy, target=target)
        p = world_profile
        fam = table.FAMILIES['F09']
        tgt = S['target']
        refs = sorted(S['refusals'], key=lambda r: REFUSAL_ORDER.index(r['class']))
        reaches_http = bool(tgt) and any(e['kind'] == 'sync_http' and e['to'] == tgt['service'] for e in p['dependency_graph']['edges'])
        moves = {METRIC: 'increase'}
        signals = [
            {'metric': METRIC, 'role': 'effect', 'direction': 'increase', 'series': 'slot',
             'notes': 'slot p95 vs the measured baseline (measure F09-M-EFFECT; full-width bucket resolution)'},
            {'metric': METRIC, 'role': 'recovery', 'direction': 'decrease', 'series': 'slot',
             'notes': 'back within the derived tolerance after the actuator TTL deadline (measure F09-M-RECOVERY)'},
            {'metric': 'slot_datastore_slow_fraction', 'role': 'mechanism', 'direction': 'increase', 'series': 'slot',
             'notes': 'corroboration: slot operations above the healthy support edge'},
            {'metric': 'downstream_retry_fraction', 'role': 'mechanism', 'direction': 'increase', 'series': 'edge',
             'notes': 'validity guard: stays at baseline (no caller timeout, no retry)'},
            {'metric': 'caller_visible_error_ratio_delta', 'role': 'mechanism', 'direction': 'increase', 'series': 'edge',
             'notes': 'validity guard: callers of the target see no extra failures'},
            {'metric': 'ns_internal_http_rate_ratio', 'role': 'mechanism', 'direction': 'increase', 'series': 'namespace',
             'notes': 'validity guard: request amplification predicted 1.0 under a pure delay'},
            {'metric': 'slot_op_rate_ratio', 'role': 'quiescence', 'direction': 'decrease', 'series': 'slot',
             'notes': 'stationary slot traffic before injection'},
            {'metric': 'ns_non2xx_ratio_delta', 'role': 'quiescence', 'direction': 'increase', 'series': 'namespace',
             'notes': 'no concurrent error episode before injection'}]
        if reaches_http:
            moves['target_http_p95_delta_s'] = 'increase'
            signals.insert(3, {'metric': 'target_http_p95_delta_s', 'role': 'mechanism', 'direction': 'increase', 'series': 'target',
                               'notes': 'propagation: the client service p95 rises by about ops per request x latency_ms'})
        if S['quiescence']['queue']:
            signals.append({'metric': 'slot_queue_depth_growth', 'role': 'quiescence', 'direction': 'increase', 'series': 'queue',
                            'notes': 'the target consumes a queue: queue quiescence %s before injection' % S['quiescence']['rules']})
        params = {k: v for k, v in S['params'].items() if not (refs and k == 'latency_ms')}
        notes = list(S['notes'])
        if tgt:
            notes.append('parameters refer to target %s/%s (%d eligible)' % (tgt['service'], tgt['slot'], len(S['eligible'])))
        if S.get('policy_entry_missing'):
            notes.append('policy entry missing, invalid or unsupported: %s (refusal class POLICY, iface 1.4)' % S['policy_entry_missing'])
        for name in ('effect', 'recovery'):
            c = S['checks'].get(name)
            if c:
                notes += ['%s H0: %s' % (name, c['H0']), '%s H1: %s' % (name, c['H1']), '%s decision: %s' % (name, c['decision'])]
        if S['amplification']:
            notes.append('amplification %s: %s' % (S['amplification']['status'], S['amplification']['requirement']))
        notes += ['also refused (%s): %s' % (r['class'], r['reason']) for r in refs[1:]]
        notes.append('V1 references (comparative only, never governing): %s' % V1_REFERENCE['source'])
        extra = {}
        if S['measures']:
            extra['measures'] = S['measures']
        if S['safety_screens']:
            extra['safety_screens'] = S['safety_screens']
        if S['contract_bounds'] and not refs:
            extra['contract_bounds'] = S['contract_bounds']
        rec = self.i2_record(
            p, status='REFUSED' if refs else 'REQUIREMENTS', refusal=refs[0] if refs else None,
            requires={'workload_kinds': list(fam['requires']['workload_kinds']), 'rbac': list(fam['requires']['rbac']),
                      'technology': list(fam['requires']['technology']), 'runtime_control': fam['requires']['runtime_control']},
            target_eligibility={'rule': 'a service (replicas >= 1, on a request path of the front door or a queue consumer) with a MinIO '
                                        'datastore slot (%s); the target is (client service, slot): the delay is added at the arena-node '
                                        'datastore-operation boundary' % ' | '.join(MINIO_TECHNOLOGIES),
                                'eligible': S['eligible'], 'excluded': S['excluded']},
            signals=signals, observable_signals=S['observable_signals'],
            mechanism={'description': 'DATASTORE_LATENCY client-path delay latency_ms on every operation of one MinIO slot of the target '
                                      'service, inside datastore_duration_seconds; self-expires at its absolute deadline '
                                      '(TARGET_NATIVE_TTL); MinIO is never touched', 'moves': moves, 'params': params},
            quiescence=S['quiescence'], notes=notes[:64], **extra)
        why = i2.validate(rec)
        if why:
            raise ValueError('F09 produced an invalid %s record: %s' % (i2.SCHEMA, '; '.join(why[:5])))
        return rec
