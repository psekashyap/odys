"""I3 odys.factory.v2.science-policy.v1 + odys.factory.v2.derivation-input.v1.

science-policy.v1 is the adopted statistical policy every derived contract is computed under (V2-SC-1 r6, "derived acceptance
governs"). It has NO defaults and takes none from V1: alpha, power, the family-wise rule and every minimum effect are stated in the
record, and `v1_defaults_used` is forced false. Fields:
  alpha                 the per-check significance ceiling (a family with one check is tested at it)
  power                 the power required at the minimum effect, per check
  family_wise           {method: 'holm', alpha, family: 'episode', controlled}: Holm step-down over the checks of one episode.
                        `controlled` states exactly what is controlled (the probability of at least one false rejection among the
                        episode's checks whose H0 is true is <= alpha); it does NOT claim each check has a 5 % false-rejection rate.
  precision             derive.py science.precision targets {halfwidth_frac_of_criterion, sd_rel}
  minimum_effect        {family: {metric (I10): entry}}; entry.value is the metric's value at the minimum effect of interest (a delta
                        for *_delta metrics, the ratio for *_ratio metrics), either absolute (unit = the metric's unit) or
                        relative_to_baseline (unit fraction_of_baseline, times the measured `baseline_quantity`). Each carries a
                        justification {mechanism, baseline_basis, formula, evidence_ids} grounded in the mechanism and the measured
                        baseline (never a PASS/FAIL statistic), direction, unit, provenance DECLARED | MEASURED, declared_at / _by.

1.1 optional fields: attenuation {value in (0, 1], justification} (the factor the planned effect is multiplied by before power is
computed), count_assurance {level} (the probability with which a judged window must reach its n_required count) and
telemetry_alpha (the false-alarm level of telemetry-completeness checks, outside the Holm family of the scientific checks).

derivation-input.v1 is everything derive() consumes for ONE family (or one compound member), by sha-pinned reference: the I1 world
profile and measurement, the I2 fault requirements, the science policy, the safety policy, plus derive.py's provenance-carrying
mechanism_params / capacity numbers and the freeze instant. Every dated input precedes freeze_at; the target episode's onset (when
known) follows it.
"""
import re

from .. import common
from . import _v, metrics

POLICY_SCHEMA = common.schema('science-policy')
INPUT_SCHEMA = common.schema('derivation-input')
SCHEMA = POLICY_SCHEMA
SAFETY_POLICY_SCHEMA = common.schema('safety-policy')
MODES = ('PROSPECTIVE', 'RETROSPECTIVE_V1_REPLAY')   # = derive.MODES (tested)
FORMS = ('absolute', 'relative_to_baseline')
PKEY_RE = re.compile(r'^[a-z][a-z0-9_]{0,63}$')

MDE = _v.Obj({'form': _v.Enum(*FORMS), 'value': _v.Num(0, lo_open=True), 'unit': _v.Enum(*(metrics.UNITS + ('fraction_of_baseline',))),
              'direction': _v.Enum('increase', 'decrease'),
              'justification': _v.Obj({'mechanism': _v.Str(), 'baseline_basis': _v.Str(), 'formula': _v.Str(),
                                       'evidence_ids': _v.List(_v.Str(), 0, 64)}),
              'provenance': _v.Enum('DECLARED', 'MEASURED'), 'declared_at': _v.Ts(), 'declared_by': _v.Str()},
             {'baseline_quantity': _v.Str(_v.NAME_RE)})
POLICY_REQUIRED = {
    'schema': _v.Const(POLICY_SCHEMA), 'policy_id': _v.Str(_v.LID_RE), 'version': _v.Int(1),
    'status': _v.Enum('DRAFT', 'PROPOSED', 'ADOPTED'), 'declared_at': _v.Ts(), 'declared_by': _v.Str(),
    'alpha': _v.Num(0, 1, True, True), 'power': _v.Num(0, 1, True, True),
    'family_wise': _v.Obj({'method': _v.Const('holm'), 'alpha': _v.Num(0, 1, True, True), 'family': _v.Const('episode'),
                           'controlled': _v.Str()}),
    'precision': _v.Obj({'halfwidth_frac_of_criterion': _v.Num(0, 1, True), 'sd_rel': _v.Num(0, 1, True)}),
    'minimum_effect': _v.Map(_v.Map(MDE, metrics.NAME_RE, 1), _v.FAMILY_RE, 1),
    'metric_catalogue': _v.Ref(metrics.SCHEMA), 'v1_defaults_used': _v.Const(False), 'content_sha256': _v.Sha()}
POLICY_OPTIONAL = {'adoption': _v.Obj({'ref': _v.Str(), 'decided_at': _v.Ts(), 'decided_by': _v.Str()}),
                   'notes': _v.List(_v.Str(), 0, 64),
                   # 1.1 (optional, additive)
                   'attenuation': _v.Obj({'value': _v.Num(0, 1, lo_open=True), 'justification': _v.Str()}),
                   'count_assurance': _v.Obj({'level': _v.Num(0, 1, True, True)}),
                   'telemetry_alpha': _v.Num(0, 1, True, True)}
