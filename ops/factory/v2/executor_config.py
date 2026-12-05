"""ODYS Factory V2: the I5 executor configuration (iface/executor.py odys.factory.v2.executor-config.v1, frozen at
factory-v2-gen e5116be) from one frozen experiment contract (I4) and the executor plan (stdlib only).

Inputs
  contract  I4 experiment-contract.v2: contract_id, scientific_sha256 (= I5 contract_sha256; the contract's `executor` ref is
            outside the scientific hash, so there is no cycle), schedule.steps [{step_id, offset_s, ttl_s}] (the fault onsets and
            TTLs, in step order) and members.by_step.
  plan      the executor plan (this module's own input, not an interface; schema odys.factory.v2.executor-plan.v1):
              {'schema', 'scenario': E1|E2|E3|E4, 'front_door_peak_milli_rps',
               'timing': {observation_window_s, baseline_s, onset_jitter_s, recovery_observation_s, recovery_grace_s},
               'phase_policy': {the ten whole-second PhasePolicy fields},
               'targeted_load': [{service, milli_rps}], 'replicas': [{service, replicas}], 'lock_timeouts': [{datastore, lock_timeout_ms}],
               'datastore_by_step': {step_id: PostgreSQL datastore name},
               'latency_buckets': {min_s, max_s, relative_width},
               'drain_policy': {queue_depth_floor, queue_depth_factor, rate_factor, rate_slack_rps, lookback_s},
               'pre_injection_screen': {amplification, stress, ceiling_rps}, 'recovery_anchor': {mode, tail_s},
               'scrape_interval_s'}                                        (the last nine optional)
  fault_requirements  {step_id: I2 fault-requirements.v1} (optional; the F04 lock timeouts below).

Outputs (write): EXPERIMENT-OPTIONS.json (arena.episodeharness.experiment-options.v2: timing, phase_policy with version
arena.phase-policy.v2, targeted_load), WORLD-OVERRIDES.json (arena.worldgen.world-overrides.v1, only with an override) and
EXECUTOR-CONFIG.json (the stamped I5 record). Each file is exactly common.canonical(document), so every sha pin is the sha256 of the
file arena-gate / worldgen strictly decode. env_for() gives the driver's ARENA_V2_EXPERIMENT_OPTIONS(_SHA256) and the
episode.world.world_overrides patch.

Every bound the Go side enforces is pre-checked and REFUSED (ExecutorConfigError), never clamped: the iface I5 rules
(iface.executor.validate) AND the Go rules they do not state (the closing instants of each adaptive phase, checkPhasePolicy; the
m-3 class-S wall clock of the whole run, experimentBudget). Go stays authoritative.

Latency histogram refinement: plan.latency_buckets {min_s, max_s, relative_width} becomes world_overrides.latency_buckets {rule
arena.telemetry.latency-buckets.log.v1, min_s, max_s, relative_width, bounds_s} (latency_bucket_bounds); the range is chosen from the
measured histogram (latency_range_from_histogram) and the width from the resolution the derived checks need. Absent: the runtime
keeps prometheus.DefBuckets, byte for byte.

F04 lock timeouts: for every F04 member whose fault requirements declare mechanism.params.lock_timeout_ms, the world
override lock_timeouts gets {datastore: plan.datastore_by_step[step], lock_timeout_ms}; a plan row for that datastore that disagrees
is refused, and a missing datastore name is refused (the member target names a slot, not the datastore).
"""
import hashlib
import json
import math
import os
import sys

if __package__ in (None, ''):
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from v2 import common  # noqa: E402
else:
    from . import common

PLAN_SCHEMA = common.schema('executor-plan')
PHASE_POLICY_VERSION = 'arena.phase-policy.v2'  # episodeharness ExperimentPhasePolicyVersion
PRODUCER = 'ops/factory/v2/executor_config.py'
OPTIONS_V1 = 'arena.episodeharness.experiment-options.v1'
OPTIONS_V2 = 'arena.episodeharness.experiment-options.v2'
WORLD_OVERRIDES = 'arena.worldgen.world-overrides.v1'
ENV_OPTIONS, ENV_OPTIONS_SHA = 'ARENA_V2_EXPERIMENT_OPTIONS', 'ARENA_V2_EXPERIMENT_OPTIONS_SHA256'
ENV_OVERRIDES_SHA = 'ARENA_V2_WORLD_OVERRIDES_SHA256'

# Mirrors of the Go bounds (episodeharness experiment_v2.go, worldgen overrides.go). Pinned by test_v2_executor_config against
# the Go source text, so a Go change that is not mirrored fails the test.
MAX_WALL_CLOCK_S = 3599          # class-S episode_max_s (MaxExperimentWallClock)
DEPLOY_S, WARM_S, TEARDOWN_S, FINALIZE_S = 300, 120, 300, 60
MIN_BASELINE_S, MIN_ONSET_AFTER_BASELINE_S = 120, 60
HARNESS_POLL_S = 2               # DefaultTiming.PollInterval
MIN_PHASE_POLL_S, MAX_PHASE_CONSECUTIVE = 2, 60
RECOVERY_DISCOVERY_LAG_S, RECOVERY_MARGIN_S = 2, 18  # episodeharness RecoveryDiscoveryLag / RecoveryMargin (default slack 20 s)
DEFAULT_PHASE_POLICY = {'baseline_consecutive': 1, 'baseline_poll_s': 15, 'baseline_timeout_s': 300, 'healthy_min_observation_s': 120,
                        'effect_min_evidence_s': 60, 'effect_consecutive': 2, 'effect_poll_s': 15, 'recovery_min_evidence_s': 20,
                        'recovery_consecutive': 3, 'recovery_poll_s': 10}
MAX_STREAMS, MAX_STREAM_MILLI_RPS = 2, 3000
MIN_REPLICAS, MAX_REPLICAS = 2, 3
LOCK_TIMEOUT_OPEN = (250, 1000)  # exclusive
TIMING_KEYS = ('observation_window_s', 'baseline_s', 'faults', 'onset_jitter_s', 'recovery_observation_s', 'recovery_grace_s')
PLAN_TIMING_KEYS = tuple(k for k in TIMING_KEYS if k != 'faults')
PHASE_KEYS = tuple(sorted(DEFAULT_PHASE_POLICY))
PLAN_KEYS = {'schema', 'scenario', 'front_door_peak_milli_rps', 'timing', 'phase_policy', 'targeted_load', 'replicas', 'lock_timeouts',
             'datastore_by_step', 'latency_buckets', 'drain_policy', 'pre_injection_screen', 'recovery_anchor', 'scrape_interval_s',
             'inflight_backoff'}
# Further options v2 keys (episodeharness experiment_v2.go / drainprobe; mirrored, pinned by test)
DRAIN_KEYS = ('queue_depth_floor', 'queue_depth_factor', 'rate_factor', 'rate_slack_rps', 'lookback_s')
# Structural planning caps (review MAJOR-3; Go drainprobe Max*, iface I5 1.3): strictly inside the guard ceilings
DRAIN_BOUNDS = {'queue_depth_floor': (0, 100), 'queue_depth_factor': (1.0, 5.0), 'rate_factor': (1.0, 5.0), 'rate_slack_rps': (0, 60),
                'lookback_s': (10, 300)}
