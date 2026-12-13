"""ODYS integrated offline pipeline over an evidence pack (stdlib).

run-seq runs the lanes in data-flow order on each sealed Brain-safe view, then governs and evaluates:

  1. models    score.py -> bound odys.model.score.v1 records (<ep>/models/scores), or bound abstentions
  2. brain     brain.py investigate -> causal detection at every observed sample instant, then bounded reassessments on
               the fixed schedule; sealed decisions d000.. + odys.decision.sequence.v1 (scores only via
               contracts.select_scores at each cutoff)
  3. govern    governance.govern_sequences -> ONE ledger over all episodes in global decided_at order; dedup by
               idempotency_key; NoExecutor (executor_factory_calls must be 0)
  4. evaluate  factory/decision_eval.py episode <run>/<ep> -> <ep>/SCORECARD.json (the evaluator seals the sequence
               before it reads truth); for each scored episode, model_detection.py --agreement-episode <run>/<ep> ->
               <ep>/eval-seq/MODEL-AGREEMENT.json (each model stream's agreement with that truth; evaluator plane, never a
               Brain input); then decision_eval.py campaign <run> -> <run>/CAMPAIGN-SCORECARD.json. Only when
               <evidence>/evaluator/SCENARIOS.json exists.

Stages 1-3 read only <evidence>/brain/. Only stage 4 reads <evidence>/evaluator/. Nothing is executed and nothing touches
Kubernetes.

    python3 -I -B apps/odys-cli/pipeline.py run-seq --evidence <pack> --out <run> [--only EP ...] [--blinding NON_BLIND|BLIND_CANDIDATE]
        [--append] [--approve-high auto] [--mode auto|observe] [--live-root <post-seal dir>/live]
`odys run` calls it with --only <episode> --append --mode <the campaign's mode> --live-root <post-seal dir>/live after each
sealed episode of a campaign (local_env.post_seal). The live loop's record of the episode (<live root>/<ep>/LIVE-LOOP.json:
the decisions it governed and the actions it executed during the episode) is a SEPARATE input of stage 4 only: the evaluator
scores it apart from the sequence (eval-seq/LIVE-EVALUATION.json); stages 1-3 never read it.

View selection. Per episode, the Brain plane uses the pack's authenticated 5 s view when its BRAIN-INDEX entry carries
brainview_5s with status EXPORTED, record_status ARCHIVED, leakage_precheck PASS, cadence 5s / profile BRAIN_5S and file
<episode>.brainview-5s.json, and the file's sha256 equals the entry's brainview_5s_sha256 (verified here, then given to
score.py and brain.py as --sha256, with the index's data_state). An EXPORTED entry that fails any of these refuses the
episode (never a silent 15 s fallback). Otherwise the 15 s view is used. The evaluator binds the sequence to whichever
sealed view it names. The Brain-plane summary records per episode which view was used (cadence, profile) and both sealed
digests.
"""
import argparse
import json
import os
import subprocess
import sys
import time

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
sys.path.insert(0, REPO)
sys.path.insert(0, os.path.join(REPO, 'contracts'))
try:  # passive (docs/OBSERVABILITY.md): a telemetry module that cannot load never stops or changes the pipeline
    from factory import self_observability as self_obs  # noqa: E402
except Exception:  # noqa: BLE001
    class self_obs:  # noqa: N801 - the same three hooks, doing nothing
        now = staticmethod(lambda: None)
        stage = staticmethod(lambda *a, **k: None)
        flush_run = staticmethod(lambda *a, **k: None)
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


