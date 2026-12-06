"""lr_f01_visibility.py: the F01 low-load target-observability rule PV-F01V-1 (stdlib only; read-only; refuse-only).

  python3 -I -B lr_f01_visibility.py <config.json> <gate.py> --rule-sha <sha256> [--family F01]
  python3 -I -B lr_f01_visibility.py --plan <lr-plan.json> --rule-sha <sha256> [--family F01]
  python3 -I -B lr_f01_visibility.py rule
      rc 0 PASS, rc 4 REFUSE, rc 5 NOT_APPLICABLE (a non-F01 family), rc 2 usage. The result JSON is printed on stdout.

Why (p61, PV1-G3 batch HALT). The F01 effect is OBSERVED only if at least one synchronous in-world call to the crashed target fails
while its single pod is gone (episode_binding.go:345-379, base.go:335). No failed call -> NOT_OBSERVED -> INVALID episode (verdict.go:85-86)
-> H27 -> HALT. Gate-A probes the crashed path with its own driver (~3.67 ops/s), so it never tests this, and the planner looks only at
the MEAN target rate (lr_preseed_feasibility_c13 B3: >= 1 sync caller). At LOW load the target may be hit in rare bursts: in lr-d2-p61
every second entry (round-robin front door, server.go:477-492) reached svc-011, once every 7.35 s, and a 2.47 s outage caught none.

This rule is a selection-only, refuse-only planner and signer criterion (P9_f01_visibility). It is NOT a Q01 / DQ threshold and changes
no runtime, gate, guard, Q01, DQ, acceptance or halt rule, and no historical record; it can only refuse more F01 candidates.

Rule PV-F01V-1 (pre-registered; RULE below, pinned by its canonical sha256 RULE_SHA256; the caller must name that sha):
  * input: the candidate's planned CONTROLLED_FAULT slot as the release's pinned lr-plan derives it from the exact candidate config
    bytes (the same binary the planner's derive_min_running runs; <gate>.release_pins(cfg) of the release's pre-seed gate), or a given
    lr-plan document (--plan, offline);
  * arrivals: the exact deterministic open-loop schedule of arena/internal/arrival/arrival.go (Schedule.Next, integer nanoseconds) of the
    slot's target_milli_rps (a steady plan; a bursty plan is refused: its window and period are not in the planner input);
  * every arrival enters the single front door and is propagated through the slot's service_configs: per-service round-robin cursors
    (server.go:477-492), every sync call once (first attempts only), the cache-origin call only on a cache miss (Bernoulli(1 - hit_ratio)
    with fixed seeds, datastore/executor.go:486 sampler.Chance), an async publish delivered at once to its queue consumer, whose single
    endpoint's sync calls then run with the same cache-origin skip and no routing (Server.Continue, server.go:245-306; async_mode
    'deliver'; the sync-only lower bound is reported beside it, never decides);
  * only an OBSERVABLE call touches the target: a synchronous call through a c<N> call slot of an in-world caller. The arena-gate effect
    observer binds only c<N> slots (config/slots.go:50-69 names ep.Calls c<N> and routing r<N>; cmd/arena-gate/run.go:424-441 copies
    only truth.Calls; fault/live/episode_binding.go:104-118 rejects any other slot, :345-379 sums the c-slot callers' counters), so a
    round-robin ROUTING call to the target (r<N>) is never seen and never counts. A target with no c-slot sync caller is REFUSED (the
    observer has no in-world workload: UNVERIFIABLE). For a routing-reached target the score that would count routing calls is reported
    beside P_obs and never decides;
  * the crash instant phi is uniform over [warm_s, horizon_s - D] (not synchronised with traffic); the effect needs >= 1 target-touching
    call in (phi, phi + D]; P_obs(D) is computed exactly (union of the intervals [t - D, t) over the touch instants t), averaged over
    the cache seeds;
  * the outage set D* is every measured F01 E2 outage (sealed journal applied_at -> removed_at; removed_at is whole-second, so each D is
    a lower bound); P_obs = MIN over D* of P_obs(D - 0.5 s) (draft 3, X32: the worst case over the outages each shortened by 0.5 s;
    the draft-2 mean over the unshifted D* is reported beside it and never decides; independent calibration review
    REPORTS-X32-CROSS-WORLD/REVIEW-PV-F01V-1-DRAFT2-CALIBRATION-X32.md 4237adee, ACCEPTED VARIANT: D* was measured on the 16-vCPU host,
    faster pod replacement can only shorten outages, and 1.30 s sits at the readiness-probe floor, worldgen/kubernetes.go:707-720);
    per_outage reports each outage_s beside the outage_evaluated_s = outage_s - 0.5 s its p_obs is computed at;
  * validity (RULE['validity'], checked mechanically on every screen, X32 review F-6 / MINOR-17): every sealed E2 F-POD-CRASH journal
    (<root>/episodes/P<n>/run/journal/*/F-POD-CRASH.json) of a root whose sealed plan context names a runtime cohort other than the
    16-vCPU one D* was measured on must show removed_at - applied_at >= VALIDITY_FLOOR_S; otherwise, or when such a journal or its
    cohort is unreadable, the rule is void and every F01 candidate is REFUSED (fail closed);
  * PASS iff P_obs >= theta (0.95); otherwise REFUSE. Fail closed: a missing / unparsable input, a binary pin mismatch, an lr-plan error,
    a schedule that is not exactly one F-POD-CRASH fault slot, a malformed world, a replica count other than 1, a call cycle, a rule sha
    that is not RULE_SHA256 (or none) and any exception inside the model are REFUSE (never PASS, never raised to the caller). A family
    other than F01 is NOT_APPLICABLE, which is never a PASS for F01.
"""
import glob, hashlib, importlib.util, json, math, os, random, re, shutil, subprocess, sys, tempfile