SCREEN_METRIC, INTERNAL_CEILING_RPS, MAX_SCREEN_FACTOR = 'internal_http_rps', 300.0, 1000.0
ANCHOR_TAIL, ANCHOR_CALLS, MAX_TAIL_S = 'after_restore_tail', 'calls_started_after_removal', 300
# Latency histogram refinement (world_overrides.latency_buckets; worldgen overrides.go LatencyBuckets*, mirrored and pinned by test)
LATENCY_RULE = 'arena.telemetry.latency-buckets.log.v1'
LATENCY_MIN_S, LATENCY_MAX_S = 0.0001, 30.0
LATENCY_WIDTH = (0.02, 1.0)
LATENCY_BOUNDS = (4, 64)
SCENARIO_FAULTS = {'E1': (0, 0), 'E2': (1, 1), 'E3': (2, 8), 'E4': (2, 8)}
# family_inputs.VERSIONED_SCENARIOS (release candidate v10): fixed schedules; episodeharness.WithExperimentOptions refuses
# scenario versions 10 and 11, so no options file is ever compiled for them
VERSIONED_NO_OPTIONS = ('E3/v10', 'E4/v11')


class ExecutorConfigError(ValueError):
    """A section the executor would refuse; refused here, before any file is written."""


def _int(v, what, lo=None, hi=None):
    if not isinstance(v, int) or isinstance(v, bool):
        raise ExecutorConfigError('%s must be an integer, got %r' % (what, v))
    if (lo is not None and v < lo) or (hi is not None and v > hi):
        raise ExecutorConfigError('%s %d outside [%s, %s]' % (what, v, lo, hi))
    return v


def _keys(obj, allowed, what, required=()):
    if not isinstance(obj, dict):
        raise ExecutorConfigError('%s must be an object' % what)
    extra = sorted(set(obj) - set(allowed))
    if extra:
        raise ExecutorConfigError('%s: unknown key(s) %s' % (what, extra))
    missing = sorted(set(required) - set(obj))
    if missing:
        raise ExecutorConfigError('%s: missing key(s) %s' % (what, missing))


def _timing(t):
    _keys(t, TIMING_KEYS, 'timing', TIMING_KEYS)
    w = _int(t['observation_window_s'], 'timing.observation_window_s', 1, MAX_WALL_CLOCK_S)
    b = _int(t['baseline_s'], 'timing.baseline_s', MIN_BASELINE_S)
    j = _int(t['onset_jitter_s'], 'timing.onset_jitter_s', 0)
    ro = _int(t['recovery_observation_s'], 'timing.recovery_observation_s', 1)
    g = _int(t['recovery_grace_s'], 'timing.recovery_grace_s', ro + HARNESS_POLL_S + 1, w)
    if not isinstance(t['faults'], list):
        raise ExecutorConfigError('timing.faults must be a list')
    faults = []
    for i, f in enumerate(t['faults']):
        _keys(f, ('onset_s', 'ttl_s'), 'timing.faults[%d]' % i, ('onset_s', 'ttl_s'))
        on = _int(f['onset_s'], 'timing.faults[%d].onset_s' % i, b + MIN_ONSET_AFTER_BASELINE_S)
        ttl = _int(f['ttl_s'], 'timing.faults[%d].ttl_s' % i, 1)
        if on + j + ttl + ro > w:
            raise ExecutorConfigError('fault %d end %d + jitter %d + recovery observation %d exceeds the window %d' % (i, on + ttl, j, ro, w))
        faults.append({'onset_s': on, 'ttl_s': ttl})
    return {'observation_window_s': w, 'baseline_s': b, 'faults': faults, 'onset_jitter_s': j, 'recovery_observation_s': ro,
            'recovery_grace_s': g}


DISCOVERY_LAG_PROVENANCES = ('MEASURED', 'DECLARED', 'ESTIMATE')
MAX_DISCOVERY_LAG_S = 60


RUNTIME_SCRAPE_INTERVAL_S = 5   # episodeharness RuntimeScrapeInterval = infra/arena-observability/configmap.yaml global.scrape_interval
MIN_EVIDENCE_CONSECUTIVE = 2


def _phase_policy(p, timing, scrape_s=RUNTIME_SCRAPE_INTERVAL_S):
    _keys(p, PHASE_KEYS + ('discovery_lag_s', 'discovery_lag_provenance'), 'phase_policy', PHASE_KEYS)
    q = {k: _int(p[k], 'phase_policy.' + k, 1) for k in PHASE_KEYS}
    lag, prov = p.get('discovery_lag_s'), p.get('discovery_lag_provenance')
    if (lag is None) != (prov is None):
        raise ExecutorConfigError('phase_policy.discovery_lag_s needs its provenance (and only with a lag)')
    if lag is not None:
        if isinstance(lag, bool) or not isinstance(lag, (int, float)) or not 0 < lag <= MAX_DISCOVERY_LAG_S:
            raise ExecutorConfigError('phase_policy.discovery_lag_s %r outside (0, %d]' % (lag, MAX_DISCOVERY_LAG_S))
        if prov not in DISCOVERY_LAG_PROVENANCES:
            raise ExecutorConfigError('phase_policy.discovery_lag_provenance %r not in %s' % (prov, DISCOVERY_LAG_PROVENANCES))
        q['discovery_lag_s'], q['discovery_lag_provenance'] = lag, prov
    for k in ('baseline_consecutive', 'effect_consecutive', 'recovery_consecutive'):
        _int(q[k], 'phase_policy.' + k, 1, MAX_PHASE_CONSECUTIVE)
    for k in ('baseline_poll_s', 'effect_poll_s', 'recovery_poll_s'):
        _int(q[k], 'phase_policy.' + k, MIN_PHASE_POLL_S)

    def closes(m, poll, c):
        return m + (c - 1) * poll
    # review MAJOR-2: structural non-vacuity floors (Go checkPhasePolicy)
    for k in ('effect_min_evidence_s', 'recovery_min_evidence_s', 'healthy_min_observation_s'):
        if q[k] < 3 * max(scrape_s, RUNTIME_SCRAPE_INTERVAL_S):  # delta review N-2: a declared interval never lowers the floor
            raise ExecutorConfigError('phase_policy.%s %d below 3 x the %g s scrape interval' % (k, q[k], scrape_s))
    for k in ('effect_consecutive', 'recovery_consecutive'):
        if q[k] < MIN_EVIDENCE_CONSECUTIVE:
            raise ExecutorConfigError('phase_policy.%s %d below %d' % (k, q[k], MIN_EVIDENCE_CONSECUTIVE))
    if closes(0, q['baseline_poll_s'], q['baseline_consecutive']) + q['baseline_poll_s'] > q['baseline_timeout_s']:
        raise ExecutorConfigError('phase_policy: baseline_timeout_s below its closing + one poll')
    if not timing['faults'] and q['healthy_min_observation_s'] >= timing['observation_window_s']:
        raise ExecutorConfigError('phase_policy: healthy_min_observation_s is not inside the window')
    # slack = max(the default 20 s, declared discovery lag + one recovery poll): never below the default (Go recoverySlackNeeded)
    slack = max(RECOVERY_DISCOVERY_LAG_S + RECOVERY_MARGIN_S, q.get('discovery_lag_s', RECOVERY_DISCOVERY_LAG_S) + q['recovery_poll_s'])
    need = closes(q['recovery_min_evidence_s'], q['recovery_poll_s'], q['recovery_consecutive']) + slack
    if need > timing['recovery_observation_s']:
        raise ExecutorConfigError('phase_policy: recovery_observation_s %d < min_evidence %d + (consecutive %d - 1) x poll %d + discovery lag %d + '
                                  'margin %d (or declared lag + poll) = %g (the default policy\'s 20 s slack is the floor)'
                                  % (timing['recovery_observation_s'], q['recovery_min_evidence_s'], q['recovery_consecutive'],
                                     q['recovery_poll_s'], RECOVERY_DISCOVERY_LAG_S, RECOVERY_MARGIN_S, need))
    # review MINOR-2: the EFFECT stall slack mirrors the recovery rule
    eslack = max(RECOVERY_DISCOVERY_LAG_S + RECOVERY_MARGIN_S, q.get('discovery_lag_s', RECOVERY_DISCOVERY_LAG_S) + q['effect_poll_s'])
    for i, f in enumerate(timing['faults']):
        if closes(q['effect_min_evidence_s'], q['effect_poll_s'], q['effect_consecutive']) + eslack > f['ttl_s']:
            raise ExecutorConfigError('phase_policy: fault %d effect closes later than TTL %d - %g s stall slack' % (i, f['ttl_s'], eslack))
    return q


