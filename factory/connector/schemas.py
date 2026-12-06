"""Versioned external-Brain contract: odys.factory.v2.brain-request.v1 / brain-response.v1 (strict, bounded; stdlib only).

A request is a structured PROPOSAL from an external ODYS Brain. It never authorizes anything by itself: the engine decides under
the remediation policy (policy.py: mode, tiers, limits), the approvals of HIGH actions and the conflict checks. Unknown keys, wrong types, oversize values and
out-of-range numbers are refused with every problem listed (no partial acceptance).
"""
import calendar
import re
import time

from .. import common

REQUEST_SCHEMA = common.schema('brain-request')
RESPONSE_SCHEMA = common.schema('brain-response')
MODES = ('OBSERVE', 'SHADOW', 'AUTO_RECOVER')  # ordered: a request can only LOWER the configured mode
ACTIONS = ('restart', 'scale', 'rollback', 'load_shed', 'escalate', 'terminate_db_connections')
STATUSES = ('ACCEPTED', 'REJECTED', 'BLOCKED', 'EXPIRED', 'COMPLETED')
OUTCOMES = ('RECORDED_OBSERVE_ONLY', 'SHADOW_WOULD_EXECUTE', 'SHADOW_WOULD_NOT_EXECUTE', 'NOT_EXECUTED', 'PENDING_MEASUREMENT',
            'RECOVERED', 'NOT_RECOVERED', 'INCONCLUSIVE', 'EXECUTION_FAILED', 'EXECUTION_TIMEOUT', 'EXECUTION_INDETERMINATE')
WORKLOAD_KINDS = ('deployment', 'statefulset')
MEASURED_OUTCOMES = ('RECOVERED', 'NOT_RECOVERED', 'INCONCLUSIVE')
DISPOSITIONS = ('TRAINABLE', 'REJECT', 'INVALID', 'INCONCLUSIVE')   # = I6 evaluation-result.v1 disposition
MEASUREMENT_KEYS = ('outcome', 'ref', 'sha256', 'evaluator', 'evaluation_result_sha256', 'disposition', 'time_to_recovery_s',
                    'evaluated_at')
MAX_BODY = 16 << 10
MAX_TTL_S = 3600
CLOCK_SKEW_S = 60

ID_RE = re.compile(r'[A-Za-z0-9][A-Za-z0-9_.:-]{7,127}')     # decision_id, idempotency_key
REF_ID_RE = re.compile(r'[A-Za-z0-9][A-Za-z0-9._-]{0,94}')      # incident_id, approval_ref, principal
EXP_RE = common.ID_RE                                            # opaque public experiment id of the read-only API
REF_RE = re.compile(r'[A-Za-z0-9._:/#?=&%@+-]{1,512}')          # evidence_ref, trace_ref (opaque URIs)
DNS_RE = re.compile(r'[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?')       # namespace, workload, dependency
TS_RE = re.compile(r'\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z')

PARAMS = {  # action -> {param: (type, lo, hi, required)}
    'restart': {},
    'scale': {'replicas': (int, 0, 1000, True)},
    'rollback': {'to_revision': (int, 1, 1 << 30, False)},
    'load_shed': {'level_pct': (int, 0, 100, True)},
    'escalate': {'severity': (str, ('page', 'ticket'), None, True), 'summary': (str, 1, 500, True)},
    'terminate_db_connections': {},
}


def parse_ts(s):
    return calendar.timegm(time.strptime(s, '%Y-%m-%dT%H:%M:%SZ'))


def iso(ts):
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(ts))


def _keys(obj, where, required, optional=()):
    if not isinstance(obj, dict):
        return ['%s must be an object' % where]
    p = ['%s.%s is required' % (where, k) for k in required if k not in obj]
    p += ['%s.%s is not a known field' % (where, k) for k in obj if k not in required and k not in optional]
    return p


