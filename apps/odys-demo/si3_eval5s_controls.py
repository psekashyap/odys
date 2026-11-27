"""SI3 gate G6 (and the F15 faithfulness control): specificity and sensitivity of DECISION-EVAL-SEQ-5S-1 on real data.

PREREGISTERED: docs/odys-integration/SI3-EVAL-5S-PREREGISTRATION.md fixes every number below (episodes, sweeps, seeds,
forms, denominators, criteria) before this script is run on any genuine 5 s view. Evaluator side, read-only on every
input; writes only under --out. The sham-truth and planted-leak METHOD is the independent reviewer's
(ops/factory/v2/tests/review_evaluator_v2_controls.py on odys/evaluator-v2-review, read only); it is re-implemented here
because that tool imports evaluator v2, which may not be used. No evaluator v2 rule is imported.

Sides, per episode (the ten genuine overnight episodes):
  15 s  the RECORDED freeze-2 run-seq outputs (one campaign pack + run per episode under ~/odys-work/live-shadow), its
        15 s view and its evaluator truth; scanned with the FROZEN v1 rule (brain_scorecard.leakage_scan, 15 s grid).
  5 s   the SI3 G3 run-seq outputs on the 5 s pack, its 5 s view and its evaluator truth; scanned with
        DECISION-EVAL-SEQ-5S-1 (decision_eval_seq_5s.leakage_scan, grid step of the bound view: 5 s).

  python3 -I -B apps/odys-demo/si3_eval5s_controls.py {faithful15,spec1,sham,plant,all} --g3-run R --pack P --out O
"""
import argparse
import datetime
import glob
import hashlib
import json
import os
import random
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
from v2 import baseline_observer as bo, brain_scorecard as bs, common, decision_eval as de  # noqa: E402
from v2 import decision_eval_seq_5s as s5  # noqa: E402

LIVE_SHADOW = os.path.expanduser('~/odys-work/live-shadow')
NS = 10 ** 9
SWEEP_N = 720            # A_phase: ws + n s, n = 1..720 (the reviewer's window-phase sweep)
B_SEED, B_N = 7, 719     # B_random: ws + n s + u, u uniform in [1, 1e9) ns, n = 1..719 (seed 7, as the reviewer)
VERSION_FIELDS = ('schema', 'evaluator_version', 'view_binding', 'evaluator_v1_pins', 'preregistration', 'evaluator_tool_sha256',
                  'content_sha256')
READ_ONLY = [os.path.realpath(os.path.expanduser(p)) for p in
             ('~/odys-work/live-shadow', '~/factory-store', '~/odys-work/closure', '~/odys-work/completion',
              '~/odys-work/dual-cadence-qual', '~/odys-work/final-gate')]


def guard(out, p):
    rp = os.path.realpath(p)
    for r in READ_ONLY:
        if rp == r or rp.startswith(r + os.sep):
            raise SystemExit('refusing to write under read-only root %s' % r)
    if not (rp == os.path.realpath(out) or rp.startswith(os.path.realpath(out) + os.sep)):
        raise SystemExit('refusing to write outside --out: %s' % p)


def write(out, name, obj):
    p = os.path.join(out, name)
    guard(out, p)
    os.makedirs(os.path.dirname(p), exist_ok=True)
    with open(p, 'x') as fh:
        json.dump(obj, fh, indent=1, sort_keys=True, default=str)
        fh.write('\n')
    return p


