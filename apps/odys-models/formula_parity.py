"""Parity tools of the fitted-formula streams M5-D01 and M5-D02 (model venv; evaluator-private inputs, aggregate output).

  <models venv python> -I -B apps/odys-models/formula_parity.py agreement [--csv FILE] [--out FILE]
      IMPLEMENTATION AGREEMENT ONLY: the scorer wired into this product, over every row of the custody features CSV,
      against the digest the two independent Linux paths of 2026-11-17 agreed on. Not golden parity; changes nothing.
      Exit 0 agreement, 1 disagreement, 2 could not run.

  <models venv python> -I -B apps/odys-models/formula_parity.py reference [--export DIR] \
          --negative-control M5-D01=FILE --negative-control M5-D02=FILE [--csv FILE] [--out FILE]
      Compare our scorer with a training-host reference export (default: the one the models release asset installs,
      <model root>/docs/odys-integration/m5-export/M5-REFERENCE-EXPORT; its SHA256SUMS and every recorded fact checked against the
      installed artifacts) and write the M5 entries into this host's parity record (default: GOLDEN-PARITY.json under the
      model root), beside the M1-M4 entries parity.py writes. A negative control is the row file of a deliberately perturbed
      model (acceptance/path2_reference.py with its perturbation argument); it must cover the same rows with the same
      statuses and differ beyond the tolerance on at least one scored row. A PASS is honoured for exactly these artifact
      files, this adapter code and this runtime (odys_models.parity.honoured). Exit 0 both PASS, 3 otherwise, 2 refused.

  <models venv python> -I -B apps/odys-models/formula_parity.py shadow-check [--package FILE]
      M5_SHADOW_COMPUTATIONAL_PARITY (a separate class, never golden parity): checks the installed synthetic computational
      evidence against its pins and its fixed PASS rule, and what would score (fitted identities, features, artifact files,
      adapter code, this runtime) against what was verified. --package re-hashes the reference archive. Exit 0 consistent,
      3 otherwise, 2 refused. It writes nothing.

SHADOW scores never act, so none of this needs an approval: the gate is the evidence and the artifact hashes.

M5 stays SHADOW: the runner emits an M5 SCORED record only under one of two gate results. (1) The pinned golden parity
record: a PASS entry of `reference` that is exactly the one pinned in apps/odys-models/M5-PARITY-RECORD.json (canonical
sha256), for the installed artifact files and fitted identity, with the pinned reference export installed beside them
(odys_models.parity.m5_golden_record). M5 has no threshold, so such a score has verdict NO_THRESHOLD, and the Brain never
fuses M5 (contracts FUSED_STREAMS). A PASS that is not the pinned one records parity but makes no M5 score; a new run needs
a new pin. (2) M5_SHADOW_COMPUTATIONAL_PARITY (named on the record as parity_evidence, which every admission gate refuses
as decision evidence), which applies only while golden parity is UNVERIFIED.
"""
import argparse
import json
import os
import sys

sys.dont_write_bytecode = True
HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
from odys_models import common, parity  # noqa: E402


def controls(items):
    """({stream: rows}, {stream: sha256 of the row file}) from the --negative-control M5-D0x=FILE arguments."""
    rows, shas = {}, {}
    for item in items:
        sid, sep, path = item.partition('=')
        if not sep or sid not in ('M5-D01', 'M5-D02') or sid in rows:
            raise parity.M5Refused('--negative-control must be M5-D01=FILE or M5-D02=FILE, at most once each')
        rows[sid], shas[sid] = parity.m5_control(path)
    return rows, shas


def show(rec):
    for sid, r in rec['streams'].items():
        print('%s: %s %s' % (sid, r['status'], r.get('reason') or ''))
        if r['status'] != 'PASS':
            print('%s: %s' % (sid, r.get('detail')))
    print('export SHA256SUMS sha256 %s' % rec['export_sha256sums_sha256'])


