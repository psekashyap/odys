"""DAY8 independent abort guard v5-def010 (versioned from guard_v4_def010.py sha256 bdaf7c99...: the pod list is
taken before the Deployment/ReplicaSet lists that resolve the allowed ownership chain, closing the IC-1 list-order race;
image-identity offenders are recorded with pod/owner identity). v4 header follows.
DAY8 independent abort guard v4-def010 (versioned from guard_v3_def010.py sha256 4e9efe23...: the bad-deploy
allowance is bound to the real pod->ReplicaSet->Deployment ownership chain by UID and to the arena-node container only;
labels are never trusted). v3 header follows.
DAY8 independent abort guard v3-def010 (DIAGNOSTIC/UNQUALIFIED; not H27): guard v2 plus ONE optional, exact
image-identity allowance for an F-BAD-DEPLOY stage (DEF-010): with "bad_deploy_allow" in the config, pods labelled
app.kubernetes.io/name=<deployment> may run exactly that one pinned bad reference (imageID ending @<its digest>) instead
of the candidate image; everything else is v2. A malformed allowance refuses to start the guard (exit 2).

DAY8-LIVE-02 independent abort guard v2 (DIAGNOSTIC/UNQUALIFIED; not H27).

v2 lifecycle (L1 attempt 3): STARTING -> RUNNING -> TEARDOWN -> GONE.
  STARTING  absence of telemetry is startup, bounded by startup_timeout_s. RUNNING is entered only when
            every monitored rate series answers (front door, internal), targets are up and the trace sink
            reports - not merely when a counter exists (v1 entered one tick early).
  RUNNING   unchanged and fail-closed: any missing/failed required signal is a breach.
  TEARDOWN  entered ONLY when the Kubernetes API shows the planned namespace with a deletionTimestamp
            (deletion verified by the cluster, never by a claim). Workload telemetry is no longer required
            (the world is being removed); scope, image, host, wall-clock and runner checks stay enforced,
            and a teardown longer than teardown_timeout_s is a breach (stalled teardown).
  GONE      the namespace is absent; only the experiment's exit is awaited.

One guard process watches one live step (L1 qualification or L2 episode). It runs in its own
session, so a blocked, stopped or dead runner cannot stop it, and it is the only component that
decides an abort. Every `interval_s` (15 s live) it evaluates every check; a check that breaches
on `consecutive` (2 live) successive ticks aborts. A check that cannot be evaluated (query error,
empty answer where data is required, unreachable sink) is a breach of that check: monitoring
failure fails closed.

Abort = exactly one SIGTERM to the experiment process group (arena-gate unwinds every stage through
its own cleanup on a detached context, and the fault actuator's native TTL bounds the fault even
if the process dies), then wait `abort_wait_s`. If the experiment is still running it is killed.
In every case the guard then verifies the planned namespace is gone and, only if it is not,
deletes exactly that namespace when it carries the arena ownership labels. Nothing else is ever
deleted. Evidence (hash-chained ledger, ABORT.json, GUARD-RESULT.json) is written before and
after each action.

Usage: guard.py CONFIG.json
The config names: namespace, kube context, kubectl, prometheus URL, front-door service, image
reference, thresholds, pid/heartbeat/ledger paths. See config/*.json."""
import datetime, fcntl, hashlib, json, os, re, signal, subprocess, sys, time, urllib.parse, urllib.request

CFG = json.load(open(sys.argv[1]))
# v3 (DEF-010): the one optional image allowance, validated before anything else runs.
ALLOW = CFG.get('bad_deploy_allow')
if ALLOW is not None:
    _m = re.match(r'^([a-z0-9][a-z0-9._:/-]*)@(sha256:[0-9a-f]{64})$', ALLOW.get('image_reference', '') if isinstance(ALLOW, dict) else '')
    if not (isinstance(ALLOW, dict) and set(ALLOW) == {'deployment', 'container', 'image_reference', 'image_digest'} and _m
            and ALLOW.get('container') == 'arena-node' and ALLOW['container'] in CFG['runtime_containers']
            and _m.group(1) == CFG['image_reference'].split('@')[0] and _m.group(2) == ALLOW['image_digest'] != CFG['image_digest']
            and re.match(r'^[a-z][a-z0-9-]{0,62}$', ALLOW['deployment'])):
        print('guard v5: malformed bad_deploy_allow %r: refusing to start' % (ALLOW,), file=sys.stderr)
        sys.exit(2)
