"""Pluggable criterion-metric registry of the independent evaluator.

Each metric computes one value of a judged window w against the episode baseline B. The arguments every metric receives:
  ctx    the evaluation context (ctx.x export, ctx.target_service, ctx.target_slot, ctx.telemetry, ctx.pre pre-injection window)
  B      baseline window; w the judged window; after the window a pod replacement is judged in; gw the window of a gauge criterion.
It returns (value, '') or (0.0, reason) when the evidence does not determine the value (the criterion is then MISSING, never 0).

The closed Q01 v1-v3 catalogue is registered here for contracts v1-v3. Contract 4 mechanism metrics (the I10 metric catalogue:
F01 visibility, F02 amplification, F03 binomial error, F04 lock-wait / 55P03, F05-F09 datastore / dependency / queue) are added with
register() under that contract, each with its own no-change rule, without touching the v1-v3 entries.
"""
from . import prom

V1_V3 = ('arena.d9.q01.v1', 'arena.d9.q01.v2', 'arena.d9.q01.v3')

TARGET_P95_DELTA_S = 'target_http_p95_delta_s'
TARGET_NON2XX_DELTA = 'target_non2xx_ratio_delta'
NS_NON2XX_DELTA = 'ns_non2xx_ratio_delta'
SLOT_OP_RATE_RATIO = 'slot_op_rate_ratio'
SLOT_DATASTORE_P95_DELTA_S = 'slot_datastore_p95_delta_s'
SLOT_QUEUE_DEPTH_GROWTH = 'slot_queue_depth_growth'
TARGET_POD_REPLACED = 'target_pod_replaced'


class Metric(object):
    def __init__(self, name, description, compute, no_change, contracts, covers=None):
        self.name, self.description, self.compute = name, description, compute
        self.no_change = no_change          # the value of an episode with no effect at all (for the excludes-no-change rule)
        self.contracts = tuple(contracts)
        self.covers = covers                # (export metric, selector kind) whose coverage the metric requires, or None


_REGISTRY = {}


def register(metric):
    for c in metric.contracts:
        key = (c, metric.name)
        if key in _REGISTRY:
            raise ValueError('metric %s already registered for %s' % (metric.name, c))
        _REGISTRY[key] = metric


def get(name, contract):
    return _REGISTRY.get((contract, name))


def known(name, contract):
    return (contract, name) in _REGISTRY


def names(contract):
    return sorted(n for c, n in _REGISTRY if c == contract)


def excludes_no_change(name, op, value):
    """The criterion fails for an episode without any effect (the no-change value of its metric)."""
    m = next((m for (c, n), m in _REGISTRY.items() if n == name), None)
    base = m.no_change if m is not None else 0.0
    if name == TARGET_POD_REPLACED:
        return op == '>=' and value > 0
    return (op == '>=' and value > base) or (op == '<=' and value < base)


# ------------------------------------------------------------------ selectors

def _sel(ctx, kind):
    if kind == 'target':
        return {'service': ctx.target_service}
    if kind == 'slot':
        return {'service': ctx.target_service, 'datastore_slot': ctx.target_slot}
    if kind == 'queue':
        return {'service': ctx.target_service, 'queue_slot': ctx.target_slot}
    return {}


def _covered(ctx, metric, selector, B, judged):
    ss = ctx.x.sel(metric, selector)
    tel = ctx.telemetry
    for name, win in (('baseline', B), ('judged', judged)):
        ok, why = prom.coverage(ss, win, tel['min_samples'], tel['max_gap_seconds'])
        if not ok:
            return '%s %s %s window: %s' % (metric, selector, name, why)
    return ''


def _delta(f, B, w):
    b, why = f(B)
    if why:
        return 0.0, 'baseline: ' + why
    v, why = f(w)
    if why:
        return 0.0, why
    return v - b, ''


def _needs_slot(metric_file):
    return metric_file in ('datastore_ops_total', 'datastore_duration_seconds_bucket', 'queue_depth')


def with_coverage(metric_file, kind, gauge=False):
    """Decorator: the metric's own selected series must cover the baseline and the judged window (an absent or stopped series is
    MISSING, never a zero). Datastore / queue series are required only when the target has a slot."""
    def wrap(fn):
        def run(ctx, B, w, after, gw):
            if ctx.target_slot or not _needs_slot(metric_file):
                why = _covered(ctx, metric_file, _sel(ctx, kind), B, gw if gauge else w)
                if why:
                    return 0.0, why
            return fn(ctx, B, w, after, gw)
        return run
    return wrap