def _unit_rates(contract, measurement):
    """Per-second rates of the I4 n_required units: the contract's own at_rate.rates_per_s when it states them, else the
    pre-injection measurement's (requests: target requests; operations: slot ops; messages: queue consumed; windows: one per
    export step). Units with no rate (observations, events) are absent and a check in them is refused."""
    rates = dict(((contract.get('at_rate') or {}).get('rates_per_s') or {}))
    segs = (measurement or {}).get('segments') or []
    if segs:
        seg = segs[0]
        step = float(seg.get('step_s') or 0)

        def rate(xs):
            return sum(xs) / (len(xs) * step) if xs and step > 0 else 0.0
        slots = list((seg.get('slots') or {}).values())

        def low(xs):  # the slowest positive slot rate: the conservative conversion (more seconds per unit)
            xs = [x for x in xs if x > 0]
            return min(xs) if xs else 0.0
        derived = {'requests': rate((seg.get('target') or {}).get('requests') or []),
                   'operations': low([rate(x.get('ops') or []) for x in slots if x.get('kind') == 'datastore']
                                     + [rate((seg.get('slot') or {}).get('ops') or [])]),
                   'messages': low([rate(x.get('consumed') or []) for x in slots if x.get('kind') == 'queue']
                                   + [rate((seg.get('queue') or {}).get('consumed') or [])]),
                   'windows': 1.0 / step if step > 0 else 0.0}
        for k, v in derived.items():
            if v > 0:
                # delta-2 NIT: the slower of the contract's own rate and the measured one (more seconds per unit)
                rates[k] = min(rates[k], v) if k in rates else v
    rates['seconds'] = 1.0
    return rates


def _contract_windows(contract, timing, q, measurement=None):
    """review MAJOR-2 / delta N-4: a phase's evidence is never shorter than the contract's own required window for that phase.
    Every I4 n_required unit is converted to seconds by its rate (_unit_rates), times the check's n_effective_rule inflation;
    a unit with no rate is refused. Roles: effect -> effect_min_evidence_s, recovery -> recovery_min_evidence_s, baseline and
    stationarity -> timing.baseline_s (the pre-injection baseline both are judged on)."""
    have = {'effect': q['effect_min_evidence_s'], 'recovery': q['recovery_min_evidence_s'], 'baseline': timing['baseline_s'],
            'stationarity': timing['baseline_s']}
    rates = _unit_rates(contract, measurement)
    for c in ((contract.get('acceptance') or {}).get('checks') or []):
        n, role = c.get('n_required') or {}, c.get('role')
        if role not in have:
            raise ExecutorConfigError('check %s role %r has no phase' % (c.get('id'), role))
        unit, value = n.get('unit'), n.get('value', 0)
        r = rates.get(unit)
        if not r:
            raise ExecutorConfigError('check %s n_required %s %s: no rate to convert it to seconds (refused)' % (c.get('id'), value, unit))
        infl = float(((c.get('n_effective_rule') or {}).get('inflation')) or 1.0)
        need = value * infl / r
        if have[role] < need:
            raise ExecutorConfigError('check %s needs %s %s (x%g) = %.1f s of %s evidence at %.3g/s; the phase policy gives %s s'
                                      % (c.get('id'), value, unit, infl, need, role, r, have[role]))


def budget(timing, phase_policy=None, tail_s=0):
    """The declared wall-clock upper bound (seconds), as episodeharness experimentBudget computes it."""
    p = phase_policy or DEFAULT_PHASE_POLICY
    base = p['baseline_timeout_s'] + p['baseline_poll_s']
    span = timing['observation_window_s']
    for f in timing['faults']:
        span = max(span, f['onset_s'] + timing['onset_jitter_s'] + f['ttl_s'] + timing['recovery_grace_s'] + tail_s + timing['recovery_observation_s'])
    in_ctx = DEPLOY_S + WARM_S + base + span
    return {'baseline_s': base, 'span_s': span, 'in_run_context_s': in_ctx, 'total_s': in_ctx + TEARDOWN_S + FINALIZE_S}


def _sorted_unique(rows, key, what):
    names = [r[key] for r in rows]
    if names != sorted(names) or len(set(names)) != len(names):
        raise ExecutorConfigError('%s must be in %s order, each named once' % (what, key))


def _streams(rows):
    if not isinstance(rows, list) or len(rows) > MAX_STREAMS:
        raise ExecutorConfigError('targeted_load: at most %d streams' % MAX_STREAMS)
    out = []
    for i, r in enumerate(rows):
        _keys(r, ('service', 'milli_rps'), 'targeted_load[%d]' % i, ('service', 'milli_rps'))
        if not isinstance(r['service'], str) or not r['service'] or r['service'] == 'svc-000':
            raise ExecutorConfigError('targeted_load[%d]: a non-front-door service is required' % i)
        out.append({'service': r['service'], 'milli_rps': _int(r['milli_rps'], 'targeted_load[%d].milli_rps' % i, 1, MAX_STREAM_MILLI_RPS)})
    if sum(r['milli_rps'] for r in out) > MAX_STREAM_MILLI_RPS:
        raise ExecutorConfigError('targeted_load: %d milli-rps in all, at most %d' % (sum(r['milli_rps'] for r in out), MAX_STREAM_MILLI_RPS))
    _sorted_unique(out, 'service', 'targeted_load')
    return out


def _replicas(rows):
    out = []
    for i, r in enumerate(rows or []):
        _keys(r, ('service', 'replicas'), 'replicas[%d]' % i, ('service', 'replicas'))
        if not isinstance(r['service'], str) or not r['service'] or r['service'] == 'svc-000':
            raise ExecutorConfigError('replicas[%d]: a non-front-door service is required' % i)
        out.append({'service': r['service'], 'replicas': _int(r['replicas'], 'replicas[%d].replicas' % i, MIN_REPLICAS, MAX_REPLICAS)})
    _sorted_unique(out, 'service', 'replicas')
    return out


def _lock_timeouts(rows):
    out = []
    lo, hi = LOCK_TIMEOUT_OPEN
    for i, r in enumerate(rows or []):
        _keys(r, ('datastore', 'lock_timeout_ms'), 'lock_timeouts[%d]' % i, ('datastore', 'lock_timeout_ms'))
        if not isinstance(r['datastore'], str) or not r['datastore']:
            raise ExecutorConfigError('lock_timeouts[%d]: a datastore name is required' % i)
        out.append({'datastore': r['datastore'], 'lock_timeout_ms': _int(r['lock_timeout_ms'], 'lock_timeouts[%d].lock_timeout_ms' % i, lo + 1, hi - 1)})
    _sorted_unique(out, 'datastore', 'lock_timeouts')
    return out


def _round6(x):
    return float('%.6g' % x)


