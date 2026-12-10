"""The one-command Factory (odys.factory.v2.factory-cli.v1).

  odys factory run --family F01 --local-home DIR [--profile P] [--max-attempts N] [--plan-only]
  odys factory run --all --local-home DIR [--profile P]
  odys factory check | status | readiness | scale | streams | report | reconcile

THE OPERATOR SAYS WHAT TO TEST; THE FACTORY DECIDES HOW, SAFELY. Every step is the existing shared path:
  the ODYS-owned cluster (local_lab_context: the cluster this tool created, verified by its ledger and live UID, the
  Factory topology, the runtime image on every node) -> the build of this checkout (build_manifest.verify: the manifest of
  `odys setup` and the installed digests) -> the safety policy in force (safety_policy.load) -> fresh read-only discovery
  -> host gate (balloon, memory, disk, settled) -> the discovered cluster capacity (cluster_capacity) -> deterministic
  world/seed/target selection (planner.py, production judge facts, the regime of --profile) -> spec/targets
  -> factory_episode.prepare (guarded plan) -> preflight (15+ read-only checks incl. physical-host capacity)
  -> factory_episode.run (admission, preflight again, runner GO, guard-first runner, executor) -> sealed evidence
  -> independent verdict -> scorecard.

`run` is the request: there is no separate authorization step, approval record or operator statement. What protects the
cluster and the host is unchanged: owned-cluster verification, the guard and its ceilings, the resource guard, the host
gate, STOP, the writer lock, the seed lock and verified cleanup. --plan-only stops at a fully verified plan.

Retries (--max-attempts, default 1): only after a started attempt ended INVALID or INCONCLUSIVE with cleanup CLEAN, no
STOP, no escalation and no unsafe boundary; each retry consumes a fresh seed (next world under the rule), a fresh episode
id and namespace, and re-runs host gate, discovery, planning and preflight. A VALID episode (whatever the fault effect) is
a result, never retried. Nothing is retried after incomplete cleanup, STOP or a refusal. `--all` runs every offered
scenario once, in order, one episode at a time, and stops at the first unsafe cleanup, STOP or guard safety abort.
"""
import argparse
import getpass
import glob
import grp
import hashlib
import json
import os
import re
import shlex
import stat
import subprocess
import sys
import time
import urllib.request

from . import (admission, build_manifest, campaign as cm, cluster_capacity, common, discovery, factory_episode as fe, host_capacity as hc,
               lab_env, planner, preflight, safety_policy)
from . import store as store_mod
from .evaluator import compound_recovery as cr
from .evaluator import compound_recovery_dc1 as crd
from .rules import f02_gate_evidence, f02_path_a, f02_path_b, f02_screen   # f02_gate_evidence/path_a/path_b: status of sealed evidence only

SCHEMA = common.schema('factory-cli')
# what `run --all` runs, in order: the nine families and the five current compounds (planner.OFFERED)
ALL = planner.OFFERED
COMPOUND_PREFERENCE = planner.OFFERED_COMPOUNDS
# Prometheus of the cluster with index i (`odys up --clusters N`) is port-forwarded to PROM_PORT_BASE + i
PROM_PORT_BASE = 19092
# --mode is passed to the remediation side through this variable; nothing here reads it. --approve-high is never put in the
# environment (only the explicit argument counts): it is recorded in RESULT.json
MODE_ENV = 'ODYS_REMEDIATION_MODE'
# C2: the kubectl and the Go module cache of the Factory host, configurable (--kubectl, --modcache) and verified (tool_paths)
KUBECTL_DEFAULT = '/usr/local/bin/kubectl'
MODCACHE_DEFAULT = '~/factory-work/gomod-build'
MODCACHE_ENV = 'ODYS_GOMOD'               # as build_manifest.ENV_GOMOD: the module cache when the default is not where it lives


class FactoryRefused(RuntimeError):
    pass


def say(msg):
    print(msg, flush=True)


# ---------------------------------------------------------------- execution identity
def ensure_docker(argv):
    """Re-exec once under `sg docker` when this login lacks the docker group the executor needs (attempt 2)."""
    if os.access('/var/run/docker.sock', os.R_OK | os.W_OK) or os.environ.get('ODYS_FACTORY_SG') == '1':
        return
    try:
        members = grp.getgrnam('docker').gr_mem
    except KeyError:
        raise FactoryRefused('Docker is not reachable and there is no docker group on this host')
    if getpass.getuser() not in members:
        raise FactoryRefused('Docker is not reachable and %s is not in the docker group' % getpass.getuser())
    cmd = 'ODYS_FACTORY_SG=1 ' + shlex.join([sys.executable, '-I', '-B', os.path.abspath(sys.argv[0])] + list(argv))
    say('(re-running under the docker group for the executor)')
    os.execvp('sg', ['sg', 'docker', '-c', cmd])


# ---------------------------------------------------------------- the lab context
def tool_paths(kubectl=None, modcache=None):
    """(kubectl, modcache), verified: kubectl an absolute path to an executable regular file, the module cache an absolute
    directory, neither writable by anyone but its owner (root or this user). Defaults: KUBECTL_DEFAULT, $ODYS_GOMOD else MODCACHE_DEFAULT."""
    k = kubectl or KUBECTL_DEFAULT
    m = os.path.expanduser(modcache or os.environ.get(MODCACHE_ENV) or MODCACHE_DEFAULT)
    why = []
    for path, what, want in ((k, 'kubectl', 'file'), (m, 'the module cache', 'dir')):
        if not os.path.isabs(path):
            why.append('%s must be an absolute path (got %r)' % (what, path))
            continue
        real = os.path.realpath(path)
        try:
            st = os.stat(real)
        except OSError:
            st = None
        if want == 'file' and not (st and os.path.isfile(real) and os.access(real, os.X_OK)):
            why.append('%s %s is not an executable regular file' % (what, path))
        elif want == 'dir' and not (st and os.path.isdir(real)):
            why.append('%s %s is not a directory' % (what, path))
        elif st.st_uid not in (0, os.getuid()) or st.st_mode & 0o022:
            why.append('%s %s is writable by others or owned by another user (uid %d, mode %o)' % (what, path, st.st_uid, st.st_mode & 0o777))
    if why:
        raise FactoryRefused('; '.join(why))
    return k, m


def _kubectl(lab):
    return lab.get('kubectl') or KUBECTL_DEFAULT


def _modcache(lab):
    return lab.get('modcache') or os.path.expanduser(os.environ.get(MODCACHE_ENV) or MODCACHE_DEFAULT)


def build_and_policy(build_home=None, policy_path=None):
    """(manifest record, release {manifest_path, bin_dir}, policy path, policy) of this checkout: the build of `odys setup`
    and the safety policy in force (safety_policy.path()). Raises FactoryRefused with a plain reason."""
    rel = build_manifest.release(build_home)
    try:
        man = build_manifest.load(rel['manifest_path'])
    except build_manifest.BuildRefused as e:
        raise FactoryRefused(str(e))
    pp = os.path.abspath(policy_path) if policy_path else safety_policy.path()
    try:
        pol = safety_policy.load(pp)
    except safety_policy.PolicyRefused as e:
        raise FactoryRefused('safety policy %s: %s' % (pp, e))
    return man, rel, pp, pol


