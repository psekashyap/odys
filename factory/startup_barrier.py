"""Guard-first startup barrier (P3C2; odys.factory.v2.startup-barrier.v1). Standalone, stdlib only: it runs as
`python -I -B startup_barrier.py BARRIER.json BARRIER_SHA256` and imports nothing from this repository.

How it is used: launch_prep.prepare(guarded=True) puts this barrier in RUNNER.json experiment_argv. The unchanged runner.py:
  1. starts it in its own session;
  2. registers its pid as PIDS.json["gate"] and records EXPERIMENT_STARTED (pgid = this pid);
  3. starts the unchanged guard_v4, which records GUARD_STARTED and then ticks while the barrier waits.
The guard's STARTING phase needs no world or telemetry: a pre-experiment tick checks the runner, the host floors, wall
clock, namespace scope ([] is allowed), image identity (vacuous) and startup_timeout.

States, appended with fsync to <state_dir>/BARRIER-EVIDENCE.jsonl, which must not exist when the barrier starts:
  WAITING         the barrier started; it creates no process and touches no cluster.
  READY           every check below held in one evaluation.
  REFUSED         timeout, STOP, malformed or stale evidence, or an identity failure. Exit 3; the experiment never runs.
  EXEC_ATTEMPTED  written just before os.execve(experiment_argv). The experiment then replaces this process: same pid,
                  same process group and session, so the guard keeps watching the registered gate pid.
  EXEC_FAILED     execve raised. Exit 4.
None of these says the experiment ran, injected, completed or cleaned up.

READY requires all of:
- Configuration:
  - BARRIER.json hashes to argv[2];
  - RUNNER.json, read at the bound path, has the bound namespace, step, state_dir, guard, thresholds, interval_s and
    consecutive, and its experiment_argv is exactly this barrier invocation;
  - the staged guard and runner files hash to their pins.
- Process identity, Linux /proc (the guard's own alive() already depends on it):
  - PIDS.json gate == os.getpid(), and PIDS.json runner == os.getppid();
  - the runner's cmdline is [<python>, -I, -B, <bound runner>, <bound RUNNER.json>, sha256(RUNNER.json)];
  - the guard pid is the same in PIDS.json, the runner ledger and the guard ledger; it is alive; and its cmdline is
    [<python>, -I, <bound guard>, <bound RUNNER.json>].
- Ledgers (this attempt only):
  - both RUNNER-LEDGER.jsonl and GUARD-LEDGER.jsonl have a valid schema, step, seq and sha256 chain;
  - the runner ledger records EXPERIMENT_STARTED with pgid == this pid, then GUARD_STARTED;
  - the guard ledger starts with GUARD_STARTED, written no earlier than the runner's EXPERIMENT_STARTED, with
    config_sha256 == sha256(RUNNER.json), the bound thresholds, interval_s and consecutive.
- Freshness:
  - the latest guard TICK is phase STARTING with no breaching and no streak, and is no older than heartbeat_stale_s;
  - GUARD-HEARTBEAT is no older than heartbeat_stale_s;
  - there is no ABORT.json and no GUARD-RESULT.json, and the guard ledger has no GUARD_ERROR, ABORT,
    EXPERIMENT_STOPPED or GUARD_FINISHED record;
  - no STOP path exists.

Bounds: the barrier waits at most timeout_s = min(heartbeat_stale_s, startup_timeout_s) from RUNNER.json. If the
runner sees no heartbeat within heartbeat_stale_s, it stops the gate anyway. It polls every 0.5 s, the guard's own
registration poll.

Limits (P3C3):
- The interpreter is not pinned.
- Hashing a file proves nothing about the bytes a running process loaded.
- execve(experiment_argv[0]) goes by path, so a same-UID or root actor can replace it between the check and the exec.
- Ledgers and heartbeat are same-UID files: consistency checks, not attestation.
"""
import hashlib
import json
import os
import sys
import time

