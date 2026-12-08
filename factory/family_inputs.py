"""Portable launch inputs for one guarded arena episode stage (P4; replaces the F06 smoke's historical template directory).

episode_launch() builds the experiment spec for launch_prep.prepare(guarded=True, experiment=...): the unchanged pinned launcher
tools/runner/launch_episode.py ("runner.py's experiment for every D9 episode") with a LAUNCH.json in exactly its
contract (day8-live02.launch-v2.v1: identities, roots, receipts, expected binding and world), derived only from:
  - the release candidate: arena-gate / admit-tool digests and the source revision;
  - a QUALIFIED actuator receipt (arena.fault.qualification.receipt.v1) produced by `arena-gate qualify` on THIS build and
    cluster (Gate A: the six-step exact-ID actuator harness - prepare, inject, observe actuation, observe effect, recover, verify
    recovery). The receipt is actuator-mechanism safety admission, not research qualification; it is re-validated here against
    the release and the cluster, and again by launch_episode and admit-tool admit. It is never fabricated or bypassed;
  - the factory-target targets document and its world-bundle identity (the world the episode will generate from its seed).
Every path in LAUNCH.json is the final staged path inside the prepared run dir, so the inputs are only usable by that one plan.
The episode environment keys are the existing F06 builder's (factory/smoke/f06_smoke.py episode_env), with every D9
pilot/production key empty and application remediation OFF.

Two launch routes (generalization mission):
  QUALIFY  episode_launch() above: launch_episode + admit-tool admit + `arena-gate run`, which require a QUALIFIED Gate-A receipt.
           Unchanged; it is research qualification and stays available.
  FACTORY  factory_episode_launch(): `arena-gate factory-run` directly, with NO receipt, NO launch_episode and NO admit-tool admit.
           The actuator is admitted by direct checks instead (the Go FACTORY_EPISODE gate, arena/cmd/arena-gate/factoryrun.go):
           an F1-F6 actuator with a registered definition, its bound parameters, its target's provider kind and world service,
           the expected world bundle, the built executable and revision, the discovered cluster, and a maximum run taken
           from the safety policy (wallclock.episode_max_s). Provider actuators (F07-F09: Kafka, RabbitMQ, MinIO) run like the
           others; F04 runs only as the one fault of an E2 episode. Scenarios: E2 / E5 (one fault), E3 (independent) and E4
           (causal chain).
Both routes bind the expected episode (F3): expected_episode() names the episode id, seed, faults and the namespace the
executor will create (arena-<episode id>, materialize.EpisodeNamespace); launch_prep.prepare(expected=...) refuses a plan
whose namespace or experiment argv / LAUNCH.json disagree, and the guarded backend and the verdict compare the executor's own
records against it.

What this does NOT build: the Gate-A qualification stage inputs. A family's Gate-A driver needs family-specific safety inputs
(for F-BAD-DEPLOY: the bad-image recipe build, IMAGE-VERIFY and NODES-VERIFY records, live UID binding of the owned Deployment;
qualification_driver.py). Those come from the operator's environment and are reported as a blocker, not synthesised.
"""
import json
import os
import re

from . import build_manifest, common, executor_config, safety_policy

RECEIPT_SCHEMA = 'arena.fault.qualification.receipt.v1'
LAUNCH_SCHEMA = 'day8-live02.launch-v2.v1'
ACTUATOR_RE = re.compile(r'^F-[A-Z0-9-]{2,40}$')
ID_RE = re.compile(r'^[a-z0-9][a-z0-9._-]{0,94}$')
SCENARIOS = ('E1', 'E2', 'E3', 'E4', 'E5')
REMEDIATION_ENV = 'ARENA_FACTORY_AUTO_REMEDIATION'
# f06_smoke.episode_env keys: the run roots under the stage, and every D9 pilot / production / diagnostic key empty.
EMPTY_KEYS = ('ARENA_FACTORY_V4_CONTEXT', 'ARENA_D9_PILOT_AUTHORITY', 'ARENA_D9_PILOT_AUTHORITY_SHA256', 'ARENA_D9_SLOT_GATE_A_RECEIPT',
              'ARENA_D9_CLUSTER_UID', 'ARENA_DIAGNOSTIC_MINIO_IMAGE', 'ARENA_EPISODE_PG_ROUTE')
