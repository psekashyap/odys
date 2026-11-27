"""Telemetry-quality classification and the separated QUALIFY outcome axes (odys.factory.v2.qualify-axes.v1), offline, stdlib only.

One episode is judged on independent axes (project rules K, L; P5); none is derived from another and none upgrades missing evidence:

  execution_validity        VALID | INVALID                      (the lifecycle episode result)
  fault_manifestation       MANIFESTED | NOT_MANIFESTED | UNDETERMINED
                            NOT_MANIFESTED (an actual fault failure) only from a measured, adequately powered FAIL of the effect
                            criterion on clean or tolerably interrupted telemetry; the FACTORY phase observation is descriptive only
  recovery_cleanup          {recovery, cleanup, status OK | FAILED | UNDETERMINED}
  telemetry_quality         CLEAN | TOLERABLE_INTERRUPTION | UNCERTAIN | MISSING | BROKEN_CRITICAL
  statistical_acceptance    ACCEPTED | REJECTED | INSUFFICIENT | NOT_EVALUATED (no frozen, adopted QUALIFY contract)
  dataset_integrity         INTACT | BROKEN | UNVERIFIED          (seal, archive, provenance)
  training_eligibility      ELIGIBLE | NOT_ELIGIBLE (+ every reason)
  generalization_strength   per episode always SINGLE_EPISODE; generalization() over a set of records reports worlds / strata
                            counts and Wilson intervals, never a population claim from one episode or one world

and one outcome_class (the precedence of the causes, for reporting): INVALID_EXECUTION > BROKEN_CRITICAL_OBSERVABILITY >
MISSING_EVIDENCE > UNCERTAIN_EVIDENCE > STATISTICAL_INSUFFICIENCY > FAULT_FAILURE | FAULT_MANIFESTED.

Telemetry windows (classify_signal). Coverage is judged on REAL sample instants only; nothing is interpolated:
  - the gap tolerance is the compiler's rule (acceptance._telemetry): max_gap = max(2 scrapes, the healthy (1 - alpha_T) gap quantile),
    min_samples = floor(window / scrape) - the missed scrapes tolerated at false-INCONCLUSIVE <= telemetry_alpha;
  - a short scrape gap (> 1.5 scrapes, <= max_gap) with enough samples is a TOLERABLE_INTERRUPTION;
  - a gap > max_gap, too few samples or no sample at all inside a CRITICAL window (effect / recovery) is BROKEN_CRITICAL: the
    interval is unobservable and is never bridged; in a non-critical window it is UNCERTAIN;
  - a counter reset (a decrease) in a non-critical window bracketed by samples <= max_gap apart is TOLERABLE (Prometheus semantics;
    the increments lost before the restart are bounded by rate x gap, recorded); inside a critical window it is UNCERTAIN (the
    v4 evaluator marks such a check MISSING 'counter reset');
  - an async gauge (queue depth / consumer lag) whose newest sample at the window end is older than max_gap is BROKEN_CRITICAL in a
    critical window (lag beyond the tolerance), TOLERABLE when older than one scrape but within it;
  - a required signal with no sample anywhere is MISSING_EVIDENCE.
"""
import glob
import math
import os

from . import acceptance, common, measurement

SCHEMA = common.schema('qualify-axes')
TQ_ORDER = ('CLEAN', 'TOLERABLE_INTERRUPTION', 'UNCERTAIN', 'MISSING', 'BROKEN_CRITICAL')
OUTCOMES = ('INVALID_EXECUTION', 'BROKEN_CRITICAL_OBSERVABILITY', 'MISSING_EVIDENCE', 'UNCERTAIN_EVIDENCE', 'STATISTICAL_INSUFFICIENCY',
            'FAULT_FAILURE', 'FAULT_MANIFESTED')
CRITICAL_WINDOWS = ('effect', 'recovery')


def _worst(a, b):
    return a if TQ_ORDER.index(a) >= TQ_ORDER.index(b) else b


