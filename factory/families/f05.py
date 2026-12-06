"""F05 family adapter (families/f05.py, owned by family workstream C-F05): F-REDIS-LATENCY (REDIS_SLOW).

The class attributes are today's behaviour, moved verbatim from smoke/adapters.py by the C0 split: plan build, template, authority
and seed grant. They are unchanged, so the F05 plan stays byte-identical. The interface is one pure, deterministic entry point:

  requirements(world_profile, measurement=None, overrides=None, *, policy=None)
      The I2 hook: a frozen fault-requirements.v1 (rev 1.2) record built through the base helpers (i2_record / i2_refusal), or a
      quantified refusal. It carries target eligibility, the I10 signals, measures[] (what Workstream A's compiler turns into contract
      criteria), safety_screens[], contract_bounds{}, the mechanism and its dated parameters, remediation none and datastore
      quiescence. With an I3 science-policy.v1 `policy`, alpha, power, the count assurance and the F05 minimum effect come ONLY from
      it, and the record carries the derived latency_ms, the minimum effects and the per-check thresholds and power. A GIVEN policy
      without a valid minimum_effect.F05.slot_datastore_p95_delta_s entry (or with an entry whose baseline quantity F05 does not
      measure) refuses with the iface 1.4 POLICY class, naming the entry. Without any policy the record is the policy-free one: it
      names the missing entry (measures[].params.policy_status) and carries no policy-derived value. There is no default and no V1
      fallback. A policy entry minimum_effect.F05.target_http_p95_delta_s (I10 1.4 lists F05 on it) adds the caller-visible measure
      F05-M-CALLER-EFFECT as a required effect criterion.
  The provisional acceptance() format is retired; _derive() is its internal successor and measures[] is the interface.

Mechanism (arena/internal/fault/actuator/f5_redislatency.go; intervention Registry.Datastore; datastore/executor.go):
  - redis.latency adds a constant client-path delay latency_ms (bounds 1..10000) to EVERY operation of one local Redis datastore slot
    of the target's arena-node, inside the operation's metrics interval (datastore_duration_seconds): coverage 1 by mechanism;
  - the Redis server is never touched; the intervention removes itself at its absolute deadline (TargetNativeTTL); remediation none;
  - under the fault the slot's latency law is the healthy one shifted by d, so the true slot p95 delta is exactly d;
  - the target request path carries k slot ops per request (k = measured slot op rate / target request rate): requests are delayed
    by ~max(1, k) d, on a fraction min(1, k) of requests (the caller-visible effect, target_http_p95_delta_s);
  - the executor (production.EligibleTargets) admits a REDIS_SLOW target only when it is a non-entry service with in-world sync
    callers whose timeout exceeds worst healthy call + latency_ms, and whose expected rate is >= 1.0 rps.

Caller timeouts come from I1 rev 1.1 dependency_graph.edges[].timeout_ms of every sync_http edge into the target. A missing edge
timeout refuses the target (MECHANISM CALLER_TIMEOUT_MISSING, fail closed). overrides['caller_timeouts_ms'] = [{from, to, timeout_ms}]
may only TIGHTEN a declared edge timeout (a looser or undeclared-edge override is ignored and noted); it is not a worldgen override,
so strip it before the overrides reach the executor (iface.executor OVERRIDES is closed).

Minimum effect (Workstream A policy, gen-a MDE_RULES F05: relative_to_baseline 0.5 x `slot.p95`, the measured healthy slot p95):
    MDE = max(policy term b, histogram floor h*, noise floor n*)
      b   = entry value x slot.p95 (or x the nominal effect d for a mechanism.nominal_effect.* entry, or the absolute value);
      h*  = the smallest v with v >= w_b + w(x + v): the FULL widths of the buckets holding the baseline p95 x and the shifted p95
            (the interpolation-bias bound of the two estimates; never half widths);
      n*  = z_{1 - alpha/2} x sd of the slot p95 delta between healthy windows of the judged lengths (alpha = family_wise.alpha).
  Every resolution term elsewhere is the full width R(v) = w_b + w(x + v).
Checks (one Holm family per episode, fixed per-check level alpha_i = min(alpha, family_wise.alpha / m), m = effect checks + 1):
  effect   H0: delta <= MDE (no effect of interest) vs H1: delta = d. EFFECT when observed > theta = MDE + R(MDE) + z_{1-alpha_i}
           se(MDE). Power at d is Phi((d - R(d) - theta) / se(d)) >= 1 - (1 - power) / k_effect. latency_ms is the smallest integer
           ms that powers every effect check and the recovery check, and stays <= the caller-timeout bound.
  recovery (rejection family) H0: residual 0 (the TTL removed the delay; the healthy law) vs H1: residual >= r. NOT_RECOVERED when
           observed > theta_r = z_{1-alpha_i} sd0_r (same law and layout under H0: equal interpolation bias). r = the smallest
           residual >= MDE whose check reaches the policy power with the full-width bias R(r); r <= d is required.
Sample sufficiency: n_eff = (op count the window reaches with probability count_assurance) / design effect >= n_min(alpha_i).
The V1 C12 criterion (slot p95 delta >= 0.24 s, recovery <= 0.1 s) is a labelled comparative reference only, never governing.
"""
import math
import os
from statistics import NormalDist

from factory import common

from .base import APPROVED, FamilyAdapter, _lr  # noqa: F401

P = 0.95                                  # the Q01 quantile (q01 export.quantile(0.95, ...))
PARAM_BOUNDS_MS = (1, 10000)              # f5_redislatency.go ParamBound latency_ms
EXECUTOR_MIN_TARGET_RPS = 1.0             # arena/internal/factory/controlled_fault_load.go ControlledFaultMinTargetRPS (executor rule)
INGRESS_CEILING_MILLI_RPS = 3000          # front door + targeted load (worldgen/overrides.go; iface STREAM bound)
GUARD_INTERNAL_CEILING_RPS = 300.0        # guard v4 internal ceiling (arena/internal/factory/guardbridge/guardbridge.go:101)
SLOT_METRIC, CALLER_METRIC = 'slot_datastore_p95_delta_s', 'target_http_p95_delta_s'
NOMINAL = 'mechanism.nominal_effect.'
V1_REFERENCE = {'governing': False, 'status': 'COMPARATIVE_REFERENCE_ONLY (never a floor, fallback, ceiling or veto)',
                'record': {'path': os.path.join(APPROVED, 'C12', 'Q01-V2-TOLERANCES.json'),
                           'sha256': 'ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b'},
                'effect': {'metric': SLOT_METRIC, 'op': '>=', 'value': 0.24},
                'recovery': {'metric': SLOT_METRIC, 'op': '<=', 'value': 0.1}}
CONTROLS = ('P(at least one false rejection among the m checks of THIS episode whose H0 is true) <= family_wise.alpha, by fixed '
            'per-check levels family_wise.alpha / m (Bonferroni = Holm step 1; conservative for Holm step-down), under the stated model: '
            'the shift mechanism, the full-width histogram bias bound, the normal approximation of the quantile rank, the measured design '
            'effect and a quiescent baseline. It does not bound the campaign-wide error, and it does not give each check or each valid '
            'fault episode a family_wise.alpha false-rejection probability.')
_N = NormalDist()


# ---------------------------------------------------------------- histogram and counting helpers (pure)

def hist_i1(lat, bounds):
    """(bounds, cumulative fractions at the finite bounds, n, +Inf mass) of an I1 latency map {le: cumulative increase} with its
    histogram_bounds_s. ValueError when the map is not cumulative over le, names a bucket outside the bounds, or is empty."""
    bounds = [float(b) for b in bounds]
    by = {}
    for le, c in lat.items():
        by[math.inf if le == '+Inf' else float(le)] = float(c)
    if any(k not in bounds for k in by if math.isfinite(k)):
        raise ValueError('a bucket is not in histogram_bounds_s')
    run, cum_abs = 0.0, []
    for b in bounds:
        run = by.get(b, run)
        cum_abs.append(run)
    total = by.get(math.inf, cum_abs[-1] if cum_abs else 0.0)
    if any(y < x for x, y in zip(cum_abs, cum_abs[1:])) or total < cum_abs[-1]:
        raise ValueError('latency buckets are not cumulative over le (derive convention)')
    if total <= 0:
        raise ValueError('no observation')
    return bounds, [c / total for c in cum_abs], total, (total - cum_abs[-1]) / total