# Dual-cadence BRAIN_5S plane (arena R2, cmd/arena-gate brain_plane_5s.go: unset, empty or 'off' is OFF; 'on' is ON). It is NOT
# in EMPTY_KEYS, so every OFF launch env is byte-identical to before; an ambient value never reaches the executor because the
# guarded backend starts the runner without it (arena_episode.runner_env). A FACTORY episode is ON only through
# factory_episode_launch(brain_plane_5s=True), which writes 'on' into the sealed experiment_env (RUNNER.json / PLAN.json, under
# the GO's config_sha256). The arena-gate of this checkout implements the control (brain_plane_5s.go).
BRAIN_PLANE_5S_ENV = 'ARENA_BRAIN_PLANE_5S'
# The live lane and the executor's intervention audit (INTERFACES §5, §4): sealed in experiment_env only when the caller passes
# them (factory_episode_launch(brain_live_dir=, intervention_audit_dir=)), never ambient (arena_episode.runner_env blanks them).
# The lane cadence is one fixed timing for every episode in every mode (INTERFACES §6).
BRAIN_LIVE_DIR_ENV = 'ARENA_BRAIN_LIVE_DIR'
BRAIN_LIVE_CADENCE_ENV = 'ARENA_BRAIN_LIVE_CADENCE_S'
INTERVENTION_AUDIT_DIR_ENV = 'ODYS_INTERVENTION_AUDIT_DIR'
BRAIN_LIVE_CADENCE_S = 15

ROOT_KEYS = {'ARENA_WORLD_ARTIFACT_ROOT': 'world-artifacts', 'ARENA_EPISODE_TELEMETRY_ROOT': 'telemetry', 'ARENA_EPISODE_LOG_ROOT': 'logs',
             'ARENA_EPISODE_PROOF_ROOT': 'proof', 'ARENA_EPISODE_JOURNAL_DIR': 'journal', 'ARENA_EPISODE_ARCHIVE_DIR': 'archive',
             'ARENA_DATASET_DIR': 'dataset'}


# F1-F6: the CONTRACT_VERIFIED actuators (arena/internal/fault/actuator Registrations); FACTORY admits only these.
FACTORY_ACTUATORS = ('F-POD-CRASH', 'F-SERVICE-LATENCY', 'F-ERROR-RATE', 'F-PG-LOCK-CONTENTION', 'F-REDIS-LATENCY', 'F-BAD-DEPLOY')
# IMPLEMENTED_UNVERIFIED provider actuators: FACTORY-selectable like F1-F6, with no opt-in (V1 results do not transfer).
PROVIDER_ACTUATORS = ('F-KAFKA-CONSUMER-SLOWDOWN', 'F-RABBIT-CONSUMER-SLOWDOWN', 'F-MINIO-LATENCY')
# 0 faults: the healthy controls (CONTROL_SCENARIOS); 1: E2/E5; 2: E3 independent, E4 causal chain (cause first)
FACTORY_SCENARIOS = {0: ('E1/v15', 'E1/v16', 'E1/v17'), 1: ('E2', 'E5'), 2: ('E3', 'E4', 'E3/v10', 'E4/v11')}
# The healthy controls' exact executor tokens (arena-gate factory-run E1/v15, E1/v16, E1/v17: episodeharness
# FactoryHealthyVersion, FactoryHarmlessDeployVersion, FactoryTrafficSurgeVersion): zero faults, the world's own load-profile
# plan, the fixed 17 min window; control: the no-fault action the executor performs (healthycontrol.Kind). The smallest
# declared maximum run: the 17 min window + 3 min grace + 1 min recovery observation (factoryTimeline) + 5 min cleanup.
CONTROL_SCENARIOS = {'E1/v15': {'control': 'NONE', 'min_max_run_s': 1560},
                     'E1/v16': {'control': 'HARMLESS_ROLLOUT', 'min_max_run_s': 1560},
                     'E1/v17': {'control': 'TRAFFIC_SURGE', 'min_max_run_s': 1560}}
# Exact versioned executor scenario tokens (arena-gate factory-run factoryScenarioToken, release candidate v10):
# base shape, the second member the executor requires (E3/v10: the F01
# CONTROLLER_RECONCILE member; E4/v11: the F01 effect), and the smallest declared maximum run the executor admits
# (factoryTimeline + cleanupTimeout over the fixed 17 min window, INTERFACES-2: E3/v10 17 + 3 grace + 1 recovery observation =
# 21 m + 5 m, E4/v11 17 + 5 grace + 1 = 23 m + 5 m). Nothing else is a versioned token.
VERSIONED_SCENARIOS = {'E3/v10': {'base': 'E3', 'second_actuator': 'F-POD-CRASH', 'min_max_run_s': 1560},
                       'E4/v11': {'base': 'E4', 'second_actuator': 'F-POD-CRASH', 'min_max_run_s': 1680}}
