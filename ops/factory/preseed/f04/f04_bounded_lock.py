"""f04_bounded_lock.py: pre-seed feasibility of F04 (F-PG-LOCK-CONTENTION) under a C13 BOUNDED lock (lane f04; UNSIGNED PROPOSAL).

  f04_bounded_lock.py world <lr-preseed-go-evaluate.json> <lr-plan.json> [--all-targets] [--shape-front-door]
  f04_bounded_lock.py campaign <dir> [--all-targets] [--shape-front-door]   dir/<case>/go.json + dir/<case>/plan.json per world

  --all-targets       every PostgreSQL-bound service of the world as the target (a prospective C13 target rule could pick any),
                      not only the frozen selector's target.
  --shape-front-door  the prospective workload rule (fixed here, before any evaluation): run the front door at
                      lambda* = SHAPE_FACTOR x the largest rate the F04-B ceilings (with stress) admit for this target. The effect
                      ratio is non-increasing and every budget term is linear in the front-door rate, and D does not depend on
                      it, so a target refused at lambda* is refused at every admissible rate.

Offline, stdlib only, read-only. It evaluates the design space a C13 F04 could use without touching the frozen effect standard or
the safety budget, and only refuses:

  holder       one session holds `SELECT ... FOR UPDATE` on the contention row for the whole active window (frozen C12: 240 s);
  contenders   the world's own `UPDATE arena_events ... WHERE id = 1` (every endpoint of every service bound to that PostgreSQL
               datastore, after its `query` op; worldgen/generator.go:1715-1748) waits for the REAL row lock, bounded by
               lock_timeout Tl (server side, SQLSTATE 55P03) and a datastore-phase deadline Td >= Tl (client side), so every
               request at the locked services ends within ~Td and fails 500 before routing and calls (server.go: admission ->
               work -> datastore -> routing -> calls);
  grid         Tl in TL_GRID, Td in TD_GRID (fixed here, before any evaluation; the chosen point is the world's best).

Rules (ids; every one is necessary; REFUSED if it fails):
  F04-T  target reached under the hold: the expected attempt rate into the target during the hold is > 0. A target whose callers
         are bound to the same locked datastore loses its traffic upstream; its slot op rate collapses without one lock wait of
         its own (cascade-only), which is not this family's effect.
  F04-E  Q01 v2 effect slot_op_rate_ratio <= 0.765 (approved/C12/Q01-V2-TOLERANCES.json), predicted by a discrete-event model of
         the target process: admission (shed at in-flight >= max_concurrent, server/admission.go), the pgxpool of `pool`
         connections with FIFO waiters (puddle v2.2.2 Acquire -> x/sync semaphore.Weighted, FIFO), query then update per
         request, update held Tl on the lock, deadline Td. Every op is counted at completion whatever its outcome
         (datastore/executor.go executeOne defer; q01 metric() has no outcome filter). Ratio = ops/s / (2 x min(baseline
         target rps, attempt rps)): judged against the target's own arrivals, so traffic lost upstream never counts as effect.
  F04-D  Q01-RECOVERY-WINDOW drain bound: the worst server-side HTTP duration of every namespace service under the fault (the
         frozen gate's runtime model: per-attempt timeouts, retries, DBLV-001, no callee cancellation) <= D_MAX_S, so D <= 5 s
         (q01/prom.go drainBound over prometheus.DefBuckets). D = 10 s is not robust at the 20 s offset (stale edge scrape;
         q01 TestQ01C13F04TenSecondDrainIsNotRobust); beyond 10 s it is unbounded (INCONCLUSIVE by rule).
  F04-N  Q01 v2 effect ns_non2xx_ratio_delta >= 0.22: failed / all namespace HTTP executions under the fault (expected values).
  F04-B  guard v4 ceilings under the ANALYTIC model (retry = attempts >= 2, internal = namespace HTTP, ingress = front door x
         max(1.2, 1 + 0.15/rate)), each x U 1.2 <= 0.9 x ceiling and x 1.25 stress < ceiling. FLAGGED: this replaces the frozen
         F04 traffic factors and is a SAFETY-BUDGET model change that needs its own authorisation and prospective validation.
  F04-F  the frozen budget (tools/lr_traffic_budget.py v2.1 + TRAFFIC-FACTORS.json F04): GATE_A internal = L + 557.064 > 270 and
         retry = 99.96 > 27 for every world: REFUSED by construction (recorded so the frozen refusal is never silently dropped).

  F04-L  the planned target rate >= 1.15 rps (lr_traffic_budget MIN_TARGET_RPS_PLANNED).

A target is C13-feasible only if F04-T, F04-E, F04-D, F04-N, F04-B, F04-L pass at ONE grid point; F04-F refuses every world until a
separately authorised budget model replaces it.
"""
import collections, hashlib, heapq, importlib.util, json, math, os, random, sys

