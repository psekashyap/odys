"""End-to-end parity of the training-source 5 s fixtures against the recorded training feature table and recorded scores.

Evaluator-private inputs, read-only, outside the repository (CAMPAIGN rule 4, lane B):
  raw exports   per-family Prometheus exports of the chosen episodes (custody RAW-INPUTS asset, SHA256SUMS-verified)
  features CSV  DAY9-ML-RICH-FEATURES.csv: ONLY the join keys and the feature columns the six streams read
  recorded      each candidate's validation-scores.npz: ONLY score, status, episode, window_index, service
Never labels, splits, arms, run/dataset/*.json, DERIVED.json, SUMMARY.json or fault metadata.

The training window grid (origin and length) comes from run/dataset/*.json, which lane B may not read. The length is the
number of table windows of the episode (join keys). The origin is FITTED: among every 5 s step point p and the
open interval after it (p + 2.5 s), the origin whose windows reproduce two cheap columns (http_rps, inflight_max) of
every service best. That is one fitted parameter per episode; every other cell is the check. The integration owner can
confirm the origin against phases.baseline.start.

Layers, each a separate diff so a mismatch has an address:
  L1 csv_alone_vs_recorded   the CSV rows of one episode scored alone (Linux) vs the recorded Mac scores
  L2 raw_direct_vs_csv       raw export (all step points, pre-origin samples included) through the pinned research
                             code exactly as the training feature builder ran it, vs the CSV cells ('%.6g' strings, empty pattern too)
  L3 view_vs_raw_direct      FeatureTable of the projected fixture view vs L2 (and vs the CSV), with the reason of
                             every cell the view leaves empty where the table has a value
  L4 scores                  M1-M4 on the fixture view vs recorded scores (direct, where recorded rows exist) and vs
                             the Linux scores of the same episode's CSV rows (chain: Linux==Mac is L1 / golden parity)
Output is aggregate only (counts, max abs diffs, reason histograms, per-episode origins); no row values.
"""
import csv
import math
import os

from . import common, features, inventory

CSV_JOIN = ('episode_key', 'window_index', 'service')


def manifest_dirs(manifest_tsv):
    """{episode key: export dir relative to raw/} from RAW-INPUT-MANIFEST.tsv (path and key columns only)."""
    out = {}
    with open(manifest_tsv, newline='') as fh:
        for r in csv.DictReader(fh, delimiter='\t'):
            p = r['source_relative_path']
            if '/prometheus-export/' in p:
                out.setdefault(r['episode_key'], p.rsplit('/', 1)[0])
    return out


def read_csv_rows(csv_path, keys, columns):
    """{key: {(w, svc): [cell string per column]}} for the given episode keys; raises on a missing column."""
    want = set(keys)
    out = {k: {} for k in keys}
    with open(csv_path, newline='') as fh:
        head = fh.readline().rstrip('\r\n').split(',')
        if tuple(head[:3]) != CSV_JOIN:
            raise common.TrustError('FEATURE_CONTRACT_MISMATCH', 'features CSV join columns differ')
        miss = [c for c in columns if c not in head]
        if miss:
            raise common.TrustError('FEATURE_CONTRACT_MISMATCH', 'features CSV lacks %s' % miss[:5])
        pos = [head.index(c) for c in columns]
        for line in fh:
            k = line[:line.index(',')]
            if k not in want:
                continue
            c = line.rstrip('\r\n').split(',')
            out[k][(int(c[1]), c[2])] = [c[p] for p in pos]
    return out


def load_raw_x(pe):
    ds, bf = features.research_modules()
    names = sorted(set(ds.METRICS) | set(bf.EXTRA_METRICS) | set(bf.COUNTER_FAMILIES))
    return {n: ds.load(pe, n) for n in names}


