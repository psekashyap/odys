"""F08 family adapter (families/f08.py, owned by family workstream C-F08): F-RABBIT-CONSUMER-SLOWDOWN.

Executor path: catalogue v2 (27b09e8, now in families/base.py): the R-REM-1 expectation is restart_workload observe-only
(execute false, OBSERVE_ONLY_EVIDENCE_PRESERVING). Mode true is admitted only by base.mode_basis_problems: the pinned B-1 review AND
the catalogue-v2 adoption GO. That GO is this family's one declared hold, C-1 (record base.ADOPTION_GO), lifted only at
authorization. The provider opt-in (IMPLEMENTED_UNVERIFIED) is not a hold: authorization already enforces it and I2 carries it.

I2: requirements(world_profile, measurement=None, overrides=None, *, policy=None) -> fault-requirements.v1 (rev 1.2) via i2_record.
  world_profile  I1 world-profile.v2 (services with queue_slots[] incl. 1.2 consumer_concurrency / consumer_rps, sync_http /
                 async_queue edges, durations, telemetry)
  measurement    I1 world-measurement.v1: segment.slots{'<consumer>/<slot>'} queue series (depth, consumed, handler_s per step_s
                 window; scrape gaps_s). Without one the family refuses (TELEMETRY) with its numbers.
  overrides      world-overrides.v1 (F08 reads none of it; its sha256 is recorded in the design)
  policy         an I3 science-policy.v1 (iface.derivation): family_wise.alpha, power, alpha,
                 minimum_effect.F08.slot_queue_consume_rate_ratio and the frozen design note 'design ci_level = x:' (I3 has no ci
                 field). Without one, or with an invalid / incomplete one, the structural refusals (topology, telemetry, executor)
                 still come first; otherwise the record is a quantified POLICY refusal (iface 1.4 class POLICY; review MINOR-9).
design(...) returns the family-local derivation record (odys.factory.v2.families.f08-design.v1); the I2 record pins it by sha256.

Governing effect measure (lead ruling): slot_queue_consume_rate_ratio, decrease. It is mechanism-proximal (the delay throttles the
consumer's service, whatever the queue depth does). slot_queue_depth_growth is NOT judged as an effect (it would join the Holm
family, and its geometric null is the M-7 unvalidated model); it stays a mechanism signal. Recovery is judged on the depth.

Mechanism (arena/internal/fault/live/consumer.go, control.go): CONSUMER_SLOWDOWN adds delay d to every delivery in the handler path
of ONE consumer pod, before processing and acknowledgement. RabbitMQ consumer facts (arena/internal/queue/rabbitmq.go): Prepare sets
channel Qos prefetch = ConsumerConfig.Concurrency c and c workers each process one delivery at a time (no batch ack); queue_depth is
ready + local unacked (rabbitOutstandingWork) and is sampled only with exactly one broker consumer; a failed delivery is never
hot-requeued (DLQ or bounded drop), so a redelivery (queue_redelivered_total, gen-b) comes only from a closed channel.
  handler time   handler_s[i] is the per-window SUM of handler seconds (lead ruling; measure_export.py increase of
                 queue_consume_duration_seconds_sum): h = sum handler_s / sum consumed; per-window means handler_s[i] / consumed[i]
                 (consumed[i] > 0) are NOT used as bounds (the max of window means is biased upward under exponential
                 service: C-F07): h_lo / h_hi = h -/+ z se, se the ratio-estimator standard error from the window residuals
                 handler_s[i] - h consumed[i], at the policy ci_level. Cross-checked against handler_mean_s when present (L3).
  arrivals       a_i = consumed_i + depth_i - depth_(i-1) (conservation); dispersion D = max(1, (var / mean) x tau) over the
                 arrival and the consumed series (long-run index of dispersion: tau = derive.autocorr_tau of the same series);
                 lambda CI quasi-Poisson Garwood.
  capacity       mu_h = r c / h; fault mu_f(d) = (r - 1) c / h + c / (h + d)
  effect check   R = consume rate (effect window X) / consume rate (baseline T_B). H0 R = 1 (healthy consumption = arrivals);
                 reject (effect) when R <= c_R = 1 - z_(1-alpha_i) se0, se0^2 = D (1 / (lambda_lo X') + 1 / (lambda_lo T_B)).
                 Minimum effect rho_m from the policy: an absolute ratio, a ratio relative to the measured baseline, or (Workstream
                 A form) 1 - v (1 - rho_nom(d)), rho_nom(d) = min(1, mu_f(d; h_lo) / lambda_lo). Power Phi((c_R - rho_m) / se1),
                 se1^2 = D rho_m / (lambda_lo X') + D rho_m^2 / (lambda_lo T_B). d = the smallest powered delay (1 ms grid) at or
                 at which R1 separates (lead ruling D-CONST-1 #6).
  R1 / R2        (D-CONST-1 #6 / #7; the V1 0.9 / 1.1 are v1_reference labels only) at the policy alpha, z = z_(1-alpha):
                 R1 handler(X) - handler(B) >= d - z se_D - res (res = DELAY_RES_S, D-CONST-2), se_D = sigma sqrt(1 / N_X + 1 / N_B), sigma^2 = s_e^2 / mean consumed
                 (the per-delivery handler variance from the ratio-estimator residuals), N_X / N_B the deliveries of X / B at
                 power; the delay must separate: d > 2 z se_D + res. R2 consumed(X) <= slack x c / handler(X), slack = 1 + z sqrt(D /
                 (mu_f,lo X')) + (h_hi + d) / X' (the consumed-rate CI at the measured fault capacity plus one straddling
                 delivery per worker at the window edge).
  recovery check depth <= band at n_R consecutive scrapes from removal + T_D. Depth null tail ratio q = max(q_mean (geometric fit
                 of the measured mean), q_var (geometric fit of the measured variance), q_diff = exp(-2 (1 - rho_hi) / (D + 1))
                 (heavy-traffic tail with the measured arrival dispersion, exponential service)); band = smallest k with
                 n_R q^k <= alpha_i (union bound: valid under any autocorrelation). No fallback to the empirical max (M-7):
                 instead the model must not be refuted by the healthy segment (N1: healthy max < k at the healthy sample count).
  requeue        U = r c unacknowledged deliveries are redelivered when a channel closes. U is in the drain backlog, the delivery
                 accounting, the depth-step allowance and the redelivery screen.
"""
import math
import os
import re
import statistics

from v2 import common, derive

from .base import (ADOPTION_GO, APPROVED, CATALOGUES, OBSERVE_ONLY_REASON, FamilyAdapter, _lr, core)
from .base import executor_floors as _executor_floors

DESIGN_SCHEMA = common.schema('families.f08-design')
GOVERNING = 'slot_queue_consume_rate_ratio'
POLICY_ENTRY = 'minimum_effect.F08.%s' % GOVERNING

# DECLARED mechanism / tool constants (cited; none is a science threshold)
# D-CONST-2: R1 actuator resolution res = max(1 ms, the implementation tolerance). arena/cmd/arena-node/consumer_slowdown.go:72
# sleepContext waits on time.NewTimer(d) (a Go timer fires no earlier than d: early tolerance 0); the ConsumerSlowdown delay_ms
# becomes that duration at arena/internal/intervention/registry.go:566 (Registry.Consumer, line 547, active record
# activeLocked(ConsumerSlowdown, slot) line 560): time.Duration(Params["delay_ms"]) * time.Millisecond (integer ms): res = 1 ms.
# (registry.go:511 / 542 convert latency_ms, a different quantity.) DELAY_RES_CITES is checked against the Go source by the tests.
DELAY_RES_S = max(0.001, 0.0)
DELAY_RES_CITES = (('arena/cmd/arena-node/consumer_slowdown.go', 72, 't := time.NewTimer(d)'),
                   ('arena/internal/intervention/registry.go', 547, 'func (r *Registry) Consumer(slot string) time.Duration {'),
                   ('arena/internal/intervention/registry.go', 560, 'rec := r.activeLocked(ConsumerSlowdown, slot)'),
                   ('arena/internal/intervention/registry.go', 566, 'return time.Duration(rec.spec.Params["delay_ms"]) * time.Millisecond'))
DELAY_RES_SOURCE = ('arena/cmd/arena-node/consumer_slowdown.go:72 sleepContext time.NewTimer(d) (fires no earlier than d: early tolerance '
                    '0); arena/internal/intervention/registry.go:566 Registry.Consumer (line 547, active ConsumerSlowdown record line 560) '
                    'returns time.Duration(Params["delay_ms"]) * time.Millisecond (integer milliseconds: 1 ms quantum): res = max(1 ms, '
                    '0) (lead ruling D-CONST-2)')
DELAY_MS_BOUNDS = (1, 10000)      # arena/internal/intervention/registry.go ConsumerSlowdown delay_ms {1, 10000}; actuator/unverified.go
HANDLER_EXPORT_RTOL = 1e-3        # L3: handler_mean_s vs sum handler_s / sum consumed agree to the export rounding (6 decimals)
TECH_TAGS = ('queue.rabbitmq', 'queue.amqp')   # I1 queue_slots technology / families.FAMILIES F08 requires.technology
SIGNALS_NEEDED = ('metrics', 'kube_state')     # queue_depth + queue_consume_duration_seconds; container restarts (requeue)
CHECKS_PER_EPISODE = 2            # the Holm family of one F08 episode: F08-M-CONSUME-RATIO (effect), F08-M-RECOVERY-DEPTH (recovery)
_FLOORS = _executor_floors()      # base.executor_floors: read from B's Go source (review MINOR-5: never a remembered number)
MAX_WINDOW_S = _FLOORS['max_window_s']
CI_NOTE = re.compile(r'^design ci_level = ([0-9.]+):')   # the I3 record's frozen design note (I3 has no ci field; F07 reads it so)
RABBIT_FACTS = ('arena/internal/queue/rabbitmq.go: Prepare(queue, Concurrency) sets channel Qos prefetch = Concurrency and Concurrency '
                'workers each process one delivery (no batch ack); queue_depth = ready + local unacked (rabbitOutstandingWork), sampled '
                'only with exactly one broker consumer; no hot requeue (DLQ or bounded drop)')