def prom_quantile(bounds, cum, p=P):
    """Prometheus histogram_quantile over cumulative fractions at the finite bounds (first bucket from 0):
    (q, bucket lower, bucket upper, bucket mass), or None when the quantile is in the +Inf bucket."""
    lo, prev = 0.0, 0.0
    for b, c in zip(bounds, cum):
        if c >= p:
            q = b if c == prev else lo + (b - lo) * (p - prev) / (c - prev)
            return q, lo, b, c - prev
        lo, prev = b, c
    return None


def bucket_width(bounds, v):
    """Width of the finite bucket (lo, hi] that holds latency v (seconds); inf beyond the last finite bound."""
    prev = 0.0
    for b in bounds:
        if v <= b + 1e-15:
            return b - prev
        prev = b
    return math.inf


def histogram_floor(bounds, x):
    """h*: the smallest v > 0 with v >= w(x) + w(x + v) (full widths of the buckets holding x and x + v); inf when none exists."""
    w_b = bucket_width(bounds, x)
    best, lo = math.inf, 0.0
    for hi in bounds:
        v = max(w_b + (hi - lo), lo - x + 1e-9)
        if lo < x + v <= hi + 1e-15:
            best = min(best, v)
        lo = hi
    return best


def cdf_env(bounds, cum, x):
    """(lower, linear, upper) CDF values at x consistent with the measured buckets. Lower is the cum at the largest bound <= x,
    upper the cum at the smallest bound >= x, and linear is Prometheus' within-bucket model."""
    if x <= 0:
        return 0.0, 0.0, 0.0
    lo_b, lo_c = 0.0, 0.0
    for b, c in zip(bounds, cum):
        if x <= b:
            if x == b:
                return c, c, c
            return lo_c, lo_c + (c - lo_c) * (x - lo_b) / (b - lo_b), c
        lo_b, lo_c = b, c
    return cum[-1], cum[-1], 1.0


def window_cum(bounds, cum, shift, frac=1.0, which=1):
    """Expected cumulative fractions at the bounds of a window whose law is (1 - frac) F + frac F(. - shift).
    which: 0 = lower envelope, 1 = linear model, 2 = upper envelope."""
    return [(1 - frac) * c + frac * cdf_env(bounds, cum, b - shift)[which] for b, c in zip(bounds, cum)]


def model_quantile(bounds, cum, shift=0.0, frac=1.0, p=P):
    """The true p-quantile of that mixture under the linear within-bucket model (bisection). None beyond the finite buckets."""
    def g(x):
        return (1 - frac) * cdf_env(bounds, cum, x)[1] + frac * cdf_env(bounds, cum, x - shift)[1]
    hi = bounds[-1] + shift
    if g(hi) < p:
        return None
    lo = 0.0
    for _ in range(80):
        mid = (lo + hi) / 2
        lo, hi = (mid, hi) if g(mid) < p else (lo, mid)
    return hi


def q_sd(width, mass, n_eff, p=P):
    """Delta-method sd of an interpolated p-quantile in a bucket of `width` holding `mass`, from n_eff observations."""
    if n_eff <= 0 or mass <= 0 or not math.isfinite(width):
        return math.inf
    return math.sqrt(p * (1 - p) / n_eff) * width / mass


def _pois_walk(mu):
    cdf, k = 0.0, 0
    while True:
        cdf += math.exp(k * math.log(mu) - mu - math.lgamma(k + 1)) if mu > 0 else (1.0 if k == 0 else 0.0)
        yield k, cdf
        k += 1


def poisson_lower(mu, beta):
    """Largest k with P(N >= k) >= 1 - beta, N ~ Poisson(mu): the op count a window reaches with probability >= 1 - beta."""
    if mu <= 0:
        return 0
    if mu > 400:   # normal approximation with continuity correction (exp(-mu) underflows the walk)
        return max(0, int(math.floor(mu + _N.inv_cdf(beta) * math.sqrt(mu) + 0.5)))
    for k, cdf in _pois_walk(mu):
        if cdf > beta:
            return k


def poisson_upper(mu, a):
    """Smallest k with P(N <= k) >= 1 - a."""
    if mu > 400:
        return int(math.ceil(mu + _N.inv_cdf(1 - a) * math.sqrt(mu) - 0.5))
    for k, cdf in _pois_walk(mu):
        if cdf >= 1 - a:
            return k


def n_min_rule(alpha_i, p=P):
    """Sample sufficiency for a p-quantile at one-sided alpha_i. Two conditions:
      - the order-statistic bound exists: p^n <= alpha_i;
      - the rank's normal approximation keeps its upper rank inside the sample: n (1 - p) >= z sqrt(n p (1 - p))."""
    z = _N.inv_cdf(1 - alpha_i)
    return max(int(math.ceil(math.log(alpha_i) / math.log(p))), int(math.ceil(z * z * p / (1 - p))))


def _ms(x):
    return round(x * 1000.0, 3)


def _r(x, n=6):
    return None if x is None or not math.isfinite(x) else round(x, n)


def _pn(value, provenance, source, at, **kw):
    """An I2 provenance-carrying number (iface _v.PNum) with the time `at` it was established."""
    r = {'value': value, 'provenance': provenance, 'source': source, 'at': at}
    r.update({k: v for k, v in kw.items() if v is not None})
    return r


# Mechanism parameters copied from an I1 provenance-carrying value; they feed no minimum effect, window or tolerance.
PASS_THROUGH_PARAMS = ('caller_retries_max', 'declared_slot_ops_per_request')


def _passthrough(pv, what, at_fallback):
    """An I2 parameter from an I1 {value, provenance, source?, at?, evidence_id?}: provenance (and evidence_id) unchanged. The I1
    source is kept after the I2 locator; `at` falls back to the measurement seal only when the I1 value carries none."""
    src = '%s; I1 source: %s' % (what, pv['source']) if pv.get('source') else what
    return _pn(pv['value'], pv['provenance'], src, pv.get('at', at_fallback), evidence_id=pv.get('evidence_id'))


def _dur(seg):
    from factory.iface import _v
    return float(_v.ts_epoch(seg['end']) - _v.ts_epoch(seg['start']))


def _dispersion(xs):
    """Index of dispersion (variance / mean) of per-window counts: 1 for Poisson, k for k-op clusters (measured clustering)."""
    if len(xs) < 2 or sum(xs) <= 0:
        return None
    m = sum(xs) / len(xs)
    return sum((x - m) ** 2 for x in xs) / (len(xs) - 1) / m


class _Series:
    """One measured latency series (slot or target) under a shift of `mult` x d on a fraction `frac` of its observations."""

    def __init__(self, bounds, cum, nb, nw, frac=1.0, mult=1.0):
        self.b, self.c, self.nb, self.nw, self.frac, self.mult = bounds, cum, nb, nw, frac, mult
        q0 = prom_quantile(bounds, cum)
        self.x, self.w_b, self.m0 = q0[0], q0[2] - q0[1], q0[3]
        self.sd_b = q_sd(self.w_b, self.m0, nb)
        self.true0 = model_quantile(bounds, cum) if frac < 1 else self.x

    def R(self, v):
        """The full-width interpolation-bias bound of a delta v: w_b + w(x + v)."""
        return self.w_b + bucket_width(self.b, self.x + v)

    def sd0(self, n_window):
        return math.hypot(self.sd_b, q_sd(self.w_b, self.m0, n_window))

    def se_shift(self, v, n_window):
        """sd of the delta when the window law is the baseline shifted by v (all observations)."""
        q = prom_quantile(self.b, window_cum(self.b, self.c, v, 1.0, 1))
        return math.inf if q is None else math.hypot(self.sd_b, q_sd(q[2] - q[1], q[3], n_window))

    def nominal(self, d):
        """(true p95 delta at injected delay d, sd of the delta) under the mechanism mixture."""
        if self.frac >= 1 and self.mult == 1:
            return d, self.se_shift(d, self.nw)
        mq = model_quantile(self.b, self.c, d * self.mult, self.frac)
        q = prom_quantile(self.b, window_cum(self.b, self.c, d * self.mult, self.frac, 1))
        if mq is None or q is None:
            return None, math.inf
        return mq - self.true0, math.hypot(self.sd_b, q_sd(q[2] - q[1], q[3], self.nw))


