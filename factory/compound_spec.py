"""Generic N-member compound planning, composition and acceptance on the frozen I7 odys.factory.v2.compound-spec.v1
(v2.iface.compound, plan section B I7), offline only.

The spec SHAPE is I7's (v2.iface.compound.SPEC; never redefined here): members {step_id, family, target{service, slot},
schedule{at_s | after{step, edge, delay_s}, duration_s, clear}, signal, fault_requirements ref}, relationship, propagation_edges
{from_step, to_step, service, call_slot, metric}, the DECLARED shared_budget and attribution_plan, timing.tolerance_s,
remediation.mode, declared_at/by, content_sha256. References are {schema, sha256}. at_s is relative to the first onset; the
absolute schedule comes from the executor timing (I5 experiment_options.timing: observation_window_s, first onset, recovery
observation), which plan() takes as `timing`. Nothing here injects, selects, relaxes or adopts anything; every output is a
stamped DRAFT planning record and live compound execution stays authority-gated.

validate(spec, timing)    I7 problems (v2.iface.compound.validate) + the semantic rules: families F01-F09, distinct actuators
                          (episode/plan.go DUPLICATE_FAULT_ID), distinct targets, a slot for a slot signal, the member metric
                          consistent with the signal (I10), and on the resolved schedule the plan.go rules - every member inside
                          the observation window, causal_chain = schedule order is causal order (each member starts strictly after
                          its cause and while the cause is active), at least one edge per consecutive cause -> effect pair and only
                          such edges, no duplicate edges, none for independent.
resolve(spec, timing)     the internal resolved form (absolute onset_s / ttl_s in plan.go offsets, edges as cause/effect/match).
declare(draft, world)     fills the declared shared_budget and attribution_plan from the computed topology and signals, puts the
                          order-free lists in canonical order and stamps: a valid I7 spec.
topology(r, world)        downstream closures of every member target, from an I1 world-profile.v2 (dependency_graph) or from the
                          arena private slot truth (a port of production closureOf + dc1.Downstream); pairwise overlaps; overlap
                          groups. independent needs pairwise-disjoint closures (IC-1 rule, generalised to N); causal_chain needs a
                          dependency path between every consecutive cause and effect.
compose_amplification     additive on DISJOINT closures, 1 + sum(a_i - 1) (excess load on disjoint sub-graphs adds; world-search r2
                          lever d); multiplicative inside an OVERLAP group (amplification on a shared path compounds). The declared
                          shared_budget must equal the computed rule.
attribution_plan          TARGET_DISJOINT (whole effect interval) | TEMPORAL_ALONE (ALONE windows only) | NOT_SEPARABLE (refused).
joint_recovery            after the last clear, the system error ratio AND every member's own signal back in its baseline band.
plan(spec, timing, world, measured_inputs, safety, ...)
                          stamped compound-plan record; verdict COMPOSABLE | REFUSED; `binding` names the binding constraint
                          quantitatively; shared budget and per-member power through contract_builder.build (`budget_fn`).
contract_hook (D3), episode_plan, executor_timing (I5 faults), evaluator_timeline, acceptance_plan / judge (D2).
"""
import copy
import math

from . import common, compound, contract_builder, families
from .iface import compound as i7
from .iface import _v as iv
from .iface import metrics as i10
from .iface import world as i1

SCHEMA = i7.SCHEMA
PLAN_SCHEMA = common.schema('compound-plan')
RELATIONSHIPS = i7.RELATIONSHIPS
VERDICTS = ('COMPOSABLE', 'REFUSED')
SIGNAL_KINDS = i7.SIGNALS
# Go slot naming (cN call, dN datastore, qN queue) for the arena private slot truth; I1 worlds name their slots.
SLOT_PREFIX = {'datastore_latency': 'd', 'queue_backlog': 'q'}
SLOT_SIGNALS = ('datastore_latency', 'queue_backlog')
# I7 1.2 per-member signal parameters (v2.iface.compound MEMBER optional keys; compound.py contract member keys)
SIGNAL_PARAMS = ('min_growth', 'slow_threshold_s', 'match')
EDGE_METRIC = compound.DCALLS
EDGE_I10 = 'compound_propagation_edge_error_ratio'
# I10 metrics a member's attribution metric may be, by signal (the first is declare()'s choice).
SIGNAL_METRICS = {
    # (no namespace-scoped metric: another member's effect moves it, review MAJOR-3; ATTRIBUTION_SERIES below)
    'error_ratio': ('target_non2xx_ratio_delta', 'target_non2xx_exact_binomial', 'target_pod_replaced'),
    'latency': ('target_http_p95_delta_s', 'target_http_p95_ratio'),
    # every downstream_error_ratio metric is edge-scoped (I10): none can attribute a compound member (delta review MINOR-A)
    'downstream_error_ratio': (),
    'datastore_latency': ('slot_datastore_slow_fraction', 'slot_datastore_p95_delta_s', 'slot_lock_wait_fraction', 'slot_lock_timeout_rate',
                          'slot_op_rate_ratio'),
    'queue_backlog': ('slot_queue_depth_growth', 'slot_queue_growth_rate', 'slot_queue_consume_rate_ratio', 'slot_queue_arrival_rate',
                      'slot_queue_handler_mean_s'),
}
# I10 series a member attribution metric may be measured on: the member's own target / slot / queue / pod (= q01c v2
# memberScoped). An edge, namespace, system or judged series also sees the other members' effects (delta review MINOR-A:
# edge refused, matching Go).
ATTRIBUTION_SERIES = ('target', 'slot', 'queue', 'pod')
INTERACTION_METRICS = ['compound_overlap_error_ratio_excess', 'compound_overlap_slow_fraction_excess', 'compound_member_attribution']
# Refusal classes, in binding precedence. The contract_builder classes follow the spec-level ones.
SPEC_CLASSES = ('STRUCTURE', 'TOPOLOGY', 'ATTRIBUTION', 'RECOVERY', 'MEASUREMENT')
CLASSES = SPEC_CLASSES + tuple(c for c in contract_builder.CLASSES if c not in SPEC_CLASSES)
PRECEDENCE = ('STRUCTURE', 'TOPOLOGY', 'ATTRIBUTION', 'RECOVERY', 'CAPACITY', 'SAFETY_CEILING', 'STATISTICAL_POWER', 'MEASUREMENT',
              'V1_PLANNING_BUDGET', 'EXECUTOR')
DEFAULT_POLICY = {
    # Q01 min_effect_seconds 20 s after the 15 s effect offset (contract_builder executor.effect_offset_s).
    'min_effect_s': {'value': 20.0, 'provenance': 'V1_REFERENCE', 'source': 'Q01 min_effect_seconds 20 (single-fault E2 record)'},
    'effect_offset_s': {'value': 15.0, 'provenance': 'V1_REFERENCE', 'source': 'contract_builder DEFAULT_POLICY executor.effect_offset_s'},
    'band': {'step_s': 15.0, 'min_windows': 5, 'k': 3.0},
    'recovery': {'observe_s': 60.0, 'consecutive': 3},
    # Removal guard band: after another member's removal, its transient is excluded from this member's ALONE window for the same
    # settling time an onset gets before an effect is read (the effect offset), so one member's removal never counts as another's
    # ALONE evidence (D-a request 3). DECLARED; 0 disables.
    'removal_guard_s': {'value': 15.0, 'provenance': 'DECLARED', 'source': 'symmetric with executor.effect_offset_s 15 s (onset settling)'},
    # Composition cross-term (D-a request 2): None = the r2 model (additive on disjoint downstream closures, multiplicative in an
    # overlap group); {'basis': 'shared_ancestor', 'include_entry': False} adds rho_ij (a_i - 1)(a_j - 1) for members in different
    # groups, rho_ij = Jaccard overlap of their ANCESTOR sets (services that reach both targets): between additive (rho 0) and
    # multiplicative (rho 1).
    'cross_term': None,
}
# Executor ingress bound on front door + targeted streams (worldgen CheckExternalLoad; I1 targeted_load_rule), and the stream cap
# (I5 experiment_options.targeted_load <= 2 streams).
INGRESS_MAX_RPS = 3.0
MAX_STREAMS = 2
EPS = 1e-9


def _num(x):
    return isinstance(x, (int, float)) and not isinstance(x, bool) and math.isfinite(x)


def _val(x):
    """A bare number or a provenance-carrying {value, ...}."""
    return x['value'] if isinstance(x, dict) and 'value' in x else x


def _merge(base, over):
    out = dict(base)
    for k, v in (over or {}).items():
        out[k] = _merge(base[k], v) if isinstance(v, dict) and isinstance(base.get(k), dict) and 'value' not in v else v
    return out


def ref(rec):
    """The {schema, sha256} reference of a stamped record."""
    return iv.ref(rec)


# ---------------------------------------------------------------- I7 spec: canonical form, resolution, validation

def _edge_key(e):
    return common.canonical([e.get('from_step'), e.get('to_step'), e.get('service'), e.get('call_slot'), e.get('metric')])


def canonical(spec):
    """The spec with I7's order-free lists in canonical order (members by step_id, propagation_edges by their fields) and without
    its stamp. Listing order carries no meaning in I7: the schedule and the edges name the order."""
    c = {k: v for k, v in spec.items() if k != 'content_sha256'}
    if isinstance(c.get('members'), list):
        c['members'] = sorted(c['members'], key=lambda m: str((m or {}).get('step_id')))
    if isinstance(c.get('propagation_edges'), list):
        c['propagation_edges'] = sorted(c['propagation_edges'], key=_edge_key)
    return c


def spec_sha256(spec):
    """sha256 of the canonical spec: independent of member and edge listing order (content_sha256 is of the listing as stamped)."""
    return common.sha256_obj(canonical(spec))


def relative_schedule(spec):
    """{step_id: (start_s, duration_s)} relative to the first onset, resolving at_s / after (I7 rules guarantee no cycle)."""
    ms = {m['step_id']: m for m in spec['members']}
    out = {}

    def start(sid, depth=0):
        if sid in out:
            return out[sid][0]
        sc = ms[sid]['schedule']
        if 'at_s' in sc:
            t = float(sc['at_s'])
        else:
            af = sc['after']
            ref_ = start(af['step'], depth + 1)
            t = ref_ + (float(ms[af['step']]['schedule']['duration_s']) if af['edge'] == 'end' else 0.0) + float(af['delay_s'])
        out[sid] = (t, float(sc['duration_s']))
        return t
    for sid in ms:
        start(sid)
    t0 = min(v[0] for v in out.values())
    return {sid: (t - t0, d) for sid, (t, d) in out.items()}


def first_onset(timing):
    """Absolute offset (from the start of OBSERVING) of the first member onset: timing.first_onset_s, else the I5 rule
    baseline_s + MIN_ONSET_AFTER_BASELINE_S."""
    if _num((timing or {}).get('first_onset_s')):
        return float(timing['first_onset_s'])
    from .iface import executor as i5
    return float(timing['baseline_s']) + i5.MIN_ONSET_AFTER_BASELINE_S


