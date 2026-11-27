"""The V2 independent evaluation: preconditions, independent Q01 checks, driver agreement, disposition.

Input  I4 odys.factory.v2.experiment-contract.v2 (iface/contract.py; validated by contract.validate) with its compiled tolerance
       record, the sealed stage, the v2-q01 subject, the I9 evidence identity (iface/identity.py) and the driver's v2-q01 verdict.
Output I6 odys.factory.v2.evaluation-result.v1 (iface/evaluation.py; every record validated by evaluation.validate and stamped
       with common.stamp). contract_sha256 is always the contract's scientific_sha256 (contract.scientific_sha256, recomputed).

Preconditions (each failure is INVALID with a named reason; no verdict is issued on failed evidence):
  CONTRACT    contract.validate (schema, stamp, scientific_sha256, lifecycle order, Holm allocation, no V1 record governing ...),
              the contract names this evaluator and version, it is single-fault and its member is the subject's
              (actuator, target service / slot);
  TOLERANCES  the record's bytes hash to acceptance.tolerances.sha256, its schema is acceptance.tolerances.schema, it is not a V1
              C12 / C13 record (contract.V1_RECORD_SHAS: comparative references only), a v4 record's derivation shas are the
              contract's and it was frozen no later than the contract; every acceptance.checks[] criterion is the record's;
  SEAL        canonical SHA256SUMS hashing to the stage seal, listing exactly the stage's files; every consumed byte re-hashed;
  IDENTITY    identity.validate, its contract_sha256 = the scientific sha, its stage seals include the stage's, seed / episode =
              the subject's;
  LIFECYCLE   tolerances preregistered_at <= freeze_at < the stage's application instants (journal and manifest), and a
              recorded admission precedes the application.
  GATE_A      (gate_a_departure.v1, gate on) a guard's judged window is not its pinned length_s (an independent FAIL 'INVALID:');
  GATE_A_VERIFY (gate on) a pinned line's reference, se, nu, blocks or variances differ (> 1e-9 relative) from section 5 on the
              measurement stage's sealed Gate-A series; absent series are named in reasons (GATE_A_SERIES_ABSENT), not verified.
Disposition (iface/evaluation.py rules): INVALID on a failed precondition, an absent driver verdict or any disagreement; else
REJECT on a FAIL check, INCONCLUSIVE on a MISSING check, TRAINABLE when every check PASSes and the driver reproduces it.
I6 check rows: one row per Q01 check (verdict only; v4 criterion rows also carry the metric value), one row per recorded value
(<check id>#<value key>), and for a v1-v3 record one CONTRACT:<check id> row per contract acceptance check (the contract's
criterion applied to each side's value).
"""
import datetime
import hashlib
import json
import os
import re

from .. import common
from ..iface import contract as i4
from ..iface import evaluation as i6
from ..iface import identity as i9
from . import gojson
from . import q01
from . import seal
from . import tolerances as T

EVALUATOR_ID = 'odys-v2-independent-evaluator'
EVALUATOR_VERSION = '1'
RESULT_SCHEMA = i6.SCHEMA
TRAINABLE, REJECT, INVALID, INCONCLUSIVE = 'TRAINABLE', 'REJECT', 'INVALID', 'INCONCLUSIVE'
REL_TOL = 1e-9
ZERO_SHA = '0' * 64
DRIVER_TOOL = 'arena/cmd/v2-q01'


def source_sha256():
    """sha256 over the evaluator's own non-test sources (name and content): I6 evaluator.source_sha256."""
    here = os.path.dirname(os.path.abspath(__file__))
    h = hashlib.sha256()
    for n in sorted(os.listdir(here)):
        if n.endswith('.py'):
            with open(os.path.join(here, n), 'rb') as f:
                h.update(('%s\0%s\n' % (n, hashlib.sha256(f.read()).hexdigest())).encode())
    return h.hexdigest()


def _now():
    return datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


def _num(v):
    return isinstance(v, (int, float)) and not isinstance(v, bool)


def _status(s):
    return s if s in i6.CHECK_VERDICTS else 'MISSING'


def _row(cid, metric, dv, iv, dverdict, verdict, detail=''):
    tol = REL_TOL * max(1.0, abs(iv)) if (dv is not None and iv is not None) else 0.0
    r = {'id': cid, 'metric': metric, 'driver_value': dv, 'independent_value': iv, 'agreement_tolerance': tol,
         'driver_verdict': dverdict, 'verdict': verdict, 'agree': dverdict == verdict and i6.values_agree(dv, iv, tol)}
    if detail:
        r['detail'] = detail[:4000]
    return r


def _criterion_metric(tol, cid):
    """The metric of a v4 criterion check id (<group>:<check.id>), else None."""
    if tol is None or tol.get('contract') != T.CONTRACT_V4 or ':' not in cid:
        return None
    want = cid.split(':', 1)[1]
    for f in tol['families'].values():
        for c in f['effect'] + f['recovery']:
            if (c.get('check') or {}).get('id') == want:
                return c['metric']
    return None


