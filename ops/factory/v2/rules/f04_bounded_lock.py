"""F04-BOUNDED-LOCK: the refuse-only bounded PostgreSQL lock-contention rule for the one-command Factory (stdlib only).

F04 is offered by `odys run` behind this rule; no lift, adoption or approval record gates it. The rule can only refuse
(planner.judge_candidate, planner.select after regeneration).

What the release executor already guarantees (arena c4328fd, unchanged):
  - the hold is one PostgreSQL transaction (BEGIN; SELECT ... FOR UPDATE on lock_rows rows; hold; release) whose hold never
    exceeds the fault's absolute deadline (fault/live/postgres.go) and whose session PostgreSQL itself bounds with
    idle_in_transaction_session_timeout (actuator f4_pglock.go, RecoveryMode TARGET_NATIVE_TTL): the lock is released with
    or without the controller, and a lost executor connection rolls the transaction back (PostgreSQL semantics);
  - the bounded-lock lane (arena-gate factoryrun.go boundedLockLane): every PostgreSQL datastore the target uses must carry
    a world lock_timeout override strictly inside (250, 1000) ms (worldgen MinLockTimeoutMs/MaxLockTimeoutMs), so every
    contending request gives up within that bound and the drain after release is bounded by it (no approval variable);
  - the database is the episode world's own (materialized in arena-<episode>), destroyed with the namespace by the
    executor's RunEnvelope cleanup or the guard's fallback cleanup; no orphan transaction can outlive the namespace.

What this rule adds before any injection (derive / problems):
  P1 the target is a DB_LOCK_CONTENTION fact (production.NineFamilyTargetFacts: contention-reachable primary postgres slot);
  P2 every postgres datastore the target uses gets LOCK_TIMEOUT_MS (strictly inside the executor's bound);
  P3 the worst lock wait (WAIT_BOUND_MS) + the target's worst healthy call latency < every caller's timeout, so callers see
     the counted failure instead of timing out first;
  P4 hold_ms <= the E2 fault TTL (the executor caps it at the deadline anyway), lock_rows = 1 (the narrowest scope);
  P5 worst-case drain: every request contending in the hold waits at most WAIT_BOUND_MS, so in-flight contention is
     bounded by rate x WAIT_BOUND_MS; the rule refuses when the target's executed rate x WAIT_BOUND_MS exceeds
     MAX_CONTENDING (a small fixed bound) or the target consumes a queue (a consumer blocked behind the lock would back up
     the queue for the whole hold).

WAIT_BOUND_MS (real PostgreSQL, measured 2026-11-12): lock_timeout bounds EACH lock wait, not a statement's total wait. A
request queued behind another waiter first waits for the row's tuple lock, then for the holder's transaction, so it can wait
up to 2 x lock_timeout. With a 500 ms lock_timeout, five concurrent waiters on the release's own UpdateContentionRow gave up
after 503-525 ms, except one per run at 1003-1007 ms (3 of 3 runs, postgres:16 at the release-pinned digest;
ops/factory/v2/f04_realpg/f04_realpg_supplement_test.go). P3 and P5 therefore use 2 x LOCK_TIMEOUT_MS.

Edge policies (release candidate release-candidate-f04-edges, PROPOSED; needs a release with worldgen EdgePolicyRule
arena.worldgen.edge-policy.bounded-lock.v1, docs/factory-v2/F04-EDGE-POLICY-RELEASE-CANDIDATE.md). With the generated edges
(timeout 1000 ms, 1 retry, 10 ms backoff) a caller retry re-enters the wait and every service upstream times out first, so no
generated world meets P3 (0 of 256). The rule therefore also emits, in the same world_overrides, an edge policy for every sync
world edge whose callee is a user of a locked datastore or transitively calls one: retry_count 0 and timeout_ms = the
generated edge's in-flight cap (1000 x 2 + 10 = 2010 ms; one attempt in the time budget of the two it replaces, so the
executor's MaxInflight never grows). Front-door routes keep their fixed 1000 ms and never retry (server.executeRouting).
The rule judges the world WITH the policy (the effective timeouts / retries; on the regenerated world they are its own),
and adds, before any injection:
  P3r no call into the lock lane retries (a retry re-enters the wait; the executor's boundedLockLane refuses it too);
  P3d per path: added(n) = WAIT_BOUND_MS if n uses a locked datastore, plus added(callee) summed over every sync call of n
      (parallel calls counted as sequential, cache hits ignored: an upper bound), and every call into the lane must satisfy
      worst healthy + added(callee) < its timeout (a diamond or a user calling a user waits more than once);
  realized() (planner, after regeneration): the regenerated world carries exactly the emitted retries and timeouts.
Every earlier refusal is kept; with the policy the generated-retry terms of P3 and P5 use the effective retries (0).
"""
import os

