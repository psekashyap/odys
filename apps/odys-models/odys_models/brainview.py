"""arena.brainview.v1 loader for the metric plane only (logs, traces and Kubernetes are dropped unread), with the
input leakage scan, causal cadence and freshness facts, and the grid checks.

Candidate shape (docs/odys-integration/CANDIDATE-VIEW-SHAPE-AND-FRESHNESS-RULE.md, RC-1..RC-4, fixed):
  GO_CATALOGUE = metricFamilies of the release candidate (odys/release-candidate-5s): the frozen arena-node catalogue
  plus downstream_attempts_total{service, call_slot, attempt} (RC-1) and the derived
  scrape_timestamp_seconds{service} (RC-2, value = unix seconds of the scrape a step point was evaluated from; one
  series per pod with the pod label dropped, so a service may have several). LABEL_RULES = its labelRules / vocab.go:
  call_slot c<n> or r<n> (RC-3), attempt in {first, retry} (anything else -> "other"). window.metrics_from (RC-4,
  optional): metric samples may lie in [metrics_from, end], metrics_from <= start, start - metrics_from <= 15 s. Tests
  check the catalogue against the Go source of both the frozen release and the candidate branch.
Any other series outside CATALOGUE is refused for every non-SYNTHETIC view (runner).

Every view-derived quantity a feature depends on is causal (reads only samples at or before the window end), so a
view truncated at T yields the same values for every window ending at or before T (prefix invariance, tested).

Freshness (the fixed rule): a scrape-timestamp point (t, s) is FRESH iff t - D < s <= t + 0.001 and s is strictly
greater than the previous point's s in that series (D = the view's metric step); otherwise STALE. A service at t is
FRESH iff it has at least one scrape-timestamp point at t and all are FRESH, STALE if any is stale, UNKNOWN if none.
Cadence: a sample off the view's step lattice (phase of the scrape-timestamp/metric step points) is a cadence mismatch.
"""
import bisect
import collections
import hashlib
import json
import math
import re

from . import common

SCHEMA = 'arena.brainview.v1'
TOP_KEYS = {'schema_version', 'window', 'completeness', 'logs', 'metrics', 'traces', 'kubernetes'}
GO_CATALOGUE = {
    'http_requests_total': (('service', 'endpoint', 'status'), False),
    'http_request_duration_seconds': (('service', 'endpoint'), True),
    'downstream_calls_total': (('service', 'call_slot', 'outcome'), False),
    'downstream_duration_seconds': (('service', 'call_slot'), True),
    'downstream_attempts_total': (('service', 'call_slot', 'attempt'), False),
    'queue_depth': (('service', 'queue_slot'), False),
    'queue_depth_known': (('service', 'queue_slot'), False),
    'queue_consume_duration_seconds': (('service', 'queue_slot'), True),
    'queue_poison_total': (('service', 'queue_slot', 'reason'), False),
    'queue_retry_total': (('service', 'queue_slot', 'reason'), False),
    'queue_dlq_publish_total': (('service', 'queue_slot', 'outcome'), False),
    'datastore_ops_total': (('service', 'datastore_slot', 'kind', 'op', 'outcome'), False),
    'datastore_duration_seconds': (('service', 'datastore_slot', 'kind', 'op'), True),
    'datastore_object_size_bytes': (('service', 'datastore_slot', 'kind', 'op'), True),
    'inflight_requests': (('service',), False),
    'shed_requests_total': (('service', 'endpoint'), False),
    'scrape_timestamp_seconds': (('service',), False),        # RC-2, derived (timestamp(inflight_requests))
}
RC_FAMILIES = ('downstream_attempts_total', 'scrape_timestamp_seconds')    # absent from the frozen release
EXTENSIONS = {}
CATALOGUE = dict(GO_CATALOGUE)
SCRAPE_TS = 'scrape_timestamp_seconds'
MAX_PREROLL_NS = 15_000_000_000

