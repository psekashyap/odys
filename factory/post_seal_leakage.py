"""Post-seal leakage check of one evaluated decision sequence (evaluator plane; stdlib only).

After the decisions are sealed and the evaluator has read truth through its gate (decision_eval), every evaluator-private
truth token is searched for in what the Brain read and in what it wrote. A hit means the Brain could have seen, or did
reproduce, something it must never know.

Tokens (truth_tokens): journal fault id, idempotency key, provider ref, world owner, recovery mode/intent, fault parameter
names, experiment id, spec/content/seal sha256, seed and family name as whole identifiers ('id'); the journal instants
(applied/removed/deadline/progress) at full precision ('instant') and applied/removed at millisecond prefix ('instant_ms').

Three planes, each with its rule:
  O1  the Brain-side output: canonical {sequence, decisions, traces} of the sealed intake copies; ids as whole tokens,
      instants and millisecond prefixes as byte substrings, nothing excused (hits());
  O2  the governance verdicts of the sequence (governance-seq/dNNN/VERDICT.json), same rule; their coverage must be VERIFIED:
      every decision has its verdict, bound by digest to SEQUENCE-GOVERNANCE.json and to its entry in the verified,
      hash-chained governance ledger. Anything unreadable, a non-object or a duplicate key is a coverage problem, and the
      bytes of such a file are still scanned;
  view the Brain's INPUT view (the bound sealed BrainView bytes), read twice: raw bytes, and every decoded JSON key and
      string value (duplicates included, LF-joined). Ids and full-precision instants as in O1. applied_at / removed_at by
      the truncation family: a view timestamp S'.F (maximal digit run F) is a hit of truth instant T when
        (A) F has no non-zero digit after the ninth and equals floor_k(T) or ceil_k(T) for some k in 3..9, or
        (B) S' is T's second and F's first 6 digits equal T's.
      A hit with no sub-millisecond digits within 1 ms of the view's scrape grid (window.start + n * step, step 15 s or 5 s)
      is GRID_ALIGNED (reported, not counted): every metric series has a sample there. A timestamp that merely shares T's
      millisecond is EXCUSED_COINCIDENCE (reported, not counted).
      SAMPLE_TIME (sample_time_instants): a full-precision journal instant (a whole-second backstop or recovery deadline,
      say) with no sub-millisecond digit, within 1 ms of the bound grid, whose every occurrence in the raw bytes and in the
      decoded reading is the exact, unescaped value of a metric sample time (metrics[].samples[].at), is GRID_ALIGNED
      (instant_grid_aligned, not counted): that timestamp is fixed by the window and step the Brain reads anyway. One
      occurrence anywhere else (a key, a log/span/event time, a message, a sample value, a window bound, an escaped spelling)
      or off the grid keeps the instant counted.

status: LEAK (any counted hit), NOT_VERIFIED (no hit, but O2 coverage is not VERIFIED for a sequence with decisions) or PASS;
ok is status == PASS. The record (schema odys.post-seal-leakage.v2, file POST-SEAL-LEAKAGE.v2.json: data format names that
sealed post-seal directories carry) is written by decision_eval beside the sequence evaluation it is bound to.
"""
import calendar
import hashlib
import io
import json
import os
import re
import time

if __package__ in (None, ''):
    from factory import baseline_observer as bo, common, families, governance as gv  # noqa: E402
    from factory.connector import engine as eng  # noqa: E402
else:
    from . import baseline_observer as bo, common, families, governance as gv
    from .connector import engine as eng

oc = gv.oc
RULE_VERSION = 'LEAK-VERDICT-V2'       # data identifier carried by sealed records and read by Mission Control
SCHEMA = 'odys.post-seal-leakage.v2'
OUT_NAME = 'POST-SEAL-LEAKAGE.v2.json'
PRECISIONS = tuple(range(3, 10))       # fractional digits: 1 ms .. 1 ns
MICRO_DIGITS = 6                       # clause (B): microsecond prefix
GRID_TOL_NS = 10 ** 6                  # 1 ms
GRID_TOL_S = 0.001
NS = 10 ** 9
MAX_POINTERS = 50
_SEC = r'[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}'
_INSTANT = re.compile(r'^(%s)(?:\.([0-9]+))?' % _SEC)
FAMILY_FIELDS = ('applied_at', 'removed_at')


