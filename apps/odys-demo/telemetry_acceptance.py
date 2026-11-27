"""Genuine-5 s telemetry acceptance of one candidate-shaped BrainView (integration owner; stdlib; Brain-safe input only).

Applies exactly the numbers pre-registered in docs/odys-integration/CANDIDATE-VIEW-SHAPE-AND-FRESHNESS-RULE.md
(fixed before any 5 s Factory data existed). Nothing here may be relaxed after seeing data.

  A  metric step: every metric series' sample spacing is the declared step (5.0 s), on one grid
  B  scrape freshness: per scrape_timestamp_seconds series, median spacing within 5.0 +/- 0.5 s; >= 95 % of service step
     points FRESH and <= 5 % non-advancing (rule: t - step < s <= t + 0.001 and s > previous s)
  C  downstream_attempts_total present for every service with downstream_calls_total
  D  pre-roll: window.metrics_from = window.start - 15 s, >= 3 pre-roll samples per counter series

    python3 -I -B apps/odys-demo/telemetry_acceptance.py <view.json> [--out result.json]
"""
import argparse
import datetime
import json
import statistics
import sys

STEP = 5.0
COUNTER_SUFFIXES = ('_total', '_count', '_sum', '_bucket')


def ts(s):
    base, _, frac = s.rstrip('Z').partition('.')
    t = datetime.datetime.strptime(base, '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc).timestamp()
    return t + (float('0.' + frac) if frac else 0.0)


def assess(view):
    w, metrics = view['window'], view['metrics']
    res, fails = {}, []
    # A cadence
    spacings = {}
    for s in metrics:
        if s['name'] == 'scrape_timestamp_seconds':
            continue
        a = [ts(p['at']) for p in s['samples']]
        for x, y in zip(a, a[1:]):
            k = round(y - x, 3)
            spacings[k] = spacings.get(k, 0) + 1
    off = {k: v for k, v in spacings.items() if abs(k - STEP) > 1e-3}
    res['A_step'] = {'spacings': {str(k): v for k, v in sorted(spacings.items())[:10]}, 'off_step_gaps': sum(off.values())}
    if not spacings or off:
        fails.append('A: metric samples are not all on the %.1f s step (%d off-step gaps)' % (STEP, sum(off.values())))
    # B freshness
    st = [s for s in metrics if s['name'] == 'scrape_timestamp_seconds']
    per_svc, med = {}, []
    for s in st:
        prev, gaps = None, []
        for p in s['samples']:
            t, v = ts(p['at']), p['value']
            ok = (t - STEP < v <= t + 0.001) and (prev is None or v > prev)
            d = per_svc.setdefault(s['service'], {'points': 0, 'fresh': 0, 'non_advancing': 0})
            d['points'] += 1
            d['fresh'] += ok
            if prev is not None:
                d['non_advancing'] += v <= prev
                gaps.append(v - prev)
            prev = v
        if gaps:
            med.append(statistics.median(gaps))
    res['B_freshness'] = {'series': len(st), 'services': per_svc, 'median_spacings': sorted(set(round(x, 3) for x in med))}
    if not st:
        fails.append('B: no scrape_timestamp_seconds family: freshness unverifiable')
    for svc, d in sorted(per_svc.items()):
        if d['fresh'] < 0.95 * d['points']:
            fails.append('B: %s FRESH %d/%d < 95 %%' % (svc, d['fresh'], d['points']))
        if d['non_advancing'] > 0.05 * d['points']:
            fails.append('B: %s non-advancing %d/%d > 5 %%' % (svc, d['non_advancing'], d['points']))
    if any(abs(x - STEP) > 0.5 for x in med):
        fails.append('B: a series median scrape spacing is outside 5.0 +/- 0.5 s')
    # C attempts
    calls = {s['service'] for s in metrics if s['name'] == 'downstream_calls_total'}
    att = {s['service'] for s in metrics if s['name'] == 'downstream_attempts_total'}
    res['C_attempts'] = {'services_with_calls': len(calls), 'missing_attempts': sorted(calls - att)}
    if calls - att:
        fails.append('C: downstream_attempts_total missing for %s' % sorted(calls - att))
    # D pre-roll
    mf = w.get('metrics_from')
    start = ts(w['start'])
    pre = [sum(1 for p in s['samples'] if ts(p['at']) < start) for s in metrics if s['name'].endswith(COUNTER_SUFFIXES)]
    res['D_preroll'] = {'metrics_from': mf, 'preroll_s': (start - ts(mf)) if mf else None,
                        'min_preroll_samples_per_counter_series': min(pre) if pre else None}
    if not mf or abs(start - ts(mf) - 15.0) > 1e-3:
        fails.append('D: metrics_from is not window.start - 15 s')
    elif not pre or min(pre) < 3:
        fails.append('D: a counter series has fewer than 3 pre-roll samples')
    return {'verdict': 'GENUINE_5S_VERIFIED' if not fails else 'NOT_VERIFIED', 'failures': fails, 'checks': res}


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('view')
    ap.add_argument('--out')
    a = ap.parse_args(argv)
    with open(a.view) as fh:
        r = assess(json.load(fh))
    print(r['verdict'])
    for f in r['failures']:
        print('  ', f)
    if a.out:
        with open(a.out, 'w') as fh:
            json.dump(r, fh, indent=1, sort_keys=True)
    return 0 if r['verdict'] == 'GENUINE_5S_VERIFIED' else 1


if __name__ == '__main__':
    sys.exit(main())
