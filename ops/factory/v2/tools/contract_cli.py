"""Build any family's derived experiment contract (odys.factory.v2.experiment-contract.v2) offline, from
{world profile (I1), world measurement (I1), fault requirements (I2), science policy (I3)} plus the adopted class-S window bounds and
the planning inputs of the load envelope. Generalizes tools/run1_f06_contract.py (which stays the frozen v1 Run 1 tool).

  nice python3 -I -B ops/factory/v2/tools/contract_cli.py build \
      --world-profile WP.json --measurement WM.json --requirements FR.json --policy SP.json \
      --bounds BOUNDS.json --planning PLAN.json --freeze-at 2026-11-05T12:00:00Z --derived-at 2026-11-05T11:55:00Z \
      --signer "<named human>" --campaign-id ID --cluster-uid UID --out-dir DIR [--executor-config EC.json]

Writes into --out-dir (never replaces a file): DERIVATION-INPUT.json (I3), ACCEPTANCE.json (the compiled acceptance, digest-stamped),
and either Q01-TOLERANCES.json + CONTRACT.json (I4, validated) or REFUSAL.json (the quantified refusal: INFEASIBLE /
STATISTICAL_POWER with numbers, or an input refusal). Exit 0 contract, 3 refusal, 2 usage / invalid input. Nothing here adopts,
admits or injects: a contract is DRAFT (no executor config) or FROZEN (executor config attached), effective=false.

BOUNDS.json: {baseline_s: [min, max], pre_injection_s, ttl_s, recovery_s, total_s, seal_to_freeze_max_s, clock_skew_s (number with
provenance), source, sha256, at, safety_policy: {schema, sha256, id}}. --intent FROZEN needs an ADOPTED policy decided before the
freeze, --proposal (the governing V2-SC-1 r6 file, sha-recorded) and --adopted-proposal-sha256 (the r6 sha the adoption record adopted).
Every attempt (REFUSED included) is appended to the subject's anchored attempt ledger, whose root is fixed in attempts.py
(~/day9-ops/factory-v2/run/attempts/; --test-ledger-root is for tests only and marks the record ledger 'test', which the driver's
production verification refuses); the prior attempts are read from it (no caller-supplied list).
PLAN.json: also actuator_params {name: number with provenance}: the planned actuator parameters (the only DECLARED source of a minimum
effect; the contract records them under members.by_step.<step>.planning.actuator_params). PLAN.json: {measured_inputs (contract_builder.build: world, healthy, members.<step>, guard_reference),
safety (ceilings), steps [{step_id, family, offset_s}], capacity {name: dated number}, contract_id, target_episode {episode_id, onset_at}}.
"""
import argparse
import hashlib
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import acceptance as acc, common, contract_builder as cb, science_policy as sp  # noqa: E402
from v2.iface import derivation as idv, validate_any  # noqa: E402

PRODUCER = 'ops/factory/v2/tools/contract_cli.py'


def derivation_input(world_profile, world_measurement, fault_requirements, policy, bounds, planning, freeze_at, derived_at,
                     derivation_id):
    """The I3 derivation-input.v1 record pinning every input by sha (mechanism params: the I2 declared ones)."""
    ref = lambda r: {'schema': r['schema'], 'sha256': r['content_sha256']}  # noqa: E731
    # I3 mechanism_params are PNum {value, provenance, source, at?, evidence_id?, n?, ci?, unit?}: the I2 1.11 evidence_key /
    # evidence_ids selectors stay in the I2 record this input pins by sha (check_inputs resolves them from there)
    pnum = ('value', 'provenance', 'source', 'at', 'evidence_id', 'n', 'ci', 'unit')
    mp = {k: {f: v[f] for f in pnum if f in v} if isinstance(v, dict) else v
          for k, v in ((fault_requirements.get('mechanism') or {}).get('params') or {}).items()}
    rec = {'schema': idv.INPUT_SCHEMA, 'derivation_id': derivation_id, 'mode': 'PROSPECTIVE', 'family': fault_requirements['family'],
           'freeze_at': freeze_at, 'target_episode': planning.get('target_episode') or {'episode_id': 'ep-unassigned', 'onset_at': None},
           'world_profile': ref(world_profile), 'world_measurement': ref(world_measurement), 'fault_requirements': ref(fault_requirements),
           'science_policy': ref(policy), 'safety_policy': bounds['safety_policy'], 'mechanism_params': mp,
           'capacity': planning.get('capacity') or {}, 'produced_at': derived_at, 'producer': PRODUCER}
    return common.stamp(rec)