class LeakageRefused(RuntimeError):
    def __init__(self, code, detail):
        super().__init__('%s: %s' % (code, detail))
        self.code, self.detail = code, detail


# ------------------------------------------------------------------------------------------------------------ tokens
def truth_tokens(ep, j):
    """[(kind, token)] of one journal record and its lifecycle EPISODE.json: 'id' = a whole identifier token, 'instant' = a
    full-precision journal instant, 'instant_ms' = its millisecond prefix."""
    ids = {j['fault_id'], j['idempotency_key'], j['provider_ref'], j['world_owner_id'], j['recovery_mode'], j['recovery_intent'],
           ep['experiment_id'], ep['spec_sha256'], ep['content_sha256'], str(ep['seed']), ep['verdict']['seal_sha256'],
           families.FAMILIES[ep['steps'][0]['family']]['name']} | set(j.get('params', {}))
    out = [('id', t) for t in ids if isinstance(t, str) and len(t) >= 6]
    for k in ('applied_at', 'removed_at', 'deadline', 'recovery_deadline', 'last_progress_at'):
        if j.get(k):
            out.append(('instant', j[k]))
    out += [('instant_ms', j[k][:23]) for k in ('applied_at', 'removed_at') if j.get(k)]
    return sorted(set(out))


def utc_instant(prefix):
    """An instant_ms token (journal instant[:23]) as an RFC 3339 UTC instant: the Z is appended only when the slice lost it."""
    return prefix if prefix.endswith('Z') else prefix + 'Z'


def grid_aligned(prefix, window_start, step_s=bo.BUCKET_S):
    """True when a millisecond instant is a scrape-grid point (window.start + k * step_s)."""
    off = (bo.ts(utc_instant(prefix)) - bo.ts(window_start)) % step_s
    return min(off, step_s - off) < GRID_TOL_S


def hits(tokens, data):
    """[(kind, token)] found in data: ids as whole tokens, instants and millisecond prefixes as byte substrings."""
    out = []
    for kind, t in tokens:
        if kind == 'id':
            if re.search(rb'(?<![A-Za-z0-9_])' + re.escape(t.encode()) + rb'(?![A-Za-z0-9_])', data):
                out.append((kind, t))
        elif t.encode() in data:
            out.append((kind, t))
    return out


def leakage_scan(tokens, output, brainview_sha256=None, window_start=None, brainview_bytes=None, step_s=bo.BUCKET_S):
    """The plain scan: output hits (every hit counts) and view-byte hits, a millisecond hit on the view's grid classified."""
    ws = window_start or output['window']['start']
    out = {'method': 'post-seal search of evaluator-private identifiers as whole tokens and of the journal instants (full precision; '
                     'applied/removed at millisecond prefix; a millisecond hit on the view\'s %g s scrape grid is classified, '
                     'not counted)' % step_s, 'tokens_checked': len(tokens)}
    out['decision_hits'] = sorted(t for _, t in hits(tokens, common.canonical(output)))
    if brainview_bytes is not None:
        if hashlib.sha256(brainview_bytes).hexdigest() != brainview_sha256:
            raise LeakageRefused('BRAINVIEW_MISMATCH', 'the scanned view is not the view the decision was sealed on')
        bh = hits(tokens, brainview_bytes)
        out['brainview_bytes'] = len(brainview_bytes)
        ga = {(k, t) for k, t in bh if k == 'instant_ms' and grid_aligned(t, ws, step_s)}
        out['brainview_grid_aligned'] = sorted(t for _, t in ga)
        out['brainview_hits'] = sorted(t for k, t in bh if (k, t) not in ga)
    out['ok'] = not out['decision_hits'] and not out.get('brainview_hits')
    return out


