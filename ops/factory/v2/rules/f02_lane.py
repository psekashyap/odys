"""F02-BOOTSTRAP-LANE-RUN-1: what is left of the F02 evidence-bootstrap lane (Path B V2-F02:E2v8/v1, Path A V2-F02:E2/v1).

The lane's run control (its operator bootstrap-campaign authorization file, launch ledger, begin / close, its own admission
route and its bounded 5 + 1 launch budget) is removed: nothing in the Factory launched through it once the approved-campaign
runner was removed, and F02 now runs as the ordinary E2 behind the run-level traffic screen of rules/f02_screen.py (no record,
no approval). What stays reads sealed evidence and identities that factory_cli status, family_inputs, executor_config and the
DC-1 v2 evaluator (evaluator/compound_recovery_dc1.py) still use:
  - CONTROL / CONTROL_A and their sha256 / decision lines (the historical identity of the lane, bound by sealed records);
  - observations / lane_status / screen / effective / dc1_effective: the lane state an adopted lift would give (read-only);
  - _gate_hook_problems / dc1_presign: the evaluator's cross-check of a staged gate and the D-2 pre-sign;
  - gate_evidence(run_dir, episode_id): whether a sealed F02 / DC-1 v2 run carried a verified run-level gate (family_status).
`python3 -m v2.rules.f02_lane rule` prints the control and its sha256.
"""
import json
import os
import sys

if __package__ in (None, ''):   # run as a script: python3 -I -B ops/factory/v2/rules/f02_lane.py rule
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
    import v2.rules  # noqa: F401
    __package__ = 'v2.rules'

from .. import common, executor_config as ec
from . import f02_bootstrap as boot, f02_mta1 as base, f02_path_a as patha, f02_path_b as pathb

LANE_ID = 'F02-BOOTSTRAP-LANE-RUN-1'
MAX_LANE_EPISODES = boot.RULE['lane']['max_episodes']
MAX_ORDINARY_RUNS = 1
REGIME = boot.RULE['lane']['regime']
PARAMS = dict(boot.RULE['lane']['params'])
AUTH_FILE = 'F02-BOOTSTRAP-CAMPAIGN-AUTH.txt'
AUTH_PREFIX = 'AUTHORIZE-F02-BOOTSTRAP-CAMPAIGN:'
LAUNCH_SCHEMA = common.schema('f02-lane-launch')
CLOSE_SCHEMA = common.schema('f02-lane-close')
LANE, ORDINARY = 'LANE', 'ORDINARY'
RECORDED, VOID, NO_INJECTION, EVIDENCE_INCOMPLETE, GUARD_BREACH = (
    'RECORDED', 'VOID', 'NO_INJECTION', 'EVIDENCE_INCOMPLETE', 'GUARD_BREACH_WITHOUT_OBSERVATION')
HALTING = (VOID, EVIDENCE_INCOMPLETE, GUARD_BREACH)
_EVIDENCE_COUNT = 'amplification evidence on regime %r: n = '

