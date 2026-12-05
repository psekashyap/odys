#!/usr/bin/env python3
"""Training-source 5 s inference-compatibility fixtures: grid fit, projection, and end-to-end parity (lane B, offline).

HISTORICAL TRAINING-SOURCE DATA. A SCORED record on these fixtures proves inference compatibility only, never
detection accuracy: the episodes are the frozen models' own training-source episodes.

  R=~/odys-work/b-models/raw-d9/DAY9-ML-RICH-V1-v0077-20261107T1950Z-RAW-INPUTS-20261107T2014Z
  # 1. fit the training window origin of the first N manifest episode keys (sorted; chosen without labels)
  python3 -I -B apps/odys-models/training_source_fixtures.py align --raw-root $R --first 4 --out ~/odys-work/b-models/d9-grid.json
  # 2. project them (plus the incompatible variants of the first key) to Brain-safe views + index + provenance
  python3 -I -B apps/odys-models/training_source_fixtures.py project --raw-root $R --grid ~/odys-work/b-models/d9-grid.json \\
      --tarball ~/odys-research-assets/DAY9-ML-RICH-V1-v0077-20261107T1950Z-RAW-INPUTS-20261107T2014Z.tar.gz \\
      --out ~/odys-evidence/fixtures-d9-5s/brain
  # 3. layered parity (model venv): features vs the training feature table, scores vs recorded scores
  ~/odys-venvs/models/bin/python -I -B apps/odys-models/training_source_fixtures.py parity --raw-root $R --grid ~/odys-work/b-models/d9-grid.json \\
      --index ~/odys-evidence/fixtures-d9-5s/brain/BRAIN-INDEX.json --out ~/odys-work/b-models/D9-FIXTURE-PARITY.full.json \\
      --redacted-out apps/odys-models/parity/D9-FIXTURE-PARITY.json

Every source file is verified against the asset's SHA256SUMS before it is read. Only per-family exports and
SCRAPE-TIMESTAMPS.json are read (plus RAW-INPUT-MANIFEST.tsv paths/keys and the CSV join keys + feature columns).
"""
import argparse
import json
import math
import os
import sys

sys.dont_write_bytecode = True
HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
os.environ.setdefault('OMP_NUM_THREADS', '2')

from odys_models import common, fixture_parity, features, parity, projector  # noqa: E402

FORBIDDEN = ('DERIVED.json', 'SUMMARY.json', '/run/')
VARIANTS = (('', {}), ('-15s', {'thin_to_window_end': True}), ('-noattempts', {'drop_families': ('downstream_attempts_total',)}))
VARIANT_NOTE = {'': 'compatible: the raw 5 s step points with every catalogue family',
                '-15s': 'deliberately incompatible: the same raw points thinned to the last point of each 15 s window (Factory sampling)',
                '-noattempts': 'deliberately incompatible: the same raw points without the downstream_attempts_total family'}


def sums(root):
    out = {}
    with open(os.path.join(root, 'SHA256SUMS')) as fh:
        for line in fh:
            h, p = line.rstrip('\n').split('  ', 1)
            out[p] = h
    return out


def verified_export(root, rel_dir, sm):
    """The export directory after every file the projector/parity reads is verified against SHA256SUMS."""
    pe = os.path.join(root, 'raw', rel_dir)
    for f in sorted(os.listdir(pe)):
        rp = 'raw/%s/%s' % (rel_dir, f)
        if any(x in rp for x in FORBIDDEN):
            continue
        if sm.get(rp) != common.sha256_file(os.path.join(pe, f)):
            raise common.TrustError('ARTIFACT_HASH_MISMATCH', '%s does not match SHA256SUMS' % rp)
    return pe


def chosen_keys(root, first):
    dirs = fixture_parity.manifest_dirs(os.path.join(root, 'RAW-INPUT-MANIFEST.tsv'))
    return dirs, sorted(dirs)[:first]


