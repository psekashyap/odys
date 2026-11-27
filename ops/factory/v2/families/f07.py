"""F07 family adapter (families/f07.py, owned by family workstream C-F07): F-KAFKA-CONSUMER-SLOWDOWN.

The class body's executor fields (template lr-d4-p24, authority, driver, provider opt-in, K0-K7 queue admission) are moved from
smoke/adapters.py; the remediation is the catalogue-v2 observe-only restart (27b09e8 via base 855f593), and the C-1 catalogue-v2
adoption is a declared hold, lifted only at authorization by base.ADOPTION_GO (base.hold_problems: no lift and a synthetic lift are
both AUTHORIZATION_REQUIRED at the LIVE_GATE; neither is an I2 refusal - a live-mode fo-case plan is blocked by
base.mode_basis_problems until the C-1 GO exists, a live-mode authorization check). This module implements the I2 hook
requirements(world_profile, measurement=None, overrides=None, *, policy=None) and its derivation. Pure and deterministic: no
cluster, no process, no clock, no file read (produced_at is the profile's).

Inputs (I1 rev 1.2, iface.world; I3, iface.derivation)
  world_profile  world-profile.v2: services with kind / replicas / role / queue_slots (consumer slots may carry
                 consumer_concurrency and consumer_rps, each {value, provenance}), dependency_graph.
  measurement    world-measurement.v1 whose world_profile ref is this profile, with the consumer's queue series in
                 segment.slots{'<consumer>/<slot>'}: per-window depth, consumed, handler_s, arrival_counts, handler_mean_s, step_s,
                 scrape gaps_s. handler_s[i] is the SUM of handler seconds over the messages consumed in window i (lead ruling: the
                 increase of queue_consume_duration_seconds_sum); the per-window mean is handler_s[i] / consumed[i] for consumed > 0.
  policy         an I3 science-policy.v1 (validated by the I3 interface, iface.derivation.validate_policy): family_wise.alpha,
                 power, minimum_effect.F07.slot_queue_depth_growth (attenuation x the mechanism nominal effect) and the frozen
                 design note 'design ci_level = x:' (I3 has no ci field). Nothing statistical is hard-coded here; without a policy (or with an invalid
                 policy or a missing entry) the record is a quantified refusal of class POLICY (I2 rev 1.4) that names the missing
                 entries, and it still carries the policy-free measured parameters.
  overrides      not needed by F07 (no override changes the consumer or the topic); ignored.

Mechanism (read from the code, not assumed)
  - arena/internal/fault/actuator/unverified.go + fault/live/kafka.go: a franz-go FETCH PAUSE on the existing consumer client of ONE
    resolved pod (kubectl exec -> /arena-node control kafka apply). Its only parameter is `partition` (-1 whole topic, N >= 0 one
    partition). Recovery is CONTROLLER_RECONCILE (the pause never expires on its own). Kafka only: a RabbitMQ (queue.amqp) consumer
    slot is excluded here with its reason (it is F08's, F-RABBIT-CONSUMER-SLOWDOWN).
  - fault/live/resolver.go soleReadyPod: the target Deployment must have exactly ONE ready pod (anything else is refused as ambiguous).
  - worldgen/kafka_capacity.go: one logical queue = one topic with exactly ONE partition, so partition -1 and 0 are the same scope.
  - consumer concurrency c: I1 queue_slots[].consumer_concurrency with its provenance. Absent, c = 1 only for an arena-worldgen world,
    because the arena runtime fixes it: queue/kafka.go:743 KafkaConsumerRunner.Run refuses cfg.Concurrency != 1 and
    queue/kafka.go:410 polls PollRecords(ctx, 1) (one record per handler call: no batch consumption); any other world refuses
    (TELEMETRY). A Kafka slot declaring c != 1 contradicts that runtime and refuses (MECHANISM); a V1_REFERENCE value refuses (it
    would feed the drain and the window, review M-4).
  - healthy service rate mu_h = c / h_hi, capped by I1 consumer_rps when that is smaller. h_hi is the upper end, at the policy
    ci_level, of the ratio estimator h = sum(handler_s) / sum(consumed) of the per-message handler time, whose standard error comes
    from the window residuals handler_s[i] - h consumed[i] (cluster / ratio estimator; it carries the measured service-time spread).
  So the paused consumer's service rate is mu_f = 0: the slowdown factor s = 1 - mu_f / mu_h is fixed at 1 by the mechanism. What is
  derived per world is the fault duration T_f (the actuator TTL) and the minimum slowdown factor s_min that would still make the
  backlog observable (reported so that the margin of the fixed pause over what is needed is explicit).

Fluid queue model (derive.py section 4: backlog (lambda - mu_f) T, drained at mu_h - lambda), with uncertainty
  - lambda: measured arrival rate by conservation, arrivals_i = consumed_i + depth_i - depth_(i-1) over the slot segment's windows;
    Poisson score CI at the policy ci_level, widened by the measured index of dispersion D of the per-window arrivals (D >= 1 used).
  - healthy depth null: stationary marginal tail P(depth >= k) <= rho_eff^k, rho_eff = max(lambda_hi / mu_h, m / (1 + m)) with m the
    measured depth mean. This is an M/M/1-type geometric tail; the independent review (M-7) found that it ignores the measured arrival
    dispersion and batch consumption. Workstream A validates or refuses it: the record carries D, the depth variance against the
    geometric variance m (1 + m), the poll batch (1 record), the in-flight records at the pause (c + poll batch) and c.

Windows and slack (LEAD ruling D-CONST-1: no V1 tolerance copied without justification; F's queue admission uses the same formulas)
  pause settle   = the largest measured scrape gap, at least the I1 export step_s (the first position sample that can follow the pause)
  effect offset  = pause settle + one scrape interval (X = [applied + offset, removed])
  baseline B     = the planned baseline (profile durations.baseline_s, at least the harness MinBaselineBeforeOnset 120 s); the contract
                   freezes it as timing.min_baseline_seconds, and F recomputes b_plan on the compiled window if the compiler lengthens it
  pause slack    = consumer_concurrency + poll_batch records (the records already handed to the workers / buffered by the poll), plus
                   the Poisson (1 - alpha) upper bound on the records in service at the pause (Little: mean lambda_hi x h_hi); the
                   V1 5 % log-end fraction is removed.

Checks (I2 rev 1.2 measures[]; alpha / power from the policy; the acceptance compiler re-derives them at contract time)
  E1 effect  slot_queue_depth_growth = max depth over X - max depth over B >= c_E (K6 window X = [applied + offset, removed]).
             H0: no pause (healthy stationary depth). H1: the consumer is paused, depth grows at g = lambda - mu_f = lambda.
             Direction: increase (a backlog the paused consumer owes). Type I: P(growth >= c_E | H0) <= P(max_X depth >= c_E) <=
             W_X rho_eff^c_E <= alpha (union bound over the W_X samples of X: valid under any autocorrelation, given the geometric
             tail); c_E = max(1 message (resolution), ceil(ln(alpha / W_X) / ln rho_eff)). The effect family is an intersection-union
             over the K effect measures (each at alpha, no multiplicity penalty for Type I); E1 is planned at power 1 - (1 - power) / K
             so the joint power is >= power (union bound on the misses), the science-policy per-criterion rule.
             Minimum effect of interest: growth at attenuation x lambda_lo (policy minimum_effect, relative to the nominal mechanism
             effect lambda T). Power at it: g_mde T - z sqrt(D lambda_lo T) >= c_E + b_plan, T = T_f - pause settle - largest observed
             scrape gap, b_plan = max(measured baseline max, the (1 - alpha) quantile of the max over the W_B samples of B).
             Sample sufficiency: X holds >= 2 samples after the largest observed gap.
  E2-E5      slot_queue_growth_rate (slope >= the MDE rate), kafka_offset_lag_growth (broker-side growth >= c_E), kafka_position_advance
             (decrease: the paused position advances by at most the pause slack) and queue_arrival_count (production continues:
             arrivals over X reach c_E + b_plan): their parameters are stated; A's compiler sets their thresholds and power.
  R1-R3      recovery: depth back in the drain band L = max(QueueDepthFloor 5, QueueDepthFactor 2 x baseline max) (drainprobe
             DefaultPolicy: the runtime's own RECOVERED gate); the position catches up the removal-instant log end (K7); the lag is
             back in the band. Drain time: backlog B = lambda_hi T_f + z sqrt(D lambda_hi T_f) + b_plan; (mu_h - lambda_hi) t - z
             sqrt((lambda_hi + mu_h) t) >= B - L; the K7 catch-up B / mu_h likewise; plus the drainprobe lookback, the profile's
             consecutive-scrape rule and the largest gap. Recovery checks belong to the REJECTION family (Holm across every rejection
             check, m fixed by the acceptance compiler): the healthy false-fail bound W_look rho_eff^L is reported, not allocated here.
  INFEASIBLE (refused before the run): no eligible target (TOPOLOGY); no production or a concurrency the runtime refuses (MECHANISM);
             missing / damaged / foreign / inconsistent measurement or an unknown concurrency (TELEMETRY); healthy utilisation >= 1 or
             a backlog that cannot drain within the profile recovery bound (CAPACITY); a backlog not observable with power within the
             class-S E2 window (STATISTICAL_POWER); no / an invalid policy or a missing entry (POLICY); baseline + fault + recovery longer than the
             class-S window (SAFETY_CEILING). A hold never refuses (it is enforced at authorization).
  INCONCLUSIVE (after the run): fewer than 2 depth samples in X, broker offsets missing (K1 MISSING), or any K0-K7 MISSING / ERROR:
             never admitted, never rejected.
Provenance: every parameter is {value, provenance, source, at}; MEASURED ones carry the segment evidence_id and the segment end as
`at`; DECLARED and derived (ESTIMATE) ones are dated at the measurement seal (stage.sealed_at), the latest input they depend on. No
parameter that feeds the MDE, a window or a tolerance is V1_REFERENCE or derived from any PASS / FAIL statistic.
V1 references (comparative only, never floors / fallbacks): Q01 v3 effect 14 messages, queue_drain.drain_seconds 20.
"""
import math
import os
import re
import statistics

