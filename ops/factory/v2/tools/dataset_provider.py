"""Factory dataset provider + data admission + scientific QUALIFY evaluation (READ-ONLY over the store; writes only --out).

  python3 -I -B ops/factory/v2/tools/dataset_provider.py --store ~/factory-store --out ~/factory-work/dataset-provider/<UTC>

Pipeline per recorded episode (tools/evidence_regression.episodes: both store layouts):
  1 evidence verification   stage SHA256SUMS re-hashed (factory_cli._seal_ok), archive.sha256 re-hashed (factory_cli._archive_ok), every
                            archive manifest entry streamed and re-hashed, the archive truth seal = the dataset manifest's, identity
                            agreement (dataset manifest / truth / telemetry identity / materialized world: episode id, world bundle,
                            seed), the episode's OWN release (evidence_regression.episode_release: plan-bound, not a constant pin)
  2 windows + features      episode_features (odys.factory.v2.features.v1): healthy / fault / recovery / post windows from the journals'
                            applied_at / removed_at, the manifest recovery phase and the observation window; metrics from the sealed
                            baseline + final captures, logs / traces / Kubernetes events from the verified archive; one UTC clock
  3 data quality            the QUALIFY telemetry classifier and separated axes (tools/qualify_replay.replay -> telemetry_quality)
  4 dataset admission       structural ADMITTED / REJECTED / INSUFFICIENT_EVIDENCE with reasons; failed episodes are recorded, never
                            dropped; training eligibility is separate and follows the existing rule (tools/qualify_readiness.assess:
                            FACTORY_NOT_QUALIFIED stays NOT_TRAINABLE)
  5 QUALIFY verdict         QUALIFIED / REJECTED / INSUFFICIENT_EVIDENCE over explicit criteria. QUALIFIED needs an ADOPTED science
                            policy AND a frozen QUALIFY contract for the scenario (qualify_readiness.FROZEN_QUALIFY_CONTRACTS); today the
                            policy is PROPOSED and no contract is frozen, so QUALIFIED is unreachable (asserted)
  6 world-group split       a port of arena/internal/factory/datasetsplit Build / CheckManifest (group key world_bundle_sha256, order
                            sha256(seed NUL world), largest episode deficit, every split non-empty) over structurally ADMITTED
                            episodes, with a calibration partition disjoint from train / validation / test
  7 snapshot                write-once directory snapshot-<sha12>/ (0444 files, 0555 dir): MANIFEST.json (schema, code revision, input
                            identities + seals, per-record admission, content_sha256), records/, admission/, SPLIT.json, AUDIT.tsv,
                            SHA256SUMS
Nothing here writes into the store, talks to a cluster or adopts anything.
"""
import argparse
import collections
import glob
import hashlib
import json
import math
import os
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2 import acceptance, common, episode_features as ef, families, factory_cli as fc  # noqa: E402
from v2 import qualify_transfer as qt, science_policy as sp  # noqa: E402
from v2.tools import evidence_regression as er, qualify_readiness as qr, qualify_replay as rp  # noqa: E402

SNAPSHOT_SCHEMA = common.schema('dataset-snapshot')
RECORD_SCHEMA = common.schema('dataset-record')
ADMISSION_SCHEMA = common.schema('dataset-admission')
SPLIT_SCHEMA = 'arena.day9.world-group-split.v1'     # the Go datasetsplit manifest schema (ported semantics)
GROUP_KEY = 'world_bundle_sha256'
# Split policy: d9_split_snapshot's 60/20/20 train / validation / test shares, with a calibration partition carved from the train
# share (qualify_transfer: derivation / calibration worlds must be disjoint from held-out validation worlds). DEFAULT, UNADOPTED.
DEFAULT_SPLITS = (('calibration', 200), ('train', 400), ('validation', 200), ('test', 200))
SPLIT_SEED = 'odys.factory.v2.dataset-provider.split.v1'
MAX_MEMBER = 256 << 20
EP_RE = re.compile(r'^ep-[0-9a-f]{20}$')
CODE_FILES = ('ops/factory/v2/tools/dataset_provider.py', 'ops/factory/v2/episode_features.py', 'ops/factory/v2/tools/qualify_replay.py',
              'ops/factory/v2/tools/qualify_readiness.py', 'ops/factory/v2/tools/evidence_regression.py',
              'ops/factory/v2/telemetry_quality.py', 'ops/factory/v2/science_policy.py', 'ops/factory/v2/acceptance.py')
REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(HERE))))
ACTUATOR_FAMILY = {v['actuator']: k for k, v in families.FAMILIES.items() if v.get('actuator')}


# ---------------------------------------------------------------- sealed inputs
def _sums(st):
    return rp._sums(st)


def _sealed_json(st, rel, sums):
    """The parsed JSON of a stage file only when SHA256SUMS lists it and its bytes match; else None."""
    p = os.path.join(st, rel)
    if rel not in sums or not os.path.isfile(p) or os.path.getsize(p) > MAX_MEMBER:
        return None
    with open(p, 'rb') as f:
        raw = f.read()
    if hashlib.sha256(raw).hexdigest() != sums[rel]:
        return None
    return json.loads(raw)


