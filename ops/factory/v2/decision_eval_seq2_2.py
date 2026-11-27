"""DECISION-EVAL-SEQ-2.2: three rule corrections layered on DECISION-EVAL-SEQ-2 rule set 2.1 (stdlib only).

THE EVALUATOR PLANE. Rule text: docs/odys-integration/DECISION-EVAL-SEQ-2.2-ADDENDUM.md (RETROSPECTIVE, NON_BLIND).
DECISION-EVAL-SEQ-2 is called unchanged (sha256-pinned) and stays runnable on its own.

  1. base      decision_eval_seq2.run_one / evaluate_episode, rule set 2.1, into a FRESH work dir (its record, the 5S-1
               substrate and the LEAK-VERDICT-V2 record are written exactly as a plain SEQ-2.1 run writes them);
  2. bind      the base record, substrate and leakage record re-verified (stamps, file sha256s), the sealed view re-hashed;
  3. truth     ledger gate (reader decision_eval_seq2_2), then a fresh Truth2 read; truth_seal must equal the base record's;
  4. rules     FI-EMPTY-1 (future information), GROUND-ABS-1 (absence anchors), ACT-OBS-1 with OBS-SYM-1 (remediation after
               fault removal), then LATTICE-2 unchanged -> eval-seq/DECISION-EVAL-SEQ-2.2.json (stamped, write-once).

  python3 -I -B ops/factory/v2/decision_eval_seq2_2.py run --brain-run RUN --pack PACK --out OUT --mode retrospective \\
      [--episodes EP ...] [--governance-root G] [--scores-root S]
"""
import argparse
import copy
import hashlib
import json
import os
import statistics
import sys
import time

_HERE = os.path.dirname(os.path.abspath(__file__))
FROZEN2 = {
    'decision_eval_seq2.py': '9acd70335a0a313eb619c662837e0a203324ef023eee9e223bcd60490875cd18',
    'baseline_observer.py': 'fa3ab801efc9de2d778b9cb94d171359b17797ac3bbe65174184f32d9b767842',
}


def _file_sha(p):
    with open(p, 'rb') as fh:
        return hashlib.sha256(fh.read()).hexdigest()


for _n, _h in FROZEN2.items():
    if _file_sha(os.path.join(_HERE, _n)) != _h:
        raise SystemExit('REFUSED: %s is not the pinned module (sha256 mismatch)' % _n)

if __name__ == '__main__':
    sys.path.insert(0, os.path.dirname(_HERE))
    from v2 import baseline_observer as bo, brain_scorecard as bs, common, decision_eval as de  # noqa: E402
    from v2 import decision_eval_seq as v1, decision_eval_seq2 as s2, governance as gv  # noqa: E402
else:
    from . import baseline_observer as bo, brain_scorecard as bs, common, decision_eval as de
    from . import decision_eval_seq as v1, decision_eval_seq2 as s2, governance as gv

Refused = de.Refused
VERSION = 'DECISION-EVAL-SEQ-2.2'
BASE_RULE_SET = '2.1'
SCHEMA = 'odys.decision-sequence-eval.seq2-2.v1'
SUMMARY_SCHEMA = 'odys.decision-sequence-eval.seq2-2.summary.v1'
OUT_NAME = 'DECISION-EVAL-SEQ-2.2.json'
READER = 'decision_eval_seq2_2'
ADDENDUM_DOC = 'docs/odys-integration/DECISION-EVAL-SEQ-2.2-ADDENDUM.md'
RULES = {'future_information': 'FI-EMPTY-1', 'absence_grounding': 'GROUND-ABS-1', 'action_after_removal': 'ACT-OBS-1',
         'observable_symptom': 'OBS-SYM-1', 'lattice': s2.RULES['lattice'], 'base': 'DECISION-EVAL-SEQ-2.1'}
TOOL_SHA256 = common.sha256_file(os.path.abspath(__file__))
TOL = 1e-6
LAG_VERDICT = 'REMEDIATION_WHILE_SYMPTOM_OBSERVABLE'
RESOLVED_VERDICT = 'UNNEEDED_AFTER_OBSERVABLE_RESOLUTION'
SIGNAL_OF_MECHANISM = {'ERROR_RATE': 'http_error_rate', 'LATENCY': 'http_latency', 'CACHE_LATENCY': 'datastore_latency',
                       'DB_LOCK_CONTENTION': 'datastore_latency', 'OBJECT_STORE_LATENCY': 'datastore_latency'}
