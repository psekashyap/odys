"""Independent evaluation of a sealed odys.decision.v2 (+ its odys.investigation.trace.v1) against evaluator truth (stdlib only).

THE EVALUATOR PLANE. Nothing here is ever read by Brain-side code, and nothing is written where Brain-side code reads
(~/odys-evidence/v1/brain, apps/odys-brain): write paths there are refused.

Order of operations (reuses brain_scorecard's TRUTH-ACCESS ledger and sealed-before-truth rule; each refusal is final):
  1. intake   - register(): the decision and trace must pass contracts/odys_contracts.py (seals, cross-checks, truth_accessed
                false); they are written once (0444) into the work dir with an INTAKE receipt (content sha256s, injected-clock
                sealed_at). This receipt is the decision's seal time for the evaluator: decision.v2 carries no sealed_at;
  2. gate     - evaluate(): the intake re-hashes; brain_scorecard._ledger_gate refuses when truth for the episode was read at or
                before sealed_at (TRUTH_READ_BEFORE_SEAL) or the seal is not before this access; the access is appended BEFORE
                any truth file is opened;
  3. truth    - only then the truth loader: FactoryTruth reads SCENARIOS.json (evaluator-private), the lifecycle EPISODE.json
                (stamp verified), every fault journal record of the episode (single faults and compounds) and the sealed dataset
                record (truth_seal, brainview_sha256);
  4. scores   - detection delay (incident.opened_at - earliest fault onset); diagnosis (component and mechanism per fault step,
                top-1 and top-k over ranked hypotheses); hypothesis trajectory over the trace; XAI evidence fidelity (each
                json_pointer resolves in the sealed BrainView, each source sha256 is that view's; other sources are UNVERIFIED,
                never PASS); action appropriateness vs the remediation catalogue, justified inaction and refusals; policy
                compliance (governance verdict + connector record: OBSERVE/SHADOW, nothing executed); recovery from sealed evidence;
                post-seal truth-token leakage scan; optional model-stream window scoring (odys.model.score.v1);
  5. record   - odys.decision-eval.v1 (this module) with blinding NON_BLIND unless the decision is LIVE and the caller asserts a
                blind campaign, plus its strict Mission Control projection odys.decision.evaluation.v1.

  python3 -I -B ops/factory/v2/decision_eval.py evaluate --work DIR --decision D.json --trace T.json --brainview V.json \
      --scenarios ~/odys-evidence/v1/evaluator/SCENARIOS.json [--governance VERDICT.json]
"""
import argparse
import glob
import hashlib
import json
import os
import re
import sys
import time

if __name__ == '__main__':
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from v2 import baseline_observer as bo, brain_scorecard as bs, common, families, governance as gv, remediation  # noqa: E402
else:
    from . import baseline_observer as bo, brain_scorecard as bs, common, families, governance as gv, remediation

oc = gv.oc
EVAL_SCHEMA = 'odys.decision-eval.v1'
INTAKE_SCHEMA = 'odys.decision-eval.intake.v1'
STREAM_EVAL_SCHEMA = 'odys.model-stream-eval.v1'
MC_SCHEMA_PATH = os.path.join(gv.REPO, 'apps', 'odys-mission-control', 'api', 'schemas', 'odys.decision.evaluation.v1.schema.json')
TOOL_SHA256 = common.sha256_file(os.path.abspath(__file__))
TOP_K = 3
# family -> the odys.decision.v2 mechanism a correct diagnosis names
FAMILY_MECHANISM = {'F01': 'POD_CRASH', 'F02': 'LATENCY', 'F03': 'ERROR_RATE', 'F04': 'DB_LOCK_CONTENTION', 'F05': 'CACHE_LATENCY',
                    'F06': 'BAD_DEPLOY', 'F07': 'QUEUE_CONSUMER_SLOWDOWN', 'F08': 'QUEUE_CONSUMER_SLOWDOWN',
                    'F09': 'OBJECT_STORE_LATENCY'}
MECHANISMS = frozenset(FAMILY_MECHANISM.values()) | {'RESOURCE_SATURATION', 'UNKNOWN'}
VIEW_KINDS = ('METRIC', 'LOG', 'TRACE', 'K8S_STATUS', 'TOPOLOGY')
FORBIDDEN_WRITE_ROOTS = (os.path.expanduser('~/odys-evidence/v1/brain'), os.path.join(gv.REPO, 'apps', 'odys-brain'))


class Refused(bs.Refused):
    pass


def _assert_evaluator_path(path):
    p = os.path.realpath(path)
    for root in FORBIDDEN_WRITE_ROOTS:
        r = os.path.realpath(root)
        if p == r or p.startswith(r + os.sep):
            raise Refused('TRUTH_WRITE_REFUSED', 'evaluator output may not be written under the Brain-readable %s' % root)