def latency_bucket_bounds(min_s, max_s, relative_width):
    """The arena.telemetry.latency-buckets.log.v1 rule (= iface.executor.log_buckets; worldgen LatencyBucketBounds):
    bounds_s[0] = round6(min_s), bounds_s[i+1] = round6(bounds_s[i] * (1 + relative_width)), up to and including the first bound
    >= max_s. Refused outside the rule's bounds."""
    for v, what in ((min_s, 'min_s'), (max_s, 'max_s'), (relative_width, 'relative_width')):
        if not isinstance(v, (int, float)) or isinstance(v, bool) or v != v:
            raise ExecutorConfigError('latency_buckets.%s must be a number' % what)
    if not LATENCY_MIN_S <= min_s < max_s <= LATENCY_MAX_S:
        raise ExecutorConfigError('latency_buckets: need %g <= min_s < max_s <= %g' % (LATENCY_MIN_S, LATENCY_MAX_S))
    if not LATENCY_WIDTH[0] <= relative_width <= LATENCY_WIDTH[1]:
        raise ExecutorConfigError('latency_buckets.relative_width %g outside [%g, %g]' % ((relative_width,) + LATENCY_WIDTH))
    out = [_round6(min_s)]
    while out[-1] < max_s:
        out.append(_round6(out[-1] * (1.0 + relative_width)))
        if len(out) > LATENCY_BOUNDS[1]:
            raise ExecutorConfigError('latency_buckets: more than %d bounds for [%g, %g] at relative width %g'
                                      % (LATENCY_BOUNDS[1], min_s, max_s, relative_width))
    if len(out) < LATENCY_BOUNDS[0]:
        raise ExecutorConfigError('latency_buckets: %d bounds (need %d..%d)' % ((len(out),) + LATENCY_BOUNDS))
    ref = _iface_executor().log_buckets(min_s, max_s, relative_width)['bounds_s']
    if ref != out:
        raise ExecutorConfigError('latency_buckets: bounds differ from iface.executor.log_buckets')
    return out


def latency_resolution(bounds):
    """The resolution the bounds achieve: the largest relative bucket width (b[i+1] / b[i] - 1) and the first bound (everything below
    it is one bucket)."""
    return {'max_relative_width': max(b / a - 1.0 for a, b in zip(bounds, bounds[1:])), 'first_bound_s': bounds[0],
            'last_bound_s': bounds[-1], 'finite_bounds': len(bounds)}


def latency_range_from_histogram(cum, q_lo=0.01, q_hi=0.999, floor_s=None):
    """The expected latency range from a MEASURED cumulative histogram {le: cumulative count} (I1 segment latency.<series>): from
    the lower edge of the bucket holding q_lo to the upper edge of the bucket holding q_hi, widened to floor_s (e.g. the world's
    edge timeout) when given. A q_hi in the +Inf bucket has no upper edge: refused unless floor_s covers it."""
    pts = sorted(((float('inf') if k == '+Inf' else float(k)), float(v)) for k, v in cum.items())
    total = pts[-1][1] if pts and pts[-1][0] == float('inf') else (max(v for _, v in pts) if pts else 0.0)
    if total <= 0:
        raise ExecutorConfigError('latency range: the histogram carries no observation')

    def edge(q):
        prev = 0.0
        for le, c in pts:
            if c >= q * total:
                return prev, le
            prev = le
        return prev, float('inf')
    lo_edge, lo_up = edge(q_lo)
    hi_lo, hi_edge = edge(q_hi)
    lo = lo_edge if lo_edge > 0 else lo_up / 2.0
    hi = hi_edge
    if floor_s is not None:
        hi = max(hi if hi != float('inf') else 0.0, floor_s)
    if hi == float('inf'):
        raise ExecutorConfigError('latency range: q_hi lies in the +Inf bucket; give floor_s')
    return max(LATENCY_MIN_S, _round6(lo)), min(LATENCY_MAX_S, _round6(hi))


def _latency_buckets(spec):
    if spec is None:
        return None
    _keys(spec, ('min_s', 'max_s', 'relative_width'), 'latency_buckets', ('min_s', 'max_s', 'relative_width'))
    for k in ('min_s', 'max_s', 'relative_width'):
        if isinstance(spec[k], (int, float)) and not isinstance(spec[k], bool) and _round6(spec[k]) != spec[k]:
            raise ExecutorConfigError('latency_buckets.%s must be rounded to 6 significant digits' % k)
    return {'rule': LATENCY_RULE, 'min_s': float(spec['min_s']), 'max_s': float(spec['max_s']),
            'relative_width': float(spec['relative_width']),
            'bounds_s': latency_bucket_bounds(spec['min_s'], spec['max_s'], spec['relative_width'])}


def _num(v, what, lo, hi, integer=False):
    if isinstance(v, bool) or not isinstance(v, int if integer else (int, float)) or v != v or not lo <= v <= hi:
        raise ExecutorConfigError('%s %r outside [%s, %s]' % (what, v, lo, hi))
    return v


DRAIN_DEFAULT = {'queue_depth_floor': 5, 'queue_depth_factor': 2, 'rate_factor': 1.5, 'rate_slack_rps': 2, 'lookback_s': 30}  # drainprobe.DefaultPolicy


def drain_looser(dp):
    """Fields looser than drainprobe.DefaultPolicy: a larger floor, factor or slack; any lookback other than 30 s."""
    return [k for k in DRAIN_KEYS if k != 'lookback_s' and dp[k] > DRAIN_DEFAULT[k]] + \
        (['lookback_s'] if dp['lookback_s'] != DRAIN_DEFAULT['lookback_s'] else [])


def _drain_policy(d):
    """drain_policy (review MAJOR-3): structural caps inside the guard ceilings, and a measured derivation {method, evidence_ids,
    quantile} required whenever a field is looser than drainprobe.DefaultPolicy."""
    if d is None:
        return None
    _keys(d, DRAIN_KEYS + ('derivation',), 'drain_policy', DRAIN_KEYS)
    out = {k: _num(d[k], 'drain_policy.' + k, *DRAIN_BOUNDS[k], integer=(k == 'lookback_s')) for k in DRAIN_KEYS}
    looser = drain_looser(out)
    dv = d.get('derivation')
    if dv is not None:
        _keys(dv, ('method', 'evidence_ids', 'quantile'), 'drain_policy.derivation', ('method', 'evidence_ids', 'quantile'))
        q = dv['quantile']
        if (not isinstance(dv['method'], str) or not dv['method'] or not isinstance(dv['evidence_ids'], list) or not dv['evidence_ids']
                or not all(isinstance(x, str) and x for x in dv['evidence_ids'])
                or isinstance(q, bool) or not isinstance(q, (int, float)) or not 0 < q < 1):
            raise ExecutorConfigError('drain_policy.derivation needs a method, >= 1 evidence id and a quantile in (0, 1)')
        out['derivation'] = {'method': dv['method'], 'evidence_ids': list(dv['evidence_ids']), 'quantile': q}
    elif looser:
        raise ExecutorConfigError('drain_policy %s looser than drainprobe.DefaultPolicy without a derivation' % looser)
    return out


def _screen(x):
    """pre_injection_screen: the ceiling can only tighten the guard's internal ceiling (300 rps), never raise it."""
    if x is None:
        return None
    _keys(x, ('amplification', 'stress', 'ceiling_rps'), 'pre_injection_screen', ('amplification', 'stress', 'ceiling_rps'))
    c = x['ceiling_rps']
    if isinstance(c, bool) or not isinstance(c, (int, float)) or not 0 < c <= INTERNAL_CEILING_RPS:
        raise ExecutorConfigError('pre_injection_screen.ceiling_rps %r outside (0, %g]: it never raises the guard ceiling' % (c, INTERNAL_CEILING_RPS))
    return {'metric': SCREEN_METRIC, 'amplification': _num(x['amplification'], 'pre_injection_screen.amplification', 1, MAX_SCREEN_FACTOR),
            'stress': _num(x['stress'], 'pre_injection_screen.stress', 1, MAX_SCREEN_FACTOR), 'ceiling_rps': c}


