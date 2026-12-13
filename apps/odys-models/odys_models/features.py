"""Safe per-(service, window) features from a BrainView metric plane, on the fixed 15 s grid from the view start.

No formula is retyped. Values come from the custody-verified research code itself:
  research/datasets/day9-rich-v0077/code/pinned/d9_local_dataset.py   window_features, increase, sum_inc, quantile, gauge
  research/datasets/day9-rich-v0077/code/01_build_features.py         raw_window, causal_quantile, op_value, fmt, parse
called on the view's series in the pinned exporter's (labels, [(t, v)]) format, exactly as the Day 9 table was built
(window w = [start + 15w, start + 15(w+1)], samples at or before the window end, '%.6g' round trip before rolling).

Causality: every cell of window w reads only samples at or before its end b (the research functions do; the view
facts used here are the causal ones of brainview.View). `observed_through(w)` is the latest sample of the whole view
at or before b, a true bound for every cell and score of that window (the cadence gate reads every series).

This module adds only explicit missingness that overrides any computed value, first match wins:
  NOT_IN_SOURCE         by the window end a sibling family of the definition is present but this one is absent from the
                        view (e.g. downstream_calls_total present, downstream_attempts_total absent: the release does
                        not project it), or a required family is outside the catalogue.
  CADENCE_MISMATCH      the definition needs several samples inside one window (within-window gauge max / slope of
                        5 s points) and the view's interval at the window end is above 5 s; counters need <= 15 s.
                        Never resampled.
  INSUFFICIENT_HISTORY  a counter window with no sample at or before its start in the view (window 0 without the RC-4
                        pre-roll), a counter series first seen inside the window within one step of the metric coverage
                        start (incomplete history, not a birth), a within-window gauge before the interval is measurable, or a rolling feature before
                        its history has elapsed or whose span holds such a cell (never a value from a shortened span).
  CADENCE_MISMATCH      (also per cell) a sample the cell reads is off the view's step lattice (mismatched timestamps).
  STALE_SOURCE          the service has series of a required family by the window end, but the family misses its
                        expected sample at a window bound (latest sample at or before the end, or at or before the
                        start once the family exists, is a full interval old): a late or dropped scrape, never filled in;
                        or (freshness rule, when the view carries scrape_timestamp_seconds) the cell reads a STALE or
                        UNKNOWN instant of its service: a re-read older scrape, an ingestion lag of >= one step, a
                        scrape timestamp after the step, or no scrape timestamp at that instant.
  NON_FINITE            an undefined ratio (zero denominator) or a non-finite result.
  COUNTER_RESET         the research code returns empty because a counter of the service decreased inside the window
                        (pod restart); the increase is undefined, never read as zero.
  NO_SAMPLES_IN_WINDOW  the research code returns empty otherwise (e.g. the service has no such series): the same
                        emptiness the Day 9 table has, which the fitted pipelines handle.
"""
import bisect
import math
import os

from . import common
from . import brainview
from .brainview import CATALOGUE, SERIES

RESEARCH_CODE = os.path.join(common.MODEL_ROOT, 'research', 'datasets', 'day9-rich-v0077', 'code')
PINNED_PATH = os.path.join(RESEARCH_CODE, 'pinned', 'd9_local_dataset.py')
BUILDER_PATH = os.path.join(RESEARCH_CODE, '01_build_features.py')
PINNED_SHA = '6c65ffcdf0522baaa6a2bc1e85fc70b5a2cec6921918014c714228aca5609e71'   # = REVISION.json pinned_exporter_sha256
WINDOW_S = 15

_MODS = None


