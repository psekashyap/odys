"""P6 Brain boundary demo: Brain-safe export, a transparent BASELINE observer, and an OBSERVE/SHADOW connector replay (stdlib only).

THIS IS NOT THE ODYS BRAIN. `baseline_observer` is a deterministic, documented symptom detector used to exercise the Brain
boundary on genuine sealed Factory episodes. It has no model and no learned RCA. Real ODYS Brain integration is unproven.

Pipeline (offline; no cluster, no kubectl, no executor):
  1. export   - the Brain-safe surface only: arena.brainview.v1 from the finalized episode archive, read through the pinned
                release reader (`episode-inspect --brain-safe`, CP6 LocalStore.OpenBrain) or, without it, the brain/brainview.json
                member of an archive whose sha256 matches archive.sha256. The canonical bytes must hash to the sealed dataset
                record's brainview_sha256 (the harness reads ONLY that field of the record; the observer never sees the record).
  2. leakage  - pre-decision structural check over the view: schema, a key allowlist (the json tags of the pinned
                arena/internal/brainview structs), and a forbidden vocabulary (actuator ids, fault parameters, evaluator verdicts,
                journal field names). It needs no episode truth. The truth-specific scan runs only after the seal (decision_eval).
  3. observe  - causal symptom detection over the view alone: per-signal anomalies vs the view's own first BASELINE_S seconds,
                localization over the trace call graph, a symptom-based hypothesis and a recommended action or justified inaction.
  4. seal     - the decision is written once (0444) with its sha256 and a wall-clock sealed_at, BEFORE any truth is read.
  5. connector- the decision is replayed as a brain-request.v1 through the existing connector Engine in OBSERVE and SHADOW, in-process,
                with a temp state dir and an operator config whose executor is disabled. AUTO_RECOVER is refused here outright.

  python3 -I -B factory/baseline_observer.py run --store ROOT --episode EP --work DIR \
      (--expected-brainview-sha256 SHA | --dataset-record FILE) [--inspect BIN]
"""
import argparse
import calendar
import hashlib
import json
import os
import re
import statistics
import subprocess
import sys
import tarfile
import tempfile
import time

HERE = os.path.dirname(os.path.abspath(__file__))
if __name__ == '__main__':
    sys.path.insert(0, os.path.dirname(HERE))
    from factory import common  # noqa: E402
    from factory.connector import approvals as appr, engine as eng, policy as pol, schemas  # noqa: E402
else:
    from . import common
    from .connector import approvals as appr, engine as eng, policy as pol, schemas

OBSERVER = {'id': 'baseline_observer', 'version': '1', 'is_odys_brain': False}
DECISION_SCHEMA = common.schema('baseline-observer-decision')
SEAL_SCHEMA = common.schema('baseline-observer-seal')
BRAINVIEW_SCHEMA = 'arena.brainview.v1'
PRINCIPAL = 'baseline-observer'

# Detection parameters (fixed for every family; not tuned per episode).
BUCKET_S = 15.0        # the arena scrape interval
BASELINE_S = 120.0     # the view's own first 120 s (= arena phase-policy healthy_min_observation)
CONFIRM = 2            # consecutive anomalous buckets to confirm a signal
TRIAGE_S = 30.0        # the decision is taken TRIAGE_S after the first confirmation, on data up to that instant only
CHANGE_LOOKBACK_S = 180.0
MIN_BASELINE_POINTS = 3
MIN_REQ = 5

# json tags of every struct in arena/internal/brainview at the pinned release (c4328fd); a test re-derives them from the source.
BRAINVIEW_KEYS = frozenset('''annotations app arena at attempt available available_replicas cache_hit call_slot completeness conditions
consumer_attempt container containers count covered datastore_slot db_operation decision_id degraded deployment deployments
desired_replicas end endpoint endpoint_index event event_id events exit http_method http_route http_status_code image_id involved
kind kubernetes labels last last_exit_code last_termination_reason latency_ms le logs message_id metadata metrics name object_kind
object_name observed_at op order_id outcome parent_span_id phase pod pods progressing progressing_reason queue_slot ready
ready_replicas reason replicas request_id required restart restart_count revision role rollouts running samples schema_version
service span_id spec start state state_reason status terminated trace_id traces type unavailable unavailable_replicas updated
updated_replicas value waiting window workload'''.split())
FORBIDDEN_KEYS = frozenset(('fault_id', 'fault', 'faults', 'actuator_id', 'actuation', 'params', 'provider_ref', 'provider_kind',
                            'idempotency_key', 'applied_at', 'removed_at', 'cleared_at', 'recovery_mode', 'recovery_intent',
                            'target', 'target_identity_known', 'truth', 'truth_seal', 'label', 'verdict', 'disposition',
                            'fault_manifestation', 'injection', 'world_owner_id', 'bad_variant', 'restore_on_recover'))
FORBIDDEN_VALUE_RE = re.compile(r'\bF-[A-Z][A-Z0-9]*(?:-[A-Z0-9]+)+\b|\bF0[1-9]\b|TRAINABLE|VALID_EPISODE|VALID_EXECUTION|'
                                r'RECOVERY_VERIFIED|CONTROLLER_RECONCILE|CONTROLLER_RECOVER|bad_variant|restore_on_recover|'
                                r'ground.?truth|[Ff]ault|[Ii]nject|[Aa]ctuat')

# kubernetes.rollouts[].image_id (arena brainview Rollout): the only image identity a view carries, an opaque per-episode id
# (HMAC of the digest under a salt the Brain never sees). Anything else shaped like an image reference or digest is a leak.
IMAGE_ID_RE = re.compile(r'img-[0-9a-f]{16}')
# A full image reference is refused in any string of the view: a digest, registry host/repository, repository/name:tag.
IMAGE_LIKE_RE = re.compile(r'sha256:[0-9a-f]{12,}'                                    # a digest
                           r'|\b[a-z0-9-]+(?:\.[a-z0-9-]+)+(?::\d+)?/[a-z0-9._-]+'     # registry host/repository
                           r'|\b[a-z0-9._-]+/[a-z0-9._-]+:[A-Za-z0-9_][A-Za-z0-9_.-]*')  # repository:tag
