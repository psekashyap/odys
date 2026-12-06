"""Arena executor adapter: compile a V2 experiment spec into the existing deterministic executor's inputs.

The arena executor (arena-factory-production d9-run, supervised by the V1 supervisor arena_factory.py, not in this repository) stays the ONLY
Kubernetes experiment writer. This adapter does not inject anything: it maps a V2 spec onto what the executor already supports and
refuses, with the exact reason, what it does not:

  V2 single step, family F01..F09        -> factory_plan spec, episode_shape FAULT_ONLY (FO-1: one CONTROLLED_FAULT slot whose
                                            in-episode BASELINE >= 2 min precedes onset; no separate HEALTHY episode)
  V2 two steps, causal_chain F02 -> F01  -> the pre-registered dependent compound DC-1 (arena/internal/dc1, authority revision 4)
  V2 two steps, independent              -> E3 S-INDEPENDENT-COMPOUND (independence proven structurally by the harness)
  anything else                          -> EXECUTOR_UNSUPPORTED with the missing capability named

Executor facts this relies on (cited for review): episode/plan.go:44-70,171-216 (multi-fault plans, Relationship independent |
causal_chain, offsets/TTL), episodeharness/scenario.go:41-45,228-264 (E1-E5 shapes), episodeharness/onset.go:40 (2 min minimum
baseline), records/factory_plan.py:477-507 (FO-1), arena/internal/dc1/dc1.go:37-54 (DC-1 timing).
After the executor finishes, `import_result` measures the sealed evidence with v2.measurement (see episode_import.measure_root).
"""
from . import families, spec as specmod

EXECUTOR = 'arena-factory-production d9-run (arena executor); supervisor arena_factory.py'


def compile_spec(spec, allocation, grant_path, authority_path, release, regime='small_sparse'):
    tl = specmod.timeline(spec)
    steps = [next(s for s in spec['steps'] if s['step_id'] == sid) for sid in tl['order']]
    fams = [s['family'] for s in steps]
    why = []
    for s in steps:
        if s['target'].get('selector', {}).get('name') or s['target'].get('namespace'):
            why.append('step %s: the executor targets services of the world it materializes (selected by the planner rules, '
                       'outcome-blind); an explicit external target is not expressible (EXECUTOR_UNSUPPORTED: external_target)' % s['step_id'])
    if spec['factory_auto_remediation']:
        why_rem = 'requires the arena remediation hook (branch factory-v2-remediation) in the installed release'
    else:
        why_rem = None
    if len(steps) == 1:
        plan_spec = {'campaign_id': 'FACTORY-%s' % spec['experiment_id'].upper(), 'families': fams, 'cases_per_family': 1,
                     'allocation': allocation, 'max_partitions': 64, 'release': release, 'episode_shape': 'FAULT_ONLY',
                     'regime': regime,
                     'production': {'authority': authority_path, 'grant': grant_path, 'kind': 'PRODUCTION'}}
        shape = 'FO-1 FAULT_ONLY (E2 with in-episode baseline)'
    elif len(steps) == 2 and tl['kind'] in ('overlapping', 'sequential') and fams == ['F02', 'F01']:
        plan_spec = {'compound': 'DC-1', 'relationship': 'causal_chain', 'members': fams, 'authority_revision': 4,
                     'allocation': allocation, 'release': release, 'regime': regime}
        shape = 'DC-1 dependent compound (E4 causal_chain)'
        if tl['kind'] == 'sequential':
            why.append('DC-1 is causal_chain: member B must start while A is active (episode/plan.go:206-216); spec is sequential')
    elif len(steps) == 2 and spec.get('relationship') == 'independent':
        plan_spec = {'compound': 'E3', 'relationship': 'independent', 'members': fams, 'allocation': allocation,
                     'release': release, 'regime': 'small_dense'}
        shape = 'E3 independent compound (small_dense, independence proven by the world graph)'
    else:
        plan_spec, shape = None, None
        why.append('EXECUTOR_UNSUPPORTED: %d steps %s (%s) has no executor shape; supported: 1 step, DC-1 F02->F01 causal_chain, '
                   'or a 2-step independent compound' % (len(steps), fams, tl['kind']))
    for f in fams:
        if f not in families.FAMILIES:
            why.append('unknown family %s' % f)
    return {'executor': EXECUTOR, 'shape': shape, 'plan_spec': plan_spec, 'refusals': why, 'remediation_requirement': why_rem,
            'timeline': tl}