def resolve(spec, timing=None):
    """The internal resolved form: members with absolute schedule {onset_s, ttl_s} (plan.go offsets) in schedule order, edges as
    {cause, effect, observation{match}}; observation window and recovery observation from the timing (None when not given)."""
    rel = relative_schedule(spec)
    t0 = first_onset(timing) if timing else 0.0
    ms = []
    for m in spec['members']:
        st, d = rel[m['step_id']]
        # I7 1.2: the member's signal parameters (min_growth, slow_threshold_s, match) travel with its signal; effect_window_s with it
        sig = dict({'kind': m['signal']}, **{k: copy.deepcopy(m[k]) for k in SIGNAL_PARAMS if k in m})
        rm = {'step_id': m['step_id'], 'family': m['family'],
              'target': dict({'service': m['target']['service']}, **({'slot': m['target']['slot']} if m['target'].get('slot') else {})),
              'schedule': {'onset_s': t0 + st, 'ttl_s': d, 'clear': m['schedule']['clear']}, 'signal': sig}
        if 'effect_window_s' in m:
            rm['effect_window_s'] = float(m['effect_window_s'])
        ms.append(rm)
    ms.sort(key=lambda m: (m['schedule']['onset_s'], m['step_id']))
    edges = [{'cause': e['from_step'], 'effect': e['to_step'], 'metric': e['metric'],
              'observation': {'match': {'service': e['service'], 'call_slot': e['call_slot']}}}
             for e in sorted(spec.get('propagation_edges') or [], key=_edge_key)]
    # I7 1.2 observation_window_s is relative to the first onset; the executor timing's is absolute (plan.go offsets). Without a
    # timing the first onset is 0 and the two coincide; with one, the spec window must not outlast the executor's.
    w7 = float(spec['observation_window_s']) if _num(spec.get('observation_window_s')) else None
    W = float(timing['observation_window_s']) if timing and _num(timing.get('observation_window_s')) else None
    r = {'spec_id': spec['spec_id'], 'relationship': spec['relationship'], 'members': ms, 'propagation': {'edges': edges},
         'observation_window_s': W if W is not None else (t0 + w7 if w7 is not None else None), 'spec_observation_window_s': w7,
         'first_onset_s': t0}
    if timing and _num(timing.get('recovery_observation_s')):
        r['recovery'] = {'observe_s': float(timing['recovery_observation_s'])}
    return r


def signal_of(member):
    """The resolved member's signal {'kind', ...}."""
    s = member.get('signal')
    return dict(s) if isinstance(s, dict) else {'kind': s}


def order(r):
    """Member step_ids in schedule order (onset, then step_id)."""
    return [m['step_id'] for m in sorted(r['members'], key=lambda m: (_val(m['schedule']['onset_s']), m['step_id']))]


def _end(m):
    return float(_val(m['schedule']['onset_s'])) + float(_val(m['schedule']['ttl_s']))


def role_of(r):
    """{step_id: role}: the schedule-position role of each member (A, B, C, ... in schedule order; Go CompoundMember.Role)."""
    return {sid: chr(ord('A') + i) for i, sid in enumerate(order(r))}


def validate(spec, timing=None, requirements=None):
    """I7 problems first (v2.iface.compound.validate); then the semantic rules on the resolved schedule. requirements =
    {sha256: I2 fault-requirements record} (the members' fault_requirements refs): each member's role must be one its family
    adapter allows (I2 `compound_roles_allowed`, absent = any role; no family is named here). Never raises."""
    why = i7.validate(spec)
    if why:
        return why
    ms = spec['members']
    acts, tgts = {}, {}
    mm = spec['attribution_plan']['member_metrics']
    for m in ms:
        sid, fam, w = m['step_id'], m['family'], 'member %s' % m['step_id']
        if fam not in families.FAMILIES:
            why.append('%s: family %r is not one of %s' % (w, fam, sorted(families.FAMILIES)))
        else:
            act = families.FAMILIES[fam]['actuator']
            if act in acts:   # episode/plan.go DUPLICATE_FAULT_ID: one lifecycle per fault id
                why.append('%s: actuator %s already scheduled by member %s (episode plan DUPLICATE_FAULT_ID: one lifecycle per '
                           'fault id)' % (w, act, acts[act]))
            acts[act] = sid
        key = (m['target']['service'], m['target'].get('slot') or '')
        if key in tgts:
            why.append('%s: target %s/%s is also member %s\'s target (two faults on one target are not separable)' % (
                w, key[0], key[1] or '-', tgts[key]))
        tgts[key] = sid
        if m['signal'] in SLOT_SIGNALS and not m['target'].get('slot'):
            why.append('%s: signal %s is read on the target\'s %s; target.slot is null' % (w, m['signal'], compound.SLOT_LABEL[m['signal']]))
        if sid not in mm:
            why.append('attribution_plan.member_metrics: member %s has no attribution metric' % sid)
        elif not SIGNAL_METRICS[m['signal']]:
            why.append('member %s: signal %s has no member-scoped I10 metric (only edge-scoped ones); it cannot be a compound member '
                       'signal' % (sid, m['signal']))
        elif mm[sid] not in SIGNAL_METRICS[m['signal']]:
            why.append('attribution_plan.member_metrics.%s: %s does not measure signal %s (one of %s)' % (
                sid, mm[sid], m['signal'], SIGNAL_METRICS[m['signal']]))
        elif i10.CATALOGUE.get(mm[sid], {}).get('series') not in ATTRIBUTION_SERIES:
            why.append('attribution_plan.member_metrics.%s: %s is a %s-scoped I10 metric; another member\'s effect moves it, so it '
                       'cannot attribute %s (series %s only)' % (sid, mm[sid], i10.CATALOGUE.get(mm[sid], {}).get('series'), sid,
                                                                 '/'.join(ATTRIBUTION_SERIES)))
    if why:
        return why
    r = resolve(spec, timing)
    W = r['observation_window_s']
    w7 = r['spec_observation_window_s']
    if w7 is not None and W is not None and r['first_onset_s'] + w7 > W + EPS:
        why.append('observation_window_s: the spec window %.6g s from the first onset %.6g s ends at %.6g s, beyond the executor '
                   'observation window %.6g s' % (w7, r['first_onset_s'], r['first_onset_s'] + w7, W))
    for m in r['members']:
        if W is not None and _end(m) > W + EPS:
            why.append('member %s: ends at %.6g s beyond the observation window %.6g s (episode plan SCHEDULE_EXCEEDS_WINDOW)' % (
                m['step_id'], _end(m), W))
    ordr = order(r)
    by = {m['step_id']: m for m in r['members']}
    edges = spec['propagation_edges']
    seen = set()
    for i, e in enumerate(edges):
        k = _edge_key(e)
        if k in seen:
            why.append('propagation_edges[%d] %s -> %s duplicates an earlier edge' % (i, e['from_step'], e['to_step']))
        seen.add(k)
        if e['metric'] != EDGE_I10:
            why.append('propagation_edges[%d]: metric %s; a propagation edge is measured as %s' % (i, e['metric'], EDGE_I10))
    if spec['relationship'] == 'causal_chain':
        for p, c in zip(ordr, ordr[1:]):
            P, C = by[p], by[c]
            if C['schedule']['onset_s'] <= P['schedule']['onset_s']:
                why.append('causal_chain: effect %s does not start after its cause %s (episode plan INVALID_OVERLAP_SEMANTICS)' % (c, p))
            if C['schedule']['onset_s'] >= _end(P):
                why.append('causal_chain: effect %s starts after its cause %s has ended (episode plan INVALID_OVERLAP_SEMANTICS)' % (c, p))
        consec = set(zip(ordr, ordr[1:]))
        have = set()
        for i, e in enumerate(edges):
            pair = (e['from_step'], e['to_step'])
            have.add(pair)
            if pair not in consec:
                why.append('propagation_edges[%d] %s -> %s is not a consecutive cause -> effect pair of %s' % (i, pair[0], pair[1], ordr))
        for pair in sorted(consec - have):
            why.append('causal_chain: no propagation edge for %s -> %s' % pair)
    elif edges:
        why.append('independent: propagation edges claim a cascade; use causal_chain or drop them')
    if requirements is not None:
        roles = role_of(r)
        for m in spec['members']:
            req = requirements.get(m['fault_requirements']['sha256'])
            if req is None:
                continue   # plan() refuses a missing record; validate checks only what it is given
            allowed = req.get('compound_roles_allowed')   # I2: absent = ['any']; 'any' stands alone and allows every role
            if allowed is not None and 'any' not in allowed and roles[m['step_id']] not in allowed:
                why.append('member %s (%s) is compound role %s; its family adapter allows only %s (I2 compound_roles_allowed, %s)' % (
                    m['step_id'], m['family'], roles[m['step_id']], list(allowed), req.get('requirements_id')))
    return why


def declare(draft, world=None, timing=None, notes=None):
    """A stamped, canonical I7 spec from a draft whose shared_budget / attribution_plan may be absent: shared_budget from the
    computed topology (disjoint -> additive, an overlap group -> multiplicative), attribution_plan from the member signals (the
    first I10 metric of each signal) unless declared. The draft's other fields are kept as given."""
    d = canonical(draft)
    if 'shared_budget' not in d:
        try:
            r = resolve(dict(d, propagation_edges=d.get('propagation_edges') or []), timing)
            topo, _, _ = topology(r, world)
            rule = composition_rule(topo['groups']) if topo.get('closures') else 'multiplicative'
        except (KeyError, TypeError, ValueError):
            rule, topo = 'multiplicative', {'closures': None}
        disjoint = bool(topo.get('closures')) and rule == 'additive'
        d['shared_budget'] = {'composition': 'additive' if rule == 'additive' else 'multiplicative', 'disjoint_targets': disjoint,
                              'basis': ('disjoint downstream closures: excess guard loads add (world-search r2 lever d)' if disjoint else
                                        'overlapping or unproven closures: amplification on a shared path compounds (multiplicative)')}
    if 'attribution_plan' not in d:
        d['attribution_plan'] = {
            'method': ("each member's own-target signal over its attributable window (TARGET_DISJOINT: whole effect interval; "
                       'otherwise its ALONE windows) vs the in-episode baseline; interaction on OVERLAP vs the additive expectation'),
            'member_metrics': {m['step_id']: (SIGNAL_METRICS[m['signal']] or ('none',))[0] for m in d['members']},
            'interaction_metrics': list(INTERACTION_METRICS), 'rule': 'compound_spec.acceptance_plan (Holm across members) + compound.py'}
    if notes:
        d['notes'] = list(notes)
    return common.stamp(d)


# ---------------------------------------------------------------- topology (port of the Go closure rules)

def downstream(slots, service):
    """dc1.Downstream: every node reachable from service:<svc> over calls, routes, datastores and consumed queues."""
    g = {}

    def edge(a, b):
        g.setdefault(a, []).append(b)
    for svc, s in slots.items():
        frm, pub = 'service:' + svc, set()
        for tgt in (s.get('calls') or {}).values():
            if tgt.startswith('queue:'):
                edge(frm, tgt)
                pub.add(tgt[6:])
            else:
                edge(frm, 'service:' + tgt)
        for tl in (s.get('routes') or {}).values():
            for tgt in tl:
                edge(frm, 'service:' + tgt)
        for ds in (s.get('datastores') or {}).values():
            edge(frm, 'datastore:' + ds)
        for q in (s.get('queues') or {}).values():
            if q in pub:
                edge(frm, 'queue:' + q)
            else:
                edge('queue:' + q, frm)
    seen, st = set(), ['service:' + service]
    while st:
        n = st.pop()
        if n in seen:
            continue
        seen.add(n)
        st.extend(g.get(n, ()))
    return seen