def shadow_check(package=None):
    """The shadow-check command: every problem of the installed computational evidence and of its binding."""
    from odys_models import inventory, trust
    problems = []
    if package:
        got = common.sha256_file(package)
        print('reference package sha256 %s: %s' % (got, 'the pinned package' if got == parity.M5_SC_PACKAGE_SHA256 else 'NOT the pinned package'))
        if got != parity.M5_SC_PACKAGE_SHA256:
            problems.append('the reference package is not the pinned one')
    docs, why = parity.m5_sc_evidence()
    if why:
        problems.append(why)
    specs = inventory.load()
    for sid in sorted(parity.M5_SC_STREAMS):
        b = trust.Bundle(specs[sid])
        if not b.ok:
            problems.append('%s: bundle not trusted: %s %s' % (sid, b.reason, b.detail))
            continue
        why = (parity.m5_sc_pass_problems(sid, docs) if docs else []) + parity.m5_sc_binding_problems(b, parity.m5_sc_entry(b))
        problems += ['%s: %s' % (sid, w) for w in why]
    for p in problems:
        print('problem: %s' % p)
    print('%s. Not golden parity: historical golden-vector parity remains UNVERIFIED; M5 scores in SHADOW only.' % (
        'CONSISTENT' if not problems else 'NOT CONSISTENT'))
    return 0 if not problems else 3


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    sub = ap.add_subparsers(dest='cmd', required=True)
    a1 = sub.add_parser('agreement', allow_abbrev=False)
    a1.add_argument('--csv', default=parity.DEFAULT_CSV)
    a1.add_argument('--out')
    a2 = sub.add_parser('reference', allow_abbrev=False)
    a2.add_argument('--export', default=parity.M5_REFERENCE_EXPORT)
    a2.add_argument('--negative-control', action='append', default=[])
    a2.add_argument('--csv', default=parity.DEFAULT_CSV)
    a2.add_argument('--out', help='the parity record to write the M5 entries into (default %s)' % common.PARITY_FILE)
    a3 = sub.add_parser('shadow-check', allow_abbrev=False)
    a3.add_argument('--package')
    a = ap.parse_args(argv)
    sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), 'apps', 'odys-cli'))
    import protected_paths
    why = protected_paths.first_problem([('--out', getattr(a, 'out', None))])
    if why:
        print('refused: %s' % why, file=sys.stderr)
        return 2
    try:
        if a.cmd == 'agreement':
            if a.out and os.path.lexists(a.out):
                raise parity.M5Refused('%s exists (write-once)' % a.out)
            res = parity.m5_agreement(a.csv)
            text = json.dumps(res, indent=1, sort_keys=True) + '\n'
            if a.out:
                with open(a.out, 'x') as fh:
                    fh.write(text)
            for sid, r in res['streams'].items():
                print('%s: %s (%s scored of %s rows; digest %s)' % (sid, r['verdict'], r.get('n_scored'), r.get('rows'), str(r.get('scored_exact_score_digest'))[:16]))
            print('%s. Not golden parity.' % res['result_name'])
            verdicts = {r['verdict'] for r in res['streams'].values()}
            return 0 if verdicts == {'IMPLEMENTATION_AGREEMENT'} else 2 if 'NOT_RUN' in verdicts else 1
        if a.cmd == 'shadow-check':
            return shadow_check(a.package)
        neg, shas = controls(a.negative_control)
        rec = parity.run_m5(a.export, neg, a.csv, control_sha256=shas, out_path=a.out)
        show(rec)
        print('M5 entries written to %s.' % (a.out or common.PARITY_FILE))
        return 0 if all(r['status'] == 'PASS' for r in rec['streams'].values()) else 3
    except (parity.M5Refused, common.TrustError, OSError, ValueError, ImportError) as e:
        print('refused: %s: %s' % (type(e).__name__, e))
        return 2


if __name__ == '__main__':
    sys.exit(main())
