"""Contract v4 (arena.d9.q01.v4 / arena.d9.q01-tolerances.v4), re-implemented independently in Python from the record's stated
semantics and the I10 metric definitions (iface/metrics.py); the Go code is never run or imported.

Record = the v3 record plus shape {scenario_shape, fault_count 1}, derivation {derivation_sha256, policy_sha256, frozen_at},
content_sha256 (common.stamp), optional recovery_anchor {mode AFTER_RESTORE_TAIL, tail_s in [1, 300]}, and per criterion a check
{id, h0, h1, direction increase | decrease, test, alpha_allocated {holm_family, family_alpha, m, design_alpha[, rank_rule]},
n_required {value, unit}, n_effective_inflation? (>= 1, absent 1), p0? (band / two-sided), slow_threshold_s?, threshold_s?}.

Checks: Q01-FREEZE (after Q01-ID: frozen_at strictly before the journaled application), Q01-RECOVERY-ANCHOR (after Q01-WINDOWS),
and one <group>:<check.id> check per criterion, in criteria order. Recorded values (the driver's keys): every criterion check
design_alpha, n_required, n_needed (= n_required x inflation), plus value and n when measured, plus metric extras; band p0,
tolerance (+ k, alpha_n); two-sided p0 (+ k, p_value); upper k, k_baseline, n_baseline, p_baseline, u_baseline, p_null, p_value,
rule_holm (+ holm_threshold, holm_m under Holm); histogram quantile checks bucket_width_baseline_s, bucket_width_window_s.

Tests (n below n_needed is MISSING). Every binomial test runs on dispersion-deflated effective counts (I10 metrics.
BINOMIAL_EFFECTIVE_COUNTS, D-STAT-1, rounded in the conservative direction (review delta-2 D-1 / D-2): fl(x) = floor(x / infl + 1e-9),
ce(x) = ceil(x / infl - 1e-9), plain float division, infl = n_effective_inflation, so 33 / 1.1 is 30 both ways):
binomial_upper k_eff = fl(kw), n_eff = ce(nw), k_baseline_eff = ce(kB), n_baseline_eff = fl(nB), each k capped at its n;
binomial_two_sided n_eff = ce(n), p = max(p at fl(k), p at ce(k)), k capped at n_eff (values k_eff_floor, k_eff_ceil, n_eff);
binomial_band alpha(n) on n_eff = fl(n) (values k_eff = fl(k), n_eff), its decision |k/n - p0| <= tol on the raw proportion.
k, n, value and p_baseline stay raw:
  threshold           value `op` criterion.
  binomial_band       |k/n - p0| <= tolerance, and the exact false-fail rate alpha(n) = P(|X/n - p0| > tolerance | n, p0) must not
                      exceed design_alpha (else MISSING).
  binomial_two_sided  PASS iff the two-sided exact p-value (the pmf mass of every outcome no more likely than k) exceeds design_alpha,
                      at check.p0, or for binomial_fraction_consistency (I10 1.5) at the expected fraction p + (1 - p) x p_baseline,
                      p = check.error_ppm / 1e6, p_baseline the measured in-window baseline non-2xx fraction (values p0, p_injected,
                      p_baseline, k, p_value).
  binomial_upper      I10 1.6 metrics.BINOMIAL_UPPER_AGGREGATION: H0 p_w <= p_B + d vs H1 p_w > p_B + d; the baseline p_B is
                      estimated, not a known plug-in (REVIEW-GEN-F-2960a99 M-2, lead ruling). U(g) = the one-sided Clopper-Pearson upper bound of the baseline
                      proportion at level g (bisection on [kB/nB, 1], 100 steps: cdf(nB, kB, mid) >= g keeps lo = mid; U = 1 when
                      kB = nB). The check rejects at level a iff P(X >= kw | nw, min(1, U(a/2) + d)) <= a/2 (a null >= 1 never
                      rejects); its p-value p* = the least such a (bisection on [0, 1], 100 steps; 1 when it does not reject at 1).
                      Size: <= a per check by the union bound over the baseline bound (a/2) and the window test (a/2), at every
                      baseline proportion. PASS iff p* is rejected by the STATED rule (alpha_allocated.rank_rule, the exact enum
                      'bonferroni' = at design_alpha, 'holm_stepdown' = Holm's step-down at family_alpha over the p*, where a member
                      without a p-value is MISSING, ranks with p = 1 and stops the step-down). Nothing is inferred from the family's
                      composition: a holm rule is valid only when the family's m checks are all binomial_upper checks of the record.
  non_inferiority     optional on threshold checks {rho in (0, 1], nominal finite, bar = the criterion value}: the estimate is judged
                      against the criterion; rho and nominal are recorded; bar is never re-derived.
Guard checks and on_fail (I4 1.8 / I10 1.7): check.guard (absent false) and check.on_fail (REJECT | INCONCLUSIVE, absent REJECT);
on_fail INCONCLUSIVE is allowed only on a guard check (refused elsewhere, in the record and in the contract binding).
Family effect / recovery criteria are never guards; the record's guard_checks (judged as Q01-GUARD:<id> after
Q01-STATIONARITY, in record order) are guards with on_fail INCONCLUSIVE on the only guard metric gate_a_departure, which is judged
nowhere else. A guard that does not hold is MISSING 'GUARD_DEPARTURE: ...'; any other check that does not hold FAILs, for every
test including the binomial_upper finish step.
Stationarity checks (review delta-2): the record's optional stationarity_checks are the contract's NON-guard role baseline /
stationarity checks, bound both ways; each check carries role (= the contract role; check.role is refused elsewhere), test
threshold only. Judged as Q01-STATIONARITY:<id> after the family groups and before guard_checks, in record order: role baseline on
the I10 baseline-level metrics baseline_non2xx_level / baseline_queue_level over B; role stationarity on an I10 delta / ratio
metric over the pre-injection window P against B. Any other metric / role pair is refused.
D-STAT-5 / 5a precedence (reverses L-1): when any check is MISSING 'GUARD_DEPARTURE...' (a measured guard departure; an
unmeasured gate_a_departure is not one), every FAIL of a scientific check (q01.is_scientific: Q01-EFFECT:*, Q01-FAMILY-RECOVERY:*,
Q01-STATIONARITY:*, Q01-RECOVERY, Q01-POST-RECOVERY, Q01-BASELINE, Q01-PRE-INJECTION) becomes MISSING 'GUARD_DEPARTURE: <old
detail>' (values unchanged); every other FAIL (integrity / mechanism checks, a guard's own INVALID FAIL) stands. Guards are baseline checks only (I4 1.7 amended GUARD_ROLES).
gate_a_departure (two_sample_departure) is not specified by A yet: MISSING
'gate_a_departure: two_sample_departure is not specified yet (fail-closed)', values design_alpha, n_required, n_needed only.
Q01-RECOVERY-ANCHOR, after the mode / tail / start checks (gen-b delta-4 N5-a rate-free TailVerdictFor, gen-b 6a93fa8): a manifest
phases.faults[].recovery_confirmation must carry tail_affected, inflight_bound, pre_removal (a read of exactly [applied_at,
cleared_at)), attribution (a read of exactly [cleared_at, recovery.start)) and tail_decision, and the record must freeze
recovery_anchor.max_inflight_s, else FAIL. From the two raw reads (n = observations.exercised_ops, f = the sum of every other count
observation except mutation_present / target_reachable / mutation_applied): nPre, fPre from pre_removal over preWindow (its window,
ns), nTail, kAttr from attribution, k = tail_affected (must equal kAttr). tail_verdict: READ_FAILED on an impossible input (preWindow,
tail or max_inflight <= 0, fPre outside [0, nPre], k outside [0, nTail]); rate_lo = poisson_lower(nPre) / preWindow (Wilson-Hilferty
closed form, z 1.6448536269514722), inflight_bound = ceil(rate_lo x max_inflight_s); nPre < 20 PRE_COUNT_LOW; pLo = the one-sided
Wilson lower bound of fPre / nPre (0, or nTail 0: NOT_SEPARABLE); broken_cdf = P(Binomial(nTail, pLo) <= k): > 0.05 NOT_SEPARABLE,
else k > inflight_bound ABOVE_IN_FLIGHT_BOUND, else IN_FLIGHT_ONLY; a read with a reason makes the verdict READ_FAILED. FAIL, in this
order, when tail_decision alpha / min_pre_count are not 0.05 / 20; k != kAttr; the recorded pre_count / pre_failures / pre_window_ns
/ tail_exercised differ; the recorded inflight_bound (confirmation and tail_decision) or verdict differ, or rate_lower_per_s /
failure_lower_p / broken_cdf beyond 1e-9 x max(1, |a|, |b|); a confirmed recovery's verdict is not IN_FLIGHT_ONLY. Values:
recovery_start_after_removal_s; once recomputed max_inflight_s, pre_count, pre_failures, tail_exercised, inflight_bound,
tail_affected, broken_cdf, failure_lower_p, rate_lower_per_s; tail_s on PASS (and max_inflight_s when the record has it).
What is controlled: each binomial_upper check has size <= its level by the union bound above; the family-wise probability of
rejecting at least one TRUE H0 among one holm_family's binomial_upper checks of one episode is <= family_alpha, by Holm's step-down
(or Bonferroni) over the checks' p*. Nothing is claimed for threshold checks (their error rates are the derivation's).
Histogram resolution (M-1): when the check's histogram_resolution.applies, the selected series' finite le set must equal bounds_s
(same count, 1e-9 per bound), else MISSING 'HISTOGRAM_RESOLUTION:'; a quantile check is MISSING when the criterion lies within the
full widths w_b / w_s of the buckets holding the baseline / window estimates (first bucket lo = 0): *_p95_delta_s |v - c| < w_b + w_s;
target_http_p95_ratio |q_w - c q_b| < w_s + c w_b; ns_http_p95_rel_delta |q_w - (1 + c) q_b| < w_s + (1 + c) w_b (values
bucket_width_baseline_s, bucket_width_window_s). Order: measurement, resolution bounds, bucket widths, n sufficiency, test.

Counting: binomial counts (target_non2xx_exact_binomial, binomial_fraction_consistency) use every http_requests_total series of the
target (I10 1.6 metrics.ENDPOINT_FILTER_NOTE: no I10 query filters endpoints, so no endpoint is excluded) and each series' increase
between its first and last sample inside the window (a straddling scrape interval is not counted; < 2 samples contributes nothing;
a decrease is MISSING); caller_visible_error_ratio_delta counts the same way on the edges into the target. Every other counter uses the Q01 increase.
compound_only metrics are refused (judged by the compound evaluator).
disposition_rules (I4 acceptance.checks[].disposition_rules) are prose today: the evaluator's reading is fixed and documented here
(INCONCLUSIVE when n < n_required x inflation, a telemetry coverage gap, an unresolved histogram estimate or a missing series;
INFEASIBLE is a pre-run refusal, never judged here). When the lead's I4 request lands with structured fields, they are read instead;
proposed shape: disposition_rules.inconclusive {n_below: 'n_required_x_inflation', max_gap_s: <float>, resolution: 'bucket_width'}.
"""
import math
import re

from ..iface import metrics as i10
from . import gojson
from . import metrics as M
from . import prom
from . import worldcfg

CONTRACT_V4, TOLERANCES_V4, VERDICT_V4 = 'arena.d9.q01.v4', 'arena.d9.q01-tolerances.v4', 'arena.d9.q01-verdict.v4'
TESTS = ('threshold', 'binomial_band', 'binomial_upper', 'binomial_two_sided')
N_UNITS = ('requests', 'windows', 'observations', 'operations', 'messages', 'events', 'seconds')
CHECK_ID_RE = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._:/#+-]{0,127}$')
SHAPE_RE = re.compile(r'^E[0-9]{1,2}$')
SHA_RE = re.compile(r'^[0-9a-f]{64}$')
AFTER_RESTORE_TAIL = 'AFTER_RESTORE_TAIL'
LOCK_WAIT_LE = 0.25   # intervention.LockWaitThreshold (I10 slot_lock_wait_fraction)
# I10 1.6 (metrics.ENDPOINT_FILTER_NOTE): no endpoint filter; the former NON_BUSINESS_ENDPOINTS exclusion is dropped (lead decision).
# Extra export metric files a v4 record may judge (besides q01.EXPORT_METRICS).
EXPORT_METRICS = ('downstream_attempts_total', 'downstream_calls_total', 'queue_consume_duration_seconds_count',
                  'queue_consume_duration_seconds_sum', 'queue_kafka_partition_offset', 'queue_redelivered_total')

