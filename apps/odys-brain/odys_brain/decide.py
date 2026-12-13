"""Decision assembly: candidate actions, the local policy pre-check, XAI, and the sealed trace + decision records.

The Brain never executes: a RECOMMEND is a recommendation in OBSERVE/SHADOW mode for the evaluator's governance. The local
pre-check is a Brain-side screen only (POLICY below); the connector policy and governance remain authoritative.
Every timestamp is derived from the view and the cutoff (deterministic); wall time goes only to the non-sealed sidecar.
"""
import re
import time

from . import NAME, VERSION, authority as authority_mod, candidate, explain
from .common import Refused, contracts, iso, r6, sha256_obj
from .hypotheses import call_edges, generate
from .investigate import DEFAULT_BUDGET, Evidence, investigate
from .queries import LOCK_SIGNATURE, anomaly_context
from .sequence import EXPIRES_AFTER_S, changes as sequence_changes
from .view import BASELINE_S, BUCKET_S, CONFIRM, detect

MODES = ('OBSERVE', 'SHADOW')
DATA_STATES = ('LIVE', 'REPLAY', 'SYNTHETIC')
POLICY = {'policy_id': 'odys-brain.local-precheck.v3',
          'checks': ['mode is OBSERVE or SHADOW', 'action kind is in the connector vocabulary',
                     'a non-escalate action targets one world application workload (deployment/svc-NNN), or '
                     'terminate_db_connections targets the world\'s one PostgreSQL (dependency/postgres)',
                     'blast radius <= 1 service and <= 5 pods',
                     'a non-escalate action is reversible, except terminate_db_connections, which is HIGH: it runs only '
                     'with a human approval bound to its decision hash',
                     'evidence grade is STRONG or MODERATE for a non-escalate action (rule evidence); at least WEAK for '
                     'escalate (a WEAK action on model authority needs ACT_LOW streams, which v1 caps at ADVISE)',
                     'symptoms are still active at the cutoff',
                     'a non-escalate action needs the telemetry-health gate not FAILED; the model-health gate is advisory '
                     'for an action on rule evidence and blocks only an action on model authority'],
          'max_services': 1, 'max_pods': 5}
POLICY_SHA = sha256_obj(POLICY)
ACTIONS = tuple(contracts.CONNECTOR_ACTIONS)
APP_TARGET = re.compile(r'^deployment/svc-\d+$')
DB_TARGET = 'dependency/postgres'   # the world's one PostgreSQL (the connector binds it through the world record)


# ---------------------------------------------------------------------------------------------- actions
def _pods(view, t, w):
    pods = [p for _, _, p in view.pods_until(t) if p.get('workload') == w]
    if pods:
        return len(pods), False
    deps = [d for _, _, d in view.deployments_until(t) if d.get('workload') == w]
    if deps and deps[-1].get('desired_replicas') is not None:
        return int(deps[-1]['desired_replicas']), False
    return 1, True


def _revision(view, t, w):
    revs = [d.get('revision') for _, _, d in view.deployments_until(t) if d.get('workload') == w and d.get('revision')]
    return max(revs) if revs else None


