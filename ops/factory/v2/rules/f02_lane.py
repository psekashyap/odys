"""F02-BOOTSTRAP-LANE-RUN-1: the run control of the F02 evidence-bootstrap lane under Path B (V2-F02:E2v8/v1).

STATUS: PROPOSED, INERT. Nothing here is adopted. Route and evidence: docs/factory-v2/F02-COVERAGE-ROUTE.md.

Why it exists. With LIFT-F02-MTA-1 adopting the bootstrap amendment (rules/f02_bootstrap.py) and Path B (rules/f02_path_b.py),
the planner offers F02 and compiles the screened v8 options, but nothing else lets the lane run, and nothing bounds it:
  - V2 admission (f02_mta1.admission_causes) needs >= 5 MEASURED observations for derive(), which only lane episodes produce
    (a circularity), and an L2 hook declaration; factory_episode.run passes it no inputs at all (INADMISSIBLE .inputs);
  - campaign.READINESS['F02'] = SAFETY_BLOCKED refuses F02 in every campaign;
  - f02_bootstrap counts RECORDED observations, not launched episodes, and nothing records a V2 episode's observation
    (f02_mta1.stage_evidence reads the V1 stage layout and a V1 preflight): launches would be unbounded and unrecorded.
This module closes exactly those gaps for the adopted lane and nothing else. It never changes the screen (A, stress, ceiling
come only from f02_bootstrap.screen through f02_path_b), never raises a ceiling, never supplies an observation: every
observation is computed from the episode's own sealed guard ledger and fault journal (SHA256SUMS re-verified).

Activation (every condition, re-checked on EVERY call; any problem means INERT and F02 stays refused):
  1. f02_path_b.activation() == [] and f02_bootstrap.activation() == [] (LIFT-F02-MTA-1 verifies and adopts both);
  2. the lift's `conditions` carry exactly one entry with lane_id LANE_ID, equal to condition() (CONTROL_SHA256 and the sha256
     of THIS module's bytes: any later edit voids it);
  3. the decision file the lift binds contains DECISION_LINE exactly, on a line of its own;
  4. the review the lift binds names CONTROL_SHA256.
Every launch additionally needs the operator's separate bootstrap-campaign authorization (AUTH_FILE in the approved root,
mode 0444, containing auth_line() for the current lift record bytes, this control and the cluster, and an `Operator:` line).

Run rules (launch_problems / begin / close):
  - only a single-step F02 spec of identity V2-F02:E2v8/v1 at latency_ms 100 on a small_sparse world, with the sealed
    Path B options the planner pinned (they re-verify, and carry the lane's current screen);
  - sequential: no launch while an earlier launch is not closed;
  - bounded: at most MAX_LANE_EPISODES launches while the lane is OPEN (an episode that injected nothing still uses one), then,
    only once the lane is CLOSED, at most MAX_ORDINARY_RUNS launch(es) under the derived A; nothing after that;
  - close(): the observation is computed from the sealed run evidence and recorded through f02_bootstrap.record (OPEN) or
    void-checked with f02_mta1.void_check / record_void (the ordinary run). No injection: NO_INJECTION (non-halting) unless a
    guard tick breached. Missing, unsealed or unreadable evidence for an episode: EVIDENCE_INCOMPLETE, which HALTS the lane
    (no further launch without a new operator decision); missing evidence is never upgraded.
Admission (admission_causes, used by admission.check_held_family only while activation() == []): the F02-MTA-1 refusals are
unchanged except the one the amendment changes: while the lane is OPEN the derive() refusal "n < min_evidence_n" is waived
(the screen uses the floor A); a void -> AUTHORIZATION_REQUIRED; L1 on the plan prediction (planner projection) ->
INADMISSIBLE; the L2 hook is the release's own pre-injection screen in the sealed options (episodeharness.screen), declared
available only when those options verify -> otherwise CAPABILITY_MISSING.

Path A (release candidate af2ad14, rules/f02_path_a.py; docs/factory-v2/PATHA-CONTROL-PLANE.md). The same bounded 5 + 1 lane,
generalized: path='A' runs it under the ORDINARY identity V2-F02:E2/v1 with its own control (CONTROL_A, LANE_ID_A, its own
decision line, lift condition, operator authorization file AUTH_FILE_A and ledger <store>/registry/f02-mta1/path-a/lane). Path A
RE-BOOTSTRAPS: its observations are recorded under <store>/registry/f02-mta1/path-a/bootstrap and never mixed with Path B's
(the transfer of Path B observations would be a separate reviewed decision; this module offers none). The L2 hook is the
release's run-level gate: available only when the installed release implements it (family_inputs.RELEASE_GATE_TOKENS) and the
staged sealed gate file re-verifies against the lane screen. A Path A observation additionally needs the sealed manifest's
admitted gate record pinned to the staged gate (gate_evidence). Voids stay global: any VOID record (f02_mta1.voids on the store)
re-imposes the hold for both paths. DC-1 v2 (V2-DC-1:F02>F01/v2) never runs in a lane: dc1_admission_causes admits it only
when f02_path_a.dc1_activation() == [], the Path A lane is CLOSED (the derived A; never the bootstrap floor) and the planner's
D-2 pre-sign (B_pred x A x K x stress < ceiling) holds.

Review-1 fixes (docs/factory-v2/reviews/F04-F02-ACTIVATION-INDEPENDENT-REVIEW-1.md): (3) LAUNCH / CLOSE records are named by
sequence only (LAUNCH-<nn>.json, CLOSE-<nn>.json, O_EXCL) and begin / close run under a ledger flock, so a check-then-write race
cannot exceed the bound; (4) close() binds the run dir and episode to the LAUNCH record (its run_dir, its PLAN.json sha256 and
expected episode, the sealed STAGE-SUMMARY.json plan_sha256) and verifies the guard ledger hash chain; (7) admission routes F02
to the lane only in mode FACTORY (admission.check_held_family); (9) malformed ledger files are problems, never exceptions.
"""
import contextlib
import fcntl
import glob
import hashlib
import json
import os
import re
import statistics
import sys

if __package__ in (None, ''):   # run as a script: python3 -I -B ops/factory/v2/rules/f02_lane.py rule
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
    import v2.rules  # noqa: F401
    __package__ = 'v2.rules'

from .. import common, contract_builder as cb, executor_config as ec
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


def path_of(spec):
    """The lane path a spec's scenario identity names: 'A' (V2-F02:E2/v1), 'B' (V2-F02:E2v8/v1), 'DC1' (V2-DC-1:F02>F01/v2),
    else 'B' (the historical default: an F02 spec of no lane identity is judged, and refused, as Path B)."""
    sid = (spec or {}).get('scenario_identity') if isinstance(spec, dict) else None
    return {patha.SCENARIO_IDENTITY: PATH_A, pathb.SCENARIO_IDENTITY: PATH_B, patha.DC1_ID: PATH_DC1}.get(sid, PATH_B)


def condition(module_path=MODULE, path=PATH_B):
    """The lift `conditions` entry for a lane path (Path B: lift.draft(..., conditions=[boot.condition(), pathb.condition(),
    condition()]); Path A: [boot.condition(), patha.condition(), condition(path='A')])."""
    ln = _lane(path)
    return {'lane_id': ln['lane_id'], 'control_sha256': ln['control_sha256'], 'module': base.lift.ref(module_path)}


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


