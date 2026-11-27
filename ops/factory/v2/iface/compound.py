"""I7 odys.factory.v2.compound-spec.v1: a generic N >= 2 member compound experiment.

Built on compound.py's contract (`_contract`: id, timing.tolerance_s, remediation.mode, members {sid: {clear}}; the timeline's
start_relations {sid: {after: {step, edge start | end, delay_s}}}) and episode/plan.go relations. Members carry {step_id, family,
target {service, slot}, schedule, signal (compound.SIGNALS key), fault_requirements (I2 ref)}; schedule is either an absolute
at_s (from the first onset) or `after` another member's start / end plus delay_s, with duration_s and the clear rule.
relationship independent | causal_chain; causal_chain needs >= 1 declared propagation edge (downstream_calls_total {service, call_slot})
between members. shared_budget states how the members' guard loads compose (additive across disjoint targets per WP4 r2 evidence,
or multiplicative); attribution_plan names how each member's effect and the interaction are attributed (I10 metrics).

1.2 (optional): observation_window_s (every member ends inside it); per member effect_window_s (<= its duration_s) and the
compound.py signal parameters min_growth (queue_backlog), slow_threshold_s (latency / datastore_latency) and match (the label
selector of the member's series). FIX (plan.go causal_chain): the member listing order is the schedule order and is the causal
order: each member starts strictly after the previous member starts and before it ends, and every propagation edge runs from an
earlier (cause) member to a later (effect) member; {service, call_slot} names where the propagation is observed.
"""
import re

from .. import common
from . import _v, metrics

SCHEMA = common.schema('compound-spec')
RELATIONSHIPS = ('independent', 'causal_chain')                                                         # = compound.RELATIONSHIPS
SIGNALS = ('error_ratio', 'latency', 'downstream_error_ratio', 'datastore_latency', 'queue_backlog')     # = compound.SIGNALS keys

SCHEDULE = _v.Obj({'duration_s': _v.Int(1, 3599), 'clear': _v.Enum('by_end', 'exact')},
                  {'at_s': _v.Int(0, 3599),
                   'after': _v.Obj({'step': _v.Str(_v.NAME_RE), 'edge': _v.Enum('start', 'end'), 'delay_s': _v.Int(0, 3599)})})
MEMBER = _v.Obj({'step_id': _v.Str(_v.NAME_RE), 'family': _v.Str(_v.FAMILY_RE),
                 'target': _v.Obj({'service': _v.Str(_v.DNS_RE), 'slot': _v.Nullable(_v.Str(_v.NAME_RE))}),
                 'schedule': SCHEDULE, 'signal': _v.Enum(*SIGNALS), 'fault_requirements': _v.Ref(common.schema('fault-requirements'))},
                {'effect_window_s': _v.Num(0, 3599, lo_open=True), 'min_growth': _v.Num(0), 'slow_threshold_s': _v.Num(0, lo_open=True),
                 'match': _v.Map(_v.Str(), re.compile(r'^[a-z_][a-z0-9_]{0,63}$'), 1, 16)})     # 1.2
EDGE = _v.Obj({'from_step': _v.Str(_v.NAME_RE), 'to_step': _v.Str(_v.NAME_RE), 'service': _v.Str(_v.DNS_RE),
               'call_slot': _v.Str(_v.NAME_RE), 'metric': _v.Str(metrics.NAME_RE)})
REQUIRED = {
    'schema': _v.Const(SCHEMA), 'spec_id': _v.Str(_v.NAME_RE), 'relationship': _v.Enum(*RELATIONSHIPS),
    'world_profile': _v.Ref(common.schema('world-profile', 2)), 'members': _v.List(MEMBER, 2, 8),
    'propagation_edges': _v.List(EDGE, 0, 32),
    'shared_budget': _v.Obj({'composition': _v.Enum('additive', 'multiplicative'), 'basis': _v.Str(),
                             'disjoint_targets': _v.Bool()}),
    'attribution_plan': _v.Obj({'method': _v.Str(), 'member_metrics': _v.Map(_v.Str(metrics.NAME_RE), _v.NAME_RE, 2),
                                'interaction_metrics': _v.List(_v.Str(metrics.NAME_RE), 1, 8), 'rule': _v.Str()}),
    'timing': _v.Obj({'tolerance_s': _v.Num(0)}), 'remediation': _v.Obj({'mode': _v.Bool()}),
    'declared_at': _v.Ts(), 'declared_by': _v.Str(), 'content_sha256': _v.Sha()}