HERE = os.path.dirname(os.path.abspath(__file__))
GATE = os.path.join(HERE, '..', 'lr_preseed_feasibility.py')
GATE_SHA = 'bbaf3942e06e8cec1de343e14e4e8e635681862885c8e27ee7a064183d9ac120'   # PRESEED-GATE-V1 (adopted), byte copy in this repo
SCHEMA = 'f04-c13-bounded-lock-feasibility.v1'

EFFECT_RATIO_MAX = 0.765        # Q01-V2-TOLERANCES families.F-PG-LOCK-CONTENTION.effect slot_op_rate_ratio <=
EFFECT_NS_MIN = 0.22            # ... ns_non2xx_ratio_delta >=
D_MAX_S = 4.9                   # every observation inside the le=5 bucket (5 s), with 0.1 s for hops/work
CEILINGS = {'ingress': 3.0, 'internal': 300.0, 'retry': 30.0}   # guard v4 RUNNING ceilings (lr_traffic_budget.CEILINGS)
MARGIN, U, STRESS = 0.9, 1.2, 1.25                              # frozen margin, uncertainty multiplier, planner calibration stress
INGRESS_BURST, INGRESS_QUANTUM = 1.2, 0.15                      # E1 'all' ingress_burst (no F04 storm), lr_traffic_budget quantum
FROZEN_F04_GATE_A = {'internal_increment_abs': 557.064, 'retry_increment_abs': 99.96}   # TRAFFIC-FACTORS.json kinds.GATE_A.F04
POOL_DEFAULT = 8                # config.DefaultDatastorePoolSize
TL_GRID = (0.25, 0.5, 0.9, 1.5, 2.0, 3.0, 4.0, 4.5)
TD_GRID = (1.0, 2.0, 3.0, 4.0, 4.5)
SIM_SECONDS, SIM_SEED, QUERY_MS, COST_MS = 240.0, 7, 2.0, 1.0
MIN_TARGET_RPS_PLANNED = 1.15
SHAPE_FACTOR = 0.98
REQUIRED = ('F04-T', 'F04-E', 'F04-D', 'F04-N', 'F04-B', 'F04-L')


def sha(p):
    return hashlib.sha256(open(p, 'rb').read()).hexdigest()


def load_gate():
    if sha(GATE) != GATE_SHA:
        raise SystemExit('%s is not the pinned PRESEED-GATE-V1 gate %s' % (GATE, GATE_SHA))
    s = importlib.util.spec_from_file_location('f04_psg_ro', GATE)
    m = importlib.util.module_from_spec(s)
    s.loader.exec_module(m)
    return m


psg = load_gate()


class LockModel(psg.Model):
    """The frozen gate's expected-value runtime model, with every execution (HTTP or continuation) of a service bound to the locked
    datastore taking `wait_ms` after its own work and failing (500) before routing, publishes and calls. Counts http:<s>, fail:<s>
    (a failed execution: 500/502) and retry (attempt >= 2, the guard's downstream_attempts_total{attempt="retry"})."""

    def __init__(self, wm, locked, wait_ms):
        super().__init__(wm, None)
        self.locked, self.wait = set(locked), float(wait_ms)

    def steps(self, s, start, sub, http):
        if s in self.locked:
            return [(1.0, start + self.wait, True, {})]
        return super().steps(s, start, sub, http)

    def exe(self, s, sub, http=True):
        key = (s, sub, http)
        if key not in self.memo:
            res = []
            for p, d, f, c in self.steps(s, self.own(s, http), sub, http):
                c = dict(c)
                c['http:' + s] = 1
                if f:
                    c['fail:' + s] = c.get('fail:' + s, 0) + 1
                res.append((p, d, f, c))
            self.memo[key] = res
        return self.memo[key]

    def call(self, target, timeout, retries, backoff, sub):
        # psg.Model.call with the retry counter (same semantics, line for line)
        attempts = 1 + (0 if sub else retries)
        pending, done = [(1.0, 0.0, False, {})], []
        for k in range(1, attempts + 1):
            nxt = []
            for p, el, _, c in pending:
                for q, d, fail, cc in self.exe(target, sub or k > 1, True):
                    c2 = dict(c)
                    for x, v in cc.items():
                        c2[x] = c2.get(x, 0) + v
                    if k > 1:
                        c2['retry'] = c2.get('retry', 0) + 1
                    fail = fail or self.hop + d > timeout
                    el2 = el + min(self.hop + d, timeout)
                    if not fail or k == attempts:
                        done.append((p * q, el2, fail, c2))
                    else:
                        nxt.append((p * q, el2 + backoff, False, c2))
            pending = self.merge(nxt)
        return self.merge(done)


