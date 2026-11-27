"""Re-run the post-seal pipeline of ONE finished, sealed Factory campaign record with THIS checkout, into a NEW write-once
directory, and (with --recorded) compare the result with the outputs recorded when the episode was first processed (stdlib).

The steps are the middle of post_episode.sh, unchanged and in its order:
  evidence pack -> pipeline.py run-seq (model scores, Brain sequence, governance, sequence evaluation)
                -> DECISION-EVAL-SEQ-2 -> DECISION-EVAL-SEQ-2.2 (seq2_2_step.sh, pins checked fail-closed)
post_episode.sh is the tool of a live campaign and stays as it is. This tool differs from it in four ways:
  - any CLEAN checkout may run it (no tracked change, no untracked file). The records it writes name THIS commit as their
    source; the recorded ones keep theirs;
  - the Factory writer lock is only read (/proc/locks), never taken;
  - it requests NON_BLIND: a replay by a commit that postdates the episode is never a blind candidate;
  - it writes no Q1/Q2 record (requalify_campaign.py does that).
It never touches Kubernetes, runs no Factory command, and writes nothing to the store or to a recorded directory.

Refuses (exit 2, nothing written) unless ALL hold: the checkout is clean; no host hold file exists; no campaign, launch or
post-seal process is running; the writer lock is a regular file that no process holds; the campaign record is COMPLETE,
every attempt has ended, every executed attempt is sealed and every seal verifies; the output directory does not exist and
with every symlink on its way resolved, lies outside the store, this repository and the directory that holds the recorded
outputs. The checks are requalify_campaign.py's own: the set that is verified is the set that is replayed. After the run
every seal is verified again, every other input is hashed again, and the lock and the process table are read again: any
change voids the replay (status INPUTS_NOT_STABLE, exit 1).

  python3 -I -B apps/odys-demo/replay_campaign.py --campaign <store>/factory/<UTC>/campaign/CAMPAIGN.json \\
      --out-root ~/odys-work/replay [--recorded ~/odys-work/live-shadow/<campaign_id>] [--store DIR] [--timeout-s N]

Writes <out-root>/<campaign_id>/<sha12>/{evidence,run,eval-seq2,eval-seq2-2}, logs/<step>.log (0600), REPLAY.json and, with
--recorded, REPLAY-COMPARISON.json (replay_compare.py).

M5 gate state (since the SHADOW-only adoption of M5_SHADOW_COMPUTATIONAL_PARITY on 2026-11-24). The recorded outputs say
which state the M5 gate had: every episode's run/<ep>/models/observability.json names the M5 parity. CLOSED_PRE_ADOPTION
means GOLDEN_VECTOR_PARITY_UNVERIFIED and no M5 score; SHADOW_ADOPTED means the class. REPLAY.json records both states.
  --m5-gate current   (default) a CROSS-VERSION replay with this checkout as it is. When its gate state differs from the
                      recorded one it is labelled so (historical_reproduction false): never a historical reproduction.
  --m5-gate recorded  a HISTORICAL-COMPATIBILITY replay, chosen explicitly. It needs --recorded and one identifiable
                      recorded state for every episode. For CLOSED_PRE_ADOPTION it closes the class for this run only
                      (ODYS_REPLAY_M5_SHADOW_GATE=CLOSED_AS_RECORDED, which can only close it), and the replay's own
                      outputs must show it closed. Its justification (each recorded file's sha256 and parity) goes into
                      REPLAY.json. An unknown or mixed recorded state is refused. Nothing recorded is changed or resealed.
Exit 0: every step ran (and, when compared, CONTENT_REPRODUCED). Exit 1: inputs not stable, or the content differs.
Exit 2: refused. Exit 3: a step failed (REPLAY.json names it), or the comparison is incomplete.
"""
import argparse
import json
import os
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, HERE)
import replay_compare  # noqa: E402
import requalify_campaign as rq  # noqa: E402

SCHEMA = 'odys.post-seal.replay.v1'
BLINDING = 'NON_BLIND'
M5_STREAMS = ('M5-D01', 'M5-D02')
M5_SC_CLASS = 'M5_SHADOW_COMPUTATIONAL_PARITY'
M5_GATE_ENV, M5_GATE_CLOSED = 'ODYS_REPLAY_M5_SHADOW_GATE', 'CLOSED_AS_RECORDED'      # = odys_models.parity (tested)


