"""Deterministic synthetic contract-v2 fixtures for the independent evaluator (stdlib only).

  python3 -I -B make_fixtures.py <out-dir>      # writes <out-dir>/{pass,reject,inconclusive}/ (byte-identical on every run)

Each case directory holds a sealed E2 stage (stage/ with SHA256SUMS and stage.SEAL.sha256), a Q01 v2 tolerance record, a frozen
experiment-contract.v2 binding it, the v2-q01 subject (subject.json, the driver's flags) and an evidence identity (identity.json).
The driver verdicts (driver-verdict.json) are produced separately by the release v2-q01 binary (see README.md) and committed.

World: front door svc-000 and target svc-001, 2 rps each, 5 s export steps; F-SERVICE-LATENCY applied at T0+400, cleared T0+520.
  pass          the target's latency rises into (0.25, 0.5] s during the effect and returns to <= 0.05 s after the removal;
  reject        the latency stays high through the recovery window (POST-RECOVERY and FAMILY-RECOVERY fail);
  inconclusive  a 35 s scrape gap inside the effect window (telemetry coverage MISSING).
"""
import hashlib
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(HERE)))))

from v2 import common  # noqa: E402

T0 = 1800000000
STEP = 5
EID = 'ep-5f0c1a2b3c4d5e6f7a8b'
SEED = 1901234567
ACT = 'F-SERVICE-LATENCY'
CAMPAIGN, CLUSTER = 'V2-SYNTHETIC-FIXTURES', '00000000-0000-4000-8000-000000000001'
APPLIED, CLEARED = T0 + 400, T0 + 520
BUCKETS = ('0.05', '0.1', '0.25', '0.5', '1', '+Inf')
# 'fine' stage (v4-latency): fast observations in (0.04, 0.05] so a p95 ratio criterion is resolvable under M-1's bucket-width rule
FINE_BUCKETS = ('0.04', '0.05', '0.1', '0.25', '0.5', '1', '+Inf')


def buckets(case):
    return FINE_BUCKETS if case in ('fine', 'anchor', 'anchor-over', 'anchor-readfailed', 'gate-missing', 'gate-heavy') else BUCKETS


# v4-anchor / v4-anchor-over (REVIEW-GEN-F-DELTA-7ab50ff N-2): the executor's AFTER_RESTORE_TAIL anchor and the gen-b N-1
# recovery confirmation, within (3 <= 5) and over (7 > 5) the in-flight bound.
# D-3 (gen-b delta-4 N5-a rate-free TailVerdictFor): pre_removal [applied, cleared) 120 s and attribution [cleared, recovery start)
# 20 s reads, max_inflight 20 s (bound ceil(rate_lo x 20) = 387 at 2400 calls):
#   anchor             2400 / 2400 pre, 3 of 400 tail calls affected: IN_FLIGHT_ONLY, confirmed (PASS)
#   anchor-over        2400 / 2400 pre, 390 of 2000 tail calls affected: ABOVE_IN_FLIGHT_BOUND, confirmed (FAIL, REJECT)
#   anchor-readfailed  the attribution read carries a reason: READ_FAILED, unconfirmed (PASS)
ANCHOR_READS = {'anchor': (2400, 2400, 400, 3, True, ''), 'anchor-over': (2400, 2400, 2000, 390, True, ''),
                'anchor-readfailed': (2400, 2400, 400, 3, False, 'attribution read timed out after 2 attempts')}
RECORD_ANCHOR = {'mode': 'AFTER_RESTORE_TAIL', 'tail_s': 20, 'max_inflight_s': 20.0, 'max_inflight_provenance': 'MEASURED'}


def bounds_of(case):
    return [float(b) for b in buckets(case) if b != '+Inf']


def errors_at(case, s, t):
    """Non-2xx responses of service s in the step ending at t (errors: 3 of 10 under the fault; binomial: 1 of 10 always, 4 under it)."""
    if s != 'svc-001':
        return 0
    if case == 'errors':
        return 3 if APPLIED < t <= CLEARED else 0
    if case == 'binomial':
        return 4 if APPLIED < t <= CLEARED else 1
    return 0
PODS = {'svc-000': 'svc-000-7b9c4d5f6-x2k4m', 'svc-001': 'svc-001-5d8f7c6b9-q7w2n'}


def anchor_confirmation(case):
    """A harness recovery_confirmation (episodeharness.RecoveryConfirmation shape) with its B-shaped pre_removal [applied, cleared)
    and attribution [cleared, recovery start) reads and the 11-field tail_decision TailVerdictFor records (recomputed by
    v4.tail_verdict, the same rule; READ_FAILED when a read carries a reason)."""
    from v2.evaluator import v4
    n_pre, f_pre, n_tail, k, confirmed, attr_reason = ANCHOR_READS[case]
    rec_start = T0 + 540
    d = v4.tail_verdict(n_pre, f_pre, (CLEARED - APPLIED) * 1000000000, (rec_start - CLEARED) * 1000000000,
                        int(RECORD_ANCHOR['max_inflight_s'] * 1e9), n_tail, k)
    if attr_reason:
        d['verdict'] = v4.TAIL_READ_FAILED
    read = {'outcome': 'RECOVERED', 'natural_evidence': True, 'target_replaced': False} if confirmed else \
        {'outcome': 'NOT_OBSERVED', 'natural_evidence': False, 'target_replaced': False}
    attribution = {'window_start': iso(CLEARED), 'window_end': iso(rec_start), 'natural_evidence': False, 'target_replaced': False,
                   'observations': {'exercised_ops': n_tail, 'affected_ops': k, 'mutation_present': 0}}
    if attr_reason:
        attribution['reason'] = attr_reason
    return {'window_start': iso(rec_start), 'window_end': iso(T0 + 700), **read,
            'observations': {'exercised_ops': 1600, 'affected_ops': 0}, 'after_verdict_at': iso(T0 + 700), 'confirmed': confirmed,
            'attribution': attribution, 'tail_affected': k, 'inflight_bound': d['inflight_bound'],
            'pre_removal': {'window_start': iso(APPLIED), 'window_end': iso(CLEARED), 'natural_evidence': False, 'target_replaced': False,
                            'observations': {'exercised_ops': n_pre, 'affected_ops': f_pre, 'target_reachable': 1}},
            'tail_decision': {k_: d[k_] for k_ in ('pre_count', 'pre_failures', 'pre_window_ns', 'failure_lower_p', 'tail_exercised',
                                                   'broken_cdf', 'rate_lower_per_s', 'inflight_bound', 'alpha', 'min_pre_count', 'verdict')}}


