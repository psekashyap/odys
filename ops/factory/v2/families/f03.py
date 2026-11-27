"""F03 family adapter (families/f03.py, owned by family workstream C-F03): F-ERROR-RATE (SERVICE_ERROR), round 2 (interface rev 1.2).

requirements(world_profile, measurement=None, overrides=None, *, policy=None, error_ppm=None) is the I2 hook (fault-requirements.v1
through base.i2_record / i2_refusal). It states target eligibility, the injected fraction and every other mechanism parameter
({value, provenance, source, at[, evidence_id]}), the observable signals, the I2 rev 1.2 measures[] / safety_screens[] /
contract_bounds{}, remediation restart_workload under catalogue v2 (observe-only), quiescence and the hold. design(...) is the
binomial E / C / R design the record references by sha256; rules/f03_c4v2.py (F03-C4-V2 version 2) judges the governing C on it.
Both are pure and deterministic: no cluster, no process, no clock. Inputs are the I1 world-profile.v2 and world-measurement.v1 (the
healthy segment: segment.target for the front door, segment.services{svc} for every other service, I1 rev 1.2) and the I3
science-policy.v1.

Mechanism (read from the Go source, not assumed)
  arena/internal/fault/actuator/f3_errorrate.go   workload.error_rate, error_ppm in [1, 1e6], target-native TTL removal.
  arena/internal/intervention/registry.go Request + arena/internal/server/server.go applyIntervention (DBLV-001)
                                                  the decision is per ATTEMPT: FNV-64a(spec key, trace id + "/" + span id) mod 1e6
                                                  < error_ppm. Every instrumented business endpoint request that passes admission
                                                  reaches the hook (health / ready / metrics are not instrumented), so coverage = 1
                                                  and each target attempt is a Bernoulli(p) draw, p = error_ppm / 1e6.
  the admission shed (503) runs before the hook and a work error after it; for any order the target non-2xx fraction is
      pi = p + (1 - p) p0,   p0 = the target's own (non-injected) non-2xx fraction, measured on the pre-injection healthy segment.
  caller retries add attempts after a failure, so n is data-dependent; each attempt is still an independent draw, so by optional
  stopping E[k - p n] = 0 and Var(k - p n) = p (1 - p) E[n]. The exact binomial at the realised n is the conditional model: exact
  for a fixed n, asymptotically valid under the retry stopping rule. Dispersion phi = 1 by this mechanism; the V1 pooled phi-hat
  1.70 is a V1_REFERENCE sensitivity in the design only, never an input.
  The injected fraction is an ACTUATOR parameter (DECLARED, cited to the Go source with its commit time as `at`), never a
  V1_REFERENCE value and never derived from an outcome. The run must configure it explicitly (env.go R11b: no live default is
  overlaid on the production Gate-A path).

Checks (one episode; H0 / H1, direction, Type I share, power, sufficiency, INFEASIBLE / INCONCLUSIVE)
  F03-E effect       H0: pi_w <= p0      H1: pi_w > p0 (the target non-2xx proportion rose).  Exact one-sided upper-tail binomial
                     of k/n against p0_U (Clopper-Pearson upper bound of the baseline at 1 - a/2); the test at a/2; both on the
                     I10 1.8 directional effective counts at infl = the measured design effect (k_w floor, n_w ceil, k_B ceil, n_B
                     floor), so an over-dispersed baseline cannot inflate a false effect PASS. Minimum effect
                     delta_E = the policy minimum_effect.F03.target_non2xx_ratio_delta (relative_to_baseline: value x the nominal
                     p (1 - p0_U)). Rejection = effect PASS.
  F03-C consistency  GOVERNING (rules/f03_c4v2.py version 2). H0: pi_w in [p, p + (1 - p) p0_U] (the injector delivered its
                     declared fraction, composed with the baseline); H1: distance >= Delta_C (miscalibrated). Exact two-sided
                     binomial at the fixed share alpha_C = alpha_fw / 3 and the REALISED n: the lower tail at p, the upper tail at
                     p + (1 - p) p0_U, each at alpha_C / 4, p0_U at 1 - alpha_C / 2. Rejection = C FAIL. The nominal (I10 1.5
                     binomial_fraction_consistency) is the expected fraction under injection p + (1 - p) p0; Delta_C = the policy
                     minimum_effect.F03.binomial_fraction_consistency (relative_to_baseline: value x that nominal, taken at the
                     demanding end p0_L of p0, the Clopper-Pearson lower bound). It sets power and n_required only; the rejection
                     region needs alpha_C and n alone. The +-0.05 band is a V1_REFERENCE label beside it, never governing.
  F03-R recovery     H0: pi_post >= b(p0) = p0 + delta_R(p0) (not recovered)   H1: pi_post < b(p0). Rejection = recovery PASS, so
                     the baseline uncertainty is charged in the CONSERVATIVE direction: the boundary is b(p0_L), p0_L the
                     Clopper-Pearson LOWER bound at 1 - a/2 (b is increasing in p0), and the window test is the exact lower tail at
                     a/2 on effective counts (k_w ceil, n_w floor; baseline k floor, n ceil). Union bound: P(false recovered) <=
                     P(p0_L > p0) + a/2 <= a (REVIEW-GEN-C-ea36232 MAJOR-1: the earlier boundary p0_U + delta_R was
                     anti-conservative, 0.014-0.52 against 0.0083). delta_R = the same policy entry as E (the policy design note:
                     the attenuation fraction also defines the residual of interest) on p (1 - p0_L). Power at the Jeffreys point.
  Type I             alpha_fw = policy family_wise.alpha. C gets a FIXED share alpha_fw / 3 (not recycled); E and R are Holm
                     step-down over 2 alpha_fw / 3. By Bonferroni across the two groups P(at least one false rejection among the
                     checks whose H0 is true) <= alpha_fw. Not a per-check or per-episode 5 % claim; an exact injector is falsely
                     FAILed by C with probability <= alpha_C. Plain Holm over {E, C, R} would test C at up to alpha_fw after E
                     and R reject: a false permanent re-block (F03-C4-V2 FAIL ledger) of up to alpha_fw per case.
  power              each check is sized at its Bonferroni floor: exact power >= policy power at its minimum effect for every n
                     in [n_required, n_scan_hi].
  sufficiency        pre-run: n_pred = measured healthy target rate x window length; N ~ Poisson(n_pred) (open-loop Poisson);
                     a measured dispersion D > 1 widens the margin; INFEASIBLE (REFUSED STATISTICAL_POWER) unless
                     P(N >= n_required) >= count_assurance (policy) for every check. Post-run: a rejection is valid at any n; a
                     non-rejection at a realised n with exact power below target is INCONCLUSIVE, never PASS (C) or FAIL (E, R).
  windows            counts only between scrape instants strictly inside the fault (resp. after the clear): length >= fault_s - 2 g
                     (resp. observation_s - 2 g), g = the largest measured scrape gap.

Policy (I3 science-policy.v1). alpha_fw = family_wise.alpha, power = power, count_assurance = count_assurance.level or the
policy's frozen design note, delta_E / delta_R = minimum_effect.F03.target_non2xx_ratio_delta, Delta_C =
minimum_effect.F03.binomial_fraction_consistency. Nothing is hard-coded and nothing falls back to V1: a missing or invalid entry is
named and the record is a quantified refusal of the iface 1.4 class POLICY, with every policy-free number (rates, p0, n_pred) stated.

Baseline (I1 1.5): the front door's p0 bounds use the measured segment design_effect (windowed variance of the target non-2xx fraction
/ binomial variance): the Clopper-Pearson bounds are taken at n0 / deff baseline requests. Other services carry no measured design
effect and use deff = 1 (the per-attempt mechanism model).

measures[] (I2 rev 1.2): F03-M-E (target_non2xx_ratio_delta, effect), F03-M-C (binomial_fraction_consistency, two-sided, the
governing C), F03-M-NS (ns_non2xx_ratio_delta, the namespace effect) and F03-M-R (target_non2xx_ratio_delta, recovery). Each states
nominal_effect (the mechanism's effect when fully injected, in the metric's unit) with its formula, so Workstream A's
non-inferiority bar H0: delta <= rho x nominal (review M-1) can be applied.

Hold: F03-C4-V2 / U123 is AUTHORIZATION_REQUIRED (base.hold_problems; an AUTHORIZATION safety screen at the LIVE_GATE), never a
planning refusal.
"""
import functools
import math
import os
from statistics import NormalDist

from .. import common
from .. import science_policy as sp
from ..iface import _v
from ..iface import derivation as i3
from ..iface import metrics
from ..iface import world as i1
from ..rules import lift
from .base import OBSERVE_ONLY_REASON, WALL_CLOCK_BOUNDS, FamilyAdapter, NO_Q01  # noqa: F401

DESIGN_SCHEMA = common.schema('f03-binomial-design')

# The governing rule this adapter is aligned to: rules/f03_c4v2.py RULE version 2 (d3daf5d). A rule change changes this sha and
# fails test_f03 until the adapter is re-aligned.
RULE_ID = 'F03-C4-V2'
RULE_VERSION = 2
RULE_SHA256 = 'ffc49d7bc220cc515d10fe6502ed521c8a4c7eecde7afda8fe06e0d71b03dd8a'

ERROR_PPM_BOUNDS = (1, 1000000)   # f3_errorrate.go ParamBound; p = 1 is refused (no consistency test at p (1 - p) = 0)
ERROR_PPM = {'value': 500000, 'provenance': 'DECLARED',
             'source': 'actuator parameter: arena/internal/fault/live/env.go liveDefaults[F-ERROR-RATE] error_ppm = 500000 '
                       '(qualification-scale value, commit dcdeced), within f3_errorrate.go ParamBound [1, 1e6] (commit 8de20f9); the '
                       'run configures it explicitly (env.go R11b); not a V1 outcome or V1_REFERENCE value',
             'at': '2026-10-06T22:39:05Z'}
COVERAGE = {'value': 1.0, 'provenance': 'DECLARED',
            'source': 'mechanism property: arena/internal/server/server.go instrumentHTTP wraps only cfg.Endpoints and every admitted '
                      'endpoint request calls applyIntervention -> intervention/registry.go Request (commit aeb3767): every counted '
                      'target attempt that passes admission is drawn; the shed share enters through p0 (pi = p + (1 - p) p0)',
            'at': '2026-10-12T12:10:48Z'}