def m5_gate_state(run_dir):
    """(state, justification) of the M5 gate in a post-seal run directory (<dir>/<ep>/models/observability.json):
    CLOSED_PRE_ADOPTION, SHADOW_ADOPTED, ABSENT (no model outputs at all), or None when an episode is unreadable,
    unidentifiable, or the episodes disagree."""
    import glob
    import hashlib
    states, just = set(), []
    files = sorted(glob.glob(os.path.join(run_dir, '*', 'models', 'observability.json')))
    for p in files:
        try:
            with open(p, 'rb') as f:
                data = f.read()
            streams = json.loads(data)['streams']
            par = {s: streams[s].get('parity') for s in M5_STREAMS}
            scored = sum(int(streams[s]['status_counts'].get('SCORED', 0)) for s in M5_STREAMS)
        except (OSError, ValueError, KeyError, TypeError, AttributeError):
            return None, just + [{'file': p, 'problem': 'unreadable or without the M5 streams'}]
        if all(isinstance(v, str) and v.startswith(M5_SC_CLASS) for v in par.values()):
            st = 'SHADOW_ADOPTED'
        elif all(v == 'GOLDEN_VECTOR_PARITY_UNVERIFIED' for v in par.values()) and scored == 0:
            st = 'CLOSED_PRE_ADOPTION'
        else:
            st = None
        states.add(st)
        just.append({'file': os.path.relpath(p, os.path.dirname(run_dir)), 'sha256': hashlib.sha256(data).hexdigest(),
                     'm5_parity': {s: (v or '')[:80] for s, v in par.items()}, 'm5_scored': scored, 'state': st})
    if not files:
        return 'ABSENT', []
    return (states.pop() if len(states) == 1 and None not in states else None), just


def steps(store, campaign, out, py=None):
    """[(name, argv)]: post_episode.sh's four processing steps (test_replay_campaign.py holds the two together)."""
    py = [py or sys.executable, '-I', '-B']
    ev, run, s2, s22 = (os.path.join(out, x) for x in ('evidence', 'run', 'eval-seq2', 'eval-seq2-2'))
    return [('evidence-pack', py + ['apps/odys-demo/evidence_pack.py', 'build', '--store', store, '--campaign', campaign, '--out', ev]),
            ('run-seq', py + ['apps/odys-demo/pipeline.py', 'run-seq', '--evidence', ev, '--out', run, '--blinding', BLINDING]),
            ('seq2', py + ['ops/factory/v2/decision_eval_seq2.py', 'run', '--brain-run', run, '--pack', ev, '--governance-root', run,
                           '--scores-root', run, '--out', s2, '--mode', 'retrospective']),
            ('seq2-2', ['bash', 'apps/odys-demo/seq2_2_step.sh', run, ev, s2, s22])]


def run_step(name, argv, log, timeout_s):
    """Run one step in the repository, its output into a private log. Returns (rc or 'TIMEOUT', last line it printed)."""
    fd = os.open(log, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, 'wb') as f:
        try:
            rc = subprocess.run(argv, stdout=f, stderr=subprocess.STDOUT, cwd=REPO, timeout=timeout_s).returncode
        except subprocess.TimeoutExpired:
            rc = 'TIMEOUT'
    with open(log, 'rb') as f:
        f.seek(max(0, os.path.getsize(log) - 2000))
        tail = [x for x in f.read().decode('utf-8', 'replace').splitlines() if x.strip()]
    return rc, (tail[-1][:300] if tail else '')


def clean_checkout(repo):
    """(HEAD sha, [first lines of `git status --porcelain`]): untracked files count, because run-seq records them as a dirty tree."""
    quiet = dict(os.environ, GIT_OPTIONAL_LOCKS='0')          # read the checkout without refreshing its index
    run = lambda *a: subprocess.run(['git', '-C', repo] + list(a), capture_output=True, text=True, check=True, env=quiet).stdout  # noqa: E731
    return run('rev-parse', 'HEAD').strip(), [x for x in run('status', '--porcelain').splitlines() if x.strip()][:5]


