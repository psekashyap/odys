"""M5 parity tools. M5-D01 and M5-D02 abstain until an authentic training-host reference is compared and adopted.

  <models venv python> -I -B apps/odys-models/m5_parity.py agreement [--csv FILE] [--out FILE]
      IMPLEMENTATION AGREEMENT ONLY: the scorer wired into this product, over every row of the custody features CSV,
      against the digest the two independent Linux paths of 2026-11-17 agreed on. Not golden parity; changes nothing.
      Exit 0 agreement, 1 disagreement, 2 could not run.

  <models venv python> -I -B apps/odys-models/m5_parity.py candidate --export DIR --signer NAME --out FILE \
          --negative-control M5-D01=FILE --negative-control M5-D02=FILE [--csv FILE]
      Compare with a SIGNED training-host reference export and write a CANDIDATE record. Prints, per stream, the status and
      the entry_sha256, and the sha256 of the export's SHA256SUMS: the values an adoption record has to name. A negative
      control is the row file of a deliberately perturbed model (acceptance/path2_reference.py with its perturbation
      argument); it must cover the same rows with the same statuses and differ beyond the tolerance on at least one scored
      row. A candidate unlocks nothing: an M5 PASS is honoured only when a signed operator adoption record binds that
      exact entry and the signed export seal is committed (odys_models.parity.honoured), and the trust root
      the pinned signer may sign only the SHADOW adoption, so no golden export or adoption can verify with it.
      Exit 0 both PASS, 3 otherwise, 2 refused.

  <models venv python> -I -B apps/odys-models/m5_parity.py adoption-check --export DIR --signer NAME --adoption FILE \
          --negative-control M5-D01=FILE --negative-control M5-D02=FILE [--csv FILE]
      For the operator, BEFORE signing an adoption record: recompute the candidate entries from the export, in memory, and
      compare them with what the record names. Exit 0 only when the record names the sha256 of this export's SHA256SUMS
      and, for every stream it adopts, the entry_sha256 of a recomputed PASS entry. 3 it differs, 2 refused. It writes
      nothing and unlocks nothing; the record does not have to be signed yet.

  <models venv python> -I -B apps/odys-models/m5_parity.py shadow-check --package FILE [--adoption FILE]
      M5_SHADOW_COMPUTATIONAL_PARITY (a separate class, never golden parity), for the operator BEFORE signing: checks the
      committed synthetic computational evidence against its pins and its fixed PASS rule, and what would score (fitted
      identities, features, artifact files, adapter and wrapper code, this runtime) against what was verified; prints, per
      stream, the entry_sha256 an adoption record has to name. --package (required) re-hashes the reference archive; --adoption
      checks the fields of a record that need not be signed yet. Exit 0 all consistent, 3 otherwise, 2 refused. It
      writes nothing and unlocks nothing: only a record signed in namespace odys-m5-shadow-computational-adoption by a
      pinned signer and committed as parity/M5-SHADOW-COMPUTATIONAL-ADOPTION.json(.sig) is honoured, and only for SHADOW.

The whole procedure, and what only the operator can do: docs/odys-integration/M5-ACTIVATION.md,
docs/odys-integration/M5-REFERENCE-EXPORT-RECOVERY.md and docs/odys-integration/m5-export/acceptance/ACCEPTANCE.md.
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
        print('%s: entry_sha256 %s' % (sid, common.contracts().sha256_obj(r)))
        if r['status'] != 'PASS':
            print('%s: %s' % (sid, r.get('detail')))
    print('export SHA256SUMS sha256 %s' % rec['export_sha256sums_sha256'])


def shadow_check(package, adoption=None):
    """The shadow-check command: print what an M5_SHADOW_COMPUTATIONAL_PARITY adoption must name, and every problem."""
    from odys_models import inventory, trust
    problems = []
    got = common.sha256_file(package)
    print('reference package sha256 %s: %s' % (got, 'the approved package' if got == parity.M5_SC_PACKAGE_SHA256 else 'NOT the approved package'))
    if got != parity.M5_SC_PACKAGE_SHA256:
        problems.append('the reference package is not the approved one')
    docs, why = parity.m5_sc_evidence()
    if why:
        problems.append(why)
    ad = None
    if adoption is not None:
        ad = json.loads(parity._read(adoption))
        problems += ['adoption record: ' + w for w in parity.m5_sc_adoption_problems(ad)]
    specs = inventory.load()
    for sid in sorted(parity.M5_SC_STREAMS):
        b = trust.Bundle(specs[sid])
        if not b.ok:
            problems.append('%s: bundle not trusted: %s %s' % (sid, b.reason, b.detail))
            continue
        e = parity.m5_sc_entry(b)
        h = common.contracts().sha256_obj(e)
        why = (parity.m5_sc_pass_problems(sid, docs) if docs else []) + parity.m5_sc_binding_problems(b, e)
        problems += ['%s: %s' % (sid, w) for w in why]
        print('%s: entry_sha256 %s' % (sid, h))
        if ad is not None and parity._d(ad, 'streams', sid) is not None and parity._d(ad, 'streams', sid, 'entry_sha256') != h:
            problems.append('%s: the adoption record names entry_sha256 %r, not %s' % (sid, parity._d(ad, 'streams', sid, 'entry_sha256'), h))
    print('evidence SHA256SUMS sha256 %s; reference package sha256 %s; sign in namespace %s' % (
        parity.M5_SC_EVIDENCE_SHA256SUMS, parity.M5_SC_PACKAGE_SHA256, parity.M5_SC_NS))
    for p in problems:
        print('problem: %s' % p)
    state = parity.m5_sc_adoption_state()      # the COMMITTED record as the gate reads it (not the --adoption draft)
    print('%s. Not golden parity: historical golden-vector parity remains UNVERIFIED. %s.' % (
        'CONSISTENT' if not problems else 'NOT CONSISTENT', state))
    return 0 if not problems else 3


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    sub = ap.add_subparsers(dest='cmd', required=True)
    a1 = sub.add_parser('agreement', allow_abbrev=False)
    a1.add_argument('--csv', default=parity.DEFAULT_CSV)
    a1.add_argument('--out')
    for cmd, last in (('candidate', 'out'), ('adoption-check', 'adoption')):
        a2 = sub.add_parser(cmd, allow_abbrev=False)
        for k in ('export', 'signer', last):
            a2.add_argument('--' + k, required=True)
        a2.add_argument('--negative-control', action='append', default=[])
        a2.add_argument('--csv', default=parity.DEFAULT_CSV)
    a3 = sub.add_parser('shadow-check', allow_abbrev=False)
    a3.add_argument('--package', required=True)
    a3.add_argument('--adoption')
    a = ap.parse_args(argv)
    sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), 'apps', 'odys-demo'))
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
            print('%s. Not golden parity: M5 stays ABSTAIN.' % res['result_name'])
            verdicts = {r['verdict'] for r in res['streams'].values()}
            return 0 if verdicts == {'IMPLEMENTATION_AGREEMENT'} else 2 if 'NOT_RUN' in verdicts else 1
        if a.cmd == 'shadow-check':
            return shadow_check(a.package, a.adoption)
        neg, shas = controls(a.negative_control)
        if a.cmd == 'adoption-check':
            rec = parity.m5_candidate(a.export, a.signer, neg, a.csv, control_sha256=shas)
            diffs = parity.m5_adoption_differences(a.adoption, rec)
            show(rec)
            for d in diffs:
                print('differs: %s' % d)
            print('%s %s. Nothing is unlocked until the record is signed by a pinned signer and committed with the export seal.' % (
                a.adoption, 'DIFFERS from the recomputed candidate' if diffs else 'binds exactly the recomputed candidate entries'))
            return 3 if diffs else 0
        rec = parity.run_m5(a.export, a.signer, a.out, neg, a.csv, control_sha256=shas)
        show(rec)
        print('CANDIDATE written to %s. It unlocks nothing without a signed operator adoption record and the committed export seal.' % a.out)
        return 0 if all(r['status'] == 'PASS' for r in rec['streams'].values()) else 3
    except (parity.M5Refused, common.TrustError, OSError, ValueError, ImportError) as e:
        print('refused: %s: %s' % (type(e).__name__, e))
        return 2


if __name__ == '__main__':
    sys.exit(main())
