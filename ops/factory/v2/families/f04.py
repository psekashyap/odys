"""F04 family adapter (families/f04.py, owned by family workstream C-F04): F-PG-LOCK-CONTENTION under a world-side bounded lock wait.

requirements(world_profile, measurement=None, overrides=None, *, policy=None) is the interface. It returns an I2
fault-requirements.v1 record (rev 1.2: measures[], safety_screens[], contract_bounds{}, dated mechanism parameters) built with
the base i2_record / i2_refusal helpers, or a REFUSED record with the class and the numbers. The F04 effect standard, and so every
F04 authorization, is behind the hold F04-EFFECT-STANDARD-ADOPTION (AUTHORIZATION_REQUIRED). It is enforced at authorization
(base.hold_problems via verify_authorization_extra), never at planning.

Mechanism (Go source, read only):
  - actuator/f4_pglock.go: BEGIN; SELECT .. FOR UPDATE on the leading lock_rows rows of arena_events (row 1 is the contention row
    every world `update` touches); hold for hold_ms in [100, 300000]; release. PostgreSQL ends the session at hold + 2 s
    (idle_in_transaction_session_timeout, pg_rowlock.go idleSlack), with or without the controller.
  - worldgen/overrides.go: lock_timeouts {datastore, lock_timeout_ms} for PostgreSQL only, strictly inside (250, 1000) ms. 250 is
    intervention.LockWaitThreshold (a wait is observable); 1000 is the world edge timeout. Carried in world-overrides.v1 and
    mirrored in the I1 profile datastores[].lock_timeout_ms.
  - datastore/backend.go: with Tl > 0 the contention UPDATE runs under SET LOCAL lock_timeout = Tl. SQLSTATE 55P03 becomes
    ErrContentionLockTimeout, counted as datastore_ops_total{op="update",outcome="timeout"}, observed in
    datastore_duration_seconds and answered 500. The backend does not retry. The query op (SELECT generate_series) takes no row
    lock and is not blocked (MVCC).
  - worldgen/generator.go:1716-1760: each execution of a worldgen endpoint runs, on its primary PostgreSQL datastore, one query
    and one update of the contention row. F04 does not take the op mix from this template: update_share is MEASURED (executions /
    slot ops); the template op list is only a cross-check for worldgen worlds.
  - server.go:364-377: the request order is work -> datastore -> downstream, and a datastore error answers 500 before any
    downstream call. Under the lock, a user is therefore a leaf: its latency is at most its healthy latency + Tl.
    Callers retry (DBLV-001: no retry inside a retry subtree, so a path of edges e carries 1 + sum r_e attempts).
  - telemetry/metrics.go: datastore_duration_seconds uses prometheus.DefBuckets (0.25 is a bound) unless the world plans a
    latency_buckets override (B's I5), which applies to all four latency histograms; the lock-wait bound is then the smallest
    planned bound >= 0.25 s (it must lie below Tl), and the record says so.

So, under the lock, every update a user of the datastore issues waits Tl and is refused; the 500 propagates up the request path.
The V1 criterion (slot op-rate ratio decrease AND namespace non-2xx delta) cannot be reached under a bounded wait: ops are counted
whatever their result and retries add ops, so the derived expected_slot_op_rate_ratio is >= 1 whenever no user lies behind
another user (F04-V2-CONTRACT-CANDIDATE section 3). The measures are defined from the bounded-wait mechanism itself (55P03
refusals, lock-wait observations, the namespace consequence). No V1 number is a floor, fallback, ceiling or veto. The V1 rows are
named only as a comparative label (V1_REFERENCE).

Science policy: alpha (family_wise.alpha), power and the minimum effects (minimum_effect.F04.<metric>) come only from the I3
science-policy.v1 passed as `policy`. Without one (planning), the record is still produced (topology, op mix, lock timeout window,
mechanism parameters, measure definitions) and every policy-dependent number is replaced by the name of the missing policy entry.
A given policy that is invalid or lacks a minimum_effect.F04 entry refuses with the I2 1.4 class POLICY, naming the entries.
Nothing falls back to a V1 value or to a constant here.

Round 3 (iface 1.5, shared fixtures r3): update_share is measured from slots[*].ops_by_kind (the executions / ops formula is the
fallback), and the lock-wait bound is iface.metrics.lock_wait_bound_s.
"""
import math
import os

from v2 import common
from .base import NO_Q01, FamilyAdapter, core

H = os.path.expanduser('~')
HOLD_RECORD = os.path.join(H, 'day9-ops', 'factory-v2', 'approved', 'F04-EFFECT-STANDARD-ADOPTION.json')
DETAIL_SCHEMA = common.schema('f04-bounded-wait-measures')
MEASURES_ID = 'f04-bounded-wait-measures.v2'
PRODUCER = 'ops/factory/v2/families/f04.py'
PG_TECH = 'db.postgres'

# ---- mechanism facts of the world runtime (physics of the bounded wait; none is an acceptance value)
LOCK_WAIT_THRESHOLD_MS = 250      # arena/internal/intervention/registry.go:593 LockWaitThreshold
LOCK_WAIT_S = LOCK_WAIT_THRESHOLD_MS / 1000.0
OVERRIDE_LO_MS = 250              # arena/internal/worldgen/overrides.go:52 MinLockTimeoutMs (exclusive)
OVERRIDE_HI_MS = 1000             # overrides.go:53 MaxLockTimeoutMs (exclusive)
POOL_SIZE = 8                     # arena/internal/config/config.go:12 DefaultDatastorePoolSize (pgx MaxConns per process)
HOP_MS = 2                        # arena/internal/worldgen/runtime_overhead.go:33 overheadHTTPHopMs
EDGE_TIMEOUT_MS = 1000            # worldgen/layered_dag.go:157 EdgeSpec TimeoutMs (used only when I1 edges[].timeout_ms is absent)
EDGE_RETRIES = 1                  # layered_dag.go:158 RetryCount (used only when I1 edges[].retries is absent)
EDGE_BACKOFF_MS = 10              # layered_dag.go:159 BackoffMs
BACKOFF_JITTER = 0.25             # downstream.go:379 jitterCeiling := backoff / 4
HOLD_MS_MIN, HOLD_MS_MAX = 100, 300000   # actuator/f4_pglock.go:19 hold_ms bound
IDLE_SLACK_S = 2                  # datastore/pg_rowlock.go:36 idleSlack (session self-expiry at hold + 2 s)
LOCK_ROWS = 1                     # row 1 = ContentionRowID, the row every update touches (backend.go:153); more rows add nothing
UPDATES_PER_EXECUTION = 1         # backend.go:208 UpdateContentionRow: an endpoint execution updates the contention row once
WORLDGEN_OP_LIST = ('query', 'update')   # generator.go:1716-1760: CROSS-CHECK ONLY for worldgen worlds (never the value)
# Every line-cited Go constant above, as (repo-relative path, line, the exact stripped source line); checked against the Go source by
# test_f04 (TestCitations), so a moved or changed constant fails the family tests instead of leaving a stale citation.
CITES = (
    ('arena/internal/intervention/registry.go', 593, 'const LockWaitThreshold = 250 * time.Millisecond'),
    ('arena/internal/worldgen/overrides.go', 52, 'MinLockTimeoutMs = 250'),
    ('arena/internal/worldgen/overrides.go', 53, 'MaxLockTimeoutMs = 1000'),
    ('arena/internal/worldgen/overrides.go', 229, 'case l.LockTimeoutMs <= MinLockTimeoutMs || l.LockTimeoutMs >= MaxLockTimeoutMs:'),
    ('arena/internal/config/config.go', 12, 'DefaultDatastorePoolSize  = 8'),
    ('arena/internal/datastore/backend.go', 128, 'poolCfg.MaxConns = int32(poolSize)'),
    ('arena/internal/worldgen/runtime_overhead.go', 33, 'overheadHTTPHopMs        = 2'),
    ('arena/internal/worldgen/layered_dag.go', 157, 'TimeoutMs:    1000,'),
    ('arena/internal/worldgen/layered_dag.go', 158, 'RetryCount:   1,'),
    ('arena/internal/worldgen/layered_dag.go', 159, 'BackoffMs:    10,'),
    ('arena/internal/downstream/downstream.go', 379, 'jitterCeiling := backoff / 4'),
    ('arena/internal/fault/actuator/f4_pglock.go', 19, '"hold_ms":   {Min: 100, Max: 300000},'),
    ('arena/internal/fault/actuator/f4_pglock.go', 20, '"lock_rows": {Min: 1, Max: 100},'),
    ('arena/internal/datastore/pg_rowlock.go', 36, 'idleSlack            = 2 * time.Second'),
    ('arena/internal/datastore/pg_rowlock.go', 138, 'idle := (req.Hold + idleSlack).Milliseconds()'),
    ('arena/internal/datastore/backend.go', 153, 'const ContentionRowID int64 = 1'),
    ('arena/internal/datastore/backend.go', 208, 'func (b *PostgresBackend) UpdateContentionRow(ctx context.Context) error {'),
    ('arena/internal/datastore/backend.go', 283, 'func (b *PostgresBackend) Query(ctx context.Context, rows int) error {'),
)
SOURCES = {
    'lock_wait_threshold_ms': 'arena/internal/intervention/registry.go:593 LockWaitThreshold',
    'override_bounds_ms': 'arena/internal/worldgen/overrides.go:48-53,229 MinLockTimeoutMs / MaxLockTimeoutMs, exclusive',
    'pool_size': 'arena/internal/config/config.go:12 DefaultDatastorePoolSize (datastore/backend.go:128 MaxConns)',
    'hop_ms': 'arena/internal/worldgen/runtime_overhead.go:33 overheadHTTPHopMs',
    'edge': 'I1 edges[].timeout_ms / edges[].retries when given; otherwise arena/internal/worldgen/layered_dag.go:155-160 EdgeSpec '
            '{TimeoutMs 1000, RetryCount 1, BackoffMs 10}; downstream.go:313-399 (DBLV-001 retry subtree, jitter <= backoff/4)',
    'request_order': 'arena/internal/server/server.go:364-377 work -> datastore -> downstream; a datastore error answers 500 first',
    'hold_ms': 'arena/internal/fault/actuator/f4_pglock.go:18-21 hold_ms [100, 300000], lock_rows [1, 100]',
    'self_expiry': 'arena/internal/datastore/pg_rowlock.go:36,138 idle_in_transaction_session_timeout = hold + 2 s',
    'timeout_counting': 'arena/internal/datastore/backend.go:199-258 SET LOCAL lock_timeout; 55P03 -> ErrContentionLockTimeout '
                        '-> datastore_ops_total{op=update} label timeout, HTTP 500, no retry in the backend',
    'histogram': 'arena/internal/telemetry/metrics.go datastore_duration_seconds: prometheus.DefBuckets, or the planned '
                 'latency_buckets override (all four latency histograms)',
    'op_mix': 'backend.go:208 UpdateContentionRow (one update per endpoint execution); worldgen/generator.go:1716-1760 op list '
              '(query, update) as a cross-check for worldgen worlds',
    'query_not_blocked': 'backend.go:283 Query = SELECT generate_series(1, n): no row lock, not blocked by a held FOR UPDATE (MVCC)',
}

