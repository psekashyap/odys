"""The final acceptance of a release candidate (tier C; stdlib). Run ONCE per candidate, from a clean checkout, when no
campaign runs. It is not the five-minute check: it takes hours and has no time budget of its own.

Steps, in this order, each with its own status and wall time in <out>/ACCEPTANCE.json:
  check        ./odys check                                      the five-minute check, timed
  suites       ./odys check --manifest tools/check/acceptance.json   every suite of every component, one item each
  replay:<S>   ./odys replay <CAMPAIGN.json> --recorded <dir>    for every launch of the given driver ledgers that sealed a
                                                                 VALID episode: this checkout re-runs the post-seal
                                                                 pipeline and the content is compared with what was recorded
  science:<L>  ./odys evaluate science --ledger <L>              new Q1/Q2 records for every sealed episode of each ledger
  report:<L>   ./odys report --ledger <L> --requalification …    the campaign report from those records

Nothing here touches the cluster or writes to the store or to recorded outputs: every step is an `odys` command that
refuses to. A launch that sealed no VALID episode is listed as NOT REPLAYED with the ledger's own result (the post-seal
pipeline never ran for it either). A scenario the driver campaign planned and never launched is listed as NOT LAUNCHED.
A step that was not started is NOT RUN. None of the three is ever counted as passed, and the verdict names them.

  python3 -I -B tools/check/final_acceptance.py --out DIR [--prune] [--skip check,suites] LEDGER.jsonl [LEDGER.jsonl ...]

--prune removes the bulky parts of each replay after its comparison (evidence, run, eval-seq2, eval-seq2-2); REPLAY.json,
REPLAY-COMPARISON.json and the logs stay. Exit 0 only when every step that ran succeeded and none is NOT RUN.
"""
import argparse
import json
import os
import shutil
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
SCHEMA = 'odys.check.final-acceptance.v1'
BULKY = ('evidence', 'run', 'eval-seq2', 'eval-seq2-2')


def launches(ledger):
    """[(scenario, campaign_id, campaign_record, recorded dir, replayable, why)] of one driver ledger, in ledger order."""
    out = []
    with open(ledger) as f:
        events = [json.loads(x) for x in f if x.strip()]
    for e in events:
        if e.get('event') != 'SCENARIO':
            continue
        eps = [x for x in e.get('episodes') or [] if isinstance(x, dict)]
        valid = [x for x in eps if x.get('episode_result') == 'VALID_EPISODE' and x.get('seal_sha256')]
        why = None if valid else 'no sealed VALID episode: %s' % (', '.join('%s %s' % (x.get('key'), x.get('episode_result') or x.get('result')) for x in eps) or 'no episode')
        out.append((e.get('scenario'), e.get('campaign_id'), e.get('campaign_record'),
                    os.path.join(os.path.dirname(os.path.abspath(ledger)), str(e.get('campaign_id'))), not why, why))
    return out


def plan_of(ledger):
    """(scenarios planned and never launched, in plan order; the terminal event or None) of one driver ledger."""
    with open(ledger) as f:
        events = [json.loads(x) for x in f if x.strip()]
    planned = next((e.get('scenarios') or [] for e in events if e.get('event') == 'CAMPAIGN_START'), [])
    launched = {e.get('scenario') for e in events if e.get('event') == 'SCENARIO'}
    terminal = next((e for e in reversed(events) if e.get('event') in ('CAMPAIGN_END', 'CAMPAIGN_STOP')), None)
    return [s for s in planned if s not in launched], terminal


def verdict_of(counts):
    """One sentence that cannot be read as more than happened."""
    if counts.get('FAIL') or counts.get('NOT RUN'):
        return 'NOT ALL STEPS PASSED'
    left = [(counts.get(k, 0), what) for k, what in (('NOT REPLAYED', 'launch(es) NOT REPLAYED'), ('NOT LAUNCHED', 'scenario(s) NOT LAUNCHED'))]
    left = ['%d %s' % x for x in left if x[0]]
    return 'ALL STEPS PASSED' if not left else 'EVERY STEP THAT RAN PASSED; %s: listed, never counted as passed' % ' and '.join(left)