# The build of this checkout implements both versioned tokens: arena-gate factory-run accepts them (factoryrun.go).
# The run-level pre-injection screen gate (ARENA_FACTORY_PRE_INJECTION_GATE, schema arena.factory.pre-injection-screen.v1) and
# the exact command lines it admits (arena/cmd/arena-gate/pre_injection_gate.go gateTokenProblem): `E2 F-SERVICE-LATENCY`
# (ordinary F02, V2-F02:E2/v1) and `E4/v11 F-SERVICE-LATENCY F-POD-CRASH` (DC-1, V2-DC-1:F02>F01/v2). The arena-gate built
# from this checkout implements it; every other token or member order is refused, before anything is staged.
GATE_SHAPES = {'E2': ('F-SERVICE-LATENCY',), 'E4/v11': ('F-SERVICE-LATENCY', 'F-POD-CRASH')}


def brain_plane_5s_for(profile_doc):
    """The default BRAIN_5S choice for a world of this profile: on when the profile scrapes at least as often as the plane's
    step (arena liveenv BrainMetricStep = the deployed scrape interval, executor_config.RUNTIME_SCRAPE_INTERVAL_S), so each
    point is one scrape. The models' within-window features need it; a coarser view is CADENCE_MISMATCH for them."""
    return profile_doc['telemetry']['scrape_interval_s'] <= executor_config.RUNTIME_SCRAPE_INTERVAL_S


def sealed_dir_problem(what, value):
    """None when value is a plain absolute directory path that can be sealed into experiment_env as it is: normalized (no
    '.', '..', '//' or trailing '/'), no launch_prep token braces, no control characters."""
    if not (isinstance(value, str) and value and os.path.isabs(value) and os.path.normpath(value) == value
            and value.count('/') == len([p for p in value.split('/') if p]) and not re.search(r'[{}\x00-\x1f\x7f]', value)):
        return '%s must be a plain absolute path (got %r)' % (what, value)
    return None


def brain_plane_5s_problem(value, revision=None):
    """None when the BRAIN_5S choice is admissible (exactly True or False: the executor of this checkout implements it)."""
    if value is not True and value is not False:
        return 'brain_plane_5s must be true or false, got %r' % (value,)
    return None


GATE_SCHEMA = 'arena.factory.pre-injection-screen.v1'


def gate_shape_problem(scenario, acts):
    """None when (scenario, actuators) is exactly one of the two command lines the gate applies to, else why."""
    want = GATE_SHAPES.get(scenario)
    if want is None or tuple(acts) != want:
        return ('the pre-injection gate applies only to `E2 F-SERVICE-LATENCY` (ordinary F02) and `E4/v11 F-SERVICE-LATENCY '
                'F-POD-CRASH` (DC-1); refused for %s %s' % (scenario, list(acts)))
    return None


# F04 (F-PG-LOCK-CONTENTION) runs as the executor's bounded-lock lane: one E2 fault whose drain arena-gate factory-run bounds
# with a lock_timeout on the target datastore, reached through the executor's port-forward route (DEF-009): with
# ARENA_EPISODE_PG_ROUTE empty the resolver dials the datastore ClusterIP from the host, which kind cannot route
# (F04-LIVE-2026-11-13-R2-INVALID). Every other launch keeps the key empty.
F04_ACTUATOR = 'F-PG-LOCK-CONTENTION'
F04_SCENARIO = 'E2'
F04_PG_ROUTE_ENV = 'ARENA_EPISODE_PG_ROUTE'                    # fault/live.EnvEpisodePGRoute
F04_PG_ROUTE = 'portforward'                                   # the only non-empty value episodePGRoute accepts
# arena/internal/liveworld/deploy_cli.go DiagnosticMinIOImage (the only value EnvDiagnosticMinIOImage accepts)
DIAGNOSTIC_MINIO_IMAGE = 'cgr.dev/chainguard/minio@sha256:ad134b2dd572ae0d989d6807c3e45516cc75a34883a8021db2ff04be5d1d496a'
NAMESPACE_PREFIX = 'arena-'        # materialize.EpisodeNamespace
HEX40 = re.compile(r'^[0-9a-f]{40}$')
HEX64 = re.compile(r'^[0-9a-f]{64}$')


class FamilyInputsRefused(ValueError):
    pass