M_CHECKS = 3
E_METRIC, C_METRIC, NS_METRIC = 'target_non2xx_ratio_delta', 'binomial_fraction_consistency', 'ns_non2xx_ratio_delta'
HOLD = {'id': 'F03-C4-V2-U123', 'kind': 'operator_hold',
        'ref': 'F03 re-block (U123; investigation 663007df report 49e6fc6e; V2-APPROVAL-DECISION-1 A8) stands for V2 until the '
                  'F03-C4-V2 lift record verifies against rule version 2 (sha256 %s); its operator text pins C4 at p +- 0.05, so '
                  'it must be re-drafted to name the derived F03-C' % RULE_SHA256[:12],
        'record': os.path.join(lift.V2_APPROVED, 'LIFT-F03-C4-V2.json')}
REMEDIATION = {'action': 'restart_workload', 'execute': False, 'reason': OBSERVE_ONLY_REASON}
ARENA_ROLES = ('front_door', 'service')
CHECKS = ('E', 'C', 'R')
_N = NormalDist()


class DesignError(ValueError):
    """An input F03 cannot design on; .cls is the I2 refusal class (TELEMETRY: the world; MECHANISM: error_ppm; POLICY: the science
    policy, iface 1.4)."""

    def __init__(self, cls, msg, **numbers):
        super().__init__(msg)
        self.cls = cls
        self.numbers = numbers          # the quantified refusal: what is required, what is present (I2 refusal.numbers)


# ---------------------------------------------------------------- exact binomial / Poisson arithmetic (stdlib, log space)
# Sums run over x in [n p - W, n p + W], W = ceil(8 sd) + 25: by Bernstein's inequality the omitted mass is < 1e-12 (every level
# used is >= 1e-4). The pmf is evaluated once in log space at the span start and continued by the exact ratio recurrence; its
# floating-point rounding is ~1e-12 on these n (tested against the full lgamma sum at 1e-10).

def _span(n, p):
    sd = math.sqrt(n * p * (1 - p))
    w = int(math.ceil(8 * sd)) + 25
    return max(0, int(math.floor(n * p)) - w), min(n, int(math.ceil(n * p)) + w)


@functools.lru_cache(maxsize=65536)
def _dist(n, p):
    """(lo, left, right): left[i] = P(X <= lo + i), right[i] = P(X >= lo + i), X ~ Bin(n, p), over the span."""
    lo, hi = _span(n, p)
    v = math.exp(math.lgamma(n + 1) - math.lgamma(lo + 1) - math.lgamma(n - lo + 1) + lo * math.log(p) + (n - lo) * math.log1p(-p))
    r = p / (1 - p)
    pm = [v]
    for x in range(lo, hi):
        v *= (n - x) / (x + 1) * r
        pm.append(v)
    left, s = [], 0.0
    for v in pm:
        s += v
        left.append(min(1.0, s))
    right, s = [0.0] * len(pm), 0.0
    for i in range(len(pm) - 1, -1, -1):
        s += pm[i]
        right[i] = min(1.0, s)
    return lo, tuple(left), tuple(right)


def cdf(c, n, p):
    """P(X <= c), X ~ Bin(n, p), 0 < p < 1."""
    if c < 0:
        return 0.0
    if c >= n:
        return 1.0
    lo, left, _ = _dist(n, p)
    if c < lo:
        return 0.0
    return left[min(c - lo, len(left) - 1)]


def sf(c, n, p):
    """P(X >= c), X ~ Bin(n, p), 0 < p < 1."""
    if c <= 0:
        return 1.0
    if c > n:
        return 0.0
    lo, _, right = _dist(n, p)
    if c < lo:
        return 1.0
    if c - lo >= len(right):
        return 0.0
    return right[c - lo]


def c_lower(n, p, a):
    """The largest c with P(X <= c | n, p) <= a (-1: no lower-tail rejection is possible)."""
    lo, left, _ = _dist(n, p)
    c = lo - 1                     # every x < lo carries cumulative mass < 1e-20 <= a (or lo == 0 and c = -1)
    for i, v in enumerate(left):
        if v > a:
            break
        c = lo + i
    return c


def c_upper(n, p, a):
    """The smallest c with P(X >= c | n, p) <= a (n + 1: no upper-tail rejection is possible)."""
    lo, _, right = _dist(n, p)
    hi = lo + len(right) - 1
    c = hi + 1 if hi < n else n + 1
    for i in range(len(right) - 1, -1, -1):
        if right[i] > a:
            break
        c = lo + i
    return c


def cp_upper(k, n, gamma):
    """Clopper-Pearson upper bound at confidence 1 - gamma: the p with P(X <= k | n, p) = gamma (1 when k == n)."""
    if k >= n:
        return 1.0
    if k == 0:
        return 1.0 - gamma ** (1.0 / n)
    a, b = k / n, 1.0
    for _ in range(80):
        mid = (a + b) / 2
        a, b = (mid, b) if cdf(k, n, mid) > gamma else (a, mid)
    return b


def cp_lower(k, n, gamma):
    """Clopper-Pearson lower bound at confidence 1 - gamma: the p with P(X >= k | n, p) = gamma (0 when k == 0)."""
    if k <= 0:
        return 0.0
    if k >= n:
        return gamma ** (1.0 / n)
    a, b = 0.0, k / n
    for _ in range(80):
        mid = (a + b) / 2
        a, b = (a, mid) if sf(k, n, mid) > gamma else (mid, b)
    return a


def pois_sf(c, mu):
    """P(N >= c), N ~ Poisson(mu) (log space)."""
    if c <= 0:
        return 1.0
    if mu <= 0:
        return 0.0
    lo = max(0, int(mu - 8 * math.sqrt(mu) - 25))
    if lo >= c:
        return 1.0
    v = math.exp(lo * math.log(mu) - mu - math.lgamma(lo + 1))
    s = 0.0
    for x in range(lo, c):
        s += v
        v *= mu / (x + 1)
    return max(0.0, 1.0 - s)


def mu_required(n_req, q):
    """The smallest Poisson mean mu with P(N >= n_req) >= 1 - q (45 bisection halvings of a bracket of width ~6 sqrt(n_req))."""
    a, b = float(n_req) - 1, float(n_req) + 6 * math.sqrt(n_req + 1) + 20
    for _ in range(45):
        mid = (a + b) / 2
        a, b = (mid, b) if pois_sf(n_req, mid) < 1 - q else (a, mid)
    return b


# ---------------------------------------------------------------- the three checks at one n

def _clip(x):
    return min(1.0 - 1e-12, max(1e-12, x))


def check_c(n, p, p0u, delta, a):
    """F03-C at n: (c_lo, c_hi, sup Type I over H0, power at the minimum miscalibration Delta, the worse side)."""
    at = a / 4
    p_hi = _clip(p + (1 - p) * p0u)
    lo, hi = c_lower(n, p, at), c_upper(n, p_hi, at)
    t1 = cdf(lo, n, p) + sf(hi, n, p_hi)
    pm, pp = _clip(p - delta), _clip(p_hi + delta)
    pw = min(cdf(lo, n, pm) + sf(hi, n, pm), cdf(lo, n, pp) + sf(hi, n, pp))
    return lo, hi, t1, pw


def check_e(n, p0u, p0j, delta, a):
    """F03-E at n: (critical c, Type I at the H0 boundary p0_U, power at p0 + delta_E)."""
    c = c_upper(n, _clip(p0u), a / 2)
    return c, sf(c, n, _clip(p0u)), sf(c, n, _clip(p0j + delta))


def check_r(n, p0l, p0j, delta, a):
    """F03-R at n: (critical c, Type I at the test boundary p0_L + delta_R, power at the baseline point p0). p0l is the baseline
    LOWER bound (the conservative end for a PASS-on-rejection test)."""
    c = c_lower(n, _clip(p0l + delta), a / 2)
    return c, cdf(c, n, _clip(p0l + delta)), cdf(c, n, _clip(p0j))


def r_boundary(k0, n0, p, entry, a, deff=1.0):
    """The F03-R test boundary from the baseline counts: (b, p0_L, delta_R) with p0_L the Clopper-Pearson lower bound at 1 - a/2 on
    the conservative effective baseline counts (k floor, n ceil at infl = deff) and b = p0_L + delta_R(p0_L)."""
    kb, nb = _eff_lower_counts(k0, n0, deff)
    p0l = cp_lower(kb, nb, a / 2)
    d = _effect(entry, p * (1 - p0l))
    return (None if d is None else p0l + d), p0l, d


def _eff_upper_counts(k0, n0, deff):
    """Baseline counts for an UPPER bound (binomial_upper k_B ceil, n_B floor; I10 1.8 directional rule)."""
    nb = max(1, metrics.eff_floor(n0, deff))
    return min(nb, metrics.eff_ceil(k0, deff)), nb


def _eff_lower_counts(k0, n0, deff):
    """Baseline counts for a LOWER bound (the conservative direction for R: k floor, n ceil)."""
    nb = max(1, metrics.eff_ceil(n0, deff))
    return min(nb, metrics.eff_floor(k0, deff)), nb


def _power_fn(kind, p, p0u, p0j, delta, a):
    if kind == 'C':
        return lambda n: check_c(n, p, p0u, delta, a)[3]
    if kind == 'E':
        return lambda n: check_e(n, p0u, p0j, delta, a)[2]
    return lambda n: check_r(n, p0u, p0j, delta, a)[2]


N_EXACT_CAP = 20000     # exact sizing above this is not attempted (fail closed: the check is reported INFEASIBLE)


