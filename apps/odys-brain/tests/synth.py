"""Small SYNTHETIC arena.brainview.v1 views for unit tests (deterministic, no randomness, no real episode data).

World: svc-000 (entry) calls svc-001 and svc-002; svc-001 uses a postgres datastore slot d0.
Scenarios (abstract test patterns, not real episodes): healthy, db (datastore slow + update timeouts at svc-001),
deploy (rollout of svc-002, then errors originating in svc-002), crash (svc-002 pods killed, calls to it fail).
The fault spans buckets FAULT_FROM..FAULT_TO (15 s buckets of a 720 s window), then recovers.
"""
import calendar
import json
import time

T0 = calendar.timegm(time.strptime('2026-01-01T00:00:00', '%Y-%m-%dT%H:%M:%S'))
N = 48
FAULT_FROM, FAULT_TO = 20, 40
RATE = 20          # requests per bucket at svc-000


def iso(t, ns=False):
    base = time.strftime('%Y-%m-%dT%H:%M:%S', time.gmtime(int(t)))
    frac = t - int(t)
    return base + ('.%09dZ' % int(round(frac * 1e9)) if ns else '.%03dZ' % int(round(frac * 1000)))


def bucket_at(b):
    return T0 + 15.0 * b


def build(scenario='healthy'):
    assert scenario in ('healthy', 'db', 'deploy', 'crash')

    def faulty(b):
        return scenario != 'healthy' and FAULT_FROM <= b <= FAULT_TO
    # per bucket per-service counts
    series = {}

    def add(name, labels, b, inc):
        key = (name, tuple(sorted(labels.items())))
        s = series.setdefault(key, {'name': name, 'labels': labels, 'acc': 0.0, 'samples': [], 'started': False})
        s['acc'] += inc
        if inc or s['started']:
            s['started'] = True
            s['samples'].append({'at': iso(bucket_at(b) - 0.001), 'value': round(s['acc'], 6)})
    traces, logs, events = [], [], []
    sid = [0]

    def span(trace, parent, svc, name, kind, start, dur, status='UNSET', **kw):
        sid[0] += 1
        s = {'trace_id': trace, 'span_id': '%016x' % sid[0], 'service': svc, 'name': name, 'kind': kind,
             'start': iso(start, True), 'end': iso(start + dur, True), 'status': status}
        if parent:
            s['parent_span_id'] = parent['span_id']
        s.update(kw)
        traces.append(s)
        return s

    for b in range(1, N + 1):
        f = faulty(b)
        n = RATE
        e1 = int(n * 0.3) if f and scenario == 'db' else 0
        e2 = int(n * 0.4) if f and scenario in ('deploy', 'crash') else 0
        e0 = e1 + e2
        lat_ds = 0.2 if f and scenario == 'db' else 0.002
        # svc-000
        add('http_requests_total', {'service': 'svc-000', 'endpoint': '/work', 'status': '200'}, b, n - e0)
        add('http_requests_total', {'service': 'svc-000', 'endpoint': '/work', 'status': '502'}, b, e0)
        add('http_request_duration_seconds_sum', {'service': 'svc-000', 'endpoint': '/work'}, b, n * (0.02 + (lat_ds if f else 0)))
        add('http_request_duration_seconds_count', {'service': 'svc-000', 'endpoint': '/work'}, b, n)
        for c, slot, err in (('svc-001', 'c0', e1), ('svc-002', 'c1', e2)):
            add('downstream_calls_total', {'service': 'svc-000', 'call_slot': slot, 'outcome': 'ok'}, b, n - err)
            add('downstream_calls_total', {'service': 'svc-000', 'call_slot': slot, 'outcome': 'error'}, b, err)
        # svc-001 with datastore
        add('http_requests_total', {'service': 'svc-001', 'endpoint': '/work', 'status': '200'}, b, n - e1)
        add('http_requests_total', {'service': 'svc-001', 'endpoint': '/work', 'status': '500'}, b, e1)
        add('http_request_duration_seconds_sum', {'service': 'svc-001', 'endpoint': '/work'}, b, n * (0.01 + lat_ds))
        add('http_request_duration_seconds_count', {'service': 'svc-001', 'endpoint': '/work'}, b, n)
        dl = {'service': 'svc-001', 'datastore_slot': 'd0', 'kind': 'postgres'}
        add('datastore_ops_total', dict(dl, op='update', outcome='ok'), b, n - e1)
        add('datastore_ops_total', dict(dl, op='update', outcome='timeout'), b, e1)
        add('datastore_duration_seconds_sum', dict(dl, op='update'), b, n * lat_ds)
        add('datastore_duration_seconds_count', dict(dl, op='update'), b, n)
        # svc-002 (a crash resets its counters: modelled as a lower rate)
        n2 = n // 4 if f and scenario == 'crash' else n
        add('http_requests_total', {'service': 'svc-002', 'endpoint': '/work', 'status': '200'}, b,
            n2 - (e2 if scenario == 'deploy' else 0))
        add('http_requests_total', {'service': 'svc-002', 'endpoint': '/work', 'status': '500'}, b,
            e2 if scenario == 'deploy' else 0)
        add('http_request_duration_seconds_sum', {'service': 'svc-002', 'endpoint': '/work'}, b, n2 * 0.005)
        add('http_request_duration_seconds_count', {'service': 'svc-002', 'endpoint': '/work'}, b, n2)
        # traces + logs: 4 requests per bucket
        for k in range(4):
            st = bucket_at(b - 1) + 1.0 + 3.0 * k
            tid = '%032x' % (b * 10 + k)
            bad1 = f and scenario == 'db' and k == 0
            bad2 = f and scenario in ('deploy', 'crash') and k == 1
            root = span(tid, None, 'svc-000', 'http GET /work', 'SERVER', st, 0.05 + (lat_ds if f else 0),
                        'ERROR' if bad1 or bad2 else 'UNSET', http_status_code=502 if bad1 or bad2 else 200)
            c1 = span(tid, root, 'svc-000', 'http client', 'CLIENT', st + 0.001, 0.02 + lat_ds,
                      'ERROR' if bad1 else 'UNSET', http_status_code=500 if bad1 else 200)
            s1 = span(tid, c1, 'svc-001', 'http POST /work', 'SERVER', st + 0.002, 0.015 + lat_ds,
                      'ERROR' if bad1 else 'UNSET', http_status_code=500 if bad1 else 200)
            span(tid, s1, 'svc-001', 'other', 'CLIENT', st + 0.003, lat_ds, 'ERROR' if bad1 else 'OK',
                 db_operation='update', datastore_slot='d0')
            c2 = span(tid, root, 'svc-000', 'http client', 'CLIENT', st + 0.03, 0.01, 'ERROR' if bad2 else 'UNSET',
                      http_status_code=500 if bad2 else 200)
            if not (bad2 and scenario == 'crash'):
                span(tid, c2, 'svc-002', 'http POST /work', 'SERVER', st + 0.031, 0.005, 'ERROR' if bad2 else 'UNSET',
                     http_status_code=500 if bad2 else 200)
            for svc, status in (('svc-000', 502 if bad1 or bad2 else 200), ('svc-001', 500 if bad1 else 200)):
                logs.append({'at': iso(st + 0.04, True), 'event': 'request_complete', 'service': svc, 'role': 'mid',
                             'request_id': 'r%d' % sid[0], 'trace_id': tid, 'span_id': root['span_id'],
                             'endpoint': '/work', 'status': status, 'degraded': False})
            logs.append({'at': iso(st + 0.01, True), 'event': 'datastore_op', 'service': 'svc-001', 'role': 'leaf',
                         'request_id': 'r%d' % sid[0], 'trace_id': tid, 'span_id': s1['span_id'], 'datastore_slot': 'd0',
                         'kind': 'postgres', 'op': 'update', 'outcome': 'timeout' if bad1 else 'ok'})
            if not (f and scenario == 'crash'):
                logs.append({'at': iso(st + 0.035, True), 'event': 'request_complete', 'service': 'svc-002',
                             'role': 'leaf', 'request_id': 'r%d' % sid[0], 'trace_id': tid, 'span_id': c2['span_id'],
                             'endpoint': '/work', 'status': 500 if bad2 and scenario == 'deploy' else 200,
                             'degraded': False})
    if scenario == 'deploy':
        at = bucket_at(FAULT_FROM - 1) + 5
        for r, kind, name in (('ScalingReplicaSet', 'Deployment', 'svc-002'), ('Killing', 'Pod', 'svc-002-5d9c-aaaa1')):
            events.append({'at': iso(at).replace('.000', ''), 'type': 'Normal', 'reason': r, 'object_kind': kind,
                           'object_name': name, 'count': 1})
    if scenario == 'crash':
        at = bucket_at(FAULT_FROM - 1) + 5
        for r in ('Killing', 'BackOff'):
            events.append({'at': iso(at).replace('.000', ''), 'type': 'Warning' if r == 'BackOff' else 'Normal',
                           'reason': r, 'object_kind': 'Pod', 'object_name': 'svc-002-5d9c-bbbb2', 'count': 1})
    events.sort(key=lambda e: e['at'])
    end = T0 + 15.0 * N
    pods = [{'observed_at': iso(end - 20, True), 'workload': w, 'pod': '%s-5d9c-pppp%d' % (w, i), 'phase': 'Running',
             'ready': True, 'containers': [{'name': 'arena-node', 'ready': True, 'restart_count': 0, 'state': 'running'}]}
            for i, w in enumerate(('svc-000', 'svc-001', 'svc-002'))]
    metrics = []
    for (name, _), s in sorted(series.items(), key=lambda kv: (kv[0][0], kv[0][1])):
        if s['samples']:
            metrics.append(dict(s['labels'], name=name, samples=s['samples']))
    win = {'start': iso(T0, True), 'end': iso(end, True)}
    return {'schema_version': 'arena.brainview.v1', 'window': win,
            'completeness': {k: {'status': 'COMPLETE', 'covered': dict(win)} for k in ('logs', 'metrics', 'traces',
                                                                                       'kubernetes')},
            'logs': sorted(logs, key=lambda x: x['at']), 'metrics': metrics, 'traces': traces,
            'kubernetes': {'pods': pods, 'deployments': [], 'events': events}}