# Lead gate (REVIEW-GO-SEMANTICS-GEN-B-DELTA3-db540a0 N-5): until the tail-label counting rule is re-reviewed NO BLOCKER, no
# plan may declare a recovery_anchor. _anchor / max_inflight stay implemented and tested; build() refuses the key.
RECOVERY_ANCHOR_ENABLED = False
RECOVERY_ANCHOR_DISABLED = 'recovery_anchor disabled pending N-5'
PROV_ORDER = ('MEASURED', 'DECLARED', 'ESTIMATE')  # strongest first
GEN_BACKOFF_MS = (10, 'DECLARED', 'worldgen generator.go:1020 BackoffMs 10 (I1 edges carry no backoff)')


def _pv(x, default_prov='DECLARED'):
    if isinstance(x, dict):
        return x.get('value'), x.get('provenance', default_prov)
    return x, default_prov


def max_inflight(world_profile, measurement, backoff=None, targets=None):
    """delta-2 review bound soundness (lead ruling): the world's maximum in-flight duration of one call that touches a fault
    target, in seconds, with the weakest input provenance. Per node (I1 world-profile.v2 dependency_graph):
        H(n) = sum over n's sync_http edges of cap(e) + the lock_timeout_ms of every datastore n uses
        cap(e) = timeout_ms x (retries + 1) + backoff_ms x retries
    (a caller's per-attempt client timeout caps each call, so nested timeouts never add; I1 edges carry no Parallel flag, so
    every edge is sequential, as worldgen generates them (Parallel: false); an async publish does not wait on its consumer, so
    async edges add nothing to the producer; a queue consumer's H is at least its measured handler mean). Maximised over the
    targets and every service that transitively calls one (all services when no target is named). Go recomputes the same bound
    from the generated world (worldgen.MaxInflight) and refuses a declaration above its own.
    Residual: a target failing for up to this long after the removal is indistinguishable from calls in flight at it."""
    if not isinstance(world_profile, dict) or not ((world_profile.get('dependency_graph') or {}).get('edges')):
        raise ExecutorConfigError('recovery_anchor needs the I1 world-profile.v2 (dependency graph with edge timeouts and retries)')
    why = _iface_world().validate_profile(world_profile)
    if why:
        raise ExecutorConfigError('world-profile.v2 refused: %s' % '; '.join(why))
    if measurement is not None and (measurement.get('world_profile') or {}).get('sha256') != world_profile.get('content_sha256'):
        raise ExecutorConfigError('the world-measurement is not of this world profile')
    if isinstance(backoff, dict):
        _keys(backoff, ('value_ms', 'provenance', 'source'), 'inflight_backoff', ('value_ms', 'provenance'))
        if backoff['provenance'] not in PROV_ORDER:
            raise ExecutorConfigError('inflight_backoff.provenance %r' % backoff['provenance'])
        backoff = (_num(backoff['value_ms'], 'inflight_backoff.value_ms', 0, 600000), backoff['provenance'], backoff.get('source', ''))
    if backoff is None:
        # the generator's 10 ms is a fact only of arena-worldgen worlds (lead ruling); any other world declares its backoff
        if (world_profile.get('world') or {}).get('source') != 'worldgen':
            raise ExecutorConfigError('a %r world needs plan.inflight_backoff {value_ms, provenance, source}: the 10 ms default is '
                                      'worldgen generator.go:1020 only' % (world_profile.get('world') or {}).get('source'))
        backoff = GEN_BACKOFF_MS
    b_ms, b_prov, b_src = backoff
    provs = {b_prov}
    lock = {d['name']: d.get('lock_timeout_ms') or 0 for d in world_profile.get('datastores') or []}
    handler = {}
    for seg in (measurement or {}).get('segments') or []:
        for key, q in sorted((seg.get('slots') or {}).items()):
            if isinstance(q, dict) and q.get('kind') == 'queue' and 'handler_mean_s' in q:
                svc = key.split('/', 1)[0]
                handler[svc] = max(handler.get(svc, 0.0), q['handler_mean_s'])
    names = [x['name'] for x in world_profile.get('services') or []]
    h = {n: 0.0 for n in names}
    callers = {n: set() for n in names}
    for e in world_profile['dependency_graph']['edges']:
        if e['kind'] == 'sync_http':
            if 'timeout_ms' not in e or 'retries' not in e:
                raise ExecutorConfigError('sync edge %s -> %s carries no timeout_ms / retries: the in-flight bound is unknown' % (e['from'], e['to']))
            r, rp = _pv(e['retries'])
            provs |= {rp, 'DECLARED'}
            h[e['from']] = h.get(e['from'], 0.0) + (e['timeout_ms'] * (r + 1) + b_ms * r) / 1000.0
            callers.setdefault(e['to'], set()).add(e['from'])
        elif e['kind'] == 'datastore':
            h[e['from']] = h.get(e['from'], 0.0) + lock.get(e['to'], 0) / 1000.0
    for svc, m in handler.items():
        if svc in h and m > h[svc]:
            h[svc] = m
            provs.add('MEASURED')
    want = list(targets) if targets else names
    seen, queue = set(), list(want)
    while queue:
        n = queue.pop()
        if n in seen:
            continue
        if n not in h:
            raise ExecutorConfigError('in-flight bound target %r is not a service of the world profile' % n)
        seen.add(n)
        queue.extend(callers.get(n, ()))
    d = max(h[n] for n in seen)
    if d <= 0:
        raise ExecutorConfigError('no synchronous call or datastore wait touches the targets: the in-flight bound is unknown')
    prov = max((p for p in provs if p in PROV_ORDER), key=PROV_ORDER.index)
    return round(d, 6), prov


def _anchor(a, world_profile=None, measurement=None, backoff=None, targets=None):
    if a is None:
        return None
    _keys(a, ('mode', 'tail_s'), 'recovery_anchor', ('mode', 'tail_s'))
    if a['mode'] == ANCHOR_CALLS:
        raise ExecutorConfigError('recovery_anchor %s is UNSUPPORTED: request/latency evidence is completion-stamped; use %s with '
                                  'tail_s >= the longest call' % (ANCHOR_CALLS, ANCHOR_TAIL))
    if a['mode'] != ANCHOR_TAIL:
        raise ExecutorConfigError('recovery_anchor.mode %r' % a['mode'])
    tail = _num(a['tail_s'], 'recovery_anchor.tail_s', 1, MAX_TAIL_S, integer=True)
    d, prov = max_inflight(world_profile, measurement, backoff, targets)
    if tail > d:
        raise ExecutorConfigError('recovery_anchor.tail_s %d exceeds the world maximum in-flight duration %g s (%s): a longer tail '
                                  'would exclude genuine post-removal failure' % (tail, d, prov))
    return {'mode': ANCHOR_TAIL, 'tail_s': tail, 'max_inflight_s': min(d, MAX_TAIL_S), 'max_inflight_provenance': prov}


def _param_value(v):
    return v.get('value') if isinstance(v, dict) else v


def f04_lock_timeouts(contract, plan, fault_requirements):
    """The plan's lock_timeouts merged with every F04 member's mechanism lock_timeout_ms (I2 mechanism.params). Disagreement
    or a missing datastore name is refused."""
    rows = _lock_timeouts(plan.get('lock_timeouts'))
    by_step = (contract.get('members') or {}).get('by_step') or {}
    names = plan.get('datastore_by_step') or {}
    for step_id in sorted(by_step):
        m = by_step[step_id]
        fr = (fault_requirements or {}).get(step_id)
        if m.get('family') != 'F04' or not fr:
            continue
        if fr.get('family') != 'F04' or (m.get('fault_requirements') or {}).get('sha256') not in (None, fr.get('content_sha256')):
            raise ExecutorConfigError('fault_requirements[%s] is not the contract member\'s pinned F04 record' % step_id)
        params = (fr.get('mechanism') or {}).get('params') or {}
        if 'lock_timeout_ms' not in params:
            continue
        ds = names.get(step_id)
        if not ds:
            raise ExecutorConfigError('F04 member %s declares lock_timeout_ms; plan.datastore_by_step names no PostgreSQL datastore' % step_id)
        want = _lock_timeouts([{'datastore': ds, 'lock_timeout_ms': _param_value(params['lock_timeout_ms'])}])[0]
        have = [r for r in rows if r['datastore'] == ds]
        if have and have[0] != want:
            raise ExecutorConfigError('lock_timeouts[%s] %d disagrees with F04 member %s lock_timeout_ms %d'
                                      % (ds, have[0]['lock_timeout_ms'], step_id, want['lock_timeout_ms']))
        if not have:
            rows = sorted(rows + [want], key=lambda r: r['datastore'])
    return rows