def iso(t):
    import time
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(t))


def dump(obj):
    return (json.dumps(obj, indent=1, sort_keys=True) + '\n').encode()


def write(path, raw):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, 'wb') as f:
        f.write(raw)


def slow(case, t):
    """True when the target answers in (0.25, 0.5] s at step t."""
    if case == 'reject':
        return t > APPLIED
    return APPLIED < t <= CLEARED


def build_stage(case, stage, act=ACT):
    steps = list(range(T0, T0 + 901, STEP))
    if case == 'inconclusive':
        steps = [t for t in steps if not (T0 + 430 <= t <= T0 + 460)]
    if case == 'gate-missing':
        steps = [t for t in steps if t != T0 + 300]   # a base-window edge of P without a scrape (a 10 s gap: telemetry still covers)
    labels = {s: {'job': 'arena', 'instance': '10.0.0.%d:8080' % (i + 10), 'pod': PODS[s], 'namespace': 'arena-' + EID, 'service': s}
              for i, s in enumerate(sorted(PODS))}

    def result(series):
        return dump({'status': 'success', 'data': {'resultType': 'matrix', 'result': series}})

    req, hist, up = [], [], []
    for s in sorted(PODS):
        cnt, cnt5, bk = 0, 0, {b: 0 for b in buckets(case)}
        rv, rv5, bv = [], [], {b: [] for b in buckets(case)}
        for t in range(T0, T0 + 901, STEP):
            n = 10  # 2 rps x 5 s
            if case == 'gate-heavy' and s == 'svc-000' and T0 + 10 < t <= T0 + 400 and t % 35 == 0:
                n += 30 + 120 // (1 + (t // 35) % 7)   # bursts with a heavy tail (namespace only; the target is untouched)
            errs = errors_at(case, s, t)
            cnt += n - errs
            cnt5 += errs
            fast = not (s == 'svc-001' and slow(case, t))
            for b in buckets(case):
                if (fast and b != '0.04') or (not fast and b in ('0.5', '1', '+Inf')):
                    bk[b] += n
            if t in steps:
                rv.append([float(t), str(cnt)])
                rv5.append([float(t), str(cnt5)])
                for b in buckets(case):
                    bv[b].append([float(t), str(bk[b])])
        req.append({'metric': dict(labels[s], __name__='http_requests_total', status='200', route='/work'), 'values': rv})
        if case in ('errors', 'binomial') and s == 'svc-001':
            req.append({'metric': dict(labels[s], __name__='http_requests_total', status='500', route='/work'), 'values': rv5})
        for b in buckets(case):
            hist.append({'metric': dict(labels[s], __name__='http_request_duration_seconds_bucket', le=b, route='/work'), 'values': bv[b]})
        up.append({'metric': dict(labels[s], __name__='up'), 'values': [[float(t), '1'] for t in steps]})
    scr = [{'metric': {k: labels[s][k] for k in ('job', 'instance', 'pod', 'namespace')}, 'values': [[float(t), str(t - 1.5)] for t in steps]}
           for s in sorted(PODS)]
    ex = os.path.join(stage, 'prometheus-export')
    write(os.path.join(ex, 'SUMMARY.json'), dump({'namespace': 'arena-' + EID, 'start': float(T0), 'end': float(T0 + 900), 'step_s': float(STEP),
                                                  'metrics': {'http_requests_total': 2, 'http_request_duration_seconds_bucket': 2 * len(buckets(case)), 'up': 2}}))
    write(os.path.join(ex, 'http_requests_total.json'), result(req))
    write(os.path.join(ex, 'http_request_duration_seconds_bucket.json'), result(hist))
    write(os.path.join(ex, 'up.json'), result(up))
    write(os.path.join(ex, 'SCRAPE-TIMESTAMPS.json'), result(scr))
    run = os.path.join(stage, 'run')
    write(os.path.join(run, 'dataset', EID + '.json'), dump({
        'episode_id': EID, 'episode_seed': SEED, 'scenario_shape': 'E2', 'episode_state': 'ARCHIVED', 'cleanup_state': 'COMPLETE',
        'archive_complete': True,
        'phases': {'episode_start': iso(T0), 'episode_end': iso(T0 + 810),
                   'baseline': {'start': iso(T0 + 10), 'end': iso(T0 + 190), 'criterion': 'STABLE', 'consecutive': 3},
                   'observation': {'start': iso(T0 + 190), 'end': iso(T0 + 800)},
                   'faults': [{'fault_id': act, 'applied_at': iso(APPLIED), 'cleared_at': iso(CLEARED),
                               'effect': {'start': iso(APPLIED), 'end': iso(T0 + 460), 'criterion': 'OBSERVED', 'consecutive': 3},
                               # an unconfirmed recovery_confirmation goes with RECOVERY_NOT_OBSERVED (gen-b validateConfirmation:
                               # the scientific recovery is RECOVERED exactly when confirmed)
                               'recovery': {'start': iso(T0 + 540), 'end': iso(T0 + 700), 'consecutive': 3,
                                            'criterion': 'RECOVERY_NOT_OBSERVED' if case in ANCHOR_READS and not ANCHOR_READS[case][4]
                                            else 'RECOVERED'},
                               **({'recovery_anchor': 'AFTER_RESTORE_TAIL', 'recovery_tail_ns': 20 * 1000000000,
                                   'recovery_confirmation': anchor_confirmation(case)} if case in ANCHOR_READS else {})}]},
        'decision': {'disposition': 'TRAINABLE', 'recovery_class': 'RECOVERED'}}))
    write(os.path.join(run, 'journal', EID, act + '.json'), dump({
        'episode_id': EID, 'fault_id': act, 'state': 'RECOVERY_VERIFIED', 'actuation': 'APPLIED', 'recovery': 'RECOVERED',
        'applied_at': iso(APPLIED), 'removed_at': iso(CLEARED)}))
    write(os.path.join(run, 'telemetry', 'episodes', 'episode-x-phase-final-telemetry.json'),
          dump({'capture_status': 'telemetry_complete', 'identity': {'episode_id': EID}}))
    write(os.path.join(run, 'logs', 'episodes', 'episode-x-phase-final-log-capture-diagnostics.json'),
          dump({'complete': True, 'totals': {'containers_uncovered': 0, 'containers_tainted': 0, 'read_errors': 0, 'pods_deleted': 0},
                'watch': {'decode_errors': 0}, 'pods': []}))
    write(os.path.join(run, 'logs', 'episodes', 'episode-x-phase-final-logs.json'), dump({'capture_status': 'logs_complete'}))
    write(os.path.join(stage, 'gate-a', 'RUNNER-END-TIME'), (iso(T0 - 300) + '\n').encode())
    seal_stage(stage)


