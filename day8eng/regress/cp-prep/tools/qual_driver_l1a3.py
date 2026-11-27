"""DAY8-LIVE-02 L1 experiment (attempt 3: Gate-A attempt ID from the real gatea.Plan.Binding and every qualify
config validated by the real candidate live.LoadConfig, before deploy and again before qualify; attempt 2:
confined world-artifacts root created before deploy): one diagnostic Gate-A qualification of F-ERROR-RATE on the
candidate build (DIAGNOSTIC/UNQUALIFIED). It is the frozen Gate-A rung reduced to its primitive:

  arena-ctl deploy <the Gate-A SERVICE_ERROR world, candidate generator SHA + image digest>
  -> world ready -> port-forward the target pod -> qualify targets
  -> arena-gate qualify F-ERROR-RATE <receipt dir>   (candidate arena-gate)
  -> verify the receipt binds the candidate build (not R4) -> arena-ctl destroy

No production authority, operator credential or R4 receipt is read or written. SIGTERM (from the
guard or the runner) reaches the whole process group: arena-gate qualify unwinds its own
restoration, and this driver's handler then destroys the world. Exit 0 only for QUALIFIED with
the expected binding and the world destroyed.

Usage: qual_driver.py QUAL-CONFIG.json"""
import datetime, glob, hashlib, json, os, re, signal, subprocess, sys, time

Q = json.load(open(sys.argv[1]))
KUBECTL = [Q['kubectl'], '--context', Q['kube_context']]
OUT = Q['out_dir']
NS = Q['namespace']
steps = []


class Terminated(Exception):
    pass


def on_term(signum, frame):
    raise Terminated('SIGTERM')


signal.signal(signal.SIGTERM, on_term)


def now(): return datetime.datetime.now(datetime.timezone.utc).isoformat()


def step(name, **kw):
    steps.append(dict(name=name, at=now(), **kw))
    if os.path.isdir(OUT) and not os.path.islink(OUT):  # a refusal before OUT exists is still printed (runner experiment.log)
        json.dump({'schema': 'day8-live02.qualification-driver.v1', 'steps': steps}, open(os.path.join(OUT, 'QUAL-STEPS.json'), 'w'), indent=2)
    print(now(), name, json.dumps(kw)[:300], flush=True)


def run(argv, log, env=None, timeout=None):
    with open(os.path.join(OUT, log), 'ab') as f:
        f.write(('ARGV=' + json.dumps(argv) + '\n').encode()); f.flush()
        p = subprocess.Popen(argv, stdout=f, stderr=subprocess.STDOUT, env=env)
        try:
            return p.wait(timeout=timeout)
        except BaseException:
            # The group SIGTERM already reached the child; wait for its own unwind.
            try:
                p.wait(timeout=Q['child_unwind_s'])
            except subprocess.TimeoutExpired:
                p.kill()
            raise


def kj(*a): return json.loads(subprocess.run(KUBECTL + list(a) + ['-o', 'json'], capture_output=True, text=True, timeout=30, check=True).stdout)


def confined(path, root):
    """L1 attempt 2: every output lives inside the attempt's own evidence root. Absolute, normalized,
    no '..', strictly below the root, no symlink anywhere from the root down, and the root itself a
    real directory owned by this user and not world-writable (the runbook creates it 0700; group write
    is the host's umask-002 user-private-group default and is not by itself unsafe)."""
    if not (os.path.isabs(path) and os.path.normpath(path) == path and '..' not in path.split(os.sep)):
        raise AssertionError('unsafe path %r' % path)
    if not path.startswith(root + os.sep):
        raise AssertionError('%r is outside the evidence root %r' % (path, root))
    st = os.lstat(root)
    import stat as _s
    if not _s.S_ISDIR(st.st_mode) or st.st_uid != os.getuid() or st.st_mode & 0o002:
        raise AssertionError('evidence root %r is not a private real directory' % root)
    cur = root
    for part in os.path.relpath(path, root).split(os.sep):
        cur = os.path.join(cur, part)
        if os.path.lexists(cur) and os.path.islink(cur):
            raise AssertionError('symlink in output path: %r' % cur)
    if os.path.realpath(path) != path:
        raise AssertionError('output path %r does not resolve to itself' % path)


def fresh_private_dir(path, root):
    """Create exactly one new private directory (never reuse, never follow a link)."""
    confined(path, root)
    if os.path.lexists(path):
        raise AssertionError('pre-existing output %r (an attempt is never reused)' % path)
    os.mkdir(path, 0o700)
    st = os.lstat(path)
    import stat as _s
    if not _s.S_ISDIR(st.st_mode) or os.path.islink(path):
        raise AssertionError('created output %r is not a real directory' % path)


def sha(p): return hashlib.sha256(open(p, 'rb').read()).hexdigest()


