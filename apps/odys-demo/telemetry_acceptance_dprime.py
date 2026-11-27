"""Rule D' (D-PRIME-1): separately versioned evaluator-side pre-roll rule for genuine-5 s telemetry acceptance.

PREREGISTERED in docs/odys-integration/RULE-D-PRIME-PREREGISTRATION.md (committed before any run of this rule on the
overnight views or the raw scrape capture). It does NOT change or replace the frozen rule: telemetry_acceptance.py
(sha256 FROZEN_SHA256 below, asserted at import) is imported unchanged and its A, B, C checks and its verdict are
reported verbatim. D' only adds a second, separately named verdict.

Frozen rule D: metrics_from = start - 15 s, and >= 3 pre-roll samples (at < start) per counter series.
Rule D' (D-PRIME-1): metrics_from = start - 15 s (frozen clause 1, unchanged), and every counter series either has
>= 3 pre-roll samples (frozen clause 2, unchanged) or is BORN_IN_WINDOW_VERIFIED: its birth inside the window is
proven by the raw scrape record. The view alone can never prove that: a 5 s range read fills gaps through the 5 m
lookback, so a missing stretch looks continuous. D' therefore needs two EVALUATOR-class inputs beside the Brain-safe
view: the archived raw Brain-plane record (observation/brain-metrics-5s.json, full label sets incl. pod/instance) and a
raw scrape capture (a Prometheus range-vector read of the same selector, i.e. the real scrape samples) covering
(metrics_from, end].

A view counter series s with < 3 pre-roll samples is BORN_IN_WINDOW_VERIFIED iff:
  J   it joins to >= 1 raw-record series r (same __name__, service and every Brain label value the view carries, a
      closed-set 'other' matching any value; identical in-window sample list) and EVERY such r passes D1-D6;
  D1  RAW_PRESENT: the capture has the series with r's exact full label set, and its target's `up` series;
  D2  BORN_IN_WINDOW: its first real scrape b is at or after window.start (a series scraped in the pre-roll needs the
      frozen 3 samples);
  D3  BIRTH_EVIDENCE: either the target is NEW (its first `up` sample is later than metrics_from + 5 s + 1 s, so it
      was not a scrape target at metrics_from), or the target was scraped successfully (up == 1) at least once before
      b and the series was absent from that scrape (a counter child once exposed stays exposed, so it was created
      after that scrape and started at 0);
  D4  BACKED: every view sample at t is backed by a real scrape of the series in (t - 5 s, t] with the same value
      (never a lookback-filled, interpolated or resampled point);
  D5  COMPLETE: every real scrape of the series in (metrics_from, end] appears at its grid instant (no dropped point);
  D6  COUNTER: the real scrape values are finite, >= 0 and never decrease (a decrease is a reset, never admitted).

Verdict GENUINE_5S_VERIFIED_DPRIME_1 iff the frozen A, B and C checks pass and D' passes; otherwise
NOT_VERIFIED_DPRIME_1. It is never written as GENUINE_5S_VERIFIED.

    python3 -I -B apps/odys-demo/telemetry_acceptance_dprime.py assess   --view V --record R --scrapes S [--out F]
    python3 -I -B apps/odys-demo/telemetry_acceptance_dprime.py controls --view V --record R --scrapes S [--out F]
"""
import argparse
import datetime
import hashlib
import json
import math
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
FROZEN_SHA256 = '448869694962c84f5ae3692cc6a6e1fe125a4eea78b566ce8adf31b2b8033dfd'
with open(os.path.join(HERE, 'telemetry_acceptance.py'), 'rb') as _fh:
    if hashlib.sha256(_fh.read()).hexdigest() != FROZEN_SHA256:
        raise SystemExit('REFUSED: telemetry_acceptance.py is not the frozen rule (sha256 mismatch)')
import telemetry_acceptance as ta  # noqa: E402  (frozen, unchanged)