def rows(indep, driver, tol):
    """I6 check rows and the structural reasons (ids, order, verdict identity) a per-row comparison cannot express."""
    out, why = [], []
    dch = [c for c in (driver.get('checks') or []) if isinstance(c, dict)]
    dmap = {c.get('id'): c for c in dch}
    if [c['id'] for c in indep['checks']] != [c.get('id') for c in dch]:
        why.append('DRIVER_DISAGREEMENT: check ids / order differ (independent %s, driver %s)' % (
            [c['id'] for c in indep['checks']], [c.get('id') for c in dch]))
    seen = set()
    for c in indep['checks']:
        d = dmap.get(c['id'])
        dstat = _status(d.get('status')) if d else 'MISSING'
        dvals = d.get('values') if d and isinstance(d.get('values'), dict) else {}
        metric = _criterion_metric(tol, c['id'])
        ivals = c['values']
        detail = c['detail'] if c['status'] != 'PASS' else ''
        if d is None:
            detail = ('absent in the driver verdict; ' + detail).strip('; ')
        elif d.get('status') not in i6.CHECK_VERDICTS:
            detail = ('driver status %r; %s' % (d.get('status'), detail)).strip('; ')
        dv = dvals.get('value') if metric else None   # a v4 criterion check's value is Values["value"]
        out.append(_row(c['id'], metric, dv if _num(dv) else None, ivals.get('value') if metric else None, dstat, c['status'], detail))
        for k in sorted(set(ivals) | set(dvals)):
            if metric is not None and k == 'value':
                continue
            dvk = dvals.get(k)
            out.append(_row('%s#%s' % (c['id'], k), None, dvk if _num(dvk) else None, ivals.get(k), dstat, c['status']))
        seen.add(c['id'])
    for d in dch:
        if d.get('id') not in seen:
            out.append(_row(str(d.get('id')), None, None, None, _status(d.get('status')), 'MISSING', 'absent in the independent verdict'))
            why.append('DRIVER_DISAGREEMENT: the driver judged %r, which the independent evaluation did not' % d.get('id'))
    for k in ('schema', 'contract', 'episode_id', 'actuator_id', 'tolerances_sha256', 'outcome'):
        if indep.get(k) != driver.get(k):
            why.append('DRIVER_DISAGREEMENT: verdict %s independent %r, driver %r' % (k, indep.get(k), driver.get(k)))
    return out, why


def _crit_ok(op, value, v):
    return (op == '>=' and v >= value) or (op == '<=' and v <= value)


def contract_rows(checks, indep, driver):
    """CONTRACT:<id> rows for a v1-v3 record: each contract acceptance check's criterion applied to each side's metric value."""
    out = []
    group = {'effect': 'Q01-EFFECT', 'recovery': 'Q01-FAMILY-RECOVERY'}
    for k in checks:
        g = group.get(k['role'])
        if g is None:
            continue

        def side(verdict):
            c = next((x for x in (verdict or {}).get('checks') or [] if isinstance(x, dict) and x.get('id') == g), None)
            v = ((c or {}).get('values') or {}).get(k['metric'])
            if not _num(v):
                return None, 'MISSING'
            return v, 'PASS' if _crit_ok(k['criterion']['op'], k['criterion']['value'], v) else 'FAIL'
        iv, ist = side(indep)
        dv, dst = side(driver)
        out.append(_row('CONTRACT:' + k['id'], k['metric'], dv, iv, dst, ist,
                        '' if ist == 'PASS' else '%s %s %g (contract check)' % (k['metric'], k['criterion']['op'], k['criterion']['value'])))
    return out


# I4 rev 1.3 (REVIEW-STATISTICAL-GEN-A M-3 / M-6 / m-4): iface contract.validate (1.3) is applied unchanged, and the evaluator
# restates the 1.3 rules independently (policy_adoption, measurement_seal, family_wise.method holm | bonferroni, rank_rule
# bonferroni | holm_stepdown, one rank rule per holm_family); acceptance.tolerances.path is optional and outside the scientific
# view (contract.scientific_sha256 from iface), so the record is bound by sha only.
RANK_RULES = ('bonferroni', 'holm_stepdown')
FAMILY_WISE_METHODS = ('bonferroni', 'holm')


def _hexsha(v):
    return isinstance(v, str) and len(v) == 64 and all(ch in '0123456789abcdef' for ch in v)


def _ts(v):
    try:
        t = gojson.GoTime.parse(v) if isinstance(v, str) else None
    except gojson.DecodeError:
        t = None
    return t if t is not None and not t.is_zero() else None


