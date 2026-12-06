"""The stage's pinned Prometheus export, read independently (stdlib only).

Layout (export_prom_v2/v3.py): prometheus-export/SUMMARY.json {namespace, start, end, step_s}, one <metric>.json range-query result
per metric family ({"status": "success", "data": {"result": [{"metric": {labels}, "values": [[ts, "value"], ...]}]}}), and
SCRAPE-TIMESTAMPS.json (timestamp(up) per scrape target at the export steps).

Measurement semantics (the Q01 contract's, restated):
  * window = closed interval [a, b] of Unix seconds;
  * coverage(series, w): union of sample instants inside w, at least min_samples distinct instants, no gap (window edges included)
    longer than max_gap;
  * increase(counter, w) = last value at or before b - last value at or before a (0 when the series is born inside w); any decrease
    between samples in (a, b] is a reset: the increase is unknowable;
  * quantile: histogram_quantile over the summed bucket increases, linear inside the bucket, refused in +Inf;
  * gauge max / min over the samples inside w.
"""
import math
import os
import re

from . import gojson

INF = float('inf')


class Series(object):
    __slots__ = ('labels', 't', 'v')

    def __init__(self, labels, t, v):
        self.labels, self.t, self.v = labels, t, v


def _parse_value(s):
    """strconv.ParseFloat for a Prometheus sample string (None: not a finite number, sample dropped)."""
    # Go's ParseFloat refuses surrounding space and '_' digit separators (no base prefix); Python's float() accepts both.
    if not isinstance(s, str) or s != s.strip() or '_' in s:
        return None
    try:
        v = float(s)
    except ValueError:
        return None
    if math.isnan(v) or math.isinf(v):
        return None
    return v


def _query_series(doc):
    """The series of a decoded range-query document; None when the document is not a successful result of that shape."""
    if not isinstance(doc, dict) or gojson.lookup(doc, 'status') != 'success':
        return None
    data = gojson.lookup(doc, 'data')
    if data is None:
        return []
    if not isinstance(data, dict):
        return None
    result = gojson.lookup(data, 'result')
    if result is None:
        return []
    if not isinstance(result, list):
        return None
    out = []
    for r in result:
        if r is None:
            r = {}
        if not isinstance(r, dict):
            return None
        labels = gojson.lookup(r, 'metric')
        if labels is None:
            labels = {}
        if not isinstance(labels, dict) or any(not isinstance(x, str) for x in labels.values()):
            return None
        values = gojson.lookup(r, 'values')
        if values is None:
            values = []
        if not isinstance(values, list):
            return None
        pts = []
        for p in values:
            if p is None:
                p = []
            if not isinstance(p, list):
                return None
            pts.append((p + [None, None])[:2])
        out.append((labels, pts))
    return out


