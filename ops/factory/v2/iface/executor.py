"""I5 odys.factory.v2.executor-config.v1: the sealed executor configuration derived from one frozen experiment contract (I4).

It wraps the two Go-decoded documents unchanged in shape:
  experiment_options  arena.episodeharness.experiment-options.v2 = v1 (experiment_options.go ExperimentOptions: timing
                      {observation_window_s, baseline_s, faults[] {onset_s, ttl_s}, onset_jitter_s, recovery_observation_s,
                      recovery_grace_s}, targeted_load[] {service, milli_rps}; 1.2 optional recovery_anchor {mode after_restore_tail,
                      tail_s}, drain_policy, pre_injection_screen {metric internal_http_rps, amplification, stress, ceiling_rps},
                      scrape_interval_s) PLUS phase_policy (B1): adaptive.go PhasePolicy in whole
                      seconds {version, baseline_consecutive, baseline_poll_s, baseline_timeout_s, healthy_min_observation_s,
                      effect_min_evidence_s, effect_consecutive, effect_poll_s, recovery_min_evidence_s, recovery_consecutive,
                      recovery_poll_s}; 1.3 optional discovery_lag_s in (0, 60] with discovery_lag_provenance MEASURED |
                      DECLARED | ESTIMATE (each present exactly when the other is).
  world_overrides     arena.worldgen.world-overrides.v1 (overrides.go WorldOverrides: replicas[] {service, replicas},
                      lock_timeouts[] {datastore, lock_timeout_ms}, targeted_load[] {service, milli_rps}; 1.1 optional
                      latency_buckets {rule arena.telemetry.latency-buckets.log.v1, min_s, max_s, relative_width, bounds_s},
                      see log_buckets); null when none.
Recovery closing rule (1.3; Go experiment_options.go, mirrored by executor_config): the RECOVERY phase closes at
recovery_min_evidence_s + (recovery_consecutive - 1) x recovery_poll_s and is cut at recovery_observation_s; the slack between
them must be at least max(20 s, discovery_lag_s + recovery_poll_s), the 20 s being the default policy's own slack (2 s discovery
lag + 18 s margin) and discovery_lag_s = 2 s (DefaultTiming.PollInterval) when the keys are absent:
  recovery_observation_s >= recovery_min_evidence_s + (recovery_consecutive - 1) x recovery_poll_s
                            + max(20, discovery_lag_s + recovery_poll_s).
drain_policy (1.3): the arena drainprobe DefaultPolicy is queue_depth_floor 5, queue_depth_factor 2, rate_factor 1.5,
rate_slack_rps 2, lookback_s 30. A policy that is looser in any field (a larger floor, factor or slack; a lookback other than 30 s,
which changes what "recent" means) carries derivation {method, evidence_ids (>= 1), quantile in (0, 1)}: the measured basis that
justifies it. Bounds (non-vacuity caps, REVIEW-GO-SEMANTICS-GEN-B MAJOR-3): queue_depth_floor <= 100 (0.2 x the 500 guard queue
ceiling), rate_slack_rps <= 60 (0.2 x the 300 rps internal ceiling), both factors <= 5, lookback_s <= 300.
recovery_anchor (1.6 FIX, REVIEW-GO-SEMANTICS-GEN-B-DELTA-149edc6 N-1): {mode after_restore_tail, tail_s, max_inflight_s,
max_inflight_provenance} with tail_s <= max_inflight_s, so the excluded post-removal tail never outlasts the world's longest
in-flight call. max_inflight_s in (0, 300] is the world-derived maximum in-flight call duration computed by executor_config: the
max over synchronous paths from the front door of SUM over the path's edges of timeout_ms x (retries + 1) + backoff x retries,
plus the lock_timeout_ms of datastores on the path, plus the measured queue handler_mean_s of queues fed on the path.
max_inflight_provenance (MEASURED | DECLARED | ESTIMATE) is the weakest provenance of its inputs.
Sha pins: experiment_options_sha256 / world_overrides_sha256 are sha256 of common.canonical(<document>), and the producer writes
each file as exactly those bytes, so ARENA_V2_EXPERIMENT_OPTIONS_SHA256 is the sha of the file arena-gate reads.
contract_sha256 is the contract's scientific_sha256 (the contract's `executor` ref points back at this record's content_sha256;
it is outside the scientific hash, so there is no hash cycle).
The bounds below mirror checkExperiment / checkTargetedLoad / WorldOverrides.Validate so a producer fails early; Go stays
authoritative and a world-dependent check (service exists, postgres datastore) is Go's alone.
"""
import re

