"""DPRIME-ACCEPT-1: the evaluator-side, separately versioned D' acceptance verdict of one sealed dual-cadence episode.

SI3 gate G7. Integrates the PREREGISTERED rule D-PRIME-1 (telemetry_acceptance_dprime.py; preregistration ae3e06ab,
addendum A1 3aa4b627; both files sha256-pinned here and imported unchanged) beside the UNCHANGED frozen rule D
(telemetry_acceptance.py, sha256 448869694962c84f...), with provenance. THE EVALUATOR PLANE: it reads the EVALUATOR-class
raw member observation/brain-metrics-5s.json; nothing here is a Brain input, and nothing here selects the Brain's view.

Inputs, all read-only, all integrity-checked before use (any failure refuses; it is never a verdict):
  archive   <archive dir>/archive.tar.zst  sha256 == archive.sha256 (== COMPLETE and the dataset record's archive_sha256)
  record    the sealed dataset record: brainview_5s_status ARCHIVED and brainview_5s_sha256 == the manifest's
            brain/brainview-5s.json entry (class BRAIN) == that member's bytes; observation/brain-metrics-5s.json
            sha256/size == its manifest entry, class EVALUATOR
  scrapes   OPTIONAL raw scrape capture (a Prometheus range-vector read of the same selector over (metrics_from, end]).
            It is NOT an archive member of any Factory release: when given, it is an EXTERNAL, non-archived input and is
            reported as such with its sha256.

D' needs the raw scrape samples (its J join reads the record; D1 and D3-D6 read only the capture: real scrape instants,
the target's `up` series, absence before birth, backing and completeness). The archived record is a 5 s RANGE READ:
every sample sits on the query grid metrics_from + 5 s k and a gap is filled from the 5 m lookback, which is exactly
what D' must see through. It is therefore never used as, or turned into, a capture. Without a capture the verdict is
NOT_EVALUABLE_DPRIME_1 with the reason; NOT_EVALUABLE is never a pass.

Verdict strings, matched EXACTLY (never by prefix): PASS iff verdict == 'GENUINE_5S_VERIFIED_DPRIME_1'.
  GENUINE_5S_VERIFIED_DPRIME_1 | NOT_VERIFIED_DPRIME_1 | NOT_EVALUABLE_DPRIME_1
The frozen rule D verdict (GENUINE_5S_VERIFIED | NOT_VERIFIED) is reported beside it, unchanged.

    python3 -I -B apps/odys-demo/dprime_acceptance.py assess --archive-dir D --dataset-record R [--scrapes S] [--controls] --out F
    python3 -I -B apps/odys-demo/dprime_acceptance.py batch --scenarios PACK/evaluator/SCENARIOS.json [--captures MAP.json] \
        [--controls] --out DIR
"""
import argparse
import hashlib
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
PINNED = {'telemetry_acceptance.py': '448869694962c84f5ae3692cc6a6e1fe125a4eea78b566ce8adf31b2b8033dfd'}


