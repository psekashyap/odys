"""Guard v4 (DEF-010) focused tests: the REAL guard_v4_def010.py module, only its I/O functions substituted (kubectl JSON,
prometheus, pids). Usage: test_guard_v4.py GUARD_V4 GUARD_V3 WORKDIR(new). DIAGNOSTIC/UNQUALIFIED; offline."""
import copy, importlib.util, json, os, subprocess, sys
G4, G3, W = sys.argv[1:4]
os.makedirs(W)
REPO = 'registry.example.invalid/retired-project/arena-dependencies/arena-runtime'
GD = 'sha256:26579359ba953d5d56c4127aae4737d19214c11709ae75bf2bd345d97696cd11'
BD = 'sha256:e94543031ee2c2b07bbe700f153c7c51b05d2ff416a90723461c5e33f1482f73'
GOOD, BAD, OTHER = REPO + '@' + GD, REPO + '@' + BD, REPO + '@sha256:' + 'd' * 64
NS = 'arena-d8c2-test'
ALLOW = {'deployment': 'svc-003', 'container': 'arena-node', 'image_reference': BAD, 'image_digest': BD}
RC = ['arena-node', 'arena-traffic', 'arena-trace-sink']
def cfg(allow, name):
    c = {'step': 'T', 'state_dir': os.path.join(W, name, 'state'), 'namespace': NS, 'kube_context': 'fake', 'kubectl': '/bin/false',
         'prometheus_url': 'http://127.0.0.1:9', 'image_reference': GOOD, 'image_digest': GD, 'runtime_containers': RC, 'min_running_containers': 1,
         'system_namespaces': ['default', 'kube-system'], 'interval_s': 1, 'consecutive': 2, 'heartbeat_stale_s': 45,
         'thresholds': {'ingress_rps_max': 3.0, 'internal_http_rps_max': 300, 'downstream_retry_rps_max': 30, 'queue_depth_max': 500,
                        'cumulative_http_requests_max': 120000, 'trace_max_spans': 400000, 'trace_retained_fraction_max': 0.8, 'wall_clock_s': 1800,
                        'disk_floor_gib': 12, 'mem_available_floor_gib': 4, 'startup_timeout_s': 900, 'abort_wait_s': 600, 'cleanup_wait_s': 600, 'teardown_timeout_s': 600},
         'front_door_service': 'svc-000'}
    if allow is not None:
        c['bad_deploy_allow'] = allow
    os.makedirs(c['state_dir'], exist_ok=True)
    p = os.path.join(W, name + '.json'); json.dump(c, open(p, 'w')); return p
results, fails = [], 0
def case(name, ok, detail=''):
    global fails
    results.append({'case': name, 'pass': bool(ok), 'detail': detail}); fails += 0 if ok else 1
    print(('PASS ' if ok else 'FAIL ') + name, detail if not ok else '')

# ---- A. --check-config (real process) ----
def check(allow, name):
    return subprocess.run([sys.executable, '-I', G4, cfg(allow, name), '--check-config'], capture_output=True, text=True).returncode
case('cfg_exact_v4_allowance_ok', check(ALLOW, 'c0') == 0)
for n, a in [('cfg_v3_form_without_container', {k: v for k, v in ALLOW.items() if k != 'container'}),
             ('cfg_container_arena_traffic', dict(ALLOW, container='arena-traffic')),
             ('cfg_container_unknown', dict(ALLOW, container='sidecar')),
             ('cfg_extra_key', dict(ALLOW, owner_uid='x')),
             ('cfg_digest_equals_candidate', dict(ALLOW, image_reference=GOOD, image_digest=GD)),
             ('cfg_ref_digest_disagree', dict(ALLOW, image_digest='sha256:' + 'd' * 64)),
             ('cfg_mutable_tag', dict(ALLOW, image_reference=REPO + ':bad')),
             ('cfg_tag_and_digest', dict(ALLOW, image_reference=REPO + ':bad@' + BD)),
             ('cfg_other_repo', dict(ALLOW, image_reference='docker.io/x/y@' + BD)),
             ('cfg_bad_deployment_name', dict(ALLOW, deployment='Svc_003')),
             ('cfg_not_a_dict', ['svc-003']), ('cfg_null_values', dict(ALLOW, container=None))]:
    case(n + '_refused', check(a, n) == 2)
case('cfg_no_allowance_ok', check(None, 'cnone') == 0)