def seal_stage(stage):
    rels = []
    for root, _, files in os.walk(stage):
        for n in files:
            rels.append(os.path.relpath(os.path.join(root, n), stage))
    lines = []
    for rel in sorted(rels, key=lambda p: p.encode()):
        with open(os.path.join(stage, rel), 'rb') as f:
            lines.append('%s  %s\n' % (hashlib.sha256(f.read()).hexdigest(), rel))
    raw = ''.join(lines).encode()
    write(os.path.join(stage, 'SHA256SUMS'), raw)
    write(stage.rstrip('/') + '.SEAL.sha256', (hashlib.sha256(raw).hexdigest() + '\n').encode())
    return hashlib.sha256(raw).hexdigest()


TOLERANCES = {
    'schema': 'arena.d9.q01-tolerances.v2', 'contract': 'arena.d9.q01.v2', 'status': 'PREREGISTERED',
    'preregistered_by': 'Synthetic Fixture Author', 'preregistered_at': iso(T0 - 3600), 'campaign_id': CAMPAIGN, 'cluster_uid': CLUSTER,
    'baseline_reference': 'EPISODE_INTERNAL_V1',
    'telemetry': {'min_samples': 4, 'max_gap_seconds': 15},
    'timing': {'min_baseline_seconds': 120, 'min_pre_injection_seconds': 60, 'pre_injection_seconds': 180, 'min_effect_seconds': 20,
               'min_recovery_seconds': 20, 'max_clock_skew_seconds': 1, 'min_gate_a_gap_seconds': 120},
    'baseline': {'max_non2xx_ratio': 0.05, 'max_queue_depth': 5, 'require_targets_up': True, 'min_requests_per_second': 0.5},
    'pre_injection': {'non2xx_abs_delta': 0.005, 'p95_rel_delta': 0.25, 'queue_depth_factor': 2, 'queue_depth_add': 5, 'require_targets_up': True},
    'post_recovery': {'non2xx_abs_delta': 0.01, 'p95_rel_delta': 0.25, 'queue_depth_factor': 2, 'queue_depth_add': 5, 'require_targets_up': True},
    'families': {ACT: {'effect_window': {'from': 'applied', 'start_offset_seconds': 15, 'to': 'cleared', 'end_offset_seconds': 0},
                       'effect': [{'metric': 'target_http_p95_delta_s', 'op': '>=', 'value': 0.1}],
                       'recovery': [{'metric': 'target_http_p95_delta_s', 'op': '<=', 'value': 0.05}]}},
    'recovery_observation': {'start_offset_seconds': 20}}