def _write_once(path, raw):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o644)
    try:
        os.write(fd, raw)
    finally:
        os.close(fd)
    return hashlib.sha256(raw).hexdigest()


def enc(obj):
    return (json.dumps(obj, indent=1, sort_keys=True) + '\n').encode()


def build_contract(world_profile, world_measurement, fault_requirements, policy, bounds, planning, freeze_at, derived_at,
                   signer=None, identity=None, out_dir=None, executor_config=None, intent='DRAFT', proposal=None, test_ledger_root=None,
                   adopted_proposal_sha256=None, production_ledger=False):
    """Returns {'status': 'CONTRACT' | 'REFUSED', 'derivation_input', 'acceptance', 'contract' | 'refusal', 'files'}.

    The attempt ledger (D-STAT-3): the production ledger root is fixed in attempts.py and used only with production_ledger=True (the
    operator CLI); tests pass test_ledger_root (a test-only root; such a record is marked ledger 'test' and never governs a FROZEN
    contract). Neither given: refused, so a library caller cannot write fixture attempts to the production ledger by default."""
    fam = fault_requirements['family']
    cid = planning.get('contract_id') or '%s.%s.c1' % (world_measurement['measurement_id'], fam)
    di = derivation_input(world_profile, world_measurement, fault_requirements, policy, bounds, planning, freeze_at, derived_at,
                          cid.replace('.c', '.d', 1) if '.c' in cid else cid + '.d')
    probs = [('derivation_input', p) for p in idv.validate_input(di)]
    for name, r in (('world_profile', world_profile), ('world_measurement', world_measurement), ('fault_requirements', fault_requirements),
                    ('science_policy', policy)):
        probs += [(name, p) for p in validate_any(r)]
    probs += [('science_policy', p) for p in sp.validate(policy)]
    out = {'derivation_input': di, 'files': {}}
    if probs:
        refusal = common.stamp({'schema': common.schema('contract-refusal'), 'contract_id': cid, 'family': fam, 'status': 'REFUSED',
                                'class': 'INPUT', 'refusals': ['%s: %s' % x for x in probs], 'freeze_at': freeze_at})
        out.update(status='REFUSED', refusal=refusal, acceptance=None)
        return _emit(out, out_dir)
    from v2 import attempts as at_
    if bool(test_ledger_root) == bool(production_ledger):
        raise cb.ContractError('build_contract: pass exactly one of production_ledger=True (the operator CLI; root fixed at %s) or '
                               'test_ledger_root (tests only)' % at_.DEFAULT_ROOT)
    ledger = at_.AttemptLedger() if production_ledger else at_.AttemptLedger(test_root=test_ledger_root)
    a = acc.compile_from_records(di, world_measurement, fault_requirements, policy, bounds, identity=identity, signer=signer,
                                 derived_at=derived_at, intent=intent, ledger=ledger, planned_params=planning.get('actuator_params'))
    out['acceptance'] = a
    if a['status'] == 'REFUSED':
        refusal = common.stamp({'schema': common.schema('contract-refusal'), 'contract_id': cid, 'family': fam, 'status': 'REFUSED',
                                'class': sorted({r['class'] for r in a['refusals']}), 'refusals': a['refusals'],
                                'diagnostics': a.get('diagnostics') or [], 'unsupported': a.get('unsupported') or [],
                                'acceptance_digest': a['digest'], 'freeze_at': freeze_at})
        out.update(status='REFUSED', refusal=refusal)
        return _emit(out, out_dir)
    tol_path = 'Q01-TOLERANCES.json'                 # relative to the contract directory: no host path in the scientific view (M-10)
    ex_ref = {'schema': executor_config['schema'], 'sha256': executor_config['content_sha256']} if executor_config else None
    try:
        c = cb.build_v2(None, world_profile, planning['steps'], planning['measured_inputs'], planning['safety'], a,
                        {'world_profile': world_profile, 'world_measurement': world_measurement, 'fault_requirements': fault_requirements,
                         'derivation_input': di, 'science_policy': policy}, tol_path, cid, executor_ref=ex_ref, proposal=proposal,
                        adopted_proposal_sha256=adopted_proposal_sha256, ledger=ledger)
    except cb.ContractError as e:
        if not str(e).startswith('INFEASIBLE'):
            raise
        refusal = common.stamp({'schema': common.schema('contract-refusal'), 'contract_id': cid, 'family': fam, 'status': 'REFUSED',
                                'class': str(e).split(':')[0].split()[-1], 'refusals': [str(e)], 'acceptance_digest': a['digest'],
                                'freeze_at': freeze_at})
        out.update(status='REFUSED', refusal=refusal)
        return _emit(out, out_dir)
    out.update(status='CONTRACT', contract=c)
    return _emit(out, out_dir)


