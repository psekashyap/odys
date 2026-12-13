"""Decision explainability: fused confidence, the model-health, telemetry-health and rollout gates, deploy risk and the
explanation bundle (odys.decision.v2 explanation.bundle).

Fused confidence (CONFIDENCE_RULE). The evidence part is the leading hypothesis' posterior, built from telemetry only.
A model is healthy when its score record passed the score gate, its stream is M1, M3 or M4 (FUSED_STREAMS), it is SCORED
with a fitted threshold (verdict ANOMALOUS or NOT_ANOMALOUS) and it scores the leading hypothesis' own service. What a
healthy model may do is its earned authority (authority.py, MODEL-AUTHORITY.json, read once per campaign): SHADOW records
it only; ADVISE and ACT_LOW count it. v1 caps every stream at ADVISE (contracts AUTHORITY_CAP): the bundle names the level
used, and a contribution whose file records more says so in its reason. With at least one counted model, confidence =
0.7 x evidence + 0.3 x (counted models calling the subject ANOMALOUS / counted models); otherwise the confidence is the
evidence part alone and the bundle says why (no record, every model abstained, shadow models only). Scores never move a posterior and never change the grade.

Action basis (ACTION_BASIS_RULE): an automatic action rests on rule evidence (evidence grade STRONG or MODERATE), or, for a
LOW action only, on a healthy ACT_LOW stream that scores the subject ANOMALOUS while the counted models corroborate it
(evidence grade WEAK at least). With the v1 cap no stream is used at ACT_LOW, so only rule evidence is a basis. A model
never triggers or justifies a HIGH action (contracts.HIGH_FLOOR_ACTIONS): those need rule evidence and still wait for
approval.

Gates (recorded for every decision; a TELEMETRY_HEALTH FAIL makes a remediation not actionable, an escalation stays possible;
a MODEL_HEALTH FAIL is advisory for a remediation on rule evidence and blocks only one on model authority: the frozen
SHADOW streams never drive an action, a veto included):
  MODEL_HEALTH      PASS when the counted models (ADVISE, ACT_LOW) mostly call the subject ANOMALOUS, FAIL when they mostly
                    call it NOT_ANOMALOUS, ADVISORY when they split or only shadow models score it, NOT_APPLICABLE without
                    model evidence;
  TELEMETRY_HEALTH  the leading service's telemetry at the cutoff: MISSING (no sample, or the metrics plane is missing),
                    STALE (newest sample older than STALE_AFTER_S) or DEGRADED (the view's own scrape-freshness record is
                    STALE or UNKNOWN, view.latest_freshness / view.pointer_freshness) fail;
  ROLLOUT           a rollback needs rollout evidence: deploy risk HIGH or MEDIUM for its workload.

Deploy risk (DEPLOY_RISK_RULE) reads only Brain-visible fields: kubernetes.rollouts (revision, opaque image_id, start/end)
or, in a view without that list, ScalingReplicaSet events and Deployment revisions.
"""
from .common import contracts, iso, r6
from .sequence import HORIZON_S, REASSESS_EVERY_S
from .view import BUCKET_S, CHANGE_LOOKBACK_S, ROLLOUT_REASON

FUSED_STREAMS = contracts.FUSED_STREAMS
MODEL_WEIGHT = contracts.FUSED_MODEL_WEIGHT       # pinned by the contract
EVIDENCE_WEIGHT = 1 - MODEL_WEIGHT
STALE_AFTER_S = 2 * BUCKET_S          # two missed scrapes
TOP_SIGNALS = 5
TOP_FEATURES = 3
CONFIDENCE_RULE = ('confidence = evidence posterior when no healthy M1/M3/M4 model at ADVISE or ACT_LOW scores the leading '
                   'service; else 0.7 x evidence posterior + 0.3 x the share of those counted models scoring it ANOMALOUS '
                   '(SHADOW models are recorded only)')
ACTION_BASIS_RULE = ('an automatic action needs rule evidence (grade STRONG or MODERATE), or, for a LOW action only, a healthy '
                     'ACT_LOW stream scoring the subject ANOMALOUS with the counted models corroborating (none in v1: every '
                     'stream is capped at ADVISE); a model never triggers or justifies a HIGH action')