def auth_line(approved_root, cluster_uid, path=PATH_B):
    """The exact line the operator's separate bootstrap-campaign authorization must contain (computed, never written here)."""
    ln = _lane(path)
    lp = base.lift.path_for(approved_root, base.LIFT_ID)
    lsha = common.sha256_file(lp) if os.path.isfile(lp) else '<no LIFT-%s.json>' % base.LIFT_ID
    line = '%s lift_sha256=%s control_sha256=%s cluster_uid=%s max_lane_episodes=%d max_ordinary_runs=%d' % (
        ln['auth_prefix'], lsha, ln['control_sha256'], cluster_uid, MAX_LANE_EPISODES, MAX_ORDINARY_RUNS)
    return line + (' release=%s' % patha.RELEASE_REVISION if path == PATH_A else '')


def authorization_problems(approved_root, cluster_uid, path=PATH_B):
    ln = _lane(path)
    p = os.path.join(approved_root or '', ln['auth_file'])
    if not approved_root or not os.path.isfile(p):
        return ['no operator bootstrap-campaign authorization %s (a separate recorded human decision)' % p]
    why = []
    try:
        if os.stat(p).st_mode & 0o777 != 0o444:
            why.append('%s is not mode 0444' % p)
        lines = common.read_text(p).splitlines()
    except (OSError, ValueError) as e:
        return why + ['%s is unreadable: %s' % (p, e)]
    if auth_line(approved_root, cluster_uid, path) not in lines:
        why.append('%s does not contain the exact line %r (it binds the current lift record bytes, this control and this '
                   'cluster)' % (p, auth_line(approved_root, cluster_uid, path)))
    if not any(re.match(r'^Operator: [^<\s].*', ln_) for ln_ in lines):
        why.append('%s names no operator (an "Operator: <name>" line)' % p)
    return why


DC1_LEDGER = ('dc1v2', 'ledger')
DC1_MAX_LAUNCHES = 1   # review r1 MINOR-2: ONE DC-1 v2 episode per D-2 adoption (per LIFT-F02-MTA-1 record bytes)
LAUNCHED_PATHS = (PATH_B, PATH_A, PATH_DC1)


def _control_sha(path):
    return patha.DC1_CONTRACT_SHA256 if path == PATH_DC1 else _lane(path)['control_sha256']


# Rebind 72427b7 -> f38adc38 (rules/f02_path_a.py): the lane control and the DC-1 v2 contract sha256s change with the release
# binding. The records written under the 72427b7 controls (sealed in <store>/registry/f02-mta1: Path A lane LAUNCH/CLOSE 01-06,
# DC-1 v2 LAUNCH/CLOSE 01-03) stay intact records of THIS lane and keep counting: ORDINARY 1 of 1 and every D-2 use stay used.
HISTORICAL_CONTROLS = {
    PATH_A: ('b2ff03ac9d007b9099a4e3179f24112c20c566adceb047707a99a2e7e720d751',),     # Path A lane control on 72427b7
    PATH_DC1: ('77a8511982b72a49bf9dab11cc8667f4c416dba57afcf371a9ce149018d91558',),   # DC-1 v2 contract on 72427b7
}
CATALOG_KEYS = {PATH_A: 'F02', PATH_DC1: 'DC-1v2'}


def catalog_route(store, path, cluster_uid=None):
    """The catalog route state of the path's scenario (catalog.route: F02 for Path A, DC-1v2), or None for Path B / no store /
    an unevaluable catalog (fail closed: None never relaxes anything). With no catalog authorization it is NONE. cluster_uid
    (the launch's live cluster, from begin / begin_dc1): an authorization of another cluster is REFUSED here, before the lane
    LAUNCH record is written (review delta r1 item 5)."""
    if path not in CATALOG_KEYS or not store:
        return None
    try:
        from .. import catalog
        return catalog.route(store, CATALOG_KEYS[path], cluster_uid=cluster_uid)
    except Exception:   # noqa: BLE001 - an unevaluable catalog never replaces a budget
        return None


def _dir(store, path=PATH_B):
    if not store:
        raise LaneRunRefused('a lab store is required')
    return os.path.join(store, 'registry', 'f02-mta1', *(DC1_LEDGER if path == PATH_DC1 else _lane(path)['ledger']))


def _obs_dir(store, path):
    if not store:
        raise LaneRunRefused('a lab store is required')
    return os.path.join(store, 'registry', 'f02-mta1', *_lane(path)['observations'])


