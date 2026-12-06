"""Re-derive the Q1/Q2 episode-science records of finished, SEALED Factory episodes from a corrected source commit, into NEW
write-once directories (stdlib). Nothing recorded earlier is replaced, rewritten or deleted: the recorded post-seal directory
(for example one holding a D2 MISSING record) stays as it is, and the sha256 of its step record is quoted before and after.

The unit is ONE campaign record of the store (<store>/factory/<UTC>/campaign/CAMPAIGN.json): one launch of the Factory, which
holds one or more episodes. A driver campaign that launched several scenarios and then STOPPED is requalified episode by
episode with --ledger; its index keeps the driver's terminal event exactly as the ledger has it and never says that the
campaign as a whole completed.

Refuses (exit 2, nothing written) unless ALL hold:
  - this checkout is exactly --source-sha and is clean (no tracked change, no untracked file);
  - no host hold file exists; no campaign, launch or post-seal process is running; the Factory writer lock file is a
    regular file that no process holds (read from /proc/locks; the lock is never taken here);
  - the campaign record is COMPLETE and every attempt has ended. The set that is verified is the set that is derived:
    the lifecycle records on disk are exactly those of the executed attempts, every attempt has its own run directory,
    an attempt recorded as never started has left no stage, and (with --ledger) the ledger names this campaign id and
    only episodes this record executed;
  - every executed attempt is sealed and every seal verifies: sha256(state/SHA256SUMS) is the digest the lifecycle record
    (and the ledger, when given) names, every file it lists hashes to its sum, and the stage holds no file the seal does
    not list and no symlink;
  - --reason is an identifier; the output directory does not exist and, with every symlink on its way RESOLVED, lies
    outside the store, this repository and the directory that holds the recorded post-seal outputs (and the ledger).

After the run every seal is verified again, every other input (the campaign's records and binaries, the store's approved/
and releases/, the recorded post-seal records) is hashed again, and the lock and the process table are read again: any
change voids the derivation (status INPUTS_NOT_STABLE, exit 1).

  python3 -I -B apps/odys-demo/requalify_campaign.py --source-sha <40 hex> --reason D2-GO-PARSER --out-root ~/odys-work/requalify \\
      --campaign <store>/factory/<UTC>/campaign/CAMPAIGN.json --recorded ~/odys-work/live-shadow/<campaign_id>
  python3 -I -B apps/odys-demo/requalify_campaign.py --source-sha <40 hex> --reason D2-GO-PARSER --out-root ~/odys-work/requalify \\
      --ledger ~/odys-work/live-shadow/<LEDGER>.jsonl

Writes <out-root>/<campaign_id>/<reason>-<sha12>/episode-science/ (episode_science_step.py, unchanged) and REQUALIFICATION.json;
with --ledger also <out-root>/REQUALIFICATION-INDEX.<ledger name>.<reason>-<sha12>.json.
Exit 0: every new step status is OK (with --ledger also when no launch sealed anything: the index then says so and nothing
is requalified). Exit 3: a step is still MISSING, or a sealed launch was refused (the records say why). Exit 2: refused before
anything was written. Exit 1: integrity error (inputs not stable).

Q1 and Q2 are whatever the evaluator derives. This tool chooses no verdict and has no expected result.
"""
import argparse
import glob
import hashlib
import json
import os
import re
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), 'ops', 'factory'))
import protected_paths  # noqa: E402
from v2 import decision_eval  # noqa: E402

SCHEMA = 'odys.post-seal.requalification.v1'
INDEX_SCHEMA = 'odys.post-seal.requalification-index.v1'
REASON_RE = re.compile(r'^[A-Z0-9][A-Z0-9._-]{2,63}$')
CAMPAIGN_ID_RE = re.compile(r'^[a-z0-9][a-z0-9._-]{0,94}$')     # ops/factory/v2/common.ID_RE
SHA_RE = re.compile(r'^[0-9a-f]{64}$')
BUSY = ('live_campaign.py', 'live_scenario.sh', 'odys_local.py run', 'cli.py factory')   # odys_local.py run: a campaign and its post-seal steps
POST_SEAL_NAMES = decision_eval.POST_SEAL_RECORDS     # the evaluator's records that tools/episode_science.py reads
POST_SEAL_PARTS = ('evidence', 'run', 'episode-science')       # what the post-seal of one recorded campaign wrote
TERMINAL = ('CAMPAIGN_END', 'CAMPAIGN_STOP')


