"""Derived acceptance compiler (odys.factory.v2.acceptance.v1), offline, stdlib only.

compile_acceptance(measurement, requirements, policy, bounds, freeze_at, ...) compiles ONE experiment's acceptance from
  measurement   a derive.measure_v2 record of the PRE-INJECTION world (under 'measured', including the raw per-base-window series),
                the evidence list (ids, phases, times, files_read bound to the stage SHA256SUMS) and the stage seal (sealed_at),
  requirements  the family's I2 fault-requirements (family, actuator, measures[] / signals, mechanism parameters, queues),
  policy        science-policy.v1 (science_policy.default_policy; validated and sha-pinned),
  bounds        the adopted class-S bounds (baseline / pre-injection / TTL / recovery / total seconds, seal -> freeze maximum),
into
  acceptance.checks[]   every check with H0 / H1, direction and meaning, its Type I allocation (Bonferroni alpha / m for the
                        rejection family; alpha per criterion for the intersection-union effect family), power at its alternative,
                        n_required, the measured windowed-variance / effective-sample-size rule, histogram-resolution handling,
                        INFEASIBLE / INCONCLUSIVE rules and a v1_reference label (comparison only: never a floor, ceiling, fallback or veto);
  tolerances            the Q01 tolerances record (arena.d9.q01-tolerances.v2 / v3) for the checks Q01 supports, and an UNSUPPORTED
                        list for the rest (never silently dropped);
  verdict               COMPILED | COMPILED_PARTIAL | REFUSED (INFEASIBLE / STATISTICAL_POWER with numbers, or an input refusal).

Variance. Every sampled check's variance is max(the parametric model, the MEASURED variance of the same window-level estimator at the
judged window lengths over the pooled Gate-A evidence, upper 95 % CI end): this carries drift, burstiness, over-dispersion and
histogram interpolation. The compiler refuses (INFEASIBLE, with numbers) when the variance-time curve V(T) T does not plateau over
T/2 .. 4T, when the batch-means IAT of a statistic's unit series does not agree across aggregation levels or the evidence spans < K_TAU
IATs, when the effective-block OBM dof is < K_REP - 1, or when a judged window spans < N_EFF_MIN IATs (policy constants, sha-pinned).
Episode-vs-Gate-A guard checks turn a departure of the episode baseline from the Gate-A distribution into INCONCLUSIVE (the Gate-A
representativeness assumption). Var(window - baseline) is bounded by
V(T_window) + V(T_baseline) (non-negative healthy covariance; tested on drifting and bursty simulated worlds).

Effect bar (non-inferiority). An effect criterion tests H0: delta <= b (b = the policy minimum effect: the policy fraction rho = 0.5
of the INJECTED nominal mechanism effect, for every family) against the nominal effect: a partial injection (delta <= b) passes with probability
<= alpha; a full injection passes with probability >= the criterion's power. This changes the meaning of EFFECT against V1 (V1: an
absolute bar such as 0.25; here: significantly more than half of what the mechanism injects in this world).

Thresholds are computed at the minimum compiled windows: for counter / histogram statistics a longer realized window lowers both error
rates (each sd falls with n); for the queue max-gauges the union over samples is taken at the class-S MAXIMUM window instead (a
max-gauge's false-alarm rate grows with the window length).

What is controlled, exactly (for the stated models, at the pessimistic CI ends of the measured inputs):
  (1) rejection family: P(any rejection check rejects | every rejection-family null true) <= alpha_R (Bonferroni: fixed per-check
      critical values at alpha_R / m; equal to Holm's first step at the disposition level; no step-down is applied or claimed);
  (2) effect family (intersection-union): P(every effect criterion passes | the effect is at most the partial-injection boundary on any
      criterion) <= alpha_A (each criterion at alpha_A);
  (3) power: each rejection check detects its alternative with probability >= power; each effect criterion passes a full injection
      with probability >= 1 - (1 - power) / k (jointly >= power).
  NOT controlled: the probability that a VALID fault episode is rejected is not alpha: it is bounded only by alpha_R + (1 - power).
"""
import math
import re
import statistics

from . import common, derive, science_policy as sp

SCHEMA = common.schema('acceptance')
TOL_SCHEMA = {'v2': ('arena.d9.q01-tolerances.v2', 'arena.d9.q01.v2'), 'v3': ('arena.d9.q01-tolerances.v3', 'arena.d9.q01.v3')}
# q01/tolerances.go Metrics: the closed metric catalogue the Go evaluator accepts.
Q01_METRICS = ('target_http_p95_delta_s', 'target_non2xx_ratio_delta', 'ns_non2xx_ratio_delta', 'slot_op_rate_ratio',
               'slot_datastore_p95_delta_s', 'slot_queue_depth_growth', 'target_pod_replaced')
KIND = dict(derive.METRIC_KIND)
# The I10 slot_lock_wait_fraction definition: slot ops above le = 0.25 s (intervention.LockWaitThreshold 250 ms). A metric definition
# from the interface catalogue (the bucket bound the share is counted at), not an acceptance value.
LOCK_WAIT_S = 0.25
# which statistic shows recovery for each mechanism (structural, not a number): the same signal as the effect, or the target's own
# service for a crash
DEFAULT_RECOVERY = {'F01': ['target_non2xx_ratio_delta'], 'F02': ['target_http_p95_delta_s'], 'F03': ['target_non2xx_ratio_delta'],
                    'F04': ['slot_lock_timeout_rate', 'slot_lock_wait_fraction', 'ns_non2xx_ratio_delta'],
                    'F05': ['slot_datastore_p95_delta_s'],
                    'F06': ['target_non2xx_ratio_delta'], 'F07': ['slot_queue_depth_growth'], 'F08': ['slot_queue_consume_rate_ratio'],
                    'F09': ['slot_datastore_p95_delta_s']}
QUEUE_FAMILIES = ('F07', 'F08')
REFUSAL_CLASSES = ('POST_FREEZE_INPUT', 'NOT_PRE_INJECTION', 'POLICY', 'MEASUREMENT_INCOMPLETE', 'MECHANISM_UNDECLARED', 'BOUNDS',
                   'STATISTICAL_POWER', 'INPUT')

# V1 Q01 class-B values: COMPARISON LABELS ONLY (v1_reference). Nothing reads them to set, floor, cap or veto a derived value; a test
# proves that replacing this table changes no compiled value.
V1_RECORDS = {'C12-Q01-v2': 'ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b',
              'C13-Q01-v3': '14e9fc63b7a14891351ab4a1120a393513da08c14e48f4491bd2986dd6de77a5'}
V1_REFERENCE = {
    'pre_injection.non2xx_abs_delta': 0.005, 'pre_injection.p95_rel_delta': 0.25, 'pre_injection.queue_depth_add': 5,
    'post_recovery.non2xx_abs_delta': 0.01, 'post_recovery.p95_rel_delta': 0.25, 'post_recovery.queue_depth_add': 5,
    'baseline.max_non2xx_ratio': 0.05, 'baseline.max_queue_depth': 5, 'baseline.min_requests_per_second': 0.5,
    'telemetry.min_samples': 4, 'telemetry.max_gap_seconds': 15, 'timing.min_baseline_seconds': 120,
    'timing.min_pre_injection_seconds': 60, 'timing.pre_injection_seconds': 180, 'timing.min_effect_seconds': 20,
    'timing.min_recovery_seconds': 20, 'timing.min_gate_a_gap_seconds': 120, 'recovery_observation.start_offset_seconds': 20,
    'queue_drain.drain_seconds': 20,
    'effect.F01.target_pod_replaced': 1, 'effect.F02.target_http_p95_delta_s': 0.24, 'effect.F03.target_non2xx_ratio_delta': 0.25,
    'effect.F04.slot_op_rate_ratio': 0.765, 'effect.F04.ns_non2xx_ratio_delta': 0.22, 'effect.F05.slot_datastore_p95_delta_s': 0.24,
    'effect.F06.target_non2xx_ratio_delta': 0.12, 'effect.F07.slot_queue_depth_growth': 14, 'effect.F08.slot_queue_depth_growth': 29,
    'effect.F09.slot_datastore_p95_delta_s': 0.21,
    'recovery.F01.target_non2xx_ratio_delta': 0.05, 'recovery.F02.target_http_p95_delta_s': 0.1,
    'recovery.F03.target_non2xx_ratio_delta': 0.05, 'recovery.F04.slot_op_rate_ratio': 0.8, 'recovery.F04.ns_non2xx_ratio_delta': 0.01,
    'recovery.F05.slot_datastore_p95_delta_s': 0.1, 'recovery.F06.target_non2xx_ratio_delta': 0.05,
    'recovery.F07.slot_queue_depth_growth': 2.5, 'recovery.F08.slot_queue_depth_growth': 2.5, 'recovery.F09.slot_datastore_p95_delta_s': 0.1}
# Go constant that caps a record value (q01 AnchoredRecoveryCriteria F-POD-CRASH <= 0.05): a V1 number in Go; a derived value above it
# cannot be encoded and is listed UNSUPPORTED (never clamped to it: that would make a V1 number a ceiling).
GO_ANCHORED_CAP = 0.05


class AcceptanceError(ValueError):
    pass


COMPILER_MODULES = ('acceptance.py', 'science_policy.py', 'derive.py', 'contract_builder.py', 'attempts.py', 'tools/contract_cli.py')


def compiler_identity():
    """The code identity of the derived-acceptance compiler (review N-1): sha256 of each A-owned module, pinned in every record."""
    import os
    here = os.path.dirname(os.path.abspath(__file__))
    out = {m: common.sha256_file(os.path.join(here, m)) for m in COMPILER_MODULES if os.path.exists(os.path.join(here, m))}
    return {'modules': out, 'sha256': common.sha256_obj(out)}


ND = statistics.NormalDist()


def z(p):
    return ND.inv_cdf(p)


def Phi(x):
    if x == math.inf:
        return 1.0
    if x == -math.inf:
        return 0.0
    return ND.cdf(x)


def _num(x):
    return isinstance(x, (int, float)) and not isinstance(x, bool) and math.isfinite(x)


def _val(x):
    return x.get('value') if isinstance(x, dict) else x


def _sig(x, up=True):
    """6 significant digits, rounded in the direction given (outward for a tolerance)."""
    if not _num(x) or x == 0:
        return x
    e = math.floor(math.log10(abs(x))) - 5
    m = x / 10 ** e
    m = math.ceil(m - 1e-9) if up else math.floor(m + 1e-9)
    return float('%.6g' % (m * 10 ** e))


# ---------------------------------------------------------------- measured view (pessimistic ends)

def measured_view(measured):
    """Flatten a derive.measure_v2 'measured' block into the quantities the compiler uses, each at its point value and at the CI end
    that makes a requirement more demanding. Missing autocorrelation / dispersion is a refusal (no default)."""
    M = measured
    v = lambda k: (M.get(k) or {}).get('value') if isinstance(M.get(k), dict) else None  # noqa: E731
    ci = lambda k, i: ((M.get(k) or {}).get('ci') or [None, None])[i] if isinstance(M.get(k), dict) else None  # noqa: E731
    why = []
    out = {'step': v('base_step_s'), 'dl': v('scrape_interval_s'), 'gap_q': v('scrape_gap_q'),
           'gap_max': (M.get('scrape_gap_q') or {}).get('max', v('scrape_gap_q')), 'miss': v('missed_scrape_rate') or 0.0,
           'series': {}}
    for k in ('step', 'dl', 'gap_q'):
        if not _num(out[k]) or out[k] <= 0:
            why.append('measured %s missing' % k)
    for s in ('target', 'namespace', 'slot', 'queue'):
        if '%s.rate' % s not in M:
            continue
        d = {'rate': v('%s.rate' % s), 'rate_lo': ci('%s.rate' % s, 0), 'rate_hi': ci('%s.rate' % s, 1)}
        d['rate_lo'] = d['rate'] if d['rate_lo'] is None else d['rate_lo']
        d['rate_hi'] = d['rate'] if d['rate_hi'] is None else d['rate_hi']
        D, tau = M.get('%s.dispersion' % s), M.get('%s.tau' % s)
        if not isinstance(D, dict) or not isinstance(tau, dict):
            why.append('%s: dispersion and autocorrelation (tau) must be measured (no default is assumed)' % s)
            continue
        # under-dispersion (D < 1) is never credited: the inflation used is max(1, D) (conservative for both error rates)
        d['D'] = max(1.0, (D.get('ci') or [None, D['value']])[1] or D['value'])
        d['tau'] = max(1.0, (tau.get('ci') or [None, tau['value']])[1] or tau['value'])
        d['D_point'], d['D_lo'] = D['value'], (D.get('ci') or [D['value']])[0]
        # rate CI with the measured dispersion x autocorrelation (review m-2), 95 % two-sided
        N = (M['%s.rate' % s].get('n') or 0)
        if N > 0 and d['rate'] and d['rate'] > 0:
            Tt = N / d['rate']
            hw = z(0.975) * math.sqrt(d['D'] * d['tau'] * N) / Tt
            d['rate_lo'], d['rate_hi'] = min(d['rate_lo'], max(0.0, d['rate'] - hw)), max(d['rate_hi'], d['rate'] + hw)
        te = M.get('%s.tau_errors' % s)
        d['tau_err'] = max(d['tau'], ((te.get('ci') or [None, te['value']])[1] or te['value']) if isinstance(te, dict) else d['tau'])
        if '%s.p0' % s in M:
            p = M['%s.p0' % s]
            d['p0'] = p['value']
            d['p0_hi'] = (p.get('ci') or [None, p['value']])[1]
            d['p0_hi'] = max(d['p0_hi'], p['value'])
            ph_ = M.get('%s.phi' % s) or {}
            d['phi'] = max(1.0, ((ph_.get('ci') or [None, ph_.get('value')])[1] or ph_.get('value') or 1.0))
        if '%s.p95' % s in M:
            d['p95'] = v('%s.p95' % s)
            d['in_inf'] = bool(M['%s.p95' % s].get('in_inf'))
            d['bucket'] = M['%s.p95' % s].get('bucket')
            den = M['%s.p95_density' % s]
            d['f_lo'] = (den.get('ci') or [den['value']])[0]
            d['w'] = den.get('bucket_width_s')
            ph = M.get('%s.p95_phi' % s) or {'value': 1.0, 'provenance': 'ESTIMATE'}
            d['phi_q'] = max(1.0, (ph.get('ci') or [None, ph['value']])[1] or ph['value'])
            d['phi_q_measured'] = ph.get('provenance') == 'MEASURED'
            d['le'] = M.get('%s.latency_le' % s)
            d['cum'] = M.get('%s.latency_cum' % s)
            d['lat_max'] = v('%s.latency_max_s' % s)
        if s == 'slot' and d.get('cum'):
            cum = {(math.inf if k in ('+Inf', 'inf', 'Inf') else float(k)): float(c) for k, c in d['cum'].items()}
            tot = cum.get(math.inf)
            at = [c for le, c in cum.items() if abs(le - LOCK_WAIT_S) < 1e-12]
            if tot and at:
                k_above = tot - at[0]
                wci = derive.measurement.wilson(int(round(k_above)), int(round(tot)))
                d['lock_p0'] = (k_above + 0.5) / (tot + 1)
                d['lock_p0_hi'] = max(d['lock_p0'], wci[1])
        out['series'][s] = d
    if 'namespace' not in out['series']:
        why.append('namespace series not measured')
    q = out['series'].get('queue')
    if q is not None:
        q['depth_samples'] = M.get('queue.depth_samples') or []
        q['depth_max'] = v('queue.depth_max') or 0.0
        q['handler_hi'] = ci('queue.handler_mean_s', 1) if ci('queue.handler_mean_s', 1) is not None else v('queue.handler_mean_s')
        q['handler_lo'] = ci('queue.handler_mean_s', 0) if ci('queue.handler_mean_s', 0) is not None else v('queue.handler_mean_s')
    t, ns = out['series'].get('target'), out['series'].get('namespace')
    if t and ns and ns['rate_hi'] > 0:
        out['target_share'] = t['rate_lo'] / ns['rate_hi']
    sk = M.get('clock_skew_s')
    out['skew'] = _val(sk)
    if not _num(out['skew']) or out['skew'] <= 0:
        why.append('clock_skew_s (measured or declared clock-skew bound) is required')
    return out, why


def bucket_width(sd, x):
    """Width of the histogram bucket that holds latency x (seconds); inf beyond the last finite bound or with no layout."""
    le = sd.get('le')
    if le:
        fin = sorted(float(b) for b in le if b not in ('+Inf', 'inf', 'Inf') and math.isfinite(float(b)))
        prev = 0.0
        for b in fin:
            if x <= b + 1e-15:
                return b - prev
            prev = b
        return math.inf
    lo, hi = (sd.get('bucket') or [None, None])
    if lo is not None and hi is not None and lo <= x <= hi:
        return hi - lo
    return math.inf


# ---------------------------------------------------------------- windowed-statistic variance at the judged lengths (review B-1)

# The evidence-sufficiency constants are POLICY constants (review N-1): science_policy.DESIGN, frozen verbatim in the policy notes and
# so pinned by the policy sha; acceptance reads them through science_policy.params(). Justifications: science_policy.DESIGN_WHY.


def _layout(le):
    fin = sorted(float(b) for b in (le or []) if b not in ('+Inf', 'inf', 'Inf') and math.isfinite(float(b)))
    return fin


def _cum_arr(m, fin):
    """A cumulative bucket map {le: count} -> cumulative counts at the layout bounds + total (monotone; missing bounds carried)."""
    pts = sorted(((math.inf if k in ('+Inf', 'inf', 'Inf') else float(k)), float(v)) for k, v in m.items())
    out, j, run = [], 0, 0.0
    for b in fin + [math.inf]:
        while j < len(pts) and pts[j][0] <= b + 1e-15:
            run = max(run, pts[j][1])
            j += 1
        out.append(run)
    return out


def _q_from_cum(cum, fin, q):
    tot = cum[-1]
    if tot <= 0:
        return None
    rank = q * tot
    prev_b, prev_c = 0.0, 0.0
    for b, c in zip(fin + [math.inf], cum):
        if c >= rank:
            if math.isinf(b):
                return None
            return prev_b + (b - prev_b) * ((rank - prev_c) / (c - prev_c) if c > prev_c else 0.0)
        prev_b, prev_c = b, c
    return None


def _mvar(xs):
    if len(xs) < 2:
        return math.nan
    m = sum(xs) / len(xs)
    return sum((x - m) ** 2 for x in xs) / (len(xs) - 1)


