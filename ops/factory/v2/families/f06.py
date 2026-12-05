"""F06 family adapter (families/f06.py, owned by family workstream C-F06): F-BAD-DEPLOY (BAD_DEPLOY), generic over worlds.

Two surfaces:

  1. The reviewed Cycle-1 plan path (build / module / guard_floor_of), unchanged: F06 plans run through the frozen f06_smoke bytes
     (REVIEWED_CORE_SHA), whose builder copies the V1 lr-d4-p14 template's min_running_containers (21). A plan whose world's derived
     floor is not that value is refused (B-1 review c7e5c0e X-1 / condition C-2). f06_smoke stays frozen; nothing here edits or
     re-implements it. The per-world floor is owned HERE (guard_floor_for).

  2. requirements(world_profile, measurement=None, overrides=None, *, policy=None): the I2 fault-requirements.v1 rev 1.2 record,
     GENERIC over worlds, built only through base.i2_record / i2_refusal. Pure and deterministic (no cluster, process, file or clock).
     derivation(...) (same signature) returns the full working, every number with its rule.

Inputs (I1 rev 1.2 conventions only):
  world_profile    I1 world-profile.v2: services / replicas / kinds, the sync_http dependency edges (in-world callers), the targeted
                   load, telemetry cadence, durations.baseline_s, and `release_runtime {schema, sha256}` (the release whose runtime
                   carries the pinned good and bad-v1 images; resolved and digest-checked at plan time by BadDeployBinding.validate).
  measurement      I1 world-measurement.v1 of THIS profile: the pre-injection segments, read through `segment.services{svc}` (the
                   target's per-window requests / errors; the front door through `target`), the namespace series, the CUMULATIVE `le`
                   latency maps with histogram_bounds_s (`latency.namespace`, else the sum of the front-door and per-service maps,
                   which is the app services' http_request_duration_seconds histogram), the scrape gaps, and `measurement.gate_a`
                   {rollout_s, undo_s, harness_check_latency_s, kube_state_scrape_gaps_s, pod_churn_per_min, crash_to_ready_s}; a
                   target's own gate_a.per_service {svc: {rollout_s, undo_s, harness_check_latency_s}} governs over the world-level one.
  overrides        world-overrides.v1, recorded only.
  policy           I3 science-policy.v1. alpha (family_wise.alpha), power, count_assurance and the minimum effects come from it.
                   No policy, an invalid policy, or no minimum_effect.F06.target_non2xx_ratio_delta is a quantified refusal of
                   class POLICY (I2 1.4). The post-recovery stationarity entries (ns_non2xx_ratio_delta, ns_http_p95_rel_delta)
                   are optional: when absent, the measure names the missing entry and A's compiler sizes that check.

Windows (every one derived from measured world quantities, the cited mechanism and the policy; no V1 value is a floor, fallback,
ceiling or veto; V1 values appear only as labelled v1_reference comparisons):
  in-flight bound D       highest non-empty finite healthy namespace latency bucket (a request admitted before an endpoint change
                          completes within D); a healthy observation in +Inf is INFLIGHT_UNBOUNDED.
  scrape term g           max(scrape interval, export step, measured gaps); the recovery side also takes kube_state_scrape_gaps_s
                          (pod identity is read from kube-state). Q01 counts an increase from the last scrape at or before a window
                          start, so a window can reach back one gap.
  skew allowance          one measured export step; contract_bounds.max_clock_skew_s.hi states it (a contract allowing more skew must
                          re-derive F06).
  effect start offset     rollout_s + D + g + step, from `applied` (the bad RollingUpdate completes, the good pods' in-flight drain).
  effect window           the window holding the effective n for power at the policy MDE (count assurance from the policy).
  remediated member       (compound member B, or rollout_undo): the bad share during the undo is conservatively 0, so the window before
                          the undo is lengthened until share x nominal >= MDE; effect_window_s = that + measured undo_s.
  recovery anchor         DEFAULT anchor semantics only: `removed` = the actuator's ClearedAt (fault/live/kube.go Revert: the restored
                          revision rolled out, every serving pod on the pinned good digest, the episode's own workload observed
                          settled; fault/controller.go stamps RemovedAt from it). F06 needs NO executor recovery_anchor (I5); the
                          after_restore_tail anchor (tail_s = ceil(D)) is reported only as an optional, labelled, GATED variant.
  restore to clearance    max(rollout_s, undo_s): both the controller restore and the rollout_undo are RollingUpdates of the target;
                          it precedes `removed` and enters the wall-clock budget, not the judged window.
  recovery start offset   D + g_rec + step after removed; the judged window RJ holds the family-recovery and (when the policy states it)
                          the post-recovery sample, and at least two scrape gaps (q01/evaluate.go recoveryWindow counts an increase
                          between two scrapes).
  harness observation     max(VerifyRecovery close time, RJ end); the close time is the first check on the max(poll, h) grid after the
                          anchor tail + the first in-world caller call (policy count assurance), then RecoveryConsecutive checks
                          max(poll, h) apart, + h (adaptive.go awaitCriterion; h = measured gate_a.harness_check_latency_s), all from
                          removed (runner.go: hard timeout = removed + RecoveryObservation).

Type I: every statistical check is sized at family_wise.alpha / m (m = the checks in HOLM_FAMILY, Holm's most stringent step), so the
stated power is a lower bound at whichever Holm step the check takes. What is controlled is stated exactly in derivation()['type_i'].
"""
import math
import os

from . import base
from .base import FamilyAdapter, core
from v2 import common, derive
from v2.iface import _v, derivation as i3, world as iw

# ---------------------------------------------------------------- mechanism facts (CODE: cited source, not tunable here)
BINDING_SCHEMA = 'arena.f6.bad-deploy.v1'  # arena/internal/fault/live/baddeploy.go BadDeploySchemaV1
RELEASE_RUNTIME_SCHEMA = 'odys.factory.v2.release-runtime.v1'  # I1 1.2 world-profile.release_runtime ref schema
BAD_VARIANT = {'bad_variant': 1, 'variant': 'bad-v1', 'error_ppm': 250000, 'error_fraction': 0.25, 'coverage': 1.0,
               'source': 'arena/internal/deployvariant/deployvariant.go BadV1 (closed variant table; per-attempt selection keyed on '
                         'trace/span, DBLV-001: a retry is an independent draw); arena/internal/server/server.go applyIntervention '
                         '(generic 500 on ordinary business requests only; /health /ready /metrics are not instrumented)',
               'coverage_source': 'arena/internal/fault/live/baddeploy.go: the image swap patches the target Deployment pod template, so '
                                  'every replica of the target rolls to bad-v1 (coverage 1 once the rollout completes)'}
MAX_BAD_DEPLOY_REPLICAS = 10  # fault/live/baddeploy.go maxBadDeployReplicas; MinReplicas >= 1 (bad-v1 is readiness-passing)
PHASE_POLICY = {'recovery_min_evidence_s': 20, 'recovery_consecutive': 3, 'recovery_poll_s': 10, 'controller_poll_s': 2,
                'source': 'arena/internal/episodeharness/adaptive.go DefaultPhasePolicy (arena.phase-policy.v1) and awaitCriterion; '
                          'scenario.go DefaultTiming.PollInterval 2 s; experiment_v2.go grace > recovery observation + poll'}
_FLOORS = base.executor_floors()   # B's Go harness constants, read from the source (base; never a remembered number)
MAX_EXPERIMENT_WINDOW_S = int(_FLOORS['max_window_s'])                    # experiment_v2.go MaxExperimentWindow
MIN_ONSET_AFTER_BASELINE_S = int(_FLOORS['min_onset_after_baseline_s'])   # experiment_v2.go MinOnsetAfterBaseline
FLOORS_SOURCE = '%s (%s)' % ('; '.join(_FLOORS['source'][k] for k in ('max_window_s', 'min_onset_after_baseline_s')), _FLOORS['provenance'])
RUNTIME_CONTAINER_EXTRA = ('arena-traffic', 'arena-trace-sink')  # one each per world (base.RUNTIME_CONTAINERS less arena-node)
REMEDIATION = {'action': 'rollout_undo', 'execute': True}
# Compound role restriction (D-b): in a compound F06 may be ONLY member B (the bad-deploy binding member; production EpisodeBadDeploy
# binds one image swap per episode, pilot authority revision 5 member-B F06 binding). Carried as I2 compound_roles_allowed.
COMPOUND_ROLES_ALLOWED = ('B',)

# Labelled comparisons ONLY (derived-governs decision 28ada3e8): never a floor, fallback, ceiling, veto or window input here.
V1_REFERENCE = {'effect_target_non2xx_delta': 0.12, 'recovery_target_non2xx_delta': 0.05, 'effect_start_offset_s': 15,
                'recovery_start_offset_s': 20, 'post_recovery_non2xx_abs_delta': 0.01, 'post_recovery_p95_rel_delta': 0.25,
                'telemetry_min_samples': 4, 'telemetry_max_gap_s': 15, 'max_clock_skew_s': 1, 'harness_recovery_observation_s': 60,
                'guard_floor_template_value': 21,
                'source': 'LR approved/C12/Q01-V2-TOLERANCES.json ddf3e512 (V1_REFERENCE); episodeharness scenario.go DefaultTiming'}

# ---------------------------------------------------------------- F06 design rules (DECLARED, with their reasons; no alpha / power)
MIN_WINDOWS = 8   # per-window series needed for the dispersion D and the integrated autocorrelation time tau (derive.autocorr_tau)
HOLM_FAMILY = ('F06-M-EFFECT target_non2xx_ratio_delta', 'F06-M-RECOVERY target_non2xx_ratio_delta',
               'F06-M-POST-NS-NON2XX ns_non2xx_ratio_delta', 'F06-M-POST-NS-P95 ns_http_p95_rel_delta',
               'Q01-PRE-INJECTION namespace non2xx (A)', 'Q01-PRE-INJECTION namespace p95 (A)')