def contract_problems(c):
    """iface contract.validate (I4 1.3) plus the evaluator's independent restatement of the 1.3 rules."""
    probs = list(i4.validate(c))   # the full iface validation, never filtered (REVIEW-GEN-F-2960a99 B-1)
    if c.get('status') not in ('FROZEN', 'ADMITTED'):
        # only a frozen contract governs an episode (B-2); a DRAFT is never judged
        probs.append('CONTRACT_STATUS: status %r; only a FROZEN or ADMITTED contract is evaluated' % c.get('status'))
    acc = c.get('acceptance') if isinstance(c.get('acceptance'), dict) else {}
    fw = acc.get('family_wise') if isinstance(acc.get('family_wise'), dict) else {}
    method = fw.get('method')
    if method not in FAMILY_WISE_METHODS:
        probs.append('acceptance.family_wise.method %r is not bonferroni or holm' % method)
    fams = {}
    for i, k in enumerate(acc.get('checks') or []):
        a = (k or {}).get('alpha_allocated') or {}
        rr = a.get('rank_rule')
        if rr not in RANK_RULES:
            probs.append('acceptance.checks[%d].alpha_allocated.rank_rule %r is not one of %s' % (i, rr, RANK_RULES))
        elif method == 'bonferroni' and rr != 'bonferroni':
            probs.append('acceptance.checks[%d]: family_wise.method bonferroni allows only the bonferroni rank rule' % i)
        fams.setdefault(a.get('holm_family'), []).append((rr, a.get('m')))
    for g, members in sorted(fams.items(), key=lambda x: str(x[0])):
        rules = {rr for rr, _ in members}
        if len(rules) > 1:
            probs.append('holm_family %s mixes rank rules %s (one rank rule per family)' % (g, sorted(map(str, rules))))
        if any(m != len(members) for _, m in members):
            probs.append('holm_family %s has %d checks but states m %s' % (g, len(members), sorted({str(m) for _, m in members})))
    freeze = _ts(c.get('freeze_at'))
    deriv = _ts(((c.get('lifecycle') or {}).get('derivation') or {}).get('at'))
    pa, ms, status = c.get('policy_adoption'), c.get('measurement_seal'), c.get('status')
    why = []
    if ms is not None:
        if not isinstance(ms, dict) or not {'sealed_at', 'stage_sums_sha256'} <= set(ms) or not set(ms) <= {'sealed_at', 'stage_sums_sha256', 'stage_id', 'evidence_ids'}:
            why.append('measurement_seal must be {sealed_at, stage_sums_sha256[, stage_id, evidence_ids]}')
        else:
            st = _ts(ms['sealed_at'])
            if st is None or not _hexsha(ms['stage_sums_sha256']):
                why.append('measurement_seal.sealed_at / stage_sums_sha256 malformed')
            elif freeze is None or not st.before(freeze):
                why.append('measurement_seal.sealed_at must be strictly before freeze_at')
            elif deriv is None or st.after(deriv):
                why.append('measurement_seal.sealed_at must not follow lifecycle.derivation.at')
    if pa is not None:
        if not isinstance(pa, dict) or not {'policy_sha256', 'status', 'proposal'} <= set(pa) or \
                not set(pa) <= {'policy_sha256', 'status', 'proposal', 'adoption_record', 'decided_at', 'decided_by'}:
            why.append('policy_adoption must be {policy_sha256, status, proposal[, adoption_record, decided_at, decided_by]}')
            pa = None
        else:
            prop = pa['proposal']
            if pa['status'] not in ('PROPOSED', 'ADOPTED') or not _hexsha(pa['policy_sha256']) or not isinstance(prop, dict) or \
                    set(prop) != {'id', 'sha256'} or not isinstance(prop.get('id'), str) or not prop['id'].strip() or not _hexsha(prop.get('sha256')):
                why.append('policy_adoption: status PROPOSED | ADOPTED, policy_sha256 and proposal {id, sha256}')
            if pa['policy_sha256'] != (acc.get('tolerances') or {}).get('policy_sha256'):
                why.append('policy_adoption.policy_sha256 is not acceptance.tolerances.policy_sha256')
            ar = pa.get('adoption_record')
            if ar is not None and (not isinstance(ar, dict) or set(ar) != {'schema', 'sha256'} or not _hexsha(ar.get('sha256'))):
                why.append('policy_adoption.adoption_record must be {schema, sha256}')
    if status in ('FROZEN', 'ADMITTED'):
        if pa is None or ms is None:
            why.append('a %s contract carries policy_adoption and measurement_seal' % status)
        elif pa.get('status') != 'ADOPTED' or pa.get('adoption_record') is None or _ts(pa.get('decided_at')) is None:
            why.append('a %s contract carries an ADOPTED policy with its adoption_record and decided_at' % status)
        elif freeze is None or not _ts(pa['decided_at']).before(freeze):
            why.append('policy_adoption.decided_at must be strictly before freeze_at')
    elif status == 'DRAFT' and pa is not None and pa.get('status') != 'PROPOSED':
        why.append('a DRAFT contract carries a PROPOSED policy or none')
    return probs + ['POLICY_ADOPTION: ' + w for w in why]


def measurement_seal_problems(contract, measurement_stage):
    """The contract's measurement_seal.stage_sums_sha256 is the sha256 of the measurement stage's SHA256SUMS (v2-q01 does not read
    the seal; this is the evaluator's check)."""
    ms = contract.get('measurement_seal')
    if ms is None:
        return []
    if not measurement_stage:
        return ['the measurement stage is not given: measurement_seal.stage_sums_sha256 cannot be verified']
    try:
        with open(os.path.join(measurement_stage, seal.MANIFEST), 'rb') as f:
            got = hashlib.sha256(f.read()).hexdigest()
    except OSError as e:
        return ['measurement stage SHA256SUMS: %s' % e]
    if got != ms.get('stage_sums_sha256'):
        return ['the measurement stage SHA256SUMS is %s, the contract seals %s' % (got, ms.get('stage_sums_sha256'))]
    return []


def _same_resolution(rec, con):
    """The record check's histogram_resolution {applies, bounds_s} is the contract check's (M-1)."""
    if not isinstance(rec, dict) or not isinstance(con, dict) or bool(rec.get('applies')) != bool(con.get('applies')):
        return False
    a, b = rec.get('bounds_s'), con.get('bounds_s')
    if a is None or b is None:
        return a is None and b is None
    return len(a) == len(b) and all(abs(x - y) <= 1e-12 * max(1.0, abs(y)) for x, y in zip(a, b))


def _on_fail(x):
    return x.get('on_fail') or 'REJECT'