# A bare name:tag (name:latest, name:1.25) is image identity only where a workload, rollout or container is described
# (IMAGE_FIELDS_RE paths); in log and event text it is ordinary prose ("name:1.25 ratio") and passes.
IMAGE_TAG_RE = re.compile(r'\b[a-z][a-z0-9._-]*:(?:latest|v?\d+(?:\.\d+)+)\b')
IMAGE_FIELDS_RE = re.compile(r'\$\.kubernetes\.(?:pods|deployments|rollouts)\b')

LATENCY = ('http_latency', 'datastore_latency', 'downstream_latency', 'queue_consume_latency', 'queue_delay')
RATES = ('http_error_rate', 'datastore_error_rate', 'downstream_error_rate')
# hypothesis by the dominant signal of the top-ranked root (symptom-based; the observer knows no families)
SIGNAL_CLASS = {'datastore_latency': 'DATASTORE_DEPENDENCY_DEGRADATION', 'datastore_error_rate': 'DATASTORE_DEPENDENCY_DEGRADATION',
                'queue_delay': 'QUEUE_CONSUMER_LAG', 'queue_consume_latency': 'QUEUE_CONSUMER_LAG', 'queue_depth': 'QUEUE_CONSUMER_LAG',
                'http_error_rate': 'SERVICE_ERROR_RATE', 'downstream_error_rate': 'SERVICE_ERROR_RATE',
                'http_latency': 'SERVICE_LATENCY', 'downstream_latency': 'SERVICE_LATENCY'}
SIGNAL_PRIORITY = ('datastore_latency', 'datastore_error_rate', 'queue_delay', 'queue_consume_latency', 'queue_depth',
                   'http_error_rate', 'http_latency', 'downstream_error_rate', 'downstream_latency')
RESTART_REASONS = ('BackOff', 'Unhealthy', 'Failed', 'OOMKilling', 'Killing')


class Refused(RuntimeError):
    pass


def ts(s):
    """RFC 3339 UTC (optional fraction, any precision) -> float seconds."""
    m = re.fullmatch(r'(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(\.\d+)?Z', s)
    if not m:
        raise ValueError('not a UTC timestamp: %r' % s)
    return calendar.timegm(time.strptime(m.group(1), '%Y-%m-%dT%H:%M:%S')) + float(m.group(2) or 0)


def iso(t):
    return time.strftime('%Y-%m-%dT%H:%M:%S', time.gmtime(int(t))) + ('%.3fZ' % (t - int(t)))[1:]


def canonical_view_bytes(view):
    """The arena canonical serialization (Go Marshal: compact, input order, no HTML escaping)."""
    return json.dumps(view, separators=(',', ':'), ensure_ascii=False).encode()


# ------------------------------------------------------------------------------------------------------------ 1. export
def expected_from_dataset(path):
    """Read ONLY brainview_sha256 / archive_sha256 / episode_id from the sealed dataset record (the rest is evaluator-side)."""
    with open(path) as f:
        rec = json.load(f)
    return {k: rec.get(k) for k in ('episode_id', 'brainview_sha256', 'archive_sha256')}


def export_brain_safe(store_root, episode_id, expected_sha256, inspect_bin=None, expected_archive_sha256=None):
    """(view, provenance). Refuses unless the Brain-safe bytes hash to expected_sha256."""
    if not re.fullmatch(r'[0-9a-f]{64}', str(expected_sha256)):
        raise Refused('expected brainview sha256 is required')
    adir = os.path.join(store_root, 'episodes', episode_id)
    with open(os.path.join(adir, 'archive.sha256')) as f:
        recorded = f.read().split()[0]
    actual = common.sha256_file(os.path.join(adir, 'archive.tar.zst'))
    prov = {'episode_id': episode_id, 'archive_sha256': actual, 'archive_sha256_recorded': recorded,
            'archive_sha256_expected': expected_archive_sha256}
    if actual != recorded or (expected_archive_sha256 and actual != expected_archive_sha256):
        raise Refused('archive sha256 mismatch')
    if inspect_bin:
        p = subprocess.run([inspect_bin, '--brain-safe', store_root, episode_id], capture_output=True, timeout=600)
        if p.returncode != 0:
            raise Refused('episode-inspect --brain-safe failed: %s' % p.stderr.decode(errors='replace').strip()[:200])
        out = json.loads(p.stdout)
        if out.get('mode') != 'brain-safe' or out.get('episode_id') != episode_id or set(out) != {'mode', 'episode_id', 'brain_view'}:
            raise Refused('unexpected episode-inspect output shape')
        view = out['brain_view']
        prov['reader'] = 'episode-inspect --brain-safe (CP6 LocalStore.OpenBrain)'
    else:
        view = _brainview_member(os.path.join(adir, 'archive.tar.zst'))
        prov['reader'] = 'archive member brain/brainview.json (zstd tar, archive sha256 verified)'
    sha = hashlib.sha256(canonical_view_bytes(view)).hexdigest()
    prov.update(brainview_sha256=sha, brainview_sha256_expected=expected_sha256)
    if sha != expected_sha256:
        raise Refused('brainview sha256 %s does not match the sealed record %s' % (sha[:12], expected_sha256[:12]))
    return view, prov


def _brainview_member(archive):
    with tempfile.TemporaryDirectory() as d:
        p = subprocess.run(['zstd', '-q', '-d', '-c', archive], capture_output=True, timeout=600)
        if p.returncode != 0:
            raise Refused('zstd failed')
        tp = os.path.join(d, 'a.tar')
        with open(tp, 'wb') as f:
            f.write(p.stdout)
        with tarfile.open(tp) as t:
            m = t.getmember('brain/brainview.json')  # the Brain-safe member only; nothing else is read
            return json.load(t.extractfile(m))


