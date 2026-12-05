"""F02 Path A: ordinary-E2 F02 (V2-F02:E2/v1) and DC-1 v2 (V2-DC-1:F02>F01/v2) behind the run-level pre-injection gate of
release candidate af2ad14 (docs/factory-v2/RELEASE-CANDIDATE-PATHA.md section 7; docs/factory-v2/PATHA-CONTROL-PLANE.md).

STATUS: PROPOSED, INERT. Nothing here is adopted, and the release it names is a CANDIDATE, not installed.

Why it exists. On af2ad14 `arena-gate factory-run` runs F-SERVICE-LATENCY as the ORDINARY version-4 E2 (the same plan id,
digest, onset, front door, timing and phase policy as every other family's E2) when the run carries a sealed gate file
(ARENA_FACTORY_PRE_INJECTION_GATE + _SHA256, schema arena.factory.pre-injection-screen.v1). The release evaluates the screen
on the admitted baseline before the first injection and refuses (ErrScreenRefused, nothing injected) on B x A x stress >=
ceiling (E2) or B x A x K x stress >= ceiling (E4/v11, K = worldgen.FailureRetryBound), or on missing telemetry. So:
  - V2-F02:E2/v1 is ORDINARY F02 E2 evidence, credited to F02 family coverage ONLY when the run executed on a release listed
    in family_inputs.RELEASE_GATE_TOKENS and its sealed manifest carries an admitted gate record whose pin is the staged gate
    file (rules/f02_lane.gate_evidence). It is never pooled with Path B (V2-F02:E2v8/v1, NON_COMPARABLE_WITH).
  - V2-DC-1:F02>F01/v2 is the E4/v11 causal chain F02 > F01 behind the same gate; it supersedes V2-DC-1:F02>F01/v1 (which
    stays refused) and has its own key family (DC-1v2, planner.COMPOUNDS).

Activation (every condition, re-checked on EVERY call; any problem means INERT and the F02 hold stands):
  activation()      the operator's LIFT-F02-MTA-1 verifies; its `conditions` carry exactly one entry with path_id PATH_ID
                    equal to condition() (CONTRACT_SHA256, THIS module's bytes and the gate compiler's module bytes); the
                    decision file it binds contains DECISION_LINE and D1_DECISION_LINE exactly (each on a line of its own);
                    the review it binds names CONTRACT_SHA256; and f02_bootstrap.activation() == [] (the amendment).
  dc1_activation()  activation() == [] AND a second condition (dc1_condition(): DC1_CONTRACT_SHA256) AND DC1_DECISION_LINE and
                    D2_DECISION_LINE in the decision AND the review names DC1_CONTRACT_SHA256.
Neither makes anything run: the installed release must implement the gate (release_problem), and the screen comes only from
the Path A lane (rules/f02_lane.py, its own 5 + 1 bootstrap under this identity: Path B observations do NOT transfer).

What this module never does: set or default A, stress or the ceiling (the screen comes from rules/f02_lane, which takes it
from f02_bootstrap.RULE['screen'] while the Path A lane is OPEN and from f02_mta1.derive over the Path A observations once it
is CLOSED); raise a ceiling; write anything except the one sealed gate file compile_gate() is asked for.
"""
import os
import re
import sys

if __package__ in (None, ''):   # run as a script: python3 -I -B ops/factory/v2/rules/f02_path_a.py rule
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
    import v2.rules  # noqa: F401
    __package__ = 'v2.rules'

from .. import common, executor_config as ec, family_inputs as fi
from . import f02_bootstrap as boot, f02_mta1 as base