V4_FAMILIES = {
    'v4-latency': ('F02', ACT, {
        'effect': [('f02_p95', 'target_http_p95_delta_s', '>=', 0.1, 'increase', 'threshold', 'thr', 100, 'observations', None, 0.2)],
        'recovery': [('f02_p95_ratio', 'target_http_p95_ratio', '<=', 2.0, 'decrease', 'threshold', 'rec', 100, 'observations', None, 1.0)]}),
    'v4-errors': ('F03', 'F-ERROR-RATE', {
        'effect': [('f03_c4', 'target_non2xx_exact_binomial', '>=', 0.1, 'increase', 'binomial_upper', 'binom', 100, 'requests', None, 0.2),
                   ('f03_delta', 'target_non2xx_ratio_delta', '>=', 0.2, 'increase', 'threshold', 'thr', 100, 'requests', None, 0.25)],
        'recovery': [('f03_band', 'target_non2xx_exact_binomial', '<=', 0.02, 'decrease', 'binomial_band', 'rec', 100, 'requests', 0.0, 0.0)]}),
    'v4-anchor': None,        # = v4-latency's families (filled below)
    'v4-anchor-over': None,
    # non-degenerate (REVIEW-GEN-F-2960a99 M-6): baseline 10 % errors (kB > 0), 40 % under the fault, 10 % in recovery;
    # binomial_upper with an estimated baseline, a consistency check (error_ppm: 1/3 injected -> expected 1/3 + 2/3 x 0.1 = 0.4),
    # and a band around p0 = 0.1 with alpha(n) > 0. The p0 slot carries error_ppm for binomial_fraction_consistency.
    'v4-binomial': ('F03', 'F-ERROR-RATE', {
        'effect': [('f03b_upper', 'target_non2xx_exact_binomial', '>=', 0.1, 'increase', 'binomial_upper', 'binom', 100, 'requests', None, 0.2),
                   ('f03b_delta', 'target_non2xx_ratio_delta', '>=', 0.2, 'increase', 'threshold', 'thr', 100, 'requests', None, 0.25),
                   ('f03b_cons', 'binomial_fraction_consistency', '>=', 0.3, 'increase', 'binomial_two_sided', 'cons', 100, 'requests',
                    1e6 / 3, 0.35)],
        'recovery': [('f03b_band', 'target_non2xx_exact_binomial', '<=', 0.05, 'decrease', 'binomial_band', 'rec', 100, 'requests', 0.1, 0.0)]}),
}
V4_FAMILIES['v4-anchor'] = V4_FAMILIES['v4-anchor-over'] = V4_FAMILIES['v4-anchor-readfailed'] = V4_FAMILIES['v4-guard'] = \
    V4_FAMILIES['v4-latency']
# v4-guard (I4 / I10 1.7): v4-latency's checks plus a guard as in iface contract._guard_check (gate_a_departure, role baseline,
# guard, on_fail INCONCLUSIVE, n_required 12 windows, inflation 1.2); the record carries it in guard_checks. gate_a_departure is
# not specified yet, so Q01-GUARD is MISSING and the outcome INCONCLUSIVE.
GUARD_INFLATION = 1.2
# gate_a_departure.v1 (A's spec e1284f1a): each guard pins its tolerance_ref line; criterion.value = z_crit (10 significant
# digits), z_crit = Phi^-1(1 - alpha / 2), alpha = 0.05 / k_G. A guard with a Gate-A segment kind takes reference, se, nu, blocks
# and the variances from section 5 on the measurement stage's synthetic Gate-A segments (verified there by the evaluator); without
# one the line carries fixed synthetic numbers (no Gate-A series: section 5 is not verified).
#   (id, statistic, window, from the case's Gate-A segments (GATE_SEGMENT_KINDS) or None, fixed (reference, se) without them)
GATE_GUARDS = {
    'v4-guard': [('G-GATE-A', 'lograte', 'pre_injection', None, (3.7, 0.2))],
    'v4-gate-pass': [('g_lograte_base', 'lograte', 'baseline', 'like', None), ('g_ratio_pre', 'ratio', 'pre_injection', 'like', None),
                     ('g_p95_pre', 'p95', 'pre_injection', 'like', None)],
    'v4-gate-departure': [('g_lograte_pre', 'lograte', 'pre_injection', 'low', None), ('g_ratio_base', 'ratio', 'baseline', 'like', None)],
    'v4-gate-departure-recovery': [('g_lograte_pre', 'lograte', 'pre_injection', 'low', None)],
    'v4-gate-missing': [('g_ratio_pre', 'ratio', 'pre_injection', None, (0.001, 0.002)),
                        ('g_lograte_base', 'lograte', 'baseline', None, (3.69, 0.1))],
    'v4-gate-heavy': [('g_lograte_pre', 'lograte', 'pre_injection', 'heavy', None), ('g_lograte_base', 'lograte', 'baseline', 'heavy', None)],
}
GATE_STEP, GATE_LENGTH = 10.0, 180.0   # 18 base windows: B = [T0 + 10, T0 + 190], P = [T0 + 220, T0 + 400]
GATE_SEGMENT_KINDS = {'v4-gate-pass': 'like', 'v4-gate-departure': 'mixed', 'v4-gate-departure-recovery': 'mixed', 'v4-gate-heavy': 'heavy'}


def _lcg(seed):
    x = seed
    while True:
        x = (1103515245 * x + 12345) % (1 << 31)
        yield x


def gate_segments(kind):
    """Synthetic Gate-A segments (I1 world-measurement.v1 segment shape, namespace series per 10 s base window): 'like' the fine
    stage (40 requests +- 4, a sparse error, a rare (0.05, 0.1] observation), 'low' (25 +- 4 requests), 'heavy' (bursts with a
    Pareto-like tail); 'mixed' carries 'low' requests with 'like' errors / latency."""
    out = []
    for si, n in enumerate((300, 260)):
        r = _lcg(7919 + 104729 * si + {'like': 0, 'low': 1, 'heavy': 2, 'mixed': 1}[kind])
        req, err, lw = [], [], []
        for _ in range(n):
            a, b, c = next(r), next(r), next(r)
            base = 25 if kind in ('low', 'mixed') else 40
            q = base + (a % 9) - 4
            if kind == 'heavy':
                u = (b % 10000 + 1) / 10001.0
                q = 40 + min(400, int(4 / u ** 0.8)) - 4
            e = 1 if c % 40 == 0 else 0
            slow = 1 if c % 11 == 0 else 0
            req.append(q)
            err.append(min(e, q))
            lw.append({'0.04': 0, '0.05': q - min(slow, q), '0.1': q, '0.25': q, '0.5': q, '1': q, '+Inf': q})
        out.append({'evidence_id': 'gate-a-seg-%d' % si, 'phase': 'gate_a', 'step_s': GATE_STEP,
                    'namespace': {'requests': req, 'errors': err}, 'latency_windows': {'namespace': lw},
                    'histogram_bounds_s': {'namespace': [0.04, 0.05, 0.1, 0.25, 0.5, 1.0]}})
    return out


