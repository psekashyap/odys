"""Script entry of the V2 independent evaluator (python3 -I ignores the working directory, so -m needs a path; this does not).

  nice -n 19 python3 -I -B ops/factory/v2/evaluator/run_evaluator.py contract --contract C.json --stage DIR --subject S.json \
      [--identity I9.json] [--driver-verdict V.json] [--seal-pin SHA] [--full-seal] [--out FILE]
  nice -n 19 python3 -I -B ops/factory/v2/evaluator/run_evaluator.py v1-slot --root CASE_ROOT --seq N [--out FILE]
"""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))

from v2.evaluator.__main__ import main  # noqa: E402

if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