B1_REVIEW = (os.path.join(core.V2_ROOT, 'reports', 'REVIEW-FO-CASE-B1-CATALOGUE-V2-c7e5c0e.md'),
             '7bf4cc60a4695fd0ca7e19f1ed43f72b49ec105c4fa4399204ad51945a8e1dfb')
V1_REFERENCE = {'governing': False, 'q01': 'C13 Q01-V3 b0a354d3 F-RABBIT-CONSUMER-SLOWDOWN', 'effect_criterion_messages': 29,
                'recovery_ceiling_messages': 2.5, 'drain_seconds': 20, 'ladder_delay_ms': [500, 1000],
                'r1_handler_fraction': 0.9, 'r2_capacity_slack': 1.1,
                'note': 'comparative only (derived acceptance governs): never a floor, fallback, ceiling or veto'}
METRICS = ('slot_queue_consume_rate_ratio', 'slot_queue_depth_growth', 'slot_queue_growth_rate', 'slot_queue_handler_mean_s',
           'slot_queue_arrival_rate', 'queue_redelivered_total')
MOVES = {'slot_queue_consume_rate_ratio': 'decrease', 'slot_queue_depth_growth': 'increase'}
# parameters that feed a minimum detectable effect, a window or a tolerance: never V1_REFERENCE, never an outcome statistic
MDE_FEEDING = ('arrival_rate_per_s', 'arrival_dispersion', 'handler_s', 'handler_lo_s', 'handler_hi_s', 'consumer_capacity_per_s',
               'consumer_replicas', 'consumer_concurrency', 'healthy_depth_max', 'healthy_depth_mean', 'healthy_depth_var',
               'scrape_interval_s', 'scrape_gap_max_s', 'missed_scrape_rate', 'fault_duration_s', 'recovery_timeout_s',
               'baseline_duration_s')


def _n(x, nd=6):
    """A JSON-safe scalar (finite floats rounded; inf -> 'inf')."""
    if x is None or isinstance(x, (bool, int, str)):
        return x
    if not math.isfinite(x):
        return 'inf' if x > 0 else ('-inf' if x < 0 else 'nan')
    return round(x, nd)


def _nums(d):
    return {k: _n(v) for k, v in d.items()}


def _fin(x, big=1e9):
    return x if math.isfinite(x) else (big if x > 0 else -big)


def pnum(value, provenance, source, at, unit=None, evidence_id=None, n=None, evidence_key=None):
    r = {'value': _n(value), 'provenance': provenance, 'source': source, 'at': at}
    if unit:
        r['unit'] = unit
    if evidence_id:
        r['evidence_id'] = evidence_id      # exactly the I1 segment evidence_id (A's check_inputs; review MAJOR-2)
    if evidence_key:                        # the series selector inside that segment, e.g. slots["svc/slot"] (iface 1.11)
        r['evidence_key'] = evidence_key
    if n is not None:
        r['n'] = n
    return r


def _latest(*ts):
    from v2.iface import _v
    ts = [t for t in ts if t]
    return max(ts, key=_v.ts_epoch) if ts else None


def garwood(n, t, level):
    """Poisson rate CI of n events in t seconds (Garwood, chi-square via derive.chi2_quantile)."""
    a = 1 - level
    lo = derive.chi2_quantile(a / 2, 2 * n) / 2 if n > 0 else 0.0
    hi = derive.chi2_quantile(1 - a / 2, 2 * n + 2) / 2
    return lo / t, hi / t


def quasi_garwood(n, t, D, level):
    """Over-dispersed rate CI: Garwood on the n / D equivalent Poisson events, scaled back by D (D = 1: Garwood)."""
    lo, hi = garwood(n / D, t, level)
    return lo * D, hi * D


def binom_tail_m(n, p, alpha):
    """Smallest m with P(Bin(n, p) > m) <= alpha (tolerated missed scrapes among n; derive.py _derive_once form)."""
    m = 0
    while m < n and sum(math.comb(n, j) * p ** j * (1 - p) ** (n - j) for j in range(m + 1, n + 1)) > alpha:
        m += 1
    return m


def tail_threshold(q, n, alpha):
    """Smallest integer k >= 1 with n q^k <= alpha (union bound over n samples of a tail with ratio q)."""
    if q <= 0:
        return 1
    return max(1, int(math.ceil(math.log(alpha / n) / math.log(q) - 1e-12)))


def geometric_q_from_var(s2):
    """The ratio q of the geometric law on {0, 1, ...} whose variance q / (1 - q)^2 is s2."""
    if not s2 > 0:
        return 0.0
    return ((2 * s2 + 1) - math.sqrt(4 * s2 + 1)) / (2 * s2)


def handler_ratio_se(hs, consumed):
    """Standard error of the ratio estimator h = sum handler_s / sum consumed over n windows (handler_s = per-window SUM):
    se = sqrt(sum e_i^2 / (n - 1) / n) / mean(consumed), e_i = handler_s[i] - h consumed[i] (Cochran ratio estimator)."""
    n, tot = len(hs), sum(consumed)
    if n < 2 or tot <= 0:
        return math.inf
    h = sum(hs) / tot
    s2 = sum((x - h * k) ** 2 for x, k in zip(hs, consumed)) / (n - 1)
    return math.sqrt(s2 / n) / (tot / n)


def depth_null_tail(depth, rho_hi, D, n_healthy, alpha_i):
    """M-7 depth null tail of the healthy queue: the ratios q_mean (geometric fit of the measured mean), q_var (geometric fit of the
    measured variance: the batch-arrival spread) and q_diff (heavy-traffic tail exp(-2 (1 - rho_hi) / (D + 1)) with the measured
    long-run dispersion D; 1 when rho_hi >= 1), the binding (largest) ratio and the N1 level k_H a healthy segment of n_healthy
    samples exceeds with probability <= alpha_i (None when q >= 1: no stationary tail)."""
    m, s2 = statistics.mean(depth), statistics.variance(depth)
    qs = {'q_mean': m / (1.0 + m) if m > 0 else 0.0, 'q_var': geometric_q_from_var(s2),
          'q_diff': math.exp(-2.0 * (1.0 - rho_hi) / (D + 1.0)) if rho_hi < 1 else 1.0}
    key = max(sorted(qs), key=lambda k: qs[k])
    q = qs[key]
    return dict(qs, q=q, binding=key, k_healthy=tail_threshold(q, n_healthy, alpha_i) if q < 1 else None)


def depth_trend(depth, step):
    """OLS slope of the depth series (messages / s) and its t statistic (0 when the residual variance is 0 and the slope is 0)."""
    n = len(depth)
    ts = [i * step for i in range(n)]
    tm, dm = sum(ts) / n, sum(depth) / n
    sxx = sum((t - tm) ** 2 for t in ts)
    b = sum((t - tm) * (d - dm) for t, d in zip(ts, depth)) / sxx
    res = sum((d - dm - b * (t - tm)) ** 2 for t, d in zip(ts, depth))
    se = math.sqrt(res / (n - 2) / sxx) if n > 2 and res > 0 else 0.0
    return b, (b / se if se > 0 else (math.inf if b > 0 else 0.0))


def consume_ratio_test(rho_m, lam, X, T_B, D, a_i, power_req=None):
    """The consume-rate-ratio check at the minimum-effect ratio rho_m: (criterion c_R, se0, se1, power)."""
    if not (X > 0 and T_B > 0 and lam > 0):
        return -math.inf, math.inf, math.inf, 0.0
    se0 = math.sqrt(D / (lam * X) + D / (lam * T_B))
    c_R = 1.0 - derive.z(1 - a_i) * se0
    se1 = math.sqrt(D * rho_m / (lam * X) + D * rho_m ** 2 / (lam * T_B))
    pw = statistics.NormalDist().cdf((c_R - rho_m) / se1) if se1 > 0 else (1.0 if c_R > rho_m else 0.0)
    return c_R, se0, se1, pw


def _check_types(world_profile, measurement, overrides, policy):
    """Only wrong Python types raise (LEAD ruling): every degraded data input is a quantified refusal instead."""
    if not isinstance(world_profile, dict):
        raise TypeError('world_profile must be a dict, got %s' % type(world_profile).__name__)
    for name, x in (('measurement', measurement), ('overrides', overrides), ('policy', policy)):
        if x is not None and not isinstance(x, dict):
            raise TypeError('%s must be a dict or None, got %s' % (name, type(x).__name__))


def _input_refusal(wp, meas):
    """(surrogate profile or None, refusal) for a degraded data input, else None (review MINOR-14):
    an invalid I1 world profile -> TOPOLOGY (F09 form, on a surrogate that references what was supplied); a measurement of another
    world profile -> TELEMETRY (F04 numbers); a measurement that is not a valid I1 world-measurement.v1 -> TELEMETRY."""
    from v2.iface import _v, world as i1
    why = i1.validate_profile(wp)
    if why:
        fields = sorted({str(w).split(':', 1)[0].strip() for w in why})
        w = wp.get('world') if isinstance(wp.get('world'), dict) else {}
        wid = w.get('world_id')
        wid = wid if isinstance(wid, str) and _v.NAME_RE.match(wid) else 'invalid-world-profile'
        pa, bad = wp.get('produced_at'), []
        _v.Ts().check(pa, 'produced_at', bad)
        sur = {'schema': i1.PROFILE_SCHEMA, 'world': {'world_id': wid}, 'produced_at': pa if not bad else '1970-01-01T00:00:00Z',
               'content_sha256': common.sha256_obj({k: v for k, v in wp.items() if k != 'content_sha256'})}
        return sur, {'class': 'TOPOLOGY', 'reason': 'the world profile is not a valid %s (%d problems: %s): no queue slot, consumer or call '
                     'path is read from it' % (i1.PROFILE_SCHEMA, len(why), '; '.join(str(x) for x in why[:3])),
                     'numbers': {'profile_problems': len(why), 'invalid_fields': len(fields), 'first_invalid_field': fields[0][:200],
                                 'profile_valid': False, 'profile_sha256': sur['content_sha256']}}
    if meas is None:
        return None
    ref = (meas.get('world_profile') or {}).get('sha256') if isinstance(meas.get('world_profile'), dict) else None
    if ref != wp.get('content_sha256'):
        return None, {'class': 'TELEMETRY', 'reason': 'the measurement %s is not of this world profile (ref %s, profile %s)'
                      % (meas.get('measurement_id'), ref, wp.get('content_sha256')),
                      'numbers': {'matching_profile_refs': 0, 'required_matching_profile_refs': 1,
                                  'measurement_profile_sha256': ref, 'profile_sha256': wp.get('content_sha256')}}
    why = i1.validate_measurement(meas)
    if why:
        return None, {'class': 'TELEMETRY', 'reason': 'the measurement is not a valid %s (%d problems: %s)'
                      % (i1.MEASUREMENT_SCHEMA, len(why), '; '.join(str(x) for x in why[:3])),
                      'numbers': {'measurement_problems': len(why), 'measurement_valid': False}}
    return None