def episode_namespace(episode_id):
    return NAMESPACE_PREFIX + episode_id


def expected_episode(episode_id, episode_seed, faults, control=None):
    """The binding every later check compares against (F3). control: a healthy control's kind (no fault; faults [])."""
    out = {'episode_id': episode_id, 'episode_seed': episode_seed, 'faults': list(faults),
           'namespace': episode_namespace(episode_id)}
    if control:
        out['control'] = control
    return out


def expected_binding_problems(expected, namespace, argv, launch=None):
    """Does a prepared plan run exactly the expected episode? argv: the rendered experiment argv; launch: the staged
    LAUNCH.json of the QUALIFY route (or None). Empty = yes."""
    if not isinstance(expected, dict):
        return ['no expected episode binding']
    ep, seed, faults = expected.get('episode_id'), expected.get('episode_seed'), expected.get('faults')
    why = []
    # a healthy control binds an episode with no fault (faults [] and control set); every other episode at least one
    if not (isinstance(ep, str) and ID_RE.match(ep)) or not isinstance(seed, int) or isinstance(seed, bool) or seed < 0 \
            or not isinstance(faults, list) or (not faults and not expected.get('control')):
        return ['malformed expected episode %r' % (expected,)]
    if expected.get('namespace') != episode_namespace(ep) or namespace != episode_namespace(ep):
        why.append('namespace %r / expected %r: the executor creates %s' % (namespace, expected.get('namespace'), episode_namespace(ep)))
    argv = list(argv or [])
    if 'factory-run' in argv:
        i = argv.index('factory-run')
        if argv[i + 2:] != [ep, str(seed)] + faults:
            why.append('factory-run argv %r is not episode %s seed %s faults %s' % (argv[i:], ep, seed, faults))
    elif launch is not None:
        cmd = launch.get('command') or []
        if launch.get('episode_id') != ep or launch.get('episode_seed') != seed or cmd[2:] != faults:
            why.append('LAUNCH.json binds episode %r seed %r command %r, expected %s %s %s' % (
                launch.get('episode_id'), launch.get('episode_seed'), cmd, ep, seed, faults))
    else:
        why.append('the experiment is neither `arena-gate factory-run` nor a launch_episode LAUNCH.json: its episode is unbound')
    return why


def _params(receipt):
    return {p['name']: p['value'] for p in receipt.get('params') or [] if isinstance(p, dict) and 'name' in p}


def receipt_problems(receipt, actuator, candidate, kube_context, cluster_uid):
    """Is this a QUALIFIED receipt of `actuator` bound to the approved build and this cluster? (empty = yes)"""
    why = []
    if not isinstance(receipt, dict) or receipt.get('schema') != RECEIPT_SCHEMA:
        return ['not a %s record' % RECEIPT_SCHEMA]
    if receipt.get('result') != 'QUALIFIED' or receipt.get('actuator_id') != actuator:
        why.append('not a QUALIFIED receipt of %s' % actuator)
    b = receipt.get('binding') or {}
    bb, be = b.get('build') or {}, b.get('environment') or {}
    want = (candidate['binaries']['arena-gate']['sha256'], candidate['source']['revision'], False, kube_context, cluster_uid)
    got = (bb.get('executable_sha256'), bb.get('vcs_revision'), bb.get('vcs_modified'), be.get('kube_context'), be.get('cluster_uid'))
    if got != want:
        why.append('the receipt binds build/environment %r, the approved release and cluster are %r' % (got, want))
    for k in ('qualification_episode_id', 'target_ref', 'provider_kind'):
        if not receipt.get(k):
            why.append('receipt %s missing' % k)
    return why