from .. import common
from . import _v

SCHEMA = common.schema('executor-config')
OPTIONS_SCHEMA = 'arena.episodeharness.experiment-options.v2'
OVERRIDES_SCHEMA = 'arena.worldgen.world-overrides.v1'
CONTRACT_SCHEMA = common.schema('experiment-contract', 2)
SCENARIOS = ('E1', 'E2', 'E3', 'E4')
MAX_WINDOW_S = 3599            # MaxExperimentWindow
MIN_BASELINE_S = 120           # MinBaselineBeforeOnset
MIN_ONSET_AFTER_BASELINE_S = 60
POLL_INTERVAL_S = 2            # DefaultTiming.PollInterval
MIN_LOCK_TIMEOUT_MS, MAX_LOCK_TIMEOUT_MS = 250, 1000   # exclusive
MAX_REPLICAS = 3
PHASE_POLICY_FIELDS = ('baseline_consecutive', 'baseline_poll_s', 'baseline_timeout_s', 'healthy_min_observation_s',
                       'effect_min_evidence_s', 'effect_consecutive', 'effect_poll_s', 'recovery_min_evidence_s',
                       'recovery_consecutive', 'recovery_poll_s')

STREAM = _v.Obj({'service': _v.Str(_v.DNS_RE), 'milli_rps': _v.Int(1, 3000)})
TIMING = _v.Obj({'observation_window_s': _v.Int(1, MAX_WINDOW_S), 'baseline_s': _v.Int(MIN_BASELINE_S),
                 'faults': _v.List(_v.Obj({'onset_s': _v.Int(0), 'ttl_s': _v.Int(1)}), 0, 8), 'onset_jitter_s': _v.Int(0),
                 'recovery_observation_s': _v.Int(1), 'recovery_grace_s': _v.Int(1)})
PHASE_POLICY = _v.Obj(dict({'version': _v.Str(re.compile(r'^arena\.phase-policy\.v[0-9]+$'))},
                           **{k: _v.Int(1, 86400) for k in PHASE_POLICY_FIELDS}),
                      {'discovery_lag_s': _v.Num(0, 60, lo_open=True),                             # 1.3 (B)
                       'discovery_lag_provenance': _v.Enum('MEASURED', 'DECLARED', 'ESTIMATE')})
DEFAULT_DISCOVERY_LAG_S = 2       # RecoveryDiscoveryLag = DefaultTiming.PollInterval
RECOVERY_SLACK_FLOOR_S = 20       # the default policy's slack: RecoveryDiscoveryLag 2 s + RecoveryMargin 18 s
# 1.2 (requested by B; optional): recovery anchor, queue / rate drain policy, pre-injection internal-rate screen, plan scrape interval.
MAX_INFLIGHT_PROVENANCES = ('MEASURED', 'DECLARED', 'ESTIMATE')
RECOVERY_ANCHOR = _v.Obj({'mode': _v.Const('after_restore_tail'), 'tail_s': _v.Int(1, 300),
                          'max_inflight_s': _v.Num(0, 300, lo_open=True),                                  # 1.6 FIX (N-1)
                          'max_inflight_provenance': _v.Enum(*MAX_INFLIGHT_PROVENANCES)})
