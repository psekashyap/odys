"""Prospective acceptance-parameter derivation (odys.factory.v2.acceptance-derivation.v1), offline, stdlib only, DRAFT only.

derive(inputs) derives ONE V2 experiment's scientific acceptance parameters from the measured PRE-INJECTION world and the fault
mechanism, replacing the universal V1 small-world constants. It injects nothing, adopts nothing and changes no bound record: the
record is DRAFT (or REPLAY for a V1 retrospective), effective=false.

Inputs (every one carries an evidence id and/or a time; see `check_prospective`):
  evidence   pre-injection segments (phase discovery | profiling | healthy_episode | baseline | pre_injection), each with per-window
             (base step = export step) request / error counts of the target, the namespace and the family's slot, latency histogram
             bucket increases, queue depth / consume / handler-time series and the real scrape gaps;
  mechanism  which signal the fault moves and in which direction (MECHANISMS, per family) plus the planned fault's declared parameters;
  science    DECLARED alpha, power, the minimum effect of scientific interest (MDE, cited: e.g. the V1 smallest accepted effect,
             V1_REFERENCE) and the precision targets;
  q01        the bound Q01 class-B tolerance record (pinned path + sha256, V2-SC-1 r3 section 1).

Derived quantities (value, method, provenance-labelled inputs, uncertainty = the derivation re-run at the 95 % CI ends of its
measured inputs):
  1 baseline band step, number of windows and baseline length  per-window dispersion D, integrated autocorrelation time tau
                                                            (initial positive sequence) -> W = ceil(tau (1 + (z/eps_sd)^2 / 2))
  2 minimum samples per window      p95: max(order-statistic CI existence ceil(ln(a/2)/ln q), q(1-q)(z/(f eps))^2);
                                    ratio: Wilson half-width <= eps; rate: Poisson (z/eps_rel)^2
  3 effect window and its ops       delta statistic vs criterion c: false pass <= alpha (no effect) AND pass >= power at the MDE
  4 recovery window, drain          stationarity n at the bound tolerances; queue backlog (lambda - mu_fault) T_fault drained at
                                    mu_healthy - lambda (fluid model on the measured consumer rate and handler time)
  5 observation cadence             >= 2 x the measured scrape interval
  6 stress / target utilisation     (1 - alpha) quantile of the per-window namespace rate over its mean; headroom to the adopted
                                    guard ceiling at the planning margin

Every class-B item is compared with the bound Q01 tolerance and labelled SAME (the bound lies inside the derived uncertainty
interval), STRICTER (an additive check, admissible under V2-SC-1 r3 section 0 / C-A4-2) or LOOSER/DIFFERENT (needs a V2-SC-1 r4
class-B revision, independent review and operator approval; NEVER applied: the bound value stays in force). Class-P items are
compared with the V1 planning references (re-derivable under r3 section 0 from recorded evidence, never to rescue a rejected
observation). Nothing here weakens a safety (class S / A) value: the guard ceiling and the planning margin are inputs only.

CLI (read-only, bounded reads of sealed V1 public stage evidence; writes only into --out-dir):
  nice python3 -I -B ops/factory/v2/derive.py derive-from-v1-evidence [--roots DIR] --out-dir ops/factory/v2/derive_out
  nice python3 -I -B ops/factory/v2/derive.py derive --inputs IN.json --out OUT.json
"""
import argparse
import glob
import hashlib
import json
import math
import os
import statistics
import sys

if __package__ in (None, ''):
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from v2 import common, compound, measurement  # noqa: E402
else:
    from . import common, compound, measurement

SCHEMA = common.schema('acceptance-derivation')
PROVENANCES = ('MEASURED', 'V1_REFERENCE', 'ESTIMATE', 'DECLARED')
PRE_INJECTION_PHASES = ('discovery', 'profiling', 'healthy_episode', 'baseline', 'pre_injection')
MODES = ('PROSPECTIVE', 'RETROSPECTIVE_V1_REPLAY')
SAME, STRICTER, LOOSER = 'SAME', 'STRICTER', 'LOOSER/DIFFERENT'
NOT_DERIVED, INFEASIBLE = 'NOT_DERIVED', 'INFEASIBLE'

H = os.path.expanduser('~')
LR = os.path.join(H, 'day9-ops', 'nine-family-v1', 'LOCAL-RESEARCH-V1')
V1_ROOTS = os.path.join(H, 'day9-live-roots', 'LOCAL-RESEARCH-V1')
Q01_RECORDS = {
    'C12-Q01-v2': {'path': os.path.join(LR, 'approved', 'C12', 'Q01-V2-TOLERANCES.json'), 'contract': 'arena.d9.q01.v2',
                   'sha256': 'ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b'},
    'C13-Q01-v3': {'path': os.path.join(LR, 'approved', 'C13', 'Q01-V3-TOLERANCES.json'), 'contract': 'arena.d9.q01.v3',
                   'sha256': '14e9fc63b7a14891351ab4a1120a393513da08c14e48f4491bd2986dd6de77a5'},
}
_R3 = 'V2-SC-1 r3 section 1'
_ASSUMED = 'ASSUMED: V2-SC-1 r3 section 1 names no record for this family; its V1 release binding is used'
FAMILY_Q01 = {'F05': ('C12-Q01-v2', _R3), 'F06': ('C12-Q01-v2', _R3), 'F09': ('C12-Q01-v2', _R3),
              'F07': ('C13-Q01-v3', _R3), 'F08': ('C13-Q01-v3', _R3),
              'F01': ('C13-Q01-v3', _ASSUMED), 'F02': ('C12-Q01-v2', _ASSUMED), 'F03': ('C13-Q01-v3', _ASSUMED),
              'F04': ('C12-Q01-v2', _ASSUMED)}

# The fault mechanism: which Q01 signal the family moves and in which direction, the series its statistic is computed on, and the
# mechanism parameters that matter for the derivation (the added latency of an in-flight request, the consumer's fault service rate).
MECHANISMS = {
    'F01': {'actuator': 'F-POD-CRASH', 'moves': {'target_pod_replaced': 'increase'}, 'series': 'target',
            'mechanism': 'target pod deleted; the controller replaces it (event criterion, not a sampled statistic)'},
    'F02': {'actuator': 'F-SERVICE-LATENCY', 'moves': {'target_http_p95_delta_s': 'increase'}, 'series': 'target',
            'added_latency_param': 'latency_ms', 'mechanism': 'every target request delayed by latency_ms'},
    'F03': {'actuator': 'F-ERROR-RATE', 'moves': {'target_non2xx_ratio_delta': 'increase'}, 'series': 'target',
            'mechanism': 'a fraction error_ppm of target requests answered non-2xx'},
    # F04: the bounded-wait measures of families/f04.py (E1-E3 / R1-R3; the adapter's I2 signals are the source of truth): 55P03
    # refusals, lock-wait observations and the namespace consequence. Under a bounded wait the slot op-rate ratio is >= 1 (ops are
    # counted whatever their outcome, retries add ops): it is descriptive only.
    'F04': {'actuator': 'F-PG-LOCK-CONTENTION',
            'moves': {'slot_lock_timeout_rate': 'increase', 'slot_lock_wait_fraction': 'increase', 'ns_non2xx_ratio_delta': 'increase'},
            'series': 'slot', 'mechanism': 'a held row lock on the target postgres datastore: every contention-row update waits '
                                           'lock_timeout_ms and is refused (55P03); the refusal answers 500 up the request path'},
    'F05': {'actuator': 'F-REDIS-LATENCY', 'moves': {'slot_datastore_p95_delta_s': 'increase'}, 'series': 'slot',
            'added_latency_param': 'latency_ms', 'mechanism': 'every redis slot operation delayed by latency_ms'},
    'F06': {'actuator': 'F-BAD-DEPLOY', 'moves': {'target_non2xx_ratio_delta': 'increase'}, 'series': 'target',
            'mechanism': 'target rolled to a bad image variant that answers non-2xx'},
    'F07': {'actuator': 'F-KAFKA-CONSUMER-SLOWDOWN', 'moves': {'slot_queue_depth_growth': 'increase'}, 'series': 'queue',
            'consumer': 'pause', 'mechanism': 'franz-go fetch pause on the target consumer: fault service rate 0'},
    # F08 (lead ruling): the governing effect is the consumer service rate (mechanism-proximal, independent of the arrival rate); the
    # depth growth is a consequence and is judged only when the adapter declares it in its I2 measures[].
    'F08': {'actuator': 'F-RABBIT-CONSUMER-SLOWDOWN', 'moves': {'slot_queue_consume_rate_ratio': 'decrease'}, 'series': 'queue',
            'consumer': 'delay', 'delay_param': 'delay_ms',
            'mechanism': 'handler-path delay delay_ms per delivery: fault service rate c / (h + delay)'},
    'F09': {'actuator': 'F-MINIO-LATENCY', 'moves': {'slot_datastore_p95_delta_s': 'increase'}, 'series': 'slot',
            'added_latency_param': 'latency_ms', 'mechanism': 'every minio slot operation delayed by latency_ms'},
}


# MECHANISMS_V1: the table of the legacy (V1-record-bound) derivation and of its V1 replay (derive_from_v1_evidence), frozen for the
# record so the replay of the sealed V1 stages is unchanged. MECHANISMS above is the generalized (derived-governs) table.
MECHANISMS_V1 = {
    'F01': {'actuator': 'F-POD-CRASH', 'moves': {'target_pod_replaced': 'increase'}, 'series': 'target',
            'mechanism': 'target pod deleted; the controller replaces it (event criterion, not a sampled statistic)'},
    'F02': {'actuator': 'F-SERVICE-LATENCY', 'moves': {'target_http_p95_delta_s': 'increase'}, 'series': 'target',
            'added_latency_param': 'latency_ms', 'mechanism': 'every target request delayed by latency_ms'},
    'F03': {'actuator': 'F-ERROR-RATE', 'moves': {'target_non2xx_ratio_delta': 'increase'}, 'series': 'target',
            'mechanism': 'a fraction error_ppm of target requests answered non-2xx'},
    'F04': {'actuator': 'F-PG-LOCK-CONTENTION', 'moves': {'slot_op_rate_ratio': 'decrease', 'ns_non2xx_ratio_delta': 'increase'},
            'series': 'slot', 'mechanism': 'row locks held on the target postgres slot: slot op rate falls, callers time out'},
    'F05': {'actuator': 'F-REDIS-LATENCY', 'moves': {'slot_datastore_p95_delta_s': 'increase'}, 'series': 'slot',
            'added_latency_param': 'latency_ms', 'mechanism': 'every redis slot operation delayed by latency_ms'},
    'F06': {'actuator': 'F-BAD-DEPLOY', 'moves': {'target_non2xx_ratio_delta': 'increase'}, 'series': 'target',
            'mechanism': 'target rolled to a bad image variant that answers non-2xx'},
    'F07': {'actuator': 'F-KAFKA-CONSUMER-SLOWDOWN', 'moves': {'slot_queue_depth_growth': 'increase'}, 'series': 'queue',
            'consumer': 'pause', 'mechanism': 'franz-go fetch pause on the target consumer: fault service rate 0'},
    'F08': {'actuator': 'F-RABBIT-CONSUMER-SLOWDOWN', 'moves': {'slot_queue_depth_growth': 'increase'}, 'series': 'queue',
            'consumer': 'delay', 'delay_param': 'delay_ms',
            'mechanism': 'handler-path delay delay_ms per delivery: fault service rate c / (h + delay)'},
    'F09': {'actuator': 'F-MINIO-LATENCY', 'moves': {'slot_datastore_p95_delta_s': 'increase'}, 'series': 'slot',
            'added_latency_param': 'latency_ms', 'mechanism': 'every minio slot operation delayed by latency_ms'},
}
# Q01 metric -> (statistic, series the statistic is computed on)
METRIC_KIND = {'target_non2xx_ratio_delta': ('ratio', 'target'), 'ns_non2xx_ratio_delta': ('ratio', 'namespace'),
               'target_http_p95_delta_s': ('quantile', 'target'), 'slot_datastore_p95_delta_s': ('quantile', 'slot'),
               'slot_op_rate_ratio': ('rate_ratio', 'slot'), 'slot_queue_depth_growth': ('gauge_growth', 'queue'),
               'target_pod_replaced': ('event', 'target'),
               # F04 bounded-wait measures (I10; not in the Q01 closed set: compiled by acceptance.py, judged by the V2 evaluator)
               'slot_lock_wait_fraction': ('slot_fraction', 'slot'), 'slot_lock_timeout_rate': ('slot_fraction', 'slot'),
               # F08 governing measure (I10 rate_ratio on the consumed counts; not in the Q01 closed set)
               'slot_queue_consume_rate_ratio': ('rate_ratio', 'queue')}
Q95 = 0.95

# V1 planning references (class P) the derivation re-derives (contract_builder.DEFAULT_POLICY, compound.DEFAULTS, the V1 phase policy).
V1_P = {'band.step_s': (15.0, 'compound.py DEFAULTS step_s / contract_builder band.step_s'),
        'band.min_windows': (5, 'contract_builder band.min_windows / measurement.baseline_band (>= 5 windows)'),
        'min_requests': (30, 'contract_builder DEFAULT_POLICY min_requests / compound.py DEFAULTS'),
        'min_p95_ops': (20, 'contract_builder DEFAULT_POLICY min_p95_ops (worldgen LoadEvidenceRule)'),
        'effect_window_ops': (30, 'contract_builder effect_window n = max(min_requests, min_p95_ops)'),
        'cadence_s': (15.0, 'arena.phase-policy.v1 baseline_poll / effect_poll 15 s'),
        'recovery_cadence_s': (10.0, 'arena.phase-policy.v1 recovery_poll 10 s'),
        'stress': (1.25, 'P3-D10 stress (records/p3_d10_rho.json)'),
        'recovery_observation_s': (30.0, 'arena.phase-policy.v1 recovery_consecutive 3 x recovery_poll 10 s')}


class DerivationError(ValueError):
    pass


def num(value, provenance, source, **kw):
    if provenance not in PROVENANCES:
        raise DerivationError('provenance %r not in %s' % (provenance, PROVENANCES))
    r = {'value': value, 'provenance': provenance, 'source': source}
    r.update(kw)
    return r


# ---------------------------------------------------------------- statistics (closed forms; unit-tested)

def z(p):
    return statistics.NormalDist().inv_cdf(p)