from .base import (ADOPTION_GO, APPROVED, BINDINGS, MODE_TRUE_REVIEW, OBSERVE_ONLY_REASON, QUEUE_EFFECT_SHA, QUEUE_EFFECT_TOOL,  # noqa: F401
                   FamilyAdapter, _lr)


class F07Adapter(FamilyAdapter):
    code, family, actuator, binding = 'F07', 'KAFKA_CONSUMER_SLOWDOWN', 'F-KAFKA-CONSUMER-SLOWDOWN', 'C13'
    template = _lr('lr-d4-p24', 'episodes', 'P000002')
    template_sums_sha256 = '89443f56c63359367ab1c09d1c35bc7fe010d239d0aeb35e0e5e921124fa7882'
    authority = os.path.join(APPROVED, 'factory', 'FACTORY-PV1-PROD-S03-C13', 'authority', 'lr-d4-p24.KAFKA_CONSUMER_SLOWDOWN.LOW.json')
    authority_sha256 = 'bcda532642e150d35d9fb8f80e510d5dd77643be6f148cd18defa5f4a2d4485f'
    driver_key, target_kind, seed_grant, needs_topic = 'driver_kafka', 'kafka', 'v2-fo-f07-1', True
    provider_opt_in = {'actuator': 'F-KAFKA-CONSUMER-SLOWDOWN', 'qualify_operator': 'p-operator'}
    remediation = {'action': 'restart_workload', 'execute': False, 'reason': OBSERVE_ONLY_REASON}  # catalogue v2: observe-only
    catalogue, restart_workload = 'v2', True
    queue_admission = {'rules': 'K0-K7'}
    holds = ({'id': 'F07-C1-CATALOGUE-V2-ADOPTION', 'kind': 'review', 'record': ADOPTION_GO,
              'ref': 'B-1 delta review C-1 (%s %s): no F07/F08 live run until catalogue v2 is adopted into the contract by the '
                     'operator-approved V2-SC-1 r4 A3 GO' % (os.path.basename(MODE_TRUE_REVIEW[0]), MODE_TRUE_REVIEW[1][:8])},)

    def derivation(self, world_profile, measurement=None, overrides=None, *, policy=None):
        """The full F07 derivation for one world (per Kafka queue slot: eligibility, measured inputs, the window / drain solution)."""
        return derive(world_profile, measurement, policy=policy)

    def requirements(self, world_profile, measurement=None, overrides=None, *, policy=None):
        """I2: the fault-requirements record (REQUIREMENTS or a quantified REFUSED), built through the base i2 helpers."""
        return requirements_record(self, world_profile, derive(world_profile, measurement, policy=policy), measurement, policy)


# ---------------------------------------------------------------- declared constants (each with its source; none is statistical)
# D-CONST-1: the V1 tool constants (settle 5 s, offset 15 s, baseline 120 s, slack 2 records + 5 %) are derived per world (_windows,
# _pause_slack); they appear only as labelled v1_reference comparisons.
V1_TOOL = {'pause_settle_s': 5.0, 'effect_offset_s': 15.0, 'baseline_s': 120.0, 'pause_slack_records': 2, 'pause_slack_fraction': 0.05}
K_TOOL = '%s sha256 %s' % (QUEUE_EFFECT_TOOL, QUEUE_EFFECT_SHA[:12])
KAFKA = 'queue.kafka'
ARENA_GENERATOR = 'arena-worldgen'
# Runtime facts of the arena Kafka consumer (the mechanism properties A needs for the queue null model, review M-7).
KAFKA_CONCURRENCY_SRC = ('arena/internal/queue/kafka.go:743 KafkaConsumerRunner.Run refuses cfg.Concurrency != 1 ("Kafka consumer '
                         'concurrency must be exactly 1 during Day4B qualification"); worldgen/kafka_capacity.go:64 every generated '
                         'ConsumerConfig uses Concurrency == 1')
POLL_BATCH_RECORDS = 1      # arena/internal/queue/kafka.go:410-412 KafkaConsumeSession.Poll: PollRecords(ctx, 1)
# The runtime lines F07 cites (repo-relative path, 1-based line, stripped text): the tests read them from the Go source (MINOR-6).
KAFKA_CITES = (('arena/internal/queue/kafka.go', 743, 'if cfg.Concurrency != 1 {'),
               ('arena/internal/queue/kafka.go', 410, 'fetches := s.client.PollRecords('),
               ('arena/internal/queue/kafka.go', 412, '1,'),
               ('arena/internal/worldgen/kafka_capacity.go', 64, '// and every generated ConsumerConfig uses Concurrency == 1.'),
               ('arena/internal/fault/live/resolver.go', 390,
                'func (r *Resolver) soleReadyPod(ctx context.Context, ref provider.Ref, t Target) (kubectl.Pod, error) {'),
               ('arena/internal/queue/kafka_fetch_pause.go', 51, 'const KafkaFetchWholeTopic int32 = -1'))
POLL_BATCH_SRC = 'arena/internal/queue/kafka.go:410 KafkaConsumeSession.Poll: PollRecords(ctx, 1), one record per handler call (no batch consumption)'
DRAIN = {'floor': 5.0, 'factor': 2.0, 'lookback_s': 30.0}  # arena/internal/drainprobe DefaultPolicy (QueueDepthFloor / Factor, Lookback)
from .base import executor_floors as _executor_floors   # noqa: E402  (base: read from B's Go source, never a remembered number)
_FLOORS = _executor_floors()
CLASS_S = {k: _FLOORS[k] for k in ('max_window_s', 'min_baseline_s', 'min_onset_after_baseline_s')}
CLASS_S_SRC = '%s (%s)' % ('; '.join(_FLOORS['source'][k] for k in ('max_window_s', 'min_onset_after_baseline_s', 'min_baseline_s')),
                           _FLOORS['provenance'])
V1_REFERENCE = {'effect_messages': 14, 'drain_seconds': 20, 'source': 'C13 Q01-V3-TOLERANCES.json b0a354d3 (comparative only)'}
MAX_ITER = 200
POLICY_METRIC = 'slot_queue_depth_growth'
POLICY_ENTRY = 'minimum_effect.F07.%s' % POLICY_METRIC
POLICY_BASELINE_QUANTITY = 'mechanism.nominal_effect.%s' % POLICY_METRIC
EFFECT_MEASURES = ('F07-E1-DEPTH-GROWTH', 'F07-E2-GROWTH-RATE', 'F07-E3-LAG-GROWTH', 'F07-E4-PAUSE-HELD', 'F07-E5-PRODUCTION')
K_EFFECT = len(EFFECT_MEASURES)

_ND = statistics.NormalDist()


# ---------------------------------------------------------------- small numeric helpers (stdlib only)

def z(p):
    return _ND.inv_cdf(p)


def poisson_ci(n, t, D, conf):
    """Two-sided score interval of a Poisson rate n / t, widened by the index of dispersion D: (sqrt(n/D + z^2/4) -+ z/2)^2 D / t."""
    zz = z(0.5 + conf / 2)
    m = n / D
    lo = max(0.0, math.sqrt(m + zz * zz / 4) - zz / 2) ** 2 * D / t
    hi = (math.sqrt(m + zz * zz / 4) + zz / 2) ** 2 * D / t
    return lo, hi


def tail_k(alpha, w, rho):
    """Smallest k >= 1 with w rho^k <= alpha (union bound over w samples of a geometric marginal tail)."""
    if rho <= 0:
        return 1
    return max(1, math.ceil(math.log(alpha / w) / math.log(rho) - 1e-12))


def grow_time(g, lam, D, need, power):
    """Smallest T with g T - z_power sqrt(D lam T) >= need (derive.queue_effect_time with need = c + b_q)."""
    if not g > 0:
        return math.inf
    k = z(power) * math.sqrt(max(D, 0.0) * lam)
    s = (k + math.sqrt(k * k + 4 * g * need)) / (2 * g)
    return s * s


def poisson_upper(mean, conf):
    """Smallest k with P(Poisson(mean) <= k) >= conf."""
    if mean <= 0:
        return 0
    k, term = 0, math.exp(-mean)
    cdf = term
    while cdf < conf:
        k += 1
        term *= mean / k
        cdf += term
    return k


def drain_time(x, mu, lam, zq):
    """Smallest t with (mu - lam) t - zq sqrt((lam + mu) t) >= x: the backlog x cleared, with the noise of both streams."""
    if x <= 0:
        return 0.0
    net = mu - lam
    if not net > 0:
        return math.inf
    k = zq * math.sqrt(lam + mu)
    s = (k + math.sqrt(k * k + 4 * net * x)) / (2 * net)
    return s * s


def ceil_to(x, step):
    return math.ceil(x / step - 1e-9) * step if math.isfinite(x) else x


def _r(x, nd=6):
    return round(x, nd) if isinstance(x, float) and math.isfinite(x) else x


def _num(v, prov, src, **kw):
    """A provenance-labelled parameter (iface _v.PNum): value, provenance, source (+ unit, n, ci, evidence_id, at)."""
    r = {'value': v if isinstance(v, int) and not isinstance(v, bool) else _r(float(v)), 'provenance': prov, 'source': src}
    for k, x in kw.items():
        if x is None:
            continue
        if k in ('unit', 'evidence_id', 'evidence_key', 'at'):
            r[k] = x
        elif isinstance(x, (list, tuple)):
            r[k] = [_r(float(e)) for e in x]
        else:
            r[k] = _r(float(x))
    return r


def _refuse(cls, reason, **numbers):
    return {'status': 'REFUSED', 'class': cls, 'reason': reason,
            'numbers': {k: (_r(float(v)) if isinstance(v, (int, float)) and not isinstance(v, bool) else v) for k, v in sorted(numbers.items())}}


def _epoch(ts):
    from ..iface import _v
    return _v.ts_epoch(ts)


# ---------------------------------------------------------------- the I3 policy

CI_NOTE = re.compile(r'^design ci_level = ([0-9.]+):')


