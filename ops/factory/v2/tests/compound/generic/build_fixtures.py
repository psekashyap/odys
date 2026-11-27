"""Generic compound fixtures for the Go q01c v2 evaluator (arena/internal/factory/q01c/zz_q01c_generic_test.go), built through
compound_spec: each case is an I7 compound-spec.v1 made by compound_spec.declare on a synthetic arena slot-truth world, plus the
attribution planning compound_spec.plan computes for it (separation and removal guard per member, which compound.py's contract path
freezes into the I4 members.by_step[step].planning block). No family is special-cased: the cases differ only in their member lists.

  nice -n 19 python3 -I -B ops/factory/v2/tests/compound/generic/build_fixtures.py          # check (exit 1 on drift)
  nice -n 19 python3 -I -B ops/factory/v2/tests/compound/generic/build_fixtures.py --write  # regenerate
"""
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(HERE)))))

from v2 import common, compound_spec as cs  # noqa: E402

# Synthetic private slot truth (config.SlotGroundTruth shape); front is the entry service. Every member target is a leaf of front
# except the chain, where svc-f -> svc-o -> svc-w.
WORLD = {'source': 'synthetic generic-compound world (tests/compound/generic)', 'entry_services': ['front'], 'slots': {
    'front': {'calls': {'c0': 'svc-a', 'c1': 'svc-b', 'c2': 'svc-c', 'c3': 'svc-d', 'c4': 'svc-e', 'c5': 'svc-f'}},
    'svc-a': {'datastores': {'d0': 'redis-a'}},
    'svc-b': {'datastores': {'d0': 'minio-b'}},
    'svc-c': {},
    'svc-d': {'queues': {'q0': 'orders'}},
    'svc-e': {},
    'svc-f': {'calls': {'c0': 'svc-o'}},
    'svc-o': {'calls': {'c1': 'svc-w'}, 'datastores': {'d0': 'pg-o'}},
    'svc-w': {'queues': {'q0': 'events'}},
}}
FR = {'schema': common.schema('fault-requirements'), 'sha256': 'a' * 64}
WP = {'schema': common.schema('world-profile', 2), 'sha256': 'b' * 64}
TIMING = {'observation_window_s': 720, 'first_onset_s': 240}
DATASTORE_METRIC = 'slot_datastore_p95_delta_s'   # a SIGNAL_METRICS entry of datastore_latency (Q01 v1-v3 metric)


def member(sid, fam, svc, slot, at_s, duration_s, signal, **params):
    m = {'step_id': sid, 'family': fam, 'target': {'service': svc, 'slot': slot}, 'signal': signal, 'fault_requirements': FR,
         'schedule': {'duration_s': duration_s, 'clear': 'by_end'}}
    m['schedule'].update(at_s if isinstance(at_s, dict) else {'at_s': at_s})
    m.update(params)
    return m


def edge(a, b, svc, slot):
    return {'from_step': a, 'to_step': b, 'service': svc, 'call_slot': slot, 'metric': cs.EDGE_I10}


CASES = {
    'f05_f09': ('independent', [member('a', 'F05', 'svc-a', 'd0', 0, 120, 'datastore_latency', slow_threshold_s=0.25),
                                member('b', 'F09', 'svc-b', 'd0', 60, 120, 'datastore_latency', slow_threshold_s=0.25)], []),
    'f06_f08': ('independent', [member('a', 'F08', 'svc-d', 'q0', 0, 120, 'queue_backlog', min_growth=20),
                                member('b', 'F06', 'svc-e', None, 60, 120, 'error_ratio')], []),
    # a non-reference pair: neither F05+F09 nor F06+F08
    'f03_f09': ('independent', [member('a', 'F03', 'svc-c', None, 0, 120, 'error_ratio'),
                                member('b', 'F09', 'svc-b', 'd0', 60, 120, 'datastore_latency', slow_threshold_s=0.25)], []),
    # a second non-reference pair, two error_ratio members (Holm across members on their binomial checks)
    'f03_f06': ('independent', [member('a', 'F03', 'svc-c', None, 0, 120, 'error_ratio'),
                                member('b', 'F06', 'svc-e', None, 60, 120, 'error_ratio')], []),
    # N = 3 causal chain a -> b -> c (each effect starts while its cause is active; svc-o calls svc-w, svc-f calls svc-o)
    # (b outlasts a and c outlasts b, so b and c have ALONE windows: TEMPORAL_ALONE)
    'chain3': ('causal_chain', [member('a', 'F07', 'svc-w', 'q0', 0, 120, 'queue_backlog', min_growth=20),
                                member('b', 'F04', 'svc-o', 'd0', {'after': {'step': 'a', 'edge': 'start', 'delay_s': 60}}, 180,
                                       'datastore_latency', slow_threshold_s=0.25),
                                member('c', 'F03', 'svc-f', None, {'after': {'step': 'b', 'edge': 'start', 'delay_s': 100}}, 140, 'error_ratio')],
               [edge('a', 'b', 'svc-o', 'c1'), edge('b', 'c', 'svc-f', 'c0')]),
}


def build(name):
    rel, ms, edges = CASES[name]
    mm = {m['step_id']: (DATASTORE_METRIC if m['signal'] == 'datastore_latency' else cs.SIGNAL_METRICS[m['signal']][0]) for m in ms}
    draft = {'schema': cs.SCHEMA, 'spec_id': 'generic-' + name.replace('_', '-'), 'relationship': rel, 'world_profile': WP,
             'members': ms, 'propagation_edges': edges, 'timing': {'tolerance_s': 2}, 'remediation': {'mode': False},
             'observation_window_s': 400, 'declared_at': '2026-11-04T11:00:00Z', 'declared_by': 'ops/factory/v2/tests/compound/generic'}
    d0 = cs.declare(draft, WORLD, TIMING)   # computes shared_budget from the world closures
    draft['shared_budget'] = d0['shared_budget']
    draft['attribution_plan'] = {'method': d0['attribution_plan']['method'], 'member_metrics': mm,
                                 'interaction_metrics': list(cs.INTERACTION_METRICS), 'rule': d0['attribution_plan']['rule']}
    spec = cs.declare(draft, WORLD, TIMING)
    probs = cs.validate(spec, TIMING)
    if probs:
        raise ValueError('%s: %s' % (name, probs))
    p = cs.plan(spec, TIMING, WORLD)
    guard = float(cs._val(cs.DEFAULT_POLICY['removal_guard_s']))
    planning = {sid: {'separation': a['separation'], 'removal_guard_s': guard, 'judged_window_s': a['judged_window_s'],
                      'contaminated_by': a['contaminated_by']} for sid, a in sorted(p['attribution']['members'].items())}
    return {'case': name, 'spec': spec, 'planning': planning, 'composition': spec['shared_budget']['composition'],
            'timing': TIMING, 'plan_causes': sorted({c['constraint'] for c in p['causes']})}


def path(name):
    return os.path.join(HERE, name + '.json')


def main(argv):
    write = '--write' in argv
    drift = []
    for name in sorted(CASES):
        txt = json.dumps(build(name), indent=1, sort_keys=True) + '\n'
        if write:
            with open(path(name), 'w') as fh:
                fh.write(txt)
        elif not os.path.exists(path(name)) or open(path(name)).read() != txt:
            drift.append(name)
    if drift:
        print('DRIFT: %s (regenerate with --write)' % drift)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