SCHEMA = 'odys.factory.v2.startup-barrier.v1'
CONFIG_SCHEMA = 'odys.factory.v2.startup-barrier-config.v1'
GUARD_LEDGER_SCHEMA = 'day8-live02.guard-ledger.v1'
RUNNER_LEDGER_SCHEMA = 'day8-live02.runner-ledger.v1'
POLL_S = 0.5
TERMINAL_GUARD_STAGES = ('GUARD_ERROR', 'ABORT', 'EXPERIMENT_STOPPED', 'GUARD_FINISHED', 'EXPERIMENT_EXITED')
CONFIG_KEYS = ('schema', 'namespace', 'step', 'state_dir', 'runner_config_path', 'runner_path', 'runner_sha256', 'guard_path',
               'guard_sha256', 'barrier_path', 'thresholds', 'interval_s', 'consecutive', 'heartbeat_stale_s', 'timeout_s',
               'stop_paths', 'experiment_argv')


class HostIO:
    """The only places the barrier reads the outside world (tests substitute a fake)."""

    def read(self, path):
        try:
            with open(path, 'rb') as f:
                return f.read()
        except OSError:
            return None

    def exists(self, path):
        return os.path.lexists(path)

    def cmdline(self, pid):
        raw = self.read('/proc/%d/cmdline' % pid) if isinstance(pid, int) and pid > 0 else None
        return None if raw is None else [a.decode(errors='replace') for a in raw.split(b'\0')[:-1]]

    def alive(self, pid):
        raw = self.read('/proc/%d/stat' % pid) if isinstance(pid, int) and pid > 0 else None
        return raw is not None and raw.decode(errors='replace').split(')')[-1].split()[0] != 'Z'

    def now(self):
        return time.time()

    def pid(self):
        return os.getpid()

    def ppid(self):
        return os.getppid()


def _sha(b):
    return hashlib.sha256(b).hexdigest()


def _ts(s):
    import datetime
    try:
        t = datetime.datetime.fromisoformat(str(s))
    except ValueError:
        return None
    return t.timestamp() if t.tzinfo else None


def parse_ledger(raw, schema, step):
    """(records, problems, head sha256). Only complete lines count; a trailing partial line is a write in progress."""
    if raw is None:
        return [], ['missing'], None
    lines = raw.split(b'\n')[:-1]
    recs, prev, why = [], '', []
    for i, line in enumerate(lines, 1):
        full = line + b'\n'
        try:
            r = json.loads(line)
        except ValueError:
            return recs, ['line %d is not JSON' % i], prev
        if not isinstance(r, dict) or r.get('schema') != schema or r.get('step') != step or r.get('seq') != i \
                or r.get('previous_sha256') != prev:
            return recs, ['line %d breaks schema/step/seq/chain' % i], prev
        recs.append(r)
        prev = _sha(full)
    return recs, why, prev