def closure_of(slots, service, slot=''):
    """production.closureOf: the service's downstream plus the resource its service-local slot names. Raises ValueError."""
    if service not in slots:
        raise ValueError('the world does not map %s' % service)
    s, out = slots[service], downstream(slots, service)
    if not slot:
        return out
    if slot[0] == 'c':
        tgt = (s.get('calls') or {}).get(slot)
        if tgt is None:
            raise ValueError('%s has no call slot %s' % (service, slot))
        if tgt.startswith('queue:'):
            q = tgt[6:]
            out.add('queue:' + q)
            for svc, st in slots.items():
                publishes = any(t == 'queue:' + q for t in (st.get('calls') or {}).values())
                if not publishes and q in (st.get('queues') or {}).values():
                    out |= downstream(slots, svc)
        else:
            out |= downstream(slots, tgt)
    elif slot[0] == 'd':
        ds = (s.get('datastores') or {}).get(slot)
        if ds is None:
            raise ValueError('%s has no datastore slot %s' % (service, slot))
        out.add('datastore:' + ds)
    elif slot[0] == 'q':
        q = (s.get('queues') or {}).get(slot)
        if q is None:
            raise ValueError('%s has no queue slot %s' % (service, slot))
        out.add('queue:' + q)
    else:
        raise ValueError('%s slot %r' % (service, slot))
    return out


def i1_downstream(profile, service):
    """Downstream closure over an I1 world-profile.v2 dependency_graph: sync_http from -> to; datastore from -> datastore:<to>;
    async_queue from -> queue:<to>:<slot> -> to (the consumer)."""
    g = {}
    for e in profile['dependency_graph']['edges']:
        frm = 'service:' + e['from']
        if e['kind'] == 'sync_http':
            g.setdefault(frm, []).append('service:' + e['to'])
        elif e['kind'] == 'datastore':
            g.setdefault(frm, []).append('datastore:' + e['to'])
        else:
            q = 'queue:%s:%s' % (e['to'], e['slot'])
            g.setdefault(frm, []).append(q)
            g.setdefault(q, []).append('service:' + e['to'])
    seen, st = set(), ['service:' + service]
    while st:
        n = st.pop()
        if n not in seen:
            seen.add(n)
            st.extend(g.get(n, ()))
    return seen


def i1_closure_of(profile, service, slot=None, signal=None):
    """I1 closure of one member target: the service's downstream plus the resource its slot names (a datastore slot -> the
    datastore edge's resource, a consumer queue slot -> its queue node). Raises ValueError."""
    svc = {x['name']: x for x in profile['services']}.get(service)
    if svc is None:
        raise ValueError('the world does not map %s' % service)
    out = i1_downstream(profile, service)
    if not slot:
        return out
    ds = {x['slot'] for x in svc['datastore_slots']}
    qs = {x['slot']: x['role'] for x in svc['queue_slots']}
    if signal == 'datastore_latency' and slot not in ds:
        raise ValueError('%s has no datastore slot %s' % (service, slot))
    if signal == 'queue_backlog' and qs.get(slot) != 'consumer':
        raise ValueError('%s has no consumer queue slot %s' % (service, slot))
    for e in profile['dependency_graph']['edges']:
        if e['slot'] == slot and e['kind'] == 'datastore' and e['from'] == service:
            out.add('datastore:' + e['to'])
        if e['slot'] == slot and e['kind'] == 'async_queue' and service in (e['from'], e['to']):
            out.add('queue:%s:%s' % (e['to'], e['slot']))
            out |= i1_downstream(profile, e['to'])
    if slot not in ds and slot not in qs and not any(e['slot'] == slot and e['from'] == service for e in profile['dependency_graph']['edges']):
        raise ValueError('%s has no slot %s' % (service, slot))
    return out


def _is_i1(world):
    return isinstance(world, dict) and world.get('schema') == i1.PROFILE_SCHEMA


def topology(r, world):
    """Closures, pairwise overlaps, overlap groups and the relationship's topology findings (refusal causes, conditions).

    world: an I1 world-profile.v2 record (dependency_graph; front_door = the entry service), or the arena private slot truth
    {'slots': {service: SlotGroundTruth{calls, routes, queues, datastores}}, 'entry_services': [...], 'source': ...}, or
    {'closures': {service: [nodes]}, ...} (precomputed; slot resources then are not added)."""
    spec = r
    ms = {m['step_id']: m for m in spec['members']}
    ordr = order(spec)
    rel = spec['relationship']
    if _is_i1(world):
        src = 'world-profile.v2 %s (%s)' % (world['world']['world_id'], world['content_sha256'][:12])
        world = {'i1': world, 'source': src, 'entry_services': [x['name'] for x in world['services'] if x['role'] == 'front_door']}
    out = {'source': (world or {}).get('source'), 'closures': {}, 'pairwise': [], 'groups': [], 'proven': False}
    causes, conds = [], []
    if not world or not (world.get('slots') or world.get('closures') or world.get('i1')):
        causes.append({'class': 'TOPOLOGY', 'constraint': 'world.slot_truth',
                       'detail': 'no world slot truth: the %s topology rule cannot be proven' % rel, 'value': 0, 'limit': 1})
        out['groups'] = [list(ordr)]   # unproven: one group (multiplicative, conservative)
        return out, causes, conds
    entry = set(world.get('entry_services') or [])
    clo = {}
    for sid in ordr:
        t = ms[sid]['target']
        if t['service'] in entry:
            causes.append({'class': 'TOPOLOGY', 'constraint': 'target.entry_service.' + sid,
                           'detail': '%s target %s is an entry service (front-door load is shared by every member)' % (sid, t['service'])})
        kind = signal_of(ms[sid])['kind']
        try:
            if world.get('i1'):
                clo[sid] = i1_closure_of(world['i1'], t['service'], t.get('slot'), kind)
            elif world.get('slots'):
                if kind in SLOT_PREFIX and not (t.get('slot') or '').startswith(SLOT_PREFIX[kind]):
                    raise ValueError('%s: signal %s is read on a %s (%sN) of %s; target.slot is %r' % (
                        sid, kind, compound.SLOT_LABEL[kind], SLOT_PREFIX[kind], t['service'], t.get('slot')))
                clo[sid] = closure_of(world['slots'], t['service'], t.get('slot') or '')
            else:
                if t['service'] not in world['closures']:
                    raise ValueError('the world does not map %s' % t['service'])
                clo[sid] = set(world['closures'][t['service']])
        except ValueError as e:
            causes.append({'class': 'TOPOLOGY', 'constraint': 'target.' + sid, 'detail': str(e)})
    if len(clo) != len(ordr):
        out['groups'] = [list(ordr)]
        return out, causes, conds
    out['closures'] = {sid: sorted(c) for sid, c in clo.items()}
    # Ancestors: the in-world services whose downstream reaches the member's target (entry services listed apart).
    if world.get('i1'):
        svcs = [x['name'] for x in world['i1']['services']]
        down = lambda v: i1_downstream(world['i1'], v)   # noqa: E731
    elif world.get('slots'):
        svcs = list(world['slots'])
        down = lambda v: downstream(world['slots'], v)   # noqa: E731
    else:
        svcs = list(world['closures'])
        down = lambda v: set(world['closures'][v])   # noqa: E731
    reach = {v: down(v) for v in svcs}
    anc = {sid: sorted(v for v in svcs if v != ms[sid]['target']['service'] and 'service:' + ms[sid]['target']['service'] in reach[v])
           for sid in ordr}
    out['ancestors'] = anc
    out['entry_services'] = sorted(entry)
    parent = {s: s for s in ordr}

    def find(x):
        while parent[x] != x:
            x = parent[x]
        return x
    for i, a in enumerate(ordr):
        for b in ordr[i + 1:]:
            shared = sorted(clo[a] & clo[b])
            ta, tb = ms[a]['target']['service'], ms[b]['target']['service']
            path = ('service:' + tb in clo[a]) or ('service:' + ta in clo[b])
            ua, ub = set(anc[a]), set(anc[b])
            ua_x, ub_x = ua - entry, ub - entry
            jac = lambda x, y: (len(x & y) / len(x | y)) if (x | y) else 0.0   # noqa: E731
            out['pairwise'].append({'members': [a, b], 'overlap': bool(shared), 'shared': shared, 'shared_n': len(shared),
                                    'dependency_path': path, 'composition': 'multiplicative' if shared else 'additive',
                                    'shared_ancestors': sorted(ua & ub), 'rho_shared_ancestor': jac(ua_x, ub_x),
                                    'rho_shared_ancestor_with_entry': jac(ua, ub)})
            if shared:
                parent[find(b)] = find(a)
    groups = {}
    for s in ordr:
        groups.setdefault(find(s), []).append(s)
    out['groups'] = sorted(groups.values(), key=lambda g: ordr.index(g[0]))
    pw = {tuple(p['members']): p for p in out['pairwise']}
    if rel == 'independent':
        for p in out['pairwise']:
            if p['overlap']:
                causes.append({'class': 'TOPOLOGY', 'constraint': 'independence.%s+%s' % tuple(p['members']),
                               'detail': 'independent members %s and %s share %d downstream node(s) %s (arena.ic.downstream-closures-'
                                         'disjoint.v1 needs 0)' % (p['members'][0], p['members'][1], p['shared_n'], p['shared'][:6]),
                               'value': p['shared_n'], 'limit': 0})
    else:
        for c, e in zip(ordr, ordr[1:]):
            p = pw.get((c, e)) or pw.get((e, c))
            if not p['dependency_path']:
                causes.append({'class': 'TOPOLOGY', 'constraint': 'causal_path.%s->%s' % (c, e),
                               'detail': 'causal_chain %s -> %s: neither target reaches the other in the world dependency graph '
                                         '(%d shared node(s)); no propagation path exists' % (c, e, p['shared_n']),
                               'value': 0, 'limit': 1})
    out['proven'] = not causes
    if out['proven']:
        conds.append('topology is proven on %s; the harness must re-prove it on the re-judged world before injection'
                     % (world.get('source') or 'the supplied slot truth'))
    return out, causes, conds


# ---------------------------------------------------------------- composition

def compose_amplification(amps, active, groups, removal_of=None, rho=None):
    """1 + sum over overlap groups of (prod over the group's active members of max(1, a_i) - 1); removal_of contributes its
    removal value. Disjoint groups add (their excess load lands on disjoint sub-graphs); members inside a group multiply.
    rho = {frozenset({i, j}): rho_ij}: the shared-ancestor cross-term rho_ij (a_i - 1)(a_j - 1) between members of different
    groups (rho 0 = additive, rho 1 = the pair multiplicative)."""
    tot = 1.0
    act = set(active) | ({removal_of} if removal_of else set())
    if rho:
        gi = {sid: k for k, g in enumerate(groups) for sid in g}
        x = {sid: max(1.0, amps[sid]['removal'] if sid == removal_of else amps[sid]['fault']) - 1.0 for sid in act}
        for pair, r_ in rho.items():
            i, j = sorted(pair)
            if i in act and j in act and gi.get(i) != gi.get(j):
                tot += float(r_) * x[i] * x[j]
    for g in groups:
        prod, any_ = 1.0, False
        for sid in g:
            if sid in act:
                v = amps[sid]['removal'] if sid == removal_of else amps[sid]['fault']
                prod *= max(1.0, v)
                any_ = True
        if any_:
            tot += prod - 1.0
    return tot


def composition_rule(groups):
    if all(len(g) == 1 for g in groups):
        return 'additive'
    if len(groups) == 1:
        return 'multiplicative'
    return 'grouped'


def _steps(spec, judged=None, effect_caps=None):
    """contract_builder steps in schedule order. judged = {step_id: judged_window_s}: the attributable window the member is judged
    over (attribution_plan), handed over as `judged_window_s` so the builder can power the member on it (interface request to
    Workstream A; today's builder ignores the key and powers the ALONE window - plan() detects which one was powered)."""
    by = {m['step_id']: m for m in spec['members']}
    out = []
    for s in order(spec):
        st = {'step_id': s, 'family': by[s]['family'], 'offset_s': float(_val(by[s]['schedule']['onset_s'])),
              'ttl_s': float(_val(by[s]['schedule']['ttl_s'])), 'target': dict(by[s]['target'])}
        if judged and s in judged:
            st['judged_window_s'] = float(judged[s])
        if effect_caps and s in effect_caps:
            # contract_builder powers the member on min(ALONE, effect_window_s): the guarded ALONE window and any declared effect
            # window (a remediated member) are handed over through its existing key
            st['effect_window_s'] = float(effect_caps[s])
        out.append(st)
    return out


