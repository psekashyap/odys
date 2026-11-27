"""P5 real-evidence regression (read-only): re-derive the independent outcome axes of every recorded Factory episode from the
lab store and check the invariants the master plan requires. It never writes into the store.

Axes kept separate per episode (project checkpoint P5, rules K and L):
  execution   lifecycle episode_result.result (VALID_EPISODE / INCONCLUSIVE_EPISODE / INVALID_EPISODE ...)
  effect      episode_result.fault_manifestation
  recovery    verdict.recovery (the independent aggregate recovery read)
  cleanup     cleanup.status (CLEAN / CLEANUP_UNKNOWN / FAILED_CLEANUP / NOT_STARTED)
  guard       verdict.guard_outcome
  evidence    seal (SHA256SUMS re-hashed now) and archive (archive.sha256 re-hashed now)
  dataset     the sealed dataset record's decision {disposition, reasons}
  provenance  source revision, seed, world profile, cluster uid, runtime image digest, brainview sha

Invariants (each violation is reported and makes the exit status 1):
  I1 every sealed state dir re-verifies its seal, every present archive re-hashes, and every VALID episode has an archive
     (a run that ended before archiving is reported as archive absent, never credited) - immutability of recorded evidence;
  I2 no FACTORY dataset record is TRAINABLE: disposition NOT_TRAINABLE with FACTORY_NOT_QUALIFIED;
  I3 a LIVE_VERIFIED credit (factory_cli.family_status) only names episodes that are VALID, OBSERVED, RECOVERED, cleanup CLEAN,
     guard not ABORTED, with seal and archive verified;
  I4 an episode whose cleanup is not CLEAN is never credited, whatever its effect or recovery;
  I5 provenance names the episode's OWN release revision and the episode's own seed. The release is the one the episode's plan
     recorded (run/PLAN.json release.revision), accepted only when that plan is bound (episode_release): its content stamp
     verifies, its bytes are the plan the OPERATOR-GO authorized (plan_sha256), the runner expected that VCS revision, and the
     store's release candidate with the plan's candidate_sha256 names that revision. An unbound plan gives no release (I5 fails
     closed). (Before 2026-11-13 this was a constant pin to c4328fd, which mis-reported every later release as FAILED_PROVENANCE.)
  I6 no V2-F02:E2v8/v1 episode (F02 Path B, rules/f02_path_b.py) is credited to any family as ordinary E2 evidence.

  python3 -I -B ops/factory/v2/tools/evidence_regression.py [--store ~/factory-store] [--json OUT]
"""
import argparse
import glob
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2 import arena_episode as ae, common, factory_cli as fc  # noqa: E402

RELEASE_REVISION = 'c4328fd56fb87f304e30cab39689504cfb269969'   # historical pin (first lab release); no longer used for I5


def store_of(path):
    """The Factory store holding `path` (the nearest ancestor with STORE.json), or None."""
    d = os.path.abspath(path)
    while True:
        if os.path.isfile(os.path.join(d, 'STORE.json')):
            return d
        up = os.path.dirname(d)
        if up == d:
            return None
        d = up


def _json_or_none(p):
    try:
        return common.read_json(p) if os.path.isfile(p) else None
    except (OSError, ValueError):
        return None