def cmd_align(a):
    dirs, keys = chosen_keys(a.raw_root, a.first)
    sm = sums(a.raw_root)
    rows = fixture_parity.read_csv_rows(a.features_csv, keys, ['http_rps', 'inflight_max'])
    out = {'schema': 'odys.models.d9-grid.v1', 'selection': 'first %d episode keys of RAW-INPUT-MANIFEST.tsv in sorted order (no label read)' % a.first,
           'features_csv_sha256': common.sha256_file(a.features_csv), 'episodes': {}}
    for k in keys:
        pe = verified_export(a.raw_root, dirs[k], sm)
        x = fixture_parity.load_raw_x(pe)
        nwin = max(w for w, _ in rows[k]) + 1
        fit = fixture_parity.align(x, rows[k], nwin)
        fit.update({'n_windows': nwin, 'export_dir': dirs[k], 'n_table_rows': len(rows[k]),
                    'n_services': len({s for _, s in rows[k]})})
        out['episodes'][k] = fit
        print('%s origin=%s match=%.4f runner_up=%s nwin=%d' % (k, fit['origin_s'], fit['match'], fit['runner_up_match'], nwin), flush=True)
    _write(a.out, out)
    return 0


def cmd_project(a):
    grid = common.read_json(a.grid)
    sm = sums(a.raw_root)
    tar_sha = common.sha256_file(a.tarball)
    os.makedirs(a.out, exist_ok=True)
    src_sha = {os.path.basename(p): common.sha256_file(p) for p in (projector.__file__, os.path.abspath(__file__),
                                                                    os.path.join(HERE, 'odys_models', 'brainview.py'))}
    index = {'schema': 'odys.models.fixture-index.v1', 'data_state': 'REPLAY', 'origin': projector.ORIGIN, 'note': projector.NOTE,
             'custody_tarball': {'file': os.path.basename(a.tarball), 'sha256': tar_sha}, 'grid_sha256': common.sha256_file(a.grid),
             'projector_source_sha256': src_sha, 'source_git_sha': common.git_sha(), 'episodes': []}
    keys = sorted(grid['episodes'])
    for k in keys:
        g = grid['episodes'][k]
        pe = verified_export(a.raw_root, g['export_dir'], sm)
        for suffix, kw in VARIANTS:
            if suffix and k != keys[0]:
                continue
            doc, stats = projector.project(pe, g['origin_s'], g['n_windows'], **kw)
            leak, lstats = projector.leakage_precheck(doc)
            data = projector.canonical_bytes(doc)
            ep = 'd9fx-%s%s' % (k, suffix)
            fn = ep + '.brainview.json'
            with open(os.path.join(a.out, fn), 'wb') as fh:
                fh.write(data)
            sha = common.sha256_file(os.path.join(a.out, fn))
            prov = {'schema': 'odys.models.fixture-provenance.v1', 'episode_id': ep, 'origin': projector.ORIGIN, 'note': projector.NOTE,
                    'variant': VARIANT_NOTE[suffix], 'data_state': 'REPLAY', 'not_a_sealed_factory_view': True,
                    'day9_episode_key': k, 'brainview_sha256': sha, 'custody_tarball_sha256': tar_sha,
                    'source_files_sha256': {'raw/%s/%s' % (g['export_dir'], f): h for f, h in sorted(stats.pop('source_files').items())},
                    'scrape_timestamps_sha256': sm['raw/%s/SCRAPE-TIMESTAMPS.json' % g['export_dir']],
                    'projector_source_sha256': src_sha, 'source_git_sha': index['source_git_sha'],
                    'grid': {'origin_s': g['origin_s'], 'n_windows': g['n_windows'], 'origin_fitted': True, 'fit_match': g['match'],
                             'fit_runner_up_match': g['runner_up_match'], 'fit_method': g['method'],
                             'note': 'the training origin (phases.baseline.start) was not read; fitted on 2 columns, to be confirmed by the integration owner'},
                    'sample_timestamps': 'Prometheus range-query step instants (5 s step); each point verified fresh against SCRAPE-TIMESTAMPS',
                    'projection': stats, 'leakage_precheck': 'PASS' if not leak else 'FAIL', 'leakage_problems': leak, 'leakage_scan_stats': lstats}
            with open(os.path.join(a.out, ep + '.provenance.json'), 'w') as fh:
                json.dump(prov, fh, indent=1, sort_keys=True)
            index['episodes'].append({'episode_id': ep, 'file': fn, 'brainview_sha256': sha, 'bytes': len(data), 'window': doc['window'],
                                      'leakage_precheck': prov['leakage_precheck'], 'leakage_problems': leak, 'variant': VARIANT_NOTE[suffix],
                                      'provenance_file': ep + '.provenance.json',
                                      'provenance_sha256': common.sha256_file(os.path.join(a.out, ep + '.provenance.json'))})
            print('%-34s %9d B leakage %s points %d dropped(no-ts %d, not-newer %d, old %d) thinned %d' % (
                ep, len(data), prov['leakage_precheck'], stats['points_out'], stats['dropped_no_scrape_timestamp'],
                stats['dropped_scrape_not_newer'], stats['dropped_scrape_older_than_step'], stats['thinned']), flush=True)
    _write(os.path.join(a.out, 'BRAIN-INDEX.json'), index)
    return 0 if all(e['leakage_precheck'] == 'PASS' for e in index['episodes']) else 1