# 1.3 FIX (REVIEW-GO-SEMANTICS-GEN-B-2ffda60 MAJOR-3): non-vacuity caps; was floor <= 500, factors <= 10, slack <= 300.
DRAIN_DEFAULT = {'queue_depth_floor': 5, 'queue_depth_factor': 2, 'rate_factor': 1.5, 'rate_slack_rps': 2, 'lookback_s': 30}
DRAIN_POLICY = _v.Obj({'queue_depth_floor': _v.Num(0, 100), 'queue_depth_factor': _v.Num(1, 5), 'rate_factor': _v.Num(1, 5),
                       'rate_slack_rps': _v.Num(0, 60), 'lookback_s': _v.Int(10, 300)},
                      {'derivation': _v.Obj({'method': _v.Str(), 'evidence_ids': _v.List(_v.Str(), 1, 256),
                                             'quantile': _v.Num(0, 1, True, True)})})
PRE_INJECTION_SCREEN = _v.Obj({'metric': _v.Const('internal_http_rps'), 'amplification': _v.Num(1, 1000), 'stress': _v.Num(1, 1000),
                               'ceiling_rps': _v.Num(0, 300, lo_open=True)})
OPTIONS = _v.Obj({'schema': _v.Const(OPTIONS_SCHEMA), 'timing': TIMING, 'phase_policy': PHASE_POLICY,
                  'targeted_load': _v.List(STREAM, 0, 2)},
                 {'recovery_anchor': RECOVERY_ANCHOR, 'drain_policy': DRAIN_POLICY, 'pre_injection_screen': PRE_INJECTION_SCREEN,
                  'scrape_interval_s': _v.Num(0, 60, lo_open=True)})
# 1.1 (requested by B): world-overrides.v1 optional latency_buckets, a log-spaced histogram bucket layout.
LATENCY_BUCKETS_RULE = 'arena.telemetry.latency-buckets.log.v1'
LATENCY_BUCKETS = _v.Obj({'rule': _v.Const(LATENCY_BUCKETS_RULE), 'min_s': _v.Num(0.0001), 'max_s': _v.Num(0, 30, lo_open=True),
                          'relative_width': _v.Num(0.02, 1.0), 'bounds_s': _v.List(_v.Num(0, lo_open=True), 4, 64)})
RATIO_TOL = 1e-5


def round6(x):
    return float('%.6g' % x)


def log_buckets(min_s, max_s, relative_width):
    """The reference latency_buckets construction: b0 = min_s, b(i+1) = round6(b(i) x (1 + relative_width)) until the first bound
    >= max_s (each step's rounding moves the ratio by at most (1 + w) x 5e-6 <= 1e-5)."""
    b = [round6(min_s)]
    while b[-1] < max_s:
        b.append(round6(b[-1] * (1 + relative_width)))
    return {'rule': LATENCY_BUCKETS_RULE, 'min_s': round6(min_s), 'max_s': round6(max_s), 'relative_width': round6(relative_width),
            'bounds_s': b}


def latency_buckets_rule(lb, at, out):
    b, w = lb['bounds_s'], lb['relative_width']
    for k in ('min_s', 'max_s', 'relative_width'):
        if round6(lb[k]) != lb[k]:
            out.append('%s.%s: must be rounded to 6 significant digits' % (at, k))
    bad = [i for i, x in enumerate(b) if round6(x) != x]
    if bad:
        out.append('%s.bounds_s: values %s are not rounded to 6 significant digits' % (at, bad))
    if b[0] != lb['min_s']:
        out.append('%s.bounds_s[0]: must equal min_s' % at)
    if lb['min_s'] >= lb['max_s']:
        out.append('%s.min_s: must be below max_s' % at)
    off = [i for i in range(len(b) - 1) if abs(b[i + 1] / b[i] - (1 + w)) > RATIO_TOL]
    if off:
        out.append('%s.bounds_s: consecutive ratios at %s are not 1 + relative_width within %g' % (at, off, RATIO_TOL))
    if not (b[-1] >= lb['max_s'] and all(x < lb['max_s'] for x in b[:-1])):
        out.append('%s.bounds_s: the last bound must be the first bound >= max_s' % at)


