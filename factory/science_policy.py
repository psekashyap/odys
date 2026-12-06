"""Science policy (odys.factory.v2.science-policy.v1, I3 rev 1.1), offline, stdlib only, PROPOSED (adoption: V2-SC-1 r6, operator).

The policy is the single source of the factory's scientific design constants and of every family's minimum effect of interest. It
holds no V1 number: no V1 / r3 tolerance, threshold, window, sample minimum or effect criterion is a default, a floor, a ceiling or
a fallback here. Every acceptance value is computed by acceptance.py from (i) the measured pre-injection world, (ii) the fault
mechanism (I2 fault-requirements signals + mechanism params), (iii) this policy. The family adapters read alpha, power and the
minimum effects from the same record (a family without a minimum_effect entry is INFEASIBLE).

What the policy fixes:
  error control   alpha = 0.05 family-wise (I3 family_wise.method 'holm' is the interface's name): the rejection family (every check
                  whose positive finding REJECTS a valid episode: baseline, pre-injection and post-recovery stationarity clauses, family
                  recovery criteria) is tested at fixed per-check levels alpha / m (Bonferroni; equal to Holm's first step at the
                  disposition level, no step-down is applied or claimed); the effect criteria form an intersection-union test, each at
                  alpha (non-inferiority H0: delta <= the minimum effect b). Power 0.8 per rejection check at its alternative;
                  1 - 0.2 / k per effect criterion at the full nominal effect (joint >= 0.8).
  minimum effect  b = the policy term (the effect boundary / the recovery residual); floors as below:
                  noise floor        z_{1 - alpha/2} x sd of the statistic between healthy windows of the judged length;
                  resolution floor   latency: the interpolation-bias bound of the two histogram estimates (the FULL bucket widths at
                                     the baseline and at the shifted quantile); error ratio: one request; queue: the tolerance + 1 message;
                  policy term        the minimum_effect entry: relative_to_baseline value x its baseline_quantity, either
                                     `mechanism.nominal_effect.<metric>` (the nominal effect computed from the I2 mechanism parameters
                                     and the measured baseline, nominal_effect) or a measured baseline quantity (F05 / F09:
                                     `slot.p95`, the measured healthy slot p95 of the same world);
                  collateral         namespace stationarity: non-2xx + attenuation x measured target share; p95 x (1 + attenuation).
                  A planned fault whose nominal effect is below the MDE is INFEASIBLE (never a lowered MDE). The MDE never comes from
                  a PASS / FAIL statistic of any V1 or V2 episode.
  attenuation     0.5 (I3 1.1 field): half of the nominal mechanism effect / of the healthy slot p95 is the smallest effect of interest;
                  the same fraction defines residuals (non-recovery) and collateral departures of interest.
  sufficiency     n_eff = n / (phi x tau) (measured over-dispersion x integrated autocorrelation time); windows hold their ops with
                  probability >= count_assurance (0.99, I3 1.1 field) at the pessimistic rate.
  pessimism       measured inputs at the end of their 95 % CI that makes the requirement more demanding (notes: ci_level).
  telemetry       telemetry_alpha 0.05 (I3 1.1 field): false-INCONCLUSIVE rate of the gap tolerance (outside both error families).

What is controlled (and what is not) is stated in family_wise.controlled (iface.derivation.CONTROLLED) and acceptance.CONTROLLED: it is
never a claim that a valid fault episode has a 5 % false-rejection probability.
"""
import math
import statistics

from . import common

SCHEMA = common.schema('science-policy')
FAMILIES = ('F01', 'F02', 'F03', 'F04', 'F05', 'F06', 'F07', 'F08', 'F09')
RULES = ('event', 'latency_shift', 'error_fraction', 'replica_share_error', 'queue_growth', 'f04_refusal_share', 'f04_wait_share',
         'f04_ns_refusal', 'consume_rate_decrease', 'caller_shift', 'readiness_gap', 'consistency_fraction', 'ns_error_footprint',
         'ns_p95_collateral')
DECREASE_METRICS = ('slot_op_rate_ratio', 'slot_queue_consume_rate_ratio')
ROLES = ('effect', 'recovery')
NOMINAL = 'mechanism.nominal_effect.'

# Design constants. attenuation / count_assurance / telemetry_alpha are I3 rev 1.1 fields; ci_level and quantile have no field and are
# frozen verbatim in `notes` (validate() refuses a policy whose fields / notes differ). All are policy, none is a V1 number.
DESIGN = {'attenuation': 0.5, 'count_assurance': 0.99, 'telemetry_alpha': 0.05, 'ci_level': 0.95, 'quantile': 0.95,
          'K_REP': 10, 'K_TAU': 50, 'N_EFF_MIN': 10, 'PLATEAU_TOL': 1.5, 'TAU_TREND': 1.645, 'OBM_DOF': 1.5, 'guard_alpha': 0.05,
          'SELFTEST_GAMMA': 0.02, 'MIN_GATE_A_SEGMENTS': 3, 'MIN_GATE_A_SPAN_S': 21600, 'MIN_GATE_A_GAP_S': 3600,
          'KURTOSIS_MAX': 1, 'MAX_GATE_A_AGE_S': 604800}
