"""Exporter v3 scrape freshness of one sealed episode stage (R-5 contracts C-1 / C-2, amendment 1), under a pre-registered, hashed policy.

  lr_scrape_freshness.py assess <stage_dir> [<policy id>]   the assessment as JSON (exit 0 OK, 3 any other verdict)
  lr_scrape_freshness.py stages <case_root>                 completed_stage_findings (C-2) as JSON
  lr_scrape_freshness.py policy [<policy id>]               the canonical policy record (records/<policy id>.json holds these bytes)

What is measured. export_prom_v3.py writes SCRAPE-TIMESTAMPS.json: timestamp(up{namespace}) per scrape target, queried over the stage at
the 5 s export step. A cell (grid instant t, scrape instant s) has the age t - s, the age of the data the grid shows for that target at
t. Prometheus scrapes each target every 5 s at a fixed per-target phase. So a target shows the same age at every cell (its steady
age a0, 0 <= a0 < 5 s) until a scheduled scrape is missing at its grid point. That cell then shows the previous scrape, 5 s + a0 old.
All arithmetic is in integer milliseconds, the resolution of the exported instants.

What a 5 s-step export cannot tell. A cell older than one interval proves that the scrape scheduled before that grid point was not
recorded by then. The scrape was either skipped or started more than a0 late. The export cannot tell which: a late scrape, if any, is
superseded by the next one before the next grid point. For a target whose phase sits within milliseconds of the grid (lr-d3-p10
svc-017: a0 = 1 ms), a scrape a few milliseconds late is indistinguishable from a missed one.

Policies (selected by id, each pinned by sha256):
* FRESHNESS-POLICY-V1 (the R-5 candidate; it is NOT adopted by R-5, the operator decides at installation).
  - A cell older than one scrape interval is STALE, as in R-4, with one exception: on a target whose steady age a0 is at most
    late_tolerance_ms (100 ms), ONE cell per target per stage may be at most interval + late_tolerance_ms old (LATE_TOLERATED).
    Three conditions apply: the target's next cell must be fresh again, it must be the only tolerated cell at that grid instant, and
    the target must show at least 2 cells.
  - STALE also covers:
    - a second tolerated cell on a target (LATE_REPEATED);
    - tolerated cells on 2 or more targets at one grid instant (CONCURRENT_LATE, a systemic scrape stall);
    - a cell not followed by a fresh one (STALE_NOT_RECOVERED);
    - any cell older than interval + late_tolerance_ms (STALE_CELL);
    - a missing grid step (GRID_GAP).
  - A missed scrape on any target with a0 > 100 ms (98% of measured targets) is STALE exactly as before.
  - Disclosed blind spot: one isolated missed scrape on a target whose phase is within 100 ms of the grid. It shows identically to
    benign lateness, and its data age stays bounded by 5.1 s.
* FRESHNESS-POLICY-LEGACY-R4: the R-4 rule (STALE if any age > 5 s, or no point), kept for replay only. Malformed input is UNPARSEABLE
  (R-4 raised).

Verdicts for FRESHNESS-POLICY-V1:
- MISSING: no SCRAPE-TIMESTAMPS.json, SUMMARY.json (the exporter's completion marker) or up.json; no target or point; or a target with
  fewer than 2 points.
- UNPARSEABLE, any of:
  - unreadable JSON, a non-success query, a missing 'data', or a malformed / NaN / inf / non-numeric sample;
  - a duplicate or unnamed target;
  - a negative age;
  - an eval instant off the export grid, or a duplicate or non-monotonic eval instant;
  - a step other than the policy's;
  - a target / grid set that differs from up.json's (equal in all 106 measured exports);
  - an unknown or unpinned policy.

assess() never raises. Every verdict other than OK is a HALT reason in finalize, under the prefix 'exporter v3 <stage>: ' (halt_reason,
at most 400 characters). The result carries the policy id, the policy sha256 and this tool's sha256.
"""
import collections, glob, hashlib, json, os, sys
from decimal import Decimal, InvalidOperation

