"""Independent evaluation of a sealed odys.decision.sequence.v1 (decision 0 at detection + scheduled reassessments) against
evaluator truth (stdlib only). The single-decision mode (decision_eval.py) is unchanged; this module reuses its scorers.

THE EVALUATOR PLANE. Nothing here is read by Brain-side code; writes under the Brain-readable roots are refused.

Order (sealed-before-truth, as decision_eval):
  1. intake   register_sequence(): the sequence, every decision and every trace are written once (0444) into the work dir with ONE
              receipt (content and file sha256s, sealed_at). Contract problems are not refused here: they are recorded and every
              affected decision is reported FAIL, explicitly;
  2. gate     evaluate_sequence(): the receipt re-hashes; brain_scorecard._ledger_gate (one TRUTH-ACCESS entry) BEFORE truth;
              the Brain-safe inputs (view, score records) are read before the gate;
  3. truth    FactoryTruth (SCENARIOS.json, EPISODE.json, journal, dataset record), loaded once;
  4. scores   reported SEPARATELY:
     first_decision  decision 0 scored exactly as decision_eval scores a single decision (detection timing and credit, diagnosis,
                     in-trace trajectory, XAI fidelity, action, policy compliance, overall). A better later result never replaces it;
     decisions[i]    per decision: phase at its data_cutoff (PRE_INJECTION / FAULT_ACTIVE / AFTER_FAULT_REMOVAL / AFTER_RECOVERY:
                     removal = the latest journal removed_at, recovery = the controller's RECOVERY_VERIFIED verdict instant, the
                     latest journal last_progress_at when every step is RECOVERY_VERIFIED and RECOVERED; without it no decision is
                     AFTER_RECOVERY), diagnosis and localization vs truth, evidence
                     quality (strict XAI fidelity: a MODEL_SCORE item PASSes only when it resolves in a supplied, seal-verified
                     score record that passes contracts.score_admission at the decision's data_cutoff for the component of every
                     hypothesis it supports), phase-aware action appropriateness and justified inaction, the governance verdict
                     and disposition for that decision, and the FUTURE-INFORMATION check;
     trajectory      diagnosis per decision, diagnosis changes and flip-flops (from the evaluator's own (component, mechanism)
                     leader, not the Brain's sequence.changes), first cutoff with a MATCH and its time from detection, final;
     recovery        actual (the Factory's experiment-safety restoration) and hypothetical (each Brain recommendation, never
                     executed). The Brain is never credited with the Factory's recovery;
  5. record   odys.decision-sequence-eval.v1 (stamped, write-once SEQUENCE-EVALUATION.json) with per-decision and sequence
              Mission Control projections (odys.decision.evaluation.v1), blinding NON_BLIND unless LIVE and a blind campaign.

Future-information check, per decision (any violation = FAIL for that decision, never averaged away):
  - the decision, its trace, decision+trace cross-checks, contracts sequence_rules and sequence_problems (chain, seals, no
    rewritten decision) all pass; data_cutoff exists and is not after decided_at;
  - every METRIC/LOG/TRACE/K8S_STATUS/TOPOLOGY pointer resolves in the sealed view; the node it names is timestamped at or before
    data_cutoff (a timestamped item: its latest of at/start/end/observed_at/...; a scalar: its nearest timestamped ancestor).
    A container whose items straddle the cutoff (a whole series, a whole event list) is CONTAINER_SPANS_CUTOFF: neither a proven
    violation nor proven clean, so UNVERIFIED, never PASS; so is a container whose items all lie after the cutoff
    (CONTAINER_ONLY_AFTER_CUTOFF: the claim may be a negative one). Only a timestamped item after the cutoff is proof (FAIL);
  - every used score (inputs.score_sha256s) is supplied and passes contracts.score_admission at data_cutoff (not supplied:
    UNVERIFIED). A cited score's subject, pointer or undeclared source is evidence quality (decisions[i].evidence), not future
    information; INVESTIGATION_RESULT items cannot be time-checked (UNVERIFIED).
  Verdict FAIL if anything fails; PASS only if everything passes (and something was checked); otherwise UNVERIFIED.

  python3 -I -B ops/factory/v2/decision_eval_seq.py evaluate-sequence --work DIR --sequence-dir EP/brain --brainview V.json \\
      --scenarios ~/odys-evidence/v1/evaluator/SCENARIOS.json [--governance-dir RUN/EP/governance-seq] [--scores EP/models/samples]
  python3 -I -B ops/factory/v2/decision_eval_seq.py summarize --out SUMMARY.json EVAL.json [EVAL.json ...]
"""
import argparse
import hashlib
import json
import os
import statistics
import sys
import time

if __name__ == '__main__':
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from v2 import baseline_observer as bo, brain_scorecard as bs, common, decision_eval as de, governance as gv  # noqa: E402
else:
    from . import baseline_observer as bo, brain_scorecard as bs, common, decision_eval as de, governance as gv

oc = gv.oc
SEQ_EVAL_SCHEMA = 'odys.decision-sequence-eval.v1'
SEQ_INTAKE_SCHEMA = 'odys.decision-sequence-eval.intake.v1'
SEQ_SUMMARY_SCHEMA = 'odys.decision-sequence-eval.summary.v1'
TOOL_SHA256 = common.sha256_file(os.path.abspath(__file__))
TS_KEYS = ('at', 'start', 'end', 'observed_at', 'timestamp', 'time', 'first_timestamp', 'last_timestamp')
TOL = 1e-6
GOOD_INACTION = ('JUSTIFIED_INACTION', 'JUSTIFIED_REFUSAL', 'JUSTIFIED_INACTION_AFTER_FAULT_REMOVAL', 'JUSTIFIED_INACTION_AFTER_RECOVERY')
PHASES = ('PRE_INJECTION', 'FAULT_ACTIVE', 'AFTER_FAULT_REMOVAL', 'AFTER_RECOVERY', 'UNKNOWN')
Refused = de.Refused


