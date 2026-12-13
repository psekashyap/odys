"""DAY8-LIVE-02 attended step runner (L1 qualification / L2 regression). DIAGNOSTIC/UNQUALIFIED.

The runner never decides an abort on telemetry: the independent guard (guard.py, own session)
does. The runner (1) preflights, (2) starts the experiment in its own process group, (3) starts
the guard, (4) supervises the guard: a stale guard heartbeat or a guard that exits while the
experiment still runs is a lost monitor, and the runner then stops the experiment exactly as the
guard would (one SIGTERM, bounded wait) - monitoring failure fails closed from both sides,
(5) waits for the guard's cleanup verdict and writes RESULT.json. No retry, ever.

Usage: runner.py CONFIG.json CONFIG_SHA256"""
import datetime, hashlib, json, os, signal, subprocess, sys, time, urllib.request

CFG_PATH, CFG_SHA = sys.argv[1], sys.argv[2]
assert hashlib.sha256(open(CFG_PATH, 'rb').read()).hexdigest() == CFG_SHA, 'config hash mismatch'
CFG = json.load(open(CFG_PATH))
STATE = CFG['state_dir']
KUBECTL = [CFG['kubectl'], '--context', CFG['kube_context']]
LEDGER = os.path.join(STATE, 'RUNNER-LEDGER.jsonl')
previous, seq = '', 0


def now(): return datetime.datetime.now(datetime.timezone.utc).isoformat()


def record(stage, **data):
    global previous, seq
    seq += 1
    ev = {'schema': 'day8-live02.runner-ledger.v1', 'step': CFG['step'], 'seq': seq, 'previous_sha256': previous, 'at': now(), 'stage': stage, 'data': data}
    raw = (json.dumps(ev, separators=(',', ':'), sort_keys=True) + '\n').encode()
    previous = hashlib.sha256(raw).hexdigest()
    with open(LEDGER, 'ab') as f:
        f.write(raw); f.flush(); os.fsync(f.fileno())
    print(now(), stage, json.dumps(data)[:240], flush=True)


def sha(p): return hashlib.sha256(open(p, 'rb').read()).hexdigest()


def kj(*a): return json.loads(subprocess.run(KUBECTL + list(a) + ['-o', 'json'], capture_output=True, text=True, timeout=30, check=True).stdout)