NO_BASIS = {'basis': 'NONE', 'stream_ids': [], 'reason': 'no non-escalate action is selected'}
DEPLOY_RISK_RULE = {'HIGH': 0.9, 'MEDIUM': 0.6, 'LOW': 0.2, 'NONE': 0.0, 'UNOBSERVED': 0.0}
EVALUATION_RULE = ('the expected effect holds when no monitored signal is outside its baseline band at two consecutive '
                   'reassessment cutoffs (every %d s) within %d s of the cutoff' % (REASSESS_EVERY_S, HORIZON_S))


def owner_service(leader):
    """The world service a leading hypothesis is about (its own service or the caller of its dependency), else None."""
    c = (leader or {}).get('component') or ()
    if len(c) > 1 and c[0] in ('service', 'datastore', 'queue', 'workload') and str(c[1]).startswith('svc-'):
        return c[1]
    return None


def owner_workload(leader):
    c = (leader or {}).get('component') or ()
    return c[1] if len(c) > 1 and c[0] in ('service', 'datastore', 'queue', 'workload') else None


# ---------------------------------------------------------------------------------------------- models
def model_assessment(scores, ev, service, auth):
    """Healthy, abstaining and counted models among the admitted score records for the leading service. auth: the
    campaign's authority.Authority; a healthy model counts only at ADVISE or ACT_LOW (SHADOW is recorded only)."""
    mev = {e['source_sha256']: e['evidence_id'] for e in ev.items if e['kind'] == 'MODEL_SCORE'}
    rows, healthy, abstaining = [], [], []
    for s in scores:
        sid = s['stream']['stream_id']
        if sid not in FUSED_STREAMS:
            continue
        sha = s['seal']['content_sha256']
        subj = (s.get('binding') or {}).get('subject') or {}
        version = s['stream']['frozen_candidate_id']
        row = {'source': sid, 'score_sha256': sha, 'verdict': s.get('verdict'), 'counted': False, 'weight': 0.0,
               'level': auth.level(sid, version), 'model_version': version}
        recorded = auth.recorded_level(sid, version)
        capped = '; recorded %s, capped at %s in v1' % (recorded, row['level']) if recorded != row['level'] else ''
        if s['status'] == 'NOT_SCOREABLE':
            abstaining.append(row)
            row['reason'] = 'abstained: NOT_SCOREABLE (%s)' % s['not_scoreable']['reason']
        elif s['verdict'] not in ('ANOMALOUS', 'NOT_ANOMALOUS'):
            abstaining.append(row)
            row['reason'] = 'abstained: no fitted threshold (verdict NO_THRESHOLD)'
        elif subj.get('kind') != 'SERVICE' or subj.get('id') != service:
            row['reason'] = 'scores %s %s, not the leading service %s' % (subj.get('kind'), subj.get('id'), service)
        else:
            healthy.append((row, s, mev.get(sha)))
            row['reason'] = 'healthy: %s for %s (%s%s)' % (s['verdict'], service, 'shadow: recorded only' if row['level'] ==
                                                            'SHADOW' else '%s: counted' % row['level'], capped)
        rows.append(row)
    counted = [r for r, _, _ in healthy if r['level'] in contracts.AUTHORITY_COUNTED]
    anom = sum(1 for r in counted if r['verdict'] == 'ANOMALOUS')
    normal = len(counted) - anom
    for r in counted:
        r.update(counted=True, weight=r6(MODEL_WEIGHT / len(counted)))
    names = ', '.join('%s (%s)' % (r['source'], r['level']) for r in sorted(counted, key=lambda r: r['source']))
    if counted and anom != normal:
        status = 'CORROBORATES' if anom > normal else 'CONTRADICTS'
        reason = '%d of %d counted models (%s) score %s %s' % (max(anom, normal), len(counted), names, service,
                                                             'ANOMALOUS' if anom > normal else 'NOT_ANOMALOUS')
    elif counted:
        status = 'ADVISORY'
        reason = 'counted models split on %s (%d ANOMALOUS, %d NOT_ANOMALOUS: %s)' % (service, anom, normal, names)
    elif healthy:
        status = 'ADVISORY'
        reason = '%d healthy model(s) (%s) score %s: shadow, recorded only, not counted' % (
            len(healthy), ', '.join(sorted(r['source'] for r, _, _ in healthy)), service)
    elif abstaining:
        status = 'NO_MODEL_EVIDENCE'
        reason = 'every model abstained (%d M1/M3/M4 records)' % len(abstaining)
    elif rows:
        status = 'NO_MODEL_EVIDENCE'
        reason = 'no M1/M3/M4 model scores the leading service %s' % service
    else:
        status = 'NO_MODEL_EVIDENCE'
        reason = 'no M1/M3/M4 score record was admitted at the cutoff'
    if service is None and status == 'NO_MODEL_EVIDENCE':
        reason += '; the leading hypothesis names no world service'
    return {'status': status, 'reason': reason, 'rows': rows, 'healthy': healthy, 'abstaining': len(abstaining),
            'counted': len(counted), 'anomalous_share': (anom / float(len(counted))) if counted else None,
            'authority': {'file_sha256': auth.file_sha256,
                          'streams': [{'stream': a, 'model_version': v, 'level': lv} for a, v, lv in
                                      sorted({(r['source'], r['model_version'], r['level']) for r in rows})]}}


