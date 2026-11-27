"""C14-COMPOUND traffic budget: the C13 budget plus the E3 stage kind of the ONE dependent compound S-DEPENDENT-COMPOUND/DC-1
(proposals/COMPOUND/SCENARIO-DC1.md a720b41e; design REPORT ad9fb93e section 7.3; feas REPORT 1405a862 V2/V3 strict model).

evaluate(plan, factors, step) -> the C13 lr_traffic_budget_c13.evaluate output (pinned by sha256 94f6a823, itself pinning the frozen
v2.1 lr_traffic_budget.py aa4674dc). A plan without a compound slot returns the C13 output OBJECT ITSELF: every C12/C13 evaluation is
byte-identical (non-retroactivity). A compound slot (episode_mode CONTROLLED_FAULT carrying a 'compound_fault' block = root B, its
'controlled_fault' = root A; the C14 lr-plan emits both) is re-predicted with the stages it really runs:
  GATE_A    root A's in-slot Gate-A (its own fresh world of the slot bundle): A's frozen GATE_A factors, the frozen v2.1 form;
  GATE_A_B  root B's in-slot Gate-A, run after A's, on another fresh world of the same bundle: B's frozen GATE_A factors, same form;
  E3        (d9-run only) the one compound episode, both faults (A [3,7) min, B [5,9) min; overlap [5,7) min = 120 s);
and the C13 rows of that slot (a single-fault GATE_A and a meaningless single-fault E2) and their reasons are replaced.
Only DC-1 is modelled: A must be LATENCY_DEGRADATION (F02 F-SERVICE-LATENCY) and B POD_CRASH_RESTART (F01 F-POD-CRASH); any other
member, a missing factor or a missing world model refuses (fail closed). This is not a general compound framework.

E3, the strict model (Q6; design PoC 75716be6 term for term, feas V2), lam = the planned front-door rate, L = lam x sum(HTTPMultiplicity):
  ingress    = max(lam x bA x bB, lam + INGRESS_QUANTUM)        multiplicative completion bursts
  internal   = L x iA x iB                                       multiplicative amplification (>= iA + iB - 1)
  retry      = L x (rA + rB)                                     additive: each member's retry series in full
  cumulative = L x (cA + cB)                                     the stage base counted twice (an upper bound)
  trace      = cumulative x spans_per_request
  queue      = max(qA, qB, backlogA + backlogB)                  (DC-1: no queue family, both backlogs 0)
plus the dependent-topology rules (refuse-only) DEP-T and the advisory envelope DEP-1:
  Why a term is needed at all. The member factors were each measured with ONE fault, at targets in arbitrary positions. In DC-1
  both faults sit on one request path: A delays X; B crashes Y, X's direct synchronous callee. Neither member factor saw the other
  fault on its path, so the strict combination is an upper bound only for the parts of the cross load that each member's own
  excess already bounds. Two mechanisms are bounded that way, by construction of the runtime:
    (i) retries do not nest (downstream.go DBLV-001: a retry attempt and its subtree are never retried again), so on an edge that
        both causes affect a first-path call is retried at most retries.count times: the union of the two causes' retries is at
        most their sum, i.e. at most L x (rA + rB);
    (ii) every retry re-executes one subtree, so the union of the extra HTTP executions is at most the sum of the two excesses,
        L x ((iA - 1) + (iB - 1)) <= L x (iA x iB - 1), i.e. at most the multiplicative internal term (cumulative / trace likewise).
  The one mechanism no member factor bounds is AMPLIFICATION: a timeout that only the combination causes (A's delay added to X's
  response makes a caller of X time out, and retry X's whole subtree, where neither fault alone would).
  DEP-T (HARD, refuses): A by itself cannot time out any direct caller of X: latency_ms(A) + worst_call_latency_ms(X) <
  min_caller_timeout_ms(X), with min_caller_timeout_ms recomputed from the slot's own service_configs (the timeout_ms of every
  synchronous call into X; a route into X has the fixed 1000 ms route timeout, server.executeRouting) and cross-checked against the
  value the C14 lr-plan reports; any missing input refuses. Under DEP-T, A adds latency and no failure, so every failure in the
  overlap is one B's crash causes, and (i)/(ii) bound the cross load by the strict terms. The residual (X's error response to a
  caller arriving later by delay_ms(A) when X's own calls into the crashed Y are slow) is disclosed, not modelled; it is covered by
  the product's cross term L x (iA - 1) x (iB - 1) only as far as the measured factors reach, and by the post-run acceptance check
  (measured E3 guard maxima vs these predictions) the records tool registers.
  DEP-1 (ADVISORY envelope, reported, never refuses): the C13 call-graph bound (lr_traffic_budget_c13.bound, the F03 WORST tier) at
  p = 1 on the cold-cache graph with FAIL seeded at Y (Y plus every transitive caller; X is in it by DOWN1): every attempt into
  FAIL(Y) fails and is retried to its full count. retry_W = U x peak3 x RETRY_W, internal_W = L + U x peak3 x EXTRA_W, cumulative_W =
  L x (cA + cB) + U x peak3 x EXTRA_W x OVERLAP_S (OVERLAP_S = 120 s), trace_W = cumulative_W x spans_per_request. Revision note:
  commit 71319d0 made DEP-1 refusing; an information-only evaluation on the feas V3 sample (C13-revision worlds, never C14 worlds;
  docs/day9/compound/tools/DEP1-INFO-LEDGER.jsonl) showed it refuses every one of 31 worlds with a DC-1 pair, and analysis showed
  why: DEP-1 is not compound-specific at all - it is exactly F01's OWN single-family worst tier at target Y (FAIL seeded at Y), a
  bound the frozen single-family budget never applies to F01 (F01 E2 is budgeted by its measured factors, and the sealed F01/F02 E2
  stages stayed within 1.01 of their predictions, p3_d10_rho.json). Using it as a refusal would block DC-1 for a reason that
  equally blocks every validated F01 case. It is therefore kept as a reported envelope (row compound.dependent_term, with its
  stressed fractions) and DEP-T is the compound-specific refusing rule. This revision is disclosed in the tools REPORT and was
  made before any C14 world was derived or evaluated.
  The fail-closed model check stays HARD: the port of the generator's request amplification must reproduce the plan's HTTP /
  Execution / Queue multiplicities (as the C13 F03 bound requires), X must call Y synchronously (DOWN1) and X must be in FAIL(Y).
  Reductions. A's latency can also LOWER the rate into Y (X serves more slowly and may shed under its in-flight limit, so fewer
  X -> Y calls are made during the overlap). A reduction only lowers guard load, so an upper bound ignores it. It does matter for
  the evidence (fewer affected X -> Y calls in the overlap); that is the q01c contract's and the pre-seed gate's business (DC-RATE,
  advisory: Y's planned rate share via X), never a budget relaxation.
Every ceiling, the 0.9 margin, the 1.2 multiplier, the 1.15 rps planned target floor (per root) and the guard are unchanged.

P3-D10 and the E3 margin (SCENARIO-DC1 Protocol; feas V2 change 3): p3_d10(out, table) evaluates, for EVERY stage k of the output and
guard metric m, the stressed fraction f = predicted x stress x max(1, rho(k, m)) / ceiling with the versioned rho table
(records/p3_d10_rho.json; stress 1.25): rho(E1) = the E1 row, rho(GATE_A) = rho(GATE_A_B) = 1, rho(E2) = the actuator row,
rho(E3, m) = rho(E2, A, m) x rho(E2, B, m) (only multiplied, never lowered). REFUSED when any f >= 1, and for E3 when any f > 0.8
(the pre-registered small_dense/E3-style margin, applied to the E3 stage). Every missing prediction refuses.
"""
import copy, hashlib, importlib.util, json, os, sys

