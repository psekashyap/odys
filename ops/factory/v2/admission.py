"""Capability-based admission (odys.factory.v2.admission.v1).

admit(environment, profile, spec, authorization, ...) checks, in order, and returns the FIRST blocking class with every cause found:
  AUTHORIZATION_REQUIRED      no adopted grant / authorization record binds this spec (sha), environment and seed
  CAPABILITY_MISSING          a family's actuator prerequisites, RBAC, technology, telemetry or runtime control are absent
  RESOURCE_BLOCKED            resources.assess shortfall (exact dimension and numbers)
  INADMISSIBLE                isolation / single-writer / target identity / cleanup feasibility / remediation ownership fails
  SCIENTIFICALLY_UNSUPPORTED  the bound scientific contract does not cover the family/compound, or baseline quality is insufficient
  ADMISSIBLE                  nothing blocks
A profile's regime name is never a reason: only discovered capabilities and evidence are.
Precedence: INADMISSIBLE (safety) > AUTHORIZATION_REQUIRED > CAPABILITY_MISSING > RESOURCE_BLOCKED > SCIENTIFICALLY_UNSUPPORTED.

Held families (F01, F02, F03; rules/): each has a prospective V2 rule that is INERT unless its adoption record verifies in the V2
approved root (~/day9-ops/factory-v2/approved/: factory/PV-F01V-1.json, LIFT-F02-MTA-1.json, LIFT-F03-C4-V2.json). Without it the
hold stands and the step is refused AUTHORIZATION_REQUIRED (`<step>.hold.<F>`) with the exact problems; nothing here lifts a hold.
With it the rule's refuse-only checks run on `family_inputs[step_id or family]` (missing inputs fail closed):
  F01 PV-F01V-1 P9 on the candidate lr-plan                    REFUSE -> SCIENTIFICALLY_UNSUPPORTED
  F02 F02-MTA-1 L1 on the plan prediction (L2 runs pre-injection) CANNOT_MEET -> INADMISSIBLE; a void -> AUTHORIZATION_REQUIRED;
                                                                 no executor pre-injection hook -> CAPABILITY_MISSING
  F03 F03-C4-V2 power floor n_pred >= n_min; permanent re-block   -> SCIENTIFICALLY_UNSUPPORTED
  F02, only in mode FACTORY and only while the lane path its inputs name is adopted (rules/f02_lane.activation(path=B | A):
      Path B, or Path A behind the release gate, + bootstrap amendment + lane run control; DC-1 v2: f02_path_a.dc1_activation):
      f02_lane.admission_causes, the same refusals with the amendment's evidence-count waiver while the lane is OPEN, the
      lane's launch bound / sequence / operator campaign authorization, and the release screen (sealed options, or the
      sealed run-level gate on a release that implements it) as the L2 hook.
A verified F03 lift replaces the V1 RE-BLOCKED state for V2 only.

Modes (P2A; a read-only decision surface, not consumed by lifecycle yet):
  admit(..., mode=None)      legacy: the record is unchanged (no `mode_decision`); `verdict` keeps its exact meaning.
  admit(..., mode='QUALIFY') adds `mode_decision`: every cause blocks, as `verdict` does (existing scientific authority).
  admit(..., mode='FACTORY') adds `mode_decision`: only causes whose exact `check` id is in FACTORY_RESEARCH_ONLY_CHECKS, or
                             whose (class, step suffix, step family) is in FACTORY_RESEARCH_ONLY_STEP_CHECKS, become non-blocking
                             scientific findings. No verdict class is waived as a whole. Authorization, isolation/STOP/writer
                             lock, capability, resources, remediation ownership and baseline quality stay blocking; a
                             compound's missing scientific evaluator (contract.compound) is research-only.
                             Generalization mission: the F01 visibility-authority hold (PV-F01V-1) and the F03 C4 statistical
                             re-block (U123 / F03-C4-V2) are research qualification (evidence visibility, statistical tail
                             draws): FACTORY records them as findings. The F02 traffic-risk hold (amplified load against the guard
                             ceilings) and F04's unqualified mechanism (its drain bound is unbounded under the fixed hold) are
                             genuine family hazards (project rule F) and stay blocking, as does any rule error or parameter
                             failure; F04's lifts only while its governed F04-BOUNDED-LOCK lift verifies (_f04_lifted). A declared `qualification_run` step is refused in FACTORY (it is research; use QUALIFY). A
                             cause with an unknown class is UNCLASSIFIED and blocks (fail closed).
  admit_mode(...)            the mode-aware entry point; its default mode is FACTORY.
Execution safety (P2B; FACTORY only): a waived scientific contract never admits by itself. admit(mode='FACTORY') also runs
execution_safety(): every prerequisite in EXECUTION_SAFETY_PREREQUISITES must be VERIFIED, derived only through the trusted
verifier safety_policy.live_admissible() (an ADOPTED policy bound to the discovered cluster fingerprint, with its adoption and
evidence re-hashed in the store). Caller booleans are never read. FAILED and NOT_VERIFIED prerequisites block as
INADMISSIBLE `execution_safety.<id>`. `runtime_guard_binding` (the release about to run enforces the policy's guard pin and
ceilings) is VERIFIED only through launch_prep.verify_boundary on a PREPARED guarded plan (P3): the release re-verified with its
human GO and installed digests, the guard configuration re-derived from the ADOPTED policy, the staged files, interpreter and
STOP latches re-checked, and the plan bound to this spec. Without launch inputs it stays NOT_VERIFIED. QUALIFY and legacy calls
do not run it and are unchanged.
In every mode `verdict` is the legacy verdict, so lifecycle (which gates on `verdict`) behaves exactly as before; the mode
outcome is `mode_decision.execution_admission`.
"""
import os

