"""Bounded re-investigation lifecycle (contract revision 2): causal detection, then scheduled reassessments.

  detection   EVERY_OBSERVED_SAMPLE_INSTANT: detection is evaluated at every metric sample instant of the view, in
              order, each time on View.prefix(cutoff) (only data observed at or before the cutoff exists). The first
              instant that opens an incident gives decision 0 (trigger DETECTION, data_cutoff = that instant).
  reassess    cutoff k (k = 1..MAX_REASSESSMENTS) is the first metric sample instant at or after detection + k x
              REASSESS_EVERY_S, never beyond the view's last sample and never more than HORIZON_S after detection; an
              instant already used is not used twice. Each reassessment is a fresh bounded investigation on the prefix
              at its cutoff, sealed as a new decision naming the seal of the previous one. Sealed decisions are never
              rewritten.
  stop        SYMPTOMS_RESOLVED (outcome NO_ACTION_NEEDED) when, at two consecutive reassessment cutoffs, none of the
              signals the detector monitors is outside its baseline band (RESOLUTION_RULE); otherwise the first of
              REASSESSMENT_BUDGET_EXHAUSTED, HORIZON_REACHED, END_OF_OBSERVATION that ends the schedule (PRECEDENCE).
              No incident at any cutoff: incident_id null, final_reason NO_INCIDENT, no decisions.

SCHEDULE is fixed by the integration owner before any run; its canonical hash is schedule.policy_sha256. Do not change
it after seeing results.
"""
import math

from . import NAME, VERSION
from .common import contracts, sha256_obj
from .view import BUCKET_S, CRASH_REASONS, crash_events, detect

# ---- fixed by the integration owner before any run (2026-11-14, contract revision 2). Never tuned on results.
DETECTION = 'EVERY_OBSERVED_SAMPLE_INSTANT'
REASSESS_EVERY_S = 30
MAX_REASSESSMENTS = 12
HORIZON_S = 360
EXPIRES_AFTER_S = 150         # expires_at = decided_at + 150 s for RECOMMEND, null otherwise (owner 2026-12-07: outlives
#                                 the 90 s effect-observed wait, so a recommendation made at detection can still be governed)
RESOLUTION_RULE = ('SYMPTOMS_RESOLVED when, at two consecutive reassessment cutoffs, none of the signals the detector '
                   'monitors is outside its baseline band')
# How the rule is applied (fixed here, before any run, and hashed with the constants).
# Revision A8 (2026-11-14, live-validation cycle 1): the observation-time rule below replaces "the cutoff bucket",
# chosen on principle before any run on real views: a 15 s bucket that can still receive samples is not evaluated.
OBSERVATION_TIME_RULE = (
    'every "is the signal outside its band at the cutoff" test of the stop rule evaluates only the latest COMPLETE '
    '15 s bucket: bucket b (view.bucket: the samples with round((at - window.start) / 15 s) = b) covers '
    '[window.start + 15 s x (b - 0.5), window.start + 15 s x (b + 0.5)) and is complete at cutoff c iff '
    'window.start + 15 s x (b + 0.5) <= c; the latest complete bucket at c is b = floor((c - window.start) / 15 s - '
    '0.5); samples in a later, incomplete bucket are observed but not evaluated by the test')
RESOLUTION_APPLICATION = (
    'signals = every derived metric signal with a baseline (view.Signal with mu set) at the cutoff, plus the '
    'detector crash/kill event trigger (view.CRASH_REASONS on world workloads, rollout-related events excluded); '
    'outside its band = the signal point in the latest complete bucket at the cutoff (OBSERVATION_TIME_RULE) is '
    'anomalous for the detector (Signal.assess: outside the detector band, or a moderate latency exceedance within a '
    'sustained run that confirms); a signal with no point in that bucket is not outside; the event '
    'trigger is outside when such an event is observed within that bucket\'s interval; the detection cutoff never '
    'counts as a reassessment cutoff')