def gate_measurement(case):
    kind = GATE_SEGMENT_KINDS.get(case)
    return gate_segments(kind) if kind else None


def gate_line(statistic, window, segs, fixed, k_g):
    """(tolerance_ref line, criterion value) of one guard."""
    from statistics import NormalDist
    from v2.evaluator import v4
    alpha = 0.05 / k_g
    z = NormalDist().inv_cdf(1 - alpha / 2)
    g = {'statistic': statistic, 'series': 'namespace', 'window': window, 'length_s': GATE_LENGTH, 'step_s': GATE_STEP,
         'base_windows': int(GATE_LENGTH / GATE_STEP), 'q': 0.95}
    keys = ['statistic', 'series', 'window', 'length_s', 'step_s', 'base_windows', 'q', 'reference', 'se', 'z_crit', 'alpha']
    if segs is not None:
        got, why = v4.gate_verify(dict(g, k=g['base_windows']), {'segments': segs})
        assert got is not None, why
        g.update(got)
        keys += ['V_window', 'V_reference', 'V_between', 'nu', 'blocks', 'tau_hi_windows']
    else:
        g['reference'], g['se'] = fixed
    g.update(z_crit=z, alpha=alpha)
    line = 'gate_a_departure.v1 ' + ' '.join('%s=%s' % (k, g[k] if isinstance(g[k], str) else repr(g[k]) if isinstance(g[k], float) else g[k])
                                              for k in keys)
    return line, float('%.10g' % z)


def guard_specs(case):
    """[(spec, tolerance_ref)] of the case's guards (spec as the effect / recovery specs; criterion = z_crit, 10 significant digits)."""
    gs = GATE_GUARDS.get(case, [])
    out = []
    for gid, stat, window, kind, fixed in gs:
        line, value = gate_line(stat, window, gate_measurement(case) if kind else None, fixed, len(gs))
        out.append(((gid, 'gate_a_departure', '<=', value, 'increase', 'threshold', 'guard', 18, 'windows', None, 3.0), line))
    return out


GUARD_SPECS = {c: None for c in GATE_GUARDS}   # filled lazily by guard_specs (membership only)
# v4-stationarity (review delta-2): v4-latency's checks plus the contract's NON-guard baseline / stationarity checks, which the
# record carries in stationarity_checks (check.role = the contract role): a baseline level over B and a P-against-B delta.
V4_FAMILIES['v4-stationarity'] = V4_FAMILIES['v4-latency']
STATIONARITY_SPECS = {'v4-stationarity': [
    ('baseline', ('s_base_err', 'baseline_non2xx_level', '<=', 0.05, 'decrease', 'threshold', 'sbase', 100, 'requests', None, 0.0)),
    ('stationarity', ('s_pre_err', 'ns_non2xx_ratio_delta', '<=', 0.02, 'decrease', 'threshold', 'spre', 100, 'requests', None, 0.0))]}
STAGE_OF = {'pass': 'pass', 'reject': 'reject', 'inconclusive': 'inconclusive', 'v4-latency': 'fine', 'v4-errors': 'errors',
            'v4-binomial': 'binomial', 'v4-anchor': 'anchor', 'v4-anchor-over': 'anchor-over', 'v4-anchor-readfailed': 'anchor-readfailed', 'v4-guard': 'fine',
            'v4-stationarity': 'fine', 'v4-gate-pass': 'fine', 'v4-gate-departure': 'fine', 'v4-gate-missing': 'gate-missing',
            'v4-gate-heavy': 'gate-heavy', 'v4-gate-departure-recovery': 'fine'}
for _c in ('v4-gate-pass', 'v4-gate-departure', 'v4-gate-missing', 'v4-gate-heavy'):
    V4_FAMILIES[_c] = V4_FAMILIES['v4-latency']
# v4-gate-departure-recovery (D-STAT-5, iface 1.9): v4-latency with the recovery ratio criterion lowered to <= 0.5 (measured 1.0:
# FAIL) and a measured lograte departure: the recovery FAIL becomes MISSING GUARD_DEPARTURE, the outcome INCONCLUSIVE.
V4_FAMILIES['v4-gate-departure-recovery'] = ('F02', ACT, {
    'effect': V4_FAMILIES['v4-latency'][2]['effect'],
    'recovery': [('f02_p95_ratio', 'target_http_p95_ratio', '<=', 0.5, 'decrease', 'threshold', 'rec', 100, 'observations', None, 1.0)]})
FAMILY_OF = {'pass': ('F02', ACT), 'reject': ('F02', ACT), 'inconclusive': ('F02', ACT)}
DERIVATION_SHA = hashlib.sha256(b'synthetic derivation').hexdigest()


def rank_rule(test):
    """The stated rank rule (I4 1.3 enum) of a fixture check: holm_stepdown for the binomial_upper families, else bonferroni."""
    return 'holm_stepdown' if test == 'binomial_upper' else 'bonferroni'


