"""DAY8 campaign Gate-A driver v6-def010 (DEF-010): qual_driver_v5 plus the F-BAD-DEPLOY identity binding. For the
F-BAD-DEPLOY actuator only, the qualify-time kubernetes target carries bad_images and the F6 binding bad_deploy (schema
arena.f6.bad-deploy.v1: pinned good/bad digests, namespace_uid + deployment_uid, min_replicas, variants{N: image, variant,
recipe_sha256, source_revision}). Before anything is deployed the driver admits the configuration (BAD_DEPLOY_REFUSED
otherwise): actuator/kind/probe mode, exact params {bad_variant: N, restore_on_recover: 1}, pinned (never mutable-tag) good
and bad references in the candidate repository, the good reference == the candidate runtime image, a registered variant,
source revision == candidate revision, and a PASSED IMAGE-VERIFY and NODES-VERIFY record (sha256-pinned) whose good/bad
digests, recipe sha256, revision and variant equal the configuration. After the world is ready it binds the live owned
objects (namespace and Deployment owned by arena-ctl, their UIDs, template == good image, replicas within
min_replicas..10, every serving pod Ready on the good image with kubelet imageID digest == good digest), and immediately
before qualify re-reads them and the written qualify config (UID, template, serving set and binding unchanged). It records
the Deployment's ReplicaSets (revision, image, ready counts) and pods (image, imageID, start/ready times) before and after
qualify, and after a QUALIFIED receipt verifies the world is back on the good digest. Every other actuator is byte-identical
to v5.

DAY8 campaign Gate-A driver v5 (DEF-026): qual_driver_v4 plus an exact F-POD-CRASH pod binding. For a kubernetes
(pod-crash) target the qualify-time target names the ONE pod the real provider will crash (kube.go applyPodCrash: a
fixed target must name exactly one configured pod that exists and is not terminating). The pod is selected by the
Gate-A rule: in the owned namespace, the target Deployment's own selector yields exactly one Ready, non-terminating
pod, with a UID, the candidate runtime image, and a controller chain Pod -> ReplicaSet -> this Deployment (UIDs
checked). 0 or >1 candidates, a name mismatch (Running-pod cross-check, or the written qualify config) or a stale pod
(gone, terminating, not Ready, or a different UID when re-verified immediately before qualify) refuse with a
POD_BIND_REFUSED reason and a non-zero exit; the world is destroyed as for any other failure. The follow-mode probe
still follows the Service. Every other target kind is byte-identical to v4.

DAY8-LIVE-02 campaign Gate-A driver v4 (DEF-014): the L1 attempt-3 driver with the target made configuration-driven.
v4 changes ONLY: target kind/slot/container from the config; the probe is a pod port-forward (pod), a supervised
service port-forward that follows a replaced pod (follow, F-POD-CRASH) or a PostgreSQL DSN through a port-forward
(pg); the provider opt-in comes from the operator GO record of this exact actuator; the receipt must name this
actuator, target ref, provider kind and exact parameters. Everything else is the L1 attempt-3 driver unchanged.

L1 attempt-3 driver (attempt 3: Gate-A attempt ID from the real gatea.Plan.Binding and every qualify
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

Usage: qual_driver_v6_def010.py QUAL-CONFIG.json"""
import datetime, glob, hashlib, json, os, re, signal, subprocess, sys, time

Q = json.load(open(sys.argv[1]))
KUBECTL = [Q['kubectl'], '--context', Q['kube_context']]
KIND, SLOT, MODE = Q['target_kind'], Q.get('target_slot', ''), Q['probe_mode']
assert KIND in ('redis', 'rabbitmq', 'minio', 'kubernetes', 'postgresql', 'workload_control') and MODE in ('pod', 'follow', 'pg'), 'unknown target kind / probe mode'
assert (MODE == 'follow') == (KIND == 'kubernetes') and (MODE == 'pg') == (KIND == 'postgresql'), 'probe mode does not fit the target kind'
PROVIDER_ENV = 'ARENA_PROVIDER_QUALIFY_OPERATOR'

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
            'target': target_spec(),
            'identity': {'build': {'ArenaGateSHA256': Q['arena_gate_sha256'], 'GeneratorSHA': Q['candidate_revision'], 'KubeContext': Q['kube_context'], 'ClusterUID': Q['cluster_uid']},
                         'world_id': NS[len('arena-'):], 'runtime_image': Q['image_repository'] + '@' + Q['image_digest'], 'namespace_uid': ns_uid,
                         'regime': Q['regime'], 'seed': Q['seed'], 'world_bundle_sha256': Q['expected_world_bundle_sha256'], 'production_target_fact': Q['target_fact'],
                         'service_deploy_sha': service_deploy_sha, 'build_provenance': build_provenance}}


