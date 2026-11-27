"""Deterministic V2 live-campaign coverage and time-capacity calculation (operator WP1-WP5 direction ec5a4996 item 5). Read-only.

  python3 -I -B ops/factory/v2/tools/campaign_capacity.py --now 2026-11-03T22:20:07Z [--now <current>] [--v1-lr LR]
      [--host-gate-hold-min 0..30] [--burned-seeds N] [--json OUT.json] [--md OUT.md]

Inputs (each carries a provenance label MEASURED / V1_REFERENCE / ESTIMATE / DECLARED):
  * episode duration: MEASURED from the V1 production campaign EVENTS (CASE_START -> CASE_FINALIZED; a V1 case is one Gate-A-like
    healthy part + one fault part, the same shape as a V2 FO-1 episode = Gate-A + E2), and the class-S wall-clock bound
    (Gate-A <= 4196 s + gap <= 1800 s + E2 <= 3599 s) as the worst case. Every EVENTS file read is recorded with its sha256, byte
    size and row counts (the files grow while V1 runs: the record pins the snapshot), and so is every duration the >= 10 min
    filter drops;
  * the per-episode host-gate hold allowance (the V1 host gate holds a case start for at most 1800 s): --host-gate-hold-min, a
    stated ESTIMATE in 0..30 added to every episode of every model; the report also gives every scenario at the full 30 min;
  * the subject list (families + compound classes) with its earliest cycle, release, authorization status and episode
    prerequisites (DECLARED from the ledger / CAMP-V2-1 r2 / reviews; nothing is dropped: every (subject, attempt) is reported,
    a NOT_REACHED one with its reason, and every subject that ends the campaign unqualified is listed);
  * the deterministic, pre-registered execution order (by cycle; inside a cycle requalifications first, then initial attempts,
    each in the fixed SUBJECTS order; never by observed outcomes);
  * the seed domains and caps of the CAMP-V2-1 r2 request (24 episodes / 24 seeds; v2-fo1 18 partitions x per_partition_limit 2
    = 36; CX1 8 partitions x 1), plus an ESTIMATE of seeds burned by claimed-then-retired preflight refusals;
  * the V1 remaining work before the freeze (ESTIMATE) and the fixed cutoff 2026-11-04T18:29:00Z (23:59 IST).
A subject that does not fit is NOT_REACHED and later (shorter) subjects are still tried in order.
Scenarios: S0 no failures; S1 every subject (not the X4 envelope proofs) fails its first attempt and is requalified once in the
next cycle (upper bound for a single repair each; a subject whose requalification is not reached ends unqualified). For each,
three duration models (V1 median, V1 max, class-S bound; each + host-gate allowance + turnover).
Prerequisites: a compound is not scheduled before its X4 envelope proofs and both members' single cases are SCHEDULED, and under
S1 not before both members' requalifications are SCHEDULED. A compound whose prerequisite is still pending moves to the next cycle
(DEFERRED); one whose prerequisite can no longer be met is NOT_REACHED (prerequisite).
"""
import argparse
import datetime
import glob
import hashlib
import json
import math
import os
import statistics
import sys

CUTOFF = '2026-11-04T18:29:00Z'
LR = os.path.expanduser('~/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1')
CAPS = {'episodes': 24, 'seeds': 24, 'cycles': 3,
        'per_episode_wallclock': 'class-S bounds only (Gate-A <= 4196 s, gap <= 1800 s, E2 <= 3599 s); no separate cap',
        'provenance': 'DECLARED: CAMP-V2-1 r2 request (reports/V2-CAMPAIGN-AUTHORIZATION-REQUEST-1-r2.md 46e40479, items 1, 3, 4), '
                      'not yet approved'}
SEED_DOMAINS = {
    'v2-fo1': {'partitions': 18, 'per_partition_limit': 2, 'capacity': 36,
               'status': 'CANDIDATE: A3 adopt after the freeze re-scan; limit 2 needs the V2-SC-1 r3 section 1 amendment ("limit 1") '
                         'and its review, plus the seeds.py ordinal review (CAMP-V2-1 r2 item 4)'},
    'CX1': {'partitions': 8, 'per_partition_limit': 1, 'capacity': 8,
            'status': 'PROPOSED [1861000000, 1869000000), limit 1 (CAMP-V2-1 r2 item 4)'}}
