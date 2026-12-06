"""FACTORY execution preflight (odys.factory.v2.factory-preflight.v1): read-only verification of a PREPARED plan in the
exact execution identity that will launch it, before any runner GO is written.

It exists because four live attempts (2026-11-11) failed safely, after the GO, on prerequisites the offline gates never
exercised:
  1. conflicting MinIO image selectors       -> minio_env + executor_static_admission (the release's own factory-target runs
                                                the executor's liveworld StaticAdmission under the plan's exact env);
  2. no Docker access for the execution identity / image provenance
                                             -> execution_identity (docker image inspect with the provenance facts the
                                                executor checks, kind kubeconfig + per-node image refs, kubectl cluster UID);
  3. runner process-scan collision           -> process_scan (the staged runner's own pgrep pattern, read from its bytes);
  4. missing evidence roots                  -> evidence_roots (make_dirs is exactly the executor's four roots, absent,
                                                creatable, symlink-free, inside the private 0700 state dir).
Plus the admission-critical requirements: boundary (release/policy/guard binding, staged files, STOP), cluster identity,
node images (S10), writer ownership, STOP latches and host/node resource floors.

Statuses: VERIFIED (checked and holds), REFUSED (checked and does not hold), NOT_VERIFIED (could not be checked). The
overall verdict is VERIFIED only when every check is VERIFIED.

Read-only: it creates no Kubernetes object, deploys no world, injects nothing, consumes no seed, writes no runner GO and
no approval record. Its only subprocesses are read-only: docker image inspect / docker exec ... ctr images ls, kind get
kubeconfig / kind get nodes, kubectl get, pgrep, and the release's factory-target (stdout only). It does not replace the
runner's, guard's or executor's own runtime checks, which still run when the episode starts.
"""
import argparse
import fcntl
import json
import os
import re
import stat
import subprocess
import sys
import time

from . import build_manifest, cluster_capacity, common, launch_prep, safety_policy
from . import store as store_mod

SCHEMA = common.schema('factory-preflight')
VERIFIED, REFUSED, NOT_VERIFIED = 'VERIFIED', 'REFUSED', 'NOT_VERIFIED'
MINIO_CONTRACTS = ('', 'arena.minio-image.v1', 'arena.minio-image.v2')   # liveworld.MinIOImageForContract
OCI_SOURCE = 'https://github.com/psekashyap/odys'      # liveworld.arenaRuntimeSourceRepository
# the world judge: the in-repo judge template with the deployment the world was generated for (cluster_capacity: the
# discovered capacity of the cluster); DEFAULT_AUTHORITY is the template itself, never used for a world
DEFAULT_AUTHORITY = cluster_capacity.TEMPLATE
SCAN_RE = re.compile(r"\[\s*'pgrep'\s*,\s*'-af'\s*,\s*'([^']+)'\s*\]")
TIMEOUT_S = 120


def _check(cid, status, detail, **evidence):
    return dict({'id': cid, 'status': status, 'detail': detail}, **({'evidence': evidence} if evidence else {}))


def _sh(argv, env=None, timeout=TIMEOUT_S):
    try:
        p = subprocess.run(argv, capture_output=True, text=True, env=env, timeout=timeout)
        return p.returncode, p.stdout, p.stderr
    except (OSError, subprocess.TimeoutExpired) as e:
        return 127, '', str(e)


def experiment_process_env(rc):
    """The executor's process environment: the runner execs it with dict(os.environ, **experiment_env)."""
    return dict(os.environ, **(rc.get('experiment_env') or {}))