OVERRIDES = _v.Obj({'schema': _v.Const(OVERRIDES_SCHEMA)},
                   {'replicas': _v.List(_v.Obj({'service': _v.Str(_v.DNS_RE), 'replicas': _v.Int(2, MAX_REPLICAS)}), 1, 100),
                    'lock_timeouts': _v.List(_v.Obj({'datastore': _v.Str(_v.NAME_RE),
                                                     'lock_timeout_ms': _v.Int(MIN_LOCK_TIMEOUT_MS + 1, MAX_LOCK_TIMEOUT_MS - 1)}), 1, 100),
                    'targeted_load': _v.List(STREAM, 1, 2), 'latency_buckets': LATENCY_BUCKETS})

REQUIRED = {
    'schema': _v.Const(SCHEMA), 'config_id': _v.Str(_v.NAME_RE), 'contract': _v.Obj({'schema': _v.Const(CONTRACT_SCHEMA),
                                                                                    'contract_id': _v.Str(_v.NAME_RE)}),
    'contract_sha256': _v.Sha(),
    'scenario': _v.Obj({'id': _v.Enum(*SCENARIOS), 'front_door_peak_milli_rps': _v.Int(1, 3000)}),
    'experiment_options': OPTIONS, 'experiment_options_sha256': _v.Sha(),
    'world_overrides': _v.Nullable(OVERRIDES), 'world_overrides_sha256': _v.Nullable(_v.Sha()),
    'wiring': _v.Obj({'experiment_options_path': _v.Str(), 'world_overrides_path': _v.Nullable(_v.Str())}),
    'produced_at': _v.Ts(), 'producer': _v.Str(), 'content_sha256': _v.Sha()}
OPTIONAL = {'notes': _v.List(_v.Str(), 0, 64)}
SPEC = _v.Obj(REQUIRED, OPTIONAL)


def drain_looser_fields(dp):
    """The drain_policy fields looser than the arena DefaultPolicy (a lookback other than 30 s counts as looser)."""
    d = DRAIN_DEFAULT
    return [k for k in ('queue_depth_floor', 'queue_depth_factor', 'rate_factor', 'rate_slack_rps') if dp[k] > d[k]] + \
        (['lookback_s'] if dp['lookback_s'] != d['lookback_s'] else [])


def recovery_floor_s(pp):
    """The least recovery_observation_s the phase policy admits (the 1.3 recovery closing rule)."""
    lag = pp.get('discovery_lag_s', DEFAULT_DISCOVERY_LAG_S)
    return pp['recovery_min_evidence_s'] + (pp['recovery_consecutive'] - 1) * pp['recovery_poll_s'] + \
        max(RECOVERY_SLACK_FLOOR_S, lag + pp['recovery_poll_s'])


def _sorted_unique(names, path, out):
    if names != sorted(names) or len(set(names)) != len(names):
        out.append('%s: must be in name order, each once' % path)


