"""ODYS live observer (odys-live-v1): the real Brain, the SHADOW models and governance on the live Brain-safe views of one
running episode. It reads only the live lane's directory and writes only its own output directory.

The arena executor's opt-in live lane (ARENA_BRAIN_LIVE_DIR, arena/internal/episodeharness/live_lane.go) writes, while
an episode's observation window is open, <dir>/<episode-id>/live-NNNN.brainview.json: canonical Brain-safe views of
[t0, now] built by the same constructive allowlist as the sealed view (metric and Kubernetes planes; logs and traces are
UNAVAILABLE until the final capture), and one LIVE-INDEX.jsonl line per view {seq, window, file, sha256}. With the 5 s Brain
plane on (ARENA_BRAIN_PLANE_5S=on) the lane also writes live-NNNN.brainview-5s.json (BRAIN_5S, the sealed 5 s view's
builder over genuine 5 s scrapes) named by the line's brain_5s {file, sha256}, or brain_5s_status saying why that window has
none. Nothing in that directory is evaluator truth.

For every new view, in order, this observer:
  1. checks the index line (sequence, file name, window) and that the file hashes to its sha256; a view that does not
     verify is recorded REFUSED and never scored or decided on. A named BRAIN_5S view is verified the same way and then
     used for steps 2 and 3 (view_used 5s); one that is absent or does not verify is recorded (view_5s) and the
     Factory-step view is used (view_used 15s, where the models abstain: they need 5 s scrapes);
  2. scores it with the six frozen SHADOW streams (apps/odys-models/score.py --data-state LIVE): scores never drive an
     action; M5 stays experimental and decision-isolated. The latest 15 s window of each stream and service is recorded
     in OBSERVATION.json (models.windows: SCORED with score, verdict and top signals from the record's contributions, or
     ABSTAIN with the record's reason) and exported to Prometheus (see Metrics). When no record could be produced the
     observation says why (models.abstain_all: MODELS_UNAVAILABLE when the artifacts are not installed, MODELS_FAILED,
     MODELS_OFF); there is never a score without a sealed record behind it;
  3. lets the ODYS Brain decide on it at the view's end (apps/odys-brain/brain.py decide --mode OBSERVE
     --data-state LIVE): hypotheses, investigation, a sealed decision.v2 and its trace;
  4. gives the decision to governance (ops/factory/v2/governance.py Governor: TTL, deduplication, token buckets,
     budgets, cooldowns, explained refusals; the connector in OBSERVE/SHADOW with its executor never built).

It never executes an action: AUTO_RECOVER is refused by governance (C0_REFUSAL) and no executor exists here. In-episode
recovery stays with the experiment's own bounded restoration. It never reads the Factory store, the sealed archive or
the evaluator's records, so nothing it gives the Brain can carry the injected fault.

Records, under --out (a new directory outside every protected tree), each written once:
  NNNN/models/...            the score.py output for view NNNN (SHADOW, data_state LIVE)
  NNNN/brain/                decision.json, trace.json, run.json (data_state LIVE)
  NNNN/OBSERVATION.json      odys.live-observation.v1: the view binding, model counts, decision summary, governance verdict,
                             timing (lag behind the data cutoff, CURRENT or LATE). With --follow, a view overtaken by a
                             newer one before it was processed is recorded SKIPPED_STALE (never scored or decided on)
  LIVE-OBSERVER.jsonl        one line per OBSERVATION.json (its sha256), in sequence order
  odys-models.prom           the model metrics of the latest view (replaced after each view; not a record)
  _governance/               the governance ledger (hash-chained) and the connector audit

    python3 -I -B apps/odys-demo/live_observer.py (--live-dir DIR/<episode-id> | --lane-root DIR) --out NEWDIR [--follow]
        [--until-file F] [--idle-exit-s 900] [--poll-s 5] [--no-models] [--metrics-port N]

Metrics: odys-models.prom (Prometheus text format; with --metrics-port also served on http://127.0.0.1:N/metrics):
odys_anomaly_score{stream,service} is the score of the latest SCORED window; an abstaining window emits NO sample (not
NaN, not 0) and odys_model_abstain{stream,service,reason} 1 says why (apps/odys-models/odys_models/windows.py).
Exit 0 when every view seen verified and was decided on; 1 when a view was refused or a step failed; 2 on a usage
refusal.
"""
import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(REPO, 'apps', 'odys-models'))
import protected_paths  # noqa: E402
from odys_models import windows as model_windows  # noqa: E402  (stdlib: the per-window model state and its metrics)

