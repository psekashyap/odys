"""ODYS self-observability: passive hooks, the collector over ODYS's own records, and its outputs (stdlib).

Passive by construction. The hooks (now, stage, flush_run) swallow every exception (counted in
odys_self_telemetry_errors_total, never raised), take no lock, and do no I/O until flush_run, which pipeline.py calls after
the run's decisions were sealed, governed and evaluated. Everything else is derived after the fact from the records ODYS
already writes (sealed decisions and their sidecars, governance verdicts and connector answers, approval rounds, score
records, incident reports, CONFORMANCE.json): instrumentation never changes a return value or a record of the decision
path (tests/test_self_observability.py proves it with every hook forced to raise). Nothing here is ever read by the Brain,
the policy, governance, the executor or the evaluator, and nothing here feeds a decision.

Outputs, under <run>/self-telemetry/ (ODYS's own place, never the world's telemetry):
  odys-self.prom        Prometheus text exposition of factory/self_metrics.py FAMILIES (scraped by the separate job
                        `odys-self`, infra/odys-observability/prometheus-odys-self.yaml, through `serve`)
  SELF-TELEMETRY.json   odys.self-telemetry.v1: the same facts as one stamped record, for Mission Control
                        (--self-telemetry; Brain Health and the AI Observability panels)
  traces/<id>.json      ODYS's own trace store: one OTLP-JSON trace per incident (factory/self_traces.py)
  STAGE-TIMINGS.jsonl   the stage durations the hooks measured (governance, evaluation)

    python3 -I -B factory/self_observability.py collect --run <run> [--run <run> ...] [--out DIR]
    python3 -I -B factory/self_observability.py serve --run <run> [--run ...] [--port 9469]   (loopback /metrics)
"""
import argparse
import calendar
import glob
import hashlib
import json
import os
import statistics
import sys
import time

if __package__ in (None, ''):
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from factory import self_metrics as sm, self_traces as st  # noqa: E402
else:
    from . import self_metrics as sm, self_traces as st

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SCHEMA = 'odys.self-telemetry.v1'
TELEMETRY_DIR = 'self-telemetry'
METRICS_FILE = 'odys-self.prom'
RECORD_FILE = 'SELF-TELEMETRY.json'
TIMINGS_FILE = 'STAGE-TIMINGS.jsonl'
TRACES_DIR = 'traces'
CONFORMANCE_FILE = 'CONFORMANCE.json'
CONFORMANCE_SCHEMA = 'odys.conformance.v1'
LIVE_DIR, LIVE_RECORD, LIVE_SCHEMA = 'live', 'LIVE-LOOP.json', 'odys.live-loop.v1'     # <post-seal>/live/<ep>/LIVE-LOOP.json
LIVE_EVALUATION = os.path.join('eval-seq', 'LIVE-EVALUATION.json')                      # <run>/<ep>/: the evaluator's live record
LIVE_EVAL_SCHEMA = 'odys.decision-eval.live.v1'
BUDGET_S = 10.0                 # the collector stops reading after this (the record then says partial)
BASELINE_WINDOWS = 8            # drift: the first 8 distinct windows a stream scored in each episode are its baseline
INFERENCE_LOG_MAX = 50
# The longest inference-log subject in UTF-8 bytes. The Mission Control loader checks the same limit
# (maxSelfInferenceSubject, apps/odys-mission-control/internal/odysrec/selftelemetry.go); a longer subject id is folded to
# its first bytes, SUBJECT_FOLD_MARK and 16 hex digits of its sha256, so it stays loadable and distinct.
INFERENCE_SUBJECT_MAX = 128
SUBJECT_FOLD_MARK = '~'
# Data states from weakest to strongest. A record over several runs is labelled by the weakest state any of them states;
# a run that states none, or a state outside this set, counts as the weakest. A collect that read no episode is
# labelled EMPTY_DATA_STATE (an explicit empty record; Mission Control shows its empty state).
DATA_STATE_ORDER = ('SYNTHETIC', 'REPLAY', 'LIVE')
EMPTY_DATA_STATE = 'NONE'
POLICY = os.path.join(REPO, 'factory', 'policy', 'remediation-policy.json')
DEFAULT_AUTHORITY = os.path.join(REPO, 'apps', 'odys-models', 'MODEL-AUTHORITY.json')
AUTHORITY_LEVELS = {'SHADOW': 0, 'ADVISE': 1, 'ACT_LOW': 2}
LLM_ATTEMPTED = ('ACCEPTED', 'REJECTED', 'DEADLINE', 'FAILED', 'PROMPT_REFUSED')
STATEMENT = ('ODYS self-telemetry: how ODYS itself ran (stage latencies, decisions, governance, models, reports, safety '
             'guards), derived after the fact from its own records. Passive and report-only: never an input of the Brain, '
             'the policy, governance or the executor. Span times are reconstructed from recorded durations.')

# ------------------------------------------------------------------ passive hooks

_buffer = []          # stage samples measured by the hooks, written by flush_run
_errors = [0]


def _count_error():
    try:
        _errors[0] += 1
    except Exception:  # noqa: BLE001 - the counter itself must never raise
        pass


def _passive(name, default=None):
    """A hook that calls the module function `name` (looked up at call time) and swallows anything it raises."""
    def hook(*a, **k):
        try:
            return globals()[name](*a, **k)
        except Exception:  # noqa: BLE001 - instrumentation never reaches the decision path
            _count_error()
            return default
    hook.__name__ = name.lstrip('_')
    return hook


def _now():
    return time.time()


def _clock():
    """The clock the collect budget is measured on (monotonic)."""
    return time.monotonic()


def _wall():
    """The wall clock a LIVE approval's expiry is judged against."""
    return time.time()


