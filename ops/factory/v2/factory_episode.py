"""FACTORY episode driver (generalization mission; odys.factory.v2.factory-episode.v1).

Prepares and runs ONE receipt-free FACTORY episode by composing the existing components only:

  prepare()  family_inputs.factory_episode_launch (the `arena-gate factory-run` experiment: no Gate-A receipt, no launch_v2,
             no admit-tool admit) -> launch_prep.prepare(guarded=True, experiment=..., expected=...) over a runner base config
             derived from the DISCOVERED environment (runner_base) instead of a historical stage template.
  run()      admission.admit(mode='FACTORY', launch=...) -> lifecycle.Run(execution_mode='FACTORY', factory_inputs=...) with
             arena_episode.GuardedArenaBackend and arena_episode.verdict_for(expected). Admission re-verifies the release, the
             ADOPTED policy and the prepared plan at the boundary; the backend re-verifies again, takes the store's
             WRITER.lock, starts only the staged runner (guard-first barrier), honours STOP and verifies cleanup read-only.

What still governs a FACTORY episode (nothing here relaxes it): the operator authorization record, the approved release and
its installed digests, the ADOPTED safety policy for this cluster fingerprint, guard v4 and its ceilings, the startup barrier,
the single writer lock, STOP, the bounded wall clock, the arena executor's own fault TTL / recovery / cleanup, and the Go
FACTORY_EPISODE checks (F1-F6 only, parameters, target, world, build, cluster, duration). It makes no qualification claim.

The historical template (ops/factory/v2/smoke/tests/fixtures/templates/F05/config/RUNNER.json) is NOT used: it pins
kind-arena-day9, /usr/local/bin/kubectl, fixed node names and cluster UID, a retired-GCP image and ~/day9-ops paths.
"""
import argparse
import calendar
import hashlib
import json
import os
import re
import sys
import time

from . import admission, arena_episode, common, f04_governance, families, family_inputs, launch_prep, lifecycle, release_proof, remediation, safety_policy
from . import spec as specmod
from . import store as store_mod
from .rules import f02_lane

SCHEMA = common.schema('factory-episode')
REPO = os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..', '..'))
FRONT_DOOR = 'svc-000'   # arena/internal/worldgen frontDoorName: every generated world's front door
RUNTIME_CONTAINERS = ['arena-node', 'arena-traffic', 'arena-trace-sink']
HEARTBEAT_STALE_S = 45   # runner-only monitor-loss window (no policy limit exists for it; P3 launch_prep note)
# abort_wait_s / cleanup_wait_s have no policy (layer-B) limit; guard_config takes them from the stage template and requires
# 0 < v <= policy guard.teardown_timeout_s. The V1 stage templates used 600 s; FACTORY uses that, capped at the policy bound.
UNWIND_WAIT_S = 600
OPERATOR_GO = 'OPERATOR-GO.json'   # <run_dir>/OPERATOR-GO.json: the runner's per-step GO (authorize_runner)
# arena/internal/factory/d9live/runner.go runEvidenceRoots: the arena-gate roots that must pre-exist (env key -> family_inputs root)
EVIDENCE_ROOT_KEYS = ('ARENA_WORLD_ARTIFACT_ROOT', 'ARENA_EPISODE_TELEMETRY_ROOT', 'ARENA_EPISODE_LOG_ROOT', 'ARENA_EPISODE_PROOF_ROOT')


def evidence_root_dirs(run_dir):
    """The absolute evidence roots the runner must create: <run_dir>/state/run/<root>, i.e. exactly the rendered values of
    the experiment env's {state}/run/<root> keys (launch_prep renders {state} as <abs run_dir>/state)."""
    state = os.path.join(os.path.abspath(run_dir), 'state')
    return [os.path.join(state, 'run', family_inputs.ROOT_KEYS[k]) for k in EVIDENCE_ROOT_KEYS]
GO_SCHEMA = common.schema('runner-operator-go')
IMAGE_RE = re.compile(r'^[a-z0-9][a-z0-9._:/-]*$')
DIGEST_RE = re.compile(r'^sha256:[0-9a-f]{64}$')


class FactoryEpisodeRefused(ValueError):
    pass


