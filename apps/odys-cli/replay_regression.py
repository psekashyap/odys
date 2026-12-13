"""Replay regression (stdlib): re-run THIS checkout's post-seal Brain sequence and evaluator over the sealed episodes of
`odys run` campaigns, and score every decision against its truth. Every Brain change is judged on it before a live run.

  run     for every VALID_EPISODE of the campaigns under ODYS_POST_SEAL_ROOT (or --campaign ID ...), pipeline.py run-seq
          (model scores, the Brain sequence, governance with no executor, the evaluator) over the RECORDED evidence pack
          into a NEW directory <out>/<campaign_id>/run; the recorded outputs, the store and the cluster are never written
          or touched. Workers run in parallel, each under its own heavy lock file (ODYS_HEAVY_LOCK).
  score   per-episode and per-scenario metrics from the replayed records -> <out>/REGRESSION.json (and a table):
          detected (the evaluator's detection verdict and delay), false incident (an incident open before the fault:
          FALSE_POSITIVE_BEFORE_INJECTION or a PRE_FAULT decision that is not NO_INCIDENT), root cause top-1 (the first
          fault-time decision's component CORRECT at rank 1; also at any decision), correct action proposed (a RECOMMEND
          the evaluator judged APPROPRIATE).
  compare two REGRESSION.json (or two LIVE-REGRESSION.json): per scenario baseline -> after, and every episode whose
          false incidents rose.

  run-live    the LIVE-VIEW mode: for every VALID_EPISODE, the Brain step of the live loop (odys_brain.sequence.live_step,
          as apps/odys-cli/live_loop.py brain-step runs it: the view verified against its LIVE-INDEX sha256, the tick's
          recorded SHADOW model scores, the committed model authority) over the RECORDED live views of the episode
          (<lane root>/<ep>/live-NNNN.brainview[-5s].json), in order, on exactly the ticks at which the live loop ran
          the Brain (the recorded <post-seal>/<cid>/live/<ep>/NNNN/OBSERVATION.json with a brain entry, its view_used),
          with a fresh sequence state carried from tick to tick under <out>/<cid>/live/<ep>/ (never the recorded dirs).
          --brain-app DIR replays another Brain source (e.g. an archive of the baseline commit's apps/odys-brain,
          contracts and apps/odys-models/MODEL-AUTHORITY.json); default this checkout's. Governance and execution are not
          replayed: the recorded views already hold whatever the live run executed (counterfactual after an execution).
  score-live  per-episode and per-scenario live metrics -> <out>/LIVE-REGRESSION.json, against the truth of the episode's
          post-seal evaluator records (eval-seq/SEQUENCE-EVALUATION.json truth.onset_at / removed_at and
          decisions[].action.expected; the store's targets.json and fault journal when the episode has no evaluation):
          detected (the live incident opened at a cutoff inside [onset, removed]; delay = cutoff - onset), false incident
          (the live incident opened at a cutoff before onset), top-1 (the leading hypothesis' owner service is a truth
          target service, at the first fault-time decision / at any), correct action (a fault-time RECOMMEND whose
          selected action is an expected action on its expected target; the expected action of each recorded step is
          re-derived by THIS checkout's evaluator rule, factory/decision_eval.expected_action, from the step's family and
          recorded catalogued remediation, so the live score follows the same rule as the sealed replay).
  conformance  re-run tools/formal/conform.py (this checkout) over each sealed episode's RECORDED post-seal journals into a
          NEW directory: <out>/<campaign_id>/run/<ep>/CONFORMANCE.json and <out>/CONFORMANCE-RESCORE.json (recorded result
          beside the new one). Refused inside the post-seal root or the store; the recorded CONFORMANCE.json is never written.

  pod-crash-effect  re-judge the F-POD-CRASH effect of every recorded episode in the store (standalone pod-crash and every
          compound with a pod-crash member) under the effect rule of the build: OBSERVED when the Kubernetes plane shows the
          target pod terminated and replaced (a new UID) inside the fault window, a failed call during the outage being
          additional evidence, not a requirement. The plane record is the episode's own: the fault journal (applied_at,
          the crashed pod's UID as target_identity, removed_at = the Ready instant of a pod with a new UID outside the
          pre-crash serving set, as the provider dates it) and the final log-capture pod list (the crashed UID deleted,
          a replacement pod of the same Deployment with another UID). The harness window is [applied_at, removed_at].
          Read-only: writes only <out>/POD-CRASH-EFFECT.json.

  compound-member-effect  re-judge the effect of every recorded fault whose target an ODYS remediation replaced inside its
          planned interval (its journal's replaced_by_remediation), under the harness rule of the build: the member is read
          on the instance it was applied to up to the remediation, so its effect is OBSERVED when the episode's own sealed
          live decisions carry telemetry evidence of the fault on its target service (a "confirmed above its baseline band"
          or STRONG post-onset summary naming the service, or a caller's call slot to it, as the harness reads a service's
          effect through its callers) at a data cutoff inside [applied_at, remediation at); without
          such evidence it stays UNVERIFIABLE (TARGET_REPLACED), as before. Read-only: writes <out>/COMPOUND-MEMBER-EFFECT.json.

  python3 -I -B apps/odys-cli/replay_regression.py pod-crash-effect --out DIR [--store DIR]
  python3 -I -B apps/odys-cli/replay_regression.py compound-member-effect --out DIR [--store DIR] [--post-seal-root DIR]
  python3 -I -B apps/odys-cli/replay_regression.py run --out DIR [--jobs 4] [--campaign ID ...]
  python3 -I -B apps/odys-cli/replay_regression.py score --out DIR
  python3 -I -B apps/odys-cli/replay_regression.py run-live --out DIR [--jobs 6] [--campaign ID ...] [--brain-app DIR]
  python3 -I -B apps/odys-cli/replay_regression.py score-live --out DIR
  python3 -I -B apps/odys-cli/replay_regression.py compare BASE/REGRESSION.json AFTER/REGRESSION.json
  python3 -I -B apps/odys-cli/replay_regression.py conformance --out DIR [--campaign ID ...] [--policy PATH]
"""
import argparse
import concurrent.futures
import json
import os
import subprocess
import sys
import time
from collections import Counter, defaultdict

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, REPO)
from factory import local_env  # noqa: E402