def resolve_policy(policy):
    """(design constants, None) from a valid I3 science-policy.v1, or (None, a quantified POLICY refusal). No default exists.

    The record is checked by the LEAD's I3 validator (iface.derivation.validate_policy), not by A's evolving pins: alpha, power and
    the minimum effect are I3 fields, and ci_level (no I3 field) is read from the record's frozen design note 'design ci_level = x:'."""
    if policy is None:
        return None, _refuse('POLICY', 'no I3 science-policy.v1 was given: the F07 design needs family_wise.alpha (the E1 Type I level '
                             'and the baseline-plan quantile), power, %s (the minimum effect of interest) and the frozen design note '
                             'ci_level; F07 has no default and uses no V1 value' % POLICY_ENTRY,
                             policy_given=0, policy_entries_missing=4)
    from ..iface import derivation as i3
    why = i3.validate_policy(policy)
    if why:
        return None, _refuse('POLICY', 'the science policy is not a valid I3 science-policy.v1 (iface.derivation.validate_policy): '
                             + '; '.join(why[:4]), policy_given=1, policy_problems=len(why))
    me = (policy['minimum_effect'].get('F07') or {}).get(POLICY_METRIC)
    if me is None:
        return None, _refuse('POLICY', 'the science policy %s has no entry %s: the F07 minimum effect of interest is undefined'
                             % (policy['policy_id'], POLICY_ENTRY), policy_given=1, policy_entries_missing=1)
    if me['form'] != 'relative_to_baseline' or me.get('baseline_quantity') != POLICY_BASELINE_QUANTITY or me['direction'] != 'increase':
        return None, _refuse('POLICY', '%s is %s / %s / %s: F07 designs only on an increase relative_to_baseline of %s'
                             % (POLICY_ENTRY, me['form'], me.get('baseline_quantity'), me['direction'], POLICY_BASELINE_QUANTITY),
                             policy_given=1, policy_entries_unsupported=1, minimum_effect_value=me['value'])
    ci = [float(m.group(1)) for m in (CI_NOTE.match(n) for n in policy.get('notes') or []) if m]
    if len(ci) != 1 or not 0 < ci[0] < 1:
        return None, _refuse('POLICY', 'the science policy %s states %d frozen design notes "design ci_level = x:" (exactly one in (0, 1) '
                             'needed): the confidence level of the pessimistic measured inputs is undefined' % (policy['policy_id'], len(ci)),
                             policy_given=1, policy_entries_missing=1, ci_level_notes=len(ci))
    a = float(policy['family_wise']['alpha'])
    pol = {'alpha': a, 'power': float(policy['power']), 'attenuation': float(me['value']), 'ci': ci[0],
           'policy_id': policy['policy_id'], 'status': policy['status'], 'sha256': policy['content_sha256']}
    pol['power_e1'] = 1 - (1 - pol['power']) / K_EFFECT
    pol['src'] = ('science policy %s (%s, sha256 %s): family_wise.alpha %g, power %g, %s = %g x nominal, design ci_level %g'
                  % (pol['policy_id'], pol['status'], pol['sha256'][:12], a, pol['power'], POLICY_ENTRY, pol['attenuation'], pol['ci']))
    return pol, None


# ---------------------------------------------------------------- the I1 view

def _measurement_problems(wp, m):
    """[] when the measurement is a valid I1 world-measurement.v1 of this very profile; otherwise the reasons (never derived from)."""
    from ..iface import world as iw
    if m is None:
        return ['no I1 world-measurement was given: the queue rates, depth and handler time are measured inputs']
    why = ['measurement: %s' % x for x in iw.validate_measurement(m)]
    if not why and (m['world_profile'].get('schema'), m['world_profile'].get('sha256')) != (wp.get('schema'), wp.get('content_sha256')):
        why.append('the measurement references world profile %s, not this profile %s' % (m['world_profile'].get('sha256'), wp.get('content_sha256')))
    return why


def _reachable(wp):
    """Services on a front-door request path: reachable from the front_door service over sync_http edges."""
    seen = {s['name'] for s in wp['services'] if s['role'] == 'front_door'}
    adj = {}
    for e in wp['dependency_graph']['edges']:
        if e['kind'] == 'sync_http':
            adj.setdefault(e['from'], []).append(e['to'])
    todo = sorted(seen)
    while todo:
        for n in sorted(adj.get(todo.pop(), [])):
            if n not in seen:
                seen.add(n)
                todo.append(n)
    return seen


def _queue_slots(wp):
    """{(technology, slot): {'producers': [service], 'consumers': [service]}} over the services' queue slots."""
    out = {}
    for s in wp['services']:
        for q in s['queue_slots']:
            out.setdefault((q['technology'], q['slot']), {'producers': [], 'consumers': []})[q['role'] + 's'].append(s['name'])
    return out


def _slot_entry(wp, consumer, slot):
    """The consumer's I1 queue_slots entry of one slot."""
    for s in wp['services']:
        if s['name'] == consumer:
            for q in s['queue_slots']:
                if q['slot'] == slot and q['role'] == 'consumer':
                    return q
    return {}


def _eligibility(wp):
    """[(slot, consumer | None, None | exclusion reason, technology)] per queue slot (and consumer), Kafka first, in slot order."""
    svcs = {s['name']: s for s in wp['services']}
    path = _reachable(wp)
    out = []
    slots = _queue_slots(wp)
    for (tech, slot), x in sorted(slots.items(), key=lambda kv: (kv[0][0] != KAFKA, kv[0][1], kv[0][0])):
        if tech != KAFKA:
            for c in sorted(x['consumers']):
                out.append((slot, c, '%s consumer slot %s: the F07 actuator is a franz-go fetch pause on a Kafka consumer (fault/live/kafka.go '
                                     'kafka.fetch_pause); a %s consumer slowdown is F08 (F-RABBIT-CONSUMER-SLOWDOWN)' % (tech, slot, tech), tech))
            continue
        if not x['consumers']:
            out.append((slot, None, 'Kafka slot %s has no consumer service' % slot, tech))
            continue
        prods = sorted(x['producers'])
        for c in sorted(x['consumers']):
            s = svcs[c]
            if s['kind'] != 'deployment':
                why = ('consumer %s is a %s: the actuator resolves the sole ready pod of a Deployment (fault/live/resolver.go soleReadyPod)'
                       % (c, s['kind']))
            elif s['replicas'] != 1:
                why = ('consumer %s has %d replicas: the actuator pauses exactly one resolved pod and refuses a workload without exactly one '
                       'ready pod (soleReadyPod); with one partition per topic only one group member owns the topic' % (c, s['replicas']))
            elif s['role'] == 'front_door':
                why = 'consumer %s is the front door' % c
            elif not prods:
                why = 'Kafka slot %s has no producer service' % slot
            elif not any(p in path for p in prods):
                why = 'no producer of topic %s (%s) is on a front-door request path (no sync_http path from the front door)' % (slot, ', '.join(prods))
            else:
                why = None
            out.append((slot, c, why, tech))
    return out


def _queue_segment(m, slot, consumer=None):
    """The queue series of one slot as a segment view: I1 rev 1.2 segment.slots{"<consumer>/<slot>"} of the healthy segment (the
    consumer's series; never an evidence_id suffix)."""
    h = m['segments'][0] if m.get('segments') else {}
    keys = sorted(k for k, v in (h.get('slots') or {}).items() if v.get('kind') == 'queue' and k.endswith('/' + slot))
    if consumer is not None and '%s/%s' % (consumer, slot) in keys:
        keys = ['%s/%s' % (consumer, slot)]
    if len(keys) != 1:
        return None
    ss = h['slots'][keys[0]]
    if not all(k in ss for k in ('depth', 'consumed', 'handler_s')):
        return None
    x = {k: v for k, v in h.items() if k not in ('slots', 'services', 'queue')}
    x.update(evidence_id=h['evidence_id'], evidence_key='slots["%s"]' % keys[0],   # iface 1.11: the segment id exactly; the slot is the key
             segment_ids=tuple(s_['evidence_id'] for s_ in m['segments']),
             queue={k: ss[k] for k in ('depth', 'consumed', 'handler_s', 'arrival_counts', 'handler_mean_s') if k in ss})
    return x


def _seal(m):
    """The measurement seal (stage.sealed_at): the latest instant every input of the derivation is established by."""
    return m['stage']['sealed_at']


def _i1_provenance(pv_, seg_ids):
    """(provenance, evidence_id, note) of an I1 {value, provenance} number: MEASURED stands only with an evidence_id that is a segment of
    this measurement (A's check_inputs, review MAJOR-2); otherwise it is carried as DECLARED, saying why."""
    prov = pv_['provenance']
    if prov != 'MEASURED':
        return prov, None, ''
    eid = pv_.get('evidence_id')
    if eid in seg_ids:
        return 'MEASURED', eid, ''
    return 'DECLARED', None, ' (I1 provenance MEASURED, but its evidence %r is not a segment of this measurement: carried as DECLARED)' % eid


def _concurrency(wp, consumer, slot, seal, seg_ids=()):
    """(the consumer_concurrency parameter, None) from I1 or, for an arena-worldgen world, from the runtime source; or (None, refusal)."""
    q = _slot_entry(wp, consumer, slot)
    cc = q.get('consumer_concurrency')
    where = 'I1 services[%s].queue_slots[%s].consumer_concurrency' % (consumer, slot)
    if cc is not None:
        v, prov = int(cc['value']), cc['provenance']
        if prov == 'V1_REFERENCE':
            return None, _refuse('MECHANISM', 'slot %s: %s has provenance V1_REFERENCE: the concurrency sets the healthy service rate, the '
                                 'drain time and the window, so it may not be a V1 reference (review M-4)' % (slot, where),
                                 consumer_concurrency=v)
        if v != 1:
            return None, _refuse('MECHANISM', 'slot %s: %s = %d, but the arena Kafka runtime runs exactly 1 (%s): the declared concurrency '
                                 'contradicts the runtime the actuator pauses' % (slot, where, v, KAFKA_CONCURRENCY_SRC), consumer_concurrency=v)
        at = cc.get('at') or seal
        if _epoch(at) > _epoch(seal):
            return None, _refuse('TELEMETRY', 'slot %s: %s is dated %s, after the measurement seal %s (not prospective)' % (slot, where, at, seal),
                                 consumer_concurrency=v, after_seal_s=_epoch(at) - _epoch(seal))
        prov, eid, note = _i1_provenance(cc, seg_ids)
        return _num(v, prov, '%s: %s%s' % (where, cc.get('source') or 'no source given', note), at=at, evidence_id=eid), None
    gen = (wp['world'].get('generator') or {}).get('kind')
    if wp['world'].get('source') == 'worldgen' and gen == ARENA_GENERATOR:
        return _num(1, 'DECLARED', 'I1 carries no consumer_concurrency; the world is arena-worldgen and the arena runtime fixes it: %s; %s'
                    % (KAFKA_CONCURRENCY_SRC, POLL_BATCH_SRC), at=seal), None
    return None, _refuse('TELEMETRY', 'slot %s: %s is absent and the world (source %s, generator %s) is not an arena-worldgen world, so the '
                         'runtime prefetch / concurrency is unknown: the healthy service rate c / h cannot be derived'
                         % (slot, where, wp['world'].get('source'), gen), consumer_concurrency_given=0)