EFFECT_METRIC = 'target_non2xx_ratio_delta'
POST_METRICS = ('ns_non2xx_ratio_delta', 'ns_http_p95_rel_delta')
NOMINAL_KEYS = {'target_non2xx_ratio_delta': 'mechanism.nominal_effect.target_non2xx_ratio_delta',
                'ns_non2xx_ratio_delta': 'mechanism.nominal_effect.ns_non2xx_ratio_delta'}
PRE_INJECTION_PHASES = iw.PRE_INJECTION_PHASES
GATE_A_DESC = {'rollout_s': 'RollingUpdate of the target to completion', 'undo_s': 'kubectl rollout undo to completion',
               'harness_check_latency_s': 'upper bound of one recovery check, issue to result',
               'kube_state_scrape_gaps_s': 'max kube-state-metrics scrape gap'}   # F06's own wording (input free text is never echoed)
GATE_A_REQUIRED = ('rollout_s', 'undo_s', 'harness_check_latency_s')   # world-level, or per target in gate_a.per_service (I1 1.4 /
#                                                                          1.5; the target's own governs)
N_MAX = 1 << 16
# reason code -> I2 refusal class
REFUSAL_CLASS = {'NO_ELIGIBLE_TARGET': 'TOPOLOGY', 'INPUT': 'TELEMETRY', 'INPUT_HASH_MISMATCH': 'TELEMETRY', 'PROSPECTIVITY': 'TELEMETRY',
                 'MEASUREMENT_MISSING': 'TELEMETRY', 'MEASUREMENT_INSUFFICIENT': 'TELEMETRY', 'INFLIGHT_UNBOUNDED': 'TELEMETRY',
                 'NO_CALLER_TRAFFIC': 'TOPOLOGY', 'STATISTICAL_POWER': 'STATISTICAL_POWER', 'P95_RESOLUTION': 'STATISTICAL_POWER',
                 'P95_UNRESOLVED': 'STATISTICAL_POWER', 'POLICY': 'POLICY', 'MECHANISM_SHARE': 'MECHANISM',
                 'BINDING': 'MECHANISM', 'WALL_CLOCK': 'EXECUTOR'}


def _r(x, nd=6):
    if isinstance(x, float):
        if math.isinf(x) or math.isnan(x):
            return None
        return round(x, nd)
    return x


def _code(reason):
    return reason.split(':', 1)[0].split(' ', 1)[0]


# ---------------------------------------------------------------- exact binomial (log space, stdlib)

def _logpmf(k, n, p):
    if p <= 0:
        return 0.0 if k == 0 else -math.inf
    if p >= 1:
        return 0.0 if k == n else -math.inf
    return math.lgamma(n + 1) - math.lgamma(k + 1) - math.lgamma(n - k + 1) + k * math.log(p) + (n - k) * math.log1p(-p)


def binom_cdf(k, n, p):
    """P(Bin(n, p) <= k)."""
    if k < 0:
        return 0.0
    if k >= n:
        return 1.0
    return min(1.0, sum(math.exp(_logpmf(i, n, p)) for i in range(0, int(k) + 1)))


def cp_upper(x, n, a):
    """One-sided (1 - a) Clopper-Pearson upper bound of a binomial proportion: the p with P(Bin(n, p) <= x) = a."""
    if x >= n:
        return 1.0
    lo, hi = x / n, 1.0
    for _ in range(80):
        mid = (lo + hi) / 2
        lo, hi = (mid, hi) if binom_cdf(x, n, mid) > a else (lo, mid)
    return hi


def k_exceed(n, p, a):
    """Smallest k with P(Bin(n, p) >= k) <= a."""
    c, k = 0.0, 0
    while k <= n:
        c += math.exp(_logpmf(k, n, p))
        if 1.0 - c <= a:
            return k + 1
        k += 1
    return n + 1


def _phi_cdf(x):
    return 0.5 * math.erfc(-x / math.sqrt(2))


def _search_n(ok, n_max=N_MAX):
    """Smallest n in [1, n_max] with ok(n) (assumed monotone; the result is re-verified), or None."""
    if not ok(n_max):
        return None
    lo, hi = 1, n_max
    while lo < hi:
        mid = (lo + hi) // 2
        lo, hi = (mid + 1, hi) if not ok(mid) else (lo, mid)
    return lo if ok(lo) else None


# ---------------------------------------------------------------- the policy (I3 science-policy.v1)

def read_policy(policy):
    """(view, problems). view: alpha / power / count assurance / minimum effects of F06, each with its policy path. problems: POLICY
    reasons that block every statistical derivation (no policy, invalid policy, no effect minimum effect)."""
    if policy is None:
        return None, ['POLICY: no science-policy.v1 given: family_wise.alpha, power and minimum_effect.F06.%s are required to size the '
                      'F06 effect / recovery windows (no V1 or built-in value substitutes)' % EFFECT_METRIC]
    why = i3.validate_policy(policy)
    if why:
        return None, ['POLICY: the science policy is not a valid I3 science-policy.v1 (%d problems: %s)' % (len(why), '; '.join(why[:3]))]
    me = (policy.get('minimum_effect') or {}).get('F06') or {}
    v = {'policy_id': policy['policy_id'], 'status': policy['status'], 'declared_at': policy['declared_at'],
         'sha256': policy['content_sha256'], 'alpha_ceiling': float(policy['alpha']), 'alpha_family_wise': float(policy['family_wise']['alpha']),
         'power': float(policy['power']), 'minimum_effect': {}, 'missing': []}
    ca = (policy.get('count_assurance') or {}).get('level')
    v['assurance'], v['assurance_source'] = ((float(ca), 'policy count_assurance.level') if ca is not None
                                             else (v['power'], 'policy power (the policy states no count_assurance)'))
    v['planning_alpha'] = v['alpha_family_wise'] / len(HOLM_FAMILY)
    problems = []
    for m in (EFFECT_METRIC,) + POST_METRICS:
        e = me.get(m)
        if e is None:
            v['missing'].append('minimum_effect.F06.%s' % m)
            continue
        if e['form'] == 'relative_to_baseline' and e.get('baseline_quantity') != NOMINAL_KEYS.get(m):
            problems.append('POLICY: minimum_effect.F06.%s baseline_quantity %r is not one F06 computes (%s)'
                            % (m, e.get('baseline_quantity'), NOMINAL_KEYS.get(m, 'absolute form only')))
            continue
        v['minimum_effect'][m] = dict(e, path='minimum_effect.F06.%s' % m)
    if EFFECT_METRIC not in v['minimum_effect'] and not problems:
        problems.append('POLICY: science policy %s has no minimum_effect.F06.%s (the effect check cannot be powered)'
                        % (policy['policy_id'], EFFECT_METRIC))
    return v, problems


def mde_value(entry, nominal):
    """The minimum effect of interest from a policy entry: absolute value, or value x the F06 nominal mechanism effect."""
    if entry['form'] == 'absolute':
        return float(entry['value']), 'absolute %s = %g' % (entry['path'], entry['value'])
    return float(entry['value']) * nominal, '%s: %g x nominal %.6g' % (entry['path'], entry['value'], nominal)


# ---------------------------------------------------------------- reading the I1 inputs

def arena_node_services(wp):
    """The world's arena-node workloads: the I1 app services of kind Deployment (one arena-node container per replica)."""
    return [s for s in wp['services'] if s['kind'] == 'deployment']


def guard_floor_for(wp):
    """The guard v4 running-container floor DERIVED for this world (an (S) floor describing the world; never relaxed)."""
    nodes = arena_node_services(wp)
    replicas = sum(int(s['replicas']) for s in nodes)
    value = replicas + len(RUNTIME_CONTAINER_EXTRA)
    return {'value': value, 'provenance': 'DERIVED', 'rule': base.GUARD_FLOOR_RULE,
            'method': 'sum over arena-node Deployments of replicas (one arena-node container each) + arena-traffic + arena-trace-sink',
            'inputs': {'arena_node_deployments': len(nodes), 'arena_node_replicas': replicas, 'runtime_containers': list(base.RUNTIME_CONTAINERS),
                       'source': 'I1 world-profile.v2 services (kind deployment) and their replicas'},
            'services_plus_2': len(nodes) + 2, 'equals_services_plus_2': value == len(nodes) + 2,
            'v1_template_value': V1_REFERENCE['guard_floor_template_value'],
            'reviewed_builder_runnable': value == V1_REFERENCE['guard_floor_template_value'],
            'class': 'SAFETY (guard v4 running-container floor; describes the world, never relaxed)'}


def _callers(wp, target, nodes):
    names = {s['name'] for s in nodes}
    return sorted({e['from'] for e in wp['dependency_graph']['edges'] if e['to'] == target and e['kind'] == 'sync_http' and e['from'] in names})


def _seal(measurement):
    return measurement['stage']['sealed_at']