DETECTED = ('DETECTED_DURING_FAULT', 'DETECTED_WITHIN_TIMESTAMP_RESOLUTION', 'DETECTED_ON_PRE_INJECTION_SIGNAL',
            'DETECTED_AFTER_REMOVAL')
SCHEMA = 'odys.replay-regression.v1'


def _load(p):
    try:
        with open(p) as f:
            return json.load(f)
    except (OSError, ValueError):
        return None


def episodes(store, psr, only=None):
    """[(campaign_id, episode_id, scenario, campaign_path)] of every VALID_EPISODE with a recorded evidence pack."""
    out = []
    root = os.path.join(store, 'campaigns')
    for cid in sorted(os.listdir(root)) if os.path.isdir(root) else []:
        if only and cid not in only:
            continue
        cpath = os.path.join(root, cid, 'CAMPAIGN.json')
        c = _load(cpath) or {}
        for e in c.get('episodes') or []:
            ep = e.get('episode_id')
            if e.get('result') == 'VALID_EPISODE' and ep and os.path.isdir(os.path.join(psr, cid, 'evidence')):
                out.append((cid, ep, e.get('scenario'), cpath))
    return out


def run_argv(store, psr, cid, ep, cpath, out):
    """The post-seal `run` step of local_env.post_seal_steps for this episode, reading the recorded evidence, live records
    and campaign authority pin, writing under out/<cid>."""
    c = _load(cpath) or {}
    pin = os.path.join(psr, cid, local_env.AUTHORITY_PIN)
    auth = pin if (c.get('authority') or {}).get('status') == 'PINNED' and os.path.isfile(pin) else local_env.AUTHORITY_SHADOW
    o = os.path.join(out, cid)
    argv = dict(local_env.post_seal_steps(store, cpath, ep, o, mode=c.get('mode'), authority=auth,
                                          campaign_record=True))['run']
    argv[argv.index('--evidence') + 1] = os.path.join(psr, cid, 'evidence')
    argv[argv.index('--live-root') + 1] = os.path.join(psr, cid, 'live')
    return argv


def run_one(job, store, psr, out, timeout_s):
    slot, (cid, ep, scen, cpath) = job
    os.makedirs(os.path.join(out, cid), mode=0o700, exist_ok=True)
    log = os.path.join(out, cid, 'run-seq.log')
    env = dict(os.environ, ODYS_HEAVY_LOCK=os.path.join(out, '.heavy-%d.lock' % slot))
    t0 = time.time()
    with open(log, 'w') as f:
        try:
            rc = subprocess.run(run_argv(store, psr, cid, ep, cpath, out), cwd=REPO, env=env, stdout=f, stderr=subprocess.STDOUT,
                                stdin=subprocess.DEVNULL, timeout=timeout_s).returncode
        except subprocess.TimeoutExpired:
            rc = 'TIMEOUT'
    return {'campaign_id': cid, 'episode_id': ep, 'scenario': scen, 'rc': rc, 'wall_s': round(time.time() - t0, 1), 'log': log}


def cmd_run(a):
    store, psr = os.path.expanduser(a.store), os.path.expanduser(a.post_seal_root)
    if os.path.lexists(a.out):
        sys.exit('refused: %s exists (every replay writes a new directory)' % a.out)
    os.makedirs(a.out, mode=0o700)
    eps = episodes(store, psr, set(a.campaign or []))
    rev = subprocess.run(['git', 'rev-parse', 'HEAD'], cwd=REPO, capture_output=True, text=True).stdout.strip()
    dirty = bool(subprocess.run(['git', 'status', '--porcelain', '--untracked-files=no'], cwd=REPO, capture_output=True,
                                text=True).stdout.strip())
    print('replaying %d episodes with %s%s, %d jobs -> %s' % (len(eps), rev[:12], ' (uncommitted changes)' if dirty else '',
                                                               a.jobs, a.out), flush=True)
    res = []
    with concurrent.futures.ThreadPoolExecutor(a.jobs) as pool:
        jobs = [(i % a.jobs, e) for i, e in enumerate(eps)]
        for r in pool.map(lambda j: run_one(j, store, psr, a.out, a.timeout_s), jobs):
            print('  %-7s %s %s rc=%s %ss' % (r['scenario'], r['campaign_id'], r['episode_id'], r['rc'], r['wall_s']), flush=True)
            res.append(r)
    with open(os.path.join(a.out, 'RUN.json'), 'w') as f:
        json.dump({'schema': SCHEMA + '.run', 'source_revision': rev, 'uncommitted_changes': dirty, 'episodes': res}, f, indent=1)
    cmd_score(a)


