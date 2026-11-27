"""C13 F03 (SERVICE_ERROR / F-ERROR-RATE) traffic budget: the frozen M-1 v2.1 budget plus a call-graph retry bound for F03 only.

evaluate(plan, factors, step) -> the frozen lr_traffic_budget.evaluate output (that file is loaded unchanged and pinned by sha256
aa4674dc), in which every CONTROLLED_FAULT slot of family SERVICE_ERROR has its GATE_A and E2 stages re-predicted as below.
A plan without an F03 slot returns the frozen output object itself: every non-F03 evaluation is byte-identical to v2.1.

Why (C13 lane f03 REPORT.md section 1): the v2.1 GATE_A retry term max(L x 0.2763, 27.72) carries an absolute floor of
1.2 x 23.1 rps measured on one HEALTHY_NORMAL diagnostic world (F03-a2: 18.4 rps into the target, L = 100). The floor rests on the
premise that Gate-A qualification adds roughly absolute load; for the F03 retry series that premise is false: the Gate-A prober is
one sequential GET of the target that never retries (fault/live/ledger.go Drive, worldgen/probe_amplification.go), and the
intervention fails the target before any downstream call (server/server.go serveEndpoint), so every F03 retry comes from the
world's own callers of the target and their ancestors. The floor is therefore replaced, for F03 only, by an upper bound derived
from the world's own call graph; every ceiling, the 0.9 margin, the 1.2 multiplier, the 1.15 rps target floor, the planner's 1.25
calibration stress and the guard itself are unchanged.

The bound (every quantity per front-door request; runtime facts cited):
- Multiplicities are a port of worldgen.evaluateRequestAmplification (request_amplification.go:316-481); the port must reproduce
  the plan's own HTTPMultiplicity, ExecutionMultiplicity and QueueMultiplicity (|delta| <= 1e-9 + 1e-9 x value) or the slot is
  REFUSED (fail closed: the bound is only as good as the call graph it is computed on).
- Cold cache: every cache-origin call executes (factor 1), the generator's own upper-bound convention (probe_amplification.go).
  Over any window the per-request counts are then deterministic, so the only rate variable left is the front-door arrival
  process, which the frozen planned peak max(lambda x ingress_burst, lambda + 0.15) already carries.
- FAIL = the target plus every service with a sync call or a route into FAIL (fixed point; any call, required or optional, so a
  superset of the services that can fail because of the fault). Errors are decided per attempt (server.go applyIntervention:
  trace id + span id, DBLV-001): an attempt into the target fails with probability p = error_ppm / 1e6, independently.
- Failure probabilities (union bound): qS(n) / qF(n) = probability that one execution of n fails inside a retry subtree / on the
  first-attempt path; qS(target) = qF(target) = p; for n in FAIL, qS(n) = min(1, sum over routes avg qS + sum over required sync
  calls into FAIL f x qS(t)), qF(n) the same with f x qF(t) x qS(t)^c (a first-path call fails only if all c + 1 attempts fail).
- Two execution layers per service: F = first-attempt-path executions, S = executions inside a retry subtree.
  sync call s -> t (factor f, retries.count c):  F(t) += F(s) f;  S(t) += S(s) f;  if t in FAIL: e = qF(t) x sum_{k<c} qS(t)^k
  (the expected retries of one first-path call), RETRY += F(s) f e and S(t) += F(s) f e. A retry attempt and its subtree are
  retried no further (downstream.go:321-355, retrybudget.go DBLV-001), so only first-path calls into FAIL can carry the
  attempt="retry" label the guard counts (downstream.go:357, metrics.go:266-273).
  route s -> t (k targets): F(t) += F(s)/k; S(t) += S(s)/k; routes are never retried (server.go executeRouting: no Retries).
  publish s -> q (consumer k): the retry-subtree mark does not cross a queue (queue.go: only a redelivery, attempt > 1, is a
  subtree), so every publish, from F or S, starts a first-path consumption: Fc(k) += F(s) + S(s); a consumer in FAIL is
  redelivered inside a subtree while it fails, at most on_error.retry times: Sc(k) += (F(s) + S(s)) x qF(k) x sum_{j<r} qS(k)^j.
  Publishes run before the sync calls of the same execution (server.go executeCallsSkipping), so a failing execution still
  publishes; the bound takes every execution to publish.
- RETRY_PER_ENTRY(p) = the sum above; EXTRA_HTTP_PER_ENTRY(p) = the HTTP executions of the propagation minus the healthy
  cold-cache HTTP multiplicity (the extra internal HTTP load the retries and their subtrees cause).
Two tiers:
  WORST  = the propagation at p = 1 (every attempt into FAIL fails; qF = qS = 1 on FAIL, e = c): a bound on EVERY realisation,
           for every error_ppm rung (per front-door request; only the arrival rate is left, carried by the planned peak).
  EXPECT = the propagation at the scheduled rung p: an upper bound on the EXPECTED values (union bound, per-attempt independence).
Stage predictions for an F03 slot (U = factors.uncertainty_multiplier, required to be 1.2; peak_k = the frozen planned peak
max(lambda x ingress_burst_k, lambda + 0.15); k = GATE_A, E2):
  retry_k      = max(L x retry_per_load_k, U x peak_k x RETRY_PER_ENTRY(WORST))     GATE_A: replaces the absolute 27.72 floor;
                                                                                     E2: stricter than (or equal to) v2.1
  internal_k   = max(frozen internal_k, L + P_k + U x peak_k x EXTRA_HTTP_PER_ENTRY(EXPECT))   stricter than v2.1 (the v2.1 E2
                 F03 factor 1.2 came from one F03 E2 capture without retry telemetry); P_GATE_A = 4 rps x the cold-cache HTTP
                 executions of one probe entering at the target (worldgen/probe_amplification.go: GateAProbeIntervalMs 250, every
                 lookup a miss), added to the retry load; P_E2 = 0 (no probe in an episode)
  cumulative_k = frozen cumulative_k + U x peak_k x EXTRA_HTTP_PER_ENTRY(EXPECT) x 240 s   stricter (the fault-active window)
  trace_k      = cumulative_k x spans_per_request                                    as frozen
  ingress, queue and E1: unchanged. Every metric keeps the frozen ok rule (predicted <= 0.9 x ceiling).
The only term that can be lower than v2.1 is the GATE_A retry floor, and it is replaced by a worst-case bound, not by a fit.
The slot row gains 'f03_callgraph' (both tiers, FAIL, the contributing edges and the model check).
"""
import hashlib, importlib.util, json, os, sys