def fused_confidence(p, ma):
    """The fused confidence of a decision with leading posterior p (CONFIDENCE_RULE)."""
    evidence = {'source': 'EVIDENCE', 'score_sha256': None, 'verdict': None, 'counted': True,
                'reason': 'posterior of the leading hypothesis from Brain-safe telemetry', 'level': None,
                'model_version': None}
    if ma['counted']:
        m = ma['anomalous_share']
        value = EVIDENCE_WEIGHT * p + MODEL_WEIGHT * m
        return {'rule': CONFIDENCE_RULE, 'value': r6(value), 'basis': 'EVIDENCE_AND_MODELS', 'evidence_part': r6(p),
                'model_part': r6(m), 'model_weight': MODEL_WEIGHT, 'evidence_only_reason': None,
                'contributions': [dict(evidence, weight=EVIDENCE_WEIGHT)] + [dict(r) for r in ma['rows']]}
    return {'rule': CONFIDENCE_RULE, 'value': r6(p), 'basis': 'EVIDENCE_ONLY', 'evidence_part': r6(p),
            'model_part': None, 'model_weight': 0.0, 'evidence_only_reason': ma['reason'],
            'contributions': [dict(evidence, weight=1.0)] + [dict(r) for r in ma['rows']]}


def model_disagreement(ma, service=None):
    """The sentence that says the counted models disagreed with the rule evidence the action rests on (owner decision
    2026-12-07: disagreement is advisory and visible, never silent), e.g. 'M1, M3, M4 scored svc-000 NOT_ANOMALOUS; acted
    on rule evidence'."""
    names = ', '.join(sorted(r['source'] for r, _, _ in ma['healthy'] if r.get('counted') and r['verdict'] == 'NOT_ANOMALOUS'))
    return '%s scored %sNOT_ANOMALOUS; acted on rule evidence (the models are advisory: they never veto an action on rule ' \
           'evidence)' % (names or 'the counted models', ('%s ' % service) if service else '')


def model_gate(ma):
    result = {'CORROBORATES': 'PASS', 'CONTRADICTS': 'FAIL', 'ADVISORY': 'ADVISORY'}.get(ma['status'], 'NOT_APPLICABLE')
    ids = sorted({e for r, _, e in ma['healthy'] if e and r['counted']} or {e for _, _, e in ma['healthy'] if e})
    return {'gate': 'MODEL_HEALTH', 'result': result, 'reason': ma['reason'], 'evidence_ids': ids}