# label key -> ('pattern', regex) identity label (series dropped / refused when invalid) or ('closed', set) (unknown -> other)
OTHER = 'other'
LABEL_RULES = {
    'service': ('pattern', re.compile(r'^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$')),
    'endpoint': ('pattern', re.compile(r'^/[A-Za-z0-9._~/-]{0,127}$')),
    'status': ('pattern', re.compile(r'^[1-5][0-9]{2}$')),
    'call_slot': ('pattern', re.compile(r'^[cr][0-9]{1,4}$')),
    'queue_slot': ('pattern', re.compile(r'^q[0-9]{1,4}$')),
    'datastore_slot': ('pattern', re.compile(r'^d[0-9]{1,4}$')),
    'le': ('pattern', re.compile(r'^(\+Inf|[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?)$')),
    'kind': ('closed', frozenset(('postgres', 'redis', 'minio'))),
    'op': ('closed', frozenset(('query', 'insert', 'update', 'get', 'set'))),
    'outcome': ('closed', frozenset(('ok', 'timeout', 'cancelled', 'degraded', 'shed', 'error', 'success', 'failure', 'datastore_error'))),
    'reason': ('closed', frozenset(('invalid_event_id', 'event_id_message_id_mismatch', 'handler_error', 'handler_panic'))),
    'attempt': ('closed', frozenset(('first', 'retry'))),       # RC-1, telemetry/metrics.go downstreamAttempts
}


def project_label(key, value):
    """The Brain-safe value of one label (Go projectLabel), or None when the series must be dropped."""
    rule = LABEL_RULES.get(key)
    if rule is None or not isinstance(value, str) or value == '':
        return None
    kind, arg = rule
    if kind == 'closed':
        return value if value in arg else OTHER
    return value if arg.match(value) else None


def label_value_ok(key, value):
    """A projected label value as a BrainView may carry it (closed sets include `other`)."""
    rule = LABEL_RULES.get(key)
    if rule is None or not isinstance(value, str) or value == '':
        return False
    kind, arg = rule
    return (value in arg or value == OTHER) if kind == 'closed' else bool(arg.match(value))


def catalogue_series():
    """{series name: allowed label keys} (histograms as _bucket (+le), _sum, _count)."""
    out = {}
    for fam, (labels, hist) in CATALOGUE.items():
        if hist:
            out[fam + '_bucket'] = set(labels) | {'le'}
            out[fam + '_sum'] = set(labels)
            out[fam + '_count'] = set(labels)
        else:
            out[fam] = set(labels)
    return out


SERIES = catalogue_series()
# truth-like keys and column names: fault and arm assignments, labels, phases, families, splits and partitions (the Day 9
# dataset's label, episode-index and split files carry them; docs/DATASET.md)
TRUTH_KEY = re.compile(r'fault|inject|truth|label|scenario|family|ground|verdict|phase|^arm$|anomal|target|split|partition', re.I)
SCAN_METHOD = 'odys-models.metric-plane-scan.v4'
NESTED_PLANES = ('completeness', 'logs', 'traces', 'kubernetes')
# the one truth-like key name the BrainView schema itself emits in those planes (arena/internal/brainview PodStatus.phase:
# the Kubernetes pod phase, Running or Pending), by its position (key path, list indices dropped)
NESTED_ALLOWED = frozenset({('kubernetes', 'pods', 'phase')})
WINDOW_NS = 15_000_000_000


