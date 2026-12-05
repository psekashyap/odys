"""Portable launch inputs for one guarded arena episode stage (P4; replaces the F06 smoke's historical template directory).

episode_launch() builds the experiment spec for launch_prep.prepare(guarded=True, experiment=...): the unchanged pinned launcher
day8eng/regress/cp-prep/tools/launch_v2.py ("runner.py's experiment for every D9 episode") with a LAUNCH.json in exactly its
contract (day8-live02.launch-v2.v1: identities, roots, receipts, expected binding and world), derived only from:
  - the APPROVED release candidate: arena-gate / admit-tool digests and the source revision;
  - a QUALIFIED actuator receipt (arena.fault.qualification.receipt.v1) produced by `arena-gate qualify` on THIS build and
    cluster (Gate A: the six-step exact-ID actuator harness - prepare, inject, observe actuation, observe effect, recover, verify
    recovery). The receipt is actuator-mechanism safety admission, not research qualification; it is re-validated here against
    the release and the cluster, and again by launch_v2 and admit-tool admit. It is never fabricated or bypassed;
  - the factory-target targets document and its world-bundle identity (the world the episode will generate from its seed).
Every path in LAUNCH.json is the final staged path inside the prepared run dir, so the inputs are only usable by that one plan.
The episode environment keys are the existing F06 builder's (ops/factory/v2/smoke/f06_smoke.py episode_env), with every D9
pilot/production key empty and application remediation OFF.

Two launch routes (generalization mission):
  QUALIFY  episode_launch() above: launch_v2 + admit-tool admit + `arena-gate run`, which require a QUALIFIED Gate-A receipt.
           Unchanged; it is research qualification and stays available.
  FACTORY  factory_episode_launch(): `arena-gate factory-run` directly, with NO receipt, NO launch_v2 and NO admit-tool admit.
           The actuator is admitted by direct checks instead (the Go FACTORY_EPISODE gate, arena/cmd/arena-gate/factoryrun.go):
           an F1-F6 actuator with a registered definition, its bound parameters, its target's provider kind and world service,
           the expected world bundle, the approved executable and revision, the discovered cluster, and a maximum run taken
           from the ADOPTED policy (wallclock.episode_max_s). Provider actuators (F07-F09: Kafka, RabbitMQ, MinIO) need an
           explicit operator opt-in. F04 is refused unless its governed lift verifies (f04_activation). Scenarios: E2 / E5
           (one fault), E3 (independent) and E4 (causal chain).
Both routes bind the expected episode (F3): expected_episode() names the episode id, seed, faults and the namespace the
executor will create (arena-<episode id>, materialize.EpisodeNamespace); launch_prep.prepare(expected=...) refuses a plan
whose namespace or experiment argv / LAUNCH.json disagree, and the guarded backend and the verdict compare the executor's own
records against it.

What this does NOT build: the Gate-A qualification stage inputs. A family's Gate-A driver needs family-specific safety inputs
(for F-BAD-DEPLOY: the bad-image recipe build, IMAGE-VERIFY and NODES-VERIFY records, live UID binding of the owned Deployment;
qual_driver_v6_def010.py). Those come from the operator's environment and are reported as a blocker, not synthesised.
"""
import json
import os
import re

from . import common, release_proof, safety_policy

RECEIPT_SCHEMA = 'arena.fault.qualification.receipt.v1'
LAUNCH_SCHEMA = 'day8-live02.launch-v2.v1'
ACTUATOR_RE = re.compile(r'^F-[A-Z0-9-]{2,40}$')
ID_RE = re.compile(r'^[a-z0-9][a-z0-9._-]{0,94}$')
SCENARIOS = ('E1', 'E2', 'E3', 'E4', 'E5')
REMEDIATION_ENV = 'ARENA_FACTORY_AUTO_REMEDIATION'
# f06_smoke.episode_env keys: the run roots under the stage, and every D9 pilot / production / diagnostic key empty.
EMPTY_KEYS = ('ARENA_FACTORY_V4_CONTEXT', 'ARENA_D9_PILOT_AUTHORITY', 'ARENA_D9_PILOT_AUTHORITY_SHA256', 'ARENA_D9_SLOT_GATE_A_RECEIPT',
              'ARENA_D9_CLUSTER_UID', 'ARENA_D9_ALLOW_PROVIDER_UNVERIFIED', 'ARENA_D9_PROVIDER_QUALIFY_OPERATOR',
              'ARENA_DIAGNOSTIC_MINIO_IMAGE', 'ARENA_EPISODE_PG_ROUTE')
