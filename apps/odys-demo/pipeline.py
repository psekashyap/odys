"""ODYS integrated offline pipeline over the genuine evidence pack (integration owner; stdlib).

Runs the merged lanes in data-flow order on each sealed Brain-safe view, then governs and evaluates:

  1. models    (lane B) apps/odys-models/score.py   -> six SHADOW odys.model.score.v1 streams, or honest NOT_SCOREABLE
  2. brain     (lane A) apps/odys-brain/brain.py    -> sealed odys.investigation.trace.v1 + odys.decision.v2, decided
                       at detection time: a retrospective pass over the whole view finds incident.opened_at (detection is
                       causal and prefix-invariant), then the primary decision is made with --at opened_at, i.e. on exactly
                       the data an online Brain had when it opened the incident. No truth is used to choose that time.
  3. govern    (lane D) ops/factory/v2/governance.py -> verdict; OBSERVE/SHADOW connector replay, executor disabled
  4. evaluate  (lane D) ops/factory/v2/decision_eval.py -> evaluator-plane score of the sealed decision vs truth

Stages 1-2 read only <evidence>/brain/. Only stage 4 reads <evidence>/evaluator/, and only after the decision is
sealed (decision_eval enforces sealed-before-truth). Replay over the 14 credited scenarios is NON_BLIND development
evidence. Nothing is executed and nothing touches Kubernetes.

    python3 -I -B apps/odys-demo/pipeline.py run --evidence ~/odys-evidence/v1 --out ~/odys-work/integration/run-<n> [--only EP ...]

run-seq (contract revision 2) is the investigation-lifecycle pipeline; `run` stays as the run-2 regression path:

  1. models    score.py -> bound odys.model.score.v1 records (<ep>/models/scores), or bound abstentions
  2. brain     brain.py investigate -> causal detection at every observed sample instant, then bounded reassessments on
               the fixed schedule; sealed decisions d000.. + odys.decision.sequence.v1 (scores only via
               contracts.select_scores at each cutoff)
  3. govern    governance.govern_sequences -> ONE ledger over all episodes in global decided_at order; dedup by
               idempotency_key; NoExecutor (executor_factory_calls must be 0)
  4. evaluate  decision_eval_seq evaluate-sequence + summarize (only when <evidence>/evaluator/SCENARIOS.json exists)

    python3 -I -B apps/odys-demo/pipeline.py run-seq --evidence <pack> --out <run> [--only EP ...] [--blinding NON_BLIND|BLIND_CANDIDATE]

run-seq view selection (SI3 S2). Per episode, the Brain plane uses the pack's authenticated 5 s view when its BRAIN-INDEX
entry carries brainview_5s with status EXPORTED, record_status ARCHIVED, leakage_precheck PASS, cadence 5s / profile
BRAIN_5S and file <episode>.brainview-5s.json, and the file's sha256 equals the entry's brainview_5s_sha256 (verified here,
then given to score.py and brain.py as --sha256, with the index's data_state). An EXPORTED entry that fails any of these
refuses the episode (never a silent 15 s fallback). Otherwise (no 5 s entry, or a 5 s entry that is not EXPORTED) the
15 s view is used exactly as before: same command lines, same evaluator (decision_eval_seq.py v1). A 5 s-bound sequence
is evaluated by the separately versioned DECISION-EVAL-SEQ-5S-1 (decision_eval_seq_5s.py) on that same 5 s view; its
summary is evaluator/SEQUENCE-SUMMARY.5s.json. Both planes' summaries record per episode which view was used (cadence,
profile) and both sealed digests; the 15 s view and its provenance are kept in the pack and in that record.

LEAK-VERDICT-V2 (pre-release gate P5). After each sequence evaluation is written, run-seq runs
ops/factory/v2/post_seal_leakage_v2.py verdict on that episode (same view, scenarios and governance directory). It writes
<ep>/eval-seq/POST-SEAL-LEAKAGE.v2.json beside the recorded SEQUENCE-EVALUATION.json (never changed), then
evaluator/POST-SEAL-LEAKAGE-SUMMARY.v2.json. Every earlier command line and summary is unchanged.
Preregistration: docs/odys-integration/LEAK-VERDICT-V2-PREREGISTRATION.md.
"""
import argparse
import json
import os
import subprocess
import sys
import time

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
sys.path.insert(0, os.path.join(REPO, 'contracts'))
# the shared heavy lock: the file ODYS_HEAVY_LOCK names (as `odys`, the status sheet and the demo launcher read it)
LOCK = os.environ.get('ODYS_HEAVY_LOCK') or os.path.expanduser('~/odys-work/.heavy.lock')
PY = sys.executable