SCHEMA = 'lr-f01-visibility.v1'
RULE_ID = 'PV-F01V-1'
FAMILY = 'F01'
ACTUATOR = 'F-POD-CRASH'
RULE = {
    'rule_id': RULE_ID,
    'nature': 'refuse-only planner and signer criterion P9_f01_visibility; not a Q01 / DQ threshold',
    'family': FAMILY, 'actuator': ACTUATOR,
    'theta': 0.95,
    'outages': [   # D*: every measured F01 E2 outage, sealed journal F-POD-CRASH.json removed_at - applied_at (exact to the ns)
        {'case': 'lr-d2-p09', 'outage_s': 1.801707844},
        {'case': 'lr-case-p29', 'outage_s': 2.059520005},
        {'case': 'lr-d2-p43', 'outage_s': 2.429701965},
        {'case': 'lr-d2-p61', 'outage_s': 2.472662634},
        {'case': 'lr-d2-p13', 'outage_s': 3.009252734}],
    'outage_shift_s': -0.5,
    'aggregate': 'min of P_obs(D + outage_shift_s) over the outages (worst case); the mean over the unshifted outages is reported, never decides',
    'validity': 'void if any sealed 32-vCPU F01 E2 journal shows removed_at - applied_at < 1.30 s: no F01 case is then planned or signed '
                'until a superseding PV-F01V-2 whose outage set holds only 32-vCPU outages is reviewed and adopted',
    'min_target_calls_in_outage': 1,
    'crash_instant': 'uniform over [warm_s, horizon_s - D]',
    'async_mode': 'deliver',
    'observable_touch': 'a synchronous c<N>-slot call of an in-world caller (HTTP endpoint or consumer continuation); a routing r<N> call '
                        'to the target never counts; a target with no c-slot sync caller is REFUSED',
    'consumer_continuation': 'datastore, then the endpoint calls with the cache-origin skip on a hit; no routing (Server.Continue)',
    'cache_seeds': [1000, 1001, 1002, 1003],
    'horizon_s': 7200, 'warm_s': 600, 'max_call_depth': 64,
    'decision': 'PASS iff P_obs >= theta; otherwise REFUSE; every input, pin or model error REFUSE; a non-F01 family NOT_APPLICABLE',
}


def canon(x):
    return json.dumps(x, sort_keys=True, separators=(',', ':'), ensure_ascii=True)