SCHEMA = 'lr-traffic-budget.v2.2-f03'
FROZEN_NAME = 'lr_traffic_budget.py'
FROZEN_SHA256 = 'aa4674dc20cc244db8c8aaf42d75f98dac7d8af059d9777ee0dcc8ac1fe74344'
F03_FAMILY = 'SERVICE_ERROR'
U_REQUIRED = 1.2
FAULT_ACTIVE_S = 240.0   # authority contracts.fault_active_seconds (also lr_traffic_budget.FAULT_ACTIVE_S)
TOL_ABS, TOL_REL = 1e-9, 1e-9
F03_STAGES = ('GATE_A', 'E2')
PROBE_RPS_MAX = 1000.0 / 250.0   # worldgen.GateAProbeIntervalMs 250: one sequential prober, zero-latency maximum


def _sha(p):
    return hashlib.sha256(open(p, 'rb').read()).hexdigest()


def _frozen_path():
    here = os.path.dirname(os.path.abspath(__file__))
    for p in (os.path.join(here, FROZEN_NAME), os.path.join(here, '..', 'traffic', FROZEN_NAME)):
        if os.path.isfile(p):
            return os.path.abspath(p)
    raise RuntimeError('the frozen %s is not next to %s' % (FROZEN_NAME, __file__))


def load_frozen():
    p = _frozen_path()
    if _sha(p) != FROZEN_SHA256:
        raise RuntimeError('%s is not the frozen M-1 v2.1 budget %s' % (p, FROZEN_SHA256[:12]))
    spec = importlib.util.spec_from_file_location('lr_traffic_budget_frozen', p)
    m = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(m)
    return m


ltb = load_frozen()


class ModelError(Exception):
    pass