def git_sha():
    return subprocess.run(['git', '-C', REPO, 'rev-parse', 'HEAD'], capture_output=True, text=True, check=True).stdout.strip()


def heavy(args, log):
    """Run one heavy step under the shared VM lock, at low priority; (rc, wall_s)."""
    t = time.time()
    os.makedirs(os.path.dirname(LOCK), mode=0o700, exist_ok=True)      # a fresh host has no ~/odys-work yet
    with open(log, 'w') as fh:
        rc = subprocess.run(['flock', LOCK, 'nice', '-n', '10'] + args, stdout=fh, stderr=subprocess.STDOUT, cwd=REPO).returncode
    return rc, round(time.time() - t, 1)


def check(decision, trace):
    import odys_contracts as oc
    with open(decision) as f:
        d = json.load(f)
    with open(trace) as f:
        t = json.load(f)
    return oc.problems(d) + oc.problems(t) + oc.decision_trace_problems(d, t)


def brain_side(evidence, out, episodes, sha):
    """Stages 1-2. Reads <evidence>/brain only."""
    with open(os.path.join(evidence, 'brain', 'BRAIN-INDEX.json')) as f:
        index = json.load(f)
    rows = []
    for e in sorted(index['episodes'], key=lambda e: e['bytes']):
        ep = e['episode_id']
        if episodes and ep not in episodes:
            continue
        view, w = os.path.join(evidence, 'brain', e['file']), os.path.join(out, ep)
        os.makedirs(w, exist_ok=True)
        rc_m, t_m = heavy([PY, '-I', '-B', 'apps/odys-models/score.py', '--brainview', view, '--out', os.path.join(w, 'models'),
                           '--episode-ref', ep], os.path.join(w, 'models.log'))
        scores = os.path.join(w, 'models', 'samples')

        def decide(out_dir, at=None):
            a = [PY, '-I', '-B', 'apps/odys-brain/brain.py', 'decide', '--brainview', view,
                 '--index', os.path.join(evidence, 'brain', 'BRAIN-INDEX.json'), '--episode-ref', ep, '--source-sha', sha]
            if rc_m == 0 and os.path.isdir(scores):
                a += ['--scores', scores]
            if at:
                a += ['--at', at]
            return heavy(a + ['--out', out_dir], out_dir + '.log')

        rc_r, t_r = decide(os.path.join(w, 'brain-retro'))          # retrospective: whole view
        at, decision_time = None, 'END_OF_VIEW_NO_INCIDENT'
        retro = os.path.join(w, 'brain-retro', 'decision.json')
        if rc_r == 0 and os.path.isfile(retro):
            with open(retro) as f:
                rd = json.load(f)
            if not rd['incident']['incident_id'].startswith('noinc-'):
                at, decision_time = rd['incident']['opened_at'], 'AT_DETECTION'
        rc_b, t_b = decide(os.path.join(w, 'brain'), at)            # primary: governed and evaluated
        t_b = round(t_b + t_r, 1)
        dec, tr = os.path.join(w, 'brain', 'decision.json'), os.path.join(w, 'brain', 'trace.json')
        probs = check(dec, tr) if rc_b == 0 and os.path.isfile(dec) else ['brain step failed rc=%d' % rc_b]
        obs = {}
        op = os.path.join(w, 'models', 'observability.json')
        if os.path.isfile(op):
            with open(op) as f:
                obs = json.load(f)
        row = {'episode_id': ep, 'brainview_sha256': e['brainview_sha256'], 'models_rc': rc_m, 'models_wall_s': t_m,
               'decision_time': decision_time, 'decided_at_cutoff': at,
               'stream_status': {k: v.get('status_counts') for k, v in (obs.get('streams') or {}).items()},
               'brain_rc': rc_b, 'brain_wall_s': t_b, 'contract_problems': probs}
        if not probs:
            with open(dec) as f:
                d = json.load(f)
            lead = max(d['hypotheses'], key=lambda h: h['posterior'])
            row.update(decision_sha256=d['seal']['content_sha256'], outcome=d['outcome']['kind'],
                       action=next(([a['kind'], a['target']] for a in d['candidate_actions'] if a['status'] == 'SELECTED'), None),
                       leading=[lead['mechanism'], lead['suspected_component'], round(lead['posterior'], 3)],
                       grade=d['confidence']['evidence_grade'], opened_at=d['incident']['opened_at'],
                       rounds=d['investigation']['rounds'], queries=d['investigation']['queries'])
        rows.append(row)
        print('brain   %s models rc=%d %5.1fs  brain rc=%d %5.1fs  %-23s %s %s' % (ep, rc_m, t_m, rc_b, t_b, decision_time,
              'VALID' if not probs else 'INVALID', row.get('outcome', '')), flush=True)
    return rows


