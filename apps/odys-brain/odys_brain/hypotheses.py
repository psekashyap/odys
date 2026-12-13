"""Competing hypotheses: odys.decision.v2 mechanisms x components implicated by the incident, each with an explicit prior.

Components: services (svc-NNN), datastore slots (<svc>/datastore:<slot>:<kind>), queue slots (<svc>/queue:<slot>),
other world workloads with crash events (workload:<name>). Callees of a service whose downstream calls are anomalous are
indirect service components. A service is DIRECT (localized by its own signal) only through a confirmed HTTP 5xx ratio,
HTTP latency or in-flight signal while none of its own downstream calls is confirmed failing or slow, or through a crash
event: a traffic drop and the symptoms of a service whose downstream calls are anomalous can be inherited from a neighbour
(NON_LOCALIZING), so they implicate the service INDIRECTLY. Priors are fixed design weights (never fitted, never tuned per episode):

    prior(h) proportional to MECHANISM_WEIGHT[mechanism] x (DIRECT if the component has its own confirmed signal else INDIRECT)
    UNKNOWN gets PRIOR_UNKNOWN; the rest share 1 - PRIOR_UNKNOWN.
"""
import collections

from .common import r6

MECHANISM_WEIGHT = {'ERROR_RATE': 1.0, 'LATENCY': 1.0, 'POD_CRASH': 0.7, 'BAD_DEPLOY': 0.5, 'RESOURCE_SATURATION': 0.5,
                    'DB_LOCK_CONTENTION': 1.0, 'CACHE_LATENCY': 1.0, 'OBJECT_STORE_LATENCY': 1.0,
                    'QUEUE_CONSUMER_SLOWDOWN': 1.0}
DIRECT, INDIRECT = 1.0, 0.4
NON_LOCALIZING = ('http_rate', 'dn_err', 'dn_lat')   # confirmed kinds that implicate a service without localizing it
PRIOR_UNKNOWN = 0.05
MAX_INDIRECT = 10     # every component with its own confirmed signal is kept; indirect ones are capped
DATASTORE_MECHANISM = {'postgres': 'DB_LOCK_CONTENTION', 'redis': 'CACHE_LATENCY', 'minio': 'OBJECT_STORE_LATENCY'}
STATEMENT = {
    'ERROR_RATE': '%s itself originates the errors (application error, not a dependency)',
    'LATENCY': '%s itself became slow (own processing time, not a dependency)',
    'POD_CRASH': 'pods of %s crashed or were killed, interrupting service',
    'BAD_DEPLOY': 'a new rollout of %s introduced the regression',
    'RESOURCE_SATURATION': '%s is saturated (in-flight work piles up, latency rises)',
    'DB_LOCK_CONTENTION': 'the postgres datastore %s is contended (locks/timeouts on operations)',
    'CACHE_LATENCY': 'the redis cache %s became slow or failing',
    'OBJECT_STORE_LATENCY': 'the object store %s became slow or failing',
    'QUEUE_CONSUMER_SLOWDOWN': 'the consumer of queue %s slowed down (backlog, consume latency)',
    'UNKNOWN': 'a cause outside the modelled mechanisms (%s)',
}


def call_edges(view, t):
    """{caller service: {callee service: example span index}} from spans that ended at or before t."""
    traces = view.raw.get('traces', [])
    out = collections.defaultdict(dict)
    for i, s in enumerate(traces):
        if view.span_end[i] > t:
            continue
        p = view.span_idx.get(s.get('parent_span_id'))
        if p is None or view.span_end[p] > t:
            continue
        a, b = traces[p].get('service'), s.get('service')
        if a and b and a != b and b not in out[a]:
            out[a][b] = i
    return out


def comp_name(c):
    if c[0] == 'service':
        return c[1]
    if c[0] == 'datastore':
        return '%s/datastore:%s:%s' % (c[1], c[2], c[3])
    if c[0] == 'queue':
        return '%s/queue:%s' % (c[1], c[2])
    return 'workload:%s' % c[1]


def hid(mech, c):
    return 'h-%s-%s' % (mech.lower().replace('_', '-'), comp_name(c))


