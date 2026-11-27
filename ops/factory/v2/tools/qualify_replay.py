"""Replay the sealed Factory episodes through the QUALIFY telemetry classifier and transfer test (READ-ONLY; writes only --out).

For every recorded episode (tools/evidence_regression.episodes) it reuses tools/qualify_readiness.assess for the execution /
provenance / seal checks, reads the episode's own sealed telemetry captures (every file must be listed in the state SHA256SUMS
and match its sum; bounded reads), classifies telemetry quality per window (telemetry_quality: never interpolated), measures the
same-world healthy baseline noise (qualify_transfer.noise), runs the transfer test against the shipped calibration registry
(empty: NO_CALIBRATION) and emits the separated axes. Nothing can become ELIGIBLE: no QUALIFY contract is frozen and adopted, and
every episode ran under FACTORY_LAB release assurance (release_proof: FACTORY_LAB never satisfies QUALIFY).

  python3 -I -B ops/factory/v2/tools/qualify_replay.py [--store ~/factory-store] --out AXES.jsonl
"""
import argparse
import base64
import collections
import errno
import glob
import hashlib
import json
import os
import re
import stat
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2 import acceptance, common, compound, qualify_transfer as qt, science_policy as sp, telemetry_quality as tq  # noqa: E402
from v2.tools import evidence_regression as er, qualify_readiness as qr  # noqa: E402

MAX_BYTES = 64 << 20
OK = ('2', '3')
EVENT_EFFECTS = ('F-POD-CRASH',)   # judged from pod events (target_pod_replaced), not from sampled series


def _sums(st):
    out = {}
    p = os.path.join(st, 'SHA256SUMS')
    if not os.path.isfile(p):
        return out
    with open(p) as f:
        for line in f:
            h, _, rel = line.strip().partition('  ')
            if rel:
                out[rel] = h
    return out


def sealed_telemetry(st):
    """[(rel, doc)] of the sealed telemetry captures whose bytes match SHA256SUMS; (rel, None) for an unsealed or mismatching one."""
    sums, out = _sums(st), []
    for p in sorted(glob.glob(os.path.join(st, 'run', 'telemetry', 'episodes', '*.json'))):
        rel = os.path.relpath(p, st)
        if os.path.getsize(p) > MAX_BYTES or rel not in sums:
            out.append((rel, None))
            continue
        with open(p, 'rb') as f:
            raw = f.read(MAX_BYTES + 1)
        out.append((rel, json.loads(raw) if hashlib.sha256(raw).hexdigest() == sums[rel] else None))
    return out


def _ts(x):
    try:
        return compound.ts(x)
    except (TypeError, ValueError):
        return None


def series_of(docs, name, keep=lambda lab: True):
    """{label key: [(t, v)]} merged over the captures (baseline + final), duplicates by timestamp dropped."""
    by = collections.defaultdict(dict)
    for d in docs:
        for s in d.get('series') or []:
            lab = s.get('labels') or {}
            if lab.get('__name__') != name or not keep(lab):
                continue
            k = tuple(sorted((a, b) for a, b in lab.items() if a != '__name__'))
            for x in s.get('samples') or []:
                try:
                    by[k][float(x['timestamp'])] = float(x['value'])
                except (KeyError, TypeError, ValueError):
                    continue
    return {k: sorted(v.items()) for k, v in by.items()}


def baseline_segment(http, window, step, eid):
    """The same-world healthy baseline as a derive evidence segment (per-step namespace request / error increases on the capture grid;
    a window without both edge samples is skipped, never filled)."""
    a, b = window
    grid = sorted({t for s in http.values() for t, _ in s if a - 1e-6 <= t <= b + 1e-6})
    req, err = [], []
    for t0, t1 in zip(grid, grid[1:]):
        r = e = 0.0
        for k, s in http.items():
            d = dict(s)
            if t0 in d and t1 in d:
                inc = d[t1] - d[t0] if d[t1] >= d[t0] else d[t1]
                r += inc
                if not str(dict(k).get('status', '')).startswith(OK):
                    e += inc
        req.append(int(round(r)))
        err.append(int(round(e)))
    gaps = [y - x for x, y in zip(grid, grid[1:])]
    return {'evidence_id': eid, 'phase': 'baseline', 'step_s': step, 'start': a, 'end': b, 'namespace': {'requests': req, 'errors': err},
            'scrape': {'gaps_s': gaps}}