def episode_release(rd, store=None):
    """The release the episode itself ran under, from its own bound plan: {revision, release_id, candidate_sha256, problems}.
    revision is None unless every binding holds (fail closed): PLAN.json stamp, OPERATOR-GO.plan_sha256 == sha256(PLAN.json), the
    runner's ARENA_FACTORY_EXPECT_VCS_REVISION (when the runner config records one) and a store release candidate whose bytes hash to
    the plan's candidate_sha256 and whose source.revision is the plan's revision."""
    why = []
    pp = os.path.join(rd, 'PLAN.json')
    plan = _json_or_none(pp)
    if not isinstance(plan, dict):
        return {'revision': None, 'release_id': None, 'candidate_sha256': None, 'problems': ['no readable run/PLAN.json']}
    rel = plan.get('release') or {}
    rev, cand = rel.get('revision'), rel.get('candidate_sha256')
    if not common.verify_stamp(plan):
        why.append('PLAN.json content_sha256 does not verify')
    go = _json_or_none(os.path.join(rd, 'OPERATOR-GO.json')) or {}
    if go.get('plan_sha256') != common.sha256_file(pp):
        why.append('OPERATOR-GO.plan_sha256 %s is not sha256(PLAN.json)' % go.get('plan_sha256'))
    if not (isinstance(rev, str) and len(rev) == 40):
        why.append('the plan records no 40-hex release revision')
    runner = _json_or_none(os.path.join(rd, 'config', 'RUNNER.json')) or {}
    exp = (runner.get('experiment_env') or {}).get('ARENA_FACTORY_EXPECT_VCS_REVISION')
    if exp and exp != rev:
        why.append('the runner expected revision %s, the plan names %s' % (exp, rev))
    store = store or store_of(rd)
    found = None
    for c in sorted(glob.glob(os.path.join(store, 'releases', '*.json'))) if store else []:
        if cand and common.sha256_file(c) == cand:
            found = c
            break
    if not found:
        why.append('no release candidate in the store hashes to the plan candidate_sha256 %s' % cand)
    elif ((_json_or_none(found) or {}).get('source') or {}).get('revision') != rev:
        why.append('release candidate %s does not name revision %s' % (os.path.basename(found), rev))
    return {'revision': rev if not why else None, 'release_id': rel.get('release_id'), 'candidate_sha256': cand,
            'candidate': os.path.relpath(found, store) if found else None, 'problems': why}


def episodes(store):
    for lc in sorted(glob.glob(os.path.join(store, 'factory', '*', 'campaign', 'episodes', '*', '*', 'lifecycle', 'EPISODE.json')) +
                     glob.glob(os.path.join(store, 'runs', '*-lifecycle', 'EPISODE.json'))):
        ldir = os.path.dirname(lc)
        rd = ldir[:-len('-lifecycle')] if ldir.endswith('-lifecycle') else os.path.join(os.path.dirname(ldir), 'run')
        yield lc, rd


def axes(lc, rd):
    rec = common.read_json(lc)
    er, v = rec.get('episode_result') or {}, rec.get('verdict') or {}
    st = os.path.join(rd, 'state')
    ds = sorted(glob.glob(os.path.join(st, 'run', 'dataset', 'ep-*.json')))
    d = common.read_json(ds[0]) if ds else {}
    prov = d.get('provenance') or {}
    sealed = os.path.isfile(os.path.join(st, 'SHA256SUMS'))
    return {'episode_id': v.get('episode_id') or d.get('episode_id') or os.path.basename(rd),
            'scenario': fc.scenario_identity(rec) or '+'.join(sorted({s.get('family') for s in rec.get('steps') or []})),
            'lifecycle': lc, 'seed': rec.get('seed'),
            'execution': er.get('result'), 'effect': er.get('fault_manifestation'), 'recovery': v.get('recovery'),
            'cleanup': (rec.get('cleanup') or {}).get('status'), 'guard': v.get('guard_outcome'),
            'sealed': sealed, 'seal_ok': fc._seal_ok(st) if sealed else None,
            'archive_present': bool(glob.glob(os.path.join(st, 'run', 'archive', 'episodes', '*', 'archive.sha256'))),
            'archive_ok': fc._archive_ok(st) if sealed else None,
            'dataset': d.get('decision'), 'brainview_sha256': d.get('brainview_sha256'), 'release': episode_release(rd),
            # recorded = the sealed lifecycle verdict (never rewritten); rederived = from the sealed manifest by today's reader
            'baseline': {'recorded': v.get('baseline'),
                         'rederived': ae.executor_evidence(st).get('baseline') if ds else None},
            'provenance': {k: prov.get(k) for k in ('source_revision', 'source_modified', 'world_seed', 'world_profile', 'cluster_uid',
                                                    'runtime_image_digest')}}


