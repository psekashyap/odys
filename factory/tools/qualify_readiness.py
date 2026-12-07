"""Generalized QUALIFY readiness (read-only). For every recorded Factory episode it derives, from SEALED evidence only, the
preconditions a QUALIFY dataset needs, and an explicit trainability decision with its reasons. It NEVER promotes:
FACTORY episodes stay NOT_ELIGIBLE (FACTORY_NOT_QUALIFIED) until a frozen per-family QUALIFY contract exists and an
independent review has run, which this tool cannot supply.

Axes per episode (kept separate, project checkpoint P5 and rules K and L):
  1 execution validity      lifecycle episode_result.result
  2 manifestation           lifecycle fault_manifestation
  3 recovery and cleanup    verdict.recovery, cleanup.status
  4 telemetry quality       dataset archive_complete, episode_state ARCHIVED, BrainView sha present, every fault phase dated
  5 windows                 baseline (re-derived: ADMITTED / MINIMUM_EVIDENCE_AND_STABLE), per-fault effect and recovery windows
  6 provenance              source revision (unmodified) = the episode's OWN bound release (evidence_regression.episode_release;
                            no longer a constant pin), generator sha, runtime image digest, cluster uid, world seed = episode
                            seed, world bundle sha (the sealed proof identity), truth seal, archive sha
  7 qualification           a frozen QUALIFY contract for the scenario: none exists today -> FACTORY_NOT_QUALIFIED
  8 trainability            ELIGIBLE only if 1-7 all pass AND a contract exists; otherwise NOT_ELIGIBLE with every reason
  9 intervention            an episode an ODYS remediation intervened in (its fault journal's replaced_by_remediation /
                            cleared_by_remediation record, or the Go dataset decision's INTERVENED reason) is recovery under
                            intervention: it stays VALID (nothing above changes) but is NOT_ELIGIBLE with the reason INTERVENED,
                            and the record says where that was read (intervention.sources)

Output: a JSONL of day8-c4.training-eligibility.v1 records (the format the release's world-grouped splitter
arena/internal/factory/datasetsplit ReadEligibility consumes: kind=episode, identities.{episode_id, world_bundle_sha256};
only ELIGIBLE records enter a split), plus a summary.

  python3 -I -B factory/tools/qualify_readiness.py [--store ~/factory-store] --out ELIGIBILITY.jsonl
"""
import argparse
import collections
import glob
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from factory import arena_episode as ae, common, factory_cli as fc  # noqa: E402
from factory.tools import evidence_regression as er  # noqa: E402

SCHEMA = 'day8-c4.training-eligibility.v1'
REMEDIATION_KEYS = ('replaced_by_remediation', 'cleared_by_remediation')   # the Go harness's journal attribution (INTERFACES §4)
FROZEN_QUALIFY_CONTRACTS = {}   # scenario -> frozen I4 contract sha; none adopted (science_policy.py is PROPOSED)


def world_bundle(st):
    for p in sorted(glob.glob(os.path.join(st, 'run', 'proof', 'episodes', '*-phase-final-proof.json'))):
        w = ((common.read_json(p).get('identity')) or {}).get('world_bundle_sha256')
        if isinstance(w, str) and len(w) == 64:
            return w
    return None


def intervention(journals, decision):
    """{intervened, sources, records}: whether an ODYS remediation intervened in the episode, from its fault journal records
    (replaced_by_remediation / cleared_by_remediation, written by the Go harness: FAULT_JOURNAL) and the Go dataset decision
    (reason INTERVENED: GO_DATASET_DECISION). Such an episode stays VALID but never enters detector training."""
    recs = [{'kind': k.upper(), 'fault_id': j.get('fault_id'), 'decision_id': j[k].get('decision_id'),
             'pre_intervention_sha256': j[k].get('pre_intervention_sha256'), 'at': j[k].get('at')}
            for j in journals or () if isinstance(j, dict) for k in REMEDIATION_KEYS if isinstance(j.get(k), dict)]
    sources = (['FAULT_JOURNAL'] if recs else []) + \
        (['GO_DATASET_DECISION'] if 'INTERVENED' in ((decision or {}).get('reasons') or []) else [])
    return {'intervened': bool(sources), 'sources': sources, 'records': recs}


def _journals(st):
    out = []
    for p in sorted(glob.glob(os.path.join(st, 'run', 'journal', '*', '*.json'))):
        try:
            out.append(common.read_json(p))
        except (OSError, ValueError):
            continue          # unreadable: the Go dataset decision still speaks for it
    return out


