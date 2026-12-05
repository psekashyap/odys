"""Per-window model state for the live product path, and its Prometheus exposition (stdlib).

Reads the bound odys.model.score.v1 records score.py wrote for one view and returns, per (stream, subject), every
15 s window: SCORED with its score, verdict and top signals (the record's own contributions, largest magnitude first), or
ABSTAIN with the record's reason and detail. Nothing is computed here: a score is shown only when a sealed record holds
it. When no record could be produced at all (the artifacts are not installed, score.py failed, models switched off),
`abstain_all` names that reason instead; there is never a fake score.

Prometheus exposition (text format 0.0.4), the latest window of each (stream, service):
  odys_anomaly_score{stream,service}            the score of a SCORED window. An abstaining window emits NO sample
                                                 (never NaN, never 0): absence is the abstention, and
  odys_model_abstain{stream,service,reason} 1   says why, one sample per abstaining (stream, service).
  odys_model_window_end_seconds{stream,service} the end of that latest window (Unix seconds), scored or not.
When nothing could be scored at all, one odys_model_abstain{stream="*",service="*",reason=...} 1 sample is emitted.
Every value is SHADOW: recorded and shown, never acting.
"""
import json
import math
import os
import tempfile

TOP_SIGNALS = 3
SCORE_SCHEMA = 'odys.model.score.v1'
# reasons of the observer itself, when score.py produced no record (the records' own reasons are the contract enum)
MODELS_UNAVAILABLE = 'MODELS_UNAVAILABLE'      # the model artifacts are not installed (score.py exit 3)
MODELS_FAILED = 'MODELS_FAILED'                # score.py failed: no record
MODELS_OFF = 'MODELS_OFF'                      # the observer ran with --no-models


def _subject(rec):
    s = (rec.get('binding') or {}).get('subject') or {}
    return s.get('kind') or 'VIEW', s.get('id') or ''


def top_signals(rec, n=TOP_SIGNALS):
    c = rec.get('contributions') or {}
    if not c.get('supported'):
        return []
    vals = [v for v in c.get('values') or [] if isinstance(v.get('contribution'), (int, float))
            and math.isfinite(v['contribution']) and isinstance(v.get('feature'), str)]
    vals.sort(key=lambda v: (-abs(v['contribution']), v['feature']))
    return [{'feature': v['feature'], 'contribution': v['contribution']} for v in vals[:n]]


def window_entry(rec):
    kind, sid = _subject(rec)
    w = (rec.get('binding') or {}).get('window') or {}
    e = {'stream': (rec.get('stream') or {}).get('stream_id'), 'subject_kind': kind, 'service': sid if kind == 'SERVICE' else '',
         'window_from': w.get('from'), 'window_to': w.get('to'), 'score_id': rec.get('score_id')}
    if rec.get('status') == 'SCORED' and isinstance(rec.get('score'), (int, float)) and math.isfinite(rec['score']):
        e.update(status='SCORED', score=rec['score'], verdict=rec.get('verdict'), top_signals=top_signals(rec),
                 contribution_method=(rec.get('contributions') or {}).get('method'), abstain_reason=None, abstain_detail=None)
    else:
        ns = rec.get('not_scoreable') or {}
        e.update(status='ABSTAIN', score=None, verdict=None, top_signals=[], contribution_method=None,
                 abstain_reason=ns.get('reason') or 'NOT_SCOREABLE', abstain_detail=ns.get('detail'))
    return e


def read_scores(scores_dir):
    """Every score record of a score.py output, as window entries sorted by (stream, service, window end)."""
    out = []
    for name in sorted(os.listdir(scores_dir)) if os.path.isdir(scores_dir) else []:
        if not name.endswith('.json'):
            continue
        with open(os.path.join(scores_dir, name)) as fh:
            rec = json.load(fh)
        if isinstance(rec, dict) and rec.get('schema') == SCORE_SCHEMA and rec.get('mode') == 'SHADOW':
            out.append(window_entry(rec))
    out.sort(key=lambda e: (e['stream'] or '', e['subject_kind'], e['service'], e['window_to'] or ''))
    return out