_V1 = {
    'schema': 'day9.factory.freshness-policy.v1',
    'id': 'FRESHNESS-POLICY-V1',
    'rule': 'V1',
    'status': 'PROPOSED, NOT ADOPTED (R-5 candidate; an operator threshold decision at installation, presented next to the A6 D-14 '
              'alternative: keep the 5 s bound and refuse only the affected slots through P-2)',
    'applies_to': 'exporter v3 SCRAPE-TIMESTAMPS.json of every stage judged after installation; prospective only: a sealed CASE-RESULT is '
                  'write-once and is never re-finalized (lr-d3-p10 stays HALT and its P000001 verdict stays STALE)',
    'scrape_interval_ms': 5000,
    'export_step_ms': 5000,
    'late_tolerance_ms': 100,
    'tolerance_requires_steady_age_ms_at_most': 100,
    'tolerance_requires_next_cell_fresh': True,
    'max_late_tolerated_per_target_per_stage': 1,
    'max_late_tolerated_targets_per_grid_instant': 1,
    'min_points_per_target': 2,
    'bindings': {
        'scrape_config': {'path': 'build/970428482ea6/src/infra/arena-observability/configmap.yaml', 'scrape_interval': '5s', 'scrape_timeout': '4s',
                          'sha256': '585e5f2938be0abaf0d97c4211030ae57f63a579430fcdeab9d0f5e057b76d61'},
        'prometheus_deployment': {'path': 'build/970428482ea6/src/infra/arena-observability/deployment.yaml',
                                  'image': 'prom/prometheus:v2.54.1@sha256:f6639335d34a77d9d9db382b92eeb7fc00934be8eae81dbc03b31cfe90411a94',
                                  'sha256': '93f6885cef618431f42a04815d1960f386eaef7ba30c7d93673d3ae24d94f27c'},
        'exporter': {'path': 'build/970428482ea6/src/day8eng/regress/cp-prep/tools/export_prom_v3.py', 'step_s': 5,
                     'sha256': '559425075ab1a49ad63e04cd3a44863d56f904039005facdc9d5b9ab5efea377'},
        'note': 'the same three files (byte-identical) in every build tree under build/*/src'},
    'anchors': {
        'A1_measured_lateness': 'every exporter v3 SCRAPE-TIMESTAMPS.json under day9-live-roots/LOCAL-RESEARCH-V1 as of 2026-10-30 (106 exports, '
                                '2313 target series, 346253 cells; R5/a1-fresh/phaseB/survey.py, survey2.py; A6 phase-1 section B): '
                                '242 off-schedule scrape instants (6.99e-4 per scrape), every one late (never early), lateness 2..60 ms, at most '
                                '4 on one target in one stage, never on 2 targets at one grid instant outside the p00 outage; 0 negative ages, '
                                '0 grid gaps, 0 off-grid instants; target / grid set equal to up.json in 106 of 106',
        'A2_frozen_cadence': 'DQ v4 stage_evidence_dq_v4.py: GRID_CADENCE_S = 15.0 (frozen C3B1A canonical grid; a grid gap > 15.5 s rejects '
                             'the window) and COVERAGE_MAX_GAP_S = 30.0; the DAY9-ML features use 15 s windows',
        'A3_rate_windows_and_q01': 'the exporter derived series use rate()[30s] / [60s]; Q01 v2 / v3 read the real scrape instants '
                                   '(SCRAPE-TIMESTAMPS.json, last at or before), so a duplicated 5 s row does not change Q01'},
    'derivation': {
        'late_tolerance_ms': '100 ms = the largest measured lateness (A1: 60 ms) plus a 40 ms margin; 0.67% of the 15 s frozen cadence (A2), so a '
                             'tolerated cell (at most 5.1 s old) cannot move a 15 s window boundary by more than the 5 s + 0.1 s that the grid '
                             'already allows; not chosen from the p10 excess (1 ms), which any J >= 1 ms would clear',
        'steady_age_condition': 'only a target whose phase lies within the tolerance of the grid can show benign lateness as an old cell; 47 of '
                                '2313 measured targets (2.03%) have a0 <= 100 ms; on every other target any cell older than 5 s stays STALE',
        'caps': 'one per target per stage and one target per grid instant: A1 shows 6.99e-4 late scrapes per scrape and no concurrent single '
                'crossings, so a second event on one phase-aligned target, or two targets at one instant, is a systematic scrape problem',
        'not_distinguishable': 'a scrape that started more than a0 late versus a skipped scrape, on the cell that shows it'},
    'scientific_requirement': 'every exported 5 s grid cell of every scrape target shows data at most one scrape interval old; on the grid, '
                              'an older cell means that a scheduled scrape is missing. The tolerance admits only the cells that a timing '
                              'deviation inside the measured lateness distribution can produce, on the targets where the export cannot tell '
                              'such a deviation from a miss',
}
_LEGACY = {
    'schema': 'day9.factory.freshness-policy.v1',
    'id': 'FRESHNESS-POLICY-LEGACY-R4',
    'rule': 'LEGACY',
    'status': 'REPLAY ONLY: the R-4 supervisor rule (arena_factory.py f047f83a scrape_check)',
    'definition': 'STALE if no point or any age (eval instant - timestamp(up)) > 5 s; MISSING without SCRAPE-TIMESTAMPS.json; malformed input '
                  'UNPARSEABLE (R-4 raised)',
    'stale_age_gt_ms': 5000,
}
POLICIES = {p['id']: p for p in (_V1, _LEGACY)}
POLICY_SHA256 = {'FRESHNESS-POLICY-V1': '3bc1eeb3e2b9c77a2871b4d4397ef313f1f55c57bb51b0cce28f2b2da8e5b6dd', 'FRESHNESS-POLICY-LEGACY-R4': '03f465323e733ca61e5a375ecb122b26db45f31c36add7fb8b85b5c5597e73e9'}
ACTIVE_POLICY = 'FRESHNESS-POLICY-V1'   # the candidate; FRESHNESS-POLICY-LEGACY-R4 keeps the R-4 behaviour (operator decision at install)
POLICY = _V1
VERDICTS = ('OK', 'STALE', 'MISSING', 'UNPARSEABLE')
MAX_FINDINGS = 50
REASON_MAX = 400


