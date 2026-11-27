"""I4 odys.factory.v2.experiment-contract.v2: the frozen, derived scientific contract of one experiment (single family or compound).

Every experiment-contract.v1 key (contract_builder.build record: contract_id, status, effective, adoption, scope, capacity, schedule,
workload, amplification, power, safety, acceptance, envelope, at_rate, members, v1_reference, verdict, binding, causes, conditions,
provenance, content_sha256) is kept; the v1 sections whose content contract_builder owns stay open objects here. v2 changes:
  lifecycle          {discovery, pre_injection_measurement, derivation, freeze, admission}: each {at, inputs {name: sha256}, by}
                     (admission is null until recorded); the instants never decrease and freeze.at == freeze_at.
  freeze_at          the freeze instant; any injection_at recorded later must follow it (and the admission).
  acceptance         replaces v1's silent passthrough: tolerances {sha256, schema, derivation_sha256, policy_sha256, path?} pins the
                     compiled Q01-shaped record (arena.d9.q01-tolerances.v1-v3 shape, or the generalized v4 of I10) BY SHA; the V1
                     C12 / C13 records are refused as governing input. 1.3: `path` is optional, must be relative (no leading /, no
                     .. segment) and is outside the scientific view, so the same inputs built in two directories have one identity.
                     checks[] state H0 / H1, direction, criterion, the Type I allocation, power at the justified minimum effect
                     (mde_ref into the science policy; value resolved in the metric unit), n_required, the effective-sample-size
                     rule, histogram resolution and the INFEASIBLE / INCONCLUSIVE rules.
  v1_reference       labels only, governing forced false (derived acceptance governs; V1/r3 is never a floor, fallback or veto).
  executor           I5 executor-config.v1 {schema, sha256 = its content_sha256}; 1.1: {schema, sha256: 64 zeros} is a placeholder
                     allowed only while status is DRAFT.
  evaluation         {evaluator_id, version}: the independent evaluator that judges the result (I6).
  members            {compound_spec: I7 ref | null, by_step {step_id: {family, actuator, target, fault_requirements, derivation_input}}}.
  scientific_sha256  sha256 of the scientific view: the record without status, effective, executor, injection_at, lifecycle.admission,
                     acceptance.tolerances.path (1.3), content_sha256 and scientific_sha256. It is the contract identity every other
                     interface pins as contract_sha256; it does not change when the admission or the injection is recorded, nor when
                     the executor config is attached, nor with the directory the tolerances were written to.
1.3 (REVIEW-STATISTICAL-GEN-A M-3 / M-6; optional fields, required from FROZEN on):
  policy_adoption    {policy_sha256, status PROPOSED | ADOPTED, proposal {id (e.g. V2-SC-1-r6-CLASS-B.r3), sha256};
                     optional adoption_record {schema, sha256}, decided_at, decided_by}: the policy the contract is derived under
                     and its adoption. policy_sha256 must equal acceptance.tolerances.policy_sha256. A DRAFT may carry a PROPOSED
                     policy or none; a FROZEN / ADMITTED contract carries an ADOPTED policy with its adoption_record and a
                     decided_at strictly before freeze_at.
  measurement_seal   {sealed_at, stage_sums_sha256 = sha256 of the sealed stage's SHA256SUMS file; optional stage_id,
                     evidence_ids}: the seal of the pre-injection measurement. sealed_at is strictly before freeze_at in every
                     status and not after lifecycle.derivation.at; FROZEN / ADMITTED require it. The seal time, not a caller-
                     declared date, is what proves the measurement prospective.
  Both are pre-freeze facts and are part of the scientific view: adopting a PROPOSED policy gives a new identity (a DRAFT
  identity is never the frozen one).
Guards and dispositions (1.7, A; REVIEW-GEN-F MINOR-6):
  checks[].on_fail   optional REJECT | INCONCLUSIVE (absent = REJECT). 1.8 FIX: INCONCLUSIVE is allowed ONLY on a guard check;
                     a non-guard check with on_fail INCONCLUSIVE is refused, so a contract can never declare an effect or
                     recovery FAIL away.
  checks[].guard     optional bool (absent = false). A guard check compares the episode's OWN pre-injection baseline with the
                     Gate-A distribution of the same world; a departure means the Gate-A was not representative (r6 assumption
                     N-3). Rules: only a `baseline` check (a PRE-INJECTION window) may be a guard; effect, recovery and
                     stationarity checks may not (1.7 amended, D-STAT-2, REVIEW-STATISTICAL-GEN-A r6r4 NEW-1): a recovery or
                     post-recovery guard would turn a genuine non-recovery into INCONCLUSIVE. A guard has on_fail INCONCLUSIVE,
                     and a check on the I10 metric gate_a_departure is a baseline guard with on_fail INCONCLUSIVE.
  Guard precedence   (1.9 FIX, D-STAT-5, REVIEW-STATISTICAL-GEN-A-3b04036-r6r5; supersedes the 1.8 L-1 effect-only rule, under
                     which the disposition false-REJECT rate was uncontrolled, 0.10-0.91): a MEASURED pre-injection guard
                     departure (the guard check FAILs) downgrades EVERY FAIL to MISSING with detail GUARD_DEPARTURE, so the
                     disposition is INCONCLUSIVE; this is consistent with I6 (INCONCLUSIVE needs MISSING and no FAIL). An
                     UNMEASURED guard is MISSING and is never a departure (nothing is downgraded). Rationale: guards are
                     baseline / pre-injection only (D-STAT-2), so a departure is measured BEFORE injection and cannot be caused
                     by the fault; it means the Gate-A did not represent this episode, which invalidates EVERY Gate-A-derived
                     threshold, recovery included. The NEW-1 masking concern was about recovery-window guards, which are
                     forbidden. 1.10 clarification (D-STAT-5a): the downgrade applies ONLY to SCIENTIFIC checks (kind
                     'scientific', roles effect, recovery, post_recovery, baseline, stationarity, pre_injection); INTEGRITY and
                     precondition checks (kinds freeze, identity, lifecycle, seal, binding = tolerances / contract binding,
                     telemetry, window = window integrity) are NEVER downgraded: an integrity FAIL makes the disposition INVALID
                     even with a departure. guard_precedence(rows) / guard_disposition(rows) / contract_rows(c, verdicts) are the
                     reference.
  disposition_rules.inconclusive  optional structured form beside the INFEASIBLE / INCONCLUSIVE prose, every key optional:
                     n_below 'n_required_x_inflation' (INCONCLUSIVE when the observed n is below n_required x
                     n_effective_rule.inflation), max_gap_s (INCONCLUSIVE when a scrape gap in the judged window exceeds max_gap_s
                     seconds), resolution 'bucket_width' (INCONCLUSIVE when the criterion lies within the full bucket widths of the
                     histogram around the estimate, i.e. the bucket resolution cannot decide the comparison).
Multiplicity (1.3, m-4): acceptance.family_wise.method is 'bonferroni' or 'holm'; alpha_allocated {holm_family (the family
name), family_alpha, m, design_alpha = family_alpha / m, rank_rule 'bonferroni' | 'holm_stepdown'}. A check judged against a fixed
per-check threshold at alpha / m is a Bonferroni test (rank_rule 'bonferroni'), which is what the Q01 evaluators apply; it is not
Holm. Under method 'bonferroni' every check's rank_rule is 'bonferroni'; under 'holm' a family may use 'holm_stepdown' (the r-th
smallest p-value of the m checks tested at family_alpha / (m - r + 1)), with one rank_rule per family. holm_stepdown is valid only
where EVERY check of that holm_family is a p-value test: the evaluators (F's Q01 v4) refuse Holm on threshold families. The
interface cannot see a check's test type, so it does not enforce this. Power is computed at design_alpha = family_alpha / m (the
Bonferroni level, which is also the strictest Holm level). What is controlled is stated in acceptance.family_wise.controlled
(CONTROLLED_BONFERRONI, or derivation.CONTROLLED for Holm), never a per-check 5 %.
"""
import copy
import math
import re

