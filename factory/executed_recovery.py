"""Executed-action recovery measurement (odys.factory.v2.executed-recovery-measurement.v1): the link from one governed execution
receipt to measurement.recovery_time and Engine.record_outcome. It is not a second measurement engine or collector.

Telemetry is the existing collector's sealed export: Arena liveworld reads Prometheus through its one bounded range-read contract
(prometheusRangeClient.QueryRange, chunked) and seals the stage's prometheus-export/*.json as Prometheus range matrices; this module
reads http_requests_total.json from such a stage through measure_export.SealedStage (bounded, SHA256SUMS-verified) and measures it
with the scientific measurement engine (measurement.windowed / error_ratio / baseline_band / freshness / recovery_time).

One record associates:
  - the original incident and decision (the sealed decision.v2 whose seal the governance verdict binds);
  - the verified execution receipt (the governance ledger's CONNECTOR entry for that verdict, and the connector's hash-chained
    EXECUTION_STARTED / EXECUTION audit entries whose receipt sha256 it names; their journal instants bound the action);
  - a healthy pre-incident baseline: [opened_at - guard_s - baseline_s, opened_at - guard_s], at least 5 measured windows;
  - the post-action observation window [action finished, + post_window_s];
  - measured recovery (recovery_time inside the baseline band) or non-recovery;
  - the evidence identity (stage SHA256SUMS sha256, export file sha256) and the evaluation instant.
The stage is the target's: its SUMMARY.json names the target namespace (the collector exports one namespace, export_prometheus) and
only series labelled with that namespace and the target workload's service are measured.
Outcomes: PENDING_MEASUREMENT (the window has not elapsed or the collector has not exported it yet: nothing is recorded);
INCONCLUSIVE (missing baseline, no workload service to measure, missing target series, scrape gaps, stale series,
duplicate/contradictory series, or any unmeasured post window); NOT_RECOVERED and RECOVERED only when every post window is
measured, RECOVERED only from a MEASURED recovery_time. Evidence that does not bind to the verdict, its receipt and its sealed
export of the target namespace refuses (MeasurementRefused).
The pre-action windows [opened_at, action start] are reported (pre_action.in_band: recovered inside them, or the last of them
already back in band, a recovery under way when the action started) but never decide the outcome; attributing a recovery to
the action is the executed-action evaluator's question (decision_eval_executed), not this one.
The record is written (write-once) before the outcome is recorded, so a recorded outcome always names an existing record.

Defaults (rule P, safety bounds, not tuned numbers): step 15 s and scrape 5 s are the export's own grid (measure_episode);
baseline 300 s gives 20 windows (>= 5 needed); guard 60 s keeps the detection lag out of the baseline; the 600 s post window is the
connector's longest bounded action effect (load_shed max_duration_s in the demonstration policies).

The live loop of `odys run` (INTERFACES §5-§7) has no Prometheus export stage: an action executed during a Factory episode is
measured post-seal from the episode's own SEALED metric plane (the sealed Brain view the evaluator binds,
decision_eval.bind_view) by measure_sealed_plane, over the fixed evaluation window [action end, action end + 180 s] of the
one episode timing (§6, mirrored below), with the evaluator's own plane reader (decision_eval._series / _value /
_anomalous, the readers observable_symptom uses) against the pre-onset baseline of the same series. ledger_receipt verifies
an execution read-only from a persistent governance ledger and its connector audit (no Governor is opened, no lock taken).
"""
import json
import os
import statistics

from . import common, governance as gv, measurement as ms, measure_export as mx
from .connector import engine as eng, schemas

# The fixed episode timing of every mode and scenario (INTERFACES-2, replacing INTERFACES §6; the Go harness owns it, mirrored here).
LIVE_VIEW_CADENCE_S = 15
DETECTION_ALLOWANCE_S = 120
APPROVAL_TTL_S = 300                    # the HIGH approval TTL (connector/policy.HIGH_APPROVAL_TTL_S)
EVALUATION_WINDOW_S = 180               # recovery is measured over [action end, action end + 180 s]
FAULT_BACKSTOP_S = DETECTION_ALLOWANCE_S + APPROVAL_TTL_S + EVALUATION_WINDOW_S     # 600: FactoryFaultTTL
SEALED_PLANE_SCHEMA = 'odys.factory.v2.executed-recovery-sealed-plane.v1'