from . import common, families as fam, family_inputs as finputs, launch_prep, profile as prof, resources, safety_policy, spec as specmod
from .rules import f01_visibility, f02_lane, f02_mta1, f02_path_a, f03_c4v2

HELD_RULES = {'F01': f01_visibility, 'F02': f02_mta1, 'F03': f03_c4v2}

VERDICTS = ('ADMISSIBLE', 'INADMISSIBLE', 'CAPABILITY_MISSING', 'RESOURCE_BLOCKED', 'AUTHORIZATION_REQUIRED',
            'SCIENTIFICALLY_UNSUPPORTED')
PRECEDENCE = ('INADMISSIBLE', 'AUTHORIZATION_REQUIRED', 'CAPABILITY_MISSING', 'RESOURCE_BLOCKED', 'SCIENTIFICALLY_UNSUPPORTED')

MODES = ('FACTORY', 'QUALIFY')
DEFAULT_MODE = 'FACTORY'   # default of the mode-aware entry point (admit_mode); legacy admit() stays mode-less
CATEGORIES = {'INADMISSIBLE': 'SAFETY', 'AUTHORIZATION_REQUIRED': 'AUTHORIZATION', 'CAPABILITY_MISSING': 'CAPABILITY',
              'RESOURCE_BLOCKED': 'RESOURCE', 'SCIENTIFICALLY_UNSUPPORTED': 'SCIENTIFIC'}
# Exact cause `check` ids that are research-only: they concern scientific qualification and no safety, capability or
# authorization property. FACTORY records them as non-blocking findings (project rules C, D). Anything not listed blocks.
SAFETY_STATUSES = ('VERIFIED', 'FAILED', 'NOT_VERIFIED')
EXECUTION_SAFETY_PREREQUISITES = {
    'safety_policy': 'an ADOPTED safety policy bound to this cluster (fingerprint) whose adoption and evidence records '
                     're-hash in the store (safety_policy.live_admissible)',
    'runtime_guard_binding': 'the release, guard configuration, staged executables/tools, interpreter and STOP latches of a '
                             'PREPARED guarded launch plan re-verify at the boundary (launch_prep.verify_boundary) and the plan '
                             'binds this spec',
    'step_wallclock': 'the fault timeline ends within the verified policy wallclock.episode_max_s',
}
FACTORY_RESEARCH_ONLY_CHECKS = {
    'contract.family': 'the bound scientific contract (power, Gate-A coverage, acceptance thresholds) does not cover the '
                       'family. FACTORY does not require research qualification; the episode carries no qualification claim.',
    'contract.compound': 'the bound scientific contract has no evaluator qualifying the combination. FACTORY records each '
                         'member\'s executor evidence with no compound qualification claim; the combined fault budget is '
                         'still bounded by step_wallclock and the Go factory-run timeline, and the target relationship by '
                         'factory-run.',
}


# (class, check suffix after '<step_id>', the step's family) -> basis. Research-only holds and rule refusals of held families
# whose hazard is evidential or statistical, not operational. F02 (traffic amplification vs guard ceilings) and F04 (unbounded
# drain) are deliberately absent: they are family-specific hazards, not research qualification.
FACTORY_RESEARCH_ONLY_STEP_CHECKS = {
    ('AUTHORIZATION_REQUIRED', '.hold.F01', 'F01'): 'F01 visibility authority (PV-F01V-1) decides whether an outage is visible '
                                                    'enough to qualify scientifically; FACTORY records the episode with no '
                                                    'qualification claim and grades visibility as evidence confidence.',
    ('SCIENTIFICALLY_UNSUPPORTED', '.PV-F01V-1.plan', 'F01'): 'PV-F01V-1 screen input (research visibility rule).',
    ('SCIENTIFICALLY_UNSUPPORTED', '.PV-F01V-1.P9', 'F01'): 'PV-F01V-1 P9 visibility screen (research visibility rule).',
    ('AUTHORIZATION_REQUIRED', '.hold.F03', 'F03'): 'F03 re-block U123 is one C4 statistical tail draw (investigation 49e6fc6e); '
                                                    'it is a statistical qualification decision, not an execution hazard.',
    ('SCIENTIFICALLY_UNSUPPORTED', '.hold', 'F03'): 'the V1 RE-BLOCKED state of F03 (U123, statistical).',
    ('SCIENTIFICALLY_UNSUPPORTED', '.F03-C4-V2.reblocked', 'F03'): 'F03-C4-V2 statistical re-block ledger.',
    ('SCIENTIFICALLY_UNSUPPORTED', '.F03-C4-V2.power', 'F03'): 'F03-C4-V2 power floor (statistical power).',
    ('SCIENTIFICALLY_UNSUPPORTED', '.F03-C4-V2.class_b', 'F03'): 'F03 registered acceptance block (scientific acceptance).',
}


