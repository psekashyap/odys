"""The Q01-shaped tolerance record: strict decoding and validation, independently of the Go q01 package.

Contracts known here: arena.d9.q01.v1 / v2 / v3 (tolerances schema v1-v3). A record of any other contract (for example the coming
contract 4 mechanism-metric schema) is refused by this version until its validator is registered with register_contract(), so an
unknown record can never be judged under an older contract's rules.
"""
import hashlib
import math
import re

from . import gojson
from . import metrics as metric_registry

CONTRACT_V1, CONTRACT_V2, CONTRACT_V3, CONTRACT_V4 = 'arena.d9.q01.v1', 'arena.d9.q01.v2', 'arena.d9.q01.v3', 'arena.d9.q01.v4'
SCHEMAS = {CONTRACT_V1: ('arena.d9.q01-tolerances.v1', 'arena.d9.q01-verdict.v1'),
           CONTRACT_V2: ('arena.d9.q01-tolerances.v2', 'arena.d9.q01-verdict.v2'),
           CONTRACT_V3: ('arena.d9.q01-tolerances.v3', 'arena.d9.q01-verdict.v3'),
           CONTRACT_V4: ('arena.d9.q01-tolerances.v4', 'arena.d9.q01-verdict.v4')}
PREREGISTERED = 'PREREGISTERED'
EPISODE_INTERNAL_V1 = 'EPISODE_INTERNAL_V1'
ANCHOR_APPLIED, ANCHOR_CLEARED = 'applied', 'cleared'
OP_AT_LEAST, OP_AT_MOST = '>=', '<='
CONFIRMATION_RECORDED = 'RECORDED'
ANCHORED_ACTUATORS = {'F-POD-CRASH': 'crashed_path_ops'}
ANCHORED_RECOVERY_CRITERIA = {'F-POD-CRASH': ('target_non2xx_ratio_delta', OP_AT_MOST, 0.05)}

# Strict shape of the record (unknown fields refused at every level, encoding/json DisallowUnknownFields).
F, I, S, B = 'float', 'int', 'str', 'bool'
_STAT = {'non2xx_abs_delta': F, 'p95_rel_delta': F, 'queue_depth_factor': F, 'queue_depth_add': F, 'require_targets_up': B}
_CHECK = ('ptr', {'id': S, 'h0': S, 'h1': S, 'direction': S, 'test': S,
                  'alpha_allocated': {'holm_family': S, 'family_alpha': F, 'm': I, 'design_alpha': F, 'rank_rule': S},
                  'n_required': {'value': I, 'unit': S}, 'n_effective_inflation': ('ptr', F), 'p0': ('ptr', F),
                  'slow_threshold_s': ('ptr', F), 'threshold_s': ('ptr', F),
                  'non_inferiority': ('ptr', {'rho': F, 'nominal': F, 'bar': F}),
                  'guard': ('ptr', B),         # I4 / I10 1.7: absent = false
                  'on_fail': S,                 # 1.7: REJECT | INCONCLUSIVE ('' = absent = REJECT); 1.8: INCONCLUSIVE on guards only
                  'tolerance_ref': S,           # guard_checks: the contract check's gate_a_departure.v1 line (bound equal)
                  'role': S,                    # stationarity_checks only: baseline | stationarity (= the contract check's role)
                  'error_ppm': ('ptr', F),   # I10 1.5: binomial_fraction_consistency's injected error rate
                  'histogram_resolution': ('ptr', {'applies': B, 'bounds_s': ('ptr', ('list', F))})})   # M-1: = the contract check's   # PROVISIONAL guard marker (episode-baseline vs Gate-A guard check)
_CRIT = {'metric': S, 'op': S, 'value': F, 'check': _CHECK}   # check: contract v4 only
_FAMILY = {'effect_window': {'from': S, 'start_offset_seconds': F, 'to': S, 'end_offset_seconds': F},
           'effect': ('list', _CRIT), 'recovery': ('list', _CRIT)}
