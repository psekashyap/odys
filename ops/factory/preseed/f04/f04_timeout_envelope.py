"""f04_timeout_envelope.py: predicted F04 envelope with the world-side lock_timeout ON (FACTORY-V2 F04 candidate; UNSIGNED).

  python3 -B -I f04_timeout_envelope.py <F04-C13-FEASIBILITY-ALL-TARGETS.json> [--tl-ms N]   -> JSON on stdout

Offline, stdlib only, read-only. Input: the C13 lane's per-target records (LR/proposals/C13/f04, computed by
f04_bounded_lock.py from the frozen gate's runtime model on 116 never-used worlds / 364 PostgreSQL-bound targets). It changes
no threshold, ceiling or factor; it only predicts, for the V2 correction "datastores[*].lock_timeout_ms = Tl" (datastore
backend: the contention-row UPDATE under SET LOCAL lock_timeout; a timeout is a counted 500, never retried in the backend):

  traffic   Tl-independent. With the lock held for the whole active window every execution of a service bound to the locked
            datastore fails (lock timeout -> 500, or 503 shed), so the expected HTTP / retry counts per front-door request are
            the C13 LockModel's (namespace_rps_under_hold, retry_rps_under_hold): retries are bounded by the EXISTING DBLV-001
            rule (retrybudget: one retry per first-attempt hop, none inside a retry subtree), whatever the failure latency.
            Predicted = U x model; budget = MARGIN x guard v4 ceiling (internal 270, retry 27); stress x STRESS < ceiling.
            GATE_A is in-slot (same world, lr_traffic_budget.stages), so the analytic GATE_A value equals E2's. Recorded beside
            it: the FROZEN v2.1 GATE_A rule with the F04 factors (L + 557.064, 99.96), and the same rule with the F03 factors,
            the only measured fast-500 mechanism (L + 186.864, 27.72), both of which refuse.
  effect    a discrete-event model of the target process under the hold (as f04_bounded_lock.pool_sim, without a client
            deadline, because V2 adds none): Poisson attempts a_T/s, admission shed at in-flight >= max_concurrent, FIFO pgx
            pool of `pool` connections, query (QUERY_MS) then update holding a connection Tl, every op counted at completion
            whatever its outcome (datastore executor). Ops counted over the Q01 effect window [15 s, 240 s].
            ratio_q01 = window op rate / baseline op rate (2 x lam_T, the target's healthy query+update rate) -- Q01's own
            slot_op_rate_ratio; ratio_own = the same against min(lam_T, a_T) (traffic lost upstream never counts as effect).
  drain     LOWER bounds of Q01-RECOVERY-WINDOW's http_drain_bound_s: the target's own worst request duration (the target is a
            namespace service), and the C13 LockModel's namespace worst duration at a recorded point whose target wait is <= this
            one (monotone in the wait); either > D_MAX_S fails (E5 / F04-D). A pass is necessary, not sufficient.
  ingress   max(lam x 1.2, lam + 0.15) (lr_traffic_budget quantum, no lock-wait completion burst) vs 0.9 x 3.0.
"""
import collections, heapq, json, random, sys

SCHEMA = 'f04-v2-timeout-envelope.v1'
EFFECT_RATIO_MAX, EFFECT_NS_MIN = 0.765, 0.22          # Q01 v2/v3 F-PG-LOCK-CONTENTION effect (unchanged)
CEILINGS = {'ingress': 3.0, 'internal': 300.0, 'retry': 30.0}   # guard v4 RUNNING ceilings (guardbridge.Ceilings)
INGRESS_BURST, INGRESS_QUANTUM = 1.2, 0.15              # E1 'all' ingress_burst (no lock-wait completion burst), lr_traffic_budget
MARGIN, U, STRESS = 0.9, 1.2, 1.25                      # lr_traffic_budget MARGIN, TRAFFIC-FACTORS uncertainty, planner stress
FROZEN_GATE_A = {'F04': (557.064, 99.96), 'F03': (186.864, 27.72)}   # traffic-v2.1 TRAFFIC-FACTORS.json GATE_A increments
D_MAX_S = 4.9
LOCK_WAIT_THRESHOLD_S = 0.25                            # intervention.LockWaitThreshold (actuator 'affected')
CALLER_TIMEOUT_S = 1.0                                  # worldgen edge TimeoutMs
TL_GRID_S = (0.3, 0.5, 0.75, 1.0, 1.5, 2.0, 3.0, 5.0, 10.0, 30.0, 240.0)
HOLD_S, WINDOW = 240.0, (15.0, 240.0)
QUERY_MS, COST_MS, SEED = 2.0, 1.0, 7
MIN_TARGET_RPS_PLANNED = 1.15


