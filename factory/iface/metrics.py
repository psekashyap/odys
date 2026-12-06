"""I10 odys.factory.v2.metric-catalogue.v1: the mechanism evidence metrics a fault requirement, a science policy or a contract
check may name.

Seeded with the closed Q01 metric set (arena/internal/factory/quiescence/tolerances.go `Metrics`, the seven names a v1-v3 tolerance
record may carry; `q01_v3_supported: true`) plus the mechanism metrics the generalized families and compounds need beyond them
(`q01_v3_supported: false`: the evaluator workstream F must extend quiescence-eval / the V2 evaluator, or a generalized
arena.d9.q01-tolerances.v4, before a contract check on such a metric can be judged).

Each entry: unit, statistic, series (whose observations), source {series: Prometheus metric names exported by the arena runtime
(arena/internal/telemetry/metrics.go), query: the selection and arithmetic}, aggregation, families that use it, histogram (its
resolution is bounded by bucket bounds) and q01_v3_supported. Names are stable identifiers: a rename is a catalogue bump.

binomial_upper (1.6 FIX, LEAD ruling on REVIEW-GEN-F-2960a99 M-2): the one-sided upper binomial test the evaluators (Q01 v4 test
`binomial_upper`) apply to an exact_binomial proportion metric (target_non2xx_exact_binomial). H0: p_w <= p_B + d against
H1: p_w > p_B + d, with p_B the baseline proportion. The baseline is ESTIMATED, never a known plug-in: at the check's level
alpha_i, U_B is the one-sided Clopper-Pearson upper bound of p_B at alpha_i / 2 (from the baseline k_B of n_B), and the window's
k_w of n_w is tested exactly against Binomial(n_w, min(1, U_B + d)) at alpha_i / 2; by the union bound the size is <= alpha_i for
any true p_B. (Testing against p_B + d as if p_B were known exceeds the design level: up to 2.9x at the review's probes.)

Effective counts (1.7 amended, D-STAT-1, REVIEW-STATISTICAL-GEN-A r6r4 NEW-2; 1.8 FIX, REVIEW-GEN-F-DELTA2-037054e D-1 / D-2):
EVERY binomial statistic (the tests binomial_upper, binomial_band, binomial_two_sided and the exact_binomial entries) is judged on
dispersion-deflated effective counts, never on the raw counts (raw beta-binomial over-dispersed counts break the binomial size:
union-bound CP reaches about 1.8 alpha at phi = 3). infl >= 1 is the check's I4 n_effective_rule.inflation (the upper-CI phi x
tau). Rounding is DIRECTIONAL and conservative (1.8; was floor for every count):
  binomial_upper      (PASS = H0 rejected) k_w and n_B round DOWN (floor), n_w and k_B round UP (ceil);
  binomial_two_sided  (FAIL = not consistent) n_eff = ceil(n / infl); the test is evaluated at k_eff = floor(k / infl) AND at
                      ceil(k / infl), and the LARGER p-value is used;
  binomial_band       the decision uses the RAW k / n (a ratio, not a count test); feasibility uses n_eff = floor(n / infl).
Every division is defined as floor(x / infl + 1e-9) and ceil(x / infl - 1e-9) in IEEE double (eff_floor / eff_ceil), so an
exact multiple is not off by one (33 / 1.1 is 30, not the IEEE 29.999...). The union-bound Clopper-Pearson rule above stays the r3
test; Chan's exact unconditional test is deferred (not part of I10).

Compound metrics (1.10, D): the compound_only entries are judged in the compound tolerances record, arena.d9.q01-tolerances.v4
with fault_count N (the number of compound members, N >= 2), and every compound_only aggregation is a TEST AT THE CHECK'S
design_alpha (its intervals are (1 - design_alpha) intervals, not a fixed 95 %).

Endpoint filtering (1.6, REVIEW-GEN-F MINOR-5): NO I10 query filters endpoints. In particular the evaluators'
NON_BUSINESS_ENDPOINTS exclusion (health / readiness / metrics paths) is NOT part of any I10 query unless the entry says so (no
entry says so in 1.6). An evaluator that filters must request an I10 change, which names the filter in the entry's query.
"""
import math
import re

from .. import common
from . import _v