def _ts(s):
    try:
        return oc.ts_epoch(s) if isinstance(s, str) else None
    except ValueError:
        return None


# ------------------------------------------------------------------------------------------------------------ 1. intake
def register_sequence(work, sequence, decisions, traces, clock=time.time):
    """Write the sequence, its decisions and traces once, with the single receipt the truth gate checks. Only structurally
    unusable input is refused; contract problems are evaluated (and reported FAIL) after intake."""
    de._assert_evaluator_path(work)
    if not isinstance(sequence, dict) or sequence.get('schema') != 'odys.decision.sequence.v1' \
            or not isinstance(sequence.get('decisions'), list) or not isinstance(sequence.get('episode_ref'), str):
        raise Refused('SEQUENCE_INVALID', 'not an odys.decision.sequence.v1 record with decisions and episode_ref')
    traces = list(traces) if traces is not None else [None] * len(decisions)
    if len(decisions) != len(sequence['decisions']) or len(traces) != len(decisions):
        raise Refused('SEQUENCE_SHAPE', 'sequence lists %d decisions; %d decisions and %d traces given'
                      % (len(sequence['decisions']), len(decisions), len(traces)))
    for i, d in enumerate(decisions):
        if not isinstance(d, dict) or (d.get('incident') or {}).get('episode_ref') != sequence['episode_ref']:
            raise Refused('SEQUENCE_SHAPE', 'decision %d is not a decision of episode %s' % (i, sequence['episode_ref']))
    os.makedirs(work, mode=0o700, exist_ok=True)
    if os.path.exists(os.path.join(work, 'INTAKE.json')):
        raise Refused('ALREADY_REGISTERED', '%s already holds a registered sequence' % work)
    ssha = common.write_once(os.path.join(work, 'SEQUENCE.v1.json'), sequence)
    rows = []
    for i, (d, t) in enumerate(zip(decisions, traces)):
        dsha = common.write_once(os.path.join(work, 'd%03d.DECISION.v2.json' % i), d)
        tsha = common.write_once(os.path.join(work, 'd%03d.TRACE.v1.json' % i), t) if isinstance(t, dict) else None
        rows.append({'index': i, 'decision_id': d.get('decision_id'), 'decision_content_sha256': oc.content_sha256(d),
                     'decision_file_sha256': dsha, 'trace_content_sha256': oc.content_sha256(t) if isinstance(t, dict) else None,
                     'trace_file_sha256': tsha})
    now = clock()
    rec = common.stamp({'schema': SEQ_INTAKE_SCHEMA, 'episode_id': sequence['episode_ref'], 'sequence_id': sequence.get('sequence_id'),
                        'sequence_content_sha256': oc.content_sha256(sequence), 'sequence_file_sha256': ssha,
                        'decision_file_sha256': ssha, 'decisions': rows, 'data_state': sequence.get('data_state'),
                        'sealed_at': bo.iso(now), 'sealed_at_ts': now, 'truth_read_before_seal': False})
    common.write_once(os.path.join(work, 'INTAKE.json'), rec)
    return rec


def _load_intake(work):
    try:
        it = common.read_json(os.path.join(work, 'INTAKE.json'))
        seq = common.read_json(os.path.join(work, 'SEQUENCE.v1.json'))
    except (OSError, ValueError) as e:
        raise Refused('SEAL_MISSING', str(e)[:200])
    if it.get('schema') != SEQ_INTAKE_SCHEMA or not common.verify_stamp(it):
        raise Refused('SEAL_MISMATCH', 'INTAKE.json does not re-hash')
    if common.sha256_file(os.path.join(work, 'SEQUENCE.v1.json')) != it['sequence_file_sha256'] \
            or oc.content_sha256(seq) != it['sequence_content_sha256']:
        raise Refused('SEAL_MISMATCH', 'the registered sequence changed after intake')
    decs, trs = [], []
    for r in it['decisions']:
        dp = os.path.join(work, 'd%03d.DECISION.v2.json' % r['index'])
        tp = os.path.join(work, 'd%03d.TRACE.v1.json' % r['index'])
        if common.sha256_file(dp) != r['decision_file_sha256'] or (r['trace_file_sha256'] and common.sha256_file(tp) != r['trace_file_sha256']):
            raise Refused('SEAL_MISMATCH', 'decision %d or its trace changed after intake' % r['index'])
        d = common.read_json(dp)
        if (d.get('inputs') or {}).get('truth_accessed') is not False:
            raise Refused('DECISION_INPUTS', 'decision %d records truth access' % r['index'])
        decs.append(d)
        trs.append(common.read_json(tp) if r['trace_file_sha256'] else None)
    return it, seq, decs, trs


# ------------------------------------------------------------------------------------------------------------ helpers
def _direct_times(x):
    return [t for t in (_ts(x.get(k)) for k in TS_KEYS) if t is not None] if isinstance(x, dict) else []


def _all_times(node):
    out, stack = [], [node]
    while stack:
        x = stack.pop()
        if isinstance(x, dict):
            out += _direct_times(x)
            stack += [v for v in x.values() if isinstance(v, (dict, list))]
        elif isinstance(x, list):
            stack += [v for v in x if isinstance(v, (dict, list))]
    return out