SCHEMA = 'odys.factory.v2.executed-recovery-measurement.v1'
EVALUATOR = {'id': 'odys-executed-recovery', 'version': '1'}
RECORDS = 'EXECUTED-RECOVERY'          # in the governance state: one write-once record per recorded outcome, named by its sha256
EXPORT = 'prometheus-export/http_requests_total.json'
SUMMARY = 'prometheus-export/SUMMARY.json'
CONSECUTIVE = 3                        # = measurement.recovery_time default: three successive in-band windows
MAX_GAP_FACTOR = 3.0                   # = measurement.freshness default: a series older than 3 scrape intervals is stale


class MeasurementRefused(ValueError):
    """The evidence does not bind to the governed execution: nothing is measured or recorded."""


def _ledger(gov):
    return list(gov.ledger.entries)  # the governance ledger as verified on open and appended since (engine.AuditLog)


def receipt(gov, decision, verdict, connector):
    """The verified identity of one governed execution, or MeasurementRefused: the sealed decision is the verdict's, the verdict
    is the one governance recorded with a verified LIVE authority, `connector` is the ledger's CONNECTOR entry for it, and the
    connector's verified audit holds the EXECUTION entry whose receipt sha256 it names (and its EXECUTION_STARTED)."""
    p = gov._live_verdict_problems(verdict)
    sealed = gv.oc.seal({k: x for k, x in decision.items() if k != 'seal'}) if isinstance(decision, dict) else {}
    if (decision.get('seal') or {}).get('content_sha256') != sealed.get('seal', {}).get('content_sha256') \
            or sealed['seal']['content_sha256'] != verdict.get('decision_sha256') or decision.get('decision_id') != verdict.get('decision_id'):
        p.append('the decision is not the sealed decision the verdict binds')
    if p:
        raise MeasurementRefused('; '.join(p))
    return _audit_identity(_ledger(gov), gov.connector.state_dir, decision, verdict, connector)[0]


def ledger_receipt(entries, connector_state, verdict, connector, decision=None):
    """receipt(), read-only, for a persistent governance state that this process does not open (the live loop's, read
    post-seal): `entries` are its verified ledger entries (governance.verified_ledger), `verdict` the stamped verdict of one
    of its VERDICT entries with that entry's ledger reference. decision (optional): the sealed decision, bound when given."""
    ref = verdict.get('ledger') if isinstance(verdict, dict) else None
    body = {k: x for k, x in (verdict or {}).items() if k not in ('ledger', 'idempotent_replay')}
    rec = [e for e in entries if e.get('kind') == 'VERDICT' and isinstance(ref, dict) and e.get('seq') == ref.get('seq')
           and e.get('sha256') == ref.get('sha256')]
    p = []
    if len(rec) != 1 or rec[0].get('verdict') != body or not common.verify_stamp(body):
        p.append('the verdict is not the one recorded in the governance ledger (forged, edited or elevated)')
    la = body.get('live_authority') or {}
    if body.get('result') != 'ALLOWED' or body.get('data_state') != 'LIVE' or la.get('verified') is not True \
            or body.get('effective_mode') != gv.LIVE_MODE or (body.get('connector_request') or {}).get('requested_mode') != gv.LIVE_MODE:
        p.append('the verdict does not carry a verified LIVE authority')
    if decision is not None:
        sealed = gv.oc.seal({k: x for k, x in decision.items() if k != 'seal'}) if isinstance(decision, dict) else {}
        if (decision.get('seal') or {}).get('content_sha256') != sealed.get('seal', {}).get('content_sha256') \
                or sealed['seal']['content_sha256'] != body.get('decision_sha256') or decision.get('decision_id') != body.get('decision_id'):
            p.append('the decision is not the sealed decision the verdict binds')
    if p:
        raise MeasurementRefused('; '.join(p))
    idn, journal = _audit_identity(entries, connector_state, decision, verdict, connector)
    return dict(idn, journal=journal)      # journal: what the connector audit says beside the identity (episode, approval)