def candidate_actions(view, t, leader, why=()):
    """[(action dict, intended status, reason)] for the leading hypothesis (status before policy/outcome rules). `why`: the
    leader's investigation effects [(factor, reason, evidence ids)]; a DB_LOCK_CONTENTION leader whose effects carry the
    lock-contention signature (queries.LOCK_SIGNATURE) gets terminate_db_connections, else it is escalated."""
    c, m = leader['component'], leader['mechanism']
    owner = c[1] if c[0] in ('service', 'datastore', 'queue', 'workload') else None
    w = owner or 'unlocalized'
    target = ('deployment/%s' % w) if w.startswith('svc-') else ('workload/%s' % w)
    pods, assumed = _pods(view, t, w) if owner else (0, True)
    hid_ = [leader['hypothesis_id']]

    def act(kind, params, reversible=True, services=1, npods=None):
        p = dict(params)    # exactly the connector PARAMS of this action kind (no extra keys)
        return {'action_id': 'a-%s-%s' % (kind.replace('_', '-'), w), 'kind': kind, 'target': target, 'params': p,
                'addresses_hypothesis_ids': hid_, 'reversible': reversible,
                'blast_radius': {'services': 0 if kind == 'escalate' else services,
                                 'pods': 0 if kind == 'escalate' else (pods if npods is None else npods)}}

    def esc(summary, severity='ticket'):
        return act('escalate', {'severity': severity, 'summary': summary[:500]})
    comp = leader['suspected_component']
    out = []
    k8s_unobserved = candidate.ON and not view.stream_covered('kubernetes', t)   # candidate B1: no rollout is observable
    if k8s_unobserved:
        def norollout(_why):
            return 'Kubernetes events are not covered by the view at the cutoff: no rollout of %s is observable, so a ' \
                   'rollback has nothing to target (absence UNOBSERVED, not evidence of no rollout)' % w
    else:
        def norollout(why):
            return why
    if m == 'BAD_DEPLOY' and k8s_unobserved:
        out = [(esc('suspected bad rollout of %s; the rollout itself is not observable (Kubernetes events not covered '
                    'by the view at the cutoff)' % w), 'SELECT', 'a rollback cannot be targeted on an unobserved rollout: '
                'hand over to a human'),
               (act('rollback', {}), 'REJECT', norollout('')),
               (act('restart', {}), 'REJECT', 'a restart keeps the suspect revision')]
    elif m == 'BAD_DEPLOY':
        rev = _revision(view, t, w)
        out = [(act('rollback', {'to_revision': rev - 1} if rev and rev > 1 else {}), 'SELECT',
                'undo the rollout that preceded the regression'),
               (act('restart', {}), 'REJECT', 'a restart keeps the suspect revision'),
               (esc('suspected bad rollout of %s' % w), 'CANDIDATE', 'fallback if the rollback is not approved')]
    elif m == 'POD_CRASH':
        out = [(esc('pods of %s crash or are killed; investigate the cause' % w, 'page'), 'SELECT',
                'the workload controller already replaces crashed pods; the cause needs a human'),
               (act('restart', {}), 'REJECT', 'the controller already restarts crashed pods; a manual restart adds '
                'disruption without addressing the cause'),
               (act('rollback', {}), 'REJECT', norollout('no rollout of %s supports a rollback' % w))]
    elif m == 'ERROR_RATE':
        out = [(act('restart', {}), 'SELECT', 'errors originate in %s itself; a restart is the least disruptive '
                'reversible step' % w),
               (act('rollback', {}), 'REJECT', norollout('no rollout of %s observed: nothing to roll back' % w)),
               (act('load_shed', {'level_pct': 20}), 'REJECT', 'no saturation evidence: shedding drops good traffic'),
               (esc('%s returns errors' % w), 'CANDIDATE', 'fallback if the restart is not approved')]
    elif m == 'LATENCY':
        out = [(act('restart', {}), 'SELECT', 'own processing time of %s rose; restart to clear a degraded process' % w),
               (act('scale', {'replicas': pods + 1}), 'REJECT', 'no in-flight build-up: more replicas do not shorten '
                'own processing time'),
               (esc('%s is slow' % w), 'CANDIDATE', 'fallback if the restart is not approved')]
    elif m == 'RESOURCE_SATURATION':
        out = [(act('scale', {'replicas': pods + 1}, npods=pods + 1), 'SELECT', 'add capacity to drain in-flight work'),
               (act('load_shed', {'level_pct': 20}), 'CANDIDATE', 'shed load if scaling is not approved'),
               (act('restart', {}), 'REJECT', 'a restart drops in-flight work and adds no capacity')]
    elif m == 'DB_LOCK_CONTENTION' and c[0] == 'datastore' and any(r == LOCK_SIGNATURE and f > 1 for f, r, _ in why):
        # The world's one PostgreSQL (the connector resolves dependency/postgres through the world record its RBAC was
        # generated with); the Brain-safe view names only the opaque slot, never the resource.
        term = {'action_id': 'a-terminate-db-connections-%s' % w, 'kind': 'terminate_db_connections',
                'target': DB_TARGET, 'params': {}, 'addresses_hypothesis_ids': hid_, 'reversible': False,
                'blast_radius': {'services': 1, 'pods': 1}}
        out = [(term, 'SELECT', 'failures on the postgres datastore %s of %s concentrate on writes (lock-contention '
                'signature): ending the other sessions of its database releases the held locks (HIGH: waits for an '
                'approval)' % (comp, w)),
               (esc('suspected lock contention on dependency %s of %s; terminate_db_connections awaits approval' % (comp, w)),
                'CANDIDATE', 'fallback if the termination is not approved'),
               (act('restart', {}), 'REJECT', 'restarting the caller does not release locks held in its datastore'),
               (act('scale', {'replicas': pods + 1}), 'REJECT', 'more callers add load to the contended datastore'),
               (act('rollback', {}), 'REJECT', norollout('no change of %s to undo' % w))]
    elif m in ('DB_LOCK_CONTENTION', 'CACHE_LATENCY', 'OBJECT_STORE_LATENCY'):
        out = [(esc('suspected degradation of dependency %s of %s (%s); no application action restores it' % (comp, w, m)), 'SELECT',
                'the degraded component is a datastore dependency: escalate (justified application inaction)'),
               (act('restart', {}), 'REJECT', 'restarting the caller does not restore its datastore'),
               (act('scale', {'replicas': pods + 1}), 'REJECT', 'more callers add load to the degraded datastore'),
               (act('rollback', {}), 'REJECT', norollout('no change of %s to undo' % w))]
    elif m == 'QUEUE_CONSUMER_SLOWDOWN':
        # the consumer workload itself slowed (its consume time rose; the inherited-slowdown rule weakens a slowdown inherited from a
        # slower call below it): restart it to clear the degraded consumer process, as for an own-processing LATENCY
        # leader. A restart pauses consumption only for the rollout; more replicas would each stay slow.
        out = [(act('restart', {}), 'SELECT', 'the consumer %s of %s slowed in its own processing; restart it to clear '
                'a degraded consumer process (the backlog drains once it consumes at its baseline rate)' % (w, comp)),
               (act('scale', {'replicas': pods + 1}, npods=pods + 1), 'REJECT', 'more replicas of a slowed consumer each '
                'stay slow: they do not restore its consume rate'),
               (esc('suspected slowdown of the consumer of %s' % comp), 'CANDIDATE', 'fallback if the restart is not approved')]
    else:
        out = [(esc('unlocalized incident; no modelled mechanism explains it'), 'SELECT',
                'no modelled cause is supported: hand over to a human')]
    if assumed and any(a['kind'] == 'scale' for a, _, _ in out):
        # a scale action cannot be sized without an observed replica count
        fixed, promoted = [], any(i == 'SELECT' and a['kind'] != 'scale' for a, i, _ in out)
        for a, intent, why in out:
            if a['kind'] == 'scale':
                fixed.append((a, 'REJECT', 'the replica count of %s is not observed at the cutoff, so a scale action '
                              'cannot be sized' % w))
            elif intent == 'CANDIDATE' and not promoted:
                fixed.append((a, 'SELECT', why))
                promoted = True
            else:
                fixed.append((a, intent, why))
        if not promoted:
            fixed.insert(0, (esc('%s (%s) needs capacity but its replica count is unobserved' % (comp, m)), 'SELECT',
                             'escalate: capacity cannot be sized from the Brain-safe view'))
        out = fixed
    return out, assumed


def precheck(action, mode, grade, active, gates=(), basis=None):
    """(result, reasons) of the local pre-check for one action; gates: the decision's gate records (explain); basis: the
    action's basis (explain.action_basis): MODEL_AUTHORITY admits a WEAK grade for a LOW action, never for a HIGH one."""
    bad = []
    esc = action['kind'] == 'escalate'
    if mode not in MODES:
        bad.append('mode %s is not OBSERVE or SHADOW' % mode)
    if action['kind'] not in ACTIONS:
        bad.append('action kind %s is not in the connector vocabulary' % action['kind'])
    if not esc:
        db = action['kind'] == 'terminate_db_connections'
        if not (APP_TARGET.match(action['target']) or (db and action['target'] == DB_TARGET)):
            bad.append('target %s is not a world application workload' % action['target'])
        br = action['blast_radius']
        if br['services'] > POLICY['max_services'] or br['pods'] > POLICY['max_pods']:
            bad.append('blast radius %d services / %d pods exceeds 1 / %d' % (br['services'], br['pods'], POLICY['max_pods']))
        if not action['reversible'] and not db:
            bad.append('the action is not reversible')
        on_models = basis == 'MODEL_AUTHORITY' and grade == 'WEAK' and action['kind'] not in contracts.HIGH_FLOOR_ACTIONS
        if grade not in ('STRONG', 'MODERATE') and not on_models:
            bad.append('evidence grade %s is too weak for a remediation%s' % (
                grade, ' (a model never justifies a HIGH action)' if basis == 'MODEL_AUTHORITY' else ''))
        for g in gates:
            # MODEL_HEALTH is advisory for a rule-evidenced action (owner decision 2026-12-07): the frozen SHADOW streams
            # never drive an action, a veto included. It still blocks an action whose basis is model authority.
            model_veto = g['gate'] == 'MODEL_HEALTH' and basis == 'MODEL_AUTHORITY'
            if (g['gate'] == 'TELEMETRY_HEALTH' or model_veto) and g['result'] == 'FAIL':
                bad.append('the %s gate failed: %s' % (g['gate'].lower().replace('_', '-'), g['reason']))
    elif grade == 'INSUFFICIENT':
        bad.append('evidence grade INSUFFICIENT')
    if not active:
        bad.append('symptoms are no longer active at the cutoff')
    if bad:
        return 'REFUSED', bad
    return 'ALLOWED', ['local pre-check passed: %s' % '; '.join(POLICY['checks']),
                       'Brain-side screen only; the connector policy and governance remain authoritative']