def _sha256_file(p):
    import hashlib
    h = hashlib.sha256()
    with open(p, 'rb') as fh:
        for b in iter(lambda: fh.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


def select_view(evidence, e):
    """(view path or None, view record, problems) for one BRAIN-INDEX entry (module docstring)."""
    ep = e['episode_id']
    v5 = e.get('brainview_5s')
    rec = {'views': {'15s': {'cadence': e.get('cadence', '15s'), 'profile': e.get('profile', 'FACTORY_72427B7'), 'file': e['file'],
                             'brainview_sha256': e['brainview_sha256'],
                             'profile_source': 'INDEX' if 'profile' in e else 'DEFAULT_PRE_DUAL_CADENCE_PACK'},
                     '5s': None if v5 is None else {k: v5.get(k) for k in ('status', 'record_status', 'cadence', 'profile', 'file',
                                                                         'brainview_5s_sha256', 'leakage_precheck', 'reason')}}}
    if v5 is None:
        rec['views']['5s'] = {'status': 'NO_5S_ENTRY'}
    if 'leakage_precheck' in e and e['leakage_precheck'] != 'PASS':   # an older pack records none; one that failed is never used
        bad = 'leakage_precheck %r is not PASS' % (e['leakage_precheck'],)
        return None, dict(rec, used=None, refused=[bad]), ['15 s view refused: %s' % bad]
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


AUTHORITY_SHADOW = 'SHADOW'      # authority: every model stream SHADOW (brain.py --authority-shadow)


def seq_brain_side(evidence, out, episodes, sha, candidate_b1b2=False, authority=None):
    """Stages 1-2 of run-seq. Reads <evidence>/brain only. authority: the campaign's pinned model authority file, handed to
    the Brain (None: the Brain reads the committed default; AUTHORITY_SHADOW: every stream SHADOW)."""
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
        a += ['--authority-shadow'] if authority == AUTHORITY_SHADOW else ['--authority', authority] if authority else []
        rc_b, t_b = heavy(a, os.path.join(w, 'brain.log'))
        row = {'episode_id': ep, 'brainview_sha256': e['brainview_sha256'], 'models_rc': rc_m, 'models_wall_s': t_m,
               'brain_rc': rc_b, 'brain_wall_s': t_b, 'view': vrec, 'authority': authority}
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
    """Which view an episode used (cadence, profile) and both sealed digests."""
    v15, v5 = v['views']['15s'], v['views']['5s'] or {}
    return {'used': v.get('used'), 'cadence': v.get('cadence'), 'profile': v.get('profile'), 'used_sha256': v.get('used_sha256'),
            'brainview_sha256_15s': v15['brainview_sha256'], 'brainview_5s_sha256': v5.get('brainview_5s_sha256'),
            'brainview_5s_status': v5.get('status'), 'brainview_5s_record_status': v5.get('record_status'),
            'refused': v.get('refused')}


def seq_govern(out, rows, state='_governance', approve_high=None, mode=None, campaign_record=None, authority=None):
    """Stage 3. mode (auto | observe): the campaign's own mode, handed to governance by argument (it is the remediation mode
    governance reads), so neither the caller's shell nor the policy file decides it; None leaves governance its default.
    campaign_record, authority: the campaign's CAMPAIGN.json and the --authority file the Brain read (AUTHORITY_SHADOW and
    None: no file), handed to governance by argument only from here, never from the shell: a MODEL_AUTHORITY action basis
    counts only when the record is a local_env campaign's own and the Brain read that campaign's pin
    (governance.campaign_authority)."""
    from factory import governance as gv
    items = []
    for r in rows:
        if r['contract_problems'] or not r.get('n_decisions'):
            continue
        seq, decs, trs = gv.load_sequence_dir(os.path.join(out, r['episode_id'], 'brain'))
        items.append({'sequence': seq, 'decisions': decs, 'traces': trs})
    if not items:
        return {}, 0
    env = dict(os.environ, ODYS_REMEDIATION_MODE=mode) if mode else dict(os.environ)
    res = gv.govern_sequences(os.path.join(out, state), items, write_root=out, approve_high=approve_high, env=env,
                              campaign_record=campaign_record or None,
                              authority_file=None if authority in (None, AUTHORITY_SHADOW) else authority)
    for ep, g in sorted(res['episodes'].items()):
        print('govern  %s %s' % (ep, json.dumps(g.get('counts'), sort_keys=True)), flush=True)
    return res['episodes'], res['executor_factory_calls']


EVALUATOR = 'factory/decision_eval.py'
AGREEMENT = 'apps/odys-cli/model_detection.py'      # --agreement-episode: <ep>/eval-seq/MODEL-AGREEMENT.json, evaluator plane


LIVE_RECORD = 'LIVE-LOOP.json'      # <live root>/<ep>/LIVE-LOOP.json: the live loop's record of the episode (odys.live-loop.v1)


def sealed_sequence(row):
    """A VALID sealed Brain sequence (no contract problem), whatever its number of decisions: the evaluator scores every
    one. A sequence with no decision (NO_INCIDENT) is a scored episode too: its fault is a miss (DETECTION_MISSED), or a true
    negative when the fault never manifested; there is nothing to govern (seq_govern)."""
    return not row['contract_problems'] and row.get('n_decisions') is not None


def seq_evaluate(evidence, out, rows, blinding='NON_BLIND', ledger=None, live_root=None):
    """Stage 4 (evaluator plane): one scorecard per governed episode, then the campaign scorecard over the run. A
    BLIND_CANDIDATE request is passed to the evaluator (--request-blind), which grants it only under its own rule (requested,
    prospective, LIVE, no timing side channel, every decision sealed before truth was read). ledger: the governance ledger
    of this run's episodes when it is not <run>/_governance (an --append run). live_root: where the live loop wrote its
    per-episode records (<post-seal dir>/live): each episode's <live_root>/<ep>/LIVE-LOOP.json is handed to the evaluator as
    a separate input (--live-record; one that does not exist is recorded NO_LIVE_RECORD there), never to stages 1-3.
    Every VALID sealed sequence is evaluated, one with no decision included (sealed_sequence).
    After an episode's scorecard exists (the sequence was sealed, then truth read), model_detection.py --agreement-episode
    writes its per-stream agreement with the evaluator's truth (<ep>/eval-seq/MODEL-AGREEMENT.json); a failure there is
    recorded (model_agreement_failed) and never fails the evaluation.
    Returns ({'evaluated': n[, 'failed': [episodes without a scorecard]][, 'model_agreement_failed': [episodes]]
    [, 'campaign_failed': rc]}, campaign scorecard path or None when its recompute failed)."""
    scen = os.path.join(evidence, 'evaluator', 'SCENARIOS.json')
    if not os.path.isfile(scen):
        print('eval    NOT_EVALUATED: no evaluator truth in this evidence pack', flush=True)
        return {}, None
    os.makedirs(os.path.join(out, 'evaluator'), exist_ok=True)
    done, failed, agree_failed = [], [], []
    for r in rows:
        ep = r['episode_id']
        if not sealed_sequence(r):
            continue
        rc, t = heavy([PY, '-I', '-B', EVALUATOR, 'episode', os.path.join(out, ep), '--evidence', evidence]
                      + (['--governance-ledger', ledger] if ledger else [])
                      + (['--live-record', os.path.join(live_root, ep, LIVE_RECORD)] if live_root else [])
                      + (['--request-blind'] if blinding == 'BLIND_CANDIDATE' else []), os.path.join(out, ep, 'eval.log'))
        card = os.path.join(out, ep, 'SCORECARD.json')
        print('eval    %s rc=%d %5.1fs' % (ep, rc, t), flush=True)
        if rc == 0 and os.path.isfile(card):
            done.append(card)
            # after the evaluator sealed the sequence and read truth: each model stream's agreement with that truth
            rc_a, t_a = heavy([PY, '-I', '-B', AGREEMENT, '--agreement-episode', os.path.join(out, ep)],
                              os.path.join(out, ep, 'model-agreement.log'))
            print('agree   %s rc=%d %5.1fs' % (ep, rc_a, t_a), flush=True)
            if rc_a != 0:
                agree_failed.append(ep)
        else:
            failed.append(ep)
    camp = os.path.join(out, 'CAMPAIGN-SCORECARD.json')
    rc_c, _ = heavy([PY, '-I', '-B', EVALUATOR, 'campaign', out], os.path.join(out, 'evaluator', 'campaign.log'))
    ev = {'evaluated': len(done)}
    if failed:
        ev['failed'] = failed
    if agree_failed:
        ev['model_agreement_failed'] = agree_failed
    if rc_c != 0:
        ev['campaign_failed'] = rc_c
    return ev, camp if rc_c == 0 and os.path.isfile(camp) else None


def _live_summaries(out, rows, live_root):
    """{episode: {record, verdict, brain_credited_for_recovery}} of the episodes the evaluator scored with a live record (the
    live block of its scorecard); {} without a live root."""
    if not live_root:
        return {}
    res = {}
    for r in rows:
        ep = r['episode_id']
        if not sealed_sequence(r):
            continue
        live = None
        try:
            with open(os.path.join(out, ep, 'SCORECARD.json')) as f:
                live = json.load(f).get('live')
        except (OSError, ValueError, AttributeError):
            pass
        res[ep] = {'record': os.path.join(live_root, ep, LIVE_RECORD), 'verdict': (live or {}).get('verdict'),
                   'brain_credited_for_recovery': (live or {}).get('brain_credited_for_recovery')}
    return res


def _write_summary(path, doc):
    """A run summary, replaced atomically (temp file, fsync, rename): an interrupted write leaves the earlier summary whole."""
    tmp = '%s.tmp-%d' % (path, os.getpid())
    with open(tmp, 'w') as f:
        json.dump(doc, f, indent=1, sort_keys=True)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, path)