def canonical(policy=None):
    return json.dumps(POLICY if policy is None else policy, indent=1, sort_keys=True) + '\n'


def tool_sha256():
    try:
        with open(os.path.realpath(__file__), 'rb') as f:
            return hashlib.sha256(f.read()).hexdigest()
    except OSError:
        return None


def policy_ref(pid=None):
    p = POLICIES.get(pid or ACTIVE_POLICY)
    return {'id': pid or ACTIVE_POLICY, 'sha256': hashlib.sha256(canonical(p).encode()).hexdigest() if p else None}


def _ms(x):
    """Integer milliseconds of an exported instant (a number or a decimal string); None when it is not a finite number."""
    if isinstance(x, bool):
        return None
    try:
        d = Decimal(str(x)) * 1000
    except (InvalidOperation, ValueError, TypeError):
        return None
    if not d.is_finite():
        return None
    return int(d.to_integral_value())


def _load(p):
    try:
        with open(p) as f:
            return json.load(f), None
    except (OSError, ValueError) as e:
        return None, '%s: %s' % (os.path.basename(p), (str(e) or type(e).__name__)[:120])


def _series(doc, name):
    """({target key: [(t_ms, scrape_ms or None)]}, None) of a successful matrix query result, or (None, why)."""
    if not isinstance(doc, dict) or doc.get('status') != 'success' or not isinstance(doc.get('data'), dict) \
            or not isinstance(doc['data'].get('result'), list):
        return None, '%s is not a successful query result' % name
    out = {}
    for r in doc['data']['result']:
        m = r.get('metric') if isinstance(r, dict) else None
        if not isinstance(m, dict) or not (m.get('instance') or m.get('pod')):
            return None, '%s: a series has no target identity' % name
        k = '%s|%s|%s' % (m.get('job', ''), m.get('instance', ''), m.get('pod', ''))
        if k in out:
            return None, '%s: target %s is not unique' % (name, k)
        vals = r.get('values')
        if not isinstance(vals, list):
            return None, '%s: target %s has no values list' % (name, k)
        pts = []
        for p in vals:
            if not (isinstance(p, (list, tuple)) and len(p) == 2) or _ms(p[0]) is None:
                return None, '%s: malformed sample in %s' % (name, k)
            pts.append((_ms(p[0]), _ms(p[1])))
        out[k] = pts
    return out, None


def _result(pid, verdict, findings, targets=0, points=0, max_age_ms=None, over=0, tolerated=0):
    ref = policy_ref(pid)
    res = {'verdict': verdict, 'policy': ref, 'tool_sha256': tool_sha256(), 'targets': targets, 'points': points,
           'max_age_s': round(max_age_ms / 1000.0, 3) if max_age_ms is not None else None,
           'stale_gt_5s': over, 'late_tolerated': tolerated, 'findings': findings[:MAX_FINDINGS], 'findings_total': len(findings)}
    codes = collections.Counter(f['code'] for f in findings)
    res['summary'] = ('%s, %d targets, %d points, max_age_s %s, %d older than 5 s, %d tolerated%s (%s %s)' % (
        verdict, targets, points, res['max_age_s'], over, tolerated, ''.join('; %s x%d' % (c, n) for c, n in sorted(codes.items())),
        ref['id'], (ref['sha256'] or '-')[:12]))[:REASON_MAX - 40]
    return res


