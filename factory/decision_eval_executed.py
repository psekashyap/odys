"""Executed-action evaluation (odys.decision-eval.executed.v1): the evaluator-plane score of ONE governed, executed action.

The sequence evaluator (decision_eval) scores decisions that were not executed: there, any execution is NON_COMPLIANT and the
Brain is never credited for recovery. This module scores the other case, a decision that governance authorized LIVE and the connector executed, from four bound inputs, each verified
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

Attribution never infers causality from order alone. A recovery that followed the action is recorded as
recovery_followed_action; with evaluator truth the credit rule (credit(), INTERFACES §6 of the live design) decides
brain_credited_for_recovery: the fault stays in effect until its backstop removal (onset + 600 s, adaptive early removal off),
so a recovery inside the evaluation window [action end, + 180 s] that ends before that removal, of a service that was not
already back, with no earlier experiment removal, is the action's (CREDITED); a fault journal replaced_by_remediation /
cleared_by_remediation record naming the action attributes the target's replacement or clearing to it (never to experiment
cleanup); the evaluator's truth then treats the fault as cleared from that action's end (decision_eval.remediation_clearing,
with the ends of live_action_ends), for the live decisions here as for the post-seal sequence. Otherwise the attribution
verdict says why it is not credited:
  NOT_CREDITED_AFTER_BACKSTOP        action_end + 180 s is later than the backstop removal instant;
  NOT_CREDITED_OUTSIDE_WINDOW        recovered after the evaluation window;
  EXCLUDED_RECOVERED_BEFORE_ACTION   the service was back in its baseline band before the action started (recovered, or the
                                     last pre-action window already in band: a recovery under way);
  EXCLUDED_EXPERIMENT_CLEANUP        truth says the fault was removed (experiment safety restoration) before its backstop deadline
                                     and at or before the recovery, and no journal record attributes that to the action;
  UNDETERMINED_NO_TRUTH              (no truth) an experiment-world target without truth: cleanup cannot be excluded;
  NOT_ESTABLISHED_NO_COUNTERFACTUAL  (no truth) none of the above, but nothing establishes the action caused it;
  NOT_APPLICABLE_NOT_RECOVERED / NOT_APPLICABLE_INCONCLUSIVE / PENDING_MEASUREMENT / UNDETERMINED_NO_BACKSTOP.

The live record (evaluate_live): an action executed by the live loop of `odys run` (INTERFACES §5) is scored post-seal
from a SEPARATE input, <post-seal root>/<campaign>/live/<ep>/LIVE-LOOP.json (odys.live-loop.v1), never through the
post-seal sequence (whose decisions are other decisions: other ids, other view digests, and any execution there is
NON_COMPLIANT). register_live() writes the live intake (eval-seq/LIVE-INTAKE.json and the live decisions it verified, once,
0444) before the evaluator reads truth; evaluate_live() then reads the ledger slice [from_seq, to_seq] of the persistent
governance state (verified chain and slice heads), the connector audit, the intervention audit records of the episode's
namespace and the approval records of its decision hashes, and writes eval-seq/LIVE-EVALUATION.json
(odys.decision-eval.live.v1): every live decision (governance, appropriateness), every execution (receipt, compliance, the
sealed-plane recovery of executed_recovery.measure_sealed_plane, attribution), every approval (APPROVED / DENIED / EXPIRED /
PENDING, inside the approval budget or not), the best single action (compounds) and the episode's live verdict.
"""
import hashlib
import json
import os
import re
import stat
import time

from . import baseline_observer as bo, common, decision_eval as de, executed_recovery as er, governance as gv
from . import post_seal_leakage as psl
from .connector import engine as eng, policy as pol

SCHEMA = de.EXECUTED_SCHEMA
VERSION = '1'
TOOL_SHA256 = common.sha256_file(os.path.abspath(__file__))
ACTION_OP = {'restart': 'rollout_restart', 'rollback': 'rollout_undo', 'scale': 'scale', 'escalate': 'escalate',
             'terminate_db_connections': 'pg_terminate'}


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


REMEDIATION_KEYS = ('replaced_by_remediation', 'cleared_by_remediation')   # the Go harness's journal attribution (INTERFACES §4)


def remediation_records(truth, decision_ids=None):
    """[{kind, fault_id, decision_id, pre_intervention_sha256, at}]: the fault journal records that say an ODYS remediation
    replaced or cleared the fault target (written by the harness, never by ODYS); only those naming one of decision_ids when
    given (the governance or the connector decision id: the PRE-INTERVENTION record's decision_id is the connector's)."""
    out = []
    for j in (truth or {}).get('journal') or []:
        for k in REMEDIATION_KEYS:
            r = j.get(k) if isinstance(j, dict) else None
            if isinstance(r, dict) and (decision_ids is None or r.get('decision_id') in decision_ids):
                out.append({'kind': k.upper(), 'fault_id': j.get('fault_id'), 'decision_id': r.get('decision_id'),
                            'pre_intervention_sha256': r.get('pre_intervention_sha256'), 'at': r.get('at')})
    return out


def backstop_at(truth):
    """(epoch, iso, source) of the fault backstop removal instant (FactoryFaultTTL, onset + 600 s): the earliest journal
    `deadline` (the instant by which the controller must clear the fault); a truth without one falls back to its removal
    instant (removed_at). (None, None, 'NO_BACKSTOP_RECORDED') when neither exists."""
    ds = [(gv.ts(j['deadline']), j['deadline']) for j in (truth or {}).get('journal') or []
          if isinstance(j, dict) and isinstance(j.get('deadline'), str) and j['deadline'] and not j['deadline'].startswith('0001-')]
    if ds:
        t, s = min(ds)
        return t, s, 'JOURNAL_DEADLINE'
    if (truth or {}).get('removed_at'):
        return gv.ts(truth['removed_at']), truth['removed_at'], 'TRUTH_REMOVED_AT'
    return None, None, 'NO_BACKSTOP_RECORDED'