def local_lab_context(store_root, home, now=None, tools=None, env=None, lab_cls=None, name=None, kubectl=None, modcache=None,
                      build_home=None, policy_path=None, prom_port=PROM_PORT_BASE):
    """The Factory context of an ODYS-owned cluster of an `odys up` home: the only kind of cluster the Factory runs on. The
    cluster passes the Factory's own verifier (lab_env.Lab.verify: the pinned three-node topology, the runtime image on
    every node, observability, the ledger), the build is this checkout's (build_and_policy), and every episode still gets
    the host gate, the seed lock, the guards and the verified cleanup of run_family. Admitted only when all of these hold:
    this process's user owns the home and its kubeconfig, which no one else can read, and KUBECONFIG is that file; neither
    STOP latch (the home's, the store's) exists; the newest session of the home is in force, is for an odys-local cluster,
    and was issued for the Factory topology with the runtime image of the build; and the cluster that the home's ledger
    recorded is the one there now (MANAGED). Never a cluster of any other name. Raises FactoryRefused with a plain reason."""
    from . import local_env
    now = now or time.time()
    env = os.environ if env is None else env
    try:
        name = local_env._local_name(name or local_env.DEFAULT_NAME)
    except local_env.LocalRefused as e:
        raise FactoryRefused(str(e))
    p = local_env.home_paths(home)
    for path, what, mask in ((p['home'], 'the local home', 0o022), (p['kubeconfig'], 'its kubeconfig', 0o077)):
        try:
            st = os.lstat(path)
        except OSError as e:
            raise FactoryRefused('%s %s: %s (`odys up` creates it)' % (what, path, e))
        if os.path.islink(path) or st.st_uid != os.getuid():
            raise FactoryRefused('%s %s must be owned by this user (uid %d), not a link' % (what, path, os.getuid()))
        if st.st_mode & mask:
            raise FactoryRefused('%s %s must be %s by no one else (mode %o)' % (what, path, 'writable' if mask == 0o022 else 'readable',
                                                                               st.st_mode & 0o777))
    if os.path.realpath(env.get('KUBECONFIG') or '') != os.path.realpath(p['kubeconfig']):
        raise FactoryRefused('KUBECONFIG must be the local home\'s own kubeconfig %s (got %r)' % (p['kubeconfig'], env.get('KUBECONFIG')))
    for stop in (p['stop'], store_mod.paths(store_root)['stop']):
        if os.path.lexists(stop):
            raise FactoryRefused('the STOP latch %s exists: nothing is admitted' % stop)
    try:
        store_mod.ensure(store_root)
    except (store_mod.StoreRefused, OSError) as e:
        raise FactoryRefused(str(e))
    session, session_path = local_env.latest_session(home, name)
    if not session:
        raise FactoryRefused('no local session in %s (`odys up`)' % p['sessions'])
    why = local_env.session_problems(session, name, now)
    if why:
        raise FactoryRefused('the local session %s is not in force: %s' % (session_path, '; '.join(why)))
    if session.get('topology') != local_env.TOPOLOGY_FACTORY or session['cluster'].get('kind_config_sha256') != \
            hashlib.sha256(local_env.factory_kind_config(name, session['limits']).encode()).hexdigest():
        raise FactoryRefused('the local cluster is not the Factory\'s pinned three-node topology (%s): `odys down`, then '
                             '`odys up`' % lab_env.KIND_CONFIG_SRC)
    img = session.get('runtime_image') or {}
    if img.get('repository') != lab_env.RUNTIME_REPOSITORY or not local_env.DIGEST_RE.match(str(img.get('digest') or '')):
        raise FactoryRefused('the local session names no runtime image of %s' % lab_env.RUNTIME_REPOSITORY)
    k, m = tools or tool_paths(kubectl, modcache)
    try:
        lab = (lab_cls or local_env.LocalLab)(home, session, kubectl=k)
    except (local_env.LocalRefused, lab_env.LabRefused) as e:
        raise FactoryRefused('not a local cluster: %s' % e)
    v = lab.verify()
    if v.get('status') != 'VERIFIED':
        raise FactoryRefused('the local cluster does not verify as ODYS-owned and Factory-shaped: %s' % [
            c for c in v['checks'] if c['status'] != 'PASS'])
    cand, rel, pp, pol = build_and_policy(build_home, policy_path)
    built = (cand.get('runtime_image') or {}).get('image_id')
    if built and built != img['digest']:
        raise FactoryRefused('the cluster runs runtime image %s, the build of this checkout is %s: `odys up` again after '
                             '`odys setup`' % (img['digest'][:19], str(built)[:19]))
    return {'store': store_root, 'scope': session, 'scope_path': session_path, 'context': session['cluster']['context'],
            'candidate': cand, 'release': rel, 'policy_path': pp, 'policy': pol, 'lab_verify': v,
            'image_repository': img['repository'], 'image_digest': img['digest'], 'kubectl': k, 'modcache': m,
            'profile': 'LOCAL', 'local_home': p['home'], 'prom_port': int(prom_port)}


def prom_url(lab):
    return 'http://127.0.0.1:%d' % int(lab.get('prom_port') or PROM_PORT_BASE)