# ---------------------------------------------------------------------------------------------- grading
def grade_of(p, sup_kinds):
    if p >= 0.85 and len(sup_kinds) >= 2:
        return 'STRONG'
    if p >= 0.6 and sup_kinds:
        return 'MODERATE'
    if p >= 0.35 and sup_kinds:
        return 'WEAK'
    return 'INSUFFICIENT'


def explaining_share(lead, hyps, state, edges, det):
    """(share, set-aside hypothesis ids): the leader's posterior among the hypotheses that can explain the symptoms of
    its own component, used for its evidence grade.

    The posterior is normalized over every hypothesis as if one cause explained the whole incident. A hypothesis on a
    service that is not the leader's component, not one of its datastore/queue dependencies (or, for a dependency
    leader, its owner service) and not one of its callees (transitively, on the call edges observed up to the cutoff)
    cannot cause the leader component's own symptoms: it is a concurrent cause (a compound incident) or a propagated
    effect (an upstream caller), so it is set aside for the grade. Only a leader localized by its own signal (a DIRECT
    component, hypotheses.generate) is graded so: an indirectly implicated one may itself be an effect of any other
    component, and nothing is set aside. When the leader's service has anomalous downstream
    calls (a confirmed dn_err / dn_lat signal) but no call edge of it is observed, its callees are unknown and nothing is
    set aside. The UNKNOWN hypothesis always competes. The posteriors themselves are unchanged."""
    c = lead['component']
    if lead['mechanism'] == 'UNKNOWN' or not lead.get('direct') or c[0] not in ('service', 'datastore', 'queue', 'workload'):
        return state[lead['hypothesis_id']], []
    svc = c[1]
    if any(s.kind in ('dn_err', 'dn_lat') and s.service == svc for s in det['confirmed']) and not edges.get(svc):
        return state[lead['hypothesis_id']], []
    below, todo = {svc}, [svc]
    while todo:
        for b in edges.get(todo.pop(), {}):
            if b not in below:
                below.add(b)
                todo.append(b)

    def explains(h):
        k = h['component']
        if h['mechanism'] == 'UNKNOWN' or k == c:
            return True
        if k[0] in ('service', 'datastore', 'queue'):
            return k[1] in below
        return True     # a crashed non-service workload (a datastore or broker pod) may be behind any symptom
    keep = [h['hypothesis_id'] for h in hyps if explains(h)]
    aside = sorted(h['hypothesis_id'] for h in hyps if not explains(h))
    z = sum(state[x] for x in keep)
    return (r6(state[lead['hypothesis_id']] / z) if z > 0 else state[lead['hypothesis_id']]), aside


# B2 (candidate): the leader's signals a remediation addresses, by mechanism (fixed before any run on the candidate)
HOLD_KINDS = {'ERROR_RATE': ('http_err',), 'LATENCY': ('http_lat',), 'BAD_DEPLOY': ('http_err', 'http_lat'),
              'QUEUE_CONSUMER_SLOWDOWN': ('q_lat',)}


def remediation_hold(view, det, t, leader, sel):
    """B2: [(signal, value, info)] when a reassessment would recommend the remediation `sel` but every confirmed signal
    of the leader that it addresses is back inside its baseline band over its freshest FULLY OBSERVED 15 s window at
    or before t (view.fresh_window); else None (no window, too little volume, or still outside: no hold)."""
    kinds = HOLD_KINDS.get(leader['mechanism'])
    if not kinds or sel is None or sel['kind'] == 'escalate':
        return None
    c = leader['component']
    sigs = [x for x in det['signals'].values() if x.kind in kinds and x.service == c[1] and x.mu is not None
            and x.confirmed and (x.kind != 'q_lat' or (len(c) > 2 and x.dep == (c[2],)))]
    if not sigs:
        return None
    out = []
    for x in sorted(sigs, key=lambda y: y.key):
        v, info = view.fresh_window(x, t)
        if v is None or x.is_anomalous(v):
            return None
        out.append((x, v, info))
    return out


def _downgrade_rollback(plan, gate, lead):
    """The plan with a SELECTED rollback rejected by the ROLLOUT gate and an escalation selected in its place."""
    out, esc = [], False
    for a, intent, why in plan:
        if a['kind'] == 'rollback' and intent == 'SELECT':
            out.append((a, 'REJECT', 'rollout gate: ' + gate['reason']))
        elif a['kind'] == 'escalate' and not esc:
            out.append((a, 'SELECT', 'the rollback has no rollout evidence: hand over to a human'))
            esc = True
        else:
            out.append((a, intent, why))
    if not esc:
        a = next(a for a, _, _ in plan if a['kind'] == 'rollback')
        out.insert(0, (dict(a, action_id=a['action_id'].replace('a-rollback-', 'a-escalate-'), kind='escalate',
                            params={'severity': 'ticket', 'summary': ('suspected bad rollout of %s without rollout '
                                                                      'evidence' % lead['suspected_component'])[:500]},
                            blast_radius={'services': 0, 'pods': 0}, reversible=True),
                       'SELECT', 'the rollback has no rollout evidence: hand over to a human'))
    return out


def status_of(h, post, sup, con, leader_id):
    if h['hypothesis_id'] == leader_id:
        return 'LEADING'
    if post <= 0.02 or (con and post < h['prior'] / 4):
        return 'REFUTED'
    if sup and post >= h['prior']:
        return 'SUPPORTED'
    return 'UNRESOLVED'


# ---------------------------------------------------------------------------------------------- main entry
def parse_cutoff(view, at):
    if at is None:
        return view.t_end
    from .common import ts
    t = view.t0 + float(at[1:]) if at.startswith('+') else ts(at)
    if not view.t0 <= t <= view.t_end:
        raise Refused('--at %s is outside the view window [%s, %s]' % (at, iso(view.t0), iso(view.t_end)))
    return t


def admit_scores(records, view, episode_ref, data_state, t):
    """(admitted records, listed refusals, refusal counts): contracts.select_scores at cutoff t, the only way scores
    enter. Correctly bound records that are merely not yet due (FUTURE_DATA) are counted, not listed (list_future=False);
    every other refusal is listed in inputs.rejected_scores, keyed by the record's own content hash."""
    counts = {}
    latest, rejected = contracts.select_scores(list(records), view.sha, episode_ref, data_state, iso(t),
                                               view_window=view.raw['window'], list_future=False, counts=counts)
    return [latest[k] for k in sorted(latest)], rejected, dict(sorted(counts.items()))