def cmd_parity(a):
    from odys_models import brainview, runner
    grid = common.read_json(a.grid)
    idx = common.read_json(a.index)
    sm = sums(a.raw_root)
    ctx = runner.Context()
    names = list(dict.fromkeys(ctx.names + list(features.ROUTING)))
    keys = sorted(grid['episodes'])
    rows = fixture_parity.read_csv_rows(a.features_csv, keys, names)
    base = os.path.dirname(os.path.abspath(a.index))
    res = {'schema': 'odys.models.d9-fixture-parity.v1', 'statement': fixture_parity.__doc__.split('\n\n')[0] + ' Aggregate output only.',
           'scope': 'inference compatibility only, never detection accuracy (historical training-source episodes)',
           'features_csv_sha256': common.sha256_file(a.features_csv), 'grid_sha256': common.sha256_file(a.grid),
           'index_sha256': common.sha256_file(a.index), 'n_feature_columns': len(names), 'source_git_sha': ctx.git_sha,
           'runtime': {'python': common.python_version(), 'platform': common.platform_id()}, 'episodes': {}}
    ents = {e['episode_id']: e for e in idx['episodes']}
    for k in keys:
        g = grid['episodes'][k]
        ep = ('d9rc-%s' if a.shape == 'rc' else 'd9fx-%s') % k
        e = ents[ep]
        path = os.path.join(base, e['file'])
        if common.sha256_file(path) != e['brainview_sha256']:
            raise common.TrustError('ARTIFACT_HASH_MISMATCH', '%s differs from the fixture index' % e['file'])
        pe = verified_export(a.raw_root, g['export_dir'], sm)
        csv_cells = {kk: dict(zip(names, v)) for kk, v in rows[k].items()}
        out = {'grid': {kk: g[kk] for kk in ('origin_s', 'n_windows', 'match', 'runner_up_match')}, 'n_table_rows': len(csv_cells)}
        x = fixture_parity.load_raw_x(pe)
        svcs = sorted({s for _, s in csv_cells})
        direct = fixture_parity.raw_direct(x, g['origin_s'], g['n_windows'], svcs, names)
        del x
        out['L2_raw_direct_vs_csv'] = fixture_parity.compare(direct, csv_cells, names)
        view = brainview.View(path, ep)
        ft = features.FeatureTable(view, ctx.names)
        vc, reasons = fixture_parity.view_cells(ft, names)
        out['L3_view_vs_raw_direct'] = fixture_parity.compare(vc, direct, names, reasons)
        out['L3_view_vs_csv'] = fixture_parity.compare(vc, csv_cells, names, reasons)
        late = {kk: v for kk, v in vc.items() if kk[0] >= 8}
        out['L3_view_vs_csv_windows_ge_8'] = fixture_parity.compare(late, {kk: v for kk, v in csv_cells.items() if kk[0] >= 8}, names, reasons)
        # attribution diagnostic (never a fixture): the same projection with the two known differences removed
        diag = {}
        for dname, dk in () if a.shape == 'rc' else (('routing_slots_accepted', {'accept_routing_slots': True}), ('preroll_15s', {'preroll_s': 15.0}),
                          ('routing_slots_and_preroll', {'accept_routing_slots': True, 'preroll_s': 15.0})):
            ddoc, dstats = projector.project(pe, g['origin_s'], g['n_windows'], diagnostic=dk)
            dview = brainview.View(None, ep, doc=ddoc)
            dview.scan_problems = []    # diagnostic only: r<n> call slots fail the Go label pattern by construction
            dft = features.FeatureTable(dview, ctx.names)
            dvc, dre = fixture_parity.view_cells(dft, names)
            diag[dname] = {'features_vs_csv': fixture_parity.compare(dvc, csv_cells, names, dre)}
            dobs = runner.run_view(ctx, None, None, ep, 'REPLAY', view=dview, write=False)
            drec = dobs.pop('_records')
            diag[dname]['scores_vs_linux_on_csv_rows'] = {sid: fixture_parity.compare_scores(fixture_parity.view_scores(drec, sid), fixture_parity.csv_scores(ctx, sid, rows[k], names), fixture_parity.stream_tolerance(sid))
                                                          for sid in fixture_parity.SCORE_STREAMS if ctx.bundles[sid].ok}
            del ddoc, dview, dft, drec
        if a.shape != 'rc':
            out['L3_L4_attribution_diagnostic'] = {'note': 'NOT fixtures: in-memory projections that (a) keep call_slot r<n> series the Go BrainView pattern drops and/or (b) keep 15 s of pre-window samples, to attribute every remaining difference', 'variants': diag}
        out['projection_dropped_series'] = common.read_json(os.path.join(base, e['provenance_file']))['projection'].get('series_dropped_by_label')
        obs = runner.run_view(ctx, path, None, ep, 'REPLAY', view=view, write=False)
        recs = obs.pop('_records')
        out['streams'] = {sid: {'status_counts': st['status_counts'], 'reasons': st['reasons']} for sid, st in obs['streams'].items()}
        out['L4_scores'] = {}
        for sid in fixture_parity.SCORE_STREAMS:
            if not ctx.bundles[sid].ok:
                out['L4_scores'][sid] = {'status': 'UNVERIFIED', 'reason': ctx.bundles[sid].reason}
                continue
            tol = fixture_parity.stream_tolerance(sid)
            mine = fixture_parity.view_scores(recs, sid)
            via_csv = fixture_parity.csv_scores(ctx, sid, rows[k], names)
            ent = {'view_vs_linux_on_csv_rows': fixture_parity.compare_scores(mine, via_csv, tol)}
            recd, rsha = fixture_parity.recorded_scores(ctx.specs[sid], k)
            if recd:
                ent['csv_alone_vs_recorded_L1'] = fixture_parity.compare_scores(via_csv, recd, tol)
                ent['view_vs_recorded_direct'] = fixture_parity.compare_scores(mine, recd, tol)
                ent['recorded_scores_sha256'] = rsha
            if a.shape == 'rc':
                ent['acceptance'] = fixture_parity.acceptance(ctx, sid, recs, recd or via_csv, 'recorded' if recd else 'linux_on_csv_rows',
                                                        e['brainview_sha256'], ep, idx_state(idx, e))
            else:
                ent['view_vs_recorded_direct'] = 'NO_RECORDED_ROWS_FOR_THIS_EPISODE (chain only: Linux==Mac by golden parity)'
            out['L4_scores'][sid] = ent
        res['episodes'][k] = out
        print(k, 'L2 equal %d/%d' % (out['L2_raw_direct_vs_csv']['equal'], out['L2_raw_direct_vs_csv']['cells']),
              'L3 equal %d/%d' % (out['L3_view_vs_raw_direct']['equal'], out['L3_view_vs_raw_direct']['cells']),
              {sid: (v.get('view_vs_linux_on_csv_rows', {}).get('both_scored'), v.get('view_vs_linux_on_csv_rows', {}).get('max_abs_diff'))
               for sid, v in out['L4_scores'].items()}, flush=True)
    _write(a.out, res)
    if a.redacted_out:
        # repository copy: no training episode key and no fitted origin (which approximates the episode's lifecycle start)
        import copy
        red = copy.deepcopy(res)
        red['episodes'] = {}
        for i, k in enumerate(keys):
            e = copy.deepcopy(res['episodes'][k])
            e['grid'].pop('origin_s', None)
            red['episodes']['episode-%d' % (i + 1)] = e
        red['redaction'] = ('episode keys replaced by ordinals in sorted-key order and fitted origins removed; the full record '
                            'is kept outside the repository (sha256 %s)' % common.sha256_file(a.out))
        _write(a.redacted_out, red)
    return 0