def _audit_identity(entries, connector_state, decision, verdict, connector):
    entries = [e for e in entries if e['kind'] == 'CONNECTOR' and e.get('verdict_ref') == verdict['ledger']]
    if len(entries) != 1 or entries[0]['connector'] != connector:
        raise MeasurementRefused('the connector record is not the governance ledger CONNECTOR entry of this verdict')
    xr = connector.get('execution_receipt')
    if not (connector.get('executed') and isinstance(xr, dict)):
        raise MeasurementRefused('the verdict was never executed: there is no execution receipt to measure')
    if connector.get('request_sha256') != common.sha256_obj(verdict['connector_request']):
        raise MeasurementRefused('the connector record does not bind the verdict request')
    path = os.path.join(connector_state, 'AUDIT.jsonl')
    if not os.path.isfile(path) or os.path.islink(path) or not eng.verify_audit(path)['ok']:
        raise MeasurementRefused('the connector audit does not verify')
    with open(path) as f:
        audit = [json.loads(x) for x in f]
    cdid = verdict['connector_request']['decision_id']
    ex = next((e for e in audit if e['seq'] == xr['audit']['seq']), None)
    if ex is None or ex['kind'] != 'EXECUTION' or ex['sha256'] != xr['audit']['sha256'] or ex['decision_id'] != cdid \
            or common.sha256_obj(dict(ex['record'], audit={'seq': ex['seq'], 'sha256': ex['sha256']})) != xr['sha256'] \
            or ex['record'].get('ok') is not True:
        raise MeasurementRefused('the execution receipt is not a successful EXECUTION entry of the verified connector audit')
    st = [e for e in audit if e['kind'] == 'EXECUTION_STARTED' and e['decision_id'] == cdid and e['seq'] < ex['seq']]
    if len(st) != 1:
        raise MeasurementRefused('the execution has no single EXECUTION_STARTED journal entry')
    inc = (decision or {}).get('incident') or {}
    idn = {'incident_id': inc.get('incident_id', verdict.get('incident_id')), 'incident_opened_at': inc.get('opened_at'),
           'decision_id': verdict['decision_id'], 'decision_sha256': verdict['decision_sha256'], 'verdict_ledger': verdict['ledger'],
           'request_sha256': connector['request_sha256'], 'connector_decision_id': cdid, 'execution_receipt': xr,
           'action': verdict['connector_request']['action']['type'], 'target': verdict['connector_request']['target'],
           'action_started_ts': st[0]['ts'], 'action_finished_ts': ex['ts'], 'op': st[0]['op']}
    journal = {'episode': st[0].get('episode'), 'approval_sha256': st[0].get('approval_sha256'), 'decision_hash': st[0].get('decision_hash'),
               'started_at': st[0].get('at'), 'finished_at': ex.get('at'),
               'intervention_audit': ex['record'].get('intervention_audit') or None}
    return idn, journal


def _band_windows(export, a, b, step_s, match):
    return ms.windowed(export, a, b, step_s, lambda e, x, y: ms.error_ratio(e, x, y, match))