DESIGN_WHY = {
    'attenuation': 'the minimum effect of interest is half the nominal mechanism effect (or half the measured healthy baseline '
                   'quantity the entry names): a realized effect below half of what the mechanism injects is a partial injection, not '
                   'a training positive; the same fraction defines a residual (non-recovery) of interest and the collateral departures '
                   'of interest (namespace non-2xx + attenuation x target share; namespace p95 x (1 + attenuation))',
    'count_assurance': 'a judged window holds its required ops with probability >= count_assurance at the pessimistic measured rate '
                       'and dispersion; a count shortfall is rarer than either error rate',
    'telemetry_alpha': 'false-INCONCLUSIVE rate of the telemetry-gap tolerance on healthy telemetry (INCONCLUSIVE neither admits nor '
                       'rejects)',
    'ci_level': 'measured inputs enter at the end of their CI at this level that makes the requirement more demanding',
    'quantile': 'the Q01 latency statistics are p95',
    'K_REP': 'the windowed variance at a judged length T is estimated with >= K_REP - 1 = 9 effective-block dof (blocks of max(T, 2 tau)): '
             'the 95 % upper bound of the sd is then <= 1.64 x the estimate, and it enters both error rates; fewer dof is INFEASIBLE',
    'K_TAU': 'a batch-means IAT is accepted only when the evidence spans >= 50 IATs (its relative sd at the last level with >= 20 '
             'batches is <= sqrt(2 / 20) = 0.32; its upper CI end is used)',
    'N_EFF_MIN': 'every judged window spans >= 10 IATs of its statistic, so the window-level statistic averages >= 10 effectively '
                 'independent blocks: the regime in which the normal critical value is used; a shorter window (long memory) is INFEASIBLE',
    'PLATEAU_TOL': 'memory shorter than the judged window: the variance-time product V(T) T may rise by at most 1.5 x from T/2 (or T) to '
                   '2T / 4T, and the batch-means IAT by at most 1.5 x between its last two aggregation levels; a larger rise means memory '
                   'longer than the evidence can measure and is INFEASIBLE (1.5 = the sampling spread of a 20-batch variance estimate, '
                   '1 + 2 sqrt(2 / 20) / 2 ~ 1.45, rounded up)',
    'TAU_TREND': 'a batch-means IAT that rises at each of the last two doublings of the batch size, by more than 1.645 sampling sds '
                 'of the difference of the two estimates (one-sided 5 %: relative sd sqrt(2 / batches) each), is still climbing (memory '
                 'not reached): unresolved, INFEASIBLE',
    'OBM_DOF': 'overlapping batch means: the variance estimate has about 2 / 3 the variance of non-overlapping batch means (Meketon & '
               'Schmeiser 1984), i.e. 1.5 x the dof of the effective blocks',
    'guard_alpha': 'nominal false-INCONCLUSIVE level of the pre-injection episode-vs-Gate-A guard checks on a representative '
                   'episode (Bonferroni over the guard checks; the realized INCONCLUSIVE rate is NOT controlled in heavy-tailed or regime '
                   'worlds); a guard departure gives INCONCLUSIVE, never REJECT',
    'SELFTEST_GAMMA': 'Gate-A self-test (re-review #3 B-1): the compiled thresholds and guards applied to the Gate-A windows themselves; '
                      'X = sum over checks of (exceeding placement fraction x independent spans), refused INFEASIBLE when '
                      'P(Poisson(lambda) >= X) < 0.02, lambda = sum of (allocated alpha x independent spans; 0.02, not a V1 number)',
    'MIN_GATE_A_SEGMENTS': 'D-STAT-4: a FROZEN contract pools >= 3 Gate-A segments of the same world (the D-STAT-3 ledger pooling, '
                           'between-segment variance added); a DRAFT may compile with fewer and says so (gate_a_coverage)',
    'MIN_GATE_A_SPAN_S': 'D-STAT-4: the pooled Gate-A segments span >= 21600 s (6 h) from the first start to the last end, so a '
                         'process with incidents or regimes on the hour scale is sampled more than once',
    'MIN_GATE_A_GAP_S': 'D-STAT-4: consecutive Gate-A segments are separated by >= 3600 s (1 h), so the segments are not one '
                        'contiguous sample',
    'KURTOSIS_MAX': 'D-STAT-6a (tail shape): a judged window statistic whose excess kurtosis POINT ESTIMATE (no shrinkage) exceeds 1 '
                    'is INFEASIBLE: the normal critical value is not valid there. Re-review #5: the shrunk screen let kappa 4-8 worlds '
                    'through 60-80 % of the time; a normal scale mixture over-rejects per check 1.8 x at kappa 1, 2.3 x at kappa 2; on '
                    'the reviewer generator (3 Gate-A segments) the unshrunk screen at 2 still compiles INC cs5, at 1 and 1.5 every INC / '
                    'INC2 seed refuses with identical benign refusals, so the lead value 1 is kept; a kurtosis-aware critical value is '
                    'deferred',
    'MAX_GATE_A_AGE_S': 'lead request (operator question b): the oldest pooled Gate-A segment starts <= 604800 s (7 days) before '
                        'freeze_at, so the evidence describes the current deployment and samples a weekly cycle at most once; an older '
                        'segment is refused with its age (proposed value; the reviewer judges it)'}