class WinStats:
    """Window-level statistics over the pooled healthy Gate-A segments, for any judged length (review B-1, B-1 re-review):

      variance      the measured variance of the same estimator Q01 applies (ratio of counts, interpolated histogram p95, share above a
                    bucket bound, log window rate) at the judged length T, taken as max(V(T), V(2T) 2, V(4T) 4) (variance-time: memory
                    between T and 4T raises it) plus the between-segment variance of the segment means when segments are pooled;
      plateau       V(T') T' must plateau over T' in {T/2, T, 2T, 4T} (no increase beyond the policy tolerance), else INFEASIBLE:
                    memory longer than the judged window is not measurable;
      memory        the IAT of the statistic's unit series by batch means at aggregation levels a = 1, 2, 4, ... (>= 20 batches each):
                    the estimate must agree (plateau) across the last levels, else INFEASIBLE; count noise cannot dilute it, because
                    aggregation removes the white component;
      dof           effective blocks of length max(T, 2 tau) per segment, overlapping-batch-means dof 1.5 x (blocks - 1) (Meketon &
                    Schmeiser: OBM variance ratio 2 / 3), >= K_REP - 1, else INFEASIBLE.

    Assumption (stated in r6): the Gate-A world is representative of the episode (same regime); the episode-vs-Gate-A guard checks
    turn a departure into INCONCLUSIVE."""

    def __init__(self, raw, layouts, q=0.95, pp=None):
        self.step = float(raw['step_s'])
        self.segs = raw['segments']
        self.fin = {w: _layout(le) for w, le in (layouts or {}).items()}
        self.q = q
        self.pp = pp or {}
        self._cache = {}
        self._units = {}

    def total_windows(self):
        return sum(s['n'] for s in self.segs)

    def _series(self, stat, which):
        out = []
        for s in self.segs:
            if stat == 'ratio':
                d = s.get(which)
                if not d:
                    return None
                out.append(list(zip(d['requests'], d['errors'])))
            elif stat in ('p95', 'frac'):
                lw = (s.get('latency_windows') or {}).get(which)
                fin = self.fin.get(which)
                if not lw or not fin:
                    return None
                out.append([_cum_arr(m, fin) for m in lw])
            elif stat == 'lograte':
                xs = s.get('slot_ops') if which == 'slot' else (s.get('queue') or {}).get('consumed') if which == 'queue' else \
                    (s.get(which) or {}).get('requests')
                if not xs:
                    return None
                out.append(list(xs))
        return out

    def values(self, stat, which, k):
        """Per segment: the window-level statistic over overlapping placements (stride k / 8) of k base windows."""
        key = (stat, which, k)
        if key in self._cache:
            return self._cache[key]
        ser = self._series(stat, which)
        if ser is None:
            self._cache[key] = None
            return None
        per, stride = [], max(1, k // 8)
        for seg in ser:
            n, vals = len(seg), []
            if n >= k:
                if stat == 'ratio':
                    pr, pe = [0.0], [0.0]
                    for r, e in seg:
                        pr.append(pr[-1] + r)
                        pe.append(pe[-1] + e)
                    for i in range(0, n - k + 1, stride):
                        rr = pr[i + k] - pr[i]
                        if rr > 0:
                            vals.append((pe[i + k] - pe[i]) / rr)
                elif stat == 'lograte':
                    p = [0.0]
                    for c in seg:
                        p.append(p[-1] + c)
                    for i in range(0, n - k + 1, stride):
                        vals.append(math.log((p[i + k] - p[i] + 0.5) / k))
                else:
                    fin = self.fin[which]
                    pref = [[0.0] * (len(fin) + 1)]
                    for c in seg:
                        pref.append([a + b for a, b in zip(pref[-1], c)])
                    jj = [t for t, b in enumerate(fin) if abs(b - LOCK_WAIT_S) < 1e-12]
                    for i in range(0, n - k + 1, stride):
                        cum = [a - b for a, b in zip(pref[i + k], pref[i])]
                        if stat == 'p95':
                            x = _q_from_cum(cum, fin, self.q)
                            if x is not None:
                                vals.append(x)
                        elif jj and cum[-1] > 0:
                            vals.append((cum[-1] - cum[jj[0]]) / cum[-1])
            per.append((n, vals))
        self._cache[key] = per
        return per

    def _v(self, stat, which, T):
        """(V(T) about the pooled mean, between-segment variance, mean, number of segments with values) or None."""
        k = max(1, int(round(T / self.step)))
        per = self.values(stat, which, k)
        if per is None:
            return None
        allv = [x for _, vals in per for x in vals]
        if len(allv) < 3:
            return None
        means = [sum(v) / len(v) for _, v in per if v]
        vb = _mvar(means) if len(means) >= 2 else 0.0
        return _mvar(allv), (vb if math.isfinite(vb) else 0.0), sum(allv) / len(allv), len(means)

    def var_hi(self, stat, which, T, ci):
        """The variance of the window-level statistic at length T (upper CI end) under the plateau, memory and dof rules, or (None,
        reason). Returns also the reference mean and its variance (the episode-vs-Gate-A guard)."""
        key = ('vh', stat, which, round(T, 6))
        if key in self._cache:
            return self._cache[key]
        pp = self.pp
        tu = self.tau(stat, which, ci)
        if tu is None:
            r = (None, '%s %s per-window evidence not measured' % (which, stat))
            self._cache[key] = r
            return r
        if not tu['resolved']:
            r = (None, 'the memory of the %s %s statistic is not resolved: batch-means IAT %.1f windows (levels %s) does not plateau or '
                       'the evidence spans < K_TAU = %d IATs' % (which, stat, tu['tau_hi'], tu['levels'], pp['K_TAU']))
            self._cache[key] = r
            return r
        lv = {}
        for f in (0.5, 1.0, 2.0, 4.0):
            r_ = self._v(stat, which, T * f)
            if r_ is not None:
                lv[f] = r_
        if 1.0 not in lv or 4.0 not in lv:
            r = (None, 'Gate-A evidence (%.0f s) cannot measure the %s %s variance-time curve to 4 x %.0f s (plateau test, review B-1)' % (
                self.total_windows() * self.step, which, stat, T))
            self._cache[key] = r
            return r
        q = {f: lv[f][0] * f for f in lv}                    # V(T') T' / T
        L = self.total_windows() * self.step
        dof = {f: max(1.0, pp['OBM_DOF'] * (L / (T * f) - 1)) for f in lv}
        f0 = max((f for f in (0.5, 1.0) if f in q), key=lambda f: q[f])
        rise, sig = 1.0, 1.0
        for f in (2.0, 4.0):
            if f in q and q[f0] > 0:
                r_ = q[f] / q[f0]
                # significant rise only: the ratio of two variance estimates with dof (dof_f, dof_0) is compared after dividing by
                # its 95 % sampling spread (chi-square bound on the F quantile)
                F95 = (derive.chi2_quantile(0.95, dof[f]) / dof[f]) / (derive.chi2_quantile(0.05, dof[f0]) / dof[f0])
                rise, sig = max(rise, r_), max(sig, r_ / F95)
        if sig > pp['PLATEAU_TOL']:
            r = (None, 'the %s %s variance-time curve V(T) T rises significantly, by %.2f x (%.2f x beyond its 95 %% sampling spread) from '
                       '%.0f s to 4 x %.0f s (> %.2f): memory longer than the judged window, its variance is not measurable' % (
                           which, stat, rise, sig, T * f0, T, pp['PLATEAU_TOL']))
            self._cache[key] = r
            return r
        v_used = max(lv[1.0][0], q.get(2.0, 0.0), q[4.0])
        blk = max(T, 2 * tu['tau_hi'] * self.step)
        per_T = self.values(stat, which, max(1, int(round(T / self.step))))
        nblk = sum(n * self.step / blk for n, _ in per_T)
        nu_obm = pp['OBM_DOF'] * (nblk - 1)
        # re-review #3 B-1 residual (tail diagnostic): heavy-tailed / compound-Poisson window statistics make the sample variance far
        # noisier than the chi-square CI assumes. Var(s^2) / sigma^4 = 2 / nu + kappa / blocks (kappa = excess kurtosis of the window
        # statistic at T, pooled placements, >= 0), so the dof is nu_eff = 1 / (1 / nu + kappa / (2 blocks)); it governs the CI and
        # the K_REP dof floor
        allv = [x for _, vals in per_T for x in vals]
        mu_ = sum(allv) / len(allv)
        m2 = sum((x - mu_) ** 2 for x in allv) / len(allv)
        m4 = sum((x - mu_) ** 4 for x in allv) / len(allv)
        kappa_hat = (m4 / (m2 * m2) - 3.0) if m2 > 0 else 0.0
        # only SIGNIFICANT excess kurtosis counts: the sample kurtosis of ~10 effective blocks has sd ~ sqrt(24 / blocks) (1.5 at 10
        # blocks) under normality, so kappa = max(0, kappa_hat - TAU_TREND x sqrt(24 / blocks)) (one-sided 5 %, the frozen TAU_TREND)
        kappa = max(0.0, kappa_hat - pp['TAU_TREND'] * math.sqrt(24.0 / max(nblk, 1.0)))
        nu = 1.0 / (1.0 / max(nu_obm, 1e-9) + kappa / (2.0 * max(nblk, 1e-9))) if nu_obm > 0 else nu_obm
        # D-STAT-6a (re-review #5): the tail-shape screen uses the UNSHRUNK point estimate kappa_hat (the shrunk kappa let kappa 4-8
        # worlds through 60-80 % of the time at 40-60 blocks); the shrunk kappa only corrects the variance dof above
        if kappa_hat > pp['KURTOSIS_MAX']:
            r = (None, 'D-STAT-6a: the %s %s window statistic at %.0f s has excess kurtosis %.2f > KURTOSIS_MAX = %g (point estimate, '
                       'no shrinkage): its tail is not normal, so the normal critical value is not valid (tail shape; INFEASIBLE)' % (
                           which, stat, T, kappa_hat, pp['KURTOSIS_MAX']))
            self._cache[key] = r
            return r
        if nu < pp['K_REP'] - 1:
            r = (None, 'Gate-A evidence holds %.1f effective blocks of max(T, 2 tau) = %.0f s for the %s %s statistic (OBM dof %.1f, '
                       'window-statistic excess kurtosis %.2f, significant part %.2f: effective dof %.1f < K_REP - 1 = %d): the windowed '
                       'variance at %.0f s is not measurable' % (nblk, blk, which, stat, nu_obm, kappa_hat, kappa, nu, pp['K_REP'] - 1, T))
            self._cache[key] = r
            return r
        vbetw = lv[1.0][1]
        vhi = v_used * nu / derive.chi2_quantile(1 - ci, nu) + vbetw
        r = ({'V': lv[1.0][0], 'V_used': v_used, 'V_hi': vhi, 'V_between': vbetw, 'nu': nu, 'nu_obm': nu_obm, 'kurtosis': kappa_hat, 'kurtosis_significant': kappa,
              'blocks': nblk, 'T': T, 'rise': rise,
              'mean': lv[1.0][2], 'V_ref': vhi / max(nblk, 1.0), 'tau_hi': tu['tau_hi']}, None)
        self._cache[key] = r
        return r

    def _unit(self, stat, which, seg):
        if stat == 'ratio':
            return [[float(e) for r, e in seg], [float(r) for r, e in seg]]
        if stat == 'lograte':
            return [[float(c) for c in seg]]
        fin = self.fin[which]
        jj = [t for t, b in enumerate(fin) if abs(b - LOCK_WAIT_S) < 1e-12]
        u = []
        for c in seg:
            tot = c[-1]
            if not tot > 0:
                # a base window with ZERO observations has no latency / share value: it is DROPPED from the unit series (as the V2
                # evaluator does), never entered as 0.0 (a spurious outlier among log-latency values); spec v3 section 5.4
                continue
            if stat == 'frac':
                u.append((tot - c[jj[0]]) / tot if jj else 0.0)
                continue
            s, prev, pb = 0.0, 0.0, 0.0
            for b, cc in zip(fin, c[:-1]):
                s += (cc - prev) * math.log(max(1e-6, (pb + b) / 2))
                prev, pb = cc, b
            s += (tot - prev) * math.log(max(1e-6, pb))
            u.append(s / tot)
        return [u]

    def tau(self, stat, which, ci):
        """Batch-means IAT of the statistic's unit series at aggregation levels a = 1, 2, 4, ... (>= 20 batches pooled over segments):
        tau(a) = a Var(batch means) / Var(x). Resolved when the last two levels agree within PLATEAU_TOL and the evidence spans
        >= K_TAU tau; tau_hi = the largest level estimate x its CI factor."""
        key = (stat, which)
        if key in self._units:
            return self._units[key]
        ser = self._series(stat, which)
        if ser is None:
            self._units[key] = None
            return None
        zz = z(1 - (1 - ci) / 2)
        units = [self._unit(stat, which, seg) for seg in ser]
        N = sum(len(u[0]) for u in units)
        recs = []
        for comp in range(len(units[0])):
            xs = [u[comp] for u in units]
            v1 = _mvar([v for x in xs for v in x])
            if not (v1 > 0):
                continue
            levels, a = [], 1
            while True:
                bm = [sum(x[i:i + a]) / a for x in xs for i in range(0, len(x) - a + 1, a)]
                if len(bm) < 20:
                    break
                levels.append((a, a * _mvar(bm) / v1, len(bm)))
                a *= 2
            if len(levels) < 3:
                recs.append({'tau_hi': math.inf, 'agree': False, 'levels': [(l[0], round(l[1], 3)) for l in levels]})
                continue
            (_, ta, na), (_, tb, _), (_, tc, nc) = levels[-3:]
            # resolved only when the IAT stops rising: the last doubling within PLATEAU_TOL, and no SIGNIFICANT sustained rise over the
            # last two doublings (strictly increasing, and the rise exceeds TAU_TREND_Z sampling sds of the difference of the two
            # batch-means estimates, relative sd sqrt(2 / batches) each): a still-rising curve is unresolved memory
            sd_d = math.sqrt(2.0 / nc * tc * tc + 2.0 / na * ta * ta)
            agree = levels[-1][1] <= self.pp['PLATEAU_TOL'] * max(levels[-2][1], 1.0) and not (
                ta < tb < tc and tc - ta > self.pp['TAU_TREND'] * sd_d)
            tmax = max(1.0, max(t for _, t, _ in levels))
            recs.append({'tau_hi': tmax * (1 + zz * math.sqrt(2.0 / levels[-1][2])), 'agree': agree,
                         'levels': [(a_, round(t_, 3)) for a_, t_, _ in levels]})
        bad = [r for r in recs if not r['agree']]
        worst = bad[0] if bad else (max(recs, key=lambda r: r['tau_hi']) if recs else {'tau_hi': 1.0, 'agree': True, 'levels': []})
        out = dict(worst, N=N, resolved=bool(worst['agree']) and N >= self.pp['K_TAU'] * worst['tau_hi'])
        self._units[key] = out
        return out


def _emp(cx, stat, which, Tw, Tb):
    """Measured windowed variances (upper CI ends) of the statistic at the window and baseline lengths under WinStats' plateau,
    memory and dof rules, plus N_EFF_MIN; a failure result when the evidence cannot support them. Var(window - baseline) <= V(Tw) +
    V(Tb) (healthy covariance >= 0; stated assumption, tested on drifting / bursty / regime worlds)."""
    ws = cx.WS
    if ws is None:
        return None, _res(False, why='no per-window pre-injection evidence (raw series) for the windowed variance', cls='MEASUREMENT_INCOMPLETE')
    out = {}
    for nm, T in (('w', Tw), ('b', Tb)):
        v, why = ws.var_hi(stat, which, T, cx.pp['ci'])
        if v is None:
            return None, _res(False, why=why, cls='STATISTICAL_POWER')
        if T / (v['tau_hi'] * ws.step) < cx.pp['N_EFF_MIN']:
            return None, _res(False, why='a %.0f s window spans %.1f IATs of the %s %s statistic (< N_EFF_MIN = %d): long memory, the '
                              'windowed statistic is not normal' % (T, T / (v['tau_hi'] * ws.step), which, stat, cx.pp['N_EFF_MIN']),
                              cls='STATISTICAL_POWER')
        out[nm] = v
    return {'Vw': out['w']['V_hi'], 'Vb': out['b']['V_hi'], 'tau_hi': out['w']['tau_hi'], 'nu_w': out['w']['nu'], 'nu_b': out['b']['nu'],
            'rule': 'measured variance of the window-level %s at %.0f s and %.0f s over the pooled Gate-A evidence: max(V(T), variance-time '
                    'at 2T, 4T) + between-segment, upper %g CI at OBM effective-block dof %.1f / %.1f; variance-time rise %.2f / %.2f; '
                    'batch-means IAT %.2f windows; Var(delta) <= V(Tw) + V(Tb)' % (
                        stat, Tw, Tb, cx.pp['ci'], out['w']['nu'], out['b']['nu'], out['w']['rise'], out['b']['rise'],
                        out['w']['tau_hi'])}, None


# ---------------------------------------------------------------- per-check statistics

def _n(sd, T, assurance):
    mu = sd['rate_lo'] * T
    return derive.lower_count(mu, sd['D'] * sd['tau'], assurance)


def _kup(a, p0, n, infl):
    """Smallest count k with P(K > k) <= a, K ~ quasi-Poisson(mean p0 n, variance infl x mean)."""
    if n <= 0:
        return math.inf
    mu = p0 * n / infl
    if mu > 200:            # derive.poisson_quantile underflows exp(-mu) for large mu: Wilson-Hilferty-type normal bound (+ skew term)
        zz = z(1 - a)
        return infl * (mu + zz * math.sqrt(mu) + (zz * zz + 2) / 6 + 1)
    return infl * derive.poisson_quantile(1 - a, mu)


def _res(ok, **kw):
    kw['ok'] = bool(ok)
    return kw


class Ctx:
    def __init__(self, MV, req, pp, fam, alpha_i, pi_R, pi_A, mech, alpha_e, policy, WS=None, bounds=None, k_guard=3):
        self.MV, self.req, self.pp, self.fam, self.alpha_i, self.pi_R, self.pi_A, self.mech = MV, req, pp, fam, alpha_i, pi_R, pi_A, mech
        self.alpha_e, self.policy, self.WS, self.bounds, self.k_guard = alpha_e, policy, WS, bounds or {}, k_guard

    def s(self, name):
        return self.MV['series'].get(name)


def _policy_term(cx, metric, baseline=None, effect_window_s=None):
    """(policy term b, nominal record, entry, failure): the policy's minimum_effect entry (single source, shared with the family
    adapters) applied to the nominal mechanism effect or to the measured baseline quantity it names. For an effect check b is the
    non-inferiority boundary (H0: delta <= b, a partial injection); for a recovery check it is the minimum residual (H1)."""
    e = sp.entry(cx.policy, cx.fam, metric)
    if e is None:
        return None, None, None, _res(False, why='science policy %s declares no minimum_effect.%s.%s: no minimum effect, INFEASIBLE' % (
            cx.policy.get('policy_id'), cx.fam, metric), cls='POLICY')
    try:
        nom = sp.nominal_effect(cx.fam, metric, cx.mech, _mv_for_mech(cx.MV), effect_window_s=effect_window_s, q=cx.pp['q'])
    except sp.MechanismError as ex:
        return None, None, None, _res(False, why=str(ex), cls='MECHANISM_UNDECLARED')
    b = sp.policy_term(e, nom['value'], baseline)
    if b is None:
        return None, None, None, _res(False, why='the baseline quantity %s of minimum_effect.%s.%s is not measured' % (
            e.get('baseline_quantity'), cx.fam, metric), cls='MEASUREMENT_INCOMPLETE')
    ent = {'form': e['form'], 'value': e['value'], 'baseline_quantity': e.get('baseline_quantity'), 'formula': e['justification']['formula']}
    return b, nom, ent, None


def _mde_rec(value, binding, terms, ent=None, h0=None):
    m = {'value': value, 'binding': binding, 'terms': terms}
    if ent:
        m['policy_entry'] = ent
    if h0 is not None:
        m['h0_boundary'] = h0
    return m


def _betacf(a, b, x):
    """Continued fraction of the regularized incomplete beta function (modified Lentz)."""
    tiny, qab, qap, qam = 1e-300, a + b, a + 1.0, a - 1.0
    c, d = 1.0, 1.0 - qab * x / qap
    d = 1.0 / (d if abs(d) > tiny else tiny)
    h = d
    for m in range(1, 100000):
        m2 = 2 * m
        aa = m * (b - m) * x / ((qam + m2) * (a + m2))
        d = 1.0 + aa * d
        d = 1.0 / (d if abs(d) > tiny else tiny)
        c = 1.0 + aa / c
        c = c if abs(c) > tiny else tiny
        h *= d * c
        aa = -(a + m) * (qab + m) * x / ((a + m2) * (qap + m2))
        d = 1.0 + aa * d
        d = 1.0 / (d if abs(d) > tiny else tiny)
        c = 1.0 + aa / c
        c = c if abs(c) > tiny else tiny
        de = d * c
        h *= de
        if abs(de - 1.0) < 1e-15:
            return h
    raise ArithmeticError('incomplete beta continued fraction did not converge (a=%g, b=%g, x=%g)' % (a, b, x))


def _betainc(a, b, x):
    """I_x(a, b), the regularized incomplete beta function (exact to ~1e-13; no normal approximation)."""
    if x <= 0:
        return 0.0
    if x >= 1:
        return 1.0
    lbt = math.lgamma(a + b) - math.lgamma(a) - math.lgamma(b) + a * math.log(x) + b * math.log1p(-x)
    if x < (a + 1) / (a + b + 2):
        return min(1.0, max(0.0, math.exp(lbt) * _betacf(a, b, x) / a))
    return min(1.0, max(0.0, 1.0 - math.exp(lbt) * _betacf(b, a, 1 - x) / b))


def _binom_cdf(k, n, p):
    """P(K <= k), K ~ Binomial(n, p), exact for every n: I_{1-p}(n - k, k + 1)."""
    n, k = int(round(n)), int(math.floor(k))
    if k < 0:
        return 0.0
    if k >= n or p <= 0:
        return 1.0
    if p >= 1:
        return 0.0
    return _betainc(n - k, k + 1, 1 - p)


def cp_upper(k, n, a):
    """One-sided Clopper-Pearson upper bound of a proportion at level a: the p with P(K <= k | n, p) = a (bisection)."""
    if k >= n:
        return 1.0
    lo, hi = k / n if n else 0.0, 1.0
    for _ in range(60):
        mid = (lo + hi) / 2
        lo, hi = (mid, hi) if _binom_cdf(k, n, mid) > a else (lo, mid)
        if hi - lo < 1e-12 * max(hi, 1e-9):
            break
    return hi


def _cp_crit(n_w, q, a):
    """Smallest k with P(K > k | Binomial(n_w, q)) <= a: the window rejects when K_w > k."""
    lo, hi = 0, n_w
    while lo < hi:
        mid = (lo + hi) // 2
        lo, hi = (mid + 1, hi) if 1 - _binom_cdf(mid, n_w, q) > a else (lo, mid)
    return lo


CP_GRID = 120                                             # baseline-count intervals of the exact power lower bound


def cp_test(n_w, n_b, p0, d, p1, a, infl=1.0):
    """The evaluator's exact baseline-relative binomial test (lead ruling, F binomial_upper / I10 1.6): H0 p_w <= p_B + d; U_B = the
    one-sided Clopper-Pearson upper bound of p_B at a / 2 from the baseline count K_B; reject when the window count K_w exceeds the
    Binomial(n_w, min(1, U_B + d)) upper a / 2 quantile; size <= a by the union bound.

    Power is computed under exactly this test, not at a plug-in baseline: K_B ~ Binomial(n_b, p0) and K_w ~ Binomial(n_w, p1) are
    independent, and power = sum_k P(K_B = k) * P(K_w > crit(k)). crit(k) rises with k, so P(K_w > crit(k)) falls with k; the sum is
    bounded below by grouping k into at most CP_GRID intervals and taking each interval's right end (and 0 outside the
    [1e-9, 1 - 1e-9] quantiles of K_B). The value reported is that lower bound, an exact-test power lower bound.

    iface 1.8 directional effective counts (D-1 / D-2; metrics.effective_counts 'binomial_upper'): n_w and n_b are RAW counts and
    infl the pinned inflation; the evaluator tests floor(k_w / infl) against Binomial(ceil(n_w / infl), min(1, U_B + d)) with U_B
    from ceil(k_B / infl) of floor(n_B / infl). The power model: the effective baseline count K_B ~ Binomial(floor(n_B / infl), p0)
    with U_B at K_B + 1 when infl > 1 (ceil(k_B / infl) <= K_B + 1: conservative), and K_w ~ Binomial(floor(n_w / infl), p1) against
    the critical count of Binomial(ceil(n_w / infl), q)."""
    from .iface import metrics as im
    e = im.effective_counts('binomial_upper', infl, k_w=0, n_w=n_w, k_b=0, n_b=n_b)
    n_b = max(1, int(e['n_b']))
    n_t = max(1, int(e['n_w']))                           # the evaluator's test n (ceil)
    n_w = max(1, int(im.eff_floor(n_w, infl)))            # the count support (floor)
    up = 1 if infl > 1 + 1e-12 else 0
    p0 = max(0.0, min(0.999, p0))

    def kq(u):                                            # the u-quantile of K_B
        lo, hi = 0, n_b
        while lo < hi:
            mid = (lo + hi) // 2
            lo, hi = (mid + 1, hi) if _binom_cdf(mid, n_b, p0) < u else (lo, mid)
        return lo
    k_lo, k_hi = kq(1e-9), kq(1 - 1e-9)
    step = max(1, int(math.ceil((k_hi - k_lo + 1) / CP_GRID)))
    power, prev_cdf, k, rows = 0.0, _binom_cdf(k_lo - 1, n_b, p0), k_lo, 0
    while k <= k_hi:
        k_end = min(k_hi, k + step - 1)
        cdf = _binom_cdf(k_end, n_b, p0)
        q = min(1.0, cp_upper(min(n_b, k_end + up), n_b, a / 2) + d)
        g = 1 - _binom_cdf(_cp_crit(n_t, q, a / 2), n_w, min(1.0, p1)) if q < 1 else 0.0
        power += max(0.0, cdf - prev_cdf) * g
        prev_cdf, k, rows = cdf, k_end + 1, rows + 1
    kb = min(n_b, int(round(p0 * n_b)) + up)
    ub = cp_upper(kb, n_b, a / 2)
    crit = _cp_crit(n_t, min(1.0, ub + d), a / 2)
    return {'U_B_at_expected_count': ub, 'baseline_count_expected': kb, 'critical_count_at_expected': crit,
            'critical_fraction_at_expected': crit / n_t, 'power': power, 'n_w': n_w, 'n_w_test': n_t, 'n_b': n_b, 'infl': infl,
            'rounding': 'iface 1.8 directional (k_w, n_b floor; n_w, k_b ceil)', 'p_baseline': p0, 'p_window': p1,
            'power_rule': 'exact: sum over K_B ~ Binomial(n_b, p_baseline) of P(K_w > crit(K_B)), K_w ~ Binomial(n_w, p_window); '
                          'lower bound over %d baseline-count intervals (right ends), tails beyond 1e-9 counted as 0' % rows,
            'rule': 'H0 p_w <= p_B + d; U_B = Clopper-Pearson upper of p_B at a/2; reject when K_w > the Binomial(n_w, '
                    'min(1, U_B + d)) upper a/2 quantile; size <= a (union bound)'}


def ratio_check(cx, chk, Tw, Tb):
    """non-2xx ratio / slot share statistics: stationarity (two-sided), recovery (one-sided <=), effect (non-inferiority >=),
    baseline level (<=). Variance = max(quasi-Poisson model, measured windowed variance at the judged lengths)."""
    sd = cx.s(chk['series'])
    frac = chk['kind'] == 'slot_fraction'
    if frac:
        if sd is None or sd.get('lock_p0_hi') is None:
            return _res(False, why='slot latency histogram with the %g s lock-wait bound not measured' % LOCK_WAIT_S,
                        cls='MEASUREMENT_INCOMPLETE')
    elif sd is None or 'p0_hi' not in sd:
        return _res(False, why='%s error ratio not measured' % chk['series'])
    p0 = max(0.0, min(0.999, sd['lock_p0_hi'] if frac else sd['p0_hi']))
    v0 = max(p0 * (1 - p0), 1e-12)
    # D-STAT-1: infl = the upper-CI phi x tau, rounded UP to 6 significant digits so that the pinned I4 n_effective_rule.inflation
    # and the compiler's effective counts floor(n / infl) use the identical number (the evaluator deflates k and n by it)
    infl = _sig(max(1.0, sd['D'] * sd['tau'] if frac else sd['phi'] * sd['tau_err']), up=True)
    scale = 1.0
    if frac and chk['metric'] == 'slot_lock_timeout_rate':
        try:
            scale = sp._pv(cx.mech, 'update_share')       # the share test runs on update attempts (update_share of the slot ops)
        except sp.MechanismError as ex:
            return _res(False, why=str(ex), cls='MECHANISM_UNDECLARED')
    n_w = _n(sd, Tw, cx.pp['assurance']) * scale
    n_b = _n(sd, Tb, cx.pp['assurance']) * scale
    if chk['series'] == 'namespace' and chk.get('guard_rate') is not None:
        n_b = min(n_b, chk['guard_rate'](Tb) * Tb)
    if n_w < 1 or n_b < 1:
        return _res(False, why='fewer than one op in a window', n_w=n_w, n_b=n_b)
    E, fail = _emp(cx, 'frac' if frac else 'ratio', 'slot' if frac else chk['series'], Tw, Tb)
    if fail:
        return fail
    test = chk['test']
    att = cx.pp['att']
    Vw0, Vb0 = max(infl * v0 / n_w, E['Vw']), max(infl * v0 / n_b, E['Vb'])
    common_ = dict(n_w=n_w, n_b=n_b, infl=infl, p0=p0, variance={'window': Vw0, 'baseline': Vb0, 'measured': E['rule']})
    if test == 'level':                                 # baseline.max_non2xx_ratio: p_b <= tol (the level, not a delta)
        a = cx.alpha_i
        se0 = math.sqrt(Vb0)
        thr = max(p0 + z(1 - a) * se0, _kup(a, p0, n_b, infl) / n_b)
        d = att * cx.MV.get('target_share', 0.0)
        p1 = min(1.0, p0 + d)
        se1 = math.sqrt(Vb0 + infl * max(0.0, p1 * (1 - p1) - v0) / n_b)
        pw = Phi((p0 + d - thr) / se1)
        return _res(pw >= cx.pi_R and thr < 1, threshold=thr, alpha=a, power=pw, power_required=cx.pi_R, se0=se0,
                    mde=_mde_rec(d, 'collateral', {'collateral': d}),
                    why=None if pw >= cx.pi_R else 'power %.3f < %.3f at the collateral departure %.4g' % (pw, cx.pi_R, d), **common_)
    se0 = math.sqrt(Vw0 + Vb0)
    nominal, ent = None, None
    if test == 'two':
        a = cx.alpha_i / 2
        thr = max(z(1 - a) * se0, _kup(a, p0, n_w, infl) / n_w, _kup(a, p0, n_b, infl) / n_b)
        d = att * cx.MV.get('target_share', 0.0)
        mde, pi = _mde_rec(d, 'collateral', {'collateral': d}), cx.pi_R
        if chk['id'].startswith('post_recovery') and sp.entry(cx.policy, cx.fam, 'ns_non2xx_ratio_delta') and \
                (sp.MDE_RULES.get(cx.fam) or {}).get('ns_non2xx_ratio_delta', {}).get('role') == 'recovery':
            b, nom, ent, fail = _policy_term(cx, 'ns_non2xx_ratio_delta')
            if fail:
                return fail
            d, nominal = b, nom['value']
            mde = _mde_rec(b, 'policy', {'policy': b}, ent)
        alt = d
    elif test == 'upper':
        a = cx.alpha_i
        thr = max(z(1 - a) * se0, _kup(a, p0, n_w, infl) / n_w)
        b, nom, ent, fail = _policy_term(cx, chk['metric'])
        if fail:
            return fail
        nominal, d, alt, pi = nom['value'], b, b, cx.pi_R
        mde = _mde_rec(b, 'policy', {'policy': b}, ent)
    else:                                               # effect: non-inferiority, H0 delta <= b (partial injection)
        a = cx.alpha_e
        b, nom, ent, fail = _policy_term(cx, chk['metric'])
        if fail:
            return fail
        nominal = nom['value']
        pb = min(1.0, p0 + b)
        se_b = math.sqrt(Vw0 + Vb0 + infl * max(0.0, pb * (1 - pb) - v0) / n_w)
        thr = max(b + z(1 - a) * se_b, (_kup(a, pb, n_w, infl) + 1) / n_w)
        alt, pi = nominal, cx.pi_A
        mde = _mde_rec(nominal, 'policy', {'policy': b, 'alternative': nominal}, ent, h0=b)
    p1 = min(1.0, p0 + alt)
    se1 = math.sqrt(Vw0 + Vb0 + infl * max(0.0, p1 * (1 - p1) - v0) / n_w)
    pw = Phi((alt - thr) / se1)
    why = []
    if pw < pi:
        why.append('power %.3f < %.3f at %.4g (threshold %.4g)' % (pw, pi, alt, thr))
    cpt = None
    if test in ('effect', 'upper'):
        # the V2 evaluator's exact test (lead ruling): power is computed under exactly that test (cp_test: averaged over the
        # baseline count, never a plug-in U_B) at the judged counts n_required, deflated by the measured over-dispersion infl (which
        # widens both the CP margin and the critical count, so it bounds the raw-count test's power from below), with the true
        # healthy proportion at its measured upper end p0 (the power falls as p_B rises)
        d_cp = (mde.get('h0_boundary') or 0.0) if test == 'effect' else 0.0
        cpt = cp_test(n_w, n_b, p0, d_cp, p0 + alt, a, infl=infl)
        if cpt['power'] < pi:
            why.append('exact baseline-relative binomial test (Clopper-Pearson baseline bound) power %.3f < %.3f' % (cpt['power'], pi))
    if thr >= 1:
        why.append('threshold %.4g >= 1 is not representable' % thr)
    out = _res(not why, threshold=thr, alpha=a if test != 'two' else cx.alpha_i, power=pw if cpt is None else min(pw, cpt['power']),
               power_required=pi, mde=mde, nominal=nominal, se0=se0, se1=se1, why='; '.join(why) or None, **common_)
    if cpt is not None:
        out['exact_test'] = cpt
    if frac:
        out['resolution'] = {'baseline_bucket_s': 0.0, 'full_width_s': 0.0, 'bias_bound_s': 0.0,
                             'rule': 'the lock-wait threshold %g s is an exact bucket bound: the share above it is counted, not '
                                     'interpolated' % LOCK_WAIT_S}
        if chk['metric'] == 'slot_lock_timeout_rate':
            out['unit_scale_per_s'] = sd['rate_lo'] * scale   # share of update attempts -> refusals per second
    return out


def _mv_for_mech(MV):
    q = MV['series'].get('queue') or {}
    sl, ns = MV['series'].get('slot') or {}, MV['series'].get('namespace') or {}
    out = {'target_share': MV.get('target_share', 0.0), 'queue.rate_lo': q.get('rate_lo'), 'queue.handler_hi': q.get('handler_hi'),
           'queue.handler_lo': q.get('handler_lo'),
           'slot.lock_p0_hi': sl.get('lock_p0_hi'), 'slot.rate_lo': sl.get('rate_lo'), 'namespace.rate_hi': ns.get('rate_hi'),
           'target.p0': (MV['series'].get('target') or {}).get('p0')}
    for s in ('target', 'slot', 'namespace'):
        sd = MV['series'].get(s) or {}
        if sd.get('cum'):
            out['%s.latency_cum' % s] = {(math.inf if k in ('+Inf', 'inf', 'Inf') else float(k)): float(c) for k, c in sd['cum'].items()}
    return out


def quantile_check(cx, chk, Tw, Tb):
    """p95 statistics: namespace relative stationarity (two-sided), target / slot absolute effect (non-inferiority >=) and recovery
    (<=). Variance = max(order-statistic model, measured windowed variance of the interpolated p95 at the judged lengths); the
    alternative's variance scales with the density ratio; full-width interpolation bias (w_b + w_s) wherever the two estimates sit at
    different locations (H1 power, the non-inferiority boundary)."""
    sd = cx.s(chk['series'])
    q = cx.pp['q']
    if sd is None or 'p95' not in sd:
        return _res(False, why='%s latency histogram not measured' % chk['series'], cls='MEASUREMENT_INCOMPLETE')
    x, f = sd['p95'], sd['f_lo']
    if sd['in_inf'] or not (x > 0) or not (f > 0):
        return _res(False, why='%s p95 lies in the +Inf bucket or has no density (resolution)' % chk['series'], cls='HISTOGRAM_RESOLUTION')
    w = lambda v: bucket_width(sd, v)  # noqa: E731
    w_b = w(x)
    if not math.isfinite(w_b):
        return _res(False, why='%s bucket layout unknown at the p95' % chk['series'], cls='HISTOGRAM_RESOLUTION')
    infl = sd['phi_q'] * sd['tau']
    n_w = _n(sd, Tw, cx.pp['assurance'])
    n_b = _n(sd, Tb, cx.pp['assurance'])
    test = chk['test']
    a = cx.alpha_i / 2 if test == 'two' else (cx.alpha_i if test == 'upper' else cx.alpha_e)
    n_os = math.ceil(math.log(a) / math.log(q) - 1e-12)
    if n_w < n_os or n_b < n_os:
        return _res(False, why='order-statistic bound needs >= %d observations per window (window %.0f, baseline %.0f)' % (n_os, n_w, n_b),
                    n_w=n_w, n_b=n_b, n_order_statistic=n_os)
    E, fail = _emp(cx, 'p95', chk['series'], Tw, Tb)
    if fail:
        return fail
    mw = infl * q * (1 - q) / (f * f)
    Vw0, Vb0 = max(mw / n_w, E['Vw']), max(mw / n_b, E['Vb'])
    se0 = math.sqrt(Vw0 + Vb0)
    nominal, ent, h0 = None, None, None
    cum = _mv_for_mech(cx.MV).get('%s.latency_cum' % chk['series'])
    cov = sp._pv(cx.mech, 'coverage') if 'coverage' in (cx.mech or {}) else 1.0

    def ratio_at(delta, scale_shift=False):
        """f0 / f1: the density ratio at the alternative (scale shift: 1 + delta / x; location shift: the mixture density)."""
        if scale_shift:
            return 1 + delta / x
        return sp.density_ratio(cum, q, delta, cov) if cum and cov < 1 else 1.0
    if test == 'two':
        thr = z(1 - a) * se0                       # H0: same distribution and layout: interpolation bias equal in expectation
        e_ = sp.entry(cx.policy, cx.fam, 'ns_http_p95_rel_delta') if chk['id'].startswith('post_recovery') else None
        alt = (float(e_['value']) if e_ else cx.pp['att']) * x
        r1 = ratio_at(alt, True)
        res = w_b + w(x + alt)
        pi = cx.pi_R
        mde = _mde_rec(alt, 'collateral', {'collateral': alt, 'resolution_bias_full_width': res})
    elif test == 'upper':
        thr = z(1 - a) * se0
        b, nom, ent, fail = _policy_term(cx, chk['metric'], baseline=x)
        if fail:
            return fail
        nominal, alt, pi = nom['value'], b, cx.pi_R
        r1, res = ratio_at(alt), w_b + w(x + alt)
        mde = _mde_rec(b, 'policy', {'policy': b, 'resolution_bias_full_width': res}, ent)
    else:
        b, nom, ent, fail = _policy_term(cx, chk['metric'], baseline=x)
        if fail:
            return fail
        nominal, h0 = nom['value'], b
        rb = ratio_at(b)
        se_b = math.sqrt(Vb0 + Vw0 * rb * rb)
        thr = b + (w_b + w(x + b)) + z(1 - a) * se_b       # H0 delta <= b, its estimate biased up by at most w_b + w(x + b)
        alt, pi = nominal, cx.pi_A
        r1, res = ratio_at(alt), w_b + w(x + alt)
        mde = _mde_rec(nominal, 'policy', {'policy': b, 'alternative': nominal, 'resolution_bias_full_width': res}, ent, h0=b)
    se1 = math.sqrt(Vb0 + Vw0 * r1 * r1)
    pw = Phi((alt - res - thr) / se1) if math.isfinite(res) else 0.0
    why = []
    if pw < pi:
        why.append('power %.3f < %.3f at %.4g s (threshold %.4g s, full-width interpolation bias bound %.4g s, se1 %.3g)' % (
            pw, pi, alt, thr, res, se1))
    if test == 'two' and thr / x >= 1:
        why.append('relative tolerance %.4g >= 1 is not representable' % (thr / x))
    out = _res(not why, threshold=thr / x if test == 'two' else thr, threshold_abs_s=thr, alpha=cx.alpha_i if test == 'two' else a,
               power=pw, power_required=pi, mde=mde, nominal=nominal, n_w=n_w, n_b=n_b, n_order_statistic=n_os, se0=se0, se1=se1,
               infl=infl, variance={'window': Vw0, 'baseline': Vb0, 'measured': E['rule']},
               resolution={'baseline_bucket_s': w_b, 'full_width_s': w_b, 'bias_bound_s': res,
                           'rule': 'stationarity H0: both estimates share the distribution and the layout, so the interpolation bias is '
                                   'equal in expectation and the measured windowed variance of the same estimator covers the rest; '
                                   'wherever the two estimates sit at different locations (H1 power, the non-inferiority boundary) '
                                   'the delta is biased by at most the full widths w_b + w_s of the two buckets'},
               why='; '.join(why) or None)
    if test == 'two':
        out['mde_rel'] = alt / x
    return out


def rate_ratio_check(cx, chk, Tw, Tb):
    """op / consume rate ratio (log scale): effect (non-inferiority decrease <= c) and recovery (>= tol)."""
    sd = cx.s(chk['series'])
    if sd is None:
        return _res(False, why='%s op series not measured' % chk['series'], cls='MEASUREMENT_INCOMPLETE')
    infl = sd['D'] * sd['tau']
    n_w = _n(sd, Tw, cx.pp['assurance'])
    n_b = _n(sd, Tb, cx.pp['assurance'])
    if n_w < 1 or n_b < 1:
        return _res(False, why='fewer than one op in a window', n_w=n_w, n_b=n_b)
    E, fail = _emp(cx, 'lograte', chk['series'], Tw, Tb)
    if fail:
        return fail
    Vw0, Vb0 = max(infl / n_w, E['Vw']), max(infl / n_b, E['Vb'])
    se0 = math.sqrt(Vw0 + Vb0)
    b, nom, ent, fail = _policy_term(cx, chk['metric'])
    if fail:
        return fail
    test = chk['test']
    if test == 'effect':
        a, pi = cx.alpha_e, cx.pi_A
        rb = 1 - b
        if rb <= 0:
            return _res(False, why='non-inferiority boundary %.4g >= 1' % b)
        thr = rb * math.exp(-z(1 - a) * math.sqrt(Vb0 + Vw0 / rb))
        alt = nom['value']
        mde = _mde_rec(alt, 'policy', {'policy': b, 'alternative': alt}, ent, h0=b)
    else:
        a, pi = cx.alpha_i, cx.pi_R
        thr = math.exp(-z(1 - a) * se0)
        alt = b
        mde = _mde_rec(b, 'policy', {'policy': b}, ent)
    r1 = 1 - alt
    if r1 <= 0:
        return _res(False, why='alternative decrease %.4g >= 1' % alt)
    se1 = math.sqrt(Vb0 + Vw0 / r1)
    pw = Phi((math.log(thr) - math.log(r1)) / se1)
    return _res(pw >= pi, threshold=thr, alpha=a, power=pw, power_required=pi, mde=mde, nominal=nom['value'], n_w=n_w, n_b=n_b, se0=se0,
                se1=se1, infl=infl, variance={'window': Vw0, 'baseline': Vb0, 'measured': E['rule']},
                why=None if pw >= pi else 'power %.3f < %.3f at the decrease %.4g' % (pw, pi, alt))


def _ktail(u, a, m):
    """Smallest integer k >= 1 with m u^k <= a: P(max over m samples >= k) <= a under the M/M/1 geometric tail at utilisation u."""
    if u <= 0:
        return 1
    if u >= 1:
        return math.inf
    return max(1, math.ceil(math.log(a / m) / math.log(u) - 1e-12))


def _queue_model(cx, q, u):
    """Validate the M/M/1 null model against the measured queue: arrivals not over-dispersed (Poisson: D's lower CI end <= 1), the
    depth tail not heavier than u^k (exceedance frequency within its binomial bound at the depth series' effective sample size).
    Returns a failure result or None (review M-7: refuse when the null model is not validated)."""
    D = q.get('D_point')
    Dlo = q.get('D_lo')
    if Dlo is not None and Dlo > 1.0:
        return _res(False, why='queue arrivals over-dispersed (index of dispersion %.2f, CI lower end %.2f > 1): batch arrivals or '
                    'batch consumption; the M/M/1 null tail is not validated' % (D, Dlo), cls='STATISTICAL_POWER')
    depth = q['depth_samples']
    if len(depth) < 30:
        return _res(False, why='fewer than 30 healthy queue-depth samples: the queue null model cannot be validated', cls='STATISTICAL_POWER')
    t, M, N, conv = derive.iat_sokal([float(v) for v in depth])
    neff = max(1.0, N / t)
    for k in range(1, int(max(depth)) + 2):
        obs = sum(1 for v in depth if v >= k) / len(depth)
        pk = u ** k
        if obs > pk + 3 * math.sqrt(pk * (1 - pk) / neff) + 1.0 / neff:
            return _res(False, why='healthy queue depth >= %d in %.3f of the samples, above the M/M/1 tail %.3g (n_eff %.0f): the null '
                        'model is not validated' % (k, obs, pk, neff), cls='STATISTICAL_POWER')
    return None


def queue_check(cx, chk, Tw, Tb, Tx=None):
    """Queue-depth gauge: effect growth (non-inferiority >=), stationarity add (pre / post), family recovery growth (<=), baseline
    max (<=). The union bound over the window's samples is taken at the class-S MAXIMUM window of the role, so a longer realized
    window cannot raise Type I above the allocation (a max-gauge's false-alarm rate grows with the window length)."""
    q = cx.s('queue')
    if q is None or q.get('handler_hi') is None:
        return _res(False, why='queue arrival / handler time not measured', cls='MEASUREMENT_INCOMPLETE')
    dl = cx.MV['dl']
    conc = sp._pv(cx.mech, 'consumer_concurrency') if 'consumer_concurrency' in (cx.mech or {}) else None
    if conc is None:
        return _res(False, why='mechanism parameter consumer_concurrency is required for the queue tail model', cls='MECHANISM_UNDECLARED')
    lam_lo, lam_hi, h = q['rate_lo'], q['rate_hi'], q['handler_hi']
    u = lam_hi * h / conc
    if u >= 1:
        return _res(False, why='healthy utilisation %.3f >= 1: the healthy queue is not stable' % u)
    bad = _queue_model(cx, q, u)
    if bad:
        return bad
    samples = q['depth_samples']
    d_emp = max(samples) if samples else 0.0
    b_max = cx.bounds.get('baseline_s', [Tb, Tb])[1]
    role_max = {'baseline': b_max, 'pre': cx.bounds.get('pre_injection_s', [Tw, Tw])[1],
                'effect': cx.bounds.get('ttl_s', [Tw, Tw])[1], 'recovery': cx.bounds.get('recovery_s', [Tw, Tw])[1]}[chk['role']]
    m_b = math.floor(max(Tb, b_max) / dl) + 1
    m_w = math.floor(max(Tw, role_max) / dl) + 1
    bq_hi = _ktail(u, 1 - cx.pp['assurance'], m_b) - 1
    Dq = max(1.0, q['D']) * q['tau']
    test = chk['test']
    att = cx.pp['att']
    try:
        nom = sp.nominal_effect(cx.fam, 'slot_queue_depth_growth', cx.mech, _mv_for_mech(cx.MV),
                                effect_window_s=Tw) if cx.fam in QUEUE_FAMILIES else None
    except sp.MechanismError as e:
        return _res(False, why=str(e), cls='MECHANISM_UNDECLARED')
    g = nom['net_growth_per_s'] if nom else None
    model = {'utilisation_hi': u, 'tail': 'M/M/1 geometric P(depth >= k) <= u^k (validated on the Gate-A depth samples), union over the '
             'samples of the class-S maximum window', 'samples_window_max': m_w, 'samples_baseline_max': m_b, 'healthy_max': d_emp,
             'baseline_max_bound': bq_hi}

    def tail_thr(a, m):
        k = _ktail(u, a, m)
        return k - 1
    if test == 'level':
        a = cx.alpha_i
        thr = tail_thr(a, m_b)
        if d_emp > thr:
            return _res(False, why='a healthy Gate-A depth %g exceeds the tail tolerance %g: the null model is falsified' % (d_emp, thr),
                        cls='STATISTICAL_POWER')
        d = max(thr + 1, att * lam_lo * Tb)
        return _res(True, threshold=thr, alpha=a, power=1.0, power_required=cx.pi_R, mde=_mde_rec(d, 'collateral', {'collateral': d}),
                    n_w=m_b, n_b=m_b, model=model,
                    power_rule='deterministic: a standing backlog above the tolerance is seen at every scrape of the baseline')
    sd0 = math.sqrt(Dq * lam_hi * Tw)
    if test == 'effect':
        a = cx.alpha_e
        if not g or g <= 0:
            return _res(False, why='net growth lambda - mu_fault <= 0: the mechanism builds no backlog', model=model)
        b, nom2, ent, fail = _policy_term(cx, chk['metric'], effect_window_s=Tw)
        if fail:
            return fail
        thr = max(b + z(1 - a) * sd0, tail_thr(a, m_w) + 1)
        alt = nom2['value']
        pw = Phi((alt - bq_hi - thr) / sd0)
        return _res(pw >= cx.pi_A, threshold=thr, alpha=a, power=pw, power_required=cx.pi_A,
                    mde=_mde_rec(alt, 'policy', {'policy': b, 'alternative': alt}, ent, h0=b), nominal=alt, n_w=m_w, n_b=m_b,
                    model=dict(model, net_growth_per_s=g, mu_fault=nom['mu_fault'], mu_healthy=nom['mu_healthy']),
                    why=None if pw >= cx.pi_A else 'power %.3f < %.3f at the nominal growth %.4g' % (pw, cx.pi_A, alt))
    a = cx.alpha_i
    thr = tail_thr(a, m_w)
    if d_emp > thr:
        return _res(False, why='a healthy Gate-A depth %g exceeds the tail tolerance %g: the null model is falsified' % (d_emp, thr),
                    cls='STATISTICAL_POWER')
    if test == 'two':
        d = att * lam_lo * Tw
        mde = _mde_rec(d, 'collateral', {'collateral': d})
    elif chk.get('metric') and g and g > 0:
        b, _, ent, fail = _policy_term(cx, chk['metric'], effect_window_s=Tw)
        if fail:
            return fail
        d = b
        mde = _mde_rec(b, 'policy', {'policy': b}, ent)
    else:
        d = att * (g if g and g > 0 else lam_lo) * Tw
        mde = _mde_rec(d, 'collateral', {'collateral': d})
    pw = Phi((d - bq_hi - thr) / sd0)
    return _res(pw >= cx.pi_R, threshold=thr, alpha=a, power=pw, power_required=cx.pi_R, mde=mde, n_w=m_w, n_b=m_b, model=model,
                why=None if pw >= cx.pi_R else 'power %.3f < %.3f at the residual %.4g' % (pw, cx.pi_R, d))


def event_check(cx, chk, Tw, Tb):
    """target_pod_replaced >= 1: identity evidence, no sampled statistic."""
    try:
        t_ready = sp._pv(cx.mech, 'replacement_ready_s')
    except sp.MechanismError as e:
        return _res(False, why=str(e) + ' (the measured replacement readiness time of the target workload)', cls='MECHANISM_UNDECLARED')
    need = t_ready + 2 * cx.MV['dl'] + cx.MV['skew']
    ok = Tw >= need
    # threshold 0.5 on the 0 / 1 metric: identical decisions to >= 1, and the alternative (1) lies strictly beyond it (I4 rule)
    return _res(ok, threshold=0.5, alpha=0.0, power=1.0 if ok else 0.0, power_required=cx.pi_A,
                mde=_mde_rec(1.0, 'policy', {'policy': 1.0}), n_w=None, n_b=None,
                power_rule='identity evidence: the replacement is observed when the window covers its readiness + 2 scrapes + skew '
                           '(%.1f s); conditional on Q01-TELEMETRY coverage' % need,
                why=None if ok else 'effect window %.0f s < replacement readiness + 2 scrapes + skew %.1f s' % (Tw, need))


def guard_check(cx, chk, Tw, Tb):
    """Episode-vs-Gate-A guard (the Gate-A representativeness assumption; D-STAT-2: PRE-INJECTION windows only, role baseline): the
    episode's window statistic S(W) over its baseline or pre-injection window is compared with the Gate-A distribution of the same
    window-level statistic at that length: D = (S(W) - reference) / se, reference = the Gate-A mean, se = sqrt(V_window + V_reference)
    (the measured windowed variance under the plateau / memory / kurtosis-dof rules, between-segment variance included); pass |D| <=
    z_{1 - alpha_G / (2 k_G)}. A departure gives INCONCLUSIVE, never REJECT; no recovery or post-recovery window is ever a guard, so a
    post-recovery REJECT stands. Power: the collateral departure (namespace non-2xx + att x target share; p95 x (1 + att); rate x
    (1 - att)) is detected with probability >= power (full-width histogram bias for the p95)."""
    stat = chk['stat']
    T = Tw                                   # the guarded window: the baseline or the pre-injection window
    E, fail = _emp(cx, stat, 'namespace', T, T)
    if fail:
        return fail
    v, why = cx.WS.var_hi(stat, 'namespace', T, cx.pp['ci'])
    var = v['V_hi'] + v['V_ref']
    se = math.sqrt(var)
    a = cx.pp['guard_alpha'] / cx.k_guard
    tol = z(1 - a / 2) * se
    ref = v['mean']
    att = cx.pp['att']
    ns = cx.s('namespace')
    res = 0.0
    if stat == 'ratio':
        alt = att * cx.MV.get('target_share', 0.0)
    elif stat == 'p95':
        alt = att * ref
        res = bucket_width(ns, ref) + bucket_width(ns, ref * (1 + att))
    else:
        alt = -math.log(1 - att)
    pw = Phi((alt - res - tol) / se) if math.isfinite(res) else 0.0
    zc = z(1 - a / 2)
    # the I10 1.7 gate_a_departure specification the evaluator implements (D = (S(W) - reference) / se, pass |D| <= z_crit)
    extra = {'guard_spec': {'spec': 'gate_a_departure.v1', 'statistic': stat, 'series': 'namespace', 'window': chk['window'],
                            'length_s': T, 'step_s': cx.WS.step, 'base_windows': max(1, int(round(T / cx.WS.step))), 'q': cx.pp['q'],
                            'reference': ref, 'V_window': v['V_hi'], 'V_reference': v['V_ref'], 'V_between': v['V_between'],
                            'V_point': v['V'], 'V_used': v['V_used'], 'nu': v['nu'], 'blocks': v['blocks'], 'tau_hi_windows': v['tau_hi'],
                            'ci': cx.pp['ci'], 'se': se, 'alpha': a, 'z_crit': zc, 'standardized_mde': (alt - res) / se}}
    if stat == 'p95':
        extra['resolution'] = {'baseline_bucket_s': bucket_width(ns, ref), 'full_width_s': bucket_width(ns, ref), 'bias_bound_s': res,
                               'rule': 'H0 (same distribution and layout): bias equal in expectation; H1 power with the full widths '
                                       'w_b + w_s'}
    return _res(pw >= cx.pi_R, threshold=tol, reference=ref, alpha=a, power=pw, power_required=cx.pi_R, se0=se, **extra,
                mde=_mde_rec(alt, 'collateral', {'collateral': alt, 'resolution_bias_full_width': res}),
                variance={'window': v['V_hi'], 'baseline': v['V_ref'], 'measured': E['rule']},
                n_w=None, n_b=None, why=None if pw >= cx.pi_R else 'guard power %.3f < %.3f at the collateral departure %.4g' % (
                    pw, cx.pi_R, alt))


EVAL = {'guard': guard_check, 'ratio': ratio_check, 'slot_fraction': ratio_check, 'quantile': quantile_check, 'rate_ratio': rate_ratio_check,
        'gauge_growth': queue_check, 'event': event_check}


# ---------------------------------------------------------------- inputs

def _t(x):
    try:
        return derive.compound.ts(x)
    except (TypeError, ValueError):
        return None


OUTCOME_WORDS = ('PASS', 'FAIL', 'REJECT', 'VERDICT', 'Q01-EFFECT', 'FAULT PHASE', 'FAULT-PHASE', 'POST-INJECTION', 'EFFECT PHASE',
                 'RECOVERY PHASE', 'OUTCOME')
INTENTS = ('DRAFT', 'FROZEN')


def gate_a_coverage(evidence, pp):
    """D-STAT-4: does the pooled Gate-A evidence meet the FROZEN coverage rule (>= MIN_GATE_A_SEGMENTS segments, first start to last
    end >= MIN_GATE_A_SPAN_S, consecutive segments >= MIN_GATE_A_GAP_S apart)?"""
    iv = sorted((_t(s.get('start')), _t(s.get('end'))) for s in evidence or [] if _t(s.get('start')) is not None and _t(s.get('end')) is not None)
    span = (iv[-1][1] - iv[0][0]) if iv else 0.0
    gaps = [b[0] - a[1] for a, b in zip(iv, iv[1:])]
    need = {'segments': pp.get('MIN_GATE_A_SEGMENTS'), 'span_s': pp.get('MIN_GATE_A_SPAN_S'), 'gap_s': pp.get('MIN_GATE_A_GAP_S')}
    meets = (len(iv) >= need['segments'] and span >= need['span_s'] and (min(gaps) if gaps else 0.0) >= need['gap_s'])
    return {'segments': len(iv), 'span_s': span, 'min_gap_s': min(gaps) if gaps else None, 'required': need, 'meets': bool(meets),
            'rule': 'D-STAT-4: a FROZEN contract needs the required coverage; a DRAFT compiled below it is marked so here and is never '
                    'FROZEN from this record'}


def check_inputs(measurement, requirements, policy, bounds, freeze_at, derived_at=None, intent='DRAFT', prior_attempts=None):
    """Refusals [(class, text)]: post-freeze inputs, non-pre-injection or unbound evidence, a seal at / after the freeze, an unbounded
    freeze, an invalid or (for FROZEN) unadopted policy, V1 / outcome-derived mechanism parameters, replaced Gate-A evidence."""
    out = []
    fz = _t(freeze_at)
    if fz is None:
        return [('INPUT', 'freeze_at is required (RFC 3339)')]
    if intent not in INTENTS:
        return [('INPUT', 'intent %r not in %s' % (intent, INTENTS))]
    # M-6: a PROPOSED policy compiles only DRAFT contracts; FROZEN needs an ADOPTED policy decided before the freeze
    if intent == 'FROZEN':
        ad = (policy or {}).get('adoption') or {}
        if (policy or {}).get('status') != 'ADOPTED' or _t(ad.get('decided_at')) is None or _t(ad.get('decided_at')) >= fz:
            out.append(('POLICY', 'a FROZEN contract needs an ADOPTED science policy with adoption.decided_at before freeze_at (policy '
                                  'status %s, decided_at %s)' % ((policy or {}).get('status'), ad.get('decided_at'))))
    # M-3: the seal time governs, not caller-declared dates; the freeze follows the seal within the class-S bound
    st = (measurement or {}).get('stage') or {}
    sealed = _t(st.get('sealed_at'))
    b0 = bounds or {}
    if sealed is None:
        out.append(('INPUT', 'stage.sealed_at (the seal instant of the pre-injection stage) is required'))
    else:
        if sealed >= fz:
            out.append(('POST_FREEZE_INPUT', 'stage sealed_at %s is not before freeze_at %s' % (st.get('sealed_at'), freeze_at)))
        mx = b0.get('seal_to_freeze_max_s')
        if not _num(mx) or mx <= 0:
            out.append(('BOUNDS', 'bounds.seal_to_freeze_max_s (class-S bound on the seal -> freeze interval) is required'))
        elif fz - sealed > mx:
            out.append(('POST_FREEZE_INPUT', 'freeze_at %s is %.0f s after the seal, beyond the bound %.0f s (a stale or future-dated '
                                             'freeze)' % (freeze_at, fz - sealed, mx)))
    if not isinstance(st.get('sha256sums_sha256'), str) or len(st.get('sha256sums_sha256') or '') != 64:
        out.append(('INPUT', 'stage.sha256sums_sha256 (the sha256 of the stage SHA256SUMS) is required'))
    if derived_at is not None and (_t(derived_at) is None or _t(derived_at) > fz):
        out.append(('POST_FREEZE_INPUT', 'derived_at %s is after freeze_at %s' % (derived_at, freeze_at)))
    pw = sp.validate(policy)
    out += [('POLICY', w) for w in pw]
    da = _t(policy.get('declared_at')) if isinstance(policy, dict) else None
    if da is None or da >= fz:
        out.append(('POST_FREEZE_INPUT', 'policy declared_at %s is not before freeze_at %s' % ((policy or {}).get('declared_at'), freeze_at)))
    ev = (measurement or {}).get('evidence') or []
    if not ev:
        out.append(('NOT_PRE_INJECTION', 'no pre-injection evidence'))
    te = (measurement or {}).get('target_episode') or {}
    onset = _t(te.get('onset_at')) if te.get('onset_at') else None
    if onset is not None and fz >= onset:
        out.append(('POST_FREEZE_INPUT', 'freeze_at %s is not before the target episode onset %s' % (freeze_at, te['onset_at'])))
    for i, s in enumerate(ev):
        tag = s.get('evidence_id') or 'evidence[%d]' % i
        end = _t(s.get('end'))
        if end is None or end >= fz:
            out.append(('POST_FREEZE_INPUT', '%s: ends %s, not before freeze_at %s' % (tag, s.get('end'), freeze_at)))
        if s.get('phase') not in derive.PRE_INJECTION_PHASES:
            out.append(('NOT_PRE_INJECTION', '%s: phase %r is not pre-injection %s' % (tag, s.get('phase'), derive.PRE_INJECTION_PHASES)))
        fr_ = s.get('files_read')
        if not isinstance(fr_, dict) or not fr_ or not all(isinstance(v, str) and len(v) == 64 for v in fr_.values()):
            out.append(('INPUT', '%s: files_read {path: sha256 of its SHA256SUMS entry} is required (evidence bound to the seal)' % tag))
        elif s.get('sha256') != common.sha256_obj(fr_):
            out.append(('INPUT', '%s: sha256 is not the sha256 of its files_read (SHA256SUMS entries)' % tag))
        if sealed is not None and end is not None and end > sealed:
            out.append(('POST_FREEZE_INPUT', '%s: ends after the stage seal' % tag))
        if onset is not None and end is not None and end >= onset:
            out.append(('POST_FREEZE_INPUT', '%s: evidence ends at/after the target onset' % tag))
    try:
        max_age = sp.params(policy or {}).get('MAX_GATE_A_AGE_S')
    except (KeyError, ValueError, TypeError):
        max_age = None
    starts = [_t(s_.get('start')) for s_ in ev if _t(s_.get('start')) is not None]
    if max_age is not None and starts and fz - min(starts) > max_age:
        out.append(('MEASUREMENT_INCOMPLETE', 'MAX_GATE_A_AGE_S: the oldest Gate-A segment starts %.0f s (%.1f d) before freeze_at %s, '
                    'beyond %s s (%.1f d): stale evidence' % (fz - min(starts), (fz - min(starts)) / 86400.0, freeze_at, max_age,
                                                              max_age / 86400.0)))
    if intent == 'FROZEN':
        try:
            cov = gate_a_coverage(ev, sp.params(policy or {}))
        except (KeyError, ValueError, TypeError):
            cov = None
        if cov is not None and not cov['meets']:
            out.append(('MEASUREMENT_INCOMPLETE', 'D-STAT-4: FROZEN needs pooled Gate-A evidence of >= %s segments spanning >= %s s, '
                        '>= %s s apart; this measurement has %d segments spanning %.0f s (min gap %s s)' % (
                            cov['required']['segments'], cov['required']['span_s'], cov['required']['gap_s'], cov['segments'],
                            cov['span_s'], cov['min_gap_s'])))
    ma = (measurement or {}).get('measured_at')
    if ma is not None and (_t(ma) is None or _t(ma) >= fz):
        out.append(('POST_FREEZE_INPUT', 'measured_at %s is not before freeze_at' % ma))
    rq = requirements or {}
    ra = _t(rq.get('declared_at'))
    if ra is None or ra >= fz:
        out.append(('POST_FREEZE_INPUT', 'requirements declared_at %s is not before freeze_at' % rq.get('declared_at')))
    ev_ids = {s.get('evidence_id') for s in ev}
    pdecl = _t((policy or {}).get('declared_at'))
    for k, p in sorted((rq.get('mechanism_params') or {}).items()):
        if not isinstance(p, dict) or p.get('provenance') not in derive.PROVENANCES or not p.get('source'):
            out.append(('INPUT', 'mechanism_params.%s: a number with provenance and source is required' % k))
            continue
        # M-4: a parameter that can feed a minimum effect is never V1 or outcome-derived; MEASURED cites pre-injection evidence
        if p['provenance'] == 'V1_REFERENCE':
            out.append(('POLICY', 'mechanism_params.%s: provenance V1_REFERENCE may not feed a minimum effect' % k))
        if any(wd in str(p.get('source', '')).upper() for wd in OUTCOME_WORDS):
            out.append(('POLICY', 'mechanism_params.%s: source %r cites an outcome / fault-phase statistic' % (k, p.get('source'))))
        if p['provenance'] == 'MEASURED' and p.get('evidence_id') not in ev_ids:
            out.append(('POLICY', 'mechanism_params.%s: MEASURED needs an evidence_id of the pre-injection measurement (%s)' % (
                k, sorted(i for i in ev_ids if i))))
        # iface 1.11: evidence_ids (each exactly one segment id) and the evidence_key selector into the evidence_id segment
        for e_ in p.get('evidence_ids') or []:
            if e_ not in ev_ids:
                out.append(('POLICY', 'mechanism_params.%s: evidence_ids entry %r is not a segment of the measurement' % (k, e_)))
        if p.get('evidence_key') is not None:
            seg_ = next((s_ for s_ in ev if s_.get('evidence_id') == p.get('evidence_id')), None)
            if seg_ is None or 'selectable' not in seg_:
                out.append(('POLICY', 'mechanism_params.%s: evidence_key %r needs the I1 segment %r (records path)' % (
                    k, p['evidence_key'], p.get('evidence_id'))))
            elif not resolve_evidence_key(seg_['selectable'], p['evidence_key']):
                out.append(('POLICY', 'mechanism_params.%s: evidence_key %r does not resolve in segment %r (has %s)' % (
                    k, p['evidence_key'], p.get('evidence_id'), sorted(seg_['selectable'])[:6])))
        # lead ruling (parameter dating): MEASURED / DECLARED at <= the seal; derived (ESTIMATE) in [max(seal, policy declared_at),
        # freeze_at] (it belongs to the derivation stage)
        at = _t(p.get('at'))
        if at is None:
            out.append(('POST_FREEZE_INPUT', 'mechanism_params.%s has no time (at)' % k))
        elif p['provenance'] in ('MEASURED', 'DECLARED'):
            if sealed is not None and at > sealed:
                out.append(('POST_FREEZE_INPUT', 'mechanism_params.%s (%s) dated %s, after the stage seal %s' % (
                    k, p['provenance'], p.get('at'), st.get('sealed_at'))))
            if at >= fz:
                out.append(('POST_FREEZE_INPUT', 'mechanism_params.%s dated %s, not before freeze_at' % (k, p.get('at'))))
        else:
            lo = max(x for x in (sealed, pdecl, -math.inf) if x is not None)
            if at > fz or at < lo:
                out.append(('POST_FREEZE_INPUT', 'mechanism_params.%s (derived) dated %s outside [max(seal, policy declared_at), freeze_at]'
                            % (k, p.get('at'))))
    b = bounds or {}
    for k in ('baseline_s', 'pre_injection_s', 'ttl_s', 'recovery_s'):
        r = b.get(k)
        if not (isinstance(r, (list, tuple)) and len(r) == 2 and all(_num(x) and x > 0 for x in r) and r[0] <= r[1]):
            out.append(('BOUNDS', 'bounds.%s must be [min, max] seconds (adopted class-S bounds)' % k))
    if not _num(b.get('total_s')):
        out.append(('BOUNDS', 'bounds.total_s (class-S wall-clock for the judged schedule) is required'))
    if not b.get('source') or not isinstance(b.get('sha256'), str):
        out.append(('BOUNDS', 'bounds need the adopted record source and sha256'))
    bt = _t(b.get('at'))
    if bt is None or bt >= fz:
        out.append(('POST_FREEZE_INPUT', 'bounds dated %s, not before freeze_at' % b.get('at')))
    if rq.get('family') not in sp.FAMILIES:
        out.append(('INPUT', 'requirements.family %r' % rq.get('family')))
    # M-8: a re-measurement pools every earlier Gate-A segment of the subject; it never replaces one
    for a in prior_attempts or []:
        missing = sorted(set(a.get('evidence_ids') or []) - ev_ids)
        if missing:
            out.append(('INPUT', 'prior attempt %s: its Gate-A evidence %s is missing from this measurement (segments are pooled, never '
                                 'replaced)' % ((a.get('digest') or '?')[:12], missing)))
    return out


def _supported(m, cat):
    """Q01 can judge m: it is in the closed Q01 metric set and the I10 catalogue does not mark it unsupported."""
    c = (cat or {}).get(m)
    if m not in Q01_METRICS:
        return False, 'not in the Q01 closed metric catalogue (q01/tolerances.go Metrics)'
    if c is not None and (c.get('q01_v3_supported') is False or c.get('supported') is False):
        return False, 'marked unsupported by the I10 metric catalogue'
    return True, None


def signals(req, catalogue=None):
    """(effect metrics, recovery metrics, unsupported entries) of the family's I2 measures.

    Source of truth (I2 rev 1.2): fault-requirements.measures[] {id, role, metric, direction, window, definition, params}; H0 / H1,
    the statistic and the minimum-effect rule come from the policy entry keyed by (family, metric) and the I10 statistic. A record
    without measures[] (pre-1.2) falls back to its signals[] (effect / recovery roles); only the legacy dict path (no I2 record) falls
    back to derive.MECHANISMS. A measure the compiler computes but Q01 cannot judge is compiled and listed UNSUPPORTED for the Q01
    record; a measure it cannot compute (no statistic model here, or a window that does not match its role) is listed UNSUPPORTED;
    none is dropped."""
    from .iface import metrics
    fam = req['family']
    ms = req.get('measures')
    from_record = bool(req.get('requirements_ref'))
    unsup = []
    if ms:
        eff, rec = [], []
        for m in ms:
            want = {'effect': 'effect', 'recovery': 'recovery'}[m['role']]
            if m.get('window', want) != want:
                unsup.append({'metric': m['metric'], 'role': m['role'], 'family': fam, 'measure_id': m.get('id'), 'compiled': False,
                              'reason': 'measure %s: window %r does not match its role %s (the compiler judges effect measures over '
                                        'the effect window and recovery measures over the judged recovery window)' % (
                                            m.get('id'), m.get('window'), m['role']),
                              'disposition': 'INCONCLUSIVE until a reviewed evaluator judges it; never dropped'})
                continue
            (eff if m['role'] == 'effect' else rec).append(m['metric'])
        evid = []
    else:
        sig = req.get('signals') or []
        eff = [s['metric'] for s in sig if s.get('role', 'effect') == 'effect'] or ([] if from_record else list(derive.MECHANISMS[fam]['moves']))
        rec = [s['metric'] for s in sig if s.get('role') == 'recovery'] or ([] if from_record else list(DEFAULT_RECOVERY[fam]))
        evid = [s['metric'] for s in sig if s.get('role') in ('mechanism', 'quiescence', 'evidence')]
    cat = catalogue if catalogue is not None else (req.get('metric_catalogue_entries') or metrics.CATALOGUE)
    for role, mm in (('effect', eff), ('recovery', rec), ('mechanism', evid)):
        for m in mm:
            ok, why = _supported(m, cat)
            if ok:
                continue
            computed = m in KIND and role != 'mechanism'
            unsup.append({'metric': m, 'role': role, 'family': fam, 'reason': why if computed or role == 'mechanism' else
                          why + '; and no statistic model in the compiler', 'compiled': computed,
                          'disposition': ('compiled here (H0/H1, threshold, power, n in the contract); not in the Q01 record: '
                                          'INCONCLUSIVE until a reviewed evaluator judges it (Workstream F)') if computed else
                          'INCONCLUSIVE until a reviewed evaluator judges it; never dropped'})
    uniq = lambda xs: [m for i, m in enumerate(xs) if m in KIND and m not in xs[:i]]  # noqa: E731
    seen = set()
    unsup = [u for u in unsup if (u['metric'], u['role']) not in seen and not seen.add((u['metric'], u['role']))]
    return uniq(eff), uniq(rec), unsup


def requirements_from_records(fault_requirements, derivation_input):
    """Thin I2 + I3 adapter: the compiler's requirements view of fault-requirements.v1 with the derivation input's dated
    mechanism_params (they override the I2 declared ones of the same name)."""
    fr, di = fault_requirements, derivation_input
    mp = {}
    for m in fr.get('measures') or []:          # measure-specific params (I2 1.2), dated by the requirements record
        for k, v in (m.get('params') or {}).items():
            if isinstance(v, (int, float)) and not isinstance(v, bool):
                mp.setdefault(k, {'value': v, 'provenance': 'DECLARED', 'source': 'I2 measures[%s].params (%s)' % (m['id'], fr['producer']),
                                  'at': fr['produced_at']})
    mp.update((fr.get('mechanism') or {}).get('params') or {})
    for k, v in (di.get('mechanism_params') or {}).items():      # I3 overrides; the I2 selectors (1.11 evidence_key / ids) are kept
        mp[k] = dict(mp[k], **v) if isinstance(mp.get(k), dict) and isinstance(v, dict) else v
    return {'family': fr['family'], 'actuator': fr['actuator'], 'declared_at': fr['produced_at'], 'signals': fr.get('signals') or [],
            'measures': fr.get('measures') or [],
            'mechanism_params': mp, 'queues': bool((fr.get('quiescence') or {}).get('queue')),
            'requirements_ref': {'schema': fr['schema'], 'sha256': fr['content_sha256']}}


def _normalize_segment(sg, service, slot):
    """I1 rev 1.2 per-target conventions -> the series measure_v2 reads: segment.services{service} is THE per-service series (target
    requests / errors / latency), segment.slots{"service/slot"} THE per-slot series (datastore ops / latency / windows, or queue
    depth / consumed / handler_s). On this (records) path the legacy single-slot keys slot / queue / latency.slot are NOT read: they
    remain only for derive.py's V1 replay entry point (derive_from_v1_evidence)."""
    out = {k: v for k, v in sg.items() if k not in ('slot', 'queue')}
    lat = {k: v for k, v in (sg.get('latency') or {}).items() if k != 'slot'}
    lw = {k: v for k, v in (sg.get('latency_windows') or {}).items() if k != 'slot'}
    hb = {k: v for k, v in (sg.get('histogram_bounds_s') or {}).items() if k != 'slot'}
    sv = (sg.get('services') or {}).get(service) if service else None
    if sv:
        out['target'] = {'requests': list(sv['requests']), 'errors': list(sv['errors'])}
        if sv.get('latency'):
            lat['target'] = sv['latency']
            hb['target'] = sv.get('histogram_bounds_s') or hb.get('target')
            if 'target' in lw and len(lw['target']) != len(sv['requests']):
                del lw['target']
    sl = (sg.get('slots') or {}).get('%s/%s' % (service, slot)) if service and slot else None
    if sl and sl.get('kind') == 'datastore':
        out['slot'] = {'ops': list(sl.get('ops') or [])}
        if sl.get('latency'):
            lat['slot'] = sl['latency']
            hb['slot'] = sl.get('histogram_bounds_s')
        if sl.get('latency_windows'):
            lw['slot'] = sl['latency_windows']
    elif sl and sl.get('kind') == 'queue':
        out['queue'] = {k: list(sl.get(k) or []) for k in ('depth', 'consumed', 'handler_s')}
    for k, v in (('latency', lat), ('latency_windows', lw), ('histogram_bounds_s', hb)):
        if v:
            out[k] = v
        else:
            out.pop(k, None)
    return out


def _shape(x, depth=0):
    """The selector shape of an I1 segment sub-tree (dict keys kept, leaves replaced by True): what an I2 evidence_key may name."""
    if isinstance(x, dict) and depth < 6:
        return {k: _shape(v, depth + 1) for k, v in x.items()}
    return True


EVIDENCE_KEY_STEP = re.compile(r'\["([^"\[\],\s]+)"\]|\.([a-z][a-z0-9_]*)')


def resolve_evidence_key(shape, key):
    """iface 1.11 I2 evidence_key (slots["svc/slot"], services["svc"], gate_a.<k>, gate_a.per_service["svc"].<k>) against the selector
    shape of its segment: True when every step names an existing sub-series."""
    m = re.match(r'^([a-z][a-z0-9_]*)', key or '')
    if not m or not isinstance(shape, dict) or m.group(1) not in shape:
        return False
    cur, rest = shape[m.group(1)], key[m.end():]
    while rest:
        st = EVIDENCE_KEY_STEP.match(rest)
        if not st or not isinstance(cur, dict):
            return False
        name = st.group(1) if st.group(1) is not None else st.group(2)
        if name not in cur:
            return False
        cur, rest = cur[name], rest[st.end():]
    return True


def measurement_from_record(world_measurement, ci_level=0.95, target=None):
    """I1 world-measurement.v1 -> the compiler's measurement view: the segments normalized to the target's per-service / per-slot
    series (_normalize_segment), derive.measure_v2 on them; the declared histogram bounds replace the observed bucket keys as the
    layout."""
    wm = world_measurement
    svc, slot = (target or {}).get('service'), (target or {}).get('slot')
    segs = [_normalize_segment(sg, svc, slot) for sg in wm['segments']]
    M = derive.measure_v2({'evidence': segs}, 1 - ci_level)
    for which in ('target', 'namespace', 'slot'):
        bb = sorted({b for sg in segs for b in ((sg.get('histogram_bounds_s') or {}).get(which) or [])})
        if bb and '%s.latency_le' % which in M:
            M['%s.latency_le' % which] = bb
    measured = {k: v for k, v in M.items() if not k.endswith('.base_counts') and not k.endswith('.dispersion_base')}
    return {'evidence': [dict({k: sg.get(k) for k in ('evidence_id', 'episode_id', 'phase', 'start', 'end', 'source', 'sha256', 'step_s',
                                                      'files_read')}, selectable=_shape({k: raw.get(k) for k in ('slots', 'services', 'gate_a')
                                                                                         if k in raw}))
                         for sg, raw in zip(segs, wm['segments'])],
            'measured_at': wm['measured_at'], 'measured': measured, 'stage': dict(wm.get('stage') or {}),
            'measurement_ref': {'schema': wm['schema'], 'sha256': wm['content_sha256']}, 'target': {'service': svc, 'slot': slot}}


def compile_from_records(derivation_input, world_measurement, fault_requirements, science_policy, bounds, identity=None, signer=None,
                         derived_at=None, intent='DRAFT', ledger=None, planned_params=None):
    """compile_acceptance from the frozen interface records (I3 derivation-input + the I1 / I2 / I3 records it pins by sha). The
    subject's attempt ledger (attempts.AttemptLedger) is REQUIRED: its entries are the prior attempts, and this attempt (REFUSED
    ones included) is appended to it (review M-8, D-STAT-3). The subject is <world_profile content_sha256>.<family>, taken from the
    measurement's world-profile pin (never a caller-supplied id). This is the only path that yields a governing record."""
    from . import attempts as at_
    from .iface import derivation, fault, world
    di = derivation_input
    why = []
    if ledger is None:
        why.append(('INPUT', 'the subject attempt ledger (attempts.AttemptLedger) is required: every attempt is recorded and counted'))
    fam = (di or {}).get('family')
    subject = None
    try:
        subject = at_.subject_id(((world_measurement or {}).get('world_profile') or {}).get('sha256'), fam)
    except at_.LedgerError as e:
        why.append(('INPUT', 'attempt subject: %s' % e))
    for name, rec, val in (('derivation_input', di, derivation.validate_input), ('world_measurement', world_measurement,
                                                                                 world.validate_measurement),
                           ('fault_requirements', fault_requirements, fault.validate)):
        why += [('INPUT', '%s: %s' % (name, w)) for w in val(rec)]
    pins = (('world_measurement', world_measurement), ('fault_requirements', fault_requirements), ('science_policy', science_policy))
    for k, rec in pins:
        ref = (di or {}).get(k) or {}
        if ref.get('sha256') != (rec or {}).get('content_sha256') or ref.get('schema') != (rec or {}).get('schema'):
            why.append(('INPUT', 'derivation_input.%s pins %s, the supplied record is %s' % (k, ref.get('sha256'), (rec or {}).get('content_sha256'))))
    if (fault_requirements or {}).get('status') == 'REFUSED':
        why.append(('INPUT', 'fault requirements REFUSED: %s' % fault_requirements.get('refusal')))
    if (fault_requirements or {}).get('family') != fam:
        why.append(('INPUT', 'family mismatch between derivation input and fault requirements'))
    ents = ledger.entries(subject) if ledger is not None and subject else []
    att = at_.attempts_view(subject, ents, getattr(ledger, 'production', False))
    prior = att['prior']
    ev_ids = [s.get('evidence_id') for s in (world_measurement or {}).get('segments') or []]
    when = derived_at or (di or {}).get('freeze_at')
    if why:
        base = {'schema': SCHEMA, 'acceptance_id': (di or {}).get('derivation_id', 'draft'), 'freeze_at': (di or {}).get('freeze_at'),
                'family': fam, 'attempts': dict(att, governing=ledger is not None and subject is not None)}
        rec = _refused(base, why)
        if ledger is not None and subject:
            ledger.append(subject, rec['digest'], rec['status'], ev_ids, when, (di or {}).get('derivation_id'))
        return rec
    tg = (fault_requirements.get('target_eligibility') or {}).get('eligible') or [{}]
    meas = measurement_from_record(world_measurement, target=tg[0])
    meas['target_episode'] = di.get('target_episode')
    req = requirements_from_records(fault_requirements, di)
    rec = compile_acceptance(meas, req, science_policy, bounds, di['freeze_at'], identity=identity, signer=signer, derived_at=derived_at,
                             acceptance_id=di['derivation_id'], intent=intent, prior_attempts=prior, planned_params=planned_params,
                             subject=subject)
    rec = {k: v for k, v in rec.items() if k != 'digest'}
    rec['attempts'] = att                               # the ledger's view: prior, count, head; governing (D-STAT-3)
    rec['derivation_input'] = {'schema': di['schema'], 'sha256': di['content_sha256']}
    rec = common.stamp(rec, key='digest')
    ledger.append(subject, rec['digest'], rec['status'], ev_ids, when, di['derivation_id'])
    return rec


# ---------------------------------------------------------------- the compiler

def _checks_for(fam, eff, rec, queues):
    ch = [{'id': 'baseline.max_non2xx_ratio', 'role': 'baseline', 'group': 'rejection', 'kind': 'ratio', 'series': 'namespace', 'test': 'level',
           'q01': 'Q01-BASELINE'},
          {'id': 'baseline.min_requests_per_second', 'role': 'baseline', 'group': 'rejection', 'kind': 'rate_guard', 'series': 'namespace',
           'test': 'lower', 'q01': 'Q01-BASELINE'}]
    if queues:
        ch.append({'id': 'baseline.max_queue_depth', 'role': 'baseline', 'group': 'rejection', 'kind': 'gauge_growth', 'series': 'queue',
                   'test': 'level', 'q01': 'Q01-BASELINE'})
    # D-STAT-2 (re-review #3 NEW-1): guards only on the PRE-INJECTION windows (baseline, pre-injection); a recovery or post-recovery
    # window is never a guard, so a post-recovery REJECT stands
    for win, role in (('baseline', 'baseline'), ('pre_injection', 'pre')):
        for gname, stat in (('non2xx_level', 'ratio'), ('p95_level', 'p95'), ('request_rate', 'lograte')):
            ch.append({'id': 'guard.gate_a.%s.%s' % (win, gname), 'role': role, 'group': 'guard', 'kind': 'guard', 'stat': stat,
                       'window': win, 'series': 'namespace', 'test': 'guard',
                       'q01': 'V2-EVALUATOR (episode-vs-Gate-A guard: INCONCLUSIVE on departure)'})
    for ph, role in (('pre_injection', 'pre'), ('post_recovery', 'recovery')):
        ch.append({'id': '%s.non2xx_abs_delta' % ph, 'role': role, 'group': 'rejection', 'kind': 'ratio', 'series': 'namespace', 'test': 'two',
                   'q01': 'Q01-%s' % ph.upper().replace('_', '-')})
        ch.append({'id': '%s.p95_rel_delta' % ph, 'role': role, 'group': 'rejection', 'kind': 'quantile', 'series': 'namespace', 'test': 'two',
                   'q01': 'Q01-%s' % ph.upper().replace('_', '-')})
        if queues:
            ch.append({'id': '%s.queue_depth_add' % ph, 'role': role, 'group': 'rejection', 'kind': 'gauge_growth', 'series': 'queue',
                       'test': 'two' if ph == 'pre_injection' else 'upper', 'q01': 'Q01-%s' % ph.upper().replace('_', '-')})
    for m in rec:
        k, s = KIND[m]
        op = '>=' if m in sp.DECREASE_METRICS else '<='
        ch.append({'id': 'recovery.%s.%s' % (fam, m), 'metric': m, 'role': 'recovery', 'group': 'rejection', 'kind': k, 'series': s,
                   'test': 'upper', 'op': op, 'q01': 'Q01-FAMILY-RECOVERY' if m in Q01_METRICS else 'V2-EVALUATOR (not in Q01)'})
    for m in eff:
        k, s = KIND[m]
        op = '<=' if m in sp.DECREASE_METRICS else '>='
        ch.append({'id': 'effect.%s.%s' % (fam, m), 'metric': m, 'role': 'effect', 'group': 'effect', 'kind': k, 'series': s, 'test': 'effect',
                   'op': op, 'q01': 'Q01-EFFECT' if m in Q01_METRICS else 'V2-EVALUATOR (not in Q01)'})
    return ch


def _grid_range(lo, hi, g):
    a, b = int(math.ceil(lo / g - 1e-9)), int(math.floor(hi / g + 1e-9))
    return a, b


def _first_ok(lo, hi, g, pred):
    """Smallest grid multiple T in [lo, hi] with pred(T) true, assuming pred is non-decreasing in T; None when pred(hi) fails."""
    a, b = _grid_range(lo, hi, g)
    if a > b or not pred(b * g):
        return None
    while a < b:
        mid = (a + b) // 2
        if pred(mid * g):
            b = mid
        else:
            a = mid + 1
    return a * g


MDE_EXTRA_PARAMS = {'F07': ('consumer_concurrency',), 'F08': ('consumer_concurrency', 'delay_ms'), 'F01': ('replacement_ready_s',),
                    'F02': ('latency_ms',), 'F05': ('latency_ms',), 'F09': ('latency_ms',)}


def mde_params(fam, metrics_):
    """The mechanism parameters that feed a minimum effect (or a judged-window offset) for these measures."""
    out = set(MDE_EXTRA_PARAMS.get(fam, ()))
    for m in metrics_:
        out |= set(((sp.MDE_RULES.get(fam) or {}).get(m) or {}).get('params') or [])
    return sorted(out)


def planned_problems(mech, planned, names):
    """M-4 residual: a DECLARED parameter feeding a minimum effect must be the contract's own planned actuator parameter
    (members.by_step.<step>.planning.actuator_params, the field the I5 executor config reads); free DECLARED values are refused.
    MEASURED / derived (ESTIMATE) parameters cite the measurement instead."""
    why = []
    for k in names:
        p = (mech or {}).get(k)
        if not isinstance(p, dict) or p.get('provenance') != 'DECLARED':
            continue
        q = (planned or {}).get(k)
        if not isinstance(q, dict) or q.get('value') != p.get('value'):
            why.append(('POLICY', 'mechanism_params.%s = %r is DECLARED but is not the planned actuator parameter %r of the contract '
                                  '(planning.actuator_params): a minimum effect is fed only by the planned injection' % (
                                      k, p.get('value'), (q or {}).get('value') if isinstance(q, dict) else q)))
    return why


def compile_acceptance(measurement, requirements, policy, bounds, freeze_at, identity=None, signer=None, derived_at=None, catalogue=None,
                       acceptance_id=None, intent='DRAFT', prior_attempts=None, planned_params=None, subject=None):
    """The odys.factory.v2.acceptance.v1 record (status COMPILED | COMPILED_PARTIAL | REFUSED), stamped `digest`."""
    base = {'schema': SCHEMA, 'acceptance_id': acceptance_id or 'draft', 'freeze_at': freeze_at,
            'family': (requirements or {}).get('family'), 'governs': 'derived acceptance governs (V2-SC-1 r6, PROPOSED; adoption '
                                                                      'pending): V1 / r3 values appear only as v1_reference labels',
            'inputs_sha256': {'measurement': common.sha256_obj(derive._f(measurement or {})),
                              'requirements': common.sha256_obj(derive._f(requirements or {})),
                              'policy': sp.policy_sha256(policy or {}), 'bounds': common.sha256_obj(bounds or {})}}
    base['intent'] = intent
    base['compiler'] = compiler_identity()
    # without the subject ledger the record is NEVER governing (D-STAT-3): only compile_from_records (which reads and appends the
    # anchored ledger) sets governing; build_v2 / governance_problems refuse a non-governing record
    base['attempts'] = {'subject': subject, 'prior': list(prior_attempts or []), 'prior_count': len(prior_attempts or []),
                        'this': len(prior_attempts or []) + 1, 'ledger_head_sha256': None, 'ledger': None, 'governing': False,
                        'rule': 'compiled without the subject attempt ledger: NOT a governing record (D-STAT-3)'}
    try:
        base['gate_a_coverage'] = gate_a_coverage((measurement or {}).get('evidence'), sp.params(policy or {}))
    except (KeyError, ValueError, TypeError):
        base['gate_a_coverage'] = None
    refusals = check_inputs(measurement, requirements, policy, bounds, freeze_at, derived_at, intent, prior_attempts)
    mm = dict((measurement or {}).get('measured') or {})
    if 'clock_skew_s' not in mm and (bounds or {}).get('clock_skew_s') is not None:
        mm['clock_skew_s'] = bounds['clock_skew_s']
    MV, why = (measured_view(mm) if measurement else ({}, ['no measurement']))
    refusals += [('MEASUREMENT_INCOMPLETE', w) for w in why]
    if refusals:
        return _refused(base, refusals)
    req = requirements
    fam = req['family']
    pp = sp.params(policy)
    mech = req.get('mechanism_params') or {}
    queues = bool(req.get('queues')) or fam in QUEUE_FAMILIES
    eff, rec, unsup = signals(req, catalogue)
    pprob = planned_problems(mech, planned_params, mde_params(fam, eff + rec))
    if pprob:
        return _refused(base, pprob, unsupported=unsup)
    base['planned_params'] = planned_params
    if not eff:
        unsup_eff = [u for u in unsup if u['role'] == 'effect']
        return _refused(base, [('STATISTICAL_POWER', 'no supported effect criterion: %s' % [u['metric'] for u in unsup_eff])], unsupported=unsup)
    if fam == 'F01' and 'target_non2xx_ratio_delta' not in rec:
        unsup.append({'metric': 'target_non2xx_ratio_delta', 'role': 'recovery', 'family': fam,
                      'reason': 'anchored recovery requires the target recovery criterion', 'disposition': 'INCONCLUSIVE'})
    checks = _checks_for(fam, eff, rec, queues)
    m = sum(1 for c in checks if c['group'] == 'rejection')
    k_eff = sum(1 for c in checks if c['group'] == 'effect')
    alpha_i = pp['alpha_R'] / m          # Bonferroni: fixed per-check level (= Holm step 1 at the disposition level)
    alpha_e = pp['alpha_A']              # intersection-union: each effect criterion at alpha (all must hold) controls the size
    pi_R = pp['power']
    pi_A = 1 - (1 - pp['power']) / k_eff
    raw = mm.get('raw')
    WS = WinStats(raw, {w: (MV['series'].get(w) or {}).get('le') for w in ('target', 'namespace', 'slot')}, pp['q'], pp) if raw else None
    k_guard = sum(1 for c in checks if c['group'] == 'guard')
    cx = Ctx(MV, req, pp, fam, alpha_i, pi_R, pi_A, mech, alpha_e, policy, WS, bounds, k_guard)
    if WS is None:
        return _refused(base, [('MEASUREMENT_INCOMPLETE', 'no per-window pre-injection series (measure_v2 raw): the windowed variance at '
                                                         'the judged lengths cannot be measured')])
    seg_max = max((sg['n'] for sg in raw['segments']), default=0)
    T_cap = min(WS.total_windows() * WS.step / pp['K_REP'], seg_max * WS.step / 4.5)   # 4 T must fit a segment (plateau test)
    ns = MV['series']['namespace']
    g = max(MV['step'], MV['dl'])
    dl, sk = MV['dl'], MV['skew']
    L = ns.get('lat_max') if _num(ns.get('lat_max')) else None
    if L is None:
        return _refused(base, [('MEASUREMENT_INCOMPLETE', 'namespace latency maximum (highest non-empty finite bucket) not measured')])
    add = 0.0
    if 'latency_ms' in mech and fam in ('F02', 'F05', 'F09'):
        add = sp._pv(mech, 'latency_ms') / 1000.0
    if 'delay_ms' in mech and fam == 'F08':
        add = max(add, sp._pv(mech, 'delay_ms') / 1000.0)
    off_x = 0.0 if fam == 'F01' else derive.ceil_to(L + dl + sk, g)
    off_r0 = derive.ceil_to(L + add + dl + sk, g)

    def guard_rate(Tb):
        mu = ns['rate_lo'] * Tb
        return max(0.0, mu - z(1 - alpha_i) * math.sqrt(ns['D'] * ns['tau'] * mu)) / Tb
    for c in checks:
        if c['series'] == 'namespace' and c['kind'] == 'ratio':
            c['guard_rate'] = guard_rate

    def ev(c, Tw, Tb):
        if c['kind'] == 'rate_guard':
            # baseline.min_requests_per_second: H0 the healthy rate, H1 the rate fell by the attenuation fraction of the healthy rate
            # (review m-3); variance = max(quasi-Poisson D x tau, the measured windowed log-rate variance at T_b)
            vb, why = WS.var_hi('lograte', 'namespace', Tb, pp['ci'])
            if vb is None:
                return _res(False, why=why, cls='STATISTICAL_POWER')
            mu = ns['rate_lo'] * Tb
            sd_r = max(math.sqrt(ns['D'] * ns['tau'] * mu) / Tb, ns['rate_lo'] * math.sqrt(vb['V_hi']))
            r = max(0.0, ns['rate_lo'] - z(1 - alpha_i) * sd_r)
            att = pp['att']
            r1 = (1 - att) * ns['rate_lo']
            ok = r > 0 and r * Tb >= 1
            pw = Phi((r - r1) / sd_r) if ok else 0.0
            return _res(ok and pw >= pi_R, threshold=r, alpha=alpha_i, power=pw, power_required=pi_R, n_w=r * Tb, n_b=r * Tb, se0=sd_r,
                        mde={'value': att * ns['rate_lo'], 'binding': 'collateral', 'terms': {'collateral': att * ns['rate_lo']}},
                        variance={'measured': 'windowed log-rate variance at %.0f s (dof %d)' % (Tb, vb['nu'])},
                        why=None if ok and pw >= pi_R else 'rate guard %.4g rps at power %.3f' % (r, pw))
        return EVAL[c['kind']](cx, c, Tw, Tb)

    b = bounds
    by_role = {r: [c for c in checks if c['role'] == r] for r in ('baseline', 'pre', 'effect', 'recovery')}
    # every judged window is capped at evidence / K_REP: the windowed variance must be measurable at its length (review B-1)
    x_lo, x_hi = max(b['ttl_s'][0] - off_x, g), min(b['ttl_s'][1] - off_x, T_cap)
    b_hi, p_hi = min(b['baseline_s'][1], T_cap), min(b['pre_injection_s'][1], T_cap)

    def drain_for(Tx):
        if not queues or fam not in QUEUE_FAMILIES:
            return 0.0
        q = MV['series'].get('queue')
        try:
            nom = sp.nominal_effect(fam, 'slot_queue_depth_growth', mech, _mv_for_mech(MV), effect_window_s=Tx)
        except (sp.MechanismError, KeyError, TypeError):
            return math.inf
        conc = sp._pv(mech, 'consumer_concurrency')
        mu_h_lo = conc / q['handler_hi']
        lam_hi = q['rate_hi']
        ttl = off_x + Tx
        backlog = max(0.0, lam_hi - nom['mu_fault']) * ttl + (max(q['depth_samples']) if q['depth_samples'] else q['depth_max'])
        net = mu_h_lo - lam_hi
        return backlog / net if net > 0 else math.inf

    def solve(Tb):
        """Minimal (T_p, T_x, T_r) for a baseline length, or the failing role."""
        if not all(ev(c, Tb, Tb)['ok'] for c in by_role['baseline']):
            return None, 'baseline'
        Tp = _first_ok(b['pre_injection_s'][0], p_hi, g, lambda T: all(ev(c, T, Tb)['ok'] for c in by_role['pre']))
        if Tp is None:
            return None, 'pre'
        Tx = _first_ok(x_lo, x_hi, g, lambda T: all(ev(c, T, Tb)['ok'] for c in by_role['effect']))
        if Tx is None:
            return None, 'effect'
        dr = drain_for(Tx)
        if not math.isfinite(dr):
            return None, 'drain'
        off_r = max(off_r0, derive.ceil_to(dr + sk, g)) if dr > 0 else off_r0
        Tr = _first_ok(max(b['recovery_s'][0] - off_r, g), min(b['recovery_s'][1] - off_r, T_cap), g,
                       lambda T: all(ev(c, T, Tb)['ok'] for c in by_role['recovery']))
        if Tr is None:
            return None, 'recovery'
        return {'baseline_s': Tb, 'pre_injection_s': Tp, 'effect_s': Tx, 'recovery_s': Tr, 'effect_offset_s': off_x,
                'recovery_offset_s': off_r, 'drain_s': dr, 'ttl_s': off_x + Tx, 'harness_recovery_s': off_r + Tr,
                'total_s': Tb + Tp + off_x + Tx + off_r + Tr}, None

    def feasible_b(Tb):
        return solve(Tb)[0] is not None
    Tb_min = _first_ok(b['baseline_s'][0], b_hi, g, feasible_b)
    best = None
    if Tb_min is not None:
        cand, T = [], Tb_min
        while T <= b_hi + 1e-9 and len(cand) < 12:
            cand.append(T)
            T = derive.ceil_to(max(T * 1.2, T + g), g)
        for Tb in cand:
            w, _ = solve(Tb)
            if w is not None and w['total_s'] <= b['total_s'] + 1e-9 and (best is None or w['total_s'] < best['total_s'] - 1e-9):
                best = w
    if best is None:
        # diagnose at the largest admissible windows: every failing check with its numbers
        Tb = max(g, b_hi)
        Tw = {'baseline': Tb, 'pre': max(g, p_hi), 'effect': max(g, x_hi), 'recovery': max(g, min(b['recovery_s'][1] - off_r0, T_cap))}
        diag = []
        for c in checks:
            r = ev(c, Tw[c['role']], Tb)
            if not r['ok']:
                diag.append({'check': c['id'], 'at_windows_s': {'window': Tw[c['role']], 'baseline': Tb}, 'why': r.get('why'),
                             'power': r.get('power'), 'power_required': r.get('power_required'), 'alpha': r.get('alpha'),
                             'threshold': r.get('threshold'), 'mde': r.get('mde'), 'nominal': r.get('nominal'), 'n_w': r.get('n_w'),
                             'n_b': r.get('n_b'), 'class': r.get('cls') or 'STATISTICAL_POWER'})
        if not diag:
            w, _ = solve(Tb_min) if Tb_min is not None else (None, None)
            diag.append({'check': 'schedule', 'why': 'no window combination fits the class-S total %.0f s (shortest %s s)' % (
                b['total_s'], w['total_s'] if w else 'n/a'), 'class': 'STATISTICAL_POWER'})
        cls = sorted({d['class'] for d in diag})
        return _refused(base, [(c if c in REFUSAL_CLASSES else 'STATISTICAL_POWER', 'INFEASIBLE (%s): %s' % (
            c, '; '.join('%s: %s' % (d['check'], d['why']) for d in diag if d['class'] == c))) for c in cls],
            diagnostics=diag, unsupported=unsup, holm={'m': m, 'alpha_per_check': alpha_i, 'effect_k': k_eff, 'power_per_effect': pi_A})
    W = best
    Tb = W['baseline_s']
    role_T = {'baseline': Tb, 'pre': W['pre_injection_s'], 'effect': W['effect_s'], 'recovery': W['recovery_s']}
    out_checks = []
    for c in checks:
        r = ev(c, role_T[c['role']], Tb)
        out_checks.append(_describe(c, r, role_T[c['role']], Tb, MV, pp, alpha_i, m, k_eff))
    mid = {(m['metric'], m['role']): m['id'] for m in req.get('measures') or []}
    for oc in out_checks:
        role = 'effect' if oc['group'] == 'effect' else 'recovery' if oc['id'].startswith('recovery.') else None
        if role and (oc['metric'], role) in mid:
            oc['measure_id'] = mid[(oc['metric'], role)]
    tel = _telemetry(MV, W, pp, sk)
    rec_ = _tolerances(fam, req, out_checks, W, tel, MV, sk, identity, signer, freeze_at, unsup)
    tol, unsup = rec_['record'], rec_['unsupported']
    selftest = gate_a_selftest(WS, W, tol, out_checks, pp, alpha_i)
    if selftest['refuse']:
        worst = sorted(selftest['items'].items(), key=lambda kv: -(kv[1]['exceed_fraction'] - kv[1]['allocated']))[:4]
        return _refused(base, [('STATISTICAL_POWER', 'INFEASIBLE (STATISTICAL_POWER): gate_a_selftest: the compiled thresholds and '
                                'guards applied to the Gate-A windows exceed their allocations beyond chance: X %.2f vs lambda %.3f '
                                '(P = %.2g < %g); %s' % (selftest['X'], selftest['lambda'], selftest['p_value'], pp['SELFTEST_GAMMA'],
                                                         '; '.join('%s exceeds in %.3f of placements (allocated %.4f)' % (
                                                             k_, v['exceed_fraction'], v['allocated']) for k_, v in worst)))],
                        diagnostics=[{'check': 'gate_a_selftest', **selftest}], unsupported=unsup,
                        holm={'m': m, 'alpha_per_check': alpha_i, 'effect_k': k_eff, 'power_per_effect': pi_A})
    status = 'COMPILED_PARTIAL' if unsup else 'COMPILED'
    acc = dict(base, status=status, verdict=status,
               guard_family={'procedure': 'bonferroni, two-sided, guard_alpha / k_G per check; a departure gives INCONCLUSIVE',
                             'guard_alpha': pp['guard_alpha'], 'k': k_guard,
                             'members': [c['id'] for c in out_checks if c['group'] == 'guard'],
                             'assumption': 'the Gate-A world is representative of the episode (the same regime): Gate-A segments '
                                           'pooled for a subject come from one regime; the guard checks detect an episode baseline or '
                                           'pre-injection window that departs from the Gate-A distribution (D-STAT-2: pre-injection '
                                           'windows only; recovery and post-recovery windows have no guard)',
                             'precedence': 'D-STAT-5 / 5a: a MEASURED pre-injection guard departure downgrades every SCIENTIFIC FAIL '
                                           '(effect, recovery, post-recovery, baseline, stationarity, pre-injection) to MISSING '
                                           '(GUARD_DEPARTURE): the episode is INCONCLUSIVE; INTEGRITY / PRECONDITION FAILs (freeze, '
                                           'identity, lifecycle, seal, tolerances / contract binding, telemetry integrity, window '
                                           'integrity) are NEVER downgraded and give INVALID; INCONCLUSIVE is never admitted',
                             'not_controlled': 'the realized INCONCLUSIVE rate is NOT controlled (heavy-tailed, incident or regime '
                                               'worlds reach 0.2-0.4); every power statement is conditional on no guard departure'},
               holm={'procedure': 'bonferroni (fixed per-check alpha_R / m; = Holm step 1 at the disposition; no step-down)',
                     'alpha_R': pp['alpha_R'], 'm': m,
                     'alpha_per_check': alpha_i, 'members': [c['id'] for c in out_checks if c['group'] == 'rejection']},
               effect_family={'procedure': 'intersection-union (alpha_A per criterion; every criterion must hold; non-inferiority '
                                           'H0: delta <= the partial-injection boundary)', 'alpha_A': pp['alpha_A'], 'k': k_eff,
                              'alpha_per_check': alpha_e, 'power_per_criterion': pi_A,
                              'members': [c['id'] for c in out_checks if c['group'] == 'effect']},
               controlled=CONTROLLED, windows=W, telemetry=tel, checks=out_checks, unsupported=unsup, gate_a_selftest=selftest,
               inconclusive_rules=INCONCLUSIVE_RULES, infeasible_rules=INFEASIBLE_RULES,
               measured_inputs=_mv_public(MV), mechanism_params=mech, bounds=bounds,
               policy={'policy_id': policy.get('policy_id'), 'sha256': sp.policy_sha256(policy)},
               tolerances_sha256=common.sha256_obj(tol) if tol else None, tolerances=tol, refusals=[])
    return common.stamp(derive._f(acc), key='digest')


GUARD_KEY = {'ratio': 'r', 'p95': 'p95', 'lograte': 'lograte'}


def _pois_sf(x, lam):
    """P(Poisson(lam) >= x) for integer x >= 0."""
    if x <= 0:
        return 1.0
    term, cdf = math.exp(-lam), 0.0
    for j in range(int(x)):
        cdf += term
        term *= lam / (j + 1)
    return max(0.0, 1.0 - cdf)


def gate_a_selftest(WS, W, tol, checks, pp, alpha_i):
    """Re-review #3 B-1 residual: apply the compiled Q01 thresholds, the evaluator's deflated CP recovery test and the pre-injection
    guards to the Gate-A windows themselves (the episode timeline placed at every step of each healthy segment; no injection).

    Per item i (one check): p_i = the fraction of its placements that exceed; n_i = the independent spans of the item (segment length /
    the item's span, summed); X = sum p_i n_i (exceedances in independent-span units), lambda = sum a_i n_i (a_i = the item's allocated
    level: alpha_i per rejection check, guard_alpha / k per guard). Refused INFEASIBLE when P(Poisson(lambda) >= ceil(X)) <
    SELFTEST_GAMMA: the Gate-A windows exceed the allocations more than chance allows (heavy-tailed / compound-Poisson window
    statistics, which the normal tolerance does not fit even with short memory). The margin is that Poisson bound; with ~100 min of
    Gate-A it detects gross exceedance only (stated in r6)."""
    st = WS.step
    k = lambda T: max(1, int(round(T / st)))  # noqa: E731
    kb, kp, kx = k(W['baseline_s']), k(W['pre_injection_s']), k(W['effect_s'])
    off_x = int(round(W['effect_offset_s'] / st))
    off_r = int(round((tol.get('recovery_observation') or {}).get('start_offset_seconds', W['recovery_offset_s']) / st))
    kr = k(W['recovery_s'])
    r_at = kb + kp + off_x + kx + off_r                # recovery window start (steps after the baseline start)
    fams = list((tol.get('families') or {}).values())
    fam = fams[0] if fams else {}
    by = {c['id']: c for c in checks}
    rec_ids = {c['metric']: c['id'] for c in checks if c['id'].startswith('recovery.')}
    bl, pre, post = tol['baseline'], tol['pre_injection'], tol['post_recovery']
    gk = max(1, len([c for c in checks if c['group'] == 'guard']))
    items = {}

    def item(name, a, span, fired):
        it = items.setdefault(name, {'a': a, 'span_steps': span, 'n_pl': 0, 'n_ex': 0, 'n_ind': 0.0})
        it['n_pl'] += 1
        it['n_ex'] += bool(fired)

    nsr, tgr = WS._series('ratio', 'namespace'), WS._series('ratio', 'target')
    nsq, tgq = WS._series('p95', 'namespace'), WS._series('p95', 'target')
    covered, not_tested = set(), set()
    for si, seg in enumerate(nsr or []):
        n = len(seg)

        def pref(xs):
            out = [0.0]
            for x in xs:
                out.append(out[-1] + x)
            return out
        R_, E_ = pref([r for r, e in seg]), pref([e for r, e in seg])
        tg = tgr[si] if tgr else None
        tR, tE = (pref([r for r, e in tg]), pref([e for r, e in tg])) if tg else (None, None)

        nQ = None
        if nsq:
            nQ = [[0.0] * len(nsq[si][0])] if nsq[si] else None
            for c in nsq[si]:
                nQ.append([a + b for a, b in zip(nQ[-1], c)])
        tQ = None
        if tgq:
            tQ = [[0.0] * len(tgq[si][0])] if tgq[si] else None
            for c in tgq[si]:
                tQ.append([a + b for a, b in zip(tQ[-1], c)])

        def win(i, kk):
            j = i + kk
            o = {'n': R_[j] - R_[i], 'e': E_[j] - E_[i]}
            o['r'] = o['e'] / o['n'] if o['n'] > 0 else 0.0
            o['lograte'] = math.log((o['n'] + 0.5) / kk)
            o['p95'] = _q_from_cum([a - b for a, b in zip(nQ[j], nQ[i])], WS.fin['namespace'], WS.q) if nQ else None
            if tR:
                o['tn'], o['te'] = tR[j] - tR[i], tE[j] - tE[i]
                o['rt'] = o['te'] / o['tn'] if o['tn'] > 0 else 0.0
            if tQ:
                o['tp95'] = _q_from_cum([a - b for a, b in zip(tQ[j], tQ[i])], WS.fin['target'], WS.q)
            return o

        def p95_dep(B, Z, tolr):
            return not (B['p95'] and B['p95'] > 0) or Z['p95'] is None or abs(Z['p95'] - B['p95']) / B['p95'] > tolr

        for i in range(0, n - kb + 1):
            B = win(i, kb)
            item('baseline.max_non2xx_ratio', alpha_i, kb, B['n'] <= 0 or B['r'] > bl['max_non2xx_ratio'])
            item('baseline.min_requests_per_second', alpha_i, kb, B['n'] / W['baseline_s'] < bl['min_requests_per_second'])
            for c in checks:
                if c['group'] == 'guard' and c.get('window') == 'baseline' and c.get('guard_spec'):
                    g = c['guard_spec']
                    v = B[GUARD_KEY[g['statistic']]]
                    item(c['id'], pp['guard_alpha'] / gk, kb, v is None or abs(v - g['reference']) > g['z_crit'] * g['se'])
            if i + kb + kp <= n:
                P = win(i + kb, kp)
                item('pre_injection.non2xx_abs_delta', alpha_i, kb + kp, abs(P['r'] - B['r']) > pre['non2xx_abs_delta'])
                item('pre_injection.p95_rel_delta', alpha_i, kb + kp, p95_dep(B, P, pre['p95_rel_delta']))
                for c in checks:
                    if c['group'] == 'guard' and c.get('window') == 'pre_injection' and c.get('guard_spec'):
                        g = c['guard_spec']
                        v = P[GUARD_KEY[g['statistic']]]
                        item(c['id'], pp['guard_alpha'] / gk, kp, v is None or abs(v - g['reference']) > g['z_crit'] * g['se'])
            if i + r_at + kr <= n:
                R = win(i + r_at, kr)
                item('post_recovery.non2xx_abs_delta', alpha_i, r_at + kr, abs(R['r'] - B['r']) > post['non2xx_abs_delta'])
                item('post_recovery.p95_rel_delta', alpha_i, r_at + kr, p95_dep(B, R, post['p95_rel_delta']))
                for c in fam.get('recovery', []):
                    cid = rec_ids.get(c['metric'])
                    if c['metric'] == 'target_non2xx_ratio_delta' and tR:
                        fired = R['rt'] - B['rt'] > c['value']
                        infl = max(1.0, ((by.get(cid) or {}).get('ess_rule') or {}).get('inflation') or 1.0)
                        from .iface import metrics as im
                        e = im.effective_counts('binomial_upper', infl, k_w=R['te'], n_w=R['tn'], k_b=B['te'], n_b=B['tn'])
                        nb, kbn, nw, kw = e['n_b'], e['k_b'], e['n_w'], e['k_w']
                        if nb >= 1 and nw >= 1:          # the evaluator's deflated union-bound CP test (D-STAT-1, 1.8 rounding), d = 0
                            ub = cp_upper(min(kbn, nb), nb, alpha_i / 2)
                            fired = fired or (ub < 1 and min(kw, nw) > _cp_crit(nw, ub, alpha_i / 2))
                        item(cid or 'recovery.target_non2xx_ratio_delta', alpha_i, r_at + kr, fired)
                        covered.add(c['metric'])
                    elif c['metric'] == 'target_http_p95_delta_s' and tQ:
                        item(cid or 'recovery.target_http_p95_delta_s', alpha_i, r_at + kr,
                             B['tp95'] is None or R['tp95'] is None or R['tp95'] - B['tp95'] > c['value'])
                        covered.add(c['metric'])
                    else:
                        not_tested.add(c['metric'])
        for nm, it in items.items():
            it['n_ind'] += n / float(it['span_steps'])
    lam = X = 0.0
    out_items = {}
    for nm, it in sorted(items.items()):
        if not it['n_pl']:
            continue
        p_ = it['n_ex'] / it['n_pl']
        X += p_ * it['n_ind']
        lam += it['a'] * it['n_ind']
        out_items[nm] = {'exceed_fraction': p_, 'allocated': it['a'], 'independent_spans': it['n_ind'], 'placements': it['n_pl']}
    xc = int(math.ceil(X - 1e-9))
    pv = _pois_sf(xc, lam)
    return {'rule': 'X = sum exceed_fraction x independent_spans; refuse when P(Poisson(lambda) >= ceil(X)) < SELFTEST_GAMMA = %g, '
                    'lambda = sum allocated x independent_spans' % pp['SELFTEST_GAMMA'],
            'X': X, 'lambda': lam, 'p_value': pv, 'refuse': pv < pp['SELFTEST_GAMMA'], 'items': out_items,
            'not_self_tested': sorted(not_tested - covered),
            'span_s': (r_at + kr) * st}


CONTROLLED = ('(0) baseline-relative proportion checks are judged by the V2 evaluator with the exact test H0 p_w <= p_B + d, U_B = the '
              'one-sided Clopper-Pearson upper bound of p_B at alpha_i / 2, the window against Binomial(n_w, min(1, U_B + d)) at alpha_i / 2 '
              '(size <= alpha_i by the union bound; the baseline is never a plug-in point estimate), on the dispersion-deflated '
              'effective counts floor(k / infl), floor(n / infl) with infl = the pinned n_effective_rule.inflation (D-STAT-1): power is '
              'computed under exactly that deflated test (summed over the baseline count K_B ~ Binomial(n_b, p_B), a lower bound, exact '
              'binomial CDF) at the n_required '
              'counts, as well as for the delta threshold of the Q01 record, and the smaller governs; every other baseline-relative check carries the baseline '
              'sampling variance (V(T_b)), the Gate-A guard the reference variance; '
              '(1) rejection family (Bonferroni at alpha_R / m per check, = Holm step 1 at the disposition level; no step-down is '
              'claimed): stated at the DISPOSITION level (re-review #3): P(REJECT | no fault, Gate-A representative) <= alpha_R, '
              'REJECT = some rejection check fires and no pre-injection guard departs; the CHECK-level rate (before guard precedence) '
              'is not claimed in heavy-tailed / incident / regime worlds; a Gate-A self-test (the compiled thresholds and guards on '
              'the Gate-A windows, Poisson bound at SELFTEST_GAMMA) and a kurtosis-corrected variance dof refuse the Gate-As whose '
              'own windows show the excess; a Gate-A that holds no instance of a rare incident process cannot reveal it (residual); '
              'the INCONCLUSIVE rate is NOT controlled; ' 
              '(2) effect family (intersection-union, each criterion at alpha_A): P(every effect criterion passes | some criterion at or '
              'below its partial-injection boundary) <= alpha_A; '
              '(3) every rejection check has power >= its requirement at its alternative; each effect criterion passes a full injection '
              'with power >= 1 - (1 - power) / k (jointly >= power), CONDITIONAL on no guard departure. These hold for the stated models (variance = max(parametric model, '
              'the measured windowed variance of the same estimator at the judged lengths, upper 95 % CI); every judged window >= 10 '
              'integrated autocorrelation times; Var(delta) <= V(T_w) + V(T_b); full-width histogram bias wherever the two estimates sit '
              'at different locations; a validated M/M/1 queue tail at the class-S maximum window) at the pessimistic 95 % CI ends of '
              'the measured inputs and at the compiled minimum windows. NOT controlled: the probability that a valid fault episode is '
              'rejected is not alpha_R; it is bounded by alpha_R + (1 - power).')
INCONCLUSIVE_RULES = [
    'a realized window shorter than its compiled minimum (Q01-WINDOWS MISSING)',
    'telemetry gap or scrape-count shortfall in a judged window (Q01-TELEMETRY MISSING)',
    'Q01-RECOVERY-WINDOW does not show a post-fault window free of in-flight requests (POST-RECOVERY / FAMILY-RECOVERY MISSING)',
    'a judged window holding fewer ops than its n_required (outside the error model; UNSUPPORTED in Q01 v1-v3: the independent evaluator '
    'reports INCONCLUSIVE until Workstream F adds a per-check min-ops rule)',
    'any UNSUPPORTED check: never PASS while a check the contract lists is not judged']
INFEASIBLE_RULES = [
    'no window within the class-S bounds gives every check power >= its requirement at its minimum effect with its Type I allocation',
    'the mechanism nominal effect is below the justified minimum effect (planned fault too weak for the measured world)',
    'a p95 in the +Inf bucket, or an alternative below the full-width histogram interpolation-bias bound (HISTOGRAM_RESOLUTION)',
    'a healthy queue utilisation >= 1, a queue null model not validated by the Gate-A arrivals / depth tail, or a backlog that cannot '
    'drain (mu_healthy <= lambda)',
    'Gate-A evidence shorter than K_REP = 10 x a judged window, an autocorrelation not resolved (evidence < 50 IATs), or a judged window '
    'spanning fewer than 10 IATs of its statistic',
    'a derived value Q01 cannot represent (relative tolerance >= 1)']


def _mv_public(MV):
    out = {k: v for k, v in MV.items() if k not in ('series', 'raw')}
    out['series'] = {s: {k: v for k, v in d.items() if k not in ('cum', 'depth_samples')} for s, d in MV['series'].items()}
    return out


H_TEXT = {
    'baseline.max_non2xx_ratio': ('the baseline namespace non-2xx ratio is the measured healthy level', 'the baseline is degraded by at least '
                                  'the collateral departure', 'upper', 'a degraded baseline makes every delta meaningless'),
    'baseline.min_requests_per_second': ('the baseline rate is the measured healthy rate', 'the rate fell by the attenuation fraction',
                                         'lower', 'a validity guard: the other checks were sized at this rate'),
    'baseline.max_queue_depth': ('no standing backlog in the baseline', 'a standing backlog above the tolerance', 'upper',
                                 'a draining queue in the baseline confounds the queue effect'),
    'pre_injection.non2xx_abs_delta': ('the pre-injection segment has the baseline non-2xx ratio', 'it differs by the collateral departure',
                                       'two-sided', 'a pre-existing perturbation would confound attribution'),
    'pre_injection.p95_rel_delta': ('the pre-injection namespace p95 equals the baseline p95', 'it differs by the attenuation fraction',
                                    'two-sided', 'a pre-existing latency perturbation would confound attribution'),
    'pre_injection.queue_depth_add': ('no backlog builds before the fault', 'a half-stalled consumer over the segment', 'upper',
                                      'a pre-existing backlog would confound the queue effect'),
    'post_recovery.non2xx_abs_delta': ('the recovered namespace has the baseline non-2xx ratio', 'it differs by the collateral departure',
                                       'two-sided', 'the world did not return to its healthy error level'),
    'post_recovery.p95_rel_delta': ('the recovered namespace p95 equals the baseline p95', 'it differs by the attenuation fraction',
                                    'two-sided', 'the world did not return to its healthy latency'),
    'post_recovery.queue_depth_add': ('the queue drained to the baseline level', 'the consumer slowdown persists at the attenuation level',
                                      'upper', 'the queue did not recover'),
}


def _describe(c, r, Tw, Tb, MV, pp, alpha_i, m, k_eff):
    cid = c['id']
    if c['group'] == 'guard':
        h0 = 'the episode %s window statistic (%s) is drawn from the Gate-A distribution at the same length' % (c['window'], c['stat'])
        h1 = ('the episode %s window departs from the Gate-A distribution by at least the collateral departure (a regime the Gate-A did '
              'not see)' % c['window'])
        dirn, meaning = 'two-sided', 'Gate-A representativeness: a departure makes the episode INCONCLUSIVE, never REJECT'
    elif cid in H_TEXT:
        h0, h1, dirn, meaning = H_TEXT[cid]
    elif c['group'] == 'effect':
        h0 = ('partial or no injection: %s moved by at most the partial-injection boundary (the policy fraction of the injected nominal '
              'mechanism effect)' % c['metric'])
        h1 = 'the fault moved %s by the nominal mechanism effect (%s)' % (c['metric'], 'decrease' if c['op'] == '<=' else 'increase')
        dirn, meaning = 'decrease' if c['op'] == '<=' else 'increase', ('the fault produced more than half of what the mechanism injects '
                                                                         '(a training positive), significantly')
    else:
        h0 = 'recovered: %s at its no-change value' % c['metric']
        h1 = 'a residual of at least the minimum effect persists'
        dirn, meaning = 'decrease' if c['op'] == '>=' else 'increase', 'the target / slot recovered from the fault'
    sd = MV['series'].get(c['series']) or {}
    two = c.get('test') == 'two' and c['kind'] != 'gauge_growth'
    if c['group'] == 'guard':
        alloc = 'guard family (INCONCLUSIVE, outside the rejection and effect families): Bonferroni guard_alpha / k per check, ' \
                'two-sided (guard_alpha %.4g)' % pp['guard_alpha']
    else:
        alloc = None
    alloc = alloc or ('Bonferroni alpha_R / m = %.4g / %d = %.6g (two-sided: %.6g per tail)' % (pp['alpha_R'], m, alpha_i, alpha_i / 2) if two
             else 'Bonferroni alpha_R / m = %.4g / %d = %.6g (one-sided)' % (pp['alpha_R'], m, alpha_i)) if c['group'] == 'rejection' else (
        'intersection-union: alpha_A = %.4g per criterion (every criterion must hold; no multiplicity penalty); power per criterion '
        '1 - (1 - %.2f) / %d so the joint power at the full injection is >= %.2f' % (pp['alpha_A'], pp['power'], k_eff, pp['power']))
    infl = r.get('infl')
    d = {'id': cid, 'q01_check': c['q01'], 'group': c['group'], 'metric': c.get('metric'), 'series': c['series'], 'statistic': c['kind'],
         'H0': h0, 'H1': h1, 'direction': dirn, 'meaning': meaning, 'alpha': r.get('alpha'), 'alpha_allocation': alloc,
         'power': r.get('power'), 'power_required': r.get('power_required'), 'mde': r.get('mde'), 'nominal_effect': r.get('nominal'),
         'threshold': r.get('threshold'), 'window_s': Tw, 'baseline_s': Tb,
         'n_required': {'window': r.get('n_w'), 'baseline': r.get('n_b'), 'order_statistic': r.get('n_order_statistic')},
         'ess_rule': {'n_eff': 'n / (phi x tau) in the parametric floor; the governing variance is the measured windowed variance '
                               'at the judged length (variance.measured); every judged window >= %d IATs' % pp['N_EFF_MIN'],
                      'inflation': infl, 'phi': sd.get('phi_q') if c['kind'] == 'quantile' else sd.get('phi', sd.get('D')),
                      'tau': sd.get('tau_err') if c['kind'] == 'ratio' else sd.get('tau'),
                      'count_assurance': pp['assurance'], 'K_REP': pp['K_REP'], 'K_TAU': pp['K_TAU'], 'N_EFF_MIN': pp['N_EFF_MIN']},
         'variance': r.get('variance'), 'se1': r.get('se1'),
         'status': 'COMPILED' if r['ok'] else 'INFEASIBLE', 'why': r.get('why'), 'se0': r.get('se0'), 'p0': r.get('p0')}
    if r.get('reference') is not None:
        d['reference'] = r['reference']
        d['stat'] = c.get('stat')
        d['window'] = c.get('window')
    if c.get('op'):
        d['op'] = c['op']
    d['in_q01_record'] = c['group'] != 'guard' and (c.get('metric') is None or c['metric'] in Q01_METRICS)
    for k in ('resolution', 'model', 'power_rule', 'threshold_abs_s', 'mde_rel', 'unit_scale_per_s', 'exact_test', 'guard_spec'):
        if r.get(k) is not None:
            d[k] = r[k]
    d['v1_reference'] = _v1_label(cid, d['threshold'], c)
    return d


def _v1_label(cid, val, c):
    v1 = V1_REFERENCE.get(cid)
    if v1 is None or not _num(val):
        return None
    # direction in which a smaller derived value is stricter
    if c['group'] == 'effect':
        stricter = val > v1 if c['op'] == '>=' else val < v1
    elif c.get('test') == 'lower' or c.get('op') == '>=':
        stricter = val > v1
    else:
        stricter = val < v1
    lab = 'SAME' if abs(val - v1) <= 1e-9 * max(1, abs(v1)) else ('STRICTER_THAN_V1' if stricter else 'LOOSER_THAN_V1')
    return {'value': v1, 'records': V1_RECORDS, 'label': lab, 'governs': False,
            'note': 'comparison only: never a floor, ceiling, fallback or veto (V2-SC-1 r6)'}


def _telemetry(MV, W, pp, sk):
    dl, g = MV['dl'], max(MV['step'], MV['dl'])
    t_short = min(W['baseline_s'], W['pre_injection_s'], W['effect_s'], W['recovery_s'])
    n_s = int(math.floor(t_short / dl + 1e-9))
    miss, m_miss = MV['miss'], 0
    while m_miss < n_s and sum(math.comb(n_s, j) * miss ** j * (1 - miss) ** (n_s - j) for j in range(m_miss + 1, n_s + 1)) > pp['alpha_T']:
        m_miss += 1
    gap = derive.ceil_to(max(2 * dl, MV['gap_q'], MV['gap_max'] if MV['gap_max'] and miss > 0 else 0), g)
    return {'min_samples': max(2, n_s - m_miss), 'max_gap_seconds': gap, 'tolerated_missed': m_miss, 'shortest_window_s': t_short,
            'rule': 'min_samples = floor(shortest window / scrape) - missed scrapes tolerated at false-INCONCLUSIVE <= alpha_T; '
                    'max_gap = max(2 scrapes, healthy (1 - alpha) gap quantile)',
            'min_gate_a_gap_seconds': derive.ceil_to(max(g, 2 * MV['series']['namespace']['tau'] * MV['step']), g),
            'gate_a_gap_rule': 'twice the integrated autocorrelation time of the namespace rate (the baseline shares no correlated '
                               'window with the Gate-A stage); the executor class-S gap bounds govern scheduling'}


def _tolerances(fam, req, checks, W, tel, MV, sk, identity, signer, freeze_at, unsup):
    """The Q01 tolerances record for the supported checks (v2; v3 when a queue drain or the anchored recovery applies)."""
    unsup = list(unsup)
    for c in checks:
        if c['group'] == 'guard':
            unsup.append({'metric': c['id'], 'role': 'guard', 'family': fam, 'compiled': True,
                          'reason': 'the episode-vs-Gate-A guard is not a Q01 v1-v3 check',
                          'disposition': 'judged by the V2 evaluator from the contract check (reference + tolerance): INCONCLUSIVE on a '
                                         'departure, never REJECT'})
    by = {c['id']: c for c in checks}
    actuator = req.get('actuator') or derive.MECHANISMS[fam]['actuator']
    t = lambda k: by[k]['threshold']  # noqa: E731
    queue_v3 = fam in QUEUE_FAMILIES

    def stat(ph):
        s = {'non2xx_abs_delta': _sig(t('%s.non2xx_abs_delta' % ph)), 'p95_rel_delta': _sig(t('%s.p95_rel_delta' % ph)),
             'queue_depth_factor': 1, 'queue_depth_add': _sig(float(t('%s.queue_depth_add' % ph))) if '%s.queue_depth_add' % ph in by else 0,
             'require_targets_up': True}
        return s
    fams = {'effect_window': ({'from': 'applied', 'start_offset_seconds': 0, 'to': 'applied', 'end_offset_seconds': W['effect_s']}
                              if fam == 'F01' else {'from': 'applied', 'start_offset_seconds': W['effect_offset_s'], 'to': 'cleared',
                                                    'end_offset_seconds': 0}),
            'effect': [], 'recovery': []}
    for c in checks:
        if not c['in_q01_record']:
            continue                    # compiled, listed UNSUPPORTED: judged by the V2 evaluator from the contract, not by Q01
        if c['group'] == 'effect':
            up = c['op'] == '>='
            fams['effect'].append({'metric': c['metric'], 'op': c['op'], 'value': 0.5 if c['statistic'] == 'event' else _sig(c['threshold'], up)})
        elif c['id'].startswith('recovery.'):
            up = c['op'] == '<='
            fams['recovery'].append({'metric': c['metric'], 'op': c['op'], 'value': _sig(c['threshold'], up)})
    anchored = None
    if fam == 'F01':
        rv = [x for x in fams['recovery'] if x['metric'] == 'target_non2xx_ratio_delta']
        if rv and rv[0]['value'] <= GO_ANCHORED_CAP:
            anchored = {'actuators': [actuator], 'confirmation_evidence': 'RECORDED',
                        'max_effect_after_removal_seconds': W['effect_s']}
        else:
            unsup.append({'metric': 'target_non2xx_ratio_delta', 'role': 'recovery', 'family': fam,
                          'reason': 'the derived anchored-recovery tolerance %s exceeds the Go AnchoredRecoveryCriteria cap %.2f (a V1 '
                                    'constant in q01/tolerances.go): not encodable; never clamped' % (rv[0]['value'] if rv else None, GO_ANCHORED_CAP),
                          'disposition': 'INCONCLUSIVE until Workstream F makes the cap record-driven'})
    if not fams['recovery']:
        del fams['recovery']
    v = 'v3' if (queue_v3 or anchored) else 'v2'
    schema, contract = TOL_SCHEMA[v]
    ident = identity or {}
    rec = {'schema': schema, 'contract': contract, 'status': 'PREREGISTERED' if signer else 'UNSIGNED',
           'preregistered_by': signer or '', 'preregistered_at': freeze_at,
           'campaign_id': ident.get('campaign_id', ''), 'cluster_uid': ident.get('cluster_uid', ''),
           'baseline_reference': 'EPISODE_INTERNAL_V1',
           'telemetry': {'min_samples': tel['min_samples'], 'max_gap_seconds': tel['max_gap_seconds']},
           'timing': {'min_baseline_seconds': W['baseline_s'], 'min_pre_injection_seconds': W['pre_injection_s'],
                      'pre_injection_seconds': W['pre_injection_s'], 'min_effect_seconds': W['effect_s'],
                      'min_recovery_seconds': W['recovery_s'], 'max_clock_skew_seconds': _sig(sk),
                      'min_gate_a_gap_seconds': tel['min_gate_a_gap_seconds']},
           'baseline': {'max_non2xx_ratio': _sig(t('baseline.max_non2xx_ratio')),
                        'max_queue_depth': _sig(float(t('baseline.max_queue_depth'))) if 'baseline.max_queue_depth' in by else 0,
                        'require_targets_up': True, 'min_requests_per_second': _sig(t('baseline.min_requests_per_second'), False)},
           'pre_injection': stat('pre_injection'), 'post_recovery': stat('post_recovery'),
           'recovery_observation': {'start_offset_seconds': W['recovery_offset_s']},
           'families': {actuator: fams}}
    if queue_v3:
        rec['queue_drain'] = {'drain_seconds': max(derive.ceil_to(W['drain_s'] + sk, max(MV['step'], MV['dl'])), MV['step']),
                              'require_consumption': True}
        if rec['queue_drain']['drain_seconds'] > W['recovery_offset_s']:
            rec['recovery_observation']['start_offset_seconds'] = rec['queue_drain']['drain_seconds']
    if anchored:
        rec['anchored_recovery'] = anchored
    rec = derive._f(rec)
    problems = validate_tolerances(rec)
    if problems:
        unsup.append({'metric': None, 'role': 'record', 'family': fam, 'reason': 'Q01 shape: ' + '; '.join(problems),
                      'disposition': 'the record is not admissible to Q01; INCONCLUSIVE'})
    return {'record': rec, 'unsupported': unsup}


def validate_tolerances(t):
    """A Python mirror of q01.(Tolerances).Validate for the fields the compiler writes (the Go validator stays authoritative; a CLI
    round-trip test runs the release quiescence-eval binary when it is present). Signature fields are not checked here (UNSIGNED drafts)."""
    why = []
    tm, tel = t['timing'], t['telemetry']
    for k in ('min_baseline_seconds', 'min_pre_injection_seconds', 'pre_injection_seconds', 'min_effect_seconds', 'min_recovery_seconds',
              'max_clock_skew_seconds', 'min_gate_a_gap_seconds'):
        if not (_num(tm[k]) and tm[k] > 0):
            why.append('timing.%s must be > 0' % k)
    if tel['min_samples'] < 2:
        why.append('telemetry.min_samples < 2')
    shortest = min(tm['min_baseline_seconds'], tm['min_pre_injection_seconds'], tm['min_effect_seconds'], tm['min_recovery_seconds'])
    if tel['max_gap_seconds'] >= shortest:
        why.append('telemetry.max_gap_seconds %s >= shortest window %s' % (tel['max_gap_seconds'], shortest))
    if tm['max_clock_skew_seconds'] >= tm['min_effect_seconds']:
        why.append('max_clock_skew_seconds >= min_effect_seconds')
    if tm['min_pre_injection_seconds'] > tm['pre_injection_seconds']:
        why.append('min_pre_injection_seconds > pre_injection_seconds')
    bl = t['baseline']
    if not (_num(bl['min_requests_per_second']) and bl['min_requests_per_second'] > 0):
        why.append('baseline.min_requests_per_second must be > 0')
    if not (0 <= bl['max_non2xx_ratio'] < 1):
        why.append('baseline.max_non2xx_ratio must be in [0, 1)')
    for ph in ('pre_injection', 'post_recovery'):
        s = t[ph]
        if not (0 <= s['non2xx_abs_delta'] < 1) or not (0 <= s['p95_rel_delta'] < 1):
            why.append('%s deltas must be in [0, 1)' % ph)
    ro = t['recovery_observation']['start_offset_seconds']
    if not ro > tm['max_clock_skew_seconds']:
        why.append('recovery_observation.start_offset_seconds must exceed the skew')
    qd = t.get('queue_drain')
    if qd and (not qd['drain_seconds'] > tm['max_clock_skew_seconds'] or qd['drain_seconds'] > ro):
        why.append('queue_drain.drain_seconds must be in (skew, recovery offset]')
    for a, f in t['families'].items():
        if not f['effect']:
            why.append('families.%s has no effect criterion' % a)
        for c in f['effect']:
            m = c['metric']
            one = 1 if m in sp.DECREASE_METRICS else 0
            excl = (c['op'] == '>=' and c['value'] > one) or (c['op'] == '<=' and c['value'] < one)
            if not excl:
                why.append('families.%s %s does not exclude the no-change value' % (a, m))
    return why


def _refused(base, refusals, diagnostics=None, unsupported=None, holm=None):
    rec = dict(base, status='REFUSED', verdict='REFUSED', refusals=[{'class': c, 'detail': d} for c, d in refusals],
               diagnostics=diagnostics or [], unsupported=unsupported or [], holm=holm, tolerances=None, checks=[])
    return common.stamp(derive._f(rec), key='digest')


def verify(rec):
    return common.verify_stamp(rec, key='digest')


def tolerances_bytes(rec):
    """Canonical bytes of the tolerances record as written for quiescence-eval -tolerances (its sha256 is the contract pin)."""
    return (__import__('json').dumps(rec['tolerances'], indent=1, sort_keys=True) + '\n').encode()
