#!/usr/bin/env python3
"""SHADOW inference of the six frozen ODYS streams over Brain-safe views. Scores never drive an action.

  python3 -I -B apps/odys-models/score.py --brainview <view.json> --episode-ref <id> (--index <BRAIN-INDEX.json> | --sha256 <hex>)
                                           --out <dir> [--data-state REPLAY]
  python3 -I -B apps/odys-models/score.py --batch <BRAIN-INDEX.json> [--out-root ~/odys-work/b-models]

--index: the view's entry (by episode id or file name) must carry this file's sha256 and leakage_precheck PASS, and
the index data_state is used. --sha256: the file must hash to it. Neither: the run is marked UNVERIFIED_AGAINST_INDEX
in SUMMARY.json (the binding still carries the true hash of the bytes scored).

Model streams M1-M4 need the pinned runtime: when numpy is not importable and the model venv exists
($ODYS_MODELS_PYTHON or ~/odys-venvs/models/bin/python) the command re-executes itself there (--no-venv disables it;
the streams then report NOT_SCOREABLE(RUNTIME_PIN_MISMATCH)). OMP_NUM_THREADS defaults to 2.

Output directory (one view), every record contract revision 2 (bound) and validated before it is written:
  scores/<score_id>.json              odys.model.score.v1, mode SHADOW: per (stream, service, 15 s window) where the
                                      stream can be evaluated, or ONE VIEW-subject NOT_SCOREABLE per stream when it
                                      structurally cannot score the view (cadence, missing family)
  features/<feature_record_id>.json   the odys.model.features.v1 record each score references (its seal hash is in
                                      the score's feature_record.content_sha256)
  SUMMARY.json                        odys.models.score-summary.v1: view hash, index check, per-stream counts and reasons
  observability.json                  odys.models.observability.v1 per-episode summary (Mission Control)
  feature-catalog.json                research source and 15 s status of every feature
  samples/<stream>.{features,score}.json  one record pair per stream (back-compatible with the demo pipeline)
Batch: <out-root>/scores-<n>/<episode_id>/ for each indexed view (sha256 verified first), plus BATCH.json.

The artifacts are read from the model root (common.MODEL_ROOT: $ODYS_MODEL_ROOT, else ~/.odys/models; `./odys setup
--models <path>` installs them there, each file checked against apps/odys-models/model-artifacts.json). Without them the
command prints UNAVAILABLE and exits 3, writing nothing.

A SCORED record on a historical Day 9 fixture proves inference compatibility only, never detection accuracy.
"""
import argparse
import json
import os
import re
import sys
import time

sys.dont_write_bytecode = True
HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
os.environ.setdefault('OMP_NUM_THREADS', '2')


def _maybe_reexec(argv):
    if '--no-venv' in argv:
        return
    try:
        import numpy  # noqa: F401
        return
    except ImportError:
        pass
    py = os.environ.get('ODYS_MODELS_PYTHON') or os.path.expanduser('~/odys-venvs/models/bin/python')
    venv = os.path.dirname(os.path.dirname(os.path.abspath(py)))     # venv pythons are symlinks: compare prefixes
    if os.path.isfile(py) and os.path.abspath(sys.prefix) != venv and os.environ.get('ODYS_MODELS_REEXEC') != '1':
        os.environ['ODYS_MODELS_REEXEC'] = '1'
        os.execv(py, [py, '-I', '-B', os.path.abspath(__file__)] + argv)


# PASS_RC4: the pinned precheck's only problem is the RC-4 key window.metrics_from (see projector.leakage_precheck_rc);
# brainview.scan validates that key itself on every run
LEAK_OK = ('PASS', 'PASS_RC4')
EP_FILE = re.compile(r'^(ep-[0-9a-f]{20})\.brainview\.json$')


def _index_entry(index_path, view_path, ref):
    idx = common_mod().read_json(index_path)
    base = os.path.basename(view_path)
    for e in idx['episodes']:
        if e.get('episode_id') == ref or e.get('file') == base:
            return idx, e
    raise SystemExit('score.py: %s / %s is not in %s' % (ref, base, index_path))