FAMILY = 'F04'
RULE_ID = 'F04-BOUNDED-LOCK'
ACTUATOR = 'F-PG-LOCK-CONTENTION'
MIN_LOCK_TIMEOUT_MS, MAX_LOCK_TIMEOUT_MS = 250, 1000     # worldgen overrides.go (exclusive)
LOCK_TIMEOUT_MS = 400                                    # strictly inside the executor bound (250, 1000); see below
# 400 ms (operator engineering preference, 2026-11-12 afternoon directive; NOT an adopted lift): with the measured 2 x wait,
# 800 ms + the worst healthy call stays below the generated 1000 ms caller timeouts; 500 ms (1000 ms worst wait) admitted 0
# of 256 deterministic worlds on this lab, 400 ms admitted 45 (read-only what-if, F04-BOUNDED-LOCK-LIFT-PACKAGE section 3)
HOLD_MS = 240000                                         # the E2 fault TTL (240 s)
LOCK_ROWS = 1
WAIT_OVERHEAD_MS = 50                                    # statement / round-trip overhead above 2 x lock_timeout: measured +3 ms
                                                         # at 400 ms (803 ms worst) and +3..7 ms at 500 ms; 50 ms covers it
WAIT_BOUND_MS = 2 * LOCK_TIMEOUT_MS + WAIT_OVERHEAD_MS   # tuple lock + transaction lock, each bounded by lock_timeout (measured)
CALLER_RETRIES = 1                                       # worldgen edges RetryCount 1 (generator.go), 5xx retried (downstream.go)
RETRY_BACKOFF_MS = 10                                    # the generated retry backoff
MAX_CONTENDING = 5.0                                     # worst-case concurrently waiting requests (sum of users rate x retries x WAIT_BOUND_MS)
OVERRIDES_SCHEMA = 'arena.worldgen.world-overrides.v1'
EDGE_POLICY_RULE = 'arena.worldgen.edge-policy.bounded-lock.v1'  # worldgen overrides.go EdgePolicyRule
EDGE_POLICY_RETRIES = 0                                  # a failed (lock-timed-out) attempt is never re-entered
MAX_EDGE_POLICY_TIMEOUT_MS = 2010                        # worldgen MaxEdgePolicyTimeoutMs (= generated cap 1000 x 2 + 10)
RULE_SHA256 = None   # stamped below from this module's bytes (recorded with each selection)


def _self_sha():
    import hashlib
    with open(os.path.abspath(__file__), 'rb') as f:
        return hashlib.sha256(f.read()).hexdigest()


RULE_SHA256 = _self_sha()


def _upstream(calls, svc):
    """Every service that reaches svc through synchronous calls (incl. front-door routes), excluding svc."""
    rev = {}
    for c in calls:
        rev.setdefault(c['target'], set()).add(c['caller'])
    seen, todo = set(), [svc]
    while todo:
        for x in rev.get(todo.pop(), ()):
            if x not in seen and x != svc:
                seen.add(x)
                todo.append(x)
    return seen


def lane_services(rec, stores):
    """Every service that uses one of the stores or transitively calls one through sync WORLD edges (worldgen
    LockLaneServices): the only callees an edge policy may name."""
    amp = rec.get('amplification') or {}
    out = {u for d in stores for u in d.get('services') or []}
    rev = {}
    for e in amp.get('world_edges') or []:
        if e.get('kind') == 'sync':
            rev.setdefault(e['to'], set()).add(e['from'])
    todo = list(out)
    while todo:
        for x in rev.get(todo.pop(), ()):
            if x not in out:
                out.add(x)
                todo.append(x)
    return out