# Candidate B1/B2 (odys_brain.candidate, default OFF; RETROSPECTIVE: written after seeing two live SHADOW episodes).
# Hashed into SCHEDULE only when the candidate is enabled (apply_candidate); OFF, SCHEDULE is exactly the frozen one.
CANDIDATE_ID = 'B1B2-r1'
ABSENCE_COVERAGE_RULE = (
    'B1: coverage of a stream at cutoff c over [lo, c] is read ONLY from an explicit completeness.<stream>.covered '
    'interval: covered iff covered.start <= lo and covered.end >= c (lo = window.start; for the Kubernetes rollout '
    'lookback lo = min(window.start, onset - 180 s)); a status without an interval is not coverage at any cutoff (a '
    'non-causal whole-window summary); no record = not covered. On a stream not covered at the cutoff a K8S_STATUS, '
    'LOG_SEARCH or TRACE_LOOKUP query applies none of its ABSENCE-based factors (inferred from items missing on that '
    'stream), in either direction, and withdraws evidence cited only by them; PRESENCE-based factors (citing observed '
    'items) apply in both directions. A rollback is never rejected or selected on an unobserved rollout: a leading '
    'BAD_DEPLOY escalates instead. The uncertainty claim names the uncovered streams.')
REMEDIATION_HOLD_RULE = (
    'B2: at a non-final reassessment (never at detection, never at the final decision) that would recommend a '
    'non-escalate remediation, every confirmed signal of the leader that the remediation addresses (ERROR_RATE http 5xx '
    'ratio, LATENCY http latency, BAD_DEPLOY both, QUEUE_CONSUMER_SLOWDOWN consume duration of its slot) is evaluated over '
    'its freshest FULLY OBSERVED 15 s window (a, b]: b = the latest sample of its primary series at or before the cutoff '
    'and less than 15 s before it, a = b - 15 s, every contributing series sampled at a and at b, the service\'s scrape '
    'freshness FRESH at a and b when the view records freshness, the point minimum volume met; if every such value is '
    'inside the unchanged detector band the remediation is held (outcome NO_ACTION_NEEDED, reason stated); no window, '
    'too little volume, a STALE/UNKNOWN instant or any value outside the band: no hold')
PRECEDENCE = ('SYMPTOMS_RESOLVED', 'REASSESSMENT_BUDGET_EXHAUSTED', 'HORIZON_REACHED', 'END_OF_OBSERVATION')
INSTANT_TOLERANCE_S = 1e-6    # float tolerance for "at or after" (timestamps are millisecond strings)

SCHEDULE = {'detection': DETECTION, 'reassess_every_s': REASSESS_EVERY_S, 'max_reassessments': MAX_REASSESSMENTS,
            'horizon_s': HORIZON_S, 'expires_after_s': EXPIRES_AFTER_S, 'resolution_rule': RESOLUTION_RULE,
            'resolution_application': RESOLUTION_APPLICATION, 'observation_time_rule': OBSERVATION_TIME_RULE,
            'final_reason_precedence': list(PRECEDENCE)}
POLICY_SHA256 = sha256_obj(SCHEDULE)


def apply_candidate():
    """odys_brain.candidate.enable(): hash the B1/B2 rule texts into the schedule (a new policy_sha256)."""
    global SCHEDULE, POLICY_SHA256
    SCHEDULE = dict(SCHEDULE, candidate=CANDIDATE_ID, absence_coverage_rule=ABSENCE_COVERAGE_RULE,
                    remediation_hold_rule=REMEDIATION_HOLD_RULE)
    POLICY_SHA256 = sha256_obj(SCHEDULE)


def schedule_record():
    """The odys.decision.sequence.v1 schedule block."""
    return {'detection': DETECTION, 'reassess_every_s': REASSESS_EVERY_S, 'max_reassessments': MAX_REASSESSMENTS,
            'horizon_s': HORIZON_S, 'resolution_rule': RESOLUTION_RULE, 'policy_sha256': POLICY_SHA256}


def first_detection(view, instants):
    """(index into instants, prefix view, detection) of the first sample instant whose prefix opens an incident,
    else (None, None, None). Every evaluation runs on the prefix: later data does not exist for it."""
    for i, (t, _) in enumerate(instants):
        pv = view.prefix(t)
        det = detect(pv, t)
        if det['detected']:
            return i, pv, det
        del pv, det
    return None, None, None


def reassessment_plan(instants, i0):
    """([(k, index into instants)], stop) for detection at instants[i0]. stop is why the schedule ends if no rule
    fires first: REASSESSMENT_BUDGET_EXHAUSTED, HORIZON_REACHED or END_OF_OBSERVATION."""
    t0 = instants[i0][0]
    plan, used = [], {i0}
    for k in range(1, MAX_REASSESSMENTS + 1):
        target = t0 + k * REASSESS_EVERY_S
        j = next((j for j in range(i0 + 1, len(instants)) if instants[j][0] >= target - INSTANT_TOLERANCE_S), None)
        if j is None:
            return plan, 'END_OF_OBSERVATION'
        if contracts.ts_epoch(instants[j][1]) - contracts.ts_epoch(instants[i0][1]) > HORIZON_S + INSTANT_TOLERANCE_S:
            return plan, 'HORIZON_REACHED'
        if j in used:
            continue
        used.add(j)
        plan.append((k, j))
    return plan, 'REASSESSMENT_BUDGET_EXHAUSTED'


