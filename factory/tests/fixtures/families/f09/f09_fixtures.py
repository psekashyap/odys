"""F09 per-family fixtures (C-F09; SYNTHETIC, deterministic, never evidence), built on the shared r3 fixture worlds (tests/families/worlds).

The shared r3 world_measurement(n) (I1 rev 1.5) carries consistent per-user datastore series (segment.slots{"svc/slot"}: ops,
ops_by_kind, CUMULATIVE latency), segment.services{svc}, files_read, namespace latency and a correct lifecycle dating. These builders
only derive SYNTHETIC variants of it, in the same single segment (never an evidence_id suffix, never a second segment):
  slot_measurement(name, service, slot, scale=1, fd_tail_s=None)  the shared measurement re-pinned to `profile`; scale k > 1
      makes the target's per-window slot ops / ops_by_kind and the client's request series k-times denser as the sum of k cyclic
      shifts (totals x k without inflating the index of dispersion; counts x k would multiply it by k), the slot and
      client histograms x k (shape unchanged), and adds the extra requests to the namespace; fd_tail_s moves the front door's
      mass above that bound into the bucket ending at it, in the segment map and in every window. iface 1.7: the client's (and
      slot's) windows are RE-CUT from the scaled observations shuffled with a fixed seed (as tests/families/worlds.py does), so
      they sum bucket by bucket to the segment map and each window's +Inf is that window's requests; the namespace map, windows
      and series are rebuilt as old - replaced + new. Every rewritten series is bound by a synthetic files_read entry, so the segment sha256 stays the sha256 of files_read.
  arena_profile('unseen')  the unseen non-preset topology planned with a synthetic arena-worldgen identity (regime label 'custom'),
      so the derivation path runs on a non-preset graph (the shared unseen profile is source 'discovery': EXECUTOR refusal)
  policy(kind)  the FAMILY-OWNED fixture policy science-policy.json (never A's science_policy.default_policy(), lead ruling round 3):
      'r6'            as frozen in the file: minimum_effect.F09.slot_datastore_p95_delta_s relative_to_baseline 0.5 x slot.p95
                      (V2-SC-1 r6 r3 R6-4.1), declared before the fixture segments;
      'absolute_50ms' that entry replaced by absolute 0.05 s;
      'nominal'       that entry in the 0.5 x mechanism.nominal_effect form (not the r6 r3 F09 form: F09 refuses POLICY);
      'none'          the F09 entry removed (F09 refuses POLICY)
"""
import copy
import json
import os
import random
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
TESTS = os.path.dirname(os.path.dirname(os.path.dirname(HERE)))
OPS_FACTORY = os.path.dirname(os.path.dirname(TESTS))
for p in (OPS_FACTORY, os.path.join(TESTS, 'families')):
    if p not in sys.path:
        sys.path.insert(0, p)
import worlds as W  # noqa: E402
from factory import common, world_planner as wpl  # noqa: E402
from factory.iface import _v, derivation as i3, world as i1  # noqa: E402

POLICY_PATH = os.path.join(HERE, 'science-policy.json')


def _split(total, n):
    q, r = divmod(int(total), n)
    return [q + (1 if i < r else 0) for i in range(n)]


def _scale(counts, share):
    """Per-bucket counts x share, integers by largest remainder (deterministic: ties to the lower bucket)."""
    raw = [c * share for c in counts]
    out = [int(x) for x in raw]
    k = int(round(sum(raw))) - sum(out)
    for i in sorted(range(len(raw)), key=lambda i: (-(raw[i] - out[i]), i))[:max(0, k)]:
        out[i] += 1
    return out


def _cum(counts, bounds):
    keys = [repr(b) if b != int(b) else '%.1f' % b for b in bounds] + ['+Inf']
    run, out = 0, {}
    for k, c in zip(keys, counts):
        run += c
        out[k] = run
    return out


def arena_profile(name):
    """The fixture world as an arena-worldgen I1 profile (unseen: regime label 'custom'); small / large: the shared profile."""
    if name != 'unseen':
        return W.world_profile(name)
    doc = W.load(name)
    ov = W.world_overrides(name) or {}
    gen = {'kind': 'arena-worldgen', 'regime': 'custom', 'seed': 0, 'revision': '938618d'}
    topo = dict(doc['world'], source='SYNTHETIC fixture tests/families/worlds/unseen.json (F09 arena variant)')
    wp = wpl.to_world_profile(topo, doc['profile'], 'fixture-unseen-arena', 'arena-fixture-unseen', W.PRODUCED_AT,
                              {k: v for k, v in ov.items() if k != 'schema'}, gen, doc['world_sha256'],
                              producer='factory/tests/fixtures/families/f09/f09_fixtures.py (SYNTHETIC fixture)',
                              release_runtime=W.RELEASE_RUNTIME)
    why = i1.validate_profile(wp)
    if why:
        raise ValueError('unseen-arena I1 profile: %s' % '; '.join(why))
    return wp


def _times(cum, k):
    return {le: c * k for le, c in cum.items()}