def chi2_quantile(p, k):
    """Wilson-Hilferty chi-square quantile (k degrees of freedom)."""
    if k <= 0:
        return math.nan
    a = 2.0 / (9.0 * k)
    return k * max(0.0, 1 - a + z(p) * math.sqrt(a)) ** 3


def ceil_to(x, grid):
    if not math.isfinite(x):
        return x
    return grid * math.ceil(x / grid - 1e-9)


def mean(xs):
    return sum(xs) / len(xs) if xs else math.nan


def var(xs):
    if len(xs) < 2:
        return math.nan
    m = mean(xs)
    return sum((x - m) ** 2 for x in xs) / (len(xs) - 1)


def autocorr_tau(x, max_lag=None):
    """Integrated autocorrelation time tau = 1 + 2 sum rho_k, summed while rho_k > 0 (initial positive sequence), floored at 1.
    Returns (tau, [rho_1..rho_M], M). The effective sample size of n windows is n / tau."""
    n = len(x)
    if n < 3:
        return 1.0, [], 0
    m = mean(x)
    c0 = sum((v - m) ** 2 for v in x) / n
    if c0 <= 0:
        return 1.0, [], 0
    K = max_lag if max_lag is not None else max(1, min(n // 4, 20))
    rho = []
    for k in range(1, K + 1):
        r = sum((x[i] - m) * (x[i + k] - m) for i in range(n - k)) / n / c0
        if r <= 0:
            break
        rho.append(r)
    return max(1.0, 1 + 2 * sum(rho)), rho, len(rho)


def iat_sokal(x, c=5.0):
    """Integrated autocorrelation time by Sokal's automatic windowing: tau(M) = 1 + 2 sum_{k<=M} rho_k with the smallest M >= c tau(M)
    (no fixed lag cap; at most N/2 lags). Returns (tau >= 1, M, N, converged): converged is False when no M <= N/2 satisfies the
    window condition (the series is too short to resolve its correlation)."""
    n = len(x)
    if n < 8:
        return 1.0, 0, n, False
    m = sum(x) / n
    d = [v - m for v in x]
    c0 = sum(v * v for v in d) / n
    if c0 <= 0:
        return 1.0, 0, n, True
    tau = 1.0
    for M in range(1, n // 2 + 1):
        r = sum(d[i] * d[i + M] for i in range(n - M)) / n / c0
        tau += 2 * r
        if M >= c * max(tau, 1.0):
            return max(1.0, tau), M, n, True
    return max(1.0, tau), n // 2, n, False


def dispersion(counts):
    """Index of dispersion D = var / mean of per-window counts (1 for Poisson)."""
    m = mean(counts)
    if not counts or not m > 0 or len(counts) < 2:
        return math.nan
    return var(counts) / m


def mu_for_count(n, D, power):
    """Smallest mean count mu with mu - z_power sqrt(D mu) >= n (normal approximation of an over/under-dispersed count)."""
    if not math.isfinite(n):
        return math.inf
    zb = z(power)
    D = max(D, 1e-12)
    s = (zb * math.sqrt(D) + math.sqrt(zb * zb * D + 4 * max(n, 0.0))) / 2
    return s * s


def lower_count(mu, D, power):
    """The count a window of mean mu holds with probability >= power: mu - z sqrt(D mu)."""
    return max(0.0, mu - z(power) * math.sqrt(max(D, 0.0) * mu))


def wilson_halfwidth(p, n, zz):
    return zz * math.sqrt(p * (1 - p) / n + zz * zz / (4 * n * n)) / (1 + zz * zz / n)


def wilson_n(p, eps, zz):
    """Smallest n whose Wilson half-width at proportion p is <= eps (p = 0: n = z^2 / (2 eps) - z^2, closed form)."""
    if eps <= 0:
        return math.inf
    lo, hi = 1, 1
    while wilson_halfwidth(p, hi, zz) > eps:
        hi *= 2
        if hi > 1 << 40:
            return math.inf
    while lo < hi:
        mid = (lo + hi) // 2
        lo, hi = (mid + 1, hi) if wilson_halfwidth(p, mid, zz) > eps else (lo, mid)
    return lo


def order_stat_min_n(q, alpha):
    """Smallest n for which the distribution-free two-sided (1 - alpha) CI of the q-quantile has an upper rank <= n
    (P(X_(n) > x_q) = 1 - q^n >= 1 - alpha/2): n = ceil(ln(alpha/2) / ln q). q = 0.95, alpha = 0.05: 72."""
    return math.ceil(math.log(alpha / 2) / math.log(q) - 1e-12)


def quantile_n(q, f, eps, zz):
    """Samples for the q-quantile CI half-width <= eps at density f: n = q (1 - q) (z / (f eps))^2."""
    if not (f > 0) or not (eps > 0):
        return math.inf
    return math.ceil(q * (1 - q) * (zz / (f * eps)) ** 2 - 1e-9)


def effect_n(c, mde, s0sq, s1sq, phi, za, zb, n_b):
    """Smallest effect-window n for a one-sided delta criterion `delta >= c` (baseline n_b observations):
      false pass  P(delta_hat >= c | 0)   <= alpha:   za sqrt(phi s0^2 (1/n + 1/n_b))     <= c
      power       P(delta_hat >= c | mde) >= power:   zb sqrt(phi (s1^2/n + s0^2/n_b))    <= mde - c
    Returns inf when unpowerable at this n_b (or mde <= c)."""
    if not (mde > c > 0):
        return math.inf
    a = c * c / (za * za * phi * s0sq) - 1.0 / n_b if s0sq > 0 else math.inf
    b = (mde - c) ** 2 / (zb * zb * phi) - s0sq / n_b
    if a <= 0 or b <= 0:
        return math.inf
    return max(1.0 / a if math.isfinite(a) else 0.0, s1sq / b)


def balanced_n(c, mde, s0sq, s1sq, phi, za, zb):
    """n_e = n_b = n: n >= 2 phi s0^2 (za / c)^2 and n >= phi (s0^2 + s1^2) (zb / (mde - c))^2."""
    if not (mde > c > 0):
        return math.inf
    return max(2 * phi * s0sq * (za / c) ** 2, phi * (s0sq + s1sq) * (zb / (mde - c)) ** 2)


def tol_needed(s0sq, phi, zz, n_w, n_b):
    """Smallest stationarity tolerance with false-fail <= alpha: z sqrt(phi s0^2 (1/n_w + 1/n_b))."""
    if not (n_w > 0 and n_b > 0):
        return math.inf
    return zz * math.sqrt(phi * s0sq * (1.0 / n_w + 1.0 / n_b))


def n_for_tol(s0sq, phi, zz, tol, n_b):
    """Smallest window n with z sqrt(phi s0^2 (1/n + 1/n_b)) <= tol."""
    if s0sq <= 0:
        return 0.0
    a = (tol / zz) ** 2 / (phi * s0sq) - 1.0 / n_b
    return 1.0 / a if a > 0 else math.inf


def queue_effect_time(g, lam, D, c, b_q, power):
    """Fluid backlog: depth(T) - b_q >= c with prob >= power when arrivals ~ (lam T, var D lam T) and the net growth is g:
    g T - zb sqrt(D lam T) >= c + b_q  ->  sqrt T = (zb sqrt(D lam) + sqrt(zb^2 D lam + 4 g (c + b_q))) / (2 g)."""
    if not g > 0:
        return math.inf
    zb = z(power)
    k = zb * math.sqrt(max(D, 0.0) * lam)
    s = (k + math.sqrt(k * k + 4 * g * (c + b_q))) / (2 * g)
    return s * s


def quantile_from_buckets(cum, q):
    """q-quantile of a cumulative Prometheus bucket map {le: count} by linear interpolation, with the density of the containing
    bucket. Returns dict(x, f, lo, hi, n, mass, in_inf, max_finite_le_observed)."""
    les = sorted(cum)
    if not les or not math.isinf(les[-1]):
        return None
    tot = cum[les[-1]]
    if tot <= 0:
        return None
    run, prev_le, prev_c = 0.0, 0.0, 0.0
    vals = []
    for le in les:
        run = max(run, cum[le])
        vals.append((le, run))
    top = 0.0
    for (le0, c0), (le1, c1) in zip([(0.0, 0.0)] + vals, vals):
        if c1 > c0 and math.isfinite(le1):
            top = le1
    rank = q * tot
    for le, c in vals:
        if c >= rank:
            if math.isinf(le):
                return {'x': prev_le, 'f': 0.0, 'lo': prev_le, 'hi': math.inf, 'n': tot, 'mass': c - prev_c, 'in_inf': True,
                        'max_finite_le_observed': top}
            w = le - prev_le
            frac = 0.0 if c == prev_c else (rank - prev_c) / (c - prev_c)
            return {'x': prev_le + w * frac, 'f': (c - prev_c) / (tot * w), 'lo': prev_le, 'hi': le, 'n': tot, 'mass': c - prev_c,
                    'in_inf': False, 'max_finite_le_observed': top}
        prev_le, prev_c = le, c
    return None


def poisson_quantile(p, mu):
    """Smallest k with P(N <= k) >= p, N ~ Poisson(mu) (the discrete floor of a rare-event tolerance)."""
    if mu <= 0:
        return 0
    term = math.exp(-mu)
    cdf, k = term, 0
    while cdf < p and k < 100000:
        k += 1
        term *= mu / k
        cdf += term
    return k


def empirical_quantile(xs, p):
    s = sorted(xs)
    if not s:
        return math.nan
    k = (len(s) - 1) * p
    i = int(math.floor(k))
    return s[i] if i + 1 >= len(s) else s[i] + (s[i + 1] - s[i]) * (k - i)


# ---------------------------------------------------------------- prospectivity

def _t(x):
    return compound.ts(x)


def check_prospective(inputs):
    """All refusal reasons (empty = prospective). Every input carries an evidence id and a time; nothing is dated at or after
    freeze_at; baseline evidence is pre-injection only; no evidence of the target episode at/after its onset or from a fault phase;
    the MDE citation carries evidence ids and is dated before the freeze and never cites the target episode; the science requirement
    is declared before the freeze (PROSPECTIVE mode)."""
    why = []
    mode = inputs.get('mode', 'PROSPECTIVE')
    if mode not in MODES:
        why.append('mode %r not in %s' % (mode, MODES))
    try:
        fz = _t(inputs.get('freeze_at'))
    except (TypeError, ValueError):
        fz = None
    if fz is None:
        return why + ['freeze_at is required (RFC 3339 or epoch seconds)']
    te = inputs.get('target_episode') or {}
    tep = te.get('episode_id')
    onset = _t(te.get('onset_at')) if te.get('onset_at') is not None else None
    if onset is not None and fz > onset:
        why.append('freeze_at %s is after the target episode onset %s: a derivation freezes no later than the injection' % (
            inputs['freeze_at'], te['onset_at']))
    ev = inputs.get('evidence') or []
    if not ev:
        why.append('no pre-injection evidence')
    seen = set()
    for i, s in enumerate(ev):
        eid = s.get('evidence_id')
        tag = eid or 'evidence[%d]' % i
        if not eid:
            why.append('%s: no evidence_id' % tag)
        elif eid in seen:
            why.append('%s: duplicate evidence_id' % tag)
        seen.add(eid)
        try:
            a, b = _t(s.get('start')), _t(s.get('end'))
        except (TypeError, ValueError):
            a = b = None
        if a is None or b is None:
            why.append('%s: start and end times are required' % tag)
            continue
        if b <= a:
            why.append('%s: end <= start' % tag)
        if b >= fz or a >= fz:
            why.append('%s: dated %s, at or after freeze_at %s' % (tag, s.get('end'), inputs['freeze_at']))
        ph = s.get('phase')
        if ph not in PRE_INJECTION_PHASES:
            why.append('%s: phase %r is not pre-injection evidence %s' % (tag, ph, PRE_INJECTION_PHASES))
        if not s.get('episode_id'):
            why.append('%s: no episode_id' % tag)
        if tep and s.get('episode_id') == tep:
            if ph not in ('baseline', 'pre_injection'):
                why.append('%s: phase %r of the target episode %s (fault-phase evidence of the same episode is refused)' % (tag, ph, tep))
            if onset is not None and b >= onset:
                why.append('%s: target episode evidence ends at/after its onset' % tag)
        if not s.get('source'):
            why.append('%s: no source' % tag)
    sci = inputs.get('science') or {}
    mde = sci.get('mde') or {}
    for metric, m in sorted(mde.items()):
        tag = 'science.mde.%s' % metric
        if m.get('provenance') not in PROVENANCES:
            why.append('%s: provenance %r' % (tag, m.get('provenance')))
        ids = m.get('evidence_ids')
        if m.get('provenance') in ('MEASURED', 'V1_REFERENCE') and not ids:
            why.append('%s: a cited effect needs evidence_ids' % tag)
        try:
            at = _t(m.get('at'))
        except (TypeError, ValueError):
            at = None
        if at is None:
            why.append('%s: no time (at)' % tag)
        elif at >= fz:
            why.append('%s: dated %s, at or after freeze_at' % (tag, m.get('at')))
        for e in m.get('cited_episodes') or []:
            if tep and e == tep:
                why.append('%s: cites the target episode %s (its fault-phase evidence is refused)' % (tag, tep))
    try:
        da = _t(sci.get('declared_at'))
    except (TypeError, ValueError):
        da = None
    if da is None:
        why.append('science.declared_at is required')
    elif da >= fz and mode == 'PROSPECTIVE':
        why.append('science requirement declared at %s, at or after freeze_at (PROSPECTIVE)' % sci.get('declared_at'))
    for grp in ('mechanism_params', 'capacity'):
        for k, p in sorted((inputs.get(grp) or {}).items()):
            tag = '%s.%s' % (grp, k)
            if not isinstance(p, dict) or p.get('provenance') not in PROVENANCES or not p.get('source'):
                why.append('%s: a provenance-carrying number with a source is required' % tag)
                continue
            if not (p.get('at') or p.get('evidence_id')):
                why.append('%s: no time (at) and no evidence_id' % tag)
            try:
                at = _t(p.get('at')) if p.get('at') else None
            except (TypeError, ValueError):
                at, _ = None, why.append('%s: unparseable time %r' % (tag, p.get('at')))
            if at is not None and at >= fz:
                why.append('%s: dated %s, at or after freeze_at' % (tag, p.get('at')))
    return why


# ---------------------------------------------------------------- measurement of the pre-injection evidence

def _agg(xs, k):
    """Sum consecutive groups of k base windows (drops a trailing partial group)."""
    return [sum(xs[i:i + k]) for i in range(0, len(xs) - k + 1, k)]


def _series(seg, which):
    if which == 'queue':
        return (seg.get('queue') or {}).get('consumed')
    if which == 'slot':
        return (seg.get('slot') or {}).get('ops')
    return (seg.get(which) or {}).get('requests')


def _merge_buckets(segs, which):
    out = {}
    for s in segs:
        for le, c in ((s.get('latency') or {}).get(which) or {}).items():
            k = math.inf if le in ('+Inf', 'Inf', 'inf', math.inf) else float(le)
            out[k] = out.get(k, 0.0) + float(c)
    return out


def measure(inputs, alpha):
    """Measured parameters of the pre-injection evidence, each {value, ci, provenance MEASURED, source, n}."""
    ev = inputs['evidence']
    z2 = z(1 - alpha / 2)
    step = {float(s['step_s']) for s in ev}
    if len(step) != 1:
        raise DerivationError('all evidence segments need one base step (got %s)' % sorted(step))
    d0 = step.pop()
    src = ', '.join(s['evidence_id'] for s in ev)
    out = {'base_step_s': num(d0, 'MEASURED', 'export step of ' + src)}
    gaps = [g for s in ev for g in ((s.get('scrape') or {}).get('gaps_s') or [])]
    if gaps:
        dl = statistics.median(gaps)
        out['scrape_interval_s'] = num(dl, 'MEASURED', 'median real scrape gap over %d gaps (%s)' % (len(gaps), src), n=len(gaps),
                                       ci=[min(gaps), max(gaps)])
        out['scrape_gap_q'] = num(empirical_quantile(gaps, 1 - alpha), 'MEASURED', '(1 - alpha) quantile of the scrape gaps',
                                  n=len(gaps), max=max(gaps))
        out['missed_scrape_rate'] = num(sum(1 for g in gaps if g > 1.5 * dl) / len(gaps), 'MEASURED',
                                        'fraction of gaps > 1.5 x the scrape interval', n=len(gaps))
    else:
        dl = d0
        out['scrape_interval_s'] = num(d0, 'ESTIMATE', 'no real scrape instants: the export step', n=0, ci=[d0, d0])
        out['scrape_gap_q'] = num(d0, 'ESTIMATE', 'no real scrape instants', n=0, max=d0)
        out['missed_scrape_rate'] = num(0.0, 'ESTIMATE', 'no real scrape instants', n=0)
    T = sum(len(_series(s, 'namespace') or []) for s in ev) * d0
    out['duration_s'] = num(T, 'MEASURED', 'pre-injection seconds over ' + src)
    for which in ('target', 'namespace', 'slot', 'queue'):
        per = [(_series(s, which) or []) for s in ev]
        if not any(per):
            continue
        N = sum(sum(x) for x in per)
        nw = sum(len(x) for x in per)
        r = N / (nw * d0) if nw else math.nan
        D = dispersion([c for x in per for c in x])
        out['%s.rate' % which] = num(r, 'MEASURED', '%s ops / s over %s' % (which, src), n=N,
                                     ci=[(max(0.0, math.sqrt(N) - z2 / 2) ** 2) / (nw * d0), ((math.sqrt(N) + z2 / 2) ** 2) / (nw * d0)])
        out['%s.base_counts' % which] = per
        out['%s.dispersion_base' % which] = D
        if which in ('target', 'namespace'):
            E = sum(sum((s.get(which) or {}).get('errors') or []) for s in ev)
            ci = measurement.wilson(int(round(E)), int(round(N))) if N > 0 else None
            # Pearson over-dispersion of the per-window error ratio (1 when no errors)
            p0 = E / N if N > 0 else math.nan
            chi, k = 0.0, 0
            if 0 < p0 < 1:
                for s in ev:
                    for n_i, e_i in zip((s.get(which) or {}).get('requests') or [], (s.get(which) or {}).get('errors') or []):
                        if n_i > 0:
                            chi += (e_i - n_i * p0) ** 2 / (n_i * p0 * (1 - p0))
                            k += 1
            phi = max(1.0, chi / (k - 1)) if k > 1 else 1.0
            out['%s.p0' % which] = num((E + 0.5) / (N + 1) if N > 0 else math.nan, 'MEASURED',
                                       '%s non-2xx ratio over %s: Jeffreys point (k + 1/2)/(n + 1) (non-degenerate at k = 0), Wilson 95 %% CI'
                                       % (which, src), n=N, k=E, ci=ci, raw=p0)
            out['%s.phi' % which] = num(phi, 'MEASURED', 'Pearson over-dispersion of the per-window %s error ratio' % which, n=k)
        lat = _merge_buckets(ev, which)
        if lat:
            qb = quantile_from_buckets(lat, Q95)
            if qb:
                n = qb['n']
                ci = measurement.wilson(int(round(qb['mass'])), int(round(n))) if n > 0 else None
                w = (qb['hi'] - qb['lo']) if math.isfinite(qb['hi']) else math.inf
                f_ci = [ci[0] / w, ci[1] / w] if ci and math.isfinite(w) and w > 0 else [qb['f'], qb['f']]
                out['%s.p95' % which] = num(qb['x'], 'MEASURED', '%s latency p95 from %d histogram observations' % (which, n), n=n,
                                            bucket=[qb['lo'], qb['hi']], in_inf=qb['in_inf'])
                out['%s.p95_density' % which] = num(qb['f'], 'MEASURED', 'bucket mass / (n x width) at the p95 (Wilson CI on the mass)',
                                                    n=n, ci=f_ci, bucket_width_s=w)
                out['%s.latency_max_s' % which] = num(qb['max_finite_le_observed'], 'MEASURED',
                                                      'upper bound of the highest non-empty finite bucket', n=n)
                out['%s.p95_phi' % which] = p95_overdispersion(ev, which, qb, PHI_Q_WINDOW_S)
    q = [s.get('queue') for s in ev if s.get('queue')]
    if q:
        depth = [d for x in q for d in (x.get('depth') or [])]
        cons = sum(sum(x.get('consumed') or []) for x in q)
        hs = sum(sum(x.get('handler_s') or []) for x in q)
        if depth:
            out['queue.depth_max'] = num(max(depth), 'MEASURED', 'max queue depth sample over ' + src, n=len(depth))
            out['queue.depth_samples'] = depth
        if cons > 0:
            h = hs / cons
            out['queue.handler_mean_s'] = num(h, 'MEASURED', 'consume duration sum / count over ' + src, n=cons,
                                              ci=[h * (1 - z2 / math.sqrt(cons)), h * (1 + z2 / math.sqrt(cons))])
    return out


# 20 s: the window of the windowed-p95 over-dispersion phi_q of the PARAMETRIC floor only (legacy derive and the compiler's model
# term). It is not an acceptance value; the governing variance is measured at the judged lengths (acceptance.WinStats, review B-1).
PHI_Q_WINDOW_S = 20.0
PHI_Q_MIN_OBS = 20


def p95_overdispersion(ev, which, qb, window_s):
    """Measured over-dispersion of the windowed p95 against its i.i.d. order-statistic variance q(1-q)/(f^2 n):
    phi_q = mean over healthy non-overlapping windows (>= PHI_Q_MIN_OBS observations) of (p95_w - p95_all)^2 / (q(1-q)/(f^2 n_w)),
    floored at 1. It carries what the i.i.d. formula misses (request mix and time correlation inside a window)."""
    f, x = qb['f'], qb['x']
    zs = []
    for s in ev:
        wins = (s.get('latency_windows') or {}).get(which)
        if not wins:
            continue
        k = max(1, int(round(window_s / float(s['step_s']))))
        for i in range(0, len(wins) - k + 1, k):
            cum = {}
            for w in wins[i:i + k]:
                for le, c in w.items():
                    kk = math.inf if le in ('+Inf', 'Inf') else float(le)
                    cum[kk] = cum.get(kk, 0.0) + c
            qw = quantile_from_buckets(cum, Q95)
            if not qw or qw['in_inf'] or qw['n'] < PHI_Q_MIN_OBS or not f > 0:
                continue
            zs.append((qw['x'] - x) ** 2 / (Q95 * (1 - Q95) / (f * f * qw['n'])))
    if len(zs) < 3:
        return num(1.0, 'ESTIMATE', 'fewer than 3 healthy %g s windows with >= %d observations: i.i.d. assumed' % (window_s, PHI_Q_MIN_OBS),
                   n=len(zs), ci=[1.0, 1.0])
    ph = mean(zs)
    dfe = len(zs)
    return num(max(1.0, ph), 'MEASURED', 'mean squared windowed-p95 deviation / i.i.d. order-statistic variance over %d healthy %g s '
               'windows (floored at 1)' % (len(zs), window_s), n=len(zs),
               ci=[max(1.0, ph * dfe / chi2_quantile(0.975, dfe)), max(1.0, ph * dfe / chi2_quantile(0.025, dfe))])


# ---------------------------------------------------------------- derivation

def _pick(M, k, side, worse):
    """Value of a measured parameter at `side` (0 point, +1 pessimistic, -1 optimistic); worse = 'hi'|'lo' names the end that
    makes the requirement more demanding."""
    m = M[k]
    if side == 0 or not m.get('ci'):
        return m['value']
    lo, hi = m['ci']
    if side > 0:
        return hi if worse == 'hi' else lo
    return lo if worse == 'hi' else hi


def _counts_at(M, which, k):
    return [c for x in M['%s.base_counts' % which] for c in _agg(x, k)]


def _windowed(M, which, kmult, side, alpha):
    """Dispersion D and autocorrelation time tau of the per-window counts at kmult base steps, with the chi-square / Sokal CI."""
    per = M['%s.base_counts' % which]
    groups = [_agg(x, kmult) for x in per]
    flat = [c for g in groups for c in g]
    if len(flat) < 4:
        return None
    D = dispersion(flat)
    if not math.isfinite(D):
        D = 1.0
    taus = [(autocorr_tau(g)[0], len(g)) for g in groups if len(g) >= 3]
    tau = sum(t * n for t, n in taus) / sum(n for _, n in taus) if taus else 1.0
    W = len(flat)
    dfe = max(1.0, W / tau - 1)
    zz = z(1 - alpha / 2)
    D_ci = [D * dfe / chi2_quantile(1 - alpha / 2, dfe), D * dfe / chi2_quantile(alpha / 2, dfe)]
    rho_m = max([len(autocorr_tau(g)[1]) for g in groups if len(g) >= 3] or [0])
    tau_ci = [max(1.0, tau * (1 - zz * math.sqrt(2 * (2 * rho_m + 1) / W))), tau * (1 + zz * math.sqrt(2 * (2 * rho_m + 1) / W))]
    pick = lambda v, ci: v if side == 0 else (ci[1] if side > 0 else ci[0])  # noqa: E731
    return {'D': max(1e-9, pick(D, D_ci)), 'tau': pick(tau, tau_ci), 'windows': W, 'D_point': D, 'tau_point': tau,
            'D_ci': D_ci, 'tau_ci': tau_ci}


def _stat(M, kind, which, side, alpha, mde, c):
    """Per-observation variances (s0^2 no effect, s1^2 at the MDE), dispersion phi, and the statistic's notes."""
    if kind == 'ratio':
        p0 = _pick(M, '%s.p0' % which, side, 'hi')
        p0 = 0.0 if not math.isfinite(p0) else p0
        p_pt = M['%s.p0' % which].get('raw', M['%s.p0' % which]['value'])
        p1 = min(0.999, max(p_pt, 0.0) + mde) if mde is not None else None
        phi = M['%s.phi' % which]['value'] if side <= 0 else M['%s.phi' % which]['value']
        return {'s0sq': max(p0 * (1 - p0), 1e-12), 's1sq': p1 * (1 - p1) if p1 is not None else None, 'phi': phi, 'p0': p0, 'p1': p1}
    if kind == 'quantile':
        f = _pick(M, '%s.p95_density' % which, side, 'lo')
        s = Q95 * (1 - Q95) / (f * f) if f > 0 else math.inf
        phq = _pick(M, '%s.p95_phi' % which, side, 'hi') if '%s.p95_phi' % which in M else 1.0
        return {'s0sq': s, 's1sq': s, 'phi': phq, 'f': f, 'model': 'location shift: the fault density at the p95 equals the healthy one; '
                'phi = measured windowed-p95 over-dispersion'}
    if kind == 'rate_ratio':
        r1 = mde
        D = M['%s.dispersion_base' % which]
        return {'s0sq': 1.0, 's1sq': 1.0 / r1 if r1 else None, 'phi': max(D, 1.0) if math.isfinite(D) else 1.0, 'log_scale': True}
    return {}


def _criteria(tol, actuator):
    fam = (tol.get('families') or {}).get(actuator)
    if not fam:
        raise DerivationError('the bound Q01 record has no families entry for %s' % actuator)
    return fam


def _item(value, unit, cls, method, inputs, rng, field=None, bound=None, direction=None, v1=None, status=None, grid=None, notes=None):
    it = {'value': value, 'unit': unit, 'class': cls, 'method': method, 'inputs': inputs,
          'uncertainty': {'interval': rng, 'method': 'the derivation re-run at the 95 % CI ends of its MEASURED inputs (optimistic, '
                                                     'pessimistic)'}}
    if status:
        it['status'] = status
    if notes:
        it['notes'] = notes
    if field is not None:
        it['compare'] = {'record': 'Q01', 'field': field, 'bound': bound, 'direction': direction}
    if v1 is not None:
        it['compare_v1'] = {'v1_constant': v1[0], 'source': v1[1], 'provenance': 'V1_REFERENCE', 'direction': direction}
    return it


def label(value, rng, bound, direction):
    """SAME (bound inside the derived uncertainty interval, or equal), STRICTER, LOOSER/DIFFERENT.
    direction 'min': the item is a lower bound (a larger derived value is stricter); 'max': an upper bound (smaller is stricter);
    'range': rng is the admissible interval of the bound; 'form': any difference is DIFFERENT."""
    if value is None or bound is None:
        return NOT_DERIVED
    if isinstance(value, float) and not math.isfinite(value):
        return INFEASIBLE
    lo, hi = (min(rng), max(rng)) if rng else (value, value)
    eq = abs(value - bound) <= 1e-9 * max(1.0, abs(bound))
    if direction == 'range':
        return SAME if lo - 1e-12 <= bound <= hi + 1e-12 else LOOSER
    if direction == 'form':
        return SAME if eq else LOOSER
    if eq or (math.isfinite(lo) and math.isfinite(hi) and lo - 1e-12 <= bound <= hi + 1e-12):
        return SAME
    if direction == 'min':
        return STRICTER if value > bound else LOOSER
    if direction == 'max':
        return STRICTER if value < bound else LOOSER
    raise DerivationError('direction %r' % direction)


def _derive_once(inputs, M, side):
    """All items at one side of the measured inputs' CIs. Returns {key: (value, extra)}."""
    sci = inputs['science']
    alpha, power = float(sci['alpha']), float(sci['power'])
    za, zb, z2 = z(1 - alpha), z(power), z(1 - alpha / 2)
    tol = inputs['q01']['tolerances']
    fam = inputs['family']
    mech = MECHANISMS_V1[fam]
    crit = _criteria(tol, mech['actuator'])
    prec = sci.get('precision') or {}
    hw_frac = float(prec.get('halfwidth_frac_of_criterion', 0.5))
    eps_sd = float(prec.get('sd_rel', 0.5))
    dl = M['scrape_interval_s']['value']
    d0 = M['base_step_s']['value']
    grid = max(d0, dl)
    skew = float(tol['timing']['max_clock_skew_seconds'])
    miss = M['missed_scrape_rate']['value']
    # tolerated missed scrapes per judged window: smallest m with P(Bin(8, miss) > m) <= alpha
    m_miss = 0
    while m_miss < 8 and sum(math.comb(8, j) * miss ** j * (1 - miss) ** (8 - j) for j in range(m_miss + 1, 9)) > alpha:
        m_miss += 1
    out = {'_m_miss': m_miss, '_grid': grid}
    # ---- 5 observation cadence
    out['cadence_s'] = ceil_to(2 * _pick(M, 'scrape_interval_s', side, 'hi'), grid)
    # ---- telemetry gap tolerance: the tightest tolerance with false-INCONCLUSIVE <= alpha on healthy telemetry, >= 2 intervals
    gq = M['scrape_gap_q']['value'] if side <= 0 else max(M['scrape_gap_q']['value'], M['scrape_gap_q'].get('max', 0.0))
    out['max_gap_s'] = ceil_to(max(2 * dl, gq), grid)
    ms = mech['series']
    stats = []
    for i, cr in enumerate(crit['effect']):
        kind, which = METRIC_KIND[cr['metric']]
        stats.append((i, cr, kind, which))
    primary = stats[0]
    _, cr0, kind0, which0 = primary
    if '%s.rate' % which0 not in M and kind0 not in ('event',):
        raise DerivationError('no %s series in the evidence for %s' % (which0, cr0['metric']))
    opser = which0 if kind0 != 'event' else 'target'
    r_op = _pick(M, '%s.rate' % opser, side, 'lo')
    # ---- 2 minimum samples per window (precision of the statistic Q01 uses; an event family falls back to its recovery criteria)
    def window_n(cr, kind, which):
        c = abs(cr['value'])
        if '%s.rate' % which not in M:
            return None
        if kind == 'ratio':
            p0 = _pick(M, '%s.p0' % which, side, 'hi')
            eps = hw_frac * c
            n = wilson_n(max(0.0, p0 if math.isfinite(p0) else 0.0), eps, z2) * M['%s.phi' % which]['value']
            return {'n': math.ceil(n - 1e-9), 'eps': eps, 'method': 'Wilson 95 %% half-width <= %.3g at p0' % eps}
        if kind == 'quantile' and '%s.p95_density' % which in M:
            f = _pick(M, '%s.p95_density' % which, side, 'lo')
            eps = hw_frac * c
            n_os = order_stat_min_n(Q95, alpha)
            n_q = quantile_n(Q95, f, eps, z2)
            return {'n': max(n_os, n_q), 'eps': eps, 'n_order_statistic': n_os, 'n_density': n_q,
                    'method': 'max(ceil(ln(alpha/2)/ln 0.95), q(1-q)(z/(f eps))^2), eps = %.3g s' % eps}
        if kind == 'rate_ratio':
            eps = hw_frac * abs(math.log(cr['value']))
            D = M['%s.dispersion_base' % which] if math.isfinite(M['%s.dispersion_base' % which]) else 1.0
            return {'n': math.ceil(max(D, 1.0) * (z2 / eps) ** 2), 'eps': eps,
                    'method': 'Poisson count: relative half-width z sqrt(D/n) <= %.3g (log scale)' % eps}
        return None
    win = {}
    for i, cr, kind, which in stats:
        w = window_n(cr, kind, which)
        if w:
            win[cr['metric']] = w
    if not win and kind0 == 'event':
        for cr in crit.get('recovery') or []:
            kind, which = METRIC_KIND[cr['metric']]
            w = window_n(cr, kind, which)
            if w:
                win[cr['metric']] = dict(w, basis='recovery criterion (the effect criterion is an event)')
    n_win = max([w['n'] for w in win.values()] or [None], key=lambda x: -1 if x is None else x)
    out['window_min_samples'] = n_win
    out['_win'] = win
    # ---- 1 band step, windows, baseline length
    eps_n_w = 1 + 0.5 * (z2 / eps_sd) ** 2
    out['_W_eff'] = eps_n_w
    step_k, wstat = None, None
    if n_win is not None and kind0 != 'gauge_growth':
        kmin = max(1, int(math.ceil(2 * dl / d0 - 1e-9)))
        for k in range(kmin, 241):
            ws = _windowed(M, opser, k, side, alpha)
            if ws is None:
                break
            wstat = ws
            if mu_for_count(n_win, ws['D'], power) <= r_op * k * d0 + 1e-9:
                step_k = k
                break
        if step_k is None and wstat is not None:
            # the evidence is too short to measure the dispersion at the needed step: extrapolate with the last measured D/tau
            for k in range(kmin, 100000):
                if mu_for_count(n_win, wstat['D'], power) <= r_op * k * d0 + 1e-9:
                    step_k = k
                    break
    elif kind0 == 'gauge_growth':
        step_k = max(1, int(math.ceil(2 * dl / d0 - 1e-9)))
        wstat = _windowed(M, opser, step_k, side, alpha)
    band_step = step_k * d0 if step_k else math.inf
    tau = wstat['tau'] if wstat else 1.0
    Dw = wstat['D'] if wstat else 1.0
    W = math.ceil(eps_n_w * tau - 1e-9)
    out['band_step_s'] = band_step
    out['band_windows'] = W
    out['_tau'], out['_D'] = tau, Dw
    out['_wstat'] = wstat
    T_band = W * band_step
    # ---- 3 effect window (per effect criterion; the largest governs)
    mde_all = sci.get('mde') or {}
    eff = {}
    T_b = T_band
    for i, cr, kind, which in stats:
        mde = (mde_all.get(cr['metric']) or {}).get('value')
        c = cr['value']
        r_s = _pick(M, '%s.rate' % which, side, 'lo') if '%s.rate' % which in M else None
        if kind == 'event':
            eff[cr['metric']] = {'status': NOT_DERIVED, 'reason': 'event criterion (target_pod_replaced): no sampled statistic'}
            continue
        if mde is None:
            eff[cr['metric']] = {'status': NOT_DERIVED, 'reason': 'no prospective MDE declared for %s' % cr['metric']}
            continue
        if kind == 'gauge_growth':
            lam = _pick(M, 'queue.rate', side, 'lo')
            h = _pick(M, 'queue.handler_mean_s', side, 'hi')
            conc = float(inputs['mechanism_params'].get('consumer_concurrency', {}).get('value', 1))
            mu_h = conc / h if h > 0 else math.inf
            if mech.get('consumer') == 'pause':
                mu_f = 0.0
            else:
                dly = float(inputs['mechanism_params'][mech['delay_param']]['value']) / 1000.0
                mu_f = conc / (h + dly)
            g = lam - mu_f
            bq = M['queue.depth_max']['value']
            Dq = M['queue.dispersion_base'] if math.isfinite(M['queue.dispersion_base']) else 1.0
            Dq = max(Dq, 1.0) if side > 0 else Dq
            depth = M['queue.depth_samples']
            null_fp = sum(1 for d in depth if d - bq >= c) / max(1, len(depth))
            T_e = queue_effect_time(g, lam, Dq, c, bq, power)
            T_mde = queue_effect_time(g, lam, Dq, mde, bq, power)
            eff[cr['metric']] = {'T': T_e, 'n': lam * T_e if math.isfinite(T_e) else math.inf, 'lam': lam, 'mu_h': mu_h,
                                 'mu_f': mu_f, 'g': g, 'b_q': bq, 'D': Dq, 'T_to_mde': T_mde, 'null_false_pass_empirical': null_fp,
                                 'null_false_pass_bound': 3.0 / max(1, len(depth)) if null_fp == 0 else null_fp,
                                 'crit_range': [max(0.0, max(depth) - bq) if depth else 0.0, g * T_e if math.isfinite(T_e) else math.inf]}
            continue
        st = _stat(M, kind, which, side, alpha, mde, c)
        if kind == 'rate_ratio':
            cc, mm = -math.log(c), -math.log(mde)
        else:
            cc, mm = c, mde
        Dsr = (_windowed(M, which, step_k or 1, side, alpha) or {}).get('D', Dw)
        nb_band = lower_count(r_s * T_band, Dsr, power) if math.isfinite(T_band) else 0.0
        n_bal = balanced_n(cc, mm, st['s0sq'], st['s1sq'], st['phi'], za, zb)
        n_b = max(nb_band, n_bal)
        n_e = effect_n(cc, mm, st['s0sq'], st['s1sq'], st['phi'], za, zb, n_b) if math.isfinite(n_b) else math.inf
        n_e = max(n_e, win.get(cr['metric'], {}).get('n') or 0)
        T_bi = max(T_band, mu_for_count(n_b, Dsr, power) / r_s) if math.isfinite(n_b) else math.inf
        T_e = mu_for_count(n_e, Dsr, power) / r_s if math.isfinite(n_e) else math.inf
        c_lo = za * math.sqrt(st['phi'] * st['s0sq'] * (1 / n_e + 1 / n_b)) if math.isfinite(n_e) else math.inf
        c_hi = mm - zb * math.sqrt(st['phi'] * (st['s1sq'] / n_e + st['s0sq'] / n_b)) if math.isfinite(n_e) else -math.inf
        if kind == 'rate_ratio':
            c_rng = [math.exp(-c_hi), math.exp(-c_lo)]
        else:
            c_rng = [c_lo, c_hi]
        # power and false pass at the bound record's own minimum effect window
        t_min = float(tol['timing']['min_effect_seconds'])
        n_q = lower_count(r_s * t_min, Dsr, power)
        if n_q > 0:
            sd_null = math.sqrt(st['phi'] * st['s0sq'] * (1 / n_q + 1 / n_b))
            sd_alt = math.sqrt(st['phi'] * (st['s1sq'] / n_q + st['s0sq'] / n_b))
            nd = statistics.NormalDist()
            at_bound = {'window_s': t_min, 'n': n_q, 'false_pass': 1 - nd.cdf(cc / sd_null), 'power_at_mde': 1 - nd.cdf((cc - mm) / sd_alt)}
        else:
            at_bound = {'window_s': t_min, 'n': 0}
        T_b = max(T_b, T_bi)
        eff[cr['metric']] = dict(st, T=T_e, n=n_e, n_b=n_b, n_b_band=nb_band, n_balanced=n_bal, T_b=T_bi, crit_range=c_rng,
                                 rate=r_s, D=Dsr, at_bound_min_window=at_bound)
    out['_eff'] = eff
    Ts = [e['T'] for e in eff.values() if 'T' in e]
    T_e = max(Ts) if Ts else None
    if T_e is not None:
        T_e = max(T_e, (2 + m_miss) * dl)
        out['effect_window_s'] = ceil_to(T_e, grid)
        out['effect_window_ops'] = max(e['n'] for e in eff.values() if 'n' in e)
    else:
        out['effect_window_s'] = out['effect_window_ops'] = None
    out['baseline_s'] = ceil_to(T_b, band_step) if math.isfinite(T_b) and math.isfinite(band_step) else (
        ceil_to(T_b, grid) if math.isfinite(T_b) else T_b)
    # ---- latency in flight (effect / recovery window offsets)
    lat_src = 'namespace' if 'namespace.latency_max_s' in M else None
    L = _pick(M, 'namespace.latency_max_s', side, 'hi') if lat_src else 0.0
    add = 0.0
    if mech.get('added_latency_param') and mech['added_latency_param'] in (inputs.get('mechanism_params') or {}):
        add = float(inputs['mechanism_params'][mech['added_latency_param']]['value']) / 1000.0
    out['effect_offset_s'] = ceil_to(L + dl + skew, grid)
    out['recovery_offset_s'] = ceil_to(L + add + dl + skew, grid)
    out['_L'], out['_add'] = L, add
    # ---- 4 recovery: stationarity at the bound tolerances, family recovery criteria, queue drain
    r_ns = _pick(M, 'namespace.rate', side, 'lo')
    Dns = (_windowed(M, 'namespace', max(1, int(round(band_step / d0))) if math.isfinite(band_step) else 1, side, alpha) or {}).get('D', 1.0)
    b_s = float(tol['timing']['min_baseline_seconds'])
    n_b_ns = lower_count(r_ns * max(b_s, out['baseline_s'] if math.isfinite(out['baseline_s']) else b_s), Dns, power)
    p0n = _pick(M, 'namespace.p0', side, 'hi')
    p0n = 0.0 if not math.isfinite(p0n) else p0n
    s0n = max(p0n * (1 - p0n), 1e-12)
    phin = M['namespace.phi']['value']
    rec = {}
    for ph, key in (('post_recovery', 'min_recovery_seconds'), ('pre_injection', 'pre_injection_seconds')):
        st_tol = tol[ph]
        t_w = float(tol['timing'][key])
        n_w = lower_count(r_ns * t_w, Dns, power)
        rec[ph] = {'window_s': t_w, 'n_w': n_w, 'n_b': n_b_ns,
                   'non2xx_tol': max(tol_needed(s0n, phin, z2, n_w, n_b_ns), poisson_quantile(1 - alpha / 2, p0n * n_w) / n_w if n_w > 0 else math.inf),
                   'n_for_bound_non2xx': n_for_tol(s0n, phin, z2, st_tol['non2xx_abs_delta'], n_b_ns)}
        if 'namespace.p95_density' in M:
            f = _pick(M, 'namespace.p95_density', side, 'lo')
            x = M['namespace.p95']['value']
            s_rel = Q95 * (1 - Q95) / (f * x) ** 2 if f > 0 and x > 0 else math.inf
            phq = _pick(M, 'namespace.p95_phi', side, 'hi') if 'namespace.p95_phi' in M else 1.0
            rec[ph]['phi_q'] = phq
            rec[ph]['p95_rel_tol'] = tol_needed(s_rel, phq, z2, n_w, n_b_ns)
            rec[ph]['n_for_bound_p95_rel'] = n_for_tol(s_rel, phq, z2, st_tol['p95_rel_delta'], n_b_ns)
            rec[ph]['hist_resolution_rel'] = (M['namespace.p95_density'].get('bucket_width_s') or math.inf) / x if x > 0 else math.inf
    fam_rec = {}
    for cr in crit.get('recovery') or []:
        kind, which = METRIC_KIND[cr['metric']]
        t_w = float(tol['timing']['min_recovery_seconds'])
        if kind in ('ratio', 'quantile') and '%s.rate' % which in M:
            st = _stat(M, kind, which, side, alpha, None, None)
            r_s = _pick(M, '%s.rate' % which, side, 'lo')
            n_bs = lower_count(r_s * max(b_s, out['baseline_s'] if math.isfinite(out['baseline_s']) else b_s), Dw, power)
            n_w = lower_count(r_s * t_w, Dw, power)
            fam_rec[cr['metric']] = {'window_s': t_w, 'n_w': n_w, 'n_b': n_bs, 'tol': tol_needed(st['s0sq'], st['phi'], za, n_w, n_bs),
                                     'n_for_bound': n_for_tol(st['s0sq'], st['phi'], za, cr['value'], n_bs), 'rate': r_s}
        elif kind == 'gauge_growth' and 'queue.depth_samples' in M:
            depth = M['queue.depth_samples']
            bq = M['queue.depth_max']['value']
            k = max(1, int(round(t_w / d0)))
            mx = [max(depth[i:i + k]) - bq for i in range(0, len(depth) - k + 1)] or [0.0]
            fam_rec[cr['metric']] = {'window_s': t_w, 'tol': max(0.0, empirical_quantile(mx, 1 - alpha)),
                                     'method': '(1 - alpha) quantile of healthy (window max - baseline max)'}
        elif kind == 'rate_ratio' and '%s.rate' % which in M:
            r_s = _pick(M, '%s.rate' % which, side, 'lo')
            n_w = lower_count(r_s * t_w, Dw, power)
            n_bs = lower_count(r_s * max(b_s, out['baseline_s'] if math.isfinite(out['baseline_s']) else b_s), Dw, power)
            fam_rec[cr['metric']] = {'window_s': t_w, 'tol': math.exp(-za * math.sqrt(Dw * (1 / max(n_w, 1e-9) + 1 / max(n_bs, 1e-9)))),
                                     'one_sided_ratio_floor': True}
    out['_rec'], out['_fam_rec'] = rec, fam_rec
    # recovery judged window: the stationarity checks at the bound tolerances must have false-fail <= alpha
    n_need = [x for ph in ('post_recovery',) for x in (rec[ph].get('n_for_bound_non2xx'), rec[ph].get('n_for_bound_p95_rel')) if x is not None]
    T_r = max([mu_for_count(n, Dns, power) / r_ns for n in n_need] + [0.0])
    for m_, x in fam_rec.items():
        if 'n_for_bound' in x:
            T_r = max(T_r, mu_for_count(x['n_for_bound'], Dw, power) / x['rate'])
    drain = None
    if kind0 == 'gauge_growth' and isinstance(eff.get(cr0['metric']), dict) and 'g' in eff[cr0['metric']]:
        e = eff[cr0['metric']]
        lam_hi = _pick(M, 'queue.rate', side, 'hi')
        tf = float(inputs['mechanism_params']['fault_duration_s']['value'])
        backlog = max(0.0, (lam_hi - e['mu_f'])) * tf + e['b_q']
        pr = tol['post_recovery']
        limit = max(pr['queue_depth_factor'] * e['b_q'], e['b_q'] + pr['queue_depth_add'])
        fam_lim = e['b_q'] + min([cr['value'] for cr in crit.get('recovery') or [] if cr['metric'] == 'slot_queue_depth_growth'] or [math.inf])
        net = e['mu_h'] - lam_hi
        t_d = max(0.0, backlog - min(limit, fam_lim)) / net if net > 0 else math.inf
        drain = {'backlog': backlog, 'limit': limit, 'family_limit': fam_lim, 'mu_h': e['mu_h'], 'lam': lam_hi, 'net_drain_rate': net,
                 'fault_duration_s': tf, 'T_drain': t_d, 'utilisation': lam_hi / e['mu_h'] if e['mu_h'] > 0 else math.inf}
    out['_drain'] = drain
    T_r = max(T_r, (2 + m_miss) * dl)
    out['recovery_judged_s'] = ceil_to(T_r, grid)
    out['drain_s'] = ceil_to(drain['T_drain'], grid) if drain else None
    out['recovery_observation_s'] = ceil_to(out['recovery_offset_s'] + (drain['T_drain'] if drain else 0.0) + T_r, grid)
    # ---- telemetry: minimum samples in the shortest judged window
    t_short = min(x for x in (out['effect_window_s'], out['recovery_judged_s'], out['baseline_s']) if x is not None)
    out['telemetry_min_samples'] = max(2, int(math.floor(t_short / dl + 1e-9)) - m_miss) if math.isfinite(t_short) else None
    # ---- Q01 baseline min request rate (namespace): the rate that fills the post-recovery judged window
    n_ns = max([x for x in n_need if math.isfinite(x)] or [0.0])
    out['baseline_min_rps'] = mu_for_count(n_ns, Dns, power) / float(tol['timing']['min_recovery_seconds']) if n_ns else 0.0
    # ---- 6 stress / utilisation
    kst = max(1, int(round(band_step / d0))) if math.isfinite(band_step) else 1
    rates = [c / (kst * d0) for c in _counts_at(M, 'namespace', kst)]
    if len(rates) >= 2:
        mr = mean(rates)
        q = 1 - alpha
        s_pt = empirical_quantile(rates, q) / mr
        W_r = len(rates)
        u = min(W_r - 1, int(math.ceil(W_r * q + z2 * math.sqrt(W_r * q * (1 - q)))))
        lo_ = max(0, int(math.floor(W_r * q - z2 * math.sqrt(W_r * q * (1 - q)))))
        srt = sorted(rates)
        s_ci = [srt[lo_] / mr, srt[u] / mr]
        s = s_pt if side == 0 else (s_ci[1] if side > 0 else s_ci[0])
        out['stress'] = max(1.0, s)
        out['_stress'] = {'windows': W_r, 'window_s': kst * d0, 'mean_rps': mr, 'ci': s_ci}
    else:
        out['stress'] = None
    cap = inputs.get('capacity') or {}
    if cap.get('internal_ceiling_rps') and out.get('stress'):
        C = float(cap['internal_ceiling_rps']['value'])
        mg = float(cap['planning_margin']['value'])
        r_mean = M['namespace.rate']['value'] if side <= 0 else _pick(M, 'namespace.rate', side, 'hi')
        out['utilisation'] = r_mean * out['stress'] / C
        out['scale_max'] = mg * C / (r_mean * out['stress'])
    return out


def _f(x):
    """JSON-safe float (inf -> 'inf')."""
    if isinstance(x, float) and not math.isfinite(x):
        return 'inf' if x > 0 else ('-inf' if x < 0 else 'nan')
    if isinstance(x, dict):
        return {k: _f(v) for k, v in x.items()}
    if isinstance(x, (list, tuple)):
        return [_f(v) for v in x]
    if isinstance(x, float):
        return float('%.10g' % x)
    return x


def measure_v2(inputs, alpha=0.05):
    """measure() plus what the derived-acceptance compiler (acceptance.py) needs and measure() does not record: per series the index
    of dispersion D and the integrated autocorrelation time tau of the per-base-window counts (and of the error counts), each with
    its CI (chi-square on W / tau effective windows; Sokal), the merged latency histogram (bucket layout + cumulative counts) and the
    clock-skew bound. Pre-injection evidence only (the caller's check_inputs refuses anything else)."""
    M = measure(inputs, alpha)
    ev = inputs['evidence']
    zz = z(1 - alpha / 2)
    src = ', '.join(s['evidence_id'] for s in ev)

    def dt(per, what, which):
        flat = [c for x in per for c in x]
        W = len(flat)
        if W < 4:
            return None, None
        D = dispersion(flat)
        D = 1.0 if not math.isfinite(D) else D
        st = [(autocorr_tau(x), len(x)) for x in per if len(x) >= 3]
        tau = sum(t[0] * n for t, n in st) / sum(n for _, n in st) if st else 1.0
        mm = max([t[2] for t, _ in st] or [0])
        dfe = max(1.0, W / tau - 1)
        Dn = num(D, 'MEASURED', 'index of dispersion of the per-%gs %s %s counts over %s' % (M['base_step_s']['value'], which, what, src),
                 n=W, ci=[D * dfe / chi2_quantile(1 - alpha / 2, dfe), D * dfe / chi2_quantile(alpha / 2, dfe)])
        Tn = num(tau, 'MEASURED', 'integrated autocorrelation time (initial positive sequence) of the per-window %s %s counts' % (which, what),
                 n=W, ci=[max(1.0, tau * (1 - zz * math.sqrt(2 * (2 * mm + 1) / W))), tau * (1 + zz * math.sqrt(2 * (2 * mm + 1) / W))])
        return Dn, Tn
    for which in ('target', 'namespace', 'slot', 'queue'):
        per = M.get('%s.base_counts' % which)
        if not per or not any(per):
            continue
        Dn, Tn = dt(per, 'request' if which != 'queue' else 'consumed', which)
        if Dn:
            M['%s.dispersion' % which], M['%s.tau' % which] = Dn, Tn
        if which in ('target', 'namespace'):
            errs = [(s.get(which) or {}).get('errors') or [] for s in ev]
            if any(sum(e) > 0 for e in errs):
                _, Te = dt(errs, 'error', which)
                if Te:
                    M['%s.tau_errors' % which] = Te
        lat = _merge_buckets(ev, which)
        if lat:
            M['%s.latency_le' % which] = sorted(le for le in lat if math.isfinite(le))
            M['%s.latency_cum' % which] = {('+Inf' if math.isinf(le) else repr(le)): c for le, c in sorted(lat.items())}
    # phi (Pearson over-dispersion of the per-window error ratio) at its upper CI end
    for which in ('target', 'namespace'):
        ph = M.get('%s.phi' % which)
        if isinstance(ph, dict) and ph.get('n', 0) > 2:
            k = ph['n'] - 1
            ph['ci'] = [max(1.0, ph['value'] * k / chi2_quantile(1 - alpha / 2, k)), max(1.0, ph['value'] * k / chi2_quantile(alpha / 2, k))]
    # handler-time CI from the between-window variation of the per-window mean (no CV = 1 assumption)
    q = [s.get('queue') for s in ev if s.get('queue')]
    if q:
        hs = [(h / c, c) for x in q for h, c in zip(x.get('handler_s') or [], x.get('consumed') or []) if c > 0]
        if len(hs) >= 3:
            C = sum(c for _, c in hs)
            mh = sum(h * c for h, c in hs) / C
            vw = sum(c * (h - mh) ** 2 for h, c in hs) / C
            se = math.sqrt(vw / max(1, len(hs) - 1))
            M['queue.handler_mean_s'] = num(mh, 'MEASURED', 'consume duration sum / count; CI from the between-window variation of the '
                                            'per-window mean (%d windows)' % len(hs), n=C, ci=[max(0.0, mh - zz * se), mh + zz * se])
    # raw per-base-window series for the compiler's windowed-variance estimator (pre-injection evidence only)
    raw = []
    for sg in ev:
        r = {'evidence_id': sg['evidence_id'], 'n': len((sg.get('namespace') or {}).get('requests') or [])}
        for which in ('target', 'namespace'):
            if sg.get(which):
                r[which] = {'requests': list(sg[which].get('requests') or []), 'errors': list(sg[which].get('errors') or [])}
        if sg.get('slot'):
            r['slot_ops'] = list(sg['slot'].get('ops') or [])
        if sg.get('queue'):
            r['queue'] = {k: list(sg['queue'].get(k) or []) for k in ('depth', 'consumed', 'handler_s')}
        lw = sg.get('latency_windows') or {}
        if lw:
            r['latency_windows'] = {w: [{str(k): float(v) for k, v in x.items()} for x in lw[w]] for w in lw}
        raw.append(r)
    M['raw'] = {'step_s': M['base_step_s']['value'], 'segments': raw}
    if inputs.get('clock_skew_s') is not None:
        M['clock_skew_s'] = inputs['clock_skew_s']
    return M


def derive_derived(inputs):
    """Derived-governs path (V2-SC-1 r6, PROPOSED): measure the pre-injection evidence (measure_v2) and compile the acceptance with
    acceptance.compile_acceptance from the I2 requirements, the science policy and the class-S bounds. No Q01 record is read: V1 /
    r3 values enter only as v1_reference labels inside the compiled checks. Returns the acceptance record (stamped `digest`)."""
    from . import acceptance
    pol = inputs['science_policy']
    alpha = 1 - float((pol.get('ci_level') or {}).get('value', 0.95)) if isinstance(pol, dict) else 0.05
    meas = {'evidence': [{k: s.get(k) for k in ('evidence_id', 'episode_id', 'phase', 'start', 'end', 'source', 'sha256', 'step_s',
                                                'files_read')} for s in inputs.get('evidence') or []],
            'target_episode': inputs.get('target_episode'), 'measured_at': inputs.get('measured_at'), 'stage': inputs.get('stage')}
    try:
        M = measure_v2(inputs, alpha) if inputs.get('evidence') else {}
    except (DerivationError, KeyError, TypeError, ZeroDivisionError) as e:
        M = {}
        meas['measure_error'] = str(e)
    meas['measured'] = {k: v for k, v in M.items() if not k.endswith('.base_counts') and not k.endswith('.dispersion_base')}
    return acceptance.compile_acceptance(meas, inputs.get('requirements'), pol, inputs.get('bounds'), inputs.get('freeze_at'),
                                         identity=inputs.get('identity'), signer=inputs.get('signer'),
                                         derived_at=inputs.get('derived_at'), acceptance_id=inputs.get('derivation_id'),
                                         intent=inputs.get('intent', 'DRAFT'), prior_attempts=inputs.get('prior_attempts'),
                                         planned_params=inputs.get('planned_params'), subject=inputs.get('subject'))


def derive(inputs):
    """The odys.factory.v2.acceptance-derivation.v1 record (status DRAFT | REPLAY | REFUSED), stamped with `digest`.
    With `science_policy` in the inputs the derived-governs path runs instead (derive_derived -> acceptance.compile_acceptance)."""
    if isinstance(inputs, dict) and 'science_policy' in inputs:
        return derive_derived(inputs)
    fam = inputs.get('family')
    base = {'schema': SCHEMA, 'derivation_id': inputs.get('derivation_id', 'draft'), 'effective': False,
            'adoption': 'DRAFT: becomes binding only through a reviewed experiment contract and the operator authority; a '
                        'LOOSER/DIFFERENT class-B item additionally needs a V2-SC-1 r4 class-B revision, review and operator approval',
            'mode': inputs.get('mode', 'PROSPECTIVE'), 'freeze_at': inputs.get('freeze_at'), 'family': fam,
            'target_episode': inputs.get('target_episode'), 'world': inputs.get('world'),
            'inputs_sha256': common.sha256_obj(_f(inputs))}
    why = check_prospective(inputs)
    if fam not in MECHANISMS_V1:
        why.append('family %r has no mechanism entry' % fam)
    q = inputs.get('q01') or {}
    tol = q.get('tolerances')
    if not isinstance(tol, dict):
        why.append('q01.tolerances (the bound class-B record) is required')
    if not why:
        mech = MECHANISMS_V1[fam]
        try:
            crit = _criteria(tol, mech['actuator'])
        except DerivationError as e:
            why.append(str(e))
            crit = None
        for cr in (crit or {}).get('effect') or []:
            d = mech['moves'].get(cr['metric'])
            if d is None:
                why.append('Q01 criterion %s is not a signal the %s mechanism moves %s' % (cr['metric'], fam, sorted(mech['moves'])))
            elif (d == 'increase') != (cr['op'] == '>='):
                why.append('Q01 criterion %s %s contradicts the mechanism direction %s' % (cr['metric'], cr['op'], d))
        pinned_id, basis = FAMILY_Q01.get(fam, (None, None))
        pin = Q01_RECORDS.get(pinned_id) or {}
        if inputs.get('require_pinned_q01', True) and q.get('sha256') != pin.get('sha256'):
            why.append('q01 record sha256 %s is not the pinned %s binding %s' % (q.get('sha256'), pinned_id, pin.get('sha256')))
    if why:
        rec = dict(base, status='REFUSED', refusals=why)
        return common.stamp(_f(rec), key='digest')
    sci = inputs['science']
    alpha = float(sci['alpha'])
    M = measure(inputs, alpha)
    pt, pe, op = (_derive_once(inputs, M, s) for s in (0, 1, -1))
    tol = inputs['q01']['tolerances']
    mech = MECHANISMS_V1[fam]
    crit = _criteria(tol, mech['actuator'])
    meas = {k: v for k, v in M.items() if isinstance(v, dict)}

    def rng(key):
        a, b = op.get(key), pe.get(key)
        if a is None or b is None:
            return None
        return [min(a, b), max(a, b)]

    I = {}
    mi = lambda *ks: {k: meas[k] for k in ks if k in meas}  # noqa: E731
    dl = M['scrape_interval_s']['value']
    sci_in = {'alpha': num(alpha, 'DECLARED', 'science requirement'), 'power': num(float(sci['power']), 'DECLARED', 'science requirement'),
              'precision': num(sci.get('precision'), 'DECLARED', 'science requirement precision targets')}
    # 1 band / baseline
    I['band.step_s'] = _item(pt['band_step_s'], 's', 'P', 'smallest multiple of the base step >= 2 scrape intervals whose window holds '
                             '>= window_min_samples ops with prob >= power, D measured at that step (mu - z sqrt(D mu) >= n)',
                             dict(mi('%s.rate' % mech['series'], 'scrape_interval_s'), D_tau=_f(pt['_wstat']), **sci_in), rng('band_step_s'), v1=V1_P['band.step_s'], direction='min')
    I['band.min_windows'] = _item(pt['band_windows'], 'windows', 'P', 'W = ceil(tau x (1 + (z_{1-a/2} / eps_sd)^2 / 2)): the band sd '
                                  'estimated to relative half-width eps_sd from W / tau effectively independent windows',
                                  {'tau': pt['_tau'], 'W_eff': pt['_W_eff'], **sci_in}, rng('band_windows'),
                                  v1=V1_P['band.min_windows'], direction='min')
    I['baseline.length_s'] = _item(pt['baseline_s'], 's', 'B', 'max(W x band step, the baseline ops the effect test needs '
                                   '(balanced design n_b >= n_e) at the measured rate and dispersion), on the band-step grid',
                                   {'band_step_s': pt['band_step_s'], 'windows': pt['band_windows'],
                                    'effect': {k: {kk: v.get(kk) for kk in ('n_b', 'n_b_band', 'n_balanced', 'T_b')} for k, v in pt['_eff'].items()}},
                                   rng('baseline_s'), field='timing.min_baseline_seconds', bound=tol['timing']['min_baseline_seconds'],
                                   direction='min')
    # 2 samples per window
    I['window.min_samples'] = _item(pt['window_min_samples'], 'ops', 'P', 'per Q01 statistic: ' + '; '.join(
        '%s: %s' % (k, v['method']) for k, v in sorted(pt['_win'].items())) if pt['_win'] else 'no sampled statistic',
                                    {'per_statistic': pt['_win'], **mi('target.p0', 'target.p95_density', 'slot.p95_density')},
                                    rng('window_min_samples'), v1=V1_P['min_requests'], direction='min',
                                    status=None if pt['_win'] else NOT_DERIVED)
    q_metrics = [k for k, v in pt['_win'].items() if 'n_order_statistic' in v]
    if q_metrics:
        I['window.min_p95_ops'] = _item(pt['_win'][q_metrics[0]]['n'], 'ops', 'P', 'max(order-statistic CI existence ceil(ln(a/2)/ln q), '
                                        'density precision q(1-q)(z/(f eps))^2)', {'per_statistic': pt['_win'][q_metrics[0]]},
                                        [min(op['_win'][q_metrics[0]]['n'], pe['_win'][q_metrics[0]]['n']),
                                         max(op['_win'][q_metrics[0]]['n'], pe['_win'][q_metrics[0]]['n'])],
                                        v1=V1_P['min_p95_ops'], direction='min')
    I['telemetry.min_samples'] = _item(pt['telemetry_min_samples'], 'scrape instants', 'B',
                                       'floor(shortest derived judged window / scrape interval) - tolerated missed scrapes (P(miss > m) <= alpha)',
                                       {**mi('scrape_interval_s', 'missed_scrape_rate'), 'tolerated_missed': pt['_m_miss']},
                                       rng('telemetry_min_samples'), field='telemetry.min_samples', bound=tol['telemetry']['min_samples'],
                                       direction='min')
    I['telemetry.max_gap_s'] = _item(pt['max_gap_s'], 's', 'B', 'the tightest gap tolerance with false-INCONCLUSIVE <= alpha on the '
                                     'measured healthy scrape gaps ((1 - alpha) quantile; pessimistic: the max gap), >= 2 scrape intervals',
                                     mi('scrape_interval_s', 'scrape_gap_q'), rng('max_gap_s'), field='telemetry.max_gap_seconds',
                                     bound=tol['telemetry']['max_gap_seconds'], direction='max')
    # 3 effect
    eff_in = {k: _f(v) for k, v in pt['_eff'].items()}
    mde_in = {k: v for k, v in (sci.get('mde') or {}).items()}
    I['effect.window_s'] = _item(pt['effect_window_s'], 's', 'B', 'judged effect duration so that the window holds n_e ops with prob '
                                 '>= power; n_e from: false pass <= alpha with no effect AND pass >= power at the MDE, against the '
                                 'registered criterion (one-sided), n_b from the derived baseline', {'per_criterion': eff_in, 'mde': mde_in, **sci_in},
                                 rng('effect_window_s'), field='timing.min_effect_seconds', bound=tol['timing']['min_effect_seconds'],
                                 direction='min', status=None if pt['effect_window_s'] is not None else NOT_DERIVED)
    I['effect.window_ops'] = _item(pt['effect_window_ops'], 'ops', 'P', 'n_e of the governing criterion (>= window_min_samples)',
                                   {'per_criterion': eff_in}, rng('effect_window_ops'), v1=V1_P['effect_window_ops'], direction='min',
                                   status=None if pt['effect_window_ops'] is not None else NOT_DERIVED)
    I['effect.start_offset_s'] = _item(pt['effect_offset_s'], 's', 'B', 'pre-fault requests in flight drained and one scrape taken: '
                                       'max request latency (highest non-empty finite bucket) + scrape interval + clock skew',
                                       mi('namespace.latency_max_s', 'scrape_interval_s'), rng('effect_offset_s'),
                                       field='families.%s.effect_window.start_offset_seconds' % mech['actuator'],
                                       bound=crit['effect_window']['start_offset_seconds'] if crit['effect_window']['from'] == 'applied'
                                       and crit['effect_window']['to'] == 'cleared' else None, direction='min')
    for cr in crit['effect']:
        e = pt['_eff'].get(cr['metric']) or {}
        if 'crit_range' in e:
            r_ = e['crit_range']
            pr_, op_ = (pe['_eff'].get(cr['metric']) or {}).get('crit_range'), (op['_eff'].get(cr['metric']) or {}).get('crit_range')
            I['effect.criterion.%s' % cr['metric']] = _item(
                cr['value'], cr['metric'], 'B', 'admissible criterion interval at the derived windows: [false pass = alpha, pass = power '
                'at the MDE]; the bound criterion is SAME when inside it (never re-derived from a fault result)',
                {'per_criterion': _f(e), 'mde': mde_in.get(cr['metric'])}, r_,
                field='families.%s.effect[%s]' % (mech['actuator'], cr['metric']), bound=cr['value'], direction='range',
                notes={'pessimistic_interval': _f(pr_), 'optimistic_interval': _f(op_)})
    # 4 recovery
    I['recovery.start_offset_s'] = _item(pt['recovery_offset_s'], 's', 'B', 'no request in flight at the removal counted: max request '
                                         'latency + the mechanism added latency (DECLARED) + scrape interval + clock skew',
                                         {**mi('namespace.latency_max_s', 'scrape_interval_s'), 'added_latency_s': pt['_add']},
                                         rng('recovery_offset_s'), field='recovery_observation.start_offset_seconds',
                                         bound=(tol.get('recovery_observation') or {}).get('start_offset_seconds'), direction='min')
    I['recovery.min_judged_s'] = _item(pt['recovery_judged_s'], 's', 'B', 'judged recovery window so the post-recovery stationarity '
                                       'and family recovery checks at the BOUND tolerances have false-fail <= alpha on a recovered world '
                                       '(ops with prob >= power at the measured rate)',
                                       {'post_recovery': _f(pt['_rec']['post_recovery']), 'family_recovery': _f(pt['_fam_rec'])},
                                       rng('recovery_judged_s'), field='timing.min_recovery_seconds',
                                       bound=tol['timing']['min_recovery_seconds'], direction='min')
    I['recovery.observation_s'] = _item(pt['recovery_observation_s'], 's', 'P', 'recovery offset + queue drain + judged window',
                                        {'offset_s': pt['recovery_offset_s'], 'drain': _f(pt['_drain']), 'judged_s': pt['recovery_judged_s']},
                                        rng('recovery_observation_s'), v1=V1_P['recovery_observation_s'], direction='min')
    if pt['_drain'] is not None:
        I['recovery.queue_drain_s'] = _item(pt['drain_s'], 's', 'B', 'fluid drain of the planned backlog: (max(lambda - mu_fault, 0) '
                                            'T_fault + b_q - limit) / (mu_healthy - lambda); mu = concurrency / handler mean',
                                            {'drain': _f(pt['_drain']), **mi('queue.rate', 'queue.handler_mean_s', 'queue.depth_max'),
                                             'mechanism_params': inputs.get('mechanism_params')},
                                            rng('drain_s'), field='queue_drain.drain_seconds' if tol.get('queue_drain') else None,
                                            bound=(tol.get('queue_drain') or {}).get('drain_seconds'), direction='max',
                                            notes={'q01_constraint': 'v3 Validate: drain_seconds <= recovery_observation.start_offset_seconds'})
    for ph in ('post_recovery', 'pre_injection'):
        r_ = pt['_rec'][ph]
        I['%s.non2xx_abs_delta' % ph] = _item(r_['non2xx_tol'], 'ratio', 'B', 'z_{1-a/2} sqrt(phi p0(1-p0)(1/n_w + 1/n_b)) at the bound '
                                              'minimum judged window (n_b over max(bound, derived) baseline; two-sided false-fail <= alpha on a stationary world)',
                                              {**mi('namespace.p0', 'namespace.phi', 'namespace.rate'), 'window': _f(r_)},
                                              [min(op['_rec'][ph]['non2xx_tol'], pe['_rec'][ph]['non2xx_tol']),
                                               max(op['_rec'][ph]['non2xx_tol'], pe['_rec'][ph]['non2xx_tol'])],
                                              field='%s.non2xx_abs_delta' % ph, bound=tol[ph]['non2xx_abs_delta'], direction='max')
        if 'p95_rel_tol' in r_:
            I['%s.p95_rel_delta' % ph] = _item(r_['p95_rel_tol'], 'relative', 'B', 'z_{1-a/2} sqrt(phi_q q(1-q)) / (f x_q) sqrt(1/n_w + '
                                               '1/n_b): order-statistic SE of the namespace p95 (x the measured windowed-p95 over-dispersion) '
                                               'at the bound minimum windows',
                                               {**mi('namespace.p95', 'namespace.p95_density', 'namespace.p95_phi', 'namespace.rate'),
                                                'window': _f(r_)},
                                               [min(op['_rec'][ph]['p95_rel_tol'], pe['_rec'][ph]['p95_rel_tol']),
                                                max(op['_rec'][ph]['p95_rel_tol'], pe['_rec'][ph]['p95_rel_tol'])],
                                               field='%s.p95_rel_delta' % ph, bound=tol[ph]['p95_rel_delta'], direction='max',
                                               notes={'histogram_resolution_rel': _f(r_.get('hist_resolution_rel'))})
    for cr in crit.get('recovery') or []:
        x = pt['_fam_rec'].get(cr['metric'])
        if not x:
            continue
        a, b = (op['_fam_rec'].get(cr['metric']) or {}).get('tol'), (pe['_fam_rec'].get(cr['metric']) or {}).get('tol')
        dirn = 'min' if cr['op'] == '>=' else 'max'
        I['family_recovery.%s' % cr['metric']] = _item(x['tol'], cr['metric'], 'B', 'one-sided false-fail <= alpha of the family recovery '
                                                       'criterion on a recovered world at the bound minimum recovery window',
                                                       {'window': _f(x)}, [min(a, b), max(a, b)] if a is not None and b is not None else None,
                                                       field='families.%s.recovery[%s]' % (mech['actuator'], cr['metric']), bound=cr['value'],
                                                       direction=dirn)
    I['baseline.min_requests_per_second'] = _item(pt['baseline_min_rps'], 'rps', 'B', 'namespace rate at which the bound minimum '
                                                  'recovery window holds the ops its stationarity checks need (false-fail <= alpha)',
                                                  {'post_recovery': _f(pt['_rec']['post_recovery'])}, rng('baseline_min_rps'),
                                                  field='baseline.min_requests_per_second', bound=tol['baseline']['min_requests_per_second'],
                                                  direction='min')
    # 5 cadence
    I['observation.cadence_s'] = _item(pt['cadence_s'], 's', 'P', '>= 2 x the measured scrape interval, on the scrape grid',
                                       mi('scrape_interval_s'), rng('cadence_s'), v1=V1_P['cadence_s'], direction='min')
    # 6 stress / utilisation
    I['planning.stress'] = _item(pt.get('stress'), 'x', 'P', '(1 - alpha) quantile of the per-band-window namespace rate / its mean '
                                 '(order-statistic CI). Covers measured burstiness at the measured load only; the realized/planned '
                                 'traffic factor (contract_builder kappa) and amplification are separate multipliers', {'windows': _f(pt.get('_stress')), **mi('namespace.rate')}, rng('stress'),
                                 v1=V1_P['stress'], direction='min', status=None if pt.get('stress') else NOT_DERIVED)
    if pt.get('utilisation') is not None:
        I['planning.target_utilisation'] = _item(pt['utilisation'], 'fraction of the adopted guard internal ceiling', 'P',
                                                 'measured namespace rate x derived stress / adopted ceiling; scale_max = margin x ceiling '
                                                 '/ (rate x stress) (the adopted class-S ceiling and margin are inputs, never changed)',
                                                 {'capacity': inputs.get('capacity'), **mi('namespace.rate'), 'scale_max': pt['scale_max']},
                                                 rng('utilisation'))
    # labels
    r4, lab = [], {SAME: [], STRICTER: [], LOOSER: [], NOT_DERIVED: [], INFEASIBLE: []}
    for k in sorted(I):
        it = I[k]
        if it.get('status') == NOT_DERIVED:
            for c in ('compare', 'compare_v1'):
                if c in it:
                    it[c]['label'] = NOT_DERIVED
            lab[NOT_DERIVED].append(k)
            continue
        rngv = it['uncertainty']['interval']
        if 'compare' in it:
            cmp_ = it['compare']
            if cmp_['field'] is None or cmp_['bound'] is None:
                cmp_['label'] = NOT_DERIVED
                cmp_['why'] = 'the bound record has no such tolerance'
            else:
                L = label(it['value'], rngv, cmp_['bound'], cmp_['direction'])
                cmp_['label'] = L
                cmp_['admissibility'] = {SAME: 'the bound value is consistent with the measured world',
                                         STRICTER: 'additive check, admissible under V2-SC-1 r3 section 0 (C-A4-2): may be ADDED; the bound '
                                                   'value stays',
                                         LOOSER: 'needs a V2-SC-1 r4 class-B revision + independent review + operator approval; NOT applied: '
                                                 'the bound value stays in force',
                                         INFEASIBLE: 'the science requirement cannot be met on this world at any window'}[L]
                lab[L].append(k)
                if L == LOOSER:
                    r4.append({'item': k, 'field': cmp_['field'], 'bound': cmp_['bound'], 'derived': it['value'],
                               'interval': rngv, 'direction': cmp_['direction']})
        if 'compare_v1' in it:
            v1c = it['compare_v1']
            v1c['label'] = label(it['value'], rngv, v1c['v1_constant'], v1c['direction'])
            v1c['admissibility'] = 'class P (V2-SC-1 r3 section 0): re-derivable from recorded evidence, prospective only, never to rescue a rejected observation'
    rec = dict(base, status='REPLAY' if base['mode'] == 'RETROSPECTIVE_V1_REPLAY' else 'DRAFT',
               mechanism=dict(MECHANISMS_V1[fam], params=inputs.get('mechanism_params')),
               science={'alpha': alpha, 'power': float(sci['power']), 'mde': sci.get('mde'), 'precision': sci.get('precision'),
                        'declared_at': sci.get('declared_at'), 'declared_by': sci.get('declared_by'),
                        'tests': 'one-sided at alpha for a one-sided criterion (false pass), two-sided z_{1-a/2} for CIs and stationarity'},
               q01_binding={'record': q.get('record'), 'sha256': q.get('sha256'), 'contract': tol.get('contract'),
                            'pinned_as': FAMILY_Q01.get(fam, (None,))[0], 'basis': FAMILY_Q01.get(fam, (None, None))[1],
                            'class': 'B (V2-SC-1 r3 sections 0-1: immutable except additive checks)'},
               evidence=[{k: s.get(k) for k in ('evidence_id', 'episode_id', 'phase', 'start', 'end', 'source', 'sha256', 'step_s')}
                         for s in inputs['evidence']],
               measured={k: v for k, v in meas.items()}, capacity=inputs.get('capacity'), items=I,
               labels={k: v for k, v in lab.items() if v}, r4_required=r4, refusals=[],
               notes=list(inputs.get('notes') or []))
    if base['mode'] == 'RETROSPECTIVE_V1_REPLAY':
        rec['retrospective_disclosure'] = ('V1 replay: evidence and MDE citations are time-checked against freeze_at = the episode onset; '
                                           'the DECLARED science design constants were declared after V1. A REPLAY record is never '
                                           'adoptable and never re-judges a V1 verdict.')
    return common.stamp(_f(rec), key='digest')


def verify(rec):
    return common.verify_stamp(rec, key='digest')


# ---------------------------------------------------------------- V1 public stage evidence (read-only, bounded)

EXPORTS = ('http_requests_total', 'http_request_duration_seconds_bucket', 'datastore_duration_seconds_bucket', 'datastore_ops_total',
           'queue_depth', 'queue_consume_duration_seconds_count', 'queue_consume_duration_seconds_sum', 'SCRAPE-TIMESTAMPS', 'SUMMARY')


class Sealed:
    """Bounded reads of a sealed stage: every file read must be listed in the stage SHA256SUMS and match it."""

    def __init__(self, stage_dir, max_bytes):
        self.dir, self.max_bytes, self.read = stage_dir, max_bytes, {}
        p = os.path.join(stage_dir, 'SHA256SUMS')
        if not os.path.isfile(p):
            raise DerivationError('%s: not sealed (no SHA256SUMS)' % stage_dir)
        self.sums = {}
        with open(p) as f:
            for line in f:
                parts = line.split()
                if len(parts) == 2:
                    self.sums[parts[1].lstrip('*')] = parts[0]

    def json(self, rel, optional=False):
        p = os.path.join(self.dir, rel)
        if rel not in self.sums:
            if optional and not os.path.exists(p):
                return None
            raise DerivationError('%s: %s not listed in SHA256SUMS' % (self.dir, rel))
        if os.path.getsize(p) > self.max_bytes:
            raise DerivationError('%s: %s exceeds the %d-byte read bound' % (self.dir, rel, self.max_bytes))
        with open(p, 'rb') as f:
            raw = f.read()
        h = hashlib.sha256(raw).hexdigest()
        if h != self.sums[rel]:
            raise DerivationError('%s: %s sha256 %s != SHA256SUMS %s' % (self.dir, rel, h, self.sums[rel]))
        self.read[rel] = h
        return json.loads(raw)


def _grid_increase(values, grid):
    """Reset-adjusted counter value at each grid instant (last sample <= t; before the first sample: the first value, so no increase
    is attributed before a series appears, as measurement.increase)."""
    v = sorted((float(t), float(x)) for t, x in values)
    if not v:
        return None
    adj, off, prev = [], 0.0, None
    for t, x in v:
        if prev is not None and x < prev:
            off += prev
        adj.append((t, x + off))
        prev = x
    out, j, cur = [], 0, adj[0][1]
    for g in grid:
        while j < len(adj) and adj[j][0] <= g + 1e-9:
            cur = adj[j][1]
            j += 1
        out.append(cur)
    return out


def _sum_windows(export, grid, pred):
    tot = [0.0] * (len(grid) - 1)
    for s in (export or {}).get('data', {}).get('result', []) or []:
        if not pred(s.get('metric') or {}):
            continue
        a = _grid_increase(s.get('values') or [], grid)
        if a:
            for i in range(len(grid) - 1):
                tot[i] += max(0.0, a[i + 1] - a[i])
    return tot


def _buckets(export, a, b, pred):
    cum = {}
    for s in (export or {}).get('data', {}).get('result', []) or []:
        m = s.get('metric') or {}
        if 'le' not in m or not pred(m):
            continue
        g = _grid_increase(s.get('values') or [], [a, b])
        if g:
            le = '+Inf' if m['le'] in ('+Inf', 'Inf') else m['le']
            cum[le] = cum.get(le, 0.0) + max(0.0, g[1] - g[0])
    return cum


def _bucket_windows(export, grid, pred):
    """Per base window {le: cumulative-over-le count increase} (the histogram of each window)."""
    out = [dict() for _ in range(len(grid) - 1)]
    for s in (export or {}).get('data', {}).get('result', []) or []:
        m = s.get('metric') or {}
        if 'le' not in m or not pred(m):
            continue
        g = _grid_increase(s.get('values') or [], grid)
        if not g:
            continue
        le = '+Inf' if m['le'] in ('+Inf', 'Inf') else m['le']
        for i in range(len(grid) - 1):
            out[i][le] = out[i].get(le, 0.0) + max(0.0, g[i + 1] - g[i])
    return out


def _gauge(export, grid, pred):
    out = []
    ser = [sorted((float(t), float(x)) for t, x in s.get('values') or []) for s in (export or {}).get('data', {}).get('result', []) or []
           if pred(s.get('metric') or {})]
    for g in grid[1:]:
        vals = [x for s in ser for t, x in s if g - 1e-9 <= t <= g + 1e-9]
        out.append(max(vals) if vals else 0.0)
    return out


def v1_stage_inputs(stage_dir, max_bytes=16 << 20):
    """Pre-injection evidence segment of one sealed V1 E2 stage ([baseline start, onset - one export step]) + its identity."""
    S = Sealed(stage_dir, max_bytes)
    mans = sorted(glob.glob(os.path.join(stage_dir, 'run', 'dataset', '*.json')))
    if len(mans) != 1:
        raise DerivationError('%s: expected one dataset manifest' % stage_dir)
    man = S.json(os.path.relpath(mans[0], stage_dir))
    tg = S.json('plan/targets.json')
    faults = (tg.get('episode') or {}).get('faults') or {}
    ph = man.get('phases') or {}
    if man.get('scenario_shape') != 'E2' or len(faults) != 1 or len(ph.get('faults') or []) != 1:
        raise DerivationError('%s: not a single-fault E2 stage' % stage_dir)
    act, tgt = next(iter(faults.items()))
    fam = {v['actuator']: k for k, v in MECHANISMS_V1.items()}.get(act)
    if fam is None:
        raise DerivationError('%s: actuator %s has no family' % (stage_dir, act))
    onset = compound.ts(ph['faults'][0]['applied_at'])
    b0 = compound.ts(ph['baseline']['start'])
    summ = S.json('prometheus-export/SUMMARY.json')
    d0 = float(summ['step_s'])
    a = d0 * math.ceil(b0 / d0)
    end = d0 * math.floor((onset - d0) / d0)
    if a < float(summ['start']) or end <= a:
        raise DerivationError('%s: export does not cover the pre-injection segment' % stage_dir)
    grid = [a + i * d0 for i in range(int(round((end - a) / d0)) + 1)]
    ex = {n: S.json('prometheus-export/%s.json' % n, optional=True) for n in EXPORTS if n != 'SUMMARY'}
    svc, slot = tgt.get('service'), tgt.get('slot') or ''
    non2 = lambda m: not str(m.get('status', '')).startswith('2')  # noqa: E731
    is_t = lambda m: m.get('service') == svc  # noqa: E731
    seg = {'evidence_id': '%s#pre_injection' % os.path.relpath(stage_dir, os.path.dirname(os.path.dirname(os.path.dirname(stage_dir)))),
           'episode_id': man['episode_id'], 'phase': 'pre_injection', 'start': grid[0], 'end': grid[-1], 'step_s': d0,
           'source': 'sealed V1 stage %s (prometheus-export, run/dataset manifest; SHA256SUMS-verified)' % stage_dir,
           'target': {'requests': _sum_windows(ex['http_requests_total'], grid, is_t),
                      'errors': _sum_windows(ex['http_requests_total'], grid, lambda m: is_t(m) and non2(m))},
           'namespace': {'requests': _sum_windows(ex['http_requests_total'], grid, lambda m: True),
                         'errors': _sum_windows(ex['http_requests_total'], grid, non2)},
           'latency': {'target': _buckets(ex['http_request_duration_seconds_bucket'], grid[0], grid[-1], is_t),
                       'namespace': _buckets(ex['http_request_duration_seconds_bucket'], grid[0], grid[-1], lambda m: True)},
           'latency_windows': {'target': _bucket_windows(ex['http_request_duration_seconds_bucket'], grid, is_t),
                               'namespace': _bucket_windows(ex['http_request_duration_seconds_bucket'], grid, lambda m: True)}}
    if fam in ('F04', 'F05', 'F09'):
        is_s = lambda m: m.get('service') == svc and m.get('datastore_slot') == slot  # noqa: E731
        seg['slot'] = {'ops': _sum_windows(ex['datastore_ops_total'], grid, is_s)}
        seg['latency']['slot'] = _buckets(ex['datastore_duration_seconds_bucket'], grid[0], grid[-1], is_s)
        seg['latency_windows']['slot'] = _bucket_windows(ex['datastore_duration_seconds_bucket'], grid, is_s)
    if fam in ('F07', 'F08'):
        is_q = lambda m: m.get('service') == svc and m.get('queue_slot') == slot  # noqa: E731
        seg['queue'] = {'depth': _gauge(ex['queue_depth'], grid, is_q),
                        'consumed': _sum_windows(ex['queue_consume_duration_seconds_count'], grid, is_q),
                        'handler_s': _sum_windows(ex['queue_consume_duration_seconds_sum'], grid, is_q)}
    # gen-b review: a missing SCRAPE-TIMESTAMPS export used to become zero scrape gaps (fail-open: measure() then took the export
    # step as the scrape interval with no missed scrapes). The V1-replay entry point now refuses a stage without real scrape instants
    # (the stage is skipped with its reason). Run 1 (tools/run1_f06_contract.py) does not read this function: no dependency.
    gaps = []
    st_ = ex.get('SCRAPE-TIMESTAMPS')
    if not st_ or not (st_.get('data') or {}).get('result'):
        raise DerivationError('%s: no SCRAPE-TIMESTAMPS export (real scrape instants): the scrape gaps cannot be measured; refused '
                              '(fail-closed)' % stage_dir)
    for s in st_['data']['result']:
        ts_ = sorted({round(float(x), 3) for _, x in s.get('values') or [] if grid[0] <= float(x) <= grid[-1]})
        gaps += [b - a_ for a_, b in zip(ts_, ts_[1:])]
    if not gaps:
        raise DerivationError('%s: SCRAPE-TIMESTAMPS holds no scrape instants inside the pre-injection segment: refused' % stage_dir)
    seg['scrape'] = {'gaps_s': gaps}
    seg['sha256'] = common.sha256_obj(S.read)
    pol = ph.get('policy') or {}
    ident = {'stage': stage_dir, 'family': fam, 'actuator': act, 'target': tgt, 'episode_id': man['episode_id'],
             'onset_at': ph['faults'][0]['applied_at'], 'episode_end': ph.get('episode_end'), 'world': (tg['episode'] or {}).get('world'),
             'fault_duration_plan_s': (pol.get('effect_min_evidence_ns', 60e9) + pol.get('effect_consecutive', 2) * pol.get('effect_poll_ns', 15e9)) / 1e9,
             'policy_digest': ph.get('policy_digest'), 'files_read': dict(S.read)}
    return seg, ident


def v1_q01_effects(root, stage_rel='P000002', max_bytes=1 << 20):
    """Q01-EFFECT values of a V1 case (evaluator-private Q01-VERDICT.json; read-only): {metric: value} when the effect check PASSed."""
    p = os.path.join(root, 'evaluator-private', stage_rel, 'q01', 'Q01-VERDICT.json')
    if not os.path.isfile(p) or os.path.getsize(p) > max_bytes:
        return None
    with open(p, 'rb') as f:
        raw = f.read()
    q = json.loads(raw)
    for c in q.get('checks') or []:
        if c.get('id') == 'Q01-EFFECT' and c.get('status') == 'PASS':
            return {'values': c.get('values') or {}, 'outcome': q.get('outcome'), 'tolerances_sha256': q.get('tolerances_sha256'),
                    'sha256': hashlib.sha256(raw).hexdigest(), 'path': p, 'episode_id': q.get('episode_id')}
    return None


def load_q01(binding_id):
    b = Q01_RECORDS[binding_id]
    with open(b['path'], 'rb') as f:
        raw = f.read()
    h = hashlib.sha256(raw).hexdigest()
    if h != b['sha256']:
        raise DerivationError('Q01 record %s sha256 %s != pinned %s' % (b['path'], h, b['sha256']))
    return {'record': b['path'], 'sha256': h, 'tolerances': json.loads(raw)}


V1_SCIENCE = {'alpha': 0.05, 'power': 0.8, 'precision': {'halfwidth_frac_of_criterion': 0.5, 'sd_rel': 0.5},
              'declared_by': 'WP2b derivation engine (V1 replay design constants: alpha/power = contract_builder DEFAULT_POLICY; '
                             'precision targets DECLARED here)', 'declared_at': '2026-11-03T22:30:00Z'}
V1_CAPACITY = {'internal_ceiling_rps': num(300.0, 'V1_REFERENCE', 'guard v4 internal ceiling (class S, adopted for kind-arena-day9)',
                                           evidence_id='arena/internal/factory/guardbridge/guardbridge.go Ceilings (guard v4 pin bdaf7c99)'),
               'planning_margin': num(0.9, 'V1_REFERENCE', 'lr_traffic_budget.py MARGIN (planning margin, never relaxed here)',
                                      evidence_id='lr_traffic_budget.py MARGIN')}


def derive_from_v1_evidence(roots=V1_ROOTS, max_stages=200, max_bytes=16 << 20, families_only=None, log=None):
    """Re-derive the acceptance items for every sealed V1 E2 stage from its own pre-injection evidence (freeze = onset), the MDE
    being the smallest V1 Q01-EFFECT PASS value of OTHER episodes of the family that ended before this onset."""
    stages = sorted(glob.glob(os.path.join(roots, '*', 'episodes', 'P000002')))[:max_stages]
    idents, segs, skipped = [], {}, []
    for st in stages:
        try:
            seg, ident = v1_stage_inputs(st, max_bytes)
        except (DerivationError, OSError, KeyError, ValueError) as e:
            skipped.append({'stage': st, 'reason': str(e)[:300]})
            continue
        if families_only and ident['family'] not in families_only:
            continue
        root = os.path.dirname(os.path.dirname(st))
        ident['q01_effect'] = v1_q01_effects(root)
        idents.append(ident)
        segs[st] = seg
        if log:
            log('read %s %s %s' % (os.path.basename(root), ident['family'], ident['target'].get('service')))
    q01 = {k: load_q01(k) for k in Q01_RECORDS}
    recs = []
    for ident in idents:
        fam = ident['family']
        bid = FAMILY_Q01[fam][0]
        qb = q01[bid]
        crit = qb['tolerances']['families'][MECHANISMS_V1[fam]['actuator']]
        onset = compound.ts(ident['onset_at'])
        mde = {}
        for cr in crit['effect']:
            prior = [(o['q01_effect']['values'].get(cr['metric']), o) for o in idents
                     if o['family'] == fam and o['episode_id'] != ident['episode_id'] and o.get('q01_effect')
                     and cr['metric'] in o['q01_effect']['values'] and compound.ts(o['episode_end']) < onset]
            prior = [(v, o) for v, o in prior if v is not None]
            if not prior:
                continue
            v, o = min(prior, key=lambda x: (x[0] if cr['op'] == '>=' else -x[0]))
            mde[cr['metric']] = {'value': v, 'provenance': 'V1_REFERENCE',
                                 'source': 'smallest V1 Q01-EFFECT PASS value among %d %s episodes ended before this onset (%s)' % (
                                     len(prior), fam, os.path.basename(os.path.dirname(os.path.dirname(o['stage'])))),
                                 'evidence_ids': sorted(x[1]['q01_effect']['sha256'] for x in prior),
                                 'cited_episodes': sorted(x[1]['episode_id'] for x in prior),
                                 'at': max(x[1]['episode_end'] for x in prior)}
        tparams = (ident['target'] or {}).get('params') or {}
        mp = {'fault_duration_s': num(ident['fault_duration_plan_s'], 'DECLARED', 'arena.phase-policy.v1: effect_min_evidence + '
                                      'effect_consecutive x effect_poll (the harness clears at EFFECT_ESTABLISHED)',
                                      evidence_id='arena.phase-policy.v1 %s' % ident['policy_digest']),
              'consumer_concurrency': num(1, 'ESTIMATE', 'worldgen async_provider.go: generated ConsumerConfig.Concurrency is 1',
                                          evidence_id='arena/internal/worldgen/async_provider.go@e6e9d8b')}
        for k, v in sorted(tparams.items()):
            mp[k] = num(v, 'DECLARED', 'plan/targets.json fault params (the planned fault)', evidence_id=ident['stage'] + '/plan/targets.json')
        inp = {'derivation_id': 'v1-replay-%s' % os.path.basename(os.path.dirname(os.path.dirname(ident['stage']))),
               'mode': 'RETROSPECTIVE_V1_REPLAY', 'freeze_at': ident['onset_at'], 'family': fam,
               'target_episode': {'episode_id': ident['episode_id'], 'onset_at': ident['onset_at']},
               'world': {'stage': ident['stage'], 'regime': (ident['world'] or {}).get('regime'), 'seed': (ident['world'] or {}).get('seed'),
                         'load_profile': (ident['world'] or {}).get('load_profile'), 'target': ident['target']},
               'evidence': [segs[ident['stage']]], 'mechanism_params': mp, 'science': dict(V1_SCIENCE, mde=mde),
               'q01': qb, 'capacity': V1_CAPACITY,
               'notes': ['V1 replay: the earliest pre-injection evidence of this world is its own episode before onset (freeze_at = '
                         'onset); a live V2 contract uses discovery/profiling or an earlier healthy-only episode and freezes before the run']}
        recs.append(derive(inp))
    return recs, skipped


def _num_or(x):
    return x if isinstance(x, (int, float)) and not isinstance(x, bool) else None


def summarize(recs):
    """Per item (and per family for family-specific items): median, min, max of the derived values, the V1 constant / bound value,
    and the label counts."""
    rows = {}
    for r in recs:
        if r.get('status') == 'REFUSED':
            continue
        for k, it in r['items'].items():
            key = k if not k.startswith(('effect.', 'family_recovery.', 'recovery.queue', 'window.')) else '%s[%s]' % (k, r['family'])
            row = rows.setdefault(key, {'values': [], 'labels': {}, 'v1_labels': {}, 'bound': set(), 'v1': None, 'unit': it['unit'],
                                        'class': it['class'], 'field': None})
            v = _num_or(it['value'])
            if v is not None:
                row['values'].append(v)
            c = it.get('compare')
            if c:
                row['bound'].add(json.dumps(c['bound']))
                row['field'] = c['field']
                row['labels'][c.get('label')] = row['labels'].get(c.get('label'), 0) + 1
            c1 = it.get('compare_v1')
            if c1:
                row['v1'] = c1['v1_constant']
                row['v1_labels'][c1.get('label')] = row['v1_labels'].get(c1.get('label'), 0) + 1
    out = {}
    for k, row in sorted(rows.items()):
        vs = sorted(row['values'])
        out[k] = {'n': len(vs), 'median': statistics.median(vs) if vs else None, 'min': vs[0] if vs else None, 'max': vs[-1] if vs else None,
                  'unit': row['unit'], 'class': row['class'], 'q01_field': row['field'],
                  'q01_bound': [json.loads(b) for b in sorted(row['bound'])] or None, 'q01_labels': row['labels'] or None,
                  'v1_constant': row['v1'], 'v1_labels': row['v1_labels'] or None}
    return _f(out)


def main(argv=None):
    ap = argparse.ArgumentParser(prog='derive')
    sub = ap.add_subparsers(dest='cmd', required=True)
    v = sub.add_parser('derive-from-v1-evidence')
    v.add_argument('--roots', default=V1_ROOTS)
    v.add_argument('--out-dir', required=True)
    v.add_argument('--max-stages', type=int, default=200)
    v.add_argument('--max-file-mb', type=int, default=16)
    v.add_argument('--families', nargs='*')
    d = sub.add_parser('derive')
    d.add_argument('--inputs', required=True)
    d.add_argument('--out', required=True)
    a = ap.parse_args(argv)
    if a.cmd == 'derive':
        rec = derive(common.read_json(a.inputs))
        with open(a.out, 'w') as f:
            json.dump(rec, f, indent=1, sort_keys=True)
        print(rec['status'], rec['digest'])
        return 0 if rec['status'] != 'REFUSED' else 3
    home = os.path.realpath(os.path.join(H, 'day9-ops'))
    out_dir = os.path.realpath(a.out_dir)
    if out_dir == home or out_dir.startswith(home + os.sep):
        raise SystemExit('refused: --out-dir under ~/day9-ops (reads only)')
    os.makedirs(out_dir, exist_ok=True)
    recs, skipped = derive_from_v1_evidence(a.roots, a.max_stages, a.max_file_mb << 20, a.families,
                                            log=lambda s: print(s, file=sys.stderr))
    summ = summarize(recs)
    world = {'schema': common.schema('acceptance-derivation-v1-replay-summary'), 'roots': a.roots, 'status': 'REPLAY', 'effective': False,
             'records': [{'derivation_id': r['derivation_id'], 'family': r['family'], 'status': r['status'], 'digest': r['digest'],
                          'freeze_at': r['freeze_at'], 'refusals': r.get('refusals'),
                          'labels': r.get('labels'), 'r4_required': r.get('r4_required'),
                          'values': {k: it['value'] for k, it in (r.get('items') or {}).items()}} for r in recs],
             'skipped': skipped, 'summary': summ}
    world = common.stamp(_f(world), key='digest')
    p = os.path.join(out_dir, 'V1-SMALL-WORLD-DERIVATION.json')
    with open(p, 'w') as f:
        json.dump(world, f, indent=1, sort_keys=True)
    ex = os.path.join(out_dir, 'records')
    os.makedirs(ex, exist_ok=True)
    for r in recs:
        with open(os.path.join(ex, r['derivation_id'] + '.json'), 'w') as f:
            json.dump(r, f, indent=1, sort_keys=True)
    print('%d records (%d skipped); summary %s digest %s' % (len(recs), len(skipped), p, world['digest']))
    for k, s in summ.items():
        print('%-48s %-10s med %-10s [%s, %s]  V1 %-6s %s  Q01 %s %s' % (k, s['class'], s['median'], s['min'], s['max'], s['v1_constant'],
                                                                        s['v1_labels'], s['q01_bound'], s['q01_labels']))
    return 0


if __name__ == '__main__':
    sys.exit(main())