def graph(cfgs):
    """Nodes of the generated world: a port of worldgen.buildAmpNode restricted to what the bound needs, plus retries and the
    consumer redelivery count. Refuses whatever the generator's model refuses (multiple endpoints, unknown call kinds, ...)."""
    nodes = {}
    for name, c in cfgs.items():
        eps = c.get('endpoints') or []
        if len(eps) != 1:
            raise ModelError('service %s has %d endpoints (the model covers single-endpoint services)' % (name, len(eps)))
        ep = eps[0]
        cache = ep.get('cache')
        hit = None
        for op in ep.get('datastore') or []:
            if cache and op.get('ref') == cache.get('datastore') and op.get('op') == 'get':
                if hit is not None:
                    raise ModelError('service %s has multiple cache lookups' % name)
                hit = float(op.get('hit_ratio') or 0.0)
        if cache and hit is None:
            raise ModelError('service %s cache has no lookup' % name)
        calls, origin_seen = [], False
        for ci, call in enumerate(ep.get('calls') or []):
            kind = call.get('kind')
            if kind == 'sync':
                f = 1.0
                if cache and call['target'] == cache.get('origin'):
                    if origin_seen:
                        raise ModelError('service %s has multiple origin calls' % name)
                    origin_seen, f = True, 1.0 - hit
                cnt = int(((call.get('retries') or {}).get('count')) or 0)
                if cnt < 0:
                    raise ModelError('service %s call to %s has a negative retry count' % (name, call['target']))
                calls.append({'sync': True, 'target': call['target'], 'factor': f, 'retries': cnt, 'required': bool(call.get('required')),
                              'slot': 'c%d' % ci})
            elif kind == 'async_publish':
                t = call.get('target') or ''
                if not t.startswith('queue:') or len(t) <= 6:
                    raise ModelError('service %s publish target %r is not a queue' % (name, t))
                calls.append({'sync': False, 'queue': t[6:]})
            else:
                raise ModelError('service %s call kind %r is not modelled' % (name, kind))
        routing = ep.get('routing') or {}
        routes = []
        if routing.get('policy'):
            if routing['policy'] != 'round_robin' or not routing.get('targets'):
                raise ModelError('service %s routing %r is not modelled' % (name, routing.get('policy')))
            routes = list(routing['targets'])
        consumes = {}
        for cons in c.get('consumers') or []:
            consumes[cons['queue']] = int(((cons.get('on_error') or {}).get('retry')) or 0)
        nodes[name] = {'calls': calls, 'routes': routes, 'consumes': consumes}
    consumer = {}
    for n in sorted(nodes):
        for q in nodes[n]['consumes']:
            if q in consumer:
                raise ModelError('queue %s has two consumers' % q)
            consumer[q] = n
    succ, indeg = {n: [] for n in nodes}, {n: 0 for n in nodes}
    for n in sorted(nodes):
        v = nodes[n]
        tos = list(v['routes'])
        for c in v['calls']:
            if c['sync']:
                tos.append(c['target'])
            elif c['queue'] in consumer:
                tos.append(consumer[c['queue']])
            else:
                raise ModelError('service %s publishes to queue %s with no consumer' % (n, c['queue']))
        for t in tos:
            if t not in nodes:
                raise ModelError('service %s calls missing %s' % (n, t))
            succ[n].append(t)
            indeg[t] += 1
    order, ready = [], sorted(n for n in nodes if indeg[n] == 0)
    while ready:
        ready.sort()
        n = ready.pop(0)
        order.append(n)
        for t in succ[n]:
            indeg[t] -= 1
            if indeg[t] == 0:
                ready.append(t)
    if len(order) != len(nodes):
        raise ModelError('the request graph contains a cycle')
    return nodes, consumer, order


def multiplicities(nodes, consumer, order, entries, cold=False):
    """worldgen.evaluateRequestAmplification multiplicities (expected, or cold cache)."""
    http = {n: 0.0 for n in nodes}
    execm = {n: 0.0 for n in nodes}
    qm = {}
    for e in entries:
        if e not in nodes:
            raise ModelError('traffic entry %s is not a service' % e)
        http[e] += 1.0 / len(entries)
    for n in order:
        v = nodes[n]
        ex = http[n] + sum(qm.get(q, 0.0) for q in v['consumes'])
        execm[n] = ex
        for t in v['routes']:
            http[t] += http[n] / len(v['routes'])
        for c in v['calls']:
            if c['sync']:
                http[c['target']] += ex * (1.0 if cold else c['factor'])
            else:
                qm[c['queue']] = qm.get(c['queue'], 0.0) + ex
    return http, execm, qm