RULE_SHA256 = hashlib.sha256(canon(RULE).encode()).hexdigest()
ROOTS = os.path.expanduser('~') + '/day9-live-roots/LOCAL-RESEARCH-V1'   # the sealed roots the validity check reads (read-only)
D_STAR_COHORT = 'kind-arena-day9-16vcpu'   # the runtime cohort every outage of D* was measured on
VALIDITY_FLOOR_S = 1.30                    # RULE['validity'] ('< 1.30 s'); the rule text is unchanged (RULE_SHA256 3be76e93)
VALIDITY_CHECK = ('MECHANICAL: on every screen (plan, and sign before and after writing), every sealed E2 F-POD-CRASH journal of a root '
                  'whose plan context runtime_cohort_id is not %s is read; an outage below %.2f s, or an unreadable journal or cohort, voids '
                  'the rule (every F01 candidate REFUSED)' % (D_STAR_COHORT, VALIDITY_FLOOR_S))
UNIT = 10 ** 12   # one request in milli-request-nanoseconds (arrival.go unitsPerRequest)
MAX_MRPS = 100000


class ModelError(Exception):
    pass


def sha(p):
    with open(p, 'rb') as f:
        return hashlib.sha256(f.read()).hexdigest()


def tool_sha():
    return sha(os.path.abspath(__file__))


# ---------------------------------------------------------------- the model (pure; the tests drive it directly)

def arrivals(segments, horizon_ns):
    """arrival.go Schedule.Next: the arrival instants (ns) in (0, horizon_ns] of a periodic piecewise-constant plan [(milli_rps, ns)]."""
    out, at, seg, carry = [], 0, 0, 0
    seg_end = segments[0][1]
    while True:
        need = UNIT - carry
        while True:
            rate = segments[seg][0]
            avail = seg_end - at
            if rate * avail >= need:
                dt = (need + rate - 1) // rate
                at += dt
                carry = rate * dt - need
                break
            need -= rate * avail
            at = seg_end
            seg = (seg + 1) % len(segments)
            seg_end = at + segments[seg][1]
        if at > horizon_ns:
            return out
        out.append(at)