SCHEMA = 'lr-traffic-budget.v2.3-c14-dc1'
C13_NAME = 'lr_traffic_budget_c13.py'
C13_SHA256 = '94f6a823efad7e88c0a05ddd479739d25f141b436ecf11621eee44f410d63004'
A_FAMILY, B_FAMILY = 'LATENCY_DEGRADATION', 'POD_CRASH_RESTART'
A_CODE, B_CODE = 'F02', 'F01'
U_REQUIRED = 1.2
OVERLAP_S = 120.0            # SCENARIO-DC1: overlap [5, 7) min
E3_STRESSED_MAX = 0.8        # SCENARIO-DC1 / feas V2: every E3 stressed fraction <= 0.8
RHO_FILE = 'p3_d10_rho.json'
RHO_SCHEMA = 'day9.c13.p3-d10-rho.v1'
STRESS = 1.25
METRICS = ('ingress', 'internal', 'retry', 'cumulative', 'trace', 'queue')


def _sha(p):
    return hashlib.sha256(open(p, 'rb').read()).hexdigest()


def _sibling(name, *alts):
    here = os.path.dirname(os.path.abspath(__file__))
    for p in [os.path.join(here, name)] + [os.path.join(here, a, name) for a in alts]:
        if os.path.isfile(p):
            return os.path.abspath(p)
    raise RuntimeError('%s is not next to %s' % (name, __file__))