def edge_policies(rec, stores):
    """(edge policy entries, problems): retry_count EDGE_POLICY_RETRIES and timeout_ms = the edge's in-flight cap
    timeout x (retries + 1) + backoff x retries, for every sync world edge into the lane. Idempotent: on a world that already
    carries the policy it returns the same entries (the cap of a policy edge is its own timeout)."""
    amp = rec.get('amplification') or {}
    lane, out, p = lane_services(rec, stores), [], []
    for e in sorted((e for e in amp.get('world_edges') or [] if e.get('kind') == 'sync' and e.get('to') in lane),
                    key=lambda e: (e['from'], e['to'])):
        if not all(isinstance(e.get(k), int) for k in ('retry_count', 'timeout_ms', 'backoff_ms')):
            p.append('P3: the planner reports no retry_count / timeout_ms / backoff_ms for %s -> %s (a factory-plan built before the '
                     'edge-policy release candidate): the edge policy cannot be derived, fail closed' % (e['from'], e['to']))
            continue
        cap = e['timeout_ms'] * (e['retry_count'] + 1) + e['backoff_ms'] * e['retry_count']
        if cap > MAX_EDGE_POLICY_TIMEOUT_MS:
            p.append('P3: %s -> %s in-flight cap %d ms is above the edge-policy ceiling %d ms' % (e['from'], e['to'], cap,
                                                                                                 MAX_EDGE_POLICY_TIMEOUT_MS))
            continue
        out.append({'from': e['from'], 'to': e['to'], 'retry_count': EDGE_POLICY_RETRIES, 'timeout_ms': cap})
    return out, p


def _effective_calls(rec, policy):
    """The runtime call graph with the edge policy applied: [{caller, target, route, timeout_ms, retries, worst_latency_ms}].
    A route keeps its fixed timeout and never retries; a call whose world edge reports no retries counts the generated
    CALLER_RETRIES (fail closed)."""
    amp = rec.get('amplification') or {}
    pol = {(e['from'], e['to']): e for e in policy}
    wedge = {(e['from'], e['to']): e for e in amp.get('world_edges') or [] if e.get('kind') == 'sync'}
    out = []
    for c in amp.get('calls') or []:
        x = dict(c, retries=0)
        if not c.get('route'):
            k = (c['caller'], c['target'])
            if k in pol:
                x['timeout_ms'], x['retries'] = pol[k]['timeout_ms'], pol[k]['retry_count']
            else:
                r = (wedge.get(k) or {}).get('retry_count')
                x['retries'] = r if isinstance(r, int) else CALLER_RETRIES
        out.append(x)
    return out


def _path_added(calls, users):
    """added(n): the worst lock wait one execution of n can accumulate, WAIT_BOUND_MS per use of a locked datastore by n
    itself plus added(callee) for every sync call (parallel counted as sequential, cache hits ignored). The runtime call
    graph is a DAG (worldgen validatePrimaryCallDAG); a cycle fails closed (None)."""
    out_calls = {}
    for c in calls:
        out_calls.setdefault(c['caller'], []).append(c['target'])
    memo, active = {}, set()

    def added(n):
        if n in memo:
            return memo[n]
        if n in active:
            return None
        active.add(n)
        total = WAIT_BOUND_MS if n in users else 0
        for t in out_calls.get(n, ()):
            a = added(t)
            if a is None:
                return None
            total += a
        active.discard(n)
        memo[n] = total
        return total
    return added


