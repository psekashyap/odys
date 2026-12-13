#!/usr/bin/env python3
"""Tests of tools/formal/tlc.py and of the spec itself (stdlib unittest; never downloads).

The model runs need java and the pinned TLC jar ($ODYS_TLA2TOOLS or ~/.cache/odys/tla2tools.jar, fetched with
`python3 -I -B tools/formal/tlc.py fetch`); without them those tests are skipped and say why.

  python3 -I -B tools/formal/test_tlc.py
"""
import io
import json
import os
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

import tlc  # noqa: E402

try:
    tlc.tools()
    NO_TLC = None
except tlc.Unavailable as e:
    NO_TLC = str(e)

PASS_OUT = """Model checking completed. No error has been found.
  Estimates of the probability that TLC did not check all reachable states
4865777 states generated, 1013273 distinct states found, 0 states left on queue.
The depth of the complete state graph search is 24.
"""
INV_OUT = """Error: Invariant NoApprovalReuse is violated.
Error: The behavior up to this point is:
State 1: <Initial predicate>
/\\ now = 0
12 states generated, 9 distinct states found, 3 states left on queue.
"""
TEMPORAL_OUT = """Error: Temporal properties were violated.

Error: The following behavior constitutes a counter-example:

State 1: <Initial predicate>
1,204 states generated, 300 distinct states found, 0 states left on queue.
"""


class Parse(unittest.TestCase):
    def test_a_completed_run(self):
        r = tlc.parse(PASS_OUT)
        self.assertEqual((r['result'], r['generated'], r['distinct'], r['depth']), ('PASS', 4865777, 1013273, 24))

    def test_an_invariant_violation_names_the_invariant_and_keeps_the_trace(self):
        r = tlc.parse(INV_OUT)
        self.assertEqual((r['result'], r['violated'], r['distinct']), ('VIOLATION', 'NoApprovalReuse', 9))
        self.assertTrue(r['trace'].startswith('Error: The behavior up to this point is:'))

    def test_a_temporal_violation(self):
        r = tlc.parse(TEMPORAL_OUT)
        self.assertEqual((r['result'], r['violated'], r['generated']), ('VIOLATION', 'temporal', 1204))
        self.assertIn('counter-example', r['trace'])

    def test_anything_else_is_an_error_never_a_pass(self):
        r = tlc.parse('Error: TLC threw an unexpected exception.\n')
        self.assertEqual(r['result'], 'ERROR')


class Mutants(unittest.TestCase):
    def test_every_mutant_applies_to_the_current_spec_exactly_once(self):
        with open(tlc.SPEC) as f:
            spec = f.read()
        ms = tlc.load_mutants()
        self.assertGreaterEqual(len(ms), 5)
        names = {m['name'] for m in ms}
        for required in ('drop-approval-expiry', 'allow-approval-reuse', 'skip-cooldown', 'act-after-stop', 'model-acts-alone'):
            self.assertIn(required, names)
        with open(tlc.FAST_CONFIG) as f:
            invariants = {l.strip() for l in f.read().split('INVARIANTS')[1].split('SYMMETRY')[0].splitlines()} - {'', 'TypeOK'}
        self.assertEqual(invariants - {m['violates'] for m in ms}, set(), 'every invariant has a mutant TLC refutes with it')
        for m in ms:
            self.assertNotEqual(tlc.mutate(spec, m), spec, m['name'])

    def test_a_stale_mutant_is_an_error(self):
        with self.assertRaises(ValueError):
            tlc.mutate('A == 1\n', {'name': 'x', 'edits': [{'old': 'B == 2', 'new': 'B == 3'}]})


class Configs(unittest.TestCase):
    def test_the_temporal_properties_of_each_configuration(self):
        # an unnamed temporal violation (TLC 2.19) is attributed only when exactly one property is checked
        self.assertEqual(tlc.temporal_properties(tlc.LIVENESS_CONFIG), ['ApprovalEventuallyResolved'])
        self.assertEqual(tlc.temporal_properties(tlc.FAST_CONFIG), [])

    def test_check_takes_a_model_by_name_and_the_fast_model_stays_the_default(self):
        self.assertEqual(tlc.config_path('fast'), tlc.FAST_CONFIG)
        self.assertEqual(tlc.config_path('medium'), os.path.join(tlc.FORMAL, 'OdysSafetyMedium.cfg'))
        self.assertEqual(tlc.config_path('main'), os.path.join(tlc.FORMAL, 'OdysSafety.cfg'))
        self.assertEqual(tlc.config_path('formal/OdysBudget.cfg'), os.path.abspath('formal/OdysBudget.cfg'))
        for name, path in tlc.CONFIGS.items():
            self.assertTrue(os.path.isfile(path), name)
        self.assertNotIn(tlc.CONFIGS['medium'], tlc.model_configs(), 'the medium model is not part of the fast check')
        self.assertNotIn(tlc.CONFIGS['main'], tlc.model_configs())


class Jar(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.addCleanup(self.d.cleanup)
        self.env = {tlc.JAR_ENV: os.path.join(self.d.name, 'tla2tools.jar'), 'PATH': os.environ.get('PATH', '')}

    def test_fetch_refuses_bytes_that_are_not_the_pinned_jar(self):
        class Resp(io.BytesIO):
            def __exit__(self, *a):
                return False
        with self.assertRaises(tlc.Unavailable):
            tlc.fetch(self.env, opener=lambda url, timeout: Resp(b'not the jar'))
        self.assertEqual(os.listdir(self.d.name), [])

    def test_a_jar_with_another_hash_is_refused(self):
        # a stand-in java on PATH, so the jar check is reached on a host without a Java runtime too
        java = os.path.join(self.d.name, 'bin', 'java')
        os.makedirs(os.path.dirname(java))
        with open(java, 'w') as f:
            f.write('#!/bin/sh\nexit 1\n')
        os.chmod(java, 0o755)
        self.env['PATH'] = os.path.dirname(java)
        with open(self.env[tlc.JAR_ENV], 'wb') as f:
            f.write(b'not the jar')
        with self.assertRaises(tlc.Unavailable) as c:
            tlc.tools(self.env)
        self.assertIn('refused', str(c.exception))

    def test_no_jar_is_unavailable(self):
        with self.assertRaises(tlc.Unavailable):
            tlc.tools(self.env)


@unittest.skipIf(NO_TLC, 'UNAVAILABLE: %s' % NO_TLC)
class Model(unittest.TestCase):
    def test_the_fast_model_has_no_violation(self):
        r = tlc.run(tlc.FAST_CONFIG)
        self.assertEqual(r['result'], 'PASS', json.dumps(r)[:3000])

    def test_every_pending_approval_is_resolved(self):
        r = tlc.run(tlc.LIVENESS_CONFIG)
        self.assertEqual(r['result'], 'PASS', json.dumps(r)[:3000])

    def test_every_model_a_mutant_runs_on_passes_unmutated(self):
        for cfg in tlc.model_configs()[2:]:
            with self.subTest(config=os.path.basename(cfg)):
                r = tlc.run(cfg)
                self.assertEqual(r['result'], 'PASS', json.dumps(r)[:3000])

    def test_tlc_refutes_every_mutant(self):
        for r in tlc.run_mutants():
            with self.subTest(mutant=r['mutant']):
                self.assertTrue(r['killed'], '%s: expected %s, got %s %s' % (r['mutant'], r['expected'], r['result'], r['violated']))


if __name__ == '__main__':
    unittest.main()
