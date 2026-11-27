"""F02 family adapter (families/f02.py, owned by family workstream C-F02): F-SERVICE-LATENCY / LATENCY_DEGRADATION.

Mechanism (arena/internal/fault/actuator/f2_latency.go; intervention/registry.go Request :510; server/server.go :456): a
SERVICE_LATENCY intervention in the target's arena-node process sets Decision.Delay = latency_ms (bounds [1, 30000]) on EVERY ordinary
business request (no selection: coverage 1). It is TargetNativeTTL: it removes itself at its deadline inside arena-node. Downstream
amplification (downstream/downstream.go :315-380): each sync call attempt carries the edge's per-attempt timeout_ms; an attempt that
times out is retried `retries` times, and a call made inside a retry subtree is never retried again (retrybudget DBLV-001). A delay
that keeps every attempt into the target under its timeout budget fires no timeout and no retry; a delay beyond it turns a latency
fault into an error / retry fault (the internal amplification behind the operator traffic hold).

requirements(world_profile, measurement=None, overrides=None, *, policy=None) -> I2 fault-requirements.v1 rev 1.2 (iface.fault): the
interface is `measures[]` (effect / recovery checks for A's compiler), `safety_screens[]`, `contract_bounds{}` and the dated
mechanism.params. derivation(...) is the internal, sha-stamped working (searches, rejected candidates, Holm statement); it is not an
interface. Both are pure and deterministic: no cluster, no process, no clock, no file read except the pinned rho table f02_mta1.derive
loads.

  policy               the I3 science-policy.v1 is REQUIRED: family_wise.alpha (episode Holm budget), power and
                       minimum_effect.F02.target_http_p95_delta_s. Absent, invalid or missing that entry: a quantified refusal of
                       class POLICY (iface 1.4) naming the entry. No default, no V1 value.
  target eligibility   a non-entry arena-node Deployment with an in-world sync_http caller and exactly one replica (fault/live resolver
                       soleReadyPod), its own I1 segment.services series, a measured rate >= ControlledFaultMinTargetRPS.
  timeout budget       for every sync edge u -> v on a path into the target: latency_ms x N(v) + v's worst healthy latency < the edge's
                       per-attempt timeout_ms, N(v) = calls into the target per request to v (sum over paths of the product of
                       ceil(ops_per_request)). An undeclared timeout_ms or ops_per_request on such an edge fails closed (MECHANISM);
                       only a worldgen world falls back to the generator's cited EdgeSpec values (TimeoutMs 1000, RetryCount 1, one
                       call per endpoint request).
  design effect        n_eff = n / inflation, inflation MEASURED only: the segment's design_effect (I1 1.1) or, when the series has
                       latency windows, max(1, Pearson dispersion) x integrated autocorrelation time of the per-window exceedance.
                       Unmeasured: TELEMETRY refusal (no i.i.d. or declared default).
  F02-E1 (effect)      latency_exceedance_fraction above a frozen bucket bound c: one-sided exact binomial H0 p <= 0.05 (target p95
                       <= c). c >= U0 + mde, U0 = the distribution-free upper confidence bound of the baseline p95 (a bucket bound),
                       mde from the policy entry. Both c and U0 are bucket bounds, so the decision involves no interpolation and no
                       resolution term. latency_ms = the smallest delay with power at the policy power inside durations.fault_s.
  F02-R1 (recovery)    latency_exceedance_fraction above c_r in [U0, c] after removal: one-sided exact binomial H0 p >= 0.05.
  F02-E2 / F02-R2      the per-service p95 delta (target_http_p95_delta_s) and the namespace p95 relative delta
                       (ns_http_p95_rel_delta), included ONLY where powerable. They are interpolated quantile statistics: their
                       resolution term is the FULL width of the bucket holding the baseline quantile plus the full width of the
                       bucket holding the shifted (or recovered) quantile, w_b + w_s (independent statistical review; never a
                       half-width).
  Type I               Holm over the included measures at family_wise.alpha; every check is designed at alpha / m (Holm step 1).
                       The baseline-bound non-coverage is spent at the same per-check level and stated beside the family.
  safety               refuse-only screens: F02-MTA-1 (B x A x stress < ceiling(internal); A from MEASURED on-regime evidence covering
                       latency_ms), the retry
                       worst case ((B + target rate x retries) x stress < ceiling), the timeout budget, the F02-MTA-1 L2 pre-injection
                       hook (ADMISSION; the executor hook is CAPABILITY_MISSING) and the runtime retry / non-2xx quiescence screens.
  remediation          catalogue v2: restart_workload is observe_only (a restart replaces the replicas-1 pod holding the intervention
                       -> TARGET_REPLACED -> INVALID); recovery is the intervention's own TTL removal.
  holds                the operator traffic-risk hold af6da589 is enforced at AUTHORIZATION only (AUTHORIZATION_REQUIRED at the
                       LIVE_GATE until the authorization names LIFT-F02-MTA-1.json, that record verifies and no void exists).
"""
import datetime
import math
import os
from statistics import NormalDist

from .. import common
from ..rules import f02_mta1, lift
from .base import FamilyAdapter, NO_Q01, OBSERVE_ONLY_REASON, core  # noqa: F401

PRODUCER = 'ops/factory/v2/families/f02.py'
ACTUATOR_BOUNDS_MS = (1, 30000)              # f2_latency.go Params latency_ms {Min: 1, Max: 30000}
MIN_TARGET_RPS = 1.0                         # arena/internal/factory/controlled_fault_load.go:48 ControlledFaultMinTargetRPS
WORLDGEN_EDGE = {                            # arena/internal/worldgen layered_dag.go:157 / generator.go:1017 EdgeSpec (cited source)
    'timeout_ms': (1000, 'worldgen layered_dag.go:157 / generator.go:1017 EdgeSpec TimeoutMs 1000 (per-attempt, downstream.go:341)'),
    'retries': (1, 'worldgen layered_dag.go:158 / generator.go:1018 EdgeSpec RetryCount 1 (downstream.go:315 attempts = retries + 1)'),
    'ops_per_request': (1.0, 'worldgen generator.go:1650-1683: each edge is appended once to Endpoints[0].Calls (one call per request)')}
HOLD_ID = 'F02-TRAFFIC-RISK-af6da589'
TARGET_TAG = 'segment.services.'             # I1 rev 1.2 per-service series
Q = 0.95                                     # the I10 metrics are p95 statistics (target_http_p95_delta_s, ns_http_p95_rel_delta)
MDE_METRIC, NS_METRIC, EXC_METRIC = 'target_http_p95_delta_s', 'ns_http_p95_rel_delta', 'latency_exceedance_fraction'
NOMINAL_Q = 'mechanism.nominal_effect.target_http_p95_delta_s'
BASELINE_P95_Q = ('target.p95', 'target.p95_s', 'baseline.target.p95')
COVERAGE_SRC = 'intervention/registry.go:510 Request: Decision.Delay = latency_ms on every request while SERVICE_LATENCY is active'
PIPELINE = ('TOPOLOGY', 'EXECUTOR', 'MECHANISM', 'TELEMETRY', 'POLICY', 'STATISTICAL_POWER', 'SAFETY_CEILING')  # per-target order (furthest wins)
L2_WINDOW_S = 105.0                          # f02_mta1 RULE l2 window [-120 s, -15 s]
MTA1_EVIDENCE_SCHEMA = 'odys.factory.v2.f02-mta1-evidence.v1'   # internal: the pinned V1 F02 E2 safety observations (not an I1 record)

# The 5 sealed V1 F02 E2 amplification observations (rules/f02_mta1.v1_evidence(), read-only over the sealed day9-live-roots
# stages; latency_ms from each sealed journal params). small_sparse only: they count for no other regime. SAFETY input only (the
# F02-MTA-1 amplification floor A); no science parameter is taken from them.
V1_AMPLIFICATION_EVIDENCE = (
    {'id': 'lr-case-p22', 'regime': 'small_sparse', 'amp': 1.0207100591715976, 'B': 13.520000000000001, 'latency_ms': 600, 'breaching_ticks': 0,
     'ledger_sha256': '912132a1638f5d54fb79e3e89ed35dec8fa6c6114ea62d1fee51586fa0190bcc', 'journal_sha256': 'f028b9b28e168655fc77ada1cc1c52d33555dab94687fc48b20ad0e274a660f5'},
    {'id': 'lr-case-p24', 'regime': 'small_sparse', 'amp': 1.8809182209469153, 'B': 27.880000000000003, 'latency_ms': 600, 'breaching_ticks': 0,
     'ledger_sha256': '125f2d4642d921450bc642261bb1877134127e0847e201e1a2a4b65b432cef01', 'journal_sha256': '4a9e5835a5ce744e42bbd1b1d6c06c8dc9ba2280d2831d5cd79260d05974dac1'},
    {'id': 'lr-d2-p10', 'regime': 'small_sparse', 'amp': 1.2468553459119498, 'B': 25.439999999999998, 'latency_ms': 600, 'breaching_ticks': 0,
     'ledger_sha256': 'f252ac668242a382c4c53411072b4c0069cac0609dbaf8162a4a0ca9dd478007', 'journal_sha256': 'd1a847c02256d543cc22ba344d85361853a995f020420f6ed0db8e79593c648d'},
    {'id': 'lr-d2-p51', 'regime': 'small_sparse', 'amp': 1.035063113604488, 'B': 28.52, 'latency_ms': 600, 'breaching_ticks': 0,
     'ledger_sha256': '4fd927b91e1ca68cf6fe0f59128af337e53a64086611831379c15362742dc675', 'journal_sha256': '5ebbb5f8efd1b2b1877416f8d54f26ce33af3633b9f7acf5c57755c982be14e2'},
    {'id': 'lr-d2-p58', 'regime': 'small_sparse', 'amp': 6.4289617486338795, 'B': 14.64, 'latency_ms': 600, 'breaching_ticks': 0,
     'ledger_sha256': '61f0ddc9f8348b32d1a9468b903ac15f737d8887c48387acec22178e6069b730', 'journal_sha256': '01227547f69880fe2d17949bcc99a64dd4cee1b340a4db95228c9863e9b59b46'},
)