def gatea_tool(*args):
    """The pinned helper built from the unchanged candidate packages (no contract logic of its own)."""
    p = subprocess.run([Q['gatea_tool']] + list(args), capture_output=True, text=True, timeout=60)
    return p.returncode, p.stdout.strip(), p.stderr.strip()


def qualification_target(ns_uid, service_deploy_sha, build_provenance):
    """Exactly the Day 7 Gate-A TARGET.json structure (gatea.QualificationTarget)."""
    return {'ref': Q['target_ref'], 'phase_sec': Q['phase_sec'],
            'target': {'kind': 'workload_control', 'namespace': NS, 'deployment': Q['target_deployment'], 'container': 'arena-node'},
            'identity': {'build': {'ArenaGateSHA256': Q['arena_gate_sha256'], 'GeneratorSHA': Q['candidate_revision'], 'KubeContext': Q['kube_context'], 'ClusterUID': Q['cluster_uid']},
                         'world_id': NS[len('arena-'):], 'runtime_image': Q['image_repository'] + '@' + Q['image_digest'], 'namespace_uid': ns_uid,
                         'regime': Q['regime'], 'seed': Q['seed'], 'world_bundle_sha256': Q['expected_world_bundle_sha256'], 'production_target_fact': Q['target_fact'],
                         'service_deploy_sha': service_deploy_sha, 'build_provenance': build_provenance}}


def build_and_validate(tag, ns_uid, service_deploy_sha, build_provenance, pod, probe_url):
    """Attempt ID via the real gatea.Plan.Binding; the complete qualify config validated by the real live.LoadConfig."""
    tgt = qualification_target(ns_uid, service_deploy_sha, build_provenance)
    tp = os.path.join(OUT, tag + '-TARGET.json')
    with open(tp, 'x') as f:
        json.dump(tgt, f, indent=2)
    code, out, err = gatea_tool('attempt-id', tp, Q['gatea_authority_sha256'], Q['family'], Q['actuator'], json.dumps(Q['params']))
    assert code == 0, 'gatea attempt-id failed: ' + err
    binding = json.loads(out)
    cfg = {'qualification_attempt_id': binding['attempt_id'],
           'targets': {Q['target_ref']: dict(tgt['target'], pod=pod, probe_url=probe_url)},
           'qualify': {Q['actuator']: Q['target_ref']}, 'params': {Q['actuator']: Q['params']}, 'phase_sec': Q['phase_sec']}
    cp = os.path.join(OUT, tag + '-qualify-targets.json')
    with open(cp, 'x') as f:
        json.dump(cfg, f, indent=2)
    code, out, err = gatea_tool('validate', cp)
    step(tag.upper() + '_CONFIG_VALIDATION', attempt_id=binding['attempt_id'], config_sha256=sha(cp), result=out or err)
    assert code == 0 and out == 'LIVE_CONFIG_VALID', 'real live.LoadConfig refused the %s qualify config: %s' % (tag, err)
    with open(os.path.join(OUT, tag + '-ATTEMPT-BINDING.json'), 'x') as f:
        json.dump(binding, f, indent=2)
    return binding['attempt_id'], cp