def alive(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    try:
        with open(f'/proc/{pid}/stat') as f:
            return f.read().split(')')[-1].split()[0] != 'Z'
    except OSError:
        return False


def write_pids(**kw):
    p = os.path.join(STATE, 'PIDS.json')
    cur = json.load(open(p)) if os.path.exists(p) else {}
    cur.update(kw)
    with open(p + '.tmp', 'w') as f:
        json.dump(cur, f)
    os.replace(p + '.tmp', p)


def preflight():
    pf = CFG['preflight']
    if pf.get('cluster_uid'):
        uid = subprocess.run(KUBECTL + ['get', 'ns', 'kube-system', '-o', 'jsonpath={.metadata.uid}'], capture_output=True, text=True, timeout=30, check=True).stdout
        assert uid == pf['cluster_uid'], 'cluster uid'
    nodes = kj('get', 'nodes')['items']
    ready = {n['metadata']['name']: any(c['type'] == 'Ready' and c['status'] == 'True' for c in n['status']['conditions']) for n in nodes}
    assert len(ready) == pf['nodes'] and all(ready.values()), ('nodes', ready)
    worlds = sorted(n['metadata']['name'] for n in kj('get', 'namespaces')['items'] if n['metadata']['name'] not in CFG['system_namespaces'])
    assert worlds == [], ('a world exists before the step', worlds)
    for name, want in pf['file_sha256'].items():
        assert sha(name) == want, ('identity', name)
    for node in pf.get('image_on_nodes', []):
        out = subprocess.run(['docker', 'exec', node, 'crictl', 'images', '--digests'], capture_output=True, text=True, timeout=60, check=True).stdout
        assert CFG['image_digest'].split(':')[1][:13] in out, ('candidate image absent', node)
    st = os.statvfs('/')
    assert st.f_bavail * st.f_frsize / 2 ** 30 >= pf['disk_free_floor_gib'], 'disk floor'
    if pf.get('no_other_arena_processes'):
        ps = subprocess.run(['pgrep', '-af', 'arena-gate|arena-factory-production|arena-ctl'], capture_output=True, text=True).stdout.strip()
        assert ps == '', ('another arena process', ps)
    return {'nodes': ready}


def start_prometheus():
    pfc = CFG.get('prometheus_portforward')
    if not pfc:
        return None
    p = subprocess.Popen(KUBECTL + ['-n', pfc['namespace'], 'port-forward', pfc['service'], pfc['ports']], stdout=open(os.path.join(STATE, 'prometheus-portforward.log'), 'xb'),
                         stderr=subprocess.STDOUT, start_new_session=True)
    for _ in range(30):
        try:
            if urllib.request.urlopen(CFG['prometheus_url'] + '/-/ready', timeout=3).status == 200:
                return p
        except Exception:
            time.sleep(1)
    raise AssertionError('Prometheus not reachable')


def stop_experiment(gate, why):
    record('RUNNER_STOPS_EXPERIMENT', reason=why)
    if alive(gate):
        os.killpg(gate, signal.SIGTERM)
        deadline = time.monotonic() + CFG['thresholds']['abort_wait_s']
        while alive(gate) and time.monotonic() < deadline:
            time.sleep(1)
        if alive(gate):
            os.killpg(gate, signal.SIGKILL)
            record('RUNNER_SIGKILL', pgid=gate)


def main():
    os.makedirs(STATE, exist_ok=True)
    assert not os.path.exists(LEDGER), 'step already attempted; never retried'
    result = {'schema': 'day8-live02.step-result.v1', 'step': CFG['step'], 'namespace': CFG['namespace'], 'classification': 'DIAGNOSTIC/UNQUALIFIED', 'config_sha256': CFG_SHA}
    write_pids(runner=os.getpid())
    pf = guard = proc = None
    try:
        if CFG.get('live'):
            go_path = CFG.get('operator_go')
            go = json.load(open(go_path)) if go_path and os.path.exists(go_path) else {}
            assert go.get('config_sha256') == CFG_SHA and go.get('step') == CFG['step'], 'no operator GO for this exact step config'
            record('OPERATOR_GO_VERIFIED', go=go_path)
        record('PREFLIGHT', **preflight())
        for d in CFG.get('make_dirs', []):
            os.makedirs(d, exist_ok=False)  # fresh evidence roots; an existing one means a rerun
        pf = start_prometheus()
        record('PROMETHEUS_READY', url=CFG['prometheus_url'])
        env = dict(os.environ, **CFG['experiment_env'])
        out = open(os.path.join(STATE, 'experiment.log'), 'xb')
        proc = subprocess.Popen(CFG['experiment_argv'], env=env, stdout=out, stderr=subprocess.STDOUT, start_new_session=True, cwd=STATE)
        write_pids(gate=proc.pid)
        record('EXPERIMENT_STARTED', argv=CFG['experiment_argv'], pgid=proc.pid)
        guard = subprocess.Popen([sys.executable, '-I', CFG['guard'], CFG_PATH], stdout=open(os.path.join(STATE, 'guard.log'), 'xb'), stderr=subprocess.STDOUT,
                                 start_new_session=True)
        write_pids(guard=guard.pid)
        record('GUARD_STARTED', pid=guard.pid)
        heart = os.path.join(STATE, 'GUARD-HEARTBEAT')
        t0 = time.monotonic()
        abort_file = os.path.join(STATE, 'ABORT.json')
        while proc.poll() is None:
            time.sleep(min(5, CFG['interval_s']))
            if os.path.exists(abort_file):
                # The guard owns this abort (one SIGTERM, bounded wait, kill). A second SIGTERM here
                # would hard-kill arena-gate mid-cleanup, so the runner only waits - unless the guard
                # died mid-abort and the experiment outlived the abort wait: then it is killed.
                if guard.poll() is not None and time.time() - os.path.getmtime(abort_file) > CFG['thresholds']['abort_wait_s'] + 30:
                    record('RUNNER_SIGKILL', pgid=proc.pid, reason='guard died during its abort; experiment outlived abort_wait_s')
                    os.killpg(proc.pid, signal.SIGKILL)
                continue
            age = time.time() - os.path.getmtime(heart) if os.path.exists(heart) else time.monotonic() - t0
            if guard.poll() is not None and proc.poll() is None:
                stop_experiment(proc.pid, 'guard exited while the experiment ran (monitor lost)')
                break
            if age > CFG['heartbeat_stale_s'] and proc.poll() is None:
                stop_experiment(proc.pid, 'guard heartbeat stale %.0fs (monitor lost)' % age)
                break
        proc.wait()
        record('EXPERIMENT_RETURNED', exit=proc.returncode)
        try:
            guard.wait(timeout=CFG['thresholds']['cleanup_wait_s'] * 2 + CFG['thresholds']['abort_wait_s'] + 120)
        except subprocess.TimeoutExpired:
            record('GUARD_DID_NOT_FINISH')
        gr_path = os.path.join(STATE, 'GUARD-RESULT.json')
        gr = json.load(open(gr_path)) if os.path.exists(gr_path) else {'outcome': 'GUARD_LOST', 'cleanup_verified': False}
        try:
            present = CFG['namespace'] in [n['metadata']['name'] for n in kj('get', 'namespaces')['items']]
        except Exception:
            present = None
        result.update(experiment_exit=proc.returncode, guard=gr, namespace_present_after=present,
                      aborted=os.path.exists(os.path.join(STATE, 'ABORT.json')))
        ok = proc.returncode == 0 and gr.get('outcome') == 'EXPERIMENT_EXITED' and gr.get('cleanup_verified') and present is False
        result['result'] = 'COMPLETE' if ok else ('ABORTED' if result['aborted'] else 'STOPPED')
    except BaseException as e:
        record('RUNNER_ERROR', error=repr(e))
        if proc is not None and proc.poll() is None:
            stop_experiment(proc.pid, 'runner error: %r' % e)
        result.update(result='STOPPED', error=repr(e))
    finally:
        if pf is not None and pf.poll() is None:
            os.killpg(pf.pid, signal.SIGTERM)
        result['ledger_head_sha256'] = previous
        with open(os.path.join(STATE, 'RESULT.json'), 'w') as f:
            json.dump(result, f, indent=2); f.write('\n')
        print(json.dumps(result), flush=True)
    sys.exit(0 if result.get('result') == 'COMPLETE' else 1)


if __name__ == '__main__':
    main()
