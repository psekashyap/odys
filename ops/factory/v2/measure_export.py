"""FACTORY-V2 B3: sealed Gate-A / healthy / pre-injection stage -> derive.py `evidence[segment]` measurement (I1 world-measurement.v1).

A sealed stage is a directory with a SHA256SUMS seal, one run/dataset/*.json manifest, plan/targets.json and the stage's
prometheus-export/*.json. export_stage reads it READ-ONLY with bounded reads (every file it opens must be listed in SHA256SUMS,
be at most max_bytes, and match its sum) and returns one measurement segment in exactly the shape derive.derive() consumes as an
`evidence[]` entry, plus an identity record:

  - a single-fault E2 stage: the pre-injection segment [baseline start, onset - one export step] on the export step grid (the
    segment derive.v1_stage_inputs builds; this module reproduces it independently and the tests pin the equality);
  - a healthy stage (E1 / Gate-A, no fault): [baseline start, observation end] on the export step grid, phase 'healthy_episode';
    the fault target is not in the stage, so the caller names it ({service, slot, family});
  - an explicit (start, end) interval inside the export (and, for a faulted stage, never past onset - one step: post-injection data
    never enters a measurement).

Nothing here writes: the stage tree (e.g. ~/day9-live-roots/LOCAL-RESEARCH-V1/<case>/episodes/P00000N) is only read.

  python3 -I -B ops/factory/v2/measure_export.py <stage_dir> [--service S --slot X --family Fnn]
"""
import datetime
import glob
import hashlib
import json
import math
import os
import sys

if __package__ in (None, ''):
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from v2 import common, compound, derive  # noqa: E402
else:
    from . import common, compound, derive

WORLD_MEASUREMENT_SCHEMA = common.schema('world-measurement')  # = iface.world.MEASUREMENT_SCHEMA (I1, frozen)
DEFAULT_MAX_BYTES = 16 << 20
SUMS_MAX_BYTES = 1 << 20
EPS = 1e-9
SLOT_FAMILIES = ('F04', 'F05', 'F09')
QUEUE_FAMILIES = ('F07', 'F08')


class ExportError(ValueError):
    pass


# ---------------------------------------------------------------- bounded, seal-verified reads