def idx_state(idx, e):
    return e.get('data_state') or idx.get('data_state', 'REPLAY')


RC_VARIANTS = (('', {}, 'REPLAY', 'compatible: the raw 5 s step points, RC-1..RC-4 shape, 15 s real pre-roll'),
               ('-15s', {'thin_to_window_end': True}, 'REPLAY', 'deliberately incompatible: thinned to the last point of each 15 s window'),
               ('-noattempts', {'drop_families': ('downstream_attempts_total',)}, 'REPLAY', 'deliberately incompatible: no downstream_attempts_total'),
               ('-noscrapets', {'drop_families': ('scrape_timestamp_seconds',)}, 'REPLAY', 'deliberately incompatible: no scrape_timestamp_seconds (freshness unverifiable)'),
               ('-synthetic-stale', {'stale_run': True}, 'SYNTHETIC', 'SYNTHETIC: real points, but one service\'s scrape timestamps over windows 8-10 are edited to re-read the previous scrape (a stale run)'))


def cmd_project_rc(a):
    grid = common.read_json(a.grid)
    sm = sums(a.raw_root)
    tar_sha = common.sha256_file(a.tarball)
    os.makedirs(a.out, exist_ok=True)
    src_sha = {os.path.basename(p): common.sha256_file(p) for p in (projector.__file__, os.path.abspath(__file__),
                                                                    os.path.join(HERE, 'odys_models', 'brainview.py'))}
    index = {'schema': 'odys.models.fixture-index.v2', 'data_state': 'REPLAY', 'origin': projector.RC_ORIGIN, 'note': projector.RC_NOTE,
             'shape': 'candidate RC-1..RC-4 (docs/odys-integration/CANDIDATE-VIEW-SHAPE-AND-FRESHNESS-RULE.md)',
             'bytes': 'arena/internal/brainview.Marshal mirror (struct field order, compact, Go number and time formats)',
             'custody_tarball': {'file': os.path.basename(a.tarball), 'sha256': tar_sha}, 'grid_sha256': common.sha256_file(a.grid),
             'projector_source_sha256': src_sha, 'source_git_sha': common.git_sha(), 'episodes': []}
    keys = sorted(grid['episodes'])
    for k in keys:
        g = grid['episodes'][k]
        pe = verified_export(a.raw_root, g['export_dir'], sm)
        for suffix, kw, state, note in RC_VARIANTS:
            if suffix and k != keys[0]:
                continue
            kw = dict(kw)
            if kw.pop('stale_run', None):
                svc = sorted({m['metric'].get('service') for m in common.read_json(os.path.join(pe, 'inflight_requests.json'))['data']['result']})[0]
                kw['stale_run'] = (svc, g['origin_s'] + 8 * 15, g['origin_s'] + 11 * 15)
            doc, stats = projector.project_rc(pe, g['origin_s'], g['n_windows'], **kw)
            verdict, leak, lstats = projector.leakage_precheck_rc(doc)
            data = projector.go_marshal(doc)
            ep = 'd9rc-%s%s' % (k, suffix)
            fn = ep + '.brainview.json'
            with open(os.path.join(a.out, fn), 'wb') as fh:
                fh.write(data)
            sha = common.sha256_file(os.path.join(a.out, fn))
            prov = {'schema': 'odys.models.fixture-provenance.v2', 'episode_id': ep, 'origin': projector.RC_ORIGIN, 'note': projector.RC_NOTE,
                    'variant': note, 'data_state': state, 'not_a_sealed_factory_view': True, 'synthetic_edit': kw.get('stale_run') and {
                        'kind': 'STALE_SCRAPE_RUN', 'service': kw['stale_run'][0], 'from_s': kw['stale_run'][1], 'to_s': kw['stale_run'][2],
                        'what': 'scrape_timestamp_seconds of that service set to the previous point value (re-read of an older scrape); every metric sample is real'},
                    'day9_episode_key': k, 'brainview_sha256': sha, 'custody_tarball_sha256': tar_sha,
                    'source_files_sha256': {'raw/%s/%s' % (g['export_dir'], f): h for f, h in sorted(stats.pop('source_files').items())},
                    'projector_source_sha256': src_sha, 'source_git_sha': index['source_git_sha'],
                    'window': {'start_s': g['origin_s'], 'metrics_from_s': g['origin_s'] - projector.PREROLL_S, 'n_windows': g['n_windows'],
                               'origin': 'training table grid origin, fitted by `align` (one parameter) and confirmed by the integration owner '
                                         'against phases.baseline.start within one 2.5 s half-step; pre-roll = the real 15 s of raw step points before it'},
                    'scrape_timestamp_seconds': ('JOIN, not a measurement: per pod, SCRAPE-TIMESTAMPS timestamp(up) of that pod\'s scrape target at '
                                                 'the step instants of the same pod\'s inflight_requests series (the same scrape, so the same timestamp '
                                                 'as timestamp(inflight_requests)); pod label dropped'),
                    'sample_timestamps': 'Prometheus range-query step instants (5 s step); no point dropped, duplicated, interpolated or relabelled',
                    'projection': stats, 'leakage_precheck': verdict, 'leakage_problems': leak, 'leakage_scan_stats': lstats,
                    'leakage_precheck_method': ('ops/factory/v2/baseline_observer.leakage_precheck (pinned, read-only). PASS_RC4: its only problem is the '
                                                'RC-4 key window.metrics_from, which its allowlist predates; re-run without that key: clean')}
            with open(os.path.join(a.out, ep + '.provenance.json'), 'w') as fh:
                json.dump(prov, fh, indent=1, sort_keys=True)
            index['episodes'].append({'episode_id': ep, 'file': fn, 'brainview_sha256': sha, 'bytes': len(data), 'window': doc['window'],
                                      'data_state': state, 'leakage_precheck': prov['leakage_precheck'], 'leakage_problems': leak, 'variant': note,
                                      'provenance_file': ep + '.provenance.json',
                                      'provenance_sha256': common.sha256_file(os.path.join(a.out, ep + '.provenance.json'))})
            print('%-36s %-9s %9d B leakage %s points %d preroll %d scrape-ts %d (unjoined %d) stale-edit %d thinned %d dropped %s' % (
                ep, state, len(data), prov['leakage_precheck'], stats['points_out'], stats['preroll_points'], stats['scrape_ts_points'],
                stats['scrape_ts_unjoined_points'], stats['synthetic_stale_points'], stats['thinned'], stats['series_dropped_by_label']), flush=True)
    _write(os.path.join(a.out, 'BRAIN-INDEX.json'), index)
    return 0 if all(e['leakage_precheck'] in ('PASS', 'PASS_RC4') for e in index['episodes']) else 1