# ---- safety (not science): eps, the tolerated long-run share of time one process needs more connections than its pgx pool for
# waiting updates. It bounds lock_timeout_ms (H3) and is the confidence level of the rate upper bounds used for the planning window,
# so the window, which world_planner needs before any policy is in force, depends on no science-policy value.
# Why 0.001 (DECLARED; a safety tolerance, not derived from any outcome, no V1 value):
#   (a) consequence: while all POOL_SIZE connections hold waiting updates, a query waits for a connection, its request outlives
#       W + Tl and H2 (the caller receives the 500, not its own deadline) can fail for it; overflow time is attribution damage;
#   (b) size: at the longest admissible hold (HOLD_MS_MAX 300 s) the expected overflow time is eps x 300 s = 0.3 s, below one edge
#       deadline (1 s, layered_dag.go:157) and 50x below the shortest scrape interval of the fixture worlds (15 s), so no judged
#       scrape window is expected to carry overflow;
#   (c) error budget: the two uses (rate upper bound at 1 - eps, overflow at eps) fail together with probability <= 2 eps = 0.002,
#       an order of magnitude below any family_wise.alpha an I3 policy may set for the scientific checks (0.05 in the fixture), so
#       the safety screen never dominates the scientific error budget;
#   (d) sensitivity: on the shared fixture worlds the window is bound by the deadline (H2), not the pool, for every eps in
#       [1e-4, 1e-2] (test_f04 TestSafetyEps), so the I2 statuses do not depend on this choice there.
# Owner: the safety policy (I3 safety-policy.v1) should state eps; until it does, F04 declares it here (request to LEAD / A).
SAFETY = {'pool_overflow_eps': 0.001}
SAFETY_SOURCES = {'pool_overflow_eps': 'DECLARED safety tolerance of F04 (families/f04.py SAFETY: consequence, size 0.3 s at the '
                                       'longest hold, 2 eps << family_wise.alpha, sensitivity tested): P(waiting updates of one '
                                       'process >= its pgx pool) <= eps at the upper (1 - eps) Poisson bound of the measured op rate'}
CHECK_COUNT = 6   # E1-E3 + R1-R3: this family's contribution to the episode's Holm family (A designs each check at alpha / m)
METRIC_OF = {'1': 'slot_lock_timeout_rate', '2': 'slot_lock_wait_fraction', '3': 'ns_non2xx_ratio_delta'}

HOLDS = ({'id': 'F04-EFFECT-STANDARD-ADOPTION', 'kind': 'operator_hold', 'record': HOLD_RECORD,
          'ref': 'F04 effect-standard adoption: the bounded-wait effect and recovery measures of %s (%s) must be adopted by the '
                 'operator (class-B) before any F04 authorization. The V1 rate-ratio standard is unreachable under a bounded lock and '
                 'is not adopted. The adoption record must also dispose of the F04 qualification items N2 (timeout-ON safety '
                 'budget), N3 (lock evidence), N5 (episode PostgreSQL route) and the evaluator F04 branch' % (PRODUCER, MEASURES_ID)},)

ELIGIBILITY_RULE = ('a PostgreSQL datastore slot (technology db.postgres) with at least one user service on a request path (reachable '
                    'from the front door or a targeted-load stream over sync_http edges) that has a datastore edge to it. The held row '
                    'blocks every user of that datastore, so the target is the datastore and every such user is a target slot. The '
                    'datastore is admissible when its op mix is measured (update_share), its lock-wait share is resolvable on the slot '
                    'histogram, a lock_timeout_ms strictly inside the override bounds meets the hard bounds H1-H3 (f04._window) and '
                    'any planned lock_timeout_ms lies inside them')
# I10 names (iface/metrics.py). slot_* series are summed over every user slot bound to the held datastore.
SIGNALS = (
    ('slot_lock_timeout_rate', 'effect', 'increase', 'slot', 'E1: 55P03 refusals of contention-row updates (label timeout)'),
    ('slot_lock_wait_fraction', 'effect', 'increase', 'slot', 'E2: slot ops above the lock-wait bucket bound (see measures[F04-E2])'),
    ('ns_non2xx_ratio_delta', 'effect', 'increase', 'namespace', 'E3: the request-path consequence (500 upward)'),
    ('slot_datastore_p95_delta_s', 'mechanism', 'increase', 'slot', 'descriptive: the slot p95 moves into the bucket holding '
     '[Tl, Tl + eps]; not an acceptance check (bucket-interpolated)'),
    ('slot_op_rate_ratio', 'mechanism', 'increase', 'slot', 'descriptive only (mechanism.params.expected_slot_op_rate_ratio >= 1): '
     'under a bounded wait ops are counted whatever their result and retries add ops; the V1 decrease criterion is not used'),
    ('slot_lock_timeout_rate', 'recovery', 'decrease', 'slot', 'R1: refusals back to the healthy process'),
    ('slot_lock_wait_fraction', 'recovery', 'decrease', 'slot', 'R2: lock-wait observations back to the healthy process'),
    ('ns_non2xx_ratio_delta', 'recovery', 'decrease', 'namespace', 'R3: namespace errors back to the healthy process'),
    ('slot_lock_wait_fraction', 'quiescence', 'decrease', 'slot', 'Q1: the datastore lock queue drained (no slot op above the '
     'lock-wait bound after the drain bound) together with actuator Inspect = Absent'),
)
MOVES = {'slot_lock_timeout_rate': 'increase', 'slot_lock_wait_fraction': 'increase', 'ns_non2xx_ratio_delta': 'increase'}
REFUSAL_ORDER = ('TOPOLOGY', 'TELEMETRY', 'MECHANISM', 'CAPACITY', 'SAFETY_CEILING', 'POLICY', 'STATISTICAL_POWER', 'EXECUTOR')
BOUND_CLASS = {'override_hi_ms': 'SAFETY_CEILING', 'deadline_ms': 'TOPOLOGY', 'pool_ms': 'CAPACITY'}
# A's compiler (acceptance.check_inputs) refuses a mechanism parameter whose source cites one of these words (M-4).
OUTCOME_WORDS = ('PASS', 'FAIL', 'REJECT', 'VERDICT', 'Q01-EFFECT', 'FAULT PHASE', 'FAULT-PHASE', 'POST-INJECTION', 'EFFECT PHASE',
                 'RECOVERY PHASE', 'OUTCOME')


class _Refusal(Exception):
    def __init__(self, cls, reason, numbers=None, extra=None):
        Exception.__init__(self, reason)
        self.cls, self.reason, self.numbers, self.extra = cls, reason, dict(numbers or {}), dict(extra or {})

    def record(self):
        return {'class': self.cls, 'reason': self.reason, 'numbers': self.numbers}


# ------------------------------------------------------------------ exact statistics (stdlib, deterministic)

def _bisect(f, lo, hi, it=200):
    """The root of the increasing function f on [lo, hi] (f(lo) <= 0 <= f(hi))."""
    for _ in range(it):
        mid = (lo + hi) / 2.0
        if f(mid) > 0:
            hi = mid
        else:
            lo = mid
    return (lo + hi) / 2.0


def _z(p):
    return _bisect(lambda x: 0.5 * math.erfc(-x / math.sqrt(2)) - p, -40.0, 40.0)


def _binom_sf_table(n, p):
    """[P(X >= c) for c in 0..n+1] for X ~ Bin(n, p), from the log pmf (no underflow at the tails that matter)."""
    if p <= 0:
        return [1.0] + [0.0] * (n + 1)
    if p >= 1:
        return [1.0] * (n + 1) + [0.0]
    lp, lq, lgn = math.log(p), math.log1p(-p), math.lgamma(n + 1)
    logs = [lgn - math.lgamma(k + 1) - math.lgamma(n - k + 1) + k * lp + (n - k) * lq for k in range(n + 1)]
    m = max(logs)
    pm = [math.exp(x - m) for x in logs]
    tot = sum(pm)
    sf, acc = [0.0] * (n + 2), 0.0
    for k in range(n, -1, -1):
        acc += pm[k] / tot
        sf[k] = min(1.0, acc)
    return sf


def _cp_upper(k, n, a):
    """Clopper-Pearson one-sided upper (1 - a) bound of a binomial proportion with k events in n trials."""
    if k >= n:
        return 1.0

    def cdf(p):                       # P(X <= k), summed over the k + 1 lower terms only (k is a small healthy count)
        lp, lq, lgn = math.log(p), math.log1p(-p), math.lgamma(n + 1)
        return min(1.0, sum(math.exp(lgn - math.lgamma(i + 1) - math.lgamma(n - i + 1) + i * lp + (n - i) * lq) for i in range(k + 1)))
    return _bisect(lambda p: a - cdf(min(max(p, 1e-300), 1 - 1e-16)), 0.0, 1.0, 100)


def _poisson_cdf(k, mu):
    if k < 0:
        return 0.0
    t = s = math.exp(-mu)
    for i in range(1, k + 1):
        t *= mu / i
        s += t
    return min(1.0, s)


def _poisson_lower(k, a):
    """Exact one-sided lower (1 - a) bound of a Poisson mean from count k."""
    if k <= 0:
        return 0.0
    return _bisect(lambda mu: (1.0 - _poisson_cdf(k - 1, mu)) - a, 0.0, 10.0 * k + 50)


def _poisson_upper(k, a):
    """Exact one-sided upper (1 - a) bound of a Poisson mean from count k."""
    return _bisect(lambda mu: a - _poisson_cdf(k, mu), 0.0, 10.0 * k + 50)