def load_c13():
    p = _sibling(C13_NAME, os.path.join('..', 'traffic'))
    if _sha(p) != C13_SHA256:
        raise RuntimeError('%s is not the C13 budget %s' % (p, C13_SHA256[:12]))
    spec = importlib.util.spec_from_file_location('lr_traffic_budget_c13_for_c14', p)
    m = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(m)
    return m


c13 = load_c13()
ltb = c13.ltb


def is_compound(s):
    return s.get('episode_mode') == 'CONTROLLED_FAULT' and isinstance(s.get('compound_fault'), dict)


def strict_e3(lam, L, fa, fb, spr):
    """The strict E3 terms (design PoC / feas V2 e3_strict with M = 1 and no backlog: DC-1 has no queue family)."""
    c = L * (fa['cumulative_s'] + fb['cumulative_s'])
    return {'ingress': max(lam * fa['ingress_burst'] * fb['ingress_burst'], lam + ltb.INGRESS_QUANTUM),
            'internal': L * fa['internal'] * fb['internal'], 'retry': L * (fa['retry_per_load'] + fb['retry_per_load']),
            'cumulative': c, 'trace': c * spr, 'queue': max(fa.get('queue_depth_max', float('inf')), fb.get('queue_depth_max', float('inf')), 0.0)}


def gate_a(lam, L, f, spr):
    """The frozen v2.1 GATE_A form (lr_traffic_budget.evaluate, absolute=True) for one root (no queue family in DC-1)."""
    return {'ingress': max(lam * f['ingress_burst'], lam + ltb.INGRESS_QUANTUM),
            'internal': max(L * f['internal'], L + f.get('internal_increment_abs', float('inf'))),
            'retry': max(L * f['retry_per_load'], f.get('retry_increment_abs', float('inf'))),
            'cumulative': L * f['cumulative_s'], 'trace': L * f['cumulative_s'] * spr, 'queue': f.get('queue_depth_max', float('inf'))}


def dependent_bound(slot, x, y):
    """DEP-1 inputs: the model-checked cold-cache call graph of the slot world and the p = 1 bound with FAIL seeded at Y.
    Raises c13.ModelError (fail closed)."""
    amp = slot.get('amplification') or {}
    cfgs = slot.get('service_configs')
    if not isinstance(cfgs, dict) or not cfgs:
        raise c13.ModelError('the plan slot carries no service_configs')
    entries = amp.get('Entries')
    if not entries:
        raise c13.ModelError('the plan slot carries no amplification Entries')
    nodes, consumer, order = c13.graph(cfgs)
    http, execm, qm = c13.multiplicities(nodes, consumer, order, entries)
    bad = []
    for name, mine, theirs in (('HTTPMultiplicity', http, amp.get('HTTPMultiplicity') or {}),
                               ('ExecutionMultiplicity', execm, amp.get('ExecutionMultiplicity') or {}),
                               ('QueueMultiplicity', qm, amp.get('QueueMultiplicity') or {})):
        for k in sorted(set(mine) | set(theirs)):
            if not c13._close(mine.get(k, 0.0), float(theirs.get(k, 0.0))):
                bad.append('%s[%s] port %.9g plan %.9g' % (name, k, mine.get(k, 0.0), float(theirs.get(k, 0.0))))
    if bad:
        raise c13.ModelError('call-graph port disagrees with the generator: ' + '; '.join(bad[:4]))
    if x not in nodes or y not in nodes:
        raise c13.ModelError('X %r or Y %r is not a service of the world' % (x, y))
    if not any(c['sync'] and c['target'] == y for c in nodes[x]['calls']):
        raise c13.ModelError('X %s makes no synchronous call to Y %s (DC-1 needs DOWN1)' % (x, y))
    w = c13.bound(nodes, consumer, order, entries, y, 1.0, True)
    if x not in w['fail_set']:
        raise c13.ModelError('X %s is not in FAIL(Y %s)' % (x, y))
    return {'fail_set': w['fail_set'], 'retry_per_entry_worst': w['retry_per_entry'], 'extra_http_per_entry_worst': w['extra_http_per_entry'],
            'edges': w['edges'][:12], 'model_check': 'PASS: HTTP/Execution/Queue multiplicities equal the plan amplification (%d services)' % len(nodes)}