def _guard_binding(tol, checks):
    """I4 / I10 1.7, both ways: every record check (families, stationarity_checks and guard_checks) has a contract check of its id
    with the same guard and on_fail (absent defaults applied); every contract guard is a guard_checks entry and every guard_checks
    entry a contract guard; every NON-guard contract role baseline / stationarity check is a stationarity_checks entry with the
    same role and every stationarity_checks entry such a contract check (review delta-2); on_fail INCONCLUSIVE only on a guard
    (I4 1.8); disposition_rules.inconclusive max_gap_s = the record's telemetry.max_gap_seconds (a per-check gap is not supported)
    and resolution bucket_width needs the record check's histogram_resolution to apply."""
    from . import v4 as v4mod
    why = []
    by_id = {k['id']: k for k in checks}
    rec = [(c, 'family') for f in tol['families'].values() for c in f['effect'] + f['recovery']] + \
          [(c, 'guard_checks') for c in tol.get('guard_checks') or []] + \
          [(c, 'stationarity_checks') for c in tol.get('stationarity_checks') or []]
    where_text = {'family': 'a family criterion', 'guard_checks': 'a guard_checks entry', 'stationarity_checks': 'a stationarity_checks entry'}
    rec_by_id = {}
    for c, where in rec:
        in_guards = where == 'guard_checks'
        chk = c.get('check') or {}
        rec_by_id[chk.get('id')] = chk
        k = by_id.get(chk.get('id'))
        if k is None:
            why.append('CONTRACT_RECORD_MISMATCH: record check %s has no contract check' % chk.get('id'))
            continue
        if in_guards and (chk.get('tolerance_ref') or '') != (k.get('tolerance_ref') or ''):
            why.append('CONTRACT_RECORD_MISMATCH: guard %s tolerance_ref record %r, contract %r' % (chk.get('id'), chk.get('tolerance_ref'), k.get('tolerance_ref')))
        if (chk.get('guard') is True) != (k.get('guard') is True) or _on_fail(chk) != _on_fail(k):
            why.append('CONTRACT_RECORD_MISMATCH: check %s guard / on_fail record %s / %s, contract %s / %s' % (
                chk.get('id'), chk.get('guard') is True, _on_fail(chk), k.get('guard') is True, _on_fail(k)))
        if k.get('guard') is True and k.get('role') != 'baseline':
            why.append('CONTRACT_RECORD_MISMATCH: guard %s has role %r; a guard is a baseline check only (D-STAT-2)' % (chk.get('id'), k.get('role')))
        if (k.get('guard') is True) != in_guards:
            why.append('CONTRACT_RECORD_MISMATCH: check %s is %s in the contract but %s in the record' % (
                chk.get('id'), 'a guard' if k.get('guard') is True else 'not a guard', where_text[where]))
        stat = k.get('guard') is not True and k.get('role') in v4mod.STATIONARITY_ROLES
        if stat != (where == 'stationarity_checks'):
            why.append('CONTRACT_RECORD_MISMATCH: check %s is a %s%s check in the contract but %s in the record' % (
                chk.get('id'), 'guard ' if k.get('guard') is True else '', k.get('role'), where_text[where]))
        elif stat and chk.get('role') != k.get('role'):
            why.append('CONTRACT_RECORD_MISMATCH: check %s role record %r, contract %r' % (chk.get('id'), chk.get('role'), k.get('role')))
    stat_ids = {(c.get('check') or {}).get('id') for c in tol.get('stationarity_checks') or []}
    for k in checks:
        if _on_fail(k) == 'INCONCLUSIVE' and k.get('guard') is not True:
            why.append('CONTRACT_RECORD_MISMATCH: contract check %s: on_fail INCONCLUSIVE is allowed only on a guard check' % k['id'])
        if k.get('guard') is True and k['id'] not in {(c.get('check') or {}).get('id') for c in tol.get('guard_checks') or []}:
            why.append('CONTRACT_RECORD_MISMATCH: contract guard %s is not in the record guard_checks' % k['id'])
        if k.get('guard') is not True and k.get('role') in v4mod.STATIONARITY_ROLES and k['id'] not in stat_ids:
            why.append('CONTRACT_RECORD_MISMATCH: contract %s check %s is not in the record stationarity_checks' % (k.get('role'), k['id']))
        inc = (k.get('disposition_rules') or {}).get('inconclusive') or {}
        if 'max_gap_s' in inc and inc['max_gap_s'] != tol['telemetry']['max_gap_seconds']:
            why.append('CONTRACT_RECORD_MISMATCH: check %s disposition_rules.inconclusive.max_gap_s %g is not the record telemetry.max_gap_seconds '
                       '%g (a per-check gap is not supported)' % (k['id'], inc['max_gap_s'], tol['telemetry']['max_gap_seconds']))
        if 'n_below' in inc and inc['n_below'] != 'n_required_x_inflation':
            why.append('CONTRACT_RECORD_MISMATCH: check %s disposition_rules.inconclusive.n_below %r' % (k['id'], inc['n_below']))
        if inc.get('resolution') == 'bucket_width' and not ((rec_by_id.get(k['id']) or {}).get('histogram_resolution') or {}).get('applies'):
            why.append('CONTRACT_RECORD_MISMATCH: check %s disposition_rules.inconclusive.resolution bucket_width needs the record '
                       'histogram_resolution to apply' % k['id'])
    return why


def record_matches_contract(tol, checks):
    """Every contract acceptance check of role effect / recovery (v4 also: guard -> guard_checks, non-guard baseline /
    stationarity -> stationarity_checks) is a criterion of the compiled record (same metric, op and value; for v4 also the same check id, direction, allocation, n_required and n_effective_inflation (absent = 1) equal to the
    contract check's n_effective_rule.inflation)."""
    why = []
    crit = {'effect': [], 'recovery': []}
    for f in tol['families'].values():
        crit['effect'] += f['effect']
        crit['recovery'] += f['recovery']
    if tol['contract'] == T.CONTRACT_V4:
        why += _guard_binding(tol, checks)
    for k in checks:
        role = 'guard' if k.get('guard') is True else k.get('role')
        if role == 'guard':
            pool = list(tol.get('guard_checks') or [])
        elif role in crit:
            pool = crit[role]
        elif tol['contract'] == T.CONTRACT_V4 and role in ('baseline', 'stationarity'):
            pool = list(tol.get('stationarity_checks') or [])
        else:
            continue
        cands = [c for c in pool if c['metric'] == k['metric'] and c['op'] == k['criterion']['op'] and c['value'] == k['criterion']['value']]
        if tol['contract'] == T.CONTRACT_V4:
            a = k['alpha_allocated']
            from . import v4 as v4mod
            cands = [c for c in cands if c.get('check') and c['check']['id'] == k['id'] and c['check']['direction'] == k['direction']
                     and v4mod.rank_class(c['check']['alpha_allocated'].get('rank_rule')) == v4mod.rank_class(a.get('rank_rule'))
                     and c['check']['n_required'] == {'value': k['n_required']['value'], 'unit': k['n_required']['unit']}
                     and all(c['check']['alpha_allocated'][x] == a[x] for x in ('holm_family', 'family_alpha', 'm', 'design_alpha'))
                     and v4mod.rank_class(a.get('rank_rule')) is not None
                     and (c['check'].get('n_effective_inflation') or 1.0) == (k.get('n_effective_rule') or {}).get('inflation')
                     and _same_resolution(c['check'].get('histogram_resolution'), k.get('histogram_resolution'))]
        if not cands:
            why.append('CONTRACT_RECORD_MISMATCH: contract check %s (%s %s %g) is not a criterion of the compiled record' % (
                k['id'], k['metric'], k['criterion']['op'], k['criterion']['value']))
    return why