def fresh_environment(ctx, out_path, kubectl=KUBECTL_DEFAULT, port=PROM_PORT_BASE):
    """Read-only discovery with a temporary Prometheus port-forward (closed before any runner opens its own)."""
    pf = subprocess.Popen([kubectl, '--context', ctx, '-n', 'arena-observability', 'port-forward', 'svc/arena-prometheus',
                           '%d:9090' % port], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        url = 'http://127.0.0.1:%d' % port
        for _ in range(60):
            try:
                urllib.request.urlopen(url + '/-/ready', timeout=1).read()
                break
            except OSError:
                time.sleep(0.5)
        env = discovery.discover(common.Kubectl(ctx, kubectl=kubectl), prometheus=url, experiment_namespace_regex=r'^arena-ep-')
    finally:
        pf.terminate()
        try:
            pf.wait(10)
        except subprocess.TimeoutExpired:
            pf.kill()
            pf.wait()
    common.write_once(out_path, env, mode=0o444)
    return env


def verify_build_and_policy(lab):
    """The build and the policy, re-verified now (never assumed): build_manifest.verify and safety_policy.problems."""
    rv = build_manifest.verify(lab['release']['manifest_path'], lab['release']['bin_dir'])
    if rv['verdict'] != 'VERIFIED':
        raise FactoryRefused('the build does not verify now (`odys setup`): %s' % [c for c in rv['checks'] if c['status'] != 'VERIFIED'])
    why = safety_policy.problems(lab['policy'])
    if why:
        raise FactoryRefused('the safety policy is not usable: %s' % '; '.join(why))
    return rv


def judge_authority(lab, work):
    """The discovered capacity of the lab cluster (cluster_capacity.discover, the one source) and the world judge authority
    written for it under work/."""
    try:
        cap = cluster_capacity.discover(common.Kubectl(lab['context'], kubectl=_kubectl(lab)))
        return cap, cluster_capacity.judge_authority(cap, work)
    except cluster_capacity.CapacityRefused as e:
        raise FactoryRefused('cluster capacity: %s' % e)


def run_profile(lab):
    """(profile id, regime) of the run (`--profile`, planner.RUN_PROFILES)."""
    try:
        return planner.run_profile(lab.get('run_profile'))
    except planner.PlannerRefused as e:
        raise FactoryRefused(str(e))


# ---------------------------------------------------------------- one episode
def fresh_episode_id(store_root, cid, key, attempt):
    """The first episode id (attempt index >= `attempt`) with no run directory: a plan-only invocation leaves its prepared
    run dir behind, and a later invocation must get a fresh episode, namespace and run dir, never reuse or overwrite it."""
    n = attempt
    while os.path.lexists(os.path.join(store_root, 'runs', cm.episode_id(cid, key, n))):
        n += 1
    return cm.episode_id(cid, key, n)


def plan_episode(lab, family, work, attempt, log=say, environment=None, plan_only=False):
    """Host gate -> discovery -> capacity -> selection -> inputs -> prepare -> preflight. Returns the prepared episode.
    plan_only (`odys run --plan`, which builds no image): F06 (or a compound with it) whose bad-deploy image an executed run
    would build (planner.f06_image_pending) is planned up to the world selection and returned with would_build (WOULD_BUILD);
    its inputs need the verified image, so none are written. An executed run refuses it here, as before."""
    pol = lab['policy']
    ident = lab_identity(lab)
    why = planner.offer_problem(family, lab['store'], ident, bad_image_pending=plan_only)
    if why:
        raise FactoryRefused(why)
    members = planner.COMPOUNDS[family]['members'] if family in planner.COMPOUNDS else (family,)
    bad_image = would_build = None
    if 'F06' in members:
        # the binding written into the inputs is the one judged against this lab's nodes and kube-system UID
        bad_image, fp = planner.f06_problems(lab['store'], nodes_required=True, **ident)
        if fp and not (plan_only and planner.f06_image_pending(fp)):
            raise FactoryRefused('F06 bad deploy (DEF-010): %s' % '; '.join(fp))
        if fp:
            would_build = {'status': 'WOULD_BUILD', 'image': 'bad-deploy (F06)', 'recipe': 'arena/Dockerfile.bad-deploy',
                           'detail': planner.F06_WOULD_BUILD, 'reasons': fp}
            log('F06 bad-deploy image: WOULD_BUILD (%s)' % planner.F06_WOULD_BUILD)
    log('host gate: waiting for a settled host (balloon empty, memory and disk above the policy floors)...')
    g = hc.host_gate(pol, on_wait=lambda why: log('  waiting: %s' % '; '.join(why)))
    if g['status'] != hc.VERIFIED:
        raise FactoryRefused('host gate: %s' % g['reason'])
    log('  %s' % g['reason'])
    os.makedirs(work, mode=0o700, exist_ok=True)
    if environment is None:
        env = fresh_environment(lab['context'], os.path.join(work, 'environment.json'), kubectl=_kubectl(lab),
                                port=int(lab.get('prom_port') or PROM_PORT_BASE))
    else:
        # a suite plans every scenario against ONE discovery record: the campaign plan carries one environment and every
        # spec must bind it (campaign 20261111t180156z: four episodes refused 'the signed spec binds another environment record')
        env = environment
        common.write_once(os.path.join(work, 'environment.json'), env, mode=0o444)
    verify_build_and_policy(lab)
    exe, tree = planner.ensure_planner(lab['store'], lab['candidate']['source']['revision'], _modcache(lab))
    cap, authority = judge_authority(lab, work)
    log('cluster capacity: %d mCPU, %d MiB, %d pods on %d node(s)' % (cap['cluster_cpu_milli'], cap['cluster_memory_mib'],
                                                                      cap['cluster_pods'], len(cap['nodes'])))
    block = planner.world_block(lab['candidate'], lab['image_repository'], lab['image_digest'], authority, regime=run_profile(lab)[1])
    # the seed stream (SEED-STREAM-V1): the selected key is RESERVED for this plan before any input is written; the runner GO
    # consumes it (factory_episode.authorize_runner); a plan refused before its GO releases it
    pin = planner.parse_pin(lab['pin_world']) if lab.get('pin_world') else None
    sel = planner.select(family, exe, block, pol, lab['store'], env['cluster']['uid'], work,
                         lab_identity=ident, reserve=os.path.abspath(work), bad_image_pending=plan_only, pin=pin)
    if sel.get('pinned'):
        log('world pinned by --world %s:%s (not a stream pick)' % (sel['pinned']['campaign_id'], sel['pinned']['key']))
    log('world: %s seed %d -> %s' % (sel['key'], sel['seed'], sel['explanation']))
    for r in sel['rejected'][:5]:
        log('  skipped %s: %s' % (r['key'], r['why']))
    if would_build:
        return {'would_build': would_build, 'selection': sel, 'work': work, 'planner_tree': tree}
    try:
        prepared = _prepare_selected(lab, sel, block, env, work, attempt, bad_image, authority)
    except Exception as e:
        planner.release_seed(lab['store'], sel, 'plan refused before the runner GO: %s' % e)
        raise
    if prepared['preflight']['verdict'] != preflight.VERIFIED:
        planner.release_seed(lab['store'], sel, 'preflight %s before the runner GO' % prepared['preflight']['verdict'])
    return dict(prepared, planner_tree=tree)


def _prepare_selected(lab, sel, block, env, work, attempt, bad_image, authority=None):
    """Inputs -> prepare -> preflight for one selection (plan_episode releases its seed if this refuses)."""
    from . import local_env
    pol = lab['policy']
    inputs = planner.write_inputs(sel, block, env, os.path.join(work, 'inputs'), bad_image=bad_image, store_root=lab['store'],
                                  profile_id=run_profile(lab)[0], build_id=lab['candidate'].get('build_id'))
    ep = fresh_episode_id(lab['store'], sel['campaign_id'], sel['key'], attempt)
    spec, targets = common.read_json(inputs['spec']), inputs['targets']
    allow = planner.bad_deploy_allow(sel, bad_image)
    # the live remediation loop of a local cluster: its lane root (arena-gate refuses a missing one) and the executor's
    # intervention audit, sealed into the experiment env (INTERFACES §5; ARENA_BRAIN_LIVE_DIR, ODYS_INTERVENTION_AUDIT_DIR)
    live = local_env.live_lane_inputs(lab['local_home']) if lab.get('local_home') else {}
    if live:
        os.makedirs(live['brain_live_dir'], mode=0o700, exist_ok=True)
    _, plan = fe.prepare(lab['store'], env, spec, lab['release'], pol, targets, ep, sel['seed'], sel['world_bundle_sha256'],
                         prom_url(lab), os.path.join(lab['store'], 'runs', ep), _kubectl(lab),
                         inputs['min_running_containers'], scenario=inputs['scenario'], prometheus_portforward=fe._portforward(prom_url(lab)),
                         bad_deploy_allow=allow, experiment_options=inputs.get('experiment_options'),
                         experiment_options_sha256=inputs.get('experiment_options_sha256'),
                         extra_stop_paths=[local_env.home_paths(lab['local_home'])['stop']], **live, **cm.gate_kwargs(inputs))
    if plan.get('status') != 'PREPARED':
        raise FactoryRefused('plan refused: %s' % plan.get('reasons'))
    pp = os.path.join(plan['run_dir'], 'PLAN.json')
    pfr = preflight.run_preflight(pp, lab['release'], pol, env, lab['store'], authority=authority)
    pfr['checks'].append(admission_preview(lab, env, spec, pp))
    if pfr['checks'][-1]['status'] != preflight.VERIFIED:
        pfr['verdict'] = preflight.REFUSED
    common.write_once(os.path.join(work, 'PREFLIGHT.json'), pfr, mode=0o444)
    return {'episode_id': ep, 'selection': sel, 'inputs': inputs, 'environment': env, 'plan_path': pp, 'plan_sha256': common.sha256_file(pp),
            'preflight': pfr, 'work': work, 'bad_deploy_allow': allow}


def admission_preview(lab, env, spec, plan_path, admit=None):
    """The FACTORY admission fe.run will apply, evaluated read-only before the run: every blocking cause refuses the plan,
    so a plan-only run never reports a family as ready that admission would refuse. Nothing is written."""
    admit = admit or admission.admit
    try:
        # the F02 gate input exactly as factory_episode.run builds it; every other family gets none
        fam_inputs = None
        if any(s.get('family') == 'F02' for s in spec.get('steps') or []):
            fam_inputs = {'F02': f02_screen.admission_inputs(common.read_json(plan_path))}
        adm = admit(env, _profile(lab), spec, None, mode='FACTORY', safety_policy_record=lab['policy'], safety_store=lab['store'],
                    launch={'plan_path': plan_path, 'release': lab['release'], 'stop_paths': [store_mod.paths(lab['store'])['stop']]},
                    **({'family_inputs': fam_inputs} if fam_inputs else {}))
    except Exception as e:   # noqa: BLE001 -- any failure to evaluate is a refusal (fail closed)
        return {'id': 'factory_admission_preview', 'status': preflight.REFUSED, 'detail': 'admission could not be evaluated: %s' % e}
    md = adm.get('mode_decision') or {}
    bad = list(md.get('blocking_causes') or [])
    if bad or md.get('execution_admission') != 'ADMISSIBLE':
        return {'id': 'factory_admission_preview', 'status': preflight.REFUSED,
                'detail': 'FACTORY admission would refuse: %s' % ('; '.join('%s %s: %s' % (c.get('class'), c.get('check'), c.get('detail'))
                                                                  for c in bad) or md.get('execution_admission'))}
    return {'id': 'factory_admission_preview', 'status': preflight.VERIFIED,
            'detail': 'FACTORY admission has no blocking cause (%d research finding(s) recorded)'
                      % len(md.get('scientific_findings') or [])}


def scorecard(prepared, rec, out_dir, store_root=None):
    """Human-readable and JSON scorecard from the lifecycle record and the sealed stage. A v2 compound's recovery is reported
    from the compound-recovery v1 evaluator and the operator adoption (credited only on PASS AND adoption)."""
    run_dir = os.path.dirname(prepared['plan_path'])
    st = os.path.join(run_dir, 'state')
    j = sorted(glob.glob(os.path.join(st, 'run', 'journal', '*', '*.json')))
    journal = common.read_json(j[0]) if j else {}
    ticks = []
    if os.path.exists(os.path.join(st, 'GUARD-LEDGER.jsonl')):
        ticks = [json.loads(x) for x in open(os.path.join(st, 'GUARD-LEDGER.jsonl'))]
    obs = [((t.get('data') or {}).get('observed') or {}) for t in ticks if t.get('stage') == 'TICK']
    m = lambda k: max([(o.get('metrics') or {}).get(k) or 0 for o in obs] or [None])   # noqa: E731
    er = rec.get('episode_result') or {}
    card = {'schema': SCHEMA + '.scorecard', 'episode_id': prepared['episode_id'], 'family': prepared['selection']['family'],
            'world': {'key': prepared['selection']['key'], 'seed': prepared['selection']['seed'],
                      'services': prepared['selection']['service_count'], 'explanation': prepared['selection']['explanation']},
            'plan_sha256': prepared['plan_sha256'], 'outcome': rec.get('outcome'), 'result': er.get('result'),
            'fault_manifestation': er.get('fault_manifestation'), 'recovery': journal.get('state'),
            'applied_at': journal.get('applied_at'), 'removed_at': journal.get('removed_at'),
            'cleanup': (rec.get('cleanup') or {}).get('status'), 'reasons': er.get('reasons'),
            'guard': {'ticks': len(obs), 'breaching_ticks': sum(1 for t in ticks if t.get('stage') == 'TICK' and (t.get('data') or {}).get('breaching')),
                      'min_mem_available_gib': min([o.get('mem_available_gib') for o in obs if isinstance(o.get('mem_available_gib'), (int, float))] or [None]),
                      'max_ingress_rps': m('ingress_rps'), 'max_internal_rps': m('internal_http_rps')},
            'run_dir': run_dir}
    key = prepared['selection']['family']
    if key in cr.KEYS or key in crd.KEYS:
        ev = cr if key in cr.KEYS else crd   # DC-1 v2: its own extension contract (r2 does not list it)
        c = ev.credit_record(key, rec, store_root, plan_path=prepared['plan_path'])
        card['compound_recovery'] = {'contract_id': ev.CONTRACT['contract_id'], 'contract_sha256': ev.CONTRACT_SHA256,
                                     'verdict': c['evaluation']['verdict'],
                                     'recovery_credited': c['recovery_credited'], 'reason': c['reason'],
                                     'checks': c['evaluation']['checks']}
    common.write_once(os.path.join(out_dir, 'SCORECARD.json'), card, mode=0o444)
    lines = ['# Factory episode %s' % card['episode_id'], '',
             '| | |', '|---|---|',
             '| Family | %s |' % card['family'], '| World | %s, seed %s, %s services |' % (card['world']['key'], card['world']['seed'], card['world']['services']),
             '| Result | **%s** (%s) |' % (card['result'], card['outcome']), '| Fault effect | %s |' % card['fault_manifestation'],
             '| Recovery | %s (applied %s, replacement %s) |' % (card['recovery'], card['applied_at'], card['removed_at']),
             '| Cleanup | %s |' % card['cleanup'],
             '| Guard | %s checks, %s breaching; min MemAvailable %s GiB; max ingress %s rps |' % (
                 card['guard']['ticks'], card['guard']['breaching_ticks'], card['guard']['min_mem_available_gib'], card['guard']['max_ingress_rps']),
             '| Evidence | %s |' % run_dir, '', 'Why this world: %s' % card['world']['explanation'],
             '', 'Reasons: %s' % (card['reasons'] or 'none')]
    if 'compound_recovery' in card:
        cr_ = card['compound_recovery']
        lines += ['', 'Compound recovery (%s): evaluator %s, recovery credited %s: %s' % (
            cr_['contract_id'], cr_['verdict'], 'YES' if cr_['recovery_credited'] else 'NO', cr_['reason'])]
    with open(os.path.join(out_dir, 'SCORECARD.md'), 'x') as f:
        f.write('\n'.join(lines) + '\n')
    return card


def record_run_calibration(lab, prepared, rec, log=say):
    """Calibrate the capacity model from a finished run: only a VALID episode with a non-aborted guard and CLEAN cleanup
    (host_capacity.calibration_ineligible) is used for admission; any other run's measurement is kept as diagnostic
    evidence only (capacity/diagnostic/<episode>.json). The balloon is subtracted via HOST-SAMPLES."""
    run_dir = os.path.dirname(prepared['plan_path'])
    led = os.path.join(run_dir, 'state', 'GUARD-LEDGER.jsonl')
    if not os.path.exists(led):
        return None
    gr = os.path.join(run_dir, 'state', 'GUARD-RESULT.json')
    try:
        guard_outcome = common.read_json(gr).get('outcome') if os.path.exists(gr) else None
    except (OSError, ValueError):
        guard_outcome = None
    hs = os.path.join(run_dir, 'HOST-SAMPLES.jsonl')
    samples = [json.loads(x) for x in open(hs)] if os.path.exists(hs) else None
    try:
        c = hc.derive_from_guard_ledger(led, prepared['selection']['service_count'], 0, prepared['episode_id'],
                                        attribution='measured balloon (HOST-SAMPLES)' if samples else 'UNATTRIBUTED', host_samples=samples)
    except (OSError, ValueError, KeyError) as e:
        log('capacity calibration not recorded: %s' % e)
        return None
    why = hc.calibration_ineligible(rec, guard_outcome)
    if why:
        p = hc.record_diagnostic(lab['store'], c, why)
        log('capacity measurement kept as diagnostic only (%s), not used for admission: %s' % (why, p))
        return None
    c['eligibility'] = {'result': 'VALID_EPISODE', 'guard_outcome': guard_outcome, 'cleanup': 'CLEAN'}
    hc.record_calibration(lab['store'], c)
    log('capacity calibration recorded: world peak %.1f GiB for %d services, %d excursion(s)' % (
        c['world_peak_gib'], c['services'], len(c['excursions'])))
    return c


def retry_reason(rec):
    """(retry_allowed, why) for a started attempt (never for refusals)."""
    cleanup = (rec.get('cleanup') or {}).get('status')
    er = rec.get('episode_result') or {}
    if cleanup != 'CLEAN':
        return False, 'cleanup %s: never retried; verify and clear the residual state first' % cleanup
    if rec.get('outcome') in ('STOPPED', 'INTERRUPTED'):
        return False, 'the episode was %s' % rec.get('outcome')
    abort = cm.guard_safety_abort(rec)
    if abort:
        return False, '%s: terminal for this invocation, never retried' % abort
    if er.get('result') == 'VALID_EPISODE':
        return False, 'a valid episode is a result (effect %s), not a failure to retry' % er.get('fault_manifestation')
    return True, 'factory/infrastructure failure (%s) with clean cleanup' % '; '.join(er.get('reasons') or [er.get('result') or '?'])


def reconcile_seed(store_root, seed, episode_id, reason, log=say):
    """The post-run ledger reconciliation (the runner GO already recorded the consumption). It never masks a completed run:
    a seed-record problem is logged and returned with the run's record, which is kept."""
    try:
        planner.consume_seed(store_root, seed, episode_id, reason)
        return 'OK'
    except planner.PlannerRefused as e:
        log('seed ledger reconciliation problem for %s (seed %s; the run record is kept): %s' % (episode_id, seed, e))
        return 'PROBLEM: %s' % e


def world_access(lab):
    """The executor's RBAC in the episode's world on the lab's local cluster (local_env.WorldRbac: granted once the world
    namespace exists, re-granted when its PostgreSQL pod is replaced, removed and verified at cleanup); None for a context
    without a local home. Under `odys run` it uses the local writer lock the parent holds ($ODYS_LOCAL_WRITER_FD, verified by
    local_env.inherited_writer); a named fd that is not that held lock refuses before anything starts."""
    if not lab.get('local_home') or not (lab.get('scope') or {}).get('cluster'):
        return None
    from . import local_env
    try:
        writer = local_env.writer_from_env(lab['local_home'])
    except local_env.LocalRefused as e:
        raise FactoryRefused('the world RBAC cannot run under the local writer lock: %s' % e)
    return local_env.WorldRbac(lab['local_home'], name=lab['scope']['cluster']['name'], writer=writer)


def run_family(lab, family, max_attempts, root, log=say, plan_only=False, environment=None):
    """Plan and run one scenario (up to max_attempts started attempts). Returns {'family', 'attempts'}."""
    out = {'family': family, 'attempts': []}
    access = None if plan_only else world_access(lab)   # before any seed is reserved: a refusal here starts nothing
    for attempt in range(1, max_attempts + 1):
        work = os.path.join(root, '%s-a%d' % (family.lower(), attempt))
        prepared = plan_episode(lab, family, work, attempt, log=log, environment=environment, plan_only=plan_only)
        if prepared.get('would_build'):            # a plan only: the executed run builds the image first
            sel = prepared['selection']
            out['attempts'].append({'attempt': attempt, 'episode_id': None, 'work': work,
                                    'world': {'key': sel['key'], 'seed': sel['seed']}, 'would_build': prepared['would_build'],
                                    'result': 'PLANNED (--plan-only: not executed)'})
            planner.release_seed(lab['store'], sel, 'plan only')
            log('planned %s on world %s (the bad-deploy image WOULD_BUILD in an executed run)' % (family, sel['key']))
            return out
        bad = [c for c in prepared['preflight']['checks'] if c['status'] != preflight.VERIFIED]
        cap = next((c for c in prepared['preflight']['checks'] if c.get('id') == 'host_capacity'), {})
        balloon = (cap.get('evidence') or {}).get('balloon')     # the admission's balloon measurement (CAMPAIGN.json keeps it)
        a = {'attempt': attempt, 'episode_id': prepared['episode_id'], 'plan_sha256': prepared['plan_sha256'],
             'preflight': prepared['preflight']['verdict'], 'work': work,
             'balloon': dict(balloon, measured_at='admission') if balloon else None}
        out['attempts'].append(a)
        log('plan %s  episode %s  preflight %s' % (prepared['plan_sha256'][:16], prepared['episode_id'], prepared['preflight']['verdict']))
        for c in bad:
            log('  %s %s: %s' % (c['status'], c['id'], c['detail'][:200]))
        if bad:
            a['result'] = 'REFUSED'
            return out
        if plan_only:
            a['result'] = 'PLANNED (--plan-only: not executed)'
            planner.release_seed(lab['store'], prepared['selection'], 'plan only')
            return out
        log('running (STOP: touch %s)' % store_mod.paths(lab['store'])['stop'])
        spec = common.read_json(prepared['inputs']['spec'])
        try:
            rec = fe.run(lab['store'], prepared['environment'], _profile(lab), spec,
                         lab['release'], lab['policy'], prepared['plan_path'],
                         os.path.join(lab['store'], 'runs', prepared['episode_id'] + '-lifecycle'),
                         **({'world_access': access} if access else {}))
        except fe.FactoryEpisodeRefused as e:
            a['result'] = 'REFUSED'
            a['reason'] = str(e)
            log('refused before start: %s' % e)
            if not os.path.lexists(os.path.join(os.path.dirname(prepared['plan_path']), fe.OPERATOR_GO)):
                planner.release_seed(lab['store'], prepared['selection'], 'refused before the runner GO: %s' % e)
            return out
        finally:
            if os.path.lexists(os.path.join(os.path.dirname(prepared['plan_path']), fe.OPERATOR_GO)):
                a['seed_reconciliation'] = reconcile_seed(lab['store'], prepared['selection']['seed'], prepared['episode_id'],
                                                          'runner started', log)
        card = scorecard(prepared, rec, work, store_root=lab['store'])
        record_run_calibration(lab, prepared, rec, log=log)
        a.update(result=card['result'], effect=card['fault_manifestation'], cleanup=card['cleanup'], scorecard=os.path.join(work, 'SCORECARD.md'))
        log('result %s, effect %s, cleanup %s  (scorecard %s)' % (card['result'], card['fault_manifestation'], card['cleanup'], a['scorecard']))
        ok, why = retry_reason(rec)
        a['retry'] = {'allowed': ok, 'why': why}
        if not ok or attempt == max_attempts:
            return out
        log('retrying with a fresh world and episode: %s' % why)
    return out


def _profile(lab=None):
    """The scenario profile of the run (`--profile`, planner.RUN_PROFILES; default small-sparse)."""
    from . import profile as prof
    return prof.builtin_profiles()[planner.run_profile((lab or {}).get('run_profile'))[0]]


def run_all(lab, root, log=say, plan_only=False, scenarios=None):
    """Every offered scenario (ALL), once each, in order, one episode at a time, against one discovery record. Stops at the
    first started episode whose cleanup is not CLEAN, at STOP and at a guard safety abort; a scenario refused before it
    started is recorded and the next one is planned."""
    out = {'status': 'COMPLETE', 'scenarios': []}
    env = None
    for f in scenarios or ALL:
        if os.path.lexists(store_mod.paths(lab['store'])['stop']):
            out.update(status='STOPPED', stop_reason='STOP latch present')
            break
        log('== %s' % f)
        try:
            if env is None:
                os.makedirs(root, mode=0o700, exist_ok=True)
                env = fresh_environment(lab['context'], os.path.join(root, 'environment.json'), kubectl=_kubectl(lab),
                                        port=int(lab.get('prom_port') or PROM_PORT_BASE))
            r = run_family(lab, f, 1, root, log=log, plan_only=plan_only, environment=env)
        except (FactoryRefused, planner.PlannerRefused) as e:
            log('  refused: %s' % e)
            out['scenarios'].append({'family': f, 'result': 'REFUSED', 'reason': str(e)})
            continue
        last = (r.get('attempts') or [{}])[-1]
        out['scenarios'].append(dict(r, result=last.get('result')))
        if last.get('cleanup') not in (None, 'CLEAN'):
            out.update(status='STOPPED', stop_reason='%s cleanup %s' % (f, last.get('cleanup')))
            break
        if (last.get('retry') or {}).get('why', '').startswith(('GUARD', 'guard')):
            out.update(status='STOPPED', stop_reason='%s: %s' % (f, last['retry']['why']))
            break
    return out


def scale_report(lab, root, log=say):
    """Read-only scale ladder (planner.scale_ladder): SCALE-LADDER.json and .md under the run root. Deploys nothing."""
    exe, _ = planner.ensure_planner(lab['store'], lab['candidate']['source']['revision'], _modcache(lab))
    _, authority = judge_authority(lab, root)
    block = planner.world_block(lab['candidate'], lab['image_repository'], lab['image_digest'], authority, regime=run_profile(lab)[1])
    uid = lab_env_uid(lab)
    # judge against the settled host, exactly as a run does: a transient balloon excursion is not the host's capacity
    log('host gate: waiting for a settled host (balloon empty, memory and disk above the policy floors)...')
    g = hc.host_gate(lab['policy'], on_wait=lambda why: log('  waiting: %s' % '; '.join(why)))
    if g['status'] != hc.VERIFIED:
        raise FactoryRefused('host gate: %s' % g['reason'])
    lad = planner.scale_ladder(exe, block, lab['policy'], lab['store'], uid, os.path.join(root, 'ladder'), host=hc.probe())
    lad['host_gate'] = {'status': g['status'], 'reason': g['reason']}
    common.write_once(os.path.join(root, 'SCALE-LADDER.json'), lad, mode=0o444)
    lines = ['# Scale ladder (%s)' % time.strftime('%Y-%m-%dT%H:%MZ', time.gmtime()),
             '', '| Regime | Worlds | Fit | Largest fitting | Binding limits |', '|---|---|---|---|---|']
    for r in lad['rungs']:
        lines.append('| %s | %d | %d | %s | %s |' % (r['regime'], len(r['worlds']), r['fits'], r['largest_fitting_services'] or '-',
                     ', '.join('%s %d' % kv for kv in sorted(r['binding_counts'].items(), key=lambda kv: -kv[1]))))
    with open(os.path.join(root, 'SCALE-LADDER.md'), 'w') as f:
        f.write('\n'.join(lines) + '\n')
    for ln in lines[4:]:
        log(ln)
    log('largest fitting world: %d services; ladder: %s' % (lad['largest_fitting_services'], os.path.join(root, 'SCALE-LADDER.md')))
    return 0


def lab_env_uid(lab, kubectl=None):
    """The lab cluster's kube-system UID (read-only), the seed-domain key of every candidate list."""
    kubectl = kubectl or _kubectl(lab)
    p = subprocess.run([kubectl, '--context', lab['context'], 'get', 'namespace', 'kube-system', '-o', 'jsonpath={.metadata.uid}'],
                       capture_output=True, text=True, timeout=60)
    if p.returncode != 0 or not p.stdout.strip():
        raise FactoryRefused('cluster identity unavailable: %s' % (p.stderr or '')[-200:])
    return p.stdout.strip()


def lab_identity(lab, kubectl=None):
    """The values the F06 records must match: the pinned runtime image, the release revision, the lab's node names and its
    kube-system UID (None when unreadable: planner.f06_problems then refuses F06)."""
    kubectl = kubectl or _kubectl(lab)
    nodes = None
    try:
        p = subprocess.run([kubectl, '--context', lab['context'], 'get', 'nodes', '-o', 'jsonpath={.items[*].metadata.name}'],
                           capture_output=True, text=True, timeout=60)
        nodes = p.stdout.split() if p.returncode == 0 and p.stdout.strip() else None
    except (OSError, subprocess.SubprocessError):
        nodes = None
    try:
        cluster_uid = lab_env_uid(lab, kubectl)
    except (FactoryRefused, OSError, subprocess.SubprocessError):
        cluster_uid = None
    return {'runtime_image': '%s@%s' % (lab['image_repository'], lab['image_digest']),
            'revision': lab['candidate']['source']['revision'], 'nodes': nodes, 'cluster_uid': cluster_uid}


def readiness_report(lab, root, log=say):
    """Read-only: every offered scenario through the published rule in preview mode (refused ones included), with what
    governs it. Nothing executable is written: preview selections are refused by write_inputs."""
    exe, _ = planner.ensure_planner(lab['store'], lab['candidate']['source']['revision'], _modcache(lab))
    _, authority = judge_authority(lab, root)
    block = planner.world_block(lab['candidate'], lab['image_repository'], lab['image_digest'], authority, regime=run_profile(lab)[1])
    uid, ident = lab_env_uid(lab), lab_identity(lab)
    log('host gate: waiting for a settled host (balloon empty, memory and disk above the policy floors)...')
    g = hc.host_gate(lab['policy'], on_wait=lambda why: log('  waiting: %s' % '; '.join(why)))
    if g['status'] != hc.VERIFIED:
        raise FactoryRefused('host gate: %s' % g['reason'])
    host = hc.probe()
    out = {'schema': SCHEMA + '.readiness', 'host': host, 'scenarios': {}}
    for f in ALL:
        wd = os.path.join(root, 'readiness', f.lower())
        os.makedirs(wd, mode=0o700, exist_ok=True)
        gov = planner.offer_problem(f, lab['store'], ident)
        try:
            sel = planner.select(f, exe, block, lab['policy'], lab['store'], uid, wd, host=host, preview=True, lab_identity=ident)
            c = sel['choice']
            tgt = [(m, x['fact']['service'], x['fact'].get('slot')) for m, x in zip(c['compound']['members'], c['members'])] \
                if 'compound' in c else [(f, c['fact']['service'], c['fact'].get('slot'))]
            r = {'world': sel['key'], 'seed': sel['seed'], 'services': sel['service_count'], 'targets': tgt,
                 'params': c['params'], 'front_door_rps': c['front_door_rps'], 'traffic': c.get('traffic'),
                 'projected_gib': (c.get('capacity') or {}).get('world_projected_gib'), 'explanation': sel['explanation'],
                 'world_overrides': c.get('world_overrides')}
        except planner.PlannerRefused as e:
            r = {'world': None, 'refused': str(e)}
        r['governed_by'] = gov or 'offered'
        r['engineering_ready'] = bool(r.get('world')) and not gov
        out['scenarios'][f] = r
        log('%-5s %-9s %s' % (f, 'READY' if r['engineering_ready'] else ('HELD' if gov else 'NO-WORLD'),
                              (r.get('explanation') or r.get('refused') or '')[:150]))
        if gov:
            log('      governed: %s' % gov[:230])
    common.write_once(os.path.join(root, 'READINESS.json'), out, mode=0o444)
    log('readiness: %s' % os.path.join(root, 'READINESS.json'))
    return 0


# ---------------------------------------------------------------- post-incident cleanup reconciliation (read-only)
def _pid_alive(pid):
    try:
        os.kill(int(pid), 0)
        return True
    except (OSError, ValueError, TypeError):
        return False


def reconcile_escalation(lab, escalation_path, kubectl=None, now=None):
    """Independently re-verify a cleanup ESCALATION, read-only, and record the result in a SEPARATE write-once file
    <store>/reconciliations/<episode>-<UTC>.json. It never edits the escalation, the episode, its lifecycle verdict or the
    campaign status: the original CLEANUP_UNKNOWN stays the episode's classification; this record only states what was
    verified afterwards. RECONCILED_CLEAN needs every check, else NOT_RECONCILED."""
    kubectl = kubectl or _kubectl(lab)
    esc = common.read_json(escalation_path)
    run_dir = os.path.dirname(os.path.abspath(escalation_path))
    ns = esc['namespace']
    checks = []

    def chk(cid, ok, detail):
        checks.append({'id': cid, 'status': 'VERIFIED' if ok else 'NOT_VERIFIED', 'detail': detail})
    st = os.path.join(run_dir, 'state')
    try:
        gr = common.read_json(os.path.join(st, 'GUARD-RESULT.json'))
    except (OSError, ValueError):
        gr = {}
    led = []
    try:
        led = [json.loads(x) for x in open(os.path.join(st, 'GUARD-LEDGER.jsonl'))]
    except (OSError, ValueError):
        pass
    cv = [r for r in led if r.get('stage') == 'CLEANUP_VERIFIED' and (r.get('data') or {}).get('namespace') == ns
          and (r.get('data') or {}).get('present') is False]
    chk('guard_cleanup', gr.get('cleanup_verified') is True and gr.get('namespace') == ns and bool(cv),
        'guard result cleanup_verified=%s outcome=%s; ledger CLEANUP_VERIFIED present=false at %s' % (
            gr.get('cleanup_verified'), gr.get('outcome'), cv[0]['at'] if cv else None))

    def kube(*a):
        p = subprocess.run([kubectl, '--context', lab['context']] + list(a), capture_output=True, text=True, timeout=120)
        return p.returncode, p.stdout, p.stderr
    rc, out, err = kube('get', 'namespace', ns, '-o', 'name')
    chk('namespace_absent_now', rc != 0 and 'NotFound' in err, 'kubectl get namespace %s: %s' % (ns, (err or out).strip()[:160]))
    rc, out, err = kube('get', 'namespaces', '-o', 'name')
    eps = [x for x in out.split() if x.startswith('namespace/arena-ep-')]
    chk('no_episode_namespaces', rc == 0 and not eps, 'episode namespaces now: %s' % (eps or 'none'))
    rc, out, err = kube('get', 'pods', '-A', '-l', 'arena.aiops/owned=true', '-o', 'name')
    chk('no_owned_pods', rc == 0 and not out.strip(), 'arena-owned pods: %s' % (out.split() or 'none'))
    rc, out, err = kube('get', 'pv', '-o', 'name')
    chk('no_persistent_volumes', rc == 0 and not out.strip(), 'persistent volumes: %s' % (out.split() or 'none'))
    try:
        pids = common.read_json(os.path.join(st, 'PIDS.json'))
    except (OSError, ValueError):
        pids = {}
    alive = {k: v for k, v in pids.items() if _pid_alive(v)}
    chk('no_episode_processes', bool(pids) and not alive, 'recorded pids %s; alive now: %s' % (pids, alive or 'none'))
    chk('no_descendants_recorded', not esc.get('stopped_descendants') and not esc.get('surviving_descendants'),
        'escalation stopped=%s surviving=%s' % (esc.get('stopped_descendants'), esc.get('surviving_descendants')))
    verdict = 'RECONCILED_CLEAN' if all(c['status'] == 'VERIFIED' for c in checks) else 'NOT_RECONCILED'
    at = now or time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())
    rec = {'schema': SCHEMA + '.cleanup-reconciliation', 'escalation': os.path.abspath(escalation_path),
           'escalation_sha256': common.sha256_file(escalation_path), 'namespace': ns, 'original_status': esc.get('status'),
           'missing_evidence': [k for k in ('runner_namespace_present_after',) if esc.get(k) is None],
           'checks': checks, 'verdict': verdict, 'at': at,
           'note': 'post-incident, read-only verification; the episode keeps its original %s lifecycle classification and the '
                   'campaign its status; nothing was deleted or edited' % esc.get('status')}
    d = os.path.join(lab['store'], 'reconciliations')
    os.makedirs(d, mode=0o700, exist_ok=True)
    out_path = os.path.join(d, '%s-%s.json' % (ns.replace('arena-', ''), at.replace(':', '')))
    common.write_once(out_path, rec, mode=0o444)
    return rec, out_path