NOTE_KEYS = ('ci_level', 'quantile', 'K_REP', 'K_TAU', 'N_EFF_MIN', 'PLATEAU_TOL', 'TAU_TREND', 'OBM_DOF', 'guard_alpha',
             'SELFTEST_GAMMA', 'MIN_GATE_A_SEGMENTS', 'MIN_GATE_A_SPAN_S', 'MIN_GATE_A_GAP_S', 'KURTOSIS_MAX',
             'MAX_GATE_A_AGE_S')


def design_note(k):
    return 'design %s = %r: %s' % (k, DESIGN[k], DESIGN_WHY[k])


METHOD_NOTES = [
    'minimum effect b = minimum_effect value x baseline_quantity; effect criteria are non-inferiority tests H0 delta <= b against the '
    'full nominal mechanism effect; recovery criteria detect a residual b; variance = max(model, the measured windowed variance at the '
    'judged lengths); full-width histogram bias wherever two estimates sit at different locations',
    'error control: the rejection family at family_wise.alpha / m per check (Bonferroni; = Holm step 1 at the disposition level); '
    'effect criteria intersection-union at family_wise.alpha each; power 0.8 per rejection check, 1 - 0.2 / k per effect criterion',
    'effective sample size n_eff = n / (phi x tau): measured over-dispersion x integrated autocorrelation time',
    'no V1 / r3 number is a default, floor, ceiling, fallback or veto; V1 values are v1_reference labels only']