def sim(a, M, P, tl, seed=SEED):
    """Target process under the hold; tl = lock wait bound in s (HOLD_S = OFF: the update waits for the release)."""
    rnd = random.Random(seed)
    ev, n = [], [0]

    def push(t, k, d):
        n[0] += 1
        heapq.heappush(ev, (t, n[0], k, d))
    t = 0.0
    while a > 0:
        t += rnd.expovariate(a)
        if t >= HOLD_S:
            break
        push(t, 'arrive', None)
    free, waiters, inflight = P, collections.deque(), 0
    ops_w = adm = shed = 0
    t0, maxdur, rid = {}, 0.0, 0

    def acquire(now, r, what):
        nonlocal free
        if free > 0 and not waiters:
            free -= 1
            push(now, 'got', (r, what))
        else:
            waiters.append((r, what))

    def release(now):
        nonlocal free
        if waiters:
            push(now, 'got', waiters.popleft())
        else:
            free += 1

    def op_done(now):
        nonlocal ops_w
        if WINDOW[0] <= now <= WINDOW[1]:
            ops_w += 1
    while ev:
        now, _, k, d = heapq.heappop(ev)
        if k == 'arrive':
            inflight += 1
            if inflight >= M:
                inflight -= 1
                shed += 1
                continue
            adm += 1
            rid += 1
            t0[rid] = now
            push(now + COST_MS / 1000.0, 'want', (rid, 'q'))
        elif k == 'want':
            acquire(now, *d)
        elif k == 'got':
            r, what = d
            if what == 'q':
                push(now + QUERY_MS / 1000.0, 'qdone', r)
            else:
                # the update waits for the lock: until its lock_timeout or the release at HOLD_S, whichever is first
                push(max(now, min(now + tl, HOLD_S)), 'udone', r)
        elif k == 'qdone':
            release(now)
            op_done(now)
            acquire(now, d, 'u')
        elif k == 'udone':
            release(now)
            op_done(now)
            inflight -= 1
            maxdur = max(maxdur, now - t0[d])
    span = WINDOW[1] - WINDOW[0]
    return {'ops_per_s': ops_w / span, 'admitted_per_s': adm / HOLD_S, 'shed_per_s': shed / HOLD_S, 'max_duration_s': maxdur}


def budget(lam, http, retry):
    p = {'ingress': max(lam * INGRESS_BURST, lam + INGRESS_QUANTUM), 'internal': U * http, 'retry': U * retry}
    return p, all(v <= MARGIN * CEILINGS[k] and STRESS * v < CEILINGS[k] for k, v in p.items())


def target_row(case, t, tl_list):
    lam_T, a_T, M, P = t['target_rps'], t['target_attempt_rps_under_hold'], t['max_concurrent'], t['pool']
    pred, b_ok = budget(t['front_door_rps'], t['namespace_rps_under_hold'], t['retry_rps_under_hold'])
    bp = t.get('best_point') or {}
    L = t['namespace_rps_healthy']
    frozen = {f: {'gate_a_internal': round(L + inc, 3), 'gate_a_retry': r, 'ok': L + inc <= 270 and r <= 27}
              for f, (inc, r) in FROZEN_GATE_A.items()}
    reached = a_T > 0 and lam_T > 0
    grid = []
    for tl in tl_list:
        if not reached:
            break
        s = sim(a_T, M, P, tl)
        rq = s['ops_per_s'] / (2.0 * lam_T)
        ro = s['ops_per_s'] / (2.0 * min(lam_T, a_T))
        # namespace drain: the C13 LockModel's namespace worst duration is non-decreasing in the locked services' wait, so its
        # value at a C13 point whose target wait is <= this one is a lower bound here (None: no such point on record).
        ns_lb = bp['namespace_max_s'] if bp and bp.get('target_max_s') is not None and bp['target_max_s'] <= s['max_duration_s'] else None
        grid.append({'tl_s': tl, 'ratio_q01': round(rq, 4), 'ratio_own': round(ro, 4), 'target_max_s': round(s['max_duration_s'], 3),
                     'namespace_drain_lower_bound_s': ns_lb,
                     'shed_per_s': round(s['shed_per_s'], 3), 'effect_ok': max(rq, ro) <= EFFECT_RATIO_MAX,
                     'drain_lower_bound_ok': max(s['max_duration_s'], ns_lb or 0.0) <= D_MAX_S, 'affected_signal_ok': tl > LOCK_WAIT_THRESHOLD_S,
                     'below_caller_timeout': tl < CALLER_TIMEOUT_S})
    return {'case': case, 'target': t['target'], 'datastore': t['datastore'], 'locked_services': t['locked_services'],
            'front_door_rps': t['front_door_rps'], 'target_rps': lam_T, 'target_attempt_rps_under_hold': a_T, 'max_concurrent': M,
            'pool': P, 'namespace_rps_healthy': L, 'namespace_rps_under_hold': t['namespace_rps_under_hold'],
            'retry_rps_under_hold': t['retry_rps_under_hold'], 'ns_non2xx_under_hold': t['ns_non2xx_under_hold'],
            'reached_F04T': t['rules']['F04-T']['ok'], 'rate_F04L': lam_T >= MIN_TARGET_RPS_PLANNED,
            'ns_effect_ok': t['ns_non2xx_under_hold'] >= EFFECT_NS_MIN,
            'predicted_e2_and_gate_a': {k: round(v, 3) for k, v in pred.items()}, 'analytic_budget_ok': b_ok,
            'frozen_gate_a': frozen, 'grid': grid}