def fail_set(nodes, target):
    fail, changed = {target}, True
    while changed:
        changed = False
        for n, v in nodes.items():
            if n in fail:
                continue
            if any(t in fail for t in v['routes']) or any(c['sync'] and c['target'] in fail for c in v['calls']):
                fail.add(n)
                changed = True
    return fail


def fail_probabilities(nodes, order, fail, target, p, cold):
    """Per-execution failure probabilities of every service in FAIL at error rate p (per attempt, independent: server.go
    applyIntervention keys the decision on trace id + span id): qS in a retry subtree (no retries), qF on the first-attempt path.
    A service fails when a route target or a required sync call fails (server.go:400-416); union bound over its calls.
    p = 1 (the WORST tier) takes every service of FAIL to fail on every attempt, also one whose only calls into FAIL are optional
    (a superset of what the runtime does: an optional failure only degrades the response)."""
    if p >= 1.0:
        one = {n: (1.0 if n in fail else 0.0) for n in nodes}
        return one, dict(one)
    qS, qF = {n: 0.0 for n in nodes}, {n: 0.0 for n in nodes}
    for n in reversed(order):
        if n == target:
            qS[n] = qF[n] = p
            continue
        if n not in fail:
            continue
        v = nodes[n]
        sS = sF = 0.0
        if v['routes']:
            sS += sum(qS[r] for r in v['routes']) / len(v['routes'])
            sF += sum(qF[r] for r in v['routes']) / len(v['routes'])
        for c in v['calls']:
            if c['sync'] and c['required'] and c['target'] in fail:
                f = 1.0 if cold else c['factor']
                sS += f * qS[c['target']]
                sF += f * qF[c['target']] * qS[c['target']] ** c['retries']
        qS[n], qF[n] = min(1.0, sS), min(1.0, sF)
    return qS, qF


def bound(nodes, consumer, order, entries, target, p=1.0, cold=True):
    """The two-layer retry / extra-HTTP propagation (module docstring). p = 1, cold: the worst case of every realisation (every
    attempt into FAIL fails, every lookup misses); p < 1: the expected values at error rate p. Per front-door request."""
    if target not in nodes:
        raise ModelError('target %s is not a service of the world' % target)
    if not 0.0 < p <= 1.0:
        raise ModelError('error rate %r outside (0, 1]' % p)
    fail = fail_set(nodes, target)
    qS, qF = fail_probabilities(nodes, order, fail, target, p, cold)
    Fh = {n: 0.0 for n in nodes}
    Sh = {n: 0.0 for n in nodes}
    Fc = {n: 0.0 for n in nodes}
    Sc = {n: 0.0 for n in nodes}
    for e in entries:
        Fh[e] += 1.0 / len(entries)
    retry, edges = 0.0, []
    for n in order:
        v = nodes[n]
        F, S = Fh[n] + Fc[n], Sh[n] + Sc[n]
        for t in v['routes']:
            Fh[t] += Fh[n] / len(v['routes'])
            Sh[t] += Sh[n] / len(v['routes'])
        for c in v['calls']:
            if c['sync']:
                t = c['target']
                f = 1.0 if cold else c['factor']
                Fh[t] += F * f
                Sh[t] += S * f
                if t in fail and c['retries'] > 0:
                    er = qF[t] * sum(qS[t] ** k for k in range(c['retries']))   # expected retries of one first-path call
                    r = F * f * er
                    retry += r
                    Sh[t] += r
                    edges.append({'caller': n, 'call_slot': c['slot'], 'target': t, 'first_path_rate_per_entry': round(F * f, 6),
                                  'retries_count': c['retries'], 'retry_per_entry': round(r, 6), 'required': c['required']})
            else:
                k = consumer[c['queue']]
                Fc[k] += F + S
                red = nodes[k]['consumes'].get(c['queue'], 0)
                if k in fail and red:
                    Sc[k] += (F + S) * qF[k] * sum(qS[k] ** j for j in range(red))
    base, _, _ = multiplicities(nodes, consumer, order, entries, cold=cold)
    extra = sum(Fh[n] + Sh[n] for n in nodes) - sum(base.values())
    probe_http, _, _ = multiplicities(nodes, consumer, order, [target], cold=True)
    edges.sort(key=lambda e: -e['retry_per_entry'])
    return {'fail_set': sorted(fail), 'p': p, 'cache': 'cold' if cold else 'expected', 'retry_per_entry': retry,
            'extra_http_per_entry': max(0.0, extra), 'edges': edges, 'probe_http_per_probe': sum(probe_http.values())}