SCHEMA = common.schema('metric-catalogue')
STATISTICS = ('quantile_delta', 'quantile_ratio', 'ratio_delta', 'rate_ratio', 'rate_delta', 'gauge_growth', 'gauge_rate', 'event',
              'exact_binomial', 'fraction', 'duration', 'interaction_contrast', 'attribution',
              'quantile_rel_delta', 'rate', 'level', 'count', 'counter_advance',                     # 1.1 additions
              'two_sample_departure')                                                                # 1.7
SERIES = ('target', 'namespace', 'slot', 'queue', 'pod', 'edge', 'system', 'member',
          'judged')     # 1.7: the series of the check being guarded (gate_a_departure)
UNITS = ('s', 'ratio', 'fraction', 'per_s', 'messages', 'count', 'bool', 'probability', 'dimensionless')   # 1.7: dimensionless

# The closed Q01 v1-v3 metric names (tolerances.go Metrics; pinned against the Go source by the tests).
Q01_V3_METRICS = ('target_http_p95_delta_s', 'target_non2xx_ratio_delta', 'ns_non2xx_ratio_delta', 'slot_op_rate_ratio',
                  'slot_datastore_p95_delta_s', 'slot_queue_depth_growth', 'target_pod_replaced')

ENTRY = _v.Obj({'unit': _v.Enum(*UNITS), 'description': _v.Str(), 'statistic': _v.Enum(*STATISTICS), 'series': _v.Enum(*SERIES),
                'source': _v.Obj({'series': _v.List(_v.Str(_v.NAME_RE), 1, 16), 'query': _v.Str()}),
                'aggregation': _v.Str(), 'families': _v.List(_v.Str(_v.FAMILY_RE), 0, 32), 'histogram': _v.Bool(),
                'q01_v3_supported': _v.Bool()},
               {'compound_only': _v.Bool(), 'notes': _v.Str()})
NAME_RE = re.compile(r'^[a-z][a-z0-9_]{1,63}$')

REQUIRED = {'schema': _v.Const(SCHEMA), 'catalogue_id': _v.Str(_v.LID_RE), 'version': _v.Int(1), 'q01_reference': _v.Obj(
    {'source': _v.Str(), 'metrics': _v.List(_v.Str(NAME_RE), 1, 64)}), 'metrics': _v.Map(ENTRY, NAME_RE, 1, 256),
    'content_sha256': _v.Sha()}
OPTIONAL = {'notes': _v.Str()}
SPEC = _v.Obj(REQUIRED, OPTIONAL)

HTTP, HIST = 'http_requests_total', 'http_request_duration_seconds_bucket'
DSOPS, DSHIST = 'datastore_ops_total', 'datastore_duration_seconds_bucket'
QDEPTH, QCCNT, QCSUM = 'queue_depth', 'queue_consume_duration_seconds_count', 'queue_consume_duration_seconds_sum'
DCALLS, DATT = 'downstream_calls_total', 'downstream_attempts_total'
KOFF = 'queue_kafka_partition_offset'   # telemetry/kafka_offsets.go KafkaPartitionOffsetMetric {service, queue_slot, partition, offset}
ALL = ['F%02d' % i for i in range(1, 10)]


# 1.6 FIX (REVIEW-GEN-F-2960a99 M-2, LEAD ruling): the shared binomial_upper text (was "vs the baseline p0", a plug-in).
BINOMIAL_UPPER_AGGREGATION = ('binomial_upper: H0 p_w <= p_B + d vs H1 p_w > p_B + d; the baseline p_B is estimated, not a known '
                              'plug-in: U_B = one-sided Clopper-Pearson upper bound of p_B (k_B of n_B) at alpha_i / 2, and k_w of '
                              'n_w is tested exactly against Binomial(n_w, min(1, U_B + d)) at alpha_i / 2; size <= alpha_i by the '
                              'union bound')
# 1.7 amended (D-STAT-1): the shared effective-count text every binomial entry carries.
BINOMIAL_EFFECTIVE_COUNTS = ("on dispersion-deflated effective counts, infl = the check's I4 n_effective_rule.inflation (>= 1, "
                             'upper-CI phi x tau), rounded conservatively (1.8): binomial_upper floors k_w and n_B and ceils n_w and '
                             'k_B; binomial_two_sided uses n_eff = ceil(n / infl) and the larger p of k_eff = floor and ceil(k / '
                             'infl); binomial_band decides on the raw k / n and checks feasibility at n_eff = floor(n / infl); '
                             'floor(x / infl + 1e-9), ceil(x / infl - 1e-9)')