S_BOUND_MIN = (4196 + 1800 + 3599) / 60.0     # class-S per-episode wall-clock bound (V2-SC-1 r3)
HOST_GATE_HOLD_MAX_MIN = 30                   # V1 HOST_GATE_DEFAULTS hold 1800 s (V2-SC-1 r3 class S)
MIN_EPISODE_MIN = 10                          # < 10 min = refused/aborted starts, not a full episode
X4 = 'F06+F08 X4 envelope proofs'

# The fixed order (DECLARED before any V2 result). cycle = earliest cycle; release r1 = 2244f550623d (reviewed), r2 = WP1 release.
SUBJECTS = [
    # id, kind, earliest cycle, release, authorization, prerequisites (text), domain, episodes per attempt, requires (episodes)
    ('F06', 'family', 1, 'r1', 'A5 smoke (one case)', 'V1 freeze, install, PLAN + final contract + review', 'v2-fo1', 1, ()),
    ('F05', 'family', 1, 'r1', 'A6 one case', 'reviewed F06 smoke; small_dense world contract + review', 'v2-fo1', 1, ()),
    ('F09', 'family', 1, 'r1', 'A6 one case', 'reviewed F06 smoke; small_dense world contract + review', 'v2-fo1', 1, ()),
    ('F07', 'family', 2, 'r2', 'A6 one case + r2 install (CAMP-V2-1 r2)',
     'catalogue v2 observe-only restart (M-3 BLOCKER f6d3953e) in release r2 + release review', 'v2-fo1', 1, ()),
    ('F08', 'family', 2, 'r2', 'A6 one case + r2 install (CAMP-V2-1 r2)', 'as F07', 'v2-fo1', 1, ()),
    ('F04', 'family', 2, 'r2', 'CAMP-V2-1 r2 (scientific decision: pre-registered effect standard)',
     'WP1 lock_timeout world input; WP4 admissible world; F04 contract + review', 'v2-fo1', 1, ()),
    ('F01', 'family', 2, 'r1|r2', 'HELD: operator lift (CAMP-V2-1 item 5)', 'visibility rule adopted in V2 root; yield check', 'v2-fo1', 1, ()),
    ('F02', 'family', 2, 'r2', 'HELD: operator lift (CAMP-V2-1 item 5)', 'F02-MTA-1 rule adopted; catalogue v2 (restart family)', 'v2-fo1', 1, ()),
    ('F03', 'family', 2, 'r2', 'HELD: operator lift (CAMP-V2-1 item 5)', 'F03-C4-V2 rule adopted; catalogue v2 (restart family)', 'v2-fo1', 1, ()),
    (X4, 'compound-precondition', 2, 'r2', 'CAMP-V2-1 item 6', 'X1/X2 in r2, X3 records', 'CX1', 2, ()),
    ('F06+F08', 'compound', 2, 'r2', 'CAMP-V2-1 item 6', 'X1-X5 + compound contract review; F06 and F08 single cases', 'CX1', 1,
     (X4, 'F06', 'F08')),
    ('F05+F09', 'compound', 2, 'r2', 'CAMP-V2-1 item 6 (conditional)',
     'F05 and F09 single cases measure amplification <= 3.88 (pre-registered) or targeted load (WP1) admits', 'CX1', 1, ('F05', 'F09')),
]
FIELDS = ('id', 'kind', 'cycle', 'release', 'authorization', 'prerequisites', 'seed_domain', 'episodes', 'requires')
BY_ID = {s[0]: s for s in SUBJECTS}
ORDER = {s[0]: i for i, s in enumerate(SUBJECTS)}


def ts(s):
    return datetime.datetime.fromisoformat(s.replace('Z', '+00:00'))


def iso(t):
    return t.strftime('%Y-%m-%dT%H:%M:%SZ')


