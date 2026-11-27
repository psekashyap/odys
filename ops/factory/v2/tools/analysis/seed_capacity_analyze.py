"""Offline analysis of the world samples (seed_capacity_sample.py) for docs/factory-v2/analysis/SEED-STREAM-AND-CAPACITY.md.

Analysis only: reads the sample JSONL files and a COPY of the store's policy/capacity records (--store-snapshot; never the
live store), applies the one-command planner's unchanged functions (planner.judge_candidate, judge_compound,
relation_problem, _fact_problem, world_dimensions; consumed seeds from a pre-read JSON list) against a RECORDED host snapshot, and writes
one JSON summary (--out). Contacts no cluster, writes nothing else.

  python3 -I -B ops/factory/v2/tools/analysis/seed_capacity_analyze.py --data <scratch>/data --store-snapshot <copy> \
      --host-json <host.json> --out <summary.json> [--accept-balloon-risk]

Topology identities (definitions in the report, section B.3):
  L  labelled structural projection: services count, entry set, every WorldSpec edge (from, to, kind, retry, timeout,
     backoff), datastores (name, kind, services), queues (name, producer, consumer), async provider, per-call worst latency.
     Equal L = the same world up to seed / generator SHA / bundle framing.
  W  Weisfeiler-Lehman (4 rounds) hash of the typed graph (service / entry / datastore-kind / queue-provider nodes;
     sync, async, uses, publish, consume edges): invariant under relabelling. Isomorphic graphs always share W; distinct
     W => non-isomorphic, so #distinct W is a LOWER bound on #isomorphism classes.
  C  coarse invariant: (services, components, sorted (in, out) sync-degree sequence, async edge count, datastore kind
     multiset with sharing sizes, queue count, async provider). Coarser than W.
"""
import argparse
import collections
import glob
import gzip
import hashlib
import json
import math
import os
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.abspath(os.path.join(HERE, '..', '..', '..')))   # ops/factory
from v2 import planner as pl  # noqa: E402

REGIMES = pl.REGIME_LADDER
SINGLE = ('F01', 'F02', 'F03', 'F04', 'F05', 'F06', 'F07', 'F08', 'F09')
CURVE_POINTS = (10, 20, 50, 100, 200, 400, 500, 1000, 1280, 2000)


def load(path):
    with gzip.open(path, 'rt') as f:
        return [json.loads(ln) for ln in f if ln.strip()]


def h(obj):
    return hashlib.sha256(json.dumps(obj, sort_keys=True, separators=(',', ':')).encode()).hexdigest()


# ---------------------------------------------------------------- topology identities
def typed_graph(rec):
    a = rec.get('amplification') or {}
    comp = rec.get('composition') or {}
    entries = set(comp.get('entry_services') or [])
    prov = comp.get('async_provider') or 'none'
    nodes, edges = {}, []
    for e in a.get('world_edges') or []:
        for s in (e['from'], e['to']):
            nodes.setdefault('s:' + s, 'entry' if s in entries else 'svc')
        edges.append(('s:' + e['from'], 's:' + e['to'], e['kind']))
    for s in entries:
        nodes.setdefault('s:' + s, 'entry')
    for d in a.get('datastores') or []:
        nodes['d:' + d['name']] = 'ds:' + d['kind']
        for s in d.get('services') or []:
            nodes.setdefault('s:' + s, 'entry' if s in entries else 'svc')
            edges.append(('s:' + s, 'd:' + d['name'], 'uses'))
    for q in a.get('queue_links') or []:
        nodes['q:' + q['queue']] = 'q:' + prov
        edges.append(('s:' + q['producer'], 'q:' + q['queue'], 'pub'))
        edges.append(('q:' + q['queue'], 's:' + q['consumer'], 'sub'))
    # isolated services (no edge at all) still count: the composition's service total is part of the identity
    return nodes, edges, comp.get('services') or 0