def spec_route(spec, targets, scenario=None):
    """(scenario, actuators) the admitted spec stands for, and the targets must bind exactly that (the spec is what
    admission judges, so the executed faults, services and parameters must be the spec's). 1 step: E2 (or E5 if asked);
    2 steps: E4 when the second starts `after` the first (causal chain, cause first), E3 when both start `at_s`."""
    steps = [st for st in (spec.get('steps') or []) if isinstance(st, dict)]
    if not 1 <= len(steps) <= 2 or len(steps) != len(spec.get('steps') or []):
        raise FactoryEpisodeRefused('FACTORY runs a spec of one or two steps, not %d' % len(spec.get('steps') or []))
    acts = []
    for st in steps:
        fam = families.FAMILIES.get(st.get('family'))
        if not fam:
            raise FactoryEpisodeRefused('step %s family %r is not registered' % (st.get('step_id'), st.get('family')))
        acts.append(fam['actuator'])
    if len(steps) == 1:
        if spec.get('executor_scenario') is not None:
            raise FactoryEpisodeRefused('a one-step spec names no executor scenario token (%r)' % spec['executor_scenario'])
        sc = scenario or 'E2'
    else:
        a, b = (st.get('start') or {} for st in steps)
        if 'at_s' in a and (b.get('after') or {}).get('step') == steps[0].get('step_id'):
            sc = 'E4'
        elif 'at_s' in a and 'at_s' in b:
            sc = 'E3'
        else:
            raise FactoryEpisodeRefused('a two-step spec is E3 (both start at_s) or E4 (step 2 starts after step 1)')
        token = spec.get('executor_scenario')
        if token is not None or scenario in family_inputs.VERSIONED_SCENARIOS:
            # a versioned executor token (E3/v10, E4/v11) is part of the admitted spec: the spec must name it, its shape
            # must be the token's base shape, and a caller-supplied scenario must be exactly it
            vs = family_inputs.VERSIONED_SCENARIOS.get(token)
            if not vs:
                raise FactoryEpisodeRefused('the spec names executor scenario %r, not one of %s' % (
                    token, sorted(family_inputs.VERSIONED_SCENARIOS)))
            if vs['base'] != sc:
                raise FactoryEpisodeRefused('the spec is %s, its executor scenario %s needs %s' % (sc, token, vs['base']))
            if scenario not in (None, token):
                raise FactoryEpisodeRefused('the spec binds executor scenario %s, not %s' % (token, scenario))
            sc = token
        elif scenario not in (None, sc):
            raise FactoryEpisodeRefused('the spec is %s, not %s' % (sc, scenario))
    faults = ((targets.get('episode') or {}).get('faults')) or {}
    for st, act in zip(steps, acts):
        f = faults.get(act) or {}
        want = (st.get('target') or {}).get('selector', {}).get('name')
        if f.get('service') != want:
            raise FactoryEpisodeRefused('step %s targets %r, the targets document binds %s to %r' % (st.get('step_id'), want, act, f.get('service')))
        if (st.get('params') or {}) != f.get('params'):
            raise FactoryEpisodeRefused('step %s params %r are not the executed %s params %r (admission must judge what runs)'
                                        % (st.get('step_id'), st.get('params'), act, f.get('params')))
    return sc, acts


def tool_sources(repo=REPO):
    """The repo copies of the guard, runner and barrier; launch_prep stages them only if they hash to the release pins."""
    return {'guard': os.path.join(repo, release_proof.GUARD_PY), 'runner': os.path.join(repo, release_proof.RUNNER_PY),
            'barrier': os.path.join(repo, release_proof.BARRIER_PY)}


def _bad_deploy_allow(allow, image_reference, image_digest):
    """guard v4 DEF-010 shape: exactly {deployment, container, image_reference, image_digest}, container arena-node, the same
    repository as the runtime image and a different digest. Anything else would make the guard refuse to start."""
    m = re.match(r'^([a-z0-9][a-z0-9._:/-]*)@(sha256:[0-9a-f]{64})$', (allow or {}).get('image_reference', '')
                 if isinstance(allow, dict) else '')
    if not (isinstance(allow, dict) and set(allow) == {'deployment', 'container', 'image_reference', 'image_digest'} and m
            and allow['container'] == 'arena-node' and m.group(1) == image_reference.split('@')[0]
            and m.group(2) == allow['image_digest'] != image_digest and re.match(r'^svc-[0-9]{3}$', str(allow['deployment']))):
        raise FactoryEpisodeRefused('F-BAD-DEPLOY needs the guard bad_deploy_allow image identity {deployment, container: '
                                    'arena-node, image_reference: <runtime repo>@<bad digest>, image_digest} of the built and '
                                    'verified bad image (Dockerfile.bad-deploy-v1, IMAGE-VERIFY / NODES-VERIFY)')
    return dict(allow)


def bad_deploy_binding_problems(targets, runtime_image, allow):
    """F06 strict rollback binding: the target's DEF-010 good image is the world's runtime image (the guard's image
    identity), the bad_variant the episode selects exists, and the guard allowance names exactly that variant's pinned bad
    image. Empty = consistent. (The Go live binding re-checks the running pods' imageIDs before and after the swap.)"""
    f = ((targets.get('episode') or {}).get('faults') or {}).get('F-BAD-DEPLOY') or {}
    bd = ((targets.get('targets') or {}).get(f.get('ref')) or {}).get('bad_deploy') or {}
    why = []
    if bd.get('good_image') != runtime_image:
        why.append('binding good_image %r is not the world runtime image %r' % (bd.get('good_image'), runtime_image))
    v = (bd.get('variants') or {}).get(str((f.get('params') or {}).get('bad_variant')))
    if not isinstance(v, dict):
        why.append('bad_variant %r has no pinned variant in the binding' % ((f.get('params') or {}).get('bad_variant'),))
    elif v.get('image') != allow.get('image_reference'):
        why.append('the guard allowance %r is not the selected variant image %r' % (allow.get('image_reference'), v.get('image')))
    return why


def required_node_images(plan):
    """Images every Ready node must already hold for this plan (from the staged RUNNER.json)."""
    rc = common.read_json(os.path.join(plan['run_dir'], 'config', 'RUNNER.json'))
    out = [rc['image_reference']]
    if isinstance(rc.get('bad_deploy_allow'), dict):
        out.append(rc['bad_deploy_allow']['image_reference'])
    return out


def node_image_problems(kubectl, images):
    """S10: read-only, dynamic. Every Ready node (whatever its name) must list each image in status.images (by exact
    reference, or by the same repository at the same digest). The kubelet reports at most --node-status-max-images
    images, so a missing entry fails closed (BLOCKED), never passes."""
    try:
        nodes = json.loads(kubectl.run('get', 'nodes', '-o', 'json')).get('items') or []
    except (common.KubectlError, ValueError) as e:
        return ['node image check failed: %s' % e]
    if not nodes:
        return ['no nodes']
    why = []
    for n in nodes:
        name = n['metadata']['name']
        conds = {c.get('type'): c.get('status') for c in (n.get('status') or {}).get('conditions') or []}
        if conds.get('Ready') != 'True':
            why.append('node %s is not Ready' % name)
            continue
        names = {x for im in (n.get('status') or {}).get('images') or [] for x in im.get('names') or []}
        for ref in images:
            repo, _, dig = ref.partition('@')
            if ref not in names and not any(x.split('@')[0] == repo and x.endswith('@' + dig) for x in names):
                why.append('node %s does not hold %s' % (name, ref))
    return why