def gap_tolerance(baseline_gaps_s, scrape_interval_s, shortest_window_s, telemetry_alpha):
    """The compiler's telemetry rule (acceptance._telemetry) from the SAME world's healthy scrape gaps: max_gap_s, min_samples."""
    gaps = [float(g) for g in baseline_gaps_s or [] if g and g > 0]
    dl = float(scrape_interval_s)
    if not gaps:
        gaps = [dl]
    miss = sum(1 for g in gaps if g > 1.5 * dl) / float(len(gaps))
    gq = sorted(gaps)[min(len(gaps) - 1, int(math.ceil((1 - telemetry_alpha) * len(gaps))) - 1)]
    MV = {'dl': dl, 'step': dl, 'miss': miss, 'gap_q': gq, 'gap_max': max(gaps), 'series': {'namespace': {'tau': 1.0}}}
    W = {k: float(shortest_window_s) for k in ('baseline_s', 'pre_injection_s', 'effect_s', 'recovery_s')}
    tel = acceptance._telemetry(MV, W, {'alpha_T': float(telemetry_alpha)}, None)
    return {'max_gap_s': tel['max_gap_seconds'], 'min_samples': tel['min_samples'], 'tolerated_missed': tel['tolerated_missed'],
            'scrape_interval_s': dl, 'shortest_window_s': float(shortest_window_s), 'healthy_gap_quantile_s': gq,
            'missed_scrape_rate': miss, 'rule': tel['rule']}


def _instants(samples, a, b):
    return sorted(float(t) for t, _ in samples if a <= float(t) <= b)


def classify_signal(samples, window, critical, tol, kind='counter', rate_hi=None, min_samples=None):
    """One signal over one window [a, b]: {status in TQ_ORDER, reasons, max_gap_s, n, resets, lost_bound, lag_s}. `samples` = the
    signal's real [(t, value)] (a union over its series is the caller's choice); nothing is interpolated."""
    a, b = float(window[0]), float(window[1])
    ts = _instants(samples, a, b)
    out = {'window': [a, b], 'critical': bool(critical), 'n': len(ts), 'reasons': [], 'resets': 0, 'kind': kind}
    bad = 'BROKEN_CRITICAL' if critical else 'UNCERTAIN'
    need = min_samples if min_samples is not None else tol['min_samples']
    if not ts:
        out.update(status=bad, max_gap_s=b - a)
        out['reasons'].append('no sample inside the %s window: the interval is unobservable (never interpolated)' % (
            'critical' if critical else 'non-critical'))
        return out
    edges = [ts[0] - a] + [y - x for x, y in zip(ts, ts[1:])] + [b - ts[-1]]
    mg = max(edges)
    out['max_gap_s'] = mg
    st = 'CLEAN'
    if kind == 'gauge':
        lag = b - ts[-1]
        out['lag_s'] = lag
        if lag > tol['max_gap_s']:
            st = _worst(st, bad)
            out['reasons'].append('async lag: the newest sample is %.1f s old at the window end (> max_gap %.1f s)' % (lag, tol['max_gap_s']))
        elif lag > tol['scrape_interval_s'] * 1.5:
            st = _worst(st, 'TOLERABLE_INTERRUPTION')
            out['reasons'].append('async lag %.1f s within the tolerance %.1f s' % (lag, tol['max_gap_s']))
    if mg > tol['max_gap_s']:
        st = _worst(st, bad)
        out['reasons'].append('a %.1f s gap > max_gap %.1f s: unobservable interval (never bridged)' % (mg, tol['max_gap_s']))
    elif len(ts) < need:
        st = _worst(st, bad)
        out['reasons'].append('%d sample instants < min_samples %d' % (len(ts), need))
    elif mg > 1.5 * tol['scrape_interval_s']:
        st = _worst(st, 'TOLERABLE_INTERRUPTION')
        out['reasons'].append('short scrape gap %.1f s within the measured tolerance %.1f s' % (mg, tol['max_gap_s']))
        if critical:
            out['critical_window_interruption'] = True
            out['reasons'].append('the gap lies in a critical window: it may be caused by the fault (an outage of the scraped '
                                  'pod), not by scrape loss; it is flagged, not explained')
    if kind == 'counter':
        vals = sorted((float(t), float(v)) for t, v in samples)
        lost = 0.0
        for (t0, v0), (t1, v1) in zip(vals, vals[1:]):
            if t1 < a or t1 > b or v1 >= v0:
                continue
            out['resets'] += 1
            gap = t1 - t0
            lost = None if rate_hi is None or lost is None else lost + rate_hi * gap
            if gap > tol['max_gap_s']:
                st = _worst(st, bad)
                out['reasons'].append('counter reset at %.0f across a %.1f s gap > max_gap: increase unobservable' % (t1, gap))
            elif critical:
                st = _worst(st, 'UNCERTAIN')
                out['reasons'].append('counter reset at %.0f inside the critical window: increments before the restart are '
                                      'unobservable (the evaluator marks the check MISSING)' % t1)
            elif rate_hi is None:
                st = _worst(st, 'UNCERTAIN')
                out['reasons'].append('counter reset at %.0f with no rate bound: the lost increments are unbounded' % t1)
            else:
                st = _worst(st, 'TOLERABLE_INTERRUPTION')
                out['reasons'].append('counter reset at %.0f bracketed within %.1f s: Prometheus reset semantics; lost increments '
                                      '<= %.3g' % (t1, gap, rate_hi * gap))
        out['lost_bound'] = lost if out['resets'] else 0.0
    out['status'] = st
    return out


