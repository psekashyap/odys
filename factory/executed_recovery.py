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
"""
import json
import os

from . import common, governance as gv, measurement as ms, measure_export as mx
from .connector import engine as eng, schemas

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
    entries = [e for e in _ledger(gov) if e['kind'] == 'CONNECTOR' and e.get('verdict_ref') == verdict['ledger']]
    if len(entries) != 1 or entries[0]['connector'] != connector:
        raise MeasurementRefused('the connector record is not the governance ledger CONNECTOR entry of this verdict')
    xr = connector.get('execution_receipt')
    if not (connector.get('executed') and isinstance(xr, dict)):
        raise MeasurementRefused('the verdict was never executed: there is no execution receipt to measure')
    if connector.get('request_sha256') != common.sha256_obj(verdict['connector_request']):
        raise MeasurementRefused('the connector record does not bind the verdict request')
    path = os.path.join(gov.connector.state_dir, 'AUDIT.jsonl')
    if not eng.verify_audit(path)['ok']:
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
    return {'incident_id': decision['incident']['incident_id'], 'incident_opened_at': decision['incident']['opened_at'],
            'decision_id': decision['decision_id'], 'decision_sha256': verdict['decision_sha256'], 'verdict_ledger': verdict['ledger'],
            'request_sha256': connector['request_sha256'], 'connector_decision_id': cdid, 'execution_receipt': xr,
            'action': verdict['connector_request']['action']['type'], 'target': verdict['connector_request']['target'],
            'action_started_ts': st[0]['ts'], 'action_finished_ts': ex['ts'], 'op': st[0]['op']}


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