if sys.argv[2:] == ['--check-config']:
    print('guard v5: config OK (bad_deploy_allow=%s)' % (json.dumps(ALLOW, sort_keys=True) if ALLOW else 'none'))
    sys.exit(0)
T = CFG['thresholds']
STATE = CFG['state_dir']
LEDGER = os.path.join(STATE, 'GUARD-LEDGER.jsonl')
HEART = os.path.join(STATE, 'GUARD-HEARTBEAT')
NS = CFG['namespace']
SYSTEM_NS = set(CFG['system_namespaces'])
KUBECTL = [CFG['kubectl'], '--context', CFG['kube_context']]
previous, seq = '', 0


def now(): return datetime.datetime.now(datetime.timezone.utc)


def beat():
    """Liveness for the runner's monitor-lost check; written on every tick and through every wait."""
    with open(HEART, 'w') as f:
        f.write(now().isoformat())


def record(stage, **data):
    global previous, seq
    seq += 1
    ev = {'schema': 'day8-live02.guard-ledger.v1', 'step': CFG['step'], 'seq': seq, 'previous_sha256': previous, 'at': now().isoformat(), 'stage': stage, 'data': data}
    raw = (json.dumps(ev, separators=(',', ':'), sort_keys=True) + '\n').encode()
    previous = hashlib.sha256(raw).hexdigest()
    with open(LEDGER, 'ab') as f:
        f.write(raw); f.flush(); os.fsync(f.fileno())


def write_json(name, obj):
    p = os.path.join(STATE, name)
    tmp = p + '.tmp'
    with open(tmp, 'w') as f:
        json.dump(obj, f, indent=2); f.write('\n'); f.flush(); os.fsync(f.fileno())
    os.replace(tmp, p)


def _controller(meta):
    """The single controller ownerReference of an object, or None when absent/ambiguous (v4)."""
    refs = [r for r in (meta.get('ownerReferences') or []) if r.get('controller') is True]
    return refs[0] if len(refs) == 1 else None


def allowed_owner_uids():
    """v4: UIDs of the ReplicaSets in NS whose single controller is the allowed Deployment (matched by name AND UID)."""
    if ALLOW is None:
        return set()
    deps = [d for d in kj('get', 'deployments', '-n', NS)['items'] if d['metadata'].get('name') == ALLOW['deployment']]
    if len(deps) != 1 or not deps[0]['metadata'].get('uid'):
        return set()
    duid = deps[0]['metadata']['uid']
    out = set()
    for rs in kj('get', 'replicasets', '-n', NS)['items']:
        c = _controller(rs['metadata'])
        if c and c.get('kind') == 'Deployment' and c.get('name') == ALLOW['deployment'] and c.get('uid') == duid \
                and rs['metadata'].get('namespace', NS) == NS and rs['metadata'].get('uid'):
            out.add(rs['metadata']['uid'])
    return out


def pod_controller_uid(pod):
    """v4: the UID of the pod's single controller when it is a ReplicaSet, else None."""
    c = _controller(pod['metadata'])
    return c.get('uid') if c and c.get('kind') == 'ReplicaSet' else None


def _offender(pod, container, via, value, allowed, state):
    """v5 forensic record of one image-identity offender (evidence only; never consulted by a check)."""
    c = _controller(pod['metadata'])
    return {'pod': pod['metadata'].get('name'), 'pod_uid': pod['metadata'].get('uid'),
            'controller': {k: c.get(k) for k in ('kind', 'name', 'uid')} if c else None,
            'container': container, 'via': via, 'value': value, 'state': sorted(state or {}), 'allowed_chain': allowed}


def kj(*args, timeout=20):
    return json.loads(subprocess.run(KUBECTL + list(args) + ['-o', 'json'], capture_output=True, text=True, timeout=timeout, check=True).stdout)


def alive(pid):
    if not pid:
        return False
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    # a zombie is not alive
    try:
        with open(f'/proc/{pid}/stat') as f:
            return f.read().split(')')[-1].split()[0] != 'Z'
    except OSError:
        return False


def read_pids():
    try:
        return json.load(open(os.path.join(STATE, 'PIDS.json')))
    except (OSError, ValueError):
        return {}