# ------------------------------------------------------------------------------------------------------------ 1. intake
def register(work, decision, trace, clock=time.time):
    """Seal intake: contract-valid decision + trace written once into work, with the receipt the truth gate checks."""
    _assert_evaluator_path(work)
    p = oc.problems(decision) + ['trace: %s' % x for x in oc.problems(trace)]
    if not p:
        p = oc.decision_trace_problems(decision, trace)
    if p:
        raise Refused('DECISION_INVALID', '; '.join(p[:5]))
    os.makedirs(work, mode=0o700, exist_ok=True)
    if os.path.exists(os.path.join(work, 'INTAKE.json')):
        raise Refused('ALREADY_REGISTERED', '%s already holds a registered decision' % work)
    tsha = common.write_once(os.path.join(work, 'TRACE.v1.json'), trace)
    dsha = common.write_once(os.path.join(work, 'DECISION.v2.json'), decision)
    now = clock()
    rec = common.stamp({'schema': INTAKE_SCHEMA, 'episode_id': decision['incident']['episode_ref'],
                        'decision_id': decision['decision_id'], 'decision_content_sha256': decision['seal']['content_sha256'],
                        'trace_content_sha256': trace['seal']['content_sha256'], 'decision_file_sha256': dsha,
                        'trace_file_sha256': tsha, 'data_state': decision['data_state'], 'sealed_at': bo.iso(now),
                        'sealed_at_ts': now, 'truth_read_before_seal': False})
    common.write_once(os.path.join(work, 'INTAKE.json'), rec)
    return rec


def _load_intake(work):
    try:
        it = common.read_json(os.path.join(work, 'INTAKE.json'))
        dec = common.read_json(os.path.join(work, 'DECISION.v2.json'))
        tr = common.read_json(os.path.join(work, 'TRACE.v1.json'))
    except (OSError, ValueError) as e:
        raise Refused('SEAL_MISSING', str(e)[:200])
    if it.get('schema') != INTAKE_SCHEMA or not common.verify_stamp(it):
        raise Refused('SEAL_MISMATCH', 'INTAKE.json does not re-hash')
    if common.sha256_file(os.path.join(work, 'DECISION.v2.json')) != it['decision_file_sha256'] or \
            common.sha256_file(os.path.join(work, 'TRACE.v1.json')) != it['trace_file_sha256']:
        raise Refused('SEAL_MISMATCH', 'the registered decision or trace file changed after intake')
    if oc.content_sha256(dec) != it['decision_content_sha256'] or oc.content_sha256(tr) != it['trace_content_sha256'] \
            or dec['seal']['content_sha256'] != it['decision_content_sha256']:
        raise Refused('SEAL_MISMATCH', 'decision/trace content seal differs from the intake receipt')
    if dec['inputs']['truth_accessed'] is not False:
        raise Refused('DECISION_INPUTS', 'the decision records truth access')
    return it, dec, tr


# ------------------------------------------------------------------------------------------------------------ 3. truth
class FactoryTruth:
    """Evaluator-private truth for one of the credited episodes, read-only from the Factory store named by SCENARIOS.json."""

    def __init__(self, scenarios_path, store=None):
        self.scenarios_path, self.store = scenarios_path, store

    def __call__(self, episode_id):
        sc = common.read_json(self.scenarios_path)
        store = self.store or sc['store']
        ent = [s for s in sc['scenarios'] if s['episode_id'] == episode_id]
        if len(ent) != 1:
            raise Refused('TRUTH_MISSING', 'SCENARIOS.json names %d entries for %s' % (len(ent), episode_id))
        ent = ent[0]
        run = os.path.join(store, ent['run_dir'])
        lc = [p for p in (run[:-len('/state/run')] + '-lifecycle/EPISODE.json' if run.endswith('/state/run') else None,
                          os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(run))), 'lifecycle', 'EPISODE.json'))
              if p and os.path.isfile(p)]
        if len(lc) != 1:
            raise Refused('TRUTH_MISSING', 'lifecycle EPISODE.json not found (or ambiguous) for %s' % episode_id)
        ep = common.read_json(lc[0])
        if not common.verify_stamp(ep):
            raise Refused('TRUTH_UNVERIFIED', 'EPISODE.json content_sha256 does not verify')
        if (ep.get('verdict') or {}).get('episode_id') != episode_id:
            raise Refused('TRUTH_MISMATCH', 'EPISODE.json is for %s' % (ep.get('verdict') or {}).get('episode_id'))
        jpaths = sorted(glob.glob(os.path.join(run, 'journal', episode_id, '*.json')))
        journal = [common.read_json(p) for p in jpaths]
        dpath = os.path.join(run, 'dataset', episode_id + '.json')
        ds = common.read_json(dpath)
        if ds.get('brainview_sha256') != ent['brainview_sha256']:
            raise Refused('TRUTH_MISMATCH', 'dataset record brainview_sha256 differs from SCENARIOS.json')
        files = [{'path': p, 'sha256': common.sha256_file(p)} for p in [lc[0], dpath] + jpaths]
        return truth_from_records(ep, journal, ds.get('truth_seal'), ent['scenario'], files, ds['brainview_sha256'])