DELTA, RATIO, EVENT, PROPORTION, LEVEL = 'delta', 'ratio', 'event', 'proportion', 'level'
# Per I10 name: the value's no-change kind and the unit its sample-sufficiency count n is stated in.
SPEC = {
    'target_http_p95_delta_s': (DELTA, 'observations'), 'target_non2xx_ratio_delta': (DELTA, 'requests'),
    'ns_non2xx_ratio_delta': (DELTA, 'requests'), 'slot_op_rate_ratio': (RATIO, 'operations'),
    'slot_datastore_p95_delta_s': (DELTA, 'observations'), 'slot_queue_depth_growth': (DELTA, 'observations'),
    'target_pod_replaced': (EVENT, 'events'), 'target_readiness_gap_s': (EVENT, 'events'),
    'caller_visible_error_ratio_delta': (DELTA, 'requests'), 'target_http_p95_ratio': (RATIO, 'observations'),
    'ns_internal_http_rate_ratio': (RATIO, 'requests'), 'downstream_retry_fraction': (LEVEL, 'requests'),
    'target_non2xx_exact_binomial': (PROPORTION, 'requests'), 'slot_lock_wait_fraction': (DELTA, 'observations'),
    'slot_lock_timeout_rate': (DELTA, 'operations'), 'slot_datastore_slow_fraction': (DELTA, 'observations'),
    'slot_queue_growth_rate': (DELTA, 'observations'), 'slot_queue_arrival_rate': (LEVEL, 'messages'),
    'slot_queue_consume_rate_ratio': (RATIO, 'messages'), 'slot_queue_handler_mean_s': (DELTA, 'messages'),
    'baseline_non2xx_level': (LEVEL, 'requests'), 'baseline_queue_level': (LEVEL, 'observations'),
    'kafka_offset_lag_growth': (DELTA, 'observations'), 'kafka_position_advance': (RATIO, 'messages'),
    'ns_http_p95_rel_delta': (DELTA, 'observations'), 'ns_request_rate': (LEVEL, 'requests'),
    'queue_arrival_count': (LEVEL, 'messages'), 'queue_redelivered_total': (DELTA, 'messages'),
    'binomial_fraction_consistency': (PROPORTION, 'requests'), 'latency_exceedance_fraction': (DELTA, 'observations'),
    'gate_a_departure': (LEVEL, 'windows'),   # I10 1.7: the guard metric (two_sample_departure, not specified yet: fail-closed)
}
GUARD_METRICS = ('gate_a_departure',)
STATIONARITY_BASELINE_METRICS = ('baseline_non2xx_level', 'baseline_queue_level')   # role baseline: the I10 baseline levels over B
STATIONARITY_ROLES = ('baseline', 'stationarity')
GATE_A_UNSPECIFIED = 'two_sample_departure is not specified yet (fail-closed)'
COMPOUND_ONLY = frozenset(n for n, e in i10.CATALOGUE.items() if e.get('compound_only'))


# ------------------------------------------------------------------ exact binomial

def _pmf(n, x, p):
    if p <= 0.0:
        return 1.0 if x == 0 else 0.0
    if p >= 1.0:
        return 1.0 if x == n else 0.0
    return math.exp(math.lgamma(n + 1) - math.lgamma(x + 1) - math.lgamma(n - x + 1) + x * math.log(p) + (n - x) * math.log1p(-p))


def upper_tail(n, k, p):
    """P(X >= k), X ~ Binomial(n, p)."""
    if k <= 0:
        return 1.0
    if k > n:
        return 0.0
    return min(1.0, math.fsum(_pmf(n, x, p) for x in range(k, n + 1)))


def band_alpha(n, p0, tol):
    """P(|X/n - p0| > tol), X ~ Binomial(n, p0) (a 1e-12 guard keeps the band's own edge inside)."""
    if n <= 0:
        return 1.0
    return min(1.0, math.fsum(_pmf(n, x, p0) for x in range(n + 1) if abs(x / n - p0) > tol + 1e-12))


def two_sided(n, k, p):
    """Two-sided exact p-value: the mass of every outcome no more likely than k (relative guard 1e-7 for ties)."""
    if n <= 0:
        return 1.0
    pk = _pmf(n, k, p)
    return min(1.0, math.fsum(q for q in (_pmf(n, x, p) for x in range(n + 1)) if q <= pk * (1 + 1e-7)))


EFF_EPS = i10.EFF_EPS   # I10 1.8 (delta-2 D-2): IEEE x / infl is one ulp off at exact multiples (33 / 1.1 = 29.999...)


def deflate_floor(count, infl):
    """fl(x) = floor(x / infl + 1e-9), the I10 1.8 reference metrics.eff_floor: the dispersion-deflated effective count rounded
    down (D-STAT-1, delta-2 D-1 / D-2), infl = the check's n_effective_inflation (= the contract's n_effective_rule.inflation)."""
    return int(i10.eff_floor(count, infl))


def deflate_ceil(count, infl):
    """ce(x) = ceil(x / infl - 1e-9), the I10 1.8 reference metrics.eff_ceil: the deflated count rounded up."""
    return int(i10.eff_ceil(count, infl))


def upper_counts(kw, nw, kB, nB, infl):
    """binomial_upper effective counts, each rounded against rejection: (fl(kw), ce(nw), ce(kB), fl(nB)), k capped at its n."""
    nw_e, nB_e = deflate_ceil(nw, infl), deflate_floor(nB, infl)
    return min(deflate_floor(kw, infl), nw_e), nw_e, min(deflate_ceil(kB, infl), nB_e), nB_e


def two_sided_counts(k, n, p0, infl):
    """binomial_two_sided on effective counts: (p, k_floor, k_ceil, n_eff), n_eff = ce(n), p = the larger p of fl(k) and ce(k)."""
    n_e = deflate_ceil(n, infl)
    kf, kc = min(deflate_floor(k, infl), n_e), min(deflate_ceil(k, infl), n_e)
    return max(two_sided(n_e, kf, p0), two_sided(n_e, kc, p0)), kf, kc, n_e


TAIL_ALPHA, TAIL_MIN_PRE_COUNT = 0.05, 20   # the mechanism definition (gen-b episodeharness TailAlpha / TailMinPreCount)
IN_FLIGHT_ONLY, NOT_SEPARABLE, PRE_COUNT_LOW, ABOVE_IN_FLIGHT_BOUND, TAIL_READ_FAILED = (
    'IN_FLIGHT_ONLY', 'NOT_SEPARABLE', 'PRE_COUNT_LOW', 'ABOVE_IN_FLIGHT_BOUND', 'READ_FAILED')


def poisson_cdf(k, mu):
    """P(X <= k), X ~ Poisson(mu), summed in log space (0 when k < 0, 1 when mu <= 0), capped at 1."""
    if k < 0:
        return 0.0
    if mu <= 0:
        return 1.0
    p = 0.0
    for i in range(int(k) + 1):
        p += math.exp(i * math.log(mu) - mu - math.lgamma(i + 1))
    return min(1.0, p)


def poisson_lower_exact(n, alpha):
    """The exact one-sided (1 - alpha) lower bound of a Poisson mean from n events: bisection on [0, n], 200 steps (1 - cdf(n - 1,
    mid) < alpha keeps lo = mid; returns lo). Queue admission (D-CONST-1 #7) uses it at the policy alpha."""
    if n <= 0:
        return 0.0
    lo, hi = 0.0, float(n)
    for _ in range(200):
        mid = (lo + hi) / 2
        if 1 - poisson_cdf(n - 1, mid) < alpha:
            lo = mid
        else:
            hi = mid
    return lo


TAIL_Z = 1.6448536269514722   # the one-sided 0.95 normal quantile (gen-b zOneSided)
TAIL_SIGNALS = ('exercised_ops', 'mutation_present', 'target_reachable', 'mutation_applied')   # not affected-call counts


def poisson_lower(n):
    """N5-b: the one-sided 0.95 lower bound of a Poisson mean from n events, chi2_0.05(2n) / 2 by Wilson-Hilferty (0 for n <= 0)."""
    if n <= 0:
        return 0.0
    nu = 2.0 * n
    q = 1 - 2 / (9 * nu) - TAIL_Z * math.sqrt(2 / (9 * nu))
    return max(0.0, nu * q ** 3 / 2)


def wilson_lower(x, n):
    """The one-sided 0.95 Wilson score lower bound of x / n (0 for n <= 0 or x <= 0)."""
    if n <= 0 or x <= 0:
        return 0.0
    p, z = x / n, TAIL_Z
    lo = (p + z * z / (2 * n) - z * math.sqrt(p * (1 - p) / n + z * z / (4 * n * n))) / (1 + z * z / n)
    return max(0.0, lo)


def tail_binomial_cdf(k, n, p):
    """P(X <= k), X ~ Binomial(n, p), summed in log space (0 for k < 0; 1 for k >= n or p <= 0; 0 for p >= 1), capped at 1."""
    if k < 0:
        return 0.0
    if k >= n or p <= 0:
        return 1.0
    if p >= 1:
        return 0.0
    lgn = math.lgamma(n + 1)
    c = 0.0
    for i in range(int(k) + 1):
        c += math.exp(lgn - math.lgamma(i + 1) - math.lgamma(n - i + 1) + i * math.log(p) + (n - i) * math.log1p(-p))
    return min(1.0, c)


def read_counts(obs):
    """(exercised_ops, affected calls) of one confirmation read's observations: affected = the sum of every observation except the
    signals TAIL_SIGNALS."""
    return obs.get('exercised_ops', 0), sum(v for k, v in obs.items() if k not in TAIL_SIGNALS)


def tail_verdict(n_pre, f_pre, pre_window_ns, tail_ns, max_inflight_ns, n_tail, k):
    """The AFTER_RESTORE_TAIL tail-label decision recomputed independently (gen-b delta-4 N5-a, rate-free): the tail_decision dict."""
    d = {'pre_count': n_pre, 'pre_failures': f_pre, 'pre_window_ns': pre_window_ns, 'tail_exercised': n_tail, 'alpha': TAIL_ALPHA,
         'min_pre_count': TAIL_MIN_PRE_COUNT, 'broken_cdf': 1.0, 'failure_lower_p': 0.0, 'rate_lower_per_s': 0.0, 'inflight_bound': 0}
    if pre_window_ns <= 0 or tail_ns <= 0 or max_inflight_ns <= 0 or f_pre < 0 or f_pre > n_pre or k < 0 or k > n_tail:
        d['verdict'] = TAIL_READ_FAILED
        return d
    d['rate_lower_per_s'] = poisson_lower(n_pre) / go_seconds(pre_window_ns)
    d['inflight_bound'] = int(math.ceil(d['rate_lower_per_s'] * go_seconds(max_inflight_ns)))
    if n_pre < TAIL_MIN_PRE_COUNT:
        d['verdict'] = PRE_COUNT_LOW
        return d
    d['failure_lower_p'] = wilson_lower(f_pre, n_pre)
    if d['failure_lower_p'] <= 0 or n_tail == 0:
        d['verdict'] = NOT_SEPARABLE
        return d
    d['broken_cdf'] = tail_binomial_cdf(k, n_tail, d['failure_lower_p'])
    if d['broken_cdf'] > TAIL_ALPHA:
        d['verdict'] = NOT_SEPARABLE
    elif k > d['inflight_bound']:
        d['verdict'] = ABOVE_IN_FLIGHT_BOUND
    else:
        d['verdict'] = IN_FLIGHT_ONLY
    return d