def _view(wp, meas):
    """The fields F08 reads from a valid I1 world profile (and its valid I1 measurement, when given; _input_refusal checked both)."""
    svc = {s['name']: s for s in wp['services']}
    edges = wp['dependency_graph']['edges']
    queues = []
    for e in edges:
        if e['kind'] == 'async_queue':
            cons = svc.get(e['to']) or {}
            qs = [x for x in cons.get('queue_slots') or [] if x['slot'] == e['slot'] and x.get('role') == 'consumer']
            queues.append({'name': e['slot'], 'producer': e['from'], 'consumer': e['to'],
                           'technology': qs[0]['technology'] if qs else None,
                           'concurrency': qs[0].get('consumer_concurrency') if qs else None,
                           'consumer_rps': qs[0].get('consumer_rps') if qs else None})
    segs = {}
    h0 = ((meas or {}).get('segments') or [None])[0] or {}
    cons = {(q['consumer'], q['name']) for q in queues}
    for key, ss in sorted((h0.get('slots') or {}).items()):  # I1 rev 1.2 segment.slots{"svc/slot"} (never an evidence_id suffix)
        svc_name, _, slot = key.partition('/')
        if ss.get('kind') != 'queue' or not all(k in ss for k in ('depth', 'consumed', 'handler_s')):
            continue
        if slot in segs and (svc_name, slot) not in cons:
            continue  # the consumer's series governs; a producer's view only when no consumer series exists
        x = {k: v for k, v in h0.items() if k not in ('slots', 'services', 'queue')}
        x.update(evidence_id=h0['evidence_id'], evidence_key='slots["%s"]' % key,
                 queue={k: ss[k] for k in ('depth', 'consumed', 'handler_s', 'arrival_counts', 'handler_mean_s') if k in ss})
        segs[slot] = x
    tel = wp.get('telemetry') or {}
    front = {wp['traffic_plan']['front_door']['service']} | {n for n, s in svc.items() if s.get('role') == 'front_door'}
    return {'svc': svc, 'edges': edges, 'queues': queues, 'segs': segs, 'measured': meas is not None,
            'signals': sorted(set(tel.get('required') or []) | set(tel.get('optional') or [])), 'durations': wp['durations'],
            'front': sorted(front), 'world_id': wp['world']['world_id'], 'profile_at': wp['produced_at'],
            'measured_at': (meas or {}).get('measured_at'), 'sealed_at': ((meas or {}).get('stage') or {}).get('sealed_at')}


def _sync_hops(v, src):
    """Shortest sync_http path length from a front door to src (None when src is not on the request path)."""
    adj = {}
    for e in v['edges']:
        if e['kind'] == 'sync_http':
            adj.setdefault(e['from'], []).append(e['to'])
    frontier, seen, hops = list(v['front']), set(v['front']), 0
    while frontier:
        if src in frontier:
            return hops
        nxt = []
        for n in frontier:
            for m in sorted(adj.get(n, ())):
                if m not in seen:
                    seen.add(m)
                    nxt.append(m)
        frontier, hops = nxt, hops + 1
    return None


def _policy_refusal(reason, **numbers):
    return {'class': 'POLICY', 'reason': 'POLICY %s' % reason, 'numbers': _nums(numbers)}


def _policy(pol):
    """(P, refusal) from an I3 science-policy.v1: (None, a quantified POLICY refusal) without one (review MINOR-9), when it is
    invalid, has no usable minimum_effect.F08.slot_queue_consume_rate_ratio or no single frozen 'design ci_level = x:' note (review
    MINOR-10: I3 has no ci field); else P {alpha_fw, alpha, power, ci, kind, v, entry, ...}."""
    if pol is None:
        return None, _policy_refusal('no I3 science-policy.v1 was given: the F08 design needs family_wise.alpha, alpha, power, %s and '
                                     'the frozen design note ci_level; F08 has no default and uses no V1 value' % POLICY_ENTRY,
                                     policy_given=0, policy_entries_missing=5)
    from v2.iface import derivation
    why = derivation.validate_policy(pol)
    if why:
        return None, _policy_refusal('the science policy is not a valid I3 science-policy.v1 (%s)' % '; '.join(why[:3]),
                                     policy_problems=len(why))
    fam = (pol.get('minimum_effect') or {}).get('F08') or {}
    me = fam.get(GOVERNING)
    if me is None:
        return None, _policy_refusal('policy %s declares no %s (F08 entries: %s); the governing effect has no minimum effect of interest'
                                     % (pol['policy_id'], POLICY_ENTRY, ','.join(sorted(fam)) or 'none'),
                                     f08_minimum_effect_entries=len(fam), consume_rate_ratio_entries=0)
    v, form, bq = float(me['value']), me['form'], me.get('baseline_quantity') or ''
    if me['direction'] != 'decrease':
        return None, _policy_refusal('%s direction %s (the slowdown decreases the consume rate)' % (POLICY_ENTRY, me['direction']),
                                     consume_rate_ratio_entries=1, direction_decrease=0)
    if form == 'absolute' or bq in ('slot_queue_arrival_rate', GOVERNING):
        kind, ok = 'ratio', 0 < v < 1     # the consume-rate ratio at the minimum effect (relative to the measured healthy rate)
    elif bq == 'mechanism.nominal_effect.%s' % GOVERNING:
        kind, ok = 'nominal', 0 < v <= 1  # v x the mechanism's nominal decrease 1 - rho_nom(d) (Workstream A form)
    else:
        return None, _policy_refusal('%s is relative to %r: F08 reads an absolute ratio, a ratio relative to the measured '
                                     'slot_queue_arrival_rate, or mechanism.nominal_effect.%s' % (POLICY_ENTRY, bq, GOVERNING),
                                     consume_rate_ratio_entries=1, value=v)
    if not ok:
        return None, _policy_refusal('%s value %g outside %s' % (POLICY_ENTRY, v, '(0, 1)' if kind == 'ratio' else '(0, 1]'),
                                     consume_rate_ratio_entries=1, value=v)
    ci = [float(m.group(1)) for m in (CI_NOTE.match(n) for n in pol.get('notes') or []) if m]
    if len(ci) != 1 or not 0 < ci[0] < 1:
        return None, _policy_refusal('the science policy %s states %d frozen design notes "design ci_level = x:" (exactly one in (0, 1) '
                                     'is required: the confidence level of every measured input)' % (pol['policy_id'], len(ci)),
                                     policy_given=1, policy_entries_missing=1, ci_level_notes=len(ci))
    return {'alpha_fw': float(pol['family_wise']['alpha']), 'alpha': float(pol['alpha']), 'power': float(pol['power']), 'ci': ci[0],
            'kind': kind, 'v': v, 'entry': me, 'policy_id': pol['policy_id'], 'status': pol['status'],
            'sha256': pol['content_sha256'], 'declared_at': pol['declared_at']}, None


class _Cand:
    def __init__(self, q):
        self.q, self.checks, self.refusal, self.inputs, self.derived = q, [], None, {}, {}

    def check(self, cid, ok, cls, reason, **numbers):
        self.checks.append({'id': cid, 'ok': bool(ok), 'class': cls, 'reason': reason, 'numbers': _nums(numbers)})
        if not ok and self.refusal is None:
            self.refusal = {'class': cls, 'reason': '%s %s/%s: %s' % (cid, self.q['name'], self.q['consumer'], reason), 'numbers': _nums(numbers)}
        return ok


def _effect_at(d_ms, P, M):
    """The effect design at delay d_ms (fault duration M['T_f']): offset, window, rho_nom, rho_m, criterion and power."""
    d = d_ms / 1000.0
    c, r, h_lo, h_hi, lam_lo = M['c'], M['r'], M['h_lo'], M['h_hi'], M['lam_lo']
    mu_nom = (r - 1) * c / h_lo + c / (h_lo + d)          # the largest fault service (smallest decrease): h_lo
    rho_nom = min(1.0, mu_nom / lam_lo)
    rho_m = P['v'] if P['kind'] == 'ratio' else 1.0 - P['v'] * (1.0 - rho_nom)
    offset = derive.ceil_to(max(h_hi + d, M['dt']), M['dt'])  # the first slowed completion is <= h + d after onset
    X = M['T_f'] - offset
    Xc = X - M['gap_q']                                     # the counter increase between the observed scrapes inside X
    c_R, se0, se1, pw = consume_ratio_test(rho_m, lam_lo, Xc, M['T_B'], M['D'], M['a_i'])
    return {'delay_ms': d_ms, 'rho_nom': rho_nom, 'rho_m': rho_m, 'offset': offset, 'X': X, 'Xc': Xc, 'c_R': c_R, 'se0': se0,
            'se1': se1, 'power': pw, 'reaches_mde': rho_nom <= rho_m + 1e-12}


