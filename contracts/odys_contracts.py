"""ODYS shared integration contracts: validation, cross-field rules and sealing (stdlib only).

The JSON Schema files in contracts/schemas/ are the single source of truth for record shape. This module validates the
subset of JSON Schema 2020-12 those files use, then applies the cross-field rules a schema cannot express, and seals
records. Mission Control (Go) validates the same schema files with its own JSON Schema library.

    python3 -I contracts/odys_contracts.py check <record.json> [<trace.json>]   # exit 0 = valid
    python3 -I contracts/odys_contracts.py seal  <record.json>                  # print the record with its seal set

Seal: content_sha256 = sha256 of the canonical JSON of the record without its "seal" key. Canonical JSON is
factory/common.canonical (sorted keys, no whitespace, ASCII). A verifier in another language must reproduce
Python's float formatting, so seal producers and verifiers are Python.
"""
import datetime
import hashlib
import json
import math
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
SCHEMA_DIR = os.path.join(HERE, 'schemas')
SEAL_METHOD = 'sha256-canonical-json-without-seal'
CONTRACTS = ('odys.model.features.v1', 'odys.model.score.v1', 'odys.decision.v2', 'odys.investigation.trace.v1',
             'odys.decision.sequence.v1')
REVISION = 2  # contract revision (x-odys-revision); every revision-2 field is optional in the schemas
STREAM_IDS = ('M1', 'M2', 'M3', 'M4', 'M5-D01', 'M5-D02')
CONNECTOR_ACTIONS = ('restart', 'scale', 'rollback', 'load_shed', 'escalate', 'terminate_db_connections')  # = connector/schemas.py ACTIONS (tested)
_IGNORED = {'$schema', '$id', 'title', 'description', '$defs', 'x-odys-contract', 'x-odys-plane', 'x-odys-status',
            'x-odys-revision'}
_SUPPORTED = {'type', 'properties', 'required', 'additionalProperties', 'enum', 'const', 'pattern', 'minimum', 'maximum',
              'exclusiveMinimum', 'minLength', 'minItems', 'items', 'uniqueItems', 'oneOf', '$ref'}


def canonical(obj):
    return json.dumps(obj, sort_keys=True, separators=(',', ':'), ensure_ascii=True).encode()


def sha256_obj(obj):
    return hashlib.sha256(canonical(obj)).hexdigest()


def content_sha256(record):
    return sha256_obj({k: v for k, v in record.items() if k != 'seal'})


def seal(record):
    """Return a copy of record with its seal set over everything else."""
    out = {k: v for k, v in record.items() if k != 'seal'}
    out['seal'] = {'method': SEAL_METHOD, 'content_sha256': sha256_obj(out)}
    return out