def runner_base(environment, targets, kubectl, min_running_containers, disk_free_floor_gib, unwind_wait_s=UNWIND_WAIT_S,
                prometheus_portforward=None, actuators=(), bad_deploy_allow=None):
    """The non-threshold runner/guard keys from the discovered environment and the targets world (thresholds come from the
    ADOPTED policy in launch_prep; namespace, step, guard, state_dir and the preflight pins are set there too).
    min_running_containers is world-derived (policy: guard_running_container_floor_world_derived): the factory-target
    service_count (one arena-node each) plus arena-traffic and arena-trace-sink. It is never defaulted."""
    if not isinstance(min_running_containers, int) or isinstance(min_running_containers, bool) or min_running_containers < 3:
        raise FactoryEpisodeRefused('min_running_containers must be the world-derived floor (factory-target service_count + 2)')
    if not (isinstance(kubectl, str) and os.path.isabs(kubectl) and os.access(kubectl, os.X_OK)):
        raise FactoryEpisodeRefused('kubectl must be an absolute executable path on this host (got %r)' % (kubectl,))
    ctx = environment.get('context')
    if not ctx:
        raise FactoryEpisodeRefused('the environment record names no kube context')
    nss = environment.get('namespaces') or []
    busy = [n['name'] for n in nss if n.get('role') == 'experiment']
    if busy:
        raise FactoryEpisodeRefused('experiment namespaces already exist: %s (one writer, one world)' % busy)
    nodes = environment.get('nodes') or []
    if not nodes or not all(n.get('ready') for n in nodes):
        raise FactoryEpisodeRefused('the environment has no nodes or a node is not Ready')
    w = ((targets.get('episode') or {}).get('world')) or {}
    repo_, dig = w.get('arena_image_repository'), w.get('arena_image_digest')
    if not (isinstance(repo_, str) and IMAGE_RE.match(repo_) and isinstance(dig, str) and DIGEST_RE.match(dig)):
        raise FactoryEpisodeRefused('the targets world gives no arena runtime image repository@digest')
    base = {'classification': 'ODYS FACTORY V2 episode (receipt-free; no qualification claim)', 'live': True, 'make_dirs': [],
            'kubectl': kubectl, 'kube_context': ctx, 'system_namespaces': sorted(n['name'] for n in nss),
            'image_reference': '%s@%s' % (repo_, dig), 'image_digest': dig, 'front_door_service': FRONT_DOOR,
            'runtime_containers': list(RUNTIME_CONTAINERS), 'min_running_containers': int(min_running_containers),
            'heartbeat_stale_s': HEARTBEAT_STALE_S, 'interval_s': 15, 'consecutive': 2,
            'preflight': {'nodes': len(nodes), 'image_on_nodes': [], 'no_other_arena_processes': True,
                          'disk_free_floor_gib': disk_free_floor_gib},
            'thresholds': {'abort_wait_s': unwind_wait_s, 'cleanup_wait_s': unwind_wait_s}}
    if prometheus_portforward:
        base['prometheus_portforward'] = dict(prometheus_portforward)
    if 'F-BAD-DEPLOY' in actuators:
        base['bad_deploy_allow'] = _bad_deploy_allow(bad_deploy_allow, base['image_reference'], dig)
        why = bad_deploy_binding_problems(targets, base['image_reference'], base['bad_deploy_allow'])
        if why:
            raise FactoryEpisodeRefused('F-BAD-DEPLOY image binding: %s' % '; '.join(why))
    elif bad_deploy_allow is not None:
        raise FactoryEpisodeRefused('bad_deploy_allow is only for an F-BAD-DEPLOY episode')
    return base


