"""I6 odys.factory.v2.evaluation-result.v1: the independent evaluation of one sealed experiment against its frozen contract.

Built on the Q01 verdict (arena/internal/factory/quiescence Verdict {outcome PASS | REJECT | INCONCLUSIVE, checks [{id, status PASS | FAIL |
MISSING, values}], tolerances_sha256}) and the registry RESULT. It pins contract_sha256 (= the contract's scientific_sha256),
tolerances_sha256 and every stage seal (stage -> sha256 of its SHA256SUMS), and records per check the driver's value and verdict
(arena/cmd/quiescence-eval) beside the independent evaluator's, their agreement, and one disposition:
  TRAINABLE     every check PASS, driver and independent evaluator agree on every check
  REJECT        at least one check FAIL (agreed)
  INCONCLUSIVE  no FAIL, at least one MISSING (insufficient or missing evidence after the run)
  INFEASIBLE    refused before the run by the contract's INFEASIBLE rule (checks may be empty)
  INVALID       any disagreement, or an integrity failure (seal, identity, contract pin) named in reasons
"""
from .. import common
from . import _v

SCHEMA = common.schema('evaluation-result')
DISPOSITIONS = ('TRAINABLE', 'REJECT', 'INVALID', 'INCONCLUSIVE', 'INFEASIBLE')
CHECK_VERDICTS = ('PASS', 'FAIL', 'MISSING')          # = q01 StatusPass / StatusFail / StatusMissing
DRIVER_OUTCOMES = ('PASS', 'REJECT', 'INCONCLUSIVE')  # = q01 Outcome*

CHECK = _v.Obj({'id': _v.Str(_v.NAME_RE), 'metric': _v.Nullable(_v.Str(_v.NAME_RE)),
                'driver_value': _v.Nullable(_v.Num()), 'independent_value': _v.Nullable(_v.Num()),
                'agreement_tolerance': _v.Num(0), 'driver_verdict': _v.Enum(*CHECK_VERDICTS), 'verdict': _v.Enum(*CHECK_VERDICTS),
                'agree': _v.Bool()},
               {'detail': _v.Str()})
REQUIRED = {
    'schema': _v.Const(SCHEMA), 'result_id': _v.Str(_v.NAME_RE), 'evaluated_at': _v.Ts(),
    'evaluator': _v.Obj({'evaluator_id': _v.Str(_v.NAME_RE), 'version': _v.Str(_v.NAME_RE), 'source_sha256': _v.Sha()}),
    'contract_id': _v.Str(_v.NAME_RE), 'contract_sha256': _v.Sha(), 'tolerances_sha256': _v.Sha(), 'episode_id': _v.Str(_v.NAME_RE),
    'stage_seals': _v.Map(_v.Sha(), _v.NAME_RE, 1, 64),
    'driver': _v.Nullable(_v.Obj({'tool': _v.Str(), 'version': _v.Str(), 'verdict_sha256': _v.Sha(),
                                  'outcome': _v.Enum(*DRIVER_OUTCOMES)})),
    'checks': _v.List(CHECK, 0, 256), 'disposition': _v.Enum(*DISPOSITIONS), 'reasons': _v.List(_v.Str(), 0, 256),
    'evidence_refs': _v.List(_v.Str(), 0, 256), 'content_sha256': _v.Sha()}
OPTIONAL = {'notes': _v.List(_v.Str(), 0, 64)}
SPEC = _v.Obj(REQUIRED, OPTIONAL)


def values_agree(d, i, tol):
    return (d is None and i is None) or (d is not None and i is not None and abs(d - i) <= tol)


def _rules(r, out):
    _v.stamp_rule(r, out)
    ch = r['checks']
    ids = [c['id'] for c in ch]
    if len(set(ids)) != len(ids):
        out.append('checks: ids must be unique')
    for i, c in enumerate(ch):
        want = c['driver_verdict'] == c['verdict'] and values_agree(c['driver_value'], c['independent_value'], c['agreement_tolerance'])
        if c['agree'] != want:
            out.append('checks[%d].agree: must be %s (verdicts %s / %s, values %r / %r, tolerance %g)' % (
                i, want, c['driver_verdict'], c['verdict'], c['driver_value'], c['independent_value'], c['agreement_tolerance']))
    d = r['disposition']
    vs = {c['verdict'] for c in ch}
    if any(not c['agree'] for c in ch) and d != 'INVALID':
        out.append('disposition: a driver / independent disagreement is INVALID')
    if d == 'TRAINABLE' and (not ch or vs != {'PASS'} or not all(c['agree'] for c in ch) or (r['driver'] or {}).get('outcome') != 'PASS'):
        out.append('disposition: TRAINABLE needs every check PASS and agreed and the driver outcome PASS')
    if d == 'REJECT' and 'FAIL' not in vs:
        out.append('disposition: REJECT needs a FAIL check')
    if d == 'INCONCLUSIVE' and ('FAIL' in vs or 'MISSING' not in vs):
        out.append('disposition: INCONCLUSIVE needs a MISSING check and no FAIL')
    if d not in ('INFEASIBLE', 'INVALID') and (not ch or r['driver'] is None):
        out.append('checks / driver: a judged run records its checks and the driver verdict')
    if d != 'TRAINABLE' and not r['reasons']:
        out.append('reasons: a non-TRAINABLE disposition states its reasons')


def validate(obj):
    return _v.run(SPEC, obj, _rules)


def example():
    from . import contract
    c = contract.example_frozen()
    rec = {'schema': SCHEMA, 'result_id': 'small-sparse-s4711.F04.c1.eval', 'evaluated_at': '2026-11-04T11:20:00Z',
           'evaluator': {'evaluator_id': c['evaluation']['evaluator_id'], 'version': c['evaluation']['version'], 'source_sha256': 'b' * 64},
           'contract_id': c['contract_id'], 'contract_sha256': c['scientific_sha256'], 'tolerances_sha256': c['acceptance']['tolerances']['sha256'],
           'episode_id': 'ep-0123456789abcdef0123', 'stage_seals': {'gate-a': 'c' * 64, 'episode': 'd' * 64},
           'driver': {'tool': 'arena/cmd/quiescence-eval', 'version': '938618d', 'verdict_sha256': 'e' * 64, 'outcome': 'PASS'},
           'checks': [{'id': 'F04-SLOT-OP-RATE', 'metric': 'slot_op_rate_ratio', 'driver_value': 0.41, 'independent_value': 0.41,
                       'agreement_tolerance': 1e-9, 'driver_verdict': 'PASS', 'verdict': 'PASS', 'agree': True},
                      {'id': 'F04-LOCK-TIMEOUT', 'metric': 'slot_lock_timeout_rate', 'driver_value': 0.37, 'independent_value': 0.37,
                       'agreement_tolerance': 1e-9, 'driver_verdict': 'PASS', 'verdict': 'PASS', 'agree': True},
                      {'id': 'Q01-TELEMETRY', 'metric': None, 'driver_value': None, 'independent_value': None,
                       'agreement_tolerance': 0, 'driver_verdict': 'PASS', 'verdict': 'PASS', 'agree': True}],
           'disposition': 'TRAINABLE', 'reasons': [], 'evidence_refs': ['stages/small-sparse-s4711/episode/SHA256SUMS']}
    return common.stamp(rec)


EXAMPLES = {SCHEMA: example}
SPECS = {SCHEMA: SPEC}