# Dual-cadence BRAIN_5S plane (arena R2, cmd/arena-gate brain_plane_5s.go: unset, empty or 'off' is OFF; 'on' is ON). It is NOT
# in EMPTY_KEYS, so every OFF launch env is byte-identical to before; an ambient value never reaches the executor because the
# guarded backend starts the runner without it (arena_episode.runner_env). A FACTORY episode is ON only through
# factory_episode_launch(brain_plane_5s=True), which writes 'on' into the sealed experiment_env (RUNNER.json / PLAN.json, under
# the operator GO's config_sha256), and only on a release whose arena-gate implements the control:
BRAIN_PLANE_5S_ENV = 'ARENA_BRAIN_PLANE_5S'
RELEASE_BRAIN_PLANE_5S = (
    # release candidate exact-stage dual-cadence R2 (branch release-candidate-dual-cadence-72427b7-exact-stage-r2,
    # docs/odys-integration/DUAL-CADENCE-CANDIDATE.md R2): implements ARENA_BRAIN_PLANE_5S. Listing it here states what that
    # source implements; it approves nothing (release_proof still needs the installed, approved CANDIDATE).
    'f38adc3806a9a6f25007f8bdfbb67881e1d225ad',
    # the consolidated candidate (branch release-candidate-consolidated-f38adc38): f38adc38 + guard v5 + the Kafka deploy retry;
    # its BRAIN_5S sources (cmd/arena-gate brain_plane_5s.go, run.go, episodeharness dual_cadence.go) are f38adc38's, unchanged
    '3f5b8d5f0dac3e0bcc50f6dc0e6782c4db4e6a53',
    # the live-observation release (rc/odys-live-v1-arena 86dd1e4f): brain_plane_5s.go and its run.go wiring unchanged, and the
    # live lane reads the same BRAIN_5S plane for its live views
    '86dd1e4f1cf3cd7733e6d31f04f0cfb930f70d04',
)
# The consolidated candidate release (port branch factory-port-3f5b8d5f). Its build facts exist only after the reproducible
# build: until both are filled (by the reviewed post-build commit) EVERY admission on this revision refuses (pending_build_problem:
# planner.offer_problem, family_inputs.build, the catalog). Never filled by hand from anything but the build record.
PENDING_BUILD = 'PENDING_BUILD'
CONSOLIDATED_REVISION = '3f5b8d5f0dac3e0bcc50f6dc0e6782c4db4e6a53'
# POST-BUILD (lane B, ~/factory-work/rc-cons-20261118T053743Z: REPRODUCIBLE=YES, PORTABLE_CHECK=PASS): the values below are the
# build records' own. ~/factory-work/rc-cons-CANDIDATE.json (sha256 below) is installed byte-identical as releases/CANDIDATE.json
# (the installation is a byte copy: today's installed f38adc38 CANDIDATE.json = rc-dc-r2-CANDIDATE.json, both f65bda4c...);
# rc-cons-IMAGE-BUILD.json image_id (tag localhost/arena-runtime:3f5b8d5f0dac, OCI revision 3f5b8d5f).
CONSOLIDATED_BUILD = {'release_id': '3f5b8d5-CONSOLIDATED-GUARD-V5-RELEASE-CANDIDATE',
                      'candidate_sha256': 'e29e2596d240e4cbbf15b1a5b4d33414893af5bd96ce1e805de200b8904b3793',
                      'runtime_image_digest': 'sha256:f932bdc8e2ee2dd484c5914078fe44b5680df5c2786b12c2bf9d256c73d657d2'}


# The live-observation release (rc/odys-live-v1-arena; arena tree 922109c8). Filled only by the reviewed post-build commit
# from the build records (two portable checks, release_proof candidate, the image build); until then every admission on it
# refuses, as for CONSOLIDATED_BUILD.
LIVE_REVISION = '86dd1e4f1cf3cd7733e6d31f04f0cfb930f70d04'
# POST-BUILD (~/factory-work/rc-live-a-20261125T034139Z and rc-live-b-20261125T040140Z: both REPRODUCIBLE=YES,
# PORTABLE_CHECK=PASS, all four release builds byte-identical): rc-live-CANDIDATE.json and rc-live-IMAGE-BUILD.json.
LIVE_BUILD = {'release_id': '86dd1e4-LIVE-OBSERVATION-RELEASE-CANDIDATE',
              'candidate_sha256': 'f560444481c748a519dd695c7e42d7c0159e57415005a2d51c39e7412699b8bd',
              'runtime_image_digest': 'sha256:4653479884742a14619b94bae02a2e4e81723c537d2e16829288068463a00044'}