def episode_metrics(out, cid, ep, scen):
    run = os.path.join(out, cid, 'run', ep)
    sc = _load(os.path.join(run, 'SCORECARD.json'))
    se = _load(os.path.join(run, 'eval-seq', 'SEQUENCE-EVALUATION.json'))
    m = {'campaign_id': cid, 'episode_id': ep, 'scenario': scen, 'scored': bool(sc and se)}
    if not m['scored']:
        return m
    if se.get('control'):
        # a healthy control (no fault): every incident the Brain opened is a false one (factory/control_eval.py)
        c = se['control'].get('counts') or {}
        m.update(control=True, detection=None, delay_s=None, detected=False, top1_first=False, top1_any=False, action_correct=False,
                 false_incident=bool(c.get('false_incidents_post_seal_sequence')),
                 pre_fault_incident_decisions=c.get('false_incidents_post_seal_sequence', 0),
                 false_actions=c.get('false_actions_post_seal_sequence', 0), decisions=c.get('decisions_post_seal_sequence', 0),
                 verdict=sc.get('verdict'), reasons=sc.get('reasons'))
        return m
    det = sc.get('detection') or {}
    decs = se.get('decisions') or []
    fault = [d for d in decs if d.get('phase') == 'FAULT_ACTIVE']
    pre = [d for d in decs if d.get('phase') == 'PRE_FAULT' and (d.get('action') or {}).get('outcome') != 'NO_INCIDENT']

    def top1(d):
        c = d.get('component') or {}
        return c.get('class') == 'CORRECT' and c.get('rank') == 1
    recs = [(d.get('action') or {}) for d in decs if (d.get('action') or {}).get('outcome') == 'RECOMMEND']
    m.update(detection=det.get('verdict'), delay_s=det.get('delay_s'), detected=det.get('verdict') in DETECTED,
             false_incident=det.get('verdict') == 'FALSE_POSITIVE_BEFORE_INJECTION' or bool(pre), pre_fault_incident_decisions=len(pre),
             decisions=len(decs), outcomes=dict(Counter((d.get('action') or {}).get('outcome') for d in decs)),
             top1_first=bool(fault) and top1(fault[0]), top1_any=any(top1(d) for d in fault),
             expected_actions=sorted({x.get('expected_action') for d in decs for x in (d.get('action') or {}).get('expected') or []
                                      if x.get('expected_action')}),
             recommended=sorted({'%s %s %s' % (r.get('recommended_action'), r.get('recommended_target'), r.get('verdict')) for r in recs}),
             action_correct=any(r.get('verdict') == 'APPROPRIATE' for r in recs), verdict=sc.get('verdict'), reasons=sc.get('reasons'))
    return m


def cmd_score(a):
    run = _load(os.path.join(a.out, 'RUN.json')) or {}
    rows = [episode_metrics(a.out, e['campaign_id'], e['episode_id'], e['scenario']) for e in run.get('episodes') or []]
    per = defaultdict(lambda: Counter())
    for r in rows:
        p = per[r['scenario']]
        p['episodes'] += 1
        for k in ('scored', 'detected', 'false_incident', 'top1_first', 'top1_any', 'action_correct'):
            p[k] += int(bool(r.get(k)))
    doc = {'schema': SCHEMA, 'source_revision': run.get('source_revision'), 'uncommitted_changes': run.get('uncommitted_changes'),
           'episodes': rows, 'scenarios': {k: dict(v) for k, v in sorted(per.items())}}
    with open(os.path.join(a.out, 'REGRESSION.json'), 'w') as f:
        json.dump(doc, f, indent=1, sort_keys=True)
    print(table(doc))


COLS = ('episodes', 'scored', 'detected', 'false_incident', 'top1_first', 'top1_any', 'action_correct')


def table(doc):
    lines = ['| Scenario | ' + ' | '.join(COLS) + ' |', '|---' * (len(COLS) + 1) + '|']
    tot = Counter()
    for s, v in doc['scenarios'].items():
        lines.append('| %s | %s |' % (s, ' | '.join(str(v.get(k, 0)) for k in COLS)))
        tot.update(v)
    lines.append('| all | %s |' % ' | '.join(str(tot.get(k, 0)) for k in COLS))
    return '\n'.join(lines)


def cmd_compare(a):
    b, x = _load(a.base), _load(a.after)
    lines = ['| Scenario | ' + ' | '.join(COLS[2:]) + ' |', '|---' * (len(COLS) - 1) + '|']
    for s in sorted(set(b['scenarios']) | set(x['scenarios'])):
        vb, vx = b['scenarios'].get(s, {}), x['scenarios'].get(s, {})
        lines.append('| %s | %s |' % (s, ' | '.join('%s -> %s' % (vb.get(k, 0), vx.get(k, 0)) for k in COLS[2:])))
    print('\n'.join(lines))
    bi = {r['episode_id']: r for r in b['episodes']}
    worse = [r['episode_id'] for r in x['episodes'] if r.get('false_incident') and not (bi.get(r['episode_id']) or {}).get('false_incident')]
    print('\nfalse incidents raised in: %s' % (', '.join(worse) or 'none'))
    return 1 if worse else 0


# ------------------------------------------------------------------------------------------------ live-view mode
LIVE_SCHEMA = 'odys.replay-regression.live.v1'
BRAIN_APP = os.path.join(REPO, 'apps', 'odys-brain')


