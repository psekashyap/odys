"""Scientific measurement engine (odys.factory.v2.measurement.v1).

Works on Prometheus range data in the API's matrix shape ({'data': {'result': [{'metric': {...}, 'values': [[t, v], ...]}]}}),
which is also the shape of the V1 prometheus-export evidence, so the same code measures V1 history and V2 live runs.

Every measurement returns {value, n, ci, status, reason}. status is MEASURED, MISSING (no / insufficient data - a measurement
failure) or INVALID (data present but unusable, e.g. a gap longer than the allowed scrape gap). A scientific FAIL is decided only by
comparing a MEASURED value with a registered contract (calibration.compare); this module never decides pass/fail.
"""
import math

from . import common

Z95 = 1.959963984540054


def series(export, **match):
    out = []
    for s in (export or {}).get('data', {}).get('result', []) or []:
        m = s.get('metric') or {}
        if all((m.get(k) == v) if not callable(v) else v(m.get(k)) for k, v in match.items()):
            out.append(s)
    return out


def increase(values, a, b):
    """Counter increase over [a, b]; a reset counts from zero (Prometheus semantics). None if < 2 samples. Also returns resets."""
    v = [(float(t), float(x)) for t, x in values if a <= float(t) <= b]
    before = [(float(t), float(x)) for t, x in values if float(t) < a]
    if before:
        v = [before[-1]] + v
    if len(v) < 2:
        return None, 0
    inc, resets = 0.0, 0
    for (_, x0), (_, x1) in zip(v, v[1:]):
        if x1 >= x0:
            inc += x1 - x0
        else:
            inc += x1
            resets += 1
    return inc, resets


def wilson(k, n, z=Z95):
    if n <= 0:
        return None
    p = k / n
    den = 1 + z * z / n
    c = (p + z * z / (2 * n)) / den
    h = z * math.sqrt(p * (1 - p) / n + z * z / (4 * n * n)) / den
    return [max(0.0, c - h), min(1.0, c + h)]


def binom_tail_outside(n, p, tol):
    """P(|X/n - p| > tol) for X ~ Bin(n, p): the false-fail rate of a +-tol acceptance band for an exact injector."""
    if n <= 0:
        return None
    s = 0.0
    lp, lq = math.log(p), math.log(1 - p)
    for x in range(n + 1):
        if abs(x / n - p) > tol + 1e-12:
            s += math.exp(math.lgamma(n + 1) - math.lgamma(x + 1) - math.lgamma(n - x + 1) + x * lp + (n - x) * lq)
    return min(1.0, s)


def m(value, status='MEASURED', n=None, ci=None, reason=None, **extra):
    r = {'value': value, 'status': status, 'n': n, 'ci95': ci, 'reason': reason}
    r.update(extra)
    return r


def error_ratio(export, a, b, match=None, ok=lambda s: str(s).startswith(('2', '3'))):
    """Non-OK request ratio over [a, b] from a request counter with a `status`/`code` label, with Wilson 95% CI."""
    match = match or {}
    tot = bad = 0.0
    nser = resets = 0
    for s in series(export, **match):
        x, r = increase(s.get('values') or [], a, b)
        if x is None:
            continue
        nser += 1
        resets += r
        tot += x
        code = (s.get('metric') or {}).get('status', (s.get('metric') or {}).get('code', ''))
        if not ok(code):
            bad += x
    if not nser or tot <= 0:
        return m(None, 'MISSING', reason='no request counter increase in the window', series=nser)
    n = int(round(tot))
    k = int(round(bad))
    return m(bad / tot, n=n, ci=wilson(k, n), k=k, series=nser, counter_resets=resets)


def rate(export, a, b, match=None):
    tot = 0.0
    nser = 0
    for s in series(export, **(match or {})):
        x, _ = increase(s.get('values') or [], a, b)
        if x is not None:
            tot += x
            nser += 1
    if not nser or b <= a:
        return m(None, 'MISSING', reason='no counter in the window')
    return m(tot / (b - a), n=int(round(tot)), series=nser, unit='per_second')


def histogram_quantile(export, a, b, q, match=None):
    """Quantile of a Prometheus histogram (`le` buckets) over [a, b], linear interpolation inside the bucket."""
    buckets = {}
    for s in series(export, **(match or {})):
        le = (s.get('metric') or {}).get('le')
        if le is None:
            continue
        x, _ = increase(s.get('values') or [], a, b)
        if x is None:
            continue
        ub = math.inf if le in ('+Inf', 'Inf') else float(le)
        buckets[ub] = buckets.get(ub, 0.0) + x
    if not buckets or math.inf not in buckets or buckets[math.inf] <= 0:
        return m(None, 'MISSING', reason='no histogram buckets with observations in the window')
    les = sorted(buckets)
    total = buckets[math.inf]
    rank = q * total
    prev_le, prev_c = 0.0, 0.0
    for le in les:
        c = buckets[le]
        if c >= rank:
            if le == math.inf:
                return m(prev_le, n=int(total), reason='quantile in the +Inf bucket: lower bound reported', bound='lower')
            frac = 0 if c == prev_c else (rank - prev_c) / (c - prev_c)
            return m(prev_le + (le - prev_le) * frac, n=int(total), unit='seconds')
        prev_le, prev_c = le, c
    return m(None, 'INVALID', reason='non-monotone buckets')