def target_spec():
    t = {'kind': KIND, 'namespace': NS, 'deployment': Q['target_deployment'], 'container': Q.get('target_container', 'arena-node')}
    if SLOT:
        t['slot'] = SLOT
    if KIND == 'postgresql':
        t['postgres_dsn_env'] = Q['pg_dsn_env']
    if KIND == 'kubernetes' and Q.get('replacement_timeout_sec'):
        t['replacement_timeout_sec'] = Q['replacement_timeout_sec']
    if Q['actuator'] == BAD_DEPLOY:  # v6 (DEF-010): the F6 identity binding (baddeploy.go BadDeployBinding)
        t['bad_images'] = {BD['n']: BD['bad']}
        t['bad_deploy'] = {'schema': BD_SCHEMA, 'good_image': BD['good'], 'namespace_uid': BD['namespace_uid'], 'deployment_uid': BD['deployment_uid'],
                           'min_replicas': BD['min_replicas'], 'variants': {BD['n']: {'image': BD['bad'], 'variant': BD['variant'],
                                                                                       'recipe_sha256': BD['recipe_sha256'], 'source_revision': BD['source_revision']}}}
    return t


def live_target(tgt, pod, probe_url):
    """The qualify-time target: the Gate-A target plus what only a live world has (the pod and the probe)."""
    t = dict(tgt['target'])
    # v5 (DEF-026): F-POD-CRASH too. A fixed (Gate-A) kubernetes target must name exactly the one pod the provider
    # crashes (kube.go applyPodCrash 166-169); only an episode-scoped target is late-bound. The probe still follows
    # the Service (Follow), so naming the crashed pod pins nothing the qualification later reads.
    if Q['actuator'] != BAD_DEPLOY:  # v6 (DEF-010): the swap replaces every pod; naming one would pin a pod it retires
        t['pod'] = pod
    if MODE != 'pg':  # the PostgreSQL prober is the real contender lock, not an HTTP probe
        t['probe_url'] = probe_url
    return t


def provider_operator():
    """The opt-in is the operator's: read from the GO record for this exact step and actuator, never assumed."""
    go = json.load(open(Q['operator_go']))
    op = go.get('provider_qualify_operator', '')
    assert go.get('provider_actuator') == Q['actuator'] and isinstance(op, str) and re.match(r'^[A-Za-z0-9][A-Za-z0-9 ._@-]{1,63}$', op), \
        'no provider opt-in for %s in the operator GO record' % Q['actuator']
    return op


class Follow:
    """F-POD-CRASH probe: a fixed local port forwarded to the Service, re-established whenever kubectl exits
    (it does when the forwarded pod is deleted), so probes during the outage fail (degraded) and probes after
    the replacement is Ready reach the new pod. Bounded: it stops with the driver."""
    def __init__(self):
        import socket, threading
        s = socket.socket(); s.bind(('127.0.0.1', 0)); self.port = s.getsockname()[1]; s.close()
        self.stop, self.p, self.starts = False, None, 0
        self.ready = threading.Event()
        self.t = threading.Thread(target=self.loop, daemon=True); self.t.start()

    def loop(self):
        while not self.stop:
            self.p = subprocess.Popen(KUBECTL + ['-n', NS, 'port-forward', 'svc/' + Q['target_deployment'], '%d:8080' % self.port], stdout=subprocess.PIPE,
                                      stderr=subprocess.DEVNULL, text=True)
            self.starts += 1
            for line in self.p.stdout:
                if 'Forwarding from 127.0.0.1:%d' % self.port in line:
                    self.ready.set()
            self.p.wait()
            if not self.stop:
                time.sleep(1)

    def close(self):
        self.stop = True
        if self.p is not None and self.p.poll() is None:
            self.p.terminate()