EFF_EPS = 1e-9


def eff_floor(x, infl):
    """floor(x / infl) of an effective count, exact at multiples (1.8, D-2)."""
    return math.floor(x / infl + EFF_EPS)


def eff_ceil(x, infl):
    """ceil(x / infl) of an effective count, exact at multiples (1.8, D-2)."""
    return math.ceil(x / infl - EFF_EPS)


def effective_counts(test, infl, k_w=None, n_w=None, k_b=None, n_b=None):
    """The 1.8 directional effective counts of one binomial check (the reference the evaluators mirror).
    binomial_upper     -> {k_w, n_w, k_b, n_b}: k_w, n_b floored; n_w, k_b ceiled.
    binomial_two_sided -> {k_w: [floor, ceil], n_w: ceil} (use the larger p over the two k_w).
    binomial_band      -> {n_w: floor} (feasibility only; the decision is on the raw k / n)."""
    if test == 'binomial_upper':
        return {'k_w': eff_floor(k_w, infl), 'n_w': eff_ceil(n_w, infl), 'k_b': eff_ceil(k_b, infl), 'n_b': eff_floor(n_b, infl)}
    if test == 'binomial_two_sided':
        return {'k_w': sorted({eff_floor(k_w, infl), eff_ceil(k_w, infl)}), 'n_w': eff_ceil(n_w, infl)}
    if test == 'binomial_band':
        return {'n_w': eff_floor(n_w, infl)}
    raise ValueError('not a binomial test: %r' % test)
BINOMIAL_UPPER_AGGREGATION = BINOMIAL_UPPER_AGGREGATION + '; ' + BINOMIAL_EFFECTIVE_COUNTS
ENDPOINT_FILTER_NOTE = ('no I10 query filters endpoints: NON_BUSINESS_ENDPOINTS filtering is not part of any query unless the entry '
                        'says so; an evaluator that filters must request an I10 change')
LOCK_WAIT_THRESHOLD_S = 0.25        # intervention.LockWaitThreshold
LOCK_WAIT_BOUND_MAX_S = 1.0         # 1.5: a bound at or above 1.0 s no longer measures the 250 ms lock wait


def lock_wait_bound_s(bounds_s):
    """slot_lock_wait_fraction's threshold (1.5): the first planned histogram bound >= 0.25 s, or None (not measurable; the family
    refuses TELEMETRY) when no bound lies in [0.25, 1.0) s."""
    b = next((x for x in sorted(bounds_s) if x >= LOCK_WAIT_THRESHOLD_S), None)
    return b if b is not None and b < LOCK_WAIT_BOUND_MAX_S else None


def _m(unit, statistic, series, source, query, aggregation, families, q01, description, histogram=False, **kw):
    e = {'unit': unit, 'statistic': statistic, 'series': series, 'source': {'series': list(source), 'query': query},
         'aggregation': aggregation, 'families': list(families), 'histogram': histogram, 'q01_v3_supported': q01,
         'description': description}
    e.update(kw)
    return e