CONTROL = {
    'lane_id': LANE_ID, 'version': 1,
    'binds': {'amendment': {'id': boot.AMENDMENT_ID, 'rule_sha256': boot.RULE_SHA256},
              'path_b': {'id': pathb.PATH_ID, 'contract_sha256': pathb.CONTRACT_SHA256},
              'rule': {'id': base.RULE_ID, 'rule_sha256': base.RULE_SHA256}},
    'scope': {'spec': 'one step, family F02, scenario_identity %s' % pathb.SCENARIO_IDENTITY, 'params': dict(PARAMS),
              'regime': REGIME, 'actuator': base.ACTUATOR},
    'bound': {'lane_launches_max': MAX_LANE_EPISODES, 'ordinary_launches_max': MAX_ORDINARY_RUNS,
              'ordinary_only_when': 'the lane is CLOSED (f02_bootstrap.status)', 'order': 'sequential: no launch while one is open',
              'counts': 'launches (LAUNCH records), not recordings; an episode that injected nothing still uses one'},
    'admission': {'unchanged': 'every F02-MTA-1 refusal (void, derive, L1, L2 hook)',
                  'waived_while_open': 'only the derive() refusal ' + _EVIDENCE_COUNT % REGIME + '<n> < min_evidence_n',
                  'l2_hook': 'the release pre-injection screen carried by the sealed Path B options (verified)',
                  'prediction': 'the planner traffic projection in the spec step target.traffic_prediction'},
    'evidence': {'source': '<run_dir>/state: SHA256SUMS re-verified; GUARD-LEDGER.jsonl and run/journal/<episode>/%s.json '
                           'listed in it' % base.ACTUATOR,
                 'B': 'median RUNNING internal_http_rps over [applied - 120 s, applied - 15 s] (f02_mta1 L2 window), >= %d ticks'
                      % base.RULE['l2']['min_ticks'],
                 'amp': 'max RUNNING internal_http_rps over [applied, removed + %d guard intervals] / B'
                        % base.RULE['amplification']['removal_tail_ticks'],
                 'missing': 'EVIDENCE_INCOMPLETE halts the lane; never upgraded'},
    'authorization': 'a separate operator file %s in the approved root (0444) with the exact auth_line()' % AUTH_FILE,
}
CONTROL_SHA256 = common.sha256_obj(CONTROL)
DECISION_LINE = 'ADOPT-F02-LANE-RUN: %s control_sha256=%s' % (LANE_ID, CONTROL_SHA256)
MODULE = os.path.abspath(__file__)


PATH_B, PATH_A, PATH_DC1 = 'B', 'A', 'DC1'
LANE_ID_A = 'F02-BOOTSTRAP-LANE-RUN-A-1'
AUTH_FILE_A = 'F02-PATHA-BOOTSTRAP-CAMPAIGN-AUTH.txt'
AUTH_PREFIX_A = 'AUTHORIZE-F02-PATHA-BOOTSTRAP-CAMPAIGN:'
CONTROL_A = {
    'lane_id': LANE_ID_A, 'version': 1,
    'binds': {'amendment': {'id': boot.AMENDMENT_ID, 'rule_sha256': boot.RULE_SHA256},
              'path_a': {'id': patha.PATH_ID, 'contract_sha256': patha.CONTRACT_SHA256, 'release': patha.RELEASE_REVISION},
              'rule': {'id': base.RULE_ID, 'rule_sha256': base.RULE_SHA256}},
    'scope': {'spec': 'one step, family F02, scenario_identity %s' % patha.SCENARIO_IDENTITY, 'params': dict(PARAMS),
              'regime': REGIME, 'actuator': base.ACTUATOR, 'executor': 'factory-run E2 F-SERVICE-LATENCY behind the gate'},
    'bound': dict(CONTROL['bound'], ordinary_only_when='the Path A lane is CLOSED (its own observations)',
                  catalog='ordinary_launches_max and the bootstrap campaign authorization file bind the LEGACY route only: while '
                          'an in-force catalog authorization lists F02 (catalog.route GOVERNED) the ORDINARY phase budget is the '
                          'catalog launch budget; the LANE phase, its observations and every refusal are unchanged'),
    'admission': {'unchanged': 'every F02-MTA-1 refusal (void, derive, L1, L2 hook)',
                  'waived_while_open': 'only the derive() refusal ' + _EVIDENCE_COUNT % REGIME + '<n> < min_evidence_n',
                  'l2_hook': 'the release run-level pre-injection gate: the installed release implements it and the staged '
                             'sealed gate file re-verifies against the lane screen',
                  'prediction': 'the planner traffic projection in the spec step target.traffic_prediction',
                  'mode': 'FACTORY only'},
    'observations': {'dir': '<store>/registry/f02-mta1/path-a/bootstrap', 'transfer_from_path_b': False,
                     'void': 'global: f02_mta1.record_void on the store (re-imposes the hold for both paths)'},
    'evidence': dict(CONTROL['evidence'], gate='the sealed manifest pre_injection_gate record: schema, the staged gate pin, '
                                               'SCREEN_ADMITTED, K = 0', chain='GUARD-LEDGER.jsonl hash chain verified',
                     binding='run_dir, PLAN.json sha256 and expected episode equal the LAUNCH record; STAGE-SUMMARY.json '
                             'plan_sha256 sealed'),
    'authorization': 'a separate operator file %s in the approved root (0444) with the exact auth_line(path=A)' % AUTH_FILE_A,
}
CONTROL_A_SHA256 = common.sha256_obj(CONTROL_A)
DECISION_LINE_A = 'ADOPT-F02-LANE-RUN: %s control_sha256=%s' % (LANE_ID_A, CONTROL_A_SHA256)
LANES = {
    PATH_B: {'lane_id': LANE_ID, 'control_sha256': CONTROL_SHA256, 'decision_line': DECISION_LINE, 'auth_file': AUTH_FILE,
             'auth_prefix': AUTH_PREFIX, 'identity': pathb.SCENARIO_IDENTITY, 'ledger': ('bootstrap', 'lane'),
             'observations': ('bootstrap',)},
    PATH_A: {'lane_id': LANE_ID_A, 'control_sha256': CONTROL_A_SHA256, 'decision_line': DECISION_LINE_A, 'auth_file': AUTH_FILE_A,
             'auth_prefix': AUTH_PREFIX_A, 'identity': patha.SCENARIO_IDENTITY, 'ledger': ('path-a', 'lane'),
             'observations': ('path-a', 'bootstrap')},
}