def align(x, rows, nwin):
    """Fit the grid origin: ({'origin_s', 'match', 'runner_up_match', 'n_candidates', 'cells_per_candidate'})."""
    ds, _ = features.research_modules()
    svcs = sorted({s for _, s in rows})
    by = {f: {s: [(m, p) for m, p in x[f] if m.get('service') == s] for s in svcs} for f in ('http_requests_total', 'inflight_requests')}
    pts = sorted({t for _, p in x['http_requests_total'] for t, _ in p})
    res = []
    for p in pts:
        for s in (p, p + 2.5):
            if s + 15 * nwin > pts[-1] + 5:
                continue
            ok = n = 0
            for svc in svcs:
                for w in range(nwin):
                    if (w, svc) not in rows:
                        continue
                    a, b = s + 15 * w, s + 15 * (w + 1)
                    t = ds.sum_inc(by['http_requests_total'][svc], a, b)
                    g = ds.gauge(by['inflight_requests'][svc], a, b, max)
                    ok += ('' if t is None else '%.6g' % (t / 15)) == rows[(w, svc)][0]
                    ok += ('' if g is None else '%.6g' % g) == rows[(w, svc)][1]
                    n += 2
            res.append((ok / n if n else 0.0, s))
    res.sort(key=lambda r: (-r[0], r[1]))
    return {'origin_s': res[0][1], 'match': round(res[0][0], 6), 'runner_up_match': round(res[1][0], 6) if len(res) > 1 else None,
            'n_candidates': len(res), 'cells_per_candidate': 2 * len(rows), 'method': 'argmax over step points p and p+2.5 s of '
            'the share of http_rps and inflight_max cells of every service reproduced exactly'}


def raw_direct(x, origin, nwin, services, names):
    """{(w, svc): {name: cell string}} exactly as 01_build_features.worker derives them (frozen 14 as '%.6g', raw-derived
    through fmt, flags '1'/'0', rolling op_value on the parsed base cells)."""
    ds, bf = features.research_modules()
    base14 = {n for n, _ in ds.FEATURES}
    idx, cache, resets = bf.by_service(x), {}, bf.reset_times(x)
    kinds = {n: features.parse_name(n) for n in names}
    bases = sorted({k[1] for k in kinds.values()})
    out = {}
    for svc in services:
        seqs = {b_: [] for b_ in bases}
        cells = {b_: [] for b_ in bases}
        for w in range(nwin):
            a, b = origin + 15 * w, origin + 15 * (w + 1)
            ref = ds.window_features(x, svc, a, b)
            rw = bf.raw_window(x, idx, cache, resets, svc, a, b)
            for b_ in bases:
                if b_ in base14:
                    s = '' if ref[b_] is None else '%.6g' % ref[b_]
                else:
                    s = bf.fmt(rw[b_])
                cells[b_].append(s)
                seqs[b_].append(bf.parse(s))
        for w in range(nwin):
            row = {}
            for n, (kind, b_, op) in kinds.items():
                if kind == 'BASE':
                    row[n] = cells[b_][w]
                elif kind == 'MISSING_FLAG':
                    row[n] = '1' if seqs[b_][w] is None else '0'
                else:
                    row[n] = bf.fmt(bf.op_value(op, seqs[b_], w))
            out[(w, svc)] = row
    return out


def _num(s):
    return None if s == '' else float(s)


def compare(mine, ref, names, reasons=None):
    """Cell-level comparison of two {(w, svc): {name: string}} maps over their common rows."""
    st = {'rows_compared': 0, 'cells': 0, 'equal': 0, 'both_present': 0, 'both_present_equal': 0, 'max_abs_diff': 0.0,
          'max_rel_diff': 0.0, 'empty_mine_present_ref': 0, 'present_mine_empty_ref': 0, 'empty_mine_reasons': {},
          'mismatch_by_feature': {}, 'rows_only_in_ref': len(set(ref) - set(mine)), 'rows_only_in_mine': len(set(mine) - set(ref))}
    for k in sorted(set(mine) & set(ref)):
        st['rows_compared'] += 1
        for n in names:
            a, b = mine[k][n], ref[k][n]
            st['cells'] += 1
            if a == b:
                st['equal'] += 1
                if a != '':
                    st['both_present'] += 1
                    st['both_present_equal'] += 1
                continue
            st['mismatch_by_feature'][n] = st['mismatch_by_feature'].get(n, 0) + 1
            if a == '' and b != '':
                st['empty_mine_present_ref'] += 1
                r = (reasons or {}).get((k, n), 'UNKNOWN')
                st['empty_mine_reasons'][r] = st['empty_mine_reasons'].get(r, 0) + 1
            elif a != '' and b == '':
                st['present_mine_empty_ref'] += 1
            else:
                st['both_present'] += 1
                d = abs(_num(a) - _num(b))
                st['max_abs_diff'] = max(st['max_abs_diff'], d)
                st['max_rel_diff'] = max(st['max_rel_diff'], d / max(1e-12, abs(_num(b))))
    st['mismatch_by_feature'] = dict(sorted(st['mismatch_by_feature'].items(), key=lambda kv: -kv[1])[:25])
    return st