def classify_group(series, window, critical, tol, kind='counter', rate_hi=None):
    """A signal made of several series (one per pod / label set): coverage on the UNION of their real sample instants (a pod that
    legitimately ends or starts does not open a gap), counter resets per series (a decrease inside one label set)."""
    union = sorted({float(t) for s in series for t, _ in s})
    r = classify_signal([(t, 0.0) for t in union], window, critical, tol, 'gauge' if kind == 'gauge' else 'none', rate_hi)
    r['kind'] = kind
    if kind == 'counter':
        for s in series:
            x = classify_signal(s, window, critical, dict(tol, min_samples=0), 'counter', rate_hi)
            rr = [m for m in x['reasons'] if m.startswith('counter reset')]
            if rr:
                r['resets'] += x['resets']
                lb = x.get('lost_bound')
                r['lost_bound'] = None if lb is None or r.get('lost_bound', 0.0) is None else r.get('lost_bound', 0.0) + lb
                r['reasons'] += rr
                worst = 'UNCERTAIN' if any('inside the critical window' in m or 'unbounded' in m for m in rr) else 'TOLERABLE_INTERRUPTION'
                if any('gap > max_gap' in m for m in rr):
                    worst = 'BROKEN_CRITICAL' if critical else 'UNCERTAIN'
                r['status'] = _worst(r['status'], worst)
    return r


def classify_telemetry(signals, windows, tol):
    """signals = {name: {'samples': [(t, v)], 'kind': counter | gauge, 'required': bool, 'critical': bool (critical windows apply),
    'rate_hi': float}}; windows = {name: [a, b]} with 'effect' / 'recovery' critical. Returns (status, per-signal-window list)."""
    rows, status = [], 'CLEAN'
    for name, s in sorted(signals.items()):
        grp = s.get('series')
        smp = s.get('samples') or ([x for g in grp for x in g] if grp else [])
        if not smp:
            if s.get('required', True):
                rows.append({'signal': name, 'status': 'MISSING', 'reasons': ['required signal has no sample at all (missing evidence)']})
                status = _worst(status, 'MISSING')
            continue
        for wn, w in sorted(windows.items()):
            if w is None:
                continue
            if isinstance(w, dict):
                if w.get('judged_by') == 'event':
                    # e.g. the F01 crash: the evaluator judges target_pod_replaced from pod events, not from sampled series; a window
                    # shorter than a scrape cannot be covered by sampled telemetry. NOT_ASSESSED is never CLEAN and never upgrades.
                    rows.append({'signal': name, 'window_name': wn, 'window': w['window'], 'status': 'NOT_ASSESSED', 'critical': True,
                                 'reasons': ['event-judged window: sampled-telemetry coverage does not apply; the event evidence is '
                                             'judged by the evaluator, not by this classifier']})
                    continue
                w = w['window']
            crit = wn.split('.')[0] in CRITICAL_WINDOWS and s.get('critical', True)
            if grp:
                r = classify_group(grp, w, crit, tol, s.get('kind', 'counter'), s.get('rate_hi'))
            else:
                r = classify_signal(smp, w, crit, tol, s.get('kind', 'counter'), s.get('rate_hi'))
            r.update(signal=name, window_name=wn)
            rows.append(r)
            status = _worst(status, r['status'])
    return status, rows


CONTRACT_ADOPTION_SCHEMA = common.schema('qualify-contract-adoption')