def live_episode(brain_app, lane, rec, out, ep):
    """One episode's live Brain sequence over its recorded live views (its own process: --brain-app decides which Brain
    is imported). Writes <out>/NNNN/{decision,trace,state}.json and <out>/LIVE-REPLAY.json."""
    sys.path.insert(0, os.path.abspath(brain_app))
    from odys_brain import authority as authority_mod, sequence as seqmod  # noqa: E402
    from odys_brain.decide import decide  # noqa: E402
    from odys_brain.view import load_scores, load_view  # noqa: E402
    os.makedirs(out, mode=0o700, exist_ok=False)
    with open(os.path.join(lane, 'LIVE-INDEX.jsonl')) as f:
        idx = [json.loads(x) for x in f if x.strip()]
    state, prev, rows = None, None, []
    auth = authority_mod.default()
    obs_of = {e['seq']: _load(os.path.join(rec, '%04d' % e['seq'], 'OBSERVATION.json')) or {} for e in idx}
    # the ticks at which the live loop ran the Brain; an episode whose loop never ran it (an early-cycle loop that
    # followed the lane but decided nothing) is replayed on every indexed view, the 5 s view when present, no scores
    loop_ran = any(isinstance(o.get('brain'), dict) for o in obs_of.values())
    for e in idx:
        seq = e['seq']
        obs = obs_of[seq]
        if loop_ran and (obs.get('status') != 'OK' or not isinstance(obs.get('brain'), dict)):
            continue        # the live loop did not run the Brain on this view
        if not loop_ran:
            obs = {'brain': {'mode': 'SHADOW'}, 'data_state': 'LIVE', 'view_used': '5s'}
        if state is None:
            state = seqmod.new_live_state(ep, obs['brain'].get('mode') or 'SHADOW', obs.get('data_state') or 'LIVE')
        use5 = obs.get('view_used') == '5s' and e.get('brain_5s')
        vf, sha = (e['brain_5s']['file'], e['brain_5s']['sha256']) if use5 else (e['file'], e['sha256'])
        view, prov = load_view(os.path.join(lane, vf), expected_sha256=sha)
        sd = os.path.join(rec, '%04d' % seq, 'models', 'scores')
        scores = load_scores(sd)[0] if os.path.isdir(sd) else []
        r = seqmod.live_step(view, prov, state, prev, decide, scores=scores, authority=auth)
        del view
        if r is None:
            continue
        d, tr, _, state = r
        prev = d if state.get('previous_decision_sha256') else None
        w = os.path.join(out, '%04d' % seq)
        os.makedirs(w)
        for name, obj in (('decision', d), ('trace', tr), ('state', state)):
            with open(os.path.join(w, name + '.json'), 'w') as f:
                json.dump(obj, f, indent=1, sort_keys=True)
        lead = next((h for h in d['hypotheses'] if h['status'] == 'LEADING'), None)
        sel = next((x for x in d['candidate_actions'] if x['status'] == 'SELECTED'), None)
        rows.append({'seq': seq, 'cutoff': d['data_cutoff'], 'incident': d['incident']['incident_id'].startswith('inc-'),
                     'opened_at': d['incident']['opened_at'], 'outcome': d['outcome']['kind'],
                     'grade': d['confidence']['evidence_grade'],
                     'leader': lead and lead['hypothesis_id'], 'leader_component': lead and lead['suspected_component'],
                     'leader_posterior': lead and lead['posterior'],
                     'selected': sel and {'kind': sel['kind'], 'target': sel['target']},
                     'refusal_reason': d['outcome'].get('refusal_reason')})
    with open(os.path.join(out, 'LIVE-REPLAY.json'), 'w') as f:
        json.dump({'schema': LIVE_SCHEMA + '.episode', 'episode_id': ep, 'brain_app': os.path.abspath(brain_app),
                   'ticks': 'LOOP_TICKS' if loop_ran else 'EVERY_INDEXED_VIEW (the live loop decided nothing)',
                   'decisions': rows}, f, indent=1)
    return 0


def run_live_one(job, a, psr, out):
    cid, ep, scen, _ = job
    lane = os.path.join(os.path.expanduser(a.lane_root), ep)
    w = os.path.join(out, cid, 'live', ep)
    os.makedirs(os.path.dirname(w), mode=0o700, exist_ok=True)
    log = os.path.join(out, cid, 'live-%s.log' % ep)
    t0 = time.time()
    if not os.path.isfile(os.path.join(lane, 'LIVE-INDEX.jsonl')):
        return {'campaign_id': cid, 'episode_id': ep, 'scenario': scen, 'rc': 'NO_LIVE_VIEWS', 'wall_s': 0.0}
    with open(log, 'w') as f:
        try:
            rc = subprocess.run([sys.executable, '-I', '-B', os.path.abspath(__file__), 'live-episode', '--brain-app',
                                 os.path.expanduser(a.brain_app), '--lane', lane, '--rec', os.path.join(psr, cid, 'live', ep),
                                 '--out', w, '--episode', ep], cwd=REPO, stdout=f, stderr=subprocess.STDOUT,
                                stdin=subprocess.DEVNULL, timeout=a.timeout_s).returncode
        except subprocess.TimeoutExpired:
            rc = 'TIMEOUT'
    return {'campaign_id': cid, 'episode_id': ep, 'scenario': scen, 'rc': rc, 'wall_s': round(time.time() - t0, 1), 'log': log}


def cmd_run_live(a):
    store, psr = os.path.expanduser(a.store), os.path.expanduser(a.post_seal_root)
    if os.path.lexists(a.out):
        sys.exit('refused: %s exists (every replay writes a new directory)' % a.out)
    os.makedirs(a.out, mode=0o700)
    eps = episodes(store, psr, set(a.campaign or []))
    print('live-view replay of %d episodes with the Brain at %s, %d jobs -> %s' % (len(eps), a.brain_app, a.jobs, a.out),
          flush=True)
    res = []
    with concurrent.futures.ThreadPoolExecutor(a.jobs) as pool:
        for r in pool.map(lambda j: run_live_one(j, a, psr, a.out), eps):
            print('  %-7s %s %s rc=%s %ss' % (r['scenario'], r['campaign_id'], r['episode_id'], r['rc'], r['wall_s']), flush=True)
            res.append(r)
    rev = subprocess.run(['git', 'rev-parse', 'HEAD'], cwd=REPO, capture_output=True, text=True).stdout.strip()
    with open(os.path.join(a.out, 'RUN-LIVE.json'), 'w') as f:
        json.dump({'schema': LIVE_SCHEMA + '.run', 'brain_app': os.path.abspath(os.path.expanduser(a.brain_app)),
                   'tool_revision': rev, 'episodes': res}, f, indent=1)
    cmd_score_live(a)


def _ts(s):
    """RFC 3339 UTC (any fractional precision) -> epoch seconds."""
    import calendar
    base, _, frac = s.rstrip('Z').partition('.')
    return calendar.timegm(time.strptime(base, '%Y-%m-%dT%H:%M:%S')) + (float('0.' + frac) if frac else 0.0)