def derive(fact, rec, executed_rps, scale):
    """(constants, problems) for one DB_LOCK_CONTENTION target fact of one planner record. problems != [] refuses.

    Every check runs over EVERY primary user of every postgres datastore the target uses (independent review 2026-11-12,
    MAJOR-1: all of them update the same contention row, so all of them wait), and accounts for the caller retry (MAJOR-2: a
    failed call is retried, which multiplies contention and adds delay upstream) with the EFFECTIVE retries and timeouts of the
    world under the emitted edge policy (on the regenerated world these are its own)."""
    p = []
    if fact.get('fault_family') != 'DB_LOCK_CONTENTION':
        p.append('P1: %s is not a contention-reachable primary postgres target' % fact.get('service'))
    svc = fact.get('service')
    amp = rec.get('amplification') or {}
    stores = [d for d in amp.get('datastores') or [] if d.get('kind') == 'postgres' and svc in (d.get('services') or [])]
    pg = [d['name'] for d in stores]
    if not pg:
        p.append('P2: %s uses no postgres datastore' % svc)
    if not (MIN_LOCK_TIMEOUT_MS < LOCK_TIMEOUT_MS < MAX_LOCK_TIMEOUT_MS):
        p.append('P2: lock_timeout %d ms is not strictly inside (%d, %d)' % (LOCK_TIMEOUT_MS, MIN_LOCK_TIMEOUT_MS, MAX_LOCK_TIMEOUT_MS))
    users = sorted({u for d in stores for u in d.get('services') or []} | {svc})
    facts = {f.get('service'): f for f in rec.get('target_facts') or [] if f.get('fault_family') == 'DB_LOCK_CONTENTION'}
    facts[svc] = fact
    policy, pp = edge_policies(rec, stores)
    p += pp
    calls = _effective_calls(rec, policy)
    lane = lane_services(rec, stores) | set(users)
    contending = 0.0
    for u in users:
        f = facts.get(u)
        if f is None:
            p.append('P3: %s shares the locked datastore but has no contention fact (its callers cannot be checked: fail closed)' % u)
            continue
        into = [c for c in calls if c['target'] == u and c.get('timeout_ms')]
        worst = float(f.get('worst_call_latency_ms') or 0)
        # the effective callers' timeout (with the policy); a record without the call graph keeps the fact's own value
        tmo = int(f.get('min_caller_timeout_ms') or 0)
        tmo = min(int(c['timeout_ms']) for c in into) if into and tmo else tmo
        retries = max([c['retries'] for c in into] or [CALLER_RETRIES])
        if not tmo or WAIT_BOUND_MS + worst >= tmo:
            p.append("P3: %s: worst lock wait %d ms (2 x lock_timeout %d ms + %d ms overhead) + worst healthy call %.0f ms is not "
                     "below its callers' %d ms timeout" % (u, WAIT_BOUND_MS, LOCK_TIMEOUT_MS, WAIT_OVERHEAD_MS, worst, tmo))
        # the delay a caller of u can add: every attempt waits up to WAIT_BOUND_MS, and a failed attempt is retried
        added = (1 + retries) * (WAIT_BOUND_MS + worst) + retries * RETRY_BACKOFF_MS - worst
        up = _upstream(calls, u)
        for c in calls:
            if c['target'] in up and c.get('worst_latency_ms') is not None and c.get('timeout_ms'):
                if float(c['worst_latency_ms']) + added >= float(c['timeout_ms']):
                    p.append('P3: %s -> %s (upstream of %s) would time out: worst healthy %d ms + up to %.0f ms added by the lock '
                             'wait and its retry >= its %d ms timeout' % (c['caller'], c['target'], u, c['worst_latency_ms'], added,
                                                                        c['timeout_ms']))
                    break
        contending += float(f.get('expected_rps') or 0) * scale * (1 + retries) * WAIT_BOUND_MS / 1000.0
        consumed = [q for q, v in (amp.get('queues') or {}).items() if v.get('consumer') == u]
        if consumed:
            p.append('P5: %s (a user of the locked datastore) consumes %s; a consumer blocked behind the lock would back the queue '
                     'up for the whole hold' % (u, ', '.join(sorted(consumed))))
    # P3r: no call into the lock lane retries; P3d: every call into the lane survives the waits its callee's path accumulates
    for c in calls:
        if c['target'] in lane and c['retries']:
            p.append('P3: %s -> %s retries %d time(s) on a path to the locked datastore (a retry re-enters the lock wait)' % (
                c['caller'], c['target'], c['retries']))
            break
    added_on = _path_added(calls, set(users))
    for c in calls:
        a = added_on(c['target'])
        if a is None:
            p.append('P3: the runtime call graph has a cycle through %s (fail closed)' % c['target'])
            break
        if a and (c.get('worst_latency_ms') is None or not c.get('timeout_ms')
                  or float(c['worst_latency_ms']) + a >= float(c['timeout_ms'])):
            p.append('P3: %s -> %s would time out: worst healthy %s ms + %d ms of lock waits on its path >= its %s ms timeout' % (
                c['caller'], c['target'], c.get('worst_latency_ms'), a, c.get('timeout_ms')))
            break
    if contending > MAX_CONTENDING:
        p.append('P5: %.2f requests (every user of the locked datastore, retries included) could wait behind the lock at once '
                 '(limit %.0f)' % (contending, MAX_CONTENDING))
    ov = {'schema': OVERRIDES_SCHEMA, 'lock_timeouts': [{'datastore': d, 'lock_timeout_ms': LOCK_TIMEOUT_MS} for d in sorted(pg)]}
    if policy:
        ov['edge_policies'] = {'rule': EDGE_POLICY_RULE, 'edges': policy}
    k = {'params': {'hold_ms': HOLD_MS, 'lock_rows': LOCK_ROWS}, 'world_overrides': ov,
         'contending_max': round(contending, 3), 'wait_bound_ms': WAIT_BOUND_MS, 'datastore_users': users,
         'rule_sha256': RULE_SHA256}
    return k, p