# (family, metric) -> the rule computing the nominal effect (mechanism term / feasibility), the I2 mechanism parameters it reads, the
# baseline quantity of the minimum effect, and the justification. Families expose the same measures in their I2 signals.
MDE_RULES = {
    'F01': {'target_pod_replaced': {'role': 'effect', 'rule': 'event', 'params': ['replacement_ready_s'],
                                    'why': 'the mechanism deletes the target pod: the effect is the replacement event itself (no sampled '
                                           'statistic; the minimum effect is the event)'},
            'target_non2xx_ratio_delta': {'role': 'recovery', 'rule': 'replica_share_error', 'params': ['target_replicas'],
                                          'why': 'while one of R target replicas is down its share 1/R of target requests can fail; a '
                                                 'residual of half of that after the replacement is a non-recovery of interest'},
            'caller_visible_error_ratio_delta': {'role': 'effect', 'rule': 'replica_share_error', 'params': ['target_replicas'],
                                                 'why': 'the crash is visible to callers as failed calls on the edges into the target: '
                                                        'while one of R replicas is down, its share 1/R of the calls can fail; an effect '
                                                        'of more than half of that share is the crash being visible (C-F01 64d2abf)'},
            'target_readiness_gap_s': {'role': 'effect', 'rule': 'readiness_gap', 'params': ['replacement_ready_s'],
                                       'why': 'the target has no Ready replacement for about its measured readiness time after the crash; '
                                              'a gap of more than half of the measured readiness time is the replacement latency of '
                                              'interest (C-F01 64d2abf)'}},
    'F02': {'target_http_p95_delta_s': {'role': 'effect', 'rule': 'latency_shift', 'params': ['latency_ms', 'coverage'],
                                        'why': 'every covered target request is delayed by latency_ms: the target p95 moves by the mixture '
                                               'quantile shift of the measured target latency distribution'}},
    'F03': {'target_non2xx_ratio_delta': {'role': 'effect', 'rule': 'error_fraction', 'params': ['error_fraction', 'coverage'],
                                          'why': 'a fraction error_fraction p of covered target requests is answered non-2xx: the expected '
                                                 'non-2xx fraction is p + (1 - p) p0, i.e. a delta of p (1 - p0) over the measured p0'},
            'binomial_fraction_consistency': {'role': 'effect', 'rule': 'consistency_fraction', 'params': ['error_fraction'],
                                              'why': 'the injector is miscalibrated when the observed non-2xx fraction departs from the '
                                                     'expected p + (1 - p) p0 by at least half of the injected fraction p (a delivered '
                                                     'fraction of <= p / 2 or >= 3p / 2): the same partial-injection boundary as the effect '
                                                     '(C-F03 76c8f0e, F03-C4-V2 version 2)'}},
    # F04: the bounded-wait measures of families/f04.py (E1-E3 / R1-R3). Under a bounded lock wait ops are counted whatever their
    # outcome and retries add ops, so the slot op-rate ratio is >= 1 and is descriptive only (no minimum effect).
    'F04': {'slot_lock_timeout_rate': {'role': 'effect', 'rule': 'f04_refusal_share', 'params': ['update_share'],
                                       'why': 'E1 / R1: while the row lock is held every contention-row update is refused with 55P03 at '
                                              'lock_timeout_ms: the refused share of update attempts rises by (1 - p0), p0 the healthy '
                                              'share (bounded by the measured slot ops above the lock-wait threshold)'},
            'slot_lock_wait_fraction': {'role': 'effect', 'rule': 'f04_wait_share', 'params': ['update_share'],
                                        'why': 'E2 / R2: updates (update_share of the slot ops) wait lock_timeout_ms > the 250 ms '
                                               'lock-wait threshold: the slot share above the threshold rises by update_share (1 - p0)'},
            'ns_non2xx_ratio_delta': {'role': 'effect', 'rule': 'f04_ns_refusal', 'params': ['update_share'],
                                      'why': 'E3 / R3: each refused update answers 500 up the request path: the namespace non-2xx ratio '
                                             'rises by at least update_share x slot ops / namespace requests (measured; a lower bound)'}},
    # F05 / F09 (review M-1, C-F05 ca96cf3): every boundary is relative to the INJECTED nominal effect, never to the slot p95.
    'F05': {'slot_datastore_p95_delta_s': {'role': 'effect', 'rule': 'latency_shift', 'params': ['latency_ms', 'coverage'],
                                           'why': 'every covered redis slot operation is delayed by latency_ms: the slot p95 moves by the '
                                                  'mixture quantile shift; more than half of it is the injection of interest'},
            'target_http_p95_delta_s': {'role': 'effect', 'rule': 'caller_shift',
                                        'params': ['latency_ms', 'target_coverage', 'target_delay_multiplier'],
                                        'why': 'a fraction target_coverage of target requests touches the slot and is delayed by '
                                               'target_delay_multiplier x latency_ms: the target p95 moves by that mixture quantile shift '
                                               '(caller-visible effect); more than half of it is the injection of interest'}},
    'F06': {'target_non2xx_ratio_delta': {'role': 'effect', 'rule': 'error_fraction', 'params': ['error_fraction', 'coverage'],
                                          'why': 'the bad image variant answers non-2xx for error_fraction of the requests reaching the '
                                                 'covered (rolled) replicas'},
            # C-F06 7f3a4a0: the post-recovery namespace clauses of F06, sized by the compiler from these entries
            'ns_non2xx_ratio_delta': {'role': 'recovery', 'rule': 'ns_error_footprint', 'params': ['error_fraction', 'coverage'],
                                      'why': 'post-recovery: the bad variant still serving would raise the namespace non-2xx ratio by its '
                                             'footprint error_fraction x coverage x (1 - p0) x the measured target share; a residual of '
                                             'half of that footprint is a non-recovery of interest'},
            'ns_http_p95_rel_delta': {'role': 'recovery', 'rule': 'ns_p95_collateral', 'params': [], 'baseline_quantity': 'namespace.p95',
                                      'why': 'post-recovery collateral latency: the namespace p95 not back within half of its measured '
                                             'healthy value (a rollback that left the namespace 1.5 x slower) is a non-recovery of interest; '
                                             'the bad-deploy mechanism has no direct latency pathway, so the departure is relative to the '
                                             'measured baseline'}},
    'F07': {'slot_queue_depth_growth': {'role': 'effect', 'rule': 'queue_growth', 'params': ['consumer_concurrency'],
                                        'why': 'franz-go fetch pause: fault service rate 0, the backlog grows at the measured arrival rate'}},
    # F08 (lead ruling): the consumer service rate governs; depth growth only when the adapter declares it as a measure.
    'F08': {'slot_queue_consume_rate_ratio': {'role': 'effect', 'rule': 'consume_rate_decrease', 'params': ['consumer_concurrency', 'delay_ms'],
                                              'why': 'handler delay delay_ms per delivery: the fault service rate is c / (h + delay) (measured '
                                                     'handler time h), so the consume rate falls to min(lambda, c / (h + delay)) / lambda of '
                                                     'its healthy value; the minimum effect is half of that decrease, detected against the '
                                                     'measured healthy consume-rate dispersion and autocorrelation (noise floor)'},
            'slot_queue_depth_growth': {'role': 'effect', 'rule': 'queue_growth', 'params': ['consumer_concurrency', 'delay_ms'],
                                        'why': 'handler delay delay_ms: fault service rate c / (h + delay), the backlog grows at '
                                               'lambda - c / (h + delay) (measured lambda and handler time h)'}},
    'F09': {'slot_datastore_p95_delta_s': {'role': 'effect', 'rule': 'latency_shift', 'params': ['latency_ms', 'coverage'],
                                           'why': 'every covered minio slot operation is delayed by latency_ms: the slot p95 moves by the '
                                                  'mixture quantile shift; more than half of it is the injection of interest'},
            'target_http_p95_delta_s': {'role': 'effect', 'rule': 'caller_shift',
                                        'params': ['latency_ms', 'target_coverage', 'target_delay_multiplier'],
                                        'why': 'the caller-visible effect of the slot delay on the target p95 (as F05)'}},
}