# ---------------------------------------------------------------- the adapter

class F05Adapter(FamilyAdapter):
    code, family, actuator, binding = 'F05', 'REDIS_SLOW', 'F-REDIS-LATENCY', 'C12'
    template = _lr('lr-case-p25', 'episodes', 'P000002')
    template_sums_sha256 = '43a6b841dfa4d5cbacc0131f68e00d657c4869c53664cdd664e6b4cb4801c2f9'
    authority = os.path.join(APPROVED, 'authority', 'lr-case-p25.REDIS_SLOW.json')
    authority_sha256 = '06af9501c6d64bd0e357af919928a9050dfbaeffe7d48c3d84fab69c6ff9a5ef'
    driver_key, target_kind, seed_grant = 'driver_qualification', 'redis', 'v2-fo-f05-1'
    remediation = {'action': 'none', 'execute': False, 'reason': 'NOT_SUPPORTED'}

    # ------------------------------------------------------------ shared, policy-free facts of one world

    def _context(self, wp, measurement, overrides):
        dur = wp.get('durations') or {}
        m = measurement or {}
        segs = m.get('segments') or []
        h0 = segs[0] if segs else {}
        slots = {}
        for key, ss in sorted((h0.get('slots') or {}).items()):  # I1 rev 1.2 segment.slots{"svc/slot"} + services{svc}, never a suffix
            svc, _, slot = key.partition('/')
            sv = (h0.get('services') or {}).get(svc)
            if ss.get('kind') != 'datastore' or sv is None:
                continue
            slots[(svc, slot)] = {'key': key, 'evidence_id': h0['evidence_id'], 'start': h0['start'], 'end': h0['end'],
                                  'target': {'requests': sv['requests'], 'errors': sv['errors']},
                                  'latency': {k: v for k, v in (('target', sv.get('latency')), ('slot', ss.get('latency'))) if v is not None},
                                  'histogram_bounds_s': {k: v for k, v in (('target', sv.get('histogram_bounds_s')),
                                                                            ('slot', ss.get('histogram_bounds_s'))) if v is not None},
                                  'ops': ss.get('ops') or []}
        # caller timeouts: I1 edges[].timeout_ms; overrides.caller_timeouts_ms may only tighten a declared one
        declared = {(e['from'], e['to']): e.get('timeout_ms') for e in wp['dependency_graph']['edges'] if e['kind'] == 'sync_http'}
        tighten, ignored = {}, []
        for e in (overrides or {}).get('caller_timeouts_ms') or []:
            k, v = (e['from'], e['to']), int(e['timeout_ms'])
            d = declared.get(k, 'absent')
            if d is None or d == 'absent':
                ignored.append('%s->%s %d ms: the edge declares no timeout_ms (an override only tightens)' % (k[0], k[1], v))
            elif v >= d:
                ignored.append('%s->%s %d ms: not tighter than the declared %d ms' % (k[0], k[1], v, d))
            else:
                tighten[k] = min(v, tighten.get(k, v))
        tmo = {k: tighten.get(k, d) for k, d in declared.items() if d is not None}
        gaps = [float(g) for s in segs for g in (s.get('scrape') or {}).get('gaps_s') or []]
        scrape = float(wp['telemetry_cadence']['scrape_interval_s'])
        g = max(gaps + [scrape])
        tm = {'scrape_interval_s': scrape, 'max_observed_gap_s': g, 'baseline_s': float(dur['baseline_s']),
              'fault_s': float(dur['fault_s']), 'observation_s': float(dur['observation_s'])}
        tm['effect_window_s'] = tm['fault_s'] - 2 * g
        tm['recovery_window_s'] = tm['observation_s'] - 2 * g
        tm['baseline_window_s'] = tm['baseline_s'] - 2 * g
        tp = wp['traffic_plan']
        headroom = INGRESS_CEILING_MILLI_RPS - max(tp['front_door']['plan_milli_rps']) - sum(x['milli_rps'] for x in tp['targeted_load'])
        internal = sum(h0['namespace']['requests']) / _dur(h0) if h0 else None
        # `at` of every world-derived parameter: the seal of the pre-injection measurement (or measured_at without a stage seal)
        at = ((m.get('stage') or {}).get('sealed_at')) or m.get('measured_at')
        return {'wp': wp, 'measurement': measurement, 'slots': slots, 'timeouts': tmo, 'tightened': tighten, 'ignored_overrides': ignored,
                'timing': tm, 'headroom': headroom, 'internal_rps': internal, 'healthy_id': h0.get('evidence_id'), 'at': at}

    def _pairs(self, wp):
        return sorted((s['name'], d['slot']) for s in wp['services'] for d in s['datastore_slots'] if d['technology'] == 'cache.redis')

    def _facts(self, ctx, svc, slot):
        """(facts or None, [(refusal class, code, reason, numbers)]) for one Redis slot user. Policy-free."""
        wp, tm = ctx['wp'], ctx['timing']
        why = []
        s = {x['name']: x for x in wp['services']}[svc]
        if s['role'] == 'front_door':
            why.append(('TOPOLOGY', 'ENTRY_SERVICE', 'an entry service has no in-world sync caller (REDIS_SLOW rule !entry)', {}))
        callers = sorted(e['from'] for e in wp['dependency_graph']['edges'] if e['to'] == svc and e['kind'] == 'sync_http')
        if not callers:
            why.append(('TOPOLOGY', 'NO_SYNC_CALLER', 'no in-world sync_http caller observes the target (minTimeout > 0 rule)', {'sync_callers': 0}))
        missing = [c for c in callers if (c, svc) not in ctx['timeouts']]
        if missing:
            why.append(('MECHANISM', 'CALLER_TIMEOUT_MISSING', 'I1 dependency_graph.edges[].timeout_ms is not declared on %d of %d sync_http '
                        'edges into %s (%s): the delay bound is unknown, fail closed (an override can only tighten a declared timeout)'
                        % (len(missing), len(callers), svc, ', '.join('%s->%s' % (c, svc) for c in missing)),
                        {'callers_missing_timeout': len(missing), 'sync_callers': len(callers)}))
        seg = ctx['slots'].get((svc, slot))
        if seg is None:
            why.append(('TELEMETRY', 'SLOT_SERIES_MISSING', 'the measurement has no per-slot series segment.slots[%s/%s] with services[%s] '
                        '(latency.target, latency.slot, slot ops of the target) in %s' % (svc, slot, svc, ctx['healthy_id'] or '<healthy>'),
                        {'slot_segments': len(ctx['slots'])}))
            return None, why
        if min(tm['effect_window_s'], tm['recovery_window_s'], tm['baseline_window_s']) <= 0:
            why.append(('TELEMETRY', 'TELEMETRY_GAPS', 'a judged window is empty after removing 2 x the max observed gap %.0f s'
                        % tm['max_observed_gap_s'], {'max_observed_gap_s': tm['max_observed_gap_s'], 'fault_s': tm['fault_s']}))
            return None, why
        try:
            hb = seg.get('histogram_bounds_s') or {}
            tb, tc, _, tinf = hist_i1(seg['latency']['target'], hb['target'])
            sb, sc, sn, _ = hist_i1(seg['latency']['slot'], hb['slot'])
        except (KeyError, ValueError) as e:
            why.append(('TELEMETRY', 'SLOT_SERIES_INVALID', 'the per-slot series %s of %s is not usable: %s' % (seg['key'], seg['evidence_id'], e), {}))
            return None, why
        T = _dur(seg)
        ops = list(seg['ops'])
        r_t, r_s = sum(seg['target']['requests']) / T, sum(ops) / T
        if not (r_t > 0 and r_s > 0):
            why.append(('TELEMETRY', 'NOT_EXERCISED', 'the segment shows no target requests or no slot ops', {'target_rps': r_t, 'slot_ops_per_s': r_s}))
            return None, why
        if r_t < EXECUTOR_MIN_TARGET_RPS:
            need = int(math.ceil((EXECUTOR_MIN_TARGET_RPS - r_t) * 1000 - 1e-9))
            why.append(('EXECUTOR', 'EXECUTOR_TARGET_RATE', 'measured target rate %.3f rps < the executor floor %.1f rps (Go EligibleTargets '
                        'ControlledFaultMinTargetRPS: an executor rule, not a science criterion); lever: targeted load %d milli-rps on %s '
                        '(ingress headroom %d), then re-measure' % (r_t, EXECUTOR_MIN_TARGET_RPS, need, svc, ctx['headroom']),
                        {'target_rps': round(r_t, 6), 'executor_min_rps': EXECUTOR_MIN_TARGET_RPS, 'lever_targeted_milli_rps': need,
                         'ingress_headroom_milli_rps': ctx['headroom']}))
        k = r_s / r_t
        disp = _dispersion(ops)
        deff = max(1.0, k, disp or 1.0)
        qs, qt = prom_quantile(sb, sc), prom_quantile(tb, tc)
        if qs is None or qt is None:
            why.append(('TELEMETRY', 'HIST_INF', 'a healthy p95 is in the +Inf bucket (not a measurement)', {}))
            return None, why
        worst = math.inf if tinf > 0 else max(b for i, b in enumerate(tb) if tc[i] > (tc[i - 1] if i else 0.0))
        if not math.isfinite(worst):
            why.append(('MECHANISM', 'TARGET_TAIL_UNBOUNDED', 'target requests in the +Inf bucket: the worst healthy call, and so the delay '
                        'bound, is unknown', {'target_inf_mass': round(tinf, 6)}))
        tmo = [ctx['timeouts'][(c, svc)] for c in callers if (c, svc) in ctx['timeouts']]
        kc = int(math.ceil(max(1.0, k) - 1e-9))
        d_max = None
        if tmo and len(tmo) == len(callers) and math.isfinite(worst):
            d_max = min(PARAM_BOUNDS_MS[1], int(math.floor((min(tmo) - worst * 1000 - 1) / kc)))
            if d_max < PARAM_BOUNDS_MS[0]:
                why.append(('MECHANISM', 'TIMEOUT_BOUND', 'worst healthy call %.0f ms leaves no delay below the min caller timeout %d ms'
                            % (worst * 1000, min(tmo)), {'worst_healthy_call_ms': worst * 1000, 'min_caller_timeout_ms': min(tmo)}))
        tightened = sorted('%s->%s' % c for c in ctx['tightened'] if c[1] == svc)
        edges = wp['dependency_graph']['edges']
        retries = [e['retries'] for e in edges if e['to'] == svc and e['kind'] == 'sync_http' and e.get('retries')]
        dsopr = [e['ops_per_request'] for e in edges if e['from'] == svc and e['kind'] == 'datastore' and e.get('slot') == slot
                 and e.get('ops_per_request')]
        f = {'service': svc, 'slot': slot, 'key': seg['key'], 'evidence_id': seg['evidence_id'], 'segment_s': T, 'tb': tb, 'tc': tc,
             'sb': sb, 'sc': sc, 'slot_n': sn, 'target_rps': r_t, 'slot_ops_per_s': r_s, 'k': k, 'dispersion': disp, 'deff': deff,
             'q95s': qs, 'q95t': qt, 'worst_s': worst, 'min_timeout_ms': min(tmo) if tmo else None, 'callers': callers,
             'tightened': tightened, 'kc': kc, 'd_max': d_max, 'retries': retries, 'declared_ops': dsopr[0] if dsopr else None}
        return f, why

    def _screen(self, wp, measurement, overrides):
        ctx = self._context(wp, measurement, overrides)
        rows = []
        for svc, slot in self._pairs(wp):
            f, why = self._facts(ctx, svc, slot)
            rows.append((svc, slot, f, why))
        return ctx, rows

    # ------------------------------------------------------------ the science policy (I3) as an input

    @staticmethod
    def _policy(policy):
        """(policy view or None, status text). The view holds alpha, power, family_wise.alpha, the count level and the F05 entries."""
        from factory.iface import derivation
        entry = 'minimum_effect.F05.%s' % SLOT_METRIC
        if policy is None:
            return None, 'MISSING: no science policy given; %s, alpha, power and family_wise.alpha are policy inputs (no default)' % entry
        why = derivation.validate_policy(policy)
        if why:
            return None, 'POLICY_INVALID (%s): %d problem(s): %s' % (policy.get('policy_id'), len(why), '; '.join(why)[:600])
        me = (policy.get('minimum_effect') or {}).get('F05') or {}
        if SLOT_METRIC not in me:
            return None, 'MISSING: science policy %s declares no %s' % (policy['policy_id'], entry)
        for metric, quantity in ((SLOT_METRIC, 'slot.p95'), (CALLER_METRIC, 'target.p95')):
            e = me.get(metric)
            bq = (e or {}).get('baseline_quantity') or ''
            if e is not None and e['form'] != 'absolute' and bq != quantity and not bq.startswith(NOMINAL):
                return None, ('UNSUPPORTED: science policy %s minimum_effect.F05.%s names baseline_quantity %r; F05 measures %s or the '
                              'mechanism nominal effect' % (policy['policy_id'], metric, bq, quantity))
        level = (policy.get('count_assurance') or {}).get('level')
        return {'id': policy['policy_id'], 'ref': {'schema': policy['schema'], 'sha256': policy['content_sha256']},
                'declared_at': policy['declared_at'], 'alpha': float(policy['alpha']), 'power': float(policy['power']),
                'alpha_fw': float(policy['family_wise']['alpha']),
                'count_level': float(level) if level is not None else float(policy['power']),
                'count_source': 'count_assurance.level' if level is not None else 'power (the policy states no count_assurance)',
                'entries': dict(me)}, 'GIVEN: science policy %s %s' % (policy['policy_id'], entry)

    @staticmethod
    def _term(e, baseline, nominal):
        """The policy term b of one minimum_effect entry, or None when its baseline quantity is not one F05 measures."""
        if e['form'] == 'absolute':
            return float(e['value'])
        bq = e.get('baseline_quantity') or ''
        if bq.startswith(NOMINAL):
            return float(e['value']) * nominal
        if bq in ('slot.p95', 'target.p95'):
            return float(e['value']) * baseline
        return None

    # ------------------------------------------------------------ derivation under a policy (internal successor of acceptance())

    def _derive(self, ctx, f, pol):
        """The policy-derived design of one eligible target: latency_ms, the MDEs, the checks; or [(class, code, why, numbers)]."""
        tm = ctx['timing']
        beta = 1 - pol['count_level']
        entries = pol['entries']
        caller_e = entries.get(CALLER_METRIC)
        k_e = 2 if caller_e is not None else 1
        m = k_e + 1
        alpha_i = min(pol['alpha'], pol['alpha_fw'] / m)
        pw_e = 1 - (1 - pol['power']) / k_e
        pw_r = pol['power']
        z_a, z_n = _N.inv_cdf(1 - alpha_i), _N.inv_cdf(1 - pol['alpha_fw'] / 2)

        def n_eff(rate, window_s, de):
            return poisson_lower(rate * window_s, beta) / de
        r_s, r_t, deff = f['slot_ops_per_s'], f['target_rps'], f['deff']
        nb, nw, nr = (n_eff(r_s, tm[w], deff) for w in ('baseline_window_s', 'effect_window_s', 'recovery_window_s'))
        S = _Series(f['sb'], f['sc'], nb, nw)
        out = {'alpha_i': alpha_i, 'holm_m': m, 'power_effect': pw_e, 'power_recovery': pw_r, 'n_eff': {'baseline': nb, 'effect': nw,
               'recovery': nr}, 'refusals': []}
        why = out['refusals']
        nmin = n_min_rule(alpha_i)
        for wname, n in (('effect', nw), ('recovery', nr), ('baseline', nb)):
            if n < nmin:
                w_s = min(tm['%s_window_s' % wname], tm['baseline_window_s'])
                mu = nmin * deff
                while poisson_lower(mu, beta) < nmin * deff:
                    mu += 1.0
                rate = mu / w_s
                why.append(('STATISTICAL_POWER', 'SAMPLE_SUFFICIENCY', 'slot %s window: n_eff %.1f < n_min %d at alpha_i %.4g (count level %.3g, '
                            'design effect %.3g)' % (wname, n, nmin, alpha_i, pol['count_level'], deff),
                            {'n_eff': round(n, 3), 'n_min': nmin, 'slot_ops_per_s': round(r_s, 6), 'required_slot_ops_per_s': round(rate, 4),
                             'lever_targeted_milli_rps': int(math.ceil((rate - r_s) / f['k'] * 1000)),
                             'ingress_headroom_milli_rps': ctx['headroom']}))
                return out
        e = entries[SLOT_METRIC]
        nominal_form = (e.get('baseline_quantity') or '').startswith(NOMINAL)
        h_s = histogram_floor(S.b, S.x)
        n_s = z_n * S.sd0(nw)
        if not math.isfinite(h_s):
            why.append(('TELEMETRY', 'HISTOGRAM_RESOLUTION', 'no slot delta is resolvable on the measured buckets (full-width bias bound)',
                        {'slot_p95_s': _r(S.x), 'slot_p95_bucket_width_s': S.w_b}))
            return out

        def slot_mde(d):
            b = self._term(e, S.x, d)
            terms = {'policy': b, 'histogram_floor': h_s, 'noise_floor': n_s}
            k = max(sorted(terms), key=lambda t: terms[t])
            return terms[k], k, b

        def slot_check(d):
            mde, binding, b = slot_mde(d)
            theta = mde + S.R(mde) + z_a * S.se_shift(mde, nw)
            nom, se1 = S.nominal(d)
            pw = _N.cdf((nom - S.R(nom) - theta) / se1) if math.isfinite(se1) and se1 > 0 and math.isfinite(theta) else 0.0
            return {'mde': mde, 'binding': binding, 'b': b, 'theta': theta, 'nominal': nom, 'power': pw, 'se1': se1}
        C = None
        if caller_e is not None:
            nbt, nwt = n_eff(r_t, tm['baseline_window_s'], 1.0), n_eff(r_t, tm['effect_window_s'], 1.0)
            C = _Series(f['tb'], f['tc'], nbt, nwt, frac=min(1.0, f['k']), mult=max(1.0, f['k']))
            h_t, n_t = histogram_floor(C.b, C.x), z_n * C.sd0(nwt)
            if min(nbt, nwt) < nmin:
                why.append(('STATISTICAL_POWER', 'SAMPLE_SUFFICIENCY', 'caller-visible check: target n_eff %.1f / %.1f (baseline / effect) '
                            '< n_min %d at alpha_i %.4g' % (nbt, nwt, nmin, alpha_i),
                            {'n_eff_baseline': round(nbt, 3), 'n_eff_window': round(nwt, 3), 'n_min': nmin}))
                return out

        def caller_check(d):
            nom, se1 = C.nominal(d)
            b = self._term(caller_e, C.x, nom if nom is not None else 0.0)
            terms = {'policy': b, 'histogram_floor': h_t, 'noise_floor': n_t}
            k = max(sorted(terms), key=lambda t: terms[t])
            mde = terms[k]
            theta = mde + C.R(mde) + z_a * C.se_shift(mde, C.nw)
            ok = nom is not None and math.isfinite(se1) and se1 > 0 and math.isfinite(theta)
            pw = _N.cdf((nom - C.R(nom) - theta) / se1) if ok else 0.0
            return {'mde': mde, 'binding': k, 'b': b, 'theta': theta, 'nominal': nom, 'power': pw, 'se1': se1}

        # recovery: the smallest residual r >= MDE whose NOT_RECOVERED check reaches power (H0 residual 0, threshold z sd0_r)
        sd0_r = S.sd0(nr)
        theta_r = z_a * sd0_r

        def rec_power(v):
            se = S.se_shift(v, nr)
            return _N.cdf((v - S.R(v) - theta_r) / se) if math.isfinite(se) and se > 0 else 0.0

        def residual(mde):
            v = int(math.ceil(mde * 1000 - 1e-9))
            while v <= PARAM_BOUNDS_MS[1]:
                if rec_power(v / 1000.0) >= pw_r:
                    return v / 1000.0
                v += 1
            return None
        d_max = f['d_max'] if f['d_max'] is not None else PARAM_BOUNDS_MS[1]
        if C is not None and C.frac <= 1 - P:
            # at most 1 - p of the requests touch the slot: the target p95 shift is capped (by the p / (1 - frac) quantile), so the
            # largest delay bounds the power of the caller-visible check
            top = caller_check(PARAM_BOUNDS_MS[1] / 1000.0)
            if top['power'] < pw_e:
                why.append(('STATISTICAL_POWER', 'TARGET_INSENSITIVE', 'even latency_ms %d does not power the caller-visible check (power %.3f '
                            '< %.3f); %.3f of the target requests touch the slot' % (PARAM_BOUNDS_MS[1], top['power'], pw_e, C.frac),
                            {'fraction_on_slot': round(C.frac, 6), 'power_at_max_latency': round(top['power'], 6),
                             'power_required': round(pw_e, 6)}))
                return out
        best = [-1.0, None]
        lo_ms = 1 if nominal_form else max(1, int(math.ceil(slot_mde(0.0)[0] * 1000 - 1e-9)))
        r_cache = {}

        def feasible(d_ms):
            """(slot check, caller check, residual) when every check is powered at latency d_ms, else None. The slot check is
            cheap and is evaluated first; the caller-visible check (a mixture quantile) only where the slot check is powered."""
            d = d_ms / 1000.0
            sc_ = slot_check(d)
            p_min = sc_['power']
            cc = None
            if p_min >= pw_e and C is not None:
                cc = caller_check(d)
                p_min = min(p_min, cc['power'])
            if p_min > best[0]:
                best[:] = [p_min, d_ms]
            if p_min < pw_e:
                return None
            key = round(sc_['mde'], 9)
            if key not in r_cache:
                r_cache[key] = residual(sc_['mde'])
            r = r_cache[key]
            if r is None or r > d + 1e-12:
                return None
            return sc_, cc, r
        # the design: the smallest integer ms <= the caller-timeout bound d_max that powers every check
        found = None
        for d_ms in range(lo_ms, min(d_max, PARAM_BOUNDS_MS[1]) + 1):
            x = feasible(d_ms)
            if x is not None:
                found = (d_ms,) + x
                break
        if found is None:
            # above the bound only to QUANTIFY the refusal: the first powered delay on a 10 ms grid up to the actuator bound
            above = next((d_ms for d_ms in range(max(lo_ms, d_max + 1), PARAM_BOUNDS_MS[1] + 1, 10) if feasible(d_ms) is not None), None)
            if above is not None:
                why.append(('MECHANISM', 'TIMEOUT_BOUND', 'no latency_ms <= the caller-timeout bound %d ms powers every check; the smallest '
                            'powered delay (10 ms grid) is about %d ms: the fault would become caller timeouts (an error fault, not '
                            'REDIS_SLOW)' % (d_max, above),
                            {'latency_ms': above, 'latency_ms_max': d_max, 'min_caller_timeout_ms': f['min_timeout_ms'],
                             'best_power_within_bound': round(best[0], 6) if best[1] is not None and best[1] <= d_max else None}))
                return out
            rr = residual(slot_mde(PARAM_BOUNDS_MS[1] / 1000.0)[0])
            code = 'RECOVERY_UNRESOLVED' if best[0] >= pw_e else 'POWER'
            why.append(('STATISTICAL_POWER', code, 'no latency_ms in [%d, %d] powers every check at the policy power (best min power %.3f at '
                        '%s ms; effect power required %.3f; recovery residual %s)' % (lo_ms, PARAM_BOUNDS_MS[1], best[0], best[1], pw_e,
                                                                                     'unresolved' if rr is None else '%.1f ms' % _ms(rr)),
                        {'best_power': round(best[0], 6), 'best_latency_ms': best[1], 'power_required': round(pw_e, 6),
                         'fraction_on_slot': round(min(1.0, f['k']), 6)}))
            return out
        d_ms, sc_, cc, r = found
        out.update(latency_ms=d_ms, slot=sc_, caller=cc, residual_s=r, theta_r=theta_r, sd0_r=sd0_r, rec_power=rec_power(r),
                   x_s=S.x, R=S.R, n_min=nmin, slot_series=S, caller_series=C)
        return out

    # ------------------------------------------------------------ I2

    def requirements(self, world_profile, measurement=None, overrides=None, *, policy=None):
        """The I2 fault-requirements.v1 record for one I1 world (and an optional I3 policy), or a quantified refusal. Pure."""
        from factory.iface import _v
        wp = world_profile
        ctx, rows = self._screen(wp, measurement, overrides)
        tm, at = ctx['timing'], ctx['at']
        pol, pol_status = self._policy(policy)
        signals = [
            {'metric': SLOT_METRIC, 'role': 'effect', 'direction': 'increase', 'series': 'slot',
             'notes': 'primary: datastore_duration_seconds of the target slot, relative to the episode baseline (measures[] F05-M-SLOT-EFFECT)'},
            {'metric': SLOT_METRIC, 'role': 'recovery', 'direction': 'decrease', 'series': 'slot',
             'notes': 'H0 residual 0 (recovered); NOT_RECOVERED above theta_r (measures[] F05-M-SLOT-RECOVERY)'},
            {'metric': 'slot_op_rate_ratio', 'role': 'quiescence', 'direction': 'decrease', 'series': 'slot',
             'notes': 'the slot stays exercised: the pre-injection op count lies in its Poisson band (sufficiency, not an effect)'},
            {'metric': 'caller_visible_error_ratio_delta', 'role': 'mechanism', 'direction': 'increase', 'series': 'edge',
             'notes': 'validity: must NOT increase (latency_ms is below every caller timeout); an increase makes the episode INVALID'},
            {'metric': 'ns_internal_http_rate_ratio', 'role': 'mechanism', 'direction': 'increase', 'series': 'namespace',
             'notes': 'the per-world amplification a / r (guard v4 ledger), measured in this single-member stage; predicted 1.0'}]
        caller_measured = bool(pol and CALLER_METRIC in pol['entries'])
        signals.insert(1, {'metric': CALLER_METRIC, 'role': 'effect' if caller_measured else 'mechanism', 'direction': 'increase',
                           'series': 'target',
                           'notes': 'the caller-visible effect: the target http p95 (what its sync callers wait for); ' +
                                    ('a measure (F05-M-CALLER-EFFECT)' if caller_measured else
                                     'observed, no claim: the policy declares no minimum_effect.F05.%s' % CALLER_METRIC)})
        common_fields = {
            'requires': {'workload_kinds': ['deployment', 'statefulset'], 'rbac': [], 'technology': ['cache.redis'], 'runtime_control': True},
            'signals': signals, 'observable_signals': ['metrics', 'traces'],
            'quiescence': {'queue': False, 'datastore': True, 'rules': None}}
        mech = 'constant client-path delay latency_ms on every op of one Redis slot of the target (TargetNativeTTL; Redis untouched)'
        rule = ('a non-entry service with a cache.redis datastore slot, in-world sync_http callers whose edges declare timeout_ms (I1), a '
                'measured per-slot series and a measured rate >= the executor floor (production REDIS_SLOW + EligibleTargets)')
        notes = ['caller timeouts: I1 dependency_graph.edges[].timeout_ms (overrides.caller_timeouts_ms may only tighten; strip it before '
                 'the executor)', 'policy: %s' % pol_status,
                 'V1 C12 slot p95 >= 0.24 s / recovery <= 0.1 s and the V1 class-pool amplification are comparative references only']
        notes += ['override ignored: %s' % x for x in ctx['ignored_overrides']]
        pairs = self._pairs(wp)
        if not pairs:
            kinds = sorted({d['technology'] for s in wp['services'] for d in s['datastore_slots']})
            return self.i2_refusal(wp, 'TOPOLOGY', 'no service of this world has a cache.redis datastore slot (TargetRuleRedisSlotExercised)',
                                   {'redis_slot_users': 0, 'datastore_slot_technologies': len(kinds)},
                                   notes=['datastore slot technologies: %s' % (', '.join(kinds) or 'none')], **common_fields)
        excluded = [{'service': svc, 'reason': '; '.join('%s %s: %s' % (c, code, r) for c, code, r, _ in why)} for svc, slot, f, why in rows if why]
        eligible = [(svc, slot, f) for svc, slot, f, why in rows if f is not None and not why]

        def refuse(cls, reason, rows_why, te):
            numbers = {'redis_slot_users': len(rows), 'eligible': len(te['eligible'])}
            for svc, items in rows_why:
                for c, code, r, nums in items:
                    numbers['%s.%s' % (svc, code)] = 1
                    for k, v in nums.items():
                        numbers['%s.%s' % (svc, k)] = v
            return self.i2_refusal(wp, cls, reason, numbers, target_eligibility=te, notes=notes, **common_fields)
        te = {'rule': rule, 'eligible': [{'service': svc, 'slot': slot, 'kind': 'redis'} for svc, slot, _ in eligible], 'excluded': excluded}
        if not eligible:
            first = next(why[0] for _, _, _, why in rows if why)
            return refuse(first[0], '0 of %d redis slot users is eligible; first: %s %s' % (len(rows), first[1], first[2]),
                          [(svc, why) for svc, _, _, why in rows], te)
        if ctx['internal_rps'] and GUARD_INTERNAL_CEILING_RPS / ctx['internal_rps'] < 1.0:
            return self.i2_refusal(wp, 'SAFETY_CEILING', 'the healthy internal rate already exceeds the guard v4 internal ceiling',
                                   {'healthy_internal_rps': ctx['internal_rps'], 'guard_internal_ceiling_rps': GUARD_INTERNAL_CEILING_RPS},
                                   target_eligibility=te, notes=notes, **common_fields)
        if policy is not None and pol is None:
            n_f05 = len(((policy.get('minimum_effect') or {}) if isinstance(policy, dict) else {}).get('F05') or {})
            return self.i2_refusal(wp, 'POLICY', 'science policy %s cannot drive F05: %s' % (
                policy.get('policy_id') if isinstance(policy, dict) else None, pol_status),
                {'policy_given': 1, 'f05_minimum_effect_entries': n_f05, 'policy_free_eligible_targets': len(eligible)},
                target_eligibility=te, notes=notes, **common_fields)
        derived = {}
        if pol is not None:
            for svc, slot, f in eligible:
                derived[svc] = self._derive(ctx, f, pol)
            bad = [(svc, d['refusals']) for svc, d in sorted(derived.items()) if d['refusals']]
            for svc, items in bad:
                excluded.append({'service': svc, 'reason': '; '.join('%s %s: %s' % (c, code, r) for c, code, r, _ in items)})
            te['eligible'] = [x for x in te['eligible'] if not derived[x['service']]['refusals']]
            eligible = [x for x in eligible if not derived[x[0]]['refusals']]
            if not eligible:
                first = bad[0][1][0]
                return refuse(first[0], '0 of %d policy-free eligible redis slot users is feasible under science policy %s; first: %s %s'
                              % (len(bad), pol['id'], first[1], first[2]), bad, te)
        svc, slot, f = max(eligible, key=lambda x: (x[2]['slot_ops_per_s'], x[0]))
        dv = derived.get(svc)
        ev = f['evidence_id']
        src = 'segment.slots[%s] of %s' % (f['key'], ev)
        tsrc = 'segment.services[%s] of %s' % (svc, ev)
        tmo_src = 'I1 dependency_graph.edges[].timeout_ms, min over %d sync callers (%s)%s' % (
            len(f['callers']), ', '.join(f['callers']), '; tightened by overrides.caller_timeouts_ms on %s' % ', '.join(f['tightened'])
            if f['tightened'] else '')
        params = {
            'slot_p95_s': _pn(round(f['q95s'][0], 6), 'MEASURED', 'measured healthy slot.p95: Prometheus interpolation of latency.slot, ' + src,
                              at, evidence_id=ev, n=f['slot_n'], unit='s'),
            'slot_p95_bucket_width_s': _pn(f['q95s'][2] - f['q95s'][1], 'MEASURED', 'width w_b of the bucket holding the slot p95, ' + src,
                                           at, evidence_id=ev, unit='s'),
            'slot_p95_bucket_mass': _pn(round(f['q95s'][3], 6), 'MEASURED', 'fraction of slot ops in that bucket, ' + src, at, evidence_id=ev),
            'target_http_p95_s': _pn(round(f['q95t'][0], 6), 'MEASURED', 'Prometheus interpolation of latency.target, ' + tsrc, at,
                                     evidence_id=ev, unit='s'),
            'target_p95_bucket_width_s': _pn(f['q95t'][2] - f['q95t'][1], 'MEASURED', 'width of the bucket holding the target p95, ' + tsrc,
                                             at, evidence_id=ev, unit='s'),
            'slot_ops_per_s': _pn(round(f['slot_ops_per_s'], 6), 'MEASURED', 'sum(slot ops) / segment seconds, ' + src, at, evidence_id=ev,
                                  unit='per_s'),
            'target_rps': _pn(round(f['target_rps'], 6), 'MEASURED', 'sum(target requests) / segment seconds, ' + tsrc, at, evidence_id=ev,
                              unit='per_s'),
            'ops_per_request': _pn(round(f['k'], 6), 'MEASURED', 'slot ops per target request k = slot_ops_per_s / target_rps', at, evidence_id=ev),
            'design_effect': _pn(round(f['deff'], 6), 'MEASURED' if f['dispersion'] is not None else 'ESTIMATE',
                                 'max(1, k, index of dispersion of per-window slot ops %s)' % (None if f['dispersion'] is None else round(f['dispersion'], 4)),
                                 at, evidence_id=ev if f['dispersion'] is not None else None),
            'worst_healthy_call_s': _pn(f['worst_s'], 'MEASURED', 'upper bound of the highest non-empty finite target bucket, ' + tsrc, at,
                                        evidence_id=ev, unit='s'),
            'min_caller_timeout_ms': _pn(f['min_timeout_ms'], 'DECLARED', tmo_src, at, unit='ms'),
            'latency_ms_max': _pn(f['d_max'], 'ESTIMATE', 'floor((min caller timeout - worst healthy call - 1 ms) / ceil(max(1, k))), capped '
                                  'at the actuator bound 10000 ms', at, unit='ms'),
            'latency_ms_min': _pn(PARAM_BOUNDS_MS[0], 'DECLARED', 'f5_redislatency.go ParamBound latency_ms lower bound', at, unit='ms'),
            'coverage': _pn(1.0, 'DECLARED', 'f5_redislatency.go: the delay applies to every operation of the slot (mechanism property)', at),
            'target_coverage': _pn(round(min(1.0, f['k']), 6), 'ESTIMATE', 'min(1, k): the fraction of target requests that touch the slot', at),
            'target_delay_multiplier': _pn(round(max(1.0, f['k']), 6), 'ESTIMATE', 'max(1, k): slot ops on a touching request', at),
            'ttl_s': _pn(tm['fault_s'], 'DECLARED', 'profile durations.fault_s (the intervention deadline)', at, unit='s'),
            'effect_window_s': _pn(tm['effect_window_s'], 'ESTIMATE', 'durations.fault_s - 2 x max observed scrape gap', at, unit='s'),
            'recovery_window_s': _pn(tm['recovery_window_s'], 'ESTIMATE', 'durations.observation_s - 2 x max observed scrape gap', at, unit='s'),
            'baseline_window_s': _pn(tm['baseline_window_s'], 'ESTIMATE', 'durations.baseline_s - 2 x max observed scrape gap', at, unit='s'),
            'max_observed_gap_s': _pn(tm['max_observed_gap_s'], 'MEASURED', 'max of the measured scrape gaps_s and the scrape interval', at,
                                      evidence_id=ctx['healthy_id'], unit='s'),
        }
        # I1 provenance-carrying inputs pass through UNCHANGED (provenance, source, at, evidence_id): a V1_REFERENCE input stays
        # V1_REFERENCE, so A's screen sees it. Neither feeds a minimum effect, a window or a tolerance (PASS_THROUGH_PARAMS): the
        # retries only annotate the timeout screen and the declared ops per request is a cross-check of the MEASURED k.
        if f['retries']:
            r0 = max(f['retries'], key=lambda r: r['value'])
            params['caller_retries_max'] = _passthrough(r0, 'I1 edges[-> %s].retries, max over %d sync callers' % (svc, len(f['retries'])), at)
        if f['declared_ops'] is not None:
            params['declared_slot_ops_per_request'] = _passthrough(
                f['declared_ops'], 'I1 edges[%s -> %s].ops_per_request (cross-check only: the design uses the MEASURED ops_per_request)'
                % (svc, slot), at)
        if ctx['internal_rps']:
            params['healthy_internal_rps'] = _pn(round(ctx['internal_rps'], 6), 'MEASURED', 'namespace requests / segment seconds', at,
                                                 evidence_id=ctx['healthy_id'], unit='per_s')
            params['guard_headroom_x'] = _pn(round(GUARD_INTERNAL_CEILING_RPS / ctx['internal_rps'], 6), 'ESTIMATE',
                                             'guard v4 internal ceiling 300 rps / measured healthy internal rate', at)
        measures = self._measures(f, pol, pol_status, dv, tm)
        if dv is not None:
            pat = max(at, pol['declared_at'], key=lambda t: _v.ts_epoch(t))
            sc_ = dv['slot']
            params['latency_ms'] = _pn(dv['latency_ms'], 'ESTIMATE', 'smallest integer ms whose slot effect check%s and recovery check reach '
                                       'the power of science policy %s on the measured slot histogram' % (
                                           ' and caller-visible check' if dv['caller'] else '', pol['id']), pat, unit='ms')
            params['slot_mde_s'] = _pn(_r(sc_['mde']), 'ESTIMATE', 'max(policy term, histogram floor, noise floor) = %s; policy %s'
                                       % (sc_['binding'], pol['id']), pat, unit='s')
            params['recovery_residual_s'] = _pn(_r(dv['residual_s']), 'ESTIMATE', 'smallest residual >= slot_mde_s powered on the full-width '
                                                'bias bound', pat, unit='s')
        notes.insert(0, 'mechanism.params and measures[] describe the primary target %s/%s (highest measured slot op rate%s)'
                     % (svc, slot, ' among the policy-feasible targets' if pol else ''))
        screens = self._screens(f, ctx, dv)
        bounds = {'latency_ms': {'lo': dv['latency_ms'] if dv else PARAM_BOUNDS_MS[0], 'hi': f['d_max'], 'unit': 'ms', 'class': 'SAFETY_CEILING',
                                 'detail': 'lo: the smallest powered delay (policy) or the actuator bound; hi: below every caller timeout '
                                           '(min timeout - worst healthy call - 1 ms) / ceil(max(1, k))'},
                  'target_rps': {'lo': EXECUTOR_MIN_TARGET_RPS, 'unit': 'rps', 'class': 'EXECUTOR',
                                 'detail': 'Go EligibleTargets ControlledFaultMinTargetRPS (executor rule, not science)'}}
        inputs = [_v.ref(wp)] + ([_v.ref(measurement)] if measurement and 'content_sha256' in measurement else []) + \
                 ([dict(pol['ref'])] if pol else [])
        return self.i2_record(wp, target_eligibility=te,
                              mechanism={'description': mech, 'moves': {SLOT_METRIC: 'increase', CALLER_METRIC: 'increase'}, 'params': params},
                              measures=measures, safety_screens=screens, contract_bounds=bounds,
                              derivation={'method': 'families/f05.py requirements (I1 world + measurement + I3 policy)', 'inputs': inputs,
                                          'formula': 'MDE = max(policy term, h* = min v >= w_b + w(x + v), z_{1-alpha/2} sd0); effect H0 delta '
                                                     '<= MDE, theta = MDE + R(MDE) + z_{1-alpha_i} se; latency_ms = the smallest powered '
                                                     'integer ms <= the caller-timeout bound'},
                              notes=notes, **common_fields)

    def _measures(self, f, pol, pol_status, dv, tm):
        base = {'service': f['service'], 'slot': f['slot'], 'quantile': P, 'evidence_id': f['evidence_id'],
                'policy_entry': 'minimum_effect.F05.%s' % SLOT_METRIC, 'policy_status': pol_status[:4000]}
        win_e = 'effect window [applied + %.0f s, cleared - %.0f s] = %.0f s' % (tm['max_observed_gap_s'], tm['max_observed_gap_s'], tm['effect_window_s'])
        win_r = 'recovery window [cleared + %.0f s, + %.0f s]' % (tm['max_observed_gap_s'], tm['recovery_window_s'])
        eff = dict(base, baseline_quantity='slot.p95', baseline_param='slot_p95_s', baseline_s=round(f['q95s'][0], 6),
                   h0='slot p95 delta <= MDE (no slot slowdown of interest)', h1='slot p95 delta = latency_ms (the injected shift)')
        rec = dict(base, baseline_quantity='slot.p95', baseline_param='slot_p95_s', baseline_s=round(f['q95s'][0], 6),
                   h0='residual slot p95 delta = 0 (the TTL removed the delay)', h1='a residual >= recovery_residual_s remains')
        if dv is not None:
            sc_ = dv['slot']
            eff.update(policy_id=pol['id'], latency_ms=dv['latency_ms'], mde_s=_r(sc_['mde']), mde_binding=sc_['binding'],
                       policy_term_s=_r(sc_['b']), histogram_floor_s=_r(histogram_floor(f['sb'], dv['x_s'])),
                       noise_floor_s=_r(_N.inv_cdf(1 - pol['alpha_fw'] / 2) * dv['slot_series'].sd0(dv['n_eff']['effect'])),
                       h0_boundary_s=_r(sc_['mde']), threshold_s=_r(sc_['theta']), resolution_bias_h0_s=_r(dv['R'](sc_['mde'])),
                       resolution_bias_h1_s=_r(dv['R'](sc_['nominal'])), expected_delta_s=_r(sc_['nominal']), alpha=round(dv['alpha_i'], 9),
                       holm_m=dv['holm_m'], power=_r(sc_['power']), power_required=_r(dv['power_effect']), n_min=dv['n_min'],
                       n_eff_window=_r(dv['n_eff']['effect'], 3), n_eff_baseline=_r(dv['n_eff']['baseline'], 3),
                       count_level=pol['count_level'], count_level_source=pol['count_source'])
            rec.update(policy_id=pol['id'], residual_s=_r(dv['residual_s']), mde_s=_r(sc_['mde']), threshold_s=_r(dv['theta_r']),
                       sd_h0_s=_r(dv['sd0_r']), resolution_bias_h1_s=_r(dv['R'](dv['residual_s'])), alpha=round(dv['alpha_i'], 9),
                       holm_m=dv['holm_m'], power=_r(dv['rec_power']), power_required=_r(dv['power_recovery']), n_min=dv['n_min'],
                       n_eff_window=_r(dv['n_eff']['recovery'], 3), n_eff_baseline=_r(dv['n_eff']['baseline'], 3))
        common_def = (' Type I: one Holm family per episode (the effect check(s) and this recovery check), each at the fixed level '
                      'family_wise.alpha / m. Sufficiency: n_eff = (ops the window reaches with probability count_level) / design effect '
                      '>= n_min(alpha_i) in the judged window and the baseline. INFEASIBLE before the run when no latency_ms <= the '
                      'caller-timeout bound powers every check or a window is insufficient; INCONCLUSIVE after the run when a judged window '
                      'holds fewer ops than n_min x design effect, a p95 lies in +Inf, a counter resets or a scrape gap exceeds the max '
                      'observed gap.')
        out = [
            {'id': 'F05-M-SLOT-EFFECT', 'role': 'effect', 'metric': SLOT_METRIC, 'direction': 'increase', 'window': 'effect',
             'definition': ('slot datastore p95 (%s) minus the episode baseline p95 of %s. H0 delta <= MDE vs H1 delta = latency_ms; an '
                            'increase means the injected client-path delay is on the measured slot path. EFFECT when observed > threshold_s = '
                            'MDE + R(MDE) + z_{1-alpha} se(MDE), R(v) = w_b + w(x + v) the full-width bias bound; power at latency_ms = '
                            'Phi((d - R(d) - threshold) / se(d)). MDE = max(policy term x slot.p95, histogram floor, noise floor).'
                            % (win_e, f['key'])) + common_def,
             'params': eff},
            {'id': 'F05-M-SLOT-RECOVERY', 'role': 'recovery', 'metric': SLOT_METRIC, 'direction': 'decrease', 'window': 'recovery',
             'definition': ('slot datastore p95 (%s) minus the episode baseline p95 (rejection family). H0 residual 0 vs H1 residual >= '
                            'residual_s (the smallest residual >= MDE detectable at the policy power with the full-width bias bound); '
                            'NOT_RECOVERED when observed > threshold_s = z_{1-alpha} sd0 (same law and layout under H0).' % win_r) + common_def,
             'params': rec}]
        if dv is not None and dv['caller'] is not None:
            cc, C = dv['caller'], dv['caller_series']
            out.insert(1, {'id': 'F05-M-CALLER-EFFECT', 'role': 'effect', 'metric': CALLER_METRIC, 'direction': 'increase', 'window': 'effect',
                           'definition': ('the caller-visible effect: target http p95 (%s) minus its baseline; requests touching the slot (fraction '
                                          'target_coverage) are delayed by target_delay_multiplier x latency_ms. H0 delta <= MDE_t vs H1 the mixture '
                                          'quantile shift at latency_ms; EFFECT when observed > threshold_s (full-width bias, as the slot check).'
                                          % win_e) + common_def,
                           'params': {'service': f['service'], 'quantile': P, 'evidence_id': f['evidence_id'], 'policy_id': pol['id'],
                                      'policy_entry': 'minimum_effect.F05.%s' % CALLER_METRIC, 'baseline_quantity': 'target.p95',
                                      'baseline_param': 'target_http_p95_s', 'baseline_s': _r(C.x), 'mde_s': _r(cc['mde']),
                                      'mde_binding': cc['binding'], 'threshold_s': _r(cc['theta']), 'expected_delta_s': _r(cc['nominal']),
                                      'alpha': round(dv['alpha_i'], 9), 'holm_m': dv['holm_m'], 'power': _r(cc['power']),
                                      'power_required': _r(dv['power_effect'])}})
        return out

    def _screens(self, f, ctx, dv):
        tm = ctx['timing']
        mu_pre = f['slot_ops_per_s'] * tm['baseline_window_s']
        out = [
            {'id': 'F05-S-TIMEOUT', 'class': 'SAFETY_CEILING', 'enforced_at': 'PLANNING',
             'description': 'latency_ms x ceil(max(1, k)) + the worst healthy call (%.0f ms) stays below the min caller timeout %d ms '
                            '(I1 edges[].timeout_ms): latency_ms <= %d, so no caller times out and its retries (max %s, I1 '
                            'edges[].retries) never fire' % (f['worst_s'] * 1000, f['min_timeout_ms'], f['d_max'],
                                                             max((r['value'] for r in f['retries']), default='undeclared')),
             'ref': 'f5_redislatency.go ParamBound; production.EligibleTargets REDIS_SLOW timeout rule'},
            {'id': 'F05-S-CALLER-ERRORS', 'class': 'SAFETY_CEILING', 'enforced_at': 'RUNTIME', 'metric': 'caller_visible_error_ratio_delta',
             'description': 'validity: the caller-side failed-call ratio into the target must not rise beyond its Poisson band; a rise '
                            'means the delay became timeouts and the episode is INVALID (not REDIS_SLOW)'},
            {'id': 'F05-S-QUIESCENCE', 'class': 'QUIESCENCE', 'enforced_at': 'ADMISSION',
             'description': 'no other intervention on %s or its datastore; redis up; slot ops over the %.0f s baseline window in the Poisson '
                            'band [%d, %d] (expected %.1f)' % (f['key'], tm['baseline_window_s'], poisson_lower(mu_pre, 0.005),
                                                               poisson_upper(mu_pre, 0.005), mu_pre)}]
        if ctx['internal_rps']:
            out.append({'id': 'F05-S-GUARD', 'class': 'SAFETY_CEILING', 'enforced_at': 'ADMISSION', 'metric': 'ns_internal_http_rate_ratio',
                        'limit': {'op': '<=', 'value': round(GUARD_INTERNAL_CEILING_RPS / ctx['internal_rps'], 6)},
                        'description': 'the per-world amplification a (measured in a single-member F05 stage of THIS world, never pooled) '
                                       'times the safety budget fraction stays under the guard v4 headroom 300 rps / %.3f rps; mechanism '
                                       'prediction a = 1.0 (no timeout, no retry), not evidence' % ctx['internal_rps'],
                        'ref': 'COMPOUND-F05-F09-V2-CONTRACT-r2 section 2; guardbridge.go:101'})
        return out