SPEC = {'schema': S, 'contract': S, 'status': S, 'preregistered_by': S, 'preregistered_at': S, 'campaign_id': S, 'cluster_uid': S,
        'baseline_reference': S,
        'telemetry': {'min_samples': I, 'max_gap_seconds': F},
        'timing': {k: F for k in ('min_baseline_seconds', 'min_pre_injection_seconds', 'pre_injection_seconds', 'min_effect_seconds',
                                  'min_recovery_seconds', 'max_clock_skew_seconds', 'min_gate_a_gap_seconds')},
        'baseline': {'max_non2xx_ratio': F, 'max_queue_depth': F, 'require_targets_up': B, 'min_requests_per_second': F},
        'pre_injection': _STAT, 'post_recovery': _STAT,
        'families': ('map', _FAMILY),
        'recovery_observation': ('ptr', {'start_offset_seconds': F}),
        'anchored_recovery': ('ptr', {'actuators': ('list', S), 'max_effect_after_removal_seconds': F, 'confirmation_evidence': S}),
        'queue_drain': ('ptr', {'drain_seconds': F, 'require_consumption': ('ptr', B)}),
        # contract v4 members (refused by v1-v3)
        'shape': ('ptr', {'scenario_shape': S, 'fault_count': I}),
        'derivation': ('ptr', {'derivation_sha256': S, 'policy_sha256': S, 'frozen_at': S}),
        'recovery_anchor': ('ptr', {'mode': S, 'tail_s': I, 'max_inflight_s': ('ptr', F), 'max_inflight_provenance': S}),   # I5 1.6
        'guard_checks': ('list', _CRIT),   # 1.7: the record's guard checks (gate_a_departure), judged as Q01-GUARD:<id>
        'stationarity_checks': ('list', _CRIT),   # the contract's non-guard baseline / stationarity checks, Q01-STATIONARITY:<id>
        'content_sha256': S}


class ToleranceError(ValueError):
    pass


def _zero(spec):
    if isinstance(spec, dict):
        return {k: _zero(v) for k, v in spec.items()}
    if isinstance(spec, tuple):
        return None if spec[0] == 'ptr' else ({} if spec[0] == 'map' else [])
    return {F: 0.0, I: 0, S: '', B: False}[spec]


def decode(v, spec, path='record'):
    """Strict decode of v into spec (null leaves the zero value; a pointer stays None)."""
    if isinstance(spec, tuple):
        kind, inner = spec
        if v is None:
            return _zero(spec)
        if kind == 'ptr':
            return decode(v, inner, path)
        if kind == 'list':
            if not isinstance(v, list):
                raise ToleranceError('%s: not an array' % path)
            return [decode(x, inner, '%s[%d]' % (path, i)) for i, x in enumerate(v)]
        if not isinstance(v, dict):
            raise ToleranceError('%s: not an object' % path)
        return {k: decode(x, inner, '%s.%s' % (path, k)) for k, x in v.items()}
    if isinstance(spec, dict):
        if v is None:
            return _zero(spec)
        if not isinstance(v, dict):
            raise ToleranceError('%s: not an object' % path)
        out = _zero(spec)
        for k, x in v.items():
            name = k if k in spec else next((f for f in spec if f.lower() == k.lower()), None)
            if name is None:
                raise ToleranceError('%s: unknown field %r' % (path, k))
            out[name] = decode(x, spec[name], '%s.%s' % (path, name))
        return out
    if v is None:
        return _zero(spec)
    ok = {F: gojson.is_number(v), I: isinstance(v, int) and not isinstance(v, bool), S: isinstance(v, str), B: isinstance(v, bool)}[spec]
    if not ok:
        raise ToleranceError('%s: %r is not a %s' % (path, v, spec))
    return float(v) if spec == F else v


def parse(raw):
    """Decode one record from bytes (first JSON value, unknown fields refused); returns the decoded record (not yet validated)."""
    try:
        doc = gojson.first_value(raw)
    except gojson.DecodeError as e:
        raise ToleranceError('q01 tolerances: %s' % e)
    rec = decode(doc, SPEC)
    if isinstance(doc, dict) and doc.get('content_sha256') is not None:
        from .. import common
        rec['_content_ok'] = common.verify_stamp(doc)
    return rec


def load(path, pinned_sha256=None):
    """(record, sha256, problems): the record at path, its byte hash, and the validation problems (empty: valid)."""
    with open(path, 'rb') as f:
        raw = f.read()
    sha = hashlib.sha256(raw).hexdigest()
    if pinned_sha256 is not None and sha != pinned_sha256:
        raise ToleranceError('q01 tolerances %s: sha256 %s, pinned %s' % (path, sha, pinned_sha256))
    rec = parse(raw)
    return rec, sha, validate(rec)


_EXTRA_CONTRACTS = {}


def register_contract(contract, tolerances_schema, verdict_schema, validator):
    """Register a later tolerance contract (contract 4 mechanism metrics) with its own validator(record) -> [problems]."""
    _EXTRA_CONTRACTS[contract] = (tolerances_schema, verdict_schema, validator)


def known_contract(c):
    return c in SCHEMAS or c in _EXTRA_CONTRACTS


def verdict_schema(c):
    if c in _EXTRA_CONTRACTS:
        return _EXTRA_CONTRACTS[c][1]
    return SCHEMAS.get(c, SCHEMAS[CONTRACT_V1])[1]