deployed, pf, rc = False, None, 1
try:
    # OUT is created first so the step log (QUAL-STEPS.json) has somewhere to live.
    ROOT = Q['evidence_root']
    ART = os.path.join(OUT, 'world-artifacts')
    fresh_private_dir(OUT, ROOT)
    fresh_private_dir(Q['receipt_dir'], ROOT)
    assert sha(Q['arena_gate']) == Q['arena_gate_sha256'] and sha(Q['arena_ctl']) == Q['arena_ctl_sha256'], 'candidate binary identity'
    assert sha(Q['gatea_tool']) == Q['gatea_tool_sha256'], 'gatea helper identity'
    # L1 attempt 3: the complete qualify config (format-valid placeholders for the values only a live world
    # has) must pass the real validator BEFORE anything is deployed.
    build_and_validate('predeploy', '00000000-0000-0000-0000-000000000000', {}, Q['expected_build_provenance'], Q['target_deployment'] + '-predeploy', 'http://127.0.0.1:1/work')
    # L1 attempt 2 (P1 fix): arena-ctl's world artifact recorder requires an existing absolute root
    # (safefs.EnsureDirectory(<root>/worlds, createParents=false)); Day 7 Gate-A created it before deploy.
    fresh_private_dir(ART, ROOT)
    step('WORLD_ARTIFACT_ROOT_READY', path=ART, mode=oct(os.lstat(ART).st_mode & 0o777))
    env = dict(os.environ, ARENA_KUBECTL_CONTEXT=Q['kube_context'], ARENA_WORLD_ARTIFACT_ROOT=ART)
    deployed = True
    t0 = time.time()
    code = run([Q['arena_ctl'], 'deploy'] + Q['deploy_args'], 'deploy.log', env=env, timeout=Q['deploy_timeout_s'])
    step('WORLD_DEPLOY_RETURNED', exit=code, seconds=round(time.time() - t0, 1))
    assert code == 0, 'deploy failed'
    for _ in range(Q['ready_polls']):
        ds = kj('get', 'deployments', '-n', NS)['items']
        notready = [d['metadata']['name'] for d in ds if d['status'].get('availableReplicas', 0) < d['spec'].get('replicas', 1)]
        if ds and not notready:
            break
        time.sleep(Q['ready_poll_s'])
    step('WORLD_READY', deployments=len(ds), not_ready=notready)
    assert ds and not notready, 'world not ready'
    (art,) = glob.glob(os.path.join(OUT, 'world-artifacts/worlds/materialized-*.json'))
    wa = json.load(open(art))
    ident = {'world_bundle_sha256': wa['WorldBundleSHA256'], 'generator_revision': wa.get('world_generator_revision'), 'namespace': wa.get('Namespace'),
             'image_digest': (wa.get('build_provenance') or {}).get('runtime_image_digest')}
    step('WORLD_IDENTITY', **ident)
    assert ident['world_bundle_sha256'] == Q['expected_world_bundle_sha256'], 'world bundle is not the planned candidate world'
    assert ident['generator_revision'] == Q['candidate_revision'] and ident['image_digest'] == Q['image_digest'], 'world/image identity mismatch'
    pods = [p for p in kj('get', 'pods', '-n', NS, '-l', 'app.kubernetes.io/name=' + Q['target_deployment'])['items'] if p['status'].get('phase') == 'Running']
    assert len(pods) == 1, ('target pod', [p['metadata']['name'] for p in pods])
    pod = pods[0]['metadata']['name']
    pf = subprocess.Popen(KUBECTL + ['-n', NS, 'port-forward', 'pod/' + pod, ':8080'], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
    port = None
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline and port is None:
        m = re.search(r'Forwarding from 127\.0\.0\.1:(\d+)', pf.stdout.readline() or '')
        port = m.group(1) if m else None
    assert port, 'target pod port-forward did not start'
    ns_uid = kj('get', 'namespace', NS)['metadata']['uid']
    attempt, tpath = build_and_validate('live', ns_uid, wa['service_deploy_sha'], wa['build_provenance'], pod, 'http://127.0.0.1:%s/work' % port)
    step('QUALIFY_TARGETS', path=tpath, sha256=sha(tpath), pod=pod, namespace_uid=ns_uid, attempt_id=attempt)
    qenv = dict(os.environ, ARENA_QUALIFY_TARGETS=tpath, ARENA_QUALIFY_KUBE_CONTEXT=Q['kube_context'], ARENA_KUBECTL_CONTEXT=Q['kube_context'])
    code = run([Q['arena_gate'], 'qualify', Q['actuator'], Q['receipt_dir']], 'qualify.log', env=qenv, timeout=3 * Q['phase_sec'] + 120)
    step('QUALIFY_RETURNED', exit=code)
    rp = os.path.join(Q['receipt_dir'], Q['actuator'] + '.json')
    receipt = json.load(open(rp)) if os.path.exists(rp) else None
    if receipt:
        b = receipt['binding']
        step('RECEIPT', sha256=sha(rp), result=receipt['result'], executable_sha256=b['build']['executable_sha256'], vcs_revision=b['build']['vcs_revision'],
             vcs_modified=b['build']['vcs_modified'], cluster_uid=b['environment']['cluster_uid'])
    assert code == 0 and receipt and receipt['result'] == 'QUALIFIED', 'not QUALIFIED'
    assert receipt.get('qualification_episode_id') == attempt, 'receipt is not this Gate-A attempt (%s)' % receipt.get('qualification_episode_id')
    b = receipt['binding']
    assert b['build']['executable_sha256'] == Q['arena_gate_sha256'] and b['build']['vcs_revision'] == Q['candidate_revision'] and b['build']['vcs_modified'] is False, \
        'receipt does not bind the candidate build'
    assert b['environment'] == {'kube_context': Q['kube_context'], 'cluster_uid': Q['cluster_uid']}, 'receipt environment'
    rc = 0
except Terminated:
    step('TERMINATED', note='SIGTERM: arena-gate unwound its own restoration; destroying the world')
    rc = 3
except BaseException as e:
    step('ERROR', error=repr(e))
    rc = 1
finally:
    signal.signal(signal.SIGTERM, signal.SIG_IGN)  # cleanup must finish; the guard's bounded wait then SIGKILLs if it hangs
    if pf is not None and pf.poll() is None:
        pf.terminate()
    if deployed:
        code = run([Q['arena_ctl'], 'destroy', NS], 'destroy.log', env=dict(os.environ, ARENA_KUBECTL_CONTEXT=Q['kube_context']), timeout=Q['destroy_timeout_s'])
        step('WORLD_DESTROY_RETURNED', exit=code)
        if code != 0:
            rc = rc or 1
    step('DONE', exit=rc)
sys.exit(rc)
