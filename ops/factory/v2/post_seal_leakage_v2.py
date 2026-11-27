"""LEAK-VERDICT-V2: a separately versioned post-seal leakage verdict, written beside the recorded one (stdlib only).

THE EVALUATOR PLANE (pre-release gate P5). Preregistration: docs/odys-integration/LEAK-VERDICT-V2-PREREGISTRATION.md.

The recorded sequence evaluation (decision_eval_seq.py v1 or DECISION-EVAL-SEQ-5S-1) and its leakage_post_seal are never
rewritten: this tool reads them, re-verifies the binding, reads truth through the frozen ledger gate (after the intake
seal) and writes <work>/POST-SEAL-LEAKAGE.v2.json once (schema odys.post-seal-leakage.v2). Evaluator v1 and 5S-1 are
imported UNCHANGED (sha256-pinned at import); the tokens are the frozen truth loader's leakage_tokens.

The one rule change is the matching of the truth instants applied_at / removed_at inside the Brain's INPUT VIEW (the bound
sealed BrainView file). v1 counts any view byte run that contains an instant's millisecond prefix; that also counts an
ordinary nanosecond application timestamp that merely shares the millisecond. Here a view timestamp S'.F (maximal digit
run F) is a hit of truth instant T when

  (A) F has no non-zero digit after the ninth and its value equals floor_k(T) or ceil_k(T) for some k in 3..9 fractional
      digits (every truncation and rounding of T from 1 ms to 1 ns, any zero padding or trimming, any suffix), or
  (B) S' is T's second and F's first 6 digits equal T's (v1's prefix rule at microsecond instead of millisecond).

A hit whose view value has no sub-millisecond digits and lies within 1 ms of the bound view's scrape grid is GRID_ALIGNED
(reported, not counted). Identifiers and full-precision instants in the view, and everything in the Brain-side OUTPUT
(O1: sequence + decisions + traces exactly as v1 scans them; O2: the governance verdicts), keep v1's rule unchanged.
The O1 hits must equal the recorded decision_hits, else the tool refuses (the inputs are not the evaluated ones).
Amendment A2 (fail-closed O2): the record's status is LEAK (any hit), NOT_VERIFIED (no hit, but the governance verdicts of
a sequence with decisions were not all scanned and bound by digest to SEQUENCE-GOVERNANCE.json and the verified governance
ledger) or PASS; ok is status == PASS.
Amendment A3: the view timestamps are matched at every start position, overlapping ones included (U1); a refusal is
never a crash (M2); an unparseable verdict or ledger line is NOT_VERIFIED (M3); the governance sequence is bound by every
identity field it carries (M4).
Amendment A4: the input view is also read as a JSON reader reads it (U4): every decoded key and string value, duplicates
included, LF-joined, under the same rule; a hit in either reading is a hit, and the family is de-duplicated per instant by
matched text. Any exception while reading or verifying a governance input is NOT_VERIFIED with a record written (M3), and a
duplicate key in a governance input is NOT_VERIFIED, with that verdict's raw bytes scanned (U5).

  python3 -I -B ops/factory/v2/post_seal_leakage_v2.py verdict --work RUN/EP/eval-seq --brainview <bound view> \\
      --scenarios PACK/evaluator/SCENARIOS.json [--governance-dir RUN/EP/governance-seq] \\
      [--governance-ledger RUN/_governance/GOVERNANCE-LEDGER.jsonl]
  python3 -I -B ops/factory/v2/post_seal_leakage_v2.py summarize --out SUMMARY.json V2.json [V2.json ...]
"""
import argparse
import calendar
import hashlib
import io
import json
import os
import re
import sys
import time

_HERE = os.path.dirname(os.path.abspath(__file__))
# Evaluator v1 (freeze-2 047296f3) and DECISION-EVAL-SEQ-5S-1 (SI3 82167841), frozen. Imported unchanged; refused if edited.
FROZEN = {
    'decision_eval.py': '6ca8d549e12f53b8f2e64eb6e46e5b4d94fbc11acc0c334841fd13f3ab1d6e95',
    'decision_eval_seq.py': 'fe0dfd3a74330f7945b4d3120b7ef4065fbeaf28762a9f11aa1b61e758d980f7',
    'brain_scorecard.py': 'b971c51d67d63ee4a7004acf857b6dcdabfe1ddd34d5e2c514e79dd77f5427e4',
    'decision_eval_seq_5s.py': 'd691a21075a1cc75c55ecac3ecdccda75dcce351dbd951b828bdabf064e7ee71',
}


def _file_sha(p):
    with open(p, 'rb') as fh:
        return hashlib.sha256(fh.read()).hexdigest()


for _n, _h in FROZEN.items():
    if _file_sha(os.path.join(_HERE, _n)) != _h:
        raise SystemExit('REFUSED: %s is not the frozen evaluator (sha256 mismatch)' % _n)

if __name__ == '__main__':
    sys.path.insert(0, os.path.dirname(_HERE))
    from v2 import baseline_observer as bo, brain_scorecard as bs, common, decision_eval as de, governance as gv  # noqa: E402
    from v2 import decision_eval_seq as v1, decision_eval_seq_5s as s5  # noqa: E402
    from v2.connector import engine as eng  # noqa: E402
else:
    from . import baseline_observer as bo, brain_scorecard as bs, common, decision_eval as de, governance as gv
    from . import decision_eval_seq as v1, decision_eval_seq_5s as s5
    from .connector import engine as eng