def _late(acc, deadline):
    """True (and the record marked partial) once the collect budget is spent."""
    if deadline is not None and _clock() > deadline:
        acc.partial = True
        return True
    return False


def fold_subject(subject):
    """The subject id as the inference log keeps it: at most INFERENCE_SUBJECT_MAX UTF-8 bytes."""
    s = str(subject or '')
    raw = s.encode('utf-8')
    if len(raw) <= INFERENCE_SUBJECT_MAX:
        return s
    tail = SUBJECT_FOLD_MARK + hashlib.sha256(raw).hexdigest()[:16]
    return raw[:INFERENCE_SUBJECT_MAX - len(tail)].decode('utf-8', 'ignore') + tail


def _stage(stage, since, rows=None):
    """One stage sample: it lasted from `since` (a now() value) until now; rows: the pipeline rows it covered."""
    if since is None:
        return
    end = time.time()
    eps = sorted({r['episode_id'] for r in rows or () if isinstance(r, dict) and isinstance(r.get('episode_id'), str)})
    _buffer.append({'stage': stage, 'seconds': round(max(0.0, end - since), 6), 'end': round(end, 3), 'episodes': eps})


def _flush_run(run, deadline_s=BUDGET_S):
    """Write the buffered stage samples, then collect the run and write its outputs. Called once, after the run's records."""
    d = os.path.join(run, TELEMETRY_DIR)
    os.makedirs(d, mode=0o755, exist_ok=True)
    pending, _buffer[:] = list(_buffer), []
    if pending:
        with open(os.path.join(d, TIMINGS_FILE), 'a') as fh:
            for s in pending:
                fh.write(json.dumps(s, sort_keys=True) + '\n')
    write_outputs(d, *collect([run], deadline=_clock() + deadline_s))


now = _passive('_now')
stage = _passive('_stage')
flush_run = _passive('_flush_run')

# ------------------------------------------------------------------ record reading


def _load(path):
    try:
        with open(path) as fh:
            return json.load(fh)
    except (OSError, ValueError):
        return None


def _epoch(s):
    if not isinstance(s, str):
        return None
    try:
        return float(calendar.timegm(time.strptime(s[:19], '%Y-%m-%dT%H:%M:%S')))
    except ValueError:
        return None


def _num(v):
    return v if isinstance(v, (int, float)) and not isinstance(v, bool) else None


def _r(v, n=6):
    return None if v is None else round(float(v), n)


def _dirs(path, pattern):
    return sorted(p for p in glob.glob(os.path.join(path, pattern)) if os.path.isdir(p))


def _policy_tiers():
    doc = _load(POLICY) or {}
    return {k: (v or {}).get('tier') for k, v in (doc.get('actions') or {}).items()}


def _selected_kind(decision):
    for c in decision.get('candidate_actions') or []:
        if isinstance(c, dict) and c.get('status') == 'SELECTED':
            return c.get('kind')
    return None


def post_seal_of(run):
    """The post-seal directory a run belongs to (local_env.post_seal_steps: <post_seal>/run beside evidence/), else None."""
    parent = os.path.dirname(os.path.abspath(run))
    if os.path.basename(os.path.abspath(run)) == 'run' and os.path.isdir(os.path.join(parent, 'evidence')):
        return parent
    return None


def conformance_paths(post_seal):
    """Where the conformance checker writes (local_env.conformance_step): <post-seal>/run/<episode>/CONFORMANCE.json."""
    return sorted(p for p in glob.glob(os.path.join(post_seal, 'run', '*', CONFORMANCE_FILE))
                  if os.path.basename(os.path.dirname(p)) != TELEMETRY_DIR)


def conformance_files(post_seal, acc=None, deadline=None):
    """The odys.conformance.v1 documents of a post-seal directory, one per checked episode."""
    out = []
    for p in conformance_paths(post_seal):
        if acc is not None and _late(acc, deadline):
            break
        doc = _load(p)
        if isinstance(doc, dict) and doc.get('schema') == CONFORMANCE_SCHEMA:
            out.append(doc)
    return out


def guard_kind(code):
    c = str(code or '').upper()
    for needle, kind in (('STOP', 'stop'), ('LOCK', 'writer_lock'), ('CAPACITY', 'resource_guard'), ('RESOURCE', 'resource_guard'),
                         ('NAMESPACE', 'owned_cluster'), ('OWNED', 'owned_cluster'), ('BLAST_RADIUS', 'blast_radius'),
                         ('LIVE_AUTHORITY', 'live_authority'), ('SERVICE_BUDGET', 'service_budget')):
        if needle in c:
            return kind
    return None


class _Acc:
    """What the collector gathers before it is turned into metrics, the record and the traces."""

    def __init__(self):
        self.reg = sm.Registry()
        self.stage = {s: [] for s in sm.STAGES}
        self.data_states = set()
        self.data_state = EMPTY_DATA_STATE
        self.episodes = 0
        self.partial = False
        self.inc_sev, self.decisions, self.ends = {}, {}, {}
        self.rounds, self.queries = [], []
        self.verdicts, self.actions, self.guards = {}, {}, {}
        self.buckets, self.cooldowns = {}, {}       # action -> (ts, value)
        self.approvals = {'pending': 0, 'outcomes': {}, 'waits': [], 'expires_in': []}
        self.recovery = []
        self.models = {s: {'scored': 0, 'abstained': {}, 'durations': [], 'completeness': [], 'scores': [], 'base': [],
                           'cur': [], 'base_windows': 0, 'cur_windows': 0, 'version': None} for s in sm.STREAMS}
        self.inference_log = []
        self.reports = {'results': {}, 'latency': [], 'tokens': {'input': 0, 'output': 0}, 'cost': 0.0, 'cost_known': False}
        self.conformance = {'files': 0, 'violations': 0, 'statuses': []}
        self.traces = []
        self.authority = {}