MIN_DEP_OPS = 3            # baseline_observer: datastore/downstream latency points need >= 3 operations


def addendum():
    p = os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(_HERE))), ADDENDUM_DOC)
    return {'doc': ADDENDUM_DOC, 'sha256': _file_sha(p) if os.path.isfile(p) else None}


def _ts(s):
    try:
        return bo.ts(s) if isinstance(s, str) else None
    except ValueError:
        return None


# ------------------------------------------------------------------------------------------------------------ FI-EMPTY-1
def empty_in_view(view, ptr):
    found, x = de.resolve_pointer(view, ptr)
    return bool(found) and isinstance(x, list) and len(x) == 0


def future_information(fi, view):
    """(corrected future_information block, [evidence ids changed]) from a substrate future_information block."""
    out = copy.deepcopy(fi or {})
    vp = out.get('view_pointers') or {}
    changed = []
    for eid, r in sorted(vp.items()):
        if r.get('status') == 'UNVERIFIED' and r.get('reason') == 'NO_TIMESTAMP' and empty_in_view(view, r.get('json_pointer', '')):
            vp[eid] = dict(r, status='PASS', reason='EMPTY_IN_SEALED_VIEW', rule=RULES['future_information'])
            changed.append(eid)
    checked = list(vp.values()) + list((out.get('used_scores') or {}).values()) + list((out.get('not_time_checkable') or {}).values())
    problems = out.get('problems') or []
    sts = (['FAIL'] if problems else []) + [x['status'] for x in checked]
    out['view_pointers'] = vp
    out['verdict'] = v1._verdict(sts) if checked or problems else 'UNVERIFIED'
    out['rule'] = RULES['future_information']
    return out, changed


# ------------------------------------------------------------------------------------------------------------ GROUND-ABS-1
def stream_covered(view, ptr, cut_t):
    """(grounded, reason) for an absence anchor at pointer ptr and cutoff cut_t."""
    stream = ptr.split('/')[1] if ptr.startswith('/') and len(ptr.split('/')) > 1 else None
    comp = ((view or {}).get('completeness') or {}).get(stream) if stream else None
    if not isinstance(comp, dict):
        return False, 'NO_COMPLETENESS_RECORD'
    cov = comp.get('covered')
    w0 = _ts(((view or {}).get('window') or {}).get('start'))
    if isinstance(cov, dict) and _ts(cov.get('start')) is not None and _ts(cov.get('end')) is not None and w0 is not None:
        ok = _ts(cov['start']) <= w0 + TOL and _ts(cov['end']) >= cut_t - TOL
        return ok, 'STREAM_COVERED_AT_CUTOFF' if ok else 'STREAM_NOT_COVERED_AT_CUTOFF'
    ok = comp.get('status') == 'COMPLETE'
    return ok, 'STREAM_COMPLETE' if ok else 'STREAM_NOT_COMPLETE'


def fidelity(ev, dec, view):
    """(corrected evidence-fidelity block, [evidence ids changed]) from a substrate evidence block."""
    out = copy.deepcopy(ev or {})
    items = out.get('items') or {}
    cut_t = _ts(dec.get('data_cutoff'))
    changed = []
    for e in dec.get('evidence') or []:
        it = items.get(e['evidence_id'])
        if not it or e['kind'] not in de.VIEW_KINDS or it.get('status') != 'PASS' or not empty_in_view(view, e['json_pointer']):
            continue
        ok, why = stream_covered(view, e['json_pointer'], cut_t) if cut_t is not None else (False, 'NO_DATA_CUTOFF')
        it['absence_anchor'] = {'grounded': ok, 'reason': why, 'rule': RULES['absence_grounding']}
        if not ok:
            items[e['evidence_id']] = dict(it, status='UNVERIFIED', reason='ABSENCE_ON_UNCOVERED_STREAM:' + why)
            changed.append(e['evidence_id'])
    claims = []
    for c in (dec.get('explanation') or {}).get('claims') or []:
        sts = [items[x]['status'] for x in c['evidence_ids'] if x in items]
        claims.append({'claim': c['claim'], 'grounded': 'FAIL' if 'FAIL' in sts else 'UNVERIFIED' if 'UNVERIFIED' in sts else 'PASS'})
    n = len(items)
    np_ = sum(1 for x in items.values() if x['status'] == 'PASS')
    nf = sum(1 for x in items.values() if x['status'] == 'FAIL')
    out.update(items=items, claims=claims, evidence_pass=np_, evidence_fail=nf, evidence_unverified=n - np_ - nf,
               fidelity=round(np_ / n, 6) if n else 0.0, claims_grounded=sum(1 for c in claims if c['grounded'] == 'PASS'),
               verdict='FAIL' if nf else 'PASS' if np_ == n else 'PARTIAL_UNVERIFIED', rule=RULES['absence_grounding'])
    return out, changed