class LaneRunRefused(ValueError):
    pass


def _lane(path):
    if path not in LANES:
        raise LaneRunRefused('unknown F02 lane path %r (A or B)' % (path,))
    return LANES[path]


def activation(approved_root, module_path=MODULE, path=PATH_B):
    """[] when the path's contract, the bootstrap amendment and this run control are all adopted and bind; otherwise the
    problems. Never raises (an unverifiable adoption is a problem)."""
    try:
        ln = _lane(path)
        if path == PATH_A:
            why = ['Path A: %s' % x for x in patha.activation(approved_root)]
        else:
            why = ['Path B: %s' % x for x in pathb.activation(approved_root)] + [
                'bootstrap amendment: %s' % x for x in boot.activation(approved_root)]
        if why:
            return why
        rec, _ = base.adoption(approved_root)
        ids = {c.get('lane_id') for c in rec.get('conditions') or [] if isinstance(c, dict) and c.get('lane_id')}
        paths = {c.get('path_id') for c in rec.get('conditions') or [] if isinstance(c, dict) and c.get('path_id')}
        if len(ids & {LANE_ID, LANE_ID_A}) > 1 or {pathb.PATH_ID, patha.PATH_ID} <= paths:
            # review r1 NIT-2: one F02 lane path per lift (never two independent 5 + 1 budgets)
            return ['the verified %s lift adopts both F02 paths (A and B) or both lane controls; only one lane path may be active '
                    '(a new decision adopting exactly one is required)' % base.LIFT_ID]
        conds = [c for c in rec.get('conditions') or [] if isinstance(c, dict) and c.get('lane_id') == ln['lane_id']]
        if len(conds) != 1:
            return ['the verified %s lift carries %d %s condition(s); the lane run control needs exactly one (the operator '
                    'decision did not adopt it)' % (base.LIFT_ID, len(conds), ln['lane_id'])]
        c = conds[0]
        if c.get('control_sha256') != ln['control_sha256']:
            why.append('the lift adopts lane control %s, the installed control is %s (a change needs a new review and decision)' % (
                str(c.get('control_sha256'))[:12], ln['control_sha256'][:12]))
        ref = c.get('module') or {}
        if not os.path.isfile(module_path) or common.sha256_file(module_path) != ref.get('sha256'):
            why.append('the lane control module %s is not the reviewed bytes %s' % (module_path, str(ref.get('sha256'))[:12]))
        dec = (rec.get('decision') or {}).get('path')
        if not dec or ln['decision_line'] not in common.read_text(dec).splitlines():
            why.append('the decision file does not contain the exact line %r' % ln['decision_line'])
        rv = (rec.get('review') or {}).get('path')
        if not rv or ln['control_sha256'] not in common.read_text(rv):
            why.append('the review does not name the lane control sha256 %s' % ln['control_sha256'][:12])
        return why
    except LaneRunRefused as e:
        return [str(e)]
    except Exception as e:   # noqa: BLE001 - fail closed
        return ['the F02 lane adoption could not be verified: %s: %s (fail closed)' % (type(e).__name__, e)]