def _denser(xs, k):
    """A k-times denser per-window series: the sum of k cyclic shifts of xs (shift j x n // k). Totals x k without inflating the index
    of dispersion (k independent-looking streams), unlike xs x k, which multiplies it by k (exposed by fixtures r3 f8aeabe)."""
    n = len(xs)
    return [sum(xs[(i + j * n // k) % n] for j in range(k)) for i in range(n)] if n else []


def _keys(cum):
    return sorted(cum, key=_v.le_value)


def _cells(cum):
    """Per-bucket counts of a cumulative le map, in le order."""
    out, prev = [], 0
    for k in _keys(cum):
        out.append(cum[k] - prev)
        prev = cum[k]
    return out


def _cum_of(keys, cells):
    out, run = {}, 0
    for k, c in zip(keys, cells):
        run += c
        out[k] = run
    return out


def _cut(cum, per_window, tag):
    """Per-window CUMULATIVE le maps that sum EXACTLY, bucket by bucket, to `cum` and window by window to per_window (iface 1.7),
    the way tests/families/worlds.py builds them: the observations, labelled by bucket, shuffled with a fixed seed and cut."""
    counts = _cells(cum)
    if sum(per_window) != sum(counts):
        raise ValueError('%s: %d window observations for a %d-observation histogram' % (tag, sum(per_window), sum(counts)))
    rng = random.Random('f09-fixture-hist|%s' % tag)
    obs = [i for i, c in enumerate(counts) for _ in range(int(c))]
    rng.shuffle(obs)
    out, k = [], 0
    for r in per_window:
        cell = [0] * len(counts)
        for i in obs[k:k + int(r)]:
            cell[i] += 1
        k += int(r)
        out.append(_cum_of(_keys(cum), cell))
    return out


def _swap(total, old, new):
    """total - old + new, le by le (cumulative maps add): the namespace after replacing one of its services' series."""
    return {k: total[k] - old.get(k, 0) + new.get(k, 0) for k in total}


def _trim(cum, cut):
    """Every observation above `cut` moved into the bucket ending at it (cumulative: each le >= cut holds the total)."""
    return {k: (cum['+Inf'] if _v.le_value(k) >= cut else c) for k, c in cum.items()}


def slot_measurement(name, service, slot, profile=None, scale=1, fd_tail_s=None):
    """The shared I1 measurement of `name` re-pinned to `profile` (default arena_profile(name)), optionally scaled / tail-trimmed
    (see the module docstring). Every rewritten series keeps the iface 1.7 margins exact: its windows sum bucket by bucket to its
    segment map and each window's +Inf is that window's requests; the namespace is rebuilt as old - replaced + new."""
    wp = profile or arena_profile(name)
    base = W.world_measurement(name)
    (x,) = copy.deepcopy(base['segments'])
    key = '%s/%s' % (service, slot)
    fd = wp['traffic_plan']['front_door']['service']
    tag = '%s|%s|x%d|fd%s' % (name, key, scale, fd_tail_s)
    lw = x.get('latency_windows') or {}
    changed = {}

    def replace(old_map, new_map, old_w, new_w):
        """Swap one service's series into the namespace map and windows (the namespace sums the HTTP-serving services)."""
        if 'namespace' in x.get('latency', {}):
            x['latency']['namespace'] = _swap(x['latency']['namespace'], old_map, new_map)
        if lw.get('namespace') and old_w and new_w:
            lw['namespace'] = [_swap(t, o, w) for t, o, w in zip(lw['namespace'], old_w, new_w)]
    if scale != 1:
        ss = x['slots'][key]
        ss['ops'] = _denser(ss['ops'], scale)
        ss['timeouts'] = _denser(ss.get('timeouts', [0] * len(ss['ops'])), scale)
        if 'ops_by_kind' in ss:
            ss['ops_by_kind'] = {k: _denser(v, scale) for k, v in ss['ops_by_kind'].items()}
        ss['latency'] = _times(ss['latency'], scale)
        if ss.get('latency_windows'):
            ss['latency_windows'] = _cut(ss['latency'], ss['ops'], tag + '|slot')
        is_fd = service == fd
        sv = x['target'] if is_fd else x['services'][service]
        old_req, old_err = list(sv['requests']), list(sv['errors'])
        sv['requests'] = _denser(old_req, scale)
        sv['errors'] = _denser(old_err, scale)
        for k, o, d in (('requests', old_req, sv['requests']), ('errors', old_err, sv['errors'])):   # namespace = sum of services
            x['namespace'][k] = [t - a + b for t, a, b in zip(x['namespace'][k], o, d)]
        old_map = x['latency']['target'] if is_fd else sv['latency']
        old_w = lw.get('target') if is_fd else sv.get('latency_windows')
        new_map = _times(old_map, scale)
        new_w = _cut(new_map, sv['requests'], tag + '|svc') if old_w else None
        replace(old_map, new_map, old_w, new_w)
        if is_fd:
            x['latency']['target'] = new_map
            if new_w:
                lw['target'] = new_w
        else:
            sv['latency'] = new_map
            if new_w:
                sv['latency_windows'] = new_w
        changed['slots/%s' % key] = ss
        changed['services/%s' % service] = sv
    if fd_tail_s is not None:
        if fd_tail_s not in x['histogram_bounds_s']['target']:
            raise ValueError('fd_tail_s %r is not a front-door histogram bound' % fd_tail_s)
        old_map, old_w = x['latency']['target'], lw.get('target')
        new_map = _trim(old_map, fd_tail_s)
        new_w = [_trim(w, fd_tail_s) for w in old_w] if old_w else None
        replace(old_map, new_map, old_w, new_w)
        x['latency']['target'] = new_map
        if new_w:
            lw['target'] = new_w
        changed['latency/target'] = new_map
    if changed:
        changed['latency_windows'] = lw
        changed['latency/namespace'] = (x.get('latency') or {}).get('namespace')
        changed['namespace'] = x['namespace']
        x['files_read'] = dict(x['files_read'], **{'f09-fixture/%s.json' % k.replace('/', '__'): common.sha256_obj(v)
                                                    for k, v in sorted(changed.items())})
        x['sha256'] = common.sha256_obj(x['files_read'])
    rec = {k: v for k, v in base.items() if k != 'content_sha256'}
    rec.update(measurement_id=base['measurement_id'] + '-f09-%s%s%s' % (service, '-x%d' % scale if scale != 1 else '',
                                                                       '-fd%g' % fd_tail_s if fd_tail_s is not None else ''),
               world_profile=_v.ref(wp), namespace=wp['world']['namespace'], segments=[x])
    m = common.stamp(rec)
    why = i1.validate_measurement(m)
    if why:
        raise ValueError('F09 slot measurement %s: %s' % (name, '; '.join(why)))
    return m


def _load_policy():
    with open(POLICY_PATH) as fh:
        return json.load(fh)['policy']


POLICY_DECLARED_AT = _load_policy()['declared_at']


def policy(kind):
    """A family-owned fixture policy (see the module docstring); every variant is re-stamped and I3-validated."""
    p = copy.deepcopy({k: v for k, v in _load_policy().items() if k != 'content_sha256'})
    e = p['minimum_effect']['F09']['slot_datastore_p95_delta_s']
    if kind == 'r6':
        pass
    elif kind == 'absolute_50ms':
        e = {k: v for k, v in e.items() if k != 'baseline_quantity'}
        e.update(form='absolute', value=0.05, unit='s', justification=dict(e['justification'], formula='delta_at_mde = 0.05 s'))
    elif kind == 'nominal':
        e = dict(e, baseline_quantity='mechanism.nominal_effect.slot_datastore_p95_delta_s',
                 justification=dict(e['justification'], formula='mde = 0.5 x nominal'))
    elif kind == 'none':
        e = None
    else:
        raise KeyError(kind)
    if e is None:
        del p['minimum_effect']['F09']
    else:
        p['minimum_effect']['F09'] = {'slot_datastore_p95_delta_s': e}
    p['policy_id'] = 'f09-test-policy-%s' % kind.replace('_', '-')
    rec = common.stamp(p)
    why = i3.validate_policy(rec)
    if why:
        raise ValueError('F09 test policy %s: %s' % (kind, '; '.join(why)))
    return rec


def profile_variant(wp, edges=None, services=None, drop=None, durations=None):
    """A SYNTHETIC I1 rev 1.2 variant of world profile wp, re-stamped and validated: edges {(from, to): {field: value}} sets edge
    fields (timeout_ms, retries, ops_per_request), services {name: {field: value}} sets service fields (runtime_control), drop
    [(from, to, field)] removes an edge field, durations {key: seconds} replaces profile durations. Pin a measurement to it with slot_measurement(..., profile=variant)."""
    p = copy.deepcopy({k: v for k, v in wp.items() if k != 'content_sha256'})
    for e in p['dependency_graph']['edges']:
        e.update(copy.deepcopy((edges or {}).get((e['from'], e['to']), {})))
        for f, t, field in drop or []:
            if (e['from'], e['to']) == (f, t):
                e.pop(field, None)
    for s in p['services']:
        s.update(copy.deepcopy((services or {}).get(s['name'], {})))
    p['durations'] = dict(p['durations'], **(durations or {}))
    rec = common.stamp(p)
    why = i1.validate_profile(rec)
    if why:
        raise ValueError('F09 profile variant: %s' % '; '.join(why))
    return rec


def restamp_policy(pol, **fields):
    """A copy of policy pol with top-level fields replaced, re-stamped and validated (SYNTHETIC)."""
    p = copy.deepcopy({k: v for k, v in pol.items() if k != 'content_sha256'})
    p.update(copy.deepcopy(fields))
    rec = common.stamp(p)
    why = i3.validate_policy(rec)
    if why:
        raise ValueError('F09 policy variant: %s' % '; '.join(why))
    return rec