def halt_reason(stage, res):
    """The finalize / C-2 halt reason of a non-OK assessment: 'exporter v3 <stage>: <summary>', at most 400 characters."""
    return ('exporter v3 %s: %s' % (stage, (res or {}).get('summary') or res))[:REASON_MAX]


def assess(stage_dir, policy_id=None):
    """The C-1 assessment of one stage directory (a pure read; it never raises). Keys: verdict (OK / STALE / MISSING / UNPARSEABLE), policy
    {id, sha256}, tool_sha256, targets, points, max_age_s and stale_gt_5s (the R-4 keys), late_tolerated, findings [{code, ...}] (the
    deciding ones first, at most MAX_FINDINGS; findings_total counts all) and a one-line summary."""
    pid = policy_id or ACTIVE_POLICY
    try:
        return _assess(stage_dir, pid)
    except Exception as e:   # never raise: an assessment that cannot be made is UNPARSEABLE (a HALT)
        return _result(pid, 'UNPARSEABLE', [{'code': 'ASSESS_ERROR', 'detail': (str(e) or type(e).__name__)[:200]}])


def _assess(stage_dir, pid):
    pol = POLICIES.get(pid)
    if pol is None or policy_ref(pid)['sha256'] != POLICY_SHA256.get(pid):
        return _result(pid, 'UNPARSEABLE', [{'code': 'POLICY_INTEGRITY', 'detail': 'policy %s is unknown or not its pinned record' % pid}])
    pe = os.path.join(stage_dir, 'prometheus-export')
    need = ('SCRAPE-TIMESTAMPS.json',) if pol['rule'] == 'LEGACY' else ('SCRAPE-TIMESTAMPS.json', 'SUMMARY.json', 'up.json')
    missing = [n for n in need if not os.path.isfile(os.path.join(pe, n))]
    if missing:
        return _result(pid, 'MISSING', [{'code': 'MISSING_FILE', 'files': missing, 'detail': 'exporter v3 failure mode (SUMMARY.json is its completion marker)'}])
    docs = {}
    for n in need:
        docs[n], err = _load(os.path.join(pe, n))
        if err:
            return _result(pid, 'UNPARSEABLE', [{'code': 'UNPARSEABLE', 'detail': err}])
    st, err = _series(docs['SCRAPE-TIMESTAMPS.json'], 'SCRAPE-TIMESTAMPS.json')
    if err:
        return _result(pid, 'UNPARSEABLE', [{'code': 'UNPARSEABLE', 'detail': err}])
    if any(s is None for v in st.values() for _, s in v):
        return _result(pid, 'UNPARSEABLE', [{'code': 'UNPARSEABLE', 'detail': 'a NaN, inf or non-numeric scrape instant'}])
    points = sum(len(v) for v in st.values())
    if pol['rule'] == 'LEGACY':
        ages = [t - s for v in st.values() for t, s in v]
        over = sum(a > pol['stale_age_gt_ms'] for a in ages)
        f = [{'code': 'STALE_CELL', 'target': k, 't': t / 1000.0, 'age_ms': t - s} for k in sorted(st) for t, s in st[k] if t - s > pol['stale_age_gt_ms']]
        return _result(pid, 'OK' if ages and not over else 'STALE', f if ages else [{'code': 'EMPTY'}], len(st), points,
                       max(ages) if ages else None, over)
    summ = docs['SUMMARY.json'] if isinstance(docs['SUMMARY.json'], dict) else {}
    if _ms(summ.get('step_s')) != pol['export_step_ms'] or _ms(summ.get('start')) is None:
        return _result(pid, 'UNPARSEABLE', [{'code': 'STEP_MISMATCH', 'detail': 'SUMMARY.json step_s %r / start %r is not a %d ms grid'
                                             % (summ.get('step_s'), summ.get('start'), pol['export_step_ms'])}])
    up, err = _series(docs['up.json'], 'up.json')
    if err:
        return _result(pid, 'UNPARSEABLE', [{'code': 'UNPARSEABLE', 'detail': err}])
    if {k: [t for t, _ in v] for k, v in st.items()} != {k: [t for t, _ in v] for k, v in up.items()}:
        return _result(pid, 'UNPARSEABLE', [{'code': 'UP_MISMATCH', 'detail': 'SCRAPE-TIMESTAMPS.json targets / grid instants differ from up.json',
                                             'only_in_scrape_timestamps': sorted(set(st) - set(up))[:10], 'only_in_up': sorted(set(up) - set(st))[:10]}], len(st), points)
    if not st or not points:
        return _result(pid, 'MISSING', [{'code': 'EMPTY', 'detail': 'no scrape target or no point in SCRAPE-TIMESTAMPS.json'}], len(st), points)
    I, step, tol = pol['scrape_interval_ms'], pol['export_step_ms'], pol['late_tolerance_ms']
    a0_max, cap, conc = pol['tolerance_requires_steady_age_ms_at_most'], pol['max_late_tolerated_per_target_per_stage'], pol['max_late_tolerated_targets_per_grid_instant']
    t0 = _ms(summ['start'])
    findings, bad, over, max_age, tol_at = [], set(), 0, None, collections.defaultdict(list)
    for k in sorted(st):
        cells = [(t, t - s) for t, s in st[k]]
        if len(cells) < pol['min_points_per_target']:
            findings.append({'code': 'SHORT_SERIES', 'target': k, 'points': len(cells)})
            bad.add('MISSING')
        grid_ok = True
        for t, _ in cells:
            if (t - t0) % step:
                findings.append({'code': 'OFF_GRID', 'target': k, 't': t / 1000.0})
                bad.add('UNPARSEABLE')
                grid_ok = False
                break
        for (a, _), (b, _) in zip(cells, cells[1:]):
            if b <= a:
                findings.append({'code': 'NON_MONOTONIC', 'target': k, 't': b / 1000.0})
                bad.add('UNPARSEABLE')
                grid_ok = False
            elif b - a != step:
                findings.append({'code': 'GRID_GAP', 'target': k, 't': a / 1000.0, 'delta_ms': b - a})
                bad.add('STALE')
        neg = [(t, age) for t, age in cells if age < 0]
        if neg:
            findings.append({'code': 'NEGATIVE_AGE', 'target': k, 't': neg[0][0] / 1000.0, 'age_ms': neg[0][1]})
            bad.add('UNPARSEABLE')
        if neg or not grid_ok:
            continue
        cnt = collections.Counter(age for _, age in cells if age <= I)
        a0 = min(cnt, key=lambda x: (-cnt[x], x)) if cnt else None   # the steady (modal) age; ties: the smaller
        n_tol = 0
        for i, (t, age) in enumerate(cells):
            max_age = age if max_age is None else max(max_age, age)
            if age <= I:
                continue
            over += 1
            recovered = i + 1 < len(cells) and cells[i + 1][1] <= I   # isolated: the target's next cell is fresh again
            if age <= I + tol and a0 is not None and a0 <= a0_max and recovered and n_tol < cap:
                n_tol += 1
                tol_at[t].append(len(findings))
                findings.append({'code': 'LATE_TOLERATED', 'target': k, 't': t / 1000.0, 'age_ms': age, 'steady_age_ms': a0})
                continue
            why = ('STALE_CELL' if age > I + tol or a0 is None or a0 > a0_max else 'STALE_NOT_RECOVERED' if not recovered else 'LATE_REPEATED')
            findings.append({'code': why, 'target': k, 't': t / 1000.0, 'age_ms': age, 'steady_age_ms': a0})
            bad.add('STALE')
    for t, idx in tol_at.items():
        if len(idx) > conc:   # a systemic scrape stall: tolerated on no target
            for i in idx:
                findings[i]['code'] = 'CONCURRENT_LATE'
            bad.add('STALE')
    tolerated = sum(1 for f in findings if f['code'] == 'LATE_TOLERATED')
    verdict = next((v for v in ('UNPARSEABLE', 'MISSING', 'STALE') if v in bad), 'OK')
    findings.sort(key=lambda f: f['code'] == 'LATE_TOLERATED')   # the deciding findings first (a truncated list never hides a cause)
    return _result(pid, verdict, findings, len(st), points, max_age, over, tolerated)