def forward(resource, remote):
    p = subprocess.Popen(KUBECTL + ['-n', NS, 'port-forward', resource, ':' + remote], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
    port, deadline = None, time.monotonic() + 20
    while time.monotonic() < deadline and port is None:
        m = re.search(r'Forwarding from 127\.0\.0\.1:(\d+)', p.stdout.readline() or '')
        port = m.group(1) if m else None
    assert port, '%s port-forward did not start' % resource
    return p, port


OWNED = 'arena.aiops/owned'
POD_NAME = re.compile(r'^[a-z0-9]([-a-z0-9]{0,251}[a-z0-9])?$')


def kget(*a):
    """One exact object, or None when it does not exist (kubectl --ignore-not-found prints nothing)."""
    out = subprocess.run(KUBECTL + list(a) + ['--ignore-not-found', '-o', 'json'], capture_output=True, text=True, timeout=30, check=True).stdout
    return json.loads(out) if out.strip() else None


def pod_ready(p):
    """kubectl.Adapter podJSON.pod: Ready iff the Ready condition is True; terminating iff deletionTimestamp is set."""
    return any(c.get('type') == 'Ready' and c.get('status') == 'True' for c in (p.get('status') or {}).get('conditions') or []) \
        and not p['metadata'].get('deletionTimestamp')


def controller_ref(obj):
    refs = [r for r in obj['metadata'].get('ownerReferences') or [] if r.get('controller') is True]
    return refs[0] if len(refs) == 1 else None


def bind_crash_pod():
    """v5 (DEF-026): the exact pod F-POD-CRASH will crash, by the Gate-A rule (gatea/observe.go identify; live/resolver.go
    soleReadyPod) plus ownership. Every refusal is an AssertionError starting POD_BIND_REFUSED."""
    def need(ok, why):
        if not ok:
            raise AssertionError('POD_BIND_REFUSED: ' + why)
    ns = kget('get', 'namespace', NS)
    need(ns is not None and (ns['metadata'].get('labels') or {}).get(OWNED) == 'true' and not ns['metadata'].get('deletionTimestamp') and ns['metadata'].get('uid'),
         'namespace %s is not a live owned arena namespace' % NS)
    dep = kget('get', 'deployment', Q['target_deployment'], '-n', NS)
    need(dep is not None and (dep['metadata'].get('labels') or {}).get(OWNED) == 'true' and dep['metadata'].get('uid'),
         'deployment %s/%s is missing or not arena-owned' % (NS, Q['target_deployment']))
    sel = dep['spec'].get('selector') or {}
    match = sel.get('matchLabels') or {}
    need(match and not sel.get('matchExpressions'), 'deployment %s has no plain matchLabels selector' % Q['target_deployment'])
    selector = ','.join(sorted('%s=%s' % kv for kv in match.items()))  # kubectl.Adapter.GetDeployment
    image = Q['image_repository'] + '@' + Q['image_digest']
    container = Q.get('target_container', 'arena-node')
    need({c['name']: c.get('image') for c in dep['spec']['template']['spec']['containers']}.get(container) == image, 'deployment image is not the candidate image')
    pods = kj('get', 'pods', '-n', NS, '-l', selector)['items']
    cand = sorted((p for p in pods if pod_ready(p)), key=lambda p: p['metadata']['name'])
    need(len(cand) == 1, '%d candidate pods for %s (exactly one Ready, non-terminating pod is required): %r'
         % (len(cand), Q['target_deployment'], [p['metadata']['name'] for p in cand]))
    p = cand[0]
    name, uid, labels = p['metadata']['name'], p['metadata'].get('uid', ''), p['metadata'].get('labels') or {}
    need(POD_NAME.match(name) is not None and uid, 'pod %r has no valid name/UID' % name)
    need(labels.get(OWNED) == 'true' and all(labels.get(k) == v for k, v in match.items()), 'pod %s is not an owned pod of the selector' % name)
    need({c['name']: c.get('image') for c in p['spec']['containers']}.get(container) == image, 'pod %s does not run the candidate image' % name)
    rsref = controller_ref(p)
    need(rsref is not None and rsref.get('kind') == 'ReplicaSet' and rsref.get('name'), 'pod %s has no ReplicaSet controller' % name)
    rs = kget('get', 'replicaset', rsref['name'], '-n', NS)
    need(rs is not None and rs['metadata'].get('uid') == rsref.get('uid'), 'pod %s controller ReplicaSet %s is missing or replaced' % (name, rsref['name']))
    dref = controller_ref(rs)
    need(dref is not None and dref.get('kind') == 'Deployment' and dref.get('name') == Q['target_deployment'] and dref.get('uid') == dep['metadata']['uid'],
         'pod %s is not owned by deployment %s' % (name, Q['target_deployment']))
    return {'pod': name, 'pod_uid': uid, 'replicaset': rsref['name'], 'deployment_uid': dep['metadata']['uid'], 'selector': selector,
            'namespace_uid': ns['metadata']['uid'], 'candidates': len(cand)}


def recheck_crash_pod(bound, tpath):
    """v5 (DEF-026): immediately before qualify, the written config names the bound pod and that pod is still the one
    current candidate (same name AND UID, Ready, not terminating). arena-gate then re-reads it itself (kube.go 184-191)."""
    cfg_pod = json.load(open(tpath))['targets'][Q['target_ref']].get('pod')
    if cfg_pod != bound['pod']:
        raise AssertionError('POD_BIND_REFUSED: name mismatch: the qualify config names pod %r, the bound pod is %r' % (cfg_pod, bound['pod']))
    cur = kget('get', 'pod', bound['pod'], '-n', NS)
    if cur is None or cur['metadata'].get('uid') != bound['pod_uid'] or not pod_ready(cur):
        raise AssertionError('POD_BIND_REFUSED: stale pod: %s (uid %s) is gone, replaced, terminating or not Ready' % (bound['pod'], bound['pod_uid']))
    again = bind_crash_pod()
    if (again['pod'], again['pod_uid'], again['deployment_uid'], again['namespace_uid']) != (bound['pod'], bound['pod_uid'], bound['deployment_uid'], bound['namespace_uid']):
        raise AssertionError('POD_BIND_REFUSED: stale pod: the current candidate is %s (uid %s), the bound pod was %s (uid %s)'
                             % (again['pod'], again['pod_uid'], bound['pod'], bound['pod_uid']))


BAD_DEPLOY = 'F-BAD-DEPLOY'
BD_SCHEMA = 'arena.f6.bad-deploy.v1'
BD_VARIANTS = ('bad-v1',)  # arena/internal/deployvariant registered names (the real validator is the authority)
BD_MAX_REPLICAS = 10
MANAGED = ('app.kubernetes.io/managed-by', 'arena-ctl')
PINNED_REF = re.compile(r'^([a-z0-9][a-z0-9._:/-]*)@sha256:([0-9a-f]{64})$')
PLACEHOLDER_UID = '00000000-0000-0000-0000-000000000000'
BD = None


def bd_need(ok, why):
    if not ok:
        raise AssertionError('BAD_DEPLOY_REFUSED: ' + why)


def bd_pinned(ref, what):
    m = PINNED_REF.match(ref) if isinstance(ref, str) else None
    bd_need(m is not None and ':' not in m.group(1).rsplit('/', 1)[-1], '%s %r is not a pinned <repo>@sha256:<64hex> reference (mutable tags are refused)' % (what, ref))
    return m.group(1), m.group(2)


def bad_deploy_admission():
    """v6 (DEF-010): refuse offline, before anything is deployed, unless the F6 binding is fully evidenced."""
    c = Q.get('bad_deploy')
    bd_need(isinstance(c, dict), 'no bad_deploy section for F-BAD-DEPLOY')
    bd_need(KIND == 'kubernetes' and MODE == 'follow', 'F-BAD-DEPLOY needs the kubernetes kind and the follow probe')
    p = Q['params']
    bd_need(isinstance(p, dict) and set(p) == {'bad_variant', 'restore_on_recover'} and p['restore_on_recover'] == 1
            and isinstance(p['bad_variant'], int) and 1 <= p['bad_variant'] <= 16, 'params must be exactly {bad_variant: 1..16, restore_on_recover: 1}: %r' % (p,))
    n = str(p['bad_variant'])
    good = Q['image_repository'] + '@' + Q['image_digest']
    grepo, gdig = bd_pinned(good, 'good image (candidate runtime image)')
    bad = (c.get('bad_images') or {}).get(n)
    bd_need(bad is not None and set(c.get('bad_images') or {}) == {n}, 'missing variant: bad_images must register exactly bad_variant %s' % n)
    brepo, bdig = bd_pinned(bad, 'bad image')
    bd_need(brepo == grepo and bdig != gdig, 'bad image must be another digest in the candidate repository')
    v = (c.get('variants') or {}).get(n) or {}
    bd_need(set(c.get('variants') or {}) == {n} and v.get('variant') in BD_VARIANTS, 'missing variant: variants must register exactly bad_variant %s with a known deploy variant' % n)
    bd_need(re.match(r'^[0-9a-f]{64}$', v.get('recipe_sha256') or '') is not None, 'recipe_sha256')
    bd_need(v.get('source_revision') == Q['candidate_revision'], 'source_revision %r is not the candidate revision' % v.get('source_revision'))
    mr = c.get('min_replicas')
    bd_need(isinstance(mr, int) and not isinstance(mr, bool) and 1 <= mr <= BD_MAX_REPLICAS, 'min_replicas must be 1..%d' % BD_MAX_REPLICAS)
    iv_raw = open(c['image_verify'], 'rb').read()
    bd_need(hashlib.sha256(iv_raw).hexdigest() == c.get('image_verify_sha256'), 'IMAGE-VERIFY record is not the pinned one')
    iv = json.loads(iv_raw)
    bd_need(iv.get('schema') == 'day8-eng.def010.image-verify.v1' and iv.get('verdict') == 'PASS', 'IMAGE-VERIFY is not a PASS')
    bd_need((iv.get('good_image'), iv.get('bad_image')) == (good, bad), 'digest mismatch: IMAGE-VERIFY proves %s -> %s, the config binds %s -> %s'
            % (iv.get('good_image'), iv.get('bad_image'), good, bad))
    bd_need((iv.get('recipe_sha256'), iv.get('source_revision'), iv.get('variant')) == (v['recipe_sha256'], v['source_revision'], v['variant']),
            'IMAGE-VERIFY recipe/revision/variant differ from the config')
    nv_raw = open(c['nodes_verify'], 'rb').read()
    bd_need(hashlib.sha256(nv_raw).hexdigest() == c.get('nodes_verify_sha256'), 'NODES-VERIFY record is not the pinned one')
    nv = json.loads(nv_raw)
    bd_need(nv.get('schema') == 'day8-eng.def010.nodes-verify.v1' and nv.get('verdict') == 'PASS' and nv.get('image_verify_sha256') == c['image_verify_sha256']
            and nv.get('nodes'), 'NODES-VERIFY is not a PASS for this IMAGE-VERIFY')
    bd_need(all(x['good']['ref'] == good and x['bad']['ref'] == bad for x in nv['nodes'].values()), 'digest mismatch: NODES-VERIFY verified other refs')
    return {'n': n, 'good': good, 'good_digest': gdig, 'bad': bad, 'bad_digest': bdig, 'variant': v['variant'], 'recipe_sha256': v['recipe_sha256'],
            'source_revision': v['source_revision'], 'min_replicas': mr, 'namespace_uid': PLACEHOLDER_UID, 'deployment_uid': PLACEHOLDER_UID,
            'image_verify_sha256': c['image_verify_sha256'], 'nodes_verify_sha256': c['nodes_verify_sha256'], 'nodes': sorted(nv['nodes'])}


def running_digest(image_id):
    """baddeploy.go runningDigest: the digest of a kubelet imageID (sha256:<hex> or <repo>@sha256:<hex>)."""
    m = re.search(r'sha256:([0-9a-f]{64})$', image_id or '')
    return m.group(1) if m else None


def bind_bad_deploy():
    """v6 (DEF-010): the exact live objects the F6 swap will act on (baddeploy.go bdCheckOwnership + applyImageSwapBound
    preconditions, read by the driver). Every refusal is an AssertionError starting BAD_DEPLOY_REFUSED."""
    ns = kget('get', 'namespace', NS)
    nsl = (ns or {}).get('metadata', {}).get('labels') or {}
    bd_need(ns is not None and nsl.get(OWNED) == 'true' and nsl.get(MANAGED[0]) == MANAGED[1] and not ns['metadata'].get('deletionTimestamp')
            and ns['metadata'].get('uid'), 'namespace %s is not a live owned arena-ctl world' % NS)
    dep = kget('get', 'deployment', Q['target_deployment'], '-n', NS)
    dl = (dep or {}).get('metadata', {}).get('labels') or {}
    bd_need(dep is not None and dl.get(OWNED) == 'true' and dl.get(MANAGED[0]) == MANAGED[1] and dl.get('app.kubernetes.io/name') == Q['target_deployment']
            and not dep['metadata'].get('deletionTimestamp') and dep['metadata'].get('uid'), 'deployment %s/%s is missing or not an owned arena-ctl workload' % (NS, Q['target_deployment']))
    sel = dep['spec'].get('selector') or {}
    match = sel.get('matchLabels') or {}
    bd_need(match and not sel.get('matchExpressions'), 'deployment %s has no plain matchLabels selector' % Q['target_deployment'])
    selector = ','.join(sorted('%s=%s' % kv for kv in match.items()))
    container = Q.get('target_container', 'arena-node')
    bd_need({c['name']: c.get('image') for c in dep['spec']['template']['spec']['containers']}.get(container) == BD['good'], 'template image is not the bound good image digest')
    replicas = dep['spec'].get('replicas', 1)
    bd_need(BD['min_replicas'] <= replicas <= BD_MAX_REPLICAS, 'desired replicas %d outside %d..%d' % (replicas, BD['min_replicas'], BD_MAX_REPLICAS))
    pods = [p for p in kj('get', 'pods', '-n', NS, '-l', selector)['items'] if not p['metadata'].get('deletionTimestamp')]
    serving = []
    for p in pods:
        img = {c['name']: c.get('image') for c in p['spec']['containers']}.get(container)
        iid = {c['name']: c.get('imageID') for c in (p.get('status') or {}).get('containerStatuses') or []}.get(container)
        bd_need(pod_ready(p) and img == BD['good'] and running_digest(iid) == BD['good_digest'],
                'pod %s is not Ready on the pinned good digest (image %s, imageID %s)' % (p['metadata']['name'], img, iid))
        serving.append({'pod': p['metadata']['name'], 'uid': p['metadata'].get('uid'), 'image_id': iid})
    bd_need(len(serving) == replicas, 'only %d of %d replicas serve the good digest' % (len(serving), replicas))
    return {'namespace_uid': ns['metadata']['uid'], 'deployment_uid': dep['metadata']['uid'], 'replicas': replicas, 'selector': selector, 'serving': serving}


def recheck_bad_deploy(bound, tpath):
    """v6 (DEF-010): immediately before qualify the written config carries exactly the bound binding and the live
    objects are still the bound ones (same UIDs, template, serving set)."""
    t = json.load(open(tpath))['targets'][Q['target_ref']]
    want = target_spec()
    bd_need(t.get('bad_deploy') == want['bad_deploy'] and t.get('bad_images') == want['bad_images'] and 'pod' not in t,
            'the written qualify config does not carry the bound F6 binding')
    again = bind_bad_deploy()
    bd_need((again['namespace_uid'], again['deployment_uid']) == (bound['namespace_uid'], bound['deployment_uid']),
            'UID mismatch: the namespace/deployment UIDs changed after binding (%s/%s -> %s/%s)'
            % (bound['namespace_uid'], bound['deployment_uid'], again['namespace_uid'], again['deployment_uid']))
    bd_need(again['serving'] == bound['serving'], 'stale serving set: pods changed after binding')


def rollout_evidence(tag, selector, dep_uid):
    """v6 (DEF-010): read-only snapshot of the Deployment's ReplicaSets and pods (dataset evidence)."""
    container = Q.get('target_container', 'arena-node')
    rs = [{'name': r['metadata']['name'], 'uid': r['metadata'].get('uid'), 'created': r['metadata'].get('creationTimestamp'),
           'revision': (r['metadata'].get('annotations') or {}).get('deployment.kubernetes.io/revision'),
           'owner_uid': (controller_ref(r) or {}).get('uid'), 'image': {c['name']: c.get('image') for c in r['spec']['template']['spec']['containers']}.get(container),
           'replicas': r['spec'].get('replicas'), 'ready_replicas': (r.get('status') or {}).get('readyReplicas', 0)}
          for r in kj('get', 'replicasets', '-n', NS, '-l', selector)['items']]
    pods = [{'name': p['metadata']['name'], 'uid': p['metadata'].get('uid'), 'created': p['metadata'].get('creationTimestamp'),
             'terminating': bool(p['metadata'].get('deletionTimestamp')), 'ready': pod_ready(p), 'owner': (controller_ref(p) or {}).get('name'),
             'image': {c['name']: c.get('image') for c in p['spec']['containers']}.get(container),
             'image_id': {c['name']: c.get('imageID') for c in (p.get('status') or {}).get('containerStatuses') or []}.get(container)}
            for p in kj('get', 'pods', '-n', NS, '-l', selector)['items']]
    doc = {'schema': 'day8-eng.def010.rollout-evidence.v1', 'tag': tag, 'at': now(), 'namespace': NS, 'deployment': Q['target_deployment'],
           'deployment_uid': dep_uid, 'replicasets': sorted(rs, key=lambda r: r['name']), 'pods': sorted(pods, key=lambda p: p['name'])}
    p = os.path.join(OUT, 'bad-deploy-rollout-%s.json' % tag)
    with open(p, 'x') as f:
        json.dump(doc, f, indent=2, sort_keys=True)
    step('BAD_DEPLOY_ROLLOUT_EVIDENCE', tag=tag, sha256=sha(p), replicasets=len(rs), pods=len(pods))
    return doc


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
           'targets': {Q['target_ref']: live_target(tgt, pod, probe_url)},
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
follow = None
bound = None
bd_bound = None
try:
    # OUT is created first so the step log (QUAL-STEPS.json) has somewhere to live.
    ROOT = Q['evidence_root']
    ART = os.path.join(OUT, 'world-artifacts')
    fresh_private_dir(OUT, ROOT)
    fresh_private_dir(Q['receipt_dir'], ROOT)
    assert sha(Q['arena_gate']) == Q['arena_gate_sha256'] and sha(Q['arena_ctl']) == Q['arena_ctl_sha256'], 'candidate binary identity'
    assert sha(Q['gatea_tool']) == Q['gatea_tool_sha256'], 'gatea helper identity'
    assert sha(Q['d8lv3_tool']) == Q['d8lv3_tool_sha256'], 'd8lv3 helper identity'
    operator = provider_operator() if Q['provider_opt_in'] else None  # refused here, before anything is deployed
    step('PROVIDER_OPT_IN', required=bool(Q['provider_opt_in']), operator_present=bool(operator))
    if Q['actuator'] == BAD_DEPLOY:  # v6 (DEF-010): refused here, before anything is deployed
        BD = bad_deploy_admission()
        step('BAD_DEPLOY_ADMITTED', **{k: v for k, v in BD.items() if k not in ('namespace_uid', 'deployment_uid')})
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
    if KIND == 'kubernetes' and Q['actuator'] != BAD_DEPLOY:  # v5 (DEF-026): bind the exact crash pod first, so 0/>1 candidates refuse with the binding reason
        bound = bind_crash_pod()
    if Q['actuator'] == BAD_DEPLOY:  # v6 (DEF-010): bind the owned Deployment, its UIDs and its whole serving set
        bd_bound = bind_bad_deploy()
        BD['namespace_uid'], BD['deployment_uid'] = bd_bound['namespace_uid'], bd_bound['deployment_uid']
        step('BAD_DEPLOY_BOUND', **bd_bound)
    pods = [p for p in kj('get', 'pods', '-n', NS, '-l', 'app.kubernetes.io/name=' + Q['target_deployment'])['items'] if p['status'].get('phase') == 'Running']
    if bd_bound is not None:
        pod = None  # v6 (DEF-010): no single pod is the target; the serving set was bound above
    else:
        assert len(pods) == 1, ('target pod', [p['metadata']['name'] for p in pods])
        pod = pods[0]['metadata']['name']
    if bound is not None:
        if pod != bound['pod']:
            raise AssertionError('POD_BIND_REFUSED: name mismatch: the Running pod %r is not the bound pod %r' % (pod, bound['pod']))
        step('POD_BOUND', **bound)
    extra_env = {}
    if MODE == 'pod':
        pf, port = forward('pod/' + pod, '8080')
        probe = 'http://127.0.0.1:%s/work' % port
    elif MODE == 'follow':
        follow = Follow()
        assert follow.ready.wait(20), 'service port-forward did not start'
        probe = 'http://127.0.0.1:%d/work' % follow.port
    else:
        assert re.match(r'^ds-[0-9]{3}$', Q['pg_service']), 'pg_service'
        pf, port = forward('svc/' + Q['pg_service'], '5432')
        d = subprocess.run([Q['d8lv3_tool'], 'pg-dsn', '127.0.0.1', port], capture_output=True, text=True, timeout=30)
        assert d.returncode == 0 and d.stdout.startswith('postgres://'), 'pg dsn'
        extra_env[Q['pg_dsn_env']] = d.stdout.strip()
        probe = ''
    step('PROBE_READY', mode=MODE, probe_url=probe, pod=pod)
    ns_uid = kj('get', 'namespace', NS)['metadata']['uid']
    attempt, tpath = build_and_validate('live', ns_uid, wa['service_deploy_sha'], wa['build_provenance'], pod, probe)
    step('QUALIFY_TARGETS', path=tpath, sha256=sha(tpath), pod=pod, namespace_uid=ns_uid, attempt_id=attempt)
    if bound is not None:
        if ns_uid != bound['namespace_uid']:
            raise AssertionError('POD_BIND_REFUSED: stale pod: namespace UID changed after binding')
        recheck_crash_pod(bound, tpath)
        step('POD_STILL_BOUND', pod=bound['pod'], pod_uid=bound['pod_uid'], config_sha256=sha(tpath))
    if bd_bound is not None:
        bd_need(ns_uid == bd_bound['namespace_uid'], 'UID mismatch: namespace UID changed after binding')
        recheck_bad_deploy(bd_bound, tpath)
        step('BAD_DEPLOY_STILL_BOUND', namespace_uid=bd_bound['namespace_uid'], deployment_uid=bd_bound['deployment_uid'], config_sha256=sha(tpath))
        rollout_evidence('before', bd_bound['selector'], bd_bound['deployment_uid'])
    qenv = dict(os.environ, ARENA_QUALIFY_TARGETS=tpath, ARENA_QUALIFY_KUBE_CONTEXT=Q['kube_context'], ARENA_KUBECTL_CONTEXT=Q['kube_context'], **extra_env)
    if operator:
        qenv[PROVIDER_ENV] = operator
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
    assert receipt.get('actuator_id') == Q['actuator'] and receipt.get('target_ref') == Q['target_ref'] and receipt.get('provider_kind') == KIND, 'receipt names another actuator/target/kind'
    assert {p['name']: p['value'] for p in receipt.get('params', [])} == Q['params'], 'receipt parameters %r are not the configured %r' % (receipt.get('params'), Q['params'])
    b = receipt['binding']
    assert b['build']['executable_sha256'] == Q['arena_gate_sha256'] and b['build']['vcs_revision'] == Q['candidate_revision'] and b['build']['vcs_modified'] is False, \
        'receipt does not bind the candidate build'
    assert b['environment'] == {'kube_context': Q['kube_context'], 'cluster_uid': Q['cluster_uid']}, 'receipt environment'
    if bd_bound is not None:  # v6 (DEF-010): the restore must have put the exact good digest back on every serving pod
        after = rollout_evidence('after', bd_bound['selector'], bd_bound['deployment_uid'])
        live = [p for p in after['pods'] if not p['terminating']]
        bd_need(live and all(p['ready'] and p['image'] == BD['good'] and running_digest(p['image_id']) == BD['good_digest'] for p in live),
                'after qualify the serving set is not wholly back on the pinned good digest')
        again = bind_bad_deploy()
        bd_need(again['deployment_uid'] == bd_bound['deployment_uid'], 'UID mismatch after qualify')
        step('BAD_DEPLOY_RESTORE_VERIFIED', serving=again['serving'])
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
    if follow is not None:
        follow.close()
        step('FOLLOW_FORWARD_STOPPED', starts=follow.starts)
    if deployed:
        code = run([Q['arena_ctl'], 'destroy', NS], 'destroy.log', env=dict(os.environ, ARENA_KUBECTL_CONTEXT=Q['kube_context']), timeout=Q['destroy_timeout_s'])
        step('WORLD_DESTROY_RETURNED', exit=code)
        if code != 0:
            rc = rc or 1
    step('DONE', exit=rc)
sys.exit(rc)