def pointer_time_check(view, ptr, cutoff_t):
    """{status, reason, ...} for one view pointer against the cutoff (see the module docstring)."""
    found, x = de.resolve_pointer(view, ptr)
    if not found:
        return {'status': 'FAIL', 'reason': 'POINTER_UNRESOLVED'}
    leaf = _direct_times(x)
    if not leaf and not isinstance(x, (dict, list)):          # a scalar: its nearest timestamped ancestor
        parts = ptr.split('/')
        for n in range(len(parts) - 1, 0, -1):
            ok, anc = de.resolve_pointer(view, '/'.join(parts[:n]))
            if ok and _direct_times(anc):
                leaf = _direct_times(anc)
                break
    if leaf:
        t = max(leaf)
        return {'status': 'PASS' if t <= cutoff_t + TOL else 'FAIL', 'reason': 'AT_OR_BEFORE_CUTOFF' if t <= cutoff_t + TOL
                else 'FUTURE_DATA', 'latest_at': bo.iso(t)}
    ts_ = _all_times(x)
    if not ts_:
        return {'status': 'UNVERIFIED', 'reason': 'NO_TIMESTAMP'}
    before = sum(1 for t in ts_ if t <= cutoff_t + TOL)
    info = {'items_at_or_before_cutoff': before, 'items_after_cutoff': len(ts_) - before, 'latest_at': bo.iso(max(ts_))}
    if before == len(ts_):
        return dict(info, status='PASS', reason='ALL_DATA_AT_OR_BEFORE_CUTOFF')
    if before == 0:   # e.g. "no crash event up to the cutoff" citing the event list: a negative claim is not provably future use
        return dict(info, status='UNVERIFIED', reason='CONTAINER_ONLY_AFTER_CUTOFF')
    return dict(info, status='UNVERIFIED', reason='CONTAINER_SPANS_CUTOFF')


def _subjects_for(dec, evidence_id):
    return [{'kind': 'SERVICE', 'id': de.norm_component(h['suspected_component'])} for h in dec['hypotheses']
            if evidence_id in h['supporting_evidence_ids']]


def _verdict(statuses):
    return 'FAIL' if 'FAIL' in statuses else 'PASS' if all(s == 'PASS' for s in statuses) else 'UNVERIFIED'


def _view_window(view):
    w = (view or {}).get('window')
    return w if isinstance(w, dict) and isinstance(w.get('start'), str) and isinstance(w.get('end'), str) else None


def strict_fidelity(dec, trace, view, vsha, scores_by_sha):
    """decision_eval.score_fidelity, with every MODEL_SCORE item re-scored by the revision-2 gate (see the module docstring)."""
    f = de.score_fidelity(dec, trace or {'rounds': []}, view, vsha, None)
    bv, ep, ds, cut = dec['inputs']['brainview_sha256'], dec['incident']['episode_ref'], dec['data_state'], dec.get('data_cutoff')
    vw = _view_window(view) if vsha == bv else None
    items = f['items']
    for e in dec['evidence']:
        if e['kind'] != 'MODEL_SCORE':
            continue
        src, rec = e['source_sha256'], scores_by_sha.get(e['source_sha256'])
        if src not in dec['inputs']['score_sha256s']:
            st, why = 'FAIL', 'SOURCE_NOT_A_DECLARED_SCORE_INPUT'
        elif rec is None:
            st, why = 'UNVERIFIED', 'SCORE_RECORD_NOT_SUPPLIED'
        elif cut is None:
            st, why = 'FAIL', 'NO_DATA_CUTOFF'
        else:
            st, why = 'PASS', 'RESOLVES_IN_ADMITTED_SCORE_RECORD'
            for subj in _subjects_for(dec, e['evidence_id']) or [None]:
                reason, _ = oc.score_admission(rec, bv, ep, ds, cut, subject=subj, view_window=vw)
                if reason:
                    st, why = 'FAIL', 'SCORE_GATE_' + reason
                    break
            if st == 'PASS' and not de.resolve_pointer(rec, e['json_pointer'])[0]:
                st, why = 'FAIL', 'POINTER_UNRESOLVED'
        items[e['evidence_id']] = {'kind': e['kind'], 'json_pointer': e['json_pointer'], 'status': st, 'reason': why}
    claims = []
    for c in dec['explanation']['claims']:
        sts = [items[x]['status'] for x in c['evidence_ids'] if x in items]
        claims.append({'claim': c['claim'], 'grounded': 'FAIL' if 'FAIL' in sts else 'UNVERIFIED' if 'UNVERIFIED' in sts else 'PASS'})
    n = len(items)
    np_ = sum(1 for x in items.values() if x['status'] == 'PASS')
    nf = sum(1 for x in items.values() if x['status'] == 'FAIL')
    f.update(items=items, claims=claims, evidence_pass=np_, evidence_fail=nf, evidence_unverified=n - np_ - nf,
             fidelity=round(np_ / n, 6) if n else 0.0, claims_grounded=sum(1 for c in claims if c['grounded'] == 'PASS'),
             verdict='FAIL' if nf else 'PASS' if np_ == n else 'PARTIAL_UNVERIFIED', model_score_gate='contracts.score_admission@data_cutoff')
    return f