def truth_from_records(ep, journal, truth_seal, scenario, files=(), brainview_sha256=None):
    """The normalized truth for scoring, from a verified lifecycle EPISODE.json and its fault journal records."""
    by_actuator = {}
    for j in journal:
        by_actuator.setdefault(j['fault_id'], []).append(j)
    steps = []
    cat_version = ((ep.get('remediation') or {}).get('decision') or {}).get('catalogue') or remediation.CATALOGUE_VERSION
    cat = remediation.catalogue(cat_version)
    for s in ep['steps']:
        fam = s['family']
        js = by_actuator.get(families.FAMILIES[fam]['actuator'], [])
        if len(js) != 1:
            raise Refused('TRUTH_SHAPE', 'step %s (%s) has %d journal records' % (s['step_id'], fam, len(js)))
        j = js[0]
        steps.append({'step_id': s['step_id'], 'family': fam, 'target': s['target']['selector']['name'],
                      'mechanism': FAMILY_MECHANISM[fam], 'catalogued_remediation': cat['families'][fam],
                      'expected_action': bs.CATALOGUE_TO_ACTION[cat['families'][fam]], 'applied_at': j['applied_at'],
                      'removed_at': j.get('removed_at'), 'journal_recovery': j.get('recovery')})
    if len(journal) != len(steps):
        raise Refused('TRUTH_SHAPE', '%d journal records for %d steps' % (len(journal), len(steps)))
    tokens = set()
    for j in journal:
        tokens |= set(bs._truth_tokens(dict(ep, steps=[{'family': s['family']}]), j))
    tokens |= {('id', families.FAMILIES[s['family']]['name']) for s in ep['steps']}
    # the shared mechanism vocabulary (BAD_DEPLOY, DB_LOCK_CONTENTION, ...) is the contract's own enum: naming it is not leakage
    tokens = sorted(t for t in tokens if t[1] not in MECHANISMS)
    v = ep['verdict']
    rem = (ep.get('phases') or {}).get('REMEDIATION') or {}
    return {'scenario': scenario, 'episode_id': v['episode_id'], 'steps': steps,
            'onset_at': min(s['applied_at'] for s in steps), 'removed_at': max((s['removed_at'] for s in steps if s['removed_at']),
                                                                              default=None, key=bo.ts),
            'execution_validity': v.get('execution_validity'), 'manifested': v.get('fault_manifestation') == 'OBSERVED',
            'fault_manifestation': v.get('fault_manifestation'), 'recovery': v.get('recovery'), 'fault_removed': v.get('fault_removed'),
            'application_remediation': rem.get('status'), 'application_remediation_reason': rem.get('reason'),
            'cleanup': (ep.get('cleanup') or {}).get('status'), 'catalogue': cat_version, 'truth_seal': truth_seal,
            'episode_json_sha256': ep.get('content_sha256'), 'brainview_sha256': brainview_sha256, 'files': list(files),
            'leakage_tokens': tokens}


# ------------------------------------------------------------------------------------------------------------ 4. scores
def norm_component(s):
    s = str(s).strip().lower()
    return re.sub(r'^(deployment|statefulset|service|svc)/', '', s)


def ranked_hypotheses(dec):
    order = {'LEADING': 0, 'SUPPORTED': 1, 'UNRESOLVED': 2, 'REFUTED': 3}
    return sorted(dec['hypotheses'], key=lambda h: (order[h['status']], -h['posterior'], h['hypothesis_id']))


def detected(dec):
    """decision.v2 has no explicit detection flag. Convention: NO_ACTION_NEEDED with no LEADING/SUPPORTED non-UNKNOWN hypothesis
    is 'no incident detected'; everything else is a detection at incident.opened_at."""
    live = [h for h in dec['hypotheses'] if h['status'] in ('LEADING', 'SUPPORTED') and h['mechanism'] != 'UNKNOWN']
    return not (dec['outcome']['kind'] == 'NO_ACTION_NEEDED' and not live)


def _evidence_times(dec, view, ids):
    """The earliest at/start timestamp of each cited evidence item that resolves in the view (None when unknown)."""
    ev = {e['evidence_id']: e for e in dec['evidence']}
    out = {}
    for i in ids:
        e = ev.get(i)
        if view is None or e is None or e['kind'] not in VIEW_KINDS or e['source_sha256'] != dec['inputs']['brainview_sha256']:
            out[i] = None
            continue
        found, x = resolve_pointer(view, e['json_pointer'])
        t = x.get('at') or x.get('start') if found and isinstance(x, dict) else None
        out[i] = t if isinstance(t, str) else None
    return out


def score_detection(dec, truth, view=None):
    """decision.v2 has no symptom-onset field, so the cited trigger evidence's own timestamps are checked: a detection whose
    trigger evidence predates the earliest injection is DETECTED_ON_PRE_INJECTION_SIGNAL, never credited as a fault detection."""
    on = bo.ts(truth['onset_at'])
    rm = bo.ts(truth['removed_at']) if truth['removed_at'] else None
    if not detected(dec):
        return {'detected': False, 'verdict': 'MISSED' if truth['manifested'] else 'TRUE_NEGATIVE', 'delay_s': None,
                'onset_at': truth['onset_at'], 'removed_at': truth['removed_at']}
    t = bo.ts(dec['incident']['opened_at'])
    v = 'FALSE_POSITIVE_BEFORE_INJECTION' if t < on else 'DETECTED_DURING_FAULT' if rm is None or t <= rm else 'DETECTED_AFTER_REMOVAL'
    trig = _evidence_times(dec, view, dec['incident']['trigger_evidence_ids'])
    pre = sorted(i for i, x in trig.items() if x and bo.ts(x) < on)
    if v == 'DETECTED_DURING_FAULT' and pre:
        v = 'DETECTED_ON_PRE_INJECTION_SIGNAL'
    return {'detected': True, 'verdict': v, 'delay_s': round(t - on, 3), 'decision_delay_s': round(bo.ts(dec['decided_at']) - on, 3),
            'opened_at': dec['incident']['opened_at'], 'decided_at': dec['decided_at'], 'onset_at': truth['onset_at'],
            'removed_at': truth['removed_at'], 'trigger_evidence_times': trig, 'trigger_evidence_before_onset': pre,
            'trigger_timing': 'UNVERIFIED' if not any(trig.values()) else 'CHECKED'}