def expected_action(x, truth):
    """The expected action of one recorded expected entry under this checkout's evaluator rule (decision_eval.expected_action:
    the catalogued remediation's action, or escalate for a provider-latency family); the recorded value when the record does
    not name the step's family or catalogued remediation."""
    from factory import decision_eval as de
    fam = next((s.get('family') for s in truth.get('steps') or [] if s.get('step_id') == x.get('step_id')), None)
    rem = x.get('catalogued_remediation')
    if fam is None or rem not in de.CATALOGUE_TO_ACTION:
        return x.get('expected_action')
    return de.expected_action(fam, rem)


def live_truth(psr, store, cid, ep):
    """{'onset', 'removed', 'targets', 'expected', 'source'} of one episode (scoring only; never a Brain input)."""
    se = _load(os.path.join(psr, cid, 'run', ep, 'eval-seq', 'SEQUENCE-EVALUATION.json'))
    if se and se.get('control'):
        return {'onset': None, 'removed': None, 'targets': [], 'expected': [], 'control': True, 'source': 'SEQUENCE-EVALUATION'}
    if se and (se.get('truth') or {}).get('onset_at'):
        tr = se['truth']
        exp = {(expected_action(x, tr), x.get('target')) for d in se.get('decisions') or []
               for x in (d.get('action') or {}).get('expected') or []}
        return {'onset': _ts(tr['onset_at']), 'removed': _ts(tr['removed_at']) if tr.get('removed_at') else None,
                'targets': sorted({t for _, t in exp if t}), 'expected': sorted([x, t] for x, t in exp if x and t),
                'source': 'SEQUENCE-EVALUATION'}
    tg = _load(os.path.join(store, 'runs', ep, 'inputs', 'targets.json')) or {}
    faults = (tg.get('episode') or {}).get('faults') or {}
    jdir = os.path.join(store, 'runs', ep, 'state', 'run', 'journal', ep)
    js = [_load(os.path.join(jdir, f)) or {} for f in (sorted(os.listdir(jdir)) if os.path.isdir(jdir) else [])]
    app = [_ts(j['applied_at']) for j in js if j.get('applied_at')]
    rem = [_ts(j['removed_at']) for j in js if j.get('removed_at')]
    return {'onset': min(app) if app else None, 'removed': max(rem) if rem else None,
            'targets': sorted({f.get('service') for f in faults.values() if f.get('service')}), 'expected': [],
            'source': 'STORE_JOURNAL (no evaluation record)'}


def live_metrics(out, psr, store, cid, ep, scen):
    rp = _load(os.path.join(out, cid, 'live', ep, 'LIVE-REPLAY.json'))
    tr = live_truth(psr, store, cid, ep)
    m = {'campaign_id': cid, 'episode_id': ep, 'scenario': scen, 'scored': False, 'truth': tr}
    if rp is not None and tr.get('control'):
        # a healthy control: any live incident is a false one, any recommended action a false action
        inc = [r for r in rp['decisions'] if r['incident']]
        m.update(scored=True, control=True, decisions=len(rp['decisions']), incident_decisions=len(inc),
                 opened_cutoff=inc[0]['cutoff'] if inc else None, delay_s=None, detected=False, false_incident=bool(inc),
                 top1_first=False, top1_any=False, action_correct=False,
                 false_actions=sum(1 for r in rp['decisions'] if r['outcome'] == 'RECOMMEND'), ticks=rp.get('ticks'))
        return m
    if rp is None or tr['onset'] is None:
        return m
    on, rm = tr['onset'], tr['removed'] or float('inf')
    inc = [r for r in rp['decisions'] if r['incident']]
    first = inc[0] if inc else None
    fault = [r for r in inc if on <= _ts(r['cutoff']) <= rm]
    exp = {tuple(x) for x in tr['expected']}

    def svc_of(comp):
        return (comp or '').split('/')[0]

    def top1(r):
        return svc_of(r['leader_component']) in tr['targets']

    def action_ok(r):
        s = r.get('selected') or {}
        tgt = s.get('target') or ''
        svc = tgt.split('/', 1)[1] if tgt.startswith('deployment/') else svc_of(r['leader_component'])
        return r['outcome'] == 'RECOMMEND' and (s.get('kind'), svc) in exp
    opened = _ts(first['cutoff']) if first else None
    m.update(scored=True, decisions=len(rp['decisions']), incident_decisions=len(inc),
             opened_cutoff=first and first['cutoff'], delay_s=round(opened - on, 1) if first else None,
             detected=bool(first) and on <= opened <= rm, false_incident=bool(first) and opened < on,
             top1_first=bool(fault) and top1(fault[0]), top1_any=any(top1(r) for r in fault),
             action_correct=any(action_ok(r) for r in fault),
             outcomes=dict(Counter(r['outcome'] for r in fault)),
             first_fault_decision=fault[0] if fault else None,
             ticks=rp.get('ticks'), recommended=sorted({'%s %s' % (r['selected']['kind'], r['selected']['target']) for r in fault
                                 if r['outcome'] == 'RECOMMEND' and r.get('selected')}))
    return m


def cmd_score_live(a):
    store, psr = os.path.expanduser(a.store), os.path.expanduser(a.post_seal_root)
    run = _load(os.path.join(a.out, 'RUN-LIVE.json')) or {}
    rows = [live_metrics(a.out, psr, store, e['campaign_id'], e['episode_id'], e['scenario']) for e in run.get('episodes') or []]
    per = defaultdict(lambda: Counter())
    for r in rows:
        p = per[r['scenario']]
        p['episodes'] += 1
        for k in ('scored', 'detected', 'false_incident', 'top1_first', 'top1_any', 'action_correct'):
            p[k] += int(bool(r.get(k)))
    doc = {'schema': LIVE_SCHEMA, 'brain_app': run.get('brain_app'), 'episodes': rows,
           'scenarios': {k: dict(v) for k, v in sorted(per.items())}}
    with open(os.path.join(a.out, 'LIVE-REGRESSION.json'), 'w') as f:
        json.dump(doc, f, indent=1, sort_keys=True)
    print(table(doc))


