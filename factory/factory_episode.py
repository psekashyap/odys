"""FACTORY episode driver (generalization mission; odys.factory.v2.factory-episode.v1).

Prepares and runs ONE receipt-free FACTORY episode by composing the existing components only:

  prepare()  family_inputs.factory_episode_launch (the `arena-gate factory-run` experiment: no Gate-A receipt, no launch_episode,
             no admit-tool admit) -> launch_prep.prepare(guarded=True, experiment=..., expected=...) over a runner base config
             derived from the DISCOVERED environment (runner_base) instead of a historical stage template.
  run()      admission.admit(mode='FACTORY', launch=...) -> lifecycle.Run(execution_mode='FACTORY', factory_inputs=...) with
             arena_episode.GuardedArenaBackend and arena_episode.verdict_for(expected). Admission re-verifies the build, the
             safety policy and the prepared plan at the boundary; the backend re-verifies again, takes the store's
             WRITER.lock, starts only the staged runner (guard-first barrier), honours STOP and verifies cleanup read-only.

What governs a FACTORY episode (nothing here relaxes it): the owned cluster (verified by the caller), the build and its
installed digests, the safety policy in force, guard v5 and its ceilings, the startup barrier,
the single writer lock, STOP, the bounded wall clock, the arena executor's own fault TTL / recovery / cleanup, and the Go
FACTORY_EPISODE checks (F1-F6 only, parameters, target, world, build, cluster, duration). It makes no qualification claim.

The historical template (factory/smoke/tests/fixtures/templates/F05/config/RUNNER.json) is NOT used: it pins
kind-arena-day9, /usr/local/bin/kubectl, fixed node names and cluster UID, a retired-GCP image and ~/day9-ops paths.
"""
import argparse
import json
import os
import re
import sys
import time

from . import admission, arena_episode, build_manifest, common, families, family_inputs, launch_prep, lifecycle, remediation, safety_policy
from . import spec as specmod
from . import store as store_mod
from .rules import f02_screen, f04_bounded_lock

SCHEMA = common.schema('factory-episode')
REPO = os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), '..'))
FRONT_DOOR = 'svc-000'   # arena/internal/worldgen frontDoorName: every generated world's front door
RUNTIME_CONTAINERS = ['arena-node', 'arena-traffic', 'arena-trace-sink']
HEARTBEAT_STALE_S = 45   # runner-only monitor-loss window (no policy limit exists for it; P3 launch_prep note)
# abort_wait_s / cleanup_wait_s have no policy (layer-B) limit; guard_config takes them from the stage template and requires
# 0 < v <= policy guard.teardown_timeout_s. The V1 stage templates used 600 s; FACTORY uses that, capped at the policy bound.
UNWIND_WAIT_S = 600
OPERATOR_GO = 'OPERATOR-GO.json'   # <run_dir>/OPERATOR-GO.json: the runner's per-step GO (authorize_runner)
# the arena-gate run evidence roots (formerly mirrored from d9live runEvidenceRoots): the arena-gate roots that must pre-exist (env key -> family_inputs root)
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
    if not spec.get('steps') and isinstance(spec.get('control'), dict):
        # a healthy control: no step, its exact executor token (E1/v15..17) bound by the spec, and no fault in the targets
        c, token = spec['control'], spec.get('executor_scenario')
        cs = family_inputs.CONTROL_SCENARIOS.get(token)
        if not cs or c.get('executor_scenario') != token or c.get('kind') != cs['control']:
            raise FactoryEpisodeRefused('the control spec names executor scenario %r / control %r, not one of %s' % (
                token, c.get('kind'), sorted(family_inputs.CONTROL_SCENARIOS)))
        if scenario not in (None, token):
            raise FactoryEpisodeRefused('the control spec binds executor scenario %s, not %s' % (token, scenario))
        if ((targets.get('episode') or {}).get('faults')) or {}:
            raise FactoryEpisodeRefused('a healthy control binds no fault, the targets document names %s' % sorted(
                targets['episode']['faults']))
        return token, []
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
    return {'guard': os.path.join(repo, build_manifest.GUARD_PY), 'runner': os.path.join(repo, build_manifest.RUNNER_PY),
            'barrier': os.path.join(repo, build_manifest.BARRIER_PY)}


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
                                    'verified bad image (Dockerfile.bad-deploy, IMAGE-VERIFY / NODES-VERIFY)')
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