def go_seconds(ns):
    """Go time.Duration(ns).Seconds(): whole seconds plus the nanosecond remainder / 1e9 (truncated toward zero)."""
    sign = -1 if ns < 0 else 1
    sec, rem = divmod(abs(int(ns)), 1000000000)
    return sign * (float(sec) + float(rem) / 1e9)


def tail_float_eq(a, b):
    return abs(a - b) <= 1e-9 * max(1.0, abs(a), abs(b))


def cdf(n, k, p):
    """P(X <= k), X ~ Binomial(n, p) (plain ascending sum)."""
    if k < 0:
        return 0.0
    if k >= n:
        return 1.0
    t = 0.0
    for x in range(0, k + 1):
        t += _pmf(n, x, p)
    return min(1.0, t)


def tail(n, k, p):
    """P(X >= k), plain ascending sum (the binomial_upper decision rule's form)."""
    if k <= 0:
        return 1.0
    if k > n:
        return 0.0
    t = 0.0
    for x in range(k, n + 1):
        t += _pmf(n, x, p)
    return min(1.0, t)


def clopper_pearson_upper(kB, nB, g):
    """U(g): bisection on p over [kB / nB, 1], 100 iterations; cdf(nB, kB, mid) >= g keeps lo = mid; returns hi; 1 when kB = nB."""
    if kB >= nB:
        return 1.0
    lo, hi = kB / nB, 1.0
    for _ in range(100):
        mid = (lo + hi) / 2
        if cdf(nB, kB, mid) >= g:
            lo = mid
        else:
            hi = mid
    return hi


class UpperTest(object):
    """binomial_upper under the lead ruling: reject at level a iff tail(nw, kw, min(1, U(a/2) + d)) <= a/2 (null >= 1 never rejects)."""

    def __init__(self, kw, nw, kB, nB, d):
        self.kw, self.nw, self.kB, self.nB, self.d = kw, nw, kB, nB, d
        self._u = {}

    def u(self, g):
        if g not in self._u:
            self._u[g] = clopper_pearson_upper(self.kB, self.nB, g)
        return self._u[g]

    def null(self, a):
        return min(1.0, self.u(a / 2) + self.d)

    def reject(self, a):
        null = self.null(a)
        return null < 1 and tail(self.nw, self.kw, null) <= a / 2

    def p_value(self):
        """p* = bisection on a over [0, 1], 100 iterations (reject(mid) keeps hi = mid); 1 when reject(1) is false."""
        if not self.reject(1.0):
            return 1.0
        lo, hi = 0.0, 1.0
        for _ in range(100):
            mid = (lo + hi) / 2
            if self.reject(mid):
                hi = mid
            else:
                lo = mid
        return hi


def holm(pvalues, family_alpha, m=None):
    """{key: rejected} by Holm's step-down (rank r of m tested at family_alpha / (m - r + 1); the first failure stops)."""
    order = sorted(pvalues, key=lambda k: pvalues[k])
    m = m or len(order)
    out, going = {}, True
    for r, key in enumerate(order):
        going = going and pvalues[key] <= family_alpha / (m - r)
        out[key] = going
    return out


# ------------------------------------------------------------------ measurement helpers

class Measured(object):
    def __init__(self, v=0.0, n=0.0, k=0.0, base=0.0, why='', extra=None):
        self.v, self.n, self.k, self.base, self.why, self.extra = v, n, k, base, why, extra or {}
        self.k_b = self.n_b = 0.0


def _miss(why):
    return Measured(why=why)


def _sel(ctx, kind, **extra):
    s = M._sel(ctx, kind)
    s.update(extra)
    return s


def count(ss, w):
    v, ok, why = prom.sum_increase(ss, w)
    return (v, '') if ok else (0.0, why)


def cover(ctx, ss, what, *wins):
    if not ss:
        return what + ': no series'
    for w in wins:
        ok, why = prom.coverage(ss, w, ctx.telemetry['min_samples'], ctx.telemetry['max_gap_seconds'])
        if not ok:
            return what + ': ' + why
    return ''


def inner_increase(s, w):
    """(increase between the first and last samples inside w, ok, reset): ok is False with fewer than 2 samples inside."""
    vals = [v for t, v in zip(s.t, s.v) if w[0] <= t <= w[1]]
    reset = any(b < a for a, b in zip(vals, vals[1:]))
    if len(vals) < 2:
        return 0.0, False, reset
    return vals[-1] - vals[0], True, reset


def window_increase(s, w):
    """Compatibility form of inner_increase: the increase, None (< 2 samples) or 'reset'."""
    inc, ok, reset = inner_increase(s, w)
    return 'reset' if reset else (inc if ok else None)


def instants(ss, w):
    return sorted({t for s in ss for t in s.t if w[0] <= t <= w[1]})


def ls_slope(ss, w):
    """Least-squares slope (per second) of the per-instant sum of ss over the sample instants in w, and the instant count."""
    tot = {}
    for s in ss:
        for t, v in zip(s.t, s.v):
            if w[0] <= t <= w[1]:
                tot[t] = tot.get(t, 0.0) + v
    n = len(tot)
    if n < 2:
        return 0.0, n
    mt = math.fsum(tot) / n
    mv = math.fsum(tot.values()) / n
    sxx = math.fsum((t - mt) ** 2 for t in tot)
    if sxx == 0:
        return 0.0, n
    return math.fsum((t - mt) * (v - mv) for t, v in tot.items()) / sxx, n


def _proportion(ss, key, good, w):
    total, why = count(ss, w)
    if why:
        return None, why
    if not (total > 0):
        return None, 'no event in the window'
    bad = [s for s in ss if not good(s.labels.get(key, ''))]
    k = 0.0
    if bad:
        v, ok, why = prom.sum_increase(bad, w)
        if ok:
            k = v
        elif why != 'no series':
            return None, why
    return (k / total, total, k), ''


def _inner_counts(ss, w, bad):
    n = k = 0.0
    for s in ss:
        inc, ok, reset = inner_increase(s, w)
        if reset:
            return None, 'counter reset in %s' % prom._fmt_labels(s.labels)
        if ok:
            n += inc
            if bad(s):
                k += inc
    return (n, k), ''


def target_series(ctx):
    """Every http_requests_total series of the target (I10 1.6: no endpoint filter)."""
    return ctx.x.sel('http_requests_total', _sel(ctx, 'target'))


def non2xx_counts(ctx, w):
    """((k non-2xx, n all), why): the target's requests counted between the scrape instants inside w."""
    nk, why = _inner_counts(target_series(ctx), w, lambda s: not s.labels.get('status', '').startswith('2'))
    if why:
        return None, why
    if not (nk[0] > 0):
        return None, "no request between the window's scrape instants"
    return (nk[1], nk[0]), ''


def _hist_fraction(ss, w, le):
    """(fraction of observations above le, all) over w, from the +Inf and the le bucket series (Q01 increase)."""
    at = [s for s in ss if s.labels.get('le') != '+Inf' and prom._le_of(s) == le]
    inf = [s for s in ss if s.labels.get('le') == '+Inf']
    if not at:
        return None, '%g s is not a bucket bound of the duration histogram (histogram resolution)' % le
    total, w1 = count(inf, w)
    below, w2 = count(at, w)
    if w1 or w2:
        return None, (w1 + ' ' + w2).strip()
    if not (total > 0):
        return None, 'no observation in the window'
    return ((total - below) / total, total), ''


def _world(ctx):
    return worldcfg.configs(ctx.stage_dir, ctx.episode_id, ctx.read)


def _both(ss, B, w):
    nb, w1 = count(ss, B)
    nw, w2 = count(ss, w)
    if w1 or w2:
        return 0.0, (w1 + ' ' + w2).strip()
    return min(nb, nw), ''


# ------------------------------------------------------------------ the metrics (value v, sufficiency n, proportion k / base)