OPTIONAL = {'notes': _v.List(_v.Str(), 0, 64), 'observation_window_s': _v.Int(1, 3599)}   # 1.2
SPEC = _v.Obj(REQUIRED, OPTIONAL)


def resolve(spec):
    """{step_id: (start_s, end_s)} of an acyclic spec (at_s, or after another member's start / end + delay_s)."""
    by = {m['step_id']: m for m in spec['members']}
    memo = {}

    def start(sid):
        if sid not in memo:
            sc = by[sid]['schedule']
            if 'at_s' in sc:
                memo[sid] = float(sc['at_s'])
            else:
                a = sc['after']
                ref = start(a['step']) + (by[a['step']]['schedule']['duration_s'] if a['edge'] == 'end' else 0)
                memo[sid] = ref + a['delay_s']
        return memo[sid]
    return {sid: (start(sid), start(sid) + by[sid]['schedule']['duration_s']) for sid in by}


def _timeline_rules(s, out):
    tl = resolve(s)
    ids = [m['step_id'] for m in s['members']]
    for i, m in enumerate(s['members']):
        if 'effect_window_s' in m and m['effect_window_s'] > m['schedule']['duration_s']:
            out.append('members[%d].effect_window_s: exceeds the member duration_s' % i)
        if 'min_growth' in m and m['signal'] != 'queue_backlog':
            out.append('members[%d].min_growth: a queue_backlog signal parameter' % i)
        if 'slow_threshold_s' in m and m['signal'] not in ('latency', 'datastore_latency'):
            out.append('members[%d].slow_threshold_s: a latency / datastore_latency signal parameter' % i)
    if 'observation_window_s' in s and max(e for _, e in tl.values()) > s['observation_window_s']:
        out.append('observation_window_s: a member ends after the observation window')
    if s['relationship'] == 'causal_chain':
        for i in range(1, len(ids)):
            (ps, pe), (cs, _) = tl[ids[i - 1]], tl[ids[i]]
            if not ps < cs < pe:
                out.append('members[%d]: causal_chain schedule order is causal order (plan.go): %s must start strictly after %s '
                           'starts (%g s) and before it ends (%g s), not at %g s' % (i, ids[i], ids[i - 1], ps, pe, cs))
        for i, e in enumerate(s['propagation_edges']):
            if e['from_step'] in ids and e['to_step'] in ids and ids.index(e['from_step']) >= ids.index(e['to_step']):
                out.append('propagation_edges[%d]: %s -> %s runs against the causal (schedule) order %s' % (
                    i, e['from_step'], e['to_step'], ids))


def _rules(s, out):
    _v.stamp_rule(s, out)
    ids = [m['step_id'] for m in s['members']]
    if len(set(ids)) != len(ids):
        out.append('members: step_id must be unique')
    roots = 0
    for i, m in enumerate(s['members']):
        sc = m['schedule']
        if ('at_s' in sc) == ('after' in sc):
            out.append('members[%d].schedule: exactly one of at_s or after' % i)
        elif 'after' in sc and sc['after']['step'] not in ids:
            out.append('members[%d].schedule.after.step: %s is not a member' % (i, sc['after']['step']))
        roots += 'at_s' in sc
    if roots == 0:
        out.append('members: at least one member has an absolute at_s')
    dep = {m['step_id']: m['schedule'].get('after', {}).get('step') for m in s['members']}
    for sid in ids:
        seen, cur = set(), sid
        while cur is not None and cur not in seen:
            seen.add(cur)
            cur = dep.get(cur)
        if cur is not None:
            out.append('members: the after relations form a cycle through %s' % cur)
            break
    else:
        if roots and len(set(ids)) == len(ids) and all(m['schedule'].get('after', {}).get('step', ids[0]) in ids for m in s['members']):
            _timeline_rules(s, out)
    for i, e in enumerate(s['propagation_edges']):
        if e['from_step'] not in ids or e['to_step'] not in ids or e['from_step'] == e['to_step']:
            out.append('propagation_edges[%d]: names two distinct member steps' % i)
    if s['relationship'] == 'causal_chain' and not s['propagation_edges']:
        out.append('propagation_edges: a causal_chain declares at least one propagation edge')
    cat = metrics.names()
    for k, m in sorted(s['attribution_plan']['member_metrics'].items()):
        if k not in ids:
            out.append('attribution_plan.member_metrics: %s is not a member' % k)
        if m not in cat:
            out.append('attribution_plan.member_metrics.%s: %s is not in the I10 catalogue' % (k, m))
    for m in s['attribution_plan']['interaction_metrics'] + [e['metric'] for e in s['propagation_edges']]:
        if m not in cat:
            out.append('attribution_plan / propagation_edges: %s is not in the I10 catalogue' % m)
    if s['shared_budget']['composition'] == 'additive' and not s['shared_budget']['disjoint_targets']:
        out.append('shared_budget.composition: additive composition needs disjoint member targets')
    tg = [(m['target']['service'], m['target']['slot']) for m in s['members']]
    if s['shared_budget']['disjoint_targets'] and len(set(tg)) != len(tg):
        out.append('shared_budget.disjoint_targets: two members share a target')