def encode(obj):
    """The file bytes: exactly common.canonical(obj) (I5: every sha pin is sha256 of these bytes)."""
    return common.canonical(obj)


def _iface_world():
    if __package__ in (None, ''):
        from v2.iface import world
    else:
        from .iface import world
    return world


def discovery_lag_from_measurement(measurement, services):
    """gen-f review MINOR-8 / iface 1.5: the phase policy's discovery lag is the MEASURED Gate-A upper bound on one recovery /
    verification check (world-measurement.v1 gate_a.harness_check_latency_s), the max of the world value and every fault member's
    per_service value. Absent: REFUSED, never the 2 s default (the default is what V1 F06's PHASE_TIMEOUT REJECTs assumed).
    Returns (value_s, provenance, note)."""
    if not isinstance(measurement, dict):
        raise ExecutorConfigError('a world-measurement.v1 (gate_a.harness_check_latency_s) is required to derive the discovery lag')
    why = _iface_world().validate_measurement(measurement)
    if why:
        raise ExecutorConfigError('world-measurement.v1 refused: %s' % '; '.join(why))
    ga = measurement.get('gate_a') or {}
    found = []
    if ga.get('harness_check_latency_s'):
        found.append(('world', ga['harness_check_latency_s']))
    for svc in sorted(set(services)):
        e = ((ga.get('per_service') or {}).get(svc) or {}).get('harness_check_latency_s')
        if e:
            found.append(('per_service.' + svc, e))
    if not found:
        raise ExecutorConfigError('world-measurement %s carries no gate_a.harness_check_latency_s (world or per fault member): the '
                                  'discovery lag is not measured; refused rather than assuming 2 s' % measurement.get('measurement_id'))
    where, e = max(found, key=lambda x: x[1]['value'])
    v, prov = e['value'], e.get('provenance')
    if prov not in DISCOVERY_LAG_PROVENANCES or not 0 < v <= MAX_DISCOVERY_LAG_S:
        raise ExecutorConfigError('gate_a %s harness_check_latency_s %r (%s) is not a usable discovery lag in (0, %d]'
                                  % (where, v, prov, MAX_DISCOVERY_LAG_S))
    note = ('phase_policy.discovery_lag_s %g %s = max(gate_a harness_check_latency_s over %s) of world-measurement %s (sha256 %s)'
            % (v, prov, ', '.join(w for w, _ in found), measurement.get('measurement_id'), measurement.get('content_sha256')))
    return v, prov, note


def recovery_observation_floor(pp):
    """The least recovery_observation_s the rule admits (whole seconds): closing + max(20 s, discovery lag + recovery poll)."""
    lag = pp.get('discovery_lag_s', RECOVERY_DISCOVERY_LAG_S)
    return int(math.ceil(pp['recovery_min_evidence_s'] + (pp['recovery_consecutive'] - 1) * pp['recovery_poll_s']
                         + max(RECOVERY_DISCOVERY_LAG_S + RECOVERY_MARGIN_S, lag + pp['recovery_poll_s'])))


def _iface_executor():
    if __package__ in (None, ''):
        from v2.iface import executor
    else:
        from .iface import executor
    return executor


def _contract_faults(contract):
    steps = (contract.get('schedule') or {}).get('steps')
    if not isinstance(steps, list):
        raise ExecutorConfigError('contract.schedule.steps is required (the fault onsets and TTLs)')
    return [{'onset_s': s.get('offset_s'), 'ttl_s': s.get('ttl_s')} for s in steps]