# ------------------------------------------------------------------------------------------------------------ 2. leakage
def leakage_precheck(view):
    """Problems ([] = clean). Structural, truth-free: schema, key allowlist, forbidden keys and vocabulary, no full image
    reference anywhere and no bare name:tag in a workload, rollout or container field, and an image_id only in its opaque
    shape."""
    p, stats = [], {'keys': 0, 'strings': 0}
    if not isinstance(view, dict) or view.get('schema_version') != BRAINVIEW_SCHEMA:
        return ['schema_version is not %s' % BRAINVIEW_SCHEMA], stats
    if set(view) != {'schema_version', 'window', 'completeness', 'logs', 'metrics', 'traces', 'kubernetes'}:
        p.append('top-level keys differ from the brainview contract: %s' % sorted(view))

    def walk(x, path):
        if isinstance(x, dict):
            for k, v in x.items():
                stats['keys'] += 1
                if k in FORBIDDEN_KEYS:
                    p.append('forbidden key %s at %s' % (k, path))
                elif k not in BRAINVIEW_KEYS:
                    p.append('key %s at %s is not in the brainview allowlist' % (k, path))
                elif k == 'image_id' and not (isinstance(v, str) and IMAGE_ID_RE.fullmatch(v)):
                    p.append('image_id at %s is not an opaque image id (img- and 16 hex digits)' % path)
                walk(v, path + '.' + k)
        elif isinstance(x, list):
            for v in x:
                walk(v, path + '[]')
        elif isinstance(x, str):
            stats['strings'] += 1
            m = FORBIDDEN_VALUE_RE.search(x)
            if m:
                p.append('forbidden token %r at %s' % (m.group(0), path))
            m = IMAGE_LIKE_RE.search(x) or (IMAGE_FIELDS_RE.match(path) and IMAGE_TAG_RE.search(x))
            if m:
                p.append('image-like string %r at %s' % (m.group(0), path))
    walk(view, '$')
    return sorted(set(p))[:50], stats