# ------------------------------------------------------------------------------------------------------------ instants
def sec_ns(sec):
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
    return sec_ns(sec) + int(_pad9(frac))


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
    """A view value with no sub-millisecond digits within 1 ms of window.start + n * step."""
    if v % 10 ** 6:
        return False
    off = (v - window_start_ns) % step_ns
    return min(off, step_ns - off) < GRID_TOL_NS


def family_scan(data, instant, window_start_ns, step_ns):
    """Every view timestamp related to one truth instant: hits (clause A / B, COUNTED or GRID_ALIGNED) and the excused
    occurrences of its millisecond prefix. Offsets index data; no value is returned."""
    sp = split_instant(instant)
    if sp is None:
        raise LeakageRefused('TRUTH_SHAPE', 'a journal instant is not RFC 3339')
    sec, g = sp
    gp = _pad9(g)
    t = instant_ns(sec, g)
    cand = roundings(t)
    occ = []
    for s in sorted({sec} | {_sec_str(v) for v in cand}):
        base = sec_ns(s)
        # every start position, overlapping ones included (a lookahead consumes nothing)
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
            ms_prefix = same and len(g) >= 3 and len(f) >= 3 and f[:3] == g[:3]
            if not clauses and not ms_prefix:
                continue
            if not clauses:
                disp = 'EXCUSED_COINCIDENCE'
            elif not extra.strip('0') and grid_aligned_ns(v, window_start_ns, step_ns):
                disp = 'GRID_ALIGNED'
            else:
                disp = 'COUNTED'
            occ.append({'offset': m.start(1), 'end': m.end(1), 'frac_digits': len(f), 'shared_digits': shared, 'clauses': clauses,
                        'disposition': disp, 'contains_ms_token': ms_prefix})
    occ.sort(key=lambda o: o['offset'])
    return occ


# ------------------------------------------------------------------------------------------------------------ pointers
def _esc(k):
    return str(k).replace('~', '~0').replace('/', '~1')


def locate(view, texts):
    """{text: [JSON pointer, ...]} of every string value or key of the parsed view that contains text as a timestamp S.F with
    its maximal digit run."""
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
        raise LeakageRefused('TOKENS_MISMATCH', 'the truth steps\' applied/removed instants are not the instant_ms tokens\' instants')
    wsp = split_instant(window_start)
    if wsp is None:
        raise LeakageRefused('VIEW_SHAPE', 'the view window start is not RFC 3339')
    return instant_ns(*wsp), int(round(grid_step_s * NS))


def _read_plane(data, view, tokens, instants, ws_ns, step_ns, texts_out=None, sample_times=frozenset()):
    """One reading of the input view (bytes data): (id hits, counted instant hits, truncation family, counted, grid-aligned
    instant hits). A full-precision instant in sample_times (sample_time_instants) is GRID_ALIGNED: reported, not counted."""
    view_hits = hits([(k, t) for k, t in tokens if k in ('id', 'instant')], data)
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
        family.append({'ms_token': inst[:23], 'precision_digits': len(split_instant(inst)[1]), 'occurrences': occ,
                       'counted': sum(1 for o in occ if o['disposition'] == 'COUNTED'),
                       'grid_aligned': sum(1 for o in occ if o['disposition'] == 'GRID_ALIGNED'),
                       'excused': sum(1 for o in occ if o['disposition'] == 'EXCUSED_COINCIDENCE')})
    inst = [t for k, t in view_hits if k == 'instant']
    return (sorted(t for k, t in view_hits if k == 'id'), sorted(t for t in inst if t not in sample_times), family,
            sum(f['counted'] for f in family), sorted(t for t in inst if t in sample_times))


class _Pairs(list):
    """An object of the view as its (key, value) pairs, duplicates kept."""


def decoded_view_bytes(raw):
    """The decoded reading of the view, or None when the view is not JSON: every decoded key and string value, at any depth,
    under duplicate keys too, UTF-8 (lone surrogates kept), in document order, joined by one LF. (bytes, n strings)."""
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