from .. import common
from . import _v, compound, metrics

SCHEMA = common.schema('experiment-contract', 2)
V1_SCHEMA = common.schema('experiment-contract')
STATUSES = ('DRAFT', 'FROZEN', 'ADMITTED')
LIFECYCLE = ('discovery', 'pre_injection_measurement', 'derivation', 'freeze', 'admission')
TOLERANCE_SCHEMAS = ('arena.d9.q01-tolerances.v1', 'arena.d9.q01-tolerances.v2', 'arena.d9.q01-tolerances.v3',
                     'arena.d9.q01-tolerances.v4')
# The V1 C12 / C13 Q01 records (derive.Q01_RECORDS): comparative references only, never the governing tolerances (G/H test 1).
V1_RECORD_SHAS = {'ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b': 'C12-Q01-v2',
                  '14e9fc63b7a14891351ab4a1120a393513da08c14e48f4491bd2986dd6de77a5': 'C13-Q01-v3'}
FAMILY_WISE_METHODS = ('holm', 'bonferroni')           # 1.3: was Const('holm')
RANK_RULES = ('bonferroni', 'holm_stepdown')             # 1.3: was free text
POLICY_ADOPTION_STATUSES = ('PROPOSED', 'ADOPTED')
FROZEN_STATUSES = ('FROZEN', 'ADMITTED')
CONTROLLED_BONFERRONI = ('Bonferroni over the m checks of one family: each check is judged at the fixed per-check level design_alpha '
                         '= family_wise.alpha / m, so P(at least one false rejection among the checks whose H0 is true) <= '
                         'family_wise.alpha, for any dependence between the checks. It is not a claim that each check, or each valid '
                         'fault episode, has a family_wise.alpha false-rejection probability: a true-null check is falsely rejected '
                         'with probability at most alpha / m.')
EXECUTOR_PLACEHOLDER_SHA = '0' * 64   # 1.1: executor = {schema, sha256: 64 zeros} is allowed only while status is DRAFT
POST_FREEZE_KEYS = ('status', 'effective', 'executor', 'injection_at', 'content_sha256', 'scientific_sha256')
ROLES = ('effect', 'recovery', 'stationarity', 'baseline')
GUARD_ROLES = ('baseline',)          # 1.7 amended (D-STAT-2): only a pre-injection baseline window may be a guard
ON_FAIL = ('REJECT', 'INCONCLUSIVE')                       # 1.7: checks[].on_fail (absent = REJECT)
GUARD_METRICS = ('gate_a_departure',)                      # 1.7: I10 metrics a check may judge only as a guard
N_UNITS = ('requests', 'windows', 'observations', 'operations', 'messages', 'events', 'seconds')
ESS_METHODS = ('iid', 'integrated_autocorrelation', 'batch_means', 'event')
VERDICTS = ('ADMISSIBLE_CANDIDATE', 'INADMISSIBLE')   # = contract_builder.VERDICTS (tested)
RELATIONSHIPS = ('single', 'independent', 'causal_chain')
KEY_RE = re.compile(r'^[a-z][a-z0-9_]{0,63}$')