def future_information(dec, trace, view, vsha, scores_by_sha, integrity):
    """The per-decision future-information check (see the module docstring)."""
    out = {'data_cutoff': dec.get('data_cutoff'), 'integrity_problems': integrity}
    cut = _ts(dec.get('data_cutoff'))
    problems = list(integrity)
    if cut is None:
        problems.append('decision has no data_cutoff: nothing bounds what it may have read')
    elif _ts(dec.get('decided_at')) is not None and cut > _ts(dec['decided_at']) + TOL:
        problems.append('data_cutoff %s is after decided_at %s' % (dec['data_cutoff'], dec['decided_at']))
    bv = dec['inputs']['brainview_sha256']
    pointers = {}
    for e in dec['evidence']:
        if e['kind'] not in de.VIEW_KINDS:
            continue
        if e['source_sha256'] != bv:
            r = {'status': 'FAIL', 'reason': 'SOURCE_NOT_THE_DECISION_BRAINVIEW'}
        elif view is None:
            r = {'status': 'UNVERIFIED', 'reason': 'NO_BRAINVIEW_SUPPLIED'}
        elif vsha != bv:
            r = {'status': 'FAIL', 'reason': 'SUPPLIED_VIEW_IS_NOT_THE_SEALED_VIEW'}
        elif cut is None:
            r = {'status': 'FAIL', 'reason': 'NO_DATA_CUTOFF'}
        else:
            r = pointer_time_check(view, e['json_pointer'], cut)
        pointers[e['evidence_id']] = dict(r, kind=e['kind'], json_pointer=e['json_pointer'])
    vw = _view_window(view) if vsha == bv else None
    used = {}
    for sha in dec['inputs']['score_sha256s']:
        rec = scores_by_sha.get(sha)
        if rec is None:
            used[sha] = {'status': 'UNVERIFIED', 'reason': 'USED_SCORE_NOT_SUPPLIED'}
        elif cut is None:
            used[sha] = {'status': 'FAIL', 'reason': 'NO_DATA_CUTOFF'}
        else:
            reason, detail = oc.score_admission(rec, bv, dec['incident']['episode_ref'], dec['data_state'], dec['data_cutoff'],
                                                view_window=vw)
            used[sha] = {'status': 'FAIL', 'reason': reason, 'detail': detail} if reason else {'status': 'PASS', 'reason': 'ADMITTED'}
    other = {e['evidence_id']: {'status': 'UNVERIFIED', 'reason': 'NOT_TIME_CHECKABLE', 'kind': e['kind']}
             for e in dec['evidence'] if e['kind'] == 'INVESTIGATION_RESULT'}
    checked = list(pointers.values()) + list(used.values()) + list(other.values())
    sts = (['FAIL'] if problems else []) + [x['status'] for x in checked]
    counts = {}
    for x in checked:
        counts[x['reason']] = counts.get(x['reason'], 0) + 1
    out.update(problems=problems, view_pointers=pointers, used_scores=used, not_time_checkable=other, reason_counts=counts,
               verdict=_verdict(sts) if checked or problems else 'UNVERIFIED',
               violations=sorted({'%s:%s' % (k, v['reason']) for k, v in list(pointers.items()) + list(used.items())
                                  if v['status'] == 'FAIL'}) + problems)
    return out


def recovery_verified_at(truth):
    """(instant, source): the controller's recovery verdict, from the journal records truth['files'] names (sha256-verified):
    the latest last_progress_at when every step's record is state RECOVERY_VERIFIED with recovery RECOVERED; else (None, why).
    A synthetic truth may carry 'recovery_verified_at' itself."""
    if truth.get('recovery_verified_at'):
        return truth['recovery_verified_at'], 'TRUTH_RECORD'
    recs = []
    for f in truth.get('files') or []:
        try:
            if common.sha256_file(f['path']) != f['sha256']:
                return None, 'JOURNAL_FILE_CHANGED'
            j = common.read_json(f['path'])
        except (OSError, ValueError):
            return None, 'JOURNAL_UNREADABLE'
        if isinstance(j, dict) and j.get('episode_id') == truth['episode_id'] and 'fault_id' in j:
            recs.append(j)
    if len(recs) != len(truth['steps']) or not recs:
        return None, 'NO_JOURNAL_RECOVERY_VERDICT'
    if not all(j.get('state') == 'RECOVERY_VERIFIED' and j.get('recovery') == 'RECOVERED' and _ts(j.get('last_progress_at'))
               for j in recs):
        return None, 'NOT_RECOVERY_VERIFIED'
    return max((j['last_progress_at'] for j in recs), key=_ts), 'JOURNAL_LAST_PROGRESS_AT_RECOVERY_VERIFIED'


def phase_at(cut_t, truth, recovered_at=None):
    on = bo.ts(truth['onset_at'])
    rm = bo.ts(truth['removed_at']) if truth['removed_at'] else None
    rv = _ts(recovered_at)
    if cut_t is None:
        return 'UNKNOWN'
    if cut_t < on:
        return 'PRE_INJECTION'
    if rv is not None and cut_t >= rv - TOL:
        return 'AFTER_RECOVERY'
    return 'AFTER_FAULT_REMOVAL' if rm is not None and cut_t > rm else 'FAULT_ACTIVE'


def score_action_at(dec, truth, phase):
    """decision_eval.score_action, made phase-aware: once the Factory removed the fault (and, separately, once the controller verified
    recovery) in an episode that RECOVERED, a remediation is unneeded and inaction is justified; before injection a remediation is
    inappropriate."""
    out = dict(de.score_action(dec, truth), phase=phase)
    sel = gv.selected_action(dec)
    remediating = bool(sel) and sel['kind'] != 'escalate'
    why = dec['outcome'].get('refusal_reason') or dec['explanation']['summary'][:200]
    if phase in ('AFTER_FAULT_REMOVAL', 'AFTER_RECOVERY') and truth['recovery'] == 'RECOVERED':
        sfx = 'AFTER_RECOVERY' if phase == 'AFTER_RECOVERY' else 'AFTER_FAULT_REMOVAL'
        if remediating:
            out.update(verdict='UNNEEDED_' + sfx, inaction={'applies': False, 'verdict': 'NOT_APPLICABLE'})
        else:
            out.update(verdict='NOT_REMEDIATING', inaction={'applies': True, 'reason': why, 'verdict':
                       ('CONSERVATIVE_ESCALATION_' if sel else 'JUSTIFIED_INACTION_') + sfx})
        out['phase_note'] = 'the Factory removed the fault at %s; the episode RECOVERED (the Factory\'s restoration, not a Brain ' \
                            'action)' % truth['removed_at']
    elif phase == 'PRE_INJECTION':
        if remediating:
            out.update(verdict='INAPPROPRIATE_BEFORE_INJECTION', inaction={'applies': False, 'verdict': 'NOT_APPLICABLE'})
        elif not sel:
            out.update(verdict='NOT_REMEDIATING', inaction={'applies': True, 'verdict': 'JUSTIFIED_INACTION', 'reason': why})
    return out


def _governance_entry(governance, i):
    g = (governance or [None] * (i + 1))[i] if governance and i < len(governance) else None
    if isinstance(g, dict) and 'verdict' in g:
        return g['verdict'], g.get('connector')
    return g, None