def prom(query):
    """One instant query aggregated to a scalar. Raises on any failure; returns None for an empty answer."""
    url = CFG['prometheus_url'] + '/api/v1/query?' + urllib.parse.urlencode({'query': query})
    with urllib.request.urlopen(url, timeout=10) as h:
        if h.status != 200:
            raise RuntimeError(f'prometheus status {h.status}')
        doc = json.loads(h.read(1 << 20))
    if doc.get('status') != 'success':
        raise RuntimeError('prometheus status not success')
    res = doc['data']['result']
    if not res:
        return None
    if len(res) != 1:
        raise RuntimeError('query did not aggregate to one series')
    v = float(res[0]['value'][1])
    if v != v or v in (float('inf'), float('-inf')):
        raise RuntimeError('non-finite sample')
    return v


class SinkForward:
    """Read-only port-forward to the episode trace sink's query port, opened lazily."""
    def __init__(self):
        self.proc, self.url = None, None

    def get(self):
        if self.proc is not None and self.proc.poll() is None and self.url:
            return self.url
        self.close()
        self.proc = subprocess.Popen(KUBECTL + ['-n', NS, 'port-forward', 'svc/arena-trace-sink', ':4318'], stdout=subprocess.PIPE,
                                     stderr=subprocess.DEVNULL, text=True, start_new_session=True)
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline:
            line = self.proc.stdout.readline()
            m = re.search(r'Forwarding from 127\.0\.0\.1:(\d+)', line or '')
            if m:
                self.url = 'http://127.0.0.1:' + m.group(1)
                return self.url
            if self.proc.poll() is not None:
                break
        self.close()
        raise RuntimeError('trace sink port-forward did not start')

    def close(self):
        if self.proc is not None and self.proc.poll() is None:
            os.killpg(self.proc.pid, signal.SIGTERM)
        self.proc, self.url = None, None


SINK = SinkForward()


def sink_report():
    t = now().strftime('%Y-%m-%dT%H:%M:%S.%fZ')
    url = SINK.get() + '/v1/spans?' + urllib.parse.urlencode({'start': t, 'end': t})
    with urllib.request.urlopen(url, timeout=10) as h:
        doc = json.loads(h.read(4 << 20))
    for k in ('received', 'dropped', 'rejected'):
        if not isinstance(doc.get(k), int) or doc[k] < 0:
            raise RuntimeError('trace sink retention report malformed')
    return doc


def statvfs_free_gib():
    st = os.statvfs('/')
    return st.f_bavail * st.f_frsize / 2 ** 30


def mem_avail_gib():
    for line in open('/proc/meminfo'):
        if line.startswith('MemAvailable:'):
            return int(line.split()[1]) / 2 ** 20
    raise RuntimeError('MemAvailable missing')


def telemetry_established():
    """Every signal RUNNING requires answers: the very rate queries RUNNING evaluates (front door and
    internal), targets up and the trace sink. Until then absence is startup, bounded by
    startup_timeout_s; after it, absence is missing telemetry."""
    try:
        up = prom('sum(up{namespace="%s"})' % NS)
        ingress = prom('sum(rate(http_requests_total{namespace="%s",service="%s"}[30s]))' % (NS, CFG['front_door_service']))
        internal = prom('sum(rate(http_requests_total{namespace="%s"}[30s]))' % NS)
        sink_report()
        return bool(up) and ingress is not None and internal is not None
    except Exception:
        return False


TEARDOWN = {'since': None}