def r1_r2(d_ms, e, M):
    """D-CONST-1 #6 / #7 at the policy alpha (z_a = z_(1-alpha)) for delay d_ms and its effect design e:
    R1 threshold d - z_a se_D - res, se_D = sigma sqrt(1 / N_X + 1 / N_B) (N_X = deliveries of the slowed consumer over X', N_B of
    the baseline, both at the power level, derive.lower_count), res = DELAY_RES_S (D-CONST-2); separable when d > 2 z_a se_D + res; R2 slack 1 + z_a sqrt(D / (mu_f,lo X'))
    + (h_hi + d) / X'."""
    d = d_ms / 1000.0
    mu_f_lo = (M['r'] - 1) * M['c'] / M['h_hi'] + M['c'] / (M['h_hi'] + d)
    n_x = derive.lower_count(mu_f_lo * e['Xc'], M['D'], M['power']) if e['Xc'] > 0 else 0.0
    n_b = derive.lower_count(M['lam_lo'] * M['T_B'], M['D'], M['power'])
    se = M['sigma_h'] * math.sqrt(1.0 / n_x + 1.0 / n_b) if n_x > 0 and n_b > 0 else math.inf
    slack = 1.0 + M['z_a'] * math.sqrt(M['D'] / (mu_f_lo * e['Xc'])) + (M['h_hi'] + d) / e['Xc'] if e['Xc'] > 0 else math.inf
    return {'r1_threshold_s': d - M['z_a'] * se - DELAY_RES_S, 'r1_se_s': se,
            'r1_separable': n_x >= 1 and d > 2 * M['z_a'] * se + DELAY_RES_S,
            'r2_slack': slack, 'n_x': n_x, 'n_b': n_b, 'mu_f_lo': mu_f_lo}