def _close(a, b):
    return abs(a - b) <= TOL_ABS + TOL_REL * max(abs(a), abs(b))


def slot_bound(slot):
    """The bound of one F03 slot from its lr-plan service_configs, after the model check against the plan's amplification."""
    amp = slot.get('amplification') or {}
    cfgs = slot.get('service_configs')
    if not isinstance(cfgs, dict) or not cfgs:
        raise ModelError('the plan slot carries no service_configs')
    entries = amp.get('Entries')
    if not entries:
        raise ModelError('the plan slot carries no amplification Entries')
    nodes, consumer, order = graph(cfgs)
    http, execm, qm = multiplicities(nodes, consumer, order, entries)
    bad = []
    for name, mine, theirs in (('HTTPMultiplicity', http, amp.get('HTTPMultiplicity') or {}),
                               ('ExecutionMultiplicity', execm, amp.get('ExecutionMultiplicity') or {}),
                               ('QueueMultiplicity', qm, amp.get('QueueMultiplicity') or {})):
        for k in sorted(set(mine) | set(theirs)):
            if not _close(mine.get(k, 0.0), float(theirs.get(k, 0.0))):
                bad.append('%s[%s] port %.9g plan %.9g' % (name, k, mine.get(k, 0.0), float(theirs.get(k, 0.0))))
    if bad:
        raise ModelError('call-graph port disagrees with the generator: ' + '; '.join(bad[:4]))
    cf = slot.get('controlled_fault') or {}
    t = cf.get('target_service')
    ppm = (cf.get('params') or {}).get('error_ppm')
    if not isinstance(ppm, (int, float)) or not 0 < ppm <= 1000000:
        raise ModelError('the slot carries no scheduled error_ppm in (0, 1e6] (%r)' % ppm)
    worst = bound(nodes, consumer, order, entries, t, 1.0, True)
    expect = bound(nodes, consumer, order, entries, t, ppm / 1e6, True)
    return {'target': t, 'error_ppm': ppm, 'worst': worst, 'expected': expect,
            'model_check': 'PASS: HTTP/Execution/Queue multiplicities equal the plan amplification (%d services)' % len(nodes)}


def _metric(v, c):
    lim = ltb.MARGIN * ltb.CEILINGS[c]
    return {'predicted': round(v, 3), 'budget': lim, 'ceiling': ltb.CEILINGS[c], 'headroom_pct': round(100 * (1 - v / ltb.CEILINGS[c]), 1),
            'ok': v <= lim}