def pending_build_problem(revision):
    """None unless `revision` is the consolidated candidate and its build facts are still PENDING_BUILD (then the refusal)."""
    if revision == CONSOLIDATED_REVISION and PENDING_BUILD in CONSOLIDATED_BUILD.values():
        return ('PENDING_BUILD: release %s has no recorded build yet (family_inputs.CONSOLIDATED_BUILD %s is unfilled); every '
                'admission on it refuses until the reviewed post-build commit fills the candidate sha256 and runtime image'
                % (revision[:12], sorted(k for k, v in CONSOLIDATED_BUILD.items() if v == PENDING_BUILD)))
    if revision == LIVE_REVISION and PENDING_BUILD in LIVE_BUILD.values():
        return ('PENDING_BUILD: release %s has no recorded build yet (family_inputs.LIVE_BUILD %s is unfilled); every admission '
                'on it refuses until the reviewed post-build commit fills the candidate sha256 and runtime image'
                % (revision[:12], sorted(k for k, v in LIVE_BUILD.items() if v == PENDING_BUILD)))
    return None


ROOT_KEYS = {'ARENA_WORLD_ARTIFACT_ROOT': 'world-artifacts', 'ARENA_EPISODE_TELEMETRY_ROOT': 'telemetry', 'ARENA_EPISODE_LOG_ROOT': 'logs',
             'ARENA_EPISODE_PROOF_ROOT': 'proof', 'ARENA_EPISODE_JOURNAL_DIR': 'journal', 'ARENA_EPISODE_ARCHIVE_DIR': 'archive',
             'ARENA_DATASET_DIR': 'dataset'}


# F1-F6: the CONTRACT_VERIFIED actuators (arena/internal/fault/actuator Registrations); FACTORY admits only these.
FACTORY_ACTUATORS = ('F-POD-CRASH', 'F-SERVICE-LATENCY', 'F-ERROR-RATE', 'F-PG-LOCK-CONTENTION', 'F-REDIS-LATENCY', 'F-BAD-DEPLOY')
# IMPLEMENTED_UNVERIFIED provider actuators: FACTORY-selectable only with an explicit operator opt-in (V1 results do not transfer).
PROVIDER_ACTUATORS = ('F-KAFKA-CONSUMER-SLOWDOWN', 'F-RABBIT-CONSUMER-SLOWDOWN', 'F-MINIO-LATENCY')
FACTORY_SCENARIOS = {1: ('E2', 'E5'), 2: ('E3', 'E4', 'E3/v10', 'E4/v11')}   # E3 independent, E4 causal chain (cause first)
# Exact versioned executor scenario tokens (arena-gate factory-run factoryScenarioToken, release candidate v10,
# docs/factory-v2/RELEASE-CANDIDATE-V10.md): base shape, the second member the executor requires (E3/v10: the F01
# CONTROLLER_RECONCILE member; E4/v11: the F01 effect), and the smallest declared maximum run the executor admits
# (factoryTimeline + cleanupTimeout: E3/v10 16 m + 5 m, E4/v11 18 m + 5 m). Nothing else is a versioned token.
VERSIONED_SCENARIOS = {'E3/v10': {'base': 'E3', 'second_actuator': 'F-POD-CRASH', 'min_max_run_s': 1260},
                       'E4/v11': {'base': 'E4', 'second_actuator': 'F-POD-CRASH', 'min_max_run_s': 1380}}