class World:
    """One planned world (lr-plan service_configs) and its crashed target."""

    def __init__(self, cfgs, target, max_depth):
        if not isinstance(cfgs, dict) or not cfgs:
            raise ModelError('no service_configs')
        if target not in cfgs:
            raise ModelError('target %r is not a service of the world' % (target,))
        self.c, self.t, self.max_depth = cfgs, target, max_depth
        fd = sorted(n for n, c in cfgs.items() if ((c or {}).get('service') or {}).get('role') == 'front_door')
        if len(fd) != 1:
            raise ModelError('%d front doors %s (exactly one is modelled)' % (len(fd), fd))
        self.front_door = fd[0]
        self.consumer = {}
        for n in sorted(cfgs):
            for co in cfgs[n].get('consumers') or []:
                q = co.get('queue')
                if not isinstance(q, str) or q in self.consumer:
                    raise ModelError('queue %r has no single consumer' % (q,))
                self.consumer[q] = n
        for n in sorted(cfgs):
            eps = cfgs[n].get('endpoints')
            if not isinstance(eps, list) or len(eps) != 1 or not isinstance(eps[0], dict):
                raise ModelError('%s has %s endpoints (exactly one is modelled)' % (n, len(eps) if isinstance(eps, list) else eps))
            ep = eps[0]
            rt = ep.get('routing') or {}
            if rt.get('policy'):
                if rt['policy'] != 'round_robin' or not isinstance(rt.get('targets'), list) or not rt['targets'] \
                        or any(x not in cfgs for x in rt['targets']):
                    raise ModelError('%s routing %r is not a round_robin over world services' % (n, rt))
            for call in ep.get('calls') or []:
                k, tg = call.get('kind'), call.get('target')
                if k == 'sync':
                    if tg not in cfgs:
                        raise ModelError('%s sync call to %r: not a world service' % (n, tg))
                elif k == 'async_publish':
                    if not (isinstance(tg, str) and tg.startswith('queue:')):
                        raise ModelError('%s async_publish target %r is not queue:<name>' % (n, tg))
                else:
                    raise ModelError('%s call kind %r is not modelled' % (n, k))
            cache = ep.get('cache')
            if cache:
                hr = [op.get('hit_ratio') for op in ep.get('datastore') or [] if op.get('ref') == cache.get('datastore') and op.get('op') == 'get']
                if len(hr) != 1 or isinstance(hr[0], bool) or not isinstance(hr[0], (int, float)) or not 0.0 <= hr[0] <= 1.0:
                    raise ModelError('%s cache %r has no single get hit_ratio in [0, 1]' % (n, cache))
        # the arena-gate effect observer: the target's c<N>-slot sync callers only (episode_binding.go:104-118, :345-379)
        self.c_callers = sorted(n for n in cfgs for call in cfgs[n]['endpoints'][0].get('calls') or []
                                if call.get('kind') == 'sync' and call.get('target') == target)
        self.r_callers = sorted(n for n in cfgs if target in ((cfgs[n]['endpoints'][0].get('routing') or {}).get('targets') or []))
        if not self.c_callers:
            raise ModelError('target %s has no c<N>-slot sync caller (routing callers %s): the effect observer has no in-world workload '
                             '(UNVERIFIABLE; episode_binding.go:349-351)' % (target, self.r_callers))

    def run(self, n_arrivals, async_mode, seed, with_routing=False):
        """The OBSERVABLE (c-slot sync) calls to the target of each of n_arrivals consecutive front-door entries; with_routing: also
        the routing (r-slot) calls to it, per entry ([(observable, routing), ...])."""
        rng = random.Random(seed)
        cursor = {n: 0 for n in self.c}
        c, t, consumer, max_depth = self.c, self.t, self.consumer, self.max_depth
        routed = [0]

        def miss_of(ep):
            cache = ep.get('cache')
            if not cache:
                return None, True
            hr = [float(op['hit_ratio']) for op in ep.get('datastore') or [] if op.get('ref') == cache.get('datastore') and op.get('op') == 'get'][0]
            return cache, rng.random() >= hr

        def visit(n, depth):
            if depth > max_depth:
                raise ModelError('call depth > %d (a cycle?)' % max_depth)
            ep = c[n]['endpoints'][0]
            hits = 0
            cache, miss = miss_of(ep)
            rt = ep.get('routing') or {}
            if rt.get('policy'):
                tg = rt['targets'][cursor[n] % len(rt['targets'])]
                cursor[n] += 1
                if tg == t:
                    routed[0] += 1   # an r<N> routing call: never observed by the effect observer, never a touch
                hits += visit(tg, depth + 1)
            for call in ep.get('calls') or []:
                if call['kind'] == 'sync':
                    if cache and call['target'] == cache.get('origin') and not miss:
                        continue
                    if call['target'] == t:
                        hits += 1
                    hits += visit(call['target'], depth + 1)
                elif async_mode == 'deliver':
                    k = consumer.get(call['target'][len('queue:'):])
                    if k:
                        hits += consume(k, depth + 1)
            return hits

        def consume(k, depth):
            # Server.Continue: the consumer's endpoint datastore, then its calls with the cache-origin skip; no routing
            ep = c[k]['endpoints'][0]
            cache, miss = miss_of(ep)
            hits = 0
            for call in ep.get('calls') or []:
                if call['kind'] == 'sync':
                    if cache and call['target'] == cache.get('origin') and not miss:
                        continue
                    if call['target'] == t:
                        hits += 1
                    hits += visit(call['target'], depth + 1)
            return hits
        out = []
        for _ in range(n_arrivals):
            routed[0] = 0
            h = visit(self.front_door, 0)
            out.append((h, routed[0]) if with_routing else h)
        return out


def coverage(times, d, a, b):
    """The exact share of phi in [a, b] with >= 1 instant of the sorted times in (phi, phi + d]: |U [t - d, t) n [a, b]| / (b - a)."""
    cov, cs, ce = 0.0, None, None
    for x in times:
        s, e = max(x - d, a), min(x, b)
        if e <= s:
            continue
        if ce is None or s > ce:
            if ce is not None:
                cov += ce - cs
            cs, ce = s, e
        elif e > ce:
            ce = e
    if ce is not None:
        cov += ce - cs
    return cov / (b - a)