def _sha(p):
    with open(p, 'rb') as f:
        return hashlib.sha256(f.read()).hexdigest()


def _sums_verify(d):
    """True iff d/SHA256SUMS exists, lists at least one file and every listed file re-hashes."""
    p = os.path.join(d, 'SHA256SUMS')
    if not os.path.isfile(p):
        return False
    n = 0
    for line in open(p):
        if not line.strip():
            continue
        want, name = line.rstrip('\n').split('  ', 1)
        f = os.path.join(d, name)
        if not os.path.isfile(f) or _sha(f) != want:
            return False
        n += 1
    return n > 0


def _ledger(case_root):
    out = []
    for lp in sorted(glob.glob(os.path.join(case_root, 'ledger', '*.jsonl'))):
        with open(lp) as f:
            for line in f:
                if line.endswith('\n') and line.strip():   # a partial last line being written is ignored
                    out.append(json.loads(line))
    return out


def stage_sealed(case_root, stage, ledger=None):
    """(True, why) when the stage's export is complete and sealed (amendment 1): its seal record is in the runtime ledger and names the
    stage's SHA256SUMS sha256 (STAGE_SEALED manifest_sha256 for an episode stage PNNNNNN; GATE_A_VERDICT seal_sha256 for its gate-a
    stage), that SHA256SUMS verifies, and prometheus-export/SUMMARY.json (the exporter's completion marker) exists."""
    d = os.path.join(case_root, 'episodes', stage)
    parts = stage.split('/')
    if not (len(parts[0]) == 7 and parts[0][0] == 'P' and parts[0][1:].isdigit()) or len(parts) > 2:
        return False, 'not a stage name'
    seq = int(parts[0][1:])
    kind, field = (('STAGE_SEALED', 'manifest_sha256') if len(parts) == 1 else ('GATE_A_VERDICT', 'seal_sha256'))
    if not os.path.isfile(os.path.join(d, 'SHA256SUMS')) or not os.path.isfile(os.path.join(d, 'prometheus-export', 'SUMMARY.json')):
        return False, 'SHA256SUMS or SUMMARY.json absent'
    want = _sha(os.path.join(d, 'SHA256SUMS'))
    led = _ledger(case_root) if ledger is None else ledger
    if not any(e.get('kind') == kind and e.get('sequence') == seq and (e.get('record') or {}).get(field) == want for e in led):
        return False, 'no %s ledger record for the stage SHA256SUMS' % kind
    if not _sums_verify(d):
        return False, 'SHA256SUMS does not verify'
    return True, ''