def _sample_times(raw):
    """{text: n}: every string value at the view's own metric sample-time path metrics[].samples[].at (top-level 'metrics'
    only; duplicate keys kept), or {} when the view is not JSON."""
    try:
        tree = json.loads(raw, object_pairs_hook=_Pairs)
    except (ValueError, RecursionError):
        return {}
    out = {}

    def members(x, key):
        return [v for k, v in x if k == key and isinstance(v, list)] if isinstance(x, _Pairs) else []
    for series_list in members(tree, 'metrics'):
        for series in series_list:
            for samples in members(series, 'samples'):
                for s in samples:
                    for k, v in (s if isinstance(s, _Pairs) else ()):
                        if k == 'at' and isinstance(v, str):
                            out[v] = out.get(v, 0) + 1
    return out


def sample_time_instants(raw, instants, window_start_ns, step_ns):
    """The full-precision journal instants that reach the view ONLY as its own metric sample times on its scrape grid
    (SAMPLE_TIME rule): the instant has no sub-millisecond digit, lies within 1 ms of window.start + n * step, and every
    occurrence of its exact spelling, in the raw bytes and in the decoded reading alike, is the exact, unescaped string value
    of a metric sample time (metrics[].samples[].at). Such a timestamp is fixed by the window and the step the Brain sees
    anyway; the deadline merely falls on the grid. Any other occurrence (a key, a log, span or event time, a message, a
    sample value, a window bound, an escaped spelling, an off-grid or sub-millisecond sample time) keeps it counted."""
    if not instants:
        return set()
    times = _sample_times(raw)
    dv = decoded_view_bytes(raw)
    out = set()
    for inst in instants:
        sp = split_instant(inst)
        n = times.get(inst, 0)
        if sp is None or not n or sp[1][3:].strip('0') or dv is None:
            continue
        if not grid_aligned_ns(instant_ns(*sp), window_start_ns, step_ns):
            continue
        b = inst.encode()
        if raw.count(b) == n and dv[0].count(b) == n:
            out.add(inst)
    return out


def _token_pointers(view, toks):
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


def _sample_time_set(raw, tokens, ws_ns, step_ns):
    return sample_time_instants(raw, sorted({t for k, t in tokens if k == 'instant'}), ws_ns, step_ns)


def scan_raw(raw, view, tokens, instants, window_start, grid_step_s):
    """The raw reading alone: (id hits, counted instant hits, truncation family, counted)."""
    ws_ns, step_ns = _check_view_args(tokens, instants, window_start, grid_step_s)
    return _read_plane(raw, view, tokens, instants, ws_ns, step_ns, sample_times=_sample_time_set(raw, tokens, ws_ns, step_ns))[:4]


def scan_view(raw, view, tokens, instants, window_start, grid_step_s):
    """The raw reading, the decoded reading and their combination: (raw tuple, decoded dict, combined dict). A hit in either
    reading is a hit; per instant the family is de-duplicated by matched text, a text counting max(n_raw, n_decoded) times."""
    ws_ns, step_ns = _check_view_args(tokens, instants, window_start, grid_step_s)
    raw_texts, dec_texts = [], []
    st = _sample_time_set(raw, tokens, ws_ns, step_ns)
    rv5 = _read_plane(raw, view, tokens, instants, ws_ns, step_ns, raw_texts, st)
    rv, rga = rv5[:4], rv5[4]
    dv = decoded_view_bytes(raw)
    if dv is None:
        dec = {'applied': False, 'reason': 'VIEW_NOT_JSON', 'strings': 0, 'bytes': 0, 'id_hits': [], 'instant_hits': [],
               'instant_grid_aligned': [], 'hit_pointers': [], 'truncation_family': [], 'family_counted': 0}
        dec_texts = [[] for _ in instants]
    else:
        data, n = dv
        did, dinst, dfam, dcounted, dga = _read_plane(data, view, tokens, instants, ws_ns, step_ns, dec_texts, st)
        dec = {'applied': True, 'reason': None, 'strings': n, 'bytes': len(data), 'id_hits': did, 'instant_hits': dinst,
               'instant_grid_aligned': dga, 'hit_pointers': _token_pointers(view, sorted(set(did + dinst))),
               'truncation_family': dfam, 'family_counted': dcounted}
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
    comb_inst = set(rv[1]) | set(dec['instant_hits'])
    comb = {'id_hits': sorted(set(rv[0]) | set(dec['id_hits'])), 'instant_hits': sorted(comb_inst),
            'instant_grid_aligned': sorted((set(rga) | set(dec['instant_grid_aligned'])) - comb_inst),
            'family_counted': tot['COUNTED'], 'family_grid_aligned': tot['GRID_ALIGNED'],
            'family_excused': tot['EXCUSED_COINCIDENCE']}
    comb['_raw_instant_grid_aligned'] = rga
    return rv, dec, comb