def judge_slot(slot, rule=RULE):
    """The rule on one planned CONTROLLED_FAULT slot (an lr-plan slot dict). Returns the result body (verdict, p_obs, breakdown, model).
    Raises ModelError / any exception on a model problem (screen() turns every one into REFUSE)."""
    if not isinstance(slot, dict):
        raise ModelError('the fault slot is not a record')
    cf = slot.get('controlled_fault') or {}
    if cf.get('actuator_id') != ACTUATOR or (cf.get('params') or {}) != {'pod_count': 1}:
        raise ModelError('the fault slot is %r %r, not %s pod_count 1' % (cf.get('actuator_id'), cf.get('params'), ACTUATOR))
    base, peak = slot.get('target_milli_rps'), slot.get('target_peak_milli_rps')
    for v in (base, peak):
        if isinstance(v, bool) or not isinstance(v, int) or not 1 <= v <= MAX_MRPS:
            raise ModelError('target rate %r milli-rps is not an integer in [1, %d]' % (v, MAX_MRPS))
    if peak != base:
        raise ModelError('a bursty plan (%d / %d milli-rps): its window and period are not in the planner input (fail closed)' % (peak, base))
    cfgs, target = slot.get('service_configs'), cf.get('target_service')
    reps = {}
    for x in slot.get('runtime_containers_by_deployment') or []:
        name, _, v = str(x).partition('=')
        r, _, n = v.partition('x')
        reps[name] = (int(r), int(n))
    if not isinstance(cfgs, dict) or any(reps.get(n, (None,))[0] != 1 for n in cfgs):
        raise ModelError('every world service must run exactly one replica (per-replica cursors are not modelled): %s'
                         % sorted((n, reps.get(n)) for n in (cfgs or {}) if reps.get(n, (None,))[0] != 1)[:6])
    w = World(cfgs, target, rule['max_call_depth'])
    horizon, warm = float(rule['horizon_s']), float(rule['warm_s'])
    ts = [x / 1e9 for x in arrivals([(base, 10 ** 9)], int(rule['horizon_s']) * 10 ** 9)]
    if not ts:
        raise ModelError('no arrival within the horizon')
    ds = [float(o['outage_s']) + float(rule['outage_shift_s']) for o in rule['outages']]
    ds_unshifted = [float(o['outage_s']) for o in rule['outages']]
    if not ds or any(not 0.0 < d < horizon - warm for d in ds):
        raise ModelError('the outage set %r is empty or out of range' % ds)
    modes = {}
    routing = None
    for mode in (rule['async_mode'], 'sync_only'):
        per_d = {i: 0.0 for i in range(len(ds))}
        per_d0 = {i: 0.0 for i in range(len(ds))}   # draft 3: the unshifted outages, informational only (the draft-2 mean)
        touch_frac, calls_per_entry, max_gap = 0.0, 0.0, 0.0
        for seed in rule['cache_seeds']:
            pairs = w.run(len(ts), mode, seed, with_routing=True)
            calls = [h for h, _ in pairs]
            if mode == rule['async_mode'] and w.r_callers:   # informational only: the score if routing calls were observed
                rt_touch = [t_ for t_, (h, r) in zip(ts, pairs) if h + r >= rule['min_target_calls_in_outage']]
                routing = routing or {i: 0.0 for i in range(len(ds))}
                for i, d in enumerate(ds):
                    routing[i] += coverage(rt_touch, d, warm, horizon - d) / len(rule['cache_seeds'])
            touch = [t_ for t_, h in zip(ts, calls) if h >= rule['min_target_calls_in_outage']]
            touch_frac += sum(1 for h in calls if h) / len(calls) / len(rule['cache_seeds'])
            calls_per_entry += sum(calls) / len(calls) / len(rule['cache_seeds'])
            inner = [x for x in touch if x >= warm]
            gaps = [b_ - a_ for a_, b_ in zip(inner, inner[1:])]
            max_gap = max(max_gap, max(gaps) if gaps else horizon)
            for i, d in enumerate(ds):
                per_d[i] += coverage(touch, d, warm, horizon - d) / len(rule['cache_seeds'])
            for i, d in enumerate(ds_unshifted):
                per_d0[i] += coverage(touch, d, warm, horizon - d) / len(rule['cache_seeds'])
        modes[mode] = {'p_obs': min(per_d.values()), 'p_obs_mean_shifted': sum(per_d.values()) / len(ds),
                       'p_obs_draft2_mean_unshifted': sum(per_d0.values()) / len(ds), 'per_d': per_d, 'touching_entry_fraction': touch_frac,
                       'target_calls_per_entry': calls_per_entry, 'max_touch_gap_s': max_gap}
    dec, lo = modes[rule['async_mode']], modes['sync_only']
    p = dec['p_obs']
    verdict = 'PASS' if round(p, 9) >= rule['theta'] else 'REFUSE'
    reasons = [] if verdict == 'PASS' else [
        'P_obs = %.4f < theta %g: P(>= 1 observable c-slot call to the crashed target %s within a measured outage); the target is touched '
        'by %.1f%% of the entries at %.3f rps (largest gap between touches %.2f s)' % (p, rule['theta'], target, 100 * dec['touching_entry_fraction'],
                                                                                     base / 1000.0, dec['max_touch_gap_s'])]
    p_route = sum(routing.values()) / len(ds) if routing else None
    if verdict != 'PASS' and w.r_callers:
        reasons.append('the target is reached through routing slot(s) of %s, which the effect observer never sees: counting them would give '
                       '%.4f; only the observable c-slot callers %s count' % (w.r_callers, p_route, w.c_callers))
    return {'verdict': verdict, 'p_obs': round(p, 6), 'theta': rule['theta'], 'reasons': reasons,
            # X32 review F-12 / science MINOR-15: p_obs is computed at outage_evaluated_s (= outage_s + outage_shift_s), not at outage_s
            'per_outage': [{'case': o['case'], 'outage_s': o['outage_s'], 'outage_evaluated_s': round(ds[i], 9), 'p_obs': round(dec['per_d'][i], 6),
                            'p_obs_sync_only': round(lo['per_d'][i], 6)} for i, o in enumerate(rule['outages'])],
            'p_obs_sync_only_lower_bound': round(lo['p_obs'], 6),
            'informational_never_decides': {'mean_shifted': round(dec['p_obs_mean_shifted'], 6),
                                            'draft2_mean_unshifted': round(dec['p_obs_draft2_mean_unshifted'], 6)},
            'routing': {'routing_callers': w.r_callers, 'observable_c_slot_callers': w.c_callers,
                        'p_obs_if_routing_were_observed': None if p_route is None else round(p_route, 6)},
            'model': {'production_id': slot.get('production_id'), 'target_service': target, 'front_door': w.front_door,
                      'target_milli_rps': base, 'load_profile': slot.get('load_profile'), 'async_provider': slot.get('async_provider'),
                      'world_bundle_sha256': slot.get('scheduled_world_bundle_sha256'),
                      'planner_target_expected_rps': cf.get('target_expected_rps'), 'arrivals': len(ts),
                      'async_mode': rule['async_mode'],
                      'touching_entry_fraction': round(dec['touching_entry_fraction'], 6),
                      'target_calls_per_entry': round(dec['target_calls_per_entry'], 6),
                      'target_calls_per_entry_sync_only': round(lo['target_calls_per_entry'], 6),
                      'max_touch_gap_s': round(dec['max_touch_gap_s'], 6)}}


