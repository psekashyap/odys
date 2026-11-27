"""F01 family adapter (families/f01.py, owned by family workstream C-F01): F-POD-CRASH (kubernetes.pod_crash, pod_count 1).

Mechanism (arena/internal/fault/actuator/f1_podcrash.go, fault/live/kube.go): the actuator journals the target pod's uid and the
Deployment's prior Ready uids, then deletes exactly that pod. The ReplicaSet controller creates a replacement; the fault clears
(RecoveryMode CONTROLLER_RECONCILE) only when the controller confirms the Deployment is back at desired Ready replicas, and the
journal records that instant (ready_at). The disruption is D = ready_at - applied_at. During D:
  - the Deployment's Ready count is spec - 1 (ReplicaSet readyReplicas drops at deletion: terminating pods are inactive);
  - with replicas == 1 the Service has no endpoint: every synchronous in-world call to the target fails fast;
  - with replicas > 1 the endpoints controller removes the pod and the remaining replicas serve; only calls in flight on the
    deleted pod fail, so the mechanism implies no caller-visible error excess.

I2 hook: requirements(world_profile, measurement=None, overrides=None, *, policy=None) -> fault-requirements.v1 rev 1.2 (base
i2_record / i2_refusal) with measures[] (I10 metric names), safety_screens[] and contract_bounds{}. derivation(...) returns the full
derivation behind it (every channel, power, window and Holm share per eligible target). Both are pure: no file, clock or cluster
read beyond the hold record sha in i2_identity. `overrides` is accepted for the hook signature; F01 reads nothing from it.

INPUTS (all pre-injection, same world; every mechanism parameter is {value, provenance, source, at[, evidence_id]}, `at` at or
before the measurement seal):
  I1 measurement.gate_a (Gate-A of the same world, provenance MEASURED only; a V1_REFERENCE / DECLARED / ESTIMATE value is not used)
    crash_to_ready_s          nominal disruption D; gate_a.per_service.<target>.crash_to_ready_s (I1 1.4) governs for its target,
                              else the world-level value. D_lo = ci[0] (else value) drives every minimum effect (a shorter D is
                              less visible: the pessimistic end); D_hi = ci[1] (else value) drives the replacement windows.
    harness_check_latency_s   (I1 1.5; per_service governs) the measured upper bound of one recovery check, issue to verdict: added
                              to the F01-M-SERVING and F01-M-READY verdict windows (absent: not added, and noted).
    kube_state_scrape_gaps_s  kube-state cadence g_ks = ci[1] (else value) of the readiness gauge (I1 1.4: the max gap, an upper
                              bound; the uniform-gap model at the max gap is a lower bound on the visibility power).
    pod_churn_per_min         spontaneous pod replacements in the namespace (applied in full to the target: conservative). rho_ub
                              = ci[1] / 60 when given, else the one-sided Poisson upper bound (policy CI level) of the count
                              value x T / 60 over the healthy segment exposure T.
  I1 healthy segment          scrape.gaps_s (app scrape cadence: counters and `up`); segment.services{svc} (target call rate and
                              healthy error ratio, Clopper-Pearson upper bound p0_ub at the policy CI level); target (front door).
  I1 profile                  services[].replicas, recovery.recovered_when ('<n> consecutive scrapes' -> k_rec), telemetry
                              (kube_state / metrics, max_ingestion_lag_s), durations (class-S bounds).
  I3 policy                   family_wise.alpha (Holm, episode), power, the CI level of pessimistic inputs (the frozen design note
                              ci_level) and minimum_effect.F01.{caller_visible_error_ratio_delta, target_readiness_gap_s,
                              target_non2xx_ratio_delta}. No alpha, power or effect is hard-coded and no V1 value is a fallback:
                              a missing entry is named, and when no target is admissible under an incomplete policy the family
                              refuses with the iface 1.4 POLICY class.

  VISIBILITY (PV-F01V-1 as a world-derived check; the V1 theta 0.95 / -0.5 s / 1.30 s values are v1_reference labels only).
  A gauge is seen only if a scrape falls inside the disruption. Take the gap sequence g_1..g_n as one cycle of a stationary scrape
  process, with the crash instant uniform over its phase. Then
      P_k(D) = (1/T) * sum_j max(0, s_j - max(s_{j-1}, s_{j+k-1} - D)),  T = sum g,  s_j the cyclic scrape instants,
  is the exact probability that at least k scrapes fall inside D (uniform gaps g: P_k = clamp(D/g - (k - 1), 0, 1)). A window of
  length W holds >= k scrapes at every phase iff W >= the largest sum of k consecutive gaps (guaranteed_window). The world-derived
  visibility floor is visibility_d_min_s = the shortest D with P_1(D) >= policy power at this world's kube-state cadence; an
  outage shorter than it is not reliably visible, and the readiness-gap channel is INFEASIBLE when the minimum effect is below it.

  EFFECT measures. The effect is OBSERVED iff F01-M-REPLACED holds AND the one planned statistical effect measure rejects its H0.
  F01-M-REPLACED  target_pod_replaced. Identity / manipulation evidence, no alpha. H0: the journaled pod still reports. H1: it no
               longer reports and a new pod of the same Deployment reports for >= k_rec scrapes within
               W_rep = D_hi + guaranteed_window(app gaps, k_rec) + ingestion lag <= the observation bound.
  F01-M-CALLER-ERRORS  caller_visible_error_ratio_delta, replicas == 1 only. X = caller-side failed calls to the target in
               L_w = D_lo + 2 g_max (scrape-aligned, contains [applied_at, ready_at]); b = the same count in the baseline L_b.
               H0: equal per-time failure rate (the crash is invisible to callers). H1: the window rate exceeds the baseline rate.
               Exact conditional two-Poisson test: reject iff P(Bin(X + b, L_w / (L_w + L_b)) >= X) <= alpha_i. Minimum effect
               (policy): relative v -> excess failed calls v x lambda_t x D_lo x (1 - p0_ub) (the nominal: every call in D fails);
               absolute v (ratio) -> v x lambda_t x L_w. Planning power is the expectation over b ~ Poisson(p0_ub lambda_t L_b),
               X ~ Poisson(p0_ub lambda_t L_w + excess).
  F01-M-READINESS-GAP  target_readiness_gap_s: kube_deployment_status_replicas_ready < spec at >= 1 kube-state scrape inside
               [applied_at, ready_at]. H0: no readiness dip of the target is caused inside the window (any dip is spontaneous
               churn). H1: the crash's readiness gap is sampled (direction: gap increases). Minimum effect (policy): relative v ->
               d_mde = v x D_lo; absolute v (s). k = 1 (samples inside one event are not independent). Power = P_1(d_mde) at g_ks.
               Type I = 1 - exp(-rho_ub (D_hi + g_ks)) <= alpha_i.
  Only ONE statistical effect measure is planned per episode: the feasible one with the larger power (ties: caller errors), so the
  compiled contract's effect criteria all hold together (AND); the other is reported, not judged.

  RECOVERY measures (platform_self_heal: nothing is executed; the controller restores):
  F01-M-SERVING  target_non2xx_ratio_delta. Exact binomial: H0 p_R >= p0_ub + delta (the replacement does not serve), H1 p_R <
               p0_ub + delta; the smallest n_R whose critical count meets alpha_i and power; RJ = n_R / lambda_t after ready_at,
               RJ + lag + harness check latency <= the observation bound. delta (policy): relative v -> v / replicas (nominal: the down replica's share
               1/R of target requests), absolute v.
  F01-M-READY  target_readiness_gap_s (decrease). Deterministic: the replacement is Ready (journal ready_at) and up for k_rec
               consecutive scrapes, D_hi + guaranteed_window(k_rec) + lag + harness check latency <= the recovery bound.

  TYPE I (stated exactly). family_wise.alpha is split by Holm over the TWO planned statistical checks of ONE episode (the planned
  effect measure and F01-M-SERVING); planning uses alpha / 2 (Holm's first step; Holm never rejects less). Controlled: the
  probability that at least one of those planned null hypotheses whose H0 is true is falsely rejected in that episode, under the
  stated models (Poisson calls, independent outcomes, stationary healthy error and churn rates, phase-uniform crash instant). Not
  controlled: the deterministic REPLACED / READY checks, model misspecification, and any claim about 'every valid fault episode'.

  INFEASIBLE (refused before the run, STATISTICAL_POWER with numbers): no eligible target with REPLACED, READY and SERVING inside
  the class-S bounds AND one effect measure at power >= policy at alpha / 2, under a policy naming every F01 entry. POLICY (iface
  1.4) when no policy is given, it is invalid, it lacks the CI level, or a missing minimum_effect.F01 entry leaves no target
  admissible. TOPOLOGY when no service
  meets the target rule; TELEMETRY when the measurement is absent / invalid / post-seal, lacks gate_a.crash_to_ready_s or the app
  scrape gaps, or the world exports no metrics.
  INCONCLUSIVE (after the run; never FAIL) when the planned effect measure did not reject and any of: realized D < the measure's
  minimum effect duration; a judged-window scrape gap > planned g_max (g_ks); realized RJ calls < n_R; churn exposure > alpha_i.

The PV-F01V-1 adoption (V2-APPROVAL-DECISION-1 :28) is a hold enforced at AUTHORIZATION (AUTHORIZATION_REQUIRED at the LIVE_GATE),
never at planning. Live planning still refuses (LIVE_PATH_PENDING) until the A2-compiled contract path is integrated.
"""
import math
import re