def evidence_observation(e):
    """A pinned row -> the f02_mta1 observation shape derive() reads (amp MEASURED, regime, actuator) + latency_ms."""
    tag = '%s E2 (ledger %s, journal %s)' % (e['id'], e['ledger_sha256'][:8], e['journal_sha256'][:8])
    return {'id': e['id'], 'actuator': f02_mta1.ACTUATOR, 'regime': e['regime'], 'breaching_ticks': e['breaching_ticks'],
            'amp': {'value': e['amp'], 'provenance': 'MEASURED', 'source': 'fault-window max internal / B, ' + tag},
            'B': {'value': e['B'], 'provenance': 'MEASURED', 'source': 'median pre-injection internal_http_rps, ' + tag},
            'latency_ms': {'value': e['latency_ms'], 'provenance': 'MEASURED', 'source': 'journal params.latency_ms, ' + tag}}


def amplification_bundle(bundle_id, observations):
    """The stamped in-memory set of F02-MTA-1 safety observations (internal; I1 1.5 amplification-evidence.v1 is a different,
    per-edge record of measured ops_per_request / retries, read by _World.edge)."""
    return common.stamp({'schema': MTA1_EVIDENCE_SCHEMA, 'bundle_id': bundle_id, 'actuator': f02_mta1.ACTUATOR, 'observations': list(observations)})


V1_BUNDLE = amplification_bundle('F02-V1-E2-small_sparse', [evidence_observation(e) for e in V1_AMPLIFICATION_EVIDENCE])


# ---------------------------------------------------------------- exact binomial helpers (stdlib, deterministic)

def _pmf(n, p):
    if n <= 0:
        return [1.0]
    if p <= 0.0:
        return [1.0] + [0.0] * n
    if p >= 1.0:
        return [0.0] * n + [1.0]
    lp, lq, lg = math.log(p), math.log1p(-p), math.lgamma(n + 1)
    return [math.exp(lg - math.lgamma(k + 1) - math.lgamma(n - k + 1) + k * lp + (n - k) * lq) for k in range(n + 1)]


def crit_upper(n, p0, alpha):
    """Smallest k with P(X >= k | n, p0) <= alpha (n + 1 when none)."""
    pm, tail, k = _pmf(n, p0), 0.0, n + 1
    for i in range(n, -1, -1):
        if tail + pm[i] > alpha:
            break
        tail += pm[i]
        k = i
    return k


def crit_lower(n, p0, alpha):
    """Largest k with P(X <= k | n, p0) <= alpha (-1 when none)."""
    pm, cum, k = _pmf(n, p0), 0.0, -1
    for i in range(n + 1):
        if cum + pm[i] > alpha:
            break
        cum += pm[i]
        k = i
    return k


def sf(n, p, k):
    """P(X >= k | n, p)."""
    return 0.0 if k > n else (1.0 if k <= 0 else math.fsum(_pmf(n, p)[k:]))


def cdf(n, p, k):
    """P(X <= k | n, p)."""
    return 0.0 if k < 0 else (1.0 if k >= n else math.fsum(_pmf(n, p)[:k + 1]))


def wilson(x, n, alpha):
    """One-sided Wilson (lower, upper) bounds of a proportion x / n, each at level 1 - alpha."""
    if n <= 0:
        return 0.0, 1.0
    z = NormalDist().inv_cdf(1.0 - alpha)
    ph = min(1.0, max(0.0, x / n))
    c = ph + z * z / (2 * n)
    r = z * math.sqrt(ph * (1 - ph) / n + z * z / (4 * n * n))
    d = 1 + z * z / n
    return max(0.0, (c - r) / d), min(1.0, (c + r) / d)


def quantile_ucb_rank(n, q, alpha):
    """Smallest rank r with P(X_(r) >= xi_q) = P(Bin(n, q) <= r - 1) >= 1 - alpha (None when r > n)."""
    pm, cum = _pmf(n, q), 0.0
    for r in range(1, n + 1):
        cum += pm[r - 1]
        if cum >= 1.0 - alpha:
            return r
    return None


def _z(p):
    return NormalDist().inv_cdf(p)


def _Phi(x):
    return NormalDist().cdf(x)


def _num(value, provenance, source, **kw):
    r = {'value': value, 'provenance': provenance, 'source': source}
    r.update({k: v for k, v in kw.items() if v is not None})
    return r


def _pnum(x):
    """An I2 PNum (value, provenance, source + its optional keys only)."""
    return {k: v for k, v in x.items() if k in ('value', 'provenance', 'source', 'at', 'evidence_id', 'n', 'ci', 'unit')}


