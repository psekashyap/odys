"""Evaluator-only description of what the SHADOW model streams said during each injected fault of sealed episodes (stdlib;
read-only; writes only --out).

For one fault of one episode it aligns the recorded score records of the fault's TARGET service with the fault interval
taken from the sealed fault journal (applied_at, removed_at) and counts, per stream: windows before the fault, windows that
overlap the fault, how many of each carried the verdict ANOMALOUS, and the delay from application to the end of the first
alarmed fault window. Each record's own frozen threshold and verdict are used as written: nothing is re-thresholded.

What it is not. It is a description of n = 1 fault per scenario, not a detection rate and not a qualification. It reads
the ground truth (which fault, where, when), so its output is EVALUATOR PLANE and must never reach the Brain. A stream
that did not score (for example M5, which abstains) is counted as not scoreable, never as a miss. A fault shorter than
any scoring window (a pod crash lasts about 3 s) has no overlapping window: that is reported as such, not as a miss.

  python3 -I -B apps/odys-cli/model_detection.py --ledger <LEDGER.jsonl> [--root <post-seal root>] [--out FILE]
  python3 -I -B apps/odys-cli/model_detection.py --scores <dir of score records> --target <service> \\
      --applied-at <UTC> --removed-at <UTC>

--root defaults to the ledger's own directory (<root>/<campaign_id>/run/<episode>/models/scores). The method is the one
used for the 2026-11-20 campaign report; test_model_detection.py pins it.

Agreement with the truth (post-seal, evaluator plane). The same per-fault description also counts, over the windows of the
fault TARGET, how often each stream agreed with the truth: a window that overlaps the fault's active interval and carries
ANOMALOUS agrees, a window outside it that carries NOT_ANOMALOUS agrees, the opposite verdict disagrees, and a record without
either verdict (NOT_SCOREABLE, NO_THRESHOLD) abstains. Windows of other services are described as above, not counted.

  python3 -I -B apps/odys-cli/model_detection.py --agreement-episode <run>/<episode>
      -> <run>/<episode>/eval-seq/MODEL-AGREEMENT.json (stamped, written once, 0444). The truth is the evaluator's: the
         stamped eval-seq/SEQUENCE-EVALUATION.json that factory/decision_eval.py writes only after the Brain decisions were
         sealed and its truth gate admitted the read (sealed_before_truth); without it nothing is read or written. Each
         fault's active interval is [applied_at, removed_at], closed earlier at the end of the ODYS remediation the fault
         journal attributes its clearing to when the evaluator resolved one (remediation_clearing). A queue fault
         (technology queue.*) is counted on the queue's producer and consumer services (target_services: the world
         artifact the evaluation's truth lists, read only when its sha256 is the recorded one). Per stream: agree,
         disagree, abstained, the agreement rate agree / (agree + disagree), apart the detection rate (alarms / judged
         fault windows) and the false-alarm rate (alarms / judged healthy windows), the NOT_SCOREABLE reasons with counts
         (models/SUMMARY.json), and the stream's verdict for the episode (DETECTED, PARTIAL, MISSED, NO_FAULT_WINDOW,
         ABSTAINED, NO_TARGET_WINDOWS). pipeline.py run-seq runs it after the evaluator scored each episode;
  python3 -I -B apps/odys-cli/model_detection.py --agreement-campaign <post-seal dir>
      -> <post-seal dir>/MODEL-AGREEMENT-CAMPAIGN.json: per stream the totals over every episode of the run that has a
         verifying record (the others are listed NO_RECORD or INVALID_RECORD), recomputed and replaced whole on each call.
         `odys run` runs it at the end of a campaign and prints its one-line summary.
Both are evaluator-only records: they are never staged for the Brain, never part of the Brain-safe view, and never served
as a Brain origin. They write only to these fixed evaluator paths, never to a caller's --out.
"""
import argparse
import datetime as dt
import glob
import hashlib
import json
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
if REPO not in sys.path:
    sys.path.insert(0, REPO)
from factory import common  # noqa: E402  (stdlib only: canonical JSON, content stamps, write-once records)