# ---------------------------------------------------------------- family status (read-only)
STATUS_FAMILIES = ('F01', 'F02', 'F03', 'F04', 'F05', 'F06', 'F07', 'F08', 'F09')
QUALIFY_REQUIREMENTS = (
    'QUALIFIED is never set by FACTORY. It needs the QUALIFY path: a frozen prospective contract for the family (minimum '
    'effect, alpha, power and family-wise error, acceptance criteria fixed before data), the planned number of independent '
    'fresh worlds and seeds that power requires, Gate-A calibration where the family uses it, the evaluator\'s sealed '
    'verdicts on every case, and independent review. FACTORY episodes are NOT_TRAINABLE (FACTORY_NOT_QUALIFIED).')


_EXPERIMENT_ID = re.compile(r'^odys-factory-[0-9a-f]{8}-(?P<s>[a-z0-9]+(?:-[0-9]+(?:v[0-9]+)?)?)-(?P=s)-[0-9]+$')


def scenario_identity(rec):
    """The scenario a lifecycle record ran: the family or compound key its Factory spec names (planner.experiment_id:
    odys-factory-<uid8>-<key>-<key>-<n>); for a single-step record without that id, None (its family is its identity);
    'UNKNOWN' for a multi-step record whose compound identity cannot be established."""
    m = _EXPERIMENT_ID.match(str(rec.get('experiment_id') or ''))
    s = m.group('s').upper() if m else None
    if s == f02_path_b.KEY_FAMILY:
        return f02_path_b.SCENARIO_IDENTITY   # V2-F02:E2v8/v1: a distinct contract, never ordinary F02 E2
    if s == f02_path_a.KEY_FAMILY:
        return f02_path_a.SCENARIO_IDENTITY   # V2-F02:E2/v1: ordinary F02 E2, credited only with a verified gate (family_status)
    k = planner.compound_key(s)   # versioned compound keys (IC-2v2 ...) are their own key family (ic-2v2.N)
    if k:
        return k
    return 'UNKNOWN' if len(rec.get('steps') or []) > 1 else None


