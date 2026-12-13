"""SYNTHETIC arena.brainview.v1-shaped metric planes for tests (deterministic; no real evidence)."""
import json
import random

from odys_models import common

START = '2026-01-01T00:00:00.000000000Z'
BUCKETS = ('0.005', '0.01', '0.025', '0.05', '0.1', '0.25', '0.5', '1', '2.5', '5', '+Inf')


def _ts(ns):
    return common.format_ts_ns(ns)


def view(interval_s=5.0, n_services=3, duration_s=720, attempts=True, seed=7, extra_top=None, extra_label=None, offset_s=-0.5,
         reset_s=None, gap_s=None, late_service_s=None, scrape_ts=True, stale_run=None, lag_run=None, preroll_s=0.0):
    """Counters grow steadily with noise; every service has HTTP, datastore, downstream, queue and inflight series.
    Samples sit `offset_s` before each multiple of `interval_s` from the window start.
    reset_s: svc-000's HTTP 200 counter restarts from 0 at that offset (a pod restart).
    gap_s: (from, to) offsets during which svc-001 has no sample at all (late / dropped scrapes).
    late_service_s: the last service's series begin only at that offset.
    scrape_ts: emit scrape_timestamp_seconds{service} (RC-2), each step's scrape 0.3 s before its step point.
    stale_run: (service, from, to) offsets during which that service's scrape timestamp re-reads the previous scrape.
    lag_run: (service, from, to) offsets during which that service's scrape is one full step behind (ingestion lag).
    preroll_s: samples also cover [start - preroll_s, start) and window.metrics_from is set (RC-4)."""
    rnd = random.Random(seed)
    t0 = common.parse_ts_ns(START)
    end = t0 + int(duration_s * 1e9)
    k0 = -int(round(preroll_s / interval_s)) + 1
    times = [t0 + int((k * interval_s + offset_s) * 1e9) for k in range(k0, int(duration_s / interval_s) + 1)]
    metrics = []

    def keep(labels, t):
        off = (t - t0) / 1e9
        if gap_s and labels.get('service') == 'svc-001' and gap_s[0] <= off <= gap_s[1]:
            return False
        if late_service_s and labels.get('service') == 'svc-%03d' % (n_services - 1) and off < late_service_s:
            return False
        return True

    def counter(name, labels, rate, jitter=0.2):
        v, s, done = 0.0, [], False
        for t in times:
            v += max(0.0, rate * interval_s * (1 + rnd.uniform(-jitter, jitter)))
            if reset_s is not None and not done and (t - t0) / 1e9 >= reset_s and name == 'http_requests_total' \
                    and labels.get('service') == 'svc-000' and labels.get('status') == '200':
                v, done = rate * interval_s, True
            if keep(labels, t):
                s.append({'at': _ts(t), 'value': round(v, 6)})
        metrics.append(dict(labels, name=name, samples=s))

    def gauge(name, labels, lo, hi):
        vals = [(t, rnd.randint(lo, hi)) for t in times]
        metrics.append(dict(labels, name=name, samples=[{'at': _ts(t), 'value': v} for t, v in vals if keep(labels, t)]))

    for i in range(n_services):
        svc = 'svc-%03d' % i
        counter('http_requests_total', {'service': svc, 'endpoint': '/work', 'status': '200'}, 5.0)
        counter('http_requests_total', {'service': svc, 'endpoint': '/work', 'status': '500'}, 0.05)
        cum = 0.0
        for b in BUCKETS:
            cum += 0.5 if b != '+Inf' else 0.0
            frac = min(1.0, cum / 5.0)
            counter('http_request_duration_seconds_bucket', {'service': svc, 'endpoint': '/work', 'le': b}, 5.0 * frac, jitter=0.0)
        counter('http_request_duration_seconds_sum', {'service': svc, 'endpoint': '/work'}, 0.2)
        counter('http_request_duration_seconds_count', {'service': svc, 'endpoint': '/work'}, 5.0)
        counter('datastore_ops_total', {'service': svc, 'datastore_slot': 'd0', 'kind': 'redis', 'op': 'get', 'outcome': 'ok'}, 3.0)
        for b in BUCKETS:
            counter('datastore_duration_seconds_bucket', {'service': svc, 'datastore_slot': 'd0', 'kind': 'redis', 'op': 'get', 'le': b}, 3.0, jitter=0.0)
        counter('datastore_duration_seconds_sum', {'service': svc, 'datastore_slot': 'd0', 'kind': 'redis', 'op': 'get'}, 0.01)
        counter('datastore_duration_seconds_count', {'service': svc, 'datastore_slot': 'd0', 'kind': 'redis', 'op': 'get'}, 3.0)
        counter('downstream_calls_total', {'service': svc, 'call_slot': 'c0', 'outcome': 'ok'}, 2.0)
        if attempts:
            counter('downstream_attempts_total', {'service': svc, 'call_slot': 'c0', 'attempt': 'first'}, 2.0)   # catalogue extension
            counter('downstream_attempts_total', {'service': svc, 'call_slot': 'c0', 'attempt': 'retry'}, 0.1)
        for b in BUCKETS:
            counter('downstream_duration_seconds_bucket', {'service': svc, 'call_slot': 'c0', 'le': b}, 2.0, jitter=0.0)
        counter('queue_consume_duration_seconds_sum', {'service': svc, 'queue_slot': 'q0'}, 0.05)
        counter('queue_consume_duration_seconds_count', {'service': svc, 'queue_slot': 'q0'}, 1.0)
        gauge('queue_depth', {'service': svc, 'queue_slot': 'q0'}, 0, 3)
        gauge('queue_depth_known', {'service': svc, 'queue_slot': 'q0'}, 1, 1)
        gauge('inflight_requests', {'service': svc}, 0, 2)
        if scrape_ts:
            pts, prev = [], None
            for t in times:
                off = (t - t0) / 1e9
                st = t / 1e9 - 0.3
                if stale_run and stale_run[0] == svc and stale_run[1] <= off <= stale_run[2] and prev is not None:
                    st = prev
                if lag_run and lag_run[0] == svc and lag_run[1] <= off <= lag_run[2]:
                    st = t / 1e9 - interval_s - 0.3
                prev = st
                if keep({'service': svc}, t):
                    pts.append({'at': _ts(t), 'value': round(st, 3)})
            metrics.append({'name': 'scrape_timestamp_seconds', 'service': svc, 'samples': pts})
    if extra_label:
        metrics[0][extra_label] = 'x'
    win = {'start': START, 'end': _ts(end)}
    if preroll_s:
        win['metrics_from'] = _ts(t0 - int(preroll_s * 1e9))
    doc = {'schema_version': 'arena.brainview.v1', 'window': win,
           'completeness': {'metrics': {'status': 'COMPLETE', 'covered': {'start': START, 'end': _ts(end)}}},
           'logs': [], 'metrics': metrics, 'traces': [], 'kubernetes': {'pods': [], 'deployments': [], 'events': []}}
    if extra_top:
        doc[extra_top] = {}
    return doc


def write(path, **kw):
    with open(path, 'w') as fh:
        json.dump(view(**kw), fh)
    return path
