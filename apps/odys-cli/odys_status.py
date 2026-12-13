"""ODYS status: one read-only sheet of the build, the safety policy, the clusters, the latches and the locks (stdlib).

It reads; it never writes, launches or changes anything, and it never takes a lock: lock states are read from /proc/locks.

  build          the build manifest of `odys setup` (build_manifest.verify: the manifest and the installed executables), its
                 source revision against this checkout's HEAD, and the runtime image it built
  safety policy  the committed, editable policy file in force (safety_policy.load: $ODYS_SAFETY_POLICY or
                 factory/policy/safety-policy.json), its id and sha256, or why it does not load
  clusters       every cluster `odys up` recorded (local_env.registered_slots): its live state, home, session, Prometheus
                 port, writer lock and STOP latch. Live state: "up" when its ledger says it exists (local_env.cluster_exists)
                 and the container runtime runs its kind node containers; "down" when the ledger says torn down or no node
                 container runs. A runtime that does not answer leaves the ledger's word. A down cluster's session record is
                 kept and shown as its last session, never as a session in force (the cluster itself is never contacted)
  latches        the store's STOP latch and writer lock, the heavy lock, the host hold files, heavy processes
  host           one sample of host_capacity.probe judged by host_capacity.host_gate under the policy in force
`ready` and `would_refuse` say what `odys run` would refuse on before it reaches a cluster; the Factory checks all of it
again before every episode, and more.

  python3 -I -B apps/odys-cli/odys_status.py [--json] [--tools] [--store DIR]
      [--refusal-counts FILE ...] [--refusal-config FILE]
  python3 -I -B apps/odys-cli/odys_status.py --require-idle [--store DIR]
--refusal-counts adds the security refusal counts the Mission Control servers keep (odys.refusal-counts.v1: fixed reason
code and minute only) and the warnings factory/refusal_watch.py raises on them at the configured thresholds. The sheet
only reads them: it never escalates (`odys security check --escalate` does, through the notification-only escalate action).
Exit 0 when the sheet could be written: it is a report, not a gate. --require-idle prints nothing and exits 0 when the
Factory writer lock is free and no campaign, launch or post-seal process runs; otherwise it says why and exits 2.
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
FACTORY_OPS = REPO
HEAVY = ('go test', 'go build', 'go vet', 'npm ', 'vitest', 'playwright')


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
        out = subprocess.run(['ps', '-e', '-ww', '-o', 'pid=,args='], capture_output=True, text=True, timeout=10).stdout.splitlines()
    except (OSError, subprocess.SubprocessError):
        return None
    mine = str(os.getpid())
    rows = [line.strip().partition(' ') for line in out]
    return [args.strip()[:100] for pid, _, args in rows if pid != mine and any(h in args for h in HEAVY)]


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


def host_gate_now(policy, probe=None):
    """ONE sample of the Factory's own host probe, judged by the Factory's own host gate under the policy in force. The gate
    itself is called (with a clock that ends its wait after the first sample), so its floors and reasons are never repeated here."""
    out = {'sample': None, 'meets_host_gate_now': None, 'reasons': [],
           'note': 'one sample; before an episode the Factory waits for several settled samples'}
    try:
        from factory import host_capacity as hc
        h = (probe or hc.probe)()
        out['sample'] = {k: round(h[k], 2) if isinstance(h.get(k), float) else h.get(k)
                         for k in ('mem_available_gib', 'mem_total_gib', 'balloon_present', 'balloon_now_gib', 'disk_free_gib', 'cpus')}
        if policy is None:
            out['reasons'] = ['the safety policy does not load: the host gate has no floors to apply']
            return out
        ticks = iter((0.0,))
        g = hc.host_gate(policy, probe_fn=lambda: h, sleep=lambda s: None, clock=lambda: next(ticks, 1e12))
        out.update(meets_host_gate_now=bool(g['samples'][0]['clean']), reasons=list(g['samples'][0]['reasons']))
    except Exception as e:     # noqa: BLE001 - a status sheet reports what it could not evaluate
        out['reasons'] = ['could not be evaluated: %s: %s' % (type(e).__name__, str(e)[:200])]
    return out


def _head():
    try:
        p = subprocess.run(['git', '-C', REPO, 'rev-parse', 'HEAD'], capture_output=True, text=True, timeout=20,
                           env=dict(os.environ, GIT_OPTIONAL_LOCKS='0'))
        return p.stdout.strip() if p.returncode == 0 else None
    except (OSError, subprocess.SubprocessError):
        return None


def build_block(build_home=None, head=None):
    """The build of `odys setup`: build_manifest.verify, and its source revision against this checkout's HEAD."""
    from factory import build_manifest as bm
    p = bm.paths(build_home)
    v = bm.verify(p['manifest'], p['bin'])
    try:
        man = bm.load(p['manifest'])
    except bm.BuildRefused:
        man = {}
    src = man.get('source') or {}
    head = _head() if head is None else head
    return {'manifest': p['manifest'], 'verdict': v['verdict'], 'build_id': v.get('build_id'), 'revision': src.get('revision'),
            'modified': src.get('modified'), 'head': head, 'is_head': bool(head) and src.get('revision') == head,
            'runtime_image': (man.get('runtime_image') or {}).get('image_id'),
            'problems': [c['detail'] for c in v['checks'] if c['status'] != 'VERIFIED']}