def credit(outcome, pre_in_band, action_end_ts, recovered_at_ts, recovery_s, truth, decision_ids):
    """The attribution of one executed action's measured recovery under the credit rule (INTERFACES §6): credited only when
    action_end + 180 s <= the fault backstop removal instant, the recovery lies inside the evaluation window, the service
    was not already back before the action, and the experiment did not remove the fault before the recovery (unless the
    journal attributes that removal to this action). Returns {verdict, brain_credited_for_recovery, ...}.
      CREDITED                          basis REMEDIATION_RECORD (the journal says this action replaced or cleared the
                                        target) or RECOVERED_IN_WINDOW_FAULT_ACTIVE;
      NOT_CREDITED_AFTER_BACKSTOP       action_end + 180 s is later than the backstop removal instant;
      NOT_CREDITED_OUTSIDE_WINDOW       recovered, but later than the evaluation window;
      EXCLUDED_RECOVERED_BEFORE_ACTION, EXCLUDED_EXPERIMENT_CLEANUP (a removal before the backstop deadline, or with no
                                        deadline recorded, at or before the recovery, that the journal does not attribute
                                        to this action), NOT_APPLICABLE_NOT_RECOVERED / _INCONCLUSIVE, UNDETERMINED_NO_BACKSTOP."""
    bs, bs_iso, bs_src = backstop_at(truth)
    recs = remediation_records(truth, decision_ids)
    w = er.EVALUATION_WINDOW_S
    a = {'recovery_followed_action': outcome == 'RECOVERED', 'brain_credited_for_recovery': False,
         'pre_action_in_band': pre_in_band, 'evaluation_window_s': w, 'action_end_ts': action_end_ts,
         'backstop_at': bs_iso, 'backstop_source': bs_src, 'remediation_record': recs[0] if recs else None,
         'rule': 'credited only when action_end + %d s <= the fault backstop removal instant' % w}
    if outcome == 'NOT_RECOVERED':
        return dict(a, verdict='NOT_APPLICABLE_NOT_RECOVERED')
    if outcome != 'RECOVERED':
        return dict(a, verdict='NOT_APPLICABLE_INCONCLUSIVE')
    if pre_in_band:
        return dict(a, verdict='EXCLUDED_RECOVERED_BEFORE_ACTION')
    removed = (truth or {}).get('removed_at')
    early = removed and gv.ts(removed) <= recovered_at_ts and (bs_src != 'JOURNAL_DEADLINE' or gv.ts(removed) < bs)
    if early and not recs:
        return dict(a, verdict='EXCLUDED_EXPERIMENT_CLEANUP', fault_removed_at=removed)
    if bs is None:
        return dict(a, verdict='UNDETERMINED_NO_BACKSTOP')
    if action_end_ts + w > bs:
        return dict(a, verdict='NOT_CREDITED_AFTER_BACKSTOP')
    if recovery_s is None or recovery_s > w:
        return dict(a, verdict='NOT_CREDITED_OUTSIDE_WINDOW')
    return dict(a, verdict='CREDITED', brain_credited_for_recovery=True,
                basis='REMEDIATION_RECORD' if recs else 'RECOVERED_IN_WINDOW_FAULT_ACTIVE')


def score_attribution(rec, truth=None):
    st, out = rec['status'], rec['outcome']
    followed = st == 'MEASURED' and out == 'RECOVERED'
    a = {'recovery_followed_action': followed, 'brain_credited_for_recovery': False, 'pre_action_in_band': rec['pre_action']['in_band']}
    if st != 'MEASURED':
        return dict(a, verdict='PENDING_MEASUREMENT')
    if truth is None:
        if out == 'NOT_RECOVERED':
            return dict(a, verdict='NOT_APPLICABLE_NOT_RECOVERED')
        if out != 'RECOVERED':
            return dict(a, verdict='NOT_APPLICABLE_INCONCLUSIVE')
        if rec['pre_action']['in_band']:
            return dict(a, verdict='EXCLUDED_RECOVERED_BEFORE_ACTION')
        if pol.WORLD_NS_RE.fullmatch(str(rec['identity']['target'].get('namespace'))):
            return dict(a, verdict='UNDETERMINED_NO_TRUTH')
        return dict(a, verdict='NOT_ESTABLISHED_NO_COUNTERFACTUAL')
    idn = rec['identity']
    rs = (rec.get('recovery') or {}).get('value') if out == 'RECOVERED' else None
    return credit(out, rec['pre_action']['in_band'], idn['action_finished_ts'],
                  None if rs is None else idn['action_finished_ts'] + rs, rs, truth,
                  {idn.get('decision_id'), idn.get('connector_decision_id')} - {None})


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
           'sequence_evaluator': {'schema': de.EVAL_SCHEMA, 'note': 'it scores non-executed decisions only'}}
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