PATH_ID = 'F02-PATH-A-GATE-1'
SCENARIO_IDENTITY = 'V2-F02:E2/v1'
KEY_FAMILY = 'F02A'           # planner candidate keys f02a.N -> experiment ids odys-factory-<uid8>-f02a-f02a-<n>
PATH_B_IDENTITY = 'V2-F02:E2v8/v1'
NON_COMPARABLE_WITH = (PATH_B_IDENTITY,)
# Rebound from af2ad14 to its successor 72427b7 (F02-PATHA-DC1V2-REBIND-72427B7.md): 72427b7 is af2ad14 plus the factory-target /
# production.WorldJudge world_overrides judge only; arena-gate's gate path, episodeharness, dataset and worldgen are unchanged
# (`git diff af2ad14 72427b7` touches only cmd/factory-target and internal/factory/production/judge.go). Nothing was ever signed or
# adopted for Path A / DC-1 v2 on af2ad14, so no approval carries over: the contract sha256s change and need a new decision.
# Rebound from 72427b7 to the installed f38adc38 (branch factory-catalog-f02-dc1-rebind; catalog.RELEASE_BINDINGS evidence):
# `git rev-parse <rev>:<path>` is identical at both revisions for arena/cmd/arena-gate/{factoryrun.go 4a3a207d,
# pre_injection_gate.go 89e15932, factory.go, experiment_v2.go}, arena/internal/episodeharness/{pre_injection_gate.go 435a254b,
# compound_e4_causal.go d76c3fd6, scenario.go f9d9f532}, arena/internal/dataset/{manifest_gate.go 5025efe3,
# manifest_causal.go b5b992fd}, arena/internal/{fault, worldgen 3474aeef, factory}. The contract sha256s change: a new
# LIFT-F02-MTA-1 decision and adoption are required (human only). The 72427b7 records keep their meaning (HISTORICAL_RELEASE).
# Re-pointed to the consolidated candidate 3f5b8d5f (port branch factory-port-3f5b8d5f): f38adc38 + guard v5 + the Kafka deploy
# retry; the gate / E2 / E4/v11 / worldgen / fault sources above are object-identical (catalog.RELEASE_BINDINGS). The build facts
# are family_inputs.CONSOLIDATED_BUILD (PENDING_BUILD until the reviewed post-build commit; every admission refuses meanwhile),
# so this contract sha256 is final only after the build: the LIFT-F02-MTA-1 re-adoption comes after it.
RELEASE_REVISION = fi.CONSOLIDATED_REVISION
RELEASE_ID = fi.CONSOLIDATED_BUILD['release_id']
CANDIDATE_SHA256 = fi.CONSOLIDATED_BUILD['candidate_sha256']
RUNTIME_IMAGE = 'localhost/arena-runtime@' + fi.CONSOLIDATED_BUILD['runtime_image_digest']
# the releases whose sealed Path A / DC-1 v2 evidence stays verifiable (never a new launch): 72427b7 (the lane, its 5 MEASURED
# observations, ORDINARY 1/1, DC-1 v2 1/1) and f38adc38 (the rebind, never adopted)
HISTORICAL_RELEASES = ('72427b77eb70b2c86df32ba21b2e254eab12db0c', 'f38adc3806a9a6f25007f8bdfbb67881e1d225ad')
HISTORICAL_RELEASE = HISTORICAL_RELEASES[0]
GATE_FILE = ec.GATE_FILE
DC1_KEY = 'DC-1v2'
DC1_ID = 'V2-DC-1:F02>F01/v2'
DC1_SUPERSEDES = 'V2-DC-1:F02>F01/v1'
MODULE = os.path.abspath(__file__)
COMPILER_MODULE = os.path.abspath(ec.__file__)

CONTRACT = {
    'path_id': PATH_ID, 'version': 1, 'scenario_identity': SCENARIO_IDENTITY, 'non_comparable_with': list(NON_COMPARABLE_WITH),
    'family': base.FAMILY, 'actuator': base.ACTUATOR, 'params': {'latency_ms': 100},
    'release': {'revision': RELEASE_REVISION, 'release_id': RELEASE_ID, 'candidate_sha256': CANDIDATE_SHA256,
                'route': 'arena-gate factory-run E2 <ep> <seed> F-SERVICE-LATENCY with ARENA_FACTORY_PRE_INJECTION_GATE(_SHA256) '
                         'and ARENA_PROMETHEUS_URL; no V2 experiment options (exclusive)',
                'scenario': 'E2 version 4, unchanged (plan id, digest, onset, 10 rps steady front door clamped by capacity, '
                            'timing, arena.phase-policy.v1)'},
    'gate': {'schema': ec.GATE_SCHEMA, 'file': GATE_FILE, 'keys': list(ec.GATE_KEYS), 'compiler': 'executor_config.pre_injection_gate '
             '+ write_gate (canonical JSON, write-once 0444, sha256 pin)',
             'floors_in_release': {'amplification': ec.GATE_AMPLIFICATION_FLOOR, 'stress': ec.GATE_STRESS_FLOOR,
                                   'decision_point': 'D-1'},
             'screen_source': 'rules/f02_lane Path A lane: OPEN -> f02_bootstrap.RULE screen (A 6.43 V1_REFERENCE floor, '
                              'stress 1.25, ceiling 300 rps); CLOSED -> f02_mta1.derive over the Path A MEASURED observations; '
                              'never defaulted here'},
    'l2_pre_injection_hook': 'the release gate (episodeharness PreInjectionGate.screen on the admitted baseline, before the '
                             'first injection); declared available only when the installed release implements the gate '
                             '(family_inputs.RELEASE_GATE_TOKENS) and the staged gate file re-verifies against the lane screen',
    'bootstrap': {'observations': 'Path A re-bootstraps: its own 5 MEASURED observations under <store>/registry/f02-mta1/path-a; '
                                  'Path B (load-profile front door) observations do NOT transfer (a separate reviewed decision '
                                  'would be needed)', 'lane': 'rules/f02_lane.py Path A (5 + 1, LAUNCH before GO, CLOSE after '
                                                              'execute, its own operator campaign authorization)'},
    'credit': 'F02 family coverage only from a V2-F02:E2/v1 run on a release listed in family_inputs.RELEASE_GATE_TOKENS whose '
              'sealed manifest carries an admitted pre_injection_gate record pinned to the staged gate file '
              '(rules/f02_lane.gate_evidence); never from V2-F02:E2v8/v1',
    'activation': 'LIFT-F02-MTA-1 verifies, adopts the bootstrap amendment, carries condition(); its decision carries '
                  'DECISION_LINE and D1_DECISION_LINE; its review names this contract sha256',
}
CONTRACT_SHA256 = common.sha256_obj(CONTRACT)
DECISION_LINE = 'ADOPT-F02-PATH: A scenario_identity=%s release=%s contract_sha256=%s' % (SCENARIO_IDENTITY, RELEASE_REVISION,
                                                                                        CONTRACT_SHA256)