def decide(view, prov, at=None, scores=(), mode='OBSERVE', data_state='REPLAY', episode_ref=None, budget=None,
           source_git_sha='0' * 40, clock=time.monotonic, seq=None, authority=None):
    """(decision, trace, sidecar) for one view at cutoff `at` (default: the end of the view). Both records validate.

    authority: the campaign's earned model authority (authority.Authority, read once per campaign); None = the committed
    default. The decision records its file sha256 and the level used per stream.

    scores: every score record offered (any validity); they enter only through contracts.select_scores at the cutoff.
    seq: None for a stand-alone decision, else the sequence position {incident_id, opened_at, index, previous
    (sealed decision or None), previous_selected (its SELECTED action or None), final, final_reason, resolution}."""
    if mode not in MODES:
        raise Refused('mode %s is not allowed (OBSERVE or SHADOW only; rule H)' % mode)
    if data_state not in DATA_STATES:
        raise Refused('data_state must be one of %s' % (DATA_STATES,))
    wall0 = time.time()
    auth = authority if authority is not None else authority_mod.default()
    t = parse_cutoff(view, at)
    budget = dict(DEFAULT_BUDGET, **(budget or {}))
    episode_ref = episode_ref or prov.get('episode_id') or 'brainview-%s' % view.sha[:16]
    offered = list(scores)
    admitted, rejected, refusal_counts = admit_scores(offered, view, episode_ref, data_state, t)
    score_shas = [s['seal']['content_sha256'] for s in admitted]
    key = {'brainview_sha256': view.sha, 'cutoff': iso(t), 'brain': [NAME, VERSION], 'budget': budget,
           'scores': score_shas, 'rejected_scores': [x['score_sha256'] for x in rejected], 'mode': mode,
           'data_state': data_state}
    if seq is not None:
        key.update(incident_id=seq['incident_id'], sequence_index=seq['index'])
    base = sha256_obj(key)[:24]
    det = detect(view, t)
    ev = Evidence(view.sha, quality=view.pointer_quality)
    ids = {'decision_id': 'dec-' + base, 'trace_id': 'tr-' + base,
           'incident_id': ('inc-' if det['detected'] else 'noinc-') + base}
    redate = None
    if seq is not None:
        # online semantics: decision 0 fixes incident_id and incident.opened_at for the whole sequence
        pinned = seq['opened_at']
        if not det['detected']:
            # the detector, re-run on this prefix, confirms nothing: the incident is kept and this reassessment takes
            # the existing symptoms-not-active path (no confirmed signal, no event: decide's activity check is false)
            redate = {'kind': 'NO_ACTIVE_INCIDENT', 'detector_opened_at': None, 'detector_onset': None}
            det = dict(det, detected=True, opened_at=pinned, onset=pinned, confirmed=[], events=[], active=[],
                       recent_events=[])
        elif abs(det['opened_at'] - pinned) > 1e-6:
            # the detector dates the incident differently at this cutoff (e.g. more samples in the confirming bucket)
            redate = {'kind': 'REDATED', 'detector_opened_at': det['opened_at'], 'detector_onset': det['onset']}
            det = dict(det, opened_at=pinned)
        ids['incident_id'] = seq['incident_id']
    if det['detected']:
        body = _incident(view, det, t, ev, admitted, rejected, mode, budget, clock, auth,
                         gate={'offered': len(offered), 'refusal_counts': refusal_counts},
                         resolution=seq and seq.get('resolution'), redate=redate,
                         anchor=seq and seq.get('anchor'),
                         reassess=bool(seq) and seq['index'] > 0 and not seq.get('final'))   # B2: never first or final
    else:
        body = _no_incident(view, det, t, ev, mode)
        body['explanation']['bundle'] = explain.no_incident_bundle(view, t, body['confidence']['value'], admitted, ev,
                                                                   auth)
    for a in body['actions']:
        a['idempotency_key'] = contracts.action_key(ids['incident_id'], a['kind'], a['target'])
    trace = contracts.seal({'schema': 'odys.investigation.trace.v1', 'trace_id': ids['trace_id'],
                            'incident_id': ids['incident_id'], 'decision_id': ids['decision_id'], 'data_state': data_state,
                            'budget': {'max_rounds': budget['max_rounds'], 'max_queries': budget['max_queries'],
                                       'max_wall_s': float(budget['max_wall_s']), 'read_only': True},
                            'rounds': body['rounds'], 'termination': body['termination'], 'started_at': iso(t),
                            'ended_at': iso(body['ended_at'])})
    decision = contracts.seal({
        'schema': 'odys.decision.v2', 'decision_id': ids['decision_id'], 'data_state': data_state, 'mode': mode,
        'brain': {'name': NAME, 'version': VERSION, 'source_git_sha': source_git_sha},
        'incident': {'incident_id': ids['incident_id'], 'episode_ref': episode_ref, 'opened_at': iso(body['opened_at']),
                     'trigger_evidence_ids': body['trigger']},
        'inputs': {'brainview_sha256': view.sha, 'feature_record_sha256s': [], 'score_sha256s': score_shas,
                   'rejected_scores': rejected, 'truth_accessed': False},
        'evidence': ev.items, 'hypotheses': body['hypotheses'],
        'investigation': {'trace_id': ids['trace_id'], 'trace_sha256': trace['seal']['content_sha256'],
                          'rounds': len(body['rounds']), 'queries': sum(len(r['queries']) for r in body['rounds']),
                          'termination': body['termination']},
        'candidate_actions': body['actions'], 'outcome': body['outcome'], 'confidence': body['confidence'],
        'policy': body['policy'], 'explanation': body['explanation'], 'decided_at': iso(body['ended_at']),
        'data_cutoff': iso(t),
        'expires_at': iso(body['ended_at'] + EXPIRES_AFTER_S) if body['outcome']['kind'] == 'RECOMMEND' else None})
    if seq is not None:
        prev = seq['previous']
        u = {k: v for k, v in decision.items() if k != 'seal'}
        u['sequence'] = {'index': seq['index'], 'previous_decision_sha256': prev['seal']['content_sha256'] if prev else None,
                         'trigger': 'DETECTION' if seq['index'] == 0 else 'SCHEDULED_REASSESSMENT',
                         'final': seq['final'], 'final_reason': seq['final_reason'] if seq['final'] else None,
                         'changes': sequence_changes(prev, u, seq.get('previous_selected'), {
                             'leader_support': next((h['supporting_evidence_ids'] for h in u['hypotheses']
                                                     if h['status'] == 'LEADING'), []),
                             'outcome': body.get('outcome_evidence', []), 'trigger': body['trigger'],
                             'outcome_note': body.get('outcome_note')})}
        decision = contracts.seal(u)
    probs = contracts.problems(trace) + contracts.problems(decision)
    probs += [] if probs else contracts.decision_trace_problems(decision, trace)
    if probs:
        raise RuntimeError('internal error: produced records do not validate: %s' % probs[:10])
    sidecar = {'schema': 'odys-brain.run-sidecar', 'sealed': False,
               'note': 'not a contract record; wall-clock values here are not part of the sealed decision',
               'decision_id': ids['decision_id'], 'data_cutoff': iso(t), 'provenance': prov,
               'detection': {'detected': det['detected'], 'opened_at': iso(det['opened_at']) if det['detected'] else None,
                             'onset': iso(det['onset']) if det['detected'] else None,
                             'signals_assessed': det['n_signals'], 'signals_with_baseline': det['n_with_baseline'],
                             'confirmed': [{'signal': s.describe(), 'key': [str(x) for x in s.key],
                                            'onset': iso(s.onset_time), 'confirmed_at': iso(s.confirm_time)}
                                           for s in det['confirmed']][:50],
                             'crash_events': len(det['events']),
                             'parameters': {'bucket_s': BUCKET_S, 'baseline_s': BASELINE_S, 'confirm_buckets': CONFIRM}},
               'posteriors': sorted(([h['hypothesis_id'], h['posterior']] for h in body['hypotheses']),
                                    key=lambda x: -x[1])[:10],
               'wall_s': round(time.time() - wall0, 3), 'investigation_wall_s': round(body.get('wall_s', 0.0), 3),
               'wall_budget_exceeded': body.get('wall_exceeded', False),
               'scores': {'offered': len(offered), 'admitted': len(admitted), 'rejected': len(rejected),
                          'rejected_by_reason': _count(x['reason'] for x in rejected),
                          'refusal_counts': refusal_counts,
                          'note': 'rejected = listed in inputs.rejected_scores; refusal_counts = every refusal per '
                                  'reason, listed or not (FUTURE_DATA records that are merely not yet due are counted '
                                  'only)'},
               'resolution': (seq or {}).get('resolution'),
               'redating': None if redate is None else {
                   'kind': redate['kind'], 'opened_at_fixed_by_decision_0': iso(seq['opened_at']),
                   'detector_opened_at': iso(redate['detector_opened_at']) if redate['detector_opened_at'] else None,
                   'detector_onset': iso(redate['detector_onset']) if redate['detector_onset'] else None}}
    return decision, trace, sidecar