def prepare(store_root, environment, spec, release, policy, targets_path, episode_id, episode_seed, world_bundle_sha256,
            prometheus_url, run_dir, kubectl, min_running_containers, scenario=None, prometheus_portforward=None, repo=REPO,
            bad_deploy_allow=None, provider_opt_in=None, experiment_options=None, experiment_options_sha256=None,
            pre_injection_gate=None, pre_injection_gate_sha256=None, brain_plane_5s=False):
    """Returns (inputs, plan). plan['status'] is PREPARED or REFUSED (launch_prep's own record). The faults, services and
    parameters come from the spec (spec_route); scenario only chooses E5 over E2 for a one-step spec."""
    paths = store_mod.paths(store_root)
    cand = common.read_json(release['candidate_path'])
    targets = common.read_json(targets_path)
    scenario, actuators = spec_route(spec, targets, scenario)
    inputs = family_inputs.factory_episode_launch(
        run_dir, cand, policy, actuators, scenario, episode_id, episode_seed, targets_path, world_bundle_sha256,
        (environment.get('cluster') or {}).get('uid'), environment.get('context'), prometheus_url, provider_opt_in=provider_opt_in,
        experiment_options=experiment_options, experiment_options_sha256=experiment_options_sha256,
        approved_root=os.path.join(store_root, 'approved'),   # F04: refused unless its lift verifies there (f04_activation)
        pre_injection_gate=pre_injection_gate, pre_injection_gate_sha256=pre_injection_gate_sha256,   # Path A / DC-1 v2 only
        brain_plane_5s=brain_plane_5s)   # dual-cadence BRAIN_5S: sealed experiment_env, approved campaigns only
    lim = safety_policy.effective_limits(policy)['limits']
    base = runner_base(environment, targets, kubectl, min_running_containers,
                       lim['guard.floors.disk_free_min_gib'], min(UNWIND_WAIT_S, lim['guard.teardown_timeout_s']),
                       prometheus_portforward=prometheus_portforward, actuators=actuators, bad_deploy_allow=bad_deploy_allow)
    base['prometheus_url'] = prometheus_url
    # The release-pinned runner refuses a live step without an operator GO for exactly this RUNNER.json (hash and step).
    # Its path is declared here, before RUNNER.json is hashed into the plan; only run() writes it, after FACTORY admission
    # and the human episode authorization (or campaign approval) re-verify (authorize_runner).
    base['operator_go'] = os.path.join(os.path.abspath(run_dir), OPERATOR_GO)
    # arena-gate requires its four private evidence roots to exist before it starts (its writers create only the final
    # 'worlds'/'episodes' component, without parents, through safefs); the V1 runner made them (d9live runEvidenceRoots).
    # The release-pinned runner creates make_dirs fresh (os.makedirs, exist_ok=False) inside the 0700 state dir.
    base['make_dirs'] = evidence_root_dirs(run_dir)
    plan = launch_prep.prepare(spec, environment, release, policy, store_root, 'episode', inputs['namespace'],
                               '%s-EPISODE' % episode_id.upper(), base, tool_sources(repo), run_dir, guarded=True,
                               experiment=inputs['experiment'], stop_paths=[paths['stop']], expected=inputs['expected_evidence'])
    return inputs, plan


def _epoch(iso):
    return calendar.timegm(time.strptime(iso, '%Y-%m-%dT%H:%M:%SZ'))


def runner_go_problems(plan_path, spec, environment, authorization, adm, policy, store_root, basis=None, now=None):
    """Reasons the mechanical runner GO must NOT be written (empty = it may). Re-verified here, independently of the caller:
    - FACTORY admission is ADMISSIBLE with execution safety VERIFIED, for exactly this spec;
    - the human episode authorization is ADOPTED and binds this spec, this seed (unconsumed) and this cluster, names a
      human operator, and (if it carries expires_at) outlives the policy episode bound;
    - for a campaign, the human campaign approval still verifies for its plan and this cluster;
    - the plan is a stamped PREPARED plan for this spec, seed and cluster; its staged RUNNER.json is the hashed one, is live
      and declares exactly <run_dir>/OPERATOR-GO.json, which does not exist yet; no STOP latch is present.
    Policy adoption and release authorization are inputs to admission, never a GO by themselves."""
    now = time.time() if now is None else now
    why = []
    md = (adm or {}).get('mode_decision') or {}
    # FACTORY gates on execution_admission (the legacy verdict may carry scientific findings; lifecycle FACTORY rule)
    if md.get('mode') != 'FACTORY' or md.get('execution_admission') != 'ADMISSIBLE' or \
            (md.get('execution_safety') or {}).get('verdict') != 'VERIFIED':
        why.append('FACTORY admission is not ADMISSIBLE with VERIFIED execution safety')
    ssha = specmod.spec_sha256(spec)
    if (adm or {}).get('spec_sha256') != ssha:
        why.append('the admission judged another spec')
    uid = (environment.get('cluster') or {}).get('uid')
    a = authorization if isinstance(authorization, dict) else {}
    if a.get('status') != 'ADOPTED':
        why.append('no ADOPTED human episode authorization')
    if a.get('spec_sha256') != ssha:
        why.append('the authorization binds another spec')
    if a.get('cluster_uid') != uid:
        why.append('the authorization is for another cluster')
    if spec.get('seed') not in set(a.get('seeds') or ()) or spec.get('seed') in set(a.get('consumed_seeds') or ()):
        why.append('the authorization does not grant this (unconsumed) seed')
    op = a.get('operator')
    if not (isinstance(op, str) and op.strip() and '<' not in op):
        why.append('the authorization names no human operator')
    if 'expires_at' in a:
        try:
            ep_max = safety_policy.effective_limits(policy)['limits']['wallclock.episode_max_s']
            if now + ep_max >= _epoch(a['expires_at']):
                why.append('the authorization expires (%s) before the episode bound (%ss) would end' % (a['expires_at'], ep_max))
        except (KeyError, ValueError, TypeError) as e:
            why.append('authorization expires_at unreadable: %s' % e)
    if basis is not None:
        if not isinstance(basis, dict) or basis.get('kind') != 'CAMPAIGN_APPROVAL':
            why.append('unknown GO basis %r' % (basis,))
        else:
            from . import campaign as cm   # lazy: campaign imports this module
            ap = cm.approval_problems(basis.get('approval_path') or '', basis.get('campaign_plan_path') or '', store_root, now)
            why += ['campaign approval: %s' % w for w in ap]
            if not ap and (common.read_json(basis['approval_path']).get('cluster') or {}).get('uid') != uid:
                why.append('the campaign approval is for another cluster')
    try:
        plan = common.read_json(plan_path)
    except (OSError, ValueError) as e:
        return why + ['plan unreadable: %s' % e]
    run_dir = os.path.dirname(os.path.abspath(plan_path))
    b = plan.get('binding') or {}
    if not (common.verify_stamp(plan) and plan.get('status') == 'PREPARED' and plan.get('run_dir') == run_dir):
        why.append('not a stamped PREPARED plan in its run dir')
    if b.get('spec_sha256') != ssha or (b.get('fingerprint') or {}).get('cluster_uid') != uid or \
            (plan.get('expected_episode') or {}).get('episode_seed') != spec.get('seed'):
        why.append('the plan binds another spec, cluster or seed')
    rc_path = os.path.join(run_dir, 'config', 'RUNNER.json')
    try:
        rc_sha = common.sha256_file(rc_path)
        rc = common.read_json(rc_path)
    except (OSError, ValueError) as e:
        return why + ['RUNNER.json unreadable: %s' % e]
    if rc_sha != plan.get('runner_config_sha256'):
        why.append('the staged RUNNER.json is not the one the plan hashed')
    go_path = os.path.join(run_dir, OPERATOR_GO)
    if rc.get('live') is not True or rc.get('operator_go') != go_path:
        why.append('RUNNER.json does not declare %s for a live step' % go_path)
    if os.path.lexists(go_path):
        why.append('%s already exists (a plan runs once)' % go_path)
    stops = [p for p in list(plan.get('stop_paths') or []) + [store_mod.paths(store_root)['stop']] if os.path.lexists(p)]
    if stops:
        why.append('STOP latch present: %s' % stops)
    return why