# F04 activation (docs/factory-v2/F04-ACTIVATION-CHANGE.md): FACTORY only, and only while family_inputs.f04_activation verifies
# the operator's F04-BOUNDED-LOCK lift under admit()'s approved_root, F04's unqualified-mechanism cause becomes a non-blocking
# finding. QUALIFY, the legacy verdict and mode_decision() (no approved root) never see it.
F04_LIFTED_CHECK = ('SCIENTIFICALLY_UNSUPPORTED', '.qualification', 'F04')
F04_LIFT_BASIS = ('F04 unqualified mechanism: the operator\'s F04-BOUNDED-LOCK lift verifies (decision, independent review, rule '
                  'module bytes, the exact decision for the installed release and kind-odys-factory, one unused launch); the '
                  'bounded-lock lane (world lock_timeout, edge policy, lock_rows 1, hold <= 240 s) is set by the planner rule, '
                  're-checked against the prepared inputs at the runner GO (f04_governance) and bounded again by arena-gate '
                  'factory-run. FACTORY records the episode with no qualification claim.')


def _f04_staged_scenario(launch):
    """(scenario, actuators) of the prepared plan's staged `factory-run` invocation (config/BARRIER.json experiment_argv), or
    None when there is no readable factory-run plan (the boundary itself is re-verified by execution_safety)."""
    try:
        plan = common.read_json(launch['plan_path'])
        argv = common.read_json(os.path.join(plan['run_dir'], 'config', 'BARRIER.json'))['experiment_argv']
        if os.path.basename(argv[0]) != 'arena-gate' or argv[1] != 'factory-run':
            return None
        return argv[2], list(argv[5:])
    except Exception:   # noqa: BLE001 - unreadable: not lifted (fail closed)
        return None


def _f04_lifted(spec, mode, approved_root, launch=None, own_run=None):
    """{(class, check): basis} when the verified lift lifts F04's unqualified-mechanism cause in FACTORY: only for a ONE-step
    F04 spec (no executor scenario token) and, when a launch plan is given, only if its staged invocation is factory-run E2
    with exactly F-PG-LOCK-CONTENTION (the lift adopts one F04 E2 episode; family_inputs enforces the same at launch)."""
    if mode != 'FACTORY' or not isinstance(spec, dict):
        return {}
    steps = spec.get('steps') or []
    if len(steps) != 1 or not isinstance(steps[0], dict) or steps[0].get('family') != 'F04' \
            or spec.get('executor_scenario') is not None:
        return {}
    if launch is not None and _f04_staged_scenario(launch) != (finputs.F04_SCENARIO, [finputs.F04_ACTUATOR]):
        return {}
    if finputs.f04_activation(approved_root, own_run=own_run)[1]:
        return {}
    return {(F04_LIFTED_CHECK[0], steps[0].get('step_id') + F04_LIFTED_CHECK[1]): F04_LIFT_BASIS}


def _research_only(cls, check, step_family):
    """basis if the cause is research-only in FACTORY, else None."""
    if cls == 'SCIENTIFICALLY_UNSUPPORTED' and check in FACTORY_RESEARCH_ONLY_CHECKS:
        return FACTORY_RESEARCH_ONLY_CHECKS[check]
    for (c, suffix, fam_), basis in FACTORY_RESEARCH_ONLY_STEP_CHECKS.items():
        for sid, f in step_family.items():
            if cls == c and f == fam_ and check == sid + suffix:
                return basis
    return None


def _cause(cls, check, detail, evidence=None):
    return {'class': cls, 'check': check, 'detail': detail, 'evidence': evidence}