def measure(ctx, c, B, w, after, gw):
    name, chk = c['metric'], c['check']
    x = ctx.x
    t, slot, queue = _sel(ctx, 'target'), _sel(ctx, 'slot'), _sel(ctx, 'queue')
    need_slot = '' if ctx.target_slot else 'the target has no slot'

    if name in ('target_http_p95_delta_s', 'target_non2xx_ratio_delta', 'ns_non2xx_ratio_delta', 'slot_op_rate_ratio',
                'slot_datastore_p95_delta_s', 'slot_queue_depth_growth', 'target_pod_replaced'):
        v, why = M.get(name, 'arena.d9.q01.v2').compute(ctx, B, w, after, gw)
        if name == 'target_pod_replaced':
            before = x.pods_reporting(ctx.target_service, B)
            later = float(sum(len(instants([s], after)) for s in x.pods_of(ctx.target_service) if s.labels.get('pod', '') not in before))
            return Measured(v=v, n=1.0, why=why, extra={'replacement_samples': later, 'scrape_step_s': x.step})
        if why:
            return _miss(why)
        if name == 'slot_queue_depth_growth':
            return Measured(v=v, n=float(len(instants(x.sel('queue_depth', queue), gw))))
        basis = {'target_http_p95_delta_s': ('http_request_duration_seconds_bucket', dict(t, le='+Inf')),
                 'target_non2xx_ratio_delta': ('http_requests_total', t), 'ns_non2xx_ratio_delta': ('http_requests_total', {}),
                 'slot_op_rate_ratio': ('datastore_ops_total', slot),
                 'slot_datastore_p95_delta_s': ('datastore_duration_seconds_bucket', dict(slot, le='+Inf'))}[name]
        n, why = _both(x.sel(*basis), B, w)
        return Measured(v=v, n=n, why=why)

    if name == 'target_readiness_gap_s':
        return _readiness_gap(ctx, B, after)

    if name == 'gate_a_departure':
        return _miss(GATE_A_UNSPECIFIED)

    if name in ('target_http_p95_ratio', 'ns_http_p95_rel_delta'):
        sel = t if name == 'target_http_p95_ratio' else {}
        why = cover(ctx, x.sel('http_request_duration_seconds_bucket', sel), 'http_request_duration_seconds_bucket', B, w)
        if why:
            return _miss(why)
        b, why = x.quantile(0.95, 'http_request_duration_seconds_bucket', sel, B)
        if why:
            return _miss('baseline: ' + why)
        if not (b > 0):
            return _miss('baseline: p95 is 0')
        v, why = x.quantile(0.95, 'http_request_duration_seconds_bucket', sel, w)
        if why:
            return _miss(why)
        n, why = _both(x.sel('http_request_duration_seconds_bucket', dict(sel, le='+Inf')), B, w)
        return Measured(v=v / b if name == 'target_http_p95_ratio' else (v - b) / b, n=n, why=why)

    if name in ('target_non2xx_exact_binomial', 'binomial_fraction_consistency'):
        why = cover(ctx, target_series(ctx), 'http_requests_total', B, w)
        if why:
            return _miss(why)
        cb, why = non2xx_counts(ctx, B)
        if why:
            return _miss('baseline: ' + why)
        cw, why = non2xx_counts(ctx, w)
        if why:
            return _miss(why)
        r = Measured(v=cw[0] / cw[1], n=cw[1], k=cw[0], base=cb[0] / cb[1])
        r.k_b, r.n_b = cb[0], cb[1]
        return r

    if name in ('caller_visible_error_ratio_delta', 'downstream_retry_fraction'):
        try:
            edges = worldcfg.edges_into(_world(ctx), ctx.target_service)
        except worldcfg.WorldError as e:
            return _miss(str(e))
        metric = 'downstream_calls_total' if name == 'caller_visible_error_ratio_delta' else 'downstream_attempts_total'
        ss = [s for svc, cs in edges for s in x.sel(metric, {'service': svc, 'call_slot': cs})]
        if name == 'caller_visible_error_ratio_delta':
            why = cover(ctx, ss, metric + ' on the edges into the target', B, w)
            if why:
                return _miss(why)
            out = []
            for label, win in (('baseline: ', B), ('', w)):
                nk, why = _inner_counts(ss, win, lambda s: s.labels.get('outcome', '') != 'ok')
                if why:
                    return _miss(label + why)
                if not (nk[0] > 0):
                    return _miss(label + "no edge call between the window's scrape instants")
                out.append(nk)
            (nb, kb), (nw, kw) = out
            return Measured(v=kw / nw - kb / nb, n=min(nb, nw), extra={'edges': float(len(edges))})
        why = cover(ctx, ss, metric + ' on the edges into the target', w)
        if why:
            return _miss(why)
        r, why = _proportion(ss, 'attempt', lambda a: a != 'retry', w)
        if why:
            return _miss(why)
        return Measured(v=r[0], n=r[1])

    if name == 'ns_internal_http_rate_ratio':
        try:
            front = worldcfg.front_door(_world(ctx))
        except worldcfg.WorldError as e:
            return _miss(str(e))
        ss = [s for s in x.sel('http_requests_total', {}) if s.labels.get('service', '') != front]
        why = cover(ctx, ss, 'internal http_requests_total', B, w)
        if why:
            return _miss(why)
        cb, w1 = count(ss, B)
        cw, w2 = count(ss, w)
        if w1 or w2:
            return _miss((w1 + ' ' + w2).strip())
        if not (cb > 0):
            return _miss('baseline: no internal request')
        return Measured(v=(cw / (w[1] - w[0])) / (cb / (B[1] - B[0])), n=min(cb, cw))

    if name in ('slot_lock_wait_fraction', 'slot_datastore_slow_fraction', 'latency_exceedance_fraction'):
        if name != 'latency_exceedance_fraction' and need_slot:
            return _miss(need_slot)
        if name == 'latency_exceedance_fraction':
            metric, hist, le = 'http_request_duration_seconds_bucket', x.sel('http_request_duration_seconds_bucket', t), chk.get('threshold_s')
        else:
            metric, hist = 'datastore_duration_seconds_bucket', x.sel('datastore_duration_seconds_bucket', slot)
            le = None if name == 'slot_lock_wait_fraction' else chk.get('slow_threshold_s')
        why = cover(ctx, hist, metric, B, w)
        if why:
            return _miss(why)
        if name == 'slot_lock_wait_fraction':
            # I10 1.5: the first planned bound >= 0.25 s among the slot histogram's finite bounds; none in [0.25, 1.0) s: TELEMETRY
            le = i10.lock_wait_bound_s([b for b in (prom._le_of(s) for s in hist) if b is not None and not math.isinf(b)])
            if le is None:
                return _miss('TELEMETRY: no histogram bound of the slot lies in [0.25, 1.0) s (slot_lock_wait_fraction is not measurable)')
        if le is None:
            return _miss('the check states no threshold')
        fb, why = _hist_fraction(hist, B, le)
        if why:
            return _miss('baseline: ' + why)
        fw, why = _hist_fraction(hist, w, le)
        if why:
            return _miss(why)
        return Measured(v=fw[0] - fb[0], n=min(fb[1], fw[1]))

    if name == 'slot_lock_timeout_rate':
        if need_slot:
            return _miss(need_slot)
        ops = x.sel('datastore_ops_total', slot)
        why = cover(ctx, ops, 'datastore_ops_total', B, w)
        if why:
            return _miss(why)
        n, why = _both(ops, B, w)
        if why:
            return _miss(why)
        to = x.sel('datastore_ops_total', dict(slot, outcome='timeout'))   # 55P03 at lock_timeout_ms -> outcome timeout

        def rate(win):
            v, ok, _ = prom.sum_increase(to, win)
            return v / (win[1] - win[0]) if ok else 0.0
        return Measured(v=rate(w) - rate(B), n=n)

    if name in ('slot_queue_growth_rate', 'slot_queue_arrival_rate'):
        if need_slot:
            return _miss(need_slot)
        depth = x.sel('queue_depth', queue)
        why = cover(ctx, depth, 'queue_depth', w)
        if why:
            return _miss(why)
        slope, pts = ls_slope(depth, w)
        if pts < 2:
            return _miss('queue_depth: fewer than 2 sample instants in the window')
        if name == 'slot_queue_growth_rate':
            return Measured(v=slope, n=float(pts))
        cons = x.sel('queue_consume_duration_seconds_count', queue)
        why = cover(ctx, cons, 'queue_consume_duration_seconds_count', w)
        if why:
            return _miss(why)
        cw, why = count(cons, w)
        if why:
            return _miss('queue_consume_duration_seconds_count: ' + why)
        return Measured(v=slope + cw / (w[1] - w[0]), n=cw)

    if name in ('slot_queue_consume_rate_ratio', 'slot_queue_handler_mean_s'):
        if need_slot:
            return _miss(need_slot)
        cons = x.sel('queue_consume_duration_seconds_count', queue)
        why = cover(ctx, cons, 'queue_consume_duration_seconds_count', B, w)
        if why:
            return _miss(why)
        cb, w1 = count(cons, B)
        cw, w2 = count(cons, w)
        if w1 or w2:
            return _miss((w1 + ' ' + w2).strip())
        if not (cb > 0) or (not (cw > 0) and name == 'slot_queue_handler_mean_s'):
            return _miss('no consumed message in the baseline or the window')
        if name == 'slot_queue_consume_rate_ratio':
            return Measured(v=(cw / (w[1] - w[0])) / (cb / (B[1] - B[0])), n=min(cb, cw))
        sums = x.sel('queue_consume_duration_seconds_sum', queue)
        sb, w1 = count(sums, B)
        sw, w2 = count(sums, w)
        if w1 or w2:
            return _miss((w1 + ' ' + w2).strip())
        return Measured(v=sw / cw - sb / cb, n=min(cb, cw))

    if name == 'baseline_non2xx_level':
        ss = x.sel('http_requests_total', {})
        why = cover(ctx, ss, 'http_requests_total', B)
        if why:
            return _miss(why)
        r, why = _proportion(ss, 'status', lambda s: s.startswith('2'), B)
        if why:
            return _miss('baseline: ' + why)
        return Measured(v=r[0], n=r[1])

    if name == 'baseline_queue_level':
        if need_slot:
            return _miss(need_slot)
        depth = x.sel('queue_depth', queue)
        why = cover(ctx, depth, 'queue_depth', B)
        if why:
            return _miss(why)
        return Measured(v=x.gauge_max('queue_depth', queue, B)[0], n=float(len(instants(depth, B))))

    if name == 'ns_request_rate':
        ss = x.sel('http_requests_total', {})
        why = cover(ctx, ss, 'http_requests_total', w)
        if why:
            return _miss(why)
        n, why = count(ss, w)
        if why:
            return _miss(why)
        return Measured(v=n / (w[1] - w[0]), n=n)

    if name == 'queue_arrival_count':
        if need_slot:
            return _miss(need_slot)
        depth, cons = x.sel('queue_depth', queue), x.sel('queue_consume_duration_seconds_count', queue)
        why = cover(ctx, depth, 'queue_depth', w) or cover(ctx, cons, 'queue_consume_duration_seconds_count', w)
        if why:
            return _miss(why)
        ts = instants(depth, w)

        def at(tt):
            return math.fsum(v for s in depth for st, v in zip(s.t, s.v) if st == tt)
        cw, why = count(cons, w)
        if why:
            return _miss('queue_consume_duration_seconds_count: ' + why)
        arr = at(ts[-1]) - at(ts[0]) + cw
        return Measured(v=arr, n=arr)

    if name == 'queue_redelivered_total':
        if need_slot:
            return _miss(need_slot)
        ss = x.sel('queue_redelivered_total', queue)
        why = cover(ctx, ss, 'queue_redelivered_total', B, w)
        if why:
            return _miss(why)
        cb, w1 = count(ss, B)
        cw, w2 = count(ss, w)
        if w1 or w2:
            return _miss((w1 + ' ' + w2).strip())
        cons, _ = count(x.sel('queue_consume_duration_seconds_count', queue), w)   # the deliveries the redeliveries are among
        return Measured(v=cw - cb, n=cons)

    if name in ('kafka_offset_lag_growth', 'kafka_position_advance'):
        if need_slot:
            return _miss(need_slot)
        off = x.sel('queue_kafka_partition_offset', queue)
        why = cover(ctx, off, 'queue_kafka_partition_offset', B, w)
        if why:
            return _miss(why)
        if name == 'kafka_offset_lag_growth':
            def sum_at(kind_, win):
                out = {}
                for s in off:
                    if s.labels.get('offset') == kind_:
                        for tt, v in zip(s.t, s.v):
                            if win[0] <= tt <= win[1]:
                                out[tt] = out.get(tt, 0.0) + v
                return out

            def max_lag(win):
                end, pos = sum_at('log_end', win), sum_at('position', win)   # I10 1.4: lag = log_end - position
                lags = [e - pos[tt] for tt, e in end.items() if tt in pos]
                return (max(lags), float(len(lags))) if lags else (None, 0.0)
            lb, _ = max_lag(B)
            if lb is None:
                return _miss('baseline: no instant with both log_end and position offsets')
            lw, nw = max_lag(w)
            if lw is None:
                return _miss('no instant with both log_end and position offsets')
            return Measured(v=lw - lb, n=nw)
        pos = [s for s in off if s.labels.get('offset') == 'position']
        ab, w1 = count(pos, B)
        aw, w2 = count(pos, w)
        if w1 or w2:
            return _miss((w1 + ' ' + w2).strip())
        if not (ab > 0):
            return _miss('baseline: the consumer position did not advance')
        return Measured(v=aw / ab, n=min(ab, aw))

    return _miss('unknown metric')


def _readiness_gap(ctx, B, after):
    """Last up == 1 instant of a baseline pod that never reports after, to the first up == 1 instant of a pod that is not a
    baseline pod (scrape-step resolution); n = 1 replacement event, 0 when none."""
    x = ctx.x
    pods = x.pods_of(ctx.target_service)
    if not pods:
        return _miss("up: no series of the target's pods")
    before, later = x.pods_reporting(ctx.target_service, B), x.pods_reporting(ctx.target_service, after)
    last_up, first_up = -math.inf, math.inf
    replaced = replacement = False
    for s in pods:
        p = s.labels.get('pod', '')
        if p in before and p not in later:
            replaced = True
            last_up = max([last_up] + [tt for tt, v in zip(s.t, s.v) if tt <= after[1] and v >= 1])
        elif p not in before:
            ups = [tt for tt, v in zip(s.t, s.v) if B[0] <= tt <= after[1] and v >= 1]
            if ups:
                replacement = True
                first_up = min([first_up] + ups)
    if not replaced or not replacement:
        return Measured(v=0.0, n=0.0)
    if first_up < last_up:
        return _miss("the replacement was Ready before the replaced pod's last Ready report (overlap: no gap is measurable)")
    gap_scrapes = sum(1 for tt in instants(pods, (last_up, first_up)) if last_up < tt < first_up)
    return Measured(v=first_up - last_up, n=1.0, extra={'gap_scrapes': float(gap_scrapes), 'scrape_step_s': x.step})


CONSISTENCY_METRICS = set()   # further names mapped onto a proportion metric (register_consistency_metric)
_ALIAS = {}


def register_consistency_metric(name, base='binomial_fraction_consistency'):
    """Map a further consistency name onto an implemented proportion metric (judged by binomial_band / binomial_two_sided)."""
    if SPEC.get(base, (None,))[0] != PROPORTION:
        raise ValueError('%s is not a proportion metric' % base)
    SPEC[name] = SPEC[base]
    CONSISTENCY_METRICS.add(name)
    _ALIAS[name] = base


def implemented():
    return sorted(n for n in SPEC if n in i10.CATALOGUE)


def not_implemented():
    """I10 names this evaluator refuses: the compound_only metrics only (judged by the compound evaluator)."""
    return sorted(set(i10.CATALOGUE) - set(SPEC))