def v1_durations(lr):
    """V1 case durations from one snapshot of every EVENTS file (each hashed from the very bytes parsed)."""
    d, turn, files, dropped = [], [], [], []
    for f in sorted(glob.glob(os.path.join(lr, 'factory/campaigns/FACTORY-PV1-*/EVENTS.jsonl'))):
        with open(f, 'rb') as fh:
            raw = fh.read()
        st, last_fin = {}, None
        rec = {'path': f, 'sha256': hashlib.sha256(raw).hexdigest(), 'bytes': len(raw), 'rows': 0, 'unparsable_rows': 0,
               'case_start': 0, 'case_finalized': 0, 'durations': 0}
        for line in raw.decode('utf-8', 'replace').splitlines():
            if not line.strip():
                continue
            rec['rows'] += 1
            try:
                e = json.loads(line)
            except ValueError:
                rec['unparsable_rows'] += 1
                continue
            k, c = e.get('kind'), e.get('case')
            if k == 'CASE_START':
                rec['case_start'] += 1
                st[c] = ts(e['at'])
                if last_fin is not None:
                    turn.append((ts(e['at']) - last_fin).total_seconds() / 60)
            elif k == 'CASE_FINALIZED':
                rec['case_finalized'] += 1
                if c in st:
                    x = (ts(e['at']) - st.pop(c)).total_seconds() / 60
                    rec['durations'] += 1
                    if x >= MIN_EPISODE_MIN:
                        d.append(x)
                    else:
                        dropped.append({'campaign': os.path.basename(os.path.dirname(f)), 'case': c, 'minutes': round(x, 2)})
                    last_fin = ts(e['at'])
        files.append(rec)
    d, turn = sorted(d), sorted(turn)
    if not d:
        raise SystemExit('no V1 case durations found under %s' % lr)
    return {'n': len(d), 'median': statistics.median(d), 'max': d[-1], 'p90': d[min(len(d) - 1, int(0.9 * len(d)))],
            'turnover_n': len(turn), 'turnover_median': statistics.median(turn) if turn else None,
            'filter': 'duration >= %d min (shorter = refused/aborted starts, not a full episode)' % MIN_EPISODE_MIN,
            'dropped_by_filter': len(dropped), 'dropped': dropped,
            'input_files': files, 'input_rows': sum(r['rows'] for r in files),
            'provenance': 'MEASURED: V1 production CASE_START->CASE_FINALIZED (healthy+fault pair, same shape as FO-1 Gate-A+E2)'}


def needed_attempt(scenario, sid):
    """The attempt of subject sid that decides qualification: under S1 a subject qualifies only at its requalification."""
    return 'requalification' if scenario == 'S1' and BY_ID[sid][1] != 'compound-precondition' else 'initial'