def authorize_runner(plan_path, spec, environment, authorization, adm, policy, store_root, basis=None, now=None):
    """Write the immutable, hash-bound runner GO (0444, never overwritten) or raise FactoryEpisodeRefused (nothing written).
    It is the mechanical consequence of the verified human authorization, not an approval of its own.
    Seed protection (SEED-STREAM-V1): under the store's seed lock, every GO check is re-run, the seed is refused if any earlier
    record consumed it (ledger, stream CONSUMED, or a started run directory; planner.seed_go_problems, which admits only a
    bounded retry of ONE campaign item under its approval's max_attempts), and CONSUMED is recorded BEFORE the GO file is
    created, in the same critical section. Two plans of one seed made before either ran can therefore never both run. Every
    failure is a FactoryEpisodeRefused: a failure after CONSUMED leaves the seed excluded and listed by `odys factory streams`
    as consumed without a GO."""
    from . import planner   # lazy: planner imports campaign, which imports this module
    try:
        with planner.seed_lock(store_root):
            return _authorize_locked(planner, plan_path, spec, environment, authorization, adm, policy, store_root, basis, now)
    except OSError as e:   # the seed lock, the plan or RUNNER.json could not be read: refused, never an uncaught error
        raise FactoryEpisodeRefused('runner GO refused (no GO written, nothing started): %s: %s' % (type(e).__name__, e))


def _approval(basis):
    """{'sha256', 'doc'} of the campaign approval a GO is based on (read once, under the seed lock), or None."""
    if not (isinstance(basis, dict) and basis.get('approval_path')):
        return None
    try:
        with open(basis['approval_path'], 'rb') as f:
            raw = f.read()
        return {'sha256': hashlib.sha256(raw).hexdigest(), 'doc': json.loads(raw)}
    except (OSError, ValueError) as e:
        raise FactoryEpisodeRefused('runner GO refused (no GO written, nothing started): campaign approval unreadable: %s' % e)