def fault_slot(plan, family):
    """The one CONTROLLED_FAULT slot of an lr-plan document. (slot, None) or (None, NOT_APPLICABLE reason) for a non-F01 family."""
    if not isinstance(plan, dict) or plan.get('schema') != 'lr-plan.v1' or not isinstance(plan.get('slots'), list):
        raise ModelError('not an lr-plan.v1 document')
    f = [s for s in plan['slots'] if isinstance(s, dict) and s.get('episode_mode') == 'CONTROLLED_FAULT']
    if len(f) != 1:
        raise ModelError('%d CONTROLLED_FAULT slots (exactly one)' % len(f))
    act = (f[0].get('controlled_fault') or {}).get('actuator_id')
    if family != FAMILY:
        return None, 'family %r (fault slot %r) is not F01: PV-F01V-1 does not apply (never a PASS for F01)' % (family, act)
    if act != ACTUATOR:
        raise ModelError('an F01 call whose fault slot is %r, not %s' % (act, ACTUATOR))
    return f[0], None


# ---------------------------------------------------------------- inputs (the release's pinned lr-plan on the exact bytes)

def load_gate(gate_path):
    s = importlib.util.spec_from_file_location('f01v_gate_%s' % sha(gate_path)[:12], gate_path)
    m = importlib.util.module_from_spec(s)
    s.loader.exec_module(m)
    return m


