"""Prospective calibration (odys.factory.v2.calibration-proposal.v1).

Automatic MEASUREMENT is allowed; automatic weakening of thresholds is not. This module:
  - compares a MEASURED value with the registered contract value (`compare`): PASS | FAIL | MISSING | INVALID, keeping a
    measurement failure (MISSING/INVALID) distinct from a scientific FAIL;
  - detects model mismatch over many observations (`mismatch`);
  - drafts a versioned proposal (`propose`) that is never effective: status PROPOSED, effective=false, and it carries the ids of
    the observations used to derive it (`derivation_ids`);
  - validates a proposal prospectively (`validate_prospective`) only on observations whose ids are disjoint from the derivation
    set, and refuses outright when a proposal would loosen a threshold so that a previously REJECTED derivation observation would
    now pass (the "refit to rescue" pattern).
Adoption is outside this module: a proposal becomes effective only through an operator-authorized, independently reviewed contract.
"""
from . import common, measurement

SCHEMA = common.schema('calibration-proposal')


def compare(meas, contract):
    """contract = {'id', 'kind': 'band'|'max'|'min', 'value' or 'lo'/'hi'}. Returns {status, margin, reason}."""
    if meas.get('status') in ('MISSING', 'INVALID') or meas.get('value') is None:
        return {'status': meas.get('status') or 'MISSING', 'reason': meas.get('reason') or 'no value', 'contract': contract['id']}
    v = meas['value']
    k = contract['kind']
    if k == 'band':
        ok = contract['lo'] <= v <= contract['hi']
        margin = min(v - contract['lo'], contract['hi'] - v)
    elif k == 'max':
        ok, margin = v <= contract['value'], contract['value'] - v
    elif k == 'min':
        ok, margin = v >= contract['value'], v - contract['value']
    else:
        return {'status': 'INVALID', 'reason': 'unknown contract kind %r' % k, 'contract': contract['id']}
    return {'status': 'PASS' if ok else 'FAIL', 'margin': margin, 'value': v, 'contract': contract['id']}


def band_false_fail_rate(p, tol, n):
    """For a fraction contract p +- tol measured on n Bernoulli trials: the chance an exact injector fails the band."""
    return measurement.binom_tail_outside(int(n), float(p), float(tol))


def mismatch(observations, contract, alpha=0.01):
    """observations = [{'id', 'k', 'n'}] of a fraction contract {'p','tol'}. Pooled estimate with Wilson CI; flags a model mismatch
    when the pooled CI excludes p (a real offset), separately from individual band failures."""
    k = sum(o['k'] for o in observations)
    n = sum(o['n'] for o in observations)
    if not n:
        return {'status': 'MISSING', 'reason': 'no observations'}
    pooled = k / n
    ci = measurement.wilson(k, n)
    fails = [o['id'] for o in observations if abs(o['k'] / o['n'] - contract['p']) > contract['tol']]
    expected_fail = sum(band_false_fail_rate(contract['p'], contract['tol'], o['n']) for o in observations)
    return {'status': 'MEASURED', 'pooled': pooled, 'ci95': ci, 'n': n, 'observations': len(observations),
            'model_mismatch': not (ci[0] <= contract['p'] <= ci[1]),
            'band_failures': fails, 'expected_band_failures_if_exact': expected_fail}


def propose(metric, current, proposed, derivation, rationale, rejected_ids=()):
    """Draft a proposal. `derivation` = [{'id', 'value', 'verdict'}]. Refuses a loosening that would rescue a rejected derivation obs."""
    why = []
    rescued = []
    for o in derivation:
        if o['id'] in set(rejected_ids) or o.get('verdict') in ('REJECT', 'FAIL'):
            before = compare({'value': o['value'], 'status': 'MEASURED'}, current)['status']
            after = compare({'value': o['value'], 'status': 'MEASURED'}, proposed)['status']
            if before == 'FAIL' and after == 'PASS':
                rescued.append(o['id'])
    if rescued:
        why.append('refused: the proposal would turn rejected derivation observation(s) %s into a PASS (refit-to-rescue)' % rescued)
    rec = {'schema': SCHEMA, 'metric': metric, 'current': current, 'proposed': proposed, 'status': 'REFUSED' if why else 'PROPOSED',
           'effective': False, 'derivation_ids': sorted(o['id'] for o in derivation), 'rationale': rationale, 'refusals': why,
           'created_at': common.utcnow(),
           'adoption': 'requires an operator-authorized, independently reviewed scientific contract; never automatic'}
    return common.stamp(rec)


def validate_prospective(proposal, observations):
    """Evaluate a PROPOSED contract on independent observations [{'id','value'}] (ids disjoint from derivation)."""
    overlap = sorted(set(o['id'] for o in observations) & set(proposal['derivation_ids']))
    if overlap:
        return {'status': 'REFUSED', 'reason': 'validation observations overlap the derivation set: %s' % overlap}
    if proposal['status'] != 'PROPOSED':
        return {'status': 'REFUSED', 'reason': 'proposal status is %s' % proposal['status']}
    res = [dict(compare({'value': o['value'], 'status': 'MEASURED'}, proposal['proposed']), id=o['id']) for o in observations]
    return {'status': 'MEASURED', 'n': len(res), 'pass': sum(r['status'] == 'PASS' for r in res),
            'fail': sum(r['status'] == 'FAIL' for r in res), 'results': res}