def contract_problems(ct, onset_at=None):
    """Review 1 F6: a QUALIFY contract counts only as VERIFIED records, never as caller booleans: ct = {'record': a stamped I4
    contract with status FROZEN or ADMITTED (iface.validate_any clean), 'adoption': a human qualify-contract-adoption record naming
    the record's content_sha256, approver != preparer, no placeholders, decided before onset}."""
    from .iface import validate_any
    if not isinstance(ct, dict) or 'record' not in ct:
        return ['no verified contract record (caller booleans are not evidence)']
    rec, ad = ct.get('record'), ct.get('adoption')
    why = []
    if not isinstance(rec, dict) or not common.verify_stamp(rec) or rec.get('status') not in ('FROZEN', 'ADMITTED'):
        why.append('the contract record is not a stamped FROZEN / ADMITTED record')
    else:
        why += ['contract: ' + w for w in validate_any(rec)]
    if not isinstance(ad, dict):
        return why + ['no human contract adoption record']
    if ad.get('schema') != CONTRACT_ADOPTION_SCHEMA or ad.get('decision') != 'ADOPT_QUALIFY_CONTRACT' or ad.get('approver_is_human') is not True:
        why.append('not a human %s ADOPT_QUALIFY_CONTRACT record' % CONTRACT_ADOPTION_SCHEMA)
    if isinstance(rec, dict) and ad.get('contract_content_sha256') != rec.get('content_sha256'):
        why.append('the adoption names another contract')
    if any(isinstance(v, str) and v.startswith('<FILL') for v in ad.values()):
        why.append('the adoption carries placeholders')
    if not ad.get('approved_by') or (isinstance(rec, dict) and ad.get('approved_by') == rec.get('prepared_by')):
        why.append('the contract approver must be a named party other than the preparer')
    da = acceptance._t(ad.get('decided_at'))
    if da is None or (onset_at is not None and acceptance._t(onset_at) is not None and da >= acceptance._t(onset_at)):
        why.append('the contract adoption must be decided before onset')
    return why


TELEMETRY_SCHEMA = common.schema('qualify-telemetry-quality')
EVENT_METRICS = ('target_pod_replaced', 'target_readiness_gap_s')


def telemetry_record(episode_id, status, rows, sources):
    """A stamped telemetry-quality record (review 2 M5): `sources` = {state-relative path: sha256} of the sealed telemetry captures
    the classification read; classify_episode accepts it only when every source matches the episode's SHA256SUMS."""
    return common.stamp({'schema': TELEMETRY_SCHEMA, 'episode_id': episode_id, 'status': status, 'rows': rows,
                         'sources': dict(sorted((sources or {}).items()))})


def _sums(state):
    out = {}
    pth = os.path.join(state, 'SHA256SUMS')
    if os.path.isfile(pth):
        with open(pth) as fh:
            for line in fh:
                h, _, rel = line.strip().partition('  ')
                if rel:
                    out[rel] = h
    return out


def sealed_facts(lifecycle, run_dir):
    """Execution, recovery, cleanup, factory manifestation, seal / archive / provenance and the episode identity, DERIVED from the
    sealed lifecycle record and run directory (tools/qualify_readiness.assess), never taken from the caller."""
    from .tools import qualify_readiness as qr, qualify_replay as rp
    if not (lifecycle and run_dir and os.path.isfile(lifecycle) and os.path.isdir(run_dir)):
        return None
    a = qr.assess(lifecycle, run_dir)
    rec = common.read_json(lifecycle)
    st = os.path.join(run_dir, 'state')
    ds = sorted(glob.glob(os.path.join(st, 'run', 'dataset', 'ep-*.json')))
    prov = (common.read_json(ds[0]).get('provenance') or {}) if ds else {}
    feat = rp.world_features(st, a['identities']['episode_id'], prov, 15.0) if os.path.isdir(st) else {}
    sums_path = os.path.join(st, 'SHA256SUMS')
    return {'episode_id': a['identities']['episode_id'], 'world_bundle_sha256': a['identities']['world_bundle_sha256'],
            'family': a['identities']['scenario'], 'regime': feat.get('regime'),
            'execution': (rec.get('episode_result') or {}).get('result'), 'recovery': (rec.get('verdict') or {}).get('recovery'),
            'cleanup': (rec.get('cleanup') or {}).get('status'),
            'factory_manifestation': (rec.get('episode_result') or {}).get('fault_manifestation'),
            'integrity': {'seal_ok': a['checks']['seal'], 'archive_ok': a['checks']['archive'], 'provenance_ok': a['checks']['provenance']},
            'sums': _sums(st), 'sums_sha256': common.sha256_file(sums_path) if os.path.isfile(sums_path) else None,
            'source_revision': prov.get('source_revision')}