def composition(spec, groups, amps, rho=None):
    """Phases / removal events of the composed multiplier under the grouped rule (plus the cross-term when rho is given), with the
    pure additive and multiplicative peaks beside it (reported, never deciding)."""
    seg, rem = contract_builder.segments(_steps(spec))
    singles = [[s] for s in order(spec)]
    allg = [list(order(spec))]
    ph = [{'segment': [a, b], 'active': list(on), 'mult': compose_amplification(amps, on, groups, rho=rho)} for a, b, on in seg]
    ev = [{'t': t, 'removed': sid, 'others_active': list(o), 'mult': compose_amplification(amps, o, groups, removal_of=sid, rho=rho)}
          for t, sid, o in rem]

    def peak(gs):
        return max([compose_amplification(amps, on, gs) for _, _, on in seg] +
                   [compose_amplification(amps, o, gs, removal_of=sid) for _, sid, o in rem] + [1.0])
    return {'rule': composition_rule(groups), 'groups': groups, 'phases': ph, 'removal_events': ev,
            'peak': max([p['mult'] for p in ph] + [e['mult'] for e in ev] + [1.0]),
            'peak_additive': peak(singles), 'peak_multiplicative': peak(allg)}


# ---------------------------------------------------------------- windows, attribution, recovery

def subtract(segs, cuts):
    """[[a, b]] minus the union of [[c, d]] (both sorted or not); empty pieces dropped."""
    out = [list(x) for x in segs]
    for c, d in cuts:
        nxt = []
        for a, b in out:
            if d <= a or c >= b:
                nxt.append([a, b])
                continue
            if a < c:
                nxt.append([a, c])
            if d < b:
                nxt.append([d, b])
        out = nxt
    return [x for x in out if x[1] - x[0] > EPS]


def windows(spec, effect_offset_s, removal_guard_s=0.0, effect_windows=None):
    """Per member: its active interval, its judged effect interval (onset + offset to the end, or to onset + its declared
    effect_window_s), ALONE and OVERLAP segments inside it. ALONE excludes (r_j, r_j + removal_guard_s] after every other
    member's removal r_j (the guard band; `guard_cut` lists what it removed)."""
    st = _steps(spec)
    seg, _ = contract_builder.segments(st)
    out = {}
    ends = {s['step_id']: s['offset_s'] + s['ttl_s'] for s in st}
    for s in st:
        sid, a0, end = s['step_id'], s['offset_s'] + effect_offset_s, s['offset_s'] + s['ttl_s']
        ew = (effect_windows or {}).get(sid)
        e_end = min(end, s['offset_s'] + float(ew)) if ew is not None else end
        clip = lambda a, b: [max(a, a0), min(b, e_end)]   # noqa: E731
        alone0 = [clip(a, b) for a, b, on in seg if on == (sid,) and min(b, e_end) > max(a, a0)]
        cuts = [[ends[o], ends[o] + removal_guard_s] for o in ends if o != sid and removal_guard_s > 0]
        alone = subtract(alone0, cuts)
        over = [clip(a, b) for a, b, on in seg if sid in on and len(on) > 1 and min(b, e_end) > max(a, a0)]
        out[sid] = {'active': [s['offset_s'], end], 'effect': [a0, e_end] if e_end > a0 else None,
                    'effect_s': max(0.0, e_end - a0), 'alone': alone, 'alone_s': sum(b - a for a, b in alone),
                    'alone_unguarded_s': sum(b - a for a, b in alone0), 'guard_cut': cuts,
                    'overlap': over, 'overlap_s': sum(b - a for a, b in over),
                    'effect_window_s': float(ew) if ew is not None else None}
    first = min(s['offset_s'] for s in st)
    return {'baseline': [0.0, first], 'baseline_s': first, 'members': out,
            'overlap_any_s': sum(b - a for a, b, on in seg if len(on) > 1)}


def attribution_plan(spec, topo, win, min_effect_s):
    """Which observation separates each member from the others; causes for every NOT_SEPARABLE member."""
    ms = {m['step_id']: m for m in spec['members']}
    clo = {k: set(v) for k, v in (topo.get('closures') or {}).items()}
    plan, causes = {}, []
    for sid in order(spec):
        m, w = ms[sid], win['members'][sid]
        sig = signal_of(m)
        tgt = m['target']
        match = sig.get('match') or dict({'service': tgt['service']}, **({compound.SLOT_LABEL[sig['kind']]: tgt.get('slot')}
                                                                        if sig['kind'] in compound.SLOT_LABEL else {}))
        if clo:
            # another member contaminates sid's own-target signal when its target lies in sid's downstream closure
            contam = [o for o in order(spec) if o != sid and 'service:' + ms[o]['target']['service'] in clo[sid]]
        else:
            contam = [o for o in order(spec) if o != sid]
        if not contam:
            sep, judged_s, basis = 'TARGET_DISJOINT', w['effect_s'], ('no other member target lies in %s\'s downstream closure: its '
                                                                    'own-target signal is attributable over its whole effect interval' % sid)
        elif w['alone_s'] > 0:
            sep, judged_s, basis = 'TEMPORAL_ALONE', w['alone_s'], ('member(s) %s lie in %s\'s closure: only its ALONE windows %s '
                                                                  'separate it' % (contam, sid, w['alone']))
        else:
            sep, judged_s, basis = 'NOT_SEPARABLE', 0.0, ('member(s) %s lie in %s\'s closure and it has no ALONE window' % (contam, sid))
        plan[sid] = {'family': m['family'], 'own_observation': {'signal': sig['kind'], 'metric': compound.SIGNALS[sig['kind']],
                                                                'match': match},
                     'separation': sep, 'contaminated_by': contam, 'judged_window_s': judged_s, 'basis': basis,
                     'alone_windows': w['alone'], 'overlap_windows': w['overlap']}
        if sep == 'NOT_SEPARABLE':
            causes.append({'class': 'ATTRIBUTION', 'constraint': 'attribution.' + sid, 'detail': basis, 'value': 0.0,
                           'limit': min_effect_s})
        elif judged_s < min_effect_s - EPS:
            causes.append({'class': 'ATTRIBUTION', 'constraint': 'attribution.%s.window' % sid,
                           'detail': '%s (%s) is judged over %.6g s < the minimum effect window %.6g s' % (sid, sep, judged_s, min_effect_s),
                           'value': judged_s, 'limit': min_effect_s})
    system = {'signals': ['system.error_ratio', 'system.slow_fraction'],
              'separation': 'TEMPORAL: system-level measures are shared by every member; OVERLAP vs each member-ALONE window',
              'interaction_estimable': win['overlap_any_s'] > 0 and all(w['alone_s'] > 0 for w in win['members'].values()),
              'overlap_s': win['overlap_any_s']}
    if spec['relationship'] == 'causal_chain':
        system['propagation'] = [{'cause': e['cause'], 'effect': e['effect'], 'metric': EDGE_METRIC, 'match': e['observation']['match']}
                                 for e in spec['propagation']['edges']]
    return {'members': plan, 'system': system}, causes


def joint_recovery(spec, pol, win, attribution):
    """The joint-recovery requirement and its schedule check."""
    rc = dict(pol['recovery'], **(spec.get('recovery') or {}))
    obs, k = float(_val(rc['observe_s'])), int(rc['consecutive'])
    W = float(_val(spec['observation_window_s']))
    t_last = max(w['active'][1] for w in win['members'].values())
    step = float(pol['band']['step_s'])
    req = {'after_s': t_last, 'observe_s': obs, 'consecutive': k, 'step_s': step, 'band_k': pol['band']['k'],
           'signals': ['system.error_ratio'] + ['%s.%s' % (s, a['own_observation']['signal']) for s, a in attribution['members'].items()],
           'rule': ('JOINT: after the last member clears (t = %.6g s), the system error ratio AND every member\'s own-target signal '
                    'are back inside their in-episode baseline band (mean +- %g sd of %g s windows) for %d consecutive windows within '
                    '%.6g s; a signal that cannot be measured is INCONCLUSIVE, never recovered' % (t_last, pol['band']['k'], step, k, obs)),
           'window_end_s': t_last + obs}
    causes = []
    if t_last + obs > W + EPS:
        causes.append({'class': 'RECOVERY', 'constraint': 'joint_recovery.window',
                       'detail': 'last clear %.6g s + recovery observation %.6g s = %.6g s > observation window %.6g s' % (t_last, obs, t_last + obs, W),
                       'value': t_last + obs, 'limit': W})
    if k * step > obs + EPS:
        causes.append({'class': 'RECOVERY', 'constraint': 'joint_recovery.consecutive',
                       'detail': '%d consecutive %.6g s windows need %.6g s > observe_s %.6g s' % (k, step, k * step, obs),
                       'value': k * step, 'limit': obs})
    return req, causes


# ---------------------------------------------------------------- D3: contract hook and shared budget

def _num_in(x, what):
    """Value of a contract_builder provenance number (fail closed)."""
    if not isinstance(x, dict) or not _num(x.get('value')) or x.get('provenance') not in contract_builder.PROVENANCES:
        raise contract_builder.ContractError('%s: a number with provenance {value, provenance, source} is required, got %r' % (what, x))
    return float(x['value'])


def targeted_amplification(world, service, mult):
    """Downstream HTTP load per request sent straight to `service` (D-a model, upper bound): sum over the services in its
    downstream closure (itself included) of their multiplicity / mult(service). world: arena slot truth {'slots'} or an I1
    world-profile.v2; mult: {service: HTTP multiplicity per front-door request}."""
    if _is_i1(world):
        nodes = i1_downstream(world, service)
    else:
        nodes = downstream(world['slots'], service)
    ms = float(mult.get(service) or 0.0)
    if ms <= 0:
        return math.inf
    return sum(float(mult.get(n[8:], 0.0)) for n in nodes if n.startswith('service:')) / ms