def _rules(c, out):
    _v.stamp_rule(c, out)
    o = c['experiment_options']
    t = o['timing']
    if c['experiment_options_sha256'] != common.sha256_obj(o):
        out.append('experiment_options_sha256: is not sha256(common.canonical(experiment_options))')
    w = c['world_overrides']
    if (w is None) != (c['world_overrides_sha256'] is None) or (w is None) != (c['wiring']['world_overrides_path'] is None):
        out.append('world_overrides_sha256 / wiring.world_overrides_path: null exactly when world_overrides is null')
    elif w is not None and c['world_overrides_sha256'] != common.sha256_obj(w):
        out.append('world_overrides_sha256: is not sha256(common.canonical(world_overrides))')
    win, base, jit = t['observation_window_s'], t['baseline_s'], t['onset_jitter_s']
    ro, gr = t['recovery_observation_s'], t['recovery_grace_s']
    if not (gr > ro + POLL_INTERVAL_S and gr <= win):
        out.append('experiment_options.timing.recovery_grace_s: must exceed recovery_observation_s + the %d s poll and be at most the '
                   'window' % POLL_INTERVAL_S)
    n = len(t['faults'])
    sc = c['scenario']['id']
    if (sc == 'E1' and n != 0) or (sc == 'E2' and n != 1) or (sc in ('E3', 'E4') and n < 2):
        out.append('experiment_options.timing.faults: %d fault timing(s) for scenario %s' % (n, sc))
    for i, f in enumerate(t['faults']):
        at = 'experiment_options.timing.faults[%d]' % i
        if f['onset_s'] < base + MIN_ONSET_AFTER_BASELINE_S:
            out.append('%s.onset_s: before baseline_s + %d s' % (at, MIN_ONSET_AFTER_BASELINE_S))
        if f['onset_s'] + jit + f['ttl_s'] + ro > win:
            out.append('%s: onset + jitter + ttl + recovery observation exceeds the observation window' % at)
        elif 'recovery_anchor' in o and f['onset_s'] + jit + f['ttl_s'] + o['recovery_anchor']['tail_s'] + ro > win:
            out.append('%s: onset + jitter + ttl + recovery_anchor.tail_s + recovery observation exceeds the observation window' % at)
    ra = o.get('recovery_anchor')
    if ra is not None and ra['tail_s'] > ra['max_inflight_s']:
        out.append('experiment_options.recovery_anchor.tail_s: %d s exceeds max_inflight_s %g s (the excluded tail may not outlast '
                   'the longest in-flight call)' % (ra['tail_s'], ra['max_inflight_s']))
    if 'scrape_interval_s' in o and jit < o['scrape_interval_s']:
        out.append('experiment_options.onset_jitter_s: %d s is below the plan scrape_interval_s %g s' % (jit, o['scrape_interval_s']))
    pp = o['phase_policy']
    if pp['baseline_timeout_s'] < pp['baseline_poll_s']:
        out.append('experiment_options.phase_policy.baseline_timeout_s: shorter than one baseline poll')
    if ('discovery_lag_s' in pp) != ('discovery_lag_provenance' in pp):
        out.append('experiment_options.phase_policy: discovery_lag_s and discovery_lag_provenance are present together or not at all')
    if recovery_floor_s(pp) > ro:
        out.append('experiment_options.timing.recovery_observation_s: %d s < recovery_min_evidence_s + (recovery_consecutive - 1) x '
                   'recovery_poll_s + max(%d s, discovery_lag_s + recovery_poll_s) = %g s'
                   % (ro, RECOVERY_SLACK_FLOOR_S, recovery_floor_s(pp)))
    if 'drain_policy' in o and drain_looser_fields(o['drain_policy']) and 'derivation' not in o['drain_policy']:
        out.append('experiment_options.drain_policy: %s looser than the arena DefaultPolicy; a looser policy carries its derivation'
                   % ', '.join(drain_looser_fields(o['drain_policy'])))
    if t['faults'] and pp['effect_min_evidence_s'] + pp['effect_consecutive'] * pp['effect_poll_s'] > min(f['ttl_s'] for f in t['faults']):
        out.append('experiment_options.phase_policy: effect minimum evidence + consecutive polls exceed the shortest fault ttl_s')
    fd = c['scenario']['front_door_peak_milli_rps']
    _v.targeted_load_rule(o['targeted_load'], 'experiment_options.targeted_load', out, fd)
    if w is not None:
        if 'latency_buckets' in w:
            latency_buckets_rule(w['latency_buckets'], 'world_overrides.latency_buckets', out)
        if not any(w.get(k) for k in ('replicas', 'lock_timeouts', 'targeted_load', 'latency_buckets')):
            out.append('world_overrides: carries at least one override (null otherwise)')
        _sorted_unique([r['service'] for r in w.get('replicas', [])], 'world_overrides.replicas', out)
        _sorted_unique([r['datastore'] for r in w.get('lock_timeouts', [])], 'world_overrides.lock_timeouts', out)
        _v.targeted_load_rule(w.get('targeted_load', []), 'world_overrides.targeted_load', out, fd)
    if o['targeted_load'] != ((w or {}).get('targeted_load') or []):
        out.append('experiment_options.targeted_load: must be the world_overrides targeted_load (the runner refuses other streams)')