def _authority(acc, path):
    doc = _load(path) if path and os.path.isfile(path) else _load(DEFAULT_AUTHORITY)
    for s in (doc or {}).get('streams') or []:
        if isinstance(s, dict) and s.get('stream') in sm.STREAMS:
            acc.authority[s['stream']] = (s.get('level'), s.get('model_version'))


def _scores(acc, ep_dir, row, deadline=None):
    recs = []
    for p in sorted(glob.glob(os.path.join(ep_dir, 'models', 'scores', '*.json'))):
        if _late(acc, deadline):
            break
        r = _load(p)
        if isinstance(r, dict) and r.get('schema') == 'odys.model.score.v1':
            recs.append(r)
    if not recs and row.get('models_rc') not in (0, None):
        reason = 'MODELS_UNAVAILABLE' if row.get('models_rc') == 3 else 'MODELS_FAILED'
        for s in sm.STREAMS:        # an episode a stream could not score at all counts once
            m = acc.models[s]
            m['abstained'][reason] = m['abstained'].get(reason, 0) + 1
    per_stream = {}
    total_ms = 0.0
    for r in recs:
        sid = (r.get('stream') or {}).get('stream_id')
        if sid not in acc.models:
            continue
        m = acc.models[sid]
        dur = _num((r.get('runtime') or {}).get('duration_ms'))
        if dur is not None:
            m['durations'].append(dur / 1000.0)
            total_ms += dur
        miss = _num((r.get('data_quality') or {}).get('missing_fraction'))
        if miss is not None:
            m['completeness'].append(max(0.0, min(1.0, 1.0 - miss)))
        if m['version'] is None:
            m['version'] = (r.get('stream') or {}).get('frozen_candidate_id')
        w = (r.get('binding') or {}).get('window') or {}
        subj = (r.get('binding') or {}).get('subject') or {}
        entry = {'stream': sid, 'subject': fold_subject(subj.get('id')), 'window_to': w.get('to'), 'status': r.get('status'),
                 'score': _r(_num(r.get('score'))), 'reason': (r.get('not_scoreable') or {}).get('reason'),
                 'duration_ms': _r(dur, 3)}
        acc.inference_log.append(entry)
        if r.get('status') == 'SCORED' and _num(r.get('score')) is not None:
            m['scored'] += 1
            m['scores'].append(float(r['score']))
            per_stream.setdefault(sid, []).append((w.get('to') or '', float(r['score'])))
        else:
            reason = (r.get('not_scoreable') or {}).get('reason') or 'NOT_SCOREABLE'
            m['abstained'][reason] = m['abstained'].get(reason, 0) + 1
    for sid, xs in per_stream.items():
        base = set(sorted({w for w, _ in xs})[:BASELINE_WINDOWS])     # the first distinct windows, whatever the subjects
        m = acc.models[sid]
        m['base'] += [v for w, v in sorted(xs) if w in base]
        m['cur'] += [v for w, v in sorted(xs) if w not in base]
        m['base_windows'] += len(base)
        m['cur_windows'] += len({w for w, _ in xs} - base)
    wall = _num(row.get('models_wall_s'))
    if recs and wall is not None:
        acc.stage['scoring'].append(total_ms / 1000.0)
        acc.stage['features'].append(max(0.0, wall - total_ms / 1000.0))
    elif wall is not None:
        acc.stage['scoring'].append(wall)


def _brain(acc, ep_dir, row, tiers, trace):
    bdir = os.path.join(ep_dir, 'brain')
    side = _load(os.path.join(bdir, 'run.json')) or {}
    seq = _load(os.path.join(bdir, 'sequence.json')) or {}
    brain_wall, inv_wall = _num(row.get('brain_wall_s')), _num(side.get('wall_s'))
    try:
        end = os.stat(os.path.join(bdir, 'sequence.json')).st_mtime
    except OSError:
        end = None
    t = None if end is None or brain_wall is None else end - brain_wall
    if trace is not None and t is not None and _num(row.get('models_wall_s')) is not None:
        trace.add('scoring:%s' % row['episode_id'], 'odys.stage.scoring', t - row['models_wall_s'], t, {'stage': 'scoring'})
    if brain_wall is not None and inv_wall is not None:
        acc.stage['ingest'].append(max(0.0, brain_wall - inv_wall))
        if trace is not None and t is not None:
            trace.add('ingest:%s' % row['episode_id'], 'odys.stage.ingest', t, t + max(0.0, brain_wall - inv_wall), {'stage': 'ingest'})
            t += max(0.0, brain_wall - inv_wall)
    decs, sides = [], []
    for d in _dirs(bdir, 'd[0-9][0-9][0-9]'):
        dec = _load(os.path.join(d, 'decision.json'))
        if isinstance(dec, dict):
            decs.append(dec)
            sides.append(_load(os.path.join(d, 'run.json')) or {})
    dec_wall = sum(_num(s.get('wall_s')) or 0.0 for s in sides)
    if inv_wall is not None:
        det = max(0.0, inv_wall - dec_wall)
        acc.stage['detection'].append(det)
        if trace is not None and t is not None:
            trace.add('detection:%s' % row['episode_id'], 'odys.stage.detection', t, t + det, {'stage': 'detection'})
            t += det
    worst = 'none'
    for dec, s in zip(decs, sides):
        kind = _selected_kind(dec)
        tier = tiers.get(kind) if kind else 'NONE'
        mode = dec.get('mode')
        k = (sm.fold('mode', mode), sm.fold('tier', tier))
        acc.decisions[k] = acc.decisions.get(k, 0) + 1
        inv = dec.get('investigation') or {}
        if _num(inv.get('rounds')) is not None:
            acc.rounds.append(inv['rounds'])
        if _num(inv.get('queries')) is not None:
            acc.queries.append(inv['queries'])
        end_reason = inv.get('termination')
        acc.ends[end_reason] = acc.ends.get(end_reason, 0) + 1
        if tier == 'HIGH':
            worst = 'high'
        elif tier == 'LOW' and worst == 'none':
            worst = 'low'
        iw, dw = _num(s.get('investigation_wall_s')), _num(s.get('wall_s'))
        if iw is not None:
            acc.stage['investigation'].append(iw)
        if dw is not None and iw is not None:
            acc.stage['decision'].append(max(0.0, dw - iw))
        if trace is not None and t is not None and iw is not None and dw is not None:
            attrs = {'decision_id': dec.get('decision_id'), 'stage': 'investigation', 'rounds': inv.get('rounds'),
                     'queries': inv.get('queries'), 'termination': end_reason}
            trace.add('investigation:%s' % dec.get('decision_id'), 'odys.stage.investigation', t, t + iw, attrs)
            trace.add('decision:%s' % dec.get('decision_id'), 'odys.stage.decision', t + iw, t + dw,
                      {'decision_id': dec.get('decision_id'), 'stage': 'decision', 'mode': mode, 'action': kind, 'tier': tier})
            t += dw
    if seq.get('incident_id'):
        acc.inc_sev[worst] = acc.inc_sev.get(worst, 0) + 1
    return seq, decs