D1_DECISION_LINE = ('DECIDE-D-1: ACCEPT release=%s gate_floors amplification>=%g stress>=%g raise-only hard-coded in the release'
                    % (RELEASE_REVISION, ec.GATE_AMPLIFICATION_FLOOR, ec.GATE_STRESS_FLOOR))

DC1_CONTRACT = {
    'compound': DC1_KEY, 'version': 2, 'scenario_identity': DC1_ID, 'supersedes': DC1_SUPERSEDES, 'executor_token': 'E4/v11',
    'members': [{'family': 'F02', 'actuator': base.ACTUATOR, 'role': 'cause', 'params': {'latency_ms': 100}},
                {'family': 'F01', 'actuator': 'F-POD-CRASH', 'role': 'effect', 'params': {'pod_count': 1}}],
    'relationship': 'causal_chain: effect on a distinct direct callee of the cause (a WorldSpec edge); neither member a traffic '
                    'entry; the same service is refused (planner.relation_problem, 70751e0)',
    'release': {'revision': RELEASE_REVISION, 'route': 'arena-gate factory-run E4/v11 <ep> <seed> F-SERVICE-LATENCY F-POD-CRASH '
                                                       'with the gate'},
    'rule_d2': {'release': 'B x A x K x stress < ceiling, K = worldgen.FailureRetryBound(world, cause, effect) >= 1 '
                           '(arena/internal/worldgen/failure_retry_bound.go:87-186; worldgen tree 3474aeef identical at 72427b7 '
                           'and f38adc38, unchanged since af2ad14)',
                'planner_mirror': 'planner.failure_retry_bound (same formula) selects only worlds with B_pred x A x K x stress '
                                  '< ceiling; the release stays authoritative',
                'effect_consumer': 'an effect service that consumes any queue is never selected: K does not bound a consumer '
                                   'backlog drained after the F01 pod returns, nor a one-time broker redelivery at the crash '
                                   '(release review 1 MAJOR-1; fail closed)',
                'admission_rederivation': 'admission re-derives K and the queue-consumer exclusion from the planner world record '
                                          'bound (with its sha256 and the expected world bundle) into the signed spec '
                                          '(f02_lane.dc1_world_problems; review r1 MINOR-1)',
                'launch_bound': 'LEGACY route: ONE DC-1 v2 launch per adopted lift record (the D-2 adoption), LAUNCH before GO, '
                                'CLOSE after execute (f02_lane DC-1 v2 ledger; review r1 MINOR-2); while an in-force catalog '
                                'authorization lists DC-1v2 that count is replaced by the catalog launch budget '
                                '(f02_lane.dc1_launch_problems); LAUNCH / CLOSE, open, halted and void rules unchanged',
                'void': 'an observed fault-window amplification above A x K, or any breaching guard tick, writes a global '
                        'f02_mta1 VOID: the F02 hold returns for every path (review r1 MINOR-2)'},
    'screen': 'the Path A F02 screen ONLY once the Path A lane is CLOSED (A derived from 5 MEASURED single-F02 observations); '
              'never the bootstrap floor (the amendment covers single-F02 lane episodes only)',
    'recovery_credit': 'NOT credited: the adopted compound-recovery evaluator (odys.factory.v2.compound-recovery.v1 r2) does not '
                       'list %s; a new evaluator revision and its own adoption are required' % DC1_ID,
    'activation': 'Path A active (activation() == []); the lift carries dc1_condition(); the decision carries DC1_DECISION_LINE '
                  'and D2_DECISION_LINE; the review names this contract sha256',
}
DC1_CONTRACT_SHA256 = common.sha256_obj(DC1_CONTRACT)
DC1_DECISION_LINE = 'ADOPT-DC-1-GATE: scenario_identity=%s release=%s contract_sha256=%s' % (DC1_ID, RELEASE_REVISION,
                                                                                           DC1_CONTRACT_SHA256)