# ---------------------------------------------------------------- 1. MinIO selectors (mirror of liveworld.minIOImageForDeploy)
def check_minio_env(rc, diagnostic_image):
    env = rc.get('experiment_env') or {}
    contract, diag = env.get('ARENA_MINIO_IMAGE_CONTRACT', ''), env.get('ARENA_DIAGNOSTIC_MINIO_IMAGE', '')
    if contract and diag:
        return _check('minio_env', REFUSED, 'ARENA_MINIO_IMAGE_CONTRACT and ARENA_DIAGNOSTIC_MINIO_IMAGE are both set: the '
                      'executor refuses the deploy (a world has exactly one MinIO image contract)', contract=contract, diagnostic=diag)
    if contract not in MINIO_CONTRACTS:
        return _check('minio_env', REFUSED, 'ARENA_MINIO_IMAGE_CONTRACT=%r is not a MinIO image contract' % contract)
    if diag and diag != diagnostic_image:
        return _check('minio_env', REFUSED, 'ARENA_DIAGNOSTIC_MINIO_IMAGE is not the allowlisted diagnostic image')
    return _check('minio_env', VERIFIED, 'exactly one MinIO image selector (contract %r, diagnostic %s)'
                  % (contract, 'pinned substitute' if diag else 'unset'))


# ---------------------------------------------------------------- 1b. the executor's own static deploy admission
def world_authority(targets_path, out_dir):
    """The judge authority for the world of targets_path: the template with that world's deployment (the cluster capacity
    it was generated for, cluster_capacity.discover)."""
    w = (common.read_json(targets_path).get('episode') or {}).get('world') or {}
    return cluster_capacity.judge_authority({k: w[k] for k in ('cluster_cpu_milli', 'cluster_memory_mib', 'cluster_pods')}, out_dir)


def check_executor_static(rc, run_dir, episode_id, world_bundle_sha256, authority=None, sh=_sh):
    """Runs the staged factory-target (stdout only) under the executor's exact environment: its production judge calls
    liveworld EpisodeSpec.StaticAdmission (deployment-profile resolution incl. the MinIO selection, materialization and
    the deploy plan), the same cluster-free code arena-ctl deploy runs before touching the cluster. authority None: the
    judge authority of the staged world (world_authority)."""
    v2t = os.path.join(run_dir, 'bin', 'factory-target')
    targets = os.path.join(run_dir, 'inputs', 'targets.json')
    if authority is None and os.path.isfile(targets):
        try:
            authority = world_authority(targets, os.path.join(run_dir, 'state'))
        except (OSError, ValueError, KeyError, TypeError) as e:
            return _check('executor_static_admission', NOT_VERIFIED, 'no judge authority for the staged world: %s' % e)
    authority = authority or ''
    if not (os.path.isfile(v2t) and os.path.isfile(targets) and os.path.isfile(authority)):
        return _check('executor_static_admission', NOT_VERIFIED, 'staged factory-target, targets.json or the judge authority is missing')
    code, out, err = sh([v2t, '-authority', authority, '-world', targets, '-episode-id', episode_id], env=experiment_process_env(rc))
    if code != 0:
        return _check('executor_static_admission', NOT_VERIFIED, 'factory-target exited %d: %s' % (code, err.strip()[:300]))
    try:
        o = json.loads(out)
    except ValueError:
        return _check('executor_static_admission', NOT_VERIFIED, 'factory-target output is not JSON')
    ev = {'verdict': o.get('verdict'), 'world_bundle_sha256': o.get('world_bundle_sha256'),
          'materialized_bundle_sha256': o.get('materialized_bundle_sha256'), 'authority_sha256': common.sha256_file(authority)}
    if o.get('verdict') == 'DEPLOY_STATIC_ADMISSION_REFUSED':
        return _check('executor_static_admission', REFUSED, 'the executor refuses the deploy: %s' % o.get('detail'), **ev)
    if not o.get('materialized_bundle_sha256'):
        return _check('executor_static_admission', NOT_VERIFIED, 'the judge stopped before static admission (verdict %s)'
                      % o.get('verdict'), **ev)
    if o.get('world_bundle_sha256') != world_bundle_sha256:
        return _check('executor_static_admission', REFUSED, 'the deployable world is %s, the plan expects %s'
                      % (o.get('world_bundle_sha256'), world_bundle_sha256), **ev)
    return _check('executor_static_admission', VERIFIED, 'executor static deploy admission passes for world %s under the '
                  'plan environment' % world_bundle_sha256[:12], **ev)