def _governance(acc, ep_dir, trace):
    for d in _dirs(os.path.join(ep_dir, 'governance-seq'), 'd[0-9][0-9][0-9]'):
        v = _load(os.path.join(d, 'VERDICT.json'))
        if not isinstance(v, dict):
            continue
        result = v.get('result')
        refusals = [r.get('rule') for r in v.get('refusals') or [] if isinstance(r, dict)]
        for rule in refusals or ['NONE']:
            k = (sm.fold('verdict', result), sm.fold('reason', rule))
            acc.verdicts[k] = acc.verdicts.get(k, 0) + 1
        for rule in refusals:
            g = guard_kind(rule)
            if g:
                acc.guards[g] = acc.guards.get(g, 0) + 1
        at = _num(v.get('evaluated_at_ts')) or 0.0
        act = v.get('action') or {}
        allowed_act = result == 'ALLOWED' and act and v.get('disposition') != 'DUPLICATE_OF_ALLOWED'
        for r in v.get('rules') or []:
            vals = r.get('values') or {}
            if r.get('rule') in ('TOKEN_BUCKET_ACTION', 'TOKEN_BUCKET_GLOBAL') and _num(vals.get('tokens')) is not None:
                left = vals['tokens'] - (1 if allowed_act and vals['tokens'] >= 1 else 0)
                b = str(vals.get('bucket') or '').split(':')[-1]      # 'action:<kind>' or 'global'
                if at >= acc.buckets.get(b, (-1, 0))[0]:
                    acc.buckets[b] = (at, left)
            if r.get('rule') == 'COOLDOWN' and act.get('kind') and r.get('result') in ('PASS', 'FAIL'):
                if at >= acc.cooldowns.get(act['kind'], (-1, 0))[0]:
                    acc.cooldowns[act['kind']] = (at, 1 if r['result'] == 'FAIL' else 0)
        c = _load(os.path.join(d, 'CONNECTOR.json'))
        if isinstance(c, dict) and act.get('kind'):
            out = 'EXECUTED' if c.get('executed') else c.get('final_outcome') or c.get('status')
            k = (sm.fold('action', act['kind']), sm.fold('outcome', out))
            acc.actions[k] = acc.actions.get(k, 0) + 1
            codes = [(x or {}).get('code') if isinstance(x, dict) else x for x in c.get('reasons') or []]
            codes += [x.get('check') for x in c.get('checks') or [] if isinstance(x, dict) and x.get('ok') is False]
            for g in {guard_kind(x) for x in codes} - {None}:
                acc.guards[g] = acc.guards.get(g, 0) + 1
            rec = _num(((c.get('outcome_evaluation') or {}).get('time_to_recovery_s')))
            if rec is not None:
                acc.recovery.append(rec)
            t0, t1 = _epoch(c.get('received_at')), _epoch(c.get('decided_at'))
            if c.get('executed') and t0 is not None and t1 is not None:
                acc.stage['execution'].append(max(0.0, t1 - t0))
                ev_at = _epoch((c.get('outcome_evaluation') or {}).get('evaluated_at'))
                if ev_at is not None:
                    acc.stage['verification'].append(max(0.0, ev_at - t1))
        if trace is not None:
            pol = (v.get('policy') or {}).get('policy_sha256') or None
            if pol and not trace.attrs.get('policy_sha256'):
                trace.attrs['policy_sha256'] = pol        # the first non-empty policy hash of the incident
            appr = v.get('approval_request')
            # approval attributes only when this verdict opened an approval request
            appr_id, appr_sha = ((appr.get('decision_hash') or v.get('decision_hash'), v.get('approval_sha256'))
                                 if isinstance(appr, dict) and appr else (None, None))
            key = 'governance:%s:%s:%s' % (os.path.basename(ep_dir), os.path.basename(d), v.get('decision_id'))
            acc.gov_spans.append((trace, key, v.get('decision_id'), result, ','.join(refusals) or None, pol, appr_id, appr_sha))


