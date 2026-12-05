"""ODYS operator status: one read-only sheet of every authorization, pin and safety latch (stdlib).

It answers "could a launch pass the pre-launch guard now, and until when" from the records alone. It reads; it never
writes, launches or authorizes, and it never takes a lock: lock states are read from /proc/locks.

The answer to "would the guard refuse now" is the guard's own: live_guard.check, the real function, is called on the
store, with one change. Its probe of the Factory writer lock (take it for an instant, release it) is answered from
/proc/locks instead, because only the launch path may take that lock; its process scan is done once by this sheet. So
the sheet cannot be more lenient than the guard on a record the guard reads differently, and when the guard would fail
outright on a malformed record, the sheet says so and shows the launch path closed.

The lines above that answer repeat each consumer's own selection of records and say when they disagree:
  lab scope              the newest LAB-SCOPE*.json by modification time that is a human APPROVE_LAB_INFRA record. The
                         Factory CLI (factory_cli.lab_context) FAILS on an unreadable newest record; the guard and the
                         catalog skip it. Both are shown.
  release authorization  the Factory CLI takes the LAST-NAMED LAB-RELEASE-<release id>-*.json whatever its validity; the
                         guard and the catalog take the latest expiry among valid human records. Both are shown.
  catalog authorization  catalog.governing and catalog.route, unchanged.
  host                   one sample of host_capacity.probe, judged by host_capacity.host_gate itself under the newest
                         ADOPTED policy (the gate's own floors and reasons; its wait for settled samples is not repeated).
  live control plane     the separate checkout a live launch would run (live_scenario.sh, live_guard.py), its commit, and
                         which Factory source files differ from this checkout.
What it does not do: the Factory's own validation of the store, the lab verification (`odys doctor` runs both) and
release_proof.verify (installed binaries, cluster binding; a plan or a launch runs it). Each can still refuse a launch
that this sheet shows as open.

  python3 -I -B apps/odys-demo/odys_status.py [--json] [--tools] [--margin-s 5400] [--store DIR]
      [--refusal-counts FILE ...] [--refusal-config FILE]
  python3 -I -B apps/odys-demo/odys_status.py --require-idle [--store DIR]
--refusal-counts adds the security refusal counts the Mission Control servers keep (odys.refusal-counts.v1: fixed reason
code and minute only) and the warnings ops/factory/v2/refusal_watch.py raises on them at the configured thresholds. The sheet
only reads them: it never escalates (`odys security check --escalate` does, through the notification-only escalate action).
Exit 0 when the sheet could be written: it is a report, not a gate. --require-idle prints nothing and exits 0 when the
Factory writer lock is free and no campaign, launch or post-seal process runs; otherwise it says why and exits 2 (`odys
plan` asks this before it starts, because a plan takes the writer lock for an instant).
"""
import argparse
import errno
import glob
import json
import os
import shutil
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
FACTORY_OPS = os.path.expanduser(os.environ.get('ODYS_FACTORY_OPS', os.path.join(REPO, 'ops', 'factory')))
ENV_NOT_CHECKED = 'no stamped environment record to check the authorized cluster against (fail closed)'
HEAVY = ('go test', 'go build', 'go vet', 'npm ', 'vitest', 'playwright', 'portable-check')     # live_guard.HEAVY
RENEW = {'release authorization': 'the authorization script of the installed release, ops/factory/v2/operator/1x-*-release-<rev8>.sh (human-only; `odys lab` names it)',
         'lab scope': 'the next ops/factory/v2/operator/2x-adopt-lab-scope-N.sh (human-only)',
         'catalog authorization': 'ops/factory/v2/operator/60-adopt-catalog-authorization.sh <n> (human-only)'}


def lock_state(path, st=None):
    """FREE / HELD / ABSENT / UNKNOWN, from /proc/locks. The file is never opened for locking. st: the stat of an open file."""
    try:
        st = st or os.stat(path)
    except OSError:
        return 'ABSENT'
    want = '%02x:%02x:%d' % (os.major(st.st_dev), os.minor(st.st_dev), st.st_ino)
    try:
        with open('/proc/locks') as f:
            return 'HELD' if any(want in line.split() for line in f) else 'FREE'
    except OSError:
        return 'UNKNOWN'