def multi_source(measured_inputs, load, r):
    """D-a request 1: a front door plus targeted streams, each source with its own amplification, as the fixed-ratio mixture
    contract_builder's one rate knob can judge (exact for a fixed design: every guard metric is linear in each source rate).

    load = {'front_door_rps': N, 'streams': [{'service', 'rps': N, 'amplification': N (downstream HTTP per direct request),
            'ops_per_request': N (own-slot ops per direct request, needed when the stream targets a member)}]}
    lam = f + sum s; A_eff = (f A + sum s A_s) / lam; member m_eff = (f m_t + sum_{s -> t} s) / lam, o_eff = (f o_t + sum_{s -> t}
    s q_s) / lam. Streams are counted as ingress at the front door's burst factor (conservative). Returns (measured_inputs,
    executor policy, design record, causes)."""
    mi = dict(measured_inputs)
    f = _num_in(load['front_door_rps'], 'load.front_door_rps')
    streams = load.get('streams') or []
    causes = []
    if len(streams) > MAX_STREAMS:
        causes.append({'class': 'EXECUTOR', 'constraint': 'load.streams', 'detail': '%d targeted streams > %d (I5 targeted_load)' % (
            len(streams), MAX_STREAMS), 'value': len(streams), 'limit': MAX_STREAMS})
    tot = f + sum(_num_in(x['rps'], 'load.streams.%s.rps' % x['service']) for x in streams)
    if tot > INGRESS_MAX_RPS + EPS:
        causes.append({'class': 'EXECUTOR', 'constraint': 'load.ingress',
                       'detail': 'front door %.6g + streams = %.6g rps > %.6g rps (worldgen CheckExternalLoad)' % (f, tot, INGRESS_MAX_RPS),
                       'value': tot, 'limit': INGRESS_MAX_RPS})
    w = dict(mi['world'])
    A = _num_in(w['sum_http_mult'], 'world.sum_http_mult')
    A_eff = (f * A + sum(_num_in(x['rps'], 'rps') * _num_in(x['amplification'], 'load.streams.%s.amplification' % x['service'])
                         for x in streams)) / tot
    src = 'multi-source mixture: front door %.6g rps + %s (compound_spec.multi_source)' % (
        f, ', '.join('%s %.6g rps' % (x['service'], _num_in(x['rps'], 'rps')) for x in streams) or 'no stream')
    w['sum_http_mult'] = contract_builder.num(A_eff, 'ESTIMATE', src + '; A_eff = (f A + sum s A_s) / lam')
    w.pop('safe_peak_rps', None)
    mi['world'] = w
    tgt = {m['step_id']: m['target']['service'] for m in r['members']}
    mem = {}
    for sid, mm in (mi.get('members') or {}).items():
        mm = dict(mm)
        m_t, o_t = _num_in(mm['http_mult'], sid + '.http_mult'), _num_in(mm['ops_per_entry'], sid + '.ops_per_entry')
        mine = [x for x in streams if x['service'] == tgt.get(sid)]
        for x in mine:
            if 'ops_per_request' not in x:
                raise contract_builder.ContractError('load.streams.%s targets member %s: ops_per_request is required' % (x['service'], sid))
        m_e = (f * m_t + sum(_num_in(x['rps'], 'rps') for x in mine)) / tot
        o_e = (f * o_t + sum(_num_in(x['rps'], 'rps') * _num_in(x['ops_per_request'], 'ops_per_request') for x in mine)) / tot
        mm['http_mult'] = contract_builder.num(m_e, 'ESTIMATE', src + '; m_eff = (f m_t + sum s) / lam')
        mm['ops_per_entry'] = contract_builder.num(o_e, 'ESTIMATE', src + '; o_eff = (f o_t + sum s q) / lam')
        mem[sid] = mm
    mi['members'] = mem
    ex = {'plans': 'fixed', 'fixed_rps': contract_builder.num(tot, 'DECLARED', src + ' (the design total rate)')}
    design = {'front_door_rps': f, 'streams': [{'service': x['service'], 'rps': _num_in(x['rps'], 'rps'),
                                                'amplification': _num_in(x['amplification'], 'amplification')} for x in streams],
              'total_rps': tot, 'A_eff': A_eff, 'A_front_door': A, 'ingress_bound_rps': INGRESS_MAX_RPS,
              'ingress_note': 'streams counted at the front door burst factor (conservative; the guard v4 ingress query sees the front door only)'}
    return mi, ex, design, causes


def per_target_amplification(measured_inputs):
    """D-a request 4: a member input `amplification_per_target_request` = the amplification evidence block of
    contract_builder ({'family' | 'class': {n, regime, fault: k, removal: k[, class_id]}}) whose fault / removal are k, the excess
    internal requests per target request; on this world / design amp = 1 + k s, s = m_t / A (the target's share of namespace
    HTTP). It replaces the member's amplification block (ESTIMATE, labelled)."""
    mi = dict(measured_inputs)
    A = _num_in(mi['world']['sum_http_mult'], 'world.sum_http_mult')
    mem = {}
    for sid, mm in (mi.get('members') or {}).items():
        mm = dict(mm)
        k = mm.get('amplification_per_target_request')
        if k:
            sh = _num_in(mm['http_mult'], sid + '.http_mult') / A if A > 0 else math.inf
            blk = {}
            for key, ev in k.items():
                e = dict(ev)
                for side in ('fault', 'removal'):
                    kv = _num_in(ev[side], '%s.amplification_per_target_request.%s.%s' % (sid, key, side))
                    e[side] = contract_builder.num(1.0 + kv * sh, 'ESTIMATE', 'amp = 1 + k x s: k %.6g (%s) x target share s %.6g' % (
                        kv, ev[side].get('source', ''), sh))
                blk[key] = e
            mm['amplification'] = blk
        mem[sid] = mm
    mi['members'] = mem
    return mi


def contract_hook(spec, topo=None, measured_inputs=None, policy=None, judged=None, timing=None, effect_caps=None, rho=None,
                  extra_bounds=None, load=None):
    """What a contract_builder.build call needs for this spec: steps (schedule order, with targets, judged / capped effect
    windows), the measured-input overrides (relationship, world.independence from the closure proof, window_s = the observation
    window, the multi-source load mixture, per-target-request amplification) and the policy overrides (composition rule, the
    members' I2 adapter bounds, the fixed design rate). Returns {steps, measured_inputs, policy, composition_rule, load, causes}."""
    spec = _r(spec, timing)
    topo = topo or {'groups': [order(spec)], 'proven': False}
    rule = composition_rule(topo['groups'])
    cross = bool(rho) and any(v > 0 for v in rho.values())
    mi = dict(measured_inputs or {})
    causes, design = [], None
    if measured_inputs is not None:
        if spec.get('observation_window_s') is not None and 'window_s' not in mi:
            mi['window_s'] = contract_builder.num(spec['observation_window_s'], 'DECLARED', 'I5 executor timing observation_window_s')
        if load:
            mi, ex, design, causes = multi_source(mi, load, spec)
        if any((m or {}).get('amplification_per_target_request') for m in (mi.get('members') or {}).values()):
            mi = per_target_amplification(mi)
    world = dict(mi.get('world') or {})
    if spec['relationship'] == 'independent':
        world['independence'] = {'proven': bool(topo.get('proven')),
                                 'detail': ('pairwise-disjoint downstream closures (compound_spec.topology, port of production.closureOf)'
                                            if topo.get('proven') else 'not proven by compound_spec.topology')}
    mi.update(relationship=spec['relationship'], world=world)
    pol = dict(policy or {})
    # contract_builder knows additive | multiplicative; a 'grouped' rule (never produced by these relationship rules) and a
    # cross-term composition are handed over as multiplicative, which bounds both from above (prod (1 + x_g) >= 1 + sum x_g +
    # rho cross terms for rho <= 1) - conservative until contract_builder takes the cross-term (interface request to A).
    pol['composition'] = 'additive' if rule == 'additive' and not cross else 'multiplicative'
    if extra_bounds:
        eb = {side: dict(((pol.get('extra_bounds') or {}).get(side) or {})) for side in ('lower', 'upper')}
        for side in ('lower', 'upper'):
            eb[side].update((extra_bounds.get(side) or {}))
        pol['extra_bounds'] = eb
    if design is not None:
        pol['executor'] = dict(pol.get('executor') or {}, **ex)
    return {'steps': _steps(spec, judged, effect_caps), 'measured_inputs': mi, 'policy': pol,
            'composition_rule': 'cross_term' if cross else rule, 'load': design, 'causes': causes}


def _default_budget(environment, profile, steps, measured_inputs, safety, policy, contract_id):
    return contract_builder.build(environment, profile, steps, measured_inputs, safety, policy, contract_id=contract_id)


def _bound_summary(env):
    lo, hi = env.get('lam_lo'), env.get('lam_hi')
    return {'lower': env.get('lam_lo_from'), 'lam_lo': lo, 'upper': env.get('lam_hi_from'), 'lam_hi': hi,
            'lower_class': (env.get('lower_bounds') or {}).get(env.get('lam_lo_from'), {}).get('class'),
            'upper_class': (env.get('upper_bounds') or {}).get(env.get('lam_hi_from'), {}).get('class'),
            'headroom': (hi / lo) if _num(lo) and _num(hi) and lo > 0 else None, 'lam_chosen': env.get('lam_chosen')}


def _r(spec, timing=None):
    """The resolved form of an I7 spec (an already resolved form passes through)."""
    return resolve(spec, timing) if isinstance(spec, dict) and spec.get('schema') == SCHEMA else spec


REQ_REFUSAL_CLASS = {'MECHANISM': 'STRUCTURE', 'TELEMETRY': 'MEASUREMENT'}   # I2 refusal classes outside CLASSES


def member_requirements(spec, requirements):
    """Per member: its I2 fault-requirements record (by the member's fault_requirements ref) and the causes it raises: missing
    or invalid record, family mismatch, a REFUSED record (its quantified class and reason), a target the record does not list
    as eligible. Also returns the adapter-declared inputs: effect_window_s and contract_bounds (requested I2 fields; read when
    present, never defaulted per family here)."""
    from .iface import fault as i2
    out, causes = {}, []
    for m in spec['members']:
        sid, sha = m['step_id'], m['fault_requirements']['sha256']
        req = (requirements or {}).get(sha)
        if req is None:
            causes.append({'class': 'STRUCTURE', 'constraint': 'requirements.%s' % sid,
                           'detail': '%s: no I2 fault-requirements record %s supplied' % (sid, sha)})
            continue
        probs = i2.validate(req)
        if probs or req.get('content_sha256') != sha or req['family'] != m['family']:
            causes.append({'class': 'STRUCTURE', 'constraint': 'requirements.%s' % sid,
                           'detail': '%s: I2 record invalid or not the member\'s (%s)' % (sid, '; '.join(probs[:3]) or 'sha / family mismatch')})
            continue
        if req['status'] == 'REFUSED':
            rf = req['refusal']
            causes.append({'class': REQ_REFUSAL_CLASS.get(rf['class'], rf['class']), 'constraint': 'requirements.%s.refusal' % sid,
                           'detail': '%s (%s) refused by its family adapter: %s' % (sid, m['family'], rf['reason']), 'numbers': rf['numbers']})
        elig = {(t['service'], t['slot']) for t in req['target_eligibility']['eligible']}
        if req['status'] == 'REQUIREMENTS' and (m['target']['service'], m['target'].get('slot')) not in elig:
            causes.append({'class': 'TOPOLOGY', 'constraint': 'requirements.%s.target' % sid,
                           'detail': '%s target %s/%s is not an eligible target of %s' % (sid, m['target']['service'], m['target'].get('slot'),
                                                                                         req['requirements_id'])})
        out[sid] = req
    return out, causes