def plan(scenario, ep_min, turnover_min, start, cutoff, eng, hold_min=0.0, burned_seeds=0):
    """Sequential single-writer schedule in the fixed order. Returns rows (time line), attempts (per subject and attempt),
    the subjects not qualified, totals and the remaining headroom."""
    t = last_end = start
    rows, eps = [], 0
    seeds = {'v2-fo1': burned_seeds, 'CX1': 0}
    status, attempts = {}, []
    pending = {1: [], 2: [], 3: []}
    for s in SUBJECTS:
        pending[s[2]].append((s, 'initial'))
    per_ep = ep_min + hold_min + turnover_min

    def final(s, att, cyc, st):
        status[(s[0], att)] = st
        attempts.append({'subject': s[0], 'attempt': att, 'cycle': cyc, 'status': st})

    for cyc in (1, 2, 3):
        items = sorted(pending[cyc], key=lambda x: (x[1] == 'initial', ORDER[x[0][0]]))
        if not items:
            continue
        if cyc > 1:
            t += datetime.timedelta(minutes=eng[cyc])
            rows.append({'cycle': cyc, 'subject': 'ENGINEERING window before cycle %d' % cyc, 'minutes': eng[cyc],
                         'start': None, 'end': iso(t), 'status': 'ENGINEERING'})
        for s, why in items:
            n = s[7]
            base = {'cycle': cyc, 'subject': s[0], 'kind': s[1], 'attempt': why, 'episodes': n, 'release': s[3],
                    'authorization': s[4], 'prerequisites': s[5], 'seed_domain': s[6]}
            unmet = [p for p in s[8] if status.get((p, needed_attempt(scenario, p))) != 'SCHEDULED'] if why == 'initial' else []
            if unmet:
                lost = [p for p in unmet if (p, needed_attempt(scenario, p)) in status]
                names = ', '.join('%s %s' % (p, needed_attempt(scenario, p)) for p in (lost or unmet))
                if lost or cyc == 3:
                    st = 'NOT_REACHED (prerequisite %s %s)' % (names, 'not scheduled' if lost else 'not scheduled by cycle 3')
                    rows.append(dict(base, minutes=0, start=None, end=None, status=st))
                    final(s, why, cyc, st)
                else:
                    rows.append(dict(base, minutes=0, start=None, end=None,
                                     status='DEFERRED to cycle %d (prerequisite %s pending)' % (cyc + 1, names)))
                    pending[cyc + 1].append((s, why))
                    continue
            else:
                dur = n * per_ep
                end = t + datetime.timedelta(minutes=dur)
                dom = SEED_DOMAINS[s[6]]
                seed_ok = seeds[s[6]] + n <= dom['partitions'] * dom['per_partition_limit'] and \
                    sum(seeds.values()) + n <= CAPS['seeds']
                if end > cutoff:
                    st = 'NOT_REACHED (cutoff)'
                elif eps + n > CAPS['episodes']:
                    st = 'NOT_REACHED (episode cap %d)' % CAPS['episodes']
                elif not seed_ok:
                    st = 'NOT_REACHED (seeds)'
                else:
                    st = 'SCHEDULED'
                rows.append(dict(base, minutes=round(dur, 1), start=iso(t), end=iso(end), status=st))
                final(s, why, cyc, st)
                if st == 'SCHEDULED':
                    t, eps, last_end = end, eps + n, end
                    seeds[s[6]] += n
            if scenario == 'S1' and why == 'initial' and s[1] != 'compound-precondition':
                if status[(s[0], why)] == 'SCHEDULED' and cyc < 3:
                    pending[cyc + 1].append((s, 'requalification'))
                elif status[(s[0], why)] == 'SCHEDULED':
                    final(s, 'requalification', None, 'NOT_REACHED (no cycle after cycle %d)' % CAPS['cycles'])
                else:
                    final(s, 'requalification', None, 'NOT_REACHED (initial attempt not scheduled)')
    not_q = []
    for s in SUBJECTS:
        att = needed_attempt(scenario, s[0])
        st = status.get((s[0], att), 'NOT_REACHED')
        if st != 'SCHEDULED':
            not_q.append({'subject': s[0], 'deciding_attempt': att, 'status': st, 'initial': status.get((s[0], 'initial'))})
    attempts.sort(key=lambda a: (ORDER[a['subject']], a['attempt'] != 'initial'))
    left_min = (cutoff - t).total_seconds() / 60
    head = {'episodes_left_under_cap': CAPS['episodes'] - eps, 'seeds_left_total': CAPS['seeds'] - sum(seeds.values()),
            'seeds_left_v2_fo1': SEED_DOMAINS['v2-fo1']['capacity'] - seeds['v2-fo1'],
            'seeds_left_CX1': SEED_DOMAINS['CX1']['capacity'] - seeds['CX1'], 'minutes_left_before_cutoff': round(left_min, 1)}
    head['extra_wp4_pairs_fit_upper_bound'] = max(0, min(head['episodes_left_under_cap'], head['seeds_left_total'],
                                                         head['seeds_left_CX1'], int(math.floor(max(left_min, 0) / per_ep))))
    return {'rows': rows, 'attempts': attempts, 'episodes': eps, 'seeds': seeds, 'finish': iso(last_end),
            'per_episode_min': round(per_ep, 2),
            'subjects_qualified': [s[0] for s in SUBJECTS if s[0] not in {x['subject'] for x in not_q}],
            'subjects_not_qualified': not_q,
            'attempts_not_scheduled': ['%s/%s: %s' % (a['subject'], a['attempt'], a['status']) for a in attempts
                                       if a['status'] != 'SCHEDULED'],
            'headroom': head}