POLICY_SPEC = _v.Obj(POLICY_REQUIRED, POLICY_OPTIONAL)

DATED = _v.PNum()
INPUT_REQUIRED = {
    'schema': _v.Const(INPUT_SCHEMA), 'derivation_id': _v.Str(_v.NAME_RE), 'mode': _v.Enum(*MODES), 'family': _v.Str(_v.FAMILY_RE),
    'freeze_at': _v.Ts(),
    'target_episode': _v.Obj({'episode_id': _v.Str(_v.NAME_RE), 'onset_at': _v.Nullable(_v.Ts())}),
    'world_profile': _v.Ref(common.schema('world-profile', 2)), 'world_measurement': _v.Ref(common.schema('world-measurement')),
    'fault_requirements': _v.Ref(common.schema('fault-requirements')), 'science_policy': _v.Ref(POLICY_SCHEMA),
    'safety_policy': _v.Ref(SAFETY_POLICY_SCHEMA),
    'mechanism_params': _v.Map(DATED, PKEY_RE), 'capacity': _v.Map(DATED, PKEY_RE),
    'produced_at': _v.Ts(), 'producer': _v.Str(), 'content_sha256': _v.Sha()}
INPUT_OPTIONAL = {'member': _v.Obj({'step_id': _v.Str(_v.NAME_RE), 'compound_spec': _v.Ref(common.schema('compound-spec'))}),
                  'v1_reference': _v.Obj({'governing': _v.Const(False), 'record': _v.Obj({'path': _v.Str(), 'sha256': _v.Sha()}),
                                          'note': _v.Str()}),
                  'notes': _v.List(_v.Str(), 0, 64)}
INPUT_SPEC = _v.Obj(INPUT_REQUIRED, INPUT_OPTIONAL)
REQUIRED, OPTIONAL, SPEC = POLICY_REQUIRED, POLICY_OPTIONAL, POLICY_SPEC

CONTROLLED = ('Holm step-down over the m checks of one episode: P(at least one false rejection among the checks whose H0 is true) '
              '<= family_wise.alpha, for any configuration of true and false nulls. It is not a claim that each check, or each valid '
              'fault episode, has a family_wise.alpha false-rejection probability: a single check is tested at between alpha/m and '
              'alpha depending on its p-value rank.')


def _policy_rules(p, out):
    _v.stamp_rule(p, out)
    if p['family_wise']['alpha'] > p['alpha']:
        out.append('family_wise.alpha: the episode budget may not exceed the per-check ceiling alpha')
    cat = metrics.CATALOGUE
    t_decl = _v.ts_epoch(p['declared_at'])
    for fam, per in sorted(p['minimum_effect'].items()):
        for m, e in sorted(per.items()):
            at = 'minimum_effect.%s.%s' % (fam, m)
            if m not in cat:
                out.append('%s: %s is not in the I10 metric catalogue' % (at, m))
                continue
            if fam not in cat[m]['families']:
                out.append('%s: the catalogue does not list %s for %s' % (at, fam, m))
            if e['form'] == 'relative_to_baseline':
                if e['unit'] != 'fraction_of_baseline' or not e.get('baseline_quantity'):
                    out.append('%s: a relative_to_baseline effect has unit fraction_of_baseline and names its baseline_quantity' % at)
            elif e['unit'] != cat[m]['unit'] or 'baseline_quantity' in e:
                out.append('%s: an absolute effect is in the metric unit %s and names no baseline_quantity' % (at, cat[m]['unit']))
            if _v.ts_epoch(e['declared_at']) > t_decl:
                out.append('%s.declared_at: after the policy declared_at' % at)
    if p['status'] == 'ADOPTED' and 'adoption' not in p:
        out.append('adoption: an ADOPTED policy records its adoption {ref, decided_at, decided_by}')


def _input_rules(d, out):
    _v.stamp_rule(d, out)
    fz = _v.ts_epoch(d['freeze_at'])
    if _v.ts_epoch(d['produced_at']) > fz:
        out.append('produced_at: the derivation input is assembled no later than freeze_at')
    on = d['target_episode']['onset_at']
    if on is not None and _v.ts_epoch(on) <= fz:
        out.append('target_episode.onset_at: the injection follows freeze_at')
    for grp in ('mechanism_params', 'capacity'):
        for k, p in sorted(d[grp].items()):
            if 'at' not in p and 'evidence_id' not in p:
                out.append('%s.%s: needs a time (at) or an evidence_id (derive.check_prospective)' % (grp, k))
            elif 'at' in p and _v.ts_epoch(p['at']) >= fz:
                out.append('%s.%s.at: dated at or after freeze_at' % (grp, k))
    if d['mode'] == 'PROSPECTIVE' and 'v1_reference' in d and 'record' not in d['v1_reference']:
        out.append('v1_reference.record: a v1 reference names its record')


def validate_policy(obj):
    return _v.run(POLICY_SPEC, obj, _policy_rules)


def validate_input(obj):
    return _v.run(INPUT_SPEC, obj, _input_rules)