def research_modules():
    """(pinned, builder) modules, each imported only after its custody hash verifies."""
    global _MODS
    if _MODS is None:
        sha = common.verify_custody(PINNED_PATH)
        if sha != PINNED_SHA:
            raise common.TrustError('BUNDLE_TRUST_FAILED', 'pinned exporter sha %s != %s' % (sha, PINNED_SHA))
        common.verify_custody(BUILDER_PATH)
        prev = os.environ.get('D9_PINNED')
        os.environ['D9_PINNED'] = PINNED_PATH      # the builder loads the pinned exporter from this path at import
        try:
            ds = common.load_module('odys_models_d9_pinned', PINNED_PATH)
            bf = common.load_module('odys_models_d9_builder', BUILDER_PATH)
        finally:
            if prev is None:
                os.environ.pop('D9_PINNED', None)
            else:
                os.environ['D9_PINNED'] = prev
        if common.sha256_file(bf.PINNED) != PINNED_SHA:
            raise common.TrustError('BUNDLE_TRUST_FAILED', 'builder loaded a different pinned exporter')
        _MODS = (ds, bf)
    return _MODS


# base column -> (definition class, required series families)
#   COUNTER: increases of counters/histogram buckets between the samples at or before the window bounds
#   GAUGE_WITHIN: a statistic over the gauge samples inside the window (needs the 5 s scrape stream)
BASES = {
    'http_rps': ('COUNTER', ('http_requests_total',)),
    'http_error_ratio': ('COUNTER', ('http_requests_total',)),
    'ds_ops_rps': ('COUNTER', ('datastore_ops_total',)),
    'downstream_retry_rps': ('COUNTER', ('downstream_attempts_total', 'downstream_calls_total')),
    'queue_depth_max': ('GAUGE_WITHIN', ('queue_depth',)),
    'queue_depth_slope': ('GAUGE_WITHIN', ('queue_depth',)),
    'inflight_max': ('GAUGE_WITHIN', ('inflight_requests',)),
    'http_p95_causal_s': ('COUNTER', ('http_request_duration_seconds_bucket',)),
    'ds_p95_causal_s': ('COUNTER', ('datastore_duration_seconds_bucket',)),
    'downstream_p95_causal_s': ('COUNTER', ('downstream_duration_seconds_bucket',)),
    'http_latency_mean_s': ('COUNTER', ('http_request_duration_seconds_sum', 'http_request_duration_seconds_count')),
    'http_busy_concurrency': ('COUNTER', ('http_request_duration_seconds_sum',)),
    'http_p50_s': ('COUNTER', ('http_request_duration_seconds_bucket',)),
    'http_p99_s': ('COUNTER', ('http_request_duration_seconds_bucket',)),
    'ds_latency_mean_s': ('COUNTER', ('datastore_duration_seconds_sum', 'datastore_duration_seconds_count')),
    'ds_busy_concurrency': ('COUNTER', ('datastore_duration_seconds_sum',)),
    'downstream_retry_ratio': ('COUNTER', ('downstream_attempts_total', 'downstream_calls_total')),
    'queue_consume_rps': ('COUNTER', ('queue_consume_duration_seconds_count',)),
    'queue_handler_busy': ('COUNTER', ('queue_consume_duration_seconds_sum',)),
}
ROUTING = ('ds_ops_rps__missing', 'downstream_retry_rps__missing', 'queue_depth_max__missing')   # = odys_ml2b.arrays.ROUTING
# history the research rolling op needs before it can be non-empty (op_value: K / delta / change rules)
OP_MIN_W = {'delta_15s': 1, 'mean_60s': 3, 'std_60s': 3, 'max_60s': 3, 'min_60s': 3, 'slope_60s': 3,
            'mean_120s': 7, 'max_120s': 7, 'min_120s': 7, 'slope_120s': 7, 'ratio_60s_120s': 7, 'change_120s': 7,
            'accel_120s': 7}
OP_SPAN = {'delta_15s': 2, 'mean_60s': 4, 'std_60s': 4, 'max_60s': 4, 'min_60s': 4, 'slope_60s': 4}
STRUCTURAL = ('CADENCE_MISMATCH', 'NOT_IN_SOURCE')
BLOCKING_SPAN = STRUCTURAL + ('INSUFFICIENT_HISTORY', 'STALE_SOURCE')


def parse_name(name):
    """(kind, base, op) of a contract feature name."""
    if name in BASES:
        return 'BASE', name, None
    if name.endswith('__missing') and name[:-len('__missing')] in BASES:
        return 'MISSING_FLAG', name[:-len('__missing')], None
    base, sep, op = name.partition('__')
    if sep and base in BASES and op in OP_MIN_W:
        return 'ROLLING', base, op
    raise KeyError('feature %r is not derivable from a BrainView by this adapter' % name)