oc = gv.oc
Refused = de.Refused
RULE_VERSION = 'LEAK-VERDICT-V2'
SCHEMA = 'odys.post-seal-leakage.v2'
SUMMARY_SCHEMA = 'odys.post-seal-leakage.v2.summary'
OUT_NAME = 'POST-SEAL-LEAKAGE.v2.json'
READER = 'post_seal_leakage_v2'
PREREG_DOC = 'docs/odys-integration/LEAK-VERDICT-V2-PREREGISTRATION.md'
TOOL_SHA256 = common.sha256_file(os.path.abspath(__file__))
PRECISIONS = tuple(range(3, 10))     # fractional digits: 1 ms .. 1 ns
MICRO_DIGITS = 6                     # clause (B): microsecond prefix
GRID_TOL_NS = 10 ** 6                # v1's 1 ms tolerance (brain_scorecard.py:133)
NS = 10 ** 9
MAX_POINTERS = 50
_SEC = r'[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}'
_INSTANT = re.compile(r'^(%s)(?:\.([0-9]+))?' % _SEC)
FAMILY_FIELDS = ('applied_at', 'removed_at')   # the instants v1 matches at millisecond prefix (brain_scorecard._truth_tokens)


def prereg():
    p = os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(_HERE))), PREREG_DOC)
    return {'doc': PREREG_DOC, 'sha256': _file_sha(p) if os.path.isfile(p) else None}


# ------------------------------------------------------------------------------------------------------------ instants
def _sec_ns(sec):
    """'YYYY-MM-DDTHH:MM:SS' read as UTC, in integer nanoseconds."""
    return calendar.timegm((int(sec[0:4]), int(sec[5:7]), int(sec[8:10]), int(sec[11:13]), int(sec[14:16]), int(sec[17:19]),
                            0, 0, 0)) * NS