def build(contract, plan, fault_requirements=None, produced_at=None, options_path='EXPERIMENT-OPTIONS.json',
          overrides_path='WORLD-OVERRIDES.json', measurement=None, world_profile=None):
    """The stamped, validated I5 record. Refused (ExecutorConfigError) on any problem. produced_at is required (the record is then
    reproducible byte for byte)."""
    if not isinstance(produced_at, str) or not produced_at:
        raise ExecutorConfigError('produced_at is required (an RFC 3339 Z instant)')
    _keys(plan, PLAN_KEYS, 'plan', ('schema', 'scenario', 'front_door_peak_milli_rps', 'timing', 'phase_policy'))
    if plan['schema'] != PLAN_SCHEMA:
        raise ExecutorConfigError('plan schema %r, want %r' % (plan['schema'], PLAN_SCHEMA))
    for k in ('contract_id', 'scientific_sha256'):
        if not isinstance(contract.get(k), str):
            raise ExecutorConfigError('contract.%s is required' % k)
    sc = plan['scenario']
    if sc in VERSIONED_NO_OPTIONS:
        raise ExecutorConfigError('scenario %s takes no experiment options: the executor refuses options on its versioned '
                                  'scenarios (factory-run %s runs its fixed schedule)' % (sc, sc))
    if sc not in SCENARIO_FAULTS:
        raise ExecutorConfigError('scenario %r is not one of %s' % (sc, sorted(SCENARIO_FAULTS)))
    # gen-f MINOR-8: the discovery lag comes from the measured Gate-A harness check latency, never from the plan, and the
    # recovery observation is derived from it by the recovery closing rule when the plan leaves it out.
    ppin = plan['phase_policy']
    if isinstance(ppin, dict) and ('discovery_lag_s' in ppin or 'discovery_lag_provenance' in ppin):
        raise ExecutorConfigError('phase_policy.discovery_lag_s comes from the world measurement (gate_a.harness_check_latency_s), not the plan')
    services = [((m or {}).get('target') or {}).get('service') for m in ((contract.get('members') or {}).get('by_step') or {}).values()]
    lag, lag_prov, lag_note = discovery_lag_from_measurement(measurement, [x for x in services if x])
    ppin = dict(ppin, discovery_lag_s=lag, discovery_lag_provenance=lag_prov) if isinstance(ppin, dict) else ppin
    _keys(plan['timing'], PLAN_TIMING_KEYS, 'plan.timing', tuple(k for k in PLAN_TIMING_KEYS if k != 'recovery_observation_s'))
    tin, notes = dict(plan['timing']), [lag_note]
    if 'recovery_observation_s' not in tin:
        try:
            rp = {k: _int(ppin[k], 'phase_policy.' + k, 1) for k in ('recovery_min_evidence_s', 'recovery_consecutive', 'recovery_poll_s')}
        except (KeyError, TypeError):
            raise ExecutorConfigError('phase_policy lacks the recovery fields the recovery observation is derived from')
        tin['recovery_observation_s'] = recovery_observation_floor(dict(rp, discovery_lag_s=lag))
        notes.append('timing.recovery_observation_s %d derived = recovery closing + max(20 s, discovery_lag_s + recovery_poll_s)'
                     % tin['recovery_observation_s'])
    timing = _timing(dict(tin, faults=_contract_faults(contract)))
    lo, hi = SCENARIO_FAULTS[sc]
    if not lo <= len(timing['faults']) <= hi:
        raise ExecutorConfigError('%d scheduled fault(s) for scenario %s' % (len(timing['faults']), sc))
    si = plan.get('scrape_interval_s')
    if si is not None:
        _num(si, 'scrape_interval_s', 1, 60, integer=True)
    pp = _phase_policy(ppin, timing, si or RUNTIME_SCRAPE_INTERVAL_S)
    _contract_windows(contract, timing, pp, measurement)
    if plan.get('recovery_anchor') is not None and not RECOVERY_ANCHOR_ENABLED:
        raise ExecutorConfigError(RECOVERY_ANCHOR_DISABLED)
    anchor = _anchor(plan.get('recovery_anchor'), world_profile, measurement, plan.get('inflight_backoff'), [x for x in services if x])
    tail = anchor['tail_s'] if anchor else 0
    if timing['recovery_grace_s'] <= tail + timing['recovery_observation_s'] + HARNESS_POLL_S:  # review MINOR-1
        raise ExecutorConfigError('recovery_grace_s %d not beyond tail %d + recovery observation %d + poll %d'
                                  % (timing['recovery_grace_s'], tail, timing['recovery_observation_s'], HARNESS_POLL_S))
    for i, f in enumerate(timing['faults']):
        if f['onset_s'] + timing['onset_jitter_s'] + f['ttl_s'] + tail + timing['recovery_observation_s'] > timing['observation_window_s']:
            raise ExecutorConfigError('fault %d end + jitter + recovery tail + recovery observation exceeds the window' % i)
    if si is not None and timing['faults'] and timing['onset_jitter_s'] < si:
        # defence in depth (A's compiler is the primary enforcer): the onset is uniform over at least one scrape cycle
        raise ExecutorConfigError('onset_jitter_s %d below the scrape interval %d s' % (timing['onset_jitter_s'], si))
    b = budget(timing, pp, tail)
    if b['total_s'] > MAX_WALL_CLOCK_S:
        raise ExecutorConfigError('declared wall clock %d s (%s) exceeds the class-S episode bound %d s' % (b['total_s'], b, MAX_WALL_CLOCK_S))
    load = _streams(plan.get('targeted_load') or [])
    fd = _int(plan['front_door_peak_milli_rps'], 'front_door_peak_milli_rps', 1, MAX_STREAM_MILLI_RPS)
    if load and fd + sum(r['milli_rps'] for r in load) > MAX_STREAM_MILLI_RPS:
        raise ExecutorConfigError('front door %d + targeted load exceeds the %d milli-rps ingress ceiling' % (fd, MAX_STREAM_MILLI_RPS))
    options = {'schema': OPTIONS_V2, 'timing': timing, 'phase_policy': dict(pp, version=PHASE_POLICY_VERSION), 'targeted_load': load}
    dp = _drain_policy(plan.get('drain_policy'))
    if dp and dp.get('derivation'):
        # delta review N-3: the derivation cites evidence of this world's measurement
        known = {sg.get('evidence_id') for sg in (measurement or {}).get('segments') or []}
        unknown = [x for x in dp['derivation']['evidence_ids'] if x not in known]
        if unknown:
            raise ExecutorConfigError('drain_policy.derivation evidence_ids %s are not segments of world-measurement %s'
                                      % (unknown, (measurement or {}).get('measurement_id')))
    for k, v in (('drain_policy', dp), ('pre_injection_screen', _screen(plan.get('pre_injection_screen'))),
                 ('recovery_anchor', anchor), ('scrape_interval_s', si)):
        if v is not None:
            options[k] = v
    overrides = {'schema': WORLD_OVERRIDES}
    for k, v in (('replicas', _replicas(plan.get('replicas'))), ('lock_timeouts', f04_lock_timeouts(contract, plan, fault_requirements)),
                 ('targeted_load', load)):
        if v:
            overrides[k] = v
    lb = _latency_buckets(plan.get('latency_buckets'))
    if lb:
        overrides['latency_buckets'] = lb
    if len(overrides) == 1:
        overrides = None
    ix = _iface_executor()
    rec = ix.build(contract['contract_id'], contract['scientific_sha256'], sc, fd, options, overrides, options_path,
                   overrides_path if overrides else None, produced_at, PRODUCER)
    body = {k: v for k, v in rec.items() if k != 'content_sha256'}
    body['notes'] = notes
    rec = common.stamp(body)
    why = ix.validate(rec)
    if why:
        raise ExecutorConfigError('executor-config.v1 refused: %s' % '; '.join(why))
    return rec


def _write_once(path, data):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    try:
        os.write(fd, data)
    finally:
        os.close(fd)
    os.chmod(path, 0o444)


def write(contract, plan, out_dir, fault_requirements=None, produced_at=None, measurement=None, world_profile=None):
    """Write EXPERIMENT-OPTIONS.json, WORLD-OVERRIDES.json (only with an override) and EXECUTOR-CONFIG.json write-once (0444) into
    out_dir, each exactly common.canonical(document); returns the I5 record. Its wiring paths are relative to out_dir.
    Atomic (review NIT): every file is written to a temporary name first, and only when all are complete and none of the
    final names exists are they renamed into place; a failure leaves no final file."""
    rec = build(contract, plan, fault_requirements, produced_at, measurement=measurement, world_profile=world_profile)
    os.makedirs(out_dir, exist_ok=True)
    files = [(rec['wiring']['experiment_options_path'], encode(rec['experiment_options']))]
    if rec['world_overrides'] is not None:
        files.append((rec['wiring']['world_overrides_path'], encode(rec['world_overrides'])))
    files.append(('EXECUTOR-CONFIG.json', encode(rec)))
    for name, _ in files:
        if os.path.lexists(os.path.join(out_dir, name)):
            raise FileExistsError(os.path.join(out_dir, name))
    tmps, linked = [], []
    try:
        for name, data in files:
            tmp = os.path.join(out_dir, '.%s.tmp-%d' % (name, os.getpid()))
            _write_once(tmp, data)
            tmps.append((tmp, os.path.join(out_dir, name)))
        for tmp, final in tmps:
            os.link(tmp, final)  # never replaces an existing name (write-once); raises FileExistsError
            linked.append(final)
    except BaseException:
        for final in linked:  # roll back: no partial set is left behind
            os.chmod(final, 0o600)
            os.remove(final)
        raise
    finally:
        for tmp, _ in tmps:
            if os.path.lexists(tmp):
                os.remove(tmp)  # a hard link of the final file: never chmod it (the final keeps 0444)
    return rec


def f02_v8_options(timing, phase_policy, pre_injection_screen):
    """F02 Path B (rules/f02_path_b.py, V2-F02:E2v8/v1; inert until adopted): the sealed arena.episodeharness.experiment-options.v2
    document for one F02 factory-run E2, through this module's own validators (_timing, _phase_policy, _screen, budget) and
    encode(), nothing else. It is not an I5 record: there is no I4 contract and no world measurement, so no discovery lag is
    declared (the release then applies RecoveryDiscoveryLag 2 s, as the ordinary E2 runs) and there is no targeted load or world
    override. The screen is required and goes through _screen (any missing field refused; nothing is defaulted)."""
    if pre_injection_screen is None:
        raise ExecutorConfigError('F02 options need the pre_injection_screen (factory-run refuses F02 without it)')
    t = _timing(timing)
    if len(t['faults']) != 1:
        raise ExecutorConfigError('F02 options schedule exactly one fault (E2), got %d' % len(t['faults']))
    if not isinstance(phase_policy, dict) or 'discovery_lag_s' in phase_policy or 'discovery_lag_provenance' in phase_policy:
        raise ExecutorConfigError('F02 options declare no discovery lag (no world measurement backs one)')
    pp = _phase_policy(phase_policy, t)
    if t['recovery_grace_s'] <= t['recovery_observation_s'] + HARNESS_POLL_S:
        raise ExecutorConfigError('recovery_grace_s %d not beyond recovery observation %d + poll %d'
                                  % (t['recovery_grace_s'], t['recovery_observation_s'], HARNESS_POLL_S))
    b = budget(t, pp)
    if b['total_s'] > MAX_WALL_CLOCK_S:
        raise ExecutorConfigError('declared wall clock %d s exceeds the class-S episode bound %d s' % (b['total_s'], MAX_WALL_CLOCK_S))
    return {'schema': OPTIONS_V2, 'timing': t, 'phase_policy': dict(pp, version=PHASE_POLICY_VERSION), 'targeted_load': [],
            'pre_injection_screen': _screen(pre_injection_screen)}