def latest_complete_bucket(view, t):
    """OBSERVATION_TIME_RULE: the latest bucket whose interval ends at or before cutoff t."""
    return math.floor((t - view.t0) / BUCKET_S - 0.5 + 1e-9)


def outside_band(view, t):
    """{'resolved', 'monitored', 'outside': [descriptions], 'pointers', 'bucket'} at cutoff t (view must be the prefix
    at t), evaluated on the latest complete bucket (OBSERVATION_TIME_RULE)."""
    sig = view.signals(t)
    b = latest_complete_bucket(view, t)
    lo, hi = view.t0 + BUCKET_S * (b - 0.5), view.t0 + BUCKET_S * (b + 0.5)
    monitored = [s for s in sig.values() if s.mu is not None]
    out = [s for s in monitored if b in s.anomalous]     # Signal.assess: the detector band (not stale, point present)
    events = [x for x in crash_events(view, t, lo - 1e-9, CRASH_REASONS) if x[1] < hi]
    desc = sorted(s.describe() for s in out) + ['%s event for %s at %s' % (e['reason'], w, e['at'])
                                                for _, _, e, w in events]
    return {'resolved': not out and not events, 'monitored': len(monitored), 'outside': desc, 'bucket': b,
            'outside_pointers': sorted({view.sample_ptr(s.primary, t) for s in out}) +
                                ['/kubernetes/events/%d' % i for i, _, _, _ in events]}


def incident_id(view_sha, episode_ref, detection_cutoff, mode, data_state):
    """Stable for the whole sequence: derived from the view, the episode, the detection cutoff and the policy."""
    return 'inc-' + sha256_obj({'brainview_sha256': view_sha, 'episode_ref': episode_ref, 'detection_cutoff':
                                detection_cutoff, 'brain': [NAME, VERSION], 'mode': mode, 'data_state': data_state,
                                'policy_sha256': POLICY_SHA256})[:24]


# ---- live sequences (the live remediation loop, apps/odys-cli/live_loop.py). The Arena live lane writes one sealed view
# [t0, now] per cadence, each with its own sha256: an incident derived from a view (incident_id above) would change with every
# view, and with it every action identity (idempotency_key = action_key(incident_id, kind, target)), the approval's decision
# hash and governance's dedup. A live incident is keyed on the episode instead: ONE incident per episode, opened by the
# first live cutoff at which the detector confirms it, kept by every later view of that episode. Detection runs causally on
# every metric sample instant not evaluated by an earlier view (and the view's end), each on View.prefix; each later view
# gives one reassessment at its own end (its cutoff), naming the seal of the previous decision. A live sequence is never
# final while the lane runs (the lane's last view is not known in advance), so a recommendation keeps being reassessed;
# SYMPTOMS_RESOLVED (RESOLUTION_RULE at two consecutive live cutoffs) makes that reassessment NO_ACTION_NEEDED. Every decision
# keeps decide's own expires_at (decided_at + EXPIRES_AFTER_S): a fresh view re-decides, nothing is extended.
LIVE_IDENTITY = 'ONE_INCIDENT_PER_EPISODE'
LIVE_STATE_SCHEMA = 'odys-brain.live-sequence-state.v1'


def live_incident_id(episode_ref, mode, data_state):
    """The one incident of a live episode: derived from the episode and the policy, never from a view."""
    return 'inc-' + sha256_obj({'live_episode_ref': episode_ref, 'identity': LIVE_IDENTITY, 'brain': [NAME, VERSION],
                                'mode': mode, 'data_state': data_state, 'policy_sha256': POLICY_SHA256})[:24]


def new_live_state(episode_ref, mode, data_state):
    """The state of a live sequence before its first view (JSON: it is handed from one Brain step to the next)."""
    return {'schema': LIVE_STATE_SCHEMA, 'episode_ref': episode_ref, 'mode': mode, 'data_state': data_state,
            'policy_sha256': POLICY_SHA256, 'incident_id': None, 'opened_at': None, 'detection_cutoff': None,
            'anchor': None, 'index': -1, 'previous_decision_sha256': None, 'previous_cutoff': None,
            'evaluated_until': None, 'resolved_prev': False}