CONFORM_PY = os.path.join(REPO, 'tools', 'formal', 'conform.py')


def _inside(path, root):
    p, r = os.path.realpath(path), os.path.realpath(root)
    return p == r or p.startswith(r + os.sep)


def conform_argv(store, psr, cid, ep, out, policy=None):
    """tools/formal/conform.py check of one sealed episode over its RECORDED post-seal journals (<psr>/<cid>: run/_governance,
    approvals, connector states, and the live journals its live/<ep>/LIVE-LOOP.json names), with the STOP latches the
    post-seal conformance step passes (every cluster store of the campaign and the base store), writing only
    <out>/<cid>/run/<ep>/CONFORMANCE.json."""
    from factory import store as store_mod
    c = _load(os.path.join(store, 'campaigns', cid, 'CAMPAIGN.json')) or {}
    stores = {local_env.cluster_store(store, x['name']) for x in c.get('clusters') or () if isinstance(x, dict) and x.get('name')}
    argv = [sys.executable, '-I', '-B', CONFORM_PY, 'check', '--episode', ep, '--post-seal', os.path.join(psr, cid),
            '--write', os.path.join(out, cid, 'run', ep, 'CONFORMANCE.json')]
    for st in sorted(stores | {os.path.abspath(store)}):
        argv += ['--stop', store_mod.paths(st)['stop']]
    return argv + (['--policy', policy] if policy else [])


def cmd_conformance(a, launch=None):
    """Re-score conformance over the recorded post-seal directories into a NEW place: <out>/<cid>/run/<ep>/CONFORMANCE.json
    per sealed episode and <out>/CONFORMANCE-RESCORE.json (the recorded result beside the new one). Refused when <out> lies
    inside the post-seal root or the store, or when a CONFORMANCE.json is already there: recorded evidence is never written.
    --policy names the remediation policy the episodes' own verdicts were made under, when it is not the checkout's."""
    store, psr = os.path.expanduser(a.store), os.path.expanduser(a.post_seal_root)
    for root in (psr, store):
        if _inside(a.out, root):
            sys.exit('refused: %s is inside %s (recorded evidence is never re-scored in place)' % (a.out, root))
    launch = launch or (lambda argv: subprocess.run(argv, cwd=REPO, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                                    stdin=subprocess.DEVNULL, text=True, timeout=a.timeout_s).returncode)
    rows = []
    for cid, ep, scen, _ in episodes(store, psr, set(a.campaign or [])):
        dst = os.path.join(a.out, cid, 'run', ep, 'CONFORMANCE.json')
        if os.path.lexists(dst):
            sys.exit('refused: %s exists (every re-score writes a new file)' % dst)
        os.makedirs(os.path.dirname(dst), mode=0o700, exist_ok=True)
        rc = launch(conform_argv(store, psr, cid, ep, a.out, a.policy))
        before, after = _load(os.path.join(psr, cid, 'run', ep, 'CONFORMANCE.json')) or {}, _load(dst) or {}
        rows.append({'campaign_id': cid, 'episode_id': ep, 'scenario': scen, 'rc': rc,
                     'recorded': {'result': before.get('result'), 'steps_checked': before.get('steps_checked'),
                                  'reason': before.get('reason')},
                     'rescored': {'result': after.get('result'), 'steps_checked': after.get('steps_checked'),
                                  'violations': len(after.get('violations') or []), 'reason': after.get('reason'), 'path': dst}})
        print('  %-7s %s %s %s -> %s' % (scen, cid, ep, before.get('result'), after.get('result')), flush=True)
    os.makedirs(a.out, mode=0o700, exist_ok=True)
    rev = subprocess.run(['git', 'rev-parse', 'HEAD'], cwd=REPO, capture_output=True, text=True).stdout.strip()
    with open(os.path.join(a.out, 'CONFORMANCE-RESCORE.json'), 'w') as f:
        json.dump({'schema': SCHEMA + '.conformance', 'source_revision': rev, 'policy': a.policy, 'episodes': rows}, f, indent=1)
    return 1 if any(r['rescored']['result'] == 'VIOLATION' for r in rows) else 0


def _deployment(pod_name):
    """A Deployment pod's owner name: <deployment>-<replicaset hash>-<suffix>."""
    return pod_name.rsplit('-', 2)[0] if pod_name.count('-') >= 2 else None


def pod_crash_effect(run_dir, ep):
    """The F-POD-CRASH effect of one recorded episode, as recorded and under the plane rule; None without a pod crash."""
    st = os.path.join(run_dir, 'state')
    j = _load(os.path.join(st, 'run', 'journal', ep, 'F-POD-CRASH.json'))
    if not j:
        return None
    recorded, scenario = None, None
    try:
        with open(os.path.join(st, 'experiment.log')) as f:
            for line in f:
                cols = line.rstrip('\n').split('\t')
                if cols[:2] == ['fault', 'F-POD-CRASH'] and len(cols) >= 5:
                    recorded = cols[4]
                elif line.startswith('scenario:'):
                    scenario = line.split(':', 1)[1].strip()
    except OSError:
        pass
    pods = []
    logs = os.path.join(st, 'run', 'logs', 'episodes')
    for name in sorted(os.listdir(logs)) if os.path.isdir(logs) else ():
        if name.endswith('-phase-final-log-capture-diagnostics.json'):
            pods = (_load(os.path.join(logs, name)) or {}).get('pods') or []
    uid = j.get('target_identity') if j.get('target_identity_known') else None
    crashed = [p for p in pods if uid and p.get('uid') == uid]
    dep = _deployment(crashed[0]['name']) if crashed else None
    replacements = sorted(p['uid'] for p in pods if dep and p.get('uid') and p['uid'] != uid and not p.get('deleted')
                          and _deployment(p.get('name', '')) == dep)
    applied, removed = [_ts(j[k]) if j.get(k) else None for k in ('applied_at', 'removed_at')]
    checks = {
        'actuation_applied': j.get('actuation') == 'APPLIED',
        'crashed_uid_known': bool(uid),
        'crashed_pod_terminated': bool(crashed) and all(p.get('deleted') for p in crashed),
        'replacement_new_uid': bool(replacements),
        # removed_at is the provider's Ready instant of a new-UID pod outside the pre-crash set (kube.go
        # replacementReadyAt); the harness effect window of a self-clearing pod crash closes there.
        'replaced_inside_window': applied is not None and removed is not None and applied < removed,
    }
    return {'episode': ep, 'scenario': scenario, 'deployment': dep, 'crashed_uid': uid, 'replacement_uids': replacements,
            'window': [j.get('applied_at'), j.get('removed_at')], 'checks': checks, 'recorded_effect': recorded,
            'plane_effect': 'OBSERVED' if all(checks.values()) else 'NOT_OBSERVED'}