def action_basis(grade, action, ma):
    """The basis of an automatic action (ACTION_BASIS_RULE): NO_BASIS for no action or an escalation, RULE_EVIDENCE for
    grade STRONG or MODERATE, MODEL_AUTHORITY for a LOW action at grade WEAK on counted ACT_LOW streams scoring the subject
    ANOMALOUS while the counted models corroborate; None when the action has no basis (a model never justifies HIGH)."""
    if action is None or action['kind'] == 'escalate':
        return dict(NO_BASIS)
    if grade in ('STRONG', 'MODERATE'):
        return {'basis': 'RULE_EVIDENCE', 'stream_ids': [],
                'reason': 'evidence grade %s from Brain-safe telemetry (rule evidence)' % grade}
    if action['kind'] in contracts.HIGH_FLOOR_ACTIONS or grade != 'WEAK' or ma['status'] != 'CORROBORATES':
        return None
    act = sorted({r['source'] for r, _, _ in ma['healthy'] if r['counted'] and r['level'] == 'ACT_LOW'
                  and r['verdict'] == 'ANOMALOUS'})
    if not act:
        return None
    return {'basis': 'MODEL_AUTHORITY', 'stream_ids': act,
            'reason': '%s at ACT_LOW score%s %s ANOMALOUS (evidence grade WEAK): a LOW action on earned model authority, '
                      'within every policy limit' % (', '.join(act), '' if len(act) > 1 else 's', action['target'])}


# ---------------------------------------------------------------------------------------------- telemetry health
def telemetry_gate(view, t, service, cited, ev):
    """TELEMETRY_HEALTH of the leading service at cutoff t; cited = the METRIC evidence the decision rests on."""
    if service is None:
        return {'gate': 'TELEMETRY_HEALTH', 'result': 'NOT_APPLICABLE', 'evidence_ids': [],
                'reason': 'the leading hypothesis names no world service: no service telemetry to check'}

    def fail(state, why, ptr):
        e = ev.add('METRIC', ptr, 'telemetry %s: %s' % (state, why))
        return {'gate': 'TELEMETRY_HEALTH', 'result': 'FAIL', 'reason': '%s: %s' % (state, why), 'evidence_ids': [e]}
    plane = ((view.raw.get('completeness') or {}).get('metrics') or {}).get('status')
    if plane == 'MISSING':
        return fail('MISSING', 'the view holds no metrics plane', '/completeness/metrics')
    last, last_i = None, None
    for i, name, lab, pts in view.series:
        if lab.get('service') != service or name == 'scrape_timestamp_seconds':
            continue
        xs = [a for a, _ in pts if a <= t + 1e-9]
        if xs and (last is None or xs[-1] > last):
            last, last_i = xs[-1], i
    if last is None:
        return fail('MISSING', 'no metric sample of %s at or before the cutoff %s' % (service, iso(t)), '/metrics')
    ptr = view.sample_ptr(last_i, t)
    if t - last > STALE_AFTER_S + 1e-6:
        return fail('STALE', 'the newest metric sample of %s is at %s, %.0f s before the cutoff (> %d s)' % (
            service, iso(last), t - last, STALE_AFTER_S), ptr)
    lf = view.latest_freshness(service, t)
    if view.fresh is not None and (lf is None or lf[1] != 'FRESH'):
        return fail('DEGRADED', 'the scrape-freshness record of %s at the cutoff is %s' % (
            service, 'missing' if lf is None else '%s at %s' % (lf[1], iso(lf[0]))), ptr)
    if view.fresh is not None and t - lf[0] > STALE_AFTER_S + 1e-6:
        return fail('DEGRADED', 'the scrape-freshness record of %s ends at %s, %.0f s before the cutoff (> %d s): '
                    'UNKNOWN at the cutoff' % (service, iso(lf[0]), t - lf[0], STALE_AFTER_S), ptr)
    ptrs = {e['evidence_id']: e['json_pointer'] for e in ev.items}
    stale = sorted(x for x in cited if (view.pointer_freshness(ptrs.get(x, '')) or (0, 0, 'FRESH'))[2] != 'FRESH')
    if stale:
        return {'gate': 'TELEMETRY_HEALTH', 'result': 'FAIL', 'evidence_ids': stale,
                'reason': 'DEGRADED: %d cited metric sample(s) carry a STALE or UNKNOWN scrape freshness' % len(stale)}
    return {'gate': 'TELEMETRY_HEALTH', 'result': 'PASS', 'evidence_ids': sorted(set(cited))[:6],
            'reason': 'the newest metric sample of %s is %.0f s before the cutoff%s' % (
                service, t - last, '' if view.fresh is None else ', scrape freshness FRESH')}


# ---------------------------------------------------------------------------------------------- deploy risk
def _cite(ev, kind, ptr, summary):
    for e in ev.items:
        if e['json_pointer'] == ptr and e['kind'] == kind and e['source_sha256'] == ev.view_sha:
            return e['evidence_id']
    return ev.add(kind, ptr, summary)