def govern(out, rows):
    """Stage 3: one governance ledger, decisions in decided_at order, replay clock decided_at + 1 s (lane D convention)."""
    from v2 import common, governance as gv
    items = []
    for r in rows:
        if r['contract_problems']:
            continue
        b = os.path.join(out, r['episode_id'], 'brain')
        d, t = common.read_json(os.path.join(b, 'decision.json')), common.read_json(os.path.join(b, 'trace.json'))
        items.append((gv.ts(d['decided_at']), r['episode_id'], d, t))
    items.sort()
    clock, res = [0.0], {}
    before = gv.NoExecutor.calls
    with gv.Governor(os.path.join(out, '_governance'), None, clock=lambda: clock[0]) as g:
        for t0, ep, d, t in items:
            clock[0] = t0 + 1
            r = g.govern(d, t)
            gd = os.path.join(out, ep, 'governance')
            os.makedirs(gd, exist_ok=True)
            common.write_once(os.path.join(gd, 'VERDICT.json'), r['verdict'])
            if r['connector'] is not None:
                common.write_once(os.path.join(gd, 'CONNECTOR.json'), r['connector'])
            res[ep] = {'result': r['verdict']['result'], 'refusals': [x['rule'] for x in r['verdict']['refusals']],
                       'connector': r['connector'] and [r['connector']['mode'], r['connector']['status'],
                                                        r['connector']['final_outcome'], r['connector']['executor_factory_calls']]}
            print('govern  %s %s %s' % (ep, res[ep]['result'], ','.join(res[ep]['refusals'])), flush=True)
    return res, gv.NoExecutor.calls - before


def evaluate(evidence, out, rows):
    """Stage 4 (evaluator plane): decision_eval registers the sealed decision before it reads truth."""
    res = {}
    for r in rows:
        ep = r['episode_id']
        gd = os.path.join(out, ep, 'governance')
        if r['contract_problems'] or not os.path.isfile(os.path.join(gd, 'VERDICT.json')):
            continue
        b = os.path.join(out, ep, 'brain')
        args = [PY, '-I', '-B', 'ops/factory/v2/decision_eval.py', 'evaluate', '--work', os.path.join(out, ep, 'eval'),
                '--decision', os.path.join(b, 'decision.json'), '--trace', os.path.join(b, 'trace.json'),
                '--brainview', os.path.join(evidence, 'brain', ep + '.brainview.json'),
                '--scenarios', os.path.join(evidence, 'evaluator', 'SCENARIOS.json'),
                '--governance', os.path.join(gd, 'VERDICT.json')]
        if os.path.isfile(os.path.join(gd, 'CONNECTOR.json')):
            args += ['--connector', os.path.join(gd, 'CONNECTOR.json')]
        if os.path.isdir(os.path.join(out, ep, 'models', 'samples')):
            args += ['--scores', os.path.join(out, ep, 'models', 'samples')]   # Brain-safe score inputs, for XAI fidelity
        rc, t = heavy(args, os.path.join(out, ep, 'eval.log'))
        p = os.path.join(out, ep, 'eval', 'EVALUATION.json')
        if rc != 0 or not os.path.isfile(p):
            res[ep] = {'rc': rc}
            print('eval    %s rc=%d' % (ep, rc), flush=True)
            continue
        with open(p) as f:
            x = json.load(f)
        s = x['scores']
        res[ep] = {'scenario': x['scenario'], 'blinding': x['blinding'], 'overall': x['overall'],
                   'detection': [s['detection']['verdict'], s['detection']['delay_s']],
                   'diagnosis': s['diagnosis']['verdict'], 'topk': s['diagnosis']['topk_step_coverage'],
                   'xai': [s['xai_fidelity']['verdict'], s['xai_fidelity']['evidence_pass'], s['xai_fidelity']['evidence_total']],
                   'action': s['action']['verdict'], 'inaction': s['action']['inaction']['verdict'],
                   'policy': s['policy_compliance']['verdict'], 'recovered_by': s['recovery']['recovered_by'],
                   'leakage_ok': x['leakage_post_seal']['ok'], 'sealed_before_truth': x['sealed_before_truth'],
                   'evaluation_sha256': x['content_sha256']}
        print('eval    %s %-7s %s' % (ep, x['overall'], x['scenario']), flush=True)
    return res