D2_DECISION_LINE = ('DECIDE-D-2: ACCEPT release=%s dc1_rule=B*A*K*stress<ceiling K=worldgen.FailureRetryBound '
                    'A=path-a-derived-only effect_queue_consumers=excluded max_launches=1 void_if_amp>A*K '
                    'launch_bound=legacy-only;catalog-budget-when-governed' % RELEASE_REVISION)


class PathARefused(ValueError):
    pass


def condition(module_path=MODULE, compiler_path=COMPILER_MODULE):
    """The lift `conditions` entry adopting Path A (lift.draft(..., conditions=[f02_bootstrap.condition(), condition(),
    f02_lane.condition(path='A')]))."""
    return {'path_id': PATH_ID, 'scenario_identity': SCENARIO_IDENTITY, 'contract_sha256': CONTRACT_SHA256,
            'module': base.lift.ref(module_path), 'gate_compiler': base.lift.ref(compiler_path)}


def dc1_condition():
    """The lift `conditions` entry adopting DC-1 v2 (in addition to condition())."""
    return {'compound_id': DC1_ID, 'contract_sha256': DC1_CONTRACT_SHA256}


def _lift_lines(rec):
    dec = (rec.get('decision') or {}).get('path')
    rv = (rec.get('review') or {}).get('path')
    return (common.read_text(dec).splitlines() if dec and os.path.isfile(dec) else []), (
        common.read_text(rv) if rv and os.path.isfile(rv) else '')


def activation(approved_root, module_path=MODULE, compiler_path=COMPILER_MODULE):
    """[] when Path A is adopted and binds; otherwise the exact problems (INERT)."""
    try:
        rec, p = base.adoption(approved_root)
        if p:
            return ['HOLD_IN_FORCE %s: %s' % (base.LIFT_ID, x) for x in p]
        why = ['bootstrap amendment: %s' % x for x in boot.activation(approved_root)]
        conds = [c for c in rec.get('conditions') or [] if isinstance(c, dict) and c.get('path_id') == PATH_ID]
        if len(conds) != 1:
            return why + ['the verified %s lift carries %d %s condition(s); Path A needs exactly one (the operator decision did '
                          'not adopt Path A)' % (base.LIFT_ID, len(conds), PATH_ID)]
        c = conds[0]
        if c.get('contract_sha256') != CONTRACT_SHA256 or c.get('scenario_identity') != SCENARIO_IDENTITY:
            why.append('the lift adopts contract %s %s, the installed contract is %s %s (a contract change needs a new review '
                       'and decision)' % (c.get('scenario_identity'), str(c.get('contract_sha256'))[:12], SCENARIO_IDENTITY,
                                          CONTRACT_SHA256[:12]))
        for key, path in (('module', module_path), ('gate_compiler', compiler_path)):
            ref = c.get(key) or {}
            if not os.path.isfile(path) or common.sha256_file(path) != ref.get('sha256'):
                why.append('the %s %s is not the reviewed bytes %s' % (key, path, str(ref.get('sha256'))[:12]))
        lines, review = _lift_lines(rec)
        for ln in (DECISION_LINE, D1_DECISION_LINE):
            if ln not in lines:
                why.append('the decision file does not contain the exact line %r' % ln)
        if CONTRACT_SHA256 not in review:
            why.append('the review does not name the Path A contract sha256 %s' % CONTRACT_SHA256[:12])
        return why
    except Exception as e:   # noqa: BLE001 - an unverifiable adoption never activates anything
        return ['Path A adoption could not be verified: %s: %s (fail closed)' % (type(e).__name__, e)]


