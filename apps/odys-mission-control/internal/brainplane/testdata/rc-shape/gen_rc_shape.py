"""Regenerate the release-candidate (RC-1..RC-4) BrainView parity views and their oracle verdicts.

    python3 -I internal/brainplane/testdata/rc-shape/gen_rc_shape.py "$(<oracle builder>)"

The base is the reduced Factory P6 f06 view (factory/tests/fixtures/brainview_episodes/f06/brainview.json, SYNTHETIC in the public
tree), made canonical by the oracle's own marshal. Every variant adds or breaks exactly one candidate feature; the values
are SYNTHETIC test data, never a real capture, and every instant is derived from the base view (its window start and its
first Deployment rollout event). MANIFEST.json records each file's sha256 and the oracle's verdict through rc-view-check,
and the oracle's identity (RC-ORACLE.json): in the public tree the oracle is built from the release arena tree's BRAIN_5S
projection (the released form of the candidate shape), because the candidate revision eb3f29d7 is not part of it; on the
previous cases its verdicts equal the candidate's on every file.
"""
import calendar
import copy
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
import time

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.abspath(os.path.join(HERE, '..', '..', '..', '..', '..', '..'))
F06 = os.path.join(REPO, 'factory', 'tests', 'fixtures', 'brainview_episodes', 'f06', 'brainview.json')


def canon(oracle, view):
    with tempfile.TemporaryDirectory() as d:
        a, b = os.path.join(d, 'in.json'), os.path.join(d, 'out.json')
        with open(a, 'w') as fh:
            json.dump(view, fh)
        subprocess.run([oracle, 'canon', a, b], check=True)
        with open(b, 'rb') as fh:
            return fh.read()


def series(name, svc, samples, **labels):
    s = {'name': name, 'service': svc}
    s.update(labels)
    s['samples'] = samples
    return s


def epoch(s):
    m = re.fullmatch(r'(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(\.\d+)?Z', s)
    return calendar.timegm(time.strptime(m.group(1), '%Y-%m-%dT%H:%M:%S')), m.group(2) or ''


def shifted(s, d):
    """s moved by d whole seconds, its fraction digits kept as written."""
    sec, frac = epoch(s)
    return time.strftime('%Y-%m-%dT%H:%M:%S', time.gmtime(sec + d)) + frac + 'Z'