STAGE = _v.Obj({'at': _v.Ts(), 'inputs': _v.Map(_v.Sha(), KEY_RE, 1, 64), 'by': _v.Str()},
               {'evidence_ids': _v.List(_v.Str(), 0, 256), 'verdict': _v.Str(_v.NAME_RE), 'detail': _v.Str()})
CHECK = _v.Obj({
    'id': _v.Str(_v.NAME_RE), 'role': _v.Enum(*ROLES), 'member': _v.Nullable(_v.Str(_v.NAME_RE)), 'metric': _v.Str(metrics.NAME_RE),
    'h0': _v.Str(), 'h1': _v.Str(), 'direction': _v.Enum('increase', 'decrease'),
    'criterion': _v.Obj({'op': _v.Enum('>=', '<='), 'value': _v.Num(), 'unit': _v.Str()}),
    'alpha_allocated': _v.Obj({'holm_family': _v.Str(_v.NAME_RE), 'family_alpha': _v.Num(0, 1, True, True), 'm': _v.Int(1, 1000),
                               'design_alpha': _v.Num(0, 1, True, True), 'rank_rule': _v.Enum(*RANK_RULES)}),
    'power': _v.Obj({'target': _v.Num(0, 1, True, True), 'at_mde': _v.Num(0, 1)}),
    'mde_ref': _v.Obj({'policy_sha256': _v.Sha(), 'family': _v.Str(_v.FAMILY_RE), 'metric': _v.Str(metrics.NAME_RE), 'value': _v.Num()}),
    'n_required': _v.Obj({'value': _v.Int(1), 'unit': _v.Enum(*N_UNITS), 'formula': _v.Str()}),
    'n_effective_rule': _v.Obj({'method': _v.Enum(*ESS_METHODS), 'formula': _v.Str(), 'inflation': _v.Num(1)}),
    'histogram_resolution': _v.Obj({'applies': _v.Bool(), 'bounds_s': _v.Nullable(_v.List(_v.Num(0, lo_open=True), 1, 256)),
                                    'halfwidth_at_criterion': _v.Nullable(_v.Num(0)), 'rule': _v.Str()}),
    'disposition_rules': _v.Obj({'INFEASIBLE': _v.Str(), 'INCONCLUSIVE': _v.Str()},
                                {'inconclusive': _v.Obj({}, {'n_below': _v.Const('n_required_x_inflation'),     # 1.7 (MINOR-6)
                                                             'max_gap_s': _v.Num(0, lo_open=True),
                                                             'resolution': _v.Const('bucket_width')})})},
    {'tolerance_ref': _v.Str(), 'notes': _v.Str(), 'on_fail': _v.Enum(*ON_FAIL), 'guard': _v.Bool()})
# 1.10 (D): members.by_step.<id>.planning is a typed object: actuator_params {} (the actuator's parameters) and an optional
# schedule (the I7 member schedule shape); its other keys stay compound.py / D content (open), e.g. signal, separation.
PLANNING = _v.Obj({}, {'actuator_params': _v.Any(dict), 'schedule': compound.SCHEDULE}, open=True)
MEMBER = _v.Obj({'family': _v.Str(_v.FAMILY_RE), 'actuator': _v.Str(_v.NAME_RE),
                 'target': _v.Obj({'service': _v.Str(_v.DNS_RE), 'slot': _v.Nullable(_v.Str(_v.NAME_RE))}),
                 'fault_requirements': _v.Ref(common.schema('fault-requirements')),
                 'derivation_input': _v.Ref(common.schema('derivation-input'))},
                {'planning': PLANNING})
# 1.3 (REVIEW-STATISTICAL-GEN-A M-3 / M-6): the adopted policy and the measurement seal the contract is frozen under.
POLICY_ADOPTION = _v.Obj({'policy_sha256': _v.Sha(), 'status': _v.Enum(*POLICY_ADOPTION_STATUSES),
                          'proposal': _v.Obj({'id': _v.Str(), 'sha256': _v.Sha()})},
                         {'adoption_record': _v.Obj({'schema': _v.Str(), 'sha256': _v.Sha()}), 'decided_at': _v.Ts(),
                          'decided_by': _v.Str()})
MEASUREMENT_SEAL = _v.Obj({'sealed_at': _v.Ts(), 'stage_sums_sha256': _v.Sha()},
                          {'stage_id': _v.Str(), 'evidence_ids': _v.List(_v.Str(), 0, 256)})