# The release identities (source revision) whose arena-gate implements each versioned token. The pinned release c4328fd
# implements none; dd843a6 is the PROPOSED, NOT INSTALLED candidate (branch release-candidate-v10-f04). A token is offered
# and launched only when the lab's installed release (store releases/CANDIDATE.json source.revision) is listed here.
RELEASE_SCENARIO_TOKENS = {
    'dd843a6a63bba2dec26fe3a87ca237f022736644': ('E3/v10', 'E4/v11'),
    # release candidate Path A (branch release-candidate-pathA, docs/factory-v2/RELEASE-CANDIDATE-PATHA.md): dd843a6 plus the
    # run-level pre-injection gate; it keeps both versioned tokens unchanged (CANDIDATE, NOT INSTALLED)
    'af2ad14de90c1f50373dfe4e690ef00fc12aecec': ('E3/v10', 'E4/v11'),
    # release candidate F04 factory-target (branch release-candidate-f04-v2target, docs/factory-v2/RELEASE-CANDIDATE-F04-V2TARGET.md):
    # af2ad14 plus factory-target / production.WorldJudge judging world_overrides; the arena-gate, episodeharness, dataset and
    # worldgen sources are unchanged (arena-gate links the changed production package; no behaviour change found, review NIT)
    '72427b77eb70b2c86df32ba21b2e254eab12db0c': ('E3/v10', 'E4/v11'),
    # NOT listed (port review MAJOR-1, coordinator decision): on f38adc38 and the consolidated candidate 3f5b8d5f the compound
    # tokens E3/v10 / E4/v11 are bound ONLY through the catalog (catalog.RELEASE_BINDINGS catalog_tokens, with the
    # source-identity evidence), so IC-2v2 / DC-2v2 / QW-1v2 / DC-1v2 run there only while a catalog authorization governs them
}
RELEASE_NOT_INSTALLED = 'RELEASE_NOT_INSTALLED'
# The run-level pre-injection screen gate (ARENA_FACTORY_PRE_INJECTION_GATE, schema arena.factory.pre-injection-screen.v1): the
# release identities whose arena-gate implements it, and the exact command lines it admits there
# (arena/cmd/arena-gate/pre_injection_gate.go:68-79 gateTokenProblem at af2ad14): `E2 F-SERVICE-LATENCY` (ordinary F02,
# V2-F02:E2/v1) and `E4/v11 F-SERVICE-LATENCY F-POD-CRASH` (DC-1, V2-DC-1:F02>F01/v2). Every other token, member order or
# release is refused, before anything is staged.
GATE_SHAPES = {'E2': ('F-SERVICE-LATENCY',), 'E4/v11': ('F-SERVICE-LATENCY', 'F-POD-CRASH')}
RELEASE_GATE_TOKENS = {
    # Joint F02 Path A + DC-1v2 rebinding (docs/factory-v2/F02-PATHA-DC1V2-REBIND-72427B7.md): this table is Path A's only
    # runtime release check, so it lists exactly the release Path A / DC-1v2 are bound to (rules/f02_path_a.RELEASE_REVISION,
    # evaluator/compound_recovery_dc1.GATE_RELEASES). Rebound 72427b7 -> f38adc38 (branch factory-catalog-f02-dc1-rebind): the
    # gate sources are object-identical (arena/cmd/arena-gate/pre_injection_gate.go 89e15932, factoryrun.go 4a3a207d,
    # episodeharness/pre_injection_gate.go 435a254b, dataset/manifest_gate.go 5025efe3; catalog.RELEASE_BINDINGS). 72427b7 stays
    # listed: it implemented the gate, and the sealed Path A lane / ORDINARY / DC-1 v2 evidence it produced must keep verifying
    # (f02_lane.gate_evidence); new launches are bound to f38adc38 by rules/f02_path_a.RELEASE_REVISION (the contract, the lane
    # control and its authorization line). E4/v11 itself is bound on f38adc38 only through the catalog (RELEASE_SCENARIO_TOKENS
    # is unchanged).
    '72427b77eb70b2c86df32ba21b2e254eab12db0c': {'schema': 'arena.factory.pre-injection-screen.v1', 'tokens': ('E2', 'E4/v11')},
    'f38adc3806a9a6f25007f8bdfbb67881e1d225ad': {'schema': 'arena.factory.pre-injection-screen.v1', 'tokens': ('E2', 'E4/v11')},
    # the consolidated candidate: the gate sources are object-identical (pre_injection_gate.go 89e15932 / 435a254b,
    # manifest_gate.go 5025efe3); new Path A / DC-1 v2 launches are bound to it (rules/f02_path_a.RELEASE_REVISION), the two
    # releases above stay listed only so that their sealed evidence verifies
    '3f5b8d5f0dac3e0bcc50f6dc0e6782c4db4e6a53': {'schema': 'arena.factory.pre-injection-screen.v1', 'tokens': ('E2', 'E4/v11')},
}


def brain_plane_5s_problem(value, revision):
    """None when the BRAIN_5S choice is admissible: exactly False, or exactly True on a release listed in
    RELEASE_BRAIN_PLANE_5S; else why."""
    if value is not True and value is not False:
        return 'brain_plane_5s must be true or false, got %r' % (value,)
    if value and revision not in RELEASE_BRAIN_PLANE_5S:
        return ('%s: the installed release %s does not implement %s (the dual-cadence BRAIN_5S control); --brain-plane-5s on '
                'needs a release listed in RELEASE_BRAIN_PLANE_5S (%s)' % (RELEASE_NOT_INSTALLED, (revision or 'UNKNOWN')[:12],
                                                                          BRAIN_PLANE_5S_ENV, ', '.join(r[:12] for r in RELEASE_BRAIN_PLANE_5S)))
    return None