SCHEMA = 'odys.evaluator.model-detection.v1'
FIELDS = ('scored', 'not_scoreable', 'pre_fault_alarms_target', 'pre_fault_alarms_any', 'pre_fault_windows_target', 'fault_windows_target',
          'fault_alarms_target', 'fault_alarms_other_services', 'post_fault_alarms_target', 'post_fault_windows_target',
          'fault_judged_target', 'agree_target', 'disagree_target', 'abstained_target')
JUDGED = ('ANOMALOUS', 'NOT_ANOMALOUS')          # the verdicts that agree or disagree; any other abstains
OPEN_END = dt.datetime.max.replace(tzinfo=dt.timezone.utc)      # a fault the journal never records removed


_TS = re.compile(r'^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(?:Z|\+00:00)$')


def ts(s):
    """A journal or record timestamp (UTC, any number of fractional digits) as an aware datetime, to the microsecond.
    Digits past the sixth are dropped (never rounded up: a time is not moved forward); anything else is a ValueError."""
    m = _TS.match(s)
    if not m:
        raise ValueError('not a UTC timestamp (YYYY-MM-DDTHH:MM:SS[.fraction]Z): %r' % (s,))
    whole = dt.datetime.strptime(m.group(1), '%Y-%m-%dT%H:%M:%S').replace(tzinfo=dt.timezone.utc)
    return whole.replace(microsecond=int(((m.group(2) or '') + '000000')[:6]))


def describe(scores_dir, target, applied_at, removed_at):
    """{stream: counts} for one fault. Windows ending at or before application are pre-fault; windows that overlap
    (applied, removed) are fault windows; later windows are post-fault. removed_at None: the fault is active to the end.
    Over the target's windows, agree_target / disagree_target / abstained_target count agreement with the truth (module
    docstring); fault_judged_target counts the fault windows of the target that carry ANOMALOUS or NOT_ANOMALOUS. target is
    one service, or a list of services whose windows all count as the target's (a queue fault: its producer and consumer)."""
    targets = {target} if isinstance(target, str) else set(target)
    a, r = ts(applied_at), (ts(removed_at) if removed_at else OPEN_END)
    out = {}
    for p in sorted(glob.glob(os.path.join(scores_dir, '*.json'))):
        with open(p) as f:
            s = json.load(f)
        m = s['stream']['stream_id'] if s.get('stream') else p.rsplit('_', 1)[1][:-5]
        sub = s['binding']['subject']['id']
        w0, w1 = ts(s['binding']['window']['from']), ts(s['binding']['window']['to'])
        o = out.setdefault(m, dict({k: 0 for k in FIELDS}, first_alarm_delay_s=None, first_alarm_score=None, first_alarm_threshold=None,
                                   first_alarm_top_features=None, max_target_score_in_fault=None))
        if s.get('status') != 'SCORED':
            o['not_scoreable'] += 1
            o['abstained_target'] += sub in targets
            continue
        o['scored'] += 1
        alarm = s.get('verdict') == 'ANOMALOUS'
        if sub in targets:
            in_fault = w0 < r and w1 > a
            if s.get('verdict') not in JUDGED:
                o['abstained_target'] += 1
            else:
                o['agree_target' if alarm == in_fault else 'disagree_target'] += 1
                o['fault_judged_target'] += in_fault
        if w1 <= a:
            o['pre_fault_alarms_any'] += alarm
            if sub in targets:
                o['pre_fault_windows_target'] += 1
                o['pre_fault_alarms_target'] += alarm
        elif w0 < r and w1 > a:
            if sub in targets:
                o['fault_windows_target'] += 1
                o['fault_alarms_target'] += alarm
                o['max_target_score_in_fault'] = max(o['max_target_score_in_fault'] if o['max_target_score_in_fault'] is not None else float('-inf'), s['score'])
                delay = (w1 - a).total_seconds()
                if alarm and (o['first_alarm_delay_s'] is None or delay < o['first_alarm_delay_s']):
                    c = (s.get('contributions') or {}).get('values') or []
                    o.update(first_alarm_delay_s=round(delay, 2), first_alarm_score=s['score'], first_alarm_threshold=s['threshold']['value'],
                             first_alarm_top_features=[x['feature'] for x in sorted(c, key=lambda x: -abs(x['contribution']))[:3]])
            else:
                o['fault_alarms_other_services'] += alarm
        elif sub in targets:
            o['post_fault_windows_target'] += 1
            o['post_fault_alarms_target'] += alarm
    return out