def deploy_risk(view, t, onset, workload, ev, unobserved=False):
    """Deploy risk of the leading workload: the riskiest rollout at or before t, by its timing relative to onset and
    whether it changed to a new image. A rollout in [onset - CHANGE_LOOKBACK_S, onset + BUCKET_S] precedes the onset:
    HIGH to a new image, MEDIUM when the image is not identified, LOW when it put an earlier image back; any other
    rollout is LOW; none is NONE; an unobserved Kubernetes plane is UNOBSERVED."""
    out = {'level': 'NONE', 'score': 0.0, 'basis': 'NONE', 'workload': workload, 'revision': None, 'image_id': None,
           'image_change': None, 'rollout_at': None, 'seconds_before_onset': None, 'evidence_ids': []}
    if workload is None or onset is None:
        return dict(out, reason='no localized incident: no workload whose rollouts could explain it')
    plane = ((view.raw.get('completeness') or {}).get('kubernetes') or {}).get('status')
    if unobserved or plane == 'MISSING':
        return dict(out, level='UNOBSERVED', reason='Kubernetes is not observed in the view: rollouts of %s are '
                    'unobservable (UNOBSERVED, not evidence of no rollout)' % workload)
    cands = []
    if view.has_rollouts:
        mine = sorted(((at, i, r) for i, at, r in view.rollouts_until(t) if r.get('workload') == workload),
                      key=lambda x: (x[0], x[2].get('revision') or 0))
        seen = set()
        for at, i, r in mine:
            img = r.get('image_id') or None
            change = 'UNIDENTIFIED' if img is None else ('EARLIER_IMAGE' if img in seen else 'NEW_IMAGE')
            if img:
                seen.add(img)
            cands.append((at, 'ROLLOUTS', '/kubernetes/rollouts/%d' % i, r.get('revision'), img, change))
        basis = 'ROLLOUTS'
    else:
        revs = [d.get('revision') for _, _, d in view.deployments_until(t) if d.get('workload') == workload
                and d.get('revision')]
        rev = max(revs) if revs else None
        for i, at, e in view.events_until(t):
            if e['reason'] == ROLLOUT_REASON and e.get('object_kind') == 'Deployment' and e.get('object_name') == workload:
                cands.append((at, 'EVENTS', '/kubernetes/events/%d' % i, rev, None, 'UNIDENTIFIED'))
        basis = 'EVENTS'
    if not cands:
        return dict(out, basis=basis, reason='no rollout of %s observed up to the cutoff (%s)' % (
            workload, 'kubernetes.rollouts' if basis == 'ROLLOUTS' else 'ScalingReplicaSet events'))

    def level(c):
        at, change = c[0], c[5]
        if onset - CHANGE_LOOKBACK_S - 1e-6 <= at <= onset + BUCKET_S + 1e-6:
            return {'NEW_IMAGE': 'HIGH', 'UNIDENTIFIED': 'MEDIUM'}.get(change, 'LOW')
        return 'LOW'
    best = max(cands, key=lambda c: (DEPLOY_RISK_RULE[level(c)], c[0]))
    at, b, ptr, rev, img, change = best
    lv = level(best)
    before = onset - at
    when = ('%.0f s before the onset' % before) if before >= 0 else ('%.0f s after the onset' % -before)
    what = {'NEW_IMAGE': 'to a new image %s' % img, 'EARLIER_IMAGE': 'back to an earlier image %s' % img,
            'UNIDENTIFIED': 'to an unidentified image'}[change]
    text = 'rollout of %s%s %s at %s, %s' % (workload, (' to revision %d' % rev) if rev else '', what, iso(at), when)
    e = _cite(ev, 'K8S_STATUS', ptr, text)
    reason = {'HIGH': 'a rollout to a new image shortly before the onset', 'MEDIUM': 'a rollout shortly before the '
              'onset; its image is not identified', 'LOW': 'the rollout does not precede the onset within %ds or '
              'restored an earlier image' % CHANGE_LOOKBACK_S}[lv]
    return dict(out, level=lv, score=DEPLOY_RISK_RULE[lv], basis=b, revision=rev if isinstance(rev, int) and rev >= 1
                else None, image_id=img, image_change=change, rollout_at=iso(at), seconds_before_onset=r6(before),
                reason='%s: %s' % (reason, text), evidence_ids=[e])