def _authorize_locked(planner, plan_path, spec, environment, authorization, adm, policy, store_root, basis, now):
    run_dir = os.path.dirname(os.path.abspath(plan_path))
    path = os.path.join(run_dir, OPERATOR_GO)
    now = time.time() if now is None else now
    approval = _approval(basis)
    why = runner_go_problems(plan_path, spec, environment, authorization, adm, policy, store_root, basis=basis, now=now)
    why += planner.seed_go_problems(store_root, spec.get('seed'), approval, run_dir, now)
    f04 = f04_governance.is_f04(spec, run_dir)
    # review r1 M1: the lift state is evaluated ONCE, before the F04 GO checks, and reused below (no second wall-clock read)
    f04_lift_ok = f04 and not family_inputs.f04_lift_activation(os.path.join(store_root, 'approved'))[1]
    if f04:   # MAJOR-1: the exact decision, authority, prepared bounded-lock inputs, and an unused lift (one launch per lift)
        why += f04_governance.go_problems(store_root, plan_path, spec, environment, now)
    # the standing catalog authorization (catalog.py): a catalog-governed spec is re-checked here with the live cluster uid
    # (budget, cooldown, validity, revocation, STOP) and its use is recorded below; (None, []) without one
    from . import catalog
    cat_route, cat_why = catalog.go_problems(store_root, spec, environment, now)
    why += cat_why
    # F04 records its lift use exactly as before unless the catalog route governs this GO AND the lift did not verify: then
    # the launch is the catalog use (there is no lift). Without a catalog route every F04 GO records the lift use (fail closed:
    # record_use refuses the GO when there is no lift to record).
    f04_lift = f04 and (cat_route is None or f04_lift_ok)
    if why:
        raise FactoryEpisodeRefused('runner GO refused (no GO written, nothing started): %s' % '; '.join(why))
    rc_path = os.path.join(run_dir, 'config', 'RUNNER.json')
    rc = common.read_json(rc_path)
    rec = {'schema': GO_SCHEMA, 'config_sha256': common.sha256_file(rc_path), 'step': rc['step'],
           'plan_sha256': common.sha256_file(plan_path), 'spec_sha256': specmod.spec_sha256(spec), 'seed': spec['seed'],
           'namespace': rc.get('namespace'), 'cluster_uid': (environment.get('cluster') or {}).get('uid'),
           'authorization': {'sha256': common.sha256_obj(authorization), 'operator': authorization.get('operator'),
                             'approved_at': authorization.get('approved_at'), 'expires_at': authorization.get('expires_at')},
           'basis': ({'kind': 'CAMPAIGN_APPROVAL', 'approval_path': os.path.abspath(basis['approval_path']),
                      'approval_sha256': approval['sha256']} if basis else {'kind': 'EPISODE_AUTHORIZATION'}),
           'admission': {'execution_admission': adm['mode_decision']['execution_admission'], 'legacy_verdict': adm.get('verdict')},
           'written_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(now)),
           'written_by': 'factory_episode.authorize_runner: mechanical, after FACTORY admission and the human authorization '
                         're-verified; not itself a human approval'}
    ep = (common.read_json(plan_path).get('expected_episode') or {}).get('episode_id')
    from . import host_capacity
    try:   # a first-world capacity record admits ONE launch: recorded first, whatever happens afterwards (like the uses below)
        first_world = host_capacity.record_bootstrap_use(store_root, policy, plan_path, ep, now)
    except (OSError, ValueError) as e:
        raise FactoryEpisodeRefused('runner GO refused (no GO written, nothing started): the first-world record use could not '
                                    'be recorded (%s: %s); if it was written, the record has had its launch' % (type(e).__name__, e))
    if first_world:
        rec['first_world_use'] = first_world
    if cat_route is not None:
        # the catalog launch is recorded first, write-once and hash-chained, whatever happens afterwards (like the F04 lift use)
        try:
            rec['catalog_use'] = catalog.record_use(store_root, cat_route, plan_path, spec, environment, now)
        except (OSError, ValueError, KeyError) as e:
            raise FactoryEpisodeRefused('runner GO refused (no GO written, nothing started): the catalog use could not be '
                                        'recorded (%s: %s); if it was written, it counts against the budget' % (type(e).__name__, e))
    if f04_lift:
        # the lift's ONE launch is recorded first: from here on it is used, whether seed consumption, the GO file or the
        # episode later fails or the process dies (f04_governance.record_use; O_EXCL, under the seed lock)
        try:
            rec['f04_lift_use'] = f04_governance.record_use(store_root, plan_path, spec, now)
        except (OSError, ValueError, KeyError) as e:
            raise FactoryEpisodeRefused('runner GO refused (no GO written, nothing started): the F04 lift use could not be '
                                        'recorded (%s: %s); if it was written, the lift is consumed' % (type(e).__name__, e))
    try:
        rec['seed_consumption'] = planner.record_go_consumption(store_root, spec['seed'], ep, run_dir,
                                                                approval['sha256'] if approval else None)
    except (planner.PlannerRefused, OSError) as e:
        raise FactoryEpisodeRefused('runner GO refused (no GO written, nothing started): recording the seed consumption failed '
                                    '(%s); if part of it was written, seed %s stays excluded and `odys factory streams` lists '
                                    'it as consumed without a GO' % (e, spec['seed']))
    tmp = path + '.tmp-%d' % os.getpid()
    try:
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o444)
        with os.fdopen(fd, 'w') as f:
            json.dump(rec, f, indent=1, sort_keys=True)
            f.flush()
            os.fsync(f.fileno())
        os.link(tmp, path)   # atomic, never replaces: the GO appears complete or not at all
    except OSError as e:
        raise FactoryEpisodeRefused('runner GO refused after seed %s was recorded CONSUMED (nothing started): the GO file could '
                                    'not be created (%s); the seed stays excluded and `odys factory streams` lists episode %s '
                                    'as CONSUMED WITHOUT GO for operator review' % (spec['seed'], e, ep))
    finally:
        try:
            os.unlink(tmp)
        except OSError:
            pass
    return path


def _default_preflight(plan_path, release, policy, environment, store_root, kubectl, accept_balloon_risk=False):
    from . import preflight
    return preflight.run_preflight(plan_path, release, policy, environment, store_root, kubectl=kubectl,
                                   accept_balloon_risk=accept_balloon_risk)


def _record_preflight(plan_path, pf):
    """<run_dir>/PREFLIGHT-<n>.json (0444, never overwritten): the preflight evidence of each run() call on this plan."""
    run_dir = os.path.dirname(os.path.abspath(plan_path))
    n = 1
    while os.path.lexists(os.path.join(run_dir, 'PREFLIGHT-%d.json' % n)):
        n += 1
    fd = os.open(os.path.join(run_dir, 'PREFLIGHT-%d.json' % n), os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o444)
    with os.fdopen(fd, 'w') as f:
        json.dump(pf, f, indent=1, sort_keys=True, default=str)