def wl(rec, rounds=4):
    nodes, edges, n_svc = typed_graph(rec)
    out_n, in_n = collections.defaultdict(list), collections.defaultdict(list)
    for u, v, k in edges:
        out_n[u].append((k, v))
        in_n[v].append((k, u))
    lab = dict(nodes)
    feats = collections.Counter(lab.values())
    per_round = [collections.Counter(lab.values())]
    for _ in range(rounds):
        new = {}
        for x in nodes:
            sig = (lab[x], tuple(sorted(('>' + k, lab[y]) for k, y in out_n[x])), tuple(sorted(('<' + k, lab[y]) for k, y in in_n[x])))
            new[x] = hashlib.sha1(repr(sig).encode()).hexdigest()[:16]
        lab = new
        c = collections.Counter(lab.values())
        per_round.append(c)
        feats.update(c)
    ident = h([n_svc] + [sorted(c.items()) for c in per_round])
    return ident, (per_round[1], per_round[2])   # round-1 / round-2 subtree multisets: the near-duplicate features


def labelled(rec):
    a = rec.get('amplification') or {}
    comp = rec.get('composition') or {}
    return h({'n': comp.get('services'), 'entries': sorted(comp.get('entry_services') or []), 'prov': comp.get('async_provider'),
              'edges': sorted((e['from'], e['to'], e['kind'], e.get('retry_count'), e.get('timeout_ms'), e.get('backoff_ms'))
                              for e in a.get('world_edges') or []),
              'ds': sorted((d['name'], d['kind'], tuple(sorted(d.get('services') or []))) for d in a.get('datastores') or []),
              'q': sorted((q['queue'], q['producer'], q['consumer']) for q in a.get('queue_links') or []),
              'lat': sorted((c['caller'], c['target'], c.get('worst_latency_ms')) for c in a.get('calls') or [])})


def topology_only(rec):
    """L without providers and latencies: the PRNG-stream part (used for the seed-folding check)."""
    a = rec.get('amplification') or {}
    comp = rec.get('composition') or {}
    return h({'n': comp.get('services'), 'entries': sorted(comp.get('entry_services') or []),
              'edges': sorted((e['from'], e['to']) for e in a.get('world_edges') or []),
              'ds_services': sorted(tuple(sorted(d.get('services') or [])) for d in a.get('datastores') or []),
              'q': sorted((q['producer'], q['consumer']) for q in a.get('queue_links') or [])})


def coarse(rec):
    a = rec.get('amplification') or {}
    comp = rec.get('composition') or {}
    deg = collections.defaultdict(lambda: [0, 0])
    n_async = 0
    for e in a.get('world_edges') or []:
        if e['kind'] == 'sync':
            deg[e['from']][1] += 1
            deg[e['to']][0] += 1
        else:
            n_async += 1
    return h({'n': comp.get('services'), 'comp': len(comp.get('entry_services') or []),
              'deg': sorted(tuple(v) for v in deg.values()), 'async': n_async,
              'ds': sorted((d['kind'], len(d.get('services') or [])) for d in a.get('datastores') or []),
              'q': comp.get('queues'), 'prov': comp.get('async_provider')})


def shape_class(rec):
    """S1 (lumping class, not an identity): sizes only -- services, components, sync / async edge counts, datastore kind
    counts, queue count, async provider."""
    a = rec.get('amplification') or {}
    comp = rec.get('composition') or {}
    k = collections.Counter(e['kind'] for e in a.get('world_edges') or [])
    return h({'n': comp.get('services'), 'comp': len(comp.get('entry_services') or []), 'sync': k.get('sync', 0),
              'async': k.get('async', 0), 'ds': sorted((comp.get('datastores') or {}).items()), 'q': comp.get('queues'),
              'prov': comp.get('async_provider')})


def size_class(rec):
    """S2 (coarsest lumping class): services, components, datastore kind counts, async provider."""
    comp = rec.get('composition') or {}
    return h({'n': comp.get('services'), 'comp': len(comp.get('entry_services') or []),
              'ds': sorted((comp.get('datastores') or {}).items()), 'prov': comp.get('async_provider')})


def jaccard(a, b):
    inter = sum((a & b).values())
    union = sum((a | b).values())
    return inter / union if union else 1.0