from .. import science_policy as sp
from ..iface import _v, derivation as idv, world as iw
from ..rules import f01_visibility as f01v
from .base import FamilyAdapter, core

DECLARED = {
    'pod_count': {'value': 1, 'rationale': 'actuator F-POD-CRASH param bounds pod_count [1, 1] (f1_podcrash.go): a mechanism property'},
    'internal_rate_cap_rps': {'value': 300.0, 'rationale': 'class-S guard internal ceiling (guardbridge.go Ceilings internal 300): '
                                                           'bounds only the lambda_min search, never a minimum effect or window'},
}
V1_REFERENCE = {'label': 'comparative reference only: never a floor, fallback, ceiling or veto',
                'target_rule': 'SERVICE_WITH_SYNC_CALLERS_SINGLE_REPLICA (production/schedule.go)',
                'pv_f01v_1': {'theta': 0.95, 'outage_shift_s': -0.5, 'validity_void_s': 1.30, 'outages_s': [1.802, 2.060, 2.430, 2.473, 3.009],
                              'record_sha256': f01v.FROZEN['record_sha256'], 'rule_sha256': f01v.FROZEN['rule_sha256']},
                'q01_v3': {'effect': 'target_pod_replaced >= 1', 'recovery': 'target_non2xx_ratio_delta <= 0.05 (AnchoredRecoveryCriteria)'}}
SOURCE_SERIES = {
    'pod_replacement': ['up{pod}', 'kube_pod_info{created_by_kind="ReplicaSet"}', 'kube_pod_created',
                        'kube_pod_container_status_restarts_total (the replacement starts at 0: read only to exclude a crash-loop)'],
    'readiness_gap': ['kube_deployment_status_replicas_ready', 'kube_deployment_spec_replicas', 'kube_pod_status_ready'],
    'target_errors': ['downstream_calls_total{call_slot=<edge to target>,outcome}', 'http_requests_total{service=<target>,status}',
                      'crashed_path_ops (actuator AffectedSignal)'],
    'target_latency': ['http_request_duration_seconds_bucket'],
    'scrape_coverage': ['up', 'scrape_samples_scraped', 'prometheus_target_interval_length_seconds'],
}
HOLD = {'id': 'F01-PV-F01V-1', 'kind': 'authority', 'record': f01v.record_path(),
        'ref': 'PV-F01V-1 draft 3 (record 189186c6, rule 3be76e93, tool 9f1df158) not adopted for V2 (V2-APPROVAL-DECISION-1 7c21a364 '
               ':28; F01-V2-RESOLUTION.PROPOSED.md): lifted by the 0444 ADOPTED record in the V2 approved root after the independent '
               'review and the operator decision'}
LIVE_PATH_PENDING = ('LIVE_PATH_PENDING: F01 has no V1 template or Q01 binding to inherit (by design); a live plan needs the A2-compiled '
                     'Q01 v4 tolerances supporting the F01 metrics, the I4 experiment-contract.v2 and the I5 executor config. '
                     'requirements(world_profile, measurement, overrides, policy=) is available; the PV-F01V-1 hold is enforced at '
                     'authorization')
TARGET_SEG = ' services['   # I1 rev 1.2 per-service series segment.services{svc}
GATE_A = ('crash_to_ready_s', 'kube_state_scrape_gaps_s', 'pod_churn_per_min', 'harness_check_latency_s')
GATE_A_SERVICE = ('crash_to_ready_s', 'harness_check_latency_s')   # I1 1.4 / 1.5 gate_a.per_service keys F01 reads
CHANNEL_METRIC = {'E-REPLACED': 'target_pod_replaced', 'E-ERRORS': 'caller_visible_error_ratio_delta',
                  'E-READINESS-GAP': 'target_readiness_gap_s', 'R-SERVING': 'target_non2xx_ratio_delta', 'R-READY': 'target_readiness_gap_s'}
POLICY_METRICS = ('caller_visible_error_ratio_delta', 'target_readiness_gap_s', 'target_non2xx_ratio_delta')
EFFECT_CHANNELS = ('E-ERRORS', 'E-READINESS-GAP')
HOLM_M = 2   # the planned statistical checks of one episode: one effect measure + F01-M-SERVING
MEASURE_ID = {'E-REPLACED': 'F01-M-REPLACED', 'E-ERRORS': 'F01-M-CALLER-ERRORS', 'E-READINESS-GAP': 'F01-M-READINESS-GAP',
              'R-SERVING': 'F01-M-SERVING', 'R-READY': 'F01-M-READY'}


# ---------------------------------------------------------------- exact discrete distributions (stdlib only)

def pois_pmf(k, mu):
    if mu <= 0:
        return 1.0 if k == 0 else 0.0
    return math.exp(-mu + k * math.log(mu) - math.lgamma(k + 1))


def pois_sf(c, mu):
    """P(X >= c), X ~ Poisson(mu)."""
    if c <= 0:
        return 1.0
    return max(0.0, 1.0 - sum(pois_pmf(k, mu) for k in range(c)))


def binom_pmf(k, n, p):
    if p <= 0:
        return 1.0 if k == 0 else 0.0
    if p >= 1:
        return 1.0 if k == n else 0.0
    return math.exp(math.lgamma(n + 1) - math.lgamma(k + 1) - math.lgamma(n - k + 1) + k * math.log(p) + (n - k) * math.log1p(-p))


def binom_sf(c, n, p):
    """P(X >= c), X ~ Bin(n, p)."""
    if c <= 0:
        return 1.0
    if c > n:
        return 0.0
    return min(1.0, sum(binom_pmf(k, n, p) for k in range(c, n + 1)))


def binom_cdf(c, n, p):
    """P(X <= c), X ~ Bin(n, p)."""
    if c < 0:
        return 0.0
    return min(1.0, sum(binom_pmf(k, n, p) for k in range(0, min(c, n) + 1)))


def _bisect(f, lo, hi, it=200):
    """The smallest x in [lo, hi] with f(x) True (f monotone False -> True), to bisection precision."""
    for _ in range(it):
        mid = (lo + hi) / 2
        if f(mid):
            hi = mid
        else:
            lo = mid
    return hi


def binom_upper(x, n, conf):
    """Clopper-Pearson one-sided upper confidence bound of a binomial ratio."""
    if n <= 0 or x >= n:
        return 1.0
    return _bisect(lambda p: binom_cdf(x, n, p) <= 1 - conf, 0.0, 1.0, 80)


def poisson_upper(x, conf):
    """One-sided upper confidence bound of a Poisson mean from x events."""
    return _bisect(lambda mu: 1 - pois_sf(x + 1, mu) <= 1 - conf, 0.0, x + 20 + 10 * math.sqrt(x + 1), 80)


def _round(x, nd=6):
    return None if x is None else round(float(x), nd)


# ---------------------------------------------------------------- the scrape visibility power model

def _instant(gaps, m):
    n, period = len(gaps), sum(gaps)
    q, r = divmod(m, n)
    return q * period + sum(gaps[:r])


def p_at_least_k(d, gaps, k):
    """Exact P(>= k scrapes inside a disruption of length d), crash instant phase-uniform over one cycle of the gap sequence."""
    gaps = [float(g) for g in gaps]
    if k <= 0:
        return 1.0
    if d <= 0 or not gaps or min(gaps) <= 0:
        return 0.0
    total = 0.0
    for j in range(1, len(gaps) + 1):
        sj, sprev, sk = _instant(gaps, j), _instant(gaps, j - 1), _instant(gaps, j + k - 1)
        total += max(0.0, sj - max(sprev, sk - d))
    return min(1.0, total / sum(gaps))