def realized(rec, world_overrides):
    """[] when the (regenerated) planner record carries exactly the overrides' edge policy on its world edges and calls, else
    why (a planner binary that ignored edge_policies, or a world that changed under it)."""
    amp = rec.get('amplification') or {}
    wedge = {(e['from'], e['to']): e for e in amp.get('world_edges') or [] if e.get('kind') == 'sync'}
    calls = {(c['caller'], c['target']): c for c in amp.get('calls') or [] if not c.get('route')}
    out = []
    for e in ((world_overrides or {}).get('edge_policies') or {}).get('edges') or []:
        k = (e['from'], e['to'])
        w = wedge.get(k) or {}
        if w.get('retry_count') != e['retry_count'] or w.get('timeout_ms') != e['timeout_ms'] or \
                (calls.get(k) or {}).get('timeout_ms') != e['timeout_ms']:
            out.append('the regenerated world does not carry the edge policy on %s -> %s (world edge %s, call %s)' % (
                e['from'], e['to'], {x: w.get(x) for x in ('retry_count', 'timeout_ms')}, (calls.get(k) or {}).get('timeout_ms')))
    return out


# ---------------------------------------------------------------- the launch re-check (runner GO)
# Before the runner GO of any episode that concerns F04, factory_episode.runner_go_problems re-reads the staged, re-hashed
# plan and refuses unless it is exactly this bounded lane: one F04 step, the guard-first startup barrier, `arena-gate
# factory-run E2 <episode> <seed> F-PG-LOCK-CONTENTION`, the port-forward PostgreSQL route, the pinned targets.json with
# exactly this fault and these params, lock_timeout_ms on every listed datastore, the edge policy, the spec's seed.
# (Ported from the removed f04_governance.launch_problems without its lift, decision, authority and operator checks.)
SCENARIO = 'E2'
MAX_HOLD_MS = 240000
HEX = frozenset('0123456789abcdef')


def _sha_file(path):
    import hashlib
    with open(path, 'rb') as f:
        return hashlib.sha256(f.read()).hexdigest()


def _read_json(path):
    import json
    with open(path) as f:
        return json.load(f)


def is_f04(spec, run_dir=None):
    """True when this GO concerns F04 in any way: a step of family F04, or a staged invocation that names its actuator. An
    unreadable staged invocation counts as F04, so its checks (which then refuse) apply."""
    if any(isinstance(s, dict) and s.get('family') == FAMILY for s in (spec or {}).get('steps') or []):
        return True
    if run_dir:
        try:
            rc = _read_json(os.path.join(run_dir, 'config', 'RUNNER.json'))
            argv = list(rc.get('experiment_argv') or [])
            bp = os.path.join(run_dir, 'config', 'BARRIER.json')
            if os.path.lexists(bp):
                argv += list(_read_json(bp).get('experiment_argv') or [])
            return ACTUATOR in argv
        except (OSError, ValueError, AttributeError):
            return True
    return False


def guarded_argv(run_dir, rc, plan):
    """(executor argv, problems): RUNNER.json starts tools/startup_barrier.py with config/BARRIER.json and its sha256, which
    must also be the plan's staged pin; BARRIER.json carries the executor argv. F04 runs only behind the guard-first barrier."""
    ra = list(rc.get('experiment_argv') or [])
    bp = os.path.join(run_dir, 'config', 'BARRIER.json')
    if not (len(ra) == 6 and ra[1:3] == ['-I', '-B'] and os.path.basename(str(ra[3])) == 'startup_barrier.py'
            and os.path.realpath(str(ra[4])) == os.path.realpath(bp)):
        return None, ['the plan does not start the executor through the guard-first startup barrier (config/BARRIER.json)']
    bsha = _sha_file(bp)
    pin = ((plan.get('staged') or {}).get('config/BARRIER.json') or {}).get('sha256')
    if ra[5] != bsha or pin != bsha:
        return None, ['config/BARRIER.json does not re-hash to the sha256 RUNNER.json and the plan bind']
    return list(_read_json(bp).get('experiment_argv') or []), []


