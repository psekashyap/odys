"""Ingest an arena.brainview.v1 view (hash-verified), index it, and derive causal per-bucket signals and detections.

Causality: every accessor takes a cutoff t and uses only data observable at or before t:
  metric samples with at <= t, spans with end <= t, logs with at <= t, Kubernetes events with at <= t,
  pod/deployment snapshots with observed_at <= t. window.end is used only as the default cutoff.
"""
import bisect
import collections
import json
import os
import statistics

from . import guard
from .common import Refused, contracts, sha256_bytes, ts

SCHEMA = 'arena.brainview.v1'
TOP_KEYS = {'schema_version', 'window', 'completeness', 'logs', 'metrics', 'traces', 'kubernetes'}
# keys that would mean evaluator truth leaked into the Brain view (refuse the view if any is present)
FORBIDDEN_KEYS = frozenset(('fault_id', 'fault', 'faults', 'actuator_id', 'actuation', 'provider_ref', 'provider_kind',
                            'applied_at', 'removed_at', 'cleared_at', 'recovery_mode', 'recovery_intent', 'truth',
                            'truth_seal', 'label', 'labels_truth', 'verdict', 'disposition', 'fault_manifestation',
                            'injection', 'bad_variant', 'restore_on_recover', 'scenario', 'family'))

# ---- detection parameters: fixed for every view, documented, never tuned per episode
BUCKET_S = 15.0           # the arena scrape interval of the sealed views
BASELINE_S = 120.0        # the view's own first 120 s are its healthy reference
CONFIRM = 2               # consecutive anomalous buckets confirm a metric signal
# evidence grading (Signal.grade): a sustained-exceedance rule over the post-onset points, never the most extreme one
SUSTAIN_FRACTION = 0.5    # STRONG: at least half of the signal's points since its onset are outside the band
SUSTAIN_K = 2             # WEAK: at least 2 anomalous points in the range (one isolated point is not evidence)
MIN_BASELINE_POINTS = 3
# latency: a point is anomalous at >= LAT_RATIO x its baseline mean, above the 3-sigma band and >= LAT_MIN_RISE_S above the
# mean (CONFIRM = 2 consecutive confirm). A moderate shift (>= LAT_MOD_RATIO x the mean, same band and floor) confirms only
# when SUSTAIN_CONFIRM consecutive points exceed it: a sustained +50 % mean latency is an operator-visible degradation (the
# 2x rule alone missed a +100 ms fault seen as +80 % by the callers of a low-rate service in the live cycle), and requiring it
# to persist 60 s keeps a bimodal series' short excursions (seen at 1.5-1.9x in healthy windows) from confirming
LAT_RATIO = 2.0
LAT_MIN_RISE_S = 0.010
LAT_MOD_RATIO = 1.5
SUSTAIN_CONFIRM = 4
MIN_HTTP = 5              # requests per bucket for an HTTP ratio/latency point
MIN_DEP = 3               # operations per bucket for a datastore/downstream/queue point
CHANGE_LOOKBACK_S = 180.0
CRASH_REASONS = ('BackOff', 'Failed', 'OOMKilling', 'Killing')   # strong: open an incident
WEAK_POD_REASONS = ('Unhealthy',)  # probe warnings: weak evidence only, never a trigger
ROLLOUT_REASON = 'ScalingReplicaSet'
WORLD_PREFIXES = ('svc-', 'ds-', 'mq-')
_NEVER = float('inf')     # the time of an item a cutoff prefix withholds

RATE_KINDS = ('http_err', 'ds_err', 'dn_err')
LAT_KINDS = ('http_lat', 'ds_lat', 'dn_lat', 'q_lat')
SIGNAL_TEXT = {'http_err': 'HTTP 5xx ratio', 'http_lat': 'HTTP mean latency (s)', 'http_rate': 'HTTP request rate (req/s)',
               'ds_err': 'datastore failure ratio', 'ds_lat': 'datastore mean latency (s)',
               'dn_err': 'downstream-call failure ratio', 'dn_lat': 'downstream-call mean latency (s)',
               'q_lat': 'queue consume mean duration (s)', 'q_depth': 'queue depth', 'inflight': 'in-flight requests'}
_LAT_BASE = {'http_request_duration_seconds': 'http_lat', 'datastore_duration_seconds': 'ds_lat',
             'downstream_duration_seconds': 'dn_lat', 'queue_consume_duration_seconds': 'q_lat'}


def workload_of(kind, name):
    if kind == 'Deployment':
        return name
    if kind == 'ReplicaSet':
        return name.rsplit('-', 1)[0]
    if kind == 'Pod':
        return name.rsplit('-', 2)[0]
    return None


def _rollout_until(r, t):
    """A rollout as observable at cutoff t: None when it began (or, without a start, finished) after t; its end
    withheld while it was still rolling out at t."""
    if r is None:
        return None
    at = r.get('start') or r.get('end')
    if not at or ts(at) > t:
        return None
    if r.get('end') and ts(r['end']) > t:
        return {k: v for k, v in r.items() if k != 'end'}
    return r