def guaranteed_window(gaps, k):
    """The shortest window that holds >= k scrapes at every phase: the largest sum of k consecutive (cyclic) gaps."""
    n = len(gaps)
    return max(sum(float(gaps[(i + j) % n]) for j in range(k)) for i in range(n))


def d_min_for_power(gaps, k, power):
    """The shortest disruption whose k-scrape visibility probability reaches power (P_k is non-decreasing in d)."""
    return _round(_bisect(lambda d: p_at_least_k(d, gaps, k) >= power, 0.0, guaranteed_window(gaps, k), 80))


# ---------------------------------------------------------------- caller errors: exact conditional two-Poisson test

def cond_critical(b, rho, alpha, start=1):
    """The smallest window count x >= start rejecting H0 given baseline count b: P(Bin(x + b, rho) >= x) <= alpha."""
    for x in range(max(1, start), 100000):
        if binom_sf(x, x + b, rho) <= alpha:
            return x
    return None


def error_power(lam, kappa, l_w, l_b, p0_ub, alpha):
    """Planning power of the caller-error test at the policy minimum effect: excess failed calls kappa x lam in L_w.
    Returns (power, rho, mu_baseline, mu_window, critical count at the expected baseline count)."""
    rho = l_w / (l_w + l_b)
    mu_b = p0_ub * lam * l_b
    mu_w = p0_ub * lam * l_w + kappa * lam
    power, acc, b, c = 0.0, 0.0, 0, 1
    while acc < 1 - 1e-10 and b < 20000:
        pb = pois_pmf(b, mu_b)
        c = cond_critical(b, rho, alpha, c)   # non-decreasing in b
        power += pb * (pois_sf(c, mu_w) if c else 0.0)
        acc += pb
        b += 1
    return power, rho, mu_b, mu_w, cond_critical(int(round(mu_b)), rho, alpha)


def lambda_min(kappa, l_w, l_b, p0_ub, alpha, power, cap):
    """The smallest target call rate (rps, <= cap) at which the caller-error test reaches power, or None."""
    prev, lam = 0.0, 0.05
    while lam <= cap * 1.25:
        x = min(lam, cap)
        if error_power(x, kappa, l_w, l_b, p0_ub, alpha)[0] >= power:
            return _round(_bisect(lambda v: error_power(v, kappa, l_w, l_b, p0_ub, alpha)[0] >= power, prev, x, 30), 4)
        prev, lam = x, lam * 1.25
    return None


# ---------------------------------------------------------------- serving (recovery)

def serving_n(p0_ub, delta, alpha, power, n_max=2000):
    """The smallest n with a critical count c: P(Bin(n, p0_ub + delta) <= c) <= alpha and P(Bin(n, p0_ub) <= c) >= power."""
    p_bad = min(1.0, p0_ub + delta)
    for n in range(1, n_max + 1):
        c = -1
        while c + 1 <= n and binom_cdf(c + 1, n, p_bad) <= alpha:
            c += 1
        if c >= 0 and binom_cdf(c, n, p0_ub) >= power:
            return n, c
    return None, None


# ---------------------------------------------------------------- I3 policy

def read_policy(policy):
    """(P, world_problems): P = {policy_id, sha256, declared_at, alpha, power, ci, mde {metric: entry | None}, missing [...]}.
    world_problems is non-empty when no statistical channel can be planned at all (no / invalid policy, no CI level)."""
    if policy is None:
        return None, ['no I3 science-policy given: family_wise.alpha, power, the ci_level design note and '
                      'minimum_effect.F01.{%s} are required (no default, no V1 fallback)' % ', '.join(POLICY_METRICS)]
    why = idv.validate_policy(policy) if isinstance(policy, dict) else ['not a science-policy document']
    if why:
        return None, ['POLICY_INVALID: %s' % '; '.join(why[:5])]
    ci_note = sp.design_note('ci_level')
    P = {'policy_id': policy['policy_id'], 'sha256': policy['content_sha256'], 'declared_at': policy['declared_at'],
         'status': policy['status'], 'alpha': float(policy['family_wise']['alpha']), 'power': float(policy['power']),
         'ci': sp.DESIGN['ci_level'] if ci_note in (policy.get('notes') or []) else None, 'mde': {}, 'missing': []}
    if P['ci'] is None:
        return None, ['POLICY_ENTRY_MISSING: notes design ci_level (the CI level at which the measured healthy error ratio and '
                      'churn enter pessimistically)']
    per = (policy['minimum_effect'] or {}).get('F01') or {}
    for m in POLICY_METRICS:
        e = per.get(m)
        if e is None:
            P['mde'][m] = None
            P['missing'].append('POLICY_ENTRY_MISSING: minimum_effect.F01.%s' % m)
        elif e['form'] == 'relative_to_baseline' and e.get('baseline_quantity') != 'mechanism.nominal_effect.%s' % m:
            P['mde'][m] = None
            P['missing'].append('POLICY_ENTRY_UNSUPPORTED: minimum_effect.F01.%s baseline_quantity %r (F01 knows '
                                'mechanism.nominal_effect.%s)' % (m, e.get('baseline_quantity'), m))
        else:
            P['mde'][m] = {'form': e['form'], 'value': float(e['value']), 'unit': e['unit']}
    return P, []


def _missing(P, metric):
    return 'POLICY_ENTRY_MISSING: minimum_effect.F01.%s' % metric if P['mde'].get(metric) is None else None


# ---------------------------------------------------------------- I1 reading

def _k_rec(profile):
    m = re.search(r'(\d+)\s+consecutive\s+scrapes', str((profile.get('recovery') or {}).get('recovered_when') or ''))
    return int(m.group(1)) if m else None


def eligibility(wp):
    """[(service, [exclusion reasons], [in-world sync callers])] over the I1 profile. Eligible: a Deployment-backed service (not the
    front door) reachable from the front door over sync_http edges, with an in-world synchronous caller on that path."""
    svcs = {s['name']: s for s in wp['services']}
    sync = [e for e in wp['dependency_graph']['edges'] if e['kind'] == 'sync_http']
    path = {s['name'] for s in wp['services'] if s['role'] == 'front_door'}
    frontier = set(path)
    while frontier:
        frontier = {e['to'] for e in sync if e['from'] in frontier and e['to'] not in path}
        path |= frontier
    out = []
    for name in sorted(svcs):
        s, why = svcs[name], []
        if s['kind'] != 'deployment':
            why.append('NOT_DEPLOYMENT: kind %s (a StatefulSet replacement keeps the ordinal identity and volume; not this mechanism)' % s['kind'])
        callers = sorted({e['from'] for e in sync if e['to'] == name and e['from'] in path})
        if s['role'] == 'front_door':
            why.append('NO_IN_WORLD_SYNC_CALLER: the front door is called only by the load generator (no caller-side signal)')
        elif name not in path:
            why.append('NOT_ON_REQUEST_PATH: not reachable from the front door over sync_http edges')
        elif not callers:
            why.append('NO_IN_WORLD_SYNC_CALLER: no in-world synchronous caller observes the target')
        if s['replicas'] < 1:
            why.append('NO_REPLICA: replicas %d' % s['replicas'])
        out.append((name, why, callers))
    return out


def _gate_value(k, x, path, measurement, why, notes):
    """One gate_a {value, provenance, ...} number as a dated input, or None (with the reason in why / notes)."""
    sealed = measurement['stage']['sealed_at']
    at = x.get('at') or sealed
    if _v.ts_epoch(at) > _v.ts_epoch(sealed):
        why.append('MEASUREMENT_INVALID: %s.at %s is after the measurement seal %s (not pre-injection)' % (path, at, sealed))
        return None
    if x['provenance'] != 'MEASURED':
        notes.append('%s: provenance %s is not used (only a MEASURED value may feed a minimum effect, window or tolerance; '
                     'review M-4)' % (path, x['provenance']))
        return None
    ci = x.get('ci')
    if k in ('crash_to_ready_s', 'kube_state_scrape_gaps_s') and (x['value'] <= 0 or (ci and ci[0] < 0)):
        why.append('MEASUREMENT_INVALID: %s must be > 0 s' % path)
        return None
    if ci and not ci[0] <= x['value'] <= ci[1]:
        why.append('MEASUREMENT_INVALID: %s.ci %s does not contain the value %s' % (path, ci, x['value']))
        return None
    return {'value': float(x['value']), 'ci': list(ci) if ci else None, 'at': at, 'key': path,
            'source': x.get('source') or 'measurement.%s' % path}


