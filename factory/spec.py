"""Experiment specification (odys.factory.v2.experiment-spec.v1): one or more fault steps in one lifecycle.

A single-fault experiment is a spec with one step; a compound experiment has two or more. Each step declares its family,
target (by selector or by the profile's role, never a hardcoded name in the engine), parameters, start (absolute offset from fault
onset, or `after` another step's start/end), duration, resource/safety envelope, required observability and cleanup.

`timeline(spec)` resolves starts into absolute offsets and classifies the experiment as single / simultaneous / sequential /
overlapping. Cycles, unknown references, unbounded durations and overlapping steps on the same target are refused.

The remediation mode is part of the spec, and therefore of its sha256: it is fixed when the spec is signed and cannot change
during a run (lifecycle.py refuses any attempt).
"""
from . import common

SCHEMA = common.schema('experiment-spec')
REMEDIATION_MODES = {'true': True, 'false': False}
MAX_STEPS = 4


def remediation_flag(value):
    """FACTORY_AUTO_REMEDIATION accepts exactly 'true' or 'false' (strings) or a bool. Anything else is refused."""
    if isinstance(value, bool):
        return value
    if isinstance(value, str) and value in REMEDIATION_MODES:
        return REMEDIATION_MODES[value]
    raise ValueError('FACTORY_AUTO_REMEDIATION must be true or false, got %r' % (value,))


def validate(spec, families=None):
    why = []
    if not isinstance(spec, dict):
        return ['spec is not an object']
    for k, t in (('schema', str), ('experiment_id', str), ('profile', dict), ('steps', list), ('seed', int),
                 ('factory_auto_remediation', bool), ('budget', dict), ('environment', dict)):
        if not isinstance(spec.get(k), t) or (t is int and isinstance(spec.get(k), bool)):
            why.append('%s must be %s' % (k, t.__name__))
    if why:
        return why
    if spec['schema'] != SCHEMA:
        why.append('schema must be %s' % SCHEMA)
    if not common.ID_RE.match(spec['experiment_id']):
        why.append('experiment_id must be a lowercase id')
    if not (0 < spec['seed'] < 2 ** 63):
        why.append('seed must be a positive 63-bit int')
    for k in ('profile_id', 'version', 'sha256'):
        if k not in spec['profile']:
            why.append('profile.%s is required (the profile is bound by id, version and sha256)' % k)
    for k in ('context', 'cluster_uid', 'environment_sha256'):
        if not spec['environment'].get(k):
            why.append('environment.%s is required (the run is bound to one discovered environment)' % k)
    b = spec['budget']
    for k in ('max_wallclock_s', 'grant_id'):
        if k not in b:
            why.append('budget.%s is required' % k)
    steps = spec['steps']
    if not 1 <= len(steps) <= MAX_STEPS:
        why.append('steps must have 1..%d entries' % MAX_STEPS)
    ids = set()
    for i, s in enumerate(steps):
        if not isinstance(s, dict):
            why.append('steps[%d] is not an object' % i)
            continue
        sid = s.get('step_id')
        if not isinstance(sid, str) or not common.ID_RE.match(sid):
            why.append('steps[%d].step_id must be a lowercase id' % i)
        elif sid in ids:
            why.append('duplicate step_id %s' % sid)
        ids.add(sid)
        if families is not None and s.get('family') not in families:
            why.append('steps[%d].family %r is not a registered family' % (i, s.get('family')))
        t = s.get('target')
        if not isinstance(t, dict) or not (t.get('selector') or t.get('role')):
            why.append('steps[%d].target needs a selector or a profile role' % i)
        if not isinstance(s.get('params', {}), dict):
            why.append('steps[%d].params must be an object' % i)
        st = s.get('start')
        if not isinstance(st, dict) or not (('at_s' in st) ^ ('after' in st)):
            why.append('steps[%d].start needs exactly one of at_s / after' % i)
        elif 'after' in st and (not isinstance(st['after'], dict) or st['after'].get('edge') not in ('start', 'end')):
            why.append('steps[%d].start.after must be {step, edge: start|end, delay_s}' % i)
        d = s.get('duration_s')
        if not isinstance(d, (int, float)) or isinstance(d, bool) or not 0 < d <= 3600:
            why.append('steps[%d].duration_s must be in (0, 3600]' % i)
        if not isinstance(s.get('cleanup'), dict) or s['cleanup'].get('mandatory') is not True:
            why.append('steps[%d].cleanup.mandatory must be true (cleanup is never optional)' % i)
        if not isinstance(s.get('observability', {}).get('required', []), list):
            why.append('steps[%d].observability.required must be a list' % i)
    if why:
        return why
    try:
        tl = timeline(spec)
    except ValueError as e:
        return [str(e)]
    if tl['end_s'] > spec['budget']['max_wallclock_s']:
        why.append('fault timeline %.0f s exceeds budget.max_wallclock_s %s' % (tl['end_s'], spec['budget']['max_wallclock_s']))
    return why


def timeline(spec):
    steps = {s['step_id']: s for s in spec['steps']}
    start, end, visiting = {}, {}, set()

    def resolve(sid):
        if sid in start:
            return
        if sid in visiting:
            raise ValueError('start ordering has a cycle through %s' % sid)
        if sid not in steps:
            raise ValueError('start.after names unknown step %s' % sid)
        visiting.add(sid)
        st = steps[sid]['start']
        if 'at_s' in st:
            t0 = float(st['at_s'])
        else:
            ref = st['after']['step']
            resolve(ref)
            t0 = (start[ref] if st['after']['edge'] == 'start' else end[ref]) + float(st['after'].get('delay_s', 0))
        if t0 < 0:
            raise ValueError('step %s starts before fault onset' % sid)
        start[sid], end[sid] = t0, t0 + float(steps[sid]['duration_s'])
        visiting.discard(sid)

    for sid in steps:
        resolve(sid)
    order = sorted(steps, key=lambda s: (start[s], s))
    overlaps = []
    for i, a in enumerate(order):
        for b in order[i + 1:]:
            if start[b] < end[a]:
                overlaps.append((a, b))
                ta, tb = steps[a]['target'], steps[b]['target']
                if ta == tb and steps[a]['family'] == steps[b]['family']:
                    raise ValueError('steps %s and %s inject the same family on the same target at the same time' % (a, b))
    if len(order) == 1:
        kind = 'single'
    elif not overlaps:
        kind = 'sequential'
    elif len(overlaps) == len(order) * (len(order) - 1) // 2 and len({start[s] for s in order}) == 1:
        kind = 'simultaneous'
    else:
        kind = 'overlapping'
    return {'kind': kind, 'order': order, 'start_s': {s: start[s] for s in order}, 'end_s': max(end.values()),
            'step_end_s': {s: end[s] for s in order}, 'overlaps': overlaps}


def spec_sha256(spec):
    return common.sha256_obj(spec)
