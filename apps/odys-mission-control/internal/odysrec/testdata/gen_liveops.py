"""Regenerate the odysrec live-operations TEST FIXTURE with the real producer (governance.py operations).

    python3 -I internal/odysrec/testdata/gen_liveops.py

Writes liveops-test-fixture/ next to this file: LIVE-OPERATIONS.jsonl and NNNN/OPERATION.json (odys.live-operation.v1).
They are TEST FIXTURES, made offline by the governed-remediation test doubles of
ops/factory/v2/tests/test_v2_decision_eval_executed.py (a fake executor that runs nothing, synthetic sealed telemetry,
operator "test-fixture-operator"); no cluster was touched and nothing was executed. They are never a demonstration of a
real execution:
  0001  a decision executed under governed LIVE authority, then measured RECOVERED (attribution NOT_ESTABLISHED_NO_COUNTERFACTUAL)
  0002  a second decision allowed by governance and REJECTED by the connector (no rule allows its target)
"""
import contextlib
import io
import os
import shutil
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.abspath(os.path.join(HERE, '..', '..', '..', '..', '..'))
OUT = os.path.join(HERE, 'liveops-test-fixture')
sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
from v2 import governance as gv  # noqa: E402
from v2.tests import test_v2_decision_eval_executed as t  # noqa: E402


class Generate(t.tr.tg.LiveBase):
    executed = t.tr.ExecutedRecovery.executed
    outcome = t.OperatorOutcome.outcome

    def test_generate(self):
        tr, O = t.tr, t.O
        g, d, v, c = self.executed()
        d2, t2 = tr.tg.live_pair(did='dec-live-0002', incident='inc-live-2', target='deployment/payments')
        g.govern(d2, trace=t2, live_dir=tr.tg.obs(d2))
        g.close()
        rc, out = self.outcome(g, d, tr.stage(self.d, tr.incident_until(O + 105)), O + 700)
        self.assertEqual(rc, 0, out)
        shutil.rmtree(OUT, ignore_errors=True)
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(gv.main(['operations', '--state', g.state_dir, '--out', OUT]), 0)
        for root, dirs, files in os.walk(OUT):  # repository files: readable, not the producer's 0700/0444
            for n in dirs:
                os.chmod(os.path.join(root, n), 0o755)
            for n in files:
                os.chmod(os.path.join(root, n), 0o644)


if __name__ == '__main__':
    r = unittest.TextTestRunner(verbosity=1).run(unittest.defaultTestLoader.loadTestsFromTestCase(Generate))
    sys.exit(0 if r.wasSuccessful() else 1)