def _read_summary(path):
    """The earlier summary of an --append run: {} only when the run has none yet. An unreadable one is refused, never read
    as empty (that would drop the earlier episodes and reset the executor-call total)."""
    try:
        with open(path) as f:
            doc = json.load(f)
    except FileNotFoundError:
        return {}
    except (OSError, ValueError) as e:
        raise SystemExit('refused: --append: %s is unreadable (%s): the run summary is damaged' % (path, type(e).__name__))
    if not isinstance(doc, dict):
        raise SystemExit('refused: --append: %s is unreadable (not an object): the run summary is damaged' % path)
    return doc


MARKER = 'APPENDED.json'      # <run>/<ep>/APPENDED.json: written last, only for an episode whose run fully succeeded
SCHEMA_MARKER = 'odys.integration.episode-appended.v1'


def _appended(evidence, out, ep, prev_b, prev_e):
    """Whether the run already holds a finished `ep` from the same sealed view: its success marker (written last, after its
    scorecard, the campaign scorecard recompute and the executor-call check passed) names it and its scorecard as it is
    now, and both summaries hold its row, bound to the view the pack's index names. A finished episode from another view
    is refused."""
    try:
        with open(os.path.join(out, ep, MARKER)) as f:
            mark = json.load(f)
    except (OSError, ValueError):
        return False
    card = os.path.join(out, ep, 'SCORECARD.json')
    row = next((r for r in prev_b.get('episodes', []) if r.get('episode_id') == ep), None)
    if not isinstance(mark, dict) or mark.get('schema') != SCHEMA_MARKER or mark.get('episode_id') != ep or row is None or \
            ep not in prev_e.get('views', {}) or not os.path.isfile(card) or mark.get('scorecard_sha256') != _sha256_file(card):
        return False
    with open(os.path.join(evidence, 'brain', 'BRAIN-INDEX.json')) as f:
        entry = next((e for e in json.load(f).get('episodes', []) if e.get('episode_id') == ep), {})
    if row.get('brainview_sha256') != entry.get('brainview_sha256') or mark.get('brainview_sha256') != entry.get('brainview_sha256'):
        raise SystemExit('refused: --append: the run already holds %s from another sealed view' % ep)
    return True