def prov_of(d):
    return d.get('provenance') or {}


def world_features(st, episode_id, prov, step):
    """The episode world's REAL structural features from its sealed materialized world (generator output): regime, services, sync /
    async call edges, datastore kinds, queue providers, deployment profile, release identity. Missing pieces stay missing (the
    transfer test then refuses INVALID_INPUT); nothing is assumed."""
    sums = _sums(st)
    out = {'world_id': episode_id, 'step_s': step, 'runtime_image_digest': prov.get('runtime_image_digest'),
           'generator_sha': prov.get('generator_sha')}
    for rel, h in sorted(sums.items()):
        if not rel.startswith('run/world-artifacts/worlds/'):
            continue
        p = os.path.join(st, rel)
        if os.path.getsize(p) > MAX_BYTES:
            continue
        with open(p, 'rb') as f:
            raw = f.read(MAX_BYTES + 1)
        if hashlib.sha256(raw).hexdigest() != h:
            continue
        w = json.loads(raw)
        files = w.get('WorldFiles') or {}
        cfg = [base64.b64decode(v).decode('utf-8', 'replace') for k, v in sorted(files.items()) if re.match(r'^configs/svc-\d+\.yaml$', k)]
        n = len(cfg)
        sync = sum(len(re.findall(r'^\s+kind: sync\s*$', c, re.M)) for c in cfg)
        asy = sum(len(re.findall(r'^\s+kind: async[a-z_]*\s*$', c, re.M)) for c in cfg)
        kinds = sorted({k for c in cfg for k in re.findall(r'^\s{8}kind: (redis|postgres|minio)\s*$', c, re.M)})
        mq = set()
        for k in files:
            m = re.match(r'^manifests/infra/mq-([a-z]+)-', k)
            if m:
                mq.add({'rabbit': 'rabbitmq'}.get(m.group(1), m.group(1)))
        mq = sorted(mq)
        gi = w.get('GenerationInput') or {}
        dp = w.get('DeploymentProfile') or {}
        out.update({'regime': gi.get('regime'), 'services': n, 'sync_edges': sync, 'async_edges': asy,
                    'fanout': sync / float(n) if n else None, 'amplification': 1 + sync / float(n) if n else None,
                    'providers': sorted(set(kinds + mq)), 'host_profile': dp.get('name'),
                    'traffic_engine': dp.get('traffic_image'), 'world_bundle_sha256': w.get('WorldBundleSHA256'),
                    'load_profile': gi.get('load_profile')})
        break
    return out


