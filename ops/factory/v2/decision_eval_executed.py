"""Executed-action evaluation (odys.decision-eval.executed.v1): the evaluator-plane score of ONE governed, executed action.

Separately versioned from the historical evaluator (decision_eval, odys.decision-eval.v1), which is unchanged and keeps its
non-execution contract: there, any execution is NON_COMPLIANT and the Brain is never credited for recovery. This module scores
the other case, a decision that governance authorized LIVE and the connector executed, from four bound inputs, each verified
against the governance state that recorded it (a content stamp alone is not an authority: anyone can re-stamp):
  - the sealed decision.v2 and its governance verdict, exactly as the governance ledger recorded it (ALLOWED, effective
    AUTO_RECOVER, a verified live_authority, a live action);
  - the execution receipt, re-verified (executed_recovery.receipt) against the ledger's CONNECTOR entry and the connector's
    hash-chained audit;
  - the measured outcome: an executed_recovery record (odys.factory.v2.executed-recovery-measurement.v1) whose identity is that
    verified receipt identity and which, when MEASURED, is the persisted record the ledger's single OUTCOME entry names
    (a PENDING record only while no outcome is recorded);
  - optionally, evaluator truth of the decision's own episode (decision_eval.truth_from_records, read through the existing
    evaluator gate by the caller); truth of another episode or view is refused (TRUTH_MISMATCH).

Scientific truth isolation: nothing here is read by Brain-side code, nothing is written where it reads
(decision_eval._assert_evaluator_path), and nothing flows back into governance or the connector.

Attribution never infers causality from order. A recovery that followed the action is recorded as recovery_followed_action;
brain_credited_for_recovery stays False in this version, and the attribution verdict says why:
  EXCLUDED_RECOVERED_BEFORE_ACTION   the service was back in its baseline band before the action started (recovered, or the
                                     last pre-action window already in band: a recovery under way);
  EXCLUDED_EXPERIMENT_CLEANUP        truth says the fault was removed (experiment safety restoration) at or before the recovery;
  UNDETERMINED_NO_TRUTH              an experiment-world target without truth: cleanup cannot be excluded;
  NOT_ESTABLISHED_NO_COUNTERFACTUAL  none of the above, but no counterfactual or control exists to establish the action caused it;
  NOT_APPLICABLE_NOT_RECOVERED / NOT_APPLICABLE_INCONCLUSIVE / PENDING_MEASUREMENT.
"""
import os

from . import common, decision_eval as de, executed_recovery as er, governance as gv
from .connector import policy as pol

SCHEMA = 'odys.decision-eval.executed.v1'
VERSION = '1'
TOOL_SHA256 = common.sha256_file(os.path.abspath(__file__))
ACTION_OP = {'restart': 'rollout_restart', 'rollback': 'rollout_undo', 'scale': 'scale', 'escalate': 'escalate'}


class Refused(de.Refused):
    pass


def _bindings(gov, decision, verdict, rec):
    """The verified receipt identity, or Refused unless the decision, verdict and measurement record are the one governed
    execution and measurement the governance state `gov` (governance.Governor) recorded."""
    entries = [e for e in er._ledger(gov) if e['kind'] == 'CONNECTOR' and e.get('verdict_ref') == verdict.get('ledger')]
    if len(entries) != 1:
        raise Refused('BINDING', 'the governance ledger holds %d CONNECTOR entries for this verdict, not one' % len(entries))
    try:
        idn = er.receipt(gov, decision, verdict, entries[0]['connector'])
    except (er.MeasurementRefused, KeyError, TypeError, AttributeError) as e:
        raise Refused('BINDING', 'the decision, verdict and receipt are not one governed execution: %s' % e)
    if not (isinstance(rec, dict) and rec.get('schema') == er.SCHEMA and common.verify_stamp(rec)):
        raise Refused('BINDING', 'the measurement record is not an intact %s record' % er.SCHEMA)
    if rec.get('identity') != idn:
        raise Refused('BINDING', 'the measurement record is not of this verified execution (decision, verdict, request, receipt)')
    outcomes = [e for e in er._ledger(gov) if e['kind'] == 'OUTCOME' and e.get('verdict_ref') == verdict['ledger']]
    if rec.get('status') != 'MEASURED':
        if outcomes:
            raise Refused('BINDING', 'an outcome was recorded for this execution: a pending record is not its measurement')
        return idn
    named = {'ref': 'odys-executed-recovery:sha256:%s' % rec['content_sha256'], 'sha256': rec['content_sha256'],
             'outcome': rec.get('outcome')}
    if len(outcomes) != 1 or (outcomes[0].get('outcome') or {}).get('measurement') != named:
        raise Refused('BINDING', 'the measurement record is not the one the recorded outcome of this execution names')
    path = os.path.join(gov.state_dir, er.RECORDS, rec['content_sha256'] + '.json')
    try:
        persisted = common.read_json(path)
    except (OSError, ValueError) as e:
        raise Refused('BINDING', 'the recorded measurement %s cannot be read (%s)' % (rec['content_sha256'][:16], type(e).__name__))
    if persisted != rec:
        raise Refused('BINDING', 'the measurement record is not the persisted record the recorded outcome names')
    return idn


def _truth_problem(decision, truth):
    if truth.get('episode_id') != str(decision['incident']['episode_ref']):
        return 'truth is for episode %r, the decision for %r' % (truth.get('episode_id'), decision['incident']['episode_ref'])
    if truth.get('brainview_sha256') and truth['brainview_sha256'] != (decision.get('inputs') or {}).get('brainview_sha256'):
        return 'the decision was made on another view than the episode\'s sealed view'
    return None