def guard_reasons(store, rev, img, margin_s, now):
    """What the pre-launch guard itself answers for this store now ([] = it would let a launch pass): live_guard.check, with
    its lock probe read-only and without its process scan. A guard that fails outright on a record does not launch either.

    The guard asks "can I take the writer lock now" by taking it for an instant. Inside this call the locking module the
    guard uses is replaced by a stand-in that answers the same question from /proc/locks, so nothing is taken."""
    import live_guard
    real = live_guard.fcntl

    class ReadOnlyLocks:
        LOCK_EX, LOCK_NB, LOCK_UN = real.LOCK_EX, real.LOCK_NB, real.LOCK_UN

        @staticmethod
        def flock(fd, op):
            if not op & real.LOCK_UN and lock_state(None, os.fstat(fd)) == 'HELD':
                raise BlockingIOError(errno.EWOULDBLOCK, 'held by another process (read from /proc/locks)')

    live_guard.fcntl = ReadOnlyLocks
    try:
        why, _ = live_guard.check(store, rev, img, margin_s, now=now, heavy_scan=False)
        return list(why)
    except Exception as e:     # noqa: BLE001 - the guard does not survive every malformed record; then nothing is launched
        return ['the pre-launch guard itself fails on this store (%s: %s): it exits non-zero and nothing is launched' % (type(e).__name__, str(e)[:200])]
    finally:
        live_guard.fcntl = real


def idle_problems(store):
    """Why a command that takes the Factory writer lock, even for an instant, must not start now ([] = it may). A running
    campaign that meets a competing writer stops, so such a command is never started beside one."""
    import requalify_campaign as rq
    why, state = [], lock_state(os.path.join(store, 'WRITER.lock'))
    if state == 'HELD':
        why.append('the Factory writer lock of %s is held: a campaign or another writer is at work' % store)
    elif state == 'UNKNOWN':
        why.append('the state of the Factory writer lock of %s cannot be read (/proc/locks)' % store)
    busy = rq.busy_processes()
    if busy is None:
        why.append('the process table cannot be read')
    elif busy:
        why.append('a campaign, launch or post-seal process is running: %s' % busy[:3])
    return why


