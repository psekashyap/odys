"""Measure a sealed V1 (or V2-executor) episode root with the V2 measurement engine, read-only.

  python3 -I -B -m factory.episode_import <case-root> <slot P00000N> <v2-store> [--experiment-id ID]

Reads only: <root>/episodes/<slot>/run/dataset/*.json (phase timing from the executor manifest) and
<root>/episodes/<slot>/prometheus-export/*.json (the sealed metric export). Writes only into the V2 store:
  experiments/<id>/EPISODE.json            identity + provenance (no truth fields served by the API)
  experiments/<id>/EVENTS.jsonl            RUN_START / SYMPTOM / RECOVERY_OBSERVED / RUN_END (observable events only)
  experiments/<id>/telemetry/OBSERVABLE.json   phase-free windowed symptom series + per-service health (Brain-safe)
  private/<id>/MEASUREMENT.json            evaluator-side measurement WITH phases (never served by the API)
The V1 root is never modified. A V1-derived record is labelled source=V1_EVIDENCE: it is a measurement of existing evidence, not a
V2 qualification.
"""
import datetime
import glob
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
from factory import common, measurement  # noqa: E402

PUBLIC_WINDOW_S = 1020  # fixed, phase-independent; <= min sealed-export coverage over BOTH classes (review r2 R2-M1: ~1035 s)


def ts(s):
    s = s.rstrip('Z')
    if '.' in s:
        a, b = s.split('.')
        s = a + '.' + b[:6]
        f = '%Y-%m-%dT%H:%M:%S.%f'
    else:
        f = '%Y-%m-%dT%H:%M:%S'
    return datetime.datetime.strptime(s, f).replace(tzinfo=datetime.timezone.utc).timestamp()


def iso(t):
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


def load_export(d, name):
    p = os.path.join(d, 'prometheus-export', name + '.json')
    return json.load(open(p)) if os.path.exists(p) else None