def telemetry_problems(tr, sealed):
    if not isinstance(tr, dict) or tr.get('schema') != TELEMETRY_SCHEMA or not common.verify_stamp(tr):
        return ['no stamped telemetry-quality record']
    why = []
    if not sealed or tr.get('episode_id') != sealed['episode_id']:
        why.append('the telemetry record is of another (or an unsealed) episode')
    if not tr.get('sources'):
        why.append('the telemetry record names no sealed source')
    for rel, h in (tr.get('sources') or {}).items():
        if not sealed or sealed['sums'].get(rel) != h:
            why.append('telemetry source %s is not sealed with that sha256' % rel)
    return why


def evaluation_problems(ev, sealed, contract_rec):
    """The Q01 verdict as the independent evaluator's sealed I6 evaluation-result: iface-valid (stamp included), of THIS episode,
    pinning this episode's stage seal (sha256 of its SHA256SUMS) and the verified contract's scientific_sha256."""
    from .iface import validate_any
    if not isinstance(ev, dict):
        return ['no evaluator evaluation-result record']
    why = ['evaluation: ' + w for w in validate_any(ev)]
    if not sealed or ev.get('episode_id') != sealed['episode_id']:
        why.append('the evaluation is of another (or an unsealed) episode')
    if not sealed or sealed['sums_sha256'] not in (ev.get('stage_seals') or {}).values():
        why.append('the evaluation does not pin this episode\'s stage seal')
    if not isinstance(contract_rec, dict) or ev.get('contract_sha256') != contract_rec.get('scientific_sha256'):
        why.append('the evaluation is not of the verified contract')
    return why


def q01_from_evaluation(ev):
    d = ev.get('disposition')
    if d == 'TRAINABLE':
        return {'effect': 'PASS', 'recovery': 'PASS'}
    if d == 'REJECT':
        fails = [c['id'] for c in ev.get('checks') or [] if c.get('verdict') == 'FAIL']
        return {'effect': 'FAIL' if any(not f.startswith('Q01-') for f in fails) else 'PASS',
                'recovery': 'FAIL' if any(f.startswith(('Q01-RECOVERY', 'Q01-POST-RECOVERY')) for f in fails) else 'PASS'}
    return {'effect': 'MISSING', 'recovery': 'MISSING'}


def release_assurance_of(release, sealed):
    """The release assurance ACHIEVED, recomputed with release_proof.verify(assurance=INDEPENDENT_REBUILD) from the candidate, the
    approved root / GO and the installed binaries, and bound to the episode's source revision; never a caller string."""
    from . import release_proof as rp
    if not isinstance(release, dict):
        return 'UNVERIFIED', ['no release files to verify']
    v = rp.verify(release.get('candidate_path'), release.get('approved_root'), release.get('approval_rel'), release.get('bin_dir'),
                  assurance=rp.ASSURANCE_INDEPENDENT)
    why = [] if v['verdict'] == 'VERIFIED' else ['release_proof: %s' % '; '.join(c['detail'] for c in v['checks'] if c['status'] != 'VERIFIED')]
    try:
        rev = (common.read_json(release['candidate_path']).get('source') or {}).get('revision')
    except (OSError, ValueError, KeyError, TypeError):
        rev = None
    if not sealed or rev != sealed.get('source_revision'):
        why.append('the verified release revision %s is not the episode source revision %s' % (rev, (sealed or {}).get('source_revision')))
    return ((v['assurance'] or {}).get('achieved') or 'UNVERIFIED') if not why else 'UNVERIFIED', why


def contract_binding_problems(record, sealed):
    """Review 2 M5: the verified contract must be OF this episode: its scope families include the sealed episode's family and its
    scope regime is the sealed world's regime (from the sealed materialized world)."""
    sc = (record or {}).get('scope') or {}
    why = []
    if not sealed or sealed.get('family') not in (sc.get('families') or []):
        why.append('the contract scope families %s do not include the episode family %s' % (sc.get('families'), (sealed or {}).get('family')))
    if not sealed or sc.get('regime') != sealed.get('regime'):
        why.append('the contract regime %s is not the sealed world regime %s' % (sc.get('regime'), (sealed or {}).get('regime')))
    return why


