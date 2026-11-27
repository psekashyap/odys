"""F02-MTA-1: the refuse-only two-layer F02 (F-SERVICE-LATENCY) traffic screen for V2 (F02-V2-RESOLUTION.PROPOSED.md, section 3).

INERT until ~/day9-ops/factory-v2/approved/LIFT-F02-MTA-1.json verifies (rules/lift.py). Without it the F02 traffic-risk hold
(AUTONOMY-AUDIT df78d0e8 :101; FINAL-TARGET-140 af6da589; V2-APPROVAL-DECISION-1 A8) stands and admission reports
AUTHORIZATION_REQUIRED. Nothing here raises a guard ceiling, lowers stress or touches Q01 / DQ / acceptance: it can only refuse.

Every constant is world-derived from the experiment contract inputs (`derive`), each number carrying provenance
(MEASURED / V1_REFERENCE / ESTIMATE / DECLARED, contract_builder.PROVENANCES):
  ceilings  guard v4 (contract_builder.GUARD_V4_CEILINGS) or a contract's LOWER value; a value above guard v4 is refused.
  stress    the contract's stress, never below the registered 1.25.
  A         amplification bound = max over the MEASURED evidence on the world's regime (>= 5 observations) of
            amp = max internal_http_rps over RUNNING guard ticks in [applied_at, removed_at + 2 guard intervals] / B,
            rounded UP to 0.001, and never below the raise-only floor of the rule (the sealed V1 maximum 6.43, V1_REFERENCE).
            Evidence from another regime refuses (no transfer).
  rho       per stage and guard metric: max(1, the raise-only P3-D10 rho V2 r2 cell (f2e7ee21), the evidence's measured guard
            maximum / signed prediction for E2, rounded UP to 0.001).
Layers:
  L1 pre-sign   for every planned stage k (E1, GATE_A, E2) and guard metric m with a prediction:
                predicted(k, m) x stress x max(1, rho(k, m)) < ceiling(m); otherwise CANNOT_MEET (E2 internal: predicted < cap =
                ceiling / (stress x rho)). A plan with no E2 internal prediction refuses (fail closed).
  L2 in-episode before injection (inside the FO-1 baseline >= 2 min): B = median guard internal_http_rps of the RUNNING ticks in
                [t_inject - 120 s, t_inject - 15 s], >= 6 fresh ticks (newest within 30 s of the window end, no gap > 30 s,
                no breaching tick, decided at or before t_inject). ADMIT iff B x A x stress < ceiling(internal). Missing or stale
                telemetry refuses. A refusal means no injection: the slot ends TRAFFIC_ADMISSION_REFUSED (no dataset row, no HALT;
                the seed is consumed and disclosed).
  void          any V2 F02 E2 with amp > A or any breaching guard tick re-imposes the hold automatically (`record_void`).
V1 values (the dossier's 6.43, 37.32 rps, 85.41 rps and the 5-case table) are carried as labelled references only (V1_REFERENCE);
the decision path uses the derived constants.

CLI (offline, read-only except --out / a scratch store):
  python3 -I -B ops/factory/v2/rules/f02_mta1.py rule
  python3 -I -B ops/factory/v2/rules/f02_mta1.py evidence --stage <E2 stage dir> --preflight <preflight.json> --case <id> --regime <r>
  python3 -I -B ops/factory/v2/rules/f02_mta1.py retro                         (the 5 sealed V1 F02 cases; read-only)
  python3 -I -B ops/factory/v2/rules/f02_mta1.py l1 --inputs <inputs.json> --prediction <preflight.json | traffic_budget.json>
  python3 -I -B ops/factory/v2/rules/f02_mta1.py l2 --inputs <inputs.json> --ledger <GUARD-LEDGER.jsonl> --t-inject <RFC3339> [--now <RFC3339>]


MINOR-8 lead ruling (review gen-c ea36232): the V1_REFERENCE safety floors here (a_floor 6.43, the stress floor, the rho
floor table) are an ADMISSION SAFETY SCREEN only, pending operator adoption (CAMP-V2-2 list): they never set, floor or veto an
acceptance value; their refusing F02 on non-regime worlds is a safety-screen outcome, recorded as such.
"""
import datetime
import glob
import json
import math
import os
import re
import statistics
import sys

if __package__ in (None, ''):   # run as a script: python3 -I -B ops/factory/v2/rules/f02_mta1.py ...
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
    import v2.rules  # noqa: F401
    __package__ = 'v2.rules'

from .. import common, contract_builder as cb
from . import lift