def evaluate(doc, tl_list=TL_GRID_S):
    rows = [target_row(w['case'], t, tl_list) for w in doc['worlds'] for t in w['targets']]
    elig = [r for r in rows if r['reached_F04T'] and r['rate_F04L'] and r['ns_effect_ok'] and r['analytic_budget_ok']]
    elig.sort(key=lambda r: (r['namespace_rps_under_hold'], r['case'], r['target']))

    def pt(r, tl):
        return next(g for g in r['grid'] if g['tl_s'] == tl)
    per_tl = {}
    for tl in tl_list:
        gs = [pt(r, tl) for r in elig]
        rq = sorted(g['ratio_q01'] for g in gs)
        per_tl[str(tl)] = {'targets': len(gs), 'effect_ok': sum(g['effect_ok'] for g in gs),
                           'drain_lower_bound_ok': sum(g['drain_lower_bound_ok'] for g in gs),
                           'effect_and_drain_ok': sum(g['effect_ok'] and g['drain_lower_bound_ok'] for g in gs),
                           'ratio_q01_min': rq[0] if rq else None, 'ratio_q01_median': rq[len(rq) // 2] if rq else None}
    joint = sorted('%s/%s@%ss' % (r['case'], r['target'], g['tl_s']) for r in elig for g in r['grid']
                   if g['effect_ok'] and g['drain_lower_bound_ok'] and g['affected_signal_ok'])
    lightest = [{k: r[k] for k in ('case', 'target', 'front_door_rps', 'target_rps', 'target_attempt_rps_under_hold', 'max_concurrent',
                                   'namespace_rps_healthy', 'predicted_e2_and_gate_a', 'ns_non2xx_under_hold', 'frozen_gate_a')}
                | {'at_tl': {str(g['tl_s']): {x: g[x] for x in ('ratio_q01', 'ratio_own', 'target_max_s', 'namespace_drain_lower_bound_s', 'effect_ok')} for g in r['grid']}}
                for r in elig[:5]]
    return {'schema': SCHEMA,
            'constants': {'effect_ratio_max': EFFECT_RATIO_MAX, 'effect_ns_min': EFFECT_NS_MIN, 'ceilings': CEILINGS, 'margin': MARGIN,
                          'U': U, 'stress': STRESS, 'frozen_gate_a_increments': FROZEN_GATE_A, 'd_max_s': D_MAX_S,
                          'tl_grid_s': list(tl_list), 'window': WINDOW, 'hold_s': HOLD_S, 'seed': SEED},
            'summary': {'targets': len(rows), 'reached_F04T': sum(r['reached_F04T'] for r in rows),
                        'analytic_budget_ok': sum(r['analytic_budget_ok'] for r in rows),
                        'frozen_gate_a_ok_F04_factors': sum(r['frozen_gate_a']['F04']['ok'] for r in rows),
                        'frozen_gate_a_ok_F03_factors': sum(r['frozen_gate_a']['F03']['ok'] for r in rows),
                        'eligible_non_effect': len(elig), 'per_tl': per_tl, 'effect_drain_signal_joint': joint},
            'lightest_eligible': lightest}


def main(argv):
    tl = TL_GRID_S
    if '--tl-ms' in argv:
        i = argv.index('--tl-ms')
        tl = (int(argv[i + 1]) / 1000.0,)
        argv = argv[:i] + argv[i + 2:]
    if len(argv) != 1:
        print(__doc__)
        return 2
    print(json.dumps(evaluate(json.load(open(argv[0])), tl), indent=1, sort_keys=True))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