def plan(spec, timing, world=None, measured_inputs=None, safety=None, policy=None, environment=None, profile=None,
         contract_policy=None, budget_fn=None, load=None, requirements=None):
    """The compound-plan record for one I7 spec under one executor timing (I5 experiment_options.timing keys
    observation_window_s and recovery_observation_s, plus first_onset_s or baseline_s). measured_inputs / safety are
    contract_builder's (members keyed by step_id); without them the shared budget is UNASSESSED and the plan cannot be COMPOSABLE."""
    pol = _merge(DEFAULT_POLICY, policy)
    rec = {'schema': PLAN_SCHEMA, 'status': 'DRAFT', 'effective': False,
           'authority': 'offline planning only; live compound execution stays authority-gated (pilot authority + operator)',
           'spec_id': (spec or {}).get('spec_id') if isinstance(spec, dict) else None,
           'spec': {'schema': (spec or {}).get('schema'), 'sha256': (spec or {}).get('content_sha256')} if isinstance(spec, dict) else None,
           'timing': timing}
    probs = []
    if not isinstance(timing, dict) or not _num(timing.get('observation_window_s')) or not (
            _num(timing.get('first_onset_s')) or _num(timing.get('baseline_s'))):
        probs.append('timing: {observation_window_s, first_onset_s | baseline_s[, recovery_observation_s]} (I5 executor timing) is required')
    probs += validate(spec, timing if not probs else None, requirements)
    if probs:
        causes = [{'class': 'STRUCTURE', 'constraint': 'spec', 'detail': p} for p in probs]
        rec.update(validation=probs, verdict='REFUSED', binding=causes[0], causes=causes, conditions=[])
        return common.stamp(rec)
    i7spec = spec
    spec = resolve(i7spec, timing)
    rec['spec_canonical_sha256'] = spec_sha256(i7spec)
    if _is_i1(world) and i7spec['world_profile']['sha256'] != world['content_sha256']:
        probs.append('world_profile: the spec references %s, the world given is %s' % (i7spec['world_profile']['sha256'], world['content_sha256']))
    if probs:
        causes = [{'class': 'STRUCTURE', 'constraint': 'world_profile', 'detail': p} for p in probs]
        rec.update(validation=probs, verdict='REFUSED', binding=causes[0], causes=causes, conditions=[])
        return common.stamp(rec)
    rec['relationship'] = spec['relationship']
    rec['members_order'] = order(spec)
    rec['n_members'] = len(spec['members'])
    rec['validation'] = []
    causes, conds = [], []
    topo, tc, tconds = topology(spec, world)
    causes += tc
    conds += tconds
    rec['topology'] = topo
    sb = i7spec['shared_budget']
    if topo.get('closures'):
        rule = composition_rule(topo['groups'])
        disjoint = rule == 'additive'
        want = 'additive' if disjoint else 'multiplicative'
        if sb['composition'] != want or sb['disjoint_targets'] != disjoint:
            causes.append({'class': 'STRUCTURE', 'constraint': 'shared_budget.declared',
                           'detail': 'declared composition %s (disjoint_targets %s) but the world closures give %s (disjoint %s)' % (
                               sb['composition'], sb['disjoint_targets'], want, disjoint)})
    min_eff, off = float(_val(pol['min_effect_s'])), float(_val(pol['effect_offset_s']))
    guard = float(_val(pol['removal_guard_s']) or 0.0)
    # per-member effect windows (D-b request 2): an adapter-declared I2 effect_window_s (e.g. a remediated member), else a
    # measured-input member effect_window_s; the shorter wins.
    reqs, rq_causes = (member_requirements(i7spec, requirements) if requirements is not None else ({}, []))
    causes += rq_causes
    ew, bounds = {}, {'lower': {}, 'upper': {}}
    for m in spec['members']:
        sid = m['step_id']
        cand = [_val(x) for x in ((reqs.get(sid) or {}).get('effect_window_s'),
                                  ((measured_inputs or {}).get('members') or {}).get(sid, {}).get('effect_window_s'),
                                  m.get('effect_window_s')) if x is not None]   # I7 1.2 member effect_window_s
        if cand:
            ew[sid] = float(min(cand))
        for side in ('lower', 'upper'):   # D-b request 3: adapter bounds from the family's I2 record (requested field)
            for k, b in sorted((((reqs.get(sid) or {}).get('contract_bounds') or {}).get(side) or {}).items()):
                bounds[side]['%s.%s' % (sid, k)] = b
    rec['effect_windows_s'] = ew
    win = windows(spec, off, guard, ew)
    rec['windows'] = win
    attr, ac = attribution_plan(spec, topo, win, min_eff)
    causes += ac
    rec['attribution'] = attr
    rq, rc = joint_recovery(spec, pol, win, attr)
    causes += rc
    rec['joint_recovery'] = rq
    nb = int(pol['band']['min_windows'])
    if win['baseline_s'] < nb * float(pol['band']['step_s']) - EPS:
        causes.append({'class': 'MEASUREMENT', 'constraint': 'baseline.windows',
                       'detail': 'pre-injection baseline %.6g s < %d windows x %.6g s = %.6g s (the baseline band of every member)' % (
                           win['baseline_s'], nb, float(pol['band']['step_s']), nb * float(pol['band']['step_s'])),
                       'value': win['baseline_s'], 'limit': nb * float(pol['band']['step_s'])})
    ct = pol.get('cross_term')
    rho = None
    if ct and topo.get('pairwise'):
        key = 'rho_shared_ancestor_with_entry' if ct.get('include_entry') else 'rho_shared_ancestor'
        rho = {frozenset(p['members']): p[key] for p in topo['pairwise'] if not p['overlap']}
    # today's builder powers min(ALONE, effect_window_s): hand it the GUARDED ALONE window (the acceptance's alone:<sid> window);
    # a TARGET_DISJOINT member's whole effect interval travels as judged_window_s for a builder that honours it
    caps = {sid: w_['alone_s'] for sid, w_ in win['members'].items()}
    hook = contract_hook(spec, topo, measured_inputs, contract_policy,
                         judged={s: a['judged_window_s'] for s, a in attr['members'].items()}, effect_caps=caps, rho=rho,
                         extra_bounds=bounds if bounds['lower'] or bounds['upper'] else None, load=load) if measured_inputs is not None \
        else contract_hook(spec, topo, None, contract_policy, judged={s: a['judged_window_s'] for s, a in attr['members'].items()})
    causes += hook['causes']
    rec['load'] = hook['load']
    rec['composition'] = {'rule': hook['composition_rule'], 'groups': topo['groups'],
                          'basis': ('additive on disjoint downstream closures (excess load on disjoint sub-graphs adds; world-search r2 '
                                    'lever d), multiplicative inside an overlap group (amplification on a shared path compounds)' +
                                    ('; plus the shared-ancestor cross-term rho_ij (a_i - 1)(a_j - 1) (%s)' % ct if rho else '')),
                          'cross_term': {'policy': ct, 'rho': {'+'.join(sorted(k)): v for k, v in (rho or {}).items()}} if ct else None,
                          'contract_builder_composition': hook['policy']['composition']}
    if rho and any(v > 0 for v in rho.values()):
        conds.append('cross-term composition is handed to contract_builder as multiplicative (an upper bound) until it accepts '
                     'the shared-ancestor cross-term; the plan records the cross-term peak')
    budget, suff = None, {}
    if measured_inputs is not None and safety is not None:
        try:
            con = (budget_fn or _default_budget)(environment, profile, hook['steps'], hook['measured_inputs'], safety, hook['policy'],
                                                 'compound-' + spec['spec_id'])
        except contract_builder.ContractError as e:
            con = None
            causes.append({'class': 'MEASUREMENT', 'constraint': 'measured_inputs', 'detail': 'contract_builder refused the inputs: %s' % e})
        if con is not None:
            amps = {sid: {'fault': m['amplification']['fault'], 'removal': m['amplification']['removal']} for sid, m in con['members'].items()}
            rec['composition'].update(composition(spec, topo['groups'], amps, rho))
            rec['composition']['contract_peak'] = con['amplification']['peak_multiplier']
            env = con['envelope']
            budget = {'contract_id': con['contract_id'], 'contract_sha256': con['content_sha256'], 'verdict': con['verdict'],
                      'binding': _bound_summary(env), 'contract_binding': con.get('binding'), 'causes': con.get('causes'),
                      'conditions': con.get('conditions'), 'at_rate': con.get('at_rate')}
            for c in con.get('causes') or []:
                c2 = dict(c)
                c2.setdefault('lam_lo', env.get('lam_lo'))
                c2.setdefault('lam_hi', env.get('lam_hi'))
                c2.setdefault('lam_lo_from', env.get('lam_lo_from'))
                c2.setdefault('lam_hi_from', env.get('lam_hi_from'))
                causes.append(c2)
            conds += con.get('conditions') or []
            lam = env.get('lam_chosen')
            for sid in order(spec):
                pm = con['power']['members'][sid]
                a = attr['members'][sid]
                pwin = ((pm.get('power_requirements') or {}).get('effect_window') or {}).get('window_s')
                powered_on = 'judged' if _num(pwin) and abs(pwin - a['judged_window_s']) <= 1e-6 else 'alone'
                if powered_on != 'judged' and a['separation'] == 'TARGET_DISJOINT':
                    conds.append('%s is TARGET_DISJOINT (judged over %.6g s) but the contract powered only its ALONE window %.6g s: '
                                 'acceptance judges it on ALONE until contract_builder honours steps[].judged_window_s' % (
                                     sid, a['judged_window_s'], pwin if _num(pwin) else 0.0))
                ok = lam is not None and pm['lam_floor'] <= lam + 1e-12 and a['separation'] != 'NOT_SEPARABLE'
                suff[sid] = {'status': 'SUFFICIENT' if ok else 'INSUFFICIENT', 'required_op_rate': pm['required_op_rate'],
                             'lam_floor': pm['lam_floor'], 'lam_chosen': lam, 'requirements': pm['power_requirements'],
                             'judged_window_s': a['judged_window_s'], 'separation': a['separation'],
                             'powered_window_s': pwin, 'powered_on': powered_on,
                             'member_op_rps_at_lam': ((con.get('at_rate') or {}).get('member_op_rps') or {}).get(sid)}
    if budget is None:
        causes.append({'class': 'MEASUREMENT', 'constraint': 'shared_budget',
                       'detail': 'no measured inputs / safety block: the shared budget and per-member power are UNASSESSED'})
        for sid in order(spec):
            suff[sid] = {'status': 'UNASSESSED', 'judged_window_s': attr['members'][sid]['judged_window_s'],
                         'separation': attr['members'][sid]['separation']}
    rec['shared_budget'] = budget
    rec['measurement_sufficiency'] = suff
    rec['causes'] = causes
    rec['conditions'] = sorted(set(conds))
    rec['verdict'] = 'REFUSED' if causes else 'COMPOSABLE'
    if causes:
        rec['binding'] = sorted(causes, key=lambda c: PRECEDENCE.index(c['class']) if c['class'] in PRECEDENCE else len(PRECEDENCE))[0]
    else:
        b = budget['binding']
        rec['binding'] = {'class': b['upper_class'], 'constraint': b['upper'],
                          'detail': 'COMPOSABLE at lam %.6g rps: tightest upper bound %s %.6g rps (%s), highest lower bound %s %.6g rps '
                                    '(%s), headroom x%.4g' % (b['lam_chosen'], b['upper'], b['lam_hi'], b['upper_class'], b['lower'],
                                                              b['lam_lo'], b['lower_class'], b['headroom'] or 0.0),
                          'value': b['lam_lo'], 'limit': b['lam_hi']}
    return common.stamp(_finite(rec))


def _finite(x):
    if isinstance(x, float) and not math.isfinite(x):
        return 'inf' if x > 0 else '-inf' if x < 0 else 'nan'
    if isinstance(x, dict):
        return {k: _finite(v) for k, v in x.items()}
    if isinstance(x, (list, tuple)):
        return [_finite(v) for v in x]
    return x


# ---------------------------------------------------------------- I1 1.2+ series conventions (v2.iface.world)

# The I1 world-measurement section a member's own signal is measured in (world.py docstring, 1.2: THE per-service and per-slot
# conventions; an evidence_id suffix is never used): segments[].services[<service>] {requests, errors, latency (cumulative le map),
# histogram_bounds_s, latency_windows} and segments[].slots['<service>/<slot>'] {kind datastore | queue, ...}.
I1_SECTION = {'error_ratio': ('services', None, ('requests', 'errors')), 'latency': ('services', None, ('latency', 'histogram_bounds_s')),
              'downstream_error_ratio': ('services', None, ('requests', 'errors')),
              'datastore_latency': ('slots', 'datastore', ('ops', 'latency', 'histogram_bounds_s')),
              'queue_backlog': ('slots', 'queue', ('depth', 'consumed'))}