class Export(object):
    """SUMMARY.json plus the named metric files (a missing / unreadable metric file leaves that metric absent)."""

    def __init__(self, directory, names, read=None):
        self.dir = directory
        self.read = read or _read
        try:
            sm = gojson.whole_value(self.read(os.path.join(directory, 'SUMMARY.json')))
        except (OSError, gojson.DecodeError) as e:
            raise ExportError('prometheus export: %s' % e)
        try:
            ns = gojson.field(sm, 'namespace', 'str')
            start, end, step = (gojson.field(sm, k, 'float') for k in ('start', 'end', 'step_s'))
        except gojson.DecodeError as e:
            raise ExportError('prometheus export summary unusable (%s)' % e)
        if not ns or not (end > start) or not (step > 0):
            raise ExportError('prometheus export summary unusable')
        self.namespace, self.start, self.end, self.step = ns, start, end, step
        self.metrics = {}
        self.files = {}
        for n in names:
            path = os.path.join(directory, n + '.json')
            try:
                raw = self.read(path)
            except OSError:
                continue
            self.files[n + '.json'] = path
            try:
                doc = gojson.whole_value(raw)
            except gojson.DecodeError:
                continue
            res = _query_series(doc)
            if res is None:
                continue
            out = []
            for labels, pts in res:
                t, v = [], []
                for ts, vs in pts:
                    if not gojson.is_number(ts) or not isinstance(vs, str):
                        continue
                    x = _parse_value(vs)
                    if x is None:
                        continue
                    t.append(float(ts))
                    v.append(x)
                if t:
                    out.append(Series(labels, t, v))
            self.metrics[n] = out

    def sel(self, metric, selector=None):
        selector = selector or {}
        return [s for s in self.metrics.get(metric, []) if all(s.labels.get(k, '') == want for k, want in selector.items())]

    def non2xx_ratio(self, selector, w):
        ss = self.sel('http_requests_total', selector)
        total, ok, why = sum_increase(ss, w)
        if not ok:
            return 0.0, 'http_requests_total: ' + why
        if not (total > 0):
            return 0.0, 'http_requests_total: no request in the window'
        bad = [s for s in ss if not s.labels.get('status', '').startswith('2')]
        nb = 0.0
        if bad:
            v, ok, why = sum_increase(bad, w)
            if ok:
                nb = v
            elif why != 'no series':
                return 0.0, 'http_requests_total non-2xx: ' + why
        return nb / total, ''

    def rate(self, metric, selector, w):
        v, ok, why = sum_increase(self.sel(metric, selector), w)
        if not ok:
            return 0.0, metric + ': ' + why
        return v / (w[1] - w[0]), ''

    def quantile(self, q, metric, selector, w):
        by, why = bucket_increases(self.sel(metric, selector), w)
        if why:
            return 0.0, metric + ': ' + why
        if not by:
            return 0.0, metric + ': no series'
        les = sorted(by)
        if not math.isinf(les[-1]):
            return 0.0, metric + ': no +Inf bucket'
        total = by[les[-1]]
        if not (total > 0):
            return 0.0, metric + ': no observation in the window'
        rank = q * total
        lower, prev = 0.0, 0.0
        for le in les:
            c = by[le]
            if c >= rank:
                if math.isinf(le):
                    return 0.0, '%s: the %.2f quantile is in the +Inf bucket (not a measurement)' % (metric, q)
                v = le
                if c != prev:
                    v = lower + (le - lower) * (rank - prev) / (c - prev)
                if math.isnan(v) or math.isinf(v):
                    return 0.0, metric + ': the quantile is not a finite number'
                return v, ''
            lower, prev = le, c
        return 0.0, metric + ': inconsistent buckets'

    def gauge_max(self, metric, selector, w):
        vals = [s.v[i] for s in self.sel(metric, selector) for i, t in enumerate(s.t) if w[0] <= t <= w[1]]
        return (max(vals), True) if vals else (-INF, False)

    def gauge_min(self, metric, selector, w):
        vals = [s.v[i] for s in self.sel(metric, selector) for i, t in enumerate(s.t) if w[0] <= t <= w[1]]
        return (min(vals), True) if vals else (INF, False)

    def pods_of(self, service):
        r = target_pod_re(service)
        return [s for s in self.metrics.get('up', []) if r.match(s.labels.get('pod', ''))]

    def pods_reporting(self, service, w):
        return {s.labels.get('pod', '') for s in self.pods_of(service) if any(w[0] <= t <= w[1] for t in s.t)}


class ExportError(Exception):
    pass


def _read(path):
    with open(path, 'rb') as f:
        return f.read()


# Kubernetes pod-template-hash and generated-suffix alphabet: <service>-<6..10>-<5>.
_POD_ALPHABET = '[bcdfghjklmnpqrstvwxz2456789]'


def target_pod_re(service):
    return re.compile('^' + re.escape(service) + '-' + _POD_ALPHABET + '{6,10}-' + _POD_ALPHABET + '{5}$')


def coverage(ss, w, min_samples, max_gap):
    ts = sorted({t for s in ss for t in s.t if w[0] <= t <= w[1]})
    if not ts:
        return False, 'no sample in the window'
    if len(ts) < min_samples:
        return False, '%d sample instants < %d' % (len(ts), min_samples)
    gap = ts[0] - w[0]
    for i in range(1, len(ts)):
        gap = max(gap, ts[i] - ts[i - 1])
    gap = max(gap, w[1] - ts[-1])
    if gap > max_gap:
        return False, 'a %.1f s gap > %.1f s' % (gap, max_gap)
    return True, ''