def cmd_pod_crash_effect(a):
    store, out = os.path.expanduser(a.store), os.path.expanduser(a.out)
    runs = os.path.join(store, 'runs')
    rows = []
    for ep in sorted(os.listdir(runs)) if os.path.isdir(runs) else ():
        if ep.startswith('ep-') and not ep.endswith('-lifecycle'):
            r = pod_crash_effect(os.path.join(runs, ep), ep)
            if r:
                rows.append(r)
    os.makedirs(out, exist_ok=True)
    doc = {'schema': 'odys.replay-regression.pod-crash-effect.v1', 'store': store, 'episodes': rows,
           'summary': {'episodes': len(rows),
                       'recorded_observed': sum(r['recorded_effect'] == 'OBSERVED' for r in rows),
                       'plane_observed': sum(r['plane_effect'] == 'OBSERVED' for r in rows)}}
    with open(os.path.join(out, 'POD-CRASH-EFFECT.json'), 'w') as f:
        json.dump(doc, f, indent=1, sort_keys=True)
    for r in rows:
        print('%-24s %-4s recorded %-13s plane %-12s window %s .. %s' % (
            r['episode'], r['scenario'] or '-', r['recorded_effect'] or '-', r['plane_effect'], *r['window']))
    print('pod-crash effect: %(episodes)d episodes, recorded OBSERVED %(recorded_observed)d, '
          'plane rule OBSERVED %(plane_observed)d' % doc['summary'])
    return 0


def _fault_lines(run_dir):
    out = {}
    try:
        with open(os.path.join(run_dir, 'state', 'experiment.log')) as f:
            for line in f:
                cols = line.rstrip('\n').split('\t')
                if cols[0] == 'fault' and len(cols) >= 6:
                    out[cols[1]] = {'effect': cols[4], 'recovery': cols[5]}
    except OSError:
        pass
    return out


def _call_slots(run_dir):
    """{(caller, 'cN'): callee} from the episode's materialized world (each service config's calls, in order)."""
    import base64
    import glob as _glob
    import re
    out = {}
    for f in _glob.glob(os.path.join(run_dir, 'state', 'run', 'world-artifacts', 'worlds', '*.json')):
        for path, raw in ((_load(f) or {}).get('WorldFiles') or {}).items():
            m = re.fullmatch(r'configs/(svc-\d+)\.yaml', path)
            if not m:
                continue
            try:
                text = base64.b64decode(raw).decode()
            except (ValueError, UnicodeDecodeError):
                continue
            for i, callee in enumerate(re.findall(r'^\s*- target: (\S+)\s*$', text, re.M)):
                out[(m.group(1), 'c%d' % i)] = callee
    return out


def _names_service(txt, svc, slots):
    """Whether an evidence summary is about svc: it names svc itself (svc-016 or svc-016[q0]), or a caller's call slot
    whose callee is svc (svc-010[c0] -> svc-002), as the harness reads a service's effect through its callers."""
    import re
    if re.search(r'(?<![\w-])%s(?![\w-])' % re.escape(svc), re.sub(r'(svc-\d+)\[c\d+\]', '', txt)):
        return True
    return any(slots.get((c, n)) == svc for c, n in re.findall(r'(svc-\d+)\[(c\d+)\]', txt))


def compound_member_effect(run_dir, ep, psr):
    """Every fault of one recorded episode whose target an ODYS remediation replaced, re-judged on its original instance."""
    jdir = os.path.join(run_dir, 'state', 'run', 'journal', ep)
    targets = ((_load(os.path.join(run_dir, 'inputs', 'targets.json')) or {}).get('episode') or {}).get('faults') or {}
    recorded = _fault_lines(run_dir)
    decisions = []
    for live in sorted(__import__('glob').glob(os.path.join(psr, '*', 'live', ep))):
        for tick in sorted(os.listdir(live)):
            d = _load(os.path.join(live, tick, 'brain', 'decision.json'))
            if d and d.get('data_cutoff'):
                decisions.append(d)
    rows, slots = [], None
    for name in sorted(os.listdir(jdir)) if os.path.isdir(jdir) else ():
        j = _load(os.path.join(jdir, name)) or {}
        rbr = j.get('replaced_by_remediation')
        if rbr and slots is None:
            slots = _call_slots(run_dir)
        if not rbr or not j.get('applied_at'):
            continue
        svc = (targets.get(j['fault_id']) or {}).get('service')
        lo, hi = _ts(j['applied_at']), _ts(rbr['at'])
        first = None
        for d in decisions:
            cut = _ts(d['data_cutoff'])
            if not lo <= cut < hi:
                continue
            for e in d.get('evidence') or []:
                txt = e.get('summary') or ''
                if svc and ('confirmed above' in txt or '(STRONG)' in txt) and _names_service(txt, svc, slots):
                    first = {'data_cutoff': d['data_cutoff'], 'decision_id': d.get('decision_id'), 'evidence': txt[:200]}
                    break
            if first:
                break
        rows.append({'episode': ep, 'fault_id': j['fault_id'], 'service': svc, 'applied_at': j['applied_at'],
                     'remediation': {'decision_id': rbr.get('decision_id'), 'at': rbr['at']},
                     'journal_recovery': j.get('recovery'), 'recorded': recorded.get(j['fault_id']),
                     'first_effect_evidence_on_original': first,
                     'replayed_effect': 'OBSERVED' if first else 'UNVERIFIABLE'})
    return rows