DC1_LEDGER = ('dc1v2', 'ledger')
DC1_MAX_LAUNCHES = 1   # review r1 MINOR-2: ONE DC-1 v2 episode per D-2 adoption (per LIFT-F02-MTA-1 record bytes)
LAUNCHED_PATHS = (PATH_B, PATH_A, PATH_DC1)


# Rebind 72427b7 -> f38adc38 (rules/f02_path_a.py): the lane control and the DC-1 v2 contract sha256s change with the release
# binding. The records written under the 72427b7 controls (sealed in <store>/registry/f02-mta1: Path A lane LAUNCH/CLOSE 01-06,
# DC-1 v2 LAUNCH/CLOSE 01-03) stay intact records of THIS lane and keep counting: ORDINARY 1 of 1 and every D-2 use stay used.
HISTORICAL_CONTROLS = {
    PATH_A: ('b2ff03ac9d007b9099a4e3179f24112c20c566adceb047707a99a2e7e720d751',),     # Path A lane control on 72427b7
    PATH_DC1: ('77a8511982b72a49bf9dab11cc8667f4c416dba57afcf371a9ce149018d91558',),   # DC-1 v2 contract on 72427b7
}
CATALOG_KEYS = {PATH_A: 'F02', PATH_DC1: 'DC-1v2'}


def _obs_dir(store, path):
    if not store:
        raise LaneRunRefused('a lab store is required')
    return os.path.join(store, 'registry', 'f02-mta1', *_lane(path)['observations'])


def _is_int(v):
    return isinstance(v, int) and not isinstance(v, bool)


# ---------------------------------------------------------------- the lane's observation ledger
def observations(store, path=PATH_B):
    """(observation records in seq order, problems). Path B: f02_bootstrap.observations (unchanged). Path A: its own directory
    (Path A re-bootstraps; Path B observations never count for it). Never raises."""
    if path == PATH_B:
        try:
            return boot.observations(store)
        except Exception as e:   # noqa: BLE001 - a malformed record is a problem, never an exception
            return [], ['the bootstrap observation ledger is malformed: %s: %s' % (type(e).__name__, e)]
    out, why = [], []
    try:
        d = _obs_dir(store, path)
        names = sorted(os.listdir(d)) if os.path.isdir(d) else []
    except (OSError, LaneRunRefused) as e:
        return [], ['the Path A observation ledger is unreadable: %s' % e]
    for n in names:
        if not (n.startswith('OBS-') and n.endswith('.json')):
            continue
        try:
            r = common.read_json(os.path.join(d, n))
            ok = (isinstance(r, dict) and r.get('schema') == boot.OBS_SCHEMA and common.verify_stamp(r)
                  and r.get('rule_sha256') == boot.RULE_SHA256 and r.get('path_id') == patha.PATH_ID and _is_int(r.get('seq'))
                  and isinstance(r.get('observation'), dict) and isinstance(r.get('void'), bool))
        except (OSError, ValueError, TypeError, AttributeError) as e:
            why.append('%s is unreadable: %s' % (n, e))
            continue
        if not ok:
            why.append('%s is not an intact Path A %s record of rule %s' % (n, boot.OBS_SCHEMA, boot.RULE_SHA256[:12]))
            continue
        out.append(r)
    out.sort(key=lambda r: r['seq'])
    if [r['seq'] for r in out] != list(range(1, len(out) + 1)):
        why.append('Path A observations are not the sequence 1..%d: %s' % (len(out), [r.get('seq') for r in out]))
    return out, why