def validate(obj):
    return _v.run(SPEC, obj, _rules)


def example():
    from . import fault, world
    fr = _v.ref(fault.example())
    other = lambda fam, h: {'schema': fr['schema'], 'sha256': h * 64, 'id': 'small-sparse-s4711.' + fam}  # noqa: E731 (placeholders)
    rec = {'schema': SCHEMA, 'spec_id': 'qw-1-small-sparse-s4711', 'relationship': 'causal_chain',
           'world_profile': _v.ref(world.example_profile()),
           'members': [{'step_id': 'a', 'family': 'F07', 'target': {'service': 'svc-worker', 'slot': 'orders-q'},
                        'schedule': {'at_s': 0, 'duration_s': 180, 'clear': 'by_end'}, 'signal': 'queue_backlog', 'min_growth': 20,
                        'fault_requirements': other('F07', '1')},
                       {'step_id': 'b', 'family': 'F04', 'target': {'service': 'svc-orders', 'slot': 'pg-main'},
                        'schedule': {'after': {'step': 'a', 'edge': 'start', 'delay_s': 60}, 'duration_s': 100, 'clear': 'by_end'},
                        'signal': 'datastore_latency', 'fault_requirements': fr, 'slow_threshold_s': 0.25,
                        'match': {'service': 'svc-orders', 'datastore_slot': 'pg-main'}},
                       {'step_id': 'c', 'family': 'F02', 'target': {'service': 'frontdoor', 'slot': None},
                        'schedule': {'at_s': 90, 'duration_s': 60, 'clear': 'exact'}, 'signal': 'latency', 'slow_threshold_s': 0.5,
                        'effect_window_s': 60,
                        'fault_requirements': other('F02', '2')}],
           'propagation_edges': [{'from_step': 'b', 'to_step': 'c', 'service': 'frontdoor', 'call_slot': 'svc-orders',
                                  'metric': 'compound_propagation_edge_error_ratio'}],
           'shared_budget': {'composition': 'additive', 'basis': 'disjoint targets: guard loads add (WP4 r2 evidence)', 'disjoint_targets': True},
           'attribution_plan': {'method': "each member's own signal over its ALONE interval vs the baseline band; interaction on "
                                          'OVERLAP vs the larger ALONE value (disjoint Wilson CIs)',
                                'member_metrics': {'a': 'slot_queue_depth_growth', 'b': 'slot_datastore_slow_fraction',
                                                   'c': 'target_http_p95_delta_s'},
                                'interaction_metrics': ['compound_overlap_error_ratio_excess', 'compound_member_attribution'],
                                'rule': 'compound.py classification (BOTH_INJECTED_INTERACTING ... INADMISSIBLE), per member pair'},
           'timing': {'tolerance_s': 5}, 'remediation': {'mode': False}, 'observation_window_s': 600,
           'declared_at': '2026-11-04T09:40:00Z', 'declared_by': 'ODYS compound workstream D (EXAMPLE)'}
    return common.stamp(rec)


EXAMPLES = {SCHEMA: example}
SPECS = {SCHEMA: SPEC}