def _input_problems(wp, measurement):
    if measurement is None:
        return ['MEASUREMENT_MISSING: no I1 world-measurement.v1 (F06 needs the pre-injection target baseline and measurement.gate_a)']
    why = []
    if (measurement.get('world_profile') or {}).get('sha256') != wp.get('content_sha256'):
        why.append('INPUT: the measurement\'s world_profile ref %r is not this profile %r'
                   % ((measurement.get('world_profile') or {}).get('sha256'), wp.get('content_sha256')))
    bad = iw.validate_measurement(measurement)
    if bad:
        why.append('INPUT: not a valid I1 world-measurement.v1 (%d problems: %s)' % (len(bad), '; '.join(bad[:3])))
        return why
    seal = _v.ts_epoch(_seal(measurement))
    for s in measurement['segments']:
        if s['phase'] not in PRE_INJECTION_PHASES:
            why.append('PROSPECTIVITY: segment %s phase %r is not pre-injection' % (s['evidence_id'], s['phase']))
        if _v.ts_epoch(s['end']) > seal:
            why.append('PROSPECTIVITY: segment %s ends after the stage seal %s' % (s['evidence_id'], _seal(measurement)))
        if 'files_read' not in s and common.sha256_obj({k: v for k, v in s.items() if k != 'sha256'}) != s['sha256']:
            why.append('INPUT_HASH_MISMATCH: segment %s sha256 does not match' % s['evidence_id'])
    ga = measurement.get('gate_a') or {}
    per = ga.get('per_service') or {}
    missing = [k for k in GATE_A_REQUIRED if k not in ga and not any(k in t for t in per.values())]
    if missing:
        why.append('MEASUREMENT_MISSING: measurement.gate_a lacks %s (the Gate-A RollingUpdate and rollout_undo durations and the '
                   'recovery-check latency of this world size the effect offset, the remediated window, the restore-to-clearance '
                   'budget and the '
                   'harness observation)' % missing)
    for k, p in gate_a_timings(ga):
        if p['provenance'] != 'MEASURED':
            why.append('PROSPECTIVITY: measurement.gate_a.%s provenance %s (a window input must be MEASURED on this world)' % (k, p['provenance']))
        if 'at' in p and _v.ts_epoch(p['at']) > seal:
            why.append('PROSPECTIVITY: measurement.gate_a.%s at %s is after the stage seal' % (k, p['at']))
    return why


def gate_a_timings(ga):
    """[(path, {value, provenance, ...})] of every gate_a timing, world-level and gate_a.per_service (I1 1.4), in a fixed order."""
    out = [(k, p) for k, p in sorted(ga.items()) if k != 'per_service']
    out += [('per_service.%s.%s' % (svc, k), p) for svc, t in sorted((ga.get('per_service') or {}).items()) for k, p in sorted(t.items())]
    return out


def gate_a_for(ga, svc, key):
    """(path, timing) of `key` for target `svc`: the target's gate_a.per_service entry when measured, else the world-level one."""
    t = ((ga.get('per_service') or {}).get(svc) or {}).get(key)
    if t is not None:
        return 'per_service.%s.%s' % (svc, key), t
    return (key, ga[key]) if key in ga else (None, None)


def binding(wp):
    """The arena.f6.bad-deploy.v1 binding requirement over the profile's release_runtime ref (I1 1.2). The ref pins the release
    runtime record; its good / bad digests are resolved and checked (good != bad, both pinned) at plan time."""
    req = {'schema': BINDING_SCHEMA, 'bad_variant': BAD_VARIANT['bad_variant'], 'variant': BAD_VARIANT['variant'], 'container': 'arena-node',
           'min_replicas': 1, 'max_replicas': MAX_BAD_DEPLOY_REPLICAS,
           'checked_by': 'fault/live BadDeployBinding.validate + production.EpisodeBadDeploy (nf_episode_target.go), at plan time'}
    rt = wp.get('release_runtime')
    if rt is None:
        return dict(req, status='REFUSED'), ['BINDING: the world profile carries no release_runtime {schema, sha256} (I1 1.2): no pinned '
                                             'good / bad-v1 image pair to swap']
    if rt.get('schema') != RELEASE_RUNTIME_SCHEMA:
        return dict(req, status='REFUSED', release_runtime=dict(rt)), ['BINDING: release_runtime schema %r is not %s'
                                                                        % (rt.get('schema'), RELEASE_RUNTIME_SCHEMA)]
    return dict(req, status='BOUND_BY_REF', release_runtime=dict(rt)), []


def _bounds_map(h):
    return {(math.inf if k == '+Inf' else float(k)): float(v) for k, v in h.items()}


def namespace_histogram(seg, wp):
    """(cumulative {le: count}, bounds, provenance) of the healthy namespace http latency, or (None, None, why)."""
    lat, bb = (seg.get('latency') or {}).get('namespace'), (seg.get('histogram_bounds_s') or {}).get('namespace')
    if lat is not None and bb is not None:
        return _bounds_map(lat), list(bb), 'MEASURED (segment latency.namespace)'
    fd = wp['traffic_plan']['front_door']['service']
    parts = [((seg.get('latency') or {}).get('target'), (seg.get('histogram_bounds_s') or {}).get('target'), fd)]
    parts += [((seg.get('services') or {}).get(s['name'], {}).get('latency'), (seg.get('services') or {}).get(s['name'], {}).get('histogram_bounds_s'),
               s['name']) for s in wp['services'] if s['name'] != fd]
    lack = [n for h, b, n in parts if h is None or b is None]
    if lack:
        return None, None, 'no latency.namespace and no latency for %s' % lack[:5]
    bb = parts[0][1]
    if any(b != bb for _, b, _ in parts):
        return None, None, 'per-service histogram_bounds_s differ (the maps cannot be summed)'
    tot = {}
    for h, _, _ in parts:
        for le, c in _bounds_map(h).items():
            tot[le] = tot.get(le, 0.0) + c
    les = sorted(set(tot) | {float(b) for b in bb} | {math.inf})
    run, out = 0.0, {}
    for le in les:           # a cumulative map may omit a bound: carry the previous cumulative count (conservative for D)
        run = max(run, tot.get(le, run))
        out[le] = run
    return out, list(bb), 'DERIVED (sum of the front-door latency.target and every segment.services latency map: the app services\' ' \
                          'http_request_duration_seconds histogram)'


def inflight_bound(cum, bounds):
    """D: the upper bound of the highest non-empty finite bucket; None when the +Inf bucket holds healthy observations."""
    les = sorted(cum)
    fin = [le for le in les if math.isfinite(le)]
    total = cum[math.inf]
    if not fin or cum[fin[-1]] < total:
        return None
    for le in fin:
        if cum[le] >= total:
            return le
    return fin[-1]


def series_stats(xs):
    if not xs or len(xs) < MIN_WINDOWS or sum(xs) <= 0:
        return None
    D = derive.dispersion(xs)
    tau, rho, _ = derive.autocorr_tau(xs)
    return {'windows': len(xs), 'D': _r(max(D, 1e-9) if math.isfinite(D) else 1.0), 'tau': _r(max(1.0, tau)), 'rho': [_r(x) for x in rho],
            'provenance': 'MEASURED (per-window request counts of the pre-injection segment)'}


def target_segment(measurement, wp, svc):
    """The first pre-injection segment carrying the target's series (segment.services{svc}; the front door through `target`)."""
    fd = wp['traffic_plan']['front_door']['service']
    for s in measurement['segments']:
        if svc == fd:
            return s, s['target']
        if svc in (s.get('services') or {}):
            return s, s['services'][svc]
    return None, None


# ---------------------------------------------------------------- the statistical measures

def effect_measure(n_b, x_b, lam_t, tau, D, pol):
    """F06-M-EFFECT target_non2xx_ratio_delta (one-sided, increase).

    p0u: one-sided (1 - alpha/2) Clopper-Pearson upper bound of the healthy target non-2xx ratio (x_b of n_b/tau effective requests).
    Mechanism: the bad revision fails e = 0.25 of business attempts on the covered (all, c = 1) replicas, independently per attempt,
    so the window delta is e c (1 - p0) = the nominal effect (taken at p0u: smaller, so more demanding).
    H0: delta = 0 (the bad build did not reach the traffic). H1: delta >= delta_min = the policy minimum effect.
    Test: PASS iff delta_hat >= c, c = max(normal z_(1-alpha/2) sd0(n) + 1/(2n); exact k/n, k the smallest count with
    P(Bin(n, p0u) >= k) <= alpha/2); the other alpha/2 covers p0 > p0u. Power at delta_min (normal, both variance terms)."""
    e, cov = BAD_VARIANT['error_fraction'], BAD_VARIANT['coverage']
    alpha, power = pol['planning_alpha'], pol['power']
    a2 = alpha / 2
    nb_eff = max(1, int(n_b / tau))
    p0u = cp_upper(x_b, nb_eff, a2)
    p0h = x_b / n_b if n_b else 0.0
    nominal = e * cov * (1 - p0u)
    d_min, mde_rule = mde_value(pol['minimum_effect'][EFFECT_METRIC], nominal)
    za = derive.z(1 - a2)

    def crit(n):
        c_norm = za * math.sqrt(p0u * (1 - p0u) * (1.0 / n + 1.0 / nb_eff)) + 0.5 / n
        return max(c_norm, k_exceed(n, p0u, a2) / n)

    def pw(n):
        c = crit(n)
        p1 = min(1.0, p0h + d_min)
        sd1 = math.sqrt(p1 * (1 - p1) / n + p0u * (1 - p0u) / nb_eff)
        return _phi_cdf((d_min - c) / sd1) if sd1 > 0 else float(d_min > c)
    n_req = _search_n(lambda n: pw(n) >= power) if d_min > 0 else None
    out = {'id': 'F06-M-EFFECT', 'metric': EFFECT_METRIC, 'direction': 'increase',
           'h0': 'delta = 0: the target non-2xx ratio in the effect window equals its healthy ratio (the bad build did not reach the traffic)',
           'h1': 'delta >= delta_min (the policy minimum effect of interest)',
           'scientific_meaning': 'a PASS credits that the bad image regression reached the target\'s callers through ordinary traffic; '
                                 'delta_min comes from the policy entry over the F06 nominal effect e c (1 - p0u) (mechanism + measured '
                                 'baseline; never a PASS/FAIL statistic)',
           'baseline': {'requests': n_b, 'errors': x_b, 'tau': _r(tau), 'effective_requests': nb_eff, 'p0_hat': _r(p0h),
                        'p0_upper': _r(p0u), 'provenance': 'MEASURED (pre-injection segment, target series)'},
           'nominal_effect': _r(nominal), 'nominal_rule': 'error_fraction %g x coverage %g x (1 - p0u)' % (e, cov),
           'delta_min': _r(d_min), 'mde_rule': mde_rule, 'alpha': _r(alpha),
           'alpha_split': 'alpha/2 for the baseline upper bound, alpha/2 for the window tail', 'power_target': power,
           'v1_reference': V1_REFERENCE['effect_target_non2xx_delta'],
           'infeasible_when': 'no effect window reaches the policy power at delta_min, or the expected window delta < delta_min'}
    if n_req is None:
        out.update(status='INFEASIBLE', reason='STATISTICAL_POWER: baseline %d effective requests; no effect window reaches power %.2f at '
                   'delta_min %.4f (alpha %.4g)' % (nb_eff, power, d_min, alpha))
        return out
    mu = derive.mu_for_count(n_req * tau, D, pol['assurance'])
    out.update(effective_n_required=n_req, window_mean_requests_required=_r(mu), effect_window_s_required=_r(mu / lam_t),
               criterion=_r(crit(n_req)), power_at_delta_min=_r(pw(n_req)), expected_delta=_r(nominal),
               sample_sufficiency='the realized effective count n / tau in the effect window must be >= %d (the planned window reaches it '
                                  'with probability >= %.3g, %s, at dispersion D %.3f); below it the check is INCONCLUSIVE'
                                  % (n_req, pol['assurance'], pol['assurance_source'], D),
               inconclusive_when='realized n / tau < %d, or a telemetry gap / missing scrape in the window' % n_req)
    if nominal < d_min:
        out.update(status='INFEASIBLE', reason='MECHANISM_SHARE: the nominal effect %.4f < delta_min %.4f' % (nominal, d_min))
        return out
    out['status'] = 'FEASIBLE'
    return out