def evaluate(identity, stage_dir, now, baseline_s=300, guard_s=60, post_window_s=600, step_s=15, scrape_interval_s=5):
    """The stamped measurement record for one verified execution identity (receipt()). Never RECOVERED without a MEASURED
    recovery_time; status PENDING_MEASUREMENT records nothing (measurement None)."""
    t_open = gv.ts(identity['incident_opened_at'])
    t0, t1 = identity['action_started_ts'], identity['action_finished_ts']
    base_w = [t_open - guard_s - baseline_s, t_open - guard_s]
    post_w = [t1, t1 + post_window_s]
    ns = identity['target'].get('namespace')
    w = identity['target'].get('workload') or {}
    match = {'namespace': ns, 'service': w.get('name')}
    rec = {'schema': SCHEMA, 'identity': identity, 'evaluator': EVALUATOR, 'evaluated_at': schemas.iso(int(now)),
           'baseline': {'window': base_w, 'band': None, 'measurement': None}, 'post_window': post_w,
           'pre_action': {'window': [t_open, t0], 'in_band': None, 'recovered_before_action': None,
                          'last_window_in_band': None}, 'recovery': None, 'match': match,
           'parameters': {'baseline_s': baseline_s, 'guard_s': guard_s, 'post_window_s': post_window_s, 'step_s': step_s,
                          'scrape_interval_s': scrape_interval_s, 'consecutive': CONSECUTIVE},
           'evidence': None, 'status': None, 'outcome': None, 'reasons': []}

    def done(status, outcome, why):
        rec.update(status=status, outcome=outcome)
        rec['reasons'].append(why)
        return common.stamp(rec)
    if now < post_w[1]:
        return done('PENDING_MEASUREMENT', None, 'the post-action window ends at %s' % schemas.iso(int(post_w[1])))
    try:
        S = mx.SealedStage(stage_dir)
        summary, export = S.json(SUMMARY), S.json(EXPORT)
    except (mx.ExportError, OSError, ValueError) as e:
        raise MeasurementRefused('the sealed telemetry export does not verify: %s' % e)
    rec['evidence'] = {'stage_sums_sha256': S.sums_sha256, 'export_file': EXPORT, 'export_sha256': S.read[EXPORT],
                       'summary_sha256': S.read[SUMMARY], 'ref': 'odys-stage:sha256:%s' % S.sums_sha256}
    if summary.get('namespace') != ns or not isinstance(ns, str):
        raise MeasurementRefused('the sealed stage exports namespace %r, not the target namespace %r' % (summary.get('namespace'), ns))
    if not isinstance(summary.get('end'), (int, float)) or summary['end'] < post_w[1]:
        return done('PENDING_MEASUREMENT', None, 'the collector export ends before the post-action window does')
    if not (isinstance(w.get('name'), str) and w['name']):
        return done('MEASURED', 'INCONCLUSIVE', 'the target names no workload service to measure (%s)'
                    % json.dumps(identity['target'], sort_keys=True))
    target = ms.series(export, **match)
    labels = [json.dumps(s.get('metric'), sort_keys=True) for s in target]
    if len(labels) != len(set(labels)):
        return done('MEASURED', 'INCONCLUSIVE', 'contradictory telemetry: duplicate series for one label set')
    if any(float(t) > summary['end'] or float(t) < summary.get('start', float('-inf')) for s in target for t, _ in s.get('values') or []):
        return done('MEASURED', 'INCONCLUSIVE', 'contradictory telemetry: samples outside the export range')
    band, base = ms.baseline_band(_band_windows(export, base_w[0], base_w[1], step_s, match), floor=0.0)
    rec['baseline'].update(band=band, measurement=base)
    if band is None:
        return done('MEASURED', 'INCONCLUSIVE', 'no healthy pre-incident baseline: %s' % base['reason'])
    fr = ms.freshness(export, post_w[1], scrape_interval_s, match=match)
    if fr['status'] != 'MEASURED':
        return done('MEASURED', 'INCONCLUSIVE', 'the telemetry is not usable: %s' % (fr['reason'] or fr['status']))
    if fr['value'] is None or fr['value'] > MAX_GAP_FACTOR * scrape_interval_s:
        return done('MEASURED', 'INCONCLUSIVE', 'the target series are stale at the end of the post-action window (newest '
                                                'sample %s s old)' % fr['value'])
    pre_pts = _band_windows(export, t_open, t0, step_s, match)
    pre = ms.recovery_time(pre_pts, t_open, band, CONSECUTIVE)
    last = next((x for _, x in reversed(pre_pts) if x.get('status') == 'MEASURED' and x.get('value') is not None), None)
    rec['pre_action'].update(recovered_before_action=pre.get('value') is not None,
                             last_window_in_band=last is not None and band[0] <= last['value'] <= band[1])
    rec['pre_action']['in_band'] = rec['pre_action']['recovered_before_action'] or rec['pre_action']['last_window_in_band']
    post_pts = _band_windows(export, post_w[0], post_w[1], step_s, match)
    expected = len(post_pts)
    measured = sum(1 for _, x in post_pts if x.get('status') == 'MEASURED' and x.get('value') is not None)
    rt = ms.recovery_time(post_pts, post_w[0], band, CONSECUTIVE)
    rec['recovery'] = rt
    if measured != expected:
        return done('MEASURED', 'INCONCLUSIVE', 'the post-action window is not fully measured (%d of %d windows)'
                    % (measured, expected))
    if rt['status'] == 'MEASURED' and rt.get('value') is not None:
        return done('MEASURED', 'RECOVERED', 'back inside the baseline band %.0f s after the action finished' % rt['value'])
    if rt['status'] == 'MEASURED' and rt.get('recovered') is False:
        return done('MEASURED', 'NOT_RECOVERED', 'not back inside the baseline band in any %d consecutive of the %d post-action '
                                                 'windows' % (CONSECUTIVE, expected))
    return done('MEASURED', 'INCONCLUSIVE', 'the post-action recovery is not measured (%s)' % rt.get('reason'))