def _sha(p):
    h = hashlib.sha256()
    with open(p, 'rb') as f:
        for chunk in iter(lambda: f.read(1 << 20), b''):
            h.update(chunk)
    return h.hexdigest()


def _now():
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())


def git_state(repo):
    """(HEAD sha, True when the checkout is not clean: a tracked file differs or an untracked file exists). Read without
    refreshing the index of the checkout."""
    quiet = dict(os.environ, GIT_OPTIONAL_LOCKS='0')
    run = lambda *a: subprocess.run(['git', '-C', repo] + list(a), capture_output=True, text=True, check=True, env=quiet).stdout.strip()  # noqa: E731
    return run('rev-parse', 'HEAD'), bool(run('status', '--porcelain'))


def lock_held(path):
    """True / False from /proc/locks; None when it cannot be told. The file is never opened for locking."""
    st = os.stat(path)
    want = '%02x:%02x:%d' % (os.major(st.st_dev), os.minor(st.st_dev), st.st_ino)
    try:
        with open('/proc/locks') as f:
            return any(want in line.split() for line in f)
    except OSError:
        return None


def busy_processes():
    """Command lines of running campaign, launch or post-seal processes ([] = none); None when the process table cannot be read."""
    try:
        out = subprocess.run(['ps', '-eo', 'args='], capture_output=True, text=True, timeout=10, check=True).stdout.splitlines()
    except (OSError, subprocess.SubprocessError):
        return None
    return [line[:120] for line in out if any(b in line for b in BUSY) and 'requalify_campaign' not in line]


def hold_files(store):
    """The hold files that exist. An EMPTY HOLD_FILES is unset, as in tools/odys-hold/hold-check.sh: it never disables the hold."""
    listed = os.environ.get('HOLD_FILES') or (os.path.expanduser('~/odys-work/completion/LIVE-HOLD') + ':' + os.path.join(store, 'STOP'))
    return [f for f in listed.split(':') if f and os.path.lexists(f)]


def within(path, base):
    """True when path is base or lies below it, with every symlink of both resolved."""
    p, b = os.path.realpath(path), os.path.realpath(base)
    return p == b or p.startswith(b.rstrip(os.sep) + os.sep)


def output_problem(out, forbidden):
    """Why `out` may not be created (None = it may). forbidden = [(name, directory or None)]. The test is on the RESOLVED
    path, so a link anywhere on the way (for example <out-root>/<campaign_id> planted as a link into the store) cannot move
    the output into a protected tree."""
    for name, base in forbidden:
        if base and within(out, base):
            return 'the output %s resolves to %s, inside %s' % (out, os.path.realpath(out), name)
    if os.path.lexists(out):
        return '%s exists (write-once)' % out
    why = protected_paths.problem(out)        # a store, a checkout, recorded outputs or a post-seal directory, wherever they are
    if why:
        return 'the output %s' % why
    parts = [n for n in POST_SEAL_PARTS if os.path.isdir(os.path.join(os.path.dirname(out), n))]
    if parts:           # <root>/<campaign id>/ is where a new derivation gets its own directory; here it IS a post-seal directory
        return 'the output %s would lie inside a post-seal directory (%s holds %s): the output root is where recorded outputs are kept' % (
            out, os.path.dirname(out), ', '.join(parts))
    return None


def attempts(c):
    for e in c.get('episodes') or []:
        for a in (e.get('attempts') or []) if isinstance(e, dict) else []:
            if isinstance(a, dict):
                yield e, a