def gate_a_inputs(measurement):
    """({key: dated input | None, 'per_service': {svc: {key: dated input}}}, [world problems], [notes]) from measurement.gate_a
    (I1 1.4 / 1.5). Only MEASURED values are used; a value dated after the measurement seal is a world problem."""
    ga = measurement.get('gate_a') or {}
    out, why, notes = {}, [], []
    for k in GATE_A:
        out[k] = _gate_value(k, ga[k], 'gate_a.%s' % k, measurement, why, notes) if k in ga else None
    out['per_service'] = {}
    for svc, t in sorted((ga.get('per_service') or {}).items()):
        row = {k: _gate_value(k, t[k], 'gate_a.per_service["%s"].%s' % (svc, k), measurement, why, notes) for k in GATE_A_SERVICE if k in t}
        row = {k: v for k, v in row.items() if v is not None}
        if row:
            out['per_service'][svc] = row
    return out, why, notes


def _d(x):
    """crash-to-ready as {lo, hi} + its dating: lo = ci[0] (pessimistic for every minimum effect), hi = ci[1] (for windows)."""
    return x and dict(x, lo=(x['ci'][0] if x['ci'] and x['ci'][0] > 0 else x['value']), hi=(x['ci'][1] if x['ci'] else x['value']))


def _harness(x):
    return x and dict(x, s=(x['ci'][1] if x['ci'] else x['value']))


def input_problems(wp, measurement):
    """([reasons], healthy segment, {service: target series}) for an I1 profile + measurement."""
    if measurement is None:
        return ['MEASUREMENT_MISSING: no I1 world-measurement (the visibility power needs the measured scrape gaps, Gate-A '
                'crash-to-ready and per-target call rates)'], None, {}
    if not isinstance(measurement, dict):
        return ['MEASUREMENT_INVALID: not a world-measurement document'], None, {}
    why = ['MEASUREMENT_INVALID: %s' % x for x in iw.validate_measurement(measurement)]
    if why:
        return why, None, {}
    if measurement['world_profile'] != _v.ref(wp):
        why.append('MEASUREMENT_MISMATCH: the measurement references %s, not this world profile %s'
                   % (measurement['world_profile'].get('sha256'), wp['content_sha256']))
    healthy = measurement['segments']
    if len(healthy) != 1:
        why.append('MEASUREMENT_INVALID: %d pre-injection segments; exactly one healthy segment is required' % len(healthy))
        return why, None, {}
    h = healthy[0]
    if not [g for g in h['scrape']['gaps_s'] if g > 0]:
        why.append('MEASUREMENT_REQUIRED: the healthy segment %s measures no scrape gaps (scrape.gaps_s)' % h['evidence_id'])
    targets = {svc: {'evidence_id': h['evidence_id'], 'key': 'services["%s"]' % svc, 'requests': sr['requests'], 'errors': sr['errors']}
               for svc, sr in sorted((h.get('services') or {}).items())}   # I1 rev 1.2 segment.services{svc}
    return why, h, targets


def _later(*ts):
    return max((t for t in ts if t), key=_v.ts_epoch)


def _context(wp, measurement, h, ga, P):
    gaps = [float(g) for g in h['scrape']['gaps_s'] if g > 0]
    tel, dur = wp.get('telemetry') or {}, wp.get('durations') or {}
    seg_s = _v.ts_epoch(h['end']) - _v.ts_epoch(h['start'])
    d = ga['crash_to_ready_s']
    ks = ga['kube_state_scrape_gaps_s']
    ch = ga['pod_churn_per_min']
    churn = None
    if ch is not None and P is not None:
        if ch['ci']:
            rho, rule = ch['ci'][1] / 60.0, 'gate_a.pod_churn_per_min.ci[1] / 60'
        else:
            x = int(round(ch['value'] * seg_s / 60.0))
            rho = poisson_upper(x, P['ci']) / seg_s
            rule = 'Poisson %.2f upper bound of %d replacements over the healthy exposure %.0f s' % (P['ci'], x, seg_s)
        churn = dict(ch, rho_ub=_round(rho, 9), rule=rule)
    signals = list(tel.get('required') or []) + list(tel.get('optional') or [])
    return {'gaps': gaps, 'g_max': max(gaps), 'cycle_s': sum(gaps), 'gaps_at': h['end'], 'healthy': h['evidence_id'],
            'k_rec': _k_rec(wp), 'lag': tel.get('max_ingestion_lag_s'), 'seg_s': seg_s, 'world_at': h['start'],
            'sealed_at': measurement['stage']['sealed_at'],
            'd': _d(d), 'harness': _harness(ga['harness_check_latency_s']), 'per_service': ga['per_service'],
            'g_ks': ks and dict(ks, gap=(ks['ci'][1] if ks['ci'] else ks['value'])), 'churn': churn,
            'kube_state': 'kube_state' in signals, 'metrics': 'metrics' in signals,
            'front_door_rps': sum(h['target']['requests']) / seg_s if seg_s > 0 else None,
            'lambda_cap': DECLARED['internal_rate_cap_rps']['value'],
            'bounds': {'baseline_s': float(dur.get('baseline_s') or 0), 'observation_s': float(dur.get('observation_s') or 0),
                       'recovery_timeout_s': float(dur.get('recovery_timeout_s') or 0), 'source': 'profile durations (class S)'}}


# ---------------------------------------------------------------- per-target analysis

def _kappa(P, t, ctx, l_w):
    e = P['mde']['caller_visible_error_ratio_delta']
    if e['form'] == 'relative_to_baseline':
        return e['value'] * t['d']['lo'] * (1 - t['p0_ub']), 'v %.4g x lambda_t x D_lo %.3f s x (1 - p0_ub %.4g)' % (
            e['value'], t['d']['lo'], t['p0_ub'])
    return e['value'] * l_w, 'v %.4g x lambda_t x L_w %.1f s (absolute ratio delta)' % (e['value'], l_w)