def release_gate_problem(token, revision):
    """None when the release with this source revision implements the pre-injection gate for the executor scenario token,
    else the precise RELEASE_NOT_INSTALLED reason (the installed dd843a6 implements no gate)."""
    g = RELEASE_GATE_TOKENS.get(revision or '') or {}
    if token in GATE_SHAPES and token in g.get('tokens', ()):
        return None
    have = sorted(r[:12] for r, x in RELEASE_GATE_TOKENS.items() if token in x['tokens'])
    return ('%s: the installed release %s does not implement the run-level pre-injection gate (%s) for %s (arena-gate '
            'factory-run would ignore or refuse ARENA_FACTORY_PRE_INJECTION_GATE); it is implemented only by release source %s, '
            'which is not the installed release' % (RELEASE_NOT_INSTALLED, (revision or 'UNKNOWN')[:12],
                                                    'arena.factory.pre-injection-screen.v1', token, ', '.join(have) or 'none'))


def gate_shape_problem(scenario, acts):
    """None when (scenario, actuators) is exactly one of the two command lines the gate applies to, else why."""
    want = GATE_SHAPES.get(scenario)
    if want is None or tuple(acts) != want:
        return ('the pre-injection gate applies only to `E2 F-SERVICE-LATENCY` (ordinary F02) and `E4/v11 F-SERVICE-LATENCY '
                'F-POD-CRASH` (DC-1); refused for %s %s' % (scenario, list(acts)))
    return None


def release_token_problem(token, revision):
    """None when the release with this source revision implements the executor scenario token, else the precise reason."""
    if token not in VERSIONED_SCENARIOS:
        return None
    if token in RELEASE_SCENARIO_TOKENS.get(revision or '', ()):
        return None
    have = sorted(r[:12] for r, t in RELEASE_SCENARIO_TOKENS.items() if token in t)
    return ('%s: the installed release %s does not implement the executor scenario token %s (arena-gate factory-run '
            'refuses it as an unknown scenario version); it is implemented only by release source %s, which is not the '
            'installed release' % (RELEASE_NOT_INSTALLED, (revision or 'UNKNOWN')[:12], token, ', '.join(have) or 'none'))
# F04: the drain is unbounded under the fixed hold (docs/day9/KNOWN-LIMITATIONS.md) unless bounded by a world lock_timeout.
REFUSED_ACTUATORS = {'F-PG-LOCK-CONTENTION': 'F04 lock contention: SAFETY_APPROVAL_PENDING. Without a world lock_timeout its drain '
                                             'is unbounded under the fixed hold; arena-gate factory-run implements the bounded-lock '
                                             'lane (lock_timeout on the target datastore + operator approval), but FACTORY '
                                             'admission keeps F04 refused until the operator adopts that lane'}
OPERATOR_RE = re.compile(r'^[a-z][a-z0-9._-]{0,63}$')   # fault.NewOperatorOptIn
# F04 activation (docs/factory-v2/F04-ACTIVATION-CHANGE.md; F04-BOUNDED-LOCK-LIFT-PACKAGE section 6). REFUSED_ACTUATORS stays the
# default; F-PG-LOCK-CONTENTION leaves it only while f04_activation() verifies the operator's governed lift, re-read on every call.
F04_ACTUATOR = 'F-PG-LOCK-CONTENTION'
F04_APPROVAL_ENV = 'ARENA_FACTORY_F04_BOUNDED_LOCK_APPROVAL'   # arena-gate factoryrun.go:104 (EnvFactoryF04BoundedLockApproval)
F04_SCENARIO = 'E2'                                           # the lift adopts ONE F04 E2 episode: no E5, no compound
# F04-LIVE-2026-11-13-R2-INVALID: with ARENA_EPISODE_PG_ROUTE empty the executor's resolver dials the datastore ClusterIP
# from the host (fault/live/resolver.go episodePGRoute, the forbidden host route on kind) and F04 was NOT_APPLIED ("postgres
# unreachable"). An F04 episode uses the executor's existing route v2 (DEF-009): a loopback `kubectl port-forward
# service/<datastore>` (liveworld.GateAPostgresDSN), released with the resolver. Every other launch keeps the key empty.
F04_PG_ROUTE_ENV = 'ARENA_EPISODE_PG_ROUTE'                    # fault/live.EnvEpisodePGRoute
F04_PG_ROUTE = 'portforward'                                   # the only non-empty value episodePGRoute accepts
# The decision header of F04-BOUNDED-LOCK-LIFT-PACKAGE section 9.2; the operator name must be one the executor accepts
# (fault.NewOperatorOptIn operatorPattern, arena/internal/fault/registry.go:125, = OPERATOR_RE).
F04_DECISION_RE = re.compile(r'^F04-BOUNDED-LOCK DECISION \(operator: ([^,()]+), [^()]+\)$')