class View:
    """The metric plane of one BrainView. x = {series name: [(labels, [(t_s, v)])]} in the pinned exporter's format;
    ptr = parallel JSON pointers. `doc` may be given instead of reading `path`; `cutoff_ns` truncates the view at an
    observation cutoff (samples after it are dropped and the window ends there), which is how prefix invariance is
    tested: a view truncated at T must give the same features and scores for every window ending at or before T."""

    def __init__(self, path, episode_ref=None, doc=None, cutoff_ns=None):
        if doc is None:
            with open(path, 'rb') as fh:
                raw = fh.read()
            self.sha256 = hashlib.sha256(raw).hexdigest()
            try:
                doc = json.loads(raw)
            except ValueError:
                doc = raw.decode('utf-8', 'replace')       # not JSON: scan() names what it carries, then it is refused
            del raw
        else:
            self.sha256 = hashlib.sha256(json.dumps(doc, sort_keys=True).encode()).hexdigest()
        self.path = path
        self.scan_problems = scan(doc)
        if not (isinstance(doc, dict) and isinstance(doc.get('window'), dict) and 'start' in doc['window'] and 'end' in doc['window']):
            # not a metric plane at all (a table, a labels or splits file): refused before anything reads it
            raise common.TrustError('LEAKAGE_CHECK_FAILED', 'input %s is not an %s view: %s' % (
                path, SCHEMA, '; '.join(self.scan_problems[:5])))
        self.episode_ref = episode_ref
        self.start_ns = common.parse_ts_ns(doc['window']['start'])
        self.end_ns = common.parse_ts_ns(doc['window']['end'])
        mf = doc['window'].get('metrics_from')
        self.metrics_from_ns = common.parse_ts_ns(mf) if mf else None
        self.coverage_start_ns = self.metrics_from_ns if mf else self.start_ns   # first instant the metric plane covers
        if cutoff_ns is not None:
            self.end_ns = min(self.end_ns, cutoff_ns)
        comp = (doc.get('completeness') or {}).get('metrics') or {}
        self.metrics_completeness = comp.get('status', 'UNAVAILABLE')
        self.x, self.ptr = {}, {}
        self.scrape_ts = {}               # service -> [series [(t, scrape s)]] (RC-2)
        self.n_series = 0
        diffs = collections.Counter()     # (t of the later sample, gap) of consecutive samples of one series -> count
        times = set()
        fam_first, svc_first = {}, {}
        n_samples = 0
        for i, m in enumerate(doc.get('metrics') or []):
            name = m.get('name')
            labels = {k: v for k, v in m.items() if k not in ('name', 'samples')}
            pts, prev = [], None
            for s in m.get('samples') or []:
                try:
                    v = float(s['value'])
                except (TypeError, ValueError, KeyError):
                    continue
                if not math.isfinite(v):
                    continue
                tns = common.parse_ts_ns(s['at'])
                if cutoff_ns is not None and tns > cutoff_ns:
                    continue
                pts.append((tns / 1e9, v))
            if not pts:
                continue
            pts.sort()
            for j in range(1, len(pts)):
                diffs[(pts[j][0], round(pts[j][0] - pts[j - 1][0], 3))] += 1
            times.update(t for t, _ in pts)
            n_samples += len(pts)
            fam_first[name] = min(fam_first.get(name, math.inf), pts[0][0])
            if name == 'http_requests_total' and labels.get('service'):
                svc_first[labels['service']] = min(svc_first.get(labels['service'], math.inf), pts[0][0])
            if name == SCRAPE_TS:
                self.scrape_ts.setdefault(labels.get('service'), []).append(pts)
            self.x.setdefault(name, []).append((labels, pts))
            self.ptr.setdefault(name, []).append('/metrics/%d/samples' % i)
            self.n_series += 1
        del doc
        self.n_samples = n_samples
        self.times = sorted(times)
        self.fam_first = fam_first
        self.svc_first = svc_first
        self.services = sorted(svc_first)
        self.first_sample_s = self.times[0] if self.times else None
        self.n_windows = int((self.end_ns - self.start_ns) // WINDOW_NS)
        self._cadence(diffs)
        self.sample_interval_s = self.interval_at(self.end_ns / 1e9)
        self.grid = self._grid()
        self.off_catalogue = sorted(n for n in self.x if n not in SERIES)
        self._freshness()
        self._lattice()

    # ------------------------------------------------------------ causal view facts (samples at or before b only)
    def _cadence(self, diffs):
        """Running median of consecutive-sample gaps, evaluated at every window end: interval_at(b) reads only gaps
        whose later sample is at or before b."""
        diffs = sorted(diffs.items())
        ends = [(self.start_ns + (w + 1) * WINDOW_NS) / 1e9 for w in range(max(self.n_windows, 0))]
        cnt, n, j, self._iv = collections.Counter(), 0, 0, []
        for b in ends:
            while j < len(diffs) and diffs[j][0][0] <= b + 1e-9:
                cnt[diffs[j][0][1]] += diffs[j][1]
                n += diffs[j][1]
                j += 1
            self._iv.append(_median(cnt, n) if n else None)
        self._iv_ends = ends
        self._diffs_total = (cnt, n, diffs, j)

    def interval_at(self, b):
        """Median sample interval (s) of the view's samples at or before b, None before any series has two."""
        i = bisect.bisect_right(self._iv_ends, b + 1e-9) - 1
        if i >= 0 and abs(self._iv_ends[i] - b) < 1e-6:
            return self._iv[i]
        cnt, n, diffs, j = self._diffs_total
        c2 = collections.Counter()
        k = 0
        for (t, g), c in diffs:
            if t > b + 1e-9:
                break
            c2[g] += c
            k += c
        return _median(c2, k) if k else None

    def interval_w(self, w):
        return self._iv[w] if 0 <= w < len(self._iv) else None

    def family_present_by(self, name, b):
        return self.fam_first.get(name, math.inf) <= b + 1e-9

    def service_born_by(self, svc, b):
        return self.svc_first.get(svc, math.inf) <= b + 1e-9

    def latest_sample_at(self, b):
        """Latest sample time (s) at or before b in the whole view, or None."""
        i = bisect.bisect_right(self.times, b + 1e-9)
        return self.times[i - 1] if i else None

    # ------------------------------------------------------------ freshness (RC-2 rule) and the step lattice
    def _freshness(self):
        """{service: {t: 'FRESH' | 'STALE'}} over the service's scrape-timestamp step points; an instant with no point
        is UNKNOWN. D is the view's causal step at that instant."""
        self.fresh = {}
        for svc, series in self.scrape_ts.items():
            st = {}
            for pts in series:
                prev = None
                for t, s in pts:
                    d = self.step_at(t)
                    ok = d is not None and t - d < s <= t + 0.001 and (prev is None or s > prev)
                    prev = s if prev is None else max(prev, s)
                    if not ok or st.get(t) == 'STALE':
                        st[t] = 'STALE'
                    else:
                        st[t] = 'FRESH'
            self.fresh[svc] = st

    def step_at(self, t):
        """The view's metric step at instant t: the causal median interval at the end of the window holding t."""
        w = int((t * 1e9 - self.start_ns) // WINDOW_NS)
        if w < 0:
            w = 0
        if w >= len(self._iv):
            return self.sample_interval_s
        return self._iv[w]

    def freshness(self, svc, t):
        """FRESH, STALE or UNKNOWN of a service at step instant t (the rule)."""
        return self.fresh.get(svc, {}).get(t, 'UNKNOWN')

    def has_scrape_ts_by(self, b):
        return self.family_present_by(SCRAPE_TS, b)

    def _lattice(self):
        """Step lattice = the step and the most common (t mod step) phase of the samples up to the end of the first window
        whose step is measurable (ms resolution, causal); off_lattice[(name, service)] = sorted times of samples off it
        by more than 2 ms (a cadence mismatch, never resampled)."""
        self.off_lattice = {}
        self.lattice_phase_s = None
        e = next((w for w, v in enumerate(self._iv) if v), None)       # causal: fixed by the first measurable window
        if e is None:
            return
        iv = self._iv[e]
        b_e = (self.start_ns + (e + 1) * WINDOW_NS) / 1e9
        early = self.times[:bisect.bisect_right(self.times, b_e + 1e-9)]
        cnt = collections.Counter(round((t % iv) * 1000) % int(round(iv * 1000)) for t in early)
        if not cnt:
            return
        ph = cnt.most_common(1)[0][0] / 1000.0
        self.lattice_phase_s = ph
        for name, series in self.x.items():
            for lab, pts in series:
                bad = []
                for t, _ in pts:
                    d = (t - ph) % iv
                    if min(d, iv - d) > 0.002:
                        bad.append(t)
                if bad:
                    self.off_lattice.setdefault((name, lab.get('service')), []).extend(bad)
        for v in self.off_lattice.values():
            v.sort()

    def _grid(self):
        """Samples must sit at, or less than 1 s before, a multiple of the sample interval from the view start, so each
        belongs unambiguously to the window that ends at or after it (late = just after a grid point)."""
        iv = self.sample_interval_s
        late = off = 0
        if iv:
            st = self.start_ns / 1e9
            for ser in self.x.values():
                for _, pts in ser:
                    for t, _ in pts:
                        ph = (t - st) % iv
                        if 1e-6 < ph < 1.0 and ph < iv - 1.0:
                            late += 1
                        elif 1.0 <= ph < iv - 1.0:
                            off += 1
        return {'samples': self.n_samples, 'period_s': iv, 'late_after_grid_point': late, 'off_grid': off, 'aligned': bool(iv) and late == 0 and off == 0}

    def window(self, w):
        a_ns = self.start_ns + w * WINDOW_NS
        return a_ns, a_ns + WINDOW_NS

    def has_family(self, name):
        return bool(self.x.get(name))

    @property
    def source_completeness(self):
        return {'COMPLETE': 'COMPLETE', 'INCOMPLETE': 'PARTIAL', 'PARTIAL': 'PARTIAL'}.get(self.metrics_completeness, 'UNAVAILABLE')


def _median(cnt, n):
    """Median of a multiset given as a Counter with n elements (lower median for even n, as statistics.median_low)."""
    k, acc = (n - 1) // 2, 0
    for g in sorted(cnt):
        acc += cnt[g]
        if acc > k:
            return g
    return None


def _nested_truth_keys(node, where, keys):
    """Truth-like keys at any depth of a non-metric plane, except the schema's own (NESTED_ALLOWED)."""
    out = []
    if isinstance(node, dict):
        for k, v in node.items():
            if TRUTH_KEY.search(str(k)) and keys + (k,) not in NESTED_ALLOWED:
                out.append('%s: truth-like key %r' % (where, k))
            out += _nested_truth_keys(v, '%s/%s' % (where, k), keys + (k,))
    elif isinstance(node, list):
        for i, v in enumerate(node):
            out += _nested_truth_keys(v, '%s/%d' % (where, i), keys)
    return out


def scan(doc):
    """Problems that make a view unsafe or not a BrainView metric plane: unknown top-level keys, a non-catalogue
    label key or label value (patterns and closed sets of LABEL_RULES), or a truth-like key anywhere in the metric plane or
    at any depth of the completeness, logs, traces and kubernetes planes (but the pod phase the schema emits).
    An input that is text, not JSON (a CSV table), is never a view; its header's truth-like column names are named."""
    p = []
    if isinstance(doc, str):
        head = doc.split('\n', 1)[0]
        cols = [c.strip().strip('"') for c in re.split('[,\t;]', head)]
        bad = [c for c in cols if TRUTH_KEY.search(c)]
        return ['input is text, not a JSON view' + ('; truth-like columns %s' % bad[:8] if bad else '')]
    if not isinstance(doc, dict):
        return ['view is not a JSON object']
    if doc.get('schema_version') != SCHEMA:
        p.append('schema_version %r is not %s' % (doc.get('schema_version'), SCHEMA))
    extra = set(doc) - TOP_KEYS
    if extra:
        p.append('unexpected top-level keys %s' % sorted(extra)[:5])
    for k in doc:
        if TRUTH_KEY.search(k):
            p.append('truth-like top-level key %r' % k)
    win = doc.get('window') or {}
    if set(win) - {'start', 'end', 'metrics_from'}:
        p.append('unexpected window keys %s' % sorted(set(win) - {'start', 'end', 'metrics_from'}))
    lo_ns = None
    try:
        st_ns, en_ns = common.parse_ts_ns(win['start']), common.parse_ts_ns(win['end'])
        lo_ns = st_ns
        if win.get('metrics_from'):
            mf = common.parse_ts_ns(win['metrics_from'])
            if mf > st_ns or st_ns - mf > MAX_PREROLL_NS:
                p.append('window.metrics_from must be <= start and at most 15 s before it (RC-4)')
            lo_ns = mf
    except (KeyError, TypeError, ValueError):
        p.append('window start/end missing or unparsable')
    for plane in NESTED_PLANES:
        if plane in doc:
            p += _nested_truth_keys(doc[plane], '/' + plane, (plane,))
    for i, m in enumerate(doc.get('metrics') or []):
        name = m.get('name')
        keys = set(m) - {'name', 'samples'}
        if isinstance(name, str) and TRUTH_KEY.search(name):
            p.append('/metrics/%d: truth-like series name %r' % (i, name))
        if name not in SERIES:
            pass    # off-catalogue series: recorded in View.off_catalogue; refused for every non-SYNTHETIC view (runner)
        elif keys - SERIES[name]:
            p.append('/metrics/%d: label keys %s outside the catalogue' % (i, sorted(keys - SERIES[name])))
        else:
            bad = sorted(k for k in keys if not label_value_ok(k, m[k]))
            if bad:
                p.append('/metrics/%d: label values of %s outside the catalogue rules' % (i, bad))
            if name == 'downstream_attempts_total' and keys != SERIES[name]:
                p.append('/metrics/%d: downstream_attempts_total needs exactly the labels %s' % (i, sorted(SERIES[name])))
        for k in keys:
            if TRUTH_KEY.search(k):
                p.append('/metrics/%d: truth-like label key %r' % (i, k))
        for s in (m.get('samples') or [])[:1]:
            if set(s) - {'at', 'value'}:
                p.append('/metrics/%d/samples: unexpected sample keys' % i)
        if lo_ns is not None:
            for s in m.get('samples') or []:
                try:
                    t = common.parse_ts_ns(s['at'])
                except (KeyError, TypeError, ValueError):
                    p.append('/metrics/%d/samples: unparsable sample time' % i)
                    break
                if t < lo_ns or t > en_ns:
                    p.append('/metrics/%d/samples: a sample lies outside [%s, end]' % (i, 'metrics_from' if win.get('metrics_from') else 'start'))
                    break
        if len(p) > 20:
            break
    return p