def expect(m, entry_rps):
    """Expected counts per front-door request (HTTP trees of the entries + every queue continuation, as psg.Model.rates) and the
    worst server-side HTTP duration (ms) of every service reached."""
    cnt, worst = collections.defaultdict(float), collections.defaultdict(float)
    for e in m.entries:
        for p, d, f, c in m.exe(e, False, True):
            for x, v in c.items():
                cnt[x] += p * v / len(m.entries)
    for q, r in m.rates(entry_rps).items():
        consumed = min(r['arrival_per_s'], r['service_rate_per_s']) / entry_rps
        _, c, _ = m.message(r['consumer'], q)
        for x, v in c.items():
            if not x.startswith('pub:'):
                cnt[x] += consumed * v
    for (s, sub, http), outs in m.memo.items():
        if http:
            for p, d, f, c in outs:
                worst[s] = max(worst[s], d)
    return dict(cnt), dict(worst)


def model(wm, locked, wait_ms):
    m = LockModel(wm, locked, wait_ms)
    m.entries = list(wm['entries'])
    return m


def pool_sim(a, max_concurrent, pool, tl, td, seconds=SIM_SECONDS, seed=SIM_SEED):
    """Discrete-event model of the target process during the hold (Poisson arrivals a/s). Returns ops/s (every op counted at its
    completion: query ok, update lock_timeout, or the op in progress at the deadline), admitted/s, shed/s, max request s."""
    rnd = random.Random(seed)
    ev, n = [], [0]

    def push(t, k, d):
        n[0] += 1
        heapq.heappush(ev, (t, n[0], k, d))
    t = 0.0
    while a > 0:
        t += rnd.expovariate(a)
        if t >= seconds:
            break
        push(t, 'arrive', None)
    free, waiters, inflight = pool, collections.deque(), 0
    ops = adm = shed = 0
    maxdur, reqs, rid = 0.0, {}, 0

    def acquire(now, r, what):
        nonlocal free
        if free > 0 and not waiters:
            free -= 1
            push(now, 'got', (r, what))
        else:
            waiters.append((r, what))

    def release(now):
        nonlocal free
        while waiters:
            r, what = waiters.popleft()
            if not reqs[r]['done']:
                push(now, 'got', (r, what))
                return
        free += 1

    def finish(now, r):
        nonlocal inflight, maxdur
        reqs[r]['done'] = True
        inflight -= 1
        maxdur = max(maxdur, now - reqs[r]['t0'])
    while ev:
        now, _, k, d = heapq.heappop(ev)
        if k == 'arrive':
            inflight += 1                       # Admit: increment, then inflight >= max_concurrent sheds (admission.go)
            if inflight >= max_concurrent:
                inflight -= 1
                shed += 1
                continue
            adm += 1
            rid += 1
            reqs[rid] = {'t0': now, 'done': False, 'stage': 'q'}
            push(now + td, 'deadline', rid)
            push(now + COST_MS / 1000.0, 'want', (rid, 'q'))
        elif k == 'want':
            if not reqs[d[0]]['done']:
                acquire(now, d[0], d[1])
        elif k == 'got':
            r, what = d
            if reqs[r]['done']:
                release(now)
                continue
            reqs[r]['stage'] = what + '-run'
            push(now + (QUERY_MS / 1000.0 if what == 'q' else tl), 'qdone' if what == 'q' else 'udone', r)
        elif k == 'qdone':
            release(now)
            if reqs[d]['done']:
                continue
            ops += 1
            reqs[d]['stage'] = 'u'
            acquire(now, d, 'u')
        elif k == 'udone':
            if reqs[d]['done']:
                continue
            release(now)
            ops += 1
            finish(now, d)
        elif k == 'deadline':
            q = reqs[d]
            if q['done']:
                continue
            ops += 1                            # the op in progress or waiting for a connection, outcome timeout
            if q['stage'] in ('u-run', 'q-run'):
                release(now)
            finish(now, d)
    return {'ops_per_s': ops / seconds, 'admitted_per_s': adm / seconds, 'shed_per_s': shed / seconds, 'max_duration_s': maxdur}