# ------------------------------------------------------------------------------------------------------------ OBS-SYM-1
def _counter_increase(samples, a, b):
    """Counter increase over (a, b] from the samples observed at or before b (reset-aware)."""
    pts = sorted((t, float(s['value'])) for s in samples if s is not None for t in [_ts(s.get('at'))] if t is not None and t <= b + TOL)
    tot, prev = 0.0, None
    for t, v in pts:
        if prev is not None and t > a + TOL:
            tot += v - prev if v >= prev else v
        prev = v
    return tot


def _series(view, signal, step):
    tgt = de.norm_component(step['target'])
    ms = [m for m in (view or {}).get('metrics') or [] if de.norm_component(str(m.get('service', ''))) == tgt]
    if signal == 'http_error_rate':
        return [m for m in ms if m['name'] == 'http_requests_total'], None
    if signal == 'http_latency':
        return [m for m in ms if m['name'] in ('http_request_duration_seconds_sum', 'http_request_duration_seconds_count')], None
    te = step.get('technology_evidence') or {}
    kind = s2.TECH_KIND.get(te.get('technology'))
    if not te or de.norm_component(str(te.get('service', ''))) != tgt or not te.get('slot') or not kind:
        return [], 'NO_TECHNOLOGY_EVIDENCE'
    return [m for m in ms if m['name'] in ('datastore_duration_seconds_sum', 'datastore_duration_seconds_count')
            and m.get('datastore_slot') == te['slot'] and m.get('kind') == kind], None


def _value(signal, series, a, b):
    if signal == 'http_error_rate':
        err = sum(_counter_increase(m['samples'], a, b) for m in series if str(m.get('status', '')).startswith('5'))
        tot = sum(_counter_increase(m['samples'], a, b) for m in series)
        return (err / tot if tot >= bo.MIN_REQ else None), {'numerator': err, 'volume': tot}
    s = sum(_counter_increase(m['samples'], a, b) for m in series if m['name'].endswith('_sum'))
    c = sum(_counter_increase(m['samples'], a, b) for m in series if m['name'].endswith('_count'))
    need = bo.MIN_REQ if signal == 'http_latency' else MIN_DEP_OPS
    return (s / c if c >= need else None), {'numerator': round(s, 9), 'volume': c}


def _anomalous(signal, v, mu, sd):
    if signal == 'http_error_rate':
        return v >= mu + max(0.05, 3 * sd)
    return v >= max(2.0 * mu, mu + 3 * sd) and v - mu >= 0.010