RULE = 'D-PRIME-1'
VERDICT_OK, VERDICT_NO = 'GENUINE_5S_VERIFIED_DPRIME_1', 'NOT_VERIFIED_DPRIME_1'
STEP_MS = 5000
NEW_TARGET_SLACK_MS = 1000
CLOSED = ('kind', 'op', 'outcome', 'reason', 'attempt')
FIELDS = ('endpoint', 'status', 'call_slot', 'queue_slot', 'datastore_slot', 'kind', 'op', 'outcome', 'reason',
          'attempt', 'le')


# ---- time ---------------------------------------------------------------------------------------------------------
_SEC = {}


def ns(s):
    """RFC3339(Nano) UTC -> integer ns (exact)."""
    base, _, frac = s.rstrip('Z').partition('.')
    sec = _SEC.get(base)
    if sec is None:
        sec = _SEC[base] = int(datetime.datetime.strptime(base, '%Y-%m-%dT%H:%M:%S').replace(
            tzinfo=datetime.timezone.utc).timestamp())
    return sec * 10**9 + int((frac + '000000000')[:9])


def ms_of(s):
    n = ns(s)
    return n // 10**6


def raw_ms(t):
    return int(round(float(t) * 1000))


# ---- inputs -------------------------------------------------------------------------------------------------------
_TOK = re.compile(r'"(?:[^"\\]|\\.)*"|[\[\]{}]')


def _skip(text, i):
    """End index of the JSON value starting at text[i], without building it (strings are skipped whole)."""
    if text[i] not in '[{':
        return json.JSONDecoder().raw_decode(text, i)[1]
    depth = 0
    for m in _TOK.finditer(text, i):
        c = m.group()
        if c in '[{':
            depth += 1
        elif c in ']}':
            depth -= 1
            if depth == 0:
                return m.end()
    raise ValueError('unterminated JSON value')


def load_view_metrics(path):
    """Only window and metrics of a BrainView; the other planes are skipped, never decoded (memory)."""
    with open(path) as fh:
        text = fh.read()
    dec = json.JSONDecoder()
    i = text.index('{') + 1
    out = {}
    while True:
        while text[i] in ' \n\r\t,':
            i += 1
        if text[i] == '}':
            break
        key, i = dec.raw_decode(text, i)
        while text[i] in ' \n\r\t:':
            i += 1
        if key in ('window', 'metrics', 'schema_version'):
            out[key], i = dec.raw_decode(text, i)
        else:
            i = _skip(text, i)
    return out


def load_scrapes(path):
    """Raw scrape capture: {'time': <eval s>, 'query': '<selector>[<n>ms]', 'resp': <Prometheus matrix response>}."""
    with open(path) as fh:
        d = json.load(fh)
    m = re.search(r'\[(\d+)ms\]$', d['query'])
    if not m or d['resp'].get('status') != 'success' or d['resp']['data']['resultType'] != 'matrix':
        raise ValueError('scrape capture is not a range-vector matrix read')
    # Prometheus v2 parseTime rounds the evaluation time to the millisecond; a v2 range selector [r] at T selects the
    # closed interval [T - r, T] (left-open only from Prometheus 3.0).
    sec, frac = divmod(float(d['time']), 1.0)
    hi = int(sec) * 1000 + int(math.floor(frac * 1000 + 0.5))
    return {'cover_lo_ms': hi - int(m.group(1)), 'cover_hi_ms': hi, 'query': d['query'], 'result': d['resp']['data']['result']}


def key_of(labels):
    return tuple(sorted(labels.items()))


def index_scrapes(scr):
    series, up = {}, {}
    for x in scr['result']:
        pts = [(raw_ms(t), v) for t, v in x['values']]
        series[key_of(x['metric'])] = pts
        if x['metric'].get('__name__') == 'up':
            up[target_of(x['metric'])] = pts
    return series, up


def target_of(labels):
    return tuple((k, labels.get(k)) for k in ('instance', 'job', 'namespace', 'pod'))


# ---- the rule -----------------------------------------------------------------------------------------------------
def view_samples(s):
    return [(ms_of(p['at']), float(p['value'])) for p in s['samples']]