def run(now, v1, a):
    cutoff = ts(CUTOFF)
    v1_done = ts(now) + datetime.timedelta(minutes=a.v1_remaining_cases * (v1['max'] + (v1['turnover_median'] or 0)) + a.v1_overhead_min)
    v2_start = v1_done + datetime.timedelta(minutes=a.v2_install_min)
    eng = {2: a.eng2_min, 3: a.eng3_min}
    models = {'V1_MEDIAN': v1['median'], 'V1_MAX': v1['max'], 'CLASS_S_BOUND': S_BOUND_MIN}
    out = {'now': now, 'v1_freeze_eta': iso(v1_done), 'v2_live_start_eta': iso(v2_start),
           'v2_window_min': round((cutoff - v2_start).total_seconds() / 60, 1), 'host_gate_hold_min': a.host_gate_hold_min,
           'scenarios': {}, 'host_gate_hold_sensitivity': {}}
    for sc in ('S0', 'S1'):
        for m, em in models.items():
            key = '%s/%s' % (sc, m)
            out['scenarios'][key] = plan(sc, em, a.turnover_min, v2_start, cutoff, eng, a.host_gate_hold_min, a.burned_seeds)
            if a.host_gate_hold_min != HOST_GATE_HOLD_MAX_MIN:
                p = plan(sc, em, a.turnover_min, v2_start, cutoff, eng, HOST_GATE_HOLD_MAX_MIN, a.burned_seeds)
                out['host_gate_hold_sensitivity'][key] = {
                    'host_gate_hold_min': HOST_GATE_HOLD_MAX_MIN, 'episodes': p['episodes'], 'finish': p['finish'],
                    'subjects_not_qualified': [x['subject'] for x in p['subjects_not_qualified']]}
    return out


def nq_text(x):
    """'F07: requalification NOT_REACHED (cutoff)', or the initial attempt's reason when that never ran."""
    if x['deciding_attempt'] == 'requalification' and x['initial'] != 'SCHEDULED':
        return '%s: initial %s' % (x['subject'], x['initial'])
    return '%s: %s %s' % (x['subject'], x['deciding_attempt'], x['status'])