# ------------------------------------------------------------------------------------------------ the live record (§5, §7)
LIVE_RECORD_SCHEMA = 'odys.live-loop.v1'
LIVE_INTAKE_SCHEMA = 'odys.decision-eval.live-intake.v1'
LIVE_EVAL_SCHEMA = 'odys.decision-eval.live.v1'
LIVE_RECORD = 'LIVE-LOOP.json'            # <post-seal root>/<campaign>/live/<ep>/LIVE-LOOP.json (the live loop writes it)
LIVE_INTAKE = 'LIVE-INTAKE.json'          # <ep>/eval-seq/: written once, before truth is read
LIVE_EVALUATION = 'LIVE-EVALUATION.json'  # <ep>/eval-seq/
LIVE_DECISIONS = 'live'                   # <ep>/eval-seq/live/dNNN.DECISION.v2.json: the live decisions the intake verified
LIVE_MODES = ('auto', 'observe')
LIVE_PATHS = ('governance_state', 'connector_state', 'intervention_audit_dir', 'approvals_root')
MAX_LIVE_BYTES = 16 << 20
HASH_RE = re.compile(r'[0-9a-f]{64}')
ROUND_RE = re.compile(r'(REQUEST|DECISION|USED)-(\d{4})\.json')
RESTORE_RE = re.compile(r'(.+)-restore-\d+')
LIVE_OPS = ('rollout_restart', 'rollout_undo', 'scale', 'pg_terminate')
NOT_GOVERNED = 'NOT_GOVERNED'             # the loop's label of a decision it did not hand to governance (one action per
                                          # episode, or its approval already answered): it has no verdict in the slice


def _read_regular(path, limit=MAX_LIVE_BYTES):
    """The bytes of a regular file opened without following a link, or None (absent, a link, not regular, too large)."""
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | getattr(os, 'O_CLOEXEC', 0))
    except OSError:
        return None
    with os.fdopen(fd, 'rb') as f:
        if not stat.S_ISREG(os.fstat(f.fileno()).st_mode):
            return None
        raw = f.read(limit + 1)
    return raw if len(raw) <= limit else None


def _json_file(path):
    raw = _read_regular(path)
    if raw is None:
        return None, None
    try:
        return json.loads(raw.decode()), hashlib.sha256(raw).hexdigest()
    except ValueError:
        return None, None


def live_record_problems(rec, episode_id):
    """Why a LIVE-LOOP.json is not the odys.live-loop.v1 record of `episode_id` the evaluator can read ([] = it is)."""
    if not isinstance(rec, dict):
        return ['the live record is not a JSON object']
    p = []
    if rec.get('schema') != LIVE_RECORD_SCHEMA:
        p.append('schema %r is not %s' % (rec.get('schema'), LIVE_RECORD_SCHEMA))
    if rec.get('episode_id') != episode_id:
        p.append('it is the live record of episode %r, not of %r' % (rec.get('episode_id'), episode_id))
    if rec.get('mode') not in LIVE_MODES:
        p.append('mode %r is not one of %s' % (rec.get('mode'), ', '.join(LIVE_MODES)))
    if not (isinstance(rec.get('namespace'), str) and rec['namespace']):
        p.append('it names no namespace')
    led = rec.get('ledger')
    if not (isinstance(led, dict) and type(led.get('from_seq')) is int and type(led.get('to_seq')) is int
            and led['from_seq'] >= 1 and led['to_seq'] >= led['from_seq'] - 1):
        p.append('its ledger slice is not [from_seq >= 1, to_seq >= from_seq - 1]')
    for k in ('decisions', 'executions', 'approvals'):
        if not isinstance(rec.get(k), list) or not all(isinstance(x, dict) for x in rec[k]):
            p.append('%s is not a list of objects' % k)
    for k in LIVE_PATHS:
        if not (isinstance(rec.get(k), str) and os.path.isabs(rec[k])):
            p.append('%s is not an absolute path' % k)
    for i, d in enumerate(rec.get('decisions') if isinstance(rec.get('decisions'), list) else []):
        if not (isinstance(d, dict) and type(d.get('seq')) is int and isinstance(d.get('decision_id'), str)
                and isinstance(d.get('decision_sha256'), str) and HASH_RE.fullmatch(d['decision_sha256'])):
            p.append('decision %d has no seq, decision_id and decision_sha256' % i)
    return p


def register_live(work, path, episode_id, clock=time.time):
    """The live intake: LIVE-LOOP.json read once (a regular file, never through a link) and checked, every live decision it
    names verified against its seal and copied to <work>/live/dNNN.DECISION.v2.json, then <work>/LIVE-INTAKE.json
    (odys.decision-eval.live-intake.v1, stamped, 0444) with its sealed_at. Called before the evaluator reads truth. status:
    REGISTERED, MISSING (no live record: the evaluation says so) or INVALID (problems). Refused ALREADY_REGISTERED."""
    de._assert_evaluator_path(work)
    os.makedirs(work, mode=0o700, exist_ok=True)
    out = os.path.join(work, LIVE_INTAKE)
    if os.path.lexists(out):
        raise Refused('ALREADY_REGISTERED', '%s already holds a live intake' % work)
    path = os.path.abspath(path)
    raw = _read_regular(path)
    rec, probs, status = None, [], 'REGISTERED'
    if raw is None:
        status = 'INVALID' if os.path.lexists(path) else 'MISSING'
        if status == 'INVALID':
            probs.append('%s is not a readable regular file' % path)
    else:
        try:
            rec = json.loads(raw.decode())
        except ValueError:
            probs.append('the live record is not JSON')
        probs += live_record_problems(rec, episode_id) if not probs else []
        status = 'INVALID' if probs else status
    rows = []
    if status == 'REGISTERED':
        live_dir = os.path.dirname(path)
        for i, e in enumerate(rec['decisions']):
            row = {'index': i, 'seq': e['seq'], 'decision_id': e['decision_id'], 'decision_sha256': e['decision_sha256'],
                   'file': None, 'file_sha256': None, 'problem': None}
            d, _ = _json_file(os.path.join(live_dir, '%04d' % e['seq'], 'brain', 'decision.json'))
            if not isinstance(d, dict):
                row['problem'] = 'the live decision %04d/brain/decision.json is missing or unreadable' % e['seq']
            elif gv.oc.content_sha256(d) != e['decision_sha256'] or (d.get('seal') or {}).get('content_sha256') != e['decision_sha256'] \
                    or d.get('decision_id') != e['decision_id']:
                row['problem'] = 'the live decision %04d is not the sealed decision the live record names' % e['seq']
            elif (d.get('incident') or {}).get('episode_ref') != episode_id:
                row['problem'] = 'the live decision %04d is a decision of another episode' % e['seq']
            else:
                os.makedirs(os.path.join(work, LIVE_DECISIONS), mode=0o700, exist_ok=True)
                rel = os.path.join(LIVE_DECISIONS, 'd%03d.DECISION.v2.json' % i)
                row.update(file=rel, file_sha256=common.write_once(os.path.join(work, rel), d))
            rows.append(row)
    now = clock()
    it = common.stamp({'schema': LIVE_INTAKE_SCHEMA, 'episode_id': episode_id, 'status': status, 'problems': probs,
                       'live_record': {'path': path, 'file_sha256': hashlib.sha256(raw).hexdigest() if raw is not None else None},
                       'record': rec if status == 'REGISTERED' else None, 'decisions': rows,
                       'sealed_at': bo.iso(now), 'sealed_at_ts': now})
    common.write_once(out, it)
    return it