# ------------------------------------------------------------------ the result record (I6)

def build_result(*, contract_id, contract_sha256, tolerances_sha256, episode_id, stage_seals, driver, checks, disposition, reasons,
                 evidence_refs, notes=(), evaluated_at=None):
    rec = {'schema': RESULT_SCHEMA, 'result_id': '%s.%s.eval' % (contract_id, episode_id), 'evaluated_at': evaluated_at or _now(),
           'evaluator': {'evaluator_id': EVALUATOR_ID, 'version': EVALUATOR_VERSION, 'source_sha256': source_sha256()},
           'contract_id': contract_id, 'contract_sha256': contract_sha256, 'tolerances_sha256': tolerances_sha256,
           'episode_id': episode_id, 'stage_seals': stage_seals, 'driver': driver, 'checks': checks, 'disposition': disposition,
           'reasons': [r[:4000] for r in reasons][:256], 'evidence_refs': list(evidence_refs)[:256]}
    if notes:
        rec['notes'] = [n[:4000] for n in notes][:64]
    rec = common.stamp(json.loads(json.dumps(rec, allow_nan=False)))
    problems = i6.validate(rec)
    if problems:   # an evaluator bug: never emit a record the interface refuses
        raise ValueError('evaluation-result.v1 refused by iface/evaluation.py: %s' % problems)
    return rec


def _sha_or_zero(s):
    return s if isinstance(s, str) and len(s) == 64 and all(ch in '0123456789abcdef' for ch in s) else ZERO_SHA


# ------------------------------------------------------------------ the core