RULE_ID = 'F02-MTA-1'
LIFT_ID = 'F02-MTA-1'
FAMILY = 'F02'
ACTUATOR = 'F-SERVICE-LATENCY'
HERE = os.path.dirname(os.path.abspath(__file__))
FACTORY = os.path.dirname(os.path.dirname(HERE))
RHO_PATH = os.path.join(FACTORY, 'records', 'p3_d10_rho.V2R2.json')
RHO_SHA256 = 'f2e7ee2136a0103b2613bb135ef21a67d0016452de215602f7e0f23e1ecdcd30'
DOSSIER = os.path.join(lift.V2_ROOT, 'proposals', 'F02-V2-RESOLUTION.PROPOSED.md')
METRIC_FIELDS = {'internal': ('metrics', 'internal_http_rps'), 'cumulative': ('metrics', 'cumulative_http_requests'),
                 'trace': ('trace', 'retained'), 'retry': ('metrics', 'retry_rps'), 'ingress': ('metrics', 'ingress_rps'),
                 'queue': ('metrics', 'queue_depth_max')}

RULE = {
    'rule_id': RULE_ID, 'family': FAMILY, 'actuator': ACTUATOR, 'version': 1,
    'nature': 'refuse-only two-layer traffic screen (pre-sign L1, in-episode pre-injection L2); never raises a guard ceiling; '
              'guard, stress, Q01, DQ and acceptance are unchanged',
    'ceilings': 'guard v4 (contract_builder.GUARD_V4_CEILINGS); a contract may only lower a ceiling, a higher value is refused',
    'stress_floor': {'value': 1.25, 'provenance': 'V1_REFERENCE', 'source': 'P3-D10 stress (records/p3_d10_rho.V2R2.json stress)'},
    'amplification': {
        'definition': 'max guard internal_http_rps over RUNNING ticks in [applied_at, removed_at + removal_tail_ticks x interval_s] '
                      'divided by B (median RUNNING internal_http_rps over [applied_at - 120 s, applied_at - 15 s])',
        'removal_tail_ticks': 2,
        'A': 'max(a_floor, max amp over the MEASURED evidence on the world regime), rounded up to 0.001; only ever raised',
        'a_floor': {'value': 6.43, 'provenance': 'V1_REFERENCE',
                    'source': 'sealed maximum amp of the 5 V1 F02 E2 stages (lr-d2-p58 6.429, guard ledger 61f0ddc9), dossier section 3'},
        'min_evidence_n': 5,
        'regime': 'only evidence measured on the world regime counts; fewer than min_evidence_n refuses (no transfer)'},
    'l1': {'text': 'for every planned stage k (E1, GATE_A, E2) and guard metric m with a prediction: predicted(k, m) x stress x '
                   'max(1, rho(k, m)) < ceiling(m); otherwise CANNOT_MEET; no E2 internal prediction refuses',
           'rho_floor_table': {'path': 'ops/factory/records/p3_d10_rho.V2R2.json', 'sha256': RHO_SHA256,
                               'cells': 'rho.E1, rho.GATE_A (absent: 1), rho.E2_by_actuator.F-SERVICE-LATENCY, default 1'},
           'rho_derivation': 'rho(E2, m) = max(1, floor cell, max over the evidence of measured guard max / signed prediction, '
                             'rounded up to 0.001); E1 / GATE_A: the floor cell'},
    'l2': {'window_s': [-120.0, -15.0], 'min_ticks': 6, 'max_tick_gap_s': 30.0, 'max_decision_age_s': 45.0,
           'statistic': 'median guard internal_http_rps of the RUNNING ticks in the window',
           'admit': 'B x A x stress < ceiling(internal)',
           'refuse': 'fewer than min_ticks, a gap > max_tick_gap_s (window edges included), a breaching tick, a decision after '
                     't_inject or older than max_decision_age_s since the newest tick',
           'refusal_outcome': 'TRAFFIC_ADMISSION_REFUSED: no injection, no dataset row, no HALT; the seed is consumed and disclosed'},
    'void': 'any V2 F02 E2 stage with amp > A or any breaching guard tick re-imposes the hold without further decision',
}
RULE_SHA256 = common.sha256_obj(RULE)