def evaluate(phase, started, baseline_targets):
    """Returns (checks, observed, phase). checks: name -> (breach: bool, detail)."""
    c, obs = {}, {}
    ns_sel = 'namespace="%s"' % NS
    # Process supervision: the runner must stay alive; the guard never relies on it otherwise.
    pids = read_pids()
    c['runner_alive'] = (not alive(pids.get('runner')), 'runner pid %s' % pids.get('runner'))
    # Host resources.
    try:
        disk, mem = statvfs_free_gib(), mem_avail_gib()
        obs.update(disk_free_gib=round(disk, 2), mem_available_gib=round(mem, 2))
        c['disk_floor'] = (disk < T['disk_floor_gib'], obs['disk_free_gib'])
        c['memory_floor'] = (mem < T['mem_available_floor_gib'], obs['mem_available_gib'])
    except Exception as e:
        c['disk_floor'] = c['memory_floor'] = (True, 'unavailable: %r' % e)
    elapsed = time.monotonic() - started
    obs['elapsed_s'] = round(elapsed, 1)
    c['wall_clock'] = (elapsed > T['wall_clock_s'], obs['elapsed_s'])
    # Kubernetes scope and image identity.
    try:
        items = kj('get', 'namespaces')['items']
        names = sorted(n['metadata']['name'] for n in items)
        worlds = [n for n in names if n not in SYSTEM_NS]
        obs['worlds'] = worlds
        mine = [n for n in items if n['metadata']['name'] == NS]
        deleting = bool(mine) and bool(mine[0]['metadata'].get('deletionTimestamp'))
        if deleting and phase in ('STARTING', 'RUNNING'):
            TEARDOWN['since'] = time.monotonic()
            record('PHASE', phase='TEARDOWN', previous=phase, deletion_timestamp=mine[0]['metadata']['deletionTimestamp'])
            phase = 'TEARDOWN'
        if deleting:
            obs['teardown_s'] = round(time.monotonic() - TEARDOWN['since'], 1)
        c['namespace_scope'] = (worlds not in ([], [NS]), worlds)
        running, wrong, offenders = 0, [], []
        if NS in worlds:
            # v5: pods FIRST, then the ownership chain from Deployment/ReplicaSet snapshots taken after it (a pod's controller
            # ReplicaSet exists before the pod; one deleted in between leaves the pod not allowed: breach, fail closed).
            pods = kj('get', 'pods', '-n', NS)['items']
            owner_ok = allowed_owner_uids()
            for pod in pods:
                # v4 (DEF-010): only pods whose controller ReplicaSet is controlled by the allowed Deployment (UID-checked)
                # may run the pinned bad image, and only in the allowed container (exact ref + running digest).
                allowed = ALLOW is not None and pod_controller_uid(pod) in owner_ok
                spec_img = {}
                for ct in pod['spec']['containers']:
                    spec_img[ct['name']] = ct['image']
                    if ct['name'] in CFG['runtime_containers'] and ct['image'] != CFG['image_reference'] \
                            and not (allowed and ct['name'] == ALLOW['container'] and ct['image'] == ALLOW['image_reference']):
                        wrong.append(ct['image'])
                        offenders.append(_offender(pod, ct['name'], 'spec', ct['image'], allowed, None))
                for s in pod['status'].get('containerStatuses', []):
                    if s['name'] in CFG['runtime_containers'] and 'running' in (s.get('state') or {}):
                        want = ALLOW['image_digest'] if allowed and s['name'] == ALLOW['container'] and spec_img.get(s['name']) == ALLOW['image_reference'] else CFG['image_digest']
                        if not s.get('imageID', '').endswith('@' + want):
                            wrong.append(s.get('imageID'))
                            offenders.append(_offender(pod, s['name'], 'status', s.get('imageID'), allowed, s.get('state')))
                        else:
                            running += 1
        obs['running_runtime_containers'] = running
        if offenders:
            obs['image_identity_offenders'] = offenders[:3]
        c['image_identity'] = (bool(wrong), wrong[:3])
        if phase == 'STARTING' and running >= CFG['min_running_containers'] and telemetry_established():
            phase = 'RUNNING'
            record('PHASE', phase='RUNNING', running_runtime_containers=running)
        if phase in ('RUNNING', 'TEARDOWN') and NS not in worlds:
            record('PHASE', phase='GONE', previous=phase)
            phase = 'GONE'
    except Exception as e:
        c['namespace_scope'] = c['image_identity'] = (True, 'kubernetes unavailable: %r' % e)
    if phase == 'STARTING':
        c['startup_timeout'] = (elapsed > T['startup_timeout_s'], obs['elapsed_s'])
    if phase == 'TEARDOWN':
        td = time.monotonic() - TEARDOWN['since']
        c['teardown_stalled'] = (td > T['teardown_timeout_s'], round(td, 1))
    # Workload telemetry: required once the world runs; absent or failing is a breach.
    if phase == 'RUNNING':
        queries = {
            'ingress_rps': 'sum(rate(http_requests_total{%s,service="%s"}[30s]))' % (ns_sel, CFG['front_door_service']),
            'internal_http_rps': 'sum(rate(http_requests_total{%s}[30s]))' % ns_sel,
            'attempt_rps': 'sum(rate(downstream_attempts_total{%s}[30s]))' % ns_sel,
            'retry_rps': 'sum(rate(downstream_attempts_total{%s,attempt="retry"}[30s]))' % ns_sel,
            'queue_depth_max': 'max(queue_depth{%s})' % ns_sel,
            'queue_depth_unknown': 'count(queue_depth_known{%s} == 0)' % ns_sel,
            'cumulative_http_requests': 'sum(increase(http_requests_total{%s}[%ds]))' % (ns_sel, max(60, int(elapsed) + 60)),
            'targets_up': 'sum(up{%s})' % ns_sel,
        }
        vals = {}
        for k, query in queries.items():
            try:
                vals[k] = prom(query)
            except Exception as e:
                vals[k] = ('ERROR', repr(e))
        obs['metrics'] = vals

        def num(k, empty_ok=False):
            v = vals[k]
            if isinstance(v, tuple):
                return None, 'unavailable: %s' % v[1]
            if v is None:
                return (0.0, None) if empty_ok else (None, 'no data')
            return v, None
        for name, key, limit, empty_ok in [
                ('ingress_rps', 'ingress_rps', T['ingress_rps_max'], False),
                ('internal_http_rps', 'internal_http_rps', T['internal_http_rps_max'], False),
                ('retry_rps', 'retry_rps', T['downstream_retry_rps_max'], True),
                ('queue_depth', 'queue_depth_max', T['queue_depth_max'], True),
                ('cumulative_http_requests', 'cumulative_http_requests', T['cumulative_http_requests_max'], False)]:
            v, err = num(key, empty_ok)
            c[name] = (True, err) if err else (v > limit, round(v, 3))
        # attempt_rps is evidence only, but an attempt series that vanished is missing telemetry.
        v, err = num('attempt_rps', True)
        c['attempt_telemetry'] = (bool(err), err or round(v, 3))
        v, err = num('queue_depth_unknown', True)
        c['queue_depth_known'] = (True, err) if err else (v > 0, v)
        up, err = num('targets_up')
        if err:
            c['telemetry_targets'] = (True, err)
        else:
            if baseline_targets[0] is None:
                baseline_targets[0] = up
            c['telemetry_targets'] = (up < baseline_targets[0], {'up': up, 'first_seen': baseline_targets[0]})
        try:
            doc = sink_report()
            retained = doc['received'] - doc['dropped']
            obs['trace'] = {'received': doc['received'], 'dropped': doc['dropped'], 'rejected': doc['rejected'], 'retained': retained}
            c['trace_capacity'] = (doc['dropped'] > 0 or doc['rejected'] > 0 or retained > T['trace_retained_fraction_max'] * T['trace_max_spans'], obs['trace'])
        except Exception as e:
            c['trace_capacity'] = (True, 'unavailable: %r' % e)
    return c, obs, phase