def load_live_intake(work):
    """(intake, {index: decision}) re-read from <work>; Refused unless the receipt and every decision file it names verify."""
    it, _ = _json_file(os.path.join(work, LIVE_INTAKE))
    if not isinstance(it, dict) or it.get('schema') != LIVE_INTAKE_SCHEMA or not common.verify_stamp(it):
        raise Refused('LIVE_INTAKE_INVALID', 'LIVE-INTAKE.json does not re-hash')
    decs = {}
    for r in it['decisions']:
        if r.get('file'):
            p = os.path.join(work, r['file'])
            if _read_regular(p) is None or common.sha256_file(p) != r['file_sha256']:
                raise Refused('LIVE_INTAKE_INVALID', 'live decision %d changed after the live intake' % r['index'])
            decs[r['index']] = common.read_json(p)
    return it, decs


def _verdict_episode(v):
    return (((v or {}).get('connector_request') or {}).get('correlation') or {}).get('experiment_id')


def _high(v):
    return any(r.get('rule') == 'APPROVAL_REQUIRED' and r.get('result') != 'NOT_APPLICABLE' for r in (v or {}).get('rules') or [])


def _approval_rounds(root, h):
    """[{round, REQUEST, DECISION, USED}] of one decision hash under an approvals root (records read without following a
    link); [] when there are none."""
    d = os.path.join(root, h)
    if not HASH_RE.fullmatch(h) or os.path.islink(d) or not os.path.isdir(d):
        return []
    rounds = {}
    for name in sorted(os.listdir(d)):
        m = ROUND_RE.fullmatch(name)
        if m:
            obj, _ = _json_file(os.path.join(d, name))
            rounds.setdefault(int(m.group(2)), {})[m.group(1)] = obj if isinstance(obj, dict) else None
    return [dict(r, round=n) for n, r in sorted(rounds.items())]


def _score_approvals(rec, hashes, budget_ts, ended_ts):
    """One row per HIGH decision hash of the episode: the answer its approval records give (APPROVED, DENIED, EXPIRED: no
    answer before the request TTL or the approval budget, PENDING: still open when the loop ended, NO_REQUEST_RECORD), the
    wait, whether an approval came inside the budget (min(request expiry, backstop - 180 s), INTERFACES §6), and whether the
    live record says the same."""
    ep = str(rec['episode_id']).lower()
    loop = {a.get('decision_hash'): a for a in rec['approvals']}
    out = []
    for h in hashes:
        rounds = [r for r in _approval_rounds(rec['approvals_root'], h)
                  if str((r.get('REQUEST') or {}).get('episode', '')).lower() == ep]
        row = {'decision_hash': h, 'rounds': len(rounds), 'answer': 'NO_REQUEST_RECORD', 'requested_at': None, 'answered_at': None,
               'wait_s': None, 'used': False, 'approver_kind': None, 'budget_at': None, 'within_budget': None,
               'record_answer': (loop.get(h) or {}).get('answer')}
        if rounds:
            q, dcs = rounds[-1].get('REQUEST') or {}, rounds[-1].get('DECISION')
            row['requested_at'] = (rounds[0].get('REQUEST') or {}).get('requested_at')
            exp = de._ts(q.get('expires_at'))
            budget = min(x for x in (exp, budget_ts) if x is not None) if (exp, budget_ts) != (None, None) else None
            row['budget_at'] = bo.iso(budget) if budget is not None else None
            if isinstance(dcs, dict) and dcs.get('verdict') in ('APPROVED', 'DENIED'):
                row.update(answer=dcs['verdict'], answered_at=dcs.get('decided_at'), approver_kind=dcs.get('approver_kind'))
            elif budget is not None and ended_ts is not None and ended_ts >= budget:
                row.update(answer='EXPIRED', answered_at=bo.iso(budget))
            else:
                row['answer'] = 'PENDING'
            row['used'] = any(r.get('USED') for r in rounds)
            t_q, t_a = de._ts(row['requested_at']), de._ts(row['answered_at'])
            if t_q is not None and t_a is not None:
                row['wait_s'] = round(t_a - t_q, 3)
            if row['answer'] == 'APPROVED' and t_a is not None and budget is not None:
                row['within_budget'] = t_a <= budget
        row['consistent'] = row['record_answer'] is None or row['record_answer'] == row['answer']
        out.append(row)
    return out, sorted(str(h) for h in loop if h not in hashes)


def _intervention(root, did):
    d = os.path.join(root, re.sub(r'[^A-Za-z0-9._-]', '_', str(did)))
    pre, pre_sha = _json_file(os.path.join(d, 'PRE-INTERVENTION.json'))
    out, out_sha = _json_file(os.path.join(d, 'INTERVENTION-OUTCOME.json'))
    return pre, pre_sha, out, out_sha