def check(cfg, io, started_at):
    """One evaluation. Returns (ready, reasons, evidence)."""
    why, ev = [], {}
    st = cfg['state_dir']
    for p in cfg['stop_paths']:
        if io.exists(p):
            return False, ['STOP present: %s' % p], {'terminal': True}
    rc_raw = io.read(cfg['runner_config_path'])
    if rc_raw is None:
        return False, ['RUNNER.json unreadable'], {'terminal': True}
    rc_sha = _sha(rc_raw)
    ev['runner_config_sha256'] = rc_sha
    try:
        rc = json.loads(rc_raw)
    except ValueError:
        return False, ['RUNNER.json is not JSON'], {'terminal': True}
    me, parent = io.pid(), io.ppid()
    bound = {'namespace': cfg['namespace'], 'step': cfg['step'], 'state_dir': st, 'guard': cfg['guard_path'],
             'thresholds': cfg['thresholds'], 'interval_s': cfg['interval_s'], 'consecutive': cfg['consecutive']}
    for k, v in bound.items():
        if rc.get(k) != v:
            return False, ['RUNNER.json %s is not the bound value' % k], {'terminal': True}
    invocation = ['-I', '-B', cfg['barrier_path'], cfg['_config_path'], cfg['_config_sha256']]
    if (rc.get('experiment_argv') or [None])[1:] != invocation or rc.get('heartbeat_stale_s') != cfg['heartbeat_stale_s']:
        return False, ['RUNNER.json experiment_argv / heartbeat_stale_s is not this barrier invocation'], {'terminal': True}
    mine = io.cmdline(me)
    if mine is None or mine[1:] != invocation:
        return False, ['this process is not the bound barrier invocation'], {'terminal': True}
    for path, pin, what in ((cfg['guard_path'], cfg['guard_sha256'], 'guard'), (cfg['runner_path'], cfg['runner_sha256'], 'runner')):
        b = io.read(path)
        if b is None or _sha(b) != pin:
            return False, ['staged %s does not hash to its pin' % what], {'terminal': True}
    try:
        pids = json.loads(io.read(os.path.join(st, 'PIDS.json')) or b'{}')
    except ValueError:
        pids = {}
    if pids.get('gate') != me:
        why.append('PIDS.json gate %r is not this barrier pid %d' % (pids.get('gate'), me))
    if pids.get('runner') != parent:
        why.append('PIDS.json runner %r is not this barrier parent %d' % (pids.get('runner'), parent))
    rcmd = io.cmdline(parent)
    if rcmd is None or rcmd[1:] != ['-I', '-B', cfg['runner_path'], cfg['runner_config_path'], rc_sha]:
        why.append('parent process is not the bound runner on this RUNNER.json')
    rled, rw, _ = parse_ledger(io.read(os.path.join(st, 'RUNNER-LEDGER.jsonl')), RUNNER_LEDGER_SCHEMA, cfg['step'])
    gled, gw, ghead = parse_ledger(io.read(os.path.join(st, 'GUARD-LEDGER.jsonl')), GUARD_LEDGER_SCHEMA, cfg['step'])
    if rw:
        why.append('runner ledger: %s' % '; '.join(rw))
    if gw:
        why.append('guard ledger: %s' % '; '.join(gw))
        if gw != ['missing']:
            return False, why, {'terminal': True}
    exp = [r for r in rled if r['stage'] == 'EXPERIMENT_STARTED']
    rgs = [r for r in rled if r['stage'] == 'GUARD_STARTED']
    if len(exp) != 1 or (exp[0].get('data') or {}).get('pgid') != me:
        why.append('runner ledger has no EXPERIMENT_STARTED for this pid (stale or foreign attempt)')
    if len(rgs) != 1:
        why.append('runner ledger has no single GUARD_STARTED')
    guard_pid = (rgs[0].get('data') or {}).get('pid') if len(rgs) == 1 else None
    if not gled:
        why.append('guard ledger has no records yet')
    else:
        g0 = gled[0]
        d = g0.get('data') or {}
        if g0['stage'] != 'GUARD_STARTED':
            return False, ['guard ledger does not start with GUARD_STARTED'], {'terminal': True}
        if d.get('pid') != guard_pid or pids.get('guard') != guard_pid:
            return False, ['guard pid differs between PIDS.json, runner ledger and guard ledger'], {'terminal': True}
        if d.get('config_sha256') != rc_sha:
            return False, ['GUARD_STARTED config_sha256 is not sha256(RUNNER.json)'], {'terminal': True}
        if d.get('thresholds') != cfg['thresholds'] or d.get('interval_s') != cfg['interval_s'] or d.get('consecutive') != cfg['consecutive']:
            return False, ['GUARD_STARTED thresholds / interval / consecutive are not the bound values'], {'terminal': True}
        g_at, e_at = _ts(g0.get('at')), (_ts(exp[0].get('at')) if len(exp) == 1 else None)
        if g_at is None or e_at is None or g_at < e_at:
            return False, ['GUARD_STARTED predates this attempt\'s EXPERIMENT_STARTED (stale evidence)'], {'terminal': True}
        bad = [r['stage'] for r in gled if r['stage'] in TERMINAL_GUARD_STAGES]
        if bad:
            return False, ['guard ledger records %s' % bad], {'terminal': True}
        ticks = [r for r in gled if r['stage'] == 'TICK']
        if not ticks:
            why.append('no guard TICK yet')
        else:
            t = ticks[-1]
            td = t.get('data') or {}
            if td.get('breaching') or td.get('streak'):
                return False, ['latest guard TICK has a breach or streak: %s' % json.dumps(td.get('breaching'))[:200]], {'terminal': True}
            if td.get('phase') != 'STARTING':
                return False, ['latest guard TICK phase %r (a world must not exist before the experiment)' % td.get('phase')], {'terminal': True}
            age = io.now() - (_ts(t.get('at')) or 0)
            if age > cfg['heartbeat_stale_s'] or age < 0:
                why.append('latest TICK is %.1f s old' % age)
            ev['tick_seq'] = t['seq']
        ev['guard_pid'] = guard_pid
        ev['guard_ledger_head_sha256'] = ghead
    if guard_pid is not None:
        if not io.alive(guard_pid):
            return False, ['guard process %s is not alive' % guard_pid], {'terminal': True}
        gcmd = io.cmdline(guard_pid)
        if gcmd is None or gcmd[1:] != ['-I', cfg['guard_path'], cfg['runner_config_path']]:
            return False, ['guard process %s is not the bound guard on this RUNNER.json' % guard_pid], {'terminal': True}
    hb = io.read(os.path.join(st, 'GUARD-HEARTBEAT'))
    hb_t = _ts(hb.decode(errors='replace').strip()) if hb is not None else None
    if hb_t is None or io.now() - hb_t > cfg['heartbeat_stale_s']:
        why.append('guard heartbeat missing or stale')
    for f in ('ABORT.json', 'GUARD-RESULT.json'):
        if io.exists(os.path.join(st, f)):
            return False, ['%s present' % f], {'terminal': True}
    return not why, why, ev


