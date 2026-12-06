"""The Gate-A qualification drivers (tools/drivers): no provider opt-in step, no GO record read, no named person read or
passed on. A provider family is qualified like any other.

    cd tools/check && python3 -B -m unittest test_qual_drivers
"""
import ast
import os
import unittest

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
DRIVERS = [os.path.join(REPO, 'tools', 'drivers', n) for n in ('qual_driver_v5.py', 'qual_driver_v6_kafka.py', 'qual_driver_v6_def010.py')]


class Drivers(unittest.TestCase):
    def test_no_named_operator_is_read_or_passed(self):
        for p in DRIVERS:
            with open(p) as f:
                src = f.read()
            for word in ('provider_qualify_operator', 'ARENA_PROVIDER_QUALIFY_OPERATOR', 'provider_operator('):
                self.assertNotIn(word, src, '%s still carries %s' % (os.path.basename(p), word))

    def test_no_provider_opt_in_step_or_go_record(self):
        for p in DRIVERS:
            with open(p) as f:
                src = f.read()
            ast.parse(src)
            for word in ('PROVIDER_OPT_IN', 'provider_bound', 'operator_go'):
                self.assertNotIn(word, src, '%s still carries %s' % (os.path.basename(p), word))


if __name__ == '__main__':
    unittest.main()