def evaluate_core(subject, stage_dir, seal_pin, tol_path, tol_sha_pinned, *, contract_id, contract_sha256, driver_verdict=None,
                  driver_raw_sha=None, driver_version='unspecified', freeze_at=None, admission_at=None, contract_checks=(),
                  expected_schema=None, refuse_v1_records=True, v4_binding=None, identity=None, identity_problems=(), pre=(),
                  full_seal=False, extra_refs=(), notes=(), evaluated_at=None, measurement_stage=None):
    preconds = [dict(p) for p in pre]
    notes = list(notes)

    def fail(cid, detail):
        preconds.append({'id': cid, 'status': 'FAIL', 'detail': detail})

    # TOLERANCES
    tol = tol_sha = None
    tol_problems = []
    try:
        with open(tol_path, 'rb') as fh:
            raw_tol = fh.read()
        tol_sha = hashlib.sha256(raw_tol).hexdigest()
        tp = []
        if tol_sha_pinned is None or tol_sha != tol_sha_pinned:
            tp.append('record %s sha256 %s, pinned %s' % (tol_path, tol_sha, tol_sha_pinned))
        for v1sha in sorted({tol_sha, tol_sha_pinned} & set(i4.V1_RECORD_SHAS)) if refuse_v1_records else ():
            tp.append('V1_RECORD_GOVERNING: %s is the V1 %s record (a comparative reference only, never the governing input)' % (
                v1sha, i4.V1_RECORD_SHAS[v1sha]))
        tol = T.parse(raw_tol)
        tol_problems = T.validate(tol)
        if expected_schema is not None and tol_problems:
            # the contract path: a pinned record the evaluator refuses is an integrity failure (INVALID), never an INCONCLUSIVE
            # Q01-TOL (REVIEW-GEN-F-DELTA-7ab50ff N-1)
            tp.append('RECORD_INVALID: ' + '; '.join(tol_problems[:5]))
        if expected_schema is not None and tol['schema'] != expected_schema:
            tp.append('record schema %r is not acceptance.tolerances.schema %r' % (tol['schema'], expected_schema))
        if v4_binding is not None and tol['contract'] == T.CONTRACT_V4 and tol.get('derivation'):
            dv = tol['derivation']
            for k in ('derivation_sha256', 'policy_sha256'):
                if dv[k] != v4_binding.get(k):
                    tp.append('record derivation.%s %s is not the contract\'s %s' % (k, dv[k], v4_binding.get(k)))
            try:
                if freeze_at is not None and gojson.GoTime.parse(dv['frozen_at']).after(freeze_at):
                    tp.append('the record was frozen after the contract freeze')
            except gojson.DecodeError:
                pass
        if contract_checks:
            tp += record_matches_contract(tol, contract_checks)
        if tp:
            fail('TOLERANCES', '; '.join(tp))
        else:
            preconds.append({'id': 'TOLERANCES', 'status': 'PASS', 'detail': tol['schema']})
    except (OSError, T.ToleranceError) as e:
        fail('TOLERANCES', str(e))
    # SEAL
    st = seal.verify_structure(stage_dir, pin=seal_pin, full=full_seal)
    if seal_pin is None:
        st['problems'].insert(0, 'SEAL_PIN_UNTRUSTED: no stage seal pin from the evidence identity or the caller (a sibling '
                                 '<stage>.SEAL.sha256 never vouches for its own stage)')
    if st['problems']:
        fail('SEAL', '; '.join(st['problems'][:5]) + ('' if len(st['problems']) <= 5 else '; and %d more' % (len(st['problems']) - 5)))
    else:
        preconds.append({'id': 'SEAL', 'status': 'PASS', 'detail': '%d files' % st['files']})
    # IDENTITY
    idp = list(identity_problems)
    if identity is None:
        idp.append('IDENTITY_ABSENT: no evidence identity ties the stage to the contract')
    else:
        if identity.get('schema') == i9.SCHEMA:
            idp += ['identity: ' + p for p in i9.validate(identity)]
        if identity.get('contract_sha256') is not None and identity.get('contract_sha256') != contract_sha256:
            idp.append('the evidence identity names contract %s, the contract is %s' % (identity.get('contract_sha256'), contract_sha256))
        sl = identity.get('stage_seals')
        if isinstance(sl, dict) and st['manifest_sha256'] not in sl.values():
            idp.append('the evidence identity\'s stage seals %s do not include the stage seal %s' % (sorted(sl.values()), st['manifest_sha256']))
        for key in ('seed', 'episode_id'):
            if identity.get(key) is not None and identity.get(key) != subject.get(key):
                idp.append('identity %s %r, subject %r' % (key, identity.get(key), subject.get(key)))
    if idp:
        fail('IDENTITY', '; '.join(idp))
    else:
        preconds.append({'id': 'IDENTITY', 'status': 'PASS', 'detail': ''})

    eid = subject.get('episode_id') or 'unknown-episode'
    seals = {'episode': _sha_or_zero(st['manifest_sha256'])}
    refs = ['%s %s' % (r['path'], r['sha256']) for r in extra_refs]
    if tol_sha:
        refs.append('%s %s' % (tol_path, tol_sha))
    tsha = _sha_or_zero(tol_sha or tol_sha_pinned)
    driver = None
    if driver_verdict is not None:
        if driver_verdict.get('outcome') in i6.DRIVER_OUTCOMES and driver_raw_sha:
            driver = {'tool': DRIVER_TOOL, 'version': driver_version, 'verdict_sha256': driver_raw_sha, 'outcome': driver_verdict['outcome']}
        else:
            fail('DRIVER', 'the driver verdict has no outcome in %s' % (i6.DRIVER_OUTCOMES,))

    def finish(checks, disposition, extra_reasons=()):
        rs = ['%s: %s' % (p['id'], p['detail']) for p in preconds if p['status'] == 'FAIL'] + list(extra_reasons)
        ns = notes + ['precondition %s %s%s' % (p['id'], p['status'], (' (%s)' % p['detail'][:200]) if p['status'] == 'PASS' and p['detail'] else '')
                      for p in preconds]
        if disposition != TRAINABLE and not rs:
            rs = ['%s (no further reason)' % disposition]
        return build_result(contract_id=contract_id, contract_sha256=contract_sha256, tolerances_sha256=tsha, episode_id=eid,
                            stage_seals=seals, driver=driver, checks=checks, disposition=disposition, reasons=rs, evidence_refs=refs,
                            notes=ns, evaluated_at=evaluated_at)

    if any(p['status'] == 'FAIL' for p in preconds):
        return finish([], INVALID)

    # independent checks over seal-verified bytes
    reader = seal.SealedReader(stage_dir, st['entries'])
    ev = q01.Evaluation(subject, tol, tol_sha, read=reader, tol_problems=tol_problems)
    indep = ev.verdict()
    refs += ['%s %s' % (os.path.join(stage_dir, rel), h) for rel, h in sorted(reader.used.items())][:max(0, 256 - len(refs))]
    if reader.violations:
        fail('SEAL', '; '.join(sorted(set(reader.violations))[:5]))
    if freeze_at is not None:
        lc = _lifecycle(reader, subject, stage_dir, tol, freeze_at, admission_at)
        if lc:
            fail('LIFECYCLE', '; '.join(lc))
        else:
            preconds.append({'id': 'LIFECYCLE', 'status': 'PASS', 'detail': ''})
    else:
        fail('LIFECYCLE', 'no freeze instant: the record freeze cannot be ordered before the injection')
    if any(not (v == v and abs(v) != float('inf')) for c in indep['checks'] for v in c['values'].values()):
        fail('SERIALISATION', 'a non-finite independent value (the verdict is not serialisable)')
    if indep['unsupported']:
        notes.append('%s: %s (fail closed: never PASS)' % (q01.UNSUPPORTED, ', '.join(sorted(set(indep['unsupported'])))))
    from . import v4 as v4mod
    inv = [c for c in indep['checks'] if c['status'] in ('FAIL', 'MISSING') and
           (c['detail'].startswith(v4mod.GATE_INVALID) or c['detail'].startswith('GUARD_DEPARTURE: ' + v4mod.GATE_INVALID))]
    if inv:   # gate_a_departure.v1: a judged window that is not the pinned length is a contract / measurement disagreement
        fail('GATE_A', '; '.join('%s %s' % (c['id'], c['detail']) for c in inv)[:2000])
    gate_problems, gate_notes = gate_a_verification(tol, measurement_stage)
    if gate_problems:
        fail('GATE_A_VERIFY', '; '.join(gate_problems)[:2000])
    notes += gate_notes
    if any(p['status'] == 'FAIL' for p in preconds):
        return finish([], INVALID)
    if driver_verdict is None:
        return finish([], INVALID, ['DRIVER_VERDICT_ABSENT: a judged run needs the driver verdict (independent outcome %s)' % indep['outcome']]
                      + indep['reasons'])
    ch, why = rows(indep, driver_verdict, tol)
    if tol['contract'] != T.CONTRACT_V4 and contract_checks:
        ch += contract_rows(contract_checks, indep, driver_verdict)
    if len(ch) > 256:
        why.append('more than 256 check rows; truncated')
        ch = ch[:256]
    bad = [r['id'] for r in ch if not r['agree']]
    if bad:
        why.append('DRIVER_DISAGREEMENT: rows %s' % bad[:40])
    vs = {r['verdict'] for r in ch}
    if why:
        disp = INVALID
    elif 'FAIL' in vs:
        disp = REJECT
    elif 'MISSING' in vs:
        disp = INCONCLUSIVE
    else:
        disp = TRAINABLE if driver_verdict.get('outcome') == 'PASS' else INVALID
    return finish(ch, disp, why + indep['reasons'] + gate_notes)