# ---------------------------------------------------------------- the per-target derivation: measured (policy-free), then designed

def _measured(slot, consumer, wp, seg, seal):
    """The policy-free measured inputs of one topology-eligible Kafka target: {'status': 'MEASURED', ...} or a refusal."""
    tel = wp.get('telemetry') or {}
    if 'metrics' not in list(tel.get('required') or []) + list(tel.get('optional') or []):
        return _refuse('TELEMETRY', 'the world profile exports no metrics signal: queue_depth and the broker offsets (K1, K5, K6) cannot be '
                       'observed', signals=','.join(tel.get('required') or []) or 'none')
    if seg is None:
        return _refuse('TELEMETRY', 'the measurement has no queue series for slot %s (I1 segment.slots[<consumer>/%s])' % (slot, slot),
                       queue_segments=0)
    q, dt = seg['queue'], float(seg['step_s'])
    depth, cons, hand = [float(x) for x in q['depth']], [float(x) for x in q['consumed']], [float(x) for x in q['handler_s']]
    n = len(depth)
    if n < 3 or len(cons) != n or len(hand) != n:
        return _refuse('TELEMETRY', 'slot %s queue segment has %d depth / %d consumed / %d handler_s windows (>= 3 of one length needed)'
                       % (slot, n, len(cons), len(hand)), depth_windows=n, consumed_windows=len(cons), handler_windows=len(hand))
    gap = max([float(x) for x in seg['scrape']['gaps_s']] + [dt])
    T_s = (n - 1) * dt
    span = _epoch(seg['end']) - _epoch(seg['start'])
    if abs(span - n * dt) > dt:
        return _refuse('TELEMETRY', 'slot %s segment span %g s is not its %d windows x %g s' % (slot, span, n, dt), span_s=span, windows=n, step_s=dt)
    # -- arrivals by conservation (windows 1..n-1), the arrival rate lambda and its dispersion (MEASURED)
    arr = [cons[i] + depth[i] - depth[i - 1] for i in range(1, n)]
    if min(arr) < -1.0:
        return _refuse('TELEMETRY', 'slot %s: depth and consumed do not conserve (a window with %g arrivals): inconsistent measurement'
                       % (slot, min(arr)), min_window_arrivals=min(arr))
    arr = [max(0.0, x) for x in arr]
    n_a = sum(arr)
    if n_a <= 0:
        return _refuse('MECHANISM', 'slot %s had no production in the healthy segment (%g arrivals in %g s): a paused consumer owes no backlog '
                       '(K4 PRODUCTION cannot hold)' % (slot, n_a, T_s), arrived=n_a, segment_s=T_s)
    # long-run index of dispersion (MINOR-7; the F08 formula, D-CONST-1 same-formula rule): per series (var / mean) x tau, tau the
    # integrated autocorrelation time (derive.autocorr_tau, initial positive sequence), over the arrivals and the consumed counts,
    # floored at 1
    from .. import derive as _dv
    lr = [x * t for x, t in ((_dv.dispersion(arr), _dv.autocorr_tau(arr)[0]), (_dv.dispersion(cons), _dv.autocorr_tau(cons)[0]))
          if math.isfinite(x)]
    D_w = max([1.0] + [x for x in (_dv.dispersion(arr), _dv.dispersion(cons)) if math.isfinite(x)])
    D = max([1.0] + lr)
    tau = D / D_w if D_w > 0 else 1.0
    lam = n_a / T_s
    # -- the per-message handler time: handler_s[i] is the window SUM (lead ruling), its mean handler_s[i] / consumed[i]
    hw = [h / c for h, c in zip(hand, cons) if c > 0 and h > 0]
    if not hw:
        return _refuse('TELEMETRY', 'slot %s: no measured handler time (handler_s) in any window with consumption' % slot, handler_windows=0)
    w_hi, h_lo = max(hw), min(hw)
    hm = q.get('handler_mean_s')
    if hm is not None and not (h_lo * (1 - 1e-6) - 1e-6 <= float(hm) <= w_hi * (1 + 1e-6) + 1e-6):
        return _refuse('TELEMETRY', 'slot %s: handler_mean_s %g s lies outside the per-window means handler_s[i] / consumed[i] in [%g, %g] s, '
                       'which no mean of those windows can (handler_s is the window SUM): inconsistent measurement'
                       % (slot, float(hm), h_lo, w_hi), handler_mean_s=float(hm), window_mean_lo_s=h_lo, window_mean_hi_s=w_hi)
    # the per-message handler time: ratio estimator over the windows with consumption, standard error from the window residuals.
    # (The largest per-window mean is NOT used: with a random service time it is an extreme order statistic, biased far above the
    # mean - 0.89 s against a 0.51 s mean on the r3 queue fixtures.)
    wins = [(h, c) for h, c in zip(hand, cons) if c > 0 and h > 0]
    if len(wins) < 2:
        return _refuse('TELEMETRY', 'slot %s: %d window(s) with consumption and handler time: the handler-time standard error needs >= 2'
                       % (slot, len(wins)), handler_windows=len(wins))
    N_h = sum(c for _, c in wins)
    h_bar = sum(h for h, _ in wins) / N_h
    k_w = len(wins)
    h_se = math.sqrt(sum((h - h_bar * c) ** 2 for h, c in wins) / (k_w - 1) * k_w) / N_h
    seg_ids = tuple(seg.get('segment_ids') or (seg['evidence_id'],))
    cc, why = _concurrency(wp, consumer, slot, seal, seg_ids)
    if why:
        return why
    conc = cc['value']
    rps = _slot_entry(wp, consumer, slot).get('consumer_rps')
    rps_v = None
    if rps is not None and rps['provenance'] != 'V1_REFERENCE':
        if not rps['value'] > 0:
            return _refuse('CAPACITY', 'slot %s: I1 consumer_rps is %g: the healthy consumer cannot drain a backlog' % (slot, rps['value']),
                           consumer_rps=rps['value'], lam=lam)
        rps_v = (float(rps['value']), 'I1 consumer_rps (%s: %s)' % (rps['provenance'], rps.get('source') or 'no source given'))
    mu_pt, mu_bind = _service_rate(conc, h_bar, rps_v)
    dmax, dmean = max(depth), statistics.mean(depth)
    dvar = statistics.variance(depth)
    geo_var = dmean * (1 + dmean)
    ev, ekey = seg['evidence_id'], seg['evidence_key']
    M = dict(evidence_id=ev, evidence_key=ekey, at=seg['end'])   # iface 1.11: the exact segment id + the slot selector
    P = {
        'consumer_concurrency': cc,
        'poll_batch_records': _num(POLL_BATCH_RECORDS, 'DECLARED', POLL_BATCH_SRC, at=seal, unit='messages'),
        'pause_inflight_records': _num(conc + POLL_BATCH_RECORDS, 'DECLARED', 'derived (D-CONST-1): consumer_concurrency %d + poll_batch %d '
                                       '= the records already handed to the workers or returned by the poll when the pause applies (%s); '
                                       'franz-go fetch-buffer behaviour under the pause is UNVERIFIED against a real broker '
                                       '(queue/kafka_fetch_pause.go)' % (conc, POLL_BATCH_RECORDS, POLL_BATCH_SRC), at=seal, unit='messages'),
        'arrival_rate': _num(lam, 'MEASURED', 'conservation over the slot segment: sum(consumed_i + depth_i - depth_(i-1)) / %g s' % T_s,
                             unit='per_s', n=n_a, **M),
        'arrival_dispersion': _num(D, 'MEASURED', 'long-run index of dispersion max(1, (var / mean) x tau) over the %d per-window arrival '
                                   'and consumed counts of %s (derive.dispersion x derive.autocorr_tau; window-level %g, tau factor %g)'
                                   % (len(arr), ekey, D_w, tau), n=len(arr), **M),
        'handler_mean_s': _num(h_bar, 'MEASURED', 'ratio estimator sum(handler_s) / sum(consumed) over %d windows (handler_s = window SUM, '
                               'lead ruling); per-window means %g..%g s' % (k_w, h_lo, w_hi), unit='s', n=N_h, **M),
        'handler_mean_se_s': _num(h_se, 'MEASURED', 'standard error of the ratio estimator from the window residuals handler_s[i] - h '
                                  'consumed[i] (%d windows)' % k_w, unit='s', n=k_w, **M),
        'consumer_rate_healthy': _num(mu_pt, 'MEASURED', 'POINT estimate min(consumer_concurrency %d / handler_mean_s %g s, I1 consumer_rps '
                                      'when given); binding: %s (the design uses the upper ci end of the handler time)' % (conc, h_bar, mu_bind),
                                      unit='per_s', n=N_h, **M),
        'baseline_depth_max': _num(dmax, 'MEASURED', 'slot segment depth max over %d windows' % n, unit='messages', n=n, **M),
        'baseline_depth_mean': _num(dmean, 'MEASURED', 'slot segment depth mean over %d windows' % n, unit='messages', n=n, **M),
        'depth_dispersion_vs_geometric': _num(dvar / geo_var if geo_var > 0 else 0.0, 'ESTIMATE', 'derived: measured depth variance %g / the '
                                              'geometric-tail variance m (1 + m) = %g (m the measured mean): > 1 means the geometric null '
                                              'understates the healthy depth spread (review M-7; workstream A validates)' % (dvar, geo_var),
                                              at=seal),
    }
    if rps is not None and rps['provenance'] != 'V1_REFERENCE':  # a V1_REFERENCE consumer_rps is not used (review M-4)
        prov, eid, note = _i1_provenance(rps, seg_ids)
        P['consumer_rps'] = _num(float(rps['value']), prov, 'I1 services[%s].queue_slots[%s].consumer_rps: %s%s' % (
            consumer, slot, rps.get('source') or 'no source given', note), unit='per_s', at=rps.get('at') or seal, evidence_id=eid)
    return {'status': 'MEASURED', 'queue': slot, 'consumer': consumer, 'seal': seal, 'evidence_id': ev, 'evidence_key': ekey,
            'dispersion': {'long_run': D, 'window': D_w, 'tau_factor': tau},
            'v': dict(n=n, dt=dt, gap=gap, T_s=T_s, n_a=n_a, n_c=sum(cons[1:]), D=D, lam=lam, h_bar=h_bar, h_se=h_se, h_lo=h_lo, w_hi=w_hi,
                      N_h=N_h, conc=conc, rps=rps_v, dmax=dmax, dmean=dmean, dvar=dvar, arrival_counts=sum(float(x) for x in q.get('arrival_counts') or [])),
            'params': P}