def _recheck(out, prev_e, episodes):
    """A retry of finished episodes: the campaign scorecard is recomputed and the executor-call check repeated. 0 or 1."""
    rc_c, _ = heavy([PY, '-I', '-B', EVALUATOR, 'campaign', out], os.path.join(out, 'evaluator', 'campaign.log'))
    total = prev_e.get('executor_factory_calls_total', 0)
    if total:
        print('REFUSED: the run called an executor %s times' % total, flush=True)
        return 1
    if rc_c != 0 or not os.path.isfile(os.path.join(out, 'CAMPAIGN-SCORECARD.json')):
        print('REFUSED: the campaign scorecard recompute failed (rc=%d)' % rc_c, flush=True)
        return 1
    print('the run already holds %s from the same sealed view: campaign scorecard recomputed' % ', '.join(sorted(episodes)), flush=True)
    return 0


def _set_aside(path, partial, name):
    """Move the output an interrupted append left to <run>.partial/<name>-N (beside the run, so the campaign scorecard,
    which reads every scorecard below the run, never counts it)."""
    os.makedirs(partial, mode=0o700, exist_ok=True)
    n = 1
    while os.path.lexists(os.path.join(partial, '%s-%d' % (name, n))):
        n += 1
    os.rename(path, os.path.join(partial, '%s-%d' % (name, n)))