def cell(o):
    """One table cell: alarmed fault windows over fault windows of the target, and the first-alarm delay."""
    if o['scored'] == 0:
        return 'abstains (%d not scoreable)' % o['not_scoreable']
    if o['fault_windows_target'] == 0:
        return 'no overlapping window'
    text = '%d/%d' % (o['fault_alarms_target'], o['fault_windows_target'])
    if o['first_alarm_delay_s'] is not None:
        text += ' @%ss' % o['first_alarm_delay_s']
    if o['pre_fault_alarms_target']:
        text += ' (pre %d/%d)' % (o['pre_fault_alarms_target'], o['pre_fault_windows_target'])
    return text


def from_ledger(ledger, root=None):
    """One entry per journalled fault of every sealed episode named in a driver ledger."""
    root = root or os.path.dirname(os.path.abspath(ledger))
    rows = []
    with open(ledger) as f:
        events = [json.loads(line) for line in f if line.strip()]
    for e in events:
        if e.get('event') != 'SCENARIO':
            continue
        for ep in e.get('episodes') or []:
            eid, base = ep.get('episode_id'), {'scenario': e.get('scenario'), 'episode_id': ep.get('episode_id'), 'episode_result': ep.get('episode_result')}
            stages = glob.glob(os.path.join(e.get('run_dir') or '', 'campaign', 'episodes', ep.get('key') or '', 'a*', 'run', 'state'))
            scores = os.path.join(root, e.get('campaign_id') or '', 'run', eid or '', 'models', 'scores')
            if not stages or not os.path.isdir(scores):
                rows.append(dict(base, fault_id=None, status='NOT_SCORED', why='no score records for this episode (%s)' % (ep.get('episode_result') or ep.get('result'))))
                continue
            for fp in sorted(glob.glob(os.path.join(stages[0], 'run', 'journal', eid, '*.json'))):
                with open(fp) as f:
                    j = json.load(f)
                if not (j.get('applied_at') and j.get('removed_at')):
                    rows.append(dict(base, fault_id=j.get('fault_id'), status='NOT_APPLIED', why='the journal records no application'))
                    continue
                target = (j.get('provider_ref') or '').split('/')[-1]
                streams = describe(scores, target, j['applied_at'], j['removed_at'])
                rows.append(dict(base, fault_id=j.get('fault_id'), target=target, applied_at=j['applied_at'], removed_at=j['removed_at'],
                                 status='DESCRIBED', streams=streams, cells={m: cell(o) for m, o in sorted(streams.items())}))
    return {'schema': SCHEMA, 'plane': 'EVALUATOR', 'ledger': os.path.abspath(ledger),
            'statement': 'Label-aligned description with each record\'s own frozen threshold; n = 1 fault per row. Not a detection '
                         'rate and not a qualification. A stream that did not score abstained; it did not miss.',
            'rows': rows}


def render(doc):
    streams = sorted({m for r in doc['rows'] for m in (r.get('cells') or {})})
    lines = ['| Scenario | Episode | Fault | Target | ' + ' | '.join(streams) + ' |', '|---|---|---|---|' + '---|' * len(streams)]
    for r in doc['rows']:
        if r['status'] != 'DESCRIBED':
            lines.append('| %s | `%s` | %s | — | %s |' % (r['scenario'], r['episode_id'], r.get('fault_id') or '—', ' | '.join([r['why']] + [''] * (len(streams) - 1))))
        else:
            lines.append('| %s | `%s` | %s | %s | %s |' % (r['scenario'], r['episode_id'], r['fault_id'], r['target'], ' | '.join(r['cells'].get(m, '—') for m in streams)))
    return '\n'.join(lines) + '\n\n' + doc['statement'] + '\n'