@functools.lru_cache(maxsize=4096)
def n_required(kind, p, p0u, p0j, delta, a, power):
    """Smallest n0 with exact power >= `power` at EVERY n in [n0, n_scan_hi] (the binomial sawtooth guard). kind E | C | R.
    The normal approximation (at the distance between the H0 boundary and the minimum effect) only places the scan.
    n_required None: no n reaches the power (E: the baseline bound p0_U is not below p0 + delta_E) or the approximation exceeds
    N_EXACT_CAP."""
    z_b = _N.inv_cdf(power)
    if kind == 'C':
        ph = p + (1 - p) * p0u
        var, z_a, eff = max(p * (1 - p), ph * (1 - ph)), _N.inv_cdf(1 - a / 4), delta
    elif kind == 'E':
        var, z_a, eff = (p0j + delta) * (1 - p0j - delta), _N.inv_cdf(1 - a / 2), p0j + delta - p0u
    else:
        var, z_a, eff = (p0u + delta) * (1 - p0u - delta), _N.inv_cdf(1 - a / 2), p0u + delta - p0j
    if eff <= 0:
        return {'n_required': None, 'approx': None, 'why': 'BASELINE: the H0 boundary %.6g is not below the minimum effect %.6g; '
                'more healthy-segment requests are needed' % (p0u, p0j + delta)}
    f = _power_fn(kind, p, p0u, p0j, delta, a)
    na = max(1, int(math.ceil(((z_a + z_b) * math.sqrt(max(var, 1e-9)) / eff) ** 2)))
    if na > N_EXACT_CAP:
        return {'n_required': None, 'approx': na, 'why': 'normal approximation %d exceeds the exact-sizing cap %d' % (na, N_EXACT_CAP)}
    hi = int(na * 1.15) + 60
    while f(hi) < power:
        hi *= 2
        if hi > 4 * N_EXACT_CAP:
            return {'n_required': None, 'approx': na, 'why': 'exact power below target up to n = %d' % hi}
    n0 = hi
    for n in range(hi, 0, -1):
        if f(n) < power:
            break
        n0 = n
    return {'n_required': n0, 'n_scan_hi': hi, 'approx': na, 'power_at_n_required': f(n0),
            'power_at_n_required_minus_1': f(n0 - 1) if n0 > 1 else None}


# ---------------------------------------------------------------- the world view (I1 world-profile.v2 + world-measurement.v1)

def _num(value, provenance, source, at=None, **kw):
    r = {'value': value, 'provenance': provenance, 'source': source}
    if at is not None:
        r['at'] = at
    r.update(kw)
    return r


def _fmt(x, f):
    return 'n/a' if x is None else f % x


def _rnd(x, k):
    return None if x is None else round(x, k)


def _why(row):
    w = ['%s: %s' % (k, row['scan'][k]['why']) for k in CHECKS if (row.get('scan') or {}).get(k, {}).get('why')]
    return ('; ' + '; '.join(w)) if w else ''


def _later(a, b):
    return a if _v.ts_epoch(a) >= _v.ts_epoch(b) else b


def _healthy(world_profile, measurement):
    """The I1 pre-injection healthy segment of this world. DesignError (TELEMETRY) when the measurement is absent, belongs to
    another profile or has no usable front-door series."""
    if not isinstance(world_profile, dict) or world_profile.get('schema') != i1.PROFILE_SCHEMA:
        raise DesignError('TELEMETRY', 'world_profile is not an I1 %s record' % i1.PROFILE_SCHEMA,
                          world_profile_records_required=1, world_profile_records_present=0,
                          world_profile_schema_required=i1.PROFILE_SCHEMA,
                          world_profile_schema_present=world_profile.get('schema') if isinstance(world_profile, dict) else None)
    absent = [k for k in ('durations', 'traffic_plan', 'services', 'telemetry', 'telemetry_cadence', 'world')
              if not isinstance(world_profile.get(k), (dict, list))]
    if absent:
        raise DesignError('TELEMETRY', 'world_profile.%s is required' % ', '.join(absent), profile_fields_missing='; '.join(absent),
                          profile_fields_missing_count=len(absent), profile_fields_required=6)
    if measurement is None:
        raise DesignError('TELEMETRY', 'no I1 world-measurement.v1: the target rate and its baseline non-2xx fraction p0 are '
                                       'measured quantities, never declared (n_pred and every check need them)',
                          **_no_measurement_numbers(world_profile))
    if not isinstance(measurement, dict) or measurement.get('schema') != i1.MEASUREMENT_SCHEMA:
        raise DesignError('TELEMETRY', 'measurement is not an I1 %s record' % i1.MEASUREMENT_SCHEMA,
                          **dict(_no_measurement_numbers(world_profile), measurement_schema_required=i1.MEASUREMENT_SCHEMA,
                                 measurement_schema_present=measurement.get('schema') if isinstance(measurement, dict) else None))
    ref = measurement.get('world_profile') or {}
    if ref.get('sha256') != world_profile.get('content_sha256'):
        raise DesignError('TELEMETRY', 'the measurement is of world profile %s, not this one %s'
                          % (ref.get('sha256'), world_profile.get('content_sha256')),
                          **dict(_no_measurement_numbers(world_profile), measurement_profile_sha256_present=ref.get('sha256'),
                                 measurement_profile_sha256_required=world_profile.get('content_sha256')))
    segs = [x for x in measurement.get('segments') or [] if x.get('phase') in i1.PRE_INJECTION_PHASES and '#' not in x.get('evidence_id', '')]
    if len(segs) != 1:
        raise DesignError('TELEMETRY', 'exactly one pre-injection (non-queue) segment is required, found %d' % len(segs),
                          pre_injection_segments_required=1, pre_injection_segments_present=len(segs),
                          segments_present=len(measurement.get('segments') or []))
    seg = segs[0]
    _series(seg, 'target', seg.get('target'))
    for name, s in sorted((seg.get('services') or {}).items()):
        _series(seg, 'services.%s' % name, s)
    dur = world_profile['durations']
    bad = [k for k in ('fault_s', 'observation_s', 'baseline_s', 'recovery_timeout_s')
           if isinstance(dur.get(k), bool) or not isinstance(dur.get(k), (int, float)) or dur[k] <= 0]
    if bad:
        raise DesignError('TELEMETRY', 'world_profile durations.%s is required (a positive number of seconds)' % ', '.join(bad),
                          durations_missing='; '.join(bad), durations_missing_count=len(bad), durations_required=4,
                          **{'%s_present' % k: (dur.get(k) if isinstance(dur.get(k), (int, float)) and not isinstance(dur.get(k), bool)
                                                else None) for k in bad})
    sealed = ((measurement.get('stage') or {}).get('sealed_at'))
    if not isinstance(sealed, str):
        raise DesignError('TELEMETRY', 'measurement stage.sealed_at is required (the prospective bound of every dated parameter)',
                          stage_sealed_at_required=1, stage_sealed_at_present=0)
    if _v.ts_epoch(seg['end']) > _v.ts_epoch(sealed):
        raise DesignError('TELEMETRY', 'segment %s ends %s after the stage seal %s' % (seg.get('evidence_id'), seg['end'], sealed),
                          segment_end=seg['end'], stage_sealed_at=sealed,
                          segment_end_after_seal_s=_v.ts_epoch(seg['end']) - _v.ts_epoch(sealed), segment_end_after_seal_s_max=0)
    return seg, sealed


def _series(seg, what, s):
    req, err = (s or {}).get('requests'), (s or {}).get('errors')
    if not isinstance(req, list) or not isinstance(err, list) or len(req) != len(err) or not req:
        raise DesignError('TELEMETRY', 'segment %s %s requests / errors are not equal-length series' % (seg.get('evidence_id'), what),
                          series=what, requests_windows_present=len(req) if isinstance(req, list) else 0,
                          errors_windows_present=len(err) if isinstance(err, list) else 0, windows_required_min=1)
    bad = sum(1 for x in req + err if not isinstance(x, (int, float)) or isinstance(x, bool) or int(x) != x or x < 0)
    over = sum(1 for r, e in zip(req, err) if isinstance(r, (int, float)) and isinstance(e, (int, float)) and e > r)
    if bad or over:
        raise DesignError('TELEMETRY', 'segment %s %s counts are not non-negative integers with errors <= requests'
                          % (seg.get('evidence_id'), what), series=what, non_integer_or_negative_counts=bad,
                          windows_errors_above_requests=over, windows_present=len(req), invalid_counts_allowed=0)


def _no_measurement_numbers(wp):
    """The quantified gap when no usable measurement exists: the measured series F03 needs (absent: 0 present) and the policy-free
    plan facts of the profile (front door, planned rate, declared fault window)."""
    tp = wp.get('traffic_plan') or {}
    front = (tp.get('front_door') or {}).get('service')
    arena = [s.get('name') for s in wp.get('services') or [] if s.get('kind') == 'deployment' and s.get('role') in ARENA_ROLES]
    plan = (tp.get('front_door') or {}).get('plan_milli_rps') or []
    fault_s = (wp.get('durations') or {}).get('fault_s')
    return {'measurements_required': 1, 'measurements_present': 0, 'pre_injection_segments_required': 1,
            'pre_injection_segments_present': 0,
            'series_missing': 'segment.target.requests; segment.target.errors; segment.namespace.requests; segment.services.<svc> '
                              'for %d non-front-door candidate(s); scrape.gaps_s' % max(0, len(arena) - (1 if front in arena else 0)),
            'target_requests_required_min': 1, 'target_requests_present': 0,
            'candidate_targets_by_topology': len(arena), 'front_door': front,
            'front_door_plan_rps': (max(plan) / 1000.0) if plan else None,
            'fault_s_declared': fault_s if isinstance(fault_s, (int, float)) and not isinstance(fault_s, bool) else None}


def _dispersion(counts):
    """Index of dispersion var / mean of the per-window request counts (MEASURED; 1 for a Poisson stream)."""
    k = len(counts)
    mean = sum(counts) / k
    if k < 2 or mean <= 0:
        return None
    return sum((x - mean) ** 2 for x in counts) / (k - 1) / mean


def _design_effect(seg):
    """The segment's measured design effect of the target (front-door) non-2xx fraction (I1 1.5), floored at 1; 1 when absent."""
    v = (seg.get('design_effect') or {}).get('value')
    return max(1.0, float(v)) if isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(v) else 1.0


def mu_required_d(n_req, q, disp):
    """The predicted mean that reaches n_req with probability >= 1 - q: exact Poisson when the measured dispersion D <= 1, else the
    normal bound mu - z_{1-q} sqrt(D mu) >= n_req (an over-dispersed arrival stream needs a larger margin)."""
    if disp is None or disp <= 1:
        return mu_required(n_req, q)
    z = _N.inv_cdf(1 - q)
    return ((z * math.sqrt(disp) + math.sqrt(z * z * disp + 4 * n_req)) / 2) ** 2