def recovery_measure(n_b, x_b, lam_t, tau, D, replicas, pol):
    """F06-M-RECOVERY target_non2xx_ratio_delta (one-sided, decrease).

    H0 (NOT recovered): delta >= delta_nr = e c (1 - p0u) / R. Non-recovery is discrete: the smallest non-recovered state is ONE of the
    R serving replicas still on the bad build (even load balancing), so delta_nr is a mechanism boundary, not a policy minimum effect.
    H1 (recovered): delta = 0. RECOVERED iff delta_hat <= c_rec; Type I (crediting recovery while a replica is still bad) <= alpha/2
    (normal); power = P(RECOVERED | delta = 0) >= the policy power (exact binomial at p0u, conservative)."""
    e, cov = BAD_VARIANT['error_fraction'], BAD_VARIANT['coverage']
    alpha, power = pol['planning_alpha'], pol['power']
    a2 = alpha / 2
    nb_eff = max(1, int(n_b / tau))
    p0u = cp_upper(x_b, nb_eff, a2)
    d_nr = e * cov * (1 - p0u) / replicas
    za = derive.z(1 - a2)
    p1 = min(1.0, p0u + d_nr)

    def crit(n):
        return d_nr - za * math.sqrt(p1 * (1 - p1) / n + p0u * (1 - p0u) / nb_eff) - 0.5 / n

    def ok(n):
        c = crit(n)
        return c > 0 and binom_cdf(math.floor(c * n), n, p0u) >= power
    n_req = _search_n(ok)
    out = {'id': 'F06-M-RECOVERY', 'metric': EFFECT_METRIC, 'direction': 'decrease',
           'h0': 'NOT recovered: delta >= delta_nr (at least one of the %d serving replicas still runs the bad build)' % replicas,
           'h1': 'recovered: delta = 0 (every serving replica runs the good build)',
           'scientific_meaning': 'a PASS credits that no serving replica still answers with the bad build\'s errors; delta_nr = e c '
                                 '(1 - p0u) / R is one bad replica of R (mechanism + measured baseline + replicas)',
           'delta_nr': _r(d_nr), 'replicas': replicas, 'alpha': _r(alpha), 'power_target': power,
           'v1_reference': V1_REFERENCE['recovery_target_non2xx_delta'],
           'primary_criterion': 'pod identity (deterministic, F06-M-POD-IDENTITY): every serving pod Ready, not terminating, kubelet '
                                'imageID = the pinned good digest; this statistical check corroborates it on traffic',
           'infeasible_when': 'no judged window separates delta 0 from delta_nr at alpha / power'}
    if n_req is None:
        out.update(status='INFEASIBLE', reason='STATISTICAL_POWER: no recovery window separates delta 0 from %.4f at alpha %.4g / power %.2f '
                   '(baseline %d effective requests)' % (d_nr, alpha, power, nb_eff))
        return out
    mu = derive.mu_for_count(n_req * tau, D, pol['assurance'])
    out.update(status='FEASIBLE', effective_n_required=n_req, criterion=_r(crit(n_req)), judged_window_s_required=_r(mu / lam_t),
               sample_sufficiency='realized n / tau in RJ >= %d, else INCONCLUSIVE' % n_req,
               inconclusive_when='realized n / tau < %d, RJ not post-fault, or a telemetry gap' % n_req)
    return out


def post_recovery(seg, wp, ns, ns_stats, target_share, pol):
    """F06-M-POST-NS-NON2XX / F06-M-POST-NS-P95 (two-sided stationarity after the restore) sized at the policy minimum effects when
    the policy states them; otherwise the measure names the missing entry (A's compiler sizes it). Returns (record, problems)."""
    why = []
    alpha, power = pol['planning_alpha'], pol['power']
    cum, bb, hprov = namespace_histogram(seg, wp)
    rec = {'histogram_provenance': hprov, 'alpha_two_sided': _r(alpha),
           'h0': 'the world is stationary after the restore (namespace non-2xx and p95 equal their healthy baseline)',
           'h1': 'the restore left a departure >= the policy minimum effect (residual errors or latency)',
           'inconclusive_when': 'a counted completion before removed + D, a scrape gap beyond the measured bound, or fewer than the '
                                'minimum requests in RJ',
           'v1_reference_tolerances': {'non2xx_abs': V1_REFERENCE['post_recovery_non2xx_abs_delta'],
                                       'p95_rel': V1_REFERENCE['post_recovery_p95_rel_delta']}}
    if cum is None:
        why.append('MEASUREMENT_MISSING: %s in %s (the post-recovery p95 and the in-flight bound D are not measurable)' % (hprov, seg['evidence_id']))
        return dict(rec, status='INFEASIBLE', in_flight_bound_s=None), why
    d_inflight = inflight_bound(cum, bb)
    if d_inflight is None:
        why.append('INFLIGHT_UNBOUNDED: a healthy namespace observation beyond the last finite bucket (the in-flight bound after removed is unbounded)')
    q = derive.quantile_from_buckets(cum, 0.95)
    p95 = res = None
    if q is None or q['in_inf']:
        why.append('P95_UNRESOLVED: the healthy namespace p95 lies in an unbounded bucket')
    else:
        p95, res = q['x'], (q['hi'] - q['lo']) / 2 / q['x'] if q['x'] > 0 else math.inf
    rec.update(in_flight_bound_s=d_inflight, p95_healthy_s=_r(p95), p95_bucket=[q['lo'], q['hi']] if q and not q['in_inf'] else None,
               p95_bucket_half_width_rel=_r(res), target_namespace_share=_r(target_share))
    n_b, x_b = ns['requests'], ns['errors']
    nb_eff = max(1, int(n_b / ns_stats['tau']))
    p0u = cp_upper(x_b, nb_eff, alpha / 2)
    zz = derive.z(1 - alpha / 2) + derive.z(power)
    me = pol['minimum_effect']
    n_need = {}
    ent = me.get('ns_non2xx_ratio_delta')
    if ent is None:
        rec['non2xx'] = {'policy_entry_missing': 'minimum_effect.F06.ns_non2xx_ratio_delta',
                         'note': 'F06 does not size this check; A\'s compiler sizes the namespace stationarity check (its collateral rule)'}
    else:
        mde_n, rule = mde_value(ent, BAD_VARIANT['error_fraction'] * BAD_VARIANT['coverage'] * target_share * (1 - p0u))
        n_n = derive.n_for_tol(p0u * (1 - p0u), ns_stats['tau'], zz, mde_n, n_b)
        rec['non2xx'] = {'mde': _r(mde_n), 'mde_rule': rule, 'n_required': _r(n_n), 'p0_upper': _r(p0u)}
        if math.isfinite(n_n):
            n_need['non2xx'] = n_n
        else:
            why.append('STATISTICAL_POWER: no judged window holds the post-recovery non-2xx sample at mde %.4g (baseline %d effective '
                       'requests)' % (mde_n, nb_eff))
    ent = me.get('ns_http_p95_rel_delta')
    if ent is None:
        rec['p95'] = {'policy_entry_missing': 'minimum_effect.F06.ns_http_p95_rel_delta',
                      'note': 'F06 does not judge the p95 resolution nor size this check; A\'s compiler does (its resolution floor)'}
    else:
        mde_p, rule = mde_value(ent, math.nan)
        n_p = derive.order_stat_min_n(0.95, alpha)
        rec['p95'] = {'mde': _r(mde_p), 'mde_rule': rule, 'n_required_order_statistic': n_p}
        n_need['p95'] = n_p
        if res is not None and res >= mde_p:
            why.append('P95_RESOLUTION: the bucket holding the healthy namespace p95 %.4f s is [%g, %g] s: its half-width is %.3f of the '
                       'p95 >= the policy minimum effect %.3g, so interpolation alone can move the check across it (false-fail not '
                       'controlled); finer latency buckets (world_planner latency_buckets) are a world change'
                       % (p95, q['lo'], q['hi'], res, mde_p))
    rec['n_required'] = _r(max(n_need.values())) if n_need else None
    rec['window_s_required'] = (_r(derive.mu_for_count(max(n_need.values()), ns_stats['D'], pol['assurance']) / ns['rps'])
                                if n_need and ns['rps'] > 0 else None)
    rec['status'] = 'INFEASIBLE' if why else 'FEASIBLE'
    return rec, why