def view_cells(ft, names):
    """({(w, svc): {name: string}}, {((w, svc), name): missing reason}) of a FeatureTable."""
    _, bf = features.research_modules()
    out, reasons = {}, {}
    for svc in ft.view.services:
        for w in ft.windows:
            row = {}
            for n in names:
                c = ft.cells[(svc, n)][w]
                row[n] = '' if c.value is None else bf.fmt(c.value)
                if c.value is None:
                    reasons[((w, svc), n)] = c.reason
            out[(w, svc)] = row
    return out, reasons


def csv_scores(ctx, sid, rows, names_all):
    """Linux scores of one episode's CSV rows scored as one block: {(w, svc): (score, status)}."""
    import numpy as np
    from . import models
    spec = ctx.specs[sid]
    keys = sorted(rows, key=lambda k: (k[1], k[0]))
    pos = {n: i for i, n in enumerate(names_all)}
    f = lambda s: math.nan if s == '' else float(s)
    X = np.array([[f(rows[k][pos[n]]) for n in spec.features] for k in keys], dtype=float)
    R = np.array([[f(rows[k][pos[n]]) for n in features.ROUTING] for k in keys], dtype=float)
    blk = models.block(X, spec.features, ['csv'] * len(keys), [k[0] for k in keys], [k[1] for k in keys], R)
    s, st, _ = ctx.bundles[sid].scorer.score(blk)
    return {k: (float(s[i]), int(st[i])) for i, k in enumerate(keys)}


def recorded_scores(spec, key):
    """{(w, svc): (score, status)} of the recorded Mac validation scores for one episode key (may be empty)."""
    import numpy as np
    from . import parity
    rec, sha = parity.load_recorded(spec)
    out = {}
    for e, w, s, sc, st in zip(rec['episode'].tolist(), rec['window_index'].tolist(), rec['service'].tolist(), rec['score'].tolist(), rec['status'].tolist()):
        if e == key:
            out[(int(w), s)] = (float(sc), int(st))
    return out, sha


def compare_scores(mine, ref, tol):
    """mine/ref: {(w, svc): (score or nan, status)}; status agreement and max abs diff on rows both score."""
    common_k = sorted(set(mine) & set(ref))
    both = [(mine[k][0], ref[k][0]) for k in common_k if mine[k][1] == 0 and ref[k][1] == 0]
    d = [abs(a - b) for a, b in both]
    return {'rows_compared': len(common_k), 'rows_only_in_ref': len(set(ref) - set(mine)), 'rows_only_in_mine': len(set(mine) - set(ref)),
            'status_mismatches': sum(1 for k in common_k if mine[k][1] != ref[k][1]),
            'status_mismatch_examples': sorted({(mine[k][1], ref[k][1]) for k in common_k if mine[k][1] != ref[k][1]})[:6],
            'both_scored': len(both), 'max_abs_diff': max(d) if d else None, 'tolerance': tol,
            'within_tolerance': all(x <= tol for x in d) if d else None}


STATUS_OF_REASON = {'INSUFFICIENT_HISTORY': 1, 'FEATURE_CONTRACT_MISMATCH': 2, 'MISSING_FEATURES': 3}


