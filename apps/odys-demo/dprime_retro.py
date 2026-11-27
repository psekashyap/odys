"""Rule D' (D-PRIME-1) RETROSPECTIVE driver: the preregistered analysis over sealed-shape dual-cadence archives.

Per episode (one `<run> <episode-id> ...` line of --episodes):
  view     <reshape>/<id>/brainview-5s.json   sha256 == <reshape>/<id>/BRAINVIEW-5S.sha256 == the archive manifest entry
  record   observation/brain-metrics-5s.json  read from <reshape>/<id>/archive.tar.zst (archive sha256 == archive.sha256
           and COMPLETE; member sha256 and size == the manifest entry; zstd CLI)
  scrapes  <captures>/<run>.raw.json          the raw scrape (range-vector) capture of the same selector
then telemetry_acceptance_dprime.assess and .controls. Writes <out>/<id>.assess.json, <out>/<id>.controls.json and
<out>/SUMMARY.json. Read-only on every input.

    python3 -I -B apps/odys-demo/dprime_retro.py --episodes E --reshape D --captures D --out D
"""
import argparse
import hashlib
import json
import os
import subprocess
import sys
import tarfile

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import telemetry_acceptance_dprime as dp  # noqa: E402


def sha(b):
    return hashlib.sha256(b).hexdigest()


def archive_members(path, want):
    """(archive sha256, {member: bytes}) streaming: the archive is never held decompressed."""
    h = hashlib.sha256()
    with open(path, 'rb') as fh:
        for b in iter(lambda: fh.read(1 << 20), b''):
            h.update(b)
    out = {}
    with open(path, 'rb') as fh:
        p = subprocess.Popen(['zstd', '-dc'], stdin=fh, stdout=subprocess.PIPE)
        with tarfile.open(fileobj=p.stdout, mode='r|') as tf:
            for m in tf:
                if m.name in want:
                    out[m.name] = tf.extractfile(m).read()
        while p.stdout.read(1 << 20):     # addendum A1: drain the tar trailer, or zstd dies of SIGPIPE
            pass
        p.stdout.close()
        if p.wait() != 0:
            raise SystemExit('zstd failed on %s' % path)
    return h.hexdigest(), out


def one(run, eid, reshape, captures, out):
    d = os.path.join(reshape, eid)
    with open(os.path.join(d, 'archive.sha256')) as fh:
        want_arch = fh.read().split()[0]
    with open(os.path.join(d, 'COMPLETE')) as fh:
        complete = json.load(fh)
    got_arch, mem = archive_members(os.path.join(d, 'archive.tar.zst'), {'manifest.json', 'observation/brain-metrics-5s.json'})
    man = json.loads(mem['manifest.json'])
    ent = {e['path']: e for e in man['entries']}
    rec_b = mem['observation/brain-metrics-5s.json']
    with open(os.path.join(d, 'brainview-5s.json'), 'rb') as fh:
        view_sha = sha(fh.read())
    with open(os.path.join(d, 'BRAINVIEW-5S.sha256')) as fh:
        want_view = fh.read().split()[0]
    checks = {'archive_sha256': got_arch == want_arch == complete['archive_sha256'],
              'record_member': ent['observation/brain-metrics-5s.json']['sha256'] == sha(rec_b)
              and ent['observation/brain-metrics-5s.json']['size'] == len(rec_b)
              and ent['observation/brain-metrics-5s.json']['class'] == 'EVALUATOR',
              'view_member': ent['brain/brainview-5s.json']['sha256'] == view_sha == want_view
              and ent['brain/brainview-5s.json']['class'] == 'BRAIN'}
    if not all(checks.values()):
        raise SystemExit('%s: input integrity %s' % (eid, checks))
    view = dp.load_view_metrics(os.path.join(d, 'brainview-5s.json'))
    record = json.loads(rec_b)
    del rec_b, mem
    scrapes = dp.load_scrapes(os.path.join(captures, run + '.raw.json'))
    a = dp.assess(view, record, scrapes)
    c = dp.controls(view, record, scrapes)
    for name, obj in (('assess', a), ('controls', c)):
        with open(os.path.join(out, '%s.%s.json' % (eid, name)), 'w') as fh:
            json.dump(dict(obj, inputs={'run': run, 'episode_id': eid, 'view_sha256': view_sha, 'archive_sha256': got_arch,
                                        'record_sha256': ent['observation/brain-metrics-5s.json']['sha256']}),
                      fh, indent=1, sort_keys=True)
    codes = {}
    for x in a['dprime']['series']:
        for k in x['failures']:
            codes[k] = codes.get(k, 0) + 1
    return {'run': run, 'verdict': a['verdict'], 'frozen_verdict': a['frozen']['verdict'],
            'frozen_failures': a['frozen']['failures'], 'failures': a['failures'],
            'counter_series': a['dprime']['counter_series'], 'below_3_preroll': len(a['dprime']['series']),
            'born_in_window_verified': a['dprime']['born_in_window_verified'], 'failure_codes': codes,
            'controls': {k: {x: v[x] for x in ('constructed', 'failed', 'codes') if x in v} | ({'met': v['met']} if 'met' in v else {})
                         for k, v in c.items()}}


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument('--episodes', required=True)
    ap.add_argument('--reshape', required=True)
    ap.add_argument('--captures', required=True)
    ap.add_argument('--out', required=True)
    a = ap.parse_args(argv)
    os.makedirs(a.out, exist_ok=False)
    summary = {'rule': dp.RULE, 'frozen_sha256': dp.FROZEN_SHA256, 'episodes': {}}
    with open(a.episodes) as fh:
        lines = [ln.split() for ln in fh if ln.strip()]
    for run, eid, *_ in lines:
        r = one(run, eid, a.reshape, a.captures, a.out)
        summary['episodes'][eid] = r
        print(eid, r['run'], r['verdict'], '| frozen', r['frozen_verdict'], '| below-3 %d verified %d' % (
            r['below_3_preroll'], r['born_in_window_verified']), r['failure_codes'],
            {k: '%d/%d' % (v['failed'], v['constructed']) for k, v in r['controls'].items()}, flush=True)
    tot = {}
    for r in summary['episodes'].values():
        for k, v in r['controls'].items():
            t = tot.setdefault(k, {'constructed': 0, 'failed': 0})
            t['constructed'] += v['constructed']
            t['failed'] += v['failed']
    summary['controls_total'] = tot
    summary['controls_valid'] = all(tot[k]['constructed'] > 0 and tot[k]['failed'] == tot[k]['constructed']
                                    for k in ('N1', 'N1b', 'N2a', 'N3'))
    with open(os.path.join(a.out, 'SUMMARY.json'), 'w') as fh:
        json.dump(summary, fh, indent=1, sort_keys=True)
    print('controls', tot, 'VALID' if summary['controls_valid'] else 'NOT VALIDATED')
    return 0


if __name__ == '__main__':
    sys.exit(main())