def generate(view, det, edges):
    """Hypotheses (list of dicts, deterministic order) for a detected incident."""
    sig = det['signals']
    confirmed = det['confirmed']
    comps = {}   # component -> {'direct': bool, 'onset': float, 'symptoms': set(kinds), 'callers': set}

    def add(c, direct, onset, kind=None, caller=None):
        x = comps.setdefault(c, {'direct': False, 'onset': onset, 'symptoms': set(), 'callers': set()})
        x['direct'] = x['direct'] or direct
        x['onset'] = min(x['onset'], onset)
        if kind:
            x['symptoms'].add(kind)
        if caller:
            x['callers'].add(caller)
    # services whose own downstream calls fail or slow down (a confirmed dn_err / dn_lat signal): their HTTP symptoms can
    # be inherited from a callee, so they are implicated through a neighbour, not localized
    inherits = {s.service for s in confirmed if s.kind in ('dn_err', 'dn_lat')}
    for s in confirmed:
        onset = s.onset_time
        k, svc = s.kind, s.service
        if k in ('ds_err', 'ds_lat'):
            if s.key[3] in DATASTORE_MECHANISM:
                add(('datastore', svc, s.key[2], s.key[3]), True, onset, k)
            add(('service', svc), False, onset, k)
        elif k in ('q_lat', 'q_depth'):
            add(('queue', svc, s.key[2]), True, onset, k)
            add(('service', svc), False, onset, k)
        else:
            # a traffic drop (http_rate) is not a localizing anomaly (an upstream fault causes it downstream; see
            # queries.anomaly_context); nor are the HTTP symptoms of a service whose own downstream calls are anomalous
            add(('service', svc), k not in NON_LOCALIZING and svc not in inherits, onset, k)
            if k in ('dn_err', 'dn_lat'):
                for callee in sorted(edges.get(svc, {})):
                    add(('service', callee), False, onset, 'callee_of_' + k, caller=svc)
    for _, at, _, w in det['events']:
        add(('service', w) if w.startswith('svc-') else ('workload', w), True, at, 'k8s_crash_event')
    # dependency slots of implicated services compete even without their own confirmed signal
    for key in sorted(sig, key=lambda k: tuple(str(x) for x in k)):
        s = sig[key]
        if ('service', s.service) not in comps:
            continue
        on = comps[('service', s.service)]['onset']
        if s.kind == 'ds_lat' and s.key[3] in DATASTORE_MECHANISM:
            add(('datastore', s.service, s.key[2], s.key[3]), False, on)
        elif s.kind == 'q_lat':
            add(('queue', s.service, s.key[2]), False, on)
    ranked = sorted(comps, key=lambda c: (not comps[c]['direct'], comps[c]['onset'], comp_name(c)))
    ranked = [c for c in ranked if comps[c]['direct']] + [c for c in ranked if not comps[c]['direct']][:MAX_INDIRECT]
    hyps = []
    for c in ranked:
        info = comps[c]
        sym = info['symptoms']
        if c[0] == 'service':
            mechs = []
            if sym & {'http_err', 'dn_err', 'callee_of_dn_err', 'ds_err'}:
                mechs.append('ERROR_RATE')
            if sym & {'http_lat', 'dn_lat', 'callee_of_dn_lat', 'ds_lat', 'q_lat'}:
                mechs.append('LATENCY')
            if sym & {'http_lat', 'inflight'}:
                mechs.append('RESOURCE_SATURATION')
            mechs += ['POD_CRASH', 'BAD_DEPLOY']
        elif c[0] == 'datastore':
            mechs = [DATASTORE_MECHANISM[c[3]]]
        elif c[0] == 'queue':
            mechs = ['QUEUE_CONSUMER_SLOWDOWN']
        else:
            mechs = ['POD_CRASH']
        for m in mechs:
            hyps.append({'hypothesis_id': hid(m, c), 'mechanism': m, 'component': c, 'suspected_component': comp_name(c),
                         'statement': STATEMENT[m] % comp_name(c), 'direct': info['direct'],
                         'callers': sorted(info['callers']),
                         'weight': MECHANISM_WEIGHT[m] * (DIRECT if info['direct'] else INDIRECT)})
    total = sum(h['weight'] for h in hyps) or 1.0
    for h in hyps:
        h['prior'] = r6((1.0 - PRIOR_UNKNOWN) * h['weight'] / total)
        h['prior_reason'] = 'mechanism weight %.2f x %s component (%s)' % (
            MECHANISM_WEIGHT[h['mechanism']], 'direct' if h['direct'] else 'indirect',
            'own confirmed signal' if h['direct'] else 'implicated through a neighbour')
    hyps.append({'hypothesis_id': 'h-unknown-incident', 'mechanism': 'UNKNOWN', 'component': ('incident',),
                 'suspected_component': 'unlocalized', 'statement': STATEMENT['UNKNOWN'] % 'unlocalized',
                 'direct': False, 'callers': [], 'weight': 0.0, 'prior': PRIOR_UNKNOWN,
                 'prior_reason': 'fixed residual prior for unmodelled causes'})
    return hyps


def candidate_queries(h):
    """(kind, target) queries that can discriminate hypothesis h."""
    c = h['component']
    q = []
    if c[0] == 'service':
        s = c[1]
        q = [('METRIC_RANGE', 'service:' + s), ('K8S_STATUS', 'workload:' + s), ('TRACE_LOOKUP', 'service:' + s),
             ('LOG_SEARCH', 'service:' + s), ('TOPOLOGY', 'callgraph')]
        q += [('TRACE_LOOKUP', 'service:' + caller) for caller in h['callers']]
    elif c[0] == 'datastore':
        q = [('METRIC_RANGE', 'datastore:%s/%s/%s' % (c[1], c[2], c[3])), ('LOG_SEARCH', 'service:' + c[1]),
             ('TRACE_LOOKUP', 'service:' + c[1]), ('TOPOLOGY', 'callgraph')]
    elif c[0] == 'queue':
        q = [('METRIC_RANGE', 'queue:%s/%s' % (c[1], c[2])), ('TRACE_LOOKUP', 'service:' + c[1]),
             ('LOG_SEARCH', 'service:' + c[1]), ('TOPOLOGY', 'callgraph')]
    elif c[0] == 'workload':
        q = [('K8S_STATUS', 'workload:' + c[1])]
    return q