def _count(xs):
    out = {}
    for x in xs:
        out[x] = out.get(x, 0) + 1
    return dict(sorted(out.items()))


def _state_ptr(view, det, t):
    """Anchor of a claim about the state at cutoff t: the last sample at or before t of the signal that opened the
    incident (or the last Kubernetes event at or before t for an event-opened incident)."""
    if det['confirmed']:
        return view.sample_ptr(det['confirmed'][0].primary, t)
    return view.event_ptr(t)


def _trigger_evidence(view, det, ev):
    first = det['opened_at']
    out = []
    for s in det['confirmed']:
        if s.confirm_time <= first + 2 * BUCKET_S and len(out) < 3:
            out.append(ev.add('METRIC', view.sample_ptr(s.primary, s.confirm_time), '%s confirmed above its baseline band at %s '
                              '(baseline %.4g, anomalous values %s)' % (
                                  s.describe(), iso(s.confirm_time), s.mu,
                                  ', '.join('%.4g' % s.anomalous[b] for b in sorted(s.anomalous)[:CONFIRM]))))
    for i, at, e, w in det['events']:
        if at <= first + 2 * BUCKET_S and len(out) < 4:
            out.append(ev.add('K8S_STATUS', '/kubernetes/events/%d' % i, '%s event for %s at %s after the baseline window'
                              % (e['reason'], w, e['at'])))
    return out


def _redate_evidence(view, det, t, ev, redate, anchor):
    """(evidence id, claim) when the detector at this cutoff no longer dates the incident as decision 0 did."""
    opened = iso(det['opened_at'])
    if redate['kind'] == 'REDATED':
        if det['confirmed']:
            s = det['confirmed'][0]
            ptr = view.sample_ptr(s.primary, s.confirm_time)
        else:
            ptr = '/kubernetes/events/%d' % det['events'][0][0]
        text = 'at this cutoff (%s) the detector dates the onset at %s and first opens the incident at %s; the ' \
               'incident keeps the id and opened_at %s fixed by decision 0' % (
                   iso(t), iso(redate['detector_onset']), iso(redate['detector_opened_at']), opened)
    else:
        kind, ref = anchor or ('event', None)
        ptr = view.sample_ptr(ref, t) if kind == 'series' else view.event_ptr(t)
        text = 'at this cutoff (%s) the detector confirms no signal outside its baseline band and no crash/kill ' \
               'event: no active incident; the incident opened at %s by decision 0 is kept and this reassessment ' \
               'follows the symptoms-not-active path' % (iso(t), opened)
    return ev.add('METRIC' if ptr.startswith('/metrics') else 'K8S_STATUS', ptr, text), text


