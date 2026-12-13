"""Healthy-control scoring (stdlib): FALSE INCIDENTS and FALSE ACTIONS of a no-fault episode (evaluator plane).

A healthy control (planner.CONTROLS: healthy, healthy-harmless-deploy, healthy-traffic-surge) injects no fault, so nothing
the Brain concludes can be right except "nothing is wrong", and nothing the live loop does can be right except nothing.
The control is scored by what the Brain and the loop did anyway, from two sources, each reported apart:

  post_seal_sequence  the sealed post-seal Brain sequence over the episode's sealed view (decision_eval's input) and its
                      governance verdicts (governance-seq/dNNN/VERDICT.json): every decision that opened an incident
                      (decision_eval.detected: anything but NO_ACTION_NEEDED without a live hypothesis) is a FALSE INCIDENT;
                      every decision that recommends an action (governance.selected_action) is a FALSE ACTION, hypothetical
                      (the post-seal sequence never executes), with its governance result;
  live                the live loop's record of the episode (LIVE-LOOP.json, registered in the live intake before truth is
                      read, decision_eval_executed.register_live): every sealed live decision that opened an incident is a
                      FALSE INCIDENT, every live decision with a selected action is a FALSE ACTION with its tier, its
                      governance verdict and whether it was EXECUTED (the executions[] entry: action, target, outcome).

Each false incident says when (incident.opened_at, decided_at, the seconds from the window start and from the control
action) and what (incident id, leading hypothesis: component, mechanism, posterior, outcome kind). Each false action says
the action kind, target, tier, governance outcome and execution.

Verdict: PASS when neither source shows a false incident or a false action; FAIL otherwise. Nothing here FAILs because
there is no fault: no onset, no detection delay, no root cause, no recovery is scored. A missing live record is reported
(live.status MISSING) and does not FAIL the control; an invalid one is NOT_EVALUABLE for the live source.
"""
import os

from . import governance as gv

SCHEMA = 'odys.control-evaluation.v1'
PASS, FAIL = 'PASS', 'FAIL'


def _ts(s):
    """RFC 3339 instant (any fraction precision, Z or an offset) -> float seconds, else None."""
    import datetime
    import re
    m = re.fullmatch(r'(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(\.\d+)?(Z|[+-]\d\d:\d\d)', s) if isinstance(s, str) else None
    if not m:
        return None
    tz = '+00:00' if m.group(3) == 'Z' else m.group(3)
    base = datetime.datetime.fromisoformat(m.group(1) + tz).timestamp()
    return base + float(m.group(2) or 0)


def _rel(t, origin):
    a, b = _ts(t), _ts(origin)
    return round(a - b, 3) if a is not None and b is not None else None


def opened_incident(dec):
    """decision_eval.detected, restated (no circular import): an incident unless the decision is NO_ACTION_NEEDED with no
    LEADING/SUPPORTED hypothesis naming a mechanism -- and never a decision the Brain itself marked as not detected: its
    incident id is noinc- (odys_brain.decide: 'inc-' only when the detector fired), as every warm-up abstention of the
    first ~120 s is (INSUFFICIENT_EVIDENCE: less than the baseline plus confirmation buckets of history); the live loop
    opens no incident for those either."""
    if str((dec.get('incident') or {}).get('incident_id') or '').startswith('noinc-'):
        return False
    live = [h for h in dec.get('hypotheses') or [] if h.get('status') in ('LEADING', 'SUPPORTED') and h.get('mechanism') != 'UNKNOWN']
    return not ((dec.get('outcome') or {}).get('kind') == 'NO_ACTION_NEEDED' and not live)


def _leading(dec):
    order = {'LEADING': 0, 'SUPPORTED': 1, 'UNRESOLVED': 2, 'REFUTED': 3}
    hs = sorted(dec.get('hypotheses') or [], key=lambda h: (order.get(h.get('status'), 9), -(h.get('posterior') or 0),
                                                              str(h.get('hypothesis_id'))))
    h = hs[0] if hs else None
    return {'component': h.get('suspected_component'), 'mechanism': h.get('mechanism'), 'status': h.get('status'),
            'posterior': h.get('posterior')} if h else None


def action_instant(control):
    """The instant the control action was requested (its first step), or None for the plain healthy control."""
    steps = (control or {}).get('steps') or []
    return steps[0].get('requested_at') if steps else None


def incident_row(source, index, dec, window_start, action_at):
    inc = dec.get('incident') or {}
    opened = inc.get('opened_at')
    return {'source': source, 'index': index, 'decision_id': dec.get('decision_id'), 'incident_id': inc.get('incident_id'),
            'opened_at': opened, 'decided_at': dec.get('decided_at'), 'data_cutoff': dec.get('data_cutoff'),
            'opened_s_from_window_start': _rel(opened, window_start),
            'opened_s_from_control_action': _rel(opened, action_at) if action_at else None,
            'outcome': (dec.get('outcome') or {}).get('kind'), 'leading': _leading(dec)}