def bound_profile(spec, profile_doc=None):
    """The profile document the spec binds (profile_id and sha256): the one given, else the built-in of that id. Refused when
    neither hashes to the spec's binding: the profile is never guessed."""
    from . import profile as prof
    b = (spec.get('profile') or {}) if isinstance(spec, dict) else {}
    if profile_doc is not None:
        if prof.profile_sha256(profile_doc) != b.get('sha256'):
            raise FactoryEpisodeRefused('the given profile document does not hash to the spec\'s profile binding %s'
                                        % str(b.get('sha256'))[:12])
        return profile_doc
    doc = prof.builtin_profiles().get(b.get('profile_id'))
    if doc is None or prof.profile_sha256(doc) != b.get('sha256'):
        raise FactoryEpisodeRefused('the spec binds profile %r (sha256 %s), which is not a built-in profile: pass its document '
                                    '(--profile) or the BRAIN_5S choice explicitly' % (b.get('profile_id'), str(b.get('sha256'))[:12]))
    return doc


def prepare(store_root, environment, spec, release, policy, targets_path, episode_id, episode_seed, world_bundle_sha256,
            prometheus_url, run_dir, kubectl, min_running_containers, scenario=None, prometheus_portforward=None, repo=REPO,
            bad_deploy_allow=None, experiment_options=None, experiment_options_sha256=None,
            pre_injection_gate=None, pre_injection_gate_sha256=None, brain_plane_5s=None, extra_stop_paths=(), profile_doc=None,
            brain_live_dir=None, intervention_audit_dir=None):
    """Returns (inputs, plan). plan['status'] is PREPARED or REFUSED (launch_prep's own record). The faults, services and
    parameters come from the spec (spec_route); scenario only chooses E5 over E2 for a one-step spec. brain_plane_5s: None
    (every route's default) derives the BRAIN_5S plane from the profile the spec binds (bound_profile, family_inputs.
    brain_plane_5s_for); True / False overrides it. extra_stop_paths:
    further STOP latches (absolute; the cluster's own, `odys stop`) bound into the plan beside the store's: every reader of
    the plan's stop_paths (barrier, preflight, backend) honours them.
    brain_live_dir / intervention_audit_dir (the live remediation loop, INTERFACES §5; local_env.live_lane_inputs(home) gives
    both for a cluster home): sealed into experiment_env as ARENA_BRAIN_LIVE_DIR (with ARENA_BRAIN_LIVE_CADENCE_S=15) and
    ODYS_INTERVENTION_AUDIT_DIR (family_inputs.factory_episode_launch); None adds no key."""
    if brain_plane_5s is None:
        brain_plane_5s = family_inputs.brain_plane_5s_for(bound_profile(spec, profile_doc))
    paths = store_mod.paths(store_root)
    cand = common.read_json(release['manifest_path'])
    targets = common.read_json(targets_path)
    scenario, actuators = spec_route(spec, targets, scenario)
    inputs = family_inputs.factory_episode_launch(
        run_dir, cand, policy, actuators, scenario, episode_id, episode_seed, targets_path, world_bundle_sha256,
        (environment.get('cluster') or {}).get('uid'), environment.get('context'), prometheus_url,
        experiment_options=experiment_options, experiment_options_sha256=experiment_options_sha256,
        pre_injection_gate=pre_injection_gate, pre_injection_gate_sha256=pre_injection_gate_sha256,   # F02 / DC-1 only
        brain_plane_5s=brain_plane_5s,   # dual-cadence BRAIN_5S: sealed experiment_env
        brain_live_dir=brain_live_dir, intervention_audit_dir=intervention_audit_dir)   # the live loop's lane: sealed too
    lim = safety_policy.effective_limits(policy)['limits']
    base = runner_base(environment, targets, kubectl, min_running_containers,
                       lim['guard.floors.disk_free_min_gib'], min(UNWIND_WAIT_S, lim['guard.teardown_timeout_s']),
                       prometheus_portforward=prometheus_portforward, actuators=actuators, bad_deploy_allow=bad_deploy_allow)
    base['prometheus_url'] = prometheus_url
    # The runner refuses a live step without a GO file for exactly this RUNNER.json (hash and step). Its path is declared
    # here, before RUNNER.json is hashed into the plan; only run() writes it, mechanically, after FACTORY admission and the
    # execution preflight (authorize_runner).
    base['operator_go'] = os.path.join(os.path.abspath(run_dir), OPERATOR_GO)
    # arena-gate requires its four private evidence roots to exist before it starts (its writers create only the final
    # 'worlds'/'episodes' component, without parents, through safefs); the V1 runner made them (d9live runEvidenceRoots).
    # The release-pinned runner creates make_dirs fresh (os.makedirs, exist_ok=False) inside the 0700 state dir.
    base['make_dirs'] = evidence_root_dirs(run_dir)
    plan = launch_prep.prepare(spec, environment, release, policy, store_root, 'episode', inputs['namespace'],
                               '%s-EPISODE' % episode_id.upper(), base, tool_sources(repo), run_dir, guarded=True,
                               experiment=inputs['experiment'], stop_paths=[paths['stop']] + list(extra_stop_paths),
                               expected=inputs['expected_evidence'], action_lock=paths['action_lock'])
    return inputs, plan


