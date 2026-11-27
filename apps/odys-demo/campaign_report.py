"""One report of a driver campaign from its ledger and the records already written for it (stdlib; read-only; writes only
--out-md / --out-json). EVALUATOR PLANE: it names the injected faults; never stage it for the Brain-safe server.

Per launched scenario it joins, exactly as recorded:
  Factory      the sealed outcome from the ledger (result, effect, recovery, cleanup, guard ticks, seal);
  science      Q1 / Q2, from a requalification index when one is given (--requalification), else from the step record
               written at the time (which may say MISSING);
  models       what each SHADOW stream said during each journalled fault (model_detection.py);
  Brain        decisions, the first decision as the 5 s evaluator judged it, and the SEQ-2.2 outcome with its reasons;
  governance   dispositions and executor calls.
A record that does not exist is shown as "not recorded". Nothing is re-evaluated, re-thresholded or summarised into a
rate: every row is one episode. The ledger's terminal event is quoted as it is; a stopped campaign is reported as stopped.

  python3 -I -B apps/odys-demo/campaign_report.py --ledger <LEDGER.jsonl> [--root <post-seal root>]
      [--requalification <REQUALIFICATION-INDEX.json>] [--out-md FILE] [--out-json FILE]
"""
import argparse
import glob
import hashlib
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import model_detection  # noqa: E402

SCHEMA = 'odys.evaluator.campaign-report.v1'
NA = 'not recorded'


def load(p):
    try:
        with open(p) as f:
            return json.load(f)
    except (OSError, ValueError):
        return None


def sha(p):
    with open(p, 'rb') as f:
        return hashlib.sha256(f.read()).hexdigest()


def science_from_index(index):
    out = {}
    for row in (index or {}).get('scenarios') or []:
        for e in ((row.get('requalification') or {}).get('episodes')) or []:
            out[e.get('episode_id')] = {'q1': e.get('q1'), 'q2': e.get('q2'), 'q1_reasons': e.get('q1_reasons'), 'q2_reasons': e.get('q2_reasons'),
                                        'source': 'requalified by %s' % str(((index or {}).get('requalified_by') or {}).get('source_git_sha'))[:12]}
    return out


def science_recorded(out_dir):
    s = load(os.path.join(out_dir, 'episode-science', 'EPISODE-SCIENCE-STEP.json'))
    if not isinstance(s, dict):
        return {}, None
    by = {}
    for e in s.get('episodes') or []:
        key = e.get('episode_id') or (e.get('lifecycle') or '').split('/')[4:5] and (e.get('lifecycle') or '').split('/')[4]
        by[key] = {'q1': e.get('q1'), 'q2': e.get('q2'), 'q1_reasons': e.get('q1_reasons'), 'q2_reasons': e.get('q2_reasons'),
                   'source': 'as recorded at the time (step status %s)' % s.get('status')}
    return by, s.get('error')


def brain_row(out_dir, eid):
    run = os.path.join(out_dir, 'run')
    summ = load(os.path.join(run, 'SUMMARY.brain.json')) or {}
    ep = next((e for e in summ.get('episodes') or [] if e.get('episode_id') == eid), None)
    if ep is None:
        return None
    row = {'decisions': ep.get('n_decisions'), 'final_reason': ep.get('final_reason'), 'produced_by': summ.get('source_git_sha'),
           'view': (ep.get('view') or {}).get('used'), 'models': {s: v.get('status_counts') for s, v in sorted((((ep.get('models_summary') or {}).get('streams')) or {}).items())}}
    s5 = load(os.path.join(run, 'evaluator', 'SEQUENCE-SUMMARY.5s.json')) or load(os.path.join(run, 'evaluator', 'SEQUENCE-SUMMARY.json')) or {}
    d = next((x for x in s5.get('episodes_detail') or [] if x.get('episode_id') == eid), None)
    if d:
        row['first_decision'] = d.get('first_decision')
        row['sequence_overall'] = d.get('overall')
        row['recovered_by'], row['brain_credited_for_recovery'] = d.get('recovered_by'), d.get('brain_credited_for_recovery')
        row['final_diagnosis'] = (d.get('trajectory') or {}).get('final_diagnosis')
        row['leakage_ok'], row['sealed_before_truth'] = d.get('leakage_ok'), d.get('sealed_before_truth')
    e22 = load(os.path.join(out_dir, 'eval-seq2-2', eid, 'eval-seq', 'DECISION-EVAL-SEQ-2.2.json'))
    if e22:
        c = e22.get('counts') or {}
        row['seq2_2'] = {'outcome': e22.get('outcome'), 'reasons': e22.get('reasons'), 'detection': (e22.get('detection') or {}).get('verdict'),
                         'blinding': e22.get('blinding'), 'evaluation_mode': e22.get('evaluation_mode'), 'action': c.get('action'),
                         'decision_reasons': c.get('reasons')}
    g = load(os.path.join(run, eid, 'governance-seq', 'SEQUENCE-GOVERNANCE.json'))
    if g:
        row['governance'] = {'dispositions': (g.get('counts') or {}).get('dispositions'), 'executor_calls': g.get('executor_factory_calls_run'),
                             'execution': g.get('execution')}
    return row


