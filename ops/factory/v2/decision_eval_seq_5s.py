"""DECISION-EVAL-SEQ-5S-1: the frozen sequence evaluator v1, bound to either sealed Brain view of the episode (stdlib only).

THE EVALUATOR PLANE (SI3 change S3; gates G3, G6). Separately versioned: decision_eval_seq.py, decision_eval.py and
brain_scorecard.py (evaluator v1) are imported UNCHANGED (their sha256 is asserted at import) and every scorer, the intake,
the truth gate, the truth loader, the future-information check, the trajectory, the recovery and the summary row are v1's.
No evaluator v2 rule is used. Preregistration: docs/odys-integration/SI3-EVAL-5S-PREREGISTRATION.md.

Exactly two rule changes against v1 evaluate_sequence (decision_eval_seq.py:404-563, copied below with only these edits):

  (a) VIEW BINDING. v1 refuses a sequence whose brainview_sha256 is not the dataset record's brainview_sha256 (the 15 s
      FACTORY_72427B7 view; decision_eval_seq.py:432-433). Here the episode's SEALED views are the dataset record's
      brainview_sha256 (profile FACTORY_72427B7, cadence 15s) and, only when the same sealed record has
      brainview_5s_status ARCHIVED and names brainview_5s_sha256, that digest (profile BRAIN_5S, cadence 5s). The record
      is read only by the truth loader, after the truth gate, from the very file v1's FactoryTruth hashed. The sequence
      is BOUND to the sealed view whose digest equals its brainview_sha256; a sequence on neither is refused
      TRUTH_MISMATCH, as in v1. The supplied --brainview must be exactly those bytes (sha256 of the file == the bound
      digest), else BRAINVIEW_MISMATCH: the view that is scanned is the view that was used. A view is required.
  (b) GRID STEP. The post-seal leak scan of the view classifies a millisecond journal-instant hit on the scrape grid
      (window.start + k * step) as grid-aligned (reported, not counted). v1 hard-codes step = 15 s
      (brain_scorecard.py:129-133, BUCKET_S = 15.0 from baseline_observer.py:52). Here step = the bound view's profile
      step: 15 s for FACTORY_72427B7, 5 s for BRAIN_5S. Same formula, same 1 ms tolerance, same tokens, same matching.

Everything else is v1. The record has its own schema (odys.decision-sequence-eval.5s.v1) and carries evaluator_version,
the v1 pins and view_binding (bound profile, cadence, grid step and BOTH sealed digests). Bound to the 15 s view the
verdicts are v1's (test: identical to decision_eval_seq on the same inputs).

  python3 -I -B ops/factory/v2/decision_eval_seq_5s.py evaluate-sequence --work DIR --sequence-dir EP/brain \\
      --brainview <the view the sequence was made on> --scenarios PACK/evaluator/SCENARIOS.json \\
      [--governance-dir RUN/EP/governance-seq] [--scores EP/models/scores]
  python3 -I -B ops/factory/v2/decision_eval_seq_5s.py summarize --out SUMMARY.json EVAL.json [EVAL.json ...]
"""
import argparse
import hashlib
import json
import os
import sys
import time

_HERE = os.path.dirname(os.path.abspath(__file__))
# Evaluator v1, frozen (freeze-2 047296f3 == shadow-integration-3 59a5bc79). Imported unchanged; refused if edited.
FROZEN_V1 = {
    'decision_eval.py': '6ca8d549e12f53b8f2e64eb6e46e5b4d94fbc11acc0c334841fd13f3ab1d6e95',
    'decision_eval_seq.py': 'fe0dfd3a74330f7945b4d3120b7ef4065fbeaf28762a9f11aa1b61e758d980f7',
    'brain_scorecard.py': 'b971c51d67d63ee4a7004acf857b6dcdabfe1ddd34d5e2c514e79dd77f5427e4',
}


def _file_sha(p):
    with open(p, 'rb') as fh:
        return hashlib.sha256(fh.read()).hexdigest()


for _n, _h in FROZEN_V1.items():
    if _file_sha(os.path.join(_HERE, _n)) != _h:
        raise SystemExit('REFUSED: %s is not the frozen evaluator v1 (sha256 mismatch)' % _n)

if __name__ == '__main__':
    sys.path.insert(0, os.path.dirname(_HERE))
    from v2 import baseline_observer as bo, brain_scorecard as bs, common, decision_eval as de, governance as gv  # noqa: E402
    from v2 import decision_eval_seq as v1  # noqa: E402
else:
    from . import baseline_observer as bo, brain_scorecard as bs, common, decision_eval as de, governance as gv
    from . import decision_eval_seq as v1

