"""LOCAL-RESEARCH-V1 traffic-budget compatibility of a planned case (M-1), stdlib only.

evaluate(plan, factors, step) -> {'verdict', 'slots': [...], 'reasons'} for an lr-plan output, a TRAFFIC-FACTORS.json and the
step (d9-gatea: the CONTROLLED_FAULT slots' Gate-A only; d9-run: E1 for HEALTHY slots, the in-slot Gate-A and E2 for
CONTROLLED_FAULT slots). For every stage a slot runs, with
  lambda = the planned front-door rate (steady target; burst: the highest 30 s window) and
  L      = lambda x sum(HTTPMultiplicity) = the planned namespace HTTP rate (worldgen.EvaluateWorldRequestAmplification, the
           generator's own runtime model; validated against the guard's measured internal / ingress ratio),
the predicted worst values of the frozen guard v4 RUNNING ceilings (guard_v4_def010.py:311-345, guardbridge.Ceilings) are
  ingress   = max(lambda x ingress_burst, lambda + INGRESS_QUANTUM)   vs ingress_rps_max 3.0
  internal  = L x internal                                          vs internal_http_rps_max 300
  retry     = L x retry_per_load                                    vs downstream_retry_rps_max 30
  cumulative= L x cumulative_s                                      vs cumulative_http_requests_max 120000
(factors per family and stage kind, measured maxima x 1.2, lr_traffic_factors.py) and each must be <= MARGIN x ceiling.
A fault slot must also keep the frozen selector's validity floor (target_expected_rps >= 1.0, ControlledFaultMinTargetRPS).

v2 (M-1 review F-1..F-3), stricter:
  internal  = max(L x internal, L + internal_increment_abs)   GATE_A only: qualification probe load is roughly absolute
  retry     = max(L x retry_per_load, retry_increment_abs)   GATE_A only; E1/E2 stay proportional (no probe; their measured
              increments are fault-proportional and come from high-load worlds). v2.1 corrects a v2 defect that applied the
              absolute increments to E2 too (every small world was then refused by an all-family default increment).
  trace     = L x cumulative_s x spans_per_request            vs trace_max_spans x trace_retained_fraction_max = 320000
  queue     = max(queue_depth_max, planned backlog of the target queue in the fault window) for queue families
                                                              vs queue_depth_max 500
  floor     = target_expected_rps >= MIN_TARGET_RPS_PLANNED = 1.15: the 1.0 floor is re-checked on the measured
              pre-injection rate, which differed from plan by up to ~12 % at low rates (lr-gatea-03 front door 0.823 planned,
              0.80-0.93 measured), so a planned 15 % margin is required.
"""
import json, sys

CEILINGS = {'ingress': 3.0, 'internal': 300.0, 'retry': 30.0, 'cumulative': 120000.0, 'trace': 320000.0, 'queue': 500.0}
MARGIN = 0.9            # each ceiling keeps 10 % headroom beyond the (already 1.2x) worst-case prediction
INGRESS_QUANTUM = 0.15  # > the largest absolute 30 s-window excess measured at low rates (0.133 rps)
MIN_TARGET_RPS = 1.0    # factory.ControlledFaultMinTargetRPS (frozen selector floor), re-asserted
MIN_TARGET_RPS_PLANNED = 1.15  # planned margin over the runtime floor (v2, M-1 review F-1)
FAULT_ACTIVE_S = 240.0  # authority contracts.fault_active_seconds
QUEUE_FAMILIES = {'KAFKA_CONSUMER_SLOWDOWN', 'RABBIT_CONSUMER_SLOWDOWN'}
FAMILY_CODE = {'POD_CRASH_RESTART': 'F01', 'LATENCY_DEGRADATION': 'F02', 'SERVICE_ERROR': 'F03', 'DB_LOCK_CONTENTION': 'F04',
               'REDIS_SLOW': 'F05', 'BAD_DEPLOY': 'F06', 'KAFKA_CONSUMER_SLOWDOWN': 'F07', 'RABBIT_CONSUMER_SLOWDOWN': 'F08',
               'MINIO_LATENCY': 'F09'}


def front_door_rps(slot):
    base, peak = slot['target_milli_rps'] / 1000.0, (slot.get('target_peak_milli_rps') or 0) / 1000.0
    return base + (peak - base) * 5.0 / 30.0 if peak > base else base


def stages(slot, step):
    if slot['episode_mode'] == 'HEALTHY':
        return ['E1'] if step == 'd9-run' else []
    return ['GATE_A', 'E2'] if step == 'd9-run' else ['GATE_A']