def view_scores(records, sid):
    """{(w, svc): (score or nan, status code)} of one stream's per-service score records (model status codes;
    a gate abstention before min_window_index counts as INSUFFICIENT_HISTORY = 1, other gates as -1)."""
    out = {}
    for fr, rec in records:
        if rec['stream']['stream_id'] != sid or rec['binding']['subject']['kind'] != 'SERVICE':
            continue
        k = (fr['window']['index'], rec['binding']['subject']['id'])
        if rec['status'] == 'SCORED':
            out[k] = (rec['score'], 0)
        else:
            out[k] = (math.nan, STATUS_OF_REASON.get(rec['not_scoreable']['reason'], -1))
    return out


def stream_tolerance(sid):
    from . import parity
    return parity.TOLERANCE[sid][1]


SCORE_STREAMS = tuple(s for s in inventory.STREAM_IDS if not s.startswith('M5'))


def acceptance(ctx, sid, records, ref, ref_kind, view_sha, episode_ref, data_state):
    """Model acceptance on one fixture, one stream: identity/provenance, binding, threshold/verdict and abstention,
    against a reference {(w, svc): (score, status)} (recorded Mac scores, or Linux scores of the CSV rows)."""
    C = common.contracts()
    spec, b = ctx.specs[sid], ctx.bundles[sid]
    recs = [r for _, r in records if r['stream']['stream_id'] == sid]
    out = {'reference': ref_kind, 'n_records': len(recs), 'contract_invalid': 0, 'identity_mismatch': 0, 'admission_failures_at_window_end': 0,
           'admitted_before_window_end': 0, 'verdict_rule_violations': 0, 'verdict_vs_reference': {'agree': 0, 'disagree': 0},
           'abstention_vs_reference': {'both_abstain': 0, 'both_score': 0, 'mine_abstain_ref_scores': 0, 'mine_scores_ref_abstains': 0},
           'threshold': spec.threshold, 'direction': spec.direction, 'artifact_sha256': b.artifact_sha256}
    thr = spec.threshold
    high = spec.direction == 'HIGHER_IS_MORE_ANOMALOUS'
    verdict = (lambda x: ('ANOMALOUS' if (x > thr['value'] if high else x < thr['value']) else 'NOT_ANOMALOUS')) if thr['defined'] else (lambda x: 'NO_THRESHOLD')
    for r in recs:
        if common.check(r):
            out['contract_invalid'] += 1
        if (r['artifact'].get('sha256') != b.artifact_sha256 or not r['artifact'].get('hash_verified') or r['threshold'] != thr
                or r['stream']['frozen_candidate_id'] != spec.candidate_name or r['mode'] != 'SHADOW' or r['data_state'] != data_state):
            out['identity_mismatch'] += 1
        bnd = r['binding']
        if C.score_admission(r, view_sha, episode_ref, data_state, bnd['window']['to']) != (None, None):
            out['admission_failures_at_window_end'] += 1
        early = common.format_ts_ns(common.parse_ts_ns(bnd['window']['to']) - 1_000_000)
        if C.score_admission(r, view_sha, episode_ref, data_state, early)[0] != 'FUTURE_DATA':
            out['admitted_before_window_end'] += 1
        if bnd['subject']['kind'] != 'SERVICE':
            continue
        fr_w = int(r['score_id'].rsplit(':w', 1)[1].split(':')[0])
        k = (fr_w, bnd['subject']['id'])
        if r['status'] == 'SCORED' and r['verdict'] != verdict(r['score']):
            out['verdict_rule_violations'] += 1
        if k not in ref:
            continue
        rs, rst = ref[k]
        a = out['abstention_vs_reference']
        if r['status'] == 'SCORED' and rst == 0:
            a['both_score'] += 1
            out['verdict_vs_reference']['agree' if verdict(rs) == r['verdict'] else 'disagree'] += 1
        elif r['status'] != 'SCORED' and rst != 0:
            a['both_abstain'] += 1
        elif r['status'] == 'SCORED':
            a['mine_scores_ref_abstains'] += 1
        else:
            a['mine_abstain_ref_scores'] += 1
    return out