def run(store_root, environment, profile_doc, spec, authorization, release, policy, plan_path, lifecycle_dir, kubectl=None,
        contract=None, go_basis=None, preflight_fn=None, accept_balloon_risk=False):
    """Admit in FACTORY and run the prepared plan once. Returns the stamped lifecycle record (EPISODE.json). Refuses
    (FactoryEpisodeRefused, nothing started) when a Ready node lacks a required image (S10) or, after an ADMISSIBLE
    admission, when the runner GO cannot be written (authorize_runner). An admission that is not ADMISSIBLE writes no GO
    and is recorded by the lifecycle as REFUSED (nothing started). go_basis: the campaign approval, for campaign episodes."""
    paths = store_mod.paths(store_root)
    plan = common.read_json(plan_path)
    expected = plan.get('expected_episode')
    if not isinstance(expected, dict):
        raise FactoryEpisodeRefused('the plan has no expected_episode binding (prepare it with factory_episode.prepare)')
    kubectl = kubectl or common.Kubectl(environment.get('context'))
    why = node_image_problems(kubectl, required_node_images(plan))
    if why:
        raise FactoryEpisodeRefused('runtime images: %s' % '; '.join(why))
    launch = {'plan_path': plan_path, 'release': release, 'stop_paths': [paths['stop']]}
    approved = os.path.join(store_root, 'approved')
    f02 = any(s.get('family') == 'F02' for s in spec.get('steps') or [])
    # F02 (rules/f02_lane.py, inert until adopted): admission gets the lane inputs; nothing changes for any other family
    fam_inputs = {'F02': f02_lane.admission_inputs(store_root, spec, plan, environment)} if f02 else None
    # held-family lifts are read from the lab store's approved root, where the planner reads them (never the retired ~/day9-ops)
    adm = admission.admit(environment, profile_doc, spec, authorization, contract, mode='FACTORY', safety_policy_record=policy,
                          safety_store=store_root, launch=launch, approved_root=approved, family_inputs=fam_inputs)
    md = adm.get('mode_decision') or {}
    lane_launch = None
    if md.get('execution_admission') == 'ADMISSIBLE':
        # read-only execution preflight in this process's identity, before any runner GO: every check must be VERIFIED
        pf = (preflight_fn(plan_path, release, policy, environment, store_root, kubectl) if preflight_fn else
              _default_preflight(plan_path, release, policy, environment, store_root, kubectl, accept_balloon_risk))
        _record_preflight(plan_path, pf)
        if pf.get('verdict') != 'VERIFIED':
            bad = ['%s %s: %s' % (c['id'], c['status'], c['detail'][:160]) for c in pf.get('checks', []) if c['status'] != 'VERIFIED']
            raise FactoryEpisodeRefused('execution preflight %s (no GO written, nothing started): %s' % (pf.get('verdict'), '; '.join(bad)))
        # the lifecycle gate's own FACTORY projection, evaluated BEFORE the GO consumes the seed (and an F04 lift): a mismatch
        # between admission and the lifecycle refuses here, with nothing consumed (F04-LIVE-2026-11-13-BLOCKED)
        _, proj = admission.lifecycle_projection(adm, spec, environment, policy, store_root, launch)
        if proj.get('execution_admission') != 'ADMISSIBLE':
            raise FactoryEpisodeRefused('the lifecycle admission projection is %r: %s (no GO written, nothing consumed, nothing '
                                        'started)' % (proj.get('execution_admission'), [b['check'] for b in proj['blocking_causes']][:8]))
        if f02 and f02_lane.path_of(spec) in f02_lane.LAUNCHED_PATHS:   # the lanes and DC-1 v2 (review r1 MINOR-2)
            # the seed is checked BEFORE the lane launch (a refused seed never opens one), under the same seed lock as the GO
            from . import planner   # lazy: planner imports campaign, which imports this module
            with planner.seed_lock(store_root):
                seed_why = planner.seed_go_problems(store_root, spec['seed'], _approval(go_basis),
                                                    os.path.dirname(os.path.abspath(plan_path)), None) \
                    if planner._is_seed(spec.get('seed')) else []   # no seed: authorize_runner refuses it below
                if seed_why:
                    raise FactoryEpisodeRefused('runner GO refused before the F02 lane launch (no launch, no GO, nothing started): '
                                                '%s' % '; '.join(seed_why))
                # the bounded, sequential lane: the write-once LAUNCH record comes before the runner GO, or nothing starts
                try:
                    lane_launch = f02_lane.begin(store_root, approved, spec, plan, environment)
                except (f02_lane.LaneRunRefused, OSError, ValueError) as e:
                    raise FactoryEpisodeRefused('%s (no GO written, nothing started)' % e)
                try:
                    authorize_runner(plan_path, spec, environment, authorization, adm, policy, store_root, basis=go_basis)
                except FactoryEpisodeRefused:
                    # never leave an open launch for a refused GO: close it from this run's (absent) evidence, which records
                    # EVIDENCE_INCOMPLETE and halts the lane until an operator decides (fail closed, explicit)
                    try:
                        f02_lane.close(store_root, approved, lane_launch['episode_id'], plan['run_dir'], **_lane_path(lane_launch))
                    except (f02_lane.LaneRunRefused, OSError, ValueError, KeyError):
                        pass
                    raise
        else:
            authorize_runner(plan_path, spec, environment, authorization, adm, policy, store_root, basis=go_basis)
    backend = arena_episode.GuardedArenaBackend(plan_path, release, policy, environment, store_root, paths['writer_lock'],
                                                kubectl=kubectl,
                                                stop_paths=[paths['stop']])
    r = lifecycle.Run(spec, lifecycle_dir, backend, arena_episode.verdict_for(expected), remediation.Policy(),
                      stop_paths=[paths['stop']], execution_mode='FACTORY',
                      factory_inputs={'policy': policy, 'policy_store': store_root, 'launch': launch})
    rec = r.execute(environment, adm)
    if lane_launch is not None:
        # the lane observation comes only from this episode's own sealed evidence (EVIDENCE_INCOMPLETE halts the lane); an
        # exception above leaves the launch open, which refuses every further lane launch (fail closed)
        f02_lane.close(store_root, approved, lane_launch['episode_id'], plan['run_dir'], **_lane_path(lane_launch))
    return rec


def _lane_path(lane_launch):
    """close()'s path keyword for a LAUNCH record that names one (Path A / B); {} otherwise (the historical call)."""
    return {'path': lane_launch['path']} if isinstance(lane_launch, dict) and lane_launch.get('path') else {}


def _release(a):
    """The release inputs. The FACTORY route may opt in to FACTORY_LAB (single-operator) release assurance; the default stays
    INDEPENDENT_REBUILD, and every reproducibility, digest and runtime-identity check runs in both profiles."""
    return {'candidate_path': os.path.abspath(a.release_candidate), 'approved_root': os.path.abspath(a.store),
            'approval_rel': a.release_approval, 'bin_dir': os.path.abspath(a.bin_dir),
            'assurance': getattr(a, 'release_assurance', None) or release_proof.ASSURANCE_INDEPENDENT}