REQUIRED = {
    'schema': _v.Const(SCHEMA), 'contract_id': _v.Str(_v.NAME_RE), 'status': _v.Enum(*STATUSES), 'effective': _v.Bool(),
    'adoption': _v.Str(),
    'scope': _v.Obj({'relationship': _v.Enum(*RELATIONSHIPS), 'families': _v.List(_v.Str(_v.FAMILY_RE), 1, 16),
                     'regime': _v.Nullable(_v.Str(_v.NAME_RE)), 'profile_id': _v.Nullable(_v.Str(_v.LID_RE)),
                     'environment_sha256': _v.Nullable(_v.Sha())},
                    {'world_profile': _v.Ref(common.schema('world-profile', 2))}),
    # experiment-contract.v1 sections (contract_builder content; open)
    'capacity': _v.Any(dict), 'schedule': _v.Any(dict), 'workload': _v.Any(dict), 'amplification': _v.Any(dict),
    'power': _v.Any(dict), 'safety': _v.Any(dict), 'envelope': _v.Any(dict), 'at_rate': _v.Nullable(_v.Any(dict)),
    'verdict': _v.Enum(*VERDICTS), 'binding': _v.Nullable(_v.Any(dict)), 'causes': _v.List(_v.Any(dict), 0, 256),
    'conditions': _v.List(_v.Str(), 0, 256), 'provenance': _v.Any(dict),
    # v2
    'lifecycle': _v.Obj({k: (_v.Nullable(STAGE) if k == 'admission' else STAGE) for k in LIFECYCLE}),
    'freeze_at': _v.Ts(),
    'acceptance': _v.Obj({
        'tolerances': _v.Obj({'sha256': _v.Sha(), 'schema': _v.Enum(*TOLERANCE_SCHEMAS), 'derivation_sha256': _v.Sha(),
                              'policy_sha256': _v.Sha()}, {'path': _v.Str()}),
        'metric_catalogue': _v.Ref(metrics.SCHEMA),
        'family_wise': _v.Obj({'method': _v.Enum(*FAMILY_WISE_METHODS), 'alpha': _v.Num(0, 1, True, True), 'controlled': _v.Str()}),
        'checks': _v.List(CHECK, 1, 256)}),
    'v1_reference': _v.Obj({'governing': _v.Const(False), 'source': _v.Str(),
                            'labels': _v.Map(_v.Obj({'value': _v.Scalar(), 'source': _v.Str()}, {'record_sha256': _v.Sha()}))},
                           {'envelope_rule': _v.Nullable(_v.Any(dict))}),
    'executor': _v.Ref(common.schema('executor-config')),
    'evaluation': _v.Obj({'evaluator_id': _v.Str(_v.NAME_RE), 'version': _v.Str(_v.NAME_RE)}, {'source_sha256': _v.Sha()}),
    'members': _v.Obj({'compound_spec': _v.Nullable(_v.Ref(common.schema('compound-spec'))), 'by_step': _v.Map(MEMBER, _v.NAME_RE, 1, 16)}),
    'scientific_sha256': _v.Sha(), 'content_sha256': _v.Sha()}
OPTIONAL = {'injection_at': _v.Ts(), 'notes': _v.List(_v.Str(), 0, 64), 'policy_adoption': POLICY_ADOPTION,
            'measurement_seal': MEASUREMENT_SEAL}
SPEC = _v.Obj(REQUIRED, OPTIONAL)


def scientific_view(rec):
    v = {k: copy.deepcopy(x) for k, x in rec.items() if k not in POST_FREEZE_KEYS}
    if isinstance(v.get('lifecycle'), dict):
        v['lifecycle'].pop('admission', None)
    tol = v.get('acceptance', {}).get('tolerances') if isinstance(v.get('acceptance'), dict) else None
    if isinstance(tol, dict):
        tol.pop('path', None)      # 1.3 (M-10): the tolerances are bound by sha only; the directory is not science
    return v


def scientific_sha256(rec):
    return common.sha256_obj(scientific_view(rec))