def evaluate(plan, factors, step):
    out = ltb.evaluate(plan, factors, step)
    f03 = [s for s in plan['slots'] if s['episode_mode'] != 'HEALTHY' and s.get('fault_family') == F03_FAMILY]
    if not f03:
        return out
    why = list(out['reasons'])
    rows = {r['production_id']: r for r in out['slots']}
    U = factors.get('uncertainty_multiplier')
    for s in f03:
        pid = s['production_id']
        row = rows.get(pid)
        if row is None:
            continue
        kinds = [k for k in ltb.stages(s, step) if k in F03_STAGES]
        try:
            if U != U_REQUIRED:
                raise ModelError('factors uncertainty_multiplier %r is not %r' % (U, U_REQUIRED))
            b = slot_bound(s)
        except ModelError as e:
            why.append('%s F03 call-graph bound: %s (fail closed)' % (pid, e))
            row['f03_callgraph'] = {'error': str(e)}
            continue
        A = sum(((s.get('amplification') or {}).get('HTTPMultiplicity') or {}).values())
        lam = ltb.front_door_rps(s)
        L = lam * A
        w, x = b['worst'], b['expected']
        cg = {'rule': SCHEMA, 'uncertainty_multiplier': U, 'fault_active_s': FAULT_ACTIVE_S, 'target': b['target'], 'error_ppm': b['error_ppm'],
              'fail_set': w['fail_set'], 'model_check': b['model_check'],
              'retry_bound': {'p': 1.0, 'cache': 'cold', 'retry_per_entry': round(w['retry_per_entry'], 6), 'edges': w['edges'][:12]},
              'internal_bound': {'p': x['p'], 'cache': 'cold', 'extra_http_per_entry': round(x['extra_http_per_entry'], 6),
                                 'retry_per_entry_expected': round(x['retry_per_entry'], 6), 'probe_http_per_probe': round(x['probe_http_per_probe'], 6)},
              'worst_case_extra_http_per_entry': round(w['extra_http_per_entry'], 6), 'stages': {}}
        for k in kinds:
            f = factors['kinds'][k].get('F03')
            st = row['stages'].get(k)
            if f is None or st is None:
                continue
            peak = max(lam * f['ingress_burst'], lam + ltb.INGRESS_QUANTUM)
            bret = U * peak * w['retry_per_entry']
            bx = U * peak * x['extra_http_per_entry']
            probe = PROBE_RPS_MAX * x['probe_http_per_probe'] if k == 'GATE_A' else 0.0
            frozen = {c: st[c]['predicted'] for c in ('retry', 'internal', 'cumulative', 'trace')}
            new = {'retry': max(L * f['retry_per_load'], bret),
                   'internal': max(frozen['internal'], L + probe + bx),
                   'cumulative': L * f['cumulative_s'] + bx * FAULT_ACTIVE_S}
            new['trace'] = new['cumulative'] * factors.get('spans_per_request', float('inf'))
            prefix = '%s %s ' % (pid, k)
            why = [m for m in why if not (m.startswith(prefix) and m.split(' ')[2] in new and ' predicted ' in m)]
            for c, v in new.items():
                st[c] = _metric(v, c)
            for c in ('ingress', 'internal', 'retry', 'cumulative', 'trace', 'queue'):
                if not st[c]['ok'] and not any(m.startswith(prefix + c + ' predicted') for m in why):
                    why.append('%s %s %s predicted %.3g > %.3g (90%% of the guard ceiling %.3g)' % (pid, k, c, st[c]['predicted'], st[c]['budget'], ltb.CEILINGS[c]))
            # largest front-door rate keeping the replaced retry and internal terms in budget (proposal aid; both peak branches)
            caps = [st['max_compatible_front_door_rps']]
            per, perx = U * w['retry_per_entry'], U * x['extra_http_per_entry']
            lim_r, lim_i = ltb.MARGIN * ltb.CEILINGS['retry'], ltb.MARGIN * ltb.CEILINGS['internal'] - probe
            if per > 0:
                caps += [lim_r / (per * f['ingress_burst']), lim_r / per - ltb.INGRESS_QUANTUM]
            if A + perx > 0:
                caps += [lim_i / (A + perx * f['ingress_burst']), (lim_i - perx * ltb.INGRESS_QUANTUM) / (A + perx)]
            st['max_compatible_front_door_rps'] = round(max(0.0, min(caps)), 4)
            cg['stages'][k] = {'planned_peak_rps': round(peak, 4), 'retry_bound': round(bret, 3), 'extra_internal_bound': round(bx, 3),
                               'probe_internal_bound': round(probe, 3),
                               'frozen_v21': {c: round(v, 3) for c, v in frozen.items()}}
        row['f03_callgraph'] = cg
    out = dict(out, schema=SCHEMA, reasons=why, verdict='PASS' if not why else 'REFUSED',
               rule=dict(out['rule'], f03_callgraph={'frozen_budget_sha256': FROZEN_SHA256, 'stages': list(F03_STAGES), 'family': F03_FAMILY,
                                                     'fault_active_s': FAULT_ACTIVE_S, 'uncertainty_multiplier_required': U_REQUIRED}))
    return out


if __name__ == '__main__':
    if len(sys.argv) != 4:
        print(__doc__)
        sys.exit(2)
    r = evaluate(json.load(open(sys.argv[1])), json.load(open(sys.argv[2])), sys.argv[3])
    print(json.dumps(r, indent=1, sort_keys=True))
    sys.exit(0 if r['verdict'] == 'PASS' else 4)