# ---------------------------------------------------------------- 2. execution identity (Docker, kind, kubectl, provenance)
def executable_revision(path):
    """(vcs.revision, vcs.modified) from the Go build info embedded in the executable (what `go version -m` prints)."""
    with open(path, 'rb') as f:
        b = f.read()
    rev = re.search(rb'\tvcs\.revision=([0-9a-f]{40})\n', b)
    mod = re.search(rb'\tvcs\.modified=(true|false)\n', b)
    return (rev.group(1).decode() if rev else None), (mod.group(1).decode() if mod else None)


def check_execution_identity(rc, run_dir, environment, sh=_sh):
    env = experiment_process_env(rc)
    image, digest = rc.get('image_reference', ''), rc.get('image_digest', '')
    ctx, cluster = rc.get('kube_context', ''), (rc.get('kube_context') or '')[len('kind-'):]
    out = []
    code, so, se = sh(['docker', 'image', 'inspect', image], env=env)
    if code != 0:
        why = 'no Docker access for this execution identity' if 'permission denied' in (se or '').lower() else 'docker image inspect failed'
        out.append(_check('docker_image_provenance', REFUSED, '%s: %s' % (why, (se or '').strip()[:200]),
                          uid=os.getuid(), groups=sorted(os.getgroups())))
    else:
        try:
            d = json.loads(so)[0]
            labels = (d.get('Config') or {}).get('Labels') or {}
            rev, modified = executable_revision(os.path.join(run_dir, 'bin', 'arena-gate'))
            facts = {'image_id': d.get('Id'), 'repo_digests': d.get('RepoDigests'), 'oci_revision': labels.get('org.opencontainers.image.revision'),
                     'oci_source': labels.get('org.opencontainers.image.source'), 'executable_revision': rev, 'executable_modified': modified}
            why = []
            if d.get('Id') != digest:
                why.append('image ID is not the requested digest')
            if not any(str(x).endswith('@' + digest) for x in d.get('RepoDigests') or ()):
                why.append('the requested digest is absent from RepoDigests')
            if modified != 'false' or not rev:
                why.append('the executable build identity is modified or unavailable')
            if labels.get('org.opencontainers.image.revision') != rev:
                why.append('runtime OCI revision does not match the executable build revision')
            if labels.get('org.opencontainers.image.source') != OCI_SOURCE:
                why.append('runtime OCI source is not the Arena source repository')
            out.append(_check('docker_image_provenance', REFUSED if why else VERIFIED, '; '.join(why) or
                              'Docker reachable; image ID, RepoDigests, OCI revision = executable vcs.revision and OCI source match', **facts))
        except (ValueError, IndexError, KeyError, OSError) as e:
            out.append(_check('docker_image_provenance', NOT_VERIFIED, 'unreadable docker inspect / build info: %s' % e))
    if ctx.startswith('kind-'):
        code, _, se = sh(['kind', 'get', 'kubeconfig', '--name', cluster], env=env)
        code2, nodes, se2 = sh(['kind', 'get', 'nodes', '--name', cluster], env=env)
        if code != 0 or code2 != 0:
            out.append(_check('kind_access', REFUSED, 'kind cannot read cluster %s: %s' % (cluster, (se or se2).strip()[:200])))
        else:
            missing = []
            for n in nodes.split():
                c, imgs, _ = sh(['docker', 'exec', n, 'ctr', '-n', 'k8s.io', 'images', 'ls', '-q'], env=env)
                if c != 0 or image not in imgs.split():
                    missing.append(n)
            out.append(_check('kind_access', REFUSED if missing or not nodes.split() else VERIFIED,
                              ('runtime image reference missing on %s' % missing) if missing else
                              'kind kubeconfig readable; %d nodes hold %s' % (len(nodes.split()), image), nodes=nodes.split()))
    else:
        out.append(_check('kind_access', VERIFIED, 'not a kind context: no kind image preparation'))
    code, uid, se = sh([rc.get('kubectl', 'kubectl'), '--context', ctx, 'get', 'namespace', 'kube-system', '-o',
                        'jsonpath={.metadata.uid}'], env=env)
    want = (environment.get('cluster') or {}).get('uid')
    if code != 0:
        out.append(_check('cluster_identity', NOT_VERIFIED, 'kubectl failed: %s' % se.strip()[:200]))
    else:
        out.append(_check('cluster_identity', VERIFIED if uid.strip() == want else REFUSED, 'kube-system UID %s (plan %s)' % (uid.strip(), want)))
    return out