def dc1_activation(approved_root):
    """[] when DC-1 v2 is adopted on top of Path A; otherwise the exact problems (DC-1 v2 stays refused)."""
    why = ['Path A: %s' % x for x in activation(approved_root)]
    if why:
        return why
    try:
        rec, _ = base.adoption(approved_root)
        conds = [c for c in rec.get('conditions') or [] if isinstance(c, dict) and c.get('compound_id') == DC1_ID]
        if len(conds) != 1:
            return ['the verified %s lift carries %d %s condition(s); DC-1 v2 needs exactly one (decision point D-2 not '
                    'adopted)' % (base.LIFT_ID, len(conds), DC1_ID)]
        if conds[0].get('contract_sha256') != DC1_CONTRACT_SHA256:
            why.append('the lift adopts DC-1 contract %s, the installed one is %s' % (str(conds[0].get('contract_sha256'))[:12],
                                                                                    DC1_CONTRACT_SHA256[:12]))
        lines, review = _lift_lines(rec)
        for ln in (DC1_DECISION_LINE, D2_DECISION_LINE):
            if ln not in lines:
                why.append('the decision file does not contain the exact line %r' % ln)
        if DC1_CONTRACT_SHA256 not in review:
            why.append('the review does not name the DC-1 v2 contract sha256 %s' % DC1_CONTRACT_SHA256[:12])
        return why
    except Exception as e:   # noqa: BLE001
        return ['DC-1 v2 adoption could not be verified: %s: %s (fail closed)' % (type(e).__name__, e)]


def release_problem(revision, token='E2'):
    """None when the release with this source revision implements the gate for token (E2 or E4/v11), else RELEASE_NOT_INSTALLED."""
    return fi.release_gate_problem(token, revision)


def compile_gate(screen, out_dir):
    """Write exactly one canonical GATE_FILE (write-once 0444) for this screen; returns {'path', 'sha256', 'gate'}."""
    try:
        doc = ec.pre_injection_gate(screen)
        path = os.path.join(out_dir, GATE_FILE)
        os.makedirs(out_dir, exist_ok=True)
        sha = ec.write_gate(path, doc)
    except ec.ExecutorConfigError as e:
        raise PathARefused('pre-injection gate refused: %s' % e)
    except FileExistsError as e:
        raise PathARefused('pre-injection gate %s already exists (write once): %s' % (GATE_FILE, e))
    return {'path': path, 'sha256': sha, 'gate': doc}


def gate_problems(ref, screen):
    """[] when the staged gate {path, sha256} re-verifies AND is exactly the gate of this screen; else the problems."""
    if not isinstance(ref, dict) or not ref.get('path'):
        return ['the plan stages no sealed %s' % GATE_FILE]
    doc, why = ec.verify_gate_file(ref['path'], ref.get('sha256'))
    if why:
        return why
    try:
        want = ec.pre_injection_gate(screen)
    except ec.ExecutorConfigError as e:
        return ['the lane screen gives no gate: %s' % e]
    if doc != want:
        return ['the sealed gate %s is not the lane\'s current screen %s' % (doc, want)]
    return []


_EXPERIMENT_KEY = re.compile(r'-(%s)-\1-[0-9]+$' % KEY_FAMILY.lower())


def identity_of_experiment_id(experiment_id):
    """SCENARIO_IDENTITY when an experiment id (planner.experiment_id) names a Path A selection, else None."""
    return SCENARIO_IDENTITY if _EXPERIMENT_KEY.search(str(experiment_id or '')) else None


def projection(rps, scenario='E2', retry_bound=0):
    """What the planner projects the executor will run under the gate (compared with the Go handoff report)."""
    return {'scenario_identity': DC1_ID if scenario == 'E4/v11' else SCENARIO_IDENTITY, 'executor_token': scenario,
            'scenario_version': 11 if scenario == 'E4/v11' else 4, 'front_door': {'mechanism': 'steady', 'judged_rps': rps},
            'gate_schema': ec.GATE_SCHEMA, 'retry_bound': retry_bound,
            'timeline_s': {'E2': 960, 'E4/v11': 1080}[scenario], 'cleanup_s': 300}


def main(argv):
    import json
    if argv[:1] == ['rule']:
        print(json.dumps({'contract': CONTRACT, 'contract_sha256': CONTRACT_SHA256, 'decision_line': DECISION_LINE,
                          'd1_decision_line': D1_DECISION_LINE, 'dc1_contract': DC1_CONTRACT,
                          'dc1_contract_sha256': DC1_CONTRACT_SHA256, 'dc1_decision_line': DC1_DECISION_LINE,
                          'd2_decision_line': D2_DECISION_LINE, 'module_sha256': common.sha256_file(MODULE),
                          'gate_compiler_sha256': common.sha256_file(COMPILER_MODULE)}, indent=1, sort_keys=True))
        return 0
    print(__doc__)
    return 2


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