def check_authorization(spec, environment, authorization):
    c = []
    if not authorization:
        return [_cause('AUTHORIZATION_REQUIRED', 'authorization', 'no authorization record supplied: a V2 grant naming this '
                       'experiment spec sha256, environment and seed is required before any live injection')]
    sha = specmod.spec_sha256(spec)
    if authorization.get('spec_sha256') != sha:
        c.append(_cause('AUTHORIZATION_REQUIRED', 'authorization.spec_sha256', 'authorization binds %s, spec is %s' %
                        (str(authorization.get('spec_sha256'))[:12], sha[:12])))
    if authorization.get('cluster_uid') != (environment['cluster'] or {}).get('uid'):
        c.append(_cause('AUTHORIZATION_REQUIRED', 'authorization.cluster_uid', 'authorization is for another cluster'))
    if authorization.get('status') != 'ADOPTED':
        c.append(_cause('AUTHORIZATION_REQUIRED', 'authorization.status', 'status %r is not ADOPTED' % authorization.get('status')))
    if spec['seed'] in set(authorization.get('consumed_seeds') or ()):
        c.append(_cause('INADMISSIBLE', 'seed', 'seed %d already consumed (seeds are never reused)' % spec['seed']))
    if spec['seed'] not in set(authorization.get('seeds') or ()):
        c.append(_cause('AUTHORIZATION_REQUIRED', 'seed', 'seed %d is not in the authorization' % spec['seed']))
    scope = authorization.get('scope')
    if scope is not None:   # a V2 grant projection (grants.authorization_for)
        out = sorted({s['family'] for s in spec['steps']} - set(scope.get('families') or ()))
        if out:
            c.append(_cause('AUTHORIZATION_REQUIRED', 'authorization.scope.families', 'families %s are outside the grant scope' % out))
        if bool(spec['factory_auto_remediation']) != scope.get('remediation_mode'):
            c.append(_cause('AUTHORIZATION_REQUIRED', 'authorization.scope.remediation_mode', 'spec FACTORY_AUTO_REMEDIATION=%s, grant '
                            'remediation_mode=%s' % (spec['factory_auto_remediation'], scope.get('remediation_mode'))))
    return c


def check_isolation(environment, writer_state):
    c = []
    if environment['experiment_namespaces_active']:
        c.append(_cause('INADMISSIBLE', 'single_writer', 'experiment namespace(s) already active: %s - another experiment '
                        'writer owns the cluster' % environment['experiment_namespaces_active']))
    if writer_state and writer_state.get('held'):
        c.append(_cause('INADMISSIBLE', 'single_writer', 'writer lock held by %s' % writer_state.get('holder', 'another process')))
    if writer_state and writer_state.get('stop'):
        c.append(_cause('INADMISSIBLE', 'emergency_stop', 'STOP latch present: %s' % writer_state['stop']))
    return c


def held_lifts(approved_root=None):
    """{family: problems} for every held family; [] = its V2 adoption (lift) record verifies."""
    return {f: m.adoption(approved_root)[1] for f, m in HELD_RULES.items()}


def _f02_lane_route(inp, approved_root, mode):
    """The adopted F02 lane path an F02 step's inputs name, or None (the unchanged F02-MTA-1 path). FACTORY only (review-1
    finding 7: QUALIFY and legacy admission never take a lane's waiver)."""
    if mode != 'FACTORY':
        return None
    path = inp.get('path') if isinstance(inp, dict) else None
    path = path or f02_lane.PATH_B
    if path == f02_lane.PATH_DC1:
        return path if not f02_path_a.dc1_activation(approved_root) else None
    return path if path in f02_lane.LANES and not f02_lane.activation(approved_root, path=path) else None


def check_held_family(step, lifts, store=None, family_inputs=None, approved_root=None, mode=None):
    f = step.get('family')
    m = HELD_RULES.get(f)
    if not m:
        return []
    sid = step['step_id']
    if lifts.get(f):
        return [_cause('AUTHORIZATION_REQUIRED', '%s.hold.%s' % (sid, f), '%s; adoption record: %s' % (m.HOLD_TEXT, '; '.join(lifts[f])))]
    fi = family_inputs or {}
    inp = fi.get(sid, fi.get(f))
    try:
        if f == 'F02' and _f02_lane_route(inp, approved_root, mode):
            # the adopted F02 bootstrap lane (rules/f02_lane.py; Path B, or Path A / DC-1 v2 behind the release gate): the
            # F02-MTA-1 refusals with only the amendment's evidence-count waiver while the lane is OPEN, plus the lane's own
            # launch bound (inert otherwise; FACTORY only)
            return [_cause(c, chk, d) for c, chk, d in f02_lane.admission_causes(step, inp, store=store, approved_root=approved_root)]
        return [_cause(c, chk, d) for c, chk, d in m.admission_causes(step, inp, store=store, approved_root=approved_root)]
    except Exception as e:   # noqa: BLE001 - a rule error never admits
        return [_cause('INADMISSIBLE', '%s.%s' % (sid, m.RULE_ID), '%s raised %s: %s (fail closed)' % (m.RULE_ID, type(e).__name__, e))]