def episode_launch(run_dir, candidate, actuator, scenario, stage_id, episode_id, episode_seed, receipt_path, targets_path,
                   expected_world_bundle_sha256, cluster_uid, kube_context, prometheus_url, launch_out):
    """Write LAUNCH.json (launch_out, outside the run dir; prepare() stages it) and return the experiment spec."""
    if not (isinstance(actuator, str) and ACTUATOR_RE.match(actuator)) or scenario not in SCENARIOS:
        raise FamilyInputsRefused('actuator %r / scenario %r' % (actuator, scenario))
    for k, v in (('stage_id', stage_id), ('episode_id', episode_id)):
        if not (isinstance(v, str) and ID_RE.match(v)):
            raise FamilyInputsRefused('%s %r' % (k, v))
    if not isinstance(episode_seed, int) or isinstance(episode_seed, bool) or episode_seed < 0:
        raise FamilyInputsRefused('episode_seed must be a non-negative integer')
    if not (isinstance(expected_world_bundle_sha256, str) and len(expected_world_bundle_sha256) == 64):
        raise FamilyInputsRefused('the expected world bundle sha256 (factory-target output) is required')
    run = os.path.abspath(run_dir)
    if os.path.lexists(run):
        raise FamilyInputsRefused('run dir %s already exists: inputs are built for a fresh plan' % run)
    with open(receipt_path, 'rb') as f:
        rraw = f.read()
    receipt = json.loads(rraw)
    why = receipt_problems(receipt, actuator, candidate, kube_context, cluster_uid)
    if why:
        raise FamilyInputsRefused('receipt refused: %s' % '; '.join(why))
    with open(targets_path, 'rb') as f:
        traw = f.read()
    targets = json.loads(traw)
    faults = ((targets.get('episode') or {}).get('faults')) or {}
    if sorted(faults) != [actuator]:
        raise FamilyInputsRefused('targets name faults %r, the episode root is %s' % (sorted(faults), actuator))
    f = faults[actuator]
    if f.get('params') != _params(receipt):
        raise FamilyInputsRefused('targets params %r are not the qualified params %r' % (f.get('params'), _params(receipt)))
    fin = lambda rel: os.path.join(run, rel)   # noqa: E731 - final staged paths (launch_prep layout)
    st = fin('state')
    root = {'actuator': actuator, 'kind': receipt['provider_kind'], 'service': f['service'], 'slot': f.get('slot', ''),
            'params': f['params']}
    launch = {
        'schema': LAUNCH_SCHEMA, 'classification': 'FACTORY-V2 (guarded; not an H27 approval)', 'stage': stage_id,
        'episode_id': episode_id, 'episode_seed': episode_seed, 'command': ['run', scenario, actuator],
        'arena_gate': fin('bin/arena-gate'), 'arena_gate_sha256': candidate['binaries']['arena-gate']['sha256'],
        'admit_tool': fin('bin/admit-tool'), 'admit_tool_sha256': candidate['binaries']['admit-tool']['sha256'],
        'targets': fin('inputs/targets.json'), 'targets_sha256': build_manifest.sha_bytes(traw),
        'expected_binding': {'executable_sha256': candidate['binaries']['arena-gate']['sha256'], 'vcs_revision': candidate['source']['revision'],
                             'go_version': candidate['toolchain']['go_version'], 'kube_context': kube_context, 'cluster_uid': cluster_uid},
        'expected_world_bundle_sha256': expected_world_bundle_sha256, 'expected_world': targets['episode']['world'],
        'evidence_root': st, 'receipt_bundle_dir': os.path.join(st, 'receipt-bundle'),
        'roots': [root],
        'receipts': [{'actuator': actuator, 'source_path': fin('inputs/%s.json' % actuator), 'sha256': build_manifest.sha_bytes(rraw),
                      'params': f['params'], 'attempt_id': receipt['qualification_episode_id'], 'target_ref': receipt['target_ref'],
                      'gate_service': f['service'], 'gate_slot': f.get('slot', '')}],
        'refused_receipt_dirs': [],
    }
    common.write_once(launch_out, launch, mode=0o444)
    env = {k: '' for k in EMPTY_KEYS}
    env.update({k: '{state}/run/' + v for k, v in ROOT_KEYS.items()})
    env.update({'ARENA_QUALIFY_TARGETS': '{file:targets.json}', 'ARENA_QUALIFY_KUBE_CONTEXT': kube_context,
                'ARENA_KUBECTL_CONTEXT': kube_context, 'ARENA_PROMETHEUS_URL': prometheus_url,
                'ARENA_MINIO_IMAGE_CONTRACT': 'arena.minio-image.v2', REMEDIATION_ENV: 'false',
                'PATH': '{bin_dir}:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin'})
    return {'experiment': {'tools': ['launch_episode'],
                           'files': {'LAUNCH.json': launch_out, 'targets.json': targets_path, actuator + '.json': receipt_path},
                           'argv': ['{interpreter}', '-I', '-B', '{tool:launch_episode}', '{file:LAUNCH.json}'], 'env': env},
            'launch': launch, 'run_dir': run, 'route': 'QUALIFY', 'namespace': episode_namespace(episode_id),
            'expected_evidence': expected_episode(episode_id, episode_seed, [actuator])}