def evaluate(plan, factors, step):
    if step not in ('d9-gatea', 'd9-run'):
        raise ValueError('step %r' % step)
    out, why = [], []
    for s in plan['slots']:
        kinds = stages(s, step)
        if not kinds:
            continue
        amp = s.get('amplification') or {}
        hm = amp.get('HTTPMultiplicity') or {}
        lam = front_door_rps(s)
        A = sum(hm.values())
        L = lam * A
        fam = FAMILY_CODE.get(s.get('fault_family') or '') if s['episode_mode'] != 'HEALTHY' else None
        row = {'production_id': s['production_id'], 'episode_mode': s['episode_mode'], 'family': fam, 'seed': s.get('seed'),
               'front_door_rps': round(lam, 4), 'amplification': round(A, 3), 'namespace_rps': round(L, 3), 'stages': {}}
        if not hm or A <= 0:
            why.append('%s has no request-amplification model' % s['production_id'])
        if s['episode_mode'] != 'HEALTHY':
            cf = s.get('controlled_fault') or {}
            row['target_service'], row['target_expected_rps'] = cf.get('target_service'), cf.get('target_expected_rps')
            if fam is None:
                why.append('%s: unknown fault family %r' % (s['production_id'], s.get('fault_family')))
            if not isinstance(cf.get('target_expected_rps'), (int, float)) or cf['target_expected_rps'] < MIN_TARGET_RPS:
                why.append('%s: target_expected_rps %r below the selector floor %.1f' % (s['production_id'], cf.get('target_expected_rps'), MIN_TARGET_RPS))
            elif cf['target_expected_rps'] < MIN_TARGET_RPS_PLANNED:
                why.append('%s: target_expected_rps %r below the planned margin %.2f over the runtime floor %.1f' % (
                    s['production_id'], cf['target_expected_rps'], MIN_TARGET_RPS_PLANNED, MIN_TARGET_RPS))
        for k in kinds:
            f = factors['kinds'][k]['all'] if k == 'E1' else factors['kinds'][k].get(fam)
            if f is None:
                why.append('%s %s: no factors for family %r' % (s['production_id'], k, fam))
                continue
            backlog = 0.0
            if s.get('fault_family') in QUEUE_FAMILIES and k != 'E1':
                t = (s.get('controlled_fault') or {}).get('target_service')
                qs = sorted(q for q, c in (amp.get('QueueConsumer') or {}).items() if c == t)
                backlog = lam * sum((amp.get('QueueMultiplicity') or {}).get(q, 0.0) for q in qs[:1]) * FAULT_ACTIVE_S
            if 'spans_per_request' not in factors:
                why.append('factors carry no spans_per_request (v2 required)')
            absolute = k == 'GATE_A'
            pred = {'ingress': max(lam * f['ingress_burst'], lam + INGRESS_QUANTUM),
                    'internal': max(L * f['internal'], L + f.get('internal_increment_abs', float('inf'))) if absolute else L * f['internal'],
                    'retry': max(L * f['retry_per_load'], f.get('retry_increment_abs', float('inf'))) if absolute else L * f['retry_per_load'],
                    'cumulative': L * f['cumulative_s'],
                    'trace': L * f['cumulative_s'] * factors.get('spans_per_request', float('inf')),
                    'queue': max(f.get('queue_depth_max', float('inf')), backlog)}
            st = {}
            for c, v in pred.items():
                lim = MARGIN * CEILINGS[c]
                st[c] = {'predicted': round(v, 3), 'budget': lim, 'ceiling': CEILINGS[c], 'headroom_pct': round(100 * (1 - v / CEILINGS[c]), 1),
                         'ok': v <= lim}
                if v > lim:
                    why.append('%s %s %s predicted %.3g > %.3g (90%% of the guard ceiling %.3g)' % (s['production_id'], k, c, v, lim, CEILINGS[c]))
            # the largest front-door rate that keeps every ceiling of this stage within budget (for proposals)
            caps = [MARGIN * CEILINGS['ingress'] / f['ingress_burst'], MARGIN * CEILINGS['ingress'] - INGRESS_QUANTUM]
            for c, key in (('internal', 'internal'), ('retry', 'retry_per_load'), ('cumulative', 'cumulative_s')):
                if f[key] > 0 and A > 0:
                    caps.append(MARGIN * CEILINGS[c] / (A * f[key]))
            if absolute and A > 0 and f.get('internal_increment_abs') is not None:
                caps.append(max(0.0, MARGIN * CEILINGS['internal'] - f['internal_increment_abs']) / A)
            if A > 0 and factors.get('spans_per_request'):
                caps.append(MARGIN * CEILINGS['trace'] / (A * f['cumulative_s'] * factors['spans_per_request']))
            st['max_compatible_front_door_rps'] = round(min(caps), 4)
            row['stages'][k] = st
        out.append(row)
    return {'schema': 'lr-traffic-budget.v2.1', 'step': step, 'verdict': 'PASS' if not why else 'REFUSED', 'reasons': why, 'slots': out,
            'rule': {'ceilings': CEILINGS, 'margin': MARGIN, 'ingress_quantum': INGRESS_QUANTUM, 'min_target_rps': MIN_TARGET_RPS,
                     'min_target_rps_planned': MIN_TARGET_RPS_PLANNED,
                     'factors_schema': factors.get('schema'), 'uncertainty_multiplier': factors.get('uncertainty_multiplier')}}


if __name__ == '__main__':
    if len(sys.argv) != 4:
        print(__doc__)
        sys.exit(2)
    r = evaluate(json.load(open(sys.argv[1])), json.load(open(sys.argv[2])), sys.argv[3])
    print(json.dumps(r, indent=1, sort_keys=True))
    sys.exit(0 if r['verdict'] == 'PASS' else 4)