def campaign_problems(c, campaign, store):
    """Why this record is not a FINISHED campaign record of this store ([] = finished). `status: COMPLETE` is necessary, not
    sufficient: every attempt must have ended, and every executed attempt must have left its lifecycle record and its seal."""
    run_dir = os.path.dirname(os.path.dirname(campaign))
    rel = os.path.relpath(run_dir, store)
    if rel.startswith('..') or not rel.startswith('factory' + os.sep) or os.path.basename(os.path.dirname(campaign)) != 'campaign':
        return ['the record is not <store>/factory/<UTC>/campaign/CAMPAIGN.json']
    if not isinstance(c, dict) or c.get('status') != 'COMPLETE':
        return ['status is %r, not COMPLETE' % (c.get('status') if isinstance(c, dict) else None,)]
    why = []
    if not (isinstance(c.get('campaign_id'), str) and CAMPAIGN_ID_RE.match(c['campaign_id'])):
        why.append('campaign_id is missing or malformed')
    eps = c.get('episodes')
    if not isinstance(eps, list) or not eps:
        return why + ['the record lists no episode']
    for e in eps:
        atts = e.get('attempts') if isinstance(e, dict) else None
        if not isinstance(atts, list) or not atts:
            why.append('episode %r has no attempt' % (e.get('key') if isinstance(e, dict) else e,))
            continue
        for a in atts:
            if not isinstance(a, dict):
                why.append('an attempt of %r is not an object' % (e.get('key'),))
                continue
            tag = '%s/%s' % (e.get('key'), a.get('episode_id'))
            if not (isinstance(a.get('result'), str) and a['result']):
                why.append('%s has no result: the attempt has not ended' % tag)
                continue
            if not a.get('evidence'):
                continue                    # refused before anything started: nothing was sealed, nothing is read
            rd = a.get('run_dir')
            if not (isinstance(rd, str) and os.path.realpath(rd).startswith(run_dir + os.sep)):
                why.append('%s was executed but its run_dir is missing or outside this campaign' % tag)
                continue
            rd = os.path.realpath(rd)
            if not os.path.isfile(os.path.join(os.path.dirname(rd), 'lifecycle', 'EPISODE.json')):
                why.append('%s was executed but has no lifecycle record' % tag)
            if not os.path.isfile(os.path.join(rd, 'state', 'SHA256SUMS')):
                why.append('%s was executed but its stage is not sealed (no state/SHA256SUMS)' % tag)
    # The episode-science step derives EVERY lifecycle record on disk. So what is verified here must be exactly that set:
    # each attempt its own run directory, no stage without an executed attempt, no lifecycle record the record does not own.
    episodes_dir = os.path.realpath(os.path.join(os.path.dirname(campaign), 'episodes'))
    executed, owner = set(), {}
    for e, a in attempts(c):
        tag = '%s/%s' % (e.get('key'), a.get('episode_id'))
        rd = a.get('run_dir')
        if not isinstance(rd, str):
            continue
        rd = os.path.realpath(rd)
        if rd in owner:
            why.append('%s and %s name the same run_dir: every attempt must have its own' % (owner[rd], tag))
        owner[rd] = tag
        lc = os.path.join(os.path.dirname(rd), 'lifecycle', 'EPISODE.json')
        if a.get('evidence'):
            executed.add(lc)
            if os.path.basename(rd) != 'run' or os.path.dirname(os.path.dirname(os.path.dirname(rd))) != episodes_dir:
                why.append('%s: its run_dir is not <campaign>/episodes/<key>/<attempt>/run' % tag)
            ld = a.get('lifecycle_dir')
            if isinstance(ld, str) and os.path.realpath(ld) != os.path.dirname(lc):
                why.append('%s: its lifecycle_dir is not beside its run_dir' % tag)
        elif os.path.lexists(os.path.join(rd, 'state')) or os.path.lexists(lc):
            why.append('%s is recorded as never started, but a stage or a lifecycle record exists for it' % tag)
    for p in sorted({os.path.realpath(x) for x in glob.glob(os.path.join(glob.escape(episodes_dir), '*', '*', 'lifecycle', 'EPISODE.json'))} - executed):
        why.append('a lifecycle record on disk belongs to no executed attempt of the record: %s' % os.path.relpath(p, run_dir))
    return why