def front_door(plan_slot):
    base, peak = plan_slot['target_milli_rps'] / 1000.0, (plan_slot.get('target_peak_milli_rps') or 0) / 1000.0
    return base + (peak - base) * 5.0 / 30.0 if peak > base else base


def pg_datastores(wm):
    out = {}
    for n, c in sorted(wm['service_configs'].items()):
        for ref, d in sorted((c.get('datastores') or {}).items()):
            if d.get('kind') == 'postgres':
                out.setdefault(ref, []).append(n)
    return out


def rnd(v, k=4):
    return None if v is None else round(v, k)


def shaped_rate(cnt):
    """lambda* for --shape-front-door: SHAPE_FACTOR x the largest front-door rate whose F04-B terms pass with stress."""
    caps = [(CEILINGS['ingress'] / STRESS) / INGRESS_BURST, CEILINGS['ingress'] / STRESS - INGRESS_QUANTUM,
            MARGIN * CEILINGS['ingress'] / INGRESS_BURST, MARGIN * CEILINGS['ingress'] - INGRESS_QUANTUM]
    per = {'internal': sum(v for k, v in cnt.items() if k.startswith('http:')), 'retry': cnt.get('retry', 0.0)}
    for k, v in per.items():
        if v > 0:
            caps += [CEILINGS[k] / (STRESS * U * v), MARGIN * CEILINGS[k] / (U * v)]
    return SHAPE_FACTOR * min(caps)