def _channels(t, ctx, P, alpha_i):
    """Every channel of one target at the per-check level alpha_i."""
    power, r, lam = P['power'], t['replicas'], t['lambda_rps']
    d_lo, d_hi, gmax = t['d']['lo'], t['d']['hi'], ctx['g_max']
    hc = t['harness']['s'] if t['harness'] else 0.0
    ch = {}
    # ---- caller errors
    l_w, l_b = d_lo + 2 * gmax, ctx['bounds']['baseline_s']
    e = {'applicable': r == 1, 'statistical': True, 'alpha': _round(alpha_i), 'power': None, 'window_s': _round(l_w),
         'baseline_s': l_b, 'h0': 'caller-side failed-call rate to the target in L_w == baseline rate (the outage is invisible to callers)',
         'h1': 'window rate > baseline rate (callers observed the outage); direction: increase'}
    if r != 1:
        e.update(feasible=False, reason='INFEASIBLE_BY_MECHANISM: replicas %d > 1 implies no caller-visible error excess' % r)
    elif _missing(P, 'caller_visible_error_ratio_delta'):
        e.update(feasible=False, reason=_missing(P, 'caller_visible_error_ratio_delta'))
    elif lam is None:
        e.update(feasible=False, reason='MEASUREMENT_REQUIRED: no healthy series segment%s%s] measures the target call rate'
                 % (TARGET_SEG, t['service']))
    else:
        kappa, rule = _kappa(P, t, ctx, l_w)
        pw, rho, mu_b, mu_w, c_plan = error_power(lam, kappa, l_w, l_b, t['p0_ub'], alpha_i)
        ok = pw >= power
        e.update(feasible=ok, power=_round(pw, 4), rho=_round(rho), mu_baseline_errors=_round(mu_b, 4), mu_window_errors_at_mde=_round(mu_w, 4),
                 critical_count_at_expected_baseline=c_plan, mde={'excess_failed_calls': _round(kappa * lam, 4), 'rule': rule},
                 lambda_min_rps=None if ok else lambda_min(kappa, l_w, l_b, t['p0_ub'], alpha_i, power, ctx['lambda_cap']),
                 reason=None if ok else 'power %.4f < %.2f at alpha_i %.5f (lambda_t %.4f rps, D_lo %.3f s, L_w %.1f s)' % (
                     pw, power, alpha_i, lam, d_lo, l_w))
        if not ok:
            e['reason'] += '; needs lambda_t >= %s rps' % e['lambda_min_rps']
    ch['E-ERRORS'] = e
    # ---- readiness gap (PV-F01V-1 world-derived visibility)
    g = {'applicable': ctx['kube_state'], 'statistical': True, 'k': 1, 'alpha': _round(alpha_i), 'power': None,
         'h0': 'no readiness dip of the target is caused inside [applied_at, ready_at] (any dip is spontaneous churn)',
         'h1': 'the crash readiness gap (ready == spec - 1) is sampled by >= 1 kube-state scrape; direction: gap increases'}
    bad = []
    if not ctx['kube_state']:
        bad.append('TELEMETRY: the world exports no kube_state signal')
    if _missing(P, 'target_readiness_gap_s'):
        bad.append(_missing(P, 'target_readiness_gap_s'))
    if ctx['g_ks'] is None:
        bad.append('MEASUREMENT_REQUIRED: no MEASURED gate_a.kube_state_scrape_gaps_s (the gauge cadence)')
    if ctx['churn'] is None:
        bad.append('MEASUREMENT_REQUIRED: no MEASURED gate_a.pod_churn_per_min bounds the spontaneous-dip Type I')
    if not bad:
        m = P['mde']['target_readiness_gap_s']
        d_mde = m['value'] * d_lo if m['form'] == 'relative_to_baseline' else m['value']
        gk = [ctx['g_ks']['gap']]
        p1 = p_at_least_k(d_mde, gk, 1)
        vis = d_min_for_power(gk, 1, power)
        ti = 1 - math.exp(-ctx['churn']['rho_ub'] * (d_hi + gk[0]))
        g.update(power=_round(p1, 4), d_mde_s=_round(d_mde), kube_state_gap_s=gk[0], visibility_d_min_s=vis, type_i=_round(ti, 6),
                 exposure_s=_round(d_hi + gk[0]),
                 mde={'d_s': _round(d_mde), 'rule': ('v %.4g x D_lo %.3f s' % (m['value'], d_lo)) if m['form'] == 'relative_to_baseline'
                      else 'absolute %.4g s' % m['value']})
        if p1 < power:
            bad.append('power %.4f < %.2f: minimum effect %.3f s < the world-derived visibility floor %.3f s at kube-state gap %.1f s'
                       % (p1, power, d_mde, vis, gk[0]))
        if ti > alpha_i:
            bad.append('churn Type I %.5f > alpha_i %.5f (rho_ub %.3g / s over %.1f s)' % (ti, alpha_i, ctx['churn']['rho_ub'], d_hi + gk[0]))
    g.update(feasible=not bad, reason='; '.join(bad) or None)
    ch['E-READINESS-GAP'] = g
    # ---- serving (recovery)
    s = {'applicable': True, 'statistical': True, 'alpha': _round(alpha_i), 'window_s': None,
         'h0': 'p_R >= p0_ub + delta (the replacement does not serve)',
         'h1': 'p_R < p0_ub + delta (the replacement serves at the healthy ratio); direction: decrease'}
    if _missing(P, 'target_non2xx_ratio_delta'):
        s.update(feasible=False, reason=_missing(P, 'target_non2xx_ratio_delta'))
    elif lam is None:
        s.update(feasible=False, reason='MEASUREMENT_REQUIRED: no healthy series measures the target call rate')
    else:
        m = P['mde']['target_non2xx_ratio_delta']
        delta = m['value'] / r if m['form'] == 'relative_to_baseline' else m['value']
        n, c = serving_n(t['p0_ub'], delta, alpha_i, power)
        rj = n / lam if n else None
        ok = rj is not None and rj + ctx['lag'] + hc <= ctx['bounds']['observation_s']
        s.update(feasible=ok, delta=_round(delta), n_calls=n, critical_failures_at_most=c, window_s=_round(rj),
                 mde={'delta': _round(delta), 'rule': ('v %.4g / replicas %d' % (m['value'], r)) if m['form'] == 'relative_to_baseline'
                      else 'absolute %.4g' % m['value']},
                 harness_check_latency_s=hc,
                 reason=None if ok else 'RJ %r s + lag %s s + harness check %s s exceeds the observation bound %s s' % (
                     _round(rj), ctx['lag'], hc, ctx['bounds']['observation_s']))
    ch['R-SERVING'] = s
    # ---- deterministic replacement / readiness
    w_g = guaranteed_window(ctx['gaps'], ctx['k_rec'])
    w_rep = d_hi + w_g + ctx['lag']
    rep_ok = w_rep <= ctx['bounds']['observation_s']
    ch['E-REPLACED'] = {'applicable': True, 'statistical': False, 'alpha': 0.0, 'feasible': rep_ok, 'k_scrapes': ctx['k_rec'],
                        'window_s': _round(w_rep), 'replacement_ready_s': d_hi,
                        'h0': 'the journaled pod still reports', 'h1': 'it no longer reports and a new pod of the Deployment does',
                        'reason': None if rep_ok else 'W_rep %.1f s > observation bound %s s' % (w_rep, ctx['bounds']['observation_s'])}
    ready_ok = w_rep + hc <= ctx['bounds']['recovery_timeout_s']
    ch['R-READY'] = {'applicable': True, 'statistical': False, 'alpha': 0.0, 'feasible': ready_ok, 'k_scrapes': ctx['k_rec'],
                     'window_s': _round(w_rep + hc), 'recovery_bound_s': ctx['bounds']['recovery_timeout_s'], 'harness_check_latency_s': hc,
                     'h0': 'the target is not restored (ready < spec, or the new pod does not report)',
                     'h1': 'ready == spec and the new pod up for k_rec consecutive scrapes',
                     'reason': None if ready_ok else 'D_hi + guaranteed window + lag + harness check %.1f s > recovery bound %s s' % (
                         w_rep + hc, ctx['bounds']['recovery_timeout_s'])}
    ch['E-LATENCY'] = {'applicable': True, 'statistical': False, 'feasible': False, 'role': 'descriptive',
                       'h0': 'caller p95 latency to the target unchanged', 'h1': 'increased',
                       'reason': 'no mechanism-implied minimum latency effect (replicas %d)' % r}
    return ch


def analyse(t, ctx, P):
    """One eligible target: every channel at alpha / HOLM_M, the planned effect measure, admissibility and the exact reasons."""
    alpha_i = P['alpha'] / HOLM_M
    if t['d'] is None:
        why = 'MEASUREMENT_REQUIRED: no MEASURED gate_a.per_service.%s.crash_to_ready_s or world-level gate_a.crash_to_ready_s' % t['service']
        stub = {'applicable': True, 'feasible': False, 'planned': False, 'power': None, 'window_s': None, 'reason': why}
        return dict(t, admissible=False, channels={c: dict(stub) for c in CHANNEL_METRIC}, effect_channel=None,
                    holm={'m': HOLM_M, 'checks': ['<none>', 'R-SERVING'], 'alpha_i': _round(alpha_i)}, min_effect_power=0.0, reasons=[why])
    ch = _channels(t, ctx, P, alpha_i)
    cand = sorted((c for c in EFFECT_CHANNELS if ch[c]['feasible']), key=lambda c: (-ch[c]['power'], EFFECT_CHANNELS.index(c)))
    effect = cand[0] if cand else None
    for c in EFFECT_CHANNELS:
        ch[c]['planned'] = c == effect
    ok = effect is not None and all(ch[c]['feasible'] for c in ('E-REPLACED', 'R-SERVING', 'R-READY'))
    reasons = []
    if effect is None:
        reasons.append('no effect measure reaches power %.2f at alpha_i %.5f: E-ERRORS %s; E-READINESS-GAP %s' % (
            P['power'], alpha_i, ch['E-ERRORS']['reason'], ch['E-READINESS-GAP']['reason']))
    for c in ('E-REPLACED', 'R-SERVING', 'R-READY'):
        if not ch[c]['feasible']:
            reasons.append('%s: %s' % (c, ch[c]['reason']))
    return dict(t, admissible=ok, channels=ch, effect_channel=effect,
                holm={'m': HOLM_M, 'checks': [effect or '<none>', 'R-SERVING'], 'alpha_i': _round(alpha_i)},
                min_effect_power=ch[effect]['power'] if effect else 0.0, reasons=reasons)


def _clip(s, n=4000):
    """I2 strings are at most 4096 chars: the full text stays in derivation()."""
    return s if len(s) <= n else s[:n - 40] + ' ... (truncated; see derivation())'


# iface 1.11 (gen-c review MAJOR-2): a MEASURED parameter's evidence_id is the measurement SEGMENT id exactly; the selector inside it
# (gate_a.crash_to_ready_s, gate_a.per_service["svc"].crash_to_ready_s, services["svc"], scrape.gaps_s) is its evidence_key.
def _num(value, provenance, source, at, key=None, **kw):
    rec = dict({'value': value, 'provenance': provenance, 'source': source, 'at': at}, **kw)
    if key:
        rec['evidence_key'] = key
    return rec


