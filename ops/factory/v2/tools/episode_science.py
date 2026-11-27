"""Episode science records: two separate questions per recorded Factory episode, composed from EXISTING verdict fields only.

  Q1  "Did the experiment work?"           episode validity   VALID / INVALID / INDETERMINATE  (+ reason codes)
  Q2  "Can the episode be used scientifically?"  science use   ADMIT / REFUSE                   (+ reason codes)

Nothing is recomputed and no threshold is introduced. Every criterion reads a field some existing tool already sealed or
derived, and names it in `source`:
  - the sealed lifecycle record            (store .../lifecycle/EPISODE.json: verdict, episode_result, cleanup, evidence,
                                            admission_gate; EVENTS.jsonl RUN_START instant)
  - the dataset provider snapshot record   (tools/dataset_provider.py: verification, quality.telemetry_quality, features.windows,
                                            admission.structural, qualify.verdict + criteria, training_eligibility, partition)
  - the post-seal Brain-evaluation record  (DECISION-EVAL-SEQ-2 / SEQUENCE-EVALUATION: blinding, evaluation_mode, data_state,
                                            side_channel; LEAK-VERDICT-V2 POST-SEAL-LEAKAGE.v2 status)
  - an optional prospective registration   (schema below; checked, never written by this tool)

Rules (project rules K, L): a criterion is PASS only on positive recorded evidence; an explicit negative is FAIL; absent,
unknown or conflicting evidence is MISSING. Q1 = INVALID on any FAIL, else INDETERMINATE on any MISSING, else VALID.
Q2 = ADMIT only when Q1 is VALID and EVERY Q2 criterion is PASS; anything else is REFUSE. A historical episode with no
pre-launch registration can never be ADMIT, so nothing recorded before a registration exists is promoted.

Prospective registration (PROPOSED shape, odys.factory.v2.prospective-registration.v1; mirrors QUALIFY-PROSPECTIVE-PATH.md
section 2.1 and the unadopted QUALIFY protocol draft sections 4.2 / 14). No such record exists in the lab today:
  {schema, registration_id, scenario, seed_range: [lo, hi], randomization_commitment: <64 hex>,
   preregistration_sha256: <64 hex>, preregistration_sealed_at: <UTC ISO>,
   witness: {kind: PUSHED_TAG | SECOND_PARTY_RECEIPT, ref, at: <UTC ISO>},
   adoption: {decided_by, decided_at: <UTC ISO>}}         adoption is a human act; no agent writes one.

  python3 -I -B ops/factory/v2/tools/episode_science.py --snapshot <dataset-provider snapshot-*> \
      --post-seal-root <dir> [--post-seal-root <dir> ...] [--registrations <dir>] --out <dir outside the store>

Reads the store and the snapshot read-only; writes EPISODE-SCIENCE-RECORDS.jsonl and EPISODE-SCIENCE-SUMMARY.md to --out.
"""
import argparse
import collections
import datetime
import glob
import hashlib
import json
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2 import common  # noqa: E402

SCHEMA = common.schema('episode-science')
REG_SCHEMA = common.schema('prospective-registration')
P, F, M = 'PASS', 'FAIL', 'MISSING'
HEX64 = re.compile(r'^[0-9a-f]{64}$')
POST_SEAL_NAMES = ('DECISION-EVAL-SEQ-2.json', 'SEQUENCE-EVALUATION.json', 'POST-SEAL-LEAKAGE.v2.json')


def _c(cid, status, reason, source, value):
    return {'id': cid, 'status': status, 'reason': None if status == P else reason, 'source': source, 'value': value}


def _crit(qualify, cid):
    for c in (qualify or {}).get('criteria') or []:
        if c.get('id') == cid:
            return c.get('status')
    return None