# ---------------------------------------------------------------- the science policy (I3 science-policy.v1)

def _entry_problem(metric, e):
    if e.get('form') == 'relative_to_baseline' and e.get('baseline_quantity') != 'mechanism.nominal_effect.%s' % metric:
        return ('minimum_effect.F03.%s: a relative_to_baseline entry must be relative to mechanism.nominal_effect.%s (got %r)'
                % (metric, metric, e.get('baseline_quantity')))
    return None


def policy_view(policy):
    """(view, missing): the F03 design constants read from an I3 science-policy.v1, and the names of the entries it lacks.
    view is None without a policy. DesignError (POLICY) on an invalid policy. Never a default."""
    if policy is None:
        return None, ['science-policy.v1 (policy kwarg): family_wise.alpha, power, count_assurance, minimum_effect.F03.%s, '
                      'minimum_effect.F03.%s' % (E_METRIC, C_METRIC)]
    why = i3.validate_policy(policy) if isinstance(policy, dict) else ['not an object']
    if why:
        raise DesignError('POLICY', 'the science policy is not a valid I3 science-policy.v1: %s' % '; '.join(why[:3]),
                          policy_problems=len(why), policy_problems_allowed=0, policy_first_problem=why[0][:200])
    ref = {'schema': policy['schema'], 'sha256': policy['content_sha256'], 'policy_id': policy['policy_id'], 'status': policy['status']}
    missing = []
    ca, ca_src = (policy.get('count_assurance') or {}).get('level'), 'count_assurance.level'
    if ca is None and sp.design_note('count_assurance') in (policy.get('notes') or []):
        ca, ca_src = sp.DESIGN['count_assurance'], 'notes: frozen design note count_assurance'
    if ca is None:
        missing.append('count_assurance (I3 1.1 count_assurance.level or the frozen design note)')
    me = (policy.get('minimum_effect') or {}).get('F03') or {}
    entries = {}
    for metric in (E_METRIC, C_METRIC, NS_METRIC):
        if metric not in me:
            if metric != NS_METRIC:          # the namespace measure is A's to size; its entry is optional here
                missing.append('minimum_effect.F03.%s' % metric)
            continue
        bad = _entry_problem(metric, me[metric])
        if bad:
            raise DesignError('POLICY', bad, policy_entry='minimum_effect.F03.%s' % metric,
                              baseline_quantity_present=me[metric].get('baseline_quantity'),
                              baseline_quantity_required='mechanism.nominal_effect.%s' % metric)
        entries[metric] = {'form': me[metric]['form'], 'value': me[metric]['value'],
                           'source': 'science policy %s minimum_effect.F03.%s (%s %g)' % (policy['policy_id'], metric, me[metric]['form'],
                                                                                         me[metric]['value'])}
    view = {'ref': ref, 'alpha_fw': float(policy['family_wise']['alpha']), 'power': float(policy['power']),
            'count_assurance': ca, 'count_assurance_source': ca_src, 'sufficiency_q': None if ca is None else 1.0 - ca,
            'entries': entries,
            'sources': {'alpha_fw': 'science policy %s family_wise.alpha' % policy['policy_id'],
                        'power': 'science policy %s power' % policy['policy_id'],
                        'count_assurance': 'science policy %s %s' % (policy['policy_id'], ca_src),
                        'delta_r': 'minimum_effect.F03.%s: the policy design note (attenuation) makes the same fraction the '
                                   'residual of interest' % E_METRIC}}
    return view, missing


def _effect(entry, nominal):
    if entry is None:
        return None
    return entry['value'] * nominal if entry['form'] == 'relative_to_baseline' else entry['value']


# ---------------------------------------------------------------- the injected fraction (an actuator parameter)

def _error_ppm(error_ppm, sealed):
    """The dated error_ppm parameter: the actuator-source value, or a caller declaration {value, provenance DECLARED, source, at}
    dated at or before the measurement seal. DesignError (MECHANISM) otherwise."""
    if error_ppm is None:
        rec = dict(ERROR_PPM)
    elif isinstance(error_ppm, dict):
        rec = {k: error_ppm.get(k) for k in ('value', 'provenance', 'source', 'at')}
        if rec['provenance'] != 'DECLARED' or not isinstance(rec['source'], str) or not rec['source']:
            raise DesignError('MECHANISM', 'a caller-declared error_ppm is {value, provenance DECLARED, source, at} (got provenance %r): '
                                           'the injected fraction is an actuator parameter, never V1_REFERENCE, MEASURED from an '
                                           'outcome or ESTIMATE' % rec['provenance'],
                              error_ppm_provenance_present=rec['provenance'], error_ppm_provenance_required='DECLARED',
                              error_ppm_source_present=1 if isinstance(rec['source'], str) and rec['source'] else 0)
        try:
            if _v.ts_epoch(rec['at']) > _v.ts_epoch(sealed):
                raise DesignError('MECHANISM', 'error_ppm declared at %s, after the measurement seal %s (not prospective)' % (rec['at'], sealed),
                                  error_ppm_at=rec['at'], stage_sealed_at=sealed,
                                  error_ppm_at_after_seal_s=_v.ts_epoch(rec['at']) - _v.ts_epoch(sealed), error_ppm_at_after_seal_s_max=0)
        except (TypeError, ValueError, AttributeError):
            raise DesignError('MECHANISM', 'error_ppm.at %r is not an RFC 3339 time' % (rec['at'],),
                              error_ppm_at_present=str(rec['at']), error_ppm_at_valid=0, error_ppm_at_required=1)
    elif error_ppm == ERROR_PPM['value'] and not isinstance(error_ppm, bool):
        rec = dict(ERROR_PPM)
    else:
        raise DesignError('MECHANISM', 'error_ppm %r: a value other than the actuator-source %d must be declared as {value, provenance '
                                       'DECLARED, source, at}' % (error_ppm, ERROR_PPM['value']),
                          error_ppm_present=error_ppm if isinstance(error_ppm, (int, float, str, bool)) else str(error_ppm),
                          error_ppm_actuator_source=ERROR_PPM['value'], error_ppm_declaration_fields_present=0,
                          error_ppm_declaration_fields_required=4)
    ppm = rec['value']
    if isinstance(ppm, bool) or not isinstance(ppm, int) or not ERROR_PPM_BOUNDS[0] <= ppm < ERROR_PPM_BOUNDS[1]:
        raise DesignError('MECHANISM', 'error_ppm %r must be an integer in [%d, %d) (f3_errorrate.go bounds; p = 1 leaves no '
                                       'consistency test)' % (ppm, ERROR_PPM_BOUNDS[0], ERROR_PPM_BOUNDS[1]),
                          error_ppm_present=ppm if isinstance(ppm, (int, float, str, bool)) or ppm is None else str(ppm),
                          error_ppm_min=ERROR_PPM_BOUNDS[0], error_ppm_max_exclusive=ERROR_PPM_BOUNDS[1])
    return rec


# ---------------------------------------------------------------- design

def _targets(wp, seg):
    """(candidates [(service, series, series name)], excluded [{service, reason}]) by topology, runtime control and telemetry."""
    front = ((wp['traffic_plan'].get('front_door') or {}).get('service'))
    per = seg.get('services') or {}
    out, excluded = [], []
    for s in wp['services']:
        name = s.get('name')
        rc = s.get('runtime_control')
        series = per.get(name) or (seg['target'] if name == front else None)
        if s.get('kind') != 'deployment':
            excluded.append({'service': name, 'reason': 'kind %s: F03 requires a deployment (families.FAMILIES F03 '
                                                        'requires.workload_kinds)' % s.get('kind')})
        elif s.get('role') not in ARENA_ROLES:
            excluded.append({'service': name, 'reason': 'role %s: not an arena-node service (no SERVICE_ERROR_RATE request hook)' % s.get('role')})
        elif isinstance(rc, dict) and rc.get('value') is False:
            excluded.append({'service': name, 'reason': 'runtime_control false (%s): no runtime intervention path' % rc.get('provenance')})
        elif series is None:
            excluded.append({'service': name, 'reason': 'TELEMETRY: segment %s has no request / error series for %s (segment.services, '
                                                        'I1 rev 1.2); F03 sizes a target on its own measured series' % (seg['evidence_id'], name)})
        elif sum(series['requests']) <= 0:
            excluded.append({'service': name, 'reason': 'TELEMETRY: segment %s measured no request to %s' % (seg['evidence_id'], name)})
        else:
            out.append((s, series, 'segment.target' if (name == front and name not in per) else 'segment.services.%s' % name))
    return out, excluded