def _crit(spec, bounds, guard=False, role=None, m=1, tolerance_ref=None):
    from v2.iface import metrics as i10
    cid, metric, op, value, direction, test, fam, n, unit, p0, mde = spec
    hist = i10.CATALOGUE[metric]['histogram']
    chk = {'id': cid, 'h0': 'H0 of %s' % cid, 'h1': 'H1 of %s' % cid, 'direction': direction, 'test': test,
           'alpha_allocated': {'holm_family': fam, 'family_alpha': 0.05, 'm': m, 'design_alpha': 0.05 / m, 'rank_rule': rank_rule(test)},
           'n_required': {'value': n, 'unit': unit},
           'n_effective_inflation': GUARD_INFLATION if guard else 1.4,   # = the contract check's n_effective_rule.inflation
           'histogram_resolution': {'applies': hist, 'bounds_s': list(bounds) if hist else None}}   # = the contract check's (M-1)
    if guard:
        chk.update(guard=True, on_fail='INCONCLUSIVE')
    if role is not None:
        chk['role'] = role   # stationarity_checks only
    if tolerance_ref is not None:
        chk['tolerance_ref'] = tolerance_ref   # guard_checks: = the contract check's
    if p0 is not None and metric == 'binomial_fraction_consistency':
        chk['error_ppm'] = p0
    elif p0 is not None:
        chk['p0'] = p0
    return {'metric': metric, 'op': op, 'value': value, 'check': chk}


def tolerances_for(case):
    if case not in V4_FAMILIES:
        return TOLERANCES
    fam, act, crit = V4_FAMILIES[case]
    t = json.loads(json.dumps(TOLERANCES))
    t['schema'], t['contract'] = 'arena.d9.q01-tolerances.v4', 'arena.d9.q01.v4'
    t['shape'] = {'scenario_shape': 'E2', 'fault_count': 1}
    t['derivation'] = {'derivation_sha256': DERIVATION_SHA, 'policy_sha256': policy_sha(), 'frozen_at': iso(T0 + 300)}
    b = bounds_of(STAGE_OF[case])
    t['families'] = {act: {'effect_window': TOLERANCES['families'][ACT]['effect_window'],
                           'effect': [_crit(c, b) for c in crit['effect']], 'recovery': [_crit(c, b) for c in crit['recovery']]}}
    if case == 'v4-binomial':
        t['baseline'] = dict(t['baseline'], max_non2xx_ratio=0.1)   # the world's healthy error level is 5 % (namespace)
    if STAGE_OF[case] in ANCHOR_READS:
        t['recovery_anchor'] = dict(RECORD_ANCHOR)
    if case in GUARD_SPECS:
        gs = guard_specs(case)
        t['guard_checks'] = [_crit(g, b, guard=True, m=len(gs), tolerance_ref=ref) for g, ref in gs]
    if case in STATIONARITY_SPECS:
        t['stationarity_checks'] = [_crit(sp, b, role=r) for r, sp in STATIONARITY_SPECS[case]]
    return common.stamp(t)


def policy_sha():
    from v2.iface import derivation
    return derivation.example_policy()['content_sha256']


def contract_for(case, tol_raw, tol, measurement_sums):
    """A valid I4 experiment-contract.v2 (iface/contract.py) binding the case's record."""
    fam, act = V4_FAMILIES[case][:2] if case in V4_FAMILIES else FAMILY_OF[case]
    if case in V4_FAMILIES:
        specs = [('effect', x) for x in V4_FAMILIES[case][2]['effect']] + [('recovery', x) for x in V4_FAMILIES[case][2]['recovery']] + \
                list(STATIONARITY_SPECS.get(case, [])) + [('guard', x) for x, _ in guard_specs(case)]
    else:
        specs = [('effect', ('F02-P95', 'target_http_p95_delta_s', '>=', 0.1, 'increase', 'threshold', 'episode', 100, 'observations', None, 0.2)),
                 ('recovery', ('F02-P95-RECOVERY', 'target_http_p95_delta_s', '<=', 0.05, 'decrease', 'threshold', 'episode', 100, 'observations', None, 0.0))]
    return make_contract('synthetic-%s' % case, fam, act, 'svc-001', None, specs, tol_raw, tol, measurement_sums=measurement_sums,
                         bounds=bounds_of(STAGE_OF[case]), guard_refs={x[0]: ref for x, ref in guard_specs(case)})