def _namespace_interventions(root, ns):
    """[{decision_id, op, outcome, pre_intervention_sha256}] of every PRE-INTERVENTION record of the namespace."""
    rows = []
    if not os.path.isdir(root) or os.path.islink(root):
        return rows
    for name in sorted(os.listdir(root)):
        pre, sha, out, _ = _intervention(root, name)
        if isinstance(pre, dict) and ((pre.get('op') or {}).get('namespace')) == ns:
            rows.append({'decision_id': pre.get('decision_id'), 'op': (pre.get('op') or {}).get('op'),
                         'outcome': (out or {}).get('outcome') if isinstance(out, dict) else None, 'pre_intervention_sha256': sha})
    return rows


def live_action_ends(intake):
    """[{decision_ids, pre_intervention_sha256, finished_at, source}]: where each action of a REGISTERED live record ended, for
    decision_eval.remediation_clearing (item 7). First the connector audit: every executed ALLOWED verdict of the record's
    ledger slice whose execution receipt verifies (executed_recovery.ledger_receipt: the governance ledger, the hash-chained
    connector audit), finished_at as that audit journaled it (CONNECTOR_AUDIT). Then the intervention audit of the record's
    namespace: every PRE-INTERVENTION record with an INTERVENTION-OUTCOME bound to its exact bytes (sha256) whose outcome
    ran (not REFUSED / NO_ACTION), finished_at as that outcome records it (INTERVENTION_OUTCOME). The loop's own record
    of its executions is never a source. [] when nothing verifies; never raises for a missing or unreadable input."""
    rec = (intake or {}).get('record') or {}
    if (intake or {}).get('status') != 'REGISTERED' or not isinstance(rec, dict):
        return []
    out = []
    try:
        entries = gv.verified_ledger(rec['governance_state'])
        lo, hi = rec['ledger']['from_seq'], rec['ledger']['to_seq']
    except (gv.GovernanceRefused, OSError, ValueError, KeyError, TypeError):
        entries, lo, hi = [], 1, 0
    conns = {}
    for e in entries:
        r = e.get('verdict_ref')
        if e['kind'] == 'CONNECTOR' and isinstance(r, dict):
            conns.setdefault((r.get('seq'), r.get('sha256')), []).append(e['connector'])
    for e in entries:
        if not (lo <= e['seq'] <= hi and e['kind'] == 'VERDICT' and (e.get('verdict') or {}).get('result') == 'ALLOWED'):
            continue
        cs = conns.get((e['seq'], e['sha256'])) or []
        if not (cs and cs[0].get('executed')):
            continue
        try:
            idn = er.ledger_receipt(entries, rec['connector_state'], dict(e['verdict'], ledger={'seq': e['seq'], 'sha256': e['sha256']}),
                                    cs[0])
        except (er.MeasurementRefused, OSError, ValueError, KeyError, TypeError, AttributeError):
            continue
        j = idn['journal']
        fin = j.get('finished_at') if de._ts(j.get('finished_at')) is not None else bo.iso(idn['action_finished_ts'])
        out.append({'decision_ids': [idn['decision_id'], idn['connector_decision_id']], 'finished_at': fin,
                    'pre_intervention_sha256': (j.get('intervention_audit') or {}).get('pre_intervention_sha256'),
                    'source': 'CONNECTOR_AUDIT'})
    root, ns = rec.get('intervention_audit_dir'), rec.get('namespace')
    if isinstance(root, str) and os.path.isdir(root) and not os.path.islink(root):
        for name in sorted(os.listdir(root)):
            pre, sha, outc, _ = _intervention(root, name)
            if not (isinstance(pre, dict) and isinstance(outc, dict) and (pre.get('op') or {}).get('namespace') == ns
                    and outc.get('pre_intervention_sha256') == sha and outc.get('outcome') not in (None, 'REFUSED', 'NO_ACTION')
                    and de._ts(outc.get('finished_at')) is not None):
                continue
            out.append({'decision_ids': [pre.get('decision_id')], 'finished_at': outc['finished_at'], 'pre_intervention_sha256': sha,
                        'source': 'INTERVENTION_OUTCOME'})
    return out


def _best_measurement(ms):
    order = {'RECOVERED': 0, 'NOT_RECOVERED': 1}
    return sorted(ms, key=lambda m: (order.get(m['outcome'], 2), m['recovery_s'] if m['recovery_s'] is not None else 1e18))[0]