# ------------------------------------------------------------------------------------------------------------ governance
class _DuplicateKey(Exception):
    """An exact duplicate object key in a governance input."""


def _no_dup_pairs(pairs):
    keys = [k for k, _ in pairs]
    if len(set(keys)) != len(keys):
        raise _DuplicateKey()
    return dict(pairs)


def _loads_strict(b):
    return json.loads(b, object_pairs_hook=_no_dup_pairs)


def _ename(e):
    return type(e).__name__


def load_governance(d, n):
    """[(index, sha256 or None, verdict or None, raw bytes or None, problem or None)] of governance-seq/dNNN/VERDICT.json. A file
    that is not a JSON object or has a duplicate key is (index, sha256, None, its bytes, problem): its coverage is NOT_VERIFIED
    and its bytes are still scanned. An unreadable file is (index, None, None, None, problem); an absent one is all None."""
    out = []
    for i in range(n):
        p = os.path.join(d, 'd%03d' % i, 'VERDICT.json')
        if not os.path.isfile(p):
            out.append((i, None, None, None, None))
            continue
        try:
            with open(p, 'rb') as f:
                raw = f.read()
        except Exception as e:      # an unreadable member is a coverage problem; the others are still read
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
    text = data.decode('utf-8', 'surrogateescape')
    out = []
    for n, x in enumerate(io.StringIO(text, newline=None), 1):
        try:
            out.append((n, x.encode('utf-8', 'surrogateescape').decode('utf-8')))
        except UnicodeDecodeError:
            out.append((n, None))
    return out


def governance_coverage(gdir, ledger_path, seq, decs, gov):
    """(coverage, problems, binding): whether the scanned governance verdicts are exactly the episode's, bound by digest to its
    SEQUENCE-GOVERNANCE.json and to the hash-chained governance ledger. Any exception is a coverage problem, never a crash."""
    if not decs:
        return 'NOT_APPLICABLE', [], {}
    probs, binding = [], {}
    try:
        _coverage(gdir, ledger_path, seq, decs, gov, probs, binding)
    except Exception as e:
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
        try:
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
            try:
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
    by_seq = {e['seq']: e for e in entries if type(e.get('seq')) is int}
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