def rank_class(rule):
    """'bonferroni' | 'holm' | None (refused): the exact, non-empty enum rank_rule bonferroni | holm_stepdown ('' / None refused)."""
    return {'bonferroni': 'bonferroni', 'holm_stepdown': 'holm'}.get(rule)


def kind(metric):
    return SPEC.get(metric, (None, None))[0]


# ------------------------------------------------------------------ record validation (v4 members)

def _excludes_no_change(c):
    chk = c['check'] or {}
    k = kind(c['metric'])
    if k == RATIO:
        return (c['op'] == '>=' and c['value'] > 1) or (c['op'] == '<=' and c['value'] < 1)
    if k == EVENT:
        return c['op'] == '>=' and c['value'] > 0
    if k == PROPORTION:
        if chk.get('test') == 'binomial_band' and chk.get('p0') is not None:
            return chk['p0'] - c['value'] > 0
        if chk.get('test') == 'binomial_upper':
            return c['op'] == '>=' and c['value'] >= 0
        return c['op'] == '>=' and c['value'] > 0
    if k == DELTA:
        return (c['op'] == '>=' and c['value'] > 0) or (c['op'] == '<=' and c['value'] < 0)
    return False   # LEVEL: never excludes no change on its own


def validate_extra(t):
    why = []
    sh, dv, ra = t.get('shape'), t.get('derivation'), t.get('recovery_anchor')
    if sh is None:
        why.append('shape is required by %s' % CONTRACT_V4)
    elif not SHAPE_RE.match(sh['scenario_shape']):
        why.append('shape.scenario_shape %r is not E<n>' % sh['scenario_shape'])
    elif sh['fault_count'] != 1:
        why.append('shape.fault_count %r: only single-fault episodes are judged here (a compound has its own evaluator)' % sh['fault_count'])
    if dv is None:
        why.append('derivation is required by %s' % CONTRACT_V4)
    else:
        if not SHA_RE.match(dv['derivation_sha256']) or not SHA_RE.match(dv['policy_sha256']):
            why.append('derivation.derivation_sha256 and policy_sha256 must be sha256 hex')
        try:
            if gojson.GoTime.parse(dv['frozen_at']).is_zero():
                raise gojson.DecodeError('zero')
        except gojson.DecodeError:
            why.append('derivation.frozen_at %r is not an RFC 3339 instant' % dv['frozen_at'])
    if ra is not None and (ra['mode'] != AFTER_RESTORE_TAIL or not 1 <= ra['tail_s'] <= 300):
        why.append('recovery_anchor: mode %s with tail_s in [1, 300]' % AFTER_RESTORE_TAIL)
    elif ra is not None and (ra.get('max_inflight_s') is not None) != bool(ra.get('max_inflight_provenance')):
        why.append('recovery_anchor.max_inflight_s and max_inflight_provenance go together (I5 1.6)')
    elif ra is not None and ra.get('max_inflight_s') is not None and (not 0 < ra['max_inflight_s'] <= 300 or ra['tail_s'] > ra['max_inflight_s']):
        why.append('recovery_anchor.max_inflight_s must be in (0, 300] and >= tail_s')
    elif ra is not None and ra.get('max_inflight_s') is not None and ra['max_inflight_provenance'] not in ('MEASURED', 'DECLARED', 'ESTIMATE'):
        why.append('recovery_anchor.max_inflight_provenance %r, want MEASURED, DECLARED or ESTIMATE' % ra['max_inflight_provenance'])
    if not SHA_RE.match(t.get('content_sha256') or ''):
        why.append('content_sha256: a %s record is stamped (common.stamp)' % CONTRACT_V4)
    elif t.get('_content_ok') is False:
        why.append('content_sha256 does not match the record (common.stamp)')
    seen, fams = set(), {}
    groups = [(fid, grp, cs) for fid in sorted(t['families']) for grp, cs in (('effect', t['families'][fid]['effect']),
                                                                              ('recovery', t['families'][fid]['recovery']))]
    groups.append((None, 'guard_checks', t.get('guard_checks') or []))
    groups.append((None, 'stationarity_checks', t.get('stationarity_checks') or []))
    for fid, grp, cs in groups:
        if True:
            for i, c in enumerate(cs):
                at = ('families.%s.%s[%d]' % (fid, grp, i)) if fid is not None else '%s[%d]' % (grp, i)
                chk, metric = c['check'], c['metric']
                if chk is not None:
                    guard, on_fail, role = chk.get('guard') is True, chk.get('on_fail') or 'REJECT', chk.get('role') or ''
                    if chk.get('on_fail') not in ('', 'REJECT', 'INCONCLUSIVE'):
                        why.append('%s.check.on_fail %r, want REJECT or INCONCLUSIVE' % (at, chk.get('on_fail')))
                    elif on_fail == 'INCONCLUSIVE' and not guard:
                        why.append('%s.check: on_fail INCONCLUSIVE is allowed only on a guard check' % at)
                    if grp != 'guard_checks' and guard:
                        why.append('%s.check.guard: a %s criterion is never a guard (guards live in guard_checks)' % (at, grp))
                    if grp == 'guard_checks' and not (guard and on_fail == 'INCONCLUSIVE' and metric in GUARD_METRICS):
                        why.append('%s: a guard_checks entry is a guard (guard true, on_fail INCONCLUSIVE) on %s' % (at, '/'.join(GUARD_METRICS)))
                    elif grp == 'guard_checks' and gate_line_problem(c):
                        why.append('%s: a gate_a_departure guard pins gate_a_departure.v1 in tolerance_ref, with criterion <= z_crit '
                                   '(10 significant digits): %s' % (at, gate_line_problem(c)))
                    if grp != 'guard_checks' and metric in GUARD_METRICS:
                        why.append('%s: %s is judged only by a guard_checks entry' % (at, metric))
                    if grp != 'stationarity_checks' and role:
                        why.append('%s.check.role is a stationarity_checks field' % at)
                    elif grp == 'stationarity_checks':
                        if role not in STATIONARITY_ROLES:
                            why.append('%s.check.role %r, want baseline or stationarity' % (at, role))
                        elif role == 'baseline' and metric not in STATIONARITY_BASELINE_METRICS:
                            why.append('%s: a role baseline check judges an I10 baseline-level metric (%s), not %s' % (
                                at, ' / '.join(STATIONARITY_BASELINE_METRICS), metric))
                        elif role == 'stationarity' and (kind(metric) not in (DELTA, RATIO) or metric not in i10.CATALOGUE):
                            why.append('%s: a role stationarity check judges an I10 delta / ratio metric (P against B), not %s' % (at, metric))
                        if chk['test'] != 'threshold':
                            why.append('%s: a stationarity_checks entry is a threshold check (test %r is not supported yet)' % (at, chk['test']))
                if metric in COMPOUND_ONLY:
                    why.append('%s: %s is an I10 compound_only metric (judged by the compound evaluator)' % (at, metric))
                elif metric not in SPEC:
                    why.append('%s: metric %r is not in the I10 metric catalogue' % (at, metric))
                if chk is None:
                    why.append('%s: check is required by %s' % (at, CONTRACT_V4))
                    continue
                if not CHECK_ID_RE.match(chk['id']) or chk['id'] in seen:
                    why.append('%s.check.id %r is not a unique id' % (at, chk['id']))
                seen.add(chk['id'])
                if not chk['h0'].strip() or not chk['h1'].strip():
                    why.append('%s.check.h0 and h1 must be stated' % at)
                test = chk['test']
                if chk['direction'] not in ('increase', 'decrease'):
                    why.append('%s.check.direction %r' % (at, chk['direction']))
                elif fid is not None and test not in ('binomial_band', 'binomial_two_sided') and {'increase': '>=', 'decrease': '<='}[chk['direction']] != c['op']:
                    why.append('%s: direction %s contradicts op %s' % (at, chk['direction'], c['op']))
                a = chk['alpha_allocated']
                if not CHECK_ID_RE.match(a['holm_family'] or ' '):
                    why.append('%s.check.alpha_allocated.holm_family %r' % (at, a['holm_family']))
                elif not (0 < a['family_alpha'] <= 0.5) or a['m'] < 1:
                    why.append('%s.check.alpha_allocated: family_alpha in (0, 0.5] and m >= 1' % at)
                elif abs(a['design_alpha'] - a['family_alpha'] / a['m']) > 1e-12 * a['family_alpha']:
                    why.append('%s.check.alpha_allocated.design_alpha is not family_alpha / m' % at)
                else:
                    cls = rank_class(a.get('rank_rule'))
                    if cls is None:
                        why.append('%s.check.alpha_allocated.rank_rule %r is not bonferroni or holm_stepdown' % (at, a.get('rank_rule')))
                    g = fams.setdefault(a['holm_family'], {'alpha': a['family_alpha'], 'm': a['m'], 'tests': [], 'classes': set()})
                    if (g['alpha'], g['m']) != (a['family_alpha'], a['m']):
                        why.append('%s: holm_family %s states another family_alpha / m' % (at, a['holm_family']))
                    g['tests'].append(test)
                    g['classes'].add(cls)
                if chk['n_effective_inflation'] is not None and not chk['n_effective_inflation'] >= 1:
                    why.append('%s.check.n_effective_inflation must be >= 1' % at)
                nr = chk['n_required']
                if nr['value'] < 1 or nr['unit'] not in N_UNITS:
                    why.append('%s.check.n_required: value >= 1 and an I4 unit' % at)
                elif metric in SPEC and nr['unit'] != SPEC[metric][1]:
                    why.append('%s.check.n_required.unit %s, %s counts %s' % (at, nr['unit'], metric, SPEC[metric][1]))
                if test not in ('binomial_band', 'binomial_two_sided') and chk['p0'] is not None:
                    why.append('%s.check.p0 is a binomial_band / binomial_two_sided field' % at)
                if (metric == 'latency_exceedance_fraction') != (chk.get('threshold_s') is not None):
                    why.append('%s: check.threshold_s is required by, and only by, latency_exceedance_fraction' % at)
                elif chk.get('threshold_s') is not None and not chk['threshold_s'] > 0:
                    why.append('%s: check.threshold_s must be > 0' % at)
                if (metric == 'slot_datastore_slow_fraction') != (chk.get('slow_threshold_s') is not None):
                    why.append('%s: check.slow_threshold_s is required by, and only by, slot_datastore_slow_fraction' % at)
                elif chk.get('slow_threshold_s') is not None and not chk['slow_threshold_s'] > 0:
                    why.append('%s: check.slow_threshold_s must be > 0' % at)
                prop = kind(metric) == PROPORTION
                if test == 'threshold':
                    pass
                elif test == 'binomial_band':
                    if not prop:
                        why.append('%s: binomial_band needs a proportion metric' % at)
                    if c['op'] != '<=' or not 0 < c['value'] < 1:
                        why.append('%s: binomial_band is |k/n - p0| <= tolerance (op <=, 0 < tolerance < 1)' % at)
                    if chk['p0'] is None or not 0 <= chk['p0'] < 1:
                        why.append('%s: binomial_band needs check.p0 in [0, 1)' % at)
                elif test == 'binomial_two_sided':
                    if not prop:
                        why.append('%s: binomial_two_sided needs a proportion metric' % at)
                    if metric == 'binomial_fraction_consistency':
                        if chk.get('error_ppm') is None or not 0 <= chk['error_ppm'] < 1e6 or chk['p0'] is not None:
                            why.append('%s: binomial_two_sided on binomial_fraction_consistency needs check.error_ppm in [0, 1e6) and no check.p0 '
                                       '(expected = p + (1 - p) x baseline)' % at)
                    elif chk['p0'] is None or not 0 <= chk['p0'] < 1:
                        why.append('%s: binomial_two_sided needs check.p0 in [0, 1)' % at)
                elif test == 'binomial_upper':
                    if not prop:
                        why.append('%s: binomial_upper needs a proportion metric' % at)
                    if c['op'] != '>=' or not 0 <= c['value'] < 1:
                        why.append('%s: binomial_upper tests H0: p <= p_baseline + value (op >=, 0 <= value < 1)' % at)
                else:
                    why.append('%s.check.test %r' % (at, test))
                hr = chk.get('histogram_resolution')
                if hr is None:
                    why.append('%s.check.histogram_resolution {applies, bounds_s} is required (= the contract check\'s)' % at)
                elif metric in i10.CATALOGUE and bool(hr['applies']) != bool(i10.CATALOGUE[metric]['histogram']):
                    why.append('%s.check.histogram_resolution.applies must be %s for %s' % (at, i10.CATALOGUE[metric]['histogram'], metric))
                elif hr['applies'] and not hr['bounds_s']:
                    why.append('%s.check.histogram_resolution: a histogram check states its bounds_s' % at)
                ni = chk.get('non_inferiority')
                if ni is not None:
                    if test != 'threshold':
                        why.append('%s: check.non_inferiority applies to threshold checks only' % at)
                    if not 0 < ni['rho'] <= 1:
                        why.append('%s: check.non_inferiority.rho must lie in (0, 1]' % at)
                    if not math.isfinite(ni['nominal']):
                        why.append('%s: check.non_inferiority.nominal must be finite' % at)
                    if abs(ni['bar'] - c['value']) > 1e-12 * abs(c['value']):
                        why.append('%s: check.non_inferiority.bar %r is not the criterion value %r' % (at, ni['bar'], c['value']))
                if (chk.get('error_ppm') is not None) != (metric == 'binomial_fraction_consistency' and test == 'binomial_two_sided'):
                    why.append('%s: check.error_ppm is binomial_fraction_consistency\'s binomial_two_sided field only' % at)
                if metric in ('target_pod_replaced', 'target_readiness_gap_s') and nr['value'] != 1:
                    why.append('%s: %s counts the replacement event; n_required.value must be 1' % (at, metric))
        if grp == 'effect' and cs and not any(_excludes_no_change(c) for c in cs if c['check'] is not None):
            why.append('families.%s: no effect criterion excludes the no-change value' % fid)
    for g, v in sorted(fams.items()):
        if len(v['tests']) > v['m']:
            why.append('holm_family %s: %d checks in the record, m = %d' % (g, len(v['tests']), v['m']))
        if len(v['classes']) > 1:
            why.append('holm_family %s: its checks state different rank rules %s' % (g, sorted(c or 'refused' for c in v['classes'])))
        elif v['classes'] == {'holm'} and not (len(v['tests']) == v['m'] and all(x == 'binomial_upper' for x in v['tests'])):
            why.append('holm_family %s: a holm rank rule needs all m = %d checks binomial_upper in the record (%s)' % (g, v['m'], v['tests']))
    return why