def _str(obj, k, rx, where, optional=False):
    v = obj.get(k)
    if v is None and optional and k not in obj:
        return []
    if not isinstance(v, str) or not rx.fullmatch(v):
        return ['%s.%s must match %s' % (where, k, rx.pattern)]
    return []


def _params(action):
    t = action.get('type')
    spec = PARAMS.get(t)
    params = action.get('params', {})
    if spec is None or not isinstance(params, dict):
        return [] if spec is None else ['action.params must be an object']
    p = _keys(params, 'action.params', [k for k, v in spec.items() if v[3]], [k for k, v in spec.items() if not v[3]])
    for k, (typ, lo, hi, _) in spec.items():
        if k not in params:
            continue
        v = params[k]
        if typ is int and (not isinstance(v, int) or isinstance(v, bool) or not lo <= v <= hi):
            p.append('action.params.%s must be an integer in %d..%d' % (k, lo, hi))
        elif typ is str and isinstance(lo, tuple) and v not in lo:
            p.append('action.params.%s must be one of %s' % (k, list(lo)))
        elif typ is str and not isinstance(lo, tuple) and (not isinstance(v, str) or not lo <= len(v) <= hi
                                                            or any(ord(c) < 32 for c in v)):
            p.append('action.params.%s must be a printable string of %d..%d chars' % (k, lo, hi))
    return p


def validate_request(req):
    """Every problem with a brain-request.v1 ([] = valid). Bounds are part of the contract."""
    p = _keys(req, 'request', ('schema', 'decision_id', 'issued_at', 'correlation', 'requested_mode', 'action', 'target',
                               'evidence_ref', 'authorization_context', 'ttl_s', 'idempotency_key'), ('effect_observed_at',))
    if not isinstance(req, dict):
        return p
    if req.get('schema') != REQUEST_SCHEMA:
        p.append('request.schema must be %s' % REQUEST_SCHEMA)
    p += _str(req, 'decision_id', ID_RE, 'request') + _str(req, 'idempotency_key', ID_RE, 'request')
    p += _str(req, 'evidence_ref', REF_RE, 'request') + _str(req, 'issued_at', TS_RE, 'request')
    p += _str(req, 'effect_observed_at', TS_RE, 'request', True)
    if req.get('requested_mode') not in MODES:
        p.append('request.requested_mode must be one of %s' % list(MODES))
    ttl = req.get('ttl_s')
    if not isinstance(ttl, int) or isinstance(ttl, bool) or not 1 <= ttl <= MAX_TTL_S:
        p.append('request.ttl_s must be an integer in 1..%d' % MAX_TTL_S)
    c = req.get('correlation')
    p += _keys(c, 'correlation', ('experiment_id',), ('incident_id', 'trace_ref'))
    if isinstance(c, dict):
        p += _str(c, 'experiment_id', EXP_RE, 'correlation') + _str(c, 'incident_id', REF_ID_RE, 'correlation', True)
        p += _str(c, 'trace_ref', REF_RE, 'correlation', True)
    a = req.get('action')
    p += _keys(a, 'action', ('type',), ('params',))
    if isinstance(a, dict):
        if a.get('type') not in ACTIONS:
            p.append('action.type must be one of %s' % list(ACTIONS))
        p += _params(a)
    t = req.get('target')
    p += _keys(t, 'target', ('namespace',), ('workload', 'dependency'))
    if isinstance(t, dict):
        p += _str(t, 'namespace', DNS_RE, 'target')
        if ('workload' in t) == ('dependency' in t):
            p.append('target must name exactly one of workload or dependency')
        if 'workload' in t:
            w = t['workload']
            p += _keys(w, 'target.workload', ('kind', 'name'))
            if isinstance(w, dict):
                if w.get('kind') not in WORKLOAD_KINDS:
                    p.append('target.workload.kind must be one of %s' % list(WORKLOAD_KINDS))
                p += _str(w, 'name', DNS_RE, 'target.workload')
        if 'dependency' in t:
            p += _str(t, 'dependency', DNS_RE, 'target')
    z = req.get('authorization_context')
    p += _keys(z, 'authorization_context', ('principal',), ('approval_ref',))
    if isinstance(z, dict):
        p += _str(z, 'principal', REF_ID_RE, 'authorization_context') + _str(z, 'approval_ref', REF_ID_RE, 'authorization_context', True)
    if not p and len(common.canonical(req)) > MAX_BODY:
        p.append('request exceeds %d bytes' % MAX_BODY)
    return p