# ---------------------------------------------------------------- 3. runner process scan
def runner_scan_pattern(run_dir):
    with open(os.path.join(run_dir, 'tools', 'runner.py')) as f:
        m = SCAN_RE.search(f.read())
    return m.group(1) if m else None


def check_process_scan(run_dir, sh=_sh):
    pat = runner_scan_pattern(run_dir)
    if not pat:
        return _check('process_scan', NOT_VERIFIED, 'the staged runner has no recognisable process scan')
    code, so, se = sh(['pgrep', '-af', pat])
    if code not in (0, 1):
        return _check('process_scan', NOT_VERIFIED, 'pgrep failed: %s' % se.strip()[:200])
    hits = [ln for ln in so.splitlines() if ln.strip()]
    if hits:
        return _check('process_scan', REFUSED, 'the runner preflight would refuse: %d process(es) match its scan %r (any command '
                      'line naming them counts, including monitors and log filters)' % (len(hits), pat),
                      processes=[h[:200] for h in hits])
    return _check('process_scan', VERIFIED, 'no process matches the runner scan %r' % pat)


# ---------------------------------------------------------------- 4. evidence roots
def _symlink_free(path):
    """The longest existing prefix of path contains no symlink (the executor's safefs walks from / with O_NOFOLLOW)."""
    cur = os.sep
    for comp in [c for c in os.path.abspath(path).split(os.sep) if c]:
        cur = os.path.join(cur, comp)
        try:
            st = os.lstat(cur)
        except FileNotFoundError:
            return True, None
        if stat.S_ISLNK(st.st_mode):
            return False, cur
        if not stat.S_ISDIR(st.st_mode):
            return False, cur
    return True, None


def check_evidence_roots(rc, run_dir, expected_dirs):
    env = rc.get('experiment_env') or {}
    md = rc.get('make_dirs')
    state = os.path.join(os.path.abspath(run_dir), 'state')
    why = []
    if md != expected_dirs:
        why.append('runner make_dirs %r is not the executor evidence roots %r' % (md, expected_dirs))
    rendered = {k: env.get(k) for k in ('ARENA_WORLD_ARTIFACT_ROOT', 'ARENA_EPISODE_TELEMETRY_ROOT', 'ARENA_EPISODE_LOG_ROOT',
                                        'ARENA_EPISODE_PROOF_ROOT')}
    if sorted(v for v in rendered.values() if v) != sorted(expected_dirs):
        why.append('the executor env roots %r are not the runner make_dirs' % rendered)
    for d in md or []:
        if not (isinstance(d, str) and os.path.isabs(d) and os.path.normpath(d) == d and d.startswith(state + os.sep)):
            why.append('%r is not an absolute normalised path inside %s' % (d, state))
            continue
        if os.path.lexists(d):
            why.append('%s already exists (the runner creates it fresh; an existing path is a reused or conflicting run)' % d)
        ok, bad = _symlink_free(d)
        if not ok:
            why.append('%s: %s is a symlink or not a directory' % (d, bad))
    try:
        st = os.lstat(state)
        if not stat.S_ISDIR(st.st_mode) or st.st_uid != os.getuid() or stat.S_IMODE(st.st_mode) != 0o700:
            why.append('the state dir must be a 0700 directory owned by this identity (mode %s uid %d)' % (oct(stat.S_IMODE(st.st_mode)), st.st_uid))
        elif not os.access(state, os.W_OK | os.X_OK):
            why.append('the state dir is not writable by this identity')
    except OSError as e:
        why.append('state dir: %s' % e)
    return _check('evidence_roots', REFUSED if why else VERIFIED, '; '.join(why) or
                  'the four executor evidence roots are declared, absent, creatable and private', roots=expected_dirs)