@with_coverage('http_request_duration_seconds_bucket', 'target')
def _target_p95(ctx, B, w, after, gw):
    t = _sel(ctx, 'target')
    return _delta(lambda win: ctx.x.quantile(0.95, 'http_request_duration_seconds_bucket', t, win), B, w)


@with_coverage('http_requests_total', 'target')
def _target_non2xx(ctx, B, w, after, gw):
    t = _sel(ctx, 'target')
    return _delta(lambda win: ctx.x.non2xx_ratio(t, win), B, w)


@with_coverage('http_requests_total', 'ns')
def _ns_non2xx(ctx, B, w, after, gw):
    return _delta(lambda win: ctx.x.non2xx_ratio({}, win), B, w)


@with_coverage('datastore_duration_seconds_bucket', 'slot')
def _slot_p95(ctx, B, w, after, gw):
    if not ctx.target_slot:
        return 0.0, 'the target has no datastore slot'
    s = _sel(ctx, 'slot')
    return _delta(lambda win: ctx.x.quantile(0.95, 'datastore_duration_seconds_bucket', s, win), B, w)


@with_coverage('datastore_ops_total', 'slot')
def _slot_op_rate(ctx, B, w, after, gw):
    if not ctx.target_slot:
        return 0.0, 'the target has no datastore slot'
    s = _sel(ctx, 'slot')
    b, why = ctx.x.rate('datastore_ops_total', s, B)
    if why:
        return 0.0, 'baseline: ' + why
    if not (b > 0):
        return 0.0, 'baseline: no datastore operation'
    v, why = ctx.x.rate('datastore_ops_total', s, w)
    if why:
        return 0.0, why
    return v / b, ''


@with_coverage('queue_depth', 'queue', gauge=True)
def _queue_growth(ctx, B, w, after, gw):
    if not ctx.target_slot:
        return 0.0, 'the target has no queue slot'
    q = _sel(ctx, 'queue')
    b, ok1 = ctx.x.gauge_max('queue_depth', q, B)
    v, ok2 = ctx.x.gauge_max('queue_depth', q, gw)
    if not ok1 or not ok2:
        return 0.0, 'queue_depth: no sample of the target queue slot'
    return v - b, ''


def _pod_replaced(ctx, B, w, after, gw):
    pods = ctx.x.pods_of(ctx.target_service)
    tel = ctx.telemetry
    for name, win in (('baseline', B), ('after', after)):
        ok, why = prom.coverage(pods, win, tel['min_samples'], tel['max_gap_seconds'])
        if not ok:
            return 0.0, "up of the target's pods, %s window: %s" % (name, why)
    before = ctx.x.pods_reporting(ctx.target_service, B)
    later = ctx.x.pods_reporting(ctx.target_service, after)
    if not before or not later:
        return 0.0, 'up: no pod of the target reports in the baseline or after the effect'
    if ctx.x.pods_reporting(ctx.target_service, ctx.pre) != before:
        return 0.0, "the target's pods changed between the baseline and the application"
    return (0.0 if before & later else 1.0), ''


for _name, _desc, _fn, _nc in (
        (TARGET_P95_DELTA_S, 'target service http p95 (window) - (baseline), seconds', _target_p95, 0.0),
        (TARGET_NON2XX_DELTA, 'target service non-2xx ratio (window) - (baseline)', _target_non2xx, 0.0),
        (NS_NON2XX_DELTA, 'namespace non-2xx ratio (window) - (baseline)', _ns_non2xx, 0.0),
        (SLOT_OP_RATE_RATIO, 'target datastore slot op rate (window) / (baseline)', _slot_op_rate, 1.0),
        (SLOT_DATASTORE_P95_DELTA_S, 'target datastore slot p95 (window) - (baseline), seconds', _slot_p95, 0.0),
        (SLOT_QUEUE_DEPTH_GROWTH, 'target queue slot depth max (window) - max (baseline)', _queue_growth, 0.0),
        (TARGET_POD_REPLACED, '1 when no baseline pod of the target reports after the window and a new one does, else 0',
         _pod_replaced, 0.0)):
    register(Metric(_name, _desc, _fn, _nc, V1_V3))