def design(world_profile, measurement=None, overrides=None, *, policy=None, error_ppm=None):
    """The F03 binomial design for one I1 world: per-target eligibility, the E / C / R checks sized under the I3 policy, n_pred and
    the verdict. Stamped (content_sha256). Pure and deterministic in its inputs."""
    pv, missing = policy_view(policy)
    seg, sealed = _healthy(world_profile, measurement)
    ppm_rec = _error_ppm(error_ppm, sealed)
    wp = world_profile
    ppm = ppm_rec['value']
    p = ppm / 1e6
    dur = wp['durations']
    tp = wp['traffic_plan']
    cad = wp['telemetry_cadence']
    g = float(max(list(seg['scrape'].get('gaps_s') or []) + [seg['step_s'], cad.get('scrape_interval_s') or 0]))
    t_e, t_r = dur['fault_s'] - 2 * g, dur['observation_s'] - 2 * g
    seg_s = _v.ts_epoch(seg['end']) - _v.ts_epoch(seg['start'])
    sized = pv is not None
    a_fw = pv['alpha_fw'] if sized else None
    a_c = a_fw / M_CHECKS if sized else None
    a_er = a_fw * (M_CHECKS - 1) / M_CHECKS if sized else None
    a_plan = a_er / 2 if sized else None        # the Bonferroni floor of the Holm pair {E, R}
    power = pv['power'] if sized else None
    q = pv['sufficiency_q'] if sized else None
    ent = pv['entries'] if sized else {}
    front_peak = max((tp.get('front_door') or {}).get('plan_milli_rps') or [0])
    targeted = sum(x.get('milli_rps', 0) for x in tp.get('targeted_load') or [])
    headroom = max(0.0, (_v.INGRESS_CEILING_MILLI_RPS - front_peak - targeted) / 1000.0)
    bound = WALL_CLOCK_BOUNDS['episode']
    tel = wp['telemetry']
    signals_ok = 'metrics' in (tel.get('required') or []) + (tel.get('optional') or []) and 'http_requests_total' in (tel.get('metrics') or [])
    poisson = tp.get('model') == 'open_loop_poisson'
    ns_n, ns_k = int(sum(seg['namespace']['requests'])), int(sum(seg['namespace']['errors']))

    cands, excluded = _targets(wp, seg)
    rows = []
    win = {'E': t_e, 'C': t_e, 'R': t_r}
    for s, series, sname in (cands if min(t_e, t_r) > 0 else []):
        n0, k0 = int(sum(series['requests'])), int(sum(series['errors']))
        deff = _design_effect(seg) if sname == 'segment.target' else 1.0
        k0e, n0e = _eff_upper_counts(k0, n0, deff)
        k0l, n0l = _eff_lower_counts(k0, n0, deff)
        rate = n0 / seg_s
        disp = _dispersion(series['requests'])
        p0j = (k0 + 0.5) / (n0 + 1)
        row = {'service': s['name'], 'role': s.get('role'), 'replicas': s.get('replicas'), 'series': sname,
               'baseline': {'evidence_id': seg['evidence_id'], 'segment_sha256': seg['sha256'], 'requests': n0, 'errors': k0,
                            'duration_s': seg_s, 'rate_rps': rate, 'dispersion': disp, 'p0_jeffreys': p0j, 'p0_upper': None,
                            'p0_lower': None, 'design_effect': deff, 'n_effective': n0e, 'k_effective': k0e,
                            'n_effective_lower': n0l, 'k_effective_lower': k0l,
                            'namespace_share': (n0 / ns_n) if ns_n > 0 else None},
               'n_pred': {k: rate * win[k] for k in CHECKS},
               'nominal': {'target_delta': p * (1 - p0j), 'injected_fraction': p, 'expected_fraction': p + (1 - p) * p0j},
               'minimum_effect': {k: None for k in CHECKS}, 'n_required': {k: None for k in CHECKS},
               'mu_required': {k: None for k in CHECKS}, 'n_required_raw': {k: None for k in CHECKS}, 'sufficient': {k: False for k in CHECKS}, 'binding_check': None,
               'rate_required_rps': None, 'targeted_load_headroom_rps': headroom, 'feasible_with_targeted_load': None,
               'fault_s_required': None, 'observation_s_required': None, 'feasible_with_longer_fault': None, 'scan': {}}
        if sized:
            p0u = {'C': cp_upper(k0e, n0e, a_c / 2), 'E': cp_upper(k0e, n0e, a_plan / 2)}
            _, p0l_r, d_r = r_boundary(k0, n0, p, ent.get(E_METRIC), a_plan, deff)
            p0l = {'C': cp_lower(k0l, n0l, a_c / 2), 'R': p0l_r}
            dmin = {'E': _effect(ent.get(E_METRIC), p * (1 - p0u['E'])), 'C': _effect(ent.get(C_METRIC), p + (1 - p) * p0l['C']),
                    'R': d_r}
            bnd = {'E': p0u['E'], 'C': p0u['C'], 'R': p0l['R']}   # the baseline bound each check is tested against
            lv = {'E': a_plan, 'C': a_c, 'R': a_plan}
            need = {}
            for k in CHECKS:
                if dmin[k] is None:
                    need[k] = {'n_required': None, 'why': 'policy entry minimum_effect.F03.%s is missing' % (C_METRIC if k == 'C' else E_METRIC)}
                else:
                    need[k] = n_required(k, p, bnd[k], p0j, dmin[k], lv[k], power)
            # n_required is in effective counts (infl = deff); the raw window must hold n_required x deff attempts
            raw = {k: (None if not v['n_required'] else max(v['n_required'], int(math.ceil(v['n_required'] * deff - 1e-9))))
                   for k, v in need.items()}
            mu = {k: (mu_required_d(raw[k], q, disp) if (raw[k] and q is not None) else None) for k in CHECKS}
            ok = {k: mu[k] is not None and row['n_pred'][k] >= mu[k] for k in CHECKS}
            binding = max(CHECKS, key=lambda k: (math.inf if mu[k] is None else mu[k] / win[k], k))
            rate_req = None if mu[binding] is None else mu[binding] / win[binding]
            fault_req = None if None in (mu['C'], mu['E']) else int(math.ceil(max(mu['C'], mu['E']) / rate + 2 * g))
            obs_req = None if mu['R'] is None else int(math.ceil(mu['R'] / rate + 2 * g))
            longer = None not in (fault_req, obs_req) and (dur['baseline_s'] + max(fault_req, dur['fault_s']) +
                                                           max(obs_req, dur['observation_s']) + dur['recovery_timeout_s']) <= bound
            row['baseline']['p0_upper'] = p0u
            row['baseline']['p0_lower'] = p0l
            row.update(minimum_effect=dmin, n_required={k: v['n_required'] for k, v in need.items()}, n_required_raw=raw,
                       mu_required=mu, sufficient=ok,
                       binding_check=binding, rate_required_rps=rate_req,
                       feasible_with_targeted_load=rate_req is not None and rate + headroom >= rate_req,
                       fault_s_required=fault_req, observation_s_required=obs_req, feasible_with_longer_fault=longer, scan=need)
            nc = metrics.eff_ceil(int(math.floor(row['n_pred']['C'])), deff)   # two-sided: n_eff = ceil(n / infl)
            if nc >= 1:
                lo, hi, t1, pw = check_c(nc, p, p0u['C'], dmin['C'] or 0.0, a_c)
                row['c_region_at_n_pred'] = {'n': nc, 'accept_ratio': [(lo + 1) / nc, (hi - 1) / nc], 'c_lo': lo, 'c_hi': hi,
                                             'sup_type1': t1, 'power': pw if dmin['C'] is not None else None}
        rows.append(row)

    order = lambda r: (-r['baseline']['rate_rps'], r['role'] != 'front_door', r['service'])   # noqa: E731 (busiest; front door on ties)
    eligible = sorted([r for r in rows if all(r['sufficient'].values())], key=order)
    best = sorted(rows, key=order)[0] if rows else None
    if not signals_ok:
        verdict = {'status': 'REFUSED', 'class': 'TELEMETRY',
                   'reason': 'F03 needs the metrics signal with http_requests_total {service, endpoint, status} (profile telemetry '
                             'required %s optional %s metrics %s)' % (tel.get('required'), tel.get('optional'), tel.get('metrics'))}
    elif not poisson:
        verdict = {'status': 'REFUSED', 'class': 'MECHANISM',
                   'reason': 'the n prediction assumes the traffic model open_loop_poisson (traffic_plan.model %r)' % tp.get('model')}
    elif not cands and not any(e['reason'].startswith('TELEMETRY') for e in excluded):
        verdict = {'status': 'REFUSED', 'class': 'TOPOLOGY',
                   'reason': 'no arena-node deployment with runtime control in this world (%d services excluded)' % len(excluded)}
    elif not cands:
        verdict = {'status': 'REFUSED', 'class': 'TELEMETRY',
                   'reason': 'no arena-node deployment has a measured request series in segment %s' % seg['evidence_id']}
    elif min(t_e, t_r) <= 0:
        verdict = {'status': 'REFUSED', 'class': 'STATISTICAL_POWER',
                   'reason': 'INFEASIBLE: the scrape guard 2 g = %g s leaves no window (fault_s %g, observation_s %g)'
                             % (2 * g, dur['fault_s'], dur['observation_s'])}
    elif missing:
        verdict = {'status': 'REFUSED', 'class': 'POLICY', 'best': best['service'], 'policy_missing': list(missing),
                   'reason': ('the science policy lacks %s; F03 sizes no check without it (no default, no V1 value). '
                              'Policy-free facts: the busiest target %s measures %.3f rps (p0 %d/%d) and predicts n = %.1f attempts '
                              'in the %g s effect window' % ('; '.join(missing), best['service'], best['baseline']['rate_rps'],
                                                             best['baseline']['errors'], best['baseline']['requests'],
                                                             best['n_pred']['C'], t_e))}
    elif not eligible:
        bad = [k for k in CHECKS if not best['sufficient'][k]]
        verdict = {'status': 'REFUSED', 'class': 'STATISTICAL_POWER', 'best': best['service'],
                   'reason': ('INFEASIBLE: the busiest eligible target %s (%.3f rps measured) predicts n = %.1f attempts in the %g s '
                              'effect window; check(s) %s need P(N >= n_required) >= %.2f, a predicted mean >= %s (n_required '
                              'C %s, E %s, R %s%s); it needs %s rps, or fault_s >= %s s at the measured rate'
                              % (best['service'], best['baseline']['rate_rps'], best['n_pred']['C'], t_e, '/'.join(bad),
                                 1 - q, _fmt(best['mu_required'][best['binding_check']], '%.1f'),
                                 best['n_required']['C'], best['n_required']['E'], best['n_required']['R'], _why(best),
                                 _fmt(best['rate_required_rps'], '%.3f'), _fmt(best['fault_s_required'], '%d')))}
    else:
        verdict = {'status': 'REQUIREMENTS', 'class': None, 'reason': None}
    primary = eligible[0] if eligible else best

    rec = {'schema': DESIGN_SCHEMA, 'family': 'F03', 'actuator': 'F-ERROR-RATE',
           'rule': {'rule_id': RULE_ID, 'version': RULE_VERSION, 'rule_sha256': RULE_SHA256, 'governing_check': 'F03-C'},
           'world': {'world_id': wp['world']['world_id'], 'world_profile': _v.ref(wp), 'measurement': _v.ref(measurement),
                     'overrides_sha256': common.sha256_obj(overrides) if overrides is not None else None,
                     'segment': {'evidence_id': seg['evidence_id'], 'sha256': seg['sha256'], 'end': seg['end']}, 'sealed_at': sealed},
           'policy': {'ref': pv['ref'] if sized else None, 'alpha_fw': a_fw, 'power': power,
                      'count_assurance': pv['count_assurance'] if sized else None, 'sufficiency_q': q,
                      'entries': ent, 'sources': pv['sources'] if sized else {}, 'missing': list(missing)},
           'mechanism': {'error_ppm': dict(ppm_rec), 'p': p, 'coverage': dict(COVERAGE),
                         'pi_model': 'pi = p + (1 - p) p0 (attempt-level Bernoulli(p), registry.go Request / server.go DBLV-001)',
                         'dispersion_phi': _num(1, 'DECLARED', 'per-attempt independent draws (mechanism)', COVERAGE['at']),
                         'v1_phi_hat_sensitivity': _num(1.70, 'V1_REFERENCE', 'F03-V2-RESOLUTION section 2 (not significant); '
                                                        'sensitivity label, feeds nothing')},
           'windows': {'scrape_guard_s': _num(g, 'MEASURED', 'max(segment scrape gaps, step_s, telemetry_cadence.scrape_interval_s)',
                                              seg['end'], evidence_id=seg['evidence_id']),
                       'effect_window_s': t_e, 'recovery_window_s': t_r,
                       'rule': 'counts only between scrape instants strictly inside [applied_at, deadline] (effect) and '
                               '[cleared_at, cleared_at + observation_s] (recovery); length >= duration - 2 g'},
           'baseline_design_effect': {'front_door': _num(_design_effect(seg), 'MEASURED', (seg.get('design_effect') or {}).get('method')
                                                         or 'no measured design_effect in the segment: 1 (mechanism model)',
                                                         seg['end'], evidence_id=seg['evidence_id']),
                                      'rule': 'p0 bounds at n0 / deff requests (front door); deff = 1 elsewhere'},
           'arrivals': {'rule': 'per target: exact Poisson margin when its measured dispersion D <= 1, else mu - z sqrt(D mu) >= n_required'},
           'namespace': {'requests': ns_n, 'errors': ns_k, 'evidence_id': seg['evidence_id']},
           'family_wise': {'method': 'C fixed share + Holm(E, R)', 'alpha_fw': a_fw, 'm': M_CHECKS,
                           'alpha_c': a_c, 'alpha_er': a_er, 'planning_alpha_e_r': a_plan,
                           'controlled': 'P(at least one false rejection among the episode checks whose H0 is true) <= alpha_fw '
                                         '(Bonferroni across {C} at alpha_fw / m and the Holm pair {E, R} at alpha_fw (m - 1) / m). '
                                         'Not a per-check or per-episode 5 % claim; an exact injector is falsely FAILed by C '
                                         'with probability <= alpha_c.',
                           'plain_holm_note': 'plain Holm over {E, C, R} would test C at up to alpha_fw after E and R reject'},
           'checks': [
               {'id': 'F03-E', 'metric': E_METRIC, 'h0': 'pi_w <= p0', 'h1': 'pi_w > p0',
                'direction': 'increase', 'meaning': 'the target non-2xx proportion rose under the fault (effect established)',
                'test': 'exact one-sided upper tail vs p0_U (Clopper-Pearson at 1 - a/2), level a/2, on I10 1.8 directional '
                        'effective counts at infl = deff', 'alpha_holm_floor': a_plan,
                'minimum_effect': 'policy minimum_effect.F03.%s on the nominal p (1 - p0_U) (per target)' % E_METRIC,
                'rejection_means': 'PASS'},
               {'id': 'F03-C', 'metric': C_METRIC, 'h0': 'pi_w in [p, p + (1 - p) p0]',
                'h1': 'distance(pi_w, [p, p + (1 - p) p0]) >= Delta_C', 'direction': 'two-sided', 'governing': True,
                'meaning': 'the realised fraction is consistent with the injected one (the governing C of F03-C4-V2 version 2)',
                'test': 'exact two-sided at the realised n: lower tail at p, upper at p + (1 - p) p0_U (p0_U at 1 - a/2), each '
                        'tail alpha_C / 4', 'alpha_fixed_share': a_c,
                'minimum_effect': 'policy minimum_effect.F03.%s on the nominal expected fraction p + (1 - p) p0 at p0 = p0_L (the '
                                  'demanding end)' % C_METRIC, 'rejection_means': 'FAIL'},
               {'id': 'F03-R', 'metric': E_METRIC, 'h0': 'pi_post >= p0 + delta_R', 'h1': 'pi_post < p0 + delta_R',
                'direction': 'decrease', 'meaning': 'after the TTL removal the target returned to its baseline (recovered)',
                'test': 'exact one-sided lower tail at p0_L + delta_R (p0_L the Clopper-Pearson LOWER bound at 1 - a/2: the '
                        'conservative end for a PASS-on-rejection test), level a/2; union bound P(false recovered) <= a',
                'alpha_holm_floor': a_plan,
                'minimum_effect': 'policy minimum_effect.F03.%s (residual of interest) on p (1 - p0_L)' % E_METRIC,
                'rejection_means': 'PASS'}],
           'sufficiency': {'pre_run': 'INFEASIBLE unless P(N >= n_required) >= count_assurance for E, C and R (N ~ the measured '
                                      'arrival law)',
                           'post_run': 'a rejection is valid at any n; a non-rejection at a realised n with exact power < target is '
                                       'INCONCLUSIVE', 'q': q, 'n_pred': 'measured healthy target rate x window (no retry '
                                       'inflation: a lower bound on the realised n)'},
           'targets': rows, 'primary_target': primary['service'] if primary else None, 'excluded': excluded, 'verdict': verdict,
           'v1_reference': _v1_reference(p, rows), 'episode_wall_clock_bound_s': bound}
    return common.stamp(rec)