def _seal_ok(state_dir):
    """True when every entry of the stage SHA256SUMS hashes to its file now (immutability re-check)."""
    p = os.path.join(state_dir, 'SHA256SUMS')
    if not os.path.isfile(p):
        return False
    for ln in open(p):
        if not ln.strip():
            continue
        h, name = ln.split(None, 1)
        f = os.path.join(state_dir, name.strip().lstrip('*'))
        if not os.path.isfile(f) or common.sha256_file(f) != h:
            return False
    return True


def _archive_ok(state_dir):
    for a in glob.glob(os.path.join(state_dir, 'run', 'archive', 'episodes', '*', 'archive.sha256')):
        want = open(a).read().split()[0]
        if common.sha256_file(os.path.join(os.path.dirname(a), 'archive.tar.zst')) != want:
            return False
        return True
    return False


def family_status(store_root, families=STATUS_FAMILIES + COMPOUND_PREFERENCE):
    """ENGINEERING_READY / LIVE_VERIFIED / QUALIFIED per family, from store evidence only."""
    runs = []
    for lc in glob.glob(os.path.join(store_root, 'runs', '*-lifecycle', 'EPISODE.json')) + \
            glob.glob(os.path.join(store_root, 'factory', '*', 'campaign', 'episodes', '*', '*', 'lifecycle', 'EPISODE.json')):
        try:
            rec = common.read_json(lc)
        except (OSError, ValueError):
            continue
        ldir = os.path.dirname(lc)
        rd = ldir[:-len('-lifecycle')] if ldir.endswith('-lifecycle') else os.path.join(os.path.dirname(ldir), 'run')
        er, v = rec.get('episode_result') or {}, rec.get('verdict') or {}
        fams = sorted({st.get('family') for st in rec.get('steps') or []})
        runs.append({'families': fams, 'scenario': scenario_identity(rec), 'episode_id': v.get('episode_id') or os.path.basename(rd), 'result': er.get('result'),
                     'effect': er.get('fault_manifestation'), 'cleanup': (rec.get('cleanup') or {}).get('status'),
                     'guard': v.get('guard_outcome'), 'recovery': v.get('recovery'), 'state_dir': os.path.join(rd, 'state'),
                     'record': rec})
    out = {}
    for f in families:
        offer = planner.offer_problem(f, store_root)
        plans = sorted(glob.glob(os.path.join(store_root, 'factory', '*', f.lower() + '-a[0-9]*', 'PREFLIGHT.json')) +
                       glob.glob(os.path.join(store_root, 'factory', '*', f.lower(), 'PREFLIGHT.json')))
        last = common.read_json(plans[-1]).get('verdict') if plans else None
        ready = offer is None and last == preflight.VERIFIED
        live = []
        want = sorted(planner.COMPOUNDS[f]['members']) if f in planner.COMPOUNDS else [f]
        manifest_only, v8, recovery_eval, gate_eval = [], [], {}, {}
        for r in runs:
            # exact identity: a compound is credited only to the scenario its own spec names (IC-2 and DC-2 share members);
            # a single-family run is its family; an unknown compound identity is never credited
            if f in planner.COMPOUNDS:
                if r['scenario'] != f:
                    continue
            elif f == 'F02':
                # F02 family coverage only from V2-F02:E2/v1 on a gate release with a VERIFIED gate (rules/f02_gate_evidence.gate_evidence);
                # V2-F02:E2v8/v1 runs are their own contract (f02_path_b.NON_COMPARABLE_WITH): never credited as F02 E2
                if r['families'] == want and r['scenario'] == f02_path_b.SCENARIO_IDENTITY:
                    v8.append(r['episode_id'])
                if r['families'] != want or r['scenario'] != f02_path_a.SCENARIO_IDENTITY:
                    continue
                g, gw = f02_gate_evidence.gate_evidence(os.path.dirname(r['state_dir']), r['episode_id'])
                gate_eval[r['episode_id']] = {'verified': not gw, 'problems': gw}
                if gw:
                    continue   # never credited (the problems are reported in gate_verification)
            elif r['families'] != want or r['scenario'] not in (f, None):
                continue
            if (r['result'], r['effect'], r['cleanup']) == ('VALID_EPISODE', 'OBSERVED', 'CLEAN') and r['guard'] != 'ABORTED' \
                    and _seal_ok(r['state_dir']) and _archive_ok(r['state_dir']):
                if f in cr.KEYS:
                    # v2 compounds: recovery only through the compound-recovery evaluator's own PASS, never through the
                    # bare executor criterion
                    c = cr.credit_record(f, r['record'], store_root, r['state_dir'])
                    recovery_eval[r['episode_id']] = {'verdict': c['evaluation']['verdict'],
                                                      'recovery_credited': c['recovery_credited'], 'reason': c['reason']}
                    # on top of (never instead of) the independent aggregate recovery, as classify does
                    credited = r['recovery'] == 'RECOVERED' and c['recovery_credited'] is True
                    (live if credited else manifest_only).append(r['episode_id'])
                    continue
                if f == f02_path_a.DC1_KEY:
                    # DC-1 v2: r2 does not list it; recovery only through the DC-1 v2 extension's own PASS
                    # (evaluator/compound_recovery_dc1.py), on top of the independent aggregate recovery
                    c = crd.credit_record(f, r['record'], store_root, r['state_dir'])
                    recovery_eval[r['episode_id']] = {'verdict': c['evaluation']['verdict'],
                                                      'recovery_credited': c['recovery_credited'], 'reason': c['reason']}
                    credited = r['recovery'] == 'RECOVERED' and c['recovery_credited'] is True
                    (live if credited else manifest_only).append(r['episode_id'])
                    continue
                # full-recovery LIVE_VERIFIED needs the independent aggregate recovery as well
                (live if r['recovery'] == 'RECOVERED' else manifest_only).append(r['episode_id'])
        out[f] = {'ENGINEERING_READY': 'YES' if ready else 'NO', 'engineering_detail': offer or ('latest plan preflight %s' % last),
                  'LIVE_VERIFIED': 'YES' if live else 'NO', 'live_episodes': sorted(live),
                  'manifestation_only_episodes': sorted(manifest_only),
                  'QUALIFIED': 'NO', 'qualification': QUALIFY_REQUIREMENTS,
                  'v1_state': (families_mod().FAMILIES.get(f) or {}).get('v1', {}).get('state'),
                  'scenario_id': planner.COMPOUNDS[f]['id'] if f in planner.COMPOUNDS else None}
        if f in cr.KEYS:
            out[f]['compound_recovery'] = {'contract_id': cr.CONTRACT['contract_id'], 'contract_sha256': cr.CONTRACT_SHA256,
                                           'episodes': recovery_eval}
        if f == f02_path_a.DC1_KEY:
            # review 1 NIT-7: say so when the extension credits (the bound Path A note is superseded, never edited)
            out[f]['recovery_credit'] = crd.recovery_credit_text(live)
            out[f]['compound_recovery'] = {'contract_id': crd.CONTRACT['contract_id'], 'contract_sha256': crd.CONTRACT_SHA256,
                                           'contract_revision': crd.CONTRACT['contract_revision'], 'episodes': recovery_eval}
        if f == 'F02' and gate_eval:
            out[f]['gate_verification'] = gate_eval
        if f == 'F02':
            out[f]['diagnostic_contract'] = {'scenario_identity': f02_path_b.SCENARIO_IDENTITY,
                                             'non_comparable_with': list(f02_path_b.NON_COMPARABLE_WITH),
                                             'episodes': sorted(v8), 'credited_as_e2': False}
    return out