def evaluate_target(wm, lam, T, ref, locked, healthy_counts, frozen_selected, shape=False):
    """Every rule for one target; returns the row (verdict FEASIBLE_UNDER_C13_MODEL or REFUSED with the failing rules)."""
    cnt, _ = expect(model(wm, locked, 1000.0), lam)   # counts do not depend on the wait: every attempt into the locked set fails
    planned = lam
    if shape:
        lam = shaped_rate(cnt)
        cnt, _ = expect(model(wm, locked, 1000.0), lam)
    lam_T = lam * healthy_counts.get('http:' + T, 0.0)
    M = wm['service_configs'][T]['server']['max_concurrent']
    P = wm['service_configs'][T]['datastores'][ref].get('pool') or POOL_DEFAULT
    a_T = lam * cnt.get('http:' + T, 0.0)
    http = lam * sum(v for k, v in cnt.items() if k.startswith('http:'))
    fails = lam * sum(v for k, v in cnt.items() if k.startswith('fail:'))
    retry = lam * cnt.get('retry', 0.0)
    ns = fails / http if http else 0.0
    ingress = max(lam * INGRESS_BURST, lam + INGRESS_QUANTUM)
    budget = {'ingress': ingress, 'internal': U * http, 'retry': U * retry}
    b_ok = all(v <= MARGIN * CEILINGS[k] and STRESS * v < CEILINGS[k] for k, v in budget.items())
    L = lam * sum(v for k, v in healthy_counts.items() if k.startswith('http:'))
    rows = {'F04-T': {'ok': a_T > 0, 'detail': 'attempt rate into the target under the hold %.4f/s (baseline %.4f/s)' % (a_T, lam_T)},
            'F04-N': {'ok': ns >= EFFECT_NS_MIN, 'detail': 'ns_non2xx under the hold %.4f against >= %g' % (ns, EFFECT_NS_MIN)},
            'F04-B': {'ok': b_ok, 'flag': 'SAFETY-BUDGET model change (replaces the frozen F04 factors); needs its own authorisation',
                      'detail': ', '.join('%s %.3f (x%.2f stress %.3f) vs 0.9 x %g' % (k, v, STRESS, STRESS * v, CEILINGS[k]) for k, v in budget.items())},
            'F04-L': {'ok': lam_T >= MIN_TARGET_RPS_PLANNED, 'detail': 'target rate %.4f rps against >= %g' % (lam_T, MIN_TARGET_RPS_PLANNED)},
            'F04-F': {'ok': False, 'detail': 'frozen TRAFFIC-FACTORS F04 GATE_A: internal L + %.3f = %.1f > 270, retry %.2f > 27 (lr_traffic_budget v2.1)' % (
                FROZEN_F04_GATE_A['internal_increment_abs'], L + FROZEN_F04_GATE_A['internal_increment_abs'], FROZEN_F04_GATE_A['retry_increment_abs'])}}
    grid, best = [], None
    if a_T > 0 and lam_T > 0:
        for td in TD_GRID:
            for tl in TL_GRID:
                if tl > td:
                    continue
                sm = pool_sim(a_T, M, P, tl, td)
                ratio = sm['ops_per_s'] / (2.0 * min(lam_T, a_T))
                _, worst = expect(model(wm, locked, sm['max_duration_s'] * 1000.0), lam)
                d = max(worst.values()) / 1000.0
                g = {'tl_s': tl, 'td_s': td, 'ratio': rnd(ratio), 'admitted_per_s': rnd(sm['admitted_per_s'], 3), 'shed_per_s': rnd(sm['shed_per_s'], 3),
                     'target_max_s': rnd(sm['max_duration_s'], 3), 'namespace_max_s': rnd(d, 3), 'effect_ok': ratio <= EFFECT_RATIO_MAX, 'drain_ok': d <= D_MAX_S}
                grid.append(g)
                key = (g['effect_ok'] and g['drain_ok'], g['effect_ok'], -ratio)
                if best is None or key > best[0]:
                    best = (key, g)
    bg = best[1] if best else None
    rows['F04-E'] = {'ok': bool(bg and bg['effect_ok']), 'detail': ('best ratio %.4f (Tl %s s, Td %s s, admitted %.3f/s, shed %.3f/s) against <= %g' % (
        bg['ratio'], bg['tl_s'], bg['td_s'], bg['admitted_per_s'], bg['shed_per_s'], EFFECT_RATIO_MAX)) if bg else 'not evaluated (target not reached)'}
    # joint with F04-E at the same grid point (an effect at one point and a bounded drain at another is no feasible design)
    rows['F04-D'] = {'ok': bool(bg and bg['effect_ok'] and bg['drain_ok']),
                     'detail': ('%sthe namespace worst duration at that point is %.3f s (target %.3f s) against <= %g s' % (
                         '' if bg['effect_ok'] else 'no grid point meets F04-E, so no joint point; ', bg['namespace_max_s'], bg['target_max_s'], D_MAX_S))
                     if bg else 'not evaluated'}
    c13 = all(rows[k]['ok'] for k in REQUIRED)
    return {'target': T, 'datastore': ref, 'locked_services': locked, 'frozen_selected_target': frozen_selected, 'front_door_rps': rnd(lam),
            'planned_front_door_rps': rnd(planned), 'front_door_shaped': shape,
            'target_rps': rnd(lam_T), 'target_attempt_rps_under_hold': rnd(a_T), 'max_concurrent': M, 'pool': P, 'namespace_rps_healthy': rnd(L, 3),
            'namespace_rps_under_hold': rnd(http, 3), 'retry_rps_under_hold': rnd(retry, 3), 'ns_non2xx_under_hold': rnd(ns),
            'rules': rows, 'best_point': bg, 'grid': grid,
            'verdict_c13_model': 'FEASIBLE_UNDER_C13_MODEL' if c13 else 'REFUSED',
            'refused_by': sorted(k for k in REQUIRED if not rows[k]['ok']),
            'verdict_frozen_budget': 'REFUSED'}