ROUTE_TIMEOUT_MS = 1000.0     # server.executeRouting fixed route timeout (lr_preseed_feasibility.ROUTE_TIMEOUT_MS)


def caller_timeouts(cfgs, x):
    """{caller: min timeout_ms of its synchronous calls / routes into x} from the slot's service_configs."""
    out = {}
    for n, c in sorted(cfgs.items()):
        for ep in c.get('endpoints') or []:
            for call in ep.get('calls') or []:
                if call.get('kind') == 'sync' and call.get('target') == x:
                    t = call.get('timeout_ms')
                    if not isinstance(t, (int, float)) or t <= 0:
                        raise c13.ModelError('caller %s call into %s has no timeout_ms' % (n, x))
                    out[n] = min(out.get(n, float('inf')), float(t))
            if x in ((ep.get('routing') or {}).get('targets') or []):
                out[n] = min(out.get(n, float('inf')), ROUTE_TIMEOUT_MS)
    return out


def timeout_isolation(slot, cfa, x):
    """DEP-T: latency_ms(A) + worst_call_latency_ms(X) < min caller timeout of X (recomputed; cross-checked with the lr-plan value)."""
    try:
        d = ((cfa.get('params') or {}).get('latency_ms'))   # F-SERVICE-LATENCY's sealed rung parameter (the schedule's most severe rung)
        wl = cfa.get('worst_call_latency_ms')
        rep = cfa.get('min_caller_timeout_ms')
        if not isinstance(d, (int, float)) or d <= 0:
            raise c13.ModelError('root A carries no sealed latency_ms (%r)' % (d,))
        if not isinstance(wl, (int, float)) or wl < 0:
            raise c13.ModelError('root A carries no worst_call_latency_ms for X (%r; C14 lr-plan contract)' % (wl,))
        ct = caller_timeouts(slot.get('service_configs') or {}, x)
        if not ct:
            raise c13.ModelError('X %s has no caller in the world model (DC-1 observes X through its callers)' % x)
        mt = min(ct.values())
        if not isinstance(rep, (int, float)) or abs(float(rep) - mt) > 1e-9:
            raise c13.ModelError('min_caller_timeout_ms %r reported by lr-plan differs from the recomputed %g' % (rep, mt))
        ok = d + wl < mt
        return {'rule': 'DEP-T', 'class': 'HARD', 'verdict': 'PASS' if ok else 'REFUSED', 'latency_ms': d, 'worst_call_latency_ms': wl,
                'min_caller_timeout_ms': mt, 'caller_timeouts_ms': ct,
                'reason': '' if ok else 'latency %g + worst latency %g >= min caller timeout %g of X %s: A alone can time out a caller' % (d, wl, mt, x)}
    except c13.ModelError as e:
        return {'rule': 'DEP-T', 'class': 'HARD', 'verdict': 'REFUSED', 'reason': '%s (fail closed)' % e}