def families_mod():
    from . import families as fam
    return fam


def launch_children_problem(children=None):
    """None, or why a live `run` invocation must not start: this process already has children. The episode backend
    makes this process the child subreaper and, after the runner exits, stops every descendant it finds; anything already
    attached at launch would be stopped and would make cleanup CLEANUP_UNKNOWN. That is exactly what a launcher's process
    substitution does (`cmd > >(tee log)` forks tee as a child of cmd: F06 ep-5e0001265e5e5e5e5e5e, 2026-11-12). At launch,
    before any episode, a Factory CLI has no legitimate children, so the check refuses rather than weakening the cleanup rule.
    Zombies are ignored (they own nothing)."""
    from . import arena_episode
    live = [(pid, cmd) for pid, cmd, zombie in (children or arena_episode.proc_children)() if not zombie]
    if not live:
        return None
    return ('this process already has child processes %s before any episode started; the episode cleanup would have to stop '
            'them (CLEANUP_UNKNOWN). Log with a pipe, not process substitution: '
            '`set -o pipefail; odys factory ... 2>&1 | tee -a LOG`' % ', '.join('%d (%s)' % (pid, (cmd or '?')[:60]) for pid, cmd in live))


INVOCATION_NAME = re.compile(r'^[0-9]{8}T[0-9]{6}Z(-[1-9][0-9]?)?$')
INVOCATION_CLAIM = 'INVOCATION.json'   # <invocation dir>/INVOCATION.json: the one process that writes there (pid, parent pid)


