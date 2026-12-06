"""ODYS self-observability traces: one trace per incident, written in OTLP JSON form to ODYS's own trace store (stdlib).

The store is a directory under the ODYS run output (<run>/self-telemetry/traces/<trace_id>.json), never the world's trace
backend (the arena trace sink): ODYS spans can never reach the BrainView the Brain reads. Each file is one OTLP
ExportTraceServiceRequest: resourceSpans -> scopeSpans -> spans, with traceId / spanId / parentSpanId as lower-case hex,
startTimeUnixNano / endTimeUnixNano as decimal strings and attributes as OTLP key/value pairs, so an OTLP/JSON reader (for
example an OpenTelemetry collector's file receiver) can load it. The trace id is derived from the incident id (sha256), so
the same incident always has the same trace. opentelemetry-api is not needed.
"""
import hashlib
import json
import os

SERVICE_NAME = 'odys.self'      # not a world service name: the BrainView projector drops it (vocab.go serviceNamePattern)
SCOPE = 'odys.self-observability'
RESOURCE = {'service.name': SERVICE_NAME, 'odys.telemetry': 'self'}


def trace_id(incident_id):
    return hashlib.sha256(('odys-self-trace:%s' % incident_id).encode()).hexdigest()[:32]


def span_id(tid, key):
    return hashlib.sha256(('%s:%s' % (tid, key)).encode()).hexdigest()[:16]


def _value(v):
    if isinstance(v, bool):
        return {'boolValue': v}
    if isinstance(v, int):
        return {'intValue': str(v)}
    if isinstance(v, float):
        return {'doubleValue': v}
    return {'stringValue': str(v)}


def attributes(d):
    return [{'key': k, 'value': _value(v)} for k, v in sorted(d.items()) if v is not None]


class Trace:
    """The spans of one incident. add() takes epoch seconds; the root span covers every child."""

    def __init__(self, incident_id, attrs=None):
        self.incident_id = incident_id
        self.id = trace_id(incident_id)
        self.root = span_id(self.id, 'incident')
        self.attrs = dict(attrs or {}, incident_id=incident_id)
        self.spans = []

    def add(self, key, name, start_s, end_s, attrs=None, parent=None):
        if start_s is None or end_s is None or end_s < start_s:
            return None
        sid = span_id(self.id, key)
        self.spans.append({'traceId': self.id, 'spanId': sid, 'parentSpanId': parent or self.root, 'name': name,
                           'kind': 1, 'startTimeUnixNano': str(int(round(start_s * 1e9))),
                           'endTimeUnixNano': str(int(round(end_s * 1e9))),
                           'attributes': attributes(dict(attrs or {}, incident_id=self.incident_id)),
                           'status': {'code': 1}})
        return sid

    def otlp(self):
        spans = list(self.spans)
        if spans:
            lo = min(int(s['startTimeUnixNano']) for s in spans)
            hi = max(int(s['endTimeUnixNano']) for s in spans)
            spans.insert(0, {'traceId': self.id, 'spanId': self.root, 'parentSpanId': '', 'name': 'odys.incident', 'kind': 1,
                             'startTimeUnixNano': str(lo), 'endTimeUnixNano': str(hi), 'attributes': attributes(self.attrs),
                             'status': {'code': 1}})
        return {'resourceSpans': [{'resource': {'attributes': attributes(RESOURCE)},
                                   'scopeSpans': [{'scope': {'name': SCOPE}, 'spans': spans}]}]}


def write(store, trace):
    """Write one trace file (replaced atomically); returns its path, or None when the trace has no span."""
    doc = trace.otlp()
    if not doc['resourceSpans'][0]['scopeSpans'][0]['spans']:
        return None
    os.makedirs(store, mode=0o755, exist_ok=True)
    path = os.path.join(store, '%s.json' % trace.id)
    tmp = '%s.tmp-%d' % (path, os.getpid())
    with open(tmp, 'w') as fh:
        json.dump(doc, fh, indent=1, sort_keys=True)
        fh.write('\n')
    os.replace(tmp, path)
    return path


def read(path):
    """The spans of one trace file, flattened."""
    with open(path) as fh:
        doc = json.load(fh)
    return [s for rs in doc['resourceSpans'] for ss in rs['scopeSpans'] for s in ss['spans']]