def _sha_file(p):
    h = hashlib.sha256()
    with open(p, 'rb') as fh:
        for b in iter(lambda: fh.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


def _sha(b):
    return hashlib.sha256(b).hexdigest()


import telemetry_acceptance_dprime as dp  # noqa: E402  (asserts the frozen rule D sha256 itself)
import telemetry_acceptance as ta  # noqa: E402
import dprime_retro  # noqa: E402  (archive streaming only)

# D-PRIME-1 as preregistered (ae3e06ab) + addendum A1 (3aa4b627): the rule file as of 3aa4b627 (unchanged since; run 2)
PINNED_DPRIME = {'telemetry_acceptance_dprime.py': '9f6231a92ad43141bd64b481d85968e5b6470b6eb3a6d7538c73c57ff22540cc'}
for _n, _h in dict(PINNED, **PINNED_DPRIME).items():
    if _sha_file(os.path.join(HERE, _n)) != _h:
        raise SystemExit('REFUSED: %s is not the pinned rule file (sha256 mismatch)' % _n)

VERSION = 'DPRIME-ACCEPT-1'
SCHEMA = 'odys.telemetry-acceptance.dprime-verdict.v1'
RULE = dp.RULE
PREREG_COMMIT = 'ae3e06ab'
ADDENDUM_A1_COMMIT = '3aa4b627'
VERDICT_OK, VERDICT_NO = dp.VERDICT_OK, dp.VERDICT_NO
VERDICT_NOT_EVALUABLE = 'NOT_EVALUABLE_DPRIME_1'
VERDICTS = (VERDICT_OK, VERDICT_NO, VERDICT_NOT_EVALUABLE)
FROZEN_D_VERDICTS = ('GENUINE_5S_VERIFIED', 'NOT_VERIFIED')
MEMBER_VIEW, MEMBER_RECORD = 'brain/brainview-5s.json', 'observation/brain-metrics-5s.json'
NO_CAPTURE = ('the raw scrape capture (a Prometheus range-vector read of the same selector over (metrics_from, end], '
              'holding the real scrape samples) is not an archive member of this episode and none was supplied; the '
              'archived observation/brain-metrics-5s.json is a 5 s range read, so D1 and D3-D6 have no input')


class Refused(Exception):
    pass


def is_pass(verdict):
    """The only passing D' verdict, matched exactly."""
    return verdict == VERDICT_OK


def read_inputs(archive_dir, dataset_record):
    """(view dict (window+metrics), record dict, digests, record grid stats). Refused on any integrity failure."""
    with open(dataset_record) as fh:
        ds = json.load(fh)
    if ds.get('brainview_5s_status') != 'ARCHIVED' or not ds.get('brainview_5s_sha256'):
        raise Refused('the dataset record names no ARCHIVED 5 s view (brainview_5s_status %r)' % ds.get('brainview_5s_status'))
    with open(os.path.join(archive_dir, 'archive.sha256')) as fh:
        want = fh.read().split()[0]
    comp = os.path.join(archive_dir, 'COMPLETE')
    if os.path.isfile(comp):
        with open(comp) as fh:
            c = json.load(fh)
        if c.get('archive_sha256') not in (None, want):
            raise Refused('COMPLETE archive_sha256 differs from archive.sha256')
    if ds.get('archive_sha256') not in (None, want):
        raise Refused('the dataset record archive_sha256 differs from archive.sha256')
    got, mem = dprime_retro.archive_members(os.path.join(archive_dir, 'archive.tar.zst'),
                                            {'manifest.json', MEMBER_VIEW, MEMBER_RECORD})
    if got != want:
        raise Refused('archive sha256 %s is not archive.sha256 %s' % (got[:12], want[:12]))
    if set(mem) != {'manifest.json', MEMBER_VIEW, MEMBER_RECORD}:
        raise Refused('archive lacks %s' % sorted({'manifest.json', MEMBER_VIEW, MEMBER_RECORD} - set(mem)))
    ent = {e['path']: e for e in json.loads(mem['manifest.json'])['entries']}
    v, r = mem[MEMBER_VIEW], mem[MEMBER_RECORD]
    ev, er = ent.get(MEMBER_VIEW) or {}, ent.get(MEMBER_RECORD) or {}
    if ev.get('class') != 'BRAIN' or ev.get('sha256') != _sha(v) or ev.get('size') != len(v) or _sha(v) != ds['brainview_5s_sha256']:
        raise Refused('the 5 s view member is not the manifest BRAIN entry named by the sealed record')
    if er.get('class') != 'EVALUATOR' or er.get('sha256') != _sha(r) or er.get('size') != len(r):
        raise Refused('the raw record member is not its manifest EVALUATOR entry')
    digests = {'archive_sha256': got, 'view_sha256': _sha(v), 'record_member_sha256': _sha(r),
               'dataset_record_sha256': _sha_file(dataset_record)}
    tmp = json.loads(v)
    view = {'window': tmp['window'], 'metrics': tmp['metrics'], 'schema_version': tmp.get('schema_version')}
    del tmp, v
    record = json.loads(r)
    del r, mem
    return view, record, digests, record_grid(record)


def record_grid(record):
    """How the archived record's samples sit: on the range-read grid metrics_from + 5 s k (millisecond)."""
    mf = record.get('metrics_from')
    if not mf:
        return {'metrics_from': None}
    g0 = dp.ms_of(mf)
    n = on = 0
    for x in record.get('records', []):
        for p in x.get('Samples', []):
            n += 1
            on += (dp.ms_of(p['At']) - g0) % dp.STEP_MS == 0
    return {'metrics_from': mf, 'samples': n, 'on_5s_query_grid': on, 'all_on_grid': n > 0 and on == n,
            'has_up_series': any((x.get('Labels') or {}).get('__name__') == 'up' for x in record.get('records', []))}


def assess(archive_dir, dataset_record, scrapes=None, controls=False):
    view, record, dig, grid = read_inputs(archive_dir, dataset_record)
    frozen = ta.assess(view)
    if frozen['verdict'] not in FROZEN_D_VERDICTS:
        raise Refused('frozen rule D returned an unknown verdict %r' % frozen['verdict'])
    out = {'schema': SCHEMA, 'version': VERSION, 'plane': 'EVALUATOR', 'rule': RULE,
           'preregistration': {'commit': PREREG_COMMIT, 'addendum_a1': ADDENDUM_A1_COMMIT,
                               'doc': 'docs/odys-integration/RULE-D-PRIME-PREREGISTRATION.md'},
           'rule_files': dict(PINNED, **PINNED_DPRIME),
           'frozen_rule_d': {'file': 'telemetry_acceptance.py', 'sha256': PINNED['telemetry_acceptance.py'],
                             'verdict': frozen['verdict'], 'failures': frozen['failures']},
           'inputs': dict(dig, record_grid=grid), 'verdicts_allowed': list(VERDICTS)}
    if scrapes is None:
        out.update(verdict=VERDICT_NOT_EVALUABLE, evaluable=False, reason=NO_CAPTURE,
                   inputs=dict(out['inputs'], scrapes=None))
    else:
        sc = dp.load_scrapes(scrapes)
        r = dp.assess(view, record, sc)
        if r['verdict'] not in (VERDICT_OK, VERDICT_NO) or r['frozen']['verdict'] != frozen['verdict']:
            raise Refused('D-PRIME-1 returned an unexpected verdict %r' % r['verdict'])
        codes = {}
        for x in r['dprime']['series']:
            for k in x['failures']:
                codes[k] = codes.get(k, 0) + 1
        out.update(verdict=r['verdict'], evaluable=True, failures=r['failures'],
                   dprime={k: r['dprime'][k] for k in ('frozen_clause1_ok', 'evidence', 'counter_series', 'frozen_clause2_ok',
                                                       'born_in_window_verified', 'not_verified', 'failures')},
                   failure_codes=codes,
                   inputs=dict(out['inputs'], scrapes={'sha256': _sha_file(scrapes), 'origin': 'EXTERNAL_NOT_ARCHIVED',
                                                       'path': os.path.realpath(scrapes), 'query': sc['query']}))
        if controls:
            c = dp.controls(view, record, sc)
            out['controls'] = {k: {x: v[x] for x in ('constructed', 'failed', 'codes', 'met', 'criterion') if x in v} for k, v in c.items()}
            out['controls_valid'] = all(c[k]['constructed'] > 0 and c[k]['failed'] == c[k]['constructed']
                                        for k in ('N1', 'N1b', 'N2a', 'N3'))
    out['pass'] = is_pass(out['verdict'])
    out['content_sha256'] = _sha(json.dumps(out, sort_keys=True, separators=(',', ':')).encode())
    return out


def batch(scenarios, captures, controls, out):
    """Every episode of an evidence pack's SCENARIOS.json (evaluator-private): archive + dataset record from its store;
    the capture for an episode only if the captures map (JSON {episode_id: path}) names one."""
    with open(scenarios) as fh:
        sc = json.load(fh)
    cmap = {}
    if captures:
        with open(captures) as fh:
            cmap = json.load(fh)
    os.makedirs(out, exist_ok=False)
    rows = {}
    for e in sc['scenarios']:
        ep, run = e['episode_id'], os.path.join(sc['store'], e['run_dir'])
        try:
            r = assess(os.path.join(run, 'archive', 'episodes', ep), os.path.join(run, 'dataset', ep + '.json'), cmap.get(ep), controls)
        except Refused as x:
            rows[ep] = {'refused': str(x)}
            print(ep, 'REFUSED', x, flush=True)
            continue
        with open(os.path.join(out, ep + '.dprime-verdict.json'), 'x') as fh:
            json.dump(r, fh, indent=1, sort_keys=True)
        rows[ep] = {k: r.get(k) for k in ('verdict', 'pass', 'evaluable', 'reason', 'failure_codes', 'controls_valid', 'content_sha256')}
        rows[ep].update(frozen_rule_d=r['frozen_rule_d']['verdict'], inputs={k: v for k, v in r['inputs'].items() if k != 'record_grid'},
                        record_grid=r['inputs']['record_grid'],
                        born_in_window_verified=(r.get('dprime') or {}).get('born_in_window_verified'),
                        controls={k: [v['failed'], v['constructed']] for k, v in (r.get('controls') or {}).items()})
        print(ep, r['verdict'], '| frozen D', r['frozen_rule_d']['verdict'], '| controls_valid', r.get('controls_valid'), flush=True)
    tot = {}
    for r in rows.values():
        for k, (f, c) in (r.get('controls') or {}).items():
            t = tot.setdefault(k, [0, 0])
            t[0] += f
            t[1] += c
    summ = {'schema': SCHEMA + '.summary', 'version': VERSION, 'rule': RULE, 'preregistration': PREREG_COMMIT,
            'frozen_rule_d_sha256': PINNED['telemetry_acceptance.py'], 'rule_files': dict(PINNED, **PINNED_DPRIME),
            'episodes': rows, 'verdicts': {v: sum(1 for r in rows.values() if r.get('verdict') == v) for v in VERDICTS},
            'frozen_rule_d': {v: sum(1 for r in rows.values() if r.get('frozen_rule_d') == v) for v in FROZEN_D_VERDICTS},
            'refused': sum(1 for r in rows.values() if 'refused' in r), 'controls_total': tot,
            'controls_valid': bool(tot) and all(tot.get(k, [0, 0])[1] > 0 and tot[k][0] == tot[k][1] for k in ('N1', 'N1b', 'N2a', 'N3'))}
    with open(os.path.join(out, 'SUMMARY.json'), 'x') as fh:
        json.dump(summ, fh, indent=1, sort_keys=True)
    print(json.dumps({k: summ[k] for k in ('verdicts', 'frozen_rule_d', 'refused', 'controls_total', 'controls_valid')}, sort_keys=True))
    return 0 if not summ['refused'] else 1


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    a_ = sub.add_parser('assess')
    a_.add_argument('--archive-dir', required=True)
    a_.add_argument('--dataset-record', required=True)
    a_.add_argument('--scrapes')
    a_.add_argument('--controls', action='store_true')
    a_.add_argument('--out', required=True)
    b_ = sub.add_parser('batch')
    b_.add_argument('--scenarios', required=True, help='<pack>/evaluator/SCENARIOS.json (evaluator-private)')
    b_.add_argument('--captures', help='JSON {episode_id: raw scrape capture path} (external, non-archived inputs)')
    b_.add_argument('--controls', action='store_true')
    b_.add_argument('--out', required=True)
    a = ap.parse_args(argv)
    if a.cmd == 'batch':
        return batch(a.scenarios, a.captures, a.controls, a.out)
    try:
        r = assess(a.archive_dir, a.dataset_record, a.scrapes, a.controls)
    except Refused as e:
        print(json.dumps({'refused': str(e)}))
        return 3
    with open(a.out, 'x') as fh:
        json.dump(r, fh, indent=1, sort_keys=True)
    print(r['verdict'], '| frozen D', r['frozen_rule_d']['verdict'], '| evaluable', r['evaluable'],
          '| controls_valid', r.get('controls_valid'))
    return 0


if __name__ == '__main__':
    sys.exit(main())