def policy_block():
    """(policy or None, block): the committed safety policy in force (safety_policy.load)."""
    from factory import safety_policy as sp
    path = sp.path()
    try:
        pol = sp.load(path)
    except sp.PolicyRefused as e:
        return None, {'path': path, 'policy_id': None, 'sha256': None, 'problems': [str(e)]}
    return pol, {'path': path, 'policy_id': pol.get('policy_id'), 'sha256': sp.policy_sha256(pol), 'problems': []}


def running_node_containers(name):
    """The number of running kind node containers of cluster `name` (label io.x-k8s.kind.cluster), or None when the
    container runtime does not answer (no docker, no permission): read-only `docker ps`."""
    try:
        p = subprocess.run(['docker', 'ps', '-q', '--filter', 'label=io.x-k8s.kind.cluster=%s' % name],
                           capture_output=True, text=True, timeout=20)
    except (OSError, subprocess.SubprocessError):
        return None
    return len(p.stdout.split()) if p.returncode == 0 else None


def live_state(le, slot):
    """('up' | 'down', why): the ledger (local_env.cluster_exists) and, where the runtime answers, its node containers."""
    try:
        exists = le.cluster_exists(slot)
    except Exception:    # noqa: BLE001 - an unreadable ledger is never assumed gone (cluster_exists' own rule)
        exists = True
    if not exists:
        return 'down', 'torn down or never created (its ledger)'
    n = running_node_containers(slot['name'])
    if n == 0:
        return 'down', 'no node container runs'
    return 'up', ('%d node containers run' % n) if n else 'the ledger says it exists (the container runtime did not answer)'


def clusters_block(local_home=None, now=None, store=None):
    """Every cluster `odys up` recorded, from its records only (no cluster is contacted), with the store it runs on
    (local_env.cluster_store: the base store for cluster 0, <store>/clusters/<name> for the others) and that store's STOP
    latch and writer lock."""
    from factory import local_env as le
    now = time.time() if now is None else now
    base = local_home or le.default_home()
    rows = []
    for sl in le.registered_slots(base):
        hp = le.home_paths(sl['home'])
        rec, _ = le.latest_session(sl['home'], sl['name'])
        why = le.session_problems(rec, sl['name'], now) if rec else ['no session (`odys up`)']
        state, state_why = live_state(le, sl)
        if state == 'down' and not why:
            why = ['the cluster is down (%s)' % state_why]
        rows.append({'name': sl['name'], 'home': sl['home'], 'prom_port': sl['prom_port'], 'session_valid': not why,
                     'state': state, 'state_why': state_why,
                     'session_problems': why, 'expires_at': (rec or {}).get('expires_at'), 'topology': (rec or {}).get('topology'),
                     'writer_lock': lock_state(hp['lock']), 'stop_latch': os.path.lexists(hp['stop'])})
        if store is not None:
            cs = le.cluster_store(store, sl['name'])
            rows[-1].update(store=cs, store_stop_latch=os.path.lexists(os.path.join(cs, 'STOP')),
                            store_writer_lock=lock_state(os.path.join(cs, 'WRITER.lock')))
    return rows


def collect(store, now=None, heavy=heavy_processes, probe=None, build_home=None, local_home=None, head=None):
    now = time.time() if now is None else now
    if FACTORY_OPS not in sys.path:
        sys.path.insert(0, FACTORY_OPS)
    out = {'schema': 'odys.operator.status.v2', 'at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(now)), 'store': store,
           'limits': 'read-only: the Factory checks all of this again before every episode, and more (owned cluster, '
                     'capacity, preflight, guard)'}
    out['build'] = build_block(build_home, head)
    pol, out['policy'] = policy_block()
    try:
        out['clusters'] = clusters_block(local_home, now, store)
    except Exception as e:     # noqa: BLE001 - a status sheet reports what it could not read
        out['clusters'] = []
        out['clusters_problem'] = '%s: %s' % (type(e).__name__, e)
    stop = os.path.join(store, 'STOP')
    out['stop_latch'] = os.path.lexists(stop)               # as the Factory's preflight reads it: a dangling link is a latch
    out['writer_lock'] = lock_state(os.path.join(store, 'WRITER.lock'))
    out['heavy_processes'] = heavy()
    out['heavy_lock'] = lock_state(os.path.expanduser(os.environ.get('ODYS_HEAVY_LOCK', '~/odys-work/.heavy.lock')))
    holds = os.environ.get('HOLD_FILES') or (os.path.expanduser('~/odys-work/completion/LIVE-HOLD') + ':' + stop)   # empty = unset
    out['hold_files'] = [f for f in holds.split(':') if f and os.path.lexists(f)]
    out['host'] = host_gate_now(pol, probe)
    why = []
    if out['build']['verdict'] != 'VERIFIED':
        why.append('the build is not verified (`odys setup`): %s' % '; '.join(out['build']['problems']))
    why += ['safety policy: %s' % w for w in out['policy']['problems']]
    if not any(c['session_valid'] for c in out['clusters']):
        why.append('no cluster with a session in force (`odys up`)')
    elif not any(c['session_valid'] and not c.get('store_stop_latch') for c in out['clusters']):
        why += ['the STOP latch of cluster %s (%s) exists' % (c['name'], os.path.join(c['store'], 'STOP'))
                for c in out['clusters'] if c.get('store_stop_latch')]
    if out['stop_latch']:
        why.append('the STOP latch %s exists' % stop)
    if out['hold_files']:
        why.append('a host hold file exists: %s' % ', '.join(out['hold_files']))
    if out['writer_lock'] in ('HELD', 'UNKNOWN'):
        why.append('the store writer lock is %s' % out['writer_lock'])
    if out['host']['meets_host_gate_now'] is False:
        why.append('the host gate is not met now')
    out['would_refuse'] = why
    out['ready'] = not why
    return out