def common_mod():
    from odys_models import common
    return common


def write_summary(obs, view_sha, check, data_state, out):
    from odys_models import common
    files = {}
    for d in ('scores', 'features'):
        p = os.path.join(out, d)
        files[d] = len(os.listdir(p)) if os.path.isdir(p) else 0
    s = {'schema': 'odys.models.score-summary.v1', 'episode_ref': obs['episode_ref'], 'brainview_sha256': view_sha, 'data_state': data_state,
         'mode': 'SHADOW', 'view_check': check, 'scan': obs['source']['scan'], 'refused': obs.get('refused'),
         'sample_interval_s': obs['source']['sample_interval_s'], 'n_windows': obs['source']['n_windows'], 'n_services': obs['source']['n_services'],
         'records': obs['records'], 'files': files,
         'streams': {sid: {'status_counts': st['status_counts'], 'reasons': st['reasons'], 'view_records': st.get('view_records', []),
                           'parity': st.get('parity')} for sid, st in obs['streams'].items()},
         'statement': ('SHADOW scores never drive an action. Every record is bound (view sha256, episode, subject, window, '
                       'observed_through); a SCORED record on a historical Day 9 fixture proves inference compatibility only, '
                       'never detection accuracy.'),
         'produced_at': common.now_ts(), 'source_git_sha': obs.get('provenance', {}).get('source_git_sha')}
    with open(os.path.join(out, 'SUMMARY.json'), 'w') as fh:
        json.dump(s, fh, indent=1, sort_keys=True)
    return s


def single(a):
    from odys_models import common, runner
    ref = a.episode_ref
    if ref is None:
        m = EP_FILE.match(os.path.basename(a.brainview))
        ref = m.group(1) if m else None
    sha = common.sha256_file(a.brainview)
    data_state, gate = a.data_state, None
    check = {'method': 'NONE', 'result': 'UNVERIFIED_AGAINST_INDEX'}
    if a.index:
        idx, e = _index_entry(a.index, a.brainview, ref)
        ok = e.get('brainview_sha256') == sha
        check = {'method': 'INDEX', 'index_sha256': common.sha256_file(a.index), 'result': 'PASS' if ok else 'FAIL',
                 'leakage_precheck': e.get('leakage_precheck')}
        if not ok:
            raise SystemExit('score.py: view sha256 %s != index %s' % (sha[:16], str(e.get('brainview_sha256'))[:16]))
        if e.get('leakage_precheck') not in LEAK_OK:
            gate = 'index leakage_precheck is %r' % e.get('leakage_precheck')
        data_state = e.get('data_state') or idx.get('data_state', data_state)
        ref = ref or e.get('episode_id')
    elif a.sha256:
        if a.sha256 != sha:
            raise SystemExit('score.py: view sha256 %s != --sha256 %s' % (sha[:16], a.sha256[:16]))
        check = {'method': 'SHA256', 'result': 'PASS'}
    ctx = runner.Context(a.parity)
    obs = runner.run_view(ctx, a.brainview, a.out, ref, data_state, extra_gate=gate)
    if obs['source']['sha256'] != sha:
        raise SystemExit('score.py: the view changed while it was read')
    write_summary(obs, sha, check, data_state, a.out)
    _print(obs)
    return 0 if not obs.get('refused') else 2