def leakage_problems(raw):
    """Structural pre-decision check (truth-free): schema, top-level keys and forbidden keys anywhere."""
    if not isinstance(raw, dict) or raw.get('schema_version') != SCHEMA:
        return ['schema_version is not %s' % SCHEMA]
    p = []
    if set(raw) != TOP_KEYS:
        p.append('top-level keys differ from %s: %s' % (SCHEMA, sorted(raw)))
    # ODYS's own telemetry (odys_* families, scrape job odys-self) is never Brain input: the projector keeps only the
    # world's scrape job (arena/internal/brainview WorldScrapeJob); a view that still carries an odys_* series is refused.
    own = sorted({m.get('name') for m in raw.get('metrics') or [] if isinstance(m, dict)
                  and str(m.get('name', '')).startswith('odys_')})
    if own:
        p.append('ODYS self-telemetry series in the view: %s' % own[:5])
    stack = [raw]
    while stack:
        x = stack.pop()
        if isinstance(x, dict):
            bad = FORBIDDEN_KEYS.intersection(x)
            if bad:
                p.append('forbidden key(s) %s' % sorted(bad))
                if len(p) > 20:
                    break
            stack.extend(v for v in x.values() if isinstance(v, (dict, list)))
        elif isinstance(x, list):
            stack.extend(v for v in x if isinstance(v, (dict, list)))
    return sorted(set(p))


def load_index(path):
    idx = json.loads(guard.read_input(path, 'index'))
    if not isinstance(idx, dict) or not isinstance(idx.get('episodes'), list):
        raise Refused('%s is not a BRAIN-INDEX' % path)
    return idx


def load_view(path, expected_sha256=None, index_path=None):
    """(View, provenance). Refuses on a hash mismatch, a non-brainview file or a leaked key.

    The expected hash is the given one, else the BRAIN-INDEX.json entry for this file (the given index, or one next to
    the file). Without either, the view is used with verification UNVERIFIED (recorded in the provenance).
    """
    raw_bytes = guard.read_input(path, 'brainview')
    sha = sha256_bytes(raw_bytes)
    prov = {'path': os.path.realpath(path), 'brainview_sha256': sha, 'expected_sha256': None, 'verification': None,
            'episode_id': None}
    if index_path is None:
        cand = os.path.join(os.path.dirname(os.path.realpath(path)), 'BRAIN-INDEX.json')
        index_path = cand if os.path.isfile(cand) else None
    entry = None
    if index_path:
        idx = load_index(index_path)
        name = os.path.basename(path)
        entry = next((e for e in idx['episodes'] if e.get('file') == name), None)
        if entry is None and expected_sha256 is None:
            raise Refused('%s is not listed in %s' % (name, index_path))
    if expected_sha256 is not None:
        prov.update(expected_sha256=expected_sha256, verification='GIVEN_HASH')
    elif entry is not None:
        prov.update(expected_sha256=entry['brainview_sha256'], verification='BRAIN-INDEX', episode_id=entry['episode_id'])
    if prov['expected_sha256'] is not None and prov['expected_sha256'] != sha:
        raise Refused('brainview sha256 %s does not match the expected %s' % (sha, prov['expected_sha256']))
    if prov['expected_sha256'] is None:
        prov['verification'] = 'UNVERIFIED_NO_EXPECTED_HASH'
    raw = json.loads(raw_bytes)
    del raw_bytes
    leaks = leakage_problems(raw)
    if leaks:
        raise Refused('brainview failed the leakage precheck: %s' % leaks[:5])
    view = View(raw, sha)
    shape = window_problems(view)
    if shape:
        raise Refused('brainview metric samples violate its window: %s' % shape[:3])
    return view, prov


def window_problems(view):
    """Candidate shape RC-4: metric samples never follow window.end; they may precede window.start only when
    window.metrics_from is present, and then never precede it."""
    w = view.raw['window']
    lo = ts(w['metrics_from']) if w.get('metrics_from') else view.t0
    p = []
    if lo > view.t0 + 1e-6:
        p.append('window.metrics_from is after window.start')
    for i, _, _, pts in view.series:
        if pts and pts[-1][0] > view.t_end + 1e-6:
            p.append('/metrics/%d has a sample after window.end' % i)
        if pts and pts[0][0] < lo - 1e-6:
            p.append('/metrics/%d has a sample before %s' % (i, 'window.metrics_from' if w.get('metrics_from')
                                                             else 'window.start (no window.metrics_from)'))
    return p


def load_scores(directory):
    """Score records offered in a directory: (records, notes). Every file that claims odys.model.score.v1 is offered
    as is, valid or not: contracts.select_scores (the score gate) decides at each cutoff, and every record it refuses
    is listed in the decision's inputs.rejected_scores. Other files are skipped, with a note."""
    files, notes = guard.list_dir(directory, 'score')
    out = []
    for p in files:
        try:
            rec = json.loads(guard.read_input(p, 'score'))
        except (ValueError, OSError) as e:
            notes.append('%s: unreadable (%s)' % (p, e))
            continue
        if not isinstance(rec, dict) or rec.get('schema') != 'odys.model.score.v1':
            notes.append('%s: not an odys.model.score.v1 record, not offered' % p)
            continue
        out.append(rec)
    out.sort(key=lambda r: contracts.sha256_obj(r))
    return out, notes