def collision_stats(ids):
    """Distinct count, frequency of frequencies, Chao1, unbiased sum p^2 and the Renyi-2 effective number (or its 95% lower
    bound when no pair collides: expected colliding pairs C(N,2) sum p^2 <= 3)."""
    n = len(ids)
    c = collections.Counter(ids)
    ff = collections.Counter(c.values())
    f1, f2 = ff.get(1, 0), ff.get(2, 0)
    d = len(c)
    chao1 = d + (f1 * f1 / (2.0 * f2) if f2 else f1 * (f1 - 1) / 2.0)
    pairs = sum(v * (v - 1) for v in c.values()) / 2.0
    allp = n * (n - 1) / 2.0
    out = {'n': n, 'distinct': d, 'exact_repeat_share': round(1 - d / n, 4) if n else None, 'singletons': f1, 'doubletons': f2,
           'max_multiplicity': max(c.values()) if c else 0, 'colliding_pairs': pairs, 'chao1': round(chao1, 1)}
    if pairs:
        sp2 = pairs / allp
        out.update(sum_p2=sp2, renyi2_effective=round(1 / sp2, 1), renyi2_basis='estimate (colliding pairs / C(N,2))')
    else:
        out.update(sum_p2_upper95=3.0 / allp if allp else None, renyi2_effective_lower95=round(allp / 3.0, 1) if allp else None,
                   renyi2_basis='95% lower bound: no colliding pair among C(N,2) (Poisson rule of three)')
    eff = out.get('renyi2_effective') or out.get('renyi2_effective_lower95')
    if eff:
        # draws M at which one repeated pair is expected (C(M,2) sum p^2 = 1), and at which 1% of draws repeat an earlier one
        out['draws_until_first_expected_repeat'] = int(math.sqrt(2 * eff))
        out['draws_until_1pct_repeat_rate'] = int(0.01 * eff * 2)   # M-th draw repeats w.p. ~ (M-1) sum p^2
    return out


def curve(ids):
    seen, pts = set(), {}
    for i, x in enumerate(ids, 1):
        seen.add(x)
        if i in CURVE_POINTS or i == len(ids):
            pts[i] = len(seen)
    return pts


# ---------------------------------------------------------------- eligibility
CATS = (('could not be generated', 'generate_error'), ('healthy load profile is not eligible', 'load_profile'),
        ('executor would refuse', 'static_admission'), ('it has no ', 'no_family_target'),
        ('executed front-door rate is unknown', 'front_door_unknown'), ('F02 v8 front-door', 'f02_v8_front_door'),
        ('its front door would carry', 'front_door_ceiling'), ('request amplification is unknown', 'amplification_unknown'),
        ('its projected', 'traffic_projection_ceiling'), ('no F', 'family_rule'), ('does not fit this host', 'host_capacity'),
        ('the compound world projects', 'compound_traffic'), ('no two services', 'no_independent_pair'),
        ('member pair satisfies', 'relation_contract'))


def cat(why):
    for pfx, c in CATS:
        if pfx in why:
            return c
    return 'other'


def family_eval(family, rec, policy, store, host, abr):
    ok, why, ch = pl.judge_candidate(family, rec, policy, store, host, abr)
    raw = [f for f in rec.get('target_facts') or [] if f.get('fault_family') == pl.FAMILIES[family]['fact']]
    n_ok_targets = 0
    if ok:
        lim = pl.safety_policy.effective_limits(policy)['limits']
        rps = ch['front_door_rps']
        lp_rps = ((rec.get('load_profile') or {}).get('target_milli_rps') or 0) / 1000.0
        scale = rps / lp_rps if lp_rps else 0.0
        n_ok_targets = sum(1 for f in raw if not pl._fact_problem(family, f, rec, rps, scale, lim))
    lat_room = []
    lp = pl.FAMILIES[family].get('latency_param')
    if lp:
        for f in raw:
            t, w = int(f.get('min_caller_timeout_ms') or 0), float(f.get('worst_call_latency_ms') or 0)
            if t:
                lat_room.append(max(0, int(math.ceil(t - w)) - 1))   # integer latency values with lat + worst < timeout
    return ok, (None if ok else cat(why)), len(raw), n_ok_targets, lat_room