# ---------------------------------------------------------------------------------------- agreement with the truth
AGREEMENT_SCHEMA = 'odys.evaluator.model-agreement.v1'
CAMPAIGN_SCHEMA = 'odys.evaluator.model-agreement-campaign.v1'
AGREEMENT_FILE = 'MODEL-AGREEMENT.json'              # <run>/<episode>/eval-seq/
CAMPAIGN_FILE = 'MODEL-AGREEMENT-CAMPAIGN.json'      # <post-seal dir>/
WORK_DIR = 'eval-seq'                                # decision_eval.WORK_DIR: the evaluator's own directory of an episode
EVALUATION = 'SEQUENCE-EVALUATION.json'             # decision_eval.EVALUATION
SEQ_EVAL_SCHEMA = 'odys.decision-sequence-eval.5s.v1'
EPISODE_ID = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$')
AGREEMENT_RULE = ('per fault, over the scored windows of its target service: a window that overlaps the active interval '
                  '[applied_at, end] with verdict ANOMALOUS agrees, one outside it with verdict NOT_ANOMALOUS agrees, the '
                  'opposite verdict disagrees; NOT_SCOREABLE and NO_THRESHOLD abstain. end is the journal\'s removal, or the '
                  'earlier end of the ODYS remediation the evaluator resolved as clearing the fault (remediation_clearing). '
                  'agreement_rate = agree / (agree + disagree), split into detection_rate = alarms / judged fault windows '
                  'and false_alarm_rate = alarms / judged healthy windows. A queue fault (technology queue.*) counts the '
                  'windows of the queue\'s producer and consumer (the world\'s topology.queues; target_services). Windows '
                  'of other services are described, not counted; a target that is the target of two faults is counted once '
                  'per fault.')
STATEMENT = ('Evaluator plane, after the seal: label-aligned agreement of each SHADOW stream with the truth, with each record\'s '
             'own frozen threshold. A stream that did not score abstained; it never disagreed. Never a Brain input.')


class AgreementRefused(Exception):
    """No agreement record can be built or written (the reason is the message): nothing was written."""


def _rate(agree, disagree):
    return round(agree / (agree + disagree), 6) if agree + disagree else None


def stream_verdict(steps, agree, disagree, abstained):
    """A stream's verdict for one episode from its per-fault descriptions: ABSTAINED / NO_TARGET_WINDOWS when no target
    window carries a verdict; NO_FAULT_WINDOW when no fault has a judged window of its target in its active interval;
    else DETECTED (every such fault alarmed), PARTIAL (some) or MISSED (none)."""
    if agree + disagree == 0:
        return 'ABSTAINED' if abstained else 'NO_TARGET_WINDOWS'
    judged = [o for o in steps if o['fault_judged_target']]
    if not judged:
        return 'NO_FAULT_WINDOW'
    hit = sum(1 for o in judged if o['fault_alarms_target'])
    return 'DETECTED' if hit == len(judged) else 'PARTIAL' if hit else 'MISSED'


def _evaluation(ep_dir):
    """The evaluator's stamped sequence evaluation of an episode, only once it records the seal before the truth read."""
    p = os.path.join(ep_dir, WORK_DIR, EVALUATION)
    if not os.path.isfile(p):
        raise AgreementRefused('no sequence evaluation at %s: the evaluator has not sealed the sequence and read truth' % p)
    try:
        ev = common.read_json(p)
    except (OSError, ValueError) as e:
        raise AgreementRefused('the sequence evaluation %s is unreadable (%s)' % (p, type(e).__name__))
    if not isinstance(ev, dict) or ev.get('schema') != SEQ_EVAL_SCHEMA or not common.verify_stamp(ev):
        raise AgreementRefused('the sequence evaluation %s does not verify (schema, content stamp)' % p)
    if ev.get('sealed_before_truth') is not True:
        raise AgreementRefused('the sequence evaluation %s does not record the decisions sealed before truth was read' % p)
    if ev.get('episode_id') != os.path.basename(ep_dir):
        raise AgreementRefused('the sequence evaluation %s names another episode (%s)' % (p, ev.get('episode_id')))
    return ev


WORLD_FILE = re.compile(r'/world-artifacts/worlds/[^/]+\.json$')


def _world_files(truth):
    """{name: bytes} of the episode's world artifact (WorldFiles, base64), read from the path the sealed evaluation's truth
    lists and only when its bytes are the sha256 recorded there; ValueError with the reason otherwise."""
    import base64
    ws = [f for f in truth.get('files') or () if isinstance(f, dict) and WORLD_FILE.search(str(f.get('path')))]
    if len(ws) != 1:
        raise ValueError('the evaluation lists %d world artifacts' % len(ws))
    try:
        with open(ws[0]['path'], 'rb') as f:
            raw = f.read()
    except OSError as e:
        raise ValueError('the world artifact cannot be read (%s)' % type(e).__name__)
    if hashlib.sha256(raw).hexdigest() != ws[0].get('sha256'):
        raise ValueError('the world artifact is not the one the evaluation recorded (sha256)')
    files = json.loads(raw).get('WorldFiles') or {}
    return {k: base64.b64decode(v) for k, v in files.items() if k in ('world_truth.json', 'private/slot_map.json')}