def make_contract(contract_id, fam, act, service, slot, specs, tol_raw, tol, freeze=T0 + 300, base_at=T0, must_validate=True,
                  measurement_sums=None, bounds=(0.05, 0.1, 0.25, 0.5, 1.0), planning=None, guard_refs=None):
    """A valid I4 contract: specs = [(role, (id, metric, op, value, direction, test, holm_family, n, unit, p0, mde))]."""
    from v2.iface import contract as i4, executor as i5, metrics as i10
    base = i4.example()
    c = {k: v for k, v in base.items() if k not in ('content_sha256', 'scientific_sha256', 'executor', 'injection_at')}
    c['contract_id'], c['status'] = contract_id, 'FROZEN'
    c['scope'] = dict(c['scope'], families=[fam])
    c['schedule'] = {'steps': [{'step_id': 'm1', 'family': fam, 'offset_s': 400, 'ttl_s': 120}]}
    lc = c['lifecycle']
    c['lifecycle'] = {'discovery': dict(lc['discovery'], at=iso(base_at - 7200)),
                      'pre_injection_measurement': dict(lc['pre_injection_measurement'], at=iso(base_at - 5400)),
                      'derivation': dict(lc['derivation'], at=iso(base_at - 3600)),
                      'freeze': dict(lc['freeze'], at=iso(freeze), inputs={'tolerances_sha256': hashlib.sha256(tol_raw).hexdigest(),
                                                                           'derivation_sha256': DERIVATION_SHA}),
                      'admission': None}
    c['freeze_at'] = iso(freeze)
    fams = {}
    for _, sp in specs:
        fams[sp[6]] = fams.get(sp[6], 0) + 1
    checks = []
    tmpl = base['acceptance']['checks'][0]
    for role, sp in specs:
        cid, metric, op, value, direction, test, hf, n, unit, p0, mde = sp
        m = fams[hf]
        hist = i10.CATALOGUE[metric]['histogram']
        checks.append(dict(tmpl, id=cid, role=role, metric=metric, direction=direction, h0='H0 of %s' % cid, h1='H1 of %s' % cid,
                           criterion={'op': op, 'value': value, 'unit': i10.CATALOGUE[metric]['unit']},
                           alpha_allocated=dict(tmpl['alpha_allocated'], holm_family=hf, m=m, design_alpha=0.05 / m, rank_rule=rank_rule(test)),
                           power={'target': 0.8, 'at_mde': 0.9}, mde_ref=dict(tmpl['mde_ref'], family=fam, metric=metric, value=mde),
                           n_required={'value': n, 'unit': unit, 'formula': 'synthetic fixture'},
                           histogram_resolution={'applies': hist, 'bounds_s': list(bounds) if hist else None,
                                                 'halfwidth_at_criterion': 0.075 if hist else None, 'rule': 'synthetic fixture'}))
        if role == 'guard':   # as iface contract._guard_check (1.7)
            checks[-1].update(role='baseline', guard=True, on_fail='INCONCLUSIVE', tolerance_ref=(guard_refs or {})[cid],   # D-STAT-2
                              n_effective_rule=dict(checks[-1]['n_effective_rule'], method='batch_means', inflation=GUARD_INFLATION),
                              disposition_rules=dict(checks[-1]['disposition_rules'],
                                                     inconclusive={'n_below': 'n_required_x_inflation', 'max_gap_s': 15}))
    holm = any(sp[5] == 'binomial_upper' for _, sp in specs)
    # I4 1.3: no tolerances path (bound by sha only; outside the scientific view), family_wise.method holm | bonferroni
    c['acceptance'] = dict(base['acceptance'], checks=checks, tolerances={
        'sha256': hashlib.sha256(tol_raw).hexdigest(), 'schema': tol['schema'],
        'derivation_sha256': DERIVATION_SHA, 'policy_sha256': policy_sha()},
        family_wise=dict(base['acceptance']['family_wise'], method='holm' if holm else 'bonferroni',
                         controlled=base['acceptance']['family_wise']['controlled'] if holm else
                         'Bonferroni over the m checks of one family: each check at design_alpha = family_wise.alpha / m'))
    # I4 1.3: the adopted policy and the pre-injection measurement seal (both strictly before the freeze)
    c['policy_adoption'] = {'policy_sha256': policy_sha(), 'status': 'ADOPTED',
                            'proposal': {'id': 'V2-SC-1-r6-SYNTHETIC', 'sha256': hashlib.sha256(b'synthetic proposal').hexdigest()},
                            'adoption_record': {'schema': 'odys.factory.v2.policy-adoption.v1', 'sha256': hashlib.sha256(b'synthetic adoption').hexdigest()},
                            'decided_at': iso(base_at - 2000), 'decided_by': 'Synthetic Fixture Author'}
    c['measurement_seal'] = {'sealed_at': iso(base_at - 4000), 'stage_sums_sha256': measurement_sums or hashlib.sha256(b'synthetic measurement').hexdigest(),
                             'stage_id': '%s.gate-a' % contract_id}
    c['v1_reference'] = {'governing': False, 'source': 'synthetic fixture: no V1 reference', 'labels': {}, 'envelope_rule': None}
    mem = base['members']['by_step']['m1']
    m1 = dict(mem, family=fam, actuator=act, target={'service': service, 'slot': slot})
    if planning is not None:
        m1['planning'] = planning
    c['members'] = {'compound_spec': None, 'by_step': {'m1': m1}}
    c['evaluation'] = {'evaluator_id': 'odys-v2-independent-evaluator', 'version': '1'}
    c['scientific_sha256'] = i4.scientific_sha256(c)
    c['executor'] = {'schema': 'odys.factory.v2.executor-config.v1', 'sha256': i5.example(c['scientific_sha256'])['content_sha256']}
    c = common.stamp(c)
    from v2.evaluator import evaluate as E
    problems = E.contract_problems(c)   # iface contract.validate plus the I4 1.3 rules (until 1.3 lands on this branch)
    assert not (must_validate and problems), problems
    return c


def identity_for(case, contract, pin):
    from v2.iface import identity as i9
    rec = common.stamp({'schema': i9.SCHEMA, 'identity_id': 'synthetic-%s.identity' % case, 'seed': SEED, 'case_id': 'synthetic-%s' % case,
                        'domain_sha256': hashlib.sha256(b'synthetic domain').hexdigest(),
                        'plan_sha256': hashlib.sha256(b'synthetic plan').hexdigest(), 'contract_sha256': contract['scientific_sha256'],
                        'executor_config_sha256': contract['executor']['sha256'], 'episode_id': EID, 'stage_seals': {'episode': pin},
                        'evaluation_result_sha256': None,
                        'seed_ledger': {'schema': i9.LEDGER_SCHEMA, 'grant_id': 'synthetic-grant', 'partition': 0,
                                        'claim_event_sha256': hashlib.sha256(b'synthetic claim').hexdigest(), 'consume_event_sha256': None},
                        'recorded_at': iso(T0 + 900)})
    problems = i9.validate(rec)
    assert not problems, problems
    return rec