def render(s):
    b, p = s['build'], s['policy']
    lines = ['ODYS status at %s   (read-only)' % s['at'], 'store          %s' % s['store'],
             'build          %s  %s  revision %s%s%s  runtime image %s' % (
                 b['verdict'], b['build_id'] or '-', str(b['revision'])[:12], ' (modified)' if b['modified'] else '',
                 '' if b['is_head'] else ' (HEAD is %s)' % str(b['head'])[:12], str(b['runtime_image'])[:19])]
    lines += ['    %s' % w for w in b['problems']]
    lines.append('safety policy  %s  sha256 %s  (%s)' % (p['policy_id'] or 'NOT LOADED', str(p['sha256'])[:12], p['path']))
    lines += ['    %s' % w for w in p['problems']]
    for c in s['clusters']:
        if c.get('state') == 'down':
            lines.append('cluster        %-14s down (%s)  writer lock %s  STOP %s' % (
                c['name'], c['state_why'], c['writer_lock'], 'SET' if c['stop_latch'] else 'absent'))
            if c.get('expires_at'):
                lines.append('    last session: until %s, prometheus :%d' % (c['expires_at'], c['prom_port']))
            continue
        lines.append('cluster        %-14s up  prometheus :%d  session %s  writer lock %s  STOP %s' % (
            c['name'], c['prom_port'], 'until %s' % c['expires_at'] if c['session_valid'] else
            'NONE (%s)' % '; '.join(c['session_problems'])[:80], c['writer_lock'], 'SET' if c['stop_latch'] else 'absent'))
        if 'store' in c:
            lines.append('    store %s  writer lock %s  store STOP %s' % (c['store'], c['store_writer_lock'],
                                                                        'SET' if c['store_stop_latch'] else 'absent'))
    if not s['clusters']:
        lines.append('cluster        none recorded (%s)' % s.get('clusters_problem', '`odys up`'))
    lines += ['STOP latch     %s' % ('SET' if s['stop_latch'] else 'absent'),
              'locks          writer %s   heavy %s   hold files %s' % (s['writer_lock'], s['heavy_lock'], ', '.join(s['hold_files']) or 'none')]
    if s['heavy_processes']:
        lines.append('heavy work     %s' % '; '.join(s['heavy_processes'][:3]))
    hs = s['host']
    if hs['sample']:
        x = hs['sample']
        lines.append('host           MemAvailable %s of %s GiB, balloon %s GiB, disk free %s GiB, %s CPUs' % (
            x['mem_available_gib'], x['mem_total_gib'], x['balloon_now_gib'], x['disk_free_gib'], x['cpus']))
    lines.append('    host gate  %s (%s)' % ('met now' if hs['meets_host_gate_now'] else 'NOT MET now' if hs['meets_host_gate_now'] is False
                                             else 'not evaluated', hs['note']))
    lines += ['        %s' % w for w in hs['reasons']]
    lines.append('ready          %s' % ('yes: `odys run <scenario>` or `odys run --all`' if s['ready'] else 'NO'))
    lines += ['    %s' % w for w in s['would_refuse']]
    lines.append(s['limits'])
    return '\n'.join(lines)


def refusal_section(paths, config_path=None):
    """The refusal counts of the given files judged by refusal_watch at the configured thresholds. Read-only."""
    if FACTORY_OPS not in sys.path:
        sys.path.insert(0, FACTORY_OPS)
    from factory import refusal_watch as rw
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
    ts = tools() if a.tools else None
    ref = refusal_section(a.refusal_counts, a.refusal_config) if a.refusal_counts else None
    s = collect(store)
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