# ------------------------------------------------------------------------------------------------------------ 3. observe
def _signals(view, t0):
    """{signal key tuple: {bucket: value}} from the view's metrics and traces."""
    def bucket(t):
        return int((t - t0) // BUCKET_S)

    def deltas(series):
        out, prev = {}, None
        for s in sorted(series['samples'], key=lambda s: s['at']):
            v = s['value']
            if prev is not None:
                b = bucket(ts(s['at']))
                out[b] = out.get(b, 0.0) + (v - prev if v >= prev else v)  # counter reset -> the new value
            prev = v
        return out

    acc = {}

    def add(key, b, num, den):
        n, d = acc.setdefault(key, {}).get(b, (0.0, 0.0))
        acc[key][b] = (n + num, d + den)
    pairs = {}
    gauges = {}
    for m in view['metrics']:
        name, svc = m['name'], m.get('service')
        if not svc:
            continue
        if name == 'http_requests_total':
            err = str(m.get('status', '')).startswith('5')
            for b, d in deltas(m).items():
                add(('http_error_rate', svc), b, d if err else 0.0, d)
        elif name in ('datastore_ops_total', 'downstream_calls_total'):
            sig = 'datastore_error_rate' if name.startswith('datastore') else 'downstream_error_rate'
            dep = (m.get('datastore_slot'), m.get('kind')) if sig.startswith('datastore') else (m.get('call_slot'),)
            bad = m.get('outcome') not in ('ok', 'success')
            for b, d in deltas(m).items():
                add((sig, svc) + dep, b, d if bad else 0.0, d)
        elif name.endswith('_seconds_sum') or name.endswith('_seconds_count'):
            base = name.rsplit('_', 1)[0]
            sig = {'http_request_duration_seconds': 'http_latency', 'datastore_duration_seconds': 'datastore_latency',
                   'downstream_duration_seconds': 'downstream_latency',
                   'queue_consume_duration_seconds': 'queue_consume_latency'}.get(base)
            if not sig:
                continue
            dep = {'http_latency': (), 'datastore_latency': (m.get('datastore_slot'), m.get('kind')),
                   'downstream_latency': (m.get('call_slot'),), 'queue_consume_latency': (m.get('queue_slot'),)}[sig]
            for b, d in deltas(m).items():
                k = (sig, svc) + dep
                s_, c_ = pairs.setdefault(k, {}).get(b, (0.0, 0.0))
                pairs[k][b] = (s_ + d, c_) if name.endswith('_sum') else (s_, c_ + d)
        elif name == 'queue_depth':
            for s in m['samples']:
                gauges.setdefault(('queue_depth', svc, m.get('queue_slot')), {})[bucket(ts(s['at']))] = float(s['value'])
    out = {}
    for k, bs in acc.items():
        out[k] = {b: n / d for b, (n, d) in bs.items() if d >= MIN_REQ}
    for k, bs in pairs.items():
        out[k] = {b: s_ / c_ for b, (s_, c_) in bs.items() if c_ >= (MIN_REQ if k[0] == 'http_latency' else 3)}
    out.update(gauges)
    # trace-derived queue delay: CONSUMER span start - its PRODUCER parent start, per consumer service and queue slot
    by_id = {s['span_id']: s for s in view['traces']}
    qd = {}
    for s in view['traces']:
        par = by_id.get(s.get('parent_span_id'))
        if s.get('kind') == 'CONSUMER' and par and par.get('kind') == 'PRODUCER':
            k = ('queue_delay', s['service'], s.get('queue_slot'))
            b = bucket(ts(s['end']))  # a span is observable once it ends
            sm, n = qd.setdefault(k, {}).get(b, (0.0, 0))
            qd[k][b] = (sm + max(0.0, ts(s['start']) - ts(par['start'])), n + 1)
    for k, bs in qd.items():
        out[k] = {b: sm / n for b, (sm, n) in bs.items()}
    return out


def _confirm(key, series, nb_base, last_bucket):
    base = [series[b] for b in sorted(series) if 0 <= b < nb_base]
    if len(base) < MIN_BASELINE_POINTS:
        return None
    mu, sd = statistics.fmean(base), statistics.pstdev(base)
    kind = key[0]

    def anomalous(v):
        if kind in RATES:
            return v >= mu + max(0.05, 3 * sd)
        if kind == 'queue_depth':
            return v >= mu + max(10.0, 3 * sd)
        return v >= max(2.0 * mu, mu + 3 * sd) and v - mu >= 0.010
    run = []
    for b in range(nb_base, last_bucket + 1):
        if b in series and anomalous(series[b]):
            run.append(b)
            if len(run) == CONFIRM:
                vals = [series[x] for x in run]
                return {'signal': kind, 'service': key[1], 'dependency': [x for x in key[2:] if x is not None],
                        'onset_bucket': run[0], 'confirm_bucket': run[-1], 'baseline_mean': round(mu, 6),
                        'baseline_stdev': round(sd, 6), 'values': [round(v, 6) for v in vals],
                        'severity': round(max(vals) / mu, 3) if mu > 0 else None}
        else:
            run = []
    return None


def _edges(view, until):
    by_id = {s['span_id']: s for s in view['traces']}
    e = set()
    for s in view['traces']:
        par = by_id.get(s.get('parent_span_id'))
        if par and par['service'] != s['service'] and ts(s['end']) <= until:
            e.add((par['service'], s['service']))
    return e


def _workload_of(kind, name):
    if kind == 'Deployment':
        return name
    if kind == 'ReplicaSet':
        return name.rsplit('-', 1)[0]
    if kind == 'Pod':
        return name.rsplit('-', 2)[0]
    return None


def observe(view):
    """The baseline observer. Input: a BrainView ONLY. Output: an unsealed decision record (deterministic)."""
    t0, t_end = ts(view['window']['start']), ts(view['window']['end'])
    nb_base = int(BASELINE_S // BUCKET_S)
    last = int((t_end - t0) // BUCKET_S)
    params = {'bucket_s': BUCKET_S, 'baseline_s': BASELINE_S, 'confirm_buckets': CONFIRM, 'triage_s': TRIAGE_S,
              'change_lookback_s': CHANGE_LOOKBACK_S, 'min_requests': MIN_REQ}
    sig = _signals(view, t0)
    confirmed = []
    for k in sorted(sig, key=lambda k: tuple(str(x) for x in k)):
        c = _confirm(k, sig[k], nb_base, last)
        if c:
            c['confirmed_at'] = iso(t0 + (c['confirm_bucket'] + 1) * BUCKET_S)
            c['onset_at'] = iso(t0 + (c['onset_bucket'] + 1) * BUCKET_S)  # end of the first anomalous interval (its sample)
            confirmed.append(c)
    rec = {'schema': DECISION_SCHEMA, 'observer': OBSERVER, 'parameters': params, 'window': view['window'],
           'baseline_window': {'start': view['window']['start'], 'end': iso(t0 + BASELINE_S)},
           'completeness': {k: v.get('status') for k, v in view['completeness'].items()},
           'signals_assessed': len(sig), 'inputs_read': ['brain_view']}
    if not confirmed:
        return dict(rec, detection={'detected': False, 'detected_at': None, 'decided_at': view['window']['end']}, signals=[],
                    suspected_services=[], hypothesis={'class': 'NO_ANOMALY', 'evidence': []},
                    recommendation={'kind': 'no_action', 'action': None, 'target': None,
                                    'justification': 'no signal deviated from the view\'s own baseline window'},
                    confidence=0.6)
    detected = min(ts(c['confirmed_at']) for c in confirmed)
    decided = min(detected + TRIAGE_S, t_end)
    use = [c for c in confirmed if ts(c['confirmed_at']) <= decided]
    edges = _edges(view, decided)
    callees = {}
    for a, b in edges:
        callees.setdefault(a, set()).add(b)
    anomalous = sorted({c['service'] for c in use})
    roots = [s for s in anomalous if not (callees.get(s, set()) & set(anomalous))] or anomalous

    def rank(s):
        cs = [c for c in use if c['service'] == s]
        return (min(c['onset_bucket'] for c in cs), -len(cs), s)
    roots.sort(key=rank)
    events = [e for e in view['kubernetes'].get('events', []) if ts(e['at']) <= decided]
    first_onset = min(ts(c['onset_at']) for c in use)
    changes = sorted({(e['at'], _workload_of(e['object_kind'], e['object_name'])) for e in events
                      if e['object_kind'] == 'Deployment' and e['reason'] == 'ScalingReplicaSet'
                      and ts(e['at']) >= first_onset - CHANGE_LOOKBACK_S})
    changed = [w for _, w in changes if w in anomalous]
    restarts = sorted({_workload_of(e['object_kind'], e['object_name']) for e in events if e['reason'] in RESTART_REASONS
                       and ts(e['at']) >= t0 + BASELINE_S and not any(w == _workload_of(e['object_kind'], e['object_name'])
                                                                      and abs(ts(a) - ts(e['at'])) <= 30 for a, w in changes)})
    top = roots[0]
    top_sigs = sorted((c for c in use if c['service'] == top), key=lambda c: SIGNAL_PRIORITY.index(c['signal']))
    evidence = ['%s %s%s onset %s (%s)' % (c['signal'], c['service'], ('[%s]' % '/'.join(c['dependency'])) if c['dependency'] else '',
                                          c['onset_at'], 'x%s baseline' % c['severity'] if c['severity'] else 'baseline 0')
                for c in top_sigs]
    if changed:
        w = changed[0]
        suspected = [w] + [s for s in roots if s != w]
        hyp = 'CHANGE_INDUCED_REGRESSION'
        evidence = ['Deployment %s rollout (ScalingReplicaSet) at %s precedes the symptoms' % (w, [a for a, x in changes if x == w][0])] \
            + evidence
        recm = {'kind': 'remediate', 'action': {'type': 'rollback', 'params': {}}, 'target': w,
                'justification': 'symptoms began after a rollout of %s: undo the change' % w}
    elif top in restarts:
        suspected, hyp = roots, 'POD_RESTART_INSTABILITY'
        recm = {'kind': 'escalate_only', 'action': {'type': 'escalate', 'params': {'severity': 'ticket',
                'summary': 'pod restarts on %s; the controller restores pods, no application action recommended' % top}},
                'target': top, 'justification': 'the workload controller already restarts pods (platform self-heal); a manual '
                'restart would not address the cause'}
    else:
        suspected, hyp = roots, SIGNAL_CLASS[top_sigs[0]['signal']]
        if hyp == 'DATASTORE_DEPENDENCY_DEGRADATION':
            dep = top_sigs[0]['dependency']
            recm = {'kind': 'escalate_only', 'action': {'type': 'escalate', 'params': {'severity': 'ticket',
                    'summary': '%s datastore %s degraded; no application-level remediation' % (top, '/'.join(dep))}},
                    'target': top, 'justification': 'the degraded component is a datastore dependency of %s; restarting or '
                    'rolling back the caller does not restore it (justified inaction, escalate)' % top}
        else:
            recm = {'kind': 'remediate', 'action': {'type': 'restart', 'params': {}}, 'target': top,
                    'justification': '%s is the deepest anomalous service on the call graph (%s)' % (top, hyp)}
    conf = 0.35 + 0.1 * min(3, len(top_sigs)) + (0.2 if changed else 0.0) + (0.1 if len(roots) == 1 else 0.0)
    return dict(rec, detection={'detected': True, 'detected_at': iso(detected), 'decided_at': iso(decided),
                                'first_signal': sorted(confirmed, key=lambda c: (c['confirmed_at'], c['service']))[0]['signal']},
                signals=sorted(use, key=lambda c: (c['onset_bucket'], c['service'], c['signal'])),
                anomalous_services=anomalous, call_graph_edges=len(edges), change_events=[list(x) for x in changes],
                suspected_services=suspected[:5], hypothesis={'class': hyp, 'evidence': evidence[:10]},
                recommendation=recm, confidence=round(min(conf, 0.95), 2))


# ------------------------------------------------------------------------------------------------------------ 4. seal
def seal(decision, episode_id, brainview_sha256, work, clock=time.time):
    """Write DECISION.json (0444) and SEAL.json (0444) once. Returns the seal record."""
    d = common.stamp(dict(decision, episode_id=episode_id, brainview_sha256=brainview_sha256))
    dsha = common.write_once(os.path.join(work, 'DECISION.json'), d)
    s = common.stamp({'schema': SEAL_SCHEMA, 'episode_id': episode_id, 'brainview_sha256': brainview_sha256,
                      'decision_file_sha256': dsha, 'decision_content_sha256': d['content_sha256'], 'sealed_at': iso(clock()),
                      'sealed_at_ts': clock(), 'truth_read_before_seal': False})
    common.write_once(os.path.join(work, 'SEAL.json'), s)
    return s


# ------------------------------------------------------------------------------------------------------------ 5. connector
class _NoExecutor:
    calls = 0

    def __call__(self, cfg, escalation_dir):
        _NoExecutor.calls += 1
        raise eng.EngineRefused('P6 replay: no executor exists in this harness')


def brain_request(decision, mode, now):
    if mode not in ('OBSERVE', 'SHADOW'):
        raise Refused('the P6 replay never requests %s' % mode)
    r = decision['recommendation']
    if r['action'] is None:
        return None
    ep = decision['episode_id']
    did = 'bo-%s-%s' % (ep, mode.lower())
    return {'schema': schemas.REQUEST_SCHEMA, 'decision_id': did, 'issued_at': schemas.iso(now),
            'correlation': {'experiment_id': ep, 'incident_id': 'inc-%s' % decision['hypothesis']['class'].lower().replace('_', '-')[:60]},
            'requested_mode': mode, 'action': r['action'],
            'target': {'namespace': 'arena-%s' % ep, 'workload': {'kind': 'deployment', 'name': r['target']}},
            'evidence_ref': 'brainview:sha256:%s#decision:%s' % (decision['brainview_sha256'], decision['content_sha256']),
            'authorization_context': {'principal': PRINCIPAL}, 'ttl_s': 300, 'idempotency_key': 'idem-' + did}


def replay_env(d):
    """The replay's own environment, never the operator's: the repository policy with its switch held at auto, so the effective
    mode is exactly the requested OBSERVE or SHADOW (a request only lowers it; AUTO_RECOVER is refused before and would still
    need governed authority and an executor, neither of which a replay has), and an approvals root inside the replay dir."""
    return {pol.POLICY_ENV: pol.DEFAULT_PATH, pol.local_env.REMEDIATION_MODE_ENV: pol.local_env.REMEDIATION_MODE_AUTO,
            appr.ROOT_ENV: os.path.join(d, 'approvals')}


def connector_replay(decision, mode, work, clock=time.time):
    """Drive the existing connector Engine in-process. Returns the replay record (also written to CONNECTOR-<mode>.json)."""
    if mode not in ('OBSERVE', 'SHADOW'):
        raise Refused('AUTO_RECOVER is never enabled by the P6 harness')
    d = os.path.join(work, 'connector-%s' % mode.lower())
    os.makedirs(d, mode=0o700)
    cfg = os.path.join(d, 'connector.json')
    fd = os.open(cfg, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, 'w') as f:
        json.dump({'schema': eng.CONFIG_SCHEMA, 'principal': PRINCIPAL, 'executor': {}}, f)   # no executor is bound
    noexec = _NoExecutor()
    before = _NoExecutor.calls
    conflicts = eng.Conflicts(v1_lock=os.path.join(d, 'none-v1.lock'), v2_lock=os.path.join(d, 'none-v2.lock'),
                              v2_store=os.path.join(d, 'none-v2store'), lock_holders=lambda p: [])
    e = eng.Engine(os.path.join(d, 'state'), cfg, cluster=None, executor_factory=noexec, conflicts=conflicts, clock=clock,
                   env=replay_env(d))
    try:
        req = brain_request(decision, mode, clock())
        resp = e.handle(req, PRINCIPAL) if req else None
        mode_view = e.mode()
    finally:
        e.close()
    audit_path = os.path.join(d, 'state', 'AUDIT.jsonl')
    audit = eng.verify_audit(audit_path) if os.path.exists(audit_path) else {'ok': True, 'entries': 0, 'errors': []}
    kinds = []
    if os.path.exists(audit_path):
        with open(audit_path) as f:
            kinds = [json.loads(x)['kind'] for x in f]
    rec = {'mode': mode, 'request': req, 'response': resp, 'engine_mode': mode_view, 'audit_ok': audit['ok'],
           'audit_entries': audit['entries'], 'audit_kinds': kinds, 'executor_factory_calls': _NoExecutor.calls - before,
           'executed': bool(resp and resp.get('execution_record')) or 'EXECUTION_STARTED' in kinds,
           'note': 'no request: the decision recommends no action' if req is None else
                   'experiment-safety cleanup is the Factory\'s own (lifecycle CLEANUP); this replay is application remediation only'}
    common.write_once(os.path.join(work, 'CONNECTOR-%s.json' % mode), rec)
    return rec


# ------------------------------------------------------------------------------------------------------------ run
def run(store_root, episode_id, work, expected_sha256, inspect_bin=None, expected_archive_sha256=None, clock=time.time):
    os.makedirs(work, mode=0o700, exist_ok=True)
    if os.path.exists(os.path.join(work, 'SEAL.json')):
        raise Refused('%s already holds a sealed decision' % work)
    view, prov = export_brain_safe(store_root, episode_id, expected_sha256, inspect_bin, expected_archive_sha256)
    problems, stats = leakage_precheck(view)
    pre = {'method': 'structural (truth-free): schema_version, top-level keys, key allowlist = pinned brainview json tags, '
                     'forbidden keys, forbidden value vocabulary regex', 'regex': FORBIDDEN_VALUE_RE.pattern,
           'forbidden_keys': sorted(FORBIDDEN_KEYS), 'problems': problems, 'stats': stats, 'ok': not problems}
    common.write_once(os.path.join(work, 'EXPORT.json'), dict(prov, leakage_precheck=pre))
    if problems:
        raise Refused('leakage precheck failed: %s' % problems[:3])
    decision = observe(view)
    s = seal(decision, episode_id, prov['brainview_sha256'], work, clock)
    with open(os.path.join(work, 'DECISION.json')) as f:
        sealed = json.load(f)
    reps = {m: connector_replay(sealed, m, work, clock) for m in ('OBSERVE', 'SHADOW')}
    return {'export': prov, 'leakage_precheck': pre, 'decision': sealed, 'seal': s, 'connector': reps}


# ------------------------------------------------------------------------------------------------------------ 6. odys.decision.v2
# Adapter: the baseline observer's decision -> odys.decision.v2 + odys.investigation.trace.v1 (contracts/), so the independent
# evaluator runs on genuine evidence before the Level 3 Brain lands. The adapter reads the BrainView ONLY (to cite JSON pointers into
# it) and the observer's decision; it never reads truth. Honest limits, stated in every record:
#   - the observer runs no investigation: the trace has zero rounds (termination NO_FURTHER_QUERIES), so there is no hypothesis
#     trajectory to score;
#   - competing hypotheses are the observer's ranked root services, each with the class of its own dominant signal; priors are
#     uniform, the leading posterior is the observer's confidence and the rest share the remainder (no learned calibration);
#   - "no anomaly" has no incident: incident.opened_at = decided_at = window end, outcome NO_ACTION_NEEDED, one UNKNOWN hypothesis;
#   - policy is the named brain-side PRECHECK below (vocabulary + mode only); execution governance is governance.py's verdict.
V2_DECISION, V2_TRACE = 'odys.decision.v2', 'odys.investigation.trace.v1'
SEAL_METHOD_V2 = 'sha256-canonical-json-without-seal'
# observer class -> odys.decision.v2 mechanism; a datastore class is refined by the degraded datastore kind (fixed, not tuned)
CLASS_MECHANISM = {'CHANGE_INDUCED_REGRESSION': 'BAD_DEPLOY', 'POD_RESTART_INSTABILITY': 'POD_CRASH', 'SERVICE_LATENCY': 'LATENCY',
                   'SERVICE_ERROR_RATE': 'ERROR_RATE', 'QUEUE_CONSUMER_LAG': 'QUEUE_CONSUMER_SLOWDOWN',
                   'DATASTORE_DEPENDENCY_DEGRADATION': 'UNKNOWN', 'NO_ANOMALY': 'UNKNOWN'}
DATASTORE_MECHANISM = {'redis': 'CACHE_LATENCY', 'minio': 'OBJECT_STORE_LATENCY', 'postgres': 'DB_LOCK_CONTENTION'}
SIGNAL_METRIC = {'http_error_rate': 'http_requests_total', 'datastore_error_rate': 'datastore_ops_total',
                 'downstream_error_rate': 'downstream_calls_total', 'http_latency': 'http_request_duration_seconds_sum',
                 'datastore_latency': 'datastore_duration_seconds_sum', 'downstream_latency': 'downstream_duration_seconds_sum',
                 'queue_consume_latency': 'queue_consume_duration_seconds_sum', 'queue_depth': 'queue_depth'}
PRECHECK = {'policy_id': 'baseline-observer-precheck', 'version': 1,
            'rules': ['action kind is in the connector ACTIONS vocabulary', 'decision mode is SHADOW (never AUTO_RECOVER)',
                      'no execution: governance.py decides TTL, dedup, budgets, cooldowns and human approval independently']}


def _seal_v2(rec):
    out = {k: v for k, v in rec.items() if k != 'seal'}
    out['seal'] = {'method': SEAL_METHOD_V2, 'content_sha256': common.sha256_obj(out)}
    return out


def _signal_pointer(view, c):
    """A JSON pointer into the view for a confirmed signal: the matching series' first sample at or after the onset, or a trace."""
    on = ts(c['onset_at'])
    if c['signal'] == 'queue_delay':
        by_id = {s['span_id']: s for s in view['traces']}
        for i, s in enumerate(view['traces']):
            par = by_id.get(s.get('parent_span_id'))
            if s.get('kind') == 'CONSUMER' and s['service'] == c['service'] and par and par.get('kind') == 'PRODUCER' \
                    and (not c['dependency'] or s.get('queue_slot') == c['dependency'][0]) and ts(s['end']) >= on - BUCKET_S:
                return '/traces/%d' % i
        return None
    name, dep = SIGNAL_METRIC[c['signal']], c['dependency']
    best = None
    for i, m in enumerate(view['metrics']):
        if m['name'] != name or m.get('service') != c['service']:
            continue
        if c['signal'].startswith('datastore') and dep and (m.get('datastore_slot'), m.get('kind')) != tuple(dep[:2]):
            continue
        if c['signal'].startswith('downstream') and dep and m.get('call_slot') != dep[0]:
            continue
        if c['signal'] in ('queue_consume_latency', 'queue_depth') and dep and m.get('queue_slot') != dep[0]:
            continue
        if c['signal'] == 'http_error_rate' and best is not None and not str(m.get('status', '')).startswith('5'):
            continue
        k = next((j for j, s in enumerate(m['samples']) if ts(s['at']) >= on - BUCKET_S), None)
        if k is not None:
            best = '/metrics/%d/samples/%d' % (i, k)
            if c['signal'] != 'http_error_rate' or str(m.get('status', '')).startswith('5'):
                return best
    return best


def _class_of(sigs):
    s = sorted(sigs, key=lambda c: SIGNAL_PRIORITY.index(c['signal']))[0]
    cls = SIGNAL_CLASS[s['signal']]
    mech = DATASTORE_MECHANISM.get((s['dependency'] + [None, None])[1], 'UNKNOWN') if cls == 'DATASTORE_DEPENDENCY_DEGRADATION' \
        else CLASS_MECHANISM[cls]
    return cls, mech


def _pods(view, name):
    reps = [d.get('desired_replicas') for d in view['kubernetes'].get('deployments', []) if d.get('workload') == name]
    if reps and isinstance(reps[0], int) and reps[0] > 0:
        return reps[0]
    n = len({p['pod'] for p in view['kubernetes'].get('pods', []) if p.get('workload') == name})
    return n or 1


def to_decision_v2(decision, view, brainview_sha256, episode_ref, source_git_sha, data_state='REPLAY'):
    """(decision_v2, trace_v1), both sealed. decision = observe(view) output (sealed or not). Reads the view only."""
    det = decision['detection']
    ev, claims = [], []

    def add_ev(kind, ptr, summary):
        eid = 'ev-%d' % (len(ev) + 1)
        ev.append({'evidence_id': eid, 'kind': kind, 'source_sha256': brainview_sha256, 'json_pointer': ptr, 'summary': summary[:300]})
        return eid
    decided = det['decided_at']
    hyps, cands = [], []
    if not det['detected']:
        e0 = add_ev('METRIC', '/metrics', 'no signal deviated from the view\'s own baseline window (%s .. %s)'
                    % (decision['baseline_window']['start'], decision['baseline_window']['end']))
        opened, trig = decided, [e0]
        hyps.append({'hypothesis_id': 'h-none', 'statement': 'no anomaly in the observed window', 'mechanism': 'UNKNOWN',
                     'suspected_component': 'none', 'prior': 1.0, 'posterior': 1.0, 'status': 'UNRESOLVED',
                     'supporting_evidence_ids': [e0], 'contradicting_evidence_ids': []})
        claims.append({'claim': 'no signal deviated from its baseline', 'evidence_ids': [e0]})
        outcome = {'kind': 'NO_ACTION_NEEDED', 'selected_action_id': None, 'refusal_reason': None}
    else:
        opened = det['detected_at']
        sig_ev = {}
        for c in decision['signals']:
            ptr = _signal_pointer(view, c)
            if ptr is None:
                continue
            key = (c['signal'], c['service'], tuple(c['dependency']))
            sig_ev[key] = add_ev('TRACE' if ptr.startswith('/traces') else 'METRIC', ptr, '%s %s%s anomalous from %s: %s vs baseline '
                                 'mean %s' % (c['signal'], c['service'], ('[%s]' % '/'.join(c['dependency'])) if c['dependency'] else '',
                                             c['onset_at'], c['values'], c['baseline_mean']))
        first = sorted(decision['signals'], key=lambda c: (c['confirmed_at'], c['service']))
        trig = [sig_ev[k] for k in ((c['signal'], c['service'], tuple(c['dependency'])) for c in first) if k in sig_ev][:1]
        if not trig:  # no series pointer found for any confirmed signal: cite the metrics plane, honestly unspecific
            trig = [add_ev('METRIC', '/metrics', 'confirmed signals %s (no single series pointer resolved)'
                           % sorted({c['signal'] for c in decision['signals']}))]
        events = view['kubernetes'].get('events', [])
        change_ev = {}
        for at, w in decision.get('change_events', []):
            j = next((i for i, e in enumerate(events) if e['at'] == at and e['reason'] == 'ScalingReplicaSet'
                      and _workload_of(e['object_kind'], e['object_name']) == w), None)
            if j is not None and w not in change_ev:
                change_ev[w] = add_ev('K8S_STATUS', '/kubernetes/events/%d' % j, 'Deployment %s rollout (ScalingReplicaSet) at %s'
                                      % (w, at))
        sus = decision['suspected_services']
        cls_top = decision['hypothesis']['class']
        n = len(sus)
        conf = decision['confidence']
        for r, s in enumerate(sus):
            sigs = [c for c in decision['signals'] if c['service'] == s]
            sup = [sig_ev[(c['signal'], c['service'], tuple(c['dependency']))] for c in sigs
                   if (c['signal'], c['service'], tuple(c['dependency'])) in sig_ev][:5]
            if r == 0 and cls_top in ('CHANGE_INDUCED_REGRESSION', 'POD_RESTART_INSTABILITY'):
                cls, mech = cls_top, CLASS_MECHANISM[cls_top]
                if s in change_ev:
                    sup = [change_ev[s]] + sup
            elif sigs:
                cls, mech = _class_of(sigs)
            else:
                cls, mech = cls_top, CLASS_MECHANISM.get(cls_top, 'UNKNOWN')
            if not sup:
                sup = trig[:]
            hyps.append({'hypothesis_id': 'h-%d' % (r + 1), 'statement': '%s: %s (observer rank %d of %d)' % (s, cls, r + 1, n),
                         'mechanism': mech, 'suspected_component': s, 'prior': round(1.0 / n, 6),
                         'posterior': round(conf if r == 0 else (1 - conf) / (n - 1), 6),
                         'status': 'LEADING' if r == 0 else 'SUPPORTED', 'supporting_evidence_ids': sup,
                         'contradicting_evidence_ids': []})
        claims.append({'claim': '%s is the leading root: %s' % (sus[0], cls_top), 'evidence_ids': hyps[0]['supporting_evidence_ids']})
        if sus[0] in change_ev:
            claims.append({'claim': 'a rollout of %s precedes the symptoms' % sus[0], 'evidence_ids': [change_ev[sus[0]]]})
        rec = decision['recommendation']
        a = rec['action']
        if a is None:
            outcome = {'kind': 'NO_ACTION_NEEDED', 'selected_action_id': None, 'refusal_reason': None}
        else:
            kind = a['type']
            br = {'services': 0, 'pods': 0} if kind == 'escalate' else {'services': 1, 'pods': _pods(view, rec['target'])}
            cands.append({'action_id': 'a-1', 'kind': kind, 'target': 'deployment/%s' % rec['target'], 'params': dict(a.get('params') or {}),
                          'addresses_hypothesis_ids': ['h-1'], 'blast_radius': br, 'reversible': kind != 'load_shed',
                          'status': 'SELECTED', 'rejection_reason': None})
            outcome = {'kind': 'RECOMMEND', 'selected_action_id': 'a-1', 'refusal_reason': None}
    trace_id, did = 'tr-bo-%s' % episode_ref, 'dec-bo-%s' % episode_ref
    trace = _seal_v2({'schema': V2_TRACE, 'trace_id': trace_id, 'incident_id': 'inc-bo-%s' % episode_ref, 'decision_id': did,
                      'data_state': data_state, 'budget': {'max_rounds': 1, 'max_queries': 1, 'max_wall_s': 1, 'read_only': True},
                      'rounds': [], 'termination': 'NO_FURTHER_QUERIES', 'started_at': decided, 'ended_at': decided})
    conf = decision['confidence']
    grade = 'STRONG' if conf >= 0.8 else 'MODERATE' if conf >= 0.6 else 'WEAK'
    d = {'schema': V2_DECISION, 'decision_id': did, 'data_state': data_state, 'mode': 'SHADOW',
         'brain': {'name': 'baseline-observer', 'version': OBSERVER['version'], 'source_git_sha': source_git_sha},
         'incident': {'incident_id': 'inc-bo-%s' % episode_ref, 'episode_ref': episode_ref, 'opened_at': opened,
                      'trigger_evidence_ids': trig or [ev[0]['evidence_id']]},
         'inputs': {'brainview_sha256': brainview_sha256, 'feature_record_sha256s': [], 'score_sha256s': [], 'truth_accessed': False},
         'evidence': ev, 'hypotheses': hyps,
         'investigation': {'trace_id': trace_id, 'trace_sha256': trace['seal']['content_sha256'], 'rounds': 0, 'queries': 0,
                           'termination': 'NO_FURTHER_QUERIES'},
         'candidate_actions': cands, 'outcome': outcome, 'confidence': {'value': conf, 'evidence_grade': grade},
         'policy': {'policy_id': PRECHECK['policy_id'], 'policy_sha256': common.sha256_obj(PRECHECK), 'result': 'ALLOWED',
                    'reasons': ['brain-side precheck only (vocabulary, SHADOW mode); not an execution authorization']},
         'explanation': {'summary': ('BASELINE OBSERVER (not the ODYS Brain): ' + decision['recommendation']['justification'])[:500],
                         'claims': claims},
         'decided_at': decided}
    return _seal_v2(d), trace


def adapt_view_file(view_path, episode_ref, source_git_sha, out_dir, expected_sha256=None):
    """Brain phase on one Brain-safe view file: observe -> adapt -> write DECISION.v2.json + TRACE.v1.json (0444, once)."""
    with open(view_path, 'rb') as f:
        raw = f.read()
    view = json.loads(raw)
    sha = hashlib.sha256(canonical_view_bytes(view)).hexdigest()
    if expected_sha256 and sha != expected_sha256:
        raise Refused('view %s hashes to %s, not the indexed %s' % (view_path, sha[:12], expected_sha256[:12]))
    problems, _ = leakage_precheck(view)
    if problems:
        raise Refused('leakage precheck failed: %s' % problems[:3])
    obs = observe(view)
    dec, tr = to_decision_v2(obs, view, sha, episode_ref, source_git_sha)
    os.makedirs(out_dir, mode=0o700, exist_ok=True)
    common.write_once(os.path.join(out_dir, 'OBSERVER-DECISION.json'), obs)
    common.write_once(os.path.join(out_dir, 'TRACE.v1.json'), tr)
    common.write_once(os.path.join(out_dir, 'DECISION.v2.json'), dec)
    return dec, tr, {'brainview_sha256': sha, 'raw_file_sha256': hashlib.sha256(raw).hexdigest(), 'bytes': len(raw)}


def main(argv=None):
    ap = argparse.ArgumentParser(description='P6 baseline observer (NOT the ODYS Brain)')
    sub = ap.add_subparsers(dest='cmd', required=True)
    r = sub.add_parser('run')
    r.add_argument('--store', required=True, help='episode-store root (a COPY: episodes/<id>/archive.tar.zst)')
    r.add_argument('--episode', required=True)
    r.add_argument('--work', required=True)
    g = r.add_mutually_exclusive_group(required=True)
    g.add_argument('--expected-brainview-sha256')
    g.add_argument('--dataset-record', help='sealed dataset record; only brainview_sha256/archive_sha256/episode_id are read')
    r.add_argument('--inspect', help='episode-inspect binary built from the pinned release')
    v = sub.add_parser('v2', help='Brain phase: one Brain-safe view file -> odys.decision.v2 + odys.investigation.trace.v1')
    v.add_argument('--view', required=True)
    v.add_argument('--episode', required=True)
    v.add_argument('--out', required=True)
    v.add_argument('--source-git-sha', required=True)
    v.add_argument('--expected-brainview-sha256')
    a = ap.parse_args(argv)
    if a.cmd == 'v2':
        dec, tr, info = adapt_view_file(a.view, a.episode, a.source_git_sha, a.out, a.expected_brainview_sha256)
        print(json.dumps(dict(info, episode=a.episode, decision_sha256=dec['seal']['content_sha256'],
                              trace_sha256=tr['seal']['content_sha256'], outcome=dec['outcome']['kind'],
                              leading=[(h['suspected_component'], h['mechanism']) for h in dec['hypotheses'][:3]],
                              action=[(c['kind'], c['target']) for c in dec['candidate_actions']]), sort_keys=True))
        return
    exp, arch = a.expected_brainview_sha256, None
    if a.dataset_record:
        x = expected_from_dataset(a.dataset_record)
        if x['episode_id'] != a.episode:
            raise SystemExit('dataset record names another episode')
        exp, arch = x['brainview_sha256'], x['archive_sha256']
    out = run(a.store, a.episode, a.work, exp, a.inspect, arch)
    d = out['decision']
    print(json.dumps({'episode_id': a.episode, 'brainview_sha256': out['export']['brainview_sha256'],
                      'leakage_precheck_ok': out['leakage_precheck']['ok'], 'detected_at': d['detection']['detected_at'],
                      'suspected': d['suspected_services'][:3], 'hypothesis': d['hypothesis']['class'],
                      'recommendation': d['recommendation']['kind'], 'action': (d['recommendation']['action'] or {}).get('type'),
                      'target': d['recommendation']['target'], 'confidence': d['confidence'],
                      'sealed_at': out['seal']['sealed_at'], 'decision_sha256': out['seal']['decision_file_sha256'],
                      'connector': {m: {'status': (c['response'] or {}).get('status'), 'final_outcome': (c['response'] or {}).get('final_outcome'),
                                        'would_execute': (c['response'] or {}).get('would_execute'), 'executed': c['executed']}
                                    for m, c in out['connector'].items()}}, indent=1, sort_keys=True))


if __name__ == '__main__':
    main()