# ---------------------------------------------------------------- admission-critical requirements
def check_writer_lock(store_root):
    path = store_mod.paths(store_root)['writer_lock']
    try:
        fd = os.open(path, os.O_RDONLY) if os.path.exists(path) else None
    except OSError as e:
        return _check('writer_lock', NOT_VERIFIED, str(e))
    if fd is None:
        return _check('writer_lock', VERIFIED, 'no writer lock file: no writer')
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        fcntl.flock(fd, fcntl.LOCK_UN)
        return _check('writer_lock', VERIFIED, 'the single-writer lock is free')
    except OSError:
        return _check('writer_lock', REFUSED, 'the single-writer lock is held by another process')
    finally:
        os.close(fd)


def world_requests(run_dir, store_root, planner_mod=None):
    """(requested_memory_mib, requested_cpu_milli) of the plan's world from the committed planner binary already built for
    this source tree (the executor's own liveworld StaticAdmission); (None, None) when it is not available: admit() then
    refuses a world beyond the calibrated range and the CPU bound rests on selection."""
    try:
        from . import planner as planner_mod_default
        pm = planner_mod or planner_mod_default
        world = (common.read_json(os.path.join(run_dir, 'inputs', 'targets.json')).get('episode') or {}).get('world') or {}
        tree, why = pm.planner_identity(world['generator_sha'])   # the release revision the world is generated at
        exe = os.path.join(store_root, 'planner', 'factory-plan-' + tree[:16])
        if why or not os.path.isfile(exe):
            return None, None
        import tempfile
        with tempfile.TemporaryDirectory() as td:
            rec = pm.run_planner(exe, dict(world, seed=0), [int(world['seed'])], td)[int(world['seed'])]
        sa = rec.get('static_admission') or {}
        return sa.get('requested_memory_mib'), sa.get('requested_cpu_milli')
    except Exception:   # noqa: BLE001 - unavailable evidence is never invented
        return None, None


def check_host_capacity(rc, policy, store_root, accept_balloon_risk=False, host=None, requests=(None, None)):
    """Physical-host capacity for this world (host_capacity.admit) and the host gate's instantaneous conditions."""
    from . import host_capacity as hc
    services = int(rc.get('min_running_containers', 2)) - 2   # world-derived: service_count + traffic + trace sink
    try:
        host = host or hc.probe()
        a = hc.admit(services, policy, store_root, host=host, accept_balloon_risk=accept_balloon_risk,
                     requested_memory_mib=requests[0], requested_cpu_milli=requests[1])
    except Exception as e:   # noqa: BLE001 - a capacity check that cannot run never passes
        return _check('host_capacity', NOT_VERIFIED, 'capacity probe failed: %s' % e)
    lim = safety_policy.effective_limits(policy)['limits']
    gate = []
    if host['balloon_now_gib'] * 2 ** 20 > lim.get('host_gate.balloon_kb_max', 0):
        gate.append('memory balloon inflated now (%.2f GiB)' % host['balloon_now_gib'])
    if host['mem_available_gib'] < lim.get('host_gate.mem_available_min_gib', 25):
        gate.append('MemAvailable %.1f GiB below the host-gate floor %s GiB' % (host['mem_available_gib'], lim.get('host_gate.mem_available_min_gib')))
    status = REFUSED if gate else a['status']
    detail = '; '.join(gate) if gate else a['reason']
    return _check('host_capacity', status, detail, services=services, world_projected_gib=a.get('world_projected_gib'),
                  mem_available_gib=round(host['mem_available_gib'], 2), balloon_now_gib=host['balloon_now_gib'],
                  oom_budget_gib=a.get('oom_budget_gib'), completion_budget_gib=a.get('completion_budget_gib'), risk=a.get('risk'))


def check_resources(rc, policy, environment):
    lim = safety_policy.effective_limits(policy)['limits']
    why, ev = [], {}
    try:
        mem = resources_mem_available_gib()
        st = os.statvfs('/')
        disk = st.f_bavail * st.f_frsize / 2 ** 30
        ev.update(mem_available_gib=round(mem, 1), disk_free_gib=round(disk, 1))
        for name, have, key in (('host MemAvailable', mem, 'host_gate.mem_available_min_gib'), ('guard memory floor', mem, 'guard.floors.mem_available_min_gib'),
                                ('host disk', disk, 'host_gate.disk_free_min_gib'), ('guard disk floor', disk, 'guard.floors.disk_free_min_gib')):
            if key in lim and have < lim[key]:
                why.append('%s %.1f GiB < %s GiB' % (name, have, lim[key]))
    except (OSError, ValueError) as e:
        return _check('resource_floors', NOT_VERIFIED, str(e))
    return _check('resource_floors', REFUSED if why else VERIFIED, '; '.join(why) or 'host memory and disk above every policy floor', **ev)


