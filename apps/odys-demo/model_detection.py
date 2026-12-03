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

  python3 -I -B apps/odys-demo/model_detection.py --ledger <LEDGER.jsonl> [--root <post-seal root>] [--out FILE]
  python3 -I -B apps/odys-demo/model_detection.py --scores <dir of score records> --target <service> \\
      --applied-at <UTC> --removed-at <UTC>

--root defaults to the ledger's own directory (<root>/<campaign_id>/run/<episode>/models/scores). The method is the one
used for the 2026-11-20 campaign report; test_model_detection.py pins it.
"""
import argparse
import datetime as dt
import glob
import json
import os
import re
import sys

SCHEMA = 'odys.evaluator.model-detection.v1'
FIELDS = ('scored', 'not_scoreable', 'pre_fault_alarms_target', 'pre_fault_alarms_any', 'pre_fault_windows_target', 'fault_windows_target',
          'fault_alarms_target', 'fault_alarms_other_services', 'post_fault_alarms_target')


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
    (applied, removed) are fault windows; later windows are post-fault."""
    a, r = ts(applied_at), ts(removed_at)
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
            continue
        o['scored'] += 1
        alarm = s.get('verdict') == 'ANOMALOUS'
        if w1 <= a:
            o['pre_fault_alarms_any'] += alarm
            if sub == target:
                o['pre_fault_windows_target'] += 1
                o['pre_fault_alarms_target'] += alarm
        elif w0 < r and w1 > a:
            if sub == target:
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
        elif sub == target:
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


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--ledger')
    ap.add_argument('--root')
    ap.add_argument('--scores')
    ap.add_argument('--target')
    ap.add_argument('--applied-at')
    ap.add_argument('--removed-at')
    ap.add_argument('--out')
    a = ap.parse_args(argv)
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