def _whole_token(token, text):
    """token occurs in text delimited on both sides: no adjacent letter, digit, '_', '-' or '.', except a sentence-ending
    '.' not followed by a word character (so LOCK_TIMEOUT_MS = 4000, a longer sha or ...bounded-lock.v10 never match)."""
    return re.search(r'(?<![\w.-])%s(?![\w-]|\.\w)' % re.escape(token), text) is not None


def f04_activation(approved_root, own_run=None):
    """(operator, problems): the governed F04-BOUNDED-LOCK lift (f04_lift_activation) first, unchanged. Only when it refuses
    and an in-force catalog authorization lists F04 (catalog.f04_route: same bounded-lock rule digest, budget, cooldown,
    validity, revocation, STOP) is the authorization's approver returned instead. With no catalog authorization naming the
    installed release, the result is exactly f04_lift_activation's. The consumed lifts are never reactivated: the lift route
    still refuses them; the catalog counts only its own uses (own_run: the run's own catalog use after its GO)."""
    op, why = f04_lift_activation(approved_root, own_run=own_run)
    if not why:
        return op, why
    try:
        from . import catalog
        cop, cwhy = catalog.f04_route(approved_root, own_run=own_run)
    except Exception as e:   # noqa: BLE001 - an unverifiable catalog route never activates F04
        return None, why + ['catalog F04 route could not be verified: %s: %s (fail closed)' % (type(e).__name__, e)]
    return (cop, []) if cop else (None, why + cwhy)


def f04_lift_activation(approved_root, own_run=None):
    """(operator, problems). problems == [] only when the F04-BOUNDED-LOCK lift verifies (rules/f04_bounded_lock.adoption, which
    re-verifies the 0444 record, the rule module bytes, the decision / dossier / review re-hash) AND the decision it binds carries
    exactly one section-9.2 header naming an operator the executor accepts, and names the rule sha256, LOCK_TIMEOUT_MS and the
    edge policy it adopts. Fail closed: no store, any lift problem or any exception keeps every F04 refusal in force."""
    if not approved_root:
        return None, ['no lab store approved root: the F04-BOUNDED-LOCK lift cannot be verified']
    try:
        from .rules import f04_bounded_lock as f4, lift
        why = list(f4.adoption(approved_root))
        if why:
            return None, why
        rec, why = lift.verify(approved_root, f4.LIFT_ID, f4.FAMILY, f4.RULE_ID, f4.RULE_SHA256, os.path.abspath(f4.__file__))
        if why:
            return None, why
        text = common.read_text(rec['decision']['path'])
        heads = [m.group(1).strip() for m in (F04_DECISION_RE.match(ln.strip()) for ln in text.splitlines()) if m]
        if len(heads) != 1:
            return None, ['the decision the lift binds has %d "F04-BOUNDED-LOCK DECISION (operator: <name>, <UTC>)" header(s); '
                          'exactly one is required' % len(heads)]
        op = heads[0]
        if not OPERATOR_RE.match(op):
            why.append('the decision operator %r is not a name the executor accepts (%s, fault.NewOperatorOptIn)' % (op, OPERATOR_RE.pattern))
        for label, need in (('rule sha256', f4.RULE_SHA256), ('lock timeout', 'LOCK_TIMEOUT_MS = %d' % f4.LOCK_TIMEOUT_MS),
                            ('edge policy', f4.EDGE_POLICY_RULE)):
            if not _whole_token(need, text):
                why.append('the decision does not name the %s %s (as a whole token)' % (label, need))
        if why:
            return None, why
        # MAJOR-1 (reviews/LIFT-F04-DRAFT-REVIEW.md): the exact decision for the installed release, its authority binding to
        # kind-odys-factory and the lab scope, and single use (f04_governance); the token checks above stay as a first gate
        from . import f04_governance
        gop, why = f04_governance.static_problems(approved_root, rec, own_run=own_run)   # own_run: lifecycle after the GO
        if why:
            return None, why
        if gop != op:
            return None, ['the decision operator parses as %r and %r: refused' % (op, gop)]
        return op, []
    except Exception as e:   # noqa: BLE001 - an unverifiable lift never activates F04
        return None, ['the F04-BOUNDED-LOCK lift could not be verified: %s: %s (fail closed)' % (type(e).__name__, e)]
# arena/internal/liveworld/deploy_cli.go DiagnosticMinIOImage (the only value EnvDiagnosticMinIOImage accepts)
DIAGNOSTIC_MINIO_IMAGE = 'cgr.dev/chainguard/minio@sha256:ad134b2dd572ae0d989d6807c3e45516cc75a34883a8021db2ff04be5d1d496a'
NAMESPACE_PREFIX = 'arena-'        # materialize.EpisodeNamespace
HEX40 = re.compile(r'^[0-9a-f]{40}$')
HEX64 = re.compile(r'^[0-9a-f]{64}$')