def _ts(s):
    """UTC 'YYYY-MM-DDTHH:MM:SS[.fraction]Z' -> epoch seconds (fraction truncated to microseconds); anything else -> None."""
    m = re.match(r'^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d+))?Z$', s) if isinstance(s, str) else None
    if not m:
        return None
    try:
        t = datetime.datetime.strptime(m.group(1), '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc).timestamp()
    except ValueError:
        return None
    return t + (int((m.group(2) or '0')[:6].ljust(6, '0')) / 1e6)


# ---------------------------------------------------------------- Q1: did the experiment work?
def q1(lc, pr):
    """lc = the sealed lifecycle EPISODE.json; pr = the dataset-provider record for the same episode (or None)."""
    v, er_ = lc.get('verdict') or {}, lc.get('episode_result') or {}
    pr = pr or {}
    ver, q = pr.get('verification') or {}, pr.get('quality') or {}
    c = []
    res, xv = er_.get('result'), v.get('execution_validity')
    if res == 'VALID_EPISODE' and xv == 'VALID':
        c.append(_c('execution_validity', P, None, 'lifecycle episode_result.result + verdict.execution_validity', [res, xv]))
    elif res == 'INCONCLUSIVE_EPISODE' or res is None:
        c.append(_c('execution_validity', M, 'EXECUTION_%s' % (res or 'UNRECORDED'), 'lifecycle episode_result.result', [res, xv]))
    else:
        c.append(_c('execution_validity', F, 'EXECUTION_%s' % res, 'lifecycle episode_result.result', [res, xv]))

    ag, bs = (lc.get('admission_gate') or {}).get('status'), v.get('barrier_states')
    # baseline: the lifecycle verdict, or (older lifecycles recorded UNKNOWN) the provider's re-derivation from the sealed
    # manifest (qualify_readiness.assess checks.baseline_window = arena_episode.executor_evidence baseline MEASURED)
    bl = v.get('baseline')
    rb = (((pr.get('readiness') or {}).get('checks')) or {}).get('baseline_window')
    bok = bl == 'MEASURED' or (bl in (None, 'UNKNOWN') and rb is True)
    wsrc = 'lifecycle admission_gate + verdict.baseline (or provider readiness.checks.baseline_window) + verdict.barrier_states'
    if ag not in (None, 'ADMISSIBLE'):
        c.append(_c('world_started', F, 'WORLD_NOT_ADMITTED_%s' % ag, 'lifecycle admission_gate.status', ag))
    elif ag == 'ADMISSIBLE' and bok and isinstance(bs, list) and 'READY' in bs:
        c.append(_c('world_started', P, None, wsrc, [ag, bl, rb, bs]))
    elif isinstance(bs, list) and bs and 'READY' not in bs:
        c.append(_c('world_started', F, 'WORLD_BARRIER_NEVER_READY', 'lifecycle verdict.barrier_states', bs))
    else:
        c.append(_c('world_started', M, 'WORLD_START_UNVERIFIED', wsrc, [ag, bl, rb, bs]))

    inj, fa = v.get('injection'), _crit(pr.get('qualify'), 'fault_application')
    acts = [f.get('actuation') for f in ((((pr.get('labels') or {}).get('evaluator_outcome')) or {}).get('faults') or [])]
    fsrc = 'lifecycle verdict.injection + provider qualify.fault_application + labels.evaluator_outcome actuation'
    if inj == 'NOT_INJECTED' or any(a is not None and a != 'APPLIED' for a in acts):
        c.append(_c('fault_applied', F, 'FAULT_NOT_APPLIED', fsrc, [inj, fa, acts]))
    elif inj == 'INJECTED' and fa == P:
        c.append(_c('fault_applied', P, None, fsrc, [inj, fa, acts]))
    else:
        c.append(_c('fault_applied', M, 'FAULT_APPLICATION_UNCONFIRMED', fsrc, [inj, fa, acts]))

    fm = er_.get('fault_manifestation')
    c.append(_c('fault_effect', P if fm == 'OBSERVED' else F if fm == 'NOT_OBSERVED' else M,
                'FAULT_EFFECT_NOT_OBSERVED' if fm == 'NOT_OBSERVED' else 'FAULT_EFFECT_%s' % (fm or 'UNRECORDED'),
                'lifecycle episode_result.fault_manifestation (FACTORY observation, not QUALIFY manifestation)', fm))

    tq, miss, tel = q.get('telemetry_quality'), v.get('missing'), ver.get('telemetry_sealed')
    ok_t = tq in ('CLEAN', 'TOLERABLE_INTERRUPTION') and miss == [] and bool(tel)
    c.append(_c('telemetry_available', P if ok_t else M,
                'TELEMETRY_%s' % (tq or 'UNASSESSED') if tq not in ('CLEAN', 'TOLERABLE_INTERRUPTION') else
                'TELEMETRY_EVIDENCE_MISSING' if miss else 'TELEMETRY_UNSEALED',
                'provider quality.telemetry_quality + verification.telemetry_sealed + lifecycle verdict.missing',
                {'telemetry_quality': tq, 'lifecycle_missing': miss, 'sealed_captures': len(tel or [])}))

    wins = (pr.get('features') or {}).get('windows') if pr.get('features') else None
    if wins is None:
        c.append(_c('observation_window', M, 'OBSERVATION_WINDOWS_UNAVAILABLE', 'provider features.windows', None))
    else:
        gone = [w for w in ('healthy', 'fault', 'recovery') if wins.get(w) is None]
        c.append(_c('observation_window', M if gone else P, 'WINDOW_%s_MISSING' % '_'.join(g.upper() for g in gone),
                    'provider features.windows (episode_features)', {w: wins.get(w) for w in ('healthy', 'fault', 'recovery')}))

    rm, rc = v.get('fault_removed'), v.get('recovery')
    if rm is False:
        c.append(_c('recovery_classified', F, 'FAULT_NOT_REMOVED', 'lifecycle verdict.fault_removed', [rm, rc]))
    elif rm is True and rc in ('RECOVERED', 'NOT_RECOVERED'):
        c.append(_c('recovery_classified', P, None, 'lifecycle verdict.fault_removed + verdict.recovery', [rm, rc]))
    else:
        c.append(_c('recovery_classified', M, 'RECOVERY_%s' % (rc or 'UNRECORDED'), 'lifecycle verdict.recovery', [rm, rc]))

    cs = (lc.get('cleanup') or {}).get('status')
    ccode = str(cs) if str(cs).startswith('CLEANUP') else 'CLEANUP_%s' % (cs or 'UNRECORDED')
    ss = (((lc.get('evidence') or {}).get('sealed')) or {}).get('status')
    sok, aok, apr, aeok = ver.get('seal_ok'), ver.get('archive_ok'), ver.get('archive_present'), ver.get('archive_entries_ok')
    val = {'cleanup': cs, 'lifecycle_seal': ss, 'seal_ok': sok, 'archive_present': apr, 'archive_ok': aok, 'archive_entries_ok': aeok}
    src = 'lifecycle cleanup.status + evidence.sealed.status + provider verification (seal / archive re-hash)'
    if cs not in (None, 'CLEAN') and 'UNKNOWN' not in str(cs):
        c.append(_c('cleanup_and_sealing', F, ccode, src, val))
    elif sok is False or (apr and aok is False) or aeok is False:
        c.append(_c('cleanup_and_sealing', F, 'SEAL_MISMATCH', src, val))
    elif cs == 'CLEAN' and ss == 'OK' and sok is True and apr is True and aok is True and aeok is True:
        c.append(_c('cleanup_and_sealing', P, None, src, val))
    else:
        c.append(_c('cleanup_and_sealing', M, ccode if cs != 'CLEAN' else 'ARCHIVE_ABSENT' if not apr
                    else 'SEALING_UNVERIFIED', src, val))

    fails = [x['reason'] for x in c if x['status'] == F]
    miss_ = [x['reason'] for x in c if x['status'] == M]
    verdict = 'INVALID' if fails else 'INDETERMINATE' if miss_ else 'VALID'
    assert verdict != 'VALID' or all(x['status'] == P for x in c)
    return {'verdict': verdict, 'reasons': fails + miss_, 'criteria': c}


# ---------------------------------------------------------------- post-seal Brain-evaluation records
def post_seal_index(roots):
    """{episode_id: {'seq': [(path, doc)], 'leak': [(path, doc)]}} over the given read-only roots."""
    idx = collections.defaultdict(lambda: {'seq': [], 'leak': []})
    for root in roots:
        for name in POST_SEAL_NAMES:
            for p in sorted(glob.glob(os.path.join(root, '**', name), recursive=True)):
                try:
                    d = common.read_json(p)
                except (OSError, ValueError):
                    continue
                e = d.get('episode_id')
                if not isinstance(e, str):
                    continue
                idx[e]['leak' if name.startswith('POST-SEAL') else 'seq'].append((p, d))
    return dict(idx)


def post_seal_view(entry):
    """Reduce the records of one episode to the fields Q2 consumes. SEQ-2 is preferred (highest rule_set, then path); the
    leakage verdicts of every record must agree, else the leakage field is CONFLICTING (never resolved toward PASS)."""
    if not entry:
        return None
    seqs = sorted(entry['seq'], key=lambda x: (x[1].get('evaluator_version') == 'DECISION-EVAL-SEQ-2', str(x[1].get('rule_set')), x[0]))
    p, s = seqs[-1] if seqs else (None, {})
    sc = s.get('side_channel')
    leaks = {(d.get('leakage') or {}).get('status') for _, d in entry['seq'] if d.get('leakage')} | \
        {d.get('status') for _, d in entry['leak']}
    leaks.discard(None)
    return {'evaluator_record': p, 'evaluator_record_sha256': common.sha256_file(p) if p else None,
            'evaluator_version': s.get('evaluator_version') or s.get('schema'), 'rule_set': s.get('rule_set'),
            'blinding': s.get('blinding'), 'blinding_reasons': s.get('blinding_reasons'),
            'evaluation_mode': s.get('evaluation_mode'), 'data_state': s.get('data_state'),
            'side_channel': sc.get('status') if isinstance(sc, dict) else sc,
            'leakage': leaks.pop() if len(leaks) == 1 else ('CONFLICTING' if leaks else None),
            'records': sorted(x[0] for x in entry['seq'] + entry['leak'])}


# ---------------------------------------------------------------- prospective registration
def load_registrations(d):
    out = []
    for p in sorted(glob.glob(os.path.join(d, '*.json'))) if d else []:
        try:
            r = common.read_json(p)
        except (OSError, ValueError):
            continue
        if isinstance(r, dict) and r.get('schema') == REG_SCHEMA:
            out.append((p, r))
    return out


def registration_check(regs, scenario, seed, start_at):
    """(status, reason, value) for the best matching registration; PASS needs every field and a pre-launch, witnessed seal."""
    cands = [(p, r) for p, r in regs if r.get('scenario') == scenario]
    if not cands:
        return M, 'PROSPECTIVE_REGISTRATION_MISSING', None
    t0 = _ts(start_at)
    probs_all = []
    for p, r in cands:
        probs = []
        sr = r.get('seed_range')
        def _int(x):
            return isinstance(x, int) and not isinstance(x, bool)
        if not (isinstance(sr, list) and len(sr) == 2 and all(_int(b) for b in sr) and _int(seed) and sr[0] <= seed <= sr[1]):
            probs.append('SEED_NOT_IN_REGISTERED_RANGE')
        if not HEX64.match(str(r.get('randomization_commitment'))):
            probs.append('RANDOMIZATION_COMMITMENT_MISSING')
        if not HEX64.match(str(r.get('preregistration_sha256'))):
            probs.append('PREREGISTRATION_DIGEST_MISSING')
        w, a = r.get('witness') or {}, r.get('adoption') or {}
        if w.get('kind') not in ('PUSHED_TAG', 'SECOND_PARTY_RECEIPT') or not w.get('ref'):
            probs.append('PREREGISTRATION_NOT_WITNESSED')
        if not a.get('decided_by') or _ts(a.get('decided_at')) is None:
            probs.append('REGISTRATION_NOT_ADOPTED')
        sealed, wat = _ts(r.get('preregistration_sealed_at')), _ts(w.get('at'))
        if t0 is None:
            probs.append('EPISODE_START_UNRECORDED')
        elif sealed is None or wat is None or not (sealed < t0 and wat < t0):
            probs.append('REGISTRATION_NOT_BEFORE_LAUNCH')
        if not probs:
            return P, None, {'registration': p, 'registration_id': r.get('registration_id'), 'content_sha256': common.sha256_obj(r)}
        probs_all.append({'registration': p, 'problems': probs})
    return F, 'REGISTRATION_INVALID:' + ','.join(sorted({x for pa in probs_all for x in pa['problems']})), probs_all


# ---------------------------------------------------------------- Q2: can the episode be used scientifically?
def q2(q1res, pr, ps, reg):
    """pr = provider record; ps = post_seal_view(...) or None; reg = registration_check(...) tuple."""
    pr = pr or {}
    qv = pr.get('qualify') or {}
    cr = lambda cid: _crit(qv, cid)  # noqa: E731
    c = [_c('q1_valid', P if q1res['verdict'] == 'VALID' else F, 'Q1_%s' % q1res['verdict'], 'Q1 verdict', q1res['verdict'])]

    sc, ca = (ps or {}).get('side_channel'), cr('causal_attribution')
    if sc == 'PRESENT':
        c.append(_c('causal_timing', F, 'TIMING_SIDE_CHANNEL_PRESENT', 'post-seal side_channel.status', [sc, ca]))
    elif ca == F:
        c.append(_c('causal_timing', F, 'CAUSAL_ATTRIBUTION_FAIL', 'provider qualify.causal_attribution', [sc, ca]))
    elif sc == 'ABSENT' and ca == P:
        c.append(_c('causal_timing', P, None, 'post-seal side_channel + provider qualify.causal_attribution', [sc, ca]))
    else:
        c.append(_c('causal_timing', M, 'CAUSAL_TIMING_UNVERIFIED' if sc is None else 'CAUSAL_ATTRIBUTION_%s' % ca,
                    'post-seal side_channel + provider qualify.causal_attribution', [sc, ca]))

    st, tc = (pr.get('admission') or {}).get('structural'), cr('telemetry_completeness')
    c.append(_c('feature_completeness', P if st == 'ADMITTED' and tc == P else F if st == 'REJECTED' or tc == F else M,
                'FEATURES_%s' % (st or 'UNASSESSED') if st != 'ADMITTED' else 'TELEMETRY_COMPLETENESS_%s' % tc,
                'provider admission.structural + qualify.telemetry_completeness', [st, tc]))

    lk = (ps or {}).get('leakage')
    c.append(_c('data_leakage', P if lk == 'PASS' else F if lk in ('FAIL', 'LEAK') else M,
                'LEAKAGE_HIT' if lk in ('FAIL', 'LEAK') else 'LEAKAGE_%s' % (lk or 'UNVERIFIED'),
                'post-seal LEAK-VERDICT-V2 status', lk))

    ga, hr = cr('gate_a_departure'), cr('healthy_reference_validity')
    c.append(_c('healthy_control', P if ga == P and hr == P else F if F in (ga, hr) else M, 'HEALTHY_CONTROL_UNAVAILABLE',
                'provider qualify.gate_a_departure + healthy_reference_validity', [ga, hr]))

    rp_ = cr('reproducibility')
    if reg[0] == P and rp_ == P:
        c.append(_c('randomization_independence', P, None, 'registration seed range + commitment, provider reproducibility', [reg[0], rp_]))
    else:
        c.append(_c('randomization_independence', F if reg[0] == F or rp_ == F else M,
                    'RANDOMIZATION_NOT_REGISTERED' if reg[0] != P else 'REPRODUCIBILITY_%s' % rp_,
                    'registration seed range + commitment, provider reproducibility', [reg[0], rp_]))

    pv = cr('provenance')
    c.append(_c('dataset_provenance', P if pv == P else F if pv == F else M, 'PROVENANCE_%s' % pv, 'provider qualify.provenance', pv))

    si = cr('split_independence')
    c.append(_c('train_test_separation', P if si == P and pr.get('partition') else F if si == F else M,
                'SPLIT_%s' % ('LEAK' if si == F else 'NOT_ASSIGNED'), 'provider qualify.split_independence + partition',
                [si, pr.get('partition')]))

    bl, md, ds = (ps or {}).get('blinding'), (ps or {}).get('evaluation_mode'), (ps or {}).get('data_state')
    if bl is None:
        c.append(_c('blinding', M, 'BLINDING_UNRECORDED', 'post-seal blinding / evaluation_mode', [bl, md, ds]))
    elif bl == 'BLIND_CANDIDATE' and md == 'PROSPECTIVE' and ds == 'LIVE':
        c.append(_c('blinding', P, None, 'post-seal blinding / evaluation_mode / data_state', [bl, md, ds]))
    else:
        why = [x for x, bad in (('NON_BLIND', bl != 'BLIND_CANDIDATE'), ('RETROSPECTIVE', md != 'PROSPECTIVE'),
                                ('DATA_STATE_%s' % ds, ds != 'LIVE')) if bad]
        c.append(_c('blinding', F, 'BLINDING_' + '_'.join(why), 'post-seal blinding / evaluation_mode / data_state', [bl, md, ds]))

    v, te = qv.get('verdict'), pr.get('training_eligibility')
    c.append(_c('qualification_protocol', P if v == 'QUALIFIED' and te == 'ELIGIBLE' else F if v == 'REJECTED' else M,
                'QUALIFY_%s' % (v or 'UNASSESSED') if v != 'QUALIFIED' else 'TRAINING_%s' % te,
                'provider qualify.verdict + training_eligibility',
                {'qualify': v, 'training_eligibility': te, 'missing_requirements': qv.get('missing_requirements')}))

    c.append(_c('prospective_registration', reg[0], reg[1], 'prospective registration (pre-launch, witnessed, adopted)', reg[2]))

    reasons = [x['reason'] for x in c if x['status'] != P]
    verdict = 'REFUSE' if reasons else 'ADMIT'
    assert verdict != 'ADMIT' or (q1res['verdict'] == 'VALID' and v == 'QUALIFIED' and reg[0] == P and bl == 'BLIND_CANDIDATE')
    return {'verdict': verdict, 'reasons': reasons, 'criteria': c}


# ---------------------------------------------------------------- driver
def _start_at(lc_path):
    ev = os.path.join(os.path.dirname(lc_path), 'EVENTS.jsonl')
    try:
        with open(ev) as f:
            first = json.loads(f.readline())
        return first.get('at') if first.get('kind') == 'RUN_START' else None
    except (OSError, ValueError):
        return None


def load_snapshot(snap):
    """Provider records whose bytes re-hash to the snapshot SHA256SUMS; a mismatching record is refused, not used."""
    sums = {}
    with open(os.path.join(snap, 'SHA256SUMS')) as f:
        for line in f:
            h, rel = line.rstrip('\n').split('  ', 1)
            sums[rel] = h
    out = {}
    for rel, h in sums.items():
        if rel.startswith('records/'):
            p = os.path.join(snap, rel)
            if common.sha256_file(p) != h:
                raise SystemExit('refused: %s does not re-hash to the snapshot SHA256SUMS' % rel)
            r = common.read_json(p)
            out[r['lifecycle']] = (r, rel, h)
    man = common.read_json(os.path.join(snap, 'MANIFEST.json'))
    return out, {'path': snap, 'content_sha256': man.get('content_sha256'), 'code': man.get('code'), 'governance': man.get('governance')}


def record(lc_path, store, pr_entry, ps_index, regs):
    lc = common.read_json(lc_path)
    pr, prel, psha = pr_entry if pr_entry else (None, None, None)
    v = lc.get('verdict') or {}
    idn = (pr or {}).get('identity') or {}
    eid = next((x for x in (v.get('episode_id'), idn.get('episode_id')) if re.match(r'^ep-[0-9a-f]{20}$', str(x))), None)
    scen = ((pr or {}).get('labels') or {}).get('scenario') or '+'.join(sorted({s.get('family') for s in lc.get('steps') or []
                                                                                 if s.get('family')}))
    start = _start_at(lc_path)
    r1 = q1(lc, pr)
    ps = post_seal_view(ps_index.get(eid)) if eid else None
    r2 = q2(r1, pr, ps, registration_check(regs, scen, lc.get('seed'), start))
    rel = (idn.get('release') or {})
    rec = {'schema': SCHEMA, 'episode_id': eid, 'scenario': scen, 'run': os.path.relpath(lc_path, store).split(os.sep)[1],
           'lifecycle': os.path.relpath(lc_path, store), 'lifecycle_sha256': common.sha256_file(lc_path),
           'run_start_at': start, 'execution_mode': lc.get('execution_mode'),
           'release': {'release_id': rel.get('release_id'), 'revision': rel.get('revision')},
           'provenance': {'seed': lc.get('seed'), 'world_bundle_sha256': idn.get('world_bundle_sha256'),
                          'cluster_uid': (lc.get('environment') or {}).get('cluster_uid') or idn.get('cluster_uid'),
                          'spec_sha256': lc.get('spec_sha256'), 'source_revision': idn.get('source_revision'),
                          'truth_seal': (idn.get('seals') or {}).get('truth_seal'),
                          'provider_record': prel, 'provider_record_sha256': psha},
           'post_seal': ps, 'q1': r1, 'q2': r2,
           'training_use': 'NONE' if r2['verdict'] != 'ADMIT' else 'ADMISSIBLE_RECORD_ONLY (no dataset is written by this tool)'}
    return common.stamp(rec)


def run(store, snap, roots, regdir):
    store = os.path.abspath(store)
    prov, snapinfo = load_snapshot(snap)
    idx = post_seal_index(roots)
    regs = load_registrations(regdir)
    lcs = sorted(glob.glob(os.path.join(store, 'factory', '*', 'campaign', 'episodes', '*', '*', 'lifecycle', 'EPISODE.json')) +
                 glob.glob(os.path.join(store, 'runs', '*-lifecycle', 'EPISODE.json')))
    recs = [record(p, store, prov.get(os.path.relpath(p, store)), idx, regs) for p in lcs]
    unmatched = sorted(set(prov) - {r['lifecycle'] for r in recs})
    return recs, {'snapshot': snapinfo, 'post_seal_roots': roots, 'registrations_dir': regdir, 'registrations': len(regs),
                  'provider_records_without_lifecycle': unmatched}


def summary_md(recs, meta):
    q1c = collections.Counter(r['q1']['verdict'] for r in recs)
    q2c = collections.Counter(r['q2']['verdict'] for r in recs)
    rc = collections.Counter(x for r in recs for x in r['q2']['reasons'])
    lines = ['# Episode science records', '',
             '%d episodes. Q1: %s. Q2: %s.' % (len(recs), dict(sorted(q1c.items())), dict(sorted(q2c.items()))), '',
             'Snapshot `%s` (content %s); post-seal roots %s; registrations %d.' % (
                 meta['snapshot']['path'], (meta['snapshot']['content_sha256'] or '')[:12], meta['post_seal_roots'], meta['registrations']),
             '', 'Q2 refusal reasons (count of episodes): ' + ', '.join('%s %d' % kv for kv in sorted(rc.items())), '',
             '| run | episode | scenario | release | Q1 | Q1 reasons | Q2 | Q2 reasons |', '|---|---|---|---|---|---|---|---|']
    for r in recs:
        lines.append('| %s | %s | %s | %s | %s | %s | %s | %s |' % (
            r['run'], r['episode_id'], r['scenario'], r['release']['release_id'] or '-', r['q1']['verdict'],
            ', '.join(r['q1']['reasons']) or '-', r['q2']['verdict'],
            ', '.join(x for x in r['q2']['reasons'] if x != 'Q1_%s' % r['q1']['verdict']) or '-'))
    return '\n'.join(lines) + '\n'


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('--store', default=os.path.expanduser('~/factory-store'))
    ap.add_argument('--snapshot', required=True, help='a dataset_provider snapshot-* directory')
    ap.add_argument('--post-seal-root', action='append', default=[])
    ap.add_argument('--registrations', default=None)
    ap.add_argument('--out', required=True)
    a = ap.parse_args(argv)
    st, out = os.path.realpath(a.store), os.path.realpath(a.out)
    if out == st or out.startswith(st + os.sep):
        raise SystemExit('refused: --out must not lie inside the store (the store is read-only input)')
    recs, meta = run(a.store, a.snapshot, a.post_seal_root, a.registrations)
    os.makedirs(out, exist_ok=True)
    body = ''.join(json.dumps(r, sort_keys=True) + '\n' for r in recs)
    with open(os.path.join(out, 'EPISODE-SCIENCE-RECORDS.jsonl'), 'x') as f:
        f.write(body)
    meta['records_sha256'] = hashlib.sha256(body.encode()).hexdigest()
    with open(os.path.join(out, 'EPISODE-SCIENCE-META.json'), 'x') as f:
        json.dump(meta, f, indent=1, sort_keys=True, default=str)
    md = summary_md(recs, meta)
    with open(os.path.join(out, 'EPISODE-SCIENCE-SUMMARY.md'), 'x') as f:
        f.write(md)
    print(md)
    assert not any(r['q2']['verdict'] == 'ADMIT' for r in recs) or meta['registrations'], 'ADMIT without any registration'
    return 0


if __name__ == '__main__':
    sys.exit(main())