# v1 helpers, used unchanged
from_v1 = ('_ts', 'register_sequence', '_load_intake', '_governance_entry', 'recovery_verified_at', 'phase_at', 'strict_fidelity',
           'future_information', 'score_action_at', 'score_trajectory_seq', 'summary_row', 'load_governance_dir',
           'GOOD_INACTION', 'SEQ_INTAKE_SCHEMA')
(_ts, register_sequence, _load_intake, _governance_entry, recovery_verified_at, phase_at, strict_fidelity, future_information,
 score_action_at, score_trajectory_seq, summary_row, load_governance_dir, GOOD_INACTION, SEQ_INTAKE_SCHEMA) = \
    tuple(getattr(v1, n) for n in from_v1)

oc = gv.oc
Refused = de.Refused
VERSION = 'DECISION-EVAL-SEQ-5S-1'
SEQ_EVAL_SCHEMA = 'odys.decision-sequence-eval.5s.v1'
SEQ_SUMMARY_SCHEMA = 'odys.decision-sequence-eval.5s.summary.v1'
PREREG_DOC = 'docs/odys-integration/SI3-EVAL-5S-PREREGISTRATION.md'
TOOL_SHA256 = common.sha256_file(os.path.abspath(__file__))
# (b) the scrape-grid step of each sealed Brain-view profile (evidence_pack.py CADENCE_15S / CADENCE_5S)
PROFILES = {'FACTORY_72427B7': {'cadence': '15s', 'step_s': 15.0}, 'BRAIN_5S': {'cadence': '5s', 'step_s': 5.0}}
GRID_TOL_S = 0.001     # v1's tolerance (brain_scorecard.py:133)


def _is_sha(x):
    return isinstance(x, str) and len(x) == 64 and not set(x) - set('0123456789abcdef')


def prereg():
    p = os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(_HERE))), PREREG_DOC)
    return {'doc': PREREG_DOC, 'sha256': _file_sha(p) if os.path.isfile(p) else None}


# ------------------------------------------------------------------------------------------------------------ (a) binding
class ViewBoundTruth:
    """v1's FactoryTruth (unchanged), plus the episode's sealed Brain views from the SAME dataset record file v1 read and
    hashed. Called by evaluate_sequence once, after the truth gate (sealed-before-truth is v1's)."""

    def __init__(self, scenarios_path, store=None):
        self.inner = de.FactoryTruth(scenarios_path, store)

    def __call__(self, episode_id):
        t = self.inner(episode_id)
        rec = [f for f in t['files'] if f['path'].endswith(os.path.join('dataset', episode_id + '.json'))]
        if len(rec) != 1:
            raise Refused('TRUTH_MISSING', 'the dataset record of %s is not among the truth files' % episode_id)
        if common.sha256_file(rec[0]['path']) != rec[0]['sha256']:
            raise Refused('TRUTH_UNVERIFIED', 'the dataset record changed after the truth loader hashed it')
        ds = common.read_json(rec[0]['path'])
        if ds.get('brainview_sha256') != t['brainview_sha256']:
            raise Refused('TRUTH_MISMATCH', 'dataset record brainview_sha256 differs from the truth loader')
        named, status = ds.get('brainview_5s_sha256') or None, ds.get('brainview_5s_status') or None
        views = [{'profile': 'FACTORY_72427B7', 'cadence': '15s', 'sha256': t['brainview_sha256'],
                  'record_field': 'brainview_sha256'}]
        if named is not None and status == 'ARCHIVED' and _is_sha(named):
            views.append({'profile': 'BRAIN_5S', 'cadence': '5s', 'sha256': named, 'record_field': 'brainview_5s_sha256'})
            note = None
        elif named is None and status in (None, 'WITHHELD', 'NOT_READ', 'READ_FAILED', 'THIN_MISMATCH', 'BUILD_REFUSED',
                                          'DROPPED_ARCHIVE_CONTRACT', 'DROPPED_READER_REFUSED'):
            note = 'the sealed record names no 5 s view (brainview_5s_status %s)' % (status or 'UNRECORDED')
        else:
            note = 'the sealed record\'s 5 s fields disagree (status %s, digest %s): no 5 s view is sealed' % (
                status, 'set' if named else 'absent')
        t = dict(t, sealed_views=views, dataset_record={'path': rec[0]['path'], 'sha256': rec[0]['sha256'],
                                                        'brainview_5s_status': status or 'UNRECORDED',
                                                        'brainview_5s_sha256': named, 'note': note})
        return t