def _rules(c, out):
    _v.stamp_rule(c, out)
    if c['scientific_sha256'] != scientific_sha256(c):
        out.append('scientific_sha256: is not the sha256 of the scientific view (contract.scientific_view)')
    if c['executor']['sha256'] == EXECUTOR_PLACEHOLDER_SHA and c['status'] != 'DRAFT':
        out.append('executor.sha256: the 64-zero placeholder is allowed only while status is DRAFT (status %s)' % c['status'])
    lc = c['lifecycle']
    seq = [(k, _v.ts_epoch(lc[k]['at'])) for k in LIFECYCLE if lc[k] is not None]
    for (a, ta), (b, tb) in zip(seq, seq[1:]):
        if tb < ta:
            out.append('lifecycle.%s.at: precedes lifecycle.%s.at (discovery -> measurement -> derivation -> freeze -> admission)' % (b, a))
    fz = _v.ts_epoch(c['freeze_at'])
    if _v.ts_epoch(lc['freeze']['at']) != fz:
        out.append('lifecycle.freeze.at: must equal freeze_at')
    if (c['status'] == 'ADMITTED') != (lc['admission'] is not None):
        out.append('lifecycle.admission: recorded exactly when status is ADMITTED')
    if 'injection_at' in c:
        ti = _v.ts_epoch(c['injection_at'])
        if ti <= fz:
            out.append('injection_at: freeze_at %s must precede injection_at %s' % (c['freeze_at'], c['injection_at']))
        if lc['admission'] is None or ti < _v.ts_epoch(lc['admission']['at']):
            out.append('injection_at: an injection follows a recorded admission')
    acc = c['acceptance']
    tol = acc['tolerances']
    if tol['sha256'] in V1_RECORD_SHAS:
        out.append('acceptance.tolerances.sha256: is the V1 %s record; a V1 record is a comparative reference only, never the governing '
                   'tolerances' % V1_RECORD_SHAS[tol['sha256']])
    if 'path' in tol and (tol['path'].startswith('/') or '..' in tol['path'].split('/')):
        out.append('acceptance.tolerances.path: %r must be a relative path (no leading /, no .. segment)' % tol['path'][:80])
    _adoption_seal_rules(c, fz, out)
    cat = metrics.CATALOGUE
    ids = [k['id'] for k in acc['checks']]
    if len(set(ids)) != len(ids):
        out.append('acceptance.checks: ids must be unique')
    groups = {}
    for i, k in enumerate(acc['checks']):
        at = 'acceptance.checks[%d]' % i
        groups.setdefault(k['alpha_allocated']['holm_family'], []).append((i, k))
        if k['metric'] not in cat:
            out.append('%s.metric: %s is not in the I10 metric catalogue' % (at, k['metric']))
        elif k['histogram_resolution']['applies'] != cat[k['metric']]['histogram']:
            out.append('%s.histogram_resolution.applies: must be %s for %s' % (at, cat[k['metric']]['histogram'], k['metric']))
        hr = k['histogram_resolution']
        if hr['applies'] and (hr['bounds_s'] is None or hr['halfwidth_at_criterion'] is None):
            out.append('%s.histogram_resolution: a histogram metric states its bucket bounds and the half-width at the criterion' % at)
        m = k['mde_ref']
        if m['policy_sha256'] != tol['policy_sha256']:
            out.append('%s.mde_ref.policy_sha256: is not the acceptance.tolerances policy' % at)
        if m['metric'] != k['metric'] or m['family'] not in c['scope']['families']:
            out.append('%s.mde_ref: names the check metric and a family of the contract scope' % at)
        if k['role'] == 'effect':
            if (k['direction'] == 'increase') != (k['criterion']['op'] == '>='):
                out.append('%s.criterion.op: %s contradicts the effect direction %s' % (at, k['criterion']['op'], k['direction']))
            elif (k['direction'] == 'increase' and not m['value'] > k['criterion']['value']) or \
                    (k['direction'] == 'decrease' and not m['value'] < k['criterion']['value']):
                out.append('%s: the minimum effect %g does not lie beyond the criterion %g (unpowerable)' % (at, m['value'], k['criterion']['value']))
        if k['power']['at_mde'] < k['power']['target'] and c['verdict'] != 'INADMISSIBLE':
            out.append('%s.power.at_mde: below the target power; the contract must be INADMISSIBLE (STATISTICAL_POWER)' % at)
        guard, on_fail = k.get('guard', False), k.get('on_fail', 'REJECT')
        if guard and k['role'] not in GUARD_ROLES:
            out.append('%s.guard: a %s check may not be a guard (only %s)' % (at, k['role'], ' / '.join(GUARD_ROLES)))
        if guard and on_fail != 'INCONCLUSIVE':
            out.append('%s.on_fail: a guard check fails INCONCLUSIVE, never %s' % (at, on_fail))
        if not guard and on_fail == 'INCONCLUSIVE':
            out.append('%s.on_fail: INCONCLUSIVE is allowed only on a guard check (role %s: its FAIL may not be declared away)'
                       % (at, k['role']))
        if k['metric'] in GUARD_METRICS and not (k['role'] in GUARD_ROLES and guard and on_fail == 'INCONCLUSIVE'):
            out.append('%s: %s is judged only by a baseline guard with on_fail INCONCLUSIVE' % (at, k['metric']))
        mem = k['member']
        if c['scope']['relationship'] != 'single' and mem not in c['members']['by_step']:
            out.append('%s.member: a compound check names its member step' % at)
        if mem is not None and mem not in c['members']['by_step']:
            out.append('%s.member: %s is not a member step' % (at, mem))
    fwa = acc['family_wise']['alpha']
    method = acc['family_wise']['method']
    for g, ks in sorted(groups.items()):
        rules = sorted({k['alpha_allocated']['rank_rule'] for _, k in ks})
        for i, k in ks:
            rr = k['alpha_allocated']['rank_rule']
            at = 'acceptance.checks[%d].alpha_allocated.rank_rule' % i
            if method == 'bonferroni' and rr != 'bonferroni':
                out.append('%s: family_wise.method bonferroni allows only the bonferroni rank rule, not %s' % (at, rr))
            elif method == 'holm' and len(rules) > 1:
                out.append('%s: Holm family %s mixes rank rules %s (one rank rule per family)' % (at, g, rules))
        for i, k in ks:
            a = k['alpha_allocated']
            at = 'acceptance.checks[%d].alpha_allocated' % i
            if a['m'] != len(ks):
                out.append('%s.m: %d, but Holm family %s has %d checks' % (at, a['m'], g, len(ks)))
            if a['family_alpha'] != fwa:
                out.append('%s.family_alpha: is not acceptance.family_wise.alpha %g' % (at, fwa))
            if not math.isclose(a['design_alpha'], a['family_alpha'] / a['m'], rel_tol=1e-12):
                out.append('%s.design_alpha: must be family_alpha / m (the Bonferroni level; the strictest Holm level)' % at)
    mb = c['members']
    single = c['scope']['relationship'] == 'single'
    if single != (mb['compound_spec'] is None) or (single and len(mb['by_step']) != 1) or (not single and len(mb['by_step']) < 2):
        out.append('members: a single-family contract has one member and no compound_spec; a compound has >= 2 and its I7 spec')
    if sorted(x['family'] for x in mb['by_step'].values()) != sorted(c['scope']['families']):
        out.append('members.by_step: the member families are not scope.families')