def dumps(view):
    return json.dumps(view, separators=(',', ':')).encode()


def whole(t):
    """RFC 3339 Z at whole seconds, as the Arena live lane writes its window bounds."""
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(int(t)))


def live_view(raw, end):
    """The live-lane view of `raw` for the open window [window.start, end] (end: epoch, whole seconds): only what was
    observed by `end`, whole-second window bounds, and the pods' latest status observed 5 s before `end` (the lane reads
    the live status at every view). A SYNTHETIC test double of arena-gate's live view, not a lane implementation."""
    start = whole(T0)
    win = {'start': start, 'end': whole(end)}

    def at(s):
        b, _, frac = s.rstrip('Z').partition('.')
        return calendar.timegm(time.strptime(b, '%Y-%m-%dT%H:%M:%S')) + (float('0.' + frac) if frac else 0.0)
    metrics = []
    for m in raw['metrics']:
        smp = [x for x in m['samples'] if at(x['at']) <= end]
        if smp:
            metrics.append(dict(m, samples=smp))
    k8s = raw['kubernetes']
    pods = [dict(p, observed_at=iso(end - 5, True)) for p in k8s['pods']]
    return {'schema_version': raw['schema_version'], 'window': win,
            'completeness': {k: {'status': 'COMPLETE', 'covered': dict(win)} for k in raw['completeness']},
            'logs': [x for x in raw['logs'] if at(x['at']) <= end], 'metrics': metrics,
            'traces': [s for s in raw['traces'] if at(s['end']) <= end],
            'kubernetes': {'pods': pods, 'deployments': [d for d in k8s['deployments'] if at(d['observed_at']) <= end],
                           'events': [e for e in k8s['events'] if at(e['at']) <= end]}}