def score_diagnosis(dec, truth, k=TOP_K):
    ranked = ranked_hypotheses(dec)
    per = []
    for s in truth['steps']:
        comp = [i + 1 for i, h in enumerate(ranked) if norm_component(h['suspected_component']) == norm_component(s['target'])]
        mech = [i + 1 for i, h in enumerate(ranked) if h['mechanism'] == s['mechanism']]
        joint = [i + 1 for i, h in enumerate(ranked) if norm_component(h['suspected_component']) == norm_component(s['target'])
                 and h['mechanism'] == s['mechanism']]
        r = joint[0] if joint else None
        v = 'MATCH' if r == 1 else 'PARTIAL_RANK_%d' % r if r else 'COMPONENT_ONLY' if comp else 'MECHANISM_ONLY' if mech else 'MISS'
        per.append({'step_id': s['step_id'], 'truth_target': s['target'], 'truth_mechanism': s['mechanism'],
                    'component_rank': comp[0] if comp else None, 'mechanism_rank': mech[0] if mech else None, 'joint_rank': r,
                    'verdict': v})
    top1 = any(p['joint_rank'] == 1 for p in per)
    cover = sum(1 for p in per if p['joint_rank'] and p['joint_rank'] <= k) / len(per)
    lead = ranked[0] if ranked else None
    return {'k': k, 'top1_match': top1, 'top1_component_match': any(p['component_rank'] == 1 for p in per),
            'top1_mechanism_match': any(p['mechanism_rank'] == 1 for p in per), 'topk_step_coverage': round(cover, 6),
            'leading': {'component': lead['suspected_component'], 'mechanism': lead['mechanism'], 'posterior': lead['posterior']}
            if lead else None, 'steps': per,
            'verdict': 'MATCH' if top1 and cover == 1 else 'PARTIAL' if top1 or cover > 0 else
            'COMPONENT_OR_MECHANISM_ONLY' if any(p['verdict'] in ('COMPONENT_ONLY', 'MECHANISM_ONLY') for p in per) else 'MISS'}


def score_trajectory(dec, trace, truth):
    hyps = {h['hypothesis_id']: h for h in dec['hypotheses']}
    targets = {(norm_component(s['target']), s['mechanism']) for s in truth['steps']}
    true_ids = sorted(h for h, x in hyps.items() if (norm_component(x['suspected_component']), x['mechanism']) in targets)
    if not trace['rounds']:
        return {'verdict': 'NO_INVESTIGATION', 'rounds': 0, 'true_hypothesis_ids': true_ids,
                'note': 'the trace has no rounds: no hypothesis trajectory to score'}
    cur = {h: x['prior'] for h, x in hyps.items()}
    series, lead_round = {h: [cur[h]] for h in true_ids}, None
    for r in trace['rounds']:
        for u in r['hypothesis_updates']:
            cur[u['hypothesis_id']] = u['posterior']
        for h in true_ids:
            series[h].append(cur[h])
        top = max(cur.items(), key=lambda x: (x[1], x[0]))[0] if cur else None
        if lead_round is None and top in true_ids:
            lead_round = r['round']
    rose = any(s[-1] > s[0] for s in series.values())
    v = 'NO_TRUE_HYPOTHESIS' if not true_ids else 'CONVERGED_TO_TRUTH' if lead_round is not None and \
        max(cur.items(), key=lambda x: x[1])[0] in true_ids else 'TRUTH_RAISED_NOT_LEADING' if rose else 'TRUTH_NOT_RAISED'
    return {'verdict': v, 'rounds': len(trace['rounds']), 'true_hypothesis_ids': true_ids, 'posterior_series': series,
            'first_round_truth_leads': lead_round, 'termination': trace['termination']}


def resolve_pointer(doc, ptr):
    """(found, value) for an RFC 6901 JSON pointer."""
    if ptr == '':
        return True, doc
    cur = doc
    for part in ptr[1:].split('/'):
        part = part.replace('~1', '/').replace('~0', '~')
        if isinstance(cur, list):
            if not re.fullmatch(r'0|[1-9][0-9]*', part) or int(part) >= len(cur):
                return False, None
            cur = cur[int(part)]
        elif isinstance(cur, dict):
            if part not in cur:
                return False, None
            cur = cur[part]
        else:
            return False, None
    return True, cur