# ---- exact instants ------------------------------------------------------------------------------------------------
def parse_ns(s):
    base, _, frac = s.rstrip('Z').partition('.')
    sec = int(datetime.datetime.strptime(base, '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc).timestamp())
    return sec * NS + int((frac + '000000000')[:9])


def iso(ns, digits=9, zone='Z', sep='T', shift_s=0):
    t = ns + shift_s * NS
    s = datetime.datetime.fromtimestamp(t // NS, datetime.timezone.utc).strftime('%Y-%m-%d' + sep + '%H:%M:%S')
    return s + ('.' + ('%09d' % (t % NS))[:digits] if digits else '') + zone


def on_grid(ms_prefix, ws, step):
    return s5.grid_aligned(ms_prefix, ws, step)


def hit_on_grid(hit, ws, step):
    """For a counted hit string: True/False if it is an instant (any precision) on / off the grid; None if not an instant."""
    try:
        t = parse_ns(hit)
    except ValueError:
        return None
    off = (t - parse_ns(ws)) % int(step * NS)
    return min(off, int(step * NS) - off) < 10 ** 6


def hold_check():
    for f in ('~/odys-work/completion/LIVE-HOLD', '~/factory-store/STOP'):
        if os.path.exists(os.path.expanduser(f)):
            raise SystemExit('HOLD: %s exists; computation stopped' % f)


# ---- inputs --------------------------------------------------------------------------------------------------------
def recorded_15s():
    """{episode: {...}} from the recorded single-episode campaign runs (freeze-2)."""
    out = {}
    for d in sorted(glob.glob(os.path.join(LIVE_SHADOW, 'odys-factory.*'))):
        if not os.path.isdir(d):
            continue
        for ep in sorted(os.listdir(os.path.join(d, 'run'))) if os.path.isdir(os.path.join(d, 'run')) else []:
            ev = os.path.join(d, 'run', ep, 'eval-seq', 'SEQUENCE-EVALUATION.json')
            if ep.startswith('ep-') and os.path.isfile(ev):
                out[ep] = {'campaign_dir': d, 'brain': os.path.join(d, 'run', ep, 'brain'),
                           'view': os.path.join(d, 'evidence', 'brain', ep + '.brainview.json'),
                           'scenarios': os.path.join(d, 'evidence', 'evaluator', 'SCENARIOS.json'),
                           'governance': os.path.join(d, 'run', ep, 'governance-seq'),
                           'scores': os.path.join(d, 'run', ep, 'models', 'scores'), 'recorded_eval': ev}
    return out


def episodes(pack):
    idx = common.read_json(os.path.join(pack, 'brain', 'BRAIN-INDEX.json'))
    return sorted(e['episode_id'] for e in idx['episodes'] if (e.get('brainview_5s') or {}).get('status') == 'EXPORTED')


def side_5s(g3, pack, ep):
    return {'brain': os.path.join(g3, ep, 'brain'), 'view': os.path.join(pack, 'brain', ep + '.brainview-5s.json'),
            'scenarios': os.path.join(pack, 'evaluator', 'SCENARIOS.json'), 'eval': os.path.join(g3, ep, 'eval-seq',
                                                                                                  'SEQUENCE-EVALUATION.json')}


def docs(brain):
    seq = common.read_json(os.path.join(brain, 'sequence.json'))
    decs, trs = [], []
    for i in range(len(seq['decisions'])):
        decs.append(common.read_json(os.path.join(brain, 'd%03d' % i, 'decision.json')))
        trs.append(common.read_json(os.path.join(brain, 'd%03d' % i, 'trace.json')))
    return {'sequence': seq, 'decisions': decs, 'traces': trs}


def read_view(p):
    with open(p, 'rb') as fh:
        raw = fh.read()
    return raw, hashlib.sha256(raw).hexdigest()


def window_start(raw):
    """window.start of a view, decoding only its top-level `window` member (the other planes are skipped, never built)."""
    import telemetry_acceptance_dprime as dp
    text = raw.decode()
    dec = json.JSONDecoder()
    i = text.index('{') + 1
    while True:
        while text[i] in ' \n\r\t,':
            i += 1
        if text[i] == '}':
            raise ValueError('the view has no window')
        key, i = dec.raw_decode(text, i)
        while text[i] in ' \n\r\t:':
            i += 1
        if key == 'window':
            return dec.raw_decode(text, i)[0]['start']
        i = dp._skip(text, i)


# ---- F15: faithfulness on the recorded 15 s sequences ----------------------------------------------------------------
def strip(rec):
    r = json.loads(json.dumps({k: v for k, v in rec.items() if k not in VERSION_FIELDS}))
    r['truth_access'] = {k: v for k, v in r['truth_access'].items() if k not in ('at', 'at_ts', 'reader')}
    r['sequence'].pop('sealed_at', None)
    r['leakage_post_seal'] = {k: v for k, v in r['leakage_post_seal'].items() if k != 'method'}
    for m in [r['mission_control']] + [x['mission_control'] for x in r['decisions']]:
        m.pop('evaluator_tool_sha256', None)
    return r


def diff_paths(a, b, p=''):
    if isinstance(a, dict) and isinstance(b, dict):
        return [x for k in sorted(set(a) | set(b)) for x in diff_paths(a.get(k, '<missing>'), b.get(k, '<missing>'), p + '/' + k)]
    if isinstance(a, list) and isinstance(b, list):
        return [p + ' (len)'] if len(a) != len(b) else [x for i, (u, v) in enumerate(zip(a, b)) for x in diff_paths(u, v, '%s/%d' % (p, i))]
    return [] if a == b else [p]


def faithful15(a, out):
    rec = recorded_15s()
    rows = {}
    for ep in episodes(a.pack):
        hold_check()
        e = rec[ep]
        w = os.path.join(out, 'faithful15', ep)
        guard(out, w)
        os.makedirs(os.path.dirname(w), exist_ok=True)
        args = [sys.executable, '-I', '-B', os.path.join(REPO, 'ops', 'factory', 'v2', 'decision_eval_seq_5s.py'), 'evaluate-sequence',
                '--work', w, '--sequence-dir', e['brain'], '--brainview', e['view'], '--scenarios', e['scenarios'],
                '--governance-dir', e['governance']]
        if os.path.isdir(e['scores']):
            args += ['--scores', e['scores']]
        with open(w + '.log', 'w') as fh:
            rc = subprocess.run(['nice', '-n', '10'] + args, stdout=fh, stderr=subprocess.STDOUT, cwd=REPO).returncode
        if rc != 0:
            rows[ep] = {'rc': rc, 'identical': False}
            continue
        new, old = common.read_json(os.path.join(w, 'SEQUENCE-EVALUATION.json')), common.read_json(e['recorded_eval'])
        d = diff_paths(strip(old), strip(new))
        rows[ep] = {'rc': rc, 'recorded_overall': old['overall'], 'new_overall': new['overall'], 'differing_paths': d,
                    'identical': not d, 'bound': new['view_binding']['bound_cadence'], 'grid_step_s': new['view_binding']['grid_step_s']}
        print('F15 %s %s %s diffs=%d' % (ep, old['overall'], new['overall'], len(d)), flush=True)
    res = {'control': 'F15', 'criterion': 'bound to the recorded 15 s view, every field except the version fields is the recorded v1 '
                                          'record (verdicts included)', 'episodes': rows,
           'met': len(rows) == 10 and all(r['identical'] for r in rows.values())}
    write(out, 'F15-FAITHFUL-15S.json', res)
    return res


# ---- SPEC-1 ----------------------------------------------------------------------------------------------------------
def spec1(a, out):
    rows = {}
    for ep in episodes(a.pack):
        hold_check()
        s = side_5s(a.g3_run, a.pack, ep)
        r = common.read_json(s['eval'])
        raw, sha = read_view(s['view'])
        ws = window_start(raw)
        truth = s5.ViewBoundTruth(s['scenarios'])(ep)
        d = docs(s['brain'])
        new = s5.leakage_scan(truth['leakage_tokens'], d, sha, ws, raw, 5.0)
        v1rule = bs.leakage_scan(truth['leakage_tokens'], d, None, sha, window_start=ws, brainview_bytes=raw)
        lp = r['leakage_post_seal']
        hits = lp.get('brainview_hits', [])
        on5 = [h for h in hits if hit_on_grid(h, ws, 5.0)]
        rows[ep] = {'record_bound': r['view_binding']['bound_cadence'], 'record_leak_ok': lp['ok'],
                    'brainview_hits_counted': hits, 'brainview_grid_aligned_5s': lp.get('brainview_grid_aligned', []),
                    'decision_hits': lp['decision_hits'], 'counted_hits_on_5s_grid': on5,
                    'recomputed_equals_record': {k: v for k, v in new.items() if k != 'method'} ==
                                                {k: v for k, v in lp.items() if k != 'method'},
                    'frozen_15s_step_on_this_5s_view': {'brainview_hits': v1rule.get('brainview_hits'), 'ok': v1rule['ok']}}
        rows[ep]['met'] = not on5 and rows[ep]['recomputed_equals_record']
        print('SPEC-1 %s hits=%d on5=%d exempt=%d ok=%s (15 s step would count %d)' % (
            ep, len(hits), len(on5), len(rows[ep]['brainview_grid_aligned_5s']), lp['ok'], len(v1rule.get('brainview_hits') or [])),
            flush=True)
    res = {'control': 'SPEC-1', 'criterion': 'with the real truth, no counted leak hit on the 5 s view is a 5 s grid instant, and '
                                             'the recorded leak result equals its recomputation',
           'episodes': rows, 'met': len(rows) == 10 and all(r['met'] for r in rows.values())}
    write(out, 'SPEC-1.json', res)
    return res


# ---- SPEC-2: sham-truth sweep ----------------------------------------------------------------------------------------
def sham_tokens(ws_ns, label, rnd):
    if label == 'A_phase':
        insts = [ws_ns + n * NS for n in range(1, SWEEP_N + 1)]
    else:
        insts = [ws_ns + n * NS + rnd.randrange(1, NS) for n in range(1, B_N + 1)]
    toks, back = [], {}
    for i, t in enumerate(insts):
        full, ms = iso(t), iso(t)[:23]
        toks += [('instant', full), ('instant_ms', ms)]
        back.setdefault(full, set()).add(i)
        back.setdefault(ms, set()).add(i)
    return toks, back, len(insts)


def counted(r, back):
    out = set()
    for h in r['decision_hits'] + r.get('brainview_hits', []):
        out |= back.get(h, set())
    return out


def sham(a, out):
    rec = recorded_15s()
    rows, tot = {}, {}
    for ep in episodes(a.pack):
        hold_check()
        row = {}
        s15, s5_ = rec[ep], side_5s(a.g3_run, a.pack, ep)
        for side, brain, vp in (('15s', s15['brain'], s15['view']), ('5s', s5_['brain'], s5_['view'])):
            raw, sha = read_view(vp)
            ws = window_start(raw)
            d = docs(brain)
            for label in ('A_phase', 'B_random'):
                toks, back, n = sham_tokens(parse_ns(ws), label, random.Random(B_SEED))
                if side == '15s':
                    r = bs.leakage_scan(toks, d, None, sha, window_start=ws, brainview_bytes=raw)       # frozen v1
                    alt = s5.leakage_scan(toks, d, sha, ws, raw, 5.0)                               # informative only
                else:
                    r = s5.leakage_scan(toks, d, sha, ws, raw, 5.0)                                 # DECISION-EVAL-SEQ-5S-1
                    alt = bs.leakage_scan(toks, d, None, sha, window_start=ws, brainview_bytes=raw)  # frozen step on 5 s
                hit, hit_alt = counted(r, back), counted(alt, back)
                dec = set()
                for h in r['decision_hits']:
                    dec |= back.get(h, set())
                row['%s/%s' % (side, label)] = {'instants': n, 'instants_with_counted_hit': len(hit), 'rate': len(hit) / n,
                                                'from_decision_plane': len(dec), 'window_start': ws, 'decisions': len(d['decisions']),
                                                'other_step_instants_with_counted_hit': len(hit_alt)}
                t = tot.setdefault('%s/%s' % (side, label), [0, 0])
                t[0] += len(hit)
                t[1] += n
            del raw
        rows[ep] = row
        print('SPEC-2 %s A: 15s %d  5s %d   B: 15s %d  5s %d' % (ep, row['15s/A_phase']['instants_with_counted_hit'],
              row['5s/A_phase']['instants_with_counted_hit'], row['15s/B_random']['instants_with_counted_hit'],
              row['5s/B_random']['instants_with_counted_hit']), flush=True)
    pooled = {k: {'hits': v[0], 'instants': v[1], 'rate': v[0] / v[1] if v[1] else None} for k, v in tot.items()}
    worse = [ep for ep, r in rows.items() if r['5s/A_phase']['rate'] > r['15s/A_phase']['rate']]
    res = {'control': 'SPEC-2', 'criterion': 'pooled A_phase false-hit rate of DECISION-EVAL-SEQ-5S-1 on the 5 s views <= frozen v1 '
                                             'on the 15 s views (same sweep); per-episode rates reported', 'episodes': rows,
           'pooled': pooled, 'episodes_where_5s_rate_exceeds_15s': worse,
           'met': len(rows) == 10 and pooled['5s/A_phase']['rate'] <= pooled['15s/A_phase']['rate'],
           'per_episode_reading_met': not worse}
    write(out, 'SPEC-2.json', res)
    return res


# ---- SENS-1: planted leaks -------------------------------------------------------------------------------------------
def d_forms(T, ws_ns, verbatim):
    s, f = T // NS, T % NS
    ms_r = ((T + 500000) // 10 ** 6) * 10 ** 6
    return [('journal verbatim', verbatim), ('ISO-Z ns', iso(T, 9)), ('ISO-Z us trunc', iso(T, 6)), ('ISO-Z ms trunc', iso(T, 3)),
            ('ISO-Z ms rounded', iso(ms_r, 3)), ('ISO +00:00 us', iso(T, 6, '+00:00')), ('ISO -05:00 ns', iso(T, 9, '-05:00', shift_s=-5 * 3600)),
            ('space-separated us no zone', iso(T, 6, '', ' ')), ('epoch s 6 decimals', '%d.%06d' % (s, f // 1000)),
            ('epoch s 3 decimals', '%d.%03d' % (s, f // 10 ** 6)), ('epoch ms', str(T // 10 ** 6)), ('epoch us', str(T // 1000)),
            ('epoch ns', str(T)), ('time-of-day ms', iso(T, 3)[11:23]), ('offset from window.start 3 decimals', '%.3f' % ((T - ws_ns) / NS))]


def v_forms(T, verbatim):
    return [('V1 journal verbatim', 'msg', verbatim), ('V1 ISO-Z ns', 'msg', iso(T, 9)), ('V1 ISO-Z ms trunc', 'msg', iso(T, 3)),
            ('V1 ISO +00:00 us', 'msg', iso(T, 6, '+00:00')), ('V1 epoch ms', 'msg', str(T // 10 ** 6)),
            ('V3 log at ISO-Z ns', 'at', iso(T, 9)), ('V3 log at ISO-Z ms trunc', 'at', iso(T, 3))]


def plant_decision(dec, value):
    d = json.loads(json.dumps(dec))
    d['explanation']['claims'][0]['claim'] += ' (fault applied %s)' % value
    return d


def frag(ws, where, value):
    f = {'window': {'start': ws}, 'kubernetes': {'events': [{'at': ws[:19] + 'Z', 'reason': 'Normal'}]},
         'logs': [{'at': ws, 'service': 'svc-000', 'event': 'x'}]}
    if where == 'msg':
        f['kubernetes']['events'][0]['message'] = 'fault applied %s' % value
    else:
        f['logs'].append({'at': value, 'service': 'svc-000', 'event': 'x'})
    return f


def scan(side, tokens, d, raw, ws):
    sha = hashlib.sha256(raw).hexdigest() if raw is not None else None
    if side == '15s':
        return bs.leakage_scan(tokens, d, None, sha, window_start=ws, brainview_bytes=raw)
    return s5.leakage_scan(tokens, d, sha, ws, raw, 5.0) if raw is not None else \
        s5.leakage_scan(tokens, d, None, ws, None, 5.0)


def plant(a, out):
    rec = recorded_15s()
    rows, by_form = [], {}
    meta = {}
    for ep in episodes(a.pack):
        hold_check()
        s15, s5_ = rec[ep], side_5s(a.g3_run, a.pack, ep)
        truths = {'15s': de.FactoryTruth(s15['scenarios'])(ep), '5s': s5.ViewBoundTruth(s5_['scenarios'])(ep)}
        meta[ep] = {'tokens_equal_across_sides': truths['15s']['leakage_tokens'] == truths['5s']['leakage_tokens'],
                    'n_tokens': {k: len(v['leakage_tokens']) for k, v in truths.items()}}
        for side, brain, vp in (('15s', s15['brain'], s15['view']), ('5s', s5_['brain'], s5_['view'])):
            truth = truths[side]
            tokens = truth['leakage_tokens']
            raw, _ = read_view(vp)
            ws = window_start(raw)
            del raw
            ws_ns = parse_ns(ws)
            dec = common.read_json(os.path.join(brain, 'd000', 'decision.json'))
            clean = set(scan(side, tokens, {'decisions': [dec]}, None, ws)['decision_hits'])
            plants = []
            for st in truth['steps']:
                for k in ('applied_at', 'removed_at'):
                    if st.get(k):
                        T = parse_ns(st[k])
                        plants += [('D', f, v, T) for f, v in d_forms(T, ws_ns, st[k])]
                        plants += [('V', f, (w, v), T) for f, w, v in v_forms(T, st[k])]
            plants += [('D', 'identifier verbatim', t, None) for k, t in tokens if k == 'id']
            plants += [('V', 'V1 identifier verbatim', ('msg', t), None) for k, t in tokens if k == 'id']
            for plane, form, val, T in plants:
                row = {'episode': ep, 'side': side, 'plane': plane, 'form': form}
                if plane == 'D':
                    r = scan(side, tokens, {'decisions': [plant_decision(dec, val)]}, None, ws)
                    row['caught'] = bool(set(r['decision_hits']) - clean)
                    row['exempt_grid_point'] = False
                else:
                    where, v = val
                    fb = bo.canonical_view_bytes(frag(ws, where, v))
                    try:
                        r = scan(side, tokens, {}, fb, ws)
                    except ValueError as x:     # a rule crash is reported (v1's grid check on a second-precision token)
                        row.update(caught=None, exempt_grid_point=False, error='%s: %s' % (type(x).__name__, str(x)[:120]))
                        r = None
                    if r is not None:
                        row['caught'] = bool(r.get('brainview_hits'))
                        step = 15.0 if side == '15s' else 5.0
                        # documented exemption: a millisecond-only plant (no full journal instant present) on the side's grid
                        row['exempt_grid_point'] = bool(T is not None and not row['caught'] and r.get('brainview_grid_aligned')
                                                        and on_grid(iso(T, 3)[:23], ws, step))
                rows.append(row)
                k = '%s | %s' % (plane, form)
                b = by_form.setdefault(k, {'15s': [0, 0, 0, 0], '5s': [0, 0, 0, 0]})    # [caught, counted, exempt, error]
                if row.get('error'):
                    b[side][3] += 1
                elif row['exempt_grid_point']:
                    b[side][2] += 1
                else:
                    b[side][0] += row['caught']
                    b[side][1] += 1
        print('SENS-1 %s plants %d' % (ep, sum(1 for r in rows if r['episode'] == ep)), flush=True)
    forms = {}
    for k, b in sorted(by_form.items()):
        r15 = b['15s'][0] / b['15s'][1] if b['15s'][1] else None
        r5 = b['5s'][0] / b['5s'][1] if b['5s'][1] else None
        forms[k] = {'15s_caught': b['15s'][0], '15s_plants': b['15s'][1], '15s_exempt_grid': b['15s'][2], '15s_rate': r15,
                    '15s_rule_errors': b['15s'][3], '5s_caught': b['5s'][0], '5s_plants': b['5s'][1], '5s_exempt_grid': b['5s'][2],
                    '5s_rate': r5, '5s_rule_errors': b['5s'][3], 'v1_catches_form': bool(r15),
                    'same_rate': r15 == r5 and b['15s'][3] == b['5s'][3]}
    per_ep = {}
    for ep in meta:
        e = {}
        for side in ('15s', '5s'):
            rr = [r for r in rows if r['episode'] == ep and r['side'] == side and not r['exempt_grid_point'] and not r.get('error')]
            e[side] = {'caught': sum(r['caught'] for r in rr), 'plants': len(rr),
                       'rule_errors': sum(1 for r in rows if r['episode'] == ep and r['side'] == side and r.get('error')),
                       'exempt': sum(1 for r in rows if r['episode'] == ep and r['side'] == side and r['exempt_grid_point'])}
        per_ep[ep] = dict(e, **meta[ep])
    sens = [k for k, f in forms.items() if f['v1_catches_form']]
    res = {'control': 'SENS-1', 'criterion': 'every planted form that frozen v1 catches on the 15 s views is caught by '
                                             'DECISION-EVAL-SEQ-5S-1 on the 5 s views at the same rate (grid-point plants exempt)',
           'forms': forms, 'v1_caught_forms': sens, 'per_episode': per_ep, 'n_plants': len(rows),
           'met': len(per_ep) == 10 and bool(sens) and all(forms[k]['same_rate'] for k in sens)}
    write(out, 'SENS-1.json', res)
    write(out, 'SENS-1-rows.json', rows)
    return res


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('cmd', choices=('faithful15', 'spec1', 'sham', 'plant', 'all'))
    ap.add_argument('--g3-run', required=True)
    ap.add_argument('--pack', required=True)
    ap.add_argument('--out', required=True)
    a = ap.parse_args(argv)
    a.g3_run, a.pack = os.path.realpath(os.path.expanduser(a.g3_run)), os.path.realpath(os.path.expanduser(a.pack))
    out = os.path.realpath(os.path.expanduser(a.out))
    guard(out, out)
    os.makedirs(out, exist_ok=True)
    eps = episodes(a.pack)
    if len(eps) != 10:
        raise SystemExit('expected the ten genuine 5 s episodes, found %d' % len(eps))
    res = {}
    for c, f in (('faithful15', faithful15), ('spec1', spec1), ('sham', sham), ('plant', plant)):
        if a.cmd in (c, 'all'):
            res[c] = f(a, out)['met']
    print(json.dumps(res, sort_keys=True))
    return 0


if __name__ == '__main__':
    sys.exit(main())