def compound_pairs(compound, rec, policy):
    """(#member target pairs satisfying the relation among family-rule-passing targets, #structural pairs) for a world."""
    c = pl.COMPOUNDS[compound]
    lim = pl.safety_policy.effective_limits(policy)['limits']
    rps, _ = pl.front_door_rps(rec)
    if rps is None:
        return 0, 0
    lp_rps = ((rec.get('load_profile') or {}).get('target_milli_rps') or 0) / 1000.0
    scale = rps / lp_rps if lp_rps else 0.0
    pools = [[f for f in rec.get('target_facts') or [] if f.get('fault_family') == pl.FAMILIES[m]['fact']
              and not pl._fact_problem(m, f, rec, rps, scale, lim)] for m in c['members']]
    good = sum(1 for fa in pools[0] for fb in pools[1] if not pl.relation_problem(compound, fa, fb, rec))
    return good, len(pools[0]) * len(pools[1])


def structural_pairs(rec):
    """Family-independent compound locations: unordered non-entry service pairs with disjoint closures (independence), and
    WorldSpec edges a->b between distinct non-entry services that are also runtime calls (causal direct-callee pairs)."""
    a = rec.get('amplification') or {}
    entries = set(a.get('traffic_entries') or [])
    reach, adj = pl._reach(rec)
    svcs = sorted(x for x in reach if x not in entries)
    cl = {x: pl._closure(rec, x) for x in svcs}
    indep = sum(1 for i, x in enumerate(svcs) for y in svcs[i + 1:] if not (cl[x] & cl[y]))
    we = {(e['from'], e['to']) for e in a.get('world_edges') or []}
    causal = sum(1 for (x, y) in we if x not in entries and y not in entries and x != y and y in adj.get(x, ()))
    return indep, causal, len(svcs)


def pct(xs, q):
    if not xs:
        return None
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(q * len(xs)))]