def left(t, now):
    if t is None:
        return None
    s = int(t - now)
    return '%s%dh%02dm' % ('-' if s < 0 else '', abs(s) // 3600, abs(s) % 3600 // 60)


def heavy_processes():
    try:
        out = subprocess.run(['ps', '-eo', 'pid=,args='], capture_output=True, text=True, timeout=10).stdout.splitlines()
    except (OSError, subprocess.SubprocessError):
        return None
    mine = str(os.getpid())
    rows = [line.strip().partition(' ') for line in out]
    return [args.strip()[:100] for pid, _, args in rows if pid != mine and any(h in args for h in HEAVY) and 'live_guard' not in args]


def tools():
    """What this checkout needs beyond the standard library, and whether this host has it. Versions are what each tool prints."""
    def version(*argv):
        try:
            p = subprocess.run(list(argv), capture_output=True, text=True, timeout=10)
            line = (p.stdout or p.stderr).strip().splitlines()[0] if p.returncode == 0 else None
            return line and next((w for w in line.split() if any(c.isdigit() for c in w)), line)[:40]      # the version word
        except (OSError, subprocess.SubprocessError, IndexError):
            return None

    models = os.path.expanduser(os.environ.get('ODYS_MODELS_PYTHON', '~/odys-venvs/models/bin/python'))
    node = shutil.which('node') or os.path.expanduser('~/odys-venvs/node/bin/node')
    return [{'tool': 'python', 'found': sys.version.split()[0], 'needed_for': 'everything'},
            {'tool': 'git', 'found': version('git', '--version'), 'needed_for': 'replay and requalification (they name their source commit)'},
            {'tool': 'model runtime', 'found': version(models, '--version') if os.path.isfile(models) else None,
             'needed_for': 'M1-M5 scoring: replay and the model items of `odys check` (%s)' % models},
            {'tool': 'go', 'found': version('go', 'version') if shutil.which('go') else None, 'needed_for': 'Mission Control servers and their tests'},
            {'tool': 'node', 'found': version(node, '--version') if os.path.isfile(node) else None,
             'needed_for': 'the Mission Control web build and browser checks (%s)' % node}]


def launch_control_plane(repo=None, ops=None):
    """Which Factory control plane a LIVE launch would run, and whether it is this checkout's. The launch wrapper
    (live_scenario.sh) changes into ~/odys and its guard imports from ODYS_FACTORY_OPS (default ~/odys/ops/factory): a
    separate checkout, whose revision nothing pins. This block only makes that pairing visible. It reads; with
    GIT_OPTIONAL_LOCKS=0 git writes nothing there, not even a refreshed index."""
    import hashlib
    repo = repo or REPO
    ops = os.path.expanduser(ops or os.environ.get('ODYS_FACTORY_OPS') or '~/odys/ops/factory')
    out = {'path': ops, 'present': os.path.isdir(os.path.join(ops, 'v2')), 'git_head': None, 'clean': None,
           'is_this_checkout': os.path.realpath(ops) == os.path.realpath(os.path.join(repo, 'ops', 'factory')), 'files_compared': 0, 'differing_files': None}
    if not out['present'] or out['is_this_checkout']:
        return out
    top = os.path.dirname(os.path.dirname(os.path.realpath(ops)))

    def git(*a):
        try:
            p = subprocess.run(['git', '-C', top] + list(a), capture_output=True, text=True, timeout=20, env=dict(os.environ, GIT_OPTIONAL_LOCKS='0'))
            return p.stdout.strip() if p.returncode == 0 else None
        except (OSError, subprocess.SubprocessError):
            return None

    out['git_head'] = git('rev-parse', 'HEAD')
    st = git('status', '--porcelain', '--untracked-files=no')
    out['clean'] = None if st is None else st == ''

    def sources(root):
        """Every file of the control plane (ops/factory): code, environment definitions, records. Tests and caches are left out."""
        found = {}
        for d, dirs, files in os.walk(root):
            dirs[:] = sorted(x for x in dirs if x not in ('tests', '__pycache__', 'derive_out'))
            for f in files:
                if not f.endswith('.pyc') and os.path.isfile(os.path.join(d, f)):
                    with open(os.path.join(d, f), 'rb') as fh:
                        found[os.path.relpath(os.path.join(d, f), root)] = hashlib.sha256(fh.read()).hexdigest()
        return found

    try:
        theirs, mine = sources(ops), sources(os.path.join(repo, 'ops', 'factory'))
        out['files_compared'] = len(set(theirs) | set(mine))
        out['differing_files'] = sorted(k for k in set(theirs) | set(mine) if theirs.get(k) != mine.get(k))
    except OSError as e:
        out['differing_files'] = None
        out['error'] = '%s: %s' % (type(e).__name__, e)
    return out


def host_gate_now(store, probe=None):
    """ONE sample of the Factory's own host probe, judged by the Factory's own host gate under the adopted policy. The gate
    itself is called (with a clock that ends its wait after the first sample), so its floors and reasons are never repeated here."""
    out = {'sample': None, 'policy': None, 'meets_host_gate_now': None, 'reasons': [],
           'note': 'one sample; before a launch the Factory waits for several settled samples'}
    try:
        from v2 import host_capacity as hc
        h = (probe or hc.probe)()
        out['sample'] = {k: round(h[k], 2) if isinstance(h.get(k), float) else h.get(k)
                         for k in ('mem_available_gib', 'mem_total_gib', 'balloon_present', 'balloon_now_gib', 'disk_free_gib', 'cpus')}
        pols = sorted(glob.glob(os.path.join(store, 'approved', 'POLICY-*.ADOPTED.json')), key=os.path.getmtime)   # factory_cli.lab_context
        if not pols:
            out['reasons'] = ['no ADOPTED safety policy in the store: the host gate has no floors to apply']
            return out
        with open(pols[-1]) as f:
            pol = json.load(f)
        ticks = iter((0.0,))
        g = hc.host_gate(pol, probe_fn=lambda: h, sleep=lambda s: None, clock=lambda: next(ticks, 1e12))
        out.update(policy=os.path.basename(pols[-1]), meets_host_gate_now=bool(g['samples'][0]['clean']), reasons=list(g['samples'][0]['reasons']))
    except Exception as e:     # noqa: BLE001 - a status sheet reports what it could not evaluate
        out['reasons'] = ['could not be evaluated: %s: %s' % (type(e).__name__, str(e)[:200])]
    return out


def collect(store, margin_s, now=None, heavy=heavy_processes, pins=None, probe=None):
    now = time.time() if now is None else now
    for p in (FACTORY_OPS, HERE):
        if p not in sys.path:
            sys.path.insert(0, p)
    from v2 import catalog, lab_env, release_proof
    import live_campaign
    iso = lambda t: catalog._iso(int(t)) if t else None    # noqa: E731
    out = {'schema': 'odys.operator.status.v1', 'at': iso(now), 'store': store, 'margin_s': margin_s, 'problems': [],
           'limits': 'The launch-path answer is the pre-launch guard\'s own, with its lock probe read from /proc/locks. Not run here: '
                     'the Factory\'s validation of the store, the lab verification, and release_proof.verify (installed binaries, '
                     'cluster binding). Each can still refuse a launch.'}
    rev, img, b5 = pins if pins is not None else live_campaign.read_pins()
    out['pins'] = {'REV': rev, 'IMG': img, 'BRAIN5S': b5}
    try:
        cand, cand_sha = catalog.installed(store)
    except (OSError, ValueError) as e:
        out['problems'].append('no readable installed release record: %s' % e)
        cand, cand_sha = {}, None
    rid, crev = cand.get('release_id'), (cand.get('source') or {}).get('revision')
    out['release'] = {'release_id': rid, 'revision': crev, 'matches_pin': crev is not None and crev == rev}

    # ---- lab scope. First as the Factory CLI selects it (an unreadable newest record is reported, never skipped) ...
    newest = sorted(glob.glob(os.path.join(store, 'approved', 'LAB-SCOPE*.json')), key=os.path.getmtime, reverse=True)
    cli_scope = {'record': None, 'problem': 'no human-approved LAB infrastructure scope'}
    scope, spath = {}, None
    for p in newest:
        try:
            with open(p) as f:
                s = json.load(f)
            hit = s.get('decision') == 'APPROVE_LAB_INFRA' and s.get('operator_is_human') is True
        except Exception as e:     # noqa: BLE001 - the CLI raises on this record: say so
            if cli_scope['record'] is None and cli_scope.get('problem', '').startswith('no human'):
                cli_scope = {'record': os.path.basename(p), 'problem': 'the Factory CLI would fail on this record: %s: %s' % (type(e).__name__, e)}
            continue                # ... then as the guard and the catalog select it (they skip an unreadable record)
        if hit:
            scope, spath = s, p
            if cli_scope['record'] is None:
                cli_scope = {'record': os.path.basename(p), 'problem': None}
            break
    sprob, sx = ['no human APPROVE_LAB_INFRA scope'], None
    if spath is not None:
        sprob = lab_env.scope_problems(scope, spath, store, now)
        if not sprob:
            try:
                sx = catalog._epoch(scope['expires_at'])
            except (KeyError, ValueError, TypeError) as e:
                sprob = ['expires_at cannot be read: %s' % e]
    simg = (scope.get('runtime_image') or {}).get('digest')
    out['lab_scope'] = {'record': os.path.basename(spath) if spath else None, 'operator': scope.get('operator'),
                        'expires_at': scope.get('expires_at'), 'left': left(sx, now), 'problems': sprob,
                        'image_matches_pin': simg is not None and simg == img, 'factory_cli_selects': cli_scope,
                        'consumers_agree': cli_scope['problem'] is None and cli_scope['record'] == (os.path.basename(spath) if spath else None)}

    # ---- release authorization: what each consumer selects
    cli = {'record': None, 'expires_at': None, 'problems': ['no FACTORY_LAB release authorization for the installed release']}
    names = sorted(glob.glob(os.path.join(store, 'approved', 'LAB-RELEASE-%s-*.json' % glob.escape(rid))), reverse=True) if rid else []
    cli_t = None
    if names:
        try:
            with open(names[0]) as f:
                rec = json.load(f)
            why = [w for w in release_proof.lab_authorization_problems(rec, cand, cand_sha, None, int(now)) if w != ENV_NOT_CHECKED]
            cli = {'record': os.path.basename(names[0]), 'expires_at': rec.get('expires_at') if isinstance(rec, dict) else None, 'problems': why}
            cli_t = catalog._epoch(rec['expires_at']) if not why else None
        except Exception as e:     # noqa: BLE001
            cli = {'record': os.path.basename(names[0]), 'expires_at': None, 'problems': ['unreadable: %s: %s' % (type(e).__name__, e)]}
    import live_guard                                          # its own time parser: what the guard cannot read is no authorization
    guard_t = None                                             # live_guard.check: the latest expiry among valid human records
    for p in glob.glob(os.path.join(store, 'approved', 'LAB-RELEASE-*.json')):
        try:
            with open(p) as f:
                r = json.load(f)
            rel = r.get('release') or {}
            t0, t1 = live_guard.epoch(r['authorized_at']), live_guard.epoch(r['expires_at'])
        except (OSError, ValueError, KeyError, TypeError, AttributeError):
            continue
        if r.get('operator_is_human') is True and rel.get('release_id') == rid and rel.get('candidate_sha256') == cand_sha and t0 <= now < t1:
            guard_t = t1 if guard_t is None else max(guard_t, t1)
    cat_t = catalog.release_auth_expiry(store, cand, cand_sha, now) if cand_sha else None
    agree = cli_t is not None and cli_t == guard_t == cat_t
    out['release_authorization'] = {'factory_cli': cli, 'live_guard_expires_at': iso(guard_t), 'catalog_expires_at': iso(cat_t),
                                    'consumers_agree': agree, 'left': left(guard_t, now), 'cluster_binding': 'NOT_CHECKED_HERE'}

    # ---- catalog authorization: the control plane's own answer, per scenario
    cat = {'state': 'NONE', 'record': None, 'problems': [], 'valid_until': None, 'scenarios': {}}
    try:
        grec, gwhy = catalog.governing(store, now)
    except Exception as e:     # noqa: BLE001
        grec, gwhy = None, []
        out['problems'].append('the catalog authorization could not be read: %s: %s' % (type(e).__name__, e))
    if grec is not None:
        doc = grec['doc'] if isinstance(grec.get('doc'), dict) else {}
        cat.update(state='NOT_IN_FORCE' if gwhy else 'IN_FORCE', record=os.path.basename(grec['path']), problems=gwhy, valid_until=doc.get('valid_until'))
        for k in catalog.SCENARIOS:
            try:
                r = catalog.route(store, k, now)
                cat['scenarios'][k] = {'state': r['state'], 'used': r['used'], 'budget': r['budget'], 'problems': r['problems']}
            except Exception as e:     # noqa: BLE001
                cat['scenarios'][k] = {'state': 'UNKNOWN', 'used': None, 'budget': None, 'problems': ['%s: %s' % (type(e).__name__, e)]}
    out['catalog'] = cat

    # ---- latches, locks, host
    stop = os.path.join(store, 'STOP')
    out['stop_latch'] = os.path.lexists(stop)               # as the Factory's preflight reads it: a dangling link is a latch
    out['writer_lock'] = lock_state(os.path.join(store, 'WRITER.lock'))
    busy = heavy()
    out['heavy_processes'] = busy
    guard = guard_reasons(store, rev, img, margin_s, now)   # the guard's own answer, in its own words and order
    if busy:
        guard.append('heavy background workload running: %s' % busy[:3])      # the guard's process scan, done once, here
    if out['stop_latch'] and not os.path.exists(stop):
        guard.append('the STOP latch is a dangling link: the guard does not see it, the Factory\'s preflight does and refuses')
    if out['writer_lock'] == 'UNKNOWN':
        guard.append('the state of the Factory writer lock cannot be read here (/proc/locks): the guard would try the lock, this sheet does not')
    out['heavy_lock'] = lock_state(os.path.expanduser(os.environ.get('ODYS_HEAVY_LOCK', '~/odys-work/.heavy.lock')))
    holds = os.environ.get('HOLD_FILES') or (os.path.expanduser('~/odys-work/completion/LIVE-HOLD') + ':' + os.path.join(store, 'STOP'))   # empty = unset
    out['hold_files'] = [f for f in holds.split(':') if f and os.path.exists(f)]
    out['host'] = host_gate_now(store, probe)
    out['launch_control_plane'] = launch_control_plane()
    try:
        import pilot_gate
        ok, why = pilot_gate.check(rev, img, b5)
        out['pilot_gate'] = {'passed': bool(ok), 'why': list(why or []), 'ledger': pilot_gate.default_ledger(rev)}
    except Exception as e:     # noqa: BLE001 - a status sheet reports what it could not read
        out['pilot_gate'] = {'passed': None, 'why': ['%s: %s' % (type(e).__name__, e)], 'ledger': None}
    out['pre_launch_guard'] = {'would_refuse': guard, 'note': 'live_guard.check itself, with its writer-lock probe answered from /proc/locks '
                                                              'and its process scan done once by this sheet'}
    consistent = agree and out['lab_scope']['consumers_agree'] and not out['problems']
    out['consumers_agree'] = bool(consistent) if (names or spath) else None
    out['last_guarded_launch'] = iso(min(guard_t, sx) - margin_s) if (guard_t and sx and not guard) else None
    out['launch_path'] = 'CLOSED' if guard else 'OPEN_FOR_THE_GUARD'
    return out


def render(s):
    yes = lambda b: 'yes' if b else 'NO'   # noqa: E731
    ra, sc, cat = s['release_authorization'], s['lab_scope'], s['catalog']
    lines = ['ODYS status at %s   (read-only: nothing here authorizes or launches)' % s['at'],
             'store                 %s' % s['store'],
             'pins                  REV %s  IMG %s  BRAIN5S %s' % (str(s['pins']['REV'])[:12], str(s['pins']['IMG'])[:19], s['pins']['BRAIN5S']),
             'installed release     %s  revision %s  matches pin: %s' % (s['release']['release_id'], str(s['release']['revision'])[:12], yes(s['release']['matches_pin'])),
             'release authorization valid until %s (%s left) for the guard and the catalog' % (ra['live_guard_expires_at'], ra['left'])
             if ra['live_guard_expires_at'] else 'release authorization NONE VALID NOW for the guard and the catalog',
             '    Factory CLI reads %s%s' % (ra['factory_cli']['record'], ''.join('\n        problem: ' + w for w in ra['factory_cli']['problems']))]
    if ra['factory_cli']['record'] and not ra['consumers_agree'] and ra['live_guard_expires_at']:
        lines.append('    CONSUMERS DISAGREE: the CLI and the guard do not select the same authorization')
    lines.append('lab scope             %s  operator %s  expires %s (%s left)  image matches pin: %s' % (
        sc['record'], sc['operator'], sc['expires_at'], sc['left'], yes(sc['image_matches_pin'])))
    lines += ['    problem: %s' % w for w in sc['problems']]
    if not sc['consumers_agree'] and sc['factory_cli_selects']['problem']:
        lines.append('    CONSUMERS DISAGREE: %s %s' % (sc['factory_cli_selects']['record'], sc['factory_cli_selects']['problem']))
    lines.append('catalog authorization %s  %s  valid until %s' % (cat['record'] or 'none', cat['state'], cat['valid_until']))
    lines += ['    not in force: %s' % w for w in cat['problems']]
    if cat['scenarios']:
        lines.append('    launches used     ' + '  '.join('%s %s/%s' % (k, v['used'], v['budget']) for k, v in cat['scenarios'].items() if v['budget'] is not None))
        blocked = {k: v for k, v in cat['scenarios'].items() if v['state'] not in ('GOVERNED',)}
        lines += ['    %-7s %s%s' % (k, v['state'], ': ' + v['problems'][0][:150] if v['problems'] else '') for k, v in blocked.items()]
    pg = s['pilot_gate']
    lines += ['STOP latch            %s' % ('SET' if s['stop_latch'] else 'absent'),
              'writer lock           %s      heavy lock %s      hold files %s' % (s['writer_lock'], s['heavy_lock'], ', '.join(s['hold_files']) or 'none'),
              'pilot gate            %s   (the pilot ledger of this host%s; it does not follow --store)' % (
                  'PASS' if pg['passed'] else 'not readable' if pg['passed'] is None else 'REFUSED',
                  ', ' + os.path.basename(pg['ledger']) if pg.get('ledger') else '')]
    lines += ['    %s' % w for w in pg['why'][:4]]
    hs = s['host']
    if hs['sample']:
        x = hs['sample']
        lines.append('host                  MemAvailable %s of %s GiB, balloon %s GiB, disk free %s GiB, %s CPUs' % (
            x['mem_available_gib'], x['mem_total_gib'], x['balloon_now_gib'], x['disk_free_gib'], x['cpus']))
    lines.append('    host gate         %s (%s)' % (
        'met now under %s' % hs['policy'] if hs['meets_host_gate_now'] else 'NOT MET now' if hs['meets_host_gate_now'] is False else 'not evaluated', hs['note']))
    lines += ['        %s' % w for w in hs['reasons']]
    lines += render_control_plane(s['launch_control_plane'])
    g = s['pre_launch_guard']['would_refuse']
    if g:
        lines.append('launch path           CLOSED: the pre-launch guard would refuse')
        lines += ['    %s' % w for w in g]
        need = []
        if any('release authorization' in w or 'FACTORY_LAB authorization' in w for w in g):
            need.append('release authorization')
        if any(w.startswith('scope ') or 'APPROVE_LAB_INFRA' in w for w in g):
            need.append('lab scope')
        if cat['state'] != 'IN_FORCE':
            need.append('catalog authorization')
        lines += ['    to reopen, the operator runs: %s' % RENEW[k] for k in dict.fromkeys(need)]
    else:
        lines.append('launch path           open for the pre-launch guard; last guarded launch %s (margin %d s)' % (s['last_guarded_launch'], s['margin_s']))
    lines += ['problem: %s' % p for p in s['problems']]
    lines.append(s['limits'])
    return '\n'.join(lines)


def render_control_plane(c):
    if c['is_this_checkout']:
        return ['live control plane    this checkout (%s)' % c['path']]
    if not c['present']:
        return ['live control plane    none at %s: a live launch cannot be started from this host' % c['path']]
    d = c['differing_files']
    same = 'not compared' if d is None else 'the same control-plane files as this checkout (%d files)' % c['files_compared'] if not d else \
        '%d of %d control-plane files differ from this checkout: %s%s' % (len(d), c['files_compared'], ', '.join(d[:4]), ', ...' if len(d) > 4 else '')
    return ['live control plane    %s at %s%s; %s' % (c['path'], str(c['git_head'])[:12], '' if c['clean'] else ' (TRACKED CHANGES)' if c['clean'] is False else ' (state unknown)', same),
            '    a live launch runs that checkout, not this one, and nothing pins its revision: confirm it before a launch']


def refusal_section(paths, config_path=None):
    """The refusal counts of the given files judged by refusal_watch at the configured thresholds. Read-only."""
    if FACTORY_OPS not in sys.path:
        sys.path.insert(0, FACTORY_OPS)
    from v2 import refusal_watch as rw
    out = {'files': [], 'warnings': [], 'problems': [],
           'note': 'counts of the fixed refusal codes only; read here, never escalated (odys security check --escalate)'}
    try:
        cfg = rw.config(rw._read_json(config_path, 'thresholds config') if config_path else None)
    except rw.RefusalWatchRefused as e:
        out['problems'].append(str(e))
        cfg = rw.config(None)
    out['thresholds'], out['dedup_s'] = cfg['thresholds'], cfg['dedup_s']
    snaps = []
    for p in paths:
        if not os.path.lexists(p):
            out['files'].append({'path': p, 'state': 'ABSENT', 'server': None, 'windows': None})
            continue
        try:
            snap = rw.load(p)
        except rw.RefusalWatchRefused as e:
            out['files'].append({'path': p, 'state': 'REFUSED', 'server': None, 'windows': None})
            out['problems'].append(str(e))
            continue
        snaps.append(snap)
        out['files'].append({'path': p, 'state': 'READ', 'server': snap['server'], 'windows': len(snap['windows'])})
    try:
        out['warnings'] = rw.assess(snaps, cfg)
    except rw.RefusalWatchRefused as e:
        out['problems'].append(str(e))
    return out


def render_refusals(r):
    n = len(r['warnings'])
    lines = ['security refusals    %d warning%s at %s (dedup %d s)' % (
        n, '' if n == 1 else 's', ', '.join('%s %d' % kv for kv in sorted(r['thresholds'].items())) or 'no thresholds', r['dedup_s'])]
    for f in r['files']:
        lines.append('    %s' % ('%s: %d windows (%s)' % (f['server'], f['windows'], f['path']) if f['state'] == 'READ' else
                                 '%s: not written (the server was not started with --refusal-counts, or not yet)' % f['path']
                                 if f['state'] == 'ABSENT' else '%s: REFUSED' % f['path']))
    lines += ['    WARNING %(server)s %(code)s: %(count)d refusals in %(window_s)d s from %(window_start)s (threshold %(threshold)d)'
              % w for w in r['warnings']]
    lines += ['    problem: %s' % p for p in r['problems']]
    lines.append('    ' + r['note'])
    return lines


def render_tools(ts):
    return ['tools                 ' + ', '.join('%s %s' % (t['tool'], t['found'] or 'ABSENT') for t in ts)] + \
           ['    %s is absent: needed for %s' % (t['tool'], t['needed_for']) for t in ts if not t['found']]


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--json', action='store_true')
    ap.add_argument('--tools', action='store_true', help='also list the tools this checkout needs and whether this host has them')
    ap.add_argument('--margin-s', type=int, default=5400)      # live_guard's default margin
    ap.add_argument('--store', default=os.environ.get('ODYS_FACTORY_STORE', '~/factory-store'))
    ap.add_argument('--require-idle', action='store_true', help='no sheet: exit 0 when the writer lock is free and no campaign process runs, else 2')
    ap.add_argument('--refusal-counts', action='append', default=[], help='a Mission Control server refusal-count file (repeatable)')
    ap.add_argument('--refusal-config', help='odys.refusal-thresholds.v1 (default: the built-in thresholds)')
    a = ap.parse_args(argv)
    store = os.path.realpath(os.path.expanduser(a.store))
    if HERE not in sys.path:
        sys.path.insert(0, HERE)
    if a.require_idle:
        why = idle_problems(store)
        for w in why:
            print('refused: %s' % w, file=sys.stderr)
        if why:
            print('NOT STARTED: a command that takes the Factory writer lock is never started beside a campaign', file=sys.stderr)
        return 2 if why else 0
    if not os.path.isfile(os.path.join(FACTORY_OPS, 'v2', 'catalog.py')):
        print('odys status: ODYS_FACTORY_OPS=%s holds no Factory control plane (no v2/catalog.py). Unset it to read the records '
              'with the control plane of this checkout.' % FACTORY_OPS, file=sys.stderr)
        return 2
    ts = tools() if a.tools else None
    ref = refusal_section(a.refusal_counts, a.refusal_config) if a.refusal_counts else None
    if not os.path.isdir(store):
        pins = __import__('live_campaign').read_pins()
        if a.json:
            doc = {'schema': 'odys.operator.status.v1', 'store': None, 'pins': dict(zip(('REV', 'IMG', 'BRAIN5S'), pins)),
                   'launch_path': 'CLOSED', 'tools': ts}
            if ref is not None:
                doc['security_refusals'] = ref
            print(json.dumps(doc, indent=1, sort_keys=True))
        else:
            print('\n'.join(['ODYS status: no Factory store at %s. Nothing is authorized here and nothing can be launched from this checkout.' % store,
                             'Pins of this checkout: REV %s  IMG %s  BRAIN5S %s' % tuple(str(x)[:19] for x in pins)] + (render_tools(ts) if ts else []) +
                            (render_refusals(ref) if ref is not None else [])))
        return 0
    s = collect(store, a.margin_s)
    if ts is not None:
        s['tools'] = ts
    if ref is not None:
        s['security_refusals'] = ref
    print(json.dumps(s, indent=1, sort_keys=True) if a.json else '\n'.join([render(s)] + (render_tools(ts) if ts else []) +
                                                                          (render_refusals(ref) if ref is not None else [])))
    return 0


if __name__ == '__main__':
    sys.path.insert(0, HERE)
    sys.exit(main())