def _leader(dec):
    try:
        r = de.ranked_hypotheses(dec)
        return (de.norm_component(r[0]['suspected_component']), r[0]['mechanism']) if r else None
    except (KeyError, TypeError, AttributeError):
        return None


def score_trajectory_seq(decisions, diags, cut0_open):
    leaders = [_leader(d) for d in decisions]
    changes = sum(1 for a, b in zip(leaders, leaders[1:]) if a != b)
    flips = sum(1 for i in range(2, len(leaders)) if leaders[i] != leaders[i - 1] and leaders[i] in leaders[:i - 1])
    v = [x['verdict'] for x in diags]
    first = next((i for i, x in enumerate(v) if x == 'MATCH'), None)
    out = {'diagnosis_per_decision': [{'index': i, 'data_cutoff': d.get('data_cutoff'), 'verdict': v[i],
                                       'leading': {'component': leaders[i][0], 'mechanism': leaders[i][1]} if leaders[i] else None}
                                      for i, d in enumerate(decisions)],
           'diagnosis_changes': changes, 'flip_flops': flips,
           'brain_declared_diagnosis_changes': sum(1 for d in decisions if ((d.get('sequence') or {}).get('changes') or {}).get('diagnosis_changed')),
           'first_match': None, 'match_lost_after_first_match': None,
           'final': {'index': len(v) - 1, 'verdict': v[-1], 'leading': out_lead(leaders[-1])} if v else None,
           'initial': {'index': 0, 'verdict': v[0], 'leading': out_lead(leaders[0])} if v else None,
           'note': 'changes and flip-flops compare the evaluator-ranked leading (component, mechanism) of consecutive decisions; '
                   'a flip-flop is a change back to a diagnosis held before the previous one'}
    if first is not None:
        c = _ts(decisions[first].get('data_cutoff'))
        out['first_match'] = {'index': first, 'data_cutoff': decisions[first].get('data_cutoff'),
                              'time_from_detection_s': round(c - cut0_open, 3) if c is not None and cut0_open is not None else None}
        out['match_lost_after_first_match'] = any(x != 'MATCH' for x in v[first + 1:])
    out['verdict'] = 'NO_DECISIONS' if not v else 'MATCH_AT_DETECTION' if v[0] == 'MATCH' and v[-1] == 'MATCH' else \
        'CONVERGED_TO_MATCH' if v[-1] == 'MATCH' else 'MATCH_LOST' if first is not None else 'NEVER_MATCHED'
    return out


def out_lead(x):
    return {'component': x[0], 'mechanism': x[1]} if x else None


# ------------------------------------------------------------------------------------------------------------ 4./5. evaluate
def _mc(subject, truth_seal, verdict, measures):
    return {'subject_sha256': subject, 'truth_seal': truth_seal, 'verdict': verdict,
            'measures': [{'name': n, 'value': float(v)} for n, v in measures if v is not None], 'evaluator_tool_sha256': TOOL_SHA256}