def evaluate(plan, factors, step):
    out = c13.evaluate(plan, factors, step)
    comp = [s for s in plan['slots'] if is_compound(s)]
    if not comp:
        return out
    out = copy.deepcopy(out)
    why = list(out['reasons'])
    rows = {r['production_id']: r for r in out['slots']}
    spr = factors.get('spans_per_request', float('inf'))
    U = factors.get('uncertainty_multiplier')
    for s in comp:
        pid = s['production_id']
        why = [m for m in why if not m.startswith((pid + ' ', pid + ':'))]   # the C13 single-fault rows of this slot are not its stages
        row = rows[pid]
        cfa, cfb = s.get('controlled_fault') or {}, s['compound_fault']
        fama, famb = s.get('fault_family'), cfb.get('fault_family')
        row['stages'] = {}
        row['compound'] = {'variant': 'S-DEPENDENT-COMPOUND/DC-1', 'root_a': {'code': ltb.FAMILY_CODE.get(fama or ''), 'target_service': cfa.get('target_service')},
                           'root_b': {'code': ltb.FAMILY_CODE.get(famb or ''), 'target_service': cfb.get('target_service')}}
        row.pop('f03_callgraph', None)
        if fama != A_FAMILY or famb != B_FAMILY:
            why.append('%s compound members %r / %r are not DC-1 (A %s, B %s): C14 models DC-1 only (fail closed)' % (pid, fama, famb, A_FAMILY, B_FAMILY))
            continue
        for x, cf in (('A', cfa), ('B', cfb)):
            r = cf.get('target_expected_rps')
            if not isinstance(r, (int, float)) or r < ltb.MIN_TARGET_RPS_PLANNED:
                why.append('%s root %s target_expected_rps %r below the planned margin %.2f' % (pid, x, r, ltb.MIN_TARGET_RPS_PLANNED))
        amp = s.get('amplification') or {}
        A = sum((amp.get('HTTPMultiplicity') or {}).values())
        lam = ltb.front_door_rps(s)
        L = lam * A
        if A <= 0:
            why.append('%s has no request-amplification model' % pid)
            continue
        ga, gb = factors['kinds']['GATE_A'].get(A_CODE), factors['kinds']['GATE_A'].get(B_CODE)
        ea, eb = factors['kinds']['E2'].get(A_CODE), factors['kinds']['E2'].get(B_CODE)
        if None in (ga, gb, ea, eb):
            why.append('%s: missing GATE_A / E2 factors for %s / %s (fail closed)' % (pid, A_CODE, B_CODE))
            continue
        preds = {'GATE_A': gate_a(lam, L, ga, spr), 'GATE_A_B': gate_a(lam, L, gb, spr)}
        if step == 'd9-run':
            e3 = strict_e3(lam, L, ea, eb, spr)
            dep = {'rule': 'DEP-1', 'class': 'ADVISORY', 'overlap_s': OVERLAP_S, 'uncertainty_multiplier': U}
            ok_model = True
            try:
                if U != U_REQUIRED:
                    raise c13.ModelError('factors uncertainty_multiplier %r is not %r' % (U, U_REQUIRED))
                b = dependent_bound(s, cfa.get('target_service'), cfb.get('target_service'))
                peak3 = e3['ingress']
                r_dep, x_dep = U * peak3 * b['retry_per_entry_worst'], U * peak3 * b['extra_http_per_entry_worst']
                cum_w = e3['cumulative'] + x_dep * OVERLAP_S
                env = {'retry': r_dep, 'internal': L + x_dep, 'cumulative': cum_w, 'trace': cum_w * spr}
                dep.update(b, planned_peak_rps=round(peak3, 4), retry_bound=round(r_dep, 3), extra_internal_bound=round(x_dep, 3),
                           envelope={k: round(v, 3) for k, v in env.items()},
                           envelope_stressed_fraction={k: round(v * STRESS / ltb.CEILINGS[k], 4) for k, v in env.items()})
            except c13.ModelError as e:
                why.append('%s E3 dependent-topology model check: %s (fail closed)' % (pid, e))
                dep['error'] = str(e)
                ok_model = False
            row['compound']['dependent_term'] = dep
            dt = timeout_isolation(s, cfa, cfa.get('target_service'))
            row['compound']['timeout_isolation'] = dt
            if dt['verdict'] != 'PASS':
                why.append('%s E3 DEP-T timeout isolation: %s' % (pid, dt['reason']))
            if ok_model:
                preds['E3'] = e3
        for k, pred in preds.items():
            st = {c: c13._metric(v, c) for c, v in pred.items()}
            for c in METRICS:
                if not st[c]['ok']:
                    why.append('%s %s %s predicted %.3g > %.3g (90%% of the guard ceiling %.3g)' % (pid, k, c, st[c]['predicted'], st[c]['budget'], ltb.CEILINGS[c]))
            row['stages'][k] = st
    return dict(out, schema=SCHEMA, reasons=why, verdict='PASS' if not why else 'REFUSED',
                rule=dict(out['rule'], c14_compound={'c13_budget_sha256': C13_SHA256, 'variant': 'S-DEPENDENT-COMPOUND/DC-1', 'stages': ['GATE_A', 'GATE_A_B', 'E3'],
                                                     'dependent_terms': {'DEP-T': 'HARD', 'DEP-1': 'ADVISORY'}, 'overlap_s': OVERLAP_S, 'uncertainty_multiplier_required': U_REQUIRED}))


# ---------------------------------------------------------------- P3-D10 with E3 (refuse-only)