class View:
    """An indexed Brain-safe view. Indices into the original lists are kept so JSON pointers resolve in the view."""

    def __init__(self, raw, sha):
        self.raw, self.sha = raw, sha
        self.t0, self.t_end = ts(raw['window']['start']), ts(raw['window']['end'])
        self.series = []
        self.sample_pos = []   # per series: [(time, index in its samples list)], time order
        for i, m in enumerate(raw.get('metrics', [])):
            labels = {k: v for k, v in m.items() if k not in ('samples', 'name')}
            smp = m.get('samples', [])
            pts = sorted((ts(s['at']), float(s['value'])) for s in smp if s is not None)
            self.series.append((i, m['name'], labels, pts))
            self.sample_pos.append(sorted((ts(s['at']), k) for k, s in enumerate(smp) if s is not None))
        # A None list item is data withheld by a cutoff prefix (View.prefix): it keeps the positions (and so the JSON
        # pointers) of the other items and is unobservable (time +inf, in no index).
        traces = raw.get('traces', [])
        self.span_start = [ts(s['start']) if s is not None else _NEVER for s in traces]
        self.span_end = [ts(s['end']) if s is not None else _NEVER for s in traces]
        self.span_idx = {s['span_id']: i for i, s in enumerate(traces) if s is not None}
        self.children = collections.defaultdict(list)
        self.spans_by_service = collections.defaultdict(list)
        for i, s in enumerate(traces):
            if s is None:
                continue
            if s.get('parent_span_id'):
                self.children[s['parent_span_id']].append(i)
            self.spans_by_service[s.get('service')].append(i)
        logs = raw.get('logs', [])
        self.log_at = [ts(x['at']) if x is not None else _NEVER for x in logs]
        self.logs_by_service = collections.defaultdict(list)
        for i, x in enumerate(logs):
            if x is not None:
                self.logs_by_service[x.get('service')].append(i)
        k8s = raw.get('kubernetes', {}) or {}
        self.events = [(i, ts(e['at']), e) for i, e in enumerate(k8s.get('events', [])) if e is not None]
        self.pods = [(i, ts(p['observed_at']), p) for i, p in enumerate(k8s.get('pods', [])) if p is not None]
        self.deployments = [(i, ts(d['observed_at']), d) for i, d in enumerate(k8s.get('deployments', []))
                            if d is not None]
        # kubernetes.rollouts: one change of revision to a different image (workload, revision, opaque image_id, start,
        # end). None when the view carries no rollout list (older views): rollouts are then read from events only.
        self.has_rollouts = isinstance(k8s.get('rollouts'), list)
        self.rollouts = [(i, ts(r.get('start') or r['end']), r) for i, r in enumerate(k8s.get('rollouts') or [])
                         if r is not None and (r.get('start') or r.get('end'))]
        self.cutoff = None   # set on a prefix view: nothing after it is present
        self._sig_cache = {}
        self._freshness()

    # ------------------------------------------------------------------ causal prefix (enforced, not trusted)
    def prefix(self, t):
        """A View holding only what was observable at or before t, under the same sealed-view hash and window.

        Metric samples with at > t, spans with
        end > t, logs with at > t, Kubernetes events with at > t and pod/deployment snapshots with observed_at > t are
        replaced by None (positions, hence /metrics/N/samples/K, /traces/N, /logs/N, /kubernetes/*/N pointers, are
        unchanged). Decisions on
        the prefix therefore cannot read later data, whatever the accessors do."""
        raw = self.raw
        out = {k: v for k, v in raw.items() if k not in ('metrics', 'traces', 'logs', 'kubernetes')}
        out['metrics'] = []
        for (_, _, _, pts), m in zip(self.series, raw.get('metrics', [])):
            if pts and pts[-1][0] <= t:
                out['metrics'].append(m)
            else:
                out['metrics'].append(dict(m, samples=[x if x is not None and ts(x['at']) <= t else None
                                                       for x in m.get('samples', [])]))
        out['traces'] = [s if e <= t else None for s, e in zip(raw.get('traces', []), self.span_end)]
        out['logs'] = [x if a <= t else None for x, a in zip(raw.get('logs', []), self.log_at)]
        k8s = raw.get('kubernetes', {}) or {}
        kout = {k: v for k, v in k8s.items() if k not in ('events', 'pods', 'deployments', 'rollouts')}
        for name, field in (('events', 'at'), ('pods', 'observed_at'), ('deployments', 'observed_at')):
            if name in k8s:
                kout[name] = [x if x is not None and ts(x[field]) <= t else None for x in k8s[name]]
        if 'rollouts' in k8s:
            kout['rollouts'] = [_rollout_until(x, t) for x in k8s['rollouts'] or []]
        out['kubernetes'] = kout
        v = View(out, self.sha)
        v.cutoff = t
        return v

    def sample_ptr(self, i, t):
        """JSON pointer to the last sample of metric series i observed at or before t (the series if none)."""
        pos = self.sample_pos[i]
        j = bisect.bisect_right(pos, (t + 1e-9, float('inf'))) - 1
        return '/metrics/%d/samples/%d' % (i, pos[j][1]) if j >= 0 else '/metrics/%d' % i

    def event_ptr(self, t):
        """JSON pointer to the last Kubernetes event observed at or before t (the event list if none): the anchor of
        an absence claim ("no such event up to the cutoff")."""
        evs = self.events_until(t)
        if not evs:
            return '/kubernetes/events'
        return '/kubernetes/events/%d' % max(evs, key=lambda x: (x[1], x[0]))[0]

    def sample_instants(self):
        """[(epoch, RFC 3339 string)] of every distinct metric sample instant inside [window.start, window.end], in
        time order. Pre-roll samples (RC-4, before window.start) are observed history, not observation instants: no
        detection or reassessment cutoff lies before window.start."""
        seen = {}
        for m in self.raw.get('metrics', []):
            for x in m.get('samples', []):
                if x is not None:
                    seen.setdefault(x['at'], None)
        return sorted(((t, a) for t, a in ((ts(a), a) for a in seen) if self.t0 - 1e-9 <= t <= self.t_end + 1e-9),
                      key=lambda p: (p[0], p[1]))

    # ------------------------------------------------------------------ freshness (RC-2, evidence quality only)
    def _freshness(self):
        """Per (service, step instant) FRESH / STALE from the scrape_timestamp_seconds family, per the candidate
        freshness rule: a point at t with value s is FRESH iff t - step < s <= t + 0.001 and s exceeds the previous
        point's s in its series; a service instant is STALE if any of its points there is STALE, FRESH if all are,
        UNKNOWN if it has none. step = the median spacing of the family's points (observed at or before the view's
        data, so a prefix computes it from its own history). Without the family the view has no freshness record
        (self.fresh is None) and nothing below changes."""
        fam = [(lab.get('service'), pts) for _, n, lab, pts in self.series if n == 'scrape_timestamp_seconds']
        self.fresh = None
        self._stale_buckets = {}
        if not fam:
            return
        gaps = sorted(b[0] - a[0] for _, pts in fam for a, b in zip(pts, pts[1:]) if b[0] > a[0])
        step = gaps[len(gaps) // 2] if gaps else BUCKET_S
        self.fresh_step = step
        st = {}
        for svc, pts in fam:
            prev = None
            for t, s in pts:
                ok = t - step < s <= t + 0.001 and (prev is None or s > prev)
                prev = s
                k = (svc, t)
                st[k] = 'STALE' if (not ok or st.get(k) == 'STALE') else 'FRESH'
        self.fresh = st
        for (svc, t), v in st.items():
            if v == 'STALE':
                self._stale_buckets.setdefault(svc, set()).add(self.bucket(t))

    def freshness(self, service, t):
        """FRESH, STALE or UNKNOWN for a service at step instant t; None when the view has no freshness record."""
        if self.fresh is None:
            return None
        return self.fresh.get((service, t), 'UNKNOWN')

    def stale_buckets(self, service, t):
        """Buckets up to t holding a STALE instant of the service (a stale point is never an anomaly)."""
        lb = self.bucket(t)
        return frozenset(b for b in self._stale_buckets.get(service, ()) if b <= lb)

    def pointer_freshness(self, pointer):
        """(service, sample time, FRESH | STALE | UNKNOWN) of a cited metric sample; None unless the view records
        freshness and the pointer names one sample of a service's series."""
        if self.fresh is None or not pointer.startswith('/metrics/'):
            return None
        p = pointer.split('/')
        if len(p) != 5 or p[3] != 'samples':
            return None
        m = self.raw['metrics'][int(p[2])]
        x = m['samples'][int(p[4])]
        svc = m.get('service')
        if x is None or not svc:
            return None
        return svc, x['at'], self.freshness(svc, ts(x['at']))

    def pointer_quality(self, pointer):
        """Evidence-quality note for a cited metric sample (empty unless the view records freshness and the cited
        instant of its service is STALE or UNKNOWN)."""
        f = self.pointer_freshness(pointer)
        if f is None or f[2] == 'FRESH':
            return ''
        return ' [evidence quality: %s scrape freshness at %s is %s]' % f

    def latest_freshness(self, service, t):
        """(instant, FRESH | STALE) of the service's newest scrape-freshness point at or before t; None when the view
        records no freshness or none for the service by t."""
        if self.fresh is None:
            return None
        pts = [(y, v) for (sv, y), v in self.fresh.items() if sv == service and y <= t + 1e-9]
        return max(pts) if pts else None

    def rollouts_until(self, t):
        """[(index, instant, rollout)] of kubernetes.rollouts whose instant (start, else end) is at or before t."""
        return [(i, at, r) for i, at, r in self.rollouts if at <= t + 1e-9]

    # ------------------------------------------------------------------ causal accessors
    def spans(self, service, lo, hi):
        """Indices of the service's spans that ended in (lo, hi]."""
        return [i for i in self.spans_by_service.get(service, ()) if lo < self.span_end[i] <= hi]

    def logs(self, service, lo, hi):
        return [i for i in self.logs_by_service.get(service, ()) if lo < self.log_at[i] <= hi]

    # ------------------------------------------------------------------ B1 / B2 (candidate, 2026-11-18)
    def stream_covered(self, stream, t, lo=None):
        """B1 (candidate): True iff an EXPLICIT completeness.<stream>.covered interval spans [lo, t] (lo defaults to
        window.start): covered.start <= lo and covered.end >= t. Only the interval is read, against [lo, t]; a status
        without an interval is a whole-window summary, not causal at a cutoff, so it is never coverage (identically at
        every cutoff); no record: not covered. Absence on an uncovered stream is UNOBSERVED, never evidence."""
        c = (self.raw.get('completeness') or {}).get(stream)
        cov = c.get('covered') if isinstance(c, dict) else None
        if not (isinstance(cov, dict) and isinstance(cov.get('start'), str) and isinstance(cov.get('end'), str)):
            return False
        lo = self.t0 if lo is None else lo
        return ts(cov['start']) <= lo + 1e-6 and ts(cov['end']) >= t - 1e-6

    def fresh_window(self, sig, t):
        """B2: (value, info) of a rate or latency signal over its freshest FULLY OBSERVED BUCKET_S window (a, b] at or
        before cutoff t: b = the latest sample of the signal's primary series at or before t (and less than BUCKET_S
        before t), a = b - BUCKET_S; every contributing series must have samples at both a and b, and when the view
        records scrape freshness the service must be FRESH at a and at b. Only samples at or before t are read. (None, reason) when no such window exists or its volume is below the point minimum."""
        if sig.kind not in RATE_KINDS and sig.kind not in LAT_KINDS:
            return None, {'reason': 'KIND_NOT_WINDOWED'}
        prim = [a for a, _ in self.series[sig.primary][3] if a <= t + 1e-9]
        if not prim or t - prim[-1] >= BUCKET_S - 1e-6:
            return None, {'reason': 'NO_FRESH_SAMPLE'}
        b = prim[-1]
        a = b - BUCKET_S
        if self.fresh is not None and any(next((v for (sv, y), v in self.fresh.items() if sv == sig.service and
                                                abs(y - x) < 1e-3), 'UNKNOWN') != 'FRESH' for x in (a, b)):
            return None, {'reason': 'NOT_FRESH', 'from': a, 'to': b}      # the view's own STALE/UNKNOWN scrape record
        num = den = 0.0
        for i in sig.pointers:
            _, name, lab, pts = self.series[i]
            inw = [(x, v) for x, v in pts if a - 1e-3 <= x <= b + 1e-3 and x <= t + 1e-9]
            if not inw or abs(inw[0][0] - a) > 1e-3 or abs(inw[-1][0] - b) > 1e-3:
                return None, {'reason': 'NOT_FULLY_OBSERVED', 'from': a, 'to': b}
            d = sum((y - x) if y >= x else y for (_, x), (_, y) in zip(inw, inw[1:]))
            if sig.kind in LAT_KINDS:
                if name.endswith('_sum'):
                    num += d
                else:
                    den += d
            else:
                bad = str(lab.get('status', '')).startswith('5') if name == 'http_requests_total' else \
                    lab.get('outcome') not in ('ok', 'success')
                num += d if bad else 0.0
                den += d
        mn = MIN_HTTP if sig.kind.startswith('http') else MIN_DEP
        if den < mn:
            return None, {'reason': 'INSUFFICIENT_VOLUME', 'from': a, 'to': b}
        return num / den, {'reason': 'FULLY_OBSERVED', 'from': a, 'to': b, 'volume': den}

    def events_until(self, t):
        return [(i, at, e) for i, at, e in self.events if at <= t]

    def pods_until(self, t):
        return [(i, at, p) for i, at, p in self.pods if at <= t]

    def deployments_until(self, t):
        return [(i, at, d) for i, at, d in self.deployments if at <= t]

    def bucket(self, at):
        return int(round((at - self.t0) / BUCKET_S))

    def _bucket_open(self, i, b, t):
        """True when bucket b can still receive a sample of metric series i after cutoff t: the series' next sample
        (its median sample spacing, observed at or before t, after t) would still fall before the bucket's end. Never
        true when the series is sampled once per bucket (a 15 s view)."""
        pts = self.series[i][3]
        gaps = sorted(y[0] - x[0] for x, y in zip(pts, pts[1:]) if y[0] <= t and y[0] > x[0])
        step = gaps[len(gaps) // 2] if gaps else BUCKET_S
        return t + step < self.t0 + BUCKET_S * (b + 0.5) - 1e-6

    def bucket_time(self, b):
        return self.t0 + b * BUCKET_S

    @property
    def baseline_last_bucket(self):
        return int(BASELINE_S // BUCKET_S)

    # ------------------------------------------------------------------ signals
    def signals(self, t):
        """{key: Signal} from metric samples at or before t. key = (kind, service, *dependency).

        Bucketing rules (cadence-independent; identical on a 15 s view, which has one sample per series per bucket):
          counter  the increase between consecutive samples of a series is assigned to the bucket of the later
                   sample and summed per bucket (the bucket's total increase); a decrease is a reset (the new value
                   is the increase). Rates divide the bucket total by the bucket length (15 s); a cutoff bucket
                   that can still receive samples (finer cadence than 15 s) divides by the time its observed
                   increases cover (BRAIN-P1 W1).
          gauge    (queue_depth, inflight_requests) per series the LAST sample in the bucket, i.e. its instant value
                   at the bucket's latest observed time, then summed across the series of one key (replicas).
          pre-roll samples before window.start (RC-4) are never put in a bucket: a counter's last pre-roll sample is
                   only the reference for the increase into its first in-window sample; gauge pre-roll samples are
                   not used."""
        if t in self._sig_cache:
            return self._sig_cache[t]
        w0 = self.t0 - 1e-9
        bt = [(i, n, lab, [(self.bucket(a), v) for a, v in pts if w0 <= a <= t],
               next((v for a, v in reversed(pts) if a < w0 and a <= t), None)) for i, n, lab, pts in self.series]
        at_of = [{self.bucket(a): a for a, _ in pts if w0 <= a <= t} for _, _, _, pts in self.series]
        times = collections.defaultdict(dict)   # key -> {bucket: latest contributing sample time}
        firsts = [p[0][0] for _, _, _, p, _ in bt if p]
        first_bucket = min(firsts) if firsts else None
        ratio = {}    # key -> {b: [num, den]}, pointers
        lat = {}      # key -> {b: [sum, count]}
        gauge = {}    # key -> {b: value}
        ptr = collections.defaultdict(list)
        primary = {}

        def deltas(p, ref=None):
            out = {}
            for j, (b, v) in enumerate(p):
                if j == 0 and ref is None:
                    if b != first_bucket:
                        out[b] = out.get(b, 0.0) + v     # a series that appears later started from zero
                    continue
                prev = p[j - 1][1] if j else ref         # j == 0: increase from the last pre-roll sample
                out[b] = out.get(b, 0.0) + (v - prev if v >= prev else v)  # counter reset -> new value
            return out

        def stamp(key, i):
            tk = times[key]
            for b, a in at_of[i].items():
                if a > tk.get(b, -1.0):
                    tk[b] = a

        for i, name, lab, p, ref in bt:
            if not p:
                continue
            svc = lab.get('service')
            if not svc:
                continue
            if name == 'http_requests_total':
                bad = str(lab.get('status', '')).startswith('5')
                for key in (('http_err', svc), ('http_rate', svc)):
                    acc = ratio.setdefault(key, {})
                    ptr[key].append(i)
                    stamp(key, i)
                    for b, d in deltas(p, ref).items():
                        x = acc.setdefault(b, [0.0, 0.0])
                        x[0] += d if bad else 0.0
                        x[1] += d
                    if bad and key[0] == 'http_err':
                        primary.setdefault(key, i)   # the 5xx series is the informative one
            elif name in ('datastore_ops_total', 'downstream_calls_total'):
                key = ('ds_err', svc, lab.get('datastore_slot'), lab.get('kind')) if name.startswith('datastore') \
                    else ('dn_err', svc, lab.get('call_slot'))
                bad = lab.get('outcome') not in ('ok', 'success')
                acc = ratio.setdefault(key, {})
                ptr[key].append(i)
                stamp(key, i)
                if bad and key not in primary:
                    primary[key] = i
                for b, d in deltas(p, ref).items():
                    x = acc.setdefault(b, [0.0, 0.0])
                    x[0] += d if bad else 0.0
                    x[1] += d
            elif name.endswith('_sum') or name.endswith('_count'):
                base, _, part = name.rpartition('_')
                kind = _LAT_BASE.get(base)
                if not kind:
                    continue
                dep = {'http_lat': (), 'ds_lat': (lab.get('datastore_slot'), lab.get('kind')),
                       'dn_lat': (lab.get('call_slot'),), 'q_lat': (lab.get('queue_slot'),)}[kind]
                key = (kind, svc) + dep
                acc = lat.setdefault(key, {})
                ptr[key].append(i)
                stamp(key, i)
                if part == 'sum':
                    primary.setdefault(key, i)
                for b, d in deltas(p, ref).items():
                    x = acc.setdefault(b, [0.0, 0.0])
                    x[0 if part == 'sum' else 1] += d
            elif name in ('queue_depth', 'inflight_requests'):
                key = ('q_depth', svc, lab.get('queue_slot')) if name == 'queue_depth' else ('inflight', svc)
                acc = gauge.setdefault(key, {})
                ptr[key].append(i)
                stamp(key, i)
                primary.setdefault(key, i)
                last = {}
                for b, v in p:          # time order: the last sample of this series in each bucket wins
                    last[b] = v
                for b, v in last.items():
                    acc[b] = acc.get(b, 0.0) + v
        out = {}
        last_b = self.bucket(t)
        for key, acc in ratio.items():
            mn = MIN_HTTP if key[0].startswith('http') else MIN_DEP
            if key[0] == 'http_rate':
                pts = {b: d / BUCKET_S for b, (n, d) in acc.items()}
                if last_b in pts and self._bucket_open(ptr[key][0], last_b, t):
                    # BRAIN-P1 W1: the cutoff bucket can still receive samples of this cadence (a 5 s view inside a
                    # 15 s bucket): divide by the time its observed increases cover, not by 15 s. Never on a 15 s view.
                    tk = times[key]
                    span = tk[last_b] - tk[last_b - 1] if last_b - 1 in tk else 0.0
                    if span > 0:
                        pts[last_b] = acc[last_b][1] / span
                    else:
                        del pts[last_b]     # no reference sample: the rate of this bucket is not yet observable
            else:
                pts = {b: n / d for b, (n, d) in acc.items() if d >= mn}
            out[key] = Signal(key, pts, ptr[key], primary.get(key, ptr[key][0]))
        for key, acc in lat.items():
            mn = MIN_HTTP if key[0] == 'http_lat' else MIN_DEP
            pts = {b: s / c for b, (s, c) in acc.items() if c >= mn}
            out[key] = Signal(key, pts, ptr[key], primary.get(key, ptr[key][0]))
        for key, acc in gauge.items():
            out[key] = Signal(key, dict(acc), ptr[key], primary.get(key, ptr[key][0]))
        for s in out.values():
            s.times = times[s.key]
            if self.fresh is not None:
                s.stale = self.stale_buckets(s.service, t)
            s.assess(self.baseline_last_bucket, self.bucket(t) if t >= self.t0 else -1)
        self._sig_cache = {t: out}
        return out


class Signal:
    """One derived signal: points per bucket, its baseline and its anomaly runs (relative to its own baseline)."""

    def __init__(self, key, points, pointers, primary):
        self.key, self.points, self.pointers, self.primary = key, points, pointers, primary
        self.kind = key[0]
        self.mu = self.sd = None
        self.anomalous = {}
        self.confirm_bucket = self.onset_bucket = None
        self.times = {}
        self.stale = frozenset()     # buckets holding a STALE instant of the service (never anomalous)

    @property
    def service(self):
        return self.key[1]

    @property
    def dep(self):
        return tuple(x for x in self.key[2:] if x is not None)

    def is_anomalous(self, v):
        mu, sd = self.mu, self.sd
        k = self.kind
        if k in RATE_KINDS:
            return v >= mu + max(0.05, 3 * sd)
        if k in LAT_KINDS:
            return v >= max(LAT_RATIO * mu, mu + 3 * sd) and v - mu >= LAT_MIN_RISE_S
        if k == 'q_depth':
            return v >= mu + max(10.0, 3 * sd)
        if k == 'inflight':
            return v >= mu + max(5.0, 3 * sd)
        if k == 'http_rate':
            # a collapse: below half the baseline AND below the same 3-sigma band as every other kind (a bursty low-rate
            # baseline that already holds quiet buckets does not make a quiet bucket an anomaly)
            return mu >= 1.0 and v <= min(0.5 * mu, mu - 3 * sd)
        return False

    def is_moderate(self, v):
        """A moderate latency exceedance (LAT_KINDS only): >= LAT_MOD_RATIO x the baseline mean, above the 3-sigma band and
        >= LAT_MIN_RISE_S above the mean, but under the detector band (is_anomalous). It counts as anomalous only inside a
        run of SUSTAIN_CONFIRM consecutive exceedances (assess)."""
        mu, sd = self.mu, self.sd
        return self.kind in LAT_KINDS and v >= max(LAT_MOD_RATIO * mu, mu + 3 * sd) and v - mu >= LAT_MIN_RISE_S

    def assess(self, base_last, last_bucket):
        """Baseline, anomalous points and the first confirmation. A point outside the detector band (is_anomalous) is
        anomalous; CONFIRM consecutive ones confirm the signal. A moderate latency exceedance (is_moderate) is anomalous
        only within a run of SUSTAIN_CONFIRM consecutive exceedances (either kind), which then confirms the signal: a
        smaller shift must persist longer (60 s instead of 30 s). A missing or stale point ends every run."""
        base = [v for b, v in self.points.items() if 0 <= b <= base_last]
        if len(base) < MIN_BASELINE_POINTS:
            return
        self.mu, self.sd = statistics.fmean(base), statistics.pstdev(base)
        run, run_any = [], []
        for b in range(base_last + 1, last_bucket + 1):
            v = self.points.get(b)
            high = v is not None and b not in self.stale and self.is_anomalous(v)
            mod = not high and v is not None and b not in self.stale and self.is_moderate(v)
            if high:
                self.anomalous[b] = v
                run.append(b)
                if len(run) == CONFIRM and self.confirm_bucket is None:
                    self.onset_bucket, self.confirm_bucket = run[0], run[-1]
            else:
                run = []
            if high or mod:
                run_any.append(b)
                if len(run_any) >= SUSTAIN_CONFIRM:
                    for x in run_any:
                        self.anomalous[x] = self.points[x]
                    if self.confirm_bucket is None:
                        self.onset_bucket, self.confirm_bucket = run_any[0], b
            else:
                run_any = []

    @property
    def confirmed(self):
        return self.confirm_bucket is not None

    @property
    def confirm_time(self):
        """When the confirmation became observable: the latest sample time of the confirming point."""
        return self.times[self.confirm_bucket]

    @property
    def onset_time(self):
        """Start of the first anomalous interval (one scrape interval before its sample)."""
        return self.times[self.onset_bucket] - BUCKET_S

    def grade(self, lo_bucket, hi_bucket):
        """Sustained-exceedance grade over the range (never the single most extreme point):
        STRONG  a confirmed run (CONFIRM consecutive anomalous points) inside the range, and the anomaly is sustained:
                at least SUSTAIN_FRACTION of the signal's points from its own onset to the end of the range are outside
                the band;
        WEAK    a confirmed run that is not sustained, or at least SUSTAIN_K anomalous points in the range, or an anomalous
                point among the last CONFIRM points of the range (an anomaly that may be starting);
        NONE    data, and at most one isolated anomalous point that did not recur;  NODATA  no baseline or no point."""
        if self.mu is None:
            return 'NODATA'
        pts = [b for b in self.points if lo_bucket <= b <= hi_bucket]
        if self.confirmed and lo_bucket <= self.confirm_bucket <= hi_bucket:
            since = [b for b in self.points if self.onset_bucket <= b <= hi_bucket]
            k = sum(1 for b in since if b in self.anomalous)
            return 'STRONG' if k >= SUSTAIN_FRACTION * len(since) else 'WEAK'
        if not pts:
            return 'NODATA'
        anom = [b for b in pts if b in self.anomalous]
        recent = sorted(pts)[-CONFIRM:]
        return 'WEAK' if len(anom) >= SUSTAIN_K or any(b in self.anomalous for b in recent) else 'NONE'

    def stats(self, lo_bucket, hi_bucket):
        post = [self.points[b] for b in sorted(self.points) if lo_bucket <= b <= hi_bucket]
        return {'baseline_mean': None if self.mu is None else round(self.mu, 6),
                'baseline_stdev': None if self.sd is None else round(self.sd, 6),
                'post_mean': round(statistics.fmean(post), 6) if post else None,
                'post_median': round(statistics.median(post), 6) if post else None,
                'post_max': round(max(post), 6) if post else None, 'post_points': len(post),
                'post_anomalous_points': sum(1 for b in self.points if lo_bucket <= b <= hi_bucket and b in self.anomalous)}

    def describe(self):
        return '%s %s%s' % (SIGNAL_TEXT.get(self.kind, self.kind), self.service,
                            ('[%s]' % '/'.join(self.dep)) if self.dep else '')


# ---------------------------------------------------------------------------------------------- detection
def crash_events(view, t, lo, reasons=CRASH_REASONS):
    """World-workload crash/kill events in (lo, t] that are not part of a rollout (+-30 s of ScalingReplicaSet)."""
    evs = view.events_until(t)
    rollouts = [(at, workload_of(e['object_kind'], e['object_name'])) for _, at, e in evs if e['reason'] == ROLLOUT_REASON]
    out = []
    for i, at, e in evs:
        w = workload_of(e['object_kind'], e['object_name'])
        if at <= lo or e['reason'] not in reasons or not w or not w.startswith(WORLD_PREFIXES):
            continue
        if any(rw == w and abs(ra - at) <= 30 for ra, rw in rollouts):
            continue
        out.append((i, at, e, w))
    return out


def detect(view, t):
    """Detection at cutoff t: {'detected', 'opened_at', 'onset', 'confirmed': [Signal], 'events': [...], ...}."""
    sig = view.signals(t)
    base_end = view.t0 + BASELINE_S
    confirmed = sorted((s for s in sig.values() if s.confirmed and s.confirm_time <= t),
                       key=lambda s: (s.confirm_time, s.key))
    events = crash_events(view, t, base_end)
    times = [s.confirm_time for s in confirmed] + [at for _, at, _, _ in events]
    res = {'cutoff': t, 'history_ok': t >= base_end + BUCKET_S * CONFIRM, 'signals': sig, 'confirmed': confirmed,
           'events': events, 'n_signals': len(sig), 'n_with_baseline': sum(1 for s in sig.values() if s.mu is not None)}
    if not times:
        res.update(detected=False, opened_at=None, onset=None)
        return res
    opened = min(times)
    onsets = [s.onset_time for s in confirmed] + [at for _, at, _, _ in events]
    last_b = view.bucket(t)
    active = [s for s in confirmed if any(b in s.anomalous for b in (last_b, last_b - 1))]
    res.update(detected=True, opened_at=opened, onset=min(onsets), active=active,
               recent_events=[x for x in events if x[1] > t - 60.0])
    return res
