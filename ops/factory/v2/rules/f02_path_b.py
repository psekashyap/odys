"""F02 Path B: the distinct, versioned F02 diagnostic contract V2-F02:E2v8/v1 on release c4328fd's version-8 E2 path.

STATUS: PROPOSED, INERT. Nothing here is adopted. Package: docs/factory-v2/F02-PATH-B-LIFT-PACKAGE.md; decision background:
docs/factory-v2/F02-OPTIONS-RELEASE-DECISION.md (Path B) and F02-MTA-1-BOOTSTRAP-AMENDMENT-DOSSIER.md section 6.

Why a distinct contract: the release runs F-SERVICE-LATENCY in `arena-gate factory-run` only under sealed
arena.episodeharness.experiment-options.v2 carrying pre_injection_screen (cmd/arena-gate/factoryrun.go:162-164, :342), and any
options file makes the run a version-8 E2 (internal/episodeharness/experiment_v2.go:32, :604) that differs from every other
family's E2 (version 4): the front door is the world's load-profile plan, the onset is >= baseline_s + 60 s, the phase policy is
recorded under arena.phase-policy.v2. Path B accepts that and names it: V2-F02:E2v8/v1, never compared with or pooled into
ordinary E2 evidence (NON_COMPARABLE_WITH).

Activation (activation(); re-checked on EVERY call; any problem means INERT and the F02 hold stands):
  1. the operator's LIFT-F02-MTA-1.json verifies (f02_mta1.adoption, rules/lift.py);
  2. the lift record's `conditions` carry exactly one entry with path_id PATH_ID, equal to condition(): CONTRACT_SHA256, the
     sha256 of THIS module's bytes and the sha256 of the options-compiler module (executor_config.py) bytes;
  3. THE DECISION FIELD: the decision file the lift binds contains DECISION_LINE exactly, on a line of its own:
        ADOPT-F02-PATH: B scenario_identity=V2-F02:E2v8/v1 contract_sha256=<CONTRACT_SHA256>
  4. the review the lift binds names CONTRACT_SHA256.
effective() additionally needs the bootstrap lane (rules/f02_bootstrap.py) to give a screen (OPEN: A 6.43; CLOSED: derived A):
the screen A is never set here.

What it does when effective: compile_options() writes ONE canonical experiment-options.v2 file through executor_config
(f02_v8_options: the executor_config validators and its encoder; no second encoder), with the CONTRACT timing, the default phase
values under arena.phase-policy.v2 and the bootstrap lane's pre_injection_screen. Missing baseline telemetry is refused by the
release screen (episodeharness.screen, ErrScreenRefused, no injection); nothing here supplies a default for any screen field.
"""
import hashlib
import json
import os
import re
import struct
import sys

if __package__ in (None, ''):   # run as a script: python3 -I -B ops/factory/v2/rules/f02_path_b.py rule
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
    import v2.rules  # noqa: F401
    __package__ = 'v2.rules'

from .. import common, executor_config as ec
from . import f02_bootstrap as boot, f02_mta1 as base

PATH_ID = 'F02-PATH-B-E2V8-1'
SCENARIO_IDENTITY = 'V2-F02:E2v8/v1'
NON_COMPARABLE_WITH = ('E2',)
KEY_FAMILY = 'F02V8'          # planner candidate keys f02v8.N -> experiment ids odys-factory-<uid8>-f02v8-f02v8-<n>
RELEASE_REVISION = 'c4328fd56fb87f304e30cab39689504cfb269969'
OPTIONS_FILE = 'experiment-options.json'
V8_FRONT_DOOR_CEILING_RPS = 3.0   # episodeharness IndependentCompoundIngressCeilingRPS, refused above (experiment_v2.go:645)
ONSET_DOMAIN = 'arena.episodeharness.onset.v1'   # onset.go onsetDomain

TIMING = {'observation_window_s': 720, 'baseline_s': 120, 'onset_s': 180, 'onset_jitter_s': 120, 'ttl_s': 240,
          'recovery_observation_s': 60, 'recovery_grace_s': 180}