def resources_mem_available_gib():
    with open('/proc/meminfo') as f:
        for ln in f:
            if ln.startswith('MemAvailable:'):
                return int(ln.split()[1]) / 2 ** 20
    raise ValueError('MemAvailable not found')


def check_nodes(rc, sh=_sh):
    env = experiment_process_env(rc)
    code, so, se = sh([rc.get('kubectl', 'kubectl'), '--context', rc.get('kube_context', ''), 'get', 'nodes', '-o', 'json'], env=env)
    if code != 0:
        return _check('nodes_ready', NOT_VERIFIED, 'kubectl get nodes failed: %s' % se.strip()[:200])
    items = json.loads(so).get('items') or []
    ready = [n['metadata']['name'] for n in items if any(c.get('type') == 'Ready' and c.get('status') == 'True'
                                                           for c in (n.get('status') or {}).get('conditions') or [])]
    want = (rc.get('preflight') or {}).get('nodes')
    ok = len(ready) == len(items) == want
    return _check('nodes_ready', VERIFIED if ok else REFUSED, '%d/%d nodes Ready (runner requires %s)' % (len(ready), len(items), want))


def check_namespace_absent(rc, sh=_sh):
    env = experiment_process_env(rc)
    code, so, se = sh([rc.get('kubectl', 'kubectl'), '--context', rc.get('kube_context', ''), 'get', 'namespaces', '-o', 'json'], env=env)
    if code != 0:
        return _check('namespaces', NOT_VERIFIED, 'kubectl get namespaces failed: %s' % se.strip()[:200])
    names = [n['metadata']['name'] for n in json.loads(so).get('items') or []]
    extra = sorted(set(names) - set(rc.get('system_namespaces') or []))
    return _check('namespaces', REFUSED if extra else VERIFIED, ('non-system namespaces exist: %s (one writer, one world; '
                  'the episode namespace must be fresh)' % extra) if extra else 'only the recorded system namespaces exist; %s is absent'
                  % rc.get('namespace'))