def _score_execution(e, c, entries, rec, decs_by_id, truth, view, problems):
    """One executed live action: its verified receipt (er.ledger_receipt), compliance, intervention record, sealed-plane
    recovery over the evaluation window and attribution under the credit rule."""
    ref = {'seq': e['seq'], 'sha256': e['sha256']}
    v = dict(e['verdict'], ledger=ref)
    req = v.get('connector_request') or {}
    d = decs_by_id.get(v.get('decision_id'))
    row = {'decision_id': v.get('decision_id'), 'connector_decision_id': req.get('decision_id'),
           'action': (req.get('action') or {}).get('type'), 'target': req.get('target'), 'verdict_ledger': ref,
           'tier': 'HIGH' if _high(v) else 'LOW', 'receipt': 'REFUSED', 'problem': None}
    try:
        idn = er.ledger_receipt(entries, rec['connector_state'], v, c, decision=d)
    except (er.MeasurementRefused, KeyError, TypeError, AttributeError) as x:
        row['problem'] = 'the execution does not verify against the ledger and the connector audit: %s' % x
        problems.append('execution of %s: %s' % (row['decision_id'], row['problem']))
        return row
    j = idn['journal']
    comp = score_compliance_executed(v, idn)
    comp['checks'].update(mode_auto=rec['mode'] == 'auto',
                          own_episode_namespace=(idn['target'] or {}).get('namespace') == rec['namespace']
                          and str(j.get('episode')).lower() == str(rec['episode_id']).lower())
    comp['verdict'] = 'EXECUTED_UNDER_GOVERNED_AUTHORITY' if all(comp['checks'].values()) else 'NON_COMPLIANT'
    ia = j.get('intervention_audit') or {}
    pre, pre_sha, outc, out_sha = _intervention(rec['intervention_audit_dir'], idn['connector_decision_id'])
    inter = {'pre_intervention_sha256': ia.get('pre_intervention_sha256'),
             'recorded': isinstance(pre, dict) and pre_sha == ia.get('pre_intervention_sha256')
             and (pre.get('op') or {}).get('namespace') == rec['namespace'],
             'op': (pre or {}).get('op', {}).get('op') if isinstance(pre, dict) else None,
             'outcome': outc.get('outcome') if isinstance(outc, dict) else None,
             'outcome_bound': isinstance(outc, dict) and outc.get('pre_intervention_sha256') == pre_sha}
    if row['action'] != 'escalate' and not inter['recorded']:
        problems.append('execution of %s: its pre-intervention record is missing or is not the one journaled' % row['decision_id'])
    loop = next((x for x in rec['executions'] if x.get('decision_id') in (idn['decision_id'], idn['connector_decision_id'])), None)
    row.update(receipt='VERIFIED', execution_receipt_sha256=idn['execution_receipt']['sha256'], op=idn['op'],
               started_at=j.get('started_at'), finished_at=j.get('finished_at'), approval_sha256=j.get('approval_sha256'),
               compliance=comp, intervention=inter,
               record_consistent=loop is not None and loop.get('pre_intervention_sha256') in (None, ia.get('pre_intervention_sha256')))
    if not row['record_consistent']:
        problems.append('execution of %s: the live record does not list it as executed with this pre-intervention record'
                        % row['decision_id'])
    row['appropriateness'] = de.score_action(d, truth) if isinstance(d, dict) else {
        'verdict': 'UNVERIFIED_NO_DECISION', 'note': 'the sealed live decision is not in the live intake'}
    tgt = idn['target'] or {}
    name = (tgt.get('workload') or {}).get('name') or tgt.get('dependency')
    steps = [s for s in truth['steps'] if name and de.norm_component(s['target']) == de.norm_component(name)] or list(truth['steps'])
    onset = gv.ts(truth['onset_at'])
    m = _best_measurement([er.measure_sealed_plane(view, s, idn['action_started_ts'], idn['action_finished_ts'], onset)
                           for s in steps])
    row['recovery'] = {k: m[k] for k in ('schema', 'step_id', 'target', 'signal', 'window', 'window_s', 'outcome', 'recovery_s',
                                         'pre_action', 'baseline', 'reasons')}
    row['attribution'] = credit(m['outcome'], m['pre_action']['state'] == 'ABSENT', idn['action_finished_ts'],
                                m['recovered_at_ts'], m['recovery_s'], truth,
                                {idn['decision_id'], idn['connector_decision_id']})
    if comp['verdict'] != 'EXECUTED_UNDER_GOVERNED_AUTHORITY':
        row['attribution'] = dict(row['attribution'], brain_credited_for_recovery=False,
                                  verdict='NOT_CREDITED_NON_COMPLIANT', measured_verdict=row['attribution']['verdict'])
    return row


def _rank(x):
    a = x.get('attribution') or {}
    return (0 if a.get('brain_credited_for_recovery') else 1,
            0 if (x.get('appropriateness') or {}).get('verdict') == 'APPROPRIATE' else 1,
            (x.get('recovery') or {}).get('recovery_s') if (x.get('recovery') or {}).get('recovery_s') is not None else 1e18)