def _anchor_record(view, det):
    """What opened the incident, by identity (a series' name and labels; positions differ between live views)."""
    if det['confirmed']:
        _, name, labels, _ = view.series[det['confirmed'][0].primary]
        return {'kind': 'series', 'name': name, 'labels': labels}
    return {'kind': 'event'}


def _anchor_in(view, rec):
    """decide's anchor (('series', index) or ('event', None)) of the anchor record in this view."""
    if rec and rec.get('kind') == 'series':
        i = next((i for i, n, lb, _ in view.series if n == rec['name'] and lb == rec['labels']), None)
        if i is not None:
            return ('series', i)
    return ('event', None)


def live_step(view, prov, state, previous, decide_fn, scores=(), source_git_sha='0' * 40, clock=None, authority=None):
    """(decision, trace, sidecar, new state) of one live view, or None when the view does not advance the sequence (its end
    is not after the previous decision's cutoff). decide_fn: odys_brain.decide.decide. previous: the sealed decision the
    state names (None before the incident's first decision); anything else is Refused."""
    from .common import Refused, iso
    st = dict(state)
    if st.get('schema') != LIVE_STATE_SCHEMA or st.get('policy_sha256') != POLICY_SHA256:
        raise Refused('the live sequence state is not %s under this schedule policy' % LIVE_STATE_SCHEMA)
    want = st['previous_decision_sha256']
    got = (previous or {}).get('seal', {}).get('content_sha256') if previous is not None else None
    if want != got or (previous is not None and (contracts.problems(previous)
                                                 or previous['incident']['incident_id'] != st['incident_id'])):
        raise Refused('the previous decision is not the sealed decision the live sequence state names')
    kw = dict(scores=scores, mode=st['mode'], data_state=st['data_state'], episode_ref=st['episode_ref'],
              source_git_sha=source_git_sha, authority=authority)
    if clock is not None:
        kw['clock'] = clock
    t_end = view.t_end
    if st['incident_id'] is None:
        lo = st['evaluated_until']
        instants = [x for x in view.sample_instants() if lo is None or x[0] > lo + INSTANT_TOLERANCE_S]
        if not instants or abs(instants[-1][0] - t_end) > INSTANT_TOLERANCE_S:
            instants.append((t_end, iso(t_end)))     # the view's own end is a live cutoff too
        i0, pv, det = first_detection(view, instants)
        if i0 is None:
            st['evaluated_until'] = max(t_end, lo or t_end)
            d, tr, side = decide_fn(view, prov, at=None, **kw)
            return d, tr, side, st
        t0, at0 = instants[i0]
        st.update(incident_id=live_incident_id(st['episode_ref'], st['mode'], st['data_state']), opened_at=det['opened_at'],
                  detection_cutoff=at0, anchor=_anchor_record(view, det), index=0, evaluated_until=t0, resolved_prev=False)
        cut, at, resolution = pv, at0, None
    else:
        if st['previous_cutoff'] is not None and t_end <= st['previous_cutoff'] + INSTANT_TOLERANCE_S:
            return None
        st['index'] += 1
        ob = outside_band(view, t_end)
        at = iso(t_end)
        resolution = {'cutoffs': [iso(st['previous_cutoff']), at], 'monitored': ob['monitored']} \
            if ob['resolved'] and st['resolved_prev'] else None
        st['resolved_prev'] = ob['resolved']
        cut = view
    prev_sel = next((a for a in previous['candidate_actions'] if a['status'] == 'SELECTED'), None) if previous else None
    d, tr, side = decide_fn(cut, prov, at=at, seq={
        'incident_id': st['incident_id'], 'opened_at': st['opened_at'], 'index': st['index'], 'previous': previous,
        'previous_selected': prev_sel, 'final': False, 'final_reason': None, 'resolution': resolution,
        'anchor': _anchor_in(view, st['anchor'])}, **kw)
    side['live_sequence'] = {'index': st['index'], 'incident_id': st['incident_id'], 'resolution': resolution,
                             'detection_cutoff': st['detection_cutoff']}
    st.update(previous_decision_sha256=d['seal']['content_sha256'], previous_cutoff=contracts.ts_epoch(d['data_cutoff']))
    return d, tr, side, st


def sequence_id(view_sha, episode_ref, mode, data_state):
    return 'seq-' + sha256_obj({'brainview_sha256': view_sha, 'episode_ref': episode_ref, 'brain': [NAME, VERSION],
                                'mode': mode, 'data_state': data_state, 'policy_sha256': POLICY_SHA256})[:24]