SCHEMA = 'odys.live-observation.v1'
INDEX = 'LIVE-INDEX.jsonl'
LOG = 'LIVE-OBSERVER.jsonl'
VIEW_RE = re.compile(r'live-(\d{4})\.brainview\.json')
VIEW5_RE = re.compile(r'live-(\d{4})\.brainview-5s\.json')
PLANE5S_STATUS_RE = re.compile(r'[A-Z][A-Z0-9_]{0,63}')
INSTANT_RE = re.compile(r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ')   # whole seconds, UTC (the lane aligns its windows)
EPISODE_RE = re.compile(r'[A-Za-z0-9][A-Za-z0-9._-]{0,127}')
PY = sys.executable
METRICS_FILE = 'odys-models.prom'


class Refused(Exception):
    pass


def sha256_file(p):
    h = hashlib.sha256()
    with open(p, 'rb') as f:
        for b in iter(lambda: f.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


def write_bytes_once(path, data, mode=0o444):
    """Persist data at path exactly once, complete or not at all: the Factory's record writer (v2.common.write_bytes_once)."""
    from v2 import common
    return common.write_bytes_once(path, data, mode)


def write_once(path, obj):
    write_bytes_once(path, (json.dumps(obj, indent=1, sort_keys=True) + '\n').encode())


def index_lines(live):
    p = os.path.join(live, INDEX)
    if not os.path.isfile(p):
        return []
    out = []
    with open(p) as f:
        for raw in f:
            if not raw.endswith('\n'):
                break                       # a line still being written is read on the next poll
            try:
                out.append(json.loads(raw))
            except ValueError:
                out.append({'_malformed': True})
    return out


def check_line(live, line, expect_seq):
    """The view file of one index line, or Refused."""
    if line.get('_malformed') or not isinstance(line, dict):
        raise Refused('INDEX_LINE_MALFORMED')
    seq, name, w, sha = line.get('seq'), line.get('file'), line.get('window') or {}, line.get('sha256')
    m = VIEW_RE.fullmatch(name or '')
    if not isinstance(seq, int) or isinstance(seq, bool) or seq < expect_seq or not m or int(m.group(1)) != seq:
        raise Refused('INDEX_SEQUENCE_OR_NAME')
    if not all(isinstance(w.get(k), str) and INSTANT_RE.fullmatch(w[k]) for k in ('start', 'end')) or w['end'] <= w['start']:
        raise Refused('WINDOW_NOT_WHOLE_SECONDS')
    if not isinstance(sha, str) or not re.fullmatch(r'[0-9a-f]{64}', sha):
        raise Refused('SHA256_MALFORMED')
    p = os.path.join(live, name)
    if os.path.islink(p) or not os.path.isfile(p):
        raise Refused('VIEW_MISSING')
    if sha256_file(p) != sha:
        raise Refused('VIEW_SHA256_MISMATCH')
    return p


def check_5s(live, line, seq):
    """The window's BRAIN_5S view: (path or None, record). A 5 s view that does not verify is REFUSED and never used; the
    window's verified Factory-step view is used instead, and the record says so. No 5 s entry at all: the plane is OFF."""
    v5, st = line.get('brain_5s'), line.get('brain_5s_status')
    if v5 is None and st is None:
        return None, {'status': 'OFF'}
    if v5 is None:
        if not isinstance(st, str) or not PLANE5S_STATUS_RE.fullmatch(st):
            return None, {'status': 'REFUSED', 'reason': 'BRAIN_5S_STATUS_MALFORMED'}
        return None, {'status': 'ABSENT', 'reason': st}
    if st is not None or not isinstance(v5, dict) or set(v5) != {'file', 'sha256'}:
        return None, {'status': 'REFUSED', 'reason': 'BRAIN_5S_ENTRY_MALFORMED'}
    m = VIEW5_RE.fullmatch(v5.get('file') or '')
    sha = v5.get('sha256')
    if not m or int(m.group(1)) != seq or not isinstance(sha, str) or not re.fullmatch(r'[0-9a-f]{64}', sha):
        return None, {'status': 'REFUSED', 'reason': 'BRAIN_5S_ENTRY_MALFORMED'}
    p = os.path.join(live, v5['file'])
    if os.path.islink(p) or not os.path.isfile(p):
        return None, {'status': 'REFUSED', 'reason': 'BRAIN_5S_VIEW_MISSING', 'file': v5['file'], 'sha256': sha}
    if sha256_file(p) != sha:
        return None, {'status': 'REFUSED', 'reason': 'BRAIN_5S_SHA256_MISMATCH', 'file': v5['file'], 'sha256': sha}
    return p, {'status': 'USED', 'file': v5['file'], 'sha256': sha, 'cadence': '5s', 'profile': 'BRAIN_5S'}


def run(argv, log):
    t = time.monotonic()
    with open(log, 'w') as f:
        rc = subprocess.run(argv, cwd=REPO, stdout=f, stderr=subprocess.STDOUT, timeout=900).returncode
    return rc, round(time.monotonic() - t, 2)


HANDOFF_SCHEMA = 'odys.recovery-request.v1'      # = arena/internal/remediation HandoffSchema
HANDOFF_MAX_TTL_S = 900                         # = remediation.MaxHandoffTTL
HANDOFF_VERBS = {'restart': 'restart_workload', 'rollback': 'rollout_undo'}   # = connector grant CONNECTOR_TO_CATALOGUE
REQUEST_NAME = 'request-%04d.json'


def _epoch(ts):
    import datetime
    return datetime.datetime.strptime(ts.rstrip('Z').split('.')[0], '%Y-%m-%dT%H:%M:%S').replace(
        tzinfo=datetime.timezone.utc).timestamp()


def _iso(t):
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(int(t)))


def handoff(verdict, ep, handoff_root, grants_dir, now, ttl_s):
    """The ODYS side of the recovery handoff: (request written or None, refusal or None).

    A request is written only for an ALLOWED governance verdict (TTL, dedup, token buckets, budgets, cooldowns and the human
    approval floor for rollback were all evaluated by governance) of a LIVE decision (data_state exactly LIVE: a SYNTHETIC or
    REPLAY record never authorizes a live action), never a governed AUTO_RECOVER verdict (the operator connector Engine is its
    only writer), whose action is an executor catalogue verb, under exactly one verifying ADOPTED experiment remediation grant
    for this world that sets in_episode_auto_remediation, admits the
    REMEDIATION state, is in force now and grants that verb on that deployment. The executor still decides: it executes only
    its own catalogue action for the faulted workload, refuses rollout_undo (protected) and everything after STOP, and
    reports nothing back during the episode."""
    from v2.connector import grant as gr
    act = verdict.get('action') or {}
    if verdict.get('result') != 'ALLOWED' or not act or act.get('refused'):
        return None, 'governance did not allow an action'
    if verdict.get('data_state') != 'LIVE':   # a SYNTHETIC or REPLAY record (or one naming none) never authorizes a live action
        return None, 'the decision data_state %r is not LIVE: no live action is requested' % (verdict.get('data_state'),)
    if 'AUTO_RECOVER' in (verdict.get('effective_mode'), (verdict.get('connector_request') or {}).get('requested_mode')):
        return None, 'a governed live (AUTO_RECOVER) verdict belongs to the operator connector Engine: never a second writer here'
    if verdict.get('disposition') == 'DUPLICATE_OF_ALLOWED':
        return None, 'a duplicate of an allowed decision: no new request'
    verb = HANDOFF_VERBS.get(act.get('kind'))
    if not verb:
        return None, 'action %r is not an executor catalogue verb' % act.get('kind')
    m = re.fullmatch(r'(?:(deployment)/)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)', str(act.get('target')))
    if not m:
        return None, 'target %r is not one deployment' % act.get('target')
    name = m.group(2)
    found = gr.find(grants_dir, 'arena-' + ep)
    good = [(p, r) for p, r, why in found if not why]
    if len(good) != 1:
        return None, 'no single verifying adopted grant for arena-%s (%d found, %d verify)' % (ep, len(found), len(good))
    path, rec = good[0]
    g = rec['grant']
    if not g.get('in_episode_auto_remediation') or 'REMEDIATION' not in g.get('allowed_lifecycle_states', []):
        return None, 'the grant does not authorize in-episode remediation'
    if not (_epoch(g['issued_at']) <= now < _epoch(g['expires_at'])):
        return None, 'the grant is not in force'
    if not gr.granted(g, 'deployment', name, act['kind']):
        return None, 'the grant does not grant %s on deployment/%s' % (act['kind'], name)
    d = os.path.join(handoff_root, ep)
    for x in sorted(os.listdir(d)) if os.path.isdir(d) else []:
        if re.fullmatch(r'request-\d{4}\.json', x):
            with open(os.path.join(d, x)) as f:
                prev = json.load(f)
            if prev.get('action') == verb and prev.get('target') == name and _epoch(prev['expires_at']) > now:
                return None, 'an unexpired request for %s on %s already exists (%s): not renewed' % (verb, name, x)
    expires = min(now + min(ttl_s, HANDOFF_MAX_TTL_S), _epoch(g['expires_at']))
    vsha = verdict.get('content_sha256') or hashlib.sha256(json.dumps(verdict, sort_keys=True).encode()).hexdigest()
    req = {'schema': HANDOFF_SCHEMA, 'episode_id': ep, 'decision_id': str(verdict.get('decision_id')),
           'verdict_sha256': vsha, 'grant_sha256': g['content_sha256'], 'action': verb, 'target': name,
           'issued_at': _iso(now), 'expires_at': _iso(expires)}
    os.makedirs(d, mode=0o750, exist_ok=True)
    n = 1 + sum(1 for x in os.listdir(d) if re.fullmatch(r'request-\d{4}\.json', x))
    write_bytes_once(os.path.join(d, REQUEST_NAME % n), json.dumps(req, sort_keys=True).encode())   # refuses an existing name
    return dict(req, file=REQUEST_NAME % n, grant=os.path.basename(path)), None


DEFAULT_MAX_LAG_S = 120


def timing(line, started, max_lag_s):
    """When this record was processed relative to its data cutoff (the window end). LATE: processed more than max_lag_s
    after the cutoff; it is still evaluated at its own cutoff, never presented as current."""
    try:
        lag = round(started - _epoch((line.get('window') or {})['end']), 1)
    except (KeyError, TypeError, ValueError):
        lag = None
    return {'started_at': _iso(started), 'lag_s': lag, 'max_lag_s': max_lag_s,
            'freshness': 'UNKNOWN' if lag is None else 'CURRENT' if lag <= max_lag_s else 'LATE'}


def skip_stale(out, line, ep, newer_seq, now, max_lag_s):
    """A view overtaken by a newer one before it could be processed: recorded SKIPPED_STALE, never scored or decided on."""
    seq = line['seq']
    d = os.path.join(out, '%04d' % seq)
    os.makedirs(d, mode=0o750)
    rec = {'schema': SCHEMA, 'episode_ref': ep, 'seq': seq, 'data_state': 'LIVE', 'window': line.get('window'),
           'view': {'file': line.get('file'), 'sha256': line.get('sha256')}, 'status': 'SKIPPED_STALE',
           'refusal': 'superseded by view %d before it could be processed' % newer_seq, 'timing': timing(line, now, max_lag_s)}
    write_once(os.path.join(d, 'OBSERVATION.json'), rec)
    return rec


def observe_one(live, line, out, ep, gov, models=True, ho=None, max_lag_s=DEFAULT_MAX_LAG_S):
    seq = line['seq']
    d = os.path.join(out, '%04d' % seq)
    os.makedirs(d, mode=0o750)
    rec = {'schema': SCHEMA, 'episode_ref': ep, 'seq': seq, 'data_state': 'LIVE', 'window': line.get('window'),
           'view': {'file': line.get('file'), 'sha256': line.get('sha256')}, 'status': 'OK', 'refusal': None,
           'timing': timing(line, time.time(), max_lag_s)}
    try:
        view = check_line(live, line, seq)
    except Refused as e:
        rec.update(status='REFUSED', refusal=str(e))
        write_once(os.path.join(d, 'OBSERVATION.json'), rec)
        return rec
    # The models and the Brain read ONE view per window: the verified BRAIN_5S view when the lane wrote one (the models'
    # 5 s features need it), else the verified Factory-step view. Both are the lane's Brain-safe projections of the same
    # window and cutoff; which one was used is recorded, and the decision names that view's sha256.
    v5path, rec['view_5s'] = check_5s(live, line, seq)
    used_sha = rec['view_5s']['sha256'] if v5path else line['sha256']
    if v5path:
        view = v5path
    rec['view_used'] = '5s' if v5path else '15s'
    scores = None
    if models:
        rc, wall = run([PY, '-I', '-B', 'apps/odys-models/score.py', '--brainview', view, '--sha256', used_sha,
                        '--data-state', 'LIVE', '--episode-ref', ep, '--out', os.path.join(d, 'models')],
                       os.path.join(d, 'models.log'))
        rec['models'] = {'rc': rc, 'wall_s': wall}
        sm = os.path.join(d, 'models', 'SUMMARY.json')
        if rc == 0 and os.path.isfile(sm):
            with open(sm) as f:
                s = json.load(f)
            rec['models']['streams'] = {k: v.get('counts', v) if isinstance(v, dict) else v
                                        for k, v in (s.get('streams') or {}).items()}
            scores = os.path.join(d, 'models', 'scores')
            mw = model_windows.summary(scores)
            if mw['abstain_all'] and s.get('refused'):
                mw['abstain_all']['detail'] = 'score.py refused the view: %s' % s['refused']
        elif rc == 3:
            mw = model_windows.abstain_all(model_windows.MODELS_UNAVAILABLE,
                                           'the model artifacts are not installed (odys setup --models <path>)')
        else:
            mw = model_windows.abstain_all(model_windows.MODELS_FAILED, 'score.py exited %s without a summary (models.log)' % rc)
    else:
        rec['models'] = {'rc': None, 'wall_s': 0.0}
        mw = model_windows.abstain_all(model_windows.MODELS_OFF, 'the observer runs with --no-models')
    rec['models'].update(mode='SHADOW', windows=mw['windows'], abstain_all=mw['abstain_all'], counts=mw['counts'],
                         abstain_reasons=mw['abstain_reasons'])
    try:
        model_windows.write_prometheus(os.path.join(out, METRICS_FILE), mw)
    except OSError as e:   # the metrics file is a convenience: the observation is the record
        rec['models']['metrics_error'] = type(e).__name__
    argv = [PY, '-I', '-B', 'apps/odys-brain/brain.py', 'decide', '--brainview', view, '--sha256', used_sha,
            '--at', line['window']['end'], '--mode', 'OBSERVE', '--data-state', 'LIVE', '--episode-ref', ep,
            '--out', os.path.join(d, 'brain')]
    if scores and os.path.isdir(scores):
        argv += ['--scores', scores]
    rc, wall = run(argv, os.path.join(d, 'brain.log'))
    rec['brain'] = {'rc': rc, 'wall_s': wall}
    dp, tp = os.path.join(d, 'brain', 'decision.json'), os.path.join(d, 'brain', 'trace.json')
    if rc != 0 or not os.path.isfile(dp):
        rec['status'] = 'BRAIN_FAILED'
        write_once(os.path.join(d, 'OBSERVATION.json'), rec)
        return rec
    with open(dp) as f:
        dec = json.load(f)
    with open(tp) as f:
        tr = json.load(f)
    o = dec.get('outcome') or {}
    hy = max(dec.get('hypotheses') or [{}], key=lambda h: h.get('posterior') or 0)
    rec['brain'].update(decision_id=dec.get('decision_id'), data_state=dec.get('data_state'), mode=dec.get('mode'),
                        outcome=o.get('kind'), selected_action_id=o.get('selected_action_id'),
                        leading_hypothesis=hy.get('hypothesis_id'), confidence=dec.get('confidence'),
                        decision_sha256=sha256_file(dp))
    try:
        g = gov.govern(dec, tr)
        v = g['verdict']
        rec['governance'] = {'result': v.get('result'), 'disposition': v.get('disposition'),
                             'effective_mode': v.get('effective_mode'), 'action': v.get('action'),
                             'refusals': [{'rule': r.get('rule'), 'detail': r.get('detail')} for r in v.get('refusals') or []],
                             'connector_status': (g.get('connector') or {}).get('status') if isinstance(g.get('connector'), dict) else None,
                             'executed': False}
        if ho:
            try:
                req, why = handoff(v, ep, ho['root'], ho['grants'], time.time(), gov.cfg['request_ttl_s'])
            except Exception as e:  # noqa: BLE001 - a handoff failure writes nothing and is recorded
                req, why = None, 'handoff failed: %s' % type(e).__name__
            # 'requested' is ODYS's side only: whether the executor ran it is evaluator-side (sealed), never shown here
            rec['handoff'] = {'requested': req is not None, 'request': req, 'refusal': why}
    except Exception as e:  # noqa: BLE001 - a governance refusal is recorded, never raised past the episode
        rec['governance'] = {'result': 'REFUSED_UNGOVERNABLE', 'error': type(e).__name__, 'executed': False}
    rec['timing']['finished_at'] = _iso(time.time())
    write_once(os.path.join(d, 'OBSERVATION.json'), rec)
    return rec


def serve_metrics(out, port):
    """Serve <out>/odys-models.prom on http://127.0.0.1:port/metrics (a daemon thread; loopback only)."""
    import http.server
    import threading

    class H(http.server.BaseHTTPRequestHandler):
        def do_GET(self):  # noqa: N802
            if self.path != '/metrics':
                self.send_error(404)
                return
            try:
                with open(os.path.join(out, METRICS_FILE), 'rb') as f:
                    body = f.read()
            except OSError:
                body = b''
            self.send_response(200)
            self.send_header('Content-Type', 'text/plain; version=0.0.4')
            self.send_header('Content-Length', str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, *_):
            pass

    srv = http.server.ThreadingHTTPServer(('127.0.0.1', port), H)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    src = ap.add_mutually_exclusive_group(required=True)
    src.add_argument('--live-dir', help='<lane root>/<episode-id>: one episode of the live lane')
    src.add_argument('--lane-root', help='the ARENA_BRAIN_LIVE_DIR of one launch: wait for its one episode directory')
    ap.add_argument('--until-file', help='with --follow: stop once this file exists and no new view arrived')
    ap.add_argument('--out', required=True)
    ap.add_argument('--follow', action='store_true', help='keep polling until --idle-exit-s pass without a new view')
    ap.add_argument('--idle-exit-s', type=int, default=900)
    ap.add_argument('--poll-s', type=float, default=5.0)
    ap.add_argument('--no-models', action='store_true')
    ap.add_argument('--metrics-port', type=int, help='also serve the model metrics on 127.0.0.1:PORT/metrics')
    ap.add_argument('--max-lag-s', type=int, default=DEFAULT_MAX_LAG_S,
                    help='a record processed more than this many seconds after its data cutoff is marked LATE')
    ap.add_argument('--no-catch-up', action='store_true',
                    help='with --follow: process every view in order even when newer ones are waiting (default: views '
                         'overtaken by a newer one are recorded SKIPPED_STALE and the newest is processed)')
    ap.add_argument('--handoff-dir', help='the executor\'s ARENA_BRAIN_HANDOFF_DIR: write governance-approved, granted requests')
    ap.add_argument('--grants', help='with --handoff-dir: the adopted experiment remediation grants directory')
    a = ap.parse_args(argv)
    if bool(a.handoff_dir) != bool(a.grants):
        print('live_observer: --handoff-dir and --grants go together', file=sys.stderr)
        return 2
    ho = None
    if a.handoff_dir:
        hd = os.path.abspath(a.handoff_dir)
        st = os.lstat(hd) if os.path.lexists(hd) else None
        if st is None or not os.path.isdir(hd) or os.path.islink(hd) or st.st_mode & 0o022 or st.st_uid != os.getuid():
            print('live_observer: --handoff-dir must be an existing directory owned by you, not group or world writable', file=sys.stderr)
            return 2
        ho = {'root': hd, 'grants': os.path.abspath(a.grants)}
    if a.lane_root:
        root, t0 = os.path.abspath(a.lane_root), time.monotonic()
        while True:
            eps = sorted(e for e in os.listdir(root) if os.path.isdir(os.path.join(root, e))) if os.path.isdir(root) else []
            if len(eps) > 1:
                print('live_observer: %s holds more than one episode: one lane root per launch' % root, file=sys.stderr)
                return 2
            if eps:
                a.live_dir = os.path.join(root, eps[0])
                break
            if not a.follow or time.monotonic() - t0 > a.idle_exit_s or (a.until_file and os.path.exists(a.until_file)):
                print('live_observer: no live episode appeared under %s (an executor without the live lane writes none)' % root)
                return 0
            time.sleep(a.poll_s)
    live, out = os.path.abspath(a.live_dir), os.path.abspath(a.out)
    ep = os.path.basename(live)
    if not EPISODE_RE.fullmatch(ep) or not os.path.isdir(live) or os.path.islink(live):
        print('live_observer: --live-dir must be an existing <root>/<episode-id> directory of the live lane', file=sys.stderr)
        return 2
    why = protected_paths.problem(out, new=True)
    if why or os.path.exists(out) or out == live or out.startswith(live + os.sep):
        print('live_observer: --out must be a new directory outside the live lane and every protected tree%s'
              % (': ' + why if why else ''), file=sys.stderr)
        return 2
    os.makedirs(out, mode=0o750)
    srv = serve_metrics(out, a.metrics_port) if a.metrics_port else None
    from v2 import governance as gv
    done, bad, skipped, late, idle_since = 0, 0, 0, 0, time.monotonic()
    with gv.Governor(os.path.join(out, '_governance'), None, clock=time.time) as gov:
        while True:
            lines = index_lines(live)
            first = done
            for i, line in enumerate(lines[first:]):
                if not isinstance(line, dict) or not isinstance(line.get('seq'), int) or line.get('_malformed'):
                    line = {'seq': done + 1, '_malformed': True}
                newest = lines[-1].get('seq') if isinstance(lines[-1], dict) else None
                if a.follow and not a.no_catch_up and first + i < len(lines) - 1 and not line.get('_malformed') \
                        and isinstance(newest, int):
                    rec = skip_stale(out, line, ep, newest, time.time(), a.max_lag_s)
                else:
                    rec = observe_one(live, line, out, ep, gov, models=not a.no_models, ho=ho, max_lag_s=a.max_lag_s)
                p = os.path.join(out, '%04d' % rec['seq'], 'OBSERVATION.json')
                with open(os.path.join(out, LOG), 'a') as f:
                    f.write(json.dumps({'seq': rec['seq'], 'status': rec['status'], 'observation': os.path.relpath(p, out),
                                        'sha256': sha256_file(p)}, sort_keys=True) + '\n')
                print('live %s %04d %s %s %s' % (ep, rec['seq'], rec['status'], (rec.get('brain') or {}).get('outcome'),
                                                 (rec.get('governance') or {}).get('result')), flush=True)
                bad += rec['status'] not in ('OK', 'SKIPPED_STALE')
                skipped += rec['status'] == 'SKIPPED_STALE'
                late += (rec.get('timing') or {}).get('freshness') == 'LATE' and rec['status'] == 'OK'
                done += 1
                idle_since = time.monotonic()
            if not a.follow or time.monotonic() - idle_since > a.idle_exit_s:
                break
            if a.until_file and os.path.exists(a.until_file) and len(index_lines(live)) <= done:
                break
            time.sleep(a.poll_s)
    print('live_observer: %d views, %d not OK, %d skipped as stale, %d processed LATE (> %d s after their cutoff)'
          % (done, bad, skipped, late, a.max_lag_s))
    if srv:
        srv.shutdown()
    return 0 if bad == 0 else 1


if __name__ == '__main__':
    sys.exit(main())