def cmd_compound_member_effect(a):
    store, out, psr = (os.path.expanduser(x) for x in (a.store, a.out, a.post_seal_root))
    runs = os.path.join(store, 'runs')
    rows = []
    for ep in sorted(os.listdir(runs)) if os.path.isdir(runs) else ():
        if ep.startswith('ep-') and not ep.endswith('-lifecycle'):
            rows += compound_member_effect(os.path.join(runs, ep), ep, psr)
    os.makedirs(out, exist_ok=True)
    doc = {'schema': 'odys.replay-regression.compound-member-effect.v1', 'store': store, 'members': rows,
           'summary': {'members': len(rows),
                       'recorded_observed': sum((r['recorded'] or {}).get('effect') == 'OBSERVED' for r in rows),
                       'replayed_observed': sum(r['replayed_effect'] == 'OBSERVED' for r in rows)}}
    with open(os.path.join(out, 'COMPOUND-MEMBER-EFFECT.json'), 'w') as f:
        json.dump(doc, f, indent=1, sort_keys=True)
    for r in rows:
        ev = r['first_effect_evidence_on_original'] or {}
        print('%-24s %-26s %-8s recorded %-13s replayed %-12s applied %s  first evidence %s  ODYS restart %s' % (
            r['episode'], r['fault_id'], r['service'], (r['recorded'] or {}).get('effect', '-'), r['replayed_effect'],
            r['applied_at'][11:19], (ev.get('data_cutoff') or '-')[11:19], r['remediation']['at'][11:19]))
    print('compound member effect: %(members)d remediated members, recorded OBSERVED %(recorded_observed)d, '
          'replayed OBSERVED %(replayed_observed)d' % doc['summary'])
    return 0


def main(argv=None):
    ap = argparse.ArgumentParser(prog='replay_regression')
    sub = ap.add_subparsers(dest='cmd', required=True)
    k = sub.add_parser('conformance', help='re-run tools/formal/conform.py over the recorded post-seal journals into --out')
    k.add_argument('--out', required=True)
    k.add_argument('--campaign', action='append')
    k.add_argument('--policy')
    k.add_argument('--store', default=os.environ.get('ODYS_FACTORY_STORE') or '~/odys-v1-store')
    k.add_argument('--post-seal-root', default=os.environ.get('ODYS_POST_SEAL_ROOT') or '~/odys-v1-out/post-seal')
    k.add_argument('--timeout-s', type=int, default=600)
    r = sub.add_parser('run')
    r.add_argument('--out', required=True)
    r.add_argument('--jobs', type=int, default=4)
    r.add_argument('--campaign', action='append')
    r.add_argument('--store', default=os.environ.get('ODYS_FACTORY_STORE') or '~/odys-v1-store')
    r.add_argument('--post-seal-root', default=os.environ.get('ODYS_POST_SEAL_ROOT') or '~/odys-v1-out/post-seal')
    r.add_argument('--timeout-s', type=int, default=1800)
    s = sub.add_parser('score')
    s.add_argument('--out', required=True)
    c = sub.add_parser('compare')
    c.add_argument('base')
    c.add_argument('after')
    for name in ('run-live', 'score-live'):
        x = sub.add_parser(name)
        x.add_argument('--out', required=True)
        x.add_argument('--store', default=os.environ.get('ODYS_FACTORY_STORE') or '~/odys-v1-store')
        x.add_argument('--post-seal-root', default=os.environ.get('ODYS_POST_SEAL_ROOT') or '~/odys-v1-out/post-seal')
        if name == 'run-live':
            x.add_argument('--jobs', type=int, default=6)
            x.add_argument('--campaign', action='append')
            x.add_argument('--brain-app', default=BRAIN_APP)
            x.add_argument('--lane-root', default='~/.local/state/odys/local/live-lane')
            x.add_argument('--timeout-s', type=int, default=3600)
    pc = sub.add_parser('pod-crash-effect')
    pc.add_argument('--out', required=True)
    pc.add_argument('--store', default=os.environ.get('ODYS_FACTORY_STORE') or '~/odys-v1-store')
    cm = sub.add_parser('compound-member-effect')
    cm.add_argument('--out', required=True)
    cm.add_argument('--store', default=os.environ.get('ODYS_FACTORY_STORE') or '~/odys-v1-store')
    cm.add_argument('--post-seal-root', default=os.environ.get('ODYS_POST_SEAL_ROOT') or '~/odys-v1-out/post-seal')
    e = sub.add_parser('live-episode')
    for k in ('--brain-app', '--lane', '--rec', '--out', '--episode'):
        e.add_argument(k, required=True)
    a = ap.parse_args(argv)
    if a.cmd == 'live-episode':
        return live_episode(a.brain_app, a.lane, a.rec, a.out, a.episode)
    return {'run': cmd_run, 'score': cmd_score, 'compare': cmd_compare, 'conformance': cmd_conformance,
            'run-live': cmd_run_live, 'score-live': cmd_score_live, 'pod-crash-effect': cmd_pod_crash_effect,
            'compound-member-effect': cmd_compound_member_effect}[a.cmd](a) or 0


if __name__ == '__main__':
    sys.exit(main())