# ------------------------------------------------------------------ judging the criteria

HIST_SELECTION = {'target_http_p95_delta_s': ('http_request_duration_seconds_bucket', 'target'),
                  'target_http_p95_ratio': ('http_request_duration_seconds_bucket', 'target'),
                  'latency_exceedance_fraction': ('http_request_duration_seconds_bucket', 'target'),
                  'ns_http_p95_rel_delta': ('http_request_duration_seconds_bucket', 'ns'),
                  'slot_datastore_p95_delta_s': ('datastore_duration_seconds_bucket', 'slot'),
                  'slot_lock_wait_fraction': ('datastore_duration_seconds_bucket', 'slot'),
                  'slot_datastore_slow_fraction': ('datastore_duration_seconds_bucket', 'slot')}
QUANTILE_METRICS = ('target_http_p95_delta_s', 'slot_datastore_p95_delta_s', 'target_http_p95_ratio', 'ns_http_p95_rel_delta')


def quantile_bucket(ss, w, q=0.95):
    """(lo, hi) of the bucket holding the q-quantile estimate over w (first bucket lo = 0), or None."""
    by, why = prom.bucket_increases(ss, w)
    if why or not by or math.inf not in by or not (by[math.inf] > 0):
        return None
    rank, lo = q * by[math.inf], 0.0
    for le in sorted(by):
        if by[le] >= rank:
            return None if math.isinf(le) else (lo, le)
        lo = le
    return None


def _resolution(ctx, c, chk, B, w, m, vals):
    """M-1: '' when the histogram resolution holds or does not apply, else the MISSING detail (HISTOGRAM_RESOLUTION: ...)."""
    hr = chk.get('histogram_resolution') or {}
    if not hr.get('applies'):
        return ''
    metric = _ALIAS.get(c['metric'], c['metric'])
    if metric not in HIST_SELECTION:
        return 'HISTOGRAM_RESOLUTION: %s has no histogram selection' % metric
    name, kind_ = HIST_SELECTION[metric]
    ss = ctx.x.sel(name, _sel(ctx, kind_))
    got = sorted({b for b in (prom._le_of(s) for s in ss) if b is not None and not math.isinf(b)})
    want = sorted(hr.get('bounds_s') or [])
    if len(got) != len(want) or any(abs(a - b) > 1e-9 for a, b in zip(got, want)):
        return 'HISTOGRAM_RESOLUTION: the stage buckets %s are not the contract bounds_s %s' % (got, want)
    if metric not in QUANTILE_METRICS:
        return ''
    bb, bw = quantile_bucket(ss, B), quantile_bucket(ss, w)
    if bb is None or bw is None:
        return 'HISTOGRAM_RESOLUTION: the p95 estimate has no finite bucket'
    wb, ws = bb[1] - bb[0], bw[1] - bw[0]
    vals['bucket_width_baseline_s'], vals['bucket_width_window_s'] = wb, ws
    cval = c['value']
    if metric in ('target_http_p95_delta_s', 'slot_datastore_p95_delta_s'):
        unresolved = abs(m.v - cval) < wb + ws
    else:
        qb, _ = ctx.x.quantile(0.95, name, _sel(ctx, kind_), B)
        qw, _ = ctx.x.quantile(0.95, name, _sel(ctx, kind_), w)
        f = cval if metric == 'target_http_p95_ratio' else 1 + cval
        unresolved = abs(qw - f * qb) < ws + f * wb
    if unresolved:
        return 'HISTOGRAM_RESOLUTION: the criterion %g lies within the bucket widths (baseline %g s, window %g s) of the estimate' % (cval, wb, ws)
    return ''


def fail_as(chk):
    """(status, detail prefix) of a check that does not hold: a guard (on_fail INCONCLUSIVE) -> MISSING GUARD_DEPARTURE; else FAIL
    (I4 1.8: on_fail INCONCLUSIVE is allowed only on a guard; a non-guard one is refused before judging)."""
    if chk.get('guard') is True and (chk.get('on_fail') or 'REJECT') == 'INCONCLUSIVE':
        return 'MISSING', 'GUARD_DEPARTURE: '
    return 'FAIL', ''


class _OnFail(object):
    """The evaluation seen by one criterion: its FAILs are mapped by fail_as (1.7 on_fail)."""

    def __init__(self, ev, chk):
        self.ev, self.chk = ev, chk

    def add(self, cid, status, detail='', values=None):
        if status == 'FAIL':
            status, prefix = fail_as(self.chk)
            detail = prefix + detail
        self.ev.add(cid, status, detail, values)

    def __getattr__(self, name):
        return getattr(self.ev, name)


def judge(ev, group, ctx, B, w, after, gw, criteria):
    """One <group>:<check.id> check per criterion, in criteria order; binomial_upper checks are decided by finish()."""
    for c in criteria:
        if c['metric'] == 'gate_a_departure' and GATE_A_DEPARTURE_ENABLED:
            gate_departure(ev, '%s:%s' % (group, c['check']['id']), ctx, B, w, c)
            continue
        _judge_one(_OnFail(ev, c['check'] or {}), group, ctx, B, w, after, gw, c)


# ------------------------------------------------------------------ gate_a_departure.v1 (A's spec V2-SC-1-r6-GATE-A-DEPARTURE-SPEC.v1)

GATE_A_DEPARTURE_ENABLED = False   # off until the statistical re-review confirms the spec: every guard stays MISSING (fail-closed)
GATE_LINE_TAG = 'gate_a_departure.v1'
GATE_STATISTICS, GATE_WINDOWS = ('ratio', 'p95', 'lograte'), ('baseline', 'pre_injection')
_DECIMAL_RE = re.compile(r'^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$')   # a decimal float (Python repr / Go ParseFloat agree)
GATE_INVALID = 'INVALID: '   # a contract / measurement disagreement: FAIL here, INVALID at the I6 level (evaluate.py)


def set_gate_a_departure_enabled(on):
    """Test hook (and the post-review enablement): switch the gate; returns the previous value."""
    global GATE_A_DEPARTURE_ENABLED
    prev, GATE_A_DEPARTURE_ENABLED = GATE_A_DEPARTURE_ENABLED, bool(on)
    return prev


def _go_round(x):
    """Go math.Round (half away from zero)."""
    return math.floor(x + 0.5) if x >= 0 else -math.floor(-x + 0.5)


def parse_gate_line(ref):
    """(params, '') of a check.tolerance_ref 'gate_a_departure.v1 key=value ...' (single spaces), or (None, why). Required: statistic
    ratio | p95 | lograte, series namespace, window baseline | pre_injection, length_s, step_s, se > 0, q in (0, 1), reference, z_crit,
    base_windows an integer = round(length_s / step_s); the section 5 keys (V_window, V_reference, V_between, nu, blocks,
    tau_hi_windows, alpha) are read when present; other keys are carried."""
    parts = (ref or '').split(' ')
    if len(parts) < 2 or parts[0] != GATE_LINE_TAG:
        return None, 'tolerance_ref %r is not a %s line' % (ref, GATE_LINE_TAG)
    kv = {}
    for p in parts[1:]:
        key, eq, val = p.partition('=')
        if not eq or not key:
            return None, 'tolerance_ref: %r is not key=value' % p
        kv[key] = val
    g = {}
    for key in ('length_s', 'step_s', 'q', 'reference', 'se', 'z_crit', 'base_windows', 'V_window', 'V_reference', 'V_between', 'nu',
                'blocks', 'tau_hi_windows', 'alpha'):
        if key not in kv and key in ('V_window', 'V_reference', 'V_between', 'nu', 'blocks', 'tau_hi_windows', 'alpha'):
            continue
        v = kv.get(key, '')
        if not _DECIMAL_RE.match(v) or not math.isfinite(float(v)):
            return None, 'tolerance_ref: %s=%r' % (key, v)
        g[key] = float(v)
    if g['base_windows'] != math.trunc(g['base_windows']) or g['base_windows'] < 1:
        return None, 'tolerance_ref: base_windows=%r' % kv['base_windows']
    g['k'] = int(g['base_windows'])
    g.update(statistic=kv.get('statistic', ''), series=kv.get('series', ''), window=kv.get('window', ''))
    if g['statistic'] not in GATE_STATISTICS:
        return None, 'tolerance_ref: statistic %r' % g['statistic']
    if g['series'] != 'namespace':
        return None, 'tolerance_ref: series %r' % g['series']
    if g['window'] not in GATE_WINDOWS:
        return None, 'tolerance_ref: window %r' % g['window']
    if not (g['step_s'] > 0 and g['se'] > 0 and g['length_s'] > 0 and 0 < g['q'] < 1):
        return None, 'tolerance_ref: step_s, se, length_s must be > 0 and q in (0, 1)'
    if int(_go_round(g['length_s'] / g['step_s'])) != g['k']:
        return None, 'tolerance_ref: base_windows %d is not round(length_s / step_s)' % g['k']
    return g, ''