def i1_series(member):
    """{'section', 'key', 'kind', 'series'}: where an I1 world-measurement.v1 carries the member's own-signal series. A per-service
    signal reads segments[].services[target.service]; a slot signal reads segments[].slots['service/slot'] of kind datastore |
    queue. Raises ValueError for a slot signal without a slot (validate() refuses it first)."""
    sig = signal_of(member)['kind'] if isinstance(member.get('signal'), dict) else member['signal']
    section, kind, series = I1_SECTION[sig]
    tgt = member['target']
    if section == 'slots':
        if not tgt.get('slot'):
            raise ValueError('member %s: signal %s is a per-slot series; target.slot is null' % (member['step_id'], sig))
        key = '%s/%s' % (tgt['service'], tgt['slot'])
    else:
        key = tgt['service']
    return {'section': section, 'key': key, 'kind': kind, 'series': list(series)}


def i1_member_series(measurement_rec, member):
    """(per-segment [{segment_id?, series...}], problems) of the member's own-signal series in an I1 world-measurement.v1 record
    (validated by v2.iface.world, so its conservation and cumulative-le rules already hold). A segment without the section, the key,
    the slot kind or a named series is a problem, never zero: the member's baseline is then unmeasured (MEASUREMENT)."""
    loc = i1_series(member)
    out, why = [], []
    for i, seg in enumerate((measurement_rec or {}).get('segments') or []):
        ent = (seg.get(loc['section']) or {}).get(loc['key'])
        where = 'segments[%d].%s[%r]' % (i, loc['section'], loc['key'])
        if ent is None:
            why.append('%s: absent (member %s %s)' % (where, member['step_id'], loc['series']))
            continue
        if loc['kind'] is not None and ent.get('kind') != loc['kind']:
            why.append('%s: kind %r, the member signal needs a %s slot' % (where, ent.get('kind'), loc['kind']))
            continue
        miss = [k for k in loc['series'] if ent.get(k) is None]
        if miss:
            why.append('%s: no %s' % (where, ', '.join(miss)))
            continue
        out.append(dict({k: ent[k] for k in loc['series']}, segment=i))
    if not out and not why:
        why.append('world-measurement: no segment')
    return out, why


# ---------------------------------------------------------------- consumers

def episode_plan(spec, timing):
    """arena/internal/episode EpisodePlan shape (FAULTED arm): faults in schedule order, relationship. Raises ValueError."""
    probs = validate(spec, timing)
    if probs:
        raise ValueError('; '.join(probs))
    spec = resolve(spec, timing)
    by = {m['step_id']: m for m in spec['members']}
    return {'Arm': 'FAULTED', 'ObservationWindowS': float(_val(spec['observation_window_s'])), 'Relationship': spec['relationship'],
            'Faults': [{'FaultID': families.FAMILIES[by[s]['family']]['actuator'], 'StepID': s,
                        'OffsetS': float(_val(by[s]['schedule']['onset_s'])), 'TTLS': float(_val(by[s]['schedule']['ttl_s'])),
                        'Target': dict(by[s]['target'])} for s in order(spec)]}


def executor_timing(spec, timing):
    """I5 experiment_options.timing.faults [{onset_s, ttl_s}] in schedule order (whole seconds)."""
    r = resolve(spec, timing)
    return [{'onset_s': int(round(m['schedule']['onset_s'])), 'ttl_s': int(round(m['schedule']['ttl_s']))}
            for m in sorted(r['members'], key=lambda m: (m['schedule']['onset_s'], m['step_id']))]


def evaluator_timeline(spec, timing=None, removal_guard_s=None, effect_windows=None):
    """(spec_timeline, contract_members) for compound.evaluate: resolved starts/ends, overlaps, relationship, `after` relations
    for causal_chain (effect after its cause's start + offset) and each member's signal block. Its criterion parameters
    min_growth, slow_threshold_s and match, and the member effect_window_s, come from the I7 1.2 member when it declares them
    (an explicit effect_windows entry wins)."""
    probs = validate(spec, timing)
    if probs:
        raise ValueError('; '.join(probs))
    spec = resolve(spec, timing)
    st = _steps(spec)
    ordr = [s['step_id'] for s in st]
    start = {s['step_id']: s['offset_s'] for s in st}
    end = {s['step_id']: s['offset_s'] + s['ttl_s'] for s in st}
    ov = [(a, b) for i, a in enumerate(ordr) for b in ordr[i + 1:] if max(start[a], start[b]) < min(end[a], end[b])]
    rel = {ordr[0]: {'at_s': start[ordr[0]]}}
    for p, c in zip(ordr, ordr[1:]):
        rel[c] = ({'after': {'step': p, 'edge': 'start', 'delay_s': start[c] - start[p]}} if spec['relationship'] == 'causal_chain'
                  else {'at_s': start[c]})
    tl = {'kind': 'overlapping' if ov else 'sequential', 'order': ordr, 'start_s': start, 'step_end_s': end, 'end_s': max(end.values()),
          'overlaps': ov, 'relationship': spec['relationship'], 'start_relations': rel,
          'removal_guard_s': float(_val(DEFAULT_POLICY['removal_guard_s']) if removal_guard_s is None else removal_guard_s)}
    by = {m['step_id']: m for m in spec['members']}
    mem = {}
    for s in ordr:
        if by[s]['schedule'].get('clear') == 'exact':
            mem.setdefault(s, {})['clear'] = 'exact'

        sg = signal_of(by[s])
        mem.setdefault(s, {})
        mem[s].update({k: v for k, v in sg.items() if k not in ('kind', 'source')})
        mem[s]['signal'] = sg['kind']
        ew = (effect_windows or {}).get(s)
        if ew is None:
            ew = by[s].get('effect_window_s')   # I7 1.2 member effect_window_s
        if ew is not None:
            mem[s]['effect_window_s'] = float(ew)
    if spec['relationship'] == 'causal_chain':
        tl['propagation_edges'] = [{'name': '%s->%s' % (e['cause'], e['effect']), 'match': e['observation']['match']}
                                   for e in spec['propagation']['edges']]
    return tl, mem


# ---------------------------------------------------------------- D2: compound acceptance (Holm across members)

ACCEPTANCE_SCHEMA = common.schema('compound-acceptance')
# Review MAJOR-4 (gen-d 5243357): acceptance_plan / judge are a DRAFT, NON-GOVERNING planning aid. They never produce a
# disposition: the compound acceptance rule is q01c v2 (arena.d9.q01c.v2, EvaluateCompound) on the frozen I4 contract.
GOVERNED_BY = 'arena.d9.q01c.v2 on the frozen I4 experiment-contract.v2 (q01c EvaluateCompound); this record governs nothing'
DISPOSITIONS = ('TRAINABLE', 'REJECT', 'INVALID', 'INCONCLUSIVE')
ACCEPTANCE_POLICY = {
    'alpha': 0.05, 'power': 0.8,
    # the interaction worth detecting, an ABSOLUTE departure of the OVERLAP system fraction from the additive expectation;
    # it must be justified from the mechanism and the measured baseline (never from a PASS/FAIL statistic). Absent, the
    # interaction rule is REPORT_ONLY and never enters the Holm family.
    'interaction_mde': None,
    'interaction_required': False,
    'interaction_signals': ('system.error_ratio', 'system.slow_fraction'),
    'p_worst': 0.5,           # binomial variance bound p(1 - p) <= 0.25 when the overlap fraction is not yet measured
}
DESIGN_NOTES = [
    'COUNTERBALANCED ORDER (design option for the contract, not live behaviour): run the members in schedule order A..N in one '
    'episode and in the reversed order in a paired episode on the same world and seed domain. Each member then has a clean ALONE '
    'window before the others start in one of the two episodes (the other members\' removal transients fall in different windows), '
    'and the order effect cancels in the pair contrast, so the system-level interaction D (OVERLAP vs the additive expectation) '
    'is identifiable even when, in one order, a member\'s removal lands in another\'s ALONE window. It costs two episodes (and '
    'two seeds) per compound observation, needs the authority / seed ledger to bind the pair, and the Holm family is then the '
    'pair\'s, with the order as a pre-registered blocking factor.']
HOLM_STATEMENT = ('Holm step-down controls the family-wise error rate at alpha over the K pre-registered hypotheses of THIS compound '
                  'record (P(reject >= 1 true H0 among them) <= alpha, under any dependence between them). It does not make every '
                  'single check a level-alpha/K test after the first step, does not cover the registered threshold criteria, '
                  'timing, telemetry validity or joint recovery (pre-registered rules, not hypothesis tests), and is not a claim '
                  'that every valid fault episode is falsely rejected with probability alpha.')


def _phi(z):
    return 0.5 * math.erfc(-z / math.sqrt(2.0))


def _z_upper(p):
    """z with P(Z > z) = p (bisection on the normal tail)."""
    lo, hi = -10.0, 10.0
    for _ in range(200):
        mid = (lo + hi) / 2
        lo, hi = (mid, hi) if 1 - _phi(mid) > p else (lo, mid)
    return (lo + hi) / 2


def stub_member_checks(sid, member, plan_rec, policy):
    """Function boundary for Workstream A's compiled per-member checks (acceptance.py, I4 acceptance.tolerances). Until that API
    lands on factory-v2-gen this stub states, per member, one manifestation check on its own-target signal over its attributable
    window (plan.attribution: the whole effect interval when TARGET_DISJOINT, its ALONE windows when TEMPORAL_ALONE)."""
    sig = signal_of(member)
    sep = plan_rec['attribution']['members'][sid]['separation']
    # judge on the window the contract powered: the whole effect interval only when TARGET_DISJOINT and powered there
    powered = (plan_rec.get('measurement_sufficiency') or {}).get(sid, {}).get('powered_on')
    win = 'effect' if sep == 'TARGET_DISJOINT' and powered == 'judged' else 'alone:' + sid
    if sig['kind'] == 'queue_backlog':
        return [{'check_id': 'M-%s-MANIFEST' % sid, 'member': sid, 'kind': 'criterion', 'signal': sig['kind'], 'window': win,
                 'rule': 'registered growth form max(depth over the effect interval) - max(baseline) >= min_growth %s (a gauge has no '
                         'CI; a pre-registered threshold criterion, outside the Holm family)' % sig.get('min_growth'),
                 'source': 'STUB (compound_spec.stub_member_checks) pending Workstream A acceptance.py'}]
    return [{'check_id': 'M-%s-MANIFEST' % sid, 'member': sid, 'kind': 'hypothesis', 'signal': sig['kind'], 'window': win,
             'H0': 'the %s fraction on %s over its attributable window is not above the in-episode baseline (delta <= 0)' % (
                 sig['kind'], member['target']['service']),
             'H1': 'it is above the baseline (delta > 0): the member\'s fault manifested on its own target',
             'direction': 'greater', 'meaning': 'a larger own-target fraction is the mechanism\'s effect',
             'test': 'one-sided z on the effect vs baseline fractions (sd from the Wilson 95% half-widths)',
             'source': 'STUB (compound_spec.stub_member_checks) pending Workstream A acceptance.py'}]