@functools.lru_cache(maxsize=8)
def _v1_floor(p):
    from ..rules import f03_c4v2
    return f03_c4v2.derive_floor(p)['n_min']


def _v1_reference(p, rows):
    """The registered C4 (+-0.05, class B) beside the derived check: comparative only, never governing."""
    from ..rules import f03_c4v2
    out = {'provenance': 'V1_REFERENCE', 'governing': False, 'c4_tolerance': 0.05, 'rule_sha256': f03_c4v2.RULE_SHA256,
           'note': 'the fixed +-0.05 band has an n-dependent false-fail rate alpha_v1(n); the derived C check has a fixed one'}
    if p == 0.5:
        out['dossier_floor_n_min'] = _v1_floor(p)
    out['alpha_v1_at_n_pred'] = {r['service']: f03_c4v2.alpha(max(1, int(r['n_pred']['C'])), p) for r in rows}
    return out


# ---------------------------------------------------------------- reference arithmetic for the evaluator (F owns the verdict)

def judge(d, service, k, n, k_post, n_post):
    """E / C / R outcomes on realised counts under the frozen design d: per check PASS / FAIL / INCONCLUSIVE with exact p-values;
    C at its fixed share (band from alpha_C and the realised n), the E / R pair by Holm. Every window test runs on the I10 1.8
    directional effective counts at infl = the target's measured design effect: E (binomial_upper) k floor / n ceil; R (PASS on a
    small count) k ceil / n floor; C (binomial_two_sided) n ceil and the larger p-value over k floor / ceil. A check whose minimum
    effect is unsized (policy entry missing) has no power and never PASSes (C) or FAILs (E, R) on a non-rejection. Reference
    arithmetic only: the independent evaluator (F) owns the verdict. ValueError when the design was made without a policy."""
    (row,) = [r for r in d['targets'] if r['service'] == service]
    fw, pol, p = d['family_wise'], d['policy'], d['mechanism']['p']
    if fw['alpha_c'] is None or not row['baseline'].get('p0_upper'):
        raise ValueError('the F03 design %s carries no science policy: no check can be judged' % d.get('content_sha256', '?')[:12])
    b = row['baseline']
    infl = b['design_effect']
    p0u, p0l, p0j = b['p0_upper'], b['p0_lower'], b['p0_jeffreys']
    dmin = row['minimum_effect']
    p_hi = _clip(p + (1 - p) * p0u['C'])
    out = {}
    tc = metrics.effective_counts('binomial_two_sided', infl, k_w=k, n_w=n)
    nc = max(1, tc['n_w'])
    tail = max(min(cdf(min(x, nc), nc, p), sf(min(x, nc), nc, p_hi)) for x in tc['k_w'])
    pw_c = check_c(nc, p, p0u['C'], dmin['C'], fw['alpha_c'])[3] if dmin['C'] is not None else 0.0
    rej_c = tail <= fw['alpha_c'] / 4
    out['F03-C'] = {'tail_p': tail, 'level': fw['alpha_c'] / 4, 'power_at_n': pw_c, 'ratio': k / n, 'k_eff': tc['k_w'], 'n_eff': nc,
                    'status': 'FAIL' if rej_c else ('PASS' if pw_c >= pol['power'] else 'INCONCLUSIVE')}
    # Holm over {E, R}: each check spends half of its rank level on its baseline bound, so its test level is half the Holm level
    te = metrics.effective_counts('binomial_upper', infl, k_w=k, n_w=n, k_b=b['errors'], n_b=b['requests'])
    ne = max(1, te['n_w'])
    ke = min(te['k_w'], ne)
    nr = max(1, metrics.eff_floor(n_post, infl))
    kr = min(nr, metrics.eff_ceil(k_post, infl))
    pw_e = check_e(ne, p0u['E'], p0j, dmin['E'], fw['alpha_er'] / 2)[2] if dmin['E'] is not None else 0.0
    pw_r = check_r(nr, p0l['R'], p0j, dmin['R'], fw['alpha_er'] / 2)[2] if dmin['R'] is not None else 0.0
    d_r = dmin['R'] if dmin['R'] is not None else 0.0
    tests = sorted([('F03-E', sf(ke, ne, _clip(p0u['E'])), pw_e, ke, ne),
                    ('F03-R', cdf(kr, nr, _clip(p0l['R'] + d_r)), pw_r, kr, nr)], key=lambda x: (x[1], x[0]))
    alive = True
    for i, (cid, pv, pw, ke_, ne_) in enumerate(tests):
        lvl = fw['alpha_er'] / (len(tests) - i) / 2
        rej = alive and pv <= lvl
        alive = rej
        out[cid] = {'p_value': pv, 'level': lvl, 'power_at_n': pw, 'k_eff': ke_, 'n_eff': ne_,
                    'status': 'PASS' if rej else ('FAIL' if pw >= pol['power'] else 'INCONCLUSIVE')}
    return out


# ---------------------------------------------------------------- the adapter