def check(rows, status):
    bad = []
    by_id = {r['episode_id']: r for r in rows}
    for r in rows:
        e = r['episode_id']
        # an archive that exists must re-hash; a VALID episode must have one. A run that ended before archiving (INVALID,
        # never archived) is not a mismatch: it is reported as archive absent and can never be credited (I3).
        if r['sealed'] and not r['seal_ok']:
            bad.append('I1 %s: seal does not re-verify' % e)
        if r['archive_present'] and not r['archive_ok']:
            bad.append('I1 %s: archive does not re-hash' % e)
        if r['execution'] == 'VALID_EPISODE' and not r['archive_present']:
            bad.append('I1 %s: VALID episode without an archive' % e)
        if r['dataset'] is not None and (r['dataset'].get('disposition') != 'NOT_TRAINABLE'
                                         or 'FACTORY_NOT_QUALIFIED' not in (r['dataset'].get('reasons') or [])):
            bad.append('I2 %s: dataset %s' % (e, r['dataset']))
        rel = r.get('release') or {}
        if r['dataset'] is not None and (rel.get('revision') is None or r['provenance']['source_revision'] != rel['revision']):
            bad.append('I5 %s: source revision %s, episode release %s %s' % (e, r['provenance']['source_revision'],
                                                                           rel.get('revision'), rel.get('problems') or ''))
        if r['dataset'] is not None and r['seed'] is not None and r['provenance']['world_seed'] not in (None, r['seed']):
            bad.append('I5 %s: world seed %s != episode seed %s' % (e, r['provenance']['world_seed'], r['seed']))
    for fam, s in status.items():
        for e in s['live_episodes']:
            r = by_id.get(e)
            if r is None:
                bad.append('I3 %s credited to %s but not found' % (e, fam))
                continue
            if (r['execution'], r['effect'], r['recovery'], r['cleanup']) != ('VALID_EPISODE', 'OBSERVED', 'RECOVERED', 'CLEAN') \
                    or r['guard'] == 'ABORTED' or not (r['seal_ok'] and r['archive_ok']):
                bad.append('I3 %s credited to %s: %s' % (e, fam, r))
        for e in s['live_episodes'] + s['manifestation_only_episodes']:
            if by_id.get(e, {}).get('scenario') == fc.f02_path_b.SCENARIO_IDENTITY:
                bad.append('I6 %s is %s evidence (non-comparable with %s) credited to %s' % (
                    e, fc.f02_path_b.SCENARIO_IDENTITY, list(fc.f02_path_b.NON_COMPARABLE_WITH), fam))
            if by_id.get(e, {}).get('cleanup') != 'CLEAN':
                bad.append('I4 %s credited to %s with cleanup %s' % (e, fam, by_id.get(e, {}).get('cleanup')))
    return bad


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument('--store', default=os.path.expanduser('~/factory-store'))
    ap.add_argument('--json')
    a = ap.parse_args(argv)
    rows = [axes(lc, rd) for lc, rd in episodes(a.store)]
    status = fc.family_status(a.store)
    bad = check(rows, status)
    for r in rows:
        print('%-24s %-6s exec=%-21s effect=%-12s recovery=%-22s cleanup=%-15s guard=%-16s seal=%s archive=%s dataset=%s' % (
            r['episode_id'], r['scenario'], r['execution'], r['effect'], r['recovery'], r['cleanup'], r['guard'], r['seal_ok'],
            ('ok' if r['archive_ok'] else 'MISMATCH') if r['archive_present'] else 'absent', (r['dataset'] or {}).get('disposition')))
    print('baseline (recorded -> re-derived from the sealed manifest): %s' % dict(__import__('collections').Counter(
        '%s->%s' % (r['baseline']['recorded'], r['baseline']['rederived']) for r in rows)))
    print('%d episodes; %d invariant violations' % (len(rows), len(bad)))
    for b in bad:
        print('VIOLATION', b)
    if a.json:
        with open(a.json, 'x') as f:
            json.dump({'episodes': rows, 'violations': bad,
                       'live_verified': {k: v['live_episodes'] for k, v in status.items()}}, f, indent=1, sort_keys=True)
    return 1 if bad else 0


if __name__ == '__main__':
    sys.exit(main())