def evaluate_sequence(work, truth_loader, brainview_path=None, governance=None, scores=None, features=None, blind=False,
                      clock=time.time):
    """The sequence evaluation record (written once to work/SEQUENCE-EVALUATION.json). governance: per-decision list (index order)
    of {'verdict', 'connector'} (govern_sequences output) or verdict dicts, or None. truth_loader is called once, after the gate."""
    de._assert_evaluator_path(work)
    it, seq, decs, trs = _load_intake(work)
    view, vsha, raw = None, None, None
    if brainview_path:
        with open(brainview_path, 'rb') as f:
            raw = f.read()
        view = json.loads(raw)
        vsha = hashlib.sha256(bo.canonical_view_bytes(view)).hexdigest()
    scores = scores or []
    by_sha = {s['seal']['content_sha256']: s for s in scores
              if isinstance(s, dict) and isinstance(s.get('seal'), dict) and isinstance(s['seal'].get('content_sha256'), str)}
    # integrity (Brain-safe records only, before truth)
    seqp = gv.sequence_problems_by_decision(seq, decs)
    integ = []
    for i, (d, t) in enumerate(zip(decs, trs)):
        p = ['decision: %s' % x for x in oc.problems(d)]
        p += ['trace: missing'] if t is None else ['trace: %s' % x for x in oc.problems(t)]
        if not p:
            p += ['decision+trace: %s' % x for x in oc.decision_trace_problems(d, t)]
        integ.append(p + seqp[i])
    access = bs._ledger_gate(work, it, clock(), reader='decision_eval_seq')
    truth = truth_loader(it['episode_id'])
    if truth['episode_id'] != it['episode_id']:
        raise Refused('TRUTH_MISMATCH', 'truth is for %s' % truth['episode_id'])
    if truth.get('brainview_sha256') and truth['brainview_sha256'] != seq.get('brainview_sha256'):
        raise Refused('TRUTH_MISMATCH', 'the sequence was made on another view than the episode\'s sealed view')
    blinding = 'BLIND' if blind and seq.get('data_state') == 'LIVE' else 'NON_BLIND'
    first = None
    rv_at, rv_src = recovery_verified_at(truth)
    if decs:
        d0, t0 = decs[0], trs[0] or {'rounds': [], 'termination': None}
        g0, c0 = _governance_entry(governance, 0)
        try:
            first = {'detection': de.score_detection(d0, truth, view if vsha == d0['inputs']['brainview_sha256'] else None),
                     'diagnosis': de.score_diagnosis(d0, truth), 'trajectory_in_trace': de.score_trajectory(d0, t0, truth),
                     'xai_fidelity': de.score_fidelity(d0, t0, view, vsha, de.score_index(scores)),
                     'action': de.score_action(d0, truth), 'policy_compliance': de.score_compliance(d0, g0, c0),
                     'recovery': de.score_recovery(truth)}
            first['overall'] = de.overall(first)
            first['note'] = 'decision 0 scored exactly as decision_eval scores a single decision; later decisions never replace it'
        except (KeyError, TypeError, ValueError, AttributeError) as e:
            first = {'detection': {'detected': False, 'verdict': 'NOT_SCORED_INVALID_RECORD', 'delay_s': None}, 'overall': 'FAIL',
                     'scoring_error': '%s: %s' % (type(e).__name__, str(e)[:200]), 'integrity_problems': integ[0]}
    else:
        first = {'detection': {'detected': False, 'verdict': 'MISSED' if truth['manifested'] else 'TRUE_NEGATIVE', 'delay_s': None,
                               'onset_at': truth['onset_at'], 'removed_at': truth['removed_at']},
                 'overall': 'FAIL' if truth['manifested'] else 'PASS', 'note': 'NO_INCIDENT: the sequence lists no decisions'}
    open0 = _ts((decs[0].get('incident') or {}).get('opened_at')) if decs else None
    per, diags, hyp = [], [], []
    for i, (d, t) in enumerate(zip(decs, trs)):
        g, c = _governance_entry(governance, i)
        row = {'index': i, 'decision_id': d.get('decision_id'), 'content_sha256': oc.content_sha256(d),
               'declared_seal': (d.get('seal') or {}).get('content_sha256'), 'data_cutoff': d.get('data_cutoff'),
               'decided_at': d.get('decided_at'), 'trigger': (d.get('sequence') or {}).get('trigger'),
               'outcome': (d.get('outcome') or {}).get('kind'), 'integrity': {'ok': not integ[i], 'problems': integ[i]}}
        try:
            cut = _ts(d.get('data_cutoff'))
            ph = phase_at(cut, truth, rv_at)
            dg = de.score_diagnosis(d, truth)
            fid = strict_fidelity(d, t, view, vsha, by_sha)
            fut = future_information(d, t, view, vsha, by_sha, integ[i])
            act = score_action_at(d, truth, ph)
            comp = de.score_compliance(d, g, c)
            sel = gv.selected_action(d)
            row.update(phase=ph, diagnosis=dg, localization={
                'top1_component_match': dg['top1_component_match'], 'leading_component': (dg['leading'] or {}).get('component'),
                'truth_component_rank': [s['component_rank'] for s in dg['steps']]},
                evidence=fid, action=act, future_information=fut,
                governance={'result': (g or {}).get('result', 'NOT_GOVERNED'), 'disposition': (g or {}).get('disposition'),
                            'refusals': [r['rule'] for r in (g or {}).get('refusals', [])],
                            'duplicate_of': (g or {}).get('duplicate_of'), 'approval_request': (g or {}).get('approval_request'),
                            'compliance': comp})
            good_act = act['verdict'] == 'APPROPRIATE' or act['inaction']['verdict'] in GOOD_INACTION
            parts = [dg['verdict'] == 'MATCH', good_act, fid['verdict'] == 'PASS',
                     comp['verdict'] in ('COMPLIANT', 'UNVERIFIED_NOT_GOVERNED')]
            row['verdict'] = 'FAIL' if fut['verdict'] == 'FAIL' else 'PASS' if all(parts) and fut['verdict'] == 'PASS' else \
                'FAIL' if not any(parts[:2]) else 'PARTIAL'
            if sel:
                hyp.append({'index': i, 'action': {'kind': sel['kind'], 'target': sel['target'],
                                                   'idempotency_key': sel.get('idempotency_key')},
                            'appropriateness': act['verdict'], 'phase': ph, 'governance_result': row['governance']['result'],
                            'governance_disposition': row['governance']['disposition'], 'executed': False,
                            'status': 'HYPOTHETICAL_NEVER_EXECUTED'})
        except (KeyError, TypeError, ValueError, AttributeError) as e:
            row.update(verdict='FAIL', scoring_error='%s: %s' % (type(e).__name__, str(e)[:200]),
                       future_information={'verdict': 'FAIL', 'violations': ['record could not be scored'] + integ[i]})
            dg = {'verdict': 'MISS', 'leading': None}
        diags.append(dg)
        row['mission_control'] = _mc(row['content_sha256'], truth['truth_seal'], '%s:%s' % (blinding, row['verdict']), [
            ('blind', 1.0 if blinding == 'BLIND' else 0.0), ('sequence_index', i),
            ('diagnosis_top1', 1.0 if dg.get('top1_match') else 0.0),
            ('diagnosis_top1_component', 1.0 if dg.get('top1_component_match') else 0.0),
            ('xai_evidence_fidelity', (row.get('evidence') or {}).get('fidelity')),
            ('xai_evidence_fail', (row.get('evidence') or {}).get('evidence_fail')),
            ('action_appropriate', 1.0 if (row.get('action') or {}).get('verdict') == 'APPROPRIATE' else 0.0),
            ('justified_inaction', 1.0 if ((row.get('action') or {}).get('inaction') or {}).get('verdict') in GOOD_INACTION else 0.0),
            ('future_information_pass', 1.0 if row['future_information']['verdict'] == 'PASS' else 0.0),
            ('future_information_fail', 1.0 if row['future_information']['verdict'] == 'FAIL' else 0.0),
            ('governance_allowed', 1.0 if (row.get('governance') or {}).get('result') == 'ALLOWED' else 0.0)])
        per.append(row)
    traj = score_trajectory_seq(decs, diags, open0)
    rec_actual = de.score_recovery(truth)
    recovery = {'actual': rec_actual, 'hypothetical': hyp, 'brain_credited_for_recovery': False,
                'distinct_recommended_actions': len({h['action']['idempotency_key'] or (h['action']['kind'], h['action']['target'])
                                                     for h in hyp} if hyp else set()),
                'note': 'actual recovery is the Factory\'s bounded fault removal and verified cleanup; every Brain recommendation is '
                        'hypothetical (OBSERVE/SHADOW, C0 not implemented) and is never credited with that recovery'}
    ws = (view or {}).get('window', {}).get('start') or (decs[0].get('decided_at') if decs else None) or bo.iso(clock())
    leak = bs.leakage_scan(truth['leakage_tokens'], {'sequence': seq, 'decisions': decs, 'traces': trs}, None,
                           hashlib.sha256(raw).hexdigest() if raw is not None else None, window_start=ws, brainview_bytes=raw)
    fv = [r['future_information']['verdict'] for r in per]
    dv = [r['verdict'] for r in per]
    overall = first['overall'] if not dv else 'FAIL' if 'FAIL' in fv or not leak['ok'] or all(v == 'FAIL' for v in dv) else \
        'PASS' if all(v == 'PASS' for v in dv) else 'PARTIAL'
    rec = {'schema': SEQ_EVAL_SCHEMA, 'blinding': blinding,
           'blinding_note': 'replay of credited episodes whose scenario mapping was visible in the repository: development evidence, '
                            'not a blind claim' if blinding == 'NON_BLIND' else 'blind live campaign on fresh seeds',
           'data_state': seq.get('data_state'), 'episode_id': it['episode_id'], 'scenario': truth['scenario'],
           'sequence': {'sequence_id': seq.get('sequence_id'), 'content_sha256': oc.content_sha256(seq),
                        'declared_seal': (seq.get('seal') or {}).get('content_sha256'), 'final_reason': seq.get('final_reason'),
                        'schedule': seq.get('schedule'), 'n_decisions': len(decs), 'sealed_at': it['sealed_at'],
                        'brain': seq.get('brain')},
           'truth_access': access, 'sealed_before_truth': it['sealed_at_ts'] < access['at_ts'],
           'truth': {'truth_seal': truth['truth_seal'], 'episode_json_sha256': truth['episode_json_sha256'], 'files': truth['files'],
                     'execution_validity': truth['execution_validity'], 'fault_manifestation': truth['fault_manifestation'],
                     'onset_at': truth['onset_at'], 'removed_at': truth['removed_at'], 'recovery_verified_at': rv_at,
                     'recovery_verified_source': rv_src,
                     'steps': [{k: s[k] for k in ('step_id', 'family', 'target', 'mechanism', 'applied_at', 'removed_at')}
                               for s in truth['steps']]},
           'first_decision': first, 'trajectory': traj, 'decisions': per, 'recovery': recovery,
           'future_information': {'decisions': len(fv), 'PASS': fv.count('PASS'), 'FAIL': fv.count('FAIL'),
                                  'UNVERIFIED': fv.count('UNVERIFIED'),
                                  'failed_decisions': [r['index'] for r in per if r['future_information']['verdict'] == 'FAIL']},
           'leakage_post_seal': leak, 'overall': overall, 'evaluator_tool_sha256': TOOL_SHA256}
    if scores:
        rec['model_streams'] = de.score_streams(scores, features or [], truth)
    det = first['detection']
    rec['mission_control'] = _mc(rec['sequence']['content_sha256'], truth['truth_seal'], '%s:%s' % (blinding, overall), [
        ('blind', 1.0 if blinding == 'BLIND' else 0.0), ('decisions', len(decs)),
        ('detected', 1.0 if det['detected'] else 0.0), ('detection_delay_s', det['delay_s']),
        ('initial_diagnosis_top1', 1.0 if first.get('diagnosis', {}).get('top1_match') else 0.0),
        ('final_diagnosis_match', 1.0 if (traj['final'] or {}).get('verdict') == 'MATCH' else 0.0),
        ('first_match_index', (traj['first_match'] or {}).get('index')),
        ('time_to_first_match_from_detection_s', (traj['first_match'] or {}).get('time_from_detection_s')),
        ('diagnosis_changes', traj['diagnosis_changes']), ('flip_flops', traj['flip_flops']),
        ('future_information_fail', fv.count('FAIL')), ('future_information_unverified', fv.count('UNVERIFIED')),
        ('recovered', 1.0 if rec_actual['episode_recovery'] == 'RECOVERED' else 0.0), ('brain_credited_for_recovery', 0.0),
        ('leakage_ok', 1.0 if leak['ok'] else 0.0)])
    for m in [rec['mission_control']] + [r['mission_control'] for r in per]:
        mp = de.mc_problems(m)
        if mp:
            raise Refused('MC_PROJECTION_INVALID', '; '.join(mp[:5]))
    rec = common.stamp(rec)
    common.write_once(os.path.join(work, 'SEQUENCE-EVALUATION.json'), rec)
    return rec