def gate_a_verification(tol, measurement_stage):
    """gate_a_departure.v1 section 5 (the independent evaluator only; gate on): each guard's pinned reference, se, nu, blocks,
    V_window, V_reference, V_between (and tau_hi_windows) recomputed from the sealed Gate-A per-window series, the measurement stage's
    world-measurement.json segments (read through its SHA256SUMS). (problems: a mismatch beyond 1e-9 relative = INVALID, notes: the
    series are absent / insufficient, so the line is not verified)."""
    from . import v4 as v4mod
    if not v4mod.GATE_A_DEPARTURE_ENABLED or tol is None or tol.get('contract') != T.CONTRACT_V4 or not tol.get('guard_checks'):
        return [], []
    wm, why = None, ''
    if not measurement_stage:
        why = 'no measurement stage given'
    else:
        st = seal.verify_structure(measurement_stage)
        if st['problems']:
            why = 'measurement stage: %s' % '; '.join(st['problems'][:3])
        else:
            try:
                wm = gojson.whole_value(seal.SealedReader(measurement_stage, st['entries'])(
                    os.path.join(measurement_stage, 'world-measurement.json')))
            except (OSError, gojson.DecodeError, ValueError) as e:
                why = 'world-measurement.json: %s' % e
            if wm is not None and not (isinstance(wm, dict) and wm.get('segments')):
                wm, why = None, 'world-measurement.json carries no segments'
    problems, notes = [], []
    for c in tol['guard_checks']:
        cid = 'Q01-GUARD:%s' % c['check']['id']
        g, gwhy = v4mod.parse_gate_line(c['check'].get('tolerance_ref'))
        if g is None:
            continue   # refused with the record
        got, swhy = (None, why) if wm is None else v4mod.gate_verify(g, wm)
        if got is None:
            notes.append('GATE_A_SERIES_ABSENT: %s: the sealed Gate-A per-window series are not available (%s); section 5 not verified' % (cid, swhy))
            continue
        bad = v4mod.gate_verify_problems(g, got)
        if bad:
            problems.append('%s: the pinned gate_a_departure.v1 line disagrees with its Gate-A recomputation (%s)' % (cid, '; '.join(bad)))
        else:
            notes.append('GATE_A_VERIFIED: %s: reference, se, nu, blocks and the variances recomputed from the sealed Gate-A series' % cid)
    return problems, notes


def _lifecycle(reader, subject, stage_dir, tol, freeze_at, admission_at=None):
    """preregistered_at <= freeze_at < every recorded application instant; a recorded admission precedes the application."""
    why = []
    eid, act = subject.get('episode_id', ''), subject.get('actuator_id', '')
    applied = []
    try:
        m = gojson.first_value(reader(os.path.join(stage_dir, 'run', 'dataset', eid + '.json')))
        for f in gojson.field(gojson.field(m, 'phases', 'obj'), 'faults', 'list'):
            applied.append(gojson.field(f, 'applied_at', 'time'))
        j = gojson.first_value(reader(os.path.join(stage_dir, 'run', 'journal', eid, act + '.json')))
        applied.append(gojson.field(j, 'applied_at', 'time'))
    except (OSError, gojson.DecodeError) as e:
        return ['the injection instant is not readable from the sealed stage (%s)' % e]
    applied = [a for a in applied if not a.is_zero()]
    if not applied:
        return ['no recorded injection instant']
    first = min(applied, key=lambda a: a.key())
    if not freeze_at.before(first):
        why.append('freeze %r is not strictly before the injection %r' % (freeze_at, first))
    if admission_at is not None and admission_at.after(first):
        why.append('the admission %r follows the injection %r' % (admission_at, first))
    if tol is not None:
        try:
            if gojson.GoTime.parse(tol['preregistered_at']).after(freeze_at):
                why.append('the tolerance record was preregistered after the freeze')
        except gojson.DecodeError:
            why.append('the tolerance record has no preregistration instant')
    return why


# ------------------------------------------------------------------ the contract-v2 path (I4)