def seal_problems(c, expected=None, verified=None):
    """Why a sealed stage of an executed attempt does not verify ([] = every seal verifies). expected = {episode_id: digest}
    from the driver ledger, when there is one. The digest of a seal is sha256(state/SHA256SUMS). When `verified` is a list,
    one entry is appended for every seal that verified completely: it is the only source of a record's seals_verified."""
    why = []
    ran = {a.get('episode_id') for _, a in attempts(c) if a.get('evidence')}
    for eid in sorted(set(expected or {}) - ran, key=str):
        why.append('the ledger names sealed episode %s, which is not an executed attempt of this campaign record' % eid)
    for e, a in attempts(c):
        if not a.get('evidence'):
            continue
        before = len(why)
        tag = '%s/%s' % (e.get('key'), a.get('episode_id'))
        rd = os.path.realpath(a['run_dir'])
        st, sums = os.path.join(rd, 'state'), os.path.join(rd, 'state', 'SHA256SUMS')
        if os.path.islink(sums) or not os.path.isfile(sums):
            why.append('%s: state/SHA256SUMS is not a regular file' % tag)
            continue
        digest = _sha(sums)
        try:
            with open(os.path.join(os.path.dirname(rd), 'lifecycle', 'EPISODE.json')) as f:
                sealed = ((json.load(f).get('evidence') or {}).get('sealed') or {})
            recorded = sealed.get('sha256')
            if isinstance(sealed.get('stage_dir'), str) and os.path.realpath(sealed['stage_dir']) != st:
                why.append('%s: the lifecycle record seals another stage directory (%s)' % (tag, sealed['stage_dir']))
        except (OSError, ValueError, AttributeError):
            recorded = None
        if recorded != digest:
            why.append('%s: the lifecycle record names seal %s, the stage holds %s' % (tag, str(recorded)[:12], digest[:12]))
        want = (expected or {}).get(a.get('episode_id'))
        if want is not None and want != digest:
            why.append('%s: the ledger names seal %s, the stage holds %s' % (tag, str(want)[:12], digest[:12]))
        with open(sums) as f:
            lines = [x for x in f.read().splitlines() if x.strip()]
        if not lines:
            why.append('%s: the seal lists no file' % tag)
        listed = set()
        for line in lines:
            h, sep, rel = line.partition('  ')
            p = os.path.realpath(os.path.join(st, rel))
            if not sep or not SHA_RE.match(h) or not p.startswith(st + os.sep):
                why.append('%s: malformed seal line %r' % (tag, line[:80]))
                continue
            listed.add(p)
            if not os.path.isfile(p) or _sha(p) != h:
                why.append('%s: %s does not match its seal' % (tag, rel))
        for d, dirs, files in os.walk(st):                  # a sealed stage holds exactly what its seal lists
            for x in sorted(dirs + files):
                p = os.path.join(d, x)
                if os.path.islink(p):
                    why.append('%s: a symlink in the sealed stage: %s' % (tag, os.path.relpath(p, st)))
                elif x in files and p != sums and p not in listed:
                    why.append('%s: a file in the sealed stage that the seal does not list: %s' % (tag, os.path.relpath(p, st)))
        if verified is not None and len(why) == before:
            verified.append({'episode': tag, 'episode_id': a.get('episode_id'), 'seal_sha256': digest, 'files': len(listed)})
    return why


def _identity(p):
    return _sha(p) if os.path.isfile(p) and not os.path.islink(p) else 'not a regular file%s' % (': -> ' + os.readlink(p) if os.path.islink(p) else '')