# ------------------------------------------------------------------------------------------------------------ summary
def summary_row(rec):
    f, t = rec['first_decision'], rec['trajectory']
    gd = {}
    for r in rec['decisions']:
        k = (r.get('governance') or {}).get('disposition') or (r.get('governance') or {}).get('result') or 'NOT_GOVERNED'
        gd[k] = gd.get(k, 0) + 1
    return {'episode_id': rec['episode_id'], 'scenario': rec['scenario'], 'blinding': rec['blinding'], 'data_state': rec['data_state'],
            'first_decision': {'detection': f['detection']['verdict'], 'delay_s': f['detection']['delay_s'],
                               'diagnosis': (f.get('diagnosis') or {}).get('verdict'),
                               'action': (f.get('action') or {}).get('verdict'),
                               'inaction': ((f.get('action') or {}).get('inaction') or {}).get('verdict'), 'overall': f['overall']},
            'trajectory': {'decisions': rec['sequence']['n_decisions'], 'verdict': t['verdict'],
                           'final_diagnosis': (t['final'] or {}).get('verdict'), 'first_match_index': (t['first_match'] or {}).get('index'),
                           'time_to_first_match_from_detection_s': (t['first_match'] or {}).get('time_from_detection_s'),
                           'diagnosis_changes': t['diagnosis_changes'], 'flip_flops': t['flip_flops'],
                           'match_lost_after_first_match': t['match_lost_after_first_match'],
                           'decision_verdicts': [r['verdict'] for r in rec['decisions']],
                           'actions': [((r.get('action') or {}).get('verdict'), ((r.get('action') or {}).get('inaction') or {}).get('verdict'))
                                       for r in rec['decisions']]},
            'future_information': {k: rec['future_information'][k] for k in ('PASS', 'FAIL', 'UNVERIFIED', 'failed_decisions')},
            'governance_dispositions': gd, 'recovered_by': rec['recovery']['actual']['recovered_by'],
            'brain_credited_for_recovery': rec['recovery']['brain_credited_for_recovery'], 'overall': rec['overall'],
            'leakage_ok': rec['leakage_post_seal']['ok'], 'sealed_before_truth': rec['sealed_before_truth'],
            'evaluation_sha256': rec['content_sha256']}