def _adoption_seal_rules(c, fz, out):
    """1.3 (M-3 / M-6): the measurement seal precedes the freeze (every status) and the derivation; from FROZEN on the contract
    carries an ADOPTED policy, its adoption record and a decision strictly before the freeze; the policy is the tolerances policy."""
    st, pa, ms = c['status'], c.get('policy_adoption'), c.get('measurement_seal')
    if ms is not None:
        ts = _v.ts_epoch(ms['sealed_at'])
        if not ts < fz:
            out.append('measurement_seal.sealed_at: the measurement seal %s must be strictly before freeze_at %s'
                       % (ms['sealed_at'], c['freeze_at']))
        if ts > _v.ts_epoch(c['lifecycle']['derivation']['at']):
            out.append('measurement_seal.sealed_at: the measurement seal %s follows lifecycle.derivation.at %s'
                       % (ms['sealed_at'], c['lifecycle']['derivation']['at']))
    if pa is not None and pa['policy_sha256'] != c['acceptance']['tolerances']['policy_sha256']:
        out.append('policy_adoption.policy_sha256: is not acceptance.tolerances.policy_sha256')
    if st not in FROZEN_STATUSES:
        return
    if pa is None:
        out.append('policy_adoption: a FROZEN / ADMITTED contract records the policy adoption it is frozen under (status %s)' % st)
    if ms is None:
        out.append('measurement_seal: a FROZEN / ADMITTED contract records the seal of its pre-injection measurement (status %s)' % st)
    if pa is None:
        return
    if pa['status'] != 'ADOPTED':
        out.append('policy_adoption.status: a FROZEN / ADMITTED contract is frozen under an ADOPTED policy, not %s (status %s)'
                   % (pa['status'], st))
    if 'adoption_record' not in pa:
        out.append('policy_adoption.adoption_record: a FROZEN / ADMITTED contract names the adoption record of its policy (status %s)' % st)
    if 'decided_at' not in pa:
        out.append('policy_adoption.decided_at: a FROZEN / ADMITTED contract records when its policy was adopted (status %s)' % st)
    elif not _v.ts_epoch(pa['decided_at']) < fz:
        out.append('policy_adoption.decided_at: the adoption %s must be strictly before freeze_at %s' % (pa['decided_at'], c['freeze_at']))


def validate(obj):
    return _v.run(SPEC, obj, _rules)


GUARD_DEPARTURE = 'GUARD_DEPARTURE'
# 1.10 (D-STAT-5a): which rows a guard departure may downgrade.
SCIENTIFIC_ROLES = ('effect', 'recovery', 'post_recovery', 'baseline', 'stationarity', 'pre_injection')
INTEGRITY_KINDS = ('freeze', 'identity', 'lifecycle', 'seal', 'binding', 'telemetry', 'window')
ROW_KINDS = ('scientific',) + INTEGRITY_KINDS


def contract_rows(c, verdicts, integrity=None):
    """Rows for guard_precedence: one per contract check {id, kind 'scientific', role, guard, verdict} (verdicts {check id:
    PASS | FAIL | MISSING}) plus the evaluator's integrity / precondition rows integrity {id: (kind, verdict)}."""
    rows = [{'id': k['id'], 'kind': 'scientific', 'role': k['role'], 'guard': k.get('guard', False), 'verdict': verdicts[k['id']]}
            for k in c['acceptance']['checks'] if k['id'] in verdicts]
    rows += [{'id': i, 'kind': kind, 'role': None, 'guard': False, 'verdict': v} for i, (kind, v) in sorted((integrity or {}).items())]
    return rows


def guard_precedence(rows):
    """1.9 / 1.10 reference: rows [{id, kind, role, guard, verdict}] -> {id: (verdict, detail)}. A MEASURED departure (a
    scientific guard row FAILs) turns every SCIENTIFIC FAIL (kind 'scientific', role in SCIENTIFIC_ROLES) into (MISSING,
    GUARD_DEPARTURE); integrity / precondition rows (INTEGRITY_KINDS) are never downgraded; an unmeasured (MISSING) guard changes
    nothing."""
    for r in rows:
        if r['kind'] not in ROW_KINDS or (r['kind'] == 'scientific' and r['role'] not in SCIENTIFIC_ROLES):
            raise ValueError('row %s: kind %r / role %r is not a known check kind' % (r['id'], r['kind'], r.get('role')))
    departed = any(r.get('guard') and r['kind'] == 'scientific' and r['verdict'] == 'FAIL' for r in rows)
    return {r['id']: (('MISSING', GUARD_DEPARTURE) if departed and r['kind'] == 'scientific' and r['verdict'] == 'FAIL'
                      else (r['verdict'], None)) for r in rows}


def guard_disposition(rows):
    """The I6 disposition after guard_precedence: INVALID on any integrity FAIL (never downgraded), else REJECT on any FAIL,
    else INCONCLUSIVE on any MISSING, else TRAINABLE (driver / evaluator agreement is the evaluator's)."""
    out = guard_precedence(rows)
    if any(r['kind'] in INTEGRITY_KINDS and out[r['id']][0] == 'FAIL' for r in rows):
        return 'INVALID'
    vs = [v for v, _ in out.values()]
    return 'REJECT' if 'FAIL' in vs else 'INCONCLUSIVE' if 'MISSING' in vs else 'TRAINABLE'