def lane_status(store, approved_root, path=PATH_B):
    """{'state': INERT | OPEN | CLOSED | VOID, 'used', 'remaining', 'problems'} of the path's bootstrap. Never raises."""
    if path == PATH_B:
        try:
            return boot.status(store, approved_root)
        except Exception as e:   # noqa: BLE001
            return {'state': boot.VOID, 'used': 0, 'remaining': 0, 'problems': ['bootstrap status unreadable: %s' % e]}
    act = activation(approved_root, path=PATH_A)   # review r1 MINOR-4: Path A contract + amendment + lane control
    if act:
        return {'state': boot.INERT, 'used': 0, 'remaining': 0, 'problems': act}
    obs, why = observations(store, path)
    n, cap = len(obs), boot.RULE['lane']['max_episodes']
    if why:
        return {'state': boot.VOID, 'used': n, 'remaining': 0, 'problems': why}
    vs = base.voids(store)
    if vs or any(r['void'] for r in obs):
        return {'state': boot.VOID, 'used': n, 'remaining': 0,
                'problems': ['the F02 hold is re-imposed by %d void record(s) %s' % (len(vs), [os.path.basename(v) for v in vs])]}
    if n >= cap:
        return {'state': boot.CLOSED, 'used': n, 'remaining': 0, 'problems': []}
    return {'state': boot.OPEN, 'used': n, 'remaining': cap - n, 'problems': []}


def screen(store, approved_root, path=PATH_B):
    """(pre_injection_screen, basis) for the next lane episode of the path, or LaneRefused with the exact reason.
    Path B: f02_bootstrap.screen (unchanged). Path A: OPEN -> the bootstrap floor; CLOSED -> f02_mta1.derive over the Path A
    observations (the ordinary rule)."""
    if path == PATH_B:
        return boot.screen(store, approved_root)
    st = lane_status(store, approved_root, path)
    if st['state'] == boot.OPEN:
        x = {k: boot.RULE['screen'][k] for k in ('amplification', 'stress', 'ceiling_rps')}
        return boot.check_screen(x, boot.RULE['screen']['amplification']), 'BOOTSTRAP %d/%d (%s, %s)' % (
            st['used'] + 1, boot.RULE['lane']['max_episodes'], boot.AMENDMENT_ID, patha.PATH_ID)
    if st['state'] == boot.CLOSED:
        obs, _ = observations(store, path)
        k, p = base.derive({'regime': REGIME, 'evidence': [r['observation'] for r in obs]})
        if p:
            raise boot.LaneRefused('the ordinary F02-MTA-1 rule refuses after the Path A lane: %s' % '; '.join(p))
        x = {'amplification': k['A']['value'], 'stress': k['stress']['value'], 'ceiling_rps': k['ceilings']['internal']['value']}
        return boot.check_screen(x, boot.RULE['screen']['amplification']), 'DERIVED n=%d (%s, %s, %s)' % (
            k['evidence_n'], base.RULE_ID, k['A']['provenance'], patha.PATH_ID)
    raise boot.LaneRefused('F02 Path A lane %s: %s' % (st['state'], '; '.join(st['problems'])))


def effective(store, approved_root, path=PATH_B):
    """(screen, basis, problems): problems == [] only when the path's contract binds AND its lane gives a screen."""
    if path == PATH_B:
        return pathb.effective(store, approved_root)
    why = activation(approved_root, path=PATH_A)   # review r1 MINOR-4: never plannable without the lane control
    if why:
        return None, None, why
    try:
        s, basis = screen(store, approved_root, path)
    except boot.LaneRefused as e:
        return None, None, ['Path A is adopted, but the F02 screen is unavailable: %s' % e]
    return s, basis, []


def dc1_effective(store, approved_root):
    """(screen, basis, problems) for DC-1 v2: dc1_activation, and the Path A lane CLOSED (the derived A; never the floor)."""
    why = patha.dc1_activation(approved_root)
    if why:
        return None, None, why
    st = lane_status(store, approved_root, PATH_A)
    if st['state'] != boot.CLOSED:
        return None, None, ['DC-1 v2 uses the Path A F02 screen only once the Path A lane is CLOSED (A derived from %d MEASURED '
                            'single-F02 observations); it is %s (%d used)%s' % (
                                boot.RULE['lane']['max_episodes'], st['state'], st['used'],
                                (': ' + '; '.join(st['problems'])) if st['problems'] else '')]
    try:
        s, basis = screen(store, approved_root, PATH_A)
    except boot.LaneRefused as e:
        return None, None, [str(e)]
    return s, basis + ' for %s' % patha.DC1_ID, []