def invocation_dir(store_root, path=None, now=None):
    """The new directory <store>/factory/<UTC>[-N] of one invocation, created exclusively (os.mkdir). A second invocation in the
    same second gets <UTC>-1, then -2 .. -99 (they sort after <UTC>, so the newest stays last for latest_report); a hundredth is
    refused. A named one (--invocation-dir) is the directory that `odys run` created exclusively for this child (so no
    Factory that allocates its own can take that name): an existing, empty directory of this user, mode 0700, not a link,
    directly in <store>/factory with such a name. It is claimed once, by the exclusive INVOCATION.json naming this process
    and its parent, before anything is written there; `odys run` reads a RESULT.json only under its own child's claim."""
    parent = os.path.join(store_root, 'factory')
    os.makedirs(parent, mode=0o700, exist_ok=True)
    if path is not None:
        path = os.path.abspath(path)
        if os.path.realpath(os.path.dirname(path)) != os.path.realpath(parent) or not INVOCATION_NAME.match(os.path.basename(path)):
            raise FactoryRefused('--invocation-dir %s must be a <store>/factory/<UTC>[-N] directory of the store %s' % (path, store_root))
        try:
            st = os.lstat(path)
        except FileNotFoundError:
            raise FactoryRefused('the invocation directory %s does not exist: its caller creates it' % path)
        if stat.S_ISLNK(st.st_mode) or not stat.S_ISDIR(st.st_mode):
            raise FactoryRefused('the invocation directory %s must be a directory, not a link' % path)
        if st.st_uid != os.getuid() or stat.S_IMODE(st.st_mode) != 0o700:
            raise FactoryRefused('the invocation directory %s must be private to this user (mode 0700, owner uid %d)' % (path, os.getuid()))
        if os.listdir(path):
            raise FactoryRefused('the invocation directory %s is not empty: one invocation, one new directory' % path)
        try:
            common.write_once(os.path.join(path, INVOCATION_CLAIM), {'pid': os.getpid(), 'ppid': os.getppid(),
                                                                      'claimed_at': common.utcnow()}, mode=0o444)
        except FileExistsError:
            raise FactoryRefused('the invocation directory %s was claimed by another invocation' % path)
        return path
    base = time.strftime('%Y%m%dT%H%M%SZ', time.gmtime(now))
    for n in range(100):
        d = os.path.join(parent, base + ('-%d' % n if n else ''))
        try:
            os.mkdir(d, 0o700)
            return d
        except FileExistsError:
            continue
    raise FactoryRefused('a hundred Factory invocations began in the second %s: refused, nothing was written' % base)


def latest_report(store_root, campaign_dir=None):
    """Read-only: the newest (or the named) Factory invocation's RESULT, suite scorecard and per-episode scorecards."""
    roots = [campaign_dir] if campaign_dir else sorted(glob.glob(os.path.join(store_root, 'factory', '*', 'RESULT.json')), reverse=True)
    for r in roots:
        d = r if campaign_dir else os.path.dirname(r)
        if not os.path.isfile(os.path.join(d, 'RESULT.json')):
            continue
        res = common.read_json(os.path.join(d, 'RESULT.json'))
        if not campaign_dir and not (res.get('attempts') or res.get('status')) and str(res.get('result', '')).startswith('PLANNED'):
            continue   # skip plan-only invocations unless named
        cards = [common.read_json(c) for c in sorted(glob.glob(os.path.join(d, 'scorecards', '*', 'SCORECARD.json')) +
                                                     glob.glob(os.path.join(d, '*-a[0-9]*', 'SCORECARD.json')))]
        suite = os.path.join(d, 'SUITE-SCORECARD.md')
        return {'dir': d, 'result': res, 'scorecards': cards, 'suite_scorecard': suite if os.path.isfile(suite) else None}
    return None


# ---------------------------------------------------------------- CLI
def streams_report(store_root, log=say):
    """Read-only (SEED-STREAM-V1): one line per seed stream plus its saturation and diversity figures. Writes nothing."""
    rows = planner.stream_report(store_root)
    for x in planner.ledger_consumed_without_go(store_root):
        log('CONSUMED WITHOUT GO (ledger%s): seed %s episode %s run dir %s' % (
            ', stream %s' % x['stream'] if x.get('stream') else ' only', x['seed'], x['episode_id'], x['run_dir']))
    if not rows:
        log('no seed streams in %s yet (the first planned run opens one; legacy CONSUMED.jsonl seeds stay excluded)' % store_root)
    for r in rows:
        if r['status'] == 'CORRUPT':
            log('CORRUPT %s: %s' % (r['dir'], r['error']))
            continue
        log('%-7s %-6s %-12s next %-8d %-18s judged %-6d eligible %-7s consumed %-3d reserved %-8s queue %-3d dup %-3d '
            'worlds %-3d same-world %-2d%s%s' % (
                r['family'], r['status'][:6], r['regime'], r['next_index'], r['stream_id'][:16], r['judged'],
                '-' if r['measured_eligibility'] is None else '%.1f%%' % (100 * r['measured_eligibility']), r['consumed'],
                ','.join(str(i) for i in r['reserved'][:3]) or '-', r['transient_queue'], r['duplicates_skipped'],
                r['distinct_consumed_worlds'], r['same_world_selections'],
                '' if r['cursor_checkpoint_current'] else '  (CURSOR.json stale: rebuilt from the log on the next write)',
                ('  CONSUMED WITHOUT GO: %s' % ', '.join(r['consumed_without_go'])) if r['consumed_without_go'] else ''))
    return 0