def launch_problems(plan_path, spec):
    """Reasons the staged inputs of this plan are not exactly the bounded F04 E2 lane for this spec ([] = they are)."""
    from .. import family_inputs as fi
    why = []
    steps = (spec or {}).get('steps') or []
    if len(steps) != 1 or not isinstance(steps[0], dict) or steps[0].get('family') != FAMILY or spec.get('executor_scenario') is not None:
        why.append('F04 runs only as a one-step F04 spec (no compound, no executor scenario token)')
    plan = _read_json(plan_path)
    run_dir = os.path.dirname(os.path.abspath(plan_path))
    rc_path = os.path.join(run_dir, 'config', 'RUNNER.json')
    if _sha_file(rc_path) != plan.get('runner_config_sha256'):
        return why + ['the staged RUNNER.json is not the one the plan hashed']
    rc = _read_json(rc_path)
    argv, why_b = guarded_argv(run_dir, rc, plan)
    if why_b:
        return why + why_b
    env = rc.get('experiment_env') or {}
    exp = plan.get('expected_episode') or {}
    if not (len(argv) == 6 and os.path.basename(str(argv[0])) == 'arena-gate' and argv[1] == 'factory-run' and argv[2] == SCENARIO
            and argv[3] == exp.get('episode_id') and argv[4] == str(spec.get('seed')) and argv[5:] == [ACTUATOR]):
        why.append('the staged invocation %r is not `arena-gate factory-run E2 <episode> <seed> %s` for this spec' % (argv[1:], ACTUATOR))
    if env.get(fi.F04_PG_ROUTE_ENV) != fi.F04_PG_ROUTE:
        why.append('the staged %s is %r, not %r: the empty route dials the datastore ClusterIP from the host and cannot reach the '
                   'episode PostgreSQL (F04-LIVE-2026-11-13-R2-INVALID)' % (fi.F04_PG_ROUTE_ENV, env.get(fi.F04_PG_ROUTE_ENV), fi.F04_PG_ROUTE))
    tp = env.get('ARENA_QUALIFY_TARGETS') or ''
    rel = os.path.relpath(os.path.realpath(tp), os.path.realpath(run_dir)) if tp else ''
    pin = ((plan.get('staged') or {}).get(rel) or {}).get('sha256')
    if not tp or rel.startswith('..') or not pin or _sha_file(tp) != pin:
        return why + ['the staged targets.json %r is not a pinned file of this plan' % tp]
    t = _read_json(tp)
    faults = ((t.get('episode') or {}).get('faults')) or {}
    if sorted(faults) != [ACTUATOR]:
        why.append('the targets name faults %r, not exactly %s' % (sorted(faults), ACTUATOR))
    prm = (faults.get(ACTUATOR) or {}).get('params')
    if prm != {'hold_ms': HOLD_MS, 'lock_rows': LOCK_ROWS} or not (0 < HOLD_MS <= MAX_HOLD_MS) or LOCK_ROWS != 1:
        why.append('the F04 params %r are not exactly {hold_ms: %d (<= %d), lock_rows: 1}' % (prm, HOLD_MS, MAX_HOLD_MS))
    world = (t.get('episode') or {}).get('world') or {}
    wo = world.get('world_overrides') or {}
    lts = wo.get('lock_timeouts')
    if wo.get('schema') != OVERRIDES_SCHEMA or not isinstance(lts, list) or not lts or any(
            not isinstance(x, dict) or not x.get('datastore') or x.get('lock_timeout_ms') != LOCK_TIMEOUT_MS for x in lts):
        why.append('the world overrides do not set lock_timeout_ms = %d on every listed datastore' % LOCK_TIMEOUT_MS)
    ep_ = wo.get('edge_policies')
    if ep_ is not None:
        edges = ep_.get('edges') if isinstance(ep_, dict) else None
        if not isinstance(ep_, dict) or ep_.get('rule') != EDGE_POLICY_RULE or not isinstance(edges, list) or any(
                not isinstance(e, dict) or e.get('retry_count') != EDGE_POLICY_RETRIES or not isinstance(e.get('timeout_ms'), int)
                or isinstance(e.get('timeout_ms'), bool) or not 0 < e['timeout_ms'] <= MAX_EDGE_POLICY_TIMEOUT_MS for e in edges):
            why.append('the world edge policy is not %s (retry_count %d, 0 < timeout_ms <= %d)' % (
                EDGE_POLICY_RULE, EDGE_POLICY_RETRIES, MAX_EDGE_POLICY_TIMEOUT_MS))
    rev = world.get('generator_sha')
    if world.get('seed') != spec.get('seed') or not (isinstance(rev, str) and len(rev) == 40 and set(rev) <= HEX):
        why.append('the staged world is not this spec seed on a named build revision')
    else:
        from .. import planner
        installed = planner.installed_release_revision()   # the build manifest's source revision (`odys setup`)
        if rev != installed:
            why.append('the staged world was generated on %s, not on the installed build revision %s' % (rev[:12], installed or '(no build)'))
    return why