def target_services(truth, step):
    """(services, source): the services whose windows count as the fault target's. A queue fault (technology queue.*) names
    the consumer service and its queue slot; the queue's producer and consumer (the world's truth topology.queues, the queue
    the target's slot names in the world's slot map) are both counted: the queue itself has no score records. A service fault,
    or a queue fault whose world cannot be resolved, counts its target only (the source says why)."""
    target = step['target']
    te = step.get('technology_evidence') or {}
    if not str(te.get('technology') or '').startswith('queue.'):
        return [target], 'TARGET'
    try:
        files = _world_files(truth)
        queues = json.loads(files['world_truth.json'])['topology']['queues']
        slots = json.loads(files['private/slot_map.json'])['services']
        svc, slot = te.get('service') or target, te.get('slot')
        names = {q['target'] for s in slots if s.get('service') == svc for q in (s.get('slots') or {}).get('queues') or ()
                 if q.get('slot') == slot}
        if not names:                       # the target named as the queue itself
            names = {q['name'] for q in queues if q.get('name') == target}
        hit = [q for q in queues if q.get('name') in names]
        if len(hit) != 1:
            raise ValueError('%d queues match %s slot %s' % (len(hit), svc, slot))
        q = hit[0]
        ends = sorted({x for x in (q.get('producer'), q.get('consumer')) if isinstance(x, str) and x})
        if not ends:
            raise ValueError('queue %s names no producer or consumer' % q.get('name'))
        return sorted(set(ends) | ({target} if target != q.get('name') else set())), 'QUEUE_ENDPOINTS:%s' % q['name']
    except (KeyError, TypeError, ValueError, AttributeError) as e:
        return [target], 'TARGET (queue endpoints unresolved: %s)' % str(e)[:160]


def _not_scoreable_reasons(ep_dir):
    """{stream: {reason: n}} of the episode's model run (models/SUMMARY.json streams.*.reasons, over every service); {} when
    the summary is absent or unreadable."""
    try:
        doc = common.read_json(os.path.join(ep_dir, 'models', 'SUMMARY.json'))
        return {m: {str(k): int(v) for k, v in sorted((s.get('reasons') or {}).items())}
                for m, s in (doc.get('streams') or {}).items() if isinstance(s, dict)}
    except (OSError, ValueError, AttributeError, TypeError):
        return {}


def rates(agree, disagree, fault_judged, fault_alarms):
    """The split of one stream's judged target windows: fault windows (detection rate = alarms / fault windows) and healthy
    windows (false-alarm rate = alarms / healthy windows). disagree = missed fault windows + false alarms."""
    healthy = agree + disagree - fault_judged
    false_alarms = disagree - (fault_judged - fault_alarms)
    return {'fault_windows_judged': fault_judged, 'fault_alarms': fault_alarms, 'missed_fault_windows': fault_judged - fault_alarms,
            'detection_rate': round(fault_alarms / fault_judged, 6) if fault_judged else None,
            'healthy_windows_judged': healthy, 'false_alarms': false_alarms,
            'false_alarm_rate': round(false_alarms / healthy, 6) if healthy else None}