def _z(p):
    return statistics.NormalDist().inv_cdf(p)


# I3 family_wise.method is the interface constant 'holm'; the rule this policy applies is stated here exactly (review d / m-4).
CONTROLLED_TEXT = ('Applied rule: the rejection family (every check whose positive finding rejects a valid episode) is tested at fixed '
                   'per-check levels family_wise.alpha / m (Bonferroni; it equals Holm\'s first step at the disposition level, and no '
                   'step-down is applied or claimed): P(at least one false rejection among the rejection checks whose H0 is true) <= '
                   'family_wise.alpha. The effect criteria form an intersection-union test, each at family_wise.alpha (non-inferiority '
                   'H0: delta <= the policy fraction of the nominal effect): P(all pass | some criterion at or below its boundary) <= '
                   'family_wise.alpha. The episode-vs-Gate-A guard checks are a separate Bonferroni family whose departures give '
                   'INCONCLUSIVE. Not claimed: that each check, or each valid fault episode, has a family_wise.alpha false-rejection '
                   'probability (a valid episode is rejected with probability <= alpha + 1 - power at full realization only).')


def _entry(fam, metric, r, declared_at, by):
    bq = r.get('baseline_quantity') or NOMINAL + metric
    direction = 'decrease' if metric in DECREASE_METRICS else 'increase'
    formula = ('b = %g x nominal (nominal = rule %s over the planned parameters %s and the measured baseline); an effect criterion '
                   'tests the non-inferiority H0 delta <= b against the full nominal effect; a recovery criterion detects a residual b; '
                   'latency statistics carry the full width histogram bias w_b + w_s (the full bucket widths of both estimates) wherever '
                   'the two estimates sit at different locations' % (r.get('value', DESIGN['attenuation']), r['rule'], r['params'] or '(none)'))
    basis = ('the nominal effect is computed (science_policy.nominal_effect, rule %s) from the I2 mechanism parameters %s and the '
                 'measured pre-injection baseline of the same world' % (r['rule'], r['params'] or '(none)'))
    return {'form': 'relative_to_baseline', 'value': r.get('value', DESIGN['attenuation']), 'unit': 'fraction_of_baseline', 'direction': direction,
            'baseline_quantity': bq, 'justification': {'mechanism': r['why'], 'baseline_basis': basis, 'formula': formula,
                                                       'evidence_ids': []},
            'provenance': 'DECLARED', 'declared_at': declared_at, 'declared_by': by}


def default_policy(declared_at='2026-11-04T12:00:00Z', status='PROPOSED'):
    """science-policy.v1 r1 (I3 rev 1.1; PROPOSED under V2-SC-1 r6). declared_at precedes any V2 Q01 result (none exists)."""
    from .iface import _v, derivation, metrics
    by = 'Day9 nine-family execution agent (Workstream A); adoption: V2-SC-1 r6 class B + verbatim operator decision'
    me = {}
    for fam in FAMILIES:
        for metric, r in MDE_RULES[fam].items():
            if fam in metrics.CATALOGUE.get(metric, {}).get('families', ()):
                me.setdefault(fam, {})[metric] = _entry(fam, metric, r, declared_at, by)
    rec = {'schema': SCHEMA, 'policy_id': 'science-policy-v1-r1', 'version': 1, 'status': status, 'declared_at': declared_at,
           'declared_by': by, 'alpha': 0.05, 'power': 0.8,
           'family_wise': {'method': 'holm', 'alpha': 0.05, 'family': 'episode', 'controlled': CONTROLLED_TEXT},
           'precision': {'halfwidth_frac_of_criterion': 0.5, 'sd_rel': 0.5},
           'minimum_effect': me, 'metric_catalogue': _v.ref(metrics.example()), 'v1_defaults_used': False,
           'attenuation': {'value': DESIGN['attenuation'], 'justification': DESIGN_WHY['attenuation']},
           'count_assurance': {'level': DESIGN['count_assurance']}, 'telemetry_alpha': DESIGN['telemetry_alpha'],
           'notes': [design_note(k) for k in NOTE_KEYS] + METHOD_NOTES}
    return common.stamp(rec)