@contextlib.contextmanager
def _ledger_lock(store, path):
    """An exclusive flock on the lane ledger (review-1 finding 3): begin / close check and write under it."""
    d = _dir(store, path)
    os.makedirs(d, exist_ok=True)
    fd = os.open(os.path.join(d, '.lock'), os.O_RDWR | os.O_CREAT, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        yield
    finally:
        fcntl.flock(fd, fcntl.LOCK_UN)
        os.close(fd)


def _is_int(v):
    return isinstance(v, int) and not isinstance(v, bool)


def ledger(store, path=PATH_B):
    """(launches in seq order, closes by episode id, problems). An edited, malformed or out-of-sequence record fails closed:
    it is a problem, never an exception (review-1 finding 9)."""
    launches, closes, why = [], {}, []
    try:
        d = _dir(store, path)
        names = sorted(os.listdir(d)) if os.path.isdir(d) else []
    except (OSError, LaneRunRefused) as e:
        return [], {}, ['the lane ledger is unreadable: %s' % e]
    cs = _control_sha(path)
    accepted = (cs,) + HISTORICAL_CONTROLS.get(path, ())
    for n in names:
        if not n.endswith('.json'):
            continue
        try:
            r = common.read_json(os.path.join(d, n))
        except (OSError, ValueError) as e:
            why.append('%s is unreadable: %s' % (n, e))
            continue
        if not isinstance(r, dict):
            why.append('%s is not a lane record (not an object)' % n)
            continue
        try:
            intact = r.get('control_sha256') in accepted and common.verify_stamp(r)
        except Exception:   # noqa: BLE001
            intact = False
        if not intact:
            why.append('%s is not an intact record of lane control %s' % (n, cs[:12]))
        elif not (_is_int(r.get('seq')) and isinstance(r.get('episode_id'), str) and r['episode_id']):
            why.append('%s carries no integer seq / episode id' % n)
        elif n.startswith('LAUNCH-') and r.get('schema') == LAUNCH_SCHEMA:
            launches.append(r)
        elif n.startswith('CLOSE-') and r.get('schema') == CLOSE_SCHEMA:
            if r['episode_id'] in closes:
                why.append('episode %s is closed twice' % r['episode_id'])
            closes[r['episode_id']] = r
        else:
            why.append('%s is not a lane record' % n)
    launches.sort(key=lambda r: r['seq'])
    if [r['seq'] for r in launches] != list(range(1, len(launches) + 1)):
        why.append('lane launches are not the sequence 1..%d: %s' % (len(launches), [r.get('seq') for r in launches]))
    if len({r['episode_id'] for r in launches}) != len(launches):
        why.append('an episode was launched twice in the lane')
    stray = sorted(set(closes) - {r['episode_id'] for r in launches})
    if stray:
        why.append('close records without a launch: %s' % stray)
    return launches, closes, why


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


def _record_observation_a(store, approved_root, observation):
    """f02_bootstrap.record for Path A: the same refusals and void rule, its own directory; a void is ALSO written to the store's
    global void directory (f02_mta1.record_void), so it re-imposes the hold for every F02 path."""
    st = lane_status(store, approved_root, PATH_A)
    if st['state'] != boot.OPEN:
        raise boot.LaneRefused('F02 Path A lane %s: nothing is recorded (%s)' % (st['state'], '; '.join(st['problems']) or 'closed'))
    obs, _ = observations(store, PATH_A)
    why = boot._observation_problems(observation, {r['observation'].get('id') for r in obs})
    if why:
        raise boot.LaneRefused('observation refused: %s' % '; '.join(why))
    k = boot.lane_constants()
    vc = base.void_check(observation, k)
    void_path = base.record_void(store, observation, k) if vc['void'] else None
    seq = len(obs) + 1
    d = _obs_dir(store, PATH_A)
    if any(base.lift.under(d, p) for p in base.lift.PROTECTED):
        raise boot.LaneRefused('refusing to write under a protected V1 root')
    os.makedirs(d, exist_ok=True)
    rec = common.stamp({'schema': boot.OBS_SCHEMA, 'amendment_id': boot.AMENDMENT_ID, 'rule_sha256': boot.RULE_SHA256,
                        'path_id': patha.PATH_ID, 'scenario_identity': patha.SCENARIO_IDENTITY, 'seq': seq,
                        'observation': observation, 'void': vc['void'], 'void_reasons': vc['reasons'], 'void_record': void_path,
                        'recorded_at': common.utcnow()})
    common.write_once(os.path.join(d, 'OBS-%02d.json' % seq), rec)
    return dict(lane_status(store, approved_root, PATH_A), recorded=seq, void=vc['void'], void_record=void_path)


def _record(store, approved_root, observation, path):
    if path == PATH_A:
        return _record_observation_a(store, approved_root, observation)
    return boot.record(store, approved_root, observation)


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


def launch_problems(store, approved_root, cluster_uid, path=PATH_B):
    """(phase LANE | ORDINARY | None, problems). problems == [] only when the next lane launch is allowed now. Never raises."""
    try:
        why = activation(approved_root, path=path)
        if why:
            return None, why
        auth = authorization_problems(approved_root, cluster_uid, path)
        why = []
        vs = base.voids(store)
        if vs:
            why.append('the F02 hold is re-imposed by %d void record(s) %s' % (len(vs), [os.path.basename(v) for v in vs]))
        launches, closes, lp = ledger(store, path)
        why += lp
        open_ = [r['episode_id'] for r in launches if r['episode_id'] not in closes]
        if open_:
            why.append('sequential: lane launch %s is not closed (f02_lane.close records its evidence first)' % open_)
        halted = [(e, c.get('outcome')) for e, c in sorted(closes.items()) if c.get('outcome') in HALTING]
        if halted:
            why.append('the lane is halted by %s; a new operator decision is required' % halted)
        st = lane_status(store, approved_root, path)
        phase = {boot.OPEN: LANE, boot.CLOSED: ORDINARY}.get(st['state'])
        if phase is None:
            why.append('F02 bootstrap lane %s: %s' % (st['state'], '; '.join(st['problems'])))
        n = sum(1 for r in launches if r.get('phase') == phase)
        cap = MAX_LANE_EPISODES if phase == LANE else MAX_ORDINARY_RUNS
        cat = catalog_route(store, path, cluster_uid) if phase == ORDINARY else None
        if cat and cat['state'] == 'GOVERNED':
            # an in-force catalog authorization listing F02 replaces, for the ORDINARY phase only, the per-campaign bootstrap
            # authorization file and its ORDINARY budget by the catalog's per-scenario budget (catalog.route checked it); the
            # lane bootstrap (LANE phase), its rule, the gate and every other refusal above stay
            return phase, why
        if cat and cat['state'] == 'REFUSED':
            # a listed, in-force scenario is governed by the catalog: its refusal (budget, cooldown, cluster, ...) is THE reason;
            # the legacy per-campaign authorization and ORDINARY bound do not apply to it (port proof 1)
            return phase, why + ['catalog F02: %s' % '; '.join(cat['problems'])]
        why = auth + why
        if phase and n >= cap:
            why.append('the %s launch budget is used (%d of %d; %d lane observation(s) recorded); a new operator decision is '
                       'required' % (phase, n, cap, st['used']))
        return phase, why
    except Exception as e:   # noqa: BLE001 - fail closed (review-1 finding 9)
        return None, ['the F02 lane state could not be evaluated: %s: %s (fail closed)' % (type(e).__name__, e)]


def spec_problems(spec, path=PATH_B):
    ident = _lane(path)['identity']
    steps = (spec or {}).get('steps') or [] if isinstance(spec, dict) else []
    if len(steps) != 1 or not isinstance(steps[0], dict) or steps[0].get('family') != base.FAMILY \
            or spec.get('scenario_identity') != ident:
        return ['only a single-step F02 spec of identity %s runs in the lane (got %s, %s)' % (
            ident, [s.get('family') if isinstance(s, dict) else s for s in steps], (spec or {}).get('scenario_identity')
            if isinstance(spec, dict) else None)]
    if steps[0].get('params') != PARAMS:
        return ['the lane runs F02 at %s, not %s' % (PARAMS, steps[0].get('params'))]
    return []


def targets_problems(targets, acts=(base.ACTUATOR,)):
    ep = (targets or {}).get('episode') or {}
    faults = ep.get('faults') or {}
    why = []
    if sorted(faults) != sorted(acts) or (faults.get(base.ACTUATOR) or {}).get('params') != PARAMS:
        why.append('the targets schedule %s, the lane is exactly %s %s' % (sorted(faults), list(acts), PARAMS))
    if (ep.get('world') or {}).get('regime') != REGIME:
        why.append('the world regime %r is not the lane regime %s' % ((ep.get('world') or {}).get('regime'), REGIME))
    return why


def constants(store, approved_root, path=PATH_B):
    """(F02-MTA-1 constants, problems): derive() over the path's recorded observations; while its lane is OPEN only the
    evidence-count refusal is waived (the amendment's one change); every other derive() refusal stands."""
    st = lane_status(store, approved_root, path)
    if st['state'] not in (boot.OPEN, boot.CLOSED):
        return None, ['F02 bootstrap lane %s: %s' % (st['state'], '; '.join(st['problems']))]
    obs, p = observations(store, path)
    if p:
        return None, p
    k, probs = base.derive({'regime': REGIME, 'evidence': [r['observation'] for r in obs]})
    if st['state'] == boot.OPEN:
        probs = [x for x in probs if not x.startswith(_EVIDENCE_COUNT % REGIME)]
    return k, probs


_PROJECTION_KEYS = (('internal', 'internal_peak_rps'), ('cumulative', 'cumulative_http'), ('trace', 'trace_spans'))


def _slot(proj, step_id):
    if not isinstance(proj, dict) or not all(isinstance(proj.get(k), (int, float)) and not isinstance(proj.get(k), bool)
                                             for _, k in _PROJECTION_KEYS):
        return None
    return {'slots': [{'production_id': step_id, 'episode_mode': 'CONTROLLED_FAULT', 'family': base.FAMILY,
                       'stages': {'E2': {m: {'predicted': float(proj[k])} for m, k in _PROJECTION_KEYS}}}]}


def _f02_step(spec):
    steps = (spec or {}).get('steps') or [] if isinstance(spec, dict) else []
    f = [s for s in steps if isinstance(s, dict) and s.get('family') == base.FAMILY]
    return f[0] if len(f) == 1 else None


def prediction(spec):
    """The L1 prediction (one CONTROLLED_FAULT E2 slot) from the planner projection the spec's F02 step carries, or None. A
    lane spec has exactly one step; a DC-1 v2 spec carries it on its F02 (cause) step."""
    steps = (spec or {}).get('steps') or [] if isinstance(spec, dict) else []
    st = _f02_step(spec)
    if st is None or (len(steps) != 1 and path_of(spec) != PATH_DC1):
        return None
    return _slot((st.get('target') or {}).get('traffic_prediction'), st.get('step_id'))


def _plan_release(plan, store):
    r = ((plan or {}).get('release') or {}).get('revision')
    if r:
        return r
    try:
        return common.read_json(os.path.join(store, 'releases', 'CANDIDATE.json'))['source']['revision']
    except (OSError, ValueError, KeyError, TypeError):
        return None


def _plan_world_bundle(plan):
    """The world bundle sha256 the prepared plan's factory-run expects (config/RUNNER.json experiment env), or None."""
    try:
        rc = common.read_json(os.path.join((plan or {}).get('run_dir') or '', 'config', 'RUNNER.json'))
        return (rc.get('experiment_env') or {}).get('ARENA_FACTORY_EXPECT_WORLD_BUNDLE_SHA256')
    except (OSError, ValueError, AttributeError, TypeError):
        return None


def admission_inputs(store, spec, plan, environment):
    """What factory_episode.run (and factory_cli.admission_preview) hands admission for an F02 step (read-only; fail closed on
    anything missing). The path comes from the spec identity; Path A and DC-1 v2 carry the staged gate instead of options."""
    files = ((plan or {}).get('experiment') or {}).get('files') or {}
    path = path_of(spec)
    st = _f02_step(spec) or {}
    out = {'store': store, 'path': path, 'prediction': prediction(spec),
           'targets': (files.get('targets.json') or {}).get('path'),
           'cluster_uid': ((environment or {}).get('cluster') or {}).get('uid')}
    if path == PATH_DC1:
        out.update(spec_problems=dc1_spec_problems(spec), gate=files.get(patha.GATE_FILE), release_revision=_plan_release(plan, store),
                   d2=(st.get('target') or {}).get('dc1_presign'), world_bundle_sha256=_plan_world_bundle(plan))
    elif path == PATH_A:
        out.update(spec_problems=spec_problems(spec, PATH_A), gate=files.get(patha.GATE_FILE), release_revision=_plan_release(plan, store))
    else:
        out.update(spec_problems=spec_problems(spec), options=files.get(pathb.OPTIONS_FILE))
    return out


def _options_problems(store, approved_root, ref):
    if not isinstance(ref, dict) or not ref.get('path'):
        return ['the plan stages no sealed %s' % pathb.OPTIONS_FILE]
    why = pathb.verify_options_file(ref['path'], ref.get('sha256'))
    if why:
        return why
    s, _, p = pathb.effective(store, approved_root)
    if p:
        return p
    doc = common.read_json(ref['path'])
    if common.canonical(doc) != common.canonical(pathb.options_for(s)):
        return ['the sealed options do not carry the lane\'s current screen %s' % s]
    return []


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


def admission_causes(step, inputs, store=None, approved_root=None):
    """[(class, check, detail)] for an F02 step while the inputs' path is adopted (admission.check_held_family, mode FACTORY)."""
    sid = step.get('step_id', '?')
    inputs = inputs if isinstance(inputs, dict) else {}
    path = inputs.get('path') or PATH_B
    store = inputs.get('store') or store
    if not store or not approved_root or os.path.realpath(approved_root) != os.path.realpath(os.path.join(store, 'approved')):
        return [('INADMISSIBLE', sid + '.F02-LANE.store', 'the lane reads its ledger from the lab store whose approved root holds '
                 'the lift (store %r, approved root %r): fail closed' % (store, approved_root))]
    vs = base.voids(store)
    if vs:
        return [('AUTHORIZATION_REQUIRED', sid + '.F02-MTA-1.void', 'the F02 hold is re-imposed by %d void record(s) %s; a new '
                 'operator decision is required' % (len(vs), [os.path.basename(v) for v in vs]))]
    if path == PATH_DC1:
        return dc1_admission_causes(sid, inputs, store, approved_root)
    if path not in LANES:
        return [('INADMISSIBLE', sid + '.F02-LANE.path', 'unknown F02 lane path %r (fail closed)' % (path,))]
    out = [('INADMISSIBLE', sid + '.F02-LANE.spec', x) for x in inputs.get('spec_problems', ['no lane inputs (fail closed)'])]
    _, lp = launch_problems(store, approved_root, inputs.get('cluster_uid'), path)
    auth = set(authorization_problems(approved_root, inputs.get('cluster_uid'), path))
    out += [('AUTHORIZATION_REQUIRED' if x in auth else 'INADMISSIBLE', sid + '.F02-LANE.launch', x) for x in lp]
    try:
        tp = targets_problems(common.read_json(inputs['targets'])) if inputs.get('targets') else ['the plan stages no targets.json']
    except (OSError, ValueError, AttributeError) as e:
        tp = ['targets unreadable: %s' % e]
    out += [('INADMISSIBLE', sid + '.F02-LANE.targets', x) for x in tp]
    k, probs = constants(store, approved_root, path)
    out += [('INADMISSIBLE', sid + '.F02-MTA-1.derive', x) for x in probs]
    if not probs:
        if inputs.get('prediction') is None:
            out.append(('INADMISSIBLE', sid + '.F02-MTA-1.L1', 'CANNOT_MEET: the spec carries no planner traffic prediction (fail '
                        'closed)'))
        else:
            out += [('INADMISSIBLE', sid + '.F02-MTA-1.L1', 'CANNOT_MEET: ' + x) for x in base.screen_l1(inputs['prediction'], k)['reasons']]
    if path == PATH_A:
        hook = _gate_hook_problems(store, approved_root, inputs.get('gate'), inputs.get('release_revision'), 'E2')
        what = 'the release run-level pre-injection gate is not verifiably available'
    else:
        hook = _options_problems(store, approved_root, inputs.get('options'))
        what = 'the release pre-injection screen is not verifiably in the sealed options'
    out += [('CAPABILITY_MISSING', sid + '.F02-MTA-1.L2', 'L2 binds and %s: %s' % (what, x)) for x in hook]
    return out


# ---------------------------------------------------------------- DC-1 v2 (never a lane episode)
DC1_ACTUATORS = (base.ACTUATOR, 'F-POD-CRASH')


def dc1_spec_problems(spec):
    steps = (spec or {}).get('steps') or [] if isinstance(spec, dict) else []
    fams = [s.get('family') if isinstance(s, dict) else None for s in steps]
    if fams != ['F02', 'F01'] or spec.get('scenario_identity') != patha.DC1_ID or spec.get('executor_scenario') != 'E4/v11':
        return ['only a two-step F02 > F01 spec of identity %s on E4/v11 is DC-1 v2 (got %s, %s, %s)' % (
            patha.DC1_ID, fams, (spec or {}).get('scenario_identity') if isinstance(spec, dict) else None,
            (spec or {}).get('executor_scenario') if isinstance(spec, dict) else None)]
    if steps[0].get('params') != PARAMS:
        return ['DC-1 v2 runs its F02 cause at %s, not %s' % (PARAMS, steps[0].get('params'))]
    return []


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


def dc1_admission_causes(sid, inputs, store, approved_root):
    out = []
    act = patha.dc1_activation(approved_root)
    out += [('AUTHORIZATION_REQUIRED', sid + '.DC-1v2.adoption', x) for x in act]
    if act:
        return out
    out += [('INADMISSIBLE', sid + '.DC-1v2.spec', x) for x in inputs.get('spec_problems', ['no DC-1 v2 inputs (fail closed)'])]
    try:
        tp = targets_problems(common.read_json(inputs['targets']), DC1_ACTUATORS) if inputs.get('targets') else [
            'the plan stages no targets.json']
    except (OSError, ValueError, AttributeError) as e:
        tp = ['targets unreadable: %s' % e]
    out += [('INADMISSIBLE', sid + '.DC-1v2.targets', x) for x in tp]
    s, _, p = dc1_effective(store, approved_root)
    out += [('INADMISSIBLE', sid + '.F02-MTA-1.derive', x) for x in p]
    if not p:
        k, probs = constants(store, approved_root, PATH_A)
        out += [('INADMISSIBLE', sid + '.F02-MTA-1.derive', x) for x in probs]
        if not probs:
            if inputs.get('prediction') is None:
                out.append(('INADMISSIBLE', sid + '.F02-MTA-1.L1', 'CANNOT_MEET: the spec carries no planner traffic prediction'))
            else:
                out += [('INADMISSIBLE', sid + '.F02-MTA-1.L1', 'CANNOT_MEET: ' + x) for x in base.screen_l1(inputs['prediction'], k)['reasons']]
        d2 = inputs.get('d2') if isinstance(inputs.get('d2'), dict) else {}
        _, dw = dc1_presign(d2.get('baseline_internal_rps'), d2.get('retry_bound'), s)
        out += [('INADMISSIBLE', sid + '.DC-1v2.D-2', 'CANNOT_MEET: ' + x) for x in dw]
        out += [('INADMISSIBLE', sid + '.DC-1v2.world', x) for x in dc1_world_problems(d2, inputs.get('targets'),
                                                                                         inputs.get('world_bundle_sha256'))]
    _, lp = dc1_launch_problems(store, approved_root)
    out += [('INADMISSIBLE', sid + '.DC-1v2.launch', x) for x in lp]
    hook = _gate_hook_problems(store, approved_root, inputs.get('gate'), inputs.get('release_revision'), 'E4/v11', dc1=True)
    out += [('CAPABILITY_MISSING', sid + '.F02-MTA-1.L2', 'L2 binds and the release run-level pre-injection gate is not '
             'verifiably available: %s' % x) for x in hook]
    return out


def dc1_world_record(rec):
    """The factory-plan record subset failure_retry_bound and the queue-consumer exclusion read (the planner binds it, with its
    sha256 and the world bundle, into dc1_presign, so admission re-derives K and the exclusion: review r1 MINOR-1)."""
    a = (rec or {}).get('amplification') or {}
    return {'amplification': {k: a.get(k) for k in ('world_edges', 'calls', 'queue_links', 'traffic_entries', 'http_multiplicity')}}


def dc1_world_problems(d2, targets_path, expected_bundle):
    """Review r1 MINOR-1: re-derive the DC-1 v2 world facts at admission from the bound planner record: its sha256, the world
    bundle the prepared plan expects (ARENA_FACTORY_EXPECT_WORLD_BUNDLE_SHA256, which the release checks against the generated
    world), the member services the targets bind, K = failure_retry_bound(record, cause, effect) equal to the pre-sign K, and
    no queue-consumer effect. [] = consistent. Never raises."""
    from .. import planner   # lazy: the planner imports this module
    try:
        rec = d2.get('world_record') if isinstance(d2, dict) else None
        if not isinstance(rec, dict) or d2.get('world_record_sha256') != common.sha256_obj(rec):
            return ['the D-2 pre-sign carries no world record matching its sha256 (fail closed)']
        why = []
        if not expected_bundle or d2.get('world_bundle_sha256') != expected_bundle:
            why.append('the pre-sign world bundle %s is not the plan\'s expected world bundle %s' % (
                str(d2.get('world_bundle_sha256'))[:12], str(expected_bundle)[:12]))
        faults = ((common.read_json(targets_path).get('episode') or {}).get('faults') or {}) if targets_path else {}
        cause, effect = (faults.get(DC1_ACTUATORS[0]) or {}).get('service'), (faults.get(DC1_ACTUATORS[1]) or {}).get('service')
        if (cause, effect) != (d2.get('cause'), d2.get('effect')) or not cause or not effect:
            why.append('the targets bind cause %s / effect %s, the pre-sign %s / %s' % (cause, effect, d2.get('cause'), d2.get('effect')))
            return why
        consumed = sorted(q.get('queue') for q in (rec.get('amplification') or {}).get('queue_links') or []
                          if isinstance(q, dict) and q.get('consumer') == effect)
        if consumed:
            why.append('D-2: effect %s consumes queue(s) %s (release review 1 MAJOR-1): refused' % (effect, ', '.join(consumed)))
        k = planner.failure_retry_bound(rec, cause, effect)
        if k != d2.get('retry_bound'):
            why.append('K re-derived from the world record is %d, the pre-sign says %r' % (k, d2.get('retry_bound')))
        return why
    except Exception as e:   # noqa: BLE001 - fail closed
        return ['the DC-1 v2 world facts could not be re-derived: %s: %s' % (type(e).__name__, e)]


def _lift_sha(approved_root):
    lp = base.lift.path_for(approved_root, base.LIFT_ID)
    return common.sha256_file(lp) if os.path.isfile(lp) else None


def dc1_launch_problems(store, approved_root, cluster_uid=None):
    """(None, problems): review r1 MINOR-2 bound. At most DC1_MAX_LAUNCHES DC-1 v2 launch(es) per adopted lift record (the D-2
    adoption), none while one is open, none after a halting close, none under a void. Never raises."""
    try:
        launches, closes, why = ledger(store, PATH_DC1)
        vs = base.voids(store)
        if vs:
            why.append('the F02 hold is re-imposed by %d void record(s)' % len(vs))
        open_ = [r['episode_id'] for r in launches if r['episode_id'] not in closes]
        if open_:
            why.append('DC-1 v2 launch %s is not closed' % open_)
        halted = [(e, c.get('outcome')) for e, c in sorted(closes.items()) if c.get('outcome') in HALTING]
        if halted:
            why.append('DC-1 v2 is halted by %s; a new operator decision is required' % halted)
        cat = catalog_route(store, PATH_DC1, cluster_uid)
        if cat and cat['state'] == 'GOVERNED':
            # an in-force catalog authorization listing DC-1v2 replaces the per-D-2-adoption launch budget by the catalog's
            # per-scenario budget; open / halted / void refusals above and the D-2 K rule (dc1_activation, dc1_world_problems)
            # stay
            return None, why
        if cat and cat['state'] == 'REFUSED':
            # governed by the catalog: its refusal is THE reason, never "a new D-2 decision / lift" (port proof 1)
            return None, why + ['catalog DC-1v2: %s' % '; '.join(cat['problems'])]
        lsha = _lift_sha(approved_root)
        used = sum(1 for r in launches if r.get('lift_sha256') == lsha)
        if used >= DC1_MAX_LAUNCHES:
            why.append('the DC-1 v2 launch budget of this D-2 adoption is used (%d of %d); a new decision is required' % (
                used, DC1_MAX_LAUNCHES))
        return None, why
    except Exception as e:   # noqa: BLE001
        return None, ['the DC-1 v2 ledger could not be evaluated: %s: %s (fail closed)' % (type(e).__name__, e)]


def begin_dc1(store, approved_root, spec, plan, environment):
    """The write-once LAUNCH record of the one DC-1 v2 episode, before the runner GO (else nothing starts)."""
    uid = ((environment or {}).get('cluster') or {}).get('uid')
    with _ledger_lock(store, PATH_DC1):
        why = patha.dc1_activation(approved_root) + dc1_launch_problems(store, approved_root, uid)[1] + dc1_spec_problems(spec)
        s, basis, p = dc1_effective(store, approved_root)
        why += p
        files = ((plan or {}).get('experiment') or {}).get('files') or {}
        if not p:
            why += _gate_hook_problems(store, approved_root, files.get(patha.GATE_FILE), _plan_release(plan, store), 'E4/v11', dc1=True)
        d2 = ((_f02_step(spec) or {}).get('target') or {}).get('dc1_presign') or {}
        ep = ((plan or {}).get('expected_episode') or {}).get('episode_id')
        pf = _plan_file(plan)
        plan_sha = None
        try:
            pdoc = common.read_json(pf) if pf else None
            if not isinstance(pdoc, dict) or (pdoc.get('expected_episode') or {}).get('episode_id') != ep or not ep:
                why.append('the plan file %s does not bind episode %s' % (pf, ep))
            else:
                plan_sha = common.sha256_file(pf)
        except (OSError, ValueError, TypeError) as e:
            why.append('the plan file %s is unreadable: %s' % (pf, e))
        if why:
            raise LaneRunRefused('DC-1 v2 launch refused: %s' % '; '.join(why))
        launches, _, _ = ledger(store, PATH_DC1)
        seq = len(launches) + 1
        rec = common.stamp({'schema': LAUNCH_SCHEMA, 'lane_id': 'DC-1v2', 'control_sha256': patha.DC1_CONTRACT_SHA256,
                            'path': PATH_DC1, 'scenario_identity': patha.DC1_ID, 'seq': seq, 'phase': 'DC1', 'episode_id': ep,
                            'episode_seed': plan['expected_episode'].get('episode_seed'), 'cluster_uid': uid,
                            'experiment_id': spec.get('experiment_id'), 'screen': s, 'screen_basis': basis,
                            'retry_bound': d2.get('retry_bound'), 'gate_sha256': (files.get(patha.GATE_FILE) or {}).get('sha256'),
                            'lift_sha256': _lift_sha(approved_root), 'run_dir': os.path.realpath(plan['run_dir']),
                            'plan_sha256': plan_sha, 'launched_at': common.utcnow()})
        try:
            common.write_once(os.path.join(_dir(store, PATH_DC1), 'LAUNCH-%02d.json' % seq), rec)
        except FileExistsError:
            raise LaneRunRefused('DC-1 v2 launch %d already exists (a concurrent launch): nothing is started' % seq)
    return rec


def _close_dc1(store, approved_root, rec, run_dir):
    """Review r1 MINOR-2: the DC-1 v2 observed amplification (fault-window max internal over the cause / B, from the sealed
    stage) against A x K; above it, or any breaching tick, writes a global f02_mta1 VOID (the hold returns for every F02 path)."""
    out = {'outcome': None, 'observation': None, 'reasons': [], 'lane_status': None, 'void_record': None, 'gate': None}
    episode_id = rec['episode_id']
    try:
        state = os.path.join(run_dir, 'state')
        bind = _binding_problems(state, run_dir, rec, _sealed(state))
        if bind:
            raise base.RuleError('; '.join(bind))
        tgt = common.read_json(os.path.join(run_dir, 'inputs', 'targets.json'))
        regime = ((tgt.get('episode') or {}).get('world') or {}).get('regime')
        obs, breaching = v2_observation(run_dir, episode_id, regime, patha.DC1_ID,
                                        allowed_journals=(os.path.join('run', 'journal', episode_id, 'F-POD-CRASH.json'),))
        if obs is not None:
            g, gw = gate_evidence(run_dir, episode_id, compound=True, gate_sha256=rec.get('gate_sha256'))
            if gw:
                raise base.RuleError('the fault was applied without a verified gate: %s' % '; '.join(gw))
            out['gate'] = g
    except (base.RuleError, OSError, ValueError, KeyError, TypeError, AttributeError) as e:
        out.update(outcome=EVIDENCE_INCOMPLETE, reasons=[str(e)])
        obs, breaching = None, 0
    if out['outcome'] is None and obs is None:
        out.update(outcome=GUARD_BREACH if breaching else NO_INJECTION, reasons=['the cause was never applied'])
    elif out['outcome'] is None:
        a_k = float((rec.get('screen') or {}).get('amplification') or 0) * int(rec.get('retry_bound') or 0)
        k = {'A': cb.num(a_k, 'DECLARED', 'DC-1 v2 bound A x K (%s, D-2)' % patha.DC1_ID)}
        if not a_k > 0:
            out.update(outcome=EVIDENCE_INCOMPLETE, reasons=['the launch record carries no A x K'])
        else:
            vc = base.void_check(obs, k)
            out.update(outcome=VOID if vc['void'] else RECORDED, observation=obs, reasons=vc['reasons'],
                       void_record=base.record_void(store, obs, k) if vc['void'] else None)
    return out


def _plan_targets(plan):
    p = ((((plan or {}).get('experiment') or {}).get('files') or {}).get('targets.json') or {}).get('path')
    if not p:
        raise LaneRunRefused('the plan stages no targets.json')
    return common.read_json(p)


def _plan_file(plan):
    rd = (plan or {}).get('run_dir')
    return os.path.join(rd, 'PLAN.json') if rd else None


def begin(store, approved_root, spec, plan, environment):
    """Write the write-once LAUNCH record for this episode, or LaneRunRefused (nothing is started). Called after an ADMISSIBLE
    admission and a VERIFIED preflight, before the runner GO. The path comes from the spec identity; the check and the write
    run under the ledger flock and the record is named by its sequence number only (review-1 finding 3)."""
    path = path_of(spec)
    if path == PATH_DC1:
        return begin_dc1(store, approved_root, spec, plan, environment)
    if path not in LANES:
        raise LaneRunRefused('a %s spec is never a lane launch' % (spec or {}).get('scenario_identity'))
    uid = ((environment or {}).get('cluster') or {}).get('uid')
    with _ledger_lock(store, path):
        phase, why = launch_problems(store, approved_root, uid, path)
        why = why + spec_problems(spec, path)
        try:
            why += targets_problems(_plan_targets(plan))
        except (OSError, ValueError, AttributeError) as e:
            why.append('targets unreadable: %s' % e)
        files = ((plan or {}).get('experiment') or {}).get('files') or {}
        if path == PATH_A:
            why += _gate_hook_problems(store, approved_root, files.get(patha.GATE_FILE), _plan_release(plan, store), 'E2')
            pin_key, pin = 'gate_sha256', (files.get(patha.GATE_FILE) or {}).get('sha256')
        else:
            why += _options_problems(store, approved_root, files.get(pathb.OPTIONS_FILE))
            pin_key, pin = 'options_sha256', (files.get(pathb.OPTIONS_FILE) or {}).get('sha256')
        ep = ((plan or {}).get('expected_episode') or {}).get('episode_id')
        if not ep:
            why.append('the plan names no episode id')
        pf = _plan_file(plan)
        plan_sha = None
        try:
            pdoc = common.read_json(pf) if pf else None
            if not isinstance(pdoc, dict) or (pdoc.get('expected_episode') or {}).get('episode_id') != ep:
                why.append('the plan file %s does not bind episode %s (review-1 finding 4: the launch binds the plan)' % (pf, ep))
            else:
                plan_sha = common.sha256_file(pf)
        except (OSError, ValueError, TypeError) as e:
            why.append('the plan file %s is unreadable: %s' % (pf, e))
        if why:
            raise LaneRunRefused('F02 lane launch refused: %s' % '; '.join(why))
        launches, _, _ = ledger(store, path)
        if ep in {r['episode_id'] for r in launches}:
            raise LaneRunRefused('episode %s was already launched in the lane' % ep)
        s, basis, _ = effective(store, approved_root, path)
        seq = len(launches) + 1
        ln = _lane(path)
        rec = common.stamp({'schema': LAUNCH_SCHEMA, 'lane_id': ln['lane_id'], 'control_sha256': ln['control_sha256'], 'path': path,
                            'scenario_identity': ln['identity'], 'seq': seq, 'phase': phase, 'episode_id': ep,
                            'episode_seed': plan['expected_episode'].get('episode_seed'), 'cluster_uid': uid,
                            'experiment_id': spec.get('experiment_id'), 'screen': s, 'screen_basis': basis, pin_key: pin,
                            'run_dir': os.path.realpath(plan['run_dir']), 'plan_sha256': plan_sha, 'launched_at': common.utcnow()})
        try:
            common.write_once(os.path.join(_dir(store, path), 'LAUNCH-%02d.json' % seq), rec)
        except FileExistsError:
            raise LaneRunRefused('lane launch %d already exists (a concurrent launch): nothing is started' % seq)
    return rec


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


def guard_chain_problems(state, episode_id, sums):
    """Review-1 finding 4: the sealed GUARD-LEDGER.jsonl is the guard's own hash chain (guard v4 record(): seq 1..n,
    previous_sha256 = sha256 of the previous raw line), it opens with GUARD_STARTED, every row is this episode's step, and a
    sealed GUARD-RESULT.json ledger_head_sha256 names a line of it. [] = intact."""
    why, prev, hashes = [], '', []
    step = '%s-EPISODE' % episode_id.upper()
    try:
        with open(os.path.join(state, 'GUARD-LEDGER.jsonl'), 'rb') as f:
            raw = f.read().splitlines(keepends=True)
        for i, line in enumerate(raw, 1):
            e = json.loads(line)
            if not isinstance(e, dict) or e.get('seq') != i or e.get('previous_sha256') != prev:
                return ['the guard ledger hash chain is broken at line %d' % i]
            if e.get('step') != step:
                return ['guard ledger line %d is step %r, not %s' % (i, e.get('step'), step)]
            if i == 1 and e.get('stage') != 'GUARD_STARTED':
                why.append('the guard ledger does not open with GUARD_STARTED')
            hashes.append(hashlib.sha256(line).hexdigest())
            prev = hashes[-1]
        if not raw:
            return why + ['the guard ledger is empty']
        # review r1 MINOR-3: the guard (guard v4 :474-476) writes GUARD-RESULT.json with ledger_head_sha256 = the hash of the
        # LAST line written before it, then appends exactly one GUARD_FINISHED line that repeats that head. So the result must
        # be sealed, the ledger must end with GUARD_FINISHED, and the head must be the hash of the line just before it.
        if 'GUARD-RESULT.json' not in sums:
            return why + ['GUARD-RESULT.json is not in the stage seal (the guard ledger head cannot be verified)']
        head = common.read_json(os.path.join(state, 'GUARD-RESULT.json')).get('ledger_head_sha256')
        last = json.loads(raw[-1])
        if last.get('stage') != 'GUARD_FINISHED' or len(raw) < 2:
            why.append('the guard ledger does not end with GUARD_FINISHED')
        elif head != hashes[-2] or (last.get('data') or {}).get('ledger_head_sha256') != head:
            why.append('GUARD-RESULT.json ledger_head_sha256 %s is not the hash of the last ledger line before GUARD_FINISHED %s'
                       % (str(head)[:12], hashes[-2][:12]))
    except (OSError, ValueError, AttributeError) as e:
        why.append('the guard ledger chain is unreadable: %s' % e)
    return why


def _binding_problems(state, run_dir, rec, sums):
    """The evidence is the LAUNCH record's run: run_dir, PLAN.json sha256 and expected episode, sealed STAGE-SUMMARY plan_sha256."""
    why = []
    if os.path.realpath(run_dir) != rec.get('run_dir'):
        return ['run dir %s is not the launch record\'s %s' % (os.path.realpath(run_dir), rec.get('run_dir'))]
    pf = os.path.join(run_dir, 'PLAN.json')
    try:
        if not rec.get('plan_sha256') or common.sha256_file(pf) != rec['plan_sha256']:
            why.append('PLAN.json does not re-hash to the launch record\'s plan %s' % str(rec.get('plan_sha256'))[:12])
        ee = common.read_json(pf).get('expected_episode') or {}
        if (ee.get('episode_id'), ee.get('episode_seed')) != (rec['episode_id'], rec.get('episode_seed')):
            why.append('PLAN.json binds episode %s seed %s, the launch %s seed %s' % (
                ee.get('episode_id'), ee.get('episode_seed'), rec['episode_id'], rec.get('episode_seed')))
        if 'STAGE-SUMMARY.json' not in sums:
            why.append('the stage seal lists no STAGE-SUMMARY.json')
        elif common.read_json(os.path.join(state, 'STAGE-SUMMARY.json')).get('plan_sha256') != rec.get('plan_sha256'):
            why.append('the sealed STAGE-SUMMARY.json executed another plan')
    except (OSError, ValueError, AttributeError) as e:
        why.append('the run binding is unreadable: %s' % e)
    return why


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


def v2_observation(run_dir, episode_id, regime, identity=pathb.SCENARIO_IDENTITY, allowed_journals=()):
    """One MEASURED F02 E2 amplification observation from a sealed V2 factory-run stage, read-only; None when the fault was
    never applied (no journal, or no applied_at). RuleError when the evidence is missing, unsealed or incomplete."""
    state = os.path.join(run_dir, 'state')
    sums = _sealed(state)
    lrel, jrel = 'GUARD-LEDGER.jsonl', os.path.join('run', 'journal', episode_id, base.ACTUATOR + '.json')
    if lrel not in sums:
        raise base.RuleError('%s: the guard ledger is not in the stage seal' % state)
    chain = guard_chain_problems(state, episode_id, sums)
    if chain:
        raise base.RuleError('%s: %s' % (state, '; '.join(chain)))
    ticks, interval = base.ticks_from_ledger(os.path.join(state, lrel))
    breaching = sum(1 for x in ticks if x['breaching'])
    others = [n for n in glob.glob(os.path.join(state, 'run', 'journal', '*', '*.json'))
              if os.path.relpath(n, state) != jrel and os.path.relpath(n, state) not in allowed_journals]
    if others:
        raise base.RuleError('%s: journals other than %s: %s' % (state, jrel, [os.path.relpath(n, state) for n in others]))
    if jrel not in sums:
        if os.path.exists(os.path.join(state, jrel)):
            raise base.RuleError('%s: the fault journal is not in the stage seal' % state)
        return None, breaching
    j = common.read_json(os.path.join(state, jrel))
    if not j.get('applied_at'):
        return None, breaching
    if not j.get('removed_at'):
        raise base.RuleError('%s: the fault was applied and has no removed_at' % episode_id)
    a, r = base.parse_ts(j['applied_at']), base.parse_ts(j['removed_at'])
    pre = base._pre_window(ticks, a)
    if len(pre) < base.RULE['l2']['min_ticks']:
        raise base.RuleError('%s: %d RUNNING pre-injection ticks < %d' % (episode_id, len(pre), base.RULE['l2']['min_ticks']))
    B = statistics.median(x['internal'] for x in pre)
    tail = base.RULE['amplification']['removal_tail_ticks'] * interval
    fw = [x['internal'] for x in ticks if x['phase'] == 'RUNNING' and x['internal'] is not None and a <= x['t'] <= r + tail]
    if not fw or B <= 0:
        raise base.RuleError('%s: no fault-window tick or B <= 0' % episode_id)
    src = {'ledger': {'path': os.path.join(state, lrel), 'sha256': sums[lrel]},
           'journal': {'path': os.path.join(state, jrel), 'sha256': sums[jrel]}}
    tag = '%s %s (ledger %s, journal %s)' % (episode_id, identity, sums[lrel][:8], sums[jrel][:8])
    return {'id': episode_id, 'stage': 'E2', 'actuator': base.ACTUATOR, 'regime': regime, 'pre_ticks': len(pre), 'interval_s': interval,
            'applied_at': j['applied_at'], 'removed_at': j['removed_at'], 'scenario_identity': identity,
            'B': cb.num(B, 'MEASURED', 'median RUNNING internal_http_rps over [applied - 120 s, applied - 15 s], ' + tag),
            'fault_window_max_internal': max(fw),
            'amp': cb.num(max(fw) / B, 'MEASURED', 'fault-window max internal / B over [applied, removed + %g s], %s' % (tail, tag)),
            'ratios': {}, 'ratios_note': 'no signed V1 preflight prediction exists for a V2 episode; the rho floor table binds',
            'breaching_ticks': breaching, 'sources': src}, breaching


def _find_launch(store, episode_id, path):
    for p in ([path] if path else [PATH_B, PATH_A, PATH_DC1]):
        launches, closes, why = ledger(store, p)
        rec = next((r for r in launches if r['episode_id'] == episode_id), None)
        if rec is not None:
            return p, launches, closes, why, rec
    return path or PATH_B, [], {}, [], None


def close(store, approved_root, episode_id, run_dir, path=None):
    """Record the outcome of the open lane launch for episode_id from its sealed evidence (write-once CLOSE-<seq>.json). The
    run dir and episode must be the LAUNCH record's (review-1 finding 4), or nothing is recorded (LaneRunRefused: the launch
    stays open, which blocks every further launch)."""
    path, launches, closes, why, rec = _find_launch(store, episode_id, path)
    if why:
        raise LaneRunRefused('lane ledger: %s' % '; '.join(why))
    if rec is None or episode_id in closes:
        raise LaneRunRefused('episode %s has no open lane launch' % episode_id)
    if os.path.realpath(run_dir) != rec.get('run_dir'):
        raise LaneRunRefused('run dir %s is not the run dir %s of lane launch %d (episode %s): nothing is recorded' % (
            os.path.realpath(run_dir), rec.get('run_dir'), rec['seq'], episode_id))
    if path == PATH_DC1:
        out = _close_dc1(store, approved_root, rec, run_dir)
        c = common.stamp(dict(out, schema=CLOSE_SCHEMA, lane_id='DC-1v2', control_sha256=patha.DC1_CONTRACT_SHA256, path=path,
                              seq=rec['seq'], phase=rec['phase'], episode_id=episode_id, run_dir=rec['run_dir'],
                              closed_at=common.utcnow()))
        with _ledger_lock(store, path):
            try:
                common.write_once(os.path.join(_dir(store, path), 'CLOSE-%02d.json' % rec['seq']), c)
            except FileExistsError:
                raise LaneRunRefused('DC-1 v2 launch %d is already closed' % rec['seq'])
        return c
    out = {'outcome': None, 'observation': None, 'reasons': [], 'lane_status': None, 'void_record': None, 'gate': None}
    breaching = 0
    try:
        state = os.path.join(run_dir, 'state')
        bind = _binding_problems(state, run_dir, rec, _sealed(state))
        if bind:
            raise base.RuleError('; '.join(bind))
        tgt = common.read_json(os.path.join(run_dir, 'inputs', 'targets.json'))
        regime = ((tgt.get('episode') or {}).get('world') or {}).get('regime')
        obs, breaching = v2_observation(run_dir, episode_id, regime, _lane(path)['identity'])
        if obs is not None and path == PATH_A:
            g, gw = gate_evidence(run_dir, episode_id, compound=False, gate_sha256=rec.get('gate_sha256'))
            if gw:
                raise base.RuleError('the fault was applied without a verified gate: %s' % '; '.join(gw))
            out['gate'] = g
    except (base.RuleError, OSError, ValueError, KeyError, TypeError, AttributeError) as e:
        out.update(outcome=EVIDENCE_INCOMPLETE, reasons=[str(e)])
        obs = None
    if out['outcome'] is None and obs is None:
        out.update(outcome=GUARD_BREACH if breaching else NO_INJECTION,
                   reasons=['the fault was never applied%s' % (' and %d guard tick(s) breached' % breaching if breaching else '')])
    elif out['outcome'] is None:
        out['observation'] = obs
        try:
            if rec['phase'] == LANE:
                r = _record(store, approved_root, obs, path)
                out.update(outcome=VOID if r['void'] else RECORDED, void_record=r['void_record'], lane_status=r['state'])
            else:
                k, probs = constants(store, approved_root, path)
                if probs:
                    raise boot.LaneRefused('; '.join(probs))
                vc = base.void_check(obs, k)
                out.update(outcome=VOID if vc['void'] else RECORDED, reasons=vc['reasons'],
                           void_record=base.record_void(store, obs, k) if vc['void'] else None)
        except (boot.LaneRefused, base.RuleError) as e:
            out.update(outcome=EVIDENCE_INCOMPLETE, reasons=[str(e)])
    ln = _lane(path)
    c = common.stamp(dict(out, schema=CLOSE_SCHEMA, lane_id=ln['lane_id'], control_sha256=ln['control_sha256'], path=path,
                          seq=rec['seq'], phase=rec['phase'], episode_id=episode_id, run_dir=rec['run_dir'],
                          closed_at=common.utcnow()))
    with _ledger_lock(store, path):
        try:
            common.write_once(os.path.join(_dir(store, path), 'CLOSE-%02d.json' % rec['seq']), c)
        except FileExistsError:
            raise LaneRunRefused('lane launch %d is already closed' % rec['seq'])
    return c


def status(store, approved_root, cluster_uid=None, path=PATH_B):
    """Read-only report: activation, lane state, launches, closes and whether the next launch is allowed."""
    act = activation(approved_root, path=path)
    ln = _lane(path)
    launches, closes, why = ledger(store, path) if store else ([], {}, [])
    phase, lp = launch_problems(store, approved_root, cluster_uid, path) if not act else (None, act)
    credit = ('never F02 family coverage: %s is a distinct contract (non_comparable_with %s)' % (
        pathb.SCENARIO_IDENTITY, list(pathb.NON_COMPARABLE_WITH)) if path == PATH_B else
        'F02 family coverage only with a verified gate on a gate release (gate_evidence); never pooled with %s' % (
            list(patha.NON_COMPARABLE_WITH)))
    return {'lane_id': ln['lane_id'], 'control_sha256': ln['control_sha256'], 'path': path, 'active': not act,
            'activation_problems': act, 'lane': lane_status(store, approved_root, path) if store else None,
            'launches': [{k: r.get(k) for k in ('seq', 'phase', 'episode_id', 'screen_basis')} for r in launches],
            'closes': {e: c.get('outcome') for e, c in closes.items()}, 'ledger_problems': why,
            'next_launch': {'phase': phase, 'allowed': not lp, 'problems': lp}, 'credit': credit}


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