def freshness(export, at, scrape_interval_s, max_gap_factor=3.0, match=None):
    """Age of the newest sample at `at`, and the largest inter-sample gap; INVALID if a gap exceeds max_gap_factor x interval."""
    newest, worst = None, 0.0
    for s in series(export, **(match or {})):
        ts = sorted(float(t) for t, _ in s.get('values') or [] if float(t) <= at)
        if not ts:
            continue
        newest = max(newest or ts[-1], ts[-1])
        worst = max([worst] + [b - a for a, b in zip(ts, ts[1:])])
    if newest is None:
        return m(None, 'MISSING', reason='no samples')
    st = 'INVALID' if worst > max_gap_factor * scrape_interval_s else 'MEASURED'
    return m(at - newest, st, max_gap_s=worst, unit='seconds',
             reason=None if st == 'MEASURED' else 'scrape gap %.1f s > %.1f x %.1f s' % (worst, max_gap_factor, scrape_interval_s))


def windowed(export, a, b, step_s, fn):
    """Apply fn(export, t0, t1) on consecutive windows -> [(t1, measurement)]."""
    out, t = [], a
    while t + step_s <= b + 1e-9:
        out.append((t + step_s, fn(export, t, t + step_s)))
        t += step_s
    return out


def recovery_time(points, fault_cleared_at, band, consecutive=3):
    """First time after fault removal when `consecutive` successive windowed values lie inside band=[lo, hi].
    points = [(t, measurement)]. Returns seconds after removal, or MISSING/INVALID with a reason."""
    lo, hi = band
    run, first = 0, None
    seen = 0
    for t, x in points:
        if t < fault_cleared_at:
            continue
        if x.get('status') != 'MEASURED' or x.get('value') is None:
            run, first = 0, None
            continue
        seen += 1
        if lo <= x['value'] <= hi:
            run += 1
            first = first if first is not None else t
            if run >= consecutive:
                return m(first - fault_cleared_at, unit='seconds', n=seen, band=band)
        else:
            run, first = 0, None
    if not seen:
        return m(None, 'MISSING', reason='no measured window after fault removal')
    return m(None, 'MEASURED', reason='not recovered inside the observation window', recovered=False, n=seen, band=band)


def baseline_band(points, k=3.0, floor=0.0):
    """Baseline band mean +- k*sd from in-episode healthy windows (needs >= 5 measured windows)."""
    vals = [x['value'] for _, x in points if x.get('status') == 'MEASURED' and x.get('value') is not None]
    if len(vals) < 5:
        return None, m(None, 'MISSING', reason='fewer than 5 measured baseline windows (%d)' % len(vals))
    mu = sum(vals) / len(vals)
    sd = math.sqrt(sum((v - mu) ** 2 for v in vals) / (len(vals) - 1))
    lo, hi = max(floor, mu - k * sd), mu + k * sd
    return [lo, hi], m(mu, n=len(vals), sd=sd, band=[lo, hi])


def measure_episode(export, phases, scrape_interval_s=5, step_s=15, request_match=None, latency_match=None):
    """Standard measurement set over an episode with phases {baseline:[a,b], fault:[a,b], recovery:[a,b]}.
    Returns odys.factory.v2.measurement.v1 (all values real, from the export)."""
    out = {'schema': common.schema('measurement'), 'phases': phases, 'scrape_interval_s': scrape_interval_s, 'metrics': {}}
    reqm = request_match or {'__name__': 'http_requests_total'}
    for ph, (a, b) in phases.items():
        out['metrics'][ph] = {
            'error_ratio': error_ratio(export, a, b, reqm),
            'request_rate': rate(export, a, b, reqm),
            'latency_p50': histogram_quantile(export, a, b, 0.5, latency_match) if latency_match else m(None, 'MISSING', reason='no latency histogram selected'),
            'latency_p99': histogram_quantile(export, a, b, 0.99, latency_match) if latency_match else m(None, 'MISSING', reason='no latency histogram selected'),
            'freshness': freshness(export, b, scrape_interval_s, match=reqm),
        }
    if 'baseline' in phases and 'fault' in phases:
        ba, bb = phases['baseline']
        pts = windowed(export, ba, bb, step_s, lambda e, x, y: error_ratio(e, x, y, reqm))
        band, base = baseline_band(pts, floor=0.0)
        out['baseline_error_band'] = base
        if band and 'recovery' in phases:
            ra, rb = phases['recovery']
            rpts = windowed(export, ra, rb, step_s, lambda e, x, y: error_ratio(e, x, y, reqm))
            out['recovery_time'] = recovery_time(rpts, ra, band)
    return out