def lr_plan(cfg_path, gate_path, inputs):
    """The release's pinned lr-plan on a private copy of the exact config bytes. Returns the parsed document; fills inputs."""
    raw = open(cfg_path, 'rb').read()
    cfg = json.loads(raw)
    inputs['config_sha256'] = hashlib.sha256(raw).hexdigest()
    inputs['gate_sha256'] = sha(gate_path)
    gate = load_gate(gate_path)
    if not hasattr(gate, 'release_pins'):
        raise ModelError('the gate %s pins no release (the C12 gate): F01 is screened only under a release with its own record' % gate_path)
    rp = gate.release_pins(cfg)
    rel = rp.get('release')
    if not rel:
        raise ModelError('the config is a %s config: F01 is screened only under a release with its own record (C12 F01 is BLOCKED)' % rp.get('name'))
    lp = rel['record']['helpers']['lr-plan']
    afp, afp_sha = rp['afp']
    for p, want in ((lp['path'], lp['sha256']), (afp, afp_sha)):
        if not os.path.isfile(p) or sha(p) != want:
            raise ModelError('%s is not its pin %s' % (p, str(want)[:12]))
    inputs.update(release_name=rel['name'], release_revision=rp.get('revision'), lr_plan_sha256=lp['sha256'],
                  arena_factory_production_sha256=afp_sha)
    with tempfile.TemporaryDirectory(prefix='f01v-') as d:
        os.chmod(d, 0o700)
        cp = d + '/config.json'
        with open(cp, 'wb') as f:
            f.write(raw)
        os.chmod(cp, 0o600)
        env = dict(os.environ)
        env['ARENA_MINIO_IMAGE_CONTRACT'] = cfg.get('minio_image_contract') or ''
        r = subprocess.run([lp['path'], cp, afp], capture_output=True, timeout=600, env=env)
    if r.returncode != 0:
        raise ModelError('lr-plan rc %d: %s' % (r.returncode, r.stderr.decode(errors='replace').strip()[-400:]))
    inputs['lr_plan_output_sha256'] = hashlib.sha256(r.stdout).hexdigest()
    plan = json.loads(r.stdout)
    if plan.get('config_sha256') != inputs['config_sha256']:
        raise ModelError('lr-plan evaluated other bytes (%s) than the config (%s)' % (str(plan.get('config_sha256'))[:12], inputs['config_sha256'][:12]))
    return plan