def _sufficiency(k_b, n_b, delta, alpha_check, power, n_cap=200000):
    """One-sided exact binomial check of a window proportion against the healthy baseline.

    The baseline uncertainty is absorbed by testing against the Clopper-Pearson upper bound p0_hi of the baseline at a/2. The window
    test also runs at a/2, so the size is <= a by the union bound. The alternative is the measured baseline p0 + delta. Returns the
    smallest window n on a deterministic grid (from half the normal-approximation n, step max(1, n // 200)) whose exact power at
    the alternative is >= power, up to n_cap (the observations that fit inside the actuator hold bound). Raises _Refusal when no
    n reaches it: the baseline is too short to resolve the effect, or the normal-approximation n is more than twice n_cap."""
    a = alpha_check / 2.0
    p0 = k_b / float(n_b)
    p0_hi = _cp_upper(k_b, n_b, a)
    p1 = min(1.0, p0 + delta)
    nums = {'baseline_k': k_b, 'baseline_n': n_b, 'p0': round(p0, 6), 'p0_hi': round(p0_hi, 6), 'p1': round(p1, 6),
            'alpha_test': a, 'power': power}
    if p1 <= p0_hi:
        raise _Refusal('STATISTICAL_POWER', 'the alternative p0 + delta %.6f does not exceed the baseline upper bound %.6f: the '
                       'healthy baseline (n=%d) is too short to resolve the minimum effect' % (p1, p0_hi, n_b), nums)
    za, zb = _z(1 - a), _z(power)
    approx = ((za * math.sqrt(p0_hi * (1 - p0_hi)) + zb * math.sqrt(p1 * (1 - p1))) / (p1 - p0_hi)) ** 2
    n = max(1, int(approx // 2))
    if n > n_cap:
        raise _Refusal('STATISTICAL_POWER', 'the minimum effect needs about %d observations (normal approximation), more than twice the '
                       '%d that fit inside the actuator hold bound' % (int(approx), n_cap), dict(nums, n_approx=int(approx), n_cap=n_cap))
    while n <= n_cap:
        sf0 = _binom_sf_table(n, p0_hi)
        c = next(c for c in range(n + 2) if sf0[c] <= a)
        pw = _binom_sf_table(n, p1)[c] if c <= n else 0.0
        if pw >= power:
            return dict(nums, n_required=n, critical_count=c, critical_fraction=round(c / float(n), 6), power_at_mde=round(pw, 6))
        n += max(1, n // 200)
    raise _Refusal('STATISTICAL_POWER', 'no window of at most %d observations (the actuator hold bound) reaches power %s' % (n_cap, power),
                   dict(nums, n_cap=n_cap))


# ------------------------------------------------------------------ the science policy (I3 science-policy.v1 only)

def _policy(policy):
    """The F04 view of an I3 science-policy.v1: alpha_fw (family_wise.alpha), power and the minimum_effect.F04 entries this family
    can use. Nothing here has a default: a missing policy or entry is named in `missing`, never replaced."""
    out = {'present': False, 'given': policy is not None, 'ref': None, 'alpha_fw': None, 'power': None, 'me': {}, 'missing': []}
    if policy is None:
        out['missing'] = ['science-policy.v1 (family_wise.alpha, power, minimum_effect.F04.%s)' % '/'.join(METRIC_OF.values())]
        return out
    from v2.iface import derivation
    why = derivation.validate_policy(policy) if isinstance(policy, dict) else ['the policy is not an object']
    if why:
        out['missing'] = ['a valid science-policy.v1 (%s)' % '; '.join(why[:4])]
        return out
    out.update(present=True, ref={'schema': policy['schema'], 'sha256': policy['content_sha256'], 'id': policy['policy_id']},
               alpha_fw=float(policy['family_wise']['alpha']), power=float(policy['power']), status=policy['status'])
    me = (policy.get('minimum_effect') or {}).get('F04') or {}
    units = {'slot_lock_timeout_rate': ('per_s', 'fraction'), 'slot_lock_wait_fraction': ('fraction',),
             'ns_non2xx_ratio_delta': ('ratio', 'fraction')}
    for metric in METRIC_OF.values():
        e = me.get(metric)
        if e is None:
            out['missing'].append('minimum_effect.F04.%s' % metric)
        elif e['direction'] != 'increase':
            out['missing'].append('minimum_effect.F04.%s (direction %s; the F04 effect is an increase)' % (metric, e['direction']))
        elif e['form'] == 'relative_to_baseline' and e.get('baseline_quantity') != 'mechanism.nominal_effect.%s' % metric:
            out['missing'].append('minimum_effect.F04.%s (relative to %r; F04 supports mechanism.nominal_effect.%s)'
                                  % (metric, e.get('baseline_quantity'), metric))
        elif e['form'] == 'absolute' and e['unit'] not in units[metric]:
            out['missing'].append('minimum_effect.F04.%s (absolute unit %s; F04 supports %s)' % (metric, e['unit'], units[metric]))
        else:
            out['me'][metric] = e
    return out


# ------------------------------------------------------------------ the world (I1 world-profile.v2 + world-measurement.v1 + overrides)

def _hist(latency, bounds):
    """(bounds_s, per-bucket counts incl. +Inf) of an I1 histogram: I1 rev 1.2 `le` maps are CUMULATIVE ({le: observations <= le},
    '+Inf' = total), so the per-bucket counts are the successive differences."""
    keyed = {(math.inf if k == '+Inf' else float(k)): v for k, v in latency.items()}
    cum, last = [], 0
    for b in list(bounds) + [math.inf]:
        last = keyed.get(float(b), last)
        cum.append(last)
    return list(bounds), [cum[0]] + [y - x for x, y in zip(cum, cum[1:])]


def _max_bound_s(bounds, counts):
    """Upper bound of the highest non-empty healthy bucket: the slowest healthy observation at histogram resolution (inf: +Inf)."""
    nz = [i for i, c in enumerate(counts) if c > 0]
    if not nz:
        return None
    return math.inf if nz[-1] >= len(bounds) else float(bounds[nz[-1]])


def _prune(cands):
    """Upper envelope of affine latency candidates (a x Tl + b ms): drop dominated pairs."""
    out = []
    for a, b in sorted(set(cands), key=lambda x: (-x[0], -x[1])):
        if not any(a2 >= a and b2 >= b for a2, b2 in out):
            out.append((a, b))
    return sorted(out)


def _view(wp, meas, ov):
    """The normalized world: services, sync graph with per-edge timeout / retries, PostgreSQL slots and users, the healthy segment,
    the per-user slot series segment.slots{"user/datastore"} and per-service series segment.services{svc} (I1 rev 1.2), and the
    planned lock_timeout_ms (world-overrides lock_timeouts, mirrored by profile datastores[].lock_timeout_ms)."""
    from v2.iface import _v
    svc = {s['name']: s for s in wp['services']}
    edges = wp['dependency_graph']['edges']
    E = {}
    for e in edges:
        if e['kind'] != 'sync_http' or e['from'] not in svc or e['to'] not in svc:
            continue
        r = e.get('retries')
        r = r.get('value') if isinstance(r, dict) else None
        cur = E.get((e['from'], e['to']))
        t = int(e['timeout_ms']) if e.get('timeout_ms') else EDGE_TIMEOUT_MS
        rr = int(r) if r is not None else EDGE_RETRIES
        E[(e['from'], e['to'])] = {'timeout_ms': min(t, cur['timeout_ms']) if cur else t, 'retries': max(rr, cur['retries']) if cur else rr,
                                   'timeout_source': 'I1 edges[].timeout_ms' if e.get('timeout_ms') else 'layered_dag.go:157 default',
                                   'retries_source': 'I1 edges[].retries' if r is not None else 'layered_dag.go:158 default'}
    pg = {}
    for s in wp['services']:
        for sl in s['datastore_slots']:
            if sl['technology'] == PG_TECH:
                pg.setdefault(sl['slot'], set()).add(s['name'])
    ds_edges = {(e['from'], e['slot'] or e['to']) for e in edges if e['kind'] == 'datastore'}
    fd = wp['traffic_plan']['front_door']['service']
    targeted = {t['service']: t['milli_rps'] / 1000.0 for t in wp['traffic_plan']['targeted_load']}
    lt_ov = {x['datastore']: x['lock_timeout_ms'] for x in ((ov or {}).get('lock_timeouts') or [])}
    lt_wp = {d['name']: d['lock_timeout_ms'] for d in (wp.get('datastores') or []) if d.get('lock_timeout_ms') is not None}
    planned = dict(lt_wp, **lt_ov)
    V = {'id': wp['world']['world_id'], 'source': wp['world']['source'], 'svc': svc, 'sync': sorted(E), 'edge': E,
         'pg': {k: sorted(v) for k, v in sorted(pg.items())}, 'ds_edges': ds_edges, 'fd': fd, 'targeted': targeted,
         'kinds': sorted({sl['technology'] for s in wp['services'] for sl in s['datastore_slots']}),
         'telemetry': sorted(set((wp.get('telemetry') or {}).get('required') or []) | set((wp.get('telemetry') or {}).get('optional') or [])),
         'planned': planned, 'planned_source': {k: ('world-overrides.v1 lock_timeouts' if k in lt_ov else 'I1 profile datastores[]')
                                                for k in planned},
         'planned_conflicts': {k: [lt_ov[k], lt_wp[k]] for k in sorted(set(lt_ov) & set(lt_wp)) if lt_ov[k] != lt_wp[k]}}
    if meas is None:
        raise _Refusal('TELEMETRY', 'no world-measurement.v1: F04 measures its op mix (update_share), lock_timeout_ms window and '
                       'measures from the independent pre-injection measurement', {'segments': 0})
    if (meas.get('world_profile') or {}).get('sha256') != wp.get('content_sha256'):
        raise _Refusal('TELEMETRY', 'the measurement %s is not of this world profile (ref %s, profile %s)'
                       % (meas.get('measurement_id'), (meas.get('world_profile') or {}).get('sha256'), wp.get('content_sha256')),
                       {'matching_profile_refs': 0, 'required_matching_profile_refs': 1,
                        'measurement_profile_sha256': (meas.get('world_profile') or {}).get('sha256'),
                        'profile_sha256': wp.get('content_sha256')})
    if not meas['segments']:
        raise _Refusal('TELEMETRY', 'the measurement has no pre-injection segment', {'segments': 0})
    seg = meas['segments'][0]
    dur = _v.ts_epoch(seg['end']) - _v.ts_epoch(seg['start'])
    if 'target' not in (seg.get('latency') or {}) or 'target' not in (seg.get('histogram_bounds_s') or {}) or dur <= 0:
        raise _Refusal('TELEMETRY', 'the healthy segment %s carries no front-door latency histogram with its bounds (or no duration)'
                       % seg['evidence_id'], {'duration_s': dur})
    fb, fc = _hist(seg['latency']['target'], seg['histogram_bounds_s']['target'])
    w = _max_bound_s(fb, fc)
    if w is None or math.isinf(w):
        raise _Refusal('TELEMETRY', 'the front-door healthy latency has no bounded highest bucket (%s): no request-path latency '
                       'bound' % ('empty' if w is None else '+Inf'), {'front_door_requests': sum(seg['target']['requests'])})
    slot = {}
    for key, ss in sorted((seg.get('slots') or {}).items()):  # I1 rev 1.2 segment.slots{"service/slot"} (never an evidence_id suffix)
        user, ds = key.split('/', 1)
        if ss.get('kind') != 'datastore':
            continue
        ent = {'ops': int(sum(ss['ops'])) if ss.get('ops') is not None else None,
               'timeouts': int(sum(ss['timeouts'])) if ss.get('timeouts') is not None else None, 'bounds': None, 'counts': None,
               'ops_by_kind': {k: int(sum(v)) for k, v in sorted((ss.get('ops_by_kind') or {}).items())} or None}
        if 'latency' in ss and 'histogram_bounds_s' in ss:
            ent['bounds'], ent['counts'] = _hist(ss['latency'], ss['histogram_bounds_s'])
        slot.setdefault(ds, {})[user] = ent
    services = {k: {'requests': int(sum(v['requests'])), 'errors': int(sum(v['errors']))}
                for k, v in sorted((seg.get('services') or {}).items())}
    cad = wp['telemetry_cadence']
    V.update(seg=seg, duration_s=dur, w_ms=w * 1000.0, fd_requests=int(sum(seg['target']['requests'])),
             ns_requests=int(sum(seg['namespace']['requests'])), ns_errors=int(sum(seg['namespace']['errors'])), slot=slot,
             services=services, sealed_at=meas['stage']['sealed_at'], seg_start=seg['start'],
             max_gap_s=float(max(list(seg['scrape']['gaps_s']) + [cad['scrape_interval_s'], cad['export_step_s']])),
             measurement_ref={'id': meas['measurement_id'], 'schema': meas['schema'], 'sha256': meas['content_sha256'],
                              'segment': seg['evidence_id'], 'segment_sha256': seg['sha256']})
    return V


# ------------------------------------------------------------------ the op mix (update_share), MEASURED

def _op_mix(V, name, users):
    """update_share of datastore `name`, MEASURED from the healthy segment.

    Primary (I1 1.5): the slot op split itself, segment.slots["u/name"].ops_by_kind:
        update_share = U / O,   U = sum_u ops_by_kind.update,  O = sum_u ops   (datastore_ops_total{op} of the same scrapes).
    Fallback (no ops_by_kind): update_share = (1 update per execution, backend.go:208) x X / O, X = sum_u services[u].requests.
    The query and the update of one execution can fall on the two sides of a segment edge, so the counters disagree by at most
    the executions in flight at the two edges: s = sum_u (2 ceil(r_u W) + 2) (r_u = the user's update or request rate, W = the
    healthy request-path latency bound), each carrying O / N ops (N = U or X). The interval is [(N - s) / (O + s O / N),
    (N + s) / (O - s O / N)]; its LOWER end is the value (every F04 requirement is more demanding with a smaller update share).
    Refusals (MECHANISM): no update measured (the held row would block nothing), or, on the fallback, more executions than ops
    (update_share > 1) or (worldgen) an interval that excludes the world op list share. With ops_by_kind the op list share and the
    executions-per-update are reported as diagnostics only: the split is measured, and the measured split governs. The template
    value is never used."""
    sl = V['slot'].get(name) or {}
    no_ops = sorted(u for u in users if (sl.get(u) or {}).get('ops') is None)
    if no_ops:
        raise _Refusal('TELEMETRY', 'update_share is measured from segment.slots{"user/%s"}.ops; the healthy segment has no slot ops '
                       'for %s' % (name, no_ops), {'users': len(users), 'users_without_slot_ops': len(no_ops)})
    by_kind = all((sl[u].get('ops_by_kind') or {}).get('update') is not None for u in users)
    has_req = all(u in V['services'] for u in users)
    if not by_kind and not has_req:
        raise _Refusal('TELEMETRY', 'update_share needs segment.slots{"user/%s"}.ops_by_kind.update (I1 1.5) or the executions of each '
                       'user (segment.services[user].requests); missing for %s' % (name, sorted(u for u in users if u not in V['services'])),
                       {'users': len(users), 'users_without_requests': sum(1 for u in users if u not in V['services'])})
    O = sum(sl[u]['ops'] for u in users)
    if by_kind:
        per = {u: sl[u]['ops_by_kind']['update'] for u in users}
        basis = 'ops_by_kind'
    else:
        per = {u: V['services'][u]['requests'] for u in users}
        basis = 'executions'
    N = sum(per.values())
    X = sum(V['services'][u]['requests'] for u in users) if has_req else N
    nums = {'updates' if by_kind else 'executions': N, 'slot_ops': O, 'users': len(users)}
    if O <= 0 or N <= 0:
        raise _Refusal('MECHANISM', 'update_share of %s cannot be measured: %d %s over %d slot ops in the healthy segment (no update '
                       'reaches the contention row)' % (name, N, 'updates' if by_kind else 'executions', O), nums)
    W_s = V['w_ms'] / 1000.0
    s = sum(2 * int(math.ceil(per[u] / V['duration_s'] * W_s)) + 2 for u in users)
    s_ops = int(math.ceil(s * O / float(N)))
    lo = max(0.0, N - s) / float(O + s_ops)
    hi = (N + s) / float(max(1, O - s_ops))
    nums.update(edge_skew_executions=s, update_share_point=round(N / float(O), 6), update_share_lo=round(lo, 6),
                update_share_hi=round(hi, 6))
    if lo > 1.0:
        raise _Refusal('MECHANISM', 'the measured op mix of %s is not this mechanism: %d executions exceed %d slot ops (update_share '
                       '>= %.4f > 1, edge skew %d); every execution issues at least one op' % (name, N, O, lo, s), nums)
    if lo <= 0.0:
        raise _Refusal('MECHANISM', 'update_share of %s is not resolvable: the edge skew %d is not below the %d %s'
                       % (name, s, N, basis), nums)
    ref = None
    diag = []
    if V['source'] == 'worldgen':
        ref = WORLDGEN_OP_LIST.count('update') / float(len(WORLDGEN_OP_LIST))
        inside = lo <= ref <= hi
        if not inside and not by_kind:
            nums['worldgen_op_list_share'] = ref
            raise _Refusal('MECHANISM', 'the measured op mix of %s (update_share in [%.4f, %.4f], %d executions / %d slot ops) excludes '
                           'the world op list %s share %.4f (generator.go:1716-1760): the measurement does not describe this world'
                           % (name, lo, hi, N, O, list(WORLDGEN_OP_LIST), ref), nums)
        diag.append('worldgen op list share %.4f %s the measured interval' % (ref, 'inside' if inside else 'OUTSIDE'))
    if by_kind and has_req:
        diag.append('updates per request %.4f (U %d / requests %d)' % (N / float(X), N, X))
    errs = sum(V['services'][u]['errors'] for u in users) if has_req else 0
    src = ('U / O, U = sum_u slots[u/%s].ops_by_kind.update %d' % (name, N)) if by_kind else \
          ('1 update/execution x X / O, X = sum_u services[u].requests %d' % N)
    return {'value': round(min(1.0, lo), 6), 'ci': [round(min(1.0, lo), 6), round(min(1.0, hi), 6)], 'point': round(N / float(O), 6),
            'basis': basis, 'updates_or_executions': N, 'executions': X, 'slot_ops': O, 'user_errors': errs,
            'edge_skew_executions': s, 'worldgen_op_list_share': ref, 'diagnostics': diag,
            'per_user': {u: {basis: per[u], 'slot_ops': sl[u]['ops']} for u in sorted(users)},
            'formula': 'update_share = %s, O = sum_u slots[u/%s].ops %d; lower end of [(N - s)/(O + s O/N), (N + s)/(O - s O/N)], '
                       's = sum_u (2 ceil(r_u W) + 2) = %d%s' % (src, name, O, s, ('; diagnostics: ' + '; '.join(diag)) if diag else '')}


# ------------------------------------------------------------------ the lock-wait bucket (histogram resolution)

def _lock_bucket(V, name, users):
    """The bucket bound the lock-wait share is counted at, and the healthy counts above it.

    A waiting update lasts >= Tl > 250 ms, so it is counted ABOVE a bucket bound b* exactly (no interpolation) when 0.25 <= b* <
    Tl / 1000. b* = iface.metrics.lock_wait_bound_s(bounds) (I10 1.5): the first slot-histogram bound >= 0.25 s (DefBuckets:
    0.25 itself; a planned log layout: its first bound >= 0.25, e.g. 0.25033). The share above b* is resolvable only when b* < 1.0 s (some Tl in (250, 1000) ms lies above it); otherwise the lock
    wait is not separable from a healthy op at this resolution and F04 refuses (TELEMETRY). Healthy ops above b* are the baseline
    p0 of E2 (and bound the healthy refusals of E1 when the slot timeouts series is absent)."""
    sl = V['slot'].get(name) or {}
    no_hist = sorted(u for u in users if (sl.get(u) or {}).get('bounds') is None)
    if no_hist:
        raise _Refusal('TELEMETRY', 'the lock-wait share needs the slot latency histogram with its bounds (segment.slots{"user/%s"}.'
                       'latency + histogram_bounds_s); missing for %s' % (name, no_hist), {'users_without_slot_histogram': len(no_hist)})
    layouts = sorted({tuple(sl[u]['bounds']) for u in users})
    if len(layouts) != 1:
        raise _Refusal('TELEMETRY', 'the users of %s report %d different slot histogram layouts: the lock-wait share cannot be pooled'
                       % (name, len(layouts)), {'layouts': len(layouts)})
    bounds = list(layouts[0])
    counts = [sum(sl[u]['counts'][i] for u in users) for i in range(len(bounds) + 1)]
    from v2.iface import metrics as i10
    above = [b for b in bounds if b >= LOCK_WAIT_S - 1e-12]
    nums = {'lock_wait_threshold_s': LOCK_WAIT_S, 'bucket_bounds': len(bounds),
            'first_bound_at_or_above_threshold_s': above[0] if above else None}
    b = i10.lock_wait_bound_s(bounds)          # I10 1.5 reference: the first planned bound >= 0.25 s, None if not in [0.25, 1.0)
    if b is None:
        raise _Refusal('TELEMETRY', 'the slot histogram of %s has no bucket bound in [0.25, 1.0) s (bounds %s): a lock wait of Tl in '
                       '(250, 1000) ms is not separable from a healthy op at this resolution' % (name, bounds), nums)
    i = bounds.index(b)
    n_hist = sum(counts)
    k_above = sum(counts[i + 1:])
    exact = abs(b - LOCK_WAIT_S) < 1e-9
    return {'bound_s': b, 'exact_i10_bound': exact, 'bucket_below_s': [bounds[i - 1] if i else 0.0, b],
            'bucket_above_s': [b, bounds[i + 1] if i + 1 < len(bounds) else None], 'bounds_s': bounds, 'counts': counts,
            'n_observations': n_hist, 'healthy_above': k_above, 'tl_min_ms': int(math.floor(b * 1000 + 1e-9)) + 1,
            'resolution': 'the lock-wait share is the count above the bucket bound %g s (%s): exact for every wait >= Tl > %g s, no '
                          'interpolation; a healthy op above %g s is indistinguishable from a wait and enters the baseline p0'
                          % (b, 'the I10 le=0.25 bound' if exact else 'the planned layout has no 0.25 bound: its first bound above '
                             'it = the I10 1.5 slot_lock_wait_fraction threshold metrics.lock_wait_bound_s', b, b)}


# ------------------------------------------------------------------ the request graph

def _graph(V, users):
    """children, the request-path set and the nodes on a path to a user; refuses a cyclic sync graph."""
    kids = {}
    for p, c in V['sync']:
        kids.setdefault(p, []).append(c)
    entries = sorted({V['fd']} | set(V['targeted']))
    reach, todo = set(entries), list(entries)
    while todo:
        for c in kids.get(todo.pop(), ()):
            if c not in reach:
                reach.add(c)
                todo.append(c)
    memo, onstack = {}, set()

    def to_user(n):
        if n not in memo:
            if n in onstack:
                raise _Refusal('TOPOLOGY', 'the sync call graph has a cycle through %s' % n,
                               {'cycle_nodes': len(onstack) + 1, 'required_cycles': 0, 'sync_edges': len(V['sync'])})
            onstack.add(n)
            r = n in users
            for c in kids.get(n, ()):
                r = to_user(c) or r
            onstack.discard(n)
            memo[n] = r
        return memo[n]
    anc = sorted(n for n in reach if to_user(n))
    return kids, entries, reach, set(anc)


def _multiplicity(V, kids, entries, users):
    """Per user u: the attempts per healthy attempt under the lock, over the request paths that reach it.

    DBLV-001 (downstream.go:313-399): an edge e retries a failed call r_e times, never inside a retry subtree, so along a path the
    attempts at u are 1 + sum_e r_e. A user fails before its downstream calls (server.go:364-377), so a path through another user
    of the same datastore carries no traffic under the lock (multiplicity 0). The routing weights of the paths are not measured,
    so the result is the interval [m_lo, m_hi] over the paths."""
    order, seen = [], set()

    def visit(n):
        if n not in seen:
            seen.add(n)
            for c in kids.get(n, ()):
                visit(c)
            order.append(n)
    for e in entries:
        visit(e)
    order.reverse()
    mn, mx, thru = {e: 0 for e in entries}, {e: 0 for e in entries}, {}
    for n in order:
        for c in kids.get(n, ()):
            thru[c] = thru.get(c, False) or thru.get(n, False) or n in users
            if n in users or n not in mn:
                continue
            r = V['edge'][(n, c)]['retries']
            mn[c] = min(mn.get(c, 10 ** 9), mn[n] + r)
            mx[c] = max(mx.get(c, -1), mx[n] + r)
    out = {}
    for u in sorted(users):
        clean = u in mn
        out[u] = {'m_lo': 0 if (thru.get(u) or not clean) else 1 + mn[u], 'm_hi': (1 + mx[u]) if clean else 0,
                  'behind_another_user': bool(thru.get(u))}
    return out


# ------------------------------------------------------------------ the lock_timeout_ms window

def _window(V, name, users, share, bucket, eps):
    """The admissible lock_timeout_ms interval and the recommended value for datastore `name`.

    Latency under the lock is affine in Tl (a x Tl + b ms). W is the upper bound of the highest non-empty healthy front-door bucket.
    Every request-path service's healthy latency is nested inside a front-door request, so W bounds each of them. A user fails at
    its datastore step, before any downstream call (server.go:364-377): F(u) = W + Tl. An ancestor n retries a failed child c r_nc
    times (DBLV-001):
      dF(n) = max_c (dF(c) + r_nc (backoff (1 + jitter) + hop + W + dG(c))),   dG(n) = max_c dG(c),   dF(u) = dG(u) = Tl,
      F(n) = W + dF(n).
    Hard bounds:
      (H1) override bounds and resolution: max(250, 1000 b*) < Tl < 1000 (b* = the lock-wait bucket bound, _lock_bucket);
      (H2) deadline: on every edge p -> u into a user, W + Tl + hop < timeout_ms(p -> u) (I1 edges[].timeout_ms): the caller
           receives the 500, not its own deadline (overrides.go:48-51);
      (H3) pool: per user replica, waiting updates ~ Poisson(A_u Tl) with A_u = update_share_hi x (upper (1 - eps) Poisson bound of
           the measured slot ops of u) / duration x m_hi(u) / replicas(u); P(N >= pool) <= eps.
    Recommendation: the largest Tl meeting H1-H3 that exposes no more upstream edges (p -> n, n a non-user ancestor) to a client
    deadline than the least possible (the 500 stays attributable along the request path); [Tl, Tl + eps_slot] (eps_slot = the
    slowest healthy slot op) is then kept inside one bucket when the layout allows it."""
    kids, entries, reach, anc = _graph(V, users)
    W = V['w_ms']
    bo = EDGE_BACKOFF_MS * (1 + BACKOFF_JITTER)
    D = {}

    def dfg(n):
        if n not in D:
            if n in users:
                D[n] = ([(1, 0.0)], [(1, 0.0)])
            else:
                f, g = [], []
                for c in kids.get(n, ()):
                    if c in anc:
                        r = V['edge'][(n, c)]['retries']
                        fc, gc = dfg(c)
                        f += [(a1 + r * a2, b1 + r * (bo + HOP_MS + W + b2)) for a1, b1 in fc for a2, b2 in gc]
                        g += gc
                D[n] = (_prune(f), _prune(g))
        return D[n]

    def max_safe(p, c):               # the largest integer Tl with W + a Tl + b + hop < timeout(p -> c) for every candidate of c
        t = V['edge'][(p, c)]['timeout_ms']
        return min(int(math.ceil((t - HOP_MS - W - b) / float(a))) - 1 for a, b in dfg(c)[0])
    hard, soft = [], []
    for p, c in V['sync']:
        if p in reach and c in anc:
            (hard if c in users else soft).append({'edge': '%s->%s' % (p, c), 'timeout_ms': V['edge'][(p, c)]['timeout_ms'],
                                                   'tl_max_safe_ms': max_safe(p, c)})
    lo = max(OVERRIDE_LO_MS + 1, LOCK_WAIT_THRESHOLD_MS + 1, bucket['tl_min_ms'])
    bounds = {'override_hi_ms': OVERRIDE_HI_MS - 1}
    if hard:
        h = min(hard, key=lambda x: (x['tl_max_safe_ms'], x['edge']))
        bounds['deadline_ms'], bounds['deadline_edge'] = h['tl_max_safe_ms'], h['edge']
    m_star = _bisect(lambda m: (1.0 - _poisson_cdf(POOL_SIZE - 1, m)) - eps, 0.0, 10.0 * POOL_SIZE)
    mult = _multiplicity(V, kids, entries, users)
    sl = V['slot'][name]
    pool = []
    for u in sorted(users):
        ops_hi = _poisson_upper(sl[u]['ops'], eps) / V['duration_s']
        a_u = share['ci'][1] * ops_hi * mult[u]['m_hi'] / max(1, V['svc'][u]['replicas'])
        pool.append({'user': u, 'update_attempts_per_s_per_replica_hi': round(a_u, 6), 'm_hi': mult[u]['m_hi'],
                     'tl_max_ms': int(m_star / a_u * 1000) if a_u > 0 else 10 ** 9})
    bounds['pool_ms'] = min(p['tl_max_ms'] for p in pool)
    hi = min(v for k, v in bounds.items() if k.endswith('_ms'))
    binding = min((k for k in bounds if k.endswith('_ms')), key=lambda k: (bounds[k], k))
    res = {'feasible_ms': [lo, hi], 'bounds': bounds, 'binding': binding, 'lo_basis': 'max(override 250, lock-wait 250, bucket '
           'bound %g s) + 1 ms' % bucket['bound_s'], 'hard_edges': sorted(hard, key=lambda x: x['edge']),
           'soft_edges': sorted(soft, key=lambda x: x['edge']), 'pool': pool, 'pool_m_star': round(m_star, 6), 'multiplicity': mult,
           'healthy_latency_bound_ms': W, 'request_path_nodes': sorted(anc), 'entries': entries,
           '_chain': lambda tl: max([W + a * tl + b for n in anc for a, b in dfg(n)[0]]),
           'rule': 'max Tl in (%d, %d) meeting H1-H3 with the minimum number of upstream deadline exposures (one-bucket snapped)'
                   % (OVERRIDE_LO_MS, OVERRIDE_HI_MS)}
    if hi < lo:
        cls = 'CAPACITY' if binding == 'pool_ms' else 'MECHANISM'
        raise _Refusal(cls, 'no lock_timeout_ms in (%d, %d) meets the hard bounds for %s: the window is [%d, %d] ms, the binding bound %s '
                       'is %d ms%s' % (OVERRIDE_LO_MS, OVERRIDE_HI_MS, name, lo, hi, binding, hi,
                                       ' (%s)' % bounds['deadline_edge'] if binding == 'deadline_ms' else ''),
                       dict({'lo_ms': lo, 'hi_ms': hi, 'healthy_latency_bound_ms': W}, **{k: v for k, v in bounds.items() if k.endswith('_ms')}))
    rec = min([hi] + [s['tl_max_safe_ms'] for s in soft if s['tl_max_safe_ms'] >= lo])
    eps_ms = (_max_bound_s(bucket['bounds_s'], bucket['counts']) or 0.0) * 1000.0
    bnds = [int(round(x * 1000)) for x in bucket['bounds_s']]
    up = next((x for x in bnds if x >= rec), None)
    snapped, note = rec, 'inside one bucket'
    if up is not None and rec + eps_ms > up:
        cand, low = int(math.floor(up - eps_ms)), max([x for x in bnds if x < rec] or [0])
        if cand > low and cand >= lo:
            snapped, note = cand, 'snapped below the %d ms bucket bound by eps %.0f ms' % (up, eps_ms)
        else:
            note = 'straddles the %d ms bucket bound (bucket narrower than eps %.0f ms); kept' % (up, eps_ms)
    res.update(recommended_ms=snapped, bucket=note, eps_ms=eps_ms,
               soft_edges_exposed_minimum=sorted(s['edge'] for s in soft if s['tl_max_safe_ms'] < lo))
    return res


# ------------------------------------------------------------------ derived mechanism parameters (M-4)

def _expected(V, name, users, share, win, tl_ms):
    """expected_slot_op_rate_ratio and expected_error_fraction of datastore `name` at lock_timeout_ms tl_ms (inside the window).

    Lock hold model: the hold covers onset + effect window + one scrape gap, and onset >= Tl + gap (timing rule), so every update
    issued inside the judged window waits its full Tl while the row is held and is refused with 55P03 (backend.go). Tl inside the
    window guarantees the wait ends at Tl (H3: the pool is not the queue; an update that waits for a connection still meets the
    held row, so a pool overflow can only add latency) and that the caller receives the 500 (H2).

      expected_error_fraction = (share of user executions that issue an update: min(1, update_share_lo x O / X) with
                              ops_by_kind, else 1) x P(refused | issued in window = 1): every execution that issues its
                              update answers non-2xx while the lock is in force. The healthy user error share (measured) is the
                              baseline the compiler subtracts.
      expected_slot_op_rate_ratio = sum_u O_u m_u / sum_u O_u, m_u in [m_lo(u), m_hi(u)] (_multiplicity): every attempt still runs
                              its query and its update and both are counted whatever their result; open-loop arrivals keep the
                              healthy attempt rate, retries multiply it. The value is the LOWER end (descriptive; the measured
                              op mix enters through the per-user weights O_u); it is >= 1 unless a user lies behind another user."""
    sl = V['slot'][name]
    O = {u: sl[u]['ops'] for u in users}
    tot = float(sum(O.values()))
    mult = win['multiplicity']
    lo = sum(O[u] * mult[u]['m_lo'] for u in users) / tot
    hi = sum(O[u] * mult[u]['m_hi'] for u in users) / tot
    p_err = share['user_errors'] / float(share['executions'])
    if share['basis'] == 'ops_by_kind':      # the share of executions that issue an update (pessimistic: the update_share lower end)
        upe = min(1.0, share['value'] * share['slot_ops'] / float(share['executions']))
        upe_src = 'min(1, update_share_lo %.6f x O %d / executions %d)' % (share['value'], share['slot_ops'], share['executions'])
    else:
        upe, upe_src = 1.0, '1 (one update per execution, backend.go:208; executions measured directly)'
    ratio = {'value': round(lo, 6), 'ci': [round(lo, 6), round(hi, 6)],
             'formula': 'sum_u O_u m_u / sum_u O_u over %s (O_u = measured slot ops %s; m_u = 1 + sum r_e along the request paths '
                        '(DBLV-001, I1 edges[].retries), interval %s); lock_timeout_ms %d inside the window [%d, %d] keeps the pool off '
                        'the queue' % (sorted(users), {u: O[u] for u in sorted(users)},
                                       {u: [mult[u]['m_lo'], mult[u]['m_hi']] for u in sorted(users)}, tl_ms, win['feasible_ms'][0],
                                       win['feasible_ms'][1])}
    err = {'value': round(upe, 6), 'healthy_user_error_share': round(p_err, 6), 'executions_with_update': round(upe, 6),
           'formula': 'share of user executions that issue an update (%s = %.6f) x P(55P03 | update issued in the judged window) = 1: '
                      'lock_timeout_ms %d < the hold remaining at every issue time (onset >= Tl + gap, hold = onset + window + gap), '
                      'H2 / H3 met; healthy user error share %.6f is the baseline' % (upe_src, upe, tl_ms, p_err)}
    return ratio, err


# ------------------------------------------------------------------ the checks (sample sufficiency under the policy)

def _checks(V, name, users, pol, tl_ms, share, bucket):
    """The effect (E1-E3) and recovery (R1-R3) checks for datastore `name`, with their sample sufficiency under the policy.

    Every check is a one-sided exact binomial test of a window proportion against the healthy baseline (_sufficiency), at
    alpha_check = family_wise.alpha / m (m = CHECK_COUNT, this family's checks; sufficient at every Holm step). Nominal mechanism
    effects (the minimum effect is the policy entry: value x nominal for relative_to_baseline, or the absolute value):
      E1 refused share of update attempts: nominal 1 - p0, p0 = healthy refusals (slot timeouts series; else bounded by the healthy
         ops above b*, since a refusal lasts >= Tl > b*) / healthy updates (update_share x slot ops);
      E2 slot ops above the lock-wait bound b*: nominal update_share (1 - p0);
      E3 namespace non-2xx: nominal f_ns = update_share x (lower Poisson bound of the slot ops) / namespace requests (a lower bound:
         ancestors and retries that answer non-2xx with them are not counted).
    R1-R3 mirror E1-E3 after the drain bound; H0 'recovered', H1 'not recovered (>= healthy + the same minimum effect)'."""
    if pol['given'] and pol['missing']:     # I2 1.4 POLICY: a given policy that is invalid or lacks an entry F04 requires
        raise _Refusal('POLICY', 'the science policy %s cannot govern the F04 checks of %s: %s'
                       % ((pol['ref'] or {}).get('id', '<invalid>'), name, '; '.join(pol['missing'])),
                       {'policy_valid': pol['present'], 'missing_entries': len(pol['missing']),
                        'required_entries': len(METRIC_OF)})
    sl = V['slot'][name]
    O = sum(sl[u]['ops'] for u in users)
    U = int(math.floor(share['value'] * O))
    defs = [
        ('1', 'the share of contention-row update attempts refused with 55P03 rises above the healthy share',
         'H0: refused share <= the healthy share (no lock in force); H1: refused share >= healthy + the minimum effect',
         'a held row lock on the datastore refuses the updates of every user at Tl: the fault is in force'),
        ('2', 'the share of slot ops above the lock-wait bucket bound %g s rises' % bucket['bound_s'],
         'H0: share above the bound <= the healthy share; H1: share >= healthy + the minimum effect',
         'updates wait for the held row: lock waiting, as distinct from refusals by another cause (E1 alone)'),
        ('3', 'the namespace non-2xx share rises by at least the request-path share of the held datastore',
         'H0: namespace non-2xx share <= the healthy share; H1: share >= healthy + the minimum effect',
         'the refusals propagate as HTTP 500 along the request path: the fault is visible in the world'),
    ]
    has_to = all(sl[u]['timeouts'] is not None for u in users)
    k_to = sum(sl[u]['timeouts'] for u in users) if has_to else None
    k1 = k_to if k_to is not None else min(bucket['healthy_above'], U)
    stats = {'1': (k1, U, share['value'] * O), '2': (bucket['healthy_above'], bucket['n_observations'], bucket['n_observations']),
             '3': (V['ns_errors'], V['ns_requests'], V['ns_requests'])}
    ctl = {'holm_m': CHECK_COUNT, 'policy': pol['ref'], 'e1_baseline': 'slot timeouts series' if has_to else
           'bounded by the healthy ops above the lock-wait bound (no slot timeouts series)'}
    checks, missing = [], list(pol['missing'])
    if pol['present']:
        alpha_check = pol['alpha_fw'] / CHECK_COUNT
        f_ns = _poisson_lower(O, pol['alpha_fw']) * share['value'] / max(1, V['ns_requests'])
        nominal = {'1': 1 - k1 / float(max(1, U)), '2': share['value'] * (1 - stats['2'][0] / float(max(1, stats['2'][1]))), '3': f_ns}
        ctl.update(alpha_check=alpha_check, power=pol['power'], f_ns=round(f_ns, 6))
    for cid, direction, hyp, meaning in defs:
        metric = METRIC_OF[cid]
        base = {'metric': metric, 'statistic': 'one-sided exact binomial (Clopper-Pearson baseline bound at alpha_check/2, test at '
                                               'alpha_check/2)', 'baseline': {'k': stats[cid][0], 'n': stats[cid][1]}}
        e = pol['me'].get(metric) if pol['present'] else None
        if e is None:
            why = [m for m in missing if metric in m] or missing
            base.update(mde=None, nominal=None, window_s_required=None, sufficiency='POLICY_MISSING: %s' % '; '.join(why))
        else:
            k_b, n_b, count_b = stats[cid]
            if n_b < 1 or count_b < 1:
                raise _Refusal('STATISTICAL_POWER', 'F04-E%s of %s has no healthy observations (n %d)' % (cid, name, n_b),
                               {'check': 'F04-E' + cid, 'baseline_n': n_b})
            rate_lo = _poisson_lower(int(count_b), pol['alpha_fw']) / V['duration_s'] * (n_b / float(count_b))
            if e['form'] == 'relative_to_baseline':
                delta, rule = e['value'] * nominal[cid], '%g x nominal %.6g' % (e['value'], nominal[cid])
            elif e['unit'] == 'per_s':
                delta, rule = e['value'] / rate_lo, 'absolute %g per_s / update rate lo %.6g' % (e['value'], rate_lo)
            else:
                delta, rule = e['value'], 'absolute %g' % e['value']
            n_cap = max(1, int(rate_lo * (HOLD_MS_MAX / 1000.0 - tl_ms / 1000.0 - 2 * V['max_gap_s'])))
            try:
                suff = _sufficiency(k_b, n_b, delta, alpha_check, pol['power'], n_cap)
            except _Refusal as r:
                r.numbers.update({'check': 'F04-E' + cid, 'datastore': name})
                raise
            base.update(alpha_check=alpha_check, mde=round(delta, 6), mde_rule=rule, nominal=round(nominal[cid], 6),
                        rate_lo_per_s=round(rate_lo, 6), window_s_required=round(suff['n_required'] / rate_lo, 3), sufficiency=suff)
        checks.append(dict(base, id='F04-E' + cid, role='effect', direction='increase', h0_h1=hyp, effect_direction=direction,
                           meaning=meaning, type_i='declaring the F04 effect when no lock was in force (false acceptance)',
                           type_ii='at the MDE, a valid episode not recognised by this check (<= 1 - power)'))
        checks.append(dict(base, id='F04-R' + cid, role='recovery', direction='decrease',
                           h0_h1='H0: recovered (the healthy process of E%s); H1: not recovered (>= healthy + the same MDE)' % cid,
                           effect_direction='back to the healthy share after the drain bound',
                           meaning='the lock is released and its consequence is gone; NOT_RECOVERED otherwise',
                           type_i='a recovered episode judged NOT_RECOVERED (false rejection)',
                           type_ii='at the MDE, a lock still in force for the minimum effect of the window judged recovered'))
    done = [c for c in checks if c['window_s_required'] is not None]
    ctl['sufficiency'] = 'DERIVED' if len(done) == len(checks) else ('PARTIAL' if done else 'POLICY_MISSING')
    return checks, ctl


def _derive_datastore(V, name, pol, eps, use_planned=True):
    users = sorted(u for u in V['pg'][name] if (u, name) in V['ds_edges'])
    kids, entries, reach, _ = _graph(V, set(users))
    excluded = [{'service': u, 'reason': 'has the %s slot but no datastore edge to it' % name} for u in V['pg'][name] if u not in users]
    excluded += [{'service': u, 'reason': 'operates on %s but is on no request path from %s' % (name, entries)} for u in users if u not in reach]
    users = [u for u in users if u in reach]
    if not users:
        raise _Refusal('TOPOLOGY', 'PostgreSQL datastore %s has no user on a request path (slot users %s; %d request-path services)'
                       % (name, V['pg'][name], len(reach)), {'slot_users': len(V['pg'][name]), 'request_path_users': 0,
                                                             'request_path_services': len(reach)})
    if use_planned and name in V['planned_conflicts']:
        a, b = V['planned_conflicts'][name]
        raise _Refusal('MECHANISM', 'the planned lock_timeout_ms of %s is not one value: world-overrides %d, profile datastores[] %d'
                       % (name, a, b), {'overrides_ms': a, 'profile_ms': b})
    share = _op_mix(V, name, set(users))
    bucket = _lock_bucket(V, name, set(users))
    win = _window(V, name, set(users), share, bucket, eps)
    planned = V['planned'].get(name) if use_planned else None
    lo, hi = win['feasible_ms']
    if planned is not None and not lo <= planned <= hi:
        win.pop('_chain')
        raise _Refusal('MECHANISM', 'the planned lock_timeout_ms %d for %s (%s) lies outside the admissible [%d, %d] ms (binding %s; '
                       'bounds %s); the planner can set lock_timeout_ms %d (inside (%d, %d) and the window)'
                       % (planned, name, V['planned_source'][name], lo, hi, win['binding'],
                          {k: v for k, v in win['bounds'].items() if k.endswith('_ms')}, win['recommended_ms'], OVERRIDE_LO_MS, OVERRIDE_HI_MS),
                       {'planned_ms': planned, 'lo_ms': lo, 'hi_ms': hi, 'recommended_ms': win['recommended_ms']},
                       extra={'window': win, 'planned_outside': True})
    value = planned if planned is not None else win['recommended_ms']
    ratio, err = _expected(V, name, set(users), share, win, value)
    checks, ctl = _checks(V, name, set(users), pol, value, share, bucket)
    g = V['max_gap_s']
    req = [c['window_s_required'] for c in checks if c['role'] == 'effect' and c['window_s_required'] is not None]
    window_s = max([2 * g] + req)
    onset_s = value / 1000.0 + g
    hold_ms = int(math.ceil((onset_s + window_s + g) * 1000))
    chain_s = win.pop('_chain')(value) / 1000.0
    lockq_s = POOL_SIZE * sum(max(1, V['svc'][u]['replicas']) for u in users) * (win['eps_ms'] or V['w_ms']) / 1000.0
    full = ctl['sufficiency'] == 'DERIVED'
    timing = {'max_scrape_gap_s': g, 'onset_offset_s': round(onset_s, 3), 'effect_window_s': round(window_s, 3), 'hold_ms': hold_ms,
              'hold_basis': 'SUFFICIENCY' if full else 'LOWER_BOUND (sufficiency %s: scrape coverage%s only)'
                            % (ctl['sufficiency'], ' and the derived checks' if req else ''),
              'self_expiry_s': round(hold_ms / 1000.0 + IDLE_SLACK_S, 3), 'inflight_drain_s': round(chain_s, 3),
              'lock_queue_drain_s': round(lockq_s, 3), 'recovery_offset_s': round(chain_s + lockq_s + g, 3),
              'recovery_window_s': round(window_s, 3),
              'rule': 'onset = Tl + max gap (the first refusal at Tl, seen at the next scrape); effect window = max(2 x max gap '
                      '[>= 2 scrape instants], n_required / rate_lo of E1-E3); hold = onset + window + max gap; recovery offset = '
                      'longest in-flight chain at Tl + lock-queue drain (pool x user replicas x eps) + max gap; recovery window = '
                      'effect window (symmetric sufficiency)'}
    if not HOLD_MS_MIN <= hold_ms <= HOLD_MS_MAX:
        raise _Refusal('STATISTICAL_POWER', 'the effect window needed for power %s at the minimum effect needs hold_ms %d, outside '
                       'the actuator bound [%d, %d]' % (pol['power'], hold_ms, HOLD_MS_MIN, HOLD_MS_MAX),
                       {'hold_ms': hold_ms, 'effect_window_s': round(window_s, 3), 'lock_timeout_ms': value})
    return {'datastore': name, 'users': users, 'excluded': excluded, 'lock_timeout_ms': value,
            'lock_timeout_planned': planned is not None,
            'lock_timeout_source': ('%s (validated against the admissible window)' % V['planned_source'][name]) if planned is not None
            else 'RECOMMENDED: the world must be planned with world-overrides lock_timeouts %s=%d (without it the wait is unbounded)'
            % (name, value), 'update_share': share, 'lock_bucket': {k: v for k, v in bucket.items() if k != 'counts'},
            'lock_timeout': win, 'expected_slot_op_rate_ratio': ratio, 'expected_error_fraction': err, 'checks': checks,
            'error_control': ctl, 'timing': timing}


def derive(world_profile, measurement=None, overrides=None, policy=None, datastore=None):
    """Pure: the F04 derivation for one world -> (view, policy view, {datastore: derivation}, {datastore: refusal}). Raises
    _Refusal when the world as a whole cannot support F04. A datastore refused only because its planned lock_timeout_ms lies outside
    the window is re-derived at the recommended value, and the result is attached as `replanned` (a planning recommendation)."""
    pol = _policy(policy)
    eps = SAFETY['pool_overflow_eps']
    V = _view(world_profile, measurement, overrides)
    if 'metrics' not in V['telemetry']:
        raise _Refusal('TELEMETRY', 'the world exports no metrics (telemetry %s): the lock signals are Prometheus series' % V['telemetry'],
                       {'telemetry_signals': len(V['telemetry'])})
    if not V['pg']:
        raise _Refusal('TOPOLOGY', 'the world has no PostgreSQL datastore slot (datastore technologies %s)' % V['kinds'],
                       {'postgres_datastores': 0, 'datastore_technologies': len(V['kinds'])})
    if datastore and datastore not in V['pg']:
        raise _Refusal('TOPOLOGY', '%s is not a PostgreSQL datastore slot of the world (%s)' % (datastore, sorted(V['pg'])),
                       {'postgres_datastores': len(V['pg'])})
    per, refused = {}, {}
    for n in ([datastore] if datastore else sorted(V['pg'])):
        try:
            per[n] = _derive_datastore(V, n, pol, eps)
        except _Refusal as r:
            rec = dict(r.record(), users=V['pg'][n])
            if r.extra.get('planned_outside'):
                w = r.extra['window']
                rec['window'] = {'lo_ms': w['feasible_ms'][0], 'hi_ms': w['feasible_ms'][1], 'binding': w['binding'],
                                 'recommended_ms': w['recommended_ms']}
                try:
                    d = _derive_datastore(V, n, pol, eps, use_planned=False)
                    rec['replanned'] = {'status': 'REQUIREMENTS', 'lock_timeout_ms': d['lock_timeout_ms'],
                                        'hold_ms': d['timing']['hold_ms'], 'sufficiency': d['error_control']['sufficiency']}
                except _Refusal as r2:
                    rec['replanned'] = {'status': 'REFUSED', 'class': r2.cls, 'reason': r2.reason, 'numbers': r2.numbers}
                rec['numbers']['replanned_ok'] = rec['replanned']['status'] == 'REQUIREMENTS'
            refused[n] = rec
    return V, pol, per, refused


def _combined_refusal(refused):
    """One quantified refusal from the per-datastore refusals (the most fundamental class first)."""
    cls = min((r['class'] for r in refused.values()), key=REFUSAL_ORDER.index)
    nums = {'postgres_datastores': len(refused)}
    for n, r in sorted(refused.items()):
        for k, v in sorted(r['numbers'].items()):
            if v is None or isinstance(v, (str, bool, int, float)):
                nums['%s.%s' % (n, k)] = v
    return cls, '; '.join('%s: %s %s' % (n, r['class'], r['reason']) for n, r in sorted(refused.items())), nums


def _bound_key(name, many):
    return 'lock_timeout_ms' if not many else 'lock_timeout_ms.%s' % ''.join(c if c.isalnum() else '_' for c in name.lower())


ERROR_CONTROL = {
    'effect': 'Intersection-union: the F04 effect is declared only when E1, E2 and E3 each reject at alpha_check. '
              'Pr(declare the effect | no lock in force, under the binomial count model) <= alpha_check.',
    'recovery': "R1-R3 enter the episode Holm family (with A's other checks whose positive finding rejects an episode) at "
                'family_wise.alpha. Pr(>= 1 false NOT_RECOVERED among them | all recovered nulls true) <= family_wise.alpha for one '
                'episode, under the stated count model. Holm holds under any dependence between the checks.',
    'not_claimed': 'This does not mean every valid F04 episode has a 5 % false-rejection probability. A valid episode can also be '
                   'REJECTed when an effect check misses (Type II, <= 1 - power per check at the MDE, so <= the sum jointly), or by '
                   'checks outside this family. The binomial model treats operations as independent: overdispersion '
                   '(autocorrelated ops) is covered only once A applies the measured dispersion D (n_eff = n / D).',
    'sufficiency': 'n_required per check is the smallest grid n with exact power >= the policy power at the MDE. It is computed at '
                   'alpha_check = family_wise.alpha / m, so it is sufficient at every Holm step. The exact-test power is a sawtooth '
                   'in n: the evaluator recomputes the critical count at the observed n.',
}
INFEASIBLE_WHEN = [
    'TOPOLOGY: no PostgreSQL datastore slot, or none with a user on a request path (counts given)',
    'TELEMETRY: no measurement, a measurement of another world, no bounded healthy front-door latency, no metrics, no slot ops / '
    'user requests (update_share), no slot histogram, or no slot-histogram bound in [0.25, 1.0) s (lock wait unresolvable)',
    'POLICY: a given science policy is invalid or lacks minimum_effect.F04.<metric> (the entries are named)',
    'MECHANISM: no update measured, the measured op mix is not this mechanism (fallback only: update_share > 1, or excludes the '
    'worldgen op list), no lock_timeout_ms '
    'in (250, 1000) meets the deadline bound, or the planned lock_timeout_ms lies outside the window (with the recommended value)',
    'CAPACITY: the pgx pool bound leaves no lock_timeout_ms above the lower bound',
    'STATISTICAL_POWER: the baseline cannot resolve the MDE (p0 + delta <= p0_hi), or the hold needed for power exceeds 300000 ms',
]
INCONCLUSIVE_WHEN = [
    'the observed update attempts / slot ops / namespace requests in a judged window are below n_required of E1-E3 or R1-R3',
    'a scrape gap larger than the planned max gap leaves fewer than 2 scrape instants in a judged window',
    'actuator Inspect is not Absent by self_expiry_s (that is a safety HALT, not a scientific verdict)',
]
V1_REFERENCE = {'record': 'C12 Q01 v2 (ddf3e512) / C13 Q01 v3 (b0a354d3) F04 rows: slot op-rate ratio decrease AND namespace non-2xx '
                          'delta; the recovery ratio and delta',
                'status': 'COMPARATIVE LABEL ONLY: never governing, never a floor, fallback, ceiling or veto. Physically unreachable '
                          'under a bounded lock (own-arrival ratio >= 1 in 77/77 targets, F04-V2-CONTRACT-CANDIDATE section 3)'}


class F04Adapter(FamilyAdapter):
    code, family, actuator = 'F04', 'DB_LOCK_CONTENTION', 'F-PG-LOCK-CONTENTION'
    refusal = None
    target_kind = 'postgres'
    remediation = {'action': 'none', 'execute': False, 'reason': 'NOT_SUPPORTED'}
    holds = HOLDS

    # The fo_case V1-template path has nothing to bind for F04: no V1 slot template and no Q01 record. That is an executor gap,
    # not an F04 refusal. The V2 path is requirements() -> A's derived contract -> B's executor config (lock_timeouts) ->
    # authorization (the hold).
    EXECUTOR_GAP = (NO_Q01 + '; F04 has no V1 slot template and no Q01 record to bind. Its V2 plan is requirements(world_profile, '
                    'measurement, overrides, policy=) (I2) -> the derived contract (A) -> executor-config lock_timeouts (B) -> '
                    'authorization, where the hold %s applies' % HOLDS[0]['id'])

    def module(self):
        raise core.Refused('%s (%s): EXECUTOR: %s' % (self.code, self.actuator, self.EXECUTOR_GAP))

    def build(self, *a, **kw):
        raise core.Refused('%s (%s): EXECUTOR: %s' % (self.code, self.actuator, self.EXECUTOR_GAP))

    # ------------------------------------------------------------------ internal detail record (not an interface)

    def detail(self, world_profile, measurement=None, overrides=None, *, policy=None, datastore=None):
        """The full F04 derivation for one world (stamped; INTERNAL helper, referenced by sha256 from the I2 notes). The interface
        is requirements() and its I2 measures[]; the provisional measures() format of round 1 is retired."""
        try:
            V, pol, per, refused = derive(world_profile, measurement, overrides, policy, datastore)
        except _Refusal as r:
            return common.stamp({'schema': DETAIL_SCHEMA, 'measures_id': MEASURES_ID, 'family': self.code, 'status': 'REFUSED',
                                 'refusal': r.record(), 'datastores': {}, 'refused_datastores': {}, 'selected': None})
        sel = min(per, key=lambda n: (per[n]['timing']['hold_ms'], n)) if per else None
        refusal = None
        if not sel:
            cls, reason, nums = _combined_refusal(refused)
            refusal = {'class': cls, 'reason': reason, 'numbers': nums}
        rec = {'schema': DETAIL_SCHEMA, 'measures_id': MEASURES_ID, 'family': self.code,
               'world': {'world_id': V['id'], 'sha256': world_profile['content_sha256']}, 'measurement': V['measurement_ref'],
               'sealed_at': V['sealed_at'], 'segment_start': V['seg_start'], 'status': 'REQUIREMENTS' if sel else 'REFUSED', 'refusal': refusal,
               'policy': {'ref': pol['ref'], 'alpha_fw': pol['alpha_fw'], 'power': pol['power'], 'missing': pol['missing'],
                          'minimum_effect': sorted(pol['me'])},
               'safety': {k: {'value': v, 'source': SAFETY_SOURCES[k]} for k, v in sorted(SAFETY.items())},
               'mechanism_sources': SOURCES, 'datastores': per, 'refused_datastores': refused, 'selected': sel,
               'selection_rule': 'the admissible datastore with the shortest hold (most power per second of disruption), then name; '
                                 'outcome-blind (pre-injection inputs only)',
               'executor_override': {'lock_timeouts': [{'datastore': sel, 'lock_timeout_ms': per[sel]['lock_timeout_ms']}]} if sel else None,
               'error_control': ERROR_CONTROL, 'infeasible_when': INFEASIBLE_WHEN, 'inconclusive_when': INCONCLUSIVE_WHEN,
               'v1_reference': V1_REFERENCE}
        return common.stamp(rec)

    # ------------------------------------------------------------------ I2 (the interface)

    def requirements(self, world_profile, measurement=None, overrides=None, *, policy=None, datastore=None):
        """I2 fault-requirements.v1 (rev 1.2) for one world (pure, deterministic; base i2_record / i2_refusal). REQUIREMENTS names
        the eligible targets, signals, measures[] (E1-E3, R1-R3), safety_screens[], contract_bounds{lock_timeout_ms}, the dated
        mechanism params (lock_timeout_ms, update_share, expected_slot_op_rate_ratio, expected_error_fraction, lock_wait_bound_s,
        hold_ms, lock_rows) and the derivation formulas. Otherwise REFUSED with a class and numbers; when only the planned
        lock_timeout_ms is outside the window, the refusal carries contract_bounds and the recommended value for the planner. The
        hold is listed with enforced_at AUTHORIZATION and as an AUTHORIZATION safety screen; it never refuses here."""
        D = self.detail(world_profile, measurement, overrides, policy=policy, datastore=datastore)
        users = {s['name'] for s in world_profile['services'] for sl in s['datastore_slots'] if sl['technology'] == PG_TECH}
        eligible, excluded = [], []
        for n, d in sorted(D['datastores'].items()):
            eligible += [{'service': u, 'slot': n, 'kind': 'postgres'} for u in d['users']]
            excluded += d['excluded']
        for n, r in sorted(D['refused_datastores'].items()):
            excluded += [{'service': u, 'reason': 'user of %s: %s %s' % (n, r['class'], r['reason'])} for u in r['users']]
        excluded += [{'service': s['name'], 'reason': 'no PostgreSQL datastore slot'} for s in world_profile['services'] if s['name'] not in users]
        tele = set((world_profile.get('telemetry') or {}).get('required') or []) | set((world_profile.get('telemetry') or {}).get('optional') or [])
        inputs = [{'schema': world_profile['schema'], 'sha256': world_profile['content_sha256']}]
        if measurement is not None and D.get('measurement'):
            inputs.append({'schema': D['measurement']['schema'], 'sha256': D['measurement']['sha256']})
        if (D.get('policy') or {}).get('ref'):
            inputs.append({'schema': D['policy']['ref']['schema'], 'sha256': D['policy']['ref']['sha256']})
        common_fields = {
            'requires': {'workload_kinds': ['statefulset', 'deployment'], 'rbac': ['create pods/exec', 'create pods/portforward'],
                         'technology': [PG_TECH]},
            'signals': [{'metric': m, 'role': r, 'direction': d, 'series': s, 'notes': n} for m, r, d, s, n in SIGNALS],
            'observable_signals': ['metrics', 'traces'] if 'traces' in tele else ['metrics'],
            'quiescence': {'queue': False, 'datastore': True, 'rules': None},
            'safety_screens': self._screens(),
            'notes': ['detail %s sha256 %s (families/f04.py F04Adapter.detail, internal)' % (MEASURES_ID, D['content_sha256']),
                      'quiescence: the datastore lock queue drained (actuator Inspect = Absent; no slot op above the lock-wait bound '
                      'after the recovery offset); no queue quiescence',
                      'the slot_* series sum every user slot bound to the held datastore (the held row blocks all of them); '
                      'slot_lock_timeout_rate counts op=update label timeout',
                      'telemetry: datastore_ops_total and datastore_duration_seconds_bucket must be exported (arena telemetry/metrics.go)'],
        }
        if D['status'] != 'REQUIREMENTS':
            r = D['refusal']
            extra = {}
            wins = {n: x['window'] for n, x in sorted(D['refused_datastores'].items()) if x.get('window')}
            if wins:
                extra['contract_bounds'] = {
                    _bound_key(n, len(wins) > 1): {'lo': w['lo_ms'], 'hi': w['hi_ms'], 'unit': 'ms', 'class': BOUND_CLASS[w['binding']],
                                                   'detail': 'PLANNING: %s lock_timeout_ms must lie in [%d, %d] ms (binding %s); '
                                                             'recommended %d; at it the world is %s'
                                                             % (n, w['lo_ms'], w['hi_ms'], w['binding'], w['recommended_ms'],
                                                                self._replanned(D['refused_datastores'][n]))}
                    for n, w in wins.items()}
                common_fields['notes'] = common_fields['notes'] + [
                    'planning recommendation: world-overrides lock_timeouts %s=%d (window [%d, %d] ms; %s)'
                    % (n, w['recommended_ms'], w['lo_ms'], w['hi_ms'], self._replanned(D['refused_datastores'][n])) for n, w in wins.items()]
            return self.i2_refusal(world_profile, r['class'], r['reason'], dict(r['numbers']),
                                   target_eligibility={'rule': ELIGIBILITY_RULE, 'eligible': [], 'excluded': excluded},
                                   mechanism={'description': r['reason'], 'moves': dict(MOVES), 'params': {}},
                                   derivation={'method': 'families/f04.py derive (refused)', 'inputs': inputs, 'formula': r['reason']},
                                   **dict(common_fields, **extra))
        sel = D['selected']
        d = D['datastores'][sel]
        params = self._params(D, d)
        measures = self._measures(d)
        tl = d['lock_timeout']
        bounds = {'lock_timeout_ms': {'lo': tl['feasible_ms'][0], 'hi': tl['feasible_ms'][1], 'unit': 'ms', 'class': BOUND_CLASS[tl['binding']],
                                      'detail': '%s lock_timeout_ms window [%d, %d] ms: H1 %s; H2 deadline %s; H3 pool %s ms; binding %s; '
                                                'recommended %d' % (sel, tl['feasible_ms'][0], tl['feasible_ms'][1], tl['lo_basis'],
                                                                    tl['bounds'].get('deadline_ms'), tl['bounds']['pool_ms'],
                                                                    tl['binding'], tl['recommended_ms'])}}
        formula = '; '.join([
            'update_share: ' + d['update_share']['formula'],
            'lock_wait_bound_s: ' + d['lock_bucket']['resolution'],
            'lock_timeout_ms window: ' + tl['rule'] + ' -> [%d, %d], value %d (%s)' % (tl['feasible_ms'][0], tl['feasible_ms'][1],
                                                                                       d['lock_timeout_ms'], d['lock_timeout_source']),
            'expected_slot_op_rate_ratio: ' + d['expected_slot_op_rate_ratio']['formula'],
            'expected_error_fraction: ' + d['expected_error_fraction']['formula'],
            'measures: E1 nominal 1 - p0; E2 nominal update_share (1 - p0); E3 nominal update_share x slot ops / namespace requests; '
            'MDE = policy minimum_effect.F04.<metric> (value x nominal, or absolute); alpha_check = family_wise.alpha / %d' % CHECK_COUNT,
            'hold_ms: ' + d['timing']['rule']])
        common_fields['notes'] = common_fields['notes'] + [
            'selected datastore %s of admissible %s; effect sufficiency %s%s' % (
                sel, sorted(D['datastores']), d['error_control']['sufficiency'],
                '' if not D['policy']['missing'] else ' (missing policy entries: %s)' % '; '.join(D['policy']['missing']))]
        return self.i2_record(
            world_profile,
            target_eligibility={'rule': ELIGIBILITY_RULE, 'eligible': eligible, 'excluded': excluded},
            mechanism={'description': 'a held row lock (SELECT .. FOR UPDATE, hold_ms) on the contention row of the target PostgreSQL '
                                      'datastore; every user update waits lock_timeout_ms and is refused with 55P03 (label timeout, '
                                      'HTTP 500); callers retry (DBLV-001); the session self-expires at hold + 2 s',
                       'moves': dict(MOVES), 'params': params},
            measures=measures, contract_bounds=bounds,
            derivation={'method': 'families/f04.py derive: measured op mix, lock-wait bucket, lock_timeout window H1-H3, lock hold '
                                  'model, exact binomial sufficiency under the I3 policy', 'inputs': inputs, 'formula': formula},
            **common_fields)

    @staticmethod
    def _replanned(r):
        p = r.get('replanned') or {}
        if p.get('status') == 'REQUIREMENTS':
            return 'REQUIREMENTS (hold_ms %d, sufficiency %s)' % (p['hold_ms'], p['sufficiency'])
        return 'still REFUSED %s (%s)' % (p.get('class'), p.get('reason'))

    @staticmethod
    def _screens():
        return [{'id': 'F04-S-LOCKTIMEOUT', 'class': 'SAFETY_CEILING', 'enforced_at': 'PLANNING',
                 'description': 'lock_timeout_ms strictly inside the world-overrides bounds (250, 1000) ms and inside the derived window '
                                '(contract_bounds.lock_timeout_ms)', 'ref': SOURCES['override_bounds_ms']},
                {'id': 'F04-S-POOL', 'class': 'ADMISSION', 'enforced_at': 'ADMISSION',
                 'description': 'per user replica, P(waiting updates >= the pgx pool %d) <= %g at lock_timeout_ms (H3)'
                                % (POOL_SIZE, SAFETY['pool_overflow_eps']), 'ref': SOURCES['pool_size']},
                {'id': 'F04-S-SELF-EXPIRY', 'class': 'QUIESCENCE', 'enforced_at': 'RUNTIME',
                 'description': 'actuator Inspect = Absent by hold_ms + 2 s (PostgreSQL idle_in_transaction_session_timeout); '
                                'otherwise a safety HALT', 'ref': SOURCES['self_expiry']},
                {'id': 'F04-S-EFFECT-STANDARD', 'class': 'AUTHORIZATION', 'enforced_at': 'LIVE_GATE',
                 'description': 'the F04 effect standard must be adopted by the operator before any F04 authorization',
                 'ref': HOLD_RECORD}]

    @staticmethod
    def _params(D, d):
        """Dated mechanism parameters: {value, provenance, source, at (+ evidence_id, ci, n, unit)}. MEASURED / derived values are
        dated at the stage seal (established once the pre-injection segment was sealed); a planned value at the segment start (it
        was set when the world was planned, before it was deployed and measured)."""
        ev, seal, start = D['measurement']['segment'], D['sealed_at'], D['segment_start']
        sh, tl, b = d['update_share'], d['lock_timeout'], d['lock_bucket']
        r, e = d['expected_slot_op_rate_ratio'], d['expected_error_fraction']
        planned = d['lock_timeout_planned']
        return {
            'lock_timeout_ms': {'value': d['lock_timeout_ms'], 'unit': 'ms', 'provenance': 'DECLARED' if planned else 'ESTIMATE',
                                'at': start if planned else seal, 'evidence_id': ev,
                                'source': '%s; admissible [%d, %d] ms (H1 %s, H2 deadline %s, H3 pool %s, binding %s); recommended %d'
                                          % (d['lock_timeout_source'], tl['feasible_ms'][0], tl['feasible_ms'][1], tl['lo_basis'],
                                             tl['bounds'].get('deadline_ms'), tl['bounds']['pool_ms'], tl['binding'], tl['recommended_ms'])},
            'update_share': {'value': sh['value'], 'unit': 'fraction', 'provenance': 'MEASURED', 'at': seal, 'evidence_id': ev,
                             'ci': list(sh['ci']), 'n': sh['slot_ops'], 'source': 'measured op mix: ' + sh['formula']},
            'expected_slot_op_rate_ratio': {'value': r['value'], 'unit': 'ratio', 'provenance': 'ESTIMATE', 'at': seal, 'evidence_id': ev,
                                            'ci': list(r['ci']), 'source': 'derived (descriptive, no minimum effect): ' + r['formula']},
            'expected_error_fraction': {'value': e['value'], 'unit': 'fraction', 'provenance': 'ESTIMATE', 'at': seal, 'evidence_id': ev,
                                        'source': 'derived from the lock hold model: ' + e['formula']},
            'lock_wait_bound_s': {'value': b['bound_s'], 'unit': 's', 'provenance': 'MEASURED', 'at': seal, 'evidence_id': ev,
                                  'source': 'slot histogram layout %s: %s' % (b['bounds_s'], b['resolution'])},
            'hold_ms': {'value': d['timing']['hold_ms'], 'provenance': 'ESTIMATE', 'unit': 'ms', 'at': seal, 'evidence_id': ev,
                        'source': '%s; basis %s (A recomputes it with the measured dispersion)' % (d['timing']['rule'], d['timing']['hold_basis'])},
            'lock_rows': {'value': LOCK_ROWS, 'provenance': 'DECLARED', 'at': start,
                          'source': SOURCES['hold_ms'] + '; row 1 is the contention row (mechanism property of the actuator)'},
        }

    @staticmethod
    def _measures(d):
        """I2 rev 1.2 measures[]: one entry per check (E1-E3 effect, R1-R3 recovery). params are definition parameters only (the
        compiler derives thresholds itself); the family's sufficiency numbers are in the derivation and the detail record."""
        b = d['lock_bucket']['bound_s']
        tl = d['lock_timeout_ms']
        defs = {'1': ('slot_lock_timeout_rate', 'slot', 'contention-row update attempts refused with SQLSTATE 55P03 '
                      '(datastore_ops_total{op="update"} label timeout) as a share of the update attempts (update_share x slot ops), '
                      'summed over the users %s of %s' % (d['users'], d['datastore'])),
                '2': ('slot_lock_wait_fraction', 'slot', 'share of datastore_duration_seconds observations of the users %s of %s above '
                      'the bucket bound %g s (a wait of lock_timeout_ms %d ms lands above it exactly)' % (d['users'], d['datastore'], b, tl)),
                '3': ('ns_non2xx_ratio_delta', 'namespace', 'namespace non-2xx share (window) - (baseline): the 500 of the refused '
                      'updates propagated up the request path')}
        out = []
        for c in d['checks']:
            cid = c['id'][-1]
            metric, series, text = defs[cid]
            params = {'series': series, 'lock_timeout_ms': tl, 'check_family_size': CHECK_COUNT}
            if cid in ('1', '2'):
                params['lock_wait_bound_s'] = b
            if cid == '1':
                params['op'] = 'update'
            if c['role'] == 'effect':
                out.append({'id': c['id'], 'role': 'effect', 'metric': metric, 'direction': 'increase', 'window': 'effect',
                            'definition': '%s. %s. Meaning: %s' % (text, c['h0_h1'], c['meaning']), 'params': params})
            else:
                out.append({'id': c['id'], 'role': 'recovery', 'metric': metric, 'direction': 'decrease', 'window': 'recovery',
                            'definition': '%s, after the recovery offset. %s' % (text, c['h0_h1']), 'params': params})
        return out