def judges_recovery_observation(c):
    return c in (CONTRACT_V2, CONTRACT_V3, CONTRACT_V4)


def carries_v3_rules(c):
    return c in (CONTRACT_V3, CONTRACT_V4)


def excludes_no_change(c):
    return metric_registry.excludes_no_change(c['metric'], c['op'], c['value'])


def _rfc3339(s):
    try:
        t = gojson.GoTime.parse(s)
    except gojson.DecodeError:
        return False
    return not t.is_zero()


def validate(t):
    """Every reason the record is unsigned, unbound, incomplete or nonsensical (empty list: valid)."""
    c = t.get('contract')
    if c in _EXTRA_CONTRACTS:
        return list(_EXTRA_CONTRACTS[c][2](t))
    why = []

    def bad(msg, *a):
        why.append(msg % a if a else msg)

    v1 = (t['schema'], c) == (SCHEMAS[CONTRACT_V1][0], CONTRACT_V1)
    v2 = (t['schema'], c) == (SCHEMAS[CONTRACT_V2][0], CONTRACT_V2)
    v3only = (t['schema'], c) == (SCHEMAS[CONTRACT_V3][0], CONTRACT_V3)
    v4 = (t['schema'], c) == (SCHEMAS[CONTRACT_V4][0], CONTRACT_V4)
    v3 = v3only or v4   # v4 carries v3's rule set
    if not (v1 or v2 or v3):
        bad('schema %r / contract %r is not a contract this evaluator knows (v1-v4; register a later contract explicitly)', t['schema'], c)
    if t['status'] != PREREGISTERED:
        bad('status %r: only a PREREGISTERED record is accepted', t['status'])
    by = t['preregistered_by']
    if not re.search(r'\S', by) or by.strip() != by or 'HUMAN' in by.upper():
        bad('preregistered_by %r is not a named human', by)
    if not _rfc3339(t['preregistered_at']):
        bad('preregistered_at %r is not an RFC 3339 instant', t['preregistered_at'])
    if not t['campaign_id'] or not t['cluster_uid']:
        bad('campaign_id and cluster_uid must bind the record to one campaign')
    if t['baseline_reference'] != EPISODE_INTERNAL_V1:
        bad('baseline_reference %r is not %s', t['baseline_reference'], EPISODE_INTERNAL_V1)

    def pos(name, v):
        if not (v > 0) or math.isinf(v):
            bad('%s must be > 0 (got %r)', name, v)

    def nonneg(name, v):
        if not (v >= 0) or math.isinf(v):
            bad('%s must be >= 0 (got %r)', name, v)

    tel, tm, base = t['telemetry'], t['timing'], t['baseline']
    if tel['min_samples'] < 2:
        bad('telemetry.min_samples must be >= 2')
    pos('telemetry.max_gap_seconds', tel['max_gap_seconds'])
    for k in ('min_baseline_seconds', 'min_pre_injection_seconds', 'pre_injection_seconds', 'min_effect_seconds', 'min_recovery_seconds',
              'max_clock_skew_seconds'):
        pos('timing.' + k, tm[k])
    if tm['min_pre_injection_seconds'] > tm['pre_injection_seconds']:
        bad('timing.min_pre_injection_seconds exceeds pre_injection_seconds')
    nonneg('baseline.max_non2xx_ratio', base['max_non2xx_ratio'])
    nonneg('baseline.max_queue_depth', base['max_queue_depth'])
    nonneg('baseline.min_requests_per_second', base['min_requests_per_second'])
    for name in ('pre_injection', 'post_recovery'):
        s = t[name]
        nonneg(name + '.non2xx_abs_delta', s['non2xx_abs_delta'])
        nonneg(name + '.p95_rel_delta', s['p95_rel_delta'])
        if not (s['queue_depth_factor'] >= 1):
            bad('%s.queue_depth_factor must be >= 1', name)
        nonneg(name + '.queue_depth_add', s['queue_depth_add'])
    shortest = min(tm['min_baseline_seconds'], tm['min_pre_injection_seconds'], tm['min_effect_seconds'], tm['min_recovery_seconds'])
    if tel['max_gap_seconds'] >= shortest:
        bad('telemetry.max_gap_seconds must be shorter than the shortest minimum window')
    if tm['max_clock_skew_seconds'] >= tm['min_effect_seconds']:
        bad('timing.max_clock_skew_seconds must be shorter than timing.min_effect_seconds')
    pos('timing.min_gate_a_gap_seconds', tm['min_gate_a_gap_seconds'])
    pos('baseline.min_requests_per_second', base['min_requests_per_second'])
    if base['max_non2xx_ratio'] >= 1:
        bad('baseline.max_non2xx_ratio must be < 1')
    for name in ('pre_injection', 'post_recovery'):
        if t[name]['non2xx_abs_delta'] >= 1 or t[name]['p95_rel_delta'] >= 1:
            bad('%s: non2xx_abs_delta and p95_rel_delta must be < 1', name)
    ro = t['recovery_observation']
    if v1 and ro is not None:
        bad('recovery_observation is not a v1 field')
    elif (v2 or v3) and ro is None:
        bad('recovery_observation is required by %s', c)
    elif v2 or v3:
        pos('recovery_observation.start_offset_seconds', ro['start_offset_seconds'])
        if not (ro['start_offset_seconds'] > tm['max_clock_skew_seconds']):
            bad('recovery_observation.start_offset_seconds must exceed timing.max_clock_skew_seconds')
    qd, ar = t['queue_drain'], t['anchored_recovery']
    if v3only and ar is None and qd is None:
        bad('a v3 record needs anchored_recovery or queue_drain')
    if not v3 and qd is not None:
        bad('queue_drain is a v3 field')
    elif v3 and qd is not None:
        if not (qd['drain_seconds'] > tm['max_clock_skew_seconds']) or math.isinf(qd['drain_seconds']):
            bad('queue_drain.drain_seconds must exceed timing.max_clock_skew_seconds')
        if ro is not None and qd['drain_seconds'] > ro['start_offset_seconds']:
            bad('queue_drain.drain_seconds must not exceed recovery_observation.start_offset_seconds')
        if qd['require_consumption'] is not True:
            bad('queue_drain.require_consumption must be true')
    if not v3 and ar is not None:
        bad('anchored_recovery is a v3 field')
    elif v3 and ar is not None:
        if not ar['actuators']:
            bad('anchored_recovery.actuators names no actuator')
        seen = set()
        for a in ar['actuators']:
            if a in seen:
                bad('anchored_recovery.actuators: %s twice', a)
            seen.add(a)
            if a not in ANCHORED_ACTUATORS:
                bad('anchored_recovery.actuators: %s is not a known self-clearing actuator', a)
            fam = t['families'].get(a)
            if fam is None:
                bad('anchored_recovery.actuators: %s has no families entry', a)
            req = ANCHORED_RECOVERY_CRITERIA.get(a)
            if req and fam is not None and not any(x['metric'] == req[0] and x['op'] == req[1] and 0 <= x['value'] <= req[2]
                                                   for x in fam['recovery']):
                bad('anchored_recovery.actuators: families.%s.recovery must carry %s %s v with 0 <= v <= %g', a, *req)
        pos('anchored_recovery.max_effect_after_removal_seconds', ar['max_effect_after_removal_seconds'])
        if ar['confirmation_evidence'] != CONFIRMATION_RECORDED:
            bad('anchored_recovery.confirmation_evidence must be RECORDED')
    if not t['families']:
        bad('families: no actuator has a pre-registered effect threshold')
    for fid in sorted(t['families']):
        f = t['families'][fid]
        w = f['effect_window']
        if w['from'] not in (ANCHOR_APPLIED, ANCHOR_CLEARED) or w['to'] not in (ANCHOR_APPLIED, ANCHOR_CLEARED):
            bad('families.%s.effect_window anchors must be applied or cleared', fid)
        if w['from'] == w['to'] and w['end_offset_seconds'] <= w['start_offset_seconds']:
            bad('families.%s.effect_window is empty or inverted', fid)
        if not f['effect']:
            bad('families.%s has no effect criterion', fid)
        elif not v4 and not any(excludes_no_change(x) for x in f['effect']):
            bad('families.%s: no effect criterion excludes the no-change value', fid)
        for i, x in enumerate(f['effect'] + f['recovery']):
            if not v4 and not metric_registry.known(x['metric'], c):
                bad('families.%s criterion %d: unknown metric %r', fid, i, x['metric'])
            if not v4 and x.get('check') is not None:
                bad('families.%s criterion %d: check is a v4 field', fid, i)
            if x['op'] not in (OP_AT_LEAST, OP_AT_MOST):
                bad('families.%s criterion %d: op %r', fid, i, x['op'])
            if math.isnan(x['value']) or math.isinf(x['value']):
                bad('families.%s criterion %d: value %r', fid, i, x['value'])
    if v4:
        from . import q01_contract as v4mod
        why.extend(v4mod.validate_extra(t))
    elif any(t.get(k) for k in ('shape', 'derivation', 'content_sha256', 'recovery_anchor', 'guard_checks', 'stationarity_checks')):
        bad('shape, derivation, recovery_anchor, guard_checks, stationarity_checks and content_sha256 are v4 fields; a %s record has none', c)
    return why