CONTRACT = {
    'path_id': PATH_ID, 'version': 1, 'scenario_identity': SCENARIO_IDENTITY, 'non_comparable_with': list(NON_COMPARABLE_WITH),
    'family': base.FAMILY, 'actuator': base.ACTUATOR, 'gate_scenario': 'E2', 'params': {'latency_ms': 100},
    'release': {'revision': RELEASE_REVISION, 'route': 'arena-gate factory-run E2 F-SERVICE-LATENCY under sealed '
                'arena.episodeharness.experiment-options.v2 (ARENA_V2_EXPERIMENT_OPTIONS + _SHA256)', 'scenario_version': 8},
    'options': {'schema': ec.OPTIONS_V2, 'compiler': 'executor_config.f02_v8_options (executor_config validators + encode)',
                'timing': dict(TIMING), 'phase_policy': dict(ec.DEFAULT_PHASE_POLICY, version=ec.PHASE_POLICY_VERSION),
                'discovery_lag': 'not declared: the release default RecoveryDiscoveryLag 2 s (experiment_v2.go:471), the lag the '
                                 'ordinary E2 runs under; no measured Gate-A harness latency is claimed',
                'targeted_load': [], 'world_overrides': None,
                'pre_injection_screen': 'from f02_bootstrap.screen (lane OPEN: A 6.43 V1_REFERENCE floor, stress 1.25, ceiling '
                                        '300 rps, metric internal_http_rps; lane CLOSED: f02_mta1.derive over the 5 MEASURED '
                                        'observations); never defaulted here'},
    'front_door': {'mechanism': 'v2FrontDoor -> WithFactoryLoadTraffic: the episode world HEALTHY_LOW load-profile plan, steady at '
                                'exactly target_milli_rps (worldgen load_profile.go:254, :574-582; arena-gate run.go:333, :457 '
                                'LoadProfileSpec)',
                   'planner_rate': 'max(v8 load-profile rate, the current executed-rate projection), refused when unknown or '
                                   'above %.1f rps' % V8_FRONT_DOOR_CEILING_RPS},
    'onset': {'rule': 'onset = onset_s + draw, draw = BE64(sha256(onset.v1 \\0 episode_id \\0 seed)[:8]) mod (jitter + 1) '
                      '(onset.go:55-63, :75-78, :126-135)', 'range_s': [TIMING['onset_s'], TIMING['onset_s'] + TIMING['onset_jitter_s']]},
    'differences_from_ordinary_E2': [
        'front door: the world load-profile plan, not the 10 rps steady plan clamped by capacity (scenario.go:86)',
        'onset: [180 s, 300 s] in 121 steps, not [120 s, 300 s] in 181 steps; the same episode id and seed get a different onset',
        'phase policy: the default values recorded under arena.phase-policy.v2 (another digest), not arena.phase-policy.v1',
        'scenario version 8, not 4; a pre-injection screen runs between the baseline and the injection'],
    'evidence': 'every record (selection, spec, inputs, scorecard, family status) carries scenario_identity and non_comparable_with; '
                'factory_cli.family_status never credits it as ordinary F02 E2',
    'activation': 'LIFT-F02-MTA-1 verifies; its conditions carry condition() (path id, this contract sha256, this module and the '
                  'options-compiler module sha256); its decision file contains DECISION_LINE exactly; its review names this '
                  'contract sha256; and the bootstrap lane gives the screen',
}
CONTRACT_SHA256 = common.sha256_obj(CONTRACT)
DECISION_LINE = 'ADOPT-F02-PATH: B scenario_identity=%s contract_sha256=%s' % (SCENARIO_IDENTITY, CONTRACT_SHA256)
MODULE = os.path.abspath(__file__)
COMPILER_MODULE = os.path.abspath(ec.__file__)


class PathBRefused(ValueError):
    pass


def condition(module_path=MODULE, compiler_path=COMPILER_MODULE):
    """The lift `conditions` entry that adopts Path B (lift.draft(..., conditions=[f02_bootstrap.condition(), condition()]))."""
    return {'path_id': PATH_ID, 'scenario_identity': SCENARIO_IDENTITY, 'contract_sha256': CONTRACT_SHA256,
            'module': base.lift.ref(module_path), 'options_compiler': base.lift.ref(compiler_path)}