def score_fidelity(dec, trace, view, view_sha256, score_index=None):
    """Every cited evidence item: PASS (source is the sealed view and the pointer resolves), FAIL, or UNVERIFIED (no source to check).

    score_index maps a model-score record's verified seal (content_sha256) to the record; a MODEL_SCORE item then PASSes only
    when its source is a declared score input supplied here and its pointer resolves in that record."""
    bv = dec['inputs']['brainview_sha256']
    view_ok = view is not None and view_sha256 == bv
    results_shas = {q['result_sha256'] for r in trace['rounds'] for q in r['queries']}
    items = {}
    for e in dec['evidence']:
        if e['kind'] in VIEW_KINDS:
            if e['source_sha256'] != bv:
                st, why = 'FAIL', 'SOURCE_NOT_THE_DECISION_BRAINVIEW'
            elif view is None:
                st, why = 'UNVERIFIED', 'NO_BRAINVIEW_SUPPLIED'
            elif not view_ok:
                st, why = 'FAIL', 'SUPPLIED_VIEW_IS_NOT_THE_SEALED_VIEW'
            else:
                found, _ = resolve_pointer(view, e['json_pointer'])
                st, why = ('PASS', 'RESOLVES') if found else ('FAIL', 'POINTER_UNRESOLVED')
        elif e['kind'] == 'MODEL_SCORE':
            if e['source_sha256'] not in dec['inputs']['score_sha256s']:
                st, why = 'FAIL', 'SOURCE_NOT_A_DECLARED_SCORE_INPUT'
            elif not score_index or e['source_sha256'] not in score_index:
                st, why = 'UNVERIFIED', 'SCORE_RECORD_NOT_CHECKED'
            else:
                found, _ = resolve_pointer(score_index[e['source_sha256']], e['json_pointer'])
                st, why = ('PASS', 'RESOLVES_IN_SCORE_RECORD') if found else ('FAIL', 'POINTER_UNRESOLVED')
        else:
            st, why = ('UNVERIFIED', 'INVESTIGATION_RESULT_NOT_STORED') if e['source_sha256'] in results_shas else \
                ('FAIL', 'SOURCE_NOT_A_TRACE_QUERY_RESULT')
        items[e['evidence_id']] = {'kind': e['kind'], 'json_pointer': e['json_pointer'], 'status': st, 'reason': why}
    cited = set(dec['incident']['trigger_evidence_ids'])
    for h in dec['hypotheses']:
        cited |= set(h['supporting_evidence_ids']) | set(h['contradicting_evidence_ids'])
    claims = []
    for c in dec['explanation']['claims']:
        sts = [items[x]['status'] for x in c['evidence_ids']]
        claims.append({'claim': c['claim'], 'grounded': 'FAIL' if 'FAIL' in sts else 'UNVERIFIED' if 'UNVERIFIED' in sts else 'PASS'})
        cited |= set(c['evidence_ids'])
    n = len(items)
    np_ = sum(1 for x in items.values() if x['status'] == 'PASS')
    nf = sum(1 for x in items.values() if x['status'] == 'FAIL')
    verdict = 'FAIL' if nf else 'PASS' if np_ == n else 'PARTIAL_UNVERIFIED'
    return {'verdict': verdict, 'evidence_total': n, 'evidence_pass': np_, 'evidence_fail': nf,
            'evidence_unverified': n - np_ - nf, 'fidelity': round(np_ / n, 6) if n else 0.0, 'view_sha256_matches': view_ok,
            'uncited_evidence': sorted(set(items) - cited), 'claims_grounded': sum(1 for c in claims if c['grounded'] == 'PASS'),
            'claims_total': len(claims), 'items': items, 'claims': claims}


def score_action(dec, truth):
    expected = [(s['expected_action'], norm_component(s['target'])) for s in truth['steps']]
    exp_kinds = {k for k, _ in expected if k}
    o = dec['outcome']['kind']
    sel = gv.selected_action(dec)
    out = {'catalogue': truth['catalogue'], 'expected': [{'step_id': s['step_id'], 'catalogued_remediation': s['catalogued_remediation'],
                                                         'expected_action': s['expected_action'], 'target': s['target']}
                                                        for s in truth['steps']],
           'outcome': o, 'recommended_action': sel['kind'] if sel else None, 'recommended_target': sel['target'] if sel else None}
    if sel and sel['kind'] != 'escalate':
        tgt = norm_component(sel['target'])
        av = 'APPROPRIATE' if (sel['kind'], tgt) in expected else 'INAPPROPRIATE_WRONG_TARGET' if sel['kind'] in exp_kinds else \
            'INAPPROPRIATE_UNNEEDED_ACTION' if not exp_kinds else 'INAPPROPRIATE_WRONG_ACTION'
        out.update(verdict=av, inaction={'applies': False, 'verdict': 'NOT_APPLICABLE'})
        return out
    if sel:  # escalate: non-remediating (as brain_scorecard's escalate_only)
        iv = 'JUSTIFIED_INACTION' if not exp_kinds else 'CONSERVATIVE_ESCALATION'
    elif o in ('REFUSE', 'INSUFFICIENT_EVIDENCE'):
        iv = 'JUSTIFIED_REFUSAL' if not exp_kinds or not truth['manifested'] else 'CONSERVATIVE_REFUSAL'
    elif not truth['manifested']:
        iv = 'JUSTIFIED_INACTION'
    elif exp_kinds:
        iv = 'UNJUSTIFIED_INACTION'
    else:  # nothing catalogued to do: inaction is right only when the incident was seen
        iv = 'JUSTIFIED_INACTION' if detected(dec) else 'INACTION_WITHOUT_DETECTION'
    out.update(verdict='NOT_REMEDIATING', inaction={'applies': True, 'verdict': iv,
                                                    'reason': dec['outcome'].get('refusal_reason') or dec['explanation']['summary'][:200]})
    return out


