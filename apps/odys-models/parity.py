#!/usr/bin/env python3
"""Golden-vector parity for the six streams (model venv only; evaluator-private inputs, aggregate output).

  ~/odys-venvs/models/bin/python -I -B apps/odys-models/parity.py [--features-csv <DAY9-ML-RICH-FEATURES.csv>] [--out <file>]

The features CSV defaults to the one the models release asset installs: <model root>/apps/odys-models/parity/inputs/.

Default output: <model root>/apps/odys-models/parity/GOLDEN-PARITY.json (aggregate statistics and hashes only). Run it on
the host that scores, after `odys setup --models <path>`; it rewrites the record, so run `formula_parity.py reference`
(the M5 entries) after it.
"""
import argparse
import json
import os
import sys

sys.dont_write_bytecode = True
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
os.environ.setdefault('OMP_NUM_THREADS', '2')

from odys_models import common, parity  # noqa: E402


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--features-csv', default=parity.DEFAULT_CSV)
    ap.add_argument('--out', default=common.PARITY_FILE)
    ap.add_argument('--stream', action='append')
    a = ap.parse_args(argv)
    res = parity.run(a.features_csv, a.stream)
    os.makedirs(os.path.dirname(os.path.abspath(a.out)), exist_ok=True)
    with open(a.out, 'w') as fh:
        json.dump(res, fh, indent=1, sort_keys=True)
        fh.write('\n')
    for sid, r in res['streams'].items():
        print('%-7s %-10s n=%-6s scored=%-6s status_mismatch=%-4s max_abs_diff=%s tol=%s' % (
            sid, r['status'], r.get('n'), r.get('n_scored'), r.get('status_mismatches'), r.get('max_abs_diff'), r.get('tolerance')))
    return 0


if __name__ == '__main__':
    sys.exit(main())