def bind_view(truth, seq, raw):
    """(a): the sealed view the sequence was made on, and the scanned bytes must be it. Refused otherwise."""
    bound = [v for v in truth.get('sealed_views') or () if v['sha256'] == seq.get('brainview_sha256')]
    if len(bound) != 1:
        raise Refused('TRUTH_MISMATCH', 'the sequence was made on a view that is neither sealed Brain view of the episode')
    b = bound[0]
    if raw is None:
        raise Refused('BRAINVIEW_REQUIRED', 'the bound view must be supplied (it is the view the leak scan reads)')
    got = hashlib.sha256(raw).hexdigest()
    if got != b['sha256']:
        raise Refused('BRAINVIEW_MISMATCH', 'the supplied view %s is not the bound %s view %s' % (got[:12], b['cadence'],
                                                                                              b['sha256'][:12]))
    by = {v['cadence']: {'profile': v['profile'], 'sha256': v['sha256'], 'record_field': v['record_field']}
          for v in truth['sealed_views']}
    by.setdefault('5s', {'profile': 'BRAIN_5S', 'sha256': None, 'record_field': 'brainview_5s_sha256',
                         'note': truth['dataset_record']['note']})
    by['5s']['record_status'] = truth['dataset_record']['brainview_5s_status']
    return {'bound_profile': b['profile'], 'bound_cadence': b['cadence'], 'bound_sha256': b['sha256'],
            'grid_step_s': PROFILES[b['profile']]['step_s'], 'scanned_view_sha256': got, 'sealed_views': by,
            'dataset_record_sha256': truth['dataset_record']['sha256'],
            'rule': 'sequence.brainview_sha256 == a sealed digest of the episode\'s dataset record; scanned bytes == that view'}


# ------------------------------------------------------------------------------------------------------------ (b) grid step
def grid_aligned(prefix, window_start, step_s):
    """brain_scorecard._grid_aligned with the step taken from the bound view's profile (v1: bo.BUCKET_S = 15.0)."""
    off = (bo.ts(bs._utc_instant(prefix)) - bo.ts(window_start)) % step_s   # whole-second instant_ms keeps its Z
    return min(off, step_s - off) < GRID_TOL_S


def leakage_scan(tokens, decision, brainview_sha256, window_start, brainview_bytes, step_s):
    """brain_scorecard.leakage_scan (v1) for in-memory view bytes, with grid_aligned(.., step_s); same tokens, same hits."""
    ws = window_start or decision['window']['start']
    out = {'method': 'post-seal search of evaluator-private identifiers as whole tokens (journal fault id, idempotency key, provider '
                     'ref, world owner, recovery mode/intent, fault parameter names, experiment id, spec/content/seal sha256, '
                     'seed, family name) and of the journal instants (applied/removed/deadline/progress at full precision, '
                     'applied/removed at millisecond prefix; a millisecond hit on the bound view\'s %g s scrape grid is '
                     'classified, not counted)' % step_s, 'tokens_checked': len(tokens)}
    dh = bs._hits(tokens, common.canonical(decision))
    out['decision_hits'] = sorted(t for _, t in dh)
    if brainview_bytes is not None:
        data = brainview_bytes
        if hashlib.sha256(data).hexdigest() != brainview_sha256:
            raise Refused('BRAINVIEW_MISMATCH', 'the scanned view is not the view the decision was sealed on')
        bh = bs._hits(tokens, data)
        out['brainview_bytes'] = len(data)
        ga = {(k, t) for k, t in bh if k == 'instant_ms' and grid_aligned(t, ws, step_s)}   # by (kind, token), as v1.1
        out['brainview_grid_aligned'] = sorted(t for _, t in ga)
        out['brainview_hits'] = sorted(t for k, t in bh if (k, t) not in ga)
    out['ok'] = not out['decision_hits'] and not out.get('brainview_hits')
    return out


def _mc(subject, truth_seal, verdict, measures):
    return {'subject_sha256': subject, 'truth_seal': truth_seal, 'verdict': verdict,
            'measures': [{'name': n, 'value': float(v)} for n, v in measures if v is not None], 'evaluator_tool_sha256': TOOL_SHA256}


# ------------------------------------------------------------------------------------------------------------ evaluate
# v1 evaluate_sequence (decision_eval_seq.py:404-563) with edits marked "SI3 (a)" / "SI3 (b)" / "SI3 record".