def evaluate_contract(contract_path, stage_dir, subject, identity=None, driver_verdict_path=None, seal_pin=None, full_seal=False,
                      driver_version='unspecified', evaluated_at=None, tolerances_path=None, measurement_stage=None):
    """Evaluate one sealed V2 stage against its frozen experiment contract (I4).

    subject: the v2-q01 inputs {episode_id, seed, actuator_id, target_service, target_slot, queues_declared, campaign_id,
    cluster_uid, gate_a_end (RFC 3339)}; identity: the I9 evidence identity (required: IDENTITY_ABSENT otherwise); seal_pin:
    the stage seal (else the identity's stage_seals.episode; never the sibling <stage>.SEAL.sha256: SEAL_PIN_UNTRUSTED)."""
    subject = dict(subject)
    if isinstance(subject.get('gate_a_end'), str):
        try:
            subject['gate_a_end'] = gojson.GoTime.parse(subject['gate_a_end'])
        except gojson.DecodeError:
            subject['gate_a_end'] = None
    subject['stage_dir'] = stage_dir
    pre, refs = [], []
    contract, csha, cid, freeze, admission = None, ZERO_SHA, 'unknown-contract', None, None
    try:
        with open(contract_path, 'rb') as fh:
            craw = fh.read()
        contract = gojson.whole_value(craw)
        if not isinstance(contract, dict):
            raise gojson.DecodeError('the contract is not an object')
        refs.append({'path': contract_path, 'sha256': hashlib.sha256(craw).hexdigest()})
    except (OSError, gojson.DecodeError) as e:
        pre.append({'id': 'CONTRACT', 'status': 'FAIL', 'detail': str(e)})
        contract = None
    acc_tol, checks = {}, []
    if contract is not None:
        cp = contract_problems(contract)
        try:
            csha = i4.scientific_sha256(contract)
        except Exception as e:   # malformed beyond the validator's reach: fail closed
            cp.append('scientific_sha256 not computable: %r' % e)
        if isinstance(contract.get('contract_id'), str) and contract['contract_id']:
            cid = contract['contract_id']
        ev = contract.get('evaluation') if isinstance(contract.get('evaluation'), dict) else {}
        if ev.get('evaluator_id') != EVALUATOR_ID or ev.get('version') != EVALUATOR_VERSION:
            cp.append('the contract names evaluator %r version %r, this is %s version %s' % (
                ev.get('evaluator_id'), ev.get('version'), EVALUATOR_ID, EVALUATOR_VERSION))
        acc = contract.get('acceptance') if isinstance(contract.get('acceptance'), dict) else {}
        acc_tol = acc.get('tolerances') if isinstance(acc.get('tolerances'), dict) else {}
        checks = [k for k in acc.get('checks') or [] if isinstance(k, dict)]
        try:
            freeze = gojson.GoTime.parse(contract.get('freeze_at') or '')
            adm = (contract.get('lifecycle') or {}).get('admission')
            admission = gojson.GoTime.parse(adm['at']) if isinstance(adm, dict) else None
        except (gojson.DecodeError, KeyError, TypeError, AttributeError):
            cp.append('freeze_at / lifecycle.admission.at is not an RFC 3339 instant')
        scope = contract.get('scope') if isinstance(contract.get('scope'), dict) else {}
        mb = contract.get('members') if isinstance(contract.get('members'), dict) else {}
        members = mb.get('by_step') if isinstance(mb.get('by_step'), dict) else {}
        if scope.get('relationship') != 'single' or len(members) != 1:
            cp.append('a compound contract is judged by the compound evaluator, not this single-fault path')
        else:
            mem = next(iter(members.values()))
            tgt = mem.get('target') if isinstance(mem.get('target'), dict) else {}
            for k, want, got in (('actuator', mem.get('actuator'), subject.get('actuator_id')),
                                 ('target.service', tgt.get('service'), subject.get('target_service')),
                                 ('target.slot', tgt.get('slot') or '', subject.get('target_slot') or '')):
                if want != got:
                    cp.append('the contract member %s %r is not the subject\'s %r' % (k, want, got))
        pre.append({'id': 'CONTRACT', 'status': 'FAIL' if cp else 'PASS', 'detail': '; '.join(cp[:8]) if cp else cid})
        mp = measurement_seal_problems(contract, measurement_stage)
        if mp:
            pre.append({'id': 'MEASUREMENT_SEAL', 'status': 'FAIL', 'detail': '; '.join(mp)})
        elif contract.get('measurement_seal') is not None:
            pre.append({'id': 'MEASUREMENT_SEAL', 'status': 'PASS', 'detail': contract['measurement_seal']['stage_sums_sha256']})
    if acc_tol.get('path'):
        tol_path = acc_tol['path'] if os.path.isabs(acc_tol['path']) else os.path.join(os.path.dirname(os.path.abspath(contract_path)), acc_tol['path'])
    elif tolerances_path:
        tol_path = tolerances_path   # the contract pins the record by sha only; its bytes are verified against that sha
    else:
        tol_path = '/nonexistent (acceptance.tolerances.path is absent and no tolerances file was given)'
    if seal_pin is None and identity is not None and isinstance(identity.get('stage_seals'), dict):
        seal_pin = identity['stage_seals'].get('episode')   # never the sibling <stage>.SEAL.sha256 alone (M-3)
    idp = []
    driver, dsha = None, None
    if driver_verdict_path is not None:
        try:
            with open(driver_verdict_path, 'rb') as fh:
                draw = fh.read()
            driver = gojson.whole_value(draw)
            dsha = hashlib.sha256(draw).hexdigest()
            refs.append({'path': driver_verdict_path, 'sha256': dsha})
        except (OSError, gojson.DecodeError) as e:
            idp.append('driver verdict unreadable: %s' % e)
    return evaluate_core(subject, stage_dir, seal_pin, tol_path, acc_tol.get('sha256'), contract_id=cid, contract_sha256=csha,
                         driver_verdict=driver, driver_raw_sha=dsha, driver_version=driver_version, freeze_at=freeze,
                         admission_at=admission, contract_checks=checks, expected_schema=acc_tol.get('schema'),
                         v4_binding={k: acc_tol.get(k) for k in ('derivation_sha256', 'policy_sha256')}, identity=identity,
                         identity_problems=idp, pre=pre, full_seal=full_seal, extra_refs=refs, evaluated_at=evaluated_at,
                         measurement_stage=measurement_stage)