# ---------------------------------------------------------------- driver
def run_preflight(plan_path, release, policy, environment, store_root, authority=None, sh=_sh, kubectl=None,
                  accept_balloon_risk=False, host=None):
    """The preflight record. Never raises for a failed check; every check reports VERIFIED / REFUSED / NOT_VERIFIED."""
    from . import factory_episode as fe, family_inputs as fi   # lazy: factory_episode calls this module
    checks = []
    run_dir = os.path.dirname(os.path.abspath(plan_path))
    try:
        plan = common.read_json(plan_path)
        rc = common.read_json(os.path.join(run_dir, 'config', 'RUNNER.json'))
    except (OSError, ValueError) as e:
        return {'schema': SCHEMA, 'verdict': NOT_VERIFIED, 'checks': [_check('plan', NOT_VERIFIED, 'plan unreadable: %s' % e)]}
    bv = launch_prep.verify_boundary(plan_path, release, policy, environment, store_root, stop_paths=[store_mod.paths(store_root)['stop']])
    checks.append(_check('boundary', VERIFIED if bv['verdict'] == 'VERIFIED' else REFUSED,
                         'launch_prep.verify_boundary %s (release, policy/guard binding, staged files, interpreter, STOP latches)' % bv['verdict'],
                         failed=[c for c in bv.get('checks', []) if c['status'] != 'VERIFIED']))
    stops = [p for p in list(plan.get('stop_paths') or []) + [store_mod.paths(store_root)['stop']] if os.path.lexists(p)]
    checks.append(_check('stop_latches', REFUSED if stops else VERIFIED, ('STOP present: %s' % stops) if stops else 'no STOP latch'))
    checks.append(check_writer_lock(store_root))
    if os.path.lexists(os.path.join(run_dir, fe.OPERATOR_GO)) or os.path.lexists(os.path.join(run_dir, 'state', 'RUNNER-LEDGER.jsonl')):
        checks.append(_check('plan_unused', REFUSED, 'this plan already has a runner GO or a runner ledger (a plan runs once)'))
    else:
        checks.append(_check('plan_unused', VERIFIED, 'no runner GO and no runner ledger: the plan is unused'))
    checks.append(check_minio_env(rc, fi.DIAGNOSTIC_MINIO_IMAGE))
    expected = plan.get('expected_episode') or {}
    world = (rc.get('experiment_env') or {}).get('ARENA_FACTORY_EXPECT_WORLD_BUNDLE_SHA256', '')
    checks.append(check_executor_static(rc, run_dir, expected.get('episode_id', ''), world, authority=authority, sh=sh))
    checks += check_execution_identity(rc, run_dir, environment, sh=sh)
    try:
        why = fe.node_image_problems(kubectl or common.Kubectl(environment.get('context'), kubectl=rc.get('kubectl')),
                                     fe.required_node_images(plan))
        checks.append(_check('node_images', REFUSED if why else VERIFIED, '; '.join(why) or 'every Ready node lists the runtime image (S10)'))
    except Exception as e:   # noqa: BLE001 - a check that cannot run is NOT_VERIFIED, never a pass
        checks.append(_check('node_images', NOT_VERIFIED, str(e)[:200]))
    checks.append(check_nodes(rc, sh=sh))
    checks.append(check_namespace_absent(rc, sh=sh))
    checks.append(check_resources(rc, policy, environment))
    checks.append(check_host_capacity(rc, policy, store_root, accept_balloon_risk=accept_balloon_risk, host=host,
                                      requests=world_requests(run_dir, store_root)))
    checks.append(check_evidence_roots(rc, run_dir, fe.evidence_root_dirs(run_dir)))
    checks.append(check_process_scan(run_dir, sh=sh))
    st = [c['status'] for c in checks]
    verdict = REFUSED if REFUSED in st else (NOT_VERIFIED if NOT_VERIFIED in st else VERIFIED)
    return {'schema': SCHEMA, 'verdict': verdict, 'plan_path': os.path.abspath(plan_path), 'plan_sha256': common.sha256_file(plan_path),
            'episode_id': expected.get('episode_id'), 'at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
            'identity': {'uid': os.getuid(), 'gid': os.getgid(), 'groups': sorted(os.getgroups())},
            'checks': checks,
            'limits': ['read-only: it does not run the executor deploy (cluster apply, kind image preparation, capacity '
                       'verification against live pods, MinIO credential provisioning, traffic or fault phases)',
                       'the process scan and every live condition are re-checked by the runner, guard and executor at start; '
                       'a process started after the preflight is caught only by the runner']}


def main(argv=None):
    ap = argparse.ArgumentParser(prog='odys-factory factory-episode preflight')
    ap.add_argument('--store', required=True)
    ap.add_argument('--environment', required=True)
    ap.add_argument('--policy', help='the safety policy file (default: the policy in force)')
    ap.add_argument('--build-manifest', default=build_manifest.paths()['manifest'])
    ap.add_argument('--bin-dir', default=build_manifest.paths()['bin'])
    ap.add_argument('--plan', required=True)
    ap.add_argument('--authority', help='a judge authority (default: the one of the staged world)')
    ap.add_argument('--out')
    a = ap.parse_args(argv)
    release = {'manifest_path': os.path.abspath(a.build_manifest), 'bin_dir': os.path.abspath(a.bin_dir)}
    rec = run_preflight(os.path.abspath(a.plan), release, safety_policy.load(a.policy), common.read_json(a.environment),
                        os.path.abspath(a.store), authority=os.path.abspath(a.authority) if a.authority else None)
    text = json.dumps(rec, indent=1, sort_keys=True, default=str)
    if a.out:
        common.write_once(a.out, rec, mode=0o444)
    print(text)
    return 0 if rec['verdict'] == VERIFIED else 3


if __name__ == '__main__':
    sys.exit(main())