def runner_go_problems(plan_path, spec, environment, adm, policy, store_root, now=None):
    """Reasons the mechanical runner GO must NOT be written (empty = it may). Re-verified here, independently of the caller:
    - FACTORY admission is ADMISSIBLE with execution safety VERIFIED, for exactly this spec;
    - the plan is a stamped PREPARED plan for this spec, seed and cluster; its staged RUNNER.json is the hashed one, is live
      and declares exactly <run_dir>/OPERATOR-GO.json, which does not exist yet; no STOP latch is present;
    - an episode that concerns F04 stages exactly the bounded-lock lane (rules/f04_bounded_lock.launch_problems)."""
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
    if not isinstance(spec.get('seed'), int) or isinstance(spec.get('seed'), bool):
        why.append('the spec has no integer seed')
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
    if f04_bounded_lock.is_f04(spec, run_dir):   # the bounded-lock lane, re-read from the staged, re-hashed inputs
        try:
            why += ['F04: %s' % w for w in f04_bounded_lock.launch_problems(plan_path, spec)]
        except Exception as e:   # noqa: BLE001 - an F04 launch that cannot be checked is refused
            why.append('F04: the bounded-lock launch checks could not be completed: %s: %s (fail closed)' % (type(e).__name__, e))
    return why


def authorize_runner(plan_path, spec, environment, adm, policy, store_root, now=None):
    """Write the immutable, hash-bound runner GO (0444, never overwritten) or raise FactoryEpisodeRefused (nothing written).
    It is the mechanical consequence of a FACTORY admission on an owned cluster, not an approval.
    Seed protection (SEED-STREAM-V1): under the store's seed lock, every GO check is re-run, the seed is refused if any earlier
    record consumed it (ledger, stream CONSUMED, or a started run directory; planner.seed_go_problems), and CONSUMED is
    recorded BEFORE the GO file is created, in the same critical section. Two plans of one seed made before either ran can
    therefore never both run. A failure after CONSUMED leaves the seed excluded and listed by `odys factory streams` as
    consumed without a GO."""
    from . import planner   # lazy: planner imports campaign, which imports this module
    try:
        with planner.seed_lock(store_root):
            return _authorize_locked(planner, plan_path, spec, environment, adm, policy, store_root, now)
    except OSError as e:   # the seed lock, the plan or RUNNER.json could not be read: refused, never an uncaught error
        raise FactoryEpisodeRefused('runner GO refused (no GO written, nothing started): %s: %s' % (type(e).__name__, e))