def episode_agreement(ep_dir):
    """The stamped agreement record of one evaluated episode (not written). Refused (AgreementRefused) before any score
    record is read unless the evaluator's sequence evaluation verifies and records the seal before truth."""
    ep_dir = os.path.abspath(ep_dir)
    ev = _evaluation(ep_dir)
    truth = ev.get('truth') or {}
    cleared = {r.get('step_id'): r['cleared_at'] for r in ((truth.get('remediation_clearing') or {}).get('steps') or [])
               if isinstance(r, dict) and r.get('cleared_at')}
    scores = os.path.join(ep_dir, 'models', 'scores')
    has_scores = bool(glob.glob(os.path.join(scores, '*.json')))
    faults, per = [], {}
    try:
        for s in truth.get('steps') or []:
            sid = s.get('step_id')
            if sid in cleared:
                end, src = cleared[sid], 'REMEDIATION_CLEARING'
            else:
                end, src = s.get('removed_at'), 'JOURNAL_REMOVAL' if s.get('removed_at') else 'NOT_REMOVED'
            tsv, tsrc = target_services(truth, s)
            streams = describe(scores, tsv, s['applied_at'], end) if has_scores else {}
            faults.append({'step_id': sid, 'family': s.get('family'), 'target': s['target'], 'target_services': tsv,
                           'target_services_source': tsrc, 'applied_at': s['applied_at'],
                           'removed_at': s.get('removed_at'), 'active': [s['applied_at'], end], 'active_end_source': src,
                           'streams': streams})
            for m, o in streams.items():
                per.setdefault(m, []).append(o)
    except (OSError, ValueError, KeyError, TypeError) as e:
        raise AgreementRefused('the score records or the truth of %s cannot be read (%s: %s)' % (ep_dir, type(e).__name__, str(e)[:200]))
    out, why = {}, _not_scoreable_reasons(ep_dir)
    for m, steps in sorted(per.items()):
        agree, disagree, abst = (sum(o[k] for o in steps) for k in ('agree_target', 'disagree_target', 'abstained_target'))
        fj, fa = sum(o['fault_judged_target'] for o in steps), sum(o['fault_alarms_target'] for o in steps)
        out[m] = dict({'agree': agree, 'disagree': disagree, 'abstained': abst, 'judged': agree + disagree,
                       'agreement_rate': _rate(agree, disagree), 'verdict': stream_verdict(steps, agree, disagree, abst),
                       'not_scoreable_reasons': why.get(m, {})}, **rates(agree, disagree, fj, fa))
    return common.stamp({
        'schema': AGREEMENT_SCHEMA, 'plane': 'EVALUATOR', 'episode_id': ev['episode_id'], 'scenario': ev.get('scenario'),
        'status': 'DESCRIBED' if has_scores else 'NO_SCORE_RECORDS', 'episode_overall': ev.get('overall'),
        'sealed_before_truth': True,
        'sequence_evaluation': {'path': os.path.join(WORK_DIR, EVALUATION), 'content_sha256': ev['content_sha256']},
        'truth': {k: truth.get(k) for k in ('truth_seal', 'onset_at', 'removed_at', 'fault_cleared_at')},
        'rule': AGREEMENT_RULE, 'faults': faults, 'streams': out, 'statement': STATEMENT})


def write_episode_agreement(ep_dir):
    """(path, WRITTEN | EXISTS): the episode's record, written once (0444). An existing record is left as it is when it is
    exactly this record; any other existing file is refused, never replaced."""
    rec = episode_agreement(ep_dir)
    path = os.path.join(os.path.abspath(ep_dir), WORK_DIR, AGREEMENT_FILE)
    if os.path.lexists(path):
        try:
            old = common.read_json(path)
        except (OSError, ValueError):
            old = None
        if isinstance(old, dict) and common.verify_stamp(old) and old.get('content_sha256') == rec['content_sha256']:
            return path, 'EXISTS'
        raise AgreementRefused('%s exists and is not this record: it is never replaced' % path)
    common.write_once(path, rec, 0o444)
    return path, 'WRITTEN'


def _counted(run, ep):
    """(status, record or None) of one episode's agreement record in a run."""
    p = os.path.join(run, ep, WORK_DIR, AGREEMENT_FILE)
    if not os.path.lexists(p):
        return 'NO_RECORD', None
    try:
        rec = common.read_json(p)
        ev = common.read_json(os.path.join(run, ep, WORK_DIR, EVALUATION))
    except (OSError, ValueError):
        return 'INVALID_RECORD', None
    if not (isinstance(rec, dict) and rec.get('schema') == AGREEMENT_SCHEMA and common.verify_stamp(rec) and rec.get('episode_id') == ep
            and isinstance(ev, dict) and (rec.get('sequence_evaluation') or {}).get('content_sha256') == ev.get('content_sha256')
            and isinstance(rec.get('streams'), dict)):
        return 'INVALID_RECORD', None
    return 'COUNTED', rec