class F01Adapter(FamilyAdapter):
    code, family, actuator = 'F01', 'POD_CRASH_RESTART', 'F-POD-CRASH'
    refusal = None
    target_kind = 'kubernetes'
    remediation = {'action': 'platform_self_heal', 'execute': False}
    holds = (HOLD,)

    def refuse_if_unsupported(self):
        raise core.Refused('%s (%s) is not runnable by the V2 fault-only driver yet: %s' % (self.code, self.actuator, LIVE_PATH_PENDING))

    def hold_problems(self, a):
        """The base lift check of the hold record, plus the full PV-F01V-1 V2 adoption check (rules/f01_visibility.adoption)."""
        why = FamilyAdapter.hold_problems(self, a)
        _, lp = f01v.adoption()
        return why + ['AUTHORIZATION_REQUIRED: F01 hold %s: %s' % (HOLD['id'], x) for x in lp]

    # ------------------------------------------------------------------ the derivation (pure)

    def derivation(self, world_profile, measurement=None, overrides=None, *, policy=None):
        """The full F01 derivation for one I1 world: inputs, the target rule, every eligible target's channels (power, windows,
        Holm shares, H0/H1, reasons) and the selection. A dict; status 'ADMISSIBLE' | 'INFEASIBLE' | 'INPUT' | 'POLICY'."""
        wp = world_profile
        why = iw.validate_profile(wp)
        if why:
            raise ValueError('F01: world_profile is not a valid I1 world-profile.v2: %s' % '; '.join(why[:5]))
        P, p_world = read_policy(policy)
        out = {'family': self.code, 'policy': P,
               'declared': DECLARED, 'v1_reference': V1_REFERENCE, 'source_series': SOURCE_SERIES, 'world_profile': _v.ref(wp),
               'overrides_used': False}
        rows = eligibility(wp)
        out['target_eligibility'] = {
            'rule': 'a Deployment-backed service (not the front door) reachable from the front door over sync_http edges, with >= 1 '
                    'in-world synchronous caller (any replica count: the visibility power model decides admissibility)',
            'rule_eligible': [n for n, x, _ in rows if not x], 'excluded': [{'service': n, 'reason': '; '.join(x)} for n, x, _ in rows if x]}
        p_why, h, tsegs = input_problems(wp, measurement)
        ga, notes = {k: None for k in GATE_A}, []
        if not p_why:
            ga, g_why, notes = gate_a_inputs(measurement)
            p_why += g_why
        tel = wp.get('telemetry') or {}
        if 'metrics' not in (list(tel.get('required') or []) + list(tel.get('optional') or [])):
            p_why.append('TELEMETRY: the world exports no metrics signal (up / http_requests_total / downstream_calls_total)')
        if _k_rec(wp) is None:
            p_why.append('PROFILE_REQUIRED: profile recovery.recovered_when names no "<n> consecutive scrapes" (the k_rec of the '
                         'replacement and readiness checks)')
        if not _v.is_num(tel.get('max_ingestion_lag_s')):
            p_why.append('PROFILE_REQUIRED: profile telemetry.max_ingestion_lag_s (the ingestion lag of every judged window)')
        out['gate_a_notes'] = notes
        if p_why:
            return dict(out, status='INPUT', problems=p_why, targets=[], admissible=[], selected=None)
        ctx = _context(wp, measurement, h, ga, P)
        svcs = {s['name']: s for s in wp['services']}
        targets = []
        for name, xw, callers in rows:
            if xw:
                continue
            seg = tsegs.get(name)
            n, e = (int(sum(seg['requests'])), int(sum(seg['errors']))) if seg else (0, 0)
            lam = n / ctx['seg_s'] if seg and n > 0 else None
            ps = ctx['per_service'].get(name) or {}
            targets.append({'service': name, 'replicas': svcs[name]['replicas'], 'callers': callers, 'lambda_rps': _round(lam),
                            'd': _d(ps.get('crash_to_ready_s')) or ctx['d'], 'd_scope': 'per_service' if 'crash_to_ready_s' in ps else 'world',
                            'harness': _harness(ps.get('harness_check_latency_s')) or ctx['harness'],
                            'harness_scope': 'per_service' if 'harness_check_latency_s' in ps else 'world',
                            'evidence_id': seg and seg['evidence_id'], 'evidence_key': seg and seg['key'], 'healthy_requests': n,
                            'healthy_errors': e,
                            'p0_ub': _round(binom_upper(e, n, P['ci']), 8) if (P and n > 0) else None,
                            'queue_slots': [(q['slot'], q['role'], q['technology']) for q in svcs[name]['queue_slots']]})
        out['inputs'] = {'healthy_segment': h['evidence_id'], 'healthy_sha256': h['sha256'], 'measurement': _v.ref(measurement),
                         'sealed_at': ctx['sealed_at'], 'scrape_gaps_s': ctx['gaps'], 'g_max_s': ctx['g_max'], 'cycle_s': ctx['cycle_s'],
                         'k_rec': ctx['k_rec'], 'ingestion_lag_s': ctx['lag'], 'bounds': ctx['bounds'], 'gate_a': ga,
                         'crash_to_ready': ctx['d'], 'kube_state_gap': ctx['g_ks'], 'pod_churn': ctx['churn'],
                         'kube_state': ctx['kube_state'], 'front_door_rps': _round(ctx['front_door_rps'])}
        out['context'] = ctx
        if not out['target_eligibility']['rule_eligible']:
            return dict(out, status='INPUT', problems=[], targets=targets, admissible=[], selected=None, topology=True)
        if all(t['d'] is None for t in targets):
            return dict(out, status='INPUT', targets=targets, admissible=[], selected=None, problems=[
                'MEASUREMENT_REQUIRED: no MEASURED measurement.gate_a.crash_to_ready_s (world-level or per_service for an eligible '
                'target: the Gate-A pod delete -> replacement Ready duration, the nominal disruption every F01 minimum effect and '
                'window derives from)'] + notes)
        if P is None:
            return dict(out, status='POLICY', problems=p_world, targets=targets, admissible=[], selected=None)
        analysed = [analyse(t, ctx, P) for t in targets]
        adm = sorted((a for a in analysed if a['admissible']), key=lambda a: (-a['min_effect_power'], a['service']))
        return dict(out, targets=analysed, admissible=[a['service'] for a in adm], selected=adm[0]['service'] if adm else None,
                    status='ADMISSIBLE' if adm else 'INFEASIBLE', problems=[])

    # ------------------------------------------------------------------ I2

    def requirements(self, world_profile, measurement=None, overrides=None, *, policy=None):
        wp = world_profile
        m = self.derivation(wp, measurement, overrides, policy=policy)
        te = m['target_eligibility']
        common_fields = {'requires': {'workload_kinds': ['deployment'], 'rbac': ['delete pods'], 'technology': []},
                         'observable_signals': ['metrics', 'kube_state'], 'safety_screens': self._screens()}
        refuse_te = {'rule': te['rule'], 'eligible': [], 'excluded': te['excluded']}
        if m.get('topology'):
            return self.i2_refusal(wp, 'TOPOLOGY', 'no service meets the F01 target rule', {'services': len(wp['services'])},
                                   target_eligibility=refuse_te, **common_fields)
        if m['status'] == 'INPUT':
            nums = {'problems': len(m['problems']), 'eligible_targets': len(m.get('targets') or [])}
            for t in m.get('targets') or []:
                nums.update({'%s.replicas' % t['service']: t['replicas'], '%s.lambda_rps' % t['service']: t['lambda_rps']})
            if 'context' in m:
                nums.update(g_max_s=m['context']['g_max'], observation_s=m['context']['bounds']['observation_s'])
            return self.i2_refusal(wp, 'TELEMETRY', _clip('; '.join(m['problems'])), nums, target_eligibility=refuse_te, **common_fields)
        if m['status'] == 'POLICY':
            nums = {'policy_missing_entries': len(m['problems']), 'eligible_targets': len(m['targets']), 'g_max_s': m['context']['g_max']}
            return self.i2_refusal(wp, 'POLICY', _clip('; '.join(m['problems'])), nums,
                                   target_eligibility=refuse_te, **common_fields)
        excluded = list(te['excluded']) + [{'service': a['service'], 'reason': _clip('INFEASIBLE: ' + ' | '.join(a['reasons']))}
                                           for a in m['targets'] if not a['admissible']]
        P, ctx = m['policy'], m['context']
        if m['status'] == 'INFEASIBLE':
            nums = {'policy_power': P['power'], 'policy_alpha': P['alpha'], 'alpha_i': _round(P['alpha'] / HOLM_M),
                    'g_max_s': ctx['g_max'], 'kube_state_gap_s': ctx['g_ks'] and ctx['g_ks']['gap'], 'policy_missing_entries': len(P['missing']),
                    'eligible_targets': len(m['targets'])}
            for a in m['targets']:
                ch, s = a['channels'], a['service']
                nums.update({'%s.replicas' % s: a['replicas'], '%s.lambda_rps' % s: a['lambda_rps'],
                             '%s.d_lo_s' % s: a['d'] and a['d']['lo'], '%s.d_hi_s' % s: a['d'] and a['d']['hi'],
                             '%s.e_errors_power' % s: ch['E-ERRORS']['power'], '%s.lambda_min_rps' % s: ch['E-ERRORS'].get('lambda_min_rps'),
                             '%s.gauge_power' % s: ch['E-READINESS-GAP']['power'],
                             '%s.gauge_visibility_d_min_s' % s: ch['E-READINESS-GAP'].get('visibility_d_min_s'),
                             '%s.gauge_type_i' % s: ch['E-READINESS-GAP'].get('type_i'),
                             '%s.serving_window_s' % s: ch['R-SERVING']['window_s']})
            # iface 1.4: a missing / unsupported policy entry is a POLICY refusal (no admissible target can be judged under an
            # incomplete policy); STATISTICAL_POWER only under a policy that names every F01 entry
            cls = 'POLICY' if P['missing'] else 'STATISTICAL_POWER'
            pre = '%s; ' % '; '.join(P['missing']) if P['missing'] else ''
            reason = ('%sno eligible target reaches power %.2f at its Holm share alpha / %d on this world (scrape gaps %s s): %s'
                      % (pre, P['power'], HOLM_M, m['inputs']['scrape_gaps_s'],
                         ' || '.join('%s: %s' % (a['service'], ' | '.join(a['reasons'])) for a in m['targets'][:8])))
            return self.i2_refusal(wp, cls, _clip(reason), nums, target_eligibility=dict(refuse_te, excluded=excluded), **common_fields)
        sel = {a['service']: a for a in m['targets']}[m['selected']]
        ch, eff = sel['channels'], sel['effect_channel']
        measures = self._measures(sel, ctx, P)
        signals = [{'metric': x['metric'], 'role': x['role'], 'direction': x['direction'],
                    'series': {'target_pod_replaced': 'pod', 'target_readiness_gap_s': 'pod', 'caller_visible_error_ratio_delta': 'edge',
                               'target_non2xx_ratio_delta': 'target'}[x['metric']], 'notes': '%s: %s' % (x['id'], x['definition'][:300])}
                   for x in measures]
        moves = {x['metric']: 'increase' for x in measures if x['role'] == 'effect'}
        bounds = {}
        if eff == 'E-ERRORS':
            lm = lambda_min(_kappa(P, sel, ctx, ch['E-ERRORS']['window_s'])[0], ch['E-ERRORS']['window_s'],
                            ch['E-ERRORS']['baseline_s'], sel['p0_ub'], sel['holm']['alpha_i'], P['power'], ctx['lambda_cap'])
            share = sel['lambda_rps'] / ctx['front_door_rps'] if ctx['front_door_rps'] else None
            if lm is not None and share:
                bounds['f01.front_door_rps'] = {
                    'lo': _round(lm / share, 4), 'unit': 'rps', 'class': 'STATISTICAL_POWER',
                    'detail': 'F01-M-CALLER-ERRORS reaches power %.2f only at target call rate >= %.4f rps; the measured healthy target '
                              'share of front-door requests %.4f maps it to the front door' % (P['power'], lm, share)}
        rules = None
        consumer = [x for x in sel['queue_slots'] if x[1] == 'consumer']
        if consumer:
            rules = 'K0-K7' if 'kafka' in consumer[0][2] else 'R0-R5' if ('rabbit' in consumer[0][2] or 'amqp' in consumer[0][2]) else None
        notes = [
            'selected %s (replicas %d) of admissible %s; planned effect measure %s' % (sel['service'], sel['replicas'], m['admissible'],
                                                                                      MEASURE_ID[eff]),
            'effect OBSERVED iff F01-M-REPLACED holds and %s rejects its H0 (one planned statistical effect measure: all compiled '
            'effect criteria hold together)' % MEASURE_ID[eff],
            'Type I controlled: P(at least one false rejection among the planned nulls %s whose H0 is true, in this episode) <= %.3g '
            '(Holm, policy %s family_wise.alpha) under the stated models; F01-M-REPLACED / F01-M-READY are deterministic and outside '
            'the family; no per-episode validity claim' % ([MEASURE_ID[eff], 'F01-M-SERVING'], P['alpha'], P['policy_id']),
            'INCONCLUSIVE (never FAIL) when %s did not reject and: realized D < D_lo %.3f s; a judged-window scrape gap > g_max %.1f s; '
            'F01-M-SERVING calls in RJ < n_R; or churn exposure at the realized D > alpha_i' % (MEASURE_ID[eff], sel['d']['lo'], ctx['g_max']),
            'PV-F01V-1 is evaluated world-derived (F01-M-READINESS-GAP visibility_d_min_s from the measured kube-state cadence and the '
            'policy power); its V1 theta / shift / void values are v1_reference only; its V2 adoption is an AUTHORIZATION hold',
            'E-LATENCY descriptive only (no mechanism-implied minimum latency effect)',
            'derivation(world_profile, measurement, overrides, policy=) carries the full derivation (every channel, power and window)'] + m['gate_a_notes']
        rec = dict(target_eligibility={'rule': te['rule'], 'excluded': excluded,
                                       'eligible': [{'service': s, 'slot': None, 'kind': 'kubernetes'} for s in m['admissible']]},
                   signals=signals, measures=measures,
                   mechanism={'description': ('delete one pod of the target Deployment (kubernetes.pod_crash); the ReplicaSet replaces it '
                                              '(CONTROLLER_RECONCILE); the fault clears when the replacement is Ready'),
                              'moves': moves, 'params': self._params(sel, ctx, m)},
                   quiescence={'queue': bool(rules), 'datastore': False, 'rules': rules}, notes=notes,
                   derivation={'method': 'families/f01.py derivation(): scrape visibility power model, exact conditional two-Poisson '
                                         'caller-error test, exact binomial serving test, Holm alpha / %d per episode' % HOLM_M,
                               'inputs': [_v.ref(wp), _v.ref(measurement), {'schema': idv.POLICY_SCHEMA, 'sha256': P['sha256'],
                                                                            'id': P['policy_id']}],
                               'formula': 'admissible iff REPLACED, READY, SERVING inside the class-S bounds and one effect measure at '
                                          'power >= policy power at alpha / %d' % HOLM_M}, **common_fields)
        if bounds:
            rec['contract_bounds'] = bounds
        return self.i2_record(wp, **rec)

    def _screens(self):
        return [{'id': 'F01-S-PV-F01V-1', 'class': 'AUTHORIZATION', 'enforced_at': 'LIVE_GATE', 'ref': HOLD['ref'],
                 'description': 'hold %s: AUTHORIZATION_REQUIRED until the authorization lifts it with the adopted V2 record %s '
                                '(never a planning refusal)' % (HOLD['id'], HOLD['record'])},
                {'id': 'F01-S-POD-COUNT', 'class': 'SAFETY_CEILING', 'enforced_at': 'PLANNING', 'ref': 'arena/internal/fault/actuator/f1_podcrash.go',
                 'description': 'pod_count == 1: the actuator deletes exactly the journaled pod (param bounds [1, 1])'},
                {'id': 'F01-S-CONTROLLER', 'class': 'ADMISSION', 'enforced_at': 'ADMISSION', 'ref': 'fault/live/kube.go CONTROLLER_RECONCILE',
                 'description': 'the target is a Deployment-backed workload whose ReplicaSet recreates the pod; the fault clears only on '
                                'the controller-confirmed Ready count'}]

    def _measures(self, sel, ctx, P):
        ch, eff = sel['channels'], sel['effect_channel']
        rep, srv, rdy = ch['E-REPLACED'], ch['R-SERVING'], ch['R-READY']
        out = [{'id': MEASURE_ID['E-REPLACED'], 'role': 'effect', 'metric': 'target_pod_replaced', 'direction': 'increase', 'window': 'effect',
                'definition': '1 when the journaled pod of %s no longer reports and a new pod of the Deployment reports for >= %d '
                              'consecutive scrapes within W_rep = D_hi + guaranteed_window(k_rec) + lag after applied_at; identity '
                              'evidence, no alpha' % (sel['service'], ctx['k_rec']),
                'params': {'k_scrapes': ctx['k_rec'], 'window_s': rep['window_s'], 'replacement_ready_s': sel['d']['hi'], 'alpha': 0.0}}]
        e = ch[eff]
        if eff == 'E-ERRORS':
            out.append({'id': MEASURE_ID[eff], 'role': 'effect', 'metric': 'caller_visible_error_ratio_delta', 'direction': 'increase',
                        'window': 'effect',
                        'definition': 'exact conditional two-Poisson test of caller-side failed calls into %s in L_w = D_lo + 2 g_max vs '
                                      'the baseline L_b: reject iff P(Bin(X + b, L_w / (L_w + L_b)) >= X) <= alpha_i; H0 equal rates, '
                                      'H1 window rate higher; minimum effect %s' % (sel['service'], e['mde']['rule']),
                        'params': {'alpha_i': e['alpha'], 'power': e['power'], 'window_s': e['window_s'], 'baseline_s': e['baseline_s'],
                                   'rho': e['rho'], 'mde_excess_failed_calls': e['mde']['excess_failed_calls'],
                                   'critical_count_at_expected_baseline': e['critical_count_at_expected_baseline'],
                                   'lambda_rps': sel['lambda_rps'], 'p0_ub': sel['p0_ub']}})
        else:
            out.append({'id': MEASURE_ID[eff], 'role': 'effect', 'metric': 'target_readiness_gap_s', 'direction': 'increase', 'window': 'effect',
                        'definition': 'PV-F01V-1 world-derived visibility: kube_deployment_status_replicas_ready < spec for %s at >= 1 '
                                      'kube-state scrape inside [applied_at, ready_at]; H0 no crash-caused dip (spontaneous churn only), '
                                      'H1 the readiness gap is sampled; minimum effect %s; visible with power >= policy only when the '
                                      'gap >= visibility_d_min_s' % (sel['service'], e['mde']['rule']),
                        'params': {'alpha_i': e['alpha'], 'power': e['power'], 'mde_s': e['d_mde_s'], 'kube_state_gap_s': e['kube_state_gap_s'],
                                   'visibility_d_min_s': e['visibility_d_min_s'], 'type_i': e['type_i'], 'k_scrapes': 1}})
        out.append({'id': MEASURE_ID['R-SERVING'], 'role': 'recovery', 'metric': 'target_non2xx_ratio_delta', 'direction': 'decrease',
                    'window': 'recovery',
                    'definition': 'exact binomial over the first n_R target requests after ready_at: H0 p_R >= p0_ub + delta (the '
                                  'replacement does not serve), H1 p_R < p0_ub + delta; recovered iff failures <= the critical count; '
                                  'delta %s' % srv['mde']['rule'],
                    'params': {'alpha_i': srv['alpha'], 'power': P['power'], 'delta': srv['delta'], 'p0_ub': sel['p0_ub'],
                               'n_calls': srv['n_calls'], 'critical_failures_at_most': srv['critical_failures_at_most'],
                               'window_s': srv['window_s'], 'harness_check_latency_s': srv['harness_check_latency_s']}})
        out.append({'id': MEASURE_ID['R-READY'], 'role': 'recovery', 'metric': 'target_readiness_gap_s', 'direction': 'decrease',
                    'window': 'recovery',
                    'definition': 'the readiness gap of %s ends: ready == spec and the new pod up for %d consecutive scrapes within '
                                  'the recovery bound; deterministic, no alpha' % (sel['service'], ctx['k_rec']),
                    'params': {'k_scrapes': ctx['k_rec'], 'window_s': rdy['window_s'], 'recovery_bound_s': rdy['recovery_bound_s'],
                               'harness_check_latency_s': rdy['harness_check_latency_s'],
                               'replacement_ready_s': sel['d']['hi'], 'alpha': 0.0}})
        return out

    def _params(self, sel, ctx, m):
        """Mechanism parameters, each {value, provenance, source, at[, evidence_id]}; every `at` at or before the measurement seal.
        None is V1_REFERENCE and none derives from an outcome statistic; policy-dependent design values live in measures[].params."""
        d, h, wat = sel['d'], ctx['healthy'], ctx['world_at']
        svc = sel['service']
        p = {'pod_count': _num(1, 'DECLARED', DECLARED['pod_count']['rationale'], wat),
             'target_replicas': _num(sel['replicas'], 'DECLARED', 'I1 world profile services[%s].replicas (the Deployment spec in '
                                     'force during the pre-injection measurement)' % svc, wat),
             'replacement_ready_s': _num(d['hi'], 'MEASURED', 'Gate-A crash-to-ready %s (the measured pod delete -> replacement Ready duration)' % (
                 'ci[1]' if d['ci'] else 'value'),
                                         d['at'], evidence_id=h, key=d['key'], unit='s'),
             'crash_to_ready_lo_s': _num(d['lo'], 'MEASURED', 'Gate-A crash-to-ready %s (the measured pod delete -> replacement Ready duration)' % (
                 'ci[0]' if d['ci'] else 'value'),
                                         d['at'], evidence_id=h, key=d['key'], unit='s'),
             'scrape_gap_max_s': _num(ctx['g_max'], 'MEASURED', 'healthy segment scrape.gaps_s max', ctx['gaps_at'], evidence_id=h, key='scrape.gaps_s', unit='s'),
             'onset_jitter_min_s': _num(_round(ctx['cycle_s']), 'MEASURED', 'one scrape cycle (sum of the healthy scrape gaps): the crash '
                                        'instant is phase-uniform and independent of the scrape schedule', ctx['gaps_at'], evidence_id=h,
                                        key='scrape.gaps_s', unit='s'),
             'ingestion_lag_s': _num(ctx['lag'], 'DECLARED', 'I1 profile telemetry.max_ingestion_lag_s (the world telemetry contract)', wat, unit='s'),
             'replacement_window_s': _num(sel['channels']['E-REPLACED']['window_s'], 'MEASURED', 'D_hi + guaranteed_window(healthy scrape '
                                          'gaps, k_rec %d) + ingestion lag' % ctx['k_rec'], _later(d['at'], ctx['gaps_at']),
                                          evidence_id=h, key=d['key'], unit='s'),
             'k_rec': _num(ctx['k_rec'], 'DECLARED', 'I1 profile recovery.recovered_when', wat)}
        if sel['harness'] is not None:
            x = sel['harness']
            p['harness_check_latency_s'] = _num(x['s'], 'MEASURED', 'Gate-A harness check latency %s: added to the recovery judgement '
                                                'windows' % ('ci[1]' if x['ci'] else 'value (an upper bound, I1 1.5)'),
                                                x['at'], evidence_id=h, key=x['key'], unit='s')
        if sel['lambda_rps'] is not None:
            p['target_call_rate_rps'] = _num(sel['lambda_rps'], 'MEASURED', 'healthy %s requests / segment duration' % sel['evidence_key'],
                                             ctx['gaps_at'], evidence_id=h, key=sel['evidence_key'], unit='per_s')
            p['target_healthy_error_ratio_ub'] = _num(sel['p0_ub'], 'MEASURED', 'Clopper-Pearson %.2f upper bound of %d / %d healthy '
                                                      'errors of %s' % (m['policy']['ci'], sel['healthy_errors'], sel['healthy_requests'], svc),
                                                      ctx['gaps_at'], evidence_id=h, key=sel['evidence_key'], unit='ratio')
        if sel['effect_channel'] == 'E-ERRORS':
            p['effect_window_s'] = _num(sel['channels']['E-ERRORS']['window_s'], 'MEASURED', 'L_w = D_lo + 2 g_max (scrape-aligned)',
                                        _later(d['at'], ctx['gaps_at']), evidence_id=h, key=d['key'], unit='s')
        if ctx['g_ks'] is not None:
            k = ctx['g_ks']
            p['kube_state_scrape_gap_s'] = _num(k['gap'], 'MEASURED', 'Gate-A kube-state max scrape gap %s' % ('ci[1]' if k['ci'] else 'value'), k['at'], evidence_id=h, key=k['key'], unit='s')
        if ctx['churn'] is not None:
            c = ctx['churn']
            p['pod_churn_rate_ub_per_s'] = _num(c['rho_ub'], 'MEASURED', 'gate_a.pod_churn_per_min: %s' % c['rule'], c['at'],
                                                evidence_id=h, key=c['key'], unit='per_s')
        return p