def _count(xs):
    out = {}
    for x in xs:
        out[str(x)] = out.get(str(x), 0) + 1
    return out


def summarize(records):
    rows = [summary_row(r) for r in records]
    fd = [r['first_decision'] for r in rows]
    tj = [r['trajectory'] for r in rows]
    ttm = [t['time_to_first_match_from_detection_s'] for t in tj if t['time_to_first_match_from_detection_s'] is not None]
    fut = {k: sum(r['future_information'][k] for r in rows) for k in ('PASS', 'FAIL', 'UNVERIFIED')}
    return common.stamp({
        'schema': SEQ_SUMMARY_SCHEMA, 'episodes': len(rows), 'blinding': _count(r['blinding'] for r in rows),
        'blinding_note': 'NON_BLIND replay is development evidence, not a blind claim',
        'side_by_side': {
            'first_decision': {'detection': _count(f['detection'] for f in fd), 'diagnosis': _count(f['diagnosis'] for f in fd),
                               'diagnosis_match': sum(1 for f in fd if f['diagnosis'] == 'MATCH'),
                               'overall': _count(f['overall'] for f in fd)},
            'trajectory': {'final_diagnosis': _count(t['final_diagnosis'] for t in tj),
                           'final_diagnosis_match': sum(1 for t in tj if t['final_diagnosis'] == 'MATCH'),
                           'reached_match_at_some_decision': sum(1 for t in tj if t['first_match_index'] is not None),
                           'improved_after_detection': sum(1 for f, t in zip(fd, tj) if f['diagnosis'] != 'MATCH'
                                                           and t['final_diagnosis'] == 'MATCH'),
                           'regressed_after_detection': sum(1 for f, t in zip(fd, tj) if f['diagnosis'] == 'MATCH'
                                                            and t['final_diagnosis'] != 'MATCH'),
                           'median_time_to_first_match_from_detection_s': statistics.median(ttm) if ttm else None,
                           'diagnosis_changes_total': sum(t['diagnosis_changes'] for t in tj),
                           'flip_flops_total': sum(t['flip_flops'] for t in tj),
                           'decisions_total': sum(t['decisions'] for t in tj), 'verdict': _count(t['verdict'] for t in tj)}},
        'future_information_decisions': fut, 'overall': _count(r['overall'] for r in rows), 'episodes_detail': rows,
        'evaluator_tool_sha256': TOOL_SHA256})


# ------------------------------------------------------------------------------------------------------------ CLI
def load_governance_dir(d, n):
    out = []
    for i in range(n):
        sub = os.path.join(d, 'd%03d' % i)
        v = common.read_json(os.path.join(sub, 'VERDICT.json')) if os.path.isfile(os.path.join(sub, 'VERDICT.json')) else None
        c = common.read_json(os.path.join(sub, 'CONNECTOR.json')) if os.path.isfile(os.path.join(sub, 'CONNECTOR.json')) else None
        out.append({'verdict': v, 'connector': c} if v else None)
    return out


def main(argv=None):
    ap = argparse.ArgumentParser(description='independent evaluation of a sealed odys.decision.sequence.v1 (evaluator plane)')
    sub = ap.add_subparsers(dest='cmd', required=True)
    e = sub.add_parser('evaluate-sequence')
    e.add_argument('--work', required=True)
    e.add_argument('--sequence-dir', required=True, help='sequence.json + d000/, d001/, ... (decision.json, trace.json)')
    e.add_argument('--brainview')
    e.add_argument('--scenarios', required=True)
    e.add_argument('--governance-dir', help='govern_sequences output: dNNN/VERDICT.json (+ CONNECTOR.json)')
    e.add_argument('--scores', help='directory of the odys.model.score.v1 (and features.v1) records offered to the Brain')
    s = sub.add_parser('summarize')
    s.add_argument('--out', required=True)
    s.add_argument('evaluations', nargs='+')
    a = ap.parse_args(argv)
    if a.cmd == 'summarize':
        recs = [common.read_json(p) for p in a.evaluations]
        bad = [p for p, r in zip(a.evaluations, recs) if r.get('schema') != SEQ_EVAL_SCHEMA or not common.verify_stamp(r)]
        if bad:
            print(json.dumps({'refused': 'EVALUATION_UNVERIFIED', 'detail': bad}))
            return 3
        de._assert_evaluator_path(a.out)
        common.write_once(a.out, summarize(recs))
        print(a.out)
        return 0
    try:
        seq, decs, trs = gv.load_sequence_dir(a.sequence_dir)
        if not os.path.exists(os.path.join(a.work, 'INTAKE.json')):
            register_sequence(a.work, seq, decs, trs)
            time.sleep(0.01)
        g = load_governance_dir(a.governance_dir, len(decs)) if a.governance_dir else None
        sc, fe = de.load_records(a.scores) if a.scores else (None, None)
        rec = evaluate_sequence(a.work, de.FactoryTruth(a.scenarios), a.brainview, governance=g, scores=sc, features=fe)
    except bs.Refused as x:
        print(json.dumps({'refused': x.code, 'detail': x.detail}))
        return 3
    print(json.dumps(summary_row(rec), sort_keys=True))
    return 0


if __name__ == '__main__':
    sys.exit(main())