def _check(cid, metric, direction, op, crit, unit, mde, at_mde, n, formula, m=2):
    return {'id': cid, 'role': 'effect', 'member': None, 'metric': metric, 'direction': direction,
            'h0': 'the fault leaves %s at or %s the criterion %g' % (metric, 'below' if op == '>=' else 'above', crit),
            'h1': '%s passes the criterion %g (%s)' % (metric, crit, direction),
            'criterion': {'op': op, 'value': crit, 'unit': unit},
            'alpha_allocated': {'holm_family': 'episode', 'family_alpha': 0.05, 'm': m, 'design_alpha': 0.05 / m,
                                'rank_rule': 'bonferroni'},
            'power': {'target': 0.8, 'at_mde': at_mde},
            'mde_ref': {'policy_sha256': _policy_sha(), 'family': 'F04', 'metric': metric, 'value': mde},
            'n_required': {'value': n, 'unit': 'operations', 'formula': formula},
            'n_effective_rule': {'method': 'integrated_autocorrelation', 'formula': 'n_eff = n / (1 + 2 sum rho_k) (initial positive '
                                 'sequence on the measured healthy per-window counts)', 'inflation': 1.4},
            'histogram_resolution': {'applies': False, 'bounds_s': None, 'halfwidth_at_criterion': None,
                                     'rule': 'counter statistic: no histogram resolution term'},
            'disposition_rules': {'INFEASIBLE': 'refuse before the run when no observation window within the class-S bounds reaches '
                                                'n_required x inflation at the measured slot op rate',
                                  'INCONCLUSIVE': 'after the run, when the judged window holds fewer than n_required x inflation '
                                                  'operations or a telemetry gap exceeds the tolerance'}}


def _guard_check():
    """1.7 example guard: the episode's own pre-injection baseline against the Gate-A distribution (r6 N-3)."""
    k = _check('F04-GATE-A-GUARD', 'gate_a_departure', 'increase', '<=', 2.0, 'dimensionless', 3.0, 0.82, 12,
               'n >= blocks for the two-sample departure at a = design_alpha (between-segment variance included)', m=1)
    k.update(role='baseline', guard=True, on_fail='INCONCLUSIVE',
             h0='the episode pre-injection slot op rate is drawn from the Gate-A distribution of the same world',
             h1='the episode pre-injection slot op rate departs from Gate-A (Gate-A not representative, r6 N-3)')
    k['alpha_allocated'].update(holm_family='guard')
    k['n_required']['unit'] = 'windows'
    k['n_effective_rule'] = {'method': 'batch_means', 'formula': 'effective blocks = windows / batch length (integrated '
                             'autocorrelation of the per-window statistic)', 'inflation': 1.2}
    k['disposition_rules'] = {'INFEASIBLE': 'refuse before the run when the Gate-A stage has fewer than n_required windows',
                              'INCONCLUSIVE': 'a measured departure downgrades every FAIL to MISSING (GUARD_DEPARTURE): '
                                              'INCONCLUSIVE; too few baseline windows: the guard is MISSING, never a departure',
                              'inconclusive': {'n_below': 'n_required_x_inflation', 'max_gap_s': 15}}
    return k


def _policy_sha():
    from . import derivation
    return derivation.example_policy()['content_sha256']


PROPOSAL = {'id': 'V2-SC-1-r6-CLASS-B.r3', 'sha256': '6' * 64}          # illustrative proposal sha
SYNTHETIC_ADOPTION_RECORD_SHA = 'e' * 64                                 # SYNTHETIC: no real adoption record or approval
SYNTHETIC_NOTE = ('SYNTHETIC EXAMPLE (iface 1.3): the ADOPTED policy, its adoption record sha, decided_at and decided_by are '
                  'illustrative only; no real approval or adoption is implied.')