def gate_line_problem(c):
    """The record rule of a gate_a_departure guard: a parseable gate_a_departure.v1 tolerance_ref, op <=, criterion.value = z_crit
    (rounded to 10 significant digits: |value - z_crit| <= 5e-10 max(1, |z_crit|)); '' when it holds."""
    g, why = parse_gate_line((c.get('check') or {}).get('tolerance_ref'))
    if g is None:
        return why
    if c['op'] != '<=' or abs(c['value'] - g['z_crit']) > 5e-10 * max(1.0, abs(g['z_crit'])):
        return 'criterion %s %r is not <= z_crit %r (10 significant digits)' % (c['op'], c['value'], g['z_crit'])
    return ''


def quantile_from_cum(les, cum, q):
    """Section 4: rank = q x total, the first bound j with c_j >= rank, b_{j-1} + (b_j - b_{j-1})(rank - c_{j-1}) / (c_j - c_{j-1}),
    b_0 = c_0 = 0 (fraction 0 when c_j = c_{j-1}); (value, '') or (None, why) for +Inf / no observation."""
    if not les or not math.isinf(les[-1]) or not (cum[-1] > 0):
        return None, 'no observation in the judged window'
    rank = q * cum[-1]
    bp, cp = 0.0, 0.0
    for le, c in zip(les, cum):
        if c >= rank:
            if math.isinf(le):
                return None, 'the quantile lies in the +Inf bucket'
            return bp + (le - bp) * ((rank - cp) / (c - cp) if c != cp else 0.0), ''
        bp, cp = le, c
    return None, 'inconsistent buckets'


def _lsum(xs):
    """Spec v2 5.8: a plain IEEE-754 double sum, left to right (no compensated summation, no reordering)."""
    t = 0.0
    for v in xs:
        t += v
    return t


def _window_maps_cum(maps):
    """Spec v2 section 4 / 5.8 (a): per base window one cumulative bucket map {le: count}; within each map a bound missing from it
    takes that map's running maximum (a present bound keeps its own value); the maps are summed bound by bound in time order.
    (sorted les, summed cumulative counts)."""
    les = sorted({le for m in maps for le in m})
    cum = [0.0] * len(les)
    for m in maps:
        run = 0.0
        for j, le in enumerate(les):
            v = m[le] if le in m else run
            run = max(run, v)
            cum[j] += v
    return les, cum


def _window_count(ss, bw):
    """Spec v2 5.8 (a) / (f): each base window's count x_i (the series' increases over it, in series order), then P[i+1] = P[i] + x_i
    over the base windows in time order."""
    P = 0.0
    for w in bw:
        x = 0.0
        for s in ss:
            inc, present, _ = prom.increase(s, w)
            if present:
                x += inc
        P += x
    return P


def gate_statistic(x, g, W, bw):
    """S(W) of section 4 (spec v2) over the namespace series, the base windows bw cut at the edges' actual scrape instants:
    (S, '') or (None, why). Resets and absent series are judged over the whole of W."""
    reqs = x.sel('http_requests_total', {})
    if g['statistic'] in ('ratio', 'lograte'):
        _, why = count(reqs, W)
        if why:
            return None, why
        total = _window_count(reqs, bw)
        if g['statistic'] == 'lograte':
            return math.log((total + 0.5) / g['k']), ''
        if not (total > 0):
            return None, 'no request in the judged window'
        bad = [s for s in reqs if not s.labels.get('status', '').startswith('2')]
        nb = 0.0
        if bad:
            _, ok, why = prom.sum_increase(bad, W)
            if not ok and why != 'no series':
                return None, why
            nb = _window_count(bad, bw)
        return nb / total, ''
    maps = [{} for _ in bw]
    for s in x.sel('http_request_duration_seconds_bucket', {}):
        le = prom._le_of(s)
        if le is None:
            return None, 'bucket bound %s' % s.labels.get('le', '')
        for i, w in enumerate(bw):
            inc, present, reset = prom.increase(s, w)
            if reset:
                return None, 'counter reset'
            if present:
                maps[i][le] = maps[i].get(le, 0.0) + inc
    return quantile_from_cum(*_window_maps_cum(maps), g['q'])


def gate_departure(ev, cid, ctx, B, P, c):
    """Section 4 (spec v2) on the judged window W (baseline: B; pre_injection: P): S(W) over its k base windows, D = (S - reference)
    / se; PASS iff |D| <= criterion.value, else MISSING 'GUARD_DEPARTURE: ...' (INCONCLUSIVE). A base-window edge without a
    namespace scrape or an undefined S is MISSING (not a departure); a judged window whose length is not length_s (= k x step_s) is
    FAIL 'INVALID: ...'."""
    chk = c['check']
    infl = chk['n_effective_inflation'] or 1.0
    vals = {'design_alpha': chk['alpha_allocated']['design_alpha'], 'n_required': float(chk['n_required']['value']),
            'n_needed': chk['n_required']['value'] * infl}
    g, why = parse_gate_line(chk.get('tolerance_ref'))
    if g is None:
        ev.add(cid, 'FAIL', GATE_INVALID + why, vals)
        return
    W = B if g['window'] == 'baseline' else P
    vals.update(reference=g['reference'], se=g['se'], criterion=c['value'])
    dur = W[1] - W[0]
    if abs(dur - g['length_s']) > 1e-6 or abs(dur - g['k'] * g['step_s']) > 1e-6:
        ev.add(cid, 'FAIL', GATE_INVALID + 'the judged %s window is %.3f s, the contract pins length_s %g (k %d x step %g)' % (
            g['window'], dur, g['length_s'], g['k'], g['step_s']), vals)
        return
    x = ctx.x
    have = {}
    for t in instants(x.sel('http_requests_total', {}), W):
        have[math.floor(t * 1e3 + 0.5) / 1e3] = t
    edges = []
    for i in range(g['k'] + 1):
        t = W[0] + i * g['step_s']
        at = have.get(math.floor(t * 1e3 + 0.5) / 1e3)
        if at is None:
            ev.add(cid, 'MISSING', 'gate_a_departure: base window edge %.3f of the judged %s window has no scrape (n_below)' % (t, g['window']), vals)
            return
        edges.append(at)
    S, why = gate_statistic(x, g, W, list(zip(edges, edges[1:])))
    if S is None:
        ev.add(cid, 'MISSING', 'gate_a_departure: ' + why, vals)
        return
    D = (S - g['reference']) / g['se']
    vals.update(value=S, d=D)
    if abs(D) <= c['value']:
        ev.add(cid, 'PASS', '', vals)
    else:
        ev.add(cid, 'MISSING', 'GUARD_DEPARTURE: |D| = %.4f > %g (S %.6g, reference %.6g, se %.6g)' % (abs(D), c['value'], S, g['reference'], g['se']), vals)


# ------------------------------------------------------------------ section 5: reference / se recomputed from the sealed Gate-A series
# (spec v2, 0540f279: every sum in the pinned 5.8 order, plain IEEE left to right; D-STAT-6 kurtosis refusal)

GATE_CI, GATE_TAU_TREND, GATE_MIN_BATCHES, GATE_KURTOSIS_MAX = 0.95, 1.645, 20, 2.0
GATE_VERIFY_KEYS = ('reference', 'se', 'nu', 'blocks', 'V_window', 'V_reference', 'V_between', 'tau_hi_windows')


def _z(p):
    from statistics import NormalDist
    return NormalDist().inv_cdf(p)


def _mean_var(xs):
    """5.8 (c): (mean = (sum x) / n, V = (sum (x - mean)^2) / (n - 1)), each sum left to right; V None below 2 values."""
    n = len(xs)
    if n == 0:
        return None, None
    m = _lsum(xs) / n
    return m, (_lsum([(x - m) ** 2 for x in xs]) / (n - 1) if n >= 2 else None)


def _svar(xs):
    return _mean_var(xs)[1]


def _gate_layout(seg):
    bb = (seg.get('histogram_bounds_s') or {}).get('namespace')
    return sorted(float(b) for b in bb) if bb else None


def _cum_at(m, fin):
    """One base window's cumulative le map -> cumulative counts at the layout bounds + +Inf: a bound missing from the map takes the
    map's running maximum, a present bound keeps its own value (spec v2 section 4)."""
    by = {(math.inf if k in ('+Inf', 'inf', 'Inf') else float(k)): float(v) for k, v in m.items()}
    out, run = [], 0.0
    for b in fin + [math.inf]:
        v = by[b] if b in by else run
        run = max(run, v)
        out.append(v)
    return out


def _prefix(xs):
    """5.8 (a): P[0] = 0, P[i+1] = P[i] + x_i."""
    P = [0.0]
    for v in xs:
        P.append(P[-1] + v)
    return P


def _gate_segments(wm, stat, step):
    """Per segment, in I1 segments[] order: the per-base-window namespace series section 5 reads, with their 5.8 (a) prefix sums
    ({'req', 'err', 'Preq', 'Perr'}, or {'cum', 'Pcum', 'fin'} for p95), or (None, why)."""
    out = []
    for sg in wm.get('segments') or []:
        if abs(float(sg.get('step_s') or 0) - step) > 1e-9:
            return None, 'segment %s step_s %r is not the pinned step_s %g' % (sg.get('evidence_id'), sg.get('step_s'), step)
        ns = sg.get('namespace') or {}
        if stat == 'p95':
            lw, fin = (sg.get('latency_windows') or {}).get('namespace'), _gate_layout(sg)
            if not lw or not fin:
                return None, 'segment %s has no namespace latency_windows / histogram_bounds_s' % sg.get('evidence_id')
            cum = [_cum_at(m, fin) for m in lw]
            out.append({'cum': cum, 'fin': fin, 'Pcum': [_prefix([c[j] for c in cum]) for j in range(len(fin) + 1)]})
        else:
            if not ns.get('requests'):
                return None, 'segment %s has no namespace requests' % sg.get('evidence_id')
            req = [float(v) for v in ns['requests']]
            err = [float(v) for v in ns.get('errors') or [0] * len(req)]
            out.append({'req': req, 'err': err, 'Preq': _prefix(req), 'Perr': _prefix(err)})
    if not out:
        return None, 'the measurement has no segments'
    return out, ''


def _seg_len(sg):
    return len(sg['cum']) if 'cum' in sg else len(sg['req'])


def _placement_stat(sg, stat, i, k, q):
    """The section 4 statistic of the placement [i, i + k) from the 5.8 (a) prefix sums (P[i + k] - P[i])."""
    if stat == 'p95':
        cum = [P[i + k] - P[i] for P in sg['Pcum']]
        v, _ = quantile_from_cum(sg['fin'] + [math.inf], cum, q)
        return v
    r = sg['Preq'][i + k] - sg['Preq'][i]
    if stat == 'lograte':
        return math.log((r + 0.5) / k)
    return (sg['Perr'][i + k] - sg['Perr'][i]) / r if r > 0 else None