CATALOGUE = {
    # ---- the closed Q01 v1-v3 set (descriptions = tolerances.go Metrics)
    'target_http_p95_delta_s': _m('s', 'quantile_delta', 'target', [HIST], 'sum by (le) increase(%s{service=<target>}[window])' % HIST,
                                  'p95 from merged bucket increases (window) - p95 (baseline)', ['F02', 'F05'], True,   # 1.4: F05
                                  'target service http p95 (window) - (baseline), seconds', histogram=True),
    'target_non2xx_ratio_delta': _m('ratio', 'ratio_delta', 'target', [HTTP], 'increase(%s{service=<target>,status!~"2.."}) / '
                                    'increase(%s{service=<target>})' % (HTTP, HTTP), 'ratio (window) - ratio (baseline)',
                                    ['F01', 'F03', 'F06'], True, 'target service non-2xx ratio (window) - (baseline)'),
    'ns_non2xx_ratio_delta': _m('ratio', 'ratio_delta', 'namespace', [HTTP], 'increase(%s{status!~"2.."}) / increase(%s) over the '
                                'namespace' % (HTTP, HTTP), 'ratio (window) - ratio (baseline)', ['F03', 'F04', 'F06'], True,   # 1.5: F03, F06
                                'namespace non-2xx ratio (window) - (baseline)'),
    'slot_op_rate_ratio': _m('ratio', 'rate_ratio', 'slot', [DSOPS], 'rate(%s{service=<target>,datastore_slot=<slot>})' % DSOPS,
                             'op rate (window) / op rate (baseline)', ['F04'], True,
                             'target datastore slot op rate (window) / (baseline)'),
    'slot_datastore_p95_delta_s': _m('s', 'quantile_delta', 'slot', [DSHIST], 'sum by (le) increase(%s{service=<target>,'
                                     'datastore_slot=<slot>}[window])' % DSHIST, 'p95 (window) - p95 (baseline)',
                                     ['F05', 'F09'], True, 'target datastore slot p95 (window) - (baseline), seconds', histogram=True),
    'slot_queue_depth_growth': _m('messages', 'gauge_growth', 'queue', [QDEPTH], '%s{service=<target>,queue_slot=<slot>}' % QDEPTH,
                                  'max (window) - max (baseline)', ['F07', 'F08'], True,
                                  'target queue slot depth max (window) - max (baseline)'),
    'target_pod_replaced': _m('bool', 'event', 'pod', ['up', 'kube_events'],
                              'baseline pod set of <target> vs pods reporting after the window (up scrape instants; kube_events = the streaming pod-event log capture)', '1 | 0', ['F01'], True,
                              '1 when no baseline pod of the target reports after the window and a new one does, else 0'),
    # ---- F01 pod replacement / visibility (PV-F01V-1 as a world-derived check)
    'target_readiness_gap_s': _m('s', 'duration', 'pod', ['up', 'kube_events'],
                                 'last Ready instant of the replaced pod -> first Ready instant of its replacement',
                                 'duration (per crash event)', ['F01'], False,
                                 'time the target had no Ready replacement serving (pod replacement latency)'),
    'caller_visible_error_ratio_delta': _m('ratio', 'ratio_delta', 'edge', [DCALLS], 'increase(%s{call_slot=<edge to target>,'
                                           'outcome!="ok"}) / increase(%s{call_slot=<edge to target>})' % (DCALLS, DCALLS),
                                           'ratio (window) - ratio (baseline)', ['F01'], False,
                                           'caller-side failed-call ratio on the edges into the target: the crash visible to callers'),
    # ---- F02 latency (relative form for a baseline-relative MDE) and internal amplification
    'target_http_p95_ratio': _m('ratio', 'quantile_ratio', 'target', [HIST], 'as target_http_p95_delta_s', 'p95 (window) / p95 (baseline)',
                                ['F02'], False, 'target service http p95 (window) / (baseline)', histogram=True),
    'ns_internal_http_rate_ratio': _m('ratio', 'rate_ratio', 'namespace', [HTTP], 'rate(%s) over the namespace minus the front '
                                      'door service' % HTTP, 'internal rate (window) / internal rate (baseline)', ['F02'], False,
                                      'internal (non front-door) HTTP request rate amplification during the effect'),
    'downstream_retry_fraction': _m('fraction', 'fraction', 'edge', [DATT], 'increase(%s{attempt!="1"}) / increase(%s) on the '
                                    'callers of the target' % (DATT, DATT), 'fraction (window)', ['F02'], False,
                                    'retry attempts per downstream attempt into the target (internal amplification by retry)'),
    # ---- F03 non-2xx as an exact binomial (C4)
    'target_non2xx_exact_binomial': _m('probability', 'exact_binomial', 'target', [HTTP], 'k = increase(%s{service=<target>,'
                                       'status!~"2.."}), n = increase(%s{service=<target>}) over the window' % (HTTP, HTTP),
                                       BINOMIAL_UPPER_AGGREGATION, ['F03'], False,
                                       'exact binomial test of the target non-2xx count against the measured baseline ratio, the '
                                       'baseline bounded by its Clopper-Pearson upper bound (never a known plug-in)'),
    # ---- F04 lock-wait / 55P03 timeout rate / slot op rate
    # 1.5 (C-F04): the threshold is the first PLANNED histogram bound >= 0.25 s (lock_wait_bound_s), not a literal le=0.25.
    'slot_lock_wait_fraction': _m('fraction', 'fraction', 'slot', [DSHIST], 'fraction of %s{service=<target>,datastore_slot=<slot>} '
                                  'observations above le=<b>, b = the first planned histogram bound >= 0.25 s '
                                  '(intervention.LockWaitThreshold 250 ms; 0.25033 on the log layouts); not measurable, and the '
                                  'family refuses TELEMETRY, when no bound lies in [0.25, 1.0) s' % DSHIST,
                                  'fraction (window) - fraction (baseline)', ['F04'], False,
                                  'share of slot lock waits above the first planned histogram bound >= 0.25 s', histogram=True),
    'slot_lock_timeout_rate': _m('per_s', 'rate_delta', 'slot', [DSOPS], 'rate(%s{service=<target>,datastore_slot=<slot>,'
                                 'outcome="timeout"}) (SQLSTATE 55P03 at lock_timeout_ms maps to outcome timeout)' % DSOPS,
                                 'rate (window) - rate (baseline)', ['F04'], False,
                                 'slot operations refused at lock_timeout (55P03) per second'),
    # ---- F05 / F09 datastore slot latency beyond the p95 delta
    'slot_datastore_slow_fraction': _m('fraction', 'fraction', 'slot', [DSHIST], 'fraction of %s{service=<target>,datastore_slot='
                                       '<slot>} above the member slow_threshold_s' % DSHIST, 'fraction with Wilson CI (window vs baseline)',
                                       ['F05', 'F09'], False, 'slot operations slower than the declared threshold', histogram=True),
    # ---- F07 / F08 queue growth vs measured arrival and consumer rate
    'slot_queue_growth_rate': _m('per_s', 'gauge_rate', 'queue', [QDEPTH], 'least-squares slope of %s{service=<target>,queue_slot=<slot>} '
                                 'over the window (real scrape instants)' % QDEPTH, 'slope (window)', ['F07', 'F08'], False,
                                 'queue depth growth rate during the effect (fluid model: arrival - fault service rate)'),
    'slot_queue_arrival_rate': _m('per_s', 'gauge_rate', 'queue', [QDEPTH, QCCNT], 'd depth / dt + rate(%s) on {service=<target>,'
                                  'queue_slot=<slot>}' % QCCNT, 'rate (baseline)', ['F07', 'F08'], False,
                                  'message arrival rate of the target queue slot (conservation: growth + consumption)'),
    'slot_queue_consume_rate_ratio': _m('ratio', 'rate_ratio', 'queue', [QCCNT], 'rate(%s{service=<target>,queue_slot=<slot>})' % QCCNT,
                                        'consume rate (window) / consume rate (baseline)', ['F07', 'F08'], False,
                                        'consumer service rate under the fault relative to the healthy consumer'),
    'slot_queue_handler_mean_s': _m('s', 'ratio_delta', 'queue', [QCSUM, QCCNT], 'increase(%s) / increase(%s) on {service=<target>,'
                                    'queue_slot=<slot>}' % (QCSUM, QCCNT), 'mean (window) - mean (baseline)', ['F07', 'F08'], False,
                                    'consumer handler time per delivery (F08 delay_ms adds to it; F07 baseline service time)'),
    # ---- 1.1 additions (stationarity / baseline levels, Kafka offsets, queue arrivals)
    'ns_http_p95_rel_delta': _m('ratio', 'quantile_rel_delta', 'namespace', [HIST], 'sum by (le) increase(%s[window]) over the namespace' % HIST,
                                '(p95 (window) - p95 (baseline)) / p95 (baseline)', ALL, False,
                                'namespace http p95 relative change (window vs baseline)', histogram=True,
                                notes='tolerances.go Stationarity.P95RelDelta judges this quantity inside Q01-PRE-INJECTION / '
                                      'Q01-POST-RECOVERY, but it is not a name of the closed Metrics criterion set'),
    'ns_request_rate': _m('per_s', 'rate', 'namespace', [HTTP], 'sum(rate(%s)) over the namespace' % HTTP, 'rate (window)', ALL, False,
                          'namespace HTTP request rate (baseline.min_requests_per_second and power planning)'),
    'baseline_non2xx_level': _m('ratio', 'level', 'namespace', [HTTP], 'increase(%s{status!~"2.."}) / increase(%s) over the baseline'
                                % (HTTP, HTTP), 'ratio (baseline)', ALL, False,
                                'healthy namespace non-2xx ratio level (Q01 baseline.max_non2xx_ratio judges it)'),
    'baseline_queue_level': _m('messages', 'level', 'queue', [QDEPTH], 'max %s{service=<target>,queue_slot=<slot>} over the baseline'
                               % QDEPTH, 'max (baseline)', ['F07', 'F08'], False,
                               'healthy queue depth level (Q01 baseline.max_queue_depth judges it)'),
    # 1.4 FIX (LEAD ruling, C-F07): log_end - position, the unread backlog; it was log_end - committed. For a fetch pause the
    # position is the mechanism-proximal quantity; committed lags position by the commit interval, noise unrelated to the mechanism.
    'kafka_offset_lag_growth': _m('messages', 'gauge_growth', 'queue', [KOFF], '%s{offset="log_end"} - %s{offset="position"} summed over '
                                  'partitions on {service=<target>,queue_slot=<slot>}' % (KOFF, KOFF), 'max lag (window) - max lag (baseline)',
                                  ['F07'], False, 'unread backlog growth on the target topic: log_end - consumer position (not the '
                                  'committed offset), summed over partitions'),
    'kafka_position_advance': _m('messages', 'counter_advance', 'queue', [KOFF], '%s{offset="position"} increase summed over partitions on '
                                 '{service=<target>,queue_slot=<slot>}' % KOFF, 'advance (window) / advance (baseline)', ['F07'], False,
                                 'consumer position advance: about 0 while the fetch is paused (F07 mechanism)'),
    'queue_arrival_count': _m('messages', 'count', 'queue', [QDEPTH, QCCNT], 'per window: depth(end) - depth(start) + increase(%s) on '
                              '{service=<target>,queue_slot=<slot>}' % QCCNT, 'count per window (I1 arrival_counts)', ['F07', 'F08'], False,
                              'messages arriving at the target queue slot per window (conservation of messages)'),
    # ---- 1.2 additions
    'queue_redelivered_total': _m('messages', 'count', 'queue', ['queue_redelivered_total'],
                                  'increase(queue_redelivered_total{service=<target>,queue_slot=<slot>}) per window', 'count (window) - '
                                  'count (baseline)', ['F08'], False, 'RabbitMQ deliveries flagged redelivered on the target queue slot',
                                  notes='exported by arena/internal/telemetry/metrics.go as queue_redelivered_total{service,'
                                        'queue_slot} (QueueRedeliveredMetric, from gen-b 57d5626): it counts RabbitMQ '
                                        'delivery.Redelivered (arena/internal/queue/rabbitmq.go); a CounterVec child appears only at '
                                        'the first redelivery'),
    # ---- 1.7 (A): the Gate-A representativeness guard (I4 checks[].guard; r6 assumption N-3)
    'gate_a_departure': _m('dimensionless', 'two_sample_departure', 'judged', [HTTP, HIST, DSOPS, DSHIST, QDEPTH],
                           "the judged check's per-window statistic over the episode's own pre-injection baseline windows, against "
                           'the same statistic over the Gate-A windows of the same world',
                           "two-sided two-sample test at the check's alpha; the variance includes the between-segment term and "
                           'the degrees of freedom are the effective blocks (batch means of the per-window statistic)', ALL, False,
                           'departure of the episode baseline from Gate-A: Gate-A was not representative, so a measured departure '
                           'downgrades every FAIL to MISSING (GUARD_DEPARTURE): INCONCLUSIVE (I4 1.9: role baseline, guard, '
                           'on_fail INCONCLUSIVE)'),
    'binomial_fraction_consistency': _m('probability', 'exact_binomial', 'target', [HTTP], 'k = increase(%s{service=<target>,'
                                        'status!~"2.."}), n = increase(%s{service=<target>}) over the window' % (HTTP, HTTP),
                                        'two-sided exact binomial p-value of k given n at the expected fraction p + (1 - p) * p0, '
                                        'p = error_ppm / 1e6 the injected error fraction and p0 the measured healthy baseline '
                                        'non-2xx fraction (an injected error and a baseline error are not both counted); '
                                        + BINOMIAL_EFFECTIVE_COUNTS,
                                        ['F03'], False, 'consistency of the observed non-2xx fraction with the expected fraction under '
                                        'injection, p + (1 - p) * p0 (two-sided; a departure either way refutes the mechanism)'),
    'latency_exceedance_fraction': _m('fraction', 'fraction', 'target', [HIST], '1 - cumulative(le=<threshold_s>) / cumulative(+Inf) of '
                                      'sum by (le) increase(%s{service=<target>}[window]) (a bound of histogram_bounds_s)' % HIST,
                                      'fraction (window) - fraction (baseline), Wilson CI', ['F02'], False,
                                      'target requests slower than the declared threshold (threshold must be a bucket bound)',
                                      histogram=True),
    # ---- compound interaction / attribution
    'compound_overlap_error_ratio_excess': _m('ratio', 'interaction_contrast', 'system', [HTTP], 'namespace non-2xx ratio over OVERLAP '
                                              'minus the larger member-ALONE ratio', 'difference counted only on disjoint Wilson (1 - design_alpha) CIs: a '
                                              "test at the check's design_alpha (1.10)",
                                              [], False, 'interaction on the system error ratio', compound_only=True),
    'compound_overlap_slow_fraction_excess': _m('fraction', 'interaction_contrast', 'system', [HIST], 'slow-request fraction over '
                                                'OVERLAP minus the larger member-ALONE fraction', 'difference on disjoint Wilson (1 - design_alpha) CIs: a test '
                                                "at the check's design_alpha (1.10)",
                                                [], False, 'interaction on the system slow-request fraction', histogram=True,
                                                compound_only=True),
    'compound_propagation_edge_error_ratio': _m('ratio', 'ratio_delta', 'edge', [DCALLS], 'increase(%s{service=<caller>,call_slot=<edge>,'
                                                'outcome!="ok"}) / increase(%s{...}) over OVERLAP vs baseline' % (DCALLS, DCALLS),
                                                'OVERLAP (1 - design_alpha) CI above the baseline CI: a test at the '
                                                "check's design_alpha (1.10)", [], False,
                                                'callee -> caller propagation on a declared causal_chain edge', compound_only=True),
    'compound_member_attribution': _m('bool', 'attribution', 'member', [HTTP, HIST, DSHIST, QDEPTH], "each member's own signal on its "
                                      'own target over its ALONE interval vs the baseline band', 'MANIFESTED per member (1 | 0), each a test at the '
                                      "check's design_alpha (1.10)", [], False,
                                      'per-member attribution of the compound effect', compound_only=True),
}