def _approvals(acc, run, live=False, deadline=None):
    """Approval rounds. A LIVE run's open requests are judged against the wall clock and give the time left until the
    closest expiry; a REPLAY or SYNTHETIC run's against its last governance verdict, and give no time left (an expiry
    of a recorded run is not a time anyone can still act in)."""
    if live:
        now = _wall()
    else:
        now = 0.0
        for p in glob.glob(os.path.join(run, '*', 'governance-seq', 'd[0-9][0-9][0-9]', 'VERDICT.json')):
            if _late(acc, deadline):
                return
            now = max(now, _num((_load(p) or {}).get('evaluated_at_ts')) or 0.0)
    roots = [p for p in glob.glob(os.path.join(run, '_governance', 'approvals')) + glob.glob(os.path.join(run, '_governance', '*', 'approvals'))
             if os.path.isdir(p)]
    for root in sorted(roots):
        for h in _dirs(root, '*'):
            for req_p in sorted(glob.glob(os.path.join(h, 'REQUEST-[0-9][0-9][0-9][0-9].json'))):
                if _late(acc, deadline):
                    return
                req = _load(req_p) or {}
                dec = _load(req_p.replace('REQUEST-', 'DECISION-')) or {}
                t_req, t_exp = _epoch(req.get('requested_at')), _epoch(req.get('expires_at'))
                if dec.get('verdict') in ('APPROVED', 'DENIED'):
                    o = dec['verdict']
                    t_dec = _epoch(dec.get('decided_at'))
                    if t_req is not None and t_dec is not None:
                        acc.approvals['waits'].append(max(0.0, t_dec - t_req))
                elif t_exp is not None and now >= t_exp:
                    o = 'EXPIRED'
                else:
                    acc.approvals['pending'] += 1
                    if live and t_exp is not None:
                        acc.approvals['expires_in'].append(max(0.0, t_exp - now))
                    continue
                acc.approvals['outcomes'][o] = acc.approvals['outcomes'].get(o, 0) + 1


def _reports(acc, post_seal, traces_by_episode, deadline=None):
    for step_p in sorted(glob.glob(os.path.join(post_seal, 'reports', '*', 'REPORT-STEP.json'))):
        if _late(acc, deadline):
            return
        step = _load(step_p) or {}
        ep = os.path.basename(os.path.dirname(step_p))
        t0, t1 = _epoch(step.get('started_at')), _epoch(step.get('finished_at'))
        if t0 is not None and t1 is not None:
            acc.stage['report'].append(max(0.0, t1 - t0))
            tr = traces_by_episode.get(ep)
            if tr is not None:
                tr.add('report:%s' % ep, 'odys.stage.report', t0, t1, {'stage': 'report', 'status': step.get('status')})
    for p in sorted(glob.glob(os.path.join(post_seal, 'reports', '*', 'd[0-9][0-9][0-9]', 'INCIDENT-REPORT.json'))):
        if _late(acc, deadline):
            return
        rec = _load(p) or {}
        llm = rec.get('llm') or {}
        status = llm.get('status')
        acc.reports['results'][status] = acc.reports['results'].get(status, 0) + 1
        if _num(llm.get('latency_ms')) is not None:
            acc.reports['latency'].append(llm['latency_ms'] / 1000.0)
        for k in ('input', 'output'):
            if _num(llm.get('%s_tokens' % k)) is not None:
                acc.reports['tokens'][k] += int(llm['%s_tokens' % k])
        if _num(llm.get('cost_estimate_usd')) is not None:
            acc.reports['cost'] += float(llm['cost_estimate_usd'])
            acc.reports['cost_known'] = True


def live_record(post_seal, episode):
    """The live loop's record of one episode (<post-seal>/live/<ep>/LIVE-LOOP.json, odys.live-loop.v1), or None."""
    doc = _load(os.path.join(post_seal, LIVE_DIR, episode, LIVE_RECORD))
    if isinstance(doc, dict) and doc.get('schema') == LIVE_SCHEMA and doc.get('episode_id') == episode:
        return doc
    return None


def _live(acc, run, post_seal, episodes, traces_by_episode, deadline=None):
    """The live loop's own facts of each episode: the actions it executed (odys_actions_total EXECUTED and the execution
    stage), its approval rounds (APPROVED, DENIED, EXPIRED and their waits) and, from the episode's live evaluation, the
    measured recovery of each executed action (odys_recovery_seconds). Only records naming the episode are read."""
    for ep in episodes:
        if _late(acc, deadline):
            return
        rec = live_record(post_seal, ep)
        if rec is None:
            continue
        tr = traces_by_episode.get(ep)
        for i, x in enumerate(rec.get('executions') or []):
            if not isinstance(x, dict):
                continue
            k = (sm.fold('action', x.get('action')), sm.fold('outcome', 'EXECUTED'))
            acc.actions[k] = acc.actions.get(k, 0) + 1
            t0, t1 = _epoch(x.get('started_at')), _epoch(x.get('finished_at'))
            if t0 is not None and t1 is not None:
                acc.stage['execution'].append(max(0.0, t1 - t0))
                if tr is not None:
                    tr.add('execution:live:%s:%d' % (ep, i), 'odys.stage.execution', t0, max(t0, t1),
                           {'stage': 'execution', 'action': x.get('action'), 'outcome': x.get('outcome'), 'plane': 'live'})
        for a in rec.get('approvals') or []:
            o = a.get('answer') if isinstance(a, dict) else None
            if o not in ('APPROVED', 'DENIED', 'EXPIRED'):
                continue
            acc.approvals['outcomes'][o] = acc.approvals['outcomes'].get(o, 0) + 1
            t_q, t_a = _epoch(a.get('requested_at')), _epoch(a.get('answered_at'))
            if o != 'EXPIRED' and t_q is not None and t_a is not None:
                acc.approvals['waits'].append(max(0.0, t_a - t_q))
        ev = _load(os.path.join(run, ep, LIVE_EVALUATION))
        if isinstance(ev, dict) and ev.get('schema') == LIVE_EVAL_SCHEMA and ev.get('episode_id') == ep:
            for x in ev.get('executions') or []:
                r = (x or {}).get('recovery') or {}
                if r.get('outcome') == 'RECOVERED' and _num(r.get('recovery_s')) is not None:
                    acc.recovery.append(r['recovery_s'])