def check_family(step, environment, telemetry_ok, lifted=()):
    f = fam.FAMILIES.get(step['family'])
    if not f:
        return [_cause('CAPABILITY_MISSING', 'family', 'family %r is not registered' % step['family'])]
    c = []
    req = f['requires']
    kinds = {w['kind'] for w in environment['workloads']}
    if not any(k in kinds for k in req.get('workload_kinds', [])):
        c.append(_cause('CAPABILITY_MISSING', step['step_id'] + '.workload_kind', '%s needs one of %s; none discovered' %
                        (step['family'], req['workload_kinds'])))
    for r in req.get('rbac', []):
        if environment['rbac'] and environment['rbac'].get(r) is False:
            c.append(_cause('CAPABILITY_MISSING', step['step_id'] + '.rbac', '%s needs RBAC "%s"' % (step['family'], r)))
        if environment['rbac'] and r not in environment['rbac']:
            c.append(_cause('CAPABILITY_MISSING', step['step_id'] + '.rbac', 'RBAC "%s" was not probed' % r))
    for t in req.get('technology', []):
        if t not in environment['technologies'] and not step.get('target', {}).get('technology_evidence'):
            c.append(_cause('CAPABILITY_MISSING', step['step_id'] + '.technology', '%s needs a %s dependency on the target path; '
                            'none discovered (topology incompatibility, not a planner limit)' % (step['family'], t)))
    tev = step.get('target', {}).get('telemetry_evidence') or {}
    for sig in f['telemetry']:
        # a signal the episode world itself carries (the arena trace sink is deployed inside every episode world, so a
        # pre-world cluster has no trace backend to discover) is admitted only with explicit, non-empty evidence for it
        if not telemetry_ok.get(sig) and not (isinstance(tev.get(sig), dict) and tev[sig].get('source')):
            c.append(_cause('CAPABILITY_MISSING', step['step_id'] + '.telemetry', '%s needs %s telemetry' % (step['family'], sig)))
    if req.get('runtime_control') and not step.get('target', {}).get('runtime_control', environment.get('runtime_control')):
        c.append(_cause('CAPABILITY_MISSING', step['step_id'] + '.runtime_control',
                        '%s injects through the arena-node runtime control surface; the target does not run it' % step['family']))
    if f['v1']['state'] in ('NOT_QUALIFIED',) and not step.get('qualification_run'):
        c.append(_cause('SCIENTIFICALLY_UNSUPPORTED', step['step_id'] + '.qualification',
                        '%s has no qualified mechanism yet; only a declared qualification run may target it' % step['family']))
    if f['v1']['state'] == 'RE-BLOCKED' and step['family'] not in lifted:
        c.append(_cause('SCIENTIFICALLY_UNSUPPORTED', step['step_id'] + '.hold', '%s: %s' % (step['family'], f['v1']['note'])))
    return c


# The infra/arena-observability scrape job for arena-node containers in arena-* episode namespaces (configmap.yaml).
ARENA_METRICS_JOB = 'arena-node'


def telemetry_capabilities(environment):
    """Pre-run telemetry CAPABILITY (can this environment observe an episode?), not evidence. metrics: a ready Prometheus
    that already holds http_requests_total series, or one configured with the arena-node scrape job (D7: on a fresh
    cluster no world exists yet, so no series can; a configured job is the capability). Whether an episode was actually
    observed is decided from its own sealed telemetry afterwards; missing series there stay INCONCLUSIVE / INVALID."""
    obs = environment.get('observability') or {}
    ser = obs.get('series') or {}
    jobs = obs.get('scrape_jobs') if isinstance(obs.get('scrape_jobs'), list) else []
    return {'metrics': bool(obs.get('ready')) and (bool(ser.get('http_requests_total')) or ARENA_METRICS_JOB in jobs),
            'kube_state': bool(ser.get('kube_pod_status_ready')) or bool(environment['rbac'].get('list events', True)),
            'traces': 'obs.traces' in obs.get('in_cluster_hints', []) or bool(obs.get('traces')),
            'logs': bool(environment['rbac'].get('get pods/log')),
            'kube_events': bool(environment['rbac'].get('list events', True))}


def check_remediation_ownership(spec, environment):
    c = []
    competing = [x for x in environment['controllers'] if x.startswith(('gitops.', 'rollout.', 'autoscale.'))]
    if spec['factory_auto_remediation'] and competing:
        c.append(_cause('INADMISSIBLE', 'remediation_ownership', 'Factory remediation would compete with %s; exclude the target '
                        'from those controllers or run with FACTORY_AUTO_REMEDIATION=false' % competing))
    hpa_targets = {a['target'] for a in environment['autoscalers']}
    for s in spec['steps']:
        name = (s['target'].get('selector') or {}).get('name')
        if name and name in hpa_targets and s['family'] in ('F01', 'F06'):
            c.append(_cause('INADMISSIBLE', s['step_id'] + '.hpa', 'target %s is HPA-managed; replica effects are confounded' % name))
    return c


def check_science(spec, contract):
    c = []
    fams = [s['family'] for s in spec['steps']]
    covered = set((contract or {}).get('families', []))
    for f in fams:
        if f not in covered:
            c.append(_cause('SCIENTIFICALLY_UNSUPPORTED', 'contract.family', 'the bound contract %r does not cover %s' %
                            ((contract or {}).get('id'), f)))
    if len(fams) > 1:
        rel = specmod.timeline(spec)['kind']
        if not (contract or {}).get('compound', {}).get(rel):
            c.append(_cause('SCIENTIFICALLY_UNSUPPORTED', 'contract.compound', 'the bound contract has no evaluator for a %s '
                            'compound (two qualified faults do not qualify their combination)' % rel))
    return c


