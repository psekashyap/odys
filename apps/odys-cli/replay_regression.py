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
  compare two REGRESSION.json: per scenario baseline -> after, and every episode whose false incidents rose.
  conformance  re-run tools/formal/conform.py (this checkout) over each sealed episode's RECORDED post-seal journals into a
          NEW directory: <out>/<campaign_id>/run/<ep>/CONFORMANCE.json and <out>/CONFORMANCE-RESCORE.json (recorded result
          beside the new one). Refused inside the post-seal root or the store; the recorded CONFORMANCE.json is never written.

  python3 -I -B apps/odys-cli/replay_regression.py run --out DIR [--jobs 4] [--campaign ID ...]
  python3 -I -B apps/odys-cli/replay_regression.py score --out DIR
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
    a = ap.parse_args(argv)
    return {'run': cmd_run, 'score': cmd_score, 'compare': cmd_compare, 'conformance': cmd_conformance}[a.cmd](a) or 0


if __name__ == '__main__':
    sys.exit(main())