def rollout_gate(action, risk):
    """ROLLOUT for the action a decision would select (dict or None)."""
    if action is None or action['kind'] != 'rollback':
        return {'gate': 'ROLLOUT', 'result': 'NOT_APPLICABLE', 'evidence_ids': [],
                'reason': 'no rollback proposed: no rollout evidence needed'}
    if risk['level'] in ('HIGH', 'MEDIUM'):
        return {'gate': 'ROLLOUT', 'result': 'PASS', 'evidence_ids': list(risk['evidence_ids']),
                'reason': 'deploy risk %s: %s' % (risk['level'], risk['reason'])}
    return {'gate': 'ROLLOUT', 'result': 'FAIL', 'evidence_ids': list(risk['evidence_ids']),
            'reason': 'a rollback needs rollout evidence (deploy risk HIGH or MEDIUM); deploy risk is %s: %s' % (
                risk['level'], risk['reason'])}


# ---------------------------------------------------------------------------------------------- bundle
def top_signals(lead_why, ma, n=TOP_SIGNALS):
    """The leading hypothesis' strongest supporting factors, then the counted models with their own top features."""
    out = []
    for f, text, ids in sorted((w for w in lead_why if w[0] > 1 and w[2]), key=lambda w: (-w[0], w[1]))[:n]:
        out.append({'label': text, 'source': 'TELEMETRY', 'weight': r6(f), 'evidence_ids': sorted(set(ids)),
                    'stream_id': None, 'features': []})
    for row, s, eid in ma['healthy']:
        if eid is None:
            continue
        out.append({'label': '%s scores %s %s (%s)' % (row['source'], s['binding']['subject']['id'], row['verdict'],
                                                       '%s, counted' % row['level'] if row['counted'] else 'shadow'),
                    'source': 'MODEL', 'weight': row['weight'], 'evidence_ids': [eid], 'stream_id': row['source'],
                    'features': contracts.top_contributions(s, TOP_FEATURES)})
    return out


def expected_effect(action, leader, signals):
    if action is None:
        return {'action_id': None, 'kind': None, 'signals': [], 'effect': 'no action is recommended: no change to '
                'the world is expected from this decision'}
    if action['kind'] == 'escalate':
        return {'action_id': action['action_id'], 'kind': 'escalate', 'signals': [],
                'effect': 'a human takes over; the Brain expects no change to the world from an escalation'}
    sig = [s.describe() for s in signals][:4]
    return {'action_id': action['action_id'], 'kind': action['kind'], 'signals': sig,
            'effect': '%s %s addresses %s at %s; expected: %s back inside the baseline band' % (
                action['kind'], action['target'], leader['mechanism'], leader['suspected_component'],
                ', '.join(sig) if sig else 'the incident symptoms')}


def bundle(view, t, onset, conf, ma, gates, risk, top, effect, basis):
    return {'evidence_window': {'from': iso(view.t0), 'onset': iso(onset) if onset is not None else None, 'to': iso(t)},
            'top_signals': top, 'confidence': conf,
            'model_health': {'status': ma['status'], 'healthy': len(ma['healthy']), 'abstaining': ma['abstaining'],
                             'counted': ma['counted'], 'reason': ma['reason']},
            'authority': ma['authority'], 'action_basis': basis,
            'gates': gates, 'deploy_risk': risk, 'expected_effect': effect,
            'evaluation_window': {'from': iso(t), 'to': iso(t + HORIZON_S), 'rule': EVALUATION_RULE}}


def no_incident_bundle(view, t, value, scores, ev, auth):
    """The bundle of a decision with no incident: evidence-only confidence, no gate applies, no deploy risk."""
    ma = model_assessment(scores, ev, None, auth)
    ma['reason'] = 'no incident: no leading service for a model to corroborate'
    risk = deploy_risk(view, t, None, None, ev)
    gates = [model_gate(ma), telemetry_gate(view, t, None, (), ev), rollout_gate(None, risk)]
    return bundle(view, t, None, fused_confidence(value, ma), ma, gates, risk, [], expected_effect(None, None, ()),
                  dict(NO_BASIS))