def measure_root(root, slot, step_s=15):
    d = os.path.join(root, 'episodes', slot)
    man = json.load(open(sorted(glob.glob(os.path.join(d, 'run', 'dataset', '*.json')))[0]))
    ph = man['phases']
    req = load_export(d, 'http_requests_total')
    lat = load_export(d, 'http_request_duration_seconds_bucket')
    phases = {'baseline': [ts(ph['baseline']['start']), ts(ph['baseline']['end'])]}
    faults = ph.get('faults') or []
    if faults:
        a = min(ts(f['applied_at']) for f in faults)
        b = max(ts(f['cleared_at']) for f in faults if f.get('cleared_at'))
        phases['fault'] = [a, b]
        rec_end = max(ts((f.get('recovery') or {}).get('end') or f['cleared_at']) for f in faults)
        phases['recovery'] = [b, max(rec_end, b + 3 * step_s)]
    priv = measurement.measure_episode(req, phases, step_s=step_s, request_match={'__name__': 'http_requests_total'})
    if lat:
        for k, (a, b) in phases.items():
            priv['metrics'][k]['latency_p50'] = measurement.histogram_quantile(lat, a, b, 0.5)
            priv['metrics'][k]['latency_p99'] = measurement.histogram_quantile(lat, a, b, 0.99)
    # Fault-effect measurement of each injected fault on its own target (evaluator side only).
    priv['faults'] = []
    for f in faults:
        a, b = ts(f['applied_at']), ts(f['cleared_at'])
        priv['faults'].append({'fault_id': f['fault_id'], 'window': [a, b],
                               'effect_phase': (f.get('effect') or {}).get('stop_reason'),
                               'recovery_phase': (f.get('recovery') or {}).get('criterion'),
                               'executor_recovery_s': ((f.get('recovery') or {}).get('duration_ns') or 0) / 1e9})
    priv['public_window_covers_fault'] = None  # filled in below
    priv['manifest'] = {'episode_id': man.get('episode_id'), 'scenario_shape': man.get('scenario_shape'),
                        'archive_sha256': man.get('archive_sha256'), 'brainview_sha256': man.get('brainview_sha256'),
                        'phase_policy_digest': ph.get('policy_digest')}
    # Observable series over a FIXED public window that does not depend on any phase or recovery instant (API review r1 B1):
    # anchored at the start of the sealed metric export (the runner start, before the world exists) with the executor's fixed
    # length PUBLIC_WINDOW_S (1020 s, sized from the corpus, never adapted per episode). Nothing after it is served.
    summ = json.load(open(os.path.join(d, 'prometheus-export', 'SUMMARY.json')))
    w0 = float(summ['start'])
    w1 = w0 + PUBLIC_WINDOW_S
    covered = max((float(tt) for s in measurement.series(req) for tt, _ in s.get('values') or []), default=w0)
    if covered < w1 or float(summ['end']) < w1:
        raise SystemExit('refused: the sealed export covers %.0f s, less than the fixed public window %d s; publishing a shorter '
                         'window would reveal the runner end' % (covered - w0, PUBLIC_WINDOW_S))
    priv['public_window'] = [w0, w1]
    priv['public_window_covers_fault'] = all(w0 <= fw['window'][0] and fw['window'][1] <= w1 for fw in priv['faults']) if priv['faults'] else True
    series = []
    for t1, x in measurement.windowed(req, w0, w1, step_s, lambda e, a, b: measurement.error_ratio(e, a, b, {'__name__': 'http_requests_total'})):
        series.append([iso(t1), x['value'], x['n']])
    rates = [[iso(t1), x['value']] for t1, x in measurement.windowed(req, w0, w1, step_s, lambda e, a, b: measurement.rate(e, a, b, {'__name__': 'http_requests_total'}))]
    services = sorted({(s.get('metric') or {}).get('service') for s in measurement.series(req) if (s.get('metric') or {}).get('service')})
    health = []
    for svc in services:
        r = measurement.error_ratio(req, w0, w1, {'__name__': 'http_requests_total', 'service': svc})
        health.append({'service_slot': svc, 'error_ratio_window': r['value'], 'requests': r['n']})
    band = (priv.get('baseline_error_band') or {}).get('band')
    symptoms, recovered_at = [], None
    if band:
        above = [t for t, v, n in series if v is not None and v > band[1]]
        if above:
            symptoms.append({'signal': 'error_ratio', 'first_seen': above[0], 'last_seen': above[-1]})
            after = [t for t, v, n in series if t > above[-1] and v is not None and band[0] <= v <= band[1]]
            recovered_at = after[0] if after else None
    observable = {'schema': common.schema('observable-telemetry', 2), 'window': {'start': iso(w0), 'end': iso(w1), 'length_s': PUBLIC_WINDOW_S},
                  'step_s': step_s,
                  'series': [{'name': 'error_ratio', 'unit': 'ratio', 'points': series},
                             {'name': 'request_rate', 'unit': 'per_second', 'points': rates}],
                  'dependency_health': health, 'symptoms': symptoms,
                  'recovery_observations': [{'signal': 'error_ratio', 'returned_to_baseline_at': recovered_at}] if symptoms else []}
    return priv, observable, man