_PROJECTION_KEYS = (('internal', 'internal_peak_rps'), ('cumulative', 'cumulative_http'), ('trace', 'trace_spans'))


def _gate_hook_problems(store, approved_root, ref, revision, token, dc1=False):
    """The Path A L2 hook: the installed (plan) release implements the gate for the token, and the staged gate re-verifies
    against the current screen. [] = the release gate is the available L2 pre-injection hook."""
    rp = patha.release_problem(revision, token)
    if rp:
        return [rp]
    if revision != patha.RELEASE_REVISION:
        # review delta r1 item 1: a NEW Path A / DC-1 v2 launch runs only on the bound release; RELEASE_GATE_TOKENS keeps
        # 72427b7 only so that its sealed evidence still verifies (gate_evidence)
        return ['a new %s launch needs the bound release %s (rules/f02_path_a.RELEASE_REVISION); the plan release %s implements '
                'the gate but is kept only for verifying its sealed evidence' % (
                    'DC-1 v2' if dc1 else 'Path A', patha.RELEASE_REVISION[:12], str(revision)[:12])]
    s, _, p = dc1_effective(store, approved_root) if dc1 else effective(store, approved_root, PATH_A)
    if p:
        return p
    return patha.gate_problems(ref, s)


# ---------------------------------------------------------------- DC-1 v2 (never a lane episode)
DC1_ACTUATORS = (base.ACTUATOR, 'F-POD-CRASH')


def dc1_presign(baseline_rps, retry_bound, screen_):
    """The D-2 pre-sign the planner binds into the DC-1 v2 spec (target.dc1_presign): B_pred x A x K x stress < ceiling with the
    gate's own A / stress / ceiling. (record, problems)."""
    why = []
    if not isinstance(baseline_rps, (int, float)) or isinstance(baseline_rps, bool) or not baseline_rps >= 0:
        why.append('no predicted baseline internal rate')
    if not _is_int(retry_bound) or retry_bound < 1:
        why.append('the failure-retry bound K %r is not an integer >= 1' % (retry_bound,))
    if not isinstance(screen_, dict):
        why.append('no screen')
    if why:
        return None, why
    proj = float(baseline_rps) * screen_['amplification'] * retry_bound * screen_['stress']
    rec = {'baseline_internal_rps': float(baseline_rps), 'retry_bound': retry_bound, 'amplification': screen_['amplification'],
           'stress': screen_['stress'], 'ceiling_rps': screen_['ceiling_rps'], 'projected_rps': round(proj, 6),
           'rule': 'B_pred x A x K x stress < ceiling (D-2; the release gate re-checks on the measured B)'}
    if not proj < screen_['ceiling_rps']:
        why.append('D-2: B_pred %.3f x A %.3f x K %d x stress %.3f = %.3f >= ceiling %.1f rps' % (
            baseline_rps, screen_['amplification'], retry_bound, screen_['stress'], proj, screen_['ceiling_rps']))
    return rec, why


def _sealed(state):
    """{relative name: sha256} of the stage SHA256SUMS, or RuleError when any entry does not re-hash now."""
    p = os.path.join(state, 'SHA256SUMS')
    if not os.path.isfile(p):
        raise base.RuleError('%s: no SHA256SUMS (the stage is not sealed)' % state)
    out = {}
    for ln in common.read_text(p).splitlines():
        if not ln.strip():
            continue
        h, name = ln.split(None, 1)
        name = name.strip().lstrip('*')
        f = os.path.join(state, name)
        if not os.path.isfile(f) or common.sha256_file(f) != h:
            raise base.RuleError('%s: %s does not re-hash to its SHA256SUMS entry' % (state, name))
        out[name] = h
    return out