def structural_reason(view, base, w=None):
    """Reason a base column cannot be computed from this view at window w (default: the last window), or None.
    Causal: reads only view facts at or before the window end."""
    cls, fams = BASES[base]
    if w is None:
        w = max(view.n_windows - 1, 0)
    b = view.window(w)[1] / 1e9
    present = [view.family_present_by(f, b) for f in fams]
    if any(f not in SERIES and not p for f, p in zip(fams, present)) or (any(present) and not all(present)):
        return 'NOT_IN_SOURCE'
    iv = view.interval_w(w)
    if iv is None:
        return None
    if cls == 'GAUGE_WITHIN' and iv > 5.0 + 1e-6:
        return 'CADENCE_MISMATCH'
    if cls == 'COUNTER' and iv > WINDOW_S + 1e-6:
        return 'CADENCE_MISMATCH'
    return None


class Cell:
    __slots__ = ('value', 'reason', 'inputs')

    def __init__(self, value, reason, inputs):
        self.value, self.reason, self.inputs = value, reason, inputs

    def key(self):
        """What prefix invariance compares: the value and the reason (JSON pointers are positional, not compared)."""
        return (self.value, self.reason)

    def as_feature(self, name):
        return {'name': name, 'value': self.value, 'missing': self.value is None,
                'missing_reason': None if self.value is not None else self.reason, 'inputs': list(self.inputs) if self.value is not None else []}