def _ts(s):
    return datetime.datetime.strptime(str(s)[:19], '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc).timestamp()


# ---------------------------------------------------------------- I3 policy (required; no default)

def resolve_policy(policy):
    """The F02 view of an I3 science-policy.v1: ({alpha, power, mde, ns_mde, ref}, None), or (None, (reason, numbers)) naming what is
    missing. alpha is family_wise.alpha (the episode Holm budget); the minimum effect is minimum_effect.F02.target_http_p95_delta_s."""
    from ..iface import derivation
    need = 'family_wise.alpha, power, minimum_effect.F02.%s' % MDE_METRIC
    if policy is None:
        return None, ('no I3 science-policy.v1 was given: the F02 design needs %s (no default and no V1 value is used)' % need,
                      {'policy_given': 0, 'missing_entries': need})
    why = derivation.validate_policy(policy)
    if why:
        return None, ('the science policy does not validate under I3: %s' % '; '.join(why[:3]),
                      {'policy_given': 1, 'policy_problems': len(why)})
    ref = {'schema': policy['schema'], 'sha256': policy['content_sha256'], 'policy_id': policy['policy_id'], 'status': policy['status']}
    per = (policy.get('minimum_effect') or {}).get('F02') or {}
    e = per.get(MDE_METRIC)
    if not e:
        return None, ('science policy %s has no entry minimum_effect.F02.%s: the F02 minimum effect of interest, hence '
                      'the cut, latency_ms and the windows, cannot be derived' % (policy['policy_id'], MDE_METRIC),
                      {'policy_given': 1, 'missing_entry': 'minimum_effect.F02.%s' % MDE_METRIC, 'policy_id': policy['policy_id'],
                       'f02_entries': len(per)})
    if e['direction'] != 'increase':
        return None, ('minimum_effect.F02.%s direction %s: the F02 mechanism raises the target p95' % (MDE_METRIC, e['direction']),
                      {'policy_given': 1, 'policy_id': policy['policy_id']})
    if e['form'] == 'absolute':
        kind = 'absolute'
    elif e.get('baseline_quantity') == NOMINAL_Q:
        kind = 'nominal'
    elif e.get('baseline_quantity') in BASELINE_P95_Q:
        kind = 'baseline_p95'
    else:
        return None, ('minimum_effect.F02.%s baseline_quantity %r is not one F02 can evaluate (%s or %s)'
                      % (MDE_METRIC, e.get('baseline_quantity'), NOMINAL_Q, ' / '.join(BASELINE_P95_Q)),
                      {'policy_given': 1, 'policy_id': policy['policy_id'], 'unsupported_baseline_quantity': str(e.get('baseline_quantity'))})
    ns = per.get(NS_METRIC)
    ns_mde = ns['value'] if ns and ns['form'] == 'absolute' else None
    ca = (policy.get('count_assurance') or {}).get('level')
    assure = ({'level': float(ca), 'source': 'policy count_assurance.level'} if isinstance(ca, (int, float)) else
              {'level': float(policy['power']), 'source': 'policy power (the policy carries no count_assurance entry)'})
    return {'alpha': float(policy['family_wise']['alpha']), 'power': float(policy['power']), 'assurance': assure,
            'mde': {'kind': kind, 'value': float(e['value']), 'entry': 'minimum_effect.F02.%s' % MDE_METRIC, 'declared_at': e['declared_at']},
            'ns_mde': ns_mde, 'ns_mde_missing': None if ns_mde is not None else 'minimum_effect.F02.%s (absolute ratio)' % NS_METRIC,
            'ref': ref}, None


def mde_s(pol, d_s, b95):
    """The minimum effect of interest on the target p95 (s) at delay d_s: absolute; value x the nominal effect (a pure shift of every
    request by d_s moves the p95 by exactly d_s: quantiles are translation-equivariant, coverage 1); or value x the baseline p95."""
    m = pol['mde']
    return m['value'] if m['kind'] == 'absolute' else m['value'] * (d_s if m['kind'] == 'nominal' else b95)


# ---------------------------------------------------------------- I1 access

class _Hist:
    """One measured latency histogram from an I1 le map (CUMULATIVE bucket counts, derive convention) and its bounds."""

    def __init__(self, le_map, bounds):
        m = {('+Inf' if str(k) in ('+Inf', 'Inf', 'inf') else float(k)): float(v) for k, v in le_map.items()}
        self.bounds = [float(b) for b in bounds]
        self.cum = [int(round(m.get(b, 0.0))) for b in self.bounds]
        self.n = int(round(m.get('+Inf', 0.0)))
        self.ok = all(a <= b for a, b in zip(self.cum, self.cum[1:] + [self.n])) and self.n > 0

    def above(self, b):
        return self.n - self.cum[self.bounds.index(b)] if b > 0 else self.n

    def bound_at_rank(self, r):
        for b, c in zip(self.bounds, self.cum):
            if c >= r:
                return b
        return None

    def p95_bucket(self):
        b = self.bound_at_rank(math.ceil(Q * self.n - 1e-9))
        if b is None:
            return None, None
        i = self.bounds.index(b)
        return (self.bounds[i - 1] if i else 0.0), b

    def max_observed(self):
        """Upper bound of the highest non-empty finite bucket (None: observations in +Inf)."""
        if self.cum and self.cum[-1] < self.n:
            return None
        for i, c in enumerate(self.cum):
            if c >= self.n:
                return self.bounds[i]
        return None

    def quantile(self, p):
        """Linear interpolation inside the bucket holding rank p x n (derive.quantile_from_buckets): (x, bucket lo, bucket hi) or None."""
        r, pb, pc = p * self.n, 0.0, 0
        for b, c in zip(self.bounds, self.cum):
            if c >= r - 1e-9:
                return (pb + (b - pb) * ((r - pc) / (c - pc) if c > pc else 1.0)), pb, b
            pb, pc = b, c
        return None

    def widest_bucket(self, lo, hi):
        """The widest bucket (pb, b] overlapping [lo, hi] (inf when the interval reaches past the last finite bound)."""
        if hi > self.bounds[-1]:
            return math.inf
        w, pb = 0.0, 0.0
        for b in self.bounds:
            if b > lo + 1e-12 and pb < hi - 1e-12:     # bucket (pb, b] overlaps [lo, hi] (touching at an end point is not overlap)
                w = max(w, b - pb)
            pb = b
        return w


class _World:
    """The I1 world-profile.v2 + world-measurement.v1 (+ world-overrides.v1) view F02 reads."""

    def __init__(self, wp, m, ov, edge_evidence=()):
        self.wp, self.m, self.ov = wp, m, ov or {}
        self.records = {r.get('content_sha256'): r for r in edge_evidence or ()}
        reps = {r['service']: r['replicas'] for r in self.ov.get('replicas') or []}
        self.services = {s['name']: dict(s, replicas=reps.get(s['name'], s['replicas'])) for s in wp['services']}
        self.sync = [e for e in wp['dependency_graph']['edges'] if e['kind'] == 'sync_http']
        self.world = wp['world']
        self.worldgen = self.world.get('source') == 'worldgen' and bool(self.world.get('generator'))
        self.regime = (self.world.get('generator') or {}).get('regime') if self.worldgen else None
        segs = (m or {}).get('segments') or []
        self.healthy = segs[0] if segs else None
        self.sealed_at = ((m or {}).get('stage') or {}).get('sealed_at')
        self.series = {}
        for svc, sr in sorted(((self.healthy or {}).get('services') or {}).items()):  # I1 rev 1.2 segment.services (never a suffix)
            x = dict(self.healthy, target={'requests': sr['requests'], 'errors': sr['errors']},
                     latency={'target': sr['latency']} if 'latency' in sr else {},
                     histogram_bounds_s={'target': sr['histogram_bounds_s']} if 'histogram_bounds_s' in sr else {},
                     latency_windows={'target': sr['latency_windows']} if sr.get('latency_windows') else {})
            self.series[svc] = x
        fd = wp['traffic_plan']['front_door']['service']
        if self.healthy is not None and fd not in self.series:
            self.series[fd] = self.healthy   # the main healthy segment's target is the front door

    @staticmethod
    def duration(seg):
        return _ts(seg['end']) - _ts(seg['start'])

    def hist(self, svc):
        s = self.series.get(svc)
        if not s or 'target' not in (s.get('latency') or {}) or 'target' not in (s.get('histogram_bounds_s') or {}):
            return None, s
        return _Hist(s['latency']['target'], s['histogram_bounds_s']['target']), s

    def ns_hist(self):
        h = self.healthy or {}
        if 'namespace' in (h.get('latency') or {}) and 'namespace' in (h.get('histogram_bounds_s') or {}):
            return _Hist(h['latency']['namespace'], h['histogram_bounds_s']['namespace'])
        return None

    def amp_record(self, e):
        """The I1 1.5 amplification-evidence.v1 record an edge's amplification_evidence ref names: (record, None), (None, None) when the
        edge names none, or (None, why) when the ref is not in hand, does not validate or is for another edge (fail closed)."""
        ref = e.get('amplification_evidence')
        if not ref:
            return None, None
        from ..iface import world as iw
        r = self.records.get(ref.get('sha256'))
        if r is None:
            return None, 'the record (sha256 %s) is not in hand' % str(ref.get('sha256'))[:12]
        why = iw.validate_amplification(r)
        if why:
            return None, 'the record does not validate: %s' % why[0]
        if (r['edge']['from'], r['edge']['to']) != (e['from'], e['to']):
            return None, 'the record is for edge %s -> %s' % (r['edge']['from'], r['edge']['to'])
        return r, None

    def edge(self, e, key):
        """(value, provenance, source) of an I1 sync-edge setting, or None. retries / ops_per_request: the larger of the profile value
        and the ci_hi of the measured amplification-evidence.v1 record the edge names (the pessimistic end); the cited worldgen EdgeSpec
        value only for a worldgen world without either."""
        rec = self.amp_record(e)[0] if key in ('retries', 'ops_per_request') else None
        if rec is not None:
            mv = rec['measured'][key]
            base = self.edge(dict(e, amplification_evidence=None), key)
            if base is None or mv['ci_hi'] >= base[0]:
                return mv['ci_hi'], 'MEASURED', 'amplification-evidence.v1 %s ci_hi (%s; evidence %s)' % (
                    key, rec['method'][:80], ','.join(rec['evidence_ids'][:3]))
            return base
        v = e.get(key)
        where = 'I1 dependency_graph.edges[%s -> %s].%s' % (e['from'], e['to'], key)
        if isinstance(v, dict) and isinstance(v.get('value'), (int, float)) and not isinstance(v.get('value'), bool):
            return v['value'], v.get('provenance', 'DECLARED'), '%s (%s)' % (where, v.get('source') or v.get('provenance'))
        if isinstance(v, (int, float)) and not isinstance(v, bool) and v > 0:
            return v, 'DECLARED', where + ' (the configured caller per-attempt timeout)'
        if self.worldgen:
            return WORLDGEN_EDGE[key][0], 'DECLARED', WORLDGEN_EDGE[key][1]
        return None


# ---------------------------------------------------------------- adapter

class F02Adapter(FamilyAdapter):
    code, family, actuator = 'F02', 'LATENCY_DEGRADATION', 'F-SERVICE-LATENCY'
    # The fo-case live driver (build / module) stays refused for F02 until a V2 contract binds it. The operator traffic hold is NOT
    # part of this refusal: it is a hold enforced at authorization (holds below).
    refusal = (NO_Q01 + '; the F02 fo-case live path additionally needs (a) a derived V2 contract compiled from the I2 measures[] '
               '(workstream A; no V1 Q01 record binds F02), (b) the F02-MTA-1 L2 pre-injection admission hook in the executor '
               '(admission CAPABILITY_MISSING), and (c) a pinned F02 template slot and authority; the traffic-risk hold af6da589 is '
               'enforced at authorization (holds), not here')
    remediation = {'action': 'restart_workload', 'execute': False, 'reason': OBSERVE_ONLY_REASON}
    catalogue = 'v2'
    restart_workload = True
    holds = ({'id': HOLD_ID, 'kind': 'operator_hold', 'record': lift.path_for(None, f02_mta1.LIFT_ID),
              'ref': 'FINAL-TARGET-140 af6da589 item 6 (AUTONOMY-AUDIT df78d0e8 :101; V2-APPROVAL-DECISION-1 A8): the F02 traffic-risk '
                     'hold, lifted only by LIFT-F02-MTA-1.json verified by rules/lift with no F02-MTA-1 void record'},)
    amplification_evidence = tuple(V1_BUNDLE['observations'])   # the F02-MTA-1 safety observations (regime-gated by the rule)
    edge_evidence = ()          # I1 1.5 amplification-evidence.v1 records in hand; an edge ref is resolved by content_sha256
    safety = None               # test seam: {'ceilings': ..., 'stress': ...} passed to f02_mta1.derive (it never raises a ceiling)
    lift_root = None            # test seams: the V2 approved root and the F02-MTA-1 void store (None: the real ones)
    void_store = None

    # ------------------------------------------------------------------ holds (AUTHORIZATION only)

    def hold_problems(self, a):
        """The base check (holds_lifted names LIFT-F02-MTA-1.json by path and sha256) plus the hold's own lift rule: the record
        must verify (rules/lift.verify) and no F02-MTA-1 void record may exist. Every problem is AUTHORIZATION_REQUIRED. Planning
        (requirements) never calls this."""
        why = super().hold_problems(a)
        _, lp = f02_mta1.adoption(self.lift_root)
        why += ['AUTHORIZATION_REQUIRED: %s hold %s: LIFT-%s does not verify: %s' % (self.code, HOLD_ID, f02_mta1.LIFT_ID, x) for x in lp]
        vs = f02_mta1.voids(self.void_store)
        if vs:
            why.append('AUTHORIZATION_REQUIRED: %s hold %s is re-imposed by %d F02-MTA-1 void record(s) %s' % (
                self.code, HOLD_ID, len(vs), [os.path.basename(v) for v in vs]))
        return why

    # ------------------------------------------------------------------ I2

    def requirements(self, world_profile, measurement=None, overrides=None, *, policy=None):
        d = self.derivation(world_profile, measurement, overrides, policy=policy)
        sel = d['selected_target']
        des = d['designs'].get(sel) if sel else None
        fields = {
            'requires': {'workload_kinds': ['deployment'], 'rbac': [], 'technology': [], 'runtime_control': True,
                         'rollout_strategy': 'single_replica_target'},
            'target_eligibility': {'rule': d['eligibility_rule'], 'eligible': [{'service': n, 'slot': None, 'kind': 'service'} for n in d['eligible']],
                                   'excluded': [{'service': x['service'], 'reason': '%s: %s' % (x['class'], x['reason'])} for x in d['excluded']]},
            'signals': SIGNALS,
            'observable_signals': ['metrics'],
            'mechanism': {'description': 'every target request delayed by latency_ms inside the target arena-node process (SERVICE_LATENCY '
                                         'intervention, TargetNativeTTL, coverage 1); the target latency distribution shifts by latency_ms; '
                                         'kept under every sync timeout budget so no caller attempt times out or retries',
                          'moves': {MDE_METRIC: 'increase', EXC_METRIC: 'increase'}, 'params': self._params(des, d)},
            'notes': ['the I2 interface is measures[] / safety_screens[] / contract_bounds{}; F02Adapter.derivation(...) sha256 %s is the '
                      'internal working (searches, rejected candidates, Holm statement), not an interface' % d['sha256'],
                      'science policy: %s' % (('%s %s sha256 %s' % (d['policy']['ref']['policy_id'], d['policy']['ref']['status'],
                                                                       d['policy']['ref']['sha256'])) if d['policy'] else 'NONE (refused)'),
                      'rule F02-MTA-1 %s (ops/factory/v2/rules/f02_mta1.py) is the safety authority of the amplification screen; its A, '
                      'stress and ceilings are SAFETY constants (V1_REFERENCE provenance), never science parameters' % f02_mta1.RULE_SHA256,
                      'traces are not needed by any F02 measure (metrics only)',
                      'the fo-case live driver stays refused for F02 (adapter.refusal) until a V2 contract binds it']}
        if des and des.get('measures'):
            fields['measures'] = des['measures']
            fields['safety_screens'] = _screens(des, d)
            fields['contract_bounds'] = _bounds(des, d, world_profile)
            fields['derivation'] = {'method': 'families/f02.py derivation: exact-binomial exceedance design on the measured target histogram '
                                              'under the I3 policy; timeout budget from the I1 sync edges; F02-MTA-1 safety screen',
                                    'inputs': [x for x in (d['world_profile'], d['measurement'],
                                                           {k: d['policy']['ref'][k] for k in ('schema', 'sha256')}) if x],
                                    'formula': 'latency_ms = min d s.t. c >= U0 + mde(d), power(E1 at alpha/m) >= power, d < timeout budget'}
        if d['refusal']:
            r = d['refusal']
            return self.i2_refusal(world_profile, r['class'], r['reason'], r['numbers'], **fields)
        return self.i2_record(world_profile, **fields)

    def derivation(self, world_profile, measurement=None, overrides=None, *, policy=None):
        """The full F02 working (pure; stamped sha256)."""
        W = _World(world_profile, measurement, overrides, self.edge_evidence)
        pol, pol_why = resolve_policy(policy)
        dur = world_profile.get('durations') or {}
        world_refusals, excluded, eligible, designs = [], [], [], {}
        cadence = None
        if measurement is None or W.healthy is None:
            world_refusals.append(('TELEMETRY', 'no I1 world-measurement with a pre-injection healthy segment: the target baseline '
                                   'latency, its rate and the world internal rate B cannot be measured',
                                   {'segments': len((measurement or {}).get('segments') or [])}))
        else:
            h = W.healthy
            iv = float(h['step_s'])
            g = max([iv] + [float(x) for x in h['scrape']['gaps_s']])
            ev, end = h['evidence_id'], h['end']
            cadence = {'interval_s': _num(iv, 'MEASURED', 'healthy segment step_s', evidence_id=ev, at=end),
                       'max_gap_s': _num(g, 'MEASURED', 'max observed scrape gap of the healthy segment (a window edge loses at most one)',
                                         evidence_id=ev, at=end),
                       'duration_s': _num(W.duration(h), 'MEASURED', 'healthy segment end - start', evidence_id=ev, at=end)}
        if pol_why:
            world_refusals.append(('POLICY', pol_why[0], pol_why[1]))   # iface 1.4 refusal class
        if not dur.get('fault_s') or not dur.get('recovery_timeout_s'):
            world_refusals.append(('EXECUTOR', 'the world profile declares no durations.fault_s / recovery_timeout_s bound',
                                   {'fault_s': dur.get('fault_s') or 0, 'recovery_timeout_s': dur.get('recovery_timeout_s') or 0}))
        callers = {}
        for e in W.sync:
            callers.setdefault(e['to'], []).append(e)
        safety_cache = {}
        for name in sorted(W.services):
            s = W.services[name]
            why = _topology(s, callers.get(name))
            if why:
                excluded.append({'service': name, 'class': 'TOPOLOGY', 'tag': why[0], 'reason': why[1], 'numbers': {'replicas': s['replicas']}})
                continue
            if world_refusals:
                continue
            dsg = self._design(W, name, cadence, dur, pol)
            designs[name] = dsg
            if dsg.get('refusal'):
                cls, reason, nums = dsg['refusal']
                excluded.append({'service': name, 'class': cls, 'reason': reason, 'numbers': nums})
                continue
            ms = dsg['latency_ms']['value']
            if ms not in safety_cache:
                safety_cache[ms] = self._safety(W, ms)
            sf_ = dict(safety_cache[ms])
            if sf_['ok']:
                sf_['retry'] = _retry_screen(W, name, callers[name], dsg, sf_)
                sf_['ok'] = sf_['retry']['ok']
                if not sf_['ok']:
                    sf_.update(reason=sf_['retry']['reason'], numbers=sf_['retry']['numbers'])
            dsg['safety'] = sf_
            if not sf_['ok']:
                excluded.append({'service': name, 'class': 'SAFETY_CEILING', 'reason': sf_['reason'], 'numbers': sf_['numbers']})
                continue
            eligible.append(name)

        refusal_list = list(world_refusals)
        if not eligible and not world_refusals:
            if not excluded:
                refusal_list.append(('TOPOLOGY', 'the world has no service', {'services': len(W.services)}))
            else:
                best = min(excluded, key=lambda x: (-PIPELINE.index(x['class']), x['service']))
                nums = dict(best.get('numbers') or {}, candidates=len(excluded), furthest_candidate=best['service'])
                for c in PIPELINE:
                    nums['excluded_%s' % c.lower()] = sum(1 for x in excluded if x['class'] == c)
                if best['class'] == 'TOPOLOGY':
                    tags = {}
                    for x in excluded:
                        tags[x['tag']] = tags.get(x['tag'], 0) + 1
                    nums.update({'topology_%s' % t: v for t, v in sorted(tags.items())})
                    nums['replica_counts_seen'] = ','.join(str(r) for r in sorted({W.services[x['service']]['replicas'] for x in excluded}))
                    reason = ('no service is an F02 target: %s (an F02 target is a non-entry Deployment with 1 replica and an in-world '
                              'sync_http caller)' % ', '.join('%d %s' % (v, t.replace('_', ' ')) for t, v in sorted(tags.items())))
                else:
                    reason = 'no eligible F02 target among %d candidates; the furthest, %s: %s' % (len(excluded), best['service'], best['reason'])
                refusal_list.append((best['class'], reason, nums))
        refusal = None
        if refusal_list:
            cls, reason, nums = refusal_list[0]
            refusal = {'class': cls, 'reason': reason,
                       'numbers': {k: v for k, v in sorted(nums.items()) if v is None or isinstance(v, (int, float, str, bool))}}
        sel = eligible[0] if eligible else None
        des = designs.get(sel) if sel else None
        doc = {'schema': 'odys.factory.v2.f02-derivation.v2', 'family': self.code, 'actuator': self.actuator,
               'world_profile': {'schema': world_profile['schema'], 'sha256': world_profile['content_sha256']},
               'measurement': ({'schema': measurement['schema'], 'sha256': measurement['content_sha256']} if measurement else None),
               'regime': W.regime, 'policy': pol, 'cadence': cadence, 'refusal': refusal,
               'refusals': [{'class': c, 'reason': r, 'numbers': n} for c, r, n in refusal_list],
               'eligibility_rule': ('a non-entry arena-node Deployment with >= 1 in-world sync_http caller, exactly 1 replica (resolver '
                                    'soleReadyPod), its own I1 segment.services series, measured rate >= %g req/s (ControlledFaultMinTargetRPS), '
                                    'every sync edge on a path into it declaring timeout_ms and ops_per_request, a measured design effect, a '
                                    'latency_ms with power under the I3 policy inside durations.fault_s and below the timeout budget, and the '
                                    'F02-MTA-1 and retry worst-case screens admitting it' % MIN_TARGET_RPS),
               'eligible': eligible, 'excluded': excluded, 'selected_target': sel, 'designs': designs,
               'measures': des['measures'] if des else [],
               'holm': ({'family': [x['id'] for x in des['measures']], 'm': len(des['measures']), 'alpha': pol['alpha'],
                         'design_alpha_per_check': des['a_check'], 'effect_power_per_check': des['effect_power'],
                         'controlled': 'Holm step-down over the m pre-registered checks of ONE episode: P(at least one false rejection '
                                       'among the checks whose H0 is true) <= family_wise.alpha under the stated binomial / normal models with '
                                       'the frozen measured design effect. It is not a claim that every valid fault episode has an alpha '
                                       'false-rejection probability; the baseline-bound non-coverage (one per-check level) is stated '
                                       'separately'} if des else None),
               'remediation': {'catalogue': 'arena.remediation-catalogue.v2', 'action': 'restart_workload', 'execute': False,
                               'reason': OBSERVE_ONLY_REASON},
               'holds': [h['id'] for h in self.holds],
               'v1_reference': {'target_http_p95_delta_s': _num(0.24, 'V1_REFERENCE', 'LR/approved/C12/Q01-V2-TOLERANCES.json F02 criterion '
                                                                '(absolute small-world constant)'),
                                'latency_ms': _num(600, 'V1_REFERENCE', 'C12 F02 authority rung (the 5 sealed V1 cases)'),
                                'note': 'labelled comparison only: never a floor, fallback, ceiling or veto'},
               'live_path': self.refusal}
        doc['sha256'] = common.sha256_obj(doc)
        return doc

    # ------------------------------------------------------------------ pieces

    @staticmethod
    def _params(des, d):
        """mechanism.params: every value dated (at <= the measurement seal) and MEASURED ones carry their evidence_id."""
        if not des or not des.get('measures'):
            return {}
        at = des['at']
        p = {'latency_ms': des['latency_ms'], 'coverage': _num(1.0, 'DECLARED', COVERAGE_SRC, at=at),
             'fault_duration_s': des['fault_duration_s'], 'effect_cut_s': des['effect_cut_s'], 'recovery_cut_s': des['recovery_cut_s'],
             'min_effect_s': des['min_effect_s'], 'baseline_p95_ucb_s': des['baseline_p95_ucb'],
             'target_rate_rps': des['baseline']['rate_rps'], 'design_effect': des['baseline']['design_effect'],
             'max_latency_ms': des['timeout_budget']['max_latency_ms'],
             'effect_window_s': _num(des['e1']['w'], 'ESTIMATE', 'DERIVED: F02-E1 window (sample sufficiency at the policy power)', at=at),
             'recovery_window_s': _num(des['r1']['wr'], 'ESTIMATE', 'DERIVED: F02-R1 window (sample sufficiency at the policy power)', at=at),
             'internal_b_rps': des['safety']['B']}
        return {k: _pnum(v) for k, v in p.items()}

    @staticmethod
    def _budget(W, name):
        """The largest integer latency_ms keeping every attempt on every sync edge into the target under its per-attempt timeout, or a
        quantified refusal. Fails closed on an undeclared timeout_ms / ops_per_request on any edge of a path into the target."""
        into, out_e = {}, {}
        for e in W.sync:
            into.setdefault(e['to'], []).append(e)
            out_e.setdefault(e['from'], []).append(e)
        reach, frontier = {name}, [name]
        while frontier:
            v = frontier.pop()
            for e in into.get(v, ()):
                if e['from'] not in reach:
                    reach.add(e['from'])
                    frontier.append(e['from'])
        on = sorted((e for e in W.sync if e['to'] in reach), key=lambda x: (x['from'], x['to']))
        tmo = {(e['from'], e['to']): W.edge(e, 'timeout_ms') for e in on}
        ops = {(e['from'], e['to']): W.edge(e, 'ops_per_request') for e in on}
        for e in on:
            _, why = W.amp_record(e)
            if why:
                return None, ('MECHANISM', 'sync edge %s -> %s on a path into %s names an amplification-evidence.v1 record, but %s: its '
                              'measured ops_per_request / retries cannot be used (fail closed)' % (e['from'], e['to'], name, why),
                              {'edge_from': e['from'], 'edge_to': e['to'], 'missing': 'amplification_evidence', 'sync_edges_on_paths': len(on)})
        no_t = [k for k in sorted(tmo) if tmo[k] is None]
        no_o = [k for k in sorted(ops) if ops[k] is None]
        memo = {}

        def calls(v, seen):
            """N(v): calls into the target per request to v (sum over sync paths of the product of ceil(ops_per_request))."""
            if v == name:
                return 1
            if v not in memo:
                memo[v] = sum(max(1, int(math.ceil(((ops[(e['from'], e['to'])] or (1,))[0]) - 1e-9))) * calls(e['to'], seen | {v})
                              for e in out_e.get(v, ()) if e['to'] in reach and e['to'] not in seen)
            return memo[v]
        cons = []
        for e in on:
            v, key = e['to'], (e['from'], e['to'])
            hv, _ = W.hist(v)
            if hv is None or not hv.ok:
                return None, ('TELEMETRY', '%s (on a path into %s) has no valid measured latency series (%s%s)' % (v, name, TARGET_TAG, v),
                              {'service': v})
            wmax = hv.max_observed()
            if wmax is None:
                return None, ('TELEMETRY', '%s worst healthy latency lies in the +Inf bucket: its timeout budget cannot be bounded' % v, {'service': v})
            if tmo[key] is None:
                continue
            kk = max(1, calls(v, frozenset()))
            cons.append({'from': e['from'], 'to': v, 'timeout_ms': tmo[key][0], 'timeout_provenance': tmo[key][1], 'timeout_source': tmo[key][2],
                         'callee_worst_s': wmax, 'target_calls': kk, 'ops_known': ops[key] is not None,
                         'max_latency_ms': int(math.ceil((tmo[key][0] - wmax * 1000.0) / kk - 1e-9)) - 1})
        declared = min((c['max_latency_ms'] for c in cons), default=None)
        if no_t or no_o:
            first = (no_t or no_o)[0]
            what = 'timeout_ms' if no_t else 'ops_per_request'
            return None, ('MECHANISM', 'sync edge %s -> %s on a path into %s declares no %s (%d of %d edges on those paths lack timeout_ms, %d '
                          'lack ops_per_request): the per-attempt timeout budget cannot be derived, so a delay could make callers time out '
                          'and retry (fail closed); the %d declared edges alone cap latency_ms at %s ms, an upper bound the undeclared '
                          'edge can only tighten' % (first[0], first[1], name, what, len(no_t), len(on), len(no_o), len(cons),
                                                     declared if declared is not None else 'no'),
                          {'edge_from': first[0], 'edge_to': first[1], 'missing': what, 'sync_edges_on_paths': len(on),
                           'edges_without_timeout_ms': len(no_t), 'edges_without_ops_per_request': len(no_o),
                           'declared_edges_bound_max_latency_ms': declared})
        b = min(cons, key=lambda c: (c['max_latency_ms'], c['from'], c['to']))
        return {'max_latency_ms': _num(b['max_latency_ms'], 'ESTIMATE', 'DERIVED: min over %d sync edges on paths into %s of ceil((timeout_ms - '
                                       'MEASURED callee worst healthy latency) / calls into the target per callee request) - 1 (strict)'
                                       % (len(cons), name), at=W.sealed_at),
                'binding_edge': b, 'edges': cons}, None

    def _design(self, W, name, cadence, dur, pol):
        out = {'service': name, 'at': W.sealed_at}
        h, seg = W.hist(name)
        if h is None:
            out['refusal'] = ('TELEMETRY', 'no measured latency series for the target (I1 %s%s)' % (TARGET_TAG, name), {'service': name})
            return out
        if not h.ok:
            out['refusal'] = ('TELEMETRY', 'the target latency map is not a cumulative le histogram ending at +Inf (I1 / derive convention)',
                              {'service': name})
            return out
        lam = h.n / W.duration(seg)
        if lam < MIN_TARGET_RPS:
            out['refusal'] = ('EXECUTOR', 'measured rate %.4g req/s < ControlledFaultMinTargetRPS %g (production.EligibleTargets refuses it)'
                              % (lam, MIN_TARGET_RPS), {'rate_rps': round(lam, 6), 'min_rps': MIN_TARGET_RPS})
            return out
        budget, why = self._budget(W, name)
        if why:
            out['refusal'] = why
            return out
        out['timeout_budget'] = budget
        lo, b95 = h.p95_bucket()
        if b95 is None:
            out['refusal'] = ('TELEMETRY', 'the baseline p95 lies in the +Inf bucket (histogram resolution)', {'n': h.n})
            return out
        deff = _design_effect(seg, h, b95)
        if deff is None:
            nw = len(((W.series.get(name) or {}).get('latency_windows') or {}).get('target') or [])
            out['refusal'] = ('TELEMETRY', 'the target exceedance design effect is not measured: %s%s carries %d latency windows (I1 1.5 '
                              'services[].latency_windows; >= 3 needed, with exceedances at some bound), so n_eff = n / inflation cannot '
                              'be computed and no i.i.d. or declared default is assumed' % (TARGET_TAG, name, nw),
                              {'service': name, 'n': h.n, 'latency_windows': nw, 'min_windows': 3})
            return out
        de = deff['value']
        out['baseline'] = {'n': h.n, 'evidence_id': seg['evidence_id'], 'p95_bucket_s': [lo, b95], 'bounds_s': h.bounds, 'design_effect': deff,
                           'rate_rps': _num(round(lam, 6), 'MEASURED', 'target requests / segment seconds', n=h.n,
                                            evidence_id=seg['evidence_id'], at=seg['end'])}
        # optional interpolated p95 checks: measurable candidates (series + policy entry); E1 / R1 are designed at alpha / (2 + J)
        ns_h = W.ns_hist()
        ns_de = None
        if ns_h is not None and ns_h.ok:
            nlo, nb95 = ns_h.p95_bucket()
            ns_de = _design_effect(W.healthy, ns_h, nb95, 'namespace') if nb95 is not None else None
        out['ns_design_effect'] = ns_de
        cand = ['F02-E2'] + (['F02-R2'] if ns_de is not None and pol['ns_mde'] is not None else [])
        out['optional_not_measurable'] = ({} if 'F02-R2' in cand else
                                          {'F02-R2': 'needs the namespace latency histogram with >= 3 namespace latency_windows (%s) and the '
                                                     'policy entry %s' % ('measured' if ns_de else 'not measured', pol['ns_mde_missing'] or 'present')})
        core1 = self._core(W, name, h, seg, cadence, dur, pol, budget, lo, b95, de, 2, 1)
        if core1.get('refusal'):
            out.update(core1)
            return out
        opt = _optional(h, ns_h, ns_de, W, core1, cand, pol['alpha'] / (2 + len(cand)), pol)
        out['optional_pass1'] = opt
        inc = [k for k in cand if opt[k]['powerable']]
        chosen, m = core1, 2
        if inc:   # pass 2: E1 / R1 redesigned at alpha / (2 + J); an optional check that then fails is dropped (m stays: conservative)
            m2 = 2 + len(inc)
            core2 = self._core(W, name, h, seg, cadence, dur, pol, budget, lo, b95, de, m2, 2 if 'F02-E2' in inc else 1)
            if core2.get('refusal'):
                out['optional_pass2_refusal'] = list(core2['refusal'])
                inc = []
            else:
                opt = _optional(h, ns_h, ns_de, W, core2, inc, pol['alpha'] / m2, pol)
                out['optional_pass2'] = opt
                inc = [k for k in inc if opt[k]['powerable']]
                chosen, m = core2, m2
        out.update(chosen)
        out['optional'] = opt
        out['included'] = inc
        out['m_design'] = m
        out['a_check'] = pol['alpha'] / m
        out['effect_power'] = chosen['pw_e']
        ms = [_effect_measure(name, out, pol), _recovery_measure(out, pol)]
        if 'F02-E2' in inc:
            ms.append(_p95_measure('F02-E2', MDE_METRIC, 'effect', 'increase', 'effect', opt['F02-E2'], out))
        if 'F02-R2' in inc:
            ms.append(_p95_measure('F02-R2', NS_METRIC, 'recovery', 'decrease', 'recovery', opt['F02-R2'], out))
        out['measures'] = ms
        return out

    def _core(self, W, name, h, seg, cadence, dur, pol, budget, lo, b95, de, m, k_eff):
        """E1 + R1 at Holm design level alpha / m (effect power 1 - (1 - power) / k_eff)."""
        a_check = pol['alpha'] / m
        ab = a_check                                   # baseline-bound non-coverage spent at the per-check level
        pw_e = 1 - (1 - pol['power']) / k_eff
        n0e = int(math.floor(h.n / de))
        r = quantile_ucb_rank(n0e, Q, ab) if n0e > 0 else None
        U0 = h.bound_at_rank(math.ceil(r * h.n / n0e - 1e-9)) if r else None
        at, ev = W.sealed_at, seg['evidence_id']
        out = {'n0e': n0e, 'pw_e': pw_e, 'g': cadence['max_gap_s']['value']}
        if U0 is None:
            out['refusal'] = ('STATISTICAL_POWER', 'the baseline p95 upper confidence bound (level %g, n_eff %d) is not inside a finite bucket'
                              % (1 - ab, n0e), {'n': h.n, 'n_eff': n0e})
            return out
        out['baseline_p95_ucb'] = _num(U0, 'MEASURED', 'distribution-free order-statistic upper bound of the baseline p95 at level %g (n_eff '
                                       '%d), as a bucket bound' % (1 - ab, n0e), n=n0e, evidence_id=ev, at=seg['end'])
        dmax = min(budget['max_latency_ms']['value'], ACTUATOR_BOUNDS_MS[1])
        iv, g = cadence['interval_s']['value'], cadence['max_gap_s']['value']
        w_max = float(dur['fault_s']) - 2 * g
        w_min = 4 * iv     # >= 4 scrape intervals per judged window, so its count never rests on one or two scrape alignments
        lam = lam_(h, seg, W)
        be = budget['binding_edge']
        crit, crit_lo, rcache = {}, {}, {}

        def r1_at(cr, settle):
            """F02-R1 at cut cr after a settle (cached: independent of the effect cut c, so each (settle, cr) is computed once)."""
            if (settle, cr) not in rcache:
                wr_max = float(dur['recovery_timeout_s']) - settle
                pr = wilson(h.above(cr) * n0e / h.n, n0e, ab)[1]
                if pr >= 1 - Q:
                    rcache[(settle, cr)] = (None, {'cut_s': cr, 'p_ucb': round(pr, 6), 'stop': 'healthy exceedance upper bound >= 5 %'})
                else:
                    rec, wr = None, w_min
                    while wr <= wr_max + 1e-9:
                        ner = n_eff_assured(lam, wr, de, pol['assurance']['level'])
                        if ner not in crit_lo:
                            crit_lo[ner] = crit_lower(ner, 1 - Q, a_check)
                        kl = crit_lo[ner]
                        pwr = cdf(ner, pr, kl)
                        if pwr >= pol['power']:
                            rec = {'cr': cr, 'pr': pr, 'wr': wr, 'ner': ner, 'kl': kl, 'pwr': pwr, 'settle': settle}
                            break
                        wr += iv
                    rcache[(settle, cr)] = (rec, None if rec else {'cut_s': cr, 'p_ucb': round(pr, 6),
                                                                   'stop': 'power < %g within %g s' % (pol['power'], wr_max)})
            return rcache[(settle, cr)]

        def recovery(c, dms):
            """F02-R1: the tightest c_r in [U0, c] reaching the policy power inside the recovery bound (rec | None, tried, wr_max, settle)."""
            settle = g + math.ceil(dms / 1000.0)
            rtried = []
            for cr in [b for b in h.bounds if U0 - 1e-12 <= b <= c + 1e-12]:
                rec, why = r1_at(cr, settle)
                if rec:
                    return rec, rtried, float(dur['recovery_timeout_s']) - settle, settle
                rtried.append(why)
            return None, rtried, float(dur['recovery_timeout_s']) - settle, settle

        # the smallest delay for which BOTH F02-E1 and F02-R1 reach the policy power (a delay whose cut leaves R1 unpowered is skipped)
        found, rec, tried, e1_ok = None, None, [], None
        cands = sorted({(int(math.ceil((c - bj) * 1000.0 - 1e-9)), c, bj) for c in h.bounds if c > U0 + 1e-12
                        for bj in [b for b in h.bounds if b < c] + [0.0]})
        for dms, c, bj in cands:
            if not ACTUATOR_BOUNDS_MS[0] <= dms <= ACTUATOR_BOUNDS_MS[1]:
                continue
            mde = mde_s(pol, dms / 1000.0, b95)
            if c < U0 + mde - 1e-12:
                continue
            p1 = 1.0 if bj == 0.0 else wilson(h.above(bj) * n0e / h.n, n0e, ab)[0]
            if p1 <= 1 - Q:
                tried.append({'latency_ms': dms, 'cut_s': c, 'p1_lcb': round(p1, 6), 'stop': 'shifted exceedance lower bound <= 5 %'})
                continue
            hit, w = None, w_min
            while w <= w_max + 1e-9:
                ne = n_eff_assured(lam, w, de, pol['assurance']['level'])
                if ne not in crit:
                    crit[ne] = crit_upper(ne, 1 - Q, a_check)
                pw = sf(ne, p1, crit[ne])
                if pw >= pw_e:
                    hit = {'dms': dms, 'c': c, 'bj': bj, 'p1': p1, 'w': w, 'ne': ne, 'k': crit[ne], 'pw': pw, 'mde': mde}
                    break
                w += iv
            if not hit:
                tried.append({'latency_ms': dms, 'cut_s': c, 'p1_lcb': round(p1, 6), 'stop': 'power < %g within %g s' % (pw_e, w_max)})
                continue
            e1_ok = e1_ok or hit
            r_, rtried, wr_max, settle = recovery(c, dms)
            if r_ is None:
                tried.append({'latency_ms': dms, 'cut_s': c, 'p1_lcb': round(p1, 6),
                              'stop': 'F02-E1 powered; no F02-R1 cut in [U0, %g] s reaches power %g' % (c, pol['power'])})
                continue
            found, rec = hit, r_
            break
        out['search'] = tried
        if found and found['dms'] > dmax:
            out['refusal'] = ('MECHANISM', 'the smallest latency_ms with power %g for F02-E1 and %g for F02-R1 is %d ms, above the timeout '
                              'budget %d ms (binding edge %s -> %s: callers would time out and retry)' % (
                                  pw_e, pol['power'], found['dms'], dmax, be['from'], be['to']),
                              {'max_latency_ms': dmax, 'needed_latency_ms': found['dms'], 'cut_s': found['c'], 'U0_s': U0,
                               'rate_rps': round(lam, 6), 'binding_timeout_ms': be['timeout_ms']})
            return out
        if not found and e1_ok:
            r_, rtried, wr_max, settle = recovery(e1_ok['c'], e1_ok['dms'])
            out['recovery_search'] = rtried
            out['refusal'] = ('STATISTICAL_POWER', 'F02-E1 is powered from latency_ms %d ms, but for no candidate delay does a recovery cut in '
                              '[U0 %g, c] s reach power %g for F02-R1 at level %g within the recovery bound (%g s after a %g s settle at the '
                              'smallest)' % (e1_ok['dms'], U0, pol['power'], a_check, wr_max, settle),
                              {'U0_s': U0, 'cut_s': e1_ok['c'], 'recovery_window_max_s': wr_max, 'rate_rps': round(lam, 6),
                               'design_effect': de, 'alpha_per_check': a_check})
            return out
        if not found:
            out['refusal'] = ('STATISTICAL_POWER', 'no latency_ms (bucket-bound grid, %d candidates) reaches power %g for F02-E1 at level %g '
                              'within the fault bound (effect window <= %g s)' % (len(cands), pw_e, a_check, w_max),
                              {'max_latency_ms': dmax, 'effect_window_max_s': w_max, 'U0_s': U0, 'rate_rps': round(lam, 6),
                               'design_effect': de, 'alpha_per_check': a_check})
            return out
        F = found
        out['recovery_search'] = recovery(F['c'], F['dms'])[1]
        out.update(e1=F, mde=F['mde'], U0=U0,
                   latency_ms=_num(F['dms'], 'ESTIMATE', 'DERIVED: smallest delay with power >= %g for F02-E1 and >= %g for F02-R1 at level %g '
                                   '(cut %g s - bucket bound %g s); below the timeout budget %d ms' % (
                                       pw_e, pol['power'], a_check, F['c'], F['bj'], dmax), at=at),
                   fault_duration_s=_num(F['w'] + 2 * g, 'ESTIMATE', 'DERIVED: effect window %g s + 2 x max scrape gap %g s (<= durations.fault_s '
                                         '%s)' % (F['w'], g, dur['fault_s']), at=at),
                   min_effect_s=_num(F['mde'], 'ESTIMATE', 'DERIVED: %s (%s, value %g) at latency_ms %d' % (
                       pol['mde']['entry'], pol['mde']['kind'], pol['mde']['value'], F['dms']), at=at),
                   effect_cut_s=_num(F['c'], 'ESTIMATE', 'DERIVED: bucket bound >= U0 + min_effect = %g s' % (U0 + F['mde']), at=at),
                   r1=rec, recovery_cut_s=_num(rec['cr'], 'ESTIMATE', 'DERIVED: tightest bucket bound in [U0, c] with power >= %g for F02-R1'
                                               % pol['power'], at=at))
        return out

    def _safety(self, W, latency_ms):
        """F02-MTA-1 (refuse-only) on the measured world: B x A x stress < ceiling(internal), A from MEASURED on-regime evidence that
        covers latency_ms (the adapter's pinned observations; the rule refuses a foreign regime). f02_mta1.derive never raises a
        ceiling."""
        h = W.healthy
        B = sum(h['namespace']['requests']) / W.duration(h)
        Bn = _num(round(B, 6), 'MEASURED', 'healthy segment namespace http requests / seconds (guard internal_http_rps = sum '
                  'rate(http_requests_total) over the namespace)', evidence_id=h['evidence_id'], at=h['end'])
        ev = list(self.amplification_evidence or ())
        cover = [o for o in ev if isinstance(o.get('latency_ms'), dict) and o['latency_ms'].get('provenance') == 'MEASURED'
                 and (o['latency_ms'].get('value') or 0) >= latency_ms]
        inputs = {'regime': W.regime, 'evidence': cover}
        for k_ in ('ceilings', 'stress'):
            if (self.safety or {}).get(k_):
                inputs[k_] = self.safety[k_]
        k, probs = f02_mta1.derive(inputs)
        res = {'rule_id': f02_mta1.RULE_ID, 'rule_sha256': f02_mta1.RULE_SHA256, 'latency_ms': latency_ms, 'B': Bn,
               'evidence_offered': len(ev), 'evidence_covering_latency': len(cover), 'evidence_used': k.get('evidence_n'),
               'evidence_ids': k.get('evidence_ids'), 'A': k.get('A'), 'stress': k.get('stress'),
               'ceiling_internal': (k.get('ceilings') or {}).get('internal'), 'problems': probs}
        if probs:
            res.update(ok=False, reason='F02-MTA-1 cannot derive its constants (fail closed): %s' % '; '.join(probs),
                       numbers={'evidence_offered': len(ev), 'evidence_covering_latency': len(cover),
                                'min_evidence_n': f02_mta1.RULE['amplification']['min_evidence_n'], 'latency_ms': latency_ms,
                                'B_rps': round(B, 6), 'regime': W.regime})
            return res
        A, st, ce = k['A']['value'], k['stress']['value'], k['ceilings']['internal']['value']
        pred = B * A * st
        res.update(predicted_internal_rps=round(pred, 6), fraction=round(pred / ce, 6), B_max_rps=round(ce / (A * st), 6), ok=pred < ce,
                   numbers={'B_rps': round(B, 6), 'A': A, 'stress': st, 'ceiling_internal_rps': ce, 'predicted_internal_rps': round(pred, 6),
                            'B_max_rps': round(ce / (A * st), 6), 'latency_ms': latency_ms},
                   reason='B %.4g x A %.4g x stress %.4g = %.4g %s ceiling(internal) %.6g (F02-MTA-1, strict)'
                          % (B, A, st, pred, '<' if pred < ce else '>=', ce))
        return res


def _optional(h, ns_h, ns_de, W, core_, cand, a, pol):
    """The optional interpolated p95 checks at level a: F02-E2 (target p95 delta at the E1 design shift and window, effect power
    1 - (1 - power) / 2 as the second effect criterion) and F02-R2 (namespace p95 relative delta at the R1 window, recovered baseline)."""
    out = {}
    if 'F02-E2' in cand:
        out['F02-E2'] = _p95_delta_check(h, core_['e1']['dms'] / 1000.0, core_['n0e'], core_['e1']['ne'], core_['mde'], a,
                                         1 - (1 - pol['power']) / 2, 'effect')
    if 'F02-R2' in cand:
        nde = ns_de['value']
        nlam = ns_h.n / W.duration(W.healthy)
        out['F02-R2'] = _p95_delta_check(ns_h, 0.0, int(ns_h.n / nde), n_eff_assured(nlam, core_['r1']['wr'], nde, pol['assurance']['level']),
                                         pol['ns_mde'], a, pol['power'], 'recovery')
    return out


def n_eff_assured(lam, w, de, level):
    """n_eff of a window of w s whose request count reaches n_required = ceil(n_eff x de) with probability >= level: the count lower
    bound lam w - z_level sqrt(de lam w) (normal approximation of an over-dispersed count with the measured inflation de) / de."""
    mu = lam * w
    return max(0, int(math.floor((mu - _z(level) * math.sqrt(de * mu)) / de)))


def lam_(h, seg, W):
    return h.n / W.duration(seg)


def _retry_screen(W, name, inbound, dsg, s):
    """Retry worst case (refuse-only): were the budget breached, every first attempt into the target could time out and be retried
    `retries` times, never again inside the retry subtree (retrybudget DBLV-001), so target-bound attempts rise by at most rate x
    retries: (B + target rate x max retries) x stress < ceiling(internal). Undeclared retries on a discovered world fail closed."""
    rs = [(e, W.edge(e, 'retries')) for e in inbound]
    miss = [e for e, r in rs if r is None]
    if miss:
        return {'ok': False, 'reason': 'sync edge %s -> %s into %s declares no retries: the retry worst case cannot be bounded (fail closed)'
                % (miss[0]['from'], miss[0]['to'], name), 'numbers': {'inbound_edges': len(rs), 'edges_without_retries': len(miss)}}
    r_max = max(int(r[0]) for _, r in rs)
    lam = dsg['baseline']['rate_rps']['value']
    B, st, ce = s['B']['value'], s['stress']['value'], s['ceiling_internal']['value']
    pred = (B + lam * r_max) * st
    return {'ok': pred < ce, 'retries_max': r_max, 'retries_source': [r[2] for _, r in rs][0], 'predicted_internal_rps': round(pred, 6),
            'reason': '(B %.4g + target rate %.4g x retries %d) x stress %.4g = %.4g %s ceiling(internal) %.6g (retry worst case)'
                      % (B, lam, r_max, st, pred, '<' if pred < ce else '>=', ce),
            'numbers': {'B_rps': B, 'target_rate_rps': lam, 'retries_max': r_max, 'stress': st, 'ceiling_internal_rps': ce,
                        'predicted_internal_rps': round(pred, 6)}}


def _topology(s, cs):
    if s['role'] == 'front_door':
        return ('entry', 'the entry service: LATENCY_DEGRADATION is a non-entry service with in-world sync callers (production.NineFamilyTargetFacts)')
    if s['kind'] != 'deployment':
        return ('not_a_deployment', 'kind %r: F-SERVICE-LATENCY drives the arena-node Deployment workload_control path' % s['kind'])
    if s['replicas'] != 1:
        return ('multi_replica', 'replicas %r: the workload_control resolver binds the sole Ready pod (fault/live resolver.go soleReadyPod; '
                                 'worldgen ValidateTargets keeps a fault target at exactly 1 replica)' % s['replicas'])
    if not cs:
        return ('no_sync_caller', 'no in-world sync_http caller: no call timeout bounds the delay and no caller observes it')
    return None


def _design_effect(seg, h, b, which='target'):
    """The MEASURED variance inflation of the series' exceedances, from its own per-window histograms (I1 1.5
    services[svc].latency_windows, or the namespace latency_windows): at every finite bucket bound where the windows carry
    information (0 < total exceedances < total requests), max(1, Pearson dispersion of the per-window exceedance counts) x the
    integrated autocorrelation time of the per-window exceedance fraction (derive.autocorr_tau); the inflation is the MAXIMUM over
    those bounds (conservative), and the bound that binds is named. A bound with no exceedance in any window gives no information and
    is never read as inflation 1. The segment design_effect (I1 1.1; a measured inflation of another statistic) can only RAISE it.
    None (no default) when < 3 usable windows or no bound carries information. b (the baseline p95 bound) is reported for context.
    The windows' agreement with the segment histogram is recorded (max absolute count difference over the bounds)."""
    from ..derive import autocorr_tau
    ws = [hw for hw in (_Hist(w, h.bounds) for w in (seg.get('latency_windows') or {}).get(which) or []) if hw.n > 0 and hw.ok]
    if len(ws) < 3:
        return None
    best, info = None, 0
    for i, bb in enumerate(h.bounds):
        rows = [(hw.n, hw.n - hw.cum[i]) for hw in ws]
        N, X = sum(n for n, _ in rows), sum(x for _, x in rows)
        if not 0 < X < N:
            continue
        info += 1
        p = X / N
        phi = sum((x - n * p) ** 2 / (n * p * (1 - p)) for n, x in rows) / (len(rows) - 1)
        tau = autocorr_tau([x / n for n, x in rows])[0]
        v = max(1.0, phi) * tau
        if best is None or v > best[0] + 1e-12:
            best = (v, bb, phi, tau)
    if best is None:
        return None
    mis = max(abs(sum(hw.cum[i] for hw in ws) - h.cum[i]) for i in range(len(h.bounds)))
    v, bb, phi, tau = best
    src = ('max over %d informative bounds of max(1, Pearson dispersion) x autocorrelation time of the per-window exceedance: %.4g at %g s '
           '(Pearson %.4g, tau %.4g; baseline p95 bound %g s) over %d healthy windows (%s latency_windows; windows vs segment histogram '
           'max count difference %d)' % (info, v, bb, phi, tau, b, len(ws), which, mis))
    de = seg.get('design_effect')
    if isinstance(de, dict) and isinstance(de.get('value'), (int, float)) and de['value'] > v:
        v, src = float(de['value']), src + '; raised to the segment design_effect %g (%s)' % (de['value'], de.get('method', '?')[:80])
    return _num(round(v, 6), 'MEASURED', src, n=len(ws), evidence_id=seg['evidence_id'], at=seg['end'])


def _p95_delta_check(h, d_s, n_b, n_w, mde, a, pw_req, role):
    """Powerability of an interpolated p95 check with the FULL-width resolution term. effect (d_s > 0): H0 delta <= mde, reject iff
    D > T = mde + res + z_{1-a} sd; power at delta = d_s >= Phi((d_s - res - T) / sd). recovery (relative, d_s = 0): H0 rel delta >=
    mde, reject iff D_rel < T = mde - res_rel - z_{1-a} sd_rel; power at the recovered baseline >= Phi((T - res_rel) / sd_rel).
    res = w_b + w_s: the full width of the bucket holding the baseline p95 plus the full width of the widest bucket the shifted
    (recovered) p95 can fall in; sd from the interpolated rank band q +- sqrt(q(1-q)/n_eff) of the same shape (a pure shift)."""
    qb = h.quantile(Q)
    out = {'role': role, 'alpha': a, 'power_required': pw_req, 'n_eff_baseline': n_b, 'n_eff_window': n_w, 'min_effect': mde}
    if qb is None or n_b <= 0 or n_w <= 0:
        return dict(out, powerable=False, why='the baseline p95 is in +Inf or a window holds no effective observation')
    x, lo, hi = qb
    w_b = hi - lo
    w_s = h.widest_bucket(lo + d_s, hi + d_s)

    def sd(n):
        s = math.sqrt(Q * (1 - Q) / n)
        if Q + s >= 1:
            return math.inf
        a_, b_ = h.quantile(Q - s), h.quantile(Q + s)
        return math.inf if a_ is None or b_ is None else (b_[0] - a_[0]) / 2
    sdD = math.sqrt(sd(n_b) ** 2 + sd(n_w) ** 2)
    res = w_b + w_s
    out.update(baseline_p95_s=round(x, 9), w_b_s=w_b, w_s_s=w_s, resolution_s=res, sd_s=sdD,
               rule='resolution = w_b + w_s (full bucket widths at the baseline and the shifted quantile)')
    if not (math.isfinite(sdD) and math.isfinite(res)):
        return dict(out, powerable=False, power=0.0, why='the shifted quantile or its sampling band reaches past the last finite bound')
    za = _z(1 - a)
    if role == 'effect':
        T = mde + res + za * sdD
        pw = _Phi((d_s - res - T) / sdD) if sdD > 0 else float(d_s - res - T > 0)
        out.update(threshold_s=T, design_shift_s=d_s)
    else:
        rr, sr = res / x, sdD / x
        T = mde - rr - za * sr
        pw = _Phi((T - rr) / sr) if sr > 0 else float(T - rr > 0)
        out.update(threshold_rel=T, resolution_rel=rr, sd_rel=sr)
    out.update(power=round(pw, 6), powerable=pw >= pw_req,
               why=None if pw >= pw_req else 'power %.4g < %.4g (resolution %.4g s = w_b %.4g + w_s %.4g; sampling sd %.4g s)' % (
                   pw, pw_req, res, w_b, w_s, sdD))
    return out


SIGNALS = [{'metric': EXC_METRIC, 'role': 'effect', 'direction': 'increase', 'series': 'target',
            'notes': 'F02-E1: exceedance above the frozen cut c (exact at a bucket bound)'},
           {'metric': MDE_METRIC, 'role': 'effect', 'direction': 'increase', 'series': 'target',
            'notes': 'F02-E2 when powerable (full-width resolution term); otherwise descriptive'},
           {'metric': 'target_http_p95_ratio', 'role': 'effect', 'direction': 'increase', 'series': 'target',
            'notes': 'descriptive (relative to the baseline); not a separate test'},
           {'metric': EXC_METRIC, 'role': 'recovery', 'direction': 'decrease', 'series': 'target',
            'notes': 'F02-R1: exceedance above c_r after removal'},
           {'metric': NS_METRIC, 'role': 'recovery', 'direction': 'decrease', 'series': 'namespace',
            'notes': 'F02-R2 when powerable (namespace histogram + policy entry); otherwise descriptive'},
           {'metric': 'ns_internal_http_rate_ratio', 'role': 'mechanism', 'direction': 'increase', 'series': 'namespace',
            'notes': 'internal amplification measured by the guard; void when above A'},
           {'metric': 'downstream_retry_fraction', 'role': 'mechanism', 'direction': 'increase', 'series': 'edge',
            'notes': 'retry share into the target; the design keeps every attempt under its timeout, so a rise is a mechanism breach'},
           {'metric': 'target_non2xx_ratio_delta', 'role': 'quiescence', 'direction': 'increase', 'series': 'target',
            'notes': 'must stay at baseline: a rise means callers timed out (INCONCLUSIVE, not a pure latency fault)'}]


def _screens(des, d):
    s, be = des['safety'], des['timeout_budget']['binding_edge']
    ref = 'ops/factory/v2/rules/f02_mta1.py %s' % f02_mta1.RULE_SHA256
    return [
        {'id': 'F02-S-TIMEOUT-BUDGET', 'class': 'SAFETY_CEILING', 'enforced_at': 'PLANNING',
         'description': 'latency_ms %d < the per-attempt timeout budget %d ms (binding edge %s -> %s: timeout %s ms, callee worst healthy %g s, '
                        '%d call(s) into the target): no attempt times out, so no retry amplification' % (
                            des['latency_ms']['value'], des['timeout_budget']['max_latency_ms']['value'], be['from'], be['to'],
                            be['timeout_ms'], be['callee_worst_s'], be['target_calls']),
         'ref': 'arena/internal/downstream/downstream.go:315-380 (per-attempt context.WithTimeout, retries + 1 attempts)'},
        {'id': 'F02-S-MTA1-PLAN', 'class': 'SAFETY_CEILING', 'enforced_at': 'PLANNING', 'description': s['reason'], 'ref': ref},
        {'id': 'F02-S-RETRY-WORST', 'class': 'SAFETY_CEILING', 'enforced_at': 'PLANNING', 'description': s['retry']['reason'],
         'ref': 'arena/internal/retrybudget/retrybudget.go DBLV-001 (no retry inside a retry)'},
        {'id': 'F02-S-MTA1-L2', 'class': 'ADMISSION', 'enforced_at': 'ADMISSION',
         'description': 'F02-MTA-1 L2: B = median guard internal_http_rps of >= 6 fresh RUNNING ticks in [t_inject - 120 s, t_inject - 15 s]; '
                        'ADMIT iff B < B_max %.6g rps (= ceiling / (A x stress)); a refusal is no injection (TRAFFIC_ADMISSION_REFUSED). '
                        'Executor hook: CAPABILITY_MISSING (no pre-injection hook runs f02_mta1.pre_injection)' % s['B_max_rps'],
         'ref': ref + ' pre_injection / screen_l2'},
        {'id': 'F02-S-RETRY-QUIESCENCE', 'class': 'QUIESCENCE', 'enforced_at': 'RUNTIME', 'metric': 'downstream_retry_fraction',
         'description': 'retry attempts into the target over the effect window above the healthy level mean a timeout fired: the episode is '
                        'INCONCLUSIVE (not a pure latency fault); any V2 E2 with amp > A or a breaching guard tick writes an F02-MTA-1 void'},
        {'id': 'F02-S-NON2XX-QUIESCENCE', 'class': 'QUIESCENCE', 'enforced_at': 'RUNTIME', 'metric': 'target_non2xx_ratio_delta',
         'description': 'the target non-2xx ratio stays at its baseline through the effect window; a rise is INCONCLUSIVE'},
        {'id': 'F02-HOLD-AF6DA589', 'class': 'AUTHORIZATION', 'enforced_at': 'LIVE_GATE',
         'description': 'operator traffic-risk hold %s: AUTHORIZATION_REQUIRED until the authorization names LIFT-F02-MTA-1.json, it verifies '
                        'under rules/lift and no F02-MTA-1 void exists (never a planning refusal)' % HOLD_ID}]


def _bounds(des, d, wp):
    dur = wp.get('durations') or {}
    e1, r1 = des['e1'], des['r1']
    return {
        'latency_ms': {'lo': des['latency_ms']['value'], 'hi': des['timeout_budget']['max_latency_ms']['value'], 'unit': 'ms',
                       'class': 'SAFETY_CEILING', 'detail': 'the derived delay (lo) and the per-attempt timeout budget (hi, strict)'},
        'fault_duration_s': {'lo': des['fault_duration_s']['value'], 'hi': float(dur['fault_s']), 'unit': 's', 'class': 'STATISTICAL_POWER',
                             'detail': 'F02-E1 window + 2 max scrape gaps, inside durations.fault_s'},
        'recovery_window_s': {'lo': r1['settle'] + r1['wr'], 'hi': float(dur['recovery_timeout_s']), 'unit': 's', 'class': 'STATISTICAL_POWER',
                              'detail': 'settle (max gap + in-flight drain) + F02-R1 window, inside durations.recovery_timeout_s'},
        'target_rps': {'lo': round(math.ceil(e1['ne'] * des['baseline']['design_effect']['value'] - 1e-9) / e1['w'], 6), 'unit': 'rps',
                       'class': 'STATISTICAL_POWER', 'detail': 'the target rate at which the F02-E1 window holds n_required requests (at the policy count assurance)'},
        'f02.l2_internal_b_rps': {'hi': des['safety']['B_max_rps'], 'unit': 'rps', 'class': 'SAFETY_CEILING',
                                  'detail': 'F02-MTA-1 L2 pre-injection internal rate bound (strict)'}}


def _common_params(out, a_check, pw):
    return {'latency_ms': out['latency_ms']['value'], 'design_alpha': a_check, 'power_target': pw,
            'design_effect': out['baseline']['design_effect']['value'], 'baseline_p95_ucb_s': out['U0']}


def _effect_measure(name, out, pol):
    e1 = out['e1']
    p = dict(_common_params(out, out['a_check'], out['effect_power']), threshold_s=e1['c'], p0=round(1 - Q, 6), n_eff_design=e1['ne'],
             k_crit=e1['k'], power_at_design=round(e1['pw'], 6), window_s=e1['w'], min_effect_s=e1['mde'],
             n_required=int(math.ceil(e1['ne'] * out['baseline']['design_effect']['value'] - 1e-9)), shifted_exceedance_lcb=round(e1['p1'], 6),
             expected_n=round(out['baseline']['rate_rps']['value'] * e1['w'], 3), count_assurance=pol['assurance']['level'])
    return {'id': 'F02-E1', 'role': 'effect', 'metric': EXC_METRIC, 'direction': 'increase', 'window': 'effect', 'params': p,
            'definition': (
                'X / n: target requests above c = %g s (n - cumulative le=%g of http_request_duration_seconds_bucket{service=%s}) over all '
                'target requests in the effect window [applied + %g s, removed - %g s]. H0: exceedance <= 0.05 (target p95 <= c); H1: > 0.05. '
                'One-sided exact binomial on n_eff = floor(n / %g), X_eff = X n_eff / n; reject iff X_eff >= k_crit(n_eff) at alpha %g '
                '(Holm step 1 of family_wise.alpha %g over %d designed checks); design k_crit %d at n_eff %d. Rejecting shows the target p95 rose '
                'above its baseline p95 upper bound U0 %g s by >= the minimum effect %g s (policy %s): the injected delay manifested '
                'relative to THIS world. Power %.4f at the design shift latency_ms %d. Exact at a bucket bound: no interpolation and no '
                'resolution term. INFEASIBLE (refused before the run) when no latency_ms below the timeout budget reaches the power; '
                'INCONCLUSIVE when realized n < n_required, a scrape gap > the frozen max, or a quiescence screen fails.' % (
                    e1['c'], e1['c'], name, out['g'], out['g'],
                    out['baseline']['design_effect']['value'], out['a_check'], pol['alpha'], out['m_design'], e1['k'],
                    e1['ne'], out['U0'], e1['mde'], pol['mde']['entry'], e1['pw'], e1['dms']))}


def _recovery_measure(out, pol):
    r1 = out['r1']
    p = dict(_common_params(out, out['a_check'], pol['power']), threshold_s=r1['cr'], p0=round(1 - Q, 6), n_eff_design=r1['ner'],
             k_lo=r1['kl'], power_at_recovered_baseline=round(r1['pwr'], 6), window_s=r1['wr'], settle_s=r1['settle'],
             n_required=int(math.ceil(r1['ner'] * out['baseline']['design_effect']['value'] - 1e-9)), healthy_exceedance_ucb=round(r1['pr'], 6),
             expected_n=round(out['baseline']['rate_rps']['value'] * r1['wr'], 3), count_assurance=pol['assurance']['level'])
    return {'id': 'F02-R1', 'role': 'recovery', 'metric': EXC_METRIC, 'direction': 'decrease', 'window': 'recovery', 'params': p,
            'definition': (
                'X / n: target requests above c_r = %g s over all target requests in [removed + %g s, + %g s]. H0: exceedance >= 0.05 (p95 '
                '>= c_r: not recovered); H1: < 0.05. One-sided exact binomial (lower tail) on n_eff, reject iff X_eff <= k_lo(n_eff) at '
                'alpha %g; design k_lo %d at n_eff %d, power %.4f at the healthy exceedance upper bound %.4f. Rejecting shows the target '
                'p95 returned below c_r after the intervention\'s own TTL removal (observe-only remediation). INCONCLUSIVE when realized n '
                '< n_required, the window does not close before recovery_timeout_s, or the target pod was replaced (TARGET_REPLACED).' % (
                    r1['cr'], r1['settle'], r1['wr'], out['a_check'], r1['kl'], r1['ner'], r1['pwr'], r1['pr']))}


def _p95_measure(mid, metric, role, direction, window, chk, out):
    p = {k: (round(v, 9) if isinstance(v, float) else v) for k, v in chk.items()
         if isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(v)}
    p['latency_ms'] = out['latency_ms']['value']
    thr = chk.get('threshold_s', chk.get('threshold_rel'))
    return {'id': mid, 'role': role, 'metric': metric, 'direction': direction, 'window': window, 'params': p,
            'definition': ('interpolated p95 %s; %s; reject iff the statistic is %s %.6g at alpha %g; the resolution term is the FULL bucket '
                           'widths w_b %.6g + w_s %.6g s; power %.4f >= %.4f' % (
                               'delta (window - baseline, s)' if role == 'effect' else 'relative delta (recovery - baseline) / baseline',
                               'H0: delta <= min effect %g s' % chk['min_effect'] if role == 'effect' else 'H0: rel delta >= %g' % chk['min_effect'],
                               '>' if role == 'effect' else '<', thr, chk['alpha'], chk['w_b_s'], chk['w_s_s'], chk['power'], chk['power_required']))}