def _conformance(acc, post_seal, deadline=None):
    for doc in conformance_files(post_seal, acc, deadline):
        acc.conformance['files'] += 1
        v = doc.get('violations') if isinstance(doc.get('violations'), list) else []
        acc.conformance['violations'] += len(v)
        acc.conformance['statuses'].append(doc.get('result'))


def _timings(acc, run, traces_all):
    p = os.path.join(run, TELEMETRY_DIR, TIMINGS_FILE)
    try:
        with open(p) as fh:
            lines = fh.read().splitlines()
    except OSError:
        return
    for line in lines:
        try:
            s = json.loads(line)
        except ValueError:
            continue
        if s.get('stage') in acc.stage and _num(s.get('seconds')) is not None:
            acc.stage[s['stage']].append(s['seconds'])
            end = _num(s.get('end'))
            for ep in s.get('episodes') or []:
                tr = traces_all.get(ep)
                if tr is not None and end is not None:
                    tr.add('%s:%s:%s' % (s['stage'], ep, end), 'odys.stage.%s' % s['stage'], end - s['seconds'], end,
                           {'stage': s['stage']})


def collect(runs, deadline=None):
    """(registry, record, traces) over the given run-seq outputs (and the post-seal directory of each, when it has one)."""
    acc = _Acc()
    acc.gov_spans = []
    tiers = _policy_tiers()
    for run in runs:
        summ = _load(os.path.join(run, 'SUMMARY.brain.json')) or {}
        run_state = summ.get('data_state') if summ.get('data_state') in DATA_STATE_ORDER else DATA_STATE_ORDER[0]
        traces_by_episode = {}
        for row in summ.get('episodes') or []:
            if _late(acc, deadline):
                break
            ep = row.get('episode_id')
            if not isinstance(ep, str) or not os.path.isdir(os.path.join(run, ep)):
                continue
            acc.episodes += 1
            acc.data_states.add(run_state)
            ep_dir = os.path.join(run, ep)
            _authority(acc, row.get('authority'))
            inc = row.get('incident_id')
            trace = st.Trace(inc) if inc else None
            seq, decs = _brain(acc, ep_dir, row, tiers, trace)
            _scores(acc, ep_dir, row, deadline)
            _governance(acc, ep_dir, trace)
            if trace is not None:
                trace.attrs.update(episode_ref=ep, brain_policy_sha256=(seq.get('schedule') or {}).get('policy_sha256'),
                                   model_versions=','.join('%s=%s' % (s, v[1]) for s, v in sorted(acc.authority.items()) if v[1]),
                                   data_state=seq.get('data_state'))
                traces_by_episode[ep] = trace
                acc.traces.append(trace)
        _govern_spans(acc)
        _timings(acc, run, traces_by_episode)
        _approvals(acc, run, live=run_state == 'LIVE', deadline=deadline)
        ps = post_seal_of(run)
        if ps:
            _reports(acc, ps, traces_by_episode, deadline)
            _conformance(acc, ps, deadline)
            _live(acc, run, ps, [r.get('episode_id') for r in summ.get('episodes') or []
                                 if isinstance(r, dict) and isinstance(r.get('episode_id'), str)
                                 and os.path.isdir(os.path.join(run, r['episode_id']))], traces_by_episode, deadline)
    acc.data_state = data_state_of(acc.data_states) if acc.episodes else EMPTY_DATA_STATE
    if acc.data_state != 'LIVE':
        acc.approvals['expires_in'] = []         # time left to an expiry is a LIVE fact only
    return _metrics(acc), _record(acc), acc.traces


def data_state_of(states):
    """The weakest of the stated data states (DATA_STATE_ORDER); EMPTY_DATA_STATE when there is none."""
    for s in DATA_STATE_ORDER:
        if s in states:
            return s
    return EMPTY_DATA_STATE


def _govern_spans(acc):
    """Governance spans: placed right after the last Brain span of the trace (governance runs after every decision)."""
    for tr, key, did, result, rules, pol, dh, appr in acc.gov_spans:
        ends = [int(s['endTimeUnixNano']) for s in tr.spans]
        if not ends:
            continue
        t = max(ends) / 1e9
        tr.add(key, 'odys.stage.governance', t, t, {'stage': 'governance', 'decision_id': did, 'verdict': result,
                                                                      'refusals': rules, 'policy_sha256': pol,
                                                                      'approval_id': dh, 'approval_sha256': appr})
    acc.gov_spans = []


def _drift(m):
    base, cur = m['base'], m['cur']
    if len(base) < 3 or not cur:
        return None
    sd = statistics.pstdev(base)
    diff = abs(statistics.fmean(cur) - statistics.fmean(base))
    if sd == 0:
        return 0.0 if diff == 0 else None
    return diff / sd