def _service_rate(conc, h, rps):
    """(mu, what binds): concurrency / handler time, capped by the I1 consumer_rps (value, label) when smaller."""
    mu = conc / h
    if rps is not None and rps[0] < mu:
        return rps[0], rps[1]
    return mu, 'c / handler time'


def _design(mt, prof, pol):
    """Design one measured target under the policy: {'status': 'FEASIBLE', 'params', ...} or a quantified refusal."""
    v, slot, seal = mt['v'], mt['queue'], mt['seal']
    a, pw_e, att, conf = pol['alpha'], pol['power_e1'], pol['attenuation'], pol['ci']
    dt, gap, T_s, n_a, D, lam, dmax, dmean = (v[k] for k in ('dt', 'gap', 'T_s', 'n_a', 'D', 'lam', 'dmax', 'dmean'))
    h_hi = v['h_bar'] + z(conf) * v['h_se']               # pessimistic: the upper ci end of the per-message handler time
    h_lo_ci = max(0.0, v['h_bar'] - z(conf) * v['h_se'])
    mu_h, mu_bind = _service_rate(v['conc'], h_hi, v['rps'])
    lam_lo, lam_hi = poisson_ci(n_a, T_s, D, conf)
    n_c = v['n_c']
    cons_lo = poisson_ci(n_c, T_s, D, conf)[0] if n_c > 0 else 0.0
    if mu_h < cons_lo:
        return _refuse('TELEMETRY', 'slot %s: the consumer rate %g/s (concurrency %d / handler %g s) is below the measured consumed rate '
                       '(CI low %g/s): inconsistent measurement' % (slot, mu_h, v['conc'], h_hi, cons_lo), mu_h=mu_h, consumed_rate_lo=cons_lo)
    if mu_h <= lam_hi:
        return _refuse('CAPACITY', 'slot %s: healthy utilisation lambda_hi / mu_h = %.3f >= 1: the healthy consumer cannot drain a backlog'
                       % (slot, lam_hi / mu_h), lam=lam, lam_hi=lam_hi, mu_h=mu_h, utilisation_hi=lam_hi / mu_h)
    rho_model = lam_hi / mu_h
    rho_mean = dmean / (1.0 + dmean) if dmean > 0 else 0.0
    rho = max(rho_model, rho_mean)
    if rho >= 1:
        return _refuse('CAPACITY', 'slot %s healthy depth tail rho_eff %.4f >= 1' % (slot, rho), rho_eff=rho)
    # -- the recovery bound (profile) and the class-S E2 window
    dur = prof.get('durations') or {}
    R = dur.get('recovery_timeout_s')
    if not (isinstance(R, (int, float)) and R > 0):
        return _refuse('TELEMETRY', 'the world profile declares no recovery bound (durations.recovery_timeout_s)', recovery_timeout_s=-1)
    R = float(R)
    base_s = max(float(dur.get('baseline_s') or 0.0), CLASS_S['min_baseline_s'])
    lead_s = base_s + CLASS_S['min_onset_after_baseline_s']
    room = CLASS_S['max_window_s'] - lead_s
    mc = re.search(r'for (\d+) consecutive', str((prof.get('recovery') or {}).get('recovered_when', '')))
    consec = int(mc.group(1)) if mc else 1
    zq = z(conf)  # one-sided upper end of the backlog / drain at the policy ci_level (pessimism)
    settle = gap                                     # D-CONST-1 #1: the largest measured scrape gap (>= the export step)
    offset = settle + dt                             # D-CONST-1 #2: settle + one scrape interval
    W_B = math.ceil(base_s / dt - 1e-9) + 1          # D-CONST-1 #3: the planned baseline window
    b_plan = max(dmax, float(tail_k(a, W_B, rho)))
    g_mde = att * lam_lo
    L = max(DRAIN['floor'], DRAIN['factor'] * dmax)

    def effect_at(T_f):
        T_X = T_f - offset
        W_X = max(1, math.ceil(T_X / dt - 1e-9) + 1)
        c = float(max(1, tail_k(a, W_X, rho)))
        T_g = T_f - settle - gap
        if T_g <= 0 or T_X < gap + dt:
            return c, W_X, T_g, 0.0
        return c, W_X, T_g, 1 - _ND.cdf(((c + b_plan) - g_mde * T_g) / math.sqrt(D * lam_lo * T_g))

    def recovery_at(T_f):
        B = lam_hi * T_f + zq * math.sqrt(D * lam_hi * T_f) + b_plan
        t_band = drain_time(B - L, mu_h, lam_hi, zq)
        t_catch = drain_time(B, mu_h, 0.0, zq)  # K7: the position passes the log end of the removal instant (the owed records only)
        t_d = max(t_band, t_catch)
        return {'backlog_hi': B, 'band': L, 't_band': t_band, 't_catch': t_catch, 't_drain': t_d,
                't_recovery': t_d + DRAIN['lookback_s'] + consec * dt + (gap - dt)}

    def fits(T_f):
        r = recovery_at(T_f)
        return r['t_recovery'] <= R and lead_s + T_f + ceil_to(r['t_recovery'], dt) <= CLASS_S['max_window_s']

    nums = dict(lam=lam, lam_lo=lam_lo, lam_hi=lam_hi, mu_h=mu_h, rho_eff=rho, b_plan=b_plan, g_mde=g_mde, scrape_interval_s=dt,
                max_gap_s=gap, recovery_bound_s=R, class_s_room_s=room, alpha=a, power_e1=pw_e)
    # -- T_min: observable with power (fixed point: the criterion c grows with the window)
    T_min = ceil_to(offset + gap + dt, dt)
    for _ in range(MAX_ITER):
        c = effect_at(T_min)[0]
        nxt = ceil_to(max(grow_time(g_mde, lam_lo, D, c + b_plan, pw_e) + settle + gap, offset + gap + dt), dt)
        if not math.isfinite(nxt) or nxt > room:
            T_min = math.inf
            break
        if nxt <= T_min:
            break
        T_min = nxt
    while math.isfinite(T_min) and effect_at(T_min)[3] < pw_e:  # the grid / ceiling guard: power is checked, never assumed
        T_min = T_min + dt if T_min + dt <= room else math.inf
    if not math.isfinite(T_min):
        c_r, _, _, p_r = effect_at(room)
        return _refuse('STATISTICAL_POWER', 'slot %s: the backlog is not observable with power %.3f within the class-S window: growth at the '
                       'minimum effect %.4g msg/s against criterion %g + baseline %g messages needs a fault longer than the %g s the E2 '
                       'window leaves after baseline and onset margin' % (slot, pw_e, g_mde, c_r, b_plan, room),
                       criterion_messages=c_r, power_at_room=p_r, **nums)
    # -- T_max: drainable within the recovery bound and inside the class-S window
    rec_min = recovery_at(T_min)
    if not fits(T_min):
        if rec_min['t_recovery'] > R:
            return _refuse('CAPACITY', 'slot %s: the smallest observable backlog does not drain within the recovery bound: fault %g s -> '
                           'backlog <= %.1f messages, net drain mu_h - lambda_hi = %.4g msg/s, recovery %.0f s > %g s'
                           % (slot, T_min, rec_min['backlog_hi'], mu_h - lam_hi, rec_min['t_recovery'], R), fault_min_s=T_min,
                           backlog_hi=rec_min['backlog_hi'], recovery_s=rec_min['t_recovery'], net_drain_rate=mu_h - lam_hi, **nums)
        return _refuse('SAFETY_CEILING', 'slot %s: baseline %g s + onset margin %g s + fault %g s + recovery %.0f s exceeds the class-S E2 '
                       'window %g s' % (slot, base_s, CLASS_S['min_onset_after_baseline_s'], T_min, rec_min['t_recovery'],
                                        CLASS_S['max_window_s']), fault_min_s=T_min, recovery_s=rec_min['t_recovery'], **nums)
    lo_, hi_ = T_min, math.floor(room / dt) * dt  # fits() is monotone in T_f (backlog and drain grow with it): bisection on the grid
    if not fits(hi_):
        while hi_ - lo_ > dt:
            mid = math.floor((lo_ + hi_) / 2 / dt) * dt
            lo_, hi_ = (mid, hi_) if fits(mid) else (lo_, mid)
        hi_ = lo_
    T_max = hi_
    # -- minimum slowdown factor: the smallest s (mu_f = (1 - s) mu_h) observable with power within T_max
    c_x, _, T_gx, _ = effect_at(T_max)
    g_req = (c_x + b_plan + z(pw_e) * math.sqrt(D * lam_lo * T_gx)) / T_gx
    s_min = 1 - (lam_lo - g_req / att) / mu_h
    # -- the planned fault: the least disruptive duration observable with power
    T_f = T_min
    c, W_X, T_g, power = effect_at(T_f)
    rec = recovery_at(T_f)
    W_look = math.ceil(DRAIN['lookback_s'] / dt - 1e-9) + 1
    pred = lam * (T_f - settle)
    k_pois = poisson_upper(lam_hi * h_hi, 1 - a)     # D-CONST-1 #5: records in service at the pause, Poisson upper bound at alpha
    slack_abs = P_in = mt['params']['pause_inflight_records']['value']
    pred_ci = [max(0.0, lam_lo * T_g), lam_hi * T_f + zq * math.sqrt(D * lam_hi * T_f)]
    rec_obs = ceil_to(rec['t_recovery'], dt)
    psrc = pol['src']

    def est(val, src, **kw):
        return _num(val, 'ESTIMATE', 'derived: ' + src, at=seal, **kw)

    def dec(val, src, **kw):
        return _num(val, 'DECLARED', src, at=seal, **kw)

    P = dict(mt['params'])
    P['arrival_rate'] = dict(P['arrival_rate'], ci=[_r(lam_lo), _r(lam_hi)],
                             source=P['arrival_rate']['source'] + '; score CI at ci_level %g widened by D' % conf)
    P['handler_mean_s'] = dict(P['handler_mean_s'], ci=[_r(h_lo_ci), _r(h_hi)],
                               source=P['handler_mean_s']['source'] + '; normal CI at ci_level %g from handler_mean_se_s' % conf)
    P['consumer_rate_healthy'] = dict(P['consumer_rate_healthy'], value=_r(float(mu_h)),
                                      source='min(consumer_concurrency %d / the upper ci end %g s of the handler time, I1 consumer_rps when '
                                             'given); binding: %s' % (v['conc'], h_hi, mu_bind))
    P.update({
        'partition': dec(-1, 'whole topic; one partition per topic (worldgen kafka_capacity.go), so -1 and 0 are one scope'),
        'slowdown_factor': dec(1.0, 'franz-go fetch pause: mu_f = 0, s = 1 - mu_f / mu_h = 1 (fixed by the mechanism)'),
        'slowdown_factor_min': est(s_min, 'the smallest s observable with power %.3f within fault_duration_max_s; the pause (s = 1) '
                                   'exceeds it' % pw_e),
        'consumer_rate_fault': dec(0.0, 'fetch pause: the paused consumer fetches nothing (K3 PAUSE_HELD)', unit='per_s'),
        'utilisation_healthy': est(lam_hi / mu_h, 'lambda_hi / mu_h'),
        'depth_tail_rho': est(rho, 'max(lambda_hi / mu_h %.4g, depth mean / (1 + mean) %.4g): geometric (M/M/1-type) null, review M-7'
                              % (rho_model, rho_mean)),
        'baseline_depth_plan': est(b_plan, 'max(measured max, the (1 - alpha) quantile of the max over the %d samples of the K6 baseline '
                                   'window B)' % W_B, unit='messages'),
        'effect_alpha': dec(a, 'policy family_wise.alpha (%s); E1 is one criterion of the intersection-union effect family' % psrc),
        'effect_power_required': dec(pw_e, 'policy power %g over K = %d effect measures: 1 - (1 - power) / K per criterion (%s)'
                                     % (pol['power'], K_EFFECT, psrc)),
        'effect_criterion': est(c, 'max(1, ceil(ln(alpha / W_X) / ln rho_eff)), W_X = %d (the K6 G)' % W_X, unit='messages'),
        'effect_type1_bound': est(W_X * rho ** c, 'W_X rho_eff^c (union bound) <= alpha %g' % a),
        'effect_mde_growth_rate': est(g_mde, 'policy %s attenuation %g x lambda_lo (nominal growth lambda, mu_f = 0)' % (POLICY_ENTRY, att),
                                      unit='per_s'),
        'effect_power': est(power, 'P(growth >= c | growth rate g_mde), normal approximation with variance D lambda_lo T, >= %.3f' % pw_e),
        'pause_settle_s': est(settle, 'D-CONST-1: the largest measured scrape gap %g s, at least the export step %g s (V1 tool %g s: '
                              'v1_reference only)' % (gap, dt, V1_TOOL['pause_settle_s']), unit='s'),
        'effect_window_offset_s': est(offset, 'D-CONST-1: pause_settle_s + one scrape interval %g s; K6 X = [applied + offset, removed] '
                                      '(V1 tool %g s: v1_reference only)' % (dt, V1_TOOL['effect_offset_s']), unit='s'),
        'effect_window_s': est(T_f - offset, 'fault_duration_s - effect_window_offset_s', unit='s'),
        'baseline_window_s': est(base_s, 'D-CONST-1: the planned baseline max(profile durations.baseline_s, harness MinBaselineBeforeOnset '
                                 '%g s); frozen as the contract timing.min_baseline_seconds (V1 tool %g s: v1_reference only)'
                                 % (CLASS_S['min_baseline_s'], V1_TOOL['baseline_s']), unit='s'),
        'pause_inflight_poisson_bound': est(k_pois, 'D-CONST-1: the (1 - alpha %g) Poisson upper bound on the records in service at the pause, '
                                            'mean lambda_hi x h_hi = %.4g (Little)' % (a, lam_hi * h_hi), unit='messages'),
        'pause_advance_limit_records': est(slack_abs + k_pois, 'D-CONST-1: pause_inflight_records %d + pause_inflight_poisson_bound %d '
                                           '(the V1 5 %% log-end fraction is removed)' % (slack_abs, k_pois), unit='messages'),
        'fault_duration_s': est(T_f, 'the smallest duration on the %g s step grid observable with power' % dt, unit='s'),
        'fault_duration_min_s': est(T_min, 'observability with power (E1)', unit='s'),
        'fault_duration_max_s': est(T_max, 'drain within the recovery bound and inside the class-S window', unit='s'),
        'predicted_backlog': est(pred, 'fluid (lambda - mu_f)(T_f - settle); ci = [lambda_lo T_grow, lambda_hi T_f + z sd]', unit='messages',
                                 ci=pred_ci),
        'drain_band': dec(L, 'drainprobe DefaultPolicy: max(QueueDepthFloor %g, QueueDepthFactor %g x baseline max)'
                          % (DRAIN['floor'], DRAIN['factor']), unit='messages'),
        'drain_band_false_fail_bound': est(min(1.0, W_look * rho ** L), 'W_look rho_eff^L over the %g s lookback (Holm episode family of '
                                           'the stationarity / recovery checks; the '
                                           'Holm m is fixed by the acceptance compiler)' % DRAIN['lookback_s']),
        'drain_s': est(ceil_to(rec['t_drain'], dt), 'max(fluid drain to the band at mu_h - lambda_hi with z noise, K7 catch-up of the owed '
                       'backlog at mu_h)', unit='s'),
        'recovery_observation_s': est(rec_obs, 'drain + drainprobe lookback %g s + %d consecutive scrapes + (largest gap - step)'
                                      % (DRAIN['lookback_s'], consec), unit='s'),
        'recovery_bound_s': dec(R, 'world profile durations.recovery_timeout_s', unit='s'),
        'class_s_window_s': dec(CLASS_S['max_window_s'], CLASS_S_SRC, unit='s'),
    })
    return {'status': 'FEASIBLE', 'queue': slot, 'consumer': mt['consumer'],
            'inputs': {'arrived': n_a, 'consumed': n_c, 'segment_s': T_s, 'depth_max': dmax, 'depth_mean': dmean, 'windows': v['n'],
                       'step_s': dt, 'max_gap_s': gap, 'dispersion': D, 'handler_hi_s': _r(h_hi), 'handler_mean_s': v['h_bar'],
                       'handler_se_s': v['h_se'], 'handler_window_mean_range_s': [v['h_lo'], v['w_hi']], 'consumer_concurrency': v['conc'], 'arrival_counts_total': v['arrival_counts'],
                       'evidence_id': mt['evidence_id']},
            'queue_model': {'null': 'geometric marginal tail P(depth >= k) <= rho_eff^k (M/M/1-type), union bound over window samples',
                            'review': 'M-7: ignores the measured arrival dispersion and batch consumption; workstream A validates or refuses',
                            'arrival_dispersion': _r(D), 'depth_variance': _r(v['dvar']), 'geometric_variance': _r(dmean * (1 + dmean)),
                            'poll_batch_records': POLL_BATCH_RECORDS, 'pause_inflight_records': P_in,
                            'consumer_concurrency': v['conc'], 'rho_model': _r(rho_model), 'rho_mean': _r(rho_mean)},
            'params': P,
            'windows': {'W_X': W_X, 'W_B': W_B, 'W_look': W_look, 'T_grow_s': _r(T_g), 'baseline_s': base_s, 'lead_s': lead_s,
                        'e2_used_s': lead_s + T_f + rec_obs, 'consecutive_scrapes': consec},
            'recovery': {k: _r(x) for k, x in rec.items()}}