def activation(approved_root, module_path=MODULE, compiler_path=COMPILER_MODULE):
    """[] when Path B is adopted and binds; otherwise the exact problems (INERT: the F02 hold and F02_E2_PARITY stand)."""
    rec, p = base.adoption(approved_root)
    if p:
        return ['HOLD_IN_FORCE %s: %s' % (base.LIFT_ID, x) for x in p]
    conds = [c for c in rec.get('conditions') or [] if isinstance(c, dict) and c.get('path_id') == PATH_ID]
    if len(conds) != 1:
        return ['the verified %s lift carries %d %s condition(s); Path B needs exactly one (the operator decision did not adopt '
                'Path B)' % (base.LIFT_ID, len(conds), PATH_ID)]
    c, why = conds[0], []
    if c.get('contract_sha256') != CONTRACT_SHA256 or c.get('scenario_identity') != SCENARIO_IDENTITY:
        why.append('the lift adopts contract %s %s, the installed contract is %s %s (a contract change needs a new review and '
                   'decision)' % (c.get('scenario_identity'), str(c.get('contract_sha256'))[:12], SCENARIO_IDENTITY, CONTRACT_SHA256[:12]))
    for key, path in (('module', module_path), ('options_compiler', compiler_path)):
        ref = c.get(key) or {}
        if not os.path.isfile(path) or common.sha256_file(path) != ref.get('sha256'):
            why.append('the %s %s is not the reviewed bytes %s' % (key, path, str(ref.get('sha256'))[:12]))
    dec = (rec.get('decision') or {}).get('path')
    if not dec or DECISION_LINE not in common.read_text(dec).splitlines():
        why.append('the decision file does not contain the exact line %r' % DECISION_LINE)
    rv = (rec.get('review') or {}).get('path')
    if not rv or CONTRACT_SHA256 not in common.read_text(rv):
        why.append('the review does not name the Path B contract sha256 %s' % CONTRACT_SHA256[:12])
    return why


def effective(store, approved_root):
    """(pre_injection_screen, basis, problems). problems == [] only when Path B binds AND the bootstrap lane gives a screen."""
    why = activation(approved_root)
    if why:
        return None, None, why
    try:
        s, basis = boot.screen(store, approved_root)
    except boot.LaneRefused as e:
        return None, None, ['Path B is adopted, but the F02 screen is unavailable: %s' % e]
    return s, basis, []


def v8_front_door_rps(rec):
    """(rps, why): the rate the release's v8 front door drives for this planner record: the world's HEALTHY_LOW load-profile
    plan, steady at exactly target_milli_rps (no capacity clamp; the deploy refuses an inadmissible profile). None when the
    planner record carries no eligible steady profile, or the plan would exceed the release's 3.0 rps v8 front-door bound."""
    lp = rec.get('load_profile') or {}
    if lp.get('eligibility') != 'ELIGIBLE' or not isinstance(lp.get('target_milli_rps'), int) or lp['target_milli_rps'] < 1:
        return None, 'no eligible HEALTHY_LOW load profile (the v8 front door has no plan)'
    if lp.get('profile') not in (None, 'HEALTHY_LOW'):
        return None, 'load profile %r is not HEALTHY_LOW (only its steady plan is projected)' % lp.get('profile')
    rps = lp['target_milli_rps'] / 1000.0
    if rps > V8_FRONT_DOOR_CEILING_RPS:
        return None, 'the v8 front-door plan %.3f rps exceeds the release bound %.1f rps (checkExperiment)' % (rps, V8_FRONT_DOOR_CEILING_RPS)
    return rps, 'v8 front door: load-profile HEALTHY_LOW steady %.3f rps' % rps


def onset_s(episode_id, episode_seed):
    """The release's onset for this run under the contract (onset.go onsetShift/onsetDraw for a version-8 scenario)."""
    steps = TIMING['onset_jitter_s'] + 1
    h = hashlib.sha256(('%s\x00%s\x00%d' % (ONSET_DOMAIN, episode_id, episode_seed)).encode()).digest()
    return TIMING['onset_s'] + struct.unpack('>Q', h[:8])[0] % steps


def projection(v8_rps, judged_rps):
    """What the planner projects the executor will run (compared with the Go handoff report)."""
    t = TIMING
    pp = dict(ec.DEFAULT_PHASE_POLICY, version=ec.PHASE_POLICY_VERSION)
    b = ec.budget({'observation_window_s': t['observation_window_s'], 'onset_jitter_s': t['onset_jitter_s'],
                   'recovery_grace_s': t['recovery_grace_s'], 'recovery_observation_s': t['recovery_observation_s'],
                   'faults': [{'onset_s': t['onset_s'], 'ttl_s': t['ttl_s']}]}, pp)
    return {'scenario_identity': SCENARIO_IDENTITY, 'non_comparable_with': list(NON_COMPARABLE_WITH), 'contract_sha256': CONTRACT_SHA256,
            'scenario_version': 8, 'front_door': {'mechanism': 'load_profile', 'kind': 'LOW', 'v8_rps': v8_rps, 'judged_rps': judged_rps},
            'onset_range_s': list(CONTRACT['onset']['range_s']), 'ttl_s': t['ttl_s'], 'observation_window_s': t['observation_window_s'],
            'recovery_observation_s': t['recovery_observation_s'], 'recovery_grace_s': t['recovery_grace_s'],
            'phase_policy': pp, 'wall_clock_s': b['total_s'], 'in_run_context_s': b['in_run_context_s']}