class FeatureTable:
    """All base, flag and rolling cells of one view, computed once and shared by every stream."""

    def __init__(self, view, names):
        self.view = view
        ds, bf = research_modules()
        self.ds, self.bf = ds, bf
        self.names = list(dict.fromkeys(list(names) + list(ROUTING)))
        self.kinds = {n: parse_name(n) for n in self.names}
        bases = sorted({k[1] for k in self.kinds.values()})
        self.windows = list(range(view.n_windows))
        self.struct = [{b_: structural_reason(view, b_, w) for b_ in bases} for w in self.windows]
        self.structural = dict(self.struct[-1]) if self.struct else {b_: None for b_ in bases}
        x = {n: view.x.get(n, []) for n in set(ds.METRICS) | set(bf.EXTRA_METRICS) | set(bf.COUNTER_FAMILIES) | set(view.x)}
        self.x = x
        self._ptr_index = self._pointer_index()
        self._fam_times, self._fam_resets = self._family_times()
        self._svc_first_any = {}
        for (name, svc), lst in self._ptr_index.items():
            if lst:
                self._svc_first_any[svc] = min(self._svc_first_any.get(svc, math.inf), lst[0][0])
        self.observed_through = [view.latest_sample_at(view.window(w)[1] / 1e9) for w in self.windows]
        self.base = {}      # (svc, base) -> [Cell per window]
        self._compute_bases(bases)
        self.cells = {}     # (svc, name) -> [Cell per window]
        for svc in view.services:
            for n in self.names:
                self.cells[(svc, n)] = self._derive(svc, n)
        self.quality = {svc: [self._quality(svc, w) for w in self.windows] for svc in view.services}

    def born(self, svc, w):
        """The service has an HTTP sample at or before the end of window w (records are emitted only from then)."""
        return self.view.service_born_by(svc, self.view.window(w)[1] / 1e9)

    # ------------------------------------------------------------ inputs (JSON pointers of consulted series)
    def _pointer_index(self):
        idx = {}
        for name, series in self.view.x.items():
            for (lab, pts), p in zip(series, self.view.ptr[name]):
                idx.setdefault((name, lab.get('service')), []).append((pts[0][0], p, pts))
        for v in idx.values():
            v.sort(key=lambda e: (e[0], e[1]))
        return idx

    def _inputs(self, svc, families, b):
        out = []
        for f in families:
            for t0, p, _ in self._ptr_index.get((f, svc), []):
                if t0 > b:
                    break
                out.append(p)
        return tuple(out)

    def _family_times(self):
        """{(family, svc): sorted sample times} and {(family, svc): sorted times a series of it decreased}."""
        times, resets = {}, {}
        for (name, svc), lst in self._ptr_index.items():
            ts, rs = set(), []
            for _, _, pts in lst:
                prev = None
                for t, v in pts:
                    ts.add(t)
                    if prev is not None and v < prev:
                        rs.append(t)
                    prev = v
            times[(name, svc)] = sorted(ts)
            resets[(name, svc)] = sorted(rs)
        return times, resets

    def _stale(self, svc, fams, a, b, iv):
        """True when a required family of the service has series by b but misses its expected sample at a window
        bound: the latest sample at or before b (or, once the family exists by a, at or before a) is a full interval
        or more old. On a step grid the normal lag is a constant phase below one interval; one missed point is >= it."""
        if iv is None:
            return False
        for f in fams:
            ts = self._fam_times.get((f, svc))
            if not ts or ts[0] > b + 1e-9:
                continue
            i = bisect.bisect_right(ts, b + 1e-9)
            if b - ts[i - 1] >= iv - 1e-3:
                return True
            j = bisect.bisect_right(ts, a + 1e-9)
            if j and a - ts[j - 1] >= iv - 1e-3:
                return True
        return False

    def _read_instants(self, svc, fams, a, b, cls):
        """The step instants a cell reads: the family samples in (a, b] (gauges: [a, b]) and, for counters, the latest
        one at or before a (the increase baseline)."""
        out = set()
        for f in fams:
            ts = self._fam_times.get((f, svc), ())
            i, j = bisect.bisect_left(ts, a - 1e-9), bisect.bisect_right(ts, b + 1e-9)
            k = bisect.bisect_right(ts, a + 1e-9)
            out.update(ts[k:j] if cls == 'COUNTER' else ts[i:j])
            if cls == 'COUNTER' and k:
                out.add(ts[k - 1])
        return out

    def _unfresh(self, svc, fams, a, b, cls):
        """The freshness rule: the cell reads a STALE or UNKNOWN instant of its service."""
        return any(self.view.freshness(svc, t) != 'FRESH' for t in self._read_instants(svc, fams, a, b, cls))

    def _off_lattice(self, svc, fams, a, b):
        """A sample the cell reads (up to one step before a, through b) is off the view's step lattice."""
        for f in fams:
            off = self.view.off_lattice.get((f, svc))
            if off and bisect.bisect_right(off, b + 1e-9) > bisect.bisect_left(off, a - 15.0 - 1e-9):
                return True
        return False

    def _history_incomplete(self, svc, fams, a, b, iv):
        """Incomplete counter history: the service has no sample of any family at or before a (its first one lies in
        (a, b]) while the metric plane covered a. The window's increase then has no baseline: the research increase()
        would read every counter as starting at 0. A counter series new inside the window of a service that WAS
        observed before a is a series birth and keeps the research (training) semantics."""
        first = self._svc_first_any.get(svc)
        return first is not None and a < first <= b + 1e-9 and self.view.coverage_start_ns / 1e9 <= a + 1e-9

    def _reset_in(self, svc, fams, a, b):
        for f in fams:
            r = self._fam_resets.get((f, svc), ())
            if bisect.bisect_right(r, b + 1e-9) > bisect.bisect_right(r, a + 1e-9):
                return True
        return False

    # ------------------------------------------------------------ base columns through the research code
    def _compute_bases(self, bases):
        ds, bf, view = self.ds, self.bf, self.view
        idx, cache, resets = bf.by_service(self.x), {}, bf.reset_times(self.x)
        start = view.start_ns / 1e9
        for svc in view.services:
            cols = {b_: [] for b_ in bases}
            for w in self.windows:
                a, b = start + w * WINDOW_S, start + (w + 1) * WINDOW_S
                ref = ds.window_features(self.x, svc, a, b)
                rw = bf.raw_window(self.x, idx, cache, resets, svc, a, b)
                counters_ok = view.first_sample_s is not None and view.first_sample_s <= a
                iv = view.interval_w(w)
                fresh_known = view.has_scrape_ts_by(b)
                for base in bases:
                    v = ref[base] if base in ref else rw[base]
                    cls, fams = BASES[base]
                    reason = self.struct[w][base]
                    if reason is None and self._off_lattice(svc, fams, a, b):
                        reason = 'CADENCE_MISMATCH'
                    if reason is None and cls == 'COUNTER' and (not counters_ok or self._history_incomplete(svc, fams, a, b, iv)):
                        reason = 'INSUFFICIENT_HISTORY'
                    if reason is None and cls == 'GAUGE_WITHIN' and iv is None:
                        reason = 'INSUFFICIENT_HISTORY'
                    if reason is None and self._stale(svc, fams, a, b, iv):
                        reason = 'STALE_SOURCE'
                    if reason is None and fresh_known and self._unfresh(svc, fams, a, b, cls):
                        reason = 'STALE_SOURCE'
                    if reason is None and v is not None and not math.isfinite(v):
                        reason = 'NON_FINITE'
                    if reason is None and v is None:
                        reason = 'COUNTER_RESET' if cls == 'COUNTER' and self._reset_in(svc, fams, a, b) else 'NO_SAMPLES_IN_WINDOW'
                    value = None if reason else bf.parse(bf.fmt(v))   # the delivered '%.6g' cell
                    cols[base].append(Cell(value, reason, self._inputs(svc, fams, b) if value is not None else ()))
            for base in bases:
                self.base[(svc, base)] = cols[base]

    # ------------------------------------------------------------ flags and rolling features
    def _derive(self, svc, name):
        kind, base, op = self.kinds[name]
        col = self.base[(svc, base)]
        if kind == 'BASE':
            return col
        if kind == 'MISSING_FLAG':
            out = []
            fams = BASES[base][1]
            for w, c in enumerate(col):
                b = (self.view.start_ns / 1e9) + (w + 1) * WINDOW_S
                if name == 'queue_depth_max__missing' and self.struct[w][base] == 'CADENCE_MISMATCH':
                    # presence of a queue_depth sample in the window does not depend on the scrape interval
                    a = b - WINDOW_S
                    present = self.ds.gauge([s for s in self.x.get('queue_depth', []) if s[0].get('service') == svc], a, b, len)
                    out.append(Cell(0.0 if present else 1.0, None, self._inputs(svc, fams, b) or ('/metrics',)))
                elif c.reason in STRUCTURAL or c.reason in ('INSUFFICIENT_HISTORY', 'STALE_SOURCE'):
                    out.append(Cell(None, c.reason, ()))
                else:
                    # COUNTER_RESET, NO_SAMPLES_IN_WINDOW, NON_FINITE: the research cell is empty, its flag is 1
                    out.append(Cell(1.0 if c.value is None else 0.0, None, c.inputs or self._inputs(svc, fams, b) or ('/metrics',)))
            return out
        seq = [c.value for c in col]
        out = []
        for w in self.windows:
            sr = self.struct[w][base]
            if sr:
                out.append(Cell(None, sr, ()))
                continue
            span = col[max(0, w - OP_SPAN.get(op, 8) + 1):w + 1]
            if any(c.reason in BLOCKING_SPAN for c in span):
                # a span cell was never measured (structural, or before the view had history) or not fresh: a value
                # from the shortened span would differ silently from the research definition
                r = next(c.reason for c in span if c.reason in BLOCKING_SPAN)
                out.append(Cell(None, r, ()))
                continue
            v = self.bf.op_value(op, seq, w)
            if v is not None and math.isfinite(v):
                ins = sorted({p for c in span for p in c.inputs})
                out.append(Cell(self.bf.parse(self.bf.fmt(v)), None, tuple(ins)))
                continue
            observed = any(c.value is not None for c in span)
            if v is not None:
                reason = 'NON_FINITE'
            elif w < OP_MIN_W[op] or (observed and any(c.reason == 'INSUFFICIENT_HISTORY' for c in span)):
                reason = 'INSUFFICIENT_HISTORY'
            elif op == 'ratio_60s_120s' and self.bf.op_value('mean_60s', seq, w) is not None and self.bf.op_value('mean_120s', seq, w) == 0:
                reason = 'NON_FINITE'
            else:
                reason = 'NO_SAMPLES_IN_WINDOW'
            out.append(Cell(None, reason, ()))
        return out

    # ------------------------------------------------------------ data quality of one service window
    def _series_of(self, svc):
        if not hasattr(self, '_svc_series'):
            self._svc_series = {}
            for (name, s), lst in self._ptr_index.items():
                for t0, _, pts in lst:
                    ts = [t for t, _ in pts]
                    pref, g = [0.0], 0.0
                    for j in range(1, len(ts)):
                        g = max(g, ts[j] - ts[j - 1])
                        pref.append(g)
                    self._svc_series.setdefault(s, []).append((t0, ts, pref))
        return self._svc_series.get(svc, [])

    def _quality(self, svc, w):
        """sample_coverage: share of the service's series (born by the window end) with a sample inside the window;
        max_gap_s: largest gap between consecutive samples of those series up to the window end."""
        a_ns, b_ns = self.view.window(w)
        a, b = a_ns / 1e9, b_ns / 1e9
        born = covered = 0
        gap = 0.0
        for t0, ts, pref in self._series_of(svc):
            if t0 > b:
                continue
            born += 1
            i, j = bisect.bisect_right(ts, b), bisect.bisect_right(ts, a)
            covered += 1 if i > j else 0
            gap = max(gap, pref[i - 1])
        return {'sample_coverage': (covered / born) if born else 0.0, 'max_gap_s': round(gap, 3),
                'source_completeness': self.view.source_completeness if born else 'UNAVAILABLE'}

    def row(self, svc, names, w):
        return [self.cells[(svc, n)][w] for n in names]