def validate(obj):
    if isinstance(obj, dict) and obj.get('schema') == INPUT_SCHEMA:
        return validate_input(obj)
    return validate_policy(obj)


def example_policy():
    by = 'ODYS science workstream A (EXAMPLE: illustrative values, not an adopted policy)'
    at = '2026-11-04T08:00:00Z'

    def e(form, value, unit, direction, mech, basis, formula, **kw):
        r = {'form': form, 'value': value, 'unit': unit, 'direction': direction, 'provenance': 'DECLARED', 'declared_at': at,
             'declared_by': by, 'justification': {'mechanism': mech, 'baseline_basis': basis, 'formula': formula, 'evidence_ids': []}}
        r.update(kw)
        return r
    rec = {'schema': POLICY_SCHEMA, 'policy_id': 'example-science-policy', 'version': 1, 'status': 'DRAFT', 'declared_at': at,
           'declared_by': by, 'alpha': 0.05, 'power': 0.8,
           'family_wise': {'method': 'holm', 'alpha': 0.05, 'family': 'episode', 'controlled': CONTROLLED},
           'precision': {'halfwidth_frac_of_criterion': 0.5, 'sd_rel': 0.5},
           'minimum_effect': {
               'F02': {'target_http_p95_delta_s': e(
                   'relative_to_baseline', 0.5, 'fraction_of_baseline', 'increase',
                   'every target request is delayed by latency_ms, so the target p95 rises by about latency_ms',
                   'the measured healthy target p95 of the same world (I1 latency.target)',
                   'mde_s = 0.5 * p95_baseline_s (an increase a caller-facing SLO at 1.5 x baseline would notice)',
                   baseline_quantity='target.p95')},
               'F04': {'slot_op_rate_ratio': e(
                   'absolute', 0.6, 'ratio', 'decrease',
                   'row locks on the contention row stall slot operations until lock_timeout_ms',
                   'the measured healthy slot op rate (I1 slot.ops) and its dispersion',
                   'ratio_at_mde = 0.6: a 40 % loss of slot throughput'),
                       'slot_lock_timeout_rate': e(
                   'absolute', 0.2, 'per_s', 'increase',
                   'operations queued behind the held row lock fail with SQLSTATE 55P03 once lock_timeout_ms elapses',
                   'the measured healthy slot timeout rate (I1 slot ops by outcome; about 0 per s in a healthy world)',
                   'rate_at_mde = 0.2 / s: one in five seconds of slot traffic refused at the lock timeout')},
               'F06': {'target_non2xx_ratio_delta': e(
                   'absolute', 0.3, 'ratio', 'increase',
                   'the bad image variant answers non-2xx on the target',
                   'the measured healthy target non-2xx ratio p0 (Jeffreys point, I1 target.errors / requests)',
                   'delta_at_mde = 0.3 above p0')}},
           'metric_catalogue': _v.ref(metrics.example()), 'v1_defaults_used': False,
           'attenuation': {'value': 0.8, 'justification': 'a namespace-level signal of a single-target fault is diluted by the '
                                                          "target's measured share of namespace requests; the planned effect is "
                                                          'multiplied by this factor before power is computed'},
           'count_assurance': {'level': 0.95}, 'telemetry_alpha': 0.01}
    return common.stamp(rec)


def example_input():
    from . import fault, world
    rec = {'schema': INPUT_SCHEMA, 'derivation_id': 'small-sparse-s4711.F04.d1', 'mode': 'PROSPECTIVE', 'family': 'F04',
           'freeze_at': '2026-11-04T10:00:00Z', 'target_episode': {'episode_id': 'ep-0123456789abcdef0123', 'onset_at': None},
           'world_profile': _v.ref(world.example_profile()), 'world_measurement': _v.ref(world.example_measurement()),
           'fault_requirements': _v.ref(fault.example()), 'science_policy': _v.ref(example_policy()),
           'safety_policy': {'schema': SAFETY_POLICY_SCHEMA, 'sha256': '7' * 64, 'id': 'kind-arena-day9-class-s'},
           'mechanism_params': {'lock_timeout_ms': {'value': 500, 'provenance': 'DECLARED', 'source': 'world_overrides lock_timeouts',
                                                    'at': '2026-11-04T09:00:00Z'},
                                'fault_duration_s': {'value': 180, 'provenance': 'DECLARED', 'source': 'contract schedule ttl_s',
                                                     'at': '2026-11-04T09:00:00Z'}},
           'capacity': {'internal_ceiling_rps': {'value': 300.0, 'provenance': 'V1_REFERENCE',
                                                 'source': 'guard v4 internal ceiling (class S)', 'evidence_id': 'guardbridge.go Ceilings'}},
           'produced_at': '2026-11-04T09:30:00Z', 'producer': 'ops/factory/v2/tools/contract_cli.py'}
    return common.stamp(rec)


example = example_policy
EXAMPLES = {POLICY_SCHEMA: example_policy, INPUT_SCHEMA: example_input}
SPECS = {POLICY_SCHEMA: POLICY_SPEC, INPUT_SCHEMA: INPUT_SPEC}