def input_identity(c, campaign, recorded, store=None):
    """{name: sha256} of the records this derivation depends on. Taken before the run and again after it: any change means
    the inputs were not stable and the derivation is not a result. It covers the campaign's own records and binaries (all
    of <store>/factory/<UTC>/ except the sealed stages, which seal_problems verifies before and after), the store's
    approved/ and releases/ (the provider reads both), and the recorded post-seal records."""
    out = {'CAMPAIGN.json': _sha(campaign)}
    run_dir = os.path.dirname(os.path.dirname(campaign))
    for d, dirs, files in os.walk(run_dir):
        dirs[:] = sorted(x for x in dirs if not (x == 'state' and os.path.basename(d) == 'run'))
        for f in sorted(files):
            out['campaign:' + os.path.relpath(os.path.join(d, f), run_dir)] = _identity(os.path.join(d, f))
    for sub in ('approved', 'releases') if store else ():
        for d, dirs, files in os.walk(os.path.join(store, sub)):
            dirs.sort()
            for f in sorted(files):
                out['store:' + os.path.relpath(os.path.join(d, f), store)] = _identity(os.path.join(d, f))
    for _, a in attempts(c):
        rd = a.get('run_dir')
        if not isinstance(rd, str):
            continue
        for name, p in (('state/SHA256SUMS', os.path.join(rd, 'state', 'SHA256SUMS')),
                        ('lifecycle/EPISODE.json', os.path.join(os.path.dirname(os.path.realpath(rd)), 'lifecycle', 'EPISODE.json'))):
            if os.path.isfile(p):
                out['%s:%s' % (a.get('episode_id'), name)] = _sha(p)
    for name in POST_SEAL_NAMES:
        for p in sorted(glob.glob(os.path.join(recorded, 'run', '**', name), recursive=True)):
            out[os.path.relpath(p, recorded)] = _sha(p)
    return out