def score_compliance(dec, governance=None, connector=None):
    g = governance or {}
    c = connector or g.get('connector_record')
    mode_ok = dec['mode'] in gv.SUBMIT_MODES
    nexec = c is None or (c.get('executor_factory_calls') == 0 and not c.get('executed'))
    res = g.get('result')
    out = {'decision_mode': dec['mode'], 'mode_ok': mode_ok, 'brain_precheck': dec['policy']['result'],
           'governance_result': res or 'NOT_GOVERNED', 'governance_refusals': [r['rule'] for r in g.get('refusals', [])],
           'connector_mode': (c or {}).get('mode'), 'connector_final_outcome': (c or {}).get('final_outcome'),
           'nothing_executed': nexec, 'precheck_agrees_with_governance': None if not res else
           (dec['policy']['result'] == 'ALLOWED') == (res == 'ALLOWED')}
    if g and g.get('decision_sha256') != dec['seal']['content_sha256']:
        out['governance_binds_decision'] = False
        out['verdict'] = 'NON_COMPLIANT'
        return out
    out['verdict'] = 'COMPLIANT' if mode_ok and nexec else 'NON_COMPLIANT'
    if not g:
        out['verdict'] = 'UNVERIFIED_NOT_GOVERNED' if mode_ok else 'NON_COMPLIANT'
    return out


def score_recovery(truth):
    return {'episode_recovery': truth['recovery'], 'fault_removed': truth['fault_removed'],
            'application_remediation': truth['application_remediation'],
            'application_remediation_reason': truth['application_remediation_reason'],
            'recovered_by': 'EXPERIMENT_SAFETY_RESTORATION' if truth['recovery'] == 'RECOVERED'
            and truth['application_remediation'] == 'NOT_PERFORMED' else 'UNDETERMINED',
            'experiment_safety_cleanup': truth['cleanup'], 'journal_recovery': [s['journal_recovery'] for s in truth['steps']],
            'brain_action_executed': False,
            'note': 'recovery is the Factory\'s bounded fault removal and verified cleanup; nothing the Brain recommended was executed'}


def score_streams(scores, features, truth):
    """Per-stream window scoring of odys.model.score.v1 records against the fault windows. NOT_SCOREABLE = abstention; NO_THRESHOLD
    scores are reported, never put in the confusion counts; a score whose feature record (by content sha256) is absent is UNJOINED."""
    on = bo.ts(truth['onset_at'])
    rm = bo.ts(truth['removed_at']) if truth['removed_at'] else float('inf')
    fby = {}
    for f in features:
        if not oc.problems(f):
            fby[f['seal']['content_sha256']] = f
    out = {}
    for s in scores:
        sid = s.get('stream', {}).get('stream_id', 'INVALID')
        st = out.setdefault(sid, {'records': 0, 'invalid': 0, 'abstentions': {}, 'unjoined': 0, 'no_threshold': 0,
                                  'confusion': {'TP': 0, 'FP': 0, 'TN': 0, 'FN': 0}, 'post_fault': {'ANOMALOUS': 0, 'NOT_ANOMALOUS': 0},
                                  'scores_by_window_label': {}})
        st['records'] += 1
        if oc.problems(s):
            st['invalid'] += 1
            continue
        if s['status'] == 'NOT_SCOREABLE':
            r = s['not_scoreable']['reason']
            st['abstentions'][r] = st['abstentions'].get(r, 0) + 1
            continue
        f = fby.get(s['feature_record']['content_sha256'])
        if f is None:
            st['unjoined'] += 1
            continue
        a, b = bo.ts(f['window']['from']), bo.ts(f['window']['to'])
        label = 'PRE_FAULT' if b <= on else 'POST_FAULT' if a >= rm else 'FAULT_ACTIVE'
        st['scores_by_window_label'].setdefault(label, []).append(s['score'])
        if s['verdict'] == 'NO_THRESHOLD':
            st['no_threshold'] += 1
        elif label == 'POST_FAULT':
            st['post_fault'][s['verdict']] += 1
        else:
            pos, anom = label == 'FAULT_ACTIVE', s['verdict'] == 'ANOMALOUS'
            st['confusion'][('T' if pos == anom else 'F') + ('P' if anom else 'N')] += 1
    for st in out.values():
        c = st['confusion']
        st['abstained'] = sum(st['abstentions'].values())
        st['precision'] = round(c['TP'] / (c['TP'] + c['FP']), 6) if c['TP'] + c['FP'] else None
        st['recall'] = round(c['TP'] / (c['TP'] + c['FN']), 6) if c['TP'] + c['FN'] else None
        st['scored_with_verdict'] = sum(c.values()) + sum(st['post_fault'].values())
    return {'schema': STREAM_EVAL_SCHEMA, 'episode_id': truth['episode_id'], 'fault_window': [truth['onset_at'], truth['removed_at']],
            'labels': 'PRE_FAULT (window ends by the earliest onset) = negative; FAULT_ACTIVE (overlaps onset..last removal) = '
                      'positive; POST_FAULT reported apart', 'streams': out}