def run(name, argv, out, steps, env=None):
    log = os.path.join(out, 'logs', name.replace(':', '-').replace('/', '-') + '.log')
    t0 = time.time()
    with open(log, 'w') as f:
        rc = subprocess.run(argv, stdout=f, stderr=subprocess.STDOUT, cwd=REPO, env=env).returncode
    with open(log) as f:
        tail = [x.rstrip() for x in f.read().splitlines() if x.strip()][-1:]
    steps.append({'step': name, 'status': 'PASS' if rc == 0 else 'FAIL', 'rc': rc, 'wall_s': round(time.time() - t0, 1), 'log': log,
                  'last_line': (tail[0][:300] if tail else '')})
    print('%-34s %-5s rc %-3s %7.1f s  %s' % (name, steps[-1]['status'], rc, steps[-1]['wall_s'], steps[-1]['last_line'][:150]), flush=True)
    return rc


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--out', required=True)
    ap.add_argument('--prune', action='store_true')
    ap.add_argument('--skip', default='', help='comma-separated: check, suites, replay, science (recorded as NOT RUN)')
    ap.add_argument('ledgers', nargs='+')
    a = ap.parse_args(argv)
    sys.path.insert(0, os.path.join(REPO, 'apps', 'odys-demo'))
    import protected_paths
    out = os.path.realpath(os.path.expanduser(a.out))     # the path is expanded here, and the expanded path is what is judged
    why = protected_paths.problem(out, new=True)          # one acceptance run, one new directory, in a place of its own
    if why:
        print('refused: --out: %s' % why)
        return 2
    skip = {x for x in a.skip.split(',') if x}
    quiet = dict(os.environ, GIT_OPTIONAL_LOCKS='0')          # read the checkout without refreshing its index
    head = subprocess.run(['git', '-C', REPO, 'rev-parse', 'HEAD'], capture_output=True, text=True, env=quiet).stdout.strip()
    dirty = subprocess.run(['git', '-C', REPO, 'status', '--porcelain'], capture_output=True, text=True, env=quiet).stdout.strip()
    if dirty:
        print('refused: this checkout is not clean; an acceptance run names one commit:\n%s' % dirty[:400])
        return 2
    os.makedirs(os.path.join(out, 'logs'))
    odys = os.path.join(REPO, 'odys')
    env = dict(os.environ, ODYS_REPLAY_ROOT=os.path.join(out, 'replay'), ODYS_REQUALIFY_ROOT=os.path.join(out, 'requalify'))
    steps, t0 = [], time.time()
    not_run = lambda name, why: steps.append({'step': name, 'status': 'NOT RUN', 'why': why})   # noqa: E731

    if 'check' in skip:
        not_run('check', 'skipped on request')
    else:
        run('check', ['bash', odys, 'check', '--out', os.path.join(out, 'check')], out, steps, env)
    if 'suites' in skip:
        not_run('suites', 'skipped on request')
    else:
        run('suites', ['bash', odys, 'check', '--manifest', 'acceptance.json', '--out', os.path.join(out, 'suites')], out, steps, env)

    for ledger in a.ledgers:
        ledger = os.path.realpath(os.path.expanduser(ledger))
        lname = os.path.splitext(os.path.basename(ledger))[0]
        for scenario, cid, record, recorded, ok, why in launches(ledger):
            name = 'replay:%s:%s' % (lname, scenario)
            if not ok:
                steps.append({'step': name, 'status': 'NOT REPLAYED', 'why': why, 'campaign_id': cid})
                print('%-34s NOT REPLAYED: %s' % (name, why), flush=True)
            elif 'replay' in skip:
                not_run(name, 'skipped on request')
            else:
                rc = run(name, ['bash', odys, 'replay', record, '--recorded', recorded], out, steps, env)
                steps[-1]['campaign_id'] = cid
                for d in sorted(os.listdir(os.path.join(out, 'replay', cid))) if os.path.isdir(os.path.join(out, 'replay', cid)) else []:
                    base = os.path.join(out, 'replay', cid, d)
                    for fn in ('REPLAY.json', 'REPLAY-COMPARISON.json'):
                        if os.path.isfile(os.path.join(base, fn)):
                            with open(os.path.join(base, fn)) as f:
                                doc = json.load(f)
                            steps[-1][fn] = {k: doc.get(k) for k in ('status', 'inputs_stable', 'verdict', 'evidence_files', 'json_files', 'jsonl_files',
                                                                      'jsonl_lines', 'other_files', 'leaves', 'score_records', 'unexplained_count',
                                                                      'input_differences', 'produced_by') if k in doc}
                            if fn == 'REPLAY-COMPARISON.json':
                                steps[-1][fn]['provenance_only_differences'] = sum(doc.get('provenance_differences', {}).values())
                                steps[-1][fn]['missing'] = len(doc.get('missing') or [])
                                steps[-1][fn]['accepted_by_rule'] = {r['rule']: r['accepted'] for r in doc.get('rules') or []}
                                steps[-1][fn]['not_compared'] = [{'kind': x.get('kind'), 'files': x.get('files')} for x in doc.get('not_compared') or []]
                    if a.prune and rc in (0, 1, 3):
                        for b in BULKY:
                            shutil.rmtree(os.path.join(base, b), ignore_errors=True)
                        steps[-1]['pruned'] = list(BULKY)
        missed, terminal = plan_of(ledger)
        for scenario in missed:
            steps.append({'step': 'replay:%s:%s' % (lname, scenario), 'status': 'NOT LAUNCHED',
                          'why': 'the driver campaign never launched it (terminal event %s)' % ((terminal or {}).get('event') or 'none recorded')})
            print('%-34s NOT LAUNCHED: %s' % (steps[-1]['step'], steps[-1]['why']), flush=True)
        if 'science' in skip:
            not_run('science:%s' % lname, 'skipped on request')
            not_run('report:%s' % lname, 'skipped on request')
            continue
        run('science:%s' % lname, ['bash', odys, 'evaluate', 'science', '--ledger', ledger, '--reason', 'FINAL-ACCEPTANCE'], out, steps, env)
        index = os.path.join(out, 'requalify', 'REQUALIFICATION-INDEX.%s.FINAL-ACCEPTANCE-%s.json' % (lname, head[:12]))
        steps[-1]['index'] = index if os.path.isfile(index) else None
        run('report:%s' % lname, ['bash', odys, 'report', '--ledger', ledger] + (['--requalification', index] if os.path.isfile(index) else []) +
            ['--out-md', os.path.join(out, 'REPORT.%s.md' % lname), '--out-json', os.path.join(out, 'REPORT.%s.json' % lname)], out, steps, env)

    counts = {}
    for s in steps:
        counts[s['status']] = counts.get(s['status'], 0) + 1
    ok = counts.get('FAIL', 0) == 0 and counts.get('NOT RUN', 0) == 0
    rec = {'schema': SCHEMA, 'source_git_sha': head, 'started_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(t0)), 'total_wall_s': round(time.time() - t0, 1),
           'ledgers': a.ledgers, 'counts': counts, 'verdict': verdict_of(counts), 'steps': steps,
           'note': 'NOT REPLAYED is a launch that sealed no VALID episode: the post-seal pipeline never ran for it. NOT LAUNCHED is a scenario '
                   'the driver campaign planned and never launched. Both are listed, never counted as passed.'}
    with open(os.path.join(out, 'ACCEPTANCE.json'), 'x') as f:
        json.dump(rec, f, indent=1, sort_keys=True)
        f.write('\n')
    print('\n%s: %s; total %.0f s; %s' % (rec['verdict'], ', '.join('%d %s' % (v, k) for k, v in sorted(counts.items())), rec['total_wall_s'], os.path.join(out, 'ACCEPTANCE.json')))
    return 0 if ok else 1


if __name__ == '__main__':
    sys.exit(main())