def main(oracle):
    with open(F06) as fh:
        base = json.load(fh)
    start = base['window']['start']
    roll = min((e['at'] for e in base['kubernetes']['events'] if e['object_kind'] == 'Deployment' and e['reason'] == 'ScalingReplicaSet'),
               key=lambda s: epoch(s)[0])
    t1 = shifted(roll, 0)                        # the first rollout event (whole second)
    t2 = shifted(roll, 5)
    pre_ok = shifted(start, -15)                 # start - 15 s
    pre_long = shifted(start, -16)               # start - 16 s
    pre_in = shifted(start, -10)                 # start - 10 s
    whole = time.strftime('%Y-%m-%dT%H:%M:%S', time.gmtime(epoch(start)[0]))
    before_preroll = shifted(whole + 'Z', -19)   # earlier than start - 15 s
    in_preroll = shifted(whole + 'Z', -9)        # inside [start - 15 s, start)

    def var(f):
        v = copy.deepcopy(base)
        f(v)
        return v

    good = {
        'base-72427b7': var(lambda v: None),
        'rc1-attempts': var(lambda v: v['metrics'].extend([
            series('downstream_attempts_total', 'svc-001', [{'at': t1, 'value': 3}, {'at': t2, 'value': 5}], call_slot='c0', attempt='first'),
            series('downstream_attempts_total', 'svc-001', [{'at': t2, 'value': 1}], call_slot='c0', attempt='retry'),
            series('downstream_attempts_total', 'svc-001', [{'at': t2, 'value': 1}], call_slot='c1', attempt='other')])),
        'rc2-scrape-timestamps': var(lambda v: v['metrics'].append(
            series('scrape_timestamp_seconds', 'svc-001', [{'at': t1, 'value': epoch(t1)[0] - 0.1}, {'at': t2, 'value': epoch(t2)[0] - 0.1}]))),
        'rc3-routing-slot': var(lambda v: v['metrics'].append(
            series('downstream_calls_total', 'svc-000', [{'at': t1, 'value': 2}], call_slot='r0', outcome='ok'))),
        'rc4-preroll': var(lambda v: (v['window'].__setitem__('metrics_from', pre_ok), v['metrics'].append(
            series('http_requests_total', 'svc-001', [{'at': pre_in, 'value': 1}, {'at': t1, 'value': 4}], endpoint='/work', status='200')))),
    }
    good['rc-all'] = var(lambda v: (v['window'].__setitem__('metrics_from', pre_ok),
                                    v['metrics'].extend(good['rc1-attempts']['metrics'][len(base['metrics']):]
                                                        + good['rc2-scrape-timestamps']['metrics'][-1:]
                                                        + good['rc3-routing-slot']['metrics'][-1:])))
    files = {}
    for name, v in good.items():
        files[name + '.json'] = canon(oracle, v)
    # refusals: one broken rule each, written from a canonical sibling so the rule (not form) decides
    def broken(src, f):
        v = json.loads(files[src + '.json'])
        f(v)
        return json.dumps(v, separators=(',', ':'), ensure_ascii=False).encode()
    files['bad-preroll-16s.json'] = broken('rc4-preroll', lambda v: v['window'].__setitem__('metrics_from', pre_long))
    files['bad-preroll-after-start.json'] = broken('rc4-preroll', lambda v: v['window'].__setitem__('metrics_from', t1))
    files['bad-sample-before-preroll.json'] = broken('rc4-preroll', lambda v: [s['samples'].insert(0, {'at': before_preroll, 'value': 0})
                                                                               for s in v['metrics'] if s['name'] == 'http_requests_total' and s['samples'][0]['at'] == pre_in])
    files['bad-sample-before-start-no-preroll.json'] = broken('base-72427b7', lambda v: v['metrics'][0]['samples'].insert(0, {'at': pre_in, 'value': 0}))
    files['bad-log-in-preroll.json'] = broken('rc4-preroll', lambda v: v['kubernetes']['events'][0].__setitem__('at', in_preroll))
    files['bad-attempt-value.json'] = broken('rc1-attempts', lambda v: [s.__setitem__('attempt', 'fault-injected') for s in v['metrics'] if s.get('attempt') == 'retry'])
    files['bad-attempt-on-calls.json'] = broken('rc3-routing-slot', lambda v: [s.__setitem__('attempt', 'first') for s in v['metrics'] if s.get('call_slot') == 'r0'])
    files['bad-call-slot.json'] = broken('rc3-routing-slot', lambda v: [s.__setitem__('call_slot', 'x0') for s in v['metrics'] if s.get('call_slot') == 'r0'])
    files['bad-unknown-field.json'] = broken('rc1-attempts', lambda v: [s.__setitem__('attempts', 'first') for s in v['metrics'] if s.get('attempt') == 'first'])
    files['bad-scrape-extra-label.json'] = broken('rc2-scrape-timestamps', lambda v: [s.__setitem__('endpoint', '/work') for s in v['metrics'] if s['name'] == 'scrape_timestamp_seconds'])
    for name, raw in files.items():
        with open(os.path.join(HERE, name), 'wb') as fh:
            fh.write(raw)
    out = subprocess.run([oracle, 'verify'] + [os.path.join(HERE, n) for n in sorted(files)], check=True, capture_output=True, text=True).stdout
    cases = []
    for line in out.splitlines():
        r = json.loads(line)
        cases.append({'file': os.path.basename(r['file']), 'sha256': r['sha256'], 'oracle_verdict': r['verdict'], 'oracle_error': r['error'][:300]})
    with open(os.path.join(os.path.dirname(oracle), 'RC-ORACLE.json')) as fh:
        oracle_rec = json.load(fh)
    with open(os.path.join(HERE, 'MANIFEST.json'), 'w') as fh:
        json.dump({'note': 'SYNTHETIC variants of the reduced P6 f06 view (itself SYNTHETIC); verdicts of rc-view-check (oracle names its arena tree)',
                   'oracle': oracle_rec, 'cases': cases}, fh, indent=1, sort_keys=True)
        fh.write('\n')
    print('%d views: %s' % (len(cases), ', '.join('%s=%s' % (c['file'], c['oracle_verdict']) for c in cases)))


if __name__ == '__main__':
    main(sys.argv[1])