def analyze_regime(recs, policy, store, host, abr, do_near=True):
    t0 = time.time()
    good = [r for r in recs if not r.get('error')]
    W, Wfeat, L, C, T = [], [], [], [], []
    S1 = [shape_class(r) for r in good]
    S2 = [size_class(r) for r in good]
    for r in good:
        w, f = wl(r)
        W.append(w)
        Wfeat.append(f)
        L.append(labelled(r))
        C.append(coarse(r))
        T.append(topology_only(r))
    out = {'n_seeds': len(recs), 'n_generated': len(good), 'generate_errors': len(recs) - len(good),
           'services': {'min': min((r['composition']['services'] for r in good), default=None),
                        'max': max((r['composition']['services'] for r in good), default=None),
                        'mean': round(sum(r['composition']['services'] for r in good) / max(1, len(good)), 1)},
           'components': dict(collections.Counter(len(r['composition'].get('entry_services') or []) for r in good)),
           'async_provider': dict(collections.Counter(r['composition'].get('async_provider') or 'none' for r in good)),
           'datastore_kinds_mean': {k: round(sum((r['composition'].get('datastores') or {}).get(k, 0) for r in good) / max(1, len(good)), 2)
                                    for k in ('postgres', 'redis', 'minio')},
           'queues_mean': round(sum(r['composition'].get('queues') or 0 for r in good) / max(1, len(good)), 2),
           'bundle_sha_distinct': len({r.get('world_bundle_sha256') for r in good}),
           'identity_L': collision_stats(L), 'identity_T_topology_only': collision_stats(T), 'identity_W': collision_stats(W),
           'identity_C': collision_stats(C), 'class_S1_shape': collision_stats(S1), 'class_S2_size': collision_stats(S2),
           'curve_W': curve(W), 'curve_C': curve(C), 'curve_S1': curve(S1), 'curve_S2': curve(S2),
           'postgres_shaped_datastores_max': max([(r['composition'].get('datastores') or {}).get('postgres', 0) +
                                                  (r['composition'].get('datastores') or {}).get('minio', 0) for r in good] or [0]),
           'edges_mean': {k: round(sum(1 for r in good for e in (r.get('amplification') or {}).get('world_edges') or []
                                       if e['kind'] == k) / max(1, len(good)), 2) for k in ('sync', 'async')}}
    if do_near:
        # near-duplicates: max round-2 WL-subtree multiset Jaccard to any OTHER world of the sample (O(N^2), capped sample)
        m = min(len(Wfeat), 1000)
        nd = {}
        for rnd in (1, 2):
            best = []
            for i in range(m):
                b = 0.0
                for j in range(m):
                    if i != j and W[i] != W[j]:
                        s = jaccard(Wfeat[i][rnd - 1], Wfeat[j][rnd - 1])
                        if s > b:
                            b = s
                best.append(b)
            nd['wl_round_%d' % rnd] = {'share_ge_0.95': round(sum(1 for x in best if x >= 0.95) / m, 4),
                                       'share_ge_0.90': round(sum(1 for x in best if x >= 0.90) / m, 4),
                                       'share_ge_0.80': round(sum(1 for x in best if x >= 0.80) / m, 4),
                                       'median_nn_similarity': round(pct(best, 0.5), 3), 'p90_nn_similarity': round(pct(best, 0.9), 3),
                                       'max_nn_similarity': round(max(best), 3)}
        out['near_duplicate'] = dict(nd, n=m, feature='nearest-neighbour Jaccard of WL subtree-label multisets (round 1 = typed '
                                     '1-hop neighbourhood, round 2 = 2-hop), over pairs with distinct W')
    # world-level binding dimension on this host (planner.world_dimensions, the scale ladder's rule)
    bind = collections.Counter()
    for r in recs:
        _, b = pl.world_dimensions(r, policy, store, host, abr)
        bind[b or 'FITS'] += 1
    out['world_dimension_binding'] = dict(bind)
    fams = {}
    for fam in SINGLE:
        okc, reasons, raw_n, ok_targets, rooms = 0, collections.Counter(), [], [], []
        for r in recs:
            ok, c, n_raw, n_ok, room = family_eval(fam, r, policy, store, host, abr)
            raw_n.append(n_raw)
            rooms.extend(room)
            if ok:
                okc += 1
                ok_targets.append(n_ok)
            else:
                reasons[c] += 1
        fams[fam] = {'eligible': okc, 'eligible_share': round(okc / len(recs), 4), 'reasons': dict(reasons),
                     'raw_targets_mean': round(sum(raw_n) / len(recs), 2),
                     'eligible_targets_per_eligible_world_mean': round(sum(ok_targets) / len(ok_targets), 2) if ok_targets else 0,
                     'eligible_target_locations_total': sum(ok_targets)}
        if rooms:
            fams[fam]['latency_safe_values_per_raw_target'] = {'min': min(rooms), 'median': pct(rooms, 0.5), 'max': max(rooms)}
    out['families'] = fams
    comps = {}
    for cp in ('IC-2v2', 'DC-2v2', 'QW-1v2', 'IC-1', 'DC-1'):
        okc, reasons, pairs = 0, collections.Counter(), []
        for r in recs:
            ok, why, ch = pl.judge_compound(cp, r, policy, store, host, abr)
            if ok:
                okc += 1
                pairs.append(compound_pairs(cp, r, policy)[0])
            else:
                reasons[cat(why.split(' member: ', 1)[-1]) if ' member: ' in why else cat(why)] += 1
        comps[cp] = {'eligible': okc, 'eligible_share': round(okc / len(recs), 4), 'reasons': dict(reasons),
                     'contract_pairs_per_eligible_world_mean': round(sum(pairs) / len(pairs), 2) if pairs else 0}
    out['compounds'] = comps
    sp = [structural_pairs(r) for r in good]
    out['structural_pairs'] = {'independent_disjoint_closure_pairs_mean': round(sum(x[0] for x in sp) / max(1, len(sp)), 2),
                               'worlds_with_any_independent_pair': sum(1 for x in sp if x[0]),
                               'causal_direct_callee_pairs_mean': round(sum(x[1] for x in sp) / max(1, len(sp)), 2),
                               'non_entry_services_mean': round(sum(x[2] for x in sp) / max(1, len(sp)), 2)}
    out['analysis_seconds'] = round(time.time() - t0, 1)
    return out