def validate(obj):
    return _v.run(SPEC, obj, _rules)


def build(contract_id, contract_sha256, scenario_id, front_door_peak_milli_rps, options, overrides, options_path, overrides_path,
          produced_at, producer, config_id=None):
    """A stamped executor-config.v1 with its sha pins computed (no validation; call validate)."""
    rec = {'schema': SCHEMA, 'config_id': config_id or contract_id + '.executor', 'contract': {'schema': CONTRACT_SCHEMA,
                                                                                              'contract_id': contract_id},
           'contract_sha256': contract_sha256, 'scenario': {'id': scenario_id, 'front_door_peak_milli_rps': front_door_peak_milli_rps},
           'experiment_options': options, 'experiment_options_sha256': common.sha256_obj(options),
           'world_overrides': overrides, 'world_overrides_sha256': common.sha256_obj(overrides) if overrides is not None else None,
           'wiring': {'experiment_options_path': options_path, 'world_overrides_path': overrides_path},
           'produced_at': produced_at, 'producer': producer}
    return common.stamp(rec)


def example(contract_sha256=None):
    if contract_sha256 is None:
        from . import contract
        contract_sha256 = contract.example_scientific_sha256()
    opts = {'schema': OPTIONS_SCHEMA,
            'timing': {'observation_window_s': 1200, 'baseline_s': 300, 'faults': [{'onset_s': 420, 'ttl_s': 180}], 'onset_jitter_s': 30,
                       'recovery_observation_s': 240, 'recovery_grace_s': 300},
            'phase_policy': {'version': 'arena.phase-policy.v2', 'baseline_consecutive': 2, 'baseline_poll_s': 15, 'baseline_timeout_s': 300,
                             'healthy_min_observation_s': 120, 'effect_min_evidence_s': 90, 'effect_consecutive': 3, 'effect_poll_s': 15,
                             'recovery_min_evidence_s': 45, 'recovery_consecutive': 3, 'recovery_poll_s': 10,
                             'discovery_lag_s': 5, 'discovery_lag_provenance': 'MEASURED'},
            'targeted_load': [{'service': 'svc-orders', 'milli_rps': 500}],
            # frontdoor -> svc-orders: 1000 ms x (1 + 1) + 0.25 s backoff x 1, + pg-main lock_timeout 500 ms = 2.75 s; DECLARED
            # because the edge retries are declared (the weakest input)
            'recovery_anchor': {'mode': 'after_restore_tail', 'tail_s': 2, 'max_inflight_s': 2.75,
                                'max_inflight_provenance': 'DECLARED'},
            'drain_policy': {'queue_depth_floor': 10, 'queue_depth_factor': 2, 'rate_factor': 1.5, 'rate_slack_rps': 0.5, 'lookback_s': 60,
                             'derivation': {'method': 'healthy-stage max queue depth per 60 s window, at the stated quantile',
                                            'evidence_ids': ['small-sparse-s4711/gate-a#healthy'], 'quantile': 0.99}},
            'pre_injection_screen': {'metric': 'internal_http_rps', 'amplification': 1.36, 'stress': 1.25, 'ceiling_rps': 300},
            'scrape_interval_s': 5}
    ov = {'schema': OVERRIDES_SCHEMA, 'lock_timeouts': [{'datastore': 'pg-main', 'lock_timeout_ms': 500}],
          'targeted_load': [{'service': 'svc-orders', 'milli_rps': 500}], 'latency_buckets': log_buckets(0.001, 10.0, 0.5)}
    return build('small-sparse-s4711.F04.c1', contract_sha256, 'E2', 1500, opts, ov, 'run/EXPERIMENT-OPTIONS.json',
                 'run/WORLD-OVERRIDES.json', '2026-11-04T10:05:00Z', 'ops/factory/v2/executor_config.py')


EXAMPLES = {SCHEMA: example}
SPECS = {SCHEMA: SPEC}