REQUIRES = {'workload_kinds': ['deployment'], 'rbac': [], 'technology': [], 'runtime_control': True}
SIGNALS = [
    {'metric': E_METRIC, 'role': 'effect', 'direction': 'increase', 'series': 'target',
     'notes': 'F03-E: target non-2xx proportion (window) vs the pre-injection baseline'},
    {'metric': 'target_non2xx_exact_binomial', 'role': 'effect', 'direction': 'increase', 'series': 'target',
     'notes': 'F03-E exact one-sided binomial vs the baseline upper bound p0_U'},
    {'metric': NS_METRIC, 'role': 'effect', 'direction': 'increase', 'series': 'namespace',
     'notes': 'namespace non-2xx effect: the target share of namespace requests answered 500'},
    {'metric': C_METRIC, 'role': 'mechanism', 'direction': 'increase', 'series': 'target',
     'notes': 'F03-C (governing, F03-C4-V2 v2): TWO-SIDED exact binomial of the realised vs the injected fraction (the direction '
              'field cannot say two-sided)'},
    {'metric': E_METRIC, 'role': 'recovery', 'direction': 'decrease', 'series': 'target',
     'notes': 'F03-R: post-clear target non-2xx back below p0_L + delta_R (the conservative baseline end)'},
    {'metric': E_METRIC, 'role': 'quiescence', 'direction': 'increase', 'series': 'target',
     'notes': 'pre-injection: the target is not elevated against its baseline (the p0 every check uses)'}]
MECHANISM_TEXT = ('a fraction p = error_ppm / 1e6 of target business attempts answered 500, per attempt (FNV-64a of trace/span id); '
                  'target-native TTL removal; pi = p + (1 - p) p0')
ELIGIBILITY_RULE = ('an arena-node deployment with runtime control and its own measured request / error series (segment.target for '
                    'the front door, segment.services otherwise), whose predicted window attempt count reaches every check\'s '
                    'n_required with probability >= the policy count_assurance')


def _key(svc):
    return svc.replace('-', '_')[:40]


def _measures(d, r):
    """I2 rev 1.2 measures[] for the primary target r: scalar params only; each names nominal_effect (A applies rho)."""
    pol, fw, p = d['policy'], d['family_wise'], d['mechanism']['p']
    b = r['baseline']
    p0u = b['p0_upper'] or {}
    p0l = b['p0_lower'] or {}
    pid = (pol['ref'] or {}).get('policy_id')

    def src(metric):
        e = pol['entries'].get(metric)
        return e['source'] if e else 'MISSING: minimum_effect.F03.%s (policy %s)' % (metric, pid or 'not given')
    common_p = {'target': r['service'], 'series': r['series'], 'evidence_id': b['evidence_id'], 'error_ppm': d['mechanism']['error_ppm']['value'],
                'injected_error_fraction': p, 'injected_error_fraction_provenance': d['mechanism']['error_ppm']['provenance'],
                'injected_error_fraction_source': d['mechanism']['error_ppm']['source'], 'coverage': d['mechanism']['coverage']['value'],
                'baseline_requests': b['requests'], 'baseline_errors': b['errors'], 'baseline_non2xx': _rnd(b['p0_jeffreys'], 9),
                'policy_id': pid, 'policy_sha256': (pol['ref'] or {}).get('sha256')}
    nom_t = p * (1 - b['p0_jeffreys'])
    share = b['namespace_share']
    ns = d['namespace']
    out = [
        {'id': 'F03-M-E', 'role': 'effect', 'metric': E_METRIC, 'direction': 'increase', 'window': 'effect',
         'definition': 'target non-2xx proportion over the effect window minus its pre-injection baseline; exact one-sided upper-tail '
                       'binomial of k / n against p0_U at the Holm floor alpha_fw / 3 (half spent on p0_U), on I10 1.8 directional '
                       'effective counts at infl = the measured design effect (k_w floor, n_w ceil, k_B ceil, n_B floor)',
         'params': dict(common_p, nominal_effect=_rnd(nom_t, 9), nominal_effect_unit='ratio',
                        nominal_effect_formula='error_fraction x coverage x (1 - p0) = pi - p0, pi = p + (1 - p) p0',
                        minimum_effect=_rnd(r['minimum_effect']['E'], 9), minimum_effect_source=src(E_METRIC),
                        baseline_non2xx_upper=_rnd(p0u.get('E'), 9), inflation=b['design_effect'],
                        alpha_planning=fw['planning_alpha_e_r'],
                        n_required=r['n_required']['E'], n_pred=_rnd(r['n_pred']['E'], 3), window_s=d['windows']['effect_window_s'])},
        {'id': 'F03-M-C', 'role': 'effect', 'metric': C_METRIC, 'direction': 'increase', 'window': 'effect',
         'definition': 'GOVERNING F03-C (rules/f03_c4v2.py version 2): two-sided exact binomial of the realised target non-2xx '
                       'count k at the realised n against the injected fraction composed with the baseline, H0 pi in [p, p + (1 - p) '
                       'p0_U]; FAIL when min(P(X <= k | p), P(X >= k | p + (1 - p) p0_U)) <= alpha_C / 4, alpha_C = alpha_fw / 3; '
                       'INCONCLUSIVE when the power at Delta_C is below the policy power; +-0.05 is a V1 reference only',
         'params': dict(common_p, two_sided=True, rejection_means='FAIL', governing=True, rule_id=RULE_ID, rule_version=RULE_VERSION,
                        rule_sha256=RULE_SHA256, nominal_effect=_rnd(p + (1 - p) * b['p0_jeffreys'], 9), nominal_effect_unit='fraction',
                        nominal_effect_formula='I10 1.5 expected fraction under injection p + (1 - p) p0, p = error_ppm / 1e6, p0 the '
                                               'measured healthy baseline fraction (Jeffreys point); it lies in the composite null '
                                               '[null_lo, null_hi] = [p, p + (1 - p) p0_U]',
                        nominal_target_delta=_rnd(nom_t, 9), baseline_non2xx_lower=_rnd(p0l.get('C'), 9),
                        baseline_design_effect=b['design_effect'],
                        null_lo=p, null_hi=_rnd(None if not p0u else p + (1 - p) * p0u['C'], 9),
                        baseline_non2xx_upper=_rnd(p0u.get('C'), 9), alpha_c=fw['alpha_c'],
                        tail_level=None if fw['alpha_c'] is None else fw['alpha_c'] / 4,
                        minimum_effect=_rnd(r['minimum_effect']['C'], 9), minimum_effect_source=src(C_METRIC),
                        minimum_effect_formula='policy value x (p + (1 - p) p0_L) (relative_to_baseline) or the absolute value',
                        n_required=r['n_required']['C'], n_pred=_rnd(r['n_pred']['C'], 3), band='alpha_C and the realised n',
                        v1_reference_tolerance=0.05, v1_reference_governing=False)},
        {'id': 'F03-M-NS', 'role': 'effect', 'metric': NS_METRIC, 'direction': 'increase', 'window': 'effect',
         'definition': 'namespace non-2xx ratio over the effect window minus its pre-injection baseline: the injected target errors '
                       'diluted by the target share of namespace requests',
         'params': dict(common_p, nominal_effect=_rnd(None if share is None else share * nom_t, 9), nominal_effect_unit='ratio',
                        nominal_effect_formula='target share s x error_fraction x coverage x (1 - p0); a lower bound when the other '
                                               'services\' baseline non-2xx ratio is at most the faulted namespace ratio (attempts '
                                               'the fault removes downstream, or adds by retry, only raise it)',
                        target_namespace_share=_rnd(share, 9), namespace_requests=ns['requests'], namespace_errors=ns['errors'],
                        minimum_effect=_rnd(None if share is None else _effect(pol['entries'].get(NS_METRIC), share * nom_t), 9),
                        minimum_effect_source=src(NS_METRIC),
                        window_s=d['windows']['effect_window_s'])},
        {'id': 'F03-M-R', 'role': 'recovery', 'metric': E_METRIC, 'direction': 'decrease', 'window': 'recovery',
         'definition': 'target non-2xx proportion over the post-clear window back below b = p0_L + delta_R(p0_L), p0_L the '
                       'Clopper-Pearson LOWER bound of the baseline (a rejection means recovered, so the baseline is charged in the '
                       'conservative direction; union bound P(false recovered) <= alpha); exact one-sided lower-tail binomial at the '
                       'Holm floor on effective counts (k ceil, n floor at infl = deff)',
         'params': dict(common_p, nominal_effect=_rnd(nom_t, 9), nominal_effect_unit='ratio',
                        nominal_effect_formula='the effect to be removed: error_fraction x coverage x (1 - p0)',
                        residual_of_interest=_rnd(r['minimum_effect']['R'], 9), minimum_effect_source=src(E_METRIC),
                        baseline_non2xx_lower=_rnd(p0l.get('R'), 9), test_boundary=_rnd(None if p0l.get('R') is None or r['minimum_effect']['R'] is None
                                                                                       else p0l['R'] + r['minimum_effect']['R'], 9),
                        baseline_bound_direction='lower (conservative for PASS on rejection)', inflation=b['design_effect'],
                        alpha_planning=fw['planning_alpha_e_r'],
                        n_required=r['n_required']['R'], n_pred=_rnd(r['n_pred']['R'], 3), window_s=d['windows']['recovery_window_s'])}]
    return out


SAFETY_SCREENS = [
    {'id': 'F03-S-HOLD', 'class': 'AUTHORIZATION', 'enforced_at': 'LIVE_GATE',
     'description': 'operator hold F03-C4-V2-U123: AUTHORIZATION_REQUIRED until the authorization lifts it with the verified '
                    'LIFT-F03-C4-V2 record (rule version 2); never a planning refusal', 'ref': 'families/f03.py HOLD; base.hold_problems'},
    {'id': 'F03-S-REBLOCK', 'class': 'ADMISSION', 'enforced_at': 'ADMISSION',
     'description': 'F03-C4-V2 ledger: any V2 F03-C FAIL or a pooled-calibration tripwire breach re-blocks F03 permanently for V2',
     'ref': 'rules/f03_c4v2.py state / admission_causes (rule sha256 %s)' % RULE_SHA256},
    {'id': 'F03-S-POWER', 'class': 'ADMISSION', 'enforced_at': 'ADMISSION',
     'description': 'refuse-only power screen from the frozen design: n_pred >= n_required[C]; no design = CANNOT_MEET',
     'ref': 'rules/f03_c4v2.py screen_power'},
    {'id': 'F03-S-PPM', 'class': 'SAFETY_CEILING', 'enforced_at': 'PLANNING',
     'description': 'error_ppm an integer in [1, 1e6) (actuator ParamBound; p = 1 leaves no consistency test)',
     'ref': 'arena/internal/fault/actuator/f3_errorrate.go defF3 ParamBound'}]