def _incident(view, det, t, ev, scores, rejected, mode, budget, clock, auth, resolution=None, gate=None, redate=None,
              anchor=None, reassess=False):
    trigger = _trigger_evidence(view, det, ev)
    redate_claim = None
    if redate is not None:
        rid, rtext = _redate_evidence(view, det, t, ev, redate, anchor)
        trigger = trigger + [rid]
        redate_claim = {'claim': rtext, 'evidence_ids': [rid]}
    edges = call_edges(view, t)
    hyps = generate(view, det, edges)
    anom, dep, svc_ptr, dep_ptr = anomaly_context(view, det)
    ctx = {'t': t, 'signals': det['signals'], 'onset': det['onset'], 'post_lo_b': view.bucket(det['onset']) + 1,
           'post_hi_b': view.bucket(t), 'hyps': hyps, 'edges': edges, 'anomalous_services': anom,
           'anomalous_deps': dep, 'svc_ptr': svc_ptr, 'dep_ptr': dep_ptr, 'scores': scores, 'rejected': rejected,
           'offered': (gate or {}).get('offered', len(scores) + len(rejected)),
           'refusal_counts': (gate or {}).get('refusal_counts') or _count(x['reason'] for x in rejected)}
    inv = investigate(view, ctx, hyps, ev, budget, clock)
    state, sup, con = inv['state'], inv['support'], inv['contra']      # telemetry evidence: drives grade and status
    msup, mcon = inv['model_support'], inv['model_contra']             # MODEL_SCORE citations: kept apart, never graded
    kinds = {e['evidence_id']: e['kind'] for e in ev.items}
    order = sorted(hyps, key=lambda h: (-state[h['hypothesis_id']], h['hypothesis_id']))
    lead = order[0]
    lid = lead['hypothesis_id']
    p = state[lid]
    p_grade, rivals_set_aside = explaining_share(lead, hyps, state, edges, det)
    grade = grade_of(p_grade, {kinds[e] for e in sup.get(lid, [])})
    if lead['mechanism'] == 'UNKNOWN' and grade != 'INSUFFICIENT':
        grade = 'WEAK' if p >= 0.35 else 'INSUFFICIENT'
    has_sup = bool(sup.get(lid))
    leader_id = lid if has_sup else None
    hyp_out = []
    for h in hyps:
        x = h['hypothesis_id']
        hyp_out.append({'hypothesis_id': x, 'statement': h['statement'], 'mechanism': h['mechanism'],
                        'suspected_component': h['suspected_component'], 'prior': h['prior'], 'posterior': state[x],
                        'status': status_of(h, state[x], sup.get(x, []), con.get(x, []), leader_id),
                        'supporting_evidence_ids': sorted(set(sup.get(x, []) + msup.get(x, []))),
                        'contradicting_evidence_ids': sorted(set(con.get(x, []) + mcon.get(x, [])))})
    active = bool(det.get('active')) or bool(det.get('recent_events'))
    res_eid = note = None
    if resolution is not None:
        # the sequence stop rule fired (sequence.RESOLUTION_RULE): symptoms resolved at two consecutive cutoffs
        res_eid = ev.add('METRIC', _state_ptr(view, det, t), 'none of the %d monitored signals is outside its baseline band at the '
                         'reassessment cutoffs %s (latest complete 15 s bucket at each), and no crash/kill event in either bucket' % (
                             resolution['monitored'], ' and '.join(resolution['cutoffs'])))
        note = 'symptoms resolved under the sequence stop rule (two consecutive reassessment cutoffs with no monitored ' \
               'signal outside its baseline band)'
        active = False
    elif not active:
        # decide's own activity check (unchanged): what it found is stated and cited
        res_eid = ev.add('METRIC', _state_ptr(view, det, t), 'symptoms not active at the cutoff %s: none of the %d confirmed signals '
                         'is anomalous in the cutoff bucket or the one before, and no crash/kill event in the last 60 s'
                         % (iso(t), len(det['confirmed'])))
        note = 'symptoms are no longer active at the cutoff (no confirmed signal anomalous in the last two buckets, no ' \
               'crash/kill event in the last 60 s); the sequence stop rule has not fired'
    plan, pods_assumed = candidate_actions(view, t, lead, inv['why'].get(lead['hypothesis_id'], []))
    svc, wl = explain.owner_service(lead), explain.owner_workload(lead)
    ma = explain.model_assessment(scores, ev, svc, auth)
    conf = explain.fused_confidence(p, ma)
    unobserved = [x for x in ('kubernetes', 'logs', 'traces') if not view.stream_covered(x, t)] if candidate.ON else []
    # the rollout gate times a rollout against the onset of the leading workload's OWN regression (its earliest confirmed
    # signal), not the incident's: in a compound incident another component's fault may have opened it earlier
    own = [s.onset_time for s in det['confirmed'] if wl and s.service == wl]
    risk = explain.deploy_risk(view, t, min(own) if own else det['onset'], wl, ev, unobserved='kubernetes' in unobserved)
    rgate = explain.rollout_gate(next((a for a, intent, _ in plan if intent == 'SELECT'), None), risk)
    if rgate['result'] == 'FAIL':
        plan = _downgrade_rollback(plan, rgate, lead)
        rgate = dict(rgate, reason=rgate['reason'] + '; the rollback is rejected and the decision escalates instead')
    gates = [explain.model_gate(ma), explain.telemetry_gate(view, t, svc, list(trigger) + list(sup.get(lid, [])), ev),
             rgate]
    sel_plan = next((a for a, intent, _ in plan if intent == 'SELECT'), None)
    # earned model authority: a WEAK lead may act on a LOW action only with healthy ACT_LOW streams; v1 caps every stream
    # at ADVISE (odys_contracts.AUTHORITY_CAP), so this basis is never produced in v1
    weak_basis = explain.action_basis(grade, sel_plan, ma) if grade == 'WEAK' and lead['mechanism'] != 'UNKNOWN' \
        and inv['termination'] != 'INSUFFICIENT_EVIDENCE' else None
    on_models = (weak_basis or {}).get('basis') == 'MODEL_AUTHORITY'
    hold = remediation_hold(view, det, t, lead, sel_plan) if candidate.ON and reassess and active else None   # B2
    actions = []
    outcome = {'kind': None, 'selected_action_id': None, 'refusal_reason': None}
    policy = {'policy_id': POLICY['policy_id'], 'policy_sha256': POLICY_SHA, 'result': 'NOT_EVALUATED',
              'reasons': ['no action proposed']}
    if not active:
        outcome.update(kind='NO_ACTION_NEEDED')
        for a, _, why in plan:
            actions.append(dict(a, status='REJECTED', rejection_reason='symptoms resolved by the cutoff; no action '
                                'needed (would have been: %s)' % why))
    elif not on_models and (lead['mechanism'] == 'UNKNOWN' or grade in ('WEAK', 'INSUFFICIENT')
                            or inv['termination'] == 'INSUFFICIENT_EVIDENCE'):
        reason = 'evidence grade %s (leading %s at %.3f, termination %s) is too weak to act; human review is ' \
                 'recommended' % (grade, lid, p, inv['termination'])
        if inv['wall_exceeded']:
            reason += '; the investigation wall-clock budget ran out'
        outcome.update(kind='INSUFFICIENT_EVIDENCE', refusal_reason=reason)
        for a, intent, why in plan:
            actions.append(dict(a, status='CANDIDATE' if a['kind'] == 'escalate' else 'REJECTED',
                                rejection_reason=None if a['kind'] == 'escalate' else 'evidence too weak: ' + why))
    elif hold is not None:
        reason = 'remediation held, awaiting confirmation at the next reassessment: every signal the selected %s ' \
                 'addresses is back inside its baseline band in its freshest fully observed 15 s window at or before ' \
                 'the cutoff (%s)' % (sel_plan['kind'], '; '.join('%s %.4g over (%s, %s], baseline %.4g' % (
                     x.describe(), v, iso(i['from']), iso(i['to']), x.mu) for x, v, i in hold))
        res_eid = ev.add('METRIC', view.sample_ptr(hold[0][0].primary, t), reason)
        note = reason
        outcome.update(kind='NO_ACTION_NEEDED', refusal_reason=reason)
        for a, _, why in plan:
            actions.append(dict(a, status='REJECTED', rejection_reason='held: the freshest fully observed window is back '
                                'in band (would have been: %s)' % why))
    else:
        sel = next(a for a, intent, _ in plan if intent == 'SELECT')
        result, reasons = precheck(sel, mode, grade, active, gates, basis='MODEL_AUTHORITY' if on_models else None)
        policy.update(result=result, reasons=reasons)
        for a, intent, why in plan:
            if a is sel:
                if result == 'ALLOWED':
                    actions.append(dict(a, status='SELECTED', rejection_reason=None))
                else:
                    actions.append(dict(a, status='REJECTED', rejection_reason='local pre-check refused: ' + '; '.join(reasons)))
            elif intent == 'REJECT':
                actions.append(dict(a, status='REJECTED', rejection_reason=why))
            else:
                actions.append(dict(a, status='CANDIDATE', rejection_reason=None))
        if result == 'ALLOWED':
            outcome.update(kind='RECOMMEND', selected_action_id=sel['action_id'])
        else:
            outcome.update(kind='REFUSE', refusal_reason='local pre-check refused %s %s: %s' % (
                sel['kind'], sel['target'], '; '.join(reasons)))
    actions = [{k: a[k] for k in ('action_id', 'kind', 'target', 'params', 'addresses_hypothesis_ids', 'blast_radius',
                                  'reversible', 'status', 'rejection_reason')} for a in actions]
    expl, out_ev = _explain(view, det, lead, state, hyps, inv, trigger, ev, outcome, actions, grade, scores, rejected,
                            mode, pods_assumed, res_eid, unobserved, conf)
    if redate_claim is not None:
        expl['claims'].insert(1, redate_claim)
    if rivals_set_aside:
        expl['claims'].append({'claim': 'evidence grade %s rests on %s\'s share %.3f of the posterior among the hypotheses '
                                        'that can explain the symptoms of %s (posterior %.3f over all); set aside as unable '
                                        'to cause them (upstream callers or unrelated components: concurrent causes or '
                                        'propagated effects): %s' % (
                                            grade, lid, p_grade, lead['suspected_component'], p,
                                            ', '.join(rivals_set_aside[:8]) + (' and %d more' % (len(rivals_set_aside) - 8)
                                                                               if len(rivals_set_aside) > 8 else '')),
                               'evidence_ids': list(sup.get(lid, []))[:4] or list(trigger)})
    sel_act = next((a for a in actions if a['status'] == 'SELECTED'), None)
    kinds = HOLD_KINDS.get(lead['mechanism'])
    addressed = sorted((x for x in det['signals'].values() if x.confirmed and x.service == svc
                        and (kinds is None or x.kind in kinds)), key=lambda y: y.key)
    basis = explain.action_basis(grade, sel_act, ma)
    if basis is None:
        raise RuntimeError('internal error: SELECTED %s has no action basis' % sel_act['kind'])
    mg = gates[0]
    if mg['gate'] == 'MODEL_HEALTH' and mg['result'] == 'FAIL' and sel_act is not None and sel_act['kind'] != 'escalate' \
            and basis.get('basis') == 'RULE_EVIDENCE':
        # disagreement is advisory and stated, never silent: the gate's reason and one claim say the models disagreed
        said = explain.model_disagreement(ma, svc)
        gates[0] = dict(mg, reason='%s: %s' % (said, mg['reason']))
        expl['claims'].append({'claim': said, 'evidence_ids': list(mg['evidence_ids'])[:6]})
    expl['bundle'] = explain.bundle(view, t, det['onset'], conf, ma, gates, risk,
                                    explain.top_signals(inv['why'].get(lid, []), ma),
                                    explain.expected_effect(sel_act, lead, addressed), basis)
    return {'outcome_evidence': out_ev, 'outcome_note': note, 'rounds': inv['rounds'], 'termination': inv['termination'], 'ended_at': inv['ended_at'],
            'opened_at': det['opened_at'], 'trigger': trigger, 'hypotheses': hyp_out, 'actions': actions,
            'outcome': outcome, 'confidence': {'value': conf['value'], 'evidence_grade': grade}, 'policy': policy,
            'explanation': expl, 'wall_s': inv['wall_s'], 'wall_exceeded': inv['wall_exceeded']}