def stream_window(recs, family, policy, store, host, abr, consumed=None, n=pl.CANDIDATES):
    """Simulate planner.candidate_seeds + select over a real key stream: each round takes the first n non-consumed keys,
    picks the first eligible one and consumes it (a runner start). Returns the number of consumptions before a window holds
    no eligible world (stream exhausted for this host), and first eligible key."""
    if family in pl.COMPOUNDS:
        el = [pl.judge_compound(family, r, policy, store, host, abr)[0] for r in recs]
    else:
        el = [pl.judge_candidate(family, r, policy, store, host, abr)[0] for r in recs]
    consumed_set = {i for i, r in enumerate(recs) if r['seed'] in (consumed or set())}
    already, k, limit, window = len(consumed_set), 0, 10 * n, []
    while True:
        window = [i for i in range(min(limit, len(el))) if i not in consumed_set][:n]
        pick = next((i for i in window if el[i]), None)
        if pick is None:
            break
        consumed_set.add(pick)
        k += 1
    first = next((recs[i]['key'] for i in range(len(el)) if el[i]), None)
    return {'keys_sampled': len(el), 'eligible_in_sample': sum(el), 'eligible_share': round(sum(el) / len(el), 4),
            'first_eligible_key': first, 'already_consumed_in_stream': already,
            'further_consumptions_until_exhausted': k,
            'final_window': [recs[window[0]]['key'], recs[window[-1]]['key']] if window else None,
            'eligible_keys_first_20': [recs[i]['key'] for i in range(len(el)) if el[i]][:20]}


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument('--data', required=True)
    ap.add_argument('--store-snapshot', required=True)
    ap.add_argument('--host-json', required=True)
    ap.add_argument('--policy', required=True)
    ap.add_argument('--accept-balloon-risk', action='store_true')
    ap.add_argument('--consumed-json', help='JSON list of consumed seeds (planner.consumed_seeds of the store, read once)')
    ap.add_argument('--no-near', action='store_true', help='skip the O(N^2) near-duplicate scan')
    ap.add_argument('--out', required=True)
    a = ap.parse_args(argv)
    policy = json.load(open(a.policy))
    host = json.load(open(a.host_json))
    store, abr = a.store_snapshot, a.accept_balloon_risk
    cons = set(json.load(open(a.consumed_json))) if a.consumed_json else set()
    res = {'host': host, 'accept_balloon_risk': abr, 'policy': os.path.basename(a.policy), 'regimes': {}, 'streams': {}, 'fold': {}}
    for rg in REGIMES:
        p = os.path.join(a.data, 'regime-%s.jsonl.gz' % rg)
        if os.path.exists(p):
            res['regimes'][rg] = analyze_regime(load(p), policy, store, host, abr, do_near=not a.no_near)
            sys.stderr.write('regime %s done\n' % rg)
    for name, fam in (('F01', 'F01'), ('F07', 'F07'), ('DC-2v2', 'DC-2v2'), ('IC-2v2-small_dense', 'IC-2v2')):
        p = os.path.join(a.data, 'stream-%s.jsonl.gz' % name)
        if os.path.exists(p):
            recs = load(p)
            res['streams'][name] = stream_window(recs, fam, policy, store, host, abr, consumed=cons)
            # the real F07 stream's eligibility also for the other provider families on the same keys is not the planner's
            # stream (each family has its own campaign id); per-family rates come from the regime samples
    for p in sorted(glob.glob(os.path.join(a.data, 'fold-*.jsonl.gz'))):
        recs = load(p)
        res['fold'][os.path.basename(p)] = [{'seed': r['seed'], 'seed_mod_2^31-1': r['seed'] % 2147483647,
                                              'topology_T': topology_only(r)[:16] if not r.get('error') else None,
                                              'labelled_L': labelled(r)[:16] if not r.get('error') else None,
                                              'async_provider': (r.get('composition') or {}).get('async_provider'),
                                              'datastores': (r.get('composition') or {}).get('datastores'),
                                              'bundle': (r.get('world_bundle_sha256') or '')[:16], 'error': r.get('error')} for r in recs]
    with open(a.out, 'w') as f:
        json.dump(res, f, indent=1, sort_keys=True)
    sys.stderr.write('wrote %s\n' % a.out)


if __name__ == '__main__':
    main()