def _write(path, obj):
    os.makedirs(os.path.dirname(os.path.abspath(path)), exist_ok=True)
    with open(path, 'w') as fh:
        json.dump(obj, fh, indent=1, sort_keys=True, default=lambda o: None if isinstance(o, float) and math.isnan(o) else str(o))
        fh.write('\n')


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest='cmd', required=True)
    for name in ('align', 'project', 'project-rc', 'parity'):
        p = sub.add_parser(name)
        p.add_argument('--raw-root', required=True, help='extracted RAW-INPUTS asset root (holds SHA256SUMS, RAW-INPUT-MANIFEST.tsv, raw/)')
        p.add_argument('--out', required=True)
        p.add_argument('--features-csv', default=parity.DEFAULT_CSV)
        if name == 'align':
            p.add_argument('--first', type=int, default=4)
        else:
            p.add_argument('--grid', required=True)
        if name in ('project', 'project-rc'):
            p.add_argument('--tarball', required=True)
        if name == 'parity':
            p.add_argument('--index', required=True)
            p.add_argument('--redacted-out', help='also write a copy without episode keys or fitted origins (for the repository)')
            p.add_argument('--shape', choices=('legacy', 'rc'), default='legacy', help='rc: the candidate-shape pack (d9rc-*)')
    a = ap.parse_args(argv)
    for k in ('raw_root', 'out', 'features_csv', 'grid', 'tarball', 'index', 'redacted_out'):
        if getattr(a, k, None):
            setattr(a, k, os.path.expanduser(getattr(a, k)))
    return {'align': cmd_align, 'project': cmd_project, 'project-rc': cmd_project_rc, 'parity': cmd_parity}[a.cmd](a)


if __name__ == '__main__':
    sys.exit(main())