def transfer_problems(ep, sealed):
    """The transfer decision must be a stamped qualify-transfer-decision of THIS sealed world (world bundle) and family, ACCEPTED,
    usable for FROZEN, with a CONFIRMED late check, frozen before onset (qualify_transfer.verify_freeze)."""
    from . import qualify_transfer as qt
    tr = ep.get('transfer')
    if tr is None:
        return ['no transfer decision']
    why = []
    if not isinstance(tr, dict) or tr.get('schema') != qt.DECISION_SCHEMA or not common.verify_stamp(tr):
        return ['the transfer decision is not a stamped %s record' % qt.DECISION_SCHEMA]
    if not sealed or tr.get('world_bundle_sha256') != sealed.get('world_bundle_sha256') or not tr.get('world_bundle_sha256'):
        why.append('the transfer decision is of world bundle %r, the sealed episode of %r' % (
            tr.get('world_bundle_sha256'), (sealed or {}).get('world_bundle_sha256')))
    if not sealed or tr.get('family') != sealed.get('family'):
        why.append('the transfer decision is for family %r, the episode is %r' % (tr.get('family'), (sealed or {}).get('family')))
    if tr.get('decision') != 'ACCEPTED' or tr.get('usable_for') != 'FROZEN':
        why.append('the transfer is %s / usable for %s (QUALIFY needs ACCEPTED / FROZEN)' % (tr.get('decision'), tr.get('usable_for')))
    why += ['freeze: ' + w for w in qt.verify_freeze(ep.get('freeze'), tr, ep.get('onset_at'), ep.get('baseline_evidence') or [],
                                                     ep.get('late'))]
    return why


def verify_inputs(ep):
    """Review 2 M5: every fact classify_episode uses is DERIVED from verified records. ep = {
      lifecycle, run_dir                 the sealed episode (execution, recovery, cleanup, integrity, identity: sealed_facts),
      telemetry                          a stamped telemetry_record whose sources match the sealed SHA256SUMS,
      evaluation                         the evaluator's I6 evaluation-result pinning this episode's seal and the contract,
      contract                           {record, adoption} (contract_problems), bound to the episode's family and regime,
      release                            {candidate_path, approved_root, approval_rel, bin_dir} (release_proof.verify),
      transfer, late, freeze, onset_at, baseline_evidence   (optional; D-STAT-4T)}
    Caller-asserted booleans, strings and dicts (execution, integrity, q01, release_assurance, event_evidence_verified, contract
    flags) are ignored."""
    sealed = sealed_facts(ep.get('lifecycle'), ep.get('run_dir'))
    facts = {'sealed': sealed is not None, 'reasons_unverified': []}
    if sealed:
        facts.update({k: sealed[k] for k in ('episode_id', 'world_bundle_sha256', 'family', 'execution', 'recovery', 'cleanup',
                                             'factory_manifestation', 'integrity')})
    else:
        facts['reasons_unverified'].append('SEALED_EPISODE_UNVERIFIED')
    tw = telemetry_problems(ep.get('telemetry'), sealed)
    facts['telemetry'] = {'status': ep['telemetry']['status'], 'rows': ep['telemetry']['rows']} if not tw else {'status': 'MISSING', 'rows': []}
    if tw and ep.get('telemetry') is not None:
        facts['reasons_unverified'].append('TELEMETRY_RECORD_UNVERIFIED')
    ct = ep.get('contract')
    cwhy = contract_problems(ct, ep.get('onset_at'))
    if not cwhy:
        cwhy = contract_binding_problems(ct['record'], sealed)
    facts['contract_problems'] = cwhy
    ewhy = evaluation_problems(ep.get('evaluation'), sealed, (ct or {}).get('record') if isinstance(ct, dict) else None)
    facts['evaluation_problems'] = ewhy
    facts['q01'] = q01_from_evaluation(ep['evaluation']) if not ewhy else None
    facts['event_evidence_verified'] = (not ewhy) and any(c.get('metric') in EVENT_METRICS and c.get('verdict') == 'PASS'
                                                          for c in ep['evaluation'].get('checks') or [])
    ra, rwhy = release_assurance_of(ep.get('release'), sealed)
    facts['release_assurance'], facts['release_problems'] = ra, rwhy
    facts['transfer'] = ep.get('transfer') if isinstance(ep.get('transfer'), dict) else None
    facts['transfer_problems'] = transfer_problems(ep, sealed) if ep.get('transfer') is not None else []
    return facts