def _placements(segs, stat, k, q):
    """5.8 (b): per segment (segments[] order), the statistic on the placements i = 0, step max(1, k // 8), i <= n_s - k, by
    increasing start (undefined ones skipped)."""
    out = []
    for sg in segs:
        vs, i, n = [], 0, _seg_len(sg)
        while i <= n - k:
            v = _placement_stat(sg, stat, i, k, q)
            if v is not None:
                vs.append(v)
            i += max(1, k // 8)
        out.append(vs)
    return out


def _unit_components(segs, stat):
    """Section 5 step 4: per component, the per-segment unit series per base window (p95: the count-weighted mean of
    ln(bucket midpoint), each sum over the buckets left to right)."""
    if stat == 'ratio':
        return [[sg['err'] for sg in segs], [sg['req'] for sg in segs]]
    if stat == 'lograte':
        return [[sg['req'] for sg in segs]]
    comp = []
    for sg in segs:
        fin, xs = sg['fin'], []
        for cum in sg['cum']:
            cnt = [cum[0]] + [cum[j] - cum[j - 1] for j in range(1, len(cum))]
            tot = _lsum(cnt)
            if not (tot > 0):
                continue   # an empty base window has no count-weighted mean (dropped)
            mids = [max(1e-6, ((fin[j - 1] if j > 0 else 0.0) + fin[j]) / 2) for j in range(len(fin))] + [fin[-1]]
            xs.append(_lsum([c * math.log(mm) for c, mm in zip(cnt, mids)]) / tot)
        comp.append(xs)
    return [comp]


def _tau_hi(series):
    """Batch-means IAT upper bound of one component, 5.8 (e): within each segment batches by increasing start, v1 and Var(batch
    means) pooled in segment order; None when unresolved (no variance / < 20 batches)."""
    pooled = [x for s in series for x in s]
    v1 = _svar(pooled)
    if not v1:
        return None
    taus, a, b_last = [], 1, None
    while True:
        means = [_lsum(s[j * a:(j + 1) * a]) / a for s in series for j in range(len(s) // a)]
        if len(means) < GATE_MIN_BATCHES:
            break
        taus.append(a * _svar(means) / v1)
        b_last = len(means)
        a *= 2
    if b_last is None:
        return None
    return max(1.0, max(taus)) * (1 + _z(0.975) * math.sqrt(2.0 / b_last))


def gate_verify(g, wm):
    """Section 5 (spec v2): recompute reference, se, nu, blocks, V_window, V_reference, V_between and tau_hi_windows of one pinned
    line from an I1 world-measurement.v1 record's segments, every sum in the 5.8 order. (recomputed dict, '') or (None, why: the
    series are absent or insufficient). The dict carries kappa and, when kappa > KURTOSIS_MAX (D-STAT-6), 'infeasible'."""
    stat, step, T, q = g['statistic'], g['step_s'], g['length_s'], g['q']
    segs, why = _gate_segments(wm, stat, step)
    if segs is None:
        return None, why
    V, ref, vb, at_t = {}, None, 0.0, []
    for mult in (1, 2, 4):
        k = int(_go_round(mult * T / step))
        per = _placements(segs, stat, k, q)
        pooled = [v for vs in per for v in vs]
        mean, V[mult] = _mean_var(pooled)
        if mult == 1:
            if not pooled:
                return None, 'no placement of %d base windows' % k
            ref, at_t = mean, pooled
            means = [_mean_var(vs)[0] for vs in per if vs]
            vb = _svar(means) if len(means) >= 2 else 0.0
    if V[1] is None or V[4] is None or V[2] is None:
        return None, 'V(T), V(2T) or V(4T) does not exist (too few placements)'
    v_used = max(V[1], 2 * V[2], 4 * V[4])
    taus = [_tau_hi(c) for c in _unit_components(segs, stat)]
    if any(t is None for t in taus):
        return None, 'the memory (IAT) of a unit component is not resolved'
    tau = max(taus)
    blocks = _lsum([_seg_len(sg) * step for sg in segs]) / max(T, 2 * tau * step)
    nu_obm = 1.5 * (blocks - 1)
    n = len(at_t)
    m2 = _lsum([(x - ref) ** 2 for x in at_t]) / n
    m4 = _lsum([(x - ref) ** 4 for x in at_t]) / n
    kap_hat = m4 / (m2 * m2) - 3 if m2 > 0 else 0.0
    kap = max(0.0, kap_hat - GATE_TAU_TREND * math.sqrt(24.0 / blocks))
    nu = 1.0 / (1.0 / nu_obm + kap / (2 * blocks))
    zp = _z(1 - GATE_CI)
    chi = nu * max(0.0, 1 - 2 / (9 * nu) + zp * math.sqrt(2 / (9 * nu))) ** 3
    v_window = v_used * nu / chi + vb
    v_ref = v_window / max(blocks, 1.0)
    out = {'reference': ref, 'se': math.sqrt(v_window + v_ref), 'nu': nu, 'blocks': blocks, 'V_window': v_window,
           'V_reference': v_ref, 'V_between': vb, 'tau_hi_windows': tau, 'kappa': kap}
    if kap > GATE_KURTOSIS_MAX:
        out['infeasible'] = 'D-STAT-6: kappa %r > KURTOSIS_MAX %g: the compiler refuses the check (INFEASIBLE)' % (kap, GATE_KURTOSIS_MAX)
    return out, ''


def gate_verify_problems(g, got):
    """Pinned-line keys that differ from the recomputation beyond 1e-9 relative (a pinned key absent from the line is not compared),
    and the D-STAT-6 refusal (a pinned line the compiler must have refused)."""
    out = [got['infeasible']] if got.get('infeasible') else []
    for key in GATE_VERIFY_KEYS:
        if key in g and abs(g[key] - got[key]) > 1e-9 * max(abs(g[key]), abs(got[key]), 1e-300):
            out.append('%s pinned %r, recomputed %r' % (key, g[key], got[key]))
    return out


def _judge_one(ev, group, ctx, B, w, after, gw, c):
    for c in (c,):
        chk = c['check']
        cid = '%s:%s' % (group, chk['id'])
        infl = chk['n_effective_inflation'] or 1.0
        need = chk['n_required']['value'] * infl
        vals = {'design_alpha': chk['alpha_allocated']['design_alpha'], 'n_required': float(chk['n_required']['value']), 'n_needed': need}
        if c['metric'] in COMPOUND_ONLY or c['metric'] not in SPEC:
            m = _miss('not a single-fault I10 metric (fail closed)')
            ev.unsupported.append('metric:' + c['metric'])
        else:
            m = measure(ctx, dict(c, metric=_ALIAS.get(c['metric'], c['metric'])), B, w, after, gw)
        vals.update(m.extra)
        if chk.get('non_inferiority') is not None:
            vals['rho'], vals['nominal'] = chk['non_inferiority']['rho'], chk['non_inferiority']['nominal']
        miss = m.why
        if not miss:
            vals['value'], vals['n'] = m.v, m.n
            miss = _resolution(ctx, c, chk, B, w, m, vals)
        if not miss:
            if m.n < need:
                miss = 'n = %.0f %s < n_required %d x inflation %g (sample-sufficiency rule)' % (m.n, chk['n_required']['unit'], chk['n_required']['value'], infl)
        else:
            miss = '%s: %s' % (c['metric'], miss)
        test = chk['test']
        if test == 'threshold':
            if miss:
                ev.add(cid, 'MISSING', miss, vals)
            elif (c['op'] == '>=' and m.v >= c['value']) or (c['op'] == '<=' and m.v <= c['value']):
                ev.add(cid, 'PASS', '', vals)
            else:
                ev.add(cid, 'FAIL', '%s = %.6g, criterion %s %g (H1 not shown; H0: %s)' % (c['metric'], m.v, c['op'], c['value'], chk['h0']), vals)
        elif test == 'binomial_band':
            p0 = chk['p0']
            vals['p0'], vals['tolerance'] = p0, c['value']
            if miss:
                ev.add(cid, 'MISSING', miss, vals)
                continue
            k_eff, n_eff = deflate_floor(m.k, infl), deflate_floor(m.n, infl)
            vals.update(k=m.k, k_eff=float(k_eff), n_eff=float(n_eff))
            an = band_alpha(n_eff, p0, c['value'])
            vals['alpha_n'] = an
            if an > chk['alpha_allocated']['design_alpha']:
                ev.add(cid, 'MISSING', 'the exact false-fail rate alpha(n = %.0f) = %.5g exceeds design_alpha %g' % (m.n, an, chk['alpha_allocated']['design_alpha']), vals)
            elif abs(m.v - p0) <= c['value']:
                ev.add(cid, 'PASS', '', vals)
            else:
                ev.add(cid, 'FAIL', '%s = %.6g (k %.0f / n %.0f), |k/n - %g| > %g' % (c['metric'], m.v, m.k, m.n, p0, c['value']), vals)
        elif test == 'binomial_two_sided':
            if miss:
                ev.add(cid, 'MISSING', miss, vals)
                continue
            if chk.get('error_ppm') is not None:
                # I10 1.5: expected fraction p + (1 - p) x p_baseline, p = error_ppm / 1e6 (an injected and a baseline error are not both counted)
                pi = chk['error_ppm'] / 1e6
                p0 = pi + (1 - pi) * m.base
                vals['p_injected'], vals['p_baseline'] = pi, m.base
            else:
                p0 = chk['p0']
            vals['p0'] = p0
            p, kf, kc, n_eff = two_sided_counts(m.k, m.n, p0, infl)
            vals.update(k=m.k, k_eff_floor=float(kf), k_eff_ceil=float(kc), n_eff=float(n_eff), p_value=p)
            if p > chk['alpha_allocated']['design_alpha']:
                ev.add(cid, 'PASS', '', vals)
            else:
                ev.add(cid, 'FAIL', 'two-sided exact p = %.5g <= design_alpha %g: the realised fraction is not consistent with p0 %g' % (
                    p, chk['alpha_allocated']['design_alpha'], p0), vals)
        else:   # binomial_upper: placeholder in criteria order, decided by finish()
            p = 1.0
            if not miss:
                kB, nB = int(round(m.k_b)), int(round(m.n_b))
                kw_eff, nw_eff, kB_eff, nB_eff = upper_counts(m.k, m.n, m.k_b, m.n_b, infl)
                test_ = UpperTest(kw_eff, nw_eff, kB_eff, nB_eff, c['value'])
                da = chk['alpha_allocated']['design_alpha']
                p = test_.p_value()
                vals.update(k=m.k, k_eff=float(kw_eff), n_eff=float(nw_eff), k_baseline=float(kB), n_baseline=float(nB), p_baseline=kB / nB,
                            k_baseline_eff=float(kB_eff), n_baseline_eff=float(nB_eff), u_baseline=test_.u(da / 2),
                            p_null=test_.null(da), p_value=p)
            ev.add(cid, 'PENDING', '', vals)
            ev.v4_pending.append({'idx': len(ev.checks) - 1, 'c': c, 'p': p, 'miss': miss})


def finish(ev):
    """Decide the binomial_upper checks (Holm per holm_family when every member is binomial_upper and m equals the count)."""
    by = {}
    for u in ev.v4_pending:
        by.setdefault(u['c']['check']['alpha_allocated']['holm_family'], []).append(u)
    for fam in sorted(by):
        us = by[fam]
        a = us[0]['c']['check']['alpha_allocated']
        use_holm = rank_class(a.get('rank_rule')) == 'holm'   # the stated rule; validity was checked with the record
        if not use_holm:
            for u in us:
                ev.checks[u['idx']]['values']['rule_holm'] = 0.0
                if u['miss']:
                    _set(ev, u['idx'], 'MISSING', u['miss'])
                elif u['p'] <= u['c']['check']['alpha_allocated']['design_alpha']:
                    _set(ev, u['idx'], 'PASS', '')
                else:
                    _set(ev, u['idx'], 'FAIL', '%s: exact one-sided p = %.5g > design_alpha %g (Bonferroni): H0 not rejected' % (
                        u['c']['metric'], u['p'], u['c']['check']['alpha_allocated']['design_alpha']), u['c']['check'])
            continue
        stopped = False
        for rank, u in enumerate(sorted(us, key=lambda u: u['p'])):   # stable: criteria order among ties
            thr = a['family_alpha'] / (a['m'] - rank)
            vals = ev.checks[u['idx']]['values']
            vals['rule_holm'], vals['holm_threshold'], vals['holm_m'] = 1.0, thr, float(a['m'])
            if u['miss']:
                stopped = True
                _set(ev, u['idx'], 'MISSING', u['miss'])
            elif not stopped and u['p'] <= thr:
                _set(ev, u['idx'], 'PASS', '')
            else:
                stopped = True
                _set(ev, u['idx'], 'FAIL', '%s: exact one-sided p = %.5g, Holm step %d of %d threshold %.5g: H0 not rejected' % (
                    u['c']['metric'], u['p'], rank + 1, a['m'], thr), u['c']['check'])
    ev.v4_pending = []


def _set(ev, idx, status, detail, chk=None):
    if status == 'FAIL' and chk is not None:
        status, prefix = fail_as(chk)
        detail = prefix + detail
    ev.checks[idx]['status'], ev.checks[idx]['detail'] = status, detail