def build(ledger, root=None, index_path=None):
    root = root or os.path.dirname(os.path.abspath(ledger))
    with open(ledger) as f:
        events = [json.loads(line) for line in f if line.strip()]
    start = next((e for e in events if e.get('event') == 'CAMPAIGN_START'), {})
    end = events[-1] if events and events[-1].get('event') in ('CAMPAIGN_END', 'CAMPAIGN_STOP') else None
    index = load(index_path) if index_path else None
    requal = science_from_index(index)
    md = model_detection.from_ledger(ledger, root)
    faults = {}
    for r in md['rows']:
        faults.setdefault(r['episode_id'], []).append(r)
    rows = []
    for e in events:
        if e.get('event') != 'SCENARIO':
            continue
        out_dir = os.path.join(root, e.get('campaign_id') or '-')
        recorded, step_error = science_recorded(out_dir)
        for ep in e.get('episodes') or []:
            eid = ep.get('episode_id')
            sci = requal.get(eid) or recorded.get(eid) or recorded.get(ep.get('key')) or {'q1': NA, 'q2': NA, 'source': NA}
            rows.append({'scenario': e.get('scenario'), 'episode_id': eid, 'campaign_id': e.get('campaign_id'),
                         'factory': {k: ep.get(k) for k in ('result', 'episode_result', 'manifestation', 'recovery', 'cleanup', 'seal_sha256', 'reasons')},
                         'guard_breaching_ticks': (e.get('guard_breaching_ticks') or {}).get(ep.get('key')),
                         'science': sci, 'science_step_error_at_the_time': step_error,
                         'faults': faults.get(eid) or [], 'brain': brain_row(out_dir, eid)})
    launched = [r['scenario'] for r in rows]
    return {'schema': SCHEMA, 'plane': 'EVALUATOR', 'ledger': {'path': os.path.abspath(ledger), 'sha256': sha(ledger), 'events': len(events)},
            'driver_campaign': {'mode': start.get('mode'), 'started_at': start.get('at'), 'scenarios_planned': start.get('scenarios') or [],
                                'produced_by_odys_commit': start.get('frozen_odys'),
                                'terminal_event': {k: end.get(k) for k in ('event', 'at', 'reason') if k in end} if end else None},
            'scenarios_never_launched': [s for s in start.get('scenarios') or [] if s not in launched],
            'requalification_index': None if index is None else {'path': os.path.abspath(index_path), 'sha256': sha(index_path)},
            'statement': 'Every row is one episode, as recorded. SHADOW model verdicts and OBSERVE-only Brain decisions: nothing was '
                         'executed. Not a detection rate, not a qualification. A Factory VALID result is not a qualified experiment.',
            'episodes': rows}


def reasons(event):
    """The stop reasons of a ledger event as a list: the driver writes a list, an older or hand-written ledger may hold one string."""
    r = event.get('reason')
    return [r] if isinstance(r, str) else [str(x) for x in (r or [])]


