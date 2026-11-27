"""Render the markdown tables of SEED-STREAM-AND-CAPACITY.md from seed_capacity_analyze.py summaries (analysis only).

  python3 -I -B ops/factory/v2/tools/analysis/seed_capacity_tables.py <summary.json> [<summary-no-balloon.json>]
"""
import json
import sys

REG = ('small_sparse', 'small_dense', 'medium_mixed', 'large_sparse', 'large_dense')
FAM = ('F01', 'F02', 'F03', 'F04', 'F05', 'F06', 'F07', 'F08', 'F09')
CMP = ('IC-2v2', 'DC-2v2', 'QW-1v2', 'IC-1', 'DC-1')


def row(*c):
    return '| ' + ' | '.join(str(x) for x in c) + ' |'


def main():
    d = json.load(open(sys.argv[1]))
    nb = json.load(open(sys.argv[2])) if len(sys.argv) > 2 else None
    R = d['regimes']
    print('### composition\n')
    print(row('regime', 'seeds', 'generated', 'services min/mean/max', 'components', 'sync / async edges (mean)', 'queues (mean)',
              'async provider', 'postgres/redis/minio (mean)', 'max postgres-shaped', 'distinct bundle sha'))
    print(row(*['---'] * 11))
    for r in REG:
        if r not in R:
            continue
        v = R[r]
        print(row(r, v['n_seeds'], v['n_generated'], '%s / %s / %s' % (v['services']['min'], v['services']['mean'], v['services']['max']),
                  v['components'], '%s / %s' % (v['edges_mean']['sync'], v['edges_mean']['async']), v['queues_mean'],
                  v['async_provider'], '%s / %s / %s' % tuple(v['datastore_kinds_mean'][k] for k in ('postgres', 'redis', 'minio')),
                  v['postgres_shaped_datastores_max'], v['bundle_sha_distinct']))
    print('\n### identities\n')
    print(row('regime', 'n', 'L distinct', 'T distinct', 'W distinct', 'C distinct', 'S1 distinct (pairs)', 'S2 distinct (pairs)',
              'W Renyi-2 eff.', 'W first expected repeat (draws)'))
    print(row(*['---'] * 10))
    for r in REG:
        if r not in R:
            continue
        v = R[r]
        w = v['identity_W']
        print(row(r, v['n_generated'], v['identity_L']['distinct'], v['identity_T_topology_only']['distinct'], w['distinct'],
                  v['identity_C']['distinct'], '%d (%d)' % (v['class_S1_shape']['distinct'], v['class_S1_shape']['colliding_pairs']),
                  '%d (%d)' % (v['class_S2_size']['distinct'], v['class_S2_size']['colliding_pairs']),
                  ('>= %s (95%%)' % w['renyi2_effective_lower95']) if 'renyi2_effective_lower95' in w else w.get('renyi2_effective'),
                  ('>= %s' % w['draws_until_first_expected_repeat']) if 'renyi2_effective_lower95' in w else w['draws_until_first_expected_repeat']))
    print('\n### near duplicates (nearest-neighbour Jaccard, n compared)\n')
    print(row('regime', 'n', 'WL-1 median / p90 / max', 'WL-1 share >= 0.9', 'WL-2 median / p90 / max', 'WL-2 share >= 0.9'))
    print(row(*['---'] * 6))
    for r in REG:
        if r not in R:
            continue
        nd = R[r]['near_duplicate']
        a, b = nd['wl_round_1'], nd['wl_round_2']
        print(row(r, nd['n'], '%s / %s / %s' % (a['median_nn_similarity'], a['p90_nn_similarity'], a['max_nn_similarity']), a['share_ge_0.90'],
                  '%s / %s / %s' % (b['median_nn_similarity'], b['p90_nn_similarity'], b['max_nn_similarity']), b['share_ge_0.90']))
    print('\n### saturation (distinct identities after k seeds: W | S1 | S2)\n')
    ks = sorted({int(k) for r in REG if r in R for k in R[r]['curve_W']})
    print(row('regime', *ks))
    print(row(*['---'] * (len(ks) + 1)))
    for r in REG:
        if r not in R:
            continue
        v = R[r]
        print(row(r, *['%s / %s / %s' % (v['curve_W'].get(str(k), ''), v['curve_S1'].get(str(k), ''), v['curve_S2'].get(str(k), ''))
                       if str(k) in v['curve_W'] else '' for k in ks]))
    print('\n### world-level binding dimension on the recorded host (planner.world_dimensions)\n')
    dims = sorted({k for r in REG if r in R for k in R[r]['world_dimension_binding']})
    print(row('regime', *dims))
    print(row(*['---'] * (len(dims) + 1)))
    for r in REG:
        if r not in R:
            continue
        b = R[r]['world_dimension_binding']
        n = R[r]['n_seeds']
        print(row(r, *['%d (%.1f%%)' % (b.get(k, 0), 100.0 * b.get(k, 0) / n) for k in dims]))
    for label, src in (('accept_balloon_risk=%s' % d['accept_balloon_risk'], d), ('accept_balloon_risk=%s' % (nb or {}).get('accept_balloon_risk'), nb)):
        if not src:
            continue
        print('\n### family eligibility share (judge_candidate, %s); mean eligible target locations per eligible world\n' % label)
        print(row('regime', *FAM))
        print(row(*['---'] * (len(FAM) + 1)))
        for r in REG:
            if r not in src['regimes']:
                continue
            f = src['regimes'][r]['families']
            print(row(r, *['%.1f%% (%s)' % (100 * f[x]['eligible_share'], f[x]['eligible_targets_per_eligible_world_mean']) for x in FAM]))
        print('\n### compound eligibility share (judge_compound, %s); mean contract-satisfying member pairs per eligible world\n' % label)
        print(row('regime', *CMP, 'structural independent pairs (mean)', 'worlds with any independent pair', 'structural causal pairs (mean)'))
        print(row(*['---'] * (len(CMP) + 4)))
        for r in REG:
            if r not in src['regimes']:
                continue
            c = src['regimes'][r]['compounds']
            sp = src['regimes'][r]['structural_pairs']
            print(row(r, *['%.1f%% (%s)' % (100 * c[x]['eligible_share'], c[x]['contract_pairs_per_eligible_world_mean']) for x in CMP],
                      sp['independent_disjoint_closure_pairs_mean'], sp['worlds_with_any_independent_pair'], sp['causal_direct_callee_pairs_mean']))
    print('\n### first-failing reason per family (small_sparse, the single-family regime)\n')
    if 'small_sparse' in R:
        for x in FAM:
            print('- %s: %s' % (x, ', '.join('%s %d' % kv for kv in sorted(R['small_sparse']['families'][x]['reasons'].items(), key=lambda kv: -kv[1]))))
    print('\n### real planner streams (simulated selection over keys 1..1280 of the stream)\n')
    for k, v in sorted(d['streams'].items()):
        print('- %s: %s' % (k, json.dumps(v, sort_keys=True)))
    print('\n### seed folding\n')
    for k, v in sorted(d['fold'].items()):
        for x in v:
            print('- %s seed %s (mod 2^31-1 = %s): T %s L %s provider %s datastores %s bundle %s %s' % (
                k, x['seed'], x['seed_mod_2^31-1'], x['topology_T'], x['labelled_L'], x['async_provider'], x['datastores'], x['bundle'],
                x['error'] or ''))


if __name__ == '__main__':
    main()
