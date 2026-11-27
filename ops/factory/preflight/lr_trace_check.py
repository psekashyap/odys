"""LOCAL-RESEARCH-V1 post-run trace-collection check (read-only), the GO-1B review's required check B-1.

Usage: lr_trace_check.py <stage-dir>      (e.g. <root>/episodes/P000002/gate-a)

DQ v4 TRACE_SPANS_NO_LOSS proves no hole / drop / reject in the guard's readings, but never that a span was received. This
check accepts the stage's trace collection as genuinely operational only if its guard ledger (state/GUARD-LEDGER.jsonl) has:
  1. a PHASE record entering RUNNING;
  2. a trace-sink reading on every TICK in phase RUNNING, each with numeric received / dropped / rejected counters;
  3. received > 0, never decreasing across RUNNING ticks, and strictly increasing over the RUNNING span (spans flowed);
  4. dropped == 0 and rejected == 0 on every reading.
Exit 0 = OPERATIONAL, 4 = NOT_OPERATIONAL (prints the reasons as JSON).
"""
import json, os, sys


def check(stage):
    evs = [json.loads(l) for l in open(os.path.join(stage, 'state', 'GUARD-LEDGER.jsonl')) if l.strip()]
    why = []
    if not any(e.get('stage') == 'PHASE' and (e.get('data') or {}).get('phase') == 'RUNNING' for e in evs):
        why.append('the guard never entered RUNNING')
    num = lambda v: isinstance(v, (int, float)) and not isinstance(v, bool) and v == v and v >= 0
    run = [e for e in evs if e.get('stage') == 'TICK' and (e.get('data') or {}).get('phase') == 'RUNNING']
    rec = []
    for e in run:
        t = ((e['data'].get('observed') or {}).get('trace'))
        if not isinstance(t, dict) or not all(num(t.get(k)) for k in ('received', 'dropped', 'rejected')):
            why.append('RUNNING tick seq %s has no complete trace-sink reading' % e.get('seq'))
            continue
        if t['dropped'] or t['rejected']:
            why.append('RUNNING tick seq %s: dropped=%s rejected=%s' % (e.get('seq'), t['dropped'], t['rejected']))
        rec.append(t['received'])
    if run and not rec:
        why.append('no RUNNING tick carries a trace reading')
    if rec:
        if rec[-1] <= 0:
            why.append('no span was received')
        if any(b < a for a, b in zip(rec, rec[1:])):
            why.append('received decreased between RUNNING ticks')
        if len(rec) < 2 or rec[-1] <= rec[0]:
            why.append('received did not increase over the RUNNING span (%s)' % (rec[:1] + rec[-1:]))
    out = {'stage': stage, 'verdict': 'OPERATIONAL' if not why else 'NOT_OPERATIONAL', 'running_ticks': len(run), 'readings': len(rec),
           'received_first_last': [rec[0], rec[-1]] if rec else None, 'reasons': why}
    print(json.dumps(out, sort_keys=True))
    return 0 if not why else 4


if __name__ == '__main__':
    if len(sys.argv) != 2:
        print(__doc__)
        sys.exit(2)
    sys.exit(check(sys.argv[1]))