def _authorize_locked(planner, plan_path, spec, environment, adm, policy, store_root, now):
    run_dir = os.path.dirname(os.path.abspath(plan_path))
    path = os.path.join(run_dir, OPERATOR_GO)
    now = time.time() if now is None else now
    why = runner_go_problems(plan_path, spec, environment, adm, policy, store_root, now=now)
    if not why and planner._is_seed(spec.get('seed')):
        why += planner.seed_go_problems(store_root, spec['seed'], None, run_dir, None)
    if why:
        raise FactoryEpisodeRefused('runner GO refused (no GO written, nothing started): %s' % '; '.join(why))
    rc_path = os.path.join(run_dir, 'config', 'RUNNER.json')
    rc = common.read_json(rc_path)
    rec = {'schema': GO_SCHEMA, 'config_sha256': common.sha256_file(rc_path), 'step': rc['step'],
           'plan_sha256': common.sha256_file(plan_path), 'spec_sha256': specmod.spec_sha256(spec), 'seed': spec['seed'],
           'namespace': rc.get('namespace'), 'cluster_uid': (environment.get('cluster') or {}).get('uid'),
           'basis': {'kind': 'OWNED_CLUSTER'},
           'admission': {'execution_admission': adm['mode_decision']['execution_admission'], 'legacy_verdict': adm.get('verdict')},
           'written_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(now)),
           'written_by': 'factory_episode.authorize_runner: mechanical, after FACTORY admission and the execution preflight'}
    ep = (common.read_json(plan_path).get('expected_episode') or {}).get('episode_id')
    try:
        rec['seed_consumption'] = planner.record_go_consumption(store_root, spec['seed'], ep, run_dir, None)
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


def _default_preflight(plan_path, release, policy, environment, store_root, kubectl):
    from . import preflight
    return preflight.run_preflight(plan_path, release, policy, environment, store_root, kubectl=kubectl)


def _record_preflight(plan_path, pf):
    """<run_dir>/PREFLIGHT-<n>.json (0444, never overwritten): the preflight evidence of each run() call on this plan."""
    run_dir = os.path.dirname(os.path.abspath(plan_path))
    n = 1
    while os.path.lexists(os.path.join(run_dir, 'PREFLIGHT-%d.json' % n)):
        n += 1
    fd = os.open(os.path.join(run_dir, 'PREFLIGHT-%d.json' % n), os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o444)
    with os.fdopen(fd, 'w') as f:
        json.dump(pf, f, indent=1, sort_keys=True, default=str)


def record_f02_amplification(store_root, environment, release, plan, plan_path):
    """After an F02 episode: measure its amplification from the sealed stage and record it for this build on this cluster
    (rules/f02_screen.record_episode), so later F02 plans use A = max(6.43, measured). The build and cluster are the ones the
    planner read A for (planner.write_inputs: the build manifest's build_id, the environment's cluster uid). The result is
    written to <run_dir>/F02-AMPLIFICATION.json (write-once). Never raises: the finished run is never masked."""
    run_dir = os.path.dirname(os.path.abspath(plan_path))
    try:
        build_id = build_manifest.load(release['manifest_path']).get('build_id')
    except (build_manifest.BuildRefused, OSError, ValueError, KeyError, TypeError) as e:
        out = {'status': 'NOT_MEASURED', 'problems': ['the build manifest is unreadable: %s' % e]}
    else:
        out = f02_screen.record_episode(store_root, build_id, (environment.get('cluster') or {}).get('uid') or 'unknown', run_dir,
                                        (plan.get('expected_episode') or {}).get('episode_id'))
    try:
        common.write_once(os.path.join(run_dir, 'F02-AMPLIFICATION.json'), dict(out, schema=common.schema('f02-amplification-result')),
                          mode=0o444)
    except (OSError, ValueError):
        pass
    return out