def _portforward(url):
    m = re.match(r'^http://127\.0\.0\.1:([0-9]{2,5})/?$', url or '')
    if not m:
        raise FactoryEpisodeRefused('--prometheus-portforward needs --prometheus-url http://127.0.0.1:<port>')
    return {'namespace': 'arena-observability', 'service': 'svc/arena-prometheus', 'ports': '%s:9090' % m.group(1)}


def main(argv=None):
    """CLI: `cli.py factory-episode prepare ...` writes the guarded plan; `cli.py factory-episode run ...` runs it once.
    Neither creates a cluster; `run` starts the real episode and therefore needs the operator's explicit live authorization."""
    argv = sys.argv[1:] if argv is None else list(argv)
    if argv[:1] == ['preflight']:   # read-only execution preflight of a PREPARED plan (preflight.py)
        from . import preflight
        return preflight.main(argv[1:])
    ap = argparse.ArgumentParser(prog='odys-factory factory-episode')
    sub = ap.add_subparsers(dest='cmd', required=True)
    for name in ('prepare', 'run'):
        p = sub.add_parser(name)
        p.add_argument('--store', required=True, help='operator store root (store.py)')
        p.add_argument('--environment', required=True, help='stamped environment.json from `cli.py discover`')
        p.add_argument('--spec', required=True, help='the signed experiment spec')
        p.add_argument('--policy', required=True, help='the ADOPTED policy file in the store')
        p.add_argument('--release-candidate', required=True)
        p.add_argument('--release-approval', required=True, help='GO record path relative to --store (approved/...)')
        p.add_argument('--bin-dir', required=True, help='installed release binaries')
        p.add_argument('--release-assurance', choices=release_proof.ASSURANCE_PROFILES, default=release_proof.ASSURANCE_INDEPENDENT,
                       help='FACTORY_LAB: accept a single-operator lab authorization (release_proof.py lab-authorize) for this '
                            'disposable cluster; default INDEPENDENT_REBUILD (second-party GO)')
    p = sub.choices['prepare']
    p.add_argument('--targets', required=True, help='live.Config targets document (factory-target output) for this world')
    p.add_argument('--world-bundle-sha256', required=True, help='factory-target world_bundle')
    p.add_argument('--min-running-containers', required=True, type=int, help='factory-target service_count + 2')
    p.add_argument('--scenario', choices=('E2', 'E5', 'E3', 'E4'),
                   help='optional: E5 instead of E2 for a one-step spec; a two-step spec is E3/E4 by its timeline')
    p.add_argument('--provider-opt-in', help='operator name opting this episode in to its F07-F09 provider actuator(s)')
    p.add_argument('--episode-id', required=True)
    p.add_argument('--seed', required=True, type=int)
    p.add_argument('--prometheus-url', required=True)
    p.add_argument('--kubectl', required=True, help='absolute kubectl path on this Linux host')
    p.add_argument('--run-dir', required=True, help='a NEW directory for this one run')
    p.add_argument('--prometheus-portforward', action='store_true',
                   help='let the runner port-forward infra/arena-observability svc/arena-prometheus to the --prometheus-url port')
    p.add_argument('--bad-deploy-allow', help='F-BAD-DEPLOY only: JSON {deployment, container, image_reference, image_digest}')
    p = sub.choices['run']
    p.add_argument('--plan', required=True, help='<run-dir>/PLAN.json')
    p.add_argument('--profile', required=True, help='profile JSON (or built-in profile id)')
    p.add_argument('--authorization', required=True, help='the operator authorization record for this spec')
    p.add_argument('--lifecycle-dir', required=True, help='a NEW directory for the lifecycle record')
    a = ap.parse_args(argv)
    env, spec, policy = common.read_json(a.environment), common.read_json(a.spec), common.read_json(a.policy)
    try:
        if a.cmd == 'prepare':
            inputs, plan = prepare(a.store, env, spec, _release(a), policy, a.targets, a.episode_id, a.seed,
                                   a.world_bundle_sha256, a.prometheus_url, a.run_dir, a.kubectl, a.min_running_containers,
                                   scenario=a.scenario, provider_opt_in=a.provider_opt_in,
                                   prometheus_portforward=_portforward(a.prometheus_url) if a.prometheus_portforward else None,
                                   bad_deploy_allow=common.read_json(a.bad_deploy_allow) if a.bad_deploy_allow else None)
            print(json.dumps({'status': plan['status'], 'reasons': plan.get('reasons'), 'run_dir': plan.get('run_dir'),
                              'route': inputs['route'], 'admission': inputs['admission'],
                              'expected_episode': plan.get('expected_episode')}, indent=1, sort_keys=True))
            return 0 if plan['status'] == 'PREPARED' else 3
        from . import profile as prof
        b = prof.builtin_profiles()
        rec = run(a.store, env, b[a.profile] if a.profile in b else prof.load(a.profile), spec, common.read_json(a.authorization),
                  _release(a), policy, os.path.abspath(a.plan), a.lifecycle_dir)
        print(json.dumps({k: rec.get(k) for k in ('outcome', 'workflow_status', 'episode_result', 'experiment_success', 'cleanup')},
                         indent=1, sort_keys=True, default=str))
        return 0 if rec.get('experiment_success') else 4
    except (FactoryEpisodeRefused, family_inputs.FamilyInputsRefused, arena_episode.BackendRefused) as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3


if __name__ == '__main__':
    sys.exit(main())
