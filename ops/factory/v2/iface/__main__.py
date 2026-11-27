"""cd ops/factory && python3 -B -m v2.iface write-examples | validate FILE..."""
import json
import sys

from . import validate_any, write_examples


def main(argv):
    if argv[:1] == ['write-examples']:
        for n in sorted(write_examples()):
            print('wrote', n)
        return 0
    if argv[:1] == ['validate'] and argv[1:]:
        rc = 0
        for p in argv[1:]:
            with open(p) as f:
                why = validate_any(json.load(f))
            print('%s: %s' % (p, 'ok' if not why else '; '.join(why)))
            rc |= bool(why)
        return rc
    print(__doc__)
    return 2


sys.exit(main(sys.argv[1:]))