def _example_body():
    """The science shared by the DRAFT and the FROZEN example (no status, executor, admission or policy_adoption)."""
    from . import derivation, fault, world
    wp, wm, fr, di = world.example_profile(), world.example_measurement(), fault.example(), derivation.example_input()
    pol = derivation.example_policy()
    checks = [_check('F04-SLOT-OP-RATE', 'slot_op_rate_ratio', 'decrease', '<=', 0.8, 'ratio', 0.6, 0.86, 240,
                     'n >= phi (s0^2 + s1^2) ((z_{1-a} + z_{1-b}) / (c - mde))^2 at a = design_alpha'),
              _check('F04-LOCK-TIMEOUT', 'slot_lock_timeout_rate', 'increase', '>=', 0.05, 'per_s', 0.2, 0.91, 180,
                     'Poisson: n >= ((z_{1-a} sqrt(c) + z_{1-b} sqrt(mde)) / (mde - c))^2 x window at a = design_alpha')]
    # 1.7: the structured INCONCLUSIVE conditions on the slot op rate check
    checks[0]['disposition_rules']['inconclusive'] = {'n_below': 'n_required_x_inflation', 'max_gap_s': 15}
    checks.append(_guard_check())
    return {
        'schema': SCHEMA, 'contract_id': 'small-sparse-s4711.F04.c1', 'status': 'DRAFT', 'effective': False,
        'adoption': 'requires independent review and the operator authority named by the V2 delegation; never automatic',
        'scope': {'relationship': 'single', 'families': ['F04'], 'regime': 'small_sparse', 'profile_id': 'small-sparse',
                  'environment_sha256': None, 'world_profile': _v.ref(wp)},
        'capacity': {}, 'schedule': {'steps': [{'step_id': 'm1', 'family': 'F04', 'offset_s': 420, 'ttl_s': 180}]}, 'workload': {},
        'amplification': {}, 'power': {'alpha': 0.05, 'power': 0.8}, 'safety': {}, 'envelope': {}, 'at_rate': None,
        'verdict': 'ADMISSIBLE_CANDIDATE', 'binding': None, 'causes': [], 'conditions': [], 'provenance': {},
        'lifecycle': {
            'discovery': {'at': '2026-11-04T08:30:00Z', 'inputs': {'world_profile_sha256': wp['content_sha256']},
                          'by': 'ops/factory/v2/world_planner.py'},
            'pre_injection_measurement': {'at': wm['measured_at'], 'inputs': {'world_measurement_sha256': wm['content_sha256'],
                                                                             'stage_sha256sums_sha256': wm['stage']['sha256sums_sha256']},
                                          'by': 'ops/factory/v2/measure_export.py', 'evidence_ids': [s['evidence_id'] for s in wm['segments']]},
            'derivation': {'at': '2026-11-04T09:45:00Z', 'inputs': {'derivation_input_sha256': di['content_sha256'],
                                                                   'fault_requirements_sha256': fr['content_sha256'],
                                                                   'science_policy_sha256': pol['content_sha256']},
                           'by': 'ops/factory/v2/acceptance.py'},
            'freeze': {'at': '2026-11-04T10:00:00Z', 'inputs': {'tolerances_sha256': '8' * 64, 'derivation_sha256': '9' * 64},
                       'by': 'ops/factory/v2/tools/contract_cli.py'},
            'admission': None},
        'freeze_at': '2026-11-04T10:00:00Z',
        'measurement_seal': {'sealed_at': wm['stage']['sealed_at'], 'stage_sums_sha256': wm['stage']['sha256sums_sha256'],
                             'stage_id': wm['stage']['path'], 'evidence_ids': [s['evidence_id'] for s in wm['segments']]},
        'acceptance': {'tolerances': {'path': 'contracts/small-sparse-s4711.F04.c1/Q01-TOLERANCES.json', 'sha256': '8' * 64,
                                      'schema': 'arena.d9.q01-tolerances.v4', 'derivation_sha256': '9' * 64,
                                      'policy_sha256': pol['content_sha256']},
                       'metric_catalogue': _v.ref(metrics.example()),
                       'family_wise': {'method': 'bonferroni', 'alpha': 0.05, 'controlled': CONTROLLED_BONFERRONI},
                       'checks': checks},
        'v1_reference': {'governing': False, 'source': 'V1 r3 criteria, comparison labels only (V2-SC-1 r6: derived acceptance governs)',
                         'labels': {'F04-SLOT-OP-RATE': {'value': None, 'source': 'no V1 Q01 record binds F04 (never qualified)'}},
                         'envelope_rule': None},
        'evaluation': {'evaluator_id': 'odys-v2-independent-evaluator', 'version': '1'},
        'members': {'compound_spec': None, 'by_step': {'m1': {
            'family': 'F04', 'actuator': 'F-PG-LOCK-CONTENTION', 'target': {'service': 'svc-orders', 'slot': 'pg-main'},
            'fault_requirements': _v.ref(fr), 'derivation_input': _v.ref(di),
            'planning': {'actuator_params': {'lock_hold_s': 180, 'contention_rows': 1},                       # 1.10 (D)
                         'schedule': {'at_s': 420, 'duration_s': 180, 'clear': 'by_end'}}}}}}


def _draft_body():
    b = _example_body()
    b['policy_adoption'] = {'policy_sha256': b['acceptance']['tolerances']['policy_sha256'], 'status': 'PROPOSED',
                            'proposal': dict(PROPOSAL)}
    b['executor'] = {'schema': common.schema('executor-config'), 'sha256': EXECUTOR_PLACEHOLDER_SHA}
    return b


def _frozen_body():
    b = _example_body()
    b['status'] = 'FROZEN'
    b['acceptance']['tolerances'].pop('path')        # optional (1.3); outside the scientific view either way
    b['policy_adoption'] = {'policy_sha256': b['acceptance']['tolerances']['policy_sha256'], 'status': 'ADOPTED',
                            'proposal': dict(PROPOSAL),
                            'adoption_record': {'schema': 'odys.factory.v2.policy-adoption.SYNTHETIC-EXAMPLE',
                                                'sha256': SYNTHETIC_ADOPTION_RECORD_SHA},
                            'decided_at': '2026-11-04T09:40:00Z', 'decided_by': 'SYNTHETIC EXAMPLE: no real approver'}
    b['notes'] = [SYNTHETIC_NOTE]
    return b


def example_scientific_sha256():
    """The identity the downstream examples (I5 / I6 / I8 / I9) pin: the SYNTHETIC FROZEN example's."""
    return scientific_sha256(_frozen_body())


def example():
    """The canonical I4 example: a DRAFT under a PROPOSED policy, with the 1.1 executor placeholder (no executor config is compiled
    before the freeze)."""
    body = _draft_body()
    body['scientific_sha256'] = scientific_sha256(body)
    return common.stamp(body)


def example_frozen():
    """SYNTHETIC FROZEN example satisfying every rule (ADOPTED policy with a synthetic adoption record sha; no real approval)."""
    from . import executor
    body = _frozen_body()
    body['scientific_sha256'] = scientific_sha256(body)
    body['executor'] = _v.ref(executor.example(body['scientific_sha256']))
    return common.stamp(body)


EXAMPLES = {SCHEMA: example}
EXTRA_EXAMPLES = {'experiment-contract.v2.FROZEN-SYNTHETIC.json': example_frozen}   # examples/<file>, beside the canonical one
SPECS = {SCHEMA: SPEC}