def derive(world_profile, measurement=None, policy=None):
    """Pure F07 derivation over one I1 world profile (+ its I1 measurement, + the I3 policy):
    {'status', 'targets', 'measured', 'excluded', 'planned', 'refusal', 'policy'}."""
    out = {'family': 'F07', 'world_id': world_profile['world']['world_id'], 'targets': [], 'measured': [], 'excluded': [], 'kafka_slots': 0,
           'planned': None, 'refusal': None, 'policy': None}
    elig = _eligibility(world_profile)
    out['kafka_slots'] = len({s for s, _, _, t in elig if t == KAFKA})
    topo_ok = [(s, c) for s, c, why, _ in elig if why is None]
    for s, c, why, _ in elig:
        if why:
            out['excluded'].append({'service': c or s, 'queue': s, 'reason': why})
    if not topo_ok:
        out['status'] = 'REFUSED'
        if out['kafka_slots'] == 0:
            reason = 'no eligible Kafka consumer: the world has no Kafka queue slot%s' % (
                ' (%d non-Kafka queue consumer slot(s) excluded: %s)' % (len(out['excluded']), '; '.join(x['reason'] for x in out['excluded']))
                if out['excluded'] else '')
        else:
            reason = 'no eligible Kafka consumer: %s' % '; '.join('%s: %s' % (x['queue'], x['reason']) for x in out['excluded'])
        out['refusal'] = _refuse('TOPOLOGY', reason, kafka_slots=out['kafka_slots'], excluded=len(out['excluded']),
                                 non_kafka_consumers=sum(1 for _, _, _, t in elig if t != KAFKA),
                                 queue_slots=len({q['slot'] for sv in world_profile['services'] for q in sv['queue_slots']}))
        return out
    why = _measurement_problems(world_profile, measurement)
    if why:
        out['status'] = 'REFUSED'
        out['refusal'] = _refuse('TELEMETRY', 'the measurement cannot be derived from: ' + '; '.join(why[:8]), problems=len(why),
                                 eligible_topology=len(topo_ok))
        return out
    seal = _seal(measurement)
    sci = []
    for s, c in topo_ok:
        t = _measured(s, c, world_profile, _queue_segment(measurement, s, c), seal)
        if t['status'] == 'MEASURED':
            out['measured'].append(t)
        else:
            out['excluded'].append({'service': c, 'queue': s, 'reason': '%s: %s' % (t['class'], t['reason']), 'refusal': t})
            sci.append(t)
    pol, prefusal = resolve_policy(policy)
    out['policy'] = pol
    if out['measured'] and prefusal is None:
        for mt in out['measured']:
            t = _design(mt, world_profile, pol)
            if t['status'] == 'FEASIBLE':
                out['targets'].append(t)
            else:
                out['excluded'].append({'service': mt['consumer'], 'queue': mt['queue'], 'reason': '%s: %s' % (t['class'], t['reason']),
                                        'refusal': t})
                sci.append(t)
    if out['targets']:
        out['status'] = 'REQUIREMENTS'
        out['planned'] = min(out['targets'], key=lambda t: (t['params']['fault_duration_s']['value'], t['consumer'], t['queue']))
        return out
    out['status'] = 'REFUSED'
    if out['measured'] and prefusal is not None:  # measurable targets exist; the design needs the policy
        r = dict(prefusal)
        r['numbers'] = dict(r['numbers'], measured_targets=float(len(out['measured'])), eligible_topology=float(len(topo_ok)))
        out['refusal'] = r
        return out
    r = dict(sci[0])  # every topology-eligible target is infeasible: the first (slot order) carries the class and numbers
    r['reason'] = '; '.join('%s: %s' % (x['class'], x['reason']) if i else x['reason'] for i, x in enumerate(sci)) + (
        '' if len(sci) == len(out['excluded']) else ' (the other queue slots are excluded by topology)')
    r['numbers'] = dict(r['numbers'], eligible_topology=float(len(sci)), kafka_slots=float(out['kafka_slots']))
    out['refusal'] = r
    return out