def run_seq(evidence, out, episodes, blinding, candidate_b1b2=False, append=False, approve_high=None, mode=None, authority=None,
            campaign_record=None, live_root=None):
    """append: add the --only episodes to an existing run (an `odys run` campaign adds each sealed episode after its end). An
    episode the run already holds finished (its success marker <ep>/APPENDED.json, written last), from the same sealed
    view, is left as it is (a retried post-seal: only the campaign scorecard is recomputed and the executor-call check
    repeated); what an interrupted append of it left is set aside to <run>.partial and the episode runs again, its earlier
    summary rows replaced, never duplicated. The earlier episodes' outputs are never touched; the two summaries keep their
    earlier rows (an unreadable summary is refused); each append has its own governance state (_governance/<episodes>);
    the campaign scorecard is recomputed over every scorecard of the run.
    mode: the campaign's remediation mode, handed to governance by argument (seq_govern) and recorded.
    live_root: the live loop's records of the campaign (<post-seal dir>/live), handed to the evaluator only (seq_evaluate):
    the live record is a separate input, never a Brain, governance or sequence input; recorded in the evaluator summary.
    Exit 0 only when every sequence is valid, nothing in the run ever called an executor, every governed episode was
    evaluated and the campaign scorecard was recomputed."""
    evidence, out = os.path.abspath(os.path.expanduser(evidence)), os.path.abspath(os.path.expanduser(out))
    if out.startswith(REPO + os.sep):
        raise SystemExit('refused: --out must be outside the repository')
    live_root = os.path.abspath(os.path.expanduser(live_root)) if live_root else None
    prev_b = prev_e = {}
    if append:
        if not episodes:
            raise SystemExit('refused: --append adds the --only episodes to a run')
        prev_b = _read_summary(os.path.join(out, 'SUMMARY.brain.json'))
        prev_e = _read_summary(os.path.join(out, 'evaluator', 'SUMMARY.json'))
        finished = {ep for ep in episodes if _appended(evidence, out, ep, prev_b, prev_e)}
        if finished == set(episodes):
            return _recheck(out, prev_e, finished)
        episodes = set(episodes) - finished
        state_name = '+'.join(sorted(episodes))
        for path, name in [(os.path.join(out, ep), ep) for ep in sorted(episodes)] + \
                [(os.path.join(out, '_governance', state_name), '_governance-' + state_name)]:
            if os.path.lexists(path):
                _set_aside(path, out + '.partial', name)
        prev_b = dict(prev_b, episodes=[r for r in prev_b.get('episodes', []) if r.get('episode_id') not in episodes],
                      views={k: v for k, v in prev_b.get('views', {}).items() if k not in episodes})
        prev_e = dict(prev_e, **{k: {x: v for x, v in prev_e.get(k, {}).items() if x not in episodes}
                                 for k in ('views', 'governance', 'governance_actions', 'live')})
    elif os.path.exists(out) and os.listdir(out):
        raise SystemExit('refused: --out exists and is not empty (runs are write-once; --append adds episodes)')
    ds_ = read_pack_data_state(evidence)
    os.makedirs(out, exist_ok=append)
    sha = git_sha()
    dirty = bool(subprocess.run(['git', '-C', REPO, 'status', '--porcelain'], capture_output=True, text=True).stdout.strip())
    rows = seq_brain_side(evidence, out, episodes, sha, candidate_b1b2, **({'authority': authority} if authority else {}))
    views = {r['episode_id']: view_summary(r['view']) for r in rows}
    _write_summary(os.path.join(out, 'SUMMARY.brain.json'),           # Brain plane: no truth
                   {'schema': 'odys.integration.brain-summary.v2', 'data_state': ds_, 'source_git_sha': sha, 'dirty_tree': dirty,
                    'episodes': prev_b.get('episodes', []) + rows, 'views': dict(prev_b.get('views', {}), **views)})
    state = os.path.join('_governance', '+'.join(sorted(episodes))) if append else '_governance'
    t_gov = self_obs.now()                              # passive self-telemetry (never raises, never changes a record)
    gov, calls = seq_govern(out, rows, state, approve_high, mode, **({'campaign_record': campaign_record} if campaign_record else {}),
                            **({'authority': authority} if authority else {}))
    self_obs.stage('governance', t_gov, rows)
    ledger = os.path.join(out, state, 'GOVERNANCE-LEDGER.jsonl')
    t_ev = self_obs.now()
    ev, camp = seq_evaluate(evidence, out, rows, blinding, ledger=ledger if append and os.path.isfile(ledger) else None,
                            **({'live_root': live_root} if live_root else {}))
    self_obs.stage('evaluation', t_ev, rows)
    total = prev_e.get('executor_factory_calls_total', 0) + calls      # any executor call in the run fails it, always
    os.makedirs(os.path.join(out, 'evaluator'), exist_ok=True)
    blind = 'NOT_EVALUATED'
    if camp:
        with open(camp) as fh:
            blind = json.load(fh).get('blinding')       # the evaluator's own per-episode labels are authoritative
    evaluation = dict(ev, campaign_scorecard=camp)
    if 'evaluated' in (prev_e.get('evaluation') or {}):               # --append: counted over the whole run
        evaluation['evaluated'] = prev_e['evaluation']['evaluated'] + ev.get('evaluated', 0)
    _write_summary(os.path.join(out, 'evaluator', 'SUMMARY.json'),
                   {'schema': 'odys.integration.evaluation-summary.v2', 'blinding': blind, 'blinding_requested': blinding,
                    'blinding_note': 'blinding is the evaluator\'s per-episode label (blind only when requested, prospective, LIVE, '
                                     'without a timing side channel and with every decision sealed before truth was read); '
                                     'blinding_requested is what this run asked for',
                    'mode': mode, 'source_git_sha': sha,
                    'dirty_tree': dirty, 'executor_factory_calls_total': total,
                    'governance': dict(prev_e.get('governance', {}), **{ep: g.get('counts') for ep, g in gov.items()}),
                    'governance_actions': dict(prev_e.get('governance_actions', {}), **{ep: g.get('actions') for ep, g in gov.items()}),
                    'evaluation': evaluation,
                    'live': dict(prev_e.get('live', {}), **_live_summaries(out, rows, live_root)),
                    'views': dict(prev_e.get('views', {}), **views)})
    valid = sum(1 for r in rows if not r['contract_problems'])
    run_ok = total == 0 and camp is not None and not ev.get('campaign_failed')
    for r in rows:                                    # last: the success marker of each episode that fully succeeded
        card = os.path.join(out, r['episode_id'], 'SCORECARD.json')
        if run_ok and not r['contract_problems'] and r['episode_id'] not in ev.get('failed', []) and os.path.isfile(card):
            _write_summary(os.path.join(out, r['episode_id'], MARKER),
                           {'schema': SCHEMA_MARKER, 'episode_id': r['episode_id'], 'brainview_sha256': r.get('brainview_sha256'),
                            'scorecard_sha256': _sha256_file(card), 'campaign_scorecard': camp})
    print('SUMMARY sequences %d/%d VALID; executor_factory_calls %d (run total %d); %s' % (valid, len(rows), calls, total, ev),
          flush=True)
    self_obs.flush_run(out)                             # last, after every record: ODYS's own telemetry (self-telemetry/)
    return 0 if valid == len(rows) and total == 0 and not ev.get('failed') and not ev.get('campaign_failed') else 1


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    q = sub.add_parser('run-seq')
    q.add_argument('--evidence', required=True)
    q.add_argument('--out', required=True)
    q.add_argument('--only', nargs='*')
    q.add_argument('--blinding', choices=('NON_BLIND', 'BLIND_CANDIDATE'), default='NON_BLIND',
                   help='requested label, recorded as blinding_requested and passed to the evaluator (--request-blind), '
                        'which grants BLIND_CANDIDATE only under its own rule')
    q.add_argument('--append', action='store_true', help='add the --only episodes to the existing run in --out')
    q.add_argument('--approve-high', choices=('auto',), help="the campaign's explicit flag, handed to governance")
    q.add_argument('--mode', choices=('auto', 'observe'), help="the campaign's remediation mode, handed to governance by argument")
    q.add_argument('--brain-candidate-b1b2', action='store_true',
                   help='offline replay only: run the Brain with the CANDIDATE rules B1/B2 (default OFF = frozen Brain)')
    g = q.add_mutually_exclusive_group()
    g.add_argument('--authority', help="the campaign's pinned model authority file (MODEL-AUTHORITY.campaign.json), handed to "
                                       "the Brain; omitted, the Brain reads the committed default")
    g.add_argument('--authority-shadow', action='store_true',
                   help="every model stream SHADOW: the campaign's evaluator authority could not be pinned")
    q.add_argument('--campaign-record', help="the campaign's CAMPAIGN.json (<store>/campaigns/<id>/), handed to governance with "
                                             "--authority: a MODEL_AUTHORITY action basis counts only when the record pinned "
                                             "that campaign's own pin and --authority is that pin (otherwise refused)")
    q.add_argument('--live-root', help="the live loop's records of the campaign (<post-seal dir>/live): each episode's "
                                       "<live-root>/<ep>/LIVE-LOOP.json goes to the evaluator only, as a separate input")
    a = ap.parse_args(argv)
    return run_seq(a.evidence, a.out, set(a.only or ()), a.blinding, a.brain_candidate_b1b2, a.append, a.approve_high, a.mode,
                   AUTHORITY_SHADOW if a.authority_shadow else a.authority, a.campaign_record,
                   **({'live_root': a.live_root} if a.live_root else {}))


if __name__ == '__main__':
    sys.exit(main())