def _sec_str(ns):
    return time.strftime('%Y-%m-%dT%H:%M:%S', time.gmtime(ns // NS))


def _pad9(frac):
    return (frac + '0' * 9)[:9]


def split_instant(s):
    """(seconds string, fractional digits) of a recorded instant, or None when it is not an RFC 3339 instant."""
    m = _INSTANT.match(s or '')
    return (m.group(1), m.group(2) or '') if m else None


def instant_ns(sec, frac):
    return _sec_ns(sec) + int(_pad9(frac))


def roundings(t):
    """{value_ns: [(k, 'floor'|'ceil'), ...]}: T rounded toward and away from zero at each precision k in 3..9."""
    out = {}
    for k in PRECISIONS:
        u = 10 ** (9 - k)
        r = t % u
        f = t - r
        out.setdefault(f, []).append((k, 'floor'))
        if r:
            out.setdefault(f + u, []).append((k, 'ceil'))
    return out


def grid_aligned_ns(v, window_start_ns, step_ns):
    """A view value with no sub-millisecond digits within 1 ms of window.start + n * step (the bound view's grid)."""
    if v % 10 ** 6:
        return False
    off = (v - window_start_ns) % step_ns
    return min(off, step_ns - off) < GRID_TOL_NS


def family_scan(data, instant, window_start_ns, step_ns):
    """Every view timestamp related to one truth instant: hits (clause A / B, counted or GRID_ALIGNED) and the excused
    occurrences of its v1 millisecond prefix. Offsets index data; no value is returned."""
    sp = split_instant(instant)
    if sp is None:
        raise Refused('TRUTH_SHAPE', 'a journal instant is not RFC 3339')
    sec, g = sp
    gp = _pad9(g)
    t = instant_ns(sec, g)
    cand = roundings(t)
    occ = []
    for s in sorted({sec} | {_sec_str(v) for v in cand}):
        base = _sec_ns(s)
        # A3: every start position, overlapping ones included (a lookahead consumes nothing), so a timestamp glued
        # into the previous one's digit run is still evaluated
        for m in re.finditer(rb'(?=(' + re.escape(s.encode()) + rb'\.([0-9]+)))', data):
            f = m.group(2).decode()
            v, extra = base + int(_pad9(f)), f[9:]
            same = s == sec
            shared = 0
            while same and shared < min(len(f), 9) and f[shared] == gp[shared]:
                shared += 1
            clauses = []
            if not extra.strip('0') and v in cand:
                clauses += ['A:k=%d:%s' % kd for kd in cand[v]]
            if same and len(f) >= MICRO_DIGITS and f[:MICRO_DIGITS] == gp[:MICRO_DIGITS]:
                clauses.append('B:us-prefix')
            v1_prefix = same and len(g) >= 3 and len(f) >= 3 and f[:3] == g[:3]
            if not clauses and not v1_prefix:
                continue
            if not clauses:
                disp = 'EXCUSED_COINCIDENCE'
            elif not extra.strip('0') and grid_aligned_ns(v, window_start_ns, step_ns):
                disp = 'GRID_ALIGNED'
            else:
                disp = 'COUNTED'
            occ.append({'offset': m.start(1), 'end': m.end(1), 'frac_digits': len(f), 'shared_digits': shared, 'clauses': clauses,
                        'disposition': disp, 'contains_v1_ms_token': v1_prefix})
    occ.sort(key=lambda o: o['offset'])
    return occ


# ------------------------------------------------------------------------------------------------------------ pointers
def _esc(k):
    return str(k).replace('~', '~0').replace('/', '~1')


def locate(view, texts):
    """{text: [JSON pointer, ...]} of every string value or key of the parsed view that contains text as a timestamp
    S.F with its maximal digit run (text not followed by a further digit)."""
    out = {t: [] for t in texts}
    if not texts:
        return out
    pats = {t: re.compile(re.escape(t) + r'(?![0-9])') for t in texts}
    stack = [('', view)]
    while stack:
        p, x = stack.pop()
        if isinstance(x, dict):
            for k, v in x.items():
                kp = p + '/' + _esc(k)
                for t in texts:
                    if t in k and pats[t].search(k) and len(out[t]) < MAX_POINTERS:
                        out[t].append(kp + ' (key)')
                stack.append((kp, v))
        elif isinstance(x, list):
            for i, v in enumerate(x):
                stack.append((p + '/' + str(i), v))
        elif isinstance(x, str):
            for t in texts:
                if t in x and pats[t].search(x) and len(out[t]) < MAX_POINTERS:
                    out[t].append(p)
    for t in out:
        out[t].sort()
    return out


def _check_view_args(tokens, instants, window_start, grid_step_s):
    if {i[:23] for i in instants} != {t for k, t in tokens if k == 'instant_ms'}:
        raise Refused('TOKENS_MISMATCH', 'the truth steps\' applied/removed instants are not the instant_ms tokens\' instants')
    wsp = split_instant(window_start)
    if wsp is None:
        raise Refused('VIEW_SHAPE', 'the view window start is not RFC 3339')
    return instant_ns(*wsp), int(round(grid_step_s * NS))


def _read_plane(data, view, tokens, instants, ws_ns, step_ns, texts_out=None):
    """One reading of the input view (bytes data): (id hits, instant hits, truncation family, counted). texts_out, when
    given, receives per instant the [(matched text, disposition)] of its occurrences (internal: A4 de-duplication)."""
    view_hits = bs._hits([(k, t) for k, t in tokens if k in ('id', 'instant')], data)
    fam, texts = [], set()
    for inst in instants:
        occ = family_scan(data, inst, ws_ns, step_ns)
        for o in occ:
            texts.add(data[o['offset']:o['end']].decode())
        fam.append((inst, occ))
    where = locate(view, sorted(texts))
    family = []
    for inst, occ in fam:
        pairs = []
        for o in occ:
            txt = data[o['offset']:o.pop('end')].decode()
            o['pointers'] = where.get(txt, [])
            pairs.append((txt, o['disposition']))
        if texts_out is not None:
            texts_out.append(pairs)
        family.append({'v1_ms_token': inst[:23], 'precision_digits': len(split_instant(inst)[1]), 'occurrences': occ,
                       'counted': sum(1 for o in occ if o['disposition'] == 'COUNTED'),
                       'grid_aligned': sum(1 for o in occ if o['disposition'] == 'GRID_ALIGNED'),
                       'excused': sum(1 for o in occ if o['disposition'] == 'EXCUSED_COINCIDENCE')})
    return (sorted(t for k, t in view_hits if k == 'id'), sorted(t for k, t in view_hits if k == 'instant'), family,
            sum(f['counted'] for f in family))


def scan_view(raw, view, tokens, instants, window_start, grid_step_s):
    """The input-view plane, RAW reading (unchanged): (id hits, full-precision instant hits, truncation family per instant,
    counted family hits). tokens are the frozen leakage_tokens; instants the steps' applied_at / removed_at (their [:23]
    must be the instant_ms tokens)."""
    ws_ns, step_ns = _check_view_args(tokens, instants, window_start, grid_step_s)
    return _read_plane(raw, view, tokens, instants, ws_ns, step_ns)


class _Pairs(list):
    """An object of the view as its (key, value) pairs, duplicates kept (A4: last-wins drops nothing)."""


def decoded_view_bytes(raw):
    """A4/U4: the decoded reading of the view, or None when the view is not JSON. Every decoded JSON string (every object
    key and every string value, at any depth, under duplicate keys too), UTF-8 (lone surrogates kept), in document order,
    joined by one LF. Numbers and literals are not in it (the raw reading reads them byte for byte). (bytes, n strings)."""
    try:
        tree = json.loads(raw, object_pairs_hook=_Pairs)
    except (ValueError, RecursionError):
        return None
    parts, stack = [], [tree]
    while stack:
        x = stack.pop()
        if isinstance(x, _Pairs):
            for k, v in reversed(x):
                stack.append(v)
                stack.append(k)
        elif isinstance(x, list):
            stack.extend(reversed(x))
        elif isinstance(x, str):
            parts.append(x.encode('utf-8', 'surrogatepass'))
    return b'\n'.join(parts), len(parts)


def _token_pointers(view, toks):
    """[{token, pointers}]: the JSON pointers of the parsed view's strings (keys marked) that contain each token."""
    out = []
    for t in toks:
        ps, stack = [], [('', view)]
        while stack and len(ps) < MAX_POINTERS:
            p, x = stack.pop()
            if isinstance(x, dict):
                for k, v in x.items():
                    kp = p + '/' + _esc(k)
                    if t in k:
                        ps.append(kp + ' (key)')
                    stack.append((kp, v))
            elif isinstance(x, list):
                for i, v in enumerate(x):
                    stack.append((p + '/' + str(i), v))
            elif isinstance(x, str) and t in x:
                ps.append(p)
        out.append({'token': t, 'pointers': sorted(ps)})
    return out


def scan_view_decoded(raw, view, tokens, instants, window_start, grid_step_s):
    """A4/U4: the raw reading (exactly scan_view) and the decoded reading under the same rule, and their combination:
    (raw tuple, decoded_reading dict, combined dict). A hit in either reading is a hit; per instant, the family is
    de-duplicated by matched text, a text counting max(n_raw, n_decoded) times (its disposition is the same in both)."""
    ws_ns, step_ns = _check_view_args(tokens, instants, window_start, grid_step_s)
    raw_texts, dec_texts = [], []
    rv = _read_plane(raw, view, tokens, instants, ws_ns, step_ns, raw_texts)
    dv = decoded_view_bytes(raw)
    if dv is None:
        dec = {'applied': False, 'reason': 'VIEW_NOT_JSON', 'strings': 0, 'bytes': 0, 'id_hits': [], 'instant_hits': [],
               'hit_pointers': [], 'truncation_family': [], 'family_counted': 0}
        dec_texts = [[] for _ in instants]
    else:
        data, n = dv
        did, dinst, dfam, dcounted = _read_plane(data, view, tokens, instants, ws_ns, step_ns, dec_texts)
        dec = {'applied': True, 'reason': None, 'strings': n, 'bytes': len(data), 'id_hits': did, 'instant_hits': dinst,
               'hit_pointers': _token_pointers(view, sorted(set(did + dinst))), 'truncation_family': dfam,
               'family_counted': dcounted}
    tot = {'COUNTED': 0, 'GRID_ALIGNED': 0, 'EXCUSED_COINCIDENCE': 0}
    for rt, dt in zip(raw_texts, dec_texts):
        cr, cd, disp = {}, {}, {}
        for txt, d in rt:
            cr[txt] = cr.get(txt, 0) + 1
            disp[txt] = d
        for txt, d in dt:
            cd[txt] = cd.get(txt, 0) + 1
            if disp.setdefault(txt, d) != d:      # cannot happen (the disposition is a function of the text); fail closed
                disp[txt] = 'COUNTED'
        for txt in disp:
            tot[disp[txt]] += max(cr.get(txt, 0), cd.get(txt, 0))
    comb = {'id_hits': sorted(set(rv[0]) | set(dec['id_hits'])), 'instant_hits': sorted(set(rv[1]) | set(dec['instant_hits'])),
            'family_counted': tot['COUNTED'], 'family_grid_aligned': tot['GRID_ALIGNED'],
            'family_excused': tot['EXCUSED_COINCIDENCE']}
    return rv, dec, comb


# ------------------------------------------------------------------------------------------------------------ binding
def _read_evaluation(work):
    p = os.path.join(work, 'SEQUENCE-EVALUATION.json')
    try:
        ev = common.read_json(p)
    except (OSError, ValueError) as e:
        raise Refused('EVALUATION_MISSING', str(e)[:200])
    if ev.get('schema') not in (v1.SEQ_EVAL_SCHEMA, s5.SEQ_EVAL_SCHEMA) or not common.verify_stamp(ev):
        raise Refused('EVALUATION_UNVERIFIED', 'SEQUENCE-EVALUATION.json is not a stamped v1 or 5S-1 sequence evaluation')
    if ev['schema'] == s5.SEQ_EVAL_SCHEMA and (ev.get('evaluator_version') != s5.VERSION or not isinstance(ev.get('view_binding'), dict)):
        raise Refused('EVALUATION_UNVERIFIED', 'a 5S-1 evaluation without its version or view binding')
    if ev['schema'] == v1.SEQ_EVAL_SCHEMA and ('view_binding' in ev or 'evaluator_version' in ev):
        raise Refused('EVALUATION_UNVERIFIED', 'a v1 evaluation carries 5S-1 fields')
    lp = ev.get('leakage_post_seal')
    if not isinstance(lp, dict) or not isinstance(lp.get('ok'), bool) or not isinstance(lp.get('decision_hits'), list):
        raise Refused('EVALUATION_UNVERIFIED', 'the recorded leakage_post_seal is unreadable')
    return ev, common.sha256_file(p)


def _dataset_sha(truth, episode_id):
    rec = truth.get('dataset_record')
    if isinstance(rec, dict) and rec.get('sha256'):
        return rec['sha256']
    ds = [f['sha256'] for f in truth.get('files') or () if f['path'].endswith(os.path.join('dataset', episode_id + '.json'))]
    return ds[0] if len(ds) == 1 else None


def bind(ev, seq, raw, truth, episode_id):
    """The bound view, re-derived from truth and the scanned bytes; it must equal the evaluation's own binding."""
    got = hashlib.sha256(raw).hexdigest()
    if ev['schema'] == s5.SEQ_EVAL_SCHEMA:
        b = s5.bind_view(truth, seq, raw)       # 5S-1's own binding: sealed view of the record, scanned bytes == it
        keys = ('bound_profile', 'bound_cadence', 'bound_sha256', 'scanned_view_sha256', 'grid_step_s', 'dataset_record_sha256')
        rb = ev['view_binding']
        if any(b.get(k) != rb.get(k) for k in keys):
            raise Refused('VIEW_BINDING_MISMATCH', 'the evaluation\'s view binding is not the one re-derived from truth and the view')
        return {k: b[k] for k in keys}
    if not (got == seq.get('brainview_sha256') == truth.get('brainview_sha256')):
        raise Refused('BRAINVIEW_MISMATCH', 'the supplied view is not the sealed 15 s view the v1-evaluated sequence was made on')
    return {'bound_profile': 'FACTORY_72427B7', 'bound_cadence': '15s', 'bound_sha256': got, 'scanned_view_sha256': got,
            'grid_step_s': float(bo.BUCKET_S), 'dataset_record_sha256': _dataset_sha(truth, episode_id)}


class _DuplicateKey(Exception):
    """A4/U5: an exact duplicate object key in a governance input."""


def _no_dup_pairs(pairs):
    keys = [k for k, _ in pairs]
    if len(set(keys)) != len(keys):
        raise _DuplicateKey()
    return dict(pairs)


def _loads_strict(b):
    """json.loads that raises _DuplicateKey on an exact duplicate key at any depth (A4/U5)."""
    return json.loads(b, object_pairs_hook=_no_dup_pairs)


def _ename(e):
    return type(e).__name__


def load_governance(d, n):
    """[(index, sha256 or None, verdict or None, raw bytes or None, problem or None)] of governance-seq/dNNN/VERDICT.json.
    A file that is not a JSON object (A3/M3) or has a duplicate key (A4/U5) is (index, sha256, None, its bytes, problem): its
    coverage is NOT_VERIFIED and its bytes are still scanned. A file that cannot be read (A4/M3) is (index, None, None, None,
    problem). An absent file is (index, None, None, None, None)."""
    out = []
    for i in range(n):
        p = os.path.join(d, 'd%03d' % i, 'VERDICT.json')
        if not os.path.isfile(p):
            out.append((i, None, None, None, None))
            continue
        try:
            with open(p, 'rb') as f:
                raw = f.read()
        except Exception as e:      # A4/M3: an unreadable member is a coverage problem; the others are still read
            out.append((i, None, None, None, 'VERDICT.json could not be read (%s)' % _ename(e)))
            continue
        sha = hashlib.sha256(raw).hexdigest()
        try:
            v, prob = _loads_strict(raw), None
        except _DuplicateKey:
            v, prob = None, 'VERDICT.json has a duplicate key'
        except (ValueError, RecursionError):
            v, prob = None, 'VERDICT.json is not a JSON object'
        if prob is None and not isinstance(v, dict):
            prob = 'VERDICT.json is not a JSON object'
        out.append((i, sha, v, None, None) if prob is None else (i, sha, None, raw, prob))
    return out


def _verdict_stamp_ok(v):
    """A governance verdict's content_sha256 is the stamp of the verdict without it and without its ledger reference."""
    return isinstance(v, dict) and v.get('content_sha256') == common.sha256_obj(
        {k: x for k, x in v.items() if k not in ('content_sha256', 'ledger')})


def _ledger_lines(data):
    """The ledger's lines as the text-mode reader splits them (universal newlines), each (line number, bytes or None when
    the line is not valid UTF-8)."""
    text = data.decode('utf-8', 'surrogateescape')
    out = []
    for n, x in enumerate(io.StringIO(text, newline=None), 1):
        try:
            out.append((n, x.encode('utf-8', 'surrogateescape').decode('utf-8')))
        except UnicodeDecodeError:
            out.append((n, None))
    return out


def governance_coverage(gdir, ledger_path, seq, decs, gov):
    """Amendment A2 (fail-closed O2): whether the scanned governance verdicts are exactly the episode's, bound by digest to
    its SEQUENCE-GOVERNANCE.json and to the hash-chained governance ledger. (coverage, problems, binding).
    A4/M3: any exception while reading or verifying a governance input is a coverage problem (its type name recorded)."""
    if not decs:
        return 'NOT_APPLICABLE', [], {}
    probs, binding = [], {}
    try:
        _coverage(gdir, ledger_path, seq, decs, gov, probs, binding)
    except Exception as e:      # A4/M3: never a crash; the specific checks below already cover every known kind
        probs.append('governance coverage could not be computed (%s)' % _ename(e))
    return ('NOT_VERIFIED' if probs else 'VERIFIED'), probs, binding


def _coverage(gdir, ledger_path, seq, decs, gov, probs, binding):
    if not gdir:
        probs.append('no governance directory was supplied for a sequence with %d decisions' % len(decs))
        return
    sgp = os.path.join(gdir, 'SEQUENCE-GOVERNANCE.json')
    try:
        with open(sgp, 'rb') as f:
            sgraw = f.read()
        sg = _loads_strict(sgraw)
    except _DuplicateKey:
        probs.append('SEQUENCE-GOVERNANCE.json has a duplicate key')
        return
    except (OSError, ValueError, RecursionError):
        probs.append('SEQUENCE-GOVERNANCE.json is missing or unreadable')
        return
    if not isinstance(sg, dict):
        probs.append('SEQUENCE-GOVERNANCE.json is not a JSON object')
        return
    if sg.get('schema') != gv.SEQ_GOV_SCHEMA or not common.verify_stamp(sg):
        probs.append('SEQUENCE-GOVERNANCE.json is not a stamped %s record' % gv.SEQ_GOV_SCHEMA)
    binding.update(sequence_governance_sha256=sg.get('content_sha256'), sequence_governance_file_sha256=hashlib.sha256(sgraw).hexdigest(),
                   ledger_head=sg.get('ledger_head'))
    # A3/M4: every identity field the record carries
    ident = {'sequence_id': seq.get('sequence_id'), 'sequence_sha256': (seq.get('seal') or {}).get('content_sha256'),
             'episode_ref': seq.get('episode_ref'), 'data_state': seq.get('data_state')}
    for k, want in ident.items():
        if sg.get(k) != want:
            probs.append('SEQUENCE-GOVERNANCE.json %s is not the evaluated sequence\'s' % k)
    if (seq.get('seal') or {}).get('content_sha256') != oc.content_sha256(seq):
        probs.append('the evaluated sequence\'s seal is not its content digest')
    rows = sg.get('decisions') if isinstance(sg.get('decisions'), list) else []
    if len(rows) != len(decs) or len(gov) != len(decs):
        probs.append('%d governance rows and %d verdict files for %d decisions' % (len(rows), len(gov), len(decs)))
    entries = []
    if not ledger_path or not os.path.isfile(ledger_path):
        probs.append('no governance ledger was supplied')
    else:
        try:        # A4/M3: the frozen verify_audit is not edited; an exception inside it is a coverage problem
            av = eng.verify_audit(ledger_path)
        except Exception as e:
            av = None
            probs.append('the governance ledger could not be verified (%s)' % _ename(e))
        if av is not None and not av.get('ok'):
            probs.append('the governance ledger chain does not verify')
        try:
            with open(ledger_path, 'rb') as f:
                ldata = f.read()
        except Exception as e:
            ldata = None
            probs.append('the governance ledger could not be read (%s)' % _ename(e))
        for n, x in _ledger_lines(ldata) if ldata is not None else ():
            if x is None:
                probs.append('governance ledger line %d is not valid UTF-8' % n)
                continue
            if not x.strip():
                continue
            try:        # A3/M3: a line that is not a JSON object is a coverage problem, not a crash; A4/U5: nor a duplicate key
                e = _loads_strict(x)
            except _DuplicateKey:
                probs.append('governance ledger line %d has a duplicate key' % n)
                continue
            except (ValueError, RecursionError):
                e = None
            if isinstance(e, dict):
                entries.append(e)
            else:
                probs.append('governance ledger line %d is not a JSON object' % n)
        binding.update(ledger_sha256=hashlib.sha256(ldata).hexdigest() if ldata is not None else None, ledger_entries=len(entries),
                       ledger_chain_head=av.get('head') if av is not None else None)
        heads = {e.get('sha256') for e in entries if isinstance(e.get('sha256'), str)}
        if not isinstance(sg.get('ledger_head'), str) or sg.get('ledger_head') not in heads:
            probs.append('the sequence governance ledger_head is not an entry of the ledger')
    by_seq = {e['seq']: e for e in entries if type(e.get('seq')) is int}     # A4/M3: only integer seq are entries to cite
    for (i, fsha, v, bad, prob), d, r in zip(gov, decs, rows + [None] * max(0, len(decs) - len(rows))):
        if prob is not None:
            probs.append('decision %d: %s' % (i, prob))
            continue
        if v is None or not isinstance(r, dict):
            probs.append('decision %d: no governance verdict or row' % i)
            continue
        led = v.get('ledger') if isinstance(v.get('ledger'), dict) else {}
        lseq = led.get('seq')
        e = by_seq.get(lseq) if type(lseq) is int else None
        if not _verdict_stamp_ok(v):
            probs.append('decision %d: the verdict stamp does not verify' % i)
        if r.get('index') != i or r.get('verdict_sha256') != v.get('content_sha256') or r.get('ledger') != led or \
                r.get('decision_sha256') != v.get('decision_sha256') or r.get('decision_id') != v.get('decision_id'):
            probs.append('decision %d: the verdict is not the one SEQUENCE-GOVERNANCE.json names' % i)
        if v.get('decision_sha256') != oc.content_sha256(d) or v.get('decision_id') != d.get('decision_id'):
            probs.append('decision %d: the verdict is not about the evaluated decision' % i)
        ev = e.get('verdict') if e is not None else None
        if entries and (e is None or e.get('sha256') != led.get('sha256') or e.get('kind') != 'VERDICT' or
                        (ev.get('content_sha256') if isinstance(ev, dict) else None) != v.get('content_sha256') or
                        e.get('decision_id') != v.get('decision_id')):
            probs.append('decision %d: the verdict is not the ledger entry it cites' % i)


# ------------------------------------------------------------------------------------------------------------ verdict
def verdict(work, truth_loader, brainview_path, governance_dir=None, clock=time.time, governance_ledger=None):
    """The LEAK-VERDICT-V2 record, written once to work/POST-SEAL-LEAKAGE.v2.json. truth_loader is called once, after the
    ledger gate, and must return the frozen truth (5S-1's ViewBoundTruth for a 5S-1 evaluation)."""
    de._assert_evaluator_path(work)
    out_path = os.path.join(work, OUT_NAME)
    if os.path.exists(out_path):
        raise Refused('ALREADY_WRITTEN', '%s exists (write-once)' % OUT_NAME)
    ev, ev_file_sha = _read_evaluation(work)
    it, seq, decs, trs = v1._load_intake(work)
    if it['episode_id'] != ev['episode_id']:
        raise Refused('EVALUATION_MISMATCH', 'the intake and the evaluation name different episodes')
    if oc.content_sha256(seq) != ev['sequence']['content_sha256'] or len(decs) != ev['sequence']['n_decisions'] or \
            [oc.content_sha256(d) for d in decs] != [r['content_sha256'] for r in ev['decisions']]:
        raise Refused('EVALUATION_MISMATCH', 'the intake is not the sequence and decisions the evaluation scored')
    with open(brainview_path, 'rb') as f:
        raw = f.read()
    try:        # A4: a view that is not JSON is read raw only (and the record says so)
        view = json.loads(raw)
    except (ValueError, RecursionError):
        view = None
    rb = ev.get('view_binding') or {}
    if ev['schema'] == s5.SEQ_EVAL_SCHEMA and hashlib.sha256(raw).hexdigest() != rb.get('bound_sha256'):
        raise Refused('BRAINVIEW_MISMATCH', 'the supplied view is not the view the evaluation is bound to')
    gov = load_governance(governance_dir, len(decs)) if governance_dir else None
    coverage, cov_problems, cov_binding = governance_coverage(governance_dir, governance_ledger, seq, decs, gov or [])
    # truth, through the frozen gate: after the intake seal, logged
    access = bs._ledger_gate(work, it, clock(), reader=READER)
    truth = truth_loader(it['episode_id'])
    if truth['episode_id'] != it['episode_id']:
        raise Refused('TRUTH_MISMATCH', 'truth is for %s' % truth['episode_id'])
    et = ev['truth']
    if truth['truth_seal'] != et['truth_seal'] or truth['episode_json_sha256'] != et['episode_json_sha256'] or \
            sorted(f['sha256'] for f in truth['files']) != sorted(f['sha256'] for f in et['files']):
        raise Refused('TRUTH_MISMATCH', 'the truth read is not the truth the evaluation read')
    binding = bind(ev, seq, raw, truth, it['episode_id'])
    tokens = truth['leakage_tokens']
    lp = ev['leakage_post_seal']
    if lp.get('tokens_checked') != len(tokens):
        raise Refused('TOKENS_MISMATCH', 'the recorded scan checked %r tokens, the frozen truth loader gives %d' % (
            lp.get('tokens_checked'), len(tokens)))
    # O1: exactly v1's scan of the Brain-side output; must reproduce the recorded decision_hits
    o1 = sorted(t for _, t in bs._hits(tokens, common.canonical({'sequence': seq, 'decisions': decs, 'traces': trs})))
    if o1 != sorted(lp['decision_hits']):
        raise Refused('OUTPUT_PLANE_MISMATCH', 'the v1 output-plane scan does not reproduce the recorded decision_hits')
    # O2: the governance verdicts, v1 rule
    o2 = []
    if gov is not None:       # the parsed verdicts, and (A3/M3, A4/U5) the bytes of any not a JSON object or with a duplicate key
        o2 = [t for _, t in bs._hits(tokens, common.canonical([g[2] for g in gov]))]
        for g in gov:
            if g[3] is not None:
                o2 += [t for _, t in bs._hits(tokens, g[3])]
        o2 = sorted(set(o2))
    # input view: ids and full-precision instants unchanged; the truncation family for applied/removed; A4: two readings
    win = view.get('window') if isinstance(view, dict) else None
    ws = (win.get('start') if isinstance(win, dict) else None) or (decs[0].get('decided_at') if decs else None) or access['at']
    instants = sorted({s[f] for s in truth['steps'] for f in FAMILY_FIELDS if s.get(f)})
    (vid, vinst, family, counted), dec, comb = scan_view_decoded(raw, view, tokens, instants, ws, binding['grid_step_s'])
    rec_view = set(lp.get('brainview_hits') or ())
    rel = {'family_hits_without_v1_ms_token': sum(1 for f in family for o in f['occurrences']
                                                  if o['disposition'] == 'COUNTED' and not o['contains_v1_ms_token']
                                                  and f['precision_digits'] >= 3),
           'id_or_instant_hits_not_recorded': sorted(set(comb['id_hits'] + comb['instant_hits']) - rec_view),
           'recorded_view_hits_dispositions': {t: sorted({o['disposition'] for f in family if f['v1_ms_token'] == t
                                                          for o in f['occurrences']}) or
                                               (['COUNTED'] if t in vid + vinst else ['NOT_FOUND'])
                                               for t in sorted(rec_view)},
           # A4: the decoded reading's family hits, and the dispositions it gives the recorded view hits
           'decoded_family_counted_without_recorded_token': sum(f['counted'] for f in dec['truncation_family']
                                                                if f['v1_ms_token'] not in rec_view),
           'recorded_view_hits_dispositions_decoded': [
               {'token': t, 'dispositions': sorted({o['disposition'] for f in dec['truncation_family'] if f['v1_ms_token'] == t
                                                    for o in f['occurrences']}) or
                (['COUNTED'] if t in dec['id_hits'] + dec['instant_hits'] else
                 ['NOT_FOUND'] if dec['applied'] else ['NOT_APPLIED'])} for t in sorted(rec_view)]}
    hits = bool(o1 or o2 or vid or vinst or counted or comb['id_hits'] or comb['instant_hits'] or comb['family_counted'])
    # A2: a hit is a LEAK; no hit but unverified governance coverage is NOT_VERIFIED; only PASS is ok
    status = 'LEAK' if hits else 'NOT_VERIFIED' if coverage == 'NOT_VERIFIED' else 'PASS'
    ok = status == 'PASS'
    rec = {'schema': SCHEMA, 'rule_version': RULE_VERSION, 'preregistration': prereg(), 'tool_sha256': TOOL_SHA256,
           'frozen_pins': dict(FROZEN), 'episode_id': it['episode_id'],
           'evaluation': {'schema': ev['schema'], 'evaluator_version': ev.get('evaluator_version', 'DECISION-EVAL-SEQ-v1'),
                          'content_sha256': ev['content_sha256'], 'file_sha256': ev_file_sha},
           'sequence_content_sha256': ev['sequence']['content_sha256'], 'view_binding': binding,
           'truth': {'truth_seal': truth['truth_seal'], 'episode_json_sha256': truth['episode_json_sha256'],
                     'files_sha256': sorted(f['sha256'] for f in truth['files'])},
           'truth_access': access, 'tokens_checked': len(tokens),
           'recorded': {'ok': lp['ok'], 'decision_hits': len(lp['decision_hits']), 'brainview_hits': len(lp.get('brainview_hits') or ()),
                        'brainview_grid_aligned': len(lp.get('brainview_grid_aligned') or ())},
           'output_plane': {'rule': 'v1 unchanged (brain_scorecard._hits): ids as whole tokens, instants and millisecond '
                                    'prefixes as byte substrings, no grid classification',
                            'o1': {'members': 'canonical {sequence, decisions, traces} of the sealed intake copies', 'hits': o1,
                                   'equals_recorded_decision_hits': True},
                            'o2': {'members': [{'index': i, 'sha256': h, 'verdict_sha256': (g or {}).get('content_sha256'),
                                                'ledger': (g or {}).get('ledger'), 'json_object': bad is None and pr is None,
                                                'problem': pr}
                                               for i, h, g, bad, pr in gov] if gov is not None else [],
                                   'supplied': gov is not None, 'hits': o2, 'coverage': coverage, 'coverage_problems': cov_problems,
                                   'binding': cov_binding,
                                   'rule': 'A2: VERIFIED only when every decision has its verdict, bound by digest to '
                                           'SEQUENCE-GOVERNANCE.json and to its entry in the verified governance ledger'}},
           'input_view': {'member': {'sha256': binding['scanned_view_sha256'], 'bytes': len(raw)},
                          'rule': 'ids and full-precision instants: v1 unchanged; applied/removed: truncation family '
                                  '(A) floor/ceil at 3..9 digits, (B) microsecond prefix; GRID_ALIGNED only for a view value '
                                  'with no sub-millisecond digits within 1 ms of the bound grid',
                          'window_start': ws, 'grid_step_s': binding['grid_step_s'],
                          'id_hits': vid, 'instant_hits': vinst, 'truncation_family': family, 'family_counted': counted,
                          'decoded_reading': dict(dec, rule='A4: every decoded JSON key and string value (duplicates '
                                                  'included), UTF-8, LF-joined; the same rule as the raw reading'),
                          'combined': dict(comb, rule='A4: a hit in either reading is a hit; ids and instants united; the '
                                           'family de-duplicated per instant by matched text, max of the two readings')},
           'relation_to_recorded': rel, 'status': status, 'ok': ok}
    rec = common.stamp(rec)
    common.write_once(out_path, rec)
    return rec


def summary_row(r):
    iv = r['input_view']
    return {'episode_id': r['episode_id'], 'ok': r['ok'], 'status': r.get('status'), 'o2_coverage': r['output_plane']['o2'].get('coverage'),
            'recorded_ok': r['recorded']['ok'],
            'evaluation_content_sha256': r['evaluation']['content_sha256'], 'bound_cadence': r['view_binding']['bound_cadence'],
            'o1_hits': len(r['output_plane']['o1']['hits']), 'o2_hits': len(r['output_plane']['o2']['hits']),
            'view_id_hits': len(iv['id_hits']), 'view_instant_hits': len(iv['instant_hits']), 'view_family_counted': iv['family_counted'],
            'view_family_grid_aligned': sum(f['grid_aligned'] for f in iv['truncation_family']),
            'view_family_excused': sum(f['excused'] for f in iv['truncation_family']),
            'decoded_reading_applied': (iv.get('decoded_reading') or {}).get('applied'),
            'view_decoded_id_hits': len((iv.get('decoded_reading') or {}).get('id_hits') or ()),
            'view_decoded_instant_hits': len((iv.get('decoded_reading') or {}).get('instant_hits') or ()),
            'view_decoded_family_counted': (iv.get('decoded_reading') or {}).get('family_counted'),
            'view_combined_id_hits': len((iv.get('combined') or {}).get('id_hits') or ()),
            'view_combined_instant_hits': len((iv.get('combined') or {}).get('instant_hits') or ()),
            'view_combined_family_counted': (iv.get('combined') or {}).get('family_counted'),
            'view_combined_family_excused': (iv.get('combined') or {}).get('family_excused'),
            'view_combined_family_grid_aligned': (iv.get('combined') or {}).get('family_grid_aligned')}


def summarize(records):
    rows = []
    for r in records:
        if r.get('schema') != SCHEMA or r.get('rule_version') != RULE_VERSION or not common.verify_stamp(r):
            raise Refused('VERDICT_UNVERIFIED', 'not a stamped %s record' % SCHEMA)
        rows.append(summary_row(r))
    rows.sort(key=lambda x: x['episode_id'])
    return common.stamp({'schema': SUMMARY_SCHEMA, 'rule_version': RULE_VERSION, 'tool_sha256': TOOL_SHA256, 'preregistration': prereg(),
                         'episodes': rows, 'ok': sum(1 for x in rows if x['ok']), 'not_ok': sum(1 for x in rows if not x['ok']),
                         'not_verified': sum(1 for x in rows if x['status'] == 'NOT_VERIFIED'),
                         'recorded_ok': sum(1 for x in rows if x['recorded_ok']),
                         'note': 'per episode; the recorded leakage_post_seal of each evaluation is unchanged and shown as recorded_ok'})


# ------------------------------------------------------------------------------------------------------------ CLI
def main(argv=None):
    ap = argparse.ArgumentParser(description='%s: separately versioned post-seal leakage verdict (evaluator plane)' % RULE_VERSION)
    sub = ap.add_subparsers(dest='cmd', required=True)
    e = sub.add_parser('verdict')
    e.add_argument('--work', required=True, help='the episode\'s eval-seq directory (INTAKE.json, SEQUENCE-EVALUATION.json)')
    e.add_argument('--brainview', required=True, help='the view the evaluation is bound to')
    e.add_argument('--scenarios', required=True)
    e.add_argument('--governance-dir', help='govern_sequences output: dNNN/VERDICT.json and SEQUENCE-GOVERNANCE.json')
    e.add_argument('--governance-ledger', help='the run\'s _governance/GOVERNANCE-LEDGER.jsonl the verdicts cite')
    s = sub.add_parser('summarize')
    s.add_argument('--out', required=True)
    s.add_argument('verdicts', nargs='+')
    a = ap.parse_args(argv)
    try:
        if a.cmd == 'summarize':
            de._assert_evaluator_path(a.out)
            out = summarize([common.read_json(p) for p in a.verdicts])
            common.write_once(a.out, out)
            print(a.out)
            return 0
        rec = verdict(a.work, s5.ViewBoundTruth(a.scenarios), a.brainview, a.governance_dir, governance_ledger=a.governance_ledger)
    except bs.Refused as x:     # A3/M2: the frozen gate raises the base class (decision_eval.Refused is a subclass)
        print(json.dumps({'refused': x.code, 'detail': x.detail}))
        return 3
    print(json.dumps(summary_row(rec), sort_keys=True))
    return 0


if __name__ == '__main__':
    sys.exit(main())
