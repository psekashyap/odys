"""q01c_noise_sealed_e2.py: read-only error-noise table of the sealed single-family E2 stages (no compound data exists).

Usage: python3 -I -B q01c_noise_sealed_e2.py <roots dir> > NOISE-SEALED-E2.json

For every sealed stage <roots>/<case>/episodes/P000002 it reads the stage's own manifest and Prometheus export and reports, over
the harness baseline and the pre-injection segment [applied - 180 s, applied) (healthy windows) and over the first 60 s after the
application (the fault window, for disclosure), the namespace's HTTP requests and non-2xx responses, and every caller-side call
slot's downstream_calls_total calls and non-ok outcomes. It writes nothing but stdout. The q01c zero-reference rule
(compound.propagation / compound.user_facing.errors) cites the pooled healthy-window totals.
"""
import glob, json, os, sys
from datetime import datetime, timezone


def ts(s):
    s = s.rstrip('Z')
    if '.' in s:
        a, b = s.split('.')
        s = a + '.' + b[:6]
    return datetime.fromisoformat(s).replace(tzinfo=timezone.utc).timestamp()


def load(path):
    if not os.path.exists(path):
        return []
    d = json.load(open(path))
    return [(r['metric'], [float(p[0]) for p in r['values']], [float(p[1]) for p in r['values']]) for r in d['data']['result']]


def inc(t, v, a, b):
    v0, h0, v1, h1 = 0.0, False, 0.0, False
    for ti, vi in zip(t, v):
        if ti <= a:
            v0, h0 = vi, True
        if ti <= b:
            v1, h1 = vi, True
    if not h1:
        return None
    return v1 - (v0 if h0 else 0.0)


def total(series, a, b, pred):
    n = 0.0
    for m, t, v in series:
        if pred(m):
            x = inc(t, v, a, b)
            if x is not None:
                n += x
    return round(n, 6)


def main(root):
    rows, pooled = [], {'windows': 0, 'seconds': 0.0, 'http_total': 0.0, 'http_non2xx': 0.0, 'edge_window_pairs': 0, 'calls_total': 0.0, 'calls_non_ok': 0.0}
    for case in sorted(os.listdir(root)):
        st = os.path.join(root, case, 'episodes', 'P000002')
        man = glob.glob(os.path.join(st, 'run', 'dataset', '*.json'))
        exp = os.path.join(st, 'prometheus-export')
        if len(man) != 1 or not os.path.exists(os.path.join(exp, 'http_requests_total.json')):
            continue
        m = json.load(open(man[0]))
        faults = m['phases'].get('faults') or []
        if len(faults) != 1:
            continue
        verdict = os.path.join(root, case, 'evaluator-private', 'P000002', 'q01', 'Q01-VERDICT.json')
        sealed = json.load(open(verdict)) if os.path.exists(verdict) else {}
        http = load(os.path.join(exp, 'http_requests_total.json'))
        calls = load(os.path.join(exp, 'downstream_calls_total.json'))
        ap = ts(faults[0]['applied_at'])
        wins = {'baseline': (ts(m['phases']['baseline']['start']), ts(m['phases']['baseline']['end'])), 'pre_injection': (ap - 180, ap),
                'fault_first_60s': (ap, ap + 60)}
        row = {'case': case, 'actuator': faults[0]['fault_id'], 'sealed_q01': [sealed.get('contract'), sealed.get('outcome')], 'windows': {}}
        edges = sorted({(x['service'], x['call_slot']) for x, _, _ in calls})
        for wn, (a, b) in wins.items():
            r = {'seconds': round(b - a, 3), 'http_total': total(http, a, b, lambda x: True),
                 'http_non2xx': total(http, a, b, lambda x: not x.get('status', '').startswith('2')), 'edges': len(edges),
                 'calls_total': total(calls, a, b, lambda x: True), 'calls_non_ok': total(calls, a, b, lambda x: x.get('outcome') != 'ok'),
                 'non_ok_edges': {f'{s}/{c}': [total(calls, a, b, lambda x, s=s, c=c: x['service'] == s and x['call_slot'] == c and x.get('outcome') != 'ok'),
                                               total(calls, a, b, lambda x, s=s, c=c: x['service'] == s and x['call_slot'] == c)]
                                  for s, c in edges if total(calls, a, b, lambda x, s=s, c=c: x['service'] == s and x['call_slot'] == c and x.get('outcome') != 'ok') > 0}}
            row['windows'][wn] = r
            if wn != 'fault_first_60s':
                pooled['windows'] += 1
                pooled['seconds'] += r['seconds']
                pooled['http_total'] += r['http_total']
                pooled['http_non2xx'] += r['http_non2xx']
                pooled['edge_window_pairs'] += len(edges)
                pooled['calls_total'] += r['calls_total']
                pooled['calls_non_ok'] += r['calls_non_ok']
        rows.append(row)
    pooled = {k: round(v, 3) if isinstance(v, float) else v for k, v in pooled.items()}
    out = {'schema': 'day9.compound.q01c-noise-sealed-e2.v1', 'binding': 'NON-BINDING analysis of sealed single-family evidence; no verdict is re-judged',
           'healthy_windows': ['baseline', 'pre_injection'], 'pooled_healthy': pooled, 'stages': rows}
    json.dump(out, sys.stdout, indent=1, sort_keys=True)
    sys.stdout.write('\n')


if __name__ == '__main__':
    main(sys.argv[1])