def evaluate_sequence(work, truth_loader, brainview_path=None, governance=None, scores=None, features=None, blind=False,
                      clock=time.time):
    """The sequence evaluation record (written once to work/SEQUENCE-EVALUATION.json). governance: per-decision list (index order)
    of {'verdict', 'connector'} (govern_sequences output) or verdict dicts, or None. truth_loader is called once, after the gate,
    and must return the sealed views (ViewBoundTruth)."""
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
    access = bs._ledger_gate(work, it, clock(), reader='decision_eval_seq_5s')
    truth = truth_loader(it['episode_id'])
    if truth['episode_id'] != it['episode_id']:
        raise Refused('TRUTH_MISMATCH', 'truth is for %s' % truth['episode_id'])
    binding = bind_view(truth, seq, raw)                                                   # SI3 (a)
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
    leak = leakage_scan(truth['leakage_tokens'], {'sequence': seq, 'decisions': decs, 'traces': trs},          # SI3 (b)
                        binding['bound_sha256'], ws, raw, binding['grid_step_s'])
    fv = [r['future_information']['verdict'] for r in per]
    dv = [r['verdict'] for r in per]
    overall = first['overall'] if not dv else 'FAIL' if 'FAIL' in fv or not leak['ok'] or all(v == 'FAIL' for v in dv) else \
        'PASS' if all(v == 'PASS' for v in dv) else 'PARTIAL'
    rec = {'schema': SEQ_EVAL_SCHEMA, 'evaluator_version': VERSION, 'view_binding': binding,               # SI3 record
           'evaluator_v1_pins': dict(FROZEN_V1), 'preregistration': prereg(), 'blinding': blinding,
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
def summarize(records):
    """v1 summarize over the 5 s-version records (v1 summary_row), with the view each one was bound to."""
    recs = []
    for r in records:
        if r.get('schema') != SEQ_EVAL_SCHEMA or r.get('evaluator_version') != VERSION or not common.verify_stamp(r):
            raise Refused('EVALUATION_UNVERIFIED', 'not a stamped %s record' % SEQ_EVAL_SCHEMA)
        recs.append(r)
    s = {k: v for k, v in v1.summarize(recs).items() if k not in ('content_sha256', 'schema', 'evaluator_tool_sha256')}
    for row, r in zip(s['episodes_detail'], recs):
        row['view_binding'] = {k: r['view_binding'][k] for k in ('bound_profile', 'bound_cadence', 'bound_sha256', 'grid_step_s',
                                                                 'sealed_views')}
    s.update(schema=SEQ_SUMMARY_SCHEMA, evaluator_version=VERSION, evaluator_tool_sha256=TOOL_SHA256,
             evaluator_v1_pins=dict(FROZEN_V1), preregistration=prereg(),
             bound_views={c: sum(1 for r in recs if r['view_binding']['bound_cadence'] == c) for c in ('15s', '5s')})
    return common.stamp(s)


# ------------------------------------------------------------------------------------------------------------ CLI
def main(argv=None):
    ap = argparse.ArgumentParser(description='%s: evaluator v1 bound to either sealed Brain view (evaluator plane)' % VERSION)
    sub = ap.add_subparsers(dest='cmd', required=True)
    e = sub.add_parser('evaluate-sequence')
    e.add_argument('--work', required=True)
    e.add_argument('--sequence-dir', required=True, help='sequence.json + d000/, d001/, ... (decision.json, trace.json)')
    e.add_argument('--brainview', required=True, help='the view the sequence was made on (15 s or 5 s sealed view)')
    e.add_argument('--scenarios', required=True)
    e.add_argument('--governance-dir', help='govern_sequences output: dNNN/VERDICT.json (+ CONNECTOR.json)')
    e.add_argument('--scores', help='directory of the odys.model.score.v1 (and features.v1) records offered to the Brain')
    s = sub.add_parser('summarize')
    s.add_argument('--out', required=True)
    s.add_argument('evaluations', nargs='+')
    a = ap.parse_args(argv)
    if a.cmd == 'summarize':
        recs = [common.read_json(p) for p in a.evaluations]
        try:
            de._assert_evaluator_path(a.out)
            out = summarize(recs)
        except Refused as x:
            print(json.dumps({'refused': x.code, 'detail': x.detail}))
            return 3
        common.write_once(a.out, out)
        print(a.out)
        return 0
    try:
        seq, decs, trs = gv.load_sequence_dir(a.sequence_dir)
        if not os.path.exists(os.path.join(a.work, 'INTAKE.json')):
            register_sequence(a.work, seq, decs, trs)
            time.sleep(0.01)
        g = load_governance_dir(a.governance_dir, len(decs)) if a.governance_dir else None
        sc, fe = de.load_records(a.scores) if a.scores else (None, None)
        rec = evaluate_sequence(a.work, ViewBoundTruth(a.scenarios), a.brainview, governance=g, scores=sc, features=fe)
    except bs.Refused as x:
        print(json.dumps({'refused': x.code, 'detail': x.detail}))
        return 3
    row = summary_row(rec)
    row['view_binding'] = {k: rec['view_binding'][k] for k in ('bound_cadence', 'bound_profile', 'bound_sha256', 'grid_step_s')}
    print(json.dumps(row, sort_keys=True))
    return 0


if __name__ == '__main__':
    sys.exit(main())