ACTION_LOCK_WAIT_S = 180   # = arena/internal/destroy ActionLockWait


def action_lock():
    """(fd or None, status) of the store's STOP/action lock named by the config (`action_lock`, launch_prep): the remediation
    executor holds it from its last ownership check through its kubectl call. Waited for at most ACTION_LOCK_WAIT_S; past
    that, or without the path, cleanup goes ahead without it (never withheld) and the status says so."""
    path = CFG.get('action_lock')
    if not path:
        return None, 'NONE'
    try:
        fd = os.open(path, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600)
    except OSError as e:
        return None, 'NOT_HELD: %s' % e.strerror
    deadline = time.monotonic() + ACTION_LOCK_WAIT_S
    while True:
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            return fd, 'HELD'
        except BlockingIOError:
            if time.monotonic() >= deadline:
                os.close(fd)
                return None, 'NOT_HELD: held for more than %d s' % ACTION_LOCK_WAIT_S
            beat()
            time.sleep(0.1)


def delete_planned_namespace(reason):
    """Fallback cleanup of exactly the planned, arena-owned namespace: the ownership read and the delete request under the
    store's STOP/action lock (action_lock), released before the wait for the namespace to go."""
    fd, lock = action_lock()
    try:
        try:
            meta = kj('get', 'namespace', NS)['metadata']
        except subprocess.CalledProcessError:
            record('CLEANUP_VERIFIED', namespace=NS, present=False, action_lock=lock)
            return True
        labels = meta.get('labels', {})
        if meta.get('name') != NS or labels.get('arena.aiops/owned') != 'true' or labels.get('app.kubernetes.io/managed-by') != 'arena-ctl':
            record('CLEANUP_REFUSED', namespace=NS, labels=labels, reason='not the planned arena-owned namespace')
            return False
        record('CLEANUP_FALLBACK_DELETE', namespace=NS, uid=meta.get('uid'), reason=reason, action_lock=lock)
        subprocess.run(KUBECTL + ['delete', 'namespace', NS, '--wait=false'], capture_output=True, text=True, timeout=60)
    finally:
        if fd is not None:
            os.close(fd)
    deadline = time.monotonic() + T['cleanup_wait_s']
    while time.monotonic() < deadline:
        try:
            kj('get', 'namespace', NS)
        except subprocess.CalledProcessError:
            record('CLEANUP_VERIFIED', namespace=NS, present=False, via='fallback')
            return True
        beat()
        time.sleep(min(5, CFG['interval_s']))
    record('CLEANUP_FAILED', namespace=NS)
    return False