def _metrics(acc):
    reg = acc.reg
    for s, xs in acc.stage.items():
        for x in xs:
            reg.observe('odys_stage_duration_seconds', x, {'stage': s})
    for sev, n in acc.inc_sev.items():
        reg.inc('odys_incidents_total', {'severity': sev}, n)
    for (mode, tier), n in acc.decisions.items():
        reg.inc('odys_decisions_total', {'mode': mode, 'tier': tier}, n)
    for x in acc.rounds:
        reg.observe('odys_investigation_rounds', x)
    for x in acc.queries:
        reg.observe('odys_investigation_queries', x)
    for reason, n in acc.ends.items():
        reg.inc('odys_investigation_end_total', {'reason': reason}, n)
    for (v, r), n in acc.verdicts.items():
        reg.inc('odys_governance_verdicts_total', {'verdict': v, 'reason': r}, n)
    reg.set('odys_approvals_pending', None, acc.approvals['pending'])
    for x in acc.approvals['waits']:
        reg.observe('odys_approval_wait_seconds', x)
    if acc.approvals['expires_in']:
        reg.set('odys_approval_expires_in_seconds', None, min(acc.approvals['expires_in']))
    for o, n in acc.approvals['outcomes'].items():
        reg.inc('odys_approvals_total', {'outcome': o}, n)
    for b, (_, left) in acc.buckets.items():
        reg.set('odys_token_bucket_tokens', {'action': b}, left)
    for a, (_, on) in acc.cooldowns.items():
        reg.set('odys_cooldown_active', {'action': a}, on)
    for (a, o), n in acc.actions.items():
        reg.inc('odys_actions_total', {'action': a, 'outcome': o}, n)
    for x in acc.recovery:
        reg.observe('odys_recovery_seconds', x)
    for s, m in acc.models.items():
        lab = {'stream': s}
        for x in m['durations']:
            reg.observe('odys_model_inference_seconds', x, lab)
        if m['completeness']:
            reg.set('odys_model_input_completeness_ratio', lab, statistics.fmean(m['completeness']))
        if m['scored'] or m['abstained']:
            reg.inc('odys_model_scored_total', lab, m['scored'])
        for reason, n in m['abstained'].items():
            reg.inc('odys_model_abstained_total', dict(lab, reason=reason), n)
        if s in acc.authority:
            reg.set('odys_model_authority_level', lab, AUTHORITY_LEVELS.get(acc.authority[s][0], 0))
        reg.add_summary('odys_model_score', m['scores'], lab)
        dr = _drift(m)
        if dr is not None:
            reg.set('odys_model_score_drift', lab, dr)
    for r, n in acc.reports['results'].items():
        reg.inc('odys_reports_total', {'result': r}, n)
    for x in acc.reports['latency']:
        reg.observe('odys_llm_request_seconds', x)
    for k, n in acc.reports['tokens'].items():
        if n:
            reg.inc('odys_llm_tokens_total', {'direction': k}, n)
    if acc.reports['cost_known']:
        reg.set('odys_llm_cost_estimate', None, acc.reports['cost'])
    for k, n in acc.guards.items():
        reg.inc('odys_guard_events_total', {'kind': k}, n)
    reg.inc('odys_conformance_violations_total', None, acc.conformance['violations'])
    reg.set('odys_conformance_status', {'status': conformance_status(acc)}, 1)
    reg.inc('odys_self_telemetry_errors_total', None, _errors[0])
    return reg


def conformance_status(acc):
    sts = acc.conformance['statuses']
    if not sts:
        return 'NONE'
    if 'VIOLATION' in sts or acc.conformance['violations']:
        return 'VIOLATION'
    if 'UNAVAILABLE' in sts:
        return 'UNAVAILABLE'
    return 'PASS'


def _dist(xs):
    if not xs:
        return None
    return {'count': len(xs), 'p50': _r(sm.quantile(xs, 0.5)), 'p95': _r(sm.quantile(xs, 0.95)), 'max': _r(max(xs))}