def increase(s, w):
    """(increase, present, reset) of one counter series over w."""
    a, b = w
    v0 = v1 = None
    prev = None
    reset = False
    for t, v in zip(s.t, s.v):
        if t <= a:
            v0 = v
        if t <= b:
            if t > a and prev is not None and v < prev:
                reset = True
            v1 = v
            prev = v
    if v1 is None:
        return 0.0, False, False
    return v1 - (v0 if v0 is not None else 0.0), True, reset


def sum_increase(ss, w):
    total, present = 0.0, False
    for s in ss:
        inc, p, reset = increase(s, w)
        if reset:
            return 0.0, False, 'counter reset in %s' % _fmt_labels(s.labels)
        if p:
            total, present = total + inc, True
    if not present:
        return 0.0, False, 'no series'
    return total, True, ''


def _le_of(s):
    le = s.labels.get('le', '')
    if le == '+Inf':
        return INF
    return _parse_value(le)


def bucket_increases(ss, w):
    """{le: summed increase} of *_bucket series over w, or an error reason."""
    by = {}
    for s in ss:
        le = _le_of(s)
        if le is None:
            return None, 'bucket bound %r is not a finite number (or +Inf)' % s.labels.get('le', '')
        inc, present, reset = increase(s, w)
        if reset:
            return None, 'counter reset'
        if present:
            by[le] = by.get(le, 0.0) + inc
    return by, ''


def drain_bound(ss, w):
    """Upper bound of the highest finite bucket that received an observation over w (0 when none did)."""
    by, why = bucket_increases(ss, w)
    if why:
        return 0.0, ('counter reset in a duration histogram' if why == 'counter reset' else why)
    if not by:
        return 0.0, 'no duration histogram series'
    les = sorted(by)
    if not math.isinf(les[-1]):
        return 0.0, 'no +Inf bucket'
    total = by[les[-1]]
    if not (total > 0):
        return 0.0, ''
    for le in les:
        if by[le] >= total:
            if math.isinf(le):
                return 0.0, 'an observation lies beyond the last finite bucket (its duration has no bound)'
            return le, ''
    return 0.0, 'inconsistent buckets'


SCRAPE_TIMESTAMPS = 'SCRAPE-TIMESTAMPS.json'


def target_key(labels):
    return '%s|%s|%s' % (labels.get('job', ''), labels.get('instance', ''), labels.get('pod', ''))


def load_scrapes(stage_dir, read=None):
    """{target key: {step: real scrape instant}}; raises ExportError for an unusable file."""
    read = read or _read
    path = os.path.join(stage_dir, 'prometheus-export', SCRAPE_TIMESTAMPS)
    try:
        doc = gojson.whole_value(read(path))
    except (OSError, gojson.DecodeError) as e:
        raise ExportError(str(e))
    res = _query_series(doc)
    if res is None:
        raise ExportError('%s is not a successful query result' % SCRAPE_TIMESTAMPS)
    out = {}
    for labels, pts in res:
        k = target_key(labels)
        if k in out or (labels.get('instance', '') == '' and labels.get('pod', '') == ''):
            raise ExportError('%s: target %r is not unique or has no identity' % (SCRAPE_TIMESTAMPS, k))
        sc = {}
        for ts, vs in pts:
            x = _parse_value(vs) if isinstance(vs, str) else None
            if not gojson.is_number(ts) or x is None:
                raise ExportError('%s: malformed sample in %r' % (SCRAPE_TIMESTAMPS, k))
            sc[float(ts)] = x
        out[k] = sc
    if not out:
        raise ExportError('%s has no target' % SCRAPE_TIMESTAMPS)
    return out


def last_step_at_or_before(sc, t):
    steps = [s for s in sc if s <= t]
    return max(steps) if steps else -INF


def _fmt_labels(labels):
    return 'map[%s]' % ' '.join('%s:%s' % (k, labels[k]) for k in sorted(labels))