def batch(a):
    from odys_models import common, runner
    idx = common.read_json(a.batch)
    base = os.path.dirname(os.path.abspath(a.batch))
    root = os.path.expanduser(a.out_root)
    os.makedirs(root, exist_ok=True)
    n = 1
    while os.path.exists(os.path.join(root, 'scores-%d' % n)):
        n += 1
    out = os.path.join(root, 'scores-%d' % n)
    os.makedirs(out)
    ctx = runner.Context(a.parity)
    summary_ = {'schema': 'odys.models.batch.v1', 'index_sha256': common.sha256_file(a.batch), 'data_state': idx.get('data_state', 'REPLAY'),
               'started_at': common.now_ts(), 'episodes': []}
    for e in idx['episodes']:
        path = os.path.join(base, e['file'])
        t0 = time.monotonic()
        ent = {'episode_id': e['episode_id'], 'brainview_sha256': e['brainview_sha256']}
        try:
            got = common.sha256_file(path)
            if got != e['brainview_sha256']:
                raise common.TrustError('LEAKAGE_CHECK_FAILED', 'view sha256 %s != index %s' % (got[:16], e['brainview_sha256'][:16]))
            gate = None if e.get('leakage_precheck') in LEAK_OK else 'BRAIN-INDEX leakage_precheck is %r' % e.get('leakage_precheck')
            od = os.path.join(out, e['episode_id'])
            st_ = e.get('data_state') or summary_['data_state']
            obs = runner.run_view(ctx, path, od, e['episode_id'], st_, extra_gate=gate)
            write_summary(obs, got, {'method': 'INDEX', 'result': 'PASS', 'leakage_precheck': e.get('leakage_precheck')}, st_, od)
            ent.update({'status': 'DONE' if not obs.get('refused') else 'REFUSED', 'records': obs['records'],
                        'streams': {s: {'counts': v['status_counts'], 'reasons': v['reasons']} for s, v in obs['streams'].items()},
                        'sample_interval_s': obs['source']['sample_interval_s'], 'grid_aligned': obs['source']['grid_alignment']['aligned']})
        except Exception as ex:   # recorded, the batch continues with the next view
            ent.update({'status': 'FAILED', 'error': '%s: %s' % (type(ex).__name__, str(ex)[:500])})
        ent['seconds'] = round(time.monotonic() - t0, 1)
        summary_['episodes'].append(ent)
        print('%s %s %.1fs' % (e['episode_id'], ent['status'], ent['seconds']), flush=True)
        with open(os.path.join(out, 'BATCH.json'), 'w') as fh:
            json.dump(summary_, fh, indent=1, sort_keys=True)
    summary_['finished_at'] = common.now_ts()
    with open(os.path.join(out, 'BATCH.json'), 'w') as fh:
        json.dump(summary_, fh, indent=1, sort_keys=True)
    print(out)
    return 0 if all(e['status'] == 'DONE' for e in summary_['episodes']) else 1


def _print(obs):
    print('%s %s windows=%d services=%d interval=%ss scan=%s' % (obs['episode_ref'], obs['data_state'], obs['source']['n_windows'],
                                                                obs['source']['n_services'], obs['source']['sample_interval_s'], obs['source']['scan']['result']))
    for sid, s in obs['streams'].items():
        print('  %-7s %s %s' % (sid, s['status_counts'], s['reasons']))


def main(argv=None):
    argv = sys.argv[1:] if argv is None else argv
    _maybe_reexec(argv)
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    g = ap.add_mutually_exclusive_group(required=True)
    g.add_argument('--brainview')
    g.add_argument('--batch')
    ap.add_argument('--out')
    v = ap.add_mutually_exclusive_group()
    v.add_argument('--index', help='BRAIN-INDEX.json listing the view (sha256 and leakage precheck verified)')
    v.add_argument('--sha256', help='expected sha256 of the view file')
    ap.add_argument('--out-root', default='~/odys-work/b-models')
    ap.add_argument('--episode-ref')
    ap.add_argument('--data-state', default='REPLAY', choices=('LIVE', 'REPLAY', 'SYNTHETIC'))
    ap.add_argument('--parity', default=None, help='golden parity record (default <model root>/apps/odys-models/parity/GOLDEN-PARITY.json)')
    ap.add_argument('--no-venv', action='store_true')
    a = ap.parse_args(argv)
    from odys_models import common
    if not os.path.isfile(common.INVENTORY):
        print('UNAVAILABLE: the model artifacts are not installed: %s is missing. They are private data, never in the '
              'repository; install them with `./odys setup --models <path>` (model root %s, or $%s). No stream can be '
              'scored and no record was written.' % (common.INVENTORY, common.MODEL_ROOT, common.MODEL_ROOT_ENV), file=sys.stderr)
        return 3
    if a.brainview:
        if not a.out:
            ap.error('--out is required with --brainview')
        return single(a)
    return batch(a)


if __name__ == '__main__':
    sys.exit(main())