def render_md(out):
    v1 = out['v1_durations']
    need = out['episodes_required']
    fo1, cx1 = SEED_DOMAINS['v2-fo1'], SEED_DOMAINS['CX1']
    md = ['# V2 campaign coverage and time capacity, r2 inputs (%s)' % ', '.join(r['now'] for r in out['runs']), '',
          'Tool `ops/factory/v2/tools/campaign_capacity.py` sha256 `%s`; JSON content_sha256 `%s`. Read-only. Supersedes '
          'CAMPAIGN-CAPACITY-1, whose summary hid the S1 requalification gaps (REVIEW-SEED-ORDINALS-SAFETY-POLICY-r1 M-5).' % (
              out['tool_sha256'], out['content_sha256']), '',
          '## Inputs', '',
          '- V1 measured case duration (n=%d): median %.2f min, max %.2f min, p90 %.2f min; turnover median %.1f min (n=%d). '
          'Filter %s: %d dropped%s.' % (v1['n'], v1['median'], v1['max'], v1['p90'], v1['turnover_median'] or 0, v1['turnover_n'],
                                        v1['filter'], v1['dropped_by_filter'],
                                        (' (' + ', '.join('%s %s %.2f min' % (x['campaign'], x['case'], x['minutes'])
                                                          for x in v1['dropped']) + ')') if v1['dropped'] else ''),
          '- V1 EVENTS snapshot: %d files, %d rows; the sha256, byte size and row counts of each file are in the JSON '
          '`v1_durations.input_files`.' % (len(v1['input_files']), v1['input_rows']),
          '- Class-S bound %.1f min per episode. Host-gate hold allowance %s min per episode (stated option 0..%d); the last '
          'column gives every scenario with the full %d min.' % (S_BOUND_MIN, out['estimates']['host_gate_hold_min'],
                                                                 HOST_GATE_HOLD_MAX_MIN, HOST_GATE_HOLD_MAX_MIN),
          '- Caps (%s): %d episodes, %d seeds, %d cycles.' % (CAPS['provenance'], CAPS['episodes'], CAPS['seeds'], CAPS['cycles']),
          '- Seed domains: v2-fo1 %d x %d = %d (%s); CX1 %d x %d = %d (%s). Seeds burned by retired preflight refusals (ESTIMATE): '
          '%d.' % (fo1['partitions'], fo1['per_partition_limit'], fo1['capacity'], fo1['status'], cx1['partitions'],
                   cx1['per_partition_limit'], cx1['capacity'], cx1['status'], out['estimates']['burned_seeds']),
          '- Prerequisites: F06+F08 needs the X4 proofs, F06 and F08 SCHEDULED (S1: the F06 and F08 requalifications); F05+F09 '
          'needs F05 and F09 (S1: their requalifications).',
          '- Estimates: %s.' % ', '.join('%s %s' % kv for kv in sorted(out['estimates'].items())),
          '- Episodes required: S0 %d, S1 %d.' % (need['S0'], need['S1']), '']
    for r in out['runs']:
        md += ['## Run --now %s' % r['now'], '',
               'V1 freeze ETA %s; V2 live start ETA %s; cutoff %s; V2 window %.0f min.' % (
                   r['v1_freeze_eta'], r['v2_live_start_eta'], CUTOFF, r['v2_window_min']), '',
               '| scenario | min/episode | episodes run | seeds fo1/CX1 | finish | not qualified at the end of the campaign | '
               'extra WP4 pairs (upper bound) | with %d min host-gate hold: episodes, not qualified |' % HOST_GATE_HOLD_MAX_MIN,
               '|---|---|---|---|---|---|---|---|']
        for k, p in r['scenarios'].items():
            sens = r['host_gate_hold_sensitivity'].get(k)
            md.append('| %s | %.1f | %d | %d/%d | %s | %s | %d | %s |' % (
                k, p['per_episode_min'], p['episodes'], p['seeds']['v2-fo1'], p['seeds']['CX1'], p['finish'],
                '; '.join(nq_text(x) for x in p['subjects_not_qualified']) or '-',
                p['headroom']['extra_wp4_pairs_fit_upper_bound'],
                ('%d; %s' % (sens['episodes'], ', '.join(sens['subjects_not_qualified']) or '-')) if sens else 'same'))
        for key in ('S1/V1_MEDIAN', 'S1/V1_MAX'):
            md += ['', '### Per (subject, attempt), %s' % key, '', '| subject | attempt | cycle | status |', '|---|---|---|---|']
            for x in r['scenarios'][key]['attempts']:
                md.append('| %s | %s | %s | %s |' % (x['subject'], x['attempt'], x['cycle'] or '-', x['status']))
        md += ['', '### Fixed order, S1 / V1_MAX', '', '| cycle | subject | attempt | eps | release | start | end | status |',
               '|---|---|---|---|---|---|---|---|']
        for x in r['scenarios']['S1/V1_MAX']['rows']:
            md.append('| %s | %s | %s | %s | %s | %s | %s | %s |' % (x['cycle'], x['subject'], x.get('attempt', ''), x.get('episodes', ''),
                                                                   x.get('release', ''), x.get('start') or '', x.get('end') or '',
                                                                   x['status']))
        md.append('')
    md += ['## Notes', ''] + ['- ' + n for n in out['notes']]
    return '\n'.join(md) + '\n'


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument('--now', required=True, action='append', help='repeatable: one run per instant over one V1 EVENTS snapshot')
    ap.add_argument('--v1-lr', default=LR)
    ap.add_argument('--v1-remaining-cases', type=int, default=3, help='ESTIMATE: S06 p22 + G11 C13 p60 + C12 p57')
    ap.add_argument('--v1-overhead-min', type=float, default=120,
                    help='ESTIMATE: 2 first-pair gate reviews + G11 chain + V1 freeze (integrity, catalogue, export)')
    ap.add_argument('--v2-install-min', type=float, default=40, help='ESTIMATE: A3 re-scan + kind-load + NODES-VERIFY + PLAN')
    ap.add_argument('--eng2-min', type=float, default=45,
                    help='ESTIMATE: serial part of the cycle-1 engineering window (r2 install + verify; r2 build/review overlap cycle 1)')
    ap.add_argument('--eng3-min', type=float, default=60, help='ESTIMATE: cycle-2 engineering window (root-cause repair + review)')
    ap.add_argument('--turnover-min', type=float, default=10, help='ESTIMATE: seed claim, contract freeze check, evaluation hand-off')
    ap.add_argument('--host-gate-hold-min', type=float, default=0,
                    help='ESTIMATE: per-episode host-gate hold allowance, 0..%d (V1 host gate hold <= 1800 s)' % HOST_GATE_HOLD_MAX_MIN)
    ap.add_argument('--burned-seeds', type=int, default=0,
                    help='ESTIMATE: v2-fo1 seeds claimed then retired by preflight refusals (count against capacity and the seed cap)')
    ap.add_argument('--json')
    ap.add_argument('--md')
    a = ap.parse_args(argv)
    if not 0 <= a.host_gate_hold_min <= HOST_GATE_HOLD_MAX_MIN:
        ap.error('--host-gate-hold-min must be in 0..%d' % HOST_GATE_HOLD_MAX_MIN)
    if a.burned_seeds < 0:
        ap.error('--burned-seeds must be >= 0')
    for n in a.now:
        ts(n)
    v1 = v1_durations(a.v1_lr)
    with open(os.path.abspath(__file__), 'rb') as fh:
        tool_sha = hashlib.sha256(fh.read()).hexdigest()
    need = {sc: sum(s[7] for s in SUBJECTS) + (sum(s[7] for s in SUBJECTS if s[1] != 'compound-precondition') if sc == 'S1' else 0)
            for sc in ('S0', 'S1')}
    out = {'schema': 'odys.factory.v2.campaign-capacity.v2', 'tool_sha256': tool_sha, 'cutoff': CUTOFF, 'v1_durations': v1,
           'caps': CAPS, 'seed_domains': SEED_DOMAINS, 'class_s_bound_min': S_BOUND_MIN,
           'estimates': {k: getattr(a, k) for k in ('v1_remaining_cases', 'v1_overhead_min', 'v2_install_min', 'eng2_min',
                                                     'eng3_min', 'turnover_min', 'host_gate_hold_min', 'burned_seeds')},
           'subjects': [dict(zip(FIELDS, s)) for s in SUBJECTS], 'episodes_required': need,
           'runs': [run(n, v1, a) for n in a.now],
           'notes': [
               'S1 premise: every subject fails its first attempt, so a subject qualifies only when its requalification is '
               'SCHEDULED. A subject listed as not qualified ends the campaign unqualified under that scenario; nothing is '
               'removed (operator item 5).',
               'The V1 remaining work is an ESTIMATE (%d cases x (V1 max + turnover median) + %g min overhead); a V1 case already '
               'running is counted in full.' % (a.v1_remaining_cases, a.v1_overhead_min),
               'Seed margin: a burned seed beyond `headroom.seeds_left_*` is refused by the ledger (every claim counts, retired '
               'ones too). At L = 2 the v2-fo1 claim_order is r-major, so a burned seed moves the next case on to the next '
               '(k, r), never back.',
               'Extra WP4 pairs ("inside the same caps", CAMP-V2-1 r2 item 7): the upper bound is min(episodes left, seeds left, '
               'CX1 left, whole episodes before the cutoff), one attempt each without requalification; each still needs its own '
               'contract and review.',
               'Adopting v2-fo1 at per_partition_limit 2 is a framework amendment: adopted V2-SC-1 r3 section 1 says '
               '"lr-d4-fo-p%02d, limit 1". CAMP-V2-1 r2 item 4 should name that amendment and its review, not only the code review.',
               'CAMP-V2-1 r2 ("S1 may leave F05+F09 (and possibly the X4 proofs) unreached") understates S1: see the '
               'not-qualified lists above.']}
    out['content_sha256'] = hashlib.sha256(json.dumps(out, sort_keys=True, separators=(',', ':')).encode()).hexdigest()
    txt = json.dumps(out, indent=1, sort_keys=True)
    md = render_md(out)
    if a.json:
        with open(a.json, 'w') as fh:
            fh.write(txt + '\n')
    if a.md:
        with open(a.md, 'w') as fh:
            fh.write(md)
    print(md)
    return 0


if __name__ == '__main__':
    sys.exit(main())