def admit(environment, profile_doc, spec, authorization=None, contract=None, writer_state=None, usage=None, host=None,
          baseline=None, namespace_usage=None, approved_root=None, store=None, family_inputs=None, mode=None,
          safety_policy_record=None, safety_store=None, launch=None):
    if mode is not None and mode not in MODES:
        raise ValueError('admission mode %r is not one of %s' % (mode, MODES))
    causes = []
    pv = prof.validate(profile_doc)
    if pv:
        causes += [_cause('INADMISSIBLE', 'profile', p) for p in pv]
    sv = specmod.validate(spec, fam.FAMILIES)
    if sv:
        causes += [_cause('INADMISSIBLE', 'spec', p) for p in sv]
    if not causes:
        if spec['profile'].get('sha256') != prof.profile_sha256(profile_doc):
            causes.append(_cause('INADMISSIBLE', 'profile.sha256', 'spec binds another profile version'))
        if spec['environment'].get('environment_sha256') != environment.get('content_sha256'):
            causes.append(_cause('INADMISSIBLE', 'environment.sha256', 'spec binds another discovery record (re-discover and re-sign)'))
        causes += check_isolation(environment, writer_state)
        causes += check_authorization(spec, environment, authorization)
        tel = telemetry_capabilities(environment)
        lifts = held_lifts(approved_root) if any(s['family'] in HELD_RULES for s in spec['steps']) else {}
        lifted = {f for f, p in lifts.items() if not p}
        for s in spec['steps']:
            causes += check_family(s, environment, tel, lifted)
            causes += check_held_family(s, lifts, store, family_inputs, approved_root, mode=mode)
        causes += check_remediation_ownership(spec, environment)
        ra = resources.assess(environment, profile_doc, host=host, usage=usage, namespace_usage=namespace_usage,
                              families=[s.get('family') for s in spec['steps']])
        causes += [_cause('RESOURCE_BLOCKED', 'resources.' + s['dimension'],
                          s.get('detail') or 'free %s < need %s %s' % (s['free'], s['need'], s['unit']), s) for s in ra['shortfalls']]
        causes += check_science(spec, contract)
        if baseline is not None and baseline.get('status') != 'MEASURED':
            causes.append(_cause('SCIENTIFICALLY_UNSUPPORTED', 'baseline', 'baseline quality: %s' % baseline.get('reason')))
    else:
        ra = None
    verdict = next((cls for cls in PRECEDENCE if any(c['class'] == cls for c in causes)), 'ADMISSIBLE')
    record = {'schema': common.schema('admission'), 'verdict': verdict, 'causes': causes,
              'spec_sha256': specmod.spec_sha256(spec) if isinstance(spec, dict) else None,
              'environment_sha256': environment.get('content_sha256'),
              'profile_id': (profile_doc or {}).get('profile_id'), 'resources': ra, 'decided_at': common.utcnow()}
    if mode is not None:
        safety = None
        if mode == 'FACTORY':
            spec_ok = not any(c['check'] in ('spec', 'profile') for c in causes)
            safety = execution_safety(spec if spec_ok else None, environment, safety_policy_record, safety_store, launch)
        record['mode_decision'] = _project(causes, verdict, mode, spec, safety, _f04_lifted(spec, mode, approved_root, launch))
    return common.stamp(record)


def lifecycle_projection(adm, spec, environment, policy, policy_store, launch):
    """(trusted execution safety, FACTORY projection) exactly as lifecycle.Run._admission_gate applies it: the lifecycle's own
    execution-safety verification and the admission causes re-projected with the SAME verified governed lifts as admit()
    (F04: the lift of the run in launch.plan_path, whose own GO-bound use record is accepted after its GO; F04-LIVE-2026-11-13
    -BLOCKED). factory_episode.run calls it before the runner GO, so a mismatch refuses before the lift or seed is consumed."""
    trusted = execution_safety(spec, environment, policy, policy_store, launch)
    own = os.path.dirname(os.path.abspath(launch['plan_path'])) if isinstance(launch, dict) and launch.get('plan_path') else None
    approved = os.path.join(policy_store, 'approved') if policy_store else None
    lifted = _f04_lifted(spec, 'FACTORY', approved, launch, own_run=own)
    causes = adm.get('causes') if isinstance(adm, dict) and isinstance(adm.get('causes'), list) else []
    return trusted, _project(causes, (adm or {}).get('verdict'), 'FACTORY', spec, trusted, lifted)


def admit_mode(environment, profile_doc, spec, mode=DEFAULT_MODE, **kw):
    """Mode-aware admission (default FACTORY). Same checks as admit(); adds `mode_decision`."""
    return admit(environment, profile_doc, spec, mode=mode, **kw)