def validate(p):
    """Problems (empty = valid): the I3 interface validator plus the design-constant pins and the minimum-effect rules."""
    from .iface import derivation
    if not isinstance(p, dict):
        return ['policy is not an object']
    why = list(derivation.validate_policy(p))
    if why:
        return why
    if (p.get('attenuation') or {}).get('value') != DESIGN['attenuation']:
        why.append('attenuation must be %g (DESIGN)' % DESIGN['attenuation'])
    if (p.get('count_assurance') or {}).get('level') != DESIGN['count_assurance']:
        why.append('count_assurance.level must be %g (DESIGN)' % DESIGN['count_assurance'])
    if p.get('telemetry_alpha') != DESIGN['telemetry_alpha']:
        why.append('telemetry_alpha must be %g (DESIGN)' % DESIGN['telemetry_alpha'])
    for k in NOTE_KEYS:
        if design_note(k) not in (p.get('notes') or []):
            why.append('notes: the design constant %s is not stated as frozen (%r)' % (k, design_note(k)))
    try:
        nv = _note_values(p)
        if nv['MAX_GATE_A_AGE_S'] < nv['MIN_GATE_A_SPAN_S'] + (nv['MIN_GATE_A_SEGMENTS'] - 1) * nv['MIN_GATE_A_GAP_S']:
            why.append('MAX_GATE_A_AGE_S %s is below the Gate-A segment spread the coverage rule requires' % nv['MAX_GATE_A_AGE_S'])
    except (ValueError, KeyError):
        pass
    for fam, per in sorted(p['minimum_effect'].items()):
        for m, e in sorted(per.items()):
            r = (MDE_RULES.get(fam) or {}).get(m)
            if r is None:
                why.append('minimum_effect.%s.%s: no mechanism rule for this measure' % (fam, m))
                continue
            want = r.get('baseline_quantity') or NOMINAL + m
            if e['form'] == 'relative_to_baseline' and e.get('baseline_quantity') != want:
                why.append('minimum_effect.%s.%s: a relative entry is relative to %s' % (fam, m, want))
            if e['form'] == 'relative_to_baseline' and not 0 < e['value'] < 1:
                why.append('minimum_effect.%s.%s: a relative entry is a fraction in (0, 1) of its baseline quantity' % (fam, m))
    # a policy may leave families out: a missing (family, metric) entry is a quantified POLICY refusal of that experiment by the
    # compiler (acceptance._policy_term) or the family, naming the entry, never a policy-level validation error
    return why


def policy_sha256(p):
    return (p or {}).get('content_sha256') or common.sha256_obj(p or {})


def params(p):
    """The numeric design constants acceptance.py uses (I3 fields; ci_level / quantile from the frozen notes)."""
    a = float(p['family_wise']['alpha'])
    notes = _note_values(p)
    out = {'alpha_R': a, 'alpha_A': a, 'power': float(p['power']), 'att': float(p['attenuation']['value']),
           'k_noise': _z(1 - a / 2), 'assurance': float(p['count_assurance']['level']), 'alpha_T': float(p['telemetry_alpha']),
           'ci': notes['ci_level'], 'q': notes['quantile']}
    for k in ('K_REP', 'K_TAU', 'N_EFF_MIN', 'PLATEAU_TOL', 'TAU_TREND', 'OBM_DOF', 'guard_alpha', 'SELFTEST_GAMMA',
              'MIN_GATE_A_SEGMENTS', 'MIN_GATE_A_SPAN_S', 'MIN_GATE_A_GAP_S', 'KURTOSIS_MAX', 'MAX_GATE_A_AGE_S'):
        out[k] = notes[k]
    return out


def _note_values(p):
    """The design constants as frozen in the policy notes (review N-1: the policy, not the code, carries them)."""
    import ast
    out = {}
    for n in p.get('notes') or []:
        if n.startswith('design ') and ' = ' in n:
            k, rest = n[len('design '):].split(' = ', 1)
            try:
                out[k] = ast.literal_eval(rest.split(':', 1)[0])
            except (ValueError, SyntaxError):
                continue
    missing = [k for k in NOTE_KEYS if k not in out]
    if missing:
        raise ValueError('the policy notes do not state the design constants %s' % missing)
    return out


def entry(p, family, metric):
    """The policy's minimum_effect entry for (family, metric), or None (the check is then INFEASIBLE: no minimum effect declared)."""
    return ((p or {}).get('minimum_effect') or {}).get(family, {}).get(metric)


# ---------------------------------------------------------------- mechanism: nominal effects

class MechanismError(ValueError):
    pass


def _pv(params, k):
    x = (params or {}).get(k)
    if isinstance(x, dict):
        x = x.get('value')
    if not isinstance(x, (int, float)) or isinstance(x, bool) or not math.isfinite(x):
        raise MechanismError('mechanism parameter %s is required (a number with provenance), got %r' % (k, (params or {}).get(k)))
    return float(x)