def run(store_root, environment, profile_doc, spec, release, policy, plan_path, lifecycle_dir, kubectl=None,
        contract=None, preflight_fn=None, world_access=None):
    """Admit in FACTORY and run the prepared plan once. Returns the stamped lifecycle record (EPISODE.json). Refuses
    (FactoryEpisodeRefused, nothing started) when a Ready node lacks a required image (S10) or, after an ADMISSIBLE
    admission, when the execution preflight does not verify or the runner GO cannot be written (authorize_runner). An
    admission that is not ADMISSIBLE writes no GO and is recorded by the lifecycle as REFUSED (nothing started).
    world_access (local_env.WorldRbac): the executor's least-privilege RBAC in the episode's world, granted by the backend
    once the world namespace exists and removed, verified, in its cleanup. After an F02 episode its measured amplification
    is recorded (record_f02_amplification)."""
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
    f02 = any(s.get('family') == 'F02' for s in spec.get('steps') or [])
    fam_inputs = {'F02': f02_screen.admission_inputs(plan)} if f02 else None
    adm = admission.admit(environment, profile_doc, spec, contract, mode='FACTORY', safety_policy_record=policy,
                          safety_store=store_root, launch=launch, family_inputs=fam_inputs)
    md = adm.get('mode_decision') or {}
    if md.get('execution_admission') == 'ADMISSIBLE':
        # read-only execution preflight in this process's identity, before any runner GO: every check must be VERIFIED
        pf = (preflight_fn(plan_path, release, policy, environment, store_root, kubectl) if preflight_fn else
              _default_preflight(plan_path, release, policy, environment, store_root, kubectl))
        _record_preflight(plan_path, pf)
        if pf.get('verdict') != 'VERIFIED':
            bad = ['%s %s: %s' % (c['id'], c['status'], c['detail'][:160]) for c in pf.get('checks', []) if c['status'] != 'VERIFIED']
            raise FactoryEpisodeRefused('execution preflight %s (no GO written, nothing started): %s' % (pf.get('verdict'), '; '.join(bad)))
        # the lifecycle gate's own FACTORY projection, evaluated BEFORE the GO consumes the seed: a mismatch between admission
        # and the lifecycle refuses here, with nothing consumed
        _, proj = admission.lifecycle_projection(adm, spec, environment, policy, store_root, launch)
        if proj.get('execution_admission') != 'ADMISSIBLE':
            raise FactoryEpisodeRefused('the lifecycle admission projection is %r: %s (no GO written, nothing consumed, nothing '
                                        'started)' % (proj.get('execution_admission'), [b['check'] for b in proj['blocking_causes']][:8]))
        authorize_runner(plan_path, spec, environment, adm, policy, store_root)
    stops = list(dict.fromkeys([paths['stop']] + [x for x in plan.get('stop_paths') or [] if isinstance(x, str) and os.path.isabs(x)]))
    backend = arena_episode.GuardedArenaBackend(plan_path, release, policy, environment, store_root, paths['writer_lock'],
                                                kubectl=kubectl, stop_paths=stops, world_access=world_access)
    r = lifecycle.Run(spec, lifecycle_dir, backend, arena_episode.verdict_for(expected), remediation.Policy(),
                      stop_paths=stops, execution_mode='FACTORY',
                      factory_inputs={'policy': policy, 'policy_store': store_root, 'launch': launch})
    rec = r.execute(environment, adm)
    if f02 and getattr(backend, 'proc', None) is not None:     # the runner started: there is a stage to measure
        record_f02_amplification(store_root, environment, release, plan, plan_path)
    return rec


def _release(a):
    """The build inputs of a run: the build manifest and the installed executables."""
    return {'manifest_path': os.path.abspath(a.build_manifest), 'bin_dir': os.path.abspath(a.bin_dir)}


def _portforward(url):
    m = re.match(r'^http://127\.0\.0\.1:([0-9]{2,5})/?$', url or '')
    if not m:
        raise FactoryEpisodeRefused('--prometheus-portforward needs --prometheus-url http://127.0.0.1:<port>')
    return {'namespace': 'arena-observability', 'service': 'svc/arena-prometheus', 'ports': '%s:9090' % m.group(1)}