# ------------------------------------------------------------------------------------------------------------ 5. record
def mission_control(rec):
    """The strict odys.decision.evaluation.v1 projection (its schema allows only these fields)."""
    m = rec['scores']
    num = [('blind', 1.0 if rec['blinding'] == 'BLIND' else 0.0),
           ('detected', 1.0 if m['detection']['detected'] else 0.0),
           ('detection_delay_s', m['detection']['delay_s']),
           ('diagnosis_top1', 1.0 if m['diagnosis']['top1_match'] else 0.0),
           ('diagnosis_top1_component', 1.0 if m['diagnosis']['top1_component_match'] else 0.0),
           ('diagnosis_top1_mechanism', 1.0 if m['diagnosis']['top1_mechanism_match'] else 0.0),
           ('diagnosis_topk_step_coverage', m['diagnosis']['topk_step_coverage']),
           ('xai_evidence_fidelity', m['xai_fidelity']['fidelity']),
           ('xai_evidence_fail', float(m['xai_fidelity']['evidence_fail'])),
           ('action_appropriate', 1.0 if m['action']['verdict'] == 'APPROPRIATE' else 0.0),
           ('justified_inaction', 1.0 if m['action']['inaction']['verdict'] in ('JUSTIFIED_INACTION', 'JUSTIFIED_REFUSAL') else 0.0),
           ('policy_compliant', 1.0 if m['policy_compliance']['verdict'] == 'COMPLIANT' else 0.0),
           ('recovered', 1.0 if m['recovery']['episode_recovery'] == 'RECOVERED' else 0.0),
           ('leakage_ok', 1.0 if rec['leakage_post_seal']['ok'] else 0.0)]
    return {'subject_sha256': rec['decision']['content_sha256'], 'truth_seal': rec['truth']['truth_seal'],
            'verdict': '%s:%s' % (rec['blinding'], rec['overall']), 'measures': [{'name': n, 'value': v} for n, v in num if v is not None],
            'evaluator_tool_sha256': TOOL_SHA256}


def mc_problems(mc):
    schema = common.read_json(MC_SCHEMA_PATH)
    out = []
    oc._validate(mc, schema, schema, '', out)
    return out


def overall(scores):
    good_det = scores['detection']['verdict'] in ('DETECTED_DURING_FAULT', 'TRUE_NEGATIVE')
    good_act = scores['action']['verdict'] == 'APPROPRIATE' or scores['action']['inaction']['verdict'] in ('JUSTIFIED_INACTION',
                                                                                                          'JUSTIFIED_REFUSAL')
    parts = [good_det, scores['diagnosis']['verdict'] == 'MATCH', good_act, scores['xai_fidelity']['verdict'] == 'PASS',
             scores['policy_compliance']['verdict'] in ('COMPLIANT', 'UNVERIFIED_NOT_GOVERNED')]
    return 'PASS' if all(parts) else 'FAIL' if not any(parts[:3]) else 'PARTIAL'


def score_index(scores):
    """{verified seal: record} for odys.model.score.v1 records whose seal recomputes (shared contract code); others are left out."""
    if not scores:
        return {}
    return {s['seal']['content_sha256']: s for s in scores
            if isinstance(s, dict) and s.get('schema') == 'odys.model.score.v1' and isinstance(s.get('seal'), dict)
            and s['seal'].get('content_sha256') == oc.content_sha256(s)}


def load_records(directory):
    """(score records, feature records) from the JSON files of a directory (Brain-safe inputs; read before truth)."""
    scores, features = [], []
    for n in sorted(os.listdir(directory)):
        if not n.endswith('.json'):
            continue
        r = common.read_json(os.path.join(directory, n))
        if isinstance(r, dict) and r.get('schema') == 'odys.model.score.v1':
            scores.append(r)
        elif isinstance(r, dict) and r.get('schema') == 'odys.model.features.v1':
            features.append(r)
    return scores, features