def classify_episode(ep):
    """The separated axes for one episode, from verify_inputs(ep) only (review 2 M5)."""
    return _axes(verify_inputs(ep))


def _axes(fx):
    """The axis logic over VERIFIED facts (internal: classify_episode is the only public entry)."""
    exv = 'VALID' if fx.get('execution') == 'VALID_EPISODE' else 'INVALID'
    tel = fx.get('telemetry') or {}
    tq = tel.get('status') or 'MISSING'
    q = fx.get('q01') or {}
    tr = fx.get('transfer') or {}
    cwhy, twhy = fx.get('contract_problems') or [], fx.get('transfer_problems') or []
    contract_ok = not cwhy and not fx.get('evaluation_problems')
    if not contract_ok:
        sa = 'NOT_EVALUATED'
    elif twhy:
        sa = 'INSUFFICIENT'
    elif q.get('effect') == 'FAIL' or q.get('recovery') == 'FAIL':
        sa = 'REJECTED'
    elif q.get('effect') == 'PASS' and q.get('recovery') == 'PASS':
        sa = 'ACCEPTED'
    else:
        sa = 'INSUFFICIENT'
    telemetry_usable = tq in ('CLEAN', 'TOLERABLE_INTERRUPTION')
    if exv == 'VALID' and telemetry_usable and sa in ('ACCEPTED', 'REJECTED') and q.get('effect') == 'PASS':
        fm = 'MANIFESTED'
    elif exv == 'VALID' and telemetry_usable and sa in ('ACCEPTED', 'REJECTED') and q.get('effect') == 'FAIL':
        fm = 'NOT_MANIFESTED'
    else:
        fm = 'UNDETERMINED'
    rec, cl = fx.get('recovery'), fx.get('cleanup')
    # an UNKNOWN cleanup is undetermined (not failed, never OK); any other non-CLEAN cleanup or a measured non-recovery is FAILED
    failed = (cl not in (None, 'CLEAN') and 'UNKNOWN' not in str(cl)) or rec in ('NOT_RECOVERED', 'FAILED')
    rc = {'recovery': rec, 'cleanup': cl,
          'status': 'FAILED' if failed else ('OK' if rec == 'RECOVERED' and cl == 'CLEAN' else 'UNDETERMINED')}
    ig = fx.get('integrity') or {}
    if any(ig.get(k) is False for k in ('seal_ok', 'archive_ok', 'provenance_ok')):
        di = 'BROKEN'
    elif all(ig.get(k) is True for k in ('seal_ok', 'archive_ok', 'provenance_ok')):
        di = 'INTACT'
    else:
        di = 'UNVERIFIED'
    if exv != 'VALID':
        oc = 'INVALID_EXECUTION'
    elif tq == 'BROKEN_CRITICAL':
        oc = 'BROKEN_CRITICAL_OBSERVABILITY'
    elif tq == 'MISSING':
        oc = 'MISSING_EVIDENCE'
    elif tq == 'UNCERTAIN':
        oc = 'UNCERTAIN_EVIDENCE'
    elif fm == 'NOT_MANIFESTED':
        oc = 'FAULT_FAILURE'
    elif fm == 'MANIFESTED' and sa == 'ACCEPTED':
        oc = 'FAULT_MANIFESTED'
    else:
        oc = 'STATISTICAL_INSUFFICIENCY'
    checks = [('execution', exv == 'VALID', 'EXECUTION_INVALID'), ('manifestation', fm == 'MANIFESTED', 'MANIFESTATION_' + fm),
              ('recovery_cleanup', rc['status'] == 'OK', 'RECOVERY_CLEANUP_' + rc['status']),
              ('telemetry', telemetry_usable, 'TELEMETRY_' + tq), ('statistics', sa == 'ACCEPTED', 'STATISTICS_' + sa),
              ('integrity', di == 'INTACT', 'DATASET_INTEGRITY_' + di),
              ('contract', not cwhy, 'NO_FROZEN_ADOPTED_QUALIFY_CONTRACT'),
              ('evaluation', not fx.get('evaluation_problems'), 'EVALUATOR_RECORD_UNVERIFIED'),
              ('release', fx.get('release_assurance') == 'INDEPENDENT_REBUILD',
               'RELEASE_ASSURANCE_%s (QUALIFY needs INDEPENDENT_REBUILD)' % fx.get('release_assurance'))]
    reasons = [r for _, ok, r in checks if not ok]
    if contract_ok and twhy:
        reasons.append('TRANSFER_UNVERIFIED')
    na = [r for r in tel.get('rows') or [] if r.get('status') == 'NOT_ASSESSED']
    if na and fx.get('event_evidence_verified') is not True:
        reasons.append('TELEMETRY_EVENT_WINDOW_NOT_ASSESSED')     # review 1 F7: an unassessed window is not silently clean
    reasons += fx.get('reasons_unverified') or []
    rec_ = {'schema': SCHEMA, 'episode_id': fx.get('episode_id'), 'world_bundle_sha256': fx.get('world_bundle_sha256'),
            'stratum': {'family': fx.get('family')},
            'axes': {'execution_validity': exv, 'fault_manifestation': fm, 'factory_manifestation': fx.get('factory_manifestation'),
                     'recovery_cleanup': rc, 'telemetry_quality': tq, 'statistical_acceptance': sa, 'dataset_integrity': di,
                     'training_eligibility': 'ELIGIBLE' if not reasons else 'NOT_ELIGIBLE',
                     'generalization_strength': 'SINGLE_EPISODE'},
            'outcome_class': oc, 'reasons': reasons, 'telemetry_rows': tel.get('rows') or [],
            'transfer_decision': tr.get('decision'), 'transfer_sha256': tr.get('content_sha256'),
            'verification': {'contract': cwhy, 'transfer': twhy, 'evaluation': fx.get('evaluation_problems'),
                             'release': fx.get('release_problems'), 'sealed': fx.get('sealed')},
            'critical_window_interruptions': sum(1 for r in tel.get('rows') or [] if r.get('critical_window_interruption')),
            'not_assessed_windows': len(na),
            'note': 'one episode never counts as population-level evidence (generalization())'}
    return common.stamp(rec_)