def _prereq(pid, status, detail, **evidence):
    return {'id': pid, 'status': status, 'requirement': EXECUTION_SAFETY_PREREQUISITES[pid], 'detail': detail,
            'evidence': evidence or None}


def execution_safety(spec, environment, policy=None, store=None, launch=None):
    """FACTORY execution-safety assessment (odys.factory.v2.execution-safety.v1). Every status is derived here; nothing a
    caller asserts is trusted. `policy` is a safety-policy record and `store` the directory its adoption is verified in."""
    pre = []
    policy_ok, limits = False, None
    if policy is None:
        pre.append(_prereq('safety_policy', 'NOT_VERIFIED', 'no safety policy record supplied'))
    elif not store:
        pre.append(_prereq('safety_policy', 'NOT_VERIFIED', 'no store given to verify the policy adoption and evidence in'))
    else:
        try:
            why = safety_policy.live_admissible(policy, environment, store)
            if not why:
                limits = safety_policy.effective_limits(policy)['limits']
        except Exception as e:   # noqa: BLE001 - a verifier error never verifies
            why = ['the verifier raised %s: %s (fail closed)' % (type(e).__name__, str(e)[:300])]
        ev = {'policy_id': policy.get('policy_id') if isinstance(policy, dict) else None,
              'fingerprint': safety_policy.fingerprint(environment)}
        if why:
            pre.append(_prereq('safety_policy', 'FAILED', '; '.join(why), **ev))
        else:
            policy_ok = True
            pre.append(_prereq('safety_policy', 'VERIFIED', 'safety_policy.live_admissible: no reasons',
                               policy_sha256=safety_policy.policy_sha256(policy), **ev))
    if not isinstance(launch, dict) or not launch.get('plan_path') or not isinstance(launch.get('release'), dict):
        pre.append(_prereq('runtime_guard_binding', 'NOT_VERIFIED',
                           'no launch inputs (plan_path, release): no PREPARED guarded plan to verify at the boundary'))
    else:
        try:
            bv = launch_prep.verify_boundary(launch['plan_path'], launch['release'], policy, environment, store,
                                             tuple(launch.get('stop_paths') or ()))
        except Exception as e:   # noqa: BLE001 - a verifier error never verifies
            bv = {'verdict': 'FAILED', 'checks': [{'id': 'boundary', 'status': 'FAILED', 'detail': '%s: %s' % (type(e).__name__, e)}]}
        spec_ok = isinstance(spec, dict) and bv.get('spec_sha256') == specmod.spec_sha256(spec)
        bad = ['%s: %s' % (c['id'], c['detail']) for c in bv.get('checks') or [] if c['status'] != 'VERIFIED']
        if not spec_ok and bv.get('verdict') == 'VERIFIED':
            bad.append('the launch plan binds another spec')
        status = 'VERIFIED' if bv.get('verdict') == 'VERIFIED' and spec_ok else (
            'NOT_VERIFIED' if bv.get('verdict') == 'NOT_VERIFIED' else 'FAILED')
        pre.append(_prereq('runtime_guard_binding', status, '; '.join(bad) or 'launch_prep.verify_boundary: VERIFIED',
                           plan_sha256=bv.get('plan_sha256'), run_dir=bv.get('run_dir')))
    if not policy_ok:
        pre.append(_prereq('step_wallclock', 'NOT_VERIFIED', 'needs a VERIFIED safety policy'))
    elif not isinstance(spec, dict):
        pre.append(_prereq('step_wallclock', 'NOT_VERIFIED', 'the spec is invalid, so its timeline is unknown'))
    else:
        try:
            end, cap = specmod.timeline(spec)['end_s'], limits['wallclock.episode_max_s']
            pre.append(_prereq('step_wallclock', 'VERIFIED' if end <= cap else 'FAILED',
                               'fault timeline ends at %.0f s; policy episode_max_s %s' % (end, cap), end_s=end, max_s=cap))
        except Exception as e:   # noqa: BLE001
            pre.append(_prereq('step_wallclock', 'FAILED', 'timeline check raised %s: %s (fail closed)' % (type(e).__name__, e)))
    statuses = {p['status'] for p in pre}
    verdict = 'VERIFIED' if statuses == {'VERIFIED'} else ('FAILED' if 'FAILED' in statuses else 'NOT_VERIFIED')
    return {'schema': common.schema('execution-safety'), 'verdict': verdict, 'prerequisites': pre,
            'verifier': 'safety_policy.live_admissible + effective_limits; caller-provided booleans are ignored'}