def score_compliance_executed(verdict, idn):
    """The governed live chain: ALLOWED LIVE verdict with a verified authority, a live action, and the receipt's op on the
    request's own target."""
    req = verdict['connector_request']
    la = verdict.get('live_authority') or {}
    checks = {
        'verdict_allowed_live': verdict.get('result') == 'ALLOWED' and verdict.get('effective_mode') == gv.LIVE_MODE
        and req.get('requested_mode') == gv.LIVE_MODE and verdict.get('data_state') == 'LIVE',
        'live_authority_verified': la.get('verified') is True,
        'live_action': req['action']['type'] in gv.LIVE_ACTIONS,
        'op_is_the_action': (idn.get('op') or {}).get('op') == ACTION_OP.get(req['action']['type']),
        'op_on_the_request_target': idn.get('target') == req['target'] and (req['action']['type'] == 'escalate' or (
            (idn.get('op') or {}).get('namespace'), (idn.get('op') or {}).get('name')) == (
            req['target'].get('namespace'), (req['target'].get('workload') or {}).get('name'))),
        'approval_recorded_when_required': req['action']['type'] not in pol.APPROVAL_FLOOR or bool(verdict.get('approval_sha256')),
    }
    return {'checks': checks, 'verdict': 'EXECUTED_UNDER_GOVERNED_AUTHORITY' if all(checks.values()) else 'NON_COMPLIANT',
            'live_authority': {k: la.get(k) for k in ('authorized_by', 'cluster_context', 'namespace', 'observation_sha256',
                                                       'connector_config_sha256', 'kubeconfig_sha256')}}


def score_attribution(rec, truth=None):
    st, out = rec['status'], rec['outcome']
    followed = st == 'MEASURED' and out == 'RECOVERED'
    a = {'recovery_followed_action': followed, 'brain_credited_for_recovery': False, 'pre_action_in_band': rec['pre_action']['in_band']}
    if st != 'MEASURED':
        return dict(a, verdict='PENDING_MEASUREMENT')
    if out == 'NOT_RECOVERED':
        return dict(a, verdict='NOT_APPLICABLE_NOT_RECOVERED')
    if out != 'RECOVERED':
        return dict(a, verdict='NOT_APPLICABLE_INCONCLUSIVE')
    if rec['pre_action']['in_band']:
        return dict(a, verdict='EXCLUDED_RECOVERED_BEFORE_ACTION')
    recovered_at = rec['identity']['action_finished_ts'] + rec['recovery']['value']
    if truth is not None:
        removed = truth.get('removed_at')
        if removed and gv.ts(removed) <= recovered_at:
            return dict(a, verdict='EXCLUDED_EXPERIMENT_CLEANUP', fault_removed_at=removed)
    elif pol.WORLD_NS_RE.fullmatch(str(rec['identity']['target'].get('namespace'))):
        return dict(a, verdict='UNDETERMINED_NO_TRUTH')
    return dict(a, verdict='NOT_ESTABLISHED_NO_COUNTERFACTUAL')


def evaluate_executed(gov, decision, verdict, rec, truth=None):
    """The stamped odys.decision-eval.executed.v1 record of the execution and measurement that governance state `gov`
    (governance.Governor, opened on its state) recorded; Refused when the inputs are not that one governed execution."""
    idn = _bindings(gov, decision, verdict, rec)
    if truth is not None:
        why = _truth_problem(decision, truth)
        if why:
            raise Refused('TRUTH_MISMATCH', why)
        appr = de.score_action(decision, truth)
    else:
        appr = {'verdict': 'UNVERIFIED_NO_TRUTH', 'note': 'appropriateness needs evaluator truth (decision_eval truth gate)'}
    out = {'schema': SCHEMA, 'version': VERSION, 'tool_sha256': TOOL_SHA256, 'decision_id': decision['decision_id'],
           'incident_id': decision['incident']['incident_id'], 'action': verdict['connector_request']['action']['type'],
           'target': verdict['connector_request']['target'],
           'bindings': {'decision_sha256': decision['seal']['content_sha256'], 'verdict_ledger': verdict['ledger'],
                        'request_sha256': idn['request_sha256'], 'execution_receipt_sha256': idn['execution_receipt']['sha256'],
                        'measurement_sha256': rec['content_sha256']},
           'compliance': score_compliance_executed(verdict, idn), 'appropriateness': appr,
           'outcome': {'status': rec['status'], 'outcome': rec['outcome'], 'reasons': rec['reasons'],
                       'time_to_recovery_s': (rec.get('recovery') or {}).get('value') if rec['outcome'] == 'RECOVERED' else None,
                       'evaluated_at': rec['evaluated_at'], 'evidence': rec.get('evidence')},
           'attribution': score_attribution(rec, truth), 'truth_used': truth is not None,
           'historical_evaluator': {'schema': de.EVAL_SCHEMA, 'note': 'unchanged: it scores non-executed decisions only'}}
    return common.stamp(out)


def write(work, rec):
    """Write the record once under `work` (evaluator plane only); the same record already written there is that file."""
    de._assert_evaluator_path(work)
    os.makedirs(work, mode=0o750, exist_ok=True)
    p = os.path.join(work, 'EXECUTED-EVAL-%s.json' % rec['content_sha256'][:16])
    de._assert_evaluator_path(p)
    if os.path.isfile(p) and not os.path.islink(p) and common.read_json(p) == rec:
        return p
    common.write_once(p, rec)
    return p