def outcome_measurement(rec):
    """The Engine.record_outcome measurement of a MEASURED record (schemas.validate_measurement), else None."""
    if rec['status'] != 'MEASURED':
        return None
    m = {'outcome': rec['outcome'], 'ref': 'odys-executed-recovery:sha256:%s' % rec['content_sha256'],
         'sha256': rec['content_sha256'], 'evaluator': dict(EVALUATOR), 'evaluated_at': rec['evaluated_at']}
    if rec['outcome'] == 'RECOVERED':
        m['time_to_recovery_s'] = rec['recovery']['value']
    return m


def measure_and_record(gov, decision, verdict, connector, stage_dir, **params):
    """Verify, measure and (when MEASURED) persist the record write-once and finalize the execution through governance
    record_outcome -> Engine.record_outcome. Returns {record, measurement (for record_outcome, or None), outcome}."""
    rec = evaluate(receipt(gov, decision, verdict, connector), stage_dir, gov.clock(), **params)
    m = outcome_measurement(rec)
    out = {'record': rec, 'measurement': m, 'outcome': None}
    if m is None:
        return out
    d = os.path.join(gov.state_dir, RECORDS)
    os.makedirs(d, mode=0o700, exist_ok=True)
    path = os.path.join(d, rec['content_sha256'] + '.json')
    if os.path.exists(path):
        raise gv.GovernanceRefused('this measurement was already recorded (one outcome per execution)')
    common.write_once(path, rec)  # first: a recorded outcome must never name a record that does not exist
    out['outcome'] = gov.record_outcome(verdict, m)  # refuses a second outcome (the record then stays unreferenced)
    return out