def _sha256_file(p):
    import hashlib
    h = hashlib.sha256()
    with open(p, 'rb') as fh:
        for b in iter(lambda: fh.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


def select_view(evidence, e):
    """(view path or None, view record, problems) for one BRAIN-INDEX entry (SI3 S2; module docstring)."""
    ep = e['episode_id']
    v5 = e.get('brainview_5s')
    rec = {'views': {'15s': {'cadence': e.get('cadence', '15s'), 'profile': e.get('profile', 'FACTORY_72427B7'), 'file': e['file'],
                             'brainview_sha256': e['brainview_sha256'],
                             'profile_source': 'INDEX' if 'profile' in e else 'DEFAULT_PRE_DUAL_CADENCE_PACK'},
                     '5s': None if v5 is None else {k: v5.get(k) for k in ('status', 'record_status', 'cadence', 'profile', 'file',
                                                                         'brainview_5s_sha256', 'leakage_precheck', 'reason')}}}
    if v5 is None:
        rec['views']['5s'] = {'status': 'NO_5S_ENTRY'}
    if not v5 or v5.get('status') != 'EXPORTED':
        return os.path.join(evidence, 'brain', e['file']), dict(rec, used='15s', cadence=rec['views']['15s']['cadence'],
                                                                 profile=rec['views']['15s']['profile'],
                                                                 used_sha256=e['brainview_sha256']), []
    bad = []
    if v5.get('record_status') != 'ARCHIVED':
        bad.append('record_status %r is not ARCHIVED' % v5.get('record_status'))
    if v5.get('leakage_precheck') != 'PASS':
        bad.append('leakage_precheck %r is not PASS' % v5.get('leakage_precheck'))
    if v5.get('cadence') != '5s' or v5.get('profile') != 'BRAIN_5S':
        bad.append('cadence/profile %r/%r is not 5s/BRAIN_5S' % (v5.get('cadence'), v5.get('profile')))
    if v5.get('file') != ep + '.brainview-5s.json':
        bad.append('file %r is not %s.brainview-5s.json' % (v5.get('file'), ep))
    want = v5.get('brainview_5s_sha256')
    p = os.path.join(evidence, 'brain', ep + '.brainview-5s.json')
    if not bad:
        got = _sha256_file(p) if os.path.isfile(p) else None
        if got is None or got != want:
            bad.append('the 5 s view file sha256 %s is not the index brainview_5s_sha256 %s' % (str(got)[:12], str(want)[:12]))
    if bad:
        return None, dict(rec, used=None, refused=bad), ['5 s view refused: %s' % '; '.join(bad)]
    return p, dict(rec, used='5s', cadence='5s', profile='BRAIN_5S', used_sha256=want, verified='SHA256_BEFORE_USE'), []


DATA_STATES = ('LIVE', 'REPLAY', 'SYNTHETIC')


def pack_data_state(index):
    """The evidence pack's data_state. An index that names none is REPLAY (as score.py reads it); an index state that is not
    one of DATA_STATES, or an episode entry that names a different one, is refused: never relabelled as REPLAY."""
    ds = index.get('data_state', 'REPLAY')
    if ds not in DATA_STATES:
        raise SystemExit('refused: BRAIN-INDEX.json data_state %r is not one of %s' % (ds, ', '.join(DATA_STATES)))
    bad = sorted(str(e.get('episode_id')) for e in index.get('episodes', []) if e.get('data_state', ds) != ds)
    if bad:
        raise SystemExit('refused: BRAIN-INDEX.json episode data_state differs from the pack data_state %s: %s' % (ds, ', '.join(bad)))
    return ds


def read_pack_data_state(evidence):
    with open(os.path.join(evidence, 'brain', 'BRAIN-INDEX.json')) as f:
        return pack_data_state(json.load(f))


def seq_brain_side(evidence, out, episodes, sha, candidate_b1b2=False):
    """Stages 1-2 of run-seq. Reads <evidence>/brain only."""
    import odys_contracts as oc
    idx_path = os.path.join(evidence, 'brain', 'BRAIN-INDEX.json')
    with open(idx_path) as f:
        index = json.load(f)
    ds_ = pack_data_state(index)
    # the Brain's default is REPLAY and brain.py does not read it from the index: a non-REPLAY pack names it
    b_state = [] if ds_ == 'REPLAY' else ['--data-state', ds_]
    rows = []
    for e in sorted(index['episodes'], key=lambda e: e['bytes']):
        ep = e['episode_id']
        if episodes and ep not in episodes:
            continue
        view, vrec, vprob = select_view(evidence, e)
        w = os.path.join(out, ep)
        os.makedirs(w, exist_ok=True)
        if vprob:
            rows.append({'episode_id': ep, 'brainview_sha256': e['brainview_sha256'], 'view': vrec, 'contract_problems': vprob})
            print('brain   %s REFUSED %s' % (ep, vprob[0]), flush=True)
            continue
        if vrec['used'] == '5s':        # the 5 s file is not the index entry's file: bind by its verified digest
            # score.py --index takes data_state from the index; with --sha256 it is passed
            m_bind = ['--sha256', vrec['used_sha256'], '--data-state', ds_]
            b_bind = ['--sha256', vrec['used_sha256']] + b_state
        else:
            m_bind, b_bind = ['--index', idx_path], ['--index', idx_path] + b_state
        rc_m, t_m = heavy([PY, '-I', '-B', 'apps/odys-models/score.py', '--brainview', view] + m_bind +
                          ['--episode-ref', ep, '--out', os.path.join(w, 'models')], os.path.join(w, 'models.log'))
        scores = os.path.join(w, 'models', 'scores')
        a = [PY, '-I', '-B', 'apps/odys-brain/brain.py', 'investigate', '--brainview', view] + b_bind + \
            ['--episode-ref', ep, '--out', os.path.join(w, 'brain')] + (['--candidate-b1b2'] if candidate_b1b2 else [])
        if rc_m == 0 and os.path.isdir(scores):
            a += ['--scores', scores]
        rc_b, t_b = heavy(a, os.path.join(w, 'brain.log'))
        row = {'episode_id': ep, 'brainview_sha256': e['brainview_sha256'], 'models_rc': rc_m, 'models_wall_s': t_m,
               'brain_rc': rc_b, 'brain_wall_s': t_b, 'view': vrec}
        sm = os.path.join(w, 'models', 'SUMMARY.json')
        if os.path.isfile(sm):
            with open(sm) as f:
                row['models_summary'] = json.load(f)
        probs, sp = [], os.path.join(w, 'brain', 'sequence.json')
        if rc_b != 0 or not os.path.isfile(sp):
            probs = ['brain investigate failed rc=%d' % rc_b]
        else:
            with open(sp) as f:
                seq = json.load(f)
            decs, trs = [], []
            for i in range(len(seq['decisions'])):
                with open(os.path.join(w, 'brain', 'd%03d' % i, 'decision.json')) as f:
                    decs.append(json.load(f))
                with open(os.path.join(w, 'brain', 'd%03d' % i, 'trace.json')) as f:
                    trs.append(json.load(f))
            probs = oc.problems(seq) + oc.sequence_problems(seq, decs)
            for d, t in zip(decs, trs):
                probs += oc.problems(t) + oc.decision_trace_problems(d, t)
            used = sorted({x for d in decs for x in d['inputs']['score_sha256s']})
            rejected = {}
            for d in decs:
                for x in d['inputs'].get('rejected_scores', []):
                    rejected[x['reason']] = rejected.get(x['reason'], 0) + 1
            row.update(sequence_sha256=seq['seal']['content_sha256'], final_reason=seq['final_reason'],
                       incident_id=seq['incident_id'], n_decisions=len(decs),
                       decisions=[{'index': x['index'], 'data_cutoff': x['data_cutoff'], 'outcome': x['outcome'],
                                   'leading': x['leading_hypothesis_id'], 'action_key': x['selected_action_key']}
                                  for x in seq['decisions']],
                       scores_used=len(used), score_rejections=rejected)
        row['contract_problems'] = probs
        rows.append(row)
        if vrec['used'] == '5s' and not probs and seq.get('brainview_sha256') != vrec['used_sha256']:
            probs.append('the sequence is not bound to the 5 s view it was run on')
            row['contract_problems'] = probs
        print('brain   %s %s models rc=%d %5.1fs  investigate rc=%d %5.1fs  %s decisions=%s final=%s' % (
            ep, vrec['used'], rc_m, t_m, rc_b, t_b, 'VALID' if not probs else 'INVALID', row.get('n_decisions'), row.get('final_reason')),
            flush=True)
    return rows


def view_summary(v):
    """Which view an episode used (cadence, profile) and both sealed digests (SI3 S2)."""
    v15, v5 = v['views']['15s'], v['views']['5s'] or {}
    return {'used': v.get('used'), 'cadence': v.get('cadence'), 'profile': v.get('profile'), 'used_sha256': v.get('used_sha256'),
            'brainview_sha256_15s': v15['brainview_sha256'], 'brainview_5s_sha256': v5.get('brainview_5s_sha256'),
            'brainview_5s_status': v5.get('status'), 'brainview_5s_record_status': v5.get('record_status'),
            'refused': v.get('refused')}


def seq_govern(out, rows):
    from v2 import governance as gv
    items = []
    for r in rows:
        if r['contract_problems'] or not r.get('n_decisions'):
            continue
        seq, decs, trs = gv.load_sequence_dir(os.path.join(out, r['episode_id'], 'brain'))
        items.append({'sequence': seq, 'decisions': decs, 'traces': trs})
    if not items:
        return {}, 0
    res = gv.govern_sequences(os.path.join(out, '_governance'), items, write_root=out)
    for ep, g in sorted(res['episodes'].items()):
        print('govern  %s %s' % (ep, json.dumps(g.get('counts'), sort_keys=True)), flush=True)
    return res['episodes'], res['executor_factory_calls']


def seq_evaluate(evidence, out, rows):
    scen = os.path.join(evidence, 'evaluator', 'SCENARIOS.json')
    if not os.path.isfile(scen):
        print('eval    NOT_EVALUATED: no evaluator truth in this evidence pack', flush=True)
        return {}, None
    done, done5, done_v2 = [], [], []
    for r in rows:
        ep = r['episode_id']
        if r['contract_problems'] or not r.get('n_decisions'):
            continue
        five = r['view']['used'] == '5s'       # a 5 s-bound sequence: the versioned evaluator, on the view actually used
        tool = 'ops/factory/v2/decision_eval_seq_5s.py' if five else 'ops/factory/v2/decision_eval_seq.py'
        view = os.path.join(evidence, 'brain', r['view']['views']['5s']['file'] if five else ep + '.brainview.json')
        args = [PY, '-I', '-B', tool, 'evaluate-sequence', '--work', os.path.join(out, ep, 'eval-seq'),
                '--sequence-dir', os.path.join(out, ep, 'brain'), '--brainview', view,
                '--scenarios', scen, '--governance-dir', os.path.join(out, ep, 'governance-seq')]
        if os.path.isdir(os.path.join(out, ep, 'models', 'scores')):
            args += ['--scores', os.path.join(out, ep, 'models', 'scores')]
        rc, t = heavy(args, os.path.join(out, ep, 'eval-seq.log'))
        p = os.path.join(out, ep, 'eval-seq', 'SEQUENCE-EVALUATION.json')
        print('eval    %s rc=%d %5.1fs' % (ep, rc, t), flush=True)
        if rc == 0 and os.path.isfile(p):
            (done5 if five else done).append(p)
            # LEAK-VERDICT-V2 (P5): the separately versioned post-seal verdict, beside the recorded one, on the same view
            rc2, t2 = heavy([PY, '-I', '-B', 'ops/factory/v2/post_seal_leakage_v2.py', 'verdict', '--work', os.path.join(out, ep, 'eval-seq'),
                             '--brainview', view, '--scenarios', scen, '--governance-dir', os.path.join(out, ep, 'governance-seq'),
                             '--governance-ledger', os.path.join(out, '_governance', 'GOVERNANCE-LEDGER.jsonl')],
                            os.path.join(out, ep, 'leakv2.log'))
            p2 = os.path.join(out, ep, 'eval-seq', 'POST-SEAL-LEAKAGE.v2.json')
            print('leakv2  %s rc=%d %5.1fs' % (ep, rc2, t2), flush=True)
            if rc2 == 0 and os.path.isfile(p2):
                done_v2.append(p2)
    summ = os.path.join(out, 'evaluator', 'SEQUENCE-SUMMARY.json')
    os.makedirs(os.path.dirname(summ), exist_ok=True)
    if done:
        heavy([PY, '-I', '-B', 'ops/factory/v2/decision_eval_seq.py', 'summarize', '--out', summ] + done,
              os.path.join(out, 'evaluator', 'summarize.log'))
    ev = {'evaluated': len(done) + len(done5)}
    if done5 or any(r.get('view', {}).get('used') == '5s' for r in rows):
        s5 = os.path.join(out, 'evaluator', 'SEQUENCE-SUMMARY.5s.json')
        if done5:
            heavy([PY, '-I', '-B', 'ops/factory/v2/decision_eval_seq_5s.py', 'summarize', '--out', s5] + done5,
                  os.path.join(out, 'evaluator', 'summarize-5s.log'))
        ev.update(evaluated_by={'DECISION-EVAL-SEQ-v1': len(done), 'DECISION-EVAL-SEQ-5S-1': len(done5)},
                  sequence_summary_5s=s5 if os.path.isfile(s5) else None)
    if done_v2:     # its own summary file; evaluator/SUMMARY.json and SUMMARY.brain.json are not changed
        heavy([PY, '-I', '-B', 'ops/factory/v2/post_seal_leakage_v2.py', 'summarize', '--out',
               os.path.join(out, 'evaluator', 'POST-SEAL-LEAKAGE-SUMMARY.v2.json')] + done_v2,
              os.path.join(out, 'evaluator', 'summarize-leakv2.log'))
    print('leakv2  %d verdicts written (LEAK-VERDICT-V2)' % len(done_v2), flush=True)
    return ev, summ if os.path.isfile(summ) else None


def run_seq(evidence, out, episodes, blinding, candidate_b1b2=False):
    evidence, out = os.path.abspath(os.path.expanduser(evidence)), os.path.abspath(os.path.expanduser(out))
    if out.startswith(REPO + os.sep):
        raise SystemExit('refused: --out must be outside the repository')
    if os.path.exists(out) and os.listdir(out):
        raise SystemExit('refused: --out exists and is not empty (runs are write-once)')
    ds_ = read_pack_data_state(evidence)
    os.makedirs(out)
    sha = git_sha()
    dirty = bool(subprocess.run(['git', '-C', REPO, 'status', '--porcelain'], capture_output=True, text=True).stdout.strip())
    rows = seq_brain_side(evidence, out, episodes, sha, candidate_b1b2)
    views = {r['episode_id']: view_summary(r['view']) for r in rows}
    with open(os.path.join(out, 'SUMMARY.brain.json'), 'w') as f:      # Brain plane: no truth
        json.dump({'schema': 'odys.integration.brain-summary.v2', 'data_state': ds_, 'source_git_sha': sha,
                   'dirty_tree': dirty, 'episodes': rows, 'views': views}, f, indent=1, sort_keys=True)
    gov, calls = seq_govern(out, rows)
    ev, summ = seq_evaluate(evidence, out, rows)
    os.makedirs(os.path.join(out, 'evaluator'), exist_ok=True)
    with open(os.path.join(out, 'evaluator', 'SUMMARY.json'), 'w') as f:
        blind = 'NOT_EVALUATED'
        for sp_ in (summ, ev.get('sequence_summary_5s')):   # v1 and (when used) the 5 s-version summary
            if sp_:
                with open(sp_) as fh:
                    b = json.load(fh).get('blinding')        # the evaluator's own per-episode labels are authoritative
                blind = b if blind == 'NOT_EVALUATED' else {k: blind.get(k, 0) + b.get(k, 0) for k in set(blind) | set(b)}
        json.dump({'schema': 'odys.integration.evaluation-summary.v2', 'blinding': blind, 'blinding_requested': blinding,
                   'blinding_note': 'blinding is the evaluator\'s label; blinding_requested is the operator-side claim, '
                                    'confirmed only by an operator review that the source was frozen before the GO',
                   'source_git_sha': sha,
                   'dirty_tree': dirty, 'executor_factory_calls_total': calls,
                   'governance': {ep: g.get('counts') for ep, g in gov.items()},
                   'governance_actions': {ep: g.get('actions') for ep, g in gov.items()},
                   'evaluation': ev, 'sequence_summary': summ, 'views': views}, f, indent=1, sort_keys=True)
    valid = sum(1 for r in rows if not r['contract_problems'])
    print('SUMMARY sequences %d/%d VALID; executor_factory_calls %d; %s' % (valid, len(rows), calls, ev), flush=True)
    return 0 if valid == len(rows) and calls == 0 else 1


def run(evidence, out, episodes):
    evidence, out = os.path.abspath(os.path.expanduser(evidence)), os.path.abspath(os.path.expanduser(out))
    if out.startswith(REPO + os.sep):
        raise SystemExit('refused: --out must be outside the repository')
    if os.path.exists(out) and os.listdir(out):
        raise SystemExit('refused: --out exists and is not empty (runs are write-once)')
    ds_ = read_pack_data_state(evidence)
    if ds_ != 'REPLAY':     # its Brain and model steps run with the REPLAY default: a pack in another state uses run-seq
        raise SystemExit('refused: run (the run-2 regression path) takes REPLAY evidence packs only; this pack is %s: use run-seq' % ds_)
    os.makedirs(out)
    sha = git_sha()
    dirty = bool(subprocess.run(['git', '-C', REPO, 'status', '--porcelain'], capture_output=True, text=True).stdout.strip())
    rows = brain_side(evidence, out, episodes, sha)
    with open(os.path.join(out, 'SUMMARY.brain.json'), 'w') as f:      # Brain plane: no truth
        json.dump({'schema': 'odys.integration.brain-summary.v1', 'data_state': ds_, 'source_git_sha': sha,
                   'dirty_tree': dirty, 'episodes': rows}, f, indent=1, sort_keys=True)
    gov, calls = govern(out, rows)
    ev = evaluate(evidence, out, rows)
    os.makedirs(os.path.join(out, 'evaluator'), exist_ok=True)
    with open(os.path.join(out, 'evaluator', 'SUMMARY.json'), 'w') as f:  # evaluator plane: truth-bearing
        json.dump({'schema': 'odys.integration.evaluation-summary.v1', 'blinding': 'NON_BLIND', 'source_git_sha': sha,
                   'dirty_tree': dirty, 'executor_factory_calls_total': calls, 'governance': gov, 'evaluation': ev},
                  f, indent=1, sort_keys=True)
    valid = sum(1 for r in rows if not r['contract_problems'])
    print('SUMMARY decisions %d/%d VALID; governance %s; executor_factory_calls %d; evaluated %d' % (
        valid, len(rows), {k: sum(1 for v in gov.values() if v['result'] == k) for k in ('ALLOWED', 'REFUSED')}, calls,
        sum(1 for v in ev.values() if 'overall' in v)))
    return 0 if valid == len(rows) and calls == 0 else 1


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    r = sub.add_parser('run')
    r.add_argument('--evidence', required=True)
    r.add_argument('--out', required=True)
    r.add_argument('--only', nargs='*')
    q = sub.add_parser('run-seq')
    q.add_argument('--evidence', required=True)
    q.add_argument('--out', required=True)
    q.add_argument('--only', nargs='*')
    q.add_argument('--blinding', choices=('NON_BLIND', 'BLIND_CANDIDATE'), default='NON_BLIND',
                   help='requested claim, recorded as blinding_requested: BLIND_CANDIDATE only for a fresh campaign pack '
                        'processed by a source frozen before its GO (the evaluator label stays authoritative)')
    q.add_argument('--brain-candidate-b1b2', action='store_true',
                   help='offline replay only: run the Brain with the CANDIDATE rules B1/B2 (default OFF = frozen Brain)')
    a = ap.parse_args(argv)
    if a.cmd == 'run-seq':
        return run_seq(a.evidence, a.out, set(a.only or ()), a.blinding, a.brain_candidate_b1b2)
    return run(a.evidence, a.out, set(a.only or ()))


if __name__ == '__main__':
    sys.exit(main())