def gate_evidence(run_dir, episode_id, compound=False, gate_sha256=None):
    """(facts, problems): the run executed behind a VERIFIED gate. The plan's release is a gate release
    (family_inputs.RELEASE_GATE_TOKENS); the sealed STAGE-SUMMARY executed that PLAN.json; the plan stages the gate file (and its
    pin equals gate_sha256 when given); the sealed manifest run/dataset/<episode>.json carries pre_injection_gate with the gate
    schema, that pin, K (0 for E2, >= 1 for E4/v11) and an admitted record below its ceiling. Read-only; never raises."""
    from .. import family_inputs as fi
    try:
        state = os.path.join(run_dir, 'state')
        sums = _sealed(state)
        pf = os.path.join(run_dir, 'PLAN.json')
        plan = common.read_json(pf)
        why = []
        rev = (plan.get('release') or {}).get('revision')
        if rev not in fi.RELEASE_GATE_TOKENS:
            why.append('the run\'s release %s implements no pre-injection gate' % str(rev)[:12])
        if 'STAGE-SUMMARY.json' not in sums or common.read_json(os.path.join(state, 'STAGE-SUMMARY.json')).get(
                'plan_sha256') != common.sha256_file(pf):
            why.append('the sealed STAGE-SUMMARY.json does not bind this PLAN.json')
        pin = (((plan.get('experiment') or {}).get('files') or {}).get(patha.GATE_FILE) or {}).get('sha256')
        if not pin or (gate_sha256 is not None and pin != gate_sha256):
            why.append('the plan stages no gate pinned %s (got %s)' % (str(gate_sha256)[:12], str(pin)[:12]))
        mrel = 'run/dataset/%s.json' % episode_id
        if mrel not in sums:
            return None, why + ['the stage seal lists no manifest %s' % mrel]
        g = common.read_json(os.path.join(state, mrel)).get('pre_injection_gate') or {}
        r = g.get('record') or {}
        k = g.get('retry_bound', 0)
        if g.get('schema') != fi.RELEASE_GATE_TOKENS.get(rev, {}).get('schema', 'arena.factory.pre-injection-screen.v1') or \
                g.get('sha256') != pin:
            why.append('the manifest gate %s %s is not the staged gate %s' % (g.get('schema'), str(g.get('sha256'))[:12], str(pin)[:12]))
        if (compound and not (_is_int(k) and k >= 1)) or (not compound and k != 0) or r.get('retry_bound', 0) != k:
            why.append('the manifest gate retry bound %r / record %r is not the %s shape' % (k, r.get('retry_bound'), 'E4/v11' if compound else 'E2'))
        proj, ceil = r.get('projected_rps'), r.get('ceiling_rps')
        if r.get('verdict') != 'SCREEN_ADMITTED' or r.get('unavailable_cause') or not isinstance(proj, (int, float)) or \
                not isinstance(ceil, (int, float)) or not proj < ceil <= 300.0:
            why.append('the manifest gate record is not an admitted screen below its ceiling (%s, %r / %r)' % (r.get('verdict'), proj, ceil))
        # review r1 NIT-3: the record screened with the STAGED gate (its ceiling, A and stress), not some other screen
        gref = ((plan.get('experiment') or {}).get('files') or {}).get(patha.GATE_FILE) or {}
        gdoc, gw = ec.verify_gate_file(gref.get('path'), pin)
        if gw:
            why.append('the staged gate does not re-verify: %s' % '; '.join(gw))
        elif (r.get('ceiling_rps'), r.get('amplification'), r.get('stress')) != (
                min(float(gdoc['ceiling_rps']), 300.0), gdoc['amplification'], gdoc['stress']):
            why.append('the manifest gate record screened ceiling %r / A %r / stress %r, the staged gate is %r / %r / %r' % (
                r.get('ceiling_rps'), r.get('amplification'), r.get('stress'), gdoc['ceiling_rps'], gdoc['amplification'], gdoc['stress']))
        return ({'release': rev, 'gate_sha256': pin, 'retry_bound': k, 'record': r} if not why else None), why
    except (OSError, ValueError, KeyError, TypeError, AttributeError, base.RuleError) as e:
        return None, ['gate evidence unreadable: %s' % e]


def main(argv):
    if argv[:1] == ['rule']:
        print(json.dumps({'control': CONTROL, 'control_sha256': CONTROL_SHA256, 'decision_line': DECISION_LINE,
                          'control_a': CONTROL_A, 'control_a_sha256': CONTROL_A_SHA256, 'decision_line_a': DECISION_LINE_A,
                          'module_sha256': common.sha256_file(MODULE)}, indent=1, sort_keys=True))
        return 0
    print(__doc__)
    return 2


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