def cdf_from_cum(cum):
    """A monotone CDF F(x) by linear interpolation of a cumulative bucket map {le: count} (le may be inf)."""
    les = sorted(cum)
    tot = cum[les[-1]]
    pts = [(0.0, 0.0)]
    run = 0.0
    for le in les:
        run = max(run, cum[le])
        if math.isfinite(le):
            pts.append((le, run / tot))

    def F(x):
        if x <= 0:
            return 0.0
        for (a, fa), (b, fb) in zip(pts, pts[1:]):
            if x <= b:
                return fa + (fb - fa) * (x - a) / (b - a) if b > a else fb
        return pts[-1][1] if x < math.inf else 1.0
    return F, pts[-1][0]


def _quantile_of(F, q, hi):
    a, b = 0.0, hi
    for _ in range(200):
        m = (a + b) / 2
        a, b = (m, b) if F(m) < q else (a, m)
    return b


def mixture_quantile_shift(cum, q, delay, coverage):
    """Shift of the q-quantile when a fraction `coverage` of the requests is delayed by `delay` seconds: solve
    (1 - c) F(x) + c F(x - d) = q on the measured CDF (bisection); coverage 1 is the exact location shift d."""
    if coverage >= 1.0 - 1e-12:
        return delay
    F, top = cdf_from_cum(cum)
    G = lambda x: (1 - coverage) * F(x) + coverage * F(x - delay)  # noqa: E731
    if G(top + delay) < q:
        return math.inf
    return _quantile_of(G, q, top + delay) - _quantile_of(F, q, top + delay)


def density_ratio(cum, q, delay, coverage):
    """f0 / f1: the density of the measured distribution at its q-quantile over the density of the delayed mixture
    (1 - c) F(x) + c F(x - d) at its q-quantile (central differences on the interpolated CDF). 1 for coverage 1 (a location shift
    keeps the density). Used to scale the window variance at the alternative (review M-2)."""
    if coverage >= 1.0 - 1e-12 or not cum:
        return 1.0
    F, top = cdf_from_cum(cum)
    G = lambda x: (1 - coverage) * F(x) + coverage * F(x - delay)  # noqa: E731
    x0, x1 = _quantile_of(F, q, top + delay), _quantile_of(G, q, top + delay)
    h = max(1e-6, 0.01 * x0)
    f0 = (F(x0 + h) - F(x0 - h)) / (2 * h)
    f1 = (G(x1 + h) - G(x1 - h)) / (2 * h)
    return f0 / f1 if f1 > 0 else math.inf