def catalog(names, view=None):
    """Machine-readable account of every feature: research source, and what a 15 s BrainView does to it."""
    out = []
    for n in names:
        kind, base, op = parse_name(n)
        cls, fams = BASES[base]
        rec = {'name': n, 'kind': kind, 'base': base, 'op': op, 'base_class': cls, 'series_families': list(fams),
               'research_source': ('pinned d9_local_dataset.window_features' if base in ('http_rps', 'http_error_ratio', 'ds_ops_rps', 'downstream_retry_rps', 'queue_depth_max', 'queue_depth_slope', 'inflight_max')
                                   else '01_build_features.raw_window') + (' + 01_build_features.op_value(%r)' % op if op else '') + (' + __missing flag rule of 01_build_features.worker' if kind == 'MISSING_FLAG' else ''),
               'formula_status': 'REPRODUCED_EXACT_CODE (custody-verified research function called unchanged)'}
        not_in = [f for f in fams if f not in SERIES or f in brainview.RC_FAMILIES]
        if not_in:
            rec['at_15s'] = 'NOT_IN_SOURCE'
            rec['note'] = ('%s is emitted by the arena node but projected only by the release candidate (RC-1), not by the '
                           'frozen arena.brainview.v1 release the 15 s Factory views come from' % ', '.join(not_in))
        elif cls == 'GAUGE_WITHIN' and n != 'queue_depth_max__missing':
            rec['at_15s'] = 'CADENCE_MISMATCH'
            rec['note'] = 'within-window gauge statistic of 5 s scrapes; a 15 s view holds one sample per window'
        else:
            rec['at_15s'] = 'COMPUTABLE_DIFFERENT_SAMPLING'
            rec['note'] = ('same code on 15 s window-boundary samples; counter resets between 5 s scrapes are undetectable and '
                           'window 0 has no prior sample (INSUFFICIENT_HISTORY). Numeric equality with the 5 s-derived Day 9 '
                           'values holds only on 5 s sources (see parity/D9-FIXTURE-PARITY.json); at 15 s it is unverified')
            if n == 'queue_depth_max__missing':
                rec['note'] = 'presence of a queue_depth sample in the window; independent of the scrape interval'
        if view is not None:
            rec['this_view'] = structural_reason(view, base) or 'COMPUTABLE'
        out.append(rec)
    return out