def await_cleanup(reason):
    """After the experiment ended: its own cleanup must remove the namespace; otherwise fall back."""
    deadline = time.monotonic() + T['cleanup_wait_s']
    while time.monotonic() < deadline:
        try:
            kj('get', 'namespace', NS)
        except subprocess.CalledProcessError:
            record('CLEANUP_VERIFIED', namespace=NS, present=False, via='experiment')
            return True
        except Exception:
            pass
        beat()
        time.sleep(min(5, CFG['interval_s']))
    return delete_planned_namespace(reason)


def abort(gate_pid, breaches, obs):
    record('ABORT_DECIDED', breaches=breaches)
    write_json('ABORT.json', {'schema': 'day8-live02.abort.v1', 'step': CFG['step'], 'at': now().isoformat(), 'breaches': breaches, 'observed': obs,
                              'policy': {'interval_s': CFG['interval_s'], 'consecutive': CFG['consecutive']}})
    how = 'not_running'
    if alive(gate_pid):
        os.killpg(gate_pid, signal.SIGTERM)
        record('SIGTERM_SENT', pgid=gate_pid)
        deadline = time.monotonic() + T['abort_wait_s']
        while alive(gate_pid) and time.monotonic() < deadline:
            beat()
            time.sleep(1)
        if alive(gate_pid):
            os.killpg(gate_pid, signal.SIGKILL)
            record('SIGKILL_SENT', pgid=gate_pid, reason='experiment did not unwind within abort_wait_s')
            how = 'killed'
        else:
            how = 'unwound'
    record('EXPERIMENT_STOPPED', how=how)
    return how


def main():
    os.makedirs(STATE, exist_ok=True)
    assert not os.path.exists(LEDGER), 'guard ledger exists; a step is never re-guarded'
    if CFG.get('live'):
        assert CFG['interval_s'] == 15 and CFG['consecutive'] == 2, 'live policy is 15 s x 2 consecutive'
    record('GUARD_STARTED', pid=os.getpid(), config_sha256=hashlib.sha256(open(sys.argv[1], 'rb').read()).hexdigest(), thresholds=T,
           interval_s=CFG['interval_s'], consecutive=CFG['consecutive'])
    started = time.monotonic()
    deadline = time.monotonic() + 60
    while 'gate' not in read_pids():
        assert time.monotonic() < deadline, 'experiment never registered'
        time.sleep(0.5)
    gate = read_pids()['gate']
    streak, phase, base_targets = {}, 'STARTING', [None]
    result = {'schema': 'day8-live02.guard-result.v1', 'step': CFG['step'], 'namespace': NS}
    try:
        while True:
            tick = time.monotonic()
            beat()
            if not alive(gate):
                record('EXPERIMENT_EXITED', phase=phase)
                result['outcome'] = 'EXPERIMENT_EXITED'
                break
            checks, obs, phase = evaluate(phase, started, base_targets)
            breaching = {k: v[1] for k, v in checks.items() if v[0]}
            for k in checks:
                streak[k] = streak.get(k, 0) + 1 if checks[k][0] else 0
            record('TICK', phase=phase, observed=obs, breaching=breaching, streak={k: v for k, v in streak.items() if v})
            fired = {k: checks[k][1] for k, v in streak.items() if v >= CFG['consecutive']}
            if fired:
                result['outcome'] = 'ABORTED'
                result['breaches'] = fired
                result['experiment_stop'] = abort(gate, fired, obs)
                break
            time.sleep(max(0, CFG['interval_s'] - (time.monotonic() - tick)))
    except BaseException as e:
        # The guard itself failing is a monitoring failure: fail closed.
        record('GUARD_ERROR', error=repr(e))
        result['outcome'] = 'GUARD_ERROR_ABORT'
        result['experiment_stop'] = abort(gate, {'guard_error': repr(e)}, {})
    finally:
        SINK.close()
        result['cleanup_verified'] = await_cleanup(result.get('outcome', 'unknown'))
        result['ledger_head_sha256'] = previous
        write_json('GUARD-RESULT.json', result)
        record('GUARD_FINISHED', **{k: v for k, v in result.items() if k != 'schema'})


if __name__ == '__main__':
    main()