def _record(acc):
    ds = acc.data_state
    attempted = sum(n for r, n in acc.reports['results'].items() if r in LLM_ATTEMPTED)
    accepted = acc.reports['results'].get('ACCEPTED', 0)
    models = []
    for s in sm.STREAMS:
        m = acc.models[s]
        if not (m['scored'] or m['abstained'] or s in acc.authority):
            continue
        lvl, ver = acc.authority.get(s, (None, None))
        sc = sorted(m['scores'])
        models.append({
            'stream': s, 'model_version': ver or m['version'], 'authority_level': lvl if lvl in AUTHORITY_LEVELS else 'SHADOW',
            'scored': m['scored'], 'abstained': sum(m['abstained'].values()),
            'abstain_reasons': [{'reason': sm.fold('reason', k), 'count': v} for k, v in sorted(m['abstained'].items())],
            'inference_ms': None if not m['durations'] else {
                'p50': _r(sm.quantile(m['durations'], 0.5) * 1000, 3), 'p95': _r(sm.quantile(m['durations'], 0.95) * 1000, 3),
                'p99': _r(sm.quantile(m['durations'], 0.99) * 1000, 3)},
            'input_completeness': _r(statistics.fmean(m['completeness'])) if m['completeness'] else None,
            'scores': None if not sc else {'count': len(sc), 'min': _r(sc[0]), 'p50': _r(sm.quantile(sc, 0.5)),
                                           'p90': _r(sm.quantile(sc, 0.9)), 'p99': _r(sm.quantile(sc, 0.99)), 'max': _r(sc[-1]),
                                           'mean': _r(statistics.fmean(sc))},
            'drift': {'statistic': 'mean_shift_in_baseline_sd', 'value': _r(_drift(m)), 'baseline_windows': m['base_windows'],
                      'current_windows': m['cur_windows']}})
    log = sorted(acc.inference_log, key=lambda e: (e['window_to'] or '', e['stream'], e['subject']))[-INFERENCE_LOG_MAX:]
    rec = {
        'schema': SCHEMA, 'data_state': ds, 'statement': STATEMENT, 'partial': acc.partial, 'episodes': acc.episodes,
        'stages': [dict({'stage': s}, **(_dist(acc.stage[s]) or {'count': 0, 'p50': None, 'p95': None, 'max': None}))
                   for s in sm.STAGES],
        'brain': {'incidents': [{'severity': k, 'count': v} for k, v in sorted(acc.inc_sev.items())],
                  'decisions': [{'mode': m, 'tier': t, 'count': n} for (m, t), n in sorted(acc.decisions.items())],
                  'investigation_end': [{'reason': sm.fold('reason', k), 'count': v} for k, v in sorted(acc.ends.items(), key=lambda x: str(x[0]))],
                  'rounds': _dist(acc.rounds), 'queries': _dist(acc.queries)},
        'governance': {
            'verdicts': [{'verdict': v, 'reason': r, 'count': n} for (v, r), n in sorted(acc.verdicts.items())],
            'approvals': {'pending': acc.approvals['pending'],
                          'outcomes': [{'outcome': k, 'count': v} for k, v in sorted(acc.approvals['outcomes'].items())],
                          'wait_s': _dist(acc.approvals['waits']),
                          'min_expires_in_s': _r(min(acc.approvals['expires_in'])) if acc.approvals['expires_in'] else None},
            'token_buckets': [{'action': sm.fold('action', b), 'tokens': _r(left)} for b, (_, left) in sorted(acc.buckets.items(), key=lambda x: str(x[0]))],
            'cooldowns': [{'action': sm.fold('action', a), 'active': bool(on)} for a, (_, on) in sorted(acc.cooldowns.items())],
            'actions': [{'action': a, 'outcome': o, 'count': n} for (a, o), n in sorted(acc.actions.items())],
            'recovery_s': _dist(acc.recovery)},
        'models': models,
        'inference_log': log,
        'reports': {'results': [{'result': sm.fold('result', k), 'count': v} for k, v in sorted(acc.reports['results'].items(), key=lambda x: str(x[0]))],
                    'acceptance_rate': _r(accepted / attempted) if attempted else None,
                    'fallback_rate': _r(1 - accepted / attempted) if attempted else None,
                    'llm_latency_s': _dist(acc.reports['latency']),
                    'tokens': dict(acc.reports['tokens']),
                    'cost_estimate_usd': _r(acc.reports['cost']) if acc.reports['cost_known'] else None},
        'safety': {'guard_events': [{'kind': k, 'count': v} for k, v in sorted(acc.guards.items())],
                   'conformance': {'status': conformance_status(acc), 'violations': acc.conformance['violations'],
                                   'files': acc.conformance['files']}},
        'traces': {'count': sum(1 for t in acc.traces if t.spans), 'spans': sum(len(t.spans) + 1 for t in acc.traces if t.spans)},
    }
    rec['content_sha256'] = hashlib.sha256(json.dumps(rec, sort_keys=True, separators=(',', ':'), ensure_ascii=True).encode()).hexdigest()
    return rec


def _replace(path, text):
    tmp = '%s.tmp-%d' % (path, os.getpid())
    with open(tmp, 'w') as fh:
        fh.write(text)
    os.chmod(tmp, 0o644)
    os.replace(tmp, path)


def write_outputs(dest, reg, record, traces):
    """Replace the metrics textfile and the record, and write one trace file per incident under dest/traces."""
    os.makedirs(dest, mode=0o755, exist_ok=True)
    _replace(os.path.join(dest, METRICS_FILE), reg.text())
    _replace(os.path.join(dest, RECORD_FILE), json.dumps(record, indent=1, sort_keys=True) + '\n')
    for t in traces:
        st.write(os.path.join(dest, TRACES_DIR), t)


def serve(runs, port, cache_s=15.0):
    """Serve the self-metrics of the runs on http://127.0.0.1:port/metrics (loopback only), recollected at most every cache_s."""
    import http.server
    import threading
    state = {'at': 0.0, 'text': ''}
    lock = threading.Lock()

    class H(http.server.BaseHTTPRequestHandler):
        def do_GET(self):  # noqa: N802
            if self.path != '/metrics':
                self.send_error(404)
                return
            with lock:
                if time.monotonic() - state['at'] > cache_s:
                    try:
                        state['text'] = collect(runs, deadline=_clock() + BUDGET_S)[0].text()
                    except Exception:  # noqa: BLE001 - a scrape never fails the collector
                        _count_error()
                    state['at'] = time.monotonic()
                body = state['text'].encode()
            self.send_response(200)
            self.send_header('Content-Type', 'text/plain; version=0.0.4')
            self.send_header('Content-Length', str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, *_):
            pass

    return http.server.ThreadingHTTPServer(('127.0.0.1', port), H)


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    c = sub.add_parser('collect', help='collect the runs and write the outputs')
    c.add_argument('--run', action='append', required=True, help='a run-seq output directory (repeatable)')
    c.add_argument('--out', help='where to write (default: <first run>/self-telemetry)')
    s = sub.add_parser('serve', help='serve /metrics on loopback for the odys-self scrape job')
    s.add_argument('--run', action='append', required=True)
    s.add_argument('--port', type=int, default=9469)
    a = ap.parse_args(argv)
    runs = [os.path.abspath(r) for r in a.run]
    if a.cmd == 'collect':
        reg, rec, traces = collect(runs, deadline=_clock() + BUDGET_S)
        dest = os.path.abspath(a.out) if a.out else os.path.join(runs[0], TELEMETRY_DIR)
        write_outputs(dest, reg, rec, traces)
        print(json.dumps({'out': dest, 'episodes': rec['episodes'], 'traces': rec['traces'], 'partial': rec['partial']}))
        return 0
    srv = serve(runs, a.port)
    print('serving http://127.0.0.1:%d/metrics' % a.port, flush=True)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass
    return 0


if __name__ == '__main__':
    sys.exit(main())