def rho_table(path=None):
    p = path or _sibling(RHO_FILE, os.path.join('..', 'records'))
    return json.load(open(p)), _sha(p), p


def rho_table_problems(t):
    why = []
    if t.get('schema') != RHO_SCHEMA:
        why.append('rho table schema %r' % t.get('schema'))
    if {k: float(v) for k, v in (t.get('ceilings') or {}).items()} != {k: float(v) for k, v in ltb.CEILINGS.items()}:
        why.append('rho table ceilings %r are not the frozen guard ceilings' % t.get('ceilings'))
    if float(t.get('stress') or 0) != STRESS:
        why.append('rho table stress %r is not %r' % (t.get('stress'), STRESS))
    rho = t.get('rho') or {}
    vals = list((rho.get('E1') or {}).values()) + [v for x in (rho.get('E2_by_actuator') or {}).values() for v in x.values()]
    if rho.get('default') != 1.0 or any(not isinstance(v, (int, float)) or v < 1.0 for v in vals):
        why.append('every rho must be >= 1 and the default 1')
    return why


def stage_rho(t, stage, m, act_a=None, act_b=None):
    rho = t['rho']
    d = float(rho['default'])
    e2 = rho.get('E2_by_actuator') or {}
    if stage == 'E1':
        return float((rho.get('E1') or {}).get(m, d))
    if stage == 'E2':
        return float((e2.get(act_a) or {}).get(m, d))
    if stage == 'E3':
        return float((e2.get(act_a) or {}).get(m, d)) * float((e2.get(act_b) or {}).get(m, d))
    return 1.0


def p3_d10(out, table=None, act_a='F-SERVICE-LATENCY', act_b='F-POD-CRASH'):
    """P3-D10 at every stage of a budget output, plus the E3 0.8 margin. Returns {verdict, reasons, rows, worst, table_sha256}."""
    t, tsha, tpath = table if table is not None else rho_table()
    reasons, rows = list(rho_table_problems(t)), []
    ceil = {k: float(v) for k, v in t['ceilings'].items()}
    for s in out.get('slots') or []:
        fa = act_a if s.get('episode_mode') != 'HEALTHY' else None
        for st, mets in (s.get('stages') or {}).items():
            for m in METRICS:
                x = mets.get(m)
                if not isinstance(x, dict) or not isinstance(x.get('predicted'), (int, float)):
                    reasons.append('%s %s: no prediction for %s (fail closed)' % (s.get('production_id'), st, m))
                    continue
                rho = stage_rho(t, st, m, fa, act_b)
                f = x['predicted'] * STRESS * max(1.0, rho) / ceil[m]
                lim = E3_STRESSED_MAX if st == 'E3' else 1.0
                rows.append({'slot': s.get('production_id'), 'stage': st, 'metric': m, 'predicted': x['predicted'], 'rho': rho, 'fraction': round(f, 4),
                             'limit': lim})
                if (st == 'E3' and f > lim) or f >= 1.0:
                    reasons.append('%s %s %s: %.4g x %g x %g / %g = %.4f %s %g' % (s.get('production_id'), st, m, x['predicted'], STRESS, max(1.0, rho), ceil[m], f,
                                                                               '>' if st == 'E3' else '>=', lim))
    if not rows:
        reasons.append('no traffic prediction at all (fail closed)')
    if not any(r['stage'] == 'E3' for r in rows) and any(is_compound_row(s) for s in out.get('slots') or []) and out.get('step') == 'd9-run':
        reasons.append('a compound slot without an E3 prediction (fail closed)')
    return {'verdict': 'PASS' if not reasons else 'REFUSED', 'reasons': reasons, 'rows': rows,
            'worst': sorted(rows, key=lambda r: -r['fraction'] / r['limit'])[:4], 'table_sha256': tsha, 'table': tpath,
            'rule': 'P3-D10 every stage f < 1; E3 f <= %g (SCENARIO-DC1); rho(E3) = rho_A x rho_B' % E3_STRESSED_MAX}


def is_compound_row(r):
    return isinstance(r.get('compound'), dict)


if __name__ == '__main__':
    if len(sys.argv) != 4:
        print(__doc__)
        sys.exit(2)
    r = evaluate(json.load(open(sys.argv[1])), json.load(open(sys.argv[2])), sys.argv[3])
    print(json.dumps(r, indent=1, sort_keys=True))
    sys.exit(0 if r['verdict'] == 'PASS' else 4)