class F03Adapter(FamilyAdapter):
    code, family, actuator = 'F03', 'SERVICE_ERROR', 'F-ERROR-RATE'
    refusal = (NO_Q01 + '; F03 has no fault-only template or Q01 binding: it runs only under a derived V2 contract from '
               'requirements() (I2), and its F03-C4-V2 / U123 hold is enforced at authorization (AUTHORIZATION_REQUIRED), not here')
    remediation = dict(REMEDIATION)
    catalogue = 'v2'            # observe-only: restart_workload is decided with execute=false, never run
    restart_workload = True
    holds = (dict(HOLD),)

    def design(self, world_profile, measurement=None, overrides=None, *, policy=None, error_ppm=None):
        return design(world_profile, measurement, overrides, policy=policy, error_ppm=error_ppm)

    def requirements(self, world_profile, measurement=None, overrides=None, *, policy=None, error_ppm=None):
        """I2 fault-requirements.v1 for one I1 world: REQUIREMENTS or a quantified REFUSED (base i2_record / i2_refusal)."""
        common_fields = {'requires': dict(REQUIRES), 'signals': [dict(x) for x in SIGNALS], 'observable_signals': ['metrics'],
                         'authority_refs': [{'path': 'ops/factory/v2/rules/f03_c4v2.py#RULE', 'sha256': RULE_SHA256}],
                         'safety_screens': [dict(x) for x in SAFETY_SCREENS]}
        moves = {E_METRIC: 'increase', NS_METRIC: 'increase'}
        try:
            d = design(world_profile, measurement, overrides, policy=policy, error_ppm=error_ppm)
        except DesignError as e:
            nums = dict(e.numbers) or {'design_inputs_rejected': 1}   # never an unquantified refusal
            return self.i2_refusal(world_profile, e.cls, 'F03 cannot design on this input: %s' % e, nums,
                                   mechanism={'description': MECHANISM_TEXT, 'moves': moves,
                                              'params': {'error_ppm': dict(ERROR_PPM), 'coverage': dict(COVERAGE)}},
                                   notes=['no binomial design: the input was refused before sizing'], **common_fields)
        rows = d['targets']
        ok = [r for r in rows if all(r['sufficient'].values())]
        excluded = list(d['excluded'])
        for r in rows:
            if r not in ok:
                bk = r['binding_check']
                if bk is None:
                    excluded.append({'service': r['service'], 'reason': 'UNSIZED: %s' % '; '.join(d['policy']['missing'])})
                    continue
                bad = [k for k in CHECKS if not r['sufficient'][k]]
                excluded.append({'service': r['service'], 'reason': 'INFEASIBLE %s: n_pred %.1f < predicted mean %s needed for '
                                 'n_required %s (%s%s; rate %.3f rps, needs %s rps or fault_s >= %s s)'
                                 % ('/'.join(bad), r['n_pred'][bk], _fmt(r['mu_required'][bk], '%.1f'), r['n_required'][bk], bk,
                                    _why(r), r['baseline']['rate_rps'], _fmt(r['rate_required_rps'], '%.3f'),
                                    _fmt(r['fault_s_required'], '%d'))})
        seg, wp = d['world']['segment'], world_profile
        prof_at = wp['produced_at']
        win_at = _later(prof_at, seg['end'])
        ev = seg['evidence_id']
        params = {'error_ppm': dict(d['mechanism']['error_ppm']),
                  'error_fraction': _num(d['mechanism']['p'], 'DECLARED', 'error_ppm / 1e6 (the actuator parameter error_ppm: %s)'
                                         % d['mechanism']['error_ppm']['source'], d['mechanism']['error_ppm']['at']),
                  'coverage': dict(d['mechanism']['coverage']),
                  'fault_duration_s': _num(wp['durations']['fault_s'], 'DECLARED', 'world profile durations.fault_s', prof_at),
                  'observation_s': _num(wp['durations']['observation_s'], 'DECLARED', 'world profile durations.observation_s', prof_at),
                  'effect_window_s': _num(d['windows']['effect_window_s'], 'ESTIMATE', 'derived: fault_s - 2 x scrape_guard_s', win_at),
                  'recovery_window_s': _num(d['windows']['recovery_window_s'], 'ESTIMATE', 'derived: observation_s - 2 x scrape_guard_s',
                                            win_at),
                  'scrape_guard_s': dict(d['windows']['scrape_guard_s'])}
        prim = [r for r in rows if r['service'] == d['primary_target']]
        if prim:
            b = prim[0]['baseline']
            params.update({
                'target_rate_rps': _num(b['rate_rps'], 'MEASURED', '%s requests / segment seconds (%s)' % (prim[0]['series'], prim[0]['service']),
                                        seg['end'], evidence_id=ev, n=b['requests']),
                'target_baseline_non2xx': _num(b['p0_jeffreys'], 'MEASURED', 'Jeffreys point (k0 + 0.5) / (n0 + 1) of %s (%s)'
                                               % (prim[0]['series'], prim[0]['service']), seg['end'], evidence_id=ev, n=b['requests'])})
            if b['namespace_share'] is not None:
                params['target_namespace_share'] = _num(b['namespace_share'], 'MEASURED', 'target requests / namespace requests',
                                                        seg['end'], evidence_id=ev, n=d['namespace']['requests'])
        fields = dict(common_fields,
                      target_eligibility={'rule': ELIGIBILITY_RULE, 'excluded': excluded,
                                          'eligible': [{'service': r['service'], 'slot': None, 'kind': 'service'} for r in ok]},
                      mechanism={'description': MECHANISM_TEXT, 'moves': moves, 'params': params},
                      derivation={'method': 'families/f03.py design (exact binomial E / C / R under the I3 science policy)',
                                  'inputs': [_v.ref(wp), d['world']['measurement']] + ([{'schema': d['policy']['ref']['schema'],
                                                                                         'sha256': d['policy']['ref']['sha256']}]
                                                                                       if d['policy']['ref'] else []),
                                  'formula': 'n_required = the smallest n with exact power >= policy power at the policy minimum effect '
                                             'for every n above it; eligible when P(Poisson(rate x window) >= n_required) >= '
                                             'count_assurance for E, C and R'},
                      notes=['binomial design %s sha256 %s (E / C / R checks, n_required, n_pred, V1 reference)'
                             % (DESIGN_SCHEMA, d['content_sha256']),
                             'governing C: %s version %d sha256 %s; +-0.05 is a V1 reference only' % (RULE_ID, RULE_VERSION, RULE_SHA256),
                             'I10 binomial_fraction_consistency states the expected fraction as p0 + error_ppm / 1e6; the mechanism '
                             'fraction is p + (1 - p) p0 (F03-M-C null_hi), a catalogue correction requested from the lead'])
        if prim:
            fields['measures'] = _measures(d, prim[0])
        if ok:
            (r,) = [x for x in ok if x['service'] == d['primary_target']]
            fields['effect_window_s'] = d['windows']['effect_window_s']
            fields['contract_bounds'] = {
                'f03.%s.fault_s' % _key(r['service']): {'lo': r['fault_s_required'], 'unit': 's', 'class': 'STATISTICAL_POWER',
                                                        'detail': 'fault_s at which the measured rate reaches n_required for C and E '
                                                                  'with probability >= count_assurance'},
                'f03.%s.observation_s' % _key(r['service']): {'lo': r['observation_s_required'], 'unit': 's', 'class': 'STATISTICAL_POWER',
                                                              'detail': 'observation_s at which the measured rate reaches n_required for R'},
                'f03.%s.target_rps' % _key(r['service']): {'lo': round(r['rate_required_rps'], 6), 'unit': 'rps', 'class': 'STATISTICAL_POWER',
                                                           'detail': 'target attempt rate at which the binding check %s reaches '
                                                                     'n_required in its window' % r['binding_check']}}
        v = d['verdict']
        if v['status'] == 'REQUIREMENTS':
            return self.i2_record(world_profile, **fields)
        nums = {'error_ppm': d['mechanism']['error_ppm']['value'], 'alpha_fw': d['policy']['alpha_fw'],
                'alpha_c': d['family_wise']['alpha_c'], 'power': d['policy']['power'],
                'effect_window_s': d['windows']['effect_window_s'], 'recovery_window_s': d['windows']['recovery_window_s'],
                'scrape_guard_s': d['windows']['scrape_guard_s']['value'], 'eligible_topology': len(rows)}
        if v.get('policy_missing'):
            nums['policy_missing'] = '; '.join(v['policy_missing'])
        if v.get('best'):
            (b,) = [r for r in rows if r['service'] == v['best']]
            nums.update({'target': b['service'], 'rate_rps': round(b['baseline']['rate_rps'], 6),
                         'baseline_errors': b['baseline']['errors'], 'baseline_requests': b['baseline']['requests'],
                         'n_pred': round(b['n_pred']['C'], 3), 'n_required_c': b['n_required']['C'],
                         'n_required_e': b['n_required']['E'], 'n_required_r': b['n_required']['R'],
                         'mu_required': _rnd(b['mu_required'][b['binding_check']], 3) if b['binding_check'] else None,
                         'binding_check': b['binding_check'],
                         'rate_required_rps': _rnd(b['rate_required_rps'], 6),
                         'targeted_load_headroom_rps': round(b['targeted_load_headroom_rps'], 6),
                         'feasible_with_targeted_load': b['feasible_with_targeted_load'],
                         'fault_s_required': b['fault_s_required'], 'feasible_with_longer_fault': b['feasible_with_longer_fault'],
                         'alpha_v1_at_n_pred': round(d['v1_reference']['alpha_v1_at_n_pred'][b['service']], 6)})
        return self.i2_refusal(world_profile, v['class'], v['reason'], nums, **fields)