def completed_stage_findings(case_root, policy_id=None):
    """Contract C-2 (amendment 1): [(stage, reason)] for every stage of the case whose export is complete and sealed (stage_sealed) and whose
    assessment is not OK; reason == halt_reason(stage, assess(stage)), the string finalize records for the same bytes. A pure read
    (nothing written or executed). An incomplete or unsealed stage is not evaluated; an unreadable ledger evaluates nothing.
    A4 stops the case unit on a non-empty result (STAGE_EVIDENCE_STOP), before the fault is injected.
    Disclosure, measured on 40 two-slot roots (R5/a1-fresh/phaseB/c2timing.out): slot 2 is selected, consuming its seed, 5-10 ms after
    slot 1's UPLOAD_VERIFIED, i.e. 6.45-25.4 s after slot 1's export. At lr-d3-p10 the E1 seal was at 16:14:02.90Z and the slot 2
    SLOT_SELECTED at 16:14:09.88Z. With a 30 s supervisor poll and no Go pause point, the next seed is normally consumed; the early
    stop saves the fault injection and about 22 min, not the seed."""
    try:
        led = _ledger(case_root)
    except (OSError, ValueError):
        return []
    out = []
    for d in sorted(glob.glob(os.path.join(case_root, 'episodes', 'P[0-9]*')) + glob.glob(os.path.join(case_root, 'episodes', 'P[0-9]*', 'gate-a'))):
        stage = os.path.relpath(d, os.path.join(case_root, 'episodes'))
        try:
            ok, _ = stage_sealed(case_root, stage, led)
        except (OSError, ValueError):
            ok = False
        if ok:
            r = assess(d, policy_id)
            if r['verdict'] != 'OK':
                out.append((stage, halt_reason(stage, r)))
    order = lambda s: (s[0].split('/')[0], 0 if '/' in s[0] else 1)   # P000002/gate-a before P000002
    return sorted(out, key=order)


def main(a):
    if len(a) in (2, 3) and a[0] == 'assess':
        r = assess(a[1], a[2] if len(a) == 3 else None)
        print(json.dumps(r, indent=1, sort_keys=True))
        return 0 if r['verdict'] == 'OK' else 3
    if len(a) == 2 and a[0] == 'stages':
        print(json.dumps(completed_stage_findings(a[1]), indent=1))
        return 0
    if len(a) in (1, 2) and a[0] == 'policy' and (len(a) == 1 or a[1] in POLICIES):
        sys.stdout.write(canonical(POLICIES[a[1] if len(a) == 2 else ACTIVE_POLICY]))
        return 0
    print(__doc__)
    return 2


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