def campaign_agreement(post_seal_dir):
    """The stamped campaign aggregate (not written): per stream, the totals over every episode of <post_seal_dir>/run with a
    verifying record. The episodes are those the run's Brain summary names and those with a record."""
    d = os.path.abspath(post_seal_dir)
    run = os.path.join(d, 'run')
    if not os.path.isdir(run):
        raise AgreementRefused('%s holds no post-seal run (run/)' % d)
    ids = set()
    try:
        ids |= {e.get('episode_id') for e in common.read_json(os.path.join(run, 'SUMMARY.brain.json')).get('episodes') or []
                if isinstance(e, dict)}
    except (OSError, ValueError, AttributeError):
        pass
    ids |= {n for n in os.listdir(run) if os.path.lexists(os.path.join(run, n, WORK_DIR, AGREEMENT_FILE))}
    episodes, totals = [], {}
    for ep in sorted(x for x in ids if isinstance(x, str) and EPISODE_ID.match(x)):
        status, rec = _counted(run, ep)
        row = {'episode_id': ep, 'status': status}
        if rec:
            row.update(scenario=rec.get('scenario'), record=os.path.join('run', ep, WORK_DIR, AGREEMENT_FILE),
                       record_sha256=rec['content_sha256'], verdicts={m: s.get('verdict') for m, s in sorted(rec['streams'].items())})
            for m, s in rec['streams'].items():
                t = totals.setdefault(m, {'agree': 0, 'disagree': 0, 'abstained': 0, 'episodes': 0, 'verdicts': {},
                                          'fault_windows_judged': 0, 'fault_alarms': 0, 'not_scoreable_reasons': {}})
                for k in ('agree', 'disagree', 'abstained', 'fault_windows_judged', 'fault_alarms'):
                    t[k] += int(s.get(k) or 0)
                t['episodes'] += 1
                t['verdicts'][s.get('verdict')] = t['verdicts'].get(s.get('verdict'), 0) + 1
                for k, n in (s.get('not_scoreable_reasons') or {}).items():
                    t['not_scoreable_reasons'][k] = t['not_scoreable_reasons'].get(k, 0) + int(n)
        episodes.append(row)
    for t in totals.values():
        fj, fa = t.pop('fault_windows_judged'), t.pop('fault_alarms')
        t.update(judged=t['agree'] + t['disagree'], agreement_rate=_rate(t['agree'], t['disagree']),
                 verdicts=dict(sorted(t['verdicts'].items())), not_scoreable_reasons=dict(sorted(t['not_scoreable_reasons'].items())),
                 **rates(t['agree'], t['disagree'], fj, fa))
    return common.stamp({
        'schema': CAMPAIGN_SCHEMA, 'plane': 'EVALUATOR', 'campaign_id': os.path.basename(d), 'run': 'run',
        'episodes': episodes, 'counted': sum(1 for e in episodes if e['status'] == 'COUNTED'),
        'streams': dict(sorted(totals.items())), 'rule': AGREEMENT_RULE, 'statement': STATEMENT})


def write_campaign_agreement(post_seal_dir):
    """Recompute the campaign aggregate and replace <post_seal_dir>/MODEL-AGREEMENT-CAMPAIGN.json whole (a temporary file
    beside it, flushed, 0444, renamed over it): a reader sees the earlier aggregate or this one, never a part. The path."""
    doc = campaign_agreement(post_seal_dir)
    path = os.path.join(os.path.abspath(post_seal_dir), CAMPAIGN_FILE)
    tmp = os.path.join(os.path.dirname(path), '.%s.%d.%s.tmp' % (CAMPAIGN_FILE, os.getpid(), os.urandom(4).hex()))
    data = (json.dumps(doc, indent=1, sort_keys=True) + '\n').encode()
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    try:
        try:
            common.write_all(fd, data)
            os.fsync(fd)
            os.fchmod(fd, 0o444)
        finally:
            os.close(fd)
        if common.sha256_file(tmp) != hashlib.sha256(data).hexdigest():
            raise OSError('the stored bytes of %s are not the bytes written' % path)
        os.replace(tmp, path)
    finally:
        if os.path.lexists(tmp):
            os.unlink(tmp)
    return path