def generalization(records):
    """Cross-world generalization strength of a set of classified episodes: distinct worlds and strata, and per stratum the Wilson
    95 % interval of the per-world manifestation share (a world counts once: its episodes are not independent evidence). Claim
    levels: NONE (no eligible episode), SINGLE_EPISODE, SINGLE_WORLD, WITHIN_STRATUM (>= 2 worlds in one stratum: the minimum for any
    between-world estimate), CROSS_STRATUM (>= 2 strata each with >= 2 worlds). The interval, not the level, is the evidence."""
    elig = [r for r in records if r['axes']['training_eligibility'] == 'ELIGIBLE']
    by = {}
    for r in elig:
        st = common.sha256_obj(r.get('stratum'))[:16]
        w = by.setdefault(st, {})
        w.setdefault(r['world_bundle_sha256'], []).append(r['axes']['fault_manifestation'] == 'MANIFESTED')
    strata = {}
    for st, worlds in sorted(by.items()):
        k = sum(1 for v in worlds.values() if all(v))
        strata[st] = {'worlds': len(worlds), 'episodes': sum(len(v) for v in worlds.values()), 'worlds_manifesting': k,
                      'wilson95': measurement.wilson(k, len(worlds))}
    nw = sum(s['worlds'] for s in strata.values())
    multi = [s for s in strata.values() if s['worlds'] >= 2]
    level = 'NONE' if not elig else 'SINGLE_EPISODE' if len(elig) == 1 else 'SINGLE_WORLD' if nw == 1 else \
        'CROSS_STRATUM' if len(multi) >= 2 else 'WITHIN_STRATUM' if multi else 'SINGLE_WORLD_PER_STRATUM'
    return {'eligible_episodes': len(elig), 'distinct_worlds': nw, 'strata': strata, 'level': level,
            'rule': 'worlds, not episodes, are the unit; the Wilson interval is the claim; one episode is never population evidence'}