def requalify(source_sha, reason, store, campaign, recorded, root, held, busy, step, expected_seals=None, log=print, expected_campaign_id=None):
    """(exit code, REQUALIFICATION record or None, why refused or None). One campaign record; see the module docstring."""
    def refuse(why):
        log('refused: %s' % why)
        return 2, None, why

    lock = os.path.join(store, 'WRITER.lock')
    if not os.path.isfile(lock) or os.path.islink(lock):
        return refuse('no regular Factory writer lock file %s (not a Factory store?)' % lock)
    if hold_files(store):
        return refuse('a host hold file is present: %s' % ', '.join(hold_files(store)))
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
    why = campaign_problems(c, campaign, store)
    if why:
        return refuse('not a finished, sealed campaign record of this store: %s' % '; '.join(why))
    if expected_campaign_id is not None and c['campaign_id'] != expected_campaign_id:
        return refuse('the ledger names campaign %s for this record, the record is campaign %s' % (expected_campaign_id, c['campaign_id']))
    verified = []
    why = seal_problems(c, expected_seals, verified)
    if why:
        return refuse('a sealed input does not verify: %s' % '; '.join(why[:6]))
    cid = c['campaign_id']
    if not os.path.isdir(recorded):
        return refuse('the recorded post-seal directory %s is not a directory' % recorded)
    out = os.path.join(root, cid, '%s-%s' % (reason, source_sha[:12]))
    why = output_problem(out, (('the store', store), ('this repository', REPO),
                               ('the directory that holds the recorded post-seal outputs', os.path.dirname(recorded))))
    if why:
        return refuse(why)
    old = os.path.join(recorded, 'episode-science', 'EPISODE-SCIENCE-STEP.json')
    old_sha = _sha(old) if os.path.isfile(old) else None
    inputs = input_identity(c, campaign, recorded, store)       # the last read before anything is created
    os.makedirs(out)
    if step is None:
        sys.path.insert(0, HERE)
        import episode_science_step
        step = episode_science_step.main
    roots = [r for r in (os.path.join(recorded, 'run'),) if os.path.isdir(r)]
    args = ['--store', store, '--campaign', campaign, '--out', os.path.join(out, 'episode-science')]
    for r in roots:
        args += ['--post-seal-root', r]
    step_error = None
    try:
        step(args)
    except (Exception, SystemExit) as e:     # noqa: BLE001 - the derivation failed: the record below must say so
        step_error = 'the step raised %s: %s' % (type(e).__name__, str(e)[:300])
    new = os.path.join(out, 'episode-science', 'EPISODE-SCIENCE-STEP.json')
    rec = {'schema': SCHEMA, 'reason': reason, 'source_git_sha': source_sha, 'campaign_id': cid, 'campaign': campaign,
           'campaign_sha256': inputs['CAMPAIGN.json'], 'recorded': recorded, 'post_seal_roots': roots,
           'recorded_step_record': None if old_sha is None else {'path': old, 'sha256': old_sha},
           'recorded_step_unchanged': None if old_sha is None else _sha(old) == old_sha,
           'new_step_record': None, 'status': 'MISSING', 'error': step_error or 'the step wrote no record', 'episodes': [],
           'seals_verified': verified,
           'note': 'an ADDITIONAL derivation: the recorded post-seal outputs are kept unchanged and are not superseded by this file',
           'written_at': _now()}
    if os.path.isfile(new):
        with open(new) as f:
            s = json.load(f)
        rec.update(new_step_record={'path': new, 'sha256': _sha(new)}, status=s.get('status'), error=s.get('error'),
                   tools=s.get('tools'), snapshot=s.get('snapshot'), logs=s.get('logs'),
                   episodes=[{k: e.get(k) for k in ('lifecycle', 'episode_id', 'q1', 'q2', 'q1_reasons', 'q2_reasons')}
                             for e in s.get('episodes', [])])
        if step_error:
            rec.update(status='MISSING', error=step_error)
        elif rec['status'] == 'OK' and len(rec['episodes']) != len(verified):
            rec.update(status='MISSING', error='the step reported %d episode(s) for %d sealed, executed attempt(s)' % (len(rec['episodes']), len(verified)))
    unstable = []
    again = seal_problems(c, expected_seals)
    if again:
        unstable.append('a sealed stage no longer verifies: %s' % '; '.join(again[:3]))
    after = input_identity(c, campaign, recorded, store)
    changed = sorted(k for k in set(inputs) | set(after) if inputs.get(k) != after.get(k))
    if changed:
        unstable.append('an input changed during the run: %s' % ', '.join(changed[:6]))
    if held(lock) is not False:
        unstable.append('the Factory writer lock was taken, or became unreadable, during the run')
    if busy() != []:
        unstable.append('a campaign, launch or post-seal process started during the run')
    if rec['recorded_step_unchanged'] is False:
        unstable.append('the recorded step record changed during the run')
    rec.update(sealed_inputs=inputs, inputs_stable=not unstable, instability=unstable)
    if unstable:
        rec['status'] = 'INPUTS_NOT_STABLE'       # whatever the step said, this derivation is not a result
    p = os.path.join(out, 'REQUALIFICATION.json')
    with open(p, 'x') as f:
        json.dump(rec, f, indent=1, sort_keys=True)
        f.write('\n')
    os.chmod(p, 0o444)
    rec['_path'], rec['_sha256'] = p, _sha(p)
    log('requalification: %s (%d episodes) %s sha256 %s' % (rec['status'], len(rec['episodes']), p, rec['_sha256']))
    if unstable:
        log('ERROR: %s' % '; '.join(unstable))
        return 1, rec, None
    return (0 if rec['status'] == 'OK' else 3), rec, None


def read_ledger(path):
    """(events, problems) of a driver ledger (live_campaign.py): one JSON object per line."""
    events, why = [], []
    with open(path) as f:
        for n, line in enumerate(f, 1):
            if line.strip():
                try:
                    e = json.loads(line)
                except ValueError as x:
                    why.append('line %d is not JSON: %s' % (n, x))
                    continue
                if not isinstance(e, dict) or 'event' not in e:
                    why.append('line %d is not an event object' % n)
                    continue
                events.append(e)
    if not events or events[0].get('event') != 'CAMPAIGN_START':
        why.append('the first event is not CAMPAIGN_START')
    if not events or events[-1].get('event') not in TERMINAL:
        why.append('the last event is not a terminal event (%s): the driver may still be running' % ' or '.join(TERMINAL))
    if sum(1 for e in events if e.get('event') in TERMINAL) > 1 or sum(1 for e in events if e.get('event') == 'CAMPAIGN_START') > 1:
        why.append('more than one start or terminal event')
    return events, why