def _fault_min(d_ms, P, M, power):
    """The shortest fault duration (a whole number of scrape steps, <= MAX_WINDOW_S) at which delay d_ms keeps its power; None if none."""
    off = _effect_at(d_ms, P, M)['offset']
    for k in range(1, int(MAX_WINDOW_S // M['dt']) + 1):
        if off + k * M['dt'] > MAX_WINDOW_S:
            break
        e = _effect_at(d_ms, P, dict(M, T_f=off + k * M['dt']))
        if e['Xc'] > 0 and e['power'] >= power and e['c_R'] > e['rho_m'] and e['reaches_mde']:
            return off + k * M['dt']
    return None


def _candidate(v, q, P):
    """Every eligibility / feasibility check of one queue slot (in order; the first failure is the candidate's refusal)."""
    c = _Cand(q)
    cons, prod = v['svc'].get(q['consumer']), v['svc'].get(q['producer'])
    if not c.check('T1-RABBITMQ', q['technology'] in TECH_TAGS, 'TOPOLOGY',
                   'queue slot technology %s (a rabbitmq slot, %s, is required)' % (q['technology'], '|'.join(TECH_TAGS)),
                   rabbitmq_slot=int(q['technology'] in TECH_TAGS)):
        return c
    c.check('T2-DEPLOYMENT', cons is not None and cons['kind'] == 'deployment', 'TOPOLOGY',
            'consumer workload kind %s (families.FAMILIES F08 requires deployment: the intervention is an arena-node exec)'
            % (cons or {}).get('kind'), consumer_is_deployment=int(bool(cons) and cons['kind'] == 'deployment'),
            consumer_replicas=int((cons or {}).get('replicas') or 0))
    hops = _sync_hops(v, q['producer'])
    c.check('T3-REQUEST-PATH', prod is not None and hops is not None, 'TOPOLOGY',
            'producer %s is %s the request path (sync_http edges from front door %s)'
            % (q['producer'], 'on' if hops is not None else 'not on', ','.join(v['front']) or '<none>'),
            sync_hops_from_front_door=hops if hops is not None else -1)
    cc = q['concurrency'] or {}
    cc_ok = isinstance(cc.get('value'), int) and cc['value'] >= 1 and cc.get('provenance') not in (None, 'V1_REFERENCE')
    if not c.check('M0-CONSUMER-CONCURRENCY', cc_ok, 'MECHANISM',
                   'I1 queue_slots[%s].consumer_concurrency is %s (rev 1.2: the RabbitMQ prefetch = worker count, with a provenance '
                   'other than V1_REFERENCE, is required: it sets the healthy and fault service rates)'
                   % (q['name'], cc.get('provenance', 'absent') if cc else 'absent'),
                   consumer_concurrency_declared=int(bool(cc)), consumer_concurrency_value=cc.get('value') if cc_ok else 0):
        return c
    seg = v['segs'].get(q['name'])
    if not c.check('L0-QUEUE-MEASURED', cons is not None and seg is not None, 'TELEMETRY',
                   'no I1 segment.slots[<consumer>/%s] queue series (%s)' % (q['name'], 'a measurement without that slot' if v['measured']
                                                                         else 'no measurement given'),
                   measurement_given=int(v['measured']), queue_segments=len(v['segs'])):
        return c
    # ---- measured / declared inputs (the per-slot I1 segment; evidence_id = the segment id, evidence_key = the slot selector)
    eid, ekey, qm, dt = seg['evidence_id'], seg['evidence_key'], seg['queue'], float(seg['step_s'])
    t_meas = seg.get('end') or v['measured_at']   # the instant the measured values are established (pre-injection, <= the seal)

    def meas(value, source, unit=None, n=None):
        return pnum(value, 'MEASURED', source, t_meas, unit, eid, n, ekey)
    depth = [float(x) for x in qm['depth']]
    consumed = [float(x) for x in qm['consumed']]
    hs = [float(x) for x in qm['handler_s']]
    nw = len(depth)
    if not c.check('L2-SERIES', nw >= 3 and len(consumed) == nw and len(hs) == nw and sum(consumed) > 0, 'TELEMETRY',
                   'the queue segment has %d depth / %d consumed / %d handler windows, %g consumed (>= 3 aligned windows with '
                   'consumption required)' % (nw, len(consumed), len(hs), sum(consumed)),
                   depth_windows=nw, consumed_windows=len(consumed), handler_windows=len(hs), consumed=sum(consumed)):
        return c
    r, cpod = int(cons['replicas']), int(cc['value'])
    # handler_s is the per-window SUM (lead ruling): the mean handler time is sum handler_s / sum consumed
    h = sum(hs) / sum(consumed)
    per = [x / k for x, k in zip(hs, consumed) if k > 0]
    h_se = handler_ratio_se(hs, consumed)
    sigma_h = math.sqrt(sum((x - h * k) ** 2 for x, k in zip(hs, consumed)) / (nw - 1) / (sum(consumed) / nw))
    hm = qm.get('handler_mean_s')
    busy_cap = r * cpod * (dt + max(per))                 # a window's handler seconds <= r c (dt + one straddling handler; a bound)
    l3 = (hm is None or abs(h - hm) <= HANDLER_EXPORT_RTOL * hm + 1e-6) and max(hs) <= busy_cap and h > 0
    if not c.check('L3-HANDLER-SUM', l3, 'TELEMETRY',
                   'handler_s is not the per-window SUM of handler seconds: sum handler_s / sum consumed = %.6g s vs handler_mean_s %s; '
                   'largest window sum %.4g s vs the busy-time cap r c (dt + the largest window mean) = %.4g s'
                   % (h, 'absent' if hm is None else '%.6g s' % hm, max(hs), busy_cap),
                   handler_mean_from_sums_s=h, handler_mean_s=hm if hm is not None else -1, window_handler_sum_max_s=max(hs),
                   busy_cap_s=busy_cap):
        return c
    arr = [consumed[i] + depth[i] - depth[i - 1] for i in range(1, nw)]
    T0 = (nw - 1) * dt
    n_a = max(0.0, sum(arr))
    # long-run index of dispersion per series: (var / mean) x tau of that series (the asymptotic count variance / mean), floored at 1
    D_arr, D_con = derive.dispersion(arr), derive.dispersion(consumed)
    t_arr, t_con = derive.autocorr_tau(arr)[0], derive.autocorr_tau(consumed)[0]
    lr = [x * t for x, t in ((D_arr, t_arr), (D_con, t_con)) if math.isfinite(x)]
    D_w = max([1.0] + [x for x in (D_arr, D_con) if math.isfinite(x)])
    D = max([1.0] + lr)
    tau = t_arr if (lr and math.isfinite(D_arr) and D_arr * t_arr >= max(lr)) else t_con
    lam = n_a / T0
    mu_h = r * cpod / h
    b_q, m_bar = max(depth), sum(depth) / nw
    s2 = statistics.variance(depth)
    gaps = [float(g) for g in (seg.get('scrape') or {}).get('gaps_s') or []] or [dt]
    gap_q = max(max(gaps), dt)
    miss = sum(1 for g in gaps if g > 1.5 * dt) / len(gaps)
    T_f, T_rec = float(v['durations']['fault_s']), float(v['durations']['recovery_timeout_s'])
    T_B = float(v['durations']['baseline_s'])
    U = r * cpod
    pat = v['profile_at']
    crps = q['consumer_rps'] or {}
    c.inputs = {
        'arrival_rate_per_s': meas(lam, 'conservation consumed + depth increase over %d windows of %g s' % (nw - 1, dt), 'per_s', nw - 1),
        'arrival_dispersion': meas(D, 'long-run index of dispersion max(1, (var / mean) x tau) over the per-window arrivals (%s x %s) and '
                                   'consumed counts (%s x %s) (derive.dispersion, derive.autocorr_tau)'
                                   % (_n(D_arr), _n(t_arr), _n(D_con), _n(t_con)), None, nw - 1),
        'handler_s': meas(h, 'sum handler_s / sum consumed (handler_s = per-window SUM, measure_export.py increase of '
                          'queue_consume_duration_seconds_sum)', 's', nw),
        'consumer_capacity_per_s': meas(mu_h, 'measured consumer rps r c / h (r replicas, c consumer_concurrency)', 'per_s'),
        'delay_resolution_s': pnum(DELAY_RES_S, 'DECLARED', DELAY_RES_SOURCE, pat, 's'),
        'handler_delivery_sd_s': meas(sigma_h, 'per-delivery handler sd sqrt(sum (handler_s[i] - h consumed[i])^2 / (n - 1) / mean '
                                      'consumed) (ratio-estimator residuals)', 's', nw),
        'consumer_replicas': pnum(r, 'DECLARED', 'I1 world profile services[%s].replicas' % q['consumer'], pat),
        'consumer_concurrency': pnum(cpod, cc['provenance'], 'I1 queue_slots[%s].consumer_concurrency: %s; %s'
                                     % (q['name'], cc.get('source', '-'), RABBIT_FACTS), cc.get('at') or pat,
                                     evidence_id=cc.get('evidence_id')),
        'healthy_depth_max': meas(b_q, 'healthy depth max (ready + unacked)', 'messages', nw),
        'healthy_depth_mean': meas(m_bar, 'healthy depth mean', 'messages', nw),
        'healthy_depth_var': meas(s2, 'healthy depth sample variance', None, nw),
        'scrape_interval_s': meas(dt, 'segment step_s', 's'),
        'scrape_gap_max_s': meas(gap_q, 'largest observed scrape gap', 's', len(gaps)),
        'missed_scrape_rate': meas(miss, 'fraction of gaps > 1.5 x the interval (derive.py)', None, len(gaps)),
        'fault_duration_s': pnum(T_f, 'DECLARED', 'I1 world profile durations.fault_s', pat, 's'),
        'recovery_timeout_s': pnum(T_rec, 'DECLARED', 'I1 world profile durations.recovery_timeout_s', pat, 's'),
        'baseline_duration_s': pnum(T_B, 'DECLARED', 'I1 world profile durations.baseline_s (the consume-rate baseline window)', pat, 's')}
    if isinstance(crps.get('value'), (int, float)):   # comparison only: the measured capacity governs
        c.inputs['consumer_rps_declared'] = pnum(crps['value'], crps.get('provenance', 'DECLARED'), 'I1 queue_slots[%s].consumer_rps: %s '
                                                 '(comparison with the measured r c / h = %.4g/s; not a design input)'
                                                 % (q['name'], crps.get('source', '-'), mu_h), crps.get('at') or pat, 'per_s')
    # ---- policy-free structural checks (a policy never rescues them)
    c.check('E1-SINGLE-TARGET-POD', r == 1, 'EXECUTOR',
            'the consumer has %d replicas: the intervention lives in ONE pod (fault/live/control.go), the sealed target-identity check '
            'admits exactly one target pod (B-1 review MINOR-2) and the RabbitMQ depth sampler requires exactly one broker consumer; the '
            '%d unaffected pods also serve %.4f/s against measured arrivals %.4f/s' % (r, r - 1, (r - 1) * cpod / h, lam),
            replicas=r, unaffected_capacity_per_s=(r - 1) * cpod / h, arrival_per_s=lam)
    missing = [s for s in SIGNALS_NEEDED if s not in v['signals']]
    c.check('L1-SIGNALS', not missing, 'TELEMETRY', 'world telemetry signals %s lack %s (queue_depth, queue_consume_duration_seconds, '
            'container restarts)' % (v['signals'], missing), missing=','.join(missing) or '-', missing_count=len(missing),
            signals_present=len(v['signals']))
    if P is None:   # the structural refusal (if any) stands; the CI-based checks need the policy ci_level
        return c
    # ---- confidence bounds at the policy ci_level (review MINOR-10) and the capacity checks
    ci = P['ci']
    zh = derive.z(1 - (1 - ci) / 2)
    h_lo, h_hi = max(h - zh * h_se, 1e-6), h + zh * h_se   # ratio-estimator CI (NOT min / max of the per-window means: biased)
    lam_lo, lam_hi = quasi_garwood(n_a, T0, D, ci) if n_a > 0 else (0.0, garwood(0, T0, ci)[1])
    mu_h_lo = r * cpod / h_hi
    c.inputs['arrival_rate_lo_per_s'] = meas(lam_lo, 'quasi-Poisson Garwood lower end at ci_level %g (D %.3g)' % (ci, D), 'per_s', nw - 1)
    c.inputs['arrival_rate_hi_per_s'] = meas(lam_hi, 'quasi-Poisson Garwood upper end at ci_level %g (D %.3g)' % (ci, D), 'per_s', nw - 1)
    c.inputs['handler_lo_s'] = meas(h_lo, 'ratio estimator sum handler_s / sum consumed - z se at ci_level %g (se %.6g s from the window '
                                    'residuals handler_s[i] - h consumed[i])' % (ci, h_se), 's', nw)
    c.inputs['handler_hi_s'] = meas(h_hi, 'ratio estimator sum handler_s / sum consumed + z se at ci_level %g (se %.6g s)' % (ci, h_se),
                                    's', nw)
    c.check('M1-UNAFFECTED-CAPACITY', (r - 1) * cpod / h_lo < lam_lo, 'MECHANISM',
            'the %d unaffected pods serve %.4f/s >= arrivals %.4f/s (lower end at ci_level %g): no delay on one pod lowers the consume rate'
            % (r - 1, (r - 1) * cpod / h_lo, lam_lo, ci), unaffected_capacity_per_s=(r - 1) * cpod / h_lo, arrival_lo_per_s=lam_lo)
    c.check('C1-HEALTHY-CAPACITY', lam_hi < mu_h_lo, 'CAPACITY',
            'healthy utilisation lambda_hi / mu_h(h_hi) = %.4f / %.4f = %.3f (< 1 required: consumption equals arrivals and the backlog '
            'drains after removal; point utilisation %.3f, the CI from %.1f arrivals at dispersion %.3g = %.2f Poisson-equivalent events)'
            % (lam_hi, mu_h_lo, lam_hi / mu_h_lo, lam / mu_h_lo, n_a, D, n_a / D),
            arrival_hi_per_s=lam_hi, consumer_capacity_per_s=mu_h_lo, utilisation_hi=lam_hi / mu_h_lo, utilisation_point=lam / mu_h_lo,
            arrival_dispersion=D, poisson_equivalent_events=n_a / D)
    slope, tstat = depth_trend(depth, dt)
    zc = derive.z(1 - (1 - ci) / 2)
    c.check('C2-HEALTHY-STABLE', not (slope > 0 and tstat > zc and slope * T0 >= 1.0), 'CAPACITY',
            'the healthy depth trends up at %.4f messages/s (t %.2f > %.2f, %.1f messages over the segment): the healthy consumer does not '
            'keep up' % (slope, _fin(tstat), zc, slope * T0),
            depth_slope_per_s=slope, t_statistic=_fin(tstat), t_critical=zc, growth_over_segment=slope * T0)
    if c.refusal is not None:
        return c
    # ---- policy-dependent derivation (I3: family_wise.alpha, power, minimum_effect.F08.slot_queue_consume_rate_ratio)
    a_i, power = P['alpha_fw'] / CHECKS_PER_EPISODE, P['power']
    zp = derive.z(power)
    M = {'c': cpod, 'r': r, 'h_lo': h_lo, 'h_hi': h_hi, 'lam_lo': lam_lo, 'dt': dt, 'gap_q': gap_q, 'T_f': T_f, 'T_B': T_B, 'D': D,
         'a_i': a_i, 'sigma_h': sigma_h, 'z_a': derive.z(1 - P['alpha']), 'power': power}
    unaff = (r - 1) * cpod / h_lo
    d_lo_ms = DELAY_MS_BOUNDS[0]
    if P['kind'] == 'ratio':   # the injection must at least reach the minimum effect: mu_nom(d) <= rho_m lambda_lo
        tgt = P['v'] * lam_lo
        if not c.check('M2-MDE-REACHABLE', unaff < tgt, 'MECHANISM',
                       'unaffected capacity %.4f/s >= the minimum-effect consume rate rho_m lambda_lo = %.4f/s' % (unaff, tgt),
                       unaffected_capacity_per_s=unaff, fault_rate_target_per_s=tgt):
            return c
        d_mde = cpod / (tgt - unaff) - h_lo
        d_lo_ms = max(d_lo_ms, int(math.floor(d_mde * 1000.0 + 1e-9)) + 1)
    else:
        d_mde = None
    if not c.check('M3-DELAY-BOUND', d_lo_ms <= DELAY_MS_BOUNDS[1], 'MECHANISM',
                   'the smallest admissible delay %d ms exceeds the actuator bound %d ms (intervention/registry.go)'
                   % (d_lo_ms, DELAY_MS_BOUNDS[1]), delay_ms=d_lo_ms, delay_mde_s=_fin(d_mde) if d_mde is not None else -1,
                   bound_ms=DELAY_MS_BOUNDS[1]):
        return c
    e0 = _effect_at(d_lo_ms, P, M)
    n_X = int(math.floor(e0['X'] / dt + 1e-9)) + 1 if e0['X'] > 0 else 0
    m_X = binom_tail_m(n_X, miss, a_i)
    if not c.check('S1-EFFECT-SAMPLES', n_X - m_X >= 2 and e0['Xc'] > 0, 'TELEMETRY',
                   'the effect window %g s at %g s scrapes holds %d samples, of which %d may be missed at alpha_i %.4g (>= 2 observed and a '
                   'counter span X - gap > 0 required)' % (e0['X'], dt, n_X, m_X, a_i),
                   effect_window_s=e0['X'], samples=n_X, tolerated_missed=m_X, counter_span_s=e0['Xc']):
        return c
    best, sel, sel_p = e0, None, None
    for d_ms in range(d_lo_ms, DELAY_MS_BOUNDS[1] + 1):   # the smallest powered, R1-separable delay (power is not monotone)
        e = _effect_at(d_ms, P, M)
        if e['Xc'] <= 0:
            break
        if e['power'] > best['power']:
            best = e
        if e['power'] >= power and e['c_R'] > e['rho_m'] and e['reaches_mde']:
            sel_p = sel_p or e
            if r1_r2(d_ms, e, M)['r1_separable']:
                sel = e
                break
    tf_need = _fault_min(best['delay_ms'], P, M, power) if sel_p is None else None
    if not c.check('P1-EFFECT-POWER', sel_p is not None, 'STATISTICAL_POWER',
                   'no delay in [%d, %d] ms detects the minimum effect (consume ratio rho_m %.4f) with power %.2f within the %g s fault: '
                   'best %.3f at %d ms (criterion %.4f, se0 %.4f, counter span %.1f s, baseline %g s, D %.3g); that delay needs a fault of '
                   '%s' % (d_lo_ms, DELAY_MS_BOUNDS[1], best['rho_m'], power, T_f, best['power'], best['delay_ms'], best['c_R'],
                           best['se0'], best['Xc'], T_B, D, '%g s' % tf_need if tf_need else '> %d s' % MAX_WINDOW_S),
                   power_at_mde=best['power'], power_required=power, delay_ms=best['delay_ms'], rho_mde=best['rho_m'],
                   criterion_ratio=best['c_R'], counter_span_s=best['Xc'], dispersion=D, fault_s=T_f,
                   fault_s_needed=tf_need if tf_need else -1):
        return c
    rr = r1_r2(sel_p['delay_ms'], sel_p, M)
    if not c.check('R1-DELAY-SEPARABLE', sel is not None, 'STATISTICAL_POWER',
                   'no powered delay in [%d, %d] ms separates the handler shift from the handler noise at alpha %.4g: at %d ms d = %.4f s '
                   '<= 2 z se_D + res = %.4f s (sigma %.4f s, N_X %.1f, N_B %.1f)' % (sel_p['delay_ms'], DELAY_MS_BOUNDS[1], P['alpha'],
                                                                             sel_p['delay_ms'], sel_p['delay_ms'] / 1000.0,
                                                                             2 * M['z_a'] * rr['r1_se_s'] + DELAY_RES_S,
                                                                             sigma_h, rr['n_x'], rr['n_b']),
                   delay_ms=sel_p['delay_ms'], r1_se_s=rr['r1_se_s'], handler_delivery_sd_s=sigma_h, deliveries_x=rr['n_x'],
                   deliveries_b=rr['n_b']):
        return c
    rr = r1_r2(sel['delay_ms'], sel, M)
    d_ms = sel['delay_ms']
    d = d_ms / 1000.0
    mu_f = unaff + cpod / (h_lo + d)
    mu_f_lo = (r - 1) * cpod / h_hi + cpod / (h_hi + d)
    n_X = int(math.floor(sel['X'] / dt + 1e-9)) + 1
    m_X = binom_tail_m(n_X, miss, a_i)
    n_del = derive.lower_count(mu_f_lo * sel['Xc'], D, power)
    if not c.check('S2-R1-DELIVERIES', n_del >= 1, 'STATISTICAL_POWER',
                   'the slowed consumer completes %.2f deliveries in X with power %.2f (>= 1 required for the R1 handler mean)' % (n_del, power),
                   deliveries_lower=n_del, fault_capacity_per_s=mu_f_lo, effect_window_s=sel['X']):
        return c
    # the smallest fault duration at which this delay keeps its power (a contract bound)
    T_f_min = _fault_min(d_ms, P, M, power)
    # ---- recovery: the depth null tail (M-7: dispersion-aware, validated on the healthy segment), drain, judged window, requeue
    rho_hi = lam_hi / mu_h_lo
    tail = depth_null_tail(depth, rho_hi, D, nw, a_i)
    q_mean, q_var, q_diff, qkey, qg, k_H = (tail[k] for k in ('q_mean', 'q_var', 'q_diff', 'binding', 'q', 'k_healthy'))
    if not c.check('N1-DEPTH-NULL-MODEL', k_H is not None and b_q < k_H, 'STATISTICAL_POWER',
                   'the depth null tail (ratio %.4f, %s) is refuted by the healthy segment: its max %g >= %s, the level %d healthy samples '
                   'exceed with probability <= alpha_i %.4g' % (qg, qkey, b_q, k_H if k_H is not None else 'inf (q >= 1)', nw, a_i),
                   tail_ratio=qg, healthy_max=b_q, healthy_threshold=k_H if k_H is not None else -1, healthy_samples=nw):
        return c
    n_R = 2
    while n_R - binom_tail_m(n_R, miss, a_i) < 2 and n_R < 1000:
        n_R += 1
    band = tail_threshold(qg, n_R, a_i)
    fp_R = min(1.0, n_R * qg ** band)
    backlog = max(0.0, lam_hi - mu_f_lo) * T_f + b_q + U
    nu = mu_h_lo - lam_hi
    T_D = derive.ceil_to(max(0.0, backlog - band) / nu + h_hi, dt)
    T_obs = T_D + n_R * dt + gap_q
    resid = band + 1 + zp * math.sqrt(D * lam_hi * dt)
    if not c.check('C3-RECOVERY-BUDGET', T_obs <= T_rec, 'CAPACITY',
                   'the backlog %.1f messages drains at %.4f/s by %g s; with %d judged scrapes and a %g s gap the recovery needs %g s > the '
                   'recovery timeout %g s' % (backlog, nu, T_D, n_R, gap_q, T_obs, T_rec),
                   backlog_messages=backlog, drain_rate_per_s=nu, drain_s=T_D, recovery_needed_s=T_obs, recovery_timeout_s=T_rec):
        return c
    W = T_f + T_D
    acct = U + int(math.ceil(derive.z(1 - a_i) * math.sqrt(D * lam_hi * W)))
    step = int(math.ceil(lam_hi * gap_q)) + int(math.ceil(D_w)) + int(math.ceil(U))
    c.derived = {
        'delay_ms': d_ms, 'delay_mde_s': d_mde, 'r1_handler_delta_min_s': rr['r1_threshold_s'], 'r1_se_s': rr['r1_se_s'],
        'r1_alpha': P['alpha'], 'r2_capacity_slack': rr['r2_slack'], 'handler_delivery_sd_s': sigma_h, 'fault_capacity_per_s': mu_f, 'fault_capacity_lo_per_s': mu_f_lo,
        'growth_at_delay_per_s': lam_lo - mu_f, 'mde_kind': P['kind'], 'mde_policy_value': P['v'], 'nominal_ratio': sel['rho_nom'],
        'mde_ratio': sel['rho_m'], 'criterion_ratio': sel['c_R'], 'se_h0': sel['se0'], 'se_mde': sel['se1'], 'power_at_mde': sel['power'],
        'effect_offset_s': sel['offset'], 'effect_window_s': sel['X'], 'effect_counter_span_s': sel['Xc'], 'effect_samples': n_X,
        'effect_tolerated_missed': m_X, 'baseline_window_s': T_B, 'alpha_i': a_i, 'false_effect_bound': a_i,
        'fault_duration_min_s': T_f_min, 'dispersion': D, 'dispersion_window': D_w, 'dispersion_tau': tau,
        'tail_ratio': qg, 'tail_ratio_mean': q_mean, 'tail_ratio_var': q_var, 'tail_ratio_diffusion': q_diff, 'tail_ratio_binding': qkey,
        'healthy_null_threshold': k_H, 'recovery_band_messages': band, 'recovery_judged_samples': n_R,
        'false_not_recovered_bound': fp_R, 'stuck_residual_detected_messages': resid, 'backlog_at_removal_messages': backlog,
        'drain_rate_per_s': nu, 'drain_s': T_D, 'recovery_observation_s': T_obs, 'requeue_allowance_messages': U,
        'delivery_accounting_excess_max': acct, 'depth_step_max_messages': step, 'max_gap_s': derive.ceil_to(max(2 * dt, gap_q), dt),
        'consumer_concurrency': cpod}
    return c


def _checks(x, P):
    """The H0 / H1 statement of the episode's two checks (one Holm family) for one derived candidate."""
    a_fw, power = P['alpha_fw'], P['power']
    holm = ('Holm step-down over the %d checks of one F08 episode (F08-M-CONSUME-RATIO, F08-M-RECOVERY-DEPTH) at family_wise.alpha %.4g '
            'controls P(at least one false rejection among the checks whose H0 is true) <= %.4g. The thresholds are fixed before '
            'injection at alpha_i = alpha / %d (the first Holm step), which is valid at every rank. It does not claim that each check, or '
            'each valid fault episode, has a %.4g false-rejection probability.' % (CHECKS_PER_EPISODE, a_fw, a_fw, CHECKS_PER_EPISODE, a_fw))
    mde_txt = ('rho_m = %.4g (policy %s, %s)' % (x['mde_ratio'], POLICY_ENTRY, 'the ratio at the minimum effect' if x['mde_kind'] == 'ratio'
               else '1 - %g x the nominal decrease 1 - %.4f' % (x['mde_policy_value'], x['nominal_ratio'])))
    return {'holm': holm, 'hypotheses': [
        {'id': 'F08-M-CONSUME-RATIO', 'metric': GOVERNING, 'direction': 'decrease', 'criterion': '<= %.6f' % x['criterion_ratio'],
         'H0': 'no slowdown: the consumer serves at its healthy capacity > lambda, so its consume rate over X equals the arrival rate of the '
               'baseline (R = 1; counts over-dispersed by the measured D = %.4g)' % x['dispersion'],
         'H1': 'the slowed pod serves c / (h + d): R <= %s' % mde_txt,
         'meaning': 'the consumer service rate falls below its healthy rate: the handler delay throttles consumption',
         'type_i': {'alpha_i': _n(x['alpha_i']), 'bound': _n(x['false_effect_bound']),
                    'formula': 'P(R <= 1 - z_(1-alpha_i) se0 | R = 1) = alpha_i (normal approximation of the count ratio)'},
         'power': {'required': power, 'at_mde': _n(x['power_at_mde']), 'mde_ratio': _n(x['mde_ratio']),
                   'formula': 'Phi((c_R - rho_m) / se1), se1^2 = D rho_m / (lambda_lo X\') + D rho_m^2 / (lambda_lo T_B)'},
         'sufficiency': 'X = [applied + %g s, removed] holds %d scrapes: >= 2 observed (<= %d missed), a counter span of %g s and >= 1 '
                        'completed delivery (R1)' % (x['effect_offset_s'], x['effect_samples'], x['effect_tolerated_missed'],
                                                      x['effect_counter_span_s']),
         'infeasible': 'refused before the run when M0, S1, M2, M3, P1 or S2 fails on the pre-injection measurement',
         'inconclusive': 'after the run: more than %d effect scrapes missed, a gap > %g s in X, no completed delivery in X, a consumer '
                         'restart in X, or any R0-R5 rule MISSING' % (x['effect_tolerated_missed'], x['max_gap_s'])},
        {'id': 'F08-M-RECOVERY-DEPTH', 'metric': 'slot_queue_depth_growth', 'direction': 'decrease',
         'criterion': 'depth <= %d at %d consecutive scrapes from removal + %g s'
                      % (x['recovery_band_messages'], x['recovery_judged_samples'], x['drain_s']),
         'H0': 'recovered: after the fluid drain the depth is the healthy stationary process again (tail ratio %.4f, %s: the largest of '
               'the mean fit, the variance fit and the dispersion-aware heavy-traffic tail)' % (x['tail_ratio'], x['tail_ratio_binding']),
         'H1': 'not recovered: a residual backlog of >= %.1f messages persists (consumer service <= arrivals)' % x['stuck_residual_detected_messages'],
         'meaning': 'quiescence: the queue is back within its healthy band (rejecting H0 = NOT RECOVERED)',
         'type_i': {'alpha_i': _n(x['alpha_i']), 'bound': _n(x['false_not_recovered_bound']),
                    'formula': 'P(max_R > band) <= n_R q^band (union bound, any autocorrelation)'},
         'power': {'required': power, 'detected_residual_messages': _n(x['stuck_residual_detected_messages']),
                   'formula': 'band + 1 + z_power sqrt(D lambda_hi dt)'},
         'sufficiency': '%d judged scrapes, at most %d of them missed at alpha_i' % (x['recovery_judged_samples'], x['recovery_judged_samples'] - 2),
         'infeasible': 'refused before the run when N1 (the null model is refuted by the healthy segment) or C3 fails',
         'inconclusive': 'after the run: the judged window is not observed by the recovery timeout, an RQ-3 depth step, or more than one '
                         'consumer container restart after removal'}]}


def _requeue(x):
    """At-least-once redelivery in the recovery evidence (the numbers are the derived ones)."""
    U = x['requeue_allowance_messages']
    return [
        {'id': 'RQ-1 DRAIN-BACKLOG', 'rule': 'the drain backlog includes the U = %g unacknowledged deliveries (r pods x prefetch c) that a '
         'closed channel redelivers: T_D = %g s' % (U, x['drain_s'])},
        {'id': 'RQ-2 DELIVERY-ACCOUNTING', 'rule': 'over [applied, removed + T_D]: completed deliveries - (arrivals + depth(start) - '
         'depth(end)) <= U x (1 + consumer container restarts after removal) + %d (z_(1-alpha_i) sqrt(D lambda_hi W)). More is a '
         'redelivery loop, not the fault: INVALID' % (x['delivery_accounting_excess_max'] - U)},
        {'id': 'RQ-3 DEPTH-STEP', 'rule': 'after removal, a depth rise between consecutive scrapes > %d (ceil(lambda_hi gap) + ceil(D) + U, '
         'the liveworld noise-floor form) is not arrivals plus one requeue: INCONCLUSIVE' % x['depth_step_max_messages']},
        {'id': 'RQ-4 RESTARTS', 'rule': 'a consumer container restart during [applied, removed] ends the in-process intervention early: '
         'INVALID. After removal one restart is admitted (its U redeliveries count in RQ-2); more is INCONCLUSIVE. A replaced target pod '
         'is INVALID + V2 STOP (observe-only; B-1 review MINOR-2)'},
        {'id': 'RQ-5 REDELIVERED', 'rule': 'increase(queue_redelivered_total) over [applied, removed + T_D] <= U = %g x (consumer restarts '
         'after removal). RabbitMQ redelivers only on a closed channel (no hot requeue, rabbitmq.go), so a redelivery without a restart '
         'is a channel close the intervention did not cause: INVALID' % U}]


def _measures(x):
    common_p = {'alpha_i': _n(x['alpha_i']), 'consumer_concurrency': x['consumer_concurrency'], 'delay_ms': x['delay_ms'],
                'arrival_dispersion': _n(x['dispersion']), 'dispersion_tau': _n(x['dispersion_tau'])}
    return [
        {'id': 'F08-M-CONSUME-RATIO', 'role': 'effect', 'metric': GOVERNING, 'direction': 'decrease', 'window': 'effect',
         'definition': 'R = increase(queue_consume_duration_seconds_count) / span over the effect window [applied + %g s, removed] divided '
                       'by the same over the baseline window (%g s); effect when R <= criterion_ratio (H0 R = 1, one-sided at alpha_i)'
                       % (x['effect_offset_s'], x['baseline_window_s']),
         'params': dict(common_p, criterion_ratio=_n(x['criterion_ratio']), mde_ratio=_n(x['mde_ratio']),
                        nominal_ratio=_n(x['nominal_ratio']), power_at_mde=_n(x['power_at_mde']),
                        effect_offset_s=_n(x['effect_offset_s']), effect_window_s=_n(x['effect_window_s']),
                        r1_handler_delta_min_s=_n(x['r1_handler_delta_min_s']), r1_se_s=_n(x['r1_se_s']), r1_alpha=_n(x['r1_alpha']),
                        delay_resolution_s=DELAY_RES_S,
                        r2_capacity_slack=_n(x['r2_capacity_slack']),
                        baseline_window_s=_n(x['baseline_window_s']), prefetch=x['consumer_concurrency'])},
        {'id': 'F08-M-RECOVERY-DEPTH', 'role': 'recovery', 'metric': 'slot_queue_depth_growth', 'direction': 'decrease', 'window': 'recovery',
         'definition': 'queue_depth (ready + unacked) at %d consecutive scrapes from removal + %g s stays <= band_messages (absolute '
                       'depth; equivalently growth over the healthy baseline max <= band - baseline max); NOT RECOVERED otherwise'
                       % (x['recovery_judged_samples'], x['drain_s']),
         'params': dict(common_p, band_messages=x['recovery_band_messages'], judged_samples=x['recovery_judged_samples'],
                        drain_s=_n(x['drain_s']), tail_ratio=_n(x['tail_ratio']), tail_ratio_mean=_n(x['tail_ratio_mean']),
                        tail_ratio_var=_n(x['tail_ratio_var']), tail_ratio_diffusion=_n(x['tail_ratio_diffusion']),
                        stuck_residual_messages=_n(x['stuck_residual_detected_messages']))}]


class F08Adapter(FamilyAdapter):
    code, family, actuator, binding = 'F08', 'RABBIT_CONSUMER_SLOWDOWN', 'F-RABBIT-CONSUMER-SLOWDOWN', 'C13'
    template = _lr('lr-d4-p04', 'episodes', 'P000002')
    template_sums_sha256 = 'cb4b45b3e983b626d366cc5c78b8b8e07e3006e071e1e92237b077530a97fd3a'
    authority = os.path.join(APPROVED, 'factory', 'FACTORY-PV1-PROD-S03-C13', 'authority', 'lr-d4-p04.RABBIT_CONSUMER_SLOWDOWN.LOW.json')
    authority_sha256 = '3c574b8d8c95fa205d7e2aaca0ce25eb2a92c1f29778724fdca9b5289b9c8279'
    driver_key, target_kind, seed_grant = 'driver_v5', 'rabbitmq', 'v2-fo-f08-1'
    provider_opt_in = {'actuator': 'F-RABBIT-CONSUMER-SLOWDOWN', 'qualify_operator': 'p-operator'}
    remediation = {'action': 'restart_workload', 'execute': False, 'reason': OBSERVE_ONLY_REASON}  # catalogue v2: observe-only
    catalogue, restart_workload = 'v2', True
    queue_admission = {'rules': 'R0-R5'}
    holds = ({'id': 'F08-C1-CATALOGUE-V2-ADOPTION', 'kind': 'operator_hold', 'record': ADOPTION_GO,
              'ref': 'B-1 review C-1 (%s %s): no F07/F08 live run until catalogue v2 is adopted into the contract by the operator-approved '
                     'V2-SC-1 r4 A3 GO' % (os.path.basename(B1_REVIEW[0]), B1_REVIEW[1][:8])},)

    # ------------------------------------------------------------------ the family-local derivation record
    def design(self, world_profile, measurement=None, overrides=None, *, policy=None):
        _check_types(world_profile, measurement, overrides, policy)
        bad = _input_refusal(world_profile, measurement)
        if bad is not None:
            sur, refusal = bad
            wp = sur or world_profile
            return common.stamp({'schema': DESIGN_SCHEMA, 'family': self.code, 'actuator': self.actuator, 'status': 'REFUSED',
                                 'input_refusal': True, 'surrogate_profile': sur,
                                 'world': {'world_id': wp['world']['world_id'], 'world_profile_sha256': wp.get('content_sha256'),
                                           'measurement_sha256': (measurement or {}).get('content_sha256'),
                                           'overrides_sha256': common.sha256_obj(overrides) if overrides else None},
                                 'policy': None, 'governing_measure': GOVERNING, 'candidates': [], 'refusal': refusal,
                                 'v1_reference': V1_REFERENCE})
        v = _view(world_profile, measurement)
        P, pref = _policy(policy)
        cands = []
        for q in sorted(v['queues'], key=lambda q: (q['name'], q['consumer'])):
            c = _candidate(v, q, P)
            row = {'queue': q['name'], 'technology': q['technology'], 'consumer': q['consumer'], 'producer': q['producer'],
                   'checks': c.checks, 'inputs': c.inputs, 'refusal': c.refusal, 'eligible': c.refusal is None,
                   'derived': _nums(c.derived) if c.derived else None}
            if c.derived:
                x = c.derived
                row.update(_checks(x, P), requeue=_requeue(x), measures=_measures(x),
                           r0_r5={'G': None, 'effect_measure': 'F08-M-CONSUME-RATIO <= %.6f' % x['criterion_ratio'],
                                  'ceiling': x['recovery_band_messages'], 'D_s': x['drain_s'], 'max_gap_s': x['max_gap_s'],
                                  'effect_window': {'from': 'applied', 'start_offset_seconds': x['effect_offset_s'], 'to': 'cleared'},
                                  'R1': {'rule': 'handler(X) - handler(B) >= r1_handler_delta_min_s', 'r1_handler_delta_min_s': _n(x['r1_handler_delta_min_s']),
                                         'alpha': x['r1_alpha'], 'delay_resolution_s': DELAY_RES_S,
                                         'formula': 'd - z_(1-alpha) sigma sqrt(1 / N_X + 1 / N_B) - res'},
                                  'R2': {'rule': 'consumed(X) <= r2_capacity_slack x c / handler(X)', 'r2_capacity_slack': _n(x['r2_capacity_slack']),
                                         'alpha': x['r1_alpha'], 'formula': "1 + z_(1-alpha) sqrt(D / (mu_f,lo X')) + (h_hi + d) / X'"},
                                  'tool': 'ops/factory/admission/lr_queue_effect_evidence.py 50958d7a fixes R1 0.9 / R2 1.1 (V1-origin; '
                                          'D-CONST-1: replaced by the derived R1 / R2 above, which F reads from the contract)',
                                  'note': 'G (depth effect) is not judged (lead ruling: the governing effect is the consume-rate ratio, '
                                          'and queue admission accepts the declared queue effect check); ceiling / D / gap are the '
                                          'world-derived recovery values the R0-R5 evidence reads'})
            cands.append(row)
        rabbit = [r for r in cands if r['technology'] in TECH_TAGS]
        ok = [r for r in cands if r['eligible']]
        if ok and pref is not None:
            status, refusal = 'REFUSED', dict(pref, numbers=dict(pref['numbers'], eligible_before_policy=len(ok)))
            for r in ok:
                r['eligible'] = False
            ok = []
        elif ok:
            status, refusal = 'DERIVED', None
        elif not rabbit:
            status = 'REFUSED'
            refusal = {'class': 'TOPOLOGY', 'reason': 'no RabbitMQ queue slot: F08 needs a rabbitmq queue consumed by a deployment whose '
                       'producer is on the request path', 'numbers': {'queue_slots': len(cands), 'rabbitmq_queue_slots': 0}}
        else:
            status, refusal = 'REFUSED', dict(rabbit[0]['refusal'])
            refusal['numbers'] = dict(refusal['numbers'], rabbitmq_queue_slots=len(rabbit), eligible=0)
        rec = {'schema': DESIGN_SCHEMA, 'family': self.code, 'actuator': self.actuator, 'status': status,
               'world': {'world_id': v['world_id'], 'world_profile_sha256': world_profile.get('content_sha256'),
                         'measurement_sha256': (measurement or {}).get('content_sha256'),
                         'overrides_sha256': common.sha256_obj(overrides) if overrides else None},
               'executor_floors': {'max_window_s': MAX_WINDOW_S, 'source': _FLOORS['source'].get('max_window_s'),
                                   'provenance': _FLOORS['provenance']},
               'policy': ({k: P[k] for k in ('policy_id', 'status', 'sha256', 'alpha_fw', 'alpha', 'power', 'ci', 'kind', 'v')}
                          if P else ({'sha256': common.sha256_obj(policy), 'refused': True} if policy is not None else None)),
               'governing_measure': GOVERNING,
               'mechanism': derive.MECHANISMS['F08']['mechanism'] + ' on ONE target pod (fault/live/control.go)',
               'candidates': cands, 'refusal': refusal, 'v1_reference': V1_REFERENCE}
        return common.stamp(rec)

    # ------------------------------------------------------------------ I2
    def requirements(self, world_profile, measurement=None, overrides=None, *, policy=None):
        """I2 fault-requirements (fault-requirements.v1 rev 1.2, through self.i2_record). A REFUSED record carries the quantified reason."""
        from v2.families import FAMILIES
        des = self.design(world_profile, measurement, overrides, policy=policy)
        if des.get('input_refusal'):   # a degraded data input: a quantified refusal, never an exception (review MINOR-14)
            r = des['refusal']
            return self.i2_refusal(des['surrogate_profile'] or world_profile, r['class'], r['reason'], r['numbers'],
                                   notes=['f08-design %s sha256 %s (status REFUSED: degraded input)' % (DESIGN_SCHEMA, des['content_sha256'])])
        ok = [c for c in des['candidates'] if c['eligible']]
        sel = ok[0] if ok else None
        params, extra = {}, {}
        notes = ['f08-design %s sha256 %s (status %s)' % (DESIGN_SCHEMA, des['content_sha256'], des['status']),
                 'governing effect measure %s (decrease; lead ruling); slot_queue_depth_growth is a mechanism signal, not judged as an '
                 'effect (it would join the Holm family on the M-7 unvalidated geometric null)' % GOVERNING]
        if sel:
            params.update(sel['inputs'])
            if sel['derived']:
                x, src = sel['derived'], 'families/f08.py design %s' % des['content_sha256'][:16]
                at = _latest(world_profile['produced_at'], (measurement or {}).get('measured_at'), (policy or {}).get('declared_at'))
                for k, unit in (('delay_ms', 'ms'), ('effect_offset_s', 's'), ('effect_window_s', 's'), ('criterion_ratio', 'ratio'),
                                ('mde_ratio', 'ratio'), ('recovery_band_messages', 'messages'), ('recovery_judged_samples', None),
                                ('drain_s', 's'), ('recovery_observation_s', 's'), ('requeue_allowance_messages', 'messages'),
                                ('max_gap_s', 's'), ('r1_handler_delta_min_s', 's'), ('r2_capacity_slack', None)):
                    params[k] = pnum(x[k], 'DECLARED', '%s (derived from the MEASURED inputs and policy %s)' % (src, des['policy']['policy_id']),
                                     at, unit)
                extra['measures'] = sel['measures']
                U = x['requeue_allowance_messages']
                extra['safety_screens'] = [
                    {'id': 'F08-S-DELAY-BOUND', 'class': 'SAFETY_CEILING', 'enforced_at': 'PLANNING',
                     'description': 'delay_ms %d inside the actuator bounds [%d, %d] ms' % ((x['delay_ms'],) + DELAY_MS_BOUNDS),
                     'ref': 'arena/internal/intervention/registry.go ConsumerSlowdown delay_ms'},
                    {'id': 'F08-S-SINGLE-CONSUMER', 'class': 'ADMISSION', 'enforced_at': 'ADMISSION',
                     'description': 'exactly one consumer pod / broker consumer on the target queue (target identity; the RabbitMQ depth '
                                    'sampler skips samples otherwise)', 'ref': 'arena/internal/queue/rabbitmq.go canonical backlog'},
                    {'id': 'F08-S-REDELIVERY', 'class': 'QUIESCENCE', 'enforced_at': 'RUNTIME', 'metric': 'queue_redelivered_total',
                     'limit': {'op': '<=', 'value': U},
                     'description': 'RQ-5: redeliveries over [applied, removed + T_D] <= U = r c (one admitted restart after removal); '
                                    'needs the gen-b queue_redelivered_total counter in the release',
                     'ref': 'gen-b arena/internal/queue/rabbitmq.go recordQueueRedelivered (delivery.Redelivered)'},
                    {'id': 'F08-S-C1-ADOPTION', 'class': 'AUTHORIZATION', 'enforced_at': 'LIVE_GATE',
                     'description': 'hold F08-C1-CATALOGUE-V2-ADOPTION lifted by the operator GO at authorization'}]
                bounds = {'recovery_timeout_s': {'lo': _n(x['recovery_observation_s']), 'unit': 's', 'class': 'CAPACITY',
                                                 'detail': 'drain %g s + %d judged scrapes + the largest gap' % (x['drain_s'], x['recovery_judged_samples'])},
                          'baseline_s': {'lo': _n(x['baseline_window_s']), 'unit': 's', 'class': 'STATISTICAL_POWER',
                                         'detail': 'the consume-rate baseline window the power was computed at'}}
                if x['fault_duration_min_s'] is not None:
                    bounds['fault_s'] = {'lo': _n(x['fault_duration_min_s']), 'unit': 's', 'class': 'STATISTICAL_POWER',
                                         'detail': 'the shortest fault at which delay %d ms keeps power %g at the minimum effect'
                                                   % (x['delay_ms'], des['policy']['power'])}
                extra['contract_bounds'] = bounds
        refusal = des['refusal']   # a POLICY refusal is the I2 1.4 POLICY class
        fam = FAMILIES['F08']
        cat = CATALOGUES[self.catalogue]
        rem = {'class': fam['remediation'], 'action': self.remediation['action'], 'execute': False, 'reason': OBSERVE_ONLY_REASON,
               'catalogue_entry': '%s %s: %s -> restart_workload observe_only (checker %s %s)'
                                  % (cat['version'], cat['digest'][:8], self.actuator, cat['checker'][1], cat['checker'][2][:8])}
        fields = dict(
            refusal=refusal, status='REFUSED' if des['status'] == 'REFUSED' else 'REQUIREMENTS',
            requires={k: fam['requires'][k] for k in ('workload_kinds', 'rbac', 'technology', 'runtime_control') if k in fam['requires']},
            target_eligibility={
                'rule': 'the consumer (a deployment with ONE pod and a declared consumer_concurrency) of a rabbitmq queue slot whose '
                        'producer is on the request path (sync_http edges from a front door), with healthy utilisation < 1 and a '
                        'derivable, powered and drainable slowdown',
                'eligible': [{'service': c['consumer'], 'slot': c['queue'], 'kind': 'rabbitmq'} for c in ok],
                'excluded': [{'service': c['consumer'], 'reason': (c['refusal'] or refusal)['reason']}
                             for c in des['candidates'] if not c['eligible']]},
            signals=[{'metric': GOVERNING, 'role': 'effect', 'direction': 'decrease', 'series': 'queue',
                      'notes': 'governing effect (lead ruling); R2 THROTTLED'},
                     {'metric': 'slot_queue_handler_mean_s', 'role': 'mechanism', 'direction': 'increase', 'series': 'queue',
                      'notes': 'R1 HANDLER_DELAY: queue_consume_duration_seconds sum / count'},
                     {'metric': 'slot_queue_depth_growth', 'role': 'mechanism', 'direction': 'increase', 'series': 'queue',
                      'notes': 'not judged as an effect'},
                     {'metric': 'slot_queue_growth_rate', 'role': 'mechanism', 'direction': 'increase', 'series': 'queue'},
                     {'metric': 'slot_queue_depth_growth', 'role': 'recovery', 'direction': 'decrease', 'series': 'queue'},
                     {'metric': 'slot_queue_depth_growth', 'role': 'quiescence', 'direction': 'decrease', 'series': 'queue',
                      'notes': 'pre-injection and post-recovery: depth within the healthy band'}],
            observable_signals=list(SIGNALS_NEEDED),
            mechanism={'description': derive.MECHANISMS['F08']['mechanism'] + ' on ONE consumer pod (arena-node CONSUMER_SLOWDOWN)',
                       'moves': dict(MOVES), 'params': params},
            remediation=rem, notes=notes, **extra)
        return self.i2_record(world_profile, **fields)