def example():
    rec = {'schema': SCHEMA, 'catalogue_id': 'odys-v2-mechanism-metrics', 'version': 1,
           'q01_reference': {'source': 'arena/internal/factory/q01/tolerances.go Metrics (closed v1-v3 set)',
                             'metrics': list(Q01_V3_METRICS)},
           'metrics': CATALOGUE, 'notes': ENDPOINT_FILTER_NOTE}      # 1.6 (REVIEW-GEN-F MINOR-5)
    return common.stamp(rec)


def names(catalogue=None):
    return set((catalogue or CATALOGUE).keys())


def _rules(o, out):
    _v.stamp_rule(o, out)
    q = o['q01_reference']['metrics']
    for n in q:
        if n not in o['metrics']:
            out.append('q01_reference.metrics: %s is not in the catalogue' % n)
        elif not o['metrics'][n]['q01_v3_supported']:
            out.append('metrics.%s: a Q01 v1-v3 metric must be q01_v3_supported' % n)
    for n, e in sorted(o['metrics'].items()):
        if e['q01_v3_supported'] and n not in q:
            out.append('metrics.%s: q01_v3_supported only for the closed Q01 set %s' % (n, q))
        if not e['families'] and not e.get('compound_only'):
            out.append('metrics.%s: names no family (only a compound_only metric may)' % n)


def validate(obj):
    return _v.run(SPEC, obj, _rules)


EXAMPLES = {SCHEMA: example}
SPECS = {SCHEMA: SPEC}