def entry(d, t):
    q = d['sequence']
    return {'index': q['index'], 'decision_id': d['decision_id'], 'decision_sha256': d['seal']['content_sha256'],
            'trace_sha256': t['seal']['content_sha256'], 'data_cutoff': d['data_cutoff'], 'trigger': q['trigger'],
            'outcome': d['outcome']['kind'], 'leading_hypothesis_id': q['changes']['leading_after'],
            'selected_action_key': q['changes']['action_after']}


def sequence_record(view_sha, episode_ref, mode, data_state, source_git_sha, inc, entries, final_reason):
    return contracts.seal({
        'schema': 'odys.decision.sequence.v1', 'sequence_id': sequence_id(view_sha, episode_ref, mode, data_state),
        'data_state': data_state, 'mode': mode, 'episode_ref': episode_ref, 'brainview_sha256': view_sha,
        'incident_id': inc, 'schedule': schedule_record(), 'decisions': entries, 'final_reason': final_reason,
        'brain': {'name': NAME, 'version': VERSION, 'source_git_sha': source_git_sha}})


def changes(prev, decision, prev_selected, ev_of):
    """The sequence.changes block of `decision` (unsealed, rev-2 fields set) relative to the sealed `prev` (or None).

    ev_of: {'leader_support': [...], 'outcome': [...], 'trigger': [...]} evidence ids of this decision to cite."""
    lead = [h for h in decision['hypotheses'] if h['status'] == 'LEADING']
    lead_after = lead[0]['hypothesis_id'] if lead else None
    sel = next((a for a in decision['candidate_actions'] if a['status'] == 'SELECTED'), None)
    act_after = sel['idempotency_key'] if sel else None
    out_after = decision['outcome']['kind']
    if prev is None:
        return {'leading_before': None, 'leading_after': lead_after, 'diagnosis_changed': False, 'outcome_before': None,
                'outcome_after': out_after, 'action_before': None, 'action_after': act_after, 'reasons': []}
    pc = prev['sequence']['changes']
    lb, ob, ab = pc['leading_after'], pc['outcome_after'], pc['action_after']
    hyp = {h['hypothesis_id']: h for h in decision['hypotheses']}
    cite = ev_of['leader_support'] or ev_of['trigger']
    reasons = []
    if lb != lead_after:
        if lead_after is None:
            txt = 'no hypothesis leads with direct supporting evidence at this cutoff (previously %s)' % lb
            if lb in hyp:
                txt += '; %s is now %s at posterior %.3f' % (lb, hyp[lb]['status'], hyp[lb]['posterior'])
            ids = (hyp[lb]['contradicting_evidence_ids'] if lb in hyp else []) or ev_of['trigger']
        else:
            h = hyp[lead_after]
            txt = 'leading hypothesis changed from %s to %s: %s now leads at posterior %.3f with %d supporting items' % (
                lb, lead_after, lead_after, h['posterior'], len(h['supporting_evidence_ids']))
            if lb in hyp:
                txt += '; %s is %s at %.3f' % (lb, hyp[lb]['status'], hyp[lb]['posterior'])
            elif lb is not None:
                txt += '; %s is no longer generated from the signals at this cutoff' % lb
            ids = cite
        reasons.append({'text': txt, 'evidence_ids': sorted(set(ids))[:8]})
    if ob != out_after:
        why = decision['outcome']['refusal_reason'] or ev_of.get('outcome_note') or \
            'evidence grade %s with policy %s' % (decision['confidence']['evidence_grade'], decision['policy']['result'])
        reasons.append({'text': 'outcome changed from %s to %s: %s' % (ob, out_after, why),
                        'evidence_ids': sorted(set(ev_of['outcome'] or cite))[:8]})
    if ab != act_after:
        def desc(a):
            return 'none' if a is None else '%s %s' % (a['kind'], a['target'])
        txt = 'selected action changed from %s to %s' % (desc(prev_selected), desc(sel))
        if sel is not None:
            txt += ' (addresses %s)' % ', '.join(sel['addresses_hypothesis_ids'])
        reasons.append({'text': txt, 'evidence_ids': sorted(set(ev_of['outcome'] or cite))[:8]})
    return {'leading_before': lb, 'leading_after': lead_after, 'diagnosis_changed': lb != lead_after,
            'outcome_before': ob, 'outcome_after': out_after, 'action_before': ab, 'action_after': act_after,
            'reasons': reasons}