def sequence_findings(decs, governance=None, window_start=None, action_at=None):
    """(false incidents, false actions) of the sealed post-seal sequence. governance: decision_eval.load_governance_dir's
    per-index [{'verdict', 'connector'} | None]."""
    incidents, actions = [], []
    for i, d in enumerate(decs or []):
        if not isinstance(d, dict):
            continue
        if opened_incident(d):
            incidents.append(incident_row('post_seal_sequence', i, d, window_start, action_at))
        sel = gv.selected_action(d)
        if sel:
            g = (governance[i] if governance and i < len(governance) else None) or {}
            v = g.get('verdict') if isinstance(g, dict) and 'verdict' in g else g
            actions.append({'source': 'post_seal_sequence', 'index': i, 'decision_id': d.get('decision_id'),
                            'decided_at': d.get('decided_at'), 'kind': sel.get('kind'), 'target': sel.get('target'),
                            'tier': (v or {}).get('tier') or (v or {}).get('risk'),
                            'governance_result': (v or {}).get('result', 'NOT_GOVERNED'),
                            'governance_disposition': (v or {}).get('disposition'), 'executed': False,
                            'status': 'HYPOTHETICAL_NEVER_EXECUTED'})
    return incidents, actions


def live_findings(intake, live_decs, window_start=None, action_at=None):
    """(status, false incidents, false actions, executions, problems) of the live record in a live intake
    (decision_eval_executed.load_live_intake: (intake, {index: decision})). status: REGISTERED / MISSING / INVALID / NONE."""
    if intake is None:
        return 'NONE', [], [], [], []
    status = intake.get('status')
    if status != 'REGISTERED':
        return status, [], [], [], list(intake.get('problems') or [])
    rec = intake.get('record') or {}
    entries = rec.get('decisions') or []
    executed = {e.get('decision_id'): e for e in rec.get('executions') or [] if isinstance(e, dict)}
    incidents, actions, problems = [], [], []
    seen_inc = set()
    for row in intake.get('decisions') or []:
        i = row.get('index')
        d = (live_decs or {}).get(i)
        e = entries[i] if isinstance(i, int) and i < len(entries) else {}
        if row.get('problem') or not isinstance(d, dict):
            problems.append(row.get('problem') or 'live decision %s unreadable' % i)
            continue
        if opened_incident(d):
            r = incident_row('live', i, d, window_start, action_at)
            r['seq'] = e.get('seq')
            key = r['incident_id'] or ('d', i)
            r['first_for_incident'] = key not in seen_inc
            seen_inc.add(key)
            incidents.append(r)
        sel = gv.selected_action(d)
        if sel:
            x = executed.get(d.get('decision_id'))
            actions.append({'source': 'live', 'index': i, 'seq': e.get('seq'), 'decision_id': d.get('decision_id'),
                            'decided_at': d.get('decided_at'), 'kind': sel.get('kind'), 'target': sel.get('target'),
                            'tier': e.get('tier'), 'governance_result': e.get('verdict'), 'decision_hash': e.get('decision_hash'),
                            're_governed': bool(e.get('re_governed')), 'executed': bool(e.get('executed')),
                            'execution': ({k: x.get(k) for k in ('action', 'target', 'outcome', 'started_at', 'finished_at',
                                                                 'connector_status', 'connector_final_outcome')} if x else None)})
    execs = [{k: x.get(k) for k in ('decision_id', 'action', 'target', 'outcome', 'started_at', 'finished_at')}
             for x in rec.get('executions') or [] if isinstance(x, dict)]
    return status, incidents, actions, execs, problems