def render(doc):
    dc, te = doc['driver_campaign'], doc['driver_campaign']['terminal_event']
    out = ['# Campaign report: %s' % os.path.basename(doc['ledger']['path']), '',
           'Ledger sha256 `%s`, %d events. Mode %s, started %s, episodes produced by ODYS commit `%s`.' % (
               doc['ledger']['sha256'][:12], doc['ledger']['events'], dc['mode'], dc['started_at'], str(dc['produced_by_odys_commit'])[:8]), '',
           '**Terminal event: %s**%s%s' % (te['event'] if te else 'NONE RECORDED (the driver may still be running)',
                                          ' at %s' % te.get('at') if te else '', ', reason `%s`' % '; '.join(reasons(te)) if te and te.get('reason') else ''), '',
           'Launched: %d of %d planned scenarios. Never launched: %s.' % (len(doc['episodes']), len(dc['scenarios_planned']), ', '.join(doc['scenarios_never_launched']) or 'none'), '',
           doc['statement'], '', '## Factory outcome and episode science', '',
           '| Scenario | Episode | Factory result | Effect | Recovery | Cleanup | Guard ticks | Q1 | Q2 | Science source |', '|---|---|---|---|---|---|---|---|---|---|']
    for r in doc['episodes']:
        f, s = r['factory'], r['science']
        out.append('| %s | `%s` | %s | %s | %s | %s | %s | %s | %s | %s |' % (
            r['scenario'], r['episode_id'], f['episode_result'] or f['result'], f['manifestation'], f['recovery'], f['cleanup'], r['guard_breaching_ticks'],
            s['q1'], s['q2'], s['source']))
    streams = sorted({m for r in doc['episodes'] for x in r['faults'] for m in (x.get('cells') or {})})
    out += ['', '## Model streams during each fault (SHADOW)', '', 'Cell: alarmed fault windows / fault windows of the target service, then the first-alarm delay.', '',
            '| Scenario | Fault | Target | ' + ' | '.join(streams) + ' |', '|---|---|---|' + '---|' * len(streams)]
    for r in doc['episodes']:
        for x in r['faults']:
            if x['status'] == 'DESCRIBED':
                out.append('| %s | %s | %s | %s |' % (r['scenario'], x['fault_id'], x['target'], ' | '.join(x['cells'].get(m, '—') for m in streams)))
            else:
                out.append('| %s | %s | — | %s |' % (r['scenario'], x.get('fault_id') or '—', ' | '.join([x['why']] + [''] * (len(streams) - 1))))
    out += ['', '## Brain (OBSERVE; no executor)', '',
            '| Scenario | Decisions | First decision (5 s evaluator) | Final diagnosis | Sequence | SEQ-2.2 outcome | SEQ-2.2 decision reasons | Recovered by | Final reason |',
            '|---|---|---|---|---|---|---|---|---|']
    for r in doc['episodes']:
        b = r['brain']
        if not b:
            out.append('| %s | %s | | | | | | | |' % (r['scenario'], 'no Brain run (%s)' % (r['factory']['episode_result'] or r['factory']['result'])))
            continue
        fd, s22 = b.get('first_decision') or {}, b.get('seq2_2') or {}
        first = '%s at %s s; diagnosis %s; action %s' % (fd.get('detection'), fd.get('delay_s'), fd.get('diagnosis'), fd.get('action')) if fd else NA
        out.append('| %s | %s | %s | %s | %s | %s | %s | %s | %s |' % (
            r['scenario'], b.get('decisions'), first, b.get('final_diagnosis', NA), b.get('sequence_overall', NA), s22.get('outcome', NA),
            json.dumps(s22.get('decision_reasons'), sort_keys=True) if s22 else NA,
            '%s (Brain credited: %s)' % (b.get('recovered_by'), b.get('brain_credited_for_recovery')) if 'recovered_by' in b else NA, b.get('final_reason')))
    out += ['', '## Governance', '', '| Scenario | Dispositions | Executor calls | Execution |', '|---|---|---|---|']
    for r in doc['episodes']:
        g = (r['brain'] or {}).get('governance')
        out.append('| %s | %s | %s | %s |' % (r['scenario'], json.dumps(g['dispositions'], sort_keys=True) if g else NA,
                                             g['executor_calls'] if g else NA, g['execution'] if g else NA))
    return '\n'.join(out) + '\n'


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--ledger', required=True)
    ap.add_argument('--root')
    ap.add_argument('--requalification')
    ap.add_argument('--out-md')
    ap.add_argument('--out-json')
    a = ap.parse_args(argv)
    import protected_paths
    why = protected_paths.first_problem([('--out-json', a.out_json), ('--out-md', a.out_md)])
    if why:
        print('refused: %s' % why, file=sys.stderr)
        return 2
    for opt, path in (('--ledger', a.ledger), ('--requalification', a.requalification)):
        if path is not None and not os.path.isfile(path):
            print('refused: %s %s is not a file' % (opt, path), file=sys.stderr)
            return 2
    try:
        doc = build(a.ledger, a.root, a.requalification)
    except (OSError, ValueError) as e:
        print('refused: the ledger %s or its records cannot be read (%s)' % (a.ledger, e), file=sys.stderr)
        return 2
    text = render(doc)
    for path, body in ((a.out_json, json.dumps(doc, indent=1, sort_keys=True) + '\n'), (a.out_md, text)):
        if path:
            with open(path, 'x') as f:
                f.write(body)
    print(text)
    return 0


if __name__ == '__main__':
    sys.exit(main())