def _safety_causes(safety):
    """Blocking causes for every prerequisite that is not VERIFIED; a missing or unknown one blocks (fail closed)."""
    got = {p.get('id'): p for p in (safety or {}).get('prerequisites') or [] if isinstance(p, dict)}
    out = []
    for pid in list(EXECUTION_SAFETY_PREREQUISITES) + sorted(k for k in got if k not in EXECUTION_SAFETY_PREREQUISITES):
        p = got.get(pid)
        st = (p or {}).get('status')
        if st == 'VERIFIED' and pid in EXECUTION_SAFETY_PREREQUISITES:
            continue
        if p is None:
            detail = 'prerequisite not assessed'
        elif st not in SAFETY_STATUSES:
            detail = 'unknown status %r (fail closed)' % (st,)
        elif pid not in EXECUTION_SAFETY_PREREQUISITES:
            detail = 'unknown prerequisite (fail closed)'
        else:
            detail = '%s: %s' % (st, p.get('detail'))
        out.append(_cause('INADMISSIBLE', 'execution_safety.' + str(pid), detail, (p or {}).get('evidence')))
    return out


def mode_decision(causes, verdict, mode, spec=None):
    """Project the causes of one admission onto a mode. Pure; never re-runs a check. It accepts no safety assessment: in
    FACTORY, execution safety counts as NOT_VERIFIED here, so only admit() (which runs the verifier) can admit."""
    return _project(causes, verdict, mode, spec, None)


def _project(causes, verdict, mode, spec, safety, lifted=None):
    if mode not in MODES:
        raise ValueError('admission mode %r is not one of %s' % (mode, MODES))
    extra = []
    if mode == 'FACTORY' and isinstance(spec, dict):
        for st in spec.get('steps') or []:
            if isinstance(st, dict) and st.get('qualification_run'):
                extra.append(_cause('INADMISSIBLE', '%s.mode.qualification_run' % st.get('step_id'),
                                    'a declared qualification run is research qualification; it is admitted only in QUALIFY'))
    if mode == 'FACTORY':
        if safety is None:
            safety = {'schema': common.schema('execution-safety'), 'verdict': 'NOT_VERIFIED',
                      'prerequisites': [_prereq(pid, 'NOT_VERIFIED', 'not assessed (only admit() runs the verifier)')
                                        for pid in EXECUTION_SAFETY_PREREQUISITES]}
        extra += _safety_causes(safety)
    blocking, findings = [], []
    step_family = {st.get('step_id'): st.get('family') for st in ((spec or {}).get('steps') or []) if isinstance(st, dict)} \
        if isinstance(spec, dict) else {}
    for c in list(causes) + extra:
        cls, check = c.get('class'), c.get('check')
        basis = _research_only(cls, check, step_family) if mode == 'FACTORY' else None
        lift_basis = (lifted or {}).get((cls, check)) if mode == 'FACTORY' else None
        if basis:
            findings.append(dict(c, category='RESEARCH_ONLY', blocking=False, basis=basis))
        elif lift_basis:
            findings.append(dict(c, category='GOVERNED_LIFT', blocking=False, basis=lift_basis))
        else:
            blocking.append(dict(c, category=CATEGORIES.get(cls, 'UNCLASSIFIED'), blocking=True))
    if any(b['category'] == 'UNCLASSIFIED' for b in blocking):
        outcome = 'INADMISSIBLE'   # an unknown cause class never admits
    else:
        outcome = next((cls for cls in PRECEDENCE if any(b['class'] == cls for b in blocking)), 'ADMISSIBLE')
    if mode == 'FACTORY' and outcome == 'ADMISSIBLE' and (safety or {}).get('verdict') != 'VERIFIED':
        outcome = 'INADMISSIBLE'   # invariant: FACTORY never admits without VERIFIED execution safety
    by_cat = {}
    for b in blocking:
        by_cat.setdefault(b['category'], []).append(b)
    # Admission can only say whether the admission-time scientific requirements hold; qualification itself needs evidence.
    if mode == 'QUALIFY':
        sci_blocked = any(b['category'] == 'SCIENTIFIC' for b in blocking)
        qual = 'ADMISSION_REQUIREMENTS_NOT_MET' if sci_blocked else 'ADMISSION_REQUIREMENTS_MET'
    else:
        qual = 'NOT_CLAIMED'
    out = {'schema': common.schema('mode-admission'), 'mode': mode,
            'execution_admission': outcome,
            'legacy_verdict': verdict,
            'blocking_causes': blocking,
            'blockers_by_category': by_cat,
            'scientific_findings': findings,
            'scientific_qualification': qual,
            'research_only_allowlist': (sorted(FACTORY_RESEARCH_ONLY_CHECKS) + sorted(
                '<step>%s (%s, %s)' % (sfx, f, c) for c, sfx, f in FACTORY_RESEARCH_ONLY_STEP_CHECKS)) if mode == 'FACTORY' else [],
            'consumed_by_lifecycle': False,
            'note': ('Read-only decision surface. lifecycle still gates on `verdict` (the legacy verdict). '
                     'execution_admission is not an authorization to inject; the adopted grant and the executor safety '
                     'controls still apply.')}
    if mode == 'FACTORY':
        out['execution_safety'] = safety
    return out