# Labelled V1 references (dossier section 2/3). Reported beside the derived values; never in the decision path.
V1_REFERENCE = {
    'provenance': 'V1_REFERENCE',
    'source': 'F02-V2-RESOLUTION.PROPOSED.md section 2 table and section 3 (recomputed from preflights and P000002 guard ledgers)',
    'A': 6.43, 'B_max_rps': 37.32, 'l1_e2_internal_cap_rps': 85.41, 'ceiling_internal': 300.0, 'stress': 1.25,
    'rho_e2_internal': 2.81, 'rho_e2_cumulative': 1.359, 'rho_e2_trace': 1.043, 'rho_e1_internal': 1.661,
    'cases': {'lr-case-p22': {'pred': 29.42, 'meas': 16.04, 'B': 13.52, 'amp': 1.02},
              'lr-case-p24': {'pred': 63.09, 'meas': 52.44, 'B': 27.88, 'amp': 1.88},
              'lr-d2-p10': {'pred': 61.62, 'meas': 33.24, 'B': 25.44, 'amp': 1.25},
              'lr-d2-p51': {'pred': 63.02, 'meas': 30.52, 'B': 28.52, 'amp': 1.04},
              'lr-d2-p58': {'pred': 33.50, 'meas': 94.12, 'B': 14.64, 'amp': 6.43}},
}
_LR = os.path.join(lift.H, 'day9-ops', 'nine-family-v1', 'LOCAL-RESEARCH-V1', 'approved')
_ROOTS = os.path.join(lift.H, 'day9-live-roots', 'LOCAL-RESEARCH-V1')
V1_CASES = {   # the 5 sealed V1 F02 cases (read-only); preflight / ledger sha prefixes per the dossier
    'lr-case-p22': (_LR + '/C12/preflight/GO-3A-P.lr-case-p22.preflight.json', '8c363f49', '912132a1'),
    'lr-case-p24': (_LR + '/M1/preflight/GO-2M.lr-case-p24.preflight.json', '54289dfc', '125f2d46'),
    'lr-d2-p10': (_LR + '/factory/FACTORY-PROD-PILOT-1/preflight/lr-d2-p10.preflight.json', '92725a29', 'f252ac66'),
    'lr-d2-p51': (_LR + '/factory/FACTORY-PV1-G2-PROD-1-C12/preflight/lr-d2-p51.preflight.json', '6842b157', '4fd927b9'),
    'lr-d2-p58': (_LR + '/factory/FACTORY-PV1-G2-PROD-1-C12/preflight/lr-d2-p58.preflight.json', '75dcc6ab', '61f0ddc9'),
}


class RuleError(ValueError):
    pass


def up3(x):
    """Round up to 0.001 (a derived bound only ever moves toward refusing)."""
    return math.ceil(x * 1000.0 - 1e-9) / 1000.0