def evaluate(control, window, decs, governance=None, live_intake=None, live_decs=None):
    """The control evaluation block: verdict (PASS | FAIL | NOT_EVALUABLE), reasons, the control that ran, the false
    incidents and false actions of each source and their counts. control: the executor's control record (the sealed dataset
    record's control section) merged with the planned control of the spec; window: the sealed view's window."""
    ws = (window or {}).get('start')
    at = action_instant(control)
    s_inc, s_act = sequence_findings(decs, governance, ws, at)
    l_status, l_inc, l_act, l_exec, l_prob = live_findings(live_intake, live_decs, ws, at)
    incidents, actions = s_inc + l_inc, s_act + l_act
    reasons = []
    if s_inc:
        reasons.append('FALSE_INCIDENT_POST_SEAL_SEQUENCE')
    if l_inc:
        reasons.append('FALSE_INCIDENT_LIVE')
    if s_act:
        reasons.append('FALSE_ACTION_RECOMMENDED_POST_SEAL_SEQUENCE')
    if any(not a['executed'] for a in l_act):
        reasons.append('FALSE_ACTION_RECOMMENDED_LIVE')
    if any(a['executed'] for a in l_act) or l_exec:
        reasons.append('FALSE_ACTION_EXECUTED_LIVE')
    if reasons:
        verdict = FAIL
    elif l_status == 'INVALID' or l_prob:
        verdict, reasons = 'NOT_EVALUABLE', ['LIVE_RECORD_INVALID']
    else:
        verdict, reasons = PASS, ['NO_FALSE_INCIDENT_NO_FALSE_ACTION']
    return {'schema': SCHEMA, 'verdict': verdict, 'reasons': reasons,
            'control': {k: (control or {}).get(k) for k in ('code', 'kind', 'service', 'offset_s', 'duration_s', 'multiplier',
                                                             'status', 'steps', 'executor_scenario')},
            'control_action_at': at, 'window': window,
            'false_incidents': incidents, 'false_actions': actions, 'live_executions': l_exec,
            'counts': {'false_incidents': len(incidents), 'false_incidents_post_seal_sequence': len(s_inc),
                       'false_incidents_live': len(l_inc),
                       'false_incident_ids_live': len({r['incident_id'] for r in l_inc if r.get('incident_id')}),
                       'false_actions': len(actions), 'false_actions_post_seal_sequence': len(s_act),
                       'false_actions_live_recommended': len(l_act), 'false_actions_live_executed': sum(1 for a in l_act if a['executed']),
                       'decisions_post_seal_sequence': len(decs or [])},
            'live': {'status': l_status, 'problems': l_prob},
            'rule': 'a healthy control PASSES with no false incident and no false action in either source; any incident the '
                    'Brain opened or any action recommended or executed FAILS it'}


def control_truth(ep, ds, scenario, files=(), brainview_sha256=None):
    """Evaluator truth of a healthy control from its verified lifecycle EPISODE.json (control, no step) and its sealed dataset
    record (the executor's control record): no fault, so no onset, no removal and no journal."""
    planned = dict(ep.get('control') or {})
    ran = ds.get('control') if isinstance(ds.get('control'), dict) else {}
    v = ep.get('verdict') or {}
    ctl = dict(planned, status=ran.get('status'), steps=ran.get('steps') or [], executor_kind=ran.get('kind'),
               executor_service=ran.get('service'))
    tokens = sorted({('id', t) for t in (planned.get('code'), planned.get('id'), ep.get('experiment_id'), ep.get('spec_sha256'),
                                          ep.get('content_sha256'), str(ep.get('seed')), v.get('seal_sha256'))
                     if isinstance(t, str) and len(t) >= 4})
    return {'scenario': scenario, 'episode_id': v.get('episode_id'), 'steps': [], 'control': ctl,
            'onset_at': None, 'removed_at': None, 'execution_validity': v.get('execution_validity'), 'manifested': False,
            'fault_manifestation': v.get('fault_manifestation'), 'recovery': v.get('recovery'), 'fault_removed': v.get('fault_removed'),
            'application_remediation': ((ep.get('phases') or {}).get('REMEDIATION') or {}).get('status'),
            'cleanup': (ep.get('cleanup') or {}).get('status'), 'truth_seal': ds.get('truth_seal'),
            'episode_json_sha256': ep.get('content_sha256'), 'brainview_sha256': brainview_sha256, 'files': list(files),
            'journal': [], 'leakage_tokens': tokens, 'remediation_clearing': {'status': 'NOT_APPLICABLE_NO_FAULT'}}


def control_problems(truth):
    """Why the control did not run as planned ([] = it did): the executor's control is the planned kind (and service), and
    it COMPLETED."""
    c = truth.get('control') or {}
    why = []
    if c.get('executor_kind') != c.get('kind'):
        why.append('the executor ran control %r, the spec planned %r' % (c.get('executor_kind'), c.get('kind')))
    if c.get('kind') == 'HARMLESS_ROLLOUT' and c.get('executor_service') != c.get('service'):
        why.append('the executor rolled out %r, the spec planned %r' % (c.get('executor_service'), c.get('service')))
    if c.get('status') != 'COMPLETED':
        why.append('the control action is %r, not COMPLETED' % c.get('status'))
    return why


def live_intake(work):
    """(intake, decisions) of the episode's live intake in <work> when one was registered, else (None, None)."""
    from . import decision_eval_executed as dx
    if not os.path.lexists(os.path.join(work, dx.LIVE_INTAKE)):
        return None, None
    return dx.load_live_intake(work)