def evaluate_world(go, plan, all_targets=False, shape=False):
    out = []
    for s in go['slots']:
        fo = s.get('controlled_fault')
        if not fo or fo.get('actuator_id') != 'F-PG-LOCK-CONTENTION':
            continue
        sp = next(x for x in plan['slots'] if x['production_id'] == s['production_id'])
        wm = s['world_model']
        lam = front_door(sp)
        h = model(wm, [], 0.0)
        hc, _ = expect(h, lam)
        amp = wm['amplification']['HTTPMultiplicity']
        dev = max(abs(amp[k] - hc.get('http:' + k, 0.0)) for k in amp)
        pg = pg_datastores(wm)
        sel = fo['target_service']
        sel_ref = wm['service_slots'][sel]['datastores'][fo['target_slot']]
        targets = [(t, ref) for ref, svcs in sorted(pg.items()) for t in svcs] if all_targets else [(sel, sel_ref)]
        rows = [evaluate_target(wm, lam, t, ref, pg[ref], hc, t == sel, shape) for t, ref in targets]
        out.append({'production_id': s['production_id'], 'seed': s.get('seed'), 'scheduled_world_bundle_sha256': s.get('scheduled_world_bundle_sha256'),
                    'healthy_model_max_abs_multiplicity_deviation': dev, 'healthy_model_reproduces_frozen': dev < 1e-9, 'targets': rows})
    return out


def campaign(d, all_targets=False, shape=False):
    worlds = []
    for case in sorted(os.listdir(d)):
        g, p = os.path.join(d, case, 'go.json'), os.path.join(d, case, 'plan.json')
        if not (os.path.isfile(g) and os.path.isfile(p)):
            continue
        for w in evaluate_world(json.load(open(g)), json.load(open(p)), all_targets, shape):
            w['case'] = case
            w['inputs'] = {'go_sha256': sha(g), 'plan_sha256': sha(p)}
            for t in w['targets']:
                t.pop('grid')
            worlds.append(w)
    targets = [t for w in worlds for t in w['targets']]
    summary = {'worlds': len(worlds), 'targets': len(targets),
               'healthy_model_reproduces_frozen_everywhere': all(w['healthy_model_reproduces_frozen'] for w in worlds),
               'pass_by_rule': {k: sum(1 for t in targets if t['rules'][k]['ok']) for k in REQUIRED + ('F04-F',)},
               'pass_non_effect_rules': sum(1 for t in targets if all(t['rules'][k]['ok'] for k in ('F04-T', 'F04-N', 'F04-B', 'F04-L'))),
               'effect_and_drain': sorted('%s/%s' % (w['case'], t['target']) for w in worlds for t in w['targets']
                                          if t['rules']['F04-E']['ok'] and t['rules']['F04-D']['ok']),
               'effect_reachable': sorted('%s/%s' % (w['case'], t['target']) for w in worlds for t in w['targets'] if t['rules']['F04-E']['ok']),
               'feasible_under_c13_model': sorted('%s/%s' % (w['case'], t['target']) for w in worlds for t in w['targets']
                                                  if t['verdict_c13_model'] == 'FEASIBLE_UNDER_C13_MODEL'),
               'feasible_under_frozen_budget': []}
    return {'schema': SCHEMA, 'tool_sha256': sha(os.path.abspath(__file__)), 'gate_sha256': GATE_SHA, 'all_targets': all_targets,
            'shape_front_door': shape,
            'constants': {'effect_ratio_max': EFFECT_RATIO_MAX, 'effect_ns_min': EFFECT_NS_MIN, 'd_max_s': D_MAX_S, 'tl_grid': TL_GRID, 'td_grid': TD_GRID,
                          'ceilings': CEILINGS, 'margin': MARGIN, 'U': U, 'stress': STRESS, 'sim_seconds': SIM_SECONDS, 'sim_seed': SIM_SEED,
                          'min_target_rps_planned': MIN_TARGET_RPS_PLANNED, 'shape_factor': SHAPE_FACTOR},
            'summary': summary, 'worlds': worlds}


def main(argv):
    allt, shape = '--all-targets' in argv, '--shape-front-door' in argv
    argv = [a for a in argv if a not in ('--all-targets', '--shape-front-door')]
    if len(argv) == 3 and argv[0] == 'world':
        doc = {'schema': SCHEMA, 'worlds': evaluate_world(json.load(open(argv[1])), json.load(open(argv[2])), allt, shape)}
    elif len(argv) == 2 and argv[0] == 'campaign':
        doc = campaign(argv[1], allt, shape)
    else:
        print(__doc__)
        return 2
    print(json.dumps(doc, indent=1, sort_keys=True))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