def ts_epoch(s):
    """Epoch seconds of an RFC 3339 Z timestamp (the schemas' ts pattern); precision-independent ordering."""
    base, _, frac = s.rstrip('Z').partition('.')
    t = datetime.datetime.strptime(base, '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc).timestamp()
    return t + (float('0.' + frac) if frac else 0.0)


def load_schema(name):
    with open(os.path.join(SCHEMA_DIR, name + '.schema.json')) as fh:
        return json.load(fh)


# ---------------------------------------------------------------- JSON Schema subset

def _is_type(v, t):
    if t == 'null':
        return v is None
    if t == 'boolean':
        return isinstance(v, bool)
    if t == 'integer':
        return isinstance(v, int) and not isinstance(v, bool)
    if t == 'number':
        return isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(v)
    if t == 'string':
        return isinstance(v, str)
    if t == 'array':
        return isinstance(v, list)
    if t == 'object':
        return isinstance(v, dict)
    raise ValueError('unsupported type %r' % t)


def _resolve(root, ref):
    if not ref.startswith('#/$defs/'):
        raise ValueError('only local #/$defs refs are supported: %s' % ref)
    return root['$defs'][ref[len('#/$defs/'):]]


def _validate(v, s, root, path, out):
    unknown = set(s) - _SUPPORTED - _IGNORED
    if unknown:
        raise ValueError('schema keyword(s) %s at %s are not supported by this validator' % (sorted(unknown), path or '/'))
    if '$ref' in s:
        _validate(v, _resolve(root, s['$ref']), root, path, out)
    if 'oneOf' in s:
        ok = 0
        for alt in s['oneOf']:
            sub = []
            _validate(v, alt, root, path, sub)
            ok += not sub
        if ok != 1:
            out.append('%s: matches %d of the oneOf alternatives (exactly 1 required)' % (path or '/', ok))
    if 'const' in s and (v != s['const'] or type(v) is not type(s['const'])):
        out.append('%s: must be %s' % (path or '/', json.dumps(s['const'])))
    if 'enum' in s and not any(v == e and type(v) is type(e) for e in s['enum']):
        out.append('%s: %s is not one of %s' % (path or '/', json.dumps(v), json.dumps(s['enum'])))
    if 'type' in s:
        types = s['type'] if isinstance(s['type'], list) else [s['type']]
        if not any(_is_type(v, t) for t in types):
            out.append('%s: expected %s' % (path or '/', '|'.join(types)))
            return
    if isinstance(v, str):
        if 'pattern' in s and not re.search(s['pattern'], v):
            out.append('%s: %r does not match %s' % (path or '/', v[:80], s['pattern']))
        if 'minLength' in s and len(v) < s['minLength']:
            out.append('%s: shorter than %d' % (path or '/', s['minLength']))
    if _is_type(v, 'number'):
        if 'minimum' in s and v < s['minimum']:
            out.append('%s: %s < minimum %s' % (path or '/', v, s['minimum']))
        if 'maximum' in s and v > s['maximum']:
            out.append('%s: %s > maximum %s' % (path or '/', v, s['maximum']))
        if 'exclusiveMinimum' in s and v <= s['exclusiveMinimum']:
            out.append('%s: %s must be > %s' % (path or '/', v, s['exclusiveMinimum']))
    if isinstance(v, list):
        if 'minItems' in s and len(v) < s['minItems']:
            out.append('%s: fewer than %d items' % (path or '/', s['minItems']))
        if s.get('uniqueItems') and len({json.dumps(x, sort_keys=True) for x in v}) != len(v):
            out.append('%s: items are not unique' % (path or '/'))
        if 'items' in s:
            for i, x in enumerate(v):
                _validate(x, s['items'], root, '%s/%d' % (path, i), out)
    if isinstance(v, dict):
        props = s.get('properties', {})
        for k in s.get('required', []):
            if k not in v:
                out.append('%s: missing required %r' % (path or '/', k))
        addl = s.get('additionalProperties', True)
        for k, x in v.items():
            if k in props:
                _validate(x, props[k], root, '%s/%s' % (path, k), out)
            elif addl is False:
                out.append('%s: unknown key %r' % (path or '/', k))
            elif isinstance(addl, dict):
                _validate(x, addl, root, '%s/%s' % (path, k), out)


def schema_problems(record, name):
    root = load_schema(name)
    out = []
    _validate(record, root, root, '', out)
    return out


# ---------------------------------------------------------------- cross-field rules

def _seal_problems(r):
    s = r.get('seal') or {}
    if s.get('content_sha256') != content_sha256(r):
        return ['seal: content_sha256 does not match the record (edited after sealing, or never sealed)']
    return []


def _ids(items, key):
    return [x[key] for x in items]


def _dupes(seq):
    seen, d = set(), set()
    for x in seq:
        (d if x in seen else seen).add(x)
    return sorted(d)


def features_rules(r):
    p = []
    fc, feats = r['feature_contract'], r['features']
    names = _ids(feats, 'name')
    if names != fc['names']:
        p.append('features: names/order differ from feature_contract.names')
    if fc['n_features'] != len(fc['names']):
        p.append('feature_contract: n_features != len(names)')
    if fc['names_sha256'] != sha256_obj(fc['names']):
        p.append('feature_contract: names_sha256 is not sha256(canonical(names))')
    for f in feats:
        if f['missing'] != (f['value'] is None):
            p.append('features[%s]: missing must be true exactly when value is null' % f['name'])
        if f['missing'] != (f['missing_reason'] is not None):
            p.append('features[%s]: missing_reason must be set exactly when missing' % f['name'])
        if not f['missing'] and not f['inputs']:
            p.append('features[%s]: a present value must cite its source inputs (JSON pointers)' % f['name'])
    n_missing = sum(f['missing'] for f in feats)
    if r['missingness']['n_missing'] != n_missing:
        p.append('missingness: n_missing != count of missing features')
    if abs(r['missingness']['missing_fraction'] - n_missing / len(feats)) > 1e-9:
        p.append('missingness: missing_fraction != n_missing / n_features')
    if r['source']['cadence_ok'] != (r['source']['sample_interval_s'] <= fc['required_interval_s']):
        p.append('source: cadence_ok must equal sample_interval_s <= feature_contract.required_interval_s')
    w = r['window']
    if ts_epoch(w['to']) <= ts_epoch(w['from']):
        p.append('window: to must be after from')
    ot = r['source'].get('observed_through')
    if ot is not None and ts_epoch(ot) > ts_epoch(w['to']) + 1e-6:
        p.append('source.observed_through is after window.to (a feature read a sample from after its window)')
    return p + _seal_problems(r)


def score_rules(r):
    p = []
    st, ns, thr = r['status'], r['not_scoreable'], r['threshold']
    if st == 'SCORED':
        if r['score'] is None or ns is not None:
            p.append('SCORED needs a numeric score and not_scoreable null')
        if not r['artifact']['hash_verified']:
            p.append('SCORED needs artifact.hash_verified true')
    else:
        if r['score'] is not None or ns is None:
            p.append('NOT_SCOREABLE needs score null and a not_scoreable reason')
        if r['verdict'] is not None:
            p.append('NOT_SCOREABLE needs verdict null')
    if thr['defined'] != (thr['value'] is not None):
        p.append('threshold: value must be set exactly when defined')
    if st == 'SCORED':
        if not thr['defined']:
            if r['verdict'] != 'NO_THRESHOLD':
                p.append('SCORED without a defined threshold needs verdict NO_THRESHOLD')
        else:
            high = r['stream']['direction'] == 'HIGHER_IS_MORE_ANOMALOUS'
            anomalous = r['score'] > thr['value'] if high else r['score'] < thr['value']
            if r['verdict'] != ('ANOMALOUS' if anomalous else 'NOT_ANOMALOUS'):
                p.append('verdict does not follow from score, threshold and direction')
    c = r['contributions']
    if c['supported'] != (c['method'] is not None) or (not c['supported'] and c['values']):
        p.append('contributions: method and values are allowed only when supported')
    if c['values'] and st != 'SCORED':
        p.append('contributions: values need status SCORED')
    if _dupes(_ids(c['values'], 'feature')):
        p.append('contributions: duplicate features')
    pe = r.get('parity_evidence')
    if pe is not None:
        # a score under a non-golden evidence class (M5_SHADOW_COMPUTATIONAL_PARITY): only an M5 SCORED row without a threshold
        if st != 'SCORED':
            p.append('parity_evidence: only a SCORED record carries an evidence class')
        if r['stream']['stream_id'] not in ('M5-D01', 'M5-D02'):
            p.append('parity_evidence: M5_SHADOW_COMPUTATIONAL_PARITY is defined only for M5-D01 and M5-D02')
        if thr['defined'] or r['verdict'] != 'NO_THRESHOLD':
            p.append('parity_evidence: a score under this class has no threshold and verdict NO_THRESHOLD')
    b = r.get('binding')
    if b is not None:
        if ts_epoch(b['window']['to']) <= ts_epoch(b['window']['from']):
            p.append('binding.window: to must be after from')
        if ts_epoch(b['observed_through']) > ts_epoch(b['window']['to']) + 1e-6:
            p.append('binding.observed_through is after binding.window.to')
    return p + _seal_problems(r)


def trace_rules(t):
    p = []
    rounds = t['rounds']
    if [x['round'] for x in rounds] != list(range(1, len(rounds) + 1)):
        p.append('rounds: must be numbered 1..n in order')
    if len(rounds) > t['budget']['max_rounds']:
        p.append('rounds: %d exceeds budget.max_rounds %d' % (len(rounds), t['budget']['max_rounds']))
    qids = [q['query_id'] for x in rounds for q in x['queries']]
    if len(qids) > t['budget']['max_queries']:
        p.append('queries: %d exceeds budget.max_queries %d' % (len(qids), t['budget']['max_queries']))
    if _dupes(qids):
        p.append('queries: duplicate query_id %s' % _dupes(qids))
    if ts_epoch(t['ended_at']) < ts_epoch(t['started_at']):
        p.append('ended_at is before started_at')
    if t['termination'] == 'BUDGET_EXHAUSTED' and len(rounds) < t['budget']['max_rounds'] \
            and len(qids) < t['budget']['max_queries']:
        p.append('termination BUDGET_EXHAUSTED but neither the round nor the query budget is used up')
    return p + _seal_problems(t)


def decision_rules(d):
    p = []
    ev = _ids(d['evidence'], 'evidence_id')
    hy = _ids(d['hypotheses'], 'hypothesis_id')
    ac = _ids(d['candidate_actions'], 'action_id')
    for what, ids in (('evidence_id', ev), ('hypothesis_id', hy), ('action_id', ac)):
        if _dupes(ids):
            p.append('duplicate %s %s' % (what, _dupes(ids)))
    evs, hys = set(ev), set(hy)

    def need(ids, where):
        missing = sorted(set(ids) - evs)
        if missing:
            p.append('%s cites unknown evidence %s' % (where, missing))
    need(d['incident']['trigger_evidence_ids'], 'incident.trigger_evidence_ids')
    for h in d['hypotheses']:
        need(h['supporting_evidence_ids'] + h['contradicting_evidence_ids'], 'hypothesis %s' % h['hypothesis_id'])
        if set(h['supporting_evidence_ids']) & set(h['contradicting_evidence_ids']):
            p.append('hypothesis %s: one evidence item is both supporting and contradicting' % h['hypothesis_id'])
    leading = [h for h in d['hypotheses'] if h['status'] == 'LEADING']
    if len(leading) > 1:
        p.append('at most one hypothesis may be LEADING')
    for c in d['explanation']['claims']:
        need(c['evidence_ids'], 'explanation claim')
    selected = [a for a in d['candidate_actions'] if a['status'] == 'SELECTED']
    for a in d['candidate_actions']:
        if sorted(set(a['addresses_hypothesis_ids']) - hys):
            p.append('action %s addresses unknown hypotheses' % a['action_id'])
        if (a['status'] == 'REJECTED') != bool(a['rejection_reason']):
            p.append('action %s: rejection_reason is required exactly when REJECTED' % a['action_id'])
    o = d['outcome']
    if o['kind'] == 'RECOMMEND':
        if len(selected) != 1 or o['selected_action_id'] != selected[0]['action_id']:
            p.append('RECOMMEND needs exactly one SELECTED action, named by outcome.selected_action_id')
        if o['refusal_reason'] is not None:
            p.append('RECOMMEND needs refusal_reason null')
        if d['policy']['result'] != 'ALLOWED':
            p.append('RECOMMEND needs policy.result ALLOWED (a policy refusal is outcome REFUSE)')
    else:
        if selected or o['selected_action_id'] is not None:
            p.append('%s allows no SELECTED action' % o['kind'])
        if o['kind'] in ('REFUSE', 'INSUFFICIENT_EVIDENCE') and not o['refusal_reason']:
            p.append('%s needs a refusal_reason' % o['kind'])
    if d['policy']['result'] == 'REFUSED' and not d['policy']['reasons']:
        p.append('policy REFUSED needs reasons')
    if d['confidence']['evidence_grade'] == 'INSUFFICIENT' and o['kind'] == 'RECOMMEND':
        p.append('RECOMMEND is not allowed with evidence_grade INSUFFICIENT')
    if ts_epoch(d['decided_at']) < ts_epoch(d['incident']['opened_at']):
        p.append('decided_at is before incident.opened_at')
    p += _decision_rev2_rules(d, selected)
    p += _bundle_rules(d, selected)
    return p + _seal_problems(d)


FUSED_MODEL_WEIGHT = 0.3       # the model share of a fused confidence (odys_brain.explain.MODEL_WEIGHT)
FUSED_STREAMS = ('M1', 'M3', 'M4')


def _bundle_rules(d, selected):
    """Cross-field rules of explanation.bundle (revision 2, optional): evidence links, the confidence rule (weight,
    basis tied to model health, model part from the counted models), the scores it names, one record per gate, ROLLOUT
    PASS tied to cited rollout evidence, the expected effect of the SELECTED action, bundle times within the cutoff, and
    no SELECTED remediation past a failed gate."""
    b = d['explanation'].get('bundle')
    if b is None:
        return []
    p = []
    evs = set(_ids(d['evidence'], 'evidence_id'))
    cited = [e for x in b['top_signals'] for e in x['evidence_ids']] + [e for g in b['gates'] for e in g['evidence_ids']]
    missing = sorted(set(cited + list(b['deploy_risk']['evidence_ids'])) - evs)
    if missing:
        p.append('explanation.bundle cites unknown evidence: %s' % ', '.join(missing))
    c = b['confidence']
    if abs(c['value'] - d['confidence']['value']) > 1e-9:
        p.append('explanation.bundle.confidence.value is not confidence.value')
    if c['basis'] == 'EVIDENCE_ONLY':
        if c['model_part'] is not None or not c['evidence_only_reason'] or abs(c['value'] - c['evidence_part']) > 1e-6:
            p.append('explanation.bundle.confidence: EVIDENCE_ONLY needs model_part null, an evidence_only_reason and '
                     'value = evidence_part')
    elif c['model_part'] is None or c['evidence_only_reason'] is not None or abs(
            c['value'] - ((1 - c['model_weight']) * c['evidence_part'] + c['model_weight'] * c['model_part'])) > 1e-6:
        p.append('explanation.bundle.confidence: EVIDENCE_AND_MODELS needs model_part, no evidence_only_reason and '
                 'value = (1 - model_weight) x evidence_part + model_weight x model_part')
    p += _authority_rules(d, b, selected)
    used = set(d['inputs']['score_sha256s'])
    if any(x['score_sha256'] is not None and x['score_sha256'] not in used for x in c['contributions']):
        p.append('explanation.bundle.confidence: a contribution names a score the decision did not use')
    gates = [g['gate'] for g in b['gates']]
    if _dupes(gates):
        p.append('explanation.bundle.gates: duplicate gate %s' % ', '.join(_dupes(gates)))
    r = b['deploy_risk']
    risky = r['level'] in ('HIGH', 'MEDIUM')
    if risky and (not r['evidence_ids'] or r['rollout_at'] is None or r['seconds_before_onset'] is None):
        p.append('explanation.bundle.deploy_risk: HIGH or MEDIUM needs evidence_ids, rollout_at and seconds_before_onset')
    if any(g['gate'] == 'ROLLOUT' and g['result'] == 'PASS' and (
            not risky or not g['evidence_ids'] or not set(g['evidence_ids']) <= set(r['evidence_ids'])) for g in b['gates']):
        p.append('explanation.bundle.gates: ROLLOUT PASS needs deploy_risk HIGH or MEDIUM and evidence_ids cited by '
                 'deploy_risk')
    ee = b['expected_effect']
    if (ee['action_id'], ee['kind']) != ((selected[0]['action_id'], selected[0]['kind']) if selected else (None, None)):
        p.append('explanation.bundle.expected_effect does not name the SELECTED action')
    p += _bundle_time_rules(b, d.get('data_cutoff'))
    # MODEL_HEALTH is advisory for an action on rule evidence (owner decision 2026-12-07): the frozen SHADOW streams never
    # drive an action, a veto included; it still binds an action on model authority
    failed = sorted(g['gate'] for g in b['gates'] if g['result'] == 'FAIL' and
                    (g['gate'] != 'MODEL_HEALTH' or b['action_basis']['basis'] != 'RULE_EVIDENCE'))
    for a in selected:
        if a['kind'] != 'escalate' and failed:
            p.append('SELECTED action %s past failed gate(s): %s' % (a['action_id'], ', '.join(failed)))
        if a['kind'] == 'rollback' and not any(g['gate'] == 'ROLLOUT' and g['result'] == 'PASS' for g in b['gates']):
            p.append('SELECTED rollback %s needs the ROLLOUT gate PASS' % a['action_id'])
    return p


def _authority_rules(d, b, selected):
    """The fused confidence and the action basis under earned model authority (MODEL-AUTHORITY.json): a model counts only at
    ADVISE or ACT_LOW (SHADOW is recorded only), the model part is the ANOMALOUS share of the counted models, the model-health
    status follows them, every model contribution names its level in bundle.authority, and an automatic action rests on rule
    evidence or, for a LOW action only, on counted ACT_LOW streams scoring the subject ANOMALOUS. Models never justify a HIGH
    action."""
    p = []
    c, mh = b['confidence'], b['model_health']
    fused = c['basis'] == 'EVIDENCE_AND_MODELS'
    if abs(c['model_weight'] - (FUSED_MODEL_WEIGHT if fused else 0.0)) > 1e-9:
        p.append('explanation.bundle.confidence: model_weight must be 0 for EVIDENCE_ONLY and 0.3 for EVIDENCE_AND_MODELS')
    models = [x for x in c['contributions'] if x['source'] in FUSED_STREAMS]
    rows = [x for x in models if x['counted']]
    if any(x['level'] not in AUTHORITY_COUNTED for x in rows):
        p.append('explanation.bundle.confidence: a counted M1/M3/M4 contribution needs authority ADVISE or ACT_LOW '
                 '(SHADOW is recorded only)')
    if fused and not rows:
        p.append('explanation.bundle.confidence: EVIDENCE_AND_MODELS needs at least one counted M1/M3/M4 contribution')
    share = sum(1 for x in rows if x['verdict'] == 'ANOMALOUS') / float(len(rows)) if rows else None
    if fused and rows and c['model_part'] is not None and (len(rows) != mh['counted'] or abs(c['model_part'] - share) > 1e-6):
        p.append('explanation.bundle.confidence: model_part must be the ANOMALOUS share of the counted M1/M3/M4 '
                 'contributions, one per counted model')
    if not fused and rows:
        p.append('explanation.bundle.confidence: EVIDENCE_ONLY counts no M1/M3/M4 contribution')
    want = ('ADVISORY', 'NO_MODEL_EVIDENCE') if not rows else \
        ('CORROBORATES',) if share > 0.5 else ('CONTRADICTS',) if share < 0.5 else ('ADVISORY',)
    if mh['status'] not in want or mh['counted'] > mh['healthy']:
        p.append('explanation.bundle.model_health: status must follow the counted models (CORROBORATES above half '
                 'ANOMALOUS, CONTRADICTS below half, ADVISORY at half or with none counted)')
    au = b['authority']
    named = {(s['stream'], s['model_version'], s['level']) for s in au['streams']}
    if any((x['source'], x['model_version'], x['level']) not in named for x in models):
        p.append('explanation.bundle.authority: every M1/M3/M4 contribution needs its stream, model_version and level in '
                 'authority.streams')
    for s in _dupes([s['stream'] for s in au['streams']]):
        p.append('explanation.bundle.authority: duplicate stream %s' % s)
    ab = b['action_basis']
    acting = [a for a in selected if a['kind'] != 'escalate']
    if (ab['basis'] == 'NONE') != (not acting):
        p.append('explanation.bundle.action_basis: NONE exactly when no non-escalate action is SELECTED')
    if ab['basis'] == 'RULE_EVIDENCE' and d['confidence']['evidence_grade'] not in ('STRONG', 'MODERATE'):
        p.append('explanation.bundle.action_basis: RULE_EVIDENCE needs evidence_grade STRONG or MODERATE')
    if ab['basis'] != 'RULE_EVIDENCE' and any(a['kind'] in HIGH_FLOOR_ACTIONS for a in acting):
        p.append('explanation.bundle.action_basis: a model never triggers or justifies a HIGH action (%s): RULE_EVIDENCE '
                 'only' % ', '.join(HIGH_FLOOR_ACTIONS))
    if bool(ab['stream_ids']) != (ab['basis'] == 'MODEL_AUTHORITY'):
        p.append('explanation.bundle.action_basis: stream_ids name the ACT_LOW streams of MODEL_AUTHORITY only')
    if ab['basis'] == 'MODEL_AUTHORITY':
        act_low = {x['source'] for x in rows if x['level'] == 'ACT_LOW' and x['verdict'] == 'ANOMALOUS'}
        if not ab['stream_ids'] or not set(ab['stream_ids']) <= act_low or mh['status'] != 'CORROBORATES':
            p.append('explanation.bundle.action_basis: MODEL_AUTHORITY needs every named stream counted at ACT_LOW scoring '
                     'the subject ANOMALOUS, and model_health CORROBORATES')
    return p


# ---------------------------------------------------------------------------------------------- earned model authority
AUTHORITY_SCHEMA = 'odys.model-authority.v1'
AUTHORITY_LEVELS = ('SHADOW', 'ADVISE', 'ACT_LOW')     # in order: one step up or down per evaluation
AUTHORITY_COUNTED = ('ADVISE', 'ACT_LOW')              # levels whose healthy models move the confidence
# v1: the highest level any consumer honours. A file may record ACT_LOW, but the Brain and governance treat every stream as
# at most this level (capped_level), so no model stream is ever the basis of an action on its own.
AUTHORITY_CAP = 'ADVISE'


def capped_level(level):
    """The level a consumer honours for a recorded level: the recorded one, at most AUTHORITY_CAP."""
    return AUTHORITY_CAP if AUTHORITY_LEVELS.index(level) > AUTHORITY_LEVELS.index(AUTHORITY_CAP) else level


# The actions a model never triggers or justifies (= connector/policy.py APPROVAL_FLOOR, tested): they need rule evidence.
HIGH_FLOOR_ACTIONS = ('rollback', 'terminate_db_connections', 'load_shed')
NAME = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._:/#+-]{0,127}$')   # = the schemas' $defs/name


def authority_problems(doc):
    """Why a MODEL-AUTHORITY.json document is not odys.model-authority.v1 ([] = it is): its schema, an optional statement and
    streams, one entry per stream, each exactly {stream, model_version, level}. It holds levels only, never metrics."""
    if not isinstance(doc, dict) or doc.get('schema') != AUTHORITY_SCHEMA:
        return ['MODEL-AUTHORITY: schema must be %s' % AUTHORITY_SCHEMA]
    p = ['MODEL-AUTHORITY: unknown key %r' % k for k in sorted(set(doc) - {'schema', 'statement', 'streams'})]
    streams = doc.get('streams')
    if not isinstance(streams, list):
        return p + ['MODEL-AUTHORITY: streams must be a list']
    for i, s in enumerate(streams):
        w = 'MODEL-AUTHORITY: streams[%d]' % i
        if not isinstance(s, dict):
            p.append('%s must be an object' % w)
            continue
        extra = sorted(set(s) - {'stream', 'model_version', 'level'})
        if extra:
            p.append('%s has unknown keys: %s' % (w, ', '.join(extra)))
        if s.get('stream') not in STREAM_IDS:
            p.append('%s.stream must be one of %s' % (w, ', '.join(STREAM_IDS)))
        if not isinstance(s.get('model_version'), str) or not NAME.match(s['model_version']):
            p.append('%s.model_version must be a name (the score records\' stream.frozen_candidate_id)' % w)
        if s.get('level') not in AUTHORITY_LEVELS:
            p.append('%s.level must be one of %s' % (w, ', '.join(AUTHORITY_LEVELS)))
    for x in _dupes([s.get('stream') for s in streams if isinstance(s, dict)]):
        p.append('MODEL-AUTHORITY: duplicate stream %s' % x)
    return p


def authority_levels(doc):
    """{stream: (model_version, level)}: the projection of a valid MODEL-AUTHORITY.json (ValueError when it is not)."""
    p = authority_problems(doc)
    if p:
        raise ValueError('; '.join(p))
    return {s['stream']: (s['model_version'], s['level']) for s in doc['streams']}


def authority_level(levels, stream, model_version):
    """The level of one stream's model version: the file's level for exactly that version, else SHADOW (a new version)."""
    v = levels.get(stream)
    return v[1] if v is not None and v[0] == model_version else 'SHADOW'


def _bundle_time_rules(b, cut):
    """Bundle times: nothing the bundle rests on is after data_cutoff, the evaluation starts at it, windows are ordered."""
    p = []
    ew, vw = b['evidence_window'], b['evaluation_window']
    if cut is not None:
        c = ts_epoch(cut)
        for name, v in (('evidence_window.to', ew['to']), ('evidence_window.onset', ew['onset']),
                        ('deploy_risk.rollout_at', b['deploy_risk']['rollout_at'])):
            if v is not None and ts_epoch(v) > c + 1e-6:
                p.append('explanation.bundle: %s is after data_cutoff' % name)
        if abs(ts_epoch(vw['from']) - c) > 1e-6:
            p.append('explanation.bundle: evaluation_window.from is not data_cutoff')
    if ts_epoch(ew['from']) > ts_epoch(ew['to']) + 1e-6:
        p.append('explanation.bundle: evidence_window.from is after evidence_window.to')
    if ts_epoch(vw['to']) <= ts_epoch(vw['from']):
        p.append('explanation.bundle: evaluation_window.to is not after evaluation_window.from')
    return p


def top_contributions(rec, n=3):
    """The n largest-magnitude feature contributions of a SCORED record ([] when it supports none)."""
    c = rec.get('contributions') or {}
    if rec.get('status') != 'SCORED' or not c.get('supported'):
        return []
    vals = [v for v in c.get('values') or [] if isinstance(v.get('contribution'), (int, float))
            and math.isfinite(v['contribution']) and isinstance(v.get('feature'), str)]
    vals.sort(key=lambda v: (-abs(v['contribution']), v['feature']))
    return [{'feature': v['feature'], 'contribution': v['contribution']} for v in vals[:n]]


def action_key(incident_id, kind, target):
    """Idempotency identity of one action of one incident: stable across reassessments (revision 2)."""
    return sha256_obj({'incident_id': incident_id, 'kind': kind, 'target': target})


def _decision_rev2_rules(d, selected):
    p = []
    inc = d['incident']['incident_id']
    for a in d['candidate_actions']:
        if 'idempotency_key' in a and a['idempotency_key'] != action_key(inc, a['kind'], a['target']):
            p.append('action %s: idempotency_key is not action_key(incident_id, kind, target)' % a['action_id'])
    cut = d.get('data_cutoff')
    if cut is not None:
        if ts_epoch(d['incident']['opened_at']) > ts_epoch(cut) + 1e-6:
            p.append('incident.opened_at is after data_cutoff')
    if 'expires_at' in d:
        if (d['expires_at'] is None) != (d['outcome']['kind'] != 'RECOMMEND'):
            p.append('expires_at must be set exactly when the outcome is RECOMMEND')
        if d['expires_at'] is not None and ts_epoch(d['expires_at']) <= ts_epoch(d['decided_at']):
            p.append('expires_at must be after decided_at')
    q = d.get('sequence')
    if q is not None:
        if cut is None:
            p.append('sequence needs data_cutoff')
        if (q['index'] == 0) != (q['previous_decision_sha256'] is None):
            p.append('sequence: previous_decision_sha256 must be null exactly at index 0')
        if (q['index'] == 0) != (q['trigger'] == 'DETECTION'):
            p.append('sequence: trigger DETECTION exactly at index 0')
        if q['final'] != (q['final_reason'] is not None):
            p.append('sequence: final_reason must be set exactly when final')
        ch = q['changes']
        if ch['outcome_after'] != d['outcome']['kind']:
            p.append('sequence.changes.outcome_after is not outcome.kind')
        leading = [h['hypothesis_id'] for h in d['hypotheses'] if h['status'] == 'LEADING']
        if ch['leading_after'] != (leading[0] if leading else None):
            p.append('sequence.changes.leading_after is not the LEADING hypothesis')
        if ch['diagnosis_changed'] != (q['index'] > 0 and ch['leading_before'] != ch['leading_after']):
            p.append('sequence.changes.diagnosis_changed must equal (index > 0 and leading_before != leading_after)')
        sel_key = selected[0].get('idempotency_key') if selected else None
        if ch['action_after'] != sel_key:
            p.append('sequence.changes.action_after is not the SELECTED action idempotency_key')
        if q['index'] == 0 and (ch['leading_before'] is not None or ch['outcome_before'] is not None
                                or ch['action_before'] is not None):
            p.append('sequence: index 0 has no "before" state')
        if q['index'] > 0 and (ch['diagnosis_changed'] or ch['outcome_before'] != ch['outcome_after']
                               or ch['action_before'] != ch['action_after']) and not ch['reasons']:
            p.append('sequence: a changed diagnosis, outcome or action needs at least one reason')
        evs = set(_ids(d['evidence'], 'evidence_id'))
        for x in ch['reasons']:
            if sorted(set(x['evidence_ids']) - evs):
                p.append('sequence.changes.reasons cite unknown evidence')
    for x in d['inputs'].get('rejected_scores', []):
        if x['score_sha256'] in d['inputs']['score_sha256s']:
            p.append('inputs: a score is both used and rejected')
    return p


def sequence_rules(s):
    p = []
    ds = s['decisions']
    if [x['index'] for x in ds] != list(range(len(ds))):
        p.append('decisions: must be indexed 0..n-1 in order')
    cuts = [ts_epoch(x['data_cutoff']) for x in ds]
    if any(b <= a for a, b in zip(cuts, cuts[1:])):
        p.append('decisions: data_cutoff must strictly increase')
    if ds and (ds[0]['trigger'] != 'DETECTION' or any(x['trigger'] != 'SCHEDULED_REASSESSMENT' for x in ds[1:])):
        p.append('decisions: the first is DETECTION, every later one SCHEDULED_REASSESSMENT')
    if len(ds) > 1 + s['schedule']['max_reassessments']:
        p.append('decisions: more reassessments than schedule.max_reassessments')
    if ds and cuts[-1] - cuts[0] > s['schedule']['horizon_s'] + 1e-6:
        p.append('decisions: a reassessment cutoff lies beyond schedule.horizon_s after detection')
    if (s['incident_id'] is None) != (s['final_reason'] == 'NO_INCIDENT'):
        p.append('incident_id is null exactly when final_reason is NO_INCIDENT')
    if s['incident_id'] is None and ds:
        p.append('a sequence without an incident lists no decisions')
    if s['incident_id'] is not None and not ds:
        p.append('a sequence with an incident lists its detection decision')
    return p + _seal_problems(s)


def sequence_problems(s, decisions):
    """Cross-checks between a sequence and its decisions (list in index order): seals, chain, cutoffs, identity."""
    p = []
    if len(decisions) != len(s['decisions']):
        return ['sequence lists %d decisions, %d given' % (len(s['decisions']), len(decisions))]
    prev = None
    for x, d in zip(s['decisions'], decisions):
        i = x['index']
        if problems(d):
            p.append('decision %d is not a valid sealed record' % i)
            continue
        q = d.get('sequence')
        if q is None or q['index'] != i:
            p.append('decision %d does not carry sequence.index %d' % (i, i))
            continue
        if d['seal']['content_sha256'] != x['decision_sha256'] or d['decision_id'] != x['decision_id']:
            p.append('decision %d: seal or id differs from the sequence entry' % i)
        if d['investigation']['trace_sha256'] != x['trace_sha256']:
            p.append('decision %d: trace_sha256 differs from the sequence entry' % i)
        if d.get('data_cutoff') != x['data_cutoff'] or q['trigger'] != x['trigger'] or d['outcome']['kind'] != x['outcome']:
            p.append('decision %d: cutoff, trigger or outcome differs from the sequence entry' % i)
        if q['changes']['leading_after'] != x['leading_hypothesis_id'] or q['changes']['action_after'] != x['selected_action_key']:
            p.append('decision %d: leading hypothesis or selected action differs from the sequence entry' % i)
        if d['incident']['incident_id'] != s['incident_id'] or d['inputs']['brainview_sha256'] != s['brainview_sha256']:
            p.append('decision %d: incident or view differs from the sequence' % i)
        if d['incident']['episode_ref'] != s['episode_ref'] or d['data_state'] != s['data_state'] or d['mode'] != s['mode']:
            p.append('decision %d: episode, data_state or mode differs from the sequence' % i)
        if q['previous_decision_sha256'] != (prev['seal']['content_sha256'] if prev else None):
            p.append('decision %d: previous_decision_sha256 does not name decision %d' % (i, i - 1))
        if prev is not None:
            pc = prev['sequence']['changes']
            c = q['changes']
            if (c['leading_before'], c['outcome_before'], c['action_before']) != (pc['leading_after'], pc['outcome_after'], pc['action_after']):
                p.append('decision %d: "before" state is not decision %d\'s "after" state' % (i, i - 1))
        if q['final'] != (i == len(decisions) - 1) or (q['final'] and q['final_reason'] != s['final_reason']):
            p.append('decision %d: only the last decision is final, with the sequence final_reason' % i)
        prev = d
    return p


# ---------------------------------------------------------------- score admission (revision 2)

SCORE_REJECTIONS = ('SCHEMA_OR_RULES_INVALID', 'SEAL_INVALID', 'UNBOUND', 'VIEW_MISMATCH', 'EPISODE_MISMATCH',
                    'SUBJECT_MISMATCH', 'WINDOW_OUTSIDE_VIEW', 'FUTURE_DATA', 'STALE', 'DATA_STATE_INCOMPATIBLE',
                    'ARTIFACT_UNVERIFIED', 'EXPERIMENTAL_SHADOW_NOT_DECISION_EVIDENCE')
# evidence classes of odys.model.score.v1 parity_evidence whose scores are observation only (2026-11-24): a score of such a
# class is recorded and shown, never admitted as decision evidence. Listed by name: a future class is not refused by default.
EXPERIMENTAL_EVIDENCE_CLASSES = ('M5_SHADOW_COMPUTATIONAL_PARITY',)


def score_admission(rec, brainview_sha256, episode_ref, data_state, cutoff, subject=None, view_window=None,
                    max_age_s=None):
    """(None, None) if score record rec may be evidence for a decision with these inputs at observation cutoff
    `cutoff`, else (reason, detail). The single gate every consumer (Brain, evaluator, Mission Control) applies:

      SEAL_INVALID / SCHEMA_OR_RULES_INVALID   not a valid sealed odys.model.score.v1 record
      UNBOUND                 no binding: nothing says which view, subject or window it describes
      VIEW_MISMATCH           bound to a different Brain-safe view (by hash)
      EPISODE_MISMATCH        bound to a different episode
      SUBJECT_MISMATCH        `subject` ({kind, id}) given and the score describes another one
      WINDOW_OUTSIDE_VIEW     `view_window` ({start, end}) given and the score window is not inside it
      FUTURE_DATA             the score window ends, or its inputs were observed, after the cutoff
      STALE                   `max_age_s` given and the score window ended longer than that before the cutoff
      DATA_STATE_INCOMPATIBLE data_state differs (SYNTHETIC never enters REPLAY or LIVE; REPLAY never enters LIVE)
      ARTIFACT_UNVERIFIED     a SCORED record whose model artifact hash was not verified
      EXPERIMENTAL_SHADOW_NOT_DECISION_EVIDENCE  a valid record whose parity_evidence names an experimental class
                              (EXPERIMENTAL_EVIDENCE_CLASSES): observation only, never decision evidence
    """
    if not isinstance(rec, dict) or rec.get('schema') != 'odys.model.score.v1':
        return 'SCHEMA_OR_RULES_INVALID', 'not an odys.model.score.v1 record'
    if schema_problems(rec, 'odys.model.score.v1'):
        return 'SCHEMA_OR_RULES_INVALID', schema_problems(rec, 'odys.model.score.v1')[0]
    if _seal_problems(rec):
        return 'SEAL_INVALID', 'seal does not match the record content'
    rp = score_rules(rec)
    if rp:
        return 'SCHEMA_OR_RULES_INVALID', rp[0]
    b = rec.get('binding')
    if b is None:
        return 'UNBOUND', 'score record has no binding (revision 2)'
    if b['brainview_sha256'] != brainview_sha256:
        return 'VIEW_MISMATCH', 'bound to view %s, decision view %s' % (b['brainview_sha256'][:12], brainview_sha256[:12])
    if b['episode_ref'] != episode_ref:
        return 'EPISODE_MISMATCH', 'bound to episode %s' % b['episode_ref']
    if subject is not None and b['subject'] != subject:
        return 'SUBJECT_MISMATCH', 'describes %s %s, not %s %s' % (b['subject']['kind'], b['subject']['id'],
                                                                 subject['kind'], subject['id'])
    wf, wt, ot, c = (ts_epoch(b['window']['from']), ts_epoch(b['window']['to']), ts_epoch(b['observed_through']),
                     ts_epoch(cutoff))
    if view_window is not None and (wf < ts_epoch(view_window['start']) - 1e-6 or wt > ts_epoch(view_window['end']) + 1e-6):
        return 'WINDOW_OUTSIDE_VIEW', 'score window is not inside the view window'
    if wt > c + 1e-6 or ot > c + 1e-6:
        return 'FUTURE_DATA', 'score window ends %s / observed through %s, after cutoff %s' % (
            b['window']['to'], b['observed_through'], cutoff)
    if max_age_s is not None and c - wt > max_age_s + 1e-6:
        return 'STALE', 'score window ended %.1f s before the cutoff (max %.1f s)' % (c - wt, max_age_s)
    if rec['data_state'] != data_state:
        return 'DATA_STATE_INCOMPATIBLE', 'score data_state %s, decision data_state %s' % (rec['data_state'], data_state)
    if rec['status'] == 'SCORED' and not rec['artifact']['hash_verified']:
        return 'ARTIFACT_UNVERIFIED', 'SCORED with an unverified model artifact'
    pe = rec.get('parity_evidence')
    if isinstance(pe, dict) and pe.get('class') in EXPERIMENTAL_EVIDENCE_CLASSES:
        return 'EXPERIMENTAL_SHADOW_NOT_DECISION_EVIDENCE', 'score under an experimental evidence class (%s): recorded for observation only, never evidence for a decision' % pe['class']
    return None, None


def select_scores(records, brainview_sha256, episode_ref, data_state, cutoff, view_window=None, max_age_s=None,
                  list_future=True, counts=None):
    """Admit score records for one decision. Returns (latest, rejected):
    latest   {(stream_id, subject_kind, subject_id): record} the admitted record whose window ends last at or
             before the cutoff, per stream and subject (a score is evidence only for its own subject)
    rejected [{'score_sha256', 'reason', 'detail'}] every refused record, in input order, keyed by the record's own
             content hash (a tampered copy never collides with the genuine record whose seal it claims)
    list_future=False leaves correctly bound records that are merely not yet due (FUTURE_DATA, and valid in every other
    respect) out of `rejected`; pass a dict as `counts` to receive {reason: n} for every refusal, listed or not."""
    latest, rejected, seen = {}, [], set()
    for rec in records:
        reason, detail = score_admission(rec, brainview_sha256, episode_ref, data_state, cutoff,
                                         view_window=view_window, max_age_s=max_age_s)
        if reason is not None:
            if counts is not None:
                counts[reason] = counts.get(reason, 0) + 1
            if reason == 'FUTURE_DATA' and not list_future:
                continue
            key = content_sha256(rec) if isinstance(rec, dict) else sha256_obj(rec)
            if key not in seen:
                seen.add(key)
                rejected.append({'score_sha256': key, 'reason': reason, 'detail': detail})
            continue
        b = rec['binding']
        k = (rec['stream']['stream_id'], b['subject']['kind'], b['subject']['id'])
        if k not in latest or ts_epoch(b['window']['to']) > ts_epoch(latest[k]['binding']['window']['to']):
            latest[k] = rec
    return latest, rejected


def decision_trace_problems(d, t):
    """Cross-checks between a decision and the investigation trace it names."""
    p = []
    inv = d['investigation']
    if t['trace_id'] != inv['trace_id'] or t['decision_id'] != d['decision_id']:
        p.append('trace and decision do not name each other')
    if t['incident_id'] != d['incident']['incident_id']:
        p.append('trace incident_id differs from the decision incident')
    if inv['trace_sha256'] != t['seal']['content_sha256']:
        p.append('decision.investigation.trace_sha256 is not the trace seal')
    if inv['rounds'] != len(t['rounds']) or inv['queries'] != sum(len(x['queries']) for x in t['rounds']):
        p.append('decision round/query counts differ from the trace')
    if inv['termination'] != t['termination']:
        p.append('decision termination differs from the trace')
    if ts_epoch(t['ended_at']) > ts_epoch(d['decided_at']):
        p.append('the investigation ended after the decision')
    evs, hys = set(_ids(d['evidence'], 'evidence_id')), {h['hypothesis_id']: h for h in d['hypotheses']}
    last = {}
    for x in t['rounds']:
        for q in x['queries']:
            if sorted(set(q['evidence_ids']) - evs):
                p.append('query %s produced evidence absent from the decision' % q['query_id'])
            if sorted(set(q['purpose_hypothesis_ids']) - set(hys)):
                p.append('query %s targets unknown hypotheses' % q['query_id'])
        for u in x['hypothesis_updates']:
            if u['hypothesis_id'] not in hys:
                p.append('update names unknown hypothesis %s' % u['hypothesis_id'])
                continue
            if u['hypothesis_id'] in last and abs(u['prior'] - last[u['hypothesis_id']]) > 1e-9:
                p.append('update prior for %s is not the previous posterior' % u['hypothesis_id'])
            last[u['hypothesis_id']] = u['posterior']
            if sorted(set(u['evidence_ids']) - evs):
                p.append('update for %s cites evidence absent from the decision' % u['hypothesis_id'])
    for hid, post in last.items():
        if abs(hys[hid]['posterior'] - post) > 1e-9:
            p.append('hypothesis %s posterior differs from its last trace update' % hid)
    return p


RULES = {'odys.model.features.v1': features_rules, 'odys.model.score.v1': score_rules,
         'odys.decision.v2': decision_rules, 'odys.investigation.trace.v1': trace_rules,
         'odys.decision.sequence.v1': sequence_rules}


def problems(record):
    """All problems with one record: schema first, then cross-field rules (only when the shape is valid)."""
    name = record.get('schema') if isinstance(record, dict) else None
    if name not in RULES:
        return ['schema: %r is not one of %s' % (name, list(CONTRACTS))]
    p = schema_problems(record, name)
    return p or RULES[name](record)


def main(argv):
    if len(argv) >= 2 and argv[0] == 'check':
        recs = []
        for a in argv[1:3]:
            with open(a) as fh:
                recs.append(json.load(fh))
        out = []
        for a, r in zip(argv[1:3], recs):
            out += ['%s: %s' % (a, x) for x in problems(r)]
        if len(recs) == 2 and not out:
            d, t = sorted(recs, key=lambda r: r['schema'] != 'odys.decision.v2')
            out += ['decision+trace: %s' % x for x in decision_trace_problems(d, t)]
        print('\n'.join(out) if out else 'VALID')
        return 1 if out else 0
    if len(argv) == 2 and argv[0] == 'seal':
        with open(argv[1]) as fh:
            print(json.dumps(seal(json.load(fh)), indent=1, sort_keys=True))
        return 0
    print(__doc__)
    return 2


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