def _explain(view, det, lead, state, hyps, inv, trigger, ev, outcome, actions, grade, scores, rejected, mode,
             pods_assumed, res_eid=None, unobserved=(), conf=None):
    lid = lead['hypothesis_id']
    sup, con, why = inv['support'], inv['contra'], inv['why']
    claims = [{'claim': 'incident opened at %s from Brain-safe signals that left their own baseline band (%d confirmed '
                        'signals, %d crash/kill events up to the cutoff)' % (iso(det['opened_at']), len(det['confirmed']),
                                                                            len(det['events'])),
               'evidence_ids': trigger}]
    pos = sorted([w for w in why.get(lid, []) if w[0] > 1 and w[2]], key=lambda w: -w[0])
    if pos:
        claims.append({'claim': '%s is the leading hypothesis (prior %.3f -> posterior %.3f): %s' % (
            lid, lead['prior'], state[lid], '; '.join(dict.fromkeys(w[1] for w in pos[:4]))),
            'evidence_ids': sorted({e for w in pos[:4] for e in w[2]})})
    else:
        claims.append({'claim': '%s leads at %.3f without direct supporting evidence' % (lid, state[lid]),
                       'evidence_ids': trigger})
    rivals = sorted((h for h in hyps if h['hypothesis_id'] != lid and con.get(h['hypothesis_id'])),
                    key=lambda h: (-h['prior'], h['hypothesis_id']))[:4]
    for h in rivals:
        neg = sorted([w for w in why.get(h['hypothesis_id'], []) if w[0] < 1 and w[2]], key=lambda w: w[0])
        if neg:
            post = state[h['hypothesis_id']]
            verb = 'is weakened' if post < h['prior'] else 'has contradicting evidence but did not lose ground'
            claims.append({'claim': '%s %s (prior %.3f -> posterior %.3f): %s' % (
                h['hypothesis_id'], verb, h['prior'], post, '; '.join(dict.fromkeys(w[1] for w in neg[:3]))),
                'evidence_ids': sorted({e for w in neg[:3] for e in w[2]})})
    claims.append(_uncertainty(lead, state, hyps, inv, trigger, grade, unobserved))
    act_ev = sup.get(lid) or trigger
    if res_eid is not None:
        act_ev = [res_eid] + act_ev[:5]
    sel = next((a for a in actions if a['status'] == 'SELECTED'), None)
    if outcome['kind'] == 'RECOMMEND':
        caveat = '; blast radius assumes 1 pod (no pod snapshot at the cutoff)' if pods_assumed and \
            sel['kind'] != 'escalate' else ''
        claims.append({'claim': 'recommend %s %s (%s mode: recommendation only, nothing is executed by the Brain%s)' % (
            sel['kind'], sel['target'], mode, caveat), 'evidence_ids': act_ev[:6]})
    else:
        claims.append({'claim': 'outcome %s: %s' % (outcome['kind'], outcome['refusal_reason'] or
                                                     'the symptoms have resolved by the cutoff'),
                       'evidence_ids': act_ev[:6]})
    mev = [e['evidence_id'] for e in ev.items if e['kind'] == 'MODEL_SCORE']
    if mev:
        ns = sum(1 for s in scores if s['status'] == 'NOT_SCOREABLE')
        cited = sorted(h for h, ids in list(inv['model_support'].items()) + list(inv['model_contra'].items()) if ids)
        claims.append({'claim': '%d model-score records admitted by the score gate at the cutoff (%d refusals listed '
                                'in inputs.rejected_scores; records not yet due are only counted); %d NOT_SCOREABLE (abstentions, not signal); no score moved a '
                                'posterior (model streams read the same telemetry, so a score is cited, never '
                                'multiplied)%s%s' % (len(scores), len(rejected), ns,
                                                     ('; cited for own-subject hypotheses %s' % ', '.join(sorted(set(cited))))
                                                     if cited else '',
                                                     ('; confidence %s: %s' % (conf['basis'], conf['evidence_only_reason']
                                                                               or 'models at ADVISE or ACT_LOW counted'))
                                                     if conf else ''), 'evidence_ids': mev})
    summary = '%s at %s leads (posterior %.3f, grade %s) after %d rounds / %d queries (%s); outcome %s%s. Mode %s: the ' \
              'Brain records a decision and executes nothing.' % (
                  lead['mechanism'], lead['suspected_component'], state[lid], grade, len(inv['rounds']), inv['queries'],
                  inv['termination'], outcome['kind'], (' %s %s' % (sel['kind'], sel['target'])) if sel else '', mode)
    return {'summary': summary, 'claims': claims}, act_ev[:6]