def measure_sealed_plane(view, step, action_started_ts, action_finished_ts, onset_ts, window_s=EVALUATION_WINDOW_S):
    """The recovery of one truth step's symptom after an executed action, measured on the episode's sealed metric plane
    (`view`, a sealed arena.brainview.v1 view) over the evaluation window [action end, action end + window_s]
    (odys.factory.v2.executed-recovery-sealed-plane.v1, unstamped: the caller's record holds it).

    The signal is the step mechanism's (decision_eval.SIGNAL_OF_MECHANISM; the target's HTTP error ratio for a mechanism
    without one) on the step target's series, in the evaluator's 15 s buckets (baseline_observer.BUCKET_S), against the
    pre-onset baseline of the same series (the view's first 120 s, as observable_symptom). A bucket is in band when it is
    not anomalous (decision_eval._anomalous). RECOVERED: CONSECUTIVE (3) successive in-band buckets inside the window,
    recovery_s = the end of the first of them - action end; NOT_RECOVERED: every bucket measured and no such run;
    INCONCLUSIVE otherwise (no series, no baseline, a plane that ends before the window does, unmeasured buckets).
    pre_action.state: the symptom in the last bucket before the action started (PRESENT; ABSENT: already back in band)."""
    from . import baseline_observer as bo, decision_eval as de     # the evaluator's own plane readers (no import cycle)
    b_s = bo.BUCKET_S
    t1 = float(action_finished_ts)
    signal = de.SIGNAL_OF_MECHANISM.get(step.get('mechanism')) or 'http_error_rate'
    rec = {'schema': SEALED_PLANE_SCHEMA, 'step_id': step.get('step_id'), 'target': step.get('target'), 'signal': signal,
           'window': [bo.iso(t1), bo.iso(t1 + window_s)], 'window_ts': [t1, t1 + window_s], 'window_s': window_s, 'bucket_s': b_s,
           'consecutive': CONSECUTIVE, 'baseline': None, 'pre_action': {'state': 'UNKNOWN', 'value': None}, 'buckets': [],
           'status': 'MEASURED', 'outcome': None, 'recovery_s': None, 'recovered_at_ts': None, 'reasons': []}

    def done(outcome, why):
        rec.update(outcome=outcome)
        rec['reasons'].append(why)
        return rec
    series, why = de._series(view, signal, step)
    if not series:
        return done('INCONCLUSIVE', 'no %s series of %s on the sealed plane (%s)' % (signal, step.get('target'), why or 'NO_SERIES'))
    w = (view or {}).get('window') or {}
    v0, v1 = de._ts(w.get('start')), de._ts(w.get('end'))
    if v0 is None or v1 is None:
        return done('INCONCLUSIVE', 'the sealed view has no window')
    if v1 < t1 + window_s:
        return done('INCONCLUSIVE', 'the sealed plane ends at %s, before the evaluation window does (%s)'
                    % (w.get('end'), bo.iso(t1 + window_s)))
    base = []
    for k in range(int(bo.BASELINE_S // b_s)):
        a, b = v0 + b_s * k, v0 + b_s * (k + 1)
        if b > float(onset_ts) + de.TOL:
            break
        x, _ = de._value(signal, series, a, b)
        if x is not None:
            base.append(x)
    if len(base) < bo.MIN_BASELINE_POINTS:
        return done('INCONCLUSIVE', 'no healthy pre-onset baseline on the sealed plane (%d of %d points)'
                    % (len(base), bo.MIN_BASELINE_POINTS))
    mu, sd = statistics.fmean(base), statistics.pstdev(base)
    rec['baseline'] = {'mean': round(mu, 9), 'pstdev': round(sd, 9), 'points': len(base)}

    def state(a, b):
        x, _ = de._value(signal, series, a, b)
        if x is None:
            return 'UNMEASURED', None
        return ('PRESENT' if de._anomalous(signal, x, mu, sd) else 'ABSENT'), round(x, 9)
    st, x = state(float(action_started_ts) - b_s, float(action_started_ts))
    rec['pre_action'] = {'state': 'UNKNOWN' if st == 'UNMEASURED' else st, 'value': x}
    run, first = 0, None
    n = int(window_s // b_s)
    for k in range(n):
        a, b = t1 + b_s * k, t1 + b_s * (k + 1)
        st, x = state(a, b)
        rec['buckets'].append({'to': bo.iso(b), 'state': st, 'value': x})
        if st == 'ABSENT':
            run += 1
            first = b if first is None else first
            if run >= CONSECUTIVE and rec['recovery_s'] is None:
                rec.update(recovery_s=round(first - t1, 3), recovered_at_ts=first)
        else:
            run, first = 0, None
    if rec['recovery_s'] is not None:
        return done('RECOVERED', 'back inside the pre-onset band %.0f s after the action finished (sealed plane)' % rec['recovery_s'])
    unmeasured = sum(1 for x in rec['buckets'] if x['state'] == 'UNMEASURED')
    if unmeasured:
        return done('INCONCLUSIVE', 'the evaluation window is not fully measured on the sealed plane (%d of %d buckets)'
                    % (n - unmeasured, n))
    return done('NOT_RECOVERED', 'not back inside the pre-onset band in any %d consecutive of the %d buckets of the evaluation '
                                 'window' % (CONSECUTIVE, n))