def record_samples(r, lo_ns, hi_ns):
    """The record's samples inside [metrics_from, end], compared in exact ns like the projector's window (D-PRIME-1
    addendum A1: a millisecond comparison admitted the grid point just before a sub-ms metrics_from)."""
    out = []
    for p in r['Samples']:
        n = ns(p['At'])
        try:
            v = float(p['Value'])
        except ValueError:
            continue
        if lo_ns <= n <= hi_ns and not math.isnan(v) and not math.isinf(v):
            out.append((n // 10**6, v))
    return out


def label_match(s, L):
    if L.get('__name__') != s['name'] or L.get('service') != s.get('service'):
        return False
    for f in FIELDS:
        if f in s and s[f] not in ('', None):
            if L.get(f) != s[f] and not (f in CLOSED and s[f] == 'other'):
                return False
    return True


def index_records(records, lo_ns, hi_ns):
    """(name, service) -> [(labels, in-window samples)], each record's samples parsed once."""
    idx = {}
    for r in records:
        L = r['Labels']
        idx.setdefault((L.get('__name__'), L.get('service')), []).append((L, record_samples(r, lo_ns, hi_ns)))
    return idx


def candidates(s, idx, vs=None):
    vs = view_samples(s) if vs is None else vs
    return [L for L, rs in idx.get((s['name'], s.get('service')), []) if label_match(s, L) and rs == vs]


def check_series(vs, cands, ctx):
    """D1-D6 for one deficient view series (its samples vs) against its joined raw-record label sets."""
    if not cands:
        return False, ['J_UNMATCHED']
    fails = []
    vt = {t for t, _ in vs}
    for L in cands:
        f = []
        R = ctx['scr'].get(key_of(L))
        U = ctx['up'].get(target_of(L))
        if not R or not U:
            fails.append('D1_RAW_ABSENT')
            continue
        b = R[0][0]
        if b * 10**6 < ctx['start_ns']:
            f.append('D2_BORN_BEFORE_START')
        if U[0][0] > ctx['mf_ms'] + STEP_MS + NEW_TARGET_SLACK_MS:
            if b < U[0][0]:
                f.append('D3_SCRAPED_BEFORE_TARGET')
        elif not any(u < b and val == '1' for u, val in U):
            f.append('D3_NO_ABSENCE_EVIDENCE')
        j = -1
        for t, v in vs:
            while j + 1 < len(R) and R[j + 1][0] <= t:
                j += 1
            if j < 0 or R[j][0] <= t - STEP_MS or float(R[j][1]) != v:
                f.append('D4_UNBACKED_SAMPLE')
                break
        for u, _ in R:
            if ctx['mf_ms'] < u <= ctx['end_ms']:
                g = ctx['grid0_ms'] + -(-(u - ctx['grid0_ms']) // STEP_MS) * STEP_MS
                if g <= ctx['end_ms'] and g not in vt:
                    f.append('D5_DROPPED_SAMPLE')
                    break
        try:
            xs = [float(v) for _, v in R]
            if any(math.isnan(x) or math.isinf(x) or x < 0 for x in xs) or any(y < x for x, y in zip(xs, xs[1:])):
                f.append('D6_COUNTER_RESET_OR_INVALID')
        except ValueError:
            f.append('D6_COUNTER_RESET_OR_INVALID')
        fails.extend(f)
    return not fails, sorted(set(fails))


def context(view, record, scrapes):
    w = view['window']
    mf = w.get('metrics_from')
    scr, up = index_scrapes(scrapes)
    mf_ms, end_ms = (ms_of(mf) if mf else None), ms_of(w['end'])
    nsl = {r['Labels'].get('namespace') for r in record['records']}
    return {'start_ns': ns(w['start']), 'end_ms': end_ms, 'mf_ms': mf_ms, 'grid0_ms': mf_ms, 'scr': scr, 'up': up,
            'idx': index_records(record['records'], ns(mf) if mf else 0, ns(w['end'])),
            # every integer-ms scrape in (metrics_from, end] must be inside the capture: the first such ms is
            # floor(metrics_from) + 1
            'cover_ok': bool(mf) and scrapes['cover_lo_ms'] <= ns(mf) // 10**6 + 1 and scrapes['cover_hi_ms'] >= end_ms,
            'namespace_ok': len(nsl) == 1 and ('namespace="%s"' % next(iter(nsl))) in scrapes['query']}


def preroll(s, start):
    return sum(1 for p in s['samples'] if ta.ts(p['at']) < start)


def dprime(view, record, scrapes, ctx=None):
    ctx = ctx or context(view, record, scrapes)
    w, start = view['window'], ta.ts(view['window']['start'])
    mf = w.get('metrics_from')
    out = {'rule': RULE, 'frozen_clause1_ok': bool(mf) and abs(start - ta.ts(mf) - 15.0) <= 1e-3,
           'evidence': {'scrape_cover_ok': ctx['cover_ok'], 'namespace_ok': ctx['namespace_ok']}, 'series': []}
    fails = []
    if not out['frozen_clause1_ok']:
        fails.append("D': metrics_from is not window.start - 15 s")
    if not (ctx['cover_ok'] and ctx['namespace_ok']):
        fails.append("D': the raw scrape capture does not cover (metrics_from, end] of this namespace")
    n_counter = n_frozen = n_born = 0
    for s in view['metrics']:
        if not s['name'].endswith(ta.COUNTER_SUFFIXES):
            continue
        n_counter += 1
        pre = preroll(s, start)
        if pre >= 3:
            n_frozen += 1
            continue
        vs = view_samples(s)
        cands = candidates(s, ctx['idx'], vs)
        ok, codes = check_series(vs, cands, ctx)
        n_born += ok
        out['series'].append({'name': s['name'], 'service': s.get('service'),
                              'labels': {f: s[f] for f in FIELDS if f in s}, 'preroll_samples': pre,
                              'candidates': len(cands), 'verified': ok, 'failures': codes})
    bad = [x for x in out['series'] if not x['verified']]
    if bad:
        fails.append("D': %d counter series below 3 pre-roll samples are not BORN_IN_WINDOW_VERIFIED" % len(bad))
    out.update({'counter_series': n_counter, 'frozen_clause2_ok': n_frozen, 'born_in_window_verified': n_born,
                'not_verified': len(bad), 'failures': fails, 'pass': not fails})
    return out


def assess(view, record, scrapes):
    frozen = ta.assess(view)
    d = dprime(view, record, scrapes)
    abc = [f for f in frozen['failures'] if not f.startswith('D:')]
    verdict = VERDICT_OK if not abc and d['pass'] else VERDICT_NO
    return {'rule': RULE, 'frozen_sha256': FROZEN_SHA256, 'verdict': verdict, 'failures': abc + d['failures'],
            'frozen': {'verdict': frozen['verdict'], 'failures': frozen['failures'], 'checks': frozen['checks']},
            'dprime': d}


# ---- preregistered controls (deterministic constructions from real data) -----------------------------------------
def _prom_at(R, t, lookback_ms=300000):
    """The value a range read returns at instant t from raw points R: the latest at or before t, within lookback."""
    best = None
    for u, v in R:
        if u <= t:
            best = (u, v)
        else:
            break
    return float(best[1]) if best and t - best[0] < lookback_ms else None


def controls(view, record, scrapes):
    """Every construction of N1 (missing stretch), N1b (missing target scrapes), N2a (pre-roll dropped from the view
    and record) and N3 (resampled) MUST fail D'. N2b (pre-roll dropped from the raw scrapes too) is a stress case
    with no criterion. Selection is exhaustive and deterministic: every counter series of the view whose join is
    unique and whose raw series exists; N1/N1b need >= 8 raw points; N3 only where resampling changes a value."""
    ctx = context(view, record, scrapes)
    start = ta.ts(view['window']['start'])
    res = {k: {'constructed': 0, 'failed': 0, 'passed_examples': [], 'codes': {}} for k in ('N1', 'N1b', 'N2a', 'N3', 'N2b')}

    def run(kind, s, L, pts, scr=None, up=None):
        """The mutated series has samples pts in BOTH the view and its record (so the join still holds)."""
        c2 = dict(ctx, scr=scr or ctx['scr'], up=up or ctx['up'])
        s2 = dict(s, samples=[{'at': t, 'value': v} for t, v in pts])
        pre = sum(1 for t, _ in pts if t * 10**6 < ctx['start_ns'])
        ok, codes = (True, []) if pre >= 3 else check_series(pts, [L] if label_match(s2, L) else [], c2)
        e = res[kind]
        e['constructed'] += 1
        e['failed'] += not ok
        for c in codes or ['FROZEN_BRANCH']:
            e['codes'][c] = e['codes'].get(c, 0) + 1
        if ok and len(e['passed_examples']) < 5:
            e['passed_examples'].append({'name': s['name'], 'service': s.get('service'),
                                         'labels': {f: s[f] for f in FIELDS if f in s}})

    for s in view['metrics']:
        if not s['name'].endswith(ta.COUNTER_SUFFIXES):
            continue
        vs = view_samples(s)
        c = candidates(s, ctx['idx'], vs)
        if len(c) != 1:
            continue
        L = c[0]
        key = key_of(L)
        R = ctx['scr'].get(key)
        if not R:
            continue
        if preroll(s, start) < 3:
            if len(R) >= 8:
                i = len(R) // 2
                gone = {t for t, _ in R[i:i + 3]}
                R2 = R[:i] + R[i + 3:]
                pts = [(t, _prom_at(R2, t)) for t, _ in vs]
                pts = [(t, v) for t, v in pts if v is not None]
                scr = dict(ctx['scr'])
                scr[key] = R2
                run('N1', s, L, pts, scr=scr)
                up = dict(ctx['up'])
                tg = target_of(L)
                up[tg] = [p for p in up[tg] if p[0] not in gone]
                run('N1b', s, L, pts, scr=scr, up=up)
            pts = []
            for t, v in vs:
                a = [p for p in R if p[0] <= t]
                b = [p for p in R if p[0] > t]
                if a and b:
                    (t1, v1), (t2, v2) = a[-1], b[0]
                    pts.append((t, float(v1) + (float(v2) - float(v1)) * (t - t1) / (t2 - t1)))
                else:
                    pts.append((t, v))
            if pts != vs:
                run('N3', s, L, pts)
        else:
            pts = [(t, v) for t, v in vs if t * 10**6 >= ctx['start_ns']]
            if not pts:
                continue
            run('N2a', s, L, pts)
            U = ctx['up'].get(target_of(L))
            R2 = [p for p in R if p[0] * 10**6 >= ctx['start_ns']]
            if U and R2 and U[0][0] <= ctx['mf_ms'] + STEP_MS + NEW_TARGET_SLACK_MS:
                scr = dict(ctx['scr'])
                scr[key] = R2
                run('N2b', s, L, pts, scr=scr)
    for k in ('N1', 'N1b', 'N2a', 'N3'):
        e = res[k]
        e['criterion'] = "every construction fails D'"
        e['met'] = e['failed'] == e['constructed']
    res['N2b']['criterion'] = 'none (stress: the raw scrape anchor itself is altered; reported only)'
    return res


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('mode', choices=('assess', 'controls'))
    ap.add_argument('--view', required=True)
    ap.add_argument('--record', required=True)
    ap.add_argument('--scrapes', required=True)
    ap.add_argument('--out')
    a = ap.parse_args(argv)
    view = load_view_metrics(a.view)
    with open(a.record) as fh:
        record = json.load(fh)
    scrapes = load_scrapes(a.scrapes)
    r = assess(view, record, scrapes) if a.mode == 'assess' else controls(view, record, scrapes)
    if a.out:
        with open(a.out, 'w') as fh:
            json.dump(r, fh, indent=1, sort_keys=True)
    if a.mode == 'assess':
        print(r['verdict'], '| frozen', r['frozen']['verdict'], '| born verified %d/%d' % (
            r['dprime']['born_in_window_verified'], len(r['dprime']['series'])))
        for f in r['failures']:
            print('  ', f)
        return 0 if r['verdict'] == VERDICT_OK else 1
    print(json.dumps({k: {x: v[x] for x in ('constructed', 'failed')} for k, v in r.items()}, sort_keys=True))
    return 0


if __name__ == '__main__':
    sys.exit(main())