def main(argv=None, git=clean_checkout, held=rq.lock_held, busy=rq.busy_processes, step=run_step, log=print):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--campaign', required=True)
    ap.add_argument('--out-root', required=True)
    ap.add_argument('--recorded')
    ap.add_argument('--store', default=os.environ.get('ODYS_FACTORY_STORE', '~/factory-store'))
    ap.add_argument('--timeout-s', type=int, default=3600, help='per step')
    ap.add_argument('--m5-gate', choices=('current', 'recorded'), default='current',
                    help='current: cross-version replay (default); recorded: the M5 gate state the recorded outputs show')
    a = ap.parse_args(argv)
    ex = lambda p: os.path.realpath(os.path.expanduser(p))   # noqa: E731
    store, campaign, root = ex(a.store), ex(a.campaign), ex(a.out_root)
    recorded = ex(a.recorded) if a.recorded else None

    def refuse(why):
        log('refused: %s' % why)
        log('NOT STARTED: nothing written')
        return 2

    head, dirty = git(REPO)
    if dirty:
        return refuse('this checkout is not clean (%s): the records would name commit %s for other code' % ('; '.join(dirty), head[:12]))
    holds = rq.hold_files(store)
    if holds:
        return refuse('a host hold file exists: %s' % ', '.join(holds))
    lock = os.path.join(store, 'WRITER.lock')
    if not os.path.isfile(lock) or os.path.islink(lock):
        return refuse('no regular Factory writer lock file %s (not a Factory store?)' % lock)
    if held(lock) is not False:
        return refuse('the Factory writer lock is held or its state is unknown: a campaign may be running')
    running = busy()
    if running is None or running:
        return refuse('campaign, launch or post-seal processes are running, or the process table is unreadable: %s' % (running,))
    try:
        with open(campaign) as f:
            c = json.load(f)
    except (OSError, ValueError) as e:
        return refuse('campaign record unreadable: %s' % e)
    why = rq.campaign_problems(c, campaign, store)
    if why:
        return refuse('not a finished, sealed campaign record of this store: %s' % '; '.join(why))
    why = rq.seal_problems(c)
    if why:
        return refuse('a seal does not verify: %s' % '; '.join(why[:6]))
    if recorded is not None and not os.path.isdir(recorded):
        return refuse('--recorded %s is not a directory' % recorded)
    rec_state, rec_just = m5_gate_state(os.path.join(recorded, 'run')) if recorded else (None, [])
    gate_env = None
    if a.m5_gate == 'recorded':
        if recorded is None:
            return refuse('--m5-gate recorded needs --recorded: the gate state is read from the recorded outputs')
        if rec_state in (None, 'ABSENT'):
            return refuse('--m5-gate recorded: the recorded M5 gate state is not one identifiable state (%s)' % (json.dumps(rec_just)[:400] or rec_state))
        gate_env = M5_GATE_CLOSED if rec_state == 'CLOSED_PRE_ADOPTION' else None
    out = os.path.join(root, c['campaign_id'], head[:12])
    why = rq.output_problem(out, (('the store', store), ('this repository', REPO),       # on the RESOLVED path: no link can move it
                                  ('the directory that holds the recorded post-seal outputs', recorded and os.path.dirname(recorded))))
    if why:
        return refuse(why)
    recorded_or_none = recorded or os.path.join(out, 'no-recorded-directory')      # a path that never exists
    inputs = rq.input_identity(c, campaign, recorded_or_none, store)      # the last read before anything is created
    os.makedirs(os.path.join(out, 'logs'), mode=0o700)

    rec = {'schema': SCHEMA, 'plane': 'EVALUATOR', 'campaign_id': c['campaign_id'], 'campaign': campaign, 'source_git_sha': head,
           'data_state': 'REPLAY', 'blinding_requested': BLINDING, 'blind': False,
           'note': 'An ADDITIONAL derivation by another commit. The recorded post-seal outputs are kept unchanged and are not '
                   'superseded. Its seals differ from the recorded ones by construction: every record embeds its producing '
                   'commit and time. REPLAY-COMPARISON.json says whether the content is the same.',
           'steps': [], 'status': 'OK', 'started_at': rq._now()}
    saved = os.environ.get(M5_GATE_ENV)
    os.environ.pop(M5_GATE_ENV, None)             # only an explicit --m5-gate recorded closes the class
    if gate_env:
        os.environ[M5_GATE_ENV] = gate_env
    try:
        for name, args in steps(store, campaign, out):
            t0 = time.time()
            rc, last = step(name, args, os.path.join(out, 'logs', name + '.log'), a.timeout_s)
            rec['steps'].append({'step': name, 'rc': rc, 'wall_s': round(time.time() - t0, 1), 'last_line': last})
            log('%-13s rc %s  %.0f s  %s' % (name, rc, time.time() - t0, last[:140]))
            if rc != 0:
                rec['status'] = 'STEP_FAILED'
                break
    finally:
        os.environ.pop(M5_GATE_ENV, None)
        if saved is not None:
            os.environ[M5_GATE_ENV] = saved
    rep_state = m5_gate_state(os.path.join(out, 'run'))[0] if rec['status'] == 'OK' else None
    rec['m5_gate'] = {'mode': a.m5_gate.upper(), 'recorded_state': rec_state, 'replay_state': rep_state, 'closed_by_replay': bool(gate_env),
                      'justification': rec_just,
                      'meaning': ('HISTORICAL_COMPATIBILITY: the M5 gate was set to the state the recorded outputs show; the rest is this '
                                  'checkout' if a.m5_gate == 'recorded' else 'CROSS_VERSION: this checkout as it is')}
    if a.m5_gate == 'recorded' and rec['status'] == 'OK' and rep_state != rec_state:
        rec['status'] = 'STEP_FAILED'
        rec['m5_gate']['problem'] = 'the replay did not reproduce the recorded M5 gate state (%s != %s)' % (rep_state, rec_state)
    unstable = []
    again = rq.seal_problems(c)
    if again:
        unstable.append('a sealed stage no longer verifies: %s' % '; '.join(again[:3]))
    after = rq.input_identity(c, campaign, recorded_or_none, store)
    changed = sorted(k for k in set(inputs) | set(after) if inputs.get(k) != after.get(k))
    if changed:
        unstable.append('an input changed during the run: %s' % ', '.join(changed[:6]))
    if held(lock) is not False:
        unstable.append('the Factory writer lock was taken, or became unreadable, during the run')
    if busy() != []:
        unstable.append('a campaign, launch or post-seal process started during the run')
    rec.update(sealed_inputs=inputs, inputs_stable=not unstable, instability=unstable)
    if unstable:
        rec['status'] = 'INPUTS_NOT_STABLE'       # whatever the steps said, this replay is not a result
    cmp_ = None
    if recorded and rec['status'] == 'OK':
        cmp_ = replay_compare.compare(recorded, out)
        with open(os.path.join(out, 'REPLAY-COMPARISON.json'), 'x') as f:
            json.dump(cmp_, f, indent=1, sort_keys=True)
            f.write('\n')
        rec['comparison'] = {k: cmp_.get(k) for k in ('verdict', 'evidence_files', 'json_files', 'leaves', 'score_records', 'unexplained_count',
                                                       'produced_by', 'input_differences')}
        rec['comparison']['provenance_only_differences'] = sum(cmp_['provenance_differences'].values())
        rec['comparison']['missing'] = len(cmp_['missing'])
    # a historical reproduction needs the same content AND the recorded M5 gate state; anything else is cross-version
    rec['historical_reproduction'] = bool(cmp_ and cmp_['verdict'] == 'CONTENT_REPRODUCED' and rec_state is not None
                                          and rec['m5_gate']['replay_state'] == rec_state)
    rec['finished_at'] = rq._now()
    p = os.path.join(out, 'REPLAY.json')
    with open(p, 'x') as f:
        json.dump(rec, f, indent=1, sort_keys=True)
        f.write('\n')
    os.chmod(p, 0o444)
    log('replay: %s%s  %s' % (rec['status'], '' if cmp_ is None else ', comparison %s (%d unexplained, %d missing)' % (
        cmp_['verdict'], cmp_['unexplained_count'], len(cmp_['missing'])), p))
    log('M5 gate: %s; recorded %s, replay %s; historical reproduction: %s' % (rec['m5_gate']['meaning'].split(':')[0], rec_state,
        rec['m5_gate']['replay_state'], 'YES' if rec['historical_reproduction'] else 'NO'))
    if unstable:
        log('ERROR: %s' % '; '.join(unstable))
        return 1
    if rec['status'] != 'OK':
        return 3
    if cmp_ is not None and cmp_['verdict'] == 'CONTENT_REPRODUCED' and not rec['historical_reproduction']:
        return 1                               # same content but another gate state: not a historical reproduction
    return 0 if cmp_ is None else {'CONTENT_REPRODUCED': 0, 'CONTENT_DIFFERS': 1, 'INCOMPLETE': 3}[cmp_['verdict']]


if __name__ == '__main__':
    sys.exit(main())