def harness_recovery(lam_c, anchor_tail_s, rj_end_s, pol, check_s):
    """The harness recovery observation (episodeharness recover / awaitCriterion), from the DEFAULT anchor `removed` (clearance). awaitCriterion takes `now` BEFORE each check and sleeps until now + RecoveryPoll, so with the measured upper bound h on
    one check (gate_a.harness_check_latency_s, I1 1.5) the checks start step = max(poll, h) apart from min evidence on, and the
    closing verdict lands h after the last check starts."""
    pp = PHASE_POLICY
    a = pol['assurance']
    t_ex = -math.log(1 - a) / lam_c  # first in-world caller call after removed + anchor_tail_s with probability >= a (Poisson)
    step = max(pp['recovery_poll_s'], check_s)
    t_met = pp['recovery_min_evidence_s'] + math.ceil(max(0.0, anchor_tail_s + t_ex - pp['recovery_min_evidence_s']) / step - 1e-12) * step
    t_close = t_met + (pp['recovery_consecutive'] - 1) * step + check_s
    obs = int(math.ceil(max(t_close, rj_end_s)))
    grace = int(obs + pp['controller_poll_s'] + 1)
    rec = {'criterion': 'VerifyRecovery over the cumulative window [removed, now): mutation absent AND caller calls exercised > 0 AND '
                        'failed == 0, %d consecutive checks %d s apart after %d s' % (pp['recovery_consecutive'], pp['recovery_poll_s'],
                                                                                     pp['recovery_min_evidence_s']),
           'phase_policy': dict(pp), 'caller_rps': _r(lam_c), 'first_call_after_tail_s': _r(t_ex), 'close_s': _r(t_close),
           'check_latency_s': check_s, 'check_step_s': step, 'first_met_check_s': _r(t_met),
           'anchor_tail_s': _r(anchor_tail_s), 'recovery_observation_s': obs, 'recovery_grace_s': grace,
           'rule': 'recovery_observation = max(first check on the max(poll, h) grid at or after min evidence and the anchor tail + '
                   'first caller call (policy count assurance), + (consecutive - 1) x max(poll, h) + h, RJ end); h = measured '
                   'gate_a.harness_check_latency_s; grace = observation + controller poll + 1 s (experiment_v2: grace > observation + poll)',
           'v1_reference_recovery_observation_s': V1_REFERENCE['harness_recovery_observation_s']}
    return rec


# I1 / I2 1.11 (gen-iface): a MEASURED parameter's evidence_id is exactly one segment evidence_id of the measurement; the selector
# inside it goes to evidence_key and several segments to evidence_ids. Written only once the interface defines them (else the
# selector stays in the source text and the record still validates).
def _evidence_ext():
    from v2.iface import fault
    spec = getattr(fault, 'PARAM', None)
    return spec is not None and {'evidence_key', 'evidence_ids'} <= set(spec.optional)


EVIDENCE_EXT = _evidence_ext()


def gate_a_key(path):
    """The I2 1.11 evidence_key selector of a gate_a path: gate_a.<k> or gate_a.per_service["svc"].<k>."""
    if path.startswith('per_service.'):
        _, svc, k = path.split('.', 2)
        return 'gate_a.per_service["%s"].%s' % (svc, k)
    return 'gate_a.%s' % path


def _p(value, provenance, source, at, evidence_id=None, evidence_key=None, evidence_ids=None):
    out = {'value': value, 'provenance': provenance, 'source': source, 'at': at}
    if evidence_id is not None:
        out['evidence_id'] = evidence_id
        if EVIDENCE_EXT and evidence_key is not None:
            out['evidence_key'] = evidence_key
        if EVIDENCE_EXT and evidence_ids is not None:
            out['evidence_ids'] = list(evidence_ids)
    return out


# ---------------------------------------------------------------- the adapter