# ---- B. live image-identity evaluation (real module, I/O substituted) ----
def load(allow, name):
    p = cfg(allow, name)
    sys.argv = [G4, p]
    spec = importlib.util.spec_from_file_location('g4_' + name, G4)
    m = importlib.util.module_from_spec(spec); spec.loader.exec_module(m)
    return m
def world(pods, deps=None, rss=None):
    deps = [{'metadata': {'name': 'svc-003', 'uid': 'dep-003'}}, {'metadata': {'name': 'svc-004', 'uid': 'dep-004'}}] if deps is None else deps
    rss = [{'metadata': {'name': 'svc-003-a', 'uid': 'rs-003-good', 'namespace': NS, 'ownerReferences': [{'kind': 'Deployment', 'name': 'svc-003', 'uid': 'dep-003', 'controller': True}]}},
           {'metadata': {'name': 'svc-003-b', 'uid': 'rs-003-bad', 'namespace': NS, 'ownerReferences': [{'kind': 'Deployment', 'name': 'svc-003', 'uid': 'dep-003', 'controller': True}]}},
           {'metadata': {'name': 'svc-004-a', 'uid': 'rs-004', 'namespace': NS, 'ownerReferences': [{'kind': 'Deployment', 'name': 'svc-004', 'uid': 'dep-004', 'controller': True}]}}] if rss is None else rss
    return {'namespaces': {'items': [{'metadata': {'name': n}} for n in ('default', 'kube-system', NS)]}, 'pods': {'items': pods},
            'deployments': {'items': deps}, 'replicasets': {'items': rss}}
def pod(name, owner, images, ids=None, labels=None, extra_owner=None):
    refs = [] if owner is None else [{'kind': owner[0], 'name': owner[1], 'uid': owner[2], 'controller': True}]
    if extra_owner: refs.append(extra_owner)
    cts = [{'name': n, 'image': i} for n, i in images.items()]
    ids = ids or {n: (BAD if i == BAD else (OTHER if i == OTHER else GOOD)) for n, i in images.items()}
    st = [{'name': n, 'state': {'running': {}}, 'imageID': ids[n]} for n in images]
    return {'metadata': {'name': name, 'labels': labels or {}, 'ownerReferences': refs}, 'spec': {'containers': cts}, 'status': {'containerStatuses': st}}
def ident(allow, name, w):
    m = load(allow, name)
    m.kj = lambda *a, **k: copy.deepcopy(w[a[1]])
    m.read_pids = lambda: {}
    m.alive = lambda pid: True
    def noprom(q): raise RuntimeError('prometheus not used in this unit test')
    m.prom = noprom
    m.sink_report = lambda: {}
    c, obs, ph = m.evaluate('RUNNING', __import__('time').monotonic(), {})
    return c['image_identity']
GOODPOD = lambda n, rs=('ReplicaSet', 'svc-004-a', 'rs-004'), lab='svc-004': pod(n, rs, {'arena-node': GOOD, 'arena-traffic': GOOD}, labels={'app.kubernetes.io/name': lab})
RS_BAD = ('ReplicaSet', 'svc-003-b', 'rs-003-bad')
def badpod(**kw):
    images = kw.pop('images', {'arena-node': BAD})
    return pod('svc-003-bad', kw.pop('owner', RS_BAD), images, ids=kw.pop('ids', None), labels={'app.kubernetes.io/name': 'svc-003'}, **kw)