def latest(entries):
    """The latest window of each (stream, subject): the live state."""
    last = {}
    for e in entries:
        k = (e['stream'], e['subject_kind'], e['service'])
        if k not in last or (e['window_to'] or '') >= (last[k]['window_to'] or ''):
            last[k] = e
    return [last[k] for k in sorted(last, key=lambda k: tuple(x or '' for x in k))]


def summary(scores_dir):
    """{'windows': latest per (stream, subject), 'counts': {SCORED, ABSTAIN}, 'abstain_reasons': {reason: n}} of one view."""
    entries = read_scores(scores_dir)
    cur = latest(entries)
    reasons = {}
    for e in entries:
        if e['status'] == 'ABSTAIN':
            reasons[e['abstain_reason']] = reasons.get(e['abstain_reason'], 0) + 1
    return {'mode': 'SHADOW', 'windows': cur, 'abstain_all': None if entries else {'reason': MODELS_FAILED, 'detail': 'no score record'},
            'counts': {'SCORED': sum(e['status'] == 'SCORED' for e in entries), 'ABSTAIN': sum(e['status'] == 'ABSTAIN' for e in entries)},
            'abstain_reasons': dict(sorted(reasons.items()))}


def abstain_all(reason, detail):
    return {'mode': 'SHADOW', 'windows': [], 'abstain_all': {'reason': reason, 'detail': detail},
            'counts': {'SCORED': 0, 'ABSTAIN': 0}, 'abstain_reasons': {}}


def _label(v):
    return str(v).replace('\\', '\\\\').replace('\n', '\\n').replace('"', '\\"')


def _epoch(ts):
    import calendar
    import time
    if not isinstance(ts, str):
        return None
    try:
        return calendar.timegm(time.strptime(ts[:19], '%Y-%m-%dT%H:%M:%S'))
    except ValueError:
        return None


def prometheus(summ):
    """Text exposition of a summary (see the module docstring)."""
    lines = ['# HELP odys_anomaly_score SHADOW anomaly score of the latest scored 15 s window (abstaining windows emit no sample; '
             'see odys_model_abstain).',
             '# TYPE odys_anomaly_score gauge']
    svc = [e for e in summ['windows'] if e['subject_kind'] == 'SERVICE']
    for e in svc:
        if e['status'] == 'SCORED':
            lines.append('odys_anomaly_score{stream="%s",service="%s"} %r' % (_label(e['stream']), _label(e['service']), float(e['score'])))
    lines += ['# HELP odys_model_abstain 1 when the latest window of a stream and service abstained, with the reason.',
              '# TYPE odys_model_abstain gauge']
    if summ.get('abstain_all'):
        lines.append('odys_model_abstain{stream="*",service="*",reason="%s"} 1' % _label(summ['abstain_all']['reason']))
    for e in summ['windows']:
        if e['status'] == 'ABSTAIN':
            lines.append('odys_model_abstain{stream="%s",service="%s",reason="%s"} 1' % (
                _label(e['stream']), _label(e['service'] or '*'), _label(e['abstain_reason'])))
    lines += ['# HELP odys_model_window_end_seconds End of the latest 15 s window of a stream and service (Unix seconds).',
              '# TYPE odys_model_window_end_seconds gauge']
    for e in svc:
        t = _epoch(e['window_to'])
        if t is not None:
            lines.append('odys_model_window_end_seconds{stream="%s",service="%s"} %d' % (_label(e['stream']), _label(e['service']), t))
    return '\n'.join(lines) + '\n'


def write_prometheus(path, summ):
    """Replace the textfile atomically (a node-exporter textfile collector or the observer's /metrics reads it)."""
    text = prometheus(summ)
    d = os.path.dirname(os.path.abspath(path))
    fd, tmp = tempfile.mkstemp(dir=d, prefix='.odys-models-', suffix='.prom')
    try:
        with os.fdopen(fd, 'w') as fh:
            fh.write(text)
        os.chmod(tmp, 0o644)
        os.replace(tmp, path)
    finally:
        if os.path.exists(tmp):
            os.unlink(tmp)
    return text
