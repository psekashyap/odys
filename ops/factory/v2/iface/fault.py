"""I2 odys.factory.v2.fault-requirements.v1: what one fault family needs from, and observes in, one world (I1).

Built on families.FAMILIES (name, actuator, requires, telemetry, remediation class) and smoke/adapters.FamilyAdapter (target_kind,
remediation {action, execute, reason}, queue_admission {rules}, provider_opt_in {actuator, qualify_operator}, restart_review,
authority / authority_sha256) and derive.MECHANISMS (moves {metric: direction}, added_latency_param / delay_param).

produced_at is required (RFC 3339 Z) and may equal the world profile's produced_at (1.1 clarification). 1.1 adds the optional
derivation {method, inputs [refs], formula}, compound_roles_allowed (['A'] | ['B'] | ['A', 'B'] | ['any']; absent = ['any']) and
effect_window_s (the per-member effect window of a remediated member, seconds). compound_roles_allowed is confirmed in 1.2
(unchanged). 1.2 adds the optional measures [{id, role effect|recovery, metric (I10), direction, window, definition, params}],
safety_screens [{id, class, enforced_at, description, metric, limit, ref}] (an AUTHORIZATION screen is enforced at the LIVE_GATE)
and contract_bounds {name: {lo, hi, unit, class (contract_builder.CLASSES), detail}} (bounds the family adds to the contract
envelope, as contract_builder policy.extra_bounds).

1.10 (D): compound_roles_allowed takes role labels A-Z (one capital letter per compound member role, so an N >= 3 compound
names roles A, B, C, ...), distinct, or exactly ['any'] (absent = ['any']); the 1.1 values ['A'], ['B'], ['A', 'B'] keep their
meaning. 1.10 (C-F07) adds the optional v1_reference {governing: false (forced), note, record {schema, sha256}?}: a V1 value or
record the family is compared against, a comparison label only, never a floor, fallback or veto.

1.11 (REVIEW-GEN-C-ea36232 MAJOR-2) mechanism.params evidence: a parameter's `evidence_id` is EXACTLY one I1 segment
evidence_id, the `<stage>#<phase>` id the exporter writes (at most one '#', followed by a plain phase word). No selector
suffix (`<seg> slots[...]`, `#gate_a.<k>`), no comma list, no whitespace: consumers (A's check_inputs) match evidence_id exactly
against the segment ids. A value read from a sub-series of that segment names it in the optional `evidence_key`, a selector
such as slots["svc/slot"], services["svc"], gate_a.crash_to_ready_s or gate_a.per_service["svc"].undo_s; evidence_key needs
an evidence_id and provenance MEASURED. A parameter derived from several segments lists them in the optional `evidence_ids`
(one exact segment id each, unique) instead of a comma list; with both, evidence_id is one of evidence_ids.

1.4 adds the refusal class POLICY: a science-policy entry the family requires (an I3 minimum_effect entry for its metric, or
another policy field it needs) is missing or invalid. It is distinct from STATISTICAL_POWER, which refuses under a valid policy
because the world cannot reach the required power at the policy's minimum effect.

A family either states its requirements (status REQUIREMENTS: eligible targets, observable signals with I10 metric names, the
mechanism and its parameters, the remediation class, quiescence needs) or refuses with a quantified reason (status REFUSED). An
operator hold never refuses here: holds are listed with enforced_at AUTHORIZATION and enforced at the live gate (plan C1).
"""
import re

from .. import common
from . import _v, metrics

SCHEMA = common.schema('fault-requirements')
STATUSES = ('REQUIREMENTS', 'REFUSED')
REFUSAL_CLASSES = ('TOPOLOGY', 'CAPACITY', 'SAFETY_CEILING', 'STATISTICAL_POWER', 'EXECUTOR', 'MECHANISM', 'TELEMETRY',
                   'POLICY')   # 1.4: POLICY = a required science-policy entry is missing or invalid (not STATISTICAL_POWER)