def _emit(out, out_dir):
    if not out_dir:
        return out
    os.makedirs(out_dir, exist_ok=True)
    out['files']['DERIVATION-INPUT.json'] = _write_once(os.path.join(out_dir, 'DERIVATION-INPUT.json'), enc(out['derivation_input']))
    if out.get('acceptance'):
        out['files']['ACCEPTANCE.json'] = _write_once(os.path.join(out_dir, 'ACCEPTANCE.json'), enc(out['acceptance']))
    if out['status'] == 'CONTRACT':
        out['files']['Q01-TOLERANCES.json'] = _write_once(os.path.join(out_dir, 'Q01-TOLERANCES.json'), acc.tolerances_bytes(out['acceptance']))
        if out['files']['Q01-TOLERANCES.json'] != out['contract']['acceptance']['tolerances']['sha256']:
            raise SystemExit('tolerances bytes do not match the contract pin')
        out['files']['CONTRACT.json'] = _write_once(os.path.join(out_dir, 'CONTRACT.json'), enc(out['contract']))
    else:
        out['files']['REFUSAL.json'] = _write_once(os.path.join(out_dir, 'REFUSAL.json'), enc(out['refusal']))
    return out


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    b = sub.add_parser('build')
    for k in ('world-profile', 'measurement', 'requirements', 'policy', 'bounds', 'planning', 'freeze-at', 'derived-at', 'out-dir'):
        b.add_argument('--' + k, required=True)
    for k in ('signer', 'campaign-id', 'cluster-uid', 'executor-config', 'proposal', 'test-ledger-root', 'adopted-proposal-sha256'):
        b.add_argument('--' + k)
    b.add_argument('--intent', choices=('DRAFT', 'FROZEN'), default='DRAFT')
    a = ap.parse_args(argv)
    rd = common.read_json
    try:
        r = build_contract(rd(a.world_profile), rd(a.measurement), rd(a.requirements), rd(a.policy), rd(a.bounds), rd(a.planning),
                           a.freeze_at, a.derived_at, signer=a.signer,
                           identity={'campaign_id': a.campaign_id or '', 'cluster_uid': a.cluster_uid or ''}, out_dir=a.out_dir,
                           executor_config=rd(a.executor_config) if a.executor_config else None, intent=a.intent,
                           proposal={'id': os.path.basename(a.proposal), 'sha256': common.sha256_file(a.proposal)} if a.proposal else None,
                           test_ledger_root=a.test_ledger_root, production_ledger=not a.test_ledger_root,
                           adopted_proposal_sha256=a.adopted_proposal_sha256)
    except (cb.ContractError, KeyError, ValueError) as e:
        print('contract_cli: %s' % e, file=sys.stderr)
        return 2
    for name, sha in sorted(r['files'].items()):
        print('%s  %s' % (sha, os.path.join(a.out_dir, name)))
    if r['status'] == 'CONTRACT':
        print('CONTRACT %s scientific_sha256 %s' % (r['contract']['contract_id'], r['contract']['scientific_sha256']))
        return 0
    print('REFUSED %s' % '; '.join(str(x.get('detail', x) if isinstance(x, dict) else x) for x in r['refusal']['refusals'])[:4000])
    return 3


if __name__ == '__main__':
    sys.exit(main())