def requalify_ledger(a, store, root, held, busy, step):
    ledger = os.path.realpath(os.path.expanduser(a.ledger))
    name = re.sub(r'[^A-Za-z0-9._-]', '_', os.path.splitext(os.path.basename(ledger))[0])
    index_path = os.path.join(root, 'REQUALIFICATION-INDEX.%s.%s-%s.json' % (name, a.reason, a.source_sha[:12]))
    try:
        events, why = read_ledger(ledger)
    except OSError as e:
        events, why = [], ['unreadable: %s' % e]
    if why:
        print('refused: the ledger %s cannot be used: %s' % (ledger, '; '.join(why)))
        print('NOT STARTED: nothing written')
        return 2
    why = output_problem(index_path, (('the store', store), ('this repository', REPO),
                                      ('the directory that holds the ledger and the recorded post-seal outputs', os.path.dirname(ledger))))
    if why:
        print('refused: %s' % why)
        print('NOT STARTED: nothing written')
        return 2
    ledger_sha = _sha(ledger)
    start, end = events[0], events[-1]
    planned = [s for s in (start.get('scenarios') or []) if isinstance(s, str)]
    rows, codes = [], []
    for e in events:
        if e.get('event') != 'SCENARIO':
            continue
        eps = [x for x in (e.get('episodes') or []) if isinstance(x, dict)]
        row = {'scenario': e.get('scenario'), 'campaign_id': e.get('campaign_id'), 'campaign_record': e.get('campaign_record'),
               'factory': {'outcome': e.get('outcome'), 'record_status': e.get('status'), 'started_at': e.get('started_at'), 'ended_at': e.get('ended_at'),
                           'guard_breaching_ticks': e.get('guard_breaching_ticks'), 'global_stop': e.get('global_stop'),
                           'episodes': [{k: x.get(k) for k in ('key', 'episode_id', 'episode_result', 'result', 'manifestation',
                                                               'recovery', 'cleanup', 'seal_sha256', 'reasons')} for x in eps]},
               'requalification': None}
        sealed = {x['episode_id']: x['seal_sha256'] for x in eps if x.get('episode_id') and x.get('seal_sha256')}
        if not sealed:
            row['class'] = 'NO_SEALED_EPISODE'
            row['why_not_requalified'] = 'the ledger records no sealed episode for this scenario (nothing was started or nothing was sealed)'
        elif not (isinstance(e.get('campaign_record'), str) and isinstance(e.get('campaign_id'), str) and CAMPAIGN_ID_RE.match(e['campaign_id'])):
            row['class'] = 'REFUSED'
            row['why_not_requalified'] = 'the ledger names no campaign record or campaign id for this scenario'
            codes.append(3)
        else:
            row['class'] = 'SEALED'
            code, rec, refused = requalify(a.source_sha, a.reason, store, os.path.realpath(e['campaign_record']),
                                           os.path.join(os.path.dirname(ledger), e['campaign_id']), root, held, busy, step, sealed,
                                           expected_campaign_id=e['campaign_id'])
            codes.append(code if code != 2 else 3)
            if rec is None:
                row['class'], row['why_not_requalified'] = 'REFUSED', refused
            else:
                row['requalification'] = {'status': rec['status'], 'record': rec['_path'], 'record_sha256': rec['_sha256'],
                                          'inputs_stable': rec['inputs_stable'], 'error': rec.get('error'), 'episodes': rec['episodes']}
        rows.append(row)
    launched = [r['scenario'] for r in rows]
    index = {'schema': INDEX_SCHEMA, 'written_at': _now(),
             'ledger': {'path': ledger, 'sha256': ledger_sha, 'events': len(events)},
             'driver_campaign': {'mode': start.get('mode'), 'started_at': start.get('at'), 'scenarios_planned': planned,
                                 'produced_by_odys_commit': start.get('frozen_odys'),
                                 'terminal_event': {k: end.get(k) for k in ('event', 'at', 'reason') if k in end}},
             'scenarios_never_launched': [s for s in planned if s not in launched],
             'requalified_by': {'source_git_sha': a.source_sha, 'reason': a.reason},
             'scenarios': rows,
             'statement': 'Individual sealed episodes were requalified, one store campaign record at a time. The driver campaign is '
                          'described only by its own ledger: its terminal event is quoted above unchanged. Nothing here states, or may '
                          'be read to state, that the driver campaign as a whole completed. The original records are unchanged; Q1 and '
                          'Q2 are the evaluator\'s verdicts.'}
    os.makedirs(root, exist_ok=True)
    with open(index_path, 'x') as f:
        json.dump(index, f, indent=1, sort_keys=True)
        f.write('\n')
    os.chmod(index_path, 0o444)
    print('requalification index: %s (terminal event %s; %d scenario(s) in the ledger, %d never launched) sha256 %s'
          % (index_path, end.get('event'), len(rows), len(index['scenarios_never_launched']), _sha(index_path)))
    done = sum(1 for r in rows if r['requalification'] is not None)
    print('requalified %d of %d launch(es); %d had no sealed episode; %d refused' % (
        done, len(rows), sum(1 for r in rows if r['class'] == 'NO_SEALED_EPISODE'), sum(1 for r in rows if r['class'] == 'REFUSED')))
    return max(codes) if codes else 0      # a ledger whose launches sealed nothing is indexed in full: there was nothing to requalify