def acceptance_plan(spec, plan_rec, policy=None, member_checks_fn=None):
    """Pre-registered compound acceptance (frozen with the contract, before any injection): the Holm family over every member's
    hypotheses, the interaction H0/H1 (additive vs departing) when powered at the declared MDE, causal_chain propagation edges,
    the attribution windows and the joint-recovery rule. INFEASIBLE (refuse before the run) when the plan is REFUSED or a required
    interaction cannot be powered."""
    pol = dict(ACCEPTANCE_POLICY, **(policy or {}))
    alpha, pw = float(pol['alpha']), float(pol['power'])
    spec_ref = {'schema': spec.get('schema'), 'sha256': spec.get('content_sha256')}
    spec = _r(spec)
    rec = {'schema': ACCEPTANCE_SCHEMA, 'spec_id': spec.get('spec_id'), 'spec': spec_ref, 'plan': ref(plan_rec),
           'status': 'DRAFT', 'effective': False, 'governing': False, 'governed_by': GOVERNED_BY, 'alpha': alpha, 'power': pw,
           'controlled': HOLM_STATEMENT}
    if plan_rec.get('verdict') != 'COMPOSABLE':
        rec.update(feasibility='INFEASIBLE', binding=plan_rec.get('binding'), family=[], criteria=[])
        return common.stamp(_finite(rec))
    by = {m['step_id']: m for m in spec['members']}
    fn = member_checks_fn or stub_member_checks
    fam, crit, notes = [], [], []
    for sid in order(spec):
        for chk in fn(sid, by[sid], plan_rec, pol):
            (fam if chk['kind'] == 'hypothesis' else crit).append(chk)
    if spec['relationship'] == 'causal_chain':
        for e in spec['propagation']['edges']:
            fam.append({'check_id': 'P-%s-%s' % (e['cause'], e['effect']), 'kind': 'hypothesis', 'edge': [e['cause'], e['effect']],
                        'match': e['observation']['match'],
                        'H0': 'the failed-call ratio on the edge during OVERLAP is not above its baseline',
                        'H1': 'it is above the baseline: the cause propagated to the effect along the pre-registered edge',
                        'direction': 'greater', 'test': 'one-sided z (Wilson half-widths)'})
    # Interaction: D = OVERLAP - (baseline + sum_i (ALONE_i - baseline)); H0 D = 0 (additive), H1 D != 0 (super/sub-additive).
    win, at = plan_rec['windows'], (plan_rec.get('shared_budget') or {}).get('at_rate') or {}
    L = at.get('namespace_rps')
    n_members = len(spec['members'])
    inter = {'H0': 'the OVERLAP system fraction equals the additive expectation baseline + sum of member-ALONE excesses (D = 0)',
             'H1': 'it departs from it (D != 0): SUPERADDITIVE (D > 0, the members amplify each other) or SUBADDITIVE (D < 0)',
             'direction': 'two-sided', 'signals': list(pol['interaction_signals'])}
    estimable = plan_rec['attribution']['system']['interaction_estimable']
    if not estimable:
        inter.update(status='NOT_ESTIMABLE', reason='no OVERLAP or a member without an ALONE window: the additive expectation is undefined')
    elif not _num(L):
        inter.update(status='NOT_ESTIMABLE', reason='no planned namespace rate (shared budget not assessed)')
    else:
        K_if = len(fam) + len(inter['signals'])
        za = _z_upper(alpha / (2.0 * K_if))   # Holm's most stringent step (Bonferroni), conservative for power
        zb = _z_upper(1 - pw)
        nb = L * win['baseline_s']
        n_ov = L * win['overlap_any_s']
        n_al = [L * w['alone_s'] for w in win['members'].values()]
        pv = float(pol['p_worst']) * (1 - float(pol['p_worst']))
        sd = math.sqrt(pv * (1.0 / n_ov + sum(1.0 / x for x in n_al) + (n_members - 1) ** 2 / nb))
        mde = (za + zb) * sd
        inter.update(mde_achievable=mde, sd_contrast=sd, n_overlap=n_ov, n_alone=n_al, n_baseline=nb,
                     power_basis='z at alpha/(2K) = %.4g (K = %d) and power %.2g, binomial variance bound %.3g' % (alpha / (2 * K_if), K_if, pw, pv))
        decl = pol.get('interaction_mde')
        if decl is None:
            inter.update(status='REPORT_ONLY', reason='no justified interaction MDE declared: reported, never decides')
        elif mde <= float(_val(decl)) + EPS:
            inter.update(status='POWERED', declared_mde=decl)
            for sg in inter['signals']:
                fam.append({'check_id': 'I-%s' % sg, 'kind': 'hypothesis', 'signal': sg, 'H0': inter['H0'], 'H1': inter['H1'],
                            'direction': 'two-sided', 'test': 'z on D with the Wilson half-widths of every term (compound.py additive_test)'})
        else:
            inter.update(status='UNDERPOWERED', declared_mde=decl,
                         reason='achievable MDE %.4g > declared %.4g at power %.2g' % (mde, float(_val(decl)), pw))
    if pol.get('interaction_required') and inter.get('status') != 'POWERED':
        rec.update(feasibility='INFEASIBLE', binding={'class': 'STATISTICAL_POWER', 'constraint': 'interaction',
                                                      'detail': inter.get('reason') or inter.get('status'),
                                                      'value': inter.get('mde_achievable'), 'limit': _val(inter.get('declared_mde'))},
                   interaction=inter, family=fam, criteria=crit)
        return common.stamp(_finite(rec))
    K = len(fam)
    rec.update(feasibility='FEASIBLE', interaction=inter, family=fam, criteria=crit,
               holm={'K': K, 'alpha': alpha, 'thresholds': [alpha / (K - j) for j in range(K)]},
               attribution={sid: a['separation'] for sid, a in plan_rec['attribution']['members'].items()},
               joint_recovery=plan_rec['joint_recovery'],
               sample_rule='a check whose measurement is MISSING / below min_requests is INCONCLUSIVE, never passed or failed',
               power_note=('per-member power comes from the shared-budget contract at unadjusted alpha %.3g; under Holm the first step '
                           'tests at alpha/K = %.4g: Workstream A\'s compiler must recompute member sufficiency at that level' % (
                               alpha, alpha / K if K else alpha)),
               notes=notes, design_notes=DESIGN_NOTES)
    return common.stamp(_finite(rec))


def _sd(x):
    ci = (x or {}).get('ci95')
    return (ci[1] - ci[0]) / (2 * 1.959963984540054) if ci else None


def _one_sided(eff, base):
    if not eff or not base or eff.get('status') != 'MEASURED' or base.get('status') != 'MEASURED':
        return None
    se, sb = _sd(eff), _sd(base)
    if se is None or sb is None:
        return None
    s = math.sqrt(se * se + sb * sb)
    z = (eff['value'] - base['value']) / s if s > 0 else (math.inf if eff['value'] > base['value'] else 0.0)
    return {'z': z, 'p': 1 - _phi(z) if math.isfinite(z) else 0.0, 'delta': eff['value'] - base['value']}


def holm(pvals, alpha):
    """Holm step-down: {check_id: rejected?} for {check_id: p}."""
    order_ = sorted(pvals, key=lambda k: (pvals[k], k))
    K, out, stop = len(order_), {}, False
    for j, k in enumerate(order_):
        if not stop and pvals[k] <= alpha / (K - j):
            out[k] = True
        else:
            stop = True
            out[k] = False
    return out


# advisory labels never contain a governing disposition word (delta review NIT)
ADVISORY_LABELS = {'TRAINABLE': 'ADVISORY_PASS', 'REJECT': 'ADVISORY_REJECT', 'INVALID': 'ADVISORY_INVALID',
                   'INCONCLUSIVE': 'ADVISORY_INCONCLUSIVE'}


def judge(acc, evaluation):
    """NON-GOVERNING advisory label of one offline compound evaluation (compound.evaluate record) under a DRAFT acceptance plan
    (review MAJOR-4). It returns `disposition: None`, `governing: False` and an `advisory_label` (ADVISORY_PASS / ADVISORY_REJECT /
    ADVISORY_INVALID / ADVISORY_INCONCLUSIVE) for planning diagnostics only: the stub member checks are z-tests outside any I4 contract,
    and no disposition may come from here. The compound acceptance rule is q01c v2 on the frozen I4 contract (GOVERNED_BY)."""
    out = _judge(acc, evaluation)
    label = out.pop('disposition')
    out.update(disposition=None, governing=False, status='DRAFT', governed_by=GOVERNED_BY, advisory_label=ADVISORY_LABELS[label])
    return common.stamp(_finite({k: v for k, v in out.items() if k != 'content_sha256'}))


def _judge(acc, evaluation):
    out = {'schema': common.schema('compound-acceptance-advisory'), 'acceptance': ref(acc),
           'evaluation': {'schema': evaluation.get('schema'), 'sha256': evaluation.get('content_sha256')}, 'checks': {}, 'reasons': []}
    if acc.get('feasibility') != 'FEASIBLE':
        out.update(disposition='INVALID', reasons=['acceptance plan INFEASIBLE: %s' % (acc.get('binding') or {}).get('detail')])
        return common.stamp(_finite(out))
    cls = evaluation.get('classification')
    if cls == 'INADMISSIBLE':
        out.update(disposition='INVALID', reasons=['evaluation INADMISSIBLE'] + [r for r in evaluation.get('reasons', []) if r.startswith('INADMISSIBLE')])
        return common.stamp(_finite(out))
    missing, fails = [], []
    pv = {}
    mem = evaluation.get('members') or {}
    for chk in acc['family']:
        cid = chk['check_id']
        if 'member' in chk:
            m = mem.get(chk['member']) or {}
            eff = m.get('effect') if chk['window'] == 'effect' else (m.get('by_window') or {}).get(chk['window'])
            t = _one_sided(eff, m.get('baseline'))
        elif 'edge' in chk:
            ed = next((e for e in (evaluation.get('propagation') or {}).get('edges') or [] if e.get('match') == chk['match']), None)
            t = _one_sided((ed or {}).get('overlap'), (ed or {}).get('baseline'))
        else:
            at = ((evaluation.get('combined') or {}).get(chk['signal']) or {}).get('additive_test') or {}
            z = at.get('z')
            t = None if z is None else {'z': z, 'p': 2 * (1 - _phi(abs(z))), 'type': at.get('type')}
        out['checks'][cid] = dict(chk, test_result=t)
        if t is None:
            missing.append(cid)
        else:
            pv[cid] = t['p']
    rej = holm(pv, acc['alpha']) if pv else {}
    for cid, r in rej.items():
        out['checks'][cid]['holm_rejected'] = r
    for chk in acc['criteria']:
        st = (mem.get(chk['member']) or {}).get('status')
        out['checks'][chk['check_id']] = dict(chk, status=st)
        if st in ('MISSING', 'INVALID', None):
            missing.append(chk['check_id'])
        elif st != 'MANIFESTED':
            fails.append('%s: criterion not met (%s)' % (chk['check_id'], st))
    for chk in acc['family']:
        cid = chk['check_id']
        if cid in rej and not rej[cid] and not cid.startswith('I-'):
            fails.append('%s: H0 not rejected under Holm (p %.4g)' % (cid, pv[cid]))
    rc = evaluation.get('recovery') or {}
    sysr = rc.get('system_error_ratio') or {}
    if rc.get('members') is None:
        missing.append('JOINT-RECOVERY: member own-signal recovery not evaluated (contract recovery.members)')
    elif sysr.get('status') != 'MEASURED' or any(x.get('status') != 'MEASURED' for x in rc['members'].values()):
        missing.append('JOINT-RECOVERY: a recovery measurement is MISSING')
    elif not rc.get('joint_recovered'):
        fails.append('JOINT-RECOVERY: not every signal back inside its baseline band within the observation')
    inter = [c for c in out['checks'] if c.startswith('I-')]
    out['interaction'] = ('REPORT_ONLY' if not inter else 'INTERACTING' if any(rej.get(c) for c in inter) else
                          'NOT_DETECTED' if all(c in rej for c in inter) else 'INCONCLUSIVE')
    if cls == 'INVALID_TELEMETRY':
        missing.append('evaluation INVALID_TELEMETRY')
    if fails:
        out['disposition'] = 'REJECT'
    elif missing:
        out['disposition'] = 'INCONCLUSIVE'
    else:
        out['disposition'] = 'TRAINABLE'
    out['reasons'] = fails + ['MISSING ' + x for x in missing if not x.startswith('I-')]
    return common.stamp(_finite(out))