def main(argv=None):
    argv = sys.argv[1:] if argv is None else list(argv)
    ap = argparse.ArgumentParser(prog='odys factory', description=__doc__.split('\n\n')[0])
    ap.add_argument('--store', default=os.path.expanduser('~/factory-store'))
    ap.add_argument('--local-home', metavar='DIR', required=True,
                    help='the `odys up` home of the ODYS-owned cluster to run on (local_lab_context); KUBECONFIG must be '
                         'that home\'s kubeconfig')
    ap.add_argument('--local-name', metavar='NAME', help='the cluster of that home (odys-local or odys-local-<suffix>; '
                                                         'default odys-local)')
    ap.add_argument('--prom-port', type=int, default=PROM_PORT_BASE,
                    help='local port for the cluster\'s Prometheus port-forward (odys up --clusters: %d + index)' % PROM_PORT_BASE)
    ap.add_argument('--build-home', metavar='DIR', help='the build of `odys setup` (default $%s or %s)' % (
        build_manifest.ENV_HOME, build_manifest.DEFAULT_HOME))
    ap.add_argument('--policy', metavar='FILE', help='the safety policy (default $%s or %s)' % (
        safety_policy.ENV_PATH, os.path.relpath(safety_policy.DEFAULT_PATH, build_manifest.REPO)))
    ap.add_argument('--kubectl', metavar='PATH', help='absolute path of kubectl (default %s); verified' % KUBECTL_DEFAULT)
    ap.add_argument('--modcache', metavar='DIR', help='Go module cache the planner is built from (default %s); verified' % MODCACHE_DEFAULT)
    ap.add_argument('--invocation-dir', metavar='DIR',
                    help='the <store>/factory/<UTC>[-N] directory that the caller created for this invocation (empty, 0700; '
                         'claimed here, refused otherwise); default: the next free one of this second, created here')
    sub = ap.add_subparsers(dest='cmd', required=True)
    r = sub.add_parser('run', help='plan and run one bounded episode of a scenario, or every offered scenario (--all)')
    g = r.add_mutually_exclusive_group(required=True)
    g.add_argument('--family', help='one of: %s' % ', '.join(ALL))
    g.add_argument('--all', action='store_true', help='every offered scenario, once each, in order')
    r.add_argument('--max-attempts', type=int, default=1)
    r.add_argument('--plan-only', action='store_true', help='stop at the verified plan (nothing is started)')
    r.add_argument('--mode', choices=('auto', 'observe'), default='auto',
                   help='remediation mode, passed to the remediation side as $%s (default auto: LOW actions execute, HIGH '
                        'actions wait for an approval)' % MODE_ENV)
    r.add_argument('--approve-high', choices=('auto',), help='auto-approve HIGH actions: recorded in RESULT.json; the campaign '
                                                              'hands it on by argument, never through the environment')
    for p_ in [r]:
        p_.add_argument('--profile', choices=sorted(planner.RUN_PROFILES), default=planner.DEFAULT_RUN_PROFILE,
                        help='world size and density (default %s)' % planner.DEFAULT_RUN_PROFILE)
    r.add_argument('--world', metavar='CAMPAIGN_ID:KEY',
                   help='pin the world of one single-fault scenario to a seed-stream key (planner.parse_pin): judged under the '
                        'whole rule, refused if ineligible or its seed was ever consumed, never replaced by another world')
    sub.add_parser('check', help='read-only: lab, release, policy, host capacity')
    sub.add_parser('status', help='read-only: ENGINEERING_READY / LIVE_VERIFIED / QUALIFIED per family, from store evidence')
    rc_ = sub.add_parser('reconcile', help='read-only: independently re-verify a cleanup ESCALATION into a separate record')
    rc_.add_argument('--escalation', required=True)
    sub.add_parser('readiness', help='read-only: every family and compound through the rule (held ones previewed), with what governs it')
    sub.add_parser('scale', help='read-only: the deterministic world-size ladder and the binding limit of each world')
    sub.add_parser('streams', help='read-only: every seed stream (cursor, eligibility, reservations, consumption, duplicates, '
                                   'world diversity); needs no cluster')
    rp = sub.add_parser('report', help='read-only: the latest (or a named) invocation\'s results and scorecards')
    rp.add_argument('--campaign', metavar='DIR', help='a <store>/factory/<UTC> invocation directory')
    a = ap.parse_args(argv)
    if a.cmd == 'streams':
        try:
            return streams_report(os.path.abspath(a.store))
        except planner.PlannerRefused as e:
            say('REFUSED: %s' % e)
            return 3
    if a.cmd == 'run':
        why = launch_children_problem()
        if why:
            say('REFUSED: %s' % why)
            return 3
        os.environ[MODE_ENV] = a.mode
    try:
        ensure_docker(['factory'] + argv)
        paths = {k: v for k, v in (('kubectl', a.kubectl), ('modcache', a.modcache)) if v}   # verified by the context (tool_paths)
        lab = local_lab_context(os.path.abspath(a.store), os.path.abspath(a.local_home), name=a.local_name,
                                build_home=a.build_home, policy_path=a.policy, prom_port=a.prom_port, **paths)
        lab['run_profile'] = getattr(a, 'profile', None)
        lab['pin_world'] = getattr(a, 'world', None)
        if lab['pin_world'] and (getattr(a, 'all', False) or not getattr(a, 'family', None)):
            say('REFUSED: --world pins the world of one scenario (--family), not --all')
            return 3
        say('cluster: %s (ODYS-owned, %s), build %s, policy %s, profile %s' % (
            lab['context'], lab['lab_verify']['status'], lab['candidate'].get('build_id'), lab['policy_path'],
            lab['run_profile'] or planner.DEFAULT_RUN_PROFILE))
        if a.cmd == 'reconcile':
            rec, path = reconcile_escalation(lab, a.escalation)
            for c in rec['checks']:
                say('%-12s %-26s %s' % (c['status'], c['id'], c['detail'][:150]))
            say('%s (original %s kept): %s' % (rec['verdict'], rec['original_status'], path))
            return 0 if rec['verdict'] == 'RECONCILED_CLEAN' else 3
        if a.cmd == 'status':
            st = family_status(lab['store'])
            for f, x in st.items():
                say('%s  engineering-ready %-3s  live-verified %-3s %-40s qualified %s  (%s)' % (
                    f, x['ENGINEERING_READY'], x['LIVE_VERIFIED'], ','.join(x['live_episodes'])[:40], x['QUALIFIED'],
                    x['engineering_detail'][:90]))
            return 0
        if a.cmd == 'report':
            rep = latest_report(lab['store'], a.campaign and os.path.abspath(a.campaign))
            if rep is None:
                say('no finished Factory invocation in %s' % os.path.join(lab['store'], 'factory'))
                return 3
            res = rep['result']
            say('invocation: %s' % rep['dir'])
            say('status: %s' % (res.get('status') or res.get('result') or (res.get('attempts') or [{}])[-1].get('result')))
            for c in rep['scorecards']:
                say('%s %-4s world %s seed %s: %s, effect %s, recovery %s, cleanup %s, guard %s/%s breaching' % (
                    c['episode_id'], c['family'], c['world']['key'], c['world']['seed'], c['result'], c['fault_manifestation'],
                    c['recovery'], c['cleanup'], c['guard']['breaching_ticks'], c['guard']['ticks']))
            if rep['suite_scorecard']:
                say('suite scorecard: %s' % rep['suite_scorecard'])
            return 0
        if a.cmd == 'check':
            h = hc.probe()
            b = hc.balloon_state(h, safety_policy.effective_limits(lab['policy'])['limits'])
            say('host: %.1f GiB available of %.1f, balloon: %s (%s), %d CPUs; admits up to %d services now' % (
                h['mem_available_gib'], h['mem_total_gib'], b['reason'], b['decision'], h['cpus'],
                hc.max_services(lab['policy'], lab['store'], host=h)))
            return 0
        root = invocation_dir(lab['store'], a.invocation_dir)
        if a.cmd == 'scale':
            return scale_report(lab, root)
        if a.cmd == 'readiness':
            return readiness_report(lab, root)
        if a.all:
            res = run_all(lab, root, plan_only=a.plan_only)
        else:
            if a.max_attempts < 1 or a.max_attempts > 3:
                raise FactoryRefused('--max-attempts must be 1..3')
            fam = planner.compound_key(a.family) or a.family.upper()
            res = run_family(lab, fam, a.max_attempts, root, plan_only=a.plan_only)
        res = dict(res, mode=a.mode, approve_high=a.approve_high)
        common.write_once(os.path.join(root, 'RESULT.json'), res, mode=0o444)
        say('record: %s' % os.path.join(root, 'RESULT.json'))
        last = (res.get('attempts') or [{}])[-1]
        return 0 if last.get('result') in ('VALID_EPISODE',) or str(last.get('result', '')).startswith('PLANNED') or \
            res.get('status') == 'COMPLETE' else 3
    except (FactoryRefused, planner.PlannerRefused, lab_env.LabRefused) as e:
        say('REFUSED: %s' % e)
        return 3


if __name__ == '__main__':
    sys.exit(main())