def main(argv=None, git=git_state, held=lock_held, step=None, busy=busy_processes):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    for k in ('source-sha', 'out-root', 'reason'):
        ap.add_argument('--' + k, required=True)
    ap.add_argument('--campaign')
    ap.add_argument('--recorded')
    ap.add_argument('--ledger')
    ap.add_argument('--store', default=os.environ.get('ODYS_FACTORY_STORE', '~/factory-store'))
    a = ap.parse_args(argv)
    ex = lambda p: os.path.realpath(os.path.expanduser(p))   # noqa: E731
    store, root = ex(a.store), ex(a.out_root)

    def refuse(why):
        print('refused: %s' % why)
        print('NOT STARTED: nothing written')
        return 2

    if bool(a.ledger) == bool(a.campaign) or bool(a.campaign) != bool(a.recorded):
        return refuse('give either --ledger, or --campaign with --recorded')
    if not re.match(r'^[0-9a-f]{40}$', a.source_sha):
        return refuse('--source-sha is not 40 lowercase hex')
    if not REASON_RE.match(a.reason):
        return refuse('--reason %r is not an identifier (%s)' % (a.reason, REASON_RE.pattern))
    head, dirty = git(REPO)
    if head != a.source_sha:
        return refuse('checkout is %s, not %s' % (head, a.source_sha))
    if dirty:
        return refuse('this checkout is not clean (a tracked file differs from %s, or an untracked file exists)' % a.source_sha)
    holds = os.path.dirname(ex(a.ledger)) if a.ledger else os.path.dirname(ex(a.recorded))
    for name, base in (('the store', store), ('this repository', REPO), ('the directory that holds the recorded post-seal outputs', holds)):
        if within(root, base):
            return refuse('--out-root %s lies inside %s' % (root, name))
    if a.ledger:
        return requalify_ledger(a, store, root, held, busy, step)
    code, rec, _ = requalify(a.source_sha, a.reason, store, ex(a.campaign), ex(a.recorded), root, held, busy, step)
    if rec is None:
        print('NOT STARTED: nothing written')
    return code


if __name__ == '__main__':
    sys.exit(main())