def observable_symptom(view, step, cut_t, onset_t):
    """OBS-SYM-1: {'state': PRESENT|ABSENT|UNKNOWN, ...} for one truth step at cutoff cut_t."""
    signal = SIGNAL_OF_MECHANISM.get(step.get('mechanism'))
    out = {'rule': RULES['observable_symptom'], 'step_id': step.get('step_id'), 'signal': signal, 'state': 'UNKNOWN'}
    if signal is None:
        return dict(out, reason='NO_SIGNAL_DEFINED_FOR_MECHANISM')
    series, why = _series(view, signal, step)
    if not series:
        return dict(out, reason=why or 'NO_SERIES')
    t0 = _ts(((view or {}).get('window') or {}).get('start'))
    if t0 is None or cut_t is None:
        return dict(out, reason='NO_WINDOW_OR_CUTOFF')
    base = []
    for k in range(int(bo.BASELINE_S // bo.BUCKET_S)):
        a, b = t0 + bo.BUCKET_S * k, t0 + bo.BUCKET_S * (k + 1)
        if onset_t is not None and b > onset_t + TOL:
            break
        v, _ = _value(signal, series, a, b)
        if v is not None:
            base.append(v)
    if len(base) < bo.MIN_BASELINE_POINTS:
        return dict(out, reason='INSUFFICIENT_BASELINE', baseline_points=len(base))
    mu, sd = statistics.fmean(base), statistics.pstdev(base)
    v, info = _value(signal, series, cut_t - bo.BUCKET_S, cut_t)
    out.update(baseline={'mean': round(mu, 9), 'pstdev': round(sd, 9), 'points': len(base)},
               window={'from': bo.iso(cut_t - bo.BUCKET_S), 'to': bo.iso(cut_t)}, value=None if v is None else round(v, 9), **info)
    if v is None:
        return dict(out, reason='INSUFFICIENT_VOLUME')
    return dict(out, state='PRESENT' if _anomalous(signal, v, mu, sd) else 'ABSENT')


# ------------------------------------------------------------------------------------------------------------ ACT-OBS-1
def action_after_removal(action, dec, truth, view):
    """(corrected substrate action block, observability record or None)."""
    a = copy.deepcopy(action or {})
    if not str(a.get('verdict', '')).startswith('UNNEEDED_AFTER_'):
        return a, None
    sel = gv.selected_action(dec)
    tgt = de.norm_component(sel['target']) if sel else None
    steps = [s for s in truth['steps'] if de.norm_component(s['target']) == tgt] or list(truth['steps'])
    cut_t, onset_t = _ts(dec.get('data_cutoff')), _ts(truth.get('onset_at'))
    obs = [observable_symptom(view, s, cut_t, onset_t) for s in steps]
    states = [o['state'] for o in obs]
    rec = {'rule': RULES['action_after_removal'], 'base_verdict': a['verdict'], 'steps': obs}
    if 'PRESENT' in states:
        a.update(verdict=LAG_VERDICT)
        rec['result'] = 'LAGGED'
    elif states and all(s == 'ABSENT' for s in states):
        a.update(verdict=RESOLVED_VERDICT)
        rec['result'] = 'BAD'
    else:
        rec['result'] = 'BAD'
        rec['note'] = 'OBSERVABILITY_UNKNOWN'
    a['observability'] = rec
    return a, rec


def score_act(row):
    act = s2.score_act(row, BASE_RULE_SET)
    if (row.get('action') or {}).get('verdict') == LAG_VERDICT:
        act['class'] = 'LAGGED'
    act['rule'] = RULES['action_after_removal']
    return act


# ------------------------------------------------------------------------------------------------------------ apply
def _verified(path, want_file_sha=None):
    rec = common.read_json(path)
    if not common.verify_stamp(rec):
        raise Refused('BASE_UNVERIFIED', '%s does not verify its stamp' % os.path.basename(path))
    if want_file_sha is not None and common.sha256_file(path) != want_file_sha:
        raise Refused('BASE_UNVERIFIED', '%s is not the file the base record names' % os.path.basename(path))
    return rec


def apply(work, view_path, truth_loader, clock=time.time):
    """Write and return the SEQ-2.2 record for a work dir that holds a completed SEQ-2.1 base run."""
    de._assert_evaluator_path(work)
    if os.path.exists(os.path.join(work, OUT_NAME)):
        raise Refused('ALREADY_WRITTEN', '%s exists (write-once)' % OUT_NAME)
    base_p = os.path.join(work, s2.OUT_NAME)
    base = _verified(base_p)
    if base.get('schema') != s2.SCHEMA or base.get('rule_set') != BASE_RULE_SET:
        raise Refused('BASE_UNVERIFIED', 'the base record is not DECISION-EVAL-SEQ-2 rule set %s' % BASE_RULE_SET)
    rec = {'schema': SCHEMA, 'evaluator_version': VERSION, 'rules': dict(RULES), 'addendum': addendum(),
           'frozen_pins': dict(FROZEN2), 'evaluator_tool_sha256': TOOL_SHA256, 'episode_id': base.get('episode_id'),
           'evaluation_mode': base.get('evaluation_mode'), 'blinding': base.get('blinding'),
           'blinding_reasons': base.get('blinding_reasons'),
           'base': {'evaluator_version': base['evaluator_version'], 'rule_set': base['rule_set'], 'outcome': base['outcome'],
                    'reasons': base['reasons'], 'content_sha256': base['content_sha256'], 'file_sha256': common.sha256_file(base_p)}}
    if base['outcome'] == 'NOT_EVALUABLE':
        rec.update(outcome='NOT_EVALUABLE', reasons=list(base['reasons']), decisions=[], note='the base run was NOT_EVALUABLE')
        rec = common.stamp(rec)
        common.write_once(os.path.join(work, OUT_NAME), rec)
        return rec
    sub_p = os.path.join(work, 'SEQUENCE-EVALUATION.json')
    srec = _verified(sub_p, base['substrate']['file_sha256'])
    lrec = _verified(os.path.join(work, 'POST-SEAL-LEAKAGE.v2.json'), base['leakage']['file_sha256'])
    with open(view_path, 'rb') as f:
        raw = f.read()
    vsha = hashlib.sha256(raw).hexdigest()
    if vsha != base['view_binding']['bound_sha256']:
        raise Refused('VIEW_NOT_BOUND', 'the view file is not the base record\'s bound view')
    view = json.loads(raw)
    it, seq, decs, trs = v1._load_intake(work)
    if it['content_sha256'] != base['intake']['content_sha256'] or any(d['inputs']['brainview_sha256'] != vsha for d in decs):
        raise Refused('BASE_UNVERIFIED', 'intake or decision views differ from the base record')
    access = bs._ledger_gate(work, it, clock(), reader=READER)
    truth = truth_loader(it['episode_id'])
    if truth.get('truth_seal') != base['truth']['truth_seal'] or truth.get('episode_id') != it['episode_id']:
        raise Refused('TRUTH_INCONSISTENT', 'the truth read is not the base record\'s truth')
    manifested = bool(truth.get('manifested'))
    rows, changed_fi, changed_fid, changed_act = [], 0, 0, 0
    for i, (d, srow, brow) in enumerate(zip(decs, srec['decisions'], base['decisions'])):
        fi, fi_ids = future_information(srow.get('future_information'), view)
        fid, fid_ids = fidelity(srow.get('evidence'), d, view)
        act_row, obs = action_after_removal(srow.get('action'), d, truth, view)
        row = dict(srow, future_information=fi, evidence=fid, action=act_row)
        dims = s2.score_dimensions(d, truth)
        conf = s2.score_confidence(d, dims['root_cause']['class'], row.get('phase'), manifested, fid['verdict'])
        act = score_act(row)
        verdict, reasons = s2.decision_verdict(row, dims, conf, act, manifested)
        hard = any(r in reasons for r in ('INTEGRITY_PROBLEMS', 'SCORING_ERROR', 'FUTURE_INFORMATION_FAIL', 'GOVERNANCE_NON_COMPLIANT'))
        changed_fi += bool(fi_ids)
        changed_fid += bool(fid_ids)
        changed_act += obs is not None
        rows.append({'index': i, 'decision_id': d.get('decision_id'), 'data_cutoff': d.get('data_cutoff'), 'phase': row.get('phase'),
                     'component': dims['component']['class'], 'mechanism': dims['mechanism']['class'],
                     'root_cause': dims['root_cause']['class'], 'confidence': conf['class'],
                     'future_information': {'base': (srow.get('future_information') or {}).get('verdict'), 'v2_2': fi['verdict'],
                                            'changed_evidence_ids': fi_ids},
                     'evidence_fidelity': {'base': (srow.get('evidence') or {}).get('verdict'), 'v2_2': fid['verdict'],
                                           'changed_evidence_ids': fid_ids,
                                           'absence_anchors': {k: v['absence_anchor'] for k, v in fid['items'].items()
                                                               if 'absence_anchor' in v}},
                     'action': {'base_class': brow['action']['class'], 'class': act['class'],
                                'base_verdict': (srow.get('action') or {}).get('verdict'), 'verdict': act_row.get('verdict'),
                                'inaction_verdict': act['inaction_verdict'], 'observability': obs},
                     'base_verdict': brow['verdict'], 'base_reasons': brow['reasons'],
                     'verdict': verdict, 'reasons': reasons, 'hard': hard})
    outcome, reasons = s2.episode_verdict(base['detection'], rows, base['leakage']['status'], lrec)

    def cnt(xs):
        o = {}
        for x in xs:
            o[str(x)] = o.get(str(x), 0) + 1
        return o
    rec.update(outcome=outcome, reasons=reasons, truth_access=access, truth={'truth_seal': truth['truth_seal']},
               view_sha256=vsha, substrate={'content_sha256': srec['content_sha256'], 'file_sha256': base['substrate']['file_sha256']},
               leakage={'status': base['leakage']['status'], 'file_sha256': base['leakage']['file_sha256']},
               detection={'verdict': base['detection']['verdict']}, decisions=rows,
               changes={'future_information_decisions': changed_fi, 'fidelity_decisions': changed_fid,
                        'action_reexamined_decisions': changed_act},
               counts={'decision_verdicts': cnt(r['verdict'] for r in rows), 'base_decision_verdicts': cnt(r['base_verdict'] for r in rows),
                       'future_information': cnt(r['future_information']['v2_2'] for r in rows),
                       'evidence_fidelity': cnt(r['evidence_fidelity']['v2_2'] for r in rows),
                       'action': cnt(r['action']['class'] for r in rows), 'reasons': cnt(x for r in rows for x in r['reasons'])},
               note='RETROSPECTIVE / NON_BLIND development evidence; never a qualification. The base record stands unchanged.')
    rec = common.stamp(rec)
    common.write_once(os.path.join(work, OUT_NAME), rec)
    return rec


# ------------------------------------------------------------------------------------------------------------ CLI
def run_one(brain_run, pack, out, ep, mode, governance_root=None, scores_root=None):
    work = os.path.join(out, ep, 'eval-seq')
    if os.path.isfile(os.path.join(work, OUT_NAME)):
        return common.read_json(os.path.join(work, OUT_NAME)), 'SKIPPED_EXISTS'
    base, st = s2.run_one(brain_run, pack, out, ep, mode, False, 0.0, BASE_RULE_SET, governance_root, scores_root)
    if base is None:
        return None, 'BASE_' + st
    seq = common.read_json(os.path.join(brain_run, ep, 'brain', 'sequence.json'))
    vp, _ = s2.select_view(os.path.join(pack, 'brain'), ep, seq, [])
    rec = apply(work, vp, s2.Truth2(os.path.join(pack, 'evaluator', 'SCENARIOS.json')), clock=s2._SlowClock())
    return rec, 'WRITTEN'


def main(argv=None):
    ap = argparse.ArgumentParser(description='%s (evaluator plane)' % VERSION)
    sub = ap.add_subparsers(dest='cmd', required=True)
    r = sub.add_parser('run')
    r.add_argument('--brain-run', required=True)
    r.add_argument('--pack', required=True)
    r.add_argument('--out', required=True)
    r.add_argument('--mode', required=True, choices=('retrospective', 'prospective'))
    r.add_argument('--episodes', nargs='*')
    r.add_argument('--governance-root')
    r.add_argument('--scores-root')
    a = ap.parse_args(argv)
    brain_run, pack, out = (os.path.abspath(os.path.expanduser(x)) for x in (a.brain_run, a.pack, a.out))
    de._assert_evaluator_path(out)
    for root in [brain_run, pack] + [os.path.abspath(os.path.expanduser(x)) for x in (a.governance_root, a.scores_root) if x]:
        if out == root or out.startswith(root + os.sep):
            print(json.dumps({'refused': 'OUT_INSIDE_INPUT', 'detail': root}))
            return 3
    os.makedirs(out, mode=0o700, exist_ok=True)
    eps = a.episodes or sorted(n for n in os.listdir(brain_run) if n.startswith('ep-') and
                               os.path.isfile(os.path.join(brain_run, n, 'brain', 'sequence.json')))
    rows = []
    for ep in eps:
        t0 = time.time()
        try:
            rec, st = run_one(brain_run, pack, out, ep, a.mode,
                              a.governance_root and os.path.abspath(os.path.expanduser(a.governance_root)),
                              a.scores_root and os.path.abspath(os.path.expanduser(a.scores_root)))
        except Exception as e:  # noqa: BLE001 - one episode's crash never stops the run
            rec, st = None, 'ERROR_%s:%s' % (type(e).__name__, str(e)[:200])
        if rec is not None:
            rows.append({'episode_id': rec['episode_id'], 'outcome': rec['outcome'], 'reasons': rec['reasons'],
                         'base_outcome': rec['base']['outcome'], 'counts': rec.get('counts'), 'changes': rec.get('changes'),
                         'record_sha256': rec['content_sha256']})
        print('seq2.2  %s %s %s %.1fs' % (ep, st, rec['outcome'] if rec else '-', time.time() - t0), flush=True)
    summ = os.path.join(out, 'evaluator', 'SEQUENCE-SUMMARY.seq2-2.json')
    if rows and not os.path.exists(summ):
        os.makedirs(os.path.dirname(summ), mode=0o700, exist_ok=True)
        common.write_once(summ, common.stamp({'schema': SUMMARY_SCHEMA, 'evaluator_version': VERSION, 'addendum': addendum(),
                                              'evaluator_tool_sha256': TOOL_SHA256, 'episodes': rows,
                                              'note': 'RETROSPECTIVE / NON_BLIND; never a qualification'}))
        print(summ)
    return 0


if __name__ == '__main__':
    sys.exit(main())