def stream_summary(m, s):
    """'M1 x/y (r%) detection a/f (d%) false alarm b/h (f%)', or 'M5 0/0 (abstained: REASON n, ...)': one stream of an
    agreement record or aggregate. The detection and false-alarm parts appear when the record carries them (and has such
    windows); an abstaining stream names its NOT_SCOREABLE reasons when the record carries them."""
    if s.get('agreement_rate') is None:
        why = ', '.join('%s %d' % kv for kv in sorted((s.get('not_scoreable_reasons') or {}).items()))
        return '%s 0/0 (%s%s)' % (m, 'abstained' if s.get('abstained') else 'no windows', (': ' + why) if why else '')
    text = '%s %d/%d (%.1f%%)' % (m, s['agree'], s['judged'], 100.0 * s['agreement_rate'])
    if s.get('detection_rate') is not None:
        text += ' detection %d/%d (%.1f%%)' % (s['fault_alarms'], s['fault_windows_judged'], 100.0 * s['detection_rate'])
    if s.get('false_alarm_rate') is not None:
        text += ' false alarm %d/%d (%.1f%%)' % (s['false_alarms'], s['healthy_windows_judged'], 100.0 * s['false_alarm_rate'])
    return text


def summary_line(doc):
    """'M1 x/y (r%) detection a/f (d%) false alarm b/h (f%), ...': per stream, agreeing windows over judged windows and the
    rate, then the detection rate (alarms / fault windows) and the false-alarm rate (alarms / healthy windows) apart."""
    return ', '.join(stream_summary(m, s) for m, s in sorted((doc.get('streams') or {}).items())) or 'no stream'


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--ledger')
    ap.add_argument('--root')
    ap.add_argument('--scores')
    ap.add_argument('--target')
    ap.add_argument('--applied-at')
    ap.add_argument('--removed-at')
    ap.add_argument('--out')
    ap.add_argument('--agreement-episode', metavar='RUN/EPISODE',
                    help='write <RUN/EPISODE>/eval-seq/MODEL-AGREEMENT.json once, after the evaluator sealed and read truth')
    ap.add_argument('--agreement-campaign', metavar='POST_SEAL_DIR',
                    help='recompute <POST_SEAL_DIR>/MODEL-AGREEMENT-CAMPAIGN.json over every episode of its run/')
    a = ap.parse_args(argv)
    if a.agreement_episode or a.agreement_campaign:
        if (a.agreement_episode and a.agreement_campaign) or a.ledger or a.scores or a.out or a.root:
            ap.error('--agreement-episode and --agreement-campaign each stand alone: they write their own evaluator path')
        try:
            if a.agreement_episode:
                path, status = write_episode_agreement(a.agreement_episode)
                print('Model agreement %s: %s  (%s %s)' % (os.path.basename(os.path.abspath(a.agreement_episode)),
                                                         summary_line(common.read_json(path)), status, path))
            else:
                path = write_campaign_agreement(a.agreement_campaign)
                print('Model agreement: %s  %s' % (summary_line(common.read_json(path)), path))
        except (AgreementRefused, OSError, ValueError) as e:
            print('refused: %s' % e, file=sys.stderr)
            return 2
        return 0
    sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
    import protected_paths
    why = protected_paths.first_problem([('--out', a.out)])
    if why:
        print('refused: %s' % why, file=sys.stderr)
        return 2
    if a.scores:
        if not (a.target and a.applied_at and a.removed_at) or a.ledger:
            ap.error('--scores needs --target, --applied-at and --removed-at, and no --ledger')
        json.dump(describe(a.scores, a.target, a.applied_at, a.removed_at), sys.stdout, indent=1, sort_keys=True)
        print()
        return 0
    if not a.ledger:
        ap.error('give --ledger, or --scores with --target, --applied-at and --removed-at')
    if not os.path.isfile(a.ledger):
        print('refused: --ledger %s is not a file (a driver campaign ledger, one JSON event per line)' % a.ledger, file=sys.stderr)
        return 2
    try:
        doc = from_ledger(a.ledger, a.root)
    except (OSError, ValueError) as e:
        print('refused: --ledger %s cannot be read as a driver campaign ledger (%s)' % (a.ledger, e), file=sys.stderr)
        return 2
    if a.out:
        with open(a.out, 'x') as f:
            json.dump(doc, f, indent=1, sort_keys=True)
            f.write('\n')
    print(render(doc))
    return 0


if __name__ == '__main__':
    sys.exit(main())