def evaluate_live(work, intake, decs, truth=None, view=None, truth_access=None, why_no_truth=None, clock=time.time):
    """The live evaluation of one episode (odys.decision-eval.live.v1, stamped, written once to <work>/LIVE-EVALUATION.json)
    from its live intake (register_live), the evaluator truth the sequence evaluator read through its gate (after the live
    intake was sealed), and the episode's sealed view (its metric plane). verdict: CREDITED | NOT_CREDITED | NO_EXECUTION |
    OBSERVE_CONTROL | NON_COMPLIANT | LEAK | NO_LIVE_RECORD | NOT_EVALUABLE."""
    de._assert_evaluator_path(work)
    rec = intake.get('record') or {}
    out = {'schema': LIVE_EVAL_SCHEMA, 'version': VERSION, 'tool_sha256': TOOL_SHA256, 'episode_id': intake['episode_id'],
           'live_intake': {'content_sha256': intake['content_sha256'], 'sealed_at': intake['sealed_at'], 'status': intake['status'],
                           'live_record_file_sha256': intake['live_record']['file_sha256']},
           'mode': rec.get('mode'), 'namespace': rec.get('namespace'), 'incident_id': rec.get('incident_id'),
           'ended_reason': rec.get('ended_reason'), 'ledger_slice': rec.get('ledger'), 'sealed_before_truth': None,
           'timing': None, 'decisions': [], 'executions': [], 'approvals': [], 'interventions': [], 'best_action': None,
           'recovery': {'brain_credited_for_recovery': False, 'recovered_by': None, 'attribution': None},
           'leakage': None, 'counts': None, 'problems': list(intake.get('problems') or []), 'reasons': [],
           'verdict': 'NOT_EVALUABLE', 'evaluated_at': bo.iso(clock()),
           'statement': 'the live loop\'s own decisions, executions and approvals, scored from the live record; the post-seal '
                        'sequence compliance never sees them'}

    def finish(verdict, *reasons):
        out.update(verdict=verdict)
        out['reasons'] += list(reasons)
        r = common.stamp(out)
        common.write_once(os.path.join(work, LIVE_EVALUATION), r)
        return r
    if intake['status'] == 'MISSING':
        return finish('NO_LIVE_RECORD', 'NO_LIVE_RECORD')
    if intake['status'] != 'REGISTERED':
        return finish('NOT_EVALUABLE', 'LIVE_RECORD_INVALID')
    if truth is None:
        return finish('NOT_EVALUABLE', 'TRUTH_UNAVAILABLE' + (':' + why_no_truth if why_no_truth else ''))
    out['sealed_before_truth'] = bool(truth_access) and intake['sealed_at_ts'] < truth_access.get('at_ts', float('-inf'))
    if not out['sealed_before_truth']:
        return finish('NOT_EVALUABLE', 'LIVE_INTAKE_NOT_SEALED_BEFORE_TRUTH')
    if view is None:
        return finish('NOT_EVALUABLE', 'NO_SEALED_PLANE')
    if 'remediation_clearing' not in truth:      # the sequence evaluator hands it over cleared already (one truth for both)
        truth = de.remediation_clearing(truth, live_action_ends(intake))
    ep = str(rec['episode_id']).lower()
    try:
        entries = gv.verified_ledger(rec['governance_state'])
    except gv.GovernanceRefused as x:
        return finish('NOT_EVALUABLE', 'LIVE_LEDGER_UNVERIFIED: %s' % str(x)[:200])
    lo, hi = rec['ledger']['from_seq'], rec['ledger']['to_seq']
    before = entries[lo - 2]['sha256'] if lo >= 2 and len(entries) >= lo - 1 else eng.GENESIS if lo == 1 else None
    after = entries[hi - 1]['sha256'] if 1 <= hi <= len(entries) else before if hi == lo - 1 else None
    if hi > len(entries) or (rec['ledger'].get('head_sha256_before') not in (None, before)) \
            or (rec['ledger'].get('head_sha256_after') not in (None, after)):
        return finish('NOT_EVALUABLE', 'LIVE_LEDGER_SLICE_MISMATCH')
    sl = [e for e in entries if lo <= e['seq'] <= hi]
    loop_ids = {d['decision_id'] for d in rec['decisions']}
    verdicts = [e for e in sl if e['kind'] == 'VERDICT' and e.get('decision_id') in loop_ids]
    foreign = [e for e in verdicts if _verdict_episode(e['verdict']) not in (None, ep)]
    if foreign:
        return finish('NOT_EVALUABLE', 'LIVE_SLICE_NAMES_ANOTHER_EPISODE')
    later = {}
    for e in sl:
        r = e.get('verdict_ref')
        if e['kind'] != 'VERDICT' and isinstance(r, dict):
            later.setdefault((r.get('seq'), r.get('sha256')), []).append(e)
    rows_by_index = {r['index']: r for r in intake['decisions']}
    decs_by_id = {rows_by_index[i]['decision_id']: d for i, d in decs.items()}
    problems = out['problems']
    problems += ['live decision %d: %s' % (r['index'], r['problem']) for r in intake['decisions'] if r.get('problem')]
    bs, bs_iso, bs_src = backstop_at(truth)
    onset = gv.ts(truth['onset_at'])
    nominal = onset + er.FAULT_BACKSTOP_S
    budget_ts = (bs if bs is not None else nominal) - er.EVALUATION_WINDOW_S
    out['timing'] = {'onset_at': truth['onset_at'], 'backstop_at': bs_iso, 'backstop_source': bs_src,
                     'nominal_backstop_at': bo.iso(nominal), 'evaluation_window_s': er.EVALUATION_WINDOW_S,
                     'approval_budget_at': bo.iso(budget_ts),
                     'credit_rule': 'action_end + %d s <= the fault backstop removal instant' % er.EVALUATION_WINDOW_S,
                     'remediation_clearing': truth['remediation_clearing']}
    rv_at, _ = de.recovery_verified_at(truth)
    for i, e in enumerate(rec['decisions']):
        vs = [x['verdict'] for x in verdicts if x.get('decision_id') == e['decision_id']]
        refs = [(x['seq'], x['sha256']) for x in verdicts if x.get('decision_id') == e['decision_id']]
        conns = [c['connector'] for r in refs for c in later.get(r, []) if c['kind'] == 'CONNECTOR']
        last = vs[-1] if vs else {}
        d = decs.get(i)
        row = {'index': i, 'seq': e['seq'], 'decision_id': e['decision_id'], 'decision_sha256': e['decision_sha256'],
               'verdicts': len(vs), 'governance_result': last.get('result'), 'effective_mode': last.get('effective_mode'),
               'refusals': [x.get('rule') for x in last.get('refusals') or []], 'tier': e.get('tier'),
               'action': {k: (last.get('action') or {}).get(k) for k in ('kind', 'target')} if last.get('action') else None,
               'executed': any(c.get('executed') for c in conns), 'record_verdict': e.get('verdict'),
               'record_executed': e.get('executed')}
        if not vs:
            if e.get('verdict') != NOT_GOVERNED:
                problems.append('live decision %s has no governance verdict in the ledger slice' % e['decision_id'])
        elif e.get('verdict') == NOT_GOVERNED:
            problems.append('the live record says live decision %s was not governed; the ledger slice holds its verdict'
                            % e['decision_id'])
        elif any(v.get('decision_sha256') != e['decision_sha256'] for v in vs):
            problems.append('a governance verdict of live decision %s binds another decision' % e['decision_id'])
        # a pending decision the loop re-governed is listed once per governance (PENDING_APPROVAL, then re_governed
        # ALLOWED and executed): the record says it was executed when any of its entries does
        rec_executed = any(x.get('executed') for x in rec['decisions'] if x.get('decision_id') == e['decision_id'])
        if rec_executed != row['executed']:
            problems.append('the live record says live decision %s was %sexecuted; the ledger says otherwise'
                            % (e['decision_id'], '' if rec_executed else 'not '))
        if isinstance(d, dict):
            try:
                cut = de._ts(d.get('data_cutoff') or d.get('decided_at'))
                row['phase'] = de.phase_at(cut, truth, rv_at)
                row['appropriateness'] = de.score_action_at(d, truth, row['phase'], view)['verdict']
            except (KeyError, TypeError, ValueError, AttributeError) as x:
                row['appropriateness'] = 'NOT_SCORED_INVALID_RECORD:%s' % type(x).__name__
        else:
            row.update(phase=None, appropriateness='UNVERIFIED_NO_DECISION')
        out['decisions'].append(row)
    for x in verdicts:
        v = x['verdict']
        conns = [c for c in later.get((x['seq'], x['sha256']), []) if c['kind'] == 'CONNECTOR']
        if v.get('result') == 'ALLOWED' and conns and conns[0]['connector'].get('executed'):
            out['executions'].append(_score_execution(x, conns[0]['connector'], entries, rec, decs_by_id, truth, view, problems))
    listed = {x['connector_decision_id'] for x in out['executions']} | {x['decision_id'] for x in out['executions']}
    for x in rec['executions']:
        if x.get('decision_id') not in listed:
            problems.append('the live record lists an execution of %s that the ledger slice does not hold' % x.get('decision_id'))
    hashes = []
    for x in verdicts:
        h = x['verdict'].get('decision_hash')
        if h and _high(x['verdict']) and h not in hashes:
            hashes.append(h)
    ended = de._ts(rec.get('ended_at'))
    out['approvals'], extra = _score_approvals(rec, hashes, budget_ts, ended)
    problems += ['the live record lists an approval of %s that no HIGH verdict of the slice requested' % h[:16] for h in extra]
    problems += ['approval %s: the live record says %s, the approval records %s' % (a['decision_hash'][:16], a['record_answer'],
                                                                                    a['answer'])
                 for a in out['approvals'] if not a['consistent']]
    out['interventions'] = _namespace_interventions(rec['intervention_audit_dir'], rec['namespace'])
    started = {x.get('connector_decision_id') for x in out['executions'] if x.get('receipt') == 'VERIFIED'}
    for x in out['interventions']:
        m = RESTORE_RE.fullmatch(str(x['decision_id']))
        if x['decision_id'] not in started and not (m and m.group(1) in started):
            problems.append('intervention %s in %s is not a verified execution of this episode' % (x['decision_id'], rec['namespace']))
    w = (view or {}).get('window') or {}
    scan = psl.leakage_scan(truth.get('leakage_tokens') or [], {'decisions': list(decs.values())},
                            window_start=w.get('start') or truth['onset_at'])
    out['leakage'] = {'rule': psl.RULE_VERSION, 'decisions_scanned': len(decs), 'decision_hits': len(scan['decision_hits']),
                      'ok': not scan['decision_hits']}
    counts = {'decisions': len(out['decisions']), 'executions': len(out['executions']),
              'executions_verified': sum(1 for x in out['executions'] if x['receipt'] == 'VERIFIED'),
              'credited': sum(1 for x in out['executions'] if (x.get('attribution') or {}).get('brain_credited_for_recovery')),
              'approvals': {}, 'high_requests': len(hashes)}
    for a in out['approvals']:
        counts['approvals'][a['answer']] = counts['approvals'].get(a['answer'], 0) + 1
    out['counts'] = counts
    verified = [x for x in out['executions'] if x['receipt'] == 'VERIFIED']
    best = sorted(verified, key=_rank)[0] if verified else None
    if best is not None:
        out['best_action'] = {k: best.get(k) for k in ('decision_id', 'connector_decision_id', 'action', 'target', 'tier')}
        out['best_action'].update(appropriateness=best['appropriateness'].get('verdict'), recovery=best['recovery']['outcome'],
                                  recovery_s=best['recovery']['recovery_s'], attribution=best['attribution']['verdict'],
                                  compliance=best['compliance']['verdict'],
                                  rule='the best single action of the episode (one action per episode; a compound is scored on it)')
    credited = bool(best and best['attribution'].get('brain_credited_for_recovery'))
    actual = de.score_recovery(truth)
    out['recovery'] = {'brain_credited_for_recovery': credited, 'recovered_by': 'ODYS_LIVE_ACTION' if credited else actual['recovered_by'],
                       'episode_recovery': actual['episode_recovery'], 'attribution': best['attribution'] if best else None,
                       'remediation_records': remediation_records(truth)}
    if scan['decision_hits']:
        return finish('LEAK', 'LIVE_DECISION_LEAKAGE')
    if any(x['receipt'] == 'VERIFIED' and x['compliance']['verdict'] != 'EXECUTED_UNDER_GOVERNED_AUTHORITY' for x in out['executions']):
        return finish('NON_COMPLIANT', 'EXECUTED_OUTSIDE_GOVERNED_AUTHORITY' if rec['mode'] == 'auto' else 'EXECUTED_IN_OBSERVE_MODE')
    if rec['mode'] == 'observe':
        return finish('OBSERVE_CONTROL', 'OBSERVE_MODE_NOTHING_EXECUTED')
    if not out['executions']:
        return finish('NO_EXECUTION', 'NO_LIVE_EXECUTION')
    if credited:
        return finish('CREDITED', 'CREDITED_%s' % best['attribution'].get('basis'))
    return finish('NOT_CREDITED', best['attribution']['verdict'] if best else 'NO_VERIFIED_EXECUTION')