def replay(lc, rd, registry, policy):
    base = qr.assess(lc, rd)
    rec = common.read_json(lc)
    st = os.path.join(rd, 'state')
    ds = sorted(glob.glob(os.path.join(st, 'run', 'dataset', 'ep-*.json')))
    d = common.read_json(ds[0]) if ds else {}
    caps = sealed_telemetry(st) if os.path.isdir(st) else []
    docs = [x for _, x in caps if x is not None]
    ph = d.get('phases') or {}
    win = {}
    bl = ph.get('baseline') or {}
    if _ts(bl.get('start')) is not None and _ts(bl.get('end')) is not None:
        win['baseline'] = [_ts(bl['start']), _ts(bl['end'])]
    for i, f in enumerate(ph.get('faults') or []):
        for w in ('effect', 'recovery'):
            x = f.get(w) or {}
            if _ts(x.get('start')) is not None and _ts(x.get('end')) is not None:
                win['%s.%d' % (w, i)] = [_ts(x['start']), _ts(x['end'])]
                if w == 'effect' and f.get('fault_id') in EVENT_EFFECTS:
                    win['%s.%d' % (w, i)] = {'window': win['%s.%d' % (w, i)], 'judged_by': 'event'}
    http = series_of(docs, 'http_requests_total')
    up = series_of(docs, 'up')
    qd = series_of(docs, 'queue_depth')
    grid = sorted({t for s in http.values() for t, _ in s})
    step = sorted(y - x for x, y in zip(grid, grid[1:]))[len(grid) // 2 - 1] if len(grid) > 2 else 15.0
    bgaps = [y - x for x, y in zip(grid, grid[1:]) if 'baseline' in win and win['baseline'][0] <= x <= win['baseline'][1]]
    lens = [w[1] - w[0] for w in win.values() if isinstance(w, list) and w[1] > w[0]]
    tol = tq.gap_tolerance(bgaps, step, min(lens) if lens else step, sp.DESIGN['telemetry_alpha'])
    sig = {'namespace.http_requests_total': {'series': list(http.values()), 'kind': 'counter', 'required': True},
           'namespace.up': {'series': list(up.values()), 'kind': 'gauge', 'required': True}}
    fams = {s.get('family') for s in rec.get('steps') or []}
    if fams & {'F07', 'F08'}:
        sig['queue.queue_depth'] = {'series': list(qd.values()), 'kind': 'gauge', 'required': True}
    tel_status, rows = tq.classify_telemetry(sig, win, tol) if win else ('MISSING', [{'reasons': ['no dated phase windows']}])
    if any(x is None for _, x in caps):
        tel_status = tq._worst(tel_status, 'UNCERTAIN')
        rows.append({'reasons': ['a telemetry capture is unsealed or does not match SHA256SUMS: not read'], 'status': 'UNCERTAIN'})
    noise = None
    if 'baseline' in win and http:
        seg = baseline_segment(http, win['baseline'], step, '%s.baseline' % base['identities']['episode_id'])
        try:
            M = qt.measure([seg], 0.05)
            noise = {'windows': len(seg['namespace']['requests']), 'seconds': len(seg['namespace']['requests']) * step,
                     'namespace': qt.noise(M, 'namespace', 0.05)}
        except Exception as e:   # noqa: BLE001 - a measurement failure is recorded, never upgraded
            noise = {'error': '%s: %s' % (type(e).__name__, e)}
        bev = [seg]
    else:
        bev = []
    ends = [w[1] if isinstance(w, list) else w['window'][1] for w in win.values()]
    horizon = (max(ends) - win['baseline'][1]) if 'baseline' in win and ends else None
    fresh = {'features': world_features(st, base['identities']['episode_id'], prov_of(d), step), 'baseline_evidence': bev,
             'signals': ['namespace/ratio'], 'judged_lengths_s': [900.0], 'family': base['identities']['scenario'],
             'horizon_s': horizon, 'registered_baseline_s': (win['baseline'][1] - win['baseline'][0]) if 'baseline' in win else None}
    tr = qt.transfer_decision(registry, fresh, policy, {'baseline_s': [30.0, 3600.0]}, common.utcnow())
    prov = d.get('provenance') or {}
    rev = prov.get('source_revision') or ''
    ra = release_assurance(rev)
    sums = _sums(st)
    sources = {rel: sums[rel] for rel, doc in caps if doc is not None and rel in sums}
    # every input is a sealed record (review 2 M5): the lifecycle / run dir, the stamped telemetry record over sealed captures;
    # no evaluator record, contract, release GO or transfer exists for these episodes, so none is passed
    ep = {'lifecycle': lc, 'run_dir': rd, 'telemetry': tq.telemetry_record(base['identities']['episode_id'], tel_status, rows, sources),
          'transfer': None, 'evaluation': None, 'contract': None, 'release': None}
    out = tq.classify_episode(ep)
    out = dict(out, baseline_noise=noise, telemetry_tolerance=tol, readiness_reasons=base['reasons'], release_store_label=ra,
               transfer_decision=tr.get('decision'), baseline_segment=bev[0] if bev else None)
    return out


# ---------------------------------------------------------------- G3: offline gate_a_departure over sealed evidence (SHADOW)
GATE_SCHEMA = common.schema('gate-a-departure-offline')
GATE_PHASES = ('healthy_episode', 'baseline', 'pre_injection')   # derive.PRE_INJECTION_PHASES that carry measured namespace counts


def _gate_v4():
    from v2.evaluator import v4   # read-only use of the evaluator's own section 4 / 5 functions (never re-implemented here)
    return v4


def gate_a_departure_offline(gate_a, judged, policy, statistic='lograte', k_guard=1, pinned_line=None):
    """Offline, non-authoritative evaluation of the D-STAT-2 episode-vs-Gate-A guard (gate_a_departure.v1, I10 1.7) over sealed
    evidence. gate_a: the Gate-A reference, a list of SEPARATE same-world healthy-control segments (baseline_segment shape:
    evidence_id, phase, start, end, step_s, namespace {requests, errors} per base window); judged: the judged episode's own
    pre-injection segment (same shape). The reference is recomputed with the evaluator's section 5 (v4.gate_verify) and S(W) with
    its section 4 statistic on the judged window's k base windows; D = (S - reference) / se against z_crit.

    pinned_line: the frozen contract's gate_a_departure.v1 tolerance_ref of this guard. When given, its statistic, length, step and
    z_crit govern and its pinned reference / se must agree with the recomputation (v4.gate_verify_problems); without it the shadow
    uses `statistic` at the judged window length with z_{1 - alpha_G / (2 k_guard)} and cannot PASS.

    status: PASS (|D| <= z_crit) | DEPARTURE (a measured departure: INCONCLUSIVE, never REJECT) | INFEASIBLE (D-STAT-6) |
    INSUFFICIENT_EVIDENCE. Every non-PASS names all its missing requirements. PASS needs the evaluator gate enabled
    (v4.GATE_A_DEPARTURE_ENABLED, a human step after the statistical re-review), an ADOPTED science policy and a pinned line that
    the recomputation confirms; otherwise a computed in-bounds result stays INSUFFICIENT_EVIDENCE with shadow_status PASS."""
    v4 = _gate_v4()
    missing, notes = [], []
    pp = sp.params(policy)
    judged = judged or None
    ref = list(gate_a or [])
    out = {'schema': GATE_SCHEMA, 'spec': v4.GATE_LINE_TAG, 'authoritative': False, 'mode': 'SHADOW', 'statistic': statistic,
           'evaluator_gate_enabled': bool(v4.GATE_A_DEPARTURE_ENABLED), 'policy_status': policy.get('status'),
           'on_departure': 'INCONCLUSIVE', 'gate_a_segments': [s.get('evidence_id') for s in ref],
           'judged': (judged or {}).get('evidence_id'), 'pinned': None, 'shadow': None, 'shadow_status': None}

    def done(status):
        # a computed result (PASS or a measured DEPARTURE) is authoritative only with nothing else missing: the gate enabled, the
        # policy ADOPTED, the guard pinned and confirmed, the evidence complete; otherwise it stays INSUFFICIENT_EVIDENCE
        others = [m for m in missing if not m.startswith('GUARD_DEPARTURE')]
        out['status'] = 'INSUFFICIENT_EVIDENCE' if status in ('PASS', 'DEPARTURE') and others else status
        out['missing_requirements'] = missing
        out['notes'] = notes
        return out
    # ---- governance (human steps)
    if not out['evaluator_gate_enabled']:
        missing.append('evaluator gate_a_departure is disabled (evaluator/v4.py GATE_A_DEPARTURE_ENABLED False) pending the '
                       'statistical re-review: enabling it is a human step')
    if policy.get('status') != 'ADOPTED':
        missing.append('science policy %s is %s, not ADOPTED' % (policy.get('policy_id'), policy.get('status')))
    g = None
    if pinned_line is None:
        missing.append('no frozen QUALIFY contract line pins this guard (gate_a_departure.v1: statistic, length_s, z_crit, '
                       'reference, se); the shadow uses statistic %s at the judged window length' % statistic)
    else:
        g, why = v4.parse_gate_line(pinned_line)
        if g is None:
            missing.append('the pinned guard line is not a valid %s line: %s' % (v4.GATE_LINE_TAG, why))
        else:
            statistic = g['statistic']
            out['pinned'] = {k: g[k] for k in ('statistic', 'window', 'length_s', 'step_s', 'base_windows', 'reference', 'se', 'z_crit')}
            out['statistic'] = statistic
    if statistic not in v4.GATE_STATISTICS:
        missing.append('statistic %r is not one of %s' % (statistic, v4.GATE_STATISTICS))
        return done('INSUFFICIENT_EVIDENCE')
    kmax = min(pp.get('KURTOSIS_MAX'), v4.GATE_KURTOSIS_MAX)
    if pp.get('KURTOSIS_MAX') != v4.GATE_KURTOSIS_MAX:
        notes.append('KURTOSIS_MAX mismatch: science_policy %s vs evaluator spec %s; the stricter (%s) is applied' % (
            pp.get('KURTOSIS_MAX'), v4.GATE_KURTOSIS_MAX, kmax))
    # ---- the Gate-A reference (always assessed, so every verdict names its coverage requirement)
    js, je = (_ts(judged.get('start')), _ts(judged.get('end'))) if judged else (None, None)
    for s in ref:
        tag = s.get('evidence_id')
        if judged and tag == judged.get('evidence_id'):
            missing.append('Gate-A segment %s is the judged segment itself (the reference must be separate sessions)' % tag)
        a, b = _ts(s.get('start')), _ts(s.get('end'))
        if a is None or b is None:
            missing.append('Gate-A segment %s is undated' % tag)
        elif js is not None and je is not None:
            if a < je and js < b:
                missing.append('Gate-A segment %s overlaps the judged window (not independent of it)' % tag)
            elif b > js:
                missing.append('Gate-A segment %s ends after the judged window starts (the reference must precede it)' % tag)
            if js - a > pp['MAX_GATE_A_AGE_S']:
                missing.append('Gate-A segment %s is older than MAX_GATE_A_AGE_S %s s at the judged start' % (tag, pp['MAX_GATE_A_AGE_S']))
        if s.get('phase') not in GATE_PHASES:
            missing.append('Gate-A segment %s phase %r is not pre-injection / healthy' % (tag, s.get('phase')))
    cov = acceptance.gate_a_coverage(ref, pp)
    out['coverage'] = cov
    if not cov['meets']:
        missing.append('D-STAT-4: the Gate-A reference has %d same-world healthy-control segment(s) spanning %.0f s (min gap %s s); '
                       'required >= %s segments spanning >= %s s, >= %s s apart' % (
                           cov['segments'], cov['span_s'], cov['min_gap_s'], cov['required']['segments'], cov['required']['span_s'],
                           cov['required']['gap_s']))
    # ---- the judged window
    if not judged or not (judged.get('namespace') or {}).get('requests'):
        missing.append('the judged episode has no measured pre-injection segment (namespace request counts)')
        return done('INSUFFICIENT_EVIDENCE')
    if judged.get('phase') not in GATE_PHASES:
        missing.append('judged segment phase %r is not pre-injection %s (D-STAT-2: guards judge pre-injection windows only)' % (
            judged.get('phase'), GATE_PHASES))
    if js is None or je is None:
        missing.append('the judged segment is undated')
    step = float(judged.get('step_s') or 0)
    k = len(judged['namespace']['requests'])
    T = g['length_s'] if g else k * step
    if not (step > 0) or abs(T - k * step) > 1e-6 or (g and abs(step - g['step_s']) > 1e-9):
        missing.append('the judged window is %d base windows x %g s, not the guard length %g s (step %s)' % (
            k, step, T, g['step_s'] if g else step))
        return done('INSUFFICIENT_EVIDENCE')
    if not ref:
        return done('INSUFFICIENT_EVIDENCE')
    gv = {'statistic': statistic, 'step_s': step, 'length_s': T, 'q': g['q'] if g else pp['q'], 'k': k}
    got, why = v4.gate_verify(gv, {'segments': ref})
    if got is None:
        missing.append('section 5 reference not computable from the Gate-A segments: %s' % why)
        return done('INSUFFICIENT_EVIDENCE')
    a = pp['guard_alpha'] / max(1, int(k_guard))
    zc = g['z_crit'] if g else v4._z(1 - a / 2)
    segs, why = v4._gate_segments({'segments': [judged]}, statistic, step)
    S = v4._placement_stat(segs[0], statistic, 0, k, gv['q']) if segs else None
    out['shadow'] = dict({x: got[x] for x in v4.GATE_VERIFY_KEYS + ('kappa',)}, S=S, alpha=None if g else a, z_crit=zc,
                         k_guard=None if g else int(k_guard), length_s=T, step_s=step, base_windows=k, kurtosis_max_applied=kmax)
    if got['kappa'] > kmax:
        missing.append('D-STAT-6: kappa %.4g > KURTOSIS_MAX %g: the guard is INFEASIBLE on this reference' % (got['kappa'], kmax))
        return done('INFEASIBLE')
    if g:
        bad = [x for x in v4.gate_verify_problems(g, got) if not x.startswith('D-STAT-6')]
        if bad:
            missing.append('the pinned guard line disagrees with its Gate-A recomputation: %s' % '; '.join(bad))
    if S is None:
        missing.append('S(W) undefined on the judged window: %s' % (why or 'no request'))
        return done('INSUFFICIENT_EVIDENCE')
    D = (S - got['reference']) / got['se']
    out['shadow']['D'] = D
    out['shadow_status'] = 'PASS' if abs(D) <= zc else 'DEPARTURE'
    if out['shadow_status'] == 'DEPARTURE':
        missing.append('GUARD_DEPARTURE: |D| = %.4f > z_crit %.4f (S %.6g, reference %.6g, se %.6g): the Gate-A representativeness '
                       'assumption is not shown; INCONCLUSIVE, never REJECT' % (abs(D), zc, S, got['reference'], got['se']))
        return done('DEPARTURE')
    return done('PASS')


_RA = {}
_GO_WARNED = set()
GO_MAX_BYTES = 1 << 20


def _go_rebuild_revision(path):
    """(source_revision, problem) of one approved/GO-*.json, never raising. problem is None for every record that is a regular
    file holding the shape the previous code could read; the revision is then exactly the value it compared.

    The record itself must be a regular file: a symlink at its last path component is NOT followed (the rule of
    release_proof._regular), so a link can never import a GO from elsewhere. The file is opened once, checked on the open
    descriptor and read with a bound, so what is checked is what is parsed. (The approved/ directory may itself be reached
    through a link, as in the scoped store view of the episode-science step; only the record's own name is constrained.)"""
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except OSError as e:
        return None, ('a symlink: not followed' if e.errno == errno.ELOOP else '%s: %s' % (type(e).__name__, e.strerror))
    try:                                       # checked on the descriptor before any read: a directory or a FIFO opens too
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            return None, 'not a regular file'
        raw = b''
        while len(raw) <= GO_MAX_BYTES:
            chunk = os.read(fd, GO_MAX_BYTES + 1 - len(raw))
            if not chunk:
                break
            raw += chunk
    except OSError as e:
        return None, '%s: %s' % (type(e).__name__, e.strerror)
    finally:
        os.close(fd)
    if len(raw) > GO_MAX_BYTES:
        return None, 'larger than %d bytes' % GO_MAX_BYTES
    try:
        g = json.loads(raw.decode('utf-8'))
    except (ValueError, RecursionError) as e:
        return None, '%s: %s' % (type(e).__name__, str(e)[:160])
    if not isinstance(g, dict):
        return None, 'top level is %s, not an object' % type(g).__name__
    d = g.get('decisions') or {}
    if not isinstance(d, dict):
        return None, 'decisions is %s, not an object' % type(d).__name__
    ir = d.get('independent_rebuild') or {}
    if not isinstance(ir, dict):
        return None, 'decisions.independent_rebuild is %s, not an object' % type(ir).__name__
    return ir.get('source_revision'), None


def release_assurance_detail(rev, store=None):
    """{'label': INDEPENDENT_REBUILD | FACTORY_LAB | UNKNOWN, 'go_records_unreadable': [{'record': file name, 'problem': text}]}.
    FACTORY_LAB when the store holds a single-operator lab authorization for the revision, INDEPENDENT_REBUILD only for a human
    GO with a second-party rebuild (none exists in the lab store), else UNKNOWN.

    D2: one malformed, superseded approved/GO-*.json used to raise here and abort dataset_provider, leaving Q1/Q2 MISSING for
    every episode. The rule is unchanged for every store whose GO records are readable. An unreadable GO record is evidence of
    nothing: it is named, warned about once per file, and can never give INDEPENDENT_REBUILD, so the label is the same as or
    lower than a readable copy of that record would give (fail closed)."""
    store = store or _RA.get('store')
    out = {'label': 'UNKNOWN', 'go_records_unreadable': []}
    if not rev or not store:
        return out
    independent = False
    for p in sorted(glob.glob(os.path.join(store, 'approved', 'GO-*.json'))):
        got, problem = _go_rebuild_revision(p)
        if problem is not None:
            out['go_records_unreadable'].append({'record': os.path.basename(p), 'problem': problem})
            if p not in _GO_WARNED:
                _GO_WARNED.add(p)
                try:      # the warning is a courtesy: a full or closed stderr must not turn it back into the D2 crash
                    print('WARNING release_assurance: unreadable GO record %s (%s): ignored; it cannot raise the assurance label'
                          % (os.path.basename(p), problem), file=sys.stderr)
                except (OSError, ValueError):
                    pass
        elif got == rev:
            independent = True
    if independent:
        out['label'] = 'INDEPENDENT_REBUILD'
    elif glob.glob(os.path.join(store, 'approved', 'LAB-RELEASE-%s*.json' % rev[:12])):
        out['label'] = 'FACTORY_LAB'
    return out


def release_assurance(rev, store=None):
    """The label of release_assurance_detail (signature and values unchanged)."""
    return release_assurance_detail(rev, store)['label']


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument('--store', default=os.path.expanduser('~/factory-store'))
    ap.add_argument('--registry', default=qt.REGISTRY_PATH)
    ap.add_argument('--out', required=True)
    a = ap.parse_args(argv)
    _RA['store'] = a.store
    reg = qt.load_registry(a.registry)
    pol = sp.default_policy()
    rows = [replay(lc, rd, reg, pol) for lc, rd in er.episodes(a.store)]
    with open(a.out, 'x') as f:
        for r in rows:
            f.write(json.dumps(r, sort_keys=True, default=str) + '\n')
    c = collections.Counter((r['outcome_class'], r['axes']['telemetry_quality']) for r in rows)
    print('%d episodes; ELIGIBLE %d; outcome x telemetry: %s' % (len(rows), sum(r['axes']['training_eligibility'] == 'ELIGIBLE' for r in rows),
                                                                dict(sorted(c.items()))))
    for r in rows:
        n = r.get('baseline_noise') or {}
        ns = n.get('namespace') or {}
        print('%-24s %-14s %-30s tel=%-22s stat=%-13s transfer=%-15s baseline=%s windows tau_hi=%s' % (
            r['episode_id'], r['axes']['execution_validity'], r['outcome_class'], r['axes']['telemetry_quality'],
            r['axes']['statistical_acceptance'], r['transfer_decision'], n.get('windows'),
            round((ns.get('tau') or {}).get('hi', float('nan')), 2) if ns.get('tau') else None))
    g = tq.generalization(rows)
    print('generalization: %s (eligible %d, worlds %d)' % (g['level'], g['eligible_episodes'], g['distinct_worlds']))
    assert not any(r['axes']['training_eligibility'] == 'ELIGIBLE' for r in rows), 'nothing may be ELIGIBLE without a QUALIFY contract'
    return 0


if __name__ == '__main__':
    sys.exit(main())