def nominal_effect(family, metric, mech_params, M, effect_window_s=None, q=0.95):
    """The mechanism's nominal effect on `metric` (the value the planned fault produces when fully injected), with its formula.
    M is the compiler's measured view for mechanisms (rates, CDFs, handler time, F04 slot shares). MechanismError when a parameter
    is missing."""
    r = (MDE_RULES.get(family) or {}).get(metric)
    if r is None:
        raise MechanismError('no mechanism rule for %s %s' % (family, metric))
    rule = r['rule']
    if rule == 'event':
        return {'value': 1.0, 'formula': 'event (1 = replaced)', 'rule': rule}
    if rule == 'latency_shift':
        d = _pv(mech_params, 'latency_ms') / 1000.0
        c = _pv(mech_params, 'coverage')
        series = 'target' if metric.startswith('target') else 'slot'
        cum = M.get('%s.latency_cum' % series)
        if c < 1 and not cum:
            raise MechanismError('partial coverage %.3g needs the measured %s latency histogram' % (c, series))
        v = mixture_quantile_shift(cum, q, d, c) if c < 1 else d
        return {'value': v, 'formula': 'q-quantile shift of the measured %s latency mixture (1 - c) F(x) + c F(x - d), d = %.6g s, '
                'c = %.4g' % (series, d, c), 'rule': rule, 'delay_s': d, 'coverage': c}
    if rule == 'error_fraction':
        e, c = _pv(mech_params, 'error_fraction'), _pv(mech_params, 'coverage')
        p0 = M.get('target.p0') or 0.0
        # the expected non-2xx fraction under injection is p + (1 - p) p0: a delta of p (1 - p0) over the healthy p0
        return {'value': e * c * (1 - p0), 'formula': 'error_fraction %.6g x coverage %.4g x (1 - p0 %.4g): expected fraction p + (1 - p) p0'
                % (e, c, p0), 'rule': rule}
    if rule == 'ns_error_footprint':
        e, c = _pv(mech_params, 'error_fraction'), _pv(mech_params, 'coverage')
        p0 = M.get('target.p0') or 0.0
        sh = M['target_share']
        return {'value': e * c * (1 - p0) * sh, 'formula': 'error_fraction %.6g x coverage %.4g x (1 - p0) x target share %.4g' % (e, c, sh),
                'rule': rule}
    if rule == 'ns_p95_collateral':
        return {'value': None, 'formula': 'relative to the measured namespace p95', 'rule': rule}
    if rule == 'consistency_fraction':
        e = _pv(mech_params, 'error_fraction')
        return {'value': e, 'formula': 'the injected fraction p = %.6g (the miscalibration of interest is the policy fraction of p)' % e,
                'rule': rule}
    if rule == 'readiness_gap':
        t = _pv(mech_params, 'replacement_ready_s')
        return {'value': t, 'formula': 'measured replacement readiness time %.4g s' % t, 'rule': rule}
    if rule == 'caller_shift':
        d = _pv(mech_params, 'latency_ms') / 1000.0 * _pv(mech_params, 'target_delay_multiplier')
        c = min(1.0, _pv(mech_params, 'target_coverage'))
        cum = M.get('target.latency_cum')
        if c < 1 and not cum:
            raise MechanismError('partial target coverage %.3g needs the measured target latency histogram' % c)
        v = mixture_quantile_shift(cum, q, d, c) if c < 1 else d
        return {'value': v, 'formula': 'target p95 shift of the mixture: coverage %.4g delayed by %.6g s (multiplier x latency_ms)' % (c, d),
                'rule': rule, 'delay_s': d, 'coverage': c}
    if rule == 'replica_share_error':
        rr = _pv(mech_params, 'target_replicas')
        if rr < 1:
            raise MechanismError('target_replicas must be >= 1')
        return {'value': 1.0 / rr, 'formula': '1 / target_replicas (%g)' % rr, 'rule': rule}
    if rule in ('f04_refusal_share', 'f04_wait_share', 'f04_ns_refusal'):
        u = _pv(mech_params, 'update_share')
        if not 0 < u <= 1:
            raise MechanismError('update_share %.4g must be in (0, 1]' % u)
        p0 = M.get('slot.lock_p0_hi')
        if p0 is None:
            raise MechanismError('F04 needs the measured slot latency histogram with the lock-wait threshold bound')
        if rule == 'f04_refusal_share':
            return {'value': 1.0 - p0, 'formula': 'refused share of updates: 1 - p0 (p0 %.4g)' % p0, 'rule': rule, 'n_scale': u}
        if rule == 'f04_wait_share':
            return {'value': u * (1.0 - p0), 'formula': 'update_share %.3g x (1 - p0 %.4g)' % (u, p0), 'rule': rule}
        f_ns = u * M['slot.rate_lo'] / M['namespace.rate_hi']
        return {'value': f_ns, 'formula': 'update_share %.3g x slot rate %.4g / namespace rate %.4g (lower bound)' % (
            u, M['slot.rate_lo'], M['namespace.rate_hi']), 'rule': rule}
    if rule == 'consume_rate_decrease':
        lam, h = M['queue.rate_lo'], M['queue.handler_lo']
        conc = _pv(mech_params, 'consumer_concurrency')
        mu_f = conc / (h + _pv(mech_params, 'delay_ms') / 1000.0)
        rho = min(1.0, mu_f / lam) if lam > 0 else 1.0
        return {'value': 1.0 - rho, 'formula': 'consume-rate decrease 1 - min(1, mu_fault %.4g / lambda %.4g) (pessimistic ends: the '
                'smallest decrease)' % (mu_f, lam), 'rule': rule, 'ratio': rho, 'mu_fault': mu_f}
    if rule == 'queue_growth':
        lam, h = M['queue.rate_lo'], M['queue.handler_hi']
        conc = _pv(mech_params, 'consumer_concurrency')
        mu_f = 0.0 if family == 'F07' else conc / (h + _pv(mech_params, 'delay_ms') / 1000.0)
        g = lam - mu_f
        T = effect_window_s if effect_window_s is not None else math.nan
        return {'value': g * T if g > 0 else 0.0, 'formula': '(lambda %.4g - mu_fault %.4g) x effect window %.4g s' % (lam, mu_f, T),
                'rule': rule, 'net_growth_per_s': g, 'mu_fault': mu_f, 'mu_healthy': conc / h if h > 0 else math.inf}
    raise MechanismError('rule %r' % rule)


def policy_term(e, nominal, baseline):
    """The policy term of the MDE from a minimum_effect entry: value x nominal (mechanism.nominal_effect.*), value x the named
    measured baseline quantity, or the absolute value."""
    if e['form'] == 'absolute':
        return float(e['value'])
    bq = e.get('baseline_quantity') or ''
    if bq.startswith(NOMINAL):
        return None if nominal is None else float(e['value']) * nominal
    return None if baseline is None else float(e['value']) * baseline


def mde(noise, resolution, policy_value=None, collateral=None):
    """MDE = max(noise floor, resolution floor, the policy term[, collateral]); returns the value and the binding term."""
    terms = {'noise_floor': noise, 'resolution_floor': resolution}
    if policy_value is not None:
        terms['policy'] = policy_value
    if collateral is not None:
        terms['collateral'] = collateral
    k = max(terms, key=lambda t: terms[t])
    return {'value': terms[k], 'binding': k, 'terms': terms}