def _ns(t):
    """An RFC 3339 UTC instant (fraction up to ns) as integer nanoseconds."""
    m = re.fullmatch(r'(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z', str(t))
    if not m:
        raise ValueError('not an RFC 3339 UTC instant: %r' % (t,))
    import datetime
    s = int(datetime.datetime.strptime(m.group(1), '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc).timestamp())
    return s * 10 ** 9 + int((m.group(2) or '0').ljust(9, '0'))


def validity_problems(roots=None):
    """RULE['validity'] (X32 review F-6 / science MINOR-17), mechanically: [] while it holds. Every sealed E2 F-POD-CRASH journal under
    roots whose stage's sealed plan context names a runtime cohort other than D_STAR_COHORT must show removed_at - applied_at >=
    VALIDITY_FLOOR_S. An unreadable roots directory, cohort or journal is a problem (fail closed)."""
    roots = roots or ROOTS
    if not os.path.isdir(roots):
        return ['the sealed roots %s are not readable (fail closed)' % roots]
    why = []
    for jp in sorted(glob.glob(os.path.join(roots, '*', 'episodes', 'P*', 'run', 'journal', '*', ACTUATOR + '.json'))):
        stage = jp.split(os.sep + 'run' + os.sep + 'journal' + os.sep)[0]
        try:
            cohort = json.load(open(os.path.join(stage, 'plan', 'context.json')))['runtime_cohort_id']
        except (OSError, ValueError, KeyError, TypeError) as e:
            why.append('%s: the runtime cohort is unreadable (%s)' % (os.path.relpath(stage, roots), type(e).__name__))
            continue
        if cohort == D_STAR_COHORT:
            continue
        try:
            j = json.load(open(jp))
            d = (_ns(j['removed_at']) - _ns(j['applied_at'])) / 1e9
        except (OSError, ValueError, KeyError, TypeError) as e:
            why.append('%s: the %s journal is unreadable (%s)' % (os.path.relpath(jp, roots), cohort, type(e).__name__))
            continue
        if d < VALIDITY_FLOOR_S:
            why.append('%s: a sealed %s F01 E2 outage of %.3f s < %.2f s' % (os.path.relpath(jp, roots), cohort, d, VALIDITY_FLOOR_S))
    return why


def screen(config_path=None, gate_path=None, plan_path=None, rule_sha256=None, family=FAMILY):
    """PV-F01V-1 on one candidate: (config + gate) or an lr-plan document. Never raises: every problem is REFUSE with its reason."""
    out = {'schema': SCHEMA, 'rule_id': RULE_ID, 'rule_sha256': RULE_SHA256, 'rule_sha256_requested': rule_sha256, 'theta': RULE['theta'],
           'family': family, 'verdict': 'REFUSE', 'p_obs': None, 'per_outage': [], 'reasons': [], 'inputs': {}}
    _screen(out, config_path, gate_path, plan_path, rule_sha256, family)
    out['pass_for_f01'] = out['verdict'] == 'PASS' and family == FAMILY
    return out


def _screen(out, config_path, gate_path, plan_path, rule_sha256, family):
    try:
        out['tool_sha256'] = tool_sha()
        inputs = out['inputs']
        if config_path is not None:
            inputs.update(config=os.path.abspath(config_path), gate=os.path.abspath(gate_path) if gate_path else None)
        if plan_path is not None:
            inputs['plan'] = os.path.abspath(plan_path)
        if rule_sha256 != RULE_SHA256:
            out['reasons'].append('the rule is not pinned: requested sha256 %r is not the %s rule %s (fail closed)' % (rule_sha256, RULE_ID, RULE_SHA256))
            return
        if (config_path is None) == (plan_path is None) or (config_path is not None and not gate_path):
            raise ModelError('name exactly one input: <config> <gate> or --plan <lr-plan.json>')
        if plan_path is not None:
            raw = open(plan_path, 'rb').read()
            inputs['lr_plan_output_sha256'] = hashlib.sha256(raw).hexdigest()
            plan = json.loads(raw)
        else:
            plan = lr_plan(config_path, gate_path, inputs)
        inputs['schedule_sha256'] = plan.get('schedule_sha256') if isinstance(plan, dict) else None
        slot, na = fault_slot(plan, family)
        if na:
            out.update(verdict='NOT_APPLICABLE', reasons=[na])
            return
        vw = validity_problems()   # X32 review F-6 / MINOR-17: RULE['validity'], mechanically, before any F01 verdict
        out['validity'] = {'check': VALIDITY_CHECK, 'roots': ROOTS, 'problems': vw}
        if vw:
            out['reasons'] = ['%s is void (RULE validity): %s; no F01 case is planned or signed until a superseding PV-F01V-2 is adopted'
                              % (RULE_ID, '; '.join(vw)[:1200])]
            return
        out.update(judge_slot(slot))
    except Exception as e:   # fail closed on every input / pin / model problem (never raised to the planner)
        out.update(verdict='REFUSE', p_obs=None, per_outage=[], reasons=['%s: %s (fail closed)' % (type(e).__name__, str(e)[:600])])


RC = {'PASS': 0, 'REFUSE': 4, 'NOT_APPLICABLE': 5}


def main(a):
    if a == ['rule']:
        print(json.dumps({'rule': RULE, 'rule_sha256': RULE_SHA256, 'tool_sha256': tool_sha()}, indent=1, sort_keys=True))
        return 0
    opts, pos, i = {}, [], 0
    while i < len(a):
        if a[i] in ('--rule-sha', '--family', '--plan') and i + 1 < len(a):
            opts[a[i]] = a[i + 1]
            i += 2
        elif a[i].startswith('--'):
            print(__doc__)
            return 2
        else:
            pos.append(a[i])
            i += 1
    if not ((len(pos) == 2 and '--plan' not in opts) or (not pos and '--plan' in opts)):
        print(__doc__)
        return 2
    r = screen(config_path=pos[0] if pos else None, gate_path=pos[1] if pos else None, plan_path=opts.get('--plan'),
               rule_sha256=opts.get('--rule-sha'), family=opts.get('--family', FAMILY))
    print(json.dumps(r, indent=1, sort_keys=True))
    return RC.get(r['verdict'], 4)


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
