"""The Gate-A qualification drivers (tools/drivers): a provider family is bound to its actuator by the stage's GO record,
and no named person is read or passed on (the GO record binds only config_sha256, step and provider_actuator).

    cd tools/check && python3 -B -m unittest test_qual_drivers
"""
import ast
import json
import os
import tempfile
import unittest

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
DRIVERS = [os.path.join(REPO, 'tools', 'drivers', n) for n in ('qual_driver_v5.py', 'qual_driver_v6_kafka.py', 'qual_driver_v6_def010.py')]


def provider_check(path):
    """provider_bound() of one driver, executed alone (the driver itself is a script that runs on import)."""
    with open(path) as f:
        tree = ast.parse(f.read())
    fn = [n for n in tree.body if isinstance(n, ast.FunctionDef) and n.name == 'provider_bound']
    assert len(fn) == 1, '%s has no provider_bound()' % path
    ns = {'json': json, 'Q': {}}
    exec(compile(ast.Module(body=fn, type_ignores=[]), path, 'exec'), ns)  # noqa: S102 -- the repository's own source
    return ns


class Drivers(unittest.TestCase):
    def test_no_named_operator_is_read_or_passed(self):
        for p in DRIVERS:
            with open(p) as f:
                src = f.read()
            for word in ('provider_qualify_operator', 'ARENA_PROVIDER_QUALIFY_OPERATOR', 'provider_operator('):
                self.assertNotIn(word, src, '%s still carries %s' % (os.path.basename(p), word))

    def test_the_go_record_binds_the_provider_actuator(self):
        with tempfile.TemporaryDirectory() as d:
            go = os.path.join(d, 'OPERATOR-GO.json')
            for p in DRIVERS:
                ns = provider_check(p)
                ns['Q'].update(operator_go=go, actuator='F-KAFKA-CONSUMER-SLOWDOWN')
                with open(go, 'w') as f:
                    json.dump({'config_sha256': 'a' * 64, 'step': 's', 'provider_actuator': 'F-KAFKA-CONSUMER-SLOWDOWN'}, f)
                self.assertTrue(ns['provider_bound'](), p)
                with open(go, 'w') as f:
                    json.dump({'config_sha256': 'a' * 64, 'step': 's', 'provider_actuator': 'F-MINIO-LATENCY'}, f)
                with self.assertRaises(AssertionError):
                    ns['provider_bound']()


if __name__ == '__main__':
    unittest.main()