def write_options(path, options):
    """Write one options document exactly as encode() (write-once 0444); returns the sha256 of the written bytes."""
    data = encode(options)
    _write_once(path, data)
    return hashlib.sha256(data).hexdigest()


# Release candidate Path A (af2ad14, docs/factory-v2/RELEASE-CANDIDATE-PATHA.md): the run-level pre-injection screen gate file.
# Mirrors arena/cmd/arena-gate/pre_injection_gate.go:43-55 (env names, file fields) and
# arena/internal/episodeharness/pre_injection_gate.go:30-47 (schema, the F02-MTA-1 raise-only floors, decision point D-1) at af2ad14.
GATE_SCHEMA = 'arena.factory.pre-injection-screen.v1'
GATE_FILE = 'pre-injection-gate.json'
ENV_GATE, ENV_GATE_SHA = 'ARENA_FACTORY_PRE_INJECTION_GATE', 'ARENA_FACTORY_PRE_INJECTION_GATE_SHA256'
GATE_KEYS = ('amplification', 'ceiling_rps', 'metric', 'schema', 'stress')
GATE_AMPLIFICATION_FLOOR, GATE_STRESS_FLOOR = 6.43, 1.25


def pre_injection_gate(screen):
    """The canonical gate document {schema, metric, amplification, stress, ceiling_rps} for one screen (the {amplification,
    stress, ceiling_rps} that rules/f02_bootstrap.check_screen returns). The screen goes through _screen (the Go bounds:
    metric internal_http_rps, A and stress in [1, 1000], ceiling in (0, 300]); the release's floors (A >= 6.43, stress >= 1.25)
    are refused here too, never raised. Nothing is defaulted: a missing field is refused."""
    if not isinstance(screen, dict):
        raise ExecutorConfigError('the pre-injection gate needs a screen {amplification, stress, ceiling_rps}')
    _keys(screen, GATE_KEYS, 'pre-injection gate', ('amplification', 'stress', 'ceiling_rps'))
    if screen.get('metric', SCREEN_METRIC) != SCREEN_METRIC or screen.get('schema', GATE_SCHEMA) != GATE_SCHEMA:
        raise ExecutorConfigError('pre-injection gate metric %r / schema %r, want %s / %s' % (
            screen.get('metric'), screen.get('schema'), SCREEN_METRIC, GATE_SCHEMA))
    s = _screen({k: screen[k] for k in ('amplification', 'stress', 'ceiling_rps')})
    if not s['amplification'] >= GATE_AMPLIFICATION_FLOOR or not s['stress'] >= GATE_STRESS_FLOOR:
        raise ExecutorConfigError('pre-injection gate amplification %g / stress %g below the F02-MTA-1 raise-only floors %g / %g'
                                  % (s['amplification'], s['stress'], GATE_AMPLIFICATION_FLOOR, GATE_STRESS_FLOOR))
    return {'schema': GATE_SCHEMA, 'metric': s['metric'], 'amplification': s['amplification'], 'stress': s['stress'],
            'ceiling_rps': s['ceiling_rps']}


def write_gate(path, doc):
    """Write one gate document exactly as encode() (write-once 0444) after re-deriving it; returns the sha256 of the bytes."""
    if not isinstance(doc, dict) or tuple(sorted(doc)) != GATE_KEYS or doc.get('schema') != GATE_SCHEMA:
        raise ExecutorConfigError('not a strict %s document: keys %s' % (GATE_SCHEMA, sorted(doc) if isinstance(doc, dict) else doc))
    if pre_injection_gate(doc) != doc:
        raise ExecutorConfigError('the gate document is not canonical (it re-derives differently)')
    return write_options(path, doc)


def verify_gate_file(path, sha256):
    """(document or None, problems): the file re-hashes to the pin, is canonical bytes, strictly the gate keys, the schema, and
    re-derives through pre_injection_gate (so the release's strict decode and Validate would accept it). Never raises."""
    try:
        with open(path, 'rb') as f:
            raw = f.read()
    except (OSError, TypeError) as e:
        return None, ['pre-injection gate file unreadable: %s' % e]
    got = hashlib.sha256(raw).hexdigest()
    if not isinstance(sha256, str) or got != sha256:
        return None, ['pre-injection gate %s re-hashes to %s, pinned %s' % (path, got[:12], str(sha256)[:12])]
    try:
        doc = json.loads(raw)
    except ValueError as e:
        return None, ['pre-injection gate is not JSON: %s' % e]
    if encode(doc) != raw:
        return None, ['pre-injection gate is not canonical bytes']
    if not isinstance(doc, dict) or tuple(sorted(doc)) != GATE_KEYS or doc.get('schema') != GATE_SCHEMA:
        return None, ['pre-injection gate is not a strict %s document' % GATE_SCHEMA]
    try:
        if pre_injection_gate(doc) != doc:
            return None, ['pre-injection gate does not re-derive canonically']
    except ExecutorConfigError as e:
        return None, ['pre-injection gate refused: %s' % e]
    return doc, []


def env_for(rec, out_dir):
    """The driver wiring of an I5 record written into out_dir: the episode-stage env and the episode config patch."""
    env = {ENV_OPTIONS: os.path.join(os.path.abspath(out_dir), rec['wiring']['experiment_options_path']),
           ENV_OPTIONS_SHA: rec['experiment_options_sha256']}
    if rec['world_overrides'] is not None:
        env[ENV_OVERRIDES_SHA] = rec['world_overrides_sha256']  # review MINOR-4: arena-gate verifies it
    return {'env': env,
            'episode_config_patch': ({'episode': {'world': {'world_overrides': rec['world_overrides']}}}
                                     if rec['world_overrides'] is not None else None)}


def main(argv=None):
    import argparse
    ap = argparse.ArgumentParser(description='write the I5 executor config from a frozen contract (I4) and an executor plan')
    ap.add_argument('contract')
    ap.add_argument('plan')
    ap.add_argument('out_dir')
    ap.add_argument('--fault-requirements', action='append', default=[], metavar='STEP=PATH')
    ap.add_argument('--produced-at', required=True, help='RFC 3339 Z instant recorded as produced_at')
    ap.add_argument('--measurement', required=True, help='world-measurement.v1 of the world (gate_a.harness_check_latency_s)')
    ap.add_argument('--world-profile', help='world-profile.v2 of the world (required with a recovery_anchor)')
    a = ap.parse_args(argv)
    fr = {}
    for x in a.fault_requirements:
        step, _, path = x.partition('=')
        fr[step] = common.read_json(path)
    rec = write(common.read_json(a.contract), common.read_json(a.plan), a.out_dir, fr, produced_at=a.produced_at,
                measurement=common.read_json(a.measurement), world_profile=common.read_json(a.world_profile) if a.world_profile else None)
    print(json.dumps({'record': rec, 'wiring': env_for(rec, a.out_dir)}, indent=1, sort_keys=True))
    return 0


if __name__ == '__main__':  # pragma: no cover
    raise SystemExit(main())