REMEDIATION_CLASSES = ('platform_self_heal', 'restart_workload', 'rollout_undo', 'none')   # families.FAMILIES remediation values
SIGNAL_ROLES = ('effect', 'recovery', 'mechanism', 'quiescence')
DIRECTIONS = ('increase', 'decrease')
# 1.11: an exact I1 segment id (`<stage>#<phase>`), and an evidence_key selector into that segment
SEGMENT_ID_RE = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._:/+-]{0,255}(#[a-z][a-z0-9_]{0,63})?$')
EVIDENCE_KEY_RE = re.compile(r'^[a-z][a-z0-9_]*(\["[^"\[\],\s]+"\]|\.[a-z][a-z0-9_]*)*$')
PARAM = _v.Obj({'value': _v.Any(int, float), 'provenance': _v.Enum(*_v.PROVENANCES), 'source': _v.Str()},
               {'at': _v.Ts(), 'evidence_id': _v.Str(), 'n': _v.Num(0), 'ci': _v.List(_v.Any(int, float), 2, 2), 'unit': _v.Str(),
                'evidence_key': _v.Str(EVIDENCE_KEY_RE), 'evidence_ids': _v.List(_v.Str(), 1, 64)})      # 1.11
COMPOUND_ROLES = ('A', 'B', 'any')     # the 1.1 values; 1.10 accepts any ROLE_LABEL_RE label (N >= 3 members)
ROLE_LABEL_RE = re.compile(r'^([A-Z]|any)$')
BOUND_CLASSES = ('SAFETY_CEILING', 'V1_PLANNING_BUDGET', 'STATISTICAL_POWER', 'TOPOLOGY', 'CAPACITY', 'EXECUTOR')  # = contract_builder.CLASSES
SCREEN_CLASSES = ('SAFETY_CEILING', 'ADMISSION', 'QUIESCENCE', 'AUTHORIZATION')
SCREEN_STAGES = ('PLANNING', 'ADMISSION', 'LIVE_GATE', 'RUNTIME')
MAX_EFFECT_WINDOW_S = 3599   # experiment_v2.go MaxExperimentWindow
TARGET_KINDS = ('kubernetes', 'redis', 'postgres', 'kafka', 'rabbitmq', 'minio', 'service')

TARGET = _v.Obj({'service': _v.Str(_v.DNS_RE), 'slot': _v.Nullable(_v.Str(_v.NAME_RE)), 'kind': _v.Enum(*TARGET_KINDS)})
SIGNAL = _v.Obj({'metric': _v.Str(metrics.NAME_RE), 'role': _v.Enum(*SIGNAL_ROLES), 'direction': _v.Enum(*DIRECTIONS),
                 'series': _v.Enum(*metrics.SERIES)}, {'notes': _v.Str()})
# 1.2: the family's effect / recovery measure definitions (what A's compiler turns into contract checks), its safety screens, and
# the bounds it adds to the contract envelope (contract_builder policy.extra_bounds: lower floors / upper caps, each classified).
MEASURE = _v.Obj({'id': _v.Str(_v.NAME_RE), 'role': _v.Enum('effect', 'recovery'), 'metric': _v.Str(metrics.NAME_RE),
                  'direction': _v.Enum('increase', 'decrease'), 'window': _v.Enum('effect', 'recovery', 'baseline'),
                  'definition': _v.Str()},
                 {'params': _v.Map(_v.Scalar(), re.compile(r'^[a-z][a-z0-9_]{0,63}$'))})
SCREEN = _v.Obj({'id': _v.Str(_v.NAME_RE), 'class': _v.Enum(*SCREEN_CLASSES), 'enforced_at': _v.Enum(*SCREEN_STAGES),
                 'description': _v.Str()},
                {'metric': _v.Str(metrics.NAME_RE), 'limit': _v.Obj({'op': _v.Enum('>=', '<='), 'value': _v.Num()}), 'ref': _v.Str()})
BOUND = _v.Obj({'unit': _v.Str(), 'class': _v.Enum(*BOUND_CLASSES), 'detail': _v.Str()}, {'lo': _v.Num(), 'hi': _v.Num()})
HOLD = _v.Obj({'id': _v.Str(_v.NAME_RE), 'kind': _v.Enum('operator_hold', 'authority', 'review'), 'ref': _v.Str(),
               'enforced_at': _v.Const('AUTHORIZATION')}, {'sha256': _v.Sha()})

REQUIRED = {
    'schema': _v.Const(SCHEMA), 'requirements_id': _v.Str(_v.NAME_RE), 'family': _v.Str(_v.FAMILY_RE), 'name': _v.Str(_v.NAME_RE),
    'actuator': _v.Str(_v.NAME_RE), 'status': _v.Enum(*STATUSES), 'world_profile': _v.Ref(common.schema('world-profile', 2)),
    'metric_catalogue': _v.Ref(metrics.SCHEMA),
    'refusal': _v.Nullable(_v.Obj({'class': _v.Enum(*REFUSAL_CLASSES), 'reason': _v.Str(), 'numbers': _v.Map(_v.Scalar())})),
    'requires': _v.Obj({'workload_kinds': _v.List(_v.Enum('deployment', 'statefulset'), 1, 2), 'rbac': _v.List(_v.Str(), 0, 16),
                        'technology': _v.List(_v.Str(_v.NAME_RE), 0, 16)},
                       {'runtime_control': _v.Bool(), 'rollout_strategy': _v.Str(_v.NAME_RE)}),
    'target_eligibility': _v.Obj({'rule': _v.Str(), 'eligible': _v.List(TARGET, 0, 1000),
                                  'excluded': _v.List(_v.Obj({'service': _v.Str(_v.DNS_RE), 'reason': _v.Str()}), 0, 1000)}),
    'signals': _v.List(SIGNAL, 0, 64),
    'observable_signals': _v.List(_v.Enum('metrics', 'logs', 'traces', 'kube_events', 'kube_state'), 1, 5),
    'mechanism': _v.Obj({'description': _v.Str(), 'moves': _v.Map(_v.Enum(*DIRECTIONS), metrics.NAME_RE),
                         'params': _v.Map(PARAM, re.compile(r'^[a-z][a-z0-9_]{0,63}$'))}),
    'remediation': _v.Obj({'class': _v.Enum(*REMEDIATION_CLASSES), 'action': _v.Str(_v.NAME_RE), 'execute': _v.Bool(),
                           'catalogue_entry': _v.Nullable(_v.Str())}, {'reason': _v.Str(_v.NAME_RE)}),
    'quiescence': _v.Obj({'queue': _v.Bool(), 'datastore': _v.Bool(), 'rules': _v.Nullable(_v.Enum('K0-K7', 'R0-R5'))}),
    'provider_opt_in': _v.Nullable(_v.Obj({'actuator': _v.Str(_v.NAME_RE), 'qualify_operator': _v.Str(_v.NAME_RE)})),
    'restart_review': _v.Bool(),
    'holds': _v.List(HOLD, 0, 32),
    'authority_refs': _v.List(_v.Obj({'path': _v.Str(), 'sha256': _v.Sha()}), 0, 16),
    'produced_at': _v.Ts(), 'producer': _v.Str(), 'content_sha256': _v.Sha()}
OPTIONAL = {'notes': _v.List(_v.Str(), 0, 64),
            # 1.1 (all optional, additive)
            'derivation': _v.Obj({'method': _v.Str(), 'inputs': _v.List(_v.Ref(), 0, 32), 'formula': _v.Str()}),
            'compound_roles_allowed': _v.List(_v.Str(ROLE_LABEL_RE), 1, 26),   # absent = ['any']; 1.10: labels A-Z (D)
            'effect_window_s': _v.Num(0, MAX_EFFECT_WINDOW_S, lo_open=True),
            # 1.2 (optional, additive)
            'measures': _v.List(MEASURE, 1, 32), 'safety_screens': _v.List(SCREEN, 1, 32),
            'contract_bounds': _v.Map(BOUND, re.compile(r'^[a-z][a-z0-9_.]{0,63}$'), 1, 32),
            # 1.10 (C-F07, optional): a V1 reference, comparison only and never governing
            'v1_reference': _v.Obj({'governing': _v.Const(False), 'note': _v.Str()},
                                   {'record': _v.Obj({'schema': _v.Str(_v.NAME_RE), 'sha256': _v.Sha()})})}
SPEC = _v.Obj(REQUIRED, OPTIONAL)


def _rules(o, out):
    from .. import families  # lazy (lead-owned legacy table)
    _v.stamp_rule(o, out)
    fam = families.FAMILIES.get(o['family'])
    if fam is None:
        out.append('family: %s is not in families.FAMILIES' % o['family'])
    else:
        if o['actuator'] != fam['actuator'] or o['name'] != fam['name']:
            out.append('actuator / name: %s / %s is not the registry %s / %s' % (o['actuator'], o['name'], fam['actuator'], fam['name']))
    if (o['status'] == 'REFUSED') != (o['refusal'] is not None):
        out.append('refusal: required exactly when status is REFUSED')
    cat = metrics.names()
    for i, s in enumerate(o['signals']):
        if s['metric'] not in cat:
            out.append('signals[%d].metric: %s is not in the I10 metric catalogue' % (i, s['metric']))
    for name, p in sorted(o['mechanism']['params'].items()):
        at = 'mechanism.params.%s' % name
        ids = ([p['evidence_id']] if 'evidence_id' in p else []) + list(p.get('evidence_ids', []))
        for x in ids:
            if not SEGMENT_ID_RE.fullmatch(x):
                out.append("%s: evidence id %r is not one exact segment id (no selector suffix, '[', ',' or whitespace; at most one "
                           "'#<phase>'); put a sub-series selector in evidence_key, several segments in evidence_ids" % (at, x[:80]))
        if len(set(p.get('evidence_ids', []))) != len(p.get('evidence_ids', [])):
            out.append('%s.evidence_ids: must be unique' % at)
        if 'evidence_id' in p and 'evidence_ids' in p and p['evidence_id'] not in p['evidence_ids']:
            out.append('%s.evidence_id: with evidence_ids it must be one of them' % at)
        if 'evidence_key' in p:
            if p['provenance'] != 'MEASURED':
                out.append('%s.evidence_key: only a MEASURED parameter names a sub-series (provenance %s)' % (at, p['provenance']))
            if 'evidence_id' not in p:
                out.append('%s.evidence_key: selects a sub-series of the segment named by evidence_id (absent)' % at)
    for m in o['mechanism']['moves']:
        if m not in cat:
            out.append('mechanism.moves: %s is not in the I10 metric catalogue' % m)
    if o['status'] == 'REQUIREMENTS':
        eff = [s for s in o['signals'] if s['role'] == 'effect']
        if not eff:
            out.append('signals: a REQUIREMENTS record names at least one effect signal')
        if not o['target_eligibility']['eligible']:
            out.append('target_eligibility.eligible: a REQUIREMENTS record names at least one eligible target (else REFUSED TOPOLOGY)')
        for s in eff:
            d = o['mechanism']['moves'].get(s['metric'])
            if d is not None and d != s['direction']:
                out.append('signals: effect %s direction %s contradicts mechanism.moves %s' % (s['metric'], s['direction'], d))
    if o['quiescence']['queue'] != (o['quiescence']['rules'] is not None):
        out.append('quiescence.rules: K0-K7 / R0-R5 are named exactly when queue quiescence is needed')
    roles = o.get('compound_roles_allowed')
    if roles is not None and (len(set(roles)) != len(roles) or ('any' in roles and len(roles) > 1)):
        out.append("compound_roles_allowed: distinct role labels from A-Z, or exactly ['any']")
    ids = [m['id'] for m in o.get('measures', [])]
    if len(set(ids)) != len(ids):
        out.append('measures: ids must be unique')
    for i, m in enumerate(o.get('measures', [])):
        if m['metric'] not in cat:
            out.append('measures[%d].metric: %s is not in the I10 metric catalogue' % (i, m['metric']))
    ids = [x['id'] for x in o.get('safety_screens', [])]
    if len(set(ids)) != len(ids):
        out.append('safety_screens: ids must be unique')
    for i, x in enumerate(o.get('safety_screens', [])):
        if 'metric' in x and x['metric'] not in cat:
            out.append('safety_screens[%d].metric: %s is not in the I10 metric catalogue' % (i, x['metric']))
        if x['class'] == 'AUTHORIZATION' and x['enforced_at'] != 'LIVE_GATE':
            out.append('safety_screens[%d].enforced_at: an AUTHORIZATION screen is enforced at the LIVE_GATE (holds never refuse a plan)' % i)
    for k, b in sorted(o.get('contract_bounds', {}).items()):
        if 'lo' not in b and 'hi' not in b:
            out.append('contract_bounds.%s: names lo and / or hi' % k)
        elif 'lo' in b and 'hi' in b and b['lo'] > b['hi']:
            out.append('contract_bounds.%s: lo > hi' % k)
    if o['remediation']['class'] == 'none' and o['remediation']['execute']:
        out.append('remediation.execute: a family without remediation executes nothing')


def validate(obj):
    return _v.run(SPEC, obj, _rules)


def example():
    from . import world
    wp = world.example_profile()
    rec = {'schema': SCHEMA, 'requirements_id': 'small-sparse-s4711.F04', 'family': 'F04', 'name': 'DB_LOCK_CONTENTION',
           'actuator': 'F-PG-LOCK-CONTENTION', 'status': 'REQUIREMENTS', 'world_profile': _v.ref(wp),
           'metric_catalogue': _v.ref(metrics.example()), 'refusal': None,
           'requires': {'workload_kinds': ['statefulset', 'deployment'], 'rbac': ['create pods/exec'], 'technology': ['db.postgres']},
           'target_eligibility': {'rule': 'a service with a db.postgres datastore slot on a request path of the front door',
                                  'eligible': [{'service': 'svc-orders', 'slot': 'pg-main', 'kind': 'postgres'}],
                                  'excluded': [{'service': 'svc-worker', 'reason': 'no postgres slot'}]},
           'signals': [{'metric': 'slot_op_rate_ratio', 'role': 'effect', 'direction': 'decrease', 'series': 'slot'},
                       {'metric': 'slot_lock_timeout_rate', 'role': 'effect', 'direction': 'increase', 'series': 'slot'},
                       {'metric': 'slot_lock_wait_fraction', 'role': 'mechanism', 'direction': 'increase', 'series': 'slot'},
                       {'metric': 'ns_non2xx_ratio_delta', 'role': 'recovery', 'direction': 'decrease', 'series': 'namespace'}],
           'observable_signals': ['metrics', 'traces'],
           'mechanism': {'description': 'row locks held on the target postgres slot: slot op rate falls, callers time out at lock_timeout '
                                        '(55P03)',
                         'moves': {'slot_op_rate_ratio': 'decrease', 'slot_lock_timeout_rate': 'increase'},
                         'params': {'lock_timeout_ms': {'value': 500, 'provenance': 'DECLARED',
                                                        'source': 'world_overrides lock_timeouts (bounds (250, 1000) ms, overrides.go)',
                                                        'at': '2026-11-04T09:00:00Z'},
                                    # 1.11: one exact segment id + the sub-series selector
                                    'baseline_slot_ops_per_window': {
                                        'value': 12.0, 'provenance': 'MEASURED', 'source': 'mean healthy slot ops per window (I1)',
                                        'evidence_id': 'small-sparse-s4711/gate-a#healthy',
                                        'evidence_key': 'slots["svc-orders/pg-main"]'}}},
           'remediation': {'class': 'none', 'action': 'none', 'execute': False, 'catalogue_entry': None, 'reason': 'NOT_SUPPORTED'},
           'quiescence': {'queue': False, 'datastore': True, 'rules': None},
           'provider_opt_in': None, 'restart_review': False,
           'holds': [{'id': 'F04-INITIAL-QUALIFICATION', 'kind': 'authority', 'ref': 'families.FAMILIES F04 v1 NOT_QUALIFIED (C13 D7)',
                      'enforced_at': 'AUTHORIZATION'}],
           'authority_refs': [],
           'derivation': {'method': 'families/f04.py requirements from the I1 world profile',
                          'inputs': [_v.ref(wp), _v.ref(metrics.example())],
                          'formula': 'eligible = services with a db.postgres datastore slot reachable from the front door'},
           'compound_roles_allowed': ['any'],
           'v1_reference': {'governing': False, 'note': 'no V1 Q01 record binds F04 (never qualified); the C13 Q01 v3 record is a '
                                                        'comparison label only',
                            'record': {'schema': 'arena.d9.q01-tolerances.v3',
                                       'sha256': '14e9fc63b7a14891351ab4a1120a393513da08c14e48f4491bd2986dd6de77a5'}},
           'measures': [{'id': 'F04-M-OPRATE', 'role': 'effect', 'metric': 'slot_op_rate_ratio', 'direction': 'decrease', 'window': 'effect',
                         'definition': 'slot op rate over the effect window / slot op rate over the healthy baseline'},
                        {'id': 'F04-M-TIMEOUT', 'role': 'effect', 'metric': 'slot_lock_timeout_rate', 'direction': 'increase',
                         'window': 'effect', 'definition': 'outcome=timeout slot ops per second (55P03 at lock_timeout_ms)',
                         'params': {'lock_timeout_ms': 500}},
                        {'id': 'F04-M-RECOVERY', 'role': 'recovery', 'metric': 'ns_non2xx_ratio_delta', 'direction': 'decrease',
                         'window': 'recovery', 'definition': 'namespace non-2xx ratio back within the measured healthy band'}],
           'safety_screens': [{'id': 'F04-S-LOCKTIMEOUT', 'class': 'SAFETY_CEILING', 'enforced_at': 'PLANNING',
                               'description': 'lock_timeout_ms inside the world-overrides bounds (250, 1000) ms exclusive',
                               'ref': 'arena/internal/worldgen/overrides.go MinLockTimeoutMs / MaxLockTimeoutMs'},
                              {'id': 'F04-S-INITIAL-QUAL', 'class': 'AUTHORIZATION', 'enforced_at': 'LIVE_GATE',
                               'description': 'F04 needs a genuine initial qualification before any live case'}],
           'contract_bounds': {'front_door_rps': {'lo': 0.5, 'unit': 'rps', 'class': 'STATISTICAL_POWER',
                                                  'detail': 'slot op rate must reach n_required operations inside the effect window'}},
           'produced_at': '2026-11-04T09:20:00Z', 'producer': 'ops/factory/v2/families/f04.py'}
    return common.stamp(rec)


EXAMPLES = {SCHEMA: example}
SPECS = {SCHEMA: SPEC}