def main(argv=None):
    """CLI: `cli.py factory-episode prepare ...` writes the guarded plan; `cli.py factory-episode run ...` runs it once.
    Neither creates a cluster; `run` starts the real episode on the cluster the environment record names."""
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
        p.add_argument('--policy', help='the safety policy file (default: the policy in force, safety_policy.path())')
        p.add_argument('--build-manifest', default=build_manifest.paths()['manifest'], help='the BUILD-MANIFEST.json of `odys setup`')
        p.add_argument('--bin-dir', default=build_manifest.paths()['bin'], help='the built executables')
    p = sub.choices['prepare']
    p.add_argument('--targets', required=True, help='live.Config targets document (factory-target output) for this world')
    p.add_argument('--world-bundle-sha256', required=True, help='factory-target world_bundle')
    p.add_argument('--min-running-containers', required=True, type=int, help='factory-target service_count + 2')
    p.add_argument('--scenario', choices=('E2', 'E5', 'E3', 'E4'),
                   help='optional: E5 instead of E2 for a one-step spec; a two-step spec is E3/E4 by its timeline')
    p.add_argument('--episode-id', required=True)
    p.add_argument('--seed', required=True, type=int)
    p.add_argument('--prometheus-url', required=True)
    p.add_argument('--kubectl', required=True, help='absolute kubectl path on this Linux host')
    p.add_argument('--run-dir', required=True, help='a NEW directory for this one run')
    p.add_argument('--prometheus-portforward', action='store_true',
                   help='let the runner port-forward infra/arena-observability svc/arena-prometheus to the --prometheus-url port')
    p.add_argument('--bad-deploy-allow', help='F-BAD-DEPLOY only: JSON {deployment, container, image_reference, image_digest}')
    p.add_argument('--profile', help='the profile JSON (or built-in profile id) the spec binds; default: the built-in of its id')
    p = sub.choices['run']
    p.add_argument('--plan', required=True, help='<run-dir>/PLAN.json')
    p.add_argument('--profile', required=True, help='profile JSON (or built-in profile id)')
    p.add_argument('--lifecycle-dir', required=True, help='a NEW directory for the lifecycle record')
    a = ap.parse_args(argv)
    env, spec, policy = common.read_json(a.environment), common.read_json(a.spec), safety_policy.load(a.policy)
    from . import profile as prof
    b = prof.builtin_profiles()
    try:
        if a.cmd == 'prepare':
            inputs, plan = prepare(a.store, env, spec, _release(a), policy, a.targets, a.episode_id, a.seed,
                                   a.world_bundle_sha256, a.prometheus_url, a.run_dir, a.kubectl, a.min_running_containers,
                                   scenario=a.scenario,
                                   prometheus_portforward=_portforward(a.prometheus_url) if a.prometheus_portforward else None,
                                   bad_deploy_allow=common.read_json(a.bad_deploy_allow) if a.bad_deploy_allow else None,
                                   profile_doc=(b[a.profile] if a.profile in b else prof.load(a.profile)) if a.profile else None)
            print(json.dumps({'status': plan['status'], 'reasons': plan.get('reasons'), 'run_dir': plan.get('run_dir'),
                              'route': inputs['route'], 'admission': inputs['admission'],
                              'expected_episode': plan.get('expected_episode')}, indent=1, sort_keys=True))
            return 0 if plan['status'] == 'PREPARED' else 3
        rec = run(a.store, env, b[a.profile] if a.profile in b else prof.load(a.profile), spec,
                  _release(a), policy, os.path.abspath(a.plan), a.lifecycle_dir)
        print(json.dumps({k: rec.get(k) for k in ('outcome', 'workflow_status', 'episode_result', 'experiment_success', 'cleanup')},
                         indent=1, sort_keys=True, default=str))
        return 0 if rec.get('experiment_success') else 4
    except (FactoryEpisodeRefused, family_inputs.FamilyInputsRefused, arena_episode.BackendRefused) as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3


if __name__ == '__main__':
    sys.exit(main())