def factory_episode_launch(run_dir, candidate, policy, actuators, scenario, episode_id, episode_seed, targets_path,
                           expected_world_bundle_sha256, cluster_uid, kube_context, prometheus_url,
                           experiment_options=None, experiment_options_sha256=None,
                           pre_injection_gate=None, pre_injection_gate_sha256=None, brain_plane_5s=False,
                           brain_live_dir=None, intervention_audit_dir=None):
    """The FACTORY experiment spec for launch_prep.prepare(guarded=True, experiment=..., expected=...): `arena-gate
    factory-run` from the staged build (candidate = the build manifest record), with no receipt. actuators: one (E2, E5) or
    two (E3 independent, E4 causal chain: cause first). Refuses (FamilyInputsRefused) anything FACTORY does not support; the
    Go side re-checks every expectation directly before the cluster is touched. F04 (F-PG-LOCK-CONTENTION) runs only as the
    one E2 fault, with the port-forward datastore route. experiment_options_sha256: the planner's pin of the sealed options
    bytes; a file that does not re-hash to it is refused. pre_injection_gate / _sha256: the planner's sealed run-level gate
    file and its pin (F02 and DC-1); refused unless the command line is one of the two GATE_SHAPES, no experiment options
    are given (exclusive), a Prometheus URL is set and the file re-verifies (executor_config.verify_gate_file). Without it
    nothing changes: no gate key is added to the env.
    brain_live_dir: the live lane root (INTERFACES §5, `<cluster home>/live-lane`): sealed as ARENA_BRAIN_LIVE_DIR with
    ARENA_BRAIN_LIVE_CADENCE_S=BRAIN_LIVE_CADENCE_S. intervention_audit_dir: the connector's intervention audit directory
    (the connector config's intervention_audit_dir): sealed as ODYS_INTERVENTION_AUDIT_DIR. Each a plain absolute path
    (sealed_dir_problem); each absent adds no key, so a launch without them stays byte-identical. The Factory itself never
    remediates: ARENA_FACTORY_AUTO_REMEDIATION stays 'false' either way."""
    acts = [actuators] if isinstance(actuators, str) else list(actuators or [])
    if (not acts and scenario not in CONTROL_SCENARIOS) or len(acts) != len(set(acts)):
        raise FamilyInputsRefused('actuators %r: one, or two distinct (none only for a healthy control %s)' % (
            acts, sorted(CONTROL_SCENARIOS)))
    f04 = F04_ACTUATOR in acts
    if f04 and (acts != [F04_ACTUATOR] or scenario != F04_SCENARIO):
        raise FamilyInputsRefused('F-PG-LOCK-CONTENTION (F04) runs only as the one fault of an E2 episode (the bounded-lock lane)')
    for a in acts:
        if a not in FACTORY_ACTUATORS and a not in PROVIDER_ACTUATORS:
            raise FamilyInputsRefused('%r is not an F1-F9 actuator' % (a,))
    if scenario not in FACTORY_SCENARIOS.get(len(acts), ()):
        raise FamilyInputsRefused('scenario %r with %d fault(s): FACTORY offers %s' % (scenario, len(acts), FACTORY_SCENARIOS))
    if not (isinstance(episode_id, str) and ID_RE.match(episode_id)):
        raise FamilyInputsRefused('episode_id %r' % (episode_id,))
    if not isinstance(episode_seed, int) or isinstance(episode_seed, bool) or episode_seed < 0:
        raise FamilyInputsRefused('episode_seed must be a non-negative integer')
    if not (isinstance(expected_world_bundle_sha256, str) and HEX64.match(expected_world_bundle_sha256)):
        raise FamilyInputsRefused('the expected world bundle sha256 (factory-target output) is required')
    if not (isinstance(cluster_uid, str) and cluster_uid and isinstance(kube_context, str) and kube_context):
        raise FamilyInputsRefused('the discovered cluster uid and kube context are required')
    exe, rev = candidate['binaries']['arena-gate']['sha256'], candidate['source']['revision']
    why = brain_plane_5s_problem(brain_plane_5s)
    if why:
        raise FamilyInputsRefused(why)
    for what, v in (('brain_live_dir', brain_live_dir), ('intervention_audit_dir', intervention_audit_dir)):
        why = None if v is None else sealed_dir_problem(what, v)
        if why:
            raise FamilyInputsRefused(why)
    if not (HEX64.match(exe) and HEX40.match(rev)):
        raise FamilyInputsRefused('the build manifest has no arena-gate digest / source revision')
    try:
        max_run = safety_policy.effective_limits(policy)['limits']['wallclock.episode_max_s']
    except Exception as e:   # noqa: BLE001 - no verified bound, no run
        raise FamilyInputsRefused('the policy gives no wallclock.episode_max_s: %s' % e)
    if not isinstance(max_run, (int, float)) or isinstance(max_run, bool) or not 0 < max_run <= 86400:
        raise FamilyInputsRefused('policy wallclock.episode_max_s %r is not a bounded positive duration' % (max_run,))
    cs = CONTROL_SCENARIOS.get(scenario)
    if cs and int(max_run) < cs['min_max_run_s']:
        raise FamilyInputsRefused('healthy control %s needs a declared maximum run of at least %d s (timeline + cleanup); the '
                                  'policy wallclock.episode_max_s is %d s' % (scenario, cs['min_max_run_s'], int(max_run)))
    vs = VERSIONED_SCENARIOS.get(scenario)
    if vs:
        if acts[1] != vs['second_actuator'] or acts[0] == vs['second_actuator']:
            raise FamilyInputsRefused('scenario %s needs a non-F01 first member and %s second, not %s' % (
                scenario, vs['second_actuator'], acts))
        if int(max_run) < vs['min_max_run_s']:
            raise FamilyInputsRefused('scenario %s needs a declared maximum run of at least %d s (timeline + cleanup); the '
                                      'policy wallclock.episode_max_s is %d s' % (scenario, vs['min_max_run_s'], int(max_run)))
    run = os.path.abspath(run_dir)
    if os.path.lexists(run):
        raise FamilyInputsRefused('run dir %s already exists: inputs are built for a fresh plan' % run)
    targets = common.read_json(targets_path)
    faults = ((targets.get('episode') or {}).get('faults')) or {}
    if sorted(faults) != sorted(acts):
        raise FamilyInputsRefused('targets name faults %r, the episode roots are %s' % (sorted(faults), acts))
    for a in acts:
        prm = faults[a].get('params')
        if not isinstance(prm, dict) or not prm or any(not isinstance(v, int) or isinstance(v, bool) for v in prm.values()):
            raise FamilyInputsRefused('%s targets params %r are not integer actuator parameters' % (a, prm))
    gate_sha = None
    if pre_injection_gate or pre_injection_gate_sha256 is not None:
        from . import executor_config as ec
        why = gate_shape_problem(scenario, acts)
        if why:
            raise FamilyInputsRefused(why)
        if experiment_options or experiment_options_sha256 is not None:
            raise FamilyInputsRefused('the pre-injection gate and V2 experiment options are exclusive: one screen, one source')
        if not prometheus_url:
            raise FamilyInputsRefused('the pre-injection gate needs ARENA_PROMETHEUS_URL (the baseline internal rate is read from it)')
        if not pre_injection_gate or not (isinstance(pre_injection_gate_sha256, str) and HEX64.match(pre_injection_gate_sha256)):
            raise FamilyInputsRefused('the pre-injection gate needs both the sealed file and its sha256 pin')
        _, why = ec.verify_gate_file(pre_injection_gate, pre_injection_gate_sha256)
        if why:
            raise FamilyInputsRefused('pre-injection gate refused: %s' % '; '.join(why))
        gate_sha = pre_injection_gate_sha256
    if 'F-SERVICE-LATENCY' in acts and not experiment_options and not gate_sha:
        raise FamilyInputsRefused('F-SERVICE-LATENCY (F02) runs only behind the measured pre-injection traffic screen: sealed '
                                  'V2 experiment options with pre_injection_screen (from F02-MTA-1) are required')
    opt_sha = None
    if experiment_options:
        with open(experiment_options, 'rb') as f:
            opt_sha = build_manifest.sha_bytes(f.read())
        if experiment_options_sha256 is not None and opt_sha != experiment_options_sha256:
            raise FamilyInputsRefused('the experiment options %s re-hash to %s, the plan pinned %s' % (
                experiment_options, opt_sha, experiment_options_sha256))
    elif experiment_options_sha256 is not None:
        raise FamilyInputsRefused('an experiment options sha256 pin without the options file')
    if 'F-BAD-DEPLOY' in acts:
        tgt = (targets.get('targets') or {}).get(faults['F-BAD-DEPLOY'].get('ref')) or {}
        bd = tgt.get('bad_deploy')
        if not (isinstance(bd, dict) and bd.get('good_image') and isinstance(bd.get('variants'), dict) and bd['variants']):
            raise FamilyInputsRefused('F-BAD-DEPLOY needs the strict DEF-010 bad_deploy binding (good image, pinned bad '
                                      'variants) on its target: the legacy unbound image swap is not run in FACTORY')
    env = {k: '' for k in EMPTY_KEYS}
    env.update({k: '{state}/run/' + v for k, v in ROOT_KEYS.items()})
    env.update({'ARENA_QUALIFY_TARGETS': '{file:targets.json}', 'ARENA_QUALIFY_KUBE_CONTEXT': kube_context,
                'ARENA_KUBECTL_CONTEXT': kube_context, 'ARENA_PROMETHEUS_URL': prometheus_url,
                # exactly one MinIO selector (liveworld.minIOImageForDeploy refuses both): FACTORY clears the scientific
                # contract (a human-approved QUALIFY dependency choice) and uses the pinned public substitute, which the
                # materialized bundle records as DIAGNOSTIC; the pinned default lives in the retired GCP registry
                'ARENA_MINIO_IMAGE_CONTRACT': '', REMEDIATION_ENV: 'false',
                'ARENA_DIAGNOSTIC_MINIO_IMAGE': DIAGNOSTIC_MINIO_IMAGE,
                'ARENA_FACTORY_EXPECT_EXECUTABLE_SHA256': exe, 'ARENA_FACTORY_EXPECT_VCS_REVISION': rev,
                'ARENA_FACTORY_EXPECT_KUBE_CONTEXT': kube_context, 'ARENA_FACTORY_EXPECT_CLUSTER_UID': cluster_uid,
                'ARENA_FACTORY_EXPECT_WORLD_BUNDLE_SHA256': expected_world_bundle_sha256,
                'ARENA_FACTORY_MAX_RUN_S': str(int(max_run)),
                'ARENA_V2_EXPERIMENT_OPTIONS': '{file:experiment-options.json}' if opt_sha else '',
                'ARENA_V2_EXPERIMENT_OPTIONS_SHA256': opt_sha or '',
                'PATH': '{bin_dir}:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin'})
    if f04:
        env[F04_PG_ROUTE_ENV] = F04_PG_ROUTE   # F04 only (above); the empty ClusterIP route cannot reach the episode DB
    if brain_plane_5s:
        env[BRAIN_PLANE_5S_ENV] = 'on'   # sealed; OFF adds no key, so OFF stays byte-identical
    if brain_live_dir is not None:       # sealed; absent adds no key
        env.update({BRAIN_LIVE_DIR_ENV: brain_live_dir, BRAIN_LIVE_CADENCE_ENV: str(BRAIN_LIVE_CADENCE_S)})
    if intervention_audit_dir is not None:
        env[INTERVENTION_AUDIT_DIR_ENV] = intervention_audit_dir
    if gate_sha:
        # only for a gated F02 / DC-1 episode (verified above); every other launch env is byte-identical to before
        env.update({'ARENA_FACTORY_PRE_INJECTION_GATE': '{file:pre-injection-gate.json}',
                    'ARENA_FACTORY_PRE_INJECTION_GATE_SHA256': gate_sha})
    files = {'targets.json': targets_path}
    if opt_sha:
        files['experiment-options.json'] = experiment_options
    if gate_sha:
        files['pre-injection-gate.json'] = pre_injection_gate
    adm = {'gate': 'FACTORY_EPISODE', 'qualification': 'NOT_CLAIMED', 'receipts': 'NOT_USED'}
    if cs:
        adm['control'] = cs['control']     # a healthy control: nothing is injected
    if brain_plane_5s:
        adm['brain_plane_5s'] = 'on'
    if f04:
        adm['f04_pg_route'] = F04_PG_ROUTE
    if brain_live_dir is not None or intervention_audit_dir is not None:
        adm['live_lane'] = {'dir': brain_live_dir, 'cadence_s': BRAIN_LIVE_CADENCE_S if brain_live_dir is not None else None,
                            'intervention_audit_dir': intervention_audit_dir}
    if gate_sha:
        adm['pre_injection_gate'] = {'schema': GATE_SCHEMA, 'sha256': gate_sha}
    return {'experiment': {'tools': [], 'files': files,
                           'argv': ['{bin:arena-gate}', 'factory-run', scenario, episode_id, str(episode_seed)] + acts,
                           'env': env},
            'run_dir': run, 'route': 'FACTORY', 'namespace': episode_namespace(episode_id),
            'admission': adm,
            'expected_evidence': expected_episode(episode_id, episode_seed, acts, control=(cs or {}).get('control'))}