scen = [
 ('all_candidate_no_allowance', None, world([GOODPOD('p1')]), False),
 ('all_candidate_with_allowance', ALLOW, world([GOODPOD('p1')]), False),
 ('allowed_chain_arena_node_bad', ALLOW, world([GOODPOD('p1'), badpod()]), False),
 ('allowed_chain_bad_plus_good_traffic', ALLOW, world([badpod(images={'arena-node': BAD, 'arena-traffic': GOOD})]), False),
 ('no_allowance_bad_breaches', None, world([badpod()]), True),
 ('spoofed_label_other_owner', ALLOW, world([pod('spoof', ('ReplicaSet', 'svc-004-a', 'rs-004'), {'arena-node': BAD}, labels={'app.kubernetes.io/name': 'svc-003'})]), True),
 ('wrong_owner_uid_rs_unknown', ALLOW, world([badpod(owner=('ReplicaSet', 'svc-003-b', 'rs-forged'))]), True),
 ('rs_points_to_deployment_with_wrong_uid', ALLOW, world([badpod()], rss=[{'metadata': {'name': 'svc-003-b', 'uid': 'rs-003-bad', 'namespace': NS, 'ownerReferences': [{'kind': 'Deployment', 'name': 'svc-003', 'uid': 'dep-OTHER', 'controller': True}]}}]), True),
 ('rs_owned_by_other_deployment_name', ALLOW, world([badpod()], rss=[{'metadata': {'name': 'svc-003-b', 'uid': 'rs-003-bad', 'namespace': NS, 'ownerReferences': [{'kind': 'Deployment', 'name': 'svc-004', 'uid': 'dep-004', 'controller': True}]}}]), True),
 ('missing_owner_references', ALLOW, world([badpod(owner=None)]), True),
 ('non_controller_owner_only', ALLOW, world([pod('x', None, {'arena-node': BAD}, extra_owner={'kind': 'ReplicaSet', 'name': 'svc-003-b', 'uid': 'rs-003-bad', 'controller': False})]), True),
 ('two_controller_owners_ambiguous', ALLOW, world([badpod(extra_owner={'kind': 'ReplicaSet', 'name': 'svc-003-a', 'uid': 'rs-003-good', 'controller': True})]), True),
 ('pod_owned_directly_by_deployment', ALLOW, world([badpod(owner=('Deployment', 'svc-003', 'dep-003'))]), True),
 ('deployment_missing', ALLOW, world([badpod()], deps=[{'metadata': {'name': 'svc-004', 'uid': 'dep-004'}}]), True),
 ('rs_without_controller', ALLOW, world([badpod()], rss=[{'metadata': {'name': 'svc-003-b', 'uid': 'rs-003-bad', 'namespace': NS, 'ownerReferences': []}}]), True),
 ('unexpected_container_traffic_bad', ALLOW, world([badpod(images={'arena-node': GOOD, 'arena-traffic': BAD})]), True),
 ('unexpected_container_both_bad', ALLOW, world([badpod(images={'arena-node': BAD, 'arena-traffic': BAD})]), True),
 ('allowed_container_unexpected_digest', ALLOW, world([badpod(ids={'arena-node': OTHER})]), True),
 ('allowed_container_running_candidate_digest_under_bad_spec', ALLOW, world([badpod(ids={'arena-node': GOOD})]), True),
 ('allowed_container_third_image', ALLOW, world([badpod(images={'arena-node': OTHER})]), True),
 ('allowed_container_mutable_tag_spec', ALLOW, world([badpod(images={'arena-node': REPO + ':day8-c2-bad'}, ids={'arena-node': BAD})]), True),
 ('other_deployment_pod_bad', ALLOW, world([pod('o', ('ReplicaSet', 'svc-004-a', 'rs-004'), {'arena-node': BAD}, labels={'app.kubernetes.io/name': 'svc-004'})]), True),
]
for i, (name, allow, w, want) in enumerate(scen):
    got, detail = ident(allow, 's%d' % i, w)
    case('ident_' + name + ('_breach' if want else '_ok'), got == want, str(detail)[:160])
# kubernetes API failure -> fail closed
m = load(ALLOW, 'kfail'); m.kj = lambda *a, **k: (_ for _ in ()).throw(RuntimeError('apiserver down')); m.read_pids = lambda: {}; m.alive = lambda p: True
m.prom = lambda q: (_ for _ in ()).throw(RuntimeError('x')); m.sink_report = lambda: {}
c, _, _ = m.evaluate('RUNNING', __import__('time').monotonic(), {}); case('kubernetes_unavailable_breach', c['image_identity'][0] is True)

# ---- C. everything outside the allowance is v3 ----
v3, v4 = open(G3).read().splitlines(), open(G4).read().splitlines()
need = [l for l in v3 if ("T['" in l or 'breach' in l.lower() or 'abort' in l.lower() or 'SIGTERM' in l or 'SIGKILL' in l or 'consecutive' in l) and 'bad_deploy' not in l and 'v3' not in l]
case('thresholds_and_abort_lines_preserved', all(l in v4 for l in need), '%d lines checked' % len(need))
json.dump({'schema': 'day8-c4.guard-v4-tests.v1', 'passed': len(results) - fails, 'total': len(results), 'results': results}, open(os.path.join(W, 'RESULTS.json'), 'w'), indent=1)
print('PASSED %d/%d' % (len(results) - fails, len(results)))
sys.exit(1 if fails else 0)