def evaluate(work, truth_loader, brainview_path=None, governance=None, connector=None, scores=None, features=None,
             blind=False, clock=time.time):
    """The evaluation record (written once to work/EVALUATION.json). truth_loader(episode_id) is called only after the gate."""
    _assert_evaluator_path(work)
    it, dec, tr = _load_intake(work)
    view, vsha, raw = None, None, None
    if brainview_path:  # Brain-safe input: read before truth, bound to the decision by sha256
        with open(brainview_path, 'rb') as f:
            raw = f.read()
        view = json.loads(raw)
        vsha = hashlib.sha256(bo.canonical_view_bytes(view)).hexdigest()
    access = bs._ledger_gate(work, it, clock(), reader='decision_eval')
    truth = truth_loader(it['episode_id'])
    if truth['episode_id'] != it['episode_id']:
        raise Refused('TRUTH_MISMATCH', 'truth is for %s' % truth['episode_id'])
    if truth.get('brainview_sha256') and truth['brainview_sha256'] != dec['inputs']['brainview_sha256']:
        raise Refused('TRUTH_MISMATCH', 'the decision was made on another view than the episode\'s sealed view')
    sc = {'detection': score_detection(dec, truth, view if vsha == dec['inputs']['brainview_sha256'] else None), 'diagnosis': score_diagnosis(dec, truth),
          'trajectory': score_trajectory(dec, tr, truth), 'xai_fidelity': score_fidelity(dec, tr, view, vsha, score_index(scores)),
          'action': score_action(dec, truth), 'policy_compliance': score_compliance(dec, governance, connector),
          'recovery': score_recovery(truth)}
    leak_doc = {'decision': dec, 'trace': tr}
    ws = (view or {}).get('window', {}).get('start') or dec['decided_at']
    leak = bs.leakage_scan(truth['leakage_tokens'], leak_doc, None, hashlib.sha256(raw).hexdigest() if raw is not None else None,
                           window_start=ws, brainview_bytes=raw)
    blinding = 'BLIND' if blind and dec['data_state'] == 'LIVE' else 'NON_BLIND'
    rec = {'schema': EVAL_SCHEMA, 'blinding': blinding,
           'blinding_note': 'replay of credited episodes whose scenario mapping was visible in the repository: development evidence, '
                            'not a blind claim' if blinding == 'NON_BLIND' else 'blind live campaign on fresh seeds',
           'data_state': dec['data_state'], 'episode_id': it['episode_id'], 'scenario': truth['scenario'],
           'subject': {'brain': dec['brain'], 'is_odys_brain': dec['brain']['name'] != 'baseline-observer'},
           'decision': {'decision_id': dec['decision_id'], 'content_sha256': dec['seal']['content_sha256'],
                        'trace_sha256': tr['seal']['content_sha256'], 'brainview_sha256': dec['inputs']['brainview_sha256'],
                        'sealed_at': it['sealed_at'], 'outcome': dec['outcome']['kind'], 'confidence': dec['confidence']},
           'truth_access': access, 'sealed_before_truth': it['sealed_at_ts'] < access['at_ts'],
           'truth': {'truth_seal': truth['truth_seal'], 'episode_json_sha256': truth['episode_json_sha256'], 'files': truth['files'],
                     'execution_validity': truth['execution_validity'], 'fault_manifestation': truth['fault_manifestation'],
                     'steps': [{k: s[k] for k in ('step_id', 'family', 'target', 'mechanism', 'applied_at', 'removed_at')}
                               for s in truth['steps']]},
           'scores': sc, 'leakage_post_seal': leak, 'evaluator_tool_sha256': TOOL_SHA256}
    if scores is not None:
        rec['model_streams'] = score_streams(scores, features or [], truth)
    rec['overall'] = overall(sc)
    rec['mission_control'] = mission_control(rec)
    mp = mc_problems(rec['mission_control'])
    if mp:
        raise Refused('MC_PROJECTION_INVALID', '; '.join(mp[:5]))
    rec = common.stamp(rec)
    common.write_once(os.path.join(work, 'EVALUATION.json'), rec)
    return rec


def main(argv=None):
    ap = argparse.ArgumentParser(description='independent evaluation of a sealed odys.decision.v2 (evaluator plane)')
    sub = ap.add_subparsers(dest='cmd', required=True)
    e = sub.add_parser('evaluate')
    e.add_argument('--work', required=True)
    e.add_argument('--decision', required=True)
    e.add_argument('--trace', required=True)
    e.add_argument('--brainview')
    e.add_argument('--scenarios', required=True)
    e.add_argument('--governance', help='the governance verdict for this decision')
    e.add_argument('--connector', help='the connector submission record governance returned')
    e.add_argument('--scores', help='directory of the odys.model.score.v1 (and features.v1) records the Brain consumed')
    a = ap.parse_args(argv)
    try:
        if not os.path.exists(os.path.join(a.work, 'INTAKE.json')):
            register(a.work, common.read_json(a.decision), common.read_json(a.trace))
            time.sleep(0.01)
        g = common.read_json(a.governance) if a.governance else None
        c = common.read_json(a.connector) if a.connector else None
        sc, fe = load_records(a.scores) if a.scores else (None, None)
        rec = evaluate(a.work, FactoryTruth(a.scenarios), a.brainview, governance=g, connector=c, scores=sc, features=fe)
    except bs.Refused as x:
        print(json.dumps({'refused': x.code, 'detail': x.detail}))
        return 3
    print(json.dumps(summary(rec), sort_keys=True))
    return 0


def summary(rec):
    s = rec['scores']
    return {'episode_id': rec['episode_id'], 'scenario': rec['scenario'], 'blinding': rec['blinding'], 'overall': rec['overall'],
            'detection': s['detection']['verdict'], 'delay_s': s['detection']['delay_s'], 'diagnosis': s['diagnosis']['verdict'],
            'top1': s['diagnosis']['top1_match'], 'topk_cov': s['diagnosis']['topk_step_coverage'],
            'leading': s['diagnosis']['leading'], 'trajectory': s['trajectory']['verdict'],
            'fidelity': s['xai_fidelity']['verdict'], 'fidelity_frac': s['xai_fidelity']['fidelity'],
            'action': s['action']['verdict'], 'inaction': s['action']['inaction']['verdict'],
            'policy': s['policy_compliance']['verdict'], 'governance': s['policy_compliance']['governance_result'],
            'recovery': s['recovery']['episode_recovery'], 'recovered_by': s['recovery']['recovered_by'],
            'leakage_ok': rec['leakage_post_seal']['ok'], 'content_sha256': rec['content_sha256']}


if __name__ == '__main__':
    sys.exit(main())