# ---------------------------------------------------------------- the I2 record (base.i2_record / i2_refusal)

SIGNALS = (
    {'metric': 'slot_queue_depth_growth', 'role': 'effect', 'direction': 'increase', 'series': 'queue',
     'notes': 'E1: max depth over X - max over B >= effect_criterion; K6 recomputes it on the broker offsets (log_end - position)'},
    {'metric': 'kafka_offset_lag_growth', 'role': 'effect', 'direction': 'increase', 'series': 'queue',
     'notes': 'E3: broker-side unread backlog (log_end - position) growth over X (independent of the arena queue_depth gauge)'},
    {'metric': 'slot_queue_growth_rate', 'role': 'mechanism', 'direction': 'increase', 'series': 'queue',
     'notes': 'E2: growth slope vs the MDE rate attenuation x lambda_lo: a realized slope below it is a partial injection'},
    {'metric': 'kafka_position_advance', 'role': 'mechanism', 'direction': 'decrease', 'series': 'queue',
     'notes': 'E4 / K3 PAUSE_HELD: the paused group position advances by at most pause_advance_limit_records'},
    {'metric': 'slot_queue_consume_rate_ratio', 'role': 'mechanism', 'direction': 'decrease', 'series': 'queue',
     'notes': 'the consume rate under the pause relative to the healthy consumer (mu_f / mu_h = 0)'},
    {'metric': 'slot_queue_depth_growth', 'role': 'recovery', 'direction': 'decrease', 'series': 'queue',
     'notes': 'R1: depth back in drain_band within recovery_observation_s; K7 CATCH_UP: position past the removal-instant log end'},
    {'metric': 'slot_queue_depth_growth', 'role': 'quiescence', 'direction': 'decrease', 'series': 'queue',
     'notes': 'pre-injection and post-recovery: depth max over the drainprobe lookback <= drain_band (lag back in the baseline band)'},
)
MOVES = {'slot_queue_depth_growth': 'increase', 'slot_queue_growth_rate': 'increase', 'slot_queue_consume_rate_ratio': 'decrease',
         'kafka_offset_lag_growth': 'increase', 'kafka_position_advance': 'decrease'}
NOTES = (
    'H0 (E1): no consumer pause, depth is the healthy stationary process. H1: fetch pause, depth grows at lambda (mu_f = 0). One-sided, '
    'increase. Effect family: intersection-union over the %d effect measures, each at the policy alpha; E1 planned at power '
    '1 - (1 - power) / %d so that the joint power is >= the policy power (union bound on the misses).' % (K_EFFECT, K_EFFECT),
    'What is controlled: P(E1 passes | H0) <= W_X rho_eff^c <= alpha for one episode, under the geometric-tail assumption. It does NOT '
    'mean every valid fault episode is rejected with probability alpha: a valid episode at the minimum effect fails E1 with probability '
    '<= 1 - effect_power_required, plus whatever the rejection family adds.',
    'Queue null model (review M-7): the geometric marginal tail rho_eff^k is an M/M/1-type assumption that ignores the measured arrival '
    'dispersion D and batch consumption; workstream A validates or refuses it. Carried for that: arrival_dispersion (D), '
    'depth_dispersion_vs_geometric (measured depth variance / m (1 + m)), poll_batch_records (1: PollRecords(ctx, 1)), '
    'pause_inflight_records (consumer_concurrency + poll batch) and consumer_concurrency (with its provenance).',
    'handler_s is the per-window SUM of handler seconds (lead ruling; queue_consume_duration_seconds_sum increase): the handler time is '
    'the largest per-window mean handler_s[i] / consumed[i], and handler_mean_s must lie within the per-window means.',
    'Recovery measures are rejection-family checks (Holm across the episode rejection checks; m is fixed by the acceptance compiler, not '
    'here); drain_band_false_fail_bound is the healthy false-fail of R1 before the Holm allocation.',
    'INCONCLUSIVE after the run: < 2 depth samples in X, broker offsets missing (K1 MISSING), any K0-K7 MISSING / ERROR (HALT). '
    'INFEASIBLE before the run: the refusal classes of this record.',
    'K0-K7 evidence (%s): the pinned tool reads G and D from the Q01 v3 record (14 messages, 20 s); under derived acceptance '
    'G = effect_criterion and D = drain_s must come from the frozen contract (requested). Broker lag is the unread backlog '
    'log_end - position everywhere (I10 rev 1.4 kafka_offset_lag_growth, K5 / K6), never log_end - committed.' % K_TOOL,
    'Authorization: the C-1 catalogue-v2 hold is enforced at the LIVE_GATE (base.hold_problems): no lift (holds_lifted absent) and a '
    'synthetic lift (any record other than the ADOPTION_GO path, or a sha256 mismatch) are both AUTHORIZATION_REQUIRED; neither is a '
    'planning refusal.',
    'V1 references (comparative only, never floors / fallbacks): Q01 v3 effect >= %d messages, queue_drain.drain_seconds %d s; the '
    'pinned tool settle %g s, offset %g s, baseline %g s, slack %d records + %g of the log-end advance (all replaced by the D-CONST-1 '
    'derivations).' % (V1_REFERENCE['effect_messages'], V1_REFERENCE['drain_seconds'], V1_TOOL['pause_settle_s'], V1_TOOL['effect_offset_s'],
                      V1_TOOL['baseline_s'], V1_TOOL['pause_slack_records'], V1_TOOL['pause_slack_fraction']),
    'The C13 Q01 v3 record is this record\'s v1_reference (I2 1.10, governing false), not an authority.',
)
REQUIRES = {'workload_kinds': ['deployment'], 'rbac': ['get deployments', 'list pods', 'create pods/exec'], 'technology': [KAFKA],
            'runtime_control': True}
RULE = ('the consumer of a world Kafka queue slot (KAFKA_QUEUE_CONSUMER) whose topic is on a front-door request path (a producer is '
        'sync_http-reachable from the front door), the consumer a single-replica Deployment (soleReadyPod), its concurrency known with '
        'provenance, and the backlog observable and drainable within the bounds; non-Kafka queue consumers are F08')
DESCRIPTION = ('franz-go fetch pause on the sole consumer pod of the topic (kafka.fetch_pause, CONTROLLER_RECONCILE): mu_f = 0, backlog '
               '(lambda - mu_f) T_f, drained at mu_h - lambda after the resume')


def _pv(P, k):
    return P[k]['value']