def read_archive(st):
    """Stream the episode archive through zstd + tar (no extraction to disk): {present, entries_ok, problems, docs{name: obj}}.
    Every manifest entry is re-hashed; small JSON members are parsed; logs / traces are parsed for per-window counts."""
    arcs = sorted(glob.glob(os.path.join(st, 'run', 'archive', 'episodes', '*', 'archive.tar.zst')))
    out = {'present': bool(arcs), 'entries_ok': None, 'problems': [], 'docs': {}, 'hashes': {}}
    if not arcs:
        return out
    if not shutil.which('zstd'):
        out['problems'].append('zstd is not installed: archive members cannot be verified')
        return out
    p = subprocess.Popen(['zstd', '-dcq', '--', arcs[0]], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    try:
        with tarfile.open(fileobj=p.stdout, mode='r|') as t:
            for m in t:
                if not m.isfile() or m.size > MAX_MEMBER:
                    out['problems'].append('archive member %s skipped (not a regular file or > %d bytes)' % (m.name, MAX_MEMBER))
                    continue
                raw = t.extractfile(m).read()
                out['hashes'][m.name] = hashlib.sha256(raw).hexdigest()
                if m.name.endswith('.json') and m.name != 'brain/brainview.json':   # the brain view is hashed, never parsed here
                    try:
                        out['docs'][m.name] = json.loads(raw)
                    except ValueError:
                        out['problems'].append('archive member %s is not JSON' % m.name)
                elif m.name.endswith('.seal'):
                    out['docs'][m.name] = raw.decode('ascii', 'replace').strip()
    except (tarfile.TarError, OSError) as e:
        out['problems'].append('archive stream: %s' % e)
    finally:
        p.stdout.close()
        p.wait()
    man = out['docs'].get('manifest.json') or {}
    ents = man.get('entries') or []
    if not ents:
        out['problems'].append('the archive has no manifest.json entries')
    for e in ents:
        if out['hashes'].get(e.get('path')) != e.get('sha256'):
            out['problems'].append('archive entry %s does not hash to its manifest sha256' % e.get('path'))
    out['entries_ok'] = bool(ents) and not out['problems']
    return out


def parse_series(docs, span, max_gap):
    """[(labels, [(t, v)])] over the sealed captures (duplicates by timestamp dropped); bad timestamps / values counted."""
    by = collections.defaultdict(dict)
    bad = {'unparseable': 0, 'out_of_span': 0}
    lo, hi = (span[0] - max_gap, span[1] + max_gap) if span else (-math.inf, math.inf)
    for d in docs:
        for s in d.get('series') or []:
            lab = s.get('labels') or {}
            k = tuple(sorted(lab.items()))
            for x in s.get('samples') or []:
                try:
                    t, v = float(x['timestamp']), float(x['value'])
                except (KeyError, TypeError, ValueError):
                    bad['unparseable'] += 1
                    continue
                if not (math.isfinite(t) and math.isfinite(v)):
                    bad['unparseable'] += 1
                    continue
                if not lo <= t <= hi:
                    bad['out_of_span'] += 1
                    continue
                by[k][t] = v
    return [(dict(k), sorted(v.items())) for k, v in sorted(by.items())], bad


def _log_rows(doc):
    if not isinstance(doc, dict):
        return None
    out = []
    for r in doc.get('records') or []:
        try:
            x = json.loads(r) if isinstance(r, str) else r
        except ValueError:
            out.append((None, False))
            continue
        lvl = str(x.get('level', '')).upper()
        st = x.get('status')
        err = lvl in ('ERROR', 'WARN', 'WARNING') or str(x.get('outcome', 'ok') or 'ok') not in ('ok',) or \
            (isinstance(st, int) and st >= 500)
        out.append((ef.ts(x.get('time')), err))
    return out


def _trace_rows(doc):
    if not isinstance(doc, dict):
        return None
    return [(ef.ts(r.get('Start')), r.get('StatusCode') == 'STATUS_CODE_ERROR') for r in doc.get('records') or []]


def _event_rows(doc):
    if not isinstance(doc, dict):
        return None
    return [(ef.ts(r.get('at')), r.get('type') == 'Warning') for r in (doc.get('records') or {}).get('events') or []]


# ---------------------------------------------------------------- one episode
def _world(st, sums):
    for rel in sorted(sums):
        if rel.startswith('run/world-artifacts/worlds/'):
            w = _sealed_json(st, rel, sums)
            if not isinstance(w, dict):
                return None, rel, None
            import base64
            try:
                pub = json.loads(base64.b64decode((w.get('WorldFiles') or {})['world.json']))
            except (KeyError, ValueError, TypeError):
                pub = None
            return w, rel, pub
    return None, None, None


def release_assurance_detail(store, rel):
    """qualify_replay.release_assurance_detail, plus the store lab authorization named by the plan release_id (LAB-RELEASE records
    are named by release_id, e.g. LAB-RELEASE-72427b7-..., which the 12-hex-prefix lookup misses)."""
    d = rp.release_assurance_detail(rel.get('revision'), store)
    if d['label'] == 'UNKNOWN' and rel.get('revision') and rel.get('release_id') and \
            glob.glob(os.path.join(store, 'approved', 'LAB-RELEASE-%s-*.json' % glob.escape(rel['release_id']))):
        d = dict(d, label='FACTORY_LAB')
    return d


def release_assurance(store, rel):
    return release_assurance_detail(store, rel)['label']


def workload_audit(rec, d, topo):
    """Measured baseline load vs the planner's recorded prediction (DC-1v2 B_pred audit)."""
    g = ((d or {}).get('pre_injection_gate') or {}).get('record') or {}
    preds = []
    for s in rec.get('steps') or []:
        t = s.get('target') or {}
        p = t.get('dc1_presign') or {}
        tp = t.get('traffic_prediction') or {}
        if p or tp:
            preds.append({'family': s.get('family'), 'predicted_baseline_internal_rps': p.get('baseline_internal_rps'),
                          'predicted_projected_rps': p.get('projected_rps'), 'ceiling_rps': p.get('ceiling_rps'),
                          'traffic_prediction': tp or None})
    b = g.get('baseline_median_rps')
    pb = next((x['predicted_baseline_internal_rps'] for x in preds if x['predicted_baseline_internal_rps'] is not None), None)
    return {'metric': g.get('metric'), 'measured_baseline_median_rps': b, 'amplification': g.get('amplification'),
            'stress': g.get('stress'), 'measured_projected_rps': g.get('projected_rps'), 'ceiling_rps': g.get('ceiling_rps'),
            'screen_verdict': g.get('verdict'), 'planner_predictions': preds,
            'baseline_prediction_relative_error': (b - pb) / pb if b is not None and pb else None,
            'world_service_count': (topo or {}).get('service_count')}


def process(lc, rd, store, registry, policy):
    rec = common.read_json(lc)
    st = os.path.join(rd, 'state')
    sums = _sums(st)
    ax = er.axes(lc, rd)
    readiness = qr.assess(lc, rd)
    ds = sorted(glob.glob(os.path.join(st, 'run', 'dataset', 'ep-*.json')))
    d = _sealed_json(st, os.path.relpath(ds[0], st), sums) if ds else None
    eid = ax['episode_id']
    steps = rec.get('steps') or []
    fams = sorted({s.get('family') for s in steps if s.get('family')})
    scen = ax['scenario'] or '+'.join(fams)
    journals = []
    for p in sorted(glob.glob(os.path.join(st, 'run', 'journal', '*', '*.json'))):
        j = _sealed_json(st, os.path.relpath(p, st), sums)
        journals.append(j if isinstance(j, dict) else {'fault_id': os.path.basename(p)[:-5], '_unsealed': True})
    mw, wrel, world = _world(st, sums)
    tel = []
    for p in sorted(glob.glob(os.path.join(st, 'run', 'telemetry', 'episodes', '*.json'))):
        tel.append((os.path.relpath(p, st), _sealed_json(st, os.path.relpath(p, st), sums)))
    arc = read_archive(st) if ax['sealed'] else {'present': False, 'entries_ok': None, 'problems': [], 'docs': {}}
    truth = arc['docs'].get('evaluator/truth.json') or {}
    outcome = arc['docs'].get('evaluator/outcome.json') or {}
    obsm = arc['docs'].get('observation/metrics.json') or {}
    # ---- identity
    idp = []
    if d and truth and truth.get('episode_id') != d.get('episode_id'):
        idp.append('truth episode_id %s != manifest %s' % (truth.get('episode_id'), d.get('episode_id')))
    if d and arc['docs'].get('evaluator/truth.seal') and d.get('truth_seal') != (arc['docs']['evaluator/truth.seal'] or '').split()[0] \
            and d.get('truth_seal') != (arc['docs'].get('manifest.json') or {}).get('truth_seal'):
        idp.append('archive truth seal is not the dataset manifest truth_seal')
    wb = (mw or {}).get('WorldBundleSHA256')
    if truth and wb and (truth.get('world') or {}).get('world_bundle_sha256') != wb:
        idp.append('truth world bundle != materialized world bundle')
    for rel, doc in tel:
        if doc and (doc.get('identity') or {}).get('world_bundle_sha256') not in (None, wb):
            idp.append('telemetry %s names another world bundle' % rel)
        if doc and d and (doc.get('identity') or {}).get('episode_id') not in (None, d.get('episode_id')):
            idp.append('telemetry %s names another episode' % rel)
    prov = (d or {}).get('provenance') or {}
    if d and prov.get('world_seed') != d.get('episode_seed'):
        idp.append('world_seed %s != episode_seed %s' % (prov.get('world_seed'), d.get('episode_seed')))
    rel_ = ax['release']
    # ---- windows / features
    replay = rp.replay(lc, rd, registry, policy) if os.path.isdir(st) else None
    tol = (replay or {}).get('telemetry_tolerance') or {}
    max_gap = float(tol.get('max_gap_s') or 30.0)
    real_journals = [j for j in journals if not j.get('_unsealed')]
    wins = ef.windows(d, real_journals, obsm.get('window'))
    series, bad = parse_series([x for _, x in tel if x], wins['span'], max_gap)
    targets = sorted({(f.get('target') or {}).get('service') for f in truth.get('faults') or [] if (f.get('target') or {}).get('service')}) \
        or sorted({str(j.get('provider_ref', '')).split('/')[1] for j in real_journals if str(j.get('provider_ref', '')).count('/') >= 1})
    feats = None
    if world and d:
        feats = ef.extract(world, wins, series, max_gap, _log_rows(arc['docs'].get('observation/logs.json')),
                           _trace_rows(arc['docs'].get('observation/traces.json')),
                           _event_rows(arc['docs'].get('observation/kubernetes.json')), targets)
        feats['quality'] = {'bad_samples': bad, 'telemetry_tolerance': tol,
                            'captures': {rel: (doc or {}).get('capture_status') if doc else 'UNSEALED_OR_MISMATCH' for rel, doc in tel},
                            'archive_capture': {k: (arc['docs'].get(k) or {}).get('capture') for k in
                                                ('observation/metrics.json', 'observation/logs.json', 'observation/traces.json',
                                                 'observation/kubernetes.json')}}
    topo = (feats or {}).get('topology') or (ef.topology(world) if world else None)
    # ---- labels (evaluator side; never Brain input)
    labels = {'scenario': scen, 'families': fams, 'actuators': [j.get('fault_id') for j in real_journals],
              'actuator_families': [ACTUATOR_FAMILY.get(j.get('fault_id')) for j in real_journals],
              'targets': targets, 'params': {j.get('fault_id'): j.get('params') for j in real_journals},
              'provider_refs': {j.get('fault_id'): j.get('provider_ref') for j in real_journals},
              'factory': {'execution': ax['execution'], 'effect': ax['effect'], 'recovery': ax['recovery'], 'cleanup': ax['cleanup'],
                          'guard': ax['guard']},
              'evaluator_outcome': {'validity': outcome.get('validity'),
                                    'faults': [{k: f.get(k) for k in ('fault_id', 'actuation', 'effect', 'recovery')}
                                               for f in outcome.get('faults') or []]} if outcome else None}
    plan = er._json_or_none(os.path.join(rd, 'PLAN.json')) or {}
    identity = {'episode_id': eid, 'episode_seed': (d or {}).get('episode_seed'), 'lifecycle_seed': rec.get('seed'),
                'world_bundle_sha256': wb, 'world_truth_sha256': (truth.get('world') or {}).get('world_truth_sha256'),
                'materialized_bundle_sha256': (mw or {}).get('MaterializedBundleSHA256'),
                'experiment_id': rec.get('experiment_id'), 'release': rel_, 'source_revision': prov.get('source_revision'),
                'generator_sha': prov.get('generator_sha'), 'runtime_image_digest': prov.get('runtime_image_digest'),
                'cluster_uid': prov.get('cluster_uid'), 'world_profile': prov.get('world_profile'),
                'config_hashes': {'targets_config_sha256': prov.get('config_sha256'), 'gate_sha256': prov.get('gate_sha256'),
                                  'runner_config_sha256': plan.get('runner_config_sha256'), 'spec_sha256': rec.get('spec_sha256'),
                                  'plan_sha256': common.sha256_file(os.path.join(rd, 'PLAN.json')) if plan else None,
                                  'safety_policy_sha256': (plan.get('policy') or {}).get('policy_sha256'),
                                  'guard_thresholds_sha256': (plan.get('guard_config') or {}).get('thresholds_sha256'),
                                  'deployment_profile_sha256': (mw or {}).get('DeploymentProfileSHA256'),
                                  'phase_policy_digest': ((d or {}).get('phases') or {}).get('policy_digest'),
                                  'scenario_digest': (d or {}).get('scenario_digest')},
                'workload': {'traffic': (world or {}).get('traffic'), 'load_profile': (world or {}).get('load_profile'),
                             'truth_traffic': truth.get('traffic')},
                'seals': {'sha256sums_sha256': common.sha256_file(os.path.join(st, 'SHA256SUMS')) if sums else None,
                          'archive_sha256': (d or {}).get('archive_sha256'), 'truth_seal': (d or {}).get('truth_seal'),
                          'brainview_sha256': (d or {}).get('brainview_sha256'), 'world_artifact': wrel,
                          'lifecycle_sha256': common.sha256_file(lc)}}
    verification = {'sealed': ax['sealed'], 'seal_ok': ax['seal_ok'], 'archive_present': ax['archive_present'],
                    'archive_ok': ax['archive_ok'], 'archive_entries_ok': arc['entries_ok'], 'archive_problems': arc['problems'],
                    'release_bound': rel_['revision'] is not None, 'release_problems': rel_['problems'],
                    'provenance_matches_release': rel_['revision'] is not None and prov.get('source_revision') == rel_['revision'],
                    'identity_problems': idp, 'journals_sealed': all(not j.get('_unsealed') for j in journals),
                    'world_sealed': mw is not None, 'telemetry_sealed': [rel for rel, x in tel if x]}
    ra = release_assurance_detail(store, rel_)
    r = {'schema': RECORD_SCHEMA, 'record_key': None, 'lifecycle': os.path.relpath(lc, store), 'run_dir': os.path.relpath(rd, store),
         'identity': identity, 'verification': verification, 'labels': labels, 'features': feats,
         'workload_audit': workload_audit(rec, d, topo),
         'quality': {'telemetry_quality': ((replay or {}).get('axes') or {}).get('telemetry_quality'),
                     'outcome_class': (replay or {}).get('outcome_class'), 'qualify_axes': (replay or {}).get('axes'),
                     'baseline_noise': (replay or {}).get('baseline_noise'),
                     'transfer_decision': (replay or {}).get('transfer_decision'),
                     'baseline_segment': (replay or {}).get('baseline_segment'),
                     'not_assessed_windows': (replay or {}).get('not_assessed_windows'),
                     'release_assurance': ra['label'],
                     'release_assurance_notes': {'go_records_unreadable': ra['go_records_unreadable']}},
         'readiness': {'training_eligibility': readiness['training_eligibility'], 'reasons': readiness['reasons'],
                       'checks': readiness['checks']},
         'factory_dataset_decision': (d or {}).get('decision')}
    r['dispositions'] = dispositions(store, eid)
    r['admission'] = admit(r)
    return r


def dispositions(store, eid):
    """Operator disposition records naming this episode (store dispositions/*-<episode>-DISPOSITION-*.json), cited, never acted on."""
    out = []
    if not EP_RE.match(str(eid)):
        return out
    for p in sorted(glob.glob(os.path.join(store, 'dispositions', '*-%s-DISPOSITION-*.json' % eid))):
        d = er._json_or_none(p) or {}
        out.append({'path': os.path.relpath(p, store), 'sha256': common.sha256_file(p), 'classification': d.get('classification'),
                    'decision': d.get('decision')})
    return out


# ---------------------------------------------------------------- admission
def admit(r):
    v, lb, q, f = r['verification'], r['labels']['factory'], r['quality'], r['features']
    rej, ins, notes = [], [], []
    if lb['execution'] == 'INCONCLUSIVE_EPISODE':
        ins.append('EXECUTION_INCONCLUSIVE_EPISODE: the FACTORY outcome is inconclusive (never upgraded)')
    elif lb['execution'] != 'VALID_EPISODE':
        rej.append('EXECUTION_%s: the FACTORY episode did not execute validly (recorded, not dropped)' % lb['execution'])
    for dsp in r.get('dispositions') or []:
        notes.append('operator disposition %s: %s / %s' % (dsp.get('path'), dsp.get('classification'), dsp.get('decision')))
    if v['sealed'] and v['seal_ok'] is False:
        rej.append('SEAL_MISMATCH: a stage file does not re-hash to SHA256SUMS')
    if v['archive_present'] and v['archive_ok'] is False:
        rej.append('ARCHIVE_MISMATCH: archive.tar.zst does not re-hash to archive.sha256')
    if v['archive_entries_ok'] is False:
        rej.append('ARCHIVE_ENTRY_MISMATCH: %s' % '; '.join(v['archive_problems']))
    if not v['release_bound']:
        rej.append('RELEASE_UNBOUND: %s' % '; '.join(v['release_problems']))
    elif r['identity']['source_revision'] is not None and not v['provenance_matches_release']:
        rej.append('PROVENANCE_RELEASE_MISMATCH: provenance %s is not the plan release %s' % (
            r['identity']['source_revision'], r['identity']['release']['revision']))
    if v['identity_problems']:
        rej.append('IDENTITY_MISMATCH: %s' % '; '.join(v['identity_problems']))
    if lb['cleanup'] not in ('CLEAN', None) and 'UNKNOWN' not in str(lb['cleanup']):
        rej.append('CLEANUP_%s' % lb['cleanup'])
    if not v['sealed']:
        ins.append('UNSEALED: the stage has no SHA256SUMS')
    if lb['execution'] == 'VALID_EPISODE' and not v['archive_present']:
        ins.append('ARCHIVE_ABSENT')
    if 'UNKNOWN' in str(lb['cleanup']) or lb['cleanup'] is None:
        ins.append('CLEANUP_%s: cleanup is not verified' % lb['cleanup'])
    if not v['world_sealed']:
        ins.append('WORLD_MISSING: no sealed materialized world (topology unknown)')
    if not v['journals_sealed']:
        ins.append('JOURNAL_UNSEALED')
    if not v['telemetry_sealed']:
        ins.append('TELEMETRY_MISSING: no sealed telemetry capture')
    if f is None:
        ins.append('FEATURES_UNAVAILABLE: no dataset manifest or world')
    else:
        for wn in ('healthy', 'fault', 'recovery'):
            if f['windows'].get(wn) is None:
                ins.append('WINDOW_%s_MISSING' % wn.upper())
        if f['window_reasons']:
            notes += f['window_reasons']
        h = ((f['aggregate'].get('healthy') or {}).get('all') or {})
        if f['windows'].get('healthy') and not h.get('requests'):
            ins.append('HEALTHY_REFERENCE_EMPTY: no request counted in the healthy window')
    tq = q['telemetry_quality']
    if tq in ('MISSING', 'BROKEN_CRITICAL', 'UNCERTAIN', None):
        ins.append('TELEMETRY_%s (telemetry_quality classifier)' % tq)
    if q.get('not_assessed_windows'):
        notes.append('%d event-judged window(s) NOT_ASSESSED by the sampled-telemetry classifier (judged from pod events)' %
                     q['not_assessed_windows'])
    if lb['recovery'] not in ('RECOVERED', None):
        notes.append('recovery %s is a genuine outcome label, not an admission defect' % lb['recovery'])
    status = 'REJECTED' if rej else 'INSUFFICIENT_EVIDENCE' if ins else 'ADMITTED'
    return {'structural': status, 'reasons': rej + ins, 'notes': notes}


# ---------------------------------------------------------------- QUALIFY evaluator
def governance(policy):
    reg = qt.load_registry(qt.REGISTRY_PATH)
    return {'science_policy': {'policy_id': policy.get('policy_id'), 'status': policy.get('status'),
                               'content_sha256': policy.get('content_sha256'),
                               'adopted': policy.get('status') == 'ADOPTED' and bool((policy.get('adoption') or {}).get('decided_at'))},
            'frozen_qualify_contracts': dict(qr.FROZEN_QUALIFY_CONTRACTS),
            'calibration_registry': {'calibrations': len(reg.get('calibrations') or []), 'path': os.path.relpath(qt.REGISTRY_PATH, REPO)},
            'transfer_revision': qt.REVISION_ID,
            'unadopted_constants': {k: {'value': v, 'source': 'science_policy.DESIGN', 'status': policy.get('status')}
                                    for k, v in sorted(sp.DESIGN.items())},
            'unadopted_policy_numbers': {'alpha': policy.get('alpha'), 'power': policy.get('power'),
                                         'status': policy.get('status'), 'source': 'science_policy.default_policy'}}


def _c(cid, status, why, refs):
    return {'id': cid, 'status': status, 'explanation': why, 'evidence_refs': refs}


def gate_a_controls(records):
    """{world_bundle_sha256: [(record_key, segment)]} of the same-world HEALTHY-CONTROL sessions that may serve as Gate-A segments
    (QUALIFY-HEALTHY-CONTROL-PROTOCOL section 2): no planned fault family and zero journaled actuators, VALID_EPISODE, structurally ADMITTED, a measured sealed baseline
    segment (relabelled phase healthy_episode). The match keys M2-M8 are not yet checked here (only M1, the world bundle), so a
    PASS stays unreachable through the guard's own missing requirements. None exist today (G1: the V2 launcher offers no E1)."""
    out = collections.defaultdict(list)
    for r in records:
        seg, w = r['quality'].get('baseline_segment'), r['identity']['world_bundle_sha256']
        if w and seg and not r['labels']['actuators'] and not r['labels'].get('families', ['?']) \
                and r['labels']['factory']['execution'] == 'VALID_EPISODE' \
                and r['admission']['structural'] == 'ADMITTED':
            out[w].append((r['record_key'], dict(seg, phase='healthy_episode')))
    return dict(out)


def _idn(r):
    return r.get('identity') or {}


def _cfg(r, k):
    return (_idn(r).get('config_hashes') or {}).get(k)


# QUALIFY-HEALTHY-CONTROL-PROTOCOL section 3: the match keys a sealed provider record carries. Each must be byte-equal
# between the judged session and a control; a key absent on either side is UNVERIFIED (named, never assumed equal).
MATCH_KEYS = (
    ('M1', 'world bundle sha256', lambda r: _idn(r).get('world_bundle_sha256')),
    ('M1', 'generator sha', lambda r: _idn(r).get('generator_sha')),
    ('M1', 'load profile', lambda r: (_idn(r).get('workload') or {}).get('load_profile')),
    ('M2', 'source revision', lambda r: (_idn(r).get('release') or {}).get('revision')),
    ('M2', 'release candidate sha256', lambda r: (_idn(r).get('release') or {}).get('candidate_sha256')),
    ('M2', 'runtime image digest', lambda r: _idn(r).get('runtime_image_digest')),
    ('M2', 'gate sha256', lambda r: _cfg(r, 'gate_sha256')),
    ('M3', 'deployment profile sha256', lambda r: _cfg(r, 'deployment_profile_sha256')),
    ('M4', 'phase policy digest', lambda r: _cfg(r, 'phase_policy_digest')),
    ('M4', 'targets config sha256', lambda r: _cfg(r, 'targets_config_sha256')),
    ('M5', 'cluster uid', lambda r: _idn(r).get('cluster_uid')),
    ('M5', 'environment (safety) policy sha256', lambda r: _cfg(r, 'safety_policy_sha256')),
)
# keys the protocol requires that no sealed provider record carries today: they stay UNVERIFIED until a record does
MATCH_UNRECORDED = ('M2 source_modified=false', 'M3 world-overrides sha256', 'M4 experiment options without the fault list',
                    'M5 Kubernetes version and node count', 'M6 host (CPU model, vCPUs, memory, kernel, container runtime, free-memory band)',
                    'M8 guard breaches and telemetry class of the control')


def control_match(subject, control):
    """One stamped-in-the-criterion match record (protocol section 3): mismatch excludes the control (keys only, never values);
    unverified keys keep the guard non-authoritative."""
    mismatch, unverified = [], []
    for k, label, get in MATCH_KEYS:
        a, b = get(subject), get(control)
        if a is None or b is None:
            unverified.append('%s %s' % (k, label))
        elif a != b:
            mismatch.append('%s %s' % (k, label))
    lb, v = (control.get('labels') or {}).get('factory') or {}, control.get('verification') or {}
    for label, val, good in (('M8 execution', lb.get('execution'), ('VALID_EPISODE',)), ('M8 cleanup', lb.get('cleanup'), ('CLEAN',)),
                             ('M8 seal', v.get('seal_ok'), (True,)), ('M8 archive', v.get('archive_ok'), (True,))):
        if val is None:
            unverified.append(label)
        elif val not in good:
            mismatch.append(label)
    return {'control': control.get('record_key'), 'match': not mismatch, 'mismatch': mismatch, 'unverified': unverified + list(MATCH_UNRECORDED)}


def pinned_gate_line(scenario, gov, contract_dir):
    """The frozen QUALIFY contract's gate_a_departure.v1 tolerance_ref for this scenario, read from contract_dir/<sha256>.json and
    checked against the frozen sha (content-addressed). Returns (line or None, problem or None); no frozen contract: (None, None)."""
    sha = (gov.get('frozen_qualify_contracts') or {}).get(scenario)
    if not sha:
        return None, None
    if not contract_dir:
        return None, 'the frozen contract %s of %s was not given to the provider (--qualify-contracts)' % (sha, scenario)
    p = os.path.join(contract_dir, '%s.json' % sha)
    try:
        with open(p, 'rb') as f:
            raw = f.read()
    except OSError:
        return None, 'the frozen contract %s of %s is not in %s' % (sha, scenario, contract_dir)
    if hashlib.sha256(raw).hexdigest() != sha:
        return None, 'the frozen contract file %s does not hash to its pinned sha256' % p
    lines = []

    def walk(x):
        if isinstance(x, dict):
            tr = x.get('tolerance_ref')
            if isinstance(tr, str) and tr.startswith('gate_a_departure.v1 '):
                lines.append(tr)
            for y in x.values():
                walk(y)
        elif isinstance(x, list):
            for y in x:
                walk(y)
    try:
        walk(json.loads(raw))
    except ValueError:
        return None, 'the frozen contract %s is not JSON' % sha
    if len(set(lines)) != 1:
        return None, 'the frozen contract %s pins %d distinct gate_a_departure.v1 lines (exactly one is required)' % (sha, len(set(lines)))
    return lines[0], None


def gate_criterion(r, gov, controls, control_records=None, contract_dir=None):
    """G3: the D-STAT-2 episode-vs-Gate-A guard over sealed evidence (qualify_replay.gate_a_departure_offline, SHADOW). PASS only
    when the guard itself is authoritative; a measured departure is INSUFFICIENT_EVIDENCE (INCONCLUSIVE), never FAIL.
    control_records ({record_key: record}): each same-world control is matched on M1-M8 first; a mismatch excludes it before any
    statistic, an unverified key keeps the guard non-authoritative. contract_dir: where the frozen contracts are (by sha256)."""
    w = r['identity']['world_bundle_sha256']
    cands = [(key, seg) for key, seg in (controls or {}).get(w, []) if key != r.get('record_key')] if w else []
    matches, unverified = [], set()
    if control_records is not None:
        kept = []
        for key, seg in cands:
            m = control_match(r, control_records.get(key) or {'record_key': key})
            matches.append(m)
            unverified.update(m['unverified'])
            if m['match']:
                kept.append((key, seg))
        cands = kept
    ctl = [seg for _, seg in cands]
    line, problem = pinned_gate_line(r['labels']['scenario'], gov, contract_dir)
    g = rp.gate_a_departure_offline(ctl, r['quality'].get('baseline_segment'), sp.default_policy(), pinned_line=line)
    g['control_matches'] = matches
    miss = list(g['missing_requirements'])
    if problem:
        miss.append(problem)
    excluded = [m for m in matches if not m['match']]
    if excluded:
        miss.append('%d same-world control(s) excluded on match keys before any statistic: %s' % (
            len(excluded), '; '.join('%s (%s)' % (m['control'], ', '.join(m['mismatch'])) for m in excluded)))
    if ctl and control_records is None:
        miss.append('healthy-control match keys M2-M8 (release, deployment, options, cluster, host, time, validity) are not verified '
                    'by this provider (QUALIFY-HEALTHY-CONTROL-PROTOCOL section 3)')
    elif ctl and unverified:
        miss.append('healthy-control match keys not verifiable from the sealed records: %s' % ', '.join(sorted(unverified)))
    status = 'PASS' if g['status'] == 'PASS' and not miss else 'INSUFFICIENT_EVIDENCE'
    sh = g.get('shadow') or {}
    return _c('gate_a_departure', status,
              'guard %s (shadow %s, D %s, z_crit %s) over %d same-world healthy-control segment(s); missing: %s' % (
                  g['status'], g['shadow_status'], None if sh.get('D') is None else round(sh['D'], 4),
                  None if sh.get('z_crit') is None else round(sh['z_crit'], 4), len(ctl), '; '.join(miss) or 'none'),
              ['quality.baseline_segment', 'qualify_replay.gate_a_departure_offline', 'evaluator/v4.py gate_verify']), g


def qualify(r, gov, split, by_world, controls=None, control_records=None, contract_dir=None):
    v, lb, q, f, idn = r['verification'], r['labels']['factory'], r['quality'], r['features'], r['identity']
    axes = q.get('qualify_axes') or {}
    P, F, I, NA = 'PASS', 'FAIL', 'INSUFFICIENT_EVIDENCE', 'NOT_APPLICABLE'
    exec_failed = lb['execution'] not in ('VALID_EPISODE', 'INCONCLUSIVE_EPISODE')   # INCONCLUSIVE is never a FAIL nor a PASS
    c = []
    integ = v['seal_ok'] and v['archive_ok'] and v['archive_entries_ok'] and v['release_bound'] and v['provenance_matches_release'] \
        and not v['identity_problems']
    bad_integ = v['seal_ok'] is False or (v['archive_present'] and v['archive_ok'] is False) or v['archive_entries_ok'] is False or bool(v['identity_problems'])
    c.append(_c('provenance', P if integ else F if bad_integ or not v['release_bound'] else I,
                'seal %s, archive %s, archive entries %s, release bound %s (%s), provenance=release %s, identity problems %s' % (
                    v['seal_ok'], v['archive_ok'], v['archive_entries_ok'], v['release_bound'], idn['release'].get('release_id'),
                    v['provenance_matches_release'], v['identity_problems'] or 'none'),
                ['state/SHA256SUMS', 'state/run/archive', 'run/PLAN.json', 'run/OPERATOR-GO.json', idn['release'].get('candidate')]))
    pp = sp.params(sp.default_policy())
    hw = (f or {}).get('windows', {}).get('healthy')
    cov = acceptance.gate_a_coverage([{'start': _iso(hw[0]), 'end': _iso(hw[1])}] if hw else [], pp)
    hreq = (((f or {}).get('aggregate') or {}).get('healthy') or {}).get('all', {}).get('requests')
    c.append(_c('healthy_reference_validity', I if hw and hreq else F if lb['execution'] == 'VALID_EPISODE' and f and not hw else I,
                'same-episode healthy window %s s with %s requests; D-STAT-4 Gate-A coverage %d segment(s) over %.0f s vs required %s '
                '(policy %s): a FROZEN contract needs it' % (
                    round(hw[1] - hw[0], 1) if hw else None, hreq, cov['segments'], cov['span_s'], cov['required'],
                    gov['science_policy']['status']),
                ['features.windows.healthy', 'science_policy.DESIGN.MIN_GATE_A_*', 'acceptance.gate_a_coverage']))
    acts = r['labels']['evaluator_outcome'] or {}
    applied = [x.get('actuation') for x in acts.get('faults') or []]
    fw = (f or {}).get('per_fault_windows') or []
    if exec_failed and not applied:
        fa = (F, 'execution %s: no fault application evidence' % lb['execution'])
    elif applied and all(a == 'APPLIED' for a in applied) and fw and all(w['window'][0] and w['window'][1] for w in fw):
        fa = (P, 'every actuator APPLIED with applied_at / removed_at journaled: %s' % [(w['fault_id'], w['applied_at'], w['removed_at']) for w in fw])
    else:
        fa = (F if applied and any(a != 'APPLIED' for a in applied) else I, 'actuation %s, journal windows %s' % (applied, fw))
    c.append(_c('fault_application', fa[0], fa[1], ['state/run/journal', 'archive evaluator/outcome.json']))
    c.append(_c('observable_manifestation', F if exec_failed else I,
                'FACTORY phase observation %s is descriptive only; QUALIFY manifestation = %s (needs a measured, powered effect test '
                'under a frozen adopted contract); statistical_acceptance %s' % (
                    lb['effect'], axes.get('fault_manifestation'), axes.get('statistical_acceptance')),
                ['lifecycle episode_result.fault_manifestation', 'telemetry_quality._axes']))
    multi = len(r['labels']['actuators']) > 1
    lc_ = (f or {}).get('label_conditioned') or {}
    c.append(_c('causal_attribution', F if exec_failed else I,
                ('compound episode: no adopted compound evaluator qualifies the combination (admission.py); ' if multi else '') +
                'attribution needs the contract\'s collateral / namespace-stationarity checks (unadopted); descriptive '
                'distance-ordered impact recorded (label-conditioned): %s' % {k: (v_.get('fault') or {}).get('mean_latency_rel_healthy')
                                                                            for k, v_ in (lc_.get('by_distance') or {}).items()},
                ['features.label_conditioned.by_distance']))
    if lb['recovery'] in ('NOT_RECOVERED', 'FAILED') or (lb['cleanup'] not in (None, 'CLEAN') and 'UNKNOWN' not in str(lb['cleanup'])):
        rc = (F, 'recovery %s, cleanup %s: measured non-recovery / failed cleanup' % (lb['recovery'], lb['cleanup']))
    else:
        rc = (I, 'FACTORY recovery %s, cleanup %s; QUALIFY recovery needs the contract\'s recovery / post-recovery checks (unadopted); '
                 'recovered share of affected services %s' % (lb['recovery'], lb['cleanup'],
                                                               ((f or {}).get('recovery_structure') or {}).get('recovered_affected_share')))
    c.append(_c('recovery', rc[0], rc[1], ['lifecycle verdict.recovery', 'lifecycle cleanup', 'features.recovery_structure']))
    tq = q['telemetry_quality']
    c.append(_c('telemetry_completeness', P if tq in ('CLEAN', 'TOLERABLE_INTERRUPTION') and not q.get('not_assessed_windows')
                else F if tq == 'BROKEN_CRITICAL' else I,
                'telemetry_quality %s, NOT_ASSESSED event windows %s, bad samples %s' % (
                    tq, q.get('not_assessed_windows'), ((f or {}).get('quality') or {}).get('bad_samples')),
                ['telemetry_quality.classify_telemetry', 'state/run/telemetry']))
    n = q.get('baseline_noise') or {}
    gc, graw = gate_criterion(r, gov, controls, control_records, contract_dir)
    gc['guard'] = {k: graw.get(k) for k in ('status', 'shadow_status', 'shadow', 'coverage', 'evaluator_gate_enabled', 'notes')}
    c.append(gc)
    c.append(_c('statistical_uncertainty', I,
                'no frozen adopted contract: no MDE / power is evaluated; healthy noise measured on %s windows (%s s) vs K_REP %s '
                '(PROPOSED)' % (n.get('windows'), n.get('seconds'), sp.DESIGN['K_REP']),
                ['qualify_transfer.noise', 'science_policy.DESIGN']))
    part = (split.get('partition_of') or {}).get(idn['world_bundle_sha256']) if split.get('ok') else None
    if r['admission']['structural'] != 'ADMITTED':
        si = (NA, 'not structurally admitted: not placed in any partition')
        uw = (NA, 'not structurally admitted')
    elif not split.get('ok'):
        si = (I, 'split refused: %s' % split.get('refusal'))
        uw = (I, 'split refused')
    else:
        leaks = split.get('leaks') or []
        si = (P if not leaks else F, 'world %s in partition %s only; calibration worlds disjoint from train/validation/test; leaks %s' % (
            (idn['world_bundle_sha256'] or '')[:12], part, leaks or 'none'))
        if part in ('validation', 'test'):
            uw = (P, 'held-out partition %s: the world is absent from train and calibration' % part)
        else:
            uw = (NA, 'partition %s is not an evaluation partition' % part)
    c.append(_c('split_independence', si[0], si[1], ['SPLIT.json']))
    c.append(_c('unseen_world_evaluation', uw[0], uw[1], ['SPLIT.json']))
    ra = q.get('release_assurance')
    same = by_world.get(idn['world_bundle_sha256'], []) if idn['world_bundle_sha256'] else []
    c.append(_c('reproducibility', I,
                'world spec reproducible from seed %s (world bundle %s, generator %s); %d recorded episode(s) of this world; release '
                'assurance %s (QUALIFY needs INDEPENDENT_REBUILD)' % (idn['episode_seed'], (idn['world_bundle_sha256'] or '')[:12],
                                                                    (idn['generator_sha'] or '')[:12], len(same), ra),
                ['run/state/run/world-artifacts', 'release_proof', 'store approved/LAB-RELEASE-*']))
    missing = []
    if not gov['science_policy']['adopted']:
        missing.append('science policy %s is %s (adoption V2-SC-1 r6 not recorded)' % (gov['science_policy']['policy_id'],
                                                                                    gov['science_policy']['status']))
    if r['labels']['scenario'] not in gov['frozen_qualify_contracts']:
        missing.append('no frozen, adopted QUALIFY contract for scenario %s' % r['labels']['scenario'])
    if not gov['calibration_registry']['calibrations']:
        missing.append('calibration registry empty (D-STAT-4T)')
    if ra != 'INDEPENDENT_REBUILD':
        missing.append('release assurance %s, QUALIFY needs INDEPENDENT_REBUILD' % ra)
    if gc['status'] != P:
        missing.append('gate_a_departure guard not authoritative (%s; G1 E1 healthy controls, G3 review / enablement)' % gc['guard']['status'])
    c.append(_c('governance', P if not missing else I, '; '.join(missing) or 'adopted', ['science_policy.py', 'qualify_readiness.py']))
    fails = [x['id'] for x in c if x['status'] == F]
    ins = [x['id'] for x in c if x['status'] == I]
    if fails:
        verdict = 'REJECTED'
    elif not ins and gov['science_policy']['adopted'] and r['labels']['scenario'] in gov['frozen_qualify_contracts']:
        verdict = 'QUALIFIED'
    else:
        verdict = 'INSUFFICIENT_EVIDENCE'
    # hard rule: no adopted science policy + frozen contract -> never QUALIFIED
    assert verdict != 'QUALIFIED' or (gov['science_policy']['adopted'] and r['labels']['scenario'] in gov['frozen_qualify_contracts'])
    return {'verdict': verdict, 'failed': fails, 'insufficient': ins, 'missing_requirements': missing, 'criteria': c}


def _iso(t):
    import datetime
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%fZ')


# ---------------------------------------------------------------- world-group split (port of datasetsplit.Build / CheckManifest)
def build_split(recs, splits=DEFAULT_SPLITS, seed=SPLIT_SEED):
    """recs = [(episode_id, world_bundle_sha256)]. Returns the Go-shaped manifest or {'ok': False, 'refusal'}."""
    pol = {'seed': seed, 'splits': [{'name': n, 'fraction_permille': f} for n, f in splits]}
    if sum(f for _, f in splits) != 1000 or len(splits) < 2:
        return {'ok': False, 'refusal': 'split fractions must sum to 1000 permille over >= 2 splits', 'policy': pol}
    world_of = {}
    for e, w in recs:
        if not w or not re.match(r'^[0-9a-f]{64}$', w):
            return {'ok': False, 'refusal': 'episode %s has no %s (a missing group key is never defaulted)' % (e, GROUP_KEY), 'policy': pol}
        if world_of.get(e, w) != w:
            return {'ok': False, 'refusal': 'episode %s is recorded in two worlds' % e, 'policy': pol}
        world_of[e] = w
    groups = collections.defaultdict(list)
    for e, w in world_of.items():
        groups[w].append(e)
    if not groups:
        return {'ok': False, 'refusal': 'no records', 'policy': pol}
    canon = sorted(world_of.items())
    input_sha = hashlib.sha256(''.join('%s\t%s\n' % x for x in canon).encode()).hexdigest()
    # review 1 MAJOR-1: a world's partition depends ONLY on its own id (seeded hash bucket over the policy's permille shares),
    # never on which other worlds are present, so adding episodes never moves an existing world between partitions (no
    # cross-snapshot leak). A split may be empty while few worlds exist; that is reported, not filled by moving worlds.
    edges, acc = [], 0
    for n, frac in splits:
        acc += frac
        edges.append((acc, n))
    if acc != 1000:
        return {'ok': False, 'policy': pol, 'input_sha256': input_sha, 'refusal': 'split shares sum to %d permille, not 1000' % acc}
    ec, gc = {n: 0 for n, _ in splits}, {n: 0 for n, _ in splits}
    out = []
    for w in sorted(groups):
        b = int(hashlib.sha256((seed + '\x00' + w).encode()).hexdigest()[:8], 16) % 1000
        best = next(n for e_, n in edges if b < e_)
        eps = sorted(groups[w])
        out.append({'world_bundle_sha256': w, 'split': best, 'bucket_permille': b, 'episodes': eps})
        ec[best] += len(eps)
        gc[best] += 1
    out.sort(key=lambda g: g['world_bundle_sha256'])
    m = {'schema': SPLIT_SCHEMA, 'group_key': GROUP_KEY, 'policy': pol, 'input_sha256': input_sha, 'groups': out,
         'episode_counts': ec, 'group_counts': gc, 'frozen_before_fit': True,
         'assignment': 'per-world seeded hash bucket (stable across snapshots; review 1 MAJOR-1)',
         'empty_splits': sorted(n for n, _ in splits if gc[n] == 0),
         'policy_status': 'DEFAULT_UNADOPTED (d9_split_snapshot 60/20/20 shares; calibration carved from train)',
         'training_use': 'NONE: no episode is training-eligible (FACTORY_NOT_QUALIFIED); the split is the leakage-safe placement '
                         'that a future eligible set must respect'}
    m['leaks'] = check_split(m)
    m['ok'] = not m['leaks']
    m['partition_of'] = {g['world_bundle_sha256']: g['split'] for g in out}
    return m


def check_split(m):
    leaks, so_g, so_e = [], {}, {}
    names = {s['name'] for s in m['policy']['splits']}
    eps, grs = collections.Counter(), collections.Counter()
    for g in m['groups']:
        if not g['world_bundle_sha256']:
            leaks.append('EPISODE_WITHOUT_GROUP %s' % g['episodes'])
        if g['split'] not in names:
            leaks.append('UNKNOWN_SPLIT %s' % g['split'])
        if so_g.get(g['world_bundle_sha256'], g['split']) != g['split']:
            leaks.append('GROUP_IN_MORE_THAN_ONE_SPLIT %s' % g['world_bundle_sha256'])
        so_g[g['world_bundle_sha256']] = g['split']
        grs[g['split']] += 1
        for e in g['episodes']:
            if e in so_e:
                leaks.append('EPISODE_IN_MORE_THAN_ONE_SPLIT %s' % e)
            so_e[e] = g['split']
            eps[g['split']] += 1
    for n in names:
        if eps[n] != m['episode_counts'][n] or grs[n] != m['group_counts'][n]:
            leaks.append('COUNTS_DISAGREE %s' % n)
        if grs[n] == 0:
            leaks.append('EMPTY_SPLIT %s' % n)
    cal = {w for w, s in so_g.items() if s == 'calibration'}
    if cal & {w for w, s in so_g.items() if s != 'calibration'}:
        leaks.append('CALIBRATION_NOT_DISJOINT')
    return sorted(leaks)


# ---------------------------------------------------------------- snapshot
def code_revision():
    def git(*a):
        try:
            return subprocess.run(['git', '-C', REPO] + list(a), capture_output=True, text=True, timeout=30).stdout.strip()
        except (OSError, subprocess.SubprocessError):
            return None
    dirty = git('status', '--porcelain', '--', *CODE_FILES)
    return {'git_head': git('rev-parse', 'HEAD'), 'code_files_modified': bool(dirty) if dirty is not None else None,
            'code_files_sha256': {p: common.sha256_file(os.path.join(REPO, p)) for p in CODE_FILES if os.path.isfile(os.path.join(REPO, p))}}


def simple_admission(r):
    a, qv = r['admission'], r['qualify']
    return {'schema': ADMISSION_SCHEMA, 'episode_id': r['identity']['episode_id'], 'record_key': r['record_key'],
            'scenario': r['labels']['scenario'], 'release_revision': r['identity']['release']['revision'],
            'world_bundle_sha256': r['identity']['world_bundle_sha256'],
            'factory_result': r['labels']['factory']['execution'], 'structural_admission': a['structural'],
            'admission_reasons': a['reasons'], 'training_eligibility': r['training_eligibility'],
            'training_reasons': r['training_reasons'], 'qualify_verdict': qv['verdict'],
            'qualify_missing_requirements': qv['missing_requirements'], 'partition': r.get('partition'),
            'baseline_median_internal_http_rps': r['workload_audit']['measured_baseline_median_rps'],
            'world_service_count': r['workload_audit']['world_service_count']}


def _write(path, obj):
    data = (json.dumps(obj, indent=1, sort_keys=True, default=str) + '\n').encode()
    with open(path, 'xb') as f:
        f.write(data)
    os.chmod(path, 0o444)
    return hashlib.sha256(data).hexdigest()


def write_snapshot(out, records, split, gov, store):
    os.makedirs(out, exist_ok=True)
    tmp = tempfile.mkdtemp(prefix='.snapshot-', dir=out)
    files = {}
    os.makedirs(os.path.join(tmp, 'records'))
    os.makedirs(os.path.join(tmp, 'admission'))
    for r in records:
        files['records/%s.json' % r['record_key']] = _write(os.path.join(tmp, 'records', r['record_key'] + '.json'), r)
        files['admission/%s.json' % r['record_key']] = _write(os.path.join(tmp, 'admission', r['record_key'] + '.json'), simple_admission(r))
    files['SPLIT.json'] = _write(os.path.join(tmp, 'SPLIT.json'), split)
    rows = audit_rows(records)
    data = ('\t'.join(AUDIT_COLS) + '\n' + ''.join('\t'.join(str(x[c]) for c in AUDIT_COLS) + '\n' for x in rows)).encode()
    with open(os.path.join(tmp, 'AUDIT.tsv'), 'xb') as f:
        f.write(data)
    os.chmod(os.path.join(tmp, 'AUDIT.tsv'), 0o444)
    files['AUDIT.tsv'] = hashlib.sha256(data).hexdigest()
    man = {'schema': SNAPSHOT_SCHEMA, 'feature_schema': ef.SCHEMA, 'record_schema': RECORD_SCHEMA, 'admission_schema': ADMISSION_SCHEMA,
           'code': code_revision(), 'governance': gov, 'store_marker_sha256': common.sha256_file(os.path.join(store, 'STORE.json'))
           if os.path.isfile(os.path.join(store, 'STORE.json')) else None,
           'inputs': [{'record_key': r['record_key'], 'episode_id': r['identity']['episode_id'], 'lifecycle': r['lifecycle'],
                       'seals': r['identity']['seals'], 'release': r['identity']['release']['revision'],
                       'structural_admission': r['admission']['structural'], 'training_eligibility': r['training_eligibility'],
                       'qualify_verdict': r['qualify']['verdict'], 'partition': r.get('partition')} for r in records],
           'split_sha256': files['SPLIT.json'], 'files': dict(sorted(files.items())), 'counts': summary(records)}
    man = common.stamp(man)
    sha = man['content_sha256']
    _write(os.path.join(tmp, 'MANIFEST.json'), man)
    with open(os.path.join(tmp, 'SHA256SUMS'), 'x') as f:
        for rel in sorted(files) + ['MANIFEST.json']:
            f.write('%s  %s\n' % (common.sha256_file(os.path.join(tmp, rel)), rel))
    os.chmod(os.path.join(tmp, 'SHA256SUMS'), 0o444)
    final = os.path.join(out, 'snapshot-%s' % sha[:12])
    if os.path.exists(final):
        shutil.rmtree(tmp)
        raise SystemExit('%s exists: a snapshot is write-once' % final)
    for dp, dn, _ in os.walk(tmp):
        for x in dn:
            os.chmod(os.path.join(dp, x), 0o555)
    os.rename(tmp, final)
    os.chmod(final, 0o555)
    return final, sha


AUDIT_COLS = ('record_key', 'episode_id', 'scenario', 'release', 'factory_result', 'effect', 'recovery', 'cleanup', 'structural_admission',
              'training_eligibility', 'qualify_verdict', 'partition', 'services', 'baseline_median_rps', 'reasons')


def audit_rows(records):
    out = []
    for r in records:
        out.append({'record_key': r['record_key'], 'episode_id': r['identity']['episode_id'], 'scenario': r['labels']['scenario'],
                    'release': (r['identity']['release']['release_id'] or '-'), 'factory_result': r['labels']['factory']['execution'],
                    'effect': r['labels']['factory']['effect'], 'recovery': r['labels']['factory']['recovery'],
                    'cleanup': r['labels']['factory']['cleanup'], 'structural_admission': r['admission']['structural'],
                    'training_eligibility': r['training_eligibility'], 'qualify_verdict': r['qualify']['verdict'],
                    'partition': r.get('partition') or '-', 'services': r['workload_audit']['world_service_count'],
                    'baseline_median_rps': r['workload_audit']['measured_baseline_median_rps'],
                    'reasons': ' | '.join(r['admission']['reasons'][:3] + ['QUALIFY:' + ','.join(r['qualify']['failed'] or r['qualify']['insufficient'])])})
    return out


def summary(records):
    c = collections.Counter((r['labels']['scenario'], r['admission']['structural'], r['qualify']['verdict']) for r in records)
    return {'episodes': len(records), 'by_scenario_admission_verdict': {'%s|%s|%s' % k: v for k, v in sorted(c.items())},
            'admission': dict(collections.Counter(r['admission']['structural'] for r in records)),
            'qualify': dict(collections.Counter(r['qualify']['verdict'] for r in records)),
            'training_eligible': sum(r['training_eligibility'] == 'ELIGIBLE' for r in records)}


# ---------------------------------------------------------------- driver
def run(store, out, splits=DEFAULT_SPLITS, contract_dir=None):
    store = os.path.abspath(store)
    rp._RA['store'] = store
    policy = sp.default_policy()
    registry = qt.load_registry(qt.REGISTRY_PATH)
    gov = governance(policy)
    records = []
    for lc, rd in er.episodes(store):
        r = process(lc, rd, store, registry, policy)
        e = r['identity']['episode_id']
        r['record_key'] = e if EP_RE.match(str(e)) else 'noid-' + hashlib.sha256(r['lifecycle'].encode()).hexdigest()[:16]
        records.append(r)
    keys = collections.Counter(r['record_key'] for r in records)
    for r in records:      # a repeated episode id (a re-run attempt) keeps every record, disambiguated by its lifecycle path
        if keys[r['record_key']] > 1:
            r['record_key'] += '-' + hashlib.sha256(r['lifecycle'].encode()).hexdigest()[:8]
    adm = [(r['record_key'], r['identity']['world_bundle_sha256']) for r in records if r['admission']['structural'] == 'ADMITTED']
    split = build_split(adm, splits) if adm else {'ok': False, 'refusal': 'no ADMITTED episode'}
    by_world = collections.defaultdict(list)
    for r in records:
        if r['identity']['world_bundle_sha256']:
            by_world[r['identity']['world_bundle_sha256']].append(r['record_key'])
    controls = gate_a_controls(records)
    by_key = {r['record_key']: r for r in records}
    for r in records:
        r['partition'] = (split.get('partition_of') or {}).get(r['identity']['world_bundle_sha256']) \
            if split.get('ok') and r['admission']['structural'] == 'ADMITTED' else None
        r['qualify'] = qualify(r, gov, split, by_world, controls, by_key, contract_dir)
        r['training_eligibility'], r['training_reasons'] = training_decision(r)
    assert not any(r['qualify']['verdict'] == 'QUALIFIED' for r in records) or gov['science_policy']['adopted']
    path, sha = write_snapshot(out, records, split, gov, store)
    return records, split, path, sha


def training_decision(r):
    """(training_eligibility, training_reasons) of one record whose admission, qualify and readiness are set."""
    tr = list(r['readiness']['reasons'])
    if (r['factory_dataset_decision'] or {}).get('disposition') not in (None, 'TRAINABLE'):
        tr += ['FACTORY_DATASET_%s' % x for x in (r['factory_dataset_decision'] or {}).get('reasons') or []]
    if r['qualify']['verdict'] != 'QUALIFIED':
        tr.append('QUALIFY_%s' % r['qualify']['verdict'])
    if r['admission']['structural'] != 'ADMITTED':
        tr.append('STRUCTURAL_%s' % r['admission']['structural'])
    # An episode in which the executor ran (or attempted) a recovery action is recovery under intervention, never an
    # untouched fault experiment: never trainable, whatever else holds (the Go dataset admission's INTERVENED reason).
    intervened = 'INTERVENED' in ((r['factory_dataset_decision'] or {}).get('reasons') or [])
    if intervened:
        tr.append('INTERVENED')
    eligible = (r['admission']['structural'] == 'ADMITTED' and r['qualify']['verdict'] == 'QUALIFIED'
                and r['readiness']['training_eligibility'] == 'ELIGIBLE' and not intervened)
    return ('ELIGIBLE' if eligible else 'NOT_TRAINABLE'), sorted(set(tr))


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('--store', default=os.path.expanduser('~/factory-store'))
    ap.add_argument('--out', required=True, help='output directory (never inside the store)')
    ap.add_argument('--qualify-contracts', default=None,
                    help='directory of frozen QUALIFY contracts named <sha256>.json (their pinned gate_a_departure.v1 lines govern the guard)')
    a = ap.parse_args(argv)
    st, out = os.path.realpath(a.store), os.path.realpath(a.out)
    if out == st or out.startswith(st + os.sep):
        raise SystemExit('refused: --out must not lie inside the store (the store is read-only input)')
    records, split, path, sha = run(a.store, a.out, contract_dir=a.qualify_contracts)
    for x in audit_rows(records):
        print('\t'.join(str(x[c]) for c in AUDIT_COLS))
    s = summary(records)
    print(json.dumps(s, indent=1, sort_keys=True))
    print('split: %s' % ('ok %s' % split.get('group_counts') if split.get('ok') else 'REFUSED: %s' % split.get('refusal')))
    print('snapshot %s content_sha256 %s' % (path, sha))
    return 0


if __name__ == '__main__':
    sys.exit(main())