def validate_measurement(m):
    """Every problem with an outcome measurement ([] = usable). outcome + ref are required; the evaluation fields are optional and
    link the outcome to the independent evaluation (I6): evaluator {id, version}, evaluation_result_sha256, disposition,
    time_to_recovery_s (>= 0, finite), evaluated_at."""
    if not isinstance(m, dict):
        return ['measurement must be an object']
    p = ['measurement.%s is not a known field' % k for k in sorted(m) if k not in MEASUREMENT_KEYS]
    if m.get('outcome') not in MEASURED_OUTCOMES:
        p.append('measurement.outcome must be one of %s' % list(MEASURED_OUTCOMES))
    if not REF_RE.fullmatch(str(m.get('ref'))):
        p.append('measurement.ref must match %s' % REF_RE.pattern)
    for k in ('sha256', 'evaluation_result_sha256'):
        if m.get(k) is not None and not re.fullmatch(r'[0-9a-f]{64}', str(m[k])):
            p.append('measurement.%s must be a sha256' % k)
    ev = m.get('evaluator')
    if ev is not None and (not isinstance(ev, dict) or set(ev) != {'id', 'version'}
                           or not all(REF_ID_RE.fullmatch(str(ev[k])) for k in ('id', 'version'))):
        p.append('measurement.evaluator is {id, version}')
    if m.get('disposition') is not None and m['disposition'] not in DISPOSITIONS:
        p.append('measurement.disposition must be one of %s' % list(DISPOSITIONS))
    t = m.get('time_to_recovery_s')
    if t is not None and (isinstance(t, bool) or not isinstance(t, (int, float)) or not 0 <= t < 1e9):
        p.append('measurement.time_to_recovery_s must be a finite number >= 0')
    if m.get('evaluated_at') is not None and not TS_RE.fullmatch(str(m['evaluated_at'])):
        p.append('measurement.evaluated_at must be a UTC timestamp')
    return p


def target_key(target):
    w = target.get('workload')
    return '%s/%s/%s' % (target['namespace'], w['kind'], w['name']) if w else '%s/dependency/%s' % (target['namespace'], target['dependency'])


def mode_rank(m):
    return MODES.index(m) if m in MODES else 0


def response(req, status, reasons, **kw):
    """A brain-response.v1 skeleton. reasons: [{code, detail}]. Strings of an invalid request are not echoed beyond a bounded id."""
    ok = isinstance(req, dict)
    did = req.get('decision_id') if ok and isinstance(req.get('decision_id'), str) and ID_RE.fullmatch(req['decision_id']) else None
    key = req.get('idempotency_key') if ok and isinstance(req.get('idempotency_key'), str) and ID_RE.fullmatch(req['idempotency_key']) else None
    assert status in STATUSES
    r = {'schema': RESPONSE_SCHEMA, 'decision_id': did, 'idempotency_key': key, 'status': status, 'reasons': reasons,
         'mode': None, 'would_execute': None, 'checks': [], 'execution_record': None, 'recovery_measurement_ref': None,
         'final_outcome': 'NOT_EXECUTED', 'evidence_refs': [], 'policy': None, 'request_sha256': common.sha256_obj(req),
         'audit': None, 'decision_hash': None, 'outcome_evaluation': None}
    r.update(kw)
    assert r['final_outcome'] in OUTCOMES
    return r