# ------------------------------------------------------------------------------------------------------------ assessment
def assess(raw, view, tokens, steps, window_start, grid_step_s, seq, decs, trs, governance_dir=None, governance_ledger=None):
    """The three planes of one evaluated sequence: {'output_plane', 'input_view', 'status', 'ok'}. raw / view: the bound view's
    bytes and parse (view None when it is not JSON); tokens: truth_tokens of every journal record; steps: the truth steps."""
    gov = load_governance(governance_dir, len(decs)) if governance_dir else None
    coverage, cov_problems, cov_binding = governance_coverage(governance_dir, governance_ledger, seq, decs, gov or [])
    o1 = sorted(t for _, t in hits(tokens, common.canonical({'sequence': seq, 'decisions': decs, 'traces': trs})))
    o2 = []
    if gov is not None:       # the parsed verdicts, and the bytes of any that is not a JSON object or has a duplicate key
        o2 = [t for _, t in hits(tokens, common.canonical([g[2] for g in gov]))]
        for g in gov:
            if g[3] is not None:
                o2 += [t for _, t in hits(tokens, g[3])]
        o2 = sorted(set(o2))
    instants = sorted({s[f] for s in steps for f in FAMILY_FIELDS if s.get(f)})
    (vid, vinst, family, counted), dec, comb = scan_view(raw, view, tokens, instants, window_start, grid_step_s)
    vga = comb.pop('_raw_instant_grid_aligned')
    found = bool(o1 or o2 or vid or vinst or counted or comb['id_hits'] or comb['instant_hits'] or comb['family_counted'])
    status = 'LEAK' if found else 'NOT_VERIFIED' if coverage == 'NOT_VERIFIED' else 'PASS'
    return {'output_plane': {'rule': 'ids as whole tokens, instants and millisecond prefixes as byte substrings, nothing excused',
                             'o1': {'members': 'canonical {sequence, decisions, traces} of the sealed intake copies', 'hits': o1},
                             'o2': {'members': [{'index': i, 'sha256': h, 'verdict_sha256': (g or {}).get('content_sha256'),
                                                 'ledger': (g or {}).get('ledger'), 'json_object': bad is None and pr is None,
                                                 'problem': pr}
                                                for i, h, g, bad, pr in gov] if gov is not None else [],
                                    'supplied': gov is not None, 'hits': o2, 'coverage': coverage, 'coverage_problems': cov_problems,
                                    'binding': cov_binding,
                                    'rule': 'VERIFIED only when every decision has its verdict, bound by digest to '
                                            'SEQUENCE-GOVERNANCE.json and to its entry in the verified governance ledger'}},
            'input_view': {'member': {'bytes': len(raw)},
                           'rule': 'ids and full-precision instants as whole tokens / substrings; applied/removed: truncation '
                                   'family (A) floor/ceil at 3..9 digits, (B) microsecond prefix; GRID_ALIGNED only for a view '
                                   'value with no sub-millisecond digits within 1 ms of the bound grid; SAMPLE_TIME: a '
                                   'full-precision instant with no sub-millisecond digit, on the bound grid, whose every '
                                   'occurrence (raw and decoded) is the exact unescaped value of a metric sample time '
                                   '(metrics[].samples[].at) is GRID_ALIGNED (instant_grid_aligned), not counted',
                           'window_start': window_start, 'grid_step_s': grid_step_s,
                           'id_hits': vid, 'instant_hits': vinst, 'instant_grid_aligned': vga, 'truncation_family': family,
                           'family_counted': counted,
                           'decoded_reading': dict(dec, rule='every decoded JSON key and string value (duplicates included), '
                                                   'UTF-8, LF-joined; the same rule as the raw reading'),
                           'combined': dict(comb, rule='a hit in either reading is a hit; ids and instants united; the family '
                                            'de-duplicated per instant by matched text, max of the two readings')},
            'status': status, 'ok': status == 'PASS'}


def record(episode_id, assessment, evaluation, evaluation_file_sha256, sequence_content_sha256, binding, truth, access, tokens,
           view_sha256):
    """The stamped leakage record, bound to the sequence evaluation it belongs to (Mission Control verifies the binding)."""
    a = dict(assessment)
    a['input_view'] = dict(a['input_view'], member={'sha256': view_sha256, 'bytes': a['input_view']['member']['bytes']})
    rec = {'schema': SCHEMA, 'rule_version': RULE_VERSION, 'episode_id': episode_id,
           'evaluation': {'schema': evaluation['schema'], 'evaluator_version': evaluation.get('evaluator_version'),
                          'content_sha256': evaluation['content_sha256'], 'file_sha256': evaluation_file_sha256},
           'sequence_content_sha256': sequence_content_sha256, 'view_binding': binding,
           'truth': {'truth_seal': truth['truth_seal'], 'episode_json_sha256': truth['episode_json_sha256'],
                     'files_sha256': sorted(f['sha256'] for f in truth['files'])},
           'truth_access': access, 'tokens_checked': len(tokens)}
    rec.update(a)
    return common.stamp(rec)
