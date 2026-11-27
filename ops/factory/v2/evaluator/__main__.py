"""CLI of the V2 independent evaluator (read-only; prints evaluation-result.v1 JSON; --out writes it once).

  python3 -I -B ops/factory/v2/evaluator/run_evaluator.py contract --contract C.json --stage DIR --subject S.json \
      [--identity I9.json] [--driver-verdict V.json] [--driver-version REV] [--seal-pin SHA] [--full-seal] [--out FILE]
  python3 -I -B ops/factory/v2/evaluator/run_evaluator.py v1-slot --root CASE_ROOT --seq N [--out FILE]

  python3 -I -B ops/factory/v2/evaluator/run_evaluator.py queue-admission --contract C.json --stage DIR --seal-pin SHA \
      [--tolerances FILE] [--world-profile I1.json] [--executor-config I5.json] [--out FILE]

Exit (queue-admission; stable, fo_case maps REFUSED / MISSING / error to HALT): 0 PASS, 1 FAIL, 2 MISSING, 3 REFUSED, 4 error or usage.
Exit: 0 TRAINABLE, 1 REJECT, 2 INCONCLUSIVE, 3 INVALID, 4 usage or error (fail closed).
"""
import argparse
import json
import os
import sys

from . import evaluate as E
from . import queue_admission
from . import v1_stage

EXIT = {E.TRAINABLE: 0, E.REJECT: 1, E.INCONCLUSIVE: 2, E.INVALID: 3}


def main(argv):
    ap = argparse.ArgumentParser(prog='v2.evaluator')
    sub = ap.add_subparsers(dest='cmd', required=True)
    c = sub.add_parser('contract')
    c.add_argument('--contract', required=True)
    c.add_argument('--stage', required=True)
    c.add_argument('--subject', required=True)
    c.add_argument('--identity')
    c.add_argument('--driver-verdict')
    c.add_argument('--seal-pin')
    c.add_argument('--driver-version', default='unspecified')
    c.add_argument('--tolerances', help='the record file when the contract carries no acceptance.tolerances.path (verified by its pinned sha)')
    c.add_argument('--measurement-stage', help='the sealed pre-injection measurement stage (measurement_seal.stage_sums_sha256)')
    c.add_argument('--full-seal', action='store_true')
    c.add_argument('--out')
    qa = sub.add_parser('queue-admission')
    qa.add_argument('--contract', required=True)
    qa.add_argument('--stage', required=True)
    qa.add_argument('--seal-pin')
    qa.add_argument('--tolerances')
    qa.add_argument('--world-profile', help='I1 world profile bound to the contract scope.world_profile (R2 consumer capacity)')
    qa.add_argument('--executor-config', help='I5 executor config bound to the contract executor (R2 replicas after world_overrides)')
    qa.add_argument('--out')
    v = sub.add_parser('v1-slot')
    v.add_argument('--root', required=True)
    v.add_argument('--seq', type=int, required=True)
    v.add_argument('--full-seal', action='store_true')
    v.add_argument('--out')
    try:
        a = ap.parse_args(argv)
    except SystemExit as e:   # a usage error is 4 (error), never an evaluation exit code; --help is 0
        return 0 if e.code in (0, None) else 4
    try:
        if a.cmd == 'contract':
            with open(a.subject) as f:
                subject = json.load(f)
            identity = None
            if a.identity:
                with open(a.identity) as f:
                    identity = json.load(f)
            r = E.evaluate_contract(a.contract, a.stage, subject, identity=identity, driver_verdict_path=a.driver_verdict,
                                    seal_pin=a.seal_pin, full_seal=a.full_seal, driver_version=a.driver_version,
                                    tolerances_path=a.tolerances, measurement_stage=a.measurement_stage)
        elif a.cmd == 'queue-admission':
            r = queue_admission.evaluate(a.contract, a.stage, seal_pin=a.seal_pin, tolerances_path=a.tolerances,
                                         world_profile_path=a.world_profile, executor_config_path=a.executor_config)
        else:
            r = v1_stage.evaluate_slot(a.root, a.seq, full_seal=a.full_seal)
    except Exception as e:   # fail closed
        sys.stderr.write('v2.evaluator: %r\n' % e)
        return 4
    text = json.dumps(r, indent=1, sort_keys=True) + '\n'
    if a.out:
        fd = os.open(a.out, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o444)
        with os.fdopen(fd, 'w') as f:
            f.write(text)
    else:
        sys.stdout.write(text)
    if a.cmd == 'queue-admission':
        return queue_admission.EXIT.get(r['verdict'], 4)
    return EXIT.get(r['disposition'], 4)


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