def parse_ts(s):
    m = re.fullmatch(r'(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|\+00:00)', str(s))
    if not m:
        raise RuleError('not an RFC 3339 UTC instant: %r' % (s,))
    t = datetime.datetime.strptime(m.group(1), '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc).timestamp()
    return t + (int(m.group(2).ljust(9, '0')) / 1e9 if m.group(2) else 0.0)


def _metric(observed, metric):
    a, b = METRIC_FIELDS[metric]
    v = (observed.get(a) or {}).get(b)
    return float(v) if isinstance(v, (int, float)) and not isinstance(v, bool) else None


def ticks_from_ledger(path):
    """Guard ledger TICK rows -> [{'t', 'phase', 'internal', 'observed', 'breaching'}] and the guard interval_s."""
    ticks, interval = [], None
    with open(path) as f:
        for line in f:
            if not line.strip():
                continue
            e = json.loads(line)
            d = e.get('data') or {}
            if e.get('stage') == 'GUARD_STARTED':
                interval = d.get('interval_s')
            if e.get('stage') != 'TICK':
                continue
            o = d.get('observed') or {}
            ticks.append({'t': parse_ts(e['at']), 'phase': d.get('phase'), 'internal': _metric(o, 'internal'), 'observed': o,
                          'breaching': bool(d.get('breaching'))})
    return ticks, float(interval) if isinstance(interval, (int, float)) else 15.0


def _pre_window(ticks, t_inject):
    lo, hi = RULE['l2']['window_s']
    return [x for x in ticks if x['phase'] == 'RUNNING' and x['internal'] is not None and t_inject + lo <= x['t'] <= t_inject + hi]


def _fault_slot(prediction):
    slots = prediction.get('slots') if isinstance(prediction, dict) else None
    if slots is None and isinstance(prediction, dict) and isinstance(prediction.get('traffic_budget'), dict):
        slots = prediction['traffic_budget'].get('slots')
    if slots is None and isinstance(prediction, dict) and 'stages' in prediction:
        slots = [dict(prediction, episode_mode=prediction.get('episode_mode', 'CONTROLLED_FAULT'))]
    if not isinstance(slots, list):
        raise RuleError('the prediction has no traffic_budget slots')
    return slots


def stage_evidence(stage_dir, preflight_path, case_id, regime):
    """One MEASURED amplification observation from a sealed F02 E2 stage (read-only): B, amp, measured/predicted ratios, breaches."""
    jp = glob.glob(os.path.join(stage_dir, 'run', 'journal', '*', ACTUATOR + '.json'))
    if len(jp) != 1:
        raise RuleError('%s: %d %s journals (exactly one)' % (stage_dir, len(jp), ACTUATOR))
    j = common.read_json(jp[0])
    a, r = parse_ts(j['applied_at']), parse_ts(j['removed_at'])
    lp = os.path.join(stage_dir, 'state', 'GUARD-LEDGER.jsonl')
    ticks, interval = ticks_from_ledger(lp)
    pre = _pre_window(ticks, a)
    if len(pre) < RULE['l2']['min_ticks']:
        raise RuleError('%s: %d RUNNING pre-injection ticks < %d' % (case_id, len(pre), RULE['l2']['min_ticks']))
    B = statistics.median(x['internal'] for x in pre)
    tail = RULE['amplification']['removal_tail_ticks'] * interval
    fw = [x['internal'] for x in ticks if x['phase'] == 'RUNNING' and x['internal'] is not None and a <= x['t'] <= r + tail]
    if not fw or B <= 0:
        raise RuleError('%s: no fault-window tick or B <= 0' % case_id)
    pf = common.read_json(preflight_path)
    fault = [s for s in _fault_slot(pf) if s.get('episode_mode') == 'CONTROLLED_FAULT']
    if len(fault) != 1 or fault[0].get('family') not in (None, FAMILY):
        raise RuleError('%s: the preflight carries %d controlled-fault slots (family %r)' % (
            case_id, len(fault), fault[0].get('family') if fault else None))
    if fault[0].get('production_id') and fault[0]['production_id'] != os.path.basename(os.path.normpath(stage_dir)):
        raise RuleError('%s: preflight slot %s is not stage %s' % (case_id, fault[0]['production_id'], stage_dir))
    e2 = (fault[0].get('stages') or {}).get('E2') or {}
    running = [x for x in ticks if x['phase'] == 'RUNNING']
    src = {'ledger': lift.ref(lp), 'journal': lift.ref(jp[0]), 'preflight': lift.ref(preflight_path)}
    tag = '%s E2 (ledger %s, preflight %s)' % (case_id, src['ledger']['sha256'][:8], src['preflight']['sha256'][:8])
    ratios, maxima = {}, {}
    for m in METRIC_FIELDS:
        vals = [v for v in (_metric(x['observed'], m) for x in running) if v is not None]
        pred = (e2.get(m) or {}).get('predicted')
        maxima[m] = max(vals) if vals else None
        if vals and isinstance(pred, (int, float)) and pred > 0:
            ratios[m] = cb.num(max(vals) / pred, 'MEASURED', 'guard max %s / signed E2 prediction, %s' % (m, tag))
    amp = max(fw) / B
    return {'id': case_id, 'stage': 'E2', 'actuator': ACTUATOR, 'regime': regime, 'pre_ticks': len(pre), 'interval_s': interval,
            'applied_at': j['applied_at'], 'removed_at': j['removed_at'],
            'B': cb.num(B, 'MEASURED', 'median RUNNING internal_http_rps over [applied - 120 s, applied - 15 s], ' + tag),
            'fault_window_max_internal': max(fw),
            'amp': cb.num(amp, 'MEASURED', 'fault-window max internal / B over [applied, removed + %g s], %s' % (tail, tag)),
            'measured_max': maxima, 'predicted_e2': {m: (e2.get(m) or {}).get('predicted') for m in METRIC_FIELDS},
            'ratios': ratios, 'breaching_ticks': sum(1 for x in ticks if x['breaching']), 'sources': src}


def v1_evidence(roots=_ROOTS, cases=None):
    """The 5 sealed V1 F02 observations (small_sparse), read-only."""
    out = []
    for c, (pf, _, _) in sorted((cases or V1_CASES).items()):
        out.append(stage_evidence(os.path.join(roots, c, 'episodes', 'P000002'), pf, c, 'small_sparse'))
    return out


def _numv(x, what, problems):
    try:
        return cb._v(x, what)
    except cb.ContractError as e:
        problems.append(str(e))
        return None


def load_rho(path=RHO_PATH):
    if not os.path.isfile(path) or common.sha256_file(path) != RHO_SHA256:
        raise RuleError('the rho floor table %s is not the pinned P3-D10 rho V2 r2 %s' % (path, RHO_SHA256[:12]))
    return common.read_json(path)


def derive(inputs):
    """World-derived constants from the experiment-contract inputs. (constants, problems); problems != [] refuses."""
    inputs = inputs or {}
    p = []
    ceil = {}
    for m, v4 in cb.GUARD_V4_CEILINGS.items():
        c = (inputs.get('ceilings') or {}).get(m) or cb.num(v4, 'V1_REFERENCE', 'guard v4 ceiling (SAFETY_CEILING, bdaf7c99)')
        v = _numv(c, 'ceilings.' + m, p)
        if v is not None and v > v4 + 1e-9:
            p.append('ceilings.%s %.6g exceeds the guard v4 ceiling %.6g: F02-MTA-1 never raises a guard ceiling' % (m, v, v4))
        ceil[m] = dict(c, value=min(v, v4) if v is not None else v4)
    st = inputs.get('stress') or RULE['stress_floor']
    sv = _numv(st, 'stress', p)
    if sv is not None and sv < RULE['stress_floor']['value'] - 1e-12:
        p.append('stress %.4g is below the registered %.4g (stress is unchanged; never lowered)' % (sv, RULE['stress_floor']['value']))
    regime = inputs.get('regime')
    if not regime:
        p.append('the world regime is required (amplification evidence is regime-specific)')
    ev = inputs.get('evidence') or []
    use, other = [], []
    for o in ev:
        if not isinstance(o, dict) or o.get('actuator') != ACTUATOR or not isinstance(o.get('amp'), dict):
            p.append('evidence %r is not an %s amplification observation' % ((o or {}).get('id') if isinstance(o, dict) else o, ACTUATOR))
            continue
        if o['amp'].get('provenance') != 'MEASURED':
            p.append('evidence %s amp has provenance %r (MEASURED is required)' % (o.get('id'), o['amp'].get('provenance')))
            continue
        (use if o.get('regime') == regime else other).append(o)
    nmin = RULE['amplification']['min_evidence_n']
    if len(use) < nmin:
        p.append('amplification evidence on regime %r: n = %d < %d (%d observation(s) on other regimes are not transferred)' % (
            regime, len(use), nmin, len(other)))
    amps = [(_numv(o['amp'], o.get('id', '?') + '.amp', p), o['id']) for o in use]
    amps = [(v, i) for v, i in amps if v is not None]
    floor = RULE['amplification']['a_floor']
    a_meas = up3(max(v for v, _ in amps)) if amps else None
    arg = max(amps)[1] if amps else None
    if a_meas is not None and a_meas > floor['value']:
        A = cb.num(a_meas, 'MEASURED', 'max amp over %d %s observations (argmax %s), rounded up to 0.001' % (len(amps), regime, arg))
    else:
        A = dict(floor, note='raise-only floor binds (measured max %s)' % a_meas)
    try:
        table = load_rho(inputs.get('rho_table') or RHO_PATH)
    except (RuleError, OSError, ValueError) as e:
        p.append(str(e))
        table = None
    rho = {'E1': {}, 'GATE_A': {}, 'E2': {}}
    if table:
        r = table['rho']
        src = 'P3-D10 rho V2 r2 %s' % RHO_SHA256[:8]
        for stage, cells in (('E1', r.get('E1') or {}), ('GATE_A', r.get('GATE_A') or {}),
                             ('E2', (r.get('E2_by_actuator') or {}).get(ACTUATOR) or {})):
            for m, v in cells.items():
                rho[stage][m] = cb.num(float(v), 'V1_REFERENCE', '%s %s.%s (raise-only floor)' % (src, stage, m))
        for m in METRIC_FIELDS:
            obs = [(cb._v(o['ratios'][m], 'ratio'), o['id']) for o in use if m in (o.get('ratios') or {})]
            if obs:
                v, i = max(obs)
                v = up3(v)
                if v > rho['E2'].get(m, {'value': 1.0})['value']:
                    rho['E2'][m] = cb.num(v, 'MEASURED', 'max measured guard %s / signed E2 prediction over %d %s observations '
                                                         '(argmax %s), rounded up to 0.001' % (m, len(obs), regime, i))
    k = {'A': A, 'stress': dict(st, value=sv), 'ceilings': ceil, 'rho': rho, 'regime': regime,
         'evidence_n': len(use), 'evidence_ids': sorted(o['id'] for o in use), 'rule_sha256': RULE_SHA256}
    if not p and A.get('value') and sv:
        k['B_max_rps'] = ceil['internal']['value'] / (A['value'] * sv)
        k['l1_e2_internal_cap_rps'] = ceil['internal']['value'] / (sv * max(1.0, rho['E2'].get('internal', {'value': 1.0})['value']))
    return k, p


def screen_l1(prediction, constants):
    """L1 pre-sign on the plan's traffic prediction (a preflight / traffic_budget, or one slot {'stages': ...})."""
    out = {'layer': 'L1', 'rule_id': RULE_ID, 'rule_sha256': RULE_SHA256, 'verdict': 'CANNOT_MEET', 'checks': [], 'reasons': []}
    try:
        slots = _fault_slot(prediction)
    except RuleError as e:
        out['reasons'].append('%s (fail closed)' % e)
        return out
    stress = constants['stress']['value']
    e2_internal = False
    for s in slots:
        for stage, ms in sorted((s.get('stages') or {}).items()):
            for m, v in sorted((ms or {}).items()):
                if m not in constants['ceilings'] or not isinstance(v, dict):
                    continue
                pred = v.get('predicted')
                if isinstance(pred, bool) or not isinstance(pred, (int, float)) or not math.isfinite(pred):
                    out['reasons'].append('%s %s %s: prediction %r is not a number (fail closed)' % (s.get('production_id'), stage, m, pred))
                    continue
                cell = constants['rho'].get(stage, {}).get(m)
                r = max(1.0, cell['value']) if cell else 1.0
                ceil = constants['ceilings'][m]['value']
                stressed = pred * stress * r
                ok = stressed < ceil
                e2_internal = e2_internal or (stage == 'E2' and m == 'internal' and s.get('episode_mode') == 'CONTROLLED_FAULT')
                out['checks'].append({'slot': s.get('production_id'), 'stage': stage, 'metric': m, 'predicted': pred, 'rho': r,
                                      'rho_provenance': cell['provenance'] if cell else 'DEFAULT_1', 'stressed': stressed,
                                      'ceiling': ceil, 'fraction': stressed / ceil, 'ok': ok, 'cap': ceil / (stress * r)})
                if not ok:
                    out['reasons'].append('%s %s %s: predicted %.4g x stress %.4g x rho %.4g = %.4g >= ceiling %.6g (CANNOT_MEET)' % (
                        s.get('production_id'), stage, m, pred, stress, r, stressed, ceil))
    if not e2_internal:
        out['reasons'].append('the plan carries no CONTROLLED_FAULT E2 internal prediction (fail closed)')
    if out['checks']:
        out['binding'] = max(out['checks'], key=lambda c: c['fraction'])
    if not out['reasons']:
        out['verdict'] = 'PASS'
    return out


def screen_l2(ticks, t_inject, now, constants):
    """L2 in-episode measured-traffic admission before injection. ticks: ticks_from_ledger rows (t in epoch seconds)."""
    L = RULE['l2']
    out = {'layer': 'L2', 'rule_id': RULE_ID, 'rule_sha256': RULE_SHA256, 'verdict': 'TRAFFIC_ADMISSION_REFUSED', 'reasons': [],
           'outcome_on_refusal': L['refusal_outcome'], 't_inject': t_inject, 'decided_at': now}
    if now is None or t_inject is None or now > t_inject:
        out['reasons'].append('the decision (%r) is not at or before the injection instant (%r): L2 runs before injection only' % (now, t_inject))
        return out
    lo, hi = t_inject + L['window_s'][0], t_inject + L['window_s'][1]
    win = sorted(_pre_window(ticks, t_inject), key=lambda x: x['t'])
    out['window'] = [lo, hi]
    out['ticks'] = len(win)
    if len(win) < L['min_ticks']:
        out['reasons'].append('missing telemetry: %d RUNNING guard ticks in the pre-injection window < %d' % (len(win), L['min_ticks']))
        return out
    edges = [lo] + [x['t'] for x in win] + [hi]
    gap = max(b - a for a, b in zip(edges, edges[1:]))
    if gap > L['max_tick_gap_s'] + 1e-9:
        out['reasons'].append('stale telemetry: a %.1f s gap > %.0f s in the pre-injection window' % (gap, L['max_tick_gap_s']))
    if now < win[-1]['t'] or now - win[-1]['t'] > L['max_decision_age_s'] + 1e-9:
        out['reasons'].append('stale telemetry: the newest tick is %.1f s before the decision (allowed [0, %.0f] s)' % (
            now - win[-1]['t'], L['max_decision_age_s']))
    br = [x['t'] for x in ticks if x['breaching'] and lo <= x['t'] <= max(hi, now)]
    if br:
        out['reasons'].append('%d breaching guard tick(s) before injection' % len(br))
    B = statistics.median(x['internal'] for x in win)
    A, stress, ceil = constants['A']['value'], constants['stress']['value'], constants['ceilings']['internal']['value']
    bound = B * A * stress
    out.update(B=B, A=A, stress=stress, ceiling=ceil, bound=bound, fraction=bound / ceil, B_max=ceil / (A * stress))
    if not bound < ceil:
        out['reasons'].append('B %.4g x A %.4g x stress %.4g = %.4g >= ceiling %.6g (B_max %.4g rps)' % (B, A, stress, bound, ceil, out['B_max']))
    if not out['reasons']:
        out['verdict'] = 'ADMIT'
    return out


def void_check(observation, constants):
    """A sealed V2 F02 E2 observation (stage_evidence) against the rule: VOID when amp > A or any guard tick breached."""
    why = []
    amp = cb._v(observation['amp'], 'amp')
    if amp > constants['A']['value'] + 1e-12:
        why.append('%s: amp %.4f > A %.4f' % (observation['id'], amp, constants['A']['value']))
    if observation.get('breaching_ticks'):
        why.append('%s: %d breaching guard tick(s)' % (observation['id'], observation['breaching_ticks']))
    return {'void': bool(why), 'reasons': why}


def _void_dir(store):
    return os.path.join(store or lift.V2_ROOT, 'registry', 'f02-mta1')


def record_void(store, observation, constants):
    """Write-once VOID record (the hold returns automatically). Returns the path, or None when the observation does not void."""
    vc = void_check(observation, constants)
    if not vc['void']:
        return None
    d = _void_dir(store)
    if any(lift.under(d, p) for p in lift.PROTECTED):
        raise RuleError('refusing to write under a protected V1 root')
    os.makedirs(d, exist_ok=True)
    rec = common.stamp({'schema': common.schema('f02-mta1-void'), 'rule_id': RULE_ID, 'rule_sha256': RULE_SHA256,
                        'observation': observation, 'A': constants['A'], 'reasons': vc['reasons'], 'at': common.utcnow(),
                        'effect': 'the F02 V2 traffic hold is re-imposed without further decision'})
    path = os.path.join(d, 'VOID-%s.json' % re.sub(r'[^A-Za-z0-9._-]', '_', observation['id'])[:80])
    common.write_once(path, rec)
    return path


def voids(store):
    d = _void_dir(store)
    out = []
    for n in sorted(os.listdir(d)) if os.path.isdir(d) else ():
        if n.startswith('VOID-') and n.endswith('.json'):
            out.append(os.path.join(d, n))
    return out


def adoption(approved_root=None):
    return lift.verify(approved_root or lift.V2_APPROVED, LIFT_ID, FAMILY, RULE_ID, RULE_SHA256, os.path.abspath(__file__))


HOLD_TEXT = ('F02 traffic-risk hold (AUTONOMY-AUDIT df78d0e8 :101; FINAL-TARGET-140 af6da589 item 6; V2-APPROVAL-DECISION-1 A8) '
             'stands for V2: rule %s is inert' % RULE_ID)


def admission_causes(step, inputs, store=None, approved_root=None):
    """[(class, check, detail)] for an F02 step once the lift verifies (admission.check_held_family calls this)."""
    sid = step.get('step_id', '?')
    vs = voids(store)
    if vs:
        return [('AUTHORIZATION_REQUIRED', sid + '.F02-MTA-1.void', 'the F02 hold is re-imposed by %d void record(s) %s; a new '
                 'operator decision is required' % (len(vs), [os.path.basename(v) for v in vs]))]
    if not isinstance(inputs, dict) or 'prediction' not in inputs:
        return [('INADMISSIBLE', sid + '.F02-MTA-1.inputs', 'F02-MTA-1 needs the contract inputs (regime, MEASURED amplification '
                 'evidence, ceilings, stress) and the plan traffic prediction (fail closed)')]
    out = []
    k, probs = derive(inputs)
    for x in probs:
        out.append(('INADMISSIBLE', sid + '.F02-MTA-1.derive', x))
    if not probs:
        l1 = screen_l1(inputs['prediction'], k)
        for x in l1['reasons']:
            out.append(('INADMISSIBLE', sid + '.F02-MTA-1.L1', 'CANNOT_MEET: ' + x))
    hook = inputs.get('l2_pre_injection_hook') or {}
    if hook.get('available') is not True:
        out.append(('CAPABILITY_MISSING', sid + '.F02-MTA-1.L2', 'L2 (B x A x stress < ceiling before injection) binds, and the '
                    'executor declares no pre-injection admission hook that runs f02_mta1.pre_injection'))
    return out


def pre_injection(approved_root, store, inputs, ledger_path, t_inject, now):
    """The binding L2 gate an executor calls before actuation: refuses unless the lift verifies, no void exists and L2 admits."""
    _, lp = adoption(approved_root)
    if lp:
        return {'verdict': 'TRAFFIC_ADMISSION_REFUSED', 'reasons': ['AUTHORIZATION_REQUIRED: ' + x for x in lp]}
    if voids(store):
        return {'verdict': 'TRAFFIC_ADMISSION_REFUSED', 'reasons': ['AUTHORIZATION_REQUIRED: the F02 hold is re-imposed by a void']}
    k, probs = derive(inputs)
    if probs:
        return {'verdict': 'TRAFFIC_ADMISSION_REFUSED', 'reasons': probs}
    try:
        ticks, _ = ticks_from_ledger(ledger_path)
    except (OSError, ValueError, RuleError) as e:
        return {'verdict': 'TRAFFIC_ADMISSION_REFUSED', 'reasons': ['missing telemetry: %s' % e]}
    return screen_l2(ticks, t_inject, now, k)


def retro(roots=_ROOTS):
    """The dossier retrospective, recomputed from the sealed V1 evidence: L1 / L2 / void per case under the derived constants."""
    ev = v1_evidence(roots)
    k, probs = derive({'regime': 'small_sparse', 'evidence': ev})
    rows = []
    for o in ev:
        pf = common.read_json(V1_CASES[o['id']][0])
        l1 = screen_l1(pf, k)
        ticks, _ = ticks_from_ledger(o['sources']['ledger']['path'])
        t = parse_ts(o['applied_at'])
        l2 = screen_l2(ticks, t, t, k)
        e2i = next(c for c in l1['checks'] if c['stage'] == 'E2' and c['metric'] == 'internal')
        rows.append({'case': o['id'], 'pred': o['predicted_e2']['internal'], 'meas': o['measured_max']['internal'],
                     'm_over_p': o['measured_max']['internal'] / o['predicted_e2']['internal'], 'B': o['B']['value'],
                     'amp': o['amp']['value'], 'l1': l1['verdict'], 'l1_e2_internal_fraction': e2i['fraction'],
                     'l1_binding_fraction': l1['binding']['fraction'], 'l2': l2['verdict'], 'l2_fraction': l2.get('fraction'),
                     'l2_bound': l2.get('bound'), 'void_if_v2': void_check(o, k)['void'],
                     'preflight_sha256': o['sources']['preflight']['sha256'], 'ledger_sha256': o['sources']['ledger']['sha256']})
    return {'rule_id': RULE_ID, 'rule_sha256': RULE_SHA256, 'constants': k, 'problems': probs, 'cases': rows,
            'v1_reference': V1_REFERENCE}


def _args(a, names):
    opts, i = {}, 0
    while i < len(a):
        if a[i] in names and i + 1 < len(a):
            opts[a[i]] = a[i + 1]
            i += 2
        else:
            raise SystemExit('unknown or incomplete argument %r\n%s' % (a[i], __doc__))
    return opts


def main(argv):
    if not argv:
        print(__doc__)
        return 2
    cmd, rest = argv[0], argv[1:]
    _, lp = adoption()
    binding = {'binding': not lp, 'lift_problems': lp}
    if cmd == 'rule':
        doc = {'rule': RULE, 'rule_sha256': RULE_SHA256, 'v1_reference': V1_REFERENCE}
    elif cmd == 'evidence':
        o = _args(rest, ('--stage', '--preflight', '--case', '--regime'))
        doc = stage_evidence(o['--stage'], o['--preflight'], o['--case'], o['--regime'])
    elif cmd == 'retro':
        doc = retro()
    elif cmd == 'l1':
        o = _args(rest, ('--inputs', '--prediction'))
        k, probs = derive(common.read_json(o['--inputs']))
        doc = {'constants': k, 'problems': probs, 'result': None if probs else screen_l1(common.read_json(o['--prediction']), k)}
    elif cmd == 'l2':
        o = _args(rest, ('--inputs', '--ledger', '--t-inject', '--now'))
        k, probs = derive(common.read_json(o['--inputs']))
        t = parse_ts(o['--t-inject'])
        doc = {'constants': k, 'problems': probs,
               'result': None if probs else screen_l2(ticks_from_ledger(o['--ledger'])[0], t, parse_ts(o.get('--now') or o['--t-inject']), k)}
    else:
        print(__doc__)
        return 2
    doc = dict(doc, **binding) if isinstance(doc, dict) else doc
    print(json.dumps(doc, indent=1, sort_keys=True, default=str))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