def load_config(path, sha, io):
    raw = io.read(path)
    if raw is None or _sha(raw) != sha:
        raise ValueError('BARRIER.json is missing or does not hash to argv sha256')
    cfg = json.loads(raw)
    if not isinstance(cfg, dict) or cfg.get('schema') != CONFIG_SCHEMA or sorted(cfg) != sorted(CONFIG_KEYS):
        raise ValueError('BARRIER.json is not a %s record with exactly the expected keys' % CONFIG_SCHEMA)
    argv = cfg['experiment_argv']
    if not (isinstance(argv, list) and argv and all(isinstance(a, str) for a in argv) and os.path.isabs(argv[0])):
        raise ValueError('experiment_argv must be a non-empty list with an absolute executable path')
    for k in ('heartbeat_stale_s', 'timeout_s'):
        if not isinstance(cfg[k], (int, float)) or isinstance(cfg[k], bool) or cfg[k] <= 0:
            raise ValueError('%s must be > 0' % k)
    cfg['_config_path'], cfg['_config_sha256'] = path, sha
    return cfg


class Evidence:
    def __init__(self, path):
        self.path = path
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_APPEND, 0o600)   # a fresh attempt only
        os.close(fd)

    def __call__(self, state, **data):
        rec = {'schema': SCHEMA, 'state': state, 'at': time.time(), 'pid': os.getpid(), 'data': data}
        with open(self.path, 'a') as f:
            f.write(json.dumps(rec, sort_keys=True) + '\n')
            f.flush()
            os.fsync(f.fileno())
        return rec


def run(argv, io=None, execve=os.execve, sleep=time.sleep, evidence=None):
    io = io or HostIO()
    if len(argv) != 3:
        print('usage: startup_barrier.py BARRIER.json BARRIER_SHA256', file=sys.stderr)
        return 2
    try:
        cfg = load_config(argv[1], argv[2], io)
    except (ValueError, TypeError) as e:
        print('startup barrier refused: %s' % e, file=sys.stderr)
        return 3
    try:
        rec = evidence or Evidence(os.path.join(cfg['state_dir'], 'BARRIER-EVIDENCE.jsonl'))
    except OSError as e:
        print('startup barrier refused: evidence file: %s (a barrier runs once per attempt)' % e, file=sys.stderr)
        return 3
    started = io.now()
    rec('WAITING', namespace=cfg['namespace'], step=cfg['step'], timeout_s=cfg['timeout_s'],
        experiment_argv=cfg['experiment_argv'], config_sha256=cfg['_config_sha256'])
    deadline, last = started + cfg['timeout_s'], ['not evaluated']
    while True:
        try:
            ready, last, ev = check(cfg, io, started)
        except Exception as e:   # noqa: BLE001 - malformed evidence never readies
            ready, last, ev = False, ['check raised %s: %s' % (type(e).__name__, e)], {'terminal': True}
        if ready:
            break
        if ev.get('terminal') or io.now() >= deadline:
            rec('REFUSED', reasons=last, timed_out=io.now() >= deadline and not ev.get('terminal'))
            return 3
        sleep(POLL_S)
    rec('READY', evidence=ev)
    rec('EXEC_ATTEMPTED', argv=cfg['experiment_argv'], pid=io.pid())
    try:
        execve(cfg['experiment_argv'][0], cfg['experiment_argv'], dict(os.environ))
    except OSError as e:
        rec('EXEC_FAILED', error=str(e))
        return 4
    return 0   # only reached when execve is a test double


if __name__ == '__main__':
    sys.exit(run(sys.argv))