def options_for(screen):
    """The canonical options document for a screen (executor_config.f02_v8_options); refused on any bound."""
    t = TIMING
    try:
        return ec.f02_v8_options(
            {'observation_window_s': t['observation_window_s'], 'baseline_s': t['baseline_s'], 'onset_jitter_s': t['onset_jitter_s'],
             'recovery_observation_s': t['recovery_observation_s'], 'recovery_grace_s': t['recovery_grace_s'],
             'faults': [{'onset_s': t['onset_s'], 'ttl_s': t['ttl_s']}]},
            dict(ec.DEFAULT_PHASE_POLICY), {k: (screen or {}).get(k) for k in ('amplification', 'stress', 'ceiling_rps')}
            if screen is not None else None)
    except ec.ExecutorConfigError as e:
        raise PathBRefused('options refused: %s' % e)


def options_problems(doc):
    """[] when doc is exactly this contract's options (any screen that passes the bootstrap floors), else the problems."""
    if not isinstance(doc, dict):
        return ['the options are not an object']
    try:
        s = boot.check_screen({k: (doc.get('pre_injection_screen') or {}).get(k) for k in ('amplification', 'stress', 'ceiling_rps')},
                              boot.RULE['screen']['amplification'])
    except boot.LaneRefused as e:
        return ['pre_injection_screen refused: %s' % e]
    want = options_for(s)
    if common.canonical(doc) != common.canonical(want):
        return ['the options are not the %s contract options (differing keys %s)' % (
            SCENARIO_IDENTITY, sorted(k for k in set(doc) | set(want) if doc.get(k) != want.get(k)))]
    return []


def compile_options(store, approved_root, out_dir):
    """Write exactly one canonical OPTIONS_FILE (write-once 0444) under out_dir; returns {'path', 'sha256', 'screen_basis',
    'options'}. Refused (PathBRefused) unless effective()."""
    s, basis, why = effective(store, approved_root)
    if why:
        raise PathBRefused('F02 Path B is not in force: %s' % '; '.join(why))
    doc = options_for(s)
    path = os.path.join(out_dir, OPTIONS_FILE)
    os.makedirs(out_dir, exist_ok=True)
    sha = ec.write_options(path, doc)
    return {'path': path, 'sha256': sha, 'screen_basis': basis, 'options': doc}


def verify_options_file(path, sha256=None):
    """[] when the file is canonical, re-hashes to sha256 (when given) and is this contract's options."""
    try:
        with open(path, 'rb') as f:
            raw = f.read()
    except OSError as e:
        return ['options file unreadable: %s' % e]
    got = hashlib.sha256(raw).hexdigest()
    if sha256 is not None and got != sha256:
        return ['options file %s re-hashes to %s, pinned %s' % (path, got[:12], str(sha256)[:12])]
    try:
        doc = json.loads(raw)
    except ValueError as e:
        return ['options file is not JSON: %s' % e]
    if ec.encode(doc) != raw:
        return ['options file is not canonical bytes']
    return options_problems(doc)


_EXPERIMENT_KEY = re.compile(r'-(%s)-\1-[0-9]+$' % KEY_FAMILY.lower())


def identity_of_experiment_id(experiment_id):
    """SCENARIO_IDENTITY when an experiment id (planner.experiment_id) names a Path B selection, else None."""
    return SCENARIO_IDENTITY if _EXPERIMENT_KEY.search(str(experiment_id or '')) else None


def main(argv):
    import json
    if argv[:1] == ['rule']:
        print(json.dumps({'contract': CONTRACT, 'contract_sha256': CONTRACT_SHA256, 'decision_line': DECISION_LINE,
                          'module_sha256': common.sha256_file(MODULE), 'options_compiler_sha256': common.sha256_file(COMPILER_MODULE),
                          'options_at_bootstrap_floor': options_for(boot.check_screen(
                              {k: boot.RULE['screen'][k] for k in ('amplification', 'stress', 'ceiling_rps')},
                              boot.RULE['screen']['amplification']))}, indent=1, sort_keys=True))
        return 0
    print(__doc__)
    return 2


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