def assess(lc, rd):
    rec = common.read_json(lc)
    er_, v = rec.get('episode_result') or {}, rec.get('verdict') or {}
    st = os.path.join(rd, 'state')
    ds = sorted(glob.glob(os.path.join(st, 'run', 'dataset', 'ep-*.json')))
    d = common.read_json(ds[0]) if ds else {}
    ev = ae.executor_evidence(st) if ds else {}
    prov = d.get('provenance') or {}
    faults = (d.get('phases') or {}).get('faults') or []
    scenario = fc.scenario_identity(rec) or '+'.join(sorted({s.get('family') for s in rec.get('steps') or []}))
    reasons = []
    chk = collections.OrderedDict()
    chk['execution'] = er_.get('result') == 'VALID_EPISODE'
    chk['manifestation'] = er_.get('fault_manifestation') == 'OBSERVED'
    chk['recovery'] = v.get('recovery') == 'RECOVERED'
    chk['cleanup'] = (rec.get('cleanup') or {}).get('status') == 'CLEAN'
    chk['seal'] = fc._seal_ok(st) if os.path.isfile(os.path.join(st, 'SHA256SUMS')) else False
    chk['archive'] = fc._archive_ok(st) if chk['seal'] else False
    chk['telemetry'] = bool(d) and d.get('archive_complete') is True and d.get('episode_state') == 'ARCHIVED' and \
        bool(d.get('brainview_sha256')) and bool(faults) and all(
            (f.get('effect') or {}).get('start') and (f.get('recovery') or {}).get('start') and (f.get('recovery') or {}).get('end')
            for f in faults)
    chk['baseline_window'] = ev.get('baseline') == 'MEASURED'
    wb = world_bundle(st)
    rev = er.episode_release(rd)['revision']
    chk['provenance'] = rev is not None and prov.get('source_revision') == rev and prov.get('source_modified') is False and \
        prov.get('generator_sha') == rev and bool(prov.get('runtime_image_digest')) and \
        bool(prov.get('cluster_uid')) and prov.get('world_seed') == d.get('episode_seed') and bool(wb) and \
        bool(d.get('truth_seal')) and bool(d.get('archive_sha256'))
    chk['qualify_contract'] = scenario in FROZEN_QUALIFY_CONTRACTS
    for k, ok in chk.items():
        if not ok:
            reasons.append({'qualify_contract': 'FACTORY_NOT_QUALIFIED'}.get(k, 'FAILED_' + k.upper()))
    iv = intervention(_journals(st), d.get('decision'))
    if iv['intervened']:
        reasons.append('INTERVENED')        # recovery under intervention: VALID, never a detector-training episode
    eligible = not reasons
    return {'schema': SCHEMA, 'kind': 'episode', 'classification': 'DIAGNOSTIC/UNQUALIFIED', 'authoritative': False,
            'producer': 'factory/tools/qualify_readiness.py',
            'identities': {'episode_id': v.get('episode_id') or d.get('episode_id') or os.path.basename(rd),
                           'world_bundle_sha256': wb, 'scenario': scenario, 'episode_seed': d.get('episode_seed'),
                           'truth_seal': d.get('truth_seal'), 'archive_sha256': d.get('archive_sha256'), 'release_revision': rev},
            'windows': {'baseline': ev.get('baseline_window'),
                        'faults': [{'fault_id': f.get('fault_id'), 'effect': [(f.get('effect') or {}).get('start'),
                                                                               (f.get('effect') or {}).get('end')],
                                    'recovery': [(f.get('recovery') or {}).get('start'), (f.get('recovery') or {}).get('end')]}
                                   for f in faults]},
            'checks': chk, 'training_eligibility': 'ELIGIBLE' if eligible else 'NOT_ELIGIBLE', 'reasons': reasons,
            'intervention': iv, 'factory_dataset_decision': d.get('decision')}


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument('--store', default=os.path.expanduser('~/factory-store'))
    ap.add_argument('--out', required=True)
    a = ap.parse_args(argv)
    rows = [assess(lc, rd) for lc, rd in er.episodes(a.store)]
    with open(a.out, 'x') as f:
        for r in rows:
            f.write(json.dumps(r, sort_keys=True) + '\n')
    pre = [r for r in rows if r['reasons'] == ['FACTORY_NOT_QUALIFIED']]
    print('%d episodes; %d ELIGIBLE; %d meet every FACTORY-side precondition and lack only a frozen QUALIFY contract; '
          '%d distinct worlds among those' % (len(rows), sum(r['training_eligibility'] == 'ELIGIBLE' for r in rows), len(pre),
                                              len({r['identities']['world_bundle_sha256'] for r in pre})))
    for r in rows:
        print('%-24s %-6s %s' % (r['identities']['episode_id'], r['identities']['scenario'], ','.join(r['reasons']) or 'ELIGIBLE'))
    assert not any(r['training_eligibility'] == 'ELIGIBLE' for r in rows), 'no FACTORY episode may be ELIGIBLE without a contract'
    return 0


if __name__ == '__main__':
    sys.exit(main())