SCOPE = {'service': 'service-level: it names a world service and a mechanism',
         'datastore': 'dependency-level: it names the datastore slot behind %s and a mechanism, not an internal cause '
                      'of that datastore',
         'queue': 'dependency-level: it names the queue slot consumed at %s and a mechanism, not an internal cause of '
                  'that queue or its broker',
         'workload': 'workload-level: it names a non-service world workload with crash/kill events',
         'incident': 'unlocalized: no modelled component and mechanism explains the incident'}


def _uncertainty(lead, state, hyps, inv, trigger, grade, unobserved=()):
    """The explicit uncertainty of the decision (decision.v2 explanation claim, no schema change): the lead
    is a posterior, never a certainty; ranked alternatives; residual on unmodelled causes; unexamined hypotheses; the
    diagnosis scope (a dependency-level lead names a slot, not an internal cause)."""
    lid, sup, why = lead['hypothesis_id'], inv['support'], inv['why']
    alts = sorted((h for h in hyps if h['hypothesis_id'] != lid and h['mechanism'] != 'UNKNOWN'),
                  key=lambda h: (-state[h['hypothesis_id']], h['hypothesis_id']))[:3]
    modelled = [h for h in hyps if h['mechanism'] != 'UNKNOWN']
    unexamined = sum(1 for h in modelled if not why.get(h['hypothesis_id']))
    c = lead['component']
    scope = SCOPE.get(c[0], SCOPE['incident'])
    if '%s' in scope:
        scope = scope % c[1]
    level = 'the evidence does not establish this diagnosis' if grade != 'STRONG' else \
        'strong evidence, still a posterior'
    text = 'uncertainty: %s (%s at %s) ranks first at posterior %.3f, grade %s, not certain (%s); the ' \
           'diagnosis is %s; alternatives by posterior: %s; unmodelled causes (h-unknown-incident) %.3f; %d of %d ' \
           'modelled hypotheses were not examined by any query (their posterior is a renormalized prior)' % (
               lid, lead['mechanism'], lead['suspected_component'], state[lid], grade, level, scope,
               ', '.join('%s %.3f' % (h['hypothesis_id'], state[h['hypothesis_id']]) for h in alts) or 'none',
               state.get('h-unknown-incident', 0.0), unexamined, len(modelled))
    if unobserved:   # B1
        text += '; not covered by the view at this cutoff: %s (absence there is UNOBSERVED: it moved no posterior, ' \
                'refuted nothing and grounds no action rejection)' % ', '.join(unobserved)
    ids = list(sup.get(lid, []))[:4]
    for h in alts[:1]:
        ids += list(sup.get(h['hypothesis_id'], []))[:2]
    return {'claim': text, 'evidence_ids': sorted(set(ids)) or list(trigger)}


def _no_incident(view, det, t, ev, mode):
    sig = det['signals']
    hyp = {'hypothesis_id': 'h-unknown-incident', 'statement': 'an incident is present somewhere in the world '
           '(unlocalized)', 'mechanism': 'UNKNOWN', 'suspected_component': 'unlocalized', 'prior': 0.5}
    policy = {'policy_id': POLICY['policy_id'], 'policy_sha256': POLICY_SHA, 'result': 'NOT_EVALUATED',
              'reasons': ['no action proposed']}
    if not det['history_ok'] or det['n_with_baseline'] == 0:
        why = 'the cutoff %s leaves less than the %ds baseline plus %d confirmation buckets of history, or no signal ' \
              'has a baseline' % (iso(t), BASELINE_S, CONFIRM)
        e = ev.add('METRIC', '/window', why)
        return {'rounds': [], 'termination': 'INSUFFICIENT_EVIDENCE', 'ended_at': t, 'opened_at': t, 'trigger': [e],
                'hypotheses': [dict(hyp, posterior=0.5, status='UNRESOLVED', supporting_evidence_ids=[],
                                    contradicting_evidence_ids=[e])],
                'actions': [], 'outcome': {'kind': 'INSUFFICIENT_EVIDENCE', 'selected_action_id': None,
                                           'refusal_reason': why},
                'confidence': {'value': 0.0, 'evidence_grade': 'INSUFFICIENT'}, 'policy': policy,
                'explanation': {'summary': 'no decision possible yet: ' + why,
                                'claims': [{'claim': why, 'evidence_ids': [e]}]}}
    ptr = '/metrics' if det['n_signals'] else '/window'
    result = {'signals_assessed': det['n_signals'], 'signals_with_baseline': det['n_with_baseline'], 'confirmed': 0,
              'crash_events_after_baseline': 0, 'cutoff': iso(t)}
    summ = '%d derived signals (%d with a baseline) assessed against the view\'s first %ds: none confirmed above its ' \
           'baseline band, and no crash/kill events, up to %s' % (det['n_signals'], det['n_with_baseline'], BASELINE_S,
                                                                  iso(t))
    e = ev.add('METRIC', ptr, summ)
    end = t + 0.2
    rounds = [{'round': 1, 'started_at': iso(t), 'queries': [
        {'query_id': 'q-01', 'kind': 'METRIC_RANGE', 'target': 'all-signals', 'read_only': True,
         'purpose_hypothesis_ids': [hyp['hypothesis_id']], 'result_sha256': sha256_obj(result), 'result_summary': summ,
         'evidence_ids': [e]}],
        'hypothesis_updates': [{'hypothesis_id': hyp['hypothesis_id'], 'prior': 0.5, 'posterior': 0.05,
                                'reason': 'METRIC_RANGE: no signal left its baseline band (x0.0526)', 'evidence_ids': [e]}]}]
    return {'rounds': rounds, 'termination': 'NO_FURTHER_QUERIES', 'ended_at': end, 'opened_at': t, 'trigger': [e],
            'hypotheses': [dict(hyp, posterior=0.05, status='REFUTED', supporting_evidence_ids=[],
                                contradicting_evidence_ids=[e])],
            'actions': [], 'outcome': {'kind': 'NO_ACTION_NEEDED', 'selected_action_id': None, 'refusal_reason': None},
            'confidence': {'value': 0.95, 'evidence_grade': 'MODERATE'}, 'policy': policy,
            'explanation': {'summary': 'no incident detected up to %s; no action needed. Mode %s.' % (iso(t), mode),
                            'claims': [{'claim': summ, 'evidence_ids': [e]}]}}