def public_id(store, internal_id):
    """Opaque public experiment id (HMAC of the internal id with a store-private key); mapping kept under private/ (review m6)."""
    import hashlib
    import hmac
    import secrets
    pdir = os.path.join(store, 'private')
    os.makedirs(pdir, exist_ok=True)
    kp = os.path.join(pdir, 'ID-KEY')
    if not os.path.exists(kp):
        fd = os.open(kp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        os.write(fd, secrets.token_hex(32).encode())
        os.close(fd)
    key = open(kp, 'rb').read().strip()
    return 'x-' + hmac.new(key, internal_id.encode(), hashlib.sha256).hexdigest()[:24]


def publish(store, internal_id, public, events, observable, brainview=None):
    """Write the ONLY Brain-served files: experiments/<pid>/{PUBLIC.json, PUBLIC-EVENTS.jsonl, telemetry/OBSERVABLE.json
    [, telemetry/brainview.json]}. Events get their own dense ordinal (review M1). Everything else stays under private/."""
    pid = public_id(store, internal_id)
    xd = os.path.join(store, 'experiments', pid)
    os.makedirs(os.path.join(xd, 'telemetry'), exist_ok=False)
    common.write_once(os.path.join(xd, 'PUBLIC.json'), dict(public, id=pid))
    common.write_once(os.path.join(xd, 'telemetry', 'OBSERVABLE.json'), observable)
    if brainview is not None:
        common.write_once(os.path.join(xd, 'telemetry', 'brainview.json'), brainview)
    with open(os.path.join(xd, 'PUBLIC-EVENTS.jsonl'), 'w') as f:
        for i, ev in enumerate(sorted(events, key=lambda x: x['at']), 1):
            f.write(json.dumps(dict(ev, seq=i), sort_keys=True) + '\n')
    os.chmod(os.path.join(xd, 'PUBLIC-EVENTS.jsonl'), 0o444)
    with open(os.path.join(store, 'private', 'ID-MAP.jsonl'), 'a') as f:
        f.write(json.dumps({'public_id': pid, 'internal_id': internal_id, 'at': common.utcnow()}, sort_keys=True) + '\n')
    return pid


def import_case(root, slot, store, experiment_id=None, source='V1_EVIDENCE'):
    priv, obs, man = measure_root(root, slot)
    xid = experiment_id or ('v1-%s-%s' % (os.path.basename(root.rstrip('/')), slot.lower()))
    pd = os.path.join(store, 'private', xid)
    os.makedirs(pd, exist_ok=False)
    common.write_once(os.path.join(pd, 'MEASUREMENT.json'), common.stamp(dict(priv, source=source, root=root, slot=slot)))
    common.write_once(os.path.join(pd, 'EPISODE.json'), {'schema': common.schema('episode'), 'experiment_id': xid, 'source': source,
                                                         'provenance': {'root': root, 'slot': slot,
                                                                        'archive_sha256': man.get('archive_sha256')}})
    win = obs['window']
    public = {'schema': common.schema('public-experiment'), 'lifecycle_state': 'FINISHED', 'window': win,
              'world_profile': {'profile_id': 'small-sparse', 'version': 1},
              'environment': {'context': 'kind-arena-day9'}, 'factory_auto_remediation': None,
              'factory_auto_remediation_note': 'V1 evidence: executor had no application remediation (restoration only)',
              'source': 'V1_EVIDENCE_MEASURED_BY_V2', 'brainview_sha256': man.get('brainview_sha256')}
    evs = [{'kind': 'WINDOW_OPEN', 'at': win['start'], 'detail': {}}]
    evs += [{'kind': 'SYMPTOM', 'at': s['first_seen'], 'detail': {'signal': s['signal']}} for s in obs['symptoms']]
    evs += [{'kind': 'RECOVERY_OBSERVED', 'at': r['returned_to_baseline_at'], 'detail': {'signal': r['signal']}}
            for r in obs['recovery_observations'] if r['returned_to_baseline_at']]
    evs.append({'kind': 'WINDOW_CLOSE', 'at': win['end'], 'detail': {}})
    pid = publish(store, xid, public, evs, obs)
    return pid, priv


if __name__ == '__main__':
    import argparse
    ap = argparse.ArgumentParser()
    ap.add_argument('root')
    ap.add_argument('slot')
    ap.add_argument('store')
    ap.add_argument('--experiment-id')
    a = ap.parse_args()
    xid, priv = import_case(a.root, a.slot, a.store, a.experiment_id)
    print(json.dumps({'public_id': xid, 'baseline': priv['metrics']['baseline']['error_ratio'],
                      'fault': priv['metrics'].get('fault', {}).get('error_ratio'),
                      'recovery_time': priv.get('recovery_time'), 'faults': priv['faults']}, indent=1))