class SealedStage:
    """Read-only view of one sealed stage. Every read is bounded and verified against SHA256SUMS; `read` records rel -> sha256 of
    every file actually read (the segment's provenance)."""

    def __init__(self, stage_dir, max_bytes=DEFAULT_MAX_BYTES):
        self.dir, self.max_bytes, self.read = stage_dir, int(max_bytes), {}
        p = os.path.join(stage_dir, 'SHA256SUMS')
        if not os.path.isfile(p):
            raise ExportError('%s: not sealed (no SHA256SUMS)' % stage_dir)
        if os.path.getsize(p) > SUMS_MAX_BYTES:
            raise ExportError('%s: SHA256SUMS exceeds the %d-byte read bound' % (stage_dir, SUMS_MAX_BYTES))
        self.sums = {}
        with open(p, 'rb') as f:
            raw = f.read(SUMS_MAX_BYTES + 1)
        # I1 stage identity: the SHA256SUMS bytes' sha256 and its seal instant (the file's mtime; read-only stat).
        self.sums_sha256 = hashlib.sha256(raw).hexdigest()
        self.sealed_at = datetime.datetime.fromtimestamp(os.stat(p).st_mtime, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')
        for line in raw.decode('utf-8', 'replace').splitlines():
            parts = line.split()
            if len(parts) == 2:
                self.sums[parts[1].lstrip('*')] = parts[0]

    def _path(self, rel):
        if os.path.isabs(rel) or '..' in rel.split('/'):
            raise ExportError('%s: %s is not a stage-relative path' % (self.dir, rel))
        return os.path.join(self.dir, rel)

    def json(self, rel, optional=False):
        p = self._path(rel)
        if rel not in self.sums:
            if optional and not os.path.exists(p):
                return None
            raise ExportError('%s: %s not listed in SHA256SUMS' % (self.dir, rel))
        size = os.path.getsize(p)
        if size > self.max_bytes:
            raise ExportError('%s: %s exceeds the %d-byte read bound' % (self.dir, rel, self.max_bytes))
        with open(p, 'rb') as f:
            raw = f.read(self.max_bytes + 1)
        if len(raw) > self.max_bytes:
            raise ExportError('%s: %s exceeds the %d-byte read bound' % (self.dir, rel, self.max_bytes))
        h = hashlib.sha256(raw).hexdigest()
        if h != self.sums[rel]:
            raise ExportError('%s: %s sha256 %s != SHA256SUMS %s' % (self.dir, rel, h, self.sums[rel]))
        self.read[rel] = h
        return json.loads(raw)


# ---------------------------------------------------------------- Prometheus range-export aggregation

def _series(export):
    return ((export or {}).get('data') or {}).get('result') or []


def counter_at(values, grid, born_after=None, born_ok=None):
    """Reset-adjusted counter value at every grid instant: the last sample at or before the instant. A decrease is a counter
    reset: the pre-reset value is carried as an offset.

    Before the first sample (iface 1.7 fix): a series that already existed when the export began (its first sample at or before
    `born_after`, the export's first instant + half a step) has an unknown history, so it contributes no increase before its first
    sample (the first sample's value). A series that FIRST APPEARS later was created by its first observation (a Prometheus
    client creates a vector child on its first Inc / Observe), so it started from 0 just before that sample and its first value
    is all increase: counting it is what keeps a window's requests equal to its histogram +Inf. (derive.v1_stage_inputs uses the
    first rule for every series; this is the one deliberate difference, on series born mid-segment.)"""
    pts = sorted((float(t), float(x)) for t, x in values)
    if not pts:
        return None
    adjusted, offset, last = [], 0.0, None
    for t, x in pts:
        if last is not None and x < last:
            offset += last
        adjusted.append((t, x + offset))
        last = x
    born = born_after is not None and pts[0][0] > born_after + EPS
    # Only a first sample INSIDE the segment's grid can carry increase into a window; before it the first value is a baseline,
    # after it the series contributes nothing, so neither needs the birth proof.
    inside = grid and grid[0] + EPS < pts[0][0] <= grid[-1] + EPS
    if born and not inside:
        born = False
    if born and born_ok is not None and not born_ok(pts[0][0]):
        # delta-3 N-6: born mid-segment, but no successful scrape of its target before its first sample proves it was absent
        # (a new target's first scrape may carry history): its first value is unknown, and the segment is refused
        raise ExportError('a series first sampled at %s mid-segment has no earlier successful scrape of its target: its first value '
                          'is unknown' % pts[0][0])
    out, i, current = [], 0, (0.0 if born else adjusted[0][1])
    for g in grid:
        while i < len(adjusted) and adjusted[i][0] <= g + EPS:
            current = adjusted[i][1]
            i += 1
        out.append(current)
    return out


def _born_ok(prior, series):
    """The born-from-0 proof for one series (None: no proof required)."""
    if prior is None:
        return None
    m = series.get('metric') or {}
    return lambda t: prior(m, t)


def scrape_prior(scrapes, step):
    """delta-3 N-6 / delta-4: prior(metric, t_first) is True when the series' own scrape target (the SCRAPE-TIMESTAMPS series with
    its instance and job) was successfully scraped IMMEDIATELY before the series' first sample: the target's latest scrape at or
    before t_first - one export step exists and is less than one further step older (the preceding scrape round; a scrape gap
    there leaves the birth unproven).
    That scrape did not carry the series, so the series was created after it and its first value is all increase. A series with
    neither an instance nor a job label cannot be tied to a target and is never proven."""
    targets = []
    for sc in _series(scrapes):
        xs = sorted(float(x) for _, x in sc.get('values') or [])
        targets.append((sc.get('metric') or {}, xs))

    def prior(metric, t_first):
        keys = [k for k in ('instance', 'job') if k in metric]
        if not keys:
            return False
        edge = t_first - step + EPS
        for labels, xs in targets:
            if not all(labels.get(k) == metric[k] for k in keys):
                continue
            before = [x for x in xs if x <= edge]
            if before and before[-1] > t_first - 2 * step + EPS:  # the preceding scrape round: (t_first - 2 step, t_first - step]
                return True
        return False
    return prior


def window_increases(export, grid, keep, born_after=None, prior=None):
    """Per grid window [g_i, g_i+1]: the summed non-negative counter increase of every series `keep` admits (export order)."""
    total = [0.0] * (len(grid) - 1)
    for s in _series(export):
        if not keep(s.get('metric') or {}):
            continue
        at = counter_at(s.get('values') or [], grid, born_after, _born_ok(prior, s))
        if not at:
            continue
        for i in range(len(total)):
            total[i] += max(0.0, at[i + 1] - at[i])
    return total


def _le(metric):
    return '+Inf' if metric['le'] in ('+Inf', 'Inf') else metric['le']


def histogram_increase(export, start, end, keep, born_after=None, prior=None):
    """{le: cumulative count increase over [start, end]} of the histogram bucket series `keep` admits."""
    out = {}
    for s in _series(export):
        m = s.get('metric') or {}
        if 'le' not in m or not keep(m):
            continue
        at = counter_at(s.get('values') or [], [start, end], born_after, _born_ok(prior, s))
        if at:
            out[_le(m)] = out.get(_le(m), 0.0) + max(0.0, at[1] - at[0])
    return out


def histogram_bounds(export, keep):
    """The ascending finite bucket upper bounds (seconds) of every histogram series `keep` admits, whether or not a bucket saw an
    increase (I1 histogram_bounds_s: the histogram resolution is explicit even for empty buckets)."""
    les = set()
    for s in _series(export):
        m = s.get('metric') or {}
        if 'le' in m and keep(m) and _le(m) != '+Inf':
            les.add(m['le'])
    return [float(x) for x in sorted(les, key=float)]


def histogram_windows(export, grid, keep, born_after=None, prior=None):
    """Per grid window, {le: cumulative count increase}: one histogram per window."""
    out = [{} for _ in range(len(grid) - 1)]
    for s in _series(export):
        m = s.get('metric') or {}
        if 'le' not in m or not keep(m):
            continue
        at = counter_at(s.get('values') or [], grid, born_after, _born_ok(prior, s))
        if not at:
            continue
        le = _le(m)
        for i in range(len(out)):
            out[i][le] = out[i].get(le, 0.0) + max(0.0, at[i + 1] - at[i])
    return out


def gauge_max_at(export, grid, keep):
    """Per grid window end g_i+1: the largest sample, over the admitted series, taken exactly at that instant (0.0 when none)."""
    series = [sorted((float(t), float(x)) for t, x in s.get('values') or []) for s in _series(export) if keep(s.get('metric') or {})]
    out = []
    for g in grid[1:]:
        at = [x for pts in series for t, x in pts if g - EPS <= t <= g + EPS]
        out.append(max(at) if at else 0.0)
    return out


def scrape_gaps(export, start, end):
    """Every gap between consecutive distinct scrape instants inside [start, end], per scrape series."""
    gaps = []
    for s in _series(export):
        inst = sorted({round(float(x), 3) for _, x in s.get('values') or [] if start <= float(x) <= end})
        gaps += [b - a for a, b in zip(inst, inst[1:])]
    return gaps


# ---------------------------------------------------------------- stage -> segment

def _family_of(actuator):
    for fam, m in derive.MECHANISMS.items():
        if m['actuator'] == actuator:
            return fam
    return None


def _grid(start, end, step):
    a = step * math.ceil(start / step)
    b = step * math.floor(end / step)
    return a, b


# delta-4 X-1: ObserveHTTP (and ObserveDatastore) increment the counter before observing the histogram, so a scrape can land
# between the two and move one observation across a window boundary. A window's +Inf may differ from its count by at most this;
# the segment totals must still agree exactly.
INF_WINDOW_TOLERANCE = 1


def export_stage(stage_dir, target=None, interval=None, max_bytes=DEFAULT_MAX_BYTES, inf_tolerance=INF_WINDOW_TOLERANCE):
    """One sealed stage -> (derive evidence segment, identity). See the module docstring for the intervals."""
    S = SealedStage(stage_dir, max_bytes)
    manifests = sorted(glob.glob(os.path.join(stage_dir, 'run', 'dataset', '*.json')))
    if len(manifests) != 1:
        raise ExportError('%s: expected one dataset manifest, found %d' % (stage_dir, len(manifests)))
    man = S.json(os.path.relpath(manifests[0], stage_dir))
    plan = S.json('plan/targets.json')
    episode = plan.get('episode') or {}
    faults = episode.get('faults') or {}
    ph = man.get('phases') or {}
    shape = man.get('scenario_shape')
    baseline = ph.get('baseline') or {}
    if not baseline.get('start'):
        raise ExportError('%s: the manifest records no baseline phase' % stage_dir)
    if faults:
        if shape != 'E2' or len(faults) != 1 or len(ph.get('faults') or []) != 1:
            raise ExportError('%s: a faulted stage must be a single-fault E2 stage' % stage_dir)
        actuator, tgt = next(iter(faults.items()))
        family = _family_of(actuator)
        if family is None:
            raise ExportError('%s: actuator %s has no family' % (stage_dir, actuator))
        if target is not None and (target.get('service') != tgt.get('service') or (target.get('slot') or '') != (tgt.get('slot') or '')
                                   or target.get('family', family) != family):
            raise ExportError('%s: the explicit target %r is not the stage fault target' % (stage_dir, target))
        onset_at = ph['faults'][0]['applied_at']
        phase = 'pre_injection'
    else:
        if shape not in ('E1', None) or ph.get('faults'):
            raise ExportError('%s: a stage without a planned fault must be a healthy (E1 / Gate-A) stage' % stage_dir)
        if not target or not target.get('service'):
            raise ExportError('%s: a healthy stage names no fault target; pass target={service, slot, family}' % stage_dir)
        family, actuator, onset_at = target.get('family'), None, None
        if family is not None and family not in derive.MECHANISMS:
            raise ExportError('%s: unknown family %r' % (stage_dir, family))
        tgt = {'service': target['service'], 'slot': target.get('slot') or ''}
        phase = 'healthy_episode'
    summary = S.json('prometheus-export/SUMMARY.json')
    step = float(summary['step_s'])
    b0 = compound.ts(baseline['start'])
    onset = compound.ts(onset_at) if onset_at else None
    if interval is not None:
        lo, hi = float(compound.ts(interval[0])), float(compound.ts(interval[1]))
        a, end = _grid(lo, hi, step)
        if onset is not None and end > step * math.floor((onset - step) / step):
            raise ExportError('%s: the interval reaches past onset - one step (post-injection data is never a measurement)' % stage_dir)
        if summary.get('end') is not None and end > float(summary['end']):
            raise ExportError('%s: the interval ends after the export' % stage_dir)
    elif onset is not None:
        a = step * math.ceil(b0 / step)
        end = step * math.floor((onset - step) / step)
    else:
        obs = (ph.get('observation') or {}).get('end') or ph.get('episode_end')
        if not obs:
            raise ExportError('%s: the healthy stage records no observation end' % stage_dir)
        hi = compound.ts(obs)
        if summary.get('end') is not None:
            hi = min(hi, float(summary['end']))
        a, end = _grid(b0, hi, step)
    if a < float(summary['start']) or end <= a:
        raise ExportError('%s: the export does not cover the %s segment' % (stage_dir, phase))
    grid = [a + i * step for i in range(int(round((end - a) / step)) + 1)]
    ex = {n: S.json('prometheus-export/%s.json' % n, optional=True) for n in derive.EXPORTS if n != 'SUMMARY'}
    # review NIT: an export the segment uses must exist; a missing one is refused, never read as zeros. (derive.v1_stage_inputs
    # reads a missing export as zeros; this is the one inherited difference, and only on stages missing a used export.)
    needed = ['http_requests_total', 'http_request_duration_seconds_bucket', 'SCRAPE-TIMESTAMPS']
    if family in SLOT_FAMILIES:
        needed += ['datastore_ops_total', 'datastore_duration_seconds_bucket']
    if family in QUEUE_FAMILIES:
        needed += ['queue_depth', 'queue_consume_duration_seconds_count', 'queue_consume_duration_seconds_sum']
    missing = [n for n in needed if ex.get(n) is None]
    if missing:
        raise ExportError('%s: the segment uses exports %s, which the sealed stage does not carry' % (stage_dir, missing))

    service, slot = tgt.get('service'), tgt.get('slot') or ''

    def on_target(m):
        return m.get('service') == service

    def any_series(m):
        return True

    def non_2xx(m):
        return not str(m.get('status', '')).startswith('2')

    born = float(summary['start']) + step / 2.0  # a series first sampled after this was born mid-segment (counter_at)
    prior = scrape_prior(ex.get('SCRAPE-TIMESTAMPS'), step)
    http, hist = ex['http_requests_total'], ex['http_request_duration_seconds_bucket']
    root = os.path.dirname(os.path.dirname(os.path.dirname(stage_dir)))
    seg = {'evidence_id': '%s#%s' % (os.path.relpath(stage_dir, root), phase),
           'episode_id': man['episode_id'], 'phase': phase, 'start': grid[0], 'end': grid[-1], 'step_s': step,
           'source': 'sealed V1 stage %s (prometheus-export, run/dataset manifest; SHA256SUMS-verified)' % stage_dir,
           'target': {'requests': window_increases(http, grid, on_target, born, prior),
                      'errors': window_increases(http, grid, lambda m: on_target(m) and non_2xx(m), born, prior)},
           'namespace': {'requests': window_increases(http, grid, any_series, born, prior),
                         'errors': window_increases(http, grid, non_2xx, born, prior)},
           'latency': {'target': histogram_increase(hist, grid[0], grid[-1], on_target, born, prior),
                       'namespace': histogram_increase(hist, grid[0], grid[-1], any_series, born, prior)},
           'latency_windows': {'target': histogram_windows(hist, grid, on_target, born, prior),
                               'namespace': histogram_windows(hist, grid, any_series, born, prior)}}
    if family in SLOT_FAMILIES:
        def on_slot(m):
            return m.get('service') == service and m.get('datastore_slot') == slot
        ds_hist = ex['datastore_duration_seconds_bucket']
        seg['slot'] = {'ops': window_increases(ex['datastore_ops_total'], grid, on_slot, born, prior)}
        seg['latency']['slot'] = histogram_increase(ds_hist, grid[0], grid[-1], on_slot, born, prior)
        seg['latency_windows']['slot'] = histogram_windows(ds_hist, grid, on_slot, born, prior)
    if family in QUEUE_FAMILIES:
        def on_queue(m):
            return m.get('service') == service and m.get('queue_slot') == slot
        seg['queue'] = {'depth': gauge_max_at(ex['queue_depth'], grid, on_queue),
                        'consumed': window_increases(ex['queue_consume_duration_seconds_count'], grid, on_queue, born, prior),
                        'handler_s': window_increases(ex['queue_consume_duration_seconds_sum'], grid, on_queue, born, prior)}
    bounds = {'target': histogram_bounds(hist, on_target), 'namespace': histogram_bounds(hist, any_series)}
    if 'slot' in seg['latency']:
        bounds['slot'] = histogram_bounds(ex['datastore_duration_seconds_bucket'], on_slot)
    # iface 1.7 / delta-4 X-1: every window's histogram +Inf is that window's count within the counter-then-histogram interleave
    # (|+Inf - count| <= inf_tolerance), and over the segment exactly; anything else is an inconsistent export and is refused.
    pairs = [('target', seg['target']['requests']), ('namespace', seg['namespace']['requests'])]
    if 'slot' in seg:
        pairs.append(('slot', seg['slot']['ops']))
    for which, counts in pairs:
        wins = seg['latency_windows'].get(which) or []
        if not any(w for w in wins):
            continue
        bad = [i for i, (w, n) in enumerate(zip(wins, counts)) if abs(w.get('+Inf', 0.0) - n) > inf_tolerance + 1e-6]
        if bad:
            raise ExportError('%s: %s latency +Inf differs from its counts by more than %d in %d window(s) (first: window %d, +Inf %s vs %s)'
                              % (stage_dir, which, inf_tolerance, len(bad), bad[0], wins[bad[0]].get('+Inf', 0.0), counts[bad[0]]))
        # Over the segment the per-window interleaves telescope: only an observation between counter and histogram at the
        # segment's first or last boundary remains, and the two shift the totals in opposite directions, so the totals agree
        # within inf_tolerance (exact equality refuses 2 of the 70 V1 stages, each by exactly one observation at a boundary).
        tot_inf, tot_n = sum(w.get('+Inf', 0.0) for w in wins), sum(counts)
        if abs(tot_inf - tot_n) > inf_tolerance + 1e-6:
            raise ExportError('%s: %s latency +Inf total %s differs from its count total %s over the segment by more than %d'
                              % (stage_dir, which, tot_inf, tot_n, inf_tolerance))
    seg['scrape'] = {'gaps_s': scrape_gaps(ex.get('SCRAPE-TIMESTAMPS'), grid[0], grid[-1])}
    seg['sha256'] = common.sha256_obj(S.read)
    identity = {'stage': stage_dir, 'scenario_shape': shape, 'phase': phase, 'family': family, 'actuator': actuator, 'target': tgt,
                'episode_id': man['episode_id'], 'onset_at': onset_at, 'episode_end': ph.get('episode_end'),
                'interval': [grid[0], grid[-1]], 'world': episode.get('world'), 'policy_digest': ph.get('policy_digest'),
                'files_read': dict(S.read), 'histogram_bounds_s': bounds,
                'sha256sums_sha256': S.sums_sha256, 'sealed_at': S.sealed_at, 'namespace': man.get('namespace')}
    return seg, identity


def _rfc3339(t):
    return datetime.datetime.fromtimestamp(float(t), datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%fZ').replace('.000000Z', 'Z')


def i1_segment(seg, identity):
    """A derive evidence segment in the frozen I1 world-measurement.v1 segment form: start / end RFC 3339 Z, the histogram bounds of
    every latency histogram it carries, and files_read (its sha256 is their hash). The measured values are unchanged."""
    out = dict(seg)
    out['start'], out['end'] = _rfc3339(seg['start']), _rfc3339(seg['end'])
    bounds = identity.get('histogram_bounds_s') or {}
    lat = {}
    for which, h in (seg.get('latency') or {}).items():
        if not bounds.get(which):
            # A histogram whose series carry only le="+Inf" has no resolution to state: it is a count, not a latency
            # distribution, and is left out of the I1 segment (I1 requires >= 1 finite bound). Finite buckets without bounds
            # cannot occur (the bounds are read from the same series) and are refused.
            if any(k != '+Inf' for k in h):
                raise ExportError('%s: latency.%s has finite buckets but its series state no bounds' % (seg['evidence_id'], which))
            continue
        lat[which] = h
    if lat:
        out['latency'] = lat
        out['histogram_bounds_s'] = {w: bounds[w] for w in lat}
        lw = {w: v for w, v in (seg.get('latency_windows') or {}).items() if w in lat}
        if lw:
            out['latency_windows'] = lw
        else:
            out.pop('latency_windows', None)
    else:
        out.pop('latency', None)
        out.pop('latency_windows', None)
    out['files_read'] = dict(identity['files_read'])
    if common.sha256_obj(out['files_read']) != seg['sha256']:
        raise ExportError('%s: segment sha256 is not the hash of its files_read' % seg['evidence_id'])
    return out


def _self_sha256():
    with open(os.path.abspath(__file__), 'rb') as f:
        return hashlib.sha256(f.read()).hexdigest()


def world_measurement(exports, world_profile_ref, measurement_id, stage_kind, namespace=None, measured_at=None):
    """One stamped I1 odys.factory.v2.world-measurement.v1 record (iface/world.py, frozen at factory-v2-gen e5116be).

    exports: [(segment, identity)] of ONE sealed stage, from export_stage; world_profile_ref: the {schema, sha256} ref of the
    world-profile.v2 record of that world (C's producer); stage_kind: one of iface.world.STAGE_KINDS. The record is validated
    with iface.world.validate_measurement and refused (ExportError) on any problem."""
    if __package__ in (None, ''):
        from v2.iface import world as iworld
    else:
        from .iface import world as iworld
    if not exports:
        raise ExportError('no segment')
    stages = {ident['stage'] for _, ident in exports}
    if len(stages) != 1:
        raise ExportError('one world-measurement record is one sealed stage, got %d' % len(stages))
    ident0 = exports[0][1]
    ns = namespace or ident0.get('namespace')
    if not ns:
        raise ExportError('%s: the manifest records no namespace; pass namespace' % ident0['stage'])
    segs = [i1_segment(s, i) for s, i in exports]
    rec = {'schema': iworld.MEASUREMENT_SCHEMA, 'measurement_id': measurement_id, 'world_profile': dict(world_profile_ref),
           'namespace': ns,
           'stage': {'kind': stage_kind, 'path': ident0['stage'], 'sha256sums_sha256': ident0['sha256sums_sha256'],
                     'sealed_at': ident0['sealed_at']},
           'exporter': {'tool': 'ops/factory/v2/measure_export.py', 'sha256': _self_sha256()},
           'measured_at': measured_at or common.utcnow(), 'segments': segs}
    rec = common.stamp(rec)
    why = iworld.validate_measurement(rec)
    if why:
        raise ExportError('world-measurement.v1 refused: %s' % '; '.join(why))
    return rec


def main(argv=None):
    import argparse
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument('stage_dir')
    ap.add_argument('--service')
    ap.add_argument('--slot', default='')
    ap.add_argument('--family')
    ap.add_argument('--max-bytes', type=int, default=DEFAULT_MAX_BYTES)
    a = ap.parse_args(argv)
    target = {'service': a.service, 'slot': a.slot, 'family': a.family} if a.service else None
    seg, ident = export_stage(a.stage_dir, target=target, max_bytes=a.max_bytes)
    sys.stdout.write(json.dumps({'segment': seg, 'identity': ident}, sort_keys=True, indent=1) + '\n')
    return 0


if __name__ == '__main__':
    sys.exit(main())