def build_case(case, out):
    d = os.path.join(out, case)
    build_stage(STAGE_OF[case], os.path.join(d, 'stage'), V4_FAMILIES[case][1] if case in V4_FAMILIES else ACT)
    tol = tolerances_for(case)
    traw = dump(tol)
    write(os.path.join(d, 'tolerances.json'), traw)
    with open(os.path.join(d, 'stage.SEAL.sha256')) as f:
        pin = f.read().strip()
    meas = os.path.join(d, 'measurement')   # the sealed pre-injection measurement (I4 1.3 measurement_seal)
    wm = {'schema': 'odys.factory.v2.world-measurement.v1', 'case': case, 'note': 'synthetic pre-injection measurement stage',
          'measured_at': iso(T0 - 4100)}
    if gate_measurement(case) is not None:
        wm['segments'] = gate_measurement(case)   # the sealed Gate-A per-window series (section 5)
    write(os.path.join(meas, 'world-measurement.json'), dump(wm))
    seal_stage(meas)
    with open(os.path.join(meas, 'SHA256SUMS'), 'rb') as f:
        msums = hashlib.sha256(f.read()).hexdigest()
    contract = contract_for(case, traw, tol, msums)
    write(os.path.join(d, 'contract.json'), dump(contract))
    act = V4_FAMILIES[case][1] if case in V4_FAMILIES else ACT
    subject = {'episode_id': EID, 'seed': SEED, 'actuator_id': act, 'target_service': 'svc-001', 'target_slot': '',
               'queues_declared': False, 'campaign_id': CAMPAIGN, 'cluster_uid': CLUSTER, 'gate_a_end': iso(T0 - 300)}
    write(os.path.join(d, 'subject.json'), dump(subject))
    write(os.path.join(d, 'identity.json'), dump(identity_for(case, contract, pin)))
    if case in V4_FAMILIES:
        write(os.path.join(d, 'independent-checks.json'), dump(independent_checks(d)))


CASES = ('pass', 'reject', 'inconclusive', 'v4-latency', 'v4-errors', 'v4-binomial', 'v4-anchor', 'v4-anchor-over', 'v4-guard',
         'v4-stationarity', 'v4-gate-pass', 'v4-gate-departure', 'v4-gate-missing', 'v4-gate-heavy', 'v4-gate-departure-recovery',
         'v4-anchor-readfailed')


def independent_checks(case_dir):
    """The independent evaluator's per-check results in the Go verdict shape ({id, status, values}, check order): the M-6 handoff
    the Go cmd/v2-q01 test compares v2-q01 -contract with (status exactly, values 1e-9 relative, key by key)."""
    from v2.evaluator import gojson, q01, tolerances as T
    with open(os.path.join(case_dir, 'subject.json')) as f:
        sub = json.load(f)
    sub['stage_dir'] = os.path.join(case_dir, 'stage')
    sub['gate_a_end'] = gojson.GoTime.parse(sub['gate_a_end'])
    with open(os.path.join(case_dir, 'tolerances.json'), 'rb') as f:
        raw = f.read()
    from v2.evaluator import v4
    prev = v4.set_gate_a_departure_enabled(os.path.basename(case_dir).startswith('v4-gate-'))   # the Go test enables it alike
    try:
        v = q01.Evaluation(sub, T.parse(raw), hashlib.sha256(raw).hexdigest()).verdict()
    finally:
        v4.set_gate_a_departure_enabled(prev)
    return [{'id': c['id'], 'status': c['status'], 'values': c['values']} for c in v['checks']]


def build_binomial_window(out):
    """binomial-window/: one export of the target svc-001 scraped every 10 s over [T0, T0 + 200]: /work at 7 rps 200 + 3 rps 500,
    /healthz 1 rps 200 and /readyz 1 rps 503; every endpoint counts (I10 1.6: no endpoint filter).
    Aligned window [T0 + 100, T0 + 200]: n = 1200, k = 400. Window [T0 + 105, T0 + 200] (5 s after a scrape): n = 1080, k = 360."""
    lab = {'job': 'arena', 'instance': '10.0.0.11:8080', 'pod': PODS['svc-001'], 'namespace': 'arena-' + EID, 'service': 'svc-001'}
    steps = list(range(T0, T0 + 201, 10))
    series = []
    for ep, status, rps in (('/work', '200', 7), ('/work', '500', 3), ('/healthz', '200', 1), ('/readyz', '503', 1)):
        series.append({'metric': dict(lab, __name__='http_requests_total', endpoint=ep, status=status),
                       'values': [[float(t), str(rps * (t - T0))] for t in steps]})
    ex = os.path.join(out, 'binomial-window', 'prometheus-export')
    write(os.path.join(ex, 'SUMMARY.json'), dump({'namespace': 'arena-' + EID, 'start': float(T0), 'end': float(T0 + 200), 'step_s': 10.0}))
    write(os.path.join(ex, 'http_requests_total.json'), dump({'status': 'success', 'data': {'resultType': 'matrix', 'result': series}}))


def main(argv):
    out = argv[1]
    for d in CASES + ('binomial-window',):
        if os.path.exists(os.path.join(out, d)):
            raise SystemExit('%s exists: generate into an empty directory (a re-seal over an old SHA256SUMS would change the stage)' % os.path.join(out, d))
    for case in CASES:
        build_case(case, out)
    build_binomial_window(out)
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