def measures(t):
    """I2 rev 1.2 measures[] of one FEASIBLE target (mechanism checks A's compiler turns into contract criteria)."""
    P, w = t['params'], t['windows']
    c, b = _pv(P, 'effect_criterion'), _pv(P, 'baseline_depth_plan')
    common = {'effect_window_offset_s': _pv(P, 'effect_window_offset_s'), 'effect_window_s': _pv(P, 'effect_window_s'),
              'baseline_window_s': _pv(P, 'baseline_window_s'), 'samples_window': w['W_X'], 'samples_baseline': w['W_B'],
              'alpha': _pv(P, 'effect_alpha'), 'arrival_dispersion': _pv(P, 'arrival_dispersion')}
    return [
        {'id': 'F07-E1-DEPTH-GROWTH', 'role': 'effect', 'metric': 'slot_queue_depth_growth', 'direction': 'increase', 'window': 'effect',
         'definition': 'max queue_depth over X = [applied + offset, removed] - max over the baseline B >= criterion_messages; H0 healthy '
                       'stationary depth (geometric tail rho_eff), H1 paused consumer (growth lambda); Type I <= W_X rho_eff^c',
         'params': dict(common, criterion_messages=c, baseline_plan_messages=b, type1_bound=_pv(P, 'effect_type1_bound'),
                        power=_pv(P, 'effect_power'), power_required=_pv(P, 'effect_power_required'),
                        mde_growth_rate=_pv(P, 'effect_mde_growth_rate'), depth_tail_rho=_pv(P, 'depth_tail_rho'))},
        {'id': 'F07-E2-GROWTH-RATE', 'role': 'effect', 'metric': 'slot_queue_growth_rate', 'direction': 'increase', 'window': 'effect',
         'definition': 'least-squares slope of queue_depth over X (real scrape instants) >= the threshold A derives for the MDE rate '
                       '(attenuation x lambda_lo) against the healthy slope; nominal slope lambda (mu_f = 0)',
         'params': dict(common, mde_rate=_pv(P, 'effect_mde_growth_rate'), nominal_rate=_pv(P, 'arrival_rate'),
                        lambda_lo=P['arrival_rate']['ci'][0], lambda_hi=P['arrival_rate']['ci'][1],
                        depth_dispersion_vs_geometric=_pv(P, 'depth_dispersion_vs_geometric'))},
        {'id': 'F07-E3-LAG-GROWTH', 'role': 'effect', 'metric': 'kafka_offset_lag_growth', 'direction': 'increase', 'window': 'effect',
         'definition': 'broker-side unread backlog (log_end - position, I10 rev 1.4 and K5 / K6) max over X - max over B >= criterion_messages: the '
                       'backlog confirmed independently of the arena queue_depth gauge',
         'params': dict(common, criterion_messages=c, baseline_plan_messages=b)},
        {'id': 'F07-E4-PAUSE-HELD', 'role': 'effect', 'metric': 'kafka_position_advance', 'direction': 'decrease', 'window': 'effect',
         'definition': 'group position advance over [applied + pause_settle_s, removed] <= pause_advance_limit_records = '
                       'consumer_concurrency + poll_batch + the Poisson (1 - alpha) bound on the records in service, while the log end '
                       'advances (K3 PAUSE_HELD): the consumer is paused, not merely slow',
         'params': {'pause_settle_s': _pv(P, 'pause_settle_s'), 'pause_inflight_records': _pv(P, 'pause_inflight_records'),
                    'poll_batch_records': _pv(P, 'poll_batch_records'), 'pause_inflight_poisson_bound': _pv(P, 'pause_inflight_poisson_bound'),
                    'limit_records': _pv(P, 'pause_advance_limit_records'), 'alpha': _pv(P, 'effect_alpha'),
                    'v1_reference_slack_records': V1_TOOL['pause_slack_records'],
                    'v1_reference_slack_fraction': V1_TOOL['pause_slack_fraction']}},
        {'id': 'F07-E5-PRODUCTION', 'role': 'effect', 'metric': 'queue_arrival_count', 'direction': 'increase', 'window': 'effect',
         'definition': 'messages arriving over X (conservation: depth change + consumed) >= arrivals_needed_messages = criterion + '
                       'baseline plan (K4 PRODUCTION): the owed backlog exists only while production continues; growth / arrivals '
                       'estimates the realized slowdown factor (>= slowdown_factor_min)',
         'params': dict(common, arrivals_needed_messages=c + b, predicted_arrivals=_pv(P, 'predicted_backlog'),
                        slowdown_factor_min=_pv(P, 'slowdown_factor_min'))},
        {'id': 'F07-R1-DRAIN', 'role': 'recovery', 'metric': 'slot_queue_depth_growth', 'direction': 'decrease', 'window': 'recovery',
         'definition': 'queue_depth back in drain_band within recovery_observation_s after the resume, for the profile consecutive '
                       'scrapes (drainprobe RECOVERED gate); rejection family',
         'params': {'drain_band_messages': _pv(P, 'drain_band'), 'drain_s': _pv(P, 'drain_s'),
                    'recovery_observation_s': _pv(P, 'recovery_observation_s'), 'lookback_s': DRAIN['lookback_s'],
                    'consecutive_scrapes': w['consecutive_scrapes'], 'false_fail_bound': _pv(P, 'drain_band_false_fail_bound'),
                    'consumer_rate_healthy': _pv(P, 'consumer_rate_healthy'), 'consumer_concurrency': _pv(P, 'consumer_concurrency')}},
        {'id': 'F07-R2-CATCH-UP', 'role': 'recovery', 'metric': 'kafka_position_advance', 'direction': 'increase', 'window': 'recovery',
         'definition': 'after the resume the group position reaches the log end of the removal instant (K7 CATCH_UP) within drain_s: '
                       'the owed records are consumed, not skipped',
         'params': {'drain_s': _pv(P, 'drain_s'), 'catch_up_s': t['recovery']['t_catch'],
                    'backlog_hi_messages': t['recovery']['backlog_hi']}},
        {'id': 'F07-R3-LAG-BACK', 'role': 'recovery', 'metric': 'kafka_offset_lag_growth', 'direction': 'decrease', 'window': 'recovery',
         'definition': 'broker-side unread backlog (log_end - position) back within drain_band within recovery_observation_s (the K5 '
                       'lag agrees with queue_depth)',
         'params': {'drain_band_messages': _pv(P, 'drain_band'), 'recovery_observation_s': _pv(P, 'recovery_observation_s')}},
    ]


def safety_screens(ad, t=None):
    out = [{'id': 'F07-S-C1-ADOPTION', 'class': 'AUTHORIZATION', 'enforced_at': 'LIVE_GATE',
            'description': 'hold F07-C1-CATALOGUE-V2-ADOPTION: no lift and a synthetic lift (a record other than the ADOPTION_GO path, or a '
                           'sha256 mismatch) are both AUTHORIZATION_REQUIRED (base.hold_problems); never a planning refusal',
            'ref': ad.holds[0]['ref']},
           {'id': 'F07-S-SOLE-POD', 'class': 'ADMISSION', 'enforced_at': 'ADMISSION',
            'description': 'the consumer Deployment has exactly one Ready, non-terminating pod at the pause (soleReadyPod)',
            'ref': 'arena/internal/fault/live/resolver.go soleReadyPod'}]
    if t is not None:
        P = t['params']
        out.append({'id': 'F07-S-QUIESCENT', 'class': 'QUIESCENCE', 'enforced_at': 'ADMISSION',
                    'description': 'K0-K7 pre-injection: the healthy queue depth (and broker lag) over the drainprobe lookback is within '
                                   'drain_band before the pause',
                    'metric': 'baseline_queue_level', 'limit': {'op': '<=', 'value': _pv(P, 'drain_band')}, 'ref': K_TOOL})
        out.append({'id': 'F07-S-RECOVERY-BOUND', 'class': 'SAFETY_CEILING', 'enforced_at': 'PLANNING',
                    'description': 'baseline + onset margin + fault + recovery observation inside the class-S E2 window, and the recovery '
                                   'observation within the profile recovery bound',
                    'limit': {'op': '<=', 'value': _pv(P, 'recovery_bound_s')}, 'ref': CLASS_S_SRC})
    return out


def contract_bounds(t):
    P = t['params']
    return {'ttl_s.lo': {'lo': _pv(P, 'fault_duration_min_s'), 'unit': 's', 'class': 'STATISTICAL_POWER',
                         'detail': 'the shortest fault whose backlog E1 observes with power %.3f' % _pv(P, 'effect_power_required')},
            'ttl_s.hi': {'hi': _pv(P, 'fault_duration_max_s'), 'unit': 's', 'class': 'CAPACITY',
                         'detail': 'the longest fault whose backlog drains within the recovery bound and the class-S window'},
            'recovery_observation_s': {'lo': _pv(P, 'recovery_observation_s'), 'unit': 's', 'class': 'CAPACITY',
                                       'detail': 'drain of the planned backlog + drainprobe lookback + consecutive scrapes + gap'}}


def requirements_record(ad, wp, d, measurement=None, policy=None):
    """The I2 record of one derivation, through the base helpers (identity, refs, produced_at, holds from the adapter)."""
    from ..iface import _v
    planned = d.get('planned')
    eligible = [{'service': t['consumer'], 'slot': t['queue'], 'kind': 'kafka'} for t in d['targets']]
    if planned:  # the planned target first
        eligible.sort(key=lambda e: (e['service'] != planned['consumer'] or e['slot'] != planned['queue'], e['service'], e['slot']))
    params = dict(planned['params']) if planned else (dict(d['measured'][0]['params']) if d.get('measured') else {})
    inputs = [_v.ref(wp)] + [_v.ref(x) for x in (measurement, policy) if isinstance(x, dict) and x.get('content_sha256') and x.get('schema')]
    fields = dict(
        requires=dict(REQUIRES),
        target_eligibility={'rule': RULE, 'eligible': eligible,
                            'excluded': [{'service': x['service'], 'reason': '%s: %s' % (x['queue'], x['reason'])} for x in d['excluded']]},
        signals=[dict(s) for s in SIGNALS], observable_signals=['metrics'],
        mechanism={'description': DESCRIPTION, 'moves': dict(MOVES), 'params': params},
        authority_refs=[{'path': ad.authority, 'sha256': ad.authority_sha256}],   # the C13 Q01 v3 record is the v1_reference only
        v1_reference={'governing': False,
                      'note': 'C13 Q01 v3 tolerance record %s (effect >= %d messages, queue_drain.drain_seconds %d s) and the pinned queue '
                              'tool constants (settle %g s, offset %g s, baseline %g s, slack %d records + %g of the log-end advance): '
                              'comparison labels only, never a floor, fallback or veto; every F07 value is derived per world'
                              % (BINDINGS['C13']['q01']['path'], V1_REFERENCE['effect_messages'], V1_REFERENCE['drain_seconds'],
                                 V1_TOOL['pause_settle_s'], V1_TOOL['effect_offset_s'], V1_TOOL['baseline_s'],
                                 V1_TOOL['pause_slack_records'], V1_TOOL['pause_slack_fraction']),
                      'record': {'schema': 'arena.d9.q01-tolerances.v3', 'sha256': BINDINGS['C13']['q01']['sha256']}},
        derivation={'method': 'families/f07.py derive(): fluid queue model of a franz-go fetch pause on the I1 measured slot series under '
                              'the I3 science policy', 'inputs': inputs,
                    'formula': 'T_f = min T on the step grid with power(E1; g = att x lambda_lo, c = ceil(ln(alpha/W_X)/ln rho_eff)) >= '
                               '1 - (1 - power)/K, subject to drain(lambda_hi T_f + z sqrt(D lambda_hi T_f) + b_plan) within the recovery '
                               'bound and the class-S window; mu_h = min(c / (h + z se_h), consumer_rps), h = sum(handler_s) / sum(consumed)'},
        safety_screens=safety_screens(ad, planned),
        notes=list(NOTES))
    if d['status'] == 'REQUIREMENTS':
        fields.update(measures=measures(planned), contract_bounds=contract_bounds(planned), effect_window_s=_pv(planned['params'], 'effect_window_s'))
        return ad.i2_record(wp, status='REQUIREMENTS', **fields)
    ref = d['refusal']
    return ad.i2_refusal(wp, ref['class'], ref['reason'], ref['numbers'], **fields)