class F06Adapter(FamilyAdapter):
    """F06 F-BAD-DEPLOY. Plans: the reviewed f06_smoke module itself (build_plan, executor, authorization), unchanged; the derived
    guard floor is CHECKED (the reviewed builder copies the template's value into both RUNNER.json files; a plan whose value is not
    the world's derived floor is refused). requirements(): the generic I2 derivation of the module docstring. No hold."""
    code, family, actuator, binding = 'F06', 'BAD_DEPLOY', 'F-BAD-DEPLOY', 'C12'
    template, authority, authority_sha256 = core.TEMPLATE, core.AUTHORITY, core.AUTHORITY_SHA
    driver_key, target_kind, seed_grant = 'driver_bad', 'kubernetes', core.SEED_GRANT
    remediation = dict(REMEDIATION)

    def module(self):
        if core.sha_file(core.__file__) != base.REVIEWED_CORE_SHA:
            raise core.Refused('%s is not the reviewed f06_smoke.py %s' % (core.__file__, base.REVIEWED_CORE_SHA))
        return core

    def build(self, release_root=None, domain_path=None, now=None, template=None, target_runner=None, diag_runner=None, ledger=None,
              max_candidates=core.MAX_CANDIDATES, review_path=None, sums_sha256=None):
        built = self.module().build_plan(release_root=release_root, domain_path=domain_path, now=now, template=template or core.TEMPLATE,
                                       target_runner=target_runner, ledger=ledger, max_candidates=max_candidates)
        bad = self.live_problems(built['plan'], built)
        if bad:
            raise core.Refused('; '.join(bad) + ' (the reviewed F06 builder copies the template value; applying another needs an f06_smoke edit)')
        return built

    def guard_floor_of(self, plan):
        tpl = core.load(os.path.join(plan['template']['path'], 'config', 'RUNNER.json'))
        return base.guard_floor(plan['v2_target']['service_count'], tpl.get('min_running_containers'))

    def conformance_rows(self, plan):
        return []

    # ------------------------------------------------------------------ I2

    def eligibility(self, world_profile):
        """Per service (name order): topology-eligible, or the exact reasons."""
        nodes = arena_node_services(world_profile)
        out = []
        for s in sorted(world_profile['services'], key=lambda x: x['name']):
            why = []
            callers = _callers(world_profile, s['name'], nodes)
            if s['kind'] != 'deployment':
                why.append('KIND: %s is a %s (the image swap and rollout_undo act on a Deployment)' % (s['name'], s['kind']))
            if not 1 <= s['replicas'] <= MAX_BAD_DEPLOY_REPLICAS:
                why.append('REPLICAS: %d outside [1, %d] (fault/live maxBadDeployReplicas)' % (s['replicas'], MAX_BAD_DEPLOY_REPLICAS))
            if not callers:
                why.append('NO_IN_WORLD_CALLER: the harness effect / recovery evidence is the in-world callers\' call registry '
                           '(fault/live workloadObserver); a target no in-world service calls synchronously is unverifiable')
            out.append({'service': s['name'], 'replicas': s['replicas'], 'role': s['role'], 'callers': callers, 'eligible': not why, 'reasons': why})
        return out

    def derivation(self, world_profile, measurement=None, overrides=None, *, policy=None):
        """The full F06 working for one world (every number with its rule). Deterministic; never raises on a bad world."""
        wp = world_profile
        d = {'family': self.code, 'actuator': self.actuator, 'world_profile': {'world_id': wp['world']['world_id'], 'sha256': wp['content_sha256']},
             'mechanism': {'operation': 'kubernetes.image_swap', 'recovery_mode': 'CONTROLLER_RECONCILE', 'params': {'bad_variant': 1, 'restore_on_recover': 1},
                           'affected_signal': 'bad_image_ops', 'variant': dict(BAD_VARIANT), 'source': 'arena/internal/fault/actuator/f6_baddeploy.go'},
             'v1_reference': dict(V1_REFERENCE), 'overrides': overrides, 'guard_floor': guard_floor_for(wp),
             'compound_roles_allowed': list(COMPOUND_ROLES_ALLOWED), 'holm_family': list(HOLM_FAMILY), 'targets': [],
             'front_door': wp['traffic_plan']['front_door']['service']}
        d['binding'], bwhy = binding(wp)
        d['constraints'] = []
        if not d['guard_floor']['reviewed_builder_runnable']:
            d['constraints'].append('C-2 (REVIEW-FO-CASE-B1-CATALOGUE-V2-c7e5c0e X-1): the derived floor %d is not the 21 the reviewed '
                                    'f06_smoke builder copies; F06Adapter.build refuses this world until a reviewed F06 builder applies '
                                    'the per-world floor (f06_smoke frozen)' % d['guard_floor']['value'])
        elig = self.eligibility(wp)
        d['eligibility'] = elig
        cands = [x for x in elig if x['eligible']]
        pol, pwhy = read_policy(policy)
        d['policy'] = pol
        if pol is not None:
            d['type_i'] = {
                'family_wise': pol['alpha_family_wise'], 'method': 'Holm over the %d hypotheses of HOLM_FAMILY' % len(HOLM_FAMILY),
                'planning_alpha': _r(pol['planning_alpha']), 'policy': pol['policy_id'],
                'planning_rule': 'every F06 check is sized at family_wise.alpha / m (Holm\'s most stringent step), so the stated power is '
                                 'a lower bound for whichever step the check takes',
                'controlled': 'P(at least one true null among these hypotheses is rejected in ONE episode) <= family_wise.alpha %.4g '
                              'under the stated binomial / effective-sample models. For F06-M-EFFECT a false rejection credits an absent '
                              'effect; for the recovery and stationarity checks it credits a recovery that did not occur or flags a '
                              'stationary world' % pol['alpha_family_wise'],
                'not_controlled': 'the probability that a valid fault episode ends REJECT or INCONCLUSIVE overall (it also includes the '
                                  'effect test\'s Type II <= 1 - power at delta_min, MISSING telemetry, the harness PHASE_TIMEOUT route and '
                                  'guard aborts); nor that each check or each valid episode has an alpha false-rejection probability; nor '
                                  'any rate across episodes'}
        if not cands:
            return dict(d, verdict='INFEASIBLE', reasons=['NO_ELIGIBLE_TARGET: %d services, none eligible' % len(elig)])
        problems = _input_problems(wp, measurement)
        if problems:
            return dict(d, verdict='INFEASIBLE', reasons=problems)
        if bwhy or pwhy:
            return dict(d, verdict='INFEASIBLE', reasons=bwhy + pwhy)
        ga = measurement['gate_a']
        tl = {x['service']: x['milli_rps'] / 1000.0 for x in wp['traffic_plan']['targeted_load']}
        d['inputs'] = {'measurement': measurement['content_sha256'], 'seal': _seal(measurement), 'policy': pol['sha256'],
                       'gate_a': {k: dict(v) for k, v in gate_a_timings(ga)}}
        targets = [self._target(wp, measurement, c, tl.get(c['service'], 0.0), pol) for c in cands]
        d['targets'] = targets
        d['selection'] = ('FIRST in service-name order of the targets whose pre-injection derivation is FEASIBLE (outcome-blind: fixed '
                          'before any deploy; a real plan takes the release factory-target order)')
        feas = [t for t in targets if t['verdict'] == 'FEASIBLE']
        if not feas:
            reasons = []
            for t in targets:
                reasons += ['%s: %s' % (t['service'], r) for r in t['reasons']]
            return dict(d, verdict='INFEASIBLE', reasons=reasons)
        d['selected_target'] = feas[0]['service']
        return dict(d, verdict='FEASIBLE', reasons=[])

    def _target(self, wp, measurement, c, targeted_rps, pol):
        svc = c['service']
        out = {'service': svc, 'replicas': c['replicas'], 'callers': c['callers']}
        seg, ser = target_segment(measurement, wp, svc)
        if seg is None:
            return dict(out, verdict='INFEASIBLE', reasons=['MEASUREMENT_MISSING: no pre-injection segment carries segment.services.%s' % svc])
        why = []
        ga = measurement['gate_a']
        step = float(seg['step_s'])
        tr, te = ser['requests'], ser['errors']
        dur = step * len(tr)
        n_b, x_b = int(round(sum(tr))), int(round(sum(te)))
        lam_t = n_b / dur if dur else 0.0
        lam_c = lam_t - targeted_rps
        ns = {'requests': int(round(sum(seg['namespace']['requests']))), 'errors': int(round(sum(seg['namespace']['errors'])))}
        ns['rps'] = ns['requests'] / dur if dur else 0.0
        st, ns_stats = series_stats(tr), series_stats(seg['namespace']['requests'])
        if st is None or ns_stats is None:
            why.append('MEASUREMENT_INSUFFICIENT: %s needs >= %d non-empty windows of target and namespace requests (D and tau, the '
                       'effective sample size)' % (seg['evidence_id'], MIN_WINDOWS))
        if lam_c <= 0:
            why.append('NO_CALLER_TRAFFIC: the measured %.3f rps is all targeted load' % lam_t)
        cadence = wp['telemetry_cadence']['scrape_interval_s']
        g = float(max([cadence, step] + list(seg['scrape']['gaps_s'])))
        g_ks = float(ga['kube_state_scrape_gaps_s']['value']) if 'kube_state_scrape_gaps_s' in ga else None
        g_rec = max(g, g_ks or 0.0)
        share = lam_t / ns['rps'] if ns['rps'] else 0.0
        out.update(segment=seg['evidence_id'], segment_end=seg['end'], rps=_r(lam_t), caller_rps=_r(lam_c), targeted_load_rps=_r(targeted_rps),
                   namespace_share=_r(share), max_scrape_gap_s=g, kube_state_scrape_gap_s=g_ks, recovery_scrape_term_s=g_rec,
                   skew_allowance_s=step, series=st, namespace_series=ns_stats,
                   telemetry_common_q01_risk=('the measured max gap %g s exceeds the V1 reference telemetry.max_gap_seconds %g s: a V1-bound '
                                              'Q01 evaluator would mark Q01-TELEMETRY MISSING (INCONCLUSIVE); label only'
                                              % (g, V1_REFERENCE['telemetry_max_gap_s']))
                   if g > V1_REFERENCE['telemetry_max_gap_s'] else None)
        tim = {k: gate_a_for(ga, svc, k) for k in GATE_A_REQUIRED}
        lack = [k for k, (path, _) in sorted(tim.items()) if path is None]
        if lack:
            why.append('MEASUREMENT_MISSING: measurement.gate_a has no %s for %s (world-level or per_service)' % (lack, svc))
        else:
            out['gate_a_paths'] = {k: path for k, (path, _) in sorted(tim.items())}
        if why:
            return dict(out, verdict='INFEASIBLE', reasons=why)
        rollout_s, undo_s = float(tim['rollout_s'][1]['value']), float(tim['undo_s'][1]['value'])
        pr, reasons = post_recovery(seg, wp, ns, ns_stats, share, pol)
        eff = effect_measure(n_b, x_b, lam_t, st['tau'], st['D'], pol)
        rec = recovery_measure(n_b, x_b, lam_t, st['tau'], st['D'], c['replicas'], pol)
        out.update(effect=eff, family_recovery=rec, post_recovery=pr)
        reasons = [x['reason'] for x in (eff, rec) if x['status'] != 'FEASIBLE'] + reasons
        D = pr.get('in_flight_bound_s')
        if reasons or D is None:
            return dict(out, verdict='INFEASIBLE', reasons=reasons or ['INFLIGHT_UNBOUNDED: no in-flight bound'])
        o_e = rollout_s + D + g + step
        w = eff['effect_window_s_required']
        eff.update(start_offset_s=_r(o_e), v1_reference_start_offset_s=V1_REFERENCE['effect_start_offset_s'],
                   start_offset_rule='measured rollout_s (the bad RollingUpdate completes) + in-flight bound D (requests admitted to good '
                                     'pods drain) + max scrape gap g (Q01 counts from the last scrape at or before the start) + one '
                                     'export step (clock-skew allowance), from applied')
        r = eff['delta_min'] / eff['nominal_effect']
        w_rem = max(w, undo_s * r / (1 - r)) if r < 1 else math.inf
        eff['remediated'] = {
            'rule': 'a member remediated by rollout_undo (compound member B, or mode true): its effect window is [applied + start offset, '
                    'remediation start + undo_s]; the bad share is 1 until the undo starts and conservatively 0 during the undo, so the '
                    'pre-undo span w is the larger of the powered window and undo_s r / (1 - r), r = delta_min / nominal (share x '
                    'nominal >= delta_min)',
            'pre_undo_window_s': _r(w_rem), 'undo_s': undo_s, 'effect_window_s': _r(w_rem + undo_s),
            'bad_share': _r(w_rem / (w_rem + undo_s)), 'share_required': _r(r),
            'remediation_earliest_after_applied_s': _r(o_e + w_rem),
            'requirement': 'the remediation (rollout_undo) must not start before applied + %.3f s, else F06-M-EFFECT is INCONCLUSIVE'
                           % (o_e + w_rem)}
        to_clear = max(rollout_s, undo_s)   # restore start -> removed (clearance): precedes the default anchor
        o_r = D + g_rec + step
        rj = max(x for x in (pr.get('window_s_required'), rec['judged_window_s_required'], 2 * g_rec) if x is not None)
        pr.update(start_offset_s=_r(o_r), judged_window_s=_r(rj), anchor='removed (default anchor semantics: ClearedAt)',
                  restore_to_clearance_s=_r(to_clear),
                  start_offset_rule='from removed (the default anchor = the actuator ClearedAt: restored revision rolled out, every serving '
                                    'pod on the good digest, workload settled): in-flight bound D (attempts admitted before clearance '
                                    'complete within D) + max(http, kube_state) scrape gap + one export step',
                  variant_after_restore_tail={
                      'mode': 'after_restore_tail', 'tail_s': max(1, int(math.ceil(D))), 'status': 'GATED',
                      'note': 'OPTIONAL labelled variant, NOT used by any F06 window: the I5 recovery_anchor is refused by executor_config '
                              'for r3 until B N-5 is reviewed (reports/REVIEW-GO-SEMANTICS-GEN-B-DELTA3-db540a0.md); F06 needs no anchor'},
                  judged_window_rule='max(post-recovery sample at the policy MDE when stated, family-recovery window, 2 scrape gaps '
                                     '(q01/evaluate.go recoveryWindow counts an increase between two scrapes))',
                  v1_reference_start_offset_s=V1_REFERENCE['recovery_start_offset_s'])
        hr = harness_recovery(lam_c, 0.0, o_r + rj, pol, float(tim['harness_check_latency_s'][1]['value']))
        hr['recovery_grace_s'] = int(math.ceil(to_clear)) + hr['recovery_grace_s']   # the restore runs before removed
        ttl = int(math.ceil(o_e + w))
        baseline = int((wp.get('durations') or {}).get('baseline_s') or 0)
        onset = baseline + MIN_ONSET_AFTER_BASELINE_S
        window = onset + ttl + int(math.ceil(to_clear)) + hr['recovery_observation_s']
        timing = {'baseline_s': baseline, 'onset_s': onset, 'fault_ttl_s': ttl, 'recovery_observation_s': hr['recovery_observation_s'],
                  'recovery_grace_s': hr['recovery_grace_s'], 'observation_window_s': window, 'judged_recovery_window_s': _r(rj),
                  'restore_to_clearance_s': _r(to_clear),
                  'rule': 'ttl = effect start offset + required effect window (from applied); window = onset + ttl + restore to clearance '
                          'max(rollout_s, undo_s) + recovery observation (from removed) '
                          '<= %d s (experiment_v2 MaxExperimentWindow); deploy / teardown overhead is the executor\'s (B) and is '
                          're-checked by the contract builder; floors %s' % (MAX_EXPERIMENT_WINDOW_S, FLOORS_SOURCE),
                  'baseline_provenance': 'DECLARED (profile durations.baseline_s); its sufficiency is the common Q01 baseline derivation'}
        out.update(harness_recovery=hr, timing=timing)
        if not math.isfinite(w_rem) or w_rem + undo_s > fault_max_window():
            reasons.append('WALL_CLOCK: remediated effect window %s s > %d s' % (_r(w_rem + undo_s), fault_max_window()))
        if window > MAX_EXPERIMENT_WINDOW_S:
            reasons.append('WALL_CLOCK: observation window %d s > %d s' % (window, MAX_EXPERIMENT_WINDOW_S))
        return dict(out, verdict='INFEASIBLE' if reasons else 'FEASIBLE', reasons=reasons)

    # ------------------------------------------------------------------ the I2 record

    def requirements(self, world_profile, measurement=None, overrides=None, *, policy=None):
        """I2 fault-requirements.v1 rev 1.2 (base.i2_record / i2_refusal) from derivation(). REQUIREMENTS when a target is FEASIBLE,
        else a quantified REFUSED whose class is the first reason's (deterministic order)."""
        d = self.derivation(world_profile, measurement, overrides, policy=policy)
        gf = d['guard_floor']
        pol = d['policy']
        at0 = _seal(measurement) if measurement is not None and 'stage' in measurement else world_profile['produced_at']
        requires = {'workload_kinds': ['deployment'], 'rbac': ['get/patch deployments', 'get/list pods', 'create pods/exec (caller call registry)'],
                    'technology': [], 'runtime_control': True, 'rollout_strategy': 'RollingUpdate'}
        elig = {e['service']: e for e in d['eligibility']}
        feas = [t for t in d['targets'] if t['verdict'] == 'FEASIBLE']
        excluded = [{'service': e['service'], 'reason': '; '.join(e['reasons'])} for e in d['eligibility'] if not e['eligible']]
        excluded += [{'service': t['service'], 'reason': '; '.join(t['reasons'])} for t in d['targets'] if t['verdict'] != 'FEASIBLE']
        rule = ('an app Deployment (arena-node) with 1..%d replicas that an in-world service calls synchronously (sync_http), with its '
                'segment.services series, measurement.gate_a rollout_s / undo_s and a FEASIBLE effect / recovery / post-recovery '
                'derivation under the science policy' % MAX_BAD_DEPLOY_REPLICAS)
        eligibility = {'rule': rule, 'eligible': [{'service': t['service'], 'slot': None, 'kind': 'kubernetes'} for t in feas],
                       'excluded': sorted(excluded, key=lambda x: x['service'])}
        signals = [{'metric': EFFECT_METRIC, 'role': 'effect', 'direction': 'increase', 'series': 'target',
                    'notes': 'F06-M-EFFECT: http_requests_total{service=<target>} non-2xx / all, window - baseline'},
                   {'metric': EFFECT_METRIC, 'role': 'recovery', 'direction': 'decrease', 'series': 'target',
                    'notes': 'F06-M-RECOVERY over the scrape-phase-aware RJ'},
                   {'metric': 'caller_visible_error_ratio_delta', 'role': 'mechanism', 'direction': 'increase', 'series': 'edge',
                    'notes': 'caller 502 (corroborating, no Type I spent): a required call fails only when every attempt fails (0.25^(retries+1))'},
                   {'metric': 'target_pod_replaced', 'role': 'quiescence', 'direction': 'increase', 'series': 'pod',
                    'notes': 'pod / image identity: the restored pods are new pods Ready on the pinned good digest (kubelet imageID); the '
                             'Deployment / namespace UIDs stay fixed'},
                   {'metric': 'ns_non2xx_ratio_delta', 'role': 'quiescence', 'direction': 'decrease', 'series': 'namespace',
                    'notes': 'F06-M-POST-NS-NON2XX over RJ'},
                   {'metric': 'ns_http_p95_rel_delta', 'role': 'quiescence', 'direction': 'decrease', 'series': 'namespace',
                    'notes': 'F06-M-POST-NS-P95 over RJ'}]
        code_src = ' (established no later than the measurement seal)'
        params = {'bad_variant': _p(1, 'DECLARED', BAD_VARIANT['source'] + code_src, at0),
                  'error_fraction': _p(BAD_VARIANT['error_fraction'], 'DECLARED', BAD_VARIANT['source'] + code_src, at0),
                  'coverage': _p(BAD_VARIANT['coverage'], 'DECLARED', BAD_VARIANT['coverage_source'] + code_src, at0),
                  'min_running_containers': _p(gf['value'], 'DECLARED', 'guard floor of this world (derived): %s; inputs %d arena-node Deployments, %d '
                                               'replicas (I1 profile)' % (gf['method'], gf['inputs']['arena_node_deployments'],
                                                                          gf['inputs']['arena_node_replicas']), at0)}
        notes = ['compound_roles_allowed: %s (F06 is only ever member B, the bad-deploy binding)' % ','.join(COMPOUND_ROLES_ALLOWED)]
        if 'type_i' in d:
            notes += [d['type_i']['controlled'], 'NOT controlled: ' + d['type_i']['not_controlled']]
        if pol is not None and pol['missing']:
            notes.append('POLICY entries absent (named, not substituted): %s' % ', '.join(pol['missing']))
        notes += d['constraints']
        fields = dict(requires=requires, target_eligibility=eligibility, signals=signals, observable_signals=['kube_state', 'metrics', 'traces'],
                      compound_roles_allowed=list(COMPOUND_ROLES_ALLOWED))
        inputs = [_v.ref(world_profile)] + ([_v.ref(measurement)] if measurement is not None and 'content_sha256' in measurement else []) \
            + ([{'schema': policy['schema'], 'sha256': policy['content_sha256']}] if pol is not None else [])
        fields['derivation'] = {'method': 'families/f06.py derivation over I1 rev 1.2 (segment.services, cumulative le maps, measurement.gate_a, '
                                          'profile.release_runtime) and the I3 science policy',
                                'inputs': inputs,
                                'formula': 'see the module docstring: offsets from measured rollout_s / undo_s, in-flight D, scrape gaps and '
                                           'the export step; windows from the policy alpha / power / count assurance / minimum effects'}
        if 'selected_target' in d:
            t = [x for x in feas if x['service'] == d['selected_target']][0]
            fields.update(self._selected(t, d, measurement, params, notes))
        mechanism = {'description': 'image swap of the target Deployment to the pinned bad-v1 build (25 % of business attempts answer a '
                                    'generic 500, per attempt); restore = the good image (controller), remediation rollout_undo',
                     'moves': {EFFECT_METRIC: 'increase'}, 'params': params}
        fields.update(mechanism=mechanism, notes=notes[:64])
        if d['verdict'] == 'FEASIBLE':
            return self.i2_record(world_profile, **fields)
        first = d['reasons'][0] if d['reasons'] else 'NO_FEASIBLE_TARGET'
        reason = first.split(': ', 1)[1] if ': ' in first and first.split(': ', 1)[0] in elig else first
        numbers = {'eligible_targets': len([e for e in d['eligibility'] if e['eligible']]), 'feasible_targets': len(feas),
                   'reasons': len(d['reasons']), 'min_running_containers': gf['value']}
        if pol is not None:
            numbers.update(planning_alpha=_r(pol['planning_alpha']), power=pol['power'], policy_entries_missing=len(pol['missing']))
        else:
            numbers['policy_given'] = policy is not None
        t0 = next((t for t in d['targets'] if t.get('post_recovery')), None)
        if t0 is not None and t0['post_recovery'].get('p95_bucket_half_width_rel') is not None:
            numbers['p95_bucket_half_width_rel'] = t0['post_recovery']['p95_bucket_half_width_rel']
        cls = REFUSAL_CLASS.get(_code(reason), 'STATISTICAL_POWER')
        for k in ('measures', 'safety_screens', 'contract_bounds', 'effect_window_s'):
            fields.pop(k, None)
        return self.i2_refusal(world_profile, cls, reason, numbers, **fields)

    def _selected(self, t, d, measurement, params, notes):
        """measures[], safety_screens[], contract_bounds{} and effect_window_s of the selected target; params / notes extended."""
        e, rc, pr, hr, tm = t['effect'], t['family_recovery'], t['post_recovery'], t['harness_recovery'], t['timing']
        pol, ga, seg, seg_end, seal = d['policy'], measurement['gate_a'], t['segment'], t['segment_end'], _seal(measurement)

        def gp(k):   # evidence_id = the segment id (I2 1.11); the gate_a selector is the evidence_key
            path, x = gate_a_for(ga, t['service'], k)
            return _p(x['value'], 'MEASURED', 'measurement.gate_a.%s: %s (pre-injection Gate-A stage of this world)' % (path, GATE_A_DESC[k]),
                      x.get('at', seal), seg, gate_a_key(path))
        M = lambda v, s, key=None: _p(v, 'MEASURED', s, seg_end, seg, key)  # noqa: E731
        keys = ', '.join(gate_a_key(gate_a_for(ga, t['service'], k)[0]) for k in GATE_A_REQUIRED)
        Dv = lambda v, s: _p(v, 'MEASURED', 'derived from measured inputs (segment %s; %s): %s' % (seg, keys, s), seal, seg,  # noqa: E731
                             None, [seg])
        fd = t['service'] == measurement_front_door(d)
        tkey = 'target' if fd else 'services["%s"]' % t['service']
        nkey = 'latency.namespace' if pr['histogram_provenance'].startswith('MEASURED') else None
        params.update({
            'target_replicas': _p(t['replicas'], 'DECLARED', 'I1 world-profile services[%s].replicas' % t['service'], seal),
            'rollout_s': gp('rollout_s'), 'undo_s': gp('undo_s'), 'harness_check_latency_s': gp('harness_check_latency_s'),
            'in_flight_bound_s': M(pr['in_flight_bound_s'], 'highest non-empty finite healthy namespace latency bucket (%s)' % pr['histogram_provenance'], nkey),
            'max_scrape_gap_s': M(t['max_scrape_gap_s'], 'max(scrape interval, export step, measured segment gaps)', 'scrape.gaps_s'),
            'export_step_s': M(t['skew_allowance_s'], 'segment step_s (the export grid; the clock-skew allowance)', 'step_s'),
            'target_baseline_rps': M(t['rps'], 'target requests / segment duration (segment %s)' % tkey, tkey),
            'target_baseline_non2xx_upper': M(e['baseline']['p0_upper'], 'one-sided Clopper-Pearson upper bound of the healthy target ratio', tkey),
            'effect_start_offset_s': Dv(e['start_offset_s'], e['start_offset_rule']),
            'restore_to_clearance_s': Dv(pr['restore_to_clearance_s'], 'max(rollout_s, undo_s): restore start -> removed (wall-clock budget)'),
            'recovery_start_offset_s': Dv(pr['start_offset_s'], pr['start_offset_rule'])})
        if 'kube_state_scrape_gaps_s' in ga:
            params['kube_state_scrape_gap_s'] = gp('kube_state_scrape_gaps_s')
        pp = {'policy': pol['policy_id'], 'alpha': _r(pol['planning_alpha']), 'power': pol['power'], 'count_assurance': pol['assurance']}
        rem = e['remediated']
        measures = [
            {'id': 'F06-M-EFFECT', 'role': 'effect', 'metric': EFFECT_METRIC, 'direction': 'increase', 'window': 'effect',
             'definition': 'target non-2xx ratio over [applied + effect_start_offset_s, removed) minus the healthy baseline; PASS iff '
                           '>= criterion (one-sided; H0 delta = 0, H1 delta >= delta_min)',
             'params': dict(pp, delta_min=e['delta_min'], criterion=e['criterion'], effective_n=e['effective_n_required'],
                            start_offset_s=e['start_offset_s'], window_s=e['effect_window_s_required'],
                            remediated_effect_window_s=rem['effect_window_s'], mde_source=pol['minimum_effect'][EFFECT_METRIC]['path'])},
            {'id': 'F06-M-RECOVERY', 'role': 'recovery', 'metric': EFFECT_METRIC, 'direction': 'decrease', 'window': 'recovery',
             'definition': 'target non-2xx ratio over RJ [removed + recovery_start_offset_s, + judged_window_s) minus the baseline '
                           '(default anchor: removed = ClearedAt; no executor recovery_anchor); '
                           'RECOVERED iff <= criterion (H0 delta >= delta_nr: one bad replica of R)',
             'params': dict(pp, delta_nr=rc['delta_nr'], criterion=rc['criterion'], effective_n=rc['effective_n_required'],
                            start_offset_s=pr['start_offset_s'], window_s=pr['judged_window_s'], replicas=t['replicas'],
                            anchor='removed', variant_after_restore_tail_s=pr['variant_after_restore_tail']['tail_s'],
                            variant_status='GATED (optional; not used by any F06 window)')},
            {'id': 'F06-M-POD-IDENTITY', 'role': 'recovery', 'metric': 'target_pod_replaced', 'direction': 'increase', 'window': 'recovery',
             'definition': 'deterministic: every serving target pod is a new pod, Ready, not terminating, kubelet imageID = the pinned '
                           'good digest of the release runtime; the Deployment UID is unchanged',
             'params': {'start_offset_s': pr['start_offset_s'], 'kube_state_scrape_gap_s': t['kube_state_scrape_gap_s']}}]
        for mid, metric, key in (('F06-M-POST-NS-NON2XX', 'ns_non2xx_ratio_delta', 'non2xx'), ('F06-M-POST-NS-P95', 'ns_http_p95_rel_delta', 'p95')):
            x = pr[key]
            mp = dict(pp, start_offset_s=pr['start_offset_s'], window_s=pr['judged_window_s'])
            if 'policy_entry_missing' in x:
                mp['policy_entry_missing'] = x['policy_entry_missing']
            else:
                mp.update(mde=x['mde'], mde_source=x['mde_rule'])
            measures.append({'id': mid, 'role': 'recovery', 'metric': metric, 'direction': 'decrease', 'window': 'recovery',
                             'definition': 'two-sided stationarity of the namespace %s over RJ against the healthy baseline (H0 '
                                           'stationary; H1 departure >= the policy minimum effect)' % ('non-2xx ratio' if key == 'non2xx' else 'p95'),
                             'params': mp})
        screens = [
            {'id': 'F06-S-GUARD-FLOOR', 'class': 'SAFETY_CEILING', 'enforced_at': 'ADMISSION',
             'description': 'guard v4 running-container floor = %d for this world (never relaxed)' % d['guard_floor']['value'],
             'ref': 'families/base.py GUARD_FLOOR_RULE'},
            {'id': 'F06-S-REPLICAS', 'class': 'SAFETY_CEILING', 'enforced_at': 'PLANNING',
             'description': 'target replicas in [1, %d]' % MAX_BAD_DEPLOY_REPLICAS, 'ref': 'fault/live/baddeploy.go maxBadDeployReplicas'},
            {'id': 'F06-S-BINDING', 'class': 'ADMISSION', 'enforced_at': 'ADMISSION',
             'description': 'the release_runtime ref resolves to pinned good / bad-v1 digests in one repository, bad != good',
             'ref': 'fault/live BadDeployBinding.validate (%s)' % BINDING_SCHEMA},
            {'id': 'F06-S-ROLLOUT-QUIET', 'class': 'QUIESCENCE', 'enforced_at': 'LIVE_GATE',
             'description': 'before injection: deployment/<target> updated == ready == available == replicas, no terminating pod, no '
                            'rollout in progress (measured healthy pod churn %s / min)' % (ga['pod_churn_per_min']['value'] if 'pod_churn_per_min' in ga else 'not measured')}]
        if d['constraints']:
            screens.append({'id': 'F06-S-REVIEWED-BUILDER', 'class': 'ADMISSION', 'enforced_at': 'PLANNING',
                            'description': 'F06Adapter.build refuses a world whose derived guard floor is not the reviewed builder\'s 21 (C-2)'})
        bounds = {
            'effect_window_s': {'lo': e['effect_window_s_required'], 'unit': 's', 'class': 'STATISTICAL_POWER',
                                'detail': 'F06-M-EFFECT effective n at the policy power / count assurance'},
            'effect_start_offset_s': {'lo': e['start_offset_s'], 'unit': 's', 'class': 'EXECUTOR', 'detail': e['start_offset_rule']},
            'recovery_start_offset_s': {'lo': pr['start_offset_s'], 'unit': 's', 'class': 'EXECUTOR', 'detail': pr['start_offset_rule']},
            'recovery_window_s': {'lo': pr['judged_window_s'], 'unit': 's', 'class': 'STATISTICAL_POWER', 'detail': pr['judged_window_rule']},
            'recovery_observation_s': {'lo': hr['recovery_observation_s'], 'unit': 's', 'class': 'EXECUTOR', 'detail': hr['rule']},
            'remediation_earliest_after_applied_s': {'lo': rem['remediation_earliest_after_applied_s'], 'unit': 's', 'class': 'STATISTICAL_POWER',
                                                     'detail': rem['requirement']},
            'max_clock_skew_s': {'hi': t['skew_allowance_s'], 'unit': 's', 'class': 'EXECUTOR',
                                 'detail': 'the F06 offsets reserve one measured export step for clock skew; a contract allowing more must '
                                           're-derive F06'},
            'observation_window_s': {'lo': tm['observation_window_s'], 'hi': MAX_EXPERIMENT_WINDOW_S, 'unit': 's', 'class': 'EXECUTOR',
                                     'detail': tm['rule']}}
        notes += ['selected target %s (%s)' % (t['service'], d['selection']),
                  'EFFECT H0: %s; H1: %s; %s' % (e['h0'], e['h1'], e['scientific_meaning']),
                  'EFFECT sufficiency: %s; INCONCLUSIVE when %s; INFEASIBLE when %s' % (e['sample_sufficiency'], e['inconclusive_when'], e['infeasible_when']),
                  'RECOVERY H0: %s; H1: %s; %s; primary %s' % (rc['h0'], rc['h1'], rc['scientific_meaning'], rc['primary_criterion']),
                  'POST-RECOVERY: H0 %s; H1 %s; INCONCLUSIVE when %s' % (pr['h0'], pr['h1'], pr['inconclusive_when']),
                  'REMEDIATED (compound member B / rollout_undo): %s' % rem['rule'],
                  'RECOVERY ANCHOR: default semantics only (removed = ClearedAt); no executor recovery_anchor is required. Variant '
                  'after_restore_tail tail_s %d is optional and GATED for r3 (B N-5, REVIEW-GO-SEMANTICS-GEN-B-DELTA3-db540a0)'
                  % pr['variant_after_restore_tail']['tail_s'],
                  'HARNESS: %s; %s' % (hr['criterion'], hr['rule']),
                  'BINDING: %s %s' % (d['binding']['schema'], d['binding']['status'])]
        if t.get('telemetry_common_q01_risk'):
            notes.append(t['telemetry_common_q01_risk'])
        return {'measures': measures, 'safety_screens': screens, 'contract_bounds': bounds, 'effect_window_s': rem['effect_window_s']}


def measurement_front_door(d):
    return d.get('front_door')


def fault_max_window():
    """The I2 effect_window_s ceiling (iface.fault.MAX_EFFECT_WINDOW_S = experiment_v2 MaxExperimentWindow)."""
    from v2.iface import fault
    return fault.MAX_EFFECT_WINDOW_S