class FamilyInputsRefused(ValueError):
    pass


def episode_namespace(episode_id):
    return NAMESPACE_PREFIX + episode_id


def expected_episode(episode_id, episode_seed, faults):
    """The binding every later check compares against (F3)."""
    return {'episode_id': episode_id, 'episode_seed': episode_seed, 'faults': list(faults),
            'namespace': episode_namespace(episode_id)}


def expected_binding_problems(expected, namespace, argv, launch=None):
    """Does a prepared plan run exactly the expected episode? argv: the rendered experiment argv; launch: the staged
    LAUNCH.json of the QUALIFY route (or None). Empty = yes."""
    if not isinstance(expected, dict):
        return ['no expected episode binding']
    ep, seed, faults = expected.get('episode_id'), expected.get('episode_seed'), expected.get('faults')
    why = []
    if not (isinstance(ep, str) and ID_RE.match(ep)) or not isinstance(seed, int) or isinstance(seed, bool) or seed < 0 \
            or not isinstance(faults, list) or not faults:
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
        why.append('the experiment is neither `arena-gate factory-run` nor a launch_v2 LAUNCH.json: its episode is unbound')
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
        'targets': fin('inputs/targets.json'), 'targets_sha256': release_proof._sha_bytes(traw),
        'expected_binding': {'executable_sha256': candidate['binaries']['arena-gate']['sha256'], 'vcs_revision': candidate['source']['revision'],
                             'go_version': candidate['toolchain']['go_version'], 'kube_context': kube_context, 'cluster_uid': cluster_uid},
        'expected_world_bundle_sha256': expected_world_bundle_sha256, 'expected_world': targets['episode']['world'],
        'evidence_root': st, 'receipt_bundle_dir': os.path.join(st, 'receipt-bundle'),
        'roots': [root],
        'receipts': [{'actuator': actuator, 'source_path': fin('inputs/%s.json' % actuator), 'sha256': release_proof._sha_bytes(rraw),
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
    return {'experiment': {'tools': ['launch_v2'],
                           'files': {'LAUNCH.json': launch_out, 'targets.json': targets_path, actuator + '.json': receipt_path},
                           'argv': ['{interpreter}', '-I', '-B', '{tool:launch_v2}', '{file:LAUNCH.json}'], 'env': env},
            'launch': launch, 'run_dir': run, 'route': 'QUALIFY', 'namespace': episode_namespace(episode_id),
            'expected_evidence': expected_episode(episode_id, episode_seed, [actuator])}


def factory_episode_launch(run_dir, candidate, policy, actuators, scenario, episode_id, episode_seed, targets_path,
                           expected_world_bundle_sha256, cluster_uid, kube_context, prometheus_url, provider_opt_in=None,
                           experiment_options=None, experiment_options_sha256=None, approved_root=None,
                           pre_injection_gate=None, pre_injection_gate_sha256=None, brain_plane_5s=False):
    """The FACTORY experiment spec for launch_prep.prepare(guarded=True, experiment=..., expected=...): `arena-gate
    factory-run` from the staged approved release, with no receipt. actuators: one (E2, E5) or two (E3 independent, E4
    causal chain: cause first). Refuses (FamilyInputsRefused) anything FACTORY does not support; the Go side re-checks every
    expectation directly before the cluster is touched. provider_opt_in: the operator who opts this episode in to its
    provider actuator(s) (F07-F09); without it they are refused. experiment_options_sha256: the planner's pin of the sealed
    options bytes (F02 Path B, rules/f02_path_b.py); a file that does not re-hash to it is refused. approved_root: the lab
    store's approved root; F04 (F-PG-LOCK-CONTENTION) is refused unless f04_activation(approved_root) verifies there, and
    then only as the one E2 fault, with ARENA_FACTORY_F04_BOUNDED_LOCK_APPROVAL=<the lift's operator>.
    pre_injection_gate / _sha256: the planner's sealed run-level gate file and its pin (release candidate Path A,
    rules/f02_path_a.py); refused unless the release implements the gate (release_gate_problem), the command line is one of the
    two GATE_SHAPES, no experiment options are given (exclusive), a Prometheus URL is set and the file re-verifies
    (executor_config.verify_gate_file). Without it nothing changes: no gate key is added to the env."""
    acts = [actuators] if isinstance(actuators, str) else list(actuators or [])
    if not acts or len(acts) != len(set(acts)):
        raise FamilyInputsRefused('actuators %r: one, or two distinct' % (acts,))
    f04_operator = None
    if F04_ACTUATOR in acts:
        f04_operator, f04_why = f04_activation(approved_root)
        if f04_why or acts != [F04_ACTUATOR] or scenario != F04_SCENARIO:
            f04_operator = None
    for a in acts:
        if a in REFUSED_ACTUATORS and not (a == F04_ACTUATOR and f04_operator):
            raise FamilyInputsRefused('%s: %s' % (a, REFUSED_ACTUATORS[a]))
        if a in PROVIDER_ACTUATORS and not (isinstance(provider_opt_in, str) and OPERATOR_RE.match(provider_opt_in)):
            raise FamilyInputsRefused('%s is a provider actuator: FACTORY runs it only with an explicit operator opt-in '
                                      '(provider_opt_in); V1 provider results do not transfer' % a)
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
    why = pending_build_problem(rev) or brain_plane_5s_problem(brain_plane_5s, rev)
    if why:
        raise FamilyInputsRefused(why)
    if not (HEX64.match(exe) and HEX40.match(rev)):
        raise FamilyInputsRefused('the release candidate has no arena-gate digest / source revision')
    try:
        max_run = safety_policy.effective_limits(policy)['limits']['wallclock.episode_max_s']
    except Exception as e:   # noqa: BLE001 - no verified bound, no run
        raise FamilyInputsRefused('the policy gives no wallclock.episode_max_s: %s' % e)
    if not isinstance(max_run, (int, float)) or isinstance(max_run, bool) or not 0 < max_run <= 86400:
        raise FamilyInputsRefused('policy wallclock.episode_max_s %r is not a bounded positive duration' % (max_run,))
    vs = VERSIONED_SCENARIOS.get(scenario)
    if vs:
        why = release_token_problem(scenario, rev)
        if why and approved_root:
            # the catalog's evidence-backed binding (catalog.RELEASE_BINDINGS) under an in-force authorization listing exactly
            # this (token, actuators); with no catalog authorization for the installed release the refusal is unchanged
            from . import catalog
            cwhy = catalog.token_problem(os.path.dirname(os.path.abspath(approved_root)), scenario, acts, rev, cluster_uid)
            why = None if cwhy is None else why
        if why:
            raise FamilyInputsRefused(why)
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
        why = gate_shape_problem(scenario, acts) or release_gate_problem(scenario, rev)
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
            opt_sha = release_proof._sha_bytes(f.read())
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
                'ARENA_FACTORY_PROVIDER_OPT_IN': provider_opt_in if any(a in PROVIDER_ACTUATORS for a in acts) else '',
                'ARENA_V2_EXPERIMENT_OPTIONS': '{file:experiment-options.json}' if opt_sha else '',
                'ARENA_V2_EXPERIMENT_OPTIONS_SHA256': opt_sha or '',
                'PATH': '{bin_dir}:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin'})
    if f04_operator:
        env[F04_APPROVAL_ENV] = f04_operator   # only for an F04 episode whose lift verified above
        env[F04_PG_ROUTE_ENV] = F04_PG_ROUTE   # F04 only (above); the empty ClusterIP route cannot reach the episode DB
    if brain_plane_5s:
        env[BRAIN_PLANE_5S_ENV] = 'on'   # sealed (verified release above); OFF adds no key, so OFF stays byte-identical
    if gate_sha:
        # only for a gated F02 / DC-1 episode (verified above); every other launch env is byte-identical to before
        env.update({'ARENA_FACTORY_PRE_INJECTION_GATE': '{file:pre-injection-gate.json}',
                    'ARENA_FACTORY_PRE_INJECTION_GATE_SHA256': gate_sha})
    files = {'targets.json': targets_path}
    if opt_sha:
        files['experiment-options.json'] = experiment_options
    if gate_sha:
        files['pre-injection-gate.json'] = pre_injection_gate
    adm = {'gate': 'FACTORY_EPISODE', 'qualification': 'NOT_CLAIMED', 'receipts': 'NOT_USED',
           'provider_opt_in': env['ARENA_FACTORY_PROVIDER_OPT_IN'] or None}
    if brain_plane_5s:
        adm['brain_plane_5s'] = 'on'
    if f04_operator:
        adm['f04_bounded_lock_approval'] = f04_operator
        adm['f04_pg_route'] = F04_PG_ROUTE
    if gate_sha:
        adm['pre_injection_gate'] = {'schema': RELEASE_GATE_TOKENS[rev]['schema'], 'sha256': gate_sha}
    return {'experiment': {'tools': [], 'files': files,
                           'argv': ['{bin:arena-gate}', 'factory-run', scenario, episode_id, str(episode_seed)] + acts,
                           'env': env},
            'run_dir': run, 'route': 'FACTORY', 'namespace': episode_namespace(episode_id),
            'admission': adm,
            'expected_evidence': expected_episode(episode_id, episode_seed, acts)}
